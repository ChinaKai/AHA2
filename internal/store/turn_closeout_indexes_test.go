package store

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestTurnCloseoutIndexesUpgradeAndQueryPlans(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "aha2.db")
	legacy, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer legacy.Close()
	if _, err := legacy.db.ExecContext(ctx, `
		DROP INDEX idx_messages_assistant_turn;
		DROP INDEX idx_turns_input_message;
		DROP INDEX idx_rounds_input_message;
		DROP INDEX idx_conversation_channel_receipt;
		DROP INDEX idx_agent_inbox_pending_task;
		DROP INDEX idx_collaboration_batches_open_round;
		DELETE FROM schema_migrations WHERE version=193;`); err != nil {
		t.Fatal(err)
	}
	type queryPlan struct {
		name, sql, index string
		args             []any
	}
	queries := []queryPlan{
		{"find assistant reply", finalReplyFindMessageSQL, "idx_messages_assistant_turn (task_id=? AND turn_id=?)", []any{"task_pet", "turn"}},
		{"remove duplicate replies", finalReplyDeleteMessagesSQL, "idx_messages_assistant_turn (task_id=? AND turn_id=?)", []any{"task_pet", "turn", "keep"}},
		{"channel reply", channelReplyPayloadSQL, "idx_conversation_channel_receipt (task_id=? AND <expr>=?)", []any{"task_pet", "receipt"}},
		{"channel status", channelStatusReasonTextSQL, "idx_conversation_channel_receipt (task_id=? AND <expr>=?)", []any{"task_pet", "receipt"}},
		{"channel decision", channelReceiptEndReasonSQL, "idx_conversation_channel_receipt (task_id=? AND <expr>=?)", []any{"task_pet", "receipt"}},
		{"pending inbox", pendingTaskInboxSQL, "idx_agent_inbox_pending_task (task_id=?)", []any{"task_pet"}},
		{"settle round", settleRoundSQL, "idx_collaboration_batches_open_round (round_id=?)", []any{"completed", "", "now", "round", "task_pet", "running", 4}},
	}
	for _, q := range queries {
		t.Logf("v192 %s: %v", q.name, explainQueryPlan(t, legacy, q.sql, q.args...))
	}
	oldLiveSQL := strings.Replace(markLiveInboxProcessedSQL, " AND delivered_turn_id<>''", "", 1)
	t.Logf("v192 live inbox: %v", explainQueryPlan(t, legacy, oldLiveSQL, "now", "turn"))
	if err := legacy.Close(); err != nil {
		t.Fatal(err)
	}

	database, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	queries = append(queries,
		queryPlan{"processed live inbox", markLiveInboxProcessedSQL, "idx_agent_inbox_injected (delivered_turn_id=? AND status=?)", []any{"now", "turn"}},
	)
	for _, q := range queries {
		plan := strings.Join(explainQueryPlan(t, database, q.sql, q.args...), "\n")
		t.Logf("v193 %s: %s", q.name, plan)
		if !strings.Contains(plan, q.index) || strings.Contains(plan, "SCAN ") ||
			strings.Contains(plan, "USE TEMP B-TREE FOR ORDER BY") {
			t.Errorf("%s plan does not narrow the search as expected:\n%s", q.name, plan)
		}
	}
}

func TestTaskListTokenTotalsUseCoveringHistoryIndex(t *testing.T) {
	database, err := Open(t.Context(), filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	plan := strings.Join(explainQueryPlan(t, database, taskListUsageSQL, `["task_pet"]`), "\n")
	if !strings.Contains(plan, "SEARCH t USING COVERING INDEX idx_turns_token_usage (task_id=?)") {
		t.Fatalf("task token totals do not use the covering history index:\n%s", plan)
	}
}
