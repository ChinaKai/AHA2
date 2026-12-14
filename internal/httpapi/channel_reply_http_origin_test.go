package httpapi

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// An HTTP caller names its own replies with request_id, and any token is
// allowed, "mcp-…" included. Two different request_ids are two replies even
// with the same text for the same message; the same request_id again is a
// retry of one. Where the reply came from is the endpoint it was sent to,
// never what its request_id looks like, so:
//   - "mcp-client-first" and "mcp-client-second" send twice, like
//     "client-first" and "client-second", and each retries on its own;
//   - an HTTP request_id shaped like the old MCP's ("mcp-" and 24 hex digits)
//     is still the caller's own token;
//   - an HTTP reply does not count as an MCP answer that says the same, and an
//     MCP answer does not swallow a later HTTP reply, even one whose request_id
//     is the MCP's own;
//   - all of this holds across a restart and for calls raced together.
func TestHTTPRequestIDsThatLookLikeMCPStayTheirOwnReplies(t *testing.T) {
	h := newMultiSourceHarness(t)
	h.mustBind(h.work.ID, h.groupA.ID, "")
	receipt := h.group(h.groupA, "http-origin-1", "omt_http_origin", "A：发结论")
	turn1 := h.nextTurn(h.work.ID)
	token1 := h.token(turn1)
	drainClaims(t, h) // the harness's own setup sends

	httpReply := func(h *multiSourceHarness, token, requestID, message string) string {
		t.Helper()
		response := agentRequest(t, h.server.URL+"/api/v1/agent/channel/replies", "POST", token, map[string]any{
			"request_id": requestID, "inbound_receipt_id": receipt.ID, "message": message,
		})
		defer response.Body.Close()
		var body struct {
			Delivery domain.ChannelDelivery `json:"delivery"`
		}
		if err := json.NewDecoder(response.Body).Decode(&body); err != nil || response.StatusCode != http.StatusCreated || body.Delivery.ID == "" {
			t.Fatalf("HTTP reply %s %q: status=%d delivery=%+v err=%v", requestID, message, response.StatusCode, body.Delivery, err)
		}
		return body.Delivery.ID
	}
	mcpReply := func(h *multiSourceHarness, token, message string) string {
		t.Helper()
		result := coreMCPCallTool(t, h.server.URL+"/api/v1/agent/channel/mcp", token, "channel_reply", map[string]any{"message": message, "inbound_receipt_id": receipt.ID})
		if result.IsError {
			t.Fatalf("MCP reply %q: %#v", message, result)
		}
		return result.Text
	}
	ids := map[string]string{}
	send := func(h *multiSourceHarness, token, requestID, message string) {
		t.Helper()
		id := httpReply(h, token, requestID, message)
		if earlier, ok := ids[requestID]; ok && earlier != id {
			t.Errorf("retry of %s got delivery %s, first got %s", requestID, id, earlier)
		}
		for other, otherID := range ids {
			if other != requestID && otherID == id {
				t.Errorf("request_id %s got the delivery of %s (%s)", requestID, other, id)
			}
		}
		ids[requestID] = id
		t.Logf("evidence HTTP %s %q -> %s", requestID, message, id)
	}

	// The same text for the same message under four request_ids, then each
	// retried.
	for _, requestID := range []string{"client-first", "client-second", "mcp-client-first", "mcp-client-second"} {
		send(h, token1, requestID, "同一句话")
	}
	for _, requestID := range []string{"client-first", "client-second", "mcp-client-first", "mcp-client-second"} {
		send(h, token1, requestID, "同一句话")
	}
	// Shaped like the old MCP's request ID, but the caller's own token.
	lookalike := sha256.Sum256([]byte("not the old algorithm"))
	lookalikeID := "mcp-" + hex.EncodeToString(lookalike[:12])
	send(h, token1, lookalikeID, "同一句话")

	// HTTP first, then MCP with the same text: the MCP answer is new, and its
	// own repeat is not.
	send(h, token1, "mcp-http-before-mcp", "HTTP 先说")
	mcpAfterHTTP := mcpReply(h, token1, "HTTP 先说")
	t.Logf("evidence MCP after HTTP %q -> %q", "HTTP 先说", mcpAfterHTTP)
	if mcpAfterHTTP != "Reply queued for the channel." {
		t.Errorf("an HTTP reply swallowed the MCP answer that says the same: %q", mcpAfterHTTP)
	}
	if again := mcpReply(h, token1, "HTTP 先说"); !strings.Contains(again, "already given") {
		t.Errorf("the MCP answer given again queued a new reply: %q", again)
	}
	// MCP first, then HTTP with the same text, under the MCP's own request ID
	// and under another "mcp-" token: both are new replies.
	mcpFirst := mcpReply(h, token1, "MCP 先说")
	t.Logf("evidence MCP %q -> %q", "MCP 先说", mcpFirst)
	send(h, token1, channelMCPRequestID(receipt.ID, "MCP 先说", nil, nil), "MCP 先说")
	send(h, token1, "mcp-http-after-mcp", "MCP 先说")
	if again := mcpReply(h, token1, "MCP 先说"); !strings.Contains(again, "already given") {
		t.Errorf("the MCP answer given again after the HTTP replies queued a new reply: %q", again)
	}

	// Raced: one request_id from four callers is one reply; four request_ids
	// are four.
	var wait sync.WaitGroup
	var mu sync.Mutex
	raced := map[string]bool{}
	for index := range 8 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			requestID := "mcp-race-same"
			if index%2 == 1 {
				requestID = fmt.Sprintf("mcp-race-%d", index)
			}
			response := agentRequest(t, h.server.URL+"/api/v1/agent/channel/replies", "POST", token1, map[string]any{
				"request_id": requestID, "inbound_receipt_id": receipt.ID, "message": "并发同一句",
			})
			defer response.Body.Close()
			var body struct {
				Delivery domain.ChannelDelivery `json:"delivery"`
			}
			if err := json.NewDecoder(response.Body).Decode(&body); err != nil || response.StatusCode != http.StatusCreated {
				t.Errorf("raced HTTP reply %s: status=%d err=%v", requestID, response.StatusCode, err)
				return
			}
			mu.Lock()
			raced[body.Delivery.ID] = true
			mu.Unlock()
		}()
	}
	wait.Wait()
	t.Logf("evidence raced HTTP replies: %d deliveries", len(raced))
	if len(raced) != 5 {
		t.Errorf("8 raced calls under 5 request_ids made %d deliveries, want 5", len(raced))
	}

	claimed := drainClaims(t, h)
	texts := map[string]int{}
	for _, item := range claimed {
		texts[fmt.Sprint(item.SemanticPayload["text"])]++
	}
	t.Logf("evidence claimable before the restart: %d %v", len(claimed), texts)
	// 5 request_ids for 同一句话, HTTP + MCP for each of the two crossed
	// texts (the MCP-first one also under a second HTTP token), 5 raced.
	want := map[string]int{"同一句话": 5, "HTTP 先说": 2, "MCP 先说": 3, "并发同一句": 5}
	for text, count := range want {
		if texts[text] != count {
			t.Errorf("the plugin claimed %q %d times, want %d (claimed %v)", text, texts[text], count, texts)
		}
	}

	// After a restart the retries still find their own rows, a new request_id
	// is a new reply, and the MCP answers are not given twice.
	h2 := h.restart()
	turn2 := h2.nextTurn(h.work.ID)
	token2 := h2.token(turn2)
	for attempt := 0; attempt < 20; attempt++ {
		if receipts, err := h2.database.TurnChannelReceipts(h2.ctx, h.work.ID, turn2.ID); err == nil && len(receipts) == 1 {
			break
		}
		response := agentRequest(t, h2.server.URL+"/api/v1/agent/turn/inbox/wait", "POST", token2, map[string]any{"after_cursor": 0, "timeout_seconds": 1})
		response.Body.Close()
	}
	send(h2, token2, "mcp-client-first", "同一句话")
	send(h2, token2, "client-second", "同一句话")
	send(h2, token2, "mcp-client-third", "同一句话")
	for _, text := range []string{"HTTP 先说", "MCP 先说"} {
		if again := mcpReply(h2, token2, text); !strings.Contains(again, "already given") {
			t.Errorf("after the restart the MCP answer %q queued again: %q", text, again)
		}
	}
	claimed = drainClaims(t, h2)
	t.Logf("evidence claimable after the restart: %d", len(claimed))
	if len(claimed) != 1 || claimed[0].ID != ids["mcp-client-third"] {
		t.Errorf("after the restart the plugin claimed %d rows, want only mcp-client-third's", len(claimed))
	}
	h2.executor.release <- struct{}{}
	waitForTaskStatus(t, h2.database, h.work.ID, domain.TaskWaitingUser)
}
