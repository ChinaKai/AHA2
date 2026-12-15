package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// petWorkWatchedTask is a followed Task the pet created, waiting on a
// choice.
func petWorkWatchedTask(t *testing.T, f *petDeskFixture, name string) domain.Task {
	t.Helper()
	task := f.task(name, domain.TaskWaitingUser, time.Hour)
	f.petCreated(task)
	f.lifecycleTurn(task, "main", domain.TurnSucceeded, f.now)
	f.card(task.ID, "Waiting for a choice", nil, []string{"A or B?"}, f.now)
	if err := f.database.UpsertPetTaskWatch(f.ctx, task.ID, "created", f.now); err != nil {
		t.Fatal(err)
	}
	return task
}

// petWorkHeldWake polls into a wake whose Turn waits until release is
// closed, and returns that Turn's ID.
func petWorkHeldWake(t *testing.T, f *petDeskFixture, executor *petWorkTestExecutor, device, reply string, release chan struct{}) string {
	t.Helper()
	started := make(chan string, 1)
	executor.next.Store(&petWorkTestReply{text: reply, started: started, release: release})
	assertPetWorkPoll(t, f.service, f.ctx, device, false)
	select {
	case turnID := <-started:
		return turnID
	case <-time.After(10 * time.Second):
		t.Fatalf("%s: wake did not start", device)
	}
	return ""
}

func petWorkRecheckTool(f *petDeskFixture, key string) (string, error) {
	return f.service.PetMCPTool(f.ctx, "aha_task_lifecycle", json.RawMessage(fmt.Sprintf(`{"action":"recheck","input":{"item":%q,"minutes":%d}}`, key, petWorkRecheckMaxMinutes)))
}

// A status note written about V1 waits for its delivery while V2 shows up
// and is inspected. Delivering the old note neither rolls the item back
// when it is queued nor replaces V2's confirmation or backoff when its Turn
// succeeds.
func TestPetWorkLateStatusNoteKeepsTheNewerVersion(t *testing.T) {
	for _, v2Fails := range []bool{false, true} {
		t.Run(fmt.Sprintf("v2-fails=%t", v2Fails), func(t *testing.T) {
			f, executor := newPetWorkPollFixture(t)
			advance := petWorkClock(f)
			task := petWorkWatchedTask(t, f, "watched")
			key := "task:" + task.ID
			note := f.service.petTaskStatusWake(f.ctx, task.ID, "[任务动态] watched waiting_user")
			if len(note.wake.Items) != 1 {
				t.Fatalf("the note lists %+v", note.wake.Items)
			}
			v1 := note.wake.Items[0].Fingerprint
			advance(time.Minute)
			f.lines(task, stallPatch("deploy", "owner", "blocked", ""))
			if v2Fails {
				executor.next.Store(&petWorkTestReply{text: "NOOP", err: errors.New("executor failed")})
				assertPetWorkPoll(t, f.service, f.ctx, "v2", false)
				waitForTask(t, f.database, petTaskID, domain.TaskFailed)
				waitPetWorkIdle(t, f)
			} else {
				petWorkWake(t, f, executor, "v2", "Saw the blocked deploy.")
			}
			v2 := petWorkItem(t, f, key)
			if v2.Fingerprint == v1 || (v2.HandledFingerprint == v2.Fingerprint) == v2Fails || (v2.Failures == 1) != v2Fails {
				t.Fatalf("V2 setup: %+v (V1 %s)", v2, v1)
			}
			advance(2 * time.Minute)
			started, release := make(chan string, 1), make(chan struct{})
			executor.next.Store(&petWorkTestReply{text: "Saw the old update.", started: started, release: release})
			f.service.deliverPetTaskStatusMessage(task.ID, note, false)
			select {
			case <-started:
			case <-time.After(10 * time.Second):
				t.Fatal("the late note did not wake the pet")
			}
			if got := petWorkItem(t, f, key); got.Fingerprint != v2.Fingerprint || !got.ChangedAt.Equal(v2.ChangedAt) || got.Failures != v2.Failures || !got.RetryAt.Equal(v2.RetryAt) {
				t.Fatalf("queuing the late V1 note rolled V2 back: %+v -> %+v", v2, got)
			}
			close(release)
			waitPetWorkIdle(t, f)
			got := petWorkItem(t, f, key)
			if got.Fingerprint != v2.Fingerprint || got.HandledFingerprint == v2.Fingerprint && v2Fails || got.Failures != v2.Failures || !got.RetryAt.Equal(v2.RetryAt) {
				t.Fatalf("the late V1 note's Turn changed V2: %+v -> %+v", v2, got)
			}
			if !v2Fails {
				if got.HandledFingerprint != v2.HandledFingerprint || got.HandledTurnID != v2.HandledTurnID {
					t.Fatalf("the late V1 note replaced V2's confirmation: %+v -> %+v", v2, got)
				}
				petWorkSilent(t, f, "after-late-note")
				return
			}
			// V2 waits out its own backoff, then is retried.
			petWorkSilent(t, f, "v2-backing-off")
			advance(time.Minute + 5*time.Minute + 2*time.Minute)
			if prompt := petWorkWake(t, f, executor, "v2-retry", "Handled the deploy."); !strings.Contains(prompt, "key="+key) {
				t.Fatalf("V2 was not retried:\n%s", prompt)
			}
			petWorkSilent(t, f, "v2-handled")
		})
	}
}

