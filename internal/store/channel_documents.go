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
	// RouteID names the binding of a single selected conversation. Channel
	// input and approvals from an earlier binding of it do not count.
	RouteID string
	// Ambiguous marks a Task bound to conversations of several instances in a
	// Turn that has no channel input to pick one. Only an Owner Web Turn may
	// then read, and it must choose the instance explicitly.
	Ambiguous bool
	// Selected marks a binding chosen through one inbound receipt of a Turn
	// that may also hold other conversations' or topics' messages. The Turn
	// scope then counts only that message's topic and the approvals tied to
	// it, as if it were alone.
	Selected bool
	// ReceiptID is the message a Selected binding was chosen through.
	ReceiptID string
}

// ChannelDocumentRoute checks the three persisted instance IDs before using a
// route as authority to access a bot's credentials. An inconsistent active
// route is an error even for a pet that would otherwise be allowed unbound.
//
// A Task can hold several group routes. A Turn with channel input uses the
// route of that input's conversation; any other Turn uses the single route,
// or the common instance of all routes, and is ambiguous otherwise.
func (s *Store) ChannelDocumentRoute(ctx context.Context, taskID string, turn domain.Turn) (ChannelDocumentBinding, error) {
	return s.ChannelDocumentRouteForReceipt(ctx, taskID, turn, "")
}

// ChannelDocumentRouteForReceipt is ChannelDocumentRoute for one named
// message. A Turn can hold messages from the Owner private chat and several
// groups; a document call then names the message it is for, and the binding
// of that message's conversation applies. The receipt must have been
// delivered to this Turn. Without one, a Turn with several conversations, or
// several topics of one group, is refused with the list of its receipts
// rather than guessing one.
func (s *Store) ChannelDocumentRouteForReceipt(ctx context.Context, taskID string, turn domain.Turn, receiptID string) (ChannelDocumentBinding, error) {
	routes, err := activeChannelRoutesForTask(ctx, s.db, taskID)
	if err != nil || len(routes) == 0 {
		return ChannelDocumentBinding{}, err
	}
	conversations, err := s.channelDocumentTurnConversations(ctx, turn)
	if err != nil {
		return ChannelDocumentBinding{}, err
	}
	explicit := receiptID != ""
	// Several topics of one group are several sources too, so any Turn with
	// channel input checks its receipts, not only one with several groups.
	if explicit || (len(conversations) > 0 && turn.ID != "") {
		receipts, err := s.TurnChannelReceipts(ctx, taskID, turn.ID)
		if err != nil {
			return ChannelDocumentBinding{}, err
		}
		if !explicit {
			if sourcesErr := channelDocumentSourcesError(receipts); sourcesErr != nil {
				return ChannelDocumentBinding{}, sourcesErr
			}
		} else {
			found := false
			for _, receipt := range receipts {
				if receipt.ReceiptID == receiptID {
					conversations, found = []string{receipt.ConversationID}, true
				}
			}
			if !found {
				return ChannelDocumentBinding{}, errors.New("document receipt was not delivered to this Turn")
			}
		}
	}
	var selected *channelRouteWithTarget
	switch {
	case len(conversations) > 1:
		return ChannelDocumentBinding{}, errors.New("document Turn mixes channel conversations")
	case len(conversations) == 1:
		for index := range routes {
			if routes[index].route.ConversationID == conversations[0] {
				selected = &routes[index]
			}
		}
		if selected == nil {
			return ChannelDocumentBinding{}, errors.New("document Turn provenance does not match its active route")
		}
	case len(routes) == 1:
		selected = &routes[0]
	default:
		instanceID := routes[0].route.InstanceID
		for _, item := range routes[1:] {
			if item.route.InstanceID != instanceID {
				return ChannelDocumentBinding{Ambiguous: true}, nil
			}
		}
		for _, item := range routes {
			if err := s.validateChannelDocumentRoute(ctx, item.route); err != nil {
				return ChannelDocumentBinding{}, err
			}
		}
		return ChannelDocumentBinding{InstanceID: instanceID}, nil
	}
	if err := s.validateChannelDocumentRoute(ctx, selected.route); err != nil {
		return ChannelDocumentBinding{}, err
	}
	binding := ChannelDocumentBinding{InstanceID: selected.route.InstanceID, ConversationID: selected.route.ConversationID, RouteID: selected.route.ID, Selected: explicit}
	if explicit {
		binding.ReceiptID = receiptID
	}
	return binding, nil
}

