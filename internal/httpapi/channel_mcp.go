package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/ChinaKai/AHA2/internal/agentapi"
	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/channel"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/gateway"
	"github.com/ChinaKai/AHA2/internal/store"
)

// agentChannelMCP exposes receipt-scoped tools to task routes, Owner Web
// outreach, the topic wake action, and document reads to eligible Main Turns.
//
// The endpoint is mounted behind withAgentCapability. It therefore acts with
// the same Task/Turn claims as the Agent API and cannot be used by another Task
// or after the Turn ends.
func (s *Server) agentChannelMCP(writer http.ResponseWriter, request *http.Request) {
	claims, ok := agentClaimsFromContext(request.Context())
	if !ok {
		writeError(writer, http.StatusUnauthorized, "agent_capability_required")
		return
	}
	var payload mcpRequest
	if err := json.NewDecoder(request.Body).Decode(&payload); err != nil {
		writeError(writer, http.StatusBadRequest, "invalid_json")
		return
	}
	respond := func(result any) {
		writeJSON(writer, http.StatusOK, map[string]any{
			"jsonrpc": "2.0", "id": payload.ID, "result": result,
		})
	}
	respondError := func(code int, message string) {
		writeJSON(writer, http.StatusOK, map[string]any{
			"jsonrpc": "2.0", "id": payload.ID,
			"error": map[string]any{"code": code, "message": message},
		})
	}
	switch payload.Method {
	case "initialize":
		respond(map[string]any{
			"protocolVersion": "2025-06-18",
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "aha2-channel", "version": "1.0.0"},
		})
	case "notifications/initialized", "notifications/cancelled":
		// A notification has no response body; 202 tells Streamable HTTP
		// clients the message was accepted.
		writer.WriteHeader(http.StatusAccepted)
	case "ping":
		respond(map[string]any{})
	case "tools/list":
		tools := []mcpTool{}
		if s.app != nil {
			if call, err := s.app.AgentCallContext(request.Context(), claims, true); err == nil {
				ctx := request.Context()
				checkContacts, routed := false, false
				switch s.app.AgentFeishuTopicRoute(ctx, call) {
				case "group_qa":
					tools = []mcpTool{channelTopicWakeMCPTool()}
				case "task_route":
					routed = true
					tools = append(channelRoutingMCPTools(), channelTopicWakeMCPTool())
				default:
					// The Main Turn may receive a replyable receipt after discovery.
					routed, _ = s.store.HasActiveChannelTaskRoute(ctx, call.Task.ID)
					if routed {
						tools = channelRoutingMCPTools()
					} else {
						checkContacts = true
					}
				}
				if !routed && s.app.HostOwnerWakeDecision(ctx, call.Turn.AgentID, call.Turn.InboxBatchID) {
					tools = append(tools, channelReplyDecisionMCPTool())
				}
				if s.channels != nil {
					contacts, outreach := s.channels.AgentChannelToolsAllowed(ctx, call, checkContacts)
					if contacts {
						tools = append(tools, channelContactsMCPTool())
					}
					if outreach {
						tools = append(tools, channelOutreachMCPTool())
					}
				}
				if s.app.AgentChannelDocumentAllowed(ctx, call) {
					tools = append(tools, channelDocumentMCPTools()...)
				}
			}
		}
		respond(map[string]any{"tools": tools})
	case "tools/call":
		s.callChannelMCPTool(writer, request, claims, payload)
	default:
		respondError(-32601, "method not found")
	}
}

type mcpRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type mcpTool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

func channelMCPTools() []mcpTool {
	return append(append(channelRoutingMCPTools(), channelTopicWakeMCPTool(), channelOutreachMCPTool()), channelDocumentMCPTools()...)
}

func channelDocumentMCPTools() []mcpTool {
	specs := []gateway.ChatTool{app.ChannelDocumentTool(), app.ChannelDocumentMediaTool(), app.ChannelDocumentWriteTool()}
	tools := make([]mcpTool, 0, len(specs))
	for _, spec := range specs {
		spec = app.WithChannelReceiptParameter(spec)
		tools = append(tools, mcpTool{Name: spec.Name, Description: spec.Description, InputSchema: spec.Parameters})
	}
	return tools
}

