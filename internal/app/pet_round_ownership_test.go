package app

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/backend"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

func snapshotRoundTask(t *testing.T, f *petDeskFixture) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "restart.db")
	db := petWorkRaw(t, f)
	defer db.Close()
	if _, err := db.Exec("VACUUM INTO ?", path); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestPetRoundReopenIntent(t *testing.T) {
	for _, interrupt := range []bool{true, false} {
		t.Run(fmt.Sprintf("interrupted=%t", interrupt), func(t *testing.T) {
			f, ex := newPetWorkPollFixture(t)
			task := f.task("reopening", domain.TaskPreparing, time.Minute)
			if _, err := f.service.SubmitOwnerWebMessageWithAttachments(f.ctx, task.ID, "main", "run retained input", nil); err != nil {
				t.Fatal(err)
			}
			if err := f.database.UpdateTaskStatus(f.ctx, task.ID, domain.TaskPreparing, domain.TaskBlocked, timeString(f.now), ""); err != nil {
				t.Fatal(err)
			}
			other := f.task("unrelated", domain.TaskBlocked, time.Hour)
			if err := f.database.UpdateTaskWorkspace(f.ctx, other.ID, f.workspace.RootPath, "", "", "", timeString(f.now)); err != nil {
				t.Fatal(err)
			}
			// A blocked Task with both a binding and pending input has not
			// necessarily been reopened. It must remain blocked.
			if _, _, _, err := f.database.EnqueueOwnerMessage(f.ctx, domain.Message{ID: "unrelated-msg", TaskID: other.ID, Role: "user", Sender: "owner", Content: "do not start", CreatedAt: f.now}, "main", nil); err != nil {
				t.Fatal(err)
			}
			var calls atomic.Int32
			prepare := workspacePreparerFunc(func(_ context.Context, w domain.Workspace, _, _, _, _, _ string) (PreparedWorkspace, error) {
				calls.Add(1)
				return PreparedWorkspace{Path: w.RootPath}, nil
			})
			f.service.SetWorkspacePreparer(prepare)
			gate := petWorkHoldStage(t, f, "workspace-bound", 1)
			done := make(chan error, 1)
			go func() { done <- f.service.ReopenTask(f.ctx, task.ID) }()
			gate.wait(t, 0)
			snap := snapshotRoundTask(t, f)
			gate.let(0)
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			waitForTask(t, f.database, task.ID, domain.TaskWaitingUser)
			if interrupt {
				f.databasePath = snap
				ex = &petWorkTestExecutor{}
			}
			petWorkRestartAfterNote(t, f, ex)
			f.service.SetWorkspacePreparer(prepare)
			if _, err := f.database.RecoverInterrupted(f.ctx, f.now.Add(time.Hour)); err != nil {
				t.Fatal(err)
			}
			if err := f.service.ResumePending(f.ctx); err != nil {
				t.Fatal(err)
			}
			if got, _ := f.database.Task(f.ctx, task.ID); got.Status == domain.TaskBlocked {
				t.Fatal("explicit reopen lost after workspace publication")
			}
			waitForTask(t, f.database, task.ID, domain.TaskWaitingUser)
			restartRoundService(t, f, ex)
			checkRoundSettled(t, f, task.ID, domain.TaskWaitingUser, 1)
			if got, _ := f.database.Task(f.ctx, other.ID); got.Status != domain.TaskBlocked {
				t.Fatal("unrelated blocked task activated")
			}
			if calls.Load() != 1 || petWorkPromptsWith(ex, "run retained input") != 1 {
				t.Fatalf("prepares=%d executions=%d", calls.Load(), petWorkPromptsWith(ex, "run retained input"))
			}
		})
	}
}

