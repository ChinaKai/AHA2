package store

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func TestSyncHistoryChangesUseBoundedQueueAndAckBySequence(t *testing.T) {
	ctx := t.Context()
	database, err := Open(ctx, filepath.Join(t.TempDir(), "sync.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	task := createStoreTestTask(t, database)
	now := time.Now().UTC()
	addItem := func(id string) {
		t.Helper()
		if _, err := database.AddConversationItem(ctx, domain.ConversationItem{
			ID: id, TaskID: task.ID, Category: "chat", Kind: "user_message", CreatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
	}
	addItem("before-config")
	if err := database.PutSyncSettings(ctx, domain.SyncSettings{Scope: "default", IntervalSeconds: 300}); err != nil {
		t.Fatal(err)
	}
	addItem("one")
	addItem("two")
	page, err := database.SyncHistoryChanges(ctx, 1)
	if err != nil || len(page) != 1 || page[0].ObjectID != "one" {
		t.Fatalf("first page=%+v err=%v", page, err)
	}
	if _, err := database.db.ExecContext(ctx, `UPDATE conversation_items SET created_at=? WHERE id='one'`, timeString(now.Add(time.Second))); err != nil {
		t.Fatal(err)
	}
	if err := database.AckSyncHistoryChanges(ctx, page); err != nil {
		t.Fatal(err)
	}
	remaining, err := database.SyncHistoryChanges(ctx, 10)
	if err != nil || len(remaining) != 2 || remaining[0].ObjectID != "two" || remaining[1].ObjectID != "one" || remaining[1].Sequence <= page[0].Sequence {
		t.Fatalf("ack should leave newer change: first=%+v remaining=%+v err=%v", page, remaining, err)
	}
	if err := database.AckSyncHistoryChanges(ctx, remaining); err != nil {
		t.Fatal(err)
	}
	addItem("three")
	next, err := database.SyncHistoryChanges(ctx, 1)
	if err != nil || len(next) != 1 || next[0].Sequence <= remaining[1].Sequence {
		t.Fatalf("sequence reused after emptying queue: remaining=%+v next=%+v err=%v", remaining, next, err)
	}

	rows, err := database.db.QueryContext(ctx, "EXPLAIN QUERY PLAN "+syncHistoryChangesQuery, 100)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	details := strings.Join(plan, "\n")
	t.Log(details)
	if !strings.Contains(details, "SCAN c") || !strings.Contains(details, "SEARCH t USING INDEX") ||
		!strings.Contains(details, "SEARCH w USING INDEX") || strings.Contains(details, "TEMP B-TREE") {
		t.Fatalf("expected ordered scan of the bounded queue and indexed task/workspace lookups, got %s", details)
	}
}
