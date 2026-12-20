package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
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

func newPetWorkPollFixture(t *testing.T) (*petDeskFixture, *petWorkTestExecutor) {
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
	return f, executor
}

// The wake fixture has one followed Task that has waited an hour on the Owner.
func newPetWorkWakeFixture(t *testing.T) (*petDeskFixture, domain.Task, *petWorkTestExecutor) {
	t.Helper()
	f, executor := newPetWorkPollFixture(t)
	task := f.task("stuck", domain.TaskWaitingUser, 4*time.Hour)
	f.lifecycleTurn(task, "main", domain.TurnSucceeded, f.now.Add(-time.Hour))
	f.card(task.ID, "Waiting for a choice", nil, []string{"Which option?"}, f.now)
	f.lines(task, stallPatch("decision", "owner", "waiting", ""))
	if err := f.database.UpsertPetTaskWatch(f.ctx, task.ID, "manual", f.now); err != nil {
		t.Fatal(err)
	}
	return f, task, executor
}

// petWorkClock moves the service clock; Turns are stamped with it too.
func petWorkClock(f *petDeskFixture) func(time.Duration) {
	var offset atomic.Int64
	f.service.now = func() time.Time { return f.now.Add(time.Duration(offset.Load())) }
	return func(d time.Duration) { offset.Store(int64(d)) }
}

func (f *petDeskFixture) petCreated(task domain.Task) {
	f.t.Helper()
	if err := f.database.AppendPetEvent(f.ctx, domain.PetEvent{
		ID: "created-" + task.ID, Actor: "pet", Kind: "task_created", Detail: task.ID, At: f.now,
	}); err != nil {
		f.t.Fatal(err)
	}
}

func assertPetWorkPoll(t *testing.T, s *Service, ctx context.Context, device string, silent bool) {
	t.Helper()
	result, err := s.AskOwnerPetBrain(ctx, PetBrainContext{DeviceID: device, IdleSeconds: 900})
	if err != nil || result.SilentSkipped != silent {
		t.Fatalf("%s: silent=%t, want %t, err=%v", device, result.SilentSkipped, silent, err)
	}
}

