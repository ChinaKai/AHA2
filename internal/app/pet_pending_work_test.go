package app

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

type petWorkTestReply struct {
	text    string
	err     error
	started chan string
	release <-chan struct{}
}

type petWorkTestExecutor struct {
	stubExecutor
	next atomic.Pointer[petWorkTestReply]
}

func (e *petWorkTestExecutor) Execute(ctx context.Context, req ExecutionRequest, emit func(ExecutionEvent)) (ExecutionResult, error) {
	result, err := e.stubExecutor.Execute(ctx, req, emit)
	if reply := e.next.Swap(nil); reply != nil {
		if reply.started != nil {
			reply.started <- req.Turn.ID
			select {
			case <-reply.release:
			case <-ctx.Done():
				return result, ctx.Err()
			}
		}
		result.Reply, err = reply.text, reply.err
	}
	return result, err
}

func newPetWorkWakeFixture(t *testing.T) (*petDeskFixture, domain.Task, *petWorkTestExecutor) {
	t.Helper()
	executor := &petWorkTestExecutor{}
	f := newPetDeskFixtureWithExecutor(t, executor)
	waitForTask(t, f.database, petTaskID, domain.TaskWaitingUser)
	enablePetBrainTestAssistant(t, f.petTaskFixture, 15, false, 0, 0, 1)
	assistant, err := f.database.EnsureOwnerAssistant(f.ctx, f.now)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.database.UpdateOwnerPetFreeDailyTurns(f.ctx, assistant.ID, 0, f.now); err != nil {
		t.Fatal(err)
	}
	task := f.task("stuck", domain.TaskWaitingUser, 4*time.Hour)
	f.lifecycleTurn(task, "main", domain.TurnSucceeded, f.now.Add(-time.Hour))
	f.card(task.ID, "Waiting for a choice", nil, []string{"Which option?"}, f.now)
	f.lines(task, stallPatch("decision", "owner", "waiting", ""))
	if err := f.database.UpsertPetTaskWatch(f.ctx, task.ID, "manual", f.now); err != nil {
		t.Fatal(err)
	}
	return f, task, executor
}

func assertPetWorkPoll(t *testing.T, s *Service, ctx context.Context, device string, silent bool) {
	t.Helper()
	result, err := s.AskOwnerPetBrain(ctx, PetBrainContext{DeviceID: device, IdleSeconds: 900})
	if err != nil || result.SilentSkipped != silent {
		t.Fatalf("%s: silent=%t, want %t, err=%v", device, result.SilentSkipped, silent, err)
	}
}

func TestPetWorkNoopPersistsAndSkipsWithoutUsingBudget(t *testing.T) {
	f, _, executor := newPetWorkWakeFixture(t)
	state, err := f.service.PetWorkStateWithOptions(f.ctx, PetWorkStateOptions{inspectionOnly: true})
	if err != nil || !petHasPendingWork(state, err) || len(state.StuckTasks) != 1 {
		t.Fatalf("expected a stuck task: %+v, %v", state.StuckTasks, err)
	}
	before := f.turnCount(t)
	executor.next.Store(&petWorkTestReply{text: "  noop · no change"})
	assertPetWorkPoll(t, f.service, f.ctx, "first", false)
	waitForTask(t, f.database, petTaskID, domain.TaskWaitingUser)
	assertPetWorkPoll(t, f.service, f.ctx, "repeat", true)
	if turns := f.turnCount(t); turns != before+1 || petBrainRunCount(f.service, "repeat") != 0 {
		t.Fatalf("silent poll used a Turn or slot: turns=%d", turns)
	}
	skipped, err := f.database.CountPetSilentInspections(f.ctx, petTaskID, f.now, f.now.Add(time.Minute))
	if err != nil || skipped != 1 {
		t.Fatalf("silent inspection was not recorded: skipped=%d, err=%v", skipped, err)
	}
	if err := f.service.Shutdown(f.ctx); err != nil {
		t.Fatal(err)
	}

	reopened, err := store.Open(f.ctx, f.databasePath)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	restarted := NewService(reopened, nil, executor)
	defer restarted.Shutdown(f.ctx)
	now := f.now.Add(time.Minute)
	restarted.now = func() time.Time { return now }
	assertPetWorkPoll(t, restarted, f.ctx, "restart", true)
	now = now.Add(time.Minute)
	insights, err := restarted.PetInsights(f.ctx, nil)
	if err != nil || insights.Wakes.SilentSkipped != 2 || f.turnCount(t) != before+1 {
		t.Fatalf("same database after restart: %+v, %v", insights.Wakes, err)
	}
}

