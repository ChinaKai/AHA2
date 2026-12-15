package store

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func TestPetWorkOccurrenceSurvivesLateFirstRead(t *testing.T) {
	for _, existing := range []bool{true, false} {
		for _, queued := range []bool{true, false} {
			t.Run(fmt.Sprintf("existing=%t/queued=%t", existing, queued), func(t *testing.T) {
				f, path := newPetWakeFixtureAt(t)
				a := petOrderItem("task:a", "v2")
				if existing {
					f.confirmV1(petOrderItem(a.Key, "v1"))
				}
				old, event := f.read(), f.read()
				var wake domain.AgentInboxItem
				var err error
				enqueue := func() {
					f.syncSeq(old, petOrderObservation(a.Key, a.Fingerprint))
					wake, err = f.tryEnqueue("old", domain.PetWakeAutonomous, old, a)
					if err != nil && !errors.Is(err, ErrPetWakeCovered) {
						t.Fatal(err)
					}
				}
				if queued {
					enqueue()
				}
				if err := f.db.StartPetWorkOccurrence(t.Context(), a.Key, event, f.clock); err != nil {
					t.Fatal(err)
				}
				if !queued {
					enqueue()
				}
				if err == nil {
					f.settle("old", 2, domain.TurnSucceeded, wake)
				}
				f.restart(path)
				fresh := f.read()
				if fresh <= event {
					t.Errorf("sequence restarted at %d after %d", fresh, event)
				}
				f.syncSeq(fresh, petOrderObservation(a.Key, a.Fingerprint))
				if got := f.item(a.Key); got.ChangedSeq <= event || got.Confirmed() {
					t.Fatalf("old read covered later change %d: %+v", event, got)
				}
				f.clock = f.clock.Add(12 * time.Hour)
				reason, review := f.inspect("review", a)
				if reason == "" {
					t.Fatal("new occurrence lost")
				}
				f.settle("review", 3, domain.TurnSucceeded, review)
				if reason, _ := f.inspect("once", a); reason != "" {
					t.Fatal(reason)
				}
			})
		}
	}
}

// Both statements are inside the status transaction. Neither a failed
// watch write nor a failed event write can consume a retry of the change.
func TestPetWorkWatchAndEventCommitTogether(t *testing.T) {
	for _, op := range []string{"UPDATE OF last_notified_status ON pet_task_watches", "INSERT ON pet_work_events"} {
		t.Run(op, func(t *testing.T) {
			f, path := newPetWakeFixtureAt(t)
			ctx := t.Context()
			if err := f.db.UpsertPetTaskWatch(ctx, f.task.ID, "manual", f.clock); err != nil {
				t.Fatal(err)
			}
			var events []TaskStatusChange
			f.db.SetTaskStatusListener(func(_ context.Context, c TaskStatusChange) { events = append(events, c) })
			if _, err := f.db.db.ExecContext(ctx, "CREATE TRIGGER block_event BEFORE "+op+" BEGIN SELECT RAISE(ABORT,'injected'); END"); err != nil {
				t.Fatal(err)
			}
			change := func() error {
				return f.db.UpdateTaskStatus(ctx, f.task.ID, domain.TaskActive, domain.TaskFailed, timeString(f.clock), "")
			}
			if err := change(); err == nil {
				t.Fatal("write fault did not fire")
			}
			watch, err := f.db.PetTaskWatch(ctx, f.task.ID)
			if err != nil || watch.LastNotifiedStatus != "" || f.taskStatus() != domain.TaskActive || len(events) != 0 || f.count("SELECT COUNT(*) FROM pet_work_events") != 0 {
				t.Fatalf("partial commit: %+v, %v", watch, err)
			}
			if _, err := f.db.db.ExecContext(ctx, "DROP TRIGGER block_event"); err != nil {
				t.Fatal(err)
			}
			if err := change(); err != nil {
				t.Fatal(err)
			}
			if len(events) != 1 || events[0].PetEvent == nil {
				t.Fatal("missing event after retry")
			}
			seq := events[0].PetEvent.Seq
			f.restart(path)
			watch, err = f.db.PetTaskWatch(ctx, f.task.ID)
			if err != nil || watch.LastNotifiedStatus != "failed" || f.read() <= seq {
				t.Fatalf("marker or sequence lost: %+v, %v", watch, err)
			}
			key := "task:" + f.task.ID
			f.syncSeq(f.read(), petOrderObservation(key, "failed"))
			if got := f.item(key); got.ChangedSeq != seq+1 || got.Confirmed() {
				t.Fatalf("missing first-read boundary: %+v", got)
			}
		})
	}
}

