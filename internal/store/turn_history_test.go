package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

type historyFixture struct {
	t        *testing.T
	ctx      context.Context
	database *Store
	task     domain.Task
	message  string
	next     int
}

func newHistoryFixture(t *testing.T) *historyFixture {
	t.Helper()
	ctx := context.Background()
	database := openCurrentSchemaTestStore(t, ctx)
	task := createStoreTestTask(t, database)
	message := domain.Message{ID: domain.NewID("message"), TaskID: task.ID, Role: "user", Sender: "owner", Content: "go", CreatedAt: time.Now().UTC()}
	if err := database.AddMessage(ctx, message); err != nil {
		t.Fatal(err)
	}
	return &historyFixture{t: t, ctx: ctx, database: database, task: task, message: message.ID}
}

// turn stores the next Turn of the Task. stalled_at, which the insert does
// not write, is applied afterwards together with a later phase time.
func (f *historyFixture) turn(id, agentID, roundID string, status domain.TurnStatus, edit func(*domain.Turn)) domain.Turn {
	f.t.Helper()
	f.next++
	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC).Add(time.Duration(f.next) * time.Minute)
	item := domain.Turn{
		ID: id, TaskID: f.task.ID, AgentID: agentID, Sequence: f.next, RoundID: roundID,
		InputMessageID: f.message, Status: status, RuntimeConfigSnapshotID: f.task.RuntimeConfigSnapshotID,
		QueuedAt: base, Attempt: 1, Required: true,
		Instruction:    "instruction " + id + strings.Repeat("i", 3000),
		PromptSnapshot: "prompt " + id + strings.Repeat("p", 9000),
		Result:         "result " + id, InboxBatchID: "batch-" + id,
		Usage: map[string]any{"input_tokens": float64(f.next)},
	}
	if status.Terminal() {
		item.FinishedAt = base.Add(30 * time.Second)
	}
	var stalledAt time.Time
	if edit != nil {
		edit(&item)
		stalledAt = item.StalledAt
	}
	if err := f.database.CreateTurn(f.ctx, item); err != nil {
		f.t.Fatal(err)
	}
	if !stalledAt.IsZero() {
		if _, err := f.database.db.ExecContext(f.ctx, `UPDATE turns SET stalled_at=?,context_ready_at=? WHERE id=?`,
			timeString(stalledAt), timeString(base.Add(time.Second)), id); err != nil {
			f.t.Fatal(err)
		}
	}
	stored, err := f.database.Turn(f.ctx, id)
	if err != nil {
		f.t.Fatal(err)
	}
	return stored
}

func withoutPrompts(turns []domain.Turn) []domain.Turn {
	result := make([]domain.Turn, 0, len(turns))
	for _, item := range turns {
		item.Instruction, item.PromptSnapshot = "", ""
		result = append(result, item)
	}
	return result
}

func turnIDs(turns []domain.Turn) []string {
	ids := make([]string, 0, len(turns))
	for _, item := range turns {
		ids = append(ids, item.ID)
	}
	return ids
}

func TestTurnProjectionColumnsKeepScanTurnOrder(t *testing.T) {
	t.Parallel()
	full := strings.Split(turnColumns, ",")
	light := strings.Split(turnColumnsWithoutPrompts, ",")
	outline := strings.Split(turnOutlineColumns, ",")
	if len(light) != len(full) || len(outline) != len(full) {
		t.Fatalf("columns full=%d light=%d outline=%d", len(full), len(light), len(outline))
	}
	for index, column := range full {
		want := column
		if column == "instruction" || column == "prompt_snapshot" {
			want = "''"
		}
		if light[index] != want {
			t.Fatalf("light column %d = %q, want %q", index, light[index], want)
		}
		// The outline reads a column only up to title, and never a wide one.
		if outline[index] != column && !strings.HasPrefix(outline[index], "'") && outline[index] != "0" && outline[index] != "NULL" {
			t.Fatalf("outline column %d = %q, want %q or a constant", index, outline[index], column)
		}
		if outline[index] == column && slices.Index(full, column) > slices.Index(full, "title") {
			t.Fatalf("outline reads %q, stored after the wide columns", column)
		}
	}
	for _, wide := range []string{"result", "error", "instruction", "prompt_snapshot", "usage_json", "inbox_batch_id"} {
		if slices.Contains(outline, wide) {
			t.Fatalf("outline reads %s", wide)
		}
	}
}

