package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func (s *Store) AppendChannelSourceAndProject(ctx context.Context, source domain.ChannelSourceEvent, coalesceKey string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	targets, err := channelTargetsTx(ctx, tx, source, "")
	if err != nil {
		return err
	}
	if err := projectChannelTx(ctx, tx, source, coalesceKey, targets); err != nil {
		return err
	}
	return tx.Commit()
}

// The snapshot includes the binding, not just the address. A replacement
// subscription to the same conversation cannot inherit old messages.
type channelTarget struct {
	SubscriptionID, InstanceID, ConversationID, Kind, EndpointKind string
	RouteID, ChatID, SenderID, OwnerLink, AppID                    string
	ReceiptID, ThreadID, Decision                                  string
	IsBot                                                          bool
	BotTurns                                                       int
}

func channelTargetsTx(ctx context.Context, tx *sql.Tx, source domain.ChannelSourceEvent, frozen string) ([]channelTarget, error) {
	// Availability gates new work only. A terminal route release preserves
	// queued replies until an explicit rebind, just as at delivery claim.
	rows, err := tx.QueryContext(ctx, `
		SELECT sub.id,sub.instance_id,sub.conversation_id,sub.kind,endpoint.kind,
			COALESCE(sub.route_id,''),conversation.external_chat_id,conversation.external_sender_id,
			COALESCE(conversation.owner_identity_link_id,''),instance.app_id
		FROM channel_subscriptions sub
		JOIN channel_instances instance ON instance.id=sub.instance_id
		JOIN channel_conversations conversation ON conversation.id=sub.conversation_id
		JOIN channel_endpoints endpoint ON endpoint.id=conversation.endpoint_id
		LEFT JOIN channel_task_routes route ON route.id=sub.route_id
		WHERE (sub.state='active' AND (sub.kind<>'task_route' OR route.state='active')
			OR (?1 AND sub.state='closed' AND sub.kind='task_route' AND route.state='exited' AND route.exit_reason=?2))
		  AND (?1 OR instance.status IN ('ready','degraded'))
		  AND conversation.status='active' AND instance.retired_at=''
		  AND (conversation.owner_identity_link_id IS NULL OR EXISTS (
		      SELECT 1 FROM channel_identity_links owner WHERE owner.id=conversation.owner_identity_link_id
		        AND owner.instance_id=sub.instance_id AND owner.status='active' AND owner.role='owner'))
		  AND (NOT ?1 OR sub.id IN (SELECT json_extract(value,'$.SubscriptionID') FROM json_each(NULLIF(?5,''))))
		  AND ((sub.kind IN ('task_route','conversation_host') AND sub.source_task_id=?3)
		       OR (sub.kind='owner_global' AND ?4 AND COALESCE(json_extract(instance.config_json,'$.notify_task_status'),0)=1
		           AND NOT EXISTS(SELECT 1 FROM channel_conversations WHERE host_task_id=?3)
		           AND NOT EXISTS(SELECT 1 FROM channel_task_routes WHERE instance_id=sub.instance_id AND target_task_id=?3 AND state='active')))`,
		frozen != "", channelTerminalRouteExitReason, source.TaskID, source.EventClass == "status", frozen)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var targets []channelTarget
	for rows.Next() {
		var item channelTarget
		if err := rows.Scan(&item.SubscriptionID, &item.InstanceID, &item.ConversationID, &item.Kind, &item.EndpointKind,
			&item.RouteID, &item.ChatID, &item.SenderID, &item.OwnerLink, &item.AppID); err != nil {
			return nil, err
		}
		if !channelSubscriptionAllows(item.EndpointKind, item.Kind, source.EventClass, source.EventType) {
			continue
		}
		if item.EndpointKind == domain.ChannelEndpointGroupDigitalHuman && source.EventType == "agent_reply" {
			matches, err := channelGroupReplyMatchesRoundTx(ctx, tx, source.TaskID, source.RoundID, item.ConversationID)
			if err != nil {
				return nil, err
			}
			if !matches {
				continue
			}
			state, err := channelGroupReplyStateTx(ctx, tx, source.TaskID, source.RoundID, source.TurnID, item.ConversationID, "")
			if err != nil {
				return nil, err
			}
			if !state.matches {
				continue
			}
			item.ReceiptID, item.ThreadID = state.receiptID, state.threadID
			item.IsBot, item.Decision, item.BotTurns = state.isBot, state.decision, state.turnCount
		}
		targets = append(targets, item)
	}
	return targets, rows.Err()
}

