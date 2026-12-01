package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/ChinaKai/AHA2/internal/domain"
)

type ChannelDocumentBinding struct {
	InstanceID     string
	ConversationID string
}

// ChannelDocumentRoute checks the three persisted instance IDs before using a
// route as authority to access a bot's credentials. An inconsistent active
// route is an error even for a pet that would otherwise be allowed unbound.
func (s *Store) ChannelDocumentRoute(ctx context.Context, taskID string) (ChannelDocumentBinding, error) {
	var binding ChannelDocumentBinding
	var conversationInstance, endpointInstance, status, kind string
	err := s.db.QueryRowContext(ctx, `
		SELECT route.instance_id, route.conversation_id,
		       COALESCE(conversation.instance_id, ''), COALESCE(endpoint.instance_id, ''),
		       COALESCE(conversation.status, ''), COALESCE(endpoint.kind, '')
		FROM channel_task_routes route
		LEFT JOIN channel_conversations conversation ON conversation.id=route.conversation_id
		LEFT JOIN channel_endpoints endpoint ON endpoint.id=conversation.endpoint_id
		WHERE route.target_task_id=? AND route.state='active'`, taskID).Scan(
		&binding.InstanceID, &binding.ConversationID, &conversationInstance, &endpointInstance, &status, &kind)
	if errors.Is(err, sql.ErrNoRows) {
		return ChannelDocumentBinding{}, nil
	}
	if err != nil {
		return ChannelDocumentBinding{}, err
	}
	if binding.InstanceID == "" || binding.InstanceID != conversationInstance || binding.InstanceID != endpointInstance ||
		status != "active" || (kind != domain.ChannelEndpointGroupDigitalHuman && kind != domain.ChannelEndpointAssistantDM) {
		return ChannelDocumentBinding{}, errors.New("invalid channel document route")
	}
	return binding, nil
}

// ChannelDocumentTurnScope reads server-written provenance from both the
// initial batch and live inbox. A channel message confines the entire Turn to
// its matching route, including when the initial message came from the owner.
func (s *Store) ChannelDocumentTurnScope(ctx context.Context, turn domain.Turn, binding ChannelDocumentBinding) (ownerOnly bool, err error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT source_kind, source_agent_id, payload_json FROM agent_inbox
		WHERE task_id=? AND target_agent_id=?
		  AND ((batch_id=? AND batch_id<>'') OR (delivered_turn_id=? AND delivered_turn_id<>''))`,
		turn.TaskID, turn.AgentID, turn.InboxBatchID, turn.ID)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	var ownerInput, otherInput bool
	for rows.Next() {
		var source, sourceAgent, raw string
		if err := rows.Scan(&source, &sourceAgent, &raw); err != nil {
			return false, err
		}
		var payload map[string]json.RawMessage
		if err := json.Unmarshal([]byte(raw), &payload); err != nil || payload == nil {
			return false, errors.New("invalid document Turn provenance")
		}
		if channel, present := payload["channel_context"]; present {
			otherInput = true
			var provenance struct {
				InstanceID     string `json:"instance_id"`
				ConversationID string `json:"conversation_id"`
				Route          struct {
					Mode         string `json:"mode"`
					TargetTaskID string `json:"target_task_id"`
				} `json:"route"`
			}
			if err := json.Unmarshal(channel, &provenance); err != nil ||
				binding.InstanceID == "" || provenance.InstanceID != binding.InstanceID ||
				provenance.ConversationID != binding.ConversationID || provenance.Route.Mode != "task_route" ||
				(provenance.Route.TargetTaskID != "" && provenance.Route.TargetTaskID != turn.TaskID) {
				return false, errors.New("document Turn provenance does not match its active route")
			}
			continue
		}
		if _, received := payload["channel_receipt_id"]; received || source == "channel_group_message" || source == "channel_message" {
			return false, errors.New("channel document Turn provenance is missing")
		}
		var origin string
		_ = json.Unmarshal(payload["source"], &origin)
		if source == "owner_message" && sourceAgent == "owner" && origin == domain.OwnerWebMessageSource {
			ownerInput = true
		} else {
			otherInput = true
		}
	}
	return ownerInput && !otherInput, rows.Err()
}
