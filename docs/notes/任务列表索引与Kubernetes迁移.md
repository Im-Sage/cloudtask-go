# CloudTask 学习笔记 · 任务列表索引与 Kubernetes 迁移

这次改动始于一个问题：任务列表按 `id DESC` 分页，已有索引却按 `created_at DESC` 排列。下面先用实际执行计划说明 PostgreSQL 怎样取这一页数据，再记录如何把新索引作为 `000002` 迁移交付到不同环境。

## 一、为任务列表选择索引

### 从接口实际执行的 SQL 出发

`GetAllTasks` 在指定状态内按 ID 倒序返回任务。用下面的 SQL 可以在测试库查看它查询第一页时的执行计划。[Repository 源码](../../internal/repository/task_repository.go)

```sql
EXPLAIN (ANALYZE, BUFFERS)
SELECT id, title, description, status, created_at, updated_at, version
FROM tasks
WHERE status = 'pending'
ORDER BY id DESC
LIMIT 10 OFFSET 0;
```

| 可选索引 | 如何得到这一页 |
| --- | --- |
| 主键 `tasks_pkey (id)` | 从最大 ID 往回读，逐条检查状态，凑够 10 条就停。目标状态越稀少，可能跳过的行就越多。 |
| `(status, created_at DESC)` | 可以定位到某一状态，但组内按创建时间排列。要得到最大的 10 个 ID，还需比较匹配行的 ID。 |
| 新索引 `(status, id DESC)` | 直接定位到目标状态，再沿着组内的 ID 倒序取 10 条。三种状态共用一个索引。 |

这也解释了为什么保留原 SQL。接口约定按 ID 倒序，把排序列改成创建时间会改变用户看到的结果。新索引同时对应 `WHERE` 和 `ORDER BY`。翻到很深的页时，`OFFSET` 指定的匹配记录仍需跳过。

### 如何读这次实测

本地 Compose 测试库有 10,000 条任务，其中 `pending` 6,000 条、`in_progress` 3,000 条、`completed` 1,000 条。

- 查 `pending` 首页时，计划出现 `Index Scan Backward using tasks_pkey`、`Rows Removed by Filter: 8`，实际返回 10 条。数据库读了 18 条任务，过滤后剩余任务仍按 ID 倒序，因此无需独立的 `Sort`。
- 新索引存在后，再查 `in_progress` 首页，优化器仍选择主键倒扫，过滤 23 条、返回 10 条。索引是否建好查数据库目录，某条查询是否用了它查执行计划。
- 一次实验把 `in_progress` 写成了 `in_process`。计划中出现 `Sort Key: id DESC`，但 `actual ... rows=0`。这次查询适合观察计划结构，不能用来衡量排序 3,000 条任务的开销。

### 为什么单独建 000002

已有数据库执行过 `000001`。新增迁移让它可以直接从版本 1 升到版本 2。升级和回滚各对应一项结构变化。

| 方向 | SQL | 效果 |
| --- | --- | --- |
| [000002 升级](../../db/migrations/000002_tasks_status_id.up.sql) | `CREATE INDEX IF NOT EXISTS idx_tasks_status_id ON tasks (status, id DESC);` | 为已有任务建立索引，写入新任务时由 PostgreSQL 自动维护。 |
| [000002 回滚](../../db/migrations/000002_tasks_status_id.down.sql) | `DROP INDEX idx_tasks_status_id;` | 删除这个索引，保留任务数据。 |

`IF NOT EXISTS` 按名称判断。若此前手动建过同名索引，要核对定义中的表、列和排序方向。回滚脚本也会删除这个手动建立的同名索引。

## 二、让 CI 和 Kubernetes 应用同一次迁移

| 环境 | 如何执行 |
| --- | --- |
| 本地 Compose 已有库 | 在已完成基线迁移的数据库上单独执行 `000002`。[README 本地步骤](../../README.md) |
| CI 临时库 | 每次从空库开始，按补零的文件名顺序执行所有 `*.up.sql`，任一迁移失败就结束该步骤。[CI 配置](../../.github/workflows/go-ci.yml) |
| Kubernetes 持久库 | 空库先运行 v1，等建表成功再运行 v2。已完成基线迁移的库直接运行 v2。Job 文件名前的编号不会建立执行依赖。[v1 Job](../../deploy/k8s/base/07-migration-job.yaml) · [v2 Job](../../deploy/k8s/base/08-migration-v2-job.yaml) |

