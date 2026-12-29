package store

import (
	"context"
	"strings"
)

// TaskChannelDeliveryBrief exposes selected outbox fields to Task readers.
type TaskChannelDeliveryBrief struct {
	CreatedAt   string `json:"created_at"`
	DeliveredAt string `json:"delivered_at,omitempty"`
	Channel     string `json:"channel"`
	Target      string `json:"target"`
	State       string `json:"state"`
	Kind        string `json:"kind"`
	Preview     string `json:"preview,omitempty"`
}

const recentTaskChannelDeliveriesSQL = `
	SELECT delivery.created_at, delivery.delivered_at, instance.name, conversation.display_name,
	       delivery.state, COALESCE(json_extract(delivery.semantic_payload_json,'$.kind'), ''),
	       COALESCE(json_extract(delivery.semantic_payload_json,'$.text'), '')
	FROM channel_source_events source
	JOIN channel_delivery_outbox delivery ON delivery.source_event_sequence=source.sequence
	JOIN channel_instances instance ON instance.id=delivery.instance_id
	JOIN channel_conversations conversation ON conversation.id=delivery.conversation_id
	WHERE source.task_id=? AND source.event_type IN ('agent_reply','agent_outreach')
	ORDER BY delivery.created_at DESC, source.sequence DESC, delivery.stream_sequence DESC
	LIMIT 10`

func (s *Store) RecentTaskChannelDeliveries(ctx context.Context, taskID string) ([]TaskChannelDeliveryBrief, error) {
	rows, err := s.db.QueryContext(ctx, recentTaskChannelDeliveriesSQL, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []TaskChannelDeliveryBrief
	for rows.Next() {
		var item TaskChannelDeliveryBrief
		var body string
		if err := rows.Scan(&item.CreatedAt, &item.DeliveredAt, &item.Channel, &item.Target,
			&item.State, &item.Kind, &body); err != nil {
			return nil, err
		}
		firstLine, _, _ := strings.Cut(strings.TrimSpace(body), "\n")
		item.Preview = compactChannelReply(firstLine)
		item.Channel = compactChannelReply(item.Channel)
		item.Target = compactChannelReply(item.Target)
		result = append(result, item)
	}
	return result, rows.Err()
}