func TestPetWorkNoopInvalidatesOnStateChanges(t *testing.T) {
	f, task, executor := newPetWorkWakeFixture(t)
	agenda := f.service.petAgendaPath(f.ctx)
	wakeAndConfirm := func(name string) {
		t.Helper()
		executor.next.Store(&petWorkTestReply{text: "NOOP"})
		assertPetWorkPoll(t, f.service, f.ctx, name, false)
		waitForTask(t, f.database, petTaskID, domain.TaskWaitingUser)
		assertPetWorkPoll(t, f.service, f.ctx, name+"-repeat", true)
	}
	wakeAndConfirm("first")
	f.card(task.ID, "Waiting for a choice", nil, []string{"Which other option?"}, f.now)
	wakeAndConfirm("question-edit")
	line := stallPatch("decision", "owner", "waiting", "")
	blocker := "New evidence blocks a decision"
	line.Blocker = &blocker
	f.lines(task, line)
	wakeAndConfirm("line-edit")
	f.lifecycleTurn(task, "main", domain.TurnSucceeded, f.now.Add(-time.Hour))
	wakeAndConfirm("new-turn-same-time")

	if err := os.WriteFile(agenda, []byte("- [next] | Review the logs\n"), 0600); err != nil {
		t.Fatal(err)
	}
	wakeAndConfirm("new-agenda")
	if err := f.database.UpdateTaskStatus(f.ctx, task.ID, domain.TaskWaitingUser, domain.TaskActive, timeString(f.now), ""); err != nil {
		t.Fatal(err)
	}
	wakeAndConfirm("task-status")

	plugin := domain.ChannelPlugin{
		ID: "test-plugin", ProviderKey: "test", DisplayName: "test", ManifestVersion: 1,
		ProtocolMin: 1, ProtocolMax: 1, InstallState: "installed", Enabled: true,
	}
	if err := f.database.UpsertChannelPlugin(f.ctx, plugin); err != nil {
		t.Fatal(err)
	}
	owner := domain.Owner{ID: "wake-test-owner", Username: "owner", CreatedAt: f.now}
	if err := f.database.CreateOwner(f.ctx, owner); err != nil {
		t.Fatal(err)
	}
	if err := f.database.CreateChannelInstance(f.ctx, domain.ChannelInstance{
		ID: "channel-test", PluginID: plugin.ID, OwnerID: owner.ID, Name: "Channel test", Status: "error",
		HostProjectID: f.project.ID, HostWorkspaceID: f.workspace.ID, CreatedAt: f.now, UpdatedAt: f.now,
	}, nil); err != nil {
		t.Fatal(err)
	}
	wakeAndConfirm("channel-error")

	if err := os.Remove(agenda); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(agenda, 0700); err != nil {
		t.Fatal(err)
	}
	executor.next.Store(&petWorkTestReply{text: "NOOP"})
	assertPetWorkPoll(t, f.service, f.ctx, "inspection-read-error", false)
	waitForTask(t, f.database, petTaskID, domain.TaskWaitingUser)
	assertPetWorkPoll(t, f.service, f.ctx, "inspection-read-error-again", false)
	waitForTask(t, f.database, petTaskID, domain.TaskWaitingUser)
}

func TestPetWorkNoopRecordsTheSubmittedState(t *testing.T) {
	f, task, executor := newPetWorkWakeFixture(t)
	started, release := make(chan string, 1), make(chan struct{})
	executor.next.Store(&petWorkTestReply{text: "NOOP", started: started, release: release})
	assertPetWorkPoll(t, f.service, f.ctx, "first", false)
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("work wake did not start")
	}
	f.card(task.ID, "Received new information", nil, []string{"New question during work?"}, f.now)
	close(release)
	waitForTask(t, f.database, petTaskID, domain.TaskWaitingUser)
	executor.next.Store(&petWorkTestReply{text: "NOOP"})
	assertPetWorkPoll(t, f.service, f.ctx, "changed-mid-turn", false)
	waitForTask(t, f.database, petTaskID, domain.TaskWaitingUser)
	assertPetWorkPoll(t, f.service, f.ctx, "new-state-confirmed", true)
}

