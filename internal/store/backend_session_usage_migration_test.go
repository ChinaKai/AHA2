package store

import (
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func TestBackendSessionUsageUpgradeFromV173(t *testing.T) {
	// This fixture is an empty SQLite database created by store.Open at
	// e232cb38a4306f7a5d378e3903b48e800acccd62, the parent of the v174 commit.
	file, err := os.Open("testdata/schema-v173.db.gz")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	reader, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	fixture, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name       string
		usageDDL   string
		objects    int
		partial180 bool
	}{
		{name: "clean"},
		{name: "interrupted-v174", usageDDL: backendSessionUsageSchema, objects: 3},
		{name: "interrupted-v180", partial180: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			path := filepath.Join(t.TempDir(), "legacy.db")
			if err := os.WriteFile(path, fixture, 0o600); err != nil {
				t.Fatal(err)
			}
			seedBackendSessionUsageV173(t, path, tc.usageDDL, tc.objects)
			if tc.partial180 {
				db, err := openSQLiteDB(path)
				if err != nil {
					t.Fatal(err)
				}
				_, err = db.ExecContext(ctx, `ALTER TABLE runtime_config_snapshots ADD COLUMN claude_account_id TEXT NOT NULL DEFAULT ''`)
				_ = db.Close()
				if err != nil {
					t.Fatal(err)
				}
			}

			check := func() []SessionUsage {
				t.Helper()
				db, err := Open(ctx, path)
				if err != nil {
					t.Fatal(err)
				}
				defer db.Close()
				for version := 174; version <= 181; version++ {
					if count := migrationVersionCount(t, db, version); count != 1 {
						t.Fatalf("schema v%d recorded %d times", version, count)
					}
				}
				for id, mode := range map[string]string{"claude-runtime": domain.AccountModeWorkspace, "codex-runtime": ""} {
					snapshot, err := db.RuntimeSnapshot(ctx, id)
					if err != nil || snapshot.AgyAccountID != "" || snapshot.ClaudeAccountID != "" || snapshot.AccountMode != mode {
						t.Fatalf("runtime snapshot %s: agy account=%q, account mode=%q, want %q, err=%v", id, snapshot.AgyAccountID, snapshot.AccountMode, mode, err)
					}
				}

				// Read the persisted summaries before the public API can repair them.
				stored, err := db.listSessionUsageForAgent(ctx, "task-v173", "main")
				if err != nil {
					t.Fatal(err)
				}
				want := map[string]struct {
					backend, status string
					counters        domain.TokenUsage
					total           float64
					sequence        int64
				}{
					"claude-v173": {"claude", "superseded", domain.TokenUsage{Input: 15, CacheRead: 12, CacheWrite: 5, Output: 5, Reasoning: 3}, 32, 2},
					"codex-v173":  {"codex", "reset", domain.TokenUsage{Input: 100, CachedInput: 80, Output: 10}, 110, 3},
				}
				if len(stored) != len(want) {
					t.Fatalf("stored %d summaries, want %d", len(stored), len(want))
				}
				for _, usage := range stored {
					expected, ok := want[usage.ID]
					if !ok || !usage.ready() || usage.Total != expected.total || usage.Counters != expected.counters ||
						!usage.SourceTurnSequence.Valid || usage.SourceTurnSequence.Int64 != expected.sequence ||
						usage.Backend != expected.backend || usage.Status != expected.status || usage.AgyAccountID != "" || usage.ClaudeAccountID != "" {
						t.Fatalf("summary %s: %+v, want %+v", usage.ID, usage, expected)
					}
				}
				listed, err := db.ListSessionUsageForAgent(ctx, "task-v173", "main")
				if err != nil || !reflect.DeepEqual(listed, stored) {
					t.Fatalf("public list returned %+v, want %+v, err=%v", listed, stored, err)
				}
				return stored
			}
			first := check()
			if reopened := check(); !reflect.DeepEqual(reopened, first) {
				t.Fatalf("reopening changed the persisted summaries: got %+v, want %+v", reopened, first)
			}
		})
	}
}

