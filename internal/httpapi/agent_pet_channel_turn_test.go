package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"slices"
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

// A pet channel Turn reaches the aha2_channel tools the same way an
// ordinary routed Task does. The chain is real end to end inside one process:
// the owner routes a group conversation to task_pet over the Web API, the
// channel runtime hands in a Feishu topic message, the channel service turns it into a
// task_pet Turn, and that Turn's token drives the tools. No plugin runtime is
// running and none is started, so the queued reply and permission card stay
// in the isolated database and nothing reaches a real channel.
func TestPetChannelTurnUsesEveryChannelToolThroughARealTaskRoute(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	database, err := store.Open(ctx, filepath.Join(dataDir, "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	executor := &blockingAgentAPIExecutor{started: make(chan app.ExecutionRequest, 4), release: make(chan struct{}, 1), done: make(chan struct{})}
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
	activate := func(task domain.Task) {
		t.Helper()
		if task.Status != domain.TaskDraft {
			return
		}
		stamp := now.Format(time.RFC3339Nano)
		if err := database.UpdateTaskStatus(ctx, task.ID, domain.TaskDraft, domain.TaskPreparing, stamp, ""); err != nil {
			t.Fatal(err)
		}
		if err := database.UpdateTaskStatus(ctx, task.ID, domain.TaskPreparing, domain.TaskActive, stamp, ""); err != nil {
			t.Fatal(err)
		}
	}
	base := createHardwareAPITask(t, database)
	activate(base)
	pet := createPetTaskInStore(t, database, base)
	activate(pet)
	snapshot, err := database.RuntimeSnapshot(ctx, base.RuntimeConfigSnapshotID)
	if err != nil {
		t.Fatal(err)
	}

	plugin := domain.ChannelPlugin{ID: "pet-route-plugin", ProviderKey: "feishu", DisplayName: "飞书", ManifestVersion: 1, PackageVersion: "1", ProtocolMin: 1, ProtocolMax: 1, InstallState: "installed", Enabled: true, Revision: 1, DiscoveredAt: now, UpdatedAt: now}
	if err := database.UpsertChannelPlugin(ctx, plugin); err != nil {
		t.Fatal(err)
	}
	hostProject := domain.Project{ID: "pet-route-host-project", Name: "Channel", ProjectType: "channel", DefaultWorkspaceID: "pet-route-host-workspace", KnowledgePolicy: "enabled", CreatedAt: now, UpdatedAt: now}
	hostWorkspace := domain.Workspace{ID: hostProject.DefaultWorkspaceID, ProjectID: hostProject.ID, Name: "Channel", Locality: "local", Transport: "native", RootPath: dataDir, Health: "ready", AgentAPIMode: "global", AgentAPIStatus: "unknown", CreatedAt: now, UpdatedAt: now}
	instance := domain.ChannelInstance{ID: "pet-route-instance", PluginID: plugin.ID, OwnerID: owner.ID, RuntimeDeviceID: "local", Name: "团队飞书", Status: "ready", Revision: 1, HostProjectID: hostProject.ID, HostWorkspaceID: hostWorkspace.ID, Config: map[string]any{"operation_scope_mode": "all", "runtime_bot_open_id": "pet-route-bot",
		"channel_permission_ids": []string{domain.FeishuFullGroupPermission}}, CreatedAt: now, UpdatedAt: now}
	endpoint := domain.ChannelEndpoint{ID: "pet-route-endpoint", InstanceID: instance.ID, Kind: domain.ChannelEndpointGroupDigitalHuman, Enabled: true, Config: map[string]any{}, CreatedAt: now, UpdatedAt: now}
	if err := database.CreateChannelInstanceWithHost(ctx, hostProject, hostWorkspace, instance, []domain.ChannelEndpoint{endpoint}); err != nil {
		t.Fatal(err)
	}
	// The owner's own channel identity, which receives permission cards.
	if _, err := database.BindChannelOwnerIdentity(ctx, domain.ChannelIdentityLink{ID: "pet-route-owner", InstanceID: instance.ID, OwnerID: owner.ID, ExternalUserID: "pet-route-owner-open", Role: "owner", Status: "active", LinkedAt: now}); err != nil {
		t.Fatal(err)
	}
	hostTask, err := appService.CreateTask(ctx, app.CreateTaskInput{ProjectID: hostProject.ID, WorkspaceID: hostWorkspace.ID, Title: "飞书群聊 · 宠物联调群", Request: "host", Isolation: "inplace", ModelID: snapshot.ModelID, Filesystem: "read-only", Approval: "never", CollaborationMode: "single", MaxAgents: 1, KnowledgePolicy: "enabled", AllowSystemProject: true})
	if err != nil {
		t.Fatal(err)
	}
	conversation := domain.ChannelConversation{ID: "pet-route-conversation", InstanceID: instance.ID, EndpointID: endpoint.ID, ScopeKeyVersion: 2, ScopeKey: "pet-scope", ExternalChatID: "oc_pet_provider_chat", DisplayName: "宠物联调群", HostTaskID: hostTask.ID, Status: "active", CreatedAt: now, UpdatedAt: now}
	if err := database.CreateChannelConversation(ctx, conversation, domain.ChannelSession{ID: "pet-route-session", ConversationID: conversation.ID, Generation: 1, Mode: "group_qa", Status: "active", StartedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := database.EnsureConversationHostSubscription(ctx, instance.ID, conversation.ID, hostTask.ID, now); err != nil {
		t.Fatal(err)
	}
	receptionURL := server.URL + "/api/v1/channel-instances/" + instance.ID + "/conversations/groups/" + conversation.ExternalChatID + "/reception"
	response := requestJSON(t, client, http.MethodPut, receptionURL, map[string]any{"receive_all_messages": true}, csrf)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("owner full reception status=%d body=%s", response.StatusCode, readBody(t, response))
	}
	var updated struct{ Group domain.FeishuGroup }
	decodeResponse(t, response, &updated)
	if !updated.Group.ReceiveAllMessages || updated.Group.UpdatedBy != owner.ID || updated.Group.UpdatedAt == "" {
		t.Fatalf("owner full reception audit = %#v", updated.Group)
	}
	// Owner Web: route the group to task_pet and choose its contact.
	response = requestJSON(t, client, http.MethodPost, server.URL+"/api/v1/tasks/"+pet.ID+"/channel-routes", map[string]any{"conversation_id": conversation.ID}, csrf)
	if response.StatusCode != http.StatusCreated {
		t.Fatalf("owner route to task_pet status=%d body=%s", response.StatusCode, readBody(t, response))
	}
	response.Body.Close()
	participant, err := database.UpsertChannelParticipant(ctx, domain.ChannelIdentityLink{ID: "pet-route-participant", InstanceID: instance.ID, ExternalUserID: "provider-user-li", Role: "participant", DisplayName: "李四", Status: "active", LinkedAt: now})
	if err != nil {
		t.Fatal(err)
	}
	if err := database.UpsertChannelConversationMember(ctx, conversation.ID, participant.ID, false, now); err != nil {
		t.Fatal(err)
	}
	contactSelection := []map[string]any{{"identity_link_id": participant.ID, "collaboration_role": "测试"}}
	extraMentionIDs := []string{}
	expectedMentions := []string{participant.ExternalUserID}
	for index := range 6 {
		member, err := database.UpsertChannelParticipant(ctx, domain.ChannelIdentityLink{
			ID: fmt.Sprintf("extra-member-%d", index), InstanceID: instance.ID,
			ExternalUserID: fmt.Sprintf("extra-provider-member-%d", index), Role: "participant",
			DisplayName: fmt.Sprintf("Member %d", index), Status: "active", LinkedAt: now,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := database.UpsertChannelConversationMember(ctx, conversation.ID, member.ID, false, now); err != nil {
			t.Fatal(err)
		}
		contactSelection = append(contactSelection, map[string]any{"identity_link_id": member.ID, "collaboration_role": "联调"})
		extraMentionIDs = append(extraMentionIDs, member.ID)
		expectedMentions = append(expectedMentions, member.ExternalUserID)
	}
	response = requestJSON(t, client, http.MethodPut, server.URL+"/api/v1/tasks/"+pet.ID+"/channel-contacts", map[string]any{"contacts": contactSelection}, csrf)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("owner contacts for task_pet status=%d body=%s", response.StatusCode, readBody(t, response))
	}
	response.Body.Close()

	// Channel runtime: explicit mentions start a previously unparticipated topic.
	runCtx, stop := context.WithCancel(ctx)
	channelService.Start(runCtx)
	defer func() {
		stop()
		close(executor.release)
		shutdownCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if err := appService.Shutdown(shutdownCtx); err != nil {
			t.Errorf("waiting for channel Turns to stop: %v", err)
		}
	}()
	receive := func(eventID, messageID, content string) domain.ChannelInboxReceipt {
		t.Helper()
		receipt, duplicate, err := channelService.ReceiveInbound(ctx, channel.RuntimeClaims{
			InstanceID: instance.ID, Scopes: map[string]bool{"channel.inbound.write": true},
		}, domain.ChannelInboundEnvelope{
			SchemaVersion: 1, InstanceID: instance.ID, ExternalEventID: eventID, EventType: "message", OccurredAt: now,
			ChatType: "group", ExternalChatID: conversation.ExternalChatID, ExternalSenderID: "provider-user-li",
			ExternalMessageID: messageID, Content: content, SenderDisplayName: "李四", SenderType: "user",
			ThreadID: "omt_pet", RootID: "om_pet_root", MentionedBot: true,
		})
		if err != nil || duplicate {
			t.Fatalf("inbound receipt=%#v duplicate=%v err=%v", receipt, duplicate, err)
		}
		return receipt
	}
	waitForTurn := func(receiptID string) domain.Turn {
		t.Helper()
		select {
		case request := <-executor.started:
			if request.Task.ID != pet.ID {
				t.Fatalf("routed message started a Turn for %s, want task_pet", request.Task.ID)
			}
			if !slices.Contains(request.AllowedTools, "mcp__aha2_channel__channel_revoke_topic_wake") {
				t.Fatalf("the bound topic Turn did not receive the revoke tool: %v", request.AllowedTools)
			}
			return request.Turn
		case <-time.After(15 * time.Second):
			stored, _ := database.ChannelInboxReceipt(ctx, instance.ID, receiptID)
			turns, _ := database.ListTurns(ctx, pet.ID)
			for _, turn := range turns {
				t.Logf("Turn %d: %s (%s)", turn.Sequence, turn.Status, turn.Error)
			}
			t.Fatalf("routed message did not start a task_pet Turn: receipt state=%s outcome=%s", stored.State, stored.Outcome)
			return domain.Turn{}
		}
	}
	priorReceipt := receive("pet-route-prior-event", "pet-route-prior-message", "Earlier group request")
	priorTurn := waitForTurn(priorReceipt.ID)
	executor.release <- struct{}{}
	waitForTaskStatus(t, database, pet.ID, domain.TaskWaitingUser)
	receipt := receive("pet-route-event-1", "pet-route-message-1", "帮忙看下日志")
	turn := waitForTurn(receipt.ID)
	token, err := capabilities.Issue(pet.ID, "main", turn.ID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	url := server.URL + "/api/v1/agent/channel/mcp"
	status, names, _ := coreMCPToolsList(t, url, token)
	if status != http.StatusOK || strings.Join(names, ",") != "channel_reply,channel_request_permission,channel_reply_decision,channel_contacts,channel_revoke_topic_wake" {
		t.Fatalf("pet channel tools status=%d names=%v", status, names)
	}
	t.Logf("evidence tools/list status=%d names=%v (task=%s turn=%s receipt=%s)", status, names, pet.ID, turn.ID, receipt.ID)
	deliveries := func() []domain.ChannelDelivery {
		t.Helper()
		items, err := database.ChannelDeliveries(ctx, instance.ID, 100)
		if err != nil {
			t.Fatal(err)
		}
		return items
	}
	carrying := func(marker string) []domain.ChannelDelivery {
		var found []domain.ChannelDelivery
		for _, item := range deliveries() {
			payload, _ := json.Marshal(item.SemanticPayload)
			if strings.Contains(string(payload), marker) {
				found = append(found, item)
			}
		}
		return found
	}

	if !t.Run("rejects_receipt_from_another_Turn_in_the_same_Task", func(t *testing.T) {
		if priorTurn.ID == turn.ID || priorTurn.TaskID != turn.TaskID {
			t.Fatalf("expected two distinct Turns in the same Task, got %s and %s", priorTurn.ID, turn.ID)
		}
		priorContext, err := database.ChannelContextForReceipt(ctx, pet.ID, priorTurn.ID, priorReceipt.ID)
		if err != nil || priorContext["inbound_receipt_id"] != priorReceipt.ID {
			t.Fatalf("the previous Turn never owned the receipt: context=%v, err=%v", priorContext, err)
		}
		if borrowedContext, err := database.ChannelContextForReceipt(ctx, pet.ID, turn.ID, priorReceipt.ID); borrowedContext != nil || !errors.Is(err, sql.ErrNoRows) {
			t.Errorf("current Turn can read the previous Turn's receipt: context=%v, err=%v", borrowedContext, err)
		}

		const replyText = "REPLY-USING-PREVIOUS-TURN-RECEIPT"
		reply := coreMCPCallTool(t, url, token, "channel_reply", map[string]any{
			"message": replyText, "inbound_receipt_id": priorReceipt.ID,
		})
		if !refused(reply) || len(carrying(replyText)) != 0 {
			t.Errorf("reply using the previous Turn's receipt was not refused: %#v", reply)
		}
		permission := coreMCPCallTool(t, url, token, "channel_request_permission", map[string]any{
			"action": "读取固件日志", "reason": "Earlier group request", "inbound_receipt_id": priorReceipt.ID,
		})
		if !refused(permission) || !strings.Contains(permission.Text, "no channel context") {
			t.Errorf("permission request using the previous Turn's receipt was not refused: %#v", permission)
		}
		requests, err := database.ListTaskPermissionRequests(ctx, pet.ID, 10)
		if err != nil || len(requests) != 0 {
			t.Errorf("attempt using the previous Turn's receipt left permission requests: %v, err=%v", requests, err)
		}
	}) {
		return
	}

	// channel_contacts: the owner-chosen contact, never the provider identity.
	contacts := coreMCPCallTool(t, url, token, "channel_contacts", map[string]any{})
	if contacts.IsError || !strings.Contains(contacts.Text, "李四") || !strings.Contains(contacts.Text, participant.ID) || strings.Contains(contacts.Text, "provider-user-li") {
		t.Fatalf("contacts=%#v", contacts)
	}
	t.Logf("evidence channel_contacts status=%d isError=%v text=%s", contacts.Status, contacts.IsError, contacts.Text)

	// A second sender can join this running Turn through the live inbox.
	liveReceipt, duplicate, err := channelService.ReceiveInbound(ctx, channel.RuntimeClaims{
		InstanceID: instance.ID, Scopes: map[string]bool{"channel.inbound.write": true},
	}, domain.ChannelInboundEnvelope{
		SchemaVersion: 1, InstanceID: instance.ID, ExternalEventID: "pet-route-live-event", EventType: "message",
		ChatType: "group", ExternalChatID: conversation.ExternalChatID, ExternalSenderID: "extra-provider-member-0",
		ExternalMessageID: "pet-route-live-message", Content: "请读取固件日志", SenderType: "user",
		ThreadID: "omt_pet", RootID: "om_pet_root", MentionedBot: true,
	})
	if err != nil || duplicate {
		t.Fatalf("live receipt: %v, duplicate=%v", err, duplicate)
	}
	claimLive := func(t *testing.T, receiptID string) domain.LiveInboxMessage {
		t.Helper()
		wait := agentRequest(t, server.URL+"/api/v1/agent/turn/inbox/wait", http.MethodPost, token, map[string]any{
			"after_cursor": 0, "timeout_seconds": 3,
		})
		var batch struct {
			Messages []domain.LiveInboxMessage `json:"messages"`
		}
		decodeErr := json.NewDecoder(wait.Body).Decode(&batch)
		wait.Body.Close()
		if wait.StatusCode != http.StatusOK || decodeErr != nil || len(batch.Messages) != 1 ||
			batch.Messages[0].Payload["channel_receipt_id"] != receiptID {
			t.Fatalf("live inbox for receipt %s: status=%d messages=%v err=%v", receiptID, wait.StatusCode, batch.Messages, decodeErr)
		}
		return batch.Messages[0]
	}
	live := claimLive(t, liveReceipt.ID)
	if live.Source.Authority != "task_channel_participant" || live.Payload["channel_receipt_id"] != liveReceipt.ID {
		t.Fatalf("live inbox lost sender authority or its receipt: %v", live)
	}

	// channel_request_permission: a pending request plus an owner card; the
	// pet cannot approve it, the decision stays with the owner.
	permission := coreMCPCallTool(t, url, token, "channel_request_permission", map[string]any{"action": "读取固件日志", "scope": "本群当前问题", "reason": "PET-PERMISSION-REASON", "risk": "只读", "inbound_receipt_id": liveReceipt.ID})
	if permission.IsError || !strings.Contains(permission.Text, "Permission request") {
		t.Fatalf("permission=%#v", permission)
	}
	t.Logf("evidence channel_request_permission status=%d isError=%v text=%s", permission.Status, permission.IsError, permission.Text)
	requests, err := database.ListTaskPermissionRequests(ctx, pet.ID, 10)
	if err != nil || len(requests) != 1 || requests[0].Status != "pending" || requests[0].InboundReceiptID != liveReceipt.ID || requests[0].ApplicantIdentityLinkID != extraMentionIDs[0] {
		t.Fatalf("permission requests=%#v err=%v", requests, err)
	}
	t.Logf("evidence permission request id=%s status=%s receipt=%s", requests[0].ID, requests[0].Status, requests[0].InboundReceiptID)

	silentReceipt := receive("pet-route-silent-event", "pet-route-silent-message", "不用回复这一条")
	claimLive(t, silentReceipt.ID)
	closeReceipt := func(receiptID string) coreMCPToolCall {
		args := map[string]any{"reason": "已在群里说明"}
		if receiptID != "" {
			args["inbound_receipt_id"] = receiptID
		}
		return coreMCPCallTool(t, url, token, "channel_reply_decision", args)
	}
	if decision := closeReceipt(silentReceipt.ID); decision.IsError {
		t.Fatalf("closing the silent receipt failed: %#v", decision)
	}
	if reply := coreMCPCallTool(t, url, token, "channel_reply", map[string]any{
		"message": "CLOSED-RECEIPT-REPLY", "inbound_receipt_id": silentReceipt.ID,
	}); !reply.IsError || len(carrying("CLOSED-RECEIPT-REPLY")) != 0 {
		t.Fatalf("closed receipt accepted a reply: %#v", reply)
	}

	// channel_reply: queued once for this receipt; a retry is idempotent and
	// says the reply was already given.
	for attempt, want := range []string{"Reply queued", "already given"} {
		reply := coreMCPCallTool(t, url, token, "channel_reply", map[string]any{"message": "PET-CHANNEL-REPLY"})
		if reply.IsError || !strings.Contains(reply.Text, want) {
			t.Fatalf("reply attempt %d=%#v", attempt, reply)
		}
		t.Logf("evidence channel_reply attempt=%d status=%d isError=%v text=%s", attempt, reply.Status, reply.IsError, reply.Text)
	}
	replies := carrying("PET-CHANNEL-REPLY")
	if len(replies) != 1 || replies[0].ConversationID != conversation.ID || replies[0].ProviderMessageID != "" || replies[0].Attempts != 0 {
		t.Fatalf("queued replies=%#v", replies)
	}
	t.Logf("evidence reply delivery id=%s state=%s attempts=%d provider_message_id=%q (one row after two calls)", replies[0].ID, replies[0].State, replies[0].Attempts, replies[0].ProviderMessageID)
	target, err := database.ChannelDeliveryTarget(ctx, conversation.ID, replies[0].SourceEventSequence)
	if err != nil || target["thread_id"] != "omt_pet" || target["root_id"] != "om_pet_root" ||
		target["reply_message_id"] != "pet-route-message-1" || target["mention_user_ids"] != `["provider-user-li"]` {
		t.Fatalf("automatic topic reply target=%v err=%v", target, err)
	}
	wide := coreMCPCallTool(t, url, token, "channel_reply", map[string]any{
		"message": "MANY-MENTIONS", "mention_identity_link_ids": extraMentionIDs,
	})
	if wide.IsError {
		t.Fatalf("six valid additional mentions: %v", wide)
	}
	mentionReplies := carrying("MANY-MENTIONS")
	if len(mentionReplies) != 1 {
		t.Fatalf("explicit mention reply count=%d", len(mentionReplies))
	}
	fullTarget, err := database.ChannelDeliveryTarget(ctx, conversation.ID, mentionReplies[0].SourceEventSequence)
	want, _ := json.Marshal(expectedMentions)
	if err != nil || fullTarget["mention_user_ids"] != string(want) {
		t.Fatalf("explicit mention target=%v want=%s err=%v", fullTarget, want, err)
	}

	liveReply := coreMCPCallTool(t, url, token, "channel_reply", map[string]any{
		"message": "PET-LIVE-REPLY\nContent beyond the preview", "inbound_receipt_id": liveReceipt.ID,
	})
	liveReplies := carrying("PET-LIVE-REPLY")
	if liveReply.IsError || len(liveReplies) != 1 {
		t.Fatalf("live receipt reply=%#v, deliveries=%v", liveReply, liveReplies)
	}
	liveTarget, err := database.ChannelDeliveryTarget(ctx, conversation.ID, liveReplies[0].SourceEventSequence)
	if err != nil || liveTarget["thread_id"] != "omt_pet" || liveTarget["reply_message_id"] != "pet-route-live-message" ||
		liveTarget["mention_user_ids"] != `["extra-provider-member-0"]` {
		t.Fatalf("reply used the wrong live message target: %v err=%v", liveTarget, err)
	}

	currentConversation, err := database.ChannelConversation(ctx, conversation.ID)
	if err != nil {
		t.Fatal(err)
	}
	detail, err := appService.PetTaskDetail(ctx, pet.ID)
	if err != nil || !slices.ContainsFunc(detail.RecentChannelDeliveries, func(item store.TaskChannelDeliveryBrief) bool {
		return item.Preview == "PET-LIVE-REPLY" && item.State == "pending" &&
			item.Target == currentConversation.DisplayName && item.Channel == instance.Name && item.CreatedAt != ""
	}) {
		t.Fatalf("Task detail lost its delivery or first-line preview: %v, %v", detail.RecentChannelDeliveries, err)
	}
	otherDetail, err := appService.PetTaskDetail(ctx, base.ID)
	if err != nil || len(otherDetail.RecentChannelDeliveries) != 0 {
		t.Fatalf("another Task's detail leaked deliveries: %v, %v", otherDetail.RecentChannelDeliveries, err)
	}

	// Boundary: another Task's Turn cannot borrow task_pet's receipt.
	otherTurn := createCoreTurn(t, database, base, "main", "batch-pet-route-other")
	otherToken, err := capabilities.Issue(base.ID, "main", otherTurn.ID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	borrowed := coreMCPCallTool(t, url, otherToken, "channel_reply", map[string]any{"message": "BORROWED-REPLY", "inbound_receipt_id": receipt.ID})
	if !refused(borrowed) || len(carrying("BORROWED-REPLY")) != 0 {
		t.Fatalf("borrowed receipt reply=%#v", borrowed)
	}
	t.Logf("evidence borrowed-receipt channel_reply from %s status=%d isError=%v text=%s", base.ID, borrowed.Status, borrowed.IsError, borrowed.Text)
	refusedDecision := coreMCPCallTool(t, url, otherToken, "channel_reply_decision", map[string]any{"reason": "x", "inbound_receipt_id": receipt.ID})
	if !refused(refusedDecision) {
		t.Fatalf("borrowed receipt decision=%#v", refusedDecision)
	}
	t.Logf("evidence borrowed-receipt channel_reply_decision status=%d isError=%v text=%s", refusedDecision.Status, refusedDecision.IsError, refusedDecision.Text)
	refusedPermission := coreMCPCallTool(t, url, token, "channel_request_permission", map[string]any{
		"action": "读取固件日志", "reason": "foreign receipt", "inbound_receipt_id": "unrelated-receipt",
	})
	if !refused(refusedPermission) || !strings.Contains(refusedPermission.Text, "no channel context") {
		t.Fatalf("permission request accepted an unrelated receipt: %#v", refusedPermission)
	}

	for _, item := range deliveries() {
		if item.ProviderMessageID != "" || item.Attempts != 0 {
			t.Fatalf("a delivery left the process: %#v", item)
		}
		t.Logf("evidence delivery id=%s state=%s attempts=%d provider_message_id=%q", item.ID, item.State, item.Attempts, item.ProviderMessageID)
	}

	t.Run("topic_wake_modes_and_revocation", func(t *testing.T) {
		deliveryTime := time.Now().UTC().Add(time.Minute)
		for range len(deliveries()) {
			leased, err := database.ClaimChannelDeliveries(ctx, instance.ID, 20, deliveryTime, time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			for _, item := range leased {
				if err := database.AckChannelDelivery(ctx, instance.ID, item.ID, item.LeaseID, "om_"+item.ID, "", nil, deliveryTime); err != nil {
					t.Fatal(err)
				}
			}
		}
		externalChat := conversation.ExternalChatID
		const topic = "omt_pet"
		topicModeURL := strings.TrimSuffix(receptionURL, "/reception") + "/topic-wake"
		revocationURL := server.URL + "/api/v1/agent/channel/topic-wake/revoke"
		groupListURL := server.URL + "/api/v1/channel-instances/" + instance.ID + "/conversations"
		setMode := func(mode string) {
			t.Helper()
			response := requestJSON(t, client, http.MethodPut, topicModeURL, map[string]string{"topic_wake_mode": mode}, csrf)
			if response.StatusCode != http.StatusOK {
				t.Fatalf("set mode %s: status=%d body=%s", mode, response.StatusCode, readBody(t, response))
			}
			var updated struct{ Group domain.FeishuGroup }
			decodeResponse(t, response, &updated)
			if updated.Group.TopicWakeMode != mode || !updated.Group.ReceiveAllMessages {
				t.Fatalf("mode didn't save independently of reception: %+v", updated.Group)
			}
			response = requestJSON(t, client, http.MethodGet, groupListURL, nil, csrf)
			var list struct {
				Conversations []domain.ChannelConversationSummary
			}
			decodeResponse(t, response, &list)
			if len(list.Conversations) != 1 || list.Conversations[0].Group == nil || list.Conversations[0].Group.TopicWakeMode != mode {
				t.Fatalf("group list didn't return saved mode %s: %+v", mode, list.Conversations)
			}
		}
		send := func(chat, thread, eventID, messageID, senderType string, mentioned bool, wantState string, wantDuplicate bool) domain.ChannelInboxReceipt {
			t.Helper()
			item, duplicate, err := channelService.ReceiveInbound(ctx, channel.RuntimeClaims{
				InstanceID: instance.ID, Scopes: map[string]bool{"channel.inbound.write": true},
			}, domain.ChannelInboundEnvelope{
				SchemaVersion: 1, InstanceID: instance.ID, ExternalEventID: eventID, EventType: "message",
				ChatType: "group", ExternalChatID: chat, ExternalSenderID: "topic-" + senderType,
				ExternalMessageID: messageID, Content: eventID, SenderType: senderType,
				ThreadID: thread, MentionedBot: mentioned,
			})
			if err != nil || duplicate != wantDuplicate || (!duplicate && item.State != wantState) {
				t.Fatalf("%s: state=%q duplicate=%v err=%v, want state=%q duplicate=%v", eventID, item.State, duplicate, err, wantState, wantDuplicate)
			}
			return item
		}
		revoke := func(chat, thread, receiptID string) map[string]any {
			return map[string]any{"chat_id": chat, "thread_id": thread, "inbound_receipt_id": receiptID, "reason": "验证完成"}
		}
		for _, invalid := range []map[string]any{
			revoke("oc_other_group", topic, ""), revoke(externalChat, "omt_other", ""),
			revoke(externalChat, topic, priorReceipt.ID),
		} {
			if result := coreMCPCallTool(t, url, token, "channel_revoke_topic_wake", invalid); !refused(result) {
				t.Fatalf("out-of-scope revoke accepted: %#v", result)
			}
		}
		response := agentRequest(t, revocationURL, http.MethodPost, otherToken, revoke(externalChat, topic, receipt.ID))
		if response.StatusCode != http.StatusForbidden {
			t.Fatalf("unrelated Task revoked the topic: %d", response.StatusCode)
		}
		response.Body.Close()

		setMode(domain.FeishuTopicWakeMention)
		send(externalChat, topic, "mention-mode-plain", "om_mention_mode_plain", "user", false, "listening", false)
		implicitRevoke := map[string]any{"chat_id": externalChat, "thread_id": topic, "reason": "验证完成"}
		for range 2 {
			if result := coreMCPCallTool(t, url, token, "channel_revoke_topic_wake", implicitRevoke); result.IsError {
				t.Fatalf("MCP revoke: %#v", result)
			}
		}
		humanRestore := send(externalChat, topic, "human-restore", "om_human_restore", "user", true, "received", false)
		claimLive(t, humanRestore.ID)
		setMode(domain.FeishuTopicWakeFull)
		send(externalChat, topic, "human-restored", "om_human_restored", "user", false, "received", false)
		send(externalChat, "omt_other", "other-thread", "om_other_thread", "user", false, "listening", false)

		if result := coreMCPCallTool(t, url, token, "channel_revoke_topic_wake", implicitRevoke); result.IsError {
			t.Fatalf("MCP revoke after restoration in the same Turn: %#v", result)
		}
		send(externalChat, topic, "revoked-again", "om_revoked_again", "user", false, "listening", false)
		response = agentRequest(t, revocationURL, http.MethodPost, token, revoke(externalChat, topic, humanRestore.ID))
		if response.StatusCode != http.StatusOK {
			t.Fatalf("Agent API retry of active revocation: status=%d body=%s", response.StatusCode, readBody(t, response))
		}
		response.Body.Close()
		send(externalChat, topic, "replayed-old-mention", "om_human_restore", "user", true, "", true)
		send(externalChat, topic, "still-revoked", "om_still_revoked", "user", false, "listening", false)
		send(externalChat, topic, "bot-restore", "om_bot_restore", "app", true, "received", false)
		if result := coreMCPCallTool(t, url, token, "channel_revoke_topic_wake", implicitRevoke); !refused(result) || !strings.Contains(result.Text, "newer receipt") {
			t.Fatalf("MCP revoke with no newer delivered receipt: %#v", result)
		}
		response = agentRequest(t, revocationURL, http.MethodPost, token, revoke(externalChat, topic, humanRestore.ID))
		body := readBody(t, response)
		if response.StatusCode != http.StatusConflict || !strings.Contains(body, "feishu_topic_wake_restored") {
			t.Fatalf("retry after restoration: status=%d body=%s", response.StatusCode, body)
		}
		send(externalChat, topic, "bot-restored", "om_bot_restored", "user", false, "received", false)

		raw, err := sql.Open("sqlite", filepath.Join(dataDir, "aha2.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer raw.Close()
		var records, restored int
		if err := raw.QueryRowContext(ctx, `
			SELECT COUNT(*),COUNT(NULLIF(restored_at,''))
			FROM channel_feishu_topic_revocations
			WHERE instance_id=? AND chat_id=? AND thread_id=? AND task_id=? AND agent_id='main' AND turn_id=?
			  AND receipt_id IN (?,?)
			  AND reason='验证完成' AND revoked_at<>'' AND restored_by IN ('topic-user','topic-app')
		`, instance.ID, externalChat, topic, pet.ID, turn.ID, silentReceipt.ID, humanRestore.ID).Scan(&records, &restored); err != nil || records != 2 || restored != 2 {
			t.Fatalf("revocation audit: records=%d restored=%d err=%v", records, restored, err)
		}

		// The same topic ID in a different, unbound group starts cold.
		unboundHost, err := appService.CreateTask(ctx, app.CreateTaskInput{
			ProjectID: hostProject.ID, WorkspaceID: hostWorkspace.ID, Title: "飞书群聊 · 未绑定测试群",
			Request: "host", Isolation: "inplace", ModelID: snapshot.ModelID, Filesystem: "read-only",
			Approval: "never", CollaborationMode: "single", AllowSystemProject: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		activate(unboundHost)
		other := conversation
		other.ID, other.ScopeKey, other.ExternalChatID = "unbound-topic-conversation", "unbound-topic-scope", "oc_other_group"
		other.HostTaskID = unboundHost.ID
		if err := database.CreateChannelConversation(ctx, other, domain.ChannelSession{
			ID: "unbound-topic-session", ConversationID: other.ID, Generation: 1, Mode: "group_qa", Status: "active", StartedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
		if _, _, err := database.SetFeishuGroupReception(ctx, instance.ID, owner.ID, other.ExternalChatID, true, now); err != nil {
			t.Fatal(err)
		}
		send(other.ExternalChatID, topic, "other-group-plain", "om_other_group_plain", "user", false, "listening", false)
		send(other.ExternalChatID, topic, "other-group-mention", "om_other_group_mention", "user", true, "received", false)
		var hostTurn domain.Turn
		select {
		case request := <-executor.started:
			if request.Task.ID != unboundHost.ID || !slices.Contains(request.AllowedTools, "mcp__aha2_channel__channel_revoke_topic_wake") ||
				slices.Contains(request.AllowedTools, "mcp__aha2_channel__channel_reply") {
				t.Fatalf("unbound group host tool scope: task=%s tools=%v", request.Task.ID, request.AllowedTools)
			}
			hostTurn = request.Turn
		case <-time.After(15 * time.Second):
			t.Fatal("unbound topic mention did not start a host Turn")
		}
		hostToken, err := capabilities.Issue(unboundHost.ID, "main", hostTurn.ID, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		status, names, _ := coreMCPToolsList(t, url, hostToken)
		if status != http.StatusOK || strings.Join(names, ",") != "channel_revoke_topic_wake" {
			t.Fatalf("unbound host discovery status=%d names=%v", status, names)
		}
		if result := coreMCPCallTool(t, url, hostToken, "channel_revoke_topic_wake", revoke(other.ExternalChatID, topic, "")); result.IsError {
			t.Fatalf("unbound group host revoke: %#v", result)
		}
		if result := coreMCPCallTool(t, url, hostToken, "channel_revoke_topic_wake", revoke(externalChat, topic, receipt.ID)); !refused(result) {
			t.Fatalf("unbound host revoked another group's topic: %#v", result)
		}
		send(externalChat, topic, "original-group-unaffected", "om_original_unaffected", "user", false, "received", false)
	})

	// Record the end decision once the live receipt checks have finished.
	decision := closeReceipt("")
	if decision.IsError {
		t.Fatalf("decision=%#v", decision)
	}
	if reply := coreMCPCallTool(t, url, token, "channel_reply", map[string]any{
		"message": "DEFAULT-CLOSED-RECEIPT", "inbound_receipt_id": receipt.ID,
	}); !reply.IsError || len(carrying("DEFAULT-CLOSED-RECEIPT")) != 0 {
		t.Fatalf("omitted receipt did not close the default reply target: %#v", reply)
	}
	if decision := closeReceipt(liveReceipt.ID); decision.IsError {
		t.Fatalf("closing another receipt in the same topic failed: %#v", decision)
	}
}
