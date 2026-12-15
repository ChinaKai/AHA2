package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// petWakeRender lists the item keys, so a test can see what a rendered
// message and fingerprint were made from.
func petWakeRender(items []domain.PetWakeItem) (string, string) {
	keys := make([]string, 0, len(items))
	for _, item := range items {
		keys = append(keys, item.Key+"@"+item.Fingerprint)
	}
	return "wake: " + strings.Join(keys, ","), "fp:" + strings.Join(keys, ",")
}

// tryEnqueue queues a tracked wake whose items were read as observation seq
// and reports the store's answer instead of failing on it.
func (f *petWakeFixture) tryEnqueue(id, kind string, seq int64, items ...domain.PetWakeItem) (domain.AgentInboxItem, error) {
	f.t.Helper()
	return f.tryEnqueueChange(id, kind, seq, 0, items...)
}

// tryEnqueueChange is tryEnqueue for a status note reporting a change that
// was numbered eventSeq when the listener received it.
func (f *petWakeFixture) tryEnqueueChange(id, kind string, seq, eventSeq int64, items ...domain.PetWakeItem) (domain.AgentInboxItem, error) {
	f.t.Helper()
	f.clock = f.clock.Add(time.Minute)
	content, fingerprint := petWakeRender(items)
	round, inbox, _, err := f.db.EnqueuePetWake(context.Background(), domain.Message{
		ID: id, TaskID: f.task.ID, Role: "user", Sender: "aha", Content: content, CreatedAt: f.clock,
	}, "main", domain.PetWake{Kind: kind, Tracked: true, Items: items, ObservedSeq: seq, WorkFingerprint: fingerprint, Render: petWakeRender,
		EventSeq: eventSeq})
	if err == nil {
		f.round, f.message = round.ID, id
	}
	return inbox, err
}

// enqueueAlongside queues a second wake for a version another wake already
// lists, the way wakes queued before the enqueue check existed (or by an
// older binary on the same database) still sit in the queue after an
// upgrade. The check itself never lets such a pair in.
func (f *petWakeFixture) enqueueAlongside(id, kind string, seq int64, items ...domain.PetWakeItem) domain.AgentInboxItem {
	f.t.Helper()
	ctx := context.Background()
	if _, err := f.db.db.ExecContext(ctx, `UPDATE pet_work_wakes SET status='mixed' WHERE status='queued'`); err != nil {
		f.t.Fatal(err)
	}
	var hidden []string
	rows, err := f.db.db.QueryContext(ctx, `SELECT inbox_id FROM pet_work_wakes WHERE status='mixed' AND resolved_at=''`)
	if err != nil {
		f.t.Fatal(err)
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			f.t.Fatal(err)
		}
		hidden = append(hidden, id)
	}
	rows.Close()
	inbox := f.enqueueSeen(id, kind, seq, items...)
	for _, id := range hidden {
		if _, err := f.db.db.ExecContext(ctx, `UPDATE pet_work_wakes SET status='queued' WHERE inbox_id=?`, id); err != nil {
			f.t.Fatal(err)
		}
	}
	return inbox
}

// reclaim hands the Task back and takes it again, which owes its item one
// look now.
func (f *petWakeFixture) reclaim(taskID, key string) {
	f.t.Helper()
	ctx := context.Background()
	if _, err := f.db.HandBackPetTask(ctx, taskID, "pet", "", f.clock); err != nil {
		f.t.Fatal(err)
	}
	if changed, err := f.db.ReclaimPetTask(ctx, taskID, key, "owner", f.clock, 0); err != nil || !changed {
		f.t.Fatalf("reclaim = %t, %v", changed, err)
	}
}

func (f *petWakeFixture) count(query string, args ...any) int {
	f.t.Helper()
	var n int
	if err := f.db.db.QueryRowContext(context.Background(), query, args...).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n
}

// queueShape is every row a queued wake writes.
func (f *petWakeFixture) queueShape() [4]int {
	f.t.Helper()
	return [4]int{
		f.count(`SELECT COUNT(*) FROM messages WHERE task_id=?`, f.task.ID),
		f.count(`SELECT COUNT(*) FROM agent_inbox WHERE task_id=?`, f.task.ID),
		f.count(`SELECT COUNT(*) FROM conversation_items WHERE task_id=?`, f.task.ID),
		f.count(`SELECT COUNT(*) FROM pet_work_wakes WHERE task_id=?`, f.task.ID),
	}
}

func (f *petWakeFixture) setTaskStatus(status domain.TaskStatus) {
	f.t.Helper()
	if _, err := f.db.db.ExecContext(context.Background(), `UPDATE tasks SET status=? WHERE id=?`, string(status), f.task.ID); err != nil {
		f.t.Fatal(err)
	}
}

func (f *petWakeFixture) taskStatus() domain.TaskStatus {
	f.t.Helper()
	task, err := f.db.Task(context.Background(), f.task.ID)
	if err != nil {
		f.t.Fatal(err)
	}
	return task.Status
}

