package httpapi

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// v0.5.672 hashed the reply exactly as the model passed it to channel_reply,
// whitespace and all, and stored it trimmed. After an upgrade and a restart
// the model gives the same answers again, character for character, through
// the same tool: each must find the old row and queue nothing, whatever
// whitespace was around it. The new answer carries the whole text the old
// one was hashed from, so this does not depend on guessing the whitespace.
//
// The old version's answers to group A: six with the whitespace a published
// v0.5.672 was seen to keep (delivered before the crash), and mixed ones
// (still queued at the crash, one with a file). Afterwards an answer that
// really is new still goes out once: another text, the same text for another
// message, another file, an HTTP reply with the same text, and the text of an
// old HTTP reply whose request_id merely looks like the old MCP's.
func TestRestartFindsOldAnswersRepeatedWithTheirOwnWhitespace(t *testing.T) {
	h := newMultiSourceHarness(t)
	h.mustBind(h.work.ID, h.groupA.ID, "")
	h.mustBind(h.work.ID, h.groupB.ID, "")
	receiptA := h.group(h.groupA, "ws-a", "omt_ws_a", "A：各项结论发一下")
	turn1 := h.nextTurn(h.work.ID)
	token1 := h.token(turn1)
	var live []domain.LiveInboxMessage
	var cursor int64
	receiptB := h.group(h.groupB, "ws-b", "omt_ws_b", "B：同样的问题")
	h.takeLive(token1, &cursor, &live, 1)
	names := map[string]string{receiptA.ID: "A", receiptB.ID: "B"}

	report, err := h.database.CreateAttachment(h.ctx, h.work.ID, "report.txt", "text/plain", []byte("fixture report"), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	other, err := h.database.CreateAttachment(h.ctx, h.work.ID, "other.txt", "text/plain", []byte("another report"), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("sqlite", filepath.Join(h.dataDir, "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()

	type answer struct {
		name, text  string
		attachments []string
	}
	published := []answer{
		{name: "two spaces before", text: "  答复一：回归通过"},
		{name: "two spaces after", text: "答复二：版本 1.2  "},
		{name: "two spaces and a newline after", text: "答复三：已合并  \n"},
		{name: "a tab after", text: "答复四：见报告\t"},
		{name: "two newlines before", text: "\n\n答复五：今晚发布"},
		{name: "an ideographic space after", text: "答复六：已确认　"},
	}
	mixed := []answer{
		{name: "mixed around", text: " \t\n答复七：混合空白　 \r\n"},
		{name: "CRLFs before, tabs and ideographic space after", text: "\r\n\r\n答复八：混合二\t　\t"},
		{name: "mixed with a file", text: "\t答复九：报告在附件 \n\n", attachments: []string{report.ID}},
	}
	for _, item := range published {
		writeOldVersionReply(t, h, raw, turn1.ID, receiptA.ID, legacyChannelMCPRequestID(turn1.ID, receiptA.ID, item.text), item.text, item.attachments...)
	}
	// An old HTTP reply whose own request_id looks like the old MCP's.
	writeOldVersionReply(t, h, raw, turn1.ID, receiptA.ID, "mcp-0123456789abcdef01234567", "  旧 HTTP 答复  ")
	drainClaims(t, h)
	for _, item := range mixed {
		writeOldVersionReply(t, h, raw, turn1.ID, receiptA.ID, legacyChannelMCPRequestID(turn1.ID, receiptA.ID, item.text), item.text, item.attachments...)
	}
	pendingAtCrash := map[string]bool{}
	for _, delivery := range outboxRows(t, h) {
		if delivery.State == "pending" {
			pendingAtCrash[delivery.ID] = true
		}
	}
	if len(pendingAtCrash) != 4 {
		t.Fatalf("pending at the crash: %d, want the mixed texts and the file", len(pendingAtCrash))
	}
	rowsAtCrash := len(outboxRows(t, h))
	t.Logf("evidence old-version rows before the restart: %d (%d pending) %v", rowsAtCrash, len(pendingAtCrash), outboxStates(t, h, names))

	h2 := h.restart()
	turn2 := h2.nextTurn(h.work.ID)
	token2 := h2.token(turn2)
	for attempt := 0; attempt < 20; attempt++ {
		if receipts, err := h2.database.TurnChannelReceipts(h2.ctx, h.work.ID, turn2.ID); err != nil || len(receipts) == len(names) {
			break
		}
		wait := agentRequest(t, h2.server.URL+"/api/v1/agent/turn/inbox/wait", "POST", token2, map[string]any{"after_cursor": 0, "timeout_seconds": 1})
		wait.Body.Close()
	}
	if receipts, err := h2.database.TurnChannelReceipts(h2.ctx, h.work.ID, turn2.ID); err != nil || len(receipts) != len(names) {
		t.Fatalf("Turn after the restart holds %+v err=%v", receipts, err)
	}
	mcp := h2.server.URL + "/api/v1/agent/channel/mcp"
	try := func(receiptID, message string, attachmentIDs ...string) string {
		t.Helper()
		arguments := map[string]any{"message": message, "inbound_receipt_id": receiptID}
		if len(attachmentIDs) > 0 {
			arguments["attachment_ids"] = attachmentIDs
		}
		result := coreMCPCallTool(t, mcp, token2, "channel_reply", arguments)
		if result.IsError {
			t.Fatalf("reply %q: %s", message, result.Text)
		}
		return result.Text
	}

	// The same answers again, character for character.
	for _, item := range append(slices.Clone(published), mixed...) {
		got := try(receiptA.ID, item.text, item.attachments...)
		t.Logf("evidence repeat %s %q -> %q", item.name, item.text, got)
		if !strings.Contains(got, "already given") {
			t.Errorf("repeat with %s queued a new reply: %q", item.name, got)
		}
	}
	if rows := len(outboxRows(t, h2)); rows != rowsAtCrash {
		t.Fatalf("the repeats queued %d new rows", rows-rowsAtCrash)
	}
	claimed := drainClaims(t, h2)
	var stray []string
	for _, item := range claimed {
		if !pendingAtCrash[item.ID] {
			stray = append(stray, fmt.Sprint(item.SemanticPayload["text"], item.SemanticPayload["name"]))
		}
	}
	t.Logf("evidence claimable after the repeats: %d (the rows pending at the crash), not pending at the crash: %v", len(claimed), stray)
	if len(claimed) != len(pendingAtCrash) || len(stray) != 0 {
		t.Fatalf("claimable after the repeats: %d, of which %v were not pending at the crash", len(claimed), stray)
	}

	// What is not the same answer still goes out, once each.
	for _, check := range []struct {
		name, receiptID, text string
		attachments           []string
	}{
		{"another text", receiptA.ID, "  答复一：回归通过，已归档", nil},
		{"the same text but for a space inside it", receiptA.ID, "  答复一： 回归通过", nil},
		{"the same text for another message", receiptB.ID, "  答复一：回归通过", nil},
		{"the same text with another file", receiptA.ID, "\t答复九：报告在附件 \n\n", []string{other.ID}},
		{"the text of an old HTTP reply", receiptA.ID, "  旧 HTTP 答复  ", nil},
	} {
		if got := try(check.receiptID, check.text, check.attachments...); got != "Reply queued for the channel." {
			t.Errorf("%s: %q", check.name, got)
		}
	}
	response := agentRequest(t, h2.server.URL+"/api/v1/agent/channel/replies", "POST", token2, map[string]any{
		"request_id": "http-ws-own", "inbound_receipt_id": receiptA.ID, "message": "答复二：版本 1.2  ",
	})
	response.Body.Close()
	if response.StatusCode != http.StatusCreated {
		t.Fatalf("HTTP reply with an old answer's text: %d", response.StatusCode)
	}
	// The MCP answer after that HTTP reply is still the old answer.
	if got := try(receiptA.ID, "答复二：版本 1.2  "); !strings.Contains(got, "already given") {
		t.Errorf("MCP repeat after an HTTP reply with the same text: %q", got)
	}
	got := map[string]int{}
	for _, item := range drainClaims(t, h2) {
		key := names[fmt.Sprint(item.SemanticPayload["reply_to_receipt_id"])] + ":" + fmt.Sprint(item.SemanticPayload["text"])
		if item.SemanticPayload["attachment_id"] != nil {
			key = "file:" + fmt.Sprint(item.SemanticPayload["name"])
		}
		got[key]++
	}
	t.Logf("evidence claimable after the new answers: %v", got)
	want := map[string]int{
		"A:答复一：回归通过，已归档": 1, "A:答复一： 回归通过": 1, "B:答复一：回归通过": 1,
		"A:答复九：报告在附件": 1, "file:other.txt": 1, "A:旧 HTTP 答复": 1, "A:答复二：版本 1.2": 1,
	}
	if len(got) != len(want) {
		t.Fatalf("claimable=%v, want %v", got, want)
	}
	for key, count := range want {
		if got[key] != count {
			t.Fatalf("claimable=%v, want %v", got, want)
		}
	}
	h2.executor.release <- struct{}{}
	waitForTaskStatus(t, h2.database, h.work.ID, domain.TaskWaitingUser)
}

// writeOldVersionReply leaves the row v0.5.672's channel_reply left for an
// answer: its request ID verbatim in the key, the Turn, the trimmed text and
// its files, and nothing saying which endpoint it came from. That version had
// one store write for both endpoints and its service trimmed the text first;
// this is the same write with the reply_origin this version adds taken off.
func writeOldVersionReply(t *testing.T, h *multiSourceHarness, raw *sql.DB, turnID, receiptID, requestID, message string, attachmentIDs ...string) {
	t.Helper()
	if _, _, created, err := h.database.EnqueueAgentChannelReplyWithMentions(h.ctx, h.work.ID, turnID,
		requestID, receiptID, strings.TrimSpace(message), nil, attachmentIDs, time.Now().UTC()); err != nil || !created {
		t.Fatalf("old-version reply %q: created=%v err=%v", message, created, err)
	}
	key := "agent-channel-reply:" + h.work.ID + ":" + receiptID + ":" + requestID
	if _, err := raw.ExecContext(h.ctx, `UPDATE channel_source_events SET semantic_payload_json=json_remove(semantic_payload_json,'$.reply_origin') WHERE source_key=?`, key); err != nil {
		t.Fatal(err)
	}
	var storedTurn, payload string
	if err := raw.QueryRowContext(h.ctx, `SELECT turn_id,semantic_payload_json FROM channel_source_events WHERE source_key=?`, key).Scan(&storedTurn, &payload); err != nil {
		t.Fatalf("old-version reply %q has no row under the old key: %v", message, err)
	}
	var fields map[string]any
	_ = json.Unmarshal([]byte(payload), &fields)
	for name := range fields {
		if !slices.Contains([]string{"kind", "task_id", "text", "reply_to_receipt_id", "mention_identity_link_ids", "attachments"}, name) {
			t.Fatalf("old-version reply %q has a field v0.5.672 never wrote: %s", message, name)
		}
	}
	if storedTurn != turnID || fields["text"] != strings.TrimSpace(message) {
		t.Fatalf("old-version reply %q: turn %q text %q", message, storedTurn, fields["text"])
	}
}

// outboxRows is every outbox row of the harness's channel instance.
func outboxRows(t *testing.T, h *multiSourceHarness) []domain.ChannelDelivery {
	t.Helper()
	deliveries, err := h.database.ChannelDeliveries(h.ctx, h.instance.ID, 1000)
	if err != nil {
		t.Fatal(err)
	}
	return deliveries
}
