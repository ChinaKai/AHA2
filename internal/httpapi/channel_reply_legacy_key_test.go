package httpapi

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// legacyChannelMCPRequestID is the request ID channel_reply used up to
// v0.5.672 and 32e73fac: the Turn, the receipt and the raw message, with no
// attachments and no mentions.
func legacyChannelMCPRequestID(turnID, receiptID, message string) string {
	sum := sha256.Sum256([]byte(turnID + "\x00" + receiptID + "\x00" + message))
	return "mcp-" + hex.EncodeToString(sum[:12])
}

// An older AHA queued answers with its own request IDs, then stopped in the
// middle of the Turn; the new version starts on the same database. The Turn
// after the restart gets every message again and the model answers them
// again, the same way:
//   - A1's answer was delivered;
//   - A2's text was delivered but its file failed for good;
//   - B1's answer is still queued;
//   - the private chat's answer failed for good.
//
// None of those repeats may queue anything: the plugin can claim B1's
// original row and nothing else. The repeat says what happened to each part.
// A different text, a different file, the same text for another message,
// the Owner's resend of the failed answer and a repeat raced from several
// calls behave as before.
func TestRestartAfterUpgradeDoesNotResendAnswersTheOldVersionQueued(t *testing.T) {
	h := newMultiSourceHarness(t)
	for _, conversationID := range []string{h.groupA.ID, h.privateChat.ConversationID, h.groupB.ID} {
		h.mustBind(h.work.ID, conversationID, "")
	}
	receiptA1 := h.group(h.groupA, "up-a1", "omt_up_a1", "A1：跑回归")
	turn1 := h.nextTurn(h.work.ID)
	token1 := h.token(turn1)
	var live []domain.LiveInboxMessage
	var cursor int64
	receiptA2 := h.group(h.groupA, "up-a2", "omt_up_a2", "A2：报告发我")
	h.takeLive(token1, &cursor, &live, 1)
	receiptB1 := h.group(h.groupB, "up-b1", "omt_up_b1", "B1：版本号？")
	h.takeLive(token1, &cursor, &live, 2)
	receiptDM := h.private("up-dm", "私聊：结论发我")
	h.takeLive(token1, &cursor, &live, 3)
	names := map[string]string{receiptA1.ID: "A1", receiptA2.ID: "A2", receiptB1.ID: "B1", receiptDM.ID: "DM"}

	report, err := h.database.CreateAttachment(h.ctx, h.work.ID, "report.txt", "text/plain", []byte("fixture report"), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	other, err := h.database.CreateAttachment(h.ctx, h.work.ID, "other.txt", "text/plain", []byte("another report"), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	// The old version's channel_reply. v0.5.672 had one store write for both
	// endpoints, and its rows say nothing about where they came from: the
	// request ID verbatim in the key, the Turn, and kind, task_id, text,
	// reply_to_receipt_id, mention_identity_link_ids and attachments (a run
	// of that version's own store test, logged for M5). The store write here
	// is the same write; the only thing this version adds to the row, its
	// reply_origin, is taken off again, so the row is what the old version
	// left: request ID from the old algorithm, trimmed text, files bound.
	raw := openLegacyFixtureDB(t, h)
	oldReply := func(receiptID, message string, attachmentIDs ...string) {
		t.Helper()
		requestID := legacyChannelMCPRequestID(turn1.ID, receiptID, message)
		if _, _, created, err := h.database.EnqueueAgentChannelReplyWithMentions(h.ctx, h.work.ID, turn1.ID,
			requestID, receiptID, strings.TrimSpace(message), nil, attachmentIDs, time.Now().UTC()); err != nil || !created {
			t.Fatalf("old-version reply %q: created=%v err=%v", message, created, err)
		}
		key := "agent-channel-reply:" + h.work.ID + ":" + receiptID + ":" + requestID
		if _, err := raw.ExecContext(h.ctx, `UPDATE channel_source_events SET semantic_payload_json=json_remove(semantic_payload_json,'$.reply_origin') WHERE source_key=?`, key); err != nil {
			t.Fatal(err)
		}
		var turnID, payload string
		if err := raw.QueryRowContext(h.ctx, `SELECT turn_id,semantic_payload_json FROM channel_source_events WHERE source_key=?`, key).Scan(&turnID, &payload); err != nil {
			t.Fatalf("old-version reply %q has no row under the old key: %v", message, err)
		}
		var fields map[string]any
		_ = json.Unmarshal([]byte(payload), &fields)
		for name := range fields {
			if !slices.Contains([]string{"kind", "task_id", "text", "reply_to_receipt_id", "mention_identity_link_ids", "attachments"}, name) {
				t.Fatalf("old-version reply %q has a field v0.5.672 never wrote: %s", message, name)
			}
		}
		if turnID != turn1.ID {
			t.Fatalf("old-version reply %q: turn %q", message, turnID)
		}
	}
	oldReply(receiptA1.ID, "A1 答复：回归通过")
	oldReply(receiptA2.ID, "A2 答复：报告见附件", report.ID)
	oldReply(receiptDM.ID, "私聊：可以发布")
	// The plugin takes one part per conversation at a time, in order.
	var leased []domain.ChannelDelivery
	for round := 0; round < 5; round++ {
		batch, err := h.database.ClaimChannelDeliveries(h.ctx, h.instance.ID, 100, time.Now().UTC(), time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		if len(batch) == 0 {
			break
		}
		settleOldVersionParts(t, h, batch, names, report.ID)
		// The harness's setup left the private chat's first answer queued too.
		for _, item := range batch {
			if names[fmt.Sprint(item.SemanticPayload["reply_to_receipt_id"])] != "" || item.SemanticPayload["attachment_id"] != nil {
				leased = append(leased, item)
			}
		}
	}
	if len(leased) != 4 {
		t.Fatalf("claimed %d old-version parts, want A1, A2 text, A2 file and DM", len(leased))
	}
	var deadDM string
	for _, item := range leased {
		if names[fmt.Sprint(item.SemanticPayload["reply_to_receipt_id"])] == "DM" {
			deadDM = item.ID
		}
	}
	// Queued after the plugin's last claim: still pending at the crash.
	oldReply(receiptB1.ID, "B1 答复：版本 1.2")
	t.Logf("evidence old-version rows before the restart: %v", outboxStates(t, h, names))

	h2 := h.restart()
	turn2 := h2.nextTurn(h.work.ID)
	token2 := h2.token(turn2)
	for attempt := 0; attempt < 20; attempt++ {
		receipts, err := h2.database.TurnChannelReceipts(h2.ctx, h.work.ID, turn2.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(receipts) == len(names) {
			break
		}
		wait := agentRequest(t, h2.server.URL+"/api/v1/agent/turn/inbox/wait", "POST", token2, map[string]any{"after_cursor": 0, "timeout_seconds": 1})
		wait.Body.Close()
	}
	if receipts, err := h2.database.TurnChannelReceipts(h2.ctx, h.work.ID, turn2.ID); err != nil || len(receipts) != len(names) {
		t.Fatalf("Turn after the restart holds %+v err=%v", receipts, err)
	}
	mcp := h2.server.URL + "/api/v1/agent/channel/mcp"
	reply := func(receiptID, message string, attachmentIDs ...string) string {
		t.Helper()
		arguments := map[string]any{"message": message, "inbound_receipt_id": receiptID}
		if len(attachmentIDs) > 0 {
			arguments["attachment_ids"] = attachmentIDs
		}
		result := coreMCPCallTool(t, mcp, token2, "channel_reply", arguments)
		if result.IsError {
			t.Fatalf("reply %q: %#v", message, result)
		}
		return result.Text
	}

	try := func(receiptID, message string, attachmentIDs ...string) string {
		t.Helper()
		arguments := map[string]any{"message": message, "inbound_receipt_id": receiptID}
		if len(attachmentIDs) > 0 {
			arguments["attachment_ids"] = attachmentIDs
		}
		result := coreMCPCallTool(t, mcp, token2, "channel_reply", arguments)
		if result.IsError {
			return "error: " + result.Text
		}
		return result.Text
	}

	// The same answers again, the way the new version names them.
	repeats := map[string]string{
		"A1": try(receiptA1.ID, "A1 答复：回归通过"),
		"A2": try(receiptA2.ID, "A2 答复：报告见附件", report.ID),
		"B1": try(receiptB1.ID, "  B1 答复：版本 1.2\n"),
		"DM": try(receiptDM.ID, "私聊：可以发布"),
	}
	for _, name := range []string{"A1", "A2", "B1", "DM"} {
		t.Logf("evidence repeat %s -> %q", name, repeats[name])
		if !strings.Contains(repeats[name], "already given") {
			t.Errorf("repeat of %s queued a new reply: %q", name, repeats[name])
		}
	}
	if !strings.Contains(repeats["A1"], "delivered") || !strings.Contains(repeats["B1"], "pending") ||
		!strings.Contains(repeats["DM"], "dead_letter") || !strings.Contains(repeats["DM"], "Owner can resend") {
		t.Errorf("repeats do not say each answer's state: %v", repeats)
	}
	// The text went out and the file did not: said separately.
	if !strings.Contains(repeats["A2"], "text delivered") || !strings.Contains(repeats["A2"], "report.txt dead_letter") {
		t.Errorf("A2's repeat does not tell the text from the file: %q", repeats["A2"])
	}

	// Several calls racing with the same answer still queue nothing.
	var wait sync.WaitGroup
	for range 4 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			coreMCPCallTool(t, mcp, token2, "channel_reply", map[string]any{"message": "A1 答复：回归通过", "inbound_receipt_id": receiptA1.ID})
		}()
	}
	wait.Wait()

	claimed := drainClaims(t, h2)
	var claimedNames []string
	for _, item := range claimed {
		name := names[fmt.Sprint(item.SemanticPayload["reply_to_receipt_id"])] + ":" + fmt.Sprint(item.SemanticPayload["text"])
		if item.SemanticPayload["attachment_id"] != nil {
			name = "file:" + fmt.Sprint(item.SemanticPayload["name"])
		}
		claimedNames = append(claimedNames, name)
	}
	t.Logf("evidence claimable after the repeats: %d %v", len(claimed), claimedNames)
	if len(claimed) != 1 || claimedNames[0] != "B1:B1 答复：版本 1.2" {
		t.Fatalf("the plugin could claim %d rows %v, want only B1's original", len(claimed), claimedNames)
	}

	// What is not the same answer still goes out, once each, even raced.
	if got := reply(receiptA1.ID, "A1 最终：已发布"); got != "Reply queued for the channel." {
		t.Fatalf("a different text for A1: %q", got)
	}
	if got := reply(receiptA2.ID, "A2 答复：报告见附件", other.ID); got != "Reply queued for the channel." {
		t.Fatalf("the same text with another file for A2: %q", got)
	}
	if got := reply(receiptB1.ID, "A1 答复：回归通过"); got != "Reply queued for the channel." {
		t.Fatalf("A1's text answering B1: %q", got)
	}
	for range 4 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			coreMCPCallTool(t, mcp, token2, "channel_reply", map[string]any{"message": "B1 补充：今晚发布", "inbound_receipt_id": receiptB1.ID})
		}()
	}
	wait.Wait()
	replay, err := h2.database.ReplayChannelDelivery(h2.ctx, deadDM, h.instance.ID, time.Now().UTC())
	if err != nil || replay.ReplayOfID != deadDM {
		t.Fatalf("Owner resend of the private chat's answer=%+v err=%v", replay, err)
	}
	claimed = drainClaims(t, h2)
	got := map[string]int{}
	for _, item := range claimed {
		key := names[fmt.Sprint(item.SemanticPayload["reply_to_receipt_id"])] + ":" + fmt.Sprint(item.SemanticPayload["text"])
		if name := fmt.Sprint(item.SemanticPayload["name"]); item.SemanticPayload["attachment_id"] != nil {
			key = "file:" + name
		}
		got[key]++
	}
	t.Logf("evidence claimable after the new answers and the resend: %d %v", len(claimed), got)
	want := map[string]int{"A1:A1 最终：已发布": 1, "A2:A2 答复：报告见附件": 1, "file:other.txt": 1, "B1:B1 补充：今晚发布": 1, "B1:A1 答复：回归通过": 1, "DM:私聊：可以发布": 1}
	if len(got) != len(want) {
		t.Fatalf("claimable=%v, want %v", got, want)
	}
	for key, count := range want {
		if got[key] != count {
			t.Fatalf("claimable=%v, want %v", got, want)
		}
	}
	// After the Owner's resend went out, the same answer again reports the
	// resent copy, and still queues nothing.
	if got := try(receiptDM.ID, "私聊：可以发布"); !strings.Contains(got, "state delivered") || strings.Contains(got, "Owner can resend") {
		t.Fatalf("repeat after the resend: %q", got)
	} else {
		t.Logf("evidence repeat DM after the Owner's resend -> %q", got)
	}
	if extra := drainClaims(t, h2); len(extra) != 0 {
		t.Fatalf("the repeat after the resend queued %d rows", len(extra))
	}
	h2.executor.release <- struct{}{}
	waitForTaskStatus(t, h2.database, h.work.ID, domain.TaskWaitingUser)
}

