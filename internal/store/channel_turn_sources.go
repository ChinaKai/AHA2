package store

import (
	"context"
	"database/sql"
)

// A Main Turn can receive channel messages from the Owner private chat and
// from several bound groups and topics: the starting batch takes one group
// source, and the live inbox adds the others while the Turn runs. Each message
// keeps its own receipt, so every channel action names the message it acts on.
// Only when all of them come from one conversation and topic may a call omit
// the receipt and fall back to the Turn's channel context.

// TurnChannelReceipt is one channel message delivered to a Turn.
type TurnChannelReceipt struct {
	ReceiptID      string
	ConversationID string
	ThreadID       string
	Endpoint       string
	InstanceName   string
	DisplayName    string
	RouteMode      string
	ActorRole      string
	Context        map[string]any
}

// Source is the conversation and topic the message came from.
func (receipt TurnChannelReceipt) Source() string {
	return receipt.ConversationID + "\x00" + receipt.ThreadID
}

var turnChannelReceiptsQuery = `
	SELECT payload_json FROM agent_inbox
	WHERE sequence IN (` + turnInboxSequences("?1", "'main'",
	"(SELECT inbox_batch_id FROM turns WHERE id=?2 AND task_id=?1)", "?2") + `)
	  AND json_extract(payload_json,'$.channel_receipt_id') IS NOT NULL
	ORDER BY sequence`

// TurnChannelReceipts lists the channel messages delivered to a Main Turn
// (starting batch and live inbox), oldest first, one entry per receipt.
func (s *Store) TurnChannelReceipts(ctx context.Context, taskID, turnID string) ([]TurnChannelReceipt, error) {
	if taskID == "" || turnID == "" {
		return nil, sql.ErrNoRows
	}
	rows, err := s.db.QueryContext(ctx, turnChannelReceiptsQuery, taskID, turnID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	receipts := []TurnChannelReceipt{}
	seen := map[string]bool{}
	for rows.Next() {
		var payloadJSON string
		if err := rows.Scan(&payloadJSON); err != nil {
			return nil, err
		}
		payload := decodeJSON(payloadJSON, map[string]any{})
		receiptID := stringValue(payload["channel_receipt_id"])
		channelContext, _ := payload["channel_context"].(map[string]any)
		if receiptID == "" || seen[receiptID] || len(channelContext) == 0 {
			continue
		}
		seen[receiptID] = true
		route, _ := channelContext["route"].(map[string]any)
		actor, _ := channelContext["actor"].(map[string]any)
		receipts = append(receipts, TurnChannelReceipt{
			ReceiptID: receiptID, ConversationID: stringValue(channelContext["conversation_id"]),
			ThreadID: stringValue(channelContext["thread_id"]), Endpoint: stringValue(channelContext["endpoint"]),
			InstanceName: stringValue(channelContext["instance_name"]), DisplayName: stringValue(channelContext["chat_display_name"]),
			RouteMode: stringValue(route["mode"]), ActorRole: stringValue(actor["role"]), Context: channelContext,
		})
	}
	return receipts, rows.Err()
}

// TurnChannelSourcesError reports that a Turn's channel messages come from
// more than one conversation or topic, so a call without a receipt cannot
// tell which one it means. It is nil for zero or one source.
func TurnChannelSourcesError(receipts []TurnChannelReceipt) error {
	sources := map[string]bool{}
	for _, receipt := range receipts {
		sources[receipt.Source()] = true
	}
	if len(sources) < 2 {
		return nil
	}
	return channelReceiptRequired(receipts, "本轮收到了多个会话或话题的渠道消息，请用 inbound_receipt_id 指定这次处理的是哪一条")
}

// TurnLiveChannelReceiptsError is the refusal for a Turn that did not start
// from a channel message (the Owner's Web, for example) but took channel
// messages live: there is no default message to act for, so a call must name
// one, and the refusal lists those that arrived. Nil when none did.
func TurnLiveChannelReceiptsError(receipts []TurnChannelReceipt) error {
	if len(receipts) == 0 {
		return nil
	}
	return channelReceiptRequired(receipts, "本轮不是由渠道消息开始的，渠道消息是中途到达的；请用 inbound_receipt_id 指定这次处理的是哪一条")
}

func channelReceiptRequired(receipts []TurnChannelReceipt, message string) error {
	targets := make([]ChannelRouteTarget, 0, len(receipts))
	for _, receipt := range receipts {
		targets = append(targets, ChannelRouteTarget{
			ConversationID: receipt.ConversationID, InstanceName: receipt.InstanceName, EndpointKind: receipt.Endpoint,
			DisplayName: receipt.DisplayName, ReceiptID: receipt.ReceiptID, ThreadID: receipt.ThreadID,
		})
	}
	return &ChannelRouteError{Code: ChannelRouteErrorReceiptRequired, Message: message, Targets: targets}
}
