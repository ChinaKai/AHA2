package app

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/agentapi"
	"github.com/ChinaKai/AHA2/internal/claudeaccount"
	"github.com/ChinaKai/AHA2/internal/domain"
)

// collabRuntimeFixture is an auto-mode Task whose Main runs on a managed Agy
// account, with a second Agy account, a managed Claude account, a managed
// Codex account and a provider model to choose from. Main's Turn stays running
// so the collab tools can be called the way a real Main calls them.
type collabRuntimeFixture struct {
	agyTurnFixture
	task                       domain.Task
	claims                     agentapi.Claims
	agyMain, agyOther          domain.AgyAccount
	claude                     domain.ClaudeAccount
	codex                      domain.CodexAccount
	provider                   domain.Model
	mainSnapshot               domain.RuntimeConfigSnapshot
	agyToken, codexCredential  string
	filesystem, approval, mode string
}

func newCollabRuntimeFixture(t *testing.T, filesystem string) *collabRuntimeFixture {
	t.Helper()
	executor := agyTurnExecutor{started: make(chan ExecutionRequest, 32), proceed: map[string]chan struct{}{}}
	f := &collabRuntimeFixture{agyTurnFixture: newAgyTurnFixture(t, executor), filesystem: filesystem, approval: "never"}
	ctx := t.Context()
	service, database := f.service, f.database
	service.SetClaudeAccountManager(claudeaccount.New(ctx, database, f.secrets, "", nil))
	f.agyToken = `{"token":{"access_token":"agy-access-secret","refresh_token":"agy-refresh-secret","token_type":"Bearer","expiry":"2027-12-04T10:00:00Z"},"auth_method":"oauth-personal","id_token_email":"agy.main@corp.test"}`
	f.agyMain = f.seedAccount(t, "agy.main@corp.test", "agy.main@corp.test", f.agyToken)
	f.agyOther = f.seedAccount(t, "agy.other@corp.test", "Agy Other", strings.ReplaceAll(f.agyToken, "agy.main@corp.test", "agy.other@corp.test"))
	f.claude = seedClaudeRuntimeAccount(t, service, f.secrets, "Claude Max")
	now := time.Now().UTC()
	f.codexCredential = "codex/collab/credential-ref-secret"
	f.codex = domain.CodexAccount{
		ID: "codex-collab", Label: "codex.owner@corp.test", Email: "codex.owner@corp.test", Status: "ready",
		CredentialRef: f.codexCredential, CredentialConfigured: true,
		AvailableModels: []domain.CodexModelOption{{WireModel: "gpt-official", DisplayName: "GPT Official", DefaultEffort: "high"}},
		CreatedAt:       now, UpdatedAt: now,
	}
	provider := domain.Provider{
		ID: "provider-collab", Name: "Gateway", BaseURL: "https://user:gateway-password@gateway.test/v1",
		AuthStyle: "bearer", CredentialRef: "provider/collab", CredentialConfigured: true, CreatedAt: now, UpdatedAt: now,
	}
	envGroup := domain.EnvGroup{
		ID: "env-collab", Name: "Gateway / gpt-env", ProviderID: provider.ID, Backend: "codex", Revision: 1,
		Environment: map[string]string{"OPENAI_API_KEY": "sk-env-value-secret"}, SecretRefs: map[string]string{}, CreatedAt: now, UpdatedAt: now,
	}
	f.provider = domain.Model{
		ID: "model-collab-env", DisplayName: "Env", ProviderID: provider.ID, Source: domain.ModelSourceProvider,
		Backend: "codex", WireModel: "gpt-env", WireAPI: "responses", DefaultEnvGroupID: envGroup.ID,
		CreatedAt: now, UpdatedAt: now,
	}
	unusable := f.provider
	unusable.ID, unusable.DefaultEnvGroupID = "model-collab-no-env", ""
	for _, operation := range []func() error{
		func() error { return database.UpsertCodexAccount(ctx, f.codex) },
		func() error { return database.UpsertProvider(ctx, provider) },
		func() error { return database.UpsertEnvGroup(ctx, envGroup) },
		func() error { return database.UpsertModel(ctx, f.provider) },
		func() error { return database.UpsertModel(ctx, unusable) },
	} {
		if err := operation(); err != nil {
			t.Fatal(err)
		}
	}
	workspace, err := database.Workspace(ctx, "workspace-agy")
	if err != nil {
		t.Fatal(err)
	}
	workspace.Capabilities = map[string]any{"claude": map[string]any{"models": []any{
		map[string]any{"wire_model": "opus", "display_name": "Claude Opus", "supported_effort_levels": []any{"high"}},
	}}}
	if err := database.UpdateWorkspaceDetection(ctx, workspace); err != nil {
		t.Fatal(err)
	}
	task, err := service.CreateTask(ctx, CreateTaskInput{
		ProjectID: "project-agy", WorkspaceID: "workspace-agy", Title: "Collab runtime", Request: "test",
		Isolation: "inplace", Backend: "agy", ModelSource: domain.ModelSourceAgyNative,
		AgyAccountID: f.agyMain.ID, Filesystem: filesystem, Approval: f.approval,
		CollaborationMode: "auto", MaxAgents: 8,
	})
	if err != nil {
		t.Fatal(err)
	}
	turn := f.submit(t, task)
	select {
	case <-executor.started:
	case <-time.After(10 * time.Second):
		stuck, _ := database.Turn(ctx, turn.ID)
		t.Fatalf("Main did not start: status=%s error=%s", stuck.Status, stuck.Error)
	}
	f.task, err = database.Task(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	f.claims = agentapi.Claims{TaskID: task.ID, AgentID: "main", TurnID: turn.ID}
	main, err := database.TaskAgent(ctx, task.ID, "main")
	if err != nil {
		t.Fatal(err)
	}
	if f.mainSnapshot, err = database.RuntimeSnapshot(ctx, main.RuntimeConfigSnapshotID); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *collabRuntimeFixture) subSnapshot(t *testing.T, agentID string) (domain.TaskAgent, domain.RuntimeConfigSnapshot) {
	t.Helper()
	agent, err := f.database.TaskAgent(t.Context(), f.task.ID, agentID)
	if err != nil {
		t.Fatalf("%s: %v", agentID, err)
	}
	snapshot, err := f.database.RuntimeSnapshot(t.Context(), agent.RuntimeConfigSnapshotID)
	if err != nil {
		t.Fatalf("%s snapshot: %v", agentID, err)
	}
	return agent, snapshot
}

func (f *collabRuntimeFixture) action(agentID string, model AgentModelConfigInput) AgentCollabMCPAction {
	return AgentCollabMCPAction{
		AgentID: collabStringPtr(agentID), Title: collabStringPtr("Worker " + agentID),
		Assignment: collabStringPtr("do the work"), AgentModelConfigInput: model,
	}
}

func (f *collabRuntimeFixture) submitActions(t *testing.T, actions ...AgentCollabMCPAction) (AgentCollabMCPSubmitResult, error) {
	t.Helper()
	return f.service.AgentCollabMCPSubmit(t.Context(), f.claims, AgentCollabMCPSubmitInput{
		Actions: actions, IntegrationInstructions: collabStringPtr("integrate"),
	})
}

// TestCollabMCPRuntimeOptionsListsAgentsModelsAndAccountPools proves Main can
// discover everything collab_batch_submit and collab_agent_config take: its own
// runtime, the selectable models and the three managed account pools — and that
// the answer carries display identity only.
func TestCollabMCPRuntimeOptionsListsAgentsModelsAndAccountPools(t *testing.T) {
	f := newCollabRuntimeFixture(t, "workspace-write")
	ctx := t.Context()
	options, err := f.service.AgentCollabMCPRuntimeOptions(ctx, f.claims, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(options.Agents) != 1 || options.Agents[0].AgentID != "main" || options.Agents[0].Role != "main" ||
		options.Agents[0].ModelSource != domain.ModelSourceAgyNative || options.Agents[0].AgyAccountID != f.agyMain.ID {
		t.Fatalf("agents=%+v", options.Agents)
	}
	models := map[string]AgentCollabRuntimeModel{}
	for _, model := range options.Models {
		models[model.ModelID] = model
	}
	if got, ok := models[f.provider.ID]; !ok || got.ModelSource != domain.ModelSourceProvider || got.Backend != "codex" || got.WireModel != "gpt-env" {
		t.Fatalf("provider model missing or wrong: %+v in %+v", got, options.Models)
	}
	if _, listed := models["model-collab-no-env"]; listed {
		t.Fatal("a provider model without an environment group was offered")
	}
	// Claude has never run here, so it has no stored model row. The options
	// still name a Claude model (probed ones first), without a model_id that
	// would not resolve; Agy's stored row is not listed twice.
	native := map[string]int{}
	for _, model := range options.Models {
		if model.ModelSource == domain.ModelSourceClaudeNative || model.ModelSource == domain.ModelSourceAgyNative {
			native[model.ModelSource+"/"+model.WireModel]++
			if model.ModelSource == domain.ModelSourceClaudeNative && model.ModelID != "" {
				t.Fatalf("unstored Claude choice carries model_id %q", model.ModelID)
			}
		}
	}
	if native["claude_native/opus"] != 1 || native["claude_native/default"] != 1 || native["agy_native/default"] != 1 || len(native) != 3 {
		t.Fatalf("native choices=%v", native)
	}
	codex := map[string]PetCodexAccountBrief{}
	for _, account := range options.CodexAccounts {
		codex[account.ID] = account
	}
	if got := codex[f.codex.ID]; !got.Ready || got.Status != "ready" || len(got.AvailableWireModels) != 1 || got.AvailableWireModels[0] != "gpt-official" {
		t.Fatalf("codex account=%+v", got)
	}
	agy := map[string]PetAgyAccountBrief{}
	for _, account := range options.AgyAccounts {
		agy[account.ID] = account
	}
	if len(agy) != 2 || !agy[f.agyMain.ID].Ready || !agy[f.agyOther.ID].Ready || agy[f.agyOther.ID].Label != "Agy Other" {
		t.Fatalf("agy accounts=%+v", options.AgyAccounts)
	}
	if len(options.ClaudeAccounts) != 1 || options.ClaudeAccounts[0].ID != f.claude.ID || options.ClaudeAccounts[0].Label != "Claude Max" ||
		options.ClaudeAccounts[0].Ready == nil || !*options.ClaudeAccounts[0].Ready {
		t.Fatalf("claude accounts=%+v", options.ClaudeAccounts)
	}

	raw, err := json.Marshal(options)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{
		"agy-access-secret", "agy-refresh-secret", "refresh_token", "access_token", claudeRuntimeCredential,
		f.codexCredential, f.agyMain.CredentialRef, f.claude.CredentialRef, "credential_ref", "provider/collab",
		"sk-env-value-secret", "gateway-password", "gateway.test", "OPENAI_API_KEY", "env-collab",
		"agy.main@corp.test", "agy.other@corp.test", "codex.owner@corp.test", "Claude Max@example.test", `"email"`,
	} {
		if strings.Contains(string(raw), forbidden) {
			t.Fatalf("runtime options leaked %q:\n%s", forbidden, raw)
		}
	}

	filtered, err := f.service.AgentCollabMCPRuntimeOptions(ctx, f.claims, " CODEX ")
	if err != nil {
		t.Fatal(err)
	}
	for _, model := range filtered.Models {
		if model.Backend != "codex" {
			t.Fatalf("backend filter kept %+v", model)
		}
	}
	if len(filtered.Models) == 0 || len(filtered.Models) >= len(options.Models)+1 || len(filtered.AgyAccounts) != 2 {
		t.Fatalf("filtered models=%d of %d, agy accounts=%d", len(filtered.Models), len(options.Models), len(filtered.AgyAccounts))
	}

	// The tool sits behind the collab gate like the others.
	sub := f.claims
	sub.AgentID = "sub-001"
	if _, err := f.service.AgentCollabMCPRuntimeOptions(ctx, sub, ""); err == nil {
		t.Fatal("a sub-agent read the runtime options")
	}
	if _, err := f.service.UpdateTaskCollaboration(ctx, f.task.ID, "single", 1); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.AgentCollabMCPRuntimeOptions(ctx, f.claims, ""); !errors.Is(err, ErrAgentCollaborationRequiresAuto) {
		t.Fatalf("single-mode Task read the runtime options: %v", err)
	}
}

// TestCollabMCPSubmitSelectsModelAndAccountForNewSub proves the loop closes:
// Main names a model or a managed account from each of the three pools when it
// first creates a sub-agent, the sub-agent is created on exactly that runtime,
// and its permissions are Main's — never more.
func TestCollabMCPSubmitSelectsModelAndAccountForNewSub(t *testing.T) {
	f := newCollabRuntimeFixture(t, "workspace-write")
	ctx := t.Context()
	managed := domain.AccountModeManaged
	result, err := f.submitActions(t,
		f.action("sub-001", AgentModelConfigInput{AgyAccountID: &f.agyOther.ID}),
		f.action("sub-002", AgentModelConfigInput{ModelSource: domain.ModelSourceClaudeNative, WireModel: "sonnet", ClaudeAccountID: &f.claude.ID, AccountMode: managed}),
		f.action("sub-003", AgentModelConfigInput{ModelSource: domain.ModelSourceOfficial, WireModel: "gpt-official", CodexAccountID: f.codex.ID}),
		f.action("sub-004", AgentModelConfigInput{ModelID: f.provider.ID}),
		f.action("sub-005", AgentModelConfigInput{}),
	)
	if err != nil || result.BatchID == "" || result.CreatedAgents != 5 {
		t.Fatalf("submit result=%+v err=%v", result, err)
	}
	for agentID, want := range map[string]struct {
		source, agy, claude, codex, modelID string
		inherit                             bool
	}{
		"sub-001": {source: domain.ModelSourceAgyNative, agy: f.agyOther.ID},
		"sub-002": {source: domain.ModelSourceClaudeNative, claude: f.claude.ID},
		"sub-003": {source: domain.ModelSourceOfficial, codex: f.codex.ID},
		"sub-004": {source: domain.ModelSourceProvider, modelID: f.provider.ID},
		"sub-005": {source: domain.ModelSourceAgyNative, agy: f.agyMain.ID, inherit: true},
	} {
		agent, snapshot := f.subSnapshot(t, agentID)
		if agent.InheritMain != want.inherit || snapshot.ModelSource() != want.source || snapshot.AgyAccountID != want.agy ||
			snapshot.ClaudeAccountID != want.claude || snapshot.CodexAccountID != want.codex ||
			(want.modelID != "" && snapshot.ModelID != want.modelID) {
			t.Fatalf("%s runtime: inherit=%v source=%s agy=%q claude=%q codex=%q model=%q",
				agentID, agent.InheritMain, snapshot.ModelSource(), snapshot.AgyAccountID, snapshot.ClaudeAccountID, snapshot.CodexAccountID, snapshot.ModelID)
		}
		if want.inherit != (agent.RuntimeConfigSnapshotID == f.mainSnapshot.ID) {
			t.Fatalf("%s snapshot identity does not match inherit_main=%v", agentID, want.inherit)
		}
		if snapshot.PermissionsJSON != f.mainSnapshot.PermissionsJSON || snapshot.ProxyEnabled != f.mainSnapshot.ProxyEnabled ||
			snapshot.WorkspaceID != f.mainSnapshot.WorkspaceID {
			t.Fatalf("%s permissions=%s main=%s", agentID, snapshot.PermissionsJSON, f.mainSnapshot.PermissionsJSON)
		}
	}

	// The options tool now shows what each sub-agent runs on.
	options, err := f.service.AgentCollabMCPRuntimeOptions(ctx, f.claims, "")
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]AgentCollabRuntimeAgent{}
	for _, agent := range options.Agents {
		seen[agent.AgentID] = agent
	}
	if len(seen) != 6 || seen["sub-002"].ClaudeAccountID != f.claude.ID || seen["sub-003"].CodexAccountID != f.codex.ID ||
		seen["sub-001"].AgyAccountID != f.agyOther.ID || !seen["sub-005"].InheritMain || seen["sub-001"].InheritMain {
		t.Fatalf("agents after submit=%+v", options.Agents)
	}
}

// TestCollabMCPSubmitRejectsRefusedModelWithoutCreatingTheSub proves a refused
// selection rejects that one action with a stable reason, leaves no idle
// sub-agent holding a slot, and does not stop the rest of the batch.
func TestCollabMCPSubmitRejectsRefusedModelWithoutCreatingTheSub(t *testing.T) {
	f := newCollabRuntimeFixture(t, "workspace-write")
	ctx := t.Context()
	missing := "agy-account-missing"
	managed := domain.AccountModeManaged
	for name, model := range map[string]AgentModelConfigInput{
		"unknown model":        {ModelID: "model-missing"},
		"unknown agy account":  {AgyAccountID: &missing},
		"unknown codex":        {ModelSource: domain.ModelSourceOfficial, WireModel: "gpt-official", CodexAccountID: "codex-missing"},
		"claude on agy source": {ClaudeAccountID: &f.claude.ID, AccountMode: managed},
		"bogus source":         {ModelSource: "bogus"},
		"inherit with account": {InheritMain: func() *bool { value := true; return &value }(), AgyAccountID: &f.agyOther.ID},
	} {
		_, err := f.submitActions(t, f.action("sub-001", model))
		var rejected *CollaborationAssignmentError
		if !errors.As(err, &rejected) || rejected.Code() != CollaborationAssignmentModelRejected || len(rejected.Rejected) != 1 ||
			rejected.Rejected[0].AgentID != "sub-001" || rejected.Rejected[0].Code != CollaborationAssignmentModelRejected ||
			rejected.Rejected[0].Reason == "" || rejected.BatchID != "" || rejected.Created != 0 {
			t.Fatalf("%s: err=%v rejected=%+v", name, err, rejected)
		}
		if strings.ContainsAny(rejected.Rejected[0].Reason, " /:") {
			t.Fatalf("%s: reason %q is not a stable code", name, rejected.Rejected[0].Reason)
		}
		agents, listErr := f.database.ListTaskAgents(ctx, f.task.ID)
		if listErr != nil || len(agents) != 1 {
			t.Fatalf("%s left agents=%d err=%v", name, len(agents), listErr)
		}
	}

	// One refused action and one good one: the good one is queued.
	_, err := f.submitActions(t,
		f.action("sub-001", AgentModelConfigInput{ModelID: "model-missing"}),
		f.action("sub-002", AgentModelConfigInput{AgyAccountID: &f.agyOther.ID}),
	)
	var partial *CollaborationAssignmentError
	if !errors.As(err, &partial) || partial.BatchID == "" || partial.Created != 1 || len(partial.Rejected) != 1 ||
		partial.Rejected[0].AgentID != "sub-001" || partial.Code() != CollaborationAssignmentModelRejected {
		t.Fatalf("partial batch err=%v partial=%+v", err, partial)
	}
	if _, snapshot := f.subSnapshot(t, "sub-002"); snapshot.AgyAccountID != f.agyOther.ID {
		t.Fatalf("accepted sub runtime agy=%q", snapshot.AgyAccountID)
	}
	if _, err := f.database.TaskAgent(ctx, f.task.ID, "sub-001"); err == nil {
		t.Fatal("the refused action created its sub-agent")
	}
}

// TestCollabMCPModelSelectionCannotWidenSubPermissions proves the boundary the
// model fields must not cross. The MCP shape has no permission field; the
// service clears and re-checks them anyway, so a caller that fills them in the
// internal input still gets Main's permissions and nothing above them.
func TestCollabMCPModelSelectionCannotWidenSubPermissions(t *testing.T) {
	f := newCollabRuntimeFixture(t, "read-only")
	ctx := t.Context()
	filesystem, approval := parsePermissionsJSON(f.mainSnapshot.PermissionsJSON)
	if filesystem != "read-only" || approval != "never" {
		t.Fatalf("fixture Main permissions=%s", f.mainSnapshot.PermissionsJSON)
	}
	proxy, retries, timeout := !f.mainSnapshot.ProxyEnabled, 7, 60000
	widened := UpdateAgentConfigInput{
		AgyAccountID: &f.agyOther.ID, Filesystem: "danger-full-access", Approval: "auto",
		ProxyEnabled: &proxy, StreamMaxRetries: &retries, StreamIdleTimeoutMS: &timeout,
	}
	snapshot, inherit, err := f.service.deriveNewSubModelSnapshot(ctx, f.task, f.mainSnapshot, widened)
	if err != nil || inherit {
		t.Fatalf("derive: inherit=%v err=%v", inherit, err)
	}
	if snapshot.PermissionsJSON != f.mainSnapshot.PermissionsJSON || snapshot.ProxyEnabled != f.mainSnapshot.ProxyEnabled ||
		snapshot.StreamMaxRetries != f.mainSnapshot.StreamMaxRetries || snapshot.StreamIdleTimeoutMS != f.mainSnapshot.StreamIdleTimeoutMS ||
		snapshot.AgyAccountID != f.agyOther.ID {
		t.Fatalf("new sub snapshot=%+v", snapshot)
	}

	// The same input through the dispatch path, for a new and an existing sub.
	actions := []AgentAction{
		{AgentID: "sub-001", Title: "New", Assignment: "work", Required: true, SubModel: &widened},
	}
	parent, err := f.database.Turn(ctx, f.claims.TurnID)
	if err != nil {
		t.Fatal(err)
	}
	if _, created, err := f.service.spawnAgentTurns(ctx, f.task, parent, actions, "integrate"); err != nil || created != 1 {
		t.Fatalf("dispatch created=%d err=%v", created, err)
	}
	now := time.Now().UTC()
	if _, err := f.database.UpsertTaskAgent(ctx, domain.TaskAgent{
		TaskID: f.task.ID, AgentID: "sub-002", Role: "sub", Status: "idle", Title: "Idle",
		RuntimeConfigSnapshotID: f.mainSnapshot.ID, InheritMain: true, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if _, created, err := f.service.spawnAgentTurns(ctx, f.task, parent, []AgentAction{
		{AgentID: "sub-002", Title: "Existing", Assignment: "work", Required: true, SubModel: &widened},
	}, "integrate"); err != nil || created != 1 {
		t.Fatalf("dispatch to an existing idle sub created=%d err=%v", created, err)
	}
	for _, agentID := range []string{"sub-001", "sub-002"} {
		agent, got := f.subSnapshot(t, agentID)
		if agent.InheritMain || got.AgyAccountID != f.agyOther.ID || got.PermissionsJSON != f.mainSnapshot.PermissionsJSON ||
			got.ProxyEnabled != f.mainSnapshot.ProxyEnabled || got.StreamMaxRetries != f.mainSnapshot.StreamMaxRetries {
			t.Fatalf("%s: inherit=%v agy=%q permissions=%s", agentID, agent.InheritMain, got.AgyAccountID, got.PermissionsJSON)
		}
	}

	// A sub-agent that was narrowed below Main is not lifted back by a model
	// choice in a batch action.
	if _, err := f.service.UpdateAgentConfig(ctx, f.task.ID, "main", UpdateAgentConfigInput{Filesystem: "danger-full-access", Approval: "auto"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.UpsertTaskAgent(ctx, domain.TaskAgent{
		TaskID: f.task.ID, AgentID: "sub-003", Role: "sub", Status: "idle", Title: "Narrow",
		RuntimeConfigSnapshotID: f.mainSnapshot.ID, InheritMain: false, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if _, created, err := f.service.spawnAgentTurns(ctx, f.task, parent, []AgentAction{
		{AgentID: "sub-003", Title: "Narrow", Assignment: "work", Required: true, SubModel: &widened},
	}, "integrate"); err != nil || created != 1 {
		t.Fatalf("dispatch to the narrowed sub created=%d err=%v", created, err)
	}
	if _, got := f.subSnapshot(t, "sub-003"); got.PermissionsJSON != f.mainSnapshot.PermissionsJSON || got.AgyAccountID != f.agyOther.ID {
		t.Fatalf("narrowed sub permissions=%s agy=%q", got.PermissionsJSON, got.AgyAccountID)
	}
}

// TestCollabMCPAgentConfigSelectsEachAccountPool checks collab_agent_config on
// an existing idle sub-agent for all three pools, and that a mismatched account
// selection is refused without changing the sub-agent.
func TestCollabMCPAgentConfigSelectsEachAccountPool(t *testing.T) {
	f := newCollabRuntimeFixture(t, "workspace-write")
	ctx := t.Context()
	now := time.Now().UTC()
	if _, err := f.database.UpsertTaskAgent(ctx, domain.TaskAgent{
		TaskID: f.task.ID, AgentID: "sub-001", Role: "sub", Status: "idle", Title: "Idle",
		RuntimeConfigSnapshotID: f.mainSnapshot.ID, InheritMain: true, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	managed, workspace := domain.AccountModeManaged, domain.AccountModeWorkspace
	config := func(model AgentModelConfigInput) (AgentConfigUpdateResult, error) {
		return f.service.AgentCollabMCPConfig(ctx, f.claims, AgentCollabMCPConfigInput{AgentID: "sub-001", AgentModelConfigInput: model})
	}
	for _, step := range []struct {
		name                       string
		model                      AgentModelConfigInput
		source, agy, claude, codex string
		mode                       string
	}{
		{"agy pool", AgentModelConfigInput{AgyAccountID: &f.agyOther.ID}, domain.ModelSourceAgyNative, f.agyOther.ID, "", "", ""},
		{"claude pool", AgentModelConfigInput{ModelSource: domain.ModelSourceClaudeNative, WireModel: "default", ClaudeAccountID: &f.claude.ID, AccountMode: managed},
			domain.ModelSourceClaudeNative, "", f.claude.ID, "", managed},
		{"codex pool", AgentModelConfigInput{ModelSource: domain.ModelSourceOfficial, WireModel: "gpt-official", CodexAccountID: f.codex.ID, AccountMode: managed},
			domain.ModelSourceOfficial, "", "", f.codex.ID, managed},
		{"back to agy", AgentModelConfigInput{ModelSource: domain.ModelSourceAgyNative, AgyAccountID: &f.agyMain.ID},
			domain.ModelSourceAgyNative, f.agyMain.ID, "", "", ""},
	} {
		result, err := config(step.model)
		if err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		_, snapshot := f.subSnapshot(t, "sub-001")
		if snapshot.ModelSource() != step.source || snapshot.AgyAccountID != step.agy || snapshot.ClaudeAccountID != step.claude ||
			snapshot.CodexAccountID != step.codex || (step.mode != "" && snapshot.AccountMode != step.mode) ||
			result.Current.ModelSource != step.source || snapshot.PermissionsJSON != f.mainSnapshot.PermissionsJSON {
			t.Fatalf("%s: source=%s agy=%q claude=%q codex=%q mode=%q result=%+v",
				step.name, snapshot.ModelSource(), snapshot.AgyAccountID, snapshot.ClaudeAccountID, snapshot.CodexAccountID, snapshot.AccountMode, result.Current)
		}
	}
	before, _ := f.subSnapshot(t, "sub-001")
	missing := "account-missing"
	for name, model := range map[string]AgentModelConfigInput{
		"claude account on agy source":     {ClaudeAccountID: &f.claude.ID, AccountMode: managed},
		"claude source without a model":    {ModelSource: domain.ModelSourceClaudeNative, ClaudeAccountID: &f.claude.ID, AccountMode: managed},
		"workspace mode with a claude id":  {ModelSource: domain.ModelSourceClaudeNative, WireModel: "sonnet", ClaudeAccountID: &f.claude.ID, AccountMode: workspace},
		"managed claude without an id":     {ModelSource: domain.ModelSourceClaudeNative, WireModel: "sonnet", AccountMode: managed},
		"unknown agy account":              {AgyAccountID: &missing},
		"unknown claude account":           {ModelSource: domain.ModelSourceClaudeNative, WireModel: "sonnet", ClaudeAccountID: &missing, AccountMode: managed},
		"unknown codex account":            {ModelSource: domain.ModelSourceOfficial, WireModel: "gpt-official", CodexAccountID: missing},
		"codex account without that model": {ModelSource: domain.ModelSourceOfficial, WireModel: "gpt-absent", CodexAccountID: f.codex.ID},
	} {
		if _, err := config(model); err == nil {
			t.Fatalf("%s was accepted", name)
		} else if _, coded := AsCodedError(err); !coded {
			t.Fatalf("%s returned an unclassified error: %v", name, err)
		}
		after, _ := f.subSnapshot(t, "sub-001")
		if after.RuntimeConfigSnapshotID != before.RuntimeConfigSnapshotID {
			t.Fatalf("%s changed the sub-agent", name)
		}
	}
}
