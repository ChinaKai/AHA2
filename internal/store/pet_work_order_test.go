package store

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// read numbers an observation made now, like a status note reading the
// Task before it waits for its delivery.
func (f *petWakeFixture) read() int64 {
	f.t.Helper()
	seq, err := f.db.NextPetWorkSeq(context.Background())
	if err != nil {
		f.t.Fatal(err)
	}
	return seq
}

// enqueueSeen queues a tracked wake whose items were read as observation
// seq (zero: read now), which can be earlier than the queue time, like a
// status note that waited for its delivery.
func (f *petWakeFixture) enqueueSeen(id, kind string, seq int64, items ...domain.PetWakeItem) domain.AgentInboxItem {
	f.t.Helper()
	f.clock = f.clock.Add(time.Minute)
	round, inbox, _, err := f.db.EnqueuePetWake(context.Background(), domain.Message{
		ID: id, TaskID: f.task.ID, Role: "user", Sender: "aha", Content: "wake " + id, CreatedAt: f.clock,
	}, "main", domain.PetWake{Kind: kind, Tracked: true, Items: items, ObservedSeq: seq})
	if err != nil {
		f.t.Fatal(err)
	}
	f.round, f.message = round.ID, id
	return inbox
}

func petOrderItem(key, fingerprint string) domain.PetWakeItem {
	return domain.PetWakeItem{Key: key, Kind: "task", Subject: key[len("task:"):], Fingerprint: fingerprint}
}

func petOrderObservation(key, fingerprint string) PetWorkObservation {
	return PetWorkObservation{Key: key, Kind: "task", Subject: key[len("task:"):], Fingerprint: fingerprint}
}

// A recheck defers only what this Turn's wakes listed, at the version they
// listed. A present item the wake did not list (the pet may know its key
// from the state tool, or the wake's limit cut it) and a version that
// changed after the wake read it are refused; the newer version still wakes
// the pet by the usual rules.
func TestPetWorkRecheckOnlyForTheVersionThisWakeListed(t *testing.T) {
	ctx := context.Background()
	t.Run("not-listed-and-changed", func(t *testing.T) {
		f := newPetWakeFixture(t)
		f.sync(petOrderObservation("task:a", "a1"), petOrderObservation("task:b", "b1"))
		turn := f.turn("turn-a1", "batch-a1", domain.TurnRunning, 1, f.enqueue("wake-a1", petOrderItem("task:a", "a1")))
		if _, err := f.db.RegisterPetWorkRecheck(ctx, turn.ID, "task:b", f.clock.Add(time.Hour), f.clock); !errors.Is(err, ErrPetRecheckNotShown) {
			t.Fatalf("a recheck of an item this wake did not list = %v", err)
		}
		f.clock = f.clock.Add(time.Minute)
		f.sync(petOrderObservation("task:a", "a2"), petOrderObservation("task:b", "b1"))
		if _, err := f.db.RegisterPetWorkRecheck(ctx, turn.ID, "task:a", f.clock.Add(time.Hour), f.clock); !errors.Is(err, ErrPetRecheckStale) {
			t.Fatalf("a recheck of a version that changed after the wake = %v", err)
		}
		if f.pendingRechecks() != 0 {
			t.Fatal("a refused recheck was stored")
		}
		f.finish(turn, domain.TurnSucceeded)
		f.reconcile()
		if got := f.item("task:a"); got.Fingerprint != "a2" || got.HandledFingerprint != "a1" || got.NextCheckSource == PetWorkNextCheckAgent {
			t.Fatalf("A must stay confirmed at the listed version only: %+v", got)
		}
		if got := f.item("task:b"); got.HandledFingerprint != "" || got.NextCheckSource != "" {
			t.Fatalf("B was confirmed without being listed: %+v", got)
		}
	})
	t.Run("cut-by-the-limit", func(t *testing.T) {
		f := newPetWakeFixture(t)
		var observed []PetWorkObservation
		var listed []domain.PetWakeItem
		for i := range 41 {
			key := fmt.Sprintf("task:%02d", i)
			observed = append(observed, petOrderObservation(key, "v1"))
			listed = append(listed, petOrderItem(key, "v1"))
		}
		f.sync(observed...)
		turn := f.turn("turn-40", "batch-40", domain.TurnRunning, 1, f.enqueue("wake-40", listed[:40]...))
		if _, err := f.db.RegisterPetWorkRecheck(ctx, turn.ID, listed[40].Key, f.clock.Add(time.Hour), f.clock); !errors.Is(err, ErrPetRecheckNotShown) {
			t.Fatalf("a recheck of the 41st item = %v", err)
		}
		if _, err := f.db.RegisterPetWorkRecheck(ctx, turn.ID, listed[0].Key, f.clock.Add(time.Hour), f.clock); err != nil {
			t.Fatalf("a recheck of a listed item: %v", err)
		}
		f.finish(turn, domain.TurnSucceeded)
		f.reconcile()
		if got := f.item(listed[40].Key); got.HandledFingerprint != "" {
			t.Fatalf("the 41st item was confirmed: %+v", got)
		}
	})
	// A/V1 wakes the pet; while that Turn runs, a status note about A/V2 is
	// queued for the next round. The old round must not confirm V2, whether
	// the note came before or after the recheck, and when V2's own Turn
	// fails V2 backs off and wakes again.
	for _, noteFirst := range []bool{true, false} {
		t.Run(fmt.Sprintf("next-round-note-first=%t", noteFirst), func(t *testing.T) {
			f := newPetWakeFixture(t)
			f.sync(petOrderObservation("task:a", "a1"))
			old := f.turn("turn-a1", "batch-a1", domain.TurnRunning, 1, f.enqueue("wake-a1", petOrderItem("task:a", "a1")))
			oldRound, oldMessage := f.round, f.message
			var note domain.AgentInboxItem
			if noteFirst {
				note = f.enqueueSeen("note-a2", domain.PetWakeTaskStatus, 0, petOrderItem("task:a", "a2"))
				if _, err := f.db.RegisterPetWorkRecheck(ctx, old.ID, "task:a", f.clock.Add(7*24*time.Hour), f.clock); !errors.Is(err, ErrPetRecheckStale) {
					t.Fatalf("the old round deferred a version queued for the next one: %v", err)
				}
			} else {
				if _, err := f.db.RegisterPetWorkRecheck(ctx, old.ID, "task:a", f.clock.Add(7*24*time.Hour), f.clock); err != nil {
					t.Fatal(err)
				}
				note = f.enqueueSeen("note-a2", domain.PetWakeTaskStatus, 0, petOrderItem("task:a", "a2"))
			}
			f.finish(old, domain.TurnSucceeded)
			f.reconcile()
			if got := f.item("task:a"); got.Fingerprint != "a2" || got.HandledFingerprint != "a1" {
				t.Fatalf("the old round confirmed the next round's version: %+v", got)
			}
			f.round, f.message = oldRound, oldMessage
			failed := f.turn("turn-a2", "batch-a2", domain.TurnFailed, 2, note)
			f.reconcile()
			if got := f.item("task:a"); got.HandledFingerprint != "a1" || got.Failures != 1 || !got.RetryAt.Equal(failed.FinishedAt.Add(5*time.Minute)) {
				t.Fatalf("V2's failed Turn must back V2 off: %+v", got)
			}
		})
	}
}

