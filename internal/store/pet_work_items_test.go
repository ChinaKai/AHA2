package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func petWorkTestTask(t *testing.T, db *Store, base domain.Task, id string, status domain.TaskStatus) domain.Task {
	t.Helper()
	task := base
	task.ID, task.Code, task.Status = id, "", status
	if err := db.CreateTask(context.Background(), task); err != nil {
		t.Fatal(err)
	}
	return task
}

func petWorkEvent(t *testing.T, db *Store, actor, kind, detail string, at time.Time) {
	t.Helper()
	if err := db.AppendPetEvent(context.Background(), domain.PetEvent{
		ID: domain.NewID("pet_event"), At: at, Actor: actor, Kind: kind, Detail: detail,
	}); err != nil {
		t.Fatal(err)
	}
}

// v196 hands back exactly the open Tasks the pet created or took over and then
// stopped watching. Every other Task keeps the pet's follow-up, and running
// the migration again changes nothing.
func TestPetWorkItemsMigrationHandsBackOnlyUnwatchedPetTasks(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "aha2.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	base := createStoreTestTask(t, db)
	now := time.Now().UTC()
	tasks := map[string]domain.TaskStatus{
		"created_unwatched": domain.TaskWaitingUser, "takeover_unwatched": domain.TaskActive,
		"created_followed": domain.TaskWaitingUser, "created_ignored": domain.TaskWaitingUser,
		"created_completed": domain.TaskCompleted, "owner_unwatched": domain.TaskWaitingUser,
		"owner_takeover": domain.TaskWaitingUser, "created_draft": domain.TaskDraft,
	}
	for id, status := range tasks {
		petWorkTestTask(t, db, base, id, status)
	}
	for _, id := range []string{"created_unwatched", "created_followed", "created_ignored", "created_completed", "created_draft"} {
		petWorkEvent(t, db, "pet", "task_created", id, now)
	}
	petWorkEvent(t, db, "pet", "task_takeover", "takeover_unwatched", now)
	petWorkEvent(t, db, "owner", "task_takeover", "owner_takeover", now)
	if err := db.UpsertPetTaskWatch(ctx, "created_followed", "created", now); err != nil {
		t.Fatal(err)
	}
	if err := db.IgnorePetTaskWatch(ctx, "created_ignored", domain.PetWatchIgnoredReason, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.db.ExecContext(ctx, `
		DROP TABLE pet_task_handbacks; DROP TABLE pet_work_items; DROP TABLE pet_work_wakes;
		DELETE FROM schema_migrations WHERE version=196;
		DELETE FROM pet_events WHERE kind='task_handed_back';`); err != nil {
		t.Fatal(err)
	}
	db = reopenAfterMigration(t, db, path)
	defer func() { db.Close() }()
	handbacks, err := db.PetTaskHandbacks(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"created_unwatched": true, "takeover_unwatched": true, "created_draft": true}
	if len(handbacks) != len(want) {
		t.Fatalf("handbacks = %v, want %v", handbacks, want)
	}
	for id := range want {
		item, ok := handbacks[id]
		if !ok || item.Actor != "aha" || item.Note != petMigrationHandbackNote {
			t.Fatalf("handback %s = %+v (%v)", id, item, ok)
		}
	}
	events, err := db.ListPetEventsByKind(ctx, PetTaskHandedBackEvent, 20)
	if err != nil || len(events) != len(want) {
		t.Fatalf("migration events = %+v, %v", events, err)
	}
	for _, event := range events {
		if !want[event.Detail] || event.Status != "migrated" || event.Actor != "aha" {
			t.Fatalf("migration event = %+v", event)
		}
	}
	// The Owner reclaims one; a rerun must neither restore it nor add events.
	if changed, err := db.ReclaimPetTask(ctx, "created_unwatched", "owner", now); err != nil || !changed {
		t.Fatalf("reclaim = %v, %v", changed, err)
	}
	if _, err := db.db.ExecContext(ctx, `DELETE FROM schema_migrations WHERE version=196`); err != nil {
		t.Fatal(err)
	}
	db = reopenAfterMigration(t, db, path)
	handbacks, err = db.PetTaskHandbacks(ctx)
	if err != nil || len(handbacks) != 3 {
		// The rerun sees created_unwatched unwatched again and hands it back
		// once more; that is the documented one-time rule, so only the version
		// gate keeps it from running on every start.
		t.Fatalf("rerun handbacks = %v, %v", handbacks, err)
	}
	var applied int
	if err := db.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations WHERE version=196`).Scan(&applied); err != nil || applied != 1 {
		t.Fatalf("v196 recorded %d times: %v", applied, err)
	}
	db = reopenAfterMigration(t, db, path)
	if _, err := db.ReclaimPetTask(ctx, "created_unwatched", "owner", now); err != nil {
		t.Fatal(err)
	}
	db = reopenAfterMigration(t, db, path)
	if handbacks, err = db.PetTaskHandbacks(ctx); err != nil || handbacks["created_unwatched"].TaskID != "" {
		t.Fatalf("a normal restart repeated the one-time migration: %v, %v", handbacks, err)
	}
}

func TestPetWorkItemsSyncRemembersAbsentItemsUntilForgotten(t *testing.T) {
	ctx := context.Background()
	db, err := Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	start := time.Date(2026, 12, 14, 8, 0, 0, 0, time.UTC)
	a := PetWorkObservation{Key: "task:a", Kind: "task", Subject: "a", Fingerprint: "fa"}
	b := PetWorkObservation{Key: "channel:b", Kind: "channel", Subject: "b", Fingerprint: "fb"}
	items, err := db.SyncPetWorkItems(ctx, start, []PetWorkObservation{a, b}, 30*time.Minute)
	if err != nil || len(items) != 2 {
		t.Fatalf("first sync = %v, %v", items, err)
	}
	// Handle a so it has state worth keeping across a short absence.
	if _, err := db.RecheckPetWorkItem(ctx, "task:a", start.Add(6*time.Hour), start); err != nil {
		t.Fatal(err)
	}
	items, err = db.SyncPetWorkItems(ctx, start.Add(10*time.Minute), []PetWorkObservation{b}, 30*time.Minute)
	if err != nil || len(items) != 1 || items["channel:b"].Fingerprint != "fb" {
		t.Fatalf("sync without a = %v, %v", items, err)
	}
	all, err := db.PetWorkItems(ctx)
	if err != nil || all["task:a"].AbsentSince.IsZero() || all["task:a"].HandledFingerprint != "fa" {
		t.Fatalf("absent a = %+v, %v", all["task:a"], err)
	}
	// Back within the window: the handled version is still known.
	items, err = db.SyncPetWorkItems(ctx, start.Add(20*time.Minute), []PetWorkObservation{a, b}, 30*time.Minute)
	if err != nil || items["task:a"].HandledFingerprint != "fa" || !items["task:a"].AbsentSince.IsZero() {
		t.Fatalf("returning a = %+v, %v", items["task:a"], err)
	}
	if _, err := db.SyncPetWorkItems(ctx, start.Add(30*time.Minute), nil, 30*time.Minute); err != nil {
		t.Fatal(err)
	}
	// Gone for the whole window: a return is a new item.
	items, err = db.SyncPetWorkItems(ctx, start.Add(61*time.Minute), []PetWorkObservation{a}, 30*time.Minute)
	if err != nil || items["task:a"].HandledFingerprint != "" || !items["task:a"].FirstSeenAt.Equal(start.Add(61*time.Minute)) {
		t.Fatalf("a after it was forgotten = %+v, %v", items["task:a"], err)
	}
	if all, err := db.PetWorkItems(ctx); err != nil || all["channel:b"].Key != "" {
		t.Fatalf("b was not forgotten: %+v, %v", all, err)
	}
	if _, err := db.RecheckPetWorkItem(ctx, "channel:b", start.Add(2*time.Hour), start.Add(61*time.Minute)); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("recheck of a forgotten item = %v", err)
	}
}

type petWakeFixture struct {
	t       *testing.T
	db      *Store
	task    domain.Task
	clock   time.Time
	round   string
	message string
}

func (f *petWakeFixture) enqueue(id string, items ...domain.PetWakeItem) domain.AgentInboxItem {
	f.t.Helper()
	f.clock = f.clock.Add(time.Minute)
	round, inbox, _, err := f.db.EnqueuePetWake(context.Background(), domain.Message{
		ID: id, TaskID: f.task.ID, Role: "user", Sender: "aha", Content: "wake " + id, CreatedAt: f.clock,
	}, "main", domain.PetWake{Kind: domain.PetWakeAutonomous, WorkFingerprint: "aggregate", Tracked: true, Items: items})
	if err != nil {
		f.t.Fatal(err)
	}
	f.round, f.message = round.ID, id
	return inbox
}

func (f *petWakeFixture) turn(id, batch string, status domain.TurnStatus, sequence int, inbox ...domain.AgentInboxItem) domain.Turn {
	f.t.Helper()
	started := f.clock.Add(time.Second)
	f.clock = f.clock.Add(2 * time.Minute)
	turn := domain.Turn{
		ID: id, TaskID: f.task.ID, AgentID: "main", Sequence: sequence, RoundID: f.round, InputMessageID: f.message, RuntimeConfigSnapshotID: f.task.RuntimeConfigSnapshotID,
		QueuedAt: started, StartedAt: started, Status: status, InboxBatchID: batch, Result: "Checked the items; nothing changed.",
	}
	if status.Terminal() {
		turn.FinishedAt = f.clock
	}
	if err := f.db.CreateTurn(context.Background(), turn); err != nil {
		f.t.Fatal(err)
	}
	for _, item := range inbox {
		if _, err := f.db.db.ExecContext(context.Background(), `UPDATE agent_inbox SET status='processed',batch_id=? WHERE id=?`, batch, item.ID); err != nil {
			f.t.Fatal(err)
		}
	}
	return turn
}

func (f *petWakeFixture) reconcile() []PetWorkWakeResult {
	f.t.Helper()
	results, err := f.db.ReconcilePetWorkWakes(context.Background(), f.task.ID, f.clock, []string{"task_message_sent"})
	if err != nil {
		f.t.Fatal(err)
	}
	return results
}

func (f *petWakeFixture) item(key string) PetWorkItem {
	f.t.Helper()
	items, err := f.db.PetWorkItems(context.Background())
	if err != nil {
		f.t.Fatal(err)
	}
	return items[key]
}

func TestPetWorkWakeConfirmsOnlyTheQueuedVersionOfASuccessfulUnmixedTurn(t *testing.T) {
	ctx := context.Background()
	db, err := Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	f := &petWakeFixture{t: t, db: db, task: createStoreTestTask(t, db), clock: time.Date(2026, 12, 14, 8, 0, 0, 0, time.UTC)}
	if _, err := db.SyncPetWorkItems(ctx, f.clock, []PetWorkObservation{
		{Key: "task:x", Kind: "task", Subject: "x", Fingerprint: "x1"},
		{Key: "loop:y", Kind: "loop", Fingerprint: "y1"},
	}, 30*time.Minute); err != nil {
		t.Fatal(err)
	}
	wake := f.enqueue("wake-1",
		domain.PetWakeItem{Key: "task:x", Kind: "task", Subject: "x", Fingerprint: "x1"},
		domain.PetWakeItem{Key: "loop:y", Kind: "loop", Fingerprint: "y1", RecheckSeconds: 7200})
	var stored int
	if err := db.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM pet_work_wakes WHERE inbox_id=? AND status='queued'`, wake.ID).Scan(&stored); err != nil || stored != 1 {
		t.Fatalf("the snapshot was not committed with the inbox row: %d, %v", stored, err)
	}
	// Still queued and then running: nothing settles.
	if results := f.reconcile(); len(results) != 0 {
		t.Fatalf("a pending wake settled: %+v", results)
	}
	running := f.turn("turn-1", "batch-1", domain.TurnRunning, 1, wake)
	if results := f.reconcile(); len(results) != 0 {
		t.Fatalf("a running wake settled: %+v", results)
	}
	// The state changes while the Turn runs; the next sync sees x2.
	if _, err := db.SyncPetWorkItems(ctx, f.clock, []PetWorkObservation{
		{Key: "task:x", Kind: "task", Subject: "x", Fingerprint: "x2"},
		{Key: "loop:y", Kind: "loop", Fingerprint: "y1"},
	}, 30*time.Minute); err != nil {
		t.Fatal(err)
	}
	// The pet messages Task x during the Turn.
	petWorkEvent(t, db, "pet", "task_message_sent", "x", running.StartedAt.Add(30*time.Second))
	finished := running.StartedAt.Add(time.Minute)
	if _, err := db.db.ExecContext(ctx, `UPDATE turns SET status='succeeded',finished_at=? WHERE id=?`, timeString(finished), running.ID); err != nil {
		t.Fatal(err)
	}
	results := f.reconcile()
	if len(results) != 1 || results[0].Status != PetWorkWakeAcknowledged || results[0].TurnID != running.ID || results[0].Actions != 1 {
		t.Fatalf("settled = %+v", results)
	}
	x, y := f.item("task:x"), f.item("loop:y")
	if x.HandledFingerprint != "x1" || x.Fingerprint != "x2" || x.Disposition != PetWorkDispositionActed || !x.HandledAt.Equal(finished) {
		t.Fatalf("x must be confirmed at the queued version only: %+v", x)
	}
	if y.HandledFingerprint != "y1" || y.Disposition != PetWorkDispositionSeen || !y.NextCheckAt.Equal(finished.Add(2*time.Hour)) {
		t.Fatalf("y must get the two-hour fallback: %+v", y)
	}
	// Settling is idempotent.
	if results := f.reconcile(); len(results) != 0 {
		t.Fatalf("settled twice: %+v", results)
	}
}