func projectChannelTx(ctx context.Context, tx *sql.Tx, source domain.ChannelSourceEvent, coalesceKey string, targets []channelTarget) error {
	if source.SourceRevision < 1 {
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(source_revision),0)+1 FROM channel_source_events WHERE source_key=?`, source.SourceKey).Scan(&source.SourceRevision); err != nil {
			return err
		}
	}
	// Pin each host's chosen receipt on the source only. A later message
	// in the same round must not retarget a queued answer or its attachments.
	var hostReceipts map[string]string
	for _, target := range targets {
		if target.Kind == "conversation_host" && target.ReceiptID != "" {
			if hostReceipts == nil {
				hostReceipts = make(map[string]string)
			}
			hostReceipts[target.ConversationID] = target.ReceiptID
		}
	}
	sourcePayload := source.SemanticPayload
	if len(hostReceipts) > 0 {
		sourcePayload = make(map[string]any, len(source.SemanticPayload)+1)
		maps.Copy(sourcePayload, source.SemanticPayload)
		sourcePayload["host_reply_receipts"] = hostReceipts
	}
	result, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO channel_source_events(id,source_key,source_revision,task_id,round_id,turn_id,conversation_item_id,event_class,event_type,semantic_payload_json,occurred_at) VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
		source.ID, source.SourceKey, source.SourceRevision, source.TaskID, source.RoundID, source.TurnID, source.ConversationItemID,
		source.EventClass, source.EventType, encodeJSON(sourcePayload), timeString(source.OccurredAt))
	if err != nil {
		return err
	}
	inserted, _ := result.RowsAffected()
	if inserted == 0 {
		return nil
	}
	if err := tx.QueryRowContext(ctx, `SELECT sequence FROM channel_source_events WHERE id=?`, source.ID).Scan(&source.Sequence); err != nil {
		return err
	}
	for _, target := range targets {
		deliveryState, suppressionReason, routeCardID := "pending", "", ""
		if source.EventType == "agent_reply" {
			if target.IsBot && target.Decision != "continue" {
				deliveryState, suppressionReason = "suppressed", "bot_dialogue_ended"
			}
			routeCardID = stableStoreID("conversation_channel_route", source.ID, target.SubscriptionID)
			if err := insertChannelRouteCardTx(ctx, tx, source, target, deliveryState, suppressionReason); err != nil {
				return err
			}
		}
		if deliveryState == "suppressed" {
			if _, err := tx.ExecContext(ctx, `UPDATE channel_subscriptions SET source_cursor=?,updated_at=? WHERE id=?`, source.Sequence, timeString(source.OccurredAt), target.SubscriptionID); err != nil {
				return err
			}
			continue
		}
		firstDeliveryID := ""
		for partIndex, part := range channelDeliveryParts(source.SemanticPayload) {
			partCoalesceKey := coalesceKey
			idempotencyKey := "channel-delivery:" + source.ID + ":" + target.SubscriptionID
			if partIndex > 0 {
				partCoalesceKey = ""
				idempotencyKey = "channel-attachment:" + source.TaskID + ":" + fmt.Sprint(part["attachment_id"]) + ":" + target.SubscriptionID
			}
			partDeliveryID := ""
			if partCoalesceKey != "" {
				var existingID string
				err := tx.QueryRowContext(ctx, `SELECT id FROM channel_delivery_outbox WHERE conversation_id=? AND coalesce_key=? AND subscription_id=? AND state='pending' ORDER BY stream_sequence DESC LIMIT 1`, target.ConversationID, partCoalesceKey, target.SubscriptionID).Scan(&existingID)
				if err == nil {
					if _, err := tx.ExecContext(ctx, `UPDATE channel_delivery_outbox SET source_event_sequence=?,semantic_payload_json=json_patch(semantic_payload_json,?),updated_at=? WHERE id=?`, source.Sequence, encodeJSON(part), timeString(source.OccurredAt), existingID); err != nil {
						return err
					}
					partDeliveryID = existingID
				} else if err != sql.ErrNoRows {
					return err
				}
			}
			if partDeliveryID == "" {
				var streamSequence int64
				if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(stream_sequence),0)+1 FROM channel_delivery_outbox WHERE conversation_id=?`, target.ConversationID).Scan(&streamSequence); err != nil {
					return err
				}
				deliveryID := domain.NewID("channel_delivery")
				if _, err := tx.ExecContext(ctx, `INSERT INTO channel_delivery_outbox(id,instance_id,conversation_id,subscription_id,source_event_sequence,stream_sequence,replay_generation,replay_of_id,idempotency_key,coalesce_key,payload_version,semantic_payload_json,state,attempts,first_attempt_at,available_at,lease_id,lease_until,provider_message_id,last_error_code,outcome_certainty,created_at,updated_at,delivered_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(idempotency_key) DO NOTHING`,
					deliveryID, target.InstanceID, target.ConversationID, target.SubscriptionID, source.Sequence, streamSequence, 0, nil,
					idempotencyKey, partCoalesceKey, 1, encodeJSON(part), "pending", 0, "", timeString(source.OccurredAt), "", "", "", "", "", timeString(source.OccurredAt), timeString(source.OccurredAt), ""); err != nil {
					return err
				}
				// On an idempotency conflict DO NOTHING keeps the earlier row; read
				// the stored id so the route card follows the row that really sends.
				if err := tx.QueryRowContext(ctx, `SELECT id FROM channel_delivery_outbox WHERE idempotency_key=?`, idempotencyKey).Scan(&partDeliveryID); err != nil {
					return err
				}
			}
			if partIndex == 0 {
				firstDeliveryID = partDeliveryID
			}
			if _, err := tx.ExecContext(ctx, `UPDATE channel_subscriptions SET source_cursor=?,updated_at=? WHERE id=?`, source.Sequence, timeString(source.OccurredAt), target.SubscriptionID); err != nil {
				return err
			}
		}
		// The route card is created before the outbox row exists. Backfill the
		// text delivery id once it is known so the card can render the live
		// delivery_state instead of the creation-time pending snapshot.
		if routeCardID != "" && firstDeliveryID != "" {
			if _, err := tx.ExecContext(ctx, `UPDATE conversation_items SET payload_json=json_set(payload_json,'$.delivery_id',?) WHERE id=?`, firstDeliveryID, routeCardID); err != nil {
				return err
			}
		}
	}
	return nil
}

