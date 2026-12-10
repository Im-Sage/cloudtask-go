# GetTaskByID 的共享回源与请求取消

A、B、C 同时查询任务 12，缓存未命中，A 最先发起数据库查询。此时 A 的客户端断开，我们希望 **A 能马上结束等待，B、C 仍能拿到任务，数据库总共只查一次**。这里有两个独立的问题：每个请求愿意等多久，以及这次共享查询可以执行多久。[GetTaskByID 实现](../../internal/service/task_service.go)

## A 断开时，谁还在运行

原先使用 `Do(key, fn)`。A 提供的匿名函数捕获了 A 的 `ctx`，并把它传给查库方法。如果数据库因此返回 `context.Canceled`，`Do` 会把这个错误一起交给 B、C，即使它们自己的请求仍然有效。反过来，如果只有 B 超时，同步的 `Do` 也会让 B 继续等回调返回。

现在使用 `DoChan`。假设三个请求落在同一个服务实例，而且 B、C 都在 A 的查询完成前加入：

| 时刻 | A 的请求 goroutine | B、C 的请求 goroutine | 共享回源 goroutine |
|---|---|---|---|
| A 首先缓存未命中 | 调用 `DoChan`，拿到自己的结果通道，进入外层 `select` | 尚未加入 | 开始执行 A 提供的回调 |
| B、C 加入同一个 key | 等待 | 各自拿到结果通道，也进入外层 `select` | 继续同一次查询 |
| A 的客户端断开 | `ctx.Done()` 就绪，返回自己的取消错误 | 继续等待 | 用独立的 `loadCtx` 查库 |
| 查库成功，回调返回 | 已退出 | 各自从结果通道拿到任务 | 完成本次回源 |

**A 也会在外层等。** 进入外层 `select` 的前提是 `DoChan` 已经返回了通道；此时后台的匿名函数完全可以还在执行。每个请求在自己的 `ctx.Done()` 和自己的 `resultCh` 之间等待。即使两个分支同时就绪，当前实现也会在取到结果后再次检查 `ctx.Err()`，让已经取消的请求返回自己的错误。

## 为什么 A 取消后数据库还能继续查

```go
loadCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
defer cancel()
```

`WithoutCancel(ctx)` 保留从 A 的 context 读取值的能力，同时切断 A 的取消信号和截止时间。`WithTimeout` 再给共享回源设置自己的 **3 秒总预算**，从回调创建 `loadCtx` 时开始计时。假设 100 毫秒后 A 主动取消，A 的 `ctx.Err()` 已经是 `context.Canceled`，此时 `loadCtx.Err()` 仍可以是 `nil`。

回调里，二次查缓存从 `loadCtx` 派生 100 毫秒超时；等信号量、领取回填令牌、查 PostgreSQL、写回缓存也都受 `loadCtx` 约束。如果在等信号量时耗尽 3 秒，`case <-loadCtx.Done()` 就应返回 `loadCtx.Err()`。这时 A 自己的 `ctx.Err()` 可能仍是 `nil`。

如果数据库查询本身失败，仍在等待的 B、C 会收到同一次回源的错误，本轮没有自动重试。如果所有请求都提前退出，后台查询仍可继续，直到完成或受到自身超时约束。

## 同一 ID 合并查询，不同 ID 共用回源名额

| 机制 | 在这段代码里控制什么 |
|---|---|
| `singleflight.Group` | 用 `task:12` 这样的 key 合并时间上重叠的查询。同一回调里的二次缓存检查如果命中，可以直接返回。 |
| `limiter.Allow()` | 二次缓存仍未命中时检查回源速率。令牌按每秒 10 个补充，桶容量为 5；取不到令牌直接返回 `ErrRateLimited`。 |
| `slots` | 容量为 10 的缓冲 channel。发送一个 `struct{}{}` 占一个名额，回调退出时通过 `defer` 接收一个来归还。名额覆盖查库及可能的缓存回填。 |

这些状态都保存在当前 `TaskService` 实例中。部署到 Kubernetes 后，假设 A、B 在 Pod 1，C 在 Pod 2，两边的缓存检查都未命中，那么 Pod 1 可以合并 A、B，Pod 2 仍会为 C 独立查库，总共可能查两次。共用 Redis 时，如果 Pod 1 及时完成回填，Pod 2 的二次缓存检查也可能命中。[缓存并发回填笔记](缓存并发回填.md)

## 回归测试怎样证明 B 和 C 复用了同一次查询

`TestSingleflightCancellationIsolation` 从真实的 `GetTaskByID` 入口发起请求，通过 `taskStore` 接口接入可控的测试仓储。仓储里的 `release` 通道决定何时允许查询成功，`synctest.Wait()` 让测试在取消 A 前能确定其他请求已经运行到等待处。[测试源码](../../internal/service/singleflight_cancellation_test.go)

1. 启动 A，等它进入仓储查询并阻塞，确认回源计数为 1。
2. 启动 B、C 查询同一个 ID，等它们都加入后再取消 A。此时仍未放行查询，断言 A 已经返回 `context.Canceled`。
3. 关闭 `release` 放行查询，断言 B、C 各自得到预期任务，并且最终回源计数仍为 1。最后这个断言可以排除“B、C 重新查库后恰好也成功”的情况。

在 `cloudtask-go` 目录下可以连续运行 100 次，无需启动 PostgreSQL 或 Redis：

```powershell
go test ./internal/service -run '^TestSingleflightCancellationIsolation$' -count=100
```

这条用例曾连续通过 100 次。反向验证时，只把查库参数从 `loadCtx` 换回 A 的 `ctx`，B、C 就都收到了 `context.Canceled`，测试按预期失败。