func channelRoutingMCPTools() []mcpTool {
	return []mcpTool{
		{
			Name: "channel_reply",
			Description: "Reply to routed input. Groups quote and @ the sender. " +
				"For Owner Web posts use channel_outreach.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"message": map[string]any{
						"type": "string", "description": "1-4000 characters.",
					},
					"inbound_receipt_id": map[string]any{
						"type": "string", "description": "Set for live input.",
					},
					"attachment_ids": map[string]any{
						"type":  "array",
						"items": map[string]any{"type": "string"}, "description": "IDs uploaded this Turn.",
					},
					"mention_identity_link_ids": map[string]any{
						"type":  "array",
						"items": map[string]any{"type": "string"}, "description": "Extra group mentions from channel_contacts.",
					},
				},
				"required":             []string{"message"},
				"additionalProperties": false,
			},
		},
		{
			Name:        "channel_request_permission",
			Description: "Ask Owner to approve a group request. Wait for approval.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"inbound_receipt_id": map[string]any{
						"type": "string", "description": "Use for live input.",
					},
					"action": map[string]any{
						"type": "string", "description": "1-800 characters.",
					},
					"scope": map[string]any{
						"type": "string", "description": "Exact resources affected.",
					},
					"reason": map[string]any{
						"type": "string",
					},
					"risk": map[string]any{
						"type": "string",
						"enum": []string{"low", "medium", "high"}, "description": "Default: high.",
					},
				},
				"required":             []string{"action", "reason"},
				"additionalProperties": false,
			},
		},
		channelReplyDecisionMCPTool(),
		channelContactsMCPTool(),
	}
}

func channelReplyDecisionMCPTool() mcpTool {
	return mcpTool{
		Name:        "channel_reply_decision",
		Description: "Close one routed receipt or a group host @owner wake. For a host with multiple receipts, supply inbound_receipt_id. Its status card records the reason.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"reason": map[string]any{
					"type": "string", "description": "1-300 characters.",
				},
				"inbound_receipt_id": map[string]any{
					"type": "string", "description": "Set to close a specific receipt, including live input.",
				},
			},
			"required":             []string{"reason"},
			"additionalProperties": false,
		},
	}
}

func channelContactsMCPTool() mcpTool {
	return mcpTool{
		Name:        "channel_contacts",
		Description: "Get group mention IDs for channel_reply or channel_outreach.",
		InputSchema: map[string]any{
			"type": "object", "properties": map[string]any{
				"conversation_id": map[string]any{"type": "string"},
			},
			"additionalProperties": false,
		},
	}
}

func channelOutreachMCPTool() mcpTool {
	return mcpTool{
		Name: "channel_outreach",
		Description: "Only when Owner explicitly asks in this Web Turn to post to a bound group channel. " +
			"With multiple groups, set conversation_id (never guess). " +
			"Set thread_anchor_receipt_id only to reply in an existing topic; omit for a new post. " +
			"Use channel_reply for channel Turns. Reuse request_id on retry; change it if anchor changes.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"message":         map[string]any{"type": "string", "minLength": 1, "maxLength": 1000},
				"conversation_id": map[string]any{"type": "string"},
				"request_id": map[string]any{
					"type": "string", "minLength": 1, "maxLength": 120, "pattern": `^[^\s/\\]+$`,
					"description": "Stable token. Reuse it for retries of the same send.",
				},
				"thread_anchor_receipt_id": map[string]any{
					"type":        "string",
					"description": "Processed inbound receipt ID with non-empty thread_id in target group (root_id alone is insufficient). Never invent one.",
				},
				"attachment_ids": map[string]any{
					"type": "array", "items": map[string]any{"type": "string"}, "maxItems": 8,
					"description": "IDs uploaded this Turn. Read attachment-protocol.md before uploading.",
				},
				"mention_identity_link_ids": map[string]any{
					"type": "array", "items": map[string]any{"type": "string"},
					"description": "IDs from channel_contacts. Omit when nobody needs to be mentioned.",
				},
			},
			"required": []string{"message", "request_id"}, "additionalProperties": false,
		},
	}
}

func channelTopicWakeMCPTool() mcpTool {
	return mcpTool{
		Name:        "channel_revoke_topic_wake",
		Description: "Require @mention again. Use channel-context.json IDs and this Turn's receipt.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"chat_id":            map[string]any{"type": "string"},
				"thread_id":          map[string]any{"type": "string"},
				"inbound_receipt_id": map[string]any{"type": "string", "description": "Defaults to latest this Turn. After restoration use a newer receipt."},
				"reason":             map[string]any{"type": "string", "maxLength": 300},
			},
			"required": []string{"chat_id", "thread_id"}, "additionalProperties": false,
		},
	}
}

