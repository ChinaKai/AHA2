package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/agentapi"
	"github.com/ChinaKai/AHA2/internal/agyaccount"
	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/claudeaccount"
	"github.com/ChinaKai/AHA2/internal/codexaccount"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/secrets"
	"github.com/ChinaKai/AHA2/internal/store"
)

type catalogTestNoopExecutor struct{}

func (catalogTestNoopExecutor) Execute(context.Context, app.ExecutionRequest, func(app.ExecutionEvent)) (app.ExecutionResult, error) {
	return app.ExecutionResult{Reply: "ok"}, nil
}

func TestPetMCPModelCatalogIDsRouteToCreateAndUpdateWithoutCrossWiring(t *testing.T) {
	ctx := context.Background()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	vault, err := secrets.Open(filepath.Join(t.TempDir(), "secrets.json"))
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	project := domain.Project{
		ID: "project-cat-route", Name: "Catalog Route", ProjectType: "folder",
		KnowledgePolicy: "enabled", CreatedAt: now, UpdatedAt: now,
	}
	workspace := domain.Workspace{
		ID: "ws-cat-route", ProjectID: project.ID, Name: "Catalog WS", Locality: "local",
		Transport: "native", RootPath: t.TempDir(), SSHPort: 22, Health: "ready",
		Capabilities: map[string]any{
			"codex": map[string]any{"status": "ready", "auth_status": "logged_in"},
			"agy":   map[string]any{"status": "ready", "model_ids": []string{"gemini-4-neon-high"}},
		},
		CreatedAt: now, UpdatedAt: now,
	}
	provider := domain.Provider{
		ID: "provider-cat-route", Name: "Gateway", BaseURL: "https://gateway.test/v1",
		AuthStyle: "bearer", CredentialRef: "provider/cat-route", CredentialConfigured: true,
		CreatedAt: now, UpdatedAt: now,
	}
	envGroup := domain.EnvGroup{
		ID: "env-cat-route", Name: "Gateway / gpt-env", ProviderID: provider.ID, Backend: "codex", Revision: 1,
		Environment: map[string]string{"OPENAI_MODEL": "gpt-env"}, SecretRefs: map[string]string{},
		CreatedAt: now, UpdatedAt: now,
	}
	baseModel := domain.Model{
		ID: "model-cat-base", DisplayName: "Env Base", ProviderID: provider.ID, Source: domain.ModelSourceProvider,
		Backend: "codex", WireModel: "gpt-env", WireAPI: "responses", DefaultEnvGroupID: envGroup.ID,
		CreatedAt: now, UpdatedAt: now,
	}

	codexA := domain.CodexAccount{
		ID: "codex-route-a", Label: "Codex A", Email: "route-a@corp.test",
		Status: "ready", CredentialRef: "codex/route-a", CredentialConfigured: true,
		AvailableModels: []domain.CodexModelOption{{WireModel: "gpt-6.3-astra", DisplayName: "GPT-6.3-Astra"}},
		CreatedAt:       now, UpdatedAt: now, LastUsedAt: now,
	}
	codexB := domain.CodexAccount{
		ID: "codex-route-b", Label: "Codex B", Email: "route-b@corp.test",
		Status: "ready", CredentialRef: "codex/route-b", CredentialConfigured: true,
		AvailableModels: []domain.CodexModelOption{{WireModel: "gpt-6.3-astra", DisplayName: "GPT-6.3-Astra"}},
		CreatedAt:       now, UpdatedAt: now, LastUsedAt: now.Add(-time.Minute),
	}
	codexDisabled := domain.CodexAccount{
		ID: "codex-route-disabled", Label: "Codex Disabled", Email: "route-disabled@corp.test",
		Status: "disabled", CredentialRef: "codex/route-disabled", CredentialConfigured: true,
		AvailableModels: []domain.CodexModelOption{{WireModel: "gpt-6.3-astra", DisplayName: "GPT-6.3-Astra"}},
		CreatedAt:       now, UpdatedAt: now, LastUsedAt: now.Add(-2 * time.Minute),
	}

	modelA := domain.Model{
		ID: domain.OfficialCodexModelID(codexA.ID, "gpt-6.3-astra"), DisplayName: "GPT-6.3-Astra",
		ProviderID: domain.OfficialCodexProviderID, Source: domain.ModelSourceOfficial,
		CodexAccountID: codexA.ID, Backend: "codex", WireModel: "gpt-6.3-astra", WireAPI: "responses",
		CreatedAt: now, UpdatedAt: now,
	}
	modelB := domain.Model{
		ID: domain.OfficialCodexModelID(codexB.ID, "gpt-6.3-astra"), DisplayName: "GPT-6.3-Astra",
		ProviderID: domain.OfficialCodexProviderID, Source: domain.ModelSourceOfficial,
		CodexAccountID: codexB.ID, Backend: "codex", WireModel: "gpt-6.3-astra", WireAPI: "responses",
		CreatedAt: now, UpdatedAt: now,
	}
	modelDisabled := domain.Model{
		ID: domain.OfficialCodexModelID(codexDisabled.ID, "gpt-6.3-astra"), DisplayName: "GPT-6.3-Astra",
		ProviderID: domain.OfficialCodexProviderID, Source: domain.ModelSourceOfficial,
		CodexAccountID: codexDisabled.ID, Backend: "codex", WireModel: "gpt-6.3-astra", WireAPI: "responses",
		CreatedAt: now, UpdatedAt: now,
	}
	agyModel := domain.Model{
		ID: domain.AgyNativeModelID("gemini-4-neon-high"), DisplayName: "Antigravity CLI / gemini-4-neon-high",
		ProviderID: domain.AgyNativeProviderID, Source: domain.ModelSourceAgyNative,
		Backend: "agy", WireModel: "gemini-4-neon-high", WireAPI: "acp",
		CreatedAt: now, UpdatedAt: now,
	}

	for _, op := range []func() error{
		func() error { return database.CreateProject(ctx, project) },
		func() error { return database.CreateWorkspace(ctx, workspace) },
		func() error { return database.UpsertProvider(ctx, provider) },
		func() error { return database.UpsertEnvGroup(ctx, envGroup) },
		func() error { return database.UpsertModel(ctx, baseModel) },
		func() error { return database.UpsertCodexAccount(ctx, codexA) },
		func() error { return database.UpsertCodexAccount(ctx, codexB) },
		func() error { return database.UpsertCodexAccount(ctx, codexDisabled) },
		func() error { return database.UpsertModel(ctx, modelA) },
		func() error { return database.UpsertModel(ctx, modelB) },
		func() error { return database.UpsertModel(ctx, modelDisabled) },
		func() error { return database.UpsertModel(ctx, agyModel) },
	} {
		if err := op(); err != nil {
			t.Fatal(err)
		}
	}

	seedAgy := func(id, email, label string, withCred bool) domain.AgyAccount {
		t.Helper()
		item := domain.AgyAccount{
			ID: id, Email: email, Label: label, Status: domain.AgyAccountActive,
			CredentialRef: "agy-account/" + id + "/token", CredentialConfigured: withCred,
			CreatedAt: now, UpdatedAt: now,
		}
		if withCred {
			tok := fmt.Sprintf(`{"token":{"access_token":"tok-%s","refresh_token":"ref-%s","token_type":"Bearer","expiry":"2027-12-04T10:00:00Z"},"auth_method":"oauth-personal","id_token_email":%q}`, id, id, email)
			if err := vault.PutAgyCredential(item.CredentialRef, tok); err != nil {
				t.Fatal(err)
			}
		}
		if err := database.InsertAgyAccount(ctx, item); err != nil {
			t.Fatal(err)
		}
		return item
	}
	agyA := seedAgy("agy-route-a", "agy-route-a@corp.test", "Agy Route A", true)
	agyB := seedAgy("agy-route-b", "agy-route-b@corp.test", "Agy Route B", true)
	agyNoCred := seedAgy("agy-route-nocred", "agy-route-nocred@corp.test", "Agy No Cred", false)

	claudeRoute := domain.ClaudeAccount{
		ID: "claude-route-a", Label: "Claude Route (claude-route@corp.test)", Email: "claude-route@corp.test",
		Status: "ready", CredentialRef: "claude-account/claude-route-a/token", CredentialConfigured: true,
		CreatedAt: now, UpdatedAt: now,
	}
	if err := vault.PutClaudeCredential(claudeRoute.CredentialRef, `{"claudeAiOauth":{"accessToken":"claude-route-secret","refreshToken":"claude-route-refresh","expiresAt":4102444800000}}`); err != nil {
		t.Fatal(err)
	}
	if err := database.InsertClaudeAccount(ctx, claudeRoute); err != nil {
		t.Fatal(err)
	}

	service := app.NewService(database, vault, catalogTestNoopExecutor{})
	t.Cleanup(func() { _ = service.Shutdown(context.Background()) })
	service.SetCodexAccountManager(codexaccount.New(ctx, database, vault, "", "codex"))
	agyMgr := agyaccount.New(database, vault, nil)
	agyMgr.SetLocalTokenReader(func() ([]byte, error) { return nil, agyaccount.ErrLocalUnavailable })
	service.SetAgyAccountManager(agyMgr)
	service.SetClaudeAccountManager(claudeaccount.New(ctx, database, vault, "", nil))

	setPetPerms := func(view, create, manageModels bool) {
		t.Helper()
		if _, err := service.UpdateOwnerPetSettings(ctx, app.PetSettingsInput{
			Enabled: true, ChatModelID: baseModel.ID, Actions: []string{"walk"},
			IdleMinutes: 5, QuietStart: 22, QuietEnd: 8, HourlyLimit: 2,
			AllowViewTasks: &view, AllowCreateTasks: &create, AllowManageModels: &manageModels,
		}); err != nil {
			t.Fatal(err)
		}
	}

	capabilities := agentapi.NewCapabilities()
	petToken, err := capabilities.Issue(domain.PetTaskID, "main", "turn-pet-cat", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	otherToken, err := capabilities.Issue("task-other", "main", "turn-other", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	server := New(Config{Store: database, App: service, AgentCapabilities: capabilities})

	// 1. Permission boundary through the real HTTP MCP route: all 4 (view_tasks, manage_models)
	// combinations + same-session revocation.
	setPetPerms(false, false, false)
	if res := callPetMCPTool(t, server, "", "aha_model", `{"action":"catalog"}`); res.Status != 401 {
		t.Fatalf("missing token status = %d, want 401", res.Status)
	}
	if res := callPetMCPTool(t, server, otherToken, "aha_model", `{"action":"catalog"}`); res.Status != 403 {
		t.Fatalf("non-pet token status = %d, want 403", res.Status)
	}
	if res := callPetMCPTool(t, server, petToken, "aha_model", `{"action":"catalog"}`); res.Status != 200 || !res.IsError {
		t.Fatalf("(view=false,manage_models=false) should fail tool call: %+v", res)
	}
	setPetPerms(false, false, true)
	if res := callPetMCPTool(t, server, petToken, "aha_model", `{"action":"catalog"}`); res.Status != 200 || !res.IsError {
		t.Fatalf("(view=false,manage_models=true) should still fail tool call: %+v", res)
	}

	// (view=true, manage_models=false): legacy catalog & legacy Claude fields only;
	// no codex_accounts, agy_accounts, model bindings or quota details.
	assertViewOnlyResponse := func(label string) {
		t.Helper()
		res := callPetMCPTool(t, server, petToken, "aha_model", `{"action":"catalog"}`)
		if res.Status != 200 || res.IsError {
			t.Fatalf("%s failed: %+v", label, res)
		}
		for _, leak := range []string{"claude-route@corp.test", "claude-route-secret", "route-a@corp.test", "agy-route-a@corp.test", "tok-agy-route-a", "credential_ref", `"codex_accounts"`, `"agy_accounts"`, `"codex_account_id"`, `"account_mode"`, `"account_scope"`, `"account_binding_status"`, `"quota"`} {
			if strings.Contains(res.Text, leak) {
				t.Fatalf("%s leaked %q:\n%s", label, leak, res.Text)
			}
		}
		var body map[string]any
		if err := json.Unmarshal([]byte(res.Text), &body); err != nil {
			t.Fatalf("%s decode: %v", label, err)
		}
		claudeList, ok := body["claude_accounts"].([]any)
		if !ok || len(claudeList) != 1 {
			t.Fatalf("%s lost legacy claude_accounts: %s", label, res.Text)
		}
		c0 := claudeList[0].(map[string]any)
		if c0["id"] != claudeRoute.ID || c0["label"] != "Claude Route" || c0["status"] != "ready" {
			t.Fatalf("%s legacy claude account mismatch: %v", label, c0)
		}
		if len(c0) != 3 {
			t.Fatalf("%s legacy claude account exposed extra fields: %v", label, c0)
		}
	}
	setPetPerms(true, false, false)
	assertViewOnlyResponse("initial view-only")

	// 2. Enable both view_tasks and manage_models -> full managed details appear.
	setPetPerms(true, true, true)
	catRes := callPetMCPTool(t, server, petToken, "aha_model", `{"action":"catalog"}`)
	if catRes.Status != 200 || catRes.IsError {
		t.Fatalf("catalog call failed: %+v", catRes)
	}
	for _, leak := range []string{"route-a@corp.test", "route-b@corp.test", "agy-route-a@corp.test", "claude-route@corp.test", "claude-route-secret", "tok-agy-route-a", "credential_ref"} {
		if strings.Contains(catRes.Text, leak) {
			t.Fatalf("catalog HTTP MCP response leaked %q", leak)
		}
	}

	// Same-session live revocation: revoking manage_models immediately hides new details on the same petToken;
	// revoking view_tasks immediately rejects the same petToken.
	setPetPerms(true, true, false)
	assertViewOnlyResponse("same-session manage_models revoked")
	setPetPerms(false, true, false)
	if res := callPetMCPTool(t, server, petToken, "aha_model", `{"action":"catalog"}`); res.Status != 200 || !res.IsError {
		t.Fatalf("same-session view_tasks revocation did not take effect: %+v", res)
	}

	// Restore permissions for create/update routing checks.
	setPetPerms(true, true, true)

	var catalog struct {
		Models []struct {
			ID                   string `json:"id"`
			DisplayName          string `json:"display_name"`
			CodexAccountID       string `json:"codex_account_id"`
			AccountBindingStatus string `json:"account_binding_status"`
		} `json:"models"`
		CodexAccounts []struct {
			ID    string `json:"id"`
			Label string `json:"label"`
			Ready bool   `json:"ready"`
		} `json:"codex_accounts"`
		AgyAccounts []struct {
			ID    string `json:"id"`
			Label string `json:"label"`
			Ready bool   `json:"ready"`
		} `json:"agy_accounts"`
	}
	if err := json.Unmarshal([]byte(catRes.Text), &catalog); err != nil {
		t.Fatalf("unmarshal catalog: %v\n%s", err, catRes.Text)
	}

	var modelIDForCodexA, modelIDForCodexB string
	for _, m := range catalog.Models {
		if m.DisplayName == "GPT-6.3-Astra" && m.CodexAccountID == codexA.ID && m.AccountBindingStatus == "ready" {
			modelIDForCodexA = m.ID
		}
		if m.DisplayName == "GPT-6.3-Astra" && m.CodexAccountID == codexB.ID && m.AccountBindingStatus == "ready" {
			modelIDForCodexB = m.ID
		}
	}
	if modelIDForCodexA == "" || modelIDForCodexB == "" || modelIDForCodexA == modelIDForCodexB {
		t.Fatalf("could not distinguish same-name GPT-6.3-Astra bindings in catalog: A=%q B=%q (%s)", modelIDForCodexA, modelIDForCodexB, catRes.Text)
	}

	var agyIDFromCatalogA, agyIDFromCatalogB, agyIDNoCred string
	for _, acc := range catalog.AgyAccounts {
		switch acc.Label {
		case "Agy Route A":
			if acc.Ready {
				agyIDFromCatalogA = acc.ID
			}
		case "Agy Route B":
			if acc.Ready {
				agyIDFromCatalogB = acc.ID
			}
		case "Agy No Cred":
			if !acc.Ready {
				agyIDNoCred = acc.ID
			}
		}
	}
	if agyIDFromCatalogA != agyA.ID || agyIDFromCatalogB != agyB.ID || agyIDNoCred != agyNoCred.ID {
		t.Fatalf("unexpected agy_accounts projection: %+v", catalog.AgyAccounts)
	}

	snapshotFor := func(taskID string) domain.RuntimeConfigSnapshot {
		t.Helper()
		task, err := database.Task(ctx, taskID)
		if err != nil {
			t.Fatal(err)
		}
		snap, err := database.RuntimeSnapshot(ctx, task.RuntimeConfigSnapshotID)
		if err != nil {
			t.Fatal(err)
		}
		return snap
	}

	// 3. Pass model_id for Codex B (one of 3 same-name models) to aha_create_task -> must bind to Codex B, not Codex A.
	createCodexBArgs, _ := json.Marshal(map[string]any{
		"project_id": project.ID, "workspace_id": workspace.ID,
		"title": "Codex B Task", "request": "use codex B",
		"model_id": modelIDForCodexB, "start": false,
	})
	res := callPetMCPTool(t, server, petToken, "aha_create_task", string(createCodexBArgs))
	if res.Status != 200 || res.IsError {
		t.Fatalf("create task with catalog model B failed: %+v", res)
	}
	var taskCodex domain.Task
	if err := json.Unmarshal([]byte(res.Text), &taskCodex); err != nil || taskCodex.ID == "" {
		t.Fatalf("decode created codex task: %v (%s)", err, res.Text)
	}
	if snap := snapshotFor(taskCodex.ID); snap.CodexAccountID != codexB.ID || snap.AccountMode != domain.AccountModeManaged {
		t.Fatalf("codex task cross-wired: got %+v, want codex_account_id=%s", snap, codexB.ID)
	}

	// 4. Create task with model_source=official + wire_model + codex_account_id from catalog (omitting model_id) -> must bind to Codex A.
	createCodexAArgs, _ := json.Marshal(map[string]any{
		"project_id": project.ID, "workspace_id": workspace.ID,
		"title": "Codex A Direct", "request": "use codex A by account id",
		"model_source": "official", "wire_model": "gpt-6.3-astra",
		"codex_account_id": codexA.ID, "start": false,
	})
	res = callPetMCPTool(t, server, petToken, "aha_create_task", string(createCodexAArgs))
	if res.Status != 200 || res.IsError {
		t.Fatalf("create task with catalog codex_account_id A failed: %+v", res)
	}
	var taskCodexDirect domain.Task
	if err := json.Unmarshal([]byte(res.Text), &taskCodexDirect); err != nil || taskCodexDirect.ID == "" {
		t.Fatalf("decode direct codex task: %v (%s)", err, res.Text)
	}
	if snap := snapshotFor(taskCodexDirect.ID); snap.CodexAccountID != codexA.ID || snap.AccountMode != domain.AccountModeManaged {
		t.Fatalf("direct codex task cross-wired: got %+v, want codex_account_id=%s", snap, codexA.ID)
	}

	// 5. Switch taskCodex from Codex B to Codex A using aha_task_config(update_agent) with only catalog model_id -> must NOT stay on Codex B.
	updateToCodexAArgs, _ := json.Marshal(map[string]any{
		"action": "update_agent",
		"input": map[string]any{
			"task_id":  taskCodex.ID,
			"model_id": modelIDForCodexA,
		},
	})
	res = callPetMCPTool(t, server, petToken, "aha_task_config", string(updateToCodexAArgs))
	if res.Status != 200 || res.IsError {
		t.Fatalf("update_agent to catalog model A failed: %+v", res)
	}
	if snap := snapshotFor(taskCodex.ID); snap.CodexAccountID != codexA.ID || snap.AccountMode != domain.AccountModeManaged {
		t.Fatalf("update_agent cross-wired: got %+v, want codex_account_id=%s", snap, codexA.ID)
	}

	// 6. Create task using catalog agy_account_id B -> switch to Agy A -> switch back to workspace default login.
	createAgyBArgs, _ := json.Marshal(map[string]any{
		"project_id": project.ID, "workspace_id": workspace.ID,
		"title": "Agy B Task", "request": "use agy B",
		"model_source": "agy_native", "wire_model": "gemini-4-neon-high",
		"agy_account_id": agyIDFromCatalogB, "start": false,
	})
	res = callPetMCPTool(t, server, petToken, "aha_create_task", string(createAgyBArgs))
	if res.Status != 200 || res.IsError {
		t.Fatalf("create task with catalog agy B failed: %+v", res)
	}
	var taskAgy domain.Task
	if err := json.Unmarshal([]byte(res.Text), &taskAgy); err != nil || taskAgy.ID == "" {
		t.Fatalf("decode created agy task: %v (%s)", err, res.Text)
	}
	if snap := snapshotFor(taskAgy.ID); snap.AgyAccountID != agyB.ID || snap.AccountMode != domain.AccountModeManaged {
		t.Fatalf("agy task cross-wired: got %+v, want agy_account_id=%s", snap, agyB.ID)
	}

	updateAgyToA, _ := json.Marshal(map[string]any{
		"action": "update_agent",
		"input": map[string]any{
			"task_id":        taskAgy.ID,
			"model_source":   "agy_native",
			"wire_model":     "gemini-4-neon-high",
			"agy_account_id": agyIDFromCatalogA,
		},
	})
	res = callPetMCPTool(t, server, petToken, "aha_task_config", string(updateAgyToA))
	if res.Status != 200 || res.IsError {
		t.Fatalf("update_agent to agy A failed: %+v", res)
	}
	if snap := snapshotFor(taskAgy.ID); snap.AgyAccountID != agyA.ID || snap.AccountMode != domain.AccountModeManaged {
		t.Fatalf("agy switch cross-wired: got %+v, want agy_account_id=%s", snap, agyA.ID)
	}

	updateAgyWorkspace, _ := json.Marshal(map[string]any{
		"action": "update_agent",
		"input": map[string]any{
			"task_id":        taskAgy.ID,
			"model_source":   "agy_native",
			"agy_account_id": "",
		},
	})
	res = callPetMCPTool(t, server, petToken, "aha_task_config", string(updateAgyWorkspace))
	if res.Status != 200 || res.IsError {
		t.Fatalf("update_agent to agy workspace default failed: %+v", res)
	}
	if snap := snapshotFor(taskAgy.ID); snap.AgyAccountID != "" || snap.AccountMode != domain.AccountModeWorkspace {
		t.Fatalf("agy workspace switch failed: got %+v", snap)
	}

	// 7. Unavailable agy account from catalog is rejected (no silent fallback to workspace login).
	createAgyNoCred, _ := json.Marshal(map[string]any{
		"project_id": project.ID, "workspace_id": workspace.ID,
		"title": "Agy NoCred Task", "request": "should reject",
		"model_source": "agy_native", "wire_model": "gemini-4-neon-high",
		"agy_account_id": agyIDNoCred, "start": false,
	})
	if res := callPetMCPTool(t, server, petToken, "aha_create_task", string(createAgyNoCred)); res.Status != 200 || !res.IsError {
		t.Fatalf("unavailable agy account was accepted: %+v", res)
	}
}

func TestPetMCPWorkspaceDefaultCodexModelConsistencyAndWireModelOnlyRouting(t *testing.T) {
	ctx := context.Background()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	vault, err := secrets.Open(filepath.Join(t.TempDir(), "secrets.json"))
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	project := domain.Project{
		ID: "project-ws-m1", Name: "Workspace M1", ProjectType: "folder",
		KnowledgePolicy: "enabled", CreatedAt: now, UpdatedAt: now,
	}
	wsReady := domain.Workspace{
		ID: "ws-m1-ready", ProjectID: project.ID, Name: "WS Ready", Locality: "local",
		Transport: "native", RootPath: t.TempDir(), SSHPort: 22, Health: "ready",
		Capabilities: map[string]any{
			"codex": map[string]any{
				"status": "ready", "auth_status": "logged_in",
				"models": []domain.CodexModelOption{{
					WireModel: "gpt-6.3-astra", DisplayName: "GPT-6.3-Astra",
					ReasoningEfforts: []string{"medium", "high"},
				}},
			},
		},
		CreatedAt: now, UpdatedAt: now,
	}
	wsNoLogin := domain.Workspace{
		ID: "ws-m1-nologin", ProjectID: project.ID, Name: "WS NoLogin", Locality: "local",
		Transport: "native", RootPath: t.TempDir(), SSHPort: 22, Health: "ready",
		Capabilities: map[string]any{
			"codex": map[string]any{"status": "ready", "auth_status": "not_logged_in"},
		},
		CreatedAt: now, UpdatedAt: now,
	}
	wsMissingModel := domain.Workspace{
		ID: "ws-m1-nomodel", ProjectID: project.ID, Name: "WS NoModel", Locality: "local",
		Transport: "native", RootPath: t.TempDir(), SSHPort: 22, Health: "ready",
		Capabilities: map[string]any{
			"codex": map[string]any{
				"status": "ready", "auth_status": "logged_in",
				"models": []domain.CodexModelOption{{WireModel: "gpt-other", DisplayName: "Other"}},
			},
		},
		CreatedAt: now, UpdatedAt: now,
	}
	provider := domain.Provider{
		ID: "provider-m1", Name: "Gateway", BaseURL: "https://gateway.test/v1",
		AuthStyle: "bearer", CredentialRef: "provider/m1", CredentialConfigured: true,
		CreatedAt: now, UpdatedAt: now,
	}
	envGroup := domain.EnvGroup{
		ID: "env-m1", Name: "Gateway / env", ProviderID: provider.ID, Backend: "codex", Revision: 1,
		Environment: map[string]string{"OPENAI_MODEL": "gpt-env"}, SecretRefs: map[string]string{},
		CreatedAt: now, UpdatedAt: now,
	}
	baseModel := domain.Model{
		ID: "model-m1-base", DisplayName: "Env Base", ProviderID: provider.ID, Source: domain.ModelSourceProvider,
		Backend: "codex", WireModel: "gpt-env", WireAPI: "responses", DefaultEnvGroupID: envGroup.ID,
		CreatedAt: now, UpdatedAt: now,
	}
	wsModel := domain.Model{
		ID: domain.WorkspaceCodexModelID(wsReady.ID, "gpt-6.3-astra"), DisplayName: "GPT-6.3-Astra",
		ProviderID: domain.OfficialCodexProviderID, Source: domain.ModelSourceOfficial,
		CodexAccountID: "", Backend: "codex", WireModel: "gpt-6.3-astra", WireAPI: "responses",
		CreatedAt: now, UpdatedAt: now,
	}
	unscopedModel := domain.Model{
		ID: "model-m1-unscoped-official", DisplayName: "GPT-6.3-Astra Unscoped",
		ProviderID: domain.OfficialCodexProviderID, Source: domain.ModelSourceOfficial,
		CodexAccountID: "", Backend: "codex", WireModel: "gpt-6.3-astra", WireAPI: "responses",
		CreatedAt: now, UpdatedAt: now,
	}

	for _, op := range []func() error{
		func() error { return database.CreateProject(ctx, project) },
		func() error { return database.CreateWorkspace(ctx, wsReady) },
		func() error { return database.CreateWorkspace(ctx, wsNoLogin) },
		func() error { return database.CreateWorkspace(ctx, wsMissingModel) },
		func() error { return database.UpsertProvider(ctx, provider) },
		func() error { return database.UpsertEnvGroup(ctx, envGroup) },
		func() error { return database.UpsertModel(ctx, baseModel) },
		func() error { return database.UpsertModel(ctx, wsModel) },
		func() error { return database.UpsertModel(ctx, unscopedModel) },
	} {
		if err := op(); err != nil {
			t.Fatal(err)
		}
	}

	service := app.NewService(database, vault, catalogTestNoopExecutor{})
	t.Cleanup(func() { _ = service.Shutdown(context.Background()) })
	service.SetCodexAccountManager(codexaccount.New(ctx, database, vault, "", "codex"))

	allow := true
	if _, err := service.UpdateOwnerPetSettings(ctx, app.PetSettingsInput{
		Enabled: true, ChatModelID: baseModel.ID, Actions: []string{"walk"},
		IdleMinutes: 5, QuietStart: 22, QuietEnd: 8, HourlyLimit: 2,
		AllowViewTasks: &allow, AllowCreateTasks: &allow, AllowManageModels: &allow,
	}); err != nil {
		t.Fatal(err)
	}

	capabilities := agentapi.NewCapabilities()
	petToken, err := capabilities.Issue(domain.PetTaskID, "main", "turn-pet-m1", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	server := New(Config{Store: database, App: service, AgentCapabilities: capabilities})

	snapshotFor := func(taskID string) domain.RuntimeConfigSnapshot {
		t.Helper()
		task, err := database.Task(ctx, taskID)
		if err != nil {
			t.Fatal(err)
		}
		snap, err := database.RuntimeSnapshot(ctx, task.RuntimeConfigSnapshotID)
		if err != nil {
			t.Fatal(err)
		}
		return snap
	}
	taskCount := func() int {
		t.Helper()
		items, err := database.ListTasks(ctx, project.ID)
		if err != nil {
			t.Fatal(err)
		}
		return len(items)
	}

	// Verify catalog marks wsModel as workspace_default and unscopedModel as account_pool_or_workspace.
	catRes := callPetMCPTool(t, server, petToken, "aha_model", `{"action":"catalog"}`)
	if catRes.Status != 200 || catRes.IsError {
		t.Fatalf("catalog failed: %+v", catRes)
	}
	var cat struct {
		Models []struct {
			ID           string `json:"id"`
			AccountMode  string `json:"account_mode"`
			AccountScope string `json:"account_scope"`
		} `json:"models"`
	}
	if err := json.Unmarshal([]byte(catRes.Text), &cat); err != nil {
		t.Fatal(err)
	}
	seenWS, seenUnscoped := false, false
	for _, m := range cat.Models {
		if m.ID == wsModel.ID {
			seenWS = true
			if m.AccountMode != domain.AccountModeWorkspace || m.AccountScope != "workspace_default" {
				t.Fatalf("wsModel catalog entry = %+v", m)
			}
		}
		if m.ID == unscopedModel.ID {
			seenUnscoped = true
			if m.AccountMode != "" || m.AccountScope != "account_pool_or_workspace" {
				t.Fatalf("unscopedModel catalog entry = %+v, must not guess workspace", m)
			}
		}
	}
	if !seenWS || !seenUnscoped {
		t.Fatalf("missing catalog entries: ws=%v unscoped=%v", seenWS, seenUnscoped)
	}

	createWithWSModel := func(title, wsID string, extra map[string]any) petMCPAgentCallResult {
		t.Helper()
		body := map[string]any{
			"project_id": project.ID, "workspace_id": wsID,
			"title": title, "request": "test workspace default",
			"model_id": wsModel.ID, "start": false,
		}
		for k, v := range extra {
			body[k] = v
		}
		raw, _ := json.Marshal(body)
		return callPetMCPTool(t, server, petToken, "aha_create_task", string(raw))
	}

	// Case 1: 0 managed Codex accounts -> wsModel creates task on workspace default login.
	res := createWithWSModel("WS 0 accounts", wsReady.ID, nil)
	if res.Status != 200 || res.IsError {
		t.Fatalf("0 managed accounts wsModel create failed: %+v", res)
	}
	var task0 domain.Task
	if err := json.Unmarshal([]byte(res.Text), &task0); err != nil || task0.ID == "" {
		t.Fatalf("decode task0: %v (%s)", err, res.Text)
	}
	if snap := snapshotFor(task0.ID); snap.AccountMode != domain.AccountModeWorkspace || snap.CodexAccountID != "" || snap.WireModel != "gpt-6.3-astra" {
		t.Fatalf("0 accounts snapshot = %+v, want workspace default", snap)
	}

	// Case 2: 1 managed Codex account A -> wsModel must STILL stay on workspace default login, not fall onto A.
	codexA := domain.CodexAccount{
		ID: "codex-m1-a", Label: "Codex A", Status: "ready", CredentialConfigured: true,
		AvailableModels: []domain.CodexModelOption{
			{WireModel: "gpt-6.3-astra", DisplayName: "GPT-6.3-Astra", ReasoningEfforts: []string{"medium", "high"}},
			{WireModel: "gpt-solo-wire", DisplayName: "GPT Solo", ReasoningEfforts: []string{"high"}},
		},
		CreatedAt: now, UpdatedAt: now, LastUsedAt: now,
	}
	codexDisabled := domain.CodexAccount{
		ID: "codex-m1-disabled", Label: "Codex Disabled", Status: "disabled", CredentialConfigured: true,
		AvailableModels: []domain.CodexModelOption{
			{WireModel: "gpt-solo-wire", DisplayName: "GPT Solo"},
		},
		CreatedAt: now, UpdatedAt: now,
	}
	if err := database.UpsertCodexAccount(ctx, codexA); err != nil {
		t.Fatal(err)
	}
	if err := database.UpsertCodexAccount(ctx, codexDisabled); err != nil {
		t.Fatal(err)
	}

	res = createWithWSModel("WS 1 account", wsReady.ID, nil)
	if res.Status != 200 || res.IsError {
		t.Fatalf("1 managed account wsModel create failed: %+v", res)
	}
	var task1 domain.Task
	if err := json.Unmarshal([]byte(res.Text), &task1); err != nil || task1.ID == "" {
		t.Fatalf("decode task1: %v (%s)", err, res.Text)
	}
	if snap := snapshotFor(task1.ID); snap.AccountMode != domain.AccountModeWorkspace || snap.CodexAccountID != "" {
		t.Fatalf("1 account wsModel fell onto managed account: %+v", snap)
	}

	// M3 single candidate via real MCP route: official + wire_model only (no model_id, no codex_account_id).
	soloArgs, _ := json.Marshal(map[string]any{
		"project_id": project.ID, "workspace_id": wsReady.ID,
		"title": "Official Solo Wire", "request": "single candidate",
		"model_source": "official", "wire_model": "gpt-solo-wire", "start": false,
	})
	res = callPetMCPTool(t, server, petToken, "aha_create_task", string(soloArgs))
	if res.Status != 200 || res.IsError {
		t.Fatalf("official wire_model-only single candidate failed: %+v", res)
	}
	var taskSolo domain.Task
	if err := json.Unmarshal([]byte(res.Text), &taskSolo); err != nil || taskSolo.ID == "" {
		t.Fatalf("decode taskSolo: %v (%s)", err, res.Text)
	}
	if snap := snapshotFor(taskSolo.ID); snap.AccountMode != domain.AccountModeManaged || snap.CodexAccountID != codexA.ID || snap.WireModel != "gpt-solo-wire" {
		t.Fatalf("solo wire snapshot = %+v, want codexA", snap)
	}

	// Case 3: 2 managed Codex accounts A and B -> wsModel must STILL succeed on workspace default login (no ambiguity).
	codexB := domain.CodexAccount{
		ID: "codex-m1-b", Label: "Codex B", Status: "ready", CredentialConfigured: true,
		AvailableModels: []domain.CodexModelOption{
			{WireModel: "gpt-6.3-astra", DisplayName: "GPT-6.3-Astra", ReasoningEfforts: []string{"medium", "high"}},
		},
		CreatedAt: now, UpdatedAt: now, LastUsedAt: now.Add(-time.Minute),
	}
	if err := database.UpsertCodexAccount(ctx, codexB); err != nil {
		t.Fatal(err)
	}

	res = createWithWSModel("WS 2 accounts", wsReady.ID, nil)
	if res.Status != 200 || res.IsError {
		t.Fatalf("2 managed accounts wsModel create failed: %+v", res)
	}
	var task2 domain.Task
	if err := json.Unmarshal([]byte(res.Text), &task2); err != nil || task2.ID == "" {
		t.Fatalf("decode task2: %v (%s)", err, res.Text)
	}
	if snap := snapshotFor(task2.ID); snap.AccountMode != domain.AccountModeWorkspace || snap.CodexAccountID != "" {
		t.Fatalf("2 accounts wsModel snapshot = %+v, want workspace default", snap)
	}

	// M3 ambiguous via real MCP route: official + wire_model only (no model_id, no codex_account_id) with 2 ready accounts -> must reject without creating Task.
	beforeAmbiguous := taskCount()
	ambigArgs, _ := json.Marshal(map[string]any{
		"project_id": project.ID, "workspace_id": wsReady.ID,
		"title": "Official Ambiguous Wire", "request": "two candidates",
		"model_source": "official", "wire_model": "gpt-6.3-astra", "start": false,
	})
	if res := callPetMCPTool(t, server, petToken, "aha_create_task", string(ambigArgs)); res.Status != 200 || !res.IsError || !strings.Contains(res.Text, "多个") {
		t.Fatalf("official wire_model-only ambiguous must fail explicitly: %+v", res)
	}
	if got := taskCount(); got != beforeAmbiguous {
		t.Fatalf("ambiguous wire_model-only created a task: before=%d after=%d", beforeAmbiguous, got)
	}

	// Unscoped non-workspace official row must NOT be guessed as workspace default -> still rejected as ambiguous.
	unscopedArgs, _ := json.Marshal(map[string]any{
		"project_id": project.ID, "workspace_id": wsReady.ID,
		"title": "Unscoped Ambiguous", "request": "unscoped row",
		"model_id": unscopedModel.ID, "start": false,
	})
	if res := callPetMCPTool(t, server, petToken, "aha_create_task", string(unscopedArgs)); res.Status != 200 || !res.IsError || !strings.Contains(res.Text, "多个") {
		t.Fatalf("unscoped official row must remain ambiguous: %+v", res)
	}
	if got := taskCount(); got != beforeAmbiguous {
		t.Fatalf("unscoped ambiguous created a task: before=%d after=%d", beforeAmbiguous, got)
	}

	// Case 4: Switch from managed Codex B to wsModel via aha_task_config(update_agent) -> must become workspace default, not stay B.
	createBArgs, _ := json.Marshal(map[string]any{
		"project_id": project.ID, "workspace_id": wsReady.ID,
		"title": "Start On B", "request": "managed B",
		"model_source": "official", "wire_model": "gpt-6.3-astra",
		"codex_account_id": codexB.ID, "start": false,
	})
	res = callPetMCPTool(t, server, petToken, "aha_create_task", string(createBArgs))
	if res.Status != 200 || res.IsError {
		t.Fatalf("create task on B failed: %+v", res)
	}
	var taskFromB domain.Task
	if err := json.Unmarshal([]byte(res.Text), &taskFromB); err != nil || taskFromB.ID == "" {
		t.Fatal(res.Text)
	}
	if snap := snapshotFor(taskFromB.ID); snap.CodexAccountID != codexB.ID || snap.AccountMode != domain.AccountModeManaged {
		t.Fatalf("initial B snapshot = %+v", snap)
	}

	switchToWSArgs, _ := json.Marshal(map[string]any{
		"action": "update_agent",
		"input":  map[string]any{"task_id": taskFromB.ID, "model_id": wsModel.ID},
	})
	if res := callPetMCPTool(t, server, petToken, "aha_task_config", string(switchToWSArgs)); res.Status != 200 || res.IsError {
		t.Fatalf("update_agent from B to wsModel failed: %+v", res)
	}
	if snap := snapshotFor(taskFromB.ID); snap.AccountMode != domain.AccountModeWorkspace || snap.CodexAccountID != "" || snap.WireModel != "gpt-6.3-astra" {
		t.Fatalf("update_agent from B to wsModel stayed on managed account: %+v", snap)
	}

	// Case 5: Effort-only update on workspace task preserves workspace mode and updates effort.
	effortOnlyArgs, _ := json.Marshal(map[string]any{
		"action": "update_agent",
		"input":  map[string]any{"task_id": taskFromB.ID, "reasoning_effort": "medium"},
	})
	if res := callPetMCPTool(t, server, petToken, "aha_task_config", string(effortOnlyArgs)); res.Status != 200 || res.IsError {
		t.Fatalf("effort-only update on workspace task failed: %+v", res)
	}
	if snap := snapshotFor(taskFromB.ID); snap.AccountMode != domain.AccountModeWorkspace || snap.CodexAccountID != "" || snap.ReasoningEffort != "medium" {
		t.Fatalf("effort-only snapshot = %+v, want workspace + medium", snap)
	}

	// Case 6: Explicit codex_account_id alongside wsModel honors explicit account (both create and update).
	res = createWithWSModel("WS Explicit A", wsReady.ID, map[string]any{"codex_account_id": codexA.ID})
	if res.Status != 200 || res.IsError {
		t.Fatalf("wsModel + explicit codexA create failed: %+v", res)
	}
	var taskExplicit domain.Task
	if err := json.Unmarshal([]byte(res.Text), &taskExplicit); err != nil || taskExplicit.ID == "" {
		t.Fatal(res.Text)
	}
	if snap := snapshotFor(taskExplicit.ID); snap.AccountMode != domain.AccountModeManaged || snap.CodexAccountID != codexA.ID {
		t.Fatalf("explicit codexA create snapshot = %+v", snap)
	}

	explicitUpdateArgs, _ := json.Marshal(map[string]any{
		"action": "update_agent",
		"input":  map[string]any{"task_id": taskFromB.ID, "model_id": wsModel.ID, "codex_account_id": codexA.ID},
	})
	if res := callPetMCPTool(t, server, petToken, "aha_task_config", string(explicitUpdateArgs)); res.Status != 200 || res.IsError {
		t.Fatalf("wsModel + explicit codexA update failed: %+v", res)
	}
	if snap := snapshotFor(taskFromB.ID); snap.AccountMode != domain.AccountModeManaged || snap.CodexAccountID != codexA.ID {
		t.Fatalf("explicit codexA update snapshot = %+v", snap)
	}

	// Case 7: Explicit account_mode=managed conflict without codex_account_id on wsModel is rejected without mutating snapshot.
	// Move taskFromB back to workspace first, then attempt managed without account_id.
	if res := callPetMCPTool(t, server, petToken, "aha_task_config", string(switchToWSArgs)); res.Status != 200 || res.IsError {
		t.Fatalf("restore workspace failed: %+v", res)
	}
	conflictArgs, _ := json.Marshal(map[string]any{
		"action": "update_agent",
		"input":  map[string]any{"task_id": taskFromB.ID, "model_id": wsModel.ID, "account_mode": "managed"},
	})
	if res := callPetMCPTool(t, server, petToken, "aha_task_config", string(conflictArgs)); res.Status != 200 || !res.IsError {
		t.Fatalf("explicit managed without account_id on wsModel should fail: %+v", res)
	}
	if snap := snapshotFor(taskFromB.ID); snap.AccountMode != domain.AccountModeWorkspace || snap.CodexAccountID != "" {
		t.Fatalf("rejected conflict mutated snapshot: %+v", snap)
	}

	// Case 8: Unavailable workspace login / missing workspace model must reject and must not fall back to managed accounts.
	beforeUnavail := taskCount()
	if res := createWithWSModel("WS NoLogin", wsNoLogin.ID, nil); res.Status != 200 || !res.IsError {
		t.Fatalf("not_logged_in workspace should fail: %+v", res)
	}
	if res := createWithWSModel("WS MissingModel", wsMissingModel.ID, nil); res.Status != 200 || !res.IsError {
		t.Fatalf("workspace missing model should fail: %+v", res)
	}
	if got := taskCount(); got != beforeUnavail {
		t.Fatalf("unavailable workspace still created task: before=%d after=%d", beforeUnavail, got)
	}
}