// channelDocumentSourcesError is TurnChannelSourcesError for documents. Every
// topic of a group is its own source. An approval card's continuation carries
// no topic of its own; it counts as the topic of the request it approves when
// that request is in the Turn, so a request and its approval stay one source.
func channelDocumentSourcesError(receipts []TurnChannelReceipt) error {
	sourceOf := make(map[string]string, len(receipts))
	for _, receipt := range receipts {
		sourceOf[receipt.ReceiptID] = receipt.Source()
	}
	sources := map[string]bool{}
	for _, receipt := range receipts {
		source := receipt.Source()
		if permission, _ := receipt.Context["permission_request"].(map[string]any); permission != nil {
			if applicant, ok := sourceOf[stringValue(permission["applicant_receipt_id"])]; ok {
				source = applicant
			}
		}
		sources[source] = true
	}
	if len(sources) < 2 {
		return nil
	}
	return channelReceiptRequired(receipts, "本轮收到了多个会话或话题的渠道消息，请用 inbound_receipt_id 指定这次处理的是哪一条")
}

func (s *Store) validateChannelDocumentRoute(ctx context.Context, route domain.ChannelTaskRoute) error {
	var conversationInstance, endpointInstance, status, kind string
	err := s.db.QueryRowContext(ctx, `
		SELECT COALESCE(conversation.instance_id, ''), COALESCE(endpoint.instance_id, ''),
		       COALESCE(conversation.status, ''), COALESCE(endpoint.kind, '')
		FROM channel_task_routes route
		LEFT JOIN channel_conversations conversation ON conversation.id=route.conversation_id
		LEFT JOIN channel_endpoints endpoint ON endpoint.id=conversation.endpoint_id
		WHERE route.id=?`, route.ID).Scan(&conversationInstance, &endpointInstance, &status, &kind)
	if err != nil {
		return err
	}
	if route.InstanceID == "" || route.InstanceID != conversationInstance || route.InstanceID != endpointInstance ||
		status != "active" || (kind != domain.ChannelEndpointGroupDigitalHuman && kind != domain.ChannelEndpointAssistantDM) {
		return errors.New("invalid channel document route")
	}
	return nil
}

