package store

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// newPetWakeFixtureAt is newPetWakeFixture on a database file the test can
// open again, to restart the store.
func newPetWakeFixtureAt(t *testing.T) (*petWakeFixture, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "aha2.db")
	db, err := Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return &petWakeFixture{t: t, db: db, task: createStoreTestTask(t, db), clock: time.Date(2026, 12, 14, 8, 0, 0, 0, time.UTC)}, path
}

// restart closes the store and opens the same file again.
func (f *petWakeFixture) restart(path string) {
	f.t.Helper()
	if err := f.db.Close(); err != nil {
		f.t.Fatal(err)
	}
	db, err := Open(context.Background(), path)
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { db.Close() })
	f.db = db
}

// syncSeq is an inspection's complete read, numbered seq.
func (f *petWakeFixture) syncSeq(seq int64, observed ...PetWorkObservation) {
	f.t.Helper()
	if _, err := f.db.SyncPetWorkItems(context.Background(), f.clock, seq, observed, time.Hour); err != nil {
		f.t.Fatal(err)
	}
}

// due is what the inspection decides for key at fingerprint now.
func (f *petWakeFixture) due(key, fingerprint string) string {
	f.t.Helper()
	return PetWorkDueReason(f.item(key), PetWorkDueInput{Fingerprint: fingerprint}, f.clock)
}

// inspect is one inspection that reads the item at fingerprint, and queues
// a wake for it when it is due. It reports the reason, "" for a silent
// poll, and the queued wake.
func (f *petWakeFixture) inspect(id string, item domain.PetWakeItem) (string, domain.AgentInboxItem) {
	f.t.Helper()
	seq := f.read()
	f.syncSeq(seq, petOrderObservation(item.Key, item.Fingerprint))
	reason := f.due(item.Key, item.Fingerprint)
	if reason == "" {
		return "", domain.AgentInboxItem{}
	}
	item.Reason = reason
	inbox, err := f.tryEnqueue(id, domain.PetWakeAutonomous, seq, item)
	if err != nil {
		f.t.Fatalf("%s: a due item (%s) was not queued: %v", id, reason, err)
	}
	return reason, inbox
}

// settle runs the wake's Turn to its end and settles it.
func (f *petWakeFixture) settle(id string, sequence int, status domain.TurnStatus, inbox ...domain.AgentInboxItem) {
	f.t.Helper()
	f.turn("turn-"+id, "batch-"+id, status, sequence, inbox...)
	f.reconcile()
}

// confirmV1 confirms a1 through a wake that read it as observation seq.
func (f *petWakeFixture) confirmV1(a1 domain.PetWakeItem) int64 {
	f.t.Helper()
	seq := f.read()
	f.syncSeq(seq, petOrderObservation(a1.Key, a1.Fingerprint))
	wake, err := f.tryEnqueue("wake-v1", domain.PetWakeAutonomous, seq, a1)
	if err != nil {
		f.t.Fatal(err)
	}
	f.settle("v1", 1, domain.TurnSucceeded, wake)
	if got := f.item(a1.Key); !got.Confirmed() || got.HandledSeq != seq {
		f.t.Fatalf("V1 setup: %+v", got)
	}
	return seq
}

