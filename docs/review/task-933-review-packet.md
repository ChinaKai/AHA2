# task-933 上下文用量汇总

变更基于 `e232cb3`。首轮 L2 评审范围为 `e232cb3..e1c74f9`，task-935 判定 REQUEST_CHANGES。本工作区按评审反馈修复，等待 task-935 增量复审。

## 迁移与回填

- Schema v174 建立 `backend_session_usage`。每个 task、agent、backend session 有一行，行内保存 token 计数、最近一条参与汇总的 turn sequence 和更新时间。只有旧 session 快照可用时，来源 sequence 可以为空。active、reset 和 superseded 状态从 `backend_sessions` 读取。
- 服务打开数据库时回填历史 session。Claude 每个事务最多处理 256 条带用量的终结 turn，累计值和游标一起提交。重启时跳过已完成的 session，从保存的游标继续。其他后端通过索引读取最近一条用量，优先使用已有 session 快照。
- context 请求发现汇总行缺失、回填未完成或总量校验异常时，按同一套逻辑修复该 session。每页提交后才读下一页，请求超时后可续跑。后续正常请求直接使用已修好的汇总。
- 第一次升级仍要为既有 `turns` 建索引。SQLite 会在建索引期间持有写锁。这里验证了回填事务的分页和恢复，生产库上的建索引耗时及写等待仍待验证。

旧版本继续写入时，`turns.usage_json` 仍会更新，`backend_session_usage` 会停留在回退前的状态。再次升级前，停止使用该库的服务并备份 SQLite 数据库，清空派生汇总以避免 Claude 少计。若要在下一次启动时回填所有 session，同时清除 v174 的迁移标记。已有表和索引会由迁移复用。

```sql
BEGIN IMMEDIATE;
DELETE FROM backend_session_usage;
DELETE FROM schema_migrations WHERE version=174;
COMMIT;
```

适用条件是数据库曾运行 v174，之后又被旧版本写入。测试夹具通过清理同两处并重开数据库验证回填。原始 turns 和 session 数据供重建使用。

## 写入和显示口径

| 项目 | 计算方式 |
| --- | --- |
| Claude | 对同一 session 内的终结 turn 用量求和。总量沿用原公式，缓存写入单独保存并计入面板的缓存显示。 |
| Codex | 使用最近一次持久化的 session 绝对用量。缺少该快照的旧 session 沿用最近一条有用量的 turn。 |
| DSH | context 面板沿用 session 最近上报的 `total_tokens`。任务列表仍按 turn 汇总。 |
| Context gauges | 最新 turn 提供上下文窗口和占用率，session 文件大小来自文件 stat。 |

终结事务同时写入 turn、provider session 快照和用量汇总。重复终结会输掉状态转换。Claude 的旧 turn 用量修订会撤回旧值再写入新值。reset 和 supersede 保留历史行，新 session 使用自己的汇总。DSH 同一 provider 安全域切换模型时沿用现有 session 复用规则。

session 已登记时，面板的历史量和当前量来自各自的汇总行。最新 turn 如果属于历史 session，其用量只计入一次。运行中的最新 turn 可以在响应里显示临时用量。首次执行失败且尚无 provider session 记录时，用量仍保留在原始 turn，面板按已有的最新 turn 回退条件展示。

## task-935 增量修复

候选代码为 `e2f99c9829ea`。评审时以原候选 `e1c74f9` 为增量起点。

- M1 在 `internal/store/data_retention.go` 的 `databaseCatalog` 中，将 `backend_session_usage` 放到 A 类的 `backend_sessions` 旁。目录覆盖测试和保留策略端点测试均通过。
- S1 重启恢复在同一事务内按 task、agent、session 归组。缺行时，从已转为终结状态的 turn 重建。同组 turn 由重建统一计入，已有部分汇总按回填游标决定哪些 turn 直接更新、哪些由下一页读取。回归用例中，两条 turn 用量分别为 7 和 5，恢复和重跑后总量都为 12。将修复前的两个恢复实现文件作为 Go overlay 带回同一用例时，旧实现得到 17。
- S2 新增边界断言，直接比较新旧算法。下列数字均为 `total_tokens`，fixture 的历史汇总为 30，当前汇总为 100。

| 本轮从读路径复核的场景 | 旧值 | 新值 |
| --- | ---: | ---: |
| 最新 turn 尚无 session ID，上报 20 tokens | 50 | 150 |
| 最新 turn 指向未登记的 session，上报 20 tokens | 50 | 150 |
| 最新 turn 属于已重置的历史 session，其 30 tokens 已计入历史 | 60 | 130 |
| 当前 session 已有快照，最新 turn 只有上下文占用 gauge | 30 | 130 |

已有用例也验证了运行中 turn 的临时用量与随后提交的汇总只计一次。task-935 状态卡未附原场景表，上表是本轮按代码和旧算法重新核对的用例。S2 的数值口径仍待 owner 确认。

