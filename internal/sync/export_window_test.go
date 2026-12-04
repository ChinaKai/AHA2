package sync

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

func TestSyncLocalExportWindowsResumeAndLimitEnqueue(t *testing.T) {
	ctx := t.Context()
	var queries []string
	store.SetSQLQueryObserverForTest(func(query string) { queries = append(queries, query) })
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "source.db"))
	store.SetSQLQueryObserverForTest(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	task := seedSyncExportTask(t, database)
	created := time.Now().UTC()
	for i := range 9 {
		id := fmt.Sprintf("message-%02d", i)
		if _, err := database.AddConversationItem(ctx, domain.ConversationItem{ID: id, TaskID: task.ID, Category: "chat", Kind: "user_message", Summary: id, CreatedAt: created}); err != nil {
			t.Fatal(err)
		}
	}
	full, err := ExportBusinessObjectsForDevice(ctx, database, "device")
	if err != nil {
		t.Fatal(err)
	}
	// Deliberately leave every queued item pending between runs. A slow remote
	// must not cause each local window to re-enqueue the same prefix.
	runner := Runner{Store: database, ExportCursor: &ExportCursor{}}
	queries = nil
	runs := 0
	for ; runs < 100; runs++ {
		preview, err := runner.prepareLocalExport(ctx, "device", true, 3, 4, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		if count := preview.Upserts + preview.Deletes; count > 3 {
			t.Fatalf("run %d exported %d objects", runs, count)
		}
		if !preview.LocalTruncated {
			break
		}
	}
	if runs == 0 || runs == 100 {
		t.Fatalf("runs before completion=%d", runs)
	}
	var limited, scannedSummaries int
	for _, query := range queries {
		if !strings.Contains(query, "FROM conversation_items") {
			continue
		}
		if strings.Contains(query, "AND sequence>? ORDER BY sequence LIMIT ?") {
			limited++
		}
		if strings.Contains(query, "summary") && !strings.Contains(query, "WHERE id IN") {
			scannedSummaries++
		}
	}
	if limited < 2 || scannedSummaries != 0 {
		t.Fatalf("conversation windows=%d full summary scans=%d", limited, scannedSummaries)
	}
	queued, err := database.PendingSync(ctx, "default", 500, time.Now().UTC())
	if err != nil || len(queued) != len(full) {
		t.Fatalf("queued=%d want=%d err=%v", len(queued), len(full), err)
	}
	keys := make(map[string]string, len(queued))
	for _, item := range queued {
		keys[item.Object.IdempotencyKey] = string(item.Object.Payload)
	}
	for _, object := range full {
		if keys[object.IdempotencyKey] != string(object.Payload) {
			t.Errorf("missing or changed payload for %s", object.IdempotencyKey)
		}
	}
	preview, err := runner.prepareLocalExport(ctx, "device", true, 3, 4, time.Nanosecond)
	if err != nil || !preview.LocalTruncated || preview.Upserts != 0 || preview.Deletes != 0 {
		t.Fatalf("expired window: preview=%+v err=%v", preview, err)
	}
}

func TestEnqueueSyncBatchRollsBackOnInvalidItem(t *testing.T) {
	ctx := t.Context()
	database := businessStore(t)
	valid := domain.SyncOutboxItem{Scope: "default", Object: domain.SyncObject{Type: "note", ID: "one", Operation: "upsert", IdempotencyKey: "note:one"}}
	invalid := domain.SyncOutboxItem{Scope: "default"}
	if err := database.EnqueueSyncBatch(ctx, []domain.SyncOutboxItem{valid, invalid}); err == nil {
		t.Fatal("invalid batch succeeded")
	}
	if count, err := database.SyncOutboxCount(ctx, "default"); err != nil || count != 0 {
		t.Fatalf("failed batch count=%d err=%v", count, err)
	}
	if err := database.EnqueueSyncBatch(ctx, []domain.SyncOutboxItem{valid, valid}); err != nil {
		t.Fatal(err)
	}
	if count, err := database.SyncOutboxCount(ctx, "default"); err != nil || count != 1 {
		t.Fatalf("duplicate batch count=%d err=%v", count, err)
	}
}
