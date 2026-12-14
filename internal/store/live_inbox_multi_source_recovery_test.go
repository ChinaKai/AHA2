package store

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// A normal Task bound to group A1, the Owner private chat and group B1. The
// Turn started from A1, topic T1; B1, a second topic of A1, the private chat
// and the Web then arrive. A failed injection gives every message back in
// arrival order and the next claim takes the same messages once each; a
// partly failed injection returns only the failed ones, which the
// model-driven wait then takes. A restart in the middle loses none of them:
// the starting message and every live one are pending again with their own
// receipt, and the Turn that continues holds all four sources, so a reply
// must still name its message.
func TestLiveInboxMultiSourceRollbackAndRestart(t *testing.T) {
	f := newMultiGroupFixture(t)
	for i, conversation := range []domain.ChannelConversation{f.groupA1, f.privateA, f.groupB1} {
		if _, err := f.bind(t, ChannelRouteBindInput{TaskID: f.taskOne.ID, ConversationID: conversation.ID, SharedContextAcknowledged: i > 0, RequireSharedContextAck: true}); err != nil {
			t.Fatal(err)
		}
	}
	round, turn := multiGroupTurn(t, f)
	start := f.routedGroupMessage(t, round, f.groupA1, "omt-1", "task_route", "A1 长任务")
	// The starting batch, as ClaimInboxAndCreateTurn leaves it.
	if _, err := f.database.db.ExecContext(f.ctx, `UPDATE agent_inbox SET status='claimed',batch_id=? WHERE id=?`, turn.InboxBatchID, start); err != nil {
		t.Fatal(err)
	}
	b1 := f.routedGroupMessage(t, round, f.groupB1, "omt-1", "task_route", "B1 短问题")
	a1Topic2 := f.routedGroupMessage(t, round, f.groupA1, "omt-2", "task_route", "A1 新话题")
	dm := f.routedOwnerMessage(t, round, f.privateA, "", "task_route", "私聊短问题")
	web := f.insertInbox(t, round, "owner_message", map[string]any{"source": domain.OwnerWebMessageSource}, "Web 补充")
	arrival := []string{b1, a1Topic2, dm, web}

	type row struct {
		status, turnID, receiptID string
		attempts                  int
	}
	rows := func() map[string]row {
		t.Helper()
		result := map[string]row{}
		query, err := f.database.db.QueryContext(f.ctx, `
			SELECT id,status,delivered_turn_id,COALESCE(json_extract(payload_json,'$.channel_receipt_id'),''),recovery_attempts
			FROM agent_inbox WHERE task_id=?`, f.taskOne.ID)
		if err != nil {
			t.Fatal(err)
		}
		defer query.Close()
		for query.Next() {
			var id string
			var value row
			if err := query.Scan(&id, &value.status, &value.turnID, &value.receiptID, &value.attempts); err != nil {
				t.Fatal(err)
			}
			result[id] = value
		}
		return result
	}
	receipts := map[string]string{}
	for id, value := range rows() {
		receipts[id] = value.receiptID
	}
	ids := func(items []domain.AgentInboxItem) []string {
		out := make([]string, 0, len(items))
		for _, item := range items {
			out = append(out, item.ID)
		}
		return out
	}
	inject := func() []string {
		t.Helper()
		items, err := f.database.ClaimOwnerInboxForLiveInjection(f.ctx, f.taskOne.ID, "main", round.ID, turn.ID, 20)
		if err != nil {
			t.Fatal(err)
		}
		return ids(items)
	}
	ack := func(delivered bool, ids ...string) {
		t.Helper()
		if count, err := f.database.AckLiveInboxForTurn(f.ctx, f.taskOne.ID, "main", turn.ID, ids, delivered, time.Now().UTC()); err != nil || count != len(ids) {
			t.Fatalf("ack delivered=%v %v: count=%d err=%v", delivered, ids, count, err)
		}
	}

	// 1. The whole injection fails: every message is back, in order.
	if claimed := inject(); !slices.Equal(claimed, arrival) {
		t.Fatalf("first claim=%v, want %v", claimed, arrival)
	}
	ack(false, arrival...)
	for _, id := range arrival {
		if value := rows()[id]; value.status != "pending" || value.turnID != "" || value.attempts != 1 || value.receiptID != receipts[id] {
			t.Fatalf("after a failed injection %s=%+v", id, value)
		}
	}
	// 2. The re-claim takes the same messages once each; B1 and the private
	// chat reach the model, the A1 topic and the Web message fail again.
	if claimed := inject(); !slices.Equal(claimed, arrival) {
		t.Fatalf("re-claim=%v, want %v", claimed, arrival)
	}
	if again := inject(); len(again) != 0 {
		t.Fatalf("a claimed message was claimed twice: %v", again)
	}
	ack(true, b1, dm)
	ack(false, a1Topic2, web)
	// 3. The model-driven wait takes only the two that failed, in order.
	waited, err := f.database.ClaimOwnerInboxForTurn(f.ctx, f.taskOne.ID, "main", round.ID, turn.ID, 0, 20)
	if err != nil || !slices.Equal(ids(waited), []string{a1Topic2, web}) {
		t.Fatalf("wait after a partial failure=%v err=%v", ids(waited), err)
	}
	for _, id := range arrival {
		if value := rows()[id]; value.status != "delivered_in_turn" || value.turnID != turn.ID || value.receiptID != receipts[id] {
			t.Fatalf("before the restart %s=%+v", id, value)
		}
	}
	before, err := f.database.TurnChannelReceipts(f.ctx, f.taskOne.ID, turn.ID)
	if err != nil || len(before) != 4 {
		t.Fatalf("Turn receipts before the restart=%+v err=%v", before, err)
	}

	// 4. The service restarts mid-Turn.
	result, err := f.database.RecoverInterrupted(f.ctx, time.Now().UTC())
	if err != nil || result.Turns != 1 {
		t.Fatalf("recover=%+v err=%v", result, err)
	}
	after := rows()
	for _, id := range append([]string{start}, arrival...) {
		if value := after[id]; value.status != "pending" || value.turnID != "" || value.receiptID != receipts[id] {
			t.Fatalf("after the restart %s=%+v", id, value)
		}
	}
	if len(after) != 5 {
		t.Fatalf("inbox rows after the restart=%d, want 5", len(after))
	}

	// 5. The Turn that continues takes every message back, in arrival order.
	pending, err := f.database.PendingAgentInbox(f.ctx, f.taskOne.ID, "main")
	if err != nil || !slices.Equal(ids(pending), append([]string{start}, arrival...)) {
		t.Fatalf("pending after the restart=%v err=%v", ids(pending), err)
	}
	next := domain.Turn{
		ID: domain.NewID("turn"), TaskID: f.taskOne.ID, RoundID: round.ID, AgentID: "main", InputMessageID: turn.InputMessageID,
		Status: domain.TurnQueued, RuntimeConfigSnapshotID: f.taskOne.RuntimeConfigSnapshotID,
		InboxBatchID: domain.NewID("batch"), Attempt: 2, Required: true, QueuedAt: time.Now().UTC(),
	}
	if _, err := f.database.db.ExecContext(f.ctx, `UPDATE task_rounds SET status='running',finished_at='' WHERE id=?`, round.ID); err != nil {
		t.Fatal(err)
	}
	next, claimed, err := f.database.ClaimInboxAndCreateTurn(f.ctx, next, pending, func([]domain.AgentInboxItem) (domain.Turn, error) { return next, nil })
	if err != nil || len(claimed) != 5 {
		t.Fatalf("continuing Turn claimed %d err=%v", len(claimed), err)
	}
	continued, err := f.database.TurnChannelReceipts(f.ctx, f.taskOne.ID, next.ID)
	if err != nil || len(continued) != 4 {
		t.Fatalf("continuing Turn receipts=%+v err=%v", continued, err)
	}
	sources := map[string][2]string{}
	for _, receipt := range continued {
		sources[receipt.ReceiptID] = [2]string{receipt.ConversationID, receipt.ThreadID}
	}
	want := map[string][2]string{
		receipts[start]: {f.groupA1.ID, "omt-1"}, receipts[b1]: {f.groupB1.ID, "omt-1"},
		receipts[a1Topic2]: {f.groupA1.ID, "omt-2"}, receipts[dm]: {f.privateA.ID, ""},
	}
	for receiptID, source := range want {
		if sources[receiptID] != source {
			t.Fatalf("continuing Turn sources=%v, want %v", sources, want)
		}
		replyContext, err := f.database.ChannelContextForReceipt(f.ctx, f.taskOne.ID, next.ID, receiptID)
		if err != nil || replyContext["conversation_id"] != source[0] || stringValue(replyContext["thread_id"]) != source[1] {
			t.Fatalf("reply context for %v=%v err=%v", source, replyContext, err)
		}
	}
	var routeError *ChannelRouteError
	if err := TurnChannelSourcesError(continued); !errors.As(err, &routeError) || routeError.Code != "channel_receipt_required" || len(routeError.Targets) != 4 {
		t.Fatalf("an unnamed reply in the continuing Turn=%v", err)
	}
}