// A status note reports a change of a Task that is back at the version the
// pet confirmed before (reopened, followed again). Its change is owed until
// a wake that read the Task after the change settles cleanly. The note's
// own Turn decides what the inspections do next: a success leaves them
// silent; a failure backs the item off and retries once the backoff
// passes; Owner input in the same Turn or a cancelled note leaves the change
// owed, so the next inspection shows it. The earlier confirmation of the
// same fingerprint counts for none of this.
func TestPetWorkChangeBackToAConfirmedVersionStaysOwed(t *testing.T) {
	ctx := context.Background()
	a1 := petOrderItem("task:a", "a1")
	for _, outcome := range []string{"succeeded", "failed", "mixed", "cancelled"} {
		t.Run(outcome, func(t *testing.T) {
			f := newPetTaskWakeFixture(t)
			f.confirmV1(a1)
			f.clock = f.clock.Add(time.Hour)
			change, read := f.read(), f.read()
			note, err := f.tryEnqueueChange("note", domain.PetWakeTaskStatus, read, change, a1)
			if err != nil {
				t.Fatalf("the change was not queued: %v", err)
			}
			switch outcome {
			case "succeeded":
				f.settle("note", 2, domain.TurnSucceeded, note)
			case "failed":
				f.settle("note", 2, domain.TurnFailed, note)
			case "mixed":
				_, owner, _, err := f.db.EnqueueOwnerMessage(ctx, domain.Message{ID: "owner", TaskID: f.task.ID, Role: "user", Sender: "owner", Content: "hi", CreatedAt: f.clock}, "main", nil)
				if err != nil {
					t.Fatal(err)
				}
				f.settle("note", 2, domain.TurnSucceeded, note, owner)
			case "cancelled":
				if err := f.db.CancelPendingPetWakes(ctx, f.task.ID, "main", f.clock); err != nil {
					t.Fatal(err)
				}
				f.reconcile()
			}
			settled := f.item("task:a")
			next, wake := f.inspect("next", a1)
			switch outcome {
			case "succeeded":
				if next != "" || !settled.Confirmed() {
					t.Fatalf("a clean note left the change owed: %q %+v", next, settled)
				}
				for _, later := range []time.Duration{5 * time.Minute, 48 * time.Hour} {
					f.clock = f.clock.Add(later)
					if reason, _ := f.inspect(fmt.Sprintf("later-%s", later), a1); reason != "" {
						t.Fatalf("after %s the confirmed change woke the pet again (%s)", later, reason)
					}
				}
			case "failed":
				if next != "" || settled.Failures != 1 || settled.Confirmed() {
					t.Fatalf("the failed note did not back the change off: %q %+v", next, settled)
				}
				f.clock = settled.RetryAt
				retry, wake := f.inspect("retry", a1)
				if retry != PetWorkReasonRetry {
					t.Fatalf("the failed change was not retried after its backoff: %q %+v", retry, f.item("task:a"))
				}
				f.settle("retry", 3, domain.TurnSucceeded, wake)
				f.clock = f.clock.Add(48 * time.Hour)
				if reason, _ := f.inspect("after-retry", a1); reason != "" {
					t.Fatalf("the retried change woke the pet again (%s)", reason)
				}
			default:
				if next != PetWorkReasonChanged {
					t.Fatalf("a %s note left the change unshown: %q %+v", outcome, next, settled)
				}
				f.settle("next", 3, domain.TurnSucceeded, wake)
				if reason, _ := f.inspect("after-next", a1); reason != "" || !f.item("task:a").Confirmed() {
					t.Fatalf("the inspection that showed the change did not settle it: %q %+v", reason, f.item("task:a"))
				}
			}
		})
	}
}

