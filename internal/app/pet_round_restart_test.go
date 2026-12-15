package app

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/backend"
	"github.com/ChinaKai/AHA2/internal/domain"
)

func TestPetRoundPreparingRecovery(t *testing.T) {
	for _, crash := range []bool{false, true} {
		t.Run(fmt.Sprintf("crash=%t", crash), func(t *testing.T) {
			f, ex := newPetWorkPollFixture(t)
			task := f.task("restore", domain.TaskDraft, time.Hour)
			entered, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			finish := func() { once.Do(func() { close(release) }) }
			defer finish()
			f.service.SetWorkspacePreparer(workspacePreparerFunc(func(context.Context, domain.Workspace, string, string, string, string, string) (PreparedWorkspace, error) {
				close(entered)
				<-release
				return PreparedWorkspace{}, errors.New("fixture workspace offline")
			}))
			done := make(chan error, 1)
			go func() { _, err := f.service.StartTask(f.ctx, task.ID); done <- err }()
			select {
			case <-entered:
			case <-time.After(10 * time.Second):
				t.Fatal("not preparing")
			}
			if turn, err := f.service.SubmitOwnerWebMessageWithAttachments(f.ctx, task.ID, "main", "preserve this input", nil); err != nil || turn.ID != "" {
				t.Fatalf("early Turn %s %v", turn.ID, err)
			}
			// Capture the committed input before the preparation result exists.
			snapshot := filepath.Join(t.TempDir(), "preparing.db")
			if crash {
				db := petWorkRaw(t, f)
				if _, err := db.Exec("VACUUM INTO ?", snapshot); err != nil {
					t.Fatal(err)
				}
				db.Close()
			}
			finish()
			if err := <-done; err == nil {
				t.Fatal("expected preparation failure")
			}
			if crash {
				f.databasePath = snapshot
				restartRoundService(t, f, ex)
			}
			if n, err := f.database.PendingInboxCount(f.ctx, task.ID); err != nil || n != 1 {
				t.Fatalf("lost pending input: %d %v", n, err)
			}
			if n, err := f.database.TaskTurnCount(f.ctx, task.ID); err != nil || n != 0 {
				t.Fatal("executed without workspace")
			}
			if err := f.database.UpsertPetTaskWatch(f.ctx, task.ID, "manual", f.now); err != nil {
				t.Fatal(err)
			}
			f.service.StartPetTaskNotifications()
			var calls atomic.Int32
			f.service.SetWorkspacePreparer(workspacePreparerFunc(func(_ context.Context, w domain.Workspace, _, _, _, _, _ string) (PreparedWorkspace, error) {
				calls.Add(1)
				return PreparedWorkspace{Path: w.RootPath}, nil
			}))
			ex.next.Store(&petWorkTestReply{err: errors.New("retained input failed")})
			if err := f.service.ReopenTask(f.ctx, task.ID); err != nil {
				t.Fatal(err)
			}
			if err := f.service.ResumePending(f.ctx); err != nil {
				t.Fatal(err)
			}
			waitRoundReceipt(t, "retained execution", func() bool {
				turn, err := f.database.LatestTurnForAgent(f.ctx, task.ID, "main")
				return err == nil && turn.Status.Terminal() && f.mustRound(t, turn.RoundID).Status.Terminal()
			})
			turn, err := f.database.LatestTurnForAgent(f.ctx, task.ID, "main")
			if err != nil || turn.Status != domain.TurnFailed || !strings.Contains(turn.Error, "retained input failed") {
				t.Errorf("lost original execution error: %s %s %v", turn.ID, turn.Status, err)
			}
			waitTaskNote(t, f, turn.ID)
			restartRoundService(t, f, ex)
			if taskNoteCount(t, f, turn.ID) != 1 || petWorkPromptsWith(ex, "turn_id="+turn.ID, "retained input failed") != 1 || f.mustRound(t, turn.RoundID).Status != domain.RoundFailed {
				t.Fatal("lost failed Round or error notification")
			}
			if calls.Load() != 1 || petWorkPromptsWith(ex, "preserve this input") != 1 {
				t.Errorf("preparations=%d executions=%d", calls.Load(), petWorkPromptsWith(ex, "preserve this input"))
			}
			checkRoundSettled(t, f, task.ID, domain.TaskFailed, 1)
		})
	}
}

