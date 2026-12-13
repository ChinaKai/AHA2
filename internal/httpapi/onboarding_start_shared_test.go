package httpapi

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"
)

// Ninth review (task-1106): the Start action and the guide's way back
// (POST /api/v1/tasks/{id}/onboarding-start, or a replayed create) share the
// one first message of a guide Task, in either order, at once and on two
// servers on one database; and a start whose Turns cannot be read is
// unknown, never "failed". Everything runs over HTTP on a temporary database.

func startBody(op string) map[string]any { return map[string]any{"onboarding_operation_id": op} }

func (f *onboardingCreateFixture) manualGuideDraft(title, op string) (string, map[string]any) {
	f.t.Helper()
	payload := f.taskPayload(title, op)
	payload["start_mode"] = "manual"
	created := f.post("/api/v1/tasks", payload)
	wantStartState(f.t, title+" created", created, http.StatusCreated, taskStartDraft)
	taskID := objectID(created.body, "task")
	f.wantStarted(title+" draft", taskID, 0, 0)
	return taskID, payload
}

// say sends a later owner message; it may be queued behind a running Turn.
func (f *onboardingCreateFixture) say(taskID, content string) {
	f.t.Helper()
	reply := f.post("/api/v1/tasks/"+taskID+"/messages", map[string]any{"content": content})
	if reply.err != nil || (reply.status != http.StatusOK && reply.status != http.StatusAccepted) {
		f.t.Fatalf("message to %s = %d %v (%v)", taskID, reply.status, reply.body, reply.err)
	}
}

