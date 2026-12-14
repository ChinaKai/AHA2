package httpapi

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

// The Owner private chat and group A are bound to Task One, whose Turn took a
// private-chat message. While that Turn runs, the Owner moves the private chat
// to Task Two from the Web. Task One's Turn may no longer act through that
// message: an unbind, takeover or catalog call, by default or naming the
// receipt, is refused as a changed binding and no confirmation card is sent,
// so nothing aimed at Task Two's binding comes out of Task One's old message.
// Task One keeps answering group A; Task Two's own Turn acts on the private
// chat normally.
func TestPrivateChatOperationsStopWhenTheBindingMoved(t *testing.T) {
	h := newMultiSourceHarness(t)
	taskOne, taskTwo := h.work, h.activeTask()
	h.mustBind(taskOne.ID, h.groupA.ID, "")
	h.mustBind(taskOne.ID, h.privateChat.ConversationID, "")

	receiptA := h.group(h.groupA, "a-1", "omt_a", "A 群：长任务")
	turnOne := h.nextTurn(taskOne.ID)
	tokenOne := h.token(turnOne)
	var live []domain.LiveInboxMessage
	var cursor int64
	receiptDM := h.private("dm-1", "私聊：把这个任务解绑")
	h.takeLive(tokenOne, &cursor, &live, 1)

	cards := func() int {
		t.Helper()
		items, err := h.database.ChannelDeliveries(h.ctx, h.instance.ID, 500)
		if err != nil {
			t.Fatal(err)
		}
		count := 0
		for _, item := range items {
			if item.ConversationID == h.privateChat.ConversationID && strings.HasSuffix(item.IdempotencyKey, ":preview") {
				count++
			}
		}
		return count
	}
	preview := func(token string, body map[string]any) (int, string) {
		t.Helper()
		response := agentRequest(t, h.server.URL+"/api/v1/agent/channel/actions/preview", http.MethodPost, token, body)
		return response.StatusCode, readBody(t, response)
	}

	// Before the move the explicit private-chat message still acts for
	// Task One (the Turn holds two sources, so it has to be named).
	if status, body := preview(tokenOne, map[string]any{"operation": "status_change", "target_id": taskOne.ID, "intent": map[string]any{"action": "complete"}, "inbound_receipt_id": receiptDM.ID}); status != http.StatusCreated {
		t.Fatalf("private-chat action before the move status=%d body=%s", status, body)
	}
	before := cards()

	// The Owner moves the private chat to Task Two.
	h.mustBind(taskTwo.ID, h.privateChat.ConversationID, taskOne.ID)
	moved, err := h.database.ActiveChannelTaskRoute(h.ctx, h.privateChat.ConversationID)
	if err != nil || moved.TargetTaskID != taskTwo.ID {
		t.Fatalf("private chat route after the move=%+v err=%v", moved, err)
	}

	for _, check := range []struct {
		name string
		body map[string]any
	}{
		{"exit, named", map[string]any{"operation": "exit", "inbound_receipt_id": receiptDM.ID}},
		{"takeover, named", map[string]any{"operation": "takeover", "target_id": taskOne.ID, "inbound_receipt_id": receiptDM.ID}},
		{"status change, named", map[string]any{"operation": "status_change", "target_id": taskOne.ID, "intent": map[string]any{"action": "complete"}, "inbound_receipt_id": receiptDM.ID}},
	} {
		status, body := preview(tokenOne, check.body)
		if status != http.StatusConflict || !strings.Contains(body, store.ChannelRouteErrorRouteChanged) {
			t.Fatalf("%s after the move status=%d body=%s", check.name, status, body)
		}
		t.Logf("evidence tool=actions/preview source=private-chat(old binding) op=%s result=%d %s", check.name, status, store.ChannelRouteErrorRouteChanged)
	}
	catalog := agentRequest(t, h.server.URL+"/api/v1/agent/channel/catalog?inbound_receipt_id="+receiptDM.ID, http.MethodGet, tokenOne, nil)
	if body := readBody(t, catalog); catalog.StatusCode != http.StatusConflict || !strings.Contains(body, store.ChannelRouteErrorRouteChanged) {
		t.Fatalf("catalog after the move status=%d body=%s", catalog.StatusCode, body)
	}
	if after := cards(); after != before {
		t.Fatalf("confirmation cards after the move=%d, before=%d", after, before)
	}
	if route, err := h.database.ActiveChannelTaskRoute(h.ctx, h.privateChat.ConversationID); err != nil || route.ID != moved.ID || route.TargetTaskID != taskTwo.ID {
		t.Fatalf("private chat route after the refused calls=%+v err=%v", route, err)
	}
	// Task One still answers group A.
	mcp := h.server.URL + "/api/v1/agent/channel/mcp"
	if reply := coreMCPCallTool(t, mcp, tokenOne, "channel_reply", map[string]any{"message": "A-REPLY", "inbound_receipt_id": receiptA.ID}); reply.IsError {
		t.Fatalf("reply to A after the private chat moved=%#v", reply)
	}
	// A reply to the moved private-chat message is refused as well.
	if reply := coreMCPCallTool(t, mcp, tokenOne, "channel_reply", map[string]any{"message": "DM-OLD", "inbound_receipt_id": receiptDM.ID}); !reply.IsError {
		t.Fatalf("reply through the old private-chat binding=%#v", reply)
	}

	// Task Two's own Turn: the private chat acts for Task Two as usual.
	h.private("dm-2", "私聊：Task Two 的问题")
	turnTwo := h.nextTurn(taskTwo.ID)
	status, body := preview(h.token(turnTwo), map[string]any{"operation": "exit"})
	if status != http.StatusCreated || !strings.Contains(body, taskTwo.ID) {
		t.Fatalf("Task Two's own private-chat exit status=%d body=%s", status, body)
	}
	if after := cards(); after != before+1 {
		t.Fatalf("cards after Task Two's own action=%d, want %d", after, before+1)
	}
	t.Logf("evidence tool=actions/preview source=private-chat(current binding) op=exit task=two result=%d", status)
	h.executor.release <- struct{}{}
	h.executor.release <- struct{}{}
}

