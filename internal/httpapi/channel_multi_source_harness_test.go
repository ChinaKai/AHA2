package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/cmd/aha/assembly"
	"github.com/ChinaKai/AHA2/internal/agentapi"
	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/auth"
	"github.com/ChinaKai/AHA2/internal/channel"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

// multiSourceHarness is one isolated server with a mock Feishu instance: two
// groups that share a name (研发群), the Owner private chat (registered by a
// first message, answered by its own assistant Task) and a normal Task. No
// plugin runtime runs, so deliveries stay queued in the isolated database and
// nothing leaves the process. Tests bind what they need.
type multiSourceHarness struct {
	t              *testing.T
	ctx            context.Context
	database       *store.Store
	executor       *blockingAgentAPIExecutor
	app            *app.Service
	channels       *channel.Service
	capabilities   *agentapi.Capabilities
	server         *httptest.Server
	client         *http.Client
	csrf           string
	owner          domain.Owner
	work           domain.Task
	instance       domain.ChannelInstance
	groupA, groupB domain.ChannelConversation
	participant    domain.ChannelIdentityLink
	privateChat    domain.ChannelDestination
	dataDir        string
	secrets        *fakeSecretStore
	stopChannels   context.CancelFunc
}

func newMultiSourceHarness(t *testing.T) *multiSourceHarness {
	t.Helper()
	return newMultiSourceHarnessWithHook(t, nil)
}