// Observations are ordered by when they were read (their sequence number),
// not when they were queued or settled, nor by their wall-clock stamps. A status note that waited for its delivery neither
// rolls a newer version back when it is queued nor replaces a newer
// confirmation or backoff when its Turn settles. A note that is the newest
// read still registers or updates its item, and its failure backs it off.
func TestPetWorkLateNoteDoesNotRollBackANewerVersion(t *testing.T) {
	type stage struct {
		f       *petWakeFixture
		seen    int64
		changed time.Time
	}
	// The V1 note is read, then V2 is synced before the note is queued.
	setup := func(t *testing.T) stage {
		f := newPetWakeFixture(t)
		f.sync(petOrderObservation("task:a", "a1"))
		seen := f.read()
		f.clock = f.clock.Add(time.Minute)
		f.sync(petOrderObservation("task:a", "a2"))
		return stage{f: f, seen: seen, changed: f.clock}
	}
	lateNote := func(s stage, id string) domain.AgentInboxItem {
		inbox := s.f.enqueueSeen(id, domain.PetWakeTaskStatus, s.seen, petOrderItem("task:a", "a1"))
		if got := s.f.item("task:a"); got.Fingerprint != "a2" || !got.ChangedAt.Equal(s.changed) {
			s.f.t.Fatalf("queuing a late note rolled the item back: %+v", got)
		}
		return inbox
	}
	t.Run("after-v2-confirmed", func(t *testing.T) {
		s := setup(t)
		confirm := s.f.turn("turn-a2", "batch-a2", domain.TurnSucceeded, 1, s.f.enqueue("wake-a2", petOrderItem("task:a", "a2")))
		s.f.reconcile()
		for i, status := range []domain.TurnStatus{domain.TurnSucceeded, domain.TurnFailed} {
			s.f.turn(fmt.Sprintf("turn-late-%d", i), fmt.Sprintf("batch-late-%d", i), status, i+2, lateNote(s, fmt.Sprintf("note-a1-%d", i)))
			s.f.reconcile()
			if got := s.f.item("task:a"); got.HandledFingerprint != "a2" || got.HandledTurnID != confirm.ID || got.Failures != 0 {
				t.Fatalf("a late V1 note (%s) changed V2's confirmation: %+v", status, got)
			}
		}
	})
	t.Run("while-v2-backs-off", func(t *testing.T) {
		s := setup(t)
		failed := s.f.turn("turn-a2", "batch-a2", domain.TurnFailed, 1, s.f.enqueue("wake-a2", petOrderItem("task:a", "a2")))
		s.f.reconcile()
		retry := failed.FinishedAt.Add(5 * time.Minute)
		s.f.turn("turn-late", "batch-late", domain.TurnSucceeded, 2, lateNote(s, "note-a1"))
		s.f.reconcile()
		if got := s.f.item("task:a"); got.Fingerprint != "a2" || got.HandledFingerprint == "a2" || got.Failures != 1 || !got.RetryAt.Equal(retry) {
			t.Fatalf("a late V1 note cleared V2's backoff: %+v", got)
		}
	})
	// The inspection read V1 before the note read V2 but writes after it,
	// stamped later than the note: the stamp does not make it newer.
	t.Run("stale-inspection-read", func(t *testing.T) {
		f := newPetWakeFixture(t)
		f.sync(petOrderObservation("task:a", "a1"))
		read := f.read()
		f.clock = f.clock.Add(time.Minute)
		f.enqueueSeen("note-a2", domain.PetWakeTaskStatus, 0, petOrderItem("task:a", "a2"))
		late := f.clock.Add(time.Hour)
		if _, err := f.db.SyncPetWorkItems(context.Background(), late, read, []PetWorkObservation{petOrderObservation("task:a", "a1")}, 2*time.Hour); err != nil {
			t.Fatal(err)
		}
		if _, err := f.db.SyncPetWorkItems(context.Background(), late, read, nil, 2*time.Hour); err != nil {
			t.Fatal(err)
		}
		if got := f.item("task:a"); got.Fingerprint != "a2" || !got.AbsentSince.IsZero() {
			t.Fatalf("an inspection read before the note overrode it: %+v", got)
		}
	})
	t.Run("after-the-item-went-away", func(t *testing.T) {
		f := newPetWakeFixture(t)
		f.sync(petOrderObservation("task:a", "a1"))
		f.clock = f.clock.Add(time.Minute)
		seen := f.read()
		f.clock = f.clock.Add(time.Minute)
		f.sync()
		gone := f.item("task:a").AbsentSince
		if gone.IsZero() {
			t.Fatal("the item was not marked gone")
		}
		f.enqueueSeen("note-a2", domain.PetWakeTaskStatus, seen, petOrderItem("task:a", "a2"))
		if got := f.item("task:a"); got.Fingerprint != "a1" || !got.AbsentSince.Equal(gone) {
			t.Fatalf("a note read before the item went away brought it back: %+v", got)
		}
	})
	t.Run("newer-and-first-notes", func(t *testing.T) {
		f := newPetWakeFixture(t)
		firstRead := f.read()
		f.sync(petOrderObservation("task:a", "a1"))
		f.clock = f.clock.Add(time.Minute)
		newer := f.enqueueSeen("note-a2", domain.PetWakeTaskStatus, 0, petOrderItem("task:a", "a2"))
		first := f.enqueueSeen("note-n1", domain.PetWakeTaskStatus, firstRead, petOrderItem("task:n", "n1"))
		if got := f.item("task:a"); got.Fingerprint != "a2" {
			t.Fatalf("a newer note did not update its item: %+v", got)
		}
		if got := f.item("task:n"); got.Fingerprint != "n1" {
			t.Fatalf("a first note did not register its item: %+v", got)
		}
		failed := f.turn("turn-notes", "batch-notes", domain.TurnFailed, 1, newer, first)
		f.reconcile()
		for _, key := range []string{"task:a", "task:n"} {
			if got := f.item(key); got.Failures != 1 || !got.RetryAt.Equal(failed.FinishedAt.Add(5*time.Minute)) {
				t.Fatalf("%s: a failed note did not back off: %+v", key, got)
			}
		}
	})
}

