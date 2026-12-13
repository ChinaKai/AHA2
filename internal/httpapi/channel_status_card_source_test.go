package httpapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// statusCardFixture is the Web test's copy of the status cards this test
// reads back from the conversation API, with volatile IDs and times replaced.
// AHA2_UPDATE_STATUS_CARD_FIXTURE=1 rewrites it from the real cards.
var statusCardFixture = filepath.Join("..", "..", "web", "tests", "fixtures", "multi_source_status_cards.json")

// One Turn of a normal Task bound to groups A and B (same name) and the Owner
// private chat: A is acknowledged and later answered, B's first topic is
// answered, B's second topic is closed without a reply and the private chat
// is answered. The status cards the Web reads back name each message's own
// instance, conversation, endpoint and topic, including the card that has no
// reply; the private chat stays a private chat instead of taking the Owner's
// name. A's acknowledgement and its final answer are two cards for one
// receipt, so there are more cards than receipts and both counts are checked.
func TestStatusCardsKeepEachMessagesSource(t *testing.T) {
	h := newMultiSourceHarness(t)
	for _, conversationID := range []string{h.groupA.ID, h.privateChat.ConversationID, h.groupB.ID} {
		h.mustBind(h.work.ID, conversationID, "")
	}
	receiptA := h.group(h.groupA, "a-1", "omt_a1", "A：跑回归")
	turn := h.nextTurn(h.work.ID)
	token := h.token(turn)
	mcp := h.server.URL + "/api/v1/agent/channel/mcp"
	call := func(name string, arguments map[string]any) {
		t.Helper()
		if result := coreMCPCallTool(t, mcp, token, name, arguments); result.IsError {
			t.Fatalf("%s %v=%#v", name, arguments, result)
		}
	}
	call("channel_reply", map[string]any{"message": "A 已开始"})
	var live []domain.LiveInboxMessage
	var cursor int64
	receiptB1 := h.group(h.groupB, "b-1", "omt_b1", "B：版本号？")
	h.takeLive(token, &cursor, &live, 1)
	receiptB2 := h.group(h.groupB, "b-2", "omt_b2", "B：仅通知，无需回复")
	h.takeLive(token, &cursor, &live, 2)
	receiptDM := h.private("dm-1", "私聊：结论发我")
	h.takeLive(token, &cursor, &live, 3)
	call("channel_reply", map[string]any{"message": "B 版本 1.2", "inbound_receipt_id": receiptB1.ID})
	call("channel_reply_decision", map[string]any{"reason": "通知类消息，无需回复", "inbound_receipt_id": receiptB2.ID})
	call("channel_reply", map[string]any{"message": "私聊：稍后发你", "inbound_receipt_id": receiptDM.ID})
	call("channel_reply", map[string]any{"message": "A 回归通过", "inbound_receipt_id": receiptA.ID})
	h.executor.release <- struct{}{}
	waitForTaskStatus(t, h.database, h.work.ID, domain.TaskWaitingUser)

	response := requestJSON(t, h.client, http.MethodGet, h.server.URL+"/api/v1/tasks/"+h.work.ID+"/agents/main/conversation?limit=200", nil, h.csrf)
	var page struct {
		Conversation domain.ConversationPage `json:"conversation"`
	}
	decodeResponse(t, response, &page)
	var cards []domain.ConversationItem
	for _, item := range page.Conversation.Items {
		if item.Kind == "agent_channel_route" && item.Payload["status_card"] == true {
			cards = append(cards, item)
		}
	}
	receipts := map[string]int{}
	for _, card := range cards {
		receipts[fmt.Sprint(card.Payload["inbound_receipt_id"])]++
	}
	// Two counts, kept apart: 5 cards for 4 receipts (A has two).
	if len(cards) != 5 || len(receipts) != 4 || receipts[receiptA.ID] != 2 {
		t.Fatalf("cards=%d receipts=%v", len(cards), receipts)
	}
	t.Logf("evidence status cards: %d cards for %d receipts (receipt-A has %d)", len(cards), len(receipts), receipts[receiptA.ID])

	type source struct{ conversation, instance, endpoint, name, thread, status string }
	want := map[string]source{
		receiptA.ID:  {h.groupA.ID, "团队飞书", domain.ChannelEndpointGroupDigitalHuman, "研发群", "omt_a1", "replied"},
		receiptB1.ID: {h.groupB.ID, "团队飞书", domain.ChannelEndpointGroupDigitalHuman, "研发群", "omt_b1", "replied"},
		receiptB2.ID: {h.groupB.ID, "团队飞书", domain.ChannelEndpointGroupDigitalHuman, "研发群", "omt_b2", "not_replied"},
		receiptDM.ID: {h.privateChat.ConversationID, "团队飞书", domain.ChannelEndpointAssistantDM, "", "", "replied"},
	}
	for _, card := range cards {
		receiptID := fmt.Sprint(card.Payload["inbound_receipt_id"])
		channel, _ := card.Payload["channel"].(map[string]any)
		text := func(key string) string { value, _ := channel[key].(string); return value }
		got := source{text("conversation_id"), text("instance_name"), text("endpoint_kind"), text("display_name"), text("thread_id"), fmt.Sprint(card.Payload["message_status"])}
		if got != want[receiptID] || text("instance_id") != h.instance.ID {
			t.Errorf("card for %s: source=%+v instance_id=%s, want %+v", receiptID, got, text("instance_id"), want[receiptID])
		}
	}
	// A's two cards carry their own reply each.
	var aReplies []string
	for _, card := range cards {
		if card.Payload["inbound_receipt_id"] == receiptA.ID {
			aReplies = append(aReplies, fmt.Sprint(card.Payload["reply_message"]))
		}
	}
	slices.Sort(aReplies)
	if strings.Join(aReplies, "|") != "A 回归通过|A 已开始" {
		t.Fatalf("A cards replies=%v", aReplies)
	}

	fixture := statusCardFixtureJSON(t, cards, map[string]string{
		receiptA.ID: "receipt-a", receiptB1.ID: "receipt-b1", receiptB2.ID: "receipt-b2", receiptDM.ID: "receipt-dm",
		h.privateChat.ConversationID: "conversation-private", h.work.ID: "task-work", turn.ID: "turn-1", turn.RoundID: "round-1",
	})
	if os.Getenv("AHA2_UPDATE_STATUS_CARD_FIXTURE") == "1" {
		if err := os.MkdirAll(filepath.Dir(statusCardFixture), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(statusCardFixture, fixture, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	committed, err := os.ReadFile(statusCardFixture)
	if err != nil {
		t.Fatalf("read %s (AHA2_UPDATE_STATUS_CARD_FIXTURE=1 writes it): %v", statusCardFixture, err)
	}
	if !bytes.Equal(committed, fixture) {
		t.Fatalf("%s differs from the cards the server returns; rerun with AHA2_UPDATE_STATUS_CARD_FIXTURE=1 and review the diff\n%s", statusCardFixture, fixture)
	}
}

var (
	statusCardTime     = regexp.MustCompile(`"\d{4}-\d{2}-\d{2}T[0-9:.]+Z"`)
	statusCardVolatile = regexp.MustCompile(`(conversation_channel_(?:status|reply)|channel_delivery|channel_source_event)_[0-9a-f]+`)
)

// statusCardFixtureJSON keeps what the Web renders from each card and
// replaces IDs and times that change on every run.
func statusCardFixtureJSON(t *testing.T, cards []domain.ConversationItem, aliases map[string]string) []byte {
	t.Helper()
	type fixtureCard struct {
		Sequence    int64          `json:"sequence"`
		ID          string         `json:"id"`
		TaskID      string         `json:"task_id"`
		TurnID      string         `json:"turn_id"`
		AgentID     string         `json:"agent_id"`
		FromAgentID string         `json:"from_agent_id"`
		RouteKind   string         `json:"route_kind"`
		Category    string         `json:"category"`
		Kind        string         `json:"kind"`
		Summary     string         `json:"summary"`
		Payload     map[string]any `json:"payload"`
		CreatedAt   string         `json:"created_at"`
	}
	out := make([]fixtureCard, 0, len(cards))
	for index, card := range cards {
		out = append(out, fixtureCard{
			Sequence: int64(index + 1), ID: card.ID, TaskID: card.TaskID, TurnID: card.TurnID, AgentID: card.AgentID,
			FromAgentID: card.FromAgentID, RouteKind: card.RouteKind, Category: card.Category, Kind: card.Kind,
			Summary: card.Summary, Payload: card.Payload, CreatedAt: "2026-12-14T00:00:00Z",
		})
	}
	raw, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for real, alias := range aliases {
		text = strings.ReplaceAll(text, real, alias)
	}
	seen := map[string]string{}
	text = statusCardVolatile.ReplaceAllStringFunc(text, func(id string) string {
		if seen[id] == "" {
			seen[id] = fmt.Sprintf("%s-%d", id[:strings.LastIndex(id, "_")], len(seen)+1)
		}
		return seen[id]
	})
	text = statusCardTime.ReplaceAllString(text, `"2026-12-14T00:00:00Z"`)
	return []byte(text + "\n")
}
