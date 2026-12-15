package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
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

// v196 hands back no Task. A missing watch row is no evidence that the pet
// let go: each of these lost or never had one and keeps the pet's follow-up.
// A hand-back made before a rerun of the migration stays as it is.
func TestPetWorkItemsMigrationKeepsFollowUpWithoutAWatch(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "aha2.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	base := createStoreTestTask(t, db)
	now := time.Now().UTC()
	cases := map[string]domain.TaskStatus{
		"completed_reopened": domain.TaskWaitingUser, // the final status wake dropped its watch
		"created_unignored":  domain.TaskWaitingUser, // the Owner ignored it, then lifted the ignore
		"takeover_unignored": domain.TaskFailed,      // the same for a takeover
		"created_unwatched":  domain.TaskWaitingUser, // the pet or the Owner removed the follow
		"watch_write_failed": domain.TaskBlocked,     // auto-watch never got written
		"historical":         domain.TaskWaitingUser, // from before watches existed
		"manual_handback":    domain.TaskWaitingUser, // handed back explicitly
	}
	for id, status := range cases {
		petWorkTestTask(t, db, base, id, status)
		kind := "task_created"
		if id == "takeover_unignored" {
			kind = "task_takeover"
		}
		petWorkEvent(t, db, "pet", kind, id, now.Add(-30*24*time.Hour))
	}
	for _, id := range []string{"completed_reopened", "created_unignored", "takeover_unignored", "created_unwatched", "manual_handback"} {
		if err := db.UpsertPetTaskWatch(ctx, id, "created", now); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.RemovePetTaskFollow(ctx, "completed_reopened"); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"created_unignored", "takeover_unignored"} {
		if err := db.IgnorePetTaskWatch(ctx, id, domain.PetWatchIgnoredReason, now); err != nil {
			t.Fatal(err)
		}
		if _, err := db.CancelPetTaskWatchIgnore(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.RemovePetTaskFollow(ctx, "created_unwatched"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.HandBackPetTask(ctx, "manual_handback", "owner", "", now); err != nil {
		t.Fatal(err)
	}
	for id := range cases {
		if _, err := db.PetTaskWatch(ctx, id); id != "manual_handback" && !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("%s should have no watch row before the upgrade: %v", id, err)
		}
	}
	// Run v196 again on this database, as an upgrade would. One statement
	// per call: the driver may stop after the first.
	for _, statement := range []string{
		`DROP TABLE pet_work_items`, `DROP TABLE pet_work_wakes`, `DROP TABLE pet_work_rechecks`,
		`DELETE FROM schema_migrations WHERE version=196`,
	} {
		if _, err := db.db.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		db = reopenAfterMigration(t, db, path)
	}
	defer func() { db.Close() }()
	handbacks, err := db.PetTaskHandbacks(ctx)
	if err != nil || len(handbacks) != 1 || handbacks["manual_handback"].Actor != "owner" {
		t.Fatalf("the upgrade must only keep the explicit hand-back: %+v, %v", handbacks, err)
	}
	events, err := db.ListPetEventsByKind(ctx, PetTaskHandedBackEvent, 20)
	if err != nil || len(events) != 1 || events[0].Detail != "manual_handback" || events[0].Status != "owner" {
		t.Fatalf("hand-back events = %+v, %v", events, err)
	}
	var applied int
	if err := db.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations WHERE version=196`).Scan(&applied); err != nil || applied != 1 {
		t.Fatalf("v196 recorded %d times: %v", applied, err)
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
	items, err := db.SyncPetWorkItems(ctx, start, 0, []PetWorkObservation{a, b}, 30*time.Minute)
	if err != nil || len(items) != 2 {
		t.Fatalf("first sync = %v, %v", items, err)
	}
	// Handle a so it has state worth keeping across a short absence.
	if _, err := db.db.ExecContext(ctx, `UPDATE pet_work_items SET handled_fingerprint='fa',handled_at=? WHERE item_key='task:a'`, timeString(start)); err != nil {
		t.Fatal(err)
	}
	items, err = db.SyncPetWorkItems(ctx, start.Add(10*time.Minute), 0, []PetWorkObservation{b}, 30*time.Minute)
	if err != nil || len(items) != 1 || items["channel:b"].Fingerprint != "fb" {
		t.Fatalf("sync without a = %v, %v", items, err)
	}
	all, err := db.PetWorkItems(ctx)
	if err != nil || all["task:a"].AbsentSince.IsZero() || all["task:a"].HandledFingerprint != "fa" {
		t.Fatalf("absent a = %+v, %v", all["task:a"], err)
	}
	// Back within the window: the handled version is still known.
	items, err = db.SyncPetWorkItems(ctx, start.Add(20*time.Minute), 0, []PetWorkObservation{a, b}, 30*time.Minute)
	if err != nil || items["task:a"].HandledFingerprint != "fa" || !items["task:a"].AbsentSince.IsZero() {
		t.Fatalf("returning a = %+v, %v", items["task:a"], err)
	}
	if _, err := db.SyncPetWorkItems(ctx, start.Add(30*time.Minute), 0, nil, 30*time.Minute); err != nil {
		t.Fatal(err)
	}
	// Gone for the whole window: a return is a new item.
	items, err = db.SyncPetWorkItems(ctx, start.Add(61*time.Minute), 0, []PetWorkObservation{a}, 30*time.Minute)
	if err != nil || items["task:a"].HandledFingerprint != "" || !items["task:a"].FirstSeenAt.Equal(start.Add(61*time.Minute)) {
		t.Fatalf("a after it was forgotten = %+v, %v", items["task:a"], err)
	}
	if all, err := db.PetWorkItems(ctx); err != nil || all["channel:b"].Key != "" {
		t.Fatalf("b was not forgotten: %+v, %v", all, err)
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
	if _, err := db.SyncPetWorkItems(ctx, f.clock, 0, []PetWorkObservation{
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
	if _, err := db.SyncPetWorkItems(ctx, f.clock, 0, []PetWorkObservation{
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
	if _, err := db.SyncPetWorkItems(ctx, f.clock, 0, []PetWorkObservation{{Key: "task:x", Kind: "task", Subject: "x", Fingerprint: "x1"}}, time.Hour); err != nil {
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
	// Once the backoff has passed, the retry of the same batch succeeds:
	// its newest Turn decides. (During the backoff the enqueue drops the
	// item as settled.)
	f.clock = got.RetryAt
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

func newPetWakeFixture(t *testing.T) *petWakeFixture {
	t.Helper()
	ctx := context.Background()
	db, err := Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return &petWakeFixture{t: t, db: db, task: createStoreTestTask(t, db), clock: time.Date(2026, 12, 14, 8, 0, 0, 0, time.UTC)}
}

func (f *petWakeFixture) sync(observed ...PetWorkObservation) {
	f.t.Helper()
	if _, err := f.db.SyncPetWorkItems(context.Background(), f.clock, 0, observed, time.Hour); err != nil {
		f.t.Fatal(err)
	}
}

func (f *petWakeFixture) finish(turn domain.Turn, status domain.TurnStatus) time.Time {
	f.t.Helper()
	f.clock = f.clock.Add(time.Minute)
	if _, err := f.db.db.ExecContext(context.Background(), `UPDATE turns SET status=?,finished_at=? WHERE id=?`, string(status), timeString(f.clock), turn.ID); err != nil {
		f.t.Fatal(err)
	}
	return f.clock
}

func (f *petWakeFixture) pendingRechecks() int {
	f.t.Helper()
	var count int
	if err := f.db.db.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM pet_work_rechecks`).Scan(&count); err != nil {
		f.t.Fatal(err)
	}
	return count
}

// A recheck asked for during a wake is bound to that Turn and to the version
// the pet saw. Only a clean success applies it; any other end drops it and
// leaves the earlier confirmation as it was.
func TestPetWorkRecheckTakesEffectOnlyAfterACleanTurn(t *testing.T) {
	v1 := domain.PetWakeItem{Key: "task:x", Kind: "task", Subject: "x", Fingerprint: "x1"}
	v2 := domain.PetWakeItem{Key: "task:x", Kind: "task", Subject: "x", Fingerprint: "x2"}
	for _, tc := range []struct {
		name   string
		end    func(f *petWakeFixture, turn domain.Turn)
		status domain.TurnStatus
		clean  bool
	}{
		{name: "clean", status: domain.TurnSucceeded, clean: true},
		{name: "owner-in-batch", status: domain.TurnSucceeded, end: func(f *petWakeFixture, turn domain.Turn) {
			_, owner, _, err := f.db.EnqueueOwnerMessage(context.Background(), domain.Message{ID: "owner", TaskID: f.task.ID, Role: "user", Sender: "owner", Content: "hi", CreatedAt: f.clock}, "main", nil)
			if err != nil {
				f.t.Fatal(err)
			}
			if _, err := f.db.db.ExecContext(context.Background(), `UPDATE agent_inbox SET status='processed',batch_id=? WHERE id=?`, turn.InboxBatchID, owner.ID); err != nil {
				f.t.Fatal(err)
			}
		}},
		{name: "owner-claimed-live", status: domain.TurnSucceeded, end: func(f *petWakeFixture, turn domain.Turn) {
			if _, _, _, err := f.db.EnqueueOwnerMessage(context.Background(), domain.Message{ID: "owner", TaskID: f.task.ID, Role: "user", Sender: "owner", Content: "stop", CreatedAt: f.clock}, "main", nil); err != nil {
				f.t.Fatal(err)
			}
			claimed, err := f.db.ClaimOwnerInboxForLiveInjection(context.Background(), f.task.ID, "main", turn.RoundID, turn.ID, 20)
			if err != nil || len(claimed) != 1 {
				f.t.Fatalf("live claim = %+v, %v", claimed, err)
			}
			if _, err := f.db.AckLiveInboxForTurn(context.Background(), f.task.ID, "main", turn.ID, []string{claimed[0].ID}, true, f.clock); err != nil {
				f.t.Fatal(err)
			}
		}},
		{name: "channel-in-batch", status: domain.TurnSucceeded, end: func(f *petWakeFixture, turn domain.Turn) {
			_, owner, _, err := f.db.EnqueueOwnerMessage(context.Background(), domain.Message{ID: "channel", TaskID: f.task.ID, Role: "user", Sender: "group", Content: "hello", CreatedAt: f.clock}, "main", nil)
			if err != nil {
				f.t.Fatal(err)
			}
			if _, err := f.db.db.ExecContext(context.Background(), `UPDATE agent_inbox SET status='processed',batch_id=?,source_kind='channel_message' WHERE id=?`, turn.InboxBatchID, owner.ID); err != nil {
				f.t.Fatal(err)
			}
		}},
		{name: "failed", status: domain.TurnFailed},
		{name: "interrupted", status: domain.TurnInterrupted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			f := newPetWakeFixture(t)
			f.sync(PetWorkObservation{Key: v1.Key, Kind: v1.Kind, Subject: "x", Fingerprint: "x1"})
			first := f.turn("turn-v1", "batch-v1", domain.TurnSucceeded, 1, f.enqueue("wake-v1", v1))
			f.reconcile()
			if got := f.item("task:x"); got.HandledFingerprint != "x1" || !got.HandledAt.Equal(first.FinishedAt) {
				t.Fatalf("V1 was not confirmed: %+v", got)
			}
			// V2 shows up and its wake runs.
			f.sync(PetWorkObservation{Key: v2.Key, Kind: v2.Kind, Subject: "x", Fingerprint: "x2"})
			if _, err := f.db.RegisterPetWorkRecheck(ctx, first.ID, "task:x", f.clock.Add(7*24*time.Hour), f.clock); !errors.Is(err, ErrPetRecheckOutsideWake) {
				t.Fatalf("a finished Turn accepted a recheck: %v", err)
			}
			turn := f.turn("turn-v2", "batch-v2", domain.TurnRunning, 2, f.enqueue("wake-v2", v2))
			if _, err := f.db.RegisterPetWorkRecheck(ctx, turn.ID, "task:missing", f.clock, f.clock); !errors.Is(err, ErrPetRecheckNotShown) {
				t.Fatalf("recheck of an unknown item = %v", err)
			}
			week := f.clock.Add(7 * 24 * time.Hour)
			if _, err := f.db.RegisterPetWorkRecheck(ctx, turn.ID, "task:x", week, f.clock); err != nil {
				t.Fatal(err)
			}
			if got := f.item("task:x"); got.HandledFingerprint != "x1" || !got.NextCheckAt.IsZero() {
				t.Fatalf("the recheck took effect before its Turn ended: %+v", got)
			}
			if tc.end != nil {
				tc.end(f, turn)
			}
			finished := f.finish(turn, tc.status)
			f.reconcile()
			got := f.item("task:x")
			switch {
			case tc.clean:
				if got.HandledFingerprint != "x2" || !got.NextCheckAt.Equal(week) || got.NextCheckSource != PetWorkNextCheckAgent ||
					got.Disposition != PetWorkDispositionDeferred || got.HandledTurnID != turn.ID {
					t.Fatalf("a clean Turn did not apply the recheck: %+v", got)
				}
			case tc.status == domain.TurnSucceeded:
				if got.HandledFingerprint != "x1" || !got.HandledAt.Equal(first.FinishedAt) || got.NextCheckSource == PetWorkNextCheckAgent || got.Failures != 0 {
					t.Fatalf("a mixed Turn changed the confirmation: %+v", got)
				}
			default:
				if got.HandledFingerprint != "x1" || got.NextCheckSource == PetWorkNextCheckAgent ||
					got.Failures != 1 || !got.RetryAt.Equal(finished.Add(5*time.Minute)) {
					t.Fatalf("a failed Turn must back V2 off and keep V1: %+v", got)
				}
			}
			if f.pendingRechecks() != 0 {
				t.Fatal("the recheck request outlived its Turn")
			}
		})
	}
}