func (s *Server) callChannelMCPTool(writer http.ResponseWriter, request *http.Request, claims agentapi.Claims, payload mcpRequest) {
	respond := func(result any) {
		writeJSON(writer, http.StatusOK, map[string]any{
			"jsonrpc": "2.0", "id": payload.ID, "result": result,
		})
	}
	toolError := func(message string) {
		respond(map[string]any{
			"isError": true,
			"content": []map[string]any{{"type": "text", "text": message}},
		})
	}
	var call struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(payload.Params, &call); err != nil || strings.TrimSpace(call.Name) == "" {
		writeJSON(writer, http.StatusOK, map[string]any{
			"jsonrpc": "2.0", "id": payload.ID,
			"error": map[string]any{"code": -32602, "message": "invalid tool call"},
		})
		return
	}
	if len(call.Arguments) == 0 {
		call.Arguments = json.RawMessage(`{}`)
	}
	switch call.Name {
	case app.ChannelDocumentToolName, app.ChannelDocumentMediaToolName, app.ChannelDocumentWriteToolName:
		ctx := request.Context()
		var result any
		var err error
		if call.Name == app.ChannelDocumentWriteToolName {
			result, err = s.app.AgentChannelDocumentWrite(ctx, claims, false, call.Arguments)
		} else {
			agentCall, contextErr := s.app.AgentCallContext(ctx, claims, true)
			if contextErr != nil {
				toolError(contextErr.Error())
				return
			}
			if call.Name == app.ChannelDocumentToolName {
				result, err = s.app.AgentReadChannelDocument(ctx, agentCall, call.Arguments)
			} else {
				result, err = s.app.AgentChannelDocumentMedia(ctx, agentCall, call.Arguments)
			}
		}
		if err != nil {
			toolError(err.Error())
			return
		}
		raw, _ := json.Marshal(result)
		respond(map[string]any{
			"content": []map[string]any{{"type": "text", "text": string(raw)}},
		})
		return
	}
	if s.channels == nil {
		toolError("channel reply is unavailable")
		return
	}
	switch call.Name {
	case "channel_outreach":
		var input channel.OwnerChannelOutreachInput
		if err := decodeCoreToolArguments(call.Arguments, &input); err != nil {
			toolError("invalid channel_outreach arguments")
			return
		}
		delivery, err := s.channels.SendOwnerRequestedChannelMessage(request.Context(), claims, input)
		if err != nil {
			toolError(err.Error())
			return
		}
		respond(map[string]any{
			"content": []map[string]any{{"type": "text", "text": "Message queued for group conversation " + delivery.ConversationID + ". Delivery ID: " + delivery.ID}},
		})
	case "channel_reply":
		var input struct {
			Message                string   `json:"message"`
			InboundReceiptID       string   `json:"inbound_receipt_id"`
			AttachmentIDs          []string `json:"attachment_ids"`
			MentionIdentityLinkIDs []string `json:"mention_identity_link_ids"`
		}
		if err := json.Unmarshal(call.Arguments, &input); err != nil {
			toolError("invalid channel_reply arguments")
			return
		}
		receiptID, err := s.channelMCPReceiptID(request, claims, input.InboundReceiptID)
		if _, ambiguous := store.IsChannelRouteError(err); ambiguous {
			toolError(err.Error())
			return
		}
		if err != nil {
			ctx := request.Context()
			if agentCall, callErr := s.app.AgentCallContext(ctx, claims, true); callErr == nil &&
				s.channels.AgentOwnerChannelOutreachAllowed(ctx, agentCall) {
				toolError("this Turn has no routed channel message to reply to. Use channel_outreach if the Owner asked in Web to post to a group channel.")
				return
			}
			toolError("this Turn has no routed channel message to reply to. For live inbox messages, pass inbound_receipt_id.")
			return
		}
		delivery, created, err := s.channels.SendAgentChannelReplyOnce(request.Context(), claims, channel.AgentChannelReplyInput{
			RequestID:        channelMCPRequestID(receiptID, input.Message, input.AttachmentIDs, input.MentionIdentityLinkIDs),
			InboundReceiptID: receiptID,
			Message:          input.Message,
			AttachmentIDs:    input.AttachmentIDs,

			MentionIdentityLinkIDs: input.MentionIdentityLinkIDs,
		}, store.ChannelReplyFromMCP)
		if err != nil {
			toolError(err.Error())
			return
		}
		respond(map[string]any{
			"content": []map[string]any{{"type": "text", "text": s.channelReplyResultText(request.Context(), delivery, created)}},
		})
	case "channel_contacts":
		var input struct {
			ConversationID string `json:"conversation_id"`
		}
		if err := json.Unmarshal(call.Arguments, &input); err != nil {
			toolError("invalid channel_contacts arguments")
			return
		}
		destination, contacts, err := s.channels.AgentTaskChannelContacts(request.Context(), claims, input.ConversationID)
		if err != nil {
			if _, ok := store.IsChannelRouteError(err); ok {
				toolError(err.Error())
				return
			}
			toolError("this Turn has no group channel with mentionable contacts")
			return
		}
		items := make([]map[string]any, 0, len(contacts))
		for _, contact := range contacts {
			items = append(items, map[string]any{
				"identity_link_id": contact.IdentityLinkID, "display_name": contact.DisplayName,
				"role": contact.Role, "collaboration_role": contact.CollaborationRole, "is_bot": contact.IsBot,
			})
		}
		text, _ := json.Marshal(map[string]any{"contacts": items, "channel": map[string]any{
			"conversation_id": destination.ConversationID, "instance_name": destination.InstanceName,
			"display_name": destination.DisplayName,
		}})
		respond(map[string]any{
			"content": []map[string]any{{"type": "text", "text": string(text)}},
		})
	case "channel_request_permission":
		var input struct {
			Action           string `json:"action"`
			Scope            string `json:"scope"`
			Reason           string `json:"reason"`
			Risk             string `json:"risk"`
			InboundReceiptID string `json:"inbound_receipt_id"`
		}
		if err := json.Unmarshal(call.Arguments, &input); err != nil || strings.TrimSpace(input.Action) == "" || strings.TrimSpace(input.Reason) == "" {
			toolError("invalid channel_request_permission arguments")
			return
		}
		agentCall, err := s.app.AgentCallContext(request.Context(), claims, false)
		if err != nil {
			toolError(err.Error())
			return
		}
		var channelContext map[string]any
		if receiptID := strings.TrimSpace(input.InboundReceiptID); receiptID != "" {
			channelContext, err = s.store.ChannelContextForReceipt(request.Context(), claims.TaskID, agentCall.Turn.ID, receiptID)
		} else {
			channelContext, err = s.app.TurnDefaultChannelContext(request.Context(), agentCall)
		}
		if _, ambiguous := store.IsChannelRouteError(err); ambiguous {
			toolError(err.Error())
			return
		}
		if err != nil {
			toolError("this Turn has no channel context for the requested message")
			return
		}
		route, _ := channelContext["route"].(map[string]any)
		actor, _ := channelContext["actor"].(map[string]any)
		if fmt.Sprint(route["mode"]) != "task_route" || fmt.Sprint(channelContext["endpoint"]) != "group_digital_human" {
			toolError("permission requests are only available for group task routes")
			return
		}
		if owner, _ := actor["is_owner"].(bool); owner {
			toolError("Owner requests do not need a permission request")
			return
		}
		requestItem, err := s.app.CreateTaskPermissionRequest(request.Context(), app.TaskPermissionRequestInput{
			TaskID:                  agentCall.Task.ID,
			TurnID:                  agentCall.Turn.ID,
			InboundReceiptID:        fmt.Sprint(channelContext["inbound_receipt_id"]),
			ChannelInstanceID:       fmt.Sprint(channelContext["instance_id"]),
			ChannelConversationID:   fmt.Sprint(channelContext["conversation_id"]),
			ApplicantIdentityLinkID: fmt.Sprint(actor["identity_link_id"]),
			ApplicantName:           fmt.Sprint(actor["display_name"]),
			ApplicantIsBot:          actor["is_bot"] == true,
			Action:                  input.Action,
			Scope:                   input.Scope,
			Reason:                  input.Reason,
			Risk:                    input.Risk,
		})
		if err != nil {
			toolError(err.Error())
			return
		}
		actionID, err := s.channels.SendTaskPermissionRequestCard(
			request.Context(), requestItem.ChannelInstanceID, requestItem.ChannelConversationID, requestItem,
		)
		if err != nil {
			toolError("permission request " + requestItem.ID + " was created but the confirmation card could not be delivered: " + err.Error())
			return
		}
		if err := s.app.SetTaskPermissionRequestChannelAction(request.Context(), requestItem.ID, actionID); err != nil {
			toolError(err.Error())
			return
		}
		respond(map[string]any{
			"content": []map[string]any{{"type": "text", "text": "Permission request " + requestItem.ID + " created and sent to the Owner."}},
		})
	case "channel_reply_decision":
		var input struct {
			Reason           string `json:"reason"`
			InboundReceiptID string `json:"inbound_receipt_id"`
		}
		if err := json.Unmarshal(call.Arguments, &input); err != nil {
			toolError("invalid channel_reply_decision arguments")
			return
		}
		receiptID := strings.TrimSpace(input.InboundReceiptID)
		var err error
		if receiptID == "" {
			receiptID, err = s.app.AgentChannelDecisionReceiptID(request.Context(), claims)
		}
		if _, ambiguous := store.IsChannelRouteError(err); ambiguous {
			toolError(err.Error())
			return
		}
		if err != nil {
			toolError("No default receipt for this Turn. Pass inbound_receipt_id.")
			return
		}
		if err := s.app.SetAgentChannelReplyDecision(request.Context(), claims, "end", receiptID, input.Reason); err != nil {
			toolError(err.Error())
			return
		}
		respond(map[string]any{
			"content": []map[string]any{{"type": "text", "text": "No channel reply will be sent for this message."}},
		})
	case "channel_revoke_topic_wake":
		var input app.AgentFeishuTopicRevokeInput
		if err := json.Unmarshal(call.Arguments, &input); err != nil {
			toolError("invalid channel_revoke_topic_wake arguments")
			return
		}
		if err := s.app.RevokeAgentFeishuTopicWake(request.Context(), claims, input); err != nil {
			toolError(err.Error())
			return
		}
		respond(map[string]any{
			"content": []map[string]any{{"type": "text", "text": "Topic wake without an @mention was revoked. A new @mention can restore it."}},
		})
	default:
		writeJSON(writer, http.StatusOK, map[string]any{
			"jsonrpc": "2.0", "id": payload.ID,
			"error": map[string]any{"code": -32602, "message": "unknown tool"},
		})
	}
}

