package app

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

// A real persisted Main result, with no executor left to run. The only
// executor invocation allowed during recovery is the pet's status note.
func watchedRoundFixture(t *testing.T, status domain.TurnStatus) (*petDeskFixture, *petWorkTestExecutor, domain.Turn) {
	t.Helper()
	f, ex := newPetWorkPollFixture(t)
	task := f.task("settlement", domain.TaskActive, time.Hour)
	f.petCreated(task)
	if err := f.database.UpsertPetTaskWatch(f.ctx, task.ID, "created", f.now); err != nil {
		t.Fatal(err)
	}
	msg := domain.Message{ID: "original", TaskID: task.ID, Role: "user", Sender: "owner", Content: "deploy", CreatedAt: f.now}
	round := domain.TaskRound{ID: "original-round", TaskID: task.ID, Status: domain.RoundRunning, InputMessageID: msg.ID, CreatedAt: f.now, StartedAt: f.now}
	turn := domain.Turn{ID: "original-main", TaskID: task.ID, AgentID: "main", Status: status, Attempt: 1, Required: true, InputMessageID: msg.ID, RuntimeConfigSnapshotID: task.RuntimeConfigSnapshotID, QueuedAt: f.now, StartedAt: f.now}
	if status.Terminal() {
		turn.FinishedAt = f.now
	}
	if status == domain.TurnFailed {
		turn.Error = "original deploy failed"
	}
	if status == domain.TurnSucceeded {
		turn.Result = "original deploy done"
	}
	_, turn, err := f.database.CreateMessageRoundAndTurn(f.ctx, msg, round, turn)
	if err != nil {
		t.Fatal(err)
	}
	f.service.StartPetTaskNotifications()
	return f, ex, turn
}

func blockRoundStatusWrite(t *testing.T, f *petDeskFixture, target string) func() {
	t.Helper()
	db := petWorkRaw(t, f)
	op := "INSERT ON pet_work_events"
	if target == "watch" {
		op = "UPDATE OF last_notified_status ON pet_task_watches"
	}
	if _, err := db.Exec("CREATE TRIGGER fail_settle BEFORE " + op + " BEGIN SELECT RAISE(ABORT,'injected watched status failure'); END"); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		if _, err := db.Exec("DROP TRIGGER fail_settle"); err != nil {
			t.Fatal(err)
		}
		db.Close()
	}
}

func TestPetRoundStatusWriteRecovery(t *testing.T) {
	for _, status := range []domain.TurnStatus{domain.TurnSucceeded, domain.TurnFailed, domain.TurnPreparing} {
		for _, target := range []string{"event", "watch"} {
			for _, restart := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/restart=%t", status, target, restart), func(t *testing.T) {
					f, ex, turn := watchedRoundFixture(t, status)
					before := f.turnCount(t)
					restore := blockRoundStatusWrite(t, f, target)
					interrupt := status == domain.TurnPreparing
					if interrupt {
						if err := f.service.InterruptRound(f.ctx, turn.RoundID); err == nil {
							t.Error("interrupt acknowledged despite failed status write")
						}
					} else {
						f.service.settleRound(f.ctx, turn.TaskID, turn.RoundID)
					}
					watch, err := f.database.PetTaskWatch(f.ctx, turn.TaskID)
					if err != nil || watch.LastNotifiedTurnID != "" || f.turnCount(t) != before {
						t.Fatalf("partial notification: %+v %v", watch, err)
					}
					restore()
					if restart {
						petWorkRestartAfterNote(t, f, ex)
						if _, err := f.database.RecoverInterrupted(f.ctx, f.now.Add(time.Minute)); err != nil {
							t.Fatal(err)
						}
						f.service.StartPetTaskNotifications()
					}
					wait := petWorkNoteTurn(t, f, ex, "Noted.", nil)
					if restart {
						if err := f.service.ResumePending(f.ctx); err != nil {
							t.Fatal(err)
						}
					} else {
						var wg sync.WaitGroup
						for range 4 {
							wg.Add(1)
							go func() {
								defer wg.Done()
								if interrupt {
									if err := f.service.InterruptRound(f.ctx, turn.RoundID); err != nil {
										t.Error(err)
									}
								} else {
									f.service.settleRound(f.ctx, turn.TaskID, turn.RoundID)
								}
							}()
						}
						wg.Wait()
					}
					want, roundStatus, detail := domain.TaskWaitingUser, domain.RoundCompleted, "original deploy done"
					if interrupt {
						roundStatus, detail = domain.RoundInterrupted, "interrupted"
					}
					if status == domain.TurnFailed {
						want, roundStatus, detail = domain.TaskFailed, domain.RoundFailed, "original deploy failed"
					}
					task, err := f.database.Task(f.ctx, turn.TaskID)
					round := f.mustRound(t, turn.RoundID)
					if err != nil || task.Status != want || round.Status != roundStatus {
						t.Fatalf("after retry: task=%s round=%s pet turns=%d err=%v", task.Status, round.Status, f.turnCount(t)-before, err)
					}
					wait()
					f.service.settleRound(f.ctx, turn.TaskID, turn.RoundID)
					if err := f.service.ResumePending(f.ctx); err != nil {
						t.Fatal(err)
					}
					if f.turnCount(t) != before+1 || petWorkPromptsWith(ex, "turn_id="+turn.ID, detail) != 1 {
						t.Fatal("expected exactly one original outcome")
					}
					if n, err := f.database.TaskTurnCount(f.ctx, turn.TaskID); err != nil || n != 1 {
						t.Fatalf("replayed original execution: %d %v", n, err)
					}
					messages, err := f.database.ListMessages(f.ctx, petTaskID)
					if err != nil {
						t.Fatal(err)
					}
					var count int
					for _, msg := range messages {
						if strings.Contains(msg.Content, "turn_id="+turn.ID) {
							count++
						}
					}
					if count != 1 {
						t.Fatalf("notifications=%d", count)
					}
				})
			}
		}
	}
}

