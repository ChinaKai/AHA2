package store

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// One Turn of a normal Task holds messages from group A1, group A2 (same
// instance and name), the Owner private chat and the Web. Document access
// follows the message a call names: its conversation's binding, judged as if
// that conversation were alone in the Turn. Without a name the Turn is
// refused with its receipts instead of falling back to the starting group or
// the latest private-chat message. An approval for A2's member lets only A2's
// request write; it does not lift A1's member, and the Owner's private chat
// and Web input do not lift either group.
func TestDocumentAccessFollowsTheNamedMessageInAMixedTurn(t *testing.T) {
	f := newMultiGroupFixture(t)
	for index, conversation := range []domain.ChannelConversation{f.groupA1, f.privateA, f.groupA2} {
		if _, err := f.bind(t, ChannelRouteBindInput{TaskID: f.taskOne.ID, ConversationID: conversation.ID, SharedContextAcknowledged: index > 0, RequireSharedContextAck: true}); err != nil {
			t.Fatal(err)
		}
	}
	route := func(conversation domain.ChannelConversation) domain.ChannelTaskRoute {
		t.Helper()
		active, err := f.database.ActiveChannelTaskRoute(f.ctx, conversation.ID)
		if err != nil {
			t.Fatal(err)
		}
		return active
	}
	round, turn := multiGroupTurn(t, f)
	turn.TaskID, turn.AgentID = f.taskOne.ID, "main"
	deliver := func(id string, batch bool) {
		t.Helper()
		batchID := ""
		if batch {
			batchID = turn.InboxBatchID
		}
		if _, err := f.database.db.ExecContext(f.ctx, `UPDATE agent_inbox SET status='delivered_in_turn',batch_id=CASE WHEN ?<>'' THEN ? ELSE batch_id END,delivered_turn_id=?,delivered_at=? WHERE id=?`,
			batchID, batchID, turn.ID, timeString(time.Now().UTC()), id); err != nil {
			t.Fatal(err)
		}
	}
	receiptOf := func(inboxID string) string {
		t.Helper()
		var receiptID string
		if err := f.database.db.QueryRowContext(f.ctx, `SELECT json_extract(payload_json,'$.channel_receipt_id') FROM agent_inbox WHERE id=?`, inboxID).Scan(&receiptID); err != nil {
			t.Fatal(err)
		}
		return receiptID
	}
	a1 := f.routedGroupMessage(t, round, f.groupA1, "omt-1", "task_route", "A1 请改文档")
	deliver(a1, true)

	// Only A1 so far: the unnamed call keeps the single-source binding.
	binding, err := f.database.ChannelDocumentRoute(f.ctx, f.taskOne.ID, turn)
	if err != nil || binding.ConversationID != f.groupA1.ID || binding.Selected {
		t.Fatalf("single-source binding=%+v err=%v", binding, err)
	}

	a2 := f.routedGroupMessage(t, round, f.groupA2, "omt-9", "task_route", "A2 请改文档")
	dm := f.routedOwnerMessage(t, round, f.privateA, "", "task_route", "私聊：读一下文档")
	web := f.insertInbox(t, round, "owner_message", map[string]any{"source": domain.OwnerWebMessageSource}, "Web：读一下文档")
	pendingA2 := f.routedGroupMessage(t, round, f.groupA2, "omt-9", "task_route", "A2 还没领取")
	deliver(a2, false)
	deliver(dm, false)
	deliver(web, false)

	// The A2 member's request was approved by the Owner on a card; the
	// continuation arrives in this Turn too.
	now := time.Now().UTC()
	request := domain.TaskPermissionRequest{
		ID: "a2-doc-request", TaskID: f.taskOne.ID, TurnID: turn.ID, InboundReceiptID: receiptOf(a2),
		ChannelInstanceID: f.groupA2.InstanceID, ChannelConversationID: f.groupA2.ID,
		ApplicantIdentityLinkID: "identity-participant", Status: "pending", CreatedAt: now, UpdatedAt: now,
		Action: "写文档", Scope: "a2.docx",
	}
	if err := f.database.CreateTaskPermissionRequest(f.ctx, request); err != nil {
		t.Fatal(err)
	}
	if _, changed, err := f.database.ResolveTaskPermissionRequest(f.ctx, request.ID, "approved", "identity-owner", "Owner", "", now); err != nil || !changed {
		t.Fatalf("approve: changed=%v err=%v", changed, err)
	}
	continuationContext := f.channelContext(t, f.groupA2, "omt-9", "task_route", "a2-card-receipt", true)
	continuationContext["permission_request"] = map[string]any{
		"id": request.ID, "decision": "approved", "applicant_identity_link_id": "identity-participant", "applicant_receipt_id": request.InboundReceiptID,
	}
	deliver(f.insertInbox(t, round, "owner_message", map[string]any{"channel_receipt_id": "a2-card-receipt", "channel_context": continuationContext}, "批准"), false)

	// Unnamed: refused with the receipts, not the starting group.
	_, err = f.database.ChannelDocumentRoute(f.ctx, f.taskOne.ID, turn)
	var routeErr *ChannelRouteError
	if !errors.As(err, &routeErr) || routeErr.Code != ChannelRouteErrorReceiptRequired {
		t.Fatalf("unnamed mixed-Turn document route err=%v", err)
	}
	for _, receiptID := range []string{receiptOf(a1), receiptOf(a2), receiptOf(dm)} {
		if !strings.Contains(err.Error(), receiptID) {
			t.Fatalf("refusal does not list %s: %v", receiptID, err)
		}
	}
	if strings.Contains(err.Error(), receiptOf(pendingA2)) {
		t.Fatalf("refusal lists a message the Turn has not taken: %v", err)
	}

	type outcome struct {
		conversation string
		read         bool
		ownerOnly    bool
		write        bool
		approvals    int
	}
	access := func(receiptID string) (outcome, error) {
		t.Helper()
		binding, err := f.database.ChannelDocumentRouteForReceipt(f.ctx, f.taskOne.ID, turn, receiptID)
		if err != nil {
			return outcome{}, err
		}
		ownerOnly, readErr := f.database.ChannelDocumentTurnScope(f.ctx, turn, binding)
		scope, writeErr := f.database.ChannelDocumentWriteTurnScope(f.ctx, turn, binding)
		if readErr != nil || writeErr != nil {
			return outcome{}, errors.Join(readErr, writeErr)
		}
		if !binding.Selected || binding.RouteID != route(conversationByID(f, binding.ConversationID)).ID {
			t.Fatalf("named binding=%+v", binding)
		}
		return outcome{binding.ConversationID, true, ownerOnly, scope.WriteAllowed, len(scope.PermissionRequestIDs)}, nil
	}
	for _, check := range []struct {
		name    string
		receipt string
		want    outcome
	}{
		// A1's member has no approval: read in A1's binding, no write.
		{"A1 member", receiptOf(a1), outcome{f.groupA1.ID, true, false, false, 0}},
		// A2's member was approved in this Turn: A2 may write, under that approval.
		{"A2 member", receiptOf(a2), outcome{f.groupA2.ID, true, false, true, 1}},
		// The Owner's private chat writes as the Owner in its own binding;
		// it is not an Owner Web Turn, so no other instance.
		{"private chat", receiptOf(dm), outcome{f.privateA.ID, true, false, true, 0}},
	} {
		got, err := access(check.receipt)
		if err != nil || got != check.want {
			t.Fatalf("%s: access=%+v err=%v, want %+v", check.name, got, err, check.want)
		}
		t.Logf("evidence channel_doc access source=%s receipt=%s -> conversation=%s read=%v cross_instance=%v write=%v approvals=%d",
			check.name, check.receipt, got.conversation, got.read, got.ownerOnly, got.write, got.approvals)
	}
	// A message the Turn has not taken, or one that is not a receipt at all,
	// names nothing.
	for _, receiptID := range []string{receiptOf(pendingA2), "a2-card-receipt-unknown", "channel_inbox_missing"} {
		if _, err := f.database.ChannelDocumentRouteForReceipt(f.ctx, f.taskOne.ID, turn, receiptID); err == nil {
			t.Fatalf("receipt %s outside the Turn was accepted", receiptID)
		}
	}
	// A2 is unbound mid-Turn: its message no longer grants anything, and A1
	// is unaffected.
	if err := f.database.ExitOwnerChannelTaskRoute(f.ctx, route(f.groupA2).ID, f.taskOne.ID, now); err != nil {
		t.Fatal(err)
	}
	if got, err := access(receiptOf(a2)); err == nil {
		t.Fatalf("an unbound group's message still grants %+v", got)
	}
	if got, err := access(receiptOf(a1)); err != nil || got != (outcome{f.groupA1.ID, true, false, false, 0}) {
		t.Fatalf("A1 after A2 was unbound: %+v err=%v", got, err)
	}
}