// One version of one item, read by a status note and by an inspection, is
// shown to the pet once, whichever was read first, whichever is queued
// first, and whatever the first wake's state when the second is queued:
// still queued, running in a batch, claimed for live injection, injected,
// rolled back to the queue, or settled (confirmed or backing off). The
// second wake is not queued at all: no message, inbox row, conversation
// item or wake snapshot, and the pet Task is not woken from waiting. A
// first wake that settled without effect (mixed input, cancelled) covers
// nothing: the version is still owed and the second wake is queued.
func TestPetWorkEnqueueDropsAVersionAnotherWakeShows(t *testing.T) {
	ctx := context.Background()
	a1 := petOrderItem("task:a", "a1")
	type state struct {
		name    string
		live    bool // needs a status note first, the only live-injectable wake
		set     func(f *petWakeFixture, first domain.AgentInboxItem)
		covered bool
	}
	states := []state{
		{name: "queued", covered: true},
		{name: "running", covered: true, set: func(f *petWakeFixture, first domain.AgentInboxItem) {
			f.turn("turn-first", "batch-first", domain.TurnRunning, 2, first)
		}},
		{name: "claimed-for-injection", live: true, covered: true, set: func(f *petWakeFixture, first domain.AgentInboxItem) {
			f.claimLive(f.turn("turn-other", "", domain.TurnRunning, 2), first)
		}},
		{name: "injected", live: true, covered: true, set: func(f *petWakeFixture, first domain.AgentInboxItem) {
			other := f.turn("turn-other", "", domain.TurnRunning, 2)
			f.claimLive(other, first)
			f.ackLive(other, true, first)
		}},
		{name: "rolled-back", live: true, covered: true, set: func(f *petWakeFixture, first domain.AgentInboxItem) {
			other := f.turn("turn-other", "", domain.TurnRunning, 2)
			f.claimLive(other, first)
			f.ackLive(other, false, first)
		}},
		{name: "succeeded", covered: true, set: func(f *petWakeFixture, first domain.AgentInboxItem) {
			f.turn("turn-first", "batch-first", domain.TurnSucceeded, 2, first)
			f.reconcile()
		}},
		{name: "failed", covered: true, set: func(f *petWakeFixture, first domain.AgentInboxItem) {
			f.turn("turn-first", "batch-first", domain.TurnFailed, 2, first)
			f.reconcile()
		}},
		{name: "mixed", set: func(f *petWakeFixture, first domain.AgentInboxItem) {
			_, owner, _, err := f.db.EnqueueOwnerMessage(ctx, domain.Message{ID: "owner", TaskID: f.task.ID, Role: "user", Sender: "owner", Content: "hi", CreatedAt: f.clock}, "main", nil)
			if err != nil {
				f.t.Fatal(err)
			}
			f.turn("turn-first", "batch-first", domain.TurnSucceeded, 2, first, owner)
			f.reconcile()
		}},
		{name: "cancelled", set: func(f *petWakeFixture, first domain.AgentInboxItem) {
			if err := f.db.CancelPendingPetWakes(ctx, f.task.ID, "main", f.clock); err != nil {
				f.t.Fatal(err)
			}
		}},
	}
	for _, order := range []string{"note-first", "inspection-first"} {
		for _, st := range states {
			if st.live && order == "inspection-first" {
				continue
			}
			t.Run(order+"/"+st.name, func(t *testing.T) {
				f := newPetTaskWakeFixture(t)
				// The Task changes and the listener numbers the change;
				// the inspection reads first, the note second; which of
				// them reaches the queue first is the case's order.
				changeSeq := f.read()
				inspectionSeq := f.read()
				f.sync(petOrderObservation("task:a", "a1"))
				noteSeq := f.read()
				firstKind, firstSeq, secondKind, secondSeq := domain.PetWakeTaskStatus, noteSeq, domain.PetWakeAutonomous, inspectionSeq
				firstEvent, secondEvent := changeSeq, int64(0)
				if order == "inspection-first" {
					firstKind, firstSeq, secondKind, secondSeq = secondKind, secondSeq, firstKind, firstSeq
					firstEvent, secondEvent = secondEvent, firstEvent
				}
				first, err := f.tryEnqueueChange("first", firstKind, firstSeq, firstEvent, a1)
				if err != nil {
					t.Fatal(err)
				}
				if st.set != nil {
					st.set(f, first)
				}
				before, item := f.queueShape(), f.item("task:a")
				f.setTaskStatus(domain.TaskWaitingUser)
				_, err = f.tryEnqueueChange("second", secondKind, secondSeq, secondEvent, a1)
				if !st.covered {
					if err != nil || f.queueShape() == before || f.taskStatus() != domain.TaskActive {
						t.Fatalf("a version still owed was not queued: %v, rows %v -> %v, task %s", err, before, f.queueShape(), f.taskStatus())
					}
					return
				}
				if !errors.Is(err, ErrPetWakeCovered) {
					t.Fatalf("the second wake for the same version = %v", err)
				}
				if got := f.queueShape(); got != before {
					t.Fatalf("a covered wake wrote rows: %v -> %v", before, got)
				}
				if got := f.taskStatus(); got != domain.TaskWaitingUser {
					t.Fatalf("a covered wake woke the pet Task: %s", got)
				}
				got := f.item("task:a")
				if got.Fingerprint != "a1" || got.HandledFingerprint != item.HandledFingerprint || got.Failures != item.Failures ||
					!got.RetryAt.Equal(item.RetryAt) || got.SeenSeq < item.SeenSeq {
					t.Fatalf("a covered wake changed the item: %+v -> %+v", item, got)
				}
			})
		}
	}
}

