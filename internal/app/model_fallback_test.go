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
	mu        sync.Mutex
	calls     []string
	snapshots []domain.RuntimeConfigSnapshot
	failures  map[string]error
}

func (executor *failoverExecutor) Execute(_ context.Context, request ExecutionRequest, emit func(ExecutionEvent)) (ExecutionResult, error) {
	emit(ExecutionEvent{Type: "agent_progress", Data: map[string]any{"phase": "testing"}})
	executor.mu.Lock()
	executor.calls = append(executor.calls, request.Model.ID)
	executor.snapshots = append(executor.snapshots, request.Snapshot)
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

func (executor *failoverExecutor) requestSnapshots() []domain.RuntimeConfigSnapshot {
	executor.mu.Lock()
	defer executor.mu.Unlock()
	return append([]domain.RuntimeConfigSnapshot(nil), executor.snapshots...)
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

func (f *petTaskFixture) createChannelHostTask(t *testing.T, primary domain.Model, runtimeDefault map[string]any) (domain.Task, domain.ChannelInstance) {
	t.Helper()
	now := time.Now().UTC()
	owner := domain.Owner{ID: "owner-channel-failover", Username: "owner-channel-failover", CreatedAt: now}
	if err := f.database.CreateOwner(f.ctx, owner); err != nil {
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
	if err := f.database.CreateProject(f.ctx, project); err != nil {
		t.Fatal(err)
	}
	if err := f.database.CreateWorkspace(f.ctx, workspace); err != nil {
		t.Fatal(err)
	}
	task, err := f.service.CreateTask(f.ctx, CreateTaskInput{
		ProjectID: project.ID, WorkspaceID: workspace.ID, Title: "Channel host", Request: "Channel host",
		Isolation: "inplace", Backend: primary.Backend, ModelSource: primary.Source,
		ModelID: primary.ID, WireModel: primary.WireModel,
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
	if err := f.database.UpsertChannelPlugin(f.ctx, plugin); err != nil {
		t.Fatal(err)
	}
	instance := domain.ChannelInstance{
		ID: "channel-instance-failover", PluginID: plugin.ID, OwnerID: owner.ID, RuntimeDeviceID: "device",
		Name: "failover", Status: "ready", Revision: 1, HostProjectID: project.ID, HostWorkspaceID: workspace.ID,
		OwnerBound: true, CredentialConfigured: true,
		Config:    map[string]any{"runtime_default": runtimeDefault},
		CreatedAt: now, UpdatedAt: now,
	}
	if err := f.database.CreateChannelInstance(f.ctx, instance, nil); err != nil {
		t.Fatal(err)
	}
	return task, instance
}

type modelCallRecorder interface {
	modelCalls() []string
}

func waitForExecutorCalls(t *testing.T, executor modelCallRecorder, want int) []string {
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

func waitForRoundTerminal(t *testing.T, fixture *petTaskFixture, roundID string) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		round, err := fixture.database.Round(fixture.ctx, roundID)
		if err == nil && round.Status.Terminal() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("round %s did not settle", roundID)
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

func TestPetTurnFailoverToNextModelOnAuthError(t *testing.T) {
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

func TestPetTurnFailoverUsesThirdModelWhenFirstTwoFail(t *testing.T) {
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

func TestPetNewRoundStaysOnFallback(t *testing.T) {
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
	firstTurn, err := fixture.service.SubmitMessage(fixture.ctx, petTaskID, "主人第一条消息")
	if err != nil {
		t.Fatal(err)
	}
	waitForExecutorCalls(t, executor, 2)
	waitForMainTurnTerminal(t, fixture, petTaskID)
	// Wait for the Round to settle before opening the next one; the failover
	// Turn and the Round settlement are separate asynchronous steps.
	waitForRoundTerminal(t, fixture, firstTurn.RoundID)

	// The next Round stays on the fallback that worked: no request goes to
	// the primary that just failed.
	second, err := fixture.service.SubmitMessage(fixture.ctx, petTaskID, "主人第二条消息")
	if err != nil {
		t.Fatal(err)
	}
	waitForRoundTerminal(t, fixture, second.RoundID)
	calls := waitForExecutorCalls(t, executor, 3)
	if len(calls) != 3 || calls[2] != fallback.ID {
		t.Fatalf("second round calls=%v", calls)
	}
}

func TestChannelTurnReadsLatestFallbackChain(t *testing.T) {
	executor := &failoverExecutor{failures: map[string]error{
		"model-pet-task": errors.New("status code 401 Unauthorized"),
	}}
	fixture := newPetTaskFixtureWithExecutor(t, executor)
	oldFallback := fixture.addProviderModel(t, "model-channel-old")
	newFallback := fixture.addProviderModel(t, "model-channel-new")
	task, instance := fixture.createChannelHostTask(t, fixture.model, map[string]any{
		"model_source": "provider", "model_id": fixture.model.ID,
		"fallback_models": []any{map[string]any{"model_source": "provider", "model_id": oldFallback.ID}},
	})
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
	firstTurn, err := fixture.service.SubmitMessage(fixture.ctx, task.ID, "群里来了一条消息")
	if err != nil {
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
	waitForRoundTerminal(t, fixture, firstTurn.RoundID)
	// The next message stays on the fallback the Round switched to.
	firstRoundCalls := len(calls)
	second, err := fixture.service.SubmitMessage(fixture.ctx, task.ID, "群里又来了一条消息")
	if err != nil {
		t.Fatal(err)
	}
	waitForRoundTerminal(t, fixture, second.RoundID)
	calls = waitForExecutorCalls(t, executor, firstRoundCalls+1)
	if len(calls) != firstRoundCalls+1 || calls[firstRoundCalls] != newFallback.ID {
		t.Fatalf("second channel round calls=%v", calls)
	}
}

func TestIsAuthOrRateLimitFailoverErrorExclusions(t *testing.T) {
	excluded := []error{
		context.Canceled,
		context.DeadlineExceeded,
		fmt.Errorf("wrapped: %w", context.Canceled),
		fmt.Errorf("429 rate limit: 401 unauthorized: %w", context.Canceled),
		fmt.Errorf("provider: %w", backend.ErrContextWindowExceeded),
		fmt.Errorf("429 rate limit: %w", backend.ErrContextWindowExceeded),
		fmt.Errorf("usage_limit_reached: %w", context.DeadlineExceeded),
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

func TestChannelAutomaticPrimaryDoesNotSwitchToFallback(t *testing.T) {
	executor := &failoverExecutor{failures: map[string]error{}}
	fixture := newPetTaskFixtureWithExecutor(t, executor)
	fallback := fixture.addProviderModel(t, "model-channel-auto-fallback")
	runtimeDefault := map[string]any{
		"model_source": "provider", "model_id": "",
		"fallback_models": []any{map[string]any{"model_source": "provider", "model_id": fallback.ID}},
	}
	task, _ := fixture.createChannelHostTask(t, fixture.model, runtimeDefault)
	plan := fixture.service.failoverPlanFor(fixture.ctx, task)
	if plan.HasPrimary || len(plan.Fallbacks) != 1 || plan.Primary.ModelID != "" {
		t.Fatalf("automatic primary plan=%#v", plan)
	}
	if _, err := fixture.service.StartTask(fixture.ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	first, err := fixture.service.SubmitMessage(fixture.ctx, task.ID, "第一条")
	if err != nil {
		t.Fatal(err)
	}
	waitForExecutorCalls(t, executor, 1)
	waitForRoundTerminal(t, fixture, first.RoundID)
	second, err := fixture.service.SubmitMessage(fixture.ctx, task.ID, "第二条")
	if err != nil {
		t.Fatal(err)
	}
	waitForExecutorCalls(t, executor, 2)
	waitForRoundTerminal(t, fixture, second.RoundID)
	calls := executor.modelCalls()
	if len(calls) != 2 || calls[0] != fixture.model.ID || calls[1] != fixture.model.ID {
		t.Fatalf("automatic primary switched models: %v", calls)
	}
}

func TestChannelOwnerManualModelSwitchNeverFallback(t *testing.T) {
	executor := &failoverExecutor{failures: map[string]error{}}
	fixture := newPetTaskFixtureWithExecutor(t, executor)
	fallback := fixture.addProviderModel(t, "model-channel-manual-fallback")
	manual := fixture.addProviderModel(t, "model-channel-manual-choice")
	task, _ := fixture.createChannelHostTask(t, fixture.model, map[string]any{
		"model_source": "provider", "model_id": fixture.model.ID,
		"fallback_models": []any{map[string]any{"model_source": "provider", "model_id": fallback.ID}},
	})
	if _, err := fixture.service.StartTask(fixture.ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.service.UpdateAgentConfig(fixture.ctx, task.ID, "main", UpdateAgentConfigInput{ModelID: manual.ID}); err != nil {
		t.Fatal(err)
	}
	first, err := fixture.service.SubmitMessage(fixture.ctx, task.ID, "第一条")
	if err != nil {
		t.Fatal(err)
	}
	waitForExecutorCalls(t, executor, 1)
	waitForRoundTerminal(t, fixture, first.RoundID)
	second, err := fixture.service.SubmitMessage(fixture.ctx, task.ID, "第二条")
	if err != nil {
		t.Fatal(err)
	}
	waitForExecutorCalls(t, executor, 2)
	waitForRoundTerminal(t, fixture, second.RoundID)
	calls := executor.modelCalls()
	if len(calls) != 2 || calls[0] != manual.ID || calls[1] != manual.ID {
		t.Fatalf("owner model switch was overwritten: %v", calls)
	}
}

func TestChannelPreparationFallbackStaysAndReturnsToPrimaryWithConfigFields(t *testing.T) {
	executor := &failoverExecutor{failures: map[string]error{}}
	fixture := newPetTaskFixtureWithExecutor(t, executor)
	fallback := fixture.addProviderModel(t, "model-channel-prep-fallback")
	task, _ := fixture.createChannelHostTask(t, fixture.model, map[string]any{
		"model_source": "provider", "model_id": fixture.model.ID,
		"reasoning_effort": "xhigh", "proxy_enabled": true,
		"fallback_models": []any{map[string]any{"model_source": "provider", "model_id": fallback.ID}},
	})
	agent, err := fixture.database.TaskAgent(fixture.ctx, task.ID, "main")
	if err != nil {
		t.Fatal(err)
	}
	base, err := fixture.database.RuntimeSnapshot(fixture.ctx, agent.RuntimeConfigSnapshotID)
	if err != nil {
		t.Fatal(err)
	}
	fallbackSnapshot, err := fixture.service.buildRuntimeSnapshot(fixture.ctx, task, base,
		domain.FallbackModel{ModelSource: domain.ModelSourceProvider, ModelID: fallback.ID},
		runtimeSnapshotBuildOptions{MarkFallback: true, InheritBaseEffort: true})
	if err != nil {
		t.Fatal(err)
	}
	agent.RuntimeConfigSnapshotID = fallbackSnapshot.ID
	agent.UpdatedAt = time.Now().UTC()
	if _, err := fixture.database.UpsertTaskAgent(fixture.ctx, agent); err != nil {
		t.Fatal(err)
	}
	if err := fixture.database.UpdateTaskRuntimeSnapshot(fixture.ctx, task.ID, fallbackSnapshot.ID, time.Now().UTC().Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.service.StartTask(fixture.ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	first, err := fixture.service.SubmitMessage(fixture.ctx, task.ID, "第一条")
	if err != nil {
		t.Fatal(err)
	}
	waitForExecutorCalls(t, executor, 1)
	waitForRoundTerminal(t, fixture, first.RoundID)
	second, err := fixture.service.SubmitMessage(fixture.ctx, task.ID, "第二条")
	if err != nil {
		t.Fatal(err)
	}
	waitForExecutorCalls(t, executor, 2)
	waitForRoundTerminal(t, fixture, second.RoundID)
	// A Task created on a fallback stays there: no Round switches back on
	// its own.
	calls := executor.modelCalls()
	if len(calls) != 2 || calls[0] != fallback.ID || calls[1] != fallback.ID {
		t.Fatalf("preparation fallback did not stay sticky: %v", calls)
	}
	// Going back to the primary keeps runtime_default's effort and proxy.
	if _, err := fixture.service.ReturnTaskToPrimaryModel(fixture.ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	third, err := fixture.service.SubmitMessage(fixture.ctx, task.ID, "第三条")
	if err != nil {
		t.Fatal(err)
	}
	waitForExecutorCalls(t, executor, 3)
	waitForRoundTerminal(t, fixture, third.RoundID)
	snapshots := executor.requestSnapshots()
	if len(snapshots) != 3 || snapshots[2].ModelID != fixture.model.ID {
		t.Fatalf("snapshots=%#v", snapshots)
	}
	recovered := snapshots[2]
	if recovered.Fallback || recovered.ReasoningEffort != "xhigh" || !recovered.ProxyEnabled {
		t.Fatalf("primary return lost runtime_default fields: %#v", recovered)
	}
}

type gatedFailoverExecutor struct {
	mu        sync.Mutex
	failModel string
	calls     []string
	started   chan struct{}
	release   chan struct{}
	startOnce sync.Once
}

func (executor *gatedFailoverExecutor) Execute(ctx context.Context, request ExecutionRequest, emit func(ExecutionEvent)) (ExecutionResult, error) {
	emit(ExecutionEvent{Type: "agent_progress", Data: map[string]any{"phase": "testing"}})
	executor.mu.Lock()
	executor.calls = append(executor.calls, request.Model.ID)
	executor.mu.Unlock()
	if request.Model.ID != executor.failModel {
		return ExecutionResult{Reply: "ok", ProviderSessionID: "session-" + request.Model.ID}, nil
	}
	executor.startOnce.Do(func() { close(executor.started) })
	select {
	case <-executor.release:
	case <-ctx.Done():
		return ExecutionResult{}, ctx.Err()
	}
	return ExecutionResult{}, errors.New("API error: status code 401")
}

func (executor *gatedFailoverExecutor) modelCalls() []string {
	executor.mu.Lock()
	defer executor.mu.Unlock()
	return append([]string(nil), executor.calls...)
}

func TestSameRoundLaterTurnStillReachesSuccessfulFallback(t *testing.T) {
	executor := &gatedFailoverExecutor{
		failModel: "model-pet-task",
		started:   make(chan struct{}),
		release:   make(chan struct{}),
	}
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
	select {
	case <-executor.started:
	case <-time.After(15 * time.Second):
		t.Fatal("first turn never reached the executor")
	}
	turns, err := fixture.database.ListTurns(fixture.ctx, petTaskID)
	if err != nil || len(turns) == 0 {
		t.Fatalf("turns=%#v err=%v", turns, err)
	}
	current := turns[len(turns)-1]
	primarySnapshot, err := fixture.database.RuntimeSnapshot(fixture.ctx, current.RuntimeConfigSnapshotID)
	if err != nil {
		t.Fatal(err)
	}
	fallbackSnapshot, err := fixture.service.buildRuntimeSnapshot(fixture.ctx,
		domain.Task{ID: petTaskID, WorkspaceID: petWorkspaceID}, primarySnapshot,
		domain.FallbackModel{ModelSource: domain.ModelSourceProvider, ModelID: fallback.ID},
		runtimeSnapshotBuildOptions{MarkFallback: true, InheritBaseEffort: true})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	// Seed the Round with a failed primary attempt and an earlier successful
	// fallback attempt. A later Turn in the same Round must still be allowed to
	// reuse the fallback even though it succeeded before.
	for _, seeded := range []domain.Turn{
		{ID: "turn-seeded-failed", TaskID: petTaskID, RoundID: current.RoundID, AgentID: "main",
			Sequence: current.Sequence + 10, InputMessageID: current.InputMessageID, Status: domain.TurnFailed,
			Error: "API error: status code 401", RuntimeConfigSnapshotID: primarySnapshot.ID,
			Attempt: 1, QueuedAt: now, FinishedAt: now},
		{ID: "turn-seeded-fallback", TaskID: petTaskID, RoundID: current.RoundID, AgentID: "main",
			Sequence: current.Sequence + 11, InputMessageID: current.InputMessageID, Status: domain.TurnSucceeded,
			Result: "fallback ok", RuntimeConfigSnapshotID: fallbackSnapshot.ID,
			Attempt: 1, QueuedAt: now, FinishedAt: now},
	} {
		if err := fixture.database.CreateTurn(fixture.ctx, seeded); err != nil {
			t.Fatal(err)
		}
	}
	close(executor.release)
	calls := waitForExecutorCalls(t, executor, 2)
	if len(calls) != 2 || calls[0] != fixture.model.ID || calls[1] != fallback.ID {
		t.Fatalf("same-round fallback was not reused: %v", calls)
	}
}
