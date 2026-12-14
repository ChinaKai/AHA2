package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/domain"
)

// One Turn holds three topics of one bound group: the Owner asks in topic 1,
// a member in topic 2, and another member in topic 3 whose request the Owner
// approved on a card. Each document call names its message and is judged by
// that message's sender, topic and approval, against a mock document service
// that counts the reads and writes that really reach it: passing the access
// check is not enough, the call must come back with the document's content or
// a new revision. Without a name the call is refused before any request.
func TestDocumentReadAndWritePerTopicOfOneGroup(t *testing.T) {
	f := newDocumentMediaMCPFixture(t)
	now := time.Now().UTC()
	conversation := domain.ChannelConversation{
		ID: "topics-conversation", InstanceID: f.instance.ID, EndpointID: f.endpoint.ID,
		ScopeKeyVersion: 1, ScopeKey: "doc-topics-test", Status: "active", CreatedAt: now, UpdatedAt: now,
	}
	if err := f.database.CreateChannelConversation(f.ctx, conversation, domain.ChannelSession{
		ID: "topics-session", ConversationID: conversation.ID, Generation: 1, Mode: "task_route", Status: "active", StartedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	route, err := f.database.ActivateOwnerChannelTaskRoute(f.ctx, f.instance.ID, conversation.ID, f.task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	owner, err := f.database.BindChannelOwnerIdentity(f.ctx, domain.ChannelIdentityLink{
		ID: "topics-owner", InstanceID: f.instance.ID, OwnerID: f.instance.OwnerID,
		ExternalUserID: "owner-open", Role: "owner", Status: "active", LinkedAt: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	seed := func(receiptID, thread, actorID, role string, live bool, permission map[string]any) {
		t.Helper()
		provenance := map[string]any{
			"instance_id": f.instance.ID, "conversation_id": conversation.ID, "endpoint": f.endpoint.Kind,
			"inbound_receipt_id": receiptID, "thread_id": thread,
			"route": map[string]any{"mode": "task_route", "target_task_id": f.task.ID, "route_id": route.ID},
			"actor": map[string]any{"identity_link_id": actorID, "role": role, "is_owner": role == "owner", "is_bot": false, "display_name": "Fixture"},
		}
		if permission != nil {
			provenance["permission_request"] = permission
		}
		raw, err := json.Marshal(map[string]any{"channel_receipt_id": receiptID, "channel_context": provenance})
		if err != nil {
			t.Fatal(err)
		}
		seedDocumentInbox(t, f.coreMCPHarness, f.task, f.turn, "owner", "owner_message", string(raw), live)
	}
	seed("topic-1-owner", "omt-1", owner.ID, "owner", false, nil)
	seed("topic-2-member", "omt-2", "member-two", "participant", true, nil)
	seed("topic-3-member", "omt-3", "member-three", "participant", true, nil)
	request := domain.TaskPermissionRequest{
		ID: "topic-3-request", TaskID: f.task.ID, TurnID: f.turn.ID, InboundReceiptID: "topic-3-member",
		ChannelInstanceID: f.instance.ID, ChannelConversationID: conversation.ID,
		ApplicantIdentityLinkID: "member-three", Status: "pending", CreatedAt: now, UpdatedAt: now,
		Action: "update Feishu document", Scope: "fixture-doc, text block",
	}
	if err := f.database.CreateTaskPermissionRequest(f.ctx, request); err != nil {
		t.Fatal(err)
	}
	if _, changed, err := f.database.ResolveTaskPermissionRequest(f.ctx, request.ID, "approved", owner.ID, "Owner", "", now); err != nil || !changed {
		t.Fatalf("approve: changed=%v err=%v", changed, err)
	}
	// The card click continues in the group without a topic of its own.
	seed("topic-3-card", "", owner.ID, "owner", true, map[string]any{
		"id": request.ID, "decision": "approved", "applicant_identity_link_id": "member-three", "applicant_receipt_id": request.InboundReceiptID,
	})

	var reads, writes atomic.Int32
	mockDocumentMediaOrigin(t, func(w http.ResponseWriter, r *http.Request) {
		const doc = "/open-apis/docx/v1/documents/fixture-doc"
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET " + doc:
			fmt.Fprint(w, `{"code":0,"data":{"document":{"title":"Fixture"}}}`)
		case "GET " + doc + "/raw_content":
			fmt.Fprintf(w, `{"code":0,"data":{"content":"Document contents read %d"}}`, reads.Add(1))
		case "GET " + doc + "/blocks":
			fmt.Fprint(w, `{"code":0,"data":{"items":[{"block_id":"fixture-doc","block_type":1,"children":["text"]},{"block_id":"text","parent_id":"fixture-doc","block_type":2}]}}`)
		case "PATCH " + doc + "/blocks/text":
			fmt.Fprintf(w, `{"code":0,"data":{"document_revision_id":%d}}`, 100+writes.Add(1))
		default:
			t.Errorf("unexpected document operation %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	call := func(tool, receiptID string) coreMCPToolCall {
		t.Helper()
		args := map[string]any{"kind": "docx", "token": "fixture-doc"}
		if tool == writeTool {
			args["action"], args["block_id"], args["text"] = "update_text", "text", "updated by "+receiptID
		}
		if receiptID != "" {
			args["inbound_receipt_id"] = receiptID
		}
		return coreMCPCallTool(t, f.channelURL, f.token, tool, args)
	}

	for _, tool := range []string{app.ChannelDocumentToolName, writeTool} {
		if got := call(tool, ""); !got.IsError || !strings.Contains(got.Text, "本轮收到了多个会话或话题") ||
			!strings.Contains(got.Text, "topic-1-owner") || !strings.Contains(got.Text, "topic-2-member") || !strings.Contains(got.Text, "topic-3-member") {
			t.Fatalf("unnamed %s with three topics of one group = %#v", tool, got)
		}
		t.Logf("evidence tool=%s receipt=none -> channel_receipt_required (lists the three topics)", tool)
	}
	if reads.Load() != 0 || writes.Load() != 0 {
		t.Fatalf("an unnamed call reached the document service: reads=%d writes=%d", reads.Load(), writes.Load())
	}

	for index, receiptID := range []string{"topic-1-owner", "topic-2-member", "topic-3-member", "topic-3-card"} {
		got := call(app.ChannelDocumentToolName, receiptID)
		want := fmt.Sprintf("Document contents read %d", index+1)
		if got.IsError || !strings.Contains(got.Text, want) {
			t.Fatalf("read for %s = %#v, want %q", receiptID, got, want)
		}
		t.Logf("evidence tool=%s receipt=%s -> content %q", app.ChannelDocumentToolName, receiptID, want)
	}

	revision := 100
	for _, check := range []struct {
		receiptID string
		write     bool
	}{
		{"topic-1-owner", true},
		{"topic-2-member", false},
		{"topic-3-member", true},
		{"topic-3-card", true},
	} {
		got := call(writeTool, check.receiptID)
		if !check.write {
			checkDocumentWriteError(t, got, "channel_doc_permission_required:")
			t.Logf("evidence tool=%s receipt=%s -> channel_doc_permission_required, no upstream write", writeTool, check.receiptID)
			continue
		}
		revision++
		want := fmt.Sprintf(`"document_revision_id":%d`, revision)
		if got.IsError || !strings.Contains(got.Text, want) {
			t.Fatalf("write for %s = %#v, want %s", check.receiptID, got, want)
		}
		t.Logf("evidence tool=%s receipt=%s -> revision %d", writeTool, check.receiptID, revision)
	}
	if reads.Load() != 4 || writes.Load() != 3 {
		t.Fatalf("document service saw reads=%d writes=%d, want 4 and 3", reads.Load(), writes.Load())
	}

	// The approved writes name the approval in the audit; the Owner's does not.
	events, err := f.database.BrowserAuditEvents(f.ctx, writeTool, 20)
	if err != nil {
		t.Fatal(err)
	}
	var approvedWrites, ownerWrites int
	for _, event := range events {
		data := fmt.Sprint(event.Data)
		if !strings.Contains(data, "result_code:ok") {
			continue
		}
		if strings.Contains(data, request.ID) {
			approvedWrites++
		} else {
			ownerWrites++
		}
	}
	if approvedWrites != 2 || ownerWrites != 1 {
		t.Fatalf("write audits: approved=%d owner=%d events=%+v", approvedWrites, ownerWrites, events)
	}
	t.Logf("evidence audit: %d writes under %s, %d Owner write without approval", approvedWrites, request.ID, ownerWrites)
}
