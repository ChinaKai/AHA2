package store

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func dropTaskUsageVersionsSQL() string {
	var sql strings.Builder
	for _, trigger := range usageTriggers {
		sql.WriteString("DROP TRIGGER " + strings.Fields(trigger)[0] + ";")
	}
	return sql.String() + "DROP TABLE task_usage_versions; DELETE FROM schema_migrations WHERE version=215;"
}

// Compare each public view with its original full read, including group
// identities, timing, retry overlap and absent vs zero totals. Call twice to
// exercise the cached result as well as the first read after a mutation.
func checkTaskUsageReads(t *testing.T, db *Store, ids ...string) {
	t.Helper()
	ctx := t.Context()
	tx, err := db.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	wantList, err := readTaskListTotals(ctx, tx, ids)
	if err != nil {
		t.Fatal(err)
	}
	wantDetail := map[string]domain.TaskUsageSummary{}
	for _, id := range ids {
		wantDetail[id], err = readTaskUsage(ctx, tx, id)
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		got, err := db.TaskListTokenTotals(ctx, ids)
		if err != nil || !maps.Equal(got, wantList) {
			t.Fatalf("list=%v err=%v want=%v", got, err, wantList)
		}
		for id, want := range wantDetail {
			s, err := db.TaskUsage(ctx, id)
			if err != nil || !reflect.DeepEqual(s, want) {
				t.Fatalf("detail[%s]=%+v err=%v want=%+v", id, s, err, want)
			}
			// A caller (including the live throughput decorator) owns the result.
			s.Current = &domain.Throughput{ModelTPS: 3}
			if len(s.ByAgent) > 0 {
				s.ByAgent[0].TurnCount = -1
			}
			if len(s.ByModel) > 0 {
				s.ByModel[0].ModelName = "modified"
			}
			got[id] = -1
		}
	}
}

func TestTaskUsageCacheChanges(t *testing.T) {
	db, task, turn, snap := sessionUsageTestFixture(t)
	ctx := t.Context()
	other := createStoreTestTask(t, db)
	secondary, err := db.OpenSecondary(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer secondary.Close()
	check := func() {
		t.Helper()
		for _, s := range []*Store{db, secondary} {
			checkTaskUsageReads(t, s, task.ID, other.ID, task.ID)
		}
	}
	check()
	// Import from a separate connection, without going through a Store hook.
	conn := rawConn(t, db)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := conn.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
		check()
	}
	exec(`WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<24)
	INSERT INTO turns(id,task_id,agent_id,sequence,input_message_id,status,runtime_config_snapshot_id,queued_at,backend_session_id,usage_json)
	SELECT 'bulk-'||i,?,CASE WHEN i%2 THEN 'main' ELSE 'helper' END,i+1,?,
		CASE i%4 WHEN 0 THEN 'succeeded' WHEN 1 THEN 'failed' WHEN 2 THEN 'interrupted' ELSE 'blocked' END,?,'',
		CASE i%6 WHEN 0 THEN '' WHEN 1 THEN 'claude' WHEN 2 THEN 'codex' WHEN 3 THEN 'dsh' WHEN 4 THEN 'agy' ELSE 'orphan' END,
		CASE i WHEN 4 THEN 'broken' WHEN 7 THEN '{}' ELSE '{"input_tokens":9,"output_tokens":3,"model_active_ms":20,"total_tokens":80,"cache_read_input_tokens":4,"model_usage":{"child":{"output_tokens":2}}}' END FROM n`, task.ID, turn.InputMessageID, snap.ID)
	exec(`INSERT INTO backend_sessions(id,task_id,agent_id,workspace_id,backend,model_id,env_group_revision,status,context_usage_json,created_at,last_used_at)
	SELECT value,?,'main',?,value,?,1,'active','{"input_tokens":200,"output_tokens":30,"total_tokens":240}','',''
	FROM json_each('["codex","claude","dsh","agy"]')`, task.ID, task.WorkspaceID, snap.ModelID)
	exec(`UPDATE turns SET usage_json='{"input_tokens":19,"cached_input_tokens":7}' WHERE id='bulk-7'`)
	exec(`UPDATE turns SET usage_json='{}' WHERE id='bulk-1'`)
	exec(`UPDATE turns SET first_event_at='2026-01-01T00:00:00Z',backend_finished_at='2026-01-01T00:00:01Z' WHERE id='bulk-2'`)
	exec(`UPDATE turns SET status='running' WHERE id='bulk-3'`)
	exec(`UPDATE turns SET status='succeeded',backend_session_id='claude',agent_id='sub' WHERE id='bulk-3'`)
	exec(`UPDATE backend_sessions SET context_usage_json='{"input_tokens":310}' WHERE id='codex'`)
	exec(`UPDATE models SET display_name='renamed' WHERE id=?`, snap.ModelID)
	exec(`UPDATE runtime_config_snapshots SET wire_model='changed',backend='claude' WHERE id=?`, snap.ID)
	exec(`UPDATE turns SET task_id=? WHERE id='bulk-6'`, other.ID)
	exec(`UPDATE backend_sessions SET task_id=? WHERE id='codex'`, other.ID)
	exec(`DELETE FROM backend_sessions WHERE task_id=?`, task.ID)
	exec(`DELETE FROM turns WHERE task_id=?`, task.ID)
	if err := db.DeleteTask(ctx, other.ID); err != nil {
		t.Fatal(err)
	}
	check()
	var keys int
	if err := db.db.QueryRow("SELECT count(*) FROM task_usage_versions WHERE scope='task:'||?", other.ID).Scan(&keys); err != nil || keys != 0 {
		t.Fatalf("keys after cascade=%d err=%v", keys, err)
	}
	if err := db.CreateTask(ctx, other); err != nil {
		t.Fatal(err)
	}
	check()
}

