package app

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// petWorkStageHold holds the first calls of one hook stage, each until its
// own let.
type petWorkStageHold struct {
	mu      sync.Mutex
	calls   int
	reached []chan struct{}
	open    []chan struct{}
	opened  []sync.Once
}

func petWorkHoldStage(t *testing.T, f *petDeskFixture, stage string, n int) *petWorkStageHold {
	t.Helper()
	h := &petWorkStageHold{opened: make([]sync.Once, n)}
	for i := 0; i < n; i++ {
		h.reached = append(h.reached, make(chan struct{}))
		h.open = append(h.open, make(chan struct{}))
	}
	prev := f.service.petWorkInspectionHook
	f.service.petWorkInspectionHook = func(at string) {
		if at == stage {
			h.mu.Lock()
			i := h.calls
			h.calls++
			h.mu.Unlock()
			if i < n {
				close(h.reached[i])
				<-h.open[i]
			}
		}
		if prev != nil {
			prev(at)
		}
	}
	t.Cleanup(func() {
		for i := range h.open {
			h.let(i)
		}
	})
	return h
}

func (h *petWorkStageHold) wait(t *testing.T, i int) {
	t.Helper()
	select {
	case <-h.reached[i]:
	case <-time.After(10 * time.Second):
		t.Fatalf("call %d did not reach the hold", i)
	}
}

func (h *petWorkStageHold) let(i int) { h.opened[i].Do(func() { close(h.open[i]) }) }

// petWorkRunAndFail runs one Turn of the followed Task through the service,
// which fails; the Task becomes failed and the status listener gets the
// change. It returns the failed Turn.
func petWorkRunAndFail(t *testing.T, f *petDeskFixture, executor *petWorkTestExecutor, task domain.Task) domain.Turn {
	t.Helper()
	executor.next.Store(&petWorkTestReply{err: errors.New("deploy exploded: exit status 3")})
	turn, err := f.service.SubmitMessage(f.ctx, task.ID, "Deploy it")
	if err != nil {
		t.Fatal(err)
	}
	return turn
}

// petWorkPromptsWith counts the Turn prompts that contain every part.
func petWorkPromptsWith(executor *petWorkTestExecutor, parts ...string) int {
	prompts, _ := executor.requestHistory()
	count := 0
	for _, prompt := range prompts {
		all := true
		for _, part := range parts {
			all = all && strings.Contains(prompt, part)
		}
		if all {
			count++
		}
	}
	return count
}