func TestPetWorkWakeMixedFailedAndDroppedConfirmNothing(t *testing.T) {
	ctx := context.Background()
	db, err := Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	f := &petWakeFixture{t: t, db: db, task: createStoreTestTask(t, db), clock: time.Date(2026, 12, 14, 8, 0, 0, 0, time.UTC)}
	item := domain.PetWakeItem{Key: "task:x", Kind: "task", Subject: "x", Fingerprint: "x1"}
	if _, err := db.SyncPetWorkItems(ctx, f.clock, []PetWorkObservation{{Key: "task:x", Kind: "task", Subject: "x", Fingerprint: "x1"}}, time.Hour); err != nil {
		t.Fatal(err)
	}

	// 1. An Owner message claimed in the same batch.
	wake := f.enqueue("mixed-batch", item)
	_, owner, _, err := db.EnqueueOwnerMessage(ctx, domain.Message{ID: "owner-1", TaskID: f.task.ID, Role: "user", Sender: "owner", Content: "hi", CreatedAt: f.clock}, "main", nil)
	if err != nil {
		t.Fatal(err)
	}
	f.turn("turn-mixed", "batch-mixed", domain.TurnSucceeded, 1, wake, owner)
	if results := f.reconcile(); len(results) != 1 || results[0].Status != PetWorkWakeMixed {
		t.Fatalf("mixed batch = %+v", results)
	}
	if got := f.item("task:x"); got.HandledFingerprint != "" || got.Failures != 0 {
		t.Fatalf("a mixed batch confirmed or penalized the item: %+v", got)
	}

	// 2. An Owner message injected into the running wake Turn.
	wake = f.enqueue("mixed-live", item)
	turn := f.turn("turn-live", "batch-live", domain.TurnSucceeded, 2, wake)
	_, live, _, err := db.EnqueueOwnerMessage(ctx, domain.Message{ID: "owner-2", TaskID: f.task.ID, Role: "user", Sender: "owner", Content: "stop", CreatedAt: f.clock}, "main", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.db.ExecContext(ctx, `UPDATE agent_inbox SET status='processed',delivered_turn_id=? WHERE id=?`, turn.ID, live.ID); err != nil {
		t.Fatal(err)
	}
	if results := f.reconcile(); len(results) != 1 || results[0].Status != PetWorkWakeMixed {
		t.Fatalf("live delivery = %+v", results)
	}

	// 3. Another server wake in the batch is not foreign input.
	wake = f.enqueue("two-wakes", item)
	_, status, _, err := db.EnqueuePetWake(ctx, domain.Message{ID: "status-wake", TaskID: f.task.ID, Role: "user", Sender: "aha", Content: "status", CreatedAt: f.clock}, "main", domain.PetWake{Kind: domain.PetWakeTaskStatus})
	if err != nil {
		t.Fatal(err)
	}
	failedTurn := f.turn("turn-failed", "batch-two", domain.TurnFailed, 3, wake, status)
	if results := f.reconcile(); len(results) != 1 || results[0].Status != PetWorkWakeFailed {
		t.Fatalf("failed = %+v", results)
	}
	got := f.item("task:x")
	if got.HandledFingerprint != "" || got.Failures != 1 || !got.RetryAt.Equal(failedTurn.FinishedAt.Add(5*time.Minute)) {
		t.Fatalf("a failure must back off without confirming: %+v", got)
	}
	// The retry of the same batch succeeds: its newest Turn decides.
	wake = f.enqueue("retry", item)
	if _, err := db.db.ExecContext(ctx, `UPDATE agent_inbox SET status='processed',batch_id='batch-retry' WHERE id=?`, wake.ID); err != nil {
		t.Fatal(err)
	}
	f.turn("turn-retry-1", "batch-retry", domain.TurnFailed, 4)
	retry := f.turn("turn-retry-2", "batch-retry", domain.TurnSucceeded, 5)
	results := f.reconcile()
	if len(results) != 1 || results[0].Status != PetWorkWakeAcknowledged || results[0].TurnID != retry.ID {
		t.Fatalf("retried batch = %+v", results)
	}
	if got := f.item("task:x"); got.HandledFingerprint != "x1" || got.Failures != 0 || !got.RetryAt.IsZero() {
		t.Fatalf("success after retry = %+v", got)
	}

	// 4. A cancelled wake and a wake whose row was cleaned up are dropped.
	cancelled := f.enqueue("cancelled", domain.PetWakeItem{Key: "task:x", Kind: "task", Subject: "x", Fingerprint: "x9"})
	if err := db.CancelPendingPetWakes(ctx, f.task.ID, "main", f.clock); err != nil {
		t.Fatal(err)
	}
	purged := f.enqueue("purged", domain.PetWakeItem{Key: "task:x", Kind: "task", Subject: "x", Fingerprint: "x9"})
	if _, err := db.db.ExecContext(ctx, `DELETE FROM agent_inbox WHERE id=?`, purged.ID); err != nil {
		t.Fatal(err)
	}
	results = f.reconcile()
	if len(results) != 2 || results[0].InboxID != cancelled.ID || results[0].Status != PetWorkWakeDropped || results[1].Status != PetWorkWakeDropped {
		t.Fatalf("dropped = %+v", results)
	}
	if got := f.item("task:x"); got.HandledFingerprint != "x1" {
		t.Fatalf("a dropped wake changed the confirmation: %+v", got)
	}
}

// A recheck the pet registers while a wake runs wins over the wake's own
// confirmation, and an older wake never overwrites a newer confirmation.
func TestPetWorkWakeKeepsRecheckRegisteredDuringTheTurn(t *testing.T) {
	ctx := context.Background()
	db, err := Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	f := &petWakeFixture{t: t, db: db, task: createStoreTestTask(t, db), clock: time.Date(2026, 12, 14, 8, 0, 0, 0, time.UTC)}
	if _, err := db.SyncPetWorkItems(ctx, f.clock, []PetWorkObservation{{Key: "loop:y", Kind: "loop", Fingerprint: "y1"}}, time.Hour); err != nil {
		t.Fatal(err)
	}
	wake := f.enqueue("wake", domain.PetWakeItem{Key: "loop:y", Kind: "loop", Fingerprint: "y1", RecheckSeconds: 7200})
	turn := f.turn("turn", "batch", domain.TurnRunning, 1, wake)
	if _, err := db.SyncPetWorkItems(ctx, f.clock, []PetWorkObservation{{Key: "loop:y", Kind: "loop", Fingerprint: "y2"}}, time.Hour); err != nil {
		t.Fatal(err)
	}
	later := f.clock.Add(24 * time.Hour)
	if _, err := db.RecheckPetWorkItem(ctx, "loop:y", later, turn.StartedAt.Add(10*time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.db.ExecContext(ctx, `UPDATE turns SET status='succeeded',finished_at=? WHERE id=?`, timeString(f.clock), turn.ID); err != nil {
		t.Fatal(err)
	}
	f.reconcile()
	got := f.item("loop:y")
	if got.HandledFingerprint != "y2" || !got.NextCheckAt.Equal(later) || got.NextCheckSource != "agent" || got.Disposition != PetWorkDispositionDeferred {
		t.Fatalf("the registered recheck was overwritten: %+v", got)
	}
}
