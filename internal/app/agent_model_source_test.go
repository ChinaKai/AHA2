package app

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/backend"
	"github.com/ChinaKai/AHA2/internal/codexaccount"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/secrets"
	"github.com/ChinaKai/AHA2/internal/store"
)

type workspaceLoginTestExecutor func(context.Context, ExecutionRequest) (ExecutionResult, error)

func (execute workspaceLoginTestExecutor) Execute(ctx context.Context, request ExecutionRequest, _ func(ExecutionEvent)) (ExecutionResult, error) {
	return execute(ctx, request)
}

func awaitAccountExecution(t *testing.T, captured <-chan ExecutionRequest) ExecutionRequest {
	t.Helper()
	select {
	case request := <-captured:
		return request
	case <-time.After(15 * time.Second):
		t.Fatal("Turn never reached the executor")
		return ExecutionRequest{}
	}
}

func TestWorkspaceAccountTurnDoesNotFallBack(t *testing.T) {
	fixture := newAgentSourceFixture(t)
	ctx := fixture.ctx
	captured := make(chan ExecutionRequest, 2)
	fixture.service.executor = workspaceLoginTestExecutor(func(_ context.Context, request ExecutionRequest) (ExecutionResult, error) {
		captured <- request
		return ExecutionResult{}, backend.ErrWorkspaceLoginUnavailable
	})
	workspaceLogin, err := fixture.service.ApplyAgentConfig(ctx, fixture.task.ID, "main", UpdateAgentConfigInput{
		ModelSource: domain.ModelSourceOfficial, AccountMode: domain.AccountModeWorkspace,
	})
	if err != nil {
		t.Fatal(err)
	}
	if workspaceLogin.Agent.AccountMode != domain.AccountModeWorkspace || workspaceLogin.Agent.CodexAccountID != "" ||
		workspaceLogin.Agent.ModelSource != domain.ModelSourceOfficial || workspaceLogin.Agent.WireModel != domain.CodexDefaultWireModel {
		t.Fatalf("unexpected Workspace login configuration: %+v", workspaceLogin.Current)
	}
	turn, err := fixture.service.SubmitMessage(ctx, fixture.task.ID, "use the CLI login")
	if err != nil {
		t.Fatal(err)
	}
	request := awaitAccountExecution(t, captured)
	if request.Snapshot.ID != workspaceLogin.Agent.RuntimeConfigSnapshotID || !request.Snapshot.UsesWorkspaceCodexLogin() {
		t.Fatal("Turn did not use the saved Workspace login snapshot")
	}
	for _, name := range []string{"CODEX_HOME", "OPENAI_API_KEY", "OPENAI_BASE_URL"} {
		if _, injected := request.Environment[name]; injected {
			t.Errorf("Workspace login received an override for %s", name)
		}
	}
	waitForTurn(t, fixture.store, turn.ID, domain.TurnFailed)
	failed, err := fixture.store.Turn(ctx, turn.ID)
	if err != nil || !strings.Contains(failed.Error, "workspace-source") || !strings.Contains(failed.Error, "默认登录不可用") {
		t.Fatalf("Turn failure did not identify the Workspace login: %q, %v", failed.Error, err)
	}
	select {
	case <-captured:
		t.Fatal("the failed Workspace login retried with another account")
	default:
	}
}

