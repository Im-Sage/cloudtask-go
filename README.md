# CloudTask Go

## 项目简介

CloudTask 是一个用 Go 编写的任务管理 API。客户端可以创建任务、按状态分页、带着上次读到的版本修改状态，并从事件表追溯一次变更。这个项目围绕两个问题展开：两个客户端同时修改一个任务时，谁能写入？同一个热点任务的缓存失效时，有多少请求会真正查到数据库？

| 组成 | 技术与用途 |
| --- | --- |
| HTTP 与存储 | Go 1.26、Gin 提供 HTTP 接口，pgx 连接 PostgreSQL 17，Redis 8 缓存任务详情与空值 |
| 运行与交付 | Docker Compose 用于本地开发，Kubernetes 清单用于多副本部署，GitHub Actions 检查代码、测试并构建镜像 |
| 实验 | Go 测试验证事务、版本冲突与缓存行为，k6 测量读取吞吐、尾延迟和回源限流 |

[快速启动](#快速启动) · [API 文档](#api-文档) · [Kubernetes 部署](#kubernetes-部署) · [性能实验](#性能实验)

## 系统架构

```mermaid
flowchart LR
    Client["客户端"] --> Entry["Kubernetes Service"]
    Entry --> Handler["Gin Handler"]
    Local["本地 Compose 端口 8080"] --> Handler
    Handler --> Service["TaskService"]
    Service --> Cache["TaskCache"]
    Cache --> Redis[("Redis")]
    Service --> Repo["TaskRepository"]
    Repo --> PG[("PostgreSQL")]
    Job["Migration Job"] --> PG
```

Kubernetes 的 Service 将请求送到三个 API Pod 中的一个。每个 Pod 内，Handler 解析参数并映射 HTTP 错误，TaskService 决定是否读缓存、合并回源或使缓存失效，Repository 通过 pgxpool 执行 SQL 并管理事务。按 ID 读详情走缓存，按状态查列表直接访问 PostgreSQL，查询按 `id DESC` 排序，对应复合索引 `(status, id DESC)`。[依赖组装](internal/app/app.go) · [路由](internal/handler/router.go) · [列表索引迁移](db/migrations/000002_tasks_status_id.up.sql)

## 核心技术实现

| 场景 | 实现与可观察结果 |
| --- | --- |
| 任务更新与事件 | `PUT` 在同一事务中更新任务、递增版本、写入 `task_updated`。状态变更接口记录 `status_changed` 及新旧状态。事件写入失败时，任务更新一并回滚。 |
| 悲观锁与乐观锁 | 普通 `PATCH` 用 `SELECT … FOR UPDATE` 锁住任务，状态相同就结束事务。乐观锁入口在 `UPDATE` 中同时匹配 ID 和客户端版本，同一旧版本并发提交时只有一个能成功，其余收到 409。 |
| Cache Aside | 详情先查 Redis，未命中再查库，回填任务或空值标记，两者 TTL 均为 10 秒加上不足 60 秒的随机抖动。写操作成功后删除对应缓存，下一次读取重新加载。 |
| 防止旧值回填 | 读请求查库前用 `SET NX` 登记回填令牌。写请求提交并删除缓存后，旧读请求即使晚到，也会因 Lua 校验令牌失败而放弃回填。 |
| 热点合并与限流 | 同一 ID 的并发未命中通过 `singleflight.DoChan` 共享回源。回调先二次查缓存，再经过令牌桶（10 次/秒，突发 5 次）和信号量（10 个并发槽）。令牌耗尽返回 429。共享回源有独立的 3 秒超时，单个客户端可以提前取消等待。 |

[事务与条件更新](internal/repository/task_repository.go) · [读取与限流](internal/service/task_service.go) · [缓存回填](internal/cache/task_cache.go)

## 快速启动

以下命令在仓库根目录 `cloudtask-go` 的 PowerShell 中执行。准备 Docker 和支持 `up --wait` 的 Compose v2，本地回环端口 5432、6379、8080 需可用。

**1. 配置环境并启动依赖。** 从模板创建 `.env.docker`，已有文件可直接使用。

```powershell
if (!(Test-Path .env.docker)) { Copy-Item .env.docker.example .env.docker }
```

编辑 `.env.docker`：将 `POSTGRES_PASSWORD` 和 `DATABASE_URL` 中的密码设为一致的本地开发凭据，填写 `REDIS_PASSWORD`。容器里的数据库主机为 `db:5432`，`REDIS_ADDR` 为 `redis:6379`。若复用数据卷，应填写库中现有角色的密码。[环境模板](.env.docker.example) · [Compose 配置](docker-compose.yml)

```powershell
docker compose --env-file .env.docker config --quiet
docker compose --env-file .env.docker up -d --wait db redis
docker compose --env-file .env.docker exec db psql -U app -d cloudtask -c '\dt'
```

**2. 初始化数据库。** Compose 只挂载数据卷。首次使用空库时执行 v1 建表，再执行 v2 添加列表索引。已经有 `tasks` 和 `task_events` 的库跳过 v1，v2 使用 `CREATE INDEX IF NOT EXISTS`。

```powershell
Get-Content -Raw -Encoding UTF8 db/migrations/000001_init.up.sql | docker compose --env-file .env.docker exec -T db psql -v ON_ERROR_STOP=1 -U app -d cloudtask
Get-Content -Raw -Encoding UTF8 db/migrations/000002_tasks_status_id.up.sql | docker compose --env-file .env.docker exec -T db psql -v ON_ERROR_STOP=1 -U app -d cloudtask
```

**3. 启动 API 并读一次任务列表。** 三个请求依次检查 HTTP 进程、数据库连接和任务表。首次启动的空库应分别返回 `{"status":"ok"}`、`{"status":"ready"}` 和 `[]`。

```powershell
docker compose --env-file .env.docker up -d --build api
$api = 'http://127.0.0.1:8080'
curl.exe -sS "$api/healthz"
curl.exe -sS "$api/readyz"
curl.exe -sS "$api/tasks?status=pending&limit=5&offset=0"
```

如需在宿主机调试，保留 Compose 的数据库与 Redis，将 `.env.example` 复制为 `.env` 并填入相同凭据，使用模板中的回环地址。停止容器 API 后运行 `go run ./cmd/server`。结束实验可执行 `docker compose --env-file .env.docker stop` 保留数据卷。[宿主机环境模板](.env.example)

## API 文档

请求体使用 JSON，路径 ID 为正整数。合法状态为 `pending`、`in_progress` 和 `completed`。任务对象包含 `id`、`title`、`description`、`status`、`version`、`created_at` 和 `updated_at`。

| 方法与路径 | 请求 | 成功响应 |
| --- | --- | --- |
| `POST /tasks` | `title`、`description` 必填，标题最多 200 字符且须含非空白字符 | 201，任务对象，初始状态 `pending`、版本 1 |
| `GET /tasks/:id` | 路径 ID | 200，任务对象 |
| `GET /tasks` | `status=pending&limit=10&offset=0` 为默认参数，`limit` 范围 1–100，`offset ≥ 0` | 200，按 ID 倒序排列的任务数组，空结果为 `[]` |
| `PUT /tasks/:id` | `title`、`status` | 200，更新后的任务对象，含递增后的版本 |
| `PATCH /tasks/:id` | `{"status":"in_progress"}` | 200，`{"message":"更新成功"}` |
| `PATCH /tasks/opm/:id` | `{"status":"completed","expected_version":1}` | 200，`message` 和 `data`，新版本在 `data.version` |
| `DELETE /tasks/:id` | 路径 ID | 200，`{"message":"删除成功"}`，关联事件级联删除 |
| `GET /healthz`、`GET /readyz` | 无 | 200，分别返回 `status: ok` 和 `status: ready`。数据库 Ping 失败时后者返回 503、`{"status":"not_ready"}` |

**复现一次版本冲突。** 创建任务后，保留服务端返回的 ID 和版本。第一次修改得到版本 2，用原请求体再次提交会收到 409。

```powershell
$api = 'http://127.0.0.1:8080'
$body = @{ title = 'Version check'; description = 'Try one stale update' } | ConvertTo-Json
$task = Invoke-RestMethod -Method Post -Uri "$api/tasks" -ContentType 'application/json' -Body $body
$uri = "$api/tasks/opm/$($task.id)"
$change = @{ status = 'completed'; expected_version = $task.version } | ConvertTo-Json
$updated = Invoke-RestMethod -Method Patch -Uri $uri -ContentType 'application/json' -Body $change
$updated.data | Select-Object id, status, version
try {
    Invoke-RestMethod -Method Patch -Uri $uri -ContentType 'application/json' -Body $change
} catch {
    [int]$_.Exception.Response.StatusCode
}
```

任务接口的业务错误按 `{"error":{"code":"TASK_VERSION_CONFLICT","message":"任务状态冲突"}}` 返回。客户端可按下表处理。[请求字段](internal/dto/task_request.go) · [错误映射](internal/handler/task_handler.go)

| HTTP | 业务码 | 触发条件 |
| --- | --- | --- |
| 400 | `INVALID_REQUEST`、`INVALID_ID`、`INVALID_TITLE`、`INVALID_STATUS`、`INVALID_LIMIT`、`INVALID_OFFSET` 等 | 请求体、路径或分页参数校验失败 |
| 404 | `TASK_NOT_FOUND` | 找不到指定任务 |
| 409 | `TASK_VERSION_CONFLICT` | 乐观锁版本冲突，重新 GET 可查看已提交的状态与版本 |
| 429 | `RATE_LIMITED` | 详情读取需要回源，当前实例的令牌已耗尽 |
| 500 | `INTERNAL_ERROR` | 数据库或事务等内部操作失败 |

## Kubernetes 部署

以下步骤面向首次部署到本地 kind 的空库。清单统一使用 `cloudtask-dev` 命名空间，PostgreSQL 通过单副本 StatefulSet 挂载 5 Gi PVC。存储类依赖 `rancher.io/local-path`。已建好的集群可从核对 context 开始。[集群配置](deploy/kind/cluster.yaml) · [资源清单](deploy/k8s/base)

```powershell
kind create cluster --name cloudtask-dev --config deploy/kind/cluster.yaml
kubectl config current-context   # 应为 kind-cloudtask-dev
$base = 'deploy/k8s/base'
$ns = 'cloudtask-dev'
kubectl apply -f "$base/00-namespace.yaml" -f deploy/k8s/kind/storageclass.yaml
```

**Secret 与依赖。** 在当前终端准备 `POSTGRES_PASSWORD`、`REDIS_PASSWORD` 环境变量，以及可读取目标 GHCR 镜像的 `GHCR_USER`、`GHCR_TOKEN`。下列命令使用同一个数据库密码生成连接串。集群内的 PostgreSQL Service 名为 `postgres`。

```powershell
$pgPassword = [uri]::EscapeDataString($env:POSTGRES_PASSWORD)
$dsn = "postgres://app:$pgPassword@postgres:5432/cloudtask?sslmode=disable"
kubectl -n $ns create secret generic postgres-secret --from-literal="POSTGRES_PASSWORD=$env:POSTGRES_PASSWORD"
kubectl -n $ns create secret generic redis-secret --from-literal="REDIS_PASSWORD=$env:REDIS_PASSWORD"
kubectl -n $ns create secret generic cloudtask-app-secret --from-literal="DATABASE_URL=$dsn"
kubectl -n $ns create secret docker-registry ghcr-pull-secret --docker-server=ghcr.io --docker-username="$env:GHCR_USER" --docker-password="$env:GHCR_TOKEN"
kubectl apply -f "$base/01-postgres-config.yaml" -f "$base/02-headless-service.yaml" -f "$base/03-postgres-service.yaml" -f "$base/04-statefulset.yaml"
kubectl apply -f "$base/05-redis-deployment.yaml" -f "$base/06-redis-service.yaml"
kubectl -n $ns rollout status statefulset/postgres
kubectl -n $ns rollout status deployment/redis
```

**Migration Job。** 两个 Job 各自从 ConfigMap 挂载对应的 SQL，用 `psql -v ON_ERROR_STOP=1` 执行。先确认 v1 为 Complete，再运行 v2。已有表的数据库先核对迁移状态，重复运行 v1 会因表已存在而失败。

```powershell
kubectl -n $ns create configmap cloudtask-migration --from-file=db/migrations/000001_init.up.sql
kubectl apply -f "$base/07-migration-job.yaml"
kubectl -n $ns wait --for=condition=complete job/cloudtask-migrate-v1 --timeout=5m
kubectl -n $ns create configmap cloudtask-migration-v2 --from-file=db/migrations/000002_tasks_status_id.up.sql
kubectl apply -f "$base/08-migration-v2-job.yaml"
kubectl -n $ns wait --for=condition=complete job/cloudtask-migrate-v2 --timeout=5m
```

**镜像与 Deployment。** 仓库清单固定使用 `ghcr.io/im-sage/cloudtask-api:sha-cc3fe02`，以 3 个副本滚动发布（`maxSurge: 1`、`maxUnavailable: 0`）。启动与存活探针检查 `/healthz`，就绪探针检查 `/readyz`。通过 ClusterIP Service 转发到本机 18080 后，在另一终端访问 `http://127.0.0.1:18080/tasks` 可验证表和接口。[Deployment 清单](deploy/k8s/base/10-app-deployment.yaml) · [滚动更新与故障排查实录](CloudTask%20API%20部署到%20Kubernetes%20实验记录.md)

```powershell
kubectl apply -f "$base/09-app-config.yaml" -f "$base/10-app-deployment.yaml" -f "$base/11-app-service.yaml"
kubectl -n $ns rollout status deployment/cloudtask-api
kubectl -n $ns get pods -l app=cloudtask-api
kubectl -n $ns port-forward service/cloudtask-api 18080:8080
```

## 测试体系

| 层次 | 覆盖内容 | 执行方式 |
| --- | --- | --- |
| 单元测试 | 配置加载与校验、缓存键、同键请求合并、等待者取消隔离、令牌桶行为 | `go test -count=1 ./...` |
| Race Detector | 在执行默认测试时检测并发读写的数据竞争 | `go test -race -count=1 ./...`，需支持 race 的 Go/CGO 工具链 |
| 集成测试 | 真实 PostgreSQL 上的事务回滚、状态事件与版本冲突，真实 Redis 上的空值、回填令牌及 Cache Aside | 设置测试环境后执行下方命令 |
| CI | 对面向 `main` 的 PR 及 `main`、`v*` 的推送依次运行格式检查、vet、编译、默认与 race 测试、集成测试、镜像构建及容器用户和可执行文件检查。通过后，推送事件可发布镜像到 GHCR。 | [GitHub Actions 工作流](.github/workflows/go-ci.yml) |

集成测试会写数据库和缓存。准备专用 PostgreSQL 库 `cloudtask_test`，在空库按顺序执行两份 `.up.sql`，设置 `TEST_DATABASE_URL` 指向该库，`TEST_REDIS_ADDR` 指向专用 Redis。启用 Redis 认证时同时设置 `TEST_REDIS_USERNAME`、`TEST_REDIS_PASSWORD`。

```powershell
go test -v -count=1 -tags=integration ./internal/repository ./internal/cache ./internal/service
```

## 性能实验

2026-12-12 在本机 Docker Compose 单 API 实例上，用 k6 请求 `GET /tasks/:id`。热缓存场景每档并发运行 3 轮，每轮 5 秒。表中 QPS 取每秒迭代数（每次迭代发一个 GET），P95、P99 取 HTTP 请求耗时，各列分别取三轮中位数。k6 的 HTTP 统计另包含每轮一次预热请求。[脚本](benchmarks/task-read.js) · [逐轮数据与 PostgreSQL 计数](docs/notes/任务读取压测与并发保护实验记录.md)

| 场景 | 并发用户 | QPS | P95 | P99 | 响应 |
| --- | ---: | ---: | ---: | ---: | --- |
| 热点任务 | 10 | 9,813 | 1.51 ms | 1.76 ms | 全部 200 |
| 热点任务 | 50 | 18,655 | 4.26 ms | 5.78 ms | 全部 200 |
| 热点任务 | 100 | 21,539 | 7.91 ms | 10.99 ms | 全部 200 |
| 同一缺失 ID 的空值缓存 | 100 | 22,510 | 7.51 ms | 10.02 ms | 全部 404 |

热点读取从 50 增至 100 个并发用户时，吞吐增加约 15%，P99 从 5.78 ms 升到 10.99 ms。另两组实验观察缓存未命中后，实际有多少流量到达数据库。

| 场景 | 条件 | 观测结果 |
| --- | --- | --- |
| 同一冷 ID 回源 | 清除该任务的缓存后，100 个用户各读一次 | 100 个请求全部返回 200。`tasks` 的 `idx_scan` 从 31 增至 32，`idx_tup_fetch` 从 20 增至 21，本轮只观察到一次索引扫描并取回一行。 |
| 不同冷 ID 限流 | 每次访问新的缺失 ID，每档持续 10 秒 | 5 次/秒时 50 个请求全部返回 404。20 次/秒时 104 个返回 404、97 个返回 429。50 次/秒时仍有 104 个返回 404，另外 397 个返回 429。 |

复现热读可直接使用前面创建的 `$task.id`。复现 `cold` 前清除该 ID 的缓存键 `cloudtask:task:<id>:v2`，复现 `limit` 时每轮选择互不重叠、库中不存在的 ID 区间。

```powershell
k6 run -e MODE=warm -e "ID=$($task.id)" -e VUS=100 ./benchmarks/task-read.js
k6 run -e MODE=limit -e START_ID=1300000000 -e RATE=50 ./benchmarks/task-read.js
```

## 架构限制

- **数据库单实例。** 三个 API Pod 共用一个 PostgreSQL 实例。PVC 保留数据，数据库故障期间各 Pod 的就绪检查仍会失败。Redis 也只有一个副本，失联时详情读请求转入受限流保护的回源路径。
- **并发保护按进程生效。** 每个 Pod 各有一个 singleflight 组、令牌桶与信号量。同一冷 ID 分散到多个 Pod 时可能多次查库，扩容也会提高集群可放行的总回源速率。
- **Bloom 过滤器暂缓启用。** 仓库保留了构建与查询代码，当前启动时注入 `nil`。多副本之间尚未协调过滤器重建和新 ID 同步，提前用阴性结果返回 404 可能挡住已创建的任务。当前缺失 ID 依靠空值缓存与回源限流处理。[启动代码](internal/app/app.go) · [Bloom 实现](internal/cache/task_bloom.go)
- **写后读取存在一致性窗口。** 数据库提交与 Redis 删除分两步完成。若删除失败，服务记录告警，旧缓存可能保留至过期。客户端需要防止旧版本覆盖时应使用乐观锁入口，普通 PUT、PATCH 和删除均不比较客户端版本。

## 技术笔记

| 遇到的问题 | 实验与排查记录 |
| --- | --- |
| 两个客户端读到相同版本，怎样判断谁写入成功？ | [乐观锁、版本返回与并发冲突](docs/notes/optimistic-lock-concurrency-notes.md) |
| 事件插入失败后，怎样确认任务与事件一起回滚？ | [事务与回滚笔记](docs/notes/transaction-notes.md) |
| 读请求晚于写请求结束，会不会把旧任务填回 Redis？ | [缓存并发回填](docs/notes/缓存并发回填.md) |
| 发起回源的客户端先断开，其他等待者还能拿到结果吗？ | [singleflight 回源与请求取消](docs/notes/singleflight回源与请求取消.md) |
| 为什么列表会倒扫主键，加复合索引后怎样验证并迁移？ | [任务列表索引与 Kubernetes 迁移](docs/notes/任务列表索引与Kubernetes迁移.md) |
| 如何区分镜像拉取失败、迁移重复执行与 Pod 尚未就绪？ | [Kubernetes 部署实验记录](CloudTask%20API%20部署到%20Kubernetes%20实验记录.md) |
