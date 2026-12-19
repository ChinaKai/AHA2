package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/agentapi"
	"github.com/ChinaKai/AHA2/internal/backend"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/knowledgevault"
	"github.com/ChinaKai/AHA2/internal/secrets"
	"github.com/ChinaKai/AHA2/internal/store"
	workspacepkg "github.com/ChinaKai/AHA2/internal/workspace"
)

type stubExecutor struct {
	mu             sync.Mutex
	session        string
	sessionCounter int
	block          <-chan struct{}
	prompts        []string
	providerInputs []string
	environments   []map[string]string
}

func TestRecoveryContextNeedsUsesSessionAndPreviousTurnState(t *testing.T) {
	t.Parallel()
	current := domain.Turn{ID: "current", AgentID: "main", Sequence: 3, Attempt: 1, Generation: 1}
	succeeded := []domain.Turn{{ID: "previous", AgentID: "main", Sequence: 2, Status: domain.TurnSucceeded, Attempt: 1, Generation: 1}}
	if recent, recovery, diagnostics := recoveryContextNeeds(current, succeeded, true, ""); recent || recovery || diagnostics {
		t.Fatalf("healthy reused session requested recovery resources: recent=%t recovery=%t diagnostics=%t", recent, recovery, diagnostics)
	}
	succeeded[0].Generation = 9
	current.Generation = 10
	if recent, recovery, diagnostics := recoveryContextNeeds(current, succeeded, true, ""); recent || recovery || diagnostics {
		t.Fatalf("normal session generations requested recovery resources: recent=%t recovery=%t diagnostics=%t", recent, recovery, diagnostics)
	}
	if recent, recovery, diagnostics := recoveryContextNeeds(current, succeeded, false, ""); !recent || recovery || diagnostics {
		t.Fatalf("cold session recent=%t recovery=%t diagnostics=%t", recent, recovery, diagnostics)
	}
	failed := []domain.Turn{{ID: "previous", AgentID: "main", Sequence: 2, Status: domain.TurnFailed, Error: "boom", Attempt: 1, Generation: 1}}
	if recent, recovery, diagnostics := recoveryContextNeeds(current, failed, true, ""); !recent || recovery || !diagnostics {
		t.Fatalf("failed turn recent=%t recovery=%t diagnostics=%t", recent, recovery, diagnostics)
	}
	if recent, recovery, diagnostics := recoveryContextNeeds(current, succeeded, true, "compacted"); !recent || recovery || diagnostics {
		t.Fatalf("handoff recent=%t recovery=%t diagnostics=%t", recent, recovery, diagnostics)
	}
	current.RoundID = "round-resume"
	current.InputMessageID = "message-resume"
	interrupted := []domain.Turn{{
		ID: "previous", AgentID: "main", Sequence: 2, Status: domain.TurnInterrupted,
		RoundID: current.RoundID, InputMessageID: current.InputMessageID, Attempt: 1, Generation: 1,
	}}
	if recent, recovery, diagnostics := recoveryContextNeeds(current, interrupted, true, ""); !recent || !recovery || !diagnostics {
		t.Fatalf("interrupted same-Inbox recent=%t recovery=%t diagnostics=%t", recent, recovery, diagnostics)
	}
	interrupted[0].RoundID = "round-old"
	if recent, recovery, diagnostics := recoveryContextNeeds(current, interrupted, true, ""); !recent || recovery || !diagnostics {
		t.Fatalf("interrupted prior Round recent=%t recovery=%t diagnostics=%t", recent, recovery, diagnostics)
	}
	interrupted[0].RoundID = current.RoundID
	interrupted[0].InputMessageID = "message-old"
	if recent, recovery, diagnostics := recoveryContextNeeds(current, interrupted, true, ""); !recent || recovery || !diagnostics {
		t.Fatalf("interrupted prior input recent=%t recovery=%t diagnostics=%t", recent, recovery, diagnostics)
	}
}

func TestMainAlwaysReceivesRecentContext(t *testing.T) {
	if !includeRecentContextForTurn("main", false) {
		t.Fatal("main turn did not require a recent dialogue anchor")
	}
	if includeRecentContextForTurn("sub-001", false) {
		t.Fatal("healthy sub-agent turn received unnecessary recent context")
	}
	if !includeRecentContextForTurn("sub-001", true) {
		t.Fatal("sub-agent recovery did not receive recent context")
	}
}

func TestSessionHomeSupportGatesWriterCleanup(t *testing.T) {
	t.Parallel()
	// Writer cleanup depends on being able to address one backend session's own
	// home, so only backends that expose one may attempt it.
	if !workspacepkg.SupportsSessionHome("codex") {
		t.Fatal("codex must support per-session homes")
	}
	if !workspacepkg.SupportsSessionHome("claude") {
		t.Fatal("claude must support per-session homes")
	}
	if !workspacepkg.SupportsSessionHome("dsh") {
		t.Fatal("dsh must support per-session homes")
	}
	if workspacepkg.SupportsSessionHome("stub") {
		t.Fatal("a backend without a session home must not attempt writer cleanup")
	}

	item := domain.Workspace{Transport: "native", RootPath: "/work"}
	base := workspacepkg.SessionHomeInput{Workspace: item, WorkDir: "/work/task", SessionID: "s1"}

	// The native Claude login keeps the default config dir, so it cannot be
	// redirected; the writer is then found from its resume id instead.
	native := base
	native.Backend = "claude"
	native.EnvGroupID = domain.ClaudeNativeEnvGroupID
	home, ok := workspacepkg.SessionHomeFor(native)
	if !ok || home.EnvName != "" {
		t.Fatalf("native claude home = %+v ok=%t, want no env redirect", home, ok)
	}

	envRun := base
	envRun.Backend = "claude"
	envRun.EnvGroupID = "env_other"
	home, ok = workspacepkg.SessionHomeFor(envRun)
	if !ok || home.EnvName != "CLAUDE_CONFIG_DIR" || home.Dir == "" {
		t.Fatalf("env claude home = %+v ok=%t, want CLAUDE_CONFIG_DIR", home, ok)
	}
}

func TestWriterQueryCarriesBothIdentifiers(t *testing.T) {
	t.Parallel()
	// The session home and the resume id are alternatives the lookup matches on,
	// not a primary and a fallback: a Windows target can only match the resume id
	// (it does not expose another process's environment), so dropping the second
	// identifier there would turn a missing lookup into "no writer found" and let
	// AHA resume a session that is still being appended to.
	native := domain.Workspace{Transport: "native", RootPath: "/work"}
	home, ok := workspacepkg.SessionHomeFor(workspacepkg.SessionHomeInput{
		Backend: "claude", Workspace: native, WorkDir: "/work/task",
		SessionID: "backend_session_a", EnvGroupID: domain.ClaudeNativeEnvGroupID,
	})
	if !ok {
		t.Fatal("claude must expose a session home")
	}
	query := workspacepkg.WriterQuery{
		EnvName: home.EnvName, EnvValue: home.Dir, ResumeSessionID: "provider-session-a",
	}
	if query.EnvName != "" {
		t.Fatalf("native claude keeps the default config dir, got env %q", query.EnvName)
	}
	if query.ResumeSessionID == "" {
		t.Fatal("the resume id must be supplied even when an env home exists")
	}

	isolated, ok := workspacepkg.SessionHomeFor(workspacepkg.SessionHomeInput{
		Backend: "claude", Workspace: native, WorkDir: "/work/task",
		SessionID: "backend_session_a", EnvGroupID: "env_other",
	})
	if !ok || isolated.EnvName == "" {
		t.Fatal("an isolated claude run must expose an env home")
	}
	// Both must be present: the env match is exact for an isolated run, and the
	// resume id keeps the lookup working on a target that cannot read env.
	if both := (workspacepkg.WriterQuery{
		EnvName: isolated.EnvName, EnvValue: isolated.Dir, ResumeSessionID: "provider-session-a",
	}); both.EnvName == "" || both.ResumeSessionID == "" {
		t.Fatalf("isolated query lost an identifier: %+v", both)
	}
}

func TestTurnStatusEndedCleanlyOnlyForSucceeded(t *testing.T) {
	t.Parallel()
	// Only a succeeded turn is known to have released its backend process, so
	// only it may be resumed without first proving the previous writer is gone.
	if !domain.TurnSucceeded.EndedCleanly() {
		t.Fatal("a succeeded turn is the one status known to have ended cleanly")
	}
	for _, status := range []domain.TurnStatus{
		domain.TurnQueued, domain.TurnPreparing, domain.TurnStarting, domain.TurnRunning,
		domain.TurnWaiting, domain.TurnFailed, domain.TurnInterrupted, domain.TurnBlocked,
	} {
		if status.EndedCleanly() {
			t.Fatalf("status %q must not count as a clean end", status)
		}
	}
}

func TestPreviousTurnForAgentIgnoresOtherAgentsAndLaterTurns(t *testing.T) {
	t.Parallel()
	current := domain.Turn{ID: "current", AgentID: "main", Sequence: 5}
	turns := []domain.Turn{
		{ID: "old", AgentID: "main", Sequence: 2},
		{ID: "other", AgentID: "sub-001", Sequence: 4},
		{ID: "latest", AgentID: "main", Sequence: 3},
		{ID: "later", AgentID: "main", Sequence: 9},
	}
	if got := previousTurnForAgent(current, turns); got.ID != "latest" {
		t.Fatalf("previous turn = %q, want %q", got.ID, "latest")
	}
	if got := previousTurnForAgent(current, nil); got.ID != "" {
		t.Fatalf("previous turn = %q, want empty", got.ID)
	}
}

