package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/backend"
	"github.com/ChinaKai/AHA2/internal/domain"
)

// Preparation has returned, but its binding or activation has yet to land.
// Retrying in the same service must use a binding that already committed.
func TestPetRoundPreparationWriteRetry(t *testing.T) {
	for _, fault := range []string{"binding", "activation", "activation-and-block", "cancel", "success"} {
		t.Run(fault, func(t *testing.T) {
			f, ex := newPetWorkPollFixture(t)
			task := f.task("preparation", domain.TaskPreparing, time.Hour)
			if _, err := f.service.SubmitOwnerWebMessageWithAttachments(f.ctx, task.ID, "main", "one retained request", nil); err != nil {
				t.Fatal(err)
			}
			if err := f.database.UpdateTaskStatus(f.ctx, task.ID, domain.TaskPreparing, domain.TaskBlocked, timeString(f.now), ""); err != nil {
				t.Fatal(err)
			}
			var calls atomic.Int32
			f.service.SetWorkspacePreparer(workspacePreparerFunc(func(_ context.Context, w domain.Workspace, _, _, _, _, _ string) (PreparedWorkspace, error) {
				calls.Add(1)
				return PreparedWorkspace{Path: w.RootPath}, nil
			}))
			db := petWorkRaw(t, f)
			if fault == "binding" || strings.HasPrefix(fault, "activation") {
				condition := "NEW.task_workspace_path<>'' AND OLD.task_workspace_path=''"
				if fault == "activation" {
					condition = "OLD.status='preparing' AND NEW.status='active'"
				}
				if fault == "activation-and-block" {
					condition = "OLD.status='preparing' AND NEW.status IN ('active','blocked')"
				}
				if _, err := db.Exec("CREATE TRIGGER deny_write BEFORE UPDATE ON tasks WHEN OLD.id='preparation' AND " + condition + " BEGIN SELECT RAISE(ABORT,'injected preparation write'); END"); err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithCancel(f.ctx)
			defer cancel()
			if fault == "cancel" {
				var interrupted sync.Once
				f.service.petWorkInspectionHook = func(stage string) {
					if stage == "workspace-bound" {
						interrupted.Do(cancel)
					}
				}
			}
			err := f.service.ReopenTask(ctx, task.ID)
			if fault != "success" {
				if err == nil {
					t.Fatal("expected failed reopen")
				}
				if n, _ := f.database.TaskTurnCount(f.ctx, task.ID); n != 0 {
					t.Fatal("executed before activation")
				}
				if n, _ := f.database.PendingInboxCount(f.ctx, task.ID); n != 1 {
					t.Fatal("lost accepted input")
				}
				if fault != "cancel" {
					if err := f.service.ReopenTask(f.ctx, task.ID); err == nil {
						t.Fatal("write fault silently succeeded")
					}
					if n, _ := f.database.TaskTurnCount(f.ctx, task.ID); n != 0 {
						t.Fatal("ran during persistent fault")
					}
				}
				if _, err := db.Exec("DROP TRIGGER IF EXISTS deny_write"); err != nil {
					t.Fatal(err)
				}
				if err := f.service.ReopenTask(f.ctx, task.ID); err != nil {
					t.Fatalf("cannot retry in process: %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			waitForTask(t, f.database, task.ID, domain.TaskWaitingUser)
			restartRoundService(t, f, ex)
			checkRoundSettled(t, f, task.ID, domain.TaskWaitingUser, 1)
			stored, err := f.database.Task(f.ctx, task.ID)
			if err != nil || stored.TaskWorkspacePath != f.workspace.RootPath || petWorkPromptsWith(ex, "one retained request") != 1 {
				t.Fatal("workspace or retained input missing")
			}
			if calls.Load() != 1 {
				t.Fatalf("repeated committed preparation: %d", calls.Load())
			}
		})
	}
}

func TestPetRoundEmptyFailedPreparation(t *testing.T) {
	f, ex := newPetWorkPollFixture(t)
	task := f.task("empty", domain.TaskDraft, time.Minute)
	var calls atomic.Int32
	var broken atomic.Bool
	broken.Store(true)
	prep := workspacePreparerFunc(func(_ context.Context, w domain.Workspace, _, _, _, _, _ string) (PreparedWorkspace, error) {
		calls.Add(1)
		if broken.Load() {
			return PreparedWorkspace{}, errors.New("workspace unavailable")
		}
		return PreparedWorkspace{Path: w.RootPath}, nil
	})
	f.service.SetWorkspacePreparer(prep)
	if _, err := f.service.StartTask(f.ctx, task.ID); err == nil {
		t.Fatal("expected preparation error")
	}
	restartRoundService(t, f, ex)
	f.service.SetWorkspacePreparer(prep)
	if _, err := f.service.SubmitOwnerWebMessageWithAttachments(f.ctx, task.ID, "main", "premature input", nil); err == nil {
		t.Fatal("failed preparation accepted input")
	}
	if err := f.service.ReopenTask(f.ctx, task.ID); err == nil || !strings.Contains(err.Error(), "workspace unavailable") {
		t.Errorf("bypassed failing preparer, calls=%d err=%v", calls.Load(), err)
	}
	if _, err := f.service.SubmitOwnerWebMessageWithAttachments(f.ctx, task.ID, "main", "still not ready", nil); err == nil {
		t.Fatal("executed without a workspace")
	}
	checkRoundSettled(t, f, task.ID, domain.TaskBlocked, 0)
	broken.Store(false)
	if err := f.service.ReopenTask(f.ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	next, err := f.service.SubmitOwnerWebMessageWithAttachments(f.ctx, task.ID, "main", "now ready", nil)
	if err != nil {
		t.Fatal(err)
	}
	waitForTurn(t, f.database, next.ID, domain.TurnSucceeded)
	waitForTask(t, f.database, task.ID, domain.TaskWaitingUser)
	restartRoundService(t, f, ex)
	checkRoundSettled(t, f, task.ID, domain.TaskWaitingUser, 1)
	if calls.Load() != 3 || petWorkPromptsWith(ex, "now ready") != 1 {
		t.Fatalf("preparations=%d", calls.Load())
	}
}

func setRoundClaude(t *testing.T, f *petDeskFixture) {
	t.Helper()
	agent, err := f.database.TaskAgent(f.ctx, petTaskID, "main")
	if err != nil {
		t.Fatal(err)
	}
	db := petWorkRaw(t, f)
	if _, err := db.Exec("UPDATE runtime_config_snapshots SET backend='claude' WHERE id=?", agent.RuntimeConfigSnapshotID); err != nil {
		t.Fatal(err)
	}
}

func TestPetRoundBillingReturnWriteRetry(t *testing.T) {
	for _, order := range []string{"reset-first", "pause-first", "cancel"} {
		t.Run(order, func(t *testing.T) {
			f, ex, old := watchedRoundFixture(t, domain.TurnFailed)
			setRoundClaude(t, f)
			db := petWorkRaw(t, f)
			advance := petWorkClock(f)
			advance(time.Minute)
			before := f.turnCount(t)
			hold := petWorkHoldStage(t, f, "billing-return", 1)
			release := make(chan struct{})
			var once sync.Once
			finish := func() { once.Do(func() { close(release) }) }
			defer finish()
			started := make(chan string, 1)
			ex.next.Store(&petWorkTestReply{err: backend.ErrClaudeBilling, started: started, release: release})
			if _, err := f.service.SubmitOwnerWebMessageWithAttachments(f.ctx, petTaskID, "main", "owner billing trial", nil); err != nil {
				t.Fatal(err)
			}
			petWorkStarted(t, started, "owner")
			f.service.settleRound(f.ctx, old.TaskID, old.RoundID)
			waitRoundReceipt(t, "queued watched error", func() bool { return taskNoteCount(t, f, old.ID) == 1 })
			if _, err := db.Exec(`CREATE TRIGGER deny_return BEFORE UPDATE OF status ON agent_inbox
 WHEN OLD.status='pending' AND OLD.source_kind='pet_wake' AND NEW.status='cancelled'
 BEGIN SELECT RAISE(ABORT,'injected return failure'); END`); err != nil {
				t.Fatal(err)
			}
			advance(2 * time.Minute)
			finish()
			hold.wait(t, 0)
			reset := func() {
				if _, err := f.service.ResetAgentSession(f.ctx, petTaskID, "main"); err != nil {
					t.Fatal(err)
				}
			}
			if order != "pause-first" {
				reset()
			}
			hold.let(0)
			// The scheduler releases this lock after the return transaction ends.
			f.service.scheduleMu.Lock()
			f.service.scheduleMu.Unlock()
			if n, _ := f.database.PendingInboxCount(f.ctx, petTaskID); n != 1 || roundPending(t, f, old.RoundID) != "" {
				t.Fatal("return did not roll back atomically")
			}
			if _, err := db.Exec("DROP TRIGGER deny_return"); err != nil {
				t.Fatal(err)
			}
			if order == "cancel" {
				if err := f.service.RemovePetTaskWatch(f.ctx, old.TaskID); err != nil {
					t.Fatal(err)
				}
				if err := f.database.UpsertPetTaskWatch(f.ctx, old.TaskID, "manual", f.now); err != nil {
					t.Fatal(err)
				}
			}
			if order == "pause-first" {
				waitRoundReceipt(t, "paused return after write failure", func() bool { return strings.HasPrefix(roundPending(t, f, old.RoundID), "notify:") })
				if f.turnCount(t) != before+1 {
					t.Fatal("started model while paused")
				}
				reset()
			}
			if order != "cancel" {
				waitRoundReceipt(t, "original failure reached executor", func() bool { return petWorkPromptsWith(ex, "turn_id="+old.ID, "original deploy failed") == 1 })
			}
			waitPetWorkIdle(t, f)
			restartRoundService(t, f, ex)
			want := 1
			if order == "cancel" {
				want = 0
			}
			if n := petWorkPromptsWith(ex, "turn_id="+old.ID, "original deploy failed"); n != want || f.turnCount(t) != before+1+want || roundPending(t, f, old.RoundID) != "" {
				t.Fatalf("received=%d want %d", n, want)
			}
		})
	}
}

type ackStopExecutor struct {
	started, ready, ack, finish chan struct{}
	claimed                     chan backend.LiveBatch
	confirmed                   chan error
	received                    atomic.Int32
}

func (e *ackStopExecutor) Execute(ctx context.Context, req ExecutionRequest, _ func(ExecutionEvent)) (ExecutionResult, error) {
	close(e.started)
	select {
	case <-e.ready:
	case <-ctx.Done():
		return ExecutionResult{}, ctx.Err()
	}
	if req.LiveInbox == nil {
		return ExecutionResult{}, errors.New("Claude live inbox missing")
	}
	batch, err := req.LiveInbox.Claim(ctx)
	if err != nil {
		return ExecutionResult{}, err
	}
	e.claimed <- batch
	select {
	case <-e.ack:
	case <-ctx.Done():
		return ExecutionResult{}, ctx.Err()
	}
	if strings.Contains(batch.Text, "original deploy failed") {
		e.received.Add(1)
	}
	e.confirmed <- req.LiveInbox.Ack(ctx, batch, true)
	select {
	case <-e.finish:
	case <-ctx.Done():
		return ExecutionResult{}, ctx.Err()
	}
	return ExecutionResult{Reply: "received", ProviderSessionID: "fixture"}, nil
}

func TestPetRoundConfirmedLiveStop(t *testing.T) {
	for _, stop := range []bool{true, false} {
		t.Run(fmt.Sprint(stop), func(t *testing.T) {
			f, ex, old := watchedRoundFixture(t, domain.TurnFailed)
			setRoundClaude(t, f)
			e := &ackStopExecutor{started: make(chan struct{}), ready: make(chan struct{}), ack: make(chan struct{}), finish: make(chan struct{}), claimed: make(chan backend.LiveBatch, 1), confirmed: make(chan error, 1)}
			f.service.executor = e
			first, err := f.service.SubmitOwnerWebMessageWithAttachments(f.ctx, petTaskID, "main", "owner input must survive interruption", nil)
			if err != nil {
				t.Fatal(err)
			}
			select {
			case <-e.started:
			case <-time.After(10 * time.Second):
				t.Fatal("executor not started")
			}
			f.service.settleRound(f.ctx, old.TaskID, old.RoundID)
			waitRoundReceipt(t, "queued note", func() bool { return taskNoteCount(t, f, old.ID) == 1 })
			close(e.ready)
			var batch backend.LiveBatch
			select {
			case batch = <-e.claimed:
			case <-time.After(10 * time.Second):
				t.Fatal("no live claim")
			}
			if len(batch.IDs) != 1 || !strings.Contains(batch.Text, "turn_id="+old.ID) {
				t.Fatal("wrong live claim")
			}
			if _, err := f.service.SetPetTaskWatchIgnored(f.ctx, old.TaskID, true); err != nil {
				t.Fatal(err)
			}
			close(e.ack)
			if err := <-e.confirmed; err != nil {
				t.Fatal(err)
			}
			if status := readInboxStatus(t, f.petTaskFixture, batch.IDs[0]); status != "delivered_in_turn" {
				t.Fatal(status)
			}
			var path string
			if stop {
				path = snapshotRoundTask(t, f)
			}
			close(e.finish)
			waitForTurn(t, f.database, first.ID, domain.TurnSucceeded)
			waitPetWorkIdle(t, f)
			if stop {
				f.databasePath = path
			}
			restartRoundService(t, f, ex)
			waitPetWorkIdle(t, f)
			restartRoundService(t, f, ex)
			if got := int(e.received.Load()) + petWorkPromptsWith(ex, "turn_id="+old.ID, "original deploy failed"); got != 1 {
				t.Fatalf("executor received failure %d times", got)
			}
			if status := readInboxStatus(t, f.petTaskFixture, batch.IDs[0]); status != "processed" || roundPending(t, f, old.RoundID) != "" {
				t.Fatalf("claim=%s", status)
			}
			if stop && petWorkPromptsWith(ex, "owner input must survive interruption") != 1 {
				t.Fatal("ordinary owner input was not recovered")
			}
		})
	}
}

func TestPetRoundLivePreparationHasOwner(t *testing.T) {
	f, ex := newPetWorkPollFixture(t)
	task := f.task("preparer-owner", domain.TaskDraft, time.Minute)
	var calls atomic.Int32
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	finish := func() { once.Do(func() { close(release) }) }
	defer finish()
	f.service.SetWorkspacePreparer(workspacePreparerFunc(func(_ context.Context, w domain.Workspace, _, _, _, _, _ string) (PreparedWorkspace, error) {
		if calls.Add(1) != 1 {
			return PreparedWorkspace{}, errors.New("concurrent preparation")
		}
		close(entered)
		<-release
		return PreparedWorkspace{Path: w.RootPath}, nil
	}))
	done := make(chan error, 1)
	go func() { _, err := f.service.StartTask(f.ctx, task.ID); done <- err }()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("preparer not started")
	}
	if _, err := f.service.SubmitOwnerWebMessageWithAttachments(f.ctx, task.ID, "main", "one live request", nil); err != nil {
		t.Fatal(err)
	}
	if err := f.service.ReopenTask(f.ctx, task.ID); err == nil {
		t.Fatal("reopen took over live preparer")
	}
	if err := f.service.ResumePending(f.ctx); err != nil {
		t.Fatal(err)
	}
	if n, _ := f.database.TaskTurnCount(f.ctx, task.ID); n != 0 {
		t.Fatal("executed during preparation")
	}
	finish()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	waitForTask(t, f.database, task.ID, domain.TaskWaitingUser)
	if calls.Load() != 1 || petWorkPromptsWith(ex, "one live request") != 1 {
		t.Fatal("duplicated live preparation or execution")
	}
}