// A recheck in a Turn that answers no tracked wake, such as Owner chat, is
// refused outright rather than silently kept.
func TestPetWorkRecheckOutsideAWakeIsRefused(t *testing.T) {
	ctx := context.Background()
	f := newPetWakeFixture(t)
	f.sync(PetWorkObservation{Key: "loop:y", Kind: "loop", Fingerprint: "y1"})
	_, owner, _, err := f.db.EnqueueOwnerMessage(ctx, domain.Message{ID: "chat", TaskID: f.task.ID, Role: "user", Sender: "owner", Content: "check later", CreatedAt: f.clock}, "main", nil)
	if err != nil {
		t.Fatal(err)
	}
	round, err := f.db.LatestRound(ctx, f.task.ID)
	if err != nil {
		t.Fatal(err)
	}
	f.round, f.message = round.ID, "chat"
	chat := f.turn("turn-chat", "batch-chat", domain.TurnRunning, 1, owner)
	if _, err := f.db.RegisterPetWorkRecheck(ctx, chat.ID, "loop:y", f.clock.Add(time.Hour), f.clock); !errors.Is(err, ErrPetRecheckOutsideWake) {
		t.Fatalf("an Owner chat Turn accepted a recheck: %v", err)
	}
	if _, err := f.db.RegisterPetWorkRecheck(ctx, "turn-missing", "loop:y", f.clock.Add(time.Hour), f.clock); !errors.Is(err, ErrPetRecheckOutsideWake) {
		t.Fatalf("an unknown Turn accepted a recheck: %v", err)
	}
}

