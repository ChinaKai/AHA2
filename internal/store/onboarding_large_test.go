package store

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// cloneStoreRows copies one row of table n times in one statement, the column
// expressions in set replacing the copied values (i is the copy's number).
func cloneStoreRows(tb testing.TB, database *Store, table, sourceID string, n int, set map[string]string) {
	tb.Helper()
	ctx := context.Background()
	rows, err := database.db.QueryContext(ctx, `SELECT name FROM pragma_table_info(?)`, table)
	if err != nil {
		tb.Fatal(err)
	}
	var columns, values []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			tb.Fatal(err)
		}
		columns = append(columns, name)
		if expression, ok := set[name]; ok {
			values = append(values, expression)
		} else {
			values = append(values, "s."+name)
		}
	}
	rows.Close()
	statement := fmt.Sprintf(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<%d)
		INSERT INTO %s(%s) SELECT %s FROM n, %s s WHERE s.id=?`, n, table, strings.Join(columns, ","), strings.Join(values, ","), table)
	if _, err := database.db.ExecContext(ctx, statement, sourceID); err != nil {
		tb.Fatal(err)
	}
}

// The setup guide reads the first Task on every open. On a library of 8,000
// Tasks and 4,000 handoffs (task-1104 review: a per-Task NOT EXISTS over
// channel_handoffs took 3.6 s here) it has to stay in milliseconds. The
// handoffs name the 4,000 oldest Tasks, so the read walks past all of them.
// The bound is loose on purpose; the log line has the measured time.
func TestOnboardingTasksLargeLibraryStaysFast(t *testing.T) {
	if testing.Short() {
		t.Skip("builds an 8,000-Task library")
	}
	ctx := context.Background()
	database, err := Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	base := createStoreTestTask(t, database)
	host := base
	host.ID, host.Code = "task_handoff", ""
	if err := database.CreateTask(ctx, host); err != nil {
		t.Fatal(err)
	}
	channel := createChannelHistoryFixture(t, database, host.ID, base.ID)
	cloneStoreRows(t, database, "tasks", base.ID, 8000, map[string]string{
		"id": `printf('task_%05d_bench', i)`, "code": `printf('bench-%05d', i)`,
		"created_at": `strftime('%Y-%m-%dT%H:%M:%fZ', '2020-01-01', '+' || i || ' seconds')`,
	})
	var inbox string
	if err := database.db.QueryRowContext(ctx, `SELECT origin_inbox_id FROM channel_handoffs WHERE id=?`, channel.handoffID).Scan(&inbox); err != nil {
		t.Fatal(err)
	}
	cloneStoreRows(t, database, "channel_inbox_dedup", inbox, 4000, map[string]string{
		"id": `'inbox_bench_' || i`, "external_event_id": `'event_bench_' || i`,
	})
	cloneStoreRows(t, database, "channel_handoffs", channel.handoffID, 4000, map[string]string{
		"id": `'handoff_bench_' || i`, "origin_inbox_id": `'inbox_bench_' || i`, "created_task_id": `printf('task_%05d_bench', i)`,
	})
	var tasks, handoffs int
	if err := database.db.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM tasks),(SELECT COUNT(*) FROM channel_handoffs)`).Scan(&tasks, &handoffs); err != nil || tasks < 8000 || handoffs < 4000 {
		t.Fatalf("library has %d Tasks and %d handoffs (%v)", tasks, handoffs, err)
	}
	const reads = 5
	slowest := time.Duration(0)
	started := time.Now()
	for range reads {
		began := time.Now()
		_, first, err := database.OnboardingTasks(ctx)
		if err != nil || first.ID != "task_04001_bench" {
			t.Fatalf("first = %q, %v", first.ID, err)
		}
		slowest = max(slowest, time.Since(began))
	}
	t.Logf("%d Tasks, %d handoffs: %v per read, slowest %v", tasks, handoffs, time.Since(started)/reads, slowest)
	if slowest > time.Second {
		t.Fatalf("reading the first Task took %v", slowest)
	}
}