// Every projection returns the same Turns ListTurns does, minus the fields it
// documents as left out.
func TestLightTurnReadsMatchListTurns(t *testing.T) {
	t.Parallel()
	f := newHistoryFixture(t)
	if _, err := f.database.FirstTurn(f.ctx, f.task.ID); err != sql.ErrNoRows {
		t.Fatalf("FirstTurn without Turns err=%v", err)
	}
	if _, err := f.database.LatestTurn(f.ctx, f.task.ID); err != sql.ErrNoRows {
		t.Fatalf("LatestTurn without Turns err=%v", err)
	}
	for index := range 12 {
		status := domain.TurnSucceeded
		if index%4 == 3 {
			status = domain.TurnFailed
		}
		f.turn(fmt.Sprintf("light-%02d", index), []string{"main", "sub-001"}[index%2], fmt.Sprintf("round-%d", index/3), status, func(item *domain.Turn) {
			item.Title, item.Error, item.WaitingReason = "title", "error", "reason"
			if index == 5 {
				item.StalledAt = item.QueuedAt.Add(time.Second)
			}
		})
	}
	all, err := f.database.ListTurns(f.ctx, f.task.ID)
	if err != nil || len(all) != 12 {
		t.Fatalf("ListTurns=%d err=%v", len(all), err)
	}
	expected := withoutPrompts(all)
	light, err := f.database.ListTurnsWithoutPrompts(f.ctx, f.task.ID)
	if err != nil || !reflect.DeepEqual(light, expected) {
		t.Fatalf("ListTurnsWithoutPrompts differs: err=%v\n got=%#v\nwant=%#v", err, light, expected)
	}
	fullJSON, _ := json.Marshal(all)
	lightJSON, _ := json.Marshal(light)
	if string(fullJSON) != string(lightJSON) {
		t.Fatalf("serialized Turns differ:\n%s\n%s", fullJSON, lightJSON)
	}
	recent, err := f.database.ListRecentTurns(f.ctx, f.task.ID, 5)
	if err != nil || !reflect.DeepEqual(recent, expected[7:]) {
		t.Fatalf("ListRecentTurns=%v err=%v", turnIDs(recent), err)
	}
	if recent, err := f.database.ListRecentTurns(f.ctx, f.task.ID, 50); err != nil || !reflect.DeepEqual(recent, expected) {
		t.Fatalf("ListRecentTurns(50)=%v err=%v", turnIDs(recent), err)
	}
	if latest, err := f.database.LatestTurn(f.ctx, f.task.ID); err != nil || !reflect.DeepEqual(latest, expected[11]) {
		t.Fatalf("LatestTurn=%#v err=%v", latest, err)
	}
	if first, err := f.database.FirstTurn(f.ctx, f.task.ID); err != nil || !reflect.DeepEqual(first, expected[0]) {
		t.Fatalf("FirstTurn=%#v err=%v", first, err)
	}
	if previous, err := f.database.PreviousAgentTurn(f.ctx, f.task.ID, "main", 11); err != nil || !reflect.DeepEqual(previous, expected[8]) {
		t.Fatalf("PreviousAgentTurn=%#v err=%v", previous, err)
	}
	if _, err := f.database.PreviousAgentTurn(f.ctx, f.task.ID, "main", 1); err != sql.ErrNoRows {
		t.Fatalf("PreviousAgentTurn before the first Turn err=%v", err)
	}
	outlines, err := f.database.ListTurnOutlines(f.ctx, f.task.ID)
	if err != nil || len(outlines) != len(all) {
		t.Fatalf("ListTurnOutlines=%d err=%v", len(outlines), err)
	}
	for index, item := range all {
		want := domain.Turn{
			ID: item.ID, TaskID: item.TaskID, AgentID: item.AgentID, Sequence: item.Sequence,
			InputMessageID: item.InputMessageID, Status: item.Status, WaitingReason: item.WaitingReason,
			BackendSessionID: item.BackendSessionID, RuntimeConfigSnapshotID: item.RuntimeConfigSnapshotID,
			QueuedAt: item.QueuedAt, QueuedAtMS: item.QueuedAtMS, PreparedAt: item.PreparedAt, PreparedAtMS: item.PreparedAtMS,
			StartedAt: item.StartedAt, StartedAtMS: item.StartedAtMS, FinishedAt: item.FinishedAt, FinishedAtMS: item.FinishedAtMS,
			ExitCode: item.ExitCode, RoundID: item.RoundID, ParentTurnID: item.ParentTurnID, Attempt: item.Attempt,
			Generation: item.Generation, Required: item.Required, Title: item.Title, Usage: map[string]any{},
		}
		if !reflect.DeepEqual(outlines[index], want) {
			t.Fatalf("outline %d:\n got=%#v\nwant=%#v", index, outlines[index], want)
		}
	}
}

