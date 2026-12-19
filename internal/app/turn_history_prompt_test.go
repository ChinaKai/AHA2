package app

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/prompt"
	"github.com/ChinaKai/AHA2/internal/store"
	workspacepkg "github.com/ChinaKai/AHA2/internal/workspace"
)

type turnHistorySeeder struct {
	t        *testing.T
	ctx      context.Context
	database *store.Store
	task     domain.Task
	message  string
	sequence int
	clock    time.Time
}

func newTurnHistorySeeder(t *testing.T, ctx context.Context, database *store.Store, task domain.Task) *turnHistorySeeder {
	t.Helper()
	message := domain.Message{ID: domain.NewID("message"), TaskID: task.ID, Role: "user", Sender: "owner", Content: "seed", CreatedAt: time.Now().UTC()}
	if err := database.AddMessage(ctx, message); err != nil {
		t.Fatal(err)
	}
	turns, err := database.ListTurns(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	return &turnHistorySeeder{t: t, ctx: ctx, database: database, task: task, message: message.ID,
		sequence: len(turns), clock: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)}
}

// turn writes a Turn through the store's own insert and finish paths, so the
// later phase columns (stalled_at among them) hold real values.
func (s *turnHistorySeeder) turn(agentID, roundID string, status domain.TurnStatus, edit func(*domain.Turn)) domain.Turn {
	s.t.Helper()
	s.sequence++
	s.clock = s.clock.Add(time.Minute)
	item := domain.Turn{
		ID: fmt.Sprintf("turn-%03d-%s", s.sequence, agentID), TaskID: s.task.ID, AgentID: agentID, Sequence: s.sequence,
		RoundID: roundID, InputMessageID: s.message, Status: domain.TurnRunning,
		RuntimeConfigSnapshotID: s.task.RuntimeConfigSnapshotID, QueuedAt: s.clock, Attempt: 1, Required: true,
		Instruction: "instruction " + strings.Repeat("i", 2000), InboxBatchID: domain.NewID("inbox_batch"),
	}
	if edit != nil {
		edit(&item)
	}
	if err := s.database.CreateTurn(s.ctx, item); err != nil {
		s.t.Fatal(err)
	}
	if status != domain.TurnRunning {
		item.Status = status
		item.PromptSnapshot = "prompt " + strings.Repeat("p", 6000)
		item.LastActivityAt = s.clock.Add(10 * time.Second)
		if status.Terminal() && item.FinishedAt.IsZero() {
			item.FinishedAt = s.clock.Add(30 * time.Second)
		}
		if err := s.database.UpdateTurn(s.ctx, item, domain.TurnRunning); err != nil {
			s.t.Fatal(err)
		}
	}
	return item
}

func (s *turnHistorySeeder) chat(roundID, turnID, kind, summary string) {
	s.t.Helper()
	s.clock = s.clock.Add(time.Second)
	agentID := "owner"
	if kind == "agent_message" {
		agentID = "main"
	}
	if _, err := s.database.AddConversationItem(s.ctx, domain.ConversationItem{
		ID: domain.NewID("conversation"), TaskID: s.task.ID, RoundID: roundID, TurnID: turnID,
		AgentID: agentID, StreamAgentID: "main", Category: "chat", Kind: kind, Summary: summary, CreatedAt: s.clock,
	}); err != nil {
		s.t.Fatal(err)
	}
}

