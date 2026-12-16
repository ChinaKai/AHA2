package app

import (
	"context"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

func TestCreateTaskSelectsOfficialCodexModelFromAccount(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	now := time.Now().UTC()
	if err := database.CreateProject(ctx, domain.Project{
		ID: "project-official", Name: "Official", ProjectType: "folder", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := database.CreateWorkspace(ctx, domain.Workspace{
		ID: "workspace-official", ProjectID: "project-official", Name: "Official", Locality: "local",
		Transport: "native", RootPath: t.TempDir(), SSHPort: 22, Health: "ready", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := database.UpsertCodexAccount(ctx, domain.CodexAccount{
		ID: "account-official", Label: "Work", Status: "ready", CredentialRef: "codex/account/auth",
		CredentialConfigured: true, AvailableModels: []domain.CodexModelOption{{
			WireModel: "gpt-5.6-sol", DisplayName: "GPT-5.6-Sol", MaxContextWindow: 1050000,
			DefaultEffort: "high", ReasoningEfforts: []string{"medium", "high"},
		}}, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	service := NewService(database, nil, nil)
	task, err := service.CreateTask(ctx, CreateTaskInput{
		ProjectID: "project-official", WorkspaceID: "workspace-official", Title: "Official", Request: "test",
		Isolation: "inplace", Backend: "codex", ModelSource: domain.ModelSourceOfficial,
		CodexAccountID: "account-official", WireModel: "gpt-5.6-sol",
		ReasoningEffort: "high", Filesystem: "workspace-write", Approval: "never",
	})
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := database.RuntimeSnapshot(ctx, task.RuntimeConfigSnapshotID)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.CodexAccountID != "account-official" || snapshot.WireModel != "gpt-5.6-sol" || snapshot.Backend != "codex" {
		t.Fatalf("unexpected official runtime snapshot: %#v", snapshot)
	}
	if snapshot.StreamIdleTimeoutMS != domain.DefaultTaskStreamIdleTimeoutMS ||
		snapshot.StreamMaxRetries != domain.DefaultTaskStreamMaxRetries {
		t.Fatalf("unexpected task stream defaults: %#v", snapshot)
	}
	model, err := database.Model(ctx, snapshot.ModelID)
	if err != nil {
		t.Fatal(err)
	}
	// The hidden runtime model carries the account so pet settings can read the
	// actual official account back after a reload instead of only the model ID.
	if model.Source != domain.ModelSourceOfficial || model.CodexAccountID != "account-official" || model.ContextWindow != 1050000 {
		t.Fatalf("unexpected hidden runtime model: %#v", model)
	}
	agents, err := service.TaskAgents(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(agents) != 1 || !agents[0].RuntimeConfigValid {
		t.Fatalf("Codex account runtime should start valid: %#v", agents)
	}
	if err := database.DeleteCodexAccount(ctx, "account-official"); err != nil {
		t.Fatal(err)
	}
	agents, err = service.TaskAgents(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(agents) != 1 || agents[0].RuntimeConfigValid || !strings.Contains(agents[0].RuntimeConfigError, "Codex 账号已删除") {
		t.Fatalf("deleted Codex account did not invalidate the Agent: %#v", agents)
	}
	if err := database.UpdateTaskStatus(ctx, task.ID, task.Status, domain.TaskActive, time.Now().UTC().Format(time.RFC3339Nano), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := service.SubmitAgentMessage(ctx, task.ID, "main", "must be blocked"); err == nil || !strings.Contains(err.Error(), "Codex 账号已删除") {
		t.Fatalf("submission was not blocked after Codex account deletion: %v", err)
	}
}

func TestOfficialCodexSelectionRejectsModelOutsideAccountCatalog(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	now := time.Now().UTC()
	if err := database.UpsertCodexAccount(ctx, domain.CodexAccount{
		ID: "account-limited", Status: "ready", CredentialRef: "codex/account/auth", CredentialConfigured: true,
		AvailableModels: []domain.CodexModelOption{{WireModel: "gpt-5.6-sol"}}, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	service := NewService(database, nil, nil)
	if _, _, _, err := service.resolveRuntimeSelection(ctx, runtimeSelectionInput{
		Backend: "codex", ModelSource: domain.ModelSourceOfficial,
		CodexAccountID: "account-limited", WireModel: "gpt-not-available",
	}); err == nil {
		t.Fatal("expected unavailable account model to be rejected")
	}
}

func TestOfficialCodexSelectionRejectsMissingOrUnknownAccount(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	service := NewService(database, nil, nil)
	for _, accountID := range []string{"", "account-missing"} {
		if _, _, _, err := service.resolveRuntimeSelection(ctx, runtimeSelectionInput{
			Backend: "codex", ModelSource: domain.ModelSourceOfficial,
			CodexAccountID: accountID, WireModel: "gpt-5.6-sol",
		}); err == nil {
			t.Fatalf("account %q: expected missing account to be rejected", accountID)
		}
	}
}

func TestCreateTaskSelectsOfficialCodexModelFromWorkspace(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if err := database.CreateProject(ctx, domain.Project{ID: "project", Name: "Project", ProjectType: "folder"}); err != nil {
		t.Fatal(err)
	}
	option := domain.CodexModelOption{WireModel: "gpt-detected", DisplayName: "Detected GPT",
		ContextWindow: 300000, MaxContextWindow: 500000, DefaultEffort: "medium", ReasoningEfforts: []string{"low", "medium", "max"}}
	workspace := domain.Workspace{ID: "with-catalog", ProjectID: "project", Name: "Detected Workspace", RootPath: t.TempDir(),
		Capabilities: map[string]any{"codex": map[string]any{"status": "ready", "auth_status": "logged_in", "models": []domain.CodexModelOption{option}}}}
	fallback := domain.Workspace{ID: "without-catalog", ProjectID: "project", Name: "Fallback Workspace", RootPath: t.TempDir(),
		Capabilities: map[string]any{"codex": map[string]any{"status": "ready", "auth_status": "logged_in", "models_error": "unsupported"}}}
	for _, item := range []domain.Workspace{workspace, fallback} {
		if err := database.CreateWorkspace(ctx, item); err != nil {
			t.Fatal(err)
		}
	}
	service := NewService(database, nil, nil)
	input := CreateTaskInput{ProjectID: "project", WorkspaceID: workspace.ID, Title: "Task", Request: "Request",
		StartMode: "manual", Backend: "codex", ModelSource: domain.ModelSourceOfficial, AccountMode: domain.AccountModeWorkspace,
		Filesystem: "read-only", Approval: "never", WireModel: option.WireModel}
	task, err := service.CreateTask(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := database.RuntimeSnapshot(ctx, task.RuntimeConfigSnapshotID)
	if err != nil {
		t.Fatal(err)
	}
	if !snapshot.UsesWorkspaceCodexLogin() || snapshot.CodexAccountID != "" ||
		snapshot.WireModel != option.WireModel || snapshot.ReasoningEffort != option.DefaultEffort {
		t.Fatalf("unexpected Workspace snapshot: %#v", snapshot)
	}
	model, err := database.Model(ctx, snapshot.ModelID)
	if err != nil {
		t.Fatal(err)
	}
	if model.DisplayName != option.DisplayName || model.ContextWindow != option.MaxContextWindow ||
		!reflect.DeepEqual(model.Capabilities["reasoning_efforts"], []any{"low", "medium", "max"}) {
		t.Fatalf("unexpected Workspace model: %#v", model)
	}
	input.WorkspaceID = fallback.ID
	if _, err := service.CreateTask(ctx, input); err == nil || !strings.Contains(err.Error(), "当前 Workspace 未检测到 Codex 模型") {
		t.Fatalf("model from another Workspace was not rejected: %v", err)
	}
	input.WireModel = domain.CodexDefaultWireModel
	task, err = service.CreateTask(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err = database.RuntimeSnapshot(ctx, task.RuntimeConfigSnapshotID)
	if err != nil || !snapshot.UsesWorkspaceCodexLogin() || snapshot.WireModel != domain.CodexDefaultWireModel ||
		snapshot.ModelID != domain.OfficialCodexModelID("", domain.CodexDefaultWireModel) {
		t.Fatalf("default Workspace snapshot = %#v, err = %v", snapshot, err)
	}

	otherOption := option
	otherOption.DisplayName = "Other Workspace GPT"
	fallback.Capabilities = map[string]any{"codex": map[string]any{"status": "ready", "auth_status": "logged_in", "models": []domain.CodexModelOption{otherOption}}}
	if err := database.UpdateWorkspaceDetection(ctx, fallback); err != nil {
		t.Fatal(err)
	}
	otherModel, _, _, err := service.resolveRuntimeSelection(ctx, runtimeSelectionInput{
		WorkspaceID: fallback.ID, ModelSource: domain.ModelSourceOfficial, AccountMode: domain.AccountModeWorkspace, WireModel: option.WireModel,
	})
	if err != nil || otherModel.ID == model.ID || otherModel.DisplayName != otherOption.DisplayName {
		t.Fatalf("same wire model on a different Workspace = %#v, err = %v", otherModel, err)
	}
}

func TestOfficialCodexWorkspaceSelectionFailsClosedUnlessLoggedIn(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if err := database.CreateProject(ctx, domain.Project{ID: "project", Name: "Project", ProjectType: "folder"}); err != nil {
		t.Fatal(err)
	}
	option := domain.CodexModelOption{WireModel: "gpt-detected", DisplayName: "Detected GPT"}
	managedAccount := domain.CodexAccount{
		ID: "account-managed", Label: "Managed Codex", Status: "ready", CredentialConfigured: true,
		AvailableModels: []domain.CodexModelOption{{WireModel: "gpt-managed", DisplayName: "Managed GPT"}},
	}
	if err := database.UpsertCodexAccount(ctx, managedAccount); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		id           string
		capabilities map[string]any
		wantErr      string
	}{
		{
			id:           "ws-not-logged-in",
			capabilities: map[string]any{"codex": map[string]any{"status": "ready", "auth_status": "not_logged_in", "models": []domain.CodexModelOption{option}}},
			wantErr:      "Codex 工作区未登录",
		},
		{
			id:           "ws-unknown-error",
			capabilities: map[string]any{"codex": map[string]any{"status": "ready", "auth_status": "unknown", "auth_error": "检测 Codex CLI 登录状态超时"}},
			wantErr:      "检测 Codex CLI 登录状态超时",
		},
		{
			id:           "ws-missing-auth-status",
			capabilities: map[string]any{"codex": map[string]any{"status": "ready", "models": []domain.CodexModelOption{option}}},
			wantErr:      "请刷新 Workspace 状态",
		},
		{
			id:           "ws-undetected",
			capabilities: map[string]any{},
			wantErr:      "请刷新 Workspace 状态",
		},
	}
	service := NewService(database, nil, nil)
	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			ws := domain.Workspace{
				ID: tc.id, ProjectID: "project", Name: tc.id, RootPath: t.TempDir(),
				Capabilities: tc.capabilities,
			}
			if err := database.CreateWorkspace(ctx, ws); err != nil {
				t.Fatal(err)
			}
			for _, wireModel := range []string{"", domain.CodexDefaultWireModel, option.WireModel} {
				_, _, _, err := service.resolveRuntimeSelection(ctx, runtimeSelectionInput{
					WorkspaceID: ws.ID, Backend: "codex", ModelSource: domain.ModelSourceOfficial,
					AccountMode: domain.AccountModeWorkspace, WireModel: wireModel,
				})
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("wireModel=%q: err = %v, want substring %q", wireModel, err, tc.wantErr)
				}
			}
			model, _, accountID, err := service.resolveRuntimeSelection(ctx, runtimeSelectionInput{
				WorkspaceID: ws.ID, Backend: "codex", ModelSource: domain.ModelSourceOfficial,
				AccountMode: domain.AccountModeManaged, CodexAccountID: managedAccount.ID, WireModel: "gpt-managed",
			})
			if err != nil || accountID != managedAccount.ID || model.WireModel != "gpt-managed" {
				t.Fatalf("managed Codex account must still work on unauthenticated workspace: model=%#v account=%q err=%v", model, accountID, err)
			}
		})
	}
}

func TestAgyExecutionPermissions(t *testing.T) {
	for _, tc := range []struct{ snapshot, want string }{
		{`{"filesystem":"danger-full-access","approval":"never"}`, "danger-full-access"},
		{`{"filesystem":"danger-full-access","approval":"auto"}`, "danger-full-access"},
		{`{"filesystem":"workspace-write","approval":"never"}`, "workspace-write"},
		{`{"filesystem":"workspace-write","approval":"auto"}`, "workspace-write"},
		{`{"filesystem":"danger-full-access"}`, "read-only"},
		{`{"filesystem":"danger-full-access","approval":"on-request"}`, "read-only"},
		{`{"filesystem":"danger-full-access","approval":"untrusted"}`, "read-only"},
		{`{"filesystem":"workspace-write"}`, "read-only"},
		{`{"filesystem":"workspace-write","approval":"on-request"}`, "read-only"},
		{`{"filesystem":"workspace-write","approval":"untrusted"}`, "read-only"},
		{`{"filesystem":"workspace-write","approval":""}`, "read-only"},
		{`{"filesystem":"workspace-write","approval":true}`, "read-only"},
		{`{"filesystem":"read-only","approval":"auto"}`, "read-only"},
		{`{"approval":"auto"}`, "read-only"},
		{`{"filesystem":"unknown","approval":"auto"}`, "read-only"},
		{`{"filesystem":17}`, "read-only"},
		{`{"filesystem":"danger-full-access"`, "read-only"},
	} {
		if got, _ := executionPermissions("agy", tc.snapshot); got != tc.want {
			t.Errorf("agy filesystem for %s = %q, want %q", tc.snapshot, got, tc.want)
		}
	}
}

func TestAgyNativeRuntimeSnapshot(t *testing.T) {
	ctx := context.Background()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	service := NewService(database, nil, nil)
	for _, wireModel := range []string{"default", "model-discovered-by-acp"} {
		model, group, account, err := service.resolveRuntimeSelection(ctx, runtimeSelectionInput{
			Backend: "agy", ModelSource: domain.ModelSourceAgyNative, WireModel: wireModel,
		})
		if err != nil {
			t.Fatal(err)
		}
		if model.Source != domain.ModelSourceAgyNative || model.Backend != "agy" ||
			model.WireAPI != "acp" || model.WireModel != wireModel ||
			group.ID != domain.AgyNativeEnvGroupID || len(group.Environment)+len(group.SecretRefs) != 0 || account != "" {
			t.Fatal("agy runtime was not resolved as a credential-free host login")
		}
		snapshot := domain.RuntimeConfigSnapshot{
			Backend: model.Backend, ModelID: model.ID, WireModel: wireModel, EnvGroupID: group.ID,
		}
		choice, err := service.deriveModelSelection(ctx, "", "", "", "", "", "", snapshot)
		if err != nil || choice.ModelSource != domain.ModelSourceAgyNative ||
			choice.Backend != "agy" || choice.WireModel != wireModel {
			t.Fatalf("snapshot did not preserve the agy model: %+v, %v", choice, err)
		}
	}
}

func TestClaudeNativeSelectionCreatesSyntheticRuntimeWithoutCredentials(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	service := NewService(database, nil, nil)
	model, envGroup, accountID, err := service.resolveRuntimeSelection(ctx, runtimeSelectionInput{
		Backend: "claude", ModelSource: domain.ModelSourceClaudeNative, WireModel: "sonnet",
	})
	if err != nil {
		t.Fatal(err)
	}
	if model.Source != domain.ModelSourceClaudeNative || model.Backend != "claude" || model.WireModel != "sonnet" {
		t.Fatalf("unexpected native model: %#v", model)
	}
	if envGroup.ID != domain.ClaudeNativeEnvGroupID || envGroup.ProviderID != domain.OfficialClaudeProviderID ||
		len(envGroup.Environment) != 0 || len(envGroup.SecretRefs) != 0 || accountID != "" {
		t.Fatalf("unexpected native runtime: %#v account=%q", envGroup, accountID)
	}
}

func TestClaudeOfficialSelectionUsesDetectedWorkspaceCatalog(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	now := time.Now().UTC()
	if err := database.CreateProject(ctx, domain.Project{
		ID: "project-claude-official", Name: "Claude", ProjectType: "folder", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := database.CreateWorkspace(ctx, domain.Workspace{
		ID: "workspace-claude-official", ProjectID: "project-claude-official",
		Name: "Claude", Locality: "local", Transport: "native",
		RootPath: t.TempDir(), Health: "ready", CreatedAt: now, UpdatedAt: now,
		Capabilities: map[string]any{"claude": map[string]any{
			"status": "ready", "auth_status": "logged_in",
			"models": []domain.ClaudeModelOption{{
				WireModel: "opus[1m]", ResolvedModel: "claude-opus-5[1m]", DisplayName: "Opus",
				SupportsEffort: true, SupportedEffortLevels: []string{"low", "medium", "high", "xhigh", "max"},
				SupportsFastMode: true,
			}},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	service := NewService(database, nil, nil)
	model, _, _, err := service.resolveRuntimeSelection(ctx, runtimeSelectionInput{
		WorkspaceID: "workspace-claude-official", Backend: "claude",
		ModelSource: domain.ModelSourceClaudeNative, WireModel: "opus[1m]",
	})
	if err != nil {
		t.Fatal(err)
	}
	if model.DisplayName != "Opus" || model.Capabilities["resolved_model"] != "claude-opus-5[1m]" ||
		model.Capabilities["supports_fast_mode"] != true {
		t.Fatalf("unexpected detected Claude model: %#v", model)
	}
}

func TestCodexStreamSettingsValidation(t *testing.T) {
	t.Parallel()
	for _, item := range []struct {
		idle    int
		retries int
		valid   bool
	}{
		{idle: 0, retries: 0, valid: true},
		{idle: 30000, retries: 1, valid: true},
		{idle: 120000, retries: 2, valid: true},
		{idle: 1800000, retries: 10, valid: true},
		{idle: 29999, retries: 2},
		{idle: 1800001, retries: 2},
		{idle: 120000, retries: -1},
		{idle: 120000, retries: 11},
	} {
		err := validateCodexStreamSettings(item.idle, item.retries)
		if (err == nil) != item.valid {
			t.Fatalf("idle=%d retries=%d valid=%t err=%v", item.idle, item.retries, item.valid, err)
		}
	}
}

func TestUpdateAgentConfigSwitchesOfficialToLegacySyncedEnvModel(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	now := time.Now().UTC()
	project := domain.Project{ID: "project-switch-env", Name: "Switch env", ProjectType: "folder", CreatedAt: now, UpdatedAt: now}
	workspace := domain.Workspace{
		ID: "workspace-switch-env", ProjectID: project.ID, Name: "Switch env", Locality: "local",
		Transport: "native", RootPath: t.TempDir(), SSHPort: 22, Health: "ready", CreatedAt: now, UpdatedAt: now,
	}
	account := domain.CodexAccount{
		ID: "account-switch-env", Status: "ready", CredentialRef: "codex/account/auth", CredentialConfigured: true,
		AvailableModels: []domain.CodexModelOption{{WireModel: "gpt-official", DisplayName: "Official"}}, CreatedAt: now, UpdatedAt: now,
	}
	envGroup := domain.EnvGroup{
		ID: "env-switch-env", Name: "Gateway / gpt-env", ProviderID: "gateway", Backend: "codex", Revision: 3,
		Environment: map[string]string{"OPENAI_MODEL": "gpt-env"}, SecretRefs: map[string]string{}, CreatedAt: now, UpdatedAt: now,
	}
	// Legacy sync payloads omitted this association even though the matching env
	// group was present on the receiving device.
	envModel := domain.Model{
		ID: "model-switch-env", DisplayName: "Env", ProviderID: "gateway", Source: domain.ModelSourceProvider,
		Backend: "codex", WireModel: "gpt-env", CreatedAt: now, UpdatedAt: now,
	}
	for _, operation := range []func() error{
		func() error { return database.CreateProject(ctx, project) },
		func() error { return database.CreateWorkspace(ctx, workspace) },
		func() error { return database.UpsertCodexAccount(ctx, account) },
		func() error { return database.UpsertEnvGroup(ctx, envGroup) },
		func() error { return database.UpsertModel(ctx, envModel) },
	} {
		if err := operation(); err != nil {
			t.Fatal(err)
		}
	}
	service := NewService(database, nil, nil)
	task, err := service.CreateTask(ctx, CreateTaskInput{
		ProjectID: project.ID, WorkspaceID: workspace.ID, Title: "Official", Request: "test", Isolation: "inplace",
		Backend: "codex", ModelSource: domain.ModelSourceOfficial, CodexAccountID: account.ID, WireModel: "gpt-official",
		ReasoningEffort: "high", Filesystem: "workspace-write", Approval: "never",
	})
	if err != nil {
		t.Fatal(err)
	}
	agent, err := service.UpdateAgentConfig(ctx, task.ID, "main", UpdateAgentConfigInput{
		Backend: "codex", ModelSource: "env", ModelID: envModel.ID,
		StreamIdleTimeoutMS: intPointer(90000), StreamMaxRetries: intPointer(3),
	})
	if err != nil {
		t.Fatal(err)
	}
	if agent.ModelSource != domain.ModelSourceProvider || agent.ModelID != envModel.ID || agent.CodexAccountID != "" {
		t.Fatalf("agent did not switch to env runtime: %#v", agent)
	}
	snapshot, err := database.RuntimeSnapshot(ctx, agent.RuntimeConfigSnapshotID)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.EnvGroupID != envGroup.ID || snapshot.EnvGroupRevision != envGroup.Revision || snapshot.CodexAccountID != "" {
		t.Fatalf("unexpected env runtime snapshot: %#v", snapshot)
	}
	if snapshot.StreamIdleTimeoutMS != 90000 || snapshot.StreamMaxRetries != 3 ||
		agent.StreamIdleTimeoutMS != 90000 || agent.StreamMaxRetries != 3 {
		t.Fatalf("stream settings were not exposed by agent runtime: snapshot=%#v agent=%#v", snapshot, agent)
	}
	agent, err = service.UpdateAgentConfig(ctx, task.ID, "main", UpdateAgentConfigInput{
		StreamIdleTimeoutMS: intPointer(0), StreamMaxRetries: intPointer(0),
	})
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err = database.RuntimeSnapshot(ctx, agent.RuntimeConfigSnapshotID)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.StreamIdleTimeoutMS != 0 || snapshot.StreamMaxRetries != 0 {
		t.Fatalf("zero stream settings must preserve Codex defaults: %#v", snapshot)
	}
	repaired, err := database.Model(ctx, envModel.ID)
	if err != nil {
		t.Fatal(err)
	}
	if repaired.DefaultEnvGroupID != envGroup.ID {
		t.Fatalf("default env group was not repaired: %#v", repaired)
	}
}

func TestEnvModelRepairCreatesDedicatedGroupInsteadOfUsingDifferentModel(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	now := time.Now().UTC()
	provider := domain.Provider{
		ID: "gateway", Name: "Gateway", BaseURL: "https://gateway.test/v1", CreatedAt: now, UpdatedAt: now,
	}
	group := domain.EnvGroup{
		ID: "env-other-model", Name: "Gateway / other", ProviderID: provider.ID, Backend: "codex", Revision: 1,
		Environment: map[string]string{"OPENAI_MODEL": "other-model"}, CreatedAt: now, UpdatedAt: now,
	}
	model := domain.Model{
		ID: "model-missing-group", DisplayName: "Requested", ProviderID: provider.ID, Backend: "codex",
		WireModel: "requested-model", WireAPI: "responses", CreatedAt: now, UpdatedAt: now,
	}
	for _, operation := range []func() error{
		func() error { return database.UpsertProvider(ctx, provider) },
		func() error { return database.UpsertEnvGroup(ctx, group) },
		func() error { return database.UpsertModel(ctx, model) },
	} {
		if err := operation(); err != nil {
			t.Fatal(err)
		}
	}
	service := NewService(database, nil, nil)
	_, envGroup, _, err := service.resolveRuntimeSelection(ctx, runtimeSelectionInput{
		Backend: "codex", ModelSource: "env", ModelID: model.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	stored, err := database.Model(ctx, model.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.DefaultEnvGroupID == "" || stored.DefaultEnvGroupID == group.ID {
		t.Fatalf("repair reused a group configured for another model: %#v", stored)
	}
	if envGroup.ID != stored.DefaultEnvGroupID || envGroup.ProviderID != provider.ID ||
		envGroup.Environment["OPENAI_MODEL"] != model.WireModel {
		t.Fatalf("unexpected repaired env group: %#v", envGroup)
	}
}

func TestDefaultModelWireAPI(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		backend, wire, want, wantErr string
	}{
		{" CoDeX ", "", "responses", ""},
		{"claude", " ", "anthropic_messages", ""},
		{"dsh", "", "responses", ""},
		{" DSH ", " CHAT_COMPLETIONS ", "chat", ""},
		{"claude", " Anthropic_Messages ", "anthropic_messages", ""},
		{"codex", " Future ", "", `Codex Backend does not support wire API "future"`},
		{"dsh", " Future ", "", `DSH Backend does not support wire API "future"`},
		{"claude", " Future ", "", "Claude Backend requires Anthropic Messages"},
		{"auto", "chat", "", `unknown model backend "auto"`},
		{"", "", "", `unknown model backend ""`},
		{" Other ", "responses", "", `unknown model backend " Other "`},
	} {
		got, err := defaultModelWireAPI(tc.backend, tc.wire)
		if got != tc.want || (err == nil) != (tc.wantErr == "") || (err != nil && err.Error() != tc.wantErr) {
			t.Errorf("defaultModelWireAPI(%q, %q) = %q, %v; want %q, %q", tc.backend, tc.wire, got, err, tc.want, tc.wantErr)
		}
	}
}

// A backend without a compatible wire can still read or reuse an existing
// group. Only an ambiguous or empty candidate set needs the wire check.
func TestProviderDefaultGroupSelection(t *testing.T) {
	t.Parallel()
	t.Run("codex", func(t *testing.T) { checkDefaultGroupSelection(t, "codex", "") })
	t.Run("paper", func(t *testing.T) { checkDefaultGroupSelection(t, "paper", `unknown model backend "paper"`) })
}

func checkDefaultGroupSelection(t *testing.T, backend, createErr string) {
	t.Helper()
	for _, tc := range []struct {
		name, ref string
		groups    map[string]string // group ID to configured model
		wantID    string            // empty means a new group is required
	}{
		{"referenced", "old", map[string]string{"old": "other", "exact": "demo"}, "old"},
		{"missing", "missing", map[string]string{"exact": "demo"}, "missing"},
		{"exact", "", map[string]string{"generic": "", "exact": "demo"}, "exact"},
		{"generic", "", map[string]string{"generic": "", "other": "different"}, "generic"},
		{"no_reusable", "", map[string]string{"other": "different"}, ""},
		{"multiple_exact", "", map[string]string{"a": "demo", "b": "demo", "generic": ""}, ""},
		{"multiple_generic", "", map[string]string{"a": "", "b": ""}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			db, err := currentSchemaStoreTemplate.Open(ctx, filepath.Join(t.TempDir(), "groups.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			now := time.Now().UTC()
			p := domain.Provider{ID: "p", Name: "Probe", BaseURL: "https://probe.invalid", CreatedAt: now, UpdatedAt: now}
			if err := db.UpsertProvider(ctx, p); err != nil {
				t.Fatal(err)
			}
			for id, wireModel := range tc.groups {
				if err := db.UpsertEnvGroup(ctx, domain.EnvGroup{
					ID: id, Name: id, ProviderID: p.ID, Backend: backend, Revision: 1,
					Environment: map[string]string{"OPENAI_MODEL": wireModel}, CreatedAt: now, UpdatedAt: now,
				}); err != nil {
					t.Fatal(err)
				}
			}
			m := domain.Model{
				ID: "model", DisplayName: "Demo", ProviderID: p.ID, Backend: backend, WireModel: "demo",
				WireAPI: "responses", DefaultEnvGroupID: tc.ref, CreatedAt: now, UpdatedAt: now,
			}
			if err := db.UpsertModel(ctx, m); err != nil {
				t.Fatal(err)
			}
			selected, group, _, selectionErr := NewService(db, nil, nil).resolveRuntimeSelection(ctx, runtimeSelectionInput{
				ModelID: m.ID, ModelSource: domain.ModelSourceProvider, Backend: backend,
			})
			saved, err := db.Model(ctx, m.ID)
			if err != nil {
				t.Fatal(err)
			}
			if tc.ref == "missing" {
				if selectionErr == nil || selectionErr.Error() != "env group: sql: no rows in result set" || saved.DefaultEnvGroupID != tc.ref {
					t.Fatalf("missing reference: err=%v saved=%q", selectionErr, saved.DefaultEnvGroupID)
				}
				return
			}
			if tc.wantID == "" && createErr != "" {
				if selectionErr == nil || selectionErr.Error() != createErr || saved.DefaultEnvGroupID != "" {
					t.Fatalf("creation: err=%v saved=%q", selectionErr, saved.DefaultEnvGroupID)
				}
				return
			}
			if selectionErr != nil || group.ID == "" || selected.DefaultEnvGroupID != group.ID || saved.DefaultEnvGroupID != group.ID {
				t.Fatalf("group=%q selected=%q saved=%q err=%v", group.ID, selected.DefaultEnvGroupID, saved.DefaultEnvGroupID, selectionErr)
			}
			if tc.wantID != "" {
				if group.ID != tc.wantID {
					t.Fatalf("reused %q, want %q", group.ID, tc.wantID)
				}
				return
			}
			if _, reused := tc.groups[group.ID]; reused || group.Backend != backend || group.Environment["CODEX_WIRE_API"] != "responses" || group.Environment["OPENAI_MODEL"] != m.WireModel {
				t.Fatalf("expected new dedicated group, got %q", group.ID)
			}
		})
	}
}