// A history shaped like a long-lived Task: the prompt history must hold the
// Turns every prompt consumer selects and nothing from the bulk of history.
func TestTurnHistoryForPromptIsBoundedAndComplete(t *testing.T) {
	t.Parallel()
	f := newHistoryFixture(t)
	// Old abnormal Turns: one under a round the conversation still shows, one
	// without a round shown by its own ID, and one nobody shows.
	f.turn("old-failed-shown", "main", "round-shown", domain.TurnFailed, func(item *domain.Turn) { item.Error = "shown failure" })
	f.turn("old-interrupted-shown", "sub-001", "round-shown", domain.TurnInterrupted, nil)
	f.turn("old-roundless", "main", "", domain.TurnInterrupted, nil)
	f.turn("old-failed-hidden", "main", "round-hidden", domain.TurnFailed, nil)
	f.turn("old-succeeded-shown", "main", "round-shown", domain.TurnSucceeded, nil)
	for index := range 40 {
		f.turn(fmt.Sprintf("bulk-%02d", index), "main", fmt.Sprintf("round-bulk-%02d", index), domain.TurnSucceeded, nil)
	}
	// Twelve diagnostic Turns of main; only the latest ten count. The two
	// stalled ones end cleanly, so only stalled_at selects them.
	for index := range 12 {
		status := domain.TurnBlocked
		edit := func(item *domain.Turn) {}
		switch index % 3 {
		case 1:
			status = domain.TurnSucceeded
			edit = func(item *domain.Turn) { item.Attempt = 2 }
		case 2:
			status = domain.TurnSucceeded
			edit = func(item *domain.Turn) { item.StalledAt = item.QueuedAt.Add(time.Minute) }
		}
		f.turn(fmt.Sprintf("diag-%02d", index), "main", fmt.Sprintf("round-diag-%02d", index), status, edit)
	}
	f.turn("sub-diag", "sub-001", "round-sub", domain.TurnFailed, nil)
	f.turn("latest-finished-main", "main", "round-previous", domain.TurnSucceeded, nil)
	f.turn("sub-after", "sub-001", "round-previous", domain.TurnSucceeded, nil)
	// A restart left the previous main Turn interrupted without a finish
	// time, so the latest finished main Turn is an older one.
	f.turn("prior-main", "main", "round-current", domain.TurnInterrupted, func(item *domain.Turn) { item.FinishedAt = time.Time{} })
	f.turn("current-round-sub", "sub-001", "round-current", domain.TurnFailed, nil)
	current := f.turn("current", "main", "round-current", domain.TurnPreparing, nil)
	f.turn("later-round", "sub-002", "round-current", domain.TurnQueued, nil)

	history, err := f.database.TurnHistoryForPrompt(f.ctx, current, []string{"round-shown", "old-roundless", "round-bulk-39", "round-shown", ""})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"old-failed-shown", "old-interrupted-shown", "old-roundless",
		"diag-03", "diag-04", "diag-05", "diag-06", "diag-07", "diag-08", "diag-09", "diag-10", "diag-11",
		"latest-finished-main", "prior-main", "current-round-sub", "current", "later-round",
	}
	if got := turnIDs(history); !reflect.DeepEqual(got, want) {
		t.Fatalf("history=%v\nwant  =%v", got, want)
	}
	all, err := f.database.ListTurns(f.ctx, f.task.ID)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]domain.Turn{}
	for _, item := range withoutPrompts(all) {
		byID[item.ID] = item
	}
	for _, item := range history {
		if !reflect.DeepEqual(item, byID[item.ID]) {
			t.Fatalf("history Turn %s differs from ListTurns:\n got=%#v\nwant=%#v", item.ID, item, byID[item.ID])
		}
	}

	// A sub Agent's history takes its own previous Turn and diagnostics.
	sub, err := f.database.Turn(f.ctx, "current-round-sub")
	if err != nil {
		t.Fatal(err)
	}
	history, err = f.database.TurnHistoryForPrompt(f.ctx, sub, nil)
	if err != nil {
		t.Fatal(err)
	}
	want = []string{"old-interrupted-shown", "sub-diag", "latest-finished-main", "sub-after", "prior-main", "current-round-sub", "current", "later-round"}
	if got := turnIDs(history); !reflect.DeepEqual(got, want) {
		t.Fatalf("sub history=%v\nwant      =%v", got, want)
	}
}