func conversationByID(f *multiGroupFixture, id string) domain.ChannelConversation {
	for _, conversation := range []domain.ChannelConversation{f.groupA1, f.groupA2, f.groupB1, f.privateA, f.privateB} {
		if conversation.ID == id {
			return conversation
		}
	}
	return domain.ChannelConversation{}
}

// One group, three topics in one Turn: the Owner asks in topic 1, a member
// asks in topic 2, another member asks in topic 3 and the Owner approved
// that request on a card. A document call that names a message is judged by
// that message's sender, topic and the approval tied to it: the Owner's
// write is not held back by a member in another topic, the topic-2 member
// still needs an approval, and the topic-3 approval covers only topic 3.
// Without a name the topics are several sources and the call is refused
// with their receipts.
func TestDocumentAccessFollowsTheNamedTopicInOneGroup(t *testing.T) {
	f := newMultiGroupFixture(t)
	if _, err := f.bind(t, ChannelRouteBindInput{TaskID: f.taskOne.ID, ConversationID: f.groupA1.ID, RequireSharedContextAck: true}); err != nil {
		t.Fatal(err)
	}
	round, turn := multiGroupTurn(t, f)
	turn.TaskID, turn.AgentID = f.taskOne.ID, "main"
	deliver := func(id string) {
		t.Helper()
		if _, err := f.database.db.ExecContext(f.ctx, `UPDATE agent_inbox SET status='delivered_in_turn',delivered_turn_id=?,delivered_at=? WHERE id=?`,
			turn.ID, timeString(time.Now().UTC()), id); err != nil {
			t.Fatal(err)
		}
	}
	receiptOf := func(inboxID string) string {
		t.Helper()
		var receiptID string
		if err := f.database.db.QueryRowContext(f.ctx, `SELECT json_extract(payload_json,'$.channel_receipt_id') FROM agent_inbox WHERE id=?`, inboxID).Scan(&receiptID); err != nil {
			t.Fatal(err)
		}
		return receiptID
	}
	ownerReceipt := "owner-topic-1"
	owner := f.insertInbox(t, round, "owner_message", map[string]any{
		"channel_receipt_id": ownerReceipt, "channel_context": f.channelContext(t, f.groupA1, "omt-1", "task_route", ownerReceipt, true),
	}, "Owner：把文档第一段改掉")
	member := f.routedGroupMessage(t, round, f.groupA1, "omt-2", "task_route", "成员：顺便把第二段也改了")
	approved := f.routedGroupMessage(t, round, f.groupA1, "omt-3", "task_route", "成员：我要改第三段")
	for _, id := range []string{owner, member, approved} {
		deliver(id)
	}
	now := time.Now().UTC()
	request := domain.TaskPermissionRequest{
		ID: "topic-3-request", TaskID: f.taskOne.ID, TurnID: turn.ID, InboundReceiptID: receiptOf(approved),
		ChannelInstanceID: f.groupA1.InstanceID, ChannelConversationID: f.groupA1.ID,
		ApplicantIdentityLinkID: "identity-participant", Status: "pending", CreatedAt: now, UpdatedAt: now, Action: "写文档", Scope: "第三段",
	}
	if err := f.database.CreateTaskPermissionRequest(f.ctx, request); err != nil {
		t.Fatal(err)
	}
	if _, changed, err := f.database.ResolveTaskPermissionRequest(f.ctx, request.ID, "approved", "identity-owner", "Owner", "", now); err != nil || !changed {
		t.Fatalf("approve: changed=%v err=%v", changed, err)
	}
	cardContext := f.channelContext(t, f.groupA1, "omt-3", "task_route", "topic-3-card", true)
	cardContext["permission_request"] = map[string]any{
		"id": request.ID, "decision": "approved", "applicant_identity_link_id": "identity-participant", "applicant_receipt_id": request.InboundReceiptID,
	}
	deliver(f.insertInbox(t, round, "owner_message", map[string]any{"channel_receipt_id": "topic-3-card", "channel_context": cardContext}, "批准"))

	// Unnamed: three topics are three sources.
	_, err := f.database.ChannelDocumentRoute(f.ctx, f.taskOne.ID, turn)
	var routeErr *ChannelRouteError
	if !errors.As(err, &routeErr) || routeErr.Code != ChannelRouteErrorReceiptRequired {
		t.Errorf("unnamed call with three topics of one group: err=%v, want channel_receipt_required", err)
	} else {
		for _, receiptID := range []string{ownerReceipt, receiptOf(member), receiptOf(approved)} {
			if !strings.Contains(err.Error(), receiptID) {
				t.Fatalf("refusal does not list %s: %v", receiptID, err)
			}
		}
		t.Logf("evidence unnamed document call, one group three topics: %s", routeErr.Code)
	}

	type outcome struct {
		write     bool
		approvals int
	}
	for _, check := range []struct {
		name    string
		receipt string
		want    outcome
	}{
		{"Owner, topic 1", ownerReceipt, outcome{true, 0}},
		{"member, topic 2", receiptOf(member), outcome{false, 0}},
		{"approved member, topic 3", receiptOf(approved), outcome{true, 1}},
		{"approval card, topic 3", "topic-3-card", outcome{true, 1}},
	} {
		binding, err := f.database.ChannelDocumentRouteForReceipt(f.ctx, f.taskOne.ID, turn, check.receipt)
		if err != nil {
			t.Fatalf("%s: %v", check.name, err)
		}
		if _, err := f.database.ChannelDocumentTurnScope(f.ctx, turn, binding); err != nil {
			t.Fatalf("%s read scope: %v", check.name, err)
		}
		scope, err := f.database.ChannelDocumentWriteTurnScope(f.ctx, turn, binding)
		got := outcome{scope.WriteAllowed, len(scope.PermissionRequestIDs)}
		if err != nil || got != check.want {
			t.Errorf("%s: write=%+v err=%v, want %+v", check.name, got, err, check.want)
			continue
		}
		t.Logf("evidence channel_doc access %s receipt=%s -> read=true write=%v approvals=%d", check.name, check.receipt, got.write, got.approvals)
	}

	// Control: a member without approval in the Owner's own topic still holds
	// the Owner's write back, as it always did for one conversation.
	deliver(f.routedGroupMessage(t, round, f.groupA1, "omt-1", "task_route", "成员：我也在话题一里"))
	binding, err := f.database.ChannelDocumentRouteForReceipt(f.ctx, f.taskOne.ID, turn, ownerReceipt)
	if err != nil {
		t.Fatal(err)
	}
	scope, err := f.database.ChannelDocumentWriteTurnScope(f.ctx, turn, binding)
	if err != nil || scope.WriteAllowed {
		t.Fatalf("Owner with an unapproved member in the same topic: scope=%+v err=%v", scope, err)
	}
	t.Logf("evidence channel_doc access Owner, topic 1 with an unapproved member in topic 1 -> write=false")
}

