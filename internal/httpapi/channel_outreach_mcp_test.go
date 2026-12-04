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
	check := func(token string, canSend, hasReply bool) {
		t.Helper()
		status, names, _ := coreMCPToolsList(t, url, token)
		if status != http.StatusOK || slices.Contains(names, "channel_outreach") != canSend ||
			slices.Contains(names, "channel_reply") != hasReply {
			t.Fatalf("unexpected tools %v, HTTP %d", names, status)
		}
		if !canSend {
			if call := coreMCPCallTool(t, url, token, "channel_outreach", args); !call.IsError || call.Text != app.ErrAgentCallForbidden.Error() {
				t.Fatalf("ineligible Turn could send: %+v", call)
			}
		}
	}
	newTurn := func(agentID, batch string) (domain.Turn, string) {
		t.Helper()
		turn := createCoreTurn(t, h.database, task, agentID, batch)
		return turn, h.issue(task.ID, agentID, turn.ID)
	}
	seedWeb := func(turn domain.Turn) {
		t.Helper()
		seedDocumentInbox(t, h, task, turn, "owner", "owner_message", `{"source":"owner_web"}`, false)
	}

	unbound, unboundToken := newTurn("main", "outreach-unbound")
	seedWeb(unbound)
	check(unboundToken, false, false)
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
	turn, token := newTurn("main", "outreach-web")
	seedWeb(turn)
	check(token, true, false)
	_, names, _ := coreMCPToolsList(t, url, token)
	if !slices.Contains(names, "channel_contacts") || slices.Contains(names, "channel_reply_decision") {
		t.Fatalf("unexpected Web tools %v", names)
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
	if err != nil || target["reply_message_id"] != "" || target["mention_user_ids"] != `["fixture-user"]` {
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

	seedDocumentChannelInbox(t, h, task, turn, route, true)
	delete(args, "attachment_ids")
	delete(args, "mention_identity_link_ids")
	args["request_id"] = "denied"
	check(token, false, false)
	retireCoreTurn(t, h.database, turn)

	routed, routedToken := newTurn("main", "outreach-channel")
	seedDocumentChannelInbox(t, h, task, routed, route, false)
	check(routedToken, false, true)
	retireCoreTurn(t, h.database, routed)

	sub, subToken := newTurn("sub-001", "outreach-sub")
	seedWeb(sub)
	check(subToken, false, false)
	retireCoreTurn(t, h.database, sub)

	delegated, delegatedToken := newTurn("main", "outreach-delegated")
	seedDocumentInbox(t, h, task, delegated, "pet", "pet_delegate_message", `{"source":"pet_delegate_message"}`, false)
	check(delegatedToken, false, false)

	pet := createPetDomainHTTPTask(t, h, task)
	seedControlChannel(t, h.database, pet, domain.Turn{}, "active_route")
	petTurn := createCoreTurn(t, h.database, pet, "main", "outreach-pet")
	seedDocumentInbox(t, h, pet, petTurn, "owner", "owner_message", `{"source":"owner_web"}`, false)
	check(h.issue(pet.ID, "main", petTurn.ID), false, false)
}