// A followed Task really runs and fails, and the Owner reopens it while the
// status listener is still writing the failure note. Whichever comes first,
// the reopen or the note's read of the Task, the pet is told about the
// failure with its Turn and error, the failure note confirms nothing of the
// reopened state, and the reopened state is still shown by its own note.
//
// The listener runs in the failed Turn's settlement, so while it waits the
// pet's own Turns cannot settle either; each order waits for the pet only
// where production would.
//
// reopen-before-the-note-reads (1125's M1): the failure listener has read
// the change and the failed Turn; the reopen and its note run, and the
// failure note reads the reopened Task.
// reopen-note-waits: the reopen's note waits while the failure note reads
// the reopened Task and runs first.
// reopen-after-the-note-reads: the failure note read the failed Task and
// waits to be delivered while the reopen and its note run.
func TestPetWorkFailureNoteOutlivesAReopen(t *testing.T) {
	const failedText, reopenedText = "状态变为 failed", "状态变为 waiting_user"
	for _, order := range []string{"reopen-before-the-note-reads", "reopen-note-waits", "reopen-after-the-note-reads"} {
		t.Run(order, func(t *testing.T) {
			f, executor := newPetWorkPollFixture(t)
			advance := petWorkClock(f)
			task := petWorkWatchedTask(t, f, "watched")
			key := "task:" + task.ID
			petWorkWake(t, f, executor, "v1", "Asked the Owner.")
			v1 := petWorkItem(t, f, key)
			advance(time.Minute)
			stage, holds := "status-note", 1
			switch order {
			case "reopen-note-waits":
				holds = 2
			case "reopen-after-the-note-reads":
				stage = "status-deliver"
			}
			hold := petWorkHoldStage(t, f, stage, holds)
			f.service.StartPetTaskNotifications()
			failed := petWorkRunAndFail(t, f, executor, task)
			hold.wait(t, 0)
			if latest, err := f.database.LatestTurnForAgent(f.ctx, task.ID, "main"); err != nil || latest.ID != failed.ID || latest.Status != domain.TurnFailed {
				t.Fatalf("the failed Turn: %+v err=%v", latest, err)
			}
			failureShown := func() {
				t.Helper()
				if petWorkPromptsWith(executor, failedText, "turn_id="+failed.ID, "deploy exploded") != 1 {
					prompts, _ := executor.requestHistory()
					t.Fatalf("the pet was not told once about the failure of %s; last prompt:\n%s", failed.ID, prompts[len(prompts)-1])
				}
			}
			reopenedShown := func() {
				t.Helper()
				if petWorkPromptsWith(executor, reopenedText, "turn_id="+failed.ID) != 1 {
					t.Fatal("the pet was not told once about the reopen")
				}
			}
			switch order {
			case "reopen-before-the-note-reads":
				// The reopen's note queues and starts; its Turn settles
				// after the failure listener is done.
				started := make(chan string, 1)
				executor.next.Store(&petWorkTestReply{text: "Saw the reopen.", started: started, release: closedPetWorkChan()})
				if err := f.service.ReopenTask(f.ctx, task.ID); err != nil {
					t.Fatal(err)
				}
				petWorkStarted(t, started, "the reopen note")
				failureStarted := make(chan string, 1)
				executor.next.Store(&petWorkTestReply{text: "Looked at the failure.", started: failureStarted, release: closedPetWorkChan()})
				hold.let(0)
				petWorkStarted(t, failureStarted, "the failure note")
				waitPetWorkIdle(t, f)
			case "reopen-note-waits":
				reopenDone := make(chan error, 1)
				go func() { reopenDone <- f.service.ReopenTask(f.ctx, task.ID) }()
				hold.wait(t, 1)
				wait := petWorkNoteTurn(t, f, executor, "Looked at the failure.", nil)
				hold.let(0)
				wait()
				failureShown()
				if got := petWorkItem(t, f, key); got.HandledSeq != v1.HandledSeq {
					t.Fatalf("the failure note confirmed the reopened state: %+v", got)
				}
				wait = petWorkNoteTurn(t, f, executor, "Saw the reopen.", nil)
				hold.let(1)
				wait()
				if err := <-reopenDone; err != nil {
					t.Fatal(err)
				}
			case "reopen-after-the-note-reads":
				wait := petWorkNoteTurn(t, f, executor, "Saw the reopen.", nil)
				if err := f.service.ReopenTask(f.ctx, task.ID); err != nil {
					t.Fatal(err)
				}
				wait()
				reopened := petWorkItem(t, f, key)
				wait = petWorkNoteTurn(t, f, executor, "Looked at the failure.", nil)
				hold.let(0)
				wait()
				if got := petWorkItem(t, f, key); got.Fingerprint != reopened.Fingerprint || got.HandledSeq != reopened.HandledSeq || !got.Confirmed() {
					t.Fatalf("the late failure note changed what is confirmed: %+v -> %+v", reopened, got)
				}
			}
			failureShown()
			reopenedShown()
			if order != "reopen-after-the-note-reads" {
				// The note that reports only the change is still a server
				// wake, settled like any status note; it lists nothing.
				var notes int
				if err := petWorkRaw(t, f).QueryRowContext(f.ctx, `SELECT COUNT(*) FROM pet_work_wakes WHERE wake_kind=? AND items_json='[]' AND status='acknowledged'`,
					domain.PetWakeTaskStatus).Scan(&notes); err != nil || notes != 1 {
					t.Fatalf("the failure note was not settled as a server wake listing nothing: %d %v", notes, err)
				}
			}
			reopened := petWorkItem(t, f, key)
			if !reopened.Confirmed() || reopened.HandledSeq <= v1.HandledSeq {
				t.Fatalf("the reopened state is not confirmed by its own note: %+v", reopened)
			}
			advance(5 * time.Minute)
			petWorkSilent(t, f, "after-both-notes")
		})
	}
}

