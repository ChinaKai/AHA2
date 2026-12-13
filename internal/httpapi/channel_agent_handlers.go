package httpapi

import (
	"errors"
	"net/http"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/channel"
)

func (s *Server) agentChannelContext(writer http.ResponseWriter, request *http.Request) {
	if s.channels == nil {
		writeError(writer, http.StatusForbidden, "channel_context_unavailable")
		return
	}
	claims, _ := agentClaimsFromContext(request.Context())
	value, err := s.channels.AgentChannelContext(request.Context(), claims)
	if err != nil {
		writeAgentChannelError(writer, err)
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"ok": true, "channel_context": value})
}

func (s *Server) agentChannelCatalog(writer http.ResponseWriter, request *http.Request) {
	if s.channels == nil {
		writeError(writer, http.StatusForbidden, "channel_context_unavailable")
		return
	}
	claims, _ := agentClaimsFromContext(request.Context())
	// inbound_receipt_id names the private-chat message the catalog is for;
	// it is required when the Turn holds messages from several sources.
	value, err := s.channels.AgentCatalog(request.Context(), claims, request.URL.Query().Get("inbound_receipt_id"))
	if err != nil {
		writeAgentChannelError(writer, err)
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"ok": true, "catalog": value})
}

func (s *Server) previewAgentChannelAction(writer http.ResponseWriter, request *http.Request) {
	if s.channels == nil {
		writeError(writer, http.StatusForbidden, "channel_context_unavailable")
		return
	}
	var payload channel.ActionPreviewInput
	if err := decodeJSON(request, &payload); err != nil {
		writeError(writer, http.StatusBadRequest, "invalid_json")
		return
	}
	claims, _ := agentClaimsFromContext(request.Context())
	action, err := s.channels.PreviewAgentAction(request.Context(), claims, payload)
	if err != nil {
		writeAgentChannelError(writer, err)
		return
	}
	writeJSON(writer, http.StatusCreated, map[string]any{"ok": true, "action": action})
}

func (s *Server) createAgentChannelHandoff(writer http.ResponseWriter, request *http.Request) {
	if s.channels == nil {
		writeError(writer, http.StatusForbidden, "channel_context_unavailable")
		return
	}
	var payload struct {
		Summary string `json:"summary"`
		Details string `json:"details"`
		// InboundReceiptID names the group message the handoff is for; it is
		// required when the Turn received messages from several sources.
		InboundReceiptID string `json:"inbound_receipt_id"`
	}
	if err := decodeJSON(request, &payload); err != nil {
		writeError(writer, http.StatusBadRequest, "invalid_json")
		return
	}
	claims, _ := agentClaimsFromContext(request.Context())
	handoff, err := s.channels.CreateAgentHandoff(request.Context(), claims, payload.Summary, payload.Details, payload.InboundReceiptID)
	if err != nil {
		writeAgentChannelError(writer, err)
		return
	}
	writeJSON(writer, http.StatusCreated, map[string]any{"ok": true, "handoff": handoff})
}

func (s *Server) agentTaskChannelContacts(writer http.ResponseWriter, request *http.Request) {
	if s.channels == nil {
		writeError(writer, http.StatusForbidden, "channel_outreach_unavailable")
		return
	}
	claims, _ := agentClaimsFromContext(request.Context())
	destination, contacts, err := s.channels.AgentTaskChannelContacts(request.Context(), claims, request.URL.Query().Get("conversation_id"))
	if err != nil {
		writeAgentChannelError(writer, err)
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"ok": true, "channel": destination, "contacts": contacts})
}

func (s *Server) sendAgentTaskChannelMessage(writer http.ResponseWriter, request *http.Request) {
	if s.channels == nil {
		writeError(writer, http.StatusForbidden, "channel_outreach_unavailable")
		return
	}
	var payload channel.AgentOutreachInput
	if err := decodeJSON(request, &payload); err != nil {
		writeError(writer, http.StatusBadRequest, "invalid_json")
		return
	}
	claims, _ := agentClaimsFromContext(request.Context())
	delivery, err := s.channels.SendAgentTaskChannelMessage(request.Context(), claims, payload)
	if err != nil {
		writeAgentChannelError(writer, err)
		return
	}
	s.audit(request, "agent.channel.outreach", "task", claims.TaskID, map[string]any{
		"delivery_id": delivery.ID, "conversation_id": delivery.ConversationID,
		"mentions": len(payload.MentionIdentityLinkIDs), "attachments": len(payload.AttachmentIDs),
	})
	writeJSON(writer, http.StatusCreated, map[string]any{"ok": true, "delivery": delivery})
}

func (s *Server) sendAgentChannelReply(writer http.ResponseWriter, request *http.Request) {
	if s.channels == nil {
		writeError(writer, http.StatusForbidden, "channel_reply_unavailable")
		return
	}
	var payload channel.AgentChannelReplyInput
	if err := decodeJSON(request, &payload); err != nil {
		writeError(writer, http.StatusBadRequest, "invalid_json")
		return
	}
	claims, _ := agentClaimsFromContext(request.Context())
	delivery, err := s.channels.SendAgentChannelReply(request.Context(), claims, payload)
	if err != nil {
		writeAgentChannelError(writer, err)
		return
	}
	s.audit(request, "agent.channel.reply", "task", claims.TaskID, map[string]any{
		"delivery_id": delivery.ID, "receipt_id": payload.InboundReceiptID,
	})
	writeJSON(writer, http.StatusCreated, map[string]any{"ok": true, "delivery": delivery})
}

func writeAgentChannelError(writer http.ResponseWriter, err error) {
	if writeChannelRouteError(writer, "agent_channel", err) {
		return
	}
	if errors.Is(err, app.ErrAgentCallForbidden) || errors.Is(err, app.ErrAgentTurnInactive) {
		writeError(writer, http.StatusForbidden, "channel_operation_forbidden")
		return
	}
	writeJSON(writer, http.StatusBadRequest, map[string]any{"ok": false, "error": "channel_operation_failed", "message": err.Error()})
}
