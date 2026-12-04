package sync

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

func TestSyncHistoryChangesDrainPagesWithinSharedBudgets(t *testing.T) {
	const backlog = 350
	for _, tc := range []struct {
		name                      string
		objectLimit, historyLimit int
		save                      bool
		wantPages                 [][]int
	}{
		{"clears backlog across pages", 800, 4000, true, [][]int{{100, 100, 100, 50}}},
		{"reserves half the object budget", 500, 4000, true, [][]int{{100, 100, 50}, {100}}},
		{"reserves half the history budget", 500, 360, true, [][]int{{100, 80}, {100, 70}}},
		{"preview reads one page", 500, 4000, false, [][]int{{100}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			database := businessStore(t)
			task := seedSyncExportTask(t, database)
			settings := domain.SyncSettings{Scope: "default", DeviceID: "device", Enabled: true, IntervalSeconds: 300}
			if err := database.PutSyncSettings(ctx, settings); err != nil {
				t.Fatal(err)
			}
			now := time.Now().UTC()
			for i := range backlog {
				if _, err := database.AddConversationItem(ctx, domain.ConversationItem{
					ID: fmt.Sprintf("change-%03d", i), TaskID: task.ID, Category: "chat", Kind: "user_message", CreatedAt: now,
				}); err != nil {
					t.Fatal(err)
				}
			}
			remaining, outboxSize := backlog, 0
			seen := make(map[string]bool)
			for round, want := range tc.wantPages {
				var consumed int
				var pages []int
				var pending []domain.SyncOutboxItem
				window := graphExportWindow{
					save: tc.save, remaining: tc.historyLimit, objectLimit: tc.objectLimit,
					objectsUsed: func() int { return consumed },
					flush: func() error {
						pages = append(pages, len(pending))
						consumed += len(pending)
						if tc.save {
							if err := database.EnqueueSyncBatch(ctx, pending); err != nil {
								return err
							}
						}
						pending = nil
						return nil
					},
				}
				runCtx, cancel := context.WithTimeout(ctx, exportTimeLimit)
				err := window.walkChanges(runCtx, database, settings.DeviceID, nil, func(object domain.SyncObject) error {
					if seen[object.IdempotencyKey] {
						t.Fatalf("duplicate change %s in round %d", object.IdempotencyKey, round+1)
					}
					seen[object.IdempotencyKey] = true
					pending = append(pending, domain.SyncOutboxItem{Scope: settings.Scope, Object: object})
					return nil
				})
				cancel()
				if err != nil || !slices.Equal(pages, want) {
					t.Fatalf("round %d flushed pages %v, want %v, err=%v", round+1, pages, want, err)
				}
				if window.remaining != tc.historyLimit-consumed {
					t.Fatalf("round %d remaining history budget=%d, want %d", round+1, window.remaining, tc.historyLimit-consumed)
				}
				if tc.save {
					remaining -= consumed
					outboxSize += consumed
				}
				changes, err := database.SyncHistoryChanges(ctx, backlog+1)
				if err != nil || len(changes) != remaining || window.moreChanges != (remaining > 0) {
					t.Fatalf("round %d pending=%d want=%d moreChanges=%t err=%v", round+1, len(changes), remaining, window.moreChanges, err)
				}
				if count, err := database.SyncOutboxCount(ctx, settings.Scope); err != nil || count != outboxSize {
					t.Fatalf("round %d outbox size=%d want=%d err=%v", round+1, count, outboxSize, err)
				}
			}
		})
	}
}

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

