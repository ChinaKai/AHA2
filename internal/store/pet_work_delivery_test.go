package store

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// newPetTaskWakeFixture is newPetWakeFixture on the pet's own Task, the only
// Task whose status and approval wakes may be injected into a running Turn.
func newPetTaskWakeFixture(t *testing.T) *petWakeFixture {
	t.Helper()
	f := newPetWakeFixture(t)
	ctx := context.Background()
	snapshot, err := f.db.RuntimeSnapshot(ctx, f.task.RuntimeConfigSnapshotID)
	if err != nil {
		t.Fatal(err)
	}
	pet := f.task
	pet.ID, pet.Code = domain.PetTaskID, ""
	snapshot.ID = domain.NewID("runtime")
	pet.RuntimeConfigSnapshotID = snapshot.ID
	if f.task, err = f.db.CreateTaskWithSnapshot(ctx, snapshot, pet); err != nil {
		t.Fatal(err)
	}
	return f
}

// claimLive claims queued input for injection into a running Turn, the way
// a streaming backend does before it confirms the steer.
func (f *petWakeFixture) claimLive(turn domain.Turn, want ...domain.AgentInboxItem) {
	f.t.Helper()
	claimed, err := f.db.ClaimOwnerInboxForLiveInjection(context.Background(), f.task.ID, "main", turn.RoundID, turn.ID, 20)
	if err != nil {
		f.t.Fatal(err)
	}
	if len(claimed) != len(want) {
		f.t.Fatalf("live claim = %+v, want %d items", claimed, len(want))
	}
	for i := range want {
		if claimed[i].ID != want[i].ID {
			f.t.Fatalf("live claim = %+v, want %+v", claimed, want)
		}
	}
}

// ackLive confirms (delivered) or rolls back a live claim.
func (f *petWakeFixture) ackLive(turn domain.Turn, delivered bool, items ...domain.AgentInboxItem) {
	f.t.Helper()
	ids := make([]string, 0, len(items))
	for _, item := range items {
		ids = append(ids, item.ID)
	}
	if _, err := f.db.AckLiveInboxForTurn(context.Background(), f.task.ID, "main", turn.ID, ids, delivered, f.clock); err != nil {
		f.t.Fatal(err)
	}
}

// end ends a Turn the way the service does: unconfirmed claims go back to
// the queue, confirmed injections become processed, then wakes settle.
func (f *petWakeFixture) end(turn domain.Turn, status domain.TurnStatus) {
	f.t.Helper()
	f.finish(turn, status)
	if _, err := f.db.RequeueClaimedInboxForTurn(context.Background(), turn.ID); err != nil {
		f.t.Fatal(err)
	}
	if err := f.db.MarkLiveInboxProcessedForTurn(context.Background(), turn.ID, f.clock); err != nil {
		f.t.Fatal(err)
	}
	f.reconcile()
}

func (f *petWakeFixture) wakeStatus(inboxID string) string {
	f.t.Helper()
	var status string
	if err := f.db.db.QueryRowContext(context.Background(), `SELECT status FROM pet_work_wakes WHERE inbox_id=?`, inboxID).Scan(&status); err != nil {
		f.t.Fatal(err)
	}
	return status
}

func (f *petWakeFixture) inboxStatus(inboxID string) string {
	f.t.Helper()
	var status string
	if err := f.db.db.QueryRowContext(context.Background(), `SELECT status FROM agent_inbox WHERE id=?`, inboxID).Scan(&status); err != nil {
		f.t.Fatal(err)
	}
	return status
}

