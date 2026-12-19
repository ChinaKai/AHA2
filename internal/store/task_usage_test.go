package store

import (
	"strings"
	"testing"
)

func TestTaskUsageHistoryAndMissingSnapshot(t *testing.T) {
	db, task, turn, snap := sessionUsageTestFixture(t)
	ctx := t.Context()
	plan := strings.Join(explainQueryPlan(t, db, taskUsageSQL, task.ID, task.ID), "\n")
	for _, name := range []string{"idx_turns_usage_timing", "idx_turns_token_usage"} {
		if !strings.Contains(plan, "COVERING INDEX "+name) {
			t.Errorf("missing covering read %s: %s", name, plan)
		}
	}
	conn := rawConn(t, db)
	_, err := conn.ExecContext(ctx, `
 INSERT INTO runtime_config_snapshots(id,workspace_id,backend,model_id,wire_model,env_group_id,env_group_revision,created_at)
 VALUES ('first','w','codex','old','wire-old','e',1,''),('second','w','claude','new','wire-new','e',1,'');
 INSERT INTO backend_sessions(id,task_id,agent_id,workspace_id,backend,model_id,env_group_revision,status,context_usage_json,created_at,last_used_at)
 VALUES ('legacy',?,'main','w','agy',?,1,'reset','{"input_tokens":999}','','');
 INSERT INTO turns(id,task_id,agent_id,sequence,input_message_id,status,runtime_config_snapshot_id,queued_at,backend_session_id,usage_json)
 VALUES ('a',?,'main',100,?,'succeeded','first','','old-session','{"input_tokens":90,"cached_input_tokens":60,"output_tokens":10,"total_tokens":9999}'),
 ('b',?,'sub',101,?,'failed','second','','new-session','{"input_tokens":10,"output_tokens":10,"model_usage":{"wire-new":{"input_tokens":10},"child":{"output_tokens":10}}}'),
 ('c',?,'main',102,?,'interrupted','missing','','legacy','{"input_tokens":30,"cached_input_tokens":50}'),
 ('d',?,'main',103,?,'running','first','','','{"input_tokens":1000}');`, task.ID, snap.ModelID, task.ID, turn.InputMessageID, task.ID, turn.InputMessageID, task.ID, turn.InputMessageID, task.ID, turn.InputMessageID)
	conn.Close()
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		s, err := db.TaskUsage(ctx, task.ID)
		if err != nil {
			t.Fatal(err)
		}
		if s.Total != 200 || s.UncachedInput != 70 || s.CacheRead != 110 || len(s.ByModel) != 4 || s.ByModel[0].Share != 0.5 || s.ByModel[1].ModelID != snap.ModelID || s.ByModel[1].Backend != "agy" || len(s.ByAgent) != 2 || s.ByAgent[0].TurnCount != 2 || s.ByAgent[0].Share != 0.9 {
			t.Fatalf("summary=%+v", s)
		}
		if i == 0 {
			if _, err := db.db.ExecContext(ctx, "DROP INDEX idx_turns_usage_timing"); err != nil {
				t.Fatal(err)
			}
		}
	}
}
