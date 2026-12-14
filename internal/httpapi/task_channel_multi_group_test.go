package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/agentapi"
	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/auth"
	"github.com/ChinaKai/AHA2/internal/channel"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

type multiGroupRouteError struct {
	Error          string                     `json:"error"`
	Message        string                     `json:"message"`
	Notice         string                     `json:"notice"`
	OccupantTaskID string                     `json:"occupant_task_id"`
	Targets        []store.ChannelRouteTarget `json:"targets"`
}

// TestTaskChannelMultiGroupAPI drives the Owner panel and Agent endpoints for
// one Task bound to two groups that share a name: adding the second group,
// listing and selecting, a single-group takeover, explicit targets for
// proactive sends, and unbinding one group.
func TestTaskChannelMultiGroupAPI(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	database, err := store.Open(ctx, filepath.Join(dataDir, "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	executor := &blockingAgentAPIExecutor{started: make(chan app.ExecutionRequest, 1), release: make(chan struct{}), done: make(chan struct{})}
	appService := app.NewService(database, nil, executor)
	defer shutdownServiceTurns(t, appService)
	channelService := channel.New(channel.Config{Store: database, App: appService, DataDir: dataDir})
	capabilities := agentapi.NewCapabilities()
	server := httptest.NewServer(New(Config{
		Store: database, Auth: auth.NewService(database, "setup-test", time.Hour),
		App: appService, Channels: channelService, AgentCapabilities: capabilities,
	}).Handler())
	defer server.Close()
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	csrf := registerOwner(t, client, server.URL)
	owner, err := database.OwnerByUsername(ctx, "owner")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	env := domain.EnvGroup{ID: "multi-env", Name: "Multi", ProviderID: "stub", Backend: "stub", Revision: 1, Environment: map[string]string{}, SecretRefs: map[string]string{}, CreatedAt: now, UpdatedAt: now}
	model := domain.Model{ID: "multi-model", DisplayName: "Multi", ProviderID: "stub", Backend: "stub", WireModel: "stub", DefaultEnvGroupID: env.ID, CreatedAt: now, UpdatedAt: now}
	if err := database.UpsertEnvGroup(ctx, env); err != nil {
		t.Fatal(err)
	}
	if err := database.UpsertModel(ctx, model); err != nil {
		t.Fatal(err)
	}
	project := domain.Project{ID: "multi-project", Name: "Firmware", DefaultWorkspaceID: "multi-workspace", KnowledgePolicy: "enabled", CreatedAt: now, UpdatedAt: now}
	workspace := domain.Workspace{ID: project.DefaultWorkspaceID, ProjectID: project.ID, Name: "Firmware", Locality: "local", Transport: "native", RootPath: dataDir, Health: "ready", AgentAPIMode: "global", AgentAPIStatus: "unknown", CreatedAt: now, UpdatedAt: now}
	if err := database.CreateProject(ctx, project); err != nil {
		t.Fatal(err)
	}
	if err := database.CreateWorkspace(ctx, workspace); err != nil {
		t.Fatal(err)
	}
	newTask := func(title string) domain.Task {
		task, err := appService.CreateTask(ctx, app.CreateTaskInput{
			ProjectID: project.ID, WorkspaceID: workspace.ID, Title: title, Request: title,
			Isolation: "inplace", Backend: model.Backend, ModelSource: model.Source, ModelID: model.ID, WireModel: model.WireModel,
			Filesystem: "workspace-write", Approval: "never", CollaborationMode: "single", MaxAgents: 1, KnowledgePolicy: "inherit",
		})
		if err != nil {
			t.Fatal(err)
		}
		return task
	}
	task, other := newTask("联调"), newTask("另一个任务")
	plugin := domain.ChannelPlugin{
		ID: "multi-plugin", ProviderKey: "feishu", DisplayName: "飞书", ManifestVersion: 1, PackageVersion: "1",
		ProtocolMin: 1, ProtocolMax: 1, InstallState: "installed", Enabled: true, Revision: 1, DiscoveredAt: now, UpdatedAt: now,
	}
	if err := database.UpsertChannelPlugin(ctx, plugin); err != nil {
		t.Fatal(err)
	}
	hostProject := domain.Project{ID: "multi-host-project", Name: "Channel", ProjectType: "channel", DefaultWorkspaceID: "multi-host-workspace", KnowledgePolicy: "enabled", CreatedAt: now, UpdatedAt: now}
	hostWorkspace := domain.Workspace{ID: hostProject.DefaultWorkspaceID, ProjectID: hostProject.ID, Name: "Channel", Locality: "local", Transport: "native", RootPath: dataDir, Health: "ready", AgentAPIMode: "global", AgentAPIStatus: "unknown", CreatedAt: now, UpdatedAt: now}
	instance := domain.ChannelInstance{
		ID: "multi-instance", PluginID: plugin.ID, OwnerID: owner.ID, RuntimeDeviceID: "local",
		Name: "团队飞书", Status: "ready", Revision: 1, HostProjectID: hostProject.ID, HostWorkspaceID: hostWorkspace.ID,
		Config: map[string]any{"operation_scope_mode": "all"}, CreatedAt: now, UpdatedAt: now,
	}
	endpoint := domain.ChannelEndpoint{ID: "multi-endpoint", InstanceID: instance.ID, Kind: domain.ChannelEndpointGroupDigitalHuman, Enabled: true, Config: map[string]any{}, CreatedAt: now, UpdatedAt: now}
	if err := database.CreateChannelInstanceWithHost(ctx, hostProject, hostWorkspace, instance, []domain.ChannelEndpoint{endpoint}); err != nil {
		t.Fatal(err)
	}
	groups := []domain.ChannelConversation{}
	for _, suffix := range []string{"a", "b"} {
		conversation := domain.ChannelConversation{
			ID: "multi-conversation-" + suffix, InstanceID: instance.ID, EndpointID: endpoint.ID, ScopeKeyVersion: 2, ScopeKey: "scope-" + suffix,
			ExternalChatID: "provider-chat-" + suffix, DisplayName: "研发群", Status: "active", CreatedAt: now, UpdatedAt: now,
		}
		if err := database.CreateChannelConversation(ctx, conversation, domain.ChannelSession{ID: "multi-session-" + suffix, ConversationID: conversation.ID, Generation: 1, Mode: "group_qa", Status: "active", StartedAt: now}); err != nil {
			t.Fatal(err)
		}
		member, err := database.UpsertChannelParticipant(ctx, domain.ChannelIdentityLink{
			ID: "multi-member-" + suffix, InstanceID: instance.ID, ExternalUserID: "provider-user-" + suffix,
			Role: "participant", DisplayName: "成员" + suffix, Status: "active", LinkedAt: now,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := database.UpsertChannelConversationMember(ctx, conversation.ID, member.ID, false, now); err != nil {
			t.Fatal(err)
		}
		groups = append(groups, conversation)
	}
	groupA, groupB := groups[0], groups[1]
	routesURL := func(taskID string) string { return server.URL + "/api/v1/tasks/" + taskID + "/channel-routes" }
	type routeView struct {
		domain.ChannelTaskRoute
		InstanceName string `json:"instance_name"`
		DisplayName  string `json:"display_name"`
		Status       string `json:"status"`
	}
	type routeList struct {
		Route                  *domain.ChannelTaskRoute `json:"route"`
		Routes                 []routeView              `json:"routes"`
		SelectedConversationID string                   `json:"selected_conversation_id"`
		Contacts               []domain.ChannelContact  `json:"contacts"`
		DetailsUnavailable     string                   `json:"details_unavailable"`
		Notice                 string                   `json:"shared_context_notice"`
	}
	type bindResult struct {
		Route          domain.ChannelTaskRoute `json:"route"`
		PreviousTaskID string                  `json:"previous_task_id"`
		Unchanged      bool                    `json:"unchanged"`
	}
	bind := func(taskID string, body map[string]any, wantStatus int, out any) {
		t.Helper()
		response := requestJSON(t, client, http.MethodPost, routesURL(taskID), body, csrf)
		if response.StatusCode != wantStatus {
			t.Fatalf("bind %v status=%d body=%s", body, response.StatusCode, readBody(t, response))
		}
		decodeResponse(t, response, out)
	}
	list := func(taskID, selected string) routeList {
		t.Helper()
		url := routesURL(taskID)
		if selected != "" {
			url += "?conversation_id=" + selected
		}
		var listed routeList
		response := requestJSON(t, client, http.MethodGet, url, nil, "")
		decodeResponse(t, response, &listed)
		if response.StatusCode != http.StatusOK {
			t.Fatalf("list status=%d", response.StatusCode)
		}
		return listed
	}
	// Drain the member sync command each bind queues so commands stay tidy.
	drain := func() {
		_, _ = channelService.ClaimCommands(ctx, channel.RuntimeClaims{InstanceID: instance.ID, Scopes: map[string]bool{"channel.command.claim": true}}, 10)
	}

	var first bindResult
	bind(task.ID, map[string]any{"conversation_id": groupA.ID, "takeover_from_task_id": ""}, http.StatusCreated, &first)
	drain()
	var refusal multiGroupRouteError
	bind(task.ID, map[string]any{"conversation_id": groupB.ID, "takeover_from_task_id": ""}, http.StatusConflict, &refusal)
	if refusal.Error != store.ChannelRouteErrorSharedContext || refusal.Notice != store.ChannelSharedContextNotice ||
		len(refusal.Targets) != 1 || refusal.Targets[0].ConversationID != groupA.ID {
		t.Fatalf("second group refusal=%#v", refusal)
	}
	var second bindResult
	bind(task.ID, map[string]any{"conversation_id": groupB.ID, "takeover_from_task_id": "", "shared_context_acknowledged": true}, http.StatusCreated, &second)
	drain()
	var repeat bindResult
	bind(task.ID, map[string]any{"conversation_id": groupA.ID}, http.StatusCreated, &repeat)
	if !repeat.Unchanged || repeat.Route.ID != first.Route.ID {
		t.Fatalf("repeat bind=%#v", repeat)
	}
	listed := list(task.ID, "")
	if listed.Route != nil || len(listed.Routes) != 2 || listed.Routes[0].ConversationID != groupA.ID || listed.Routes[1].ConversationID != groupB.ID ||
		listed.Routes[0].InstanceName != "团队飞书" || listed.Routes[1].DisplayName != "研发群" || listed.SelectedConversationID != groupA.ID ||
		listed.Notice != store.ChannelSharedContextNotice {
		t.Fatalf("multi-group list=%#v", listed)
	}
	if selected := list(task.ID, groupB.ID); selected.SelectedConversationID != groupB.ID {
		t.Fatalf("selected list=%#v", selected)
	}
	// Contacts are kept per group.
	response := requestJSON(t, client, http.MethodPut, server.URL+"/api/v1/tasks/"+task.ID+"/channel-contacts", map[string]any{
		"conversation_id": groupB.ID, "contacts": []map[string]any{{"identity_link_id": "multi-member-b"}},
	}, csrf)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("save group B contacts status=%d body=%s", response.StatusCode, readBody(t, response))
	}
	response.Body.Close()
	if a, b := list(task.ID, groupA.ID), list(task.ID, groupB.ID); len(a.Contacts) != 0 || len(b.Contacts) != 1 || b.Contacts[0].IdentityLinkID != "multi-member-b" {
		t.Fatalf("contacts A=%#v B=%#v", a.Contacts, b.Contacts)
	}
	// A form drawn for an earlier binding of group B is refused and changes
	// nothing; the current binding saves.
	for _, attempt := range []struct {
		routeID string
		status  int
	}{{first.Route.ID, http.StatusConflict}, {second.Route.ID, http.StatusOK}} {
		response := requestJSON(t, client, http.MethodPut, server.URL+"/api/v1/tasks/"+task.ID+"/channel-contacts", map[string]any{
			"conversation_id": groupB.ID, "route_id": attempt.routeID, "contacts": []map[string]any{},
		}, csrf)
		var refused multiGroupRouteError
		decodeResponse(t, response, &refused)
		if response.StatusCode != attempt.status || (attempt.status == http.StatusConflict && refused.Error != store.ChannelRouteErrorRouteChanged) {
			t.Fatalf("save with route %s status=%d body=%#v", attempt.routeID, response.StatusCode, refused)
		}
		if b := list(task.ID, groupB.ID); attempt.status == http.StatusConflict && len(b.Contacts) != 1 {
			t.Fatalf("refused save changed contacts: %#v", b.Contacts)
		}
	}
	response = requestJSON(t, client, http.MethodPut, server.URL+"/api/v1/tasks/"+task.ID+"/channel-contacts", map[string]any{
		"conversation_id": groupB.ID, "contacts": []map[string]any{{"identity_link_id": "multi-member-b"}},
	}, csrf)
	response.Body.Close()

	// Proactive Agent sends name their group.
	turn, err := appService.SubmitMessage(ctx, task.ID, "需要时联系群里的同事")
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-executor.started:
	case <-time.After(2 * time.Second):
		t.Fatal("agent turn did not start")
	}
	defer close(executor.release)
	token, err := capabilities.Issue(task.ID, "main", turn.ID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	agentRefusal := func(response *http.Response, wantStatus int, wantCode string) multiGroupRouteError {
		t.Helper()
		var refused multiGroupRouteError
		decodeResponse(t, response, &refused)
		if response.StatusCode != wantStatus || refused.Error != wantCode {
			t.Fatalf("status=%d refusal=%#v want %d %s", response.StatusCode, refused, wantStatus, wantCode)
		}
		return refused
	}
	missing := agentRefusal(agentRequest(t, server.URL+"/api/v1/agent/channel/messages", http.MethodPost, token, map[string]any{
		"request_id": "multi-missing", "purpose": "blocker", "message": "不应发送",
	}), http.StatusBadRequest, store.ChannelRouteErrorTargetRequired)
	if len(missing.Targets) != 2 {
		t.Fatalf("missing target refusal lists %d groups", len(missing.Targets))
	}
	agentRefusal(agentRequest(t, server.URL+"/api/v1/agent/channel/contacts", http.MethodGet, token, nil), http.StatusBadRequest, store.ChannelRouteErrorTargetRequired)
	response = agentRequest(t, server.URL+"/api/v1/agent/channel/contacts?conversation_id="+groupB.ID, http.MethodGet, token, nil)
	if body := readBody(t, response); response.StatusCode != http.StatusOK || !strings.Contains(body, "multi-member-b") || strings.Contains(body, "provider-user-b") {
		t.Fatalf("group B contacts status=%d body=%s", response.StatusCode, body)
	}
	response = agentRequest(t, server.URL+"/api/v1/agent/channel/messages", http.MethodPost, token, map[string]any{
		"request_id": "multi-wrong-mention", "purpose": "blocker", "message": "不应发送", "conversation_id": groupA.ID,
		"mention_identity_link_ids": []string{"multi-member-b"},
	})
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("cross-group mention status=%d body=%s", response.StatusCode, readBody(t, response))
	}
	response.Body.Close()
	var sent struct {
		Delivery domain.ChannelDelivery `json:"delivery"`
	}
	response = agentRequest(t, server.URL+"/api/v1/agent/channel/messages", http.MethodPost, token, map[string]any{
		"request_id": "multi-explicit", "purpose": "blocker", "message": "请 B 群同事看一下", "conversation_id": groupB.ID,
		"mention_identity_link_ids": []string{"multi-member-b"},
	})
	decodeResponse(t, response, &sent)
	if response.StatusCode != http.StatusCreated || sent.Delivery.ConversationID != groupB.ID {
		t.Fatalf("explicit send status=%d delivery=%#v", response.StatusCode, sent.Delivery)
	}

	// Another Task takes over group B only, after naming the holder it saw.
	bind(other.ID, map[string]any{"conversation_id": groupB.ID, "takeover_from_task_id": ""}, http.StatusConflict, &refusal)
	if refusal.Error != store.ChannelRouteErrorOccupantChanged || refusal.OccupantTaskID != task.ID {
		t.Fatalf("stale takeover refusal=%#v", refusal)
	}
	var moved bindResult
	bind(other.ID, map[string]any{"conversation_id": groupB.ID, "takeover_from_task_id": task.ID}, http.StatusCreated, &moved)
	drain()
	if moved.PreviousTaskID != task.ID || moved.Route.TargetTaskID != other.ID {
		t.Fatalf("takeover=%#v", moved)
	}
	afterTakeover := list(task.ID, "")
	if afterTakeover.Route == nil || afterTakeover.Route.ConversationID != groupA.ID || len(afterTakeover.Routes) != 1 {
		t.Fatalf("source after takeover=%#v", afterTakeover)
	}
	// The single remaining group is the legacy fallback again, and a retry of
	// the earlier send keeps its first group instead of moving to group A.
	response = agentRequest(t, server.URL+"/api/v1/agent/channel/messages", http.MethodPost, token, map[string]any{
		"request_id": "multi-legacy", "purpose": "blocker", "message": "单群不需要指定",
	})
	decodeResponse(t, response, &sent)
	if response.StatusCode != http.StatusCreated || sent.Delivery.ConversationID != groupA.ID {
		t.Fatalf("single-group send status=%d delivery=%#v", response.StatusCode, sent.Delivery)
	}
	agentRefusal(agentRequest(t, server.URL+"/api/v1/agent/channel/messages", http.MethodPost, token, map[string]any{
		"request_id": "multi-after-takeover", "purpose": "blocker", "message": "B 群已被接管", "conversation_id": groupB.ID,
	}), http.StatusBadRequest, store.ChannelRouteErrorTargetInvalid)

	// Unbinding group A leaves the other Task's group B untouched.
	response = requestJSON(t, client, http.MethodDelete, routesURL(task.ID)+"/"+first.Route.ID, nil, csrf)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("unbind status=%d", response.StatusCode)
	}
	response.Body.Close()
	if left := list(task.ID, ""); len(left.Routes) != 0 {
		t.Fatalf("routes after unbind=%#v", left.Routes)
	}
	if kept := list(other.ID, ""); len(kept.Routes) != 1 || kept.Routes[0].ConversationID != groupB.ID {
		t.Fatalf("other Task routes=%#v", kept.Routes)
	}
	// Open Task pages learn about each change: two binds, the takeover and the
	// unbind for this Task, the takeover for the other; the repeat bind and
	// refused attempts changed nothing and say nothing.
	routeEvents := func(taskID string) int {
		t.Helper()
		events, err := database.EventsAfter(ctx, "task", taskID, 0, 1000)
		if err != nil {
			t.Fatal(err)
		}
		count := 0
		for _, event := range events {
			if event.Type == "channel_routes_changed" {
				count++
			}
		}
		return count
	}
	if got, gotOther := routeEvents(task.ID), routeEvents(other.ID); got != 4 || gotOther != 1 {
		t.Fatalf("channel_routes_changed events task=%d other=%d", got, gotOther)
	}

	// Handing groups to a new Task needs an explicit choice once the source
	// has several. Refusals happen before a Task is created.
	var regained bindResult
	bind(other.ID, map[string]any{"conversation_id": groupA.ID, "takeover_from_task_id": "", "shared_context_acknowledged": true}, http.StatusCreated, &regained)
	drain()
	var sources struct {
		Tasks         []domain.Task                         `json:"tasks"`
		ChannelRoutes map[string][]store.ChannelRouteTarget `json:"channel_routes"`
	}
	response = requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/task-clone-sources", nil, "")
	decodeResponse(t, response, &sources)
	if listed := sources.ChannelRoutes[other.ID]; len(listed) != 2 || listed[0].ConversationID != groupB.ID || listed[1].ConversationID != groupA.ID ||
		listed[0].InstanceName != "团队飞书" || listed[1].DisplayName != "研发群" || len(sources.ChannelRoutes[task.ID]) != 0 {
		t.Fatalf("clone sources channel routes=%#v", sources.ChannelRoutes)
	}
	taskCount := func() int {
		t.Helper()
		items, err := database.ListTaskCloneSources(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return len(items)
	}
	before := taskCount()
	createClone := func(extra map[string]any) *http.Response {
		t.Helper()
		body := map[string]any{
			"project_id": project.ID, "workspace_id": workspace.ID, "title": "接续", "request": "接续 A 群",
			"isolation": "inplace", "backend": model.Backend, "model_source": model.Source, "model_id": model.ID, "wire_model": model.WireModel,
			"source_task_id": other.ID, "clone_channel": true, "start_mode": "immediate",
		}
		for key, value := range extra {
			body[key] = value
		}
		return requestJSON(t, client, http.MethodPost, server.URL+"/api/v1/tasks", body, csrf)
	}
	for _, refusal := range []struct {
		extra map[string]any
		code  string
	}{
		{map[string]any{}, store.ChannelRouteErrorTargetRequired},
		{map[string]any{"clone_channel_conversation_ids": []string{"multi-conversation-missing"}}, store.ChannelRouteErrorTargetInvalid},
		{map[string]any{"clone_channel_conversation_ids": []string{groupA.ID, "multi-conversation-missing"}}, store.ChannelRouteErrorTargetInvalid},
		{map[string]any{"clone_channel_conversation_ids": []string{groupA.ID}, "start_mode": "manual"}, "clone_channel_needs_start"},
		// The picked route is not group A's binding any more.
		{map[string]any{"clone_channel_conversation_ids": []string{groupA.ID}, "clone_channel_route_ids": []string{"channel_route_earlier"}}, store.ChannelRouteErrorRouteChanged},
	} {
		var refused multiGroupRouteError
		response := createClone(refusal.extra)
		decodeResponse(t, response, &refused)
		status := http.StatusBadRequest
		if refusal.code == store.ChannelRouteErrorRouteChanged {
			status = http.StatusConflict
		}
		if response.StatusCode != status || refused.Error != refusal.code {
			t.Fatalf("clone %v status=%d refusal=%#v", refusal.extra, response.StatusCode, refused)
		}
		if refusal.code == store.ChannelRouteErrorTargetRequired && len(refused.Targets) != 2 {
			t.Fatalf("clone refusal lists %d groups", len(refused.Targets))
		}
	}
	if after := taskCount(); after != before {
		t.Fatalf("refused clones created %d Tasks", after-before)
	}
	var created struct {
		Task          domain.Task `json:"task"`
		CloneWarnings []string    `json:"clone_warnings"`
	}
	pickedA := sources.ChannelRoutes[other.ID][1]
	response = createClone(map[string]any{"clone_channel_conversation_ids": []string{groupA.ID}, "clone_channel_route_ids": []string{pickedA.RouteID}})
	decodeResponse(t, response, &created)
	if response.StatusCode != http.StatusCreated || len(created.CloneWarnings) != 0 {
		t.Fatalf("clone status=%d result=%#v", response.StatusCode, created)
	}
	select {
	case <-executor.started:
	case <-time.After(2 * time.Second):
	}
	if moved := list(created.Task.ID, ""); len(moved.Routes) != 1 || moved.Routes[0].ConversationID != groupA.ID {
		t.Fatalf("cloned Task routes=%#v", moved.Routes)
	}
	if kept := list(other.ID, ""); len(kept.Routes) != 1 || kept.Routes[0].ConversationID != groupB.ID {
		t.Fatalf("source routes after handoff=%#v", kept.Routes)
	}

	// A disabled instance must not hide the panel. The other Task's first
	// group (B) belongs to the instance that gets disabled; its group on a
	// second instance stays readable and the disabled one can be unbound.
	spare := domain.ChannelInstance{
		ID: "multi-instance-spare", PluginID: plugin.ID, OwnerID: owner.ID, RuntimeDeviceID: "local",
		Name: "备用飞书", Status: "ready", Revision: 1, HostProjectID: "multi-spare-project", HostWorkspaceID: "multi-spare-workspace",
		Config: map[string]any{"operation_scope_mode": "all"}, CreatedAt: now, UpdatedAt: now,
	}
	spareProject := domain.Project{ID: spare.HostProjectID, Name: "Spare", ProjectType: "channel", DefaultWorkspaceID: spare.HostWorkspaceID, KnowledgePolicy: "enabled", CreatedAt: now, UpdatedAt: now}
	spareWorkspace := domain.Workspace{ID: spare.HostWorkspaceID, ProjectID: spareProject.ID, Name: "Spare", Locality: "local", Transport: "native", RootPath: dataDir, Health: "ready", AgentAPIMode: "global", AgentAPIStatus: "unknown", CreatedAt: now, UpdatedAt: now}
	spareEndpoint := domain.ChannelEndpoint{ID: "multi-endpoint-spare", InstanceID: spare.ID, Kind: domain.ChannelEndpointGroupDigitalHuman, Enabled: true, Config: map[string]any{}, CreatedAt: now, UpdatedAt: now}
	if err := database.CreateChannelInstanceWithHost(ctx, spareProject, spareWorkspace, spare, []domain.ChannelEndpoint{spareEndpoint}); err != nil {
		t.Fatal(err)
	}
	groupC := domain.ChannelConversation{
		ID: "multi-conversation-c", InstanceID: spare.ID, EndpointID: spareEndpoint.ID, ScopeKeyVersion: 2, ScopeKey: "scope-c",
		ExternalChatID: "provider-chat-c", DisplayName: "测试群", Status: "active", CreatedAt: now, UpdatedAt: now,
	}
	if err := database.CreateChannelConversation(ctx, groupC, domain.ChannelSession{ID: "multi-session-c", ConversationID: groupC.ID, Generation: 1, Mode: "group_qa", Status: "active", StartedAt: now}); err != nil {
		t.Fatal(err)
	}
	var third bindResult
	bind(other.ID, map[string]any{"conversation_id": groupC.ID, "takeover_from_task_id": "", "shared_context_acknowledged": true}, http.StatusCreated, &third)
	_, _ = channelService.ClaimCommands(ctx, channel.RuntimeClaims{InstanceID: spare.ID, Scopes: map[string]bool{"channel.command.claim": true}}, 10)
	routeB := list(other.ID, groupB.ID).Routes[0]
	current, err := database.ChannelInstance(ctx, instance.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := channelService.SetInstanceEnabled(ctx, owner.ID, instance.ID, false, current.Revision); err != nil {
		t.Fatal(err)
	}
	panel := list(other.ID, "")
	if len(panel.Routes) != 2 || panel.Routes[0].ConversationID != groupB.ID || panel.Routes[0].Status != "unavailable" ||
		panel.Routes[1].Status == "unavailable" || panel.SelectedConversationID != groupC.ID || panel.DetailsUnavailable != "" {
		t.Fatalf("panel with a disabled first instance=%#v", panel)
	}
	// Asking for the disabled group shows it without details instead of failing.
	if picked := list(other.ID, groupB.ID); picked.SelectedConversationID != groupB.ID || picked.DetailsUnavailable == "" || len(picked.Contacts) != 0 {
		t.Fatalf("disabled group selected=%#v", picked)
	}
	response = requestJSON(t, client, http.MethodDelete, routesURL(other.ID)+"/"+routeB.ID, nil, csrf)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("unbind disabled group status=%d body=%s", response.StatusCode, readBody(t, response))
	}
	response.Body.Close()
	if left := list(other.ID, ""); len(left.Routes) != 1 || left.Routes[0].ConversationID != groupC.ID || left.SelectedConversationID != groupC.ID {
		t.Fatalf("routes after unbinding the disabled group=%#v", left.Routes)
	}
	// The handoff Task's only group is on the disabled instance: still listed.
	if only := list(created.Task.ID, ""); len(only.Routes) != 1 || only.Routes[0].Status != "unavailable" || only.DetailsUnavailable == "" {
		t.Fatalf("handoff Task with only a disabled group=%#v", only)
	}

	// The clone source list uses the detail's Owner rule. Once group C's
	// instance belongs to another Owner, the detail refuses the other Task
	// and the list names none of its groups; the handoff Task is unaffected.
	cloneSources := func() (map[string][]store.ChannelRouteTarget, string) {
		t.Helper()
		response := requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/task-clone-sources", nil, "")
		body := readBody(t, response)
		var listed struct {
			ChannelRoutes map[string][]store.ChannelRouteTarget `json:"channel_routes"`
		}
		if response.StatusCode != http.StatusOK || json.Unmarshal([]byte(body), &listed) != nil {
			t.Fatalf("clone sources status=%d body=%s", response.StatusCode, body)
		}
		return listed.ChannelRoutes, body
	}
	if routes, _ := cloneSources(); len(routes[other.ID]) != 1 || routes[other.ID][0].ConversationID != groupC.ID || len(routes[created.Task.ID]) != 1 {
		t.Fatalf("clone sources before the Owner change=%#v", routes)
	}
	if err := database.CreateOwner(ctx, domain.Owner{ID: "multi-foreign-owner", Username: "multi-foreign-owner", PasswordHash: "hash", CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("sqlite", filepath.Join(dataDir, "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.Exec(`UPDATE channel_instances SET owner_id='multi-foreign-owner' WHERE id=?`, spare.ID); err != nil {
		t.Fatal(err)
	}
	response = requestJSON(t, client, http.MethodGet, routesURL(other.ID), nil, "")
	if body := readBody(t, response); response.StatusCode == http.StatusOK {
		t.Fatalf("detail of a Task bound on another Owner's instance=%s", body)
	}
	routes, body := cloneSources()
	if len(routes[other.ID]) != 0 || strings.Contains(body, groupC.ID) || strings.Contains(body, "测试群") || strings.Contains(body, "备用飞书") ||
		len(routes[created.Task.ID]) != 1 {
		t.Fatalf("clone sources after the Owner change=%s", body)
	}

	// A read-only Task and a Task whose channel the system manages list no
	// channel either; the ordinary handoff Task beside them still does.
	// Both start out as ordinary bound Tasks that are listed with their group.
	mirror := domain.Workspace{ID: "multi-mirror-workspace", ProjectID: project.ID, Name: "Mirror", Locality: "local", Transport: "native", RootPath: dataDir, Health: "ready", AgentAPIMode: "global", AgentAPIStatus: "unknown", CreatedAt: now, UpdatedAt: now}
	if err := database.CreateWorkspace(ctx, mirror); err != nil {
		t.Fatal(err)
	}
	readOnlyTask, err := appService.CreateTask(ctx, app.CreateTaskInput{
		ProjectID: project.ID, WorkspaceID: mirror.ID, Title: "只读", Request: "只读",
		Isolation: "inplace", Backend: model.Backend, ModelSource: model.Source, ModelID: model.ID, WireModel: model.WireModel,
		Filesystem: "workspace-write", Approval: "never", CollaborationMode: "single", MaxAgents: 1, KnowledgePolicy: "inherit",
	})
	if err != nil {
		t.Fatal(err)
	}
	managedTask := newTask("托管")
	groupD := domain.ChannelConversation{
		ID: "multi-conversation-d", InstanceID: instance.ID, EndpointID: endpoint.ID, ScopeKeyVersion: 2, ScopeKey: "scope-d",
		ExternalChatID: "provider-chat-d", DisplayName: "只读任务群", Status: "active", CreatedAt: now, UpdatedAt: now,
	}
	if err := database.CreateChannelConversation(ctx, groupD, domain.ChannelSession{ID: "multi-session-d", ConversationID: groupD.ID, Generation: 1, Mode: "group_qa", Status: "active", StartedAt: now}); err != nil {
		t.Fatal(err)
	}
	readOnlyRoute, err := database.ActivateOwnerChannelTaskRoute(ctx, instance.ID, groupD.ID, readOnlyTask.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	managedRoute, err := database.ActivateOwnerChannelTaskRoute(ctx, instance.ID, groupB.ID, managedTask.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	listedTask := func(body, id string) bool {
		t.Helper()
		var listed struct {
			Tasks []domain.Task `json:"tasks"`
		}
		if err := json.Unmarshal([]byte(body), &listed); err != nil {
			t.Fatal(err)
		}
		for _, item := range listed.Tasks {
			if item.ID == id {
				return true
			}
		}
		return false
	}
	routes, body = cloneSources()
	if len(routes[readOnlyTask.ID]) != 1 || routes[readOnlyTask.ID][0].RouteID != readOnlyRoute.ID ||
		len(routes[managedTask.ID]) != 1 || routes[managedTask.ID][0].RouteID != managedRoute.ID || len(routes[created.Task.ID]) != 1 {
		t.Fatalf("clone sources before the Tasks became read-only and managed=%s", body)
	}
	if _, err := raw.Exec(`UPDATE workspaces SET read_only=1 WHERE id=?`, mirror.ID); err != nil {
		t.Fatal(err)
	}
	if err := database.EnsureConversationHostSubscription(ctx, instance.ID, groupB.ID, managedTask.ID, now); err != nil {
		t.Fatal(err)
	}
	if !database.IsManagedChannelTask(ctx, managedTask.ID) {
		t.Fatal("fixture: the Task's channel is not system-managed")
	}
	routes, body = cloneSources()
	if len(routes[readOnlyTask.ID]) != 0 || strings.Contains(body, readOnlyRoute.ID) || strings.Contains(body, groupD.ID) || strings.Contains(body, "只读任务群") || listedTask(body, readOnlyTask.ID) {
		t.Fatalf("clone sources list a read-only Task's channel: %s", body)
	}
	if len(routes[managedTask.ID]) != 0 || strings.Contains(body, managedRoute.ID) || !listedTask(body, managedTask.ID) {
		t.Fatalf("clone sources list a system-managed Task's channel: %s", body)
	}
	if len(routes[created.Task.ID]) != 1 || routes[created.Task.ID][0].ConversationID != groupA.ID || !listedTask(body, created.Task.ID) {
		t.Fatalf("the ordinary Task lost its channel in the clone sources: %s", body)
	}
	// Their bindings are untouched; only the list leaves them out.
	for _, kept := range []domain.ChannelTaskRoute{readOnlyRoute, managedRoute} {
		if route, err := database.ActiveChannelTaskRoute(ctx, kept.ConversationID); err != nil || route.ID != kept.ID {
			t.Fatalf("binding %s after listing=%#v err=%v", kept.ID, route, err)
		}
	}
}
