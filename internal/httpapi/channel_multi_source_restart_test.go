package httpapi

import (
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// The service restarts in the middle of a Turn that holds group A, group B
// and the Owner private chat. Before the crash A got a progress note, B's
// first topic got its answer, the private chat had no answer yet and B's
// second topic had not reached the Turn.
//
// Inside AHA delivery is at least once: the Turn after the restart gets every
// one of those messages again, receipts unchanged. Outside it must not be:
//   - answering a message again with the same text queues nothing new, so the
//     channel never sees that answer twice (one outbox row, one provider uuid);
//   - A's final answer after its progress note still goes out (a different text
//     for the same message);
//   - the private chat and B's second topic are answered for the first time;
//   - each answer goes back to its own conversation and topic, and the status
//     cards show each message's own result.
func TestRestartMidTurnDoesNotSendAnAnswerTwice(t *testing.T) {
	h := newMultiSourceHarness(t)
	for _, conversationID := range []string{h.groupA.ID, h.privateChat.ConversationID, h.groupB.ID} {
		h.mustBind(h.work.ID, conversationID, "")
	}
	reply := func(h *multiSourceHarness, token, receiptID, message string) string {
		t.Helper()
		result := coreMCPCallTool(t, h.server.URL+"/api/v1/agent/channel/mcp", token, "channel_reply", map[string]any{"message": message, "inbound_receipt_id": receiptID})
		if result.IsError {
			t.Fatalf("reply %q: %#v", message, result)
		}
		return result.Text
	}

	receiptA := h.group(h.groupA, "a-1", "omt_a1", "A：跑回归")
	turn1 := h.nextTurn(h.work.ID)
	token1 := h.token(turn1)
	var live []domain.LiveInboxMessage
	var cursor int64
	receiptB1 := h.group(h.groupB, "b-1", "omt_b1", "B：版本号？")
	h.takeLive(token1, &cursor, &live, 1)
	receiptDM := h.private("dm-1", "私聊：结论发我")
	h.takeLive(token1, &cursor, &live, 2)
	reply(h, token1, receiptA.ID, "A 进度：已开始跑")
	reply(h, token1, receiptB1.ID, "B 答复：版本 1.2")
	receiptB2 := h.group(h.groupB, "b-2", "omt_b2", "B：另一个话题")
	waitForPendingReceipt(t, h, receiptB2.ID)

	names := map[string]string{receiptA.ID: "A", receiptB1.ID: "B1", receiptDM.ID: "DM", receiptB2.ID: "B2"}
	// The plugin sent A's note (the provider accepted it); B1's answer failed
	// for good. Everything else the plugin took is accepted too.
	leased, err := h.database.ClaimChannelDeliveries(h.ctx, h.instance.ID, 100, time.Now().UTC(), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	var deadB1 string
	for _, item := range leased {
		if names[fmt.Sprint(item.SemanticPayload["reply_to_receipt_id"])] == "B1" {
			deadB1 = item.ID
			err = h.database.NackChannelDelivery(h.ctx, h.instance.ID, item.ID, item.LeaseID, "provider_rejected", "confirmed_failure", 0, true, "", time.Now().UTC())
		} else {
			err = h.database.AckChannelDelivery(h.ctx, h.instance.ID, item.ID, item.LeaseID, "provider-"+item.ID, "", nil, time.Now().UTC())
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if deadB1 == "" {
		t.Fatalf("B1's answer was not among the claimed deliveries: %d", len(leased))
	}
	before := replyRows(t, h, names)
	t.Logf("evidence before the crash: outbox replies %v", before)

	// Crash and restart.
	h2 := h.restart()
	turn2 := h2.nextTurn(h.work.ID)
	token2 := h2.token(turn2)
	want := map[string]bool{receiptA.ID: true, receiptB1.ID: true, receiptDM.ID: true, receiptB2.ID: true}
	for attempt := 0; attempt < 20; attempt++ {
		receipts, err := h2.database.TurnChannelReceipts(h2.ctx, h.work.ID, turn2.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(receipts) == len(want) {
			break
		}
		wait := agentRequest(t, h2.server.URL+"/api/v1/agent/turn/inbox/wait", "POST", token2, map[string]any{"after_cursor": 0, "timeout_seconds": 1})
		wait.Body.Close()
	}
	receipts, err := h2.database.TurnChannelReceipts(h2.ctx, h.work.ID, turn2.ID)
	if err != nil || len(receipts) != len(want) {
		t.Fatalf("Turn after the restart holds %+v err=%v, want all four messages again", receipts, err)
	}
	t.Logf("evidence after the restart: Turn %s holds again %s", turn2.ID, receiptSources(receipts, names))

	// The model does not know what it already sent and answers everything.
	repeatA := reply(h2, token2, receiptA.ID, "A 进度：已开始跑")
	repeatB1 := reply(h2, token2, receiptB1.ID, "  B 答复：版本 1.2 ")
	t.Logf("evidence repeated answers: A=%q B1=%q", repeatA, repeatB1)
	if !strings.Contains(repeatA, "already given") || !strings.Contains(repeatA, "state delivered") ||
		!strings.Contains(repeatB1, "state dead_letter") || !strings.Contains(repeatB1, "Owner can resend") {
		t.Fatalf("repeated answers were not reported as such: A=%q B1=%q", repeatA, repeatB1)
	}
	for receiptID, message := range map[string]string{receiptA.ID: "A 最终：回归通过", receiptDM.ID: "私聊：结论是可以发布", receiptB2.ID: "B2 答复：收到"} {
		if result := reply(h2, token2, receiptID, message); result != "Reply queued for the channel." {
			t.Fatalf("new answer %q: %q", message, result)
		}
	}
	h2.executor.release <- struct{}{}
	waitForTaskStatus(t, h2.database, h.work.ID, domain.TaskWaitingUser)

	after := replyRows(t, h2, names)
	t.Logf("evidence after the restart: outbox replies %v", after)
	wantRows := map[string][]string{
		"A":  {"A 最终：回归通过", "A 进度：已开始跑"},
		"B1": {"B 答复：版本 1.2"},
		"DM": {"私聊：结论是可以发布"},
		"B2": {"B2 答复：收到"},
	}
	for name, texts := range wantRows {
		if strings.Join(after[name], "|") != strings.Join(texts, "|") {
			t.Errorf("%s outbox replies=%v, want %v", name, after[name], texts)
		}
	}

	// The failed answer still goes out when the Owner resends it.
	replay, err := h2.database.ReplayChannelDelivery(h2.ctx, deadB1, h.instance.ID, time.Now().UTC())
	if err != nil || replay.ReplayOfID != deadB1 || replay.ConversationID != h.groupB.ID {
		t.Fatalf("Owner resend of B1=%+v err=%v", replay, err)
	}

	// Each message's status card shows its own result.
	statuses := map[string]string{}
	for _, card := range h2.statusCards(h.work.ID) {
		if card.TurnID == turn2.ID {
			statuses[names[fmt.Sprint(card.Payload["inbound_receipt_id"])]] = fmt.Sprintf("%s:%s", card.Payload["message_status"], card.Payload["reply_message"])
		}
	}
	t.Logf("evidence Turn 2 status cards: %v", statuses)
	for _, name := range []string{"A", "B1", "DM", "B2"} {
		if !strings.HasPrefix(statuses[name], "replied:") {
			t.Errorf("Turn 2 card for %s=%q, want replied", name, statuses[name])
		}
	}
}

// replyRows lists the reply text of every outbox row per message, sorted.
// Each row is one send to the channel; the plugin sends it with a uuid made
// from the row's idempotency key, so a row resent after a crash is still one
// message on the provider side.
func replyRows(t *testing.T, h *multiSourceHarness, names map[string]string) map[string][]string {
	t.Helper()
	deliveries, err := h.database.ChannelDeliveries(h.ctx, h.instance.ID, 500)
	if err != nil {
		t.Fatal(err)
	}
	rows := map[string][]string{}
	for _, delivery := range deliveries {
		if delivery.SemanticPayload["kind"] != "agent_reply" {
			continue
		}
		name := names[fmt.Sprint(delivery.SemanticPayload["reply_to_receipt_id"])]
		if name == "" {
			continue
		}
		rows[name] = append(rows[name], fmt.Sprint(delivery.SemanticPayload["text"]))
	}
	for _, texts := range rows {
		sort.Strings(texts)
	}
	return rows
}

// waitForPendingReceipt waits until a channel message is queued for the
// Task's Main, as a message that arrived but was never taken.
func waitForPendingReceipt(t *testing.T, h *multiSourceHarness, receiptID string) {
	t.Helper()
	for attempt := 0; attempt < 100; attempt++ {
		items, err := h.database.PendingAgentInbox(h.ctx, h.work.ID, "main")
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range items {
			if item.Payload["channel_receipt_id"] == receiptID {
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("message %s was not queued", receiptID)
}

// A reply's request ID names the message, text, attachments and @s, not the
// Turn, so the same answer given in two Turns is one reply.
func TestChannelMCPRequestIDNamesTheReplyNotTheTurn(t *testing.T) {
	base := channelMCPRequestID("receipt-1", "版本 1.2", []string{"att-b", "att-a"}, []string{"bob"})
	for name, other := range map[string]string{
		"spaces and order": channelMCPRequestID("receipt-1", " 版本 1.2 ", []string{"att-a", "att-b", "att-a"}, []string{"bob"}),
	} {
		if other != base {
			t.Fatalf("%s changed the request ID", name)
		}
	}
	for name, other := range map[string]string{
		"another message":    channelMCPRequestID("receipt-2", "版本 1.2", []string{"att-b", "att-a"}, []string{"bob"}),
		"another text":       channelMCPRequestID("receipt-1", "版本 1.3", []string{"att-b", "att-a"}, []string{"bob"}),
		"other attachments":  channelMCPRequestID("receipt-1", "版本 1.2", []string{"att-a"}, []string{"bob"}),
		"other people to @":  channelMCPRequestID("receipt-1", "版本 1.2", []string{"att-b", "att-a"}, nil),
		"attachment as an @": channelMCPRequestID("receipt-1", "版本 1.2", []string{"att-b", "att-a", "bob"}, nil),
	} {
		if other == base {
			t.Fatalf("%s kept the request ID", name)
		}
	}
}