// legacyFixtureOptions are the options the Store opens every connection
// with (store.sqliteConnectionOptions). The fixtures write the same file
// while the Store's own loops write it too, so each of their connections
// waits for SQLite's single writer the way the Store's do instead of failing
// with SQLITE_BUSY. The options are in the DSN, so they apply to every
// connection database/sql opens, not only the first.
const legacyFixtureOptions = "_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_txlock=immediate"

// openLegacyFixtureDB opens the harness's database for the fixtures that
// rewrite rows into the shape an older version left.
func openLegacyFixtureDB(t *testing.T, h *multiSourceHarness) *sql.DB {
	t.Helper()
	raw, err := sql.Open("sqlite", filepath.Join(h.dataDir, "aha2.db")+"?"+legacyFixtureOptions)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { raw.Close() })
	return raw
}

// outboxStates lists each reply part's state per message for a log line.
func outboxStates(t *testing.T, h *multiSourceHarness, names map[string]string) map[string][]string {
	t.Helper()
	deliveries, err := h.database.ChannelDeliveries(h.ctx, h.instance.ID, 500)
	if err != nil {
		t.Fatal(err)
	}
	states := map[string][]string{}
	for _, delivery := range deliveries {
		name, part := names[fmt.Sprint(delivery.SemanticPayload["reply_to_receipt_id"])], "text"
		if delivery.SemanticPayload["attachment_id"] != nil {
			name, part = "files", fmt.Sprint(delivery.SemanticPayload["name"])
		}
		if name == "" {
			continue
		}
		states[name] = append(states[name], part+"="+delivery.State)
	}
	return states
}