func newMultiSourceHarnessWithHook(t *testing.T, transport http.RoundTripper) *multiSourceHarness {
	t.Helper()
	ctx := context.Background()
	dataDir := t.TempDir()
	database, err := store.Open(ctx, filepath.Join(dataDir, "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	executor := &blockingAgentAPIExecutor{started: make(chan app.ExecutionRequest, 8), release: make(chan struct{}, 8), done: make(chan struct{})}
	appService := assembly.NewService(database, nil, executor)
	secrets := &fakeSecretStore{values: map[string]string{}}
	channelService := channel.New(channel.Config{FeishuWebhookTransport: transport, Store: database, App: appService, Secrets: secrets, DataDir: dataDir})
	capabilities := agentapi.NewCapabilities()
	server := httptest.NewServer(New(Config{
		Store: database, Auth: auth.NewService(database, "setup-test", time.Hour),
		App: appService, Channels: channelService, AgentCapabilities: capabilities, Secrets: secrets,
	}).Handler())
	t.Cleanup(server.Close)
	appService.SetAgentAPI(capabilities, server.URL)
	jar, _ := cookiejar.New(nil)
	h := &multiSourceHarness{t: t, ctx: ctx, database: database, executor: executor, app: appService, channels: channelService,
		capabilities: capabilities, server: server, client: &http.Client{Jar: jar}, dataDir: dataDir, secrets: secrets}
	h.csrf = registerOwner(t, h.client, server.URL)
	h.owner, err = database.OwnerByUsername(ctx, "owner")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	h.work = h.activeTask()
	snapshot, err := database.RuntimeSnapshot(ctx, h.work.RuntimeConfigSnapshotID)
	if err != nil {
		t.Fatal(err)
	}

	plugin := domain.ChannelPlugin{ID: "multi-source-plugin", ProviderKey: "feishu", DisplayName: "飞书", ManifestVersion: 1, PackageVersion: "1", ProtocolMin: 1, ProtocolMax: 1, InstallState: "installed", Enabled: true, Revision: 1, DiscoveredAt: now, UpdatedAt: now}
	if err := database.UpsertChannelPlugin(ctx, plugin); err != nil {
		t.Fatal(err)
	}
	hostProject := domain.Project{ID: "multi-source-host-project", Name: "Channel", ProjectType: "channel", DefaultWorkspaceID: "multi-source-host-workspace", KnowledgePolicy: "enabled", CreatedAt: now, UpdatedAt: now}
	hostWorkspace := domain.Workspace{ID: hostProject.DefaultWorkspaceID, ProjectID: hostProject.ID, Name: "Channel", Locality: "local", Transport: "native", RootPath: dataDir, Health: "ready", AgentAPIMode: "global", AgentAPIStatus: "unknown", CreatedAt: now, UpdatedAt: now}
	h.instance = domain.ChannelInstance{ID: "multi-source-instance", PluginID: plugin.ID, OwnerID: h.owner.ID, RuntimeDeviceID: "local", Name: "团队飞书", Status: "ready", Revision: 1, HostProjectID: hostProject.ID, HostWorkspaceID: hostWorkspace.ID,
		Config: map[string]any{"operation_scope_mode": "all", "runtime_bot_open_id": "multi-source-bot", "channel_permission_ids": []string{domain.FeishuFullGroupPermission}}, CreatedAt: now, UpdatedAt: now}
	groupEndpoint := domain.ChannelEndpoint{ID: "multi-source-group-endpoint", InstanceID: h.instance.ID, Kind: domain.ChannelEndpointGroupDigitalHuman, Enabled: true, Config: map[string]any{}, CreatedAt: now, UpdatedAt: now}
	privateEndpoint := domain.ChannelEndpoint{ID: "multi-source-private-endpoint", InstanceID: h.instance.ID, Kind: domain.ChannelEndpointAssistantDM, Enabled: true, Config: map[string]any{}, CreatedAt: now, UpdatedAt: now}
	if err := database.CreateChannelInstanceWithHost(ctx, hostProject, hostWorkspace, h.instance, []domain.ChannelEndpoint{groupEndpoint, privateEndpoint}); err != nil {
		t.Fatal(err)
	}
	if _, err := database.BindChannelOwnerIdentity(ctx, domain.ChannelIdentityLink{ID: "multi-source-owner", InstanceID: h.instance.ID, OwnerID: h.owner.ID, ExternalUserID: "owner-open", Role: "owner", DisplayName: "Owner", Status: "active", LinkedAt: now}); err != nil {
		t.Fatal(err)
	}
	makeGroup := func(key string) domain.ChannelConversation {
		t.Helper()
		host, err := appService.CreateTask(ctx, app.CreateTaskInput{ProjectID: hostProject.ID, WorkspaceID: hostWorkspace.ID, Title: "飞书群聊 · " + key, Request: "host", Isolation: "inplace", ModelID: snapshot.ModelID, Filesystem: "read-only", Approval: "never", CollaborationMode: "single", MaxAgents: 1, KnowledgePolicy: "enabled", AllowSystemProject: true})
		if err != nil {
			t.Fatal(err)
		}
		conversation := domain.ChannelConversation{ID: "multi-source-" + key, InstanceID: h.instance.ID, EndpointID: groupEndpoint.ID, ScopeKeyVersion: 2, ScopeKey: "scope-" + key, ExternalChatID: "oc_" + key, DisplayName: "研发群", HostTaskID: host.ID, Status: "active", CreatedAt: now, UpdatedAt: now}
		if err := database.CreateChannelConversation(ctx, conversation, domain.ChannelSession{ID: "session-" + key, ConversationID: conversation.ID, Generation: 1, Mode: "group_qa", Status: "active", StartedAt: now}); err != nil {
			t.Fatal(err)
		}
		if err := database.EnsureConversationHostSubscription(ctx, h.instance.ID, conversation.ID, host.ID, now); err != nil {
			t.Fatal(err)
		}
		return conversation
	}
	h.groupA, h.groupB = makeGroup("a"), makeGroup("b")
	h.participant, err = database.UpsertChannelParticipant(ctx, domain.ChannelIdentityLink{ID: "multi-source-member", InstanceID: h.instance.ID, ExternalUserID: "member-open", Role: "participant", DisplayName: "李四", Status: "active", LinkedAt: now})
	if err != nil {
		t.Fatal(err)
	}
	for _, conversation := range []domain.ChannelConversation{h.groupA, h.groupB} {
		if err := database.UpsertChannelConversationMember(ctx, conversation.ID, h.participant.ID, false, now); err != nil {
			t.Fatal(err)
		}
	}

	runCtx, stop := context.WithCancel(ctx)
	h.stopChannels = stop
	channelService.Start(runCtx)
	t.Cleanup(func() {
		stop()
		close(executor.release)
		shutdownCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if err := appService.Shutdown(shutdownCtx); err != nil {
			t.Errorf("waiting for Turns to stop: %v", err)
		}
	})

	// The Owner private chat exists once the Owner has written to it; its own
	// assistant Task answers that first message.
	h.private("dm-first", "你好")
	h.nextTurn("")
	executor.release <- struct{}{}
	deadline := time.Now().Add(5 * time.Second)
	for h.privateChat.ConversationID == "" && time.Now().Before(deadline) {
		destinations, err := database.ChannelDestinations(ctx, h.owner.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, destination := range destinations {
			if destination.EndpointKind == domain.ChannelEndpointAssistantDM {
				h.privateChat = destination
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if h.privateChat.ConversationID == "" {
		t.Fatal("the private chat was not registered")
	}
	return h
}

// activeTask creates another normal, active Task.
func (h *multiSourceHarness) activeTask() domain.Task {
	h.t.Helper()
	task := createHardwareAPITask(h.t, h.database)
	if task.Status == domain.TaskDraft {
		stamp := time.Now().UTC().Format(time.RFC3339Nano)
		if err := h.database.UpdateTaskStatus(h.ctx, task.ID, domain.TaskDraft, domain.TaskPreparing, stamp, ""); err != nil {
			h.t.Fatal(err)
		}
		if err := h.database.UpdateTaskStatus(h.ctx, task.ID, domain.TaskPreparing, domain.TaskActive, stamp, ""); err != nil {
			h.t.Fatal(err)
		}
		task.Status = domain.TaskActive
	}
	return task
}

func (h *multiSourceHarness) inbound(envelope domain.ChannelInboundEnvelope) domain.ChannelInboxReceipt {
	h.t.Helper()
	envelope.SchemaVersion, envelope.InstanceID, envelope.EventType, envelope.OccurredAt = 1, h.instance.ID, "message", time.Now().UTC()
	receipt, duplicate, err := h.channels.ReceiveInbound(h.ctx, channel.RuntimeClaims{InstanceID: h.instance.ID, Scopes: map[string]bool{"channel.inbound.write": true}}, envelope)
	if err != nil || duplicate {
		h.t.Fatalf("inbound %s: receipt=%#v duplicate=%v err=%v", envelope.ExternalEventID, receipt, duplicate, err)
	}
	return receipt
}

func (h *multiSourceHarness) group(conversation domain.ChannelConversation, id, thread, content string) domain.ChannelInboxReceipt {
	return h.inbound(domain.ChannelInboundEnvelope{ExternalEventID: "event-" + id, ChatType: "group", ExternalChatID: conversation.ExternalChatID,
		ExternalSenderID: "member-open", ExternalMessageID: "message-" + id, Content: content, ChatDisplayName: conversation.DisplayName, SenderDisplayName: "李四", SenderType: "user",
		ThreadID: thread, RootID: "root-" + thread, MentionedBot: true})
}

func (h *multiSourceHarness) private(id, content string) domain.ChannelInboxReceipt {
	return h.inbound(domain.ChannelInboundEnvelope{ExternalEventID: "event-" + id, ChatType: "p2p", ExternalChatID: "chat-owner",
		ExternalSenderID: "owner-open", ExternalMessageID: "message-" + id, Content: content})
}

func (h *multiSourceHarness) nextTurn(taskID string) domain.Turn {
	h.t.Helper()
	return h.nextRequest(taskID).Turn
}

// nextRequest is nextTurn with the whole request the backend received,
// including the tools allowed for the Turn.
func (h *multiSourceHarness) nextRequest(taskID string) app.ExecutionRequest {
	h.t.Helper()
	select {
	case request := <-h.executor.started:
		if taskID != "" && request.Task.ID != taskID {
			h.t.Fatalf("Turn started for %s, want %s", request.Task.ID, taskID)
		}
		return request
	case <-time.After(15 * time.Second):
		h.t.Fatalf("no Turn started for %s", taskID)
		return app.ExecutionRequest{}
	}
}

// bind adds a conversation to a Task from the Owner Web, with the shared
// context acknowledged and the occupant the Owner saw.
func (h *multiSourceHarness) bind(taskID, conversationID, occupant string) *http.Response {
	return requestJSON(h.t, h.client, http.MethodPost, h.server.URL+"/api/v1/tasks/"+taskID+"/channel-routes",
		map[string]any{"conversation_id": conversationID, "takeover_from_task_id": occupant, "shared_context_acknowledged": true}, h.csrf)
}

func (h *multiSourceHarness) mustBind(taskID, conversationID, occupant string) {
	h.t.Helper()
	if response := h.bind(taskID, conversationID, occupant); response.StatusCode != http.StatusCreated {
		h.t.Fatalf("bind %s to %s status=%d body=%s", conversationID, taskID, response.StatusCode, readBody(h.t, response))
	} else {
		response.Body.Close()
	}
}

func (h *multiSourceHarness) token(turn domain.Turn) string {
	h.t.Helper()
	token, err := h.capabilities.Issue(turn.TaskID, "main", turn.ID, time.Hour)
	if err != nil {
		h.t.Fatal(err)
	}
	return token
}

func (h *multiSourceHarness) webMessage(taskID, content string) {
	h.t.Helper()
	response := requestJSON(h.t, h.client, http.MethodPost, h.server.URL+"/api/v1/tasks/"+taskID+"/messages", map[string]any{"content": content}, h.csrf)
	if response.StatusCode >= 300 {
		h.t.Fatalf("Web message status=%d body=%s", response.StatusCode, readBody(h.t, response))
	}
	response.Body.Close()
}

// takeLive reads inbox/wait for the Turn until it has want messages.
func (h *multiSourceHarness) takeLive(token string, cursor *int64, live *[]domain.LiveInboxMessage, want int) {
	h.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for len(*live) < want && time.Now().Before(deadline) {
		wait := agentRequest(h.t, h.server.URL+"/api/v1/agent/turn/inbox/wait", http.MethodPost, token, map[string]any{"after_cursor": *cursor, "timeout_seconds": 1})
		var batch struct {
			Messages []domain.LiveInboxMessage `json:"messages"`
		}
		decodeErr := json.NewDecoder(wait.Body).Decode(&batch)
		wait.Body.Close()
		if wait.StatusCode != http.StatusOK || decodeErr != nil {
			h.t.Fatalf("inbox/wait status=%d err=%v", wait.StatusCode, decodeErr)
		}
		for _, message := range batch.Messages {
			*cursor = max(*cursor, message.Sequence)
		}
		*live = append(*live, batch.Messages...)
	}
	if len(*live) != want {
		h.t.Fatalf("live messages=%d, want %d: %+v", len(*live), want, *live)
	}
}

// statusCards returns the Task's per-receipt channel status cards as the
// conversation page serves them.
func (h *multiSourceHarness) statusCards(taskID string) []domain.ConversationItem {
	h.t.Helper()
	page, err := h.database.ConversationPage(h.ctx, taskID, 0, 0, 500, nil)
	if err != nil {
		h.t.Fatal(err)
	}
	var cards []domain.ConversationItem
	for _, item := range page.Items {
		if item.Kind == "agent_channel_route" && item.Payload["status_card"] == true {
			cards = append(cards, item)
		}
	}
	return cards
}

// restart stands in for a crash and a service restart. This server's channel
// loops stop and its running Turn is left as a crashed process leaves it.
// A second server then opens the same database file and starts the way
// cmd/aha does: RecoverInterrupted, then ResumePending. The returned harness
// shares the data (Task, groups, private chat) and the Owner's login.
func (h *multiSourceHarness) restart() *multiSourceHarness {
	h.t.Helper()
	t, ctx := h.t, h.ctx
	h.stopChannels()
	database, err := store.Open(ctx, filepath.Join(h.dataDir, "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	result, err := database.RecoverInterrupted(ctx, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("restart: recovered turns=%d requeued=%d", result.Turns, result.RequeuedInboxItems)
	executor := &blockingAgentAPIExecutor{started: make(chan app.ExecutionRequest, 8), release: make(chan struct{}, 8), done: make(chan struct{})}
	appService := assembly.NewService(database, nil, executor)
	channelService := channel.New(channel.Config{Store: database, App: appService, Secrets: h.secrets, DataDir: h.dataDir})
	capabilities := agentapi.NewCapabilities()
	server := httptest.NewServer(New(Config{
		Store: database, Auth: auth.NewService(database, "setup-test", time.Hour),
		App: appService, Channels: channelService, AgentCapabilities: capabilities, Secrets: h.secrets,
	}).Handler())
	t.Cleanup(server.Close)
	appService.SetAgentAPI(capabilities, server.URL)
	oldURL, _ := url.Parse(h.server.URL)
	newURL, _ := url.Parse(server.URL)
	h.client.Jar.SetCookies(newURL, h.client.Jar.Cookies(oldURL))
	next := *h
	next.database, next.executor, next.app, next.channels, next.capabilities, next.server = database, executor, appService, channelService, capabilities, server
	runCtx, stop := context.WithCancel(ctx)
	next.stopChannels = stop
	channelService.Start(runCtx)
	t.Cleanup(func() {
		stop()
		close(executor.release)
		shutdownCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if err := appService.Shutdown(shutdownCtx); err != nil {
			t.Errorf("waiting for Turns to stop after the restart: %v", err)
		}
	})
	if err := appService.ResumePending(ctx); err != nil {
		t.Fatal(err)
	}
	return &next
}
