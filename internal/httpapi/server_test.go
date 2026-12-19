package httpapi

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/auth"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/execution"
	"github.com/ChinaKai/AHA2/internal/knowledgevault"
	"github.com/ChinaKai/AHA2/internal/outboundproxy"
	"github.com/ChinaKai/AHA2/internal/secrets"
	"github.com/ChinaKai/AHA2/internal/store"
	workspacepkg "github.com/ChinaKai/AHA2/internal/workspace"
)

func TestSecurityHeadersAllowXTermStylesWithoutInlineScripts(t *testing.T) {
	t.Parallel()
	request := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	response := httptest.NewRecorder()
	New(Config{}).Handler().ServeHTTP(response, request)
	policy := response.Header().Get("Content-Security-Policy")
	if !strings.Contains(policy, "style-src 'self' 'unsafe-inline'") {
		t.Fatalf("xterm inline styles are blocked: %s", policy)
	}
	if !strings.Contains(policy, "img-src 'self' data: https:") {
		t.Fatalf("safe external Markdown images are blocked: %s", policy)
	}
	if !strings.Contains(policy, "script-src 'self'") || strings.Contains(policy, "script-src 'self' 'unsafe-inline'") {
		t.Fatalf("inline scripts were allowed: %s", policy)
	}
}

func TestAuthenticationAndCSRF(t *testing.T) {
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
	authService := auth.NewService(database, "setup-test", time.Hour)
	appService := app.NewService(database, secretStore, app.StubExecutor{})
	server := httptest.NewServer(New(Config{Store: database, Auth: authService, App: appService}).Handler())
	defer server.Close()
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}

	response := requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/projects", nil, "")
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected unauthorized, got %d", response.StatusCode)
	}
	response.Body.Close()

	response = requestJSON(t, client, http.MethodPost, server.URL+"/api/v1/auth/register", map[string]any{
		"setup_token": "setup-test", "username": "owner", "password": "correct-horse-battery",
	}, "")
	var registration map[string]any
	decodeResponse(t, response, &registration)
	csrf, _ := registration["csrf_token"].(string)
	if response.StatusCode != http.StatusCreated || csrf == "" {
		t.Fatalf("registration failed: status=%d body=%v", response.StatusCode, registration)
	}

	response = requestJSON(t, client, http.MethodPost, server.URL+"/api/v1/projects", map[string]any{"name": "AHA2"}, "")
	if response.StatusCode != http.StatusForbidden {
		t.Fatalf("expected csrf rejection, got %d", response.StatusCode)
	}
	response.Body.Close()

	response = requestJSON(t, client, http.MethodPost, server.URL+"/api/v1/projects", map[string]any{"name": "AHA2"}, csrf)
	var project map[string]any
	decodeResponse(t, response, &project)
	if response.StatusCode != http.StatusCreated {
		t.Fatalf("create project failed: %d %v", response.StatusCode, project)
	}
}

func TestProxySettingsAPI(t *testing.T) {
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
	authService := auth.NewService(database, "setup-test", time.Hour)
	server := httptest.NewServer(New(Config{
		Store: database, Auth: authService, App: app.NewService(database, secretStore, app.StubExecutor{}),
	}).Handler())
	defer server.Close()
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	csrf := registerOwner(t, client, server.URL)

	response := requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/settings/proxy", nil, "")
	var payload map[string]any
	decodeResponse(t, response, &payload)
	proxy := payload["proxy"].(map[string]any)
	if response.StatusCode != http.StatusOK || proxy["mode"] != "off" || proxy["http_proxy"] != "http://127.0.0.1:7897" {
		t.Fatalf("unexpected default proxy: status=%d payload=%v", response.StatusCode, payload)
	}
	// Older callers omitted mode. They must keep working, with the new safe
	// default of a direct connection.
	response = requestJSON(t, client, http.MethodPut, server.URL+"/api/v1/settings/proxy", map[string]any{
		"http_proxy": "http://192.168.1.2:7897", "https_proxy": "http://192.168.1.2:7897",
		"no_proxy": "localhost,127.0.0.1",
	}, csrf)
	decodeResponse(t, response, &payload)
	proxy = payload["proxy"].(map[string]any)
	if response.StatusCode != http.StatusOK || proxy["mode"] != "off" ||
		proxy["http_proxy"] != "http://192.168.1.2:7897" ||
		proxy["https_proxy"] != "http://192.168.1.2:7897" ||
		proxy["no_proxy"] != "localhost,127.0.0.1" {
		t.Fatalf("omitted-mode proxy update failed: status=%d payload=%v", response.StatusCode, payload)
	}
	// An explicit external or managed choice still takes effect unchanged.
	response = requestJSON(t, client, http.MethodPut, server.URL+"/api/v1/settings/proxy", map[string]any{
		"mode": "external", "http_proxy": "http://198.51.100.5:3128",
		"https_proxy": "http://198.51.100.5:3128", "no_proxy": "localhost",
	}, csrf)
	decodeResponse(t, response, &payload)
	proxy = payload["proxy"].(map[string]any)
	if response.StatusCode != http.StatusOK || proxy["mode"] != "external" ||
		proxy["http_proxy"] != "http://198.51.100.5:3128" {
		t.Fatalf("explicit external proxy update failed: status=%d payload=%v", response.StatusCode, payload)
	}
	response = requestJSON(t, client, http.MethodPut, server.URL+"/api/v1/settings/proxy", map[string]any{
		"mode": "managed_hysteria2", "managed_refresh_interval_minutes": 120,
	}, csrf)
	decodeResponse(t, response, &payload)
	proxy = payload["proxy"].(map[string]any)
	if response.StatusCode != http.StatusOK || proxy["mode"] != "managed_hysteria2" ||
		proxy["managed_refresh_interval_minutes"] != float64(120) {
		t.Fatalf("explicit managed proxy update failed: status=%d payload=%v", response.StatusCode, payload)
	}
}

func TestManagedProxySubscriptionAPIKeepsSecretsOutOfResponses(t *testing.T) {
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
	proxyRuntime := outboundproxy.New(database, secretStore)
	defer proxyRuntime.Close()
	authService := auth.NewService(database, "setup-test", time.Hour)
	server := httptest.NewServer(New(Config{
		Store: database, Auth: authService, App: app.NewService(database, secretStore, app.StubExecutor{}),
		Secrets: secretStore, OutboundProxy: proxyRuntime,
	}).Handler())
	defer server.Close()
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	csrf := registerOwner(t, client, server.URL)

	subscription := `proxies:
  - name: managed-hy2
    type: hysteria2
    server: private-server.example
    port: 443
    password: private-auth-value
    obfs: salamander
    obfs-password: private-obfs-value
  - name: ignored-cdn
    type: vless
    server: ignored.example
    port: 443
`
	response := requestJSON(t, client, http.MethodPost, server.URL+"/api/v1/settings/proxy/subscription", map[string]any{
		"subscription_yaml": subscription, "refresh_interval_minutes": 60,
	}, csrf)
	body, err := io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("import failed: status=%d body=%s", response.StatusCode, body)
	}
	for _, sensitive := range []string{"private-server.example", "private-auth-value", "private-obfs-value", "second.example", "second-secret"} {
		if bytes.Contains(body, []byte(sensitive)) {
			t.Fatalf("managed proxy response exposed %q", sensitive)
		}
	}
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatal(err)
	}
	managed := payload["managed"].(map[string]any)
	if managed["configured"] != true {
		t.Fatalf("unexpected managed proxy view: %#v", managed)
	}
	profiles := managed["profiles"].([]any)
	if len(profiles) != 1 || profiles[0].(map[string]any)["name"] == "" || profiles[0].(map[string]any)["unsupported_count"] != float64(1) {
		t.Fatalf("unexpected managed profiles: %#v", profiles)
	}
	profileID := profiles[0].(map[string]any)["id"].(string)
	proxy := payload["proxy"].(map[string]any)
	if proxy["mode"] != "off" || proxy["managed_profile_id"] != nil {
		t.Fatalf("new profile unexpectedly became active: %#v", proxy)
	}
	response = requestJSON(t, client, http.MethodPost, server.URL+"/api/v1/settings/proxy/profiles/"+profileID+"/activate", map[string]any{}, csrf)
	decodeResponse(t, response, &payload)
	if response.StatusCode != http.StatusOK || payload["proxy"].(map[string]any)["managed_profile_id"] != profileID {
		t.Fatalf("explicit profile activation failed: status=%d payload=%#v", response.StatusCode, payload)
	}
	secondSubscription := `proxies: [{name: second-node, type: hysteria2, server: second.example, port: 443, password: second-secret}]`
	response = requestJSON(t, client, http.MethodPost, server.URL+"/api/v1/settings/proxy/subscription", map[string]any{
		"name": "second", "subscription_yaml": secondSubscription, "refresh_interval_minutes": 120,
	}, csrf)
	decodeResponse(t, response, &payload)
	secondManaged := payload["managed"].(map[string]any)
	secondProfiles := secondManaged["profiles"].([]any)
	if response.StatusCode != http.StatusOK || len(secondProfiles) != 2 || payload["proxy"].(map[string]any)["managed_profile_id"] != profileID {
		t.Fatalf("adding second profile switched the active profile: status=%d payload=%#v", response.StatusCode, payload)
	}
	secondProfileID := secondProfiles[1].(map[string]any)["id"].(string)
	response = requestJSON(t, client, http.MethodPatch, server.URL+"/api/v1/settings/proxy/profiles/"+secondProfileID, map[string]any{
		"refresh_interval_minutes": 180,
	}, csrf)
	decodeResponse(t, response, &payload)
	if response.StatusCode != http.StatusOK || payload["proxy"].(map[string]any)["managed_profile_id"] != profileID {
		t.Fatalf("editing inactive profile switched the active profile: status=%d payload=%#v", response.StatusCode, payload)
	}
	response = requestJSON(t, client, http.MethodPost, server.URL+"/api/v1/settings/proxy/profiles/"+profileID+"/nodes/missing/test", map[string]any{}, csrf)
	decodeResponse(t, response, &payload)
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("missing node test returned status=%d payload=%#v", response.StatusCode, payload)
	}

	response = requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/settings/proxy", nil, "")
	body, _ = io.ReadAll(response.Body)
	response.Body.Close()
	for _, sensitive := range []string{"private-server.example", "private-auth-value", "private-obfs-value", "second.example", "second-secret"} {
		if bytes.Contains(body, []byte(sensitive)) {
			t.Fatalf("proxy settings response exposed %q", sensitive)
		}
	}

	response = requestJSON(t, client, http.MethodDelete, server.URL+"/api/v1/settings/proxy/profiles/"+secondProfileID, nil, csrf)
	decodeResponse(t, response, &payload)
	if response.StatusCode != http.StatusOK || payload["proxy"].(map[string]any)["managed_profile_id"] != profileID {
		t.Fatalf("inactive profile delete changed active profile: status=%d payload=%#v", response.StatusCode, payload)
	}
	response = requestJSON(t, client, http.MethodDelete, server.URL+"/api/v1/settings/proxy/profiles/"+profileID, nil, csrf)
	decodeResponse(t, response, &payload)
	if response.StatusCode != http.StatusOK || payload["proxy"].(map[string]any)["mode"] != "off" || payload["managed"].(map[string]any)["configured"] != false {
		t.Fatalf("managed profile delete failed: status=%d payload=%#v", response.StatusCode, payload)
	}
}

