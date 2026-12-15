package app

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func restartRoundService(t *testing.T, f *petDeskFixture, ex *petWorkTestExecutor) {
	t.Helper()
	petWorkRestartAfterNote(t, f, ex)
	if _, err := f.database.RecoverInterrupted(f.ctx, f.now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	f.service.StartPetTaskNotifications()
	if err := f.service.ResumePending(f.ctx); err != nil {
		t.Fatal(err)
	}
}

func checkRoundSettled(t *testing.T, f *petDeskFixture, taskID string, want domain.TaskStatus, turns int) {
	t.Helper()
	task, err := f.database.Task(f.ctx, taskID)
	if err != nil || task.Status != want {
		t.Fatalf("task=%s want %s: %v", task.Status, want, err)
	}
	if pending, err := f.database.PendingRoundStatuses(f.ctx); err != nil || len(pending) != 0 {
		t.Fatalf("pending=%+v %v", pending, err)
	}
	if n, err := f.database.TaskTurnCount(f.ctx, taskID); err != nil || n != turns {
		t.Fatalf("executions=%d want %d: %v", n, turns, err)
	}
}

// Stop the real submit path after it checks the Task, or after its new
// Round is durable. In either order the newer Round owns the Task.
func TestPetRoundAdmission(t *testing.T) {
	for _, older := range []domain.TurnStatus{domain.TurnSucceeded, domain.TurnFailed} {
		for _, fail := range []bool{true, false} {
			for _, before := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s/fail=%t/before=%t", older, fail, before), func(t *testing.T) {
					f, ex, old := watchedRoundFixture(t, older)
					restore := blockRoundStatusWrite(t, f, "watch")
					f.service.settleRound(f.ctx, old.TaskID, old.RoundID)
					restore()
					gate := petWorkHoldStage(t, f, "input-admitted", 1)
					type submission struct {
						turn domain.Turn
						err  error
					}
					done := make(chan submission, 1)
					go func() {
						next, err := f.service.SubmitMessage(f.ctx, old.TaskID, "new input")
						done <- submission{next, err}
					}()
					gate.wait(t, 0)
					finishOld := func() {
						if before || older == domain.TurnFailed {
							wait := petWorkNoteTurn(t, f, ex, "Read the first outcome.", nil)
							f.service.settleRound(f.ctx, old.TaskID, old.RoundID)
							wait()
						} else {
							f.service.settleRound(f.ctx, old.TaskID, old.RoundID)
						}
					}
					if before {
						finishOld()
					}
					started, release := make(chan string, 1), make(chan struct{})
					defer func() {
						select {
						case <-release:
						default:
							close(release)
						}
					}()
					reply := &petWorkTestReply{started: started, release: release, text: "new success"}
					want, detail := domain.TaskWaitingUser, "new success"
					if fail {
						reply.err = errors.New("new failure")
						want, detail = domain.TaskFailed, "new failure"
					}
					ex.next.Store(reply)
					gate.let(0)
					next := <-done
					if next.err != nil || next.turn.RoundID == old.RoundID {
						t.Fatalf("new input: %v", next.err)
					}
					if id := petWorkStarted(t, started, "new Turn"); id != next.turn.ID {
						t.Fatal(id)
					}
					if !before {
						finishOld()
					}
					if task, err := f.database.Task(f.ctx, old.TaskID); err != nil || task.Status != domain.TaskActive {
						t.Errorf("after admission task=%s err=%v", task.Status, err)
					}
					wait := petWorkNoteTurn(t, f, ex, "Read the new outcome.", nil)
					close(release)
					waitForTurnTerminal(t, f.database, next.turn.ID)
					waitTaskNote(t, f, next.turn.ID)
					if watch, err := f.database.PetTaskWatch(f.ctx, old.TaskID); err != nil || watch.LastNotifiedTurnID != next.turn.ID {
						t.Fatalf("missing new notification: %+v %v", watch, err)
					}
					wait()
					restartRoundService(t, f, ex)
					checkRoundSettled(t, f, old.TaskID, want, 2)
					if petWorkPromptsWith(ex, "turn_id="+next.turn.ID, detail) != 1 {
						t.Error("new outcome lost or repeated")
					}
					if older == domain.TurnFailed && petWorkPromptsWith(ex, "turn_id="+old.ID, "original deploy failed") != 1 {
						t.Error("old failure lost or repeated")
					}
				})
			}
		}
	}
}

