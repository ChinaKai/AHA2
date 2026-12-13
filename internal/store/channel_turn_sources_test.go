package store

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// A call without a receipt falls back to the Turn's channel context only while
// every channel message the Turn took comes from one conversation and topic.
// Follow-ups in the same topic keep the default; a new topic of the same
// group, another group or the private chat make it ambiguous, and the refusal
// lists every receipt. Messages still waiting in the inbox do not count until
// the Turn takes them.
func TestTurnChannelSourcesNeedAReceiptOnlyWhenTheyDiffer(t *testing.T) {
	f := newMultiGroupFixture(t)
	for i, conversation := range []ChannelRouteBindInput{
		{ConversationID: f.groupA1.ID}, {ConversationID: f.privateA.ID}, {ConversationID: f.groupB1.ID},
	} {
		conversation.TaskID, conversation.SharedContextAcknowledged, conversation.RequireSharedContextAck = f.taskOne.ID, i > 0, true
		if _, err := f.bind(t, conversation); err != nil {
			t.Fatal(err)
		}
	}
	round, turn := multiGroupTurn(t, f)
	deliver := func(ids ...string) {
		t.Helper()
		for _, id := range ids {
			if _, err := f.database.db.ExecContext(f.ctx, `UPDATE agent_inbox SET status='delivered_in_turn',delivered_turn_id=?,delivered_at=? WHERE id=?`, turn.ID, timeString(time.Now().UTC()), id); err != nil {
				t.Fatal(err)
			}
		}
	}
	sources := func() ([]TurnChannelReceipt, error) {
		t.Helper()
		receipts, err := f.database.TurnChannelReceipts(f.ctx, f.taskOne.ID, turn.ID)
		if err != nil {
			t.Fatal(err)
		}
		return receipts, TurnChannelSourcesError(receipts)
	}
	if receipts, err := sources(); len(receipts) != 0 || err != nil {
		t.Fatalf("empty Turn receipts=%v err=%v", receipts, err)
	}
	start := f.routedGroupMessage(t, round, f.groupA1, "omt-1", "task_route", "A1 开始")
	if _, err := f.database.db.ExecContext(f.ctx, `UPDATE agent_inbox SET status='delivered_in_turn',batch_id=?,delivered_turn_id=?,delivered_at=? WHERE id=?`, turn.InboxBatchID, turn.ID, timeString(time.Now().UTC()), start); err != nil {
		t.Fatal(err)
	}
	deliver(f.routedGroupMessage(t, round, f.groupA1, "omt-1", "task_route", "A1 追问"))
	// Still waiting: neither counts yet.
	pendingTopic := f.routedGroupMessage(t, round, f.groupA1, "omt-2", "task_route", "A1 新话题")
	pendingDM := f.routedOwnerMessage(t, round, f.privateA, "", "task_route", "私聊")
	if receipts, err := sources(); len(receipts) != 2 || err != nil {
		t.Fatalf("one topic receipts=%d err=%v", len(receipts), err)
	}

	deliver(pendingTopic)
	receipts, err := sources()
	var routeErr *ChannelRouteError
	if !errors.As(err, &routeErr) || routeErr.Code != ChannelRouteErrorReceiptRequired || len(routeErr.Targets) != 3 {
		t.Fatalf("a new topic of the same group: receipts=%d err=%v", len(receipts), err)
	}
	if routeErr.Targets[2].ThreadID != "omt-2" || routeErr.Targets[2].ConversationID != f.groupA1.ID || routeErr.Targets[2].ReceiptID != receipts[2].ReceiptID {
		t.Fatalf("new topic target=%+v", routeErr.Targets[2])
	}
	deliver(pendingDM, f.routedGroupMessage(t, round, f.groupB1, "omt-1", "task_route", "B1"))
	receipts, err = sources()
	if !errors.As(err, &routeErr) || len(routeErr.Targets) != 5 {
		t.Fatalf("private chat and another group: receipts=%d err=%v", len(receipts), err)
	}
	for index, receipt := range receipts {
		if routeErr.Targets[index].ReceiptID != receipt.ReceiptID || !strings.Contains(err.Error(), receipt.ReceiptID) {
			t.Fatalf("refusal target %d=%+v, receipt %+v", index, routeErr.Targets[index], receipt)
		}
	}
	if receipts[3].Endpoint != "assistant_dm" || receipts[3].ActorRole != "owner" || receipts[4].ConversationID != f.groupB1.ID || receipts[4].ActorRole != "participant" {
		t.Fatalf("receipt sources=%+v", receipts)
	}
	// Another Turn of the same Task does not see these receipts.
	if other, err := f.database.TurnChannelReceipts(f.ctx, f.taskOne.ID, "turn-other"); err != nil || len(other) != 0 {
		t.Fatalf("another Turn receipts=%v err=%v", other, err)
	}
}