// channelDocumentTurnConversations lists the distinct channel conversations in
// the Turn's initial batch and live inbox.
func (s *Store) channelDocumentTurnConversations(ctx context.Context, turn domain.Turn) ([]string, error) {
	if turn.InboxBatchID == "" && turn.ID == "" {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT DISTINCT json_extract(payload_json,'$.channel_context.conversation_id') FROM agent_inbox
		WHERE sequence IN (`+turnInboxScope+`)
		  AND json_valid(payload_json) AND json_type(payload_json,'$.channel_context') IS NOT NULL`,
		turn.TaskID, turn.AgentID, turn.InboxBatchID, turn.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var conversations []string
	for rows.Next() {
		var conversationID sql.NullString
		if err := rows.Scan(&conversationID); err != nil {
			return nil, err
		}
		conversations = append(conversations, conversationID.String)
	}
	return conversations, rows.Err()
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
	ThreadID       string `json:"thread_id"`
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
		RouteID      string `json:"route_id"`
	} `json:"route"`
	Permission *struct {
		ID                 string `json:"id"`
		Decision           string `json:"decision"`
		ApplicantID        string `json:"applicant_identity_link_id"`
		ApplicantReceiptID string `json:"applicant_receipt_id"`
	} `json:"permission_request"`
}

type channelDocumentTurnItem struct {
	source, sourceAgent, raw string
}

// channelDocumentRelatedReceipts narrows a Selected binding to the message it
// was chosen through: the messages of that message's topic, approvals given
// for one of them, and, when the named message is itself an approval, the
// topic of the request it approves. Nil keeps every message of the binding's
// conversation.
func channelDocumentRelatedReceipts(items []channelDocumentTurnItem, binding ChannelDocumentBinding) func(map[string]json.RawMessage, channelDocumentProvenance) bool {
	if !binding.Selected || binding.ReceiptID == "" {
		return nil
	}
	type parsed struct {
		receiptID  string
		provenance channelDocumentProvenance
	}
	var channelItems []parsed
	for _, item := range items {
		var payload map[string]json.RawMessage
		if json.Unmarshal([]byte(item.raw), &payload) != nil || payload == nil {
			continue
		}
		channel, present := payload["channel_context"]
		var entry parsed
		if !present || json.Unmarshal(channel, &entry.provenance) != nil ||
			entry.provenance.ConversationID != binding.ConversationID {
			continue
		}
		_ = json.Unmarshal(payload["channel_receipt_id"], &entry.receiptID)
		channelItems = append(channelItems, entry)
	}
	topicOf := func(receiptID string) (string, bool) {
		for _, entry := range channelItems {
			if entry.provenance.Permission == nil && entry.receiptID == receiptID {
				return entry.provenance.ThreadID, true
			}
		}
		return "", false
	}
	topic, found := topicOf(binding.ReceiptID)
	if !found {
		for _, entry := range channelItems {
			if entry.provenance.Permission != nil && entry.receiptID == binding.ReceiptID {
				topic, found = topicOf(entry.provenance.Permission.ApplicantReceiptID)
				break
			}
		}
	}
	topicReceipts := map[string]bool{}
	if found {
		for _, entry := range channelItems {
			if entry.provenance.Permission == nil && entry.provenance.ThreadID == topic {
				topicReceipts[entry.receiptID] = true
			}
		}
	}
	return func(payload map[string]json.RawMessage, provenance channelDocumentProvenance) bool {
		var receiptID string
		_ = json.Unmarshal(payload["channel_receipt_id"], &receiptID)
		if provenance.Permission != nil {
			return receiptID == binding.ReceiptID || topicReceipts[provenance.Permission.ApplicantReceiptID]
		}
		return topicReceipts[receiptID]
	}
}

type documentApplicant struct {
	receipt, identity string
}

var channelDocumentTurnInboxQuery = `
	SELECT source_kind,source_agent_id,payload_json FROM agent_inbox
	WHERE sequence IN (` + turnInboxScope + `)`

func (s *Store) channelDocumentTurnScope(ctx context.Context, turn domain.Turn, binding ChannelDocumentBinding, checkWrite bool) (ChannelDocumentWriteScope, error) {
	rows, err := s.db.QueryContext(ctx, channelDocumentTurnInboxQuery,
		turn.TaskID, turn.AgentID, turn.InboxBatchID, turn.ID)
	if err != nil {
		return ChannelDocumentWriteScope{}, err
	}
	defer rows.Close()
	var items []channelDocumentTurnItem
	for rows.Next() {
		var item channelDocumentTurnItem
		if err := rows.Scan(&item.source, &item.sourceAgent, &item.raw); err != nil {
			return ChannelDocumentWriteScope{}, err
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return ChannelDocumentWriteScope{}, err
	}
	if err := rows.Close(); err != nil {
		return ChannelDocumentWriteScope{}, err
	}
	related := channelDocumentRelatedReceipts(items, binding)
	var ownerInput, otherInput bool
	var approvals []channelDocumentProvenance
	var applicants []documentApplicant
	for _, item := range items {
		source, sourceAgent, raw := item.source, item.sourceAgent, item.raw
		var payload map[string]json.RawMessage
		if err := json.Unmarshal([]byte(raw), &payload); err != nil || payload == nil {
			return ChannelDocumentWriteScope{}, errors.New("invalid document Turn provenance")
		}
		if channel, present := payload["channel_context"]; present {
			var provenance channelDocumentProvenance
			if err := json.Unmarshal(channel, &provenance); err == nil && binding.Selected && binding.ConversationID != "" &&
				provenance.ConversationID != binding.ConversationID {
				// Another conversation's message in the same Turn: it neither
				// grants nor limits the access asked for through this receipt.
				continue
			}
			if related != nil && !related(payload, provenance) {
				// Another topic of the same group, or an approval for one: it
				// neither grants nor limits access asked for through this
				// receipt.
				continue
			}
			otherInput = true
			if err := json.Unmarshal(channel, &provenance); err != nil ||
				binding.InstanceID == "" || provenance.InstanceID != binding.InstanceID ||
				provenance.ConversationID != binding.ConversationID || provenance.Route.Mode != "task_route" ||
				(provenance.Route.TargetTaskID != "" && provenance.Route.TargetTaskID != turn.TaskID) ||
				(binding.RouteID != "" && provenance.Route.RouteID != "" && provenance.Route.RouteID != binding.RouteID) {
				return ChannelDocumentWriteScope{}, errors.New("document Turn provenance does not match its active route")
			}
			// The input must prove it came in under this binding; an old
			// record that never named one is refused like a stale reply.
			if binding.RouteID != "" {
				if err := checkReceiptBindingTx(ctx, s.db, provenance.ReceiptID, provenance.Route.RouteID, domain.ChannelTaskRoute{ID: binding.RouteID}); err != nil {
					return ChannelDocumentWriteScope{}, err
				}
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
		// The request must have been raised under the binding it now grants
		// access through; one from before an unbind and rebind does not carry.
		if binding.RouteID != "" {
			onRoute, err := s.ChannelReceiptOnRoute(ctx, turn.TaskID, request.InboundReceiptID, binding.RouteID)
			if err != nil {
				return ChannelDocumentWriteScope{}, err
			}
			if !onRoute {
				return ChannelDocumentWriteScope{}, nil
			}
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