func TestPetRoundOwnerReopenedBeforeRetry(t *testing.T) {
	f, ex, turn := watchedRoundFixture(t, domain.TurnFailed)
	restore := blockRoundStatusWrite(t, f, "event")
	f.service.settleRound(f.ctx, turn.TaskID, turn.RoundID)
	restore()
	if _, err := f.service.SetPetTaskWatchIgnored(f.ctx, turn.TaskID, true); err != nil {
		t.Fatal(err)
	}
	if err := f.service.CompleteTask(f.ctx, turn.TaskID); err != nil {
		t.Fatal(err)
	}
	if err := f.service.ReopenTask(f.ctx, turn.TaskID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.FollowPetTask(f.ctx, turn.TaskID); err != nil {
		t.Fatal(err)
	}
	wait := petWorkNoteTurn(t, f, ex, "Read original failure.", nil)
	restartRoundService(t, f, ex)
	f.service.settleRound(f.ctx, turn.TaskID, turn.RoundID)
	wait()
	checkRoundSettled(t, f, turn.TaskID, domain.TaskWaitingUser, 1)
	restartRoundService(t, f, ex)
	checkRoundSettled(t, f, turn.TaskID, domain.TaskWaitingUser, 1)
	if petWorkPromptsWith(ex, "turn_id="+turn.ID, "original deploy failed") != 1 || petWorkPromptsWith(ex, "original deploy failed", "key=task:"+turn.TaskID) > 0 {
		t.Fatal("failure lost, duplicated or attached to reopened work")
	}
}

func fireRoundRetry(t *testing.T, f *petDeskFixture) {
	t.Helper()
	f.service.mu.Lock()
	defer f.service.mu.Unlock()
	if f.service.roundRetry == nil {
		t.Fatal("no retry armed")
	}
	f.service.roundRetry.Reset(0)
}

func TestPetRoundFirstCloseFault(t *testing.T) {
	for _, status := range []domain.TurnStatus{domain.TurnSucceeded, domain.TurnFailed} {
		for _, restart := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/restart=%t", status, restart), func(t *testing.T) {
				f, ex, turn := watchedRoundFixture(t, status)
				db := petWorkRaw(t, f)
				if _, err := db.Exec(`CREATE TRIGGER fail_first BEFORE UPDATE OF pending_task_status ON task_rounds
 WHEN OLD.id='original-round' AND OLD.pending_task_status='' AND NEW.pending_task_status<>''
 BEGIN SELECT RAISE(ABORT,'injected first close'); END`); err != nil {
					t.Fatal(err)
				}
				f.service.settleRound(f.ctx, turn.TaskID, turn.RoundID)
				if restart {
					restartRoundService(t, f, ex)
				} else {
					f.service.resumeRoundStatuses(f.ctx)
				}
				if got := f.mustRound(t, turn.RoundID); got.Status != domain.RoundRunning {
					t.Fatalf("changed terminal outcome during fault: %s", got.Status)
				}
				if task, err := f.database.Task(f.ctx, turn.TaskID); err != nil || task.Status != domain.TaskActive {
					t.Fatalf("partial update: %s %v", task.Status, err)
				}
				if _, err := db.Exec("DROP TRIGGER fail_first"); err != nil {
					t.Fatal(err)
				}
				db.Close()
				wait := petWorkNoteTurn(t, f, ex, "Noted.", nil)
				fireRoundRetry(t, f)
				wait()
				restartRoundService(t, f, ex)
				want, outcome, detail := domain.TaskWaitingUser, domain.RoundCompleted, "original deploy done"
				if status == domain.TurnFailed {
					want, outcome, detail = domain.TaskFailed, domain.RoundFailed, "original deploy failed"
				}
				checkRoundSettled(t, f, turn.TaskID, want, 1)
				if f.mustRound(t, turn.RoundID).Status != outcome || petWorkPromptsWith(ex, "turn_id="+turn.ID, detail) != 1 {
					t.Fatal("wrong recovered outcome")
				}
			})
		}
	}
}

