package store

import (
	"fmt"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func sessionUsageTestFixture(t *testing.T) (*Store, domain.Task, domain.Turn, domain.RuntimeConfigSnapshot) {
	t.Helper()
	database, err := Open(t.Context(), filepath.Join(t.TempDir(), "usage.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	task, _, turn := liveInboxTestTurn(t, database)
	snapshot, err := database.RuntimeSnapshot(t.Context(), task.RuntimeConfigSnapshotID)
	if err != nil {
		t.Fatal(err)
	}
	turn, err = database.Turn(t.Context(), turn.ID)
	if err != nil {
		t.Fatal(err)
	}
	return database, task, turn, snapshot
}

func TestBackendSessionUsageMigrationResumesAndRepairs(t *testing.T) {
	db, task, turn, snapshot := sessionUsageTestFixture(t)
	ctx := t.Context()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`DELETE FROM schema_migrations WHERE version=174;
		DROP TABLE backend_session_usage; DROP INDEX idx_turns_session_usage`)
	for _, session := range []domain.BackendSession{
		{ID: "claude", Backend: "claude", Status: "superseded", ContextUsageJSON: `{"input_tokens":999999}`},
		{ID: "codex", Backend: "codex", Status: "reset", ContextUsageJSON: `{"input_tokens":100,"cached_input_tokens":80,"output_tokens":10}`},
		{ID: "dsh", Backend: "dsh", Status: "active", ContextUsageJSON: `{"input_tokens":2,"total_tokens":49,"context_used_tokens":9000}`},
		{ID: "no-snapshot", Backend: "codex", Status: "reset", ContextUsageJSON: `{"malformed"`},
	} {
		session.TaskID, session.AgentID, session.WorkspaceID, session.ModelID = task.ID, "main", task.WorkspaceID, snapshot.ModelID
		if err := db.UpsertBackendSession(ctx, session); err != nil {
			t.Fatal(err)
		}
	}
	// One more Claude turn than a single migration transaction can process.
	// Raw data comes from the pre-upgrade schema, including usage-only and
	// malformed records that have no readable counters.
	const claudeTurns = backendSessionUsageBatch + 1
	exec(`WITH RECURSIVE fixture(n) AS (
		SELECT 1 UNION ALL SELECT n+1 FROM fixture WHERE n<?
	)
	INSERT INTO turns(id,task_id,agent_id,sequence,input_message_id,status,backend_session_id,runtime_config_snapshot_id,queued_at,usage_json)
	SELECT 'fixture-'||n,?,?,?+n,?,'succeeded','claude',?,'',?
	FROM fixture`, claudeTurns, task.ID, "main", turn.Sequence, turn.InputMessageID, snapshot.ID,
		`{"input_tokens":10,"cache_read_input_tokens":8,"cache_creation_input_tokens":2,"output_tokens":3,"reasoning_output_tokens":1,"context_tokens":50}`)
	seq := turn.Sequence + claudeTurns
	for _, row := range []struct{ agent, session, raw string }{
		{"main", "claude", `{"corrupt"`},
		{"other", "claude", `{"input_tokens":100000}`},
		{"main", "codex", `{"input_tokens":10,"cached_input_tokens":8,"output_tokens":1}`},
		{"main", "dsh", `{"input_tokens":1,"total_tokens":23}`},
		{"main", "no-snapshot", `{"input_tokens":4,"output_tokens":2}`},
		{"main", "no-snapshot", `{}`},
	} {
		seq++
		exec(`INSERT INTO turns(id,task_id,agent_id,sequence,input_message_id,status,backend_session_id,runtime_config_snapshot_id,queued_at,usage_json)
			VALUES(?,?,?,?,?,'succeeded',?,?,'',?)`, fmt.Sprintf("extra-%d", seq), task.ID, row.agent, seq,
			turn.InputMessageID, row.session, snapshot.ID, row.raw)
	}

	exec(backendSessionUsageSchema)
	if ready, err := db.repairSessionUsagePage(ctx, task.ID, "main", "claude"); err != nil || ready {
		t.Fatalf("first page ready=%v, err=%v", ready, err)
	}
	var cursor int64
	if err := db.db.QueryRowContext(ctx, `SELECT backfill_cursor FROM backend_session_usage WHERE backend_session_id='claude'`).Scan(&cursor); err != nil ||
		cursor != int64(turn.Sequence+backendSessionUsageBatch) {
		t.Fatalf("persisted cursor=%d, err=%v", cursor, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(ctx, db.path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()

	want := map[string]float64{"claude": 21 * claudeTurns, "codex": 110, "dsh": 49, "no-snapshot": 6}
	read := func() map[string]SessionUsage {
		t.Helper()
		sessions, err := reopened.ListSessionUsageForAgent(ctx, task.ID, "main")
		if err != nil {
			t.Fatal(err)
		}
		totals := make(map[string]float64)
		result := make(map[string]SessionUsage)
		for _, u := range sessions {
			totals[u.ID], result[u.ID] = u.Total, u
			if !u.ready() {
				t.Fatalf("summary still incomplete: %+v", u)
			}
		}
		if !reflect.DeepEqual(totals, want) {
			t.Fatalf("totals=%v, want %v", totals, want)
		}
		return result
	}
	first := read()
	claude := first["claude"]
	if claude.Counters.CacheRead != 8*claudeTurns || claude.Counters.CacheWrite != 2*claudeTurns ||
		claude.Counters.Reasoning != claudeTurns || claude.SourceTurnSequence != int64(turn.Sequence+claudeTurns) {
		t.Fatalf("Claude summary=%+v", claude)
	}
	if version := migrationVersionCount(t, reopened, backendSessionUsageVersion); version != 1 {
		t.Fatalf("migration recorded %d times", version)
	}
	if err := reopened.migrateBackendSessionUsage(ctx); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(read(), first) {
		t.Fatal("re-entering the migration rewrote complete summaries")
	}
	if _, err := reopened.db.ExecContext(ctx, `DELETE FROM backend_session_usage WHERE backend_session_id='claude';
		UPDATE backend_session_usage SET total_tokens=999 WHERE backend_session_id='codex'`); err != nil {
		t.Fatal(err)
	}
	repaired := read()
	if repaired["claude"].updatedAt == first["claude"].updatedAt || repaired["codex"].updatedAt == first["codex"].updatedAt ||
		!reflect.DeepEqual(read(), repaired) {
		t.Fatal("missing/corrupt summaries were not repaired once and persisted")
	}
}
