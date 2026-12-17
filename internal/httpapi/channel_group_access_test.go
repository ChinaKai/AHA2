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
type groupAccessAPIFixture struct {
	ctx        context.Context
	dbPath     string
	database   *store.Store
	appService *app.Service
	server     *httptest.Server
	client     *http.Client
	csrf       string
	ownerID    string
	project    domain.Project
	workspace  domain.Workspace
	instance   domain.ChannelInstance
	endpoint   domain.ChannelEndpoint
	model      domain.Model
}

// newGroupAccessAPIFixture serves the API over a channel instance with one
// group conversation (oc_group_api, no host Task yet) and one business
// Project with a Workspace the group may read.
func newGroupAccessAPIFixture(t *testing.T) groupAccessAPIFixture {
	t.Helper()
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
	return groupAccessAPIFixture{
		ctx: ctx, dbPath: dbPath, database: database, appService: appService, server: server, client: client,
		csrf: csrf, ownerID: ownerID, project: project, workspace: workspace, instance: instance, endpoint: endpoint, model: model,
	}
}

func TestChannelGroupAccessAPI(t *testing.T) {
	fixture := newGroupAccessAPIFixture(t)
	ctx, dbPath, database, server, client := fixture.ctx, fixture.dbPath, fixture.database, fixture.server, fixture.client
	csrf, ownerID, project, workspace, instance := fixture.csrf, fixture.ownerID, fixture.project, fixture.workspace, fixture.instance
	const chat = "oc_group_api"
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

// Review task-1183: DELETE /api/v1/projects/{id} on the business Project two
// groups read. oc_group_moved already talked and its host Task moved into the
// Workspace; oc_group_api only saved the setting. A running group Turn is a
// conflict with nothing deleted; afterwards the Project goes, the host Task
// returns to the channel Workspace and no access row is left pointing at the
// deleted Workspace.
func TestDeleteProjectReleasesGroupWorkspaceAPI(t *testing.T) {
	fixture := newGroupAccessAPIFixture(t)
	ctx, database := fixture.ctx, fixture.database
	const saved, moved = "oc_group_api", "oc_group_moved"
	host, err := fixture.appService.CreateTask(ctx, app.CreateTaskInput{
		ProjectID: fixture.instance.HostProjectID, WorkspaceID: fixture.workspace.ID, Title: "group", Request: "group",
		ModelID: fixture.model.ID, StartMode: "manual", Isolation: "inplace", Filesystem: "read-only", Approval: "never",
		CollaborationMode: "single", MaxAgents: 1, AllowSystemProject: true, ChannelGroupWorkspace: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	ordinary, err := fixture.appService.CreateTask(ctx, app.CreateTaskInput{
		ProjectID: fixture.project.ID, WorkspaceID: fixture.workspace.ID, Title: "ordinary", Request: "ordinary",
		ModelID: fixture.model.ID, StartMode: "manual", Isolation: "inplace",
	})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := database.CreateChannelConversation(ctx, domain.ChannelConversation{
		ID: "conversation-group-moved", InstanceID: fixture.instance.ID, EndpointID: fixture.endpoint.ID, ScopeKeyVersion: 2,
		ScopeKey: "scope-group-moved", ExternalChatID: moved, HostTaskID: host.ID, Status: "active", CreatedAt: now, UpdatedAt: now,
	}, domain.ChannelSession{ID: "session-group-moved", Generation: 1, Mode: "group_qa", Status: "active", StartedAt: now}); err != nil {
		t.Fatal(err)
	}
	for _, chat := range []string{saved, moved} {
		response := requestJSON(t, fixture.client, http.MethodPut,
			fixture.server.URL+"/api/v1/channel-instances/"+fixture.instance.ID+"/conversations/groups/"+chat+"/access",
			map[string]any{"workspace_id": fixture.workspace.ID, "knowledge_enabled": true}, fixture.csrf)
		var body map[string]any
		decodeResponse(t, response, &body)
		if response.StatusCode != http.StatusOK {
			t.Fatalf("save %s access: %d %#v", chat, response.StatusCode, body)
		}
	}
	message := domain.Message{ID: "message-group-moved", TaskID: host.ID, Role: "user", Sender: "channel", Content: "hi", CreatedAt: now}
	round := domain.TaskRound{ID: "round-group-moved", TaskID: host.ID, InputMessageID: message.ID, Status: domain.RoundRunning, CreatedAt: now, StartedAt: now}
	turn := domain.Turn{
		ID: "turn-group-moved", TaskID: host.ID, RoundID: round.ID, AgentID: "main", InputMessageID: message.ID,
		Status: domain.TurnRunning, RuntimeConfigSnapshotID: host.RuntimeConfigSnapshotID, Attempt: 1, Required: true,
		QueuedAt: now, PreparedAt: now, StartedAt: now,
	}
	if _, _, err := database.CreateMessageRoundAndTurn(ctx, message, round, turn); err != nil {
		t.Fatal(err)
	}
	deleteProject := func() (int, map[string]any) {
		t.Helper()
		response := requestJSON(t, fixture.client, http.MethodDelete, fixture.server.URL+"/api/v1/projects/"+fixture.project.ID, nil, fixture.csrf)
		var body map[string]any
		decodeResponse(t, response, &body)
		return response.StatusCode, body
	}
	accessCount := func(workspaceID string) int {
		t.Helper()
		raw, err := sql.Open("sqlite", fixture.dbPath+"?_pragma=busy_timeout(5000)")
		if err != nil {
			t.Fatal(err)
		}
		defer raw.Close()
		var count int
		if err := raw.QueryRow(`SELECT COUNT(*) FROM channel_group_access WHERE workspace_id=?`, workspaceID).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}

	if status, body := deleteProject(); status != http.StatusConflict || body["error"] != "active_turn_exists" {
		t.Fatalf("delete under a running group Turn: %d %#v", status, body)
	}
	if _, err := database.Project(ctx, fixture.project.ID); err != nil {
		t.Fatalf("refused delete removed the project: %v", err)
	}
	if _, err := database.Workspace(ctx, fixture.workspace.ID); err != nil {
		t.Fatalf("refused delete removed the workspace: %v", err)
	}
	// Refused up front: the Project's own Tasks are not half-deleted.
	if _, err := database.Task(ctx, ordinary.ID); err != nil {
		t.Fatalf("refused delete removed the project's task: %v", err)
	}
	if count := accessCount(fixture.workspace.ID); count != 2 {
		t.Fatalf("refused delete changed group access: %d rows still select the workspace", count)
	}

	turn.Status, turn.FinishedAt = domain.TurnSucceeded, time.Now().UTC()
	if err := database.UpdateTurn(ctx, turn, domain.TurnRunning); err != nil {
		t.Fatal(err)
	}
	round.Status, round.FinishedAt = domain.RoundCompleted, time.Now().UTC()
	if err := database.UpdateRound(ctx, round, domain.RoundRunning); err != nil {
		t.Fatal(err)
	}
	if status, body := deleteProject(); status != http.StatusOK {
		t.Fatalf("delete after the Turn finished: %d %#v", status, body)
	}
	if _, err := database.Project(ctx, fixture.project.ID); err == nil {
		t.Fatal("project survived the delete")
	}
	stored, err := database.Task(ctx, host.ID)
	if err != nil {
		t.Fatalf("group host Task deleted with the business project: %v", err)
	}
	if stored.ProjectID != fixture.instance.HostProjectID || stored.WorkspaceID != fixture.instance.ExecutionWorkspaceID() {
		t.Fatalf("group host after delete: %s/%s", stored.ProjectID, stored.WorkspaceID)
	}
	if count := accessCount(fixture.workspace.ID); count != 0 {
		t.Fatalf("%d orphan group access rows", count)
	}
	for _, chat := range []string{saved, moved} {
		if access, err := database.ChannelGroupAccess(ctx, fixture.instance.ID, chat); err != nil || access.WorkspaceID != "" || access.KnowledgeEnabled {
			t.Fatalf("%s access after delete: %+v %v", chat, access, err)
		}
	}
}
