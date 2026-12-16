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
