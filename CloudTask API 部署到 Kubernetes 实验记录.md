# CloudTask API 部署到 Kubernetes 实验记录

2026-12-11 · 本地 kind 集群 `cloudtask-dev` · 命名空间 `cloudtask-dev`。下文事件时间使用北京时间，原始 JSON 日志保留 UTC（后缀 Z）。

**验收结果**：API 最终运行 `cloudtask-api:step-v2`，3 个副本全部 Ready、全部 Available，`kubectl rollout status` 返回 `deployment "cloudtask-api" successfully rolled out`。Redis 已从故障实验恢复到 1/1。本文把原实验事件与整理记录时补做的请求分别标注。

## 1. 集群与部署

| 项目 | 实际结果 |
|---|---|
| kind | v0.33.0，2 个节点，均为 Ready |
| 控制平面 | `cloudtask-dev-control-plane`，Kubernetes v1.37.0 |
| 工作节点 | `cloudtask-dev-worker`，Kubernetes v1.37.0，三个 API Pod 均在此节点 |
| 节点容器运行时 | 两个节点均为 containerd 2.3.4 |
| API | Deployment `cloudtask-api`，期望 3、已更新 3、Ready 3、Available 3 |
| 入口与探针 | Service `cloudtask-api`，ClusterIP，8080/TCP。启动和存活检查访问 `/healthz`，就绪检查访问 `/readyz` 并检查 PostgreSQL |

**SecurityContext**：在运行中的 API 容器执行 `id` 得到 `uid=10001(app) gid=10001(app) groups=10001(app)`。Pod 清单设置 `runAsNonRoot: true`、`runAsUser: 10001`、`runAsGroup: 10001` 和 `seccompProfile.type: RuntimeDefault`。API 容器设置 `readOnlyRootFilesystem: true`、`allowPrivilegeEscalation: false`、`capabilities.drop: [ALL]`。其中 UID/GID 有运行时实测，其余为清单配置。[Deployment 清单](deploy/k8s/base/10-app-deployment.yaml)

## 2. 数据库迁移

| 迁移 | Job 与数据库证据 |
|---|---|
| v1 初始化 | 12 月 5 日第三次创建的 Job（UID 前缀 `9fc14329`）于 22:06:07 出现 Completed。随后第四次同名 Job（`a8d60b22`）重复建表，日志报 `relation "tasks" already exists`。本次采集时显示的 Failed、0/1 属于第四次执行；当前数据库可正常查询任务。 |
| v2 索引 | `cloudtask-migrate-v2` 为 Complete、1/1，耗时 7 秒。查询 `pg_indexes` 确认 `idx_tasks_status_id` 已建立，定义见下。 |

```sql
CREATE INDEX idx_tasks_status_id ON public.tasks USING btree (status, id DESC)
```

同一次查询还返回了主键索引 `tasks_pkey` 及 `idx_task_status_created_at`。v1 的历次 UID、认证失败和重复执行记录见本地《CloudTask 容器与 Kubernetes 学习笔记》。

## 3. HTTP 接口与跨副本读取

**CRUD 复测**使用当前 `step-v2` 镜像和实验数据库，新建专用任务 2，保留原实验任务 1。前五条请求发给同一 Pod 内临时监听回环端口的 API 进程；最后一条由该 Pod 的常驻 API 独立复核。

| 请求 | 实际响应 | 校验点 |
|---|---|---|
| POST /tasks | 201 | id=2，标题 k8s-record-recheck，pending，version=1 |
| GET /tasks/2 | 200 | 返回同一任务及版本 |
| PUT /tasks/2 | 200 | 标题改为 k8s-record-updated，in_progress，version=2 |
| PATCH /tasks/opm/2 | 409，TASK_VERSION_CONFLICT | 实际版本为 2，故意传入 expected_version=999999 |
| DELETE /tasks/2 | 200，删除成功 | 清理本次专用任务 |
| GET /tasks/2 | 404，TASK_NOT_FOUND | 删除后再次查询，返回“任务不存在” |

**多副本共享复测**：分别在下列 Pod 中请求本容器的 `127.0.0.1:8080/tasks/1`，避免连续两次请求恰好由同一副本处理。

| 实际响应的 Pod | HTTP | id | title | status | version |
|---|---:|---:|---|---|---:|
| cloudtask-api-79fc4d4c67-2gzdj | 200 | 1 | Kubernetes deployment test | completed | 3 |
| cloudtask-api-79fc4d4c67-wvbqk | 200 | 1 | Kubernetes deployment test | completed | 3 |

两份响应中的 description 均为 `Step 7 integration verification`，updated_at 均为 `2026-12-11T07:08:35.003291Z`。PostgreSQL 查询也返回 `1 | completed | 3`。

## 4. Pod 自愈与滚动更新

**自愈（原实验事件）**：15:24:55，旧 Pod `cloudtask-api-67c5bddb9b-44zvj` 出现 Killing；15:24:58，同一 ReplicaSet 创建 `cloudtask-api-67c5bddb9b-bnn82`；15:25:41，新容器出现 Started。**停止旧容器到创建替代 Pod 为 3 秒，到新容器启动为 46 秒**。后续快照确认新 Pod 达到 1/1 Running；未留存首次 Ready 的精确时间，46 秒是恢复到 Started 的用时。