func TestPetRoundFirstInputAfterRecovery(t *testing.T) {
	for _, bound := range []bool{true, false} {
		t.Run(fmt.Sprintf("bound=%t", bound), func(t *testing.T) {
			f, ex := newPetWorkPollFixture(t)
			task := f.task("later", domain.TaskPreparing, time.Minute)
			if bound {
				if err := f.database.UpdateTaskWorkspace(f.ctx, task.ID, f.workspace.RootPath, "", "", "", timeString(f.now)); err != nil {
					t.Fatal(err)
				}
			}
			f.databasePath = snapshotRoundTask(t, f)
			restartRoundService(t, f, ex)
			var calls atomic.Int32
			f.service.SetWorkspacePreparer(workspacePreparerFunc(func(_ context.Context, w domain.Workspace, _, _, _, _, _ string) (PreparedWorkspace, error) {
				calls.Add(1)
				return PreparedWorkspace{Path: w.RootPath}, nil
			}))
			ordinary := f.task("ordinary-block", domain.TaskBlocked, time.Minute)
			if _, err := f.service.SubmitOwnerWebMessageWithAttachments(f.ctx, ordinary.ID, "main", "not an interrupted preparation", nil); err == nil {
				t.Fatal("ordinary blocked task accepted Web input")
			}
			if !bound {
				if _, err := f.service.SubmitPetDelegatedMessage(f.ctx, task.ID, "not owner input"); err == nil {
					t.Fatal("accepted a delegated message while blocked")
				}
			}
			turn, err := f.service.SubmitOwnerWebMessageWithAttachments(f.ctx, task.ID, "main", "first after restart", nil)
			if err != nil {
				t.Fatal(err)
			}
			got, _ := f.database.Task(f.ctx, task.ID)
			if got.Status == domain.TaskPreparing {
				t.Fatal("orphan preparing state after first post-recovery input")
			}
			if !bound {
				if got.Status != domain.TaskBlocked || turn.ID != "" || calls.Load() != 0 {
					t.Fatal("unprepared input ran")
				}
				if n, _ := f.database.PendingInboxCount(f.ctx, task.ID); n != 1 {
					t.Fatal("input not retained")
				}
				if err := f.service.ReopenTask(f.ctx, task.ID); err != nil {
					t.Fatal(err)
				}
			}
			waitForTask(t, f.database, task.ID, domain.TaskWaitingUser)
			restartRoundService(t, f, ex)
			checkRoundSettled(t, f, task.ID, domain.TaskWaitingUser, 1)
			if bound && calls.Load() != 0 || !bound && calls.Load() != 1 || petWorkPromptsWith(ex, "first after restart") != 1 {
				t.Fatal("wrong preparation or execution count")
			}
		})
	}
}

func TestPetRoundStartupOwnedRetry(t *testing.T) {
	for _, scanFirst := range []bool{true, false} {
		t.Run(fmt.Sprintf("scan-first=%t", scanFirst), func(t *testing.T) {
			f, ex := newPetWorkPollFixture(t)
			task := f.task("new-process", domain.TaskActive, time.Hour)
			testRoundChannelReceipt(t, f, task.ID)
			if err := f.database.UpsertPetTaskWatch(f.ctx, task.ID, "manual", f.now); err != nil {
				t.Fatal(err)
			}
			f.service.StartPetTaskNotifications()
			held, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			proceed := func() { once.Do(func() { close(release) }) }
			defer proceed()
			f.service.retryRoundCheckHook = func(string) { close(held); <-release }
			ex.next.Store(&petWorkTestReply{err: backend.ErrCodexIdleTimeout})
			first, err := f.service.SubmitChannelMessage(f.ctx, "receipt", "lease", "conv", task.ID, "retry this", map[string]any{"actor": map[string]any{"role": "owner"}})
			if err != nil {
				t.Fatal(err)
			}
			select {
			case <-held:
			case <-time.After(10 * time.Second):
				t.Fatal("missing retry callback")
			}
			if scanFirst {
				if err := f.service.ResumePending(f.ctx); err != nil {
					t.Fatal(err)
				}
				if r := f.mustRound(t, first.RoundID); r.Status.Terminal() {
					t.Errorf("scan closed owned round as %s", r.Status)
				}
			}
			proceed()
			waitRoundReceipt(t, "final round", func() bool { return f.mustRound(t, first.RoundID).Status.Terminal() })
			if !scanFirst {
				if err := f.service.ResumePending(f.ctx); err != nil {
					t.Fatal(err)
				}
			}
			turns, err := f.database.TurnsForRound(f.ctx, first.RoundID)
			if err != nil || len(turns) != 2 {
				t.Fatalf("attempts=%d err=%v", len(turns), err)
			}
			waitTaskNote(t, f, turns[1].ID)
			restartRoundService(t, f, ex)
			checkRoundSettled(t, f, task.ID, domain.TaskWaitingUser, 2)
			if turns[0].Status != domain.TurnFailed || turns[1].Status != domain.TurnSucceeded || turns[1].Attempt != 2 || taskNoteCount(t, f, first.ID) != 0 || taskNoteCount(t, f, turns[1].ID) != 1 {
				t.Fatal("wrong retry or notifications")
			}
		})
	}
}