// idle waits until the Task's main agent has no running Turn, so the next
// owner message is delivered at once rather than queued behind it.
func (f *onboardingCreateFixture) idle(taskID string) {
	f.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		_, err := f.database.ActiveTurnForAgent(context.Background(), taskID, "main")
		if errors.Is(err, sql.ErrNoRows) {
			return
		}
		if err != nil || time.Now().After(deadline) {
			f.t.Fatalf("task %s still has a running Turn (%v)", taskID, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (f *onboardingCreateFixture) startByHand(label, taskID string) {
	f.t.Helper()
	reply := f.post("/api/v1/tasks/"+taskID+"/start", map[string]any{})
	if reply.err != nil || reply.status != http.StatusOK || reply.body["start_error"] != nil {
		f.t.Fatalf("%s: start = %d %v (%v)", label, reply.status, reply.body, reply.err)
	}
}

func TestGuideFirstMessageSharedWithStartAction(t *testing.T) {
	t.Parallel()
	f := newOnboardingCreateFixture(t)
	peer := f.peer()

	// Start by hand, then the guide's way back (both servers) and a replay.
	taskID, payload := f.manualGuideDraft("Start first", "op_task_shared1")
	recheck := "/api/v1/tasks/" + taskID + "/onboarding-start"
	f.startByHand("start first", taskID)
	f.wantStarted("after start", taskID, 1, 1)
	wantStartState(t, "recheck after start", f.post(recheck, startBody("op_task_shared1")), http.StatusOK, taskStarted)
	wantStartState(t, "peer recheck after start", peer.post(recheck, startBody("op_task_shared1")), http.StatusOK, taskStarted)
	for _, reply := range concurrently(4, recheck, startBody("op_task_shared1"), f, peer) {
		wantStartState(t, "concurrent rechecks after start", reply, http.StatusOK, taskStarted)
	}
	wantStartState(t, "replay after start", peer.post("/api/v1/tasks", payload), http.StatusOK, taskStarted)
	f.wantStarted("after rechecks and replays", taskID, 1, 1)

	// The guide's way back first (a draft is not started by it), then by hand.
	taskID, _ = f.manualGuideDraft("Recheck first", "op_task_shared2")
	recheck = "/api/v1/tasks/" + taskID + "/onboarding-start"
	wantStartState(t, "recheck of a draft", peer.post(recheck, startBody("op_task_shared2")), http.StatusOK, taskStartDraft)
	f.wantStarted("recheck leaves the draft", taskID, 0, 0)
	peer.startByHand("start after recheck", taskID)
	wantStartState(t, "recheck after a later start", f.post(recheck, startBody("op_task_shared2")), http.StatusOK, taskStarted)
	f.wantStarted("recheck then start", taskID, 1, 1)

	// At once: the Start action is held in preparation while rechecks on
	// both servers wait on it, then all go together.
	taskID, payload = f.manualGuideDraft("At once", "op_task_shared3")
	recheck = "/api/v1/tasks/" + taskID + "/onboarding-start"
	held := f.holdPreparation()
	started := make(chan onboardingReply, 1)
	go func() { started <- f.post("/api/v1/tasks/"+taskID+"/start", map[string]any{}) }()
	waitFor(t, held.reached, "the Start action's preparation")
	var wg sync.WaitGroup
	replies := make([]onboardingReply, 6)
	for index := range replies {
		wg.Add(1)
		go func() {
			defer wg.Done()
			server := []*onboardingCreateFixture{f, peer}[index%2]
			if index < 4 {
				replies[index] = server.post(recheck, startBody("op_task_shared3"))
			} else {
				replies[index] = server.post("/api/v1/tasks", payload)
			}
		}()
	}
	held.outcome <- nil
	wg.Wait()
	if reply := <-started; reply.status != http.StatusOK || reply.body["start_error"] != nil {
		t.Fatalf("held start = %d %v (%v)", reply.status, reply.body, reply.err)
	}
	for _, reply := range replies {
		if state := reply.body["start_state"]; reply.err != nil || (state != taskStarted && state != taskStartDraft && state != taskStartPreparing) {
			t.Fatalf("recheck or replay at once = %d %v (%v)", reply.status, reply.body, reply.err)
		}
	}
	f.wantStarted("start with rechecks at once", taskID, 1, 1)
	wantStartState(t, "recheck afterwards", peer.post(recheck, startBody("op_task_shared3")), http.StatusOK, taskStarted)
	f.wantStarted("after everything at once", taskID, 1, 1)

	// Started another way, without the key (a pet starting the draft, or
	// a Start action before this change): the way back sends nothing.
	taskID, payload = f.manualGuideDraft("Started elsewhere", "op_task_shared5")
	if _, err := f.app.StartTask(context.Background(), taskID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.SubmitMessage(context.Background(), taskID, "first request"); err != nil {
		t.Fatal(err)
	}
	wantStartState(t, "recheck of a Task started elsewhere", peer.post("/api/v1/tasks/"+taskID+"/onboarding-start", startBody("op_task_shared5")), http.StatusOK, taskStarted)
	wantStartState(t, "replay of a Task started elsewhere", f.post("/api/v1/tasks", payload), http.StatusOK, taskStarted)
	f.wantStarted("started elsewhere", taskID, 1, 1)
}

// Later owner messages are not deduplicated, even with the first message's
// text; ordinary Tasks start by hand as before and then take more input.
func TestStartActionKeepsLaterMessagesAndOrdinaryTasks(t *testing.T) {
	t.Parallel()
	f := newOnboardingCreateFixture(t)
	taskID, _ := f.manualGuideDraft("Guide then more", "op_task_shared4")
	f.startByHand("guide task", taskID)
	f.say(taskID, "first request")
	wantStartState(t, "recheck after a later message", f.post("/api/v1/tasks/"+taskID+"/onboarding-start", startBody("op_task_shared4")), http.StatusOK, taskStarted)
	if messages, _ := f.started(taskID); messages != 2 {
		t.Fatalf("guide task owner messages = %d, want 2 (first, then the same text again)", messages)
	}

	ordinary := f.taskPayload("Ordinary by hand", "")
	delete(ordinary, "onboarding_operation_id")
	ordinary["start_mode"] = "manual"
	ordinaryID := objectID(f.mustPost("/api/v1/tasks", ordinary, http.StatusCreated), "task")
	f.startByHand("ordinary task", ordinaryID)
	f.wantStarted("ordinary task started", ordinaryID, 1, 1)
	if reply := f.post("/api/v1/tasks/"+ordinaryID+"/start", map[string]any{}); reply.status != http.StatusConflict {
		t.Fatalf("second start = %d %v, want 409", reply.status, reply.body)
	}
	f.say(ordinaryID, "first request")
	if messages, _ := f.started(ordinaryID); messages != 2 {
		t.Fatalf("ordinary task owner messages = %d, want 2", messages)
	}
}

// A guide Task that started (one message, one Turn) answers start_unknown
// while only its Turns cannot be read, whatever its status; once they can,
// the check reads started and sends nothing.
func TestGuideStartTurnReadFailureIsUnknown(t *testing.T) {
	t.Parallel()
	f := newOnboardingCreateFixture(t)
	payload := f.taskPayload("Turns unreadable", "op_task_turnsx1")
	created := f.post("/api/v1/tasks", payload)
	wantStartState(t, "create", created, http.StatusCreated, taskStarted)
	taskID := objectID(created.body, "task")
	f.wantStarted("created", taskID, 1, 1)
	// The first Turn finishes before its table is hidden (a finish that
	// cannot write would leave it running).
	f.idle(taskID)
	recheck := "/api/v1/tasks/" + taskID + "/onboarding-start"

	hide := func() { f.exec(`ALTER TABLE turns RENAME TO turns_hidden_by_test`) }
	show := func() { f.exec(`ALTER TABLE turns_hidden_by_test RENAME TO turns`) }
	for _, status := range []string{"active", "completed", "blocked"} {
		f.exec(`UPDATE tasks SET status='` + status + `' WHERE id='` + taskID + `'`)
		hide()
		unknown := f.post(recheck, startBody("op_task_turnsx1"))
		replay := f.post("/api/v1/tasks", payload)
		show()
		wantStartState(t, status+" recheck while Turns cannot be read", unknown, http.StatusOK, taskStartUnknown)
		wantStartState(t, status+" replay while Turns cannot be read", replay, http.StatusOK, taskStartUnknown)
		wantStartState(t, status+" recheck once readable", f.post(recheck, startBody("op_task_turnsx1")), http.StatusOK, taskStarted)
		f.wantStarted(status+" after recovery", taskID, 1, 1)
	}

	// A later owner message queued while Turns cannot be written: the check
	// tries to deliver it and fails, but the first Turn exists, so the first
	// message started.
	f.exec(`UPDATE tasks SET status='active' WHERE id='` + taskID + `'`)
	f.idle(taskID)
	f.faultTurns(true)
	f.post("/api/v1/tasks/"+taskID+"/messages", map[string]any{"content": "later"})
	scheduleFails := f.post(recheck, startBody("op_task_turnsx1"))
	f.faultTurns(false)
	wantStartState(t, "recheck while a later message cannot be scheduled", scheduleFails, http.StatusOK, taskStarted)
	if messages, turns := f.started(taskID); messages != 2 || turns != 1 {
		t.Fatalf("after the later message = %d messages, %d turns; want 2 and 1", messages, turns)
	}
}