// petWorkItemState is the item's state in the pet's work state tool.
func petWorkItemState(t *testing.T, f *petDeskFixture, key string) string {
	t.Helper()
	state, err := f.service.PetWorkState(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range state.WorkItems {
		if item.Key == key {
			return item.State
		}
	}
	return ""
}

func closedPetWorkChan() chan struct{} {
	release := make(chan struct{})
	close(release)
	return release
}

func petWorkStarted(t *testing.T, started <-chan string, what string) string {
	t.Helper()
	select {
	case turnID := <-started:
		return turnID
	case <-time.After(10 * time.Second):
		t.Fatalf("%s did not wake the pet", what)
	}
	return ""
}

// The Owner ignores a followed Task, it is cancelled, the Owner follows it
// again and reopens it: it is back at the version the pet confirmed before,
// and the reopen is a real change the note reports with that version. What
// the note's Turn does decides what the inspections do next: after a
// success they stay silent; after a failure they wait out the backoff and
// then retry; after Owner input joined the Turn, or after the note was
// cancelled with the pet switched off, the next inspection shows the
// change.
func TestPetWorkReopenToAConfirmedVersionIsOwedUntilShown(t *testing.T) {
	for _, outcome := range []string{"succeeded", "failed", "mixed", "cancelled"} {
		t.Run(outcome, func(t *testing.T) {
			f, executor := newPetWorkPollFixture(t)
			advance := petWorkClock(f)
			task := petWorkWatchedTask(t, f, "watched")
			key := "task:" + task.ID
			petWorkWake(t, f, executor, "v1", "Asked the Owner.")
			v1 := petWorkItem(t, f, key)
			advance(time.Minute)
			f.service.StartPetTaskNotifications()
			if _, err := f.service.SetPetTaskWatchIgnored(f.ctx, task.ID, true); err != nil {
				t.Fatal(err)
			}
			if err := f.database.UpdateTaskStatus(f.ctx, task.ID, domain.TaskWaitingUser, domain.TaskCancelled, timeString(f.service.now().UTC()), ""); err != nil {
				t.Fatal(err)
			}
			if _, err := f.service.FollowPetTask(f.ctx, task.ID); err != nil {
				t.Fatal(err)
			}
			hold := make(chan struct{})
			t.Cleanup(func() {
				select {
				case <-hold:
				default:
					close(hold)
				}
			})
			reopen := func() {
				t.Helper()
				if err := f.service.ReopenTask(f.ctx, task.ID); err != nil {
					t.Fatal(err)
				}
			}
			switch outcome {
			case "succeeded", "failed":
				var noteErr error
				if outcome == "failed" {
					noteErr = errors.New("model failed")
				}
				wait := petWorkNoteTurn(t, f, executor, "Saw the reopen.", noteErr)
				reopen()
				wait()
			case "mixed", "cancelled":
				// An Owner chat Turn holds the pet, so the note waits in
				// the queue.
				started := make(chan string, 1)
				executor.next.Store(&petWorkTestReply{text: "Chatting.", started: started, release: hold})
				if _, err := f.service.SubmitOwnerWebMessageWithAttachments(f.ctx, petTaskID, "main", "Owner check-in", nil); err != nil {
					t.Fatal(err)
				}
				<-started
				reopen()
				waitPetWorkSeen(t, f, key, v1.SeenSeq)
				assistant, err := f.database.EnsureOwnerAssistant(f.ctx, f.now)
				if err != nil {
					t.Fatal(err)
				}
				if outcome == "mixed" {
					if _, err := f.service.SubmitOwnerWebMessageWithAttachments(f.ctx, petTaskID, "main", "Second Owner message", nil); err != nil {
						t.Fatal(err)
					}
				} else if err := f.database.UpdateOwnerPetSettings(f.ctx, assistant.ID, false, assistant.BrainModelID, assistant.PetActions, f.now); err != nil {
					t.Fatal(err)
				}
				close(hold)
				waitPetWorkIdle(t, f)
				if outcome == "cancelled" {
					if err := f.database.UpdateOwnerPetSettings(f.ctx, assistant.ID, true, assistant.BrainModelID, assistant.PetActions, f.now); err != nil {
						t.Fatal(err)
					}
				}
			}
			noted := petWorkItem(t, f, key)
			if noted.Fingerprint != v1.Fingerprint || noted.SeenSeq <= v1.SeenSeq {
				t.Fatalf("the reopen note did not list the Task back at V1: %+v -> %+v", v1, noted)
			}
			// The stored content still identifies V1. Reopening must not
			// present its archived question as a fresh request.
			state, err := f.service.PetWorkState(f.ctx)
			if err != nil || len(state.OpenTasks) != 1 || state.OpenTasks[0].ID != task.ID ||
				state.OpenTasks[0].OwnerQuestions != 0 || len(state.StuckTasks)+len(state.StalledTasks) != 0 {
				t.Fatalf("reopen revived the old handoff: %+v %v", state.OpenTasks, err)
			}
			advance(3 * time.Minute)
			switch outcome {
			case "succeeded":
				petWorkSilent(t, f, "next")
				advance(10 * time.Minute)
				petWorkSilent(t, f, "later")
			case "failed":
				before := f.turnCount(t)
				_, _ = f.service.AskOwnerPetBrain(f.ctx, PetBrainContext{DeviceID: "during-backoff", IdleSeconds: 900})
				if got := f.turnCount(t); got != before {
					t.Fatalf("the failed change woke the pet during its backoff: %+v", petWorkItem(t, f, key))
				}
				if noted.Failures != 1 || noted.RetryAt.IsZero() {
					t.Fatalf("the failed note did not back the change off: %+v", noted)
				}
				advance(noted.RetryAt.Sub(f.now) + time.Second)
				petWorkWake(t, f, executor, "retry", "Retried.")
				if wakes := petWorkAutonomousWakes(t, f); len(wakes[len(wakes)-1].Items) != 1 || wakes[len(wakes)-1].Items[0].Key != key {
					t.Fatalf("the retry did not show the Task: %+v", wakes[len(wakes)-1])
				}
				advance(noted.RetryAt.Sub(f.now) + 10*time.Minute)
				petWorkSilent(t, f, "after-the-retry")
			default:
				petWorkWake(t, f, executor, "next", "Saw the reopen now.")
				if wakes := petWorkAutonomousWakes(t, f); len(wakes) < 2 || wakes[len(wakes)-1].Items[0].Key != key {
					t.Fatalf("the next inspection did not show the reopened Task: %+v", wakes)
				}
				advance(13 * time.Minute)
				petWorkSilent(t, f, "after-the-inspection")
			}
		})
	}
}

// The Owner ignores a followed Task the pet confirmed, completes it,
// follows it again and reopens it.
// The pet gets the reopen as text only. Recording the goal event in
// the status transaction must not let the note confirm the work item.
// The Task's item is still owed from the reopen on: whatever
// the note's Turn does, the next inspection shows the Task once, and then
// the item is quiet.
func TestPetWorkReopenAfterCompletionIsShownByTheNextInspection(t *testing.T) {
	for _, noteFails := range []bool{false, true} {
		t.Run(fmt.Sprintf("note-fails=%t", noteFails), func(t *testing.T) {
			f, executor := newPetWorkPollFixture(t)
			advance := petWorkClock(f)
			task := petWorkWatchedTask(t, f, "watched")
			key := "task:" + task.ID
			petWorkWake(t, f, executor, "v1", "Asked the Owner.")
			v1 := petWorkItem(t, f, key)
			advance(time.Minute)
			f.service.StartPetTaskNotifications()
			if _, err := f.service.SetPetTaskWatchIgnored(f.ctx, task.ID, true); err != nil {
				t.Fatal(err)
			}
			if err := f.service.CompleteTask(f.ctx, task.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := f.service.FollowPetTask(f.ctx, task.ID); err != nil {
				t.Fatal(err)
			}
			var noteErr error
			if noteFails {
				noteErr = errors.New("model failed")
			}
			wait := petWorkNoteTurn(t, f, executor, "Saw the reopen.", noteErr)
			if err := f.service.ReopenTask(f.ctx, task.ID); err != nil {
				t.Fatal(err)
			}
			wait()
			if petWorkPromptsWith(executor, "状态变为 waiting_user", "turn_id=") != 1 {
				t.Fatal("the reopen note did not reach the pet")
			}
			if got := petWorkItem(t, f, key); got.Fingerprint != v1.Fingerprint || got.HandledSeq != v1.HandledSeq || got.Failures != 0 {
				t.Fatalf("the reopen note was expected to list no item: %+v", got)
			}
			if state := petWorkItemState(t, f, key); state != "pending" {
				t.Fatalf("the work items show the reopened Task as %q", state)
			}
			advance(3 * time.Minute)
			prompt := petWorkWake(t, f, executor, "next", "Looked at the reopened Task.")
			if !strings.Contains(prompt, "key="+key) {
				t.Fatalf("the inspection did not show the reopened Task:\n%s", prompt)
			}
			if state := petWorkItemState(t, f, key); state != "handled" {
				t.Fatalf("after the inspection the work items show the Task as %q", state)
			}
			advance(20 * time.Minute)
			petWorkSilent(t, f, "after-the-inspection")
		})
	}
}

// The pet's wakes for a followed Task fail until the backoff reaches its
// one-hour cap; one minute later the Owner hands the Task back and reclaims
// it. The reclaim owes one look at once, whether the last failure was
// settled before it or after it; after the look the item is quiet. Without
// a reclaim the backoff runs its hour.
func TestPetWorkOwnerReclaimLooksOnceAfterFailures(t *testing.T) {
	for _, order := range []string{"failure-then-reclaim", "reclaim-then-failure", "no-reclaim"} {
		t.Run(order, func(t *testing.T) {
			f, executor := newPetWorkPollFixture(t)
			advance := petWorkClock(f)
			task := petWorkWatchedTask(t, f, "watched")
			key := "task:" + task.ID
			reclaim := func() {
				t.Helper()
				for _, handedBack := range []bool{true, false} {
					if _, err := f.service.SetPetTaskHandedBack(f.ctx, task.ID, handedBack); err != nil {
						t.Fatal(err)
					}
				}
			}
			for i := 1; i <= 5; i++ {
				reply := &petWorkTestReply{err: errors.New("model failed")}
				started, release := make(chan string, 1), make(chan struct{})
				if i == 5 && order == "reclaim-then-failure" {
					reply.started, reply.release = started, release
				}
				executor.next.Store(reply)
				assertPetWorkPoll(t, f.service, f.ctx, fmt.Sprintf("fail-%d", i), false)
				if reply.started != nil {
					<-started
					reclaim()
					close(release)
				}
				waitForTask(t, f.database, petTaskID, domain.TaskFailed)
				waitPetWorkIdle(t, f)
				if i < 5 {
					advance(petWorkItem(t, f, key).RetryAt.Sub(f.now) + time.Second)
				}
			}
			failed := petWorkItem(t, f, key)
			lastFailure := f.service.now()
			if order != "reclaim-then-failure" && (failed.Failures != 5 || failed.RetryAt.Sub(lastFailure) < 59*time.Minute) {
				t.Fatalf("five failures: %+v", failed)
			}
			at := func(d time.Duration) { advance(lastFailure.Add(d).Sub(f.now)) }
			quiet := func(name string) {
				t.Helper()
				before := f.turnCount(t)
				_, _ = f.service.AskOwnerPetBrain(f.ctx, PetBrainContext{DeviceID: name, IdleSeconds: 900})
				if got := f.turnCount(t); got != before {
					t.Fatalf("%s: the pet was woken: %+v", name, petWorkItem(t, f, key))
				}
			}
			at(time.Minute)
			if order == "failure-then-reclaim" {
				reclaim()
			}
			if order == "no-reclaim" {
				quiet("minute-1")
				at(15 * time.Minute)
				quiet("minute-15")
				at(failed.RetryAt.Sub(lastFailure) + time.Second)
				petWorkWake(t, f, executor, "minute-60", "Retried.")
				return
			}
			petWorkWake(t, f, executor, "minute-1", "Looked again after the reclaim.")
			looked := petWorkItem(t, f, key)
			if !looked.Confirmed() || looked.Failures != 0 {
				t.Fatalf("the look did not settle the item: %+v", looked)
			}
			at(15 * time.Minute)
			petWorkSilent(t, f, "minute-15")
			at(61 * time.Minute)
			petWorkSilent(t, f, "minute-61")
		})
	}
}
