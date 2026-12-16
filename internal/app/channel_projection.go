package app

import (
	"context"
	"fmt"
	"log"
	"strings"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

func (s *Service) taskEvent(taskID, aggregateType, aggregateID, eventType string, data map[string]any) (domain.Event, *store.ChannelProjection) {
	if data == nil {
		data = map[string]any{}
	}
	data["entity_type"], data["entity_id"] = aggregateType, aggregateID
	event := domain.Event{ID: domain.NewID("event"), AggregateType: "task", AggregateID: taskID,
		Type: eventType, Data: data, OccurredAt: s.now().UTC()}
	class, kind, payload, key, ok := channelSemanticEvent(taskID, eventType, data)
	if !ok {
		return event, nil
	}
	sourceKey := event.ID
	itemID := strings.TrimSpace(fmt.Sprint(data["conversation_item_id"]))
	if itemID != "" && kind == "agent_message_update" {
		sourceKey = "conversation-stream:" + itemID
	}
	return event, &store.ChannelProjection{CoalesceKey: key, Source: domain.ChannelSourceEvent{
		ID: domain.NewID("channel_source_event"), SourceKey: sourceKey, TaskID: taskID,
		RoundID: strings.TrimSpace(fmt.Sprint(data["round_id"])), TurnID: strings.TrimSpace(fmt.Sprint(data["turn_id"])),
		ConversationItemID: itemID, EventClass: class, EventType: kind, SemanticPayload: payload, OccurredAt: event.OccurredAt,
	}}
}

// The channel snapshot is already committed. A Web event failure must not
// discard it, and restoring it must never publish another Web event.
func (s *Service) publishCommittedEvent(ctx context.Context, event domain.Event, projection *store.ChannelProjection) {
	if event.Sequence == 0 {
		seq, err := s.store.AppendEvent(ctx, event)
		if err != nil {
			log.Printf("append task event %s (%s): %v", event.ID, event.Type, err)
		}
		event.Sequence = seq
	}
	if projection != nil {
		id := projection.Source.ID
		if err := s.store.ProjectPendingChannel(ctx, id); err != nil {
			log.Printf("project channel source %s: %v", id, err)
			s.retryPendingWrites([]string{id}, 0, "channel projection", s.store.ProjectPendingChannel)
		}
	}
	if event.Sequence != 0 {
		s.hub.Publish(event.AggregateID, event)
	}
}

func (s *Service) resumeChannelProjections(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, terminalWriteTimeout)
	defer cancel()
	ids, err := s.store.PendingChannelProjectionIDs(ctx)
	if err != nil {
		log.Printf("load pending channel projections: %v", err)
		return
	}
	s.restorePendingWrites(ctx, ids, 0, "channel projection", s.store.ProjectPendingChannel)
}
