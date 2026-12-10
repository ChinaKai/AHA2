package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/backend"
	"github.com/ChinaKai/AHA2/internal/domain"
)

type failoverExecutor struct {
	mu       sync.Mutex
	calls    []string
	failures map[string]error
}

func (executor *failoverExecutor) Execute(_ context.Context, request ExecutionRequest, emit func(ExecutionEvent)) (ExecutionResult, error) {
	emit(ExecutionEvent{Type: "agent_progress", Data: map[string]any{"phase": "testing"}})
	executor.mu.Lock()
	executor.calls = append(executor.calls, request.Model.ID)
	failure := executor.failures[request.Model.ID]
	executor.mu.Unlock()
	if failure != nil {
		return ExecutionResult{}, failure
	}
	return ExecutionResult{Reply: "reply from " + request.Model.ID, ProviderSessionID: "session-" + request.Model.ID}, nil
}

func (executor *failoverExecutor) modelCalls() []string {
	executor.mu.Lock()
	defer executor.mu.Unlock()
	return append([]string(nil), executor.calls...)
}

func (f *petTaskFixture) addProviderModel(t *testing.T, id string) domain.Model {
	t.Helper()
	model := domain.Model{
		ID: id, DisplayName: id, ProviderID: f.provider.ID, Source: domain.ModelSourceProvider,
		Backend: "codex", WireModel: id, WireAPI: "chat", DefaultEnvGroupID: f.modelEnv.ID,
		CreatedAt: f.createdAt, UpdatedAt: f.createdAt,
	}
	if err := f.database.UpsertModel(f.ctx, model); err != nil {
		t.Fatal(err)
	}
	return model
}

func (f *petTaskFixture) setPetPrimaryAndFallbacks(t *testing.T, primary string, fallbacks ...domain.FallbackModel) {
	t.Helper()
	if err := f.database.UpdateOwnerAssistantModel(f.ctx, ownerAssistantID, primary, f.createdAt); err != nil {
		t.Fatal(err)
	}
	if err := f.database.UpdateOwnerPetFallbackModels(f.ctx, ownerAssistantID, fallbacks, f.createdAt); err != nil {
		t.Fatal(err)
	}
}