### v2 Job 从创建到完成

1. **准备 SQL。** 用本地迁移文件创建 ConfigMap `cloudtask-migration-v2`。键是 `000002_tasks_status_id.up.sql`，值是文件内容。
2. **创建 Pod。** 首次 `kubectl apply` 创建 `cloudtask-dev` 命名空间中的 Job `cloudtask-migrate-v2`。Job 控制器根据 `spec.template` 创建迁移 Pod，调度器选择运行节点。
3. **挂载文件。** Pod 的 `volumes` 把 ConfigMap 声明为名叫 `migrations` 的卷。容器的 `volumeMounts` 引用同一卷名，将其只读挂载到 `/migrations`。容器这时可以打开 `/migrations/000002_tasks_status_id.up.sql`。
4. **连接数据库。** 迁移容器使用 `postgres:17` 镜像运行 `psql`。它以 `app` 用户通过 `postgres:5432` Service 连接集群中的 `cloudtask` 数据库。库名和用户名来自 `postgres-config`，密码来自 `postgres-secret`。
5. **执行并退出。** `psql -v ON_ERROR_STOP=1 -f /migrations/000002_tasks_status_id.up.sql` 将 SQL 交给 PostgreSQL 执行。索引保存在数据库的数据卷上，迁移 Pod 结束后仍可使用。
6. **报告结果。** 成功时 Pod 进入 `Succeeded`，Job 标记为 `Complete`。SQL 出错时 `psql` 返回非零退出码。清单设置了 `restartPolicy: Never`，Job 控制器可以创建新 Pod 重试，重试受 `backoffLimit: 3` 和整个 Job 的 300 秒期限约束。

### 从 PowerShell 运行并验证

在 `cloudtask-go` 目录执行。先确认当前上下文指向目标开发集群，且该环境的 `tasks` 表已存在。

```powershell
kubectl config current-context
kubectl create configmap cloudtask-migration-v2 -n cloudtask-dev --from-file=.\db\migrations\000002_tasks_status_id.up.sql --dry-run=client -o yaml | kubectl apply -f -
kubectl apply -f .\deploy\k8s\base\08-migration-v2-job.yaml
kubectl wait -n cloudtask-dev --for=condition=complete job/cloudtask-migrate-v2 --timeout=5m
kubectl logs -n cloudtask-dev job/cloudtask-migrate-v2
```

`wait` 观察已提交的 Job。命令拼错或终端等待超时，都可以用 `kubectl get job cloudtask-migrate-v2 -n cloudtask-dev` 查看集群里的实际状态。对已完成的同名 Job 再次应用相同清单，不会触发新一轮迁移。

最后直接从 Kubernetes 的 PostgreSQL Pod 查询索引定义。此命令核对的是集群数据库；本地 Compose 库的执行计划属于另一套环境。

```powershell
kubectl exec -n cloudtask-dev postgres-0 -- psql -U app -d cloudtask -c "SELECT indexdef FROM pg_indexes WHERE schemaname = 'public' AND tablename = 'tasks' AND indexname = 'idx_tasks_status_id';"
```

预期返回一行，包含 `ON public.tasks USING btree (status, id DESC)`。Job 日志可以说明脚本是否执行成功，这条查询可以确认最终索引定义。

### 附记：同次检查中修正的事务错误处理

任务状态更新通过 `SELECT ... FOR UPDATE` 读取旧状态。对 `Scan(&oldStatus)` 的返回值，应依次处理：遇到 `pgx.ErrNoRows` 返回“任务不存在”，遇到其他非空错误返回读取失败，读取成功后才比较 `oldStatus == newStatus`。这样即使查询失败、目标变量仍是空字符串，也不会进入“状态未变化”的提交分支。[ChangeStatus 实现](../../internal/repository/task_repository.go)
