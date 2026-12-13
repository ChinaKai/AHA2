package httpapi

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/auth"
	"github.com/ChinaKai/AHA2/internal/channel"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

// A create whose group choice passed the check before the Task existed, but
// one of whose picked groups was unbound from the source before the handoff,
// creates the Task once, moves no group, and says so: the warning names the
// picked group that changed, does not ask to choose again (the Task already
// exists) and does not list the source's other groups.
//
// Layer: HTTP create handler with the real channel service and an isolated
// database. The binding change is made by a trigger in that database on the
// new Task's row, which the handler inserts after the check and before the
// handoff; nothing in the server is switched for the test.
func TestCreateWhosePickedGroupChangesBeforeTheHandoffMovesNoGroup(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	database, err := store.Open(ctx, filepath.Join(dataDir, "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	appService := app.NewService(database, nil, app.StubExecutor{})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = appService.Shutdown(ctx)
	})
	channelService := channel.New(channel.Config{Store: database, App: appService, DataDir: dataDir})
	server := httptest.NewServer(New(Config{
		Store: database, Auth: auth.NewService(database, "setup-test", time.Hour),
		App: appService, Channels: channelService,
	}).Handler())
	t.Cleanup(server.Close)
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	csrf := registerOwner(t, client, server.URL)
	owner, err := database.OwnerByUsername(ctx, "owner")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	env := domain.EnvGroup{ID: "changed-env", Name: "Changed", ProviderID: "stub", Backend: "stub", Revision: 1, Environment: map[string]string{}, SecretRefs: map[string]string{}, CreatedAt: now, UpdatedAt: now}
	model := domain.Model{ID: "changed-model", DisplayName: "Changed", ProviderID: "stub", Backend: "stub", WireModel: "stub", DefaultEnvGroupID: env.ID, CreatedAt: now, UpdatedAt: now}
	if err := database.UpsertEnvGroup(ctx, env); err != nil {
		t.Fatal(err)
	}
	if err := database.UpsertModel(ctx, model); err != nil {
		t.Fatal(err)
	}
	project := domain.Project{ID: "changed-project", Name: "Firmware", DefaultWorkspaceID: "changed-workspace", KnowledgePolicy: "enabled", CreatedAt: now, UpdatedAt: now}
	workspace := domain.Workspace{ID: project.DefaultWorkspaceID, ProjectID: project.ID, Name: "Firmware", Locality: "local", Transport: "native", RootPath: dataDir, Health: "ready", AgentAPIMode: "global", AgentAPIStatus: "unknown", CreatedAt: now, UpdatedAt: now}
	if err := database.CreateProject(ctx, project); err != nil {
		t.Fatal(err)
	}
	if err := database.CreateWorkspace(ctx, workspace); err != nil {
		t.Fatal(err)
	}
	source, err := appService.CreateTask(ctx, app.CreateTaskInput{
		ProjectID: project.ID, WorkspaceID: workspace.ID, Title: "来源", Request: "来源",
		Isolation: "inplace", Backend: model.Backend, ModelSource: model.Source, ModelID: model.ID, WireModel: model.WireModel,
		Filesystem: "workspace-write", Approval: "never", CollaborationMode: "single", MaxAgents: 1, KnowledgePolicy: "inherit",
	})
	if err != nil {
		t.Fatal(err)
	}
	plugin := domain.ChannelPlugin{
		ID: "changed-plugin", ProviderKey: "feishu", DisplayName: "飞书", ManifestVersion: 1, PackageVersion: "1",
		ProtocolMin: 1, ProtocolMax: 1, InstallState: "installed", Enabled: true, Revision: 1, DiscoveredAt: now, UpdatedAt: now,
	}
	if err := database.UpsertChannelPlugin(ctx, plugin); err != nil {
		t.Fatal(err)
	}
	hostProject := domain.Project{ID: "changed-host-project", Name: "Channel", ProjectType: "channel", DefaultWorkspaceID: "changed-host-workspace", KnowledgePolicy: "enabled", CreatedAt: now, UpdatedAt: now}
	hostWorkspace := domain.Workspace{ID: hostProject.DefaultWorkspaceID, ProjectID: hostProject.ID, Name: "Channel", Locality: "local", Transport: "native", RootPath: dataDir, Health: "ready", AgentAPIMode: "global", AgentAPIStatus: "unknown", CreatedAt: now, UpdatedAt: now}
	instance := domain.ChannelInstance{
		ID: "changed-instance", PluginID: plugin.ID, OwnerID: owner.ID, RuntimeDeviceID: "local",
		Name: "团队飞书", Status: "ready", Revision: 1, HostProjectID: hostProject.ID, HostWorkspaceID: hostWorkspace.ID,
		Config: map[string]any{"operation_scope_mode": "all"}, CreatedAt: now, UpdatedAt: now,
	}
	endpoint := domain.ChannelEndpoint{ID: "changed-endpoint", InstanceID: instance.ID, Kind: domain.ChannelEndpointGroupDigitalHuman, Enabled: true, Config: map[string]any{}, CreatedAt: now, UpdatedAt: now}
	if err := database.CreateChannelInstanceWithHost(ctx, hostProject, hostWorkspace, instance, []domain.ChannelEndpoint{endpoint}); err != nil {
		t.Fatal(err)
	}
	routes := map[string]domain.ChannelTaskRoute{}
	for _, group := range []struct{ id, name string }{{"changed-a", "研发群"}, {"changed-b", "测试群"}, {"changed-c", "产品群"}} {
		conversation := domain.ChannelConversation{
			ID: group.id, InstanceID: instance.ID, EndpointID: endpoint.ID, ScopeKeyVersion: 2, ScopeKey: "scope-" + group.id,
			ExternalChatID: "chat-" + group.id, DisplayName: group.name, Status: "active", CreatedAt: now, UpdatedAt: now,
		}
		if err := database.CreateChannelConversation(ctx, conversation, domain.ChannelSession{ID: "session-" + group.id, ConversationID: group.id, Generation: 1, Mode: "group_qa", Status: "active", StartedAt: now}); err != nil {
			t.Fatal(err)
		}
		route, err := database.ActivateOwnerChannelTaskRoute(ctx, instance.ID, group.id, source.ID, now)
		if err != nil {
			t.Fatal(err)
		}
		routes[group.id] = route
	}
	routeA, routeB, routeC := routes["changed-a"], routes["changed-b"], routes["changed-c"]

	// The new Task's row is inserted after the group choice was checked and
	// before the handoff; inserting it unbinds group A from the source the
	// way an Owner unbind does.
	raw, err := sql.Open("sqlite", filepath.Join(dataDir, "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.Exec(`CREATE TRIGGER unbind_picked_group AFTER INSERT ON tasks WHEN NEW.title='接续' BEGIN
		UPDATE channel_task_routes SET state='exited',revision=revision+1,exited_at=NEW.created_at,exit_reason='owner disconnected task channel'
		WHERE id='` + routeA.ID + `' AND state='active';
		UPDATE channel_subscriptions SET state='closed' WHERE route_id='` + routeA.ID + `' AND kind='task_route' AND state='active';
	END`); err != nil {
		t.Fatal(err)
	}
	countTasks := func() int {
		t.Helper()
		var count int
		if err := raw.QueryRow(`SELECT COUNT(*) FROM tasks WHERE title='接续'`).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	if before := countTasks(); before != 0 {
		t.Fatalf("Tasks before the create=%d", before)
	}

	response := requestJSON(t, client, http.MethodPost, server.URL+"/api/v1/tasks", map[string]any{
		"project_id": project.ID, "workspace_id": workspace.ID, "title": "接续", "request": "接续研发群和测试群",
		"isolation": "inplace", "backend": model.Backend, "model_source": model.Source, "model_id": model.ID, "wire_model": model.WireModel,
		"source_task_id": source.ID, "clone_channel": true, "start_mode": "immediate",
		"clone_channel_conversation_ids": []string{routeA.ConversationID, routeB.ConversationID},
		"clone_channel_route_ids":        []string{routeA.ID, routeB.ID},
	}, csrf)
	var created struct {
		Task          domain.Task `json:"task"`
		CloneWarnings []string    `json:"clone_warnings"`
		Started       bool        `json:"started"`
	}
	decodeResponse(t, response, &created)
	if response.StatusCode != http.StatusCreated || created.Task.ID == "" || !created.Started {
		t.Fatalf("create status=%d result=%#v", response.StatusCode, created)
	}
	if after := countTasks(); after != 1 {
		t.Fatalf("the create made %d Tasks", after)
	}
	want := "渠道配置复制失败：交接期间渠道绑定已变化，没有转移任何渠道：团队飞书 · 研发群 (conversation_id=changed-a)"
	if len(created.CloneWarnings) != 1 || created.CloneWarnings[0] != want {
		t.Fatalf("clone warnings=%q, want only %q", created.CloneWarnings, want)
	}
	if text := strings.Join(created.CloneWarnings, "\n"); strings.Contains(text, routeB.ConversationID) || strings.Contains(text, routeC.ConversationID) ||
		strings.Contains(text, "测试群") || strings.Contains(text, "产品群") || strings.Contains(text, "请从当前绑定的群聊中选择") {
		t.Fatalf("the warning offers the source's other groups: %s", text)
	}
	// The Task exists, so nothing asks to choose again: an HTTP caller, or a
	// page without the handoff module, sees this text as sent.
	if text := strings.Join(created.CloneWarnings, "\n"); strings.Contains(text, "重新选择") || strings.Contains(text, "请重新") {
		t.Fatalf("the warning after the create asks to choose again: %s", text)
	}
	// What the warning says is what happened: no group moved, B and C stay
	// on the source under the same bindings, A is unbound by the change.
	if moved, err := database.ActiveChannelTaskRoutesForTask(ctx, created.Task.ID); err != nil || len(moved) != 0 {
		t.Fatalf("the new Task holds %#v err=%v", moved, err)
	}
	for _, kept := range []domain.ChannelTaskRoute{routeB, routeC} {
		if route, err := database.ActiveChannelTaskRoute(ctx, kept.ConversationID); err != nil || route.ID != kept.ID || route.TargetTaskID != source.ID {
			t.Fatalf("%s after the create=%#v err=%v", kept.ConversationID, route, err)
		}
	}
	if route, err := database.ActiveChannelTaskRoute(ctx, routeA.ConversationID); err == nil {
		t.Fatalf("group A is bound after the change: %#v", route)
	}
}