// A different Round can start while the Task write is unavailable. Retrying
// the old close must not stamp the new Turn as failed or confirm its items.
func TestPetRoundLateFailureDoesNotSettleNextTurn(t *testing.T) {
	f, ex, old := watchedRoundFixture(t, domain.TurnFailed)
	restore := blockRoundStatusWrite(t, f, "event")
	f.service.settleRound(f.ctx, old.TaskID, old.RoundID)
	before := f.turnCount(t)
	release := make(chan struct{})
	defer close(release)
	started := make(chan string, 1)
	ex.next.Store(&petWorkTestReply{started: started, release: release, text: "new result"})
	next, err := f.service.SubmitMessage(f.ctx, old.TaskID, "new input")
	if err != nil {
		t.Fatal(err)
	}
	if id := petWorkStarted(t, started, "new Turn"); id != next.ID || next.RoundID == old.RoundID {
		t.Fatal("expected a new Round")
	}
	wait := petWorkNoteTurn(t, f, ex, "Read the old failure.", nil)
	restore()
	f.service.settleRound(f.ctx, old.TaskID, old.RoundID)
	wait()
	if err := f.service.InterruptRound(f.ctx, old.RoundID); err != nil {
		t.Fatal(err)
	}
	task, err := f.database.Task(f.ctx, old.TaskID)
	if err != nil || task.Status != domain.TaskActive || f.mustRound(t, next.RoundID).Status.Terminal() {
		t.Fatalf("old retry settled new Round: %+v %v", task, err)
	}
	if active, err := f.database.ActiveTurn(f.ctx, task.ID); err != nil || active.ID != next.ID {
		t.Fatal("lost the next Turn")
	}
	if f.turnCount(t) != before+1 || petWorkPromptsWith(ex, "turn_id="+old.ID, "original deploy failed") != 1 {
		t.Fatal("lost original failure")
	}
	var items string
	if err := petWorkRaw(t, f).QueryRow("SELECT items_json FROM pet_work_wakes WHERE wake_kind=?", domain.PetWakeTaskStatus).Scan(&items); err != nil || items != "[]" {
		t.Fatalf("old failure listed new work: %s %v", items, err)
	}
}

func TestPetRoundAutomaticRetryAfterRestart(t *testing.T) {
	f, ex, turn := watchedRoundFixture(t, domain.TurnFailed)
	restore := blockRoundStatusWrite(t, f, "watch")
	f.service.settleRound(f.ctx, turn.TaskID, turn.RoundID)
	petWorkRestartAfterNote(t, f, ex)
	if _, err := f.database.RecoverInterrupted(f.ctx, f.now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	f.service.StartPetTaskNotifications()
	if err := f.service.ResumePending(f.ctx); err != nil {
		t.Fatal(err)
	}
	wait := petWorkNoteTurn(t, f, ex, "Received.", nil)
	f.service.mu.Lock()
	timer := f.service.roundRetry
	if timer != nil {
		timer.Stop()
	}
	f.service.mu.Unlock()
	if timer == nil {
		t.Fatal("no retry scheduled")
	}
	restore()
	timer.Reset(0)
	wait()
	if got, err := f.database.Task(f.ctx, turn.TaskID); err != nil || got.Status != domain.TaskFailed {
		t.Fatalf("task=%s %v", got.Status, err)
	}
	if pending, err := f.database.PendingRoundStatuses(f.ctx); err != nil || len(pending) != 0 {
		t.Fatalf("pending=%v %v", pending, err)
	}
	if petWorkPromptsWith(ex, "turn_id="+turn.ID, "original deploy failed") != 1 {
		t.Fatal("automatic retry lost original failure")
	}
}

// A control action initiated by the pet must stay silent when its status
// commit is retried through the ordinary startup path.
func TestPetRoundInterruptedByPetStaysSilentOnRecovery(t *testing.T) {
	f, ex, turn := watchedRoundFixture(t, domain.TurnPreparing)
	before := f.turnCount(t)
	db := petWorkRaw(t, f)
	if _, err := db.Exec(`CREATE TRIGGER fail_task BEFORE UPDATE OF status ON tasks
 WHEN OLD.id='settlement' AND NEW.status='waiting_user'
 BEGIN SELECT RAISE(ABORT,'injected task failure'); END`); err != nil {
		t.Fatal(err)
	}
	if err := f.service.interruptRound(f.ctx, turn.RoundID, store.TaskStatusSourcePetControl); err == nil {
		t.Fatal("interrupt acknowledged a failed write")
	}
	if _, err := db.Exec("DROP TRIGGER fail_task"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	petWorkRestartAfterNote(t, f, ex)
	if _, err := f.database.RecoverInterrupted(f.ctx, f.now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	f.service.StartPetTaskNotifications()
	if err := f.service.ResumePending(f.ctx); err != nil {
		t.Fatal(err)
	}
	task, err := f.database.Task(f.ctx, turn.TaskID)
	if err != nil || task.Status != domain.TaskWaitingUser {
		t.Fatalf("task=%s %v", task.Status, err)
	}
	watch, err := f.database.PetTaskWatch(f.ctx, turn.TaskID)
	if err != nil || watch.LastNotifiedTurnID != "" || f.turnCount(t) != before {
		t.Fatalf("control action notified: %+v %v", watch, err)
	}
}