// A recheck in a wake defers only an item that wake listed, at the version
// it listed. Another followed Task the pet only knows from the state tool,
// and a version a status note queued for the next round, are refused; the
// next round's version is not confirmed by this one and backs off on its
// own failure.
func TestPetWorkRecheckDefersOnlyWhatTheWakeListed(t *testing.T) {
	f, executor := newPetWorkPollFixture(t)
	advance := petWorkClock(f)
	a := petWorkWatchedTask(t, f, "a")
	b := petWorkWatchedTask(t, f, "b")
	keyA, keyB := "task:"+a.ID, "task:"+b.ID
	if prompt := petWorkWake(t, f, executor, "both", "Asked about both."); !strings.Contains(prompt, "key="+keyA) || !strings.Contains(prompt, "key="+keyB) {
		t.Fatalf("the first wake did not list both:\n%s", prompt)
	}
	confirmedB := petWorkItem(t, f, keyB)
	advance(time.Minute)
	f.card(a.ID, "Waiting for a choice", nil, []string{"A, B or C?"}, f.now)
	release := make(chan struct{})
	petWorkHeldWake(t, f, executor, "a-v2", "Looked at A.", release)
	listedA := petWorkItem(t, f, keyA)
	if _, err := petWorkRecheckTool(f, keyB); err == nil || !strings.Contains(err.Error(), "not listed in this wake") {
		t.Fatalf("a recheck of an unlisted item = %v", err)
	}
	// A changes again; its status note waits for the next round.
	advance(2 * time.Minute)
	f.lines(a, stallPatch("deploy", "owner", "blocked", ""))
	f.service.deliverPetTaskStatusMessage(a.ID, f.service.petTaskStatusWake(f.ctx, a.ID, "[任务动态] a blocked"), false)
	if _, err := petWorkRecheckTool(f, keyA); err == nil || !strings.Contains(err.Error(), "changed after this wake listed it") {
		t.Fatalf("a recheck of a version queued for the next round = %v", err)
	}
	executor.next.Store(&petWorkTestReply{text: "NOOP", err: errors.New("executor failed")})
	close(release)
	waitForTask(t, f.database, petTaskID, domain.TaskFailed)
	waitPetWorkIdle(t, f)
	got := petWorkItem(t, f, keyA)
	if got.Fingerprint == listedA.Fingerprint || got.HandledFingerprint != listedA.Fingerprint || got.NextCheckSource != "" || got.Failures != 1 {
		t.Fatalf("A: the old round confirmed or deferred the next round's version: listed %+v, now %+v", listedA, got)
	}
	if got := petWorkItem(t, f, keyB); got.HandledTurnID != confirmedB.HandledTurnID || got.NextCheckSource != "" {
		t.Fatalf("B was deferred without being listed: %+v", got)
	}
	advance(2*time.Minute + 6*time.Minute)
	if prompt := petWorkWake(t, f, executor, "a-v3-retry", "Handled the deploy."); !strings.Contains(prompt, "key="+keyA) || strings.Contains(prompt, "key="+keyB) {
		t.Fatalf("the next round's version was not retried on its own:\n%s", prompt)
	}
}