func TestPetWorkNoopIgnoresOtherTurnOutcomes(t *testing.T) {
	f, _, executor := newPetWorkWakeFixture(t)
	executor.next.Store(&petWorkTestReply{text: "NOOP", err: errors.New("executor failed")})
	assertPetWorkPoll(t, f.service, f.ctx, "failure", false)
	waitForTask(t, f.database, petTaskID, domain.TaskFailed)

	started := make(chan string, 1)
	executor.next.Store(&petWorkTestReply{text: "NOOP", started: started})
	assertPetWorkPoll(t, f.service, f.ctx, "interrupt", false)
	select {
	case turnID := <-started:
		if err := f.service.InterruptTurn(f.ctx, turnID); err != nil {
			t.Fatal(err)
		}
		waitForTurn(t, f.database, turnID, domain.TurnInterrupted)
	case <-time.After(10 * time.Second):
		t.Fatal("work wake did not start")
	}
	waitForTask(t, f.database, petTaskID, domain.TaskWaitingUser)

	executor.next.Store(&petWorkTestReply{text: "I have work to report."})
	assertPetWorkPoll(t, f.service, f.ctx, "work-reply", false)
	waitForTask(t, f.database, petTaskID, domain.TaskWaitingUser)
	executor.next.Store(&petWorkTestReply{text: "NOOP"})
	assertPetWorkPoll(t, f.service, f.ctx, "work-noop", false)
	waitForTask(t, f.database, petTaskID, domain.TaskWaitingUser)
	assertPetWorkPoll(t, f.service, f.ctx, "suppressed", true)

	executor.next.Store(&petWorkTestReply{text: "NOOP"})
	if _, err := f.service.SubmitOwnerWebMessageWithAttachments(f.ctx, petTaskID, "main", "Owner check-in", nil); err != nil {
		t.Fatal(err)
	}
	waitForTask(t, f.database, petTaskID, domain.TaskWaitingUser)
	assertPetWorkPoll(t, f.service, f.ctx, "after-owner", false)
	waitForTask(t, f.database, petTaskID, domain.TaskWaitingUser)
}

func TestPetWorkNoopAllowsFreeTimeAndDoesNotAffectScheduledMode(t *testing.T) {
	for _, scheduled := range []bool{false, true} {
		name := "free-time"
		if scheduled {
			name = "scheduled"
		}
		t.Run(name, func(t *testing.T) {
			f, _, executor := newPetWorkWakeFixture(t)
			assistant, err := f.database.EnsureOwnerAssistant(f.ctx, f.now)
			if err != nil {
				t.Fatal(err)
			}
			executor.next.Store(&petWorkTestReply{text: "NOOP"})
			assertPetWorkPoll(t, f.service, f.ctx, "work", false)
			waitForTask(t, f.database, petTaskID, domain.TaskWaitingUser)
			if err := f.database.UpdateOwnerPetFreeDailyTurns(f.ctx, assistant.ID, 1, f.now); err != nil {
				t.Fatal(err)
			}
			if scheduled {
				if err := f.database.UpdateOwnerPetWakeMode(f.ctx, assistant.ID, domain.PetWakeScheduled, f.now); err != nil {
					t.Fatal(err)
				}
			}
			assertPetWorkPoll(t, f.service, f.ctx, name, false)
			waitForTask(t, f.database, petTaskID, domain.TaskWaitingUser)
			prompts, _ := executor.requestHistory()
			gotFree := strings.Contains(prompts[len(prompts)-1], "[自由时间")
			assistant, err = f.database.OwnerAssistant(f.ctx, assistant.ID)
			if err != nil || gotFree == scheduled || (assistant.PetFreeUsed == 1) != gotFree {
				t.Fatalf("scheduled=%t free=%t used=%d err=%v", scheduled, gotFree, assistant.PetFreeUsed, err)
			}
			assertPetWorkPoll(t, f.service, f.ctx, "after-non-noop", false)
			waitForTask(t, f.database, petTaskID, domain.TaskWaitingUser)
		})
	}
}