// waitPetWorkIdle waits until the pet Task has no Turn or input in flight.
func waitPetWorkIdle(t *testing.T, f *petDeskFixture) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		_, active := f.database.ActiveTurn(f.ctx, petTaskID)
		pending, err := f.database.PendingInboxCount(f.ctx, petTaskID)
		if errors.Is(active, sql.ErrNoRows) && err == nil && pending == 0 {
			if task, err := f.database.Task(f.ctx, petTaskID); err == nil && task.Status != domain.TaskActive {
				return
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("pet Task did not become idle")
}

// petWorkWake polls, expects a wake with the given reply and waits for it.
func petWorkWake(t *testing.T, f *petDeskFixture, executor *petWorkTestExecutor, device, reply string) string {
	t.Helper()
	executor.next.Store(&petWorkTestReply{text: reply})
	assertPetWorkPoll(t, f.service, f.ctx, device, false)
	waitPetWorkIdle(t, f)
	prompts, _ := executor.requestHistory()
	return prompts[len(prompts)-1]
}

func petWorkSilent(t *testing.T, f *petDeskFixture, device string) {
	t.Helper()
	before := f.turnCount(t)
	assertPetWorkPoll(t, f.service, f.ctx, device, true)
	if got := f.turnCount(t); got != before {
		t.Fatalf("%s: a silent poll started a Turn (%d -> %d)", device, before, got)
	}
}

func TestPetWorkLedgerPreflight(t *testing.T) {
	f, executor := newPetWorkPollFixture(t)
	loopsPath, agendaPath := f.service.petCorePath(f.ctx, petCoreLoopsPath), f.service.petAgendaPath(f.ctx)
	if err := os.Remove(loopsPath); err != nil {
		t.Fatal(err)
	}
	state, err := f.service.PetWorkStateWithOptions(f.ctx, PetWorkStateOptions{inspectionOnly: true})
	if err != nil || state.OpenLoops != "" || len(petWorkCandidates(state, f.now)) != 0 {
		t.Fatalf("missing loops should leave preflight idle: loops=%q, err=%v", state.OpenLoops, err)
	}

	for _, tc := range []struct {
		name, loops, agenda string
		pending             bool
	}{
		{name: "self", loops: "- [SELF] | review", pending: true},
		{name: "open", loops: "- open | review", pending: true},
		{name: "loops-next", loops: "- Next | review", pending: true},
		{name: "waiting-loops", loops: "- owner | review\n- waiting | review\n- blocked | review\n- observe | review\n- paused | review\n- done | review"},
		{name: "closed-loops", loops: "## 已关闭\n### 保留记录\n- self | review\n- done | review"},
		{name: "agenda-next", agenda: "- next | review", pending: true},
		{name: "agenda-bracket-next", agenda: "- [next] | review", pending: true},
		{name: "agenda-legacy-next", agenda: "- [NEXT] review", pending: true},
		{name: "agenda-legacy-fields", agenda: "- [next] review | verify", pending: true},
		{name: "waiting-agenda", agenda: "- in_progress | review\n- waiting | review\n- paused | review\n- owner | review\n- blocked | review\n- done | review"},
		{name: "closed-agenda", agenda: "## 已关闭\n- next | review"},
		{name: "agenda-status-prefix", agenda: "- next_week | review\n- [next]review"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Each case is its own item, so every eligible one is new.
			loops := strings.ReplaceAll(tc.loops, "review", "review "+tc.name)
			agenda := strings.ReplaceAll(tc.agenda, "review", "review "+tc.name)
			if err := os.WriteFile(loopsPath, []byte(loops), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(agendaPath, []byte(agenda), 0600); err != nil {
				t.Fatal(err)
			}
			state, err := f.service.PetWorkStateWithOptions(f.ctx, PetWorkStateOptions{inspectionOnly: true})
			candidates := petWorkCandidates(state, f.now)
			if err != nil || state.OpenLoops != loops || (len(candidates) > 0) != tc.pending {
				t.Fatalf("preflight: loops=%q, agenda=%q, want pending=%t, got %+v, err=%v", state.OpenLoops, state.Agenda, tc.pending, candidates, err)
			}
			if tc.pending {
				// Editing a later column keeps the item and its version.
				state.OpenLoops += " | next step"
				state.Agenda += " | next step"
				edited := petWorkCandidates(state, f.now)
				if len(edited) != len(candidates) || edited[0].Key != candidates[0].Key || edited[0].Fingerprint != candidates[0].Fingerprint {
					t.Fatalf("a next-step edit changed the item: %+v vs %+v", candidates, edited)
				}
				petWorkWake(t, f, executor, tc.name, "Reviewed")
			} else {
				petWorkSilent(t, f, tc.name)
			}
		})
	}

	if err := os.Remove(loopsPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(loopsPath, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.PetWorkStateWithOptions(f.ctx, PetWorkStateOptions{inspectionOnly: true}); err == nil {
		t.Fatal("expected a loops read error")
	}
	prompt := petWorkWake(t, f, executor, "loops-read-error", "Checked")
	if !strings.Contains(prompt, "服务端没能读取巡检状态") || !strings.Contains(prompt, "key="+petWorkReadErrorKey) {
		t.Fatalf("read error was not explained:\n%s", prompt)
	}
	// The same failure does not wake the pet again; see
	// TestPetWorkReadFailureWakesOnceAndBacksOff.
	if _, err := f.service.AskOwnerPetBrain(f.ctx, PetBrainContext{DeviceID: "loops-read-error-again", IdleSeconds: 900}); !errors.Is(err, errPetReadFailureKnown) || !IsPetBrainSkip(err) {
		t.Fatalf("a known read failure woke the pet again: %v", err)
	}
}

// Work the pet pushes itself comes back after two hours even when nothing
// changed; any reply wording confirms it the same way.
func TestPetWorkLedgerRechecksAfterTwoHours(t *testing.T) {
	for _, tc := range []struct {
		path, active, inactive string
	}{
		{petCoreLoopsPath, "- self | Check release", "## 已关闭\n- self | Check release"},
		{petCoreLoopsPath, "- self | Check release", "- owner | Check release"},
		{petCoreAgendaPath, "- [next] Check release", "- waiting | Check release"},
	} {
		t.Run(tc.inactive, func(t *testing.T) {
			f, executor := newPetWorkPollFixture(t)
			advance := petWorkClock(f)
			path := f.service.petCorePath(f.ctx, tc.path)
			if err := os.WriteFile(path, []byte(tc.active), 0600); err != nil {
				t.Fatal(err)
			}
			before := f.turnCount(t)
			petWorkWake(t, f, executor, "initial", "Checked the release; it is still building.")
			advance(2*time.Hour - time.Second)
			petWorkSilent(t, f, "before-expiry")
			advance(2 * time.Hour)
			if prompt := petWorkWake(t, f, executor, "at-expiry", "NOOP"); !strings.Contains(prompt, "[到期复查]") {
				t.Fatalf("recheck wake did not say why:\n%s", prompt)
			}
			advance(2*time.Hour + time.Minute)
			petWorkSilent(t, f, "after-recheck")
			if err := os.WriteFile(path, []byte(tc.inactive), 0600); err != nil {
				t.Fatal(err)
			}
			advance(6 * time.Hour)
			petWorkSilent(t, f, "after-retirement")
			if got := f.turnCount(t); got != before+2 {
				t.Fatalf("got %d Turns, want %d", got, before+2)
			}
		})
	}
}

// The same state wakes once, whatever the reply says: the result is read
// from the Turn's outcome, never from a NOOP prefix.
func TestPetWorkSameStateWakesOnceWhateverTheReply(t *testing.T) {
	for _, reply := range []string{
		"NOOP",
		"  noop · no change",
		"等待群消息，未催办。",
		"Checked T-1: still waiting for the Owner; nothing to do.",
	} {
		t.Run(fmt.Sprintf("%q", reply), func(t *testing.T) {
			f, task, executor := newPetWorkWakeFixture(t)
			before := f.turnCount(t)
			prompt := petWorkWake(t, f, executor, "first", reply)
			if !strings.Contains(prompt, "[新出现] 任务") || !strings.Contains(prompt, "key=task:"+task.ID) {
				t.Fatalf("the wake did not list its item:\n%s", prompt)
			}
			petWorkSilent(t, f, "second")
			petWorkSilent(t, f, "third")
			if turns := f.turnCount(t); turns != before+1 || petBrainRunCount(f.service, "second") != 0 {
				t.Fatalf("repeat polls used a Turn or slot: turns=%d", turns)
			}
			skipped, err := f.database.CountPetSilentInspections(f.ctx, petTaskID, f.now, f.now.Add(time.Minute))
			if err != nil || skipped != 1 {
				t.Fatalf("silent inspections coalesce into one card: skipped=%d, err=%v", skipped, err)
			}
		})
	}
}

func TestPetWorkConfirmationSurvivesRestart(t *testing.T) {
	f, _, executor := newPetWorkWakeFixture(t)
	before := f.turnCount(t)
	petWorkWake(t, f, executor, "first", "等待 owner 回复，未催办。")
	petWorkSilent(t, f, "repeat")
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
	if err != nil || insights.Wakes.SilentSkipped != 2 || insights.Wakes.Noop != 1 || f.turnCount(t) != before+1 {
		t.Fatalf("same database after restart: %+v, %v", insights.Wakes, err)
	}
	// Waiting on the Owner has no fallback: only a change wakes it again.
	now = f.now.Add(5 * time.Hour)
	assertPetWorkPoll(t, restarted, f.ctx, "hours-later", true)
}

func TestPetWorkWakesOnlyOnSubstantiveChanges(t *testing.T) {
	f, task, executor := newPetWorkWakeFixture(t)
	advance := petWorkClock(f)
	agenda := f.service.petAgendaPath(f.ctx)
	replies := []string{"NOOP", "Nudged nobody.", "已查看", "Nothing new"}
	step := 0
	wakeOnce := func(name string) {
		t.Helper()
		petWorkWake(t, f, executor, name, replies[step%len(replies)])
		step++
		petWorkSilent(t, f, name+"-repeat")
	}
	wakeOnce("first")

	// Time passing, display prose, a line's step and unrelated Tasks.
	advance(20 * time.Minute)
	petWorkSilent(t, f, "time-passed")
	f.card(task.ID, "Still waiting for a choice", nil, []string{"Which option?"}, f.now)
	petWorkSilent(t, f, "card-status-prose")
	line := stallPatch("decision", "owner", "waiting", "")
	moved := "Prepared both options"
	line.Step = &moved
	f.lines(task, line)
	petWorkSilent(t, f, "line-step")
	unrelated := f.task("unrelated", domain.TaskWaitingUser, time.Hour)
	f.lifecycleTurn(unrelated, "main", domain.TurnSucceeded, f.now.Add(-time.Hour))
	f.card(unrelated.ID, "Waiting", nil, []string{"Anything?"}, f.now)
	petWorkSilent(t, f, "unrelated-task")

	f.card(task.ID, "Waiting for a choice", nil, []string{"Which other option?"}, f.now)
	wakeOnce("question-edit")
	blocker := "New evidence blocks a decision"
	line.Blocker = &blocker
	f.lines(task, line)
	wakeOnce("line-edit")
	second := stallPatch("rollout", "other", "blocked", "QA")
	f.lines(task, second)
	wakeOnce("second-line")
	f.lifecycleTurn(task, "main", domain.TurnSucceeded, f.now.Add(-time.Hour))
	wakeOnce("new-turn-same-time")

	if err := os.WriteFile(agenda, []byte("- [next] | Review the logs\n"), 0600); err != nil {
		t.Fatal(err)
	}
	wakeOnce("new-agenda")
	// Going away is not new work.
	if err := f.database.UpdateTaskStatus(f.ctx, task.ID, domain.TaskWaitingUser, domain.TaskActive, timeString(f.now), ""); err != nil {
		t.Fatal(err)
	}
	petWorkSilent(t, f, "task-left")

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
	wakeOnce("channel-error")

	if err := os.Remove(agenda); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(agenda, 0700); err != nil {
		t.Fatal(err)
	}
	petWorkWake(t, f, executor, "inspection-read-error", "NOOP")
	if _, err := f.service.AskOwnerPetBrain(f.ctx, PetBrainContext{DeviceID: "inspection-read-error-again", IdleSeconds: 900}); !errors.Is(err, errPetReadFailureKnown) {
		t.Fatalf("a known read failure woke the pet again: %v", err)
	}
}

// A state that cannot be read is one item. A lasting failure wakes the pet
// once, then only on its fallback or when the failure changes; the other
// items keep their versions and are checked again once reads recover.
func TestPetWorkReadFailureWakesOnceAndBacksOff(t *testing.T) {
	f, task, executor := newPetWorkWakeFixture(t)
	advance := petWorkClock(f)
	petWorkWake(t, f, executor, "before", "Waiting for the Owner.")
	before := f.turnCount(t)
	agenda := f.service.petAgendaPath(f.ctx)
	if err := os.Remove(agenda); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if err := os.Mkdir(agenda, 0700); err != nil {
		t.Fatal(err)
	}
	poll := func(at time.Duration) error {
		t.Helper()
		advance(at)
		executor.next.Store(&petWorkTestReply{text: "Looked at the read failure."})
		_, err := f.service.AskOwnerPetBrain(f.ctx, PetBrainContext{DeviceID: "server_autonomy", IdleSeconds: 300})
		waitPetWorkIdle(t, f)
		return err
	}
	for minute := 0; minute <= 20; minute += 5 {
		err := poll(time.Duration(minute) * time.Minute)
		switch {
		case minute == 0 && err != nil:
			t.Fatalf("the first read failure did not wake the pet: %v", err)
		case minute > 0 && (!errors.Is(err, errPetReadFailureKnown) || !IsPetBrainSkip(err)):
			t.Fatalf("minute %d: a known read failure must be a quiet skip: %v", minute, err)
		}
	}
	if got := f.turnCount(t); got != before+1 {
		t.Fatalf("a lasting read failure started %d Turns in 20 minutes", got-before)
	}
	prompts, _ := executor.requestHistory()
	if prompt := prompts[len(prompts)-1]; !strings.Contains(prompt, "key="+petWorkReadErrorKey) || strings.Contains(prompt, "key=task:") {
		t.Fatalf("the read failure wake must list only itself:\n%s", prompt)
	}
	items, err := f.database.PetWorkItems(f.ctx)
	if err != nil || items["task:"+task.ID].HandledFingerprint == "" || !items["task:"+task.ID].AbsentSince.IsZero() {
		t.Fatalf("the read failure touched the other items: %+v, %v", items["task:"+task.ID], err)
	}
	// The fallback brings the same failure back after two hours.
	if err := poll(2*time.Hour + time.Minute); err != nil {
		t.Fatalf("the read failure fallback did not wake the pet: %v", err)
	}
	if got := f.turnCount(t); got != before+2 {
		t.Fatalf("got %d Turns, want 2", got-before)
	}
	// Reads recover 40 minutes later: the Task's confirmed item is still
	// known, so nothing wakes.
	if err := os.Remove(agenda); err != nil {
		t.Fatal(err)
	}
	advance(2*time.Hour + 41*time.Minute)
	petWorkSilent(t, f, "recovered")
	if got := f.turnCount(t); got != before+2 {
		t.Fatalf("recovery re-reported old items: %d Turns", got-before)
	}
}

func TestPetWorkConfirmsOnlyTheQueuedVersion(t *testing.T) {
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
	waitPetWorkIdle(t, f)
	if prompt := petWorkWake(t, f, executor, "changed-mid-turn", "NOOP"); !strings.Contains(prompt, "[有变化]") {
		t.Fatalf("the newer version was not offered as a change:\n%s", prompt)
	}
	petWorkSilent(t, f, "new-state-confirmed")
}

// A failed or interrupted wake confirms nothing and backs off before the
// same items are offered again.
func TestPetWorkFailedAndInterruptedWakesRetryWithBackoff(t *testing.T) {
	f, _, executor := newPetWorkWakeFixture(t)
	advance := petWorkClock(f)
	before := f.turnCount(t)
	executor.next.Store(&petWorkTestReply{text: "NOOP", err: errors.New("executor failed")})
	assertPetWorkPoll(t, f.service, f.ctx, "failure", false)
	waitForTask(t, f.database, petTaskID, domain.TaskFailed)
	waitPetWorkIdle(t, f)

	advance(4 * time.Minute)
	_, _ = f.service.AskOwnerPetBrain(f.ctx, PetBrainContext{DeviceID: "backing-off", IdleSeconds: 900})
	if got := f.turnCount(t); got != before+1 {
		t.Fatalf("a failed wake was retried before its backoff: %d Turns", got)
	}

	advance(5 * time.Minute)
	started := make(chan string, 1)
	executor.next.Store(&petWorkTestReply{text: "NOOP", started: started})
	assertPetWorkPoll(t, f.service, f.ctx, "retry", false)
	select {
	case turnID := <-started:
		if err := f.service.InterruptTurn(f.ctx, turnID); err != nil {
			t.Fatal(err)
		}
		waitForTurn(t, f.database, turnID, domain.TurnInterrupted)
	case <-time.After(10 * time.Second):
		t.Fatal("retry wake did not start")
	}
	waitPetWorkIdle(t, f)
	prompts, _ := executor.requestHistory()
	if !strings.Contains(prompts[len(prompts)-1], "[重试]") {
		t.Fatalf("retry wake did not say so:\n%s", prompts[len(prompts)-1])
	}

	// The second failure doubles the backoff to ten minutes.
	advance(14 * time.Minute)
	petWorkSilent(t, f, "second-backoff")
	advance(15 * time.Minute)
	petWorkWake(t, f, executor, "second-retry", "Handled")
	advance(16 * time.Minute)
	petWorkSilent(t, f, "confirmed")
}

// Owner chat is a separate input: whatever its reply says, it neither
// confirms nor reopens inspection items.
func TestPetWorkOwnerChatDoesNotAffectScheduling(t *testing.T) {
	f, _, executor := newPetWorkWakeFixture(t)
	petWorkWake(t, f, executor, "work", "Waiting for the Owner.")
	for i, reply := range []string{"NOOP", "I will nudge the Task now.", "好的"} {
		executor.next.Store(&petWorkTestReply{text: reply})
		if _, err := f.service.SubmitOwnerWebMessageWithAttachments(f.ctx, petTaskID, "main", "Owner check-in", nil); err != nil {
			t.Fatal(err)
		}
		waitPetWorkIdle(t, f)
		petWorkSilent(t, f, fmt.Sprintf("after-owner-%d", i))
	}
}

func TestPetWorkFreeTimeAndScheduledMode(t *testing.T) {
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
			petWorkWake(t, f, executor, "work", "Nothing to push.")
			if err := f.database.UpdateOwnerPetFreeDailyTurns(f.ctx, assistant.ID, 1, f.now); err != nil {
				t.Fatal(err)
			}
			if scheduled {
				if err := f.database.UpdateOwnerPetWakeMode(f.ctx, assistant.ID, domain.PetWakeScheduled, f.now); err != nil {
					t.Fatal(err)
				}
			}
			prompt := petWorkWake(t, f, executor, name, "Spent the turn.")
			gotFree := strings.Contains(prompt, "[自由时间")
			assistant, err = f.database.OwnerAssistant(f.ctx, assistant.ID)
			if err != nil || gotFree == scheduled || (assistant.PetFreeUsed == 1) != gotFree {
				t.Fatalf("scheduled=%t free=%t used=%d err=%v", scheduled, gotFree, assistant.PetFreeUsed, err)
			}
			if scheduled {
				// The schedule keeps waking while work exists.
				petWorkWake(t, f, executor, "scheduled-again", "Still waiting.")
			} else {
				// Free time is used up and nothing is due.
				petWorkSilent(t, f, "after-free-time")
			}
		})
	}
}

