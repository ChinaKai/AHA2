package app

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

// petWorkPausedInspection runs one inspection in the background and holds
// it at stage ("read": the state is read, nothing is recorded yet;
// "enqueue": the items are recorded and listed, the wake is not queued).
type petWorkPausedInspection struct {
	reached chan struct{}
	resume  chan struct{}
	let     sync.Once
	done    chan error
}

func petWorkPauseInspection(t *testing.T, f *petDeskFixture, stage, device string) *petWorkPausedInspection {
	t.Helper()
	p := &petWorkPausedInspection{reached: make(chan struct{}), resume: make(chan struct{}), done: make(chan error, 1)}
	var once sync.Once
	prev := f.service.petWorkInspectionHook
	f.service.petWorkInspectionHook = func(at string) {
		if at == stage {
			once.Do(func() {
				close(p.reached)
				<-p.resume
			})
		}
		if prev != nil {
			prev(at)
		}
	}
	go func() {
		_, err := f.service.AskOwnerPetBrain(f.ctx, PetBrainContext{DeviceID: device, IdleSeconds: 900})
		p.done <- err
	}()
	t.Cleanup(func() {
		// Let a test that failed early end the inspection before the
		// fixture closes the database.
		p.let.Do(func() { close(p.resume) })
		select {
		case <-p.done:
		case <-time.After(10 * time.Second):
		}
	})
	select {
	case <-p.reached:
	case err := <-p.done:
		p.done <- err
		t.Fatalf("the inspection ended before %s: %v", stage, err)
	case <-time.After(10 * time.Second):
		t.Fatalf("the inspection did not reach %s", stage)
	}
	return p
}

// finish lets the inspection go on and returns its error.
func (p *petWorkPausedInspection) finish(t *testing.T) error {
	t.Helper()
	p.let.Do(func() { close(p.resume) })
	select {
	case err := <-p.done:
		p.done <- err
		return err
	case <-time.After(10 * time.Second):
		t.Fatal("the inspection did not finish")
	}
	return nil
}

// petWorkRealClock lets the service clock run, so stamps taken at different
// moments differ the way they do in production.
func petWorkRealClock(f *petDeskFixture) {
	f.service.now = func() time.Time { return time.Now().UTC() }
}

// petWorkNoteTurn arms the reply of the status note's Turn and returns a
// wait that returns once that Turn has started and the pet is idle again.
// The listener delivers the note in its own goroutine, so idleness alone
// does not prove the note ran.
func petWorkNoteTurn(t *testing.T, f *petDeskFixture, executor *petWorkTestExecutor, reply string, err error) func() {
	t.Helper()
	started, release := make(chan string, 1), make(chan struct{})
	close(release)
	executor.next.Store(&petWorkTestReply{text: reply, err: err, started: started, release: release})
	return func() {
		t.Helper()
		select {
		case <-started:
		case <-time.After(10 * time.Second):
			t.Fatal("the status note did not wake the pet")
		}
		if err != nil {
			waitForTask(t, f.database, petTaskID, domain.TaskFailed)
		}
		waitPetWorkIdle(t, f)
	}
}

// petWorkFailTask changes the followed Task to a new version (it runs
// again and fails) and reports it through the store's status listener, the
// way a real Task ends its Turn.
func petWorkFailTask(t *testing.T, f *petDeskFixture, task domain.Task) {
	t.Helper()
	f.lines(task, stallPatch("deploy", "owner", "blocked", ""))
	for _, step := range [][2]domain.TaskStatus{{domain.TaskWaitingUser, domain.TaskActive}, {domain.TaskActive, domain.TaskFailed}} {
		if err := f.database.UpdateTaskStatus(f.ctx, task.ID, step[0], step[1], timeString(f.service.now().UTC()), ""); err != nil {
			t.Fatal(err)
		}
	}
}