// A member's request in a topic and the Owner's approval card for it in the
// same Turn are one source: the card's continuation has no topic of its own.
// An unnamed document call then acts for that topic as before. A second
// topic makes the Turn ambiguous again.
func TestDocumentApprovalCardCountsAsItsRequestsTopic(t *testing.T) {
	f := newMultiGroupFixture(t)
	if _, err := f.bind(t, ChannelRouteBindInput{TaskID: f.taskOne.ID, ConversationID: f.groupA1.ID, RequireSharedContextAck: true}); err != nil {
		t.Fatal(err)
	}
	round, turn := multiGroupTurn(t, f)
	turn.TaskID, turn.AgentID = f.taskOne.ID, "main"
	deliver := func(id string) {
		t.Helper()
		if _, err := f.database.db.ExecContext(f.ctx, `UPDATE agent_inbox SET status='delivered_in_turn',delivered_turn_id=?,delivered_at=? WHERE id=?`,
			turn.ID, timeString(time.Now().UTC()), id); err != nil {
			t.Fatal(err)
		}
	}
	member := f.routedGroupMessage(t, round, f.groupA1, "omt-3", "task_route", "成员：我要改第三段")
	deliver(member)
	var memberReceipt string
	if err := f.database.db.QueryRowContext(f.ctx, `SELECT json_extract(payload_json,'$.channel_receipt_id') FROM agent_inbox WHERE id=?`, member).Scan(&memberReceipt); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	request := domain.TaskPermissionRequest{
		ID: "card-topic-request", TaskID: f.taskOne.ID, TurnID: turn.ID, InboundReceiptID: memberReceipt,
		ChannelInstanceID: f.groupA1.InstanceID, ChannelConversationID: f.groupA1.ID,
		ApplicantIdentityLinkID: "identity-participant", Status: "pending", CreatedAt: now, UpdatedAt: now, Action: "写文档", Scope: "第三段",
	}
	if err := f.database.CreateTaskPermissionRequest(f.ctx, request); err != nil {
		t.Fatal(err)
	}
	if _, changed, err := f.database.ResolveTaskPermissionRequest(f.ctx, request.ID, "approved", "identity-owner", "Owner", "", now); err != nil || !changed {
		t.Fatalf("approve: changed=%v err=%v", changed, err)
	}
	cardContext := f.channelContext(t, f.groupA1, "", "task_route", "card-topic-card", true)
	cardContext["permission_request"] = map[string]any{
		"id": request.ID, "decision": "approved", "applicant_identity_link_id": "identity-participant", "applicant_receipt_id": memberReceipt,
	}
	deliver(f.insertInbox(t, round, "owner_message", map[string]any{"channel_receipt_id": "card-topic-card", "channel_context": cardContext}, "批准"))

	binding, err := f.database.ChannelDocumentRoute(f.ctx, f.taskOne.ID, turn)
	if err != nil {
		t.Fatalf("unnamed call with a request and its approval card: %v", err)
	}
	scope, err := f.database.ChannelDocumentWriteTurnScope(f.ctx, turn, binding)
	if err != nil || !scope.WriteAllowed || len(scope.PermissionRequestIDs) != 1 {
		t.Fatalf("unnamed write with a request and its approval card: scope=%+v err=%v", scope, err)
	}
	t.Logf("evidence unnamed document call, request in omt-3 + its approval card -> write=true approvals=1")

	deliver(f.routedGroupMessage(t, round, f.groupA1, "omt-4", "task_route", "成员：另一个话题"))
	_, err = f.database.ChannelDocumentRoute(f.ctx, f.taskOne.ID, turn)
	var routeErr *ChannelRouteError
	if !errors.As(err, &routeErr) || routeErr.Code != ChannelRouteErrorReceiptRequired {
		t.Fatalf("unnamed call after a second topic joined: %v", err)
	}
	t.Logf("evidence unnamed document call after omt-4 joined -> %s", routeErr.Code)
}