func petWorkFingerprints(state PetWorkState, now time.Time) map[string]string {
	result := map[string]string{}
	for _, candidate := range petWorkCandidates(state, now) {
		result[candidate.Key] = candidate.Fingerprint
	}
	return result
}

func TestPetWorkCandidatesUseStableFields(t *testing.T) {
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	minutes := 60
	state := PetWorkState{
		Inspection:    PetInspection{Health: "degraded", DegradedChannelCount: 1, pendingChannels: []petPendingChannel{{ID: "channel", Status: "error", Pending: 3}}},
		Notifications: []PetNotification{{ID: "new", Status: "open"}, {ID: "another", Status: "open"}},
		Corrections:   []PetCorrection{{eventID: "correction", status: "open"}},
		StuckTasks:    []PetStuckTask{{ID: "stuck", StuckOn: "owner", LastPetMessageMinutes: &minutes}},
		StalledTasks:  []PetStalledTask{{ID: "stalled", pendingState: petPendingTaskState{Lines: []PetStuckTaskLine{{ID: "line", Step: "first", Blocker: "none"}}}}},
		OpenTasks:     []PetOpenTask{{ID: "self-created", CreatedByPet: true, Status: "failed", pendingState: &petPendingTaskState{Goal: "Create"}}},
		Agenda:        "- [next] | Update\n- waiting | Ignore",
	}
	before := petWorkFingerprints(state, now)
	if len(before) != 8 {
		t.Fatalf("expected one item per notification, correction, channel, Task and agenda row: %v", before)
	}
	state.Inspection.CheckedAt = "later"
	state.Inspection.UptimeMinutes++
	state.Inspection.pendingChannels[0].Pending++
	state.StuckTasks[0].WaitingMinutes++
	state.StalledTasks[0].IdleMinutes++
	state.StalledTasks[0].pendingState.Lines[0].Step = "second"
	state.StalledTasks[0].pendingState.UpdatedAt = "later"
	state.OpenTasks[0].AgeMinutes++
	minutes++
	state.Agenda = " * [next] | Update | next step\n- waiting | Different text"
	slices.Reverse(state.Notifications)
	if got := petWorkFingerprints(state, now); !mapsEqual(got, before) {
		t.Fatalf("elapsed time, counts or ordering changed an item: %v vs %v", before, got)
	}
	for _, change := range []func(){
		func() { state.Notifications[0].Status = "unread" },
		func() { state.Corrections[0].eventID = "another-correction" },
		func() { state.StalledTasks[0].pendingState.Lines[0].Blocker = "QA" },
		func() { state.OpenTasks[0].pendingState.Goal = "Review" },
		func() { state.Inspection.pendingChannels[0].Status = "unavailable" },
		func() { state.Inspection.pendingChannels[0].DeadLetter = 1 },
		func() { state.Agenda = "- [next] | Update the release" },
	} {
		change()
		after := petWorkFingerprints(state, now)
		if mapsEqual(after, before) {
			t.Fatal("a substantive change did not change an item")
		}
		before = after
	}
	// The message cooldown neither changes an item nor hides a version the
	// pet has not confirmed; the wake marks it so the pet does not nudge
	// again. It only delays the timed recheck of a confirmed version.
	minutes = 59
	if got := petWorkFingerprints(state, now); !mapsEqual(got, before) {
		t.Fatal("the cooldown changed an item")
	}
	candidates := petWorkCandidates(state, now)
	due, _ := petDueWorkItems(candidates, petWorkSynced(candidates, now), now)
	if !slices.ContainsFunc(due, func(item domain.PetWakeItem) bool {
		return item.Key == "task:stuck" && item.Hold == petWorkHoldCooldown
	}) {
		t.Fatalf("a new version during the cooldown must wake, marked: %+v", due)
	}
	state.StalledTasks[0].LastPetMessageMinutes = &minutes
	candidates = petWorkCandidates(state, now)
	confirmed := petWorkSynced(candidates, now.Add(-3*time.Hour))
	for key, item := range confirmed {
		item.HandledFingerprint, item.HandledAt = item.Fingerprint, now.Add(-3*time.Hour)
		confirmed[key] = item
	}
	due, _ = petDueWorkItems(candidates, confirmed, now)
	if slices.ContainsFunc(due, func(item domain.PetWakeItem) bool { return item.Key == "task:stalled" }) {
		t.Fatalf("a timed recheck ran during the cooldown: %+v", due)
	}
	minutes = 60 // a minute later
	due, _ = petDueWorkItems(petWorkCandidates(state, now.Add(time.Minute)), confirmed, now.Add(time.Minute))
	if !slices.ContainsFunc(due, func(item domain.PetWakeItem) bool {
		return item.Key == "task:stalled" && item.Reason == petWorkReasonDue
	}) {
		t.Fatalf("the cooldown did not end: %+v", due)
	}
}