// A wake keeps the items it still has to show. The covered item is dropped
// from the message, the inbox row, the conversation and the wake snapshot
// alike; its observation is still recorded. Kept are a new version, an
// older version the pet never confirmed (a real notification), a look that
// fell due, a retry after its backoff and the look after a reclaim; dropped
// are a version already confirmed with no look due, a version backing off,
// and the version an approval hold began at.
func TestPetWorkEnqueueListsOnlyWhatIsLeft(t *testing.T) {
	ctx := context.Background()
	t.Run("partly-covered", func(t *testing.T) {
		f := newPetWakeFixture(t)
		seq := f.read()
		f.sync(petOrderObservation("task:a", "a1"), petOrderObservation("task:b", "b1"))
		f.enqueueSeen("note-a", domain.PetWakeTaskStatus, 0, petOrderItem("task:a", "a1"))
		a := f.item("task:a")
		inbox, err := f.tryEnqueue("inspection", domain.PetWakeAutonomous, seq, petOrderItem("task:a", "a1"), petOrderItem("task:b", "b1"))
		if err != nil {
			t.Fatal(err)
		}
		want := "wake: task:b@b1"
		var message, summary, content, fingerprint, itemsJSON string
		if err := f.db.db.QueryRowContext(ctx, `SELECT m.content,c.summary,i.content,i.pet_work_fingerprint,w.items_json
			FROM agent_inbox i JOIN messages m ON m.id=i.message_id JOIN pet_work_wakes w ON w.inbox_id=i.id
			JOIN conversation_items c ON c.task_id=i.task_id AND c.round_id=i.round_id AND c.summary=i.content
			WHERE i.id=?`, inbox.ID).Scan(&message, &summary, &content, &fingerprint, &itemsJSON); err != nil {
			t.Fatal(err)
		}
		var listed []domain.PetWakeItem
		if err := json.Unmarshal([]byte(itemsJSON), &listed); err != nil {
			t.Fatal(err)
		}
		if message != want || summary != want || content != want || inbox.Content != want || fingerprint != "fp:task:b@b1" ||
			len(listed) != 1 || listed[0].Key != "task:b" {
			t.Fatalf("the wake was not narrowed to b: message %q, summary %q, inbox %q/%q, fingerprint %q, items %s",
				message, summary, content, inbox.Content, fingerprint, itemsJSON)
		}
		if got := f.item("task:a"); got.SeenSeq != a.SeenSeq || got.Fingerprint != "a1" {
			t.Fatalf("the covered item's record moved: %+v -> %+v", a, got)
		}
		// Confirmed by the note's Turn and by the inspection's, each for
		// what it listed.
		f.turn("turn-both", "batch-both", domain.TurnSucceeded, 1, inbox)
		f.reconcile()
		if got := f.item("task:b"); got.HandledFingerprint != "b1" {
			t.Fatalf("b was not confirmed: %+v", got)
		}
		if got := f.item("task:a"); got.HandledFingerprint != "" {
			t.Fatalf("the inspection confirmed a, which it no longer listed: %+v", got)
		}
	})

	// The scheduled mode wakes on its interval whenever work exists: a wake
	// whose items are all covered is still queued, listing none of them.
	t.Run("keep-empty", func(t *testing.T) {
		f := newPetWakeFixture(t)
		f.sync(petOrderObservation("task:a", "a1"))
		f.enqueueSeen("note-a", domain.PetWakeTaskStatus, 0, petOrderItem("task:a", "a1"))
		f.clock = f.clock.Add(time.Minute)
		_, inbox, _, err := f.db.EnqueuePetWake(ctx, domain.Message{
			ID: "scheduled", TaskID: f.task.ID, Role: "user", Sender: "aha", Content: "wake: task:a@a1", CreatedAt: f.clock,
		}, "main", domain.PetWake{Kind: domain.PetWakeAutonomous, Tracked: true, Items: []domain.PetWakeItem{petOrderItem("task:a", "a1")},
			KeepEmpty: true, Render: petWakeRender})
		if err != nil {
			t.Fatal(err)
		}
		var itemsJSON string
		if err := f.db.db.QueryRowContext(ctx, `SELECT items_json FROM pet_work_wakes WHERE inbox_id=?`, inbox.ID).Scan(&itemsJSON); err != nil {
			t.Fatal(err)
		}
		if inbox.Content != "wake: " || itemsJSON != "[]" {
			t.Fatalf("the scheduled wake: %q, items %s", inbox.Content, itemsJSON)
		}
	})

	for _, tc := range []struct {
		name string
		// set prepares task:a and returns the item the wake lists.
		set  func(f *petWakeFixture) domain.PetWakeItem
		kept bool
	}{
		{name: "new-version", kept: true, set: func(f *petWakeFixture) domain.PetWakeItem {
			f.enqueueSeen("first", domain.PetWakeTaskStatus, 0, petOrderItem("task:a", "a1"))
			return petOrderItem("task:a", "a2")
		}},
		{name: "older-version-never-confirmed", kept: true, set: func(f *petWakeFixture) domain.PetWakeItem {
			f.sync(petOrderObservation("task:a", "a2"))
			return petOrderItem("task:a", "a1")
		}},
		{name: "older-version-confirmed", set: func(f *petWakeFixture) domain.PetWakeItem {
			f.turn("turn-a1", "batch-a1", domain.TurnSucceeded, 1, f.enqueue("wake-a1", petOrderItem("task:a", "a1")))
			f.reconcile()
			f.sync(petOrderObservation("task:a", "a2"))
			return petOrderItem("task:a", "a1")
		}},
		{name: "confirmed-no-look-due", set: func(f *petWakeFixture) domain.PetWakeItem {
			f.turn("turn-a1", "batch-a1", domain.TurnSucceeded, 1, f.enqueue("wake-a1", petOrderItem("task:a", "a1")))
			f.reconcile()
			item := petOrderItem("task:a", "a1")
			item.RecheckSeconds = 3600
			return item
		}},
		{name: "confirmed-look-due", kept: true, set: func(f *petWakeFixture) domain.PetWakeItem {
			f.turn("turn-a1", "batch-a1", domain.TurnSucceeded, 1, f.enqueue("wake-a1", petOrderItem("task:a", "a1")))
			f.reconcile()
			f.clock = f.clock.Add(time.Hour)
			item := petOrderItem("task:a", "a1")
			item.RecheckSeconds = 3600
			return item
		}},
		{name: "look-due-in-cooldown", set: func(f *petWakeFixture) domain.PetWakeItem {
			f.turn("turn-a1", "batch-a1", domain.TurnSucceeded, 1, f.enqueue("wake-a1", petOrderItem("task:a", "a1")))
			f.reconcile()
			f.clock = f.clock.Add(time.Hour)
			item := petOrderItem("task:a", "a1")
			item.RecheckSeconds, item.Hold = 3600, domain.PetWakeHoldCooldown
			return item
		}},
		{name: "backing-off", set: func(f *petWakeFixture) domain.PetWakeItem {
			f.turn("turn-a1", "batch-a1", domain.TurnFailed, 1, f.enqueue("wake-a1", petOrderItem("task:a", "a1")))
			f.reconcile()
			return petOrderItem("task:a", "a1")
		}},
		{name: "retry-after-backoff", kept: true, set: func(f *petWakeFixture) domain.PetWakeItem {
			f.turn("turn-a1", "batch-a1", domain.TurnFailed, 1, f.enqueue("wake-a1", petOrderItem("task:a", "a1")))
			f.reconcile()
			f.clock = f.item("task:a").RetryAt
			return petOrderItem("task:a", "a1")
		}},
		{name: "reclaimed", kept: true, set: func(f *petWakeFixture) domain.PetWakeItem {
			f.turn("turn-a1", "batch-a1", domain.TurnSucceeded, 1, f.enqueue("wake-a1", petOrderItem("task:a", "a1")))
			f.reconcile()
			f.reclaim("a", "task:a")
			return petOrderItem("task:a", "a1")
		}},
		{name: "approval-hold-baseline", set: func(f *petWakeFixture) domain.PetWakeItem {
			f.turn("turn-a1", "batch-a1", domain.TurnSucceeded, 1, f.enqueue("wake-a1", petOrderItem("task:a", "a1")))
			f.reconcile()
			held := petOrderObservation("task:a", "a1")
			held.Hold = true
			f.sync(held)
			item := petOrderItem("task:a", "a1")
			item.Hold = domain.PetWakeHoldApproval
			return item
		}},
		{name: "approval-hold-new-version", kept: true, set: func(f *petWakeFixture) domain.PetWakeItem {
			f.turn("turn-a1", "batch-a1", domain.TurnSucceeded, 1, f.enqueue("wake-a1", petOrderItem("task:a", "a1")))
			f.reconcile()
			held := petOrderObservation("task:a", "a1")
			held.Hold = true
			f.sync(held)
			item := petOrderItem("task:a", "a2")
			item.Hold = domain.PetWakeHoldApproval
			return item
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPetWakeFixture(t)
			seq := f.read()
			f.sync(petOrderObservation("task:a", "a1"))
			if tc.name == "older-version-never-confirmed" {
				// The note read a1 before the inspection that saw a2.
				seq = f.read()
			}
			item := tc.set(f)
			if tc.name != "older-version-never-confirmed" && tc.name != "older-version-confirmed" {
				seq = f.read()
			}
			_, err := f.tryEnqueue("second", domain.PetWakeTaskStatus, seq, item)
			switch {
			case tc.kept && err != nil:
				t.Fatalf("a wake still owed was dropped: %v (%+v)", err, f.item("task:a"))
			case !tc.kept && !errors.Is(err, ErrPetWakeCovered):
				t.Fatalf("a settled version was queued again: %v (%+v)", err, f.item("task:a"))
			}
		})
	}
}