// Without ANALYZE statistics each history read must stay on its index.
func TestTurnHistoryQueriesUseTheirIndexes(t *testing.T) {
	t.Parallel()
	f := newHistoryFixture(t)
	for _, check := range []struct {
		name, query, want string
		args              []any
	}{
		{"previous", previousAgentTurnQuery, "USING INDEX idx_turns_agent (task_id=? AND agent_id=? AND sequence<?)", []any{"t", "main", 9}},
		{"latest main", latestMainTurnsQuery, "USING INDEX idx_turns_agent (task_id=? AND agent_id=?)", []any{"t"}},
		{"round", roundTurnsQuery, "USING INDEX idx_turns_round (round_id=?)", []any{"r", "t"}},
		{"abnormal round", abnormalTurnsByRoundQuery(2), "USING INDEX idx_turns_round (round_id=?)", []any{"a", "b", "t"}},
		{"abnormal id", abnormalTurnsByIDQuery(2), "USING INDEX sqlite_autoindex_turns_1 (id=?)", []any{"a", "b", "t"}},
		{"diagnostics", diagnosticTurnsQuery, "USING INDEX idx_turns_diagnostics (task_id=? AND agent_id=?)", []any{"t", "main"}},
	} {
		plan := petInsightsPlan(t, f.database, check.query, check.args...)
		if !strings.Contains(plan, check.want) || strings.Contains(plan, "SCAN turns") {
			t.Fatalf("%s plan:\n%s\nwant %q", check.name, plan, check.want)
		}
	}
}

type claimsFixture struct {
	*historyFixture
	round string
	seq   int
}

func (f *claimsFixture) roundRow(id string) {
	f.t.Helper()
	f.seq++
	if _, err := f.database.db.ExecContext(f.ctx, `INSERT INTO task_rounds(id,task_id,sequence,input_message_id,status,created_at) VALUES(?,?,?,?,'completed','2026-12-01T00:00:00Z')`,
		id, f.task.ID, f.seq, f.message); err != nil {
		f.t.Fatal(err)
	}
}