func TestWorkspaceAccountChangeWhileRunningUsesNextTurn(t *testing.T) {
	fixture := newAgentSourceFixture(t)
	ctx := fixture.ctx
	secretStore, err := secrets.Open(filepath.Join(t.TempDir(), "codex-secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := secretStore.PutMany(map[string]string{"codex/source": `{"tokens":{"access_token":"synthetic"}}`}); err != nil {
		t.Fatal(err)
	}
	fixture.service.SetCodexAccountManager(codexaccount.New(ctx, fixture.store, secretStore, "", "codex"))
	managed, err := fixture.service.ApplyAgentConfig(ctx, fixture.task.ID, "main", UpdateAgentConfigInput{
		ModelSource: domain.ModelSourceOfficial, AccountMode: domain.AccountModeManaged,
		WireModel: fixture.official, CodexAccountID: fixture.account,
	})
	if err != nil {
		t.Fatal(err)
	}
	captured := make(chan ExecutionRequest, 3)
	release := make(chan struct{})
	var releaseOnce sync.Once
	defer releaseOnce.Do(func() { close(release) })
	fixture.service.executor = workspaceLoginTestExecutor(func(ctx context.Context, request ExecutionRequest) (ExecutionResult, error) {
		captured <- request
		if request.ProviderSessionID == "managed-thread" {
			select {
			case <-ctx.Done():
				return ExecutionResult{}, ctx.Err()
			case <-release:
			}
		}
		if request.Snapshot.UsesWorkspaceCodexLogin() {
			return ExecutionResult{Reply: "new login ran", ProviderSessionID: "workspace-thread"}, nil
		}
		return ExecutionResult{Reply: "old login ran", ProviderSessionID: "managed-thread"}, nil
	})
	submit := func(text string) domain.Turn {
		t.Helper()
		turn, err := fixture.service.SubmitMessage(ctx, fixture.task.ID, text)
		if err != nil {
			t.Fatal(err)
		}
		return turn
	}
	first := submit("establish the managed session")
	firstRequest := awaitAccountExecution(t, captured)
	waitForTurn(t, fixture.store, first.ID, domain.TurnSucceeded)
	waitForTask(t, fixture.store, fixture.task.ID, domain.TaskWaitingUser)
	running := submit("reuse the managed session")
	runningRequest := awaitAccountExecution(t, captured)
	if runningRequest.ProviderSessionID != "managed-thread" || runningRequest.BackendSessionID != firstRequest.BackendSessionID ||
		runningRequest.Snapshot.ID != managed.Agent.RuntimeConfigSnapshotID || runningRequest.Environment["CODEX_HOME"] == "" {
		t.Fatal("running Turn did not resume its managed account session")
	}

	workspaceLogin, err := fixture.service.ApplyAgentConfig(ctx, fixture.task.ID, "main", UpdateAgentConfigInput{
		ModelSource: domain.ModelSourceOfficial, AccountMode: domain.AccountModeWorkspace,
	})
	if err != nil || !workspaceLogin.Changed {
		t.Fatalf("could not save a new login during the Turn: %v", err)
	}
	sessions, err := fixture.store.ListBackendSessionsForTask(ctx, fixture.task.ID)
	if err != nil || len(sessions) != 1 || sessions[0].Status != "active" {
		t.Fatalf("saving the account changed the running session: %+v, %v", sessions, err)
	}
	releaseOnce.Do(func() { close(release) })
	waitForTurn(t, fixture.store, running.ID, domain.TurnSucceeded)
	waitForTask(t, fixture.store, fixture.task.ID, domain.TaskWaitingUser)
	finished, err := fixture.store.Turn(ctx, running.ID)
	if err != nil || finished.RuntimeConfigSnapshotID != managed.Agent.RuntimeConfigSnapshotID ||
		finished.BackendSessionID != runningRequest.BackendSessionID {
		t.Fatalf("completed Turn changed snapshot or session: %v", err)
	}
	sessions, err = fixture.store.ListBackendSessionsForTask(ctx, fixture.task.ID)
	if err != nil || len(sessions) != 1 || sessions[0].Status != "superseded" {
		t.Fatalf("old session remained reusable after completion: %+v, %v", sessions, err)
	}
	next := submit("use the saved workspace login")
	nextRequest := awaitAccountExecution(t, captured)
	if nextRequest.Snapshot.ID != workspaceLogin.Agent.RuntimeConfigSnapshotID ||
		!nextRequest.Snapshot.UsesWorkspaceCodexLogin() || nextRequest.Environment["CODEX_HOME"] != "" ||
		nextRequest.BackendSessionID == runningRequest.BackendSessionID || nextRequest.ProviderSessionID != "" {
		t.Fatal("next Turn did not start a fresh session with the Workspace login")
	}
	waitForTurn(t, fixture.store, next.ID, domain.TurnSucceeded)
}

type agentSourceFixture struct {
	ctx      context.Context
	store    *store.Store
	service  *Service
	task     domain.Task
	provider domain.Model
	official string
	account  string
}

func newAgentSourceFixture(t *testing.T) *agentSourceFixture {
	t.Helper()
	ctx := context.Background()
	database, err := currentSchemaStoreTemplate.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	now := time.Now().UTC()
	project := domain.Project{ID: "project-source", Name: "Source", ProjectType: "folder", CreatedAt: now, UpdatedAt: now}
	workspace := domain.Workspace{
		ID: "workspace-source", ProjectID: project.ID, Name: "Source", Locality: "local",
		Transport: "native", RootPath: t.TempDir(), SSHPort: 22, Health: "ready",
		Capabilities: map[string]any{"codex": map[string]any{"status": "ready", "auth_status": "logged_in"}},
		CreatedAt:    now, UpdatedAt: now,
	}
	provider := domain.Provider{
		ID: "provider-source", Name: "Gateway", BaseURL: "https://gateway.test/v1",
		AuthStyle: "bearer", CredentialRef: "provider/source", CredentialConfigured: true, CreatedAt: now, UpdatedAt: now,
	}
	envGroup := domain.EnvGroup{
		ID: "env-source", Name: "Gateway / gpt-env", ProviderID: provider.ID, Backend: "codex", Revision: 1,
		Environment: map[string]string{"OPENAI_MODEL": "gpt-env"}, SecretRefs: map[string]string{}, CreatedAt: now, UpdatedAt: now,
	}
	model := domain.Model{
		ID: "model-source-env", DisplayName: "Env", ProviderID: provider.ID, Source: domain.ModelSourceProvider,
		Backend: "codex", WireModel: "gpt-env", WireAPI: "responses", DefaultEnvGroupID: envGroup.ID,
		CreatedAt: now, UpdatedAt: now,
	}
	account := domain.CodexAccount{
		ID: "account-source", Label: "Official", Status: "ready", CredentialRef: "codex/source",
		CredentialConfigured: true, AvailableModels: []domain.CodexModelOption{{
			WireModel: "gpt-official", DisplayName: "GPT Official", DefaultEffort: "high",
		}}, CreatedAt: now, UpdatedAt: now,
	}
	for _, operation := range []func() error{
		func() error { return database.CreateProject(ctx, project) },
		func() error { return database.CreateWorkspace(ctx, workspace) },
		func() error { return database.UpsertProvider(ctx, provider) },
		func() error { return database.UpsertEnvGroup(ctx, envGroup) },
		func() error { return database.UpsertModel(ctx, model) },
		func() error { return database.UpsertCodexAccount(ctx, account) },
	} {
		if err := operation(); err != nil {
			t.Fatal(err)
		}
	}
	service := NewService(database, nil, &stubExecutor{})
	task, err := service.CreateTask(ctx, CreateTaskInput{
		ProjectID: project.ID, WorkspaceID: workspace.ID, Title: "Source switch", Request: "test",
		Isolation: "inplace", Backend: "codex", ModelSource: domain.ModelSourceProvider, ModelID: model.ID,
		ReasoningEffort: "high", Filesystem: "workspace-write", Approval: "never",
		CollaborationMode: "single", MaxAgents: 1, StartMode: "manual",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.StartTask(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	task, err = database.Task(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	return &agentSourceFixture{
		ctx: ctx, store: database, service: service, task: task,
		provider: model, official: "gpt-official", account: account.ID,
	}
}

func TestApplyAgentConfigSwitchesProviderAndOfficialSources(t *testing.T) {
	fixture := newAgentSourceFixture(t)

	official, err := fixture.service.ApplyAgentConfig(fixture.ctx, fixture.task.ID, "main", UpdateAgentConfigInput{
		ModelSource: domain.ModelSourceOfficial, CodexAccountID: fixture.account, WireModel: fixture.official,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !official.Changed || official.Status != "updated" {
		t.Fatalf("official switch was not reported as an update: %#v", official)
	}
	if official.Agent.ModelSource != domain.ModelSourceOfficial || official.Agent.CodexAccountID != fixture.account ||
		official.Agent.WireModel != fixture.official || official.Agent.Backend != "codex" {
		t.Fatalf("agent did not switch to the official source: %#v", official.Agent)
	}
	if official.Previous.ModelSource != domain.ModelSourceProvider || official.Current.ModelSource != domain.ModelSourceOfficial {
		t.Fatalf("audit summary did not capture the source change: %#v", official)
	}
	assertSnapshotSource(t, fixture.store, official.Agent.RuntimeConfigSnapshotID, domain.ModelSourceOfficial, fixture.official)
	task, err := fixture.store.Task(fixture.ctx, fixture.task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if task.RuntimeConfigSnapshotID != official.Agent.RuntimeConfigSnapshotID {
		t.Fatalf("Task did not adopt the new snapshot: task=%s agent=%s", task.RuntimeConfigSnapshotID, official.Agent.RuntimeConfigSnapshotID)
	}
	turn, err := fixture.service.SubmitMessage(fixture.ctx, fixture.task.ID, "next turn must use the official source")
	if err != nil {
		t.Fatal(err)
	}
	if turn.RuntimeConfigSnapshotID != official.Agent.RuntimeConfigSnapshotID {
		t.Fatalf("next Turn did not use the official snapshot: turn=%s want=%s", turn.RuntimeConfigSnapshotID, official.Agent.RuntimeConfigSnapshotID)
	}
	waitForTurnTerminal(t, fixture.store, turn.ID)

	provider, err := fixture.service.ApplyAgentConfig(fixture.ctx, fixture.task.ID, "main", UpdateAgentConfigInput{
		ModelSource: domain.ModelSourceProvider, ModelID: fixture.provider.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !provider.Changed || provider.Agent.ModelSource != domain.ModelSourceProvider ||
		provider.Agent.ModelID != fixture.provider.ID || provider.Agent.CodexAccountID != "" {
		t.Fatalf("agent did not switch back to the provider source: %#v", provider.Agent)
	}
	assertSnapshotSource(t, fixture.store, provider.Agent.RuntimeConfigSnapshotID, domain.ModelSourceProvider, fixture.provider.WireModel)

	// Legacy callers may omit model_source. When the model_id is a managed
	// catalog entry the source is inferred instead of silently keeping provider.
	inferred, err := fixture.service.ApplyAgentConfig(fixture.ctx, fixture.task.ID, "main", UpdateAgentConfigInput{
		ModelID: official.Agent.ModelID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !inferred.Changed || inferred.Agent.ModelSource != domain.ModelSourceOfficial {
		t.Fatalf("managed model_id did not infer the official source: %#v", inferred.Agent)
	}

	// Repeating the exact same request must be reported as unchanged, not as a
	// second write.
	unchanged, err := fixture.service.ApplyAgentConfig(fixture.ctx, fixture.task.ID, "main", UpdateAgentConfigInput{
		ModelID: official.Agent.ModelID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if unchanged.Changed || unchanged.Status != "unchanged" {
		t.Fatalf("repeated request was not reported as unchanged: %#v", unchanged)
	}
	if unchanged.Agent.RuntimeConfigSnapshotID != inferred.Agent.RuntimeConfigSnapshotID {
		t.Fatalf("unchanged request minted a new snapshot: %s -> %s", inferred.Agent.RuntimeConfigSnapshotID, unchanged.Agent.RuntimeConfigSnapshotID)
	}
}

func TestApplyAgentConfigRejectsInvalidSourceCombinations(t *testing.T) {
	fixture := newAgentSourceFixture(t)
	official, err := fixture.service.ApplyAgentConfig(fixture.ctx, fixture.task.ID, "main", UpdateAgentConfigInput{
		ModelSource: domain.ModelSourceOfficial, CodexAccountID: fixture.account, WireModel: fixture.official,
	})
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name   string
		input  UpdateAgentConfigInput
		code   string
		status int
	}{
		{
			name:  "unknown source",
			input: UpdateAgentConfigInput{ModelSource: "mystery", ModelID: fixture.provider.ID},
			code:  ErrCodeModelSourceInvalid,
		},
		{
			name:  "provider source with official model",
			input: UpdateAgentConfigInput{ModelSource: domain.ModelSourceProvider, ModelID: official.Agent.ModelID},
			code:  ErrCodeModelSourceMismatch,
		},
		{
			name:  "official source with provider model",
			input: UpdateAgentConfigInput{ModelSource: domain.ModelSourceOfficial, ModelID: fixture.provider.ID, WireModel: fixture.official, CodexAccountID: fixture.account},
			code:  ErrCodeModelSourceMismatch,
		},
		{
			name:  "official model outside account catalog",
			input: UpdateAgentConfigInput{ModelSource: domain.ModelSourceOfficial, WireModel: "gpt-missing", CodexAccountID: fixture.account},
			code:  ErrCodeModelSelectionInvalid,
		},
		{
			name:  "provider source without model",
			input: UpdateAgentConfigInput{ModelSource: domain.ModelSourceProvider},
			code:  ErrCodeModelRequired,
		},
	}
	for _, item := range cases {
		t.Run(item.name, func(t *testing.T) {
			_, err := fixture.service.ApplyAgentConfig(fixture.ctx, fixture.task.ID, "main", item.input)
			if err == nil {
				t.Fatal("expected a rejection")
			}
			coded, ok := AsCodedError(err)
			if !ok || coded.Code != item.code {
				t.Fatalf("error = %v, want code %s", err, item.code)
			}
			if coded.Status < 400 || coded.Status >= 500 {
				t.Fatalf("status = %d, want 4xx", coded.Status)
			}
		})
	}
}

func TestApplyAgentConfigPersistsInheritMainDetach(t *testing.T) {
	fixture := newAgentSourceFixture(t)
	mainAgent, err := fixture.store.TaskAgent(fixture.ctx, fixture.task.ID, "main")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	childID := "sub-001"
	if _, err := fixture.store.UpsertTaskAgent(fixture.ctx, domain.TaskAgent{
		TaskID: fixture.task.ID, AgentID: childID, Role: "sub", Status: "idle", Title: "Child",
		RuntimeConfigSnapshotID: mainAgent.RuntimeConfigSnapshotID, InheritMain: true,
		CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	detach := false
	result, err := fixture.service.ApplyAgentConfig(fixture.ctx, fixture.task.ID, childID, UpdateAgentConfigInput{
		InheritMain: &detach,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Changed || result.Status != "updated" {
		t.Fatalf("detaching inherit_main was reported as unchanged: %#v", result)
	}
	if result.Agent.InheritMain {
		t.Fatalf("detach result still reports inherit_main=true: %#v", result.Agent)
	}
	child, err := fixture.store.TaskAgent(fixture.ctx, fixture.task.ID, childID)
	if err != nil {
		t.Fatal(err)
	}
	if child.InheritMain {
		t.Fatal("inherit_main=false was not persisted")
	}
	if child.RuntimeConfigSnapshotID != mainAgent.RuntimeConfigSnapshotID {
		t.Fatalf("association-only change minted a new snapshot: child=%s main=%s",
			child.RuntimeConfigSnapshotID, mainAgent.RuntimeConfigSnapshotID)
	}

	mainUpdate, err := fixture.service.ApplyAgentConfig(fixture.ctx, fixture.task.ID, "main", UpdateAgentConfigInput{
		ReasoningEffort: "medium",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !mainUpdate.Changed || mainUpdate.Agent.RuntimeConfigSnapshotID == mainAgent.RuntimeConfigSnapshotID {
		t.Fatalf("main update did not produce a new snapshot: %#v", mainUpdate)
	}
	child, err = fixture.store.TaskAgent(fixture.ctx, fixture.task.ID, childID)
	if err != nil {
		t.Fatal(err)
	}
	if child.InheritMain {
		t.Fatal("main update re-enabled inheritance")
	}
	if child.RuntimeConfigSnapshotID != mainAgent.RuntimeConfigSnapshotID {
		t.Fatalf("main update overwrote the detached child: child=%s want=%s",
			child.RuntimeConfigSnapshotID, mainAgent.RuntimeConfigSnapshotID)
	}
}

func waitForTurnTerminal(t *testing.T, database *store.Store, turnID string) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		turn, err := database.Turn(context.Background(), turnID)
		if err == nil && (turn.Status == domain.TurnSucceeded || turn.Status == domain.TurnFailed || turn.Status == domain.TurnInterrupted) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	turn, _ := database.Turn(context.Background(), turnID)
	t.Fatalf("turn did not reach a terminal state: %#v", turn)
}

func assertSnapshotSource(t *testing.T, database *store.Store, snapshotID, wantSource, wantWire string) {
	t.Helper()
	snapshot, err := database.RuntimeSnapshot(context.Background(), snapshotID)
	if err != nil {
		t.Fatal(err)
	}
	source := domain.RuntimeModelSource(snapshot.EnvGroupID, snapshot.CodexAccountID)
	if source != wantSource || snapshot.WireModel != wantWire {
		t.Fatalf("snapshot source=%s wire=%s, want %s/%s: %#v", source, snapshot.WireModel, wantSource, wantWire, snapshot)
	}
}
