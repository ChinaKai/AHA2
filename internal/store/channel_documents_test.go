package store

import (
	"context"
	"path/filepath"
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
	setProvenance := func(id, applicantReceipt, decider string) {
		t.Helper()
		payload := map[string]any{
			"channel_receipt_id": "card-receipt",
			"channel_context": map[string]any{
				"inbound_receipt_id": "card-receipt", "instance_id": binding.InstanceID, "conversation_id": binding.ConversationID,
				"actor": map[string]any{"identity_link_id": decider, "role": "owner"},
				"route": map[string]any{"mode": "task_route", "target_task_id": task.ID},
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
}