// settleOldVersionParts plays the plugin for the old version's sends: A1 and
// A2's text are accepted, A2's file and the private chat's answer fail for good.
func settleOldVersionParts(t *testing.T, h *multiSourceHarness, batch []domain.ChannelDelivery, names map[string]string, failedFileID string) {
	t.Helper()
	for _, item := range batch {
		var err error
		if names[fmt.Sprint(item.SemanticPayload["reply_to_receipt_id"])] == "DM" || item.SemanticPayload["attachment_id"] == failedFileID {
			err = h.database.NackChannelDelivery(h.ctx, h.instance.ID, item.ID, item.LeaseID, "provider_rejected", "confirmed_failure", 0, true, "", time.Now().UTC())
		} else {
			err = h.database.AckChannelDelivery(h.ctx, h.instance.ID, item.ID, item.LeaseID, "provider-"+item.ID, "", nil, time.Now().UTC())
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}

// drainClaims plays the plugin until nothing is left to claim, accepting
// every send, and returns everything it claimed.
func drainClaims(t *testing.T, h *multiSourceHarness) []domain.ChannelDelivery {
	t.Helper()
	var claimed []domain.ChannelDelivery
	for round := 0; round < 20; round++ {
		batch, err := h.database.ClaimChannelDeliveries(h.ctx, h.instance.ID, 100, time.Now().UTC(), time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		if len(batch) == 0 {
			return claimed
		}
		for _, item := range batch {
			if err := h.database.AckChannelDelivery(h.ctx, h.instance.ID, item.ID, item.LeaseID, "provider-"+item.ID, "", nil, time.Now().UTC()); err != nil {
				t.Fatal(err)
			}
		}
		claimed = append(claimed, batch...)
	}
	t.Fatal("the outbox did not drain")
	return nil
}

// When the parts of an earlier reply cannot be read, the repeat says so
// instead of letting the first part's state stand for the whole reply.
func TestRepeatedReplyWithoutPartStatesSaysTheyAreUnknown(t *testing.T) {
	server := &Server{}
	got := server.channelReplyResultText(t.Context(), domain.ChannelDelivery{ID: "channel_delivery_x", State: "delivered"}, false)
	if !strings.Contains(got, "cannot be read") || strings.Contains(got, "delivered") || !strings.Contains(got, "Nothing new was queued") {
		t.Fatalf("repeat without part states: %q", got)
	}
}

// Every connection the fixture pool opens waits for the writer like the
// Store's do, not just the first one: hold several at once and ask each.
func TestLegacyFixtureConnectionsWaitForTheWriterLikeTheStore(t *testing.T) {
	h := &multiSourceHarness{dataDir: t.TempDir()}
	raw := openLegacyFixtureDB(t, h)
	var conns []*sql.Conn
	for range 4 {
		conn, err := raw.Conn(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		conns = append(conns, conn)
	}
	for index, conn := range conns {
		var timeout, foreignKeys int
		if err := conn.QueryRowContext(t.Context(), `PRAGMA busy_timeout`).Scan(&timeout); err != nil {
			t.Fatal(err)
		}
		if err := conn.QueryRowContext(t.Context(), `PRAGMA foreign_keys`).Scan(&foreignKeys); err != nil {
			t.Fatal(err)
		}
		if timeout != 5000 || foreignKeys != 1 {
			t.Fatalf("connection %d: busy_timeout=%d foreign_keys=%d, want the Store's 5000 and 1", index, timeout, foreignKeys)
		}
	}
	if stats := raw.Stats(); stats.OpenConnections != len(conns) {
		t.Fatalf("held %d connections, the pool has %d open", len(conns), stats.OpenConnections)
	}
}