// What a wake read before the change cannot settle the change, whenever it
// is settled: a confirmation and a recheck the pet asked for in the Turn
// that saw the earlier occurrence, settled late, after the note about the
// change failed, leave the retry of the change in place; a failure of a
// wake that read the earlier occurrence does not back the change off; and
// none of it survives a restart differently.
func TestPetWorkEarlierOccurrenceSettlesNothingOfTheChange(t *testing.T) {
	ctx := context.Background()
	a1 := petOrderItem("task:a", "a1")
	t.Run("late-confirmation-and-recheck", func(t *testing.T) {
		f, path := newPetWakeFixtureAt(t)
		f.setTaskStatus(domain.TaskActive)
		seq := f.read()
		f.syncSeq(seq, petOrderObservation("task:a", "a1"))
		old, err := f.tryEnqueue("wake-old", domain.PetWakeAutonomous, seq, a1)
		if err != nil {
			t.Fatal(err)
		}
		oldTurn := f.turn("turn-old", "batch-old", domain.TurnRunning, 1, old)
		if _, err := f.db.RegisterPetWorkRecheck(ctx, oldTurn.ID, "task:a", f.clock.Add(48*time.Hour), f.clock); err != nil {
			t.Fatal(err)
		}
		f.finish(oldTurn, domain.TurnSucceeded)
		// The old Turn ended, but nothing settled it yet (a crash before
		// its sweep, say) when the Task changed and came back.
		change, read := f.read(), f.read()
		note, err := f.tryEnqueueChange("note", domain.PetWakeTaskStatus, read, change, a1)
		if err != nil {
			t.Fatalf("the change was not queued: %v", err)
		}
		f.turn("turn-note", "batch-note", domain.TurnFailed, 2, note)
		f.restart(path)
		f.reconcile()
		got := f.item("task:a")
		if got.Confirmed() || got.Failures != 1 || got.NextCheckSource == PetWorkNextCheckAgent {
			t.Fatalf("the earlier occurrence's confirmation or recheck settled the change: %+v", got)
		}
		if reason := f.due("task:a", "a1"); reason != "" {
			t.Fatalf("the failed change woke the pet during its backoff (%s)", reason)
		}
		f.clock = got.RetryAt
		if reason, _ := f.inspect("retry", a1); reason != PetWorkReasonRetry {
			t.Fatalf("the late recheck held the retry back: %q %+v", reason, f.item("task:a"))
		}
		if next := f.read(); next <= got.ChangedSeq || next <= got.FailedSeq {
			t.Fatalf("after a restart the sequence went back to %d: %+v", next, got)
		}
	})
	t.Run("late-failure-of-the-earlier-occurrence", func(t *testing.T) {
		f := newPetWakeFixture(t)
		f.setTaskStatus(domain.TaskActive)
		seq := f.read()
		f.syncSeq(seq, petOrderObservation("task:a", "a1"))
		old, err := f.tryEnqueue("wake-old", domain.PetWakeAutonomous, seq, a1)
		if err != nil {
			t.Fatal(err)
		}
		oldTurn := f.turn("turn-old", "batch-old", domain.TurnRunning, 1, old)
		f.finish(oldTurn, domain.TurnFailed)
		change, read := f.read(), f.read()
		note, err := f.tryEnqueueChange("note", domain.PetWakeTaskStatus, read, change, a1)
		if err != nil {
			t.Fatalf("the change was not queued: %v", err)
		}
		f.reconcile()
		if got := f.item("task:a"); got.Failures != 0 || !got.RetryAt.IsZero() {
			t.Fatalf("a failure of the earlier occurrence backed the change off: %+v", got)
		}
		f.settle("note", 2, domain.TurnSucceeded, note)
		if got := f.item("task:a"); !got.Confirmed() {
			t.Fatalf("the note did not confirm the change: %+v", got)
		}
	})
	t.Run("recheck-of-the-earlier-occurrence", func(t *testing.T) {
		f := newPetWakeFixture(t)
		f.setTaskStatus(domain.TaskActive)
		seq := f.read()
		f.syncSeq(seq, petOrderObservation("task:a", "a1"))
		old, err := f.tryEnqueue("wake-old", domain.PetWakeAutonomous, seq, a1)
		if err != nil {
			t.Fatal(err)
		}
		oldTurn := f.turn("turn-old", "batch-old", domain.TurnRunning, 1, old)
		// The Task changes and comes back while the old Turn still runs.
		f.clock = f.clock.Add(time.Minute)
		f.syncSeq(f.read(), petOrderObservation("task:a", "a2"))
		f.syncSeq(f.read(), petOrderObservation("task:a", "a1"))
		if _, err := f.db.RegisterPetWorkRecheck(ctx, oldTurn.ID, "task:a", f.clock.Add(48*time.Hour), f.clock); !errors.Is(err, ErrPetRecheckStale) {
			t.Fatalf("a recheck of the earlier occurrence = %v", err)
		}
	})
}

