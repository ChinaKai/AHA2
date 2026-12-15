package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// Wait for persisted receipts, never a fleeting running state.
func waitRoundReceipt(t *testing.T, what string, ready func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for !ready() {
		if time.Now().After(deadline) {
			t.Fatalf("no receipt for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func taskNoteCount(t *testing.T, f *petDeskFixture, turnID string) int {
	t.Helper()
	messages, err := f.database.ListMessages(f.ctx, petTaskID)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, m := range messages {
		if m.Role == "user" && strings.Contains(m.Content, "turn_id="+turnID) {
			count++
		}
	}
	return count
}

func waitTaskNote(t *testing.T, f *petDeskFixture, id string) {
	t.Helper()
	waitRoundReceipt(t, "status note "+id, func() bool { return taskNoteCount(t, f, id) > 0 })
	waitPetWorkIdle(t, f)
}

func roundPending(t *testing.T, f *petDeskFixture, id string) string {
	t.Helper()
	db := petWorkRaw(t, f)
	defer db.Close()
	var v string
	if err := db.QueryRow("SELECT pending_task_status FROM task_rounds WHERE id=?", id).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestPetRoundDuringPreparation(t *testing.T) {
	for _, fail := range []bool{true, false} {
		t.Run(fmt.Sprint(fail), func(t *testing.T) {
			f, ex := newPetWorkPollFixture(t)
			task := f.task("preparing", domain.TaskDraft, time.Hour)
			entered, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			resume := func() { once.Do(func() { close(release) }) }
			defer resume()
			f.service.SetWorkspacePreparer(workspacePreparerFunc(func(_ context.Context, w domain.Workspace, _, _, _, _, _ string) (PreparedWorkspace, error) {
				close(entered)
				<-release
				return PreparedWorkspace{Path: w.RootPath}, nil
			}))
			done := make(chan error, 1)
			go func() { _, err := f.service.StartTask(f.ctx, task.ID); done <- err }()
			select {
			case <-entered:
			case <-time.After(10 * time.Second):
				t.Fatal("preparer did not start")
			}
			reply := &petWorkTestReply{text: "prepared result"}
			want, rt, tt := domain.TaskWaitingUser, domain.RoundCompleted, domain.TurnSucceeded
			if fail {
				reply.err = errors.New("prepared failure")
				want, rt, tt = domain.TaskFailed, domain.RoundFailed, domain.TurnFailed
			}
			ex.next.Store(reply)
			early, err := f.service.SubmitOwnerWebMessageWithAttachments(f.ctx, task.ID, "main", "accepted during prepare", nil)
			if err != nil {
				t.Fatal(err)
			}
			if early.ID != "" {
				waitForTurn(t, f.database, early.ID, tt)
				waitRoundReceipt(t, "early close", func() bool { return f.mustRound(t, early.RoundID).Status.Terminal() })
				t.Error("executed before the workspace was ready")
			} else if pending, err := f.database.PendingInboxCount(f.ctx, task.ID); err != nil || pending != 1 {
				t.Fatalf("queued=%d %v", pending, err)
			}
			resume()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			start, err := f.service.StartTaskFirstMessage(f.ctx, task.ID, "must not replace accepted input")
			if err != nil || !start.Started {
				t.Fatalf("first message: %+v %v", start, err)
			}
			turn, err := f.database.LatestTurnForAgent(f.ctx, task.ID, "main")
			if err != nil {
				t.Fatal(err)
			}
			waitForTurn(t, f.database, turn.ID, tt)
			waitRoundReceipt(t, "closed round", func() bool { return f.mustRound(t, turn.RoundID).Status == rt })
			restartRoundService(t, f, ex)
			checkRoundSettled(t, f, task.ID, want, 1)
			turn, err = f.database.Turn(f.ctx, turn.ID)
			if err != nil || turn.Status != tt || fail && !strings.Contains(turn.Error, "prepared failure") || petWorkPromptsWith(ex, "accepted during prepare") != 1 || petWorkPromptsWith(ex, "must not replace accepted input") != 0 {
				t.Fatalf("incorrect Turn %s %s %v", turn.ID, turn.Status, err)
			}
		})
	}
}

// The failed Main has exited the executor, its batch is processed and the
// attempted close was rolled back. No service-wide goroutine wait is needed.
func waitFailedClose(t *testing.T, f *petDeskFixture, turn domain.Turn) {
	t.Helper()
	waitForTurn(t, f.database, turn.ID, domain.TurnFailed)
	db := petWorkRaw(t, f)
	defer db.Close()
	waitRoundReceipt(t, "failed close and processed input", func() bool {
		var processed bool
		if err := db.QueryRow(`SELECT EXISTS(SELECT 1 FROM agent_inbox i JOIN turns t ON t.inbox_batch_id=i.batch_id
  WHERE t.id=? AND i.status='processed')`, turn.ID).Scan(&processed); err != nil {
			t.Fatal(err)
		}
		f.service.mu.Lock()
		defer f.service.mu.Unlock()
		return processed && f.service.roundCloses[turn.RoundID] == turn.TaskID
	})
}

func TestPetRoundNewInputAfterFailedClose(t *testing.T) {
	for _, restart := range []bool{false, true} {
		t.Run(fmt.Sprintf("restart=%t", restart), func(t *testing.T) {
			f, ex := newPetWorkPollFixture(t)
			task := petWorkWatchedTask(t, f, "split")
			f.service.StartPetTaskNotifications()
			db := petWorkRaw(t, f)
			if _, err := db.Exec(`CREATE TRIGGER deny_first_close BEFORE UPDATE OF pending_task_status ON task_rounds
 WHEN OLD.task_id='split' AND OLD.status='running'
 BEGIN SELECT RAISE(ROLLBACK,'close blocked'); END`); err != nil {
				t.Fatal(err)
			}
			old := petWorkRunAndFail(t, f, ex, task)
			waitFailedClose(t, f, old)
			if restart {
				restartRoundService(t, f, ex)
			}
			// If the earlier close is still unwritable, do not accept input into
			// that Round. Once the write recovers, the same request can proceed.
			if _, err := f.service.SubmitMessage(f.ctx, task.ID, "cannot commit"); err == nil {
				t.Fatal("accepted input into an unclosable Round")
			}
			if n, err := f.database.PendingInboxCount(f.ctx, task.ID); err != nil || n != 0 {
				t.Fatalf("new input partially committed: %d, %v", n, err)
			}
			if _, err := db.Exec("DROP TRIGGER deny_first_close"); err != nil {
				t.Fatal(err)
			}
			db.Close()
			started, release := make(chan string, 1), make(chan struct{})
			var once sync.Once
			finish := func() { once.Do(func() { close(release) }) }
			defer finish()
			ex.next.Store(&petWorkTestReply{started: started, release: release, text: "second success"})
			next, err := f.service.SubmitOwnerWebMessageWithAttachments(f.ctx, task.ID, "main", "new request", nil)
			if err != nil {
				t.Fatal(err)
			}
			if id := petWorkStarted(t, started, "new request"); id != next.ID {
				t.Fatal("wrong new Turn")
			}
			if old.RoundID == next.RoundID {
				t.Error("new input reused failed Round")
			}
			if !restart {
				// Keep the second Turn live across the real retry interval.
				waitRoundReceipt(t, "ordinary retry", func() bool {
					f.service.mu.Lock()
					defer f.service.mu.Unlock()
					return f.service.roundRetry == nil && len(f.service.roundCloses) == 0
				})
			} else {
				f.service.resumeRoundStatuses(f.ctx)
			}
			if taskNow, err := f.database.Task(f.ctx, task.ID); err != nil || taskNow.Status != domain.TaskActive {
				t.Errorf("new Task %s %v", taskNow.Status, err)
			}
			if old.RoundID != next.RoundID {
				waitTaskNote(t, f, old.ID)
			}
			finish()
			waitForTurn(t, f.database, next.ID, domain.TurnSucceeded)
			waitTaskNote(t, f, next.ID)
			restartRoundService(t, f, ex)
			if f.mustRound(t, old.RoundID).Status != domain.RoundFailed || f.mustRound(t, next.RoundID).Status != domain.RoundCompleted || taskNoteCount(t, f, old.ID) != 1 || taskNoteCount(t, f, next.ID) != 1 || petWorkPromptsWith(ex, "turn_id="+old.ID, "deploy exploded") != 1 {
				t.Fatalf("old=%s new=%s notes=%d/%d", f.mustRound(t, old.RoundID).Status, f.mustRound(t, next.RoundID).Status, taskNoteCount(t, f, old.ID), taskNoteCount(t, f, next.ID))
			}
			checkRoundSettled(t, f, task.ID, domain.TaskWaitingUser, 3)
		})
	}
}

func TestPetRoundCancelDelivery(t *testing.T) {
	for _, action := range []string{"ignore", "unfollow", "disable", "stay-ignored", "rollback"} {
		t.Run(action, func(t *testing.T) {
			f, ex, turn := watchedRoundFixture(t, domain.TurnSucceeded)
			exit := petWorkHoldStage(t, f, "status-exit", 1)
			gate := petWorkHoldStage(t, f, "status-deliver", 1)
			f.service.settleRound(f.ctx, turn.TaskID, turn.RoundID)
			gate.wait(t, 0)
			if p := roundPending(t, f, turn.RoundID); !strings.HasPrefix(p, "notify:") {
				t.Fatal(p)
			}
			if action == "rollback" {
				db := petWorkRaw(t, f)
				if _, err := db.Exec(`CREATE TRIGGER reject_note BEFORE INSERT ON agent_inbox WHEN NEW.source_kind='pet_wake' BEGIN SELECT RAISE(ABORT,'rollback'); END`); err != nil {
					t.Fatal(err)
				}
				gate.let(0)
				exit.wait(t, 0)
				if _, err := db.Exec("DROP TRIGGER reject_note"); err != nil {
					t.Fatal(err)
				}
				db.Close()
			}
			switch action {
			case "ignore", "stay-ignored":
				if _, err := f.service.SetPetTaskWatchIgnored(f.ctx, turn.TaskID, true); err != nil {
					t.Fatal(err)
				}
			case "unfollow", "rollback":
				if err := f.service.RemovePetTaskWatch(f.ctx, turn.TaskID); err != nil {
					t.Fatal(err)
				}
			case "disable":
				a, err := f.database.EnsureOwnerAssistant(f.ctx, f.now)
				if err != nil {
					t.Fatal(err)
				}
				for _, enabled := range []bool{false, true} {
					if err := f.database.UpdateOwnerPetSettings(f.ctx, a.ID, enabled, a.BrainModelID, a.PetActions, f.now); err != nil {
						t.Fatal(err)
					}
				}
			}
			if action != "disable" && action != "stay-ignored" {
				if _, err := f.service.FollowPetTask(f.ctx, turn.TaskID); err != nil {
					t.Fatal(err)
				}
			}
			if p := roundPending(t, f, turn.RoundID); p != "" {
				t.Errorf("cancel did not retire %q", p)
			}
			gate.let(0)
			exit.wait(t, 0)
			exit.let(0)
			restartRoundService(t, f, ex)
			waitRoundReceipt(t, "delivery settled", func() bool { return roundPending(t, f, turn.RoundID) == "" })
			if n := taskNoteCount(t, f, turn.ID); n != 0 {
				t.Errorf("revived %d cancelled notes", n)
			}
			if action == "stay-ignored" {
				return
			}
			next, err := f.service.SubmitMessage(f.ctx, turn.TaskID, "new change")
			if err != nil {
				t.Fatal(err)
			}
			waitTaskNote(t, f, next.ID)
			if taskNoteCount(t, f, next.ID) != 1 || taskNoteCount(t, f, turn.ID) != 0 {
				t.Fatal("wrong notification ownership")
			}
		})
	}
}

func TestPetRoundBillingResume(t *testing.T) {
	for _, mode := range []string{"owner", "concurrent", "session-reset"} {
		t.Run(mode, func(t *testing.T) { testBillingResume(t, mode) })
	}
}

func testBillingResume(t *testing.T, mode string) {
	f, ex, turn := watchedRoundFixture(t, domain.TurnFailed)
	advance := petWorkClock(f)
	db := petWorkRaw(t, f)
	agent, err := f.database.TaskAgent(f.ctx, petTaskID, "main")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE runtime_config_snapshots SET backend='claude' WHERE id=?", agent.RuntimeConfigSnapshotID); err != nil {
		t.Fatal(err)
	}
	last, err := f.database.LatestTurnForAgent(f.ctx, petTaskID, "main")
	if err != nil {
		t.Fatal(err)
	}
	session := ""
	if mode == "session-reset" {
		session = last.BackendSessionID
		if session == "" {
			t.Fatal("expected a live fixture session")
		}
	}
	if _, err := db.Exec("UPDATE turns SET status='failed',waiting_reason='claude_billing',backend_session_id=?,finished_at=? WHERE id=?", session, timeString(f.now), last.ID); err != nil {
		t.Fatal(err)
	}
	db.Close()
	advance(time.Minute)
	before := f.turnCount(t)
	exit := petWorkHoldStage(t, f, "status-exit", 1)
	f.service.settleRound(f.ctx, turn.TaskID, turn.RoundID)
	exit.wait(t, 0)
	exit.let(0)
	if p := roundPending(t, f, turn.RoundID); !strings.HasPrefix(p, "notify:") || f.turnCount(t) != before || taskNoteCount(t, f, turn.ID) != 0 {
		t.Fatalf("pause did not retain notification: %s", p)
	}
	advance(2 * time.Minute)
	if mode == "session-reset" {
		if _, err := f.service.ResetAgentSession(f.ctx, petTaskID, "main"); err != nil {
			t.Fatal(err)
		}
	} else {
		owner, err := f.service.SubmitOwnerWebMessageWithAttachments(f.ctx, petTaskID, "main", "owner restored billing", nil)
		if err != nil {
			t.Fatal(err)
		}
		waitForTurn(t, f.database, owner.ID, domain.TurnSucceeded)

	}
	if mode == "concurrent" {
		done := make(chan struct{}, 4)
		for range 4 {
			go func() { f.service.resumeRoundStatuses(f.ctx); done <- struct{}{} }()
		}
		for range 4 {
			<-done
		}
	}
	waitTaskNote(t, f, turn.ID)
	if taskNoteCount(t, f, turn.ID) != 1 || petWorkPromptsWith(ex, "turn_id="+turn.ID, "original deploy failed") != 1 || roundPending(t, f, turn.RoundID) != "" {
		t.Fatal("failed to recover exactly once")
	}
	restartRoundService(t, f, ex)
	if n := taskNoteCount(t, f, turn.ID); n != 1 {
		t.Fatalf("after restart: %d notifications", n)
	}
}

func TestPetRoundCancellationIsAtomic(t *testing.T) {
	f, _, turn := watchedRoundFixture(t, domain.TurnSucceeded)
	gate := petWorkHoldStage(t, f, "status-deliver", 1)
	f.service.settleRound(f.ctx, turn.TaskID, turn.RoundID)
	gate.wait(t, 0)
	receipt := roundPending(t, f, turn.RoundID)
	db := petWorkRaw(t, f)
	if _, err := db.Exec(`CREATE TRIGGER deny_cancel BEFORE UPDATE OF pending_task_status ON task_rounds
    WHEN OLD.pending_task_status LIKE 'notify:%' AND NEW.pending_task_status=''
    BEGIN SELECT RAISE(ABORT,'cancel blocked'); END`); err != nil {
		t.Fatal(err)
	}
	if err := f.service.RemovePetTaskWatch(f.ctx, turn.TaskID); err == nil {
		t.Fatal("unfollow unexpectedly succeeded")
	}
	if _, err := f.service.SetPetTaskWatchIgnored(f.ctx, turn.TaskID, true); err == nil {
		t.Fatal("ignore unexpectedly succeeded")
	}
	a, err := f.database.EnsureOwnerAssistant(f.ctx, f.now)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.database.UpdateOwnerPetSettings(f.ctx, a.ID, false, a.BrainModelID, a.PetActions, f.now); err == nil {
		t.Fatal("disable unexpectedly succeeded")
	}
	if saved, err := f.database.EnsureOwnerAssistant(f.ctx, f.now); err != nil || !saved.PetEnabled {
		t.Fatal("partial disable")
	}
	if w, err := f.database.PetTaskWatch(f.ctx, turn.TaskID); err != nil || w.IsIgnored() || roundPending(t, f, turn.RoundID) != receipt {
		t.Fatal("partial cancellation")
	}
	if _, err := db.Exec("DROP TRIGGER deny_cancel"); err != nil {
		t.Fatal(err)
	}
	gate.let(0)
	waitTaskNote(t, f, turn.ID)
	if taskNoteCount(t, f, turn.ID) != 1 {
		t.Fatal("lost original note after rollback")
	}
}
