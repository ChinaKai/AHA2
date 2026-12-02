package httpapi

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/ChinaKai/AHA2/internal/agentapi"
	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/channel"
	"github.com/ChinaKai/AHA2/internal/gateway"
)

// agentChannelMCP exposes receipt-scoped tools to task routes, the topic wake
// action to Feishu group hosts, and document reads to eligible Main Turns.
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
		tools := channelRoutingMCPTools()
		if s.app != nil {
			if call, err := s.app.AgentCallContext(request.Context(), claims, true); err == nil {
				switch s.app.AgentFeishuTopicRoute(request.Context(), call) {
				case "group_qa":
					tools = []mcpTool{channelTopicWakeMCPTool()}
				case "task_route":
					tools = append(tools, channelTopicWakeMCPTool())
				default:
					if routed, _ := s.store.HasActiveChannelTaskRoute(request.Context(), call.Task.ID); !routed {
						tools = []mcpTool{}
					}
				}
				if s.app.AgentChannelDocumentAllowed(request.Context(), call) {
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
	return append(append(channelRoutingMCPTools(), channelTopicWakeMCPTool()), channelDocumentMCPTools()...)
}

func channelDocumentMCPTools() []mcpTool {
	specs := []gateway.ChatTool{app.ChannelDocumentTool(), app.ChannelDocumentMediaTool()}
	tools := make([]mcpTool, 0, len(specs))
	for _, spec := range specs {
		tools = append(tools, mcpTool{Name: spec.Name, Description: spec.Description, InputSchema: spec.Parameters})
	}
	return tools
}

func channelRoutingMCPTools() []mcpTool {
	return []mcpTool{
		{
			Name: "channel_reply",
			Description: "Reply to a channel message delivered to this Turn. " +
				"The message is delivered immediately: call this once at the end with the final answer, " +
				"not for progress, planning, or tool-failure narration. " +
				"For a live inbox message, pass its receipt. In a group the reply quotes the " +
				"original message and @-mentions its sender for you; typing @name in the text mentions nobody.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"message": map[string]any{
						"type":        "string",
						"description": "Reply text, 1 to 4000 characters, suitable for chat rendering.",
					},
					"inbound_receipt_id": map[string]any{
						"type":        "string",
						"description": "Optional receipt override. Defaults to the current Turn's routed message.",
					},
					"attachment_ids": map[string]any{
						"type":        "array",
						"items":       map[string]any{"type": "string"},
						"description": "Optional attachment IDs uploaded during this Turn.",
					},
					"mention_identity_link_ids": map[string]any{
						"type":  "array",
						"items": map[string]any{"type": "string"},
						"description": "Group only: identity_link_id values from channel_contacts for people to @ " +
							"besides the sender. Use it only when that person must act. Do not also type @name in the message.",
					},
				},
				"required":             []string{"message"},
				"additionalProperties": false,
			},
		},
		{
			Name: "channel_request_permission",
			Description: "Create an Owner permission request before a sensitive action requested by a " +
				"non-Owner group participant. The request stays pending until the Owner approves or rejects it. " +
				"The confirmation card is sent to the channel Owner. Perform the action only after approval.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"inbound_receipt_id": map[string]any{
						"type":        "string",
						"description": "Pass the receipt of the live inbox message that requested the action.",
					},
					"action": map[string]any{
						"type":        "string",
						"description": "Concrete action that needs Owner permission, 1 to 800 characters.",
					},
					"scope": map[string]any{
						"type":        "string",
						"description": "Exact files, commands, branch, environment, or data the action may touch.",
					},
					"reason": map[string]any{
						"type":        "string",
						"description": "Why the group participant is asking for this action.",
					},
					"risk": map[string]any{
						"type":        "string",
						"enum":        []string{"low", "medium", "high"},
						"description": "Risk level; defaults to high.",
					},
				},
				"required":             []string{"action", "reason"},
				"additionalProperties": false,
			},
		},
		{
			Name: "channel_reply_decision",
			Description: "Close replies for this Feishu group topic in this Turn, or for the selected private-chat receipt. " +
				"Send any needed replies first. The reason appears on the AHA Web status card.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"reason": map[string]any{
						"type":        "string",
						"description": "Why this message needs no reply, 1 to 300 characters.",
					},
					"inbound_receipt_id": map[string]any{
						"type":        "string",
						"description": "Optional receipt override. Defaults to the current Turn's routed message.",
					},
				},
				"required":             []string{"reason"},
				"additionalProperties": false,
			},
		},
		{
			Name: "channel_contacts",
			Description: "List the people in this Task's group who can be @-mentioned, with the " +
				"identity_link_id to pass in channel_reply mention_identity_link_ids. Group task routes only.",
			InputSchema: map[string]any{
				"type": "object", "properties": map[string]any{},
				"required": []string{}, "additionalProperties": false,
			},
		},
	}
}

func channelTopicWakeMCPTool() mcpTool {
	return mcpTool{
		Name: "channel_revoke_topic_wake",
		Description: "After the issue is resolved, require a new @mention to wake this Feishu topic. " +
			"Use the current topic's chat_id and thread_id from channel-context.json. Only receipts delivered to this Turn are accepted.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"chat_id":   map[string]any{"type": "string"},
				"thread_id": map[string]any{"type": "string"},
				"inbound_receipt_id": map[string]any{"type": "string",
					"description": "Defaults to the latest receipt for this topic delivered to the current Turn. After restoration, use a newer receipt."},
				"reason": map[string]any{"type": "string", "maxLength": 300},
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
	if call.Name == app.ChannelDocumentToolName || call.Name == app.ChannelDocumentMediaToolName {
		agentCall, err := s.app.AgentCallContext(request.Context(), claims, true)
		if err != nil {
			toolError(err.Error())
			return
		}
		var result any
		if call.Name == app.ChannelDocumentToolName {
			result, err = s.app.AgentReadChannelDocument(request.Context(), agentCall, call.Arguments)
		} else {
			result, err = s.app.AgentChannelDocumentMedia(request.Context(), agentCall, call.Arguments)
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
		if err != nil {
			toolError("this Turn has no routed channel message to reply to")
			return
		}
		_, err = s.channels.SendAgentChannelReply(request.Context(), claims, channel.AgentChannelReplyInput{
			RequestID:        channelMCPRequestID(claims.TurnID, receiptID, input.Message),
			InboundReceiptID: receiptID,
			Message:          input.Message,
			AttachmentIDs:    input.AttachmentIDs,

			MentionIdentityLinkIDs: input.MentionIdentityLinkIDs,
		})
		if err != nil {
			toolError(err.Error())
			return
		}
		respond(map[string]any{
			"content": []map[string]any{{"type": "text", "text": "Reply queued for the channel."}},
		})
	case "channel_contacts":
		_, contacts, err := s.channels.AgentTaskChannelContacts(request.Context(), claims)
		if err != nil {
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
		text, _ := json.Marshal(map[string]any{"contacts": items})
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
			channelContext, err = s.store.ChannelContextForInboxBatch(request.Context(), agentCall.Turn.InboxBatchID)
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
		receiptID, err := s.channelMCPReceiptID(request, claims, input.InboundReceiptID)
		if err != nil {
			toolError("this Turn has no routed channel message to resolve")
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

// channelMCPRequestID is stable for a retry of the same reply and distinct for
// a different message, so EnqueueAgentChannelReply stays idempotent without
// collapsing two intentional replies into one.
func channelMCPRequestID(turnID, receiptID, message string) string {
	sum := sha256.Sum256([]byte(turnID + "\x00" + receiptID + "\x00" + message))
	return "mcp-" + hex.EncodeToString(sum[:12])
}