// An inspection reads the followed Task at V1 and is slow to finish its
// read. Meanwhile the Task changes, the real status listener reads V2, and
// V2's wake runs to its end: it confirms V2 or, failing, backs V2 off.
// When the slow inspection records what it read, it must neither roll the
// item back to V1 nor clear V2's confirmation or backoff, and it must not
// wake the pet again for the version it read first.
func TestPetWorkSlowInspectionDoesNotOverrideALaterStatusNote(t *testing.T) {
	for _, v2Fails := range []bool{false, true} {
		t.Run(fmt.Sprintf("v2-fails=%t", v2Fails), func(t *testing.T) {
			f, executor := newPetWorkPollFixture(t)
			petWorkRealClock(f)
			task := petWorkWatchedTask(t, f, "watched")
			key := "task:" + task.ID
			petWorkWake(t, f, executor, "v1", "Asked the Owner.")
			v1 := petWorkItem(t, f, key)
			if v1.HandledFingerprint != v1.Fingerprint {
				t.Fatalf("V1 setup: %+v", v1)
			}
			f.service.StartPetTaskNotifications()
			f.card(task.ID, "Waiting for a choice", nil, []string{"A, B or C?"}, f.now)
			slow := petWorkPauseInspection(t, f, "read", "slow")
			before := f.turnCount(t)
			var failure error
			if v2Fails {
				failure = errors.New("executor failed")
			}
			noteDone := petWorkNoteTurn(t, f, executor, "Saw the failed deploy.", failure)
			petWorkFailTask(t, f, task)
			noteDone()
			v2 := petWorkItem(t, f, key)
			if f.turnCount(t) != before+1 || v2.Fingerprint == v1.Fingerprint || (v2.HandledFingerprint == v2.Fingerprint) == v2Fails || (v2.Failures == 1) != v2Fails {
				t.Fatalf("V2 setup: turns %d -> %d, %+v (V1 %s)", before, f.turnCount(t), v2, v1.Fingerprint)
			}
			err := slow.finish(t)
			if err != nil || f.petBrainRunsFor("slow") != 0 {
				t.Fatalf("the slow inspection: %v", err)
			}
			waitPetWorkIdle(t, f)
			if got := f.turnCount(t); got != before+1 {
				t.Fatalf("the slow inspection woke the pet for the version it read first (%d -> %d)", before, got)
			}
			got := petWorkItem(t, f, key)
			if got.Fingerprint != v2.Fingerprint || !got.ChangedAt.Equal(v2.ChangedAt) || !got.AbsentSince.IsZero() ||
				got.HandledFingerprint != v2.HandledFingerprint || got.HandledTurnID != v2.HandledTurnID ||
				got.Failures != v2.Failures || !got.RetryAt.Equal(v2.RetryAt) {
				t.Fatalf("the slow inspection rolled V2 back: %+v -> %+v", v2, got)
			}
			if !v2Fails {
				petWorkSilent(t, f, "after-the-slow-inspection")
			}
		})
	}
}

// An inspection lists V1 and, before its wake is queued, the Task changes:
// the real status listener reads V2 and V2's wake is confirmed first. The
// inspection's V1 wake, queued last and stamped later, carries its read's
// place in the order: it neither rolls the item back nor replaces V2's
// confirmation, and the next poll is silent.
func TestPetWorkInspectionWakeQueuedAfterANewerNote(t *testing.T) {
	f, executor := newPetWorkPollFixture(t)
	petWorkRealClock(f)
	task := petWorkWatchedTask(t, f, "watched")
	key := "task:" + task.ID
	f.service.StartPetTaskNotifications()
	slow := petWorkPauseInspection(t, f, "enqueue", "slow")
	v1 := petWorkItem(t, f, key)
	if v1.Fingerprint == "" || v1.HandledFingerprint != "" {
		t.Fatalf("V1 setup: %+v", v1)
	}
	noteDone := petWorkNoteTurn(t, f, executor, "Saw the failed deploy.", nil)
	petWorkFailTask(t, f, task)
	noteDone()
	v2 := petWorkItem(t, f, key)
	if v2.Fingerprint == v1.Fingerprint || v2.HandledFingerprint != v2.Fingerprint {
		t.Fatalf("V2 setup: %+v (V1 %s)", v2, v1.Fingerprint)
	}
	executor.next.Store(&petWorkTestReply{text: "Looked at the older list."})
	if err := slow.finish(t); err != nil {
		t.Fatalf("the inspection's wake: %v", err)
	}
	waitPetWorkIdle(t, f)
	if got := petWorkItem(t, f, key); got.Fingerprint != v2.Fingerprint || got.HandledFingerprint != v2.Fingerprint || got.HandledTurnID != v2.HandledTurnID {
		t.Fatalf("the V1 wake queued last replaced V2: %+v -> %+v", v2, got)
	}
	petWorkSilent(t, f, "after-both-wakes")
}

