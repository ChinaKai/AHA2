package httpapi

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/auth"
	"github.com/ChinaKai/AHA2/internal/channel"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/secrets"
	"github.com/ChinaKai/AHA2/internal/store"
)

// The group access API: the conversation list carries each group's access and
// the selectable Workspaces, the save refuses knowledge without a Workspace,
// unknown groups and invalid Workspaces, writes an audit event, and the old
// instance-wide knowledge routes are gone.
func TestChannelGroupAccessAPI(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	dbPath := filepath.Join(dataDir, "aha2.db")
	database, err := store.Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	secretStore, err := secrets.Open(filepath.Join(dataDir, "secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	appService := app.NewService(database, secretStore, app.StubExecutor{})
	t.Cleanup(func() { _ = appService.Shutdown(context.Background()) })
	channels := channel.New(channel.Config{Store: database, App: appService, Secrets: secretStore, DataDir: dataDir, RuntimeDevice: "device"})
	server := httptest.NewServer(New(Config{
		Store: database, Auth: auth.NewService(database, "setup-test", time.Hour),
		App: appService, Secrets: secretStore, Channels: channels,
	}).Handler())
	t.Cleanup(server.Close)
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	response := requestJSON(t, client, http.MethodPost, server.URL+"/api/v1/auth/register", map[string]any{
		"setup_token": "setup-test", "username": "owner", "password": "correct-horse-battery",
	}, "")
	var registration map[string]any
	decodeResponse(t, response, &registration)
	csrf, _ := registration["csrf_token"].(string)
	owner, _ := registration["owner"].(map[string]any)
	ownerID, _ := owner["id"].(string)
	if csrf == "" || ownerID == "" {
		t.Fatalf("registration=%#v", registration)
	}

	now := time.Now().UTC()
	project := seedRouteProject(t, database, "project_group_api")
	workspace := domain.Workspace{
		ID: "workspace-group-api", ProjectID: project.ID, Name: "main", Locality: "local", Transport: "native",
		RootPath: t.TempDir(), Health: "ready", AgentAPIMode: "auto", CreatedAt: now, UpdatedAt: now,
	}
	if err := database.CreateWorkspace(ctx, workspace); err != nil {
		t.Fatal(err)
	}
	// A runtime the channel can resolve for the business Workspace.
	provider := domain.Provider{ID: "provider-stub", Name: "Stub", AuthStyle: "none", CreatedAt: now, UpdatedAt: now}
	env := domain.EnvGroup{ID: "env-stub", Name: "Stub", ProviderID: provider.ID, Backend: "stub", Revision: 1, Environment: map[string]string{}, SecretRefs: map[string]string{}, CreatedAt: now, UpdatedAt: now}
	model := domain.Model{ID: "model-stub", DisplayName: "Stub", ProviderID: provider.ID, Source: "provider", Backend: "stub", WireModel: "stub", DefaultEnvGroupID: env.ID, CreatedAt: now, UpdatedAt: now}
	if err := database.UpsertProvider(ctx, provider); err != nil {
		t.Fatal(err)
	}
	if err := database.UpsertEnvGroup(ctx, env); err != nil {
		t.Fatal(err)
	}
	if err := database.UpsertModel(ctx, model); err != nil {
		t.Fatal(err)
	}
	plugin := domain.ChannelPlugin{
		ID: "plugin-group-api", ProviderKey: "feishu", DisplayName: "Feishu",
		ManifestVersion: 1, PackageVersion: "1", ProtocolMin: 1, ProtocolMax: 1,
		ExecutablePath: "/bin/true", ExecutableSHA256: "digest", InstallState: "installed", Enabled: true, Revision: 1,
		DiscoveredAt: now, UpdatedAt: now,
	}
	if err := database.UpsertChannelPlugin(ctx, plugin); err != nil {
		t.Fatal(err)
	}
	instance, err := channels.CreateInstance(ctx, ownerID, plugin.ID, "Group API", "group-api-create")
	if err != nil {
		t.Fatal(err)
	}
	instance.Status = "ready"
	if instance, err = database.UpdateChannelInstance(ctx, instance, instance.Revision); err != nil {
		t.Fatal(err)
	}
	endpoint, err := database.ChannelEndpoint(ctx, instance.ID, domain.ChannelEndpointGroupDigitalHuman)
	if err != nil {
		t.Fatal(err)
	}
	const chat = "oc_group_api"
	if err := database.CreateChannelConversation(ctx, domain.ChannelConversation{
		ID: "conversation-group-api", InstanceID: instance.ID, EndpointID: endpoint.ID, ScopeKeyVersion: 2,
		ScopeKey: "scope-group-api", ExternalChatID: chat, Status: "active", CreatedAt: now, UpdatedAt: now,
	}, domain.ChannelSession{ID: "session-group-api", Generation: 1, Mode: "group_qa", Status: "active", StartedAt: now}); err != nil {
		t.Fatal(err)
	}
	base := server.URL + "/api/v1/channel-instances/" + instance.ID

	listGroup := func() (map[string]any, []any) {
		t.Helper()
		response := requestJSON(t, client, http.MethodGet, base+"/conversations", nil, "")
		var payload map[string]any
		decodeResponse(t, response, &payload)
		if response.StatusCode != http.StatusOK {
			t.Fatalf("conversations status=%d payload=%#v", response.StatusCode, payload)
		}
		options, _ := payload["workspace_options"].([]any)
		for _, raw := range payload["conversations"].([]any) {
			item := raw.(map[string]any)
			if item["id"] == "conversation-group-api" {
				access, _ := item["group_access"].(map[string]any)
				return access, options
			}
		}
		t.Fatalf("group missing from conversations: %#v", payload)
		return nil, nil
	}
	access, options := listGroup()
	if access == nil || access["workspace_id"] != "" || access["knowledge_enabled"] != false || access["chat_id"] != chat {
		t.Fatalf("default group access=%#v", access)
	}
	if len(options) != 1 || options[0].(map[string]any)["id"] != workspace.ID || options[0].(map[string]any)["project_name"] != project.Name {
		t.Fatalf("workspace options=%#v (channel host workspace must not be listed)", options)
	}

	put := func(chatID string, payload map[string]any, token string) (int, map[string]any) {
		t.Helper()
		response := requestJSON(t, client, http.MethodPut, base+"/conversations/groups/"+chatID+"/access", payload, token)
		var body map[string]any
		decodeResponse(t, response, &body)
		return response.StatusCode, body
	}
	refusals := []struct {
		name    string
		chat    string
		payload map[string]any
		token   string
		status  int
		code    string
	}{
		{"knowledge without workspace", chat, map[string]any{"workspace_id": "", "knowledge_enabled": true}, csrf, http.StatusBadRequest, "channel_group_knowledge_requires_workspace"},
		{"missing field", chat, map[string]any{"workspace_id": workspace.ID}, csrf, http.StatusBadRequest, "invalid_json"},
		{"channel workspace", chat, map[string]any{"workspace_id": instance.HostWorkspaceID, "knowledge_enabled": false}, csrf, http.StatusBadRequest, "channel_group_workspace_invalid"},
		{"unknown group", "oc_unknown", map[string]any{"workspace_id": workspace.ID, "knowledge_enabled": false}, csrf, http.StatusNotFound, "channel_group_not_found"},
		{"no csrf", chat, map[string]any{"workspace_id": workspace.ID, "knowledge_enabled": true}, "", http.StatusForbidden, ""},
	}
	for _, refusal := range refusals {
		status, body := put(refusal.chat, refusal.payload, refusal.token)
		if status != refusal.status || (refusal.code != "" && body["error"] != refusal.code) {
			t.Fatalf("%s: status=%d body=%#v", refusal.name, status, body)
		}
	}
	if stored, err := database.ChannelGroupAccess(ctx, instance.ID, chat); err != nil || stored.WorkspaceID != "" || stored.KnowledgeEnabled {
		t.Fatalf("refused saves changed access: %+v %v", stored, err)
	}

	status, body := put(chat, map[string]any{"workspace_id": workspace.ID, "knowledge_enabled": true}, csrf)
	saved, _ := body["group_access"].(map[string]any)
	if status != http.StatusOK || saved["workspace_id"] != workspace.ID || saved["project_id"] != project.ID ||
		saved["workspace_name"] != "main" || saved["knowledge_enabled"] != true {
		t.Fatalf("save status=%d body=%#v", status, body)
	}
	access, _ = listGroup()
	if access["workspace_id"] != workspace.ID || access["knowledge_enabled"] != true || access["project_name"] != project.Name {
		t.Fatalf("listed access after save=%#v", access)
	}
	raw, err := sql.Open("sqlite", dbPath+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	var audits int
	if err := raw.QueryRow(`SELECT COUNT(*) FROM audit_events WHERE action='channel.group_access.update' AND resource_id=? AND owner_id=?
		AND data_json LIKE '%"knowledge_enabled":true%'`, instance.ID, ownerID).Scan(&audits); err != nil || audits != 1 {
		t.Fatalf("audit events=%d err=%v", audits, err)
	}

	for _, path := range []string{"/knowledge-bindings", "/knowledge-bindings/group", "/knowledge-policy"} {
		for _, method := range []string{http.MethodGet, http.MethodPut} {
			response := requestJSON(t, client, method, base+path, map[string]any{}, csrf)
			response.Body.Close()
			if response.StatusCode != http.StatusNotFound && response.StatusCode != http.StatusMethodNotAllowed {
				t.Fatalf("retired route %s %s answered %d", method, path, response.StatusCode)
			}
		}
	}
}