func TestPetRoundShutdownDuringRetry(t *testing.T) {
	for _, stage := range []string{"round-before-write", "status-deliver"} {
		t.Run(stage, func(t *testing.T) {
			f, ex, turn := watchedRoundFixture(t, domain.TurnFailed)
			restore := blockRoundStatusWrite(t, f, "watch")
			f.service.settleRound(f.ctx, turn.TaskID, turn.RoundID)
			restore()
			gate := petWorkHoldStage(t, f, stage, 1)
			fireRoundRetry(t, f)
			gate.wait(t, 0)
			stopped := make(chan error, 1)
			go func() { stopped <- f.service.Shutdown(f.ctx) }()
			deadline := time.Now().Add(10 * time.Second)
			for !f.service.runCanceled() {
				if time.Now().After(deadline) {
					t.Fatal("shutdown stuck")
				}
				time.Sleep(time.Millisecond)
			}
			gate.let(0)
			select {
			case err := <-stopped:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("shutdown deadlock")
			}
			wait := petWorkNoteTurn(t, f, ex, "Noted.", nil)
			restartRoundService(t, f, ex)
			watch, err := f.database.PetTaskWatch(f.ctx, turn.TaskID)
			if err != nil || watch.LastNotifiedTurnID != turn.ID {
				t.Fatalf("watch not updated: %+v %v", watch, err)
			}
			var count int
			if err := petWorkRaw(t, f).QueryRow("SELECT COUNT(*) FROM pet_work_events WHERE item_key=?", "task:"+turn.TaskID).Scan(&count); err != nil || count != 1 {
				t.Fatalf("events=%d %v", count, err)
			}
			wait()
			restartRoundService(t, f, ex)
			checkRoundSettled(t, f, turn.TaskID, domain.TaskFailed, 1)
			if petWorkPromptsWith(ex, "turn_id="+turn.ID, "original deploy failed") != 1 {
				t.Fatal("wrong failure count")
			}
		})
	}
}

type roundCancelExecutor struct {
	*petWorkTestExecutor
	started, cancelling, release chan struct{}
}

func (e *roundCancelExecutor) Execute(ctx context.Context, req ExecutionRequest, emit func(ExecutionEvent)) (ExecutionResult, error) {
	if req.Turn.TaskID == petTaskID {
		return e.petWorkTestExecutor.Execute(ctx, req, emit)
	}
	close(e.started)
	<-ctx.Done()
	close(e.cancelling)
	<-e.release
	return ExecutionResult{}, ctx.Err()
}

func TestPetRoundLiveInterruptReportsTerminalTurn(t *testing.T) {
	f, ex := newPetWorkPollFixture(t)
	task := petWorkWatchedTask(t, f, "live")
	blocking := &roundCancelExecutor{ex, make(chan struct{}), make(chan struct{}), make(chan struct{})}
	f.service.executor = blocking
	f.service.StartPetTaskNotifications()
	turn, err := f.service.SubmitMessage(f.ctx, task.ID, "start")
	if err != nil {
		t.Fatal(err)
	}
	<-blocking.started
	wait := petWorkNoteTurn(t, f, ex, "Noted.", nil)
	err = f.service.InterruptRound(f.ctx, turn.RoundID)
	<-blocking.cancelling
	watch, readErr := f.database.PetTaskWatch(f.ctx, task.ID)
	close(blocking.release)
	if err != nil || readErr != nil || watch.LastNotifiedTurnID == turn.ID {
		t.Errorf("accepted before final outcome: watch=%+v err=%v/%v", watch, err, readErr)
	}
	wait()
	if petWorkPromptsWith(ex, "turn_id="+turn.ID, "interrupted") != 1 || petWorkPromptsWith(ex, "turn_id="+turn.ID, "最后 Turn：running") != 0 {
		t.Fatal("notification did not report interruption")
	}
}