// While an inspection wake about V1 runs, a status note about V2 is queued
// and claimed for live injection into that Turn. Claimed is not received:
// until the backend confirms the injection (and after it rolls it back,
// whether the pet asked before or after the rollback) the Turn may not
// defer V2, and V2's own Turn decides (here it fails and backs V2 off).
// Once the injection is confirmed, the Turn may defer V2.
func TestPetWorkRecheckOfALiveInjectedNote(t *testing.T) {
	for _, outcome := range []string{"claimed", "recheck-then-rolled-back", "rolled-back", "delivered"} {
		t.Run(outcome, func(t *testing.T) {
			f, executor := newPetWorkPollFixture(t)
			advance := petWorkClock(f)
			task := petWorkWatchedTask(t, f, "watched")
			key := "task:" + task.ID
			release := make(chan struct{})
			turnID := petWorkHeldWake(t, f, executor, "v1", "Looked at V1.", release)
			v1 := petWorkItem(t, f, key)
			advance(time.Minute)
			f.lines(task, stallPatch("deploy", "owner", "blocked", ""))
			f.service.deliverPetTaskStatusMessage(task.ID, f.service.petTaskStatusWake(f.ctx, task.ID, "[任务动态] watched blocked"), false)
			petTask, err := f.database.Task(f.ctx, petTaskID)
			if err != nil {
				t.Fatal(err)
			}
			turn, err := f.database.Turn(f.ctx, turnID)
			if err != nil {
				t.Fatal(err)
			}
			live := turnLiveInbox{service: f.service, task: petTask, turn: turn}
			batch, err := live.Claim(f.ctx)
			if err != nil || len(batch.IDs) != 1 || !strings.Contains(batch.Text, "key="+key) {
				t.Fatalf("live claim = %+v, %v", batch, err)
			}
			var recheckErr error
			switch outcome {
			case "recheck-then-rolled-back":
				_, recheckErr = petWorkRecheckTool(f, key)
				err = live.Ack(f.ctx, batch, false)
			case "rolled-back":
				err = live.Ack(f.ctx, batch, false)
			case "delivered":
				err = live.Ack(f.ctx, batch, true)
			}
			if err != nil {
				t.Fatal(err)
			}
			if outcome != "recheck-then-rolled-back" {
				_, recheckErr = petWorkRecheckTool(f, key)
			}
			if outcome == "delivered" {
				if recheckErr != nil {
					t.Fatalf("a recheck of the injected version: %v", recheckErr)
				}
				before := f.turnCount(t)
				close(release)
				waitPetWorkIdle(t, f)
				got := petWorkItem(t, f, key)
				if got.Fingerprint == v1.Fingerprint || got.HandledFingerprint != got.Fingerprint || got.NextCheckSource != store.PetWorkNextCheckAgent || got.HandledTurnID != turnID {
					t.Fatalf("the Turn did not defer the version it received: %+v", got)
				}
				if f.turnCount(t) != before {
					t.Fatal("the injected note woke the pet again")
				}
				petWorkSilent(t, f, "deferred")
				return
			}
			if recheckErr == nil || !strings.Contains(recheckErr.Error(), "changed after this wake listed it") {
				t.Fatalf("a recheck of a version the Turn did not receive = %v", recheckErr)
			}
			executor.next.Store(&petWorkTestReply{text: "NOOP", err: errors.New("executor failed")})
			close(release)
			waitForTask(t, f.database, petTaskID, domain.TaskFailed)
			waitPetWorkIdle(t, f)
			got := petWorkItem(t, f, key)
			if got.Fingerprint == v1.Fingerprint || got.HandledFingerprint != v1.Fingerprint || got.NextCheckSource == store.PetWorkNextCheckAgent || got.Failures != 1 {
				t.Fatalf("V1's Turn decided about V2, or V2's own failure did not back it off: V1 %+v, now %+v", v1, got)
			}
			advance(time.Minute + 6*time.Minute + 2*time.Minute)
			if prompt := petWorkWake(t, f, executor, "v2-retry", "Handled the deploy."); !strings.Contains(prompt, "key="+key) {
				t.Fatalf("V2 was not retried on its own:\n%s", prompt)
			}
			petWorkSilent(t, f, "v2-handled")
		})
	}
}

// The pet defers the item for a week in an old wake; while that wake runs,
// the Owner hands the Task back and reclaims it. The old wake's recheck is
// about the version it read, not about the reclaim it never saw: the one
// look still happens, marked, and then the item is quiet.
func TestPetWorkRecheckInAnOldWakeKeepsTheReclaimLook(t *testing.T) {
	f, task, executor := newPetWorkWakeFixture(t)
	advance := petWorkClock(f)
	key := "task:" + task.ID
	petWorkWake(t, f, executor, "first", "Asked the Owner.")
	advance(3 * time.Hour)
	f.card(task.ID, "Waiting for a choice", nil, []string{"Which option, now?"}, f.now)
	release := make(chan struct{})
	petWorkHeldWake(t, f, executor, "old", "Deferring for a week.", release)
	if _, err := petWorkRecheckTool(f, key); err != nil {
		t.Fatal(err)
	}
	advance(3*time.Hour + 5*time.Minute)
	for _, handedBack := range []bool{true, false} {
		if _, err := f.service.SetPetTaskHandedBack(f.ctx, task.ID, handedBack); err != nil {
			t.Fatalf("handed back=%t: %v", handedBack, err)
		}
	}
	close(release)
	waitPetWorkIdle(t, f)
	if got := petWorkItem(t, f, key); got.NextCheckSource != store.PetWorkNextCheckReclaim {
		t.Fatalf("the old wake's recheck replaced the reclaim's look: %+v", got)
	}
	advance(3*time.Hour + 6*time.Minute)
	if prompt := petWorkWake(t, f, executor, "reclaimed", "Looked once more."); !strings.Contains(prompt, "[恢复跟进后复核]") || !strings.Contains(prompt, "key="+key) {
		t.Fatalf("the reclaim's look was lost to the old wake's recheck:\n%s", prompt)
	}
	petWorkSilent(t, f, "after-the-look")
}