// A Task that changes and comes back to the version the pet confirmed,
// while the change itself was never confirmed, is news again: whatever the
// pet last heard about it was the other version. The same holds when the
// reads arrive out of order: an older read that saw another version shows
// that the stored one was not there at that point.
func TestPetWorkVersionBackAfterAnUnconfirmedChangeIsNews(t *testing.T) {
	a1, a2 := petOrderItem("task:a", "a1"), petOrderItem("task:a", "a2")
	t.Run("in-order", func(t *testing.T) {
		f := newPetWakeFixture(t)
		f.setTaskStatus(domain.TaskActive)
		f.confirmV1(a1)
		reason, wake := f.inspect("a2", a2)
		if reason != PetWorkReasonChanged {
			t.Fatalf("a2 = %q", reason)
		}
		f.settle("a2", 2, domain.TurnFailed, wake)
		if reason, _ := f.inspect("back", a1); reason != PetWorkReasonChanged {
			t.Fatalf("back at a1 after an unconfirmed a2 = %q %+v", reason, f.item("task:a"))
		}
	})
	t.Run("out-of-order", func(t *testing.T) {
		f := newPetWakeFixture(t)
		f.setTaskStatus(domain.TaskActive)
		f.confirmV1(a1)
		// A note reads a2; an inspection then reads a1 again and records
		// it first; the note's older read arrives after.
		change, noteRead := f.read(), f.read()
		if reason, _ := f.inspect("back", a1); reason != "" {
			t.Fatalf("before the note's read arrived = %q", reason)
		}
		if _, err := f.tryEnqueueChange("note-a2", domain.PetWakeTaskStatus, noteRead, change, a2); err != nil {
			t.Fatalf("the note about a2 was not queued: %v", err)
		}
		if got := f.item("task:a"); got.Fingerprint != "a1" || got.Confirmed() {
			t.Fatalf("the late read of a2 did not reopen a1: %+v", got)
		}
	})
}

