# task-933 上下文用量汇总

变更基于 `e232cb3`，在 `aha/task_933_f89920` 上等待独立 L2 评审。

## 迁移与回填

- Schema v174 建立 `backend_session_usage`。每个 task、agent、backend session 有一行，行内保存 token 计数、最近一条参与汇总的 turn sequence 和更新时间。只有旧 session 快照可用时，来源 sequence 可以为空。active、reset 和 superseded 状态从 `backend_sessions` 读取。
- 服务打开数据库时回填历史 session。Claude 每个事务最多处理 256 条带用量的终结 turn，累计值和游标一起提交。重启时跳过已完成的 session，从保存的游标继续。其他后端通过索引读取最近一条用量，优先使用已有 session 快照。
- context 请求发现汇总行缺失、回填未完成或总量校验异常时，按同一套逻辑修复该 session。每页提交后才读下一页，请求超时后可续跑。后续正常请求直接使用已修好的汇总。
- 第一次升级仍要为既有 `turns` 建索引。SQLite 会在建索引期间持有写锁。这里验证了回填事务的分页和恢复，生产库上的建索引耗时及写等待仍待验证。

## 写入和显示口径

| 项目 | 计算方式 |
| --- | --- |
| Claude | 对同一 session 内的终结 turn 用量求和。总量沿用原公式，缓存写入单独保存并计入面板的缓存显示。 |
| Codex | 使用最近一次持久化的 session 绝对用量。缺少该快照的旧 session 沿用最近一条有用量的 turn。 |
| DSH | context 面板沿用 session 最近上报的 `total_tokens`。任务列表仍按 turn 汇总。 |
| Context gauges | 最新 turn 提供上下文窗口和占用率，session 文件大小来自文件 stat。 |

终结事务同时写入 turn、provider session 快照和用量汇总。重复终结会输掉状态转换。Claude 的旧 turn 用量修订会撤回旧值再写入新值。reset 和 supersede 保留历史行，新 session 使用自己的汇总。DSH 同一 provider 安全域切换模型时沿用现有 session 复用规则。

session 已登记时，面板的历史量和当前量来自各自的汇总行。最新 turn 如果属于历史 session，其用量只计入一次。运行中的最新 turn 可以在响应里显示临时用量。首次执行失败且尚无 provider session 记录时，用量仍保留在原始 turn，面板按已有的最新 turn 回退条件展示。

## 代码与验证

- `internal/domain/token_usage.go` 定义用量计数和原有总量公式。
- `internal/store/backend_session_usage.go` 和 `internal/store/migrations.go` 负责建表、回填、修复和读写。写入入口位于 `internal/store/tasks.go`、`internal/store/conversation.go`、`internal/store/recovery.go` 和 `internal/app/service.go`。
- `internal/httpapi/task_handlers.go` 用 session 行汇总 context 指标。正常请求对 `turns` 的读取限于最新 round 和指定 agent 的最新 turn。
- `internal/store/backend_session_usage_test.go` 覆盖迁移续跑、缺失和损坏行修复、三种后端口径、重复和修订、回滚、reset、supersede 和重启恢复。
- `internal/httpapi/agent_context_usage_test.go` 用 2,048 条历史 turn，每条 4,096 字符的 prompt，比对升级后的完整 `context` JSON 与旧算法，并记录正常请求、修复请求和修复后的 SQL。`internal/httpapi/server_test.go` 保留 session 历史和重置行为的断言。

| 命令 | 退出码 |
| --- | --- |
| `go test ./internal/store ./internal/app ./internal/httpapi ./internal/backend -run 'Test(BackendSessionUsage\|RecoverInterrupted\|TurnUsage\|AgentSession\|MainTurnResetsSession\|DSH.*Session\|DSH.*Usage\|AgentContext\|ContextMetrics\|TaskTotalTokens\|.*RuntimeContext\|.*SessionArtifact)' -count=1` | 0 |
| `go vet ./...` | 0 |
| `go build ./...` | 0 |

本次验证范围是定向用例和本地 SQLite 夹具。真实飞书租户和 3.9 GB 生产规模数据库压测在本次范围之外。
