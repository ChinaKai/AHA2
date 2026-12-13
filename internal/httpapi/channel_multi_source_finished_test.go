package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

// A normal Task bound to the Owner private chat and groups A and B answers
// all three in one Turn and is then completed from the Web for real. The
// terminal cleanup releases its bindings. Afterwards each source writes
// again and continues on its own: A and B each in a continuation of the
// finished Task that holds only its own group and answers only its own
// message, and the private chat back in its own private-chat Task, which
// held it before the binding (the existing terminal-cleanup rule). The
// finished Task stays completed and takes no new input.
func TestFinishedTaskContinuesEachSourceOnItsOwn(t *testing.T) {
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

	// Turn 1 of the work Task answers all three sources.
	receiptA1 := h.group(h.groupA, "fin-a-1", "omt_a1", "A：跑回归")
	turn1 := h.nextTurn(h.work.ID)
	token1 := h.token(turn1)
	var live []domain.LiveInboxMessage
	var cursor int64
	receiptB1 := h.group(h.groupB, "fin-b-1", "omt_b1", "B：版本号多少")
	h.takeLive(token1, &cursor, &live, 1)
	receiptDM1 := h.private("fin-dm-1", "私聊：A 怎么样")
	h.takeLive(token1, &cursor, &live, 2)
	must(token1, "channel_reply", map[string]any{"message": "F1-A 回归通过", "inbound_receipt_id": receiptA1.ID})
	must(token1, "channel_reply", map[string]any{"message": "F1-B 版本 1.2", "inbound_receipt_id": receiptB1.ID})
	must(token1, "channel_reply", map[string]any{"message": "F1-DM A 通过了", "inbound_receipt_id": receiptDM1.ID})
	h.executor.release <- struct{}{}
	waitForTaskStatus(t, h.database, h.work.ID, domain.TaskWaitingUser)

	// The Owner completes the Task from the Web.
	response := requestJSON(t, h.client, http.MethodPost, h.server.URL+"/api/v1/tasks/"+h.work.ID+"/complete", map[string]any{}, h.csrf)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("complete status=%d body=%s", response.StatusCode, readBody(t, response))
	}
	response.Body.Close()
	waitForTaskStatus(t, h.database, h.work.ID, domain.TaskCompleted)
	heldBy := func(taskID string) []string {
		t.Helper()
		routes, err := h.database.ActiveChannelTaskRoutesForTask(h.ctx, taskID)
		if err != nil {
			t.Fatal(err)
		}
		conversations := []string{}
		for _, route := range routes {
			conversations = append(conversations, route.ConversationID)
		}
		return conversations
	}
	deadline := time.Now().Add(10 * time.Second)
	for len(heldBy(h.work.ID)) != 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if held := heldBy(h.work.ID); len(held) != 0 {
		t.Fatalf("the completed Task still holds %v", held)
	}
	t.Logf("evidence completed %s: status=completed, bindings released by terminal cleanup", h.work.ID)

	privateChat, err := h.database.ChannelConversation(h.ctx, h.privateChat.ConversationID)
	if err != nil {
		t.Fatal(err)
	}
	dmHost := privateChat.HostTaskID

	// Each source writes again, one after another.
	names := map[string]string{h.groupA.ID: "A", h.groupB.ID: "B", h.privateChat.ConversationID: "DM"}
	type continued struct {
		name, conversation, thread, marker, message string
		receipt                                     domain.ChannelInboxReceipt
		turn                                        domain.Turn
	}
	sources := []*continued{
		{name: "DM", conversation: h.privateChat.ConversationID, marker: "F2-DM", message: "message-fin-dm-2"},
		{name: "A", conversation: h.groupA.ID, thread: "omt_a1", marker: "F2-A", message: "message-fin-a-2"},
		{name: "B", conversation: h.groupB.ID, thread: "omt_b1", marker: "F2-B", message: "message-fin-b-2"},
	}
	for _, source := range sources {
		switch source.name {
		case "DM":
			source.receipt = h.private("fin-dm-2", "私聊：完成后再问一句")
		case "A":
			source.receipt = h.group(h.groupA, "fin-a-2", "omt_a1", "A：再跑一次")
		case "B":
			source.receipt = h.group(h.groupB, "fin-b-2", "omt_b1", "B：再确认版本")
		}
		source.turn = h.nextTurn("")
		receipts, err := h.database.TurnChannelReceipts(h.ctx, source.turn.TaskID, source.turn.ID)
		if err != nil || len(receipts) != 1 || receipts[0].ReceiptID != source.receipt.ID {
			t.Fatalf("%s's Turn holds %+v err=%v", source.name, receipts, err)
		}
		if source.name == "DM" {
			// Released, the private chat returns to the Task it had before.
			if source.turn.TaskID != dmHost || len(heldBy(dmHost)) != 0 || receipts[0].RouteMode != "assistant" {
				t.Fatalf("the private chat went to %s (mode %s), want its own Task %s", source.turn.TaskID, receipts[0].RouteMode, dmHost)
			}
			t.Logf("evidence DM message after completion -> its own private-chat Task %s (mode assistant), no continuation of %s", dmHost, h.work.ID)
			continue
		}
		wantTask := store.ChannelContinuationTaskID(h.work.ID, source.receipt.ID)
		if source.turn.TaskID != wantTask {
			t.Fatalf("%s continued in %s, want the continuation %s of the finished Task", source.name, source.turn.TaskID, wantTask)
		}
		if held := heldBy(source.turn.TaskID); len(held) != 1 || held[0] != source.conversation {
			t.Fatalf("%s's continuation holds %v, want only %s", source.name, held, source.conversation)
		}
		task, err := h.database.Task(h.ctx, source.turn.TaskID)
		if err != nil || task.ProjectID != h.work.ProjectID || task.WorkspaceID != h.work.WorkspaceID || task.Status == domain.TaskCompleted {
			t.Fatalf("%s's continuation=%+v err=%v", source.name, task, err)
		}
		t.Logf("evidence %s message after completion -> continuation %s (project/workspace of %s, mode %s), holds only %s", source.name, source.turn.TaskID, h.work.ID, receipts[0].RouteMode, names[source.conversation])
	}
	if a, b, dm := sources[1].turn.TaskID, sources[2].turn.TaskID, sources[0].turn.TaskID; a == b || a == dm || b == dm {
		t.Fatalf("sources share a continuation: DM=%s A=%s B=%s", dm, a, b)
	}

	// Each Turn answers only its own message; the finished Task none. The
	// private-chat Task answers in assistant mode, outside channel_reply.
	for _, source := range sources {
		token := h.token(source.turn)
		for _, other := range sources {
			if other == source {
				continue
			}
			if err := call(token, "channel_reply", map[string]any{"message": "F2-CROSS", "inbound_receipt_id": other.receipt.ID}); err == nil {
				t.Fatalf("%s's Turn answered %s's message", source.name, other.name)
			}
		}
		if source.name != "DM" {
			must(token, "channel_reply", map[string]any{"message": source.marker + " 收到"})
		}
		h.executor.release <- struct{}{}
		waitForTaskStatus(t, h.database, source.turn.TaskID, domain.TaskWaitingUser)
	}
	if err := call(token1, "channel_reply", map[string]any{"message": "F2-OLD", "inbound_receipt_id": sources[1].receipt.ID}); err == nil {
		t.Fatal("the finished Task's Turn answered a message after completion")
	}
	finished, err := h.database.Task(h.ctx, h.work.ID)
	if err != nil || finished.Status != domain.TaskCompleted {
		t.Fatalf("finished Task=%+v err=%v", finished, err)
	}
	turns, err := h.database.ListTurns(h.ctx, h.work.ID)
	if err != nil || len(turns) != 1 {
		t.Fatalf("the finished Task has %d Turns, want only Turn 1: err=%v", len(turns), err)
	}

	// A writes once more: it stays with A's continuation and B keeps its own.
	receiptA3 := h.group(h.groupA, "fin-a-3", "omt_a1", "A：第三次")
	turnA3 := h.nextTurn(sources[1].turn.TaskID)
	if receipts, err := h.database.TurnChannelReceipts(h.ctx, turnA3.TaskID, turnA3.ID); err != nil || len(receipts) != 1 || receipts[0].ReceiptID != receiptA3.ID {
		t.Fatalf("A's next Turn holds %+v err=%v", receipts, err)
	}
	if held := heldBy(sources[2].turn.TaskID); len(held) != 1 || held[0] != h.groupB.ID {
		t.Fatalf("B's continuation holds %v after A wrote again", held)
	}
	h.executor.release <- struct{}{}
	waitForTaskStatus(t, h.database, turnA3.TaskID, domain.TaskWaitingUser)
	t.Logf("evidence A writes again -> same continuation %s, B still held by %s", turnA3.TaskID, sources[2].turn.TaskID)

	deliveries, err := h.database.ChannelDeliveries(h.ctx, h.instance.ID, 200)
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]int{}
	for _, delivery := range deliveries {
		payload, _ := json.Marshal(delivery.SemanticPayload)
		if strings.Contains(string(payload), "F2-CROSS") || strings.Contains(string(payload), "F2-OLD") {
			t.Fatalf("a refused reply was queued: %s", payload)
		}
		for _, source := range sources[1:] {
			if !strings.Contains(string(payload), source.marker+" ") {
				continue
			}
			found[source.marker]++
			got, err := h.database.ChannelDeliveryTarget(h.ctx, delivery.ConversationID, delivery.SourceEventSequence)
			if err != nil || delivery.ConversationID != source.conversation || got["thread_id"] != source.thread || got["reply_message_id"] != source.message {
				t.Fatalf("%s went to %s %v err=%v", source.marker, delivery.ConversationID, got, err)
			}
		}
	}
	for _, source := range sources[1:] {
		if found[source.marker] != 1 {
			t.Fatalf("deliveries per continuation reply=%v", found)
		}
		t.Logf("evidence %s -> %s/%s/%s once", source.marker, names[source.conversation], source.thread, source.message)
	}

}