// A recheck counts only for a version the Turn actually received. A status
// note claimed for live injection names the Turn before the backend confirms
// the steer; until then, and after a rollback, the Turn has not seen it: the
// Turn can neither defer that version nor settle that note, and the note's
// own Turn decides (here it fails and backs the new version off). Once the
// injection is confirmed, also after a rollback and a second delivery, the
// Turn may defer the version it received.
func TestPetWorkRecheckNeedsTheVersionDelivered(t *testing.T) {
	ctx := context.Background()
	a1, a2, a3 := petOrderItem("task:a", "a1"), petOrderItem("task:a", "a2"), petOrderItem("task:a", "a3")
	for _, tc := range []struct {
		name      string
		deliver   func(f *petWakeFixture, turn domain.Turn, note domain.AgentInboxItem)
		delivered bool
	}{
		{name: "queued-only"},
		{name: "claimed-not-confirmed", deliver: func(f *petWakeFixture, turn domain.Turn, note domain.AgentInboxItem) {
			f.claimLive(turn, note)
		}},
		{name: "claimed-then-rolled-back", deliver: func(f *petWakeFixture, turn domain.Turn, note domain.AgentInboxItem) {
			f.claimLive(turn, note)
			f.ackLive(turn, false, note)
		}},
		{name: "delivered", delivered: true, deliver: func(f *petWakeFixture, turn domain.Turn, note domain.AgentInboxItem) {
			f.claimLive(turn, note)
			f.ackLive(turn, true, note)
		}},
		{name: "rolled-back-then-delivered", delivered: true, deliver: func(f *petWakeFixture, turn domain.Turn, note domain.AgentInboxItem) {
			f.claimLive(turn, note)
			f.ackLive(turn, false, note)
			f.claimLive(turn, note)
			f.ackLive(turn, true, note)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPetTaskWakeFixture(t)
			f.sync(petOrderObservation("task:a", "a1"))
			old := f.turn("turn-a1", "batch-a1", domain.TurnRunning, 1, f.enqueue("wake-a1", a1))
			note := f.enqueueSeen("note-a2", domain.PetWakeTaskStatus, 0, a2)
			if tc.deliver != nil {
				tc.deliver(f, old, note)
			}
			week := f.clock.Add(7 * 24 * time.Hour)
			_, err := f.db.RegisterPetWorkRecheck(ctx, old.ID, "task:a", week, f.clock)
			if !tc.delivered {
				if !errors.Is(err, ErrPetRecheckStale) {
					t.Fatalf("a recheck of a version the Turn did not receive = %v", err)
				}
				f.end(old, domain.TurnSucceeded)
				if got := f.item("task:a"); got.Fingerprint != "a2" || got.HandledFingerprint != "a1" || got.HandledTurnID != old.ID ||
					got.NextCheckSource == PetWorkNextCheckAgent {
					t.Fatalf("the old Turn confirmed or deferred a version it did not receive: %+v", got)
				}
				if status := f.wakeStatus(note.ID); status != PetWorkWakeQueued {
					t.Fatalf("the old Turn settled a note it did not receive: %s", status)
				}
				if status := f.inboxStatus(note.ID); status != "pending" {
					t.Fatalf("the note did not go back to the queue: %s", status)
				}
				failed := f.turn("turn-a2", "batch-a2", domain.TurnFailed, 2, note)
				f.reconcile()
				if got := f.item("task:a"); got.HandledFingerprint != "a1" || got.Failures != 1 || !got.RetryAt.Equal(failed.FinishedAt.Add(5*time.Minute)) {
					t.Fatalf("V2's own failed Turn must back V2 off: %+v", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("a recheck of a delivered version: %v", err)
			}
			var inboxID string
			var seq, noteSeq int64
			if err := f.db.db.QueryRowContext(ctx, `SELECT inbox_id,observed_seq FROM pet_work_rechecks WHERE turn_id=?`, old.ID).Scan(&inboxID, &seq); err != nil {
				t.Fatal(err)
			}
			if err := f.db.db.QueryRowContext(ctx, `SELECT observed_seq FROM pet_work_wakes WHERE inbox_id=?`, note.ID).Scan(&noteSeq); err != nil {
				t.Fatal(err)
			}
			if inboxID != note.ID || seq != noteSeq || seq == 0 {
				t.Fatalf("the recheck is bound to %s/%d, want the delivered note %s/%d", inboxID, seq, note.ID, noteSeq)
			}
			f.end(old, domain.TurnSucceeded)
			if got := f.item("task:a"); got.HandledFingerprint != "a2" || got.NextCheckSource != PetWorkNextCheckAgent || !got.NextCheckAt.Equal(week) ||
				got.HandledTurnID != old.ID || got.Disposition != PetWorkDispositionDeferred {
				t.Fatalf("the Turn did not defer the version it received: %+v", got)
			}
		})
	}
	// One Turn received V1 in its batch and V2 by injection; V3 was only
	// claimed. The newest version it received is V2, so with the item at V3
	// the recheck is refused and nothing about V3 is decided by this Turn,
	// not even when the wakes settle before the end-of-Turn sweep returned
	// the claim (a crash in between, or another settle racing it).
	t.Run("several-versions-in-one-turn", func(t *testing.T) {
		f := newPetTaskWakeFixture(t)
		f.sync(petOrderObservation("task:a", "a1"))
		old := f.turn("turn-a1", "batch-a1", domain.TurnRunning, 1, f.enqueue("wake-a1", a1))
		v2 := f.enqueueSeen("note-a2", domain.PetWakeTaskStatus, 0, a2)
		f.claimLive(old, v2)
		f.ackLive(old, true, v2)
		v3 := f.enqueueSeen("note-a3", domain.PetWakeTaskStatus, 0, a3)
		f.claimLive(old, v3)
		if _, err := f.db.RegisterPetWorkRecheck(ctx, old.ID, "task:a", f.clock.Add(time.Hour), f.clock); !errors.Is(err, ErrPetRecheckStale) {
			t.Fatalf("a recheck while the newest version was only claimed = %v", err)
		}
		f.finish(old, domain.TurnSucceeded)
		f.reconcile()
		if status := f.wakeStatus(v3.ID); status != PetWorkWakeQueued {
			t.Fatalf("the claimed V3 note was settled by the old Turn before the sweep: %s", status)
		}
		if status := f.wakeStatus(v2.ID); status != PetWorkWakeMixed {
			t.Fatalf("the injected V2 note = %s, want it settled as part of the old Turn", status)
		}
		f.end(old, domain.TurnSucceeded)
		if got := f.item("task:a"); got.Fingerprint != "a3" || got.HandledFingerprint != "a1" || got.NextCheckSource == PetWorkNextCheckAgent {
			t.Fatalf("the Turn decided about a version it did not receive: %+v", got)
		}
		if status := f.wakeStatus(v3.ID); status != PetWorkWakeQueued {
			t.Fatalf("the claimed V3 note was settled by the old Turn: %s", status)
		}
		failed := f.turn("turn-a3", "batch-a3", domain.TurnFailed, 2, v3)
		f.reconcile()
		if got := f.item("task:a"); got.Failures != 1 || !got.RetryAt.Equal(failed.FinishedAt.Add(5*time.Minute)) || f.wakeStatus(v3.ID) != PetWorkWakeFailed {
			t.Fatalf("V3's own failed Turn must back V3 off: %+v", got)
		}
	})
}

// A Turn interrupted by a restart drops its recheck; its batch and its
// injected note go back to the queue, and the Turn that receives them
// again may defer the version.
func TestPetWorkRecheckAfterAnInterruptedTurn(t *testing.T) {
	ctx := context.Background()
	f := newPetTaskWakeFixture(t)
	f.sync(petOrderObservation("task:a", "a1"))
	wake := f.enqueue("wake-a1", petOrderItem("task:a", "a1"))
	first := f.turn("turn-1", "batch-1", domain.TurnRunning, 1, wake)
	if _, err := f.db.db.ExecContext(ctx, `UPDATE agent_inbox SET status='claimed' WHERE id=?`, wake.ID); err != nil {
		t.Fatal(err)
	}
	note := f.enqueueSeen("note-a2", domain.PetWakeTaskStatus, 0, petOrderItem("task:a", "a2"))
	f.claimLive(first, note)
	f.ackLive(first, true, note)
	if _, err := f.db.RegisterPetWorkRecheck(ctx, first.ID, "task:a", f.clock.Add(time.Hour), f.clock); err != nil {
		t.Fatal(err)
	}
	f.clock = f.clock.Add(time.Minute)
	if _, err := f.db.RecoverInterrupted(ctx, f.clock); err != nil {
		t.Fatal(err)
	}
	f.reconcile()
	if f.pendingRechecks() != 0 {
		t.Fatal("the interrupted Turn's recheck was kept")
	}
	if got := f.item("task:a"); got.HandledFingerprint != "" || got.NextCheckSource != "" {
		t.Fatalf("an interrupted Turn decided about the item: %+v", got)
	}
	for _, item := range []domain.AgentInboxItem{wake, note} {
		if status := f.inboxStatus(item.ID); status != "pending" {
			t.Fatalf("%s did not go back to the queue: %s", item.ID, status)
		}
		if status := f.wakeStatus(item.ID); status != PetWorkWakeQueued {
			t.Fatalf("%s was settled by the interrupted Turn: %s", item.ID, status)
		}
	}
	second := f.turn("turn-2", "batch-2", domain.TurnRunning, 2, wake, note)
	week := f.clock.Add(7 * 24 * time.Hour)
	if _, err := f.db.RegisterPetWorkRecheck(ctx, second.ID, "task:a", week, f.clock); err != nil {
		t.Fatalf("the Turn that received the input again: %v", err)
	}
	f.end(second, domain.TurnSucceeded)
	if got := f.item("task:a"); got.HandledFingerprint != "a2" || got.NextCheckSource != PetWorkNextCheckAgent || !got.NextCheckAt.Equal(week) || got.HandledTurnID != second.ID {
		t.Fatalf("the second Turn did not defer what it received: %+v", got)
	}
}

// The evidence is checked again when the Turn settles: a recheck whose
// wake no longer counts as delivered to that Turn is dropped.
func TestPetWorkRecheckSettlementChecksTheDeliveryAgain(t *testing.T) {
	ctx := context.Background()
	f := newPetTaskWakeFixture(t)
	f.sync(petOrderObservation("task:a", "a1"))
	old := f.turn("turn-a1", "batch-a1", domain.TurnRunning, 1, f.enqueue("wake-a1", petOrderItem("task:a", "a1")))
	note := f.enqueueSeen("note-a2", domain.PetWakeTaskStatus, 0, petOrderItem("task:a", "a2"))
	f.claimLive(old, note)
	f.ackLive(old, true, note)
	if _, err := f.db.RegisterPetWorkRecheck(ctx, old.ID, "task:a", f.clock.Add(time.Hour), f.clock); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.db.ExecContext(ctx, `UPDATE agent_inbox SET status='pending',delivered_turn_id='',delivered_at='' WHERE id=?`, note.ID); err != nil {
		t.Fatal(err)
	}
	f.end(old, domain.TurnSucceeded)
	if got := f.item("task:a"); got.HandledFingerprint != "a1" || got.NextCheckSource == PetWorkNextCheckAgent {
		t.Fatalf("a recheck whose delivery was taken back took effect: %+v", got)
	}
	if f.pendingRechecks() != 0 {
		t.Fatal("the dropped recheck was kept")
	}
}

// A reclaim made after the wake was read keeps its one look even when the
// old Turn deferred the item for a week: the recheck is about the version
// that Turn read, not about a reclaim it never saw. The same holds when the
// settlement fails once and is retried after the reclaim. A wake read after
// the reclaim takes the look.
func TestPetWorkRecheckKeepsALaterReclaim(t *testing.T) {
	for _, retried := range []bool{false, true} {
		t.Run(fmt.Sprintf("settlement-retried=%t", retried), func(t *testing.T) {
			ctx := context.Background()
			f := newPetTaskWakeFixture(t)
			f.sync(petOrderObservation("task:r", "r1"))
			old := f.turn("turn-old", "batch-old", domain.TurnRunning, 1, f.enqueue("wake-old", petOrderItem("task:r", "r1")))
			if _, err := f.db.RegisterPetWorkRecheck(ctx, old.ID, "task:r", f.clock.Add(7*24*time.Hour), f.clock); err != nil {
				t.Fatal(err)
			}
			reclaim := func() time.Time {
				f.clock = f.clock.Add(time.Minute)
				if _, err := f.db.HandBackPetTask(ctx, f.task.ID, "pet", "", f.clock); err != nil {
					t.Fatal(err)
				}
				at := f.clock.Add(time.Minute)
				if changed, err := f.db.ReclaimPetTask(ctx, f.task.ID, "task:r", "owner", at, 0); err != nil || !changed {
					t.Fatalf("reclaim = %t, %v", changed, err)
				}
				return at
			}
			var reclaimed time.Time
			if retried {
				f.finish(old, domain.TurnSucceeded)
				if _, err := f.db.db.ExecContext(ctx, `CREATE TRIGGER pet_recheck_settle_fails BEFORE DELETE ON pet_work_rechecks
					BEGIN SELECT RAISE(ABORT, 'settlement failed'); END`); err != nil {
					t.Fatal(err)
				}
				if _, err := f.db.ReconcilePetWorkWakes(ctx, f.task.ID, f.clock, []string{"task_message_sent"}); err == nil {
					t.Fatal("the settlement did not fail")
				}
				if f.pendingRechecks() != 1 {
					t.Fatal("the failed settlement lost the recheck")
				}
				reclaimed = reclaim()
				if _, err := f.db.db.ExecContext(ctx, `DROP TRIGGER pet_recheck_settle_fails`); err != nil {
					t.Fatal(err)
				}
				f.reconcile()
			} else {
				reclaimed = reclaim()
				f.finish(old, domain.TurnSucceeded)
				f.reconcile()
			}
			if got := f.item("task:r"); got.HandledFingerprint != "r1" || got.NextCheckSource != PetWorkNextCheckReclaim || !got.NextCheckAt.Equal(reclaimed) {
				t.Fatalf("the old Turn's recheck replaced the reclaim's look: %+v", got)
			}
			if f.pendingRechecks() != 0 {
				t.Fatal("the recheck outlived its settlement")
			}
			look := f.turn("turn-look", "batch-look", domain.TurnSucceeded, 2, f.enqueue("wake-look", petOrderItem("task:r", "r1")))
			f.reconcile()
			if got := f.item("task:r"); got.NextCheckSource != "" || !got.NextCheckAt.IsZero() || got.HandledTurnID != look.ID {
				t.Fatalf("a wake read after the reclaim did not take the look: %+v", got)
			}
		})
	}
}

// Two observations with the same stamp are still ordered: the one read
// later wins whichever is written last, and an absence or a note read
// earlier does not hide or roll back what the later read saw.
func TestPetWorkSameStampObservationsKeepTheReadOrder(t *testing.T) {
	ctx := context.Background()
	f := newPetTaskWakeFixture(t)
	f.sync(petOrderObservation("task:a", "a1"))
	earlier, later := f.read(), f.read()
	at := f.clock
	if _, err := f.db.SyncPetWorkItems(ctx, at, later, []PetWorkObservation{petOrderObservation("task:a", "a2")}, time.Hour); err != nil {
		t.Fatal(err)
	}
	changed := f.item("task:a").ChangedAt
	if _, err := f.db.SyncPetWorkItems(ctx, at, earlier, []PetWorkObservation{petOrderObservation("task:a", "a1")}, time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.SyncPetWorkItems(ctx, at, earlier, nil, time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.ObservePetWorkItem(ctx, at, earlier, petOrderObservation("task:a", "a1")); err != nil {
		t.Fatal(err)
	}
	f.clock = at.Add(-time.Minute) // the note's queue time is the same stamp too
	f.enqueueSeen("note-a1", domain.PetWakeTaskStatus, earlier, petOrderItem("task:a", "a1"))
	if got := f.item("task:a"); got.Fingerprint != "a2" || !got.AbsentSince.IsZero() || !got.ChangedAt.Equal(changed) || got.SeenSeq != later {
		t.Fatalf("an earlier read with the same stamp replaced a later one: %+v", got)
	}
	if _, err := f.db.SyncPetWorkItems(ctx, at, 0, nil, time.Hour); err != nil {
		t.Fatal(err)
	}
	if got := f.item("task:a"); got.AbsentSince.IsZero() {
		t.Fatalf("a later read that misses the item did not mark it gone: %+v", got)
	}
}

// The wake a Turn answered reports when and in which order its items were
// read, not only when it was queued.
func TestPetWorkWakeForTurnReportsTheObservation(t *testing.T) {
	ctx := context.Background()
	f := newPetWakeFixture(t)
	read := f.clock.Add(-10 * time.Minute)
	seq := f.read()
	f.clock = f.clock.Add(time.Minute)
	round, inbox, _, err := f.db.EnqueuePetWake(ctx, domain.Message{
		ID: "note", TaskID: f.task.ID, Role: "user", Sender: "aha", Content: "note", CreatedAt: f.clock,
	}, "main", domain.PetWake{Kind: domain.PetWakeTaskStatus, Tracked: true, Items: []domain.PetWakeItem{petOrderItem("task:a", "a1")}, ObservedAt: read, ObservedSeq: seq})
	if err != nil {
		t.Fatal(err)
	}
	f.round, f.message = round.ID, inbox.MessageID
	turn := f.turn("turn-note", "batch-note", domain.TurnSucceeded, 1, inbox)
	wake, err := f.db.PetWorkWakeForTurn(ctx, f.task.ID, turn.ID, turn.InboxBatchID)
	if err != nil {
		t.Fatal(err)
	}
	if !wake.ObservedAt.Equal(read) || wake.ObservedSeq != seq || wake.CreatedAt.Equal(read) {
		t.Fatalf("wake = observed %s #%d, created %s; want observed %s #%d", wake.ObservedAt, wake.ObservedSeq, wake.CreatedAt, read, seq)
	}
}

// A recheck whose settlement failed and is retried after a later wake
// confirmed a newer version does not put the older version back: the later
// observation's confirmation stands.
func TestPetWorkRecheckSettledLateKeepsANewerConfirmation(t *testing.T) {
	ctx := context.Background()
	f := newPetWakeFixture(t)
	f.sync(petOrderObservation("task:a", "a1"))
	old := f.turn("turn-a1", "batch-a1", domain.TurnRunning, 1, f.enqueue("wake-a1", petOrderItem("task:a", "a1")))
	if _, err := f.db.RegisterPetWorkRecheck(ctx, old.ID, "task:a", f.clock.Add(7*24*time.Hour), f.clock); err != nil {
		t.Fatal(err)
	}
	f.finish(old, domain.TurnSucceeded)
	if _, err := f.db.db.ExecContext(ctx, `CREATE TRIGGER pet_recheck_settle_fails BEFORE DELETE ON pet_work_rechecks
		BEGIN SELECT RAISE(ABORT, 'settlement failed'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.ReconcilePetWorkWakes(ctx, f.task.ID, f.clock, []string{"task_message_sent"}); err == nil {
		t.Fatal("the settlement did not fail")
	}
	f.clock = f.clock.Add(time.Minute)
	f.sync(petOrderObservation("task:a", "a2"))
	newer := f.turn("turn-a2", "batch-a2", domain.TurnSucceeded, 2, f.enqueue("wake-a2", petOrderItem("task:a", "a2")))
	if _, err := f.db.ReconcilePetWorkWakes(ctx, f.task.ID, f.clock, []string{"task_message_sent"}); err == nil {
		t.Fatal("the settlement did not fail")
	}
	if got := f.item("task:a"); got.HandledFingerprint != "a2" || got.HandledTurnID != newer.ID {
		t.Fatalf("setup: the newer wake was not confirmed: %+v", got)
	}
	if _, err := f.db.db.ExecContext(ctx, `DROP TRIGGER pet_recheck_settle_fails`); err != nil {
		t.Fatal(err)
	}
	f.reconcile()
	if got := f.item("task:a"); got.HandledFingerprint != "a2" || got.HandledTurnID != newer.ID || got.NextCheckSource == PetWorkNextCheckAgent {
		t.Fatalf("a late recheck settlement replaced a newer confirmation: %+v", got)
	}
	if f.pendingRechecks() != 0 {
		t.Fatal("the recheck outlived its settlement")
	}
}