func seedBackendSessionUsageV173(t *testing.T, path, usageDDL string, wantUsageObjects int) {
	t.Helper()
	ctx := t.Context()
	db, err := openSQLiteDB(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, `
		INSERT INTO projects(id,name,created_at,updated_at) VALUES('project-v173','Legacy project','','');
		INSERT INTO workspaces(id,project_id,name,locality,transport,root_path,created_at,updated_at)
			VALUES('workspace-v173','project-v173','Legacy workspace','local','native','.','','');
		INSERT INTO models(id,display_name,provider_id,backend,wire_model,created_at,updated_at)
			VALUES('claude-model','Claude','fixture','claude','claude','',''),('codex-model','Codex','fixture','codex','codex','','');
		INSERT INTO env_groups(id,name,provider_id,backend,revision,created_at,updated_at)
			VALUES('env_claude_native','Claude','fixture','claude',1,'',''),('env_codex_official','Codex','fixture','codex',1,'','');
		INSERT INTO runtime_config_snapshots(id,workspace_id,backend,model_id,wire_model,env_group_id,env_group_revision,created_at)
			VALUES('claude-runtime','workspace-v173','claude','claude-model','claude','env_claude_native',1,''),
				  ('codex-runtime','workspace-v173','codex','codex-model','codex','env_codex_official',1,'');
		INSERT INTO tasks(id,project_id,workspace_id,title,original_request,current_goal,status,runtime_config_snapshot_id,created_at,updated_at)
			VALUES('task-v173','project-v173','workspace-v173','Legacy task','request','goal','active','claude-runtime','','');
		INSERT INTO task_agents(task_id,agent_id,role,runtime_config_snapshot_id,created_at,updated_at)
			VALUES('task-v173','main','main','claude-runtime','','');
		INSERT INTO messages(id,task_id,role,sender,content,created_at) VALUES('message-v173','task-v173','user','owner','request','');
		INSERT INTO backend_sessions(id,task_id,agent_id,workspace_id,backend,model_id,env_group_revision,status,context_usage_json,created_at,last_used_at)
			VALUES('claude-v173','task-v173','main','workspace-v173','claude','claude-model',1,'superseded','{"input_tokens":9999}','2026-12-01T00:00:00Z',''),
				  ('codex-v173','task-v173','main','workspace-v173','codex','codex-model',1,'reset','{"input_tokens":100,"cached_input_tokens":80,"output_tokens":10}','2026-12-02T00:00:00Z','');
		INSERT INTO turns(id,task_id,agent_id,sequence,input_message_id,status,backend_session_id,runtime_config_snapshot_id,queued_at,usage_json)
			VALUES('turn-1','task-v173','main',1,'message-v173','succeeded','claude-v173','claude-runtime','','{"input_tokens":10,"cache_read_input_tokens":8,"cache_creation_input_tokens":2,"output_tokens":3,"reasoning_output_tokens":1}'),
				  ('turn-2','task-v173','main',2,'message-v173','failed','claude-v173','claude-runtime','','{"input_tokens":5,"cache_read_input_tokens":4,"cache_creation_input_tokens":3,"output_tokens":2,"reasoning_output_tokens":2}'),
				  ('turn-3','task-v173','main',3,'message-v173','succeeded','codex-v173','codex-runtime','','{"input_tokens":10,"cached_input_tokens":8,"output_tokens":1}');
	`+usageDDL); err != nil {
		t.Fatal(err)
	}

	var version, laterColumns, usageObjects int
	if err := db.QueryRowContext(ctx, `SELECT (SELECT MAX(version) FROM schema_migrations),
		(SELECT COUNT(*) FROM pragma_table_info('runtime_config_snapshots') WHERE name IN ('agy_account_id','account_mode')) +
		(SELECT COUNT(*) FROM pragma_table_info('backend_sessions') WHERE name='agy_account_id'),
		(SELECT COUNT(*) FROM sqlite_schema WHERE name IN ('backend_session_usage','idx_backend_session_usage_session','idx_turns_session_usage'))`,
	).Scan(&version, &laterColumns, &usageObjects); err != nil {
		t.Fatal(err)
	}
	if version != 173 || laterColumns != 0 || usageObjects != wantUsageObjects {
		t.Fatalf("invalid pre-upgrade schema: version=%d, later columns=%d, usage table/indexes=%d, want %d", version, laterColumns, usageObjects, wantUsageObjects)
	}
}