// Failures are written as the backoff grows to its cap; then the Owner
// hands the Task back and reclaims it. The reclaim owes one look right
// away, in either order: when the last failure settled before the reclaim
// and when it settled after. The look happens once; a failure of the look
// itself backs off as usual; with no reclaim the backoff runs its course.
func TestPetWorkReclaimLooksOnceWhateverTheFailureOrder(t *testing.T) {
	a1 := petOrderItem("task:a", "a1")
	for _, order := range []string{"failure-then-reclaim", "reclaim-then-failure", "look-fails", "no-reclaim"} {
		t.Run(order, func(t *testing.T) {
			f := newPetWakeFixture(t)
			f.setTaskStatus(domain.TaskActive)
			sequence := 0
			for i := 1; i <= 5; i++ {
				reason, wake := f.inspect(fmt.Sprintf("fail-%d", i), a1)
				if reason == "" {
					t.Fatalf("failure %d: the retry was not due: %+v", i, f.item("task:a"))
				}
				sequence++
				turn := f.turn(fmt.Sprintf("turn-fail-%d", i), fmt.Sprintf("batch-fail-%d", i), domain.TurnRunning, sequence, wake)
				if i == 5 && order == "reclaim-then-failure" {
					f.reclaim("a", "task:a")
				}
				f.finish(turn, domain.TurnFailed)
				f.reconcile()
				if i < 5 {
					f.clock = f.item("task:a").RetryAt
				}
			}
			failed := f.item("task:a")
			if order != "reclaim-then-failure" && (failed.Failures != 5 || failed.RetryAt.Sub(f.clock) != time.Hour) {
				t.Fatalf("five failures: %+v", failed)
			}
			f.clock = f.clock.Add(time.Minute)
			if order == "failure-then-reclaim" || order == "look-fails" {
				f.reclaim("a", "task:a")
			}
			reason, look := f.inspect("minute-1", a1)
			if order == "no-reclaim" {
				if reason != "" {
					t.Fatalf("without a reclaim the backoff was skipped (%s)", reason)
				}
				f.clock = failed.RetryAt.Add(-time.Minute)
				if reason, _ := f.inspect("minute-59", a1); reason != "" {
					t.Fatalf("before the retry time = %q", reason)
				}
				f.clock = failed.RetryAt
				if reason, _ := f.inspect("minute-60", a1); reason != PetWorkReasonRetry {
					t.Fatalf("at the retry time = %q", reason)
				}
				return
			}
			// The failure settled after the reclaim added no backoff, and
			// the one before it has run out: the look is a plain retry.
			want := PetWorkReasonReclaim
			if order == "reclaim-then-failure" {
				want = PetWorkReasonRetry
			}
			if reason != want {
				t.Fatalf("the reclaim did not owe a look at once (%q, want %q): %+v", reason, want, f.item("task:a"))
			}
			lookStatus := domain.TurnSucceeded
			if order == "look-fails" {
				lookStatus = domain.TurnFailed
			}
			f.settle("look", sequence+1, lookStatus, look)
			afterLook, lookedAt := f.item("task:a"), f.clock
			for _, at := range []time.Duration{15 * time.Minute, 59 * time.Minute} {
				f.clock = lookedAt.Add(at)
				if reason, _ := f.inspect(fmt.Sprintf("after-look-%s", at), a1); reason != "" {
					t.Fatalf("%s after the look the item woke the pet again (%s): %+v", at, reason, f.item("task:a"))
				}
			}
			if order == "look-fails" {
				if afterLook.Failures != failed.Failures+1 || afterLook.RetryAt.IsZero() {
					t.Fatalf("the failed look did not back off: %+v", afterLook)
				}
				f.clock = afterLook.RetryAt
				if reason, _ := f.inspect("look-retry", a1); reason != PetWorkReasonRetry {
					t.Fatalf("after the look's backoff = %q", reason)
				}
				return
			}
			if !afterLook.Confirmed() || afterLook.Failures != 0 || afterLook.NextCheckSource == PetWorkNextCheckReclaim {
				t.Fatalf("the look did not settle the reclaim: %+v", afterLook)
			}
		})
	}
}

