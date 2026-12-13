package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/domain"
)

// Tenth review (task-1106): the pet starting a guide draft (aha_start_task,
// app.PetStartTask) sends the Task's original request as a pet message,
// without the first-message key. The guide's way back (onboarding-start, a
// replayed create) must not send it a second time, also while the pet's
// message is saved and its Turn not yet made.

func (f *onboardingCreateFixture) letPetStartTasks() {
	f.t.Helper()
	ctx := context.Background()
	assistant, err := f.database.EnsureOwnerAssistant(ctx, time.Now().UTC())
	if err != nil {
		f.t.Fatal(err)
	}
	// The owner's switch for the pet starting Tasks (what the settings save).
	if err := f.database.UpdateOwnerPetPermissions(ctx, assistant.ID, true, true, false, false, false, false, false, false, time.Now().UTC()); err != nil {
		f.t.Fatal(err)
	}
}

// The pet's start saved its message but could not make the Turn: the guide
// resumes that message instead of sending the request again.
func TestGuideRecheckAfterPetStartQueuedWithoutTurn(t *testing.T) {
	t.Parallel()
	f := newOnboardingCreateFixture(t)
	f.letPetStartTasks()
	taskID, payload := f.manualGuideDraft("Pet started", "op_task_petst01")
	f.faultTurns(true)
	if _, err := f.app.PetStartTask(context.Background(), taskID); err == nil || !strings.Contains(err.Error(), "首条消息提交失败") {
		t.Fatalf("pet start while Turns fail = %v, want its first message saved without a Turn", err)
	}
	f.wantStarted("pet start saved, no Turn", taskID, 1, 0)
	recheck := "/api/v1/tasks/" + taskID + "/onboarding-start"
	// While Turns still fail nothing more is sent.
	f.post(recheck, startBody("op_task_petst01"))
	f.post("/api/v1/tasks", payload)
	f.wantStarted("guide attempts while Turns fail", taskID, 1, 0)
	f.faultTurns(false)
	for _, reply := range concurrently(3, recheck, startBody("op_task_petst01"), f) {
		wantStartState(t, "recheck once Turns work", reply, http.StatusOK, taskStarted)
	}
	wantStartState(t, "replay once Turns work", f.post("/api/v1/tasks", payload), http.StatusOK, taskStarted)
	f.wantStarted("after the guide resumed the pet's message", taskID, 1, 1)
	// A later owner message with the same words is a message of its own.
	f.idle(taskID)
	f.say(taskID, "first request")
	if messages, _ := f.started(taskID); messages != 2 {
		t.Fatalf("owner messages after a later same-words message = %d, want 2", messages)
	}
}

// As task-1108 ran it: the pet's message is saved, its first Turn could not
// be written; the guide's recheck then goes to a second server on the same
// database (and replays on both): the saved message is resumed, not sent
// again. Later owner input is ordinary.
func TestGuideRecheckOnPeerAfterPetStartTurnFailed(t *testing.T) {
	t.Parallel()
	f := newOnboardingCreateFixture(t)
	peer := f.peer()
	f.letPetStartTasks()
	taskID, payload := f.manualGuideDraft("Pet started, peer", "op_task_petpeer")
	f.faultTurns(true)
	if _, err := f.app.PetStartTask(context.Background(), taskID); err == nil || !strings.Contains(err.Error(), "首条消息提交失败") {
		t.Fatalf("pet start while Turns fail = %v, want its first message saved without a Turn", err)
	}
	f.wantStarted("pet start saved, no Turn", taskID, 1, 0)
	recheck := "/api/v1/tasks/" + taskID + "/onboarding-start"
	peer.post(recheck, startBody("op_task_petpeer"))
	f.wantStarted("peer recheck while Turns fail", taskID, 1, 0)
	f.faultTurns(false)
	wantStartState(t, "peer recheck once Turns work", peer.post(recheck, startBody("op_task_petpeer")), http.StatusOK, taskStarted)
	for _, reply := range concurrently(4, "/api/v1/tasks", payload, f, peer) {
		wantStartState(t, "replays on both servers", reply, http.StatusOK, taskStarted)
	}
	f.wantStarted("after the peer resumed the pet's message", taskID, 1, 1)
	f.idle(taskID)
	f.say(taskID, "first request")
	if messages, _ := f.started(taskID); messages != 2 {
		t.Fatalf("owner messages after a later same-words message = %d, want 2", messages)
	}
}

// The pet starts the draft while the guide's rechecks and replays wait on
// its preparation, then all go at once: one message, one Turn.
func TestGuideRecheckRacesPetStart(t *testing.T) {
	t.Parallel()
	f := newOnboardingCreateFixture(t)
	f.letPetStartTasks()
	for round := range 8 {
		op := "op_task_petrace" + string(rune('a'+round))
		taskID, payload := f.manualGuideDraft("Pet race "+op, op)
		held := f.holdPreparation()
		petDone := make(chan error, 1)
		go func() {
			_, err := f.app.PetStartTask(context.Background(), taskID)
			petDone <- err
		}()
		waitFor(t, held.reached, "the pet start's preparation")
		recheck := "/api/v1/tasks/" + taskID + "/onboarding-start"
		var wg sync.WaitGroup
		for index := range 6 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if index%2 == 0 {
					f.post(recheck, startBody(op))
				} else {
					f.post("/api/v1/tasks", payload)
				}
			}()
		}
		held.outcome <- nil
		wg.Wait()
		if err := <-petDone; err != nil {
			t.Fatalf("round %d: pet start: %v", round, err)
		}
		wantStartState(t, "recheck afterwards", f.post(recheck, startBody(op)), http.StatusOK, taskStarted)
		f.wantStarted("pet start with guide attempts at once, round "+op, taskID, 1, 1)
	}
}