// A rollback after consuming the notification receipt must restore it.
// Two deliveries may be prepared, but only one can publish an inbox row.
func TestPetRoundNotificationRollback(t *testing.T) {
	f, ex, turn := watchedRoundFixture(t, domain.TurnFailed)
	db := petWorkRaw(t, f)
	before := f.turnCount(t)
	if _, err := db.Exec(`CREATE TRIGGER reject_note BEFORE INSERT ON agent_inbox
    WHEN NEW.source_kind='pet_wake'
    BEGIN SELECT RAISE(ROLLBACK,'injected notification rollback'); END`); err != nil {
		t.Fatal(err)
	}
	exit := petWorkHoldStage(t, f, "status-exit", 5)
	gate := petWorkHoldStage(t, f, "status-deliver", 5)
	for i := range 3 {
		gate.let(i)
	}
	f.service.settleRound(f.ctx, turn.TaskID, turn.RoundID)
	exit.wait(t, 0)
	exit.let(0)
	var seq int64
	if err := db.QueryRow("SELECT event_seq FROM pet_work_events WHERE item_key=?", "task:"+turn.TaskID).Scan(&seq); err != nil || seq < 1 {
		t.Fatalf("event=%d %v", seq, err)
	}
	for i := 1; i <= 2; i++ {
		if pending, err := f.database.PendingRoundStatuses(f.ctx); err != nil || len(pending) != 1 || pending[0].ID != turn.RoundID {
			t.Fatalf("lost notification: %+v %v", pending, err)
		}
		if f.turnCount(t) != before {
			t.Fatal("rolled back enqueue executed")
		}
		f.service.resumeRoundStatuses(f.ctx)
		exit.wait(t, i)
		exit.let(i)
	}
	if _, err := db.Exec("DROP TRIGGER reject_note"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	wait := petWorkNoteTurn(t, f, ex, "Read once.", nil)

	f.service.resumeRoundStatuses(f.ctx)
	gate.wait(t, 3)
	f.service.resumeRoundStatuses(f.ctx)
	gate.wait(t, 4)
	gate.let(4)
	gate.let(3)
	wait()
	exit.wait(t, 3)
	exit.let(3)
	exit.wait(t, 4)
	exit.let(4)
	restartRoundService(t, f, ex)
	checkRoundSettled(t, f, turn.TaskID, domain.TaskFailed, 1)
	var after int64
	if err := petWorkRaw(t, f).QueryRow("SELECT event_seq FROM pet_work_events WHERE item_key=?", "task:"+turn.TaskID).Scan(&after); err != nil || after != seq {
		t.Fatalf("event rewritten: %d -> %d %v", seq, after, err)
	}
	if f.turnCount(t) != before+1 || petWorkPromptsWith(ex, "turn_id="+turn.ID, "original deploy failed") != 1 {
		t.Fatal("lost or duplicated notification")
	}
}

// Neither task activation nor publication of a Round survives a rejected
// inbox insert. A retry of the same input starts a single execution.
func TestPetRoundAdmissionRollback(t *testing.T) {
	f, ex := newPetWorkPollFixture(t)
	task := petWorkWatchedTask(t, f, "rollback")
	db := petWorkRaw(t, f)
	if _, err := db.Exec(`CREATE TRIGGER reject_input BEFORE INSERT ON agent_inbox
    WHEN NEW.task_id='rollback'
    BEGIN SELECT RAISE(ABORT,'injected admission rollback'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.SubmitMessage(f.ctx, task.ID, "retry me"); err == nil {
		t.Fatal("expected rollback")
	}
	var count int
	if err := db.QueryRow("SELECT COUNT(*) FROM task_rounds WHERE task_id=?", task.ID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("partial Round: %d %v", count, err)
	}
	checkRoundSettled(t, f, task.ID, domain.TaskWaitingUser, 1)
	if _, err := db.Exec("DROP TRIGGER reject_input"); err != nil {
		t.Fatal(err)
	}
	ex.next.Store(&petWorkTestReply{text: "success"})
	next, err := f.service.SubmitMessage(f.ctx, task.ID, "retry me")
	if err != nil {
		t.Fatal(err)
	}
	waitForTurn(t, f.database, next.ID, domain.TurnSucceeded)
	waitForTask(t, f.database, task.ID, domain.TaskWaitingUser)
	checkRoundSettled(t, f, task.ID, domain.TaskWaitingUser, 2)
}

// Use the ordinary five-second retry without a manual sweep, shortening
// the timer or requesting settlement a second time.
func TestPetRoundFirstCloseLiveTimer(t *testing.T) {
	f, ex := newPetWorkPollFixture(t)
	task := petWorkWatchedTask(t, f, "timer")
	db := petWorkRaw(t, f)
	if _, err := db.Exec(`CREATE TRIGGER reject_close BEFORE UPDATE OF pending_task_status ON task_rounds
    WHEN OLD.task_id='timer' AND OLD.status='running'
    BEGIN SELECT RAISE(ROLLBACK,'injected close rollback'); END`); err != nil {
		t.Fatal(err)
	}
	f.service.StartPetTaskNotifications()
	before := f.turnCount(t)
	turn := petWorkRunAndFail(t, f, ex, task)
	waitFailedClose(t, f, turn)
	if got := f.mustRound(t, turn.RoundID); got.Status != domain.RoundRunning {
		t.Fatalf("close was not rolled back: %s", got.Status)
	}
	if got, err := f.database.Turn(f.ctx, turn.ID); err != nil || got.Status != domain.TurnFailed {
		t.Fatalf("original outcome=%s %v", got.Status, err)
	}
	wait := petWorkNoteTurn(t, f, ex, "Read the original failure.", nil)
	if _, err := db.Exec("DROP TRIGGER reject_close"); err != nil {
		t.Fatal(err)
	}
	wait()
	restartRoundService(t, f, ex)
	checkRoundSettled(t, f, task.ID, domain.TaskFailed, 2)
	if f.turnCount(t) != before+1 || petWorkPromptsWith(ex, "turn_id="+turn.ID, "deploy exploded") != 1 {
		t.Fatal("wrong original failure after timer recovery")
	}
}
