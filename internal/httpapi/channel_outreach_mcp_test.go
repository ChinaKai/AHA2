package httpapi

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/channel"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

func TestOwnerWebChannelOutreachMCP(t *testing.T) {
	h := newCoreMCPHarness(t)
	task := createHardwareAPITask(t, h.database)
	root := t.TempDir()
	now := time.Now().UTC()
	if err := h.database.UpdateTaskWorkspace(h.ctx, task.ID, root, "", "", "", now.Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	const filename = "report.txt"
	if err := os.WriteFile(filepath.Join(root, filename), []byte("fixture report"), 0o600); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(New(Config{
		Store: h.database, App: h.service, AgentCapabilities: h.caps,
		Channels: channel.New(channel.Config{Store: h.database, App: h.service, DataDir: h.database.DataDir()}),
	}).Handler())
	defer server.Close()
	url := server.URL + "/api/v1/agent/channel/mcp"
	args := map[string]any{"message": "报告已准备好", "request_id": "report-1"}
	check := func(t *testing.T, token string, canSend, hasReply bool) {
		t.Helper()
		status, names, _ := coreMCPToolsList(t, url, token)
		if status != http.StatusOK || slices.Contains(names, "channel_outreach") != canSend ||
			slices.Contains(names, "channel_reply") != hasReply {
			t.Fatalf("unexpected tools %v, HTTP %d", names, status)
		}
		if hasReply {
			for _, name := range []string{"channel_request_permission", "channel_reply_decision", "channel_contacts"} {
				if !slices.Contains(names, name) {
					t.Fatalf("missing routing tool %s in %v", name, names)
				}
			}
		}
		if !canSend {
			if call := coreMCPCallTool(t, url, token, "channel_outreach", args); !call.IsError || call.Text != app.ErrAgentCallForbidden.Error() {
				t.Fatalf("ineligible Turn could send: %+v", call)
			}
		}
	}
	newTurn := func(t *testing.T, agentID, batch string) (domain.Turn, string) {
		t.Helper()
		turn := createCoreTurn(t, h.database, task, agentID, batch)
		return turn, h.issue(task.ID, agentID, turn.ID)
	}
	seedWeb := func(turn domain.Turn) {
		t.Helper()
		seedDocumentInbox(t, h, task, turn, "owner", "owner_message", `{"source":"owner_web"}`, false)
	}

	unbound, unboundToken := newTurn(t, "main", "outreach-unbound")
	seedWeb(unbound)
	check(t, unboundToken, false, false)
	olderFile := uploadMCPFixture(t, server.URL+"/api/v1/agent/core/mcp", unboundToken, filename)
	retireCoreTurn(t, h.database, unbound)

	seedControlChannel(t, h.database, task, domain.Turn{}, "active_route")
	route, err := h.database.ActiveChannelTaskRouteForTask(h.ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	contact, err := h.database.UpsertChannelParticipant(h.ctx, domain.ChannelIdentityLink{
		ID: "fixture-contact", InstanceID: route.InstanceID, ExternalUserID: "fixture-user",
		Role: "participant", DisplayName: "Fixture contact", Status: "active", LinkedAt: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.database.UpsertChannelConversationMember(h.ctx, route.ConversationID, contact.ID, false, now); err != nil {
		t.Fatal(err)
	}
	if err := h.database.ReplaceTaskChannelContacts(h.ctx, task.ID, route.InstanceID, route.ConversationID,
		[]store.TaskChannelContactInput{{IdentityLinkID: contact.ID, CollaborationRole: "测试"}}, now); err != nil {
		t.Fatal(err)
	}
	turn, token := newTurn(t, "main", "outreach-web")
	seedWeb(turn)
	check(t, token, true, true)
	if reply := coreMCPCallTool(t, url, token, "channel_reply", map[string]any{"message": "缺少渠道回执"}); !reply.IsError ||
		!strings.Contains(reply.Text, "channel_outreach") {
		t.Fatalf("Web reply without a receipt should point to channel_outreach: %+v", reply)
	}
	for _, invalid := range []map[string]any{
		{"message": args["message"], "request_id": " with-space"},
		{"message": args["message"], "request_id": "with/slash"},
		{"message": args["message"], "request_id": strings.Repeat("x", 121)},
		{"message": strings.Repeat("长", 1001), "request_id": "too-long"},
		{"message": args["message"], "request_id": "mcp-purpose", "purpose": "blocker"},
		{"message": args["message"], "request_id": "older-file", "attachment_ids": []string{olderFile.ID}},
		{"message": args["message"], "request_id": "unknown-mention", "mention_identity_link_ids": []string{"unknown"}},
	} {
		if call := coreMCPCallTool(t, url, token, "channel_outreach", invalid); !call.IsError {
			t.Fatalf("invalid tool arguments accepted: %+v", call)
		}
	}
	if untouched, err := h.database.Attachment(h.ctx, task.ID, olderFile.ID); err != nil || untouched.MessageID != "" {
		t.Fatalf("rejected outreach changed an old attachment: %+v, %v", untouched, err)
	}
	file := uploadMCPFixture(t, server.URL+"/api/v1/agent/core/mcp", token, filename)
	args["attachment_ids"] = []string{file.ID}
	args["mention_identity_link_ids"] = []string{contact.ID}
	first := coreMCPCallTool(t, url, token, "channel_outreach", args)
	if first.IsError || !strings.Contains(first.Text, "Delivery ID: ") {
		t.Fatalf("outreach failed: %+v", first)
	}
	if retry := coreMCPCallTool(t, url, token, "channel_outreach", args); retry.IsError || retry.Text != first.Text {
		t.Fatalf("retry changed delivery: %+v", retry)
	}
	if retry := coreMCPCallTool(t, url, token, "channel_outreach", map[string]any{
		"request_id": args["request_id"], "message": "重试正文改动",
	}); retry.IsError || retry.Text != first.Text {
		t.Fatalf("the original request should win when retry text differs: %+v", retry)
	}
	deliveries, err := h.database.ChannelDeliveries(h.ctx, route.InstanceID, 10)
	if err != nil || len(deliveries) != 2 {
		t.Fatalf("expected one text and one file delivery: %v, %v", deliveries, err)
	}
	textDelivery, fileDelivery := deliveries[1], deliveries[0]
	if textDelivery.StreamSequence > fileDelivery.StreamSequence {
		textDelivery, fileDelivery = fileDelivery, textDelivery
	}
	if textDelivery.SemanticPayload["text"] != args["message"] ||
		textDelivery.SemanticPayload["purpose"] != domain.ChannelOutreachOwnerRequest ||
		textDelivery.ConversationID != route.ConversationID || fileDelivery.SemanticPayload["attachment_id"] != file.ID {
		t.Fatalf("unexpected deliveries: %v", deliveries)
	}
	target, err := h.database.ChannelDeliveryTarget(h.ctx, textDelivery.ConversationID, textDelivery.SourceEventSequence)
	if err != nil || target["reply_message_id"] != "" || target["thread_id"] != "" || target["root_id"] != "" ||
		target["thread_reply_required"] != "" || target["mention_user_ids"] != `["fixture-user"]` {
		t.Fatalf("unexpected delivery target: %v, %v", target, err)
	}
	audit, err := sql.Open("sqlite", h.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer audit.Close()
	var count int
	err = audit.QueryRow(`SELECT count(*) FROM audit_events
		WHERE action='agent.channel.outreach' AND owner_id='agent:main' AND resource_id=?
		  AND json_extract(data_json,'$.turn_id')=? AND json_extract(data_json,'$.delivery_id')=?
		  AND json_extract(data_json,'$.purpose')='owner_request'
		  AND json_extract(data_json,'$.mentions')=1 AND json_extract(data_json,'$.attachments')=1
	`, task.ID, turn.ID, textDelivery.ID).Scan(&count)
	if err != nil || count != 1 {
		t.Fatalf("outreach audit count=%d: %v", count, err)
	}

	httpArgs := map[string]any{"purpose": "owner_request", "message": "fixture HTTP request", "request_id": args["request_id"]}
	assertControlHTTP(t, server.URL, token, http.MethodPost, "/channel/messages", httpArgs, http.StatusBadRequest)
	httpArgs["purpose"] = "blocker"
	assertControlHTTP(t, server.URL, token, http.MethodPost, "/channel/messages", httpArgs, http.StatusCreated)
	afterBlocker, err := h.database.ChannelDeliveries(h.ctx, route.InstanceID, 10)
	if err != nil || len(afterBlocker) != 3 {
		t.Fatalf("HTTP blocker must enqueue independently using the same token: %v, %v", afterBlocker, err)
	}

	deliverLive := func(t *testing.T, turn domain.Turn) (domain.ChannelInboxReceipt, string) {
		t.Helper()
		externalMessageID := "live-provider-message-" + turn.ID
		receipt, duplicate, err := h.database.ReceiveChannelInbox(h.ctx, domain.ChannelInboxReceipt{
			ID: "live-receipt-" + turn.ID, InstanceID: route.InstanceID, ExternalEventID: "live-event-" + turn.ID,
			EventType: "message", PayloadDigest: "outreach-live-digest", State: "processing", LeaseID: "fixture-lease",
			ConversationID: route.ConversationID, OccurredAt: now, ReceivedAt: now,
			NormalizedPayload: map[string]any{"external_message_id": externalMessageID, "mentioned_bot": true},
		})
		if err != nil || duplicate {
			t.Fatalf("seed live receipt: duplicate=%v, err=%v", duplicate, err)
		}
		provenance := map[string]any{
			"instance_id": route.InstanceID, "conversation_id": route.ConversationID,
			"endpoint": domain.ChannelEndpointGroupDigitalHuman, "inbound_receipt_id": receipt.ID,
			// Inbound processing pins the receipt to the binding it arrived
			// under; the fixture's timestamp predates the route.
			"route": map[string]any{"mode": "task_route", "target_task_id": task.ID, "route_id": route.ID},
			"actor": map[string]any{"identity_link_id": contact.ID, "display_name": contact.DisplayName, "role": contact.Role},
		}
		_, live, _, _, err := h.database.EnqueueChannelOwnerMessage(h.ctx, receipt.ID, receipt.LeaseID, route.ConversationID,
			domain.Message{ID: domain.NewID("message"), TaskID: task.ID, Role: "user", Sender: contact.DisplayName,
				Content: "请回复本条群消息", CreatedAt: now}, "main", provenance)
		if err != nil {
			t.Fatal(err)
		}
		claimed, err := h.database.ClaimOwnerInboxForTurn(h.ctx, task.ID, turn.AgentID, turn.RoundID, turn.ID, 0, 10)
		if err != nil || len(claimed) != 1 || claimed[0].ID != live.ID {
			t.Fatalf("deliver live channel message: %v, %v", claimed, err)
		}
		return receipt, externalMessageID
	}
	checkLiveReply := func(t *testing.T, token, receiptID, externalMessageID string, wantDeliveries int) {
		t.Helper()
		if reply := coreMCPCallTool(t, url, token, "channel_reply", map[string]any{
			"message": "已在原渠道回复", "inbound_receipt_id": receiptID,
		}); reply.IsError || !strings.Contains(reply.Text, "Reply queued") {
			t.Fatalf("reply to live receipt failed: %+v", reply)
		}
		withReply, err := h.database.ChannelDeliveries(h.ctx, route.InstanceID, 10)
		if err != nil || len(withReply) != wantDeliveries {
			t.Fatalf("expected one additional reply delivery: %v, %v", withReply, err)
		}
		replyIndex := slices.IndexFunc(withReply, func(item domain.ChannelDelivery) bool {
			return item.SemanticPayload["reply_to_receipt_id"] == receiptID
		})
		if replyIndex < 0 {
			t.Fatalf("reply did not retain the live receipt: %v", withReply)
		}
		replyTarget, err := h.database.ChannelDeliveryTarget(h.ctx, route.ConversationID, withReply[replyIndex].SourceEventSequence)
		if err != nil || replyTarget["reply_message_id"] != externalMessageID {
			t.Fatalf("reply target=%v, err=%v", replyTarget, err)
		}
	}

	receipt, externalMessageID := deliverLive(t, turn)
	delete(args, "attachment_ids")
	delete(args, "mention_identity_link_ids")
	args["request_id"] = "denied"
	check(t, token, false, true)
	checkLiveReply(t, token, receipt.ID, externalMessageID, 4)
	if delivery, _, created, enqueueErr := h.database.EnqueueTaskChannelOutreach(h.ctx, task.ID, turn.ID, "store-mixed-denied",
		domain.ChannelOutreachOwnerRequest, "不应发送", "", nil, nil, now); enqueueErr == nil || created || delivery.ID != "" {
		t.Fatalf("store accepted outreach from a mixed Turn: delivery=%q created=%v err=%v", delivery.ID, created, enqueueErr)
	}
	retireCoreTurn(t, h.database, turn)

	routed, routedToken := newTurn(t, "main", "outreach-channel")
	seedDocumentChannelInbox(t, h, task, routed, route, false)
	check(t, routedToken, false, true)
	if reply := coreMCPCallTool(t, url, routedToken, "channel_reply", map[string]any{"message": "缺少渠道回执"}); !reply.IsError ||
		reply.Text != "this Turn has no routed channel message to reply to. For live inbox messages, pass inbound_receipt_id." {
		t.Fatalf("channel-origin reply without a receipt should ask for the receipt: %+v", reply)
	}
	if delivery, _, created, enqueueErr := h.database.EnqueueTaskChannelOutreach(h.ctx, task.ID, routed.ID, "store-channel-denied",
		domain.ChannelOutreachOwnerRequest, "不应发送", "", nil, nil, now); enqueueErr == nil || created || delivery.ID != "" {
		t.Fatalf("store accepted outreach from a channel-origin Turn: delivery=%q created=%v err=%v", delivery.ID, created, enqueueErr)
	}
	retireCoreTurn(t, h.database, routed)

	sub, subToken := newTurn(t, "sub-001", "outreach-sub")
	seedWeb(sub)
	check(t, subToken, false, false)
	retireCoreTurn(t, h.database, sub)

	for i, source := range []struct {
		name, sender, kind string
	}{
		{name: "pet delegation", sender: "pet", kind: "pet_delegate_message"},
		{name: "task message", sender: "peer-task", kind: "peer_task_message"},
	} {
		t.Run(source.name, func(t *testing.T) {
			turn, token := newTurn(t, "main", "outreach-"+source.kind)
			seedDocumentInbox(t, h, task, turn, source.sender, source.kind, `{}`, false)
			check(t, token, false, true)
			receipt, externalMessageID := deliverLive(t, turn)
			// The client can use its original tool list to reply after inbox delivery.
			checkLiveReply(t, token, receipt.ID, externalMessageID, 5+i)
			retireCoreTurn(t, h.database, turn)
		})
	}

	pet := createPetDomainHTTPTask(t, h, task)
	seedControlChannel(t, h.database, pet, domain.Turn{}, "active_route")
	petTurn := createCoreTurn(t, h.database, pet, "main", "outreach-pet")
	seedDocumentInbox(t, h, pet, petTurn, "owner", "owner_message", `{"source":"owner_web"}`, false)
	check(t, h.issue(pet.ID, "main", petTurn.ID), false, true)

	privateTask := createCoreTaskInProject(t, h, task, "workspace-write")
	seedControlChannel(t, h.database, privateTask, domain.Turn{}, "active_assistant_dm")
	privateTurn := createCoreTurn(t, h.database, privateTask, "main", "outreach-assistant-dm")
	seedDocumentInbox(t, h, privateTask, privateTurn, "owner", "owner_message", `{"source":"owner_web"}`, false)
	check(t, h.issue(privateTask.ID, "main", privateTurn.ID), false, true)
}

func TestOwnerWebChannelOutreachThreadAnchorMCP(t *testing.T) {
	h := newCoreMCPHarness(t)
	task := createHardwareAPITask(t, h.database)
	foreignTask := createCoreTaskInProject(t, h, task, "workspace-write")
	seedControlChannel(t, h.database, task, domain.Turn{}, "active_route")
	seedControlChannel(t, h.database, foreignTask, domain.Turn{}, "active_route")
	route, err := h.database.ActiveChannelTaskRouteForTask(h.ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	foreignRoute, err := h.database.ActiveChannelTaskRouteForTask(h.ctx, foreignTask.ID)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	seedReceipt := func(id, conversationID, state string, payload map[string]any) {
		t.Helper()
		_, duplicate, err := h.database.ReceiveChannelInbox(h.ctx, domain.ChannelInboxReceipt{
			ID: id, InstanceID: route.InstanceID, ExternalEventID: id, EventType: "message",
			PayloadDigest: id, State: state, ConversationID: conversationID, NormalizedPayload: payload,
			OccurredAt: now, ReceivedAt: now,
		})
		if err != nil || duplicate {
			t.Fatalf("seed receipt %s: duplicate=%v, err=%v", id, duplicate, err)
		}
	}
	topic := map[string]any{
		"external_message_id": "om_leaf", "thread_id": "omt_topic", "root_id": "om_root", "external_sender_id": "ou_author",
	}
	seedReceipt("topic", route.ConversationID, "processed", topic)
	seedReceipt("root-only", route.ConversationID, "processed", map[string]any{
		"external_message_id": "om_quote", "root_id": "om_quote_root",
	})
	seedReceipt("other-topic", route.ConversationID, "processed", map[string]any{
		"thread_id": "omt_other_topic", "root_id": "om_other_root",
	})
	seedReceipt("other-group", foreignRoute.ConversationID, "processed", topic)
	seedReceipt("unprocessed", route.ConversationID, "received", topic)
	seedReceipt("no-topic", route.ConversationID, "processed", map[string]any{"external_message_id": "om_group"})
	seedReceipt("other-task", route.ConversationID, "processed", topic)
	seedReceipt("other-route", route.ConversationID, "processed", topic)
	seedReceipt("other-task-message", route.ConversationID, "processed", topic)
	seedReceipt("earlier-binding", route.ConversationID, "processed", topic)
	seedReceipt("unproven", route.ConversationID, "processed", topic)

	db, err := sql.Open("sqlite", h.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO channel_group_receipts
		(receipt_id,conversation_id,route_id,target_task_id,thread_id,batch_id,ready_ms)
		VALUES ('topic',?,?,?,'omt_topic','old-batch',0),
		       ('root-only',?,?,?,'','old-batch',0),
		       ('other-topic',?,?,?,'omt_other_topic','old-batch',0),
		       ('no-topic',?,?,?,'','old-batch',0),
		       ('other-task',?,NULL,?,'omt_topic','old-batch',0),
		       ('other-route',?,?,'','omt_topic','old-batch',0),
		       ('unproven',?,NULL,?,'omt_topic','old-batch',0)`,
		route.ConversationID, route.ID, task.ID,
		route.ConversationID, route.ID, task.ID,
		route.ConversationID, route.ID, task.ID,
		route.ConversationID, route.ID, task.ID,
		route.ConversationID, foreignTask.ID, route.ConversationID, foreignRoute.ID,
		route.ConversationID, task.ID); err != nil {
		t.Fatal(err)
	}
	// An anchor received while the group was bound to the same Task before an
	// unbind and rebind belongs to that earlier binding, not the current one.
	if _, err := db.Exec(`INSERT INTO channel_task_routes
		(id,instance_id,conversation_id,target_task_id,state,revision,activated_at,exited_at,exit_reason)
		VALUES ('earlier-route',?,?,?,'exited',1,?,?,'unbound')`,
		route.InstanceID, route.ConversationID, task.ID, now.Add(-time.Hour).Format(time.RFC3339Nano), now.Add(-time.Minute).Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO channel_group_receipts
		(receipt_id,conversation_id,route_id,target_task_id,thread_id,batch_id,ready_ms)
		VALUES ('earlier-binding',?,'earlier-route',?,'omt_topic','old-batch',0)`, route.ConversationID, task.ID); err != nil {
		t.Fatal(err)
	}
	message := domain.Message{ID: domain.NewID("message"), TaskID: foreignTask.ID, Role: "user", Sender: "Author", Content: "old input", CreatedAt: now}
	if err := h.database.AddMessage(h.ctx, message); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE channel_inbox_dedup SET aha_message_id=? WHERE id='other-task-message'`, message.ID); err != nil {
		t.Fatal(err)
	}

	turn := createCoreTurn(t, h.database, task, "main", "outreach-thread-web")
	seedDocumentInbox(t, h, task, turn, "owner", "owner_message", `{"source":"owner_web"}`, false)
	token := h.issue(task.ID, "main", turn.ID)
	server := httptest.NewServer(New(Config{
		Store: h.database, App: h.service, AgentCapabilities: h.caps,
		Channels: channel.New(channel.Config{Store: h.database, App: h.service, DataDir: h.database.DataDir()}),
	}).Handler())
	defer server.Close()
	url := server.URL + "/api/v1/agent/channel/mcp"
	status, _, schemas := coreMCPToolsList(t, url, token)
	schema := schemas["channel_outreach"]
	properties, _ := schema["properties"].(map[string]any)
	anchor, _ := properties["thread_anchor_receipt_id"].(map[string]any)
	required, _ := schema["required"].([]any)
	if status != http.StatusOK || anchor["type"] != "string" || slices.Contains(required, any("thread_anchor_receipt_id")) {
		t.Fatalf("unexpected outreach schema: status=%d schema=%v", status, schema)
	}
	call := func(t *testing.T, requestID string, anchor any) coreMCPToolCall {
		t.Helper()
		return coreMCPCallTool(t, url, token, "channel_outreach", map[string]any{
			"message": "在话题中发送结果", "request_id": requestID, "thread_anchor_receipt_id": anchor,
		})
	}
	for _, test := range []struct {
		name string
		id   any
		want string
	}{
		{"missing", "missing", "does not exist"},
		{"unprocessed", "unprocessed", "has not been processed"},
		{"other group", "other-group", "different conversation"},
		{"no topic", "no-topic", "Use channel_outreach without thread_anchor_receipt_id"},
		{"root-only quoted reply", "root-only", "Ordinary quoted replies do not qualify"},
		{"other task", "other-task", "different Task"},
		{"other task route", "other-route", "different Task"},
		{"other task message", "other-task-message", "different Task"},
		{"earlier binding of the same Task", "earlier-binding", "之前的一次绑定"},
		{"binding never recorded", "unproven", "旧记录没有记下绑定"},
		{"invalid parameter type", 42, "invalid channel_outreach arguments"},
	} {
		t.Run(test.name, func(t *testing.T) {
			result := call(t, "thread-reply", test.id)
			if !result.IsError || !strings.Contains(result.Text, test.want) {
				t.Fatalf("unexpected tool response: %+v", result)
			}
		})
	}
	response := agentRequest(t, server.URL+"/api/v1/agent/channel/messages", http.MethodPost, token, map[string]any{
		"purpose": "blocker", "request_id": "blocker-anchor", "message": "不应发送", "thread_anchor_receipt_id": "topic",
	})
	if body := readBody(t, response); response.StatusCode != http.StatusBadRequest || !strings.Contains(body, "requires owner-requested channel outreach") {
		t.Fatalf("blocker outreach response: status=%d body=%s", response.StatusCode, body)
	}
	first := call(t, "thread-reply", "topic")
	if first.IsError || !strings.Contains(first.Text, "Delivery ID: ") {
		t.Fatalf("anchored outreach failed: %+v", first)
	}
	if retry := call(t, "thread-reply", "root-only"); retry.IsError || retry.Text != first.Text {
		t.Fatalf("a retry should keep the first anchor: %+v", retry)
	}
	if retry := call(t, "thread-reply", "missing"); retry.IsError || retry.Text != first.Text {
		t.Fatalf("a retry should return the first delivery without revalidating the anchor: %+v", retry)
	}
	if next := call(t, "thread-reply-other", "other-topic"); next.IsError || next.Text == first.Text {
		t.Fatalf("a new request should use its own anchor: %+v", next)
	}
	deliveries, err := h.database.ChannelDeliveries(h.ctx, route.InstanceID, 10)
	if err != nil || len(deliveries) != 2 {
		t.Fatalf("expected only the two successful deliveries: %v, %v", deliveries, err)
	}
	for _, item := range deliveries {
		receipt := item.SemanticPayload["reply_to_receipt_id"]
		target, err := h.database.ChannelDeliveryTarget(h.ctx, item.ConversationID, item.SourceEventSequence)
		if err != nil || target["mention_user_ids"] != "" || target["thread_reply_required"] != "true" {
			t.Fatalf("unexpected topic target: %v, %v", target, err)
		}
		switch receipt {
		case "topic":
			if target["reply_message_id"] != "om_leaf" || target["thread_id"] != "omt_topic" || target["root_id"] != "om_root" {
				t.Fatalf("topic target = %v", target)
			}
		case "other-topic":
			if target["reply_message_id"] != "" || target["thread_id"] != "omt_other_topic" || target["root_id"] != "om_other_root" {
				t.Fatalf("topic target lacking a leaf message ID = %v", target)
			}
		default:
			t.Fatalf("unexpected receipt %v", receipt)
		}
		var count int
		err = db.QueryRow(`SELECT count(*) FROM audit_events WHERE action='agent.channel.outreach' AND resource_id=?
			AND json_extract(data_json,'$.delivery_id')=? AND json_extract(data_json,'$.anchor_receipt_id')=?`,
			task.ID, item.ID, receipt).Scan(&count)
		if err != nil || count != 1 {
			t.Fatalf("topic audit count=%d: %v", count, err)
		}
	}
	if _, err := db.Exec(`DELETE FROM channel_inbox_dedup WHERE id='topic'`); err != nil {
		t.Fatal(err)
	}
	claimed, err := h.database.ClaimChannelDeliveries(h.ctx, route.InstanceID, 10, time.Now().UTC(), time.Minute)
	if err != nil || len(claimed) != 1 || claimed[0].SemanticPayload["reply_to_receipt_id"] != "topic" || claimed[0].Target != nil {
		t.Fatalf("a purged receipt must leave no group send target: %v, %v", claimed, err)
	}
}
