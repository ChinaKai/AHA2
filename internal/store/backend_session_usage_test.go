package store

import (
	"fmt"
	"path/filepath"
	"reflect"
	"testing"
	"time"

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
		if err := upsertBackendSession(ctx, db.db, session, false); err != nil {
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

	want := map[string]float64{"claude": 23 * claudeTurns, "codex": 110, "dsh": 49, "no-snapshot": 6}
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
		claude.Counters.Reasoning != claudeTurns || !claude.SourceTurnSequence.Valid || claude.SourceTurnSequence.Int64 != int64(turn.Sequence+claudeTurns) {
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

func TestBackendSessionUsageTerminalWrites(t *testing.T) {
	for _, tc := range []struct {
		backend               string
		first, next           string
		firstRaw, nextRaw     string
		firstTotal, nextTotal float64
	}{
		{"claude", `{"input_tokens":10,"cache_read_input_tokens":8,"output_tokens":3}`,
			`{"input_tokens":20,"cache_read_input_tokens":9,"cache_creation_input_tokens":2,"output_tokens":4}`,
			`{"input_tokens":10,"cache_read_input_tokens":8,"output_tokens":3}`,
			`{"input_tokens":20,"cache_read_input_tokens":9,"cache_creation_input_tokens":2,"output_tokens":4}`, 21, 56},
		{"agy", `{"input_tokens":10,"cached_input_tokens":80,"output_tokens":3}`,
			`{"input_tokens":20,"cached_input_tokens":90,"cache_creation_input_tokens":2,"output_tokens":4}`,
			`{"input_tokens":10,"cached_input_tokens":80,"output_tokens":3}`,
			`{"input_tokens":20,"cached_input_tokens":90,"cache_creation_input_tokens":2,"output_tokens":4}`, 93, 209},
		{"codex", `{"input_tokens":100,"cached_input_tokens":80,"output_tokens":10}`,
			`{"input_tokens":130,"cached_input_tokens":100,"output_tokens":15}`,
			`{"input_tokens":100,"cached_input_tokens":80,"output_tokens":10}`,
			`{"input_tokens":30,"cached_input_tokens":20,"output_tokens":5}`, 110, 145},
		{"dsh", `{"input_tokens":10,"output_tokens":2,"total_tokens":50}`,
			`{"input_tokens":20,"output_tokens":3,"total_tokens":73}`,
			`{"input_tokens":10,"output_tokens":2,"total_tokens":50}`,
			`{"input_tokens":20,"output_tokens":3,"total_tokens":73}`, 50, 73},
	} {
		t.Run(tc.backend, func(t *testing.T) {
			db, task, first, snapshot := sessionUsageTestFixture(t)
			ctx := t.Context()
			session := domain.BackendSession{ID: "session", TaskID: task.ID, AgentID: first.AgentID,
				WorkspaceID: task.WorkspaceID, Backend: tc.backend, ModelID: snapshot.ModelID, Status: "active",
				ContextUsageJSON: tc.first}
			first.BackendSessionID, first.Status = session.ID, domain.TurnSucceeded
			first.Usage = decodeJSON(tc.firstRaw, map[string]any{})
			if err := db.FinishTurn(ctx, first, domain.TurnRunning, session, true); err != nil {
				t.Fatal(err)
			}
			assertUsage := func(id, status string, total float64, sequence int) {
				t.Helper()
				checkTaskUsageReads(t, db, task.ID)
				rows, err := db.ListSessionUsageForAgent(ctx, task.ID, first.AgentID)
				if err != nil {
					t.Fatal(err)
				}
				for _, u := range rows {
					if u.ID == id {
						if u.Total != total || u.Status != status || u.SourceTurnSequence.Int64 != int64(sequence) {
							t.Fatalf("summary=%+v, want %s %v at %d", u, status, total, sequence)
						}
						return
					}
				}
				t.Fatalf("missing %s in %+v", id, rows)
			}
			if err := db.FinishTurn(ctx, first, domain.TurnRunning, session, true); err == nil {
				t.Fatal("a duplicate settlement unexpectedly won the status transition")
			}
			if err := db.FinishTurn(ctx, first, domain.TurnSucceeded, session, true); err == nil {
				t.Fatal("a terminal turn unexpectedly replaced the provider session")
			}
			assertUsage(session.ID, "active", tc.firstTotal, first.Sequence)
			second := first
			second.ID, second.Sequence, second.Status = "second", first.Sequence+1, domain.TurnRunning
			second.Usage = decodeJSON(tc.nextRaw, map[string]any{})
			if err := db.CreateTurn(ctx, second); err != nil {
				t.Fatal(err)
			}
			assertUsage(session.ID, "active", tc.firstTotal, first.Sequence)
			session.ContextUsageJSON = tc.next
			second.Status = domain.TurnSucceeded

			// A failing summary write rolls back the turn and the provider baseline.
			_, err := db.db.ExecContext(ctx, `CREATE TRIGGER fail_session_usage BEFORE UPDATE ON backend_session_usage
				BEGIN SELECT RAISE(ABORT,'fixture summary failure'); END`)
			if err != nil {
				t.Fatal(err)
			}
			if err := db.FinishTurn(ctx, second, domain.TurnRunning, session, false); err == nil {
				t.Fatal("terminal write unexpectedly committed")
			}
			storedTurn, err := db.Turn(ctx, second.ID)
			if err != nil || storedTurn.Status != domain.TurnRunning {
				t.Fatalf("turn after rollback = %+v, err=%v", storedTurn, err)
			}
			rows, err := db.ListBackendSessionsForAgent(ctx, task.ID, first.AgentID)
			if err != nil || len(rows) != 1 || rows[0].ContextUsageJSON != tc.first {
				t.Fatalf("baseline after rollback = %+v, err=%v", rows, err)
			}
			if _, err := db.db.ExecContext(ctx, `DROP TRIGGER fail_session_usage`); err != nil {
				t.Fatal(err)
			}
			if err := db.FinishTurn(ctx, second, domain.TurnRunning, session, false); err != nil {
				t.Fatal(err)
			}
			if err := db.FinishTurn(ctx, second, domain.TurnRunning, session, false); err == nil {
				t.Fatal("a second terminal transition should lose the status comparison")
			}
			if err := db.UpdateTurn(ctx, second, domain.TurnSucceeded); err != nil {
				t.Fatal(err)
			}
			assertUsage(session.ID, "active", tc.nextTotal, second.Sequence)

			if tc.backend == "claude" || tc.backend == "agy" {
				first.Usage["input_tokens"] = float64(15)
				if err := db.UpdateTurn(ctx, first, domain.TurnSucceeded); err != nil {
					t.Fatal(err)
				}
				assertUsage(session.ID, "active", tc.nextTotal+5, second.Sequence)
				second.Usage = nil
				if err := db.UpdateTurn(ctx, second, domain.TurnSucceeded); err != nil {
					t.Fatal(err)
				}
				assertUsage(session.ID, "active", tc.firstTotal+5, first.Sequence)
			}
		})
	}
}

func TestBackendSessionUsageResetSupersedeAndRecovery(t *testing.T) {
	db, task, turn, snapshot := sessionUsageTestFixture(t)
	ctx := t.Context()
	finish := func(id, raw string) {
		t.Helper()
		session := domain.BackendSession{ID: id, TaskID: task.ID, AgentID: turn.AgentID, WorkspaceID: task.WorkspaceID,
			Backend: "claude", ModelID: snapshot.ModelID, Status: "active", ContextUsageJSON: raw}
		turn.BackendSessionID, turn.Status = id, domain.TurnSucceeded
		turn.Usage = decodeJSON(raw, map[string]any{})
		if err := db.FinishTurn(ctx, turn, domain.TurnRunning, session, true); err != nil {
			t.Fatal(err)
		}
	}
	next := func(id string) {
		t.Helper()
		turn.ID, turn.Sequence, turn.Status = id, turn.Sequence+1, domain.TurnRunning
		turn.Usage = nil
		if err := db.CreateTurn(ctx, turn); err != nil {
			t.Fatal(err)
		}
	}
	finish("old", `{"input_tokens":30}`)
	if _, err := db.RotateAgentBackendSession(ctx, task.ID, turn.AgentID, "reset", nil); err != nil {
		t.Fatal(err)
	}
	next("turn-two")
	finish("middle", `{"input_tokens":10}`)
	next("turn-three")
	finish("new", `{}`)
	next("recovered")
	turn.Usage = map[string]any{"input_tokens": 7}
	if err := db.UpdateTurn(ctx, turn, domain.TurnRunning); err != nil {
		t.Fatal(err)
	}
	totals := func() map[string]float64 {
		t.Helper()
		checkTaskUsageReads(t, db, task.ID)
		sessions, err := db.ListSessionUsageForAgent(ctx, task.ID, turn.AgentID)
		if err != nil {
			t.Fatal(err)
		}
		result := make(map[string]float64)
		for _, u := range sessions {
			result[u.ID+"/"+u.Status] = u.Total
		}
		return result
	}
	want := map[string]float64{"old/reset": 30, "middle/superseded": 10, "new/active": 0}
	if got := totals(); !reflect.DeepEqual(got, want) {
		t.Fatalf("before recovery got %v, want %v", got, want)
	}
	if _, err := db.RecoverInterrupted(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	want["new/active"] = 7
	if got := totals(); !reflect.DeepEqual(got, want) {
		t.Fatalf("after recovery got %v, want %v", got, want)
	}
}

func TestRecoverInterruptedRebuildsMissingSessionUsageOnce(t *testing.T) {
	db, task, first, snapshot := sessionUsageTestFixture(t)
	ctx := t.Context()
	session := domain.BackendSession{
		ID: "claude", TaskID: task.ID, AgentID: first.AgentID, WorkspaceID: task.WorkspaceID,
		Backend: "claude", ModelID: snapshot.ModelID, Status: "active",
	}
	if err := db.UpsertBackendSession(ctx, session); err != nil {
		t.Fatal(err)
	}
	first.BackendSessionID = session.ID
	first.Usage = map[string]any{"input_tokens": 7}
	if err := db.UpdateTurn(ctx, first, domain.TurnRunning); err != nil {
		t.Fatal(err)
	}
	second := first
	second.ID, second.Sequence = "second-interrupted", first.Sequence+1
	second.RoundID = insertLiveInboxTestRound(t, db, task).ID
	second.Usage = map[string]any{"input_tokens": 5}
	if err := db.CreateTurn(ctx, second); err != nil {
		t.Fatal(err)
	}
	if _, err := db.db.ExecContext(ctx, `DELETE FROM backend_session_usage WHERE backend_session_id=?`, session.ID); err != nil {
		t.Fatal(err)
	}
	for _, wantTurns := range []int{2, 0} {
		got, err := db.RecoverInterrupted(ctx, time.Now())
		if err != nil || got.Turns != wantTurns {
			t.Fatalf("recovered %+v, err=%v, want %d turns", got, err, wantTurns)
		}
		usages, err := db.ListSessionUsageForAgent(ctx, task.ID, first.AgentID)
		if err != nil || len(usages) != 1 || usages[0].Total != 12 ||
			usages[0].SourceTurnSequence.Int64 != int64(second.Sequence) {
			t.Fatalf("session usage=%+v, err=%v, want 12 tokens at sequence %d", usages, err, second.Sequence)
		}
	}
}

func TestAgySessionUsageUpgrade(t *testing.T) {
	db, task, turn, snapshot := sessionUsageTestFixture(t)
	ctx := t.Context()
	snapshot.ID, snapshot.Backend = "agy-snapshot", "agy"
	if err := db.CreateRuntimeSnapshot(ctx, snapshot); err != nil {
		t.Fatal(err)
	}
	session := domain.BackendSession{ID: "agy", TaskID: task.ID, AgentID: "main", WorkspaceID: task.WorkspaceID, ModelID: snapshot.ModelID, Backend: "agy", Status: "active", ContextUsageJSON: `{"input_tokens":8909,"cached_input_tokens":169416,"output_tokens":760}`}
	if err := db.UpsertBackendSession(ctx, session); err != nil {
		t.Fatal(err)
	}
	for i, c := range [][3]int{{33417, 94419, 5008}, {35261, 536245, 8135}, {8909, 169416, 760}} {
		raw := fmt.Sprintf(`{"input_tokens":%d,"cached_input_tokens":%d,"output_tokens":%d}`, c[0], c[1], c[2])
		if _, err := db.db.ExecContext(ctx, `INSERT INTO turns(id,task_id,agent_id,sequence,input_message_id,status,backend_session_id,runtime_config_snapshot_id,queued_at,usage_json)
 VALUES(?,?,'main',?,?,'succeeded','agy',?,'',?)`, fmt.Sprintf("agy-%d", i), task.ID, turn.Sequence+i+1, turn.InputMessageID, snapshot.ID, raw); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.db.ExecContext(ctx, `DELETE FROM schema_migrations WHERE version=209;
 UPDATE backend_session_usage SET input_tokens=8909,cached_input_tokens=169416,output_tokens=760,total_tokens=170176 WHERE backend_session_id='agy'`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(ctx, db.path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	var total float64
	if err := reopened.db.QueryRowContext(ctx, `SELECT total_tokens FROM backend_session_usage WHERE backend_session_id='agy'`).Scan(&total); err != nil || total != 891570 {
		t.Fatalf("backfill total=%v err=%v", total, err)
	}
	totals, err := reopened.TaskListTokenTotals(ctx, []string{task.ID})
	if err != nil || totals[task.ID] != 891570 {
		t.Fatalf("list totals=%v err=%v", totals, err)
	}
	summary, err := reopened.TaskUsage(ctx, task.ID)
	if err != nil || summary.Total != 891570 || summary.UncachedInput != 77587 ||
		summary.CacheRead != 800080 || summary.Output != 13903 || len(summary.ByModel) != 1 ||
		summary.ByModel[0].TurnCount != 3 || summary.ByModel[0].Share != 1 {
		t.Fatalf("task summary=%+v err=%v", summary, err)
	}
}
