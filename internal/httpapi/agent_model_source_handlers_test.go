package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/claudeaccount"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/secrets"
	"github.com/ChinaKai/AHA2/internal/store"
)

type agentConfigHTTPResponse struct {
	OK      bool   `json:"ok"`
	Status  string `json:"status"`
	Changed bool   `json:"changed"`
	Error   string `json:"error"`
	Message string `json:"message"`
}

func patchAgentConfigForTest(t *testing.T, server *Server, taskID, agentID string, payload any) (int, agentConfigHTTPResponse) {
	t.Helper()
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPatch, "/api/v1/tasks/"+taskID+"/agents/"+agentID, strings.NewReader(string(body)))
	request.SetPathValue("id", taskID)
	request.SetPathValue("agent", agentID)
	recorder := httptest.NewRecorder()
	server.updateAgentConfig(recorder, request)
	var response agentConfigHTTPResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode response: %v (%s)", err, recorder.Body.String())
	}
	return recorder.Code, response
}

func TestUpdateAgentConfigHTTPReportsSourceChangesAndRejections(t *testing.T) {
	ctx := context.Background()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	now := time.Now().UTC()
	project := domain.Project{ID: "project-http-source", Name: "HTTP source", ProjectType: "folder", CreatedAt: now, UpdatedAt: now}
	workspace := domain.Workspace{
		ID: "workspace-http-source", ProjectID: project.ID, Name: "HTTP source", Locality: "local",
		Transport: "native", RootPath: t.TempDir(), SSHPort: 22, Health: "ready",
		Capabilities: map[string]any{"codex": map[string]any{"status": "ready", "auth_status": "logged_in"}},
		CreatedAt:    now, UpdatedAt: now,
	}
	provider := domain.Provider{
		ID: "provider-http-source", Name: "Gateway", BaseURL: "https://gateway.test/v1",
		AuthStyle: "bearer", CredentialRef: "provider/http-source", CredentialConfigured: true, CreatedAt: now, UpdatedAt: now,
	}
	envGroup := domain.EnvGroup{
		ID: "env-http-source", Name: "Gateway / gpt-env", ProviderID: provider.ID, Backend: "codex", Revision: 1,
		Environment: map[string]string{"OPENAI_MODEL": "gpt-env"}, SecretRefs: map[string]string{}, CreatedAt: now, UpdatedAt: now,
	}
	model := domain.Model{
		ID: "model-http-source", DisplayName: "Env", ProviderID: provider.ID, Source: domain.ModelSourceProvider,
		Backend: "codex", WireModel: "gpt-env", WireAPI: "responses", DefaultEnvGroupID: envGroup.ID,
		CreatedAt: now, UpdatedAt: now,
	}
	account := domain.CodexAccount{
		ID: "account-http-source", Label: "Official", Status: "ready", CredentialRef: "codex/http-source",
		CredentialConfigured: true, AvailableModels: []domain.CodexModelOption{{
			WireModel: "gpt-official", DisplayName: "GPT Official",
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
	secretStore, err := secrets.Open(filepath.Join(t.TempDir(), "secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	claude := domain.ClaudeAccount{ID: "claude-http-source", Label: "Managed Claude", Status: "ready",
		CredentialConfigured: true, CredentialRef: "claude-account/claude-http-source/test", CreatedAt: now, UpdatedAt: now}
	if err := secretStore.PutClaudeCredential(claude.CredentialRef, `{"claudeAiOauth":{"accessToken":"fixture","refreshToken":"fixture","expiresAt":4102444800000}}`); err != nil {
		t.Fatal(err)
	}
	if err := database.InsertClaudeAccount(ctx, claude); err != nil {
		t.Fatal(err)
	}
	service := app.NewService(database, secretStore, nil)
	service.SetClaudeAccountManager(claudeaccount.New(ctx, database, secretStore, "", nil))
	task, err := service.CreateTask(ctx, app.CreateTaskInput{
		ProjectID: project.ID, WorkspaceID: workspace.ID, Title: "HTTP source task", Request: "test",
		Isolation: "inplace", Backend: "codex", ModelSource: domain.ModelSourceProvider, ModelID: model.ID,
		ReasoningEffort: "high", Filesystem: "workspace-write", Approval: "never",
		CollaborationMode: "single", MaxAgents: 1, StartMode: "manual",
	})
	if err != nil {
		t.Fatal(err)
	}
	server := New(Config{Store: database, App: service})

	status, response := patchAgentConfigForTest(t, server, task.ID, "main", map[string]any{
		"model_source": "official", "wire_model": "gpt-official", "codex_account_id": account.ID,
	})
	if status != http.StatusOK || !response.OK || response.Status != "updated" || !response.Changed {
		t.Fatalf("official switch status=%d response=%#v", status, response)
	}
	agents, err := service.TaskAgents(ctx, task.ID)
	if err != nil || len(agents) == 0 {
		t.Fatalf("agents=%#v err=%v", agents, err)
	}
	officialModelID := agents[0].ModelID

	status, response = patchAgentConfigForTest(t, server, task.ID, "main", map[string]any{
		"model_source": "official", "wire_model": "gpt-official", "codex_account_id": account.ID,
	})
	if status != http.StatusOK || !response.OK || response.Status != "unchanged" || response.Changed {
		t.Fatalf("repeated update status=%d response=%#v", status, response)
	}

	cases := []struct {
		name    string
		payload map[string]any
		status  int
		code    string
	}{
		{"unknown source", map[string]any{"model_source": "mystery", "model_id": model.ID}, http.StatusBadRequest, app.ErrCodeModelSourceInvalid},
		{"source mismatch", map[string]any{"model_source": "provider", "model_id": officialModelID}, http.StatusBadRequest, app.ErrCodeModelSourceMismatch},
		{"missing provider model", map[string]any{"model_source": "provider"}, http.StatusBadRequest, app.ErrCodeModelRequired},
		{"unavailable official model", map[string]any{"model_source": "official", "wire_model": "gpt-missing", "codex_account_id": account.ID}, http.StatusBadRequest, app.ErrCodeModelSelectionInvalid},
		{"managed mode requires a supplied account", map[string]any{"model_source": "official", "wire_model": "gpt-official", "account_mode": "managed"}, http.StatusBadRequest, app.ErrCodeModelSelectionInvalid},
		{"workspace mode rejects a managed account", map[string]any{"model_source": "official", "account_mode": "workspace", "codex_account_id": account.ID}, http.StatusBadRequest, app.ErrCodeModelSelectionInvalid},
		{"provider rejects workspace mode", map[string]any{"model_source": "provider", "model_id": model.ID, "account_mode": "workspace"}, http.StatusBadRequest, app.ErrCodeModelSelectionInvalid},
	}
	for _, item := range cases {
		t.Run(item.name, func(t *testing.T) {
			status, response := patchAgentConfigForTest(t, server, task.ID, "main", item.payload)
			if status != item.status || response.Error != item.code {
				t.Fatalf("status=%d response=%#v, want %d/%s", status, response, item.status, item.code)
			}
			if response.Message == "" {
				t.Fatalf("rejection had no readable message: %#v", response)
			}
		})
	}

	status, response = patchAgentConfigForTest(t, server, task.ID, "missing", map[string]any{"model_id": model.ID})
	if status != http.StatusNotFound || response.Error != app.ErrCodeAgentNotFound {
		t.Fatalf("missing agent status=%d response=%#v", status, response)
	}

	t.Run("change Claude account mode", func(t *testing.T) {
		code, result := patchAgentConfigForTest(t, server, task.ID, "main", map[string]any{
			"model_source": "claude_native", "wire_model": "sonnet", "account_mode": "managed", "claude_account_id": claude.ID,
		})
		if code != http.StatusOK || !result.OK {
			t.Fatalf("managed selection: %d, %s", code, result.Error)
		}
		agents, err := service.TaskAgents(ctx, task.ID)
		if err != nil || len(agents) != 1 || agents[0].ClaudeAccountID != claude.ID {
			t.Fatal("HTTP patch lost the selected account")
		}
		code, result = patchAgentConfigForTest(t, server, task.ID, "main", map[string]any{"model_source": "claude_native", "account_mode": "workspace"})
		if code != http.StatusOK || !result.OK {
			t.Fatalf("workspace selection: %d, %s", code, result.Error)
		}
		agents, err = service.TaskAgents(ctx, task.ID)
		if err != nil || len(agents) != 1 || agents[0].ClaudeAccountID != "" {
			t.Fatal("HTTP patch did not clear the managed account")
		}
	})

	t.Run("create and persist explicit login modes", func(t *testing.T) {
		for _, tc := range []struct {
			name, backend, source, mode, codexID, agyID, claudeID string
			want                                                  int
		}{
			{name: "Codex workspace", backend: "codex", source: "official", mode: "workspace", want: http.StatusCreated},
			{name: "Codex managed", backend: "codex", source: "official", mode: "managed", codexID: account.ID, want: http.StatusCreated},
			{name: "Codex missing account", backend: "codex", source: "official", mode: "managed", want: http.StatusBadRequest},
			{name: "Codex unknown account", backend: "codex", source: "official", mode: "managed", codexID: "missing", want: http.StatusBadRequest},
			{name: "Codex wrong backend", backend: "claude", source: "official", mode: "workspace", want: http.StatusBadRequest},
			{name: "Codex invalid mode", backend: "codex", source: "official", mode: "unknown", want: http.StatusBadRequest},
			{name: "agy workspace", backend: "agy", source: "agy_native", mode: "workspace", want: http.StatusCreated},
			{name: "agy missing account", backend: "agy", source: "agy_native", mode: "managed", want: http.StatusBadRequest},
			{name: "agy unavailable account", backend: "agy", source: "agy_native", mode: "managed", agyID: "missing", want: http.StatusBadRequest},
			{name: "Claude workspace", backend: "claude", source: "claude_native", mode: "workspace", want: http.StatusCreated},
			{name: "Claude managed", backend: "claude", source: "claude_native", mode: "managed", claudeID: claude.ID, want: http.StatusCreated},
			{name: "Claude missing account", backend: "claude", source: "claude_native", mode: "managed", want: http.StatusBadRequest},
			{name: "Claude unavailable account", backend: "claude", source: "claude_native", mode: "managed", claudeID: "missing", want: http.StatusBadRequest},
			{name: "Claude workspace rejects managed ID", backend: "claude", source: "claude_native", mode: "workspace", claudeID: claude.ID, want: http.StatusBadRequest},
			{name: "Claude ID rejects other source", backend: "codex", source: "official", mode: "workspace", claudeID: claude.ID, want: http.StatusBadRequest},
			{name: "Provider with account mode", backend: "codex", source: "provider", mode: "workspace", want: http.StatusBadRequest},
		} {
			t.Run(tc.name, func(t *testing.T) {
				payload := map[string]string{
					"project_id": project.ID, "workspace_id": workspace.ID, "title": tc.name,
					"request": "Test", "start_mode": "manual", "backend": tc.backend,
					"model_source": tc.source, "account_mode": tc.mode,
					"codex_account_id": tc.codexID, "agy_account_id": tc.agyID, "claude_account_id": tc.claudeID,
				}
				if tc.codexID != "" {
					payload["wire_model"] = "gpt-official"
				}
				if tc.source == "provider" {
					payload["model_id"] = model.ID
				}
				body, err := json.Marshal(payload)
				if err != nil {
					t.Fatal(err)
				}
				request := httptest.NewRequest(http.MethodPost, "/api/v1/tasks", strings.NewReader(string(body)))
				recorder := httptest.NewRecorder()
				server.createTask(recorder, request)
				if recorder.Code != tc.want {
					t.Fatalf("create returned %d, want %d: %s", recorder.Code, tc.want, recorder.Body.String())
				}
				if tc.want != http.StatusCreated {
					return
				}
				var response struct{ Task domain.Task }
				if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
					t.Fatal(err)
				}
				snapshot, err := database.RuntimeSnapshot(ctx, response.Task.RuntimeConfigSnapshotID)
				if err != nil || snapshot.AccountMode != tc.mode || snapshot.CodexAccountID != tc.codexID || snapshot.AgyAccountID != tc.agyID || snapshot.ClaudeAccountID != tc.claudeID {
					t.Fatalf("runtime mode or account did not round trip: %#v, %v", snapshot, err)
				}
			})
		}
	})
}
