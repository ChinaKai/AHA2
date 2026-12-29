package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

type channelInboundStatus struct {
	receiptID string
	content   string
	payload   map[string]any
}

var channelStatusInboxQuery = `
	SELECT content,payload_json FROM agent_inbox
	WHERE sequence IN (` + turnInboxScope + `)
	  AND json_extract(payload_json,'$.channel_receipt_id') IS NOT NULL
	ORDER BY sequence`

var channelReceiptDeliveredQuery = `
	SELECT EXISTS(
		SELECT 1 FROM agent_inbox WHERE sequence IN (` + turnInboxScope + `)
		  AND json_extract(payload_json,'$.channel_receipt_id')=?5
	)`

var channelContextForReceiptQuery = `
	SELECT payload_json FROM agent_inbox
	WHERE sequence IN (` + turnInboxSequences("?1", "'main'",
	"(SELECT inbox_batch_id FROM turns WHERE id=?2 AND task_id=?1)", "?2") + `)
	  AND json_extract(payload_json,'$.channel_receipt_id')=?3
	ORDER BY sequence DESC LIMIT 1`

// channelStatusSource is where a status card's message came from, taken from
// the inbound message itself so every card (replied, not replied, failed)
// names the same instance, conversation, endpoint and topic. A Task can hold
// the Owner private chat and several groups that share a name, so a card
// keeps the conversation ID for its tag and never fills a conversation name
// with the sender's name: a private chat has no name of its own. The reply's
// channel only fills what an older inbound record did not carry.
func channelStatusSource(channelContext, replyChannel map[string]any) map[string]any {
	source := map[string]any{
		"conversation_id": stringValue(channelContext["conversation_id"]),
		"instance_id":     stringValue(channelContext["instance_id"]),
		"instance_name":   stringValue(channelContext["instance_name"]),
		"endpoint_kind":   stringValue(channelContext["endpoint"]),
		"display_name":    stringValue(channelContext["chat_display_name"]),
		"thread_id":       stringValue(channelContext["thread_id"]),
	}
	for key, value := range source {
		if value == "" {
			if fallback := stringValue(replyChannel[key]); fallback != "" {
				source[key] = fallback
			} else {
				delete(source, key)
			}
		}
	}
	return source
}