func testRoundChannelReceipt(t *testing.T, f *petDeskFixture, taskID string) {
	t.Helper()
	ctx, db, now := f.ctx, f.database, f.now
	if err := db.CreateOwner(ctx, domain.Owner{ID: "o", Username: "synthetic", PasswordHash: "fixture", CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertChannelPlugin(ctx, domain.ChannelPlugin{ID: "plug", ProviderKey: "feishu", DisplayName: "Synthetic", ManifestVersion: 1, PackageVersion: "1", ProtocolMin: 1, ProtocolMax: 1, ExecutablePath: "/bin/true", ExecutableSHA256: "digest", InstallState: "installed", Enabled: true, Revision: 1, DiscoveredAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := db.CreateChannelInstance(ctx, domain.ChannelInstance{ID: "inst", PluginID: "plug", OwnerID: "o", RuntimeDeviceID: "fixture", Name: "synthetic", Status: "ready", HostProjectID: f.project.ID, HostWorkspaceID: f.workspace.ID, CreatedAt: now, UpdatedAt: now}, []domain.ChannelEndpoint{{ID: "end", InstanceID: "inst", Kind: "assistant_dm", Enabled: true, CreatedAt: now, UpdatedAt: now}}); err != nil {
		t.Fatal(err)
	}
	if err := db.CreateChannelConversation(ctx, domain.ChannelConversation{ID: "conv", InstanceID: "inst", EndpointID: "end", ScopeKeyVersion: 1, ScopeKey: "scope", HostTaskID: taskID, Status: "active", CreatedAt: now, UpdatedAt: now}, domain.ChannelSession{ID: "ses", Generation: 1, Mode: "assistant", Status: "active", StartedAt: now}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.ReceiveChannelInbox(ctx, domain.ChannelInboxReceipt{ID: "receipt", InstanceID: "inst", ExternalEventID: "external", EventType: "message", PayloadDigest: "fixture", State: "processing", LeaseID: "lease", LeaseUntil: now.Add(time.Hour), OccurredAt: now, ReceivedAt: now}); err != nil {
		t.Fatal(err)
	}
}

func TestPetRoundIngressAtRestart(t *testing.T) {
	for _, phase := range []string{"before", "during", "after"} {
		t.Run(phase, func(t *testing.T) {
			f, ex, old := watchedRoundFixture(t, domain.TurnFailed)
			testRoundChannelReceipt(t, f, old.TaskID)
			raw := petWorkRaw(t, f)
			if _, err := raw.Exec(`CREATE TRIGGER no_close BEFORE UPDATE OF pending_task_status ON task_rounds
 WHEN OLD.id='original-round' AND OLD.status='running' BEGIN SELECT RAISE(ABORT,'close refused'); END`); err != nil {
				t.Fatal(err)
			}
			f.service.settleRound(f.ctx, old.TaskID, old.RoundID)
			petWorkRestartAfterNote(t, f, ex)
			if _, err := f.database.RecoverInterrupted(f.ctx, f.now.Add(time.Minute)); err != nil {
				t.Fatal(err)
			}
			f.service.StartPetTaskNotifications()
			gate := petWorkHoldStage(t, f, "resume-scan", 1)
			done := make(chan error, 1)
			if phase == "during" {
				go func() { done <- f.service.ResumePending(f.ctx) }()
				gate.wait(t, 0)
			} else {
				gate.let(0)
				if phase == "after" {
					if err := f.service.ResumePending(f.ctx); err != nil {
						t.Fatal(err)
					}
				}
			}
			submit := func() (domain.Turn, error) {
				return f.service.SubmitChannelMessage(f.ctx, "receipt", "lease", "conv", old.TaskID, "channel input", map[string]any{"actor": map[string]any{"role": "owner"}})
			}
			first, err := submit()
			if phase == "during" {
				gate.let(0)
				if e := <-done; e != nil {
					t.Fatal(e)
				}
			}
			if err == nil {
				t.Fatalf("accepted %s on old Round %s during failed close", first.ID, first.RoundID)
			}
			var state, msg string
			if err := raw.QueryRow("SELECT state,aha_message_id FROM channel_inbox_dedup WHERE id='receipt'").Scan(&state, &msg); err != nil || state != "processing" || msg != "" {
				t.Fatalf("partial channel receipt %s %s %v", state, msg, err)
			}
			if n, err := f.database.TaskTurnCount(f.ctx, old.TaskID); err != nil || n != 1 {
				t.Fatal("partial new Turn")
			}
			if _, err := raw.Exec("DROP TRIGGER no_close"); err != nil {
				t.Fatal(err)
			}
			next, err := submit()
			if err != nil || next.ID == "" || next.RoundID == old.RoundID {
				t.Fatalf("new input %s %s %v", next.ID, next.RoundID, err)
			}
			if err := f.service.ResumePending(f.ctx); err != nil {
				t.Fatal(err)
			}
			waitForTurn(t, f.database, next.ID, domain.TurnSucceeded)
			waitTaskNote(t, f, old.ID)
			waitTaskNote(t, f, next.ID)
			restartRoundService(t, f, ex)
			checkRoundSettled(t, f, old.TaskID, domain.TaskWaitingUser, 2)
			if f.mustRound(t, old.RoundID).Status != domain.RoundFailed || f.mustRound(t, next.RoundID).Status != domain.RoundCompleted || taskNoteCount(t, f, old.ID) != 1 || taskNoteCount(t, f, next.ID) != 1 || petWorkPromptsWith(ex, "turn_id="+old.ID, "original deploy failed") != 1 {
				t.Fatal("lost or duplicated channel outcome")
			}
		})
	}
}

func TestPetRoundStaleCompletion(t *testing.T) {
	f, ex := newPetWorkPollFixture(t)
	task := petWorkWatchedTask(t, f, "stale")
	exit := petWorkHoldStage(t, f, "status-exit", 1)
	gate := petWorkHoldStage(t, f, "status-deliver", 2)
	f.service.StartPetTaskNotifications()
	if err := f.service.CompleteTask(f.ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	gate.wait(t, 0)
	if err := f.service.RemovePetTaskWatch(f.ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.service.ReopenTask(f.ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.FollowPetTask(f.ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	failed := petWorkRunAndFail(t, f, ex, task)
	gate.wait(t, 1)
	receipt := roundPending(t, f, failed.RoundID)
	if !strings.HasPrefix(receipt, "notify:") {
		t.Fatal(receipt)
	}
	gate.let(0)
	exit.wait(t, 0)
	watch, err := f.database.PetTaskWatch(f.ctx, task.ID)
	if err != nil || watch.LastNotifiedTurnID != failed.ID || roundPending(t, f, failed.RoundID) != receipt {
		t.Errorf("old completion removed new watch or receipt: %v", err)
	}
	exit.let(0)
	gate.let(1)
	if err == nil {
		waitTaskNote(t, f, failed.ID)
	}
	restartRoundService(t, f, ex)
	if _, err := f.database.PetTaskWatch(f.ctx, task.ID); err != nil || taskNoteCount(t, f, failed.ID) != 1 || petWorkPromptsWith(ex, "turn_id="+failed.ID, "deploy exploded") != 1 {
		t.Fatal("lost new failure after restart")
	}
}

func TestPetRoundBillingSecondRecovery(t *testing.T) {
	for _, mode := range []string{"before-success", "queued", "cancel-before-pause", "cancel-after-pause"} {
		t.Run(mode, func(t *testing.T) {
			queued := mode != "before-success"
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
			last, err := f.database.LatestTurnForAgent(f.ctx, petTaskID, "main")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec("UPDATE turns SET status='failed',waiting_reason='claude_billing',backend_session_id='',finished_at=? WHERE id=?", timeString(f.now), last.ID); err != nil {
				t.Fatal(err)
			}
			advance(time.Minute)
			exit := petWorkHoldStage(t, f, "status-exit", 2)
			f.service.settleRound(f.ctx, old.TaskID, old.RoundID)
			exit.wait(t, 0)
			exit.let(0)
			before := f.turnCount(t)
			submit := func(text string) domain.Turn {
				turn, err := f.service.SubmitOwnerWebMessageWithAttachments(f.ctx, petTaskID, "main", text, nil)
				if err != nil {
					t.Fatal(err)
				}
				return turn
			}
			start1, start2 := make(chan string, 1), make(chan string, 1)
			release1, release2 := make(chan struct{}), make(chan struct{})
			var one, two sync.Once
			finish1 := func() { one.Do(func() { close(release1) }) }
			defer finish1()
			finish2 := func() { two.Do(func() { close(release2) }) }
			defer finish2()
			advance(2 * time.Minute)
			ex.next.Store(&petWorkTestReply{err: backend.ErrClaudeBilling, started: start1, release: release1})
			first := submit("retry one")
			petWorkStarted(t, start1, "first recovery")
			advance(3 * time.Minute)
			second := submit("retry two")
			if second.ID != "" {
				t.Fatal("second request should wait")
			}
			if queued {
				fireRoundRetry(t, f)
				exit.wait(t, 1)
				exit.let(1)
				if taskNoteCount(t, f, old.ID) != 1 {
					t.Fatal("expected queued status note")
				}
			}
			cancel := func() {
				if err := f.service.RemovePetTaskWatch(f.ctx, old.TaskID); err != nil {
					t.Fatal(err)
				}
				if err := f.database.UpsertPetTaskWatch(f.ctx, old.TaskID, "manual", f.service.now()); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "cancel-before-pause" {
				cancel()
			}
			ex.next.Store(&petWorkTestReply{text: "recovered", started: start2, release: release2})
			advance(4 * time.Minute)
			finish1()
			secondID := petWorkStarted(t, start2, "queued recovery")
			waitForTurn(t, f.database, first.ID, domain.TurnFailed)
			if !queued {
				fireRoundRetry(t, f)
				exit.wait(t, 1)
				exit.let(1)
			}
			if mode == "cancel-after-pause" {
				cancel()
			}
			if mode == "queued" && !strings.HasPrefix(roundPending(t, f, old.RoundID), "notify:") {
				t.Fatal("billing pause did not restore the delivery receipt")
			}
			if got := petWorkPromptsWith(ex, "original deploy failed"); got != 0 {
				t.Fatal("delivered before recovery")
			}
			advance(5 * time.Minute)
			finish2()
			waitForTurn(t, f.database, secondID, domain.TurnSucceeded)
			if strings.HasPrefix(mode, "cancel-") {
				waitPetWorkIdle(t, f)
				restartRoundService(t, f, ex)
				if n := petWorkPromptsWith(ex, "original deploy failed"); n != 0 || f.turnCount(t) != before+2 || roundPending(t, f, old.RoundID) != "" {
					t.Fatalf("cancelled note revived: %d", n)
				}
				return
			}
			waitRoundReceipt(t, "executor received failure", func() bool { return petWorkPromptsWith(ex, "turn_id="+old.ID, "original deploy failed") > 0 })
			waitPetWorkIdle(t, f)
			restartRoundService(t, f, ex)
			if petWorkPromptsWith(ex, "turn_id="+old.ID, "original deploy failed") != 1 || f.turnCount(t) != before+3 || roundPending(t, f, old.RoundID) != "" {
				t.Fatal("wrong post-recovery count or receipt")
			}
		})
	}
}

// Preparation can finish just before the service stops, leaving the binding
// durable but activation missing. The new process must not prepare it twice.
func TestPetRoundPreparingPublishedBinding(t *testing.T) {
	f, ex := newPetWorkPollFixture(t)
	task := f.task("prepared", domain.TaskPreparing, time.Minute)
	if _, err := f.service.SubmitOwnerWebMessageWithAttachments(f.ctx, task.ID, "main", "published input", nil); err != nil {
		t.Fatal(err)
	}
	if err := f.database.UpdateTaskWorkspace(f.ctx, task.ID, f.workspace.RootPath, "", "", "", timeString(f.now)); err != nil {
		t.Fatal(err)
	}
	petWorkRestartAfterNote(t, f, ex)
	var calls atomic.Int32
	f.service.SetWorkspacePreparer(workspacePreparerFunc(func(context.Context, domain.Workspace, string, string, string, string, string) (PreparedWorkspace, error) {
		calls.Add(1)
		return PreparedWorkspace{}, errors.New("unexpected duplicate preparation")
	}))
	if _, err := f.database.RecoverInterrupted(f.ctx, f.now); err != nil {
		t.Fatal(err)
	}
	if err := f.service.ResumePending(f.ctx); err != nil {
		t.Fatal(err)
	}
	waitForTask(t, f.database, task.ID, domain.TaskWaitingUser)
	restartRoundService(t, f, ex)
	checkRoundSettled(t, f, task.ID, domain.TaskWaitingUser, 1)
	if calls.Load() != 0 || petWorkPromptsWith(ex, "published input") != 1 {
		t.Fatal("repeated preparation or input")
	}
}