// A wake already in flight was read before an unlisted event. Neither the
// queue deduplication nor the old Turn's recheck may settle that event.
func TestPetWorkQueuedBeforeUnlistedEvent(t *testing.T) {
	f, path := newPetWakeFixtureAt(t)
	a := petOrderItem("task:a", "same")
	_, old := f.inspect("old", a)
	turn := f.turn("old-turn", "old-batch", domain.TurnRunning, 1, old)
	event := f.read()
	if err := f.db.StartPetWorkOccurrence(t.Context(), a.Key, event, f.clock); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.RegisterPetWorkRecheck(t.Context(), turn.ID, a.Key, f.clock.Add(7*24*time.Hour), f.clock); !errors.Is(err, ErrPetRecheckStale) {
		t.Fatalf("old recheck: %v", err)
	}
	_, fresh := f.inspect("fresh", a)
	if fresh.ID == "" {
		t.Fatal("prior Turn hid the new occurrence")
	}
	if _, err := f.tryEnqueue("again", domain.PetWakeAutonomous, f.read(), a); !errors.Is(err, ErrPetWakeCovered) {
		t.Fatalf("duplicate: %v", err)
	}
	f.finish(turn, domain.TurnSucceeded)
	f.restart(path)
	f.reconcile()
	if got := f.item(a.Key); got.Confirmed() || got.NextCheckSource == PetWorkNextCheckAgent {
		t.Fatalf("old Turn covered event: %+v", got)
	}
	f.settle("fresh", 2, domain.TurnSucceeded, fresh)
	if !f.item(a.Key).Confirmed() {
		t.Fatal("new occurrence not confirmed")
	}
}

func TestPetWorkFactoryResetClearsEventBeforeFirstRead(t *testing.T) {
	f, path := newPetWakeFixtureAt(t)
	ctx := t.Context()
	assistant, err := f.db.EnsureOwnerAssistant(ctx, f.clock)
	if err != nil {
		t.Fatal(err)
	}
	const key = "task:reset"
	if err := f.db.StartPetWorkOccurrence(ctx, key, f.read(), f.clock); err != nil {
		t.Fatal(err)
	}
	if f.count("SELECT COUNT(*) FROM pet_work_events") != 1 {
		t.Fatal("missing event before reset")
	}
	if _, err := f.db.ResetPetRecords(ctx, assistant.ID, nil, f.clock); err != nil {
		t.Fatal(err)
	}
	f.restart(path)
	f.syncSeq(f.read(), petOrderObservation(key, "new"))
	if got := f.item(key); got.ChangedSeq != 0 || f.count("SELECT COUNT(*) FROM pet_work_events") != 0 {
		t.Fatalf("event survived reset: %+v", got)
	}
}

