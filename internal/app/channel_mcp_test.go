package app

import (
	"errors"
	"testing"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

func TestChannelMCPReceiptAcceptsGroupAndPrivateTaskRoutes(t *testing.T) {
	t.Parallel()
	for name, endpoint := range map[string]string{
		"group":   domain.ChannelEndpointGroupDigitalHuman,
		"private": domain.ChannelEndpointAssistantDM,
	} {
		receipt, err := channelMCPReceipt(map[string]any{
			"endpoint":           endpoint,
			"route":              map[string]any{"mode": "task_route"},
			"inbound_receipt_id": "channel_inbox_1",
		})
		if err != nil || receipt != "channel_inbox_1" {
			t.Fatalf("%s: receipt=%q err=%v", name, receipt, err)
		}
	}

	for name, context := range map[string]map[string]any{
		"host": {
			"endpoint":           domain.ChannelEndpointGroupDigitalHuman,
			"route":              map[string]any{"mode": "conversation_host"},
			"inbound_receipt_id": "channel_inbox_1",
		},
		"private host": {
			"endpoint":           domain.ChannelEndpointAssistantDM,
			"route":              map[string]any{"mode": "conversation_host"},
			"inbound_receipt_id": "channel_inbox_1",
		},
		"unknown endpoint": {
			"endpoint":           "unknown",
			"route":              map[string]any{"mode": "task_route"},
			"inbound_receipt_id": "channel_inbox_1",
		},
		"missing receipt": {
			"endpoint": domain.ChannelEndpointAssistantDM,
			"route":    map[string]any{"mode": "task_route"},
		},
	} {
		if _, err := channelMCPReceipt(context); !errors.Is(err, ErrAgentCallForbidden) {
			t.Fatalf("%s: err=%v, want ErrAgentCallForbidden", name, err)
		}
	}
}

func TestHostDecisionReceipt(t *testing.T) {
	owner := store.TurnChannelReceipt{ReceiptID: "owner", RouteMode: "group_qa", Context: map[string]any{
		"route": map[string]any{"mode": "group_qa"}, "provider": "feishu", "endpoint": domain.ChannelEndpointGroupDigitalHuman, "mentioned_owner": true,
	}}
	bot := store.TurnChannelReceipt{ReceiptID: "bot", RouteMode: "group_qa"}
	if id, err := hostDecisionReceipt([]store.TurnChannelReceipt{owner}); err != nil || id != owner.ReceiptID {
		t.Fatalf("single owner wake: %q %v", id, err)
	}
	for _, items := range [][]store.TurnChannelReceipt{{bot}, {owner, bot}, {bot, owner}} {
		id, err := hostDecisionReceipt(items)
		routeErr, ok := store.IsChannelRouteError(err)
		if id != "" || !ok || routeErr.Code != store.ChannelRouteErrorReceiptRequired {
			t.Fatalf("expected explicit receipt requirement: %q %v", id, err)
		}
	}
	if _, err := channelMCPReceipt(owner.Context); !errors.Is(err, ErrAgentCallForbidden) {
		t.Fatal("host decision granted routed reply")
	}
}