// A watched failure arrives during an owner Turn that will fail for billing.
// Hold the executor until the note is queued or explicitly live-claimed.
func TestPetRoundReturnAndReset(t *testing.T) {
	for _, order := range []string{"reset-before-return", "reset-after-return", "cancel-before-rollback", "rollback-before-cancel", "turn-cleanup", "claim-crash", "confirmed"} {
		t.Run(order, func(t *testing.T) {
			f, ex, old := watchedRoundFixture(t, domain.TurnFailed)
			advance := petWorkClock(f)
			db := petWorkRaw(t, f)
			agent, err := f.database.TaskAgent(f.ctx, petTaskID, "main")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec("UPDATE runtime_config_snapshots SET backend='claude' WHERE id=?", agent.RuntimeConfigSnapshotID); err != nil {
				t.Fatal(err)
			}
			advance(time.Minute)
			before := f.turnCount(t)
			release := make(chan struct{})
			var once sync.Once
			finish := func() { once.Do(func() { close(release) }) }
			defer finish()
			start := make(chan string, 1)
			ex.next.Store(&petWorkTestReply{err: backend.ErrClaudeBilling, started: start, release: release})
			hold := petWorkHoldStage(t, f, "billing-return", 1)
			if order != "reset-before-return" {
				hold.let(0)
			}
			running, err := f.service.SubmitOwnerWebMessageWithAttachments(f.ctx, petTaskID, "main", "billing owner turn", nil)
			if err != nil {
				t.Fatal(err)
			}
			petWorkStarted(t, start, "owner")
			f.service.settleRound(f.ctx, old.TaskID, old.RoundID)
			waitRoundReceipt(t, "queued note", func() bool { return taskNoteCount(t, f, old.ID) == 1 })
			cancel := !strings.HasPrefix(order, "reset-")
			var claimID string
			if cancel {
				live := turnLiveInbox{service: f.service, task: f.petTask(t), turn: running}
				batch, err := live.Claim(f.ctx)
				if err != nil || len(batch.IDs) != 1 || !strings.Contains(batch.Text, "original deploy failed") {
					t.Fatalf("live claim=%v %v", batch.IDs, err)
				}
				claimID = batch.IDs[0]
				withdraw := func() {
					if _, err := f.service.SetPetTaskWatchIgnored(f.ctx, old.TaskID, true); err != nil {
						t.Fatal(err)
					}
					if _, err := f.service.FollowPetTask(f.ctx, old.TaskID); err != nil {
						t.Fatal(err)
					}
				}
				if order != "rollback-before-cancel" {
					withdraw()
				}
				if order == "claim-crash" {
					path := snapshotRoundTask(t, f)
					assertCancelledClaimSnapshot(t, path, claimID, old.RoundID, f.now)
				}
				if order != "turn-cleanup" && order != "claim-crash" {
					if err := live.Ack(f.ctx, batch, order == "confirmed"); err != nil {
						t.Fatal(err)
					}
				}
				if order == "rollback-before-cancel" {
					withdraw()
				}
			}
			advance(2 * time.Minute)
			finish()
			reset := func() {
				if _, err := f.service.ResetAgentSession(f.ctx, petTaskID, "main"); err != nil {
					t.Fatal(err)
				}
			}
			if order == "reset-before-return" {
				hold.wait(t, 0)
				reset()
				hold.let(0)
			}
			waitForTask(t, f.database, petTaskID, domain.TaskFailed)
			if order != "reset-before-return" {
				reset()
			}
			if cancel {
				want := "cancelled"
				if order == "confirmed" {
					want = "processed"
				}
				if status := readInboxStatus(t, f.petTaskFixture, claimID); status != want {
					t.Errorf("claim=%s want %s", status, want)
				}
				if pending := roundPending(t, f, old.RoundID); pending != "" {
					t.Errorf("cancelled note restored as %s", pending)
				}
				// If an obsolete receipt survived, observe the resulting execution
				// before shutdown can hide a duplicate behind a pending Turn.
				stale := roundPending(t, f, old.RoundID) != ""
				f.service.resumeRoundStatuses(f.ctx)
				if stale {
					waitRoundReceipt(t, "resurrected failure", func() bool { return petWorkPromptsWith(ex, "turn_id="+old.ID, "original deploy failed") > 0 })
				}
			} else {
				waitRoundReceipt(t, "executor received original error without restart", func() bool { return petWorkPromptsWith(ex, "turn_id="+old.ID, "original deploy failed") == 1 })
			}
			waitPetWorkIdle(t, f)
			restartRoundService(t, f, ex)
			expected := 1
			if cancel {
				expected = 0
			}
			if n := petWorkPromptsWith(ex, "turn_id="+old.ID, "original deploy failed"); n != expected || f.turnCount(t) != before+1+expected || roundPending(t, f, old.RoundID) != "" {
				t.Fatalf("executor saw old failure %d times want %d, new turns %d, pending %q", n, expected, f.turnCount(t)-before, roundPending(t, f, old.RoundID))
			}
			if order == "cancel-before-rollback" {
				next, err := f.service.SubmitMessage(f.ctx, old.TaskID, "future event")
				if err != nil {
					t.Fatal(err)
				}
				waitTaskNote(t, f, next.ID)
				if taskNoteCount(t, f, next.ID) != 1 || petWorkPromptsWith(ex, "turn_id="+next.ID) != 1 {
					t.Fatal("new event lost after refollow")
				}
			}
		})
	}
}

func assertCancelledClaimSnapshot(t *testing.T, path, id, round string, now time.Time) {
	t.Helper()
	db, err := store.Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.RecoverInterrupted(t.Context(), now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	var state, pending string
	if err := raw.QueryRow("SELECT status,(SELECT pending_task_status FROM task_rounds WHERE id=?) FROM agent_inbox WHERE id=?", round, id).Scan(&state, &pending); err != nil || state != "cancelled" || pending != "" {
		t.Fatalf("recovered claim=%s marker=%q err=%v", state, pending, err)
	}
}
