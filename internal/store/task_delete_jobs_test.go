package store

import (
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func TestTaskDeleteJobLifecycle(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := openDataRetentionTestStore(t)
	job := func() domain.TaskDeleteJob {
		t.Helper()
		item, err := s.LatestTaskDeleteJob(ctx, "owner")
		if err != nil {
			t.Fatal(err)
		}
		return item
	}
	if _, err := s.LatestTaskDeleteJob(ctx, "owner"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("empty: %v", err)
	}
	startTaskDeleteTestJob(t, s, "one", "project", 60)
	now := time.Now().UTC()
	if err := s.CreateTaskDeleteJob(ctx, "owner", domain.TaskDeleteJob{ID: "two", Total: 1, StartedAt: now}); !errors.Is(err, ErrTaskDeleteJobRunning) {
		t.Fatalf("second job: %v", err)
	}
	if err := s.DismissTaskDeleteJob(ctx, "owner", "one"); !errors.Is(err, ErrTaskDeleteJobRunning) {
		t.Fatalf("dismiss running: %v", err)
	}
	for i := range 60 {
		if err := s.AddTaskDeleteFailure(ctx, "one", domain.TaskDeleteFailure{TaskID: fmt.Sprint(i), Reason: "changed"}); err != nil {
			t.Fatal(err)
		}
	}
	if item := job(); item.Status != "running" || item.Failed != 60 || len(item.Failures) != maxTaskDeleteFailures || !item.FinishedAt.IsZero() {
		t.Fatalf("failures: %+v", item)
	}
	// Nothing was deleted, so the finished job reads as failed.
	if err := s.FinishTaskDeleteJob(ctx, "one", "", 0); err != nil {
		t.Fatal(err)
	}
	if item := job(); item.Status != "failed" || item.Error != "" || item.FinishedAt.IsZero() {
		t.Fatalf("finished: %+v", item)
	}
	if err := s.AddTaskDeleteFailure(ctx, "one", domain.TaskDeleteFailure{}); err == nil {
		t.Fatal("a finished job must not change")
	}
	startTaskDeleteTestJob(t, s, "two", "project", 3)
	if item := job(); item.ID != "two" || item.Failed != 0 {
		t.Fatalf("the new job replaces the old result: %+v", item)
	}
	if n, err := s.FailInterruptedTaskDeleteJobs(ctx); err != nil || n != 1 {
		t.Fatalf("interrupted: %d %v", n, err)
	}
	if item := job(); item.Status != "failed" || item.Error != "interrupted" {
		t.Fatalf("after restart: %+v", item)
	}
	if _, err := s.LatestTaskDeleteJob(ctx, "someone"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("other owner: %v", err)
	}
	if err := s.DismissTaskDeleteJob(ctx, "someone", "two"); err != nil {
		t.Fatal(err)
	}
	if job().ID != "two" {
		t.Fatal("another owner dismissed the job")
	}
	for range 2 {
		if err := s.DismissTaskDeleteJob(ctx, "owner", "two"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.LatestTaskDeleteJob(ctx, "owner"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("dismissed: %v", err)
	}
}

// Every child row lookup SQLite makes while a Task cascades away must use an
// index. One missing index is a full scan of the child table per deleted row,
// which is what made a batch delete hold the writer for minutes.
func TestTaskDeleteCascadeForeignKeysAreIndexed(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := openDataRetentionTestStore(t)
	strings2 := func(query string, args ...any) [][]string {
		t.Helper()
		rows, err := s.db.QueryContext(ctx, query, args...)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		columns, err := rows.Columns()
		if err != nil {
			t.Fatal(err)
		}
		var result [][]string
		for rows.Next() {
			values := make([]sql.NullString, len(columns))
			pointers := make([]any, len(columns))
			for i := range values {
				pointers[i] = &values[i]
			}
			if err := rows.Scan(pointers...); err != nil {
				t.Fatal(err)
			}
			row := make([]string, len(columns))
			for i := range values {
				row[i] = values[i].String
			}
			result = append(result, row)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return result
	}
	type foreignKey struct {
		child, parent, onDelete string
		columns                 []string
	}
	var keys []foreignKey
	for _, table := range strings2(`SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%'`) {
		byID := map[string]int{}
		for _, row := range strings2(`SELECT id,"table","from",on_delete FROM pragma_foreign_key_list(?) ORDER BY id,seq`, table[0]) {
			index, ok := byID[row[0]]
			if !ok {
				index = len(keys)
				byID[row[0]] = index
				keys = append(keys, foreignKey{child: table[0], parent: row[1], onDelete: row[3]})
			}
			keys[index].columns = append(keys[index].columns, row[2])
		}
	}
	// runtime_config_snapshots rows are deleted explicitly with their Task.
	deleted := map[string]bool{"tasks": true, "runtime_config_snapshots": true}
	for changed := true; changed; {
		changed = false
		for _, key := range keys {
			// channel_subscriptions and channel_task_routes restrict the
			// Task and are deleted explicitly before it.
			explicit := key.parent == "tasks" && (key.child == "channel_subscriptions" || key.child == "channel_task_routes")
			if deleted[key.parent] && !deleted[key.child] && (key.onDelete == "CASCADE" || explicit) {
				deleted[key.child], changed = true, true
			}
		}
	}
	checked := 0
	for _, key := range keys {
		if !deleted[key.parent] {
			continue
		}
		checked++
		want := slices.Clone(key.columns)
		slices.Sort(want)
		indexed := false
		for _, index := range strings2(`SELECT name,partial FROM pragma_index_list(?)`, key.child) {
			// A partial index serves the lookup only when it keeps every
			// non-NULL key.
			if index[1] == "1" {
				definition := strings2(`SELECT sql FROM sqlite_master WHERE name=?`, index[0])
				if !strings.HasSuffix(definition[0][0], "WHERE "+key.columns[0]+" IS NOT NULL") {
					continue
				}
			}
			var columns []string
			for _, row := range strings2(`SELECT name FROM pragma_index_info(?) ORDER BY seqno`, index[0]) {
				columns = append(columns, row[0])
			}
			if len(columns) >= len(want) {
				leading := slices.Clone(columns[:len(want)])
				slices.Sort(leading)
				indexed = indexed || slices.Equal(leading, want)
			}
		}
		if !indexed {
			t.Errorf("%s(%s) references %s without an index", key.child, strings.Join(key.columns, ","), key.parent)
		}
	}
	if checked < 40 {
		t.Fatalf("only %d foreign keys checked", checked)
	}
}