func TestBackendSettingsAPI(t *testing.T) {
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
	authService := auth.NewService(database, "setup-test", time.Hour)
	server := httptest.NewServer(New(Config{
		Store: database, Auth: authService, App: app.NewService(database, secretStore, app.StubExecutor{}),
	}).Handler())
	defer server.Close()
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	csrf := registerOwner(t, client, server.URL)

	response := requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/settings/backend", nil, "")
	var payload map[string]any
	decodeResponse(t, response, &payload)
	settings := payload["backend"].(map[string]any)
	if response.StatusCode != http.StatusOK || settings["idle_timeout_seconds"] != float64(600) || settings["turn_timeout_seconds"] != float64(36000) {
		t.Fatalf("unexpected backend defaults: status=%d payload=%v", response.StatusCode, payload)
	}

	response = requestJSON(t, client, http.MethodPut, server.URL+"/api/v1/settings/backend", map[string]any{
		"idle_timeout_seconds": 900, "turn_timeout_seconds": 43200,
	}, csrf)
	decodeResponse(t, response, &payload)
	settings = payload["backend"].(map[string]any)
	if response.StatusCode != http.StatusOK || settings["idle_timeout_seconds"] != float64(900) || settings["turn_timeout_seconds"] != float64(43200) {
		t.Fatalf("backend update failed: status=%d payload=%v", response.StatusCode, payload)
	}

	response = requestJSON(t, client, http.MethodPut, server.URL+"/api/v1/settings/backend", map[string]any{
		"idle_timeout_seconds": 59, "turn_timeout_seconds": 43200,
	}, csrf)
	decodeResponse(t, response, &payload)
	if response.StatusCode != http.StatusBadRequest || payload["error"] != "invalid_backend_idle_timeout" {
		t.Fatalf("invalid backend timeout accepted: status=%d payload=%v", response.StatusCode, payload)
	}
}

func TestCatalogProjectTypeAndManualModels(t *testing.T) {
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
	authService := auth.NewService(database, "setup-test", time.Hour)
	appService := app.NewService(database, secretStore, app.StubExecutor{})
	server := httptest.NewServer(New(Config{Store: database, Auth: authService, App: appService}).Handler())
	defer server.Close()
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	csrf := registerOwner(t, client, server.URL)

	response := requestJSON(t, client, http.MethodPost, server.URL+"/api/v1/projects", map[string]any{"name": "Folder"}, csrf)
	var project map[string]any
	decodeResponse(t, response, &project)
	if response.StatusCode != http.StatusCreated || project["project"].(map[string]any)["project_type"] != "folder" {
		t.Fatalf("folder project failed: %d %v", response.StatusCode, project)
	}

	response = requestJSON(t, client, http.MethodPost, server.URL+"/api/v1/projects", map[string]any{
		"name": "Repo", "project_type": "git", "repository_identity": "https://example.com/r.git",
	}, csrf)
	decodeResponse(t, response, &project)
	if response.StatusCode != http.StatusCreated || project["project"].(map[string]any)["project_type"] != "git" {
		t.Fatalf("git project failed: %d %v", response.StatusCode, project)
	}

	response = requestJSON(t, client, http.MethodPost, server.URL+"/api/v1/projects", map[string]any{"name": "Bad", "project_type": "svn"}, csrf)
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected invalid project type rejection, got %d", response.StatusCode)
	}
	response.Body.Close()

	response = requestJSON(t, client, http.MethodPost, server.URL+"/api/v1/env-groups", map[string]any{
		"name": "Codex Anthropic", "provider_id": "anthropic", "backend": "codex",
		"environment": map[string]string{"OPENAI_MODEL": "claude-opus-5"},
	}, csrf)
	var envGroup map[string]any
	decodeResponse(t, response, &envGroup)
	if response.StatusCode != http.StatusCreated {
		t.Fatalf("env group creation failed: %d %v", response.StatusCode, envGroup)
	}
	envGroupID := envGroup["env_group"].(map[string]any)["id"].(string)

	response = requestJSON(t, client, http.MethodPost, server.URL+"/api/v1/models", map[string]any{
		"display_name": "Opus", "provider_id": "anthropic", "backend": "codex", "wire_model": "claude-opus-5",
		"default_env_group_id": envGroupID, "context_window": 200000, "max_output_tokens": 32000,
	}, csrf)
	var model map[string]any
	decodeResponse(t, response, &model)
	if response.StatusCode != http.StatusCreated {
		t.Fatalf("model creation failed: %d %v", response.StatusCode, model)
	}
	if _, present := model["model"].(map[string]any)["default_env_group_id"]; present {
		t.Fatalf("default_env_group_id leaked to browser: %v", model)
	}
	if got := model["model"].(map[string]any)["auto_compact_window"]; got != float64(152000) {
		t.Fatalf("manual model creation did not default the auto compact window: %v", model)
	}
	if err := database.UpsertModel(ctx, domain.Model{
		ID: "model-hidden-official", DisplayName: "Hidden Official", ProviderID: domain.OfficialCodexProviderID,
		Source: domain.ModelSourceOfficial, Backend: "codex", WireModel: "gpt-hidden",
		DefaultEnvGroupID: envGroupID, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	response = requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/models", nil, "")
	var modelsPayload map[string]any
	decodeResponse(t, response, &modelsPayload)
	models := modelsPayload["models"].([]any)
	if response.StatusCode != http.StatusOK || len(models) != 1 || models[0].(map[string]any)["display_name"] != "Opus" {
		t.Fatalf("official runtime model leaked into catalog: %d %v", response.StatusCode, modelsPayload)
	}
	response = requestJSON(t, client, http.MethodPost, server.URL+"/api/v1/codex-accounts/account/models", map[string]any{}, csrf)
	if response.StatusCode != http.StatusNotFound {
		t.Fatalf("legacy official model endpoint is still registered: %d", response.StatusCode)
	}
	response.Body.Close()

	response = requestJSON(t, client, http.MethodPost, server.URL+"/api/v1/models", map[string]any{
		"display_name": "Bad", "provider_id": "x", "backend": "codex", "wire_model": "x",
		"default_env_group_id": "env_missing",
	}, csrf)
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected missing env group rejection, got %d", response.StatusCode)
	}
	response.Body.Close()
}