func channelDeliveryImage(mediaType string) bool {
	switch mediaType {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
		return true
	}
	return false
}

func channelDeliveryParts(payload map[string]any) []map[string]any {
	text := map[string]any{}
	for key, value := range payload {
		if key != "attachments" {
			text[key] = value
		}
	}
	parts := []map[string]any{text}
	raw, _ := json.Marshal(payload["attachments"])
	var attachments []domain.Attachment
	if json.Unmarshal(raw, &attachments) != nil {
		return parts
	}
	if strings.TrimSpace(fmt.Sprint(payload["kind"])) == "agent_outreach" {
		images := make([]map[string]any, 0, len(attachments))
		files := make([]map[string]any, 0, len(attachments))
		for _, item := range attachments {
			if item.ID == "" || item.TaskID != payload["task_id"] {
				continue
			}
			part := map[string]any{"kind": "attachment", "task_id": item.TaskID, "attachment_id": item.ID, "name": item.Name, "media_type": item.MediaType, "size": item.Size}
			if channelDeliveryImage(item.MediaType) {
				images = append(images, part)
			} else {
				files = append(files, part)
			}
		}
		if len(images) > 0 {
			text["image_attachments"] = images
		}
		return append([]map[string]any{text}, files...)
	}
	for _, item := range attachments {
		if item.ID == "" || item.TaskID != payload["task_id"] {
			continue
		}
		parts = append(parts, map[string]any{"kind": "attachment", "task_id": item.TaskID, "attachment_id": item.ID, "name": item.Name, "media_type": item.MediaType, "size": item.Size})
	}
	return parts
}

func channelSubscriptionAllows(endpointKind, subscriptionKind, eventClass, eventType string) bool {
	if subscriptionKind == "owner_global" {
		return eventClass == "status"
	}
	if eventClass == "status" && eventType == "waiting_user" {
		// A successful assistant turn already produces a receipt-bound reply.
		// Waiting-user notices are only useful for separately managed Tasks.
		return false
	}
	if subscriptionKind == "task_route" {
		// task_route is explicit-reply only. Suppress the final answer (it must
		// go through channel_reply) and agent-authored progress updates. Without
		// the latter, a private task_route leaks every intermediate "I am
		// checking..." message to the chat while the final answer stays hidden.
		if eventType == "agent_reply" || eventClass == "update" {
			return false
		}
	}
	if endpointKind == domain.ChannelEndpointGroupDigitalHuman {
		return eventType == "agent_reply"
	}
	return true
}

const channelBotDialogueSQL = `
	SELECT payload_json
	FROM conversation_items
	WHERE task_id=? AND ` + channelBotDialoguePredicate + `
	  AND (` + channelBotConversationSQL + `)=?
	ORDER BY sequence DESC`

func (s *Store) ChannelBotDialogueTurnCount(ctx context.Context, taskID, conversationID string) (int, error) {
	return channelBotDialogueTurnCount(ctx, s.db, taskID, conversationID)
}

