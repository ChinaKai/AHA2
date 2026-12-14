package store

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// One Feishu group joined by the bots of two instances, both bound to the
// same Task, and a Turn holding a message of the same topic from each. A
// revoke that names no message cannot tell which instance's topic wake is
// meant, so it is refused with both messages instead of taking the newest;
// naming one revokes that instance's topic only.
func TestTopicWakeRevokeDoesNotGuessBetweenInstancesOfOneGroup(t *testing.T) {
	f := newMultiGroupFixture(t)
	const chatID = "oc_shared"
	for _, conversation := range []string{f.groupA1.ID, f.groupB1.ID} {
		if _, err := f.database.db.ExecContext(f.ctx, `UPDATE channel_conversations SET external_chat_id=? WHERE id=?`, chatID, conversation); err != nil {
			t.Fatal(err)
		}
	}
	f.groupA1.ExternalChatID, f.groupB1.ExternalChatID = chatID, chatID
	for _, conversation := range []string{f.groupA1.ID, f.groupB1.ID} {
		if _, err := f.bind(t, ChannelRouteBindInput{TaskID: f.taskOne.ID, ConversationID: conversation, RequireSharedContextAck: true, SharedContextAcknowledged: true}); err != nil {
			t.Fatal(err)
		}
	}
	round, turn := multiGroupTurn(t, f)
	receiptOf := func(inboxID string) string {
		t.Helper()
		var receiptID string
		if err := f.database.db.QueryRowContext(f.ctx, `SELECT json_extract(payload_json,'$.channel_receipt_id') FROM agent_inbox WHERE id=?`, inboxID).Scan(&receiptID); err != nil {
			t.Fatal(err)
		}
		return receiptID
	}
	receipts := map[string]string{}
	for _, name := range []string{"A", "B"} {
		group := f.groupA1
		if name == "B" {
			group = f.groupB1
		}
		inboxID := f.routedGroupMessage(t, round, group, "omt-1", "task_route", name+"：话题一")
		receiptID := receiptOf(inboxID)
		if _, err := f.database.db.ExecContext(f.ctx, `UPDATE channel_inbox_dedup SET normalized_payload_json=json_set(normalized_payload_json,'$.thread_id','omt-1') WHERE id=?`, receiptID); err != nil {
			t.Fatal(err)
		}
		if _, err := f.database.db.ExecContext(f.ctx, `UPDATE agent_inbox SET status='delivered_in_turn',delivered_turn_id=?,delivered_at=? WHERE id=?`,
			turn.ID, timeString(time.Now().UTC()), inboxID); err != nil {
			t.Fatal(err)
		}
		receipts[name] = receiptID
	}

	err := f.database.RevokeFeishuTopicWake(f.ctx, f.taskOne.ID, "main", turn.ID, chatID, "omt-1", "", "", time.Now().UTC())
	var routeErr *ChannelRouteError
	if !errors.As(err, &routeErr) || routeErr.Code != ChannelRouteErrorReceiptRequired ||
		!strings.Contains(err.Error(), receipts["A"]) || !strings.Contains(err.Error(), receipts["B"]) {
		t.Fatalf("unnamed revoke across two instances of one group: err=%v", err)
	}
	var revoked int
	if err := f.database.db.QueryRowContext(f.ctx, `SELECT COUNT(*) FROM channel_feishu_topic_revocations`).Scan(&revoked); err != nil || revoked != 0 {
		t.Fatalf("the refused revoke wrote %d revocations err=%v", revoked, err)
	}
	t.Logf("evidence unnamed channel_revoke_topic_wake, one group via two instances -> %s (lists both receipts), no revocation written", routeErr.Code)

	if err := f.database.RevokeFeishuTopicWake(f.ctx, f.taskOne.ID, "main", turn.ID, chatID, "omt-1", receipts["A"], "", time.Now().UTC()); err != nil {
		t.Fatalf("named revoke for instance A: %v", err)
	}
	var instanceID string
	if err := f.database.db.QueryRowContext(f.ctx, `SELECT instance_id FROM channel_feishu_topic_revocations WHERE chat_id=? AND thread_id='omt-1'`, chatID).Scan(&instanceID); err != nil || instanceID != f.instanceA.ID {
		t.Fatalf("named revoke went to %q err=%v, want instance A", instanceID, err)
	}
	t.Logf("evidence named channel_revoke_topic_wake receipt=A -> revocation for instance A only")
}
