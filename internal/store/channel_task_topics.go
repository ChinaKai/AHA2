package store

import (
	"context"
	"database/sql"
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// Resolve the scope again in the read snapshot, in case the binding changed
// after the caller loaded it. History from earlier bindings of the same Task
// to this conversation still counts.
const taskChannelTopicActivity = `
	WITH scope AS (
		SELECT instance_id,conversation_id,target_task_id
		FROM channel_task_routes
		WHERE id=? AND target_task_id=? AND conversation_id=? AND instance_id=? AND state='active'
	)
	SELECT COALESCE(NULLIF(group_receipt.thread_id,''),json_extract(receipt.normalized_payload_json,'$.thread_id'),''),
	       COALESCE(NULLIF(receipt.occurred_at,''),receipt.received_at),
	       COALESCE(NULLIF(json_extract(receipt.normalized_payload_json,'$.sender_display_name'),''),message.sender,''),
	       SUBSTR(COALESCE(NULLIF(json_extract(receipt.normalized_payload_json,'$.content'),''),message.content,''),1,1024),
	       '',0
	FROM scope
	JOIN channel_inbox_dedup receipt ON receipt.conversation_id=scope.conversation_id
		AND receipt.instance_id=scope.instance_id AND receipt.event_type='message'
	LEFT JOIN channel_group_receipts group_receipt ON group_receipt.receipt_id=receipt.id
		AND group_receipt.conversation_id=scope.conversation_id
	LEFT JOIN messages message ON message.id=receipt.aha_message_id
	WHERE receipt.state='processed' AND receipt.outcome<>'listening_only'
	  AND (message.task_id=scope.target_task_id
	       OR (message.id IS NULL AND group_receipt.target_task_id=scope.target_task_id
	           AND receipt.outcome='delivered_to_task'))
	UNION ALL
	SELECT COALESCE(NULLIF(attempt.feishu_thread_id,''),
	                NULLIF(json_extract(delivery.semantic_payload_json,'$.thread_id'),''),
	                json_extract(source.semantic_payload_json,'$.thread_id'),''),
	       COALESCE(NULLIF(delivery.delivered_at,''),delivery.created_at),
	       '','',delivery.state,
	       CASE WHEN source.round_id<>'' OR json_extract(source.semantic_payload_json,'$.reply_to_receipt_id')<>''
	            THEN source.sequence ELSE 0 END
	FROM scope
	JOIN channel_delivery_outbox delivery ON delivery.conversation_id=scope.conversation_id
		AND delivery.instance_id=scope.instance_id
	JOIN channel_source_events source ON source.sequence=delivery.source_event_sequence
		AND source.task_id=scope.target_task_id
	LEFT JOIN channel_delivery_attempts attempt ON attempt.delivery_id=delivery.id
		AND attempt.attempt_no=delivery.attempts
	WHERE delivery.state IN ('pending','leased','delivered')
`

func (s *Store) TaskChannelTopics(ctx context.Context, route domain.ChannelTaskRoute) ([]domain.TaskChannelTopic, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	type activity struct {
		threadID, sender, body, deliveryState string
		at                                    time.Time
		sourceSequence                        int64
	}
	type topic struct {
		domain.TaskChannelTopic
		previewAt time.Time
	}
	topics := map[string]*topic{}
	add := func(item activity) {
		threadID := strings.TrimSpace(item.threadID)
		if threadID == "" {
			return
		}
		current := topics[threadID]
		if current == nil {
			current = &topic{TaskChannelTopic: domain.TaskChannelTopic{ThreadID: threadID}}
			topics[threadID] = current
		}
		if item.at.After(current.LastActivityAt) {
			current.LastActivityAt = item.at
		}
		if item.deliveryState != "" {
			current.OutboundCount++
			return
		}
		current.InboundCount++
		if preview := compactChannelReply(item.body); preview != "" && (current.Summary == "" || item.at.After(current.previewAt)) {
			current.Summary = preview
			current.SenderName = compactChannelReply(item.sender)
			current.previewAt = item.at
		}
	}
	rows, err := tx.QueryContext(ctx, taskChannelTopicActivity, route.ID, route.TargetTaskID, route.ConversationID, route.InstanceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var unresolved []activity
	for rows.Next() {
		var item activity
		var at string
		if err := rows.Scan(&item.threadID, &at, &item.sender, &item.body, &item.deliveryState, &item.sourceSequence); err != nil {
			return nil, err
		}
		item.at = parseTime(at)
		if item.threadID == "" && item.deliveryState == "pending" && item.sourceSequence > 0 {
			unresolved = append(unresolved, item)
		} else {
			add(item)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	// New pending deliveries may only store a receipt or round reference.
	// Use the dispatcher's target resolution for these Task-specific references.
	for _, item := range unresolved {
		target, err := channelDeliveryTarget(ctx, tx, route.ConversationID, item.sourceSequence)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		item.threadID = target["thread_id"]
		add(item)
	}
	result := make([]domain.TaskChannelTopic, 0, len(topics))
	for _, current := range topics {
		result = append(result, current.TaskChannelTopic)
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].LastActivityAt.Equal(result[j].LastActivityAt) {
			return result[i].ThreadID < result[j].ThreadID
		}
		return result[i].LastActivityAt.After(result[j].LastActivityAt)
	})
	return result[:min(50, len(result))], nil
}