// Every prompt input that reads Turns must come out the same from the bounded
// history as from the whole history. The history covers each consumer:
// incomplete rounds in recent context (by round and by Turn ID), same-Round
// inbox claims, the recovery handoff, more than ten diagnostics and the state
// card's latest finished main Turn.
func TestPromptFromTurnHistoryMatchesFullHistory(t *testing.T) {
	t.Parallel()
	ctx, database, service, task, _ := newStreamCompatFixture(t)
	seed := newTurnHistorySeeder(t, ctx, database, task)
	for index := range 30 {
		round := fmt.Sprintf("round-old-%02d", index)
		status := domain.TurnSucceeded
		var edit func(*domain.Turn)
		switch index % 6 {
		case 1:
			status = domain.TurnFailed
			edit = func(item *domain.Turn) { item.Error = fmt.Sprintf("failure %d", index) }
		case 2:
			status = domain.TurnInterrupted
		case 3:
			edit = func(item *domain.Turn) { item.Attempt = 2; item.Result = "retried " + strconv.Itoa(index) }
		case 4:
			edit = func(item *domain.Turn) { item.StalledAt = seed.clock.Add(3 * time.Minute) }
		case 5:
			status = domain.TurnBlocked
		}
		seed.chat(round, "", "user_message", fmt.Sprintf("owner asks %d", index))
		main := seed.turn("main", round, status, edit)
		if status == domain.TurnSucceeded {
			seed.chat(round, main.ID, "agent_message", fmt.Sprintf("main answers %d", index))
		}
		if index%5 == 0 {
			seed.turn("sub-001", round, domain.TurnFailed, func(item *domain.Turn) { item.Error = "sub failed" })
		}
	}
	// A legacy Turn without a Round is keyed by its own ID.
	legacy := seed.turn("main", "", domain.TurnInterrupted, func(item *domain.Turn) { item.Error = "legacy interrupted" })
	seed.chat("", legacy.ID, "user_message", "legacy question")

	// The current Round: a first Turn claims an owner message and fails, the
	// owner appends while it runs, and a second Turn claims the append.
	original := domain.Message{ID: domain.NewID("message"), TaskID: task.ID, Role: "user", Sender: "owner", Content: "current original", CreatedAt: time.Now().UTC()}
	round, _, created, err := database.EnqueueOwnerMessage(ctx, original, "main", nil)
	if err != nil || !created {
		t.Fatalf("enqueue: %v created=%v", err, created)
	}
	pending, err := database.PendingAgentInbox(ctx, task.ID, "main")
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending=%#v err=%v", pending, err)
	}
	first := domain.Turn{
		ID: domain.NewID("turn"), TaskID: task.ID, RoundID: round.ID, AgentID: "main", InputMessageID: original.ID,
		RuntimeConfigSnapshotID: task.RuntimeConfigSnapshotID, Status: domain.TurnRunning, InboxBatchID: domain.NewID("inbox_batch"), QueuedAt: time.Now().UTC(),
	}
	first, _, err = database.ClaimInboxAndCreateTurn(ctx, first, pending, func([]domain.AgentInboxItem) (domain.Turn, error) { return first, nil })
	if err != nil {
		t.Fatal(err)
	}
	appended := domain.Message{ID: domain.NewID("message"), TaskID: task.ID, Role: "user", Sender: "owner", Content: "current append", CreatedAt: time.Now().UTC().Add(time.Second)}
	if _, _, _, err := database.EnqueueOwnerMessage(ctx, appended, "main", nil); err != nil {
		t.Fatal(err)
	}
	first.Status, first.Error, first.FinishedAt = domain.TurnInterrupted, "connection lost", time.Now().UTC()
	if err := database.UpdateTurn(ctx, first, domain.TurnRunning); err != nil {
		t.Fatal(err)
	}
	if err := database.MarkInboxBatchProcessed(ctx, first.InboxBatchID, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	// Two more main Turns of the Round finish cleanly; only the second is
	// the next Turn's previous one, so the first reaches the prompt (its reply
	// belongs to an earlier Turn of the Round) only through the Round.
	seed.sequence = first.Sequence
	early := seed.turn("main", round.ID, domain.TurnSucceeded, nil)
	seed.chat(round.ID, early.ID, "agent_message", "early reply in current round")
	seed.turn("main", round.ID, domain.TurnSucceeded, nil)
	pending, err = database.PendingAgentInbox(ctx, task.ID, "main")
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending after interruption=%#v err=%v", pending, err)
	}
	second := domain.Turn{
		ID: domain.NewID("turn"), TaskID: task.ID, RoundID: round.ID, AgentID: "main", InputMessageID: original.ID,
		RuntimeConfigSnapshotID: task.RuntimeConfigSnapshotID, Status: domain.TurnPreparing, InboxBatchID: domain.NewID("inbox_batch"),
		QueuedAt: time.Now().UTC().Add(2 * time.Second), Attempt: 2,
	}
	second, _, err = database.ClaimInboxAndCreateTurn(ctx, second, pending, func([]domain.AgentInboxItem) (domain.Turn, error) { return second, nil })
	if err != nil {
		t.Fatal(err)
	}

	project, err := database.Project(ctx, task.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	workspace, err := database.Workspace(ctx, task.WorkspaceID)
	if err != nil {
		t.Fatal(err)
	}
	agent, err := database.TaskAgent(ctx, task.ID, "main")
	if err != nil {
		t.Fatal(err)
	}
	page, err := database.ConversationPageForAgent(ctx, task.ID, "main", 0, 0, 200, []string{"chat"})
	if err != nil {
		t.Fatal(err)
	}
	all, err := database.ListTurns(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	// The state card names the latest finished main Turn of the full
	// history, so it reads as current only if the bounded history finds
	// that same Turn.
	latestFinishedMain := func(current domain.Turn) string {
		id, sequence := "", -1
		for _, item := range all {
			if item.ID != current.ID && item.AgentID == "main" && !item.FinishedAt.IsZero() && item.Sequence > sequence {
				id, sequence = item.ID, item.Sequence
			}
		}
		return id
	}
	build := func(current domain.Turn, turns []domain.Turn) (prompt.BuildResult, []prompt.RecentContextClaim) {
		t.Helper()
		// runTurn builds with the current Turn's own Agent.
		agent := agent
		agent.AgentID = current.AgentID
		claims, err := service.recentContextClaims(ctx, current, turns)
		if err != nil {
			t.Fatal(err)
		}
		result, err := service.prompts.Build(ctx, prompt.BuildInput{
			Memory:  domain.TaskMemory{TaskID: task.ID, Status: "working", StatusTurnID: latestFinishedMain(current)},
			Project: project, Workspace: workspace, Task: task, Agent: agent,
			Snapshot:     domain.RuntimeConfigSnapshot{Backend: "claude"},
			Conversation: page.Items, RecoveryConversation: page.Items,
			Turns: turns, RecentContextClaims: claims, UserMessage: "current append",
			CurrentTurnID: current.ID, CurrentRoundID: current.RoundID,
			IncludeRecentContext: true, IncludeRecoveryHandoff: true, IncludeTurnDiagnostics: true,
			Language: domain.LanguageSimplified,
		})
		if err != nil {
			t.Fatal(err)
		}
		return result, claims
	}
	// Each Turn of the history takes a turn as the current one; the real
	// current Turn is checked for content as well. Sub Agent Turns are the
	// ones whose latest finished main Turn no other part of the history holds.
	checked := 0
	for _, current := range all {
		history, err := database.TurnHistoryForPrompt(ctx, current, conversationRoundKeys(page.Items))
		if err != nil {
			t.Fatal(err)
		}
		if len(history) >= len(all) {
			t.Fatalf("history for %s is not bounded: %d of %d Turns", current.ID, len(history), len(all))
		}
		want, wantClaims := build(current, all)
		got, gotClaims := build(current, history)
		if !reflect.DeepEqual(gotClaims, wantClaims) {
			t.Fatalf("claims for %s differ:\n got=%#v\nwant=%#v", current.ID, gotClaims, wantClaims)
		}
		if !reflect.DeepEqual(got, want) {
			wantJSON, _ := json.MarshalIndent(want.ContextManifest, "", " ")
			gotJSON, _ := json.MarshalIndent(got.ContextManifest, "", " ")
			t.Fatalf("prompt for %s differs.\nfull:\n%s\nbounded:\n%s", current.ID, wantJSON, gotJSON)
		}
		checked++
		if current.ID != second.ID {
			continue
		}
		if len(wantClaims) != 1 || wantClaims[0].TurnID != first.ID {
			t.Fatalf("fixture did not produce a same-Round claim: %#v", wantClaims)
		}
		resources := map[string]string{}
		for _, item := range want.ContextManifest {
			resources[item.ID] = item.Content
		}
		for id, fragments := range map[string][]string{
			"recent-context":   {"current original", "early reply in current round", "owner asks 26", "legacy question", "legacy interrupted"},
			"turn-diagnostics": {"retried 27", "connection lost"},
		} {
			for _, fragment := range fragments {
				if !strings.Contains(resources[id], fragment) {
					t.Fatalf("%s lacks %q; the comparison would not cover it:\n%s", id, fragment, resources[id])
				}
			}
		}
	}
	if checked < 40 {
		t.Fatalf("compared %d Turns", checked)
	}
}

// startScopedProcess starts a process tagged the way a backend run of this
// Task Agent and workdir is, and returns its PID.
func startScopedProcess(t *testing.T, taskID, agentID, workDir string) int {
	t.Helper()
	ctx, cancel := context.WithCancel(workspacepkg.WithTurnProcessScope(context.Background(), taskID, agentID, workDir))
	pids := make(chan int, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = workspacepkg.LocalRunner{}.Run(ctx, workspacepkg.Command{
			Executable: "sh", Args: []string{"-c", `echo $$; exec sleep 60`}, KillTree: true, Timeout: time.Minute,
		}, func(line string) {
			if pid, err := strconv.Atoi(strings.TrimSpace(line)); err == nil {
				pids <- pid
			}
		})
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	select {
	case pid := <-pids:
		return pid
	case <-done:
		t.Fatal("scoped process exited before reporting its PID")
	case <-time.After(10 * time.Second):
		t.Fatal("scoped process did not start")
	}
	return 0
}

func processRunning(pid int) bool {
	process, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	defer process.Release()
	if err := process.Signal(syscall.Signal(0)); err != nil {
		return false
	}
	// A killed child stays a zombie until the runner reaps it.
	status, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return false
	}
	fields := strings.Fields(string(status))
	return len(fields) > 2 && fields[2] != "Z"
}

// Process recovery reads only the current Agent's latest earlier Turn. Many
// later Turns of another Agent, and older Turns of the same Agent, carry the
// opposite state, so picking any other Turn flips the outcome.
func TestRunTurnProcessRecoveryUsesTheAgentsPreviousTurn(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the Turn process probe reads /proc")
	}
	t.Parallel()
	for _, check := range []struct {
		name        string
		prior       domain.TurnStatus
		others      domain.TurnStatus
		wantStopped bool
	}{
		{"interrupted previous Turn", domain.TurnInterrupted, domain.TurnSucceeded, true},
		{"clean previous Turn", domain.TurnSucceeded, domain.TurnInterrupted, false},
	} {
		t.Run(check.name, func(t *testing.T) {
			t.Parallel()
			ctx, database, service, task, _ := newStreamCompatFixture(t)
			executor := &stubExecutor{}
			service.executor = executor
			seed := newTurnHistorySeeder(t, ctx, database, task)
			for index := range 40 {
				seed.turn("main", fmt.Sprintf("round-main-%02d", index), check.others, nil)
			}
			seed.turn("main", "round-prior", check.prior, nil)
			for index := range 40 {
				seed.turn("sub-001", fmt.Sprintf("round-sub-%02d", index), check.others, nil)
			}
			seed.sequence++
			current := domain.Turn{
				ID: domain.NewID("turn"), TaskID: task.ID, AgentID: "main", Sequence: seed.sequence, RoundID: "round-current",
				InputMessageID: seed.message, Status: domain.TurnQueued, RuntimeConfigSnapshotID: task.RuntimeConfigSnapshotID,
				QueuedAt: time.Now().UTC(), Attempt: 1, Required: true, Instruction: "continue",
			}
			if err := database.CreateTurn(ctx, current); err != nil {
				t.Fatal(err)
			}
			stored, err := database.Task(ctx, task.ID)
			if err != nil {
				t.Fatal(err)
			}
			workspace, err := database.Workspace(ctx, task.WorkspaceID)
			if err != nil {
				t.Fatal(err)
			}
			workDir := stored.TaskWorkspacePath
			if workDir == "" {
				workDir = workspace.RootPath
			}
			scoped := startScopedProcess(t, task.ID, "main", workDir)
			otherAgent := startScopedProcess(t, task.ID, "sub-001", workDir)

			service.runTurn(ctx, current.ID)

			finished, err := database.Turn(ctx, current.ID)
			if err != nil || finished.Status != domain.TurnSucceeded {
				t.Fatalf("current Turn status=%s error=%q err=%v", finished.Status, finished.Error, err)
			}
			if prompts, _ := executor.requestHistory(); len(prompts) != 1 {
				t.Fatalf("executor calls=%d", len(prompts))
			}
			deadline := time.Now().Add(5 * time.Second)
			for check.wantStopped && processRunning(scoped) && time.Now().Before(deadline) {
				time.Sleep(20 * time.Millisecond)
			}
			if stopped := !processRunning(scoped); stopped != check.wantStopped {
				t.Fatalf("previous Turn process stopped=%t, want %t", stopped, check.wantStopped)
			}
			if !processRunning(otherAgent) {
				t.Fatal("recovery stopped another Agent's process")
			}
		})
	}
}