- S3 回退后再次升级的操作和适用条件见上面的迁移说明。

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

增量候选验证在 Go 1.27.4 Linux/amd64 上完成。

| 命令 | 退出码 |
| --- | --- |
| `go test ./internal/store ./internal/httpapi -run '^Test(DatabaseCatalogCoversSchemaOnce\|HardwareIORetentionEndpoints)$' -count=1` | 0 |
| `go test ./internal/store -run '^Test(RecoverInterrupted\|BackendSessionUsage\|DatabaseCatalogCoversSchemaOnce)' -count=1` | 0 |
| `go test ./internal/httpapi -run '^TestContextMetrics' -count=1` | 0 |
| `go test ./internal/store ./internal/httpapi ./internal/app ./internal/backend -count=1 -json` | 1，只有下表复现的基线失败 |
| `go build ./...` | 0 |
| `go vet ./...` | 0 |

四包全量结果按顶层用例计数。store 342 通过。httpapi 511 通过、1 失败。app 687 通过、2 失败。backend 155 通过、4 跳过。

用 `git archive e232cb3` 导出干净源码后，在副本中分别复跑以下用例。三条基线命令均退出 1，失败诊断与候选相同。

| 基线复跑命令 | 失败诊断 |
| --- | --- |
| `go test ./internal/app -run '^TestProviderAvailabilityMatchesChatRuntime$' -count=1 -json` | 缺少已配置凭据时返回 available |
| `go test ./internal/httpapi -run '^TestPetCoverageLedgersMatchRegistrationsAndEvidence$' -count=1 -json` | `docs/pet-mcp/coverage.tsv` 与扫描输出有差异 |
| `go test ./internal/app -run '^TestOwnerAssistantRollsFailedPetStartBackToDraft$' -count=1 -json` | 启动失败后仍报告旧宠物需求 |

验证范围为四包测试和本地 SQLite 夹具。生产库首次建索引的耗时和写等待仍待验证。

## 可复现的增量补丁

下面包含从 `e1c74f9cd8928f5b721da874d8df5345abe2d9f2` 到 `e2f99c9829eae3848ac4bbcfa86ca37871d90939` 的全部源码和测试改动。从起点检出源码后，将 diff 保存为补丁，使用 `git apply --unidiff-zero` 应用，再运行上面的增量验证命令。

<details>
<summary>展开源码和测试 diff</summary>