// petWorkSynced is the stored state SyncPetWorkItems leaves for items seen
// for the first time at `at`, including the hold baseline.
func petWorkSynced(candidates []petWorkCandidate, at time.Time) map[string]store.PetWorkItem {
	stored := make(map[string]store.PetWorkItem, len(candidates))
	for _, candidate := range candidates {
		item := store.PetWorkItem{Key: candidate.Key, Kind: candidate.Kind, Fingerprint: candidate.Fingerprint, FirstSeenAt: at, LastSeenAt: at, ChangedAt: at}
		stored[candidate.Key] = item
	}
	return stored
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for key, value := range a {
		if b[key] != value {
			return false
		}
	}
	return true
}

func TestPetWorkTracksStalledAndOpenTasks(t *testing.T) {
	f, _, _ := newPetWorkWakeFixture(t)
	stalled := f.task("stalled", domain.TaskWaitingUser, 2*time.Hour)
	f.lifecycleTurn(stalled, "main", domain.TurnSucceeded, f.now.Add(-time.Hour))
	f.lines(stalled, stallPatch("continue", "self", "open", ""))
	if err := f.database.UpsertPetTaskWatch(f.ctx, stalled.ID, "manual", f.now); err != nil {
		t.Fatal(err)
	}
	open := f.task("self-created", domain.TaskFailed, 2*time.Hour)
	f.petCreated(open)
	f.card(open.ID, "Needs a decision", nil, []string{"Retry?"}, f.now)
	items := func() map[string]string {
		t.Helper()
		state, err := f.service.PetWorkStateWithOptions(f.ctx, PetWorkStateOptions{inspectionOnly: true})
		if err != nil {
			t.Fatal(err)
		}
		return petWorkFingerprints(state, f.now)
	}
	state, err := f.service.PetWorkStateWithOptions(f.ctx, PetWorkStateOptions{inspectionOnly: true})
	if err != nil || len(state.StalledTasks) != 1 || state.StalledTasks[0].ID != stalled.ID {
		t.Fatalf("stalled work missing: %+v, %v", state.StalledTasks, err)
	}
	before := items()
	if before["task:"+stalled.ID] == "" || before["task:"+open.ID] == "" {
		t.Fatalf("stalled and failed pet Tasks are items: %v", before)
	}
	line := stallPatch("continue", "self", "open", "")
	step := "New step"
	line.Step = &step
	f.lines(stalled, line)
	if after := items(); !mapsEqual(after, before) {
		t.Fatal("a step edit changed the stalled Task")
	}
	owner := "owner"
	line.Owner = &owner
	f.lines(stalled, line)
	after := items()
	if after["task:"+stalled.ID] == before["task:"+stalled.ID] {
		t.Fatal("a line handed to the Owner did not change the item")
	}
	f.card(open.ID, "Needs a decision", nil, []string{"Change the plan?"}, f.now)
	if got := items(); got["task:"+open.ID] == after["task:"+open.ID] {
		t.Fatal("open Task question changed without changing the item")
	}
	now := f.now.Add(time.Minute)
	if err := f.database.UpdateTaskGoalWithEvent(f.ctx, domain.TaskGoalChange{
		TaskID: open.ID, GoalAfter: open.CurrentGoal, ChangeType: "pause", Reason: "Owner paused it", CreatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	paused := items()
	if _, ok := paused["task:"+open.ID]; ok {
		t.Fatal("paused failed Task is still an item")
	}
	f.card(open.ID, "Paused", nil, []string{"Still paused?"}, now)
	if got := items(); !mapsEqual(got, paused) {
		t.Fatal("paused Task changed the items")
	}
}

// open, stuck and stalled are views of one Task. Waiting longer on the same
// person is the same cause; becoming the pet's to push is not.
func TestPetWorkOpenStuckStalledWakeOncePerCause(t *testing.T) {
	f, executor := newPetWorkPollFixture(t)
	advance := petWorkClock(f)
	waiting := f.task("mine", domain.TaskWaitingUser, time.Hour)
	f.petCreated(waiting)
	f.lifecycleTurn(waiting, "main", domain.TurnSucceeded, f.now)
	f.card(waiting.ID, "Waiting for a choice", nil, []string{"A or B?"}, f.now)
	f.lines(waiting, stallPatch("decision", "owner", "waiting", ""))
	petWorkWake(t, f, executor, "open", "Asked nobody yet.")
	advance(31 * time.Minute)
	state, err := f.service.PetWorkStateWithOptions(f.ctx, PetWorkStateOptions{inspectionOnly: true})
	if err != nil || len(state.StuckTasks) != 1 {
		t.Fatalf("the Task should be stuck by now: %+v, %v", state.StuckTasks, err)
	}
	petWorkSilent(t, f, "stuck-same-cause")

	pushed := f.task("push", domain.TaskWaitingUser, time.Hour)
	f.petCreated(pushed)
	f.lifecycleTurn(pushed, "main", domain.TurnSucceeded, f.now.Add(31*time.Minute))
	f.lines(pushed, stallPatch("continue", "self", "open", ""))
	if prompt := petWorkWake(t, f, executor, "open-self", "Will push later."); !strings.Contains(prompt, "key=task:push") {
		t.Fatalf("new pet Task missing:\n%s", prompt)
	}
	advance(47 * time.Minute)
	if prompt := petWorkWake(t, f, executor, "stalled", "Pushed."); !strings.Contains(prompt, "[有变化] 任务") || strings.Contains(prompt, "key=task:mine") {
		t.Fatalf("becoming stalled is one more wake for that Task only:\n%s", prompt)
	}
	advance(48 * time.Minute)
	petWorkSilent(t, f, "stalled-confirmed")
}

// The 1122 case: a resident Task that receives group messages itself is
// handed back. It stays as it is, the pet stops nudging it, and a new
// anomaly elsewhere still wakes the pet for that anomaly only.
func TestPetWorkHandedBackTaskOnlyNewAnomalyWakes(t *testing.T) {
	f, executor := newPetWorkPollFixture(t)
	advance := petWorkClock(f)
	resident := f.task("resident", domain.TaskWaitingUser, 3*time.Hour)
	f.petCreated(resident)
	f.lifecycleTurn(resident, "main", domain.TurnSucceeded, f.now.Add(-time.Hour))
	f.card(resident.ID, "Waiting for group messages", []string{"Read the next group message"}, nil, f.now)
	f.lines(resident, stallPatch("intake", "self", "open", ""))
	if prompt := petWorkWake(t, f, executor, "resident", "等待群消息，未催办。"); !strings.Contains(prompt, "key=task:resident") {
		t.Fatalf("resident Task was not listed before the hand-back:\n%s", prompt)
	}
	cardBefore, err := f.database.TaskStateCards(f.ctx, []string{resident.ID})
	if err != nil {
		t.Fatal(err)
	}

	out, err := f.service.PetMCPTool(f.ctx, "aha_task_lifecycle", json.RawMessage(`{"action":"hand_back","input":{"task_id":"resident"}}`))
	if err != nil || !strings.Contains(out, `"followup":"handed_back"`) || !strings.Contains(out, `"changed":true`) {
		t.Fatalf("hand_back: %s, %v", out, err)
	}
	advance(3 * time.Hour)
	petWorkSilent(t, f, "handed-back")

	other := f.task("other", domain.TaskWaitingUser, 2*time.Hour)
	f.lifecycleTurn(other, "main", domain.TurnSucceeded, f.now.Add(-time.Hour))
	f.card(other.ID, "Waiting for a choice", nil, []string{"Which option?"}, f.now)
	f.lines(other, stallPatch("decision", "owner", "waiting", ""))
	if err := f.database.UpsertPetTaskWatch(f.ctx, other.ID, "manual", f.now); err != nil {
		t.Fatal(err)
	}
	prompt := petWorkWake(t, f, executor, "new-anomaly", "Asked the Owner.")
	if !strings.Contains(prompt, "key=task:other") || strings.Contains(prompt, "key=task:resident") {
		t.Fatalf("only the new anomaly should be listed:\n%s", prompt)
	}
	assistant, err := f.database.EnsureOwnerAssistant(f.ctx, f.now)
	if err != nil {
		t.Fatal(err)
	}
	setViewTasks := func(on bool) {
		t.Helper()
		if err := f.database.UpdateOwnerPetPermissions(f.ctx, assistant.ID, on, assistant.PetAllowCreateTasks, assistant.PetAllowCreateWorkspaces,
			assistant.PetAllowMessageTasks, assistant.PetAllowManageModels, assistant.PetAllowManageKnowledge,
			assistant.PetAllowManageChannels, assistant.PetAllowManageSystem, f.now); err != nil {
			t.Fatal(err)
		}
	}
	setViewTasks(false)
	if _, err := f.service.PetMCPTool(f.ctx, "aha_task_lifecycle", json.RawMessage(`{"action":"hand_back","input":{"task_id":"other"}}`)); err == nil {
		t.Fatal("handing back a Task the pet did not create needs view_tasks")
	}
	setViewTasks(assistant.PetAllowViewTasks)

	// The Task itself is untouched and still listed, marked handed back.
	task, err := f.database.Task(f.ctx, resident.ID)
	cardAfter, cardErr := f.database.TaskStateCards(f.ctx, []string{resident.ID})
	if err != nil || cardErr != nil || task.Status != domain.TaskWaitingUser || !jsonEqual(cardBefore, cardAfter) {
		t.Fatalf("hand-back changed the Task: %+v, %v, %v", task, err, cardErr)
	}
	if _, err := f.database.PetTaskWatch(f.ctx, resident.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("hand-back created a watch: %v", err)
	}
	state, err := f.service.PetWorkStateWithOptions(f.ctx, PetWorkStateOptions{inspectionOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range state.StalledTasks {
		if row.ID == resident.ID {
			t.Fatal("handed-back Task is still stalled")
		}
	}
	listed := slices.ContainsFunc(state.OpenTasks, func(row PetOpenTask) bool {
		return row.ID == resident.ID && row.Followup == domain.PetFollowupHandedBack && !row.NeedsAttention
	})
	if !listed || state.Inspection.AttentionTasks != 0 {
		t.Fatalf("handed-back Task should stay listed without attention: %+v, attention=%d", state.OpenTasks, state.Inspection.AttentionTasks)
	}

	if _, err := f.service.PetMCPTool(f.ctx, "aha_task_lifecycle", json.RawMessage(`{"action":"reclaim","input":{"task_id":"resident"}}`)); err != nil {
		t.Fatal(err)
	}
	if prompt := petWorkWake(t, f, executor, "reclaimed", "Back on it."); !strings.Contains(prompt, "key=task:resident") {
		t.Fatalf("reclaimed Task was not offered again:\n%s", prompt)
	}
}

func jsonEqual(a, b any) bool {
	left, _ := json.Marshal(a)
	right, _ := json.Marshal(b)
	return string(left) == string(right)
}

// A recheck the pet registers during its wake survives that wake's own
// confirmation; a change still wakes the pet earlier.
func TestPetWorkRecheckRegisteredDuringTheWake(t *testing.T) {
	f, task, executor := newPetWorkWakeFixture(t)
	advance := petWorkClock(f)
	started, release := make(chan string, 1), make(chan struct{})
	executor.next.Store(&petWorkTestReply{text: "Will look again in three hours.", started: started, release: release})
	assertPetWorkPoll(t, f.service, f.ctx, "first", false)
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("wake did not start")
	}
	if _, err := f.service.PetMCPTool(f.ctx, "aha_task_lifecycle", json.RawMessage(`{"action":"recheck","input":{"item":"task:missing","minutes":180}}`)); err == nil {
		t.Fatal("rechecking an unknown item should fail")
	}
	out, err := f.service.PetMCPTool(f.ctx, "aha_task_lifecycle", json.RawMessage(`{"action":"recheck","input":{"item":"task:`+task.ID+`","minutes":180}}`))
	if err != nil || !strings.Contains(out, `"next_check_at"`) {
		t.Fatalf("recheck: %s, %v", out, err)
	}
	close(release)
	waitPetWorkIdle(t, f)
	advance(2 * time.Hour)
	petWorkSilent(t, f, "before-recheck")
	advance(3 * time.Hour)
	if prompt := petWorkWake(t, f, executor, "at-recheck", "Looked again."); !strings.Contains(prompt, "[到期复查]") {
		t.Fatalf("recheck wake did not say why:\n%s", prompt)
	}
	advance(3*time.Hour + time.Minute)
	petWorkSilent(t, f, "after-recheck")

	// Outside a wake Turn there is nothing to settle the request, so it is
	// refused rather than confirming the item early.
	if _, err := f.service.RecheckPetWork(f.ctx, "task:"+task.ID, 600); err == nil || !strings.Contains(err.Error(), "inspection wake") {
		t.Fatalf("a recheck outside a wake: %v", err)
	}
	f.card(task.ID, "Waiting for a choice", nil, []string{"Which option, now?"}, f.now)
	petWorkWake(t, f, executor, "changed-before-recheck", "Saw the change.")
}

// A Task waiting for an approval's result is held; the result is its own
// event. One the pet already handled stays quiet when the approval resolves.
func TestPetWorkApprovalHoldsUntilTheResult(t *testing.T) {
	f, task, executor := newPetWorkWakeFixture(t)
	approve := func(id string) {
		t.Helper()
		if err := f.database.CreatePetApproval(f.ctx, domain.PetApproval{
			ID: id, Kind: "owner_decision", Title: "Pick an option", Status: petApprovalPending,
			Payload: fmt.Sprintf(`{"task_id":%q}`, task.ID), CreatedAt: f.now,
		}); err != nil {
			t.Fatal(err)
		}
	}
	// The pet never confirmed a version before the approval, so the server
	// cannot tell what the approval covers: it wakes the pet once, marked,
	// and then waits for the result.
	approve("approval-1")
	if prompt := petWorkWake(t, f, executor, "unconfirmed-under-approval", "Noted."); !strings.Contains(prompt, petWorkHoldText(false, petWorkHoldApproval)) {
		t.Fatalf("the first sighting under an approval is not marked:\n%s", prompt)
	}
	petWorkSilent(t, f, "held")
	// The pet already saw this version; the result reaches it as its own
	// wake (ResolvePetApproval in the service), not through the inspection.
	if err := f.database.ResolvePetApproval(f.ctx, "approval-1", petApprovalRejected, "no", f.now); err != nil {
		t.Fatal(err)
	}
	petWorkSilent(t, f, "released")
	approve("approval-2")
	petWorkSilent(t, f, "held-again")
	if err := f.database.ResolvePetApproval(f.ctx, "approval-2", petApprovalRejected, "no", f.now); err != nil {
		t.Fatal(err)
	}
	petWorkSilent(t, f, "handled-before-the-approval")
}

// A status notification carries the Task's item, so the next inspection
// does not wake the pet again for the same change.
func TestPetWorkStatusWakeCoversTheInspection(t *testing.T) {
	f, executor := newPetWorkPollFixture(t)
	task := f.task("watched", domain.TaskWaitingUser, time.Hour)
	f.petCreated(task)
	f.lifecycleTurn(task, "main", domain.TurnSucceeded, f.now)
	f.card(task.ID, "Waiting for a choice", nil, []string{"A or B?"}, f.now)
	if err := f.database.UpsertPetTaskWatch(f.ctx, task.ID, "created", f.now); err != nil {
		t.Fatal(err)
	}
	before := f.turnCount(t)
	executor.next.Store(&petWorkTestReply{text: "Saw the update."})
	f.service.deliverPetTaskStatusMessage(task.ID, f.service.petTaskStatusWake(f.ctx, task.ID, "[任务动态] watched waiting_user"), false)
	waitPetWorkIdle(t, f)
	if f.turnCount(t) != before+1 {
		t.Fatal("status notification did not wake the pet")
	}
	petWorkSilent(t, f, "after-status-wake")
	f.card(task.ID, "Waiting for a choice", nil, []string{"A, B or C?"}, f.now)
	petWorkWake(t, f, executor, "later-change", "Saw it.")
}

// A wake that shares its Turn with Owner input was not an independent
// inspection: it confirms nothing, so the next poll offers the item again.
func TestPetWorkMixedWithOwnerInputConfirmsNothing(t *testing.T) {
	f, executor := newPetWorkPollFixture(t)
	task := f.task("watched", domain.TaskWaitingUser, time.Hour)
	f.petCreated(task)
	f.lifecycleTurn(task, "main", domain.TurnSucceeded, f.now)
	f.card(task.ID, "Waiting for a choice", nil, []string{"A or B?"}, f.now)
	if err := f.database.UpsertPetTaskWatch(f.ctx, task.ID, "created", f.now); err != nil {
		t.Fatal(err)
	}
	// Hold an Owner chat Turn, then queue a status wake and more Owner chat
	// behind it, so they share the next batch.
	started, release := make(chan string, 1), make(chan struct{})
	executor.next.Store(&petWorkTestReply{text: "On it.", started: started, release: release})
	if _, err := f.service.SubmitOwnerWebMessageWithAttachments(f.ctx, petTaskID, "main", "First Owner message", nil); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("owner Turn did not start")
	}
	f.service.deliverPetTaskStatusMessage(task.ID, f.service.petTaskStatusWake(f.ctx, task.ID, "[任务动态] watched waiting_user"), false)
	if _, err := f.service.SubmitOwnerWebMessageWithAttachments(f.ctx, petTaskID, "main", "Second Owner message", nil); err != nil {
		t.Fatal(err)
	}
	close(release)
	waitPetWorkIdle(t, f)
	wakes, err := f.database.ReconcilePetWorkWakes(f.ctx, petTaskID, f.now, nil)
	if err != nil || len(wakes) != 0 {
		t.Fatalf("wakes left unsettled after the Turns ended: %+v, %v", wakes, err)
	}
	turn, err := f.database.LatestTurnForAgent(f.ctx, petTaskID, "main")
	if err != nil {
		t.Fatal(err)
	}
	if wake, err := f.database.PetWorkWakeForTurn(f.ctx, petTaskID, turn.ID, turn.InboxBatchID); err != nil || wake.Status != store.PetWorkWakeMixed {
		t.Fatalf("status wake should settle as mixed: %+v, %v", wake, err)
	}
	if prompt := petWorkWake(t, f, executor, "after-mixed", "Checked."); !strings.Contains(prompt, "key=task:"+task.ID) {
		t.Fatalf("the item was not offered again after a mixed wake:\n%s", prompt)
	}
	petWorkSilent(t, f, "after-independent-wake")
}

func TestPetWorkConcurrentPollsWakeOnce(t *testing.T) {
	f, _, executor := newPetWorkWakeFixture(t)
	before := f.turnCount(t)
	started, release := make(chan string, 1), make(chan struct{})
	executor.next.Store(&petWorkTestReply{text: "Handled", started: started, release: release})
	var wg sync.WaitGroup
	var woke, silent, busy atomic.Int32
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			result, err := f.service.AskOwnerPetBrain(f.ctx, PetBrainContext{DeviceID: fmt.Sprintf("device-%d", i), IdleSeconds: 900})
			switch {
			case errors.Is(err, errPetBrainBusy):
				busy.Add(1)
			case err != nil:
				t.Errorf("device-%d: %v", i, err)
			case result.SilentSkipped:
				silent.Add(1)
			default:
				woke.Add(1)
			}
		}()
	}
	wg.Wait()
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("wake did not start")
	}
	close(release)
	waitPetWorkIdle(t, f)
	if woke.Load() != 1 || woke.Load()+silent.Load()+busy.Load() != 8 || f.turnCount(t) != before+1 {
		t.Fatalf("woke=%d silent=%d busy=%d turns=%d", woke.Load(), silent.Load(), busy.Load(), f.turnCount(t)-before)
	}
	petWorkSilent(t, f, "after-concurrent")
}