**滚动更新（原实验事件）**：目标 3 副本，`maxSurge: 1`、`maxUnavailable: 0`。旧镜像为 `ghcr.io/im-sage/cloudtask-api:sha-cc3fe02`，最终镜像为 `cloudtask-api:step-v2`。

| 北京时间 | 控制器记录 |
|---|---|
| 15:46:39 | 错误镜像 `cloudtask-api:step:v2` 的 RS `7564cd895d` 扩到 1；Pod 为 InvalidImageName，原版 3 个副本仍然就绪。 |
| 15:57:08–15:57:11 | 错误 RS 缩到 0，正确 RS `79fc4d4c67` 从 0 扩到 1。 |
| 15:58:04–15:59:15 | 旧 RS `67c5bddb9b` 依次从 3 缩到 2、1；新 RS 依次从 1 扩到 2、3。 |
| 16:01:00 | 旧 RS 从 1 缩到 0。验收快照为新 RS 3/3、两个旧 RS 均为 0，rollout 成功。 |

工作区清单仍引用 GHCR 的 `sha-cc3fe02`；`kubectl set image` 改的是集群对象。用该清单再次 apply 时，镜像会按清单设置。

## 5. 优雅关闭与 Redis 降级

**SIGTERM 实际日志（补测）**：历史 Pod 的 Killing 事件只证明 kubelet 发起停止。为采集应用如何响应，在当前 API 容器中用同一二进制启动独立回环监听进程，向其发送 SIGTERM，捕获到以下原始输出。该次信号只发给临时进程。

```json
{"time":"2026-12-11T08:18:45.413535673Z","level":"INFO","msg":"收到退出信号，开始关闭服务","component":"app"}
{"time":"2026-12-11T08:18:45.413708184Z","level":"INFO","msg":"HTTP 服务已关闭","component":"app"}
```

**原 Redis 故障实验**：Redis Deployment 缩为 0 后，EndpointSlice `redis-r89n9` 的 ENDPOINTS 显示 `<unset>`。16:12:44–16:12:45，API Pod `2gzdj` 对任务 1 连续记录“读取任务缓存失败”“二次读取任务缓存失败”“领取缓存回填令牌失败”，错误均为 `context deadline exceeded`。原请求的 HTTP 响应未留存。

**降级响应补测**：将临时 API 进程的 Redis 地址指向不可达的 `127.0.0.1:1`，保留真实 PostgreSQL 连接。启动日志报告“Redis 服务不可用，继续使用数据库”。随后 `GET /tasks/1` **返回 HTTP 200**，响应含 `id=1, status=completed, version=3`。同一请求记录了：

```json
{"time":"2026-12-11T08:18:43.467207928Z","level":"WARN","msg":"读取任务缓存失败","component":"service","task_id":1,"error":"context deadline exceeded"}
```

这次补测同时观察到了缓存失败和业务读取成功。采集结束时 Redis Deployment 已恢复到 1/1。

## 6. 遇到的问题与处理

| 现象 | 怎样定位 | 处理与结果 |
|---|---|---|
| Deployment 被 API Server 拒绝 | 服务端严格 dry-run 报 unknown field；终止宽限期和安全字段位于错误层级。 | 调整 Pod 与容器的 securityContext，资源限制放入 API 容器；再次 dry-run 通过。创建 Deployment 前还要确认同命名空间的 ConfigMap 已存在。 |
| 私有 GHCR 镜像拉取返回 403，发布超过进度期限 | 三个 Pod 均未启动。对比 Secret 更新时间、节点拉取日志；本机 docker pull 成功后，再用集群实际凭据验证包的拉取授权和目标镜像清单。 | 更新 `ghcr-pull-secret` 后两项授权检查返回 200，随后出现 Pulled（下载约 3 分 24 秒），最终 3/3。进度超时本身不会修复凭据。 |
| v1 Job 当前 Failed，但数据库已有表 | 按 Job UID 区分四次运行，查 Pod 日志和表。曾出现密码认证失败，最终一次是重复建表。 | 保留已成功的初始化数据，使用后续 v2 Job 加索引，并查询 pg_indexes 验证。 |
| 新 Pod 显示 InvalidImageName | 对照 Deployment、RS 和本机标签，发现 `step:v2` 多了一个冒号。 | 改成已导入节点的 `step-v2`，原版副本在新版就绪后逐步退出。 |
| 节点已有 step-v2，kind load 仍提示 loading | Docker 显示索引摘要前缀 `52e043301839`，crictl 显示镜像 ID 前缀 `e7b390de482b`；在节点用 ctr 查索引与本机一致。 | 按标签和索引摘要确认节点缓存，Deployment 以 IfNotPresent 使用该镜像。 |
| 查不到预期的 Pod | describe 曾漏写命名空间；Redis 故障实验的标签一度写成 `app=reids`。 | 使用 `-n cloudtask-dev` 和 `app=redis`；结合 EndpointSlice 判断 Service 是否有后端。 |