// The same race while Turns cannot be written: whichever goes first saves
// the one message and the other sees it; once Turns work, the recheck
// resumes it.
func TestGuideRecheckRacesPetStartWhileTurnsFail(t *testing.T) {
	t.Parallel()
	f := newOnboardingCreateFixture(t)
	f.letPetStartTasks()
	for round := range 8 {
		op := "op_task_petfail" + string(rune('a'+round))
		taskID, _ := f.manualGuideDraft("Pet race failing "+op, op)
		held := f.holdPreparation()
		petDone := make(chan error, 1)
		go func() {
			_, err := f.app.PetStartTask(context.Background(), taskID)
			petDone <- err
		}()
		waitFor(t, held.reached, "the pet start's preparation")
		recheck := "/api/v1/tasks/" + taskID + "/onboarding-start"
		f.faultTurns(true)
		var wg sync.WaitGroup
		for range 4 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				f.post(recheck, startBody(op))
			}()
		}
		held.outcome <- nil
		wg.Wait()
		// The pet's start reports its message failed when it sent one.
		<-petDone
		f.wantStarted("at once while Turns fail, round "+op, taskID, 1, 0)
		f.faultTurns(false)
		wantStartState(t, "recheck once Turns work", f.post(recheck, startBody(op)), http.StatusOK, taskStarted)
		f.wantStarted("resumed, round "+op, taskID, 1, 1)
	}
}

// Eleventh review (task-1106): the pet's start prepared the workspace, then
// could not read whether the Task already has its first Turn or message.
// It sends nothing on a guess and does not say the Task started: the caller
// sees the first message as unknown, the Task stays active with no message
// and no Turn. Once the reads work, the guide's recheck sends the one first
// message (1 message, 1 Turn) and never again; later same-words owner input
// is ordinary.
func TestPetStartUnreadableReadsLeaveFirstMessageUnknown(t *testing.T) {
	t.Parallel()
	for _, table := range []string{"messages", "turns"} {
		t.Run(table, func(t *testing.T) {
			t.Parallel()
			f := newOnboardingCreateFixture(t)
			f.letPetStartTasks()
			op := "op_task_petread" + table[:1]
			taskID, payload := f.manualGuideDraft("Pet start, "+table+" unreadable", op)
			held := f.holdPreparation()
			type outcome struct {
				task domain.Task
				err  error
			}
			done := make(chan outcome, 1)
			go func() {
				task, err := f.app.PetStartTask(context.Background(), taskID)
				done <- outcome{task, err}
			}()
			waitFor(t, held.reached, "the pet start's preparation")
			// Unreadable from the end of preparation on (renamed, as in
			// TestOnboardingTaskStartUnknownThenRecovered).
			f.exec(`ALTER TABLE ` + table + ` RENAME TO ` + table + `_hidden_by_test`)
			held.outcome <- nil
			got := <-done
			f.exec(`ALTER TABLE ` + table + `_hidden_by_test RENAME TO ` + table)
			if got.err == nil || !errors.Is(got.err, app.ErrFirstMessageUnknown) ||
				!strings.Contains(got.err.Error(), "无法确认首条消息") || strings.Contains(got.err.Error(), "提交失败") {
				t.Fatalf("pet start while %s cannot be read = %v, want the first message unknown", table, got.err)
			}
			if got.task.ID != taskID || got.task.Status != domain.TaskActive {
				t.Fatalf("pet start returned %s %s, want the prepared Task", got.task.ID, got.task.Status)
			}
			current, err := f.database.Task(context.Background(), taskID)
			if err != nil || current.Status != domain.TaskActive {
				t.Fatalf("task after the pet start = %s (%v), want active", current.Status, err)
			}
			f.wantStarted("pet start with "+table+" unreadable", taskID, 0, 0)

			recheck := "/api/v1/tasks/" + taskID + "/onboarding-start"
			for _, reply := range concurrently(3, recheck, startBody(op), f) {
				wantStartState(t, "recheck once "+table+" can be read", reply, http.StatusOK, taskStarted)
			}
			wantStartState(t, "recheck again", f.post(recheck, startBody(op)), http.StatusOK, taskStarted)
			wantStartState(t, "replay", f.post("/api/v1/tasks", payload), http.StatusOK, taskStarted)
			f.wantStarted("after the recheck", taskID, 1, 1)
			f.idle(taskID)
			f.say(taskID, "first request")
			if messages, _ := f.started(taskID); messages != 2 {
				t.Fatalf("owner messages after a later same-words message = %d, want 2", messages)
			}
		})
	}
}