// A gone item is remembered for a while, so a flapping state does not wake
// the pet; once forgotten, its return is new.
func TestPetWorkItemThatReturnsAfterItWasForgottenWakesAgain(t *testing.T) {
	f, task, executor := newPetWorkWakeFixture(t)
	advance := petWorkClock(f)
	setStatus := func(from, to domain.TaskStatus) {
		t.Helper()
		if err := f.database.UpdateTaskStatus(f.ctx, task.ID, from, to, timeString(f.now), ""); err != nil {
			t.Fatal(err)
		}
	}
	petWorkWake(t, f, executor, "first", "Waiting.")
	setStatus(domain.TaskWaitingUser, domain.TaskActive)
	petWorkSilent(t, f, "gone")
	setStatus(domain.TaskActive, domain.TaskWaitingUser)
	advance(10 * time.Minute)
	petWorkSilent(t, f, "back-within-memory")
	setStatus(domain.TaskWaitingUser, domain.TaskActive)
	advance(11 * time.Minute)
	petWorkSilent(t, f, "gone-again")
	advance(11*time.Minute + petWorkForgetAfter)
	petWorkSilent(t, f, "forgotten")
	setStatus(domain.TaskActive, domain.TaskWaitingUser)
	if prompt := petWorkWake(t, f, executor, "returned", "Waiting again."); !strings.Contains(prompt, "[新出现]") {
		t.Fatalf("a forgotten item that returns is new:\n%s", prompt)
	}
}