// The Agent and pet views that used to read every Turn return what they
// returned from the full history.
func TestBoundedTurnReadsKeepCallerViews(t *testing.T) {
	t.Parallel()
	ctx, database, _, task, _ := newStreamCompatFixture(t)
	seed := newTurnHistorySeeder(t, ctx, database, task)
	for index := range 25 {
		status := domain.TurnSucceeded
		if index%4 == 1 {
			status = domain.TurnFailed
		}
		seed.turn([]string{"main", "sub-001"}[index%2], fmt.Sprintf("round-view-%02d", index), status, func(item *domain.Turn) {
			item.Title, item.WaitingReason = fmt.Sprintf("title %d", index), "reason"
			item.Result, item.Error = strings.Repeat("r", 100+index), fmt.Sprintf("error %d", index)
		})
	}
	all, err := database.ListTurns(ctx, task.ID)
	if err != nil || len(all) < 25 {
		t.Fatalf("turns=%d err=%v", len(all), err)
	}
	outlines, err := database.ListTurnOutlines(ctx, task.ID)
	if err != nil || len(outlines) != len(all) {
		t.Fatalf("outlines=%d err=%v", len(outlines), err)
	}
	for index := range all {
		if got, want := agentCoreTurnView(outlines[index]), agentCoreTurnView(all[index]); !reflect.DeepEqual(got, want) {
			t.Fatalf("task_get Turn %d:\n got=%#v\nwant=%#v", index, got, want)
		}
	}
	light, err := database.ListTurnsWithoutPrompts(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	fullJSON, _ := json.Marshal(all)
	lightJSON, _ := json.Marshal(light)
	if string(fullJSON) != string(lightJSON) {
		t.Fatal("agent task status Turns serialize differently")
	}
	first, err := database.FirstTurn(ctx, task.ID)
	if err != nil || first.ID != all[0].ID || first.RuntimeConfigSnapshotID != all[0].RuntimeConfigSnapshotID {
		t.Fatalf("first Turn=%s err=%v want %s", first.ID, err, all[0].ID)
	}
	latest, err := database.LatestTurn(ctx, task.ID)
	last := all[len(all)-1]
	if err != nil || latest.ID != last.ID || latest.Status != last.Status || latest.Result != last.Result || latest.Error != last.Error {
		t.Fatalf("latest Turn=%#v err=%v", latest, err)
	}
	recent, err := database.ListRecentTurns(ctx, task.ID, 20)
	if err != nil || len(recent) != 20 {
		t.Fatalf("recent=%d err=%v", len(recent), err)
	}
	for index, item := range recent {
		want := all[len(all)-20+index]
		if item.ID != want.ID || item.Result != want.Result || item.Error != want.Error || !item.QueuedAt.Equal(want.QueuedAt) || item.Status != want.Status {
			t.Fatalf("recent %d = %s, want %s", index, item.ID, want.ID)
		}
	}
}