func TestRecoveredTurnReceivesInlineDurableHandoff(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	secretStore, err := secrets.Open(filepath.Join(t.TempDir(), "secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	project := domain.Project{ID: "project-recovery-prompt", Name: "Recovery", CreatedAt: now, UpdatedAt: now}
	workspace := domain.Workspace{
		ID: "workspace-recovery-prompt", ProjectID: project.ID, Name: "local", Locality: "local",
		Transport: "native", RootPath: t.TempDir(), Health: "ready", CreatedAt: now, UpdatedAt: now,
	}
	env := domain.EnvGroup{
		ID: "env-recovery-prompt", Name: "stub", ProviderID: "stub", Backend: "stub", Revision: 1,
		Environment: map[string]string{}, SecretRefs: map[string]string{}, CreatedAt: now, UpdatedAt: now,
	}
	model := domain.Model{
		ID: "model-recovery-prompt", DisplayName: "Stub", ProviderID: "stub", Backend: "stub",
		WireModel: "stub", DefaultEnvGroupID: env.ID, CreatedAt: now, UpdatedAt: now,
	}
	for _, operation := range []func() error{
		func() error { return database.CreateProject(ctx, project) },
		func() error { return database.CreateWorkspace(ctx, workspace) },
		func() error { return database.UpsertEnvGroup(ctx, env) },
		func() error { return database.UpsertModel(ctx, model) },
	} {
		if err := operation(); err != nil {
			t.Fatal(err)
		}
	}
	beforeRestart := NewService(database, secretStore, &stubExecutor{})
	beforeRestart.closing = true
	task, err := beforeRestart.CreateTask(ctx, CreateTaskInput{
		ProjectID: project.ID, WorkspaceID: workspace.ID, Title: "Recover prompt",
		Request: "finish the interrupted work", ModelID: model.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	interrupted, err := beforeRestart.SubmitMessage(ctx, task.ID, task.OriginalRequest)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range []domain.ConversationItem{
		{
			ID: "recovery-progress", TaskID: task.ID, RoundID: interrupted.RoundID, TurnID: interrupted.ID,
			AgentID: "main", StreamAgentID: "main", FromAgentID: "main", ToAgentID: "owner",
			RouteKind: "agent_progress", Category: "update", Kind: "agent_message_update",
			Summary: "patched the prompt renderer", CreatedAt: now.Add(time.Second),
		},
		{
			ID: "recovery-tool", TaskID: task.ID, RoundID: interrupted.RoundID, TurnID: interrupted.ID,
			AgentID: "main", StreamAgentID: "main", FromAgentID: "main", ToAgentID: "owner",
			Category: "tool", Kind: "agent_command_finished", Summary: "go test ./internal/prompt",
			Payload:   map[string]any{"status": "completed", "exit_code": 0, "output_tail": "ok"},
			CreatedAt: now.Add(2 * time.Second),
		},
	} {
		if _, err := database.AddConversationItem(ctx, item); err != nil {
			t.Fatal(err)
		}
	}
	recovered, err := database.RecoverInterrupted(ctx, now.Add(3*time.Second))
	if err != nil || recovered.Turns != 1 || recovered.RequeuedInboxItems != 1 {
		t.Fatalf("recover result=%#v err=%v", recovered, err)
	}
	executor := &stubExecutor{}
	afterRestart := NewService(database, secretStore, executor)
	if err := afterRestart.ResumePending(ctx); err != nil {
		t.Fatal(err)
	}
	waitForTask(t, database, task.ID, domain.TaskWaitingUser)
	prompts, _ := executor.requestHistory()
	if len(prompts) != 1 {
		t.Fatalf("recovered prompts=%d", len(prompts))
	}
	for _, expected := range []string{
		"### Recovery handoff", interrupted.ID, "status `interrupted`",
		"AHA service restarted during this turn", "patched the prompt renderer",
		"`completed` - go test ./internal/prompt", "Do not repeat completed commands or external side effects",
	} {
		if !strings.Contains(prompts[0], expected) {
			t.Fatalf("recovered prompt missing %q: %s", expected, prompts[0])
		}
	}
	if strings.Contains(prompts[0], "recovery-handoff.md") {
		t.Fatalf("recovered prompt exposed recovery handoff as a file: %s", prompts[0])
	}
}

type multiAgentExecutor struct {
	mu                     sync.Mutex
	turns                  []domain.Turn
	service                *Service
	waitForBatch           bool
	waitForBatchOnFallback bool
	holdParentUntilFanIn   bool
	fallbackExitGeneration int
	blockAgentID           string
	agentRelease           <-chan struct{}
	agentBlocked           chan<- struct{}
	collaboration          domain.CollaborationProgress
	collaborationID        string
	collaborationErr       error
}

type idleThenSuccessExecutor struct {
	mu    sync.Mutex
	calls int
}

type liveInboxExecutor struct {
	mu        sync.Mutex
	service   *Service
	started   chan struct{}
	delivered chan []domain.LiveInboxMessage
	release   chan struct{}
	once      sync.Once
}

func (s *liveInboxExecutor) Execute(_ context.Context, request ExecutionRequest, emit func(ExecutionEvent)) (ExecutionResult, error) {
	emit(ExecutionEvent{Type: "agent_progress", Data: map[string]any{"message": "working on A"}})
	if request.Turn.AgentID == "main" && s.service != nil {
		s.once.Do(func() { close(s.started) })
		claims := agentapi.Claims{TaskID: request.Task.ID, AgentID: request.Turn.AgentID, TurnID: request.Turn.ID}
		messages, _, err := s.service.WaitAgentInbox(context.Background(), claims, 0, 5*time.Second)
		if err != nil {
			return ExecutionResult{}, err
		}
		s.mu.Lock()
		s.delivered <- messages
		s.mu.Unlock()
		<-s.release
	}
	emit(ExecutionEvent{Type: "agent_message", Data: map[string]any{"text": "continued after live input"}})
	return ExecutionResult{Reply: "continued after live input", ProviderSessionID: "main-live-inbox"}, nil
}

func (executor *idleThenSuccessExecutor) Execute(_ context.Context, _ ExecutionRequest, emit func(ExecutionEvent)) (ExecutionResult, error) {
	executor.mu.Lock()
	executor.calls++
	call := executor.calls
	executor.mu.Unlock()
	emit(ExecutionEvent{Type: "agent_progress", Data: map[string]any{"message": fmt.Sprintf("attempt %d progress", call)}})
	emit(ExecutionEvent{Type: "agent_message", Data: map[string]any{"text": fmt.Sprintf("attempt %d partial", call)}})
	if call == 1 {
		return ExecutionResult{}, backend.ErrCodexIdleTimeout
	}
	emit(ExecutionEvent{Type: "agent_message", Data: map[string]any{"text": "recovered"}})
	return ExecutionResult{Reply: "recovered", ProviderSessionID: "retry-session"}, nil
}

func TestOwnerMessageIsDeliveredInsideActiveMainTurn(t *testing.T) {
	ctx := context.Background()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	secretStore, err := secrets.Open(filepath.Join(t.TempDir(), "secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	project := domain.Project{ID: "project-live-inbox", Name: "AHA2", CreatedAt: now, UpdatedAt: now}
	workspace := domain.Workspace{
		ID: "workspace-live-inbox", ProjectID: project.ID, Name: "local", Locality: "local",
		Transport: "native", RootPath: t.TempDir(), Health: "ready", CreatedAt: now, UpdatedAt: now,
	}
	envGroup := domain.EnvGroup{
		ID: "env-live-inbox", Name: "stub", ProviderID: "stub", Backend: "stub", Revision: 1,
		Environment: map[string]string{}, SecretRefs: map[string]string{}, CreatedAt: now, UpdatedAt: now,
	}
	model := domain.Model{
		ID: "model-live-inbox", DisplayName: "Stub", ProviderID: "stub", Backend: "stub", WireModel: "stub",
		DefaultEnvGroupID: envGroup.ID, CreatedAt: now, UpdatedAt: now,
	}
	for _, operation := range []func() error{
		func() error { return database.CreateProject(ctx, project) },
		func() error { return database.CreateWorkspace(ctx, workspace) },
		func() error { return database.UpsertEnvGroup(ctx, envGroup) },
		func() error { return database.UpsertModel(ctx, model) },
	} {
		if err := operation(); err != nil {
			t.Fatal(err)
		}
	}
	executor := &liveInboxExecutor{
		started: make(chan struct{}), delivered: make(chan []domain.LiveInboxMessage, 1), release: make(chan struct{}),
	}
	service := NewService(database, secretStore, executor)
	executor.service = service
	task, err := service.CreateTask(ctx, CreateTaskInput{
		ProjectID: project.ID, WorkspaceID: workspace.ID, Title: "live inbox",
		Request: "work on A", ModelID: model.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.SubmitMessage(ctx, task.ID, "work on A"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-executor.started:
	case <-time.After(3 * time.Second):
		t.Fatal("Main Turn did not start waiting")
	}
	if _, err := service.SubmitMessage(ctx, task.ID, "这里有点问题，补充修正 A"); err != nil {
		t.Fatal(err)
	}
	var messages []domain.LiveInboxMessage
	select {
	case messages = <-executor.delivered:
	case <-time.After(3 * time.Second):
		t.Fatal("live Owner message was not delivered in the active Turn")
	}
	if len(messages) != 1 || messages[0].Content != "这里有点问题，补充修正 A" ||
		messages[0].Source.Authority != "owner" {
		t.Fatalf("live messages=%#v", messages)
	}
	round, err := database.LatestRound(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	turns, err := database.TurnsForRound(ctx, round.ID)
	if err != nil || len(turns) != 1 {
		t.Fatalf("live delivery created another Turn: turns=%#v err=%v", turns, err)
	}
	activeTask, err := database.Task(ctx, task.ID)
	if err != nil || activeTask.CurrentGoal != "work on A" {
		t.Fatalf("live message mechanically replaced current goal: task=%#v err=%v", activeTask, err)
	}
	close(executor.release)
	waitForTask(t, database, task.ID, domain.TaskWaitingUser)
	if pending, err := database.PendingInboxCount(ctx, task.ID); err != nil || pending != 0 {
		t.Fatalf("live inbox was not completed: pending=%d err=%v", pending, err)
	}
	turns, err = database.TurnsForRound(ctx, round.ID)
	if err != nil || len(turns) != 1 {
		t.Fatalf("live delivery created a follow-up Turn after completion: turns=%#v err=%v", turns, err)
	}
}

func TestLiveInboxSourceAuthority(t *testing.T) {
	tests := []struct {
		name      string
		payload   map[string]any
		authority string
		kind      string
	}{
		{name: "owner", authority: "owner", kind: "owner"},
		{
			name: "owner channel",
			payload: map[string]any{"channel_context": map[string]any{
				"actor": map[string]any{"identity_link_id": "identity-owner", "role": "owner", "display_name": "Owner"},
				"route": map[string]any{"mode": "task_route"},
			}},
			authority: "owner_channel", kind: "channel",
		},
		{
			name: "task channel participant",
			payload: map[string]any{"channel_context": map[string]any{
				"actor": map[string]any{"identity_link_id": "identity-xiaohong", "role": "participant", "display_name": "小红"},
				"route": map[string]any{"mode": "task_route"},
			}},
			authority: "task_channel_participant", kind: "channel",
		},
		{
			name: "context only participant",
			payload: map[string]any{"channel_context": map[string]any{
				"actor": map[string]any{"identity_link_id": "identity-guest", "role": "participant", "display_name": "访客"},
				"route": map[string]any{"mode": "group_qa"},
			}},
			authority: "channel_context", kind: "channel",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			message := liveInboxMessage(domain.AgentInboxItem{
				ID: "inbox", SourceKind: "owner_message", SourceAgentID: "owner", Payload: test.payload,
			})
			if message.Source.Authority != test.authority || message.Source.Kind != test.kind {
				t.Fatalf("source=%#v", message.Source)
			}
		})
	}
}

// waitForCollaborationComplete waits on durable fan-in progress rather than a
// fixed delay: the batch reports complete only after every member result was
// recorded, so a later fallback wake necessarily carries both results.
func waitForCollaborationComplete(service *Service, batchID string) error {
	deadline := time.Now().Add(15 * time.Second)
	for {
		progress, err := service.store.CollaborationProgress(context.Background(), batchID, 0)
		if err != nil {
			return err
		}
		if progress.Complete {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("collaboration %s did not complete before the parent Turn ended", batchID)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (s *multiAgentExecutor) Execute(_ context.Context, request ExecutionRequest, emit func(ExecutionEvent)) (ExecutionResult, error) {
	s.mu.Lock()
	s.turns = append(s.turns, request.Turn)
	s.mu.Unlock()
	emit(ExecutionEvent{Type: "agent_usage", Data: map[string]any{"usage": map[string]any{"input_tokens": 500, "output_tokens": 25}}})
	emit(ExecutionEvent{Type: "agent_command_started", Data: map[string]any{"command": "verify " + request.Turn.AgentID}})
	emit(ExecutionEvent{Type: "agent_command_finished", Data: map[string]any{"command": "verify " + request.Turn.AgentID, "status": "completed"}})
	emit(ExecutionEvent{Type: "agent_progress", Data: map[string]any{"message": "working " + request.Turn.AgentID}})
	emit(ExecutionEvent{Type: "agent_reasoning", Data: map[string]any{"text": "reasoning " + request.Turn.AgentID, "reasoning": true}})
	emit(ExecutionEvent{Type: "agent_message", Data: map[string]any{"text": "commentary one " + request.Turn.AgentID, "intermediate": true}})
	emit(ExecutionEvent{Type: "agent_message", Data: map[string]any{"text": "commentary two " + request.Turn.AgentID, "intermediate": true}})
	switch {
	case request.Turn.AgentID == "main" && request.Turn.Generation == 0:
		if s.service != nil {
			claims := agentapi.Claims{TaskID: request.Task.ID, AgentID: request.Turn.AgentID, TurnID: request.Turn.ID}
			batchID, _, _ := s.service.SubmitAgentCollaboration(context.Background(), claims, []AgentAction{
				{AgentID: "sub-001", Title: "Store", Assignment: "implement store", Required: true},
				{AgentID: "sub-002", Title: "Web", Assignment: "implement web", Required: true},
			}, "")
			s.mu.Lock()
			s.collaborationID = batchID
			s.mu.Unlock()
			if s.holdParentUntilFanIn && batchID != "" {
				// Both child results must be durable before this parent Turn
				// ends. Otherwise the short fallback coalescing window may
				// expire between two child completions and wake Main twice,
				// which is valid product behavior but not what this test
				// asserts.
				if err := waitForCollaborationComplete(s.service, batchID); err != nil {
					return ExecutionResult{}, err
				}
			}
			if s.waitForBatch {
				var progress domain.CollaborationProgress
				var waitErr error
				cursor := int64(0)
				for {
					next, err := s.service.WaitAgentCollaboration(context.Background(), claims, batchID, cursor, 5*time.Second)
					if err != nil {
						waitErr = err
						break
					}
					progress.BatchID = next.BatchID
					progress.RoundID = next.RoundID
					progress.ParentTurnID = next.ParentTurnID
					progress.Instructions = next.Instructions
					progress.Status = next.Status
					progress.Complete = next.Complete
					progress.PendingAgentIDs = next.PendingAgentIDs
					progress.NextCursor = next.NextCursor
					progress.DeliveredCursor = next.DeliveredCursor
					progress.Results = append(progress.Results, next.Results...)
					cursor = next.NextCursor
					if next.Complete {
						break
					}
				}
				s.mu.Lock()
				s.collaboration = progress
				s.collaborationErr = waitErr
				s.mu.Unlock()
			}
		}
		emit(ExecutionEvent{Type: "agent_message", Data: map[string]any{"text": "delegating"}})
		if s.waitForBatch {
			emit(ExecutionEvent{Type: "agent_message", Data: map[string]any{"text": "inline integrated"}})
			return ExecutionResult{Reply: "inline integrated"}, nil
		}
		return ExecutionResult{Reply: "delegating"}, nil
	case request.Turn.AgentID == "main":
		if s.waitForBatchOnFallback {
			s.mu.Lock()
			batchID := s.collaborationID
			s.mu.Unlock()
			if batchID != "" {
				claims := agentapi.Claims{TaskID: request.Task.ID, AgentID: request.Turn.AgentID, TurnID: request.Turn.ID}
				progress, waitErr := s.service.WaitAgentCollaboration(context.Background(), claims, batchID, 0, 5*time.Second)
				s.mu.Lock()
				s.collaboration = progress
				s.collaborationErr = waitErr
				s.mu.Unlock()
				if waitErr != nil {
					return ExecutionResult{}, waitErr
				}
				if request.Turn.Generation == s.fallbackExitGeneration {
					emit(ExecutionEvent{Type: "agent_message", Data: map[string]any{"text": "partial integration"}})
					return ExecutionResult{Reply: "partial integration", ProviderSessionID: "main-session"}, nil
				}
				cursor := progress.NextCursor
				for !progress.Complete {
					next, err := s.service.WaitAgentCollaboration(context.Background(), claims, batchID, cursor, 5*time.Second)
					if err != nil {
						return ExecutionResult{}, err
					}
					progress.Results = append(progress.Results, next.Results...)
					progress.PendingAgentIDs = next.PendingAgentIDs
					progress.Complete = next.Complete
					progress.NextCursor = next.NextCursor
					cursor = next.NextCursor
					s.mu.Lock()
					s.collaboration = progress
					s.mu.Unlock()
				}
			}
		}
		emit(ExecutionEvent{Type: "agent_message", Data: map[string]any{"text": "integrated result"}})
		return ExecutionResult{Reply: "integrated result", ProviderSessionID: "main-session"}, nil
	default:
		if request.Turn.AgentID == s.blockAgentID && s.agentRelease != nil {
			if s.agentBlocked != nil {
				select {
				case s.agentBlocked <- struct{}{}:
				default:
				}
			}
			<-s.agentRelease
		}
		emit(ExecutionEvent{Type: "agent_message", Data: map[string]any{"text": request.Turn.AgentID + " result"}})
		return ExecutionResult{Reply: request.Turn.AgentID + " result", ProviderSessionID: request.Turn.AgentID + "-session"}, nil
	}
}

func (s *stubExecutor) Execute(_ context.Context, request ExecutionRequest, emit func(ExecutionEvent)) (ExecutionResult, error) {
	if s.block != nil {
		<-s.block
	}
	emit(ExecutionEvent{Type: "agent_progress", Data: map[string]any{"phase": "testing"}})
	s.mu.Lock()
	defer s.mu.Unlock()
	s.prompts = append(s.prompts, request.Prompt)
	s.providerInputs = append(s.providerInputs, request.ProviderSessionID)
	environment := make(map[string]string, len(request.Environment))
	for key, value := range request.Environment {
		environment[key] = value
	}
	s.environments = append(s.environments, environment)
	if request.ProviderSessionID != "" {
		s.session = request.ProviderSessionID
	} else {
		s.sessionCounter++
		s.session = fmt.Sprintf("stub-session-%d", s.sessionCounter)
	}
	return ExecutionResult{Reply: "stub reply", ProviderSessionID: s.session}, nil
}

func (s *stubExecutor) requestHistory() ([]string, []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.prompts...), append([]string(nil), s.providerInputs...)
}

func (s *stubExecutor) environmentHistory() []map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]map[string]string(nil), s.environments...)
}

func TestMessagesQueueWhileAgentIsBusy(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	secretStore, err := secrets.Open(filepath.Join(t.TempDir(), "secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	project := domain.Project{ID: "project-concurrent", Name: "AHA2", CreatedAt: now, UpdatedAt: now}
	workspace := domain.Workspace{
		ID: "workspace-concurrent", ProjectID: project.ID, Name: "local", Locality: "local",
		Transport: "native", RootPath: t.TempDir(), Health: "ready", CreatedAt: now, UpdatedAt: now,
	}
	envGroup := domain.EnvGroup{ID: "env-concurrent", Name: "stub", ProviderID: "stub", Backend: "stub", Revision: 1, Environment: map[string]string{}, SecretRefs: map[string]string{}, CreatedAt: now, UpdatedAt: now}
	model := domain.Model{ID: "model-concurrent", DisplayName: "Stub", ProviderID: "stub", Backend: "stub", WireModel: "stub", DefaultEnvGroupID: envGroup.ID, CreatedAt: now, UpdatedAt: now}
	for _, operation := range []func() error{
		func() error { return database.CreateProject(ctx, project) },
		func() error { return database.CreateWorkspace(ctx, workspace) },
		func() error { return database.UpsertModel(ctx, model) },
		func() error { return database.UpsertEnvGroup(ctx, envGroup) },
	} {
		if err := operation(); err != nil {
			t.Fatal(err)
		}
	}
	block := make(chan struct{})
	service := NewService(database, secretStore, &stubExecutor{block: block})
	task, err := service.CreateTask(ctx, CreateTaskInput{
		ProjectID: project.ID, WorkspaceID: workspace.ID, Title: "test", Request: "run test",
		ModelID: model.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	first, err := service.SubmitMessage(ctx, task.ID, "first")
	if err != nil {
		t.Fatal(err)
	}
	second, err := service.SubmitMessage(ctx, task.ID, "second")
	if err != nil {
		t.Fatalf("second message was not queued: %v", err)
	}
	if second.ID != "" {
		t.Fatalf("queued message unexpectedly started a concurrent main turn: %#v", second)
	}
	if pending, err := database.PendingInboxCount(ctx, task.ID); err != nil || pending != 1 {
		t.Fatalf("expected one queued inbox message, pending=%d err=%v", pending, err)
	}
	if err := service.CompleteTask(ctx, task.ID); !errors.Is(err, store.ErrActiveTurn) {
		t.Fatalf("expected active turn completion error, got %v", err)
	}
	close(block)
	waitForTurn(t, database, first.ID, domain.TurnSucceeded)
	waitForTask(t, database, task.ID, domain.TaskWaitingUser)
	turns, err := database.ListTurns(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(turns) != 2 || turns[1].Instruction == "" || turns[1].Status != domain.TurnSucceeded {
		t.Fatalf("queued message was not consumed after main became idle: %#v", turns)
	}
}

func TestManualTaskStaysDraftUntilExplicitStart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	secretStore, err := secrets.Open(filepath.Join(t.TempDir(), "secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	project := domain.Project{ID: "project-manual", Name: "Manual", CreatedAt: now, UpdatedAt: now}
	workspace := domain.Workspace{ID: "workspace-manual", ProjectID: project.ID, Name: "local", Locality: "local", Transport: "native", RootPath: t.TempDir(), Health: "ready", CreatedAt: now, UpdatedAt: now}
	envGroup := domain.EnvGroup{ID: "env-manual", Name: "stub", ProviderID: "stub", Backend: "stub", Revision: 1, Environment: map[string]string{}, SecretRefs: map[string]string{}, CreatedAt: now, UpdatedAt: now}
	model := domain.Model{ID: "model-manual", DisplayName: "Stub", ProviderID: "stub", Backend: "stub", WireModel: "stub", DefaultEnvGroupID: envGroup.ID, CreatedAt: now, UpdatedAt: now}
	for _, operation := range []func() error{
		func() error { return database.CreateProject(ctx, project) },
		func() error { return database.CreateWorkspace(ctx, workspace) },
		func() error { return database.UpsertEnvGroup(ctx, envGroup) },
		func() error { return database.UpsertModel(ctx, model) },
	} {
		if err := operation(); err != nil {
			t.Fatal(err)
		}
	}
	service := NewService(database, secretStore, &stubExecutor{})
	task, err := service.CreateTask(ctx, CreateTaskInput{
		ProjectID: project.ID, WorkspaceID: workspace.ID, Title: "configure first", Request: "run later",
		ModelID: model.ID, StartMode: "manual",
	})
	if err != nil {
		t.Fatal(err)
	}
	if task.Status != domain.TaskDraft {
		t.Fatalf("manual task status = %s, want draft", task.Status)
	}
	if _, err := service.SubmitMessage(ctx, task.ID, task.OriginalRequest); err == nil || !strings.Contains(err.Error(), "must be started") {
		t.Fatalf("draft accepted message: %v", err)
	}
	started, err := service.StartTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if started.Status != domain.TaskActive {
		t.Fatalf("started task status = %s, want active", started.Status)
	}
	if _, err := service.StartTask(ctx, task.ID); err == nil {
		t.Fatal("second start unexpectedly succeeded")
	}
	turn, err := service.SubmitMessage(ctx, task.ID, task.OriginalRequest)
	if err != nil {
		t.Fatal(err)
	}
	waitForTurn(t, database, turn.ID, domain.TurnSucceeded)
}

func TestTaskMultiTurnFlow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	secretStore, err := secrets.Open(filepath.Join(t.TempDir(), "secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	project := domain.Project{ID: "project-1", Name: "AHA2", CreatedAt: now, UpdatedAt: now}
	if err := database.CreateProject(ctx, project); err != nil {
		t.Fatal(err)
	}
	workspace := domain.Workspace{
		ID: "workspace-1", ProjectID: project.ID, Name: "local", Locality: "local", Transport: "native",
		RootPath: t.TempDir(), Health: "ready", AgentAPIMode: "auto", AgentAPIStatus: "ready",
		AgentAPIResolvedURL: "https://workspace.example.test", CreatedAt: now, UpdatedAt: now,
	}
	if err := database.CreateWorkspace(ctx, workspace); err != nil {
		t.Fatal(err)
	}
	envGroup := domain.EnvGroup{ID: "env-1", Name: "stub", ProviderID: "stub", Backend: "stub", Revision: 1, Environment: map[string]string{}, CreatedAt: now, UpdatedAt: now}
	model := domain.Model{ID: "model-1", DisplayName: "Stub", ProviderID: "stub", Backend: "stub", WireModel: "stub", DefaultEnvGroupID: envGroup.ID, CreatedAt: now, UpdatedAt: now}
	if err := database.UpsertModel(ctx, model); err != nil {
		t.Fatal(err)
	}
	if err := database.UpsertEnvGroup(ctx, envGroup); err != nil {
		t.Fatal(err)
	}
	// Skills are vault packages after the cutover: the selected global package
	// and the unselected project package both live in the vault.
	vaultConfig := knowledgevault.DefaultConfig(t.TempDir())
	if _, err := knowledgevault.Bootstrap(vaultConfig, knowledgevault.InitOptions{VaultName: "Task Flow"}); err != nil {
		t.Fatal(err)
	}
	writeVault := func(relative, content string) {
		target := filepath.Join(vaultConfig.VaultPath, filepath.FromSlash(relative))
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeVault("global/skills/selected/SKILL.md", "---\nname: Selected\ndescription: Selected skill\n---\n\nUse selected skill.\n")
	writeVault("global/skills/selected/scripts/check.sh", "echo selected\n")
	writeVault("projects/aha/index.md", "---\nid: knowledge_root_project_aha\ntitle: AHA2\nscope: project\nproject_id: "+project.ID+"\ntype: navigation\nstatus: verified\nis_index: true\n---\nAHA2.\n")
	writeVault("projects/aha/skills/other/SKILL.md", "---\nname: Other\ndescription: Other skill\n---\n\nDo not use this skill.\n")
	index, err := knowledgevault.OpenIndex(ctx, vaultConfig.IndexPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := index.Rebuild(ctx, vaultConfig.VaultPath); err != nil {
		t.Fatal(err)
	}
	if err := index.Close(); err != nil {
		t.Fatal(err)
	}
	manager, err := knowledgevault.NewManager(vaultConfig)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.SetEnabled(ctx, true); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = manager.Close() })
	selectedSkillID := "vault-skill:global:selected"
	service := NewService(database, secretStore, &stubExecutor{})
	service.SetKnowledgeVault(manager, true)
	service.SetKnowledgeVaultRuntimeWrite(true)
	capabilities := agentapi.NewCapabilities()
	service.SetAgentAPI(capabilities, "https://aha.example.test")
	// This test covers environment injection, so it opts into the external
	// proxy explicitly; the default is now off.
	if _, err := database.UpdateProxySettings(ctx, domain.ProxySettings{
		Mode: "external", HTTPProxy: "http://127.0.0.1:7897", HTTPSProxy: "http://127.0.0.1:7897",
		NoProxy: "localhost,127.0.0.1,::1", ManagedRefreshIntervalMins: 1440, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	task, err := service.CreateTask(ctx, CreateTaskInput{
		ProjectID: project.ID, WorkspaceID: workspace.ID, Title: "test", Request: "run test",
		ModelID: model.ID, ProxyEnabled: true, SkillIDs: []string{selectedSkillID},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := database.UpsertBackendSession(ctx, domain.BackendSession{
		ID: "channel-session", TaskID: task.ID, AgentID: "main", WorkspaceID: workspace.ID,
		Backend: "stub", ModelID: model.ID, EnvGroupRevision: 1,
		IdentityContext: "channel-assistant:external-channel", ProviderSession: "channel-provider",
		Status: "active", CreatedAt: now, LastUsedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	for index := 0; index < 2; index++ {
		turn, err := service.SubmitMessage(ctx, task.ID, "continue")
		if err != nil {
			t.Fatal(err)
		}
		waitForTurn(t, database, turn.ID, domain.TurnSucceeded)
		waitForTask(t, database, task.ID, domain.TaskWaitingUser)
	}
	turns, err := database.ListTurns(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(turns) != 2 || turns[1].BackendSessionID != turns[0].BackendSessionID {
		t.Fatalf("session was not reused: %#v", turns)
	}
	for _, item := range turns {
		if item.ContextReadyAt.IsZero() || item.SessionReadyAt.IsZero() || item.StartedAt.IsZero() ||
			item.FirstEventAt.IsZero() || item.LastActivityAt.IsZero() || item.BackendFinishedAt.IsZero() {
			t.Fatalf("turn stage timestamps were not persisted: %#v", item)
		}
	}
	prompts, providerInputs := service.executor.(*stubExecutor).requestHistory()
	if len(prompts) < 2 || !strings.Contains(prompts[0], "## Where instructions come from") ||
		!strings.Contains(prompts[0], ".aha2-context") || !strings.Contains(prompts[0], "agent-api.md") {
		t.Fatalf("routed prompt was not used: %#v", prompts)
	}
	if len(providerInputs) < 2 || providerInputs[0] != "" || providerInputs[1] != "stub-session-1" {
		t.Fatalf("web turn reused a mismatched identity session: %#v", providerInputs)
	}
	sessions, err := database.ListBackendSessionsForAgent(ctx, task.ID, "main")
	if err != nil {
		t.Fatal(err)
	}
	statusByID := map[string]string{}
	for _, session := range sessions {
		statusByID[session.ID] = session.Status
	}
	if statusByID["channel-session"] != "superseded" || statusByID[turns[0].BackendSessionID] != "active" {
		t.Fatalf("identity transition did not rotate sessions: %#v", sessions)
	}
	environments := service.executor.(*stubExecutor).environmentHistory()
	if len(environments) < 2 || environments[0]["HTTP_PROXY"] != "http://127.0.0.1:7897" ||
		environments[0]["HTTPS_PROXY"] != "http://127.0.0.1:7897" || !strings.Contains(environments[0]["NO_PROXY"], "workspace.example.test") {
		t.Fatalf("shared proxy was not injected: %#v", environments)
	}
	if environments[0]["AHA2_AGENT_API_URL"] != "https://workspace.example.test" || environments[0]["AHA2_AGENT_API_TOKEN"] == "" ||
		environments[0]["AHA2_AGENT_API_TOKEN"] == environments[1]["AHA2_AGENT_API_TOKEN"] {
		t.Fatalf("per-turn Agent API capability was not injected: %#v", environments)
	}
	scratchDir := filepath.Join(workspace.RootPath, ".aha2-context", task.ID, "scratch", "main")
	if environments[0]["AHA2_SCRATCH_DIR"] != scratchDir {
		t.Fatalf("scratch path was not injected: %#v", environments[0])
	}
	if environments[0]["GOTMPDIR"] != scratchDir {
		t.Fatalf("go build temp was not pointed at scratch: %#v", environments[0])
	}
	if info, err := os.Stat(scratchDir); err != nil || !info.IsDir() {
		t.Fatalf("scratch directory was not created: %v %v", info, err)
	}
	if !strings.Contains(prompts[0], "scratch dir: "+scratchDir) {
		t.Fatalf("prompt did not expose the scratch path: %s", prompts[0])
	}
	if err := os.WriteFile(filepath.Join(scratchDir, "probe.log"), []byte("temporary"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := capabilities.Authenticate(environments[0]["AHA2_AGENT_API_TOKEN"]); err == nil {
		t.Fatal("finished Turn capability was not revoked")
	}
	for index := range prompts {
		if strings.Contains(prompts[index], environments[index]["AHA2_AGENT_API_TOKEN"]) {
			t.Fatal("Agent API capability leaked into the prompt")
		}
	}
	manifest := filepath.Join(workspace.RootPath, ".aha2-context", task.ID, "main", "manifest.json")
	if _, err := os.Stat(manifest); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("context manifest was materialized: %v", err)
	}
	taskContextRoot := filepath.Join(workspace.RootPath, ".aha2-context", task.ID)
	contextEntries, err := os.ReadDir(taskContextRoot)
	if err != nil {
		t.Fatal(err)
	}
	sharedRoot := ""
	for _, entry := range contextEntries {
		if entry.IsDir() && strings.HasPrefix(entry.Name(), "shared-") {
			sharedRoot = filepath.Join(taskContextRoot, entry.Name())
		}
	}
	if sharedRoot == "" {
		t.Fatalf("shared Context snapshot was not materialized: %#v", contextEntries)
	}
	selectedSkillEntry := filepath.Join(sharedRoot, "skills", "global", "selected", "SKILL.md")
	if data, err := os.ReadFile(selectedSkillEntry); err != nil || !strings.Contains(string(data), "Use selected skill.") {
		t.Fatalf("selected skill entry was not materialized: %q %v", data, err)
	}
	if data, err := os.ReadFile(filepath.Join(sharedRoot, "skills", "global", "selected", "scripts", "check.sh")); err != nil || !strings.Contains(string(data), "selected") {
		t.Fatalf("selected skill script was not materialized: %q %v", data, err)
	}
	if _, err := os.Stat(filepath.Join(sharedRoot, "skills", "global", "other", "SKILL.md")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unselected skill was materialized as a global package: %v", err)
	}
	projectOther, _ := filepath.Glob(filepath.Join(sharedRoot, "skills", "project", "*", "other", "SKILL.md"))
	if len(projectOther) != 0 {
		t.Fatalf("unselected skill was materialized as a project package: %#v", projectOther)
	}
	if _, err := os.Stat(filepath.Join(sharedRoot, "agent-api.md")); err != nil {
		t.Fatalf("Agent API guide was not shared: %v", err)
	}
	for _, privatePath := range []string{
		filepath.Join(taskContextRoot, "main", "skills"),
		filepath.Join(taskContextRoot, "main", "agent-api.md"),
		filepath.Join(taskContextRoot, "main", "knowledge"),
	} {
		if _, err := os.Stat(privatePath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("shared resource remained Agent-private at %s: %v", privatePath, err)
		}
	}
	current, err := database.Task(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.UpdateTaskStatus(ctx, task.ID, current.Status, domain.TaskActive, time.Now().UTC().Format(time.RFC3339Nano), ""); err != nil {
		t.Fatal(err)
	}
	if err := database.UpdateTaskStatus(ctx, task.ID, domain.TaskActive, domain.TaskFailed, time.Now().UTC().Format(time.RFC3339Nano), time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	// A failed Task can be reopened, so its scratch stays until the Task closes.
	if _, err := os.Stat(scratchDir); err != nil {
		t.Fatalf("failed task lost its scratch directory: %v", err)
	}
	retry, err := service.SubmitMessage(ctx, task.ID, "retry failed task")
	if err != nil {
		t.Fatalf("failed task did not resume: %v", err)
	}
	waitForTurn(t, database, retry.ID, domain.TurnSucceeded)
	waitForTask(t, database, task.ID, domain.TaskWaitingUser)
	if err := service.CompleteTask(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	waitForTask(t, database, task.ID, domain.TaskCompleted)
	if _, err := os.Stat(filepath.Join(workspace.RootPath, ".aha2-context", task.ID, "scratch")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("scratch survived task completion: %v", err)
	}
	if err := service.ReopenTask(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	waitForTask(t, database, task.ID, domain.TaskWaitingUser)
}

func TestAgentSessionCompactAndReset(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	secretStore, err := secrets.Open(filepath.Join(t.TempDir(), "secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	project := domain.Project{ID: "project-session", Name: "Session", CreatedAt: now, UpdatedAt: now}
	workspace := domain.Workspace{
		ID: "workspace-session", ProjectID: project.ID, Name: "local", Locality: "local",
		Transport: "native", RootPath: t.TempDir(), Health: "ready", CreatedAt: now, UpdatedAt: now,
	}
	envGroup := domain.EnvGroup{
		ID: "env-session", Name: "stub", ProviderID: "stub", Backend: "stub", Revision: 1,
		Environment: map[string]string{}, SecretRefs: map[string]string{}, CreatedAt: now, UpdatedAt: now,
	}
	model := domain.Model{
		ID: "model-session", DisplayName: "Stub", ProviderID: "stub", Backend: "stub", WireModel: "stub",
		DefaultEnvGroupID: envGroup.ID, CreatedAt: now, UpdatedAt: now,
	}
	for _, operation := range []func() error{
		func() error { return database.CreateProject(ctx, project) },
		func() error { return database.CreateWorkspace(ctx, workspace) },
		func() error { return database.UpsertEnvGroup(ctx, envGroup) },
		func() error { return database.UpsertModel(ctx, model) },
	} {
		if err := operation(); err != nil {
			t.Fatal(err)
		}
	}
	executor := &stubExecutor{}
	service := NewService(database, secretStore, executor)
	task, err := service.CreateTask(ctx, CreateTaskInput{
		ProjectID: project.ID, WorkspaceID: workspace.ID, Title: "session",
		Request: "session controls", ModelID: model.ID, CollaborationMode: "auto", MaxAgents: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	first, err := service.SubmitMessage(ctx, task.ID, "first")
	if err != nil {
		t.Fatal(err)
	}
	waitForTurn(t, database, first.ID, domain.TurnSucceeded)
	waitForTask(t, database, task.ID, domain.TaskWaitingUser)
	first, _ = database.Turn(ctx, first.ID)

	compacted, err := service.CompactAgentSession(ctx, task.ID, "main")
	if err != nil || compacted.ID != first.BackendSessionID || compacted.Status != "compacted" {
		t.Fatalf("compact failed: %#v %v", compacted, err)
	}
	if handoff, err := database.PendingAgentSessionHandoff(ctx, task.ID, "main"); err != nil || handoff.SourceBackendSessionID != compacted.ID {
		t.Fatalf("compact handoff missing: %#v %v", handoff, err)
	}
	second, err := service.SubmitMessage(ctx, task.ID, "second")
	if err != nil {
		t.Fatal(err)
	}
	waitForTurn(t, database, second.ID, domain.TurnSucceeded)
	waitForTask(t, database, task.ID, domain.TaskWaitingUser)
	second, _ = database.Turn(ctx, second.ID)
	if second.BackendSessionID == first.BackendSessionID {
		t.Fatalf("compact reused old backend session: %#v %#v", first, second)
	}
	waitForNoPendingHandoff(t, database, task.ID, "main")

	reset, err := service.ResetAgentSession(ctx, task.ID, "main")
	if err != nil || reset.ID != second.BackendSessionID || reset.Status != "reset" {
		t.Fatalf("reset failed: %#v %v", reset, err)
	}
	third, err := service.SubmitMessage(ctx, task.ID, "third")
	if err != nil {
		t.Fatal(err)
	}
	waitForTurn(t, database, third.ID, domain.TurnSucceeded)
	waitForTask(t, database, task.ID, domain.TaskWaitingUser)
	third, _ = database.Turn(ctx, third.ID)
	if third.BackendSessionID == second.BackendSessionID {
		t.Fatalf("reset reused old backend session: %#v %#v", second, third)
	}

	prompts, providerInputs := executor.requestHistory()
	if len(prompts) < 3 || !strings.Contains(prompts[1], "## Compact Handoff") || !strings.Contains(prompts[1], "previous Backend Session for main") || providerInputs[1] != "" {
		t.Fatalf("compact did not start a fresh session with handoff: prompts=%d inputs=%#v", len(prompts), providerInputs)
	}
	if strings.Contains(prompts[2], "The previous Backend Session was compacted by AHA") || providerInputs[2] != "" {
		t.Fatalf("reset unexpectedly carried a handoff or resumed a session: input=%q", providerInputs[2])
	}

	if _, err := database.UpsertTaskAgent(ctx, domain.TaskAgent{
		TaskID: task.ID, AgentID: "sub-001", Role: "sub", Status: "idle", Title: "Child",
		RuntimeConfigSnapshotID: task.RuntimeConfigSnapshotID, InheritMain: true, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	childTurn, err := service.SubmitAgentMessage(ctx, task.ID, "sub-001", "child")
	if err != nil {
		t.Fatal(err)
	}
	waitForTurn(t, database, childTurn.ID, domain.TurnSucceeded)
	waitForTask(t, database, task.ID, domain.TaskWaitingUser)
	if _, err := service.ResetAgentSession(ctx, task.ID, "sub-001"); err != nil {
		t.Fatal(err)
	}
	mainSessions, _ := database.ListBackendSessionsForAgent(ctx, task.ID, "main")
	var mainActive string
	for _, session := range mainSessions {
		if session.Status == "active" {
			mainActive = session.ID
		}
	}
	if mainActive != third.BackendSessionID {
		t.Fatalf("resetting child changed main session: active=%q want=%q", mainActive, third.BackendSessionID)
	}

	block := make(chan struct{})
	executor.block = block
	active, err := service.SubmitMessage(ctx, task.ID, "active")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.CompactAgentSession(ctx, task.ID, "main"); !errors.Is(err, store.ErrActiveTurn) {
		t.Fatalf("active compact error = %v", err)
	}
	if _, err := service.ResetAgentSession(ctx, task.ID, "main"); !errors.Is(err, store.ErrActiveTurn) {
		t.Fatalf("active reset error = %v", err)
	}
	close(block)
	waitForTurn(t, database, active.ID, domain.TurnSucceeded)
}

func TestSharedContextCleanupProtectsActiveTurnsAndOtherTasks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	workspaceRoot := t.TempDir()
	workspace := domain.Workspace{ID: "workspace-context-cleanup", Transport: "native", RootPath: workspaceRoot}
	taskRoot := filepath.Join(workspaceRoot, ".aha2-context", "task-1")
	root := func(hashByte string) string {
		return filepath.Join(taskRoot, "shared-"+strings.Repeat(hashByte, 64))
	}
	stale, first, second := root("a"), root("b"), root("c")
	otherTask := filepath.Join(workspaceRoot, ".aha2-context", "task-2", "shared-"+strings.Repeat("d", 64))
	agentRoot := filepath.Join(taskRoot, "main")
	for _, directory := range []string{stale, otherTask, agentRoot} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	service := &Service{
		sharedContexts: map[string]*sharedContextState{},
		latestShared:   map[string]string{},
	}
	firstFile := filepath.Join(first, "agent-api.md")
	releaseFirst, err := service.materializeSharedContext(ctx, workspace, workspaceRoot, first, map[string]string{firstFile: "first"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stale); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("startup leftover survived: %v", err)
	}
	secondFile := filepath.Join(second, "agent-api.md")
	releaseSecond, err := service.materializeSharedContext(ctx, workspace, workspaceRoot, second, map[string]string{secondFile: "second"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(first); err != nil {
		t.Fatalf("active Turn snapshot was removed: %v", err)
	}
	releaseFirst()
	if _, err := os.Stat(first); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("released old snapshot survived: %v", err)
	}
	for _, retained := range []string{second, otherTask, agentRoot} {
		if _, err := os.Stat(retained); err != nil {
			t.Fatalf("cleanup crossed ownership boundary %s: %v", retained, err)
		}
	}
	releaseSecond()
	if _, err := os.Stat(second); err != nil {
		t.Fatalf("latest snapshot was not retained: %v", err)
	}
	service.sharedContextMu.Lock()
	defer service.sharedContextMu.Unlock()
	if len(service.sharedContexts) != 1 || service.sharedContexts[second] == nil || service.sharedContexts[second].refs != 0 {
		t.Fatalf("shared Context lease state was not compacted: %#v", service.sharedContexts)
	}
}

func TestMultiAgentRoundCreatesIntegrationTurn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	secretStore, err := secrets.Open(filepath.Join(t.TempDir(), "secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	project := domain.Project{ID: "project-agents", Name: "AHA2", CreatedAt: now, UpdatedAt: now}
	workspace := domain.Workspace{
		ID: "workspace-agents", ProjectID: project.ID, Name: "local", Locality: "local",
		Transport: "native", RootPath: t.TempDir(), Health: "ready", CreatedAt: now, UpdatedAt: now,
	}
	envGroup := domain.EnvGroup{
		ID: "env-agents", Name: "stub", ProviderID: "stub", Backend: "stub", Revision: 1,
		Environment: map[string]string{}, SecretRefs: map[string]string{}, CreatedAt: now, UpdatedAt: now,
	}
	model := domain.Model{
		ID: "model-agents", DisplayName: "Stub", ProviderID: "stub", Backend: "stub", WireModel: "stub",
		ContextWindow: 1000, DefaultEnvGroupID: envGroup.ID, CreatedAt: now, UpdatedAt: now,
	}
	for _, operation := range []func() error{
		func() error { return database.CreateProject(ctx, project) },
		func() error { return database.CreateWorkspace(ctx, workspace) },
		func() error { return database.UpsertModel(ctx, model) },
		func() error { return database.UpsertEnvGroup(ctx, envGroup) },
	} {
		if err := operation(); err != nil {
			t.Fatal(err)
		}
	}
	executor := &multiAgentExecutor{holdParentUntilFanIn: true}
	service := NewService(database, secretStore, executor)
	executor.service = service
	task, err := service.CreateTask(ctx, CreateTaskInput{
		ProjectID: project.ID, WorkspaceID: workspace.ID, Title: "agents", Request: "coordinate agents",
		ModelID: model.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.SubmitMessage(ctx, task.ID, "coordinate agents"); err != nil {
		t.Fatal(err)
	}
	waitForTask(t, database, task.ID, domain.TaskWaitingUser)
	round, err := database.LatestRound(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if round.Status != domain.RoundCompleted {
		t.Fatalf("round did not complete: %#v", round)
	}
	turns, err := database.TurnsForRound(ctx, round.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(turns) != 4 {
		t.Fatalf("expected one merged main integration turn after two sub-agents; got %#v", turns)
	}
	var integrations int
	for _, turn := range turns {
		if turn.AgentID == "main" && turn.Generation > 0 && turn.Result == "integrated result" {
			integrations++
		}
		if turn.ContextWindow != 1000 || usageNumberForTest(turn.Usage, "input_tokens") != 500 {
			t.Fatalf("turn context usage missing: %#v", turn)
		}
	}
	if integrations != 1 {
		t.Fatalf("expected exactly one merged integration turn: %#v", turns)
	}
	for _, turn := range turns {
		if turn.Status != domain.TurnSucceeded {
			continue
		}
		stream, err := database.ConversationPageForAgent(ctx, task.ID, turn.AgentID, 0, 0, 100, nil)
		if err != nil {
			t.Fatal(err)
		}
		finals, progress, commentary, reasoning, backendStreams := 0, 0, 0, 0, 0
		for _, item := range stream.Items {
			if item.TurnID != turn.ID {
				continue
			}
			if item.RouteKind == "turn_result" && (item.Kind == "agent_message" || item.Kind == "agent_result") {
				finals++
			}
			if item.Kind == "agent_progress" {
				progress++
			}
			if item.Kind == "agent_message_update" && item.RouteKind == "agent_progress" {
				commentary++
			}
			if item.Kind == "agent_reasoning_update" && item.Category == "update" {
				reasoning++
			}
			if item.RouteKind == "backend_stream" || item.Kind == "agent_message_update" && item.RouteKind == "" {
				backendStreams++
			}
		}
		if finals != 1 || progress != 1 || commentary != 2 || reasoning != 1 || backendStreams != 0 {
			t.Fatalf("turn %s conversation was not finalized exactly once: finals=%d progress=%d commentary=%d reasoning=%d streams=%d items=%#v", turn.ID, finals, progress, commentary, reasoning, backendStreams, stream.Items)
		}
		// The live agent_reasoning projection must land in the Thinking filter
		// and stay out of the Agent Update filter, while progress and
		// commentary updates stay in Update.
		thinkingPage, err := database.ConversationPageForAgent(ctx, task.ID, turn.AgentID, 0, 0, 100, []string{"thinking"})
		if err != nil {
			t.Fatal(err)
		}
		updatePage, err := database.ConversationPageForAgent(ctx, task.ID, turn.AgentID, 0, 0, 100, []string{"update"})
		if err != nil {
			t.Fatal(err)
		}
		thinkingRows, updateRows := 0, 0
		for _, item := range thinkingPage.Items {
			if item.Kind != domain.ConversationKindReasoning {
				t.Fatalf("thinking filter returned a non-reasoning row: %#v", item)
			}
			if item.TurnID == turn.ID {
				thinkingRows++
			}
		}
		for _, item := range updatePage.Items {
			if item.Kind == domain.ConversationKindReasoning {
				t.Fatalf("update filter returned a reasoning row: %#v", item)
			}
			if item.TurnID == turn.ID && (item.Kind == "agent_progress" || item.Kind == "agent_message_update") {
				updateRows++
			}
		}
		if thinkingRows != 1 || updateRows != progress+commentary {
			t.Fatalf("turn %s thinking/update split: thinking=%d update=%d want 1/%d", turn.ID, thinkingRows, updateRows, progress+commentary)
		}
	}
	agents, err := database.ListTaskAgents(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(agents) != 3 {
		t.Fatalf("expected persistent main and two sub-agents: %#v", agents)
	}
	taskContextRoot := filepath.Join(workspace.RootPath, ".aha2-context", task.ID)
	contextEntries, err := os.ReadDir(taskContextRoot)
	if err != nil {
		t.Fatal(err)
	}
	sharedRoots := 0
	for _, entry := range contextEntries {
		if entry.IsDir() && strings.HasPrefix(entry.Name(), "shared-") {
			sharedRoots++
		}
	}
	if sharedRoots != 1 {
		t.Fatalf("expected one shared immutable Context snapshot, got %d entries=%#v", sharedRoots, contextEntries)
	}
	for _, agentID := range []string{"main", "sub-001", "sub-002"} {
		for _, relative := range []string{"knowledge", "skills", "agent-api.md"} {
			if _, err := os.Stat(filepath.Join(taskContextRoot, agentID, relative)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("agent %s retained private shared resource %s: %v", agentID, relative, err)
			}
		}
	}
	service.sharedContextMu.Lock()
	materializedSharedContexts := len(service.sharedContexts)
	service.sharedContextMu.Unlock()
	if materializedSharedContexts != 1 {
		t.Fatalf("shared Context snapshot was not deduplicated: %d", materializedSharedContexts)
	}
	if pending, err := database.PendingInboxCount(ctx, task.ID); err != nil || pending != 0 {
		t.Fatalf("inbox was not fully consumed: pending=%d err=%v", pending, err)
	}
	page, err := database.ConversationPage(ctx, task.ID, 0, 0, 100, nil)
	if err != nil {
		t.Fatal(err)
	}
	categories := map[string]bool{}
	var orchestrationCards int
	var collaborationResults int
	for _, item := range page.Items {
		categories[item.Category] = true
		if item.Kind == "collaboration_result_routed" {
			collaborationResults++
			if item.StreamAgentID != "main" || item.AgentID == "main" ||
				item.RouteKind != "collaboration_result" || item.Payload["batch_id"] == nil {
				t.Fatalf("collaboration result leaked or lost routing metadata: %#v", item)
			}
		}
		if item.Kind == "agent_batch_dispatched" {
			orchestrationCards++
			routes, _ := item.Payload["agent_routes"].([]any)
			if len(routes) != 2 {
				t.Fatalf("orchestration routes missing: %#v", item.Payload)
			}
			for _, rawRoute := range routes {
				route, _ := rawRoute.(map[string]any)
				if route["status"] != string(domain.TurnSucceeded) {
					t.Fatalf("route status was not frozen per card: %#v", route)
				}
			}
		}
	}
	for _, category := range []string{"chat", "update", "tool"} {
		if !categories[category] {
			t.Fatalf("conversation category %q missing: %#v", category, page.Items)
		}
	}
	if orchestrationCards != 1 {
		t.Fatalf("AHA orchestration card missing: %#v", page.Items)
	}
	if collaborationResults != 2 {
		t.Fatalf("expected two child results in Main conversation, got %d: %#v", collaborationResults, page.Items)
	}
	turnDurationCards := 0
	for _, item := range page.Items {
		if item.Kind == "turn_duration" {
			turnDurationCards++
			if item.Payload["elapsed_ms"] == nil || item.Payload["run_duration_ms"] == nil {
				t.Fatalf("turn duration payload incomplete: %#v", item)
			}
		}
	}
	if turnDurationCards == 0 {
		t.Fatalf("turn duration card missing: %#v", page.Items)
	}
	childPage, err := database.ConversationPageForAgent(ctx, task.ID, "sub-001", 0, 0, 100, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range childPage.Items {
		if item.StreamAgentID != "sub-001" {
			t.Fatalf("child conversation leaked another stream: %#v", item)
		}
		if item.Kind == "agent_batch_dispatched" {
			t.Fatalf("AHA orchestration card leaked into child conversation: %#v", item)
		}
	}
	envGroup2 := envGroup
	envGroup2.ID = "env-agents-2"
	envGroup2.Name = "stub 2"
	model2 := model
	model2.ID = "model-agents-2"
	model2.DisplayName = "Stub 2"
	model2.WireModel = "stub-2"
	model2.DefaultEnvGroupID = envGroup2.ID
	if err := database.UpsertEnvGroup(ctx, envGroup2); err != nil {
		t.Fatal(err)
	}
	if err := database.UpsertModel(ctx, model2); err != nil {
		t.Fatal(err)
	}
	if _, err := service.UpdateAgentConfig(ctx, task.ID, "main", UpdateAgentConfigInput{ModelID: model2.ID}); err != nil {
		t.Fatal(err)
	}
	page, err = database.ConversationPageForAgent(ctx, task.ID, "main", 0, 0, 100, nil)
	if err != nil {
		t.Fatal(err)
	}
	configCardFound := false
	for _, item := range page.Items {
		if item.Kind == "agent_config_updated" {
			configCardFound = true
			if item.Payload["model_name"] != model2.DisplayName {
				t.Fatalf("agent config card model missing: %#v", item)
			}
		}
	}
	if !configCardFound {
		t.Fatalf("agent config update card missing: %#v", page.Items)
	}
	agents, err = service.TaskAgents(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, agent := range agents {
		if agent.ModelID != model2.ID {
			t.Fatalf("main config did not propagate to inherited agent: %#v", agents)
		}
		if agent.AgentID != "main" && !agent.InheritMain {
			t.Fatalf("new sub-agent should inherit main config: %#v", agent)
		}
	}
	if err := database.DeleteModel(ctx, model2.ID); err != nil {
		t.Fatal(err)
	}
	agents, err = service.TaskAgents(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, agent := range agents {
		if agent.RuntimeConfigValid || !strings.Contains(agent.RuntimeConfigError, "模型已删除") {
			t.Fatalf("deleted model did not invalidate agent config: %#v", agent)
		}
	}
	if _, err := service.SubmitAgentMessage(ctx, task.ID, "main", "must be blocked"); err == nil || !strings.Contains(err.Error(), "模型已删除") {
		t.Fatalf("message submission was not blocked for deleted model: %v", err)
	}
}

func TestMultiAgentInlineWaitKeepsMainInOneTurn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	secretStore, err := secrets.Open(filepath.Join(t.TempDir(), "secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	project := domain.Project{ID: "project-inline-agents", Name: "AHA2", CreatedAt: now, UpdatedAt: now}
	workspace := domain.Workspace{
		ID: "workspace-inline-agents", ProjectID: project.ID, Name: "local", Locality: "local",
		Transport: "native", RootPath: t.TempDir(), Health: "ready", CreatedAt: now, UpdatedAt: now,
	}
	envGroup := domain.EnvGroup{
		ID: "env-inline-agents", Name: "stub", ProviderID: "stub", Backend: "stub", Revision: 1,
		Environment: map[string]string{}, SecretRefs: map[string]string{}, CreatedAt: now, UpdatedAt: now,
	}
	model := domain.Model{
		ID: "model-inline-agents", DisplayName: "Stub", ProviderID: "stub", Backend: "stub", WireModel: "stub",
		ContextWindow: 1000, DefaultEnvGroupID: envGroup.ID, CreatedAt: now, UpdatedAt: now,
	}
	for _, operation := range []func() error{
		func() error { return database.CreateProject(ctx, project) },
		func() error { return database.CreateWorkspace(ctx, workspace) },
		func() error { return database.UpsertModel(ctx, model) },
		func() error { return database.UpsertEnvGroup(ctx, envGroup) },
	} {
		if err := operation(); err != nil {
			t.Fatal(err)
		}
	}
	executor := &multiAgentExecutor{waitForBatch: true}
	service := NewService(database, secretStore, executor)
	executor.service = service
	task, err := service.CreateTask(ctx, CreateTaskInput{
		ProjectID: project.ID, WorkspaceID: workspace.ID, Title: "inline agents",
		Request: "coordinate inline agents", ModelID: model.ID,
		CollaborationMode: "auto", MaxAgents: 3,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.SubmitMessage(ctx, task.ID, task.OriginalRequest); err != nil {
		t.Fatal(err)
	}
	waitForTask(t, database, task.ID, domain.TaskWaitingUser)
	round, err := database.LatestRound(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	turns, err := database.TurnsForRound(ctx, round.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(turns) != 3 {
		t.Fatalf("inline fan-in should create one Main and two Sub Turns; got %#v", turns)
	}
	var mainTurns int
	for _, turn := range turns {
		if turn.AgentID == "main" {
			mainTurns++
			if turn.Generation != 0 || turn.Result != "inline integrated" {
				t.Fatalf("unexpected Main Turn: %#v", turn)
			}
		}
	}
	if mainTurns != 1 {
		t.Fatalf("inline fan-in created %d Main Turns", mainTurns)
	}
	executor.mu.Lock()
	progress := executor.collaboration
	batchID := executor.collaborationID
	waitErr := executor.collaborationErr
	executor.mu.Unlock()
	if waitErr != nil || batchID == "" || !progress.Complete || len(progress.Results) != 2 || len(progress.PendingAgentIDs) != 0 {
		t.Fatalf("inline collaboration progress=%#v batch=%q err=%v", progress, batchID, waitErr)
	}
	batch, err := database.CollaborationBatch(ctx, batchID)
	if err != nil || batch.Status != domain.CollaborationBatchConsumed {
		t.Fatalf("inline batch=%#v err=%v", batch, err)
	}
	if pending, err := database.PendingInboxCount(ctx, task.ID); err != nil || pending != 0 {
		t.Fatalf("inline fan-in left pending inbox=%d err=%v", pending, err)
	}
}

func TestMultiAgentFallbackWakesOnFirstResultAndKeepsOneTurn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	secretStore, err := secrets.Open(filepath.Join(t.TempDir(), "secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	project := domain.Project{ID: "project-fallback-agents", Name: "AHA2", CreatedAt: now, UpdatedAt: now}
	workspace := domain.Workspace{
		ID: "workspace-fallback-agents", ProjectID: project.ID, Name: "local", Locality: "local",
		Transport: "native", RootPath: t.TempDir(), Health: "ready", CreatedAt: now, UpdatedAt: now,
	}
	envGroup := domain.EnvGroup{
		ID: "env-fallback-agents", Name: "stub", ProviderID: "stub", Backend: "stub", Revision: 1,
		Environment: map[string]string{}, SecretRefs: map[string]string{}, CreatedAt: now, UpdatedAt: now,
	}
	model := domain.Model{
		ID: "model-fallback-agents", DisplayName: "Stub", ProviderID: "stub", Backend: "stub", WireModel: "stub",
		ContextWindow: 1000, DefaultEnvGroupID: envGroup.ID, CreatedAt: now, UpdatedAt: now,
	}
	for _, operation := range []func() error{
		func() error { return database.CreateProject(ctx, project) },
		func() error { return database.CreateWorkspace(ctx, workspace) },
		func() error { return database.UpsertModel(ctx, model) },
		func() error { return database.UpsertEnvGroup(ctx, envGroup) },
	} {
		if err := operation(); err != nil {
			t.Fatal(err)
		}
	}
	releaseSecondChild := make(chan struct{})
	secondChildBlocked := make(chan struct{}, 1)
	executor := &multiAgentExecutor{
		blockAgentID:           "sub-002",
		agentRelease:           releaseSecondChild,
		agentBlocked:           secondChildBlocked,
		waitForBatchOnFallback: true,
	}
	service := NewService(database, secretStore, executor)
	executor.service = service
	service.collaborationDelay = 20 * time.Millisecond
	task, err := service.CreateTask(ctx, CreateTaskInput{
		ProjectID: project.ID, WorkspaceID: workspace.ID, Title: "fallback agents",
		Request: "coordinate fallback agents", ModelID: model.ID,
		CollaborationMode: "auto", MaxAgents: 3,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.SubmitMessage(ctx, task.ID, task.OriginalRequest); err != nil {
		t.Fatal(err)
	}
	<-secondChildBlocked
	round, err := database.LatestRound(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	waitForRoundAgentTurn(t, database, round.ID, "sub-001", domain.TurnSucceeded)
	waitForRoundAgentTurn(t, database, round.ID, "sub-002", domain.TurnRunning)
	fallbackMain := waitForRoundMainTurn(t, database, round.ID, 1, domain.TurnRunning)
	if !strings.Contains(fallbackMain.Instruction, "after_cursor=") ||
		!strings.Contains(fallbackMain.Instruction, "still running") {
		t.Fatalf("first-result wake did not expose incremental cursors: %s", fallbackMain.Instruction)
	}
	turns, err := database.TurnsForRound(ctx, round.ID)
	if err != nil {
		t.Fatal(err)
	}
	mainTurns := 0
	for _, turn := range turns {
		if turn.AgentID == "main" {
			mainTurns++
		}
	}
	if mainTurns != 2 {
		t.Fatalf("first child result did not wake Main while the second was running: %#v", turns)
	}
	if current, err := database.Task(ctx, task.ID); err != nil || current.Status == domain.TaskWaitingUser {
		t.Fatalf("round settled while collaboration was still open: task=%#v err=%v", current, err)
	}

	close(releaseSecondChild)
	waitForRoundMainTurn(t, database, round.ID, 1, domain.TurnSucceeded)
	executor.mu.Lock()
	batchID := executor.collaborationID
	executor.mu.Unlock()
	batch, err := database.CollaborationBatch(ctx, batchID)
	if err != nil {
		t.Fatal(err)
	}
	progress, err := database.CollaborationProgress(ctx, batchID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if batch.DeliveredCursor < progress.NextCursor {
		t.Fatalf("inline fallback exited with unread results: delivered=%d next=%d", batch.DeliveredCursor, progress.NextCursor)
	}
	waitForTask(t, database, task.ID, domain.TaskWaitingUser)
	turns, err = database.TurnsForRound(ctx, round.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(turns) != 4 {
		t.Fatalf("fallback fan-in should append exactly one Main Turn: %#v", turns)
	}
	mainTurns = 0
	for _, turn := range turns {
		if turn.AgentID != "main" {
			continue
		}
		mainTurns++
		if turn.Generation == 1 && turn.Result != "integrated result" {
			t.Fatalf("unexpected fallback Main result: %#v", turn)
		}
	}
	if mainTurns != 2 {
		t.Fatalf("fallback fan-in created %d Main Turns", mainTurns)
	}
	batches, err := database.CollaborationBatchesForParentTurn(ctx, turns[0].ID)
	if err != nil || len(batches) != 0 {
		t.Fatalf("fallback collaboration was not consumed: batches=%#v err=%v", batches, err)
	}
	if pending, err := database.PendingInboxCount(ctx, task.ID); err != nil || pending != 0 {
		t.Fatalf("fallback fan-in left pending inbox=%d err=%v", pending, err)
	}
}

func TestMultiAgentFallbackCanWakeAgainForNewUnreadResults(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	secretStore, err := secrets.Open(filepath.Join(t.TempDir(), "secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	project := domain.Project{ID: "project-repeat-fallback", Name: "AHA2", CreatedAt: now, UpdatedAt: now}
	workspace := domain.Workspace{
		ID: "workspace-repeat-fallback", ProjectID: project.ID, Name: "local", Locality: "local",
		Transport: "native", RootPath: t.TempDir(), Health: "ready", CreatedAt: now, UpdatedAt: now,
	}
	envGroup := domain.EnvGroup{
		ID: "env-repeat-fallback", Name: "stub", ProviderID: "stub", Backend: "stub", Revision: 1,
		Environment: map[string]string{}, SecretRefs: map[string]string{}, CreatedAt: now, UpdatedAt: now,
	}
	model := domain.Model{
		ID: "model-repeat-fallback", DisplayName: "Stub", ProviderID: "stub", Backend: "stub", WireModel: "stub",
		ContextWindow: 1000, DefaultEnvGroupID: envGroup.ID, CreatedAt: now, UpdatedAt: now,
	}
	for _, operation := range []func() error{
		func() error { return database.CreateProject(ctx, project) },
		func() error { return database.CreateWorkspace(ctx, workspace) },
		func() error { return database.UpsertModel(ctx, model) },
		func() error { return database.UpsertEnvGroup(ctx, envGroup) },
	} {
		if err := operation(); err != nil {
			t.Fatal(err)
		}
	}
	releaseSecondChild := make(chan struct{})
	secondChildBlocked := make(chan struct{}, 1)
	executor := &multiAgentExecutor{
		blockAgentID:           "sub-002",
		agentRelease:           releaseSecondChild,
		agentBlocked:           secondChildBlocked,
		waitForBatchOnFallback: true,
		fallbackExitGeneration: 1,
	}
	service := NewService(database, secretStore, executor)
	executor.service = service
	service.collaborationDelay = 20 * time.Millisecond
	task, err := service.CreateTask(ctx, CreateTaskInput{
		ProjectID: project.ID, WorkspaceID: workspace.ID, Title: "repeat fallback",
		Request: "coordinate repeat fallback", ModelID: model.ID,
		CollaborationMode: "auto", MaxAgents: 3,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.SubmitMessage(ctx, task.ID, task.OriginalRequest); err != nil {
		t.Fatal(err)
	}
	<-secondChildBlocked
	round, err := database.LatestRound(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	// Do not poll for the transient Running status: the first fallback Turn only
	// waits for the already-recorded sub-001 result, so it can complete between
	// two 10ms polls. The durable terminal state is the deterministic
	// observation point; the assertions below still prove Main was woken once
	// for the first result and not again until the second child completes.
	firstFallback := waitForRoundMainTurn(t, database, round.ID, 1, domain.TurnSucceeded)
	waitForRoundAgentTurn(t, database, round.ID, "sub-002", domain.TurnRunning)
	turns, err := database.TurnsForRound(ctx, round.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, turn := range turns {
		if turn.AgentID == "main" && turn.Generation > 1 {
			t.Fatalf("Main was prematurely woken again before another child result: %#v", turns)
		}
	}

	close(releaseSecondChild)
	waitForTask(t, database, task.ID, domain.TaskWaitingUser)
	turns, err = database.TurnsForRound(ctx, round.ID)
	if err != nil {
		t.Fatal(err)
	}
	mainGenerations := map[int]string{}
	for _, turn := range turns {
		if turn.AgentID == "main" {
			mainGenerations[turn.Generation] = turn.Result
		}
	}
	if len(mainGenerations) != 3 ||
		mainGenerations[1] != "partial integration" ||
		mainGenerations[2] != "integrated result" {
		t.Fatalf("unexpected fallback generations: %#v", turns)
	}
	batches, err := database.CollaborationBatchesForParentTurn(ctx, firstFallback.ParentTurnID)
	if err != nil || len(batches) != 0 {
		t.Fatalf("repeat fallback was not consumed: batches=%#v err=%v", batches, err)
	}
}

// TestMultiAgentFallbackCoalescesResultsWithinWakeWindow covers the timer.Reset
// branch: the first child result arms the fallback wake, the second child result
// lands before that wake fires and pushes it out, so Main is woken once with
// every unread result instead of once per result.
func TestMultiAgentFallbackCoalescesResultsWithinWakeWindow(t *testing.T) {
	if testing.Short() {
		t.Skip("waits out a real multi-agent wake window")
	}
	t.Parallel()
	ctx := context.Background()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	secretStore, err := secrets.Open(filepath.Join(t.TempDir(), "secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	project := domain.Project{ID: "project-coalesce-fallback", Name: "AHA2", CreatedAt: now, UpdatedAt: now}
	workspace := domain.Workspace{
		ID: "workspace-coalesce-fallback", ProjectID: project.ID, Name: "local", Locality: "local",
		Transport: "native", RootPath: t.TempDir(), Health: "ready", CreatedAt: now, UpdatedAt: now,
	}
	envGroup := domain.EnvGroup{
		ID: "env-coalesce-fallback", Name: "stub", ProviderID: "stub", Backend: "stub", Revision: 1,
		Environment: map[string]string{}, SecretRefs: map[string]string{}, CreatedAt: now, UpdatedAt: now,
	}
	model := domain.Model{
		ID: "model-coalesce-fallback", DisplayName: "Stub", ProviderID: "stub", Backend: "stub", WireModel: "stub",
		ContextWindow: 1000, DefaultEnvGroupID: envGroup.ID, CreatedAt: now, UpdatedAt: now,
	}
	for _, operation := range []func() error{
		func() error { return database.CreateProject(ctx, project) },
		func() error { return database.CreateWorkspace(ctx, workspace) },
		func() error { return database.UpsertModel(ctx, model) },
		func() error { return database.UpsertEnvGroup(ctx, envGroup) },
	} {
		if err := operation(); err != nil {
			t.Fatal(err)
		}
	}
	releaseSecondChild := make(chan struct{})
	secondChildBlocked := make(chan struct{}, 1)
	executor := &multiAgentExecutor{
		blockAgentID:           "sub-002",
		agentRelease:           releaseSecondChild,
		agentBlocked:           secondChildBlocked,
		waitForBatchOnFallback: true,
	}
	service := NewService(database, secretStore, executor)
	executor.service = service
	// Production coalesces fallback wakes for 350ms. Widen the configured
	// window through the existing test hook so the second result deterministically
	// lands after the first wake was armed and before it fires; the timer.Reset
	// branch under test is unchanged.
	service.collaborationDelay = 3 * time.Second
	task, err := service.CreateTask(ctx, CreateTaskInput{
		ProjectID: project.ID, WorkspaceID: workspace.ID, Title: "coalesce fallback",
		Request: "coordinate coalesce fallback", ModelID: model.ID,
		CollaborationMode: "auto", MaxAgents: 3,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.SubmitMessage(ctx, task.ID, task.OriginalRequest); err != nil {
		t.Fatal(err)
	}
	<-secondChildBlocked
	round, err := database.LatestRound(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	parent := waitForRoundMainTurn(t, database, round.ID, 0, domain.TurnSucceeded)
	timer := waitForCollaborationTimer(t, service, parent.ID)
	turns, err := database.TurnsForRound(ctx, round.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, turn := range turns {
		if turn.AgentID == "main" && turn.Generation > 0 {
			t.Fatalf("Main woke before the coalescing window elapsed: %#v", turns)
		}
	}
	executor.mu.Lock()
	batchID := executor.collaborationID
	executor.mu.Unlock()
	if batchID == "" {
		t.Fatal("collaboration batch was not submitted")
	}
	// sub-001's result is what armed the pending wake and must be unread.
	progress := waitForCollaborationResults(t, database, batchID, 1)
	if progress.Complete {
		t.Fatalf("batch completed while sub-002 was still blocked: %#v", progress)
	}

	close(releaseSecondChild)
	waitForRoundAgentTurn(t, database, round.ID, "sub-002", domain.TurnSucceeded)
	progress = waitForCollaborationResults(t, database, batchID, 2)
	if !progress.Complete || len(progress.PendingAgentIDs) != 0 {
		t.Fatalf("batch did not complete with both child results: %#v", progress)
	}
	// The second result was recorded while the first wake timer was still armed.
	// armCollaborationWake must have reset that same timer instead of scheduling
	// a second wake.
	service.collaborationMu.Lock()
	armed := service.collaborationTimers[parent.ID]
	service.collaborationMu.Unlock()
	if armed == nil || armed != timer {
		t.Fatalf("second result did not reset the pending wake timer: before=%p after=%p", timer, armed)
	}

	fallback := waitForRoundMainTurn(t, database, round.ID, 1, domain.TurnSucceeded)
	if got := strings.Count(fallback.Instruction, "Sub-agent collaboration has unread results."); got != 1 {
		t.Fatalf("expected exactly one coalesced fallback wake, got %d: %s", got, fallback.Instruction)
	}
	for _, want := range []string{
		"### sub-001", "sub-001 result",
		"### sub-002", "sub-002 result",
		"All required sub-agents are complete.",
	} {
		if !strings.Contains(fallback.Instruction, want) {
			t.Fatalf("coalesced wake missing %q: %s", want, fallback.Instruction)
		}
	}
	waitForTask(t, database, task.ID, domain.TaskWaitingUser)
	turns, err = database.TurnsForRound(ctx, round.ID)
	if err != nil {
		t.Fatal(err)
	}
	mainGenerations := map[int]string{}
	for _, turn := range turns {
		if turn.AgentID == "main" {
			mainGenerations[turn.Generation] = turn.Result
		}
	}
	if len(mainGenerations) != 2 || mainGenerations[0] != "delegating" || mainGenerations[1] != "integrated result" {
		t.Fatalf("coalesced fallback created an extra Main Turn: %#v", turns)
	}
	batch, err := database.CollaborationBatch(ctx, batchID)
	if err != nil || batch.DeliveredCursor < progress.NextCursor {
		t.Fatalf("coalesced fallback exited with unread results: batch=%#v next=%d err=%v", batch, progress.NextCursor, err)
	}
	if batches, err := database.CollaborationBatchesForParentTurn(ctx, parent.ID); err != nil || len(batches) != 0 {
		t.Fatalf("coalesced fallback was not consumed: batches=%#v err=%v", batches, err)
	}
	if pending, err := database.PendingInboxCount(ctx, task.ID); err != nil || pending != 0 {
		t.Fatalf("coalesced fallback left pending inbox=%d err=%v", pending, err)
	}
}

func TestSingleModeRejectsAgentActions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	secretStore, err := secrets.Open(filepath.Join(t.TempDir(), "secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	project := domain.Project{ID: "project-single", Name: "Single", CreatedAt: now, UpdatedAt: now}
	workspace := domain.Workspace{
		ID: "workspace-single", ProjectID: project.ID, Name: "local", Locality: "local",
		Transport: "native", RootPath: t.TempDir(), Health: "ready", CreatedAt: now, UpdatedAt: now,
	}
	envGroup := domain.EnvGroup{
		ID: "env-single", Name: "stub", ProviderID: "stub", Backend: "stub", Revision: 1,
		Environment: map[string]string{}, SecretRefs: map[string]string{}, CreatedAt: now, UpdatedAt: now,
	}
	model := domain.Model{
		ID: "model-single", DisplayName: "Stub", ProviderID: "stub", Backend: "stub", WireModel: "stub",
		DefaultEnvGroupID: envGroup.ID, CreatedAt: now, UpdatedAt: now,
	}
	for _, operation := range []func() error{
		func() error { return database.CreateProject(ctx, project) },
		func() error { return database.CreateWorkspace(ctx, workspace) },
		func() error { return database.UpsertEnvGroup(ctx, envGroup) },
		func() error { return database.UpsertModel(ctx, model) },
	} {
		if err := operation(); err != nil {
			t.Fatal(err)
		}
	}
	executor := &multiAgentExecutor{}
	service := NewService(database, secretStore, executor)
	executor.service = service
	task, err := service.CreateTask(ctx, CreateTaskInput{
		ProjectID: project.ID, WorkspaceID: workspace.ID, Title: "single",
		Request: "do not delegate", ModelID: model.ID, CollaborationMode: "single", MaxAgents: 3,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.SubmitMessage(ctx, task.ID, task.OriginalRequest); err != nil {
		t.Fatal(err)
	}
	waitForTask(t, database, task.ID, domain.TaskWaitingUser)
	agents, err := database.ListTaskAgents(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(agents) != 1 || agents[0].AgentID != "main" {
		t.Fatalf("single mode created sub-agents: %#v", agents)
	}
	page, err := database.ConversationPageForAgent(ctx, task.ID, "main", 0, 0, 100, []string{"error"})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) == 0 || page.Items[0].Kind != "agent_action_rejected" {
		t.Fatalf("single-mode rejection was not visible: %#v", page.Items)
	}
}

func usageNumberForTest(usage map[string]any, key string) float64 {
	value, _ := usage[key].(float64)
	return value
}

func TestTurnUsageSubtractsCodexSessionBaseline(t *testing.T) {
	current := map[string]any{"input_tokens": float64(1000), "cached_input_tokens": float64(800), "output_tokens": float64(50), "total_tokens": 1050}
	baseline := map[string]any{"input_tokens": float64(700), "cached_input_tokens": float64(600), "output_tokens": float64(20)}
	delta := turnUsage("codex", current, baseline)
	if usageValue(delta["input_tokens"]) != 300 || usageValue(delta["cached_input_tokens"]) != 200 || usageValue(delta["output_tokens"]) != 30 || usageValue(delta["total_tokens"]) != 330 {
		t.Fatalf("codex turn delta = %#v", delta)
	}
	claude := turnUsage("claude", current, baseline)
	if usageValue(claude["cached_input_tokens"]) != 800 {
		t.Fatalf("claude usage was incorrectly differenced: %#v", claude)
	}
	reset := turnUsage("codex", map[string]any{"input_tokens": float64(100)}, baseline)
	if usageValue(reset["input_tokens"]) != 100 {
		t.Fatalf("reset cumulative usage became negative: %#v", reset)
	}
}

func TestMainTurnRetriesOnceAfterBackendIdleTimeout(t *testing.T) {
	ctx := context.Background()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	secretStore, err := secrets.Open(filepath.Join(t.TempDir(), "secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	project := domain.Project{ID: "project-idle", Name: "Idle", CreatedAt: now, UpdatedAt: now}
	workspace := domain.Workspace{ID: "workspace-idle", ProjectID: project.ID, Name: "local", Locality: "local", Transport: "native", RootPath: t.TempDir(), Health: "ready", CreatedAt: now, UpdatedAt: now}
	env := domain.EnvGroup{ID: "env-idle", Name: "Env", ProviderID: "test", Backend: "codex", Revision: 1, Environment: map[string]string{}, SecretRefs: map[string]string{}, CreatedAt: now, UpdatedAt: now}
	model := domain.Model{ID: "model-idle", DisplayName: "Model", ProviderID: "test", Backend: "codex", WireModel: "model", DefaultEnvGroupID: env.ID, CreatedAt: now, UpdatedAt: now}
	for _, operation := range []func() error{
		func() error { return database.CreateProject(ctx, project) },
		func() error { return database.CreateWorkspace(ctx, workspace) },
		func() error { return database.UpsertEnvGroup(ctx, env) },
		func() error { return database.UpsertModel(ctx, model) },
	} {
		if err := operation(); err != nil {
			t.Fatal(err)
		}
	}
	executor := &idleThenSuccessExecutor{}
	service := NewService(database, secretStore, executor)
	task, err := service.CreateTask(ctx, CreateTaskInput{ProjectID: project.ID, WorkspaceID: workspace.ID, Title: "idle", Request: "retry idle", ModelID: model.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.SubmitMessage(ctx, task.ID, task.OriginalRequest); err != nil {
		t.Fatal(err)
	}
	waitForTask(t, database, task.ID, domain.TaskWaitingUser)
	turns, err := database.ListTurns(ctx, task.ID)
	if err != nil || len(turns) != 2 {
		t.Fatalf("retry turns=%#v err=%v", turns, err)
	}
	if turns[0].Status != domain.TurnFailed || turns[0].WaitingReason != "backend_idle_timeout" || turns[1].Status != domain.TurnSucceeded || turns[1].Attempt != 2 {
		t.Fatalf("idle retry state=%#v", turns)
	}
	if turns[0].InboxBatchID == "" || turns[1].InboxBatchID != turns[0].InboxBatchID {
		t.Fatalf("retry lost inbox provenance: first=%q retry=%q", turns[0].InboxBatchID, turns[1].InboxBatchID)
	}
	page, err := database.ConversationPageForAgent(ctx, task.ID, "main", 0, 0, 100, nil)
	if err != nil {
		t.Fatal(err)
	}
	failedStreams, retryFinals, retryStreams, retryEvents := 0, 0, 0, 0
	progressByTurn := map[string]int{}
	for _, item := range page.Items {
		if item.Kind == "agent_progress" {
			progressByTurn[item.TurnID]++
		}
		if item.TurnID == turns[0].ID && item.RouteKind == "backend_stream" {
			failedStreams++
		}
		if item.TurnID == turns[1].ID && item.RouteKind == "turn_result" {
			retryFinals++
		}
		if item.TurnID == turns[1].ID && item.RouteKind == "backend_stream" {
			retryStreams++
		}
		if item.TurnID == turns[1].ID && item.RouteKind == "retry" && item.Kind == "agent_retry" {
			retryEvents++
		}
	}
	if failedStreams != 1 || retryFinals != 1 || retryStreams != 0 || retryEvents != 1 || progressByTurn[turns[0].ID] != 1 || progressByTurn[turns[1].ID] != 1 {
		t.Fatalf("retry conversation mismatch: failed_streams=%d retry_finals=%d retry_streams=%d retry_events=%d progress=%#v items=%#v", failedStreams, retryFinals, retryStreams, retryEvents, progressByTurn, page.Items)
	}
	messages, err := database.ListMessages(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	assistantReplies := 0
	for _, message := range messages {
		if message.Role == "assistant" {
			assistantReplies++
			if message.Content != "recovered" || message.TurnID != turns[1].ID {
				t.Fatalf("unexpected retry assistant message: %#v", message)
			}
		}
	}
	if assistantReplies != 1 {
		t.Fatalf("retry produced %d assistant replies: %#v", assistantReplies, messages)
	}
}

type contextWindowThenSuccessExecutor struct {
	mu             sync.Mutex
	calls          int
	providerInputs []string
}

func (executor *contextWindowThenSuccessExecutor) Execute(_ context.Context, request ExecutionRequest, emit func(ExecutionEvent)) (ExecutionResult, error) {
	executor.mu.Lock()
	executor.calls++
	call := executor.calls
	executor.providerInputs = append(executor.providerInputs, request.ProviderSessionID)
	executor.mu.Unlock()
	emit(ExecutionEvent{Type: "agent_progress", Data: map[string]any{"message": fmt.Sprintf("attempt %d progress", call)}})
	switch call {
	case 1:
		emit(ExecutionEvent{Type: "agent_message", Data: map[string]any{"text": "first reply"}})
		return ExecutionResult{Reply: "first reply", ProviderSessionID: "session-one"}, nil
	case 2:
		return ExecutionResult{ProviderSessionID: "session-one"}, fmt.Errorf("%w: API Error: 400 litellm.ContextWindowExceededError: maximum context length is 1048576 tokens", backend.ErrContextWindowExceeded)
	default:
		emit(ExecutionEvent{Type: "agent_message", Data: map[string]any{"text": "recovered after reset"}})
		return ExecutionResult{Reply: "recovered after reset", ProviderSessionID: "session-two"}, nil
	}
}

func (executor *contextWindowThenSuccessExecutor) inputs() []string {
	executor.mu.Lock()
	defer executor.mu.Unlock()
	return append([]string(nil), executor.providerInputs...)
}

func TestMainTurnResetsSessionAndRetriesOnceAfterContextWindowExceeded(t *testing.T) {
	ctx := context.Background()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	secretStore, err := secrets.Open(filepath.Join(t.TempDir(), "secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	project := domain.Project{ID: "project-context-window", Name: "Context Window", CreatedAt: now, UpdatedAt: now}
	workspace := domain.Workspace{ID: "workspace-context-window", ProjectID: project.ID, Name: "local", Locality: "local", Transport: "native", RootPath: t.TempDir(), Health: "ready", CreatedAt: now, UpdatedAt: now}
	env := domain.EnvGroup{ID: "env-context-window", Name: "Env", ProviderID: "test", Backend: "codex", Revision: 1, Environment: map[string]string{}, SecretRefs: map[string]string{}, CreatedAt: now, UpdatedAt: now}
	model := domain.Model{ID: "model-context-window", DisplayName: "Model", ProviderID: "test", Backend: "codex", WireModel: "model", DefaultEnvGroupID: env.ID, CreatedAt: now, UpdatedAt: now}
	for _, operation := range []func() error{
		func() error { return database.CreateProject(ctx, project) },
		func() error { return database.CreateWorkspace(ctx, workspace) },
		func() error { return database.UpsertEnvGroup(ctx, env) },
		func() error { return database.UpsertModel(ctx, model) },
	} {
		if err := operation(); err != nil {
			t.Fatal(err)
		}
	}
	executor := &contextWindowThenSuccessExecutor{}
	service := NewService(database, secretStore, executor)
	task, err := service.CreateTask(ctx, CreateTaskInput{ProjectID: project.ID, WorkspaceID: workspace.ID, Title: "context window", Request: "first", ModelID: model.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.SubmitMessage(ctx, task.ID, "first"); err != nil {
		t.Fatal(err)
	}
	waitForTask(t, database, task.ID, domain.TaskWaitingUser)
	if _, err := service.SubmitMessage(ctx, task.ID, "second"); err != nil {
		t.Fatal(err)
	}
	waitForTask(t, database, task.ID, domain.TaskWaitingUser)

	turns, err := database.ListTurns(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(turns) != 3 {
		t.Fatalf("turns=%#v", turns)
	}
	var failedTurn, retriedTurn domain.Turn
	for _, turn := range turns {
		if turn.Status == domain.TurnFailed && turn.WaitingReason == waitingReasonContextWindow {
			failedTurn = turn
		}
		if turn.Attempt == 2 {
			retriedTurn = turn
		}
	}
	if failedTurn.ID == "" {
		t.Fatalf("context failure turn missing: %#v", turns)
	}
	if retriedTurn.Status != domain.TurnSucceeded || retriedTurn.Result != "recovered after reset" {
		t.Fatalf("context retry state=%#v", retriedTurn)
	}
	inputs := executor.inputs()
	if len(inputs) != 3 || inputs[0] != "" || inputs[1] != "session-one" || inputs[2] != "" {
		t.Fatalf("retry reused the over-limit session: inputs=%#v", inputs)
	}
	sessions, err := database.ListBackendSessionsForAgent(ctx, task.ID, "main")
	if err != nil {
		t.Fatal(err)
	}
	superseded := false
	for _, session := range sessions {
		if session.ProviderSession == "session-one" && session.Status == "superseded" {
			superseded = true
		}
	}
	if !superseded {
		t.Fatalf("over-limit session was not superseded: %#v", sessions)
	}
	page, err := database.ConversationPageForAgent(ctx, task.ID, "main", 0, 0, 200, nil)
	if err != nil {
		t.Fatal(err)
	}
	sawReset, sawRetry := false, false
	for _, item := range page.Items {
		if item.Kind == "backend_session_auto_reset" {
			sawReset = true
		}
		if item.Kind == "agent_retry" {
			sawRetry = true
		}
	}
	if !sawReset || !sawRetry {
		t.Fatalf("recovery notices missing: reset=%t retry=%t items=%#v", sawReset, sawRetry, page.Items)
	}
}

// twoBatchExecutor submits two batches inside the SAME main Turn. The
// collaboration API allows that, and the routed-agent card -- identified by the
// parent Turn -- has to end up naming every agent that was dispatched.
type twoBatchExecutor struct {
	service *Service
	mu      sync.Mutex
	done    bool
}

func (e *twoBatchExecutor) Execute(_ context.Context, request ExecutionRequest, emit func(ExecutionEvent)) (ExecutionResult, error) {
	if request.Turn.AgentID == "main" && request.Turn.Generation == 0 {
		e.mu.Lock()
		first := !e.done
		e.done = true
		e.mu.Unlock()
		if first {
			claims := agentapi.Claims{TaskID: request.Task.ID, AgentID: request.Turn.AgentID, TurnID: request.Turn.ID}
			_, _, _ = e.service.SubmitAgentCollaboration(context.Background(), claims, []AgentAction{
				{AgentID: "sub-001", Title: "First", Assignment: "first assignment", Required: true},
			}, "")
			// A second call in the same Turn, as a Main agent may legitimately make.
			_, _, _ = e.service.SubmitAgentCollaboration(context.Background(), claims, []AgentAction{
				{AgentID: "sub-002", Title: "Second", Assignment: "second assignment", Required: true},
			}, "")
		}
	}
	emit(ExecutionEvent{Type: "agent_message", Data: map[string]any{"text": "reply " + request.Turn.AgentID}})
	return ExecutionResult{Reply: "reply " + request.Turn.AgentID, ProviderSessionID: request.Turn.AgentID + "-session"}, nil
}

func TestSecondBatchInTheSameTurnStaysOnTheRoutedAgentCard(t *testing.T) {
	ctx := context.Background()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	secretStore, err := secrets.Open(filepath.Join(t.TempDir(), "secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	project := domain.Project{ID: "project-batch", Name: "Batch", CreatedAt: now, UpdatedAt: now}
	workspace := domain.Workspace{
		ID: "workspace-batch", ProjectID: project.ID, Name: "local", Locality: "local",
		Transport: "native", RootPath: t.TempDir(), Health: "ready", CreatedAt: now, UpdatedAt: now,
	}
	envGroup := domain.EnvGroup{
		ID: "env-batch", Name: "stub", ProviderID: "stub", Backend: "stub", Revision: 1,
		Environment: map[string]string{}, SecretRefs: map[string]string{}, CreatedAt: now, UpdatedAt: now,
	}
	model := domain.Model{
		ID: "model-batch", DisplayName: "Stub", ProviderID: "stub", Backend: "stub", WireModel: "stub",
		DefaultEnvGroupID: envGroup.ID, CreatedAt: now, UpdatedAt: now,
	}
	for _, operation := range []func() error{
		func() error { return database.CreateProject(ctx, project) },
		func() error { return database.CreateWorkspace(ctx, workspace) },
		func() error { return database.UpsertEnvGroup(ctx, envGroup) },
		func() error { return database.UpsertModel(ctx, model) },
	} {
		if err := operation(); err != nil {
			t.Fatal(err)
		}
	}
	executor := &twoBatchExecutor{}
	service := NewService(database, secretStore, executor)
	executor.service = service
	task, err := service.CreateTask(ctx, CreateTaskInput{
		ProjectID: project.ID, WorkspaceID: workspace.ID, Title: "two batches",
		Request: "delegate twice", ModelID: model.ID, CollaborationMode: "auto", MaxAgents: 3,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.SubmitMessage(ctx, task.ID, task.OriginalRequest); err != nil {
		t.Fatal(err)
	}
	waitForTask(t, database, task.ID, domain.TaskWaitingUser)
	round, err := database.LatestRound(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	turns, err := database.TurnsForRound(ctx, round.ID)
	if err != nil {
		t.Fatal(err)
	}
	mainTurns := 0
	for _, turn := range turns {
		if turn.AgentID == "main" {
			mainTurns++
		}
	}
	if mainTurns != 2 {
		t.Fatalf("two completed batches should produce one fallback Main Turn: %#v", turns)
	}

	page, err := database.ConversationPageForAgent(ctx, task.ID, "main", 0, 0, 200, []string{"update"})
	if err != nil {
		t.Fatal(err)
	}
	var cards []domain.ConversationItem
	for _, item := range page.Items {
		if item.Kind == "agent_batch_dispatched" {
			cards = append(cards, item)
		}
	}
	if len(cards) != 1 {
		t.Fatalf("expected one routed-agent card for the Turn, got %d", len(cards))
	}
	raw, _ := cards[0].Payload["agent_ids"].([]any)
	names := map[string]bool{}
	for _, value := range raw {
		names[fmt.Sprint(value)] = true
	}
	if !names["sub-001"] || !names["sub-002"] {
		t.Fatalf("the card does not name every dispatched agent: %#v", raw)
	}
	if summary := cards[0].Summary; !strings.Contains(summary, "2 个") {
		t.Fatalf("the card summary does not count both agents: %q", summary)
	}
}

func waitForTask(t *testing.T, database *store.Store, taskID string, expected domain.TaskStatus) {
	t.Helper()
	// Deployment validation runs the suite while the build and installer are
	// competing for CPU, so a correct async transition can take well over 3s.
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		task, err := database.Task(context.Background(), taskID)
		if err == nil && task.Status == expected {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	task, _ := database.Task(context.Background(), taskID)
	t.Fatalf("task did not reach %s: %#v", expected, task)
}

func waitForTurn(t *testing.T, database *store.Store, turnID string, expected domain.TurnStatus) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	var last domain.Turn
	for time.Now().Before(deadline) {
		turn, err := database.Turn(context.Background(), turnID)
		if err != nil {
			t.Fatalf("read turn %q while waiting for %s: %v", turnID, expected, err)
		}
		if turn.Status == expected {
			return
		}
		last = turn
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("turn %q did not reach %s: last status %q, error %q", turnID, expected, last.Status, last.Error)
}

func waitForRoundAgentTurn(
	t *testing.T,
	database *store.Store,
	roundID string,
	agentID string,
	expected domain.TurnStatus,
) domain.Turn {
	t.Helper()
	// Aligned with waitForTask: the suite runs while builds and installers
	// compete for CPU, so an async Turn transition can take well over 3s.
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		turns, err := database.TurnsForRound(context.Background(), roundID)
		if err == nil {
			for _, turn := range turns {
				if turn.AgentID == agentID && turn.Status == expected {
					return turn
				}
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	turns, _ := database.TurnsForRound(context.Background(), roundID)
	t.Fatalf("%s turn did not reach %s: %#v", agentID, expected, turns)
	return domain.Turn{}
}

func waitForRoundMainTurn(
	t *testing.T,
	database *store.Store,
	roundID string,
	generation int,
	expected domain.TurnStatus,
) domain.Turn {
	t.Helper()
	// Aligned with waitForTask. Callers must only wait for durable states:
	// a wake Turn that has an immediate result can pass through Running
	// between two polls, so waiting for Running is inherently racy.
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		turns, err := database.TurnsForRound(context.Background(), roundID)
		if err == nil {
			for _, turn := range turns {
				if turn.AgentID == "main" && turn.Generation == generation && turn.Status == expected {
					return turn
				}
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	turns, _ := database.TurnsForRound(context.Background(), roundID)
	t.Fatalf("Main generation %d did not reach %s: %#v", generation, expected, turns)
	return domain.Turn{}
}

// waitForCollaborationTimer observes the armed fallback wake directly so a test
// can add another result before the coalescing window elapses.
func waitForCollaborationTimer(t *testing.T, service *Service, parentTurnID string) *time.Timer {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		service.collaborationMu.Lock()
		timer := service.collaborationTimers[parentTurnID]
		service.collaborationMu.Unlock()
		if timer != nil {
			return timer
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("collaboration wake timer was not armed for parent turn %s", parentTurnID)
	return nil
}

// waitForCollaborationResults waits for durable result recording, not Turn
// status: afterTurnTerminal records the collaboration result only after the
// child Turn is already terminal, so a terminal Turn does not imply the result
// row is visible yet.
func waitForCollaborationResults(
	t *testing.T,
	database *store.Store,
	batchID string,
	want int,
) domain.CollaborationProgress {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		progress, err := database.CollaborationProgress(context.Background(), batchID, 0)
		if err == nil && len(progress.Results) >= want {
			return progress
		}
		time.Sleep(10 * time.Millisecond)
	}
	progress, err := database.CollaborationProgress(context.Background(), batchID, 0)
	t.Fatalf("collaboration %s recorded %d/%d results: %#v err=%v", batchID, len(progress.Results), want, progress, err)
	return domain.CollaborationProgress{}
}

func waitForNoPendingHandoff(t *testing.T, database *store.Store, taskID, agentID string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := database.PendingAgentSessionHandoff(context.Background(), taskID, agentID); errors.Is(err, sql.ErrNoRows) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	handoff, err := database.PendingAgentSessionHandoff(context.Background(), taskID, agentID)
	t.Fatalf("pending handoff was not consumed: %#v %v", handoff, err)
}