// A status note reports a change. Only what was read after the change
// covers it: a wake still running from before the change, a confirmation or
// a failure from before it leave the note to be queued, even when the Task
// returned to the very version they showed (reopened, followed again).
// What was read after the change covers it as usual.
func TestPetWorkEnqueueKeepsAChangeReadAfterTheCover(t *testing.T) {
	a1 := petOrderItem("task:a", "a1")
	for _, tc := range []struct {
		name string
		// set leaves something that shows a1 and returns its observation.
		set func(f *petWakeFixture) int64
	}{
		{name: "running-wake", set: func(f *petWakeFixture) int64 {
			wake := f.enqueue("wake-a1", a1)
			f.turn("turn-a1", "batch-a1", domain.TurnRunning, 1, wake)
			return f.item("task:a").SeenSeq
		}},
		{name: "confirmed", set: func(f *petWakeFixture) int64 {
			f.turn("turn-a1", "batch-a1", domain.TurnSucceeded, 1, f.enqueue("wake-a1", a1))
			f.reconcile()
			return f.item("task:a").HandledSeq
		}},
		{name: "backing-off", set: func(f *petWakeFixture) int64 {
			f.turn("turn-a1", "batch-a1", domain.TurnFailed, 1, f.enqueue("wake-a1", a1))
			f.reconcile()
			return f.item("task:a").FailedSeq
		}},
	} {
		for _, changed := range []string{"after", "before"} {
			t.Run(tc.name+"/change-"+changed, func(t *testing.T) {
				f := newPetWakeFixture(t)
				earlyChange := f.read()
				cover := tc.set(f)
				change := f.read()
				if changed == "before" {
					change = earlyChange
				}
				if cover <= earlyChange {
					t.Fatalf("setup: cover %d, early change %d", cover, earlyChange)
				}
				_, err := f.tryEnqueueChange("note", domain.PetWakeTaskStatus, 0, change, a1)
				switch {
				case changed == "after" && err != nil:
					t.Fatalf("a change after observation %d was dropped (change %d): %v", cover, change, err)
				case changed == "before" && !errors.Is(err, ErrPetWakeCovered):
					t.Fatalf("a change observation %d already showed was queued again: %v", cover, err)
				}
			})
		}
	}
}

