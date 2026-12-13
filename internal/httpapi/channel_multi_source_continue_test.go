package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

// A normal Task bound to group A, the Owner private chat and group B (both
// groups named 研发群). Turn 1 answers A, closes B's topic without a reply
// and answers the private chat, then ends. Afterwards the private chat, B's
// closed topic and A's topic write again: the Task picks all three up in its
// next Turn, each keeps its own receipt, and each answer goes back to its own
// conversation, topic and message. Ending B's topic in Turn 1 does not hold
// back B in Turn 2, and Turn 1's receipts cannot be answered from Turn 2.
func TestMixedSourcesContinueOnTheirOwnAfterTheTurnEnds(t *testing.T) {
	h := newMultiSourceHarness(t)
	for _, conversationID := range []string{h.groupA.ID, h.privateChat.ConversationID, h.groupB.ID} {
		h.mustBind(h.work.ID, conversationID, "")
	}
	mcp := h.server.URL + "/api/v1/agent/channel/mcp"
	call := func(token, name string, arguments map[string]any) error {
		t.Helper()
		if result := coreMCPCallTool(t, mcp, token, name, arguments); result.IsError {
			raw, _ := json.Marshal(result)
			return fmt.Errorf("%s", raw)
		}
		return nil
	}
	must := func(token, name string, arguments map[string]any) {
		t.Helper()
		if err := call(token, name, arguments); err != nil {
			t.Fatalf("%s %v: %v", name, arguments, err)
		}
	}

	// Turn 1.
	receiptA1 := h.group(h.groupA, "a-1", "omt_a1", "A：跑回归")
	turn1 := h.nextTurn(h.work.ID)
	token1 := h.token(turn1)
	var live []domain.LiveInboxMessage
	var cursor int64
	receiptB1 := h.group(h.groupB, "b-1", "omt_b1", "B：通知一下")
	h.takeLive(token1, &cursor, &live, 1)
	receiptDM1 := h.private("dm-1", "私聊：先看 A")
	h.takeLive(token1, &cursor, &live, 2)
	must(token1, "channel_reply", map[string]any{"message": "T1-A 已开始", "inbound_receipt_id": receiptA1.ID})
	must(token1, "channel_reply_decision", map[string]any{"reason": "通知，无需回复", "inbound_receipt_id": receiptB1.ID})
	must(token1, "channel_reply", map[string]any{"message": "T1-DM 收到", "inbound_receipt_id": receiptDM1.ID})
	h.executor.release <- struct{}{}
	waitForTaskStatus(t, h.database, h.work.ID, domain.TaskWaitingUser)
	routes, err := h.database.ActiveChannelTaskRoutesForTask(h.ctx, h.work.ID)
	if err != nil || len(routes) != 3 {
		t.Fatalf("routes after Turn 1=%d err=%v", len(routes), err)
	}

	// After the Turn ended: the private chat, B's closed topic, A's topic.
	receiptDM2 := h.private("dm-2", "私聊：A 结果如何")
	turn2 := h.nextTurn(h.work.ID)
	if turn2.ID == turn1.ID {
		t.Fatal("the private chat did not start a new Turn")
	}
	token2 := h.token(turn2)
	receiptB2 := h.group(h.groupB, "b-2", "omt_b1", "B：同话题再问版本")
	receiptA2 := h.group(h.groupA, "a-2", "omt_a1", "A：回归跑完了吗")
	// Whatever did not start Turn 2 reaches it live.
	want := map[string]bool{receiptDM2.ID: true, receiptB2.ID: true, receiptA2.ID: true}
	for attempt := 0; attempt < 20; attempt++ {
		receipts, err := h.database.TurnChannelReceipts(h.ctx, h.work.ID, turn2.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(receipts) == len(want) {
			break
		}
		wait := agentRequest(t, h.server.URL+"/api/v1/agent/turn/inbox/wait", http.MethodPost, token2, map[string]any{"after_cursor": 0, "timeout_seconds": 1})
		wait.Body.Close()
	}
	receipts, err := h.database.TurnChannelReceipts(h.ctx, h.work.ID, turn2.ID)
	if err != nil || len(receipts) != 3 {
		t.Fatalf("Turn 2 receipts=%+v err=%v", receipts, err)
	}
	for _, receipt := range receipts {
		if !want[receipt.ReceiptID] {
			t.Fatalf("Turn 2 holds %s, want only the three new messages: %+v", receipt.ReceiptID, receipts)
		}
	}
	t.Logf("evidence Turn 2 (%s) sources: %s", turn2.ID, receiptSources(receipts, map[string]string{receiptDM2.ID: "DM-2", receiptB2.ID: "B-2", receiptA2.ID: "A-2"}))

	// Three sources: an unnamed reply is refused, Turn 1's receipts too.
	guess := call(token2, "channel_reply", map[string]any{"message": "T2-GUESS"})
	for receiptID := range want {
		if guess == nil || !strings.Contains(guess.Error(), "inbound_receipt_id="+receiptID) {
			t.Fatalf("unnamed reply in Turn 2 should list every message: %v", guess)
		}
	}
	for _, old := range []string{receiptA1.ID, receiptB1.ID, receiptDM1.ID} {
		err := call(token2, "channel_reply", map[string]any{"message": "T2-OLD", "inbound_receipt_id": old})
		if err == nil {
			t.Fatalf("Turn 2 answered Turn 1's receipt %s", old)
		}
		t.Logf("evidence Turn 2 reply with a Turn 1 receipt: %s", strings.ReplaceAll(err.Error(), old, "<turn-1-receipt>"))
	}
	must(token2, "channel_reply", map[string]any{"message": "T2-B 版本 1.2", "inbound_receipt_id": receiptB2.ID})
	must(token2, "channel_reply", map[string]any{"message": "T2-DM 回归通过", "inbound_receipt_id": receiptDM2.ID})
	must(token2, "channel_reply", map[string]any{"message": "T2-A 跑完了", "inbound_receipt_id": receiptA2.ID})
	h.executor.release <- struct{}{}
	waitForTaskStatus(t, h.database, h.work.ID, domain.TaskWaitingUser)

	// Each answer went back to its own conversation, topic and message.
	deliveries, err := h.database.ChannelDeliveries(h.ctx, h.instance.ID, 200)
	if err != nil {
		t.Fatal(err)
	}
	type target struct{ conversation, thread, message string }
	wantTargets := map[string]target{
		"T1-A":  {h.groupA.ID, "omt_a1", "message-a-1"},
		"T1-DM": {h.privateChat.ConversationID, "", "message-dm-1"},
		"T2-B":  {h.groupB.ID, "omt_b1", "message-b-2"},
		"T2-DM": {h.privateChat.ConversationID, "", "message-dm-2"},
		"T2-A":  {h.groupA.ID, "omt_a1", "message-a-2"},
	}
	found := map[string]int{}
	for _, delivery := range deliveries {
		payload, _ := json.Marshal(delivery.SemanticPayload)
		for marker, wantTarget := range wantTargets {
			if !strings.Contains(string(payload), marker+" ") {
				continue
			}
			found[marker]++
			got, err := h.database.ChannelDeliveryTarget(h.ctx, delivery.ConversationID, delivery.SourceEventSequence)
			if err != nil || delivery.ConversationID != wantTarget.conversation || got["thread_id"] != wantTarget.thread || got["reply_message_id"] != wantTarget.message {
				t.Fatalf("%s went to %s %v err=%v, want %+v", marker, delivery.ConversationID, got, err, wantTarget)
			}
		}
		if strings.Contains(string(payload), "T2-GUESS") || strings.Contains(string(payload), "T2-OLD") {
			t.Fatalf("a refused reply was queued: %s", payload)
		}
	}
	for marker := range wantTargets {
		if found[marker] != 1 {
			t.Fatalf("deliveries per reply=%v", found)
		}
	}
	t.Logf("evidence deliveries: T1-A→A/omt_a1/a-1, T1-DM→DM/dm-1, T2-B→B/omt_b1/b-2, T2-DM→DM/dm-2, T2-A→A/omt_a1/a-2; B's Turn 1 end did not hold back B-2")

	// Each Turn's status cards name their own messages.
	statuses := map[string]string{}
	for _, card := range h.statusCards(h.work.ID) {
		statuses[fmt.Sprint(card.Payload["inbound_receipt_id"])] = fmt.Sprintf("%s@%s", card.Payload["message_status"], card.TurnID)
	}
	wantStatuses := map[string]string{
		receiptA1.ID: "replied@" + turn1.ID, receiptB1.ID: "not_replied@" + turn1.ID, receiptDM1.ID: "replied@" + turn1.ID,
		receiptDM2.ID: "replied@" + turn2.ID, receiptB2.ID: "replied@" + turn2.ID, receiptA2.ID: "replied@" + turn2.ID,
	}
	for receiptID, status := range wantStatuses {
		if statuses[receiptID] != status {
			t.Fatalf("status cards=%v, want %v", statuses, wantStatuses)
		}
	}
}

// receiptSources names each receipt's conversation and topic for a log line.
func receiptSources(receipts []store.TurnChannelReceipt, names map[string]string) string {
	parts := make([]string, 0, len(receipts))
	for _, receipt := range receipts {
		parts = append(parts, fmt.Sprintf("%s=%s/%s/%s", names[receipt.ReceiptID], receipt.Endpoint, receipt.ConversationID, receipt.ThreadID))
	}
	return strings.Join(parts, ", ")
}

// A Turn the Owner started from the Web has no channel message of its own.
// When a group message then arrives, a reply that names no message is still
// refused (the Turn does not fall back to the latest channel message), but
// the refusal names the message that did arrive so the model can pick it.
func TestWebStartedTurnNamesTheLiveChannelMessageToAnswer(t *testing.T) {
	h := newMultiSourceHarness(t)
	h.mustBind(h.work.ID, h.groupB.ID, "")
	h.webMessage(h.work.ID, "Web：先整理一下")
	turn := h.nextTurn(h.work.ID)
	token := h.token(turn)
	var live []domain.LiveInboxMessage
	var cursor int64
	receiptB := h.group(h.groupB, "b-1", "omt_b1", "B：版本号？")
	h.takeLive(token, &cursor, &live, 1)
	mcp := h.server.URL + "/api/v1/agent/channel/mcp"
	unnamed := coreMCPCallTool(t, mcp, token, "channel_reply", map[string]any{"message": "WEB-GUESS"})
	if !unnamed.IsError || !strings.Contains(unnamed.Text, "inbound_receipt_id="+receiptB.ID) || !strings.Contains(unnamed.Text, "thread_id=omt_b1") {
		t.Fatalf("unnamed reply in a Web-started Turn=%#v", unnamed)
	}
	t.Logf("evidence Web-started Turn, unnamed reply: %s", strings.ReplaceAll(unnamed.Text, receiptB.ID, "<receipt-b>"))
	if named := coreMCPCallTool(t, mcp, token, "channel_reply", map[string]any{"message": "WEB-B 1.2", "inbound_receipt_id": receiptB.ID}); named.IsError {
		t.Fatalf("named reply=%#v", named)
	}
	deliveries, err := h.database.ChannelDeliveries(h.ctx, h.instance.ID, 200)
	if err != nil {
		t.Fatal(err)
	}
	for _, delivery := range deliveries {
		if payload, _ := json.Marshal(delivery.SemanticPayload); strings.Contains(string(payload), "WEB-GUESS") {
			t.Fatalf("the unnamed reply was queued: %s", payload)
		}
	}
	h.executor.release <- struct{}{}
	waitForTaskStatus(t, h.database, h.work.ID, domain.TaskWaitingUser)
}