func TestPetPendingWorkFingerprintUsesStableFields(t *testing.T) {
	minutes := 60
	state := PetWorkState{
		Inspection:    PetInspection{Health: "degraded", DegradedChannelCount: 1, pendingChannels: []petPendingChannel{{ID: "channel", Status: "error"}}},
		Notifications: []PetNotification{{ID: "new", Status: "open"}, {ID: "another", Status: "open"}},
		Corrections:   []PetCorrection{{eventID: "correction", status: "open"}},
		StuckTasks:    []PetStuckTask{{ID: "stuck", StuckOn: "owner", LastPetMessageMinutes: &minutes}},
		StalledTasks:  []PetStalledTask{{ID: "stalled", pendingState: petPendingTaskState{Lines: []PetStuckTaskLine{{ID: "line", Step: "first"}}}}},
		OpenTasks:     []PetOpenTask{{ID: "self-created", CreatedByPet: true, Status: "failed", pendingState: &petPendingTaskState{Goal: "Create"}}},
		Agenda:        "- [next] | Update\n- waiting | Ignore",
	}
	before := petPendingWorkFingerprint(state)
	state.Inspection.CheckedAt = "later"
	state.Inspection.UptimeMinutes++
	state.StuckTasks[0].WaitingMinutes++
	state.StalledTasks[0].IdleMinutes++
	state.OpenTasks[0].AgeMinutes++
	minutes++
	state.Agenda = " * [next] | Update\n- waiting | Different text"
	slices.Reverse(state.Notifications)
	if got := petPendingWorkFingerprint(state); got != before {
		t.Fatalf("elapsed time or ordering changed the hash: %s vs %s", before, got)
	}
	for _, change := range []func(){
		func() { state.Notifications[0].Status = "unread" },
		func() { state.Corrections[0].eventID = "another-correction" },
		func() { state.StalledTasks[0].pendingState.Lines[0].Step = "second" },
		func() { state.OpenTasks[0].pendingState.Goal = "Review" },
		func() { state.Inspection.pendingChannels[0].Status = "unavailable" },
		func() { minutes = 59 }, // The stuck Task is no longer eligible.
	} {
		change()
		after := petPendingWorkFingerprint(state)
		if after == before {
			t.Fatal("a substantive change did not change the hash")
		}
		before = after
	}
}

func TestPetPendingWorkFingerprintTracksStalledAndOpenTasks(t *testing.T) {
	f, _, _ := newPetWorkWakeFixture(t)
	stalled := f.task("stalled", domain.TaskWaitingUser, 2*time.Hour)
	f.lifecycleTurn(stalled, "main", domain.TurnSucceeded, f.now.Add(-time.Hour))
	f.lines(stalled, stallPatch("continue", "self", "open", ""))
	if err := f.database.UpsertPetTaskWatch(f.ctx, stalled.ID, "manual", f.now); err != nil {
		t.Fatal(err)
	}
	open := f.task("self-created", domain.TaskFailed, 2*time.Hour)
	if err := f.database.AppendPetEvent(f.ctx, domain.PetEvent{
		ID: "created", Actor: "pet", Kind: "task_created", Detail: open.ID, At: f.now,
	}); err != nil {
		t.Fatal(err)
	}
	f.card(open.ID, "Needs a decision", nil, []string{"Retry?"}, f.now)
	fingerprint := func() string {
		t.Helper()
		state, err := f.service.PetWorkStateWithOptions(f.ctx, PetWorkStateOptions{inspectionOnly: true})
		if err != nil || len(state.StalledTasks) != 1 || state.StalledTasks[0].ID != stalled.ID {
			t.Fatalf("stalled work missing: %+v, %v", state.StalledTasks, err)
		}
		return petPendingWorkFingerprint(state)
	}
	before := fingerprint()
	line := stallPatch("continue", "self", "open", "")
	step := "New step"
	line.Step = &step
	f.lines(stalled, line)
	after := fingerprint()
	if before == after {
		t.Fatal("stalled line edit did not change the fingerprint")
	}
	f.card(open.ID, "Needs a decision", nil, []string{"Change the plan?"}, f.now)
	if got := fingerprint(); got == after {
		t.Fatal("open Task question changed without changing the fingerprint")
	}
	before = fingerprint()
	now := f.now.Add(time.Minute)
	if err := f.database.UpdateTaskGoalWithEvent(f.ctx, domain.TaskGoalChange{
		TaskID: open.ID, GoalAfter: open.CurrentGoal, ChangeType: "pause", Reason: "Owner paused it", CreatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	after = fingerprint()
	if before == after {
		t.Fatal("paused failed Task is still eligible for a wake")
	}
	f.card(open.ID, "Paused", nil, []string{"Still paused?"}, now)
	if got := fingerprint(); got != after {
		t.Fatal("paused Task changed the fingerprint")
	}
}