// A reclaim made after an older wake read the item is not settled by that
// wake: the one look is still owed. A wake that read the item after the
// reclaim settles it, and the item is quiet again.
func TestPetWorkReclaimDuringAnOldWakeKeepsItsLook(t *testing.T) {
	ctx := context.Background()
	f := newPetWakeFixture(t)
	f.sync(petOrderObservation("task:r", "r1"))
	old := f.turn("turn-old", "batch-old", domain.TurnRunning, 1, f.enqueue("wake-old", petOrderItem("task:r", "r1")))
	f.clock = f.clock.Add(5 * time.Minute)
	if _, err := f.db.HandBackPetTask(ctx, f.task.ID, "pet", "", f.clock); err != nil {
		t.Fatal(err)
	}
	reclaimed := f.clock.Add(time.Minute)
	if changed, err := f.db.ReclaimPetTask(ctx, f.task.ID, "task:r", "owner", reclaimed, 0); err != nil || !changed {
		t.Fatalf("reclaim = %t, %v", changed, err)
	}
	f.clock = reclaimed
	f.finish(old, domain.TurnSucceeded)
	f.reconcile()
	if got := f.item("task:r"); got.HandledFingerprint != "r1" || got.NextCheckSource != PetWorkNextCheckReclaim || !got.NextCheckAt.Equal(reclaimed) {
		t.Fatalf("the old wake settled the reclaim's look: %+v", got)
	}
	look := f.turn("turn-look", "batch-look", domain.TurnSucceeded, 2, f.enqueue("wake-look", petOrderItem("task:r", "r1")))
	f.reconcile()
	if got := f.item("task:r"); got.NextCheckSource != "" || !got.NextCheckAt.IsZero() || got.HandledTurnID != look.ID {
		t.Fatalf("the look did not settle the reclaim: %+v", got)
	}
}
