package store

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func TestChannelDocumentWriteRequiresMatchingApprovedRequest(t *testing.T) {
	ctx := context.Background()
	database, err := Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	task, round, turn := liveInboxTestTurn(t, database)
	binding := ChannelDocumentBinding{InstanceID: "fixture-instance", ConversationID: "fixture-conversation"}
	now := time.Now().UTC()
	request := domain.TaskPermissionRequest{
		ID: "document-request", TaskID: task.ID, TurnID: turn.ID, InboundReceiptID: "applicant-receipt",
		ChannelInstanceID: binding.InstanceID, ChannelConversationID: binding.ConversationID,
		ApplicantIdentityLinkID: "member", Status: "pending", CreatedAt: now, UpdatedAt: now,
		Action: "upload attachment", Scope: "fixture.docx",
	}
	if err := database.CreateTaskPermissionRequest(ctx, request); err != nil {
		t.Fatal(err)
	}

	messageID := insertLiveInboxItemWithSource(t, database, task, round.ID, "owner", "owner_message", "claimed", "permission continuation")
	routeID := ""
	setProvenance := func(id, applicantReceipt, decider string) {
		t.Helper()
		route := map[string]any{"mode": "task_route", "target_task_id": task.ID}
		if routeID != "" {
			route["route_id"] = routeID
		}
		payload := map[string]any{
			"channel_receipt_id": "card-receipt",
			"channel_context": map[string]any{
				"inbound_receipt_id": "card-receipt", "instance_id": binding.InstanceID, "conversation_id": binding.ConversationID,
				"actor": map[string]any{"identity_link_id": decider, "role": "owner"},
				"route": route,
				"permission_request": map[string]any{
					"id": id, "decision": "approved", "applicant_identity_link_id": "member", "applicant_receipt_id": applicantReceipt,
				},
			},
		}
		if _, err := database.db.ExecContext(ctx, `UPDATE agent_inbox SET batch_id=?,payload_json=? WHERE id=?`,
			turn.InboxBatchID, encodeJSON(payload), messageID); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want bool) {
		t.Helper()
		scope, err := database.ChannelDocumentWriteTurnScope(ctx, turn, binding)
		if scope.OwnerOnly || scope.WriteAllowed != want || err != nil {
			t.Fatalf("scope = %+v, %v; want write=%v", scope, err, want)
		}
		ids := scope.PermissionRequestIDs
		if (want && (len(ids) != 1 || ids[0] != request.ID)) || (!want && len(ids) != 0) {
			t.Fatalf("unexpected approval IDs: %v for write=%v", ids, want)
		}
	}
	setProvenance(request.ID, request.InboundReceiptID, "owner-id")
	check(false)
	if _, changed, err := database.ResolveTaskPermissionRequest(ctx, request.ID, "approved", "owner-id", "Owner", "", now); err != nil || !changed {
		t.Fatalf("failed to approve fixture: changed=%v err=%v", changed, err)
	}
	check(true)
	setProvenance("missing-request", request.InboundReceiptID, "owner-id")
	check(false)
	setProvenance(request.ID, "wrong-receipt", "owner-id")
	check(false)
	setProvenance(request.ID, request.InboundReceiptID, "wrong-owner")
	check(false)

	// Once the group is bound by a known route, the continuation must prove
	// it came in under that route. A record that never named its binding is
	// refused rather than guessed at, and one naming another binding is too.
	// (The approved path under a known route, where the applicant's receipt
	// is also on that route, is covered by the permission card tests.)
	binding.RouteID = "current-route"
	routeID = ""
	setProvenance(request.ID, request.InboundReceiptID, "owner-id")
	if scope, err := database.ChannelDocumentWriteTurnScope(ctx, turn, binding); err == nil || scope.WriteAllowed ||
		!strings.Contains(err.Error(), "旧记录没有记下绑定") {
		t.Fatalf("unproven provenance: scope=%+v err=%v", scope, err)
	}
	if _, err := database.ChannelDocumentTurnScope(ctx, turn, binding); err == nil {
		t.Fatal("reading under an unproven binding should be refused too")
	}
	routeID = "earlier-route"
	setProvenance(request.ID, request.InboundReceiptID, "owner-id")
	if scope, err := database.ChannelDocumentWriteTurnScope(ctx, turn, binding); err == nil || scope.WriteAllowed ||
		!strings.Contains(err.Error(), "does not match its active route") {
		t.Fatalf("provenance from another binding: scope=%+v err=%v", scope, err)
	}
	// Reading is held to the same contract: a record from another binding
	// is refused for reading too, and the refusal changes nothing on file.
	// The same record named for the current binding reads.
	var payloadBefore string
	if err := database.db.QueryRowContext(ctx, `SELECT payload_json FROM agent_inbox WHERE id=?`, messageID).Scan(&payloadBefore); err != nil {
		t.Fatal(err)
	}
	if ownerOnly, err := database.ChannelDocumentTurnScope(ctx, turn, binding); err == nil || ownerOnly ||
		!strings.Contains(err.Error(), "does not match its active route") {
		t.Fatalf("reading a record from another binding: ownerOnly=%v err=%v", ownerOnly, err)
	}
	var payloadAfter string
	if err := database.db.QueryRowContext(ctx, `SELECT payload_json FROM agent_inbox WHERE id=?`, messageID).Scan(&payloadAfter); err != nil {
		t.Fatal(err)
	}
	if payloadAfter != payloadBefore {
		t.Fatalf("a refused read changed the record: before=%s after=%s", payloadBefore, payloadAfter)
	}
	if approved, err := database.TaskPermissionRequest(ctx, request.ID); err != nil || approved.Status != "approved" {
		t.Fatalf("a refused read changed the approval: %+v err=%v", approved, err)
	}
	routeID = binding.RouteID
	setProvenance(request.ID, request.InboundReceiptID, "owner-id")
	if ownerOnly, err := database.ChannelDocumentTurnScope(ctx, turn, binding); err != nil || ownerOnly {
		t.Fatalf("reading under the current binding: ownerOnly=%v err=%v", ownerOnly, err)
	}
}