func TestSyncLocalExportPrioritizesChangesDuringHistorySweep(t *testing.T) {
	ctx := t.Context()
	database := businessStore(t)
	task := seedSyncExportTask(t, database)
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	createTurn := func(prefix string, at time.Time) (domain.TaskRound, domain.Turn) {
		t.Helper()
		message := domain.Message{ID: prefix + "-user", TaskID: task.ID, Sender: "owner", Role: "user", Content: prefix, CreatedAt: at}
		round := domain.TaskRound{ID: prefix + "-round", TaskID: task.ID, InputMessageID: message.ID, Status: domain.RoundRunning, CreatedAt: at}
		turn := domain.Turn{ID: prefix + "-turn", TaskID: task.ID, AgentID: "main", InputMessageID: message.ID,
			RuntimeConfigSnapshotID: task.RuntimeConfigSnapshotID, Status: domain.TurnRunning, QueuedAt: at}
		round, turn, err := database.CreateMessageRoundAndTurn(ctx, message, round, turn)
		if err != nil {
			t.Fatal(err)
		}
		return round, turn
	}
	round, turn := createTurn("old", now)
	finalizeReply := func(id string, at time.Time) domain.ConversationItem {
		t.Helper()
		item, err := database.FinalizeTurnReply(ctx, domain.Message{
			ID: id + "-message", TaskID: task.ID, TurnID: turn.ID, Role: "assistant", Sender: "main", CreatedAt: at,
		}, domain.ConversationItem{
			ID: id, TaskID: task.ID, TurnID: turn.ID, RoundID: round.ID,
			AgentID: "main", Category: "chat", Kind: "agent_message", Summary: id, CreatedAt: at,
		})
		if err != nil {
			t.Fatal(err)
		}
		return item
	}
	oldReply := finalizeReply("old-reply", now)
	addConversation := func(id string, at time.Time) {
		t.Helper()
		if _, err := database.AddConversationItem(ctx, domain.ConversationItem{
			ID: id, TaskID: task.ID, Category: "chat", Kind: "user_message", Summary: id, CreatedAt: at,
		}); err != nil {
			t.Fatal(err)
		}
	}
	// Rows predating sync configuration belong to the ordinary history sweep.
	for i := range 31 {
		addConversation(fmt.Sprintf("history-%02d", i), now)
	}
	if err := database.PutSyncSettings(ctx, domain.SyncSettings{Scope: "default", DeviceID: "device", Enabled: true, IntervalSeconds: 300}); err != nil {
		t.Fatal(err)
	}

	runner := Runner{Store: database, ExportCursor: &ExportCursor{}}
	run := func(save bool) Preview {
		t.Helper()
		result, err := runner.prepareLocalExport(ctx, "device", save, 100, 16, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	finished := false
	for range 8 {
		if !run(true).LocalTruncated {
			finished = true
			break
		}
	}
	if !finished {
		t.Fatal("initial history sweep did not finish")
	}
	// Begin the next sweep and move the cursor past the old reply and both
	// round/turn stages, while still leaving many history rows to inspect.
	if got := run(true); !got.LocalTruncated || got.Upserts != 0 || runner.ExportCursor.sequence <= oldReply.Sequence {
		t.Fatalf("cursor did not pass the old versions: %+v cursor=%+v", got, runner.ExportCursor)
	}
	previousSequence := runner.ExportCursor.sequence
	updated := now.Add(time.Minute)
	turn.Status, turn.FinishedAt = domain.TurnSucceeded, updated
	if err := database.UpdateTurn(ctx, turn, domain.TurnRunning); err != nil {
		t.Fatal(err)
	}
	round.Status, round.FinishedAt = domain.RoundCompleted, updated
	if err := database.UpdateRound(ctx, round, domain.RoundRunning); err != nil {
		t.Fatal(err)
	}
	reply := finalizeReply("updated-reply", updated)
	if reply.ID != oldReply.ID || reply.Sequence != oldReply.Sequence {
		t.Fatal("fixture must update the original conversation row")
	}
	newRound, newTurn := createTurn("new", updated)
	addConversation("new-conversation", updated)

	// The new Round, Turn and both conversation rows plus the three
	// version changes must all count once, even if preview overlaps history.
	const changed = 7
	if got := run(false); got.Upserts != changed {
		t.Fatalf("preview upserts=%d, want %d", got.Upserts, changed)
	}
	if got := run(true); got.Upserts != changed || !got.LocalTruncated || runner.ExportCursor.sequence <= previousSequence {
		t.Fatalf("changes or backlog did not progress in the next run: %+v cursor=%+v", got, runner.ExportCursor)
	}
	want := []string{
		TypeRound + ":device:" + round.ID + ":" + timeVersion(updated),
		TypeTurn + ":device:" + turn.ID + ":" + timeVersion(updated),
		conversationObjectKey("device", reply),
		TypeRound + ":device:" + newRound.ID + ":",
		TypeTurn + ":device:" + newTurn.ID + ":",
		conversationObjectKey("device", domain.ConversationItem{ID: "new-conversation", CreatedAt: updated}),
	}
	known, err := database.SyncAppliedOrQueuedKeys(ctx, want)
	if err != nil || len(known) != len(want) {
		t.Fatalf("missing expected versions: got=%v want=%v err=%v", known, want, err)
	}
	if got := run(true); got.Upserts != 0 || got.Deletes != 0 {
		t.Fatalf("queued versions were counted twice: %+v", got)
	}
}

func TestSyncLocalExportAcknowledgesReadOnlyChangesWithoutExporting(t *testing.T) {
	ctx := t.Context()
	database := businessStore(t)
	local := seedSyncExportTask(t, database)
	now := time.Now().UTC()
	workspace := domain.Workspace{
		ID: "readonly-workspace", ProjectID: local.ProjectID, Name: "Remote",
		Locality: "remote", Transport: "ssh", ReadOnly: true, OwnerDeviceID: "remote-device",
	}
	if err := database.CreateWorkspace(ctx, workspace); err != nil {
		t.Fatal(err)
	}
	// Model a retained local row associated with a read-only workspace.
	// Incoming task mirrors live separately and do not create local history.
	readonly := local
	readonly.ID, readonly.Title, readonly.WorkspaceID = "readonly-task", "Read only", workspace.ID
	snapshot, err := database.RuntimeSnapshot(ctx, local.RuntimeConfigSnapshotID)
	if err != nil {
		t.Fatal(err)
	}
	snapshot.ID, snapshot.WorkspaceID = "readonly-snapshot", workspace.ID
	readonly.RuntimeConfigSnapshotID = snapshot.ID
	if _, err := database.CreateTaskWithSnapshot(ctx, snapshot, readonly); err != nil {
		t.Fatal(err)
	}
	if err := database.PutSyncSettings(ctx, domain.SyncSettings{Scope: "default", DeviceID: "device", Enabled: true, IntervalSeconds: 300}); err != nil {
		t.Fatal(err)
	}
	runner := Runner{Store: database, ExportCursor: &ExportCursor{}}
	run := func() Preview {
		t.Helper()
		preview, err := runner.prepareLocalExport(ctx, "device", true, 100, 20, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		return preview
	}
	run() // Queue ordinary metadata before measuring this change page.
	readOnlyItem := domain.ConversationItem{ID: "readonly-reply", TaskID: readonly.ID, Category: "chat", Kind: "agent_message", CreatedAt: now}
	localItem := domain.ConversationItem{ID: "local-reply", TaskID: local.ID, Category: "chat", Kind: "agent_message", CreatedAt: now}
	for _, item := range []domain.ConversationItem{readOnlyItem, localItem} {
		if _, err := database.AddConversationItem(ctx, item); err != nil {
			t.Fatal(err)
		}
	}
	page, err := database.SyncHistoryChanges(ctx, 10)
	if err != nil || len(page) != 2 || !page[0].ReadOnly || page[1].ReadOnly {
		t.Fatalf("expected a mixed change page: %+v err=%v", page, err)
	}
	if got := run(); got.Upserts != 1 || got.Deletes != 0 {
		t.Fatalf("expected only the writable change to be exported: %+v", got)
	}
	localKey, readOnlyKey := conversationObjectKey("device", localItem), conversationObjectKey("device", readOnlyItem)
	queued, err := database.SyncAppliedOrQueuedKeys(ctx, []string{localKey, readOnlyKey})
	if _, ok := queued[localKey]; err != nil || !ok || len(queued) != 1 {
		t.Fatalf("expected one queued local version: %v err=%v", queued, err)
	}
	if remaining, err := database.SyncHistoryChanges(ctx, 10); err != nil || len(remaining) != 0 {
		t.Fatalf("expected both changes to be acknowledged: %+v err=%v", remaining, err)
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