// The same with only the private chat in the Turn, where private-chat tools
// may omit the receipt: the default message is held to its binding too.
func TestPrivateChatDefaultOperationStopsWhenTheBindingMoved(t *testing.T) {
	h := newMultiSourceHarness(t)
	taskOne, taskTwo := h.work, h.activeTask()
	h.mustBind(taskOne.ID, h.privateChat.ConversationID, "")
	h.private("dm-1", "私聊：解绑这个任务")
	tokenOne := h.token(h.nextTurn(taskOne.ID))
	preview := func() (int, string) {
		response := agentRequest(t, h.server.URL+"/api/v1/agent/channel/actions/preview", http.MethodPost, tokenOne, map[string]any{"operation": "exit"})
		return response.StatusCode, readBody(t, response)
	}
	if status, body := preview(); status != http.StatusCreated || !strings.Contains(body, taskOne.ID) {
		t.Fatalf("default exit before the move status=%d body=%s", status, body)
	}
	h.mustBind(taskTwo.ID, h.privateChat.ConversationID, taskOne.ID)
	status, body := preview()
	if status != http.StatusConflict || !strings.Contains(body, store.ChannelRouteErrorRouteChanged) || strings.Contains(body, taskTwo.ID) {
		t.Fatalf("default exit after the move status=%d body=%s", status, body)
	}
	t.Logf("evidence tool=actions/preview source=private-chat(default, old binding) op=exit result=%d %s", status, store.ChannelRouteErrorRouteChanged)
	// Unbound altogether: still refused.
	moved, err := h.database.ActiveChannelTaskRoute(h.ctx, h.privateChat.ConversationID)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.database.ExitOwnerChannelTaskRoute(h.ctx, moved.ID, taskTwo.ID, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if status, body := preview(); status != http.StatusConflict || !strings.Contains(body, store.ChannelRouteErrorRouteChanged) {
		t.Fatalf("default exit after the unbind status=%d body=%s", status, body)
	}
	h.executor.release <- struct{}{}
}