func (s *Server) channelMCPReceiptID(request *http.Request, claims agentapi.Claims, requested string) (string, error) {
	if receiptID := strings.TrimSpace(requested); receiptID != "" {
		return receiptID, nil
	}
	return s.app.AgentChannelReceiptID(request.Context(), claims)
}

// channelReplyResultText tells the model whether its reply is new. The same
// reply given again for the same message (after a restart, for example) is
// not sent twice. The answer says where each part of the earlier reply is,
// the text and every file on its own, so a text that went out is not taken
// for a whole report that went out. A part that failed for good is resent
// only by the Owner from the Web.
func (s *Server) channelReplyResultText(ctx context.Context, delivery domain.ChannelDelivery, created bool) string {
	if created {
		return "Reply queued for the channel."
	}
	if delivery.ID == "" {
		return "This reply was already given for this message; nothing new was queued."
	}
	var parts []domain.ChannelDelivery
	if s.store != nil {
		if found, err := s.store.ChannelReplyParts(ctx, delivery.ConversationID, delivery.SourceEventSequence); err == nil {
			parts = found
		}
	}
	if len(parts) == 0 {
		// Without each part's state, the first part's would stand for the
		// whole reply (its text for every file), so say none.
		return "This reply was already given for this message (delivery " + delivery.ID + "); the state of its parts cannot be read right now. Nothing new was queued."
	}
	failed := 0
	for _, part := range parts {
		if part.State == "dead_letter" {
			failed++
		}
	}
	if len(parts) == 1 {
		text := "This reply was already given for this message (delivery " + delivery.ID + ", state " + parts[0].State + "); nothing new was queued."
		if failed > 0 {
			text += " Its send failed for good; the Owner can resend it from the Web."
		}
		return text
	}
	states := make([]string, 0, len(parts))
	for _, part := range parts {
		name := "text"
		if part.SemanticPayload["attachment_id"] != nil {
			name = fmt.Sprint(part.SemanticPayload["name"])
		}
		states = append(states, name+" "+part.State)
	}
	text := "This reply was already given for this message (delivery " + delivery.ID + ": " + strings.Join(states, ", ") + "); nothing new was queued."
	if failed > 0 {
		text += " The parts marked dead_letter failed for good; the Owner can resend them from the Web."
	}
	return text
}

// channelMCPRequestID names one reply: the message it answers, its text, its
// attachments and the people it @s. It does not depend on the Turn. Delivery
// into a Turn is at least once (a restart gives the next Turn every message
// the crashed one held, answered or not), so the same answer given again in a
// later Turn must be the same outbox row and reach the channel once. A
// different text for the same message (a progress note, then the result) is
// a new reply.
func channelMCPRequestID(receiptID, message string, attachmentIDs, mentionIDs []string) string {
	sorted := func(values []string) string {
		values = slices.Clone(values)
		for index := range values {
			values[index] = strings.TrimSpace(values[index])
		}
		slices.Sort(values)
		return strings.Join(slices.Compact(values), "\x01")
	}
	sum := sha256.Sum256([]byte(strings.Join([]string{
		"v2", receiptID, strings.TrimSpace(message), sorted(attachmentIDs), sorted(mentionIDs),
	}, "\x00")))
	return "mcp-" + hex.EncodeToString(sum[:12])
}