// A Main Turn can supersede a confirmed wait without writing a replacement.
// The change is still owed, but the old decision is no longer actionable.
func TestPetWorkUnwrittenTurnDoesNotReissueOldWait(t *testing.T) {
	for _, mode := range []string{"tracked", "poll-while-active", "never-tracked", "ignored", "handed-back"} {
		t.Run(mode, func(t *testing.T) {
			f, task, executor := newPetWorkWakeFixture(t)
			advance := petWorkClock(f)
			if mode != "never-tracked" {
				petWorkWake(t, f, executor, "initial", "Saw the choice.")
			}
			advance(time.Minute)
			var err error
			switch mode {
			case "ignored":
				_, err = f.service.SetPetTaskWatchIgnored(f.ctx, task.ID, true)
			case "handed-back":
				_, err = f.service.SetPetTaskHandedBack(f.ctx, task.ID, true)
			case "poll-while-active":
				if err = f.database.UpdateTaskStatus(f.ctx, task.ID, domain.TaskWaitingUser, domain.TaskActive, timeString(f.now), ""); err != nil {
					t.Fatal(err)
				}
				petWorkSilent(t, f, "active")
				err = f.database.UpdateTaskStatus(f.ctx, task.ID, domain.TaskActive, domain.TaskWaitingUser, timeString(f.now), "")
			}
			if err != nil {
				t.Fatal(err)
			}
			f.lifecycleTurn(task, "main", domain.TurnSucceeded, f.now.Add(-time.Hour))
			state, err := f.service.PetWorkState(f.ctx)
			if err != nil || len(state.StuckTasks)+len(state.StalledTasks) != 0 {
				t.Fatalf("old wait became actionable: %+v %+v %v", state.StuckTasks, state.StalledTasks, err)
			}
			for _, item := range state.OpenTasks {
				if item.ID == task.ID && item.OwnerQuestions != 0 {
					t.Fatal("old question counted in the briefing")
				}
			}
			view, err := f.service.TaskLifecycle(f.ctx, task)
			if err != nil || len(view.Now.OpenQuestions) != 0 || view.Now.StuckOn == "owner" || len(view.Lines) != 1 {
				t.Fatalf("lifecycle lost history or revived a decision: %+v %v", view.Now, err)
			}
			if mode == "tracked" || mode == "poll-while-active" {
				petWorkWake(t, f, executor, "changed", "Saw the new Turn.")
				wakes := petWorkAutonomousWakes(t, f)
				if len(wakes) != 2 || len(wakes[1].Items) != 1 || wakes[1].Items[0].Key != "task:"+task.ID ||
					wakes[1].Items[0].Detail != "waiting turn" || wakes[1].Items[0].RecheckSeconds != 0 {
					t.Fatalf("expected one change without a nudge, got %+v", wakes)
				}
			}
			advance(4 * time.Hour)
			petWorkSilent(t, f, "no-reminder")
		})
	}
}