func channelBotDialogueTurnCount(ctx context.Context, db interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, taskID, conversationID string) (int, error) {
	rows, err := db.QueryContext(ctx, channelBotDialogueSQL, taskID, conversationID)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var payloadJSON string
		if err := rows.Scan(&payloadJSON); err != nil {
			return 0, err
		}
		payload := decodeJSON(payloadJSON, map[string]any{})
		channelContext, _ := payload["channel_context"].(map[string]any)
		actor, _ := channelContext["actor"].(map[string]any)
		isBot, _ := actor["is_bot"].(bool)
		if !isBot {
			break
		}
		count++
	}
	return count, rows.Err()
}

type channelBotReplyState struct {
	receiptID   string
	matches     bool
	isBot       bool
	decision    string
	turnCount   int
	topicScoped bool
	threadID    string
}

// Host selection and legacy delivery lookups take task_id as ?1 and
// alias the candidate receipt as r. Unary + removes the TEXT affinity of
// r.id so SQLite can seek both columns of the sparse expression index.
const channelHostReceiptOpenSQL = `NOT EXISTS (
	SELECT 1 FROM conversation_items
	WHERE task_id=?1 AND (` + channelStatusReceiptSQL + `)=+r.id
	  AND (` + channelStatusReceiptSQL + `) IS NOT NULL
	  AND ` + channelReplyEndedPredicate + `
)`

// Unary + preserves the integer order but stops SQLite from scanning all
// chat items in sequence order for LIMIT 1. Sort only this round's matches.
const channelGroupReplyStateSQL = `
	SELECT item.payload_json,r.id
	FROM conversation_items item
	JOIN channel_inbox_dedup r ON r.id=json_extract(item.payload_json,'$.channel_receipt_id')
	WHERE item.task_id=? AND item.round_id=? AND item.category='chat' AND item.kind='user_message'
	  AND json_extract(item.payload_json,'$.channel_context.endpoint')=?
	  AND json_extract(item.payload_json,'$.channel_context.conversation_id')=?
	  AND r.conversation_id=? AND r.state='processed' AND r.outcome<>'listening_only'
	  AND (COALESCE(json_extract(r.normalized_payload_json,'$.mentioned_bot'),0)=1
	       OR json_extract(r.normalized_payload_json,'$.mentioned_owner')=1
	       OR COALESCE(json_extract(r.normalized_payload_json,'$.thread_id'),'')<>'')
	  AND ((?='' AND ` + channelHostReceiptOpenSQL + `) OR r.id=?)
	ORDER BY +item.sequence DESC LIMIT 1`

func channelGroupReplyStateTx(ctx context.Context, tx *sql.Tx, taskID, roundID, turnID, conversationID, receiptID string) (channelBotReplyState, error) {
	state := channelBotReplyState{}
	var payloadJSON string
	if err := tx.QueryRowContext(ctx, channelGroupReplyStateSQL,
		taskID, roundID, domain.ChannelEndpointGroupDigitalHuman, conversationID, conversationID, receiptID, receiptID,
	).Scan(&payloadJSON, &state.receiptID); err != nil {
		if err == sql.ErrNoRows {
			return state, nil
		}
		return state, err
	}
	state.matches = true
	payload := decodeJSON(payloadJSON, map[string]any{})
	channelContext, _ := payload["channel_context"].(map[string]any)
	actor, _ := channelContext["actor"].(map[string]any)
	state.isBot, _ = actor["is_bot"].(bool)
	state.threadID, state.topicScoped = channelContext["thread_id"].(string)
	if state.topicScoped {
		var err error
		state.decision, _, err = channelTopicDecisionTx(ctx, tx, turnID, conversationID, state.threadID)
		if err == nil && state.isBot {
			state.turnCount, err = channelTopicBotTurns(ctx, tx, conversationID, state.threadID)
		}
		return state, err
	}
	if turnID != "" {
		_ = tx.QueryRowContext(ctx, `SELECT channel_reply_decision FROM turns WHERE id=? AND task_id=?`, turnID, taskID).Scan(&state.decision)
	}
	if state.isBot {
		var err error
		state.turnCount, err = channelBotDialogueTurnCount(ctx, tx, taskID, conversationID)
		return state, err
	}
	return state, nil
}