// A note about a change back to a version the pet confirmed before the
// change, queued after a later read saw yet another version, is still a
// change the pet has not seen; the same note about a change before that
// confirmation is not.
func TestPetWorkEnqueueKeepsAnOlderVersionChangedBackTo(t *testing.T) {
	a1 := petOrderItem("task:a", "a1")
	for _, changed := range []string{"after", "before"} {
		t.Run("change-"+changed, func(t *testing.T) {
			f := newPetWakeFixture(t)
			earlyChange := f.read()
			f.turn("turn-a1", "batch-a1", domain.TurnSucceeded, 1, f.enqueue("wake-a1", a1))
			f.reconcile()
			change := f.read()
			if changed == "before" {
				change = earlyChange
			}
			noteSeq := f.read()
			f.sync(petOrderObservation("task:a", "a2"))
			_, err := f.tryEnqueueChange("note", domain.PetWakeTaskStatus, noteSeq, change, a1)
			switch {
			case changed == "after" && err != nil:
				t.Fatalf("a change back to a1 after its confirmation was dropped: %v", err)
			case changed == "before" && !errors.Is(err, ErrPetWakeCovered):
				t.Fatalf("a confirmed older version was queued again: %v", err)
			}
			if got := f.item("task:a"); got.Fingerprint != "a2" {
				t.Fatalf("the late note rolled the item back: %+v", got)
			}
		})
	}
}

