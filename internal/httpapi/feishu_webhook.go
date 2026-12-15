package httpapi

import (
	"database/sql"
	"errors"
	"net/http"

	"github.com/ChinaKai/AHA2/internal/channel"
	"github.com/ChinaKai/AHA2/internal/store"
)

func (s *Server) channelGroupWebhook(w http.ResponseWriter, r *http.Request) {
	if s.channels == nil {
		writeError(w, http.StatusNotFound, "channel_resource_not_found")
		return
	}
	session, _ := sessionFromContext(r.Context())
	instance, chat := r.PathValue("id"), r.PathValue("chatID")
	var h store.FeishuWebhook
	var err error
	if r.Method == http.MethodGet {
		h, err = s.channels.OwnerFeishuWebhook(r.Context(), session.OwnerID, instance, chat)
	} else {
		var input channel.FeishuWebhookInput
		if decodeJSONLimit(r, &input, 4096) != nil {
			writeError(w, http.StatusBadRequest, "invalid_json")
			return
		}
		h, err = s.channels.UpdateFeishuWebhook(r.Context(), session.OwnerID, instance, chat, input)
	}
	// Never echo decoder errors, secret-store errors or provider responses.
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "webhook": h})
	case errors.Is(err, sql.ErrNoRows):
		writeError(w, http.StatusNotFound, "channel_resource_not_found")
	case errors.Is(err, store.ErrChannelRevision):
		writeError(w, http.StatusConflict, "channel_revision_conflict")
	case errors.Is(err, channel.ErrWebhookCode):
		writeError(w, http.StatusBadRequest, "feishu_webhook_code_invalid")
	default:
		writeError(w, http.StatusBadRequest, "feishu_webhook_settings_failed")
	}
}