func insertChannelRouteCardTx(ctx context.Context, tx *sql.Tx, source domain.ChannelSourceEvent, target channelTarget, deliveryState, suppressionReason string) error {
	var conversationName, instanceName string
	if err := tx.QueryRowContext(ctx, `
		SELECT conversation.display_name,instance.name
		FROM channel_conversations conversation
		JOIN channel_instances instance ON instance.id=conversation.instance_id
		WHERE conversation.id=? AND instance.id=?`,
		target.ConversationID, target.InstanceID).Scan(&conversationName, &instanceName); err != nil {
		return err
	}
	payload := map[string]any{
		"message":            strings.TrimSpace(fmt.Sprint(source.SemanticPayload["text"])),
		"delivery_state":     deliveryState,
		"suppression_reason": suppressionReason,
		"reply_decision":     target.Decision,
		"is_bot_dialogue":    target.IsBot,
		"bot_turn":           target.BotTurns,
		"channel": map[string]any{
			"conversation_id": target.ConversationID,
			"display_name":    conversationName,
			"instance_name":   instanceName,
			"endpoint_kind":   target.EndpointKind,
		},
	}
	item := domain.ConversationItem{
		ID:     stableStoreID("conversation_channel_route", source.ID, target.SubscriptionID),
		TaskID: source.TaskID, RoundID: source.RoundID, TurnID: source.TurnID,
		AgentID: "aha", StreamAgentID: "main", FromAgentID: "aha", ToAgentID: "main",
		RouteKind: "channel_route", Category: "update", Kind: "agent_channel_route",
		Summary: "AHA 外部渠道路由", Payload: payload, CreatedAt: source.OccurredAt,
	}
	_, err := insertConversationItem(ctx, tx, item)
	return err
}

const channelGroupReplyMatchesRoundSQL = `
	SELECT EXISTS(
		SELECT 1
		FROM conversation_items item
		JOIN channel_inbox_dedup receipt
		  ON receipt.id=json_extract(item.payload_json,'$.channel_receipt_id')
		WHERE item.task_id=? AND item.round_id=? AND item.category='chat' AND item.kind='user_message'
		  AND json_extract(item.payload_json,'$.channel_context.endpoint')=?
		  AND json_extract(item.payload_json,'$.channel_context.conversation_id')=?
		  AND json_extract(item.payload_json,'$.channel_context.inbound_receipt_id')=receipt.id
		  AND receipt.conversation_id=? AND receipt.state='processed'
		  AND (COALESCE(json_extract(receipt.normalized_payload_json,'$.mentioned_bot'),0)=1
	       OR json_extract(receipt.normalized_payload_json,'$.mentioned_owner')=1
		       OR COALESCE(json_extract(receipt.normalized_payload_json,'$.thread_id'),'')<>'')
	)`

func channelGroupReplyMatchesRoundTx(ctx context.Context, tx *sql.Tx, taskID, roundID, conversationID string) (bool, error) {
	if taskID == "" || roundID == "" || conversationID == "" {
		return false, nil
	}
	var matches bool
	err := tx.QueryRowContext(ctx, channelGroupReplyMatchesRoundSQL,
		taskID, roundID, domain.ChannelEndpointGroupDigitalHuman, conversationID, conversationID,
	).Scan(&matches)
	return matches, err
}

func (s *Store) EnsureOwnerGlobalSubscription(ctx context.Context, instanceID, conversationID string, at time.Time) error {
	var cursor int64
	_ = s.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(sequence),0) FROM channel_source_events`).Scan(&cursor)
	_, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO channel_subscriptions(id,instance_id,conversation_id,route_id,source_task_id,kind,filter_version,filter_json,source_cursor,state,created_at,updated_at) VALUES(?,?,?,NULL,NULL,'owner_global',1,'{}',?,'active',?,?)`,
		domain.NewID("channel_subscription"), instanceID, conversationID, cursor, timeString(at), timeString(at))
	return err
}

func (s *Store) EnsureConversationHostSubscription(ctx context.Context, instanceID, conversationID, taskID string, at time.Time) error {
	var cursor int64
	_ = s.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(sequence),0) FROM channel_source_events`).Scan(&cursor)
	_, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO channel_subscriptions(id,instance_id,conversation_id,route_id,source_task_id,kind,filter_version,filter_json,source_cursor,state,created_at,updated_at) VALUES(?,?,?,NULL,?,'conversation_host',1,'{}',?,'active',?,?)`,
		domain.NewID("channel_subscription"), instanceID, conversationID, taskID, cursor, timeString(at), timeString(at))
	return err
}

func ChannelCoalesceKey(taskID, roundID, eventType string) string {
	if roundID == "" {
		return ""
	}
	switch eventType {
	case "agent_reply", "waiting_user", "terminal":
		return fmt.Sprintf("task/%s/round/%s/final", taskID, roundID)
	case "agent_message_update":
		return fmt.Sprintf("task/%s/round/%s/stream", taskID, roundID)
	default:
		return ""
	}
}