func waitForExecutorCalls(t *testing.T, executor *failoverExecutor, want int) []string {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if calls := executor.modelCalls(); len(calls) >= want {
			return calls
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("executor calls=%v, want at least %d", executor.modelCalls(), want)
	return nil
}

func latestMainTurn(t *testing.T, fixture *petTaskFixture, taskID string) domain.Turn {
	t.Helper()
	turns, err := fixture.database.ListTurns(fixture.ctx, taskID)
	if err != nil {
		t.Fatal(err)
	}
	for index := len(turns) - 1; index >= 0; index-- {
		if turns[index].AgentID == "main" {
			return turns[index]
		}
	}
	t.Fatal("no main turn")
	return domain.Turn{}
}

func waitForMainTurnTerminal(t *testing.T, fixture *petTaskFixture, taskID string) domain.Turn {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		turn := latestMainTurn(t, fixture, taskID)
		if turn.Status.Terminal() {
			return turn
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("main turn did not settle: %#v", latestMainTurn(t, fixture, taskID))
	return domain.Turn{}
}

func failoverConversationKinds(t *testing.T, fixture *petTaskFixture, taskID string) []string {
	t.Helper()
	page, err := fixture.database.ConversationPageForAgent(fixture.ctx, taskID, "main", 0, 0, 300, nil)
	if err != nil {
		t.Fatal(err)
	}
	kinds := make([]string, 0, len(page.Items))
	for _, item := range page.Items {
		kinds = append(kinds, item.Kind)
	}
	sortStrings(kinds)
	return kinds
}

func sortStrings(values []string) {
	for left := 0; left < len(values); left++ {
		for right := left + 1; right < len(values); right++ {
			if values[right] < values[left] {
				values[left], values[right] = values[right], values[left]
			}
		}
	}
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func TestPetTurnFailsOverToNextModelOnAuthError(t *testing.T) {
	executor := &failoverExecutor{failures: map[string]error{
		"model-pet-task": fmt.Errorf("API error: status code 401 Unauthorized"),
	}}
	fixture := newPetTaskFixtureWithExecutor(t, executor)
	fallback := fixture.addProviderModel(t, "model-pet-fallback-1")
	fixture.setPetPrimaryAndFallbacks(t, fixture.model.ID, domain.FallbackModel{ModelSource: domain.ModelSourceProvider, ModelID: fallback.ID})
	fixture.createPetDraft(t, "宠物需求")
	if _, err := fixture.service.StartTask(fixture.ctx, petTaskID); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.service.SubmitMessage(fixture.ctx, petTaskID, "主人第一条消息"); err != nil {
		t.Fatal(err)
	}
	calls := waitForExecutorCalls(t, executor, 2)
	if len(calls) != 2 || calls[0] != fixture.model.ID || calls[1] != fallback.ID {
		t.Fatalf("executor calls=%v", calls)
	}
	turn := waitForMainTurnTerminal(t, fixture, petTaskID)
	if turn.Status != domain.TurnSucceeded {
		t.Fatalf("latest turn=%#v", turn)
	}
	snapshot, err := fixture.database.RuntimeSnapshot(fixture.ctx, turn.RuntimeConfigSnapshotID)
	if err != nil || snapshot.ModelID != fallback.ID {
		t.Fatalf("fallback snapshot=%#v err=%v", snapshot, err)
	}
	if kinds := failoverConversationKinds(t, fixture, petTaskID); !containsString(kinds, "model_failover") {
		t.Fatalf("conversation kinds=%v", kinds)
	}
}

func TestPetTurnUsesThirdModelWhenFirstTwoFail(t *testing.T) {
	executor := &failoverExecutor{failures: map[string]error{
		"model-pet-task":       errors.New("429 rate_limit_exceeded"),
		"model-pet-fallback-1": errors.New("usage_limit_reached"),
	}}
	fixture := newPetTaskFixtureWithExecutor(t, executor)
	first := fixture.addProviderModel(t, "model-pet-fallback-1")
	second := fixture.addProviderModel(t, "model-pet-fallback-2")
	fixture.setPetPrimaryAndFallbacks(t, fixture.model.ID,
		domain.FallbackModel{ModelSource: domain.ModelSourceProvider, ModelID: first.ID},
		domain.FallbackModel{ModelSource: domain.ModelSourceProvider, ModelID: second.ID},
	)
	fixture.createPetDraft(t, "宠物需求")
	if _, err := fixture.service.StartTask(fixture.ctx, petTaskID); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.service.SubmitMessage(fixture.ctx, petTaskID, "主人第一条消息"); err != nil {
		t.Fatal(err)
	}
	calls := waitForExecutorCalls(t, executor, 3)
	if len(calls) != 3 || calls[2] != second.ID {
		t.Fatalf("executor calls=%v", calls)
	}
	turn := waitForMainTurnTerminal(t, fixture, petTaskID)
	if turn.Status != domain.TurnSucceeded {
		t.Fatalf("latest turn=%#v", turn)
	}
}

func TestPetTurnSkipsDuplicateFallbackAndStopsWithSummary(t *testing.T) {
	executor := &failoverExecutor{failures: map[string]error{
		"model-pet-task":       errors.New("status code 401"),
		"model-pet-fallback-1": errors.New("status code 429"),
	}}
	fixture := newPetTaskFixtureWithExecutor(t, executor)
	fallback := fixture.addProviderModel(t, "model-pet-fallback-1")
	// Write the duplicate directly: the settings validator deduplicates, but a
	// legacy row may still contain one and the runtime must skip it.
	fixture.setPetPrimaryAndFallbacks(t, fixture.model.ID,
		domain.FallbackModel{ModelSource: domain.ModelSourceProvider, ModelID: fixture.model.ID},
		domain.FallbackModel{ModelSource: domain.ModelSourceProvider, ModelID: "deleted-fallback-model"},
		domain.FallbackModel{ModelSource: domain.ModelSourceProvider, ModelID: fallback.ID},
	)
	fixture.createPetDraft(t, "宠物需求")
	if _, err := fixture.service.StartTask(fixture.ctx, petTaskID); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.service.SubmitMessage(fixture.ctx, petTaskID, "主人第一条消息"); err != nil {
		t.Fatal(err)
	}
	calls := waitForExecutorCalls(t, executor, 2)
	if len(calls) != 2 || calls[1] != fallback.ID {
		t.Fatalf("executor calls=%v", calls)
	}
	turn := waitForMainTurnTerminal(t, fixture, petTaskID)
	if turn.Status == domain.TurnSucceeded {
		t.Fatalf("all-failed chain succeeded: %#v", turn)
	}
	if !strings.Contains(turn.Error, "主模型和备用模型均不可用") {
		t.Fatalf("missing summary error: %#v", turn)
	}
}

func TestPetTurnDoesNotFailoverOnOrdinaryError(t *testing.T) {
	executor := &failoverExecutor{failures: map[string]error{
		"model-pet-task": errors.New("tool execution failed: compile error"),
	}}
	fixture := newPetTaskFixtureWithExecutor(t, executor)
	fallback := fixture.addProviderModel(t, "model-pet-fallback-1")
	fixture.setPetPrimaryAndFallbacks(t, fixture.model.ID, domain.FallbackModel{ModelSource: domain.ModelSourceProvider, ModelID: fallback.ID})
	fixture.createPetDraft(t, "宠物需求")
	if _, err := fixture.service.StartTask(fixture.ctx, petTaskID); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.service.SubmitMessage(fixture.ctx, petTaskID, "主人第一条消息"); err != nil {
		t.Fatal(err)
	}
	turn := waitForMainTurnTerminal(t, fixture, petTaskID)
	time.Sleep(100 * time.Millisecond)
	if calls := executor.modelCalls(); len(calls) != 1 {
		t.Fatalf("ordinary error triggered fallback: %v", calls)
	}
	if turn.Status != domain.TurnFailed {
		t.Fatalf("ordinary error status=%s", turn.Status)
	}
}

func TestPetNewRoundStartsFromPrimaryAgain(t *testing.T) {
	executor := &failoverExecutor{failures: map[string]error{
		"model-pet-task": errors.New("authentication_error"),
	}}
	fixture := newPetTaskFixtureWithExecutor(t, executor)
	fallback := fixture.addProviderModel(t, "model-pet-fallback-1")
	fixture.setPetPrimaryAndFallbacks(t, fixture.model.ID, domain.FallbackModel{ModelSource: domain.ModelSourceProvider, ModelID: fallback.ID})
	fixture.createPetDraft(t, "宠物需求")
	if _, err := fixture.service.StartTask(fixture.ctx, petTaskID); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.service.SubmitMessage(fixture.ctx, petTaskID, "主人第一条消息"); err != nil {
		t.Fatal(err)
	}
	waitForExecutorCalls(t, executor, 2)
	waitForMainTurnTerminal(t, fixture, petTaskID)

	// The next Round must try the primary again, then fall back once more.
	if _, err := fixture.service.SubmitMessage(fixture.ctx, petTaskID, "主人第二条消息"); err != nil {
		t.Fatal(err)
	}
	calls := waitForExecutorCalls(t, executor, 4)
	if len(calls) != 4 || calls[2] != fixture.model.ID || calls[3] != fallback.ID {
		t.Fatalf("second round calls=%v", calls)
	}
}

func TestChannelTurnReadsLatestFallbackChain(t *testing.T) {
	executor := &failoverExecutor{failures: map[string]error{
		"model-pet-task": errors.New("status code 401 Unauthorized"),
	}}
	fixture := newPetTaskFixtureWithExecutor(t, executor)
	now := time.Now().UTC()
	owner := domain.Owner{ID: "owner-channel-failover", Username: "owner-channel-failover", CreatedAt: now}
	if err := fixture.database.CreateOwner(fixture.ctx, owner); err != nil {
		t.Fatal(err)
	}
	project := domain.Project{
		ID: "project-channel-failover", Name: "Channel", DefaultWorkspaceID: "workspace-channel-failover",
		KnowledgePolicy: "enabled", CreatedAt: now, UpdatedAt: now,
	}
	workspace := domain.Workspace{
		ID: project.DefaultWorkspaceID, ProjectID: project.ID, Name: "Channel",
		Locality: "local", Transport: "native", RootPath: t.TempDir(), Health: "ready", CreatedAt: now, UpdatedAt: now,
	}
	if err := fixture.database.CreateProject(fixture.ctx, project); err != nil {
		t.Fatal(err)
	}
	if err := fixture.database.CreateWorkspace(fixture.ctx, workspace); err != nil {
		t.Fatal(err)
	}
	task, err := fixture.service.CreateTask(fixture.ctx, CreateTaskInput{
		ProjectID: project.ID, WorkspaceID: workspace.ID, Title: "Channel host", Request: "Channel host",
		Isolation: "inplace", Backend: fixture.model.Backend, ModelSource: fixture.model.Source,
		ModelID: fixture.model.ID, WireModel: fixture.model.WireModel,
		Filesystem: "read-only", Approval: "never", CollaborationMode: "single", MaxAgents: 1,
		KnowledgePolicy: "inherit", StartMode: "manual",
	})
	if err != nil {
		t.Fatal(err)
	}
	plugin := domain.ChannelPlugin{
		ID: "plugin-channel-failover", ProviderKey: "feishu", DisplayName: "Feishu", ManifestVersion: 1,
		PackageVersion: "1", ProtocolMin: 1, ProtocolMax: 1, InstallState: "installed",
		Enabled: true, Revision: 1, DiscoveredAt: now, UpdatedAt: now,
	}
	if err := fixture.database.UpsertChannelPlugin(fixture.ctx, plugin); err != nil {
		t.Fatal(err)
	}
	oldFallback := fixture.addProviderModel(t, "model-channel-old")
	newFallback := fixture.addProviderModel(t, "model-channel-new")
	instance := domain.ChannelInstance{
		ID: "channel-instance-failover", PluginID: plugin.ID, OwnerID: owner.ID, RuntimeDeviceID: "device",
		Name: "failover", Status: "ready", Revision: 1, HostProjectID: project.ID, HostWorkspaceID: workspace.ID,
		OwnerBound: true, CredentialConfigured: true,
		Config: map[string]any{"runtime_default": map[string]any{
			"model_source": "provider", "model_id": fixture.model.ID,
			"fallback_models": []any{map[string]any{"model_source": "provider", "model_id": oldFallback.ID}},
		}},
		CreatedAt: now, UpdatedAt: now,
	}
	if err := fixture.database.CreateChannelInstance(fixture.ctx, instance, nil); err != nil {
		t.Fatal(err)
	}
	// The Task exists before the owner edits the chain: the next Turn must read
	// the latest stored fallback list, not the one captured at creation.
	instance.Config = map[string]any{"runtime_default": map[string]any{
		"model_source": "provider", "model_id": fixture.model.ID,
		"fallback_models": []any{map[string]any{"model_source": "provider", "model_id": newFallback.ID}},
	}}
	if _, err := fixture.database.UpdateChannelInstance(fixture.ctx, instance, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.service.StartTask(fixture.ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.service.SubmitMessage(fixture.ctx, task.ID, "群里来了一条消息"); err != nil {
		t.Fatal(err)
	}
	calls := waitForExecutorCalls(t, executor, 2)
	if len(calls) != 2 || calls[0] != fixture.model.ID || calls[1] != newFallback.ID {
		t.Fatalf("channel executor calls=%v", calls)
	}
	turn := waitForMainTurnTerminal(t, fixture, task.ID)
	if turn.Status != domain.TurnSucceeded {
		t.Fatalf("channel turn=%#v", turn)
	}
	// The next message starts from the configured primary again even though the
	// Task was created with (or ran on) a fallback.
	firstRoundCalls := len(calls)
	if _, err := fixture.service.SubmitMessage(fixture.ctx, task.ID, "群里又来了一条消息"); err != nil {
		t.Fatal(err)
	}
	calls = waitForExecutorCalls(t, executor, firstRoundCalls+2)
	if len(calls) != firstRoundCalls+2 || calls[firstRoundCalls] != fixture.model.ID || calls[firstRoundCalls+1] != newFallback.ID {
		t.Fatalf("second channel round calls=%v", calls)
	}
}

func TestIsAuthOrRateLimitFailoverErrorExclusions(t *testing.T) {
	excluded := []error{
		context.Canceled,
		context.DeadlineExceeded,
		fmt.Errorf("wrapped: %w", context.Canceled),
		fmt.Errorf("provider: %w", backend.ErrContextWindowExceeded),
		errors.New("workspace process exited with code 2"),
		errors.New("tool call failed: no such file"),
	}
	for _, err := range excluded {
		if backend.IsAuthOrRateLimitFailoverError(err) {
			t.Fatalf("%v classified as failover", err)
		}
	}
	included := []error{
		errors.New("API error: status code 401"),
		errors.New("403 forbidden"),
		errors.New("429 Too Many Requests"),
		errors.New("usage_limit_reached"),
		errors.New("invalid_api_key"),
		errors.New("authentication_error"),
		errors.New("not logged in"),
		errors.New("insufficient_quota: quota exceeded"),
		errors.New("529 overloaded"),
		fmt.Errorf("wrapped: %w", backend.ErrClaudeBilling),
		backend.ErrWorkspaceLoginUnavailable,
	}
	for _, err := range included {
		if !backend.IsAuthOrRateLimitFailoverError(err) {
			t.Fatalf("%v not classified as failover", err)
		}
	}
}