// The backoff follows the observation order, the same as confirmations: a
// confirmation of an older observation does not clear a newer failure, and
// a failure of an older observation adds nothing once a later one was
// confirmed, failed or the Task was reclaimed (its one look stays due).
// The pairs are wakes that were queued together before the enqueue check
// existed; the reclaim case needs no such pair.
func TestPetWorkBackoffFollowsTheObservationOrder(t *testing.T) {
	ctx := context.Background()
	a1 := petOrderItem("task:a", "a1")
	t.Run("older-success-after-newer-failure", func(t *testing.T) {
		f := newPetWakeFixture(t)
		older := f.enqueue("older", a1)
		newer := f.enqueueAlongside("newer", domain.PetWakeTaskStatus, 0, a1)
		failed := f.turn("turn-newer", "batch-newer", domain.TurnFailed, 1, newer)
		f.reconcile()
		f.turn("turn-older", "batch-older", domain.TurnSucceeded, 2, older)
		f.reconcile()
		got := f.item("task:a")
		if got.Failures != 1 || !got.RetryAt.Equal(failed.FinishedAt.Add(5*time.Minute)) {
			t.Fatalf("an older success cleared the newer failure: %+v", got)
		}
	})
	t.Run("older-failure-after-newer-success", func(t *testing.T) {
		f := newPetWakeFixture(t)
		older := f.enqueue("older", a1)
		newer := f.enqueueAlongside("newer", domain.PetWakeTaskStatus, 0, a1)
		f.turn("turn-newer", "batch-newer", domain.TurnSucceeded, 1, newer)
		f.reconcile()
		f.turn("turn-older", "batch-older", domain.TurnFailed, 2, older)
		f.reconcile()
		if got := f.item("task:a"); got.Failures != 0 || !got.RetryAt.IsZero() || got.HandledFingerprint != "a1" {
			t.Fatalf("an older failure backed off a confirmed version: %+v", got)
		}
	})
	t.Run("older-failure-after-newer-failure", func(t *testing.T) {
		f := newPetWakeFixture(t)
		older := f.enqueue("older", a1)
		newer := f.enqueueAlongside("newer", domain.PetWakeTaskStatus, 0, a1)
		failed := f.turn("turn-newer", "batch-newer", domain.TurnFailed, 1, newer)
		f.reconcile()
		f.turn("turn-older", "batch-older", domain.TurnFailed, 2, older)
		f.reconcile()
		if got := f.item("task:a"); got.Failures != 1 || !got.RetryAt.Equal(failed.FinishedAt.Add(5*time.Minute)) {
			t.Fatalf("an older failure was counted after the newer one: %+v", got)
		}
	})
	// 1125's case: an old note, the same version confirmed by a newer
	// observation, then a reclaim; the old note fails last.
	t.Run("older-failure-after-confirmation-and-reclaim", func(t *testing.T) {
		f := newPetWakeFixture(t)
		older := f.enqueueSeen("older-note", domain.PetWakeTaskStatus, 0, a1)
		newer := f.enqueueAlongside("newer", domain.PetWakeAutonomous, 0, a1)
		f.turn("turn-newer", "batch-newer", domain.TurnSucceeded, 1, newer)
		f.reconcile()
		f.reclaim("a", "task:a")
		f.turn("turn-older", "batch-older", domain.TurnFailed, 2, older)
		f.reconcile()
		got := f.item("task:a")
		if got.Failures != 0 || !got.RetryAt.IsZero() || PetWorkDueReason(got, PetWorkDueInput{Fingerprint: "a1"}, f.clock) != PetWorkReasonReclaim {
			t.Fatalf("the old note's failure held back the look after the reclaim: %+v", got)
		}
	})
	t.Run("failure-read-before-a-reclaim", func(t *testing.T) {
		f := newPetWakeFixture(t)
		older := f.enqueue("older", a1)
		f.reclaim("a", "task:a")
		f.turn("turn-older", "batch-older", domain.TurnFailed, 1, older)
		f.reconcile()
		if got := f.item("task:a"); got.Failures != 0 || !got.RetryAt.IsZero() || PetWorkDueReason(got, PetWorkDueInput{Fingerprint: "a1"}, f.clock) == "" {
			t.Fatalf("a failure read before the reclaim backed its look off: %+v", got)
		}
	})
	t.Run("recheck-after-newer-failure", func(t *testing.T) {
		f := newPetWakeFixture(t)
		older := f.enqueue("older", a1)
		turn := f.turn("turn-older", "batch-older", domain.TurnRunning, 1, older)
		if _, err := f.db.RegisterPetWorkRecheck(ctx, turn.ID, "task:a", f.clock.Add(24*time.Hour), f.clock); err != nil {
			t.Fatal(err)
		}
		newer := f.enqueueAlongside("newer", domain.PetWakeTaskStatus, 0, a1)
		failed := f.turn("turn-newer", "batch-newer", domain.TurnFailed, 2, newer)
		f.reconcile()
		f.finish(turn, domain.TurnSucceeded)
		f.reconcile()
		got := f.item("task:a")
		if got.HandledFingerprint != "a1" || got.NextCheckSource != PetWorkNextCheckAgent ||
			got.Failures != 1 || !got.RetryAt.Equal(failed.FinishedAt.Add(5*time.Minute)) {
			t.Fatalf("an older recheck cleared the newer failure: %+v", got)
		}
	})
	t.Run("after-restart", func(t *testing.T) {
		f := newPetWakeFixture(t)
		older := f.enqueue("older", a1)
		newer := f.enqueueAlongside("newer", domain.PetWakeTaskStatus, 0, a1)
		failed := f.turn("turn-newer", "batch-newer", domain.TurnFailed, 1, newer)
		f.reconcile()
		var path string
		if err := f.db.db.QueryRowContext(ctx, `SELECT file FROM pragma_database_list WHERE name='main'`).Scan(&path); err != nil {
			t.Fatal(err)
		}
		last := f.item("task:a").FailedSeq
		if err := f.db.Close(); err != nil {
			t.Fatal(err)
		}
		reopened, err := Open(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { reopened.Close() })
		f.db = reopened
		if seq := f.read(); seq <= last {
			t.Fatalf("after a restart the sequence went back to %d (failure at %d)", seq, last)
		}
		f.turn("turn-older", "batch-older", domain.TurnSucceeded, 2, older)
		f.reconcile()
		if got := f.item("task:a"); got.Failures != 1 || !got.RetryAt.Equal(failed.FinishedAt.Add(5*time.Minute)) {
			t.Fatalf("after a restart an older success cleared the newer failure: %+v", got)
		}
		// A look of a newer observation (here the one a reclaim owes, once
		// the backoff passed) clears it.
		f.clock = f.item("task:a").RetryAt
		f.reclaim("a", "task:a")
		f.turn("turn-look", "batch-look", domain.TurnSucceeded, 3, f.enqueue("look", a1))
		f.reconcile()
		if got := f.item("task:a"); got.Failures != 0 || !got.RetryAt.IsZero() || got.HandledFingerprint != "a1" {
			t.Fatalf("a newer look did not clear the backoff: %+v", got)
		}
	})
	t.Run("restart-seeds-from-the-failure", func(t *testing.T) {
		dir := t.TempDir()
		db, err := Open(ctx, filepath.Join(dir, "aha2.db"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.db.ExecContext(ctx, `INSERT INTO pet_work_items(item_key,kind,fingerprint,first_seen_at,last_seen_at,updated_at,seen_seq,failed_seq)
			VALUES('task:a','task','a1','2026-12-14T08:00:00Z','2026-12-14T08:00:00Z','2026-12-14T08:00:00Z',3,9)`); err != nil {
			t.Fatal(err)
		}
		db.Close()
		db, err = Open(ctx, filepath.Join(dir, "aha2.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if seq, err := db.NextPetWorkSeq(ctx); err != nil || seq != 10 {
			t.Fatalf("seq after restart = %d, %v; want 10", seq, err)
		}
	})
}

// A complete read that misses an item again is the latest word on it: a
// note read before that read cannot bring it back. The absence keeps its
// first time, so the item is forgotten 30 minutes after it went, and a
// return after that is new. A real return before that (a later read that
// sees it) brings it back, and an older read that missed it cannot undo
// that return.
func TestPetWorkAbsenceKeepsItsStartAndTheLatestRead(t *testing.T) {
	ctx := context.Background()
	a1, b1 := petOrderObservation("task:a", "a1"), petOrderObservation("task:b", "b1")
	sync := func(f *petWakeFixture, at time.Time, seq int64, observed ...PetWorkObservation) {
		t.Helper()
		if _, err := f.db.SyncPetWorkItems(ctx, at, seq, observed, 30*time.Minute); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("late-note-and-forgetting", func(t *testing.T) {
		f := newPetWakeFixture(t)
		start := f.clock
		sync(f, start, 0, a1, b1)
		sync(f, start.Add(10*time.Minute), 0, b1)
		gone := f.item("task:a")
		if !gone.AbsentSince.Equal(start.Add(10 * time.Minute)) {
			t.Fatalf("a did not go: %+v", gone)
		}
		// A status note reads a at 12 minutes and waits to be queued.
		noteSeq := f.read()
		sync(f, start.Add(20*time.Minute), 0, b1)
		still := f.item("task:a")
		if !still.AbsentSince.Equal(gone.AbsentSince) || still.SeenSeq <= noteSeq {
			t.Errorf("the second read that missed a: %+v (note read as %d)", still, noteSeq)
		}
		f.clock = start.Add(21 * time.Minute)
		if _, err := f.tryEnqueue("late-note", domain.PetWakeTaskStatus, noteSeq, petOrderItem("task:a", "a1")); err != nil {
			t.Fatalf("the real note was not queued: %v", err)
		}
		if got := f.item("task:a"); !got.AbsentSince.Equal(gone.AbsentSince) || got.SeenSeq != still.SeenSeq {
			t.Errorf("the late note brought a back: %+v -> %+v", still, got)
		}
		sync(f, start.Add(40*time.Minute-time.Second), 0, b1)
		if got := f.item("task:a"); got.Key == "" || !got.AbsentSince.Equal(gone.AbsentSince) {
			t.Errorf("a was forgotten early or its absence moved: %+v", got)
		}
		sync(f, start.Add(40*time.Minute), 0, b1)
		if got := f.item("task:a"); got.Key != "" {
			t.Fatalf("a was not forgotten 30 minutes after it went: %+v", got)
		}
		sync(f, start.Add(41*time.Minute), 0, a1, b1)
		if got := f.item("task:a"); !got.FirstSeenAt.Equal(start.Add(41*time.Minute)) || got.HandledFingerprint != "" || !got.AbsentSince.IsZero() {
			t.Fatalf("a's return after it was forgotten is not new: %+v", got)
		}
	})
	t.Run("real-return", func(t *testing.T) {
		f := newPetWakeFixture(t)
		start := f.clock
		sync(f, start, 0, a1, b1)
		sync(f, start.Add(10*time.Minute), 0, b1)
		sync(f, start.Add(20*time.Minute), 0, b1)
		// A slow inspection reads at 22 minutes and misses a again; a
		// later one sees it back at 25 minutes and finishes first.
		slowSeq := f.read()
		sync(f, start.Add(25*time.Minute), 0, a1, b1)
		back := f.item("task:a")
		if !back.AbsentSince.IsZero() || back.SeenSeq <= slowSeq || !back.FirstSeenAt.Equal(start) {
			t.Fatalf("a's real return was not recorded: %+v", back)
		}
		sync(f, start.Add(22*time.Minute), slowSeq, b1)
		if got := f.item("task:a"); !got.AbsentSince.IsZero() || got.SeenSeq != back.SeenSeq {
			t.Fatalf("an older read undid a's return: %+v -> %+v", back, got)
		}
	})
}

// A crash after a Turn ended but before its inbox sweep leaves what was
// claimed for injection into it claimed. For a pet notification, recovery
// returns it to the queue: the Turn never received it, and a watched Task's
// note may have no inspection item to repeat it. A note that was injected,
// a processed one and other claimed input are left as they are, and running
// recovery again changes nothing. The returned note then settles through
// its own Turn.
func TestRecoverReturnsAPetNoteClaimedForAnEndedTurn(t *testing.T) {
	ctx := context.Background()
	for _, status := range []domain.TurnStatus{domain.TurnSucceeded, domain.TurnFailed, domain.TurnInterrupted, domain.TurnBlocked} {
		t.Run(string(status), func(t *testing.T) {
			f := newPetTaskWakeFixture(t)
			claimed := f.enqueueSeen("claimed", domain.PetWakeTaskStatus, 0, petOrderItem("task:a", "a1"))
			other := f.turn("turn-other", "", domain.TurnRunning, 1)
			f.claimLive(other, claimed)
			injected := f.enqueueSeen("injected", domain.PetWakeTaskStatus, 0, petOrderItem("task:b", "b1"))
			f.claimLive(other, injected)
			f.ackLive(other, true, injected)
			_, owner, _, err := f.db.EnqueueOwnerMessage(ctx, domain.Message{ID: "owner", TaskID: f.task.ID, Role: "user", Sender: "owner", Content: "steer", CreatedAt: f.clock}, "main", nil)
			if err != nil {
				t.Fatal(err)
			}
			f.claimLive(other, owner)
			f.finish(other, status) // the sweep never ran
			f.reconcile()
			if got := f.wakeStatus(claimed.ID); got != PetWorkWakeQueued {
				t.Fatalf("the claimed note settled before recovery: %s", got)
			}
			for round := 1; round <= 2; round++ {
				result, err := f.db.RecoverInterrupted(ctx, f.clock.Add(time.Duration(round)*time.Minute))
				if err != nil {
					t.Fatal(err)
				}
				if want := map[int]int{1: 1, 2: 0}[round]; result.RequeuedInboxItems != want {
					t.Fatalf("recovery %d requeued %d items, want %d", round, result.RequeuedInboxItems, want)
				}
				var attempts int
				var delivered string
				if err := f.db.db.QueryRowContext(ctx, `SELECT recovery_attempts,delivered_turn_id FROM agent_inbox WHERE id=?`, claimed.ID).Scan(&attempts, &delivered); err != nil {
					t.Fatal(err)
				}
				if got := f.inboxStatus(claimed.ID); got != "pending" || attempts != 1 || delivered != "" {
					t.Fatalf("recovery %d: the claimed note is %s (attempts %d, turn %q)", round, got, attempts, delivered)
				}
				if got := f.inboxStatus(injected.ID); got != "delivered_in_turn" {
					t.Fatalf("recovery %d returned the injected note: %s", round, got)
				}
				if got := f.inboxStatus(owner.ID); got != "claimed_in_turn" {
					t.Fatalf("recovery %d touched another kind of claim: %s", round, got)
				}
				var roundStatus string
				if err := f.db.db.QueryRowContext(ctx, `SELECT status FROM task_rounds WHERE id=?`, claimed.RoundID).Scan(&roundStatus); err != nil {
					t.Fatal(err)
				}
				if roundStatus != string(domain.RoundRunning) {
					t.Fatalf("recovery %d closed the note's Round: %s", round, roundStatus)
				}
			}
			f.turn("turn-note", "batch-note", domain.TurnSucceeded, 2, claimed)
			f.reconcile()
			if got := f.wakeStatus(claimed.ID); got != PetWorkWakeAcknowledged {
				t.Fatalf("the returned note did not settle through its own Turn: %s", got)
			}
			if got := f.item("task:a"); got.HandledFingerprint != "a1" {
				t.Fatalf("the returned note did not confirm its version: %+v", got)
			}
		})
	}
}

// A covered wake leaves a waiting or failed pet Task as it was; a queued one
// activates it in the same transaction and reports the change.
func TestPetWorkCoveredWakeLeavesThePetTaskAsItWas(t *testing.T) {
	for _, from := range []domain.TaskStatus{domain.TaskWaitingUser, domain.TaskFailed} {
		t.Run(string(from), func(t *testing.T) {
			f := newPetWakeFixture(t)
			var changes []string
			f.db.SetTaskStatusListener(func(_ context.Context, change TaskStatusChange) {
				changes = append(changes, fmt.Sprintf("%s:%s>%s", change.TaskID, change.From, change.To))
			})
			f.enqueueSeen("first", domain.PetWakeTaskStatus, 0, petOrderItem("task:a", "a1"))
			f.setTaskStatus(from)
			if _, err := f.tryEnqueue("covered", domain.PetWakeAutonomous, 0, petOrderItem("task:a", "a1")); !errors.Is(err, ErrPetWakeCovered) {
				t.Fatalf("covered = %v", err)
			}
			if got := f.taskStatus(); got != from || len(changes) != 0 {
				t.Fatalf("a covered wake moved the Task to %s (%v)", got, changes)
			}
			if _, err := f.tryEnqueue("queued", domain.PetWakeAutonomous, 0, petOrderItem("task:b", "b1")); err != nil {
				t.Fatal(err)
			}
			want := fmt.Sprintf("%s:%s>%s", f.task.ID, from, domain.TaskActive)
			if got := f.taskStatus(); got != domain.TaskActive || len(changes) != 1 || changes[0] != want {
				t.Fatalf("a queued wake: Task %s, changes %v", got, changes)
			}
			for _, closed := range []domain.TaskStatus{domain.TaskCompleted, domain.TaskCancelled, domain.TaskBlocked} {
				f.setTaskStatus(closed)
				before := f.queueShape()
				if _, err := f.tryEnqueue("closed-"+string(closed), domain.PetWakeAutonomous, 0, petOrderItem("task:c", "c1")); err == nil || f.queueShape() != before {
					t.Fatalf("a wake was queued on a %s Task: %v", closed, err)
				}
			}
		})
	}
}
