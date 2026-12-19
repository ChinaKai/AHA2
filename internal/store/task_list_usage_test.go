package store

import (
	"maps"
	"path/filepath"
	"testing"
)

func TestTaskListTokenTotalsPreserveProviderAndLegacyRules(t *testing.T) {
	ctx := t.Context()
	database, err := Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	conn := rawConn(t, database)
	if _, err := conn.ExecContext(ctx, `
		INSERT INTO runtime_config_snapshots(id,workspace_id,backend,model_id,wire_model,env_group_id,env_group_revision,created_at)
		VALUES ('codex-snapshot','w','codex','m','wire','e',1,''),('dsh-snapshot','w','dsh','m','wire','e',1,'');
		INSERT INTO backend_sessions(id,task_id,agent_id,workspace_id,backend,model_id,env_group_revision,status,context_usage_json,created_at,last_used_at)
		VALUES ('codex','task','main','w','codex','m',1,'active','{"input_tokens":100,"output_tokens":20}','',''),
		       ('fallback','task','main','w','codex','m',1,'active','null','',''),
		       ('claude','task','main','w','claude','m',1,'active','{"input_tokens":1000}','',''),
		       ('claude-no-turns','task','main','w','claude','m',1,'active','{"input_tokens":17}','',''),
		       ('dsh','task','main','w','dsh','m',1,'active','{"total_tokens":1000}','',''),
		       ('dsh-no-turns','task','main','w','dsh','m',1,'active','{"total_tokens":1000}','',''),
		       ('cross','foreign','main','w','codex','m',1,'active','{"input_tokens":1000}','','');
		INSERT INTO turns(id,task_id,agent_id,sequence,input_message_id,status,runtime_config_snapshot_id,queued_at,backend_session_id,usage_json)
		VALUES ('1','task','main',1,'m','succeeded','codex-snapshot','','codex','{"input_tokens":1}'),
		       ('2','task','main',2,'m','succeeded','codex-snapshot','','fallback','{"input_tokens":2}'),
		       ('3','task','main',3,'m','succeeded','codex-snapshot','','fallback','{"input_tokens":12,"output_tokens":4}'),
		       ('4','task','main',4,'m','succeeded','codex-snapshot','','fallback','{ }'),
		       ('5','task','main',5,'m','succeeded','codex-snapshot','','fallback','invalid'),
		       ('6','task','main',6,'m','succeeded','codex-snapshot','','claude','{"input_tokens":2,"cache_read_input_tokens":3}'),
		       ('7','task','main',7,'m','succeeded','codex-snapshot','','claude','{"input_tokens":5,"cached_input_tokens":4,"output_tokens":2,"total_tokens":500}'),
		       ('8','task','main',8,'m','succeeded','dsh-snapshot','','dsh','{"total_tokens":13,"output_tokens":50}'),
		       ('9','task','main',9,'m','succeeded','dsh-snapshot','','dsh','{"total_tokens":11}'),
		       ('10','task','main',10,'m','succeeded','codex-snapshot','','orphan','{"input_tokens":2,"total_tokens":3}'),
		       ('11','task','main',11,'m','succeeded','dsh-snapshot','','orphan','{"input_tokens":50,"total_tokens":5}'),
		       ('12','task','main',12,'m','succeeded','dsh-snapshot','','','{"input_tokens":8,"cached_input_tokens":1}'),
		       ('13','task','main',13,'m','succeeded','dsh-snapshot','','','{"input_tokens":6,"cache_read_input_tokens":3}'),
		       ('14','task','main',14,'m','succeeded','codex-snapshot','','cross','{"input_tokens":9,"output_tokens":true}'),
		       ('15','task','main',15,'m','succeeded','codex-snapshot','','','{"input_tokens":"10","output_tokens":2}');`); err != nil {
		t.Fatal(err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}

	want := map[string]float64{"task": 120 + 16 + 13 + 17 + 24 + 8 + 9 + 9 + 9 + 2}
	checkTotals := func() {
		t.Helper()
		got, err := database.TaskListTokenTotals(ctx, []string{"task", "empty", "task"})
		if err != nil || !maps.Equal(got, want) {
			t.Fatalf("task list totals = %v, err = %v, want %v", got, err, want)
		}
	}
	checkTotals()
	if _, err := database.db.ExecContext(ctx, `DROP INDEX idx_turns_token_usage`); err != nil {
		t.Fatal(err)
	}
	checkTotals()
}

func TestTaskListTokenTotalsIncludeCacheCreationTokens(t *testing.T) {
	ctx := t.Context()
	database, err := Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	conn := rawConn(t, database)
	if _, err := conn.ExecContext(ctx, `
		INSERT INTO runtime_config_snapshots(id,workspace_id,backend,model_id,wire_model,env_group_id,env_group_revision,created_at)
		VALUES ('claude-snap','w','claude','m','wire','e',1,''),
		       ('dsh-snap','w','dsh','m','wire','e',1,''),
		       ('agy-snap','w','agy','m','wire','e',1,'');
		INSERT INTO backend_sessions(id,task_id,agent_id,workspace_id,backend,model_id,env_group_revision,status,context_usage_json,created_at,last_used_at)
		VALUES ('claude-sess','task-claude','main','w','claude','m',1,'active','{}','',''),
		       ('claude-snap-only','task-claude','main','w','claude','m',1,'active','{"input_tokens":10,"cache_read_input_tokens":20,"cache_creation_input_tokens":30,"output_tokens":5}','',''),
		       ('dsh-sess','task-dsh','main','w','dsh','m',1,'active','{}','',''),
		       ('agy-sess','task-agy','main','w','agy','m',1,'active','{"input_tokens":1000,"cached_input_tokens":800,"cache_creation_input_tokens":500,"output_tokens":100}','','');
		INSERT INTO turns(id,task_id,agent_id,sequence,input_message_id,status,runtime_config_snapshot_id,queued_at,backend_session_id,usage_json)
		VALUES ('c1','task-claude','main',1,'m','succeeded','claude-snap','','claude-sess','{"input_tokens":100,"cache_read_input_tokens":200,"cache_creation_input_tokens":300,"output_tokens":40}'),
		       ('c2','task-claude','main',2,'m','succeeded','claude-snap','','claude-sess','{"input_tokens":50,"cache_read_input_tokens":100,"cache_creation_input_tokens":150,"output_tokens":10}'),
		       ('d1','task-dsh','main',1,'m','succeeded','dsh-snap','','dsh-sess','{"input_tokens":10,"cached_input_tokens":8,"cache_creation_input_tokens":4,"output_tokens":3}');`); err != nil {
		t.Fatal(err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}

	// task-claude: turns (150 + 300 + 450 + 50 = 950) + snapshot-only (10 + 20 + 30 + 5 = 65) = 1015
	// task-dsh: 10 + 8 + 4 + 3 = 25
	// task-agy: max(1000, 800+500) + 100 = 1400
	want := map[string]float64{
		"task-claude": 1015,
		"task-dsh":    25,
		"task-agy":    1400,
	}
	checkTotals := func() {
		t.Helper()
		got, err := database.TaskListTokenTotals(ctx, []string{"task-claude", "task-dsh", "task-agy"})
		if err != nil || !maps.Equal(got, want) {
			t.Fatalf("task list totals with cache_creation_input_tokens = %v, err = %v, want %v", got, err, want)
		}
	}
	checkTotals()
	if _, err := database.db.ExecContext(ctx, `DROP INDEX idx_turns_token_usage`); err != nil {
		t.Fatal(err)
	}
	checkTotals()
}