func TestTaskAgentAPIIsolationAndConfigInheritance(t *testing.T) {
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
	project := domain.Project{ID: "project-agent-api", Name: "Agents", CreatedAt: now, UpdatedAt: now}
	workspace := domain.Workspace{
		ID: "workspace-agent-api", ProjectID: project.ID, Name: "local", Locality: "local",
		Transport: "native", RootPath: t.TempDir(), Health: "ready", CreatedAt: now, UpdatedAt: now,
	}
	env1 := domain.EnvGroup{
		ID: "env-agent-api-1", Name: "env 1", ProviderID: "stub", Backend: "stub", Revision: 1,
		Environment: map[string]string{}, SecretRefs: map[string]string{}, CreatedAt: now, UpdatedAt: now,
	}
	env2 := env1
	env2.ID = "env-agent-api-2"
	env2.Name = "env 2"
	model1 := domain.Model{
		ID: "model-agent-api-1", DisplayName: "Model 1", ProviderID: "stub", Backend: "stub",
		WireModel: "stub-1", DefaultEnvGroupID: env1.ID, CreatedAt: now, UpdatedAt: now,
	}
	model2 := model1
	model2.ID = "model-agent-api-2"
	model2.DisplayName = "Model 2"
	model2.WireModel = "stub-2"
	model2.DefaultEnvGroupID = env2.ID
	for _, operation := range []func() error{
		func() error { return database.CreateProject(ctx, project) },
		func() error { return database.CreateWorkspace(ctx, workspace) },
		func() error { return database.UpsertEnvGroup(ctx, env1) },
		func() error { return database.UpsertEnvGroup(ctx, env2) },
		func() error { return database.UpsertModel(ctx, model1) },
		func() error { return database.UpsertModel(ctx, model2) },
	} {
		if err := operation(); err != nil {
			t.Fatal(err)
		}
	}
	// Skills are vault packages only; the Task selection stores the stable key.
	vaultConfig := knowledgevault.DefaultConfig(t.TempDir())
	if _, err := knowledgevault.Bootstrap(vaultConfig, knowledgevault.InitOptions{VaultName: "Agent API"}); err != nil {
		t.Fatal(err)
	}
	writeVaultSkill := func(content string) {
		for relative, body := range map[string]string{
			"projects/agents/index.md":         "---\nid: knowledge_root_project_agents\ntitle: Agents\nscope: project\nproject_id: " + project.ID + "\ntype: navigation\nstatus: verified\nis_index: true\n---\nAgents.\n",
			"global/skills/api-skill/SKILL.md": content,
		} {
			target := filepath.Join(vaultConfig.VaultPath, filepath.FromSlash(relative))
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(target, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	writeVaultSkill("---\nname: API skill\ndescription: Task selected\nenabled: true\n---\n\nUse it.\n")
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
	appService := app.NewService(database, secretStore, app.StubExecutor{})
	appService.SetKnowledgeVault(manager, true)
	appService.SetKnowledgeVaultRuntimeWrite(true)
	skillID := "vault-skill:global:api-skill"
	task, err := appService.CreateTask(ctx, app.CreateTaskInput{
		ProjectID: project.ID, WorkspaceID: workspace.ID, Title: "agent api", Request: "test routing",
		ModelID: model1.ID, CollaborationMode: "auto", MaxAgents: 3, SkillIDs: []string{skillID},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.UpsertTaskAgent(ctx, domain.TaskAgent{
		TaskID: task.ID, AgentID: "sub-001", Role: "sub", Status: "idle", Title: "Child",
		RuntimeConfigSnapshotID: task.RuntimeConfigSnapshotID, InheritMain: true, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	for _, item := range []domain.ConversationItem{
		{
			ID: domain.NewID("conversation"), TaskID: task.ID, AgentID: "main", StreamAgentID: "main",
			Category: "chat", Kind: "agent_message", Summary: "main only", CreatedAt: now,
		},
		{
			ID: domain.NewID("conversation"), TaskID: task.ID, AgentID: "sub-001", StreamAgentID: "sub-001",
			Category: "chat", Kind: "agent_message", Summary: "child only", CreatedAt: now,
		},
	} {
		if _, err := database.AddConversationItem(ctx, item); err != nil {
			t.Fatal(err)
		}
	}
	authService := auth.NewService(database, "setup-test", time.Hour)
	server := httptest.NewServer(New(Config{Store: database, Auth: authService, App: appService}).Handler())
	defer server.Close()
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	csrf := registerOwner(t, client, server.URL)

	response := requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/tasks/"+task.ID, nil, "")
	var taskDetail map[string]any
	decodeResponse(t, response, &taskDetail)
	memory := taskDetail["memory"].(map[string]any)
	if memory["current_goal"] != "test routing" {
		t.Fatalf("task detail memory missing: %#v", taskDetail)
	}
	if capabilities := taskDetail["task"].(map[string]any)["agent_capabilities"].(map[string]any); len(capabilities) != 0 {
		t.Fatalf("new Task agent capabilities were not default-off: %#v", capabilities)
	}
	response = requestJSON(t, client, http.MethodPatch, server.URL+"/api/v1/tasks/"+task.ID, map[string]any{
		"knowledge_policy": "disabled", "skill_ids": []string{skillID},
		"agent_capabilities": map[string]bool{"clone_hardware": true, "unknown": true},
	}, csrf)
	var updatedTask map[string]any
	decodeResponse(t, response, &updatedTask)
	if response.StatusCode != http.StatusOK || updatedTask["task"].(map[string]any)["knowledge_policy"] != "disabled" {
		t.Fatalf("task knowledge policy update failed: %d %#v", response.StatusCode, updatedTask)
	}
	if ids := updatedTask["task"].(map[string]any)["skill_ids"].([]any); len(ids) != 1 || ids[0] != skillID {
		t.Fatalf("task skills update failed: %#v", updatedTask)
	}
	capabilities := updatedTask["task"].(map[string]any)["agent_capabilities"].(map[string]any)
	if capabilities["workspace_read"] != true || capabilities["task_create"] != true || capabilities["clone_hardware"] != true {
		t.Fatalf("task agent capabilities were not normalized: %#v", capabilities)
	}
	if _, ok := capabilities["unknown"]; ok {
		t.Fatalf("unknown capability persisted: %#v", capabilities)
	}
	writeVaultSkill("---\nname: API skill\ndescription: Task selected\nenabled: false\n---\n\nUse it.\n")
	if _, err := manager.Rebuild(ctx); err != nil {
		t.Fatal(err)
	}
	response = requestJSON(t, client, http.MethodPatch, server.URL+"/api/v1/tasks/"+task.ID, map[string]any{"skill_ids": []string{skillID}}, csrf)
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("disabled skill update was accepted: %d", response.StatusCode)
	}
	response.Body.Close()

	response = requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/prompts/templates", nil, "")
	var templatesResponse map[string]any
	decodeResponse(t, response, &templatesResponse)
	if response.StatusCode != http.StatusOK || len(templatesResponse["templates"].([]any)) != 29 {
		t.Fatalf("prompt templates failed: %d %#v", response.StatusCode, templatesResponse)
	}
	response = requestJSON(t, client, http.MethodPut, server.URL+"/api/v1/prompts/templates/role.main", map[string]any{
		"content": "CUSTOM MAIN {{.AgentID}}",
	}, csrf)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("prompt template update failed: %d", response.StatusCode)
	}
	response.Body.Close()
	response = requestJSON(t, client, http.MethodPost, server.URL+"/api/v1/prompts/templates/role.main/reset", nil, csrf)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("prompt template reset failed: %d", response.StatusCode)
	}
	response.Body.Close()

	response = requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/tasks/"+task.ID+"/agents/main/conversation", nil, "")
	var mainConversation map[string]any
	decodeResponse(t, response, &mainConversation)
	mainItems := mainConversation["conversation"].(map[string]any)["items"].([]any)
	if len(mainItems) != 1 || mainItems[0].(map[string]any)["summary"] != "main only" {
		t.Fatalf("main conversation leaked: %#v", mainConversation)
	}

	response = requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/tasks/"+task.ID+"/agents/sub-001/conversation", nil, "")
	var childConversation map[string]any
	decodeResponse(t, response, &childConversation)
	childItems := childConversation["conversation"].(map[string]any)["items"].([]any)
	if len(childItems) != 1 || childItems[0].(map[string]any)["summary"] != "child only" {
		t.Fatalf("child conversation leaked: %#v", childConversation)
	}

	response = requestJSON(t, client, http.MethodPatch, server.URL+"/api/v1/tasks/"+task.ID+"/agents/main", map[string]any{
		"model_id": model2.ID, "reasoning_effort": "high", "filesystem": "workspace-write", "approval": "never",
		"stream_idle_timeout_ms": 60000, "stream_max_retries": 1,
	}, csrf)
	if response.StatusCode != http.StatusOK {
		var failure map[string]any
		decodeResponse(t, response, &failure)
		t.Fatalf("main config update failed: %#v", failure)
	}
	response.Body.Close()

	response = requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/tasks/"+task.ID+"/agents", nil, "")
	var agentsResponse map[string]any
	decodeResponse(t, response, &agentsResponse)
	agents := agentsResponse["agents"].([]any)
	if len(agents) != 2 {
		t.Fatalf("unexpected agent list: %#v", agentsResponse)
	}
	for _, value := range agents {
		agent := value.(map[string]any)
		if agent["model_id"] != model2.ID {
			t.Fatalf("main config did not propagate: %#v", agentsResponse)
		}
		if agent["stream_idle_timeout_ms"] != float64(60000) || agent["stream_max_retries"] != float64(1) {
			t.Fatalf("stream config did not propagate: %#v", agentsResponse)
		}
	}

	for _, session := range []domain.BackendSession{
		{
			ID: "session-api-main", TaskID: task.ID, AgentID: "main", WorkspaceID: workspace.ID,
			Backend: "stub", ModelID: model2.ID, EnvGroupRevision: env2.Revision,
			ProviderSession: "provider-main", Status: "active",
			ContextUsageJSON: `{"input_tokens":120,"output_tokens":15}`,
			CreatedAt:        now, LastUsedAt: now,
		},
		{
			ID: "session-api-child", TaskID: task.ID, AgentID: "sub-001", WorkspaceID: workspace.ID,
			Backend: "stub", ModelID: model2.ID, EnvGroupRevision: env2.Revision,
			ProviderSession: "provider-child", Status: "active",
			ContextUsageJSON: `{"input_tokens":50,"output_tokens":5}`,
			CreatedAt:        now, LastUsedAt: now,
		},
	} {
		if err := database.UpsertBackendSession(ctx, session); err != nil {
			t.Fatal(err)
		}
	}
	response = requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/tasks", nil, "")
	var taskList map[string]any
	decodeResponse(t, response, &taskList)
	listedTasks := taskList["tasks"].([]any)
	if len(listedTasks) != 1 || listedTasks[0].(map[string]any)["total_tokens"] != float64(190) {
		t.Fatalf("task total tokens missing main/sub usage: %#v", taskList)
	}
	response = requestJSON(t, client, http.MethodPost, server.URL+"/api/v1/tasks/"+task.ID+"/agents/main/session/compact", nil, csrf)
	var compactResponse map[string]any
	decodeResponse(t, response, &compactResponse)
	if response.StatusCode != http.StatusOK || compactResponse["status"] != "compacted" {
		t.Fatalf("main compact endpoint failed: %d %#v", response.StatusCode, compactResponse)
	}
	response = requestJSON(t, client, http.MethodPost, server.URL+"/api/v1/tasks/"+task.ID+"/agents/sub-001/session/reset", nil, csrf)
	var resetResponse map[string]any
	decodeResponse(t, response, &resetResponse)
	if response.StatusCode != http.StatusOK || resetResponse["status"] != "reset" {
		t.Fatalf("child reset endpoint failed: %d %#v", response.StatusCode, resetResponse)
	}

	response = requestJSON(t, client, http.MethodPost, server.URL+"/api/v1/tasks/"+task.ID+"/agents/sub-001/messages", map[string]any{
		"content": "child follow-up",
	}, csrf)
	if response.StatusCode != http.StatusAccepted {
		var failure map[string]any
		decodeResponse(t, response, &failure)
		t.Fatalf("child message failed: %#v", failure)
	}
	response.Body.Close()
}

func registerOwner(t *testing.T, client *http.Client, baseURL string) string {
	t.Helper()
	response := requestJSON(t, client, http.MethodPost, baseURL+"/api/v1/auth/register", map[string]any{
		"setup_token": "setup-test", "username": "owner", "password": "correct-horse-battery",
	}, "")
	var registration map[string]any
	decodeResponse(t, response, &registration)
	csrf, _ := registration["csrf_token"].(string)
	if response.StatusCode != http.StatusCreated || csrf == "" {
		t.Fatalf("registration failed: status=%d body=%v", response.StatusCode, registration)
	}
	return csrf
}

type fakeSecretStore struct {
	values map[string]string
}

func (f *fakeSecretStore) PutMany(values map[string]string) error {
	if f.values == nil {
		f.values = map[string]string{}
	}
	for key, value := range values {
		f.values[key] = value
	}
	return nil
}

func (f *fakeSecretStore) DeleteMany(keys []string) error {
	if f.values == nil {
		return nil
	}
	for _, key := range keys {
		delete(f.values, key)
	}
	return nil
}

func (f *fakeSecretStore) Get(key string) (string, bool) {
	value, ok := f.values[key]
	return value, ok
}

func TestAddModelsGeneratesEnvGroupsAndSecrets(t *testing.T) {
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
	authService := auth.NewService(database, "setup-test", time.Hour)
	appService := app.NewService(database, secretStore, app.StubExecutor{})
	secretsStore := &fakeSecretStore{}
	server := httptest.NewServer(New(Config{Store: database, Auth: authService, App: appService, Secrets: secretsStore}).Handler())
	defer server.Close()
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	csrf := registerOwner(t, client, server.URL)

	response := requestJSON(t, client, http.MethodPost, server.URL+"/api/v1/providers", map[string]any{
		"name": "Gateway", "base_url": "https://api.example.com/v1", "api_key": "secret-key", "auth_style": "auto",
	}, csrf)
	var providerPayload map[string]any
	decodeResponse(t, response, &providerPayload)
	if response.StatusCode != http.StatusCreated {
		t.Fatalf("create provider failed: %d %v", response.StatusCode, providerPayload)
	}
	providerID := providerPayload["provider"].(map[string]any)["id"].(string)

	response = requestJSON(t, client, http.MethodPost, server.URL+"/api/v1/providers/add-models", map[string]any{
		"provider_id": providerID,
		"models": []map[string]any{
			{"id": "gpt-4o", "backend": "dsh", "wire_apis": []string{"responses"}, "max_input_tokens": 128000, "max_output_tokens": 16000},
			{"id": "gpt-4o-mini", "wire_apis": []string{"responses"}, "max_input_tokens": 64000},
		},
	}, csrf)
	var payload map[string]any
	decodeResponse(t, response, &payload)
	if response.StatusCode != http.StatusCreated {
		t.Fatalf("add models failed: %d %v", response.StatusCode, payload)
	}
	models, _ := payload["models"].([]any)
	if len(models) != 2 {
		t.Fatalf("expected 2 models, got %d", len(models))
	}
	if models[0].(map[string]any)["context_window"] != float64(128000) || models[0].(map[string]any)["max_output_tokens"] != float64(16000) {
		t.Fatalf("detected token limits were not persisted: %#v", models[0])
	}
	if models[0].(map[string]any)["auto_compact_window"] != float64(96000) {
		t.Fatalf("auto compact window did not reserve the output budget: %#v", models[0])
	}
	if models[1].(map[string]any)["auto_compact_window"] != float64(51200) {
		t.Fatalf("auto compact window did not default to 80%%: %#v", models[1])
	}
	if models[0].(map[string]any)["backend"] != "dsh" || models[1].(map[string]any)["backend"] != "codex" {
		t.Fatalf("per-model backend selection was not applied: %#v %#v", models[0], models[1])
	}
	capabilities, _ := models[0].(map[string]any)["capabilities"].(map[string]any)
	if capabilities["supports_image_input"] != true {
		t.Fatalf("new models did not default image input on: %#v", models[0])
	}
	if _, present := models[0].(map[string]any)["default_env_group_id"]; present {
		t.Fatalf("default_env_group_id leaked: %v", models[0])
	}
	groups, err := database.ListEnvGroups(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) != 2 {
		t.Fatalf("expected 2 auto-generated env groups, got %d", len(groups))
	}
	if groups[0].SecretConfigured != true || len(groups[0].SecretRefs) != 1 {
		t.Fatalf("env group secrets not configured: %#v", groups[0])
	}
	if len(secretsStore.values) != 1 {
		t.Fatalf("expected 1 provider secret, got %d: %#v", len(secretsStore.values), secretsStore.values)
	}
	for _, value := range secretsStore.values {
		if value != "secret-key" {
			t.Fatalf("secret value mismatch: %q", value)
		}
	}

	// Deleting a model removes its env group but keeps the shared provider credential.
	modelID := models[0].(map[string]any)["id"].(string)
	response = requestJSON(t, client, http.MethodDelete, server.URL+"/api/v1/models/"+modelID, nil, csrf)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("delete model failed: %d", response.StatusCode)
	}
	response.Body.Close()
	groupsAfter, _ := database.ListEnvGroups(ctx)
	if len(groupsAfter) != 1 {
		t.Fatalf("expected 1 env group after model delete, got %d", len(groupsAfter))
	}
	if len(secretsStore.values) != 1 {
		t.Fatalf("provider credential should survive model delete, got %d secrets", len(secretsStore.values))
	}

	remainingModels, err := database.ListModels(ctx)
	if err != nil || len(remainingModels) != 1 {
		t.Fatalf("remaining provider model missing: models=%#v err=%v", remainingModels, err)
	}
	remainingModel := remainingModels[0]
	remainingGroup, err := database.EnvGroup(ctx, remainingModel.DefaultEnvGroupID)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.CreateProject(ctx, domain.Project{
		ID: "project-provider-delete", Name: "Provider Delete", CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	if err := database.CreateWorkspace(ctx, domain.Workspace{
		ID: "workspace-provider-delete", ProjectID: "project-provider-delete", Name: "Workspace",
		Locality: "local", Transport: "native", RootPath: t.TempDir(), Health: "ready",
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	if err := database.CreateRuntimeSnapshot(ctx, domain.RuntimeConfigSnapshot{
		ID: "snapshot-provider-delete", WorkspaceID: "workspace-provider-delete", Backend: remainingModel.Backend,
		ModelID: remainingModel.ID, WireModel: remainingModel.WireModel, EnvGroupID: remainingGroup.ID,
		EnvGroupRevision: remainingGroup.Revision, PermissionsJSON: "{}", CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	if err := database.CreateTask(ctx, domain.Task{
		ID: "task-provider-delete", ProjectID: "project-provider-delete", WorkspaceID: "workspace-provider-delete",
		Title: "Historical", OriginalRequest: "test", CurrentGoal: "test", Status: domain.TaskDraft,
		RuntimeConfigSnapshotID: "snapshot-provider-delete", CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	if agents, err := appService.TaskAgents(ctx, "task-provider-delete"); err != nil || len(agents) != 1 || !agents[0].RuntimeConfigValid {
		t.Fatalf("provider runtime should start valid: agents=%#v err=%v", agents, err)
	}

	// Deleting the provider also disables its remaining in-use model. The task
	// snapshot and env group remain for history, but the Agent becomes invalid.
	response = requestJSON(t, client, http.MethodDelete, server.URL+"/api/v1/providers/"+providerID, nil, csrf)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("delete provider failed: %d", response.StatusCode)
	}
	response.Body.Close()
	if models, err := database.ListModels(ctx); err != nil || len(models) != 0 {
		t.Fatalf("models survived provider delete: models=%#v err=%v", models, err)
	}
	if providers, err := database.ListProviders(ctx); err != nil || len(providers) != 0 {
		t.Fatalf("provider survived delete: providers=%#v err=%v", providers, err)
	}
	if len(secretsStore.values) != 0 {
		t.Fatalf("provider credentials survived delete: %#v", secretsStore.values)
	}
	if backfilled, err := database.BackfillProviders(ctx); err != nil || backfilled != 0 {
		t.Fatalf("deleted provider was recreated by backfill: count=%d err=%v", backfilled, err)
	}
	agents, err := appService.TaskAgents(ctx, "task-provider-delete")
	if err != nil || len(agents) != 1 || agents[0].RuntimeConfigValid || !strings.Contains(agents[0].RuntimeConfigError, "模型已删除") {
		t.Fatalf("provider delete did not invalidate the historical task: agents=%#v err=%v", agents, err)
	}
}

func TestIndexUsesOwnerLanguage(t *testing.T) {
	ctx := context.Background()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	index := []byte(`<html lang="zh-CN"><body><div class="boot-loading"><span class="boot-spinner"></span></div></body></html>`)
	server := New(Config{
		Store: database,
		Web:   fstest.MapFS{"index.html": &fstest.MapFile{Data: index}},
	})
	request := func(acceptLanguage string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "http://example.test/", nil)
		req.Header.Set("Accept-Language", acceptLanguage)
		response := httptest.NewRecorder()
		server.Handler().ServeHTTP(response, req)
		return response
	}

	if _, err := database.UpdateGeneralSettings(ctx, domain.GeneralSettings{Language: domain.LanguageEnglish}); err != nil {
		t.Fatal(err)
	}
	body := request("zh-CN").Body.String()
	if !strings.Contains(body, `lang="en-US"`) {
		t.Fatalf("saved English did not localize the first paint: %s", body)
	}

	if _, err := database.UpdateGeneralSettings(ctx, domain.GeneralSettings{Language: domain.LanguageSimplified}); err != nil {
		t.Fatal(err)
	}
	body = request("en-US").Body.String()
	if !strings.Contains(body, `lang="zh-CN"`) {
		t.Fatalf("saved Chinese changed the first paint: %s", body)
	}

	if _, err := database.UpdateGeneralSettings(ctx, domain.GeneralSettings{Language: domain.LanguageAuto}); err != nil {
		t.Fatal(err)
	}
	body = request("en-US,en;q=0.9").Body.String()
	if !strings.Contains(body, `lang="en-US"`) {
		t.Fatalf("auto language ignored the request locale: %s", body)
	}
}

func TestMissingStaticAssetReturnsNotFound(t *testing.T) {
	t.Parallel()
	server := New(Config{
		Web: fstest.MapFS{
			"index.html": &fstest.MapFile{Data: []byte("<html>app</html>")},
		},
	})
	request := httptest.NewRequest(http.MethodGet, "http://example.test/missing.js", nil)
	response := httptest.NewRecorder()
	server.Handler().ServeHTTP(response, request)
	if response.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d with %q", response.Code, response.Body.String())
	}
}

func TestStableStaticAssetNamesAreRevalidated(t *testing.T) {
	t.Parallel()
	server := New(Config{
		Web: fstest.MapFS{
			"index.html": &fstest.MapFile{Data: []byte("<html>app</html>")},
			"app.js":     &fstest.MapFile{Data: []byte("console.log('app')")},
		},
	})
	request := httptest.NewRequest(http.MethodGet, "http://example.test/app.js", nil)
	response := httptest.NewRecorder()
	server.Handler().ServeHTTP(response, request)
	if response.Code != http.StatusOK || response.Header().Get("Cache-Control") != "no-cache" {
		t.Fatalf("stable asset was not revalidated: status=%d cache=%q", response.Code, response.Header().Get("Cache-Control"))
	}
}

func TestVersionedStaticAssetIsCompressedImmutableAndRevalidated(t *testing.T) {
	t.Parallel()
	server := New(Config{Web: fstest.MapFS{
		"index.html": &fstest.MapFile{Data: []byte("<html>app</html>")},
		"app.js":     &fstest.MapFile{Data: bytes.Repeat([]byte("console.log('app');"), 100)},
	}})
	request := httptest.NewRequest(http.MethodGet, "http://example.test/app.js?v=abc123", nil)
	request.Header.Set("Accept-Encoding", "gzip")
	response := httptest.NewRecorder()
	server.Handler().ServeHTTP(response, request)
	if response.Code != http.StatusOK || response.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("versioned asset was not compressed: status=%d encoding=%q", response.Code, response.Header().Get("Content-Encoding"))
	}
	if cache := response.Header().Get("Cache-Control"); !strings.Contains(cache, "immutable") {
		t.Fatalf("versioned asset cache policy = %q", cache)
	}
	etag := response.Header().Get("ETag")
	if etag == "" {
		t.Fatal("versioned asset omitted ETag")
	}
	revalidate := httptest.NewRequest(http.MethodGet, "http://example.test/app.js?v=abc123", nil)
	revalidate.Header.Set("Accept-Encoding", "gzip")
	revalidate.Header.Set("If-None-Match", etag)
	notModified := httptest.NewRecorder()
	server.Handler().ServeHTTP(notModified, revalidate)
	if notModified.Code != http.StatusNotModified {
		t.Fatalf("ETag revalidation status = %d", notModified.Code)
	}
}

func TestHashedStaticAssetIsImmutableWithoutVersionQuery(t *testing.T) {
	t.Parallel()
	server := New(Config{Web: fstest.MapFS{
		"index.html":              &fstest.MapFile{Data: []byte("<html>app</html>")},
		"app.10a0e87f92c5.js":     &fstest.MapFile{Data: []byte("console.log('app')")},
		"styles.f5b3ae2b7ccb.css": &fstest.MapFile{Data: []byte("body{margin:0}")},
		"app.js":                  &fstest.MapFile{Data: []byte("console.log('dev')")},
	}})
	for _, name := range []string{"app.10a0e87f92c5.js", "styles.f5b3ae2b7ccb.css"} {
		request := httptest.NewRequest(http.MethodGet, "http://example.test/"+name, nil)
		response := httptest.NewRecorder()
		server.Handler().ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("%s status = %d", name, response.Code)
		}
		if cache := response.Header().Get("Cache-Control"); !strings.Contains(cache, "immutable") {
			t.Fatalf("hashed asset %s cache policy = %q", name, cache)
		}
	}
	// An unhashed name stays revalidated even though other build outputs carry
	// content hashes.
	request := httptest.NewRequest(http.MethodGet, "http://example.test/app.js", nil)
	response := httptest.NewRecorder()
	server.Handler().ServeHTTP(response, request)
	if cache := response.Header().Get("Cache-Control"); cache != "no-cache" {
		t.Fatalf("unhashed asset cache policy = %q", cache)
	}
}

func TestTaskHTTPManualCreateAndStart(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is unavailable")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	gitHelper(t, root, "init", "-b", "main")
	gitHelper(t, root, "commit", "--allow-empty", "-m", "base")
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
	project := domain.Project{ID: "project-http-manual", Name: "Manual", ProjectType: "git", CreatedAt: now, UpdatedAt: now}
	workspace := domain.Workspace{ID: "workspace-http-manual", ProjectID: project.ID, Name: "local", Locality: "local", Transport: "native", RootPath: root, Health: "ready", CreatedAt: now, UpdatedAt: now}
	envGroup := domain.EnvGroup{ID: "env-http-manual", Name: "stub", ProviderID: "stub", Backend: "stub", Revision: 1, Environment: map[string]string{}, SecretRefs: map[string]string{}, CreatedAt: now, UpdatedAt: now}
	model := domain.Model{ID: "model-http-manual", DisplayName: "Stub", ProviderID: "stub", Backend: "stub", WireModel: "stub", DefaultEnvGroupID: envGroup.ID, CreatedAt: now, UpdatedAt: now}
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
	appService := app.NewService(database, secretStore, app.StubExecutor{})
	appService.SetWorkspacePreparer(execution.WorkspacePreparer{})
	authService := auth.NewService(database, "setup-test", time.Hour)
	server := httptest.NewServer(New(Config{Store: database, Auth: authService, App: appService}).Handler())
	defer server.Close()
	client := newCookieClient(t)
	csrf := registerOwner(t, client, server.URL)
	response := requestJSON(t, client, http.MethodPost, server.URL+"/api/v1/tasks", map[string]any{
		"project_id": project.ID, "workspace_id": workspace.ID, "title": "configure first", "request": "run later",
		"model_id": model.ID, "start_mode": "manual", "isolation": "worktree",
		"stream_idle_timeout_ms": 90000, "stream_max_retries": 4,
	}, csrf)
	if response.StatusCode != http.StatusCreated {
		t.Fatalf("manual create status = %d", response.StatusCode)
	}
	var created map[string]any
	decodeResponse(t, response, &created)
	taskPayload := created["task"].(map[string]any)
	if taskPayload["status"] != "draft" || created["turn"] != nil {
		t.Fatalf("manual create response = %#v", created)
	}
	taskID := taskPayload["id"].(string)
	taskCode := taskPayload["code"].(string)
	idParts := regexp.MustCompile(`^task_([0-9]{3,})_[0-9a-f]{6}$`).FindStringSubmatch(taskID)
	if idParts == nil || taskCode != "task-"+idParts[1] {
		t.Fatalf("draft ID %q does not match code %q", taskID, taskCode)
	}
	response = requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/tasks/"+taskID, nil, "")
	if response.StatusCode != http.StatusOK {
		t.Fatalf("draft detail status = %d", response.StatusCode)
	}
	var detail map[string]any
	decodeResponse(t, response, &detail)
	agents := detail["agents"].([]any)
	if len(agents) != 1 || agents[0].(map[string]any)["agent_id"] != "main" {
		t.Fatalf("draft detail agents = %#v", agents)
	}
	mainAgent := agents[0].(map[string]any)
	if mainAgent["stream_idle_timeout_ms"] != float64(90000) || mainAgent["stream_max_retries"] != float64(4) {
		t.Fatalf("draft stream settings = %#v", mainAgent)
	}
	if turns, ok := detail["turns"].([]any); ok && len(turns) != 0 {
		t.Fatalf("draft detail turns = %#v", turns)
	}
	response = requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/tasks/"+taskID+"/agents/main/conversation", nil, "")
	if response.StatusCode != http.StatusOK {
		t.Fatalf("draft conversation status = %d", response.StatusCode)
	}
	var conversation map[string]any
	decodeResponse(t, response, &conversation)
	if items := conversation["conversation"].(map[string]any)["items"].([]any); len(items) != 0 {
		t.Fatalf("draft conversation items = %#v", items)
	}
	response = requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/tasks/"+taskID+"/agents/main/context", nil, "")
	if response.StatusCode != http.StatusOK {
		t.Fatalf("draft context status = %d", response.StatusCode)
	}
	var taskContext map[string]any
	decodeResponse(t, response, &taskContext)
	if contextAgent := taskContext["context"].(map[string]any)["agent_id"]; contextAgent != nil && contextAgent != "" {
		t.Fatalf("draft context unexpectedly has active agent = %#v", taskContext["context"])
	}
	response = requestJSON(t, client, http.MethodPost, server.URL+"/api/v1/tasks/"+taskID+"/start", map[string]any{}, csrf)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("manual start status = %d", response.StatusCode)
	}
	var started map[string]any
	decodeResponse(t, response, &started)
	startedTask := started["task"].(map[string]any)
	if started["started"] != true || started["turn"] == nil || startedTask["status"] != "active" {
		t.Fatalf("manual start response = %#v", started)
	}
	wantPath := filepath.Join(filepath.Dir(root), ".aha2-worktrees", taskID)
	wantBranch := "aha/" + taskID
	if startedTask["id"] != taskID || startedTask["task_workspace_path"] != wantPath || startedTask["task_branch"] != wantBranch {
		t.Fatalf("started task = %#v, want ID %q, path %q and branch %q", startedTask, taskID, wantPath, wantBranch)
	}
	if branch := gitHelper(t, wantPath, "branch", "--show-current"); branch != wantBranch {
		t.Fatalf("checked-out branch = %q, want %q", branch, wantBranch)
	}
	wantScratch := filepath.Join(wantPath, ".aha2-context", taskID, "scratch", "main")
	if scratch, err := workspacepkg.AgentScratchDir(workspace, wantPath, taskID, "main"); err != nil || scratch != wantScratch {
		t.Fatalf("agent scratch = %q, want %q, err = %v", scratch, wantScratch, err)
	}
}

func TestJSONResponsesAreNotCached(t *testing.T) {
	t.Parallel()
	response := httptest.NewRecorder()
	writeJSON(response, http.StatusOK, map[string]any{"ok": true})
	if response.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("JSON response cache policy = %q", response.Header().Get("Cache-Control"))
	}
}

func TestOriginPolicyCanBeExplicitlyRelaxed(t *testing.T) {
	t.Parallel()
	request := httptest.NewRequest(http.MethodPost, "http://internal.test/api/v1/auth/login", nil)
	request.Header.Set("Origin", "https://public.example")

	if New(Config{}).sameOrigin(request) {
		t.Fatal("strict origin policy accepted a mismatched host")
	}
	if !New(Config{AllowCrossOrigin: true}).sameOrigin(request) {
		t.Fatal("relaxed origin policy rejected a mismatched host")
	}
}

func TestWriteSSEIncludesSequenceID(t *testing.T) {
	t.Parallel()
	response := httptest.NewRecorder()
	writeSSE(response, domain.Event{Sequence: 42, Type: "turn_running"})
	body := response.Body.String()
	if !strings.Contains(body, "id: 42\n") || !strings.Contains(body, "event: update\n") {
		t.Fatalf("SSE cursor missing: %q", body)
	}
}

func TestApplyTurnTimingsUsesServerClock(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 9, 2, 10, 0, 0, 0, time.UTC)
	turns := []domain.Turn{{
		Status: domain.TurnRunning, QueuedAt: start, PreparedAt: start.Add(time.Second),
		ContextReadyAt: start.Add(2 * time.Second), SessionReadyAt: start.Add(4 * time.Second),
		StartedAt: start.Add(5 * time.Second), FirstEventAt: start.Add(7 * time.Second),
		BackendFinishedAt: start.Add(11 * time.Second),
	}}
	applyTurnTimings(turns, start.Add(12*time.Second))
	if turns[0].ElapsedMS != 12000 || turns[0].QueueDurationMS != 1000 ||
		turns[0].PrepareDurationMS != 4000 || turns[0].RunDurationMS != 7000 ||
		turns[0].ContextPrepareDurationMS != 1000 || turns[0].SessionWakeDurationMS != 2000 ||
		turns[0].BackendStartDurationMS != 2000 || turns[0].ActiveDurationMS != 4000 ||
		turns[0].FinalizeDurationMS != 1000 {
		t.Fatalf("unexpected server timings: %#v", turns[0])
	}
}

func TestContextUsageUsesBackendSpecificFormula(t *testing.T) {
	t.Parallel()
	current := map[string]any{"input_tokens": float64(1200082)}
	if actual := contextTokensForUsage("codex", current); actual != 1200082 {
		t.Fatalf("codex context input = %v", actual)
	}
	claude := map[string]any{
		"input_tokens": float64(100), "cache_read_input_tokens": float64(80),
		"cache_creation_input_tokens": float64(5),
	}
	if actual := contextTokensForUsage("claude", claude); actual != 185 {
		t.Fatalf("claude effective context input = %v", actual)
	}
	dsh := map[string]any{
		"input_tokens": float64(90), "cached_input_tokens": float64(7),
		"cache_creation_input_tokens": float64(3),
	}
	if actual := contextTokensForUsage("dsh", dsh); actual != 100 {
		t.Fatalf("dsh effective context input = %v", actual)
	}
	turn := domain.Turn{
		ContextWindow: 258400,
		Usage: map[string]any{
			"context_tokens": float64(128592),
		},
	}
	if actual := turnContextPercent(turn); actual != 49.8 {
		t.Fatalf("context percent = %v", actual)
	}
	turn.Usage["context_inconsistent"] = float64(1)
	if actual := turnContextPercent(turn); actual != 0 {
		t.Fatalf("inconsistent context percent = %v", actual)
	}
}

func TestCodexContextSampleUsesLastTokenUsageAndRuntimeWindow(t *testing.T) {
	t.Parallel()
	var record map[string]any
	if err := json.Unmarshal([]byte(`{
		"payload":{"type":"token_count","info":{
			"model_context_window":258400,
			"last_token_usage":{"input_tokens":128592,"cached_input_tokens":127872},
			"total_token_usage":{"input_tokens":4724223}
		}}
	}`), &record); err != nil {
		t.Fatal(err)
	}
	sample, ok := codexContextSample(record)
	if !ok || sample.InputTokens != 128592 || sample.ContextWindow != 258400 {
		t.Fatalf("runtime context sample = %#v, ok=%v", sample, ok)
	}
}

func TestTaskTotalTokensIncludesMainAndSubSessions(t *testing.T) {
	t.Parallel()
	turns := []domain.Turn{
		{
			ID: "main-old", AgentID: "main", Sequence: 1, BackendSessionID: "main-session",
			Usage: map[string]any{"input_tokens": float64(110), "output_tokens": float64(10)},
		},
		{
			ID: "main-new", AgentID: "main", Sequence: 2, BackendSessionID: "main-session",
			Usage: map[string]any{"input_tokens": float64(120), "output_tokens": float64(15)},
		},
		{
			ID: "sub-first", AgentID: "sub-001", Sequence: 3, BackendSessionID: "sub-session",
			Usage: map[string]any{
				"input_tokens": float64(10), "cache_read_input_tokens": float64(2),
				"cache_creation_input_tokens": float64(7), "output_tokens": float64(3),
			},
		},
		{
			ID: "sub-second", AgentID: "sub-001", Sequence: 4, BackendSessionID: "sub-session",
			Usage: map[string]any{
				"input_tokens": float64(5), "cache_read_input_tokens": float64(1),
				"cache_creation_input_tokens": float64(4), "output_tokens": float64(7),
			},
		},
	}
	sessions := []domain.BackendSession{
		{
			ID: "main-session", AgentID: "main", Backend: "codex",
			ContextUsageJSON: `{"input_tokens":100,"output_tokens":10}`,
		},
		{
			ID: "sub-session", AgentID: "sub-001", Backend: "claude",
			ContextUsageJSON: `{"input_tokens":999,"cache_read_input_tokens":999,"output_tokens":999}`,
		},
	}
	if actual := taskTotalTokens(turns, sessions, nil); actual != 149 {
		t.Fatalf("task total tokens = %v", actual)
	}
}

func TestContextMetricsAggregateSessionHistory(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	turn := domain.Turn{
		BackendSessionID: "current", ContextWindow: 1000, PromptChars: 800,
		Usage: map[string]any{
			"input_tokens": float64(200), "cached_input_tokens": float64(160),
			"output_tokens": float64(30), "reasoning_output_tokens": float64(5),
			"context_tokens": float64(50),
		},
	}
	sessions := []domain.BackendSession{
		{
			ID: "old", Backend: "codex", Status: "compacted",
			ContextUsageJSON: `{"input_tokens":100,"cached_input_tokens":80,"output_tokens":10}`,
			CreatedAt:        now.Add(-time.Hour), LastUsedAt: now.Add(-time.Hour),
		},
		{
			ID: "current", Backend: "codex", Status: "active",
			ContextUsageJSON: `{"input_tokens":150,"cached_input_tokens":120,"output_tokens":20,"reasoning_output_tokens":5}`,
			CreatedAt:        now, LastUsedAt: now,
		},
	}
	summaries := []store.SessionUsage{
		{BackendSession: sessions[0], Counters: domain.TokenUsage{Input: 100, CachedInput: 80, Output: 10}, Total: 110},
		{BackendSession: sessions[1], Counters: domain.TokenUsage{Input: 150, CachedInput: 120, Output: 20, Reasoning: 5}, Total: 170},
	}
	metrics := contextMetrics(turn, summaries, activeContextSession(summaries))
	for key, want := range map[string]float64{
		"total_tokens": 280, "history_tokens": 110, "current_total_tokens": 170,
		"input_tokens": 250, "cached_input_tokens": 200, "output_tokens": 30,
		"reasoning_output_tokens": 5, "context_tokens": 50,
	} {
		if got := usageNumber(metrics, key); got != want {
			t.Fatalf("%s = %v, want %v; metrics=%#v", key, got, want, metrics)
		}
	}
	claude := map[string]any{
		"input_tokens": float64(100), "cache_read_input_tokens": float64(80),
		"cache_creation_input_tokens": float64(5), "output_tokens": float64(10),
		"reasoning_output_tokens": float64(3),
	}
	if got := usageTotalTokens(claude, "claude"); got != 195 {
		t.Fatalf("claude total = %v", got)
	}
	dshTurns := []domain.Turn{
		{Usage: map[string]any{"input_tokens": float64(10), "output_tokens": float64(2), "total_tokens": float64(15)}},
		{Usage: map[string]any{"input_tokens": float64(20), "output_tokens": float64(3), "total_tokens": float64(25)}},
	}
	if got := usageTotalTokens(backendSessionTotalUsage("dsh", dshTurns, nil), "dsh"); got != 40 {
		t.Fatalf("dsh session total = %v", got)
	}
	if got := usageCachedTokens(claude); got != 85 {
		t.Fatalf("claude cached = %v", got)
	}
	turn.Status = domain.TurnSucceeded
	summaries[1].Status = "reset"
	metrics = contextMetrics(turn, summaries, activeContextSession(summaries))
	if got := usageNumber(metrics, "context_tokens"); got != 0 || metrics["session_active"] != false {
		t.Fatalf("reset session retained active context: %#v", metrics)
	}
	if got := usageNumber(metrics, "total_tokens"); got != 280 {
		t.Fatalf("reset history total = %v, want 280; metrics=%#v", got, metrics)
	}
	if got, _ := metrics["context_collected"].(bool); got {
		t.Fatalf("reset session reported context_collected=true: %#v", metrics)
	}
	// Heavy-cache Claude session: total must include cache creation tokens so
	// total_tokens >= cached_input_tokens and equals uncached + cached + output.
	heavyClaude := domain.TokenUsage{
		Input: 420_000, CacheRead: 1_020_000_000, CacheWrite: 30_128_763, Output: 2_800_000,
	}
	heavySessions := []store.SessionUsage{{
		BackendSession: domain.BackendSession{ID: "claude-heavy", Backend: "claude", Status: "active"},
		Counters:       heavyClaude,
		Total:          heavyClaude.Total("claude"),
	}}
	heavyMetrics := contextMetrics(domain.Turn{BackendSessionID: "claude-heavy", ContextWindow: 1_000_000}, heavySessions, heavySessions[0])
	if usageNumber(heavyMetrics, "total_tokens") < usageNumber(heavyMetrics, "cached_input_tokens") {
		t.Fatalf("total_tokens < cached_input_tokens: %#v", heavyMetrics)
	}
	wantHeavyTotal := usageNumber(heavyMetrics, "uncached_input_tokens") +
		usageNumber(heavyMetrics, "cache_read_tokens") +
		usageNumber(heavyMetrics, "cache_write_tokens") +
		usageNumber(heavyMetrics, "output_tokens")
	if got := usageNumber(heavyMetrics, "total_tokens"); got != wantHeavyTotal {
		t.Fatalf("heavy total=%v, want uncached+cacheRead+cacheWrite+output=%v; metrics=%#v", got, wantHeavyTotal, heavyMetrics)
	}
	if collected, _ := heavyMetrics["context_collected"].(bool); collected {
		t.Fatalf("missing context_tokens should report context_collected=false: %#v", heavyMetrics)
	}
}

func TestKnowledgeWorkspaceAPI(t *testing.T) {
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
	authService := auth.NewService(database, "setup-test", time.Hour)
	appService := app.NewService(database, secretStore, app.StubExecutor{})
	server := httptest.NewServer(New(Config{Store: database, Auth: authService, App: appService}).Handler())
	defer server.Close()
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	csrf := registerOwner(t, client, server.URL)

	response := requestJSON(t, client, http.MethodPost, server.URL+"/api/v1/projects", map[string]any{
		"name": "Knowledge", "project_type": "git", "default_branch": "main", "knowledge_policy": "disabled",
	}, csrf)
	var payload map[string]any
	decodeResponse(t, response, &payload)
	project := payload["project"].(map[string]any)
	projectID := project["id"].(string)
	if response.StatusCode != http.StatusCreated || project["knowledge_policy"] != "disabled" {
		t.Fatalf("knowledge project creation failed: %d %#v", response.StatusCode, payload)
	}

	response = requestJSON(t, client, http.MethodPost, server.URL+"/api/v1/projects/"+projectID+"/product-lines", map[string]any{
		"name": "Main", "branch_pattern": "main", "default": true,
	}, csrf)
	decodeResponse(t, response, &payload)
	lineID := payload["product_line"].(map[string]any)["id"].(string)
	if response.StatusCode != http.StatusCreated {
		t.Fatalf("product line creation failed: %d %#v", response.StatusCode, payload)
	}

	response = requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/knowledge?scope=project&project_id="+projectID, nil, "")
	decodeResponse(t, response, &payload)
	initialKnowledge := payload["knowledge"].([]any)
	if response.StatusCode != http.StatusOK || len(initialKnowledge) != 1 {
		t.Fatalf("automatic root missing: %d %#v", response.StatusCode, payload)
	}
	root := initialKnowledge[0].(map[string]any)
	rootID := root["id"].(string)
	if root["is_index"] != true || root["status"] != "verified" || root["slug"] != "index" {
		t.Fatalf("automatic root invalid: %#v", root)
	}

	response = requestJSON(t, client, http.MethodPost, server.URL+"/api/v1/knowledge", map[string]any{
		"scope": "project", "project_id": projectID, "product_line_id": lineID, "type": "navigation",
		"title": "Main route", "body": "Read the main package.", "slug": "main-route", "sort_order": 2,
		"confidence": .9, "status": "verified",
	}, csrf)
	decodeResponse(t, response, &payload)
	entry := payload["knowledge"].(map[string]any)
	entryID := entry["id"].(string)
	if response.StatusCode != http.StatusCreated || entry["revision"].(float64) != 1 || entry["parent_id"] != rootID || entry["slug"] != "main-route" || entry["sort_order"].(float64) != 2 || entry["is_index"] != false {
		t.Fatalf("knowledge creation failed: %d %#v", response.StatusCode, payload)
	}
	response = requestJSON(t, client, http.MethodPost, server.URL+"/api/v1/knowledge", map[string]any{
		"scope": "project", "project_id": projectID, "type": "navigation", "title": "Another root",
		"body": "duplicate", "slug": "another-index", "is_index": true,
	}, csrf)
	if response.StatusCode != http.StatusConflict {
		t.Fatalf("duplicate root status=%d", response.StatusCode)
	}
	response = requestJSON(t, client, http.MethodPut, server.URL+"/api/v1/knowledge/"+entryID, map[string]any{
		"scope": "project", "project_id": projectID, "product_line_id": lineID, "type": "navigation",
		"title": "Main route", "body": "Read cmd and internal.", "confidence": .95, "status": "verified",
	}, csrf)
	decodeResponse(t, response, &payload)
	updatedEntry := payload["knowledge"].(map[string]any)
	if response.StatusCode != http.StatusOK || updatedEntry["revision"].(float64) != 2 || updatedEntry["parent_id"] != rootID || updatedEntry["slug"] != "main-route" || updatedEntry["is_index"] != false {
		t.Fatalf("knowledge update failed: %d %#v", response.StatusCode, payload)
	}
	response = requestJSON(t, client, http.MethodPost, server.URL+"/api/v1/knowledge/"+entryID+"/feedback", map[string]any{"kind": "helped"}, csrf)
	decodeResponse(t, response, &payload)
	if response.StatusCode != http.StatusOK || payload["knowledge"].(map[string]any)["helped_count"].(float64) != 1 {
		t.Fatalf("knowledge feedback failed: %d %#v", response.StatusCode, payload)
	}
	current, err := database.Knowledge(ctx, entryID)
	if err != nil {
		t.Fatal(err)
	}
	proposed := current
	proposed.Title, proposed.Body = "Main route revised", "Approved proposal body."
	proposal, err := database.CreateKnowledgeProposal(ctx, domain.KnowledgeProposal{
		ID: "owner-proposal", EntryID: entryID, BaseRevision: current.Revision, Proposed: proposed,
		SourceTaskID: "task-source", SourceTurnID: "turn-source", Status: domain.KnowledgeProposalPending,
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}
	response = requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/knowledge?scope=project&project_id="+projectID, nil, "")
	decodeResponse(t, response, &payload)
	proposals := payload["proposals"].([]any)
	if response.StatusCode != http.StatusOK || len(proposals) != 1 {
		t.Fatalf("knowledge proposals missing: %d %#v", response.StatusCode, payload)
	}
	listedProposal := proposals[0].(map[string]any)
	baseEntry, _ := listedProposal["base_entry"].(map[string]any)
	if listedProposal["id"] != proposal.ID || listedProposal["status"] != "pending" || baseEntry["body"] != current.Body || baseEntry["revision"].(float64) != float64(current.Revision) {
		t.Fatalf("knowledge proposals missing: %d %#v", response.StatusCode, payload)
	}
	response = requestJSON(t, client, http.MethodPost, server.URL+"/api/v1/knowledge/proposals/"+proposal.ID+"/approve", map[string]any{}, csrf)
	decodeResponse(t, response, &payload)
	approvedEntry := payload["knowledge"].(map[string]any)
	feedbackState, _ := approvedEntry["feedback_state"].(string)
	if response.StatusCode != http.StatusOK || payload["proposal"].(map[string]any)["status"] != "approved" || approvedEntry["revision"].(float64) != float64(current.Revision+1) || approvedEntry["status"] != "verified" || approvedEntry["body"] != proposed.Body || approvedEntry["helped_count"].(float64) != 0 || approvedEntry["stale_count"].(float64) != 0 || feedbackState != "" {
		t.Fatalf("proposal approval failed: %d %#v", response.StatusCode, payload)
	}
	response = requestJSON(t, client, http.MethodPost, server.URL+"/api/v1/knowledge/proposals/"+proposal.ID+"/approve", map[string]any{}, csrf)
	if response.StatusCode != http.StatusConflict {
		t.Fatalf("repeat proposal approval status=%d", response.StatusCode)
	}
	response.Body.Close()
	response = requestJSON(t, client, http.MethodPost, server.URL+"/api/v1/knowledge/"+entryID+"/feedback", map[string]any{"kind": "stale"}, csrf)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("stale feedback status=%d body=%s", response.StatusCode, readBody(t, response))
	}
	response.Body.Close()
	response = requestJSON(t, client, http.MethodPost, server.URL+"/api/v1/knowledge/"+entryID+"/feedback", map[string]any{"kind": "helped"}, csrf)
	var feedbackConflict map[string]any
	decodeResponse(t, response, &feedbackConflict)
	if response.StatusCode != http.StatusConflict || feedbackConflict["error"] != "knowledge_feedback_conflict" {
		t.Fatalf("feedback conflict status=%d body=%#v", response.StatusCode, feedbackConflict)
	}
	response = requestJSON(t, client, http.MethodPost, server.URL+"/api/v1/knowledge/"+entryID+"/verify", map[string]any{}, csrf)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("verify knowledge status=%d body=%s", response.StatusCode, readBody(t, response))
	}
	response.Body.Close()
	verifiedEntry, err := database.Knowledge(ctx, entryID)
	if err != nil || verifiedEntry.Status != domain.KnowledgeVerified || verifiedEntry.HelpedCount != 0 || verifiedEntry.StaleCount != 0 || verifiedEntry.FeedbackState != "" {
		t.Fatalf("verified feedback state=%#v err=%v", verifiedEntry, err)
	}
	newProposed := domain.KnowledgeEntry{
		ID: "owner-new-rejected", Scope: "project", ProjectID: projectID, ParentID: rootID, Slug: "owner-new-rejected",
		Type: "practice", Title: "Rejected new entry", Body: "Never publish", Status: domain.KnowledgeCandidate,
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}
	rejectedProposal, err := database.CreateKnowledgeProposal(ctx, domain.KnowledgeProposal{
		ID: "owner-rejected-proposal", EntryID: newProposed.ID, Proposed: newProposed, Status: domain.KnowledgeProposalPending,
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}
	response = requestJSON(t, client, http.MethodPost, server.URL+"/api/v1/knowledge/proposals/"+rejectedProposal.ID+"/reject", map[string]any{"decision_reason": "test rejection"}, csrf)
	decodeResponse(t, response, &payload)
	if response.StatusCode != http.StatusOK || payload["proposal"].(map[string]any)["status"] != "rejected" {
		t.Fatalf("proposal rejection failed: %d %#v", response.StatusCode, payload)
	}
	if _, err := database.Knowledge(ctx, newProposed.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("rejected new proposal was published: %v", err)
	}
	response = requestJSON(t, client, http.MethodPut, server.URL+"/api/v1/knowledge/"+rootID, map[string]any{
		"scope": "project", "project_id": projectID, "type": "navigation", "title": "Knowledge home",
		"body": "Start here.", "confidence": 1, "status": "verified",
	}, csrf)
	decodeResponse(t, response, &payload)
	updatedRoot := payload["knowledge"].(map[string]any)
	if response.StatusCode != http.StatusOK || updatedRoot["title"] != "Knowledge home" || updatedRoot["is_index"] != true || updatedRoot["status"] != "verified" {
		t.Fatalf("root edit failed: %d %#v", response.StatusCode, payload)
	}
	response = requestJSON(t, client, http.MethodPut, server.URL+"/api/v1/knowledge/"+rootID, map[string]any{
		"scope": "project", "project_id": projectID, "type": "navigation", "title": "Not a root",
		"body": "Invalid.", "confidence": 1, "status": "verified", "is_index": false,
	}, csrf)
	if response.StatusCode != http.StatusConflict {
		t.Fatalf("root conversion status=%d", response.StatusCode)
	}
	response.Body.Close()
	response = requestJSON(t, client, http.MethodDelete, server.URL+"/api/v1/knowledge/"+rootID, nil, csrf)
	if response.StatusCode != http.StatusConflict {
		t.Fatalf("root deletion status=%d", response.StatusCode)
	}
	response.Body.Close()
	rootBeforeGET, _ := database.Knowledge(ctx, rootID)
	for range 3 {
		response = requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/knowledge?scope=project&project_id="+projectID, nil, "")
		decodeResponse(t, response, &payload)
		if response.StatusCode != http.StatusOK || len(payload["knowledge"].([]any)) != 2 {
			t.Fatalf("knowledge list failed: %d %#v", response.StatusCode, payload)
		}
	}
	rootAfterGET, _ := database.Knowledge(ctx, rootID)
	if rootBeforeGET.Revision != rootAfterGET.Revision || !rootBeforeGET.UpdatedAt.Equal(rootAfterGET.UpdatedAt) {
		t.Fatalf("knowledge list failed: %d %#v", response.StatusCode, payload)
	}
}

func requestJSON(t *testing.T, client *http.Client, method, url string, payload any, csrf string) *http.Response {
	t.Helper()
	var body io.Reader
	if payload != nil {
		data, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		body = bytes.NewReader(data)
	}
	request, err := http.NewRequest(method, url, body)
	if err != nil {
		t.Fatal(err)
	}
	if payload != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if csrf != "" {
		request.Header.Set("X-CSRF-Token", csrf)
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	return response
}

func decodeResponse(t *testing.T, response *http.Response, destination any) {
	t.Helper()
	defer response.Body.Close()
	if err := json.NewDecoder(response.Body).Decode(destination); err != nil {
		t.Fatal(err)
	}
}
