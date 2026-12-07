package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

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
func (s *Store) ChannelDocumentTurnScope(ctx context.Context, turn domain.Turn, binding ChannelDocumentBinding) (bool, error) {
	scope, err := s.channelDocumentTurnScope(ctx, turn, binding, false)
	return scope.OwnerOnly, err
}

type ChannelDocumentWriteScope struct {
	OwnerOnly            bool
	WriteAllowed         bool
	PermissionRequestIDs []string
}

func (s *Store) ChannelDocumentWriteTurnScope(ctx context.Context, turn domain.Turn, binding ChannelDocumentBinding) (ChannelDocumentWriteScope, error) {
	return s.channelDocumentTurnScope(ctx, turn, binding, true)
}

type channelDocumentProvenance struct {
	InstanceID     string `json:"instance_id"`
	ConversationID string `json:"conversation_id"`
	ReceiptID      string `json:"inbound_receipt_id"`
	Actor          struct {
		ID      string `json:"identity_link_id"`
		Role    string `json:"role"`
		IsOwner bool   `json:"is_owner"`
		IsBot   bool   `json:"is_bot"`
	} `json:"actor"`
	Route struct {
		Mode         string `json:"mode"`
		TargetTaskID string `json:"target_task_id"`
	} `json:"route"`
	Permission *struct {
		ID                 string `json:"id"`
		Decision           string `json:"decision"`
		ApplicantID        string `json:"applicant_identity_link_id"`
		ApplicantReceiptID string `json:"applicant_receipt_id"`
	} `json:"permission_request"`
}

type documentApplicant struct {
	receipt, identity string
}

func (s *Store) channelDocumentTurnScope(ctx context.Context, turn domain.Turn, binding ChannelDocumentBinding, checkWrite bool) (ChannelDocumentWriteScope, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT source_kind, source_agent_id, payload_json FROM agent_inbox
		WHERE task_id=? AND target_agent_id=?
		  AND ((batch_id=? AND batch_id<>'') OR (delivered_turn_id=? AND delivered_turn_id<>''))`,
		turn.TaskID, turn.AgentID, turn.InboxBatchID, turn.ID)
	if err != nil {
		return ChannelDocumentWriteScope{}, err
	}
	defer rows.Close()
	var ownerInput, otherInput bool
	var approvals []channelDocumentProvenance
	var applicants []documentApplicant
	for rows.Next() {
		var source, sourceAgent, raw string
		if err := rows.Scan(&source, &sourceAgent, &raw); err != nil {
			return ChannelDocumentWriteScope{}, err
		}
		var payload map[string]json.RawMessage
		if err := json.Unmarshal([]byte(raw), &payload); err != nil || payload == nil {
			return ChannelDocumentWriteScope{}, errors.New("invalid document Turn provenance")
		}
		if channel, present := payload["channel_context"]; present {
			otherInput = true
			var provenance channelDocumentProvenance
			if err := json.Unmarshal(channel, &provenance); err != nil ||
				binding.InstanceID == "" || provenance.InstanceID != binding.InstanceID ||
				provenance.ConversationID != binding.ConversationID || provenance.Route.Mode != "task_route" ||
				(provenance.Route.TargetTaskID != "" && provenance.Route.TargetTaskID != turn.TaskID) {
				return ChannelDocumentWriteScope{}, errors.New("document Turn provenance does not match its active route")
			}
			if !checkWrite {
				continue
			}
			actor := provenance.Actor
			if provenance.Permission != nil {
				var receiptID string
				_ = json.Unmarshal(payload["channel_receipt_id"], &receiptID)
				if source != "owner_message" || sourceAgent != "owner" || actor.Role != "owner" || actor.IsBot ||
					receiptID == "" || receiptID != provenance.ReceiptID {
					return ChannelDocumentWriteScope{}, nil
				}
				approvals = append(approvals, provenance)
			} else if !actor.IsOwner || actor.Role != "owner" || actor.IsBot || actor.ID == "" {
				applicants = append(applicants, documentApplicant{provenance.ReceiptID, actor.ID})
			}
			continue
		}
		if _, received := payload["channel_receipt_id"]; received || source == "channel_group_message" || source == "channel_message" {
			return ChannelDocumentWriteScope{}, errors.New("channel document Turn provenance is missing")
		}
		var origin string
		_ = json.Unmarshal(payload["source"], &origin)
		if source == "owner_message" && sourceAgent == "owner" && origin == domain.OwnerWebMessageSource {
			ownerInput = true
		} else {
			otherInput = true
		}
	}
	if err := rows.Err(); err != nil {
		return ChannelDocumentWriteScope{}, err
	}
	if err := rows.Close(); err != nil {
		return ChannelDocumentWriteScope{}, err
	}
	approved := make(map[documentApplicant]bool, len(approvals))
	var permissionRequestIDs []string
	for _, provenance := range approvals {
		permission := provenance.Permission
		request, err := s.TaskPermissionRequest(ctx, permission.ID)
		if errors.Is(err, sql.ErrNoRows) {
			return ChannelDocumentWriteScope{}, nil
		}
		if err != nil {
			return ChannelDocumentWriteScope{}, err
		}
		// Web resumes against the original receipt and has no channel decider
		// identity. A card continuation uses the owner identity and card receipt.
		if permission.Decision != "approved" || request.Status != "approved" || request.TaskID != turn.TaskID ||
			request.ChannelInstanceID != binding.InstanceID || request.ChannelConversationID != binding.ConversationID ||
			request.InboundReceiptID == "" || request.InboundReceiptID != permission.ApplicantReceiptID ||
			request.ApplicantIdentityLinkID == "" || request.ApplicantIdentityLinkID != permission.ApplicantID ||
			request.DeciderIdentityLinkID != provenance.Actor.ID ||
			(request.DeciderIdentityLinkID == "" && provenance.ReceiptID != request.InboundReceiptID) {
			return ChannelDocumentWriteScope{}, nil
		}
		approved[documentApplicant{request.InboundReceiptID, request.ApplicantIdentityLinkID}] = true
		permissionRequestIDs = append(permissionRequestIDs, request.ID)
	}
	for _, applicant := range applicants {
		if !approved[applicant] {
			return ChannelDocumentWriteScope{}, nil
		}
	}
	slices.Sort(permissionRequestIDs)
	return ChannelDocumentWriteScope{
		OwnerOnly: ownerInput && !otherInput, WriteAllowed: true,
		PermissionRequestIDs: slices.Compact(permissionRequestIDs),
	}, nil
}
