package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func TestAgentChannelReplyIsReceiptBoundAndIdempotent(t *testing.T) {
	ctx := context.Background()
	database, err := Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	task := createStoreTestTask(t, database)
	now := time.Now().UTC()
	message := domain.Message{
		ID: domain.NewID("message"), TaskID: task.ID, Role: "user", Sender: "owner",
		Content: "work", CreatedAt: now,
	}
	round := domain.TaskRound{
		ID: domain.NewID("round"), TaskID: task.ID, InputMessageID: message.ID,
		Status: domain.RoundRunning, CreatedAt: now, StartedAt: now,
	}
	turn := domain.Turn{
		ID: domain.NewID("turn"), TaskID: task.ID, RoundID: round.ID, AgentID: "main",
		InputMessageID: message.ID, Status: domain.TurnRunning,
		RuntimeConfigSnapshotID: task.RuntimeConfigSnapshotID,
		InboxBatchID:            domain.NewID("inbox_batch"), Attempt: 1, Required: true, QueuedAt: now,
	}
	if _, _, err := database.CreateMessageRoundAndTurn(ctx, message, round, turn); err != nil {
		t.Fatal(err)
	}

	plugin := domain.ChannelPlugin{
		ID: domain.NewID("plugin"), ProviderKey: "feishu", DisplayName: "Feishu",
		ManifestVersion: 1, PackageVersion: "1", ProtocolMin: 1, ProtocolMax: 1,
		InstallState: "installed", Enabled: true, Revision: 1, DiscoveredAt: now, UpdatedAt: now,
	}
	if err := database.UpsertChannelPlugin(ctx, plugin); err != nil {
		t.Fatal(err)
	}
	if err := database.CreateOwner(ctx, domain.Owner{
		ID: "reply-owner", Username: "reply-owner", PasswordHash: "hash", CreatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	hostProject := domain.Project{
		ID: domain.NewID("project"), Name: "Channel", ProjectType: "channel",
		DefaultWorkspaceID: domain.NewID("workspace"), KnowledgePolicy: "enabled", CreatedAt: now, UpdatedAt: now,
	}
	hostWorkspace := domain.Workspace{
		ID: hostProject.DefaultWorkspaceID, ProjectID: hostProject.ID, Name: "Channel",
		Locality: "local", Transport: "native", RootPath: t.TempDir(), Health: "ready",
		CreatedAt: now, UpdatedAt: now,
	}
	instance := domain.ChannelInstance{
		ID: domain.NewID("instance"), PluginID: plugin.ID, OwnerID: "reply-owner",
		RuntimeDeviceID: "local", Name: "Channel", Status: "ready", Revision: 1,
		HostProjectID: hostProject.ID, HostWorkspaceID: hostWorkspace.ID,
		Config: map[string]any{"operation_scope_mode": "all"}, CreatedAt: now, UpdatedAt: now,
	}
	endpoint := domain.ChannelEndpoint{
		ID: domain.NewID("endpoint"), InstanceID: instance.ID,
		Kind: domain.ChannelEndpointGroupDigitalHuman, Enabled: true, Config: map[string]any{},
		CreatedAt: now, UpdatedAt: now,
	}
	if err := database.CreateChannelInstanceWithHost(
		ctx, hostProject, hostWorkspace, instance, []domain.ChannelEndpoint{endpoint},
	); err != nil {
		t.Fatal(err)
	}
	hostTask := createStoreTestTask(t, database)
	conversation := domain.ChannelConversation{
		ID: domain.NewID("conversation"), InstanceID: instance.ID, EndpointID: endpoint.ID,
		ScopeKeyVersion: 2, ScopeKey: "reply-scope", ExternalChatID: "provider-chat",
		DisplayName: "Reply Group", HostTaskID: hostTask.ID, Status: "active",
		CreatedAt: now, UpdatedAt: now,
	}
	if err := database.CreateChannelConversation(ctx, conversation, domain.ChannelSession{
		ID: domain.NewID("session"), ConversationID: conversation.ID, Generation: 1,
		Mode: "group_qa", Status: "active", StartedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	firstRoute, err := database.ActivateOwnerChannelTaskRoute(
		ctx, instance.ID, conversation.ID, task.ID, now,
	)
	if err != nil {
		t.Fatal(err)
	}
	actor, err := database.UpsertChannelParticipant(ctx, domain.ChannelIdentityLink{
		ID: "reply-actor", InstanceID: instance.ID, ExternalUserID: "provider-user-reply",
		Role: "participant", DisplayName: "小红", Status: "active", LinkedAt: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := database.UpsertChannelConversationMember(ctx, conversation.ID, actor.ID, false, now); err != nil {
		t.Fatal(err)
	}
	receiptID := domain.NewID("channel_inbox")
	normalized, _ := json.Marshal(map[string]any{
		"external_message_id": "provider-message-reply",
		"mentioned_bot":       false, "thread_id": "omt_human", "root_id": "om_root",
	})
	channelContext := map[string]any{
		"schema": "aha.channel-context/v1", "provider": "feishu", "instance_id": instance.ID,
		"conversation_id": conversation.ID, "endpoint": endpoint.Kind,
		"chat_display_name": conversation.DisplayName, "inbound_receipt_id": receiptID, "thread_id": "omt_human",
		// Inbound processing records the binding the message arrived under.
		"route": map[string]any{"mode": "task_route", "target_task_id": task.ID, "route_id": firstRoute.ID},
		"actor": map[string]any{
			"identity_link_id": actor.ID, "display_name": actor.DisplayName,
			"role": actor.Role, "is_bot": false,
		},
	}
	if _, err := database.db.ExecContext(ctx, `
		INSERT INTO channel_inbox_dedup(
			id,instance_id,external_event_id,event_type,payload_digest,normalized_payload_json,
			state,lease_id,lease_until,conversation_id,aha_message_id,outcome,
			occurred_at,received_at,processed_at
		) VALUES(?,?,?,?,?,?, 'processed','','',?,'','delivered_to_task',?,?,?)`,
		receiptID, instance.ID, "reply-event", "message", "digest", string(normalized),
		conversation.ID, timeString(now), timeString(now), timeString(now),
	); err != nil {
		t.Fatal(err)
	}
	payload := map[string]any{"channel_receipt_id": receiptID, "channel_context": channelContext}
	payloadJSON := encodeJSON(payload)
	if _, err := database.db.ExecContext(ctx, `
		INSERT INTO conversation_items(
			id,task_id,round_id,turn_id,agent_id,stream_agent_id,from_agent_id,to_agent_id,
			route_kind,category,kind,summary,payload_json,created_at
		) VALUES(?,?,?,?, 'owner','main','owner','main','owner_message','chat','user_message',?,?,?)`,
		domain.NewID("conversation"), task.ID, round.ID, turn.ID,
		"你好", payloadJSON, timeString(now),
	); err != nil {
		t.Fatal(err)
	}
	if _, err := database.db.ExecContext(ctx, `
		INSERT INTO agent_inbox(
			id,task_id,round_id,target_agent_id,source_agent_id,source_kind,source_turn_id,
			message_id,content,payload_json,status,batch_id,created_at,claimed_at,processed_at,
			delivered_turn_id,delivered_at
		) VALUES(?,?,?, 'main','owner','owner_message','','',?,?, 'delivered_in_turn','',?,?,?,?,?)`,
		domain.NewID("inbox"), task.ID, round.ID, "你好", payloadJSON,
		timeString(now), timeString(now), "", turn.ID, timeString(now),
	); err != nil {
		t.Fatal(err)
	}

	delivery, itemID, created, err := database.EnqueueAgentChannelReply(
		ctx, task.ID, turn.ID, "reply-request-1", receiptID, "早上好", nil, now,
	)
	if err != nil || !created || delivery.ID == "" || itemID == "" {
		t.Fatalf("reply delivery=%#v item=%q created=%v err=%v", delivery, itemID, created, err)
	}
	retry, retryItemID, retryCreated, err := database.EnqueueAgentChannelReply(
		ctx, task.ID, turn.ID, "reply-request-1", receiptID, "早上好", nil, now,
	)
	if err != nil || retryCreated || retry.ID != delivery.ID || retryItemID != itemID {
		t.Fatalf("reply retry=%#v item=%q created=%v err=%v", retry, retryItemID, retryCreated, err)
	}
	var cardRouteKind, cardKind, cardSummary, cardPayloadJSON string
	if err := database.db.QueryRowContext(ctx,
		`SELECT route_kind,kind,summary,payload_json FROM conversation_items WHERE id=?`, itemID,
	).Scan(&cardRouteKind, &cardKind, &cardSummary, &cardPayloadJSON); err != nil {
		t.Fatal(err)
	}
	cardPayload := decodeJSON(cardPayloadJSON, map[string]any{})
	if cardRouteKind != "channel_route" || cardKind != "agent_channel_route" ||
		cardSummary != "AHA 已回复渠道消息：早上好" ||
		cardPayload["status_card"] != true || cardPayload["message_status"] != "replied" ||
		cardPayload["message"] != "早上好" || cardPayload["reply_message"] != "早上好" ||
		cardPayload["inbound_message"] != "你好" {
		t.Fatalf("reply card route=%q kind=%q summary=%q payload=%#v", cardRouteKind, cardKind, cardSummary, cardPayload)
	}
	statuses, err := database.ReconcileChannelMessageStatuses(
		ctx, task.ID, turn.ID, receiptID, "replied", "", "", now.Add(time.Second),
	)
	if err != nil || len(statuses) != 1 || statuses[0].ID != itemID {
		t.Fatalf("merged reply statuses=%#v err=%v", statuses, err)
	}
	var receiptCardCount int
	if err := database.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM conversation_items
		WHERE task_id=? AND json_extract(payload_json,'$.inbound_receipt_id')=?`,
		task.ID, receiptID,
	).Scan(&receiptCardCount); err != nil || receiptCardCount != 1 {
		t.Fatalf("receipt card count=%d err=%v", receiptCardCount, err)
	}
	target, err := database.ChannelDeliveryTarget(ctx, conversation.ID, delivery.SourceEventSequence)
	if err != nil || target["reply_message_id"] != "provider-message-reply" ||
		target["mention_user_ids"] != `["provider-user-reply"]` ||
		target["thread_id"] != "omt_human" || target["root_id"] != "om_root" {
		t.Fatalf("reply target=%#v err=%v", target, err)
	}

	// The Owner is also a member of their group. A reply to the Owner's own
	// group message must mention them, otherwise the answer is posted without a
	// notification even though the identity link is active.
	ownerIdentity, err := database.BindChannelOwnerIdentity(ctx, domain.ChannelIdentityLink{
		ID: "reply-owner-identity", InstanceID: instance.ID, OwnerID: "reply-owner",
		ExternalUserID: "provider-user-owner", Role: "owner", DisplayName: "负责人",
		Status: "active", LinkedAt: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := database.UpsertChannelConversationMember(ctx, conversation.ID, ownerIdentity.ID, false, now); err != nil {
		t.Fatal(err)
	}
	ownerReceiptID := domain.NewID("channel_inbox")
	ownerNormalized, _ := json.Marshal(map[string]any{
		"external_message_id": "provider-message-owner",
		"mentioned_bot":       true,
	})
	ownerContext := make(map[string]any, len(channelContext))
	for key, value := range channelContext {
		ownerContext[key] = value
	}
	ownerContext["inbound_receipt_id"] = ownerReceiptID
	ownerContext["actor"] = map[string]any{
		"identity_link_id": ownerIdentity.ID, "display_name": ownerIdentity.DisplayName,
		"role": "owner", "is_bot": false,
	}
	ownerPayloadJSON := encodeJSON(map[string]any{
		"channel_receipt_id": ownerReceiptID,
		"channel_context":    ownerContext,
	})
	if _, err := database.db.ExecContext(ctx, `
		INSERT INTO channel_inbox_dedup(
			id,instance_id,external_event_id,event_type,payload_digest,normalized_payload_json,
			state,lease_id,lease_until,conversation_id,aha_message_id,outcome,
			occurred_at,received_at,processed_at
		) VALUES(?,?,?,?,?,?, 'processed','','',?,'','delivered_to_task',?,?,?)`,
		ownerReceiptID, instance.ID, "reply-owner-event", "message", "digest-owner", string(ownerNormalized),
		conversation.ID, timeString(now), timeString(now), timeString(now),
	); err != nil {
		t.Fatal(err)
	}
	if _, err := database.db.ExecContext(ctx, `
		INSERT INTO conversation_items(
			id,task_id,round_id,turn_id,agent_id,stream_agent_id,from_agent_id,to_agent_id,
			route_kind,category,kind,summary,payload_json,created_at
		) VALUES(?,?,?,?, 'owner','main','owner','main','owner_message','chat','user_message',?,?,?)`,
		domain.NewID("conversation"), task.ID, round.ID, turn.ID,
		"早上好", ownerPayloadJSON, timeString(now),
	); err != nil {
		t.Fatal(err)
	}
	if _, err := database.db.ExecContext(ctx, `
		INSERT INTO agent_inbox(
			id,task_id,round_id,target_agent_id,source_agent_id,source_kind,source_turn_id,
			message_id,content,payload_json,status,batch_id,created_at,claimed_at,processed_at,
			delivered_turn_id,delivered_at
		) VALUES(?,?,?, 'main','owner','owner_message','','',?,?, 'delivered_in_turn','',?,?,?,?,?)`,
		domain.NewID("inbox"), task.ID, round.ID, "早上好", ownerPayloadJSON,
		timeString(now), timeString(now), "", turn.ID, timeString(now),
	); err != nil {
		t.Fatal(err)
	}
	ownerDelivery, _, ownerCreated, err := database.EnqueueAgentChannelReply(
		ctx, task.ID, turn.ID, "owner-reply-request", ownerReceiptID, "早上好", nil, now.Add(time.Second),
	)
	if err != nil || !ownerCreated || ownerDelivery.ID == "" {
		t.Fatalf("owner reply delivery=%#v created=%v err=%v", ownerDelivery, ownerCreated, err)
	}
	ownerTarget, err := database.ChannelDeliveryTarget(ctx, conversation.ID, ownerDelivery.SourceEventSequence)
	if err != nil || ownerTarget["mention_user_ids"] != `["provider-user-owner"]` {
		t.Fatalf("owner reply target=%#v err=%v", ownerTarget, err)
	}

	// An automatic legacy Round reply selects one receipt and its sender.
	sourceID := domain.NewID("channel_source_event")
	if err := database.AppendChannelSourceAndProject(ctx, domain.ChannelSourceEvent{
		ID: sourceID, SourceKey: "legacy-automatic", TaskID: task.ID, RoundID: round.ID, TurnID: turn.ID,
		EventClass: "message", EventType: "agent_reply", OccurredAt: now,
	}, ""); err != nil {
		t.Fatal(err)
	}
	var sequence int64
	if err := database.db.QueryRowContext(ctx, `SELECT sequence FROM channel_source_events WHERE id=?`, sourceID).Scan(&sequence); err != nil {
		t.Fatal(err)
	}
	automatic, err := database.ChannelDeliveryTarget(ctx, conversation.ID, sequence)
	if err != nil || automatic["reply_message_id"] != "provider-message-owner" || automatic["mention_user_ids"] != `["provider-user-owner"]` {
		t.Fatalf("automatic round target=%v err=%v", automatic, err)
	}

	// A reply can also summon someone other than the sender. The sender keeps
	// the first mention slot, a repeated ID is not mentioned twice, and typing
	// "@name" in the text is not needed for either of them.
	mentionDelivery, _, mentionCreated, err := database.EnqueueAgentChannelReplyWithMentions(
		ctx, task.ID, turn.ID, "owner-reply-with-mention", ownerReceiptID, "请看一下",
		[]string{actor.ID, ownerIdentity.ID, actor.ID}, nil, now.Add(2*time.Second),
	)
	if err != nil || !mentionCreated || mentionDelivery.ID == "" {
		t.Fatalf("mention reply delivery=%#v created=%v err=%v", mentionDelivery, mentionCreated, err)
	}
	mentionTarget, err := database.ChannelDeliveryTarget(ctx, conversation.ID, mentionDelivery.SourceEventSequence)
	if err != nil || mentionTarget["mention_user_ids"] != `["provider-user-owner","provider-user-reply"]` {
		t.Fatalf("mention reply target=%#v err=%v", mentionTarget, err)
	}

	// Rows up to v0.5.672 do not say which endpoint wrote them: the HTTP
	// API and the channel MCP went through the same store write. oldReply
	// leaves such a row (this version's write minus the reply_origin it adds).
	// An old MCP answer is told from an old HTTP reply only by its request ID
	// being the old MCP hash of its own Turn, receipt and text.
	legacyDeliveryIDs := []string{}
	oldMCPID := func(raw string) string {
		sum := sha256.Sum256([]byte(turn.ID + "\x00" + ownerReceiptID + "\x00" + raw))
		return "mcp-" + hex.EncodeToString(sum[:12])
	}
	oldReply := func(requestID, text string, mentions []string) domain.ChannelDelivery {
		t.Helper()
		item, _, created, err := database.EnqueueAgentChannelReplyWithMentions(
			ctx, task.ID, turn.ID, requestID, ownerReceiptID, text, mentions, nil, now.Add(3*time.Second),
		)
		if err != nil || !created {
			t.Fatalf("old-version reply %s created=%v err=%v", requestID, created, err)
		}
		if _, err := database.db.ExecContext(ctx, `UPDATE channel_source_events SET semantic_payload_json=json_remove(semantic_payload_json,'$.reply_origin') WHERE source_key=?`,
			"agent-channel-reply:"+task.ID+":"+ownerReceiptID+":"+requestID); err != nil {
			t.Fatal(err)
		}
		legacyDeliveryIDs = append(legacyDeliveryIDs, item.ID)
		return item
	}
	legacy := oldReply(oldMCPID("同一句话"), "同一句话", []string{actor.ID})
	// The model's raw message had a newline after it; only the trimmed text
	// was stored.
	legacyNewline := oldReply(oldMCPID("带换行的答复\n"), "带换行的答复", nil)
	// Whitespace no list would guess: the same answer given again carries it.
	legacyWide := oldReply(oldMCPID("  宽空白答复\t\u3000\r\n"), "宽空白答复", nil)
	oldReply("mcp-old-http-client", "旧 HTTP 同句", nil)
	lookalike := sha256.Sum256([]byte("an HTTP caller's own token"))
	oldReply("mcp-"+hex.EncodeToString(lookalike[:12]), "旧 HTTP 形似", nil)
	// The one case the old rows cannot tell apart: an old HTTP caller that
	// used the old MCP algorithm itself. It is taken for that MCP answer.
	ambiguous := oldReply(oldMCPID("旧 HTTP 恰用旧算法"), "旧 HTTP 恰用旧算法", nil)
	// After the upgrade an HTTP reply says where it came from, whatever its
	// request_id.
	upgraded, _, upgradedCreated, err := database.EnqueueAgentChannelReplyWithMentions(
		ctx, task.ID, turn.ID, oldMCPID("升级后 HTTP 用旧算法"), ownerReceiptID, "升级后 HTTP 用旧算法", nil, nil, now.Add(3*time.Second),
	)
	if err != nil || !upgradedCreated {
		t.Fatalf("HTTP reply after the upgrade created=%v err=%v", upgradedCreated, err)
	}
	legacyDeliveryIDs = append(legacyDeliveryIDs, upgraded.ID)
	for _, check := range []struct {
		name      string
		origin    ChannelReplyOrigin
		requestID string
		text      string
		mentions  []string
		same      string // the delivery it must return, or "" for a new one
	}{
		// The sender is always @'d first, so naming the sender again changes nothing.
		{"MCP, same text, same @s", ChannelReplyFromMCP, "mcp-000000000000000000000001", "同一句话", []string{actor.ID, ownerIdentity.ID, actor.ID}, legacy.ID},
		{"MCP, same text, no extra @", ChannelReplyFromMCP, "mcp-000000000000000000000002", "同一句话", nil, ""},
		{"HTTP, same text, same @s", ChannelReplyFromHTTP, "http-own-token", "同一句话", []string{actor.ID}, ""},
		{"HTTP with an mcp- request_id, same text, same @s", ChannelReplyFromHTTP, "mcp-000000000000000000000001", "同一句话", []string{actor.ID}, ""},
		{"MCP, the old answer that had a newline after it", ChannelReplyFromMCP, "mcp-000000000000000000000003", "带换行的答复", nil, legacyNewline.ID},
		{"MCP, an old answer given again with its own whitespace", ChannelReplyFromMCP, "mcp-000000000000000000000008", "  宽空白答复\t\u3000\r\n", nil, legacyWide.ID},
		{"MCP, that answer's text with other whitespace", ChannelReplyFromMCP, "mcp-000000000000000000000009", "宽空白答复 ", nil, ""},
		{"MCP, the text of an old HTTP reply with an mcp- request_id", ChannelReplyFromMCP, "mcp-000000000000000000000004", "旧 HTTP 同句", nil, ""},
		{"MCP, the text of an old HTTP reply shaped like the old MCP ID", ChannelReplyFromMCP, "mcp-000000000000000000000005", "旧 HTTP 形似", nil, ""},
		{"MCP, the text of an old HTTP reply that used the old MCP algorithm", ChannelReplyFromMCP, "mcp-000000000000000000000006", "旧 HTTP 恰用旧算法", nil, ambiguous.ID},
		{"MCP, the text of an HTTP reply after the upgrade that used the old algorithm", ChannelReplyFromMCP, "mcp-000000000000000000000007", "升级后 HTTP 用旧算法", nil, ""},
	} {
		got, _, created, err := database.EnqueueAgentChannelReplyFrom(
			ctx, check.origin, task.ID, turn.ID, check.requestID, ownerReceiptID, check.text, check.mentions, nil, now.Add(4*time.Second),
		)
		if err != nil || created != (check.same == "") || (!created && got.ID != check.same) {
			t.Fatalf("%s: delivery=%s created=%v err=%v, want delivery %q", check.name, got.ID, created, err, check.same)
		}
		if created {
			legacyDeliveryIDs = append(legacyDeliveryIDs, got.ID)
		}
		t.Logf("evidence %s -> created=%v", check.name, created)
	}
	// A row written from now on says where it came from, an MCP reply's key
	// is in its own space, and the plugin's parts do not carry the origin.
	var mcpRows, httpRows, leaked int
	if err := database.db.QueryRowContext(ctx, `
		SELECT
		  COALESCE(SUM(instr(source_key,':mcp/')>0 AND json_extract(semantic_payload_json,'$.reply_origin')='mcp'),0),
		  COALESCE(SUM(instr(source_key,':mcp/')=0 AND json_extract(semantic_payload_json,'$.reply_origin')='http'),0),
		  (SELECT COUNT(*) FROM channel_delivery_outbox WHERE json_extract(semantic_payload_json,'$.reply_origin') IS NOT NULL)
		FROM channel_source_events WHERE source_key LIKE ?`, "agent-channel-reply:"+task.ID+":"+ownerReceiptID+":%",
	).Scan(&mcpRows, &httpRows, &leaked); err != nil || mcpRows != 5 || httpRows < 3 || leaked != 0 {
		t.Fatalf("reply origins: MCP rows=%d HTTP rows=%d parts carrying it=%d err=%v", mcpRows, httpRows, leaked, err)
	}

	botReceiptID := domain.NewID("channel_inbox")
	botNormalized, _ := json.Marshal(map[string]any{
		"external_message_id": "provider-message-bot",
		"mentioned_bot":       false, "thread_id": "omt_bot", "root_id": "om_bot_root",
	})
	botContext := make(map[string]any, len(channelContext))
	for key, value := range channelContext {
		botContext[key] = value
	}
	botContext["inbound_receipt_id"] = botReceiptID
	botContext["thread_id"] = "omt_bot"
	botContext["actor"] = map[string]any{
		"identity_link_id": actor.ID, "display_name": "联调机器人",
		"role": "participant", "is_bot": true,
	}
	botPayloadJSON := encodeJSON(map[string]any{"channel_receipt_id": botReceiptID, "channel_context": botContext})
	if _, err := database.db.ExecContext(ctx, `
		INSERT INTO channel_inbox_dedup(
			id,instance_id,external_event_id,event_type,payload_digest,normalized_payload_json,
			state,lease_id,lease_until,conversation_id,aha_message_id,outcome,
			occurred_at,received_at,processed_at
		) VALUES(?,?,?,?,?,?, 'processed','','',?,'','delivered_to_task',?,?,?)`,
		botReceiptID, instance.ID, "reply-bot-event", "message", "digest-bot", string(botNormalized),
		conversation.ID, timeString(now.Add(time.Second)), timeString(now.Add(time.Second)), timeString(now.Add(time.Second)),
	); err != nil {
		t.Fatal(err)
	}
	if _, err := database.db.ExecContext(ctx, `
		INSERT INTO conversation_items(
			id,task_id,round_id,turn_id,agent_id,stream_agent_id,from_agent_id,to_agent_id,
			route_kind,category,kind,summary,payload_json,created_at
		) VALUES(?,?,?,?, 'owner','main','owner','main','owner_message','chat','user_message',?,?,?)`,
		domain.NewID("conversation"), task.ID, round.ID, turn.ID,
		"机器人问题", botPayloadJSON, timeString(now.Add(time.Second)),
	); err != nil {
		t.Fatal(err)
	}
	if _, err := database.db.ExecContext(ctx, `
		INSERT INTO agent_inbox(
			id,task_id,round_id,target_agent_id,source_agent_id,source_kind,source_turn_id,
			message_id,content,payload_json,status,batch_id,created_at,claimed_at,processed_at,
			delivered_turn_id,delivered_at
		) VALUES(?,?,?, 'main','owner','owner_message','','',?,?, 'delivered_in_turn','',?,?,?,?,?)`,
		domain.NewID("inbox"), task.ID, round.ID, "机器人问题", botPayloadJSON,
		timeString(now.Add(time.Second)), timeString(now.Add(time.Second)), "", turn.ID, timeString(now.Add(time.Second)),
	); err != nil {
		t.Fatal(err)
	}

	botDelivery, _, _, err := database.EnqueueAgentChannelReply(
		ctx, task.ID, turn.ID, "bot-reply-request", botReceiptID, "机器人回复", nil, now.Add(time.Second),
	)
	if err != nil || botDelivery.ID == "" {
		t.Fatalf("explicit bot reply delivery=%#v err=%v", botDelivery, err)
	}
	replyDecision, err := database.ChannelTopicReplyDecision(ctx, turn.ID, conversation.ID, "omt_bot")
	if err != nil || replyDecision != "continue" {
		t.Fatalf("bot reply decision=%q err=%v", replyDecision, err)
	}
	statuses, err = database.ReconcileChannelMessageStatuses(
		ctx, task.ID, turn.ID, botReceiptID, "replied", "", "", now.Add(2*time.Second),
	)
	if err != nil || len(statuses) != 1 || statuses[0].Payload["message_status"] != "replied" ||
		statuses[0].Payload["delivery_state"] != "pending" {
		t.Fatalf("replied status cards=%#v err=%v", statuses, err)
	}
	if err := database.SetChannelTopicReplyDecision(ctx, turn.ID, conversation.ID, "omt_bot", "end", "没有新信息"); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := database.EnqueueAgentChannelReply(
		ctx, task.ID, turn.ID, "bot-reply-after-end", botReceiptID, "不应发送", nil, now.Add(2*time.Second),
	); err == nil || !strings.Contains(err.Error(), "end decision") {
		t.Fatalf("reply after bot dialogue end err=%v", err)
	}

	humanDelivery, _, _, err := database.EnqueueAgentChannelReply(
		ctx, task.ID, turn.ID, "human-reply-after-other-topic-end", receiptID, "继续人类话题", nil, now.Add(2*time.Second),
	)
	if err != nil || humanDelivery.ID == "" {
		t.Fatalf("ending a bot topic affected a human topic in the same Turn: %v", err)
	}

	// Check the topic lock before status-card reconciliation can reject the
	// receipt independently. It must apply to human messages as well.
	if err := database.SetChannelTopicReplyDecision(ctx, turn.ID, conversation.ID, "omt_human", "end", "已说明"); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := database.EnqueueAgentChannelReply(
		ctx, task.ID, turn.ID, "human-reply-after-own-topic-end", receiptID, "不应发送", nil, now.Add(2*time.Second),
	); !errors.Is(err, ErrChannelBotDialogueEnded) {
		t.Fatalf("closed human topic accepted a reply: %v", err)
	}
	if err := database.SetChannelTopicReplyDecision(ctx, turn.ID, conversation.ID, "omt_human", "continue", ""); !errors.Is(err, ErrChannelBotDialogueEnded) {
		t.Fatalf("continue overwrote end for a human topic: %v", err)
	}
	if decision, err := database.ChannelTopicReplyDecision(ctx, turn.ID, conversation.ID, "omt_human"); err != nil || decision != "end" {
		t.Fatalf("human topic decision = %q, want end: %v", decision, err)
	}

	silentReceiptID := domain.NewID("channel_inbox")
	silentContext := make(map[string]any, len(channelContext))
	for key, value := range channelContext {
		silentContext[key] = value
	}
	silentContext["inbound_receipt_id"] = silentReceiptID
	silentContext["thread_id"] = "omt_silent"
	silentPayloadJSON := encodeJSON(map[string]any{
		"channel_receipt_id": silentReceiptID,
		"channel_context":    silentContext,
	})
	if _, err := database.db.ExecContext(ctx, `
		INSERT INTO channel_inbox_dedup(
			id,instance_id,external_event_id,event_type,payload_digest,normalized_payload_json,
			state,lease_id,lease_until,conversation_id,aha_message_id,outcome,
			occurred_at,received_at,processed_at
		) VALUES(?,?,?,?,?,?, 'processed','','',?,'','delivered_to_task',?,?,?)`,
		silentReceiptID, instance.ID, "silent-event", "message", "silent-digest", `{"mentioned_bot":true}`,
		conversation.ID, timeString(now.Add(2*time.Second)), timeString(now.Add(2*time.Second)), timeString(now.Add(2*time.Second)),
	); err != nil {
		t.Fatal(err)
	}
	if _, err := database.db.ExecContext(ctx, `
		INSERT INTO agent_inbox(
			id,task_id,round_id,target_agent_id,source_agent_id,source_kind,source_turn_id,
			message_id,content,payload_json,status,batch_id,created_at,claimed_at,processed_at,
			delivered_turn_id,delivered_at
		) VALUES(?,?,?, 'main','owner','owner_message','','',?,?, 'delivered_in_turn','',?,?,?,?,?)`,
		domain.NewID("inbox"), task.ID, round.ID, "这只是一句玩笑", silentPayloadJSON,
		timeString(now.Add(2*time.Second)), timeString(now.Add(2*time.Second)), "",
		turn.ID, timeString(now.Add(2*time.Second)),
	); err != nil {
		t.Fatal(err)
	}
	delivered, err := database.ChannelReceiptDeliveredToTurn(ctx, task.ID, "", turn.ID, silentReceiptID)
	if err != nil || !delivered {
		t.Fatalf("silent receipt delivered=%v err=%v", delivered, err)
	}
	liveContext, err := database.ChannelContextForReceipt(ctx, task.ID, turn.ID, silentReceiptID)
	if err != nil || liveContext["inbound_receipt_id"] != silentReceiptID {
		t.Fatalf("live receipt context=%#v err=%v", liveContext, err)
	}
	activeGroupRoute, err := database.HasActiveTaskGroupRoute(ctx, task.ID)
	if err != nil || !activeGroupRoute {
		t.Fatalf("active task group route=%v err=%v", activeGroupRoute, err)
	}
	if err := database.SetChannelTopicReplyDecision(ctx, turn.ID, conversation.ID, "omt_silent", "end", "这是群聊里的玩笑，没有需要处理的请求。"); err != nil {
		t.Fatal(err)
	}
	statuses, err = database.ReconcileChannelMessageStatuses(
		ctx, task.ID, turn.ID, silentReceiptID, "decided_end", "reply_decision_end",
		"这是群聊里的玩笑，没有需要处理的请求。", now.Add(2*time.Second),
	)
	if err != nil || len(statuses) != 1 ||
		statuses[0].Payload["status_reason_text"] != "这是群聊里的玩笑，没有需要处理的请求。" {
		t.Fatalf("dynamic no-reply status=%#v err=%v", statuses, err)
	}
	statuses, err = database.ReconcileChannelMessageStatuses(
		ctx, task.ID, turn.ID, silentReceiptID, "succeeded", "", "", now.Add(3*time.Second),
	)
	if err != nil || len(statuses) != 1 ||
		statuses[0].Payload["status_reason"] != "reply_decision_end" ||
		statuses[0].Payload["status_reason_text"] != "这是群聊里的玩笑，没有需要处理的请求。" {
		t.Fatalf("preserved dynamic no-reply status=%#v err=%v", statuses, err)
	}
	if _, _, _, err := database.EnqueueAgentChannelReply(
		ctx, task.ID, turn.ID, "silent-reply-after-end", silentReceiptID, "不应发送", nil, now.Add(3*time.Second),
	); err == nil || !strings.Contains(err.Error(), "end decision") {
		t.Fatalf("reply after dynamic end decision err=%v", err)
	}

	// An Owner decision on a group permission card is a processed inbound
	// receipt but not a bot mention. The approval Turn must still be allowed to
	// answer the group, quote the applicant's original request, and notify that
	// applicant rather than the Owner who clicked the card.
	if _, err := database.db.ExecContext(ctx,
		`UPDATE task_rounds SET status='completed' WHERE id=?`, round.ID,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := database.db.ExecContext(ctx,
		`UPDATE turns SET status='succeeded' WHERE id=?`, turn.ID,
	); err != nil {
		t.Fatal(err)
	}
	approvalMessage := domain.Message{
		ID: domain.NewID("message"), TaskID: task.ID, Role: "user", Sender: "负责人",
		Content: "Owner 已批准权限申请 task_permission_reply（申请人：小红）。", CreatedAt: now.Add(3 * time.Second),
	}
	approvalRound := domain.TaskRound{
		ID: domain.NewID("round"), TaskID: task.ID, InputMessageID: approvalMessage.ID,
		Status: domain.RoundRunning, CreatedAt: now.Add(3 * time.Second), StartedAt: now.Add(3 * time.Second),
	}
	approvalTurn := domain.Turn{
		ID: domain.NewID("turn"), TaskID: task.ID, RoundID: approvalRound.ID, AgentID: "main",
		InputMessageID: approvalMessage.ID, Status: domain.TurnRunning,
		RuntimeConfigSnapshotID: task.RuntimeConfigSnapshotID,
		InboxBatchID:            domain.NewID("inbox_batch"), Attempt: 1, Required: true, QueuedAt: now.Add(3 * time.Second),
	}
	if _, _, err := database.CreateMessageRoundAndTurn(ctx, approvalMessage, approvalRound, approvalTurn); err != nil {
		t.Fatal(err)
	}
	approvalReceiptID := domain.NewID("channel_inbox")
	approvalNormalized, _ := json.Marshal(map[string]any{
		"external_message_id": "provider-message-card",
		"mentioned_bot":       false,
	})
	if _, err := database.db.ExecContext(ctx, `
		INSERT INTO channel_inbox_dedup(
			id,instance_id,external_event_id,event_type,payload_digest,normalized_payload_json,
			state,lease_id,lease_until,conversation_id,aha_message_id,outcome,
			occurred_at,received_at,processed_at
		) VALUES(?,?,?,?,?,?, 'processed','','',?,'','delivered_to_task',?,?,?)`,
		approvalReceiptID, instance.ID, "approval-card-event", "card_action", "digest-card", string(approvalNormalized),
		conversation.ID, timeString(now.Add(3*time.Second)), timeString(now.Add(3*time.Second)), timeString(now.Add(3*time.Second)),
	); err != nil {
		t.Fatal(err)
	}
	approvalContext := make(map[string]any, len(channelContext)+1)
	for key, value := range channelContext {
		approvalContext[key] = value
	}
	approvalContext["inbound_receipt_id"] = approvalReceiptID
	approvalContext["actor"] = map[string]any{
		"identity_link_id": ownerIdentity.ID, "display_name": ownerIdentity.DisplayName,
		"role": "owner", "is_bot": false,
	}
	approvalContext["permission_request"] = map[string]any{
		"id": "task_permission_reply", "decision": "approved",
		"applicant_identity_link_id": actor.ID, "applicant_name": actor.DisplayName,
		"applicant_is_bot": false, "applicant_receipt_id": receiptID,
	}
	approvalPayloadJSON := encodeJSON(map[string]any{
		"channel_receipt_id": approvalReceiptID,
		"channel_context":    approvalContext,
	})
	if _, err := database.db.ExecContext(ctx, `
		INSERT INTO conversation_items(
			id,task_id,round_id,turn_id,agent_id,stream_agent_id,from_agent_id,to_agent_id,
			route_kind,category,kind,summary,payload_json,created_at
		) VALUES(?,?,?,?, 'owner','main','owner','main','owner_message','chat','user_message',?,?,?)`,
		domain.NewID("conversation"), task.ID, approvalRound.ID, approvalTurn.ID,
		approvalMessage.Content, approvalPayloadJSON, timeString(approvalMessage.CreatedAt),
	); err != nil {
		t.Fatal(err)
	}
	if _, err := database.db.ExecContext(ctx, `
		INSERT INTO agent_inbox(
			id,task_id,round_id,target_agent_id,source_agent_id,source_kind,source_turn_id,
			message_id,content,payload_json,status,batch_id,created_at,claimed_at,processed_at,
			delivered_turn_id,delivered_at
		) VALUES(?,?,?, 'main','owner','owner_message','','',?,?, 'delivered_in_turn','',?,?,?,?,?)`,
		domain.NewID("inbox"), task.ID, approvalRound.ID, approvalMessage.Content, approvalPayloadJSON,
		timeString(approvalMessage.CreatedAt), timeString(approvalMessage.CreatedAt), "",
		approvalTurn.ID, timeString(approvalMessage.CreatedAt),
	); err != nil {
		t.Fatal(err)
	}
	approvalDelivery, _, approvalCreated, err := database.EnqueueAgentChannelReply(
		ctx, task.ID, approvalTurn.ID, "permission-approval-reply", approvalReceiptID,
		"已按批准执行完成。", nil, now.Add(3*time.Second),
	)
	if err != nil || !approvalCreated || approvalDelivery.ID == "" {
		t.Fatalf("permission approval reply delivery=%#v created=%v err=%v", approvalDelivery, approvalCreated, err)
	}
	approvalTarget, err := database.ChannelDeliveryTarget(ctx, conversation.ID, approvalDelivery.SourceEventSequence)
	if err != nil || approvalTarget["reply_message_id"] != "provider-message-reply" ||
		approvalTarget["mention_user_ids"] != `["provider-user-reply"]` {
		t.Fatalf("permission approval reply target=%#v err=%v", approvalTarget, err)
	}

	// An approval in AHA Web has no fresh card receipt. Its continuation
	// references the applicant's already-processed receipt without claiming it
	// again, and must still answer the group and notify the applicant.
	webMessage := domain.Message{
		ID: domain.NewID("message"), TaskID: task.ID, Role: "user", Sender: "owner",
		Content: "Owner 已批准权限申请 task_permission_web（申请人：小红）。", CreatedAt: now.Add(4 * time.Second),
	}
	webContext := map[string]any{
		"schema": "aha.channel-context/v1", "provider": "feishu", "instance_id": instance.ID,
		"conversation_id": conversation.ID, "endpoint": endpoint.Kind,
		"chat_display_name":  conversation.DisplayName,
		"inbound_receipt_id": receiptID,
		"route":              map[string]any{"mode": "task_route", "target_task_id": task.ID, "route_id": firstRoute.ID},
		"actor": map[string]any{
			"identity_link_id": "", "role": "owner", "display_name": "Owner", "is_bot": false,
		},
		"permission_request": map[string]any{
			"id": "task_permission_web", "decision": "approved",
			"applicant_identity_link_id": actor.ID, "applicant_name": actor.DisplayName,
			"applicant_is_bot": false, "applicant_receipt_id": receiptID,
		},
	}
	webRound, webInbox, _, err := database.EnqueueChannelContinuationMessage(
		ctx, receiptID, conversation.ID, webMessage, "main", webContext,
	)
	if err != nil || webRound.ID == "" || webInbox.ID == "" {
		t.Fatalf("permission continuation round=%#v inbox=%#v err=%v", webRound, webInbox, err)
	}
	var receiptState, receiptMessageID string
	if err := database.db.QueryRowContext(ctx,
		`SELECT state,aha_message_id FROM channel_inbox_dedup WHERE id=?`, receiptID,
	).Scan(&receiptState, &receiptMessageID); err != nil || receiptState != "processed" {
		t.Fatalf("continuation changed the original receipt: state=%q message=%q err=%v", receiptState, receiptMessageID, err)
	}
	if _, err := database.db.ExecContext(ctx, `
		UPDATE agent_inbox SET status='delivered_in_turn',delivered_turn_id=?,delivered_at=? WHERE id=?`,
		approvalTurn.ID, timeString(now.Add(4*time.Second)), webInbox.ID,
	); err != nil {
		t.Fatal(err)
	}
	webDelivery, _, webReplyCreated, err := database.EnqueueAgentChannelReply(
		ctx, task.ID, approvalTurn.ID, "web-permission-approval-reply", receiptID,
		"已按批准执行完成。", nil, now.Add(4*time.Second),
	)
	if err != nil || !webReplyCreated || webDelivery.ID == "" {
		t.Fatalf("web permission continuation reply delivery=%#v created=%v err=%v", webDelivery, webReplyCreated, err)
	}
	webTarget, err := database.ChannelDeliveryTarget(ctx, conversation.ID, webDelivery.SourceEventSequence)
	if err != nil || webTarget["reply_message_id"] != "provider-message-reply" ||
		webTarget["mention_user_ids"] != `["provider-user-reply"]` {
		t.Fatalf("web permission continuation reply target=%#v err=%v", webTarget, err)
	}

	if err := database.AppendChannelSourceAndProject(ctx, domain.ChannelSourceEvent{
		ID: domain.NewID("source"), SourceKey: "ordinary-final-reply", TaskID: task.ID,
		RoundID: round.ID, TurnID: turn.ID, EventClass: "message", EventType: "agent_reply",
		SemanticPayload: map[string]any{"task_id": task.ID, "text": "Web-only final"}, OccurredAt: now,
	}, ""); err != nil {
		t.Fatal(err)
	}
	deliveries, err := database.ChannelDeliveries(ctx, instance.ID, 50)
	if err != nil || len(deliveries) != 7+len(legacyDeliveryIDs) ||
		!slices.ContainsFunc(deliveries, func(item domain.ChannelDelivery) bool { return item.ID == humanDelivery.ID }) ||
		!slices.ContainsFunc(deliveries, func(item domain.ChannelDelivery) bool { return item.ID == delivery.ID }) ||
		!slices.ContainsFunc(deliveries, func(item domain.ChannelDelivery) bool { return item.ID == mentionDelivery.ID }) ||
		!slices.ContainsFunc(deliveries, func(item domain.ChannelDelivery) bool { return item.ID == ownerDelivery.ID }) ||
		!slices.ContainsFunc(deliveries, func(item domain.ChannelDelivery) bool { return item.ID == botDelivery.ID }) ||
		!slices.ContainsFunc(deliveries, func(item domain.ChannelDelivery) bool { return item.ID == approvalDelivery.ID }) ||
		!slices.ContainsFunc(deliveries, func(item domain.ChannelDelivery) bool { return item.ID == webDelivery.ID }) ||
		slices.ContainsFunc(legacyDeliveryIDs, func(id string) bool {
			return !slices.ContainsFunc(deliveries, func(item domain.ChannelDelivery) bool { return item.ID == id })
		}) {
		t.Fatalf("ordinary final reply leaked into task route: %#v err=%v", deliveries, err)
	}

	// A receipt pinned to the binding it arrived under is answered only on
	// that binding. After an unbind and rebind of the same group, neither a
	// new reply nor a retry is queued on the new binding, and the earlier
	// delivery keeps its group.
	pinnedRoute, err := database.ActiveChannelTaskRoute(ctx, conversation.ID)
	if err != nil {
		t.Fatal(err)
	}
	pinnedReceiptID := domain.NewID("channel_inbox")
	pinnedNormalized, _ := json.Marshal(map[string]any{"external_message_id": "provider-message-pinned", "mentioned_bot": true})
	pinnedContext := make(map[string]any, len(channelContext))
	for key, value := range channelContext {
		pinnedContext[key] = value
	}
	pinnedContext["inbound_receipt_id"] = pinnedReceiptID
	pinnedContext["route"] = map[string]any{"mode": "task_route", "target_task_id": task.ID, "route_id": pinnedRoute.ID}
	pinnedPayloadJSON := encodeJSON(map[string]any{"channel_receipt_id": pinnedReceiptID, "channel_context": pinnedContext})
	if _, err := database.db.ExecContext(ctx, `
		INSERT INTO channel_inbox_dedup(
			id,instance_id,external_event_id,event_type,payload_digest,normalized_payload_json,
			state,lease_id,lease_until,conversation_id,aha_message_id,outcome,
			occurred_at,received_at,processed_at
		) VALUES(?,?,?,?,?,?, 'processed','','',?,'','delivered_to_task',?,?,?)`,
		pinnedReceiptID, instance.ID, "reply-pinned-event", "message", "digest-pinned", string(pinnedNormalized),
		conversation.ID, timeString(now), timeString(now), timeString(now),
	); err != nil {
		t.Fatal(err)
	}
	if _, err := database.db.ExecContext(ctx, `
		INSERT INTO conversation_items(
			id,task_id,round_id,turn_id,agent_id,stream_agent_id,from_agent_id,to_agent_id,
			route_kind,category,kind,summary,payload_json,created_at
		) VALUES(?,?,?,?, 'owner','main','owner','main','owner_message','chat','user_message',?,?,?)`,
		domain.NewID("conversation"), task.ID, approvalRound.ID, approvalTurn.ID,
		"绑定变化前的问题", pinnedPayloadJSON, timeString(now.Add(5*time.Second)),
	); err != nil {
		t.Fatal(err)
	}
	if _, err := database.db.ExecContext(ctx, `
		INSERT INTO agent_inbox(
			id,task_id,round_id,target_agent_id,source_agent_id,source_kind,source_turn_id,
			message_id,content,payload_json,status,batch_id,created_at,claimed_at,processed_at,
			delivered_turn_id,delivered_at
		) VALUES(?,?,?, 'main','owner','owner_message','','',?,?, 'delivered_in_turn','',?,?,?,?,?)`,
		domain.NewID("inbox"), task.ID, approvalRound.ID, "绑定变化前的问题", pinnedPayloadJSON,
		timeString(now), timeString(now), "", approvalTurn.ID, timeString(now),
	); err != nil {
		t.Fatal(err)
	}
	pinnedDelivery, _, pinnedCreated, err := database.EnqueueAgentChannelReply(ctx, task.ID, approvalTurn.ID, "pinned-reply", pinnedReceiptID, "收到", nil, now.Add(5*time.Second))
	if err != nil || !pinnedCreated || pinnedDelivery.ConversationID != conversation.ID {
		t.Fatalf("pinned reply delivery=%#v created=%v err=%v", pinnedDelivery, pinnedCreated, err)
	}
	if err := database.ExitOwnerChannelTaskRoute(ctx, pinnedRoute.ID, task.ID, now.Add(6*time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := database.ActivateOwnerChannelTaskRoute(ctx, instance.ID, conversation.ID, task.ID, now.Add(7*time.Second)); err != nil {
		t.Fatal(err)
	}
	before, _ := database.ChannelDeliveries(ctx, instance.ID, 50)
	for _, requestID := range []string{"pinned-reply", "pinned-reply-after-rebind"} {
		_, _, _, err := database.EnqueueAgentChannelReply(ctx, task.ID, approvalTurn.ID, requestID, pinnedReceiptID, "收到", nil, now.Add(8*time.Second))
		if routeErr, ok := IsChannelRouteError(err); !ok || routeErr.Code != ChannelRouteErrorRouteChanged {
			t.Fatalf("%s after rebind err=%v", requestID, err)
		}
	}
	after, _ := database.ChannelDeliveries(ctx, instance.ID, 50)
	if len(after) != len(before) {
		t.Fatalf("rebind queued %d extra deliveries", len(after)-len(before))
	}

	// Receipts written before route IDs were stamped into the Task inbox. The
	// group receipt row may still name the binding; failing that the binding
	// cannot be proven, whatever the timing, and the receipt is refused.
	currentRoute, err := database.ActiveChannelTaskRoute(ctx, conversation.ID)
	if err != nil {
		t.Fatal(err)
	}
	legacyReceipt := func(name string, receivedAt time.Time, groupRouteID string) string {
		t.Helper()
		receiptID := domain.NewID("channel_inbox")
		normalized, _ := json.Marshal(map[string]any{"external_message_id": "provider-" + name, "mentioned_bot": true})
		legacyContext := make(map[string]any, len(channelContext))
		for key, value := range channelContext {
			legacyContext[key] = value
		}
		legacyContext["inbound_receipt_id"] = receiptID
		legacyContext["route"] = map[string]any{"mode": "task_route", "target_task_id": task.ID}
		payloadJSON := encodeJSON(map[string]any{"channel_receipt_id": receiptID, "channel_context": legacyContext})
		if _, err := database.db.ExecContext(ctx, `
			INSERT INTO channel_inbox_dedup(
				id,instance_id,external_event_id,event_type,payload_digest,normalized_payload_json,
				state,lease_id,lease_until,conversation_id,aha_message_id,outcome,
				occurred_at,received_at,processed_at
			) VALUES(?,?,?,?,?,?, 'processed','','',?,'','delivered_to_task',?,?,?)`,
			receiptID, instance.ID, "reply-"+name, "message", "digest-"+name, string(normalized),
			conversation.ID, timeString(receivedAt), timeString(receivedAt), timeString(receivedAt),
		); err != nil {
			t.Fatal(err)
		}
		if groupRouteID != "" {
			if _, err := database.db.ExecContext(ctx, `
				INSERT INTO channel_group_receipts(receipt_id,conversation_id,route_id,target_task_id,thread_id,batch_id,ready_ms)
				VALUES(?,?,?,?, '', ?, 0)`, receiptID, conversation.ID, groupRouteID, task.ID, "batch-"+name); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := database.db.ExecContext(ctx, `
			INSERT INTO conversation_items(
				id,task_id,round_id,turn_id,agent_id,stream_agent_id,from_agent_id,to_agent_id,
				route_kind,category,kind,summary,payload_json,created_at
			) VALUES(?,?,?,?, 'owner','main','owner','main','owner_message','chat','user_message',?,?,?)`,
			domain.NewID("conversation"), task.ID, approvalRound.ID, approvalTurn.ID,
			"旧回执 "+name, payloadJSON, timeString(receivedAt),
		); err != nil {
			t.Fatal(err)
		}
		if _, err := database.db.ExecContext(ctx, `
			INSERT INTO agent_inbox(
				id,task_id,round_id,target_agent_id,source_agent_id,source_kind,source_turn_id,
				message_id,content,payload_json,status,batch_id,created_at,claimed_at,processed_at,
				delivered_turn_id,delivered_at
			) VALUES(?,?,?, 'main','owner','owner_message','','',?,?, 'delivered_in_turn','',?,?,?,?,?)`,
			domain.NewID("inbox"), task.ID, approvalRound.ID, "旧回执 "+name, payloadJSON,
			timeString(receivedAt), timeString(receivedAt), "", approvalTurn.ID, timeString(receivedAt),
		); err != nil {
			t.Fatal(err)
		}
		return receiptID
	}
	for _, refused := range []struct {
		name, groupRouteID string
		receivedAt         time.Time
	}{
		{"received-before-rebind", "", now.Add(time.Second)},
		{"received-after-rebind-without-a-binding", "", now.Add(9 * time.Second)},
		{"group-row-names-old-binding", pinnedRoute.ID, now.Add(9 * time.Second)},
	} {
		receiptID := legacyReceipt(refused.name, refused.receivedAt, refused.groupRouteID)
		_, _, _, err := database.EnqueueAgentChannelReply(ctx, task.ID, approvalTurn.ID, "legacy-"+refused.name, receiptID, "收到", nil, now.Add(10*time.Second))
		if routeErr, ok := IsChannelRouteError(err); !ok || routeErr.Code != ChannelRouteErrorRouteChanged {
			t.Fatalf("%s: err=%v, want channel_route_changed", refused.name, err)
		}
		if onRoute, err := database.ChannelReceiptOnRoute(ctx, task.ID, receiptID, currentRoute.ID); err != nil || onRoute {
			t.Fatalf("%s: on current route=%v err=%v", refused.name, onRoute, err)
		}
	}
	for _, accepted := range []struct {
		name, groupRouteID string
	}{
		{"group-row-names-current-binding", currentRoute.ID},
	} {
		receiptID := legacyReceipt(accepted.name, now.Add(9*time.Second), accepted.groupRouteID)
		if onRoute, err := database.ChannelReceiptOnRoute(ctx, task.ID, receiptID, currentRoute.ID); err != nil || !onRoute {
			t.Fatalf("%s: on current route=%v err=%v", accepted.name, onRoute, err)
		}
		reply, _, created, err := database.EnqueueAgentChannelReply(ctx, task.ID, approvalTurn.ID, "legacy-"+accepted.name, receiptID, "收到", nil, now.Add(10*time.Second))
		if err != nil || !created || reply.ConversationID != conversation.ID {
			t.Fatalf("%s: reply=%#v created=%v err=%v", accepted.name, reply, created, err)
		}
	}
}

func TestChannelStatusOutcome(t *testing.T) {
	for _, scenario := range []struct {
		name, terminal, reason, decision string
		replied                          bool
		wantStatus, wantReason           string
	}{
		{"replied", "succeeded", "", "", true, "replied", ""},
		{"decision end", "decided_end", "reply_decision_end", "end", false, "not_replied", "reply_decision_end"},
		{"continue pending", "decided_continue", "reply_decision_continue", "continue", false, "pending_reply", "reply_decision_continue"},
		{"turn success silent", "succeeded", "", "", false, "not_replied", "no_channel_reply"},
		{"turn failed", "failed", "", "", false, "failed", "turn_failed"},
		{"turn interrupted", "interrupted", "", "", false, "interrupted", "turn_interrupted"},
		{"max turns", "reply_rejected", "bot_dialogue_max_turns", "", false, "not_replied", "bot_dialogue_max_turns"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			status, reason := channelStatusOutcome(scenario.terminal, scenario.reason, scenario.decision, scenario.replied)
			if status != scenario.wantStatus || reason != scenario.wantReason {
				t.Fatalf("status=%q reason=%q", status, reason)
			}
		})
	}
}

func TestCompactChannelReply(t *testing.T) {
	if got := compactChannelReply("  第一行\n\n第二行\t内容  "); got != "第一行 第二行 内容" {
		t.Fatalf("compact reply=%q", got)
	}
	long := strings.Repeat("字", 130)
	got := compactChannelReply(long)
	if len([]rune(got)) != 120 || !strings.HasSuffix(got, "…") {
		t.Fatalf("long reply length=%d value=%q", len([]rune(got)), got)
	}
}

func TestChannelContextForReceiptRejectsPendingReceiptForTurnWithoutBatch(t *testing.T) {
	ctx := context.Background()
	database, err := Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	instance, conversation := createDeliveryTestInstance(t, database)
	task := createStoreTestTask(t, database)
	now := time.Now().UTC()
	webMessage := domain.Message{
		ID: domain.NewID("message"), TaskID: task.ID, Role: "user", Sender: "owner", Content: "Web request", CreatedAt: now,
	}
	webRound := domain.TaskRound{
		ID: domain.NewID("round"), TaskID: task.ID, InputMessageID: webMessage.ID,
		Status: domain.RoundRunning, CreatedAt: now, StartedAt: now,
	}
	_, turn, err := database.CreateMessageRoundAndTurn(ctx, webMessage, webRound, domain.Turn{
		ID: domain.NewID("turn"), TaskID: task.ID, AgentID: "main", InputMessageID: webMessage.ID,
		Status: domain.TurnRunning, QueuedAt: now, Attempt: 1, Required: true,
		RuntimeConfigSnapshotID: task.RuntimeConfigSnapshotID,
	})
	if err != nil || turn.InboxBatchID != "" {
		t.Fatalf("expected a Turn without an inbox batch: batch=%q, err=%v", turn.InboxBatchID, err)
	}
	route, err := database.ActivateOwnerChannelTaskRoute(ctx, instance.ID, conversation.ID, task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	receipt, duplicate, err := database.ReceiveChannelGroupMessage(ctx, domain.ChannelInboxReceipt{
		ID: "pending-receipt", InstanceID: instance.ID, ExternalEventID: "pending-event", EventType: "message",
		State: "received", OccurredAt: now, ReceivedAt: now, PayloadDigest: "pending-event",
		NormalizedPayload: map[string]any{"external_chat_id": conversation.ExternalChatID, "mentioned_bot": true},
	}, route, domain.ChannelInboundEnvelope{
		ExternalChatID: conversation.ExternalChatID, MentionedBot: true,
	})
	if err != nil || duplicate {
		t.Fatalf("receiving group receipt: duplicate=%v, err=%v", duplicate, err)
	}
	leases, err := database.ClaimChannelInbox(ctx, 1, now, time.Minute)
	if err != nil || len(leases) != 1 || leases[0].ID != receipt.ID {
		t.Fatalf("claiming group receipt: %v, err=%v", leases, err)
	}
	group, err := database.ChannelGroupReceipt(ctx, receipt.ID)
	if err != nil {
		t.Fatal(err)
	}
	message := domain.Message{
		ID: domain.NewID("message"), TaskID: task.ID, Role: "user", Content: "Undelivered group message", CreatedAt: now,
	}
	_, pending, _, inserted, err := database.EnqueueChannelOwnerMessage(ctx, receipt.ID, leases[0].LeaseID, conversation.ID, message, "main", map[string]any{
		"endpoint":        domain.ChannelEndpointGroupDigitalHuman,
		"conversation_id": conversation.ID, "group_batch_id": group.BatchID, "inbound_receipt_id": receipt.ID,
		"route": map[string]any{"mode": "task_route", "target_task_id": task.ID},
	})
	if err != nil || !inserted || pending.Status != "pending" || pending.BatchID != "" || pending.RoundID != turn.RoundID {
		t.Fatalf("expected an unclaimed inbox message, got %v, err=%v", pending, err)
	}

	if got, err := database.ChannelContextForReceipt(ctx, task.ID, turn.ID, receipt.ID); got != nil || !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("Turn without a batch can read a pending receipt: context=%v, err=%v", got, err)
	}
}
