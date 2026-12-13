package httpapi

import (
	"context"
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

// One normal Task is bound to the Owner private chat and two groups that share
// a name. A Turn started by group A is still running (a long job) when group B,
// the private chat and the Web send short questions. The chain is real inside
// one process: Web binds, channel intake, the Main Turn, inbox/wait, the
// channel MCP and the agent channel API. No plugin runtime runs, so queued
// deliveries stay in the isolated database.
//
// It checks that all three reach the running Turn in order with their own
// source and authority; that B can be answered first and A afterwards, each
// in its own group and topic; that a call without a receipt is refused once
// the Turn holds several sources instead of guessing; that permission
// requests and private-chat actions follow the message they are for; and that
// the Web answer is not mirrored into any of the conversations.
func TestOneTurnAnswersPrivateChatAndSeveralGroupsSeparately(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	database, err := store.Open(ctx, filepath.Join(dataDir, "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	executor := &blockingAgentAPIExecutor{started: make(chan app.ExecutionRequest, 8), release: make(chan struct{}, 8), done: make(chan struct{})}
	appService := app.NewService(database, nil, executor)
	secrets := &fakeSecretStore{values: map[string]string{}}
	channelService := channel.New(channel.Config{Store: database, App: appService, Secrets: secrets, DataDir: dataDir})
	capabilities := agentapi.NewCapabilities()
	server := httptest.NewServer(New(Config{
		Store: database, Auth: auth.NewService(database, "setup-test", time.Hour),
		App: appService, Channels: channelService, AgentCapabilities: capabilities, Secrets: secrets,
	}).Handler())
	defer server.Close()
	appService.SetAgentAPI(capabilities, server.URL)
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	csrf := registerOwner(t, client, server.URL)
	owner, err := database.OwnerByUsername(ctx, "owner")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	work := createHardwareAPITask(t, database)
	if work.Status == domain.TaskDraft {
		stamp := now.Format(time.RFC3339Nano)
		if err := database.UpdateTaskStatus(ctx, work.ID, domain.TaskDraft, domain.TaskPreparing, stamp, ""); err != nil {
			t.Fatal(err)
		}
		if err := database.UpdateTaskStatus(ctx, work.ID, domain.TaskPreparing, domain.TaskActive, stamp, ""); err != nil {
			t.Fatal(err)
		}
	}
	snapshot, err := database.RuntimeSnapshot(ctx, work.RuntimeConfigSnapshotID)
	if err != nil {
		t.Fatal(err)
	}

	plugin := domain.ChannelPlugin{ID: "multi-source-plugin", ProviderKey: "feishu", DisplayName: "飞书", ManifestVersion: 1, PackageVersion: "1", ProtocolMin: 1, ProtocolMax: 1, InstallState: "installed", Enabled: true, Revision: 1, DiscoveredAt: now, UpdatedAt: now}
	if err := database.UpsertChannelPlugin(ctx, plugin); err != nil {
		t.Fatal(err)
	}
	hostProject := domain.Project{ID: "multi-source-host-project", Name: "Channel", ProjectType: "channel", DefaultWorkspaceID: "multi-source-host-workspace", KnowledgePolicy: "enabled", CreatedAt: now, UpdatedAt: now}
	hostWorkspace := domain.Workspace{ID: hostProject.DefaultWorkspaceID, ProjectID: hostProject.ID, Name: "Channel", Locality: "local", Transport: "native", RootPath: dataDir, Health: "ready", AgentAPIMode: "global", AgentAPIStatus: "unknown", CreatedAt: now, UpdatedAt: now}
	instance := domain.ChannelInstance{ID: "multi-source-instance", PluginID: plugin.ID, OwnerID: owner.ID, RuntimeDeviceID: "local", Name: "团队飞书", Status: "ready", Revision: 1, HostProjectID: hostProject.ID, HostWorkspaceID: hostWorkspace.ID,
		Config: map[string]any{"operation_scope_mode": "all", "runtime_bot_open_id": "multi-source-bot", "channel_permission_ids": []string{domain.FeishuFullGroupPermission}}, CreatedAt: now, UpdatedAt: now}
	groupEndpoint := domain.ChannelEndpoint{ID: "multi-source-group-endpoint", InstanceID: instance.ID, Kind: domain.ChannelEndpointGroupDigitalHuman, Enabled: true, Config: map[string]any{}, CreatedAt: now, UpdatedAt: now}
	privateEndpoint := domain.ChannelEndpoint{ID: "multi-source-private-endpoint", InstanceID: instance.ID, Kind: domain.ChannelEndpointAssistantDM, Enabled: true, Config: map[string]any{}, CreatedAt: now, UpdatedAt: now}
	if err := database.CreateChannelInstanceWithHost(ctx, hostProject, hostWorkspace, instance, []domain.ChannelEndpoint{groupEndpoint, privateEndpoint}); err != nil {
		t.Fatal(err)
	}
	if _, err := database.BindChannelOwnerIdentity(ctx, domain.ChannelIdentityLink{ID: "multi-source-owner", InstanceID: instance.ID, OwnerID: owner.ID, ExternalUserID: "owner-open", Role: "owner", DisplayName: "Owner", Status: "active", LinkedAt: now}); err != nil {
		t.Fatal(err)
	}
	makeGroup := func(key string) domain.ChannelConversation {
		t.Helper()
		host, err := appService.CreateTask(ctx, app.CreateTaskInput{ProjectID: hostProject.ID, WorkspaceID: hostWorkspace.ID, Title: "飞书群聊 · " + key, Request: "host", Isolation: "inplace", ModelID: snapshot.ModelID, Filesystem: "read-only", Approval: "never", CollaborationMode: "single", MaxAgents: 1, KnowledgePolicy: "enabled", AllowSystemProject: true})
		if err != nil {
			t.Fatal(err)
		}
		conversation := domain.ChannelConversation{ID: "multi-source-" + key, InstanceID: instance.ID, EndpointID: groupEndpoint.ID, ScopeKeyVersion: 2, ScopeKey: "scope-" + key, ExternalChatID: "oc_" + key, DisplayName: "研发群", HostTaskID: host.ID, Status: "active", CreatedAt: now, UpdatedAt: now}
		if err := database.CreateChannelConversation(ctx, conversation, domain.ChannelSession{ID: "session-" + key, ConversationID: conversation.ID, Generation: 1, Mode: "group_qa", Status: "active", StartedAt: now}); err != nil {
			t.Fatal(err)
		}
		if err := database.EnsureConversationHostSubscription(ctx, instance.ID, conversation.ID, host.ID, now); err != nil {
			t.Fatal(err)
		}
		return conversation
	}
	groupA, groupB := makeGroup("a"), makeGroup("b")
	participant, err := database.UpsertChannelParticipant(ctx, domain.ChannelIdentityLink{ID: "multi-source-member", InstanceID: instance.ID, ExternalUserID: "member-open", Role: "participant", DisplayName: "李四", Status: "active", LinkedAt: now})
	if err != nil {
		t.Fatal(err)
	}
	for _, conversation := range []domain.ChannelConversation{groupA, groupB} {
		if err := database.UpsertChannelConversationMember(ctx, conversation.ID, participant.ID, false, now); err != nil {
			t.Fatal(err)
		}
	}

	runCtx, stop := context.WithCancel(ctx)
	channelService.Start(runCtx)
	defer func() {
		stop()
		close(executor.release)
		shutdownCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if err := appService.Shutdown(shutdownCtx); err != nil {
			t.Errorf("waiting for Turns to stop: %v", err)
		}
	}()
	inbound := func(envelope domain.ChannelInboundEnvelope) domain.ChannelInboxReceipt {
		t.Helper()
		envelope.SchemaVersion, envelope.InstanceID, envelope.EventType, envelope.OccurredAt = 1, instance.ID, "message", time.Now().UTC()
		receipt, duplicate, err := channelService.ReceiveInbound(ctx, channel.RuntimeClaims{InstanceID: instance.ID, Scopes: map[string]bool{"channel.inbound.write": true}}, envelope)
		if err != nil || duplicate {
			t.Fatalf("inbound %s: receipt=%#v duplicate=%v err=%v", envelope.ExternalEventID, receipt, duplicate, err)
		}
		return receipt
	}
	group := func(conversation domain.ChannelConversation, id, thread, content string) domain.ChannelInboxReceipt {
		return inbound(domain.ChannelInboundEnvelope{ExternalEventID: "event-" + id, ChatType: "group", ExternalChatID: conversation.ExternalChatID,
			ExternalSenderID: "member-open", ExternalMessageID: "message-" + id, Content: content, ChatDisplayName: conversation.DisplayName, SenderDisplayName: "李四", SenderType: "user",
			ThreadID: thread, RootID: "root-" + thread, MentionedBot: true})
	}
	private := func(id, content string) domain.ChannelInboxReceipt {
		return inbound(domain.ChannelInboundEnvelope{ExternalEventID: "event-" + id, ChatType: "p2p", ExternalChatID: "chat-owner",
			ExternalSenderID: "owner-open", ExternalMessageID: "message-" + id, Content: content})
	}
	nextTurn := func(taskID string) domain.Turn {
		t.Helper()
		select {
		case request := <-executor.started:
			if taskID != "" && request.Task.ID != taskID {
				t.Fatalf("Turn started for %s, want %s", request.Task.ID, taskID)
			}
			return request.Turn
		case <-time.After(15 * time.Second):
			t.Fatalf("no Turn started for %s", taskID)
			return domain.Turn{}
		}
	}

	// The Owner private chat exists once the Owner has written to it; its own
	// assistant Task answers that first message.
	first := private("dm-first", "你好")
	_ = first
	hostTurn := nextTurn("")
	executor.release <- struct{}{}
	_ = hostTurn
	var privateChat domain.ChannelDestination
	deadline := time.Now().Add(5 * time.Second)
	for privateChat.ConversationID == "" && time.Now().Before(deadline) {
		destinations, err := database.ChannelDestinations(ctx, owner.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, destination := range destinations {
			if destination.EndpointKind == domain.ChannelEndpointAssistantDM {
				privateChat = destination
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if privateChat.ConversationID == "" {
		t.Fatal("the private chat was not registered")
	}

	// Owner Web binds group A, the private chat and group B to the Task.
	bind := func(conversationID string, shared bool) *http.Response {
		return requestJSON(t, client, http.MethodPost, server.URL+"/api/v1/tasks/"+work.ID+"/channel-routes",
			map[string]any{"conversation_id": conversationID, "takeover_from_task_id": "", "shared_context_acknowledged": shared}, csrf)
	}
	if response := bind(groupA.ID, false); response.StatusCode != http.StatusCreated {
		t.Fatalf("bind group A status=%d body=%s", response.StatusCode, readBody(t, response))
	}
	// The private chat would share the Task with group A: confirm first.
	response := bind(privateChat.ConversationID, false)
	if response.StatusCode != http.StatusConflict || !strings.Contains(readBody(t, response), store.ChannelRouteErrorSharedContext) {
		t.Fatalf("private chat without the shared-context confirmation status=%d", response.StatusCode)
	}
	for _, conversationID := range []string{privateChat.ConversationID, groupB.ID} {
		if response := bind(conversationID, true); response.StatusCode != http.StatusCreated {
			t.Fatalf("bind %s status=%d body=%s", conversationID, response.StatusCode, readBody(t, response))
		}
	}
	routes, err := database.ActiveChannelTaskRoutesForTask(ctx, work.ID)
	if err != nil || len(routes) != 3 {
		t.Fatalf("Task routes=%v err=%v", routes, err)
	}

	// Group A starts a long Turn.
	receiptA := group(groupA, "a-1", "omt_a", "A 群：请跑完整回归")
	turn := nextTurn(work.ID)
	token, err := capabilities.Issue(work.ID, "main", turn.ID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	mcp := server.URL + "/api/v1/agent/channel/mcp"
	preview := func(body map[string]any) *http.Response {
		return agentRequest(t, server.URL+"/api/v1/agent/channel/actions/preview", http.MethodPost, token, body)
	}
	// A group Turn has no private-chat authority.
	if response := preview(map[string]any{"operation": "exit"}); response.StatusCode != http.StatusForbidden {
		t.Fatalf("private-chat action in a group-only Turn status=%d body=%s", response.StatusCode, readBody(t, response))
	}
	// Only group A so far: a reply without a receipt still means A.
	if reply := coreMCPCallTool(t, mcp, token, "channel_reply", map[string]any{"message": "A-ACK 已开始"}); reply.IsError {
		t.Fatalf("single-source default reply=%#v", reply)
	}

	// While A waits: group B (same name), the private chat and the Web, each
	// taken by inbox/wait before the next arrives (channel intake is queued).
	var live []domain.LiveInboxMessage
	cursor := int64(0)
	takeLive := func(want int) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for len(live) < want && time.Now().Before(deadline) {
			wait := agentRequest(t, server.URL+"/api/v1/agent/turn/inbox/wait", http.MethodPost, token, map[string]any{"after_cursor": cursor, "timeout_seconds": 1})
			var batch struct {
				Messages []domain.LiveInboxMessage `json:"messages"`
			}
			decodeErr := json.NewDecoder(wait.Body).Decode(&batch)
			wait.Body.Close()
			if wait.StatusCode != http.StatusOK || decodeErr != nil {
				t.Fatalf("inbox/wait status=%d err=%v", wait.StatusCode, decodeErr)
			}
			for _, message := range batch.Messages {
				cursor = max(cursor, message.Sequence)
			}
			live = append(live, batch.Messages...)
		}
		if len(live) != want {
			t.Fatalf("live messages=%d, want %d: %+v", len(live), want, live)
		}
	}
	receiptB := group(groupB, "b-1", "omt_b", "B 群：版本号是多少？")
	takeLive(1)
	receiptDM := private("dm-2", "私聊：顺便把 A 的结论发我")
	takeLive(2)
	webResponse := requestJSON(t, client, http.MethodPost, server.URL+"/api/v1/tasks/"+work.ID+"/messages", map[string]any{"content": "Web：注意别动生产库"}, csrf)
	if webResponse.StatusCode >= 300 {
		t.Fatalf("Web message status=%d body=%s", webResponse.StatusCode, readBody(t, webResponse))
	}
	webResponse.Body.Close()
	takeLive(3)
	receiptOf := func(message domain.LiveInboxMessage) string {
		receipt, _ := message.Payload["channel_receipt_id"].(string)
		return receipt
	}
	if receiptOf(live[0]) != receiptB.ID || live[0].Source.Authority != "task_channel_participant" ||
		receiptOf(live[1]) != receiptDM.ID || live[1].Source.Authority != "owner_channel" ||
		receiptOf(live[2]) != "" || live[2].Source.Authority != "owner" {
		t.Fatalf("live order or sources: %+v", live)
	}
	if turnRecord, err := database.Turn(ctx, turn.ID); err != nil || turnRecord.Status != domain.TurnRunning {
		t.Fatalf("the Turn ended before taking the messages: %+v err=%v", turnRecord, err)
	}
	t.Logf("evidence live claims turn=%s: B=%s (%s), private=%s (%s), web (%s)", turn.ID, receiptB.ID, live[0].Source.Authority, receiptDM.ID, live[1].Source.Authority, live[2].Source.Authority)

	deliveries := func(marker string) []domain.ChannelDelivery {
		t.Helper()
		items, err := database.ChannelDeliveries(ctx, instance.ID, 200)
		if err != nil {
			t.Fatal(err)
		}
		var found []domain.ChannelDelivery
		for _, item := range items {
			payload, _ := json.Marshal(item.SemanticPayload)
			if strings.Contains(string(payload), marker) {
				found = append(found, item)
			}
		}
		return found
	}
	// Several sources now: no tool guesses which message a call is for.
	ambiguous := coreMCPCallTool(t, mcp, token, "channel_reply", map[string]any{"message": "GUESSED-REPLY"})
	if !ambiguous.IsError || len(deliveries("GUESSED-REPLY")) != 0 {
		t.Fatalf("receipt-less reply with several sources=%#v", ambiguous)
	}
	for _, receiptID := range []string{receiptA.ID, receiptB.ID, receiptDM.ID} {
		if !strings.Contains(ambiguous.Text, receiptID) || strings.Count(ambiguous.Text, "研发群") != 2 {
			t.Fatalf("refusal does not list receipt %s: %s", receiptID, ambiguous.Text)
		}
	}
	t.Logf("evidence receipt-less channel_reply refused: %s", ambiguous.Text)
	if decision := coreMCPCallTool(t, mcp, token, "channel_reply_decision", map[string]any{"reason": "猜一个"}); !decision.IsError || !strings.Contains(decision.Text, receiptB.ID) {
		t.Fatalf("receipt-less decision=%#v", decision)
	}
	if permission := coreMCPCallTool(t, mcp, token, "channel_request_permission", map[string]any{"action": "读取生产库", "reason": "x"}); !permission.IsError || !strings.Contains(permission.Text, receiptA.ID) {
		t.Fatalf("receipt-less permission=%#v", permission)
	}
	handoff := agentRequest(t, server.URL+"/api/v1/agent/channel/handoffs", http.MethodPost, token, map[string]any{"summary": "转给 Owner"})
	if body := readBody(t, handoff); handoff.StatusCode != http.StatusBadRequest || !strings.Contains(body, store.ChannelRouteErrorReceiptRequired) {
		t.Fatalf("receipt-less group handoff status=%d body=%s", handoff.StatusCode, body)
	}

	// Document tools stay offered in the mixed Turn and act for the message
	// they name. The link is deliberately unsupported: a call that passed
	// the access check fails only on the link, before any provider request.
	listed := agentRequest(t, mcp, http.MethodPost, token, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"})
	var toolList struct {
		Result struct {
			Tools []struct {
				Name        string         `json:"name"`
				InputSchema map[string]any `json:"inputSchema"`
			} `json:"tools"`
		} `json:"result"`
	}
	decodeResponse(t, listed, &toolList)
	documentTools := 0
	for _, tool := range toolList.Result.Tools {
		if strings.HasPrefix(tool.Name, "channel_doc_") {
			properties, _ := tool.InputSchema["properties"].(map[string]any)
			if _, ok := properties["inbound_receipt_id"]; !ok {
				t.Fatalf("%s has no inbound_receipt_id: %v", tool.Name, tool.InputSchema)
			}
			documentTools++
		}
	}
	if documentTools != 3 {
		t.Fatalf("document tools offered in the mixed Turn=%d: %+v", documentTools, toolList.Result.Tools)
	}
	aliases := map[string]string{receiptA.ID: "receipt-A", receiptB.ID: "receipt-B", receiptDM.ID: "receipt-DM", "": "none", "channel_inbox_not_in_turn": "foreign"}
	evidence := func(tool, source, receiptID, result string) {
		t.Logf("evidence tool=%s source=%s receipt=%s result=%s", tool, source, aliases[receiptID], result)
	}
	const unsupportedLink = "https://example.invalid/not-a-feishu-doc"
	for _, check := range []struct {
		source, receiptID, want string
	}{
		{"none", "", store.ChannelRouteErrorReceiptRequired},
		{"group-A", receiptA.ID, "channel_doc_unsupported_link"},
		{"group-B", receiptB.ID, "channel_doc_unsupported_link"},
		{"private-chat", receiptDM.ID, "channel_doc_unsupported_link"},
		{"foreign", "channel_inbox_not_in_turn", "forbidden"},
	} {
		arguments := map[string]any{"url": unsupportedLink}
		if check.receiptID != "" {
			arguments["inbound_receipt_id"] = check.receiptID
		}
		read := coreMCPCallTool(t, mcp, token, "channel_doc_read", arguments)
		got := "ok"
		switch {
		case strings.Contains(read.Text, "本轮收到了多个会话"):
			got = store.ChannelRouteErrorReceiptRequired
		case strings.Contains(read.Text, "channel_doc_unsupported_link"):
			got = "channel_doc_unsupported_link"
		case strings.Contains(read.Text, "forbidden"):
			got = "forbidden"
		}
		if !read.IsError || got != check.want {
			t.Fatalf("channel_doc_read for %s=%#v, want %s", check.source, read, check.want)
		}
		evidence("channel_doc_read", check.source, check.receiptID, got)
	}
	write := coreMCPCallTool(t, mcp, token, "channel_doc_write", map[string]any{"action": "insert_markdown", "url": unsupportedLink, "markdown": "x", "inbound_receipt_id": receiptB.ID})
	if !write.IsError || !strings.Contains(write.Text, "channel_doc_permission_required") {
		t.Fatalf("an unapproved group member's document write=%#v", write)
	}
	evidence("channel_doc_write", "group-B", receiptB.ID, "channel_doc_permission_required")
	if write := coreMCPCallTool(t, mcp, token, "channel_doc_write", map[string]any{"action": "insert_markdown", "url": unsupportedLink, "markdown": "x"}); !write.IsError || !strings.Contains(write.Text, "本轮收到了多个会话") {
		t.Fatalf("an unnamed document write=%#v", write)
	}
	evidence("channel_doc_write", "none", "", store.ChannelRouteErrorReceiptRequired)

	// Contacts and outreach name their group when the Task has several.
	if contacts := coreMCPCallTool(t, mcp, token, "channel_contacts", map[string]any{}); !contacts.IsError || !strings.Contains(contacts.Text, groupA.ID) || !strings.Contains(contacts.Text, groupB.ID) {
		t.Fatalf("contacts without a group=%#v", contacts)
	}
	evidence("channel_contacts", "none", "", "target_required(lists both groups)")
	if contacts := coreMCPCallTool(t, mcp, token, "channel_contacts", map[string]any{"conversation_id": groupB.ID}); contacts.IsError || !strings.Contains(contacts.Text, groupB.ID) || strings.Contains(contacts.Text, groupA.ID) {
		t.Fatalf("contacts of group B=%#v", contacts)
	}
	evidence("channel_contacts", "explicit group-B", "", "ok(group-B only)")

	// B is answered first, in group B's own topic.
	if reply := coreMCPCallTool(t, mcp, token, "channel_reply", map[string]any{"message": "B-REPLY 版本是 1.2", "inbound_receipt_id": receiptB.ID}); reply.IsError {
		t.Fatalf("reply to B=%#v", reply)
	}
	replyB := deliveries("B-REPLY")
	if len(replyB) != 1 || replyB[0].ConversationID != groupB.ID {
		t.Fatalf("B reply deliveries=%+v", replyB)
	}
	target, err := database.ChannelDeliveryTarget(ctx, groupB.ID, replyB[0].SourceEventSequence)
	if err != nil || target["thread_id"] != "omt_b" || target["reply_message_id"] != "message-b-1" {
		t.Fatalf("B reply target=%v err=%v", target, err)
	}
	// The private chat gets its own answer; the group tools refuse it.
	if permission := coreMCPCallTool(t, mcp, token, "channel_request_permission", map[string]any{"action": "x", "reason": "x", "inbound_receipt_id": receiptDM.ID}); !permission.IsError {
		t.Fatalf("permission request for a private-chat message=%#v", permission)
	}
	if reply := coreMCPCallTool(t, mcp, token, "channel_reply", map[string]any{"message": "DM-REPLY 稍后发你", "inbound_receipt_id": receiptDM.ID, "mention_identity_link_ids": []string{participant.ID}}); !reply.IsError {
		t.Fatalf("a private-chat reply took a group mention: %#v", reply)
	}
	if reply := coreMCPCallTool(t, mcp, token, "channel_reply", map[string]any{"message": "DM-REPLY 稍后发你", "inbound_receipt_id": receiptDM.ID}); reply.IsError {
		t.Fatalf("reply to the private chat=%#v", reply)
	}
	if replyDM := deliveries("DM-REPLY"); len(replyDM) != 1 || replyDM[0].ConversationID != privateChat.ConversationID {
		t.Fatalf("private chat reply deliveries=%+v", replyDM)
	}
	// A private-chat action names the Owner's private-chat message it acts
	// for: with several sources the latest private-chat message does not
	// stand in for it, and a group member's receipt cannot either.
	if response := preview(map[string]any{"operation": "exit", "inbound_receipt_id": receiptB.ID}); response.StatusCode != http.StatusForbidden {
		t.Fatalf("private-chat action with a group receipt status=%d body=%s", response.StatusCode, readBody(t, response))
	}
	unnamed := preview(map[string]any{"operation": "exit"})
	if body := readBody(t, unnamed); unnamed.StatusCode != http.StatusBadRequest || !strings.Contains(body, store.ChannelRouteErrorReceiptRequired) || !strings.Contains(body, receiptDM.ID) {
		t.Fatalf("private-chat action without a receipt status=%d body=%s", unnamed.StatusCode, body)
	}
	catalog := agentRequest(t, server.URL+"/api/v1/agent/channel/catalog", http.MethodGet, token, nil)
	if body := readBody(t, catalog); catalog.StatusCode != http.StatusBadRequest || !strings.Contains(body, store.ChannelRouteErrorReceiptRequired) {
		t.Fatalf("private-chat catalog without a receipt status=%d body=%s", catalog.StatusCode, body)
	}
	catalog = agentRequest(t, server.URL+"/api/v1/agent/channel/catalog?inbound_receipt_id="+receiptDM.ID, http.MethodGet, token, nil)
	if body := readBody(t, catalog); catalog.StatusCode != http.StatusOK {
		t.Fatalf("private-chat catalog for the private-chat message status=%d body=%s", catalog.StatusCode, body)
	}
	actionResponse := preview(map[string]any{"operation": "exit", "inbound_receipt_id": receiptDM.ID})
	var created struct {
		Action domain.ChannelPendingAction `json:"action"`
	}
	if actionResponse.StatusCode != http.StatusCreated {
		t.Fatalf("private-chat action status=%d body=%s", actionResponse.StatusCode, readBody(t, actionResponse))
	}
	decodeResponse(t, actionResponse, &created)
	if created.Action.ConversationID != privateChat.ConversationID || created.Action.TargetID != work.ID {
		t.Fatalf("private-chat action=%+v", created.Action)
	}
	// A group member's permission request goes to that member's group.
	if permission := coreMCPCallTool(t, mcp, token, "channel_request_permission", map[string]any{"action": "读取 B 群日志", "reason": "B 群请求", "inbound_receipt_id": receiptB.ID}); permission.IsError {
		t.Fatalf("permission request for B=%#v", permission)
	}
	requests, err := database.ListTaskPermissionRequests(ctx, work.ID, 10)
	if err != nil || len(requests) != 1 || requests[0].ChannelConversationID != groupB.ID || requests[0].InboundReceiptID != receiptB.ID || requests[0].ApplicantIdentityLinkID != participant.ID {
		t.Fatalf("permission requests=%+v err=%v", requests, err)
	}

	// A resumes later and is answered in group A's own topic.
	if reply := coreMCPCallTool(t, mcp, token, "channel_reply", map[string]any{"message": "A-REPLY 回归通过", "inbound_receipt_id": receiptA.ID}); reply.IsError {
		t.Fatalf("reply to A=%#v", reply)
	}
	replyA := deliveries("A-REPLY")
	if len(replyA) != 1 || replyA[0].ConversationID != groupA.ID {
		t.Fatalf("A reply deliveries=%+v", replyA)
	}
	target, err = database.ChannelDeliveryTarget(ctx, groupA.ID, replyA[0].SourceEventSequence)
	if err != nil || target["thread_id"] != "omt_a" || target["reply_message_id"] != "message-a-1" {
		t.Fatalf("A reply target=%v err=%v", target, err)
	}
	for _, item := range append(append(replyA, replyB...), deliveries("DM-REPLY")...) {
		payload, _ := json.Marshal(item.SemanticPayload)
		if strings.Contains(string(payload), "Web：注意别动生产库") {
			t.Fatalf("a channel reply carried the Web message: %s", payload)
		}
	}

	// The Turn ends: the Web answer is not mirrored into any conversation and
	// every receipt has its own status card.
	// (The private chat's own assistant Task answered the first message
	// before the binding; only deliveries after this point count.)
	before, err := database.ChannelDeliveries(ctx, instance.ID, 200)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, item := range before {
		seen[item.ID] = true
	}
	executor.release <- struct{}{}
	waitForTaskStatus(t, database, work.ID, domain.TaskWaitingUser)
	items, err := database.ChannelDeliveries(ctx, instance.ID, 200)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range items {
		if seen[item.ID] {
			continue
		}
		if text, _ := item.SemanticPayload["text"].(string); text == "done" {
			t.Fatalf("the Turn's Web answer was mirrored to %s", item.ConversationID)
		}
	}
	page, err := database.ConversationPage(ctx, work.ID, 0, 0, 500, nil)
	if err != nil {
		t.Fatal(err)
	}
	statuses := map[string]string{}
	for _, item := range page.Items {
		if item.Kind == "agent_channel_route" && item.Payload["status_card"] == true {
			receiptID, _ := item.Payload["inbound_receipt_id"].(string)
			status, _ := item.Payload["message_status"].(string)
			statuses[receiptID] = status
		}
	}
	for _, receiptID := range []string{receiptA.ID, receiptB.ID, receiptDM.ID} {
		if statuses[receiptID] != "replied" {
			t.Fatalf("status cards=%v, want each receipt replied", statuses)
		}
	}
	t.Logf("evidence status cards after the Turn: %v", statuses)

	// Delivery retry. The provider fails B's reply once (retryable), then for
	// good; the Owner replays it. Each retry keeps B's group, topic and the
	// quoted message, and A's and the private chat's replies are delivered
	// once, untouched by B's failures.
	byID := func(id string) domain.ChannelDelivery {
		t.Helper()
		item, err := database.ChannelDelivery(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return item
	}
	claim := func() map[string]domain.ChannelDelivery {
		t.Helper()
		leased, err := database.ClaimChannelDeliveries(ctx, instance.ID, 100, time.Now().UTC(), time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]domain.ChannelDelivery{}
		for _, item := range leased {
			out[item.ID] = item
		}
		return out
	}
	targetOf := func(item domain.ChannelDelivery) map[string]string {
		t.Helper()
		target, err := database.ChannelDeliveryTarget(ctx, item.ConversationID, item.SourceEventSequence)
		if err != nil {
			t.Fatal(err)
		}
		return target
	}
	replyDM := deliveries("DM-REPLY")
	// Each conversation sends in stream order: earlier messages (A's
	// acknowledgement, the private chat's first answer) go out first.
	wanted := map[string]bool{replyA[0].ID: true, replyB[0].ID: true, replyDM[0].ID: true}
	leased := map[string]domain.ChannelDelivery{}
	for round := 0; len(leased) < len(wanted) && round < 10; round++ {
		for id, item := range claim() {
			if wanted[id] {
				leased[id] = item
				continue
			}
			if err := database.AckChannelDelivery(ctx, instance.ID, id, item.LeaseID, "provider-"+id, "", nil, time.Now().UTC()); err != nil {
				t.Fatal(err)
			}
		}
	}
	if len(leased) != len(wanted) {
		t.Fatalf("reply deliveries claimed=%v, want %v", leased, wanted)
	}
	now = time.Now().UTC()
	if err := database.NackChannelDelivery(ctx, instance.ID, replyB[0].ID, leased[replyB[0].ID].LeaseID, "provider_timeout", "unknown", 0, false, "", now); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{replyA[0].ID, replyDM[0].ID} {
		if err := database.AckChannelDelivery(ctx, instance.ID, id, leased[id].LeaseID, "provider-"+id, "", nil, now); err != nil {
			t.Fatal(err)
		}
	}
	evidence("delivery", "group-B", receiptB.ID, "nack(retryable)")
	// claimOnly delivers whatever else is due (later control cards) and
	// returns the wanted delivery; A's and the private chat's replies must
	// never come back.
	claimOnly := func(want string) domain.ChannelDelivery {
		t.Helper()
		for round := 0; round < 10; round++ {
			var found *domain.ChannelDelivery
			for id, item := range claim() {
				if id == replyA[0].ID || id == replyDM[0].ID {
					t.Fatalf("an accepted reply was sent again: %+v", item)
				}
				if id == want {
					found = &item
					continue
				}
				if err := database.AckChannelDelivery(ctx, instance.ID, id, item.LeaseID, "provider-"+id, "", nil, time.Now().UTC()); err != nil {
					t.Fatal(err)
				}
			}
			if found != nil {
				return *found
			}
		}
		t.Fatalf("delivery %s never became due", want)
		return domain.ChannelDelivery{}
	}
	retry := claimOnly(replyB[0].ID)
	if retry.ConversationID != groupB.ID || retry.Attempts < 1 {
		t.Fatalf("B retry=%+v", retry)
	}
	if target := targetOf(retry); target["thread_id"] != "omt_b" || target["reply_message_id"] != "message-b-1" {
		t.Fatalf("B retry target=%v", target)
	}
	if err := database.NackChannelDelivery(ctx, instance.ID, retry.ID, retry.LeaseID, "provider_rejected", "confirmed_failure", 0, true, "", now); err != nil {
		t.Fatal(err)
	}
	if state := byID(replyB[0].ID).State; state != "dead_letter" {
		t.Fatalf("B after a permanent failure state=%s", state)
	}
	evidence("delivery", "group-B", receiptB.ID, "nack(permanent)->dead_letter")
	replay, err := database.ReplayChannelDelivery(ctx, replyB[0].ID, instance.ID, now)
	if err != nil || replay.ConversationID != groupB.ID || replay.ReplayOfID != replyB[0].ID {
		t.Fatalf("replay=%+v err=%v", replay, err)
	}
	if target := targetOf(replay); target["thread_id"] != "omt_b" || target["reply_message_id"] != "message-b-1" {
		t.Fatalf("B replay target=%v", target)
	}
	replayed := claimOnly(replay.ID)
	if err := database.AckChannelDelivery(ctx, instance.ID, replay.ID, replayed.LeaseID, "provider-replay", "", nil, now); err != nil {
		t.Fatal(err)
	}
	evidence("delivery", "group-B", receiptB.ID, "replay->delivered")
	for _, id := range []string{replyA[0].ID, replyDM[0].ID} {
		if item := byID(id); item.State != "delivered" || item.Attempts != 1 {
			t.Fatalf("delivery %s after B's retries: state=%s attempts=%d", id, item.State, item.Attempts)
		}
	}
	if marker := deliveries("B-REPLY"); len(marker) != 2 {
		t.Fatalf("B's reply rows (original + one replay)=%d", len(marker))
	}
	for _, marker := range []string{"A-REPLY", "DM-REPLY"} {
		if rows := deliveries(marker); len(rows) != 1 {
			t.Fatalf("%s rows=%d after B's retries", marker, len(rows))
		}
	}
}