// The first status wake about a Task creates its item in the same
// transaction, so a failure backs it off and a recheck finds it.
func TestPetWorkFirstStatusWakeRegistersItsItem(t *testing.T) {
	ctx := context.Background()
	f := newPetWakeFixture(t)
	item := domain.PetWakeItem{Key: "task:new", Kind: "task", Subject: "new", Label: "T-9", Detail: "waiting open", Fingerprint: "n1"}
	f.clock = f.clock.Add(time.Minute)
	round, wake, _, err := f.db.EnqueuePetWake(ctx, domain.Message{ID: "status", TaskID: f.task.ID, Role: "user", Sender: "aha", Content: "status", CreatedAt: f.clock},
		"main", domain.PetWake{Kind: domain.PetWakeTaskStatus, Tracked: true, Items: []domain.PetWakeItem{item}})
	if err != nil {
		t.Fatal(err)
	}
	f.round, f.message = round.ID, "status"
	got := f.item("task:new")
	if got.Fingerprint != "n1" || got.Label != "T-9" || !got.FirstSeenAt.Equal(f.clock) || got.HandledFingerprint != "" {
		t.Fatalf("the status wake did not register its item: %+v", got)
	}
	turn := f.turn("turn-status", "batch-status", domain.TurnRunning, 1, wake)
	if _, err := f.db.RegisterPetWorkRecheck(ctx, turn.ID, "task:new", f.clock.Add(time.Hour), f.clock); err != nil {
		t.Fatalf("recheck during the first status wake: %v", err)
	}
	finished := f.finish(turn, domain.TurnFailed)
	f.reconcile()
	if got := f.item("task:new"); got.Failures != 1 || !got.RetryAt.Equal(finished.Add(5*time.Minute)) || got.HandledFingerprint != "" {
		t.Fatalf("the first status wake's failure did not back off: %+v", got)
	}
}