func TestTaskUsageCacheColdWarmAndFallback(t *testing.T) {
	var detail, list, versions atomic.Int32
	SetSQLQueryObserverForTest(func(q string) {
		switch q {
		case taskUsageSQL, taskUsageFallbackSQL:
			detail.Add(1)
		case taskListUsageSQL, taskListUsageFallbackSQL:
			list.Add(1)
		case usageVersionsSQL:
			versions.Add(1)
		}
	})
	defer SetSQLQueryObserverForTest(nil)
	db, task, turn, _ := sessionUsageTestFixture(t)
	ctx := t.Context()
	other := createStoreTestTask(t, db)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.db.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	read := func(want float64, histories int32) {
		t.Helper()
		detail.Store(0)
		list.Store(0)
		versions.Store(0)
		m, err := db.TaskListTokenTotals(ctx, []string{task.ID, other.ID, task.ID})
		if err != nil || m[task.ID] != want {
			t.Fatalf("list %v err=%v", m, err)
		}
		if _, ok := m[other.ID]; ok {
			t.Fatal("empty task became a reported zero")
		}
		s, err := db.TaskUsage(ctx, task.ID)
		if err != nil || s.Total != want {
			t.Fatalf("detail=%v err=%v", s, err)
		}
		if versions.Load() != 2 || list.Load() != histories || detail.Load() != histories {
			t.Fatalf("version/list/detail queries %d/%d/%d want 2/%d/%d", versions.Load(), list.Load(), detail.Load(), histories, histories)
		}
	}
	exec(dropTaskUsageVersionsSQL())
	exec(`UPDATE turns SET status='succeeded',usage_json='{"input_tokens":7}' WHERE id=?`, turn.ID)
	read(7, 1) // old read-only schema
	if err := db.migrateTaskUsageVersions(ctx); err != nil {
		t.Fatal(err)
	}
	if err := db.migrateTaskUsageVersions(ctx); err != nil {
		t.Fatal(err)
	}
	read(7, 1)
	read(7, 0)
	exec(`UPDATE tasks SET updated_at='later'; UPDATE turns SET result='edited'`)
	read(7, 0)
	exec(`BEGIN; UPDATE turns SET usage_json='{}'; ROLLBACK`)
	read(7, 0)
	exec(`UPDATE turns SET usage_json='{"input_tokens":9}'`)
	read(9, 1)
	read(9, 0)
	exec(`DROP INDEX idx_turns_usage_timing; DROP INDEX idx_turns_token_usage`)
	read(9, 2)
	read(9, 0)
	exec(`DROP TRIGGER task_usage_turn_update; UPDATE turns SET usage_json='{"input_tokens":11}'`)
	read(11, 2)
	exec(`UPDATE turns SET usage_json='{"input_tokens":12}'`)
	read(12, 2)
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := db.TaskUsage(canceled, task.ID); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := db.TaskListTokenTotals(canceled, []string{task.ID}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if db.PoolStats().InUse != 0 {
		t.Fatal("leaked read connection")
	}
}

func TestTaskUsageCacheLateRead(t *testing.T) {
	for _, q := range []string{taskUsageSQL, taskListUsageSQL} {
		var queries atomic.Int32
		entered, release := make(chan struct{}), make(chan struct{})
		SetSQLQueryObserverForTest(func(query string) {
			if query == q && queries.Add(1) == 1 {
				close(entered)
				<-release
			}
		})
		db, task, turn, _ := sessionUsageTestFixture(t)
		SetSQLQueryObserverForTest(nil)
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		write := func(raw string) {
			t.Helper()
			if _, err := db.db.ExecContext(ctx, "UPDATE turns SET status='succeeded',usage_json=? WHERE id=?", raw, turn.ID); err != nil {
				t.Fatal(err)
			}
		}
		read := func() float64 {
			if q == taskUsageSQL {
				s, err := db.TaskUsage(ctx, task.ID)
				if err != nil {
					t.Error(err)
				}
				return s.Total
			}
			m, err := db.TaskListTokenTotals(ctx, []string{task.ID})
			if err != nil {
				t.Error(err)
			}
			return m[task.ID]
		}
		write(`{"input_tokens":1}`)
		old := make(chan float64, 1)
		go func() { old <- read() }()
		func() {
			defer close(release)
			select {
			case <-entered:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			write(`{"input_tokens":2}`)
			write(`{"input_tokens":3}`)
			if got := read(); got != 3 {
				t.Fatalf("new read=%v", got)
			}
		}()
		if got := <-old; got != 1 {
			t.Fatalf("mixed old revision with new rows: %v", got)
		}
		if got := read(); got != 3 || queries.Load() != 2 {
			t.Fatalf("late read overwrote fresh cache: %v queries=%d", got, queries.Load())
		}
	}
}

func TestTaskUsageCacheLimits(t *testing.T) {
	var c usageLRU[int]
	r := usageRevision{version: 1}
	c.put("a", r, 1, 2)
	c.put("b", r, 2, 2)
	c.get("a", r)
	c.put("c", r, 3, 2)
	if _, hit := c.get("b", r); hit || len(c.entries) != 2 {
		t.Fatal("failed to evict least recently used")
	}
	if cacheableUsageSummary(domain.TaskUsageSummary{ByAgent: make([]*domain.UsageGroup, 257)}) ||
		cacheableUsageSummary(domain.TaskUsageSummary{ByAgent: []*domain.UsageGroup{{AgentID: strings.Repeat("a", 65537)}}}) {
		t.Fatal("oversized detail should bypass cache")
	}
}