// Without a version the pet confirmed, the server cannot tell what a pending
// approval covers: the first sighting wakes the pet once, marked, whether
// it is an inspection or a status note, and the same mark either way. Then
// the item waits for the approval's result.
func TestPetWorkUnconfirmedItemUnderApprovalWakesOnceMarked(t *testing.T) {
	approve := func(t *testing.T, f *petDeskFixture, task domain.Task) {
		t.Helper()
		if err := f.database.CreatePetApproval(f.ctx, domain.PetApproval{
			ID: "approval-" + task.ID, Kind: "owner_decision", Title: "Pick an option", Status: petApprovalPending,
			Payload: fmt.Sprintf(`{"task_id":%q,"line_id":"a"}`, task.ID), CreatedAt: f.now,
		}); err != nil {
			t.Fatal(err)
		}
	}
	mark := petWorkHoldText(false, petWorkHoldApproval)
	t.Run("approval-and-new-line-together", func(t *testing.T) {
		f, executor := newPetWorkPollFixture(t)
		task := petWorkWatchedTask(t, f, "watched")
		approve(t, f, task)
		f.lines(task, stallPatch("b", "owner", "blocked", ""))
		note := f.service.petTaskStatusWake(f.ctx, task.ID, "[任务动态] watched blocked")
		if len(note.wake.Items) != 1 || note.wake.Items[0].Hold != petWorkHoldApproval || !strings.Contains(note.message, mark) {
			t.Fatalf("a status note under the approval is not marked like an inspection: %+v\n%s", note.wake.Items, note.message)
		}
		if prompt := petWorkWake(t, f, executor, "first", "Looked at line B."); !strings.Contains(prompt, "key=task:"+task.ID) || !strings.Contains(prompt, mark) {
			t.Fatalf("the first sighting under an approval did not wake marked:\n%s", prompt)
		}
		petWorkSilent(t, f, "held")
	})
	t.Run("seen-but-unconfirmed", func(t *testing.T) {
		f, executor := newPetWorkPollFixture(t)
		advance := petWorkClock(f)
		task := petWorkWatchedTask(t, f, "watched")
		executor.next.Store(&petWorkTestReply{text: "NOOP", err: errors.New("executor failed")})
		assertPetWorkPoll(t, f.service, f.ctx, "first-fails", false)
		waitForTask(t, f.database, petTaskID, domain.TaskFailed)
		waitPetWorkIdle(t, f)
		advance(time.Minute)
		approve(t, f, task)
		f.lines(task, stallPatch("b", "owner", "blocked", ""))
		if prompt := petWorkWake(t, f, executor, "approval-and-b", "Looked at line B."); !strings.Contains(prompt, mark) {
			t.Fatalf("a new version under an approval, never confirmed before, did not wake marked:\n%s", prompt)
		}
		petWorkSilent(t, f, "held")
	})
	t.Run("failed-own-task", func(t *testing.T) {
		f, executor := newPetWorkPollFixture(t)
		task := petWorkWatchedTask(t, f, "watched")
		for _, step := range [][2]domain.TaskStatus{{domain.TaskWaitingUser, domain.TaskActive}, {domain.TaskActive, domain.TaskFailed}} {
			if err := f.database.UpdateTaskStatus(f.ctx, task.ID, step[0], step[1], timeString(f.now), ""); err != nil {
				t.Fatal(err)
			}
		}
		approve(t, f, task)
		if prompt := petWorkWake(t, f, executor, "failed", "Looked at the failure."); !strings.Contains(prompt, "key=task:"+task.ID) || !strings.Contains(prompt, mark) {
			t.Fatalf("a failed own Task under an approval did not wake marked:\n%s", prompt)
		}
		petWorkSilent(t, f, "held")
	})
}

// A reclaim made while an older wake runs is not settled by that wake: the
// one look still happens, once.
func TestPetWorkReclaimDuringAnOldWakeStillLooks(t *testing.T) {
	f, task, executor := newPetWorkWakeFixture(t)
	advance := petWorkClock(f)
	petWorkWake(t, f, executor, "first", "Asked the Owner.")
	advance(3 * time.Hour)
	f.card(task.ID, "Waiting for a choice", nil, []string{"Which option, now?"}, f.now)
	release := make(chan struct{})
	petWorkHeldWake(t, f, executor, "old", "Looked again.", release)
	advance(3*time.Hour + 5*time.Minute)
	for _, action := range []string{"hand_back", "reclaim"} {
		if _, err := f.service.PetMCPTool(f.ctx, "aha_task_lifecycle", json.RawMessage(fmt.Sprintf(`{"action":%q,"input":{"task_id":%q}}`, action, task.ID))); err != nil {
			t.Fatalf("%s: %v", action, err)
		}
	}
	close(release)
	waitPetWorkIdle(t, f)
	advance(3*time.Hour + 6*time.Minute)
	if prompt := petWorkWake(t, f, executor, "reclaimed", "Looked once more."); !strings.Contains(prompt, "[恢复跟进后复核]") || !strings.Contains(prompt, "key=task:"+task.ID) {
		t.Fatalf("the reclaim's look was lost to the older wake:\n%s", prompt)
	}
	petWorkSilent(t, f, "after-the-look")
}