```diff
diff --git a/internal/httpapi/agent_context_usage_test.go b/internal/httpapi/agent_context_usage_test.go
index c0112e3..307d383 100644
--- a/internal/httpapi/agent_context_usage_test.go
+++ b/internal/httpapi/agent_context_usage_test.go
@@ -283,0 +284,37 @@ func TestContextMetricsCountsRunningAndHistoricalUsageOnce(t *testing.T) {
+
+func TestContextMetricsSessionAccountingBoundaries(t *testing.T) {
+	const baseline = `{"input_tokens":100}`
+	active := store.SessionUsage{
+		BackendSession: domain.BackendSession{ID: "current", Status: "active", Backend: "claude", ContextUsageJSON: baseline},
+		Counters:       domain.TokenUsage{Input: 100}, Total: 100,
+	}
+	historical := store.SessionUsage{
+		BackendSession: domain.BackendSession{ID: "history", Status: "reset", Backend: "claude", ContextUsageJSON: `{"input_tokens":30}`},
+		Counters:       domain.TokenUsage{Input: 30}, Total: 30, SourceTurnSequence: sql.NullInt64{Int64: 1, Valid: true},
+	}
+	for _, tc := range []struct {
+		name, sessionID string
+		usage           map[string]any
+		current, total  float64
+		legacyTotal     float64
+	}{
+		{"latest turn with no session", "", map[string]any{"input_tokens": 20}, 120, 150, 50},
+		{"latest turn with unknown session", "not-registered", map[string]any{"input_tokens": 20}, 120, 150, 50},
+		{"latest turn belongs to history", "history", map[string]any{"input_tokens": 30}, 100, 130, 60},
+		{"latest turn has a derived gauge only", "current", map[string]any{"context_tokens": 20}, 100, 130, 30},
+	} {
+		t.Run(tc.name, func(t *testing.T) {
+			turn := domain.Turn{Sequence: 2, BackendSessionID: tc.sessionID, Status: domain.TurnSucceeded, Usage: tc.usage}
+			summaries := []store.SessionUsage{historical, active}
+			metrics := contextMetrics(turn, summaries, activeContextSession(summaries))
+			if metrics["history_tokens"] != float64(30) || metrics["current_total_tokens"] != tc.current ||
+				metrics["total_tokens"] != tc.total || metrics["input_tokens"] != tc.total {
+				t.Fatalf("metrics=%v, want history=30, current=%v, total and input=%v", metrics, tc.current, tc.total)
+			}
+			legacy := legacyContextMetrics(turn, []domain.BackendSession{historical.BackendSession, active.BackendSession}, []domain.Turn{turn})
+			if legacy["total_tokens"] != tc.legacyTotal {
+				t.Fatalf("legacy total=%v, want %v", legacy["total_tokens"], tc.legacyTotal)
+			}
+		})
+	}
+}
diff --git a/internal/store/backend_session_usage.go b/internal/store/backend_session_usage.go
index 9f6fbb8..9283d3b 100644
--- a/internal/store/backend_session_usage.go
+++ b/internal/store/backend_session_usage.go
@@ -183,0 +184,13 @@ func updateSessionUsage(ctx context.Context, tx *sql.Tx, taskID, agentID, sessio
+	return updateSessionUsageBatch(ctx, tx, taskID, agentID, sessionID, []sessionUsageChange{
+		{sequence: sequence, previous: previous, current: current},
+	})
+}
+
+type sessionUsageChange struct {
+	sequence          int
+	previous, current map[string]any
+}
+
+// Recovery marks a batch terminal before recording its usage. If the summary
+// needs a rebuild, the scan already sees every terminal turn in that batch.
+func updateSessionUsageBatch(ctx context.Context, tx *sql.Tx, taskID, agentID, sessionID string, changes []sessionUsageChange) error {
@@ -197 +210 @@ func updateSessionUsage(ctx context.Context, tx *sql.Tx, taskID, agentID, sessio
-	if !u.valid() || u.Backend != "claude" || u.cursor.Valid && int64(sequence) > u.cursor.Int64 {
+	if !u.valid() || u.Backend != "claude" {
@@ -204,0 +218,24 @@ func updateSessionUsage(ctx context.Context, tx *sql.Tx, taskID, agentID, sessio
+	advance := false
+	for _, change := range changes {
+		if u.cursor.Valid && int64(change.sequence) > u.cursor.Int64 {
+			advance = true
+			continue
+		}
+		if err := applyClaudeUsageChange(ctx, tx, &u, change); err != nil {
+			return err
+		}
+	}
+	if advance {
+		u.Total = u.Counters.Total(u.Backend)
+		_, err := rebuildSessionUsagePage(ctx, tx, u)
+		return err
+	}
+	if !u.SourceTurnSequence.Valid && !u.cursor.Valid {
+		snapshot := decodeJSON(u.ContextUsageJSON, map[string]any{})
+		u.Counters = domain.ReadTokenUsage(snapshot)
+	}
+	return saveSessionUsage(ctx, tx, u)
+}
+
+func applyClaudeUsageChange(ctx context.Context, tx *sql.Tx, u *SessionUsage, change sessionUsageChange) error {
+	sequence, previous, current := int64(change.sequence), change.previous, change.current
@@ -209,2 +246,2 @@ func updateSessionUsage(ctx context.Context, tx *sql.Tx, taskID, agentID, sessio
-		if !u.SourceTurnSequence.Valid || int64(sequence) > u.SourceTurnSequence.Int64 {
-			u.SourceTurnSequence = sql.NullInt64{Int64: int64(sequence), Valid: true}
+		if !u.SourceTurnSequence.Valid || sequence > u.SourceTurnSequence.Int64 {
+			u.SourceTurnSequence = sql.NullInt64{Int64: sequence, Valid: true}
@@ -212 +249 @@ func updateSessionUsage(ctx context.Context, tx *sql.Tx, taskID, agentID, sessio
-	case len(previous) > 0 && u.SourceTurnSequence.Valid && u.SourceTurnSequence.Int64 == int64(sequence):
+	case len(previous) > 0 && u.SourceTurnSequence.Valid && u.SourceTurnSequence.Int64 == sequence:
@@ -224,5 +261 @@ func updateSessionUsage(ctx context.Context, tx *sql.Tx, taskID, agentID, sessio
-	if !u.SourceTurnSequence.Valid && !u.cursor.Valid {
-		snapshot := decodeJSON(u.ContextUsageJSON, map[string]any{})
-		u.Counters = domain.ReadTokenUsage(snapshot)
-	}
-	return saveSessionUsage(ctx, tx, u)
+	return nil
diff --git a/internal/store/backend_session_usage_test.go b/internal/store/backend_session_usage_test.go
index 904236c..ff43d82 100644
--- a/internal/store/backend_session_usage_test.go
+++ b/internal/store/backend_session_usage_test.go
@@ -312,0 +313,38 @@ func TestBackendSessionUsageResetSupersedeAndRecovery(t *testing.T) {
+
+func TestRecoverInterruptedRebuildsMissingSessionUsageOnce(t *testing.T) {
+	db, task, first, snapshot := sessionUsageTestFixture(t)
+	ctx := t.Context()
+	session := domain.BackendSession{
+		ID: "claude", TaskID: task.ID, AgentID: first.AgentID, WorkspaceID: task.WorkspaceID,
+		Backend: "claude", ModelID: snapshot.ModelID, Status: "active",
+	}
+	if err := db.UpsertBackendSession(ctx, session); err != nil {
+		t.Fatal(err)
+	}
+	first.BackendSessionID = session.ID
+	first.Usage = map[string]any{"input_tokens": 7}
+	if err := db.UpdateTurn(ctx, first, domain.TurnRunning); err != nil {
+		t.Fatal(err)
+	}
+	second := first
+	second.ID, second.Sequence = "second-interrupted", first.Sequence+1
+	second.RoundID = insertLiveInboxTestRound(t, db, task).ID
+	second.Usage = map[string]any{"input_tokens": 5}
+	if err := db.CreateTurn(ctx, second); err != nil {
+		t.Fatal(err)
+	}
+	if _, err := db.db.ExecContext(ctx, `DELETE FROM backend_session_usage WHERE backend_session_id=?`, session.ID); err != nil {
+		t.Fatal(err)
+	}
+	for _, wantTurns := range []int{2, 0} {
+		got, err := db.RecoverInterrupted(ctx, time.Now())
+		if err != nil || got.Turns != wantTurns {
+			t.Fatalf("recovered %+v, err=%v, want %d turns", got, err, wantTurns)
+		}
+		usages, err := db.ListSessionUsageForAgent(ctx, task.ID, first.AgentID)
+		if err != nil || len(usages) != 1 || usages[0].Total != 12 ||
+			usages[0].SourceTurnSequence.Int64 != int64(second.Sequence) {
+			t.Fatalf("session usage=%+v, err=%v, want 12 tokens at sequence %d", usages, err, second.Sequence)
+		}
+	}
+}
diff --git a/internal/store/data_retention.go b/internal/store/data_retention.go
index e7046c5..6c74fab 100644
--- a/internal/store/data_retention.go
+++ b/internal/store/data_retention.go
@@ -30 +30 @@ var databaseCatalog = []databaseCategoryDef{
-		"collaboration_members", "agent_session_handoffs", "runtime_config_snapshots", "backend_sessions",
+		"collaboration_members", "agent_session_handoffs", "runtime_config_snapshots", "backend_sessions", "backend_session_usage",
diff --git a/internal/store/recovery.go b/internal/store/recovery.go
index d43a6da..49bb856 100644
--- a/internal/store/recovery.go
+++ b/internal/store/recovery.go
@@ -40 +40 @@ func (s *Store) RecoverInterrupted(ctx context.Context, now time.Time) (Recovery
-	type recoveredUsage struct {
+	type sessionKey struct {
@@ -42,2 +41,0 @@ func (s *Store) RecoverInterrupted(ctx context.Context, now time.Time) (Recovery
-		sequence                   int
-		usage                      map[string]any
@@ -46 +44 @@ func (s *Store) RecoverInterrupted(ctx context.Context, now time.Time) (Recovery
-	var usages []recoveredUsage
+	usages := make(map[sessionKey][]sessionUsageChange)
@@ -48 +46,2 @@ func (s *Store) RecoverInterrupted(ctx context.Context, now time.Time) (Recovery
-		var item recoveredUsage
+		var key sessionKey
+		var sequence int
@@ -50 +49 @@ func (s *Store) RecoverInterrupted(ctx context.Context, now time.Time) (Recovery
-		if err := rows.Scan(&item.taskID, &item.agentID, &item.sessionID, &item.sequence, &raw); err != nil {
+		if err := rows.Scan(&key.taskID, &key.agentID, &key.sessionID, &sequence, &raw); err != nil {
@@ -55,4 +54,4 @@ func (s *Store) RecoverInterrupted(ctx context.Context, now time.Time) (Recovery
-		if item.sessionID != "" {
-			item.usage = decodeJSON(raw, map[string]any{})
-			if len(item.usage) > 0 {
-				usages = append(usages, item)
+		if key.sessionID != "" {
+			usage := decodeJSON(raw, map[string]any{})
+			if len(usage) > 0 {
+				usages[key] = append(usages[key], sessionUsageChange{sequence: sequence, current: usage})
@@ -66,2 +65,2 @@ func (s *Store) RecoverInterrupted(ctx context.Context, now time.Time) (Recovery
-	for _, item := range usages {
-		if err := updateSessionUsage(ctx, tx, item.taskID, item.agentID, item.sessionID, item.sequence, nil, item.usage); err != nil {
+	for key, changes := range usages {
+		if err := updateSessionUsageBatch(ctx, tx, key.taskID, key.agentID, key.sessionID, changes); err != nil {
```

</details>