// ReconcileChannelMessageStatuses creates or updates one Web-visible status card
// for every channel receipt delivered to the current main Turn.
func (s *Store) ReconcileChannelMessageStatuses(
	ctx context.Context,
	taskID, turnID, receiptFilter, terminalState, reason, reasonText string,
	at time.Time,
) ([]domain.ConversationItem, error) {
	if taskID == "" || turnID == "" {
		return nil, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	var roundID, inboxBatchID, replyDecision string
	if err := tx.QueryRowContext(ctx, `
		SELECT round_id,inbox_batch_id,channel_reply_decision
		FROM turns WHERE id=? AND task_id=?`,
		turnID, taskID,
	).Scan(&roundID, &inboxBatchID, &replyDecision); err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, channelStatusInboxQuery, taskID, "main", inboxBatchID, turnID)
	if err != nil {
		return nil, err
	}
	ordered := []channelInboundStatus{}
	seen := map[string]bool{}
	for rows.Next() {
		var content, payloadJSON string
		if err := rows.Scan(&content, &payloadJSON); err != nil {
			rows.Close()
			return nil, err
		}
		payload := decodeJSON(payloadJSON, map[string]any{})
		receiptID := strings.TrimSpace(fmt.Sprint(payload["channel_receipt_id"]))
		if receiptID == "" || receiptID == "<nil>" || seen[receiptID] ||
			(receiptFilter != "" && receiptID != receiptFilter) {
			continue
		}
		seen[receiptID] = true
		ordered = append(ordered, channelInboundStatus{receiptID: receiptID, content: content, payload: payload})
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}

	items := make([]domain.ConversationItem, 0, len(ordered))
	for _, inbound := range ordered {
		channelContext, _ := inbound.payload["channel_context"].(map[string]any)
		route, _ := channelContext["route"].(map[string]any)
		hostEnd := route["mode"] == "group_qa" && channelContext["mentioned_owner"] == true && terminalState == "decided_end" && receiptFilter == inbound.receiptID
		if !hostEnd && strings.TrimSpace(fmt.Sprint(route["mode"])) != "task_route" {
			continue
		}
		replyPayload, replyItemID, replyFound, err := channelReplyPayloadTx(ctx, tx, taskID, inbound.receiptID)
		if err != nil {
			return nil, err
		}
		inboundDecision, inboundReason := replyDecision, reasonText
		if threadID, topicScoped := channelContext["thread_id"].(string); topicScoped {
			inboundDecision, inboundReason, err = channelTopicDecisionTx(ctx, tx, turnID, stringValue(channelContext["conversation_id"]), threadID)
			if err != nil {
				return nil, err
			}
		}
		receiptEnd := ""
		if terminalState == "decided_end" && receiptFilter == inbound.receiptID {
			receiptEnd = reasonText
		} else if receiptEnd, err = channelReceiptEndReasonTx(ctx, tx, taskID, inbound.receiptID); err != nil {
			return nil, err
		}
		if receiptEnd != "" {
			inboundDecision, inboundReason = "end", receiptEnd
		}
		messageStatus, statusReason := channelStatusOutcome(
			terminalState, reason, inboundDecision, replyFound,
		)
		if messageStatus == "" {
			continue
		}
		statusReasonText := receiptEnd
		if messageStatus == "not_replied" && statusReason == "reply_decision_end" {
			statusReasonText = strings.TrimSpace(inboundReason)
			if statusReasonText == "" {
				statusReasonText, err = channelStatusReasonTextTx(ctx, tx, taskID, inbound.receiptID)
				if err != nil {
					return nil, err
				}
			}
		}
		actor, _ := channelContext["actor"].(map[string]any)
		inboundMessage := compactChannelReply(inbound.content)
		replyMessage := strings.TrimSpace(stringValue(replyPayload["message"]))
		message := inboundMessage
		if messageStatus == "replied" && replyMessage != "" {
			message = replyMessage
		}
		itemID := stableStoreID("conversation_channel_status", taskID, inbound.receiptID)
		if replyFound && replyItemID != "" {
			itemID = replyItemID
		}
		replyChannel, _ := replyPayload["channel"].(map[string]any)
		channelPayload := channelStatusSource(channelContext, replyChannel)
		recipientPayload := map[string]any{
			"identity_link_id": stringValue(actor["identity_link_id"]),
			"display_name":     stringValue(actor["display_name"]),
			"is_bot":           boolValue(actor["is_bot"]),
		}
		if replyRecipient, ok := replyPayload["recipient"].(map[string]any); ok {
			for key, value := range replyRecipient {
				recipientPayload[key] = value
			}
		}
		item := normalizeConversationItem(domain.ConversationItem{
			ID:     itemID,
			TaskID: taskID, RoundID: roundID, TurnID: turnID,
			AgentID: "aha", StreamAgentID: "main", FromAgentID: "aha", ToAgentID: "main",
			RouteKind: "channel_route", Category: "update", Kind: "agent_channel_route",
			Summary: channelStatusSummary(messageStatus, statusReason),
			Payload: map[string]any{
				"status_card":        true,
				"message_status":     messageStatus,
				"status_reason":      statusReason,
				"status_reason_text": statusReasonText,
				"reply_decision":     inboundDecision,
				"is_bot_dialogue":    boolValue(actor["is_bot"]),
				"message":            message,
				"inbound_message":    inboundMessage,
				"reply_message":      replyMessage,
				"inbound_receipt_id": inbound.receiptID,
				"delivery_state":     stringValue(replyPayload["delivery_state"]),
				"delivery_id":        stringValue(replyPayload["delivery_id"]),
				"channel":            channelPayload,
				"recipient":          recipientPayload,
				"actor": map[string]any{
					"display_name": stringValue(actor["display_name"]),
					"is_bot":       boolValue(actor["is_bot"]),
				},
			},
			CreatedAt: at,
		})
		if receiptEnd != "" {
			item.Payload["receipt_reply_end"] = receiptEnd
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO conversation_items(
				id,task_id,round_id,turn_id,agent_id,stream_agent_id,from_agent_id,to_agent_id,
				route_kind,category,kind,summary,payload_json,created_at
			) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)
			ON CONFLICT(id) DO UPDATE SET
				turn_id=excluded.turn_id,route_kind=excluded.route_kind,
				category=excluded.category,kind=excluded.kind,summary=excluded.summary,
				payload_json=excluded.payload_json,created_at=excluded.created_at`,
			item.ID, item.TaskID, item.RoundID, item.TurnID, item.AgentID, item.StreamAgentID,
			item.FromAgentID, item.ToAgentID, item.RouteKind, item.Category, item.Kind,
			item.Summary, encodeJSON(item.Payload), timeString(item.CreatedAt),
		); err != nil {
			return nil, err
		}
		if err := tx.QueryRowContext(ctx, `SELECT sequence FROM conversation_items WHERE id=?`, item.ID).Scan(&item.Sequence); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return items, nil
}

func (s *Store) ChannelReceiptDeliveredToTurn(
	ctx context.Context,
	taskID, inboxBatchID, turnID, receiptID string,
) (bool, error) {
	if taskID == "" || receiptID == "" || (inboxBatchID == "" && turnID == "") {
		return false, nil
	}
	var delivered bool
	err := s.db.QueryRowContext(ctx, channelReceiptDeliveredQuery,
		taskID, "main", inboxBatchID, turnID, receiptID).Scan(&delivered)
	return delivered, err
}

func (s *Store) ChannelContextForReceipt(
	ctx context.Context,
	taskID, turnID, receiptID string,
) (map[string]any, error) {
	if taskID == "" || turnID == "" || receiptID == "" {
		return nil, sql.ErrNoRows
	}
	var payloadJSON string
	err := s.db.QueryRowContext(ctx, channelContextForReceiptQuery, taskID, turnID, receiptID).Scan(&payloadJSON)
	if err != nil {
		return nil, err
	}
	payload := decodeJSON(payloadJSON, map[string]any{})
	channelContext, ok := payload["channel_context"].(map[string]any)
	if !ok || len(channelContext) == 0 {
		return nil, sql.ErrNoRows
	}
	return channelContext, nil
}

func (s *Store) HasActiveTaskGroupRoute(ctx context.Context, taskID string) (bool, error) {
	return s.hasActiveTaskRoute(ctx, taskID, domain.ChannelEndpointGroupDigitalHuman)
}

// HasActiveChannelTaskRoute reports whether the Task is currently routed by a
// private assistant or group conversation in task_route mode. Both route modes
// have no automatic reply mirror and use the narrow channel MCP instead.
func (s *Store) HasActiveChannelTaskRoute(ctx context.Context, taskID string) (bool, error) {
	return s.hasActiveTaskRoute(ctx, taskID,
		domain.ChannelEndpointGroupDigitalHuman, domain.ChannelEndpointAssistantDM)
}

func (s *Store) hasActiveTaskRoute(ctx context.Context, taskID string, endpointKinds ...string) (bool, error) {
	if strings.TrimSpace(taskID) == "" || len(endpointKinds) == 0 {
		return false, nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(endpointKinds)), ",")
	args := make([]any, 0, len(endpointKinds)+1)
	args = append(args, taskID)
	for _, kind := range endpointKinds {
		args = append(args, kind)
	}
	var active bool
	err := s.db.QueryRowContext(ctx, `
		SELECT EXISTS(
			SELECT 1
			FROM channel_task_routes route
			JOIN channel_conversations conversation ON conversation.id=route.conversation_id
			JOIN channel_endpoints endpoint ON endpoint.id=conversation.endpoint_id
			WHERE route.target_task_id=? AND route.state='active'
			  AND conversation.status='active'
			  AND endpoint.kind IN (`+placeholders+`)
		)`, args...).Scan(&active)
	return active, err
}

// The receipt index is sparse: ordinary conversation payloads have no receipt
// field. Guard json_extract so legacy malformed payloads cannot fail migration.
const channelStatusReceiptSQL = `CASE WHEN json_valid(payload_json) THEN json_extract(payload_json,'$.inbound_receipt_id') END`
const channelStatusReceiptFilter = `(` + channelStatusReceiptSQL + `)=? AND (` + channelStatusReceiptSQL + `) IS NOT NULL`

const channelReceiptEndReasonSQL = `
	SELECT COALESCE(json_extract(payload_json,'$.receipt_reply_end'),'')
	FROM conversation_items
	WHERE task_id=? AND ` + channelStatusReceiptFilter + ` AND kind='agent_channel_route'
	  AND json_extract(payload_json,'$.status_card')=1
	ORDER BY sequence DESC LIMIT 1`

const channelStatusReasonTextSQL = `
	SELECT COALESCE(json_extract(payload_json,'$.status_reason_text'),'')
	FROM conversation_items
	WHERE task_id=? AND ` + channelStatusReceiptFilter + `
	  AND json_extract(payload_json,'$.status_card')=1
	ORDER BY sequence DESC LIMIT 1`

const channelReplyPayloadSQL = `
	SELECT id,payload_json FROM conversation_items
	WHERE task_id=? AND ` + channelStatusReceiptFilter + `
	  AND (kind='agent_channel_reply' OR json_extract(payload_json,'$.message_status')='replied')
	ORDER BY sequence DESC LIMIT 1`

func channelReceiptEndReasonTx(ctx context.Context, tx *sql.Tx, taskID, receiptID string) (string, error) {
	var reason string
	err := tx.QueryRowContext(ctx, channelReceiptEndReasonSQL,
		taskID, receiptID,
	).Scan(&reason)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return reason, err
}

func channelStatusReasonTextTx(ctx context.Context, tx *sql.Tx, taskID, receiptID string) (string, error) {
	var reasonText string
	err := tx.QueryRowContext(ctx, channelStatusReasonTextSQL,
		taskID, receiptID,
	).Scan(&reasonText)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return strings.TrimSpace(reasonText), err
}

func channelReplyPayloadTx(ctx context.Context, tx *sql.Tx, taskID, receiptID string) (map[string]any, string, bool, error) {
	var itemID, payloadJSON string
	err := tx.QueryRowContext(ctx, channelReplyPayloadSQL,
		taskID, receiptID,
	).Scan(&itemID, &payloadJSON)
	if err == sql.ErrNoRows {
		return map[string]any{}, "", false, nil
	}
	if err != nil {
		return nil, "", false, err
	}
	return decodeJSON(payloadJSON, map[string]any{}), itemID, true, nil
}

func channelStatusOutcome(terminalState, overrideReason, replyDecision string, replied bool) (string, string) {
	if replied {
		return "replied", ""
	}
	if replyDecision == "end" {
		return "not_replied", "reply_decision_end"
	}
	switch terminalState {
	case "decided_continue":
		return "pending_reply", "reply_decision_continue"
	case "reply_rejected":
		return "not_replied", overrideReason
	case "succeeded":
		return "not_replied", "no_channel_reply"
	case "failed":
		return "failed", "turn_failed"
	case "interrupted":
		return "interrupted", "turn_interrupted"
	default:
		return "", ""
	}
}

func channelStatusSummary(status, reason string) string {
	switch status {
	case "replied":
		return "AHA 渠道回复已生成"
	case "pending_reply":
		return "AHA 渠道回复待生成"
	case "failed":
		return "AHA 渠道消息处理失败"
	case "interrupted":
		return "AHA 渠道消息处理已中断"
	default:
		if reason == "reply_decision_end" {
			return "AHA 已处理并选择不回复"
		}
		if reason == "no_channel_reply" {
			return "AHA 未提交渠道回复或无需回复决策"
		}
		return "AHA 已处理但未生成渠道回复"
	}
}

func stringValue(value any) string {
	text := strings.TrimSpace(fmt.Sprint(value))
	if text == "<nil>" {
		return ""
	}
	return text
}

func boolValue(value any) bool {
	result, _ := value.(bool)
	return result
}

// ExplicitChannelTurnOutcome reads channel actions persisted by the server
// for this Turn. A status card generated just because time ran out or the
// backend stopped does not prove a reply or a decision to end.
func (s *Store) ExplicitChannelTurnOutcome(ctx context.Context, taskID, turnID string) (replied, ended bool, err error) {
	err = s.db.QueryRowContext(ctx, `
		SELECT
			COALESCE(MAX(json_extract(payload_json,'$.message_status')='replied'
				AND COALESCE(json_extract(payload_json,'$.delivery_id'),'')<>''),0),
			COALESCE(MAX(json_extract(payload_json,'$.message_status')='not_replied'
				AND json_extract(payload_json,'$.status_reason')='reply_decision_end'),0)
		FROM conversation_items
		WHERE task_id=? AND turn_id=? AND kind='agent_channel_route'
		  AND json_extract(payload_json,'$.status_card')=1`, taskID, turnID).Scan(&replied, &ended)
	return
}