func (f *claimsFixture) item(id, taskID, roundID, kind, summary, createdAt string) {
	f.t.Helper()
	if _, err := f.database.db.ExecContext(f.ctx, `INSERT INTO conversation_items(id,task_id,round_id,agent_id,category,kind,summary,created_at) VALUES(?,?,?,'owner','chat',?,?,?)`,
		id, taskID, roundID, kind, summary, createdAt); err != nil {
		f.t.Fatal(err)
	}
}

func (f *claimsFixture) inbox(id, roundID, batchID, messageID, content, createdAt string) {
	f.t.Helper()
	if _, err := f.database.db.ExecContext(f.ctx, `INSERT INTO agent_inbox(id,task_id,round_id,target_agent_id,source_agent_id,source_kind,message_id,content,status,batch_id,created_at) VALUES(?,?,?,'main','owner','owner_message',?,?,'processed',?,?)`,
		id, f.task.ID, roundID, messageID, content, batchID, createdAt); err != nil {
		f.t.Fatal(err)
	}
}

func TestClaimedUserConversationItemIDsMatchesOnlyClaimedUserItems(t *testing.T) {
	t.Parallel()
	f := &claimsFixture{historyFixture: newHistoryFixture(t)}
	other := createStoreTestTask(t, f.database)
	for _, round := range []string{"r1", "r2", "r3"} {
		f.roundRow(round)
	}
	const at1, at2, at3 = "2026-12-01T00:00:01Z", "2026-12-01T00:00:02Z", "2026-12-01T00:00:03Z"
	// Batch b1 claimed two messages of r1; b2 one of r2 (stored twice, as a
	// requeued live claim can be); b3 a message whose row has a different text.
	f.item("r1-second", f.task.ID, "r1", "user_message", "second", at2)
	f.item("r1-first", f.task.ID, "r1", "user_message", "first", at1)
	f.item("r1-reply", f.task.ID, "r1", "agent_message", "first", at1)
	f.item("r2-msg", f.task.ID, "r2", "user_message", "only", at3)
	f.item("r2-copy", f.task.ID, "r2", "user_message", "only", at3)
	f.item("r3-edited", f.task.ID, "r3", "user_message", "edited text", at1)
	f.item("other-task", other.ID, "r1", "user_message", "first", at1)
	f.item("r1-other-time", f.task.ID, "r1", "user_message", "first", at3)
	f.inbox("in-1a", "r1", "b1", "m1", "first", at1)
	f.inbox("in-1b", "r1", "b1", "m2", "second", at2)
	f.inbox("in-1dup", "r1", "b1", "m1", "first", at1)
	f.inbox("in-2", "r2", "b2", "m3", "only", at3)
	f.inbox("in-3", "r3", "b3", "m4", "original text", at1)
	f.inbox("in-nomessage", "r1", "b4", "", "first", at1)
	f.inbox("in-unbatched", "r1", "", "m5", "first", at1)

	got, err := f.database.ClaimedUserConversationItemIDs(f.ctx, f.task.ID, []string{"b1", "b2", "b3", "b4", "missing"})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{"b1": {"r1-second", "r1-first"}, "b2": {"r2-msg", "r2-copy"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("claims=%v want %v", got, want)
	}
	if got, err := f.database.ClaimedUserConversationItemIDs(f.ctx, f.task.ID, []string{"b2"}); err != nil || !reflect.DeepEqual(got, map[string][]string{"b2": {"r2-msg", "r2-copy"}}) {
		t.Fatalf("single batch claims=%v err=%v", got, err)
	}
	for _, input := range []struct {
		task    string
		batches []string
	}{{f.task.ID, nil}, {"", []string{"b1"}}, {other.ID, []string{"b1"}}} {
		if got, err := f.database.ClaimedUserConversationItemIDs(f.ctx, input.task, input.batches); err != nil || len(got) != 0 {
			t.Fatalf("claims for %q %v = %v err=%v", input.task, input.batches, got, err)
		}
	}
}

// A long-lived Task has tens of thousands of chat items. The claims query
// must start from the batches' inbox rows and look items up in
// idx_conversation_user_claims, not walk the Task's chat history.
func TestClaimedUserConversationItemIDsStartsFromInbox(t *testing.T) {
	t.Parallel()
	f := &claimsFixture{historyFixture: newHistoryFixture(t)}
	const rounds = 8000
	if _, err := f.database.db.ExecContext(f.ctx, `
		WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<?)
		INSERT INTO task_rounds(id,task_id,sequence,input_message_id,status,created_at)
		SELECT 'round-'||i,?,i,?,'completed','2026-12-01T00:00:00Z' FROM n`, rounds, f.task.ID, f.message); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.db.ExecContext(f.ctx, `
		WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<?)
		INSERT INTO conversation_items(id,task_id,round_id,agent_id,category,kind,summary,payload_json,created_at)
		SELECT 'item-'||i||'-'||k.kind,?,'round-'||i,'main','chat',k.kind,'message '||i,'{"pad":"'||hex(randomblob(64))||'"}',
		       strftime('%Y-%m-%dT%H:%M:%SZ','2026-12-01','+'||i||' seconds')
		FROM n, (SELECT 'user_message' AS kind UNION ALL SELECT 'agent_message') k`, rounds, f.task.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.db.ExecContext(f.ctx, `
		INSERT INTO agent_inbox(id,task_id,round_id,target_agent_id,source_agent_id,source_kind,message_id,content,status,batch_id,created_at)
		SELECT 'inbox-'||item.id,item.task_id,item.round_id,'main','owner','owner_message','m',item.summary,'processed','batch-'||substr(item.round_id,7),item.created_at
		FROM conversation_items item WHERE item.task_id=? AND item.kind='user_message'`, f.task.ID); err != nil {
		t.Fatal(err)
	}
	batches := []string{"batch-7990", "batch-1", "batch-8000"}
	plan := petInsightsPlan(t, f.database, claimedUserConversationItemsQuery(len(batches)), "task", "a", "b", "c")
	lines := strings.Split(plan, "\n")
	if len(lines) < 2 || !strings.Contains(lines[0], "SEARCH inbox USING INDEX") ||
		!strings.Contains(lines[1], "SEARCH item USING INDEX idx_conversation_user_claims (task_id=? AND round_id=? AND created_at=?)") {
		t.Fatalf("claims plan does not start from the inbox:\n%s", plan)
	}
	if strings.Contains(plan, "idx_conversation_category") || strings.Contains(plan, "SCAN") {
		t.Fatalf("claims plan walks the chat history:\n%s", plan)
	}
	start := time.Now()
	got, err := f.database.ClaimedUserConversationItemIDs(f.ctx, f.task.ID, batches)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{"batch-1": {"item-1-user_message"}, "batch-7990": {"item-7990-user_message"}, "batch-8000": {"item-8000-user_message"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("claims=%v", got)
	}
	// Plenty of headroom over the measured ~1ms; the old plan read all 16,000
	// chat rows.
	if elapsed > 250*time.Millisecond {
		t.Fatalf("claims took %v over %d chat items", elapsed, 2*rounds)
	}
	t.Logf("claims over %d chat items: %v", 2*rounds, elapsed)
}

func TestTurnHistoryIndexesMigrationUpgradesAndIsIdempotent(t *testing.T) {
	t.Parallel()
	f := newHistoryFixture(t)
	indexSQL := func(name string) string {
		t.Helper()
		var text string
		err := f.database.db.QueryRowContext(f.ctx, `SELECT sql FROM sqlite_master WHERE type='index' AND name=?`, name).Scan(&text)
		if err == sql.ErrNoRows {
			return ""
		}
		if err != nil {
			t.Fatal(err)
		}
		return text
	}
	applied := func() (int, string) {
		t.Helper()
		var count int
		var at sql.NullString
		if err := f.database.db.QueryRowContext(f.ctx, `SELECT COUNT(*),MAX(applied_at) FROM schema_migrations WHERE version=207`).Scan(&count, &at); err != nil {
			t.Fatal(err)
		}
		return count, at.String
	}
	fresh := map[string]string{
		"idx_conversation_user_claims": indexSQL("idx_conversation_user_claims"),
		"idx_turns_diagnostics":        indexSQL("idx_turns_diagnostics"),
	}
	if !strings.Contains(fresh["idx_conversation_user_claims"], "WHERE category='chat' AND kind='user_message'") ||
		!strings.Contains(fresh["idx_turns_diagnostics"], turnDiagnosticsPredicate) {
		t.Fatalf("fresh indexes: %#v", fresh)
	}
	if count, at := applied(); count != 1 || at == "" {
		t.Fatalf("fresh v207 count=%d at=%q", count, at)
	}
	// A v206 database with history gets both indexes, and they cover rows that
	// existed before the upgrade.
	if _, err := f.database.db.ExecContext(f.ctx, `DROP INDEX idx_conversation_user_claims`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.db.ExecContext(f.ctx, `DROP INDEX idx_turns_diagnostics`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.db.ExecContext(f.ctx, `DELETE FROM schema_migrations WHERE version=207`); err != nil {
		t.Fatal(err)
	}
	f.turn("before-upgrade", "main", "r", domain.TurnFailed, nil)
	if err := f.database.migrate(f.ctx); err != nil {
		t.Fatal(err)
	}
	for name, text := range fresh {
		if got := indexSQL(name); got != text {
			t.Fatalf("upgraded %s = %q, want %q", name, got, text)
		}
	}
	count, appliedAt := applied()
	if count != 1 {
		t.Fatalf("upgraded v207 count=%d", count)
	}
	var indexed int
	if err := f.database.db.QueryRowContext(f.ctx, `SELECT COUNT(*) FROM turns INDEXED BY idx_turns_diagnostics WHERE task_id=? AND agent_id='main' AND `+turnDiagnosticsPredicate, f.task.ID).Scan(&indexed); err != nil || indexed != 1 {
		t.Fatalf("diagnostics index rows=%d err=%v", indexed, err)
	}
	if err := f.database.migrate(f.ctx); err != nil {
		t.Fatal(err)
	}
	if again, at := applied(); again != 1 || at != appliedAt {
		t.Fatalf("second migrate count=%d at=%q want %q", again, at, appliedAt)
	}
}

// Every connection of every pool carries the cache_size pragma.
func TestSQLiteConnectionsUseConfiguredCacheSize(t *testing.T) {
	t.Parallel()
	f := newHistoryFixture(t)
	secondary, err := f.database.OpenSecondary(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = secondary.Close() })
	want := "-" + sqliteCacheSizeKiB
	for _, pool := range []struct {
		name  string
		db    *sql.DB
		conns int
	}{
		{"writer", f.database.db.writer, 1},
		{"reader", f.database.db.reader, webPoolConnections},
		{"sync", secondary.db.reader, syncPoolConnections},
	} {
		// Hold the connections together so each one is a distinct connection.
		held := make([]*sql.Conn, 0, pool.conns)
		for range pool.conns {
			conn, err := pool.db.Conn(f.ctx)
			if err != nil {
				t.Fatal(err)
			}
			held = append(held, conn)
		}
		for index, conn := range held {
			var size string
			if err := conn.QueryRowContext(f.ctx, `PRAGMA cache_size`).Scan(&size); err != nil || size != want {
				t.Fatalf("%s connection %d cache_size=%q err=%v, want %s", pool.name, index, size, err, want)
			}
		}
		for _, conn := range held {
			_ = conn.Close()
		}
	}
}