// A followed Task's status change is recorded for its item before any note
// reads it, so the change is owed even when no note lists the item (the
// read could not see it yet, or the note was never delivered): the next
// inspection that reads the Task back at the confirmed version wakes for
// it, also after a restart, and failures of the earlier occurrence do not
// hold it back. When the note does list the item, its clean Turn settles
// the change, and recording the change again undoes nothing. A key with no
// stored row is left to its first read.
func TestPetWorkStatusChangeOwesTheItemWithoutAListing(t *testing.T) {
	ctx := context.Background()
	a1 := petOrderItem("task:a", "a1")
	for _, variant := range []string{"confirmed-before", "failed-before", "restart", "note-lists-it", "no-row"} {
		t.Run(variant, func(t *testing.T) {
			f, path := newPetWakeFixtureAt(t)
			switch variant {
			case "failed-before":
				seq := f.read()
				f.syncSeq(seq, petOrderObservation(a1.Key, a1.Fingerprint))
				wake, err := f.tryEnqueue("wake-v1", domain.PetWakeAutonomous, seq, a1)
				if err != nil {
					t.Fatal(err)
				}
				f.settle("v1", 1, domain.TurnFailed, wake)
				if got := f.item(a1.Key); got.Failures != 1 || got.RetryAt.IsZero() {
					t.Fatalf("V1 did not back off: %+v", got)
				}
			case "no-row":
			default:
				f.confirmV1(a1)
			}
			f.clock = f.clock.Add(time.Minute)
			change := f.read()
			if err := f.db.StartPetWorkOccurrence(ctx, a1.Key, change, f.clock); err != nil {
				t.Fatal(err)
			}
			switch variant {
			case "no-row":
				items, err := f.db.PetWorkItems(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if _, ok := items[a1.Key]; ok {
					t.Fatal("the change created a row")
				}
				if reason, _ := f.inspect("first", a1); reason != PetWorkReasonNew {
					t.Fatalf("the first read after the change = %q", reason)
				}
				return
			case "restart":
				f.restart(path)
			case "note-lists-it":
				note, err := f.tryEnqueueChange("note", domain.PetWakeTaskStatus, f.read(), change, a1)
				if err != nil {
					t.Fatalf("the note was not queued: %v", err)
				}
				f.settle("note", 2, domain.TurnSucceeded, note)
				if err := f.db.StartPetWorkOccurrence(ctx, a1.Key, change, f.clock); err != nil {
					t.Fatal(err)
				}
				if got := f.item(a1.Key); !got.Confirmed() {
					t.Fatalf("recording the change again undid the note's confirmation: %+v", got)
				}
				f.clock = f.clock.Add(time.Hour)
				if reason, _ := f.inspect("next", a1); reason != "" {
					t.Fatalf("the shown change woke the pet again: %q", reason)
				}
				return
			}
			got := f.item(a1.Key)
			if got.Confirmed() || got.Failures != 0 || !got.RetryAt.IsZero() {
				t.Fatalf("the change did not start a new occurrence: %+v", got)
			}
			reason, wake := f.inspect("next", a1)
			if reason == "" {
				t.Fatalf("the inspection back at V1 was silent: %+v", f.item(a1.Key))
			}
			f.settle("next", 2, domain.TurnSucceeded, wake)
			f.clock = f.clock.Add(time.Hour)
			if reason, _ := f.inspect("after", a1); reason != "" {
				t.Fatalf("the shown change woke the pet again: %q", reason)
			}
		})
	}
}

// An approval holds back only a version the pet confirmed in its current
// occurrence. When the Task changed back to a version confirmed before the
// change, that confirmation is no baseline: the first inspection under the
// approval wakes once, and after that wake the approval holds as usual.
func TestPetWorkApprovalHoldsOnlyThisOccurrence(t *testing.T) {
	ctx := context.Background()
	a1 := petOrderItem("task:a", "a1")
	for _, changed := range []bool{false, true} {
		t.Run(fmt.Sprintf("changed-back=%t", changed), func(t *testing.T) {
			f := newPetWakeFixture(t)
			f.confirmV1(a1)
			f.clock = f.clock.Add(time.Minute)
			if changed {
				if err := f.db.StartPetWorkOccurrence(ctx, a1.Key, f.read(), f.clock); err != nil {
					t.Fatal(err)
				}
			}
			held := petOrderObservation(a1.Key, a1.Fingerprint)
			held.Hold = true
			f.syncSeq(f.read(), held)
			got := f.item(a1.Key)
			reason := PetWorkDueReason(got, PetWorkDueInput{Fingerprint: a1.Fingerprint, Hold: true}, f.clock)
			if !changed {
				if got.HoldFingerprint != a1.Fingerprint || reason != "" {
					t.Fatalf("the approval did not hold the confirmed version (%q): %+v", reason, got)
				}
				return
			}
			if got.HoldFingerprint != "" || reason != PetWorkReasonChanged {
				t.Fatalf("a confirmation from before the change held the approval (%q): %+v", reason, got)
			}
			seq := f.read()
			f.syncSeq(seq, held)
			item := a1
			item.Reason, item.Hold = reason, domain.PetWakeHoldApproval
			wake, err := f.tryEnqueue("under-approval", domain.PetWakeAutonomous, seq, item)
			if err != nil {
				t.Fatal(err)
			}
			f.settle("under-approval", 2, domain.TurnSucceeded, wake)
			f.clock = f.clock.Add(3 * time.Hour)
			f.syncSeq(f.read(), held)
			if reason := PetWorkDueReason(f.item(a1.Key), PetWorkDueInput{Fingerprint: a1.Fingerprint, Hold: true, Recheck: time.Hour}, f.clock); reason != "" {
				t.Fatalf("after the wake the approval did not hold (%q): %+v", reason, f.item(a1.Key))
			}
		})
	}
}

// What is due for a stored item, by the rules on occurrences, backoff and
// reclaim, for the reads an inspection can bring.
func TestPetWorkDueReasonByOccurrence(t *testing.T) {
	now := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	base := PetWorkItem{Key: "task:a", Fingerprint: "a2", HandledFingerprint: "a2", HandledAt: now.Add(-time.Hour),
		SeenSeq: 10, HandledSeq: 10, ChangedSeq: 5}
	for _, c := range []struct {
		name string
		edit func(*PetWorkItem)
		in   string
		want string
	}{
		{"confirmed-this-occurrence", func(*PetWorkItem) {}, "a2", ""},
		{"confirmed-an-earlier-occurrence", func(i *PetWorkItem) { i.ChangedSeq = 11 }, "a2", PetWorkReasonChanged},
		// A slow read of an older version than the stored one: already
		// confirmed, so it is not news; never confirmed, it is.
		{"older-read-confirmed", func(i *PetWorkItem) { i.Fingerprint, i.ChangedSeq = "a3", 11 }, "a2", ""},
		{"older-read-unconfirmed", func(i *PetWorkItem) { i.Fingerprint, i.ChangedSeq = "a3", 11 }, "a1", PetWorkReasonChanged},
		{"unconfirmed-backing-off", func(i *PetWorkItem) {
			i.ChangedSeq, i.Failures, i.FailedSeq, i.RetryAt = 11, 2, 12, now.Add(time.Hour)
		}, "a2", ""},
		{"unconfirmed-backing-off-reclaimed", func(i *PetWorkItem) {
			i.ChangedSeq, i.Failures, i.FailedSeq, i.RetryAt = 11, 2, 12, now.Add(time.Hour)
			i.NextCheckSource, i.NextCheckSeq, i.NextCheckAt = PetWorkNextCheckReclaim, 13, now.Add(-time.Minute)
		}, "a2", PetWorkReasonReclaim},
		{"unconfirmed-failure-after-the-reclaim", func(i *PetWorkItem) {
			i.ChangedSeq, i.Failures, i.FailedSeq, i.RetryAt = 11, 2, 14, now.Add(time.Hour)
			i.NextCheckSource, i.NextCheckSeq, i.NextCheckAt = PetWorkNextCheckReclaim, 13, now.Add(-time.Minute)
		}, "a2", ""},
		{"confirmed-backing-off-reclaimed", func(i *PetWorkItem) {
			i.Failures, i.FailedSeq, i.RetryAt = 1, 11, now.Add(time.Hour)
			i.NextCheckSource, i.NextCheckSeq, i.NextCheckAt = PetWorkNextCheckReclaim, 12, now.Add(-time.Minute)
		}, "a2", PetWorkReasonReclaim},
		{"confirmed-retry-due", func(i *PetWorkItem) {
			i.Failures, i.FailedSeq, i.RetryAt = 1, 11, now.Add(-time.Minute)
			i.NextCheckSource, i.NextCheckSeq, i.NextCheckAt = PetWorkNextCheckAgent, 10, now.Add(-time.Minute)
		}, "a2", PetWorkReasonRetry},
	} {
		t.Run(c.name, func(t *testing.T) {
			item := base
			c.edit(&item)
			if got := PetWorkDueReason(item, PetWorkDueInput{Fingerprint: c.in}, now); got != c.want {
				t.Fatalf("due = %q, want %q for %+v", got, c.want, item)
			}
		})
	}
}