// A backoff belongs to the version that failed. The same version backs off
// exponentially; a new version is judged at once; a failure that settles
// after the item changed is not counted; other items are not touched.
func TestPetWorkBackoffBelongsToTheFailedVersion(t *testing.T) {
	ctx := context.Background()
	f := newPetWakeFixture(t)
	a1 := PetWorkObservation{Key: "channel:a", Kind: "channel", Subject: "a", Fingerprint: "a1"}
	b1 := PetWorkObservation{Key: "channel:b", Kind: "channel", Subject: "b", Fingerprint: "b1"}
	f.sync(a1, b1)
	wakeItem := func(o PetWorkObservation) domain.PetWakeItem {
		return domain.PetWakeItem{Key: o.Key, Kind: o.Kind, Subject: o.Subject, Fingerprint: o.Fingerprint}
	}
	for i, want := range []time.Duration{5, 10, 20, 40, 60} {
		turn := f.turn(fmt.Sprintf("turn-a-%d", i), fmt.Sprintf("batch-a-%d", i), domain.TurnRunning, i+1, f.enqueue(fmt.Sprintf("wake-a-%d", i), wakeItem(a1)))
		finished := f.finish(turn, domain.TurnFailed)
		f.reconcile()
		got := f.item("channel:a")
		if got.Failures != i+1 || !got.RetryAt.Equal(finished.Add(want*time.Minute)) {
			t.Fatalf("failure %d: %+v, want retry after %v", i+1, got, want*time.Minute)
		}
		// The next wake for a1 is the retry once the backoff has passed.
		f.clock = got.RetryAt
		f.sync(a1, b1)
	}
	if got := f.item("channel:b"); got.Failures != 0 || !got.RetryAt.IsZero() {
		t.Fatalf("another item was backed off: %+v", got)
	}
	// One minute later the channel escalates: the old backoff is gone.
	f.clock = f.clock.Add(time.Minute)
	a2 := PetWorkObservation{Key: "channel:a", Kind: "channel", Subject: "a", Fingerprint: "a2"}
	f.sync(a2, b1)
	if got := f.item("channel:a"); got.Failures != 0 || !got.RetryAt.IsZero() || !got.ChangedAt.Equal(f.clock) {
		t.Fatalf("a new version kept the old backoff: %+v", got)
	}
	// A wake for a2 fails, but a3 is already current when it settles.
	turn := f.turn("turn-late", "batch-late", domain.TurnRunning, 10, f.enqueue("wake-late", wakeItem(a2)))
	a3 := PetWorkObservation{Key: "channel:a", Kind: "channel", Subject: "a", Fingerprint: "a3"}
	f.sync(a3, b1)
	f.finish(turn, domain.TurnFailed)
	f.reconcile()
	if got := f.item("channel:a"); got.Fingerprint != "a3" || got.Failures != 0 || !got.RetryAt.IsZero() {
		t.Fatalf("a late failure was counted against the new version: %+v", got)
	}
	var stored int
	if err := f.db.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM pet_work_wakes WHERE inbox_id LIKE '%' AND status='failed'`).Scan(&stored); err != nil || stored != 6 {
		t.Fatalf("failed wakes = %d, %v", stored, err)
	}
	// A wake for a3 waits while a4 appears and its own wake fails. When the
	// a3 wake succeeds late, it confirms a3 only: a4 keeps its backoff.
	lateWake := f.enqueue("wake-a3", wakeItem(a3))
	a4 := PetWorkObservation{Key: "channel:a", Kind: "channel", Subject: "a", Fingerprint: "a4"}
	f.sync(a4, b1)
	failed := f.turn("turn-a4", "batch-a4", domain.TurnFailed, 11, f.enqueue("wake-a4", wakeItem(a4)))
	f.reconcile()
	f.turn("turn-a3", "batch-a3", domain.TurnSucceeded, 12, lateWake)
	f.reconcile()
	if got := f.item("channel:a"); got.HandledFingerprint != "a3" || got.Failures != 1 || !got.RetryAt.Equal(failed.FinishedAt.Add(5*time.Minute)) {
		t.Fatalf("a late confirmation of a3 touched a4's backoff: %+v", got)
	}
}

// Reclaiming a Task makes its remembered item due once more.
func TestPetWorkReclaimSchedulesOneLook(t *testing.T) {
	ctx := context.Background()
	f := newPetWakeFixture(t)
	f.sync(PetWorkObservation{Key: "task:r", Kind: "task", Subject: "r", Fingerprint: "r1"})
	f.reconcile()
	if _, err := f.db.HandBackPetTask(ctx, f.task.ID, "pet", "", f.clock); err != nil {
		t.Fatal(err)
	}
	reclaimed := f.clock.Add(10 * time.Minute)
	if changed, err := f.db.ReclaimPetTask(ctx, f.task.ID, "task:r", "owner", reclaimed, 0); err != nil || !changed {
		t.Fatalf("reclaim = %t, %v", changed, err)
	}
	if got := f.item("task:r"); got.NextCheckSource != PetWorkNextCheckReclaim || !got.NextCheckAt.Equal(reclaimed) {
		t.Fatalf("reclaim did not schedule a look: %+v", got)
	}
}