// Two completions can have the same status, Turn and timestamp. A new
// follow owns the latter. Recheck the event at DELETE time.
func TestPetFinalWatchCleanupChecksEvent(t *testing.T) {
	f := newPetWakeFixture(t)
	ctx := t.Context()
	id := f.task.ID
	at := timeString(f.clock)
	var seq int64
	f.db.SetTaskStatusListener(func(_ context.Context, c TaskStatusChange) {
		if c.PetEvent != nil {
			seq = c.PetEvent.Seq
		}
	})
	follow := func() {
		if err := f.db.UpsertPetTaskWatch(ctx, id, "manual", f.clock); err != nil {
			t.Fatal(err)
		}
	}
	complete := func(from domain.TaskStatus) {
		if err := f.db.UpdateTaskStatus(ctx, id, from, domain.TaskCompleted, at, at); err != nil {
			t.Fatal(err)
		}
	}
	follow()
	complete(domain.TaskActive)
	old := seq
	if ok, err := f.db.CurrentFinalWatch(ctx, id, domain.TaskCompleted, "", old); err != nil || !ok || old == 0 {
		t.Fatalf("missing original watch: %v", err)
	}
	if _, err := f.db.RemovePetTaskFollow(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := f.db.UpdateTaskStatus(ctx, id, domain.TaskCompleted, domain.TaskWaitingUser, at, ""); err != nil {
		t.Fatal(err)
	}
	follow()
	complete(domain.TaskWaitingUser)
	if err := f.db.RemoveFinalWatch(ctx, id, domain.TaskCompleted, "", old); err != nil {
		t.Fatal(err)
	}
	if ok, err := f.db.CurrentFinalWatch(ctx, id, domain.TaskCompleted, "", seq); err != nil || !ok || seq <= old {
		t.Fatalf("old cleanup removed new watch: %v", err)
	}
	if err := f.db.RemoveFinalWatch(ctx, id, domain.TaskCompleted, "", seq); err != nil {
		t.Fatal(err)
	}
	if f.count("SELECT COUNT(*) FROM pet_task_watches WHERE task_id=?", id) != 0 {
		t.Fatal("current cleanup missed")
	}
}

// A pre-receipt wake can be rolled back, but a billing pause must never
// invent a watched Round or notification from its text or item key.
func TestPetLegacyClaimDoesNotInventReceipt(t *testing.T) {
	f := newPetTaskWakeFixture(t)
	ctx := t.Context()
	note := f.enqueueSeen("no-source", domain.PetWakeTaskStatus, 0, petOrderItem("task:a", "a1"))
	turn := f.turn("live", "", domain.TurnRunning, 1)
	f.claimLive(turn, note)
	if err := f.db.IgnorePetTaskWatch(ctx, "a", domain.PetWatchIgnoredReason, f.clock); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.CancelPetTaskWatchIgnore(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	if err := f.db.UpsertPetTaskWatch(ctx, "a", "manual", f.clock); err != nil {
		t.Fatal(err)
	}
	f.ackLive(turn, false, note)
	if err := f.db.CancelPendingPetWakes(ctx, domain.PetTaskID, "main", f.clock); err != nil {
		t.Fatal(err)
	}
	if f.inboxStatus(note.ID) != "cancelled" || f.count("SELECT COUNT(*) FROM task_rounds WHERE pending_task_status<>''") != 0 {
		t.Fatal("legacy wake recreated a receipt")
	}
}

// A delivery ACK only retires notifications that identify their source
// Round. An older wake retains its ordinary interrupted-Turn replay.
func TestPetLegacyLiveAckRecovery(t *testing.T) {
	f := newPetTaskWakeFixture(t)
	note := f.enqueueSeen("legacy", domain.PetWakeTaskStatus, 0, petOrderItem("task:a", "a1"))
	turn := f.turn("interrupted", "", domain.TurnRunning, 1)
	f.claimLive(turn, note)
	f.ackLive(turn, true, note)
	if recovered, err := f.db.RecoverInterrupted(t.Context(), f.clock); err != nil || recovered.RequeuedInboxItems != 1 || f.inboxStatus(note.ID) != "pending" {
		t.Fatalf("legacy delivery changed: %+v err=%v", recovered, err)
	}
}

// v200 left an event, not a failure bit. Preserve ordinary blocks and
// ignore superseded failures even when neither Task has a Turn yet.
func TestPetPreparationFailureMigration(t *testing.T) {
	ctx := t.Context()
	f, path := newPetWakeFixtureAt(t)
	failed := f.task
	ordinary := createStoreTestTask(t, f.db)
	later := createStoreTestTask(t, f.db)
	if _, err := f.db.db.ExecContext(ctx, `
  ALTER TABLE tasks DROP COLUMN preparation_failed;
  DELETE FROM schema_migrations WHERE version=201;
  UPDATE tasks SET status='blocked';
 `); err != nil {
		t.Fatal(err)
	}
	for _, event := range []struct{ id, kind string }{{failed.ID, "task_workspace_failed"}, {later.ID, "task_workspace_failed"}, {later.ID, "task_reopened"}} {
		if _, err := f.db.AppendEvent(ctx, domain.Event{ID: domain.NewID("event"), AggregateType: "task", AggregateID: event.id, Type: event.kind, OccurredAt: f.clock}); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		f.restart(path)
		if f.count("SELECT COUNT(*) FROM tasks WHERE preparation_failed=1") != 1 || f.count("SELECT COUNT(*) FROM tasks WHERE id=? AND preparation_failed=1", failed.ID) != 1 {
			t.Fatal("missing or excessive preparation backfill")
		}
	}
	for _, id := range []string{ordinary.ID, later.ID, failed.ID} {
		retry, err := f.db.BeginPreparationRetry(ctx, id, f.clock)
		if err != nil || retry != (id == failed.ID) {
			t.Fatalf("retry=%t err=%v", retry, err)
		}
	}
}
