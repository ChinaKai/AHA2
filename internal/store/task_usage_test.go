package store

import (
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/ChinaKai/AHA2/internal/domain"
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
	if !strings.Contains(plan, "idx_turns_token_usage (task_id=? AND sequence=?)") {
		t.Fatalf("usage must seek one token projection per settled turn: %s", plan)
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

// A failed attempt doesn't advance the provider baseline. The retry's
// counters can therefore include output already reported by the failed turn.
func TestTaskUsageSnapshotAuthority(t *testing.T) {
	db, task, turn, snap := sessionUsageTestFixture(t)
	ctx := t.Context()
	snap.ID, snap.Backend = "codex-snapshot", "codex"
	if err := db.CreateRuntimeSnapshot(ctx, snap); err != nil {
		t.Fatal(err)
	}
	const snapshot = `{"input_tokens":2200,"cached_input_tokens":1200,"output_tokens":200,"reasoning_output_tokens":60}`
	const first = `{"input_tokens":1000,"cached_input_tokens":500,"output_tokens":100,"model_active_ms":1000,"tool_wait_ms":500}`
	const partial = `{"input_tokens":500,"output_tokens":50,"model_active_ms":1000,"tool_wait_ms":500}`
	const retry = `{"input_tokens":1200,"cached_input_tokens":700,"output_tokens":100,"model_active_ms":1000,"tool_wait_ms":500}`
	const cumulative = `{"input_tokens":2200,"cached_input_tokens":1200,"output_tokens":200,"model_active_ms":1000,"tool_wait_ms":500}`
	const contextOnly = `{"context_used_tokens":1024,"context_window":2048,"output_tokens":0}`
	type sample struct{ status, raw string }
	for _, tc := range []struct {
		name, backend, raw string
		turns              []sample
		count              int
		output             float64
	}{
		{"interrupted retry", "codex", snapshot, []sample{{"succeeded", first}, {"interrupted", partial}, {"succeeded", retry}}, 3, 200},
		{"failed retry", "codex", snapshot, []sample{{"succeeded", first}, {"failed", partial}, {"succeeded", retry}}, 3, 200},
		{"old cumulative", "codex", snapshot, []sample{{"succeeded", first}, {"succeeded", cumulative}}, 2, 200},
		{"partial history", "codex", snapshot, []sample{{"succeeded", retry}}, 1, 100},
		{"malformed tail", "codex", "{}", []sample{{"succeeded", cumulative}, {"succeeded", "broken"}, {"failed", "{ }"}, {"failed", "[]"}}, 1, 200},
		{"no snapshot", "codex", "{}", []sample{{"succeeded", first}, {"succeeded", cumulative}, {"running", partial}}, 2, 200},
		{"snapshot only", "codex", snapshot, nil, 0, 0},
		{"context only", "codex", snapshot, []sample{{"interrupted", contextOnly}}, 0, 0},
		{"legacy agy", "agy", `{"input_tokens":1000,"cached_input_tokens":1200,"output_tokens":200}`, []sample{{"interrupted", contextOnly}}, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := db.db.ExecContext(ctx, `DELETE FROM turns WHERE backend_session_id='usage'; DELETE FROM backend_sessions WHERE id='usage'`); err != nil {
				t.Fatal(err)
			}
			session := domain.BackendSession{ID: "usage", AgentID: "main", TaskID: task.ID, Backend: tc.backend, ModelID: snap.ModelID, WorkspaceID: task.WorkspaceID, Status: "active", ContextUsageJSON: tc.raw}
			if err := upsertBackendSession(ctx, db.db, session, false); err != nil {
				t.Fatal(err)
			}
			for i, step := range tc.turns {
				if _, err := db.db.ExecContext(ctx, `INSERT INTO turns(id,task_id,agent_id,sequence,input_message_id,status,backend_session_id,runtime_config_snapshot_id,queued_at,usage_json,first_event_at,backend_finished_at)
 VALUES(?,?,'main',?,?,?,'usage',?,'',?,'2026-01-01T00:00:00Z','2026-01-01T00:00:02Z')`, fmt.Sprintf("usage-%d", i), task.ID, turn.Sequence+1+i, turn.InputMessageID, step.status, snap.ID, step.raw); err != nil {
					t.Fatal(err)
				}
			}
			sessions, err := db.ListSessionUsageForAgent(ctx, task.ID, "main")
			if err != nil || len(sessions) != 1 {
				t.Fatalf("context sessions=%d err=%v", len(sessions), err)
			}
			totals, err := db.TaskListTokenTotals(ctx, []string{task.ID})
			if err != nil {
				t.Fatal(err)
			}
			s, err := db.TaskUsage(ctx, task.ID)
			if err != nil {
				t.Fatal(err)
			}
			if s.Total != 2400 || totals[task.ID] != s.Total || sessions[0].Total != s.Total {
				t.Fatalf("list=%v context=%v detail=%v", totals[task.ID], sessions[0].Total, s.Total)
			}
			if s.UncachedInput != 1000 || s.CacheRead != 1200 || s.Output != 200 || len(s.ByModel) != 1 || len(s.ByAgent) != 1 {
				t.Fatalf("summary=%+v", s)
			}
			for _, g := range []*domain.UsageGroup{s.ByModel[0], s.ByAgent[0]} {
				if g.TurnCount != tc.count || g.Total != 2400 || g.Share != 1 || g.Output != 200 {
					t.Fatalf("group=%+v", g)
				}
			}
			if s.ModelActiveMS != int64(tc.count)*1000 || s.ToolWaitMS != int64(tc.count)*500 || s.EffectiveMS != int64(tc.count)*2000 ||
				math.Abs(s.ModelTPS*float64(tc.count)-tc.output) > 1e-8 || math.Abs(s.EffectiveTPS*float64(tc.count)*2-tc.output) > 1e-8 {
				t.Fatalf("timing=%+v", s.Throughput)
			}
		})
	}
}
