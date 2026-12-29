package httpapi

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/channel"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
	qrcode "github.com/skip2/go-qrcode"
)

func (s *Server) channelProviders(writer http.ResponseWriter, request *http.Request) {
	if s.channels == nil {
		writeJSON(writer, http.StatusOK, map[string]any{"ok": true, "providers": []any{}})
		return
	}
	items, err := s.channels.Providers(request.Context())
	if err != nil {
		writeError(writer, http.StatusInternalServerError, "list_channel_providers_failed")
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"ok": true, "providers": items})
}

func (s *Server) updateChannelPlugin(writer http.ResponseWriter, request *http.Request) {
	if s.channels == nil {
		writeError(writer, http.StatusServiceUnavailable, "channels_unavailable")
		return
	}
	revision, ok := channelIfMatch(writer, request)
	if !ok {
		return
	}
	var payload struct {
		Enabled *bool `json:"enabled"`
	}
	if err := decodeJSON(request, &payload); err != nil || payload.Enabled == nil {
		writeError(writer, http.StatusBadRequest, "invalid_channel_plugin_update")
		return
	}
	item, err := s.channels.SetPluginEnabled(request.Context(), request.PathValue("id"), *payload.Enabled, revision)
	if err != nil {
		writeChannelError(writer, err, "update_channel_plugin_failed")
		return
	}
	writeChannelResource(writer, http.StatusOK, item.Revision, map[string]any{"ok": true, "plugin": item})
}

func (s *Server) channelInstances(writer http.ResponseWriter, request *http.Request) {
	if s.channels == nil {
		writeJSON(writer, http.StatusOK, map[string]any{"ok": true, "instances": []any{}})
		return
	}
	session, _ := sessionFromContext(request.Context())
	items, err := s.channels.Instances(request.Context(), session.OwnerID)
	if err != nil {
		writeError(writer, http.StatusInternalServerError, "list_channel_instances_failed")
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"ok": true, "instances": items})
}

func (s *Server) createChannelInstance(writer http.ResponseWriter, request *http.Request) {
	if s.channels == nil {
		writeError(writer, http.StatusServiceUnavailable, "channels_unavailable")
		return
	}
	idempotencyKey := strings.TrimSpace(request.Header.Get("Idempotency-Key"))
	if idempotencyKey == "" || len(idempotencyKey) > 200 {
		writeError(writer, http.StatusBadRequest, "idempotency_key_required")
		return
	}
	var payload struct {
		PluginID string `json:"plugin_id"`
		Name     string `json:"name"`
	}
	if err := decodeJSON(request, &payload); err != nil {
		writeError(writer, http.StatusBadRequest, "invalid_json")
		return
	}
	session, _ := sessionFromContext(request.Context())
	item, err := s.channels.CreateInstance(request.Context(), session.OwnerID, payload.PluginID, payload.Name, idempotencyKey)
	if err != nil {
		writeChannelError(writer, err, "create_channel_instance_failed")
		return
	}
	s.audit(request, "channel.instance.create", "channel_instance", item.ID, map[string]any{"plugin_id": item.PluginID})
	writeChannelResource(writer, http.StatusCreated, item.Revision, map[string]any{"ok": true, "instance": item})
}

func (s *Server) channelInstance(writer http.ResponseWriter, request *http.Request) {
	if s.channels == nil {
		writeError(writer, http.StatusNotFound, "channel_instance_not_found")
		return
	}
	session, _ := sessionFromContext(request.Context())
	item, endpoints, err := s.channels.Instance(request.Context(), session.OwnerID, request.PathValue("id"))
	if err != nil {
		writeChannelError(writer, err, "get_channel_instance_failed")
		return
	}
	writeChannelResource(writer, http.StatusOK, item.Revision, map[string]any{"ok": true, "instance": item, "endpoints": endpoints})
}

func (s *Server) updateChannelInstance(writer http.ResponseWriter, request *http.Request) {
	if s.channels == nil {
		writeError(writer, http.StatusServiceUnavailable, "channels_unavailable")
		return
	}
	revision, ok := channelIfMatch(writer, request)
	if !ok {
		return
	}
	var payload struct {
		RuntimeWorkspaceID string         `json:"runtime_workspace_id"`
		Name               string         `json:"name"`
		Config             map[string]any `json:"config"`
		Enabled            *bool          `json:"enabled"`
	}
	if err := decodeJSON(request, &payload); err != nil {
		writeError(writer, http.StatusBadRequest, "invalid_json")
		return
	}
	session, _ := sessionFromContext(request.Context())
	var item domain.ChannelInstance
	var err error
	if payload.Enabled != nil {
		item, err = s.channels.SetInstanceEnabled(request.Context(), session.OwnerID, request.PathValue("id"), *payload.Enabled, revision)
	} else {
		item, err = s.channels.UpdateInstance(request.Context(), session.OwnerID, request.PathValue("id"), payload.Name, payload.Config, revision, payload.RuntimeWorkspaceID)
	}
	if err != nil {
		writeChannelError(writer, err, "update_channel_instance_failed")
		return
	}
	s.audit(request, "channel.instance.update", "channel_instance", item.ID, nil)
	writeChannelResource(writer, http.StatusOK, item.Revision, map[string]any{"ok": true, "instance": item})
}

func (s *Server) channelInstanceHasActiveTurn(ctx context.Context, ownerID, id string) (bool, error) {
	item, _, err := s.channels.Instance(ctx, ownerID, id)
	if err != nil {
		return false, err
	}
	tasks, err := s.store.ListTasks(ctx, item.HostProjectID)
	if err != nil {
		return false, err
	}
	for _, task := range tasks {
		active, err := s.taskHasActiveTurn(ctx, task.ID)
		if err != nil {
			return false, err
		}
		if active {
			return true, nil
		}
	}
	return false, nil
}

func (s *Server) resetChannelBinding(writer http.ResponseWriter, request *http.Request) {
	revision, ok := channelIfMatch(writer, request)
	if !ok {
		return
	}
	session, _ := sessionFromContext(request.Context())
	item, err := s.channels.ResetBinding(request.Context(), session.OwnerID, request.PathValue("id"), revision)
	if err != nil {
		writeChannelError(writer, err, "reset_channel_binding_failed")
		return
	}
	s.audit(request, "channel.instance.reset_binding", "channel_instance", item.ID, nil)
	writeChannelResource(writer, http.StatusOK, item.Revision, map[string]any{"ok": true, "instance": item})
}

func (s *Server) archiveChannelInstance(writer http.ResponseWriter, request *http.Request) {
	revision, ok := channelIfMatch(writer, request)
	if !ok {
		return
	}
	session, _ := sessionFromContext(request.Context())
	active, err := s.channelInstanceHasActiveTurn(request.Context(), session.OwnerID, request.PathValue("id"))
	if err != nil {
		writeChannelError(writer, err, "archive_channel_instance_failed")
		return
	}
	if active {
		writeJSON(writer, http.StatusConflict, map[string]any{"ok": false, "error": "active_turn_exists", "message": "渠道宿主仍有执行中的 Turn，请先中断或等待完成"})
		return
	}
	item, err := s.channels.ArchiveInstance(request.Context(), session.OwnerID, request.PathValue("id"), revision)
	if err != nil {
		writeChannelError(writer, err, "archive_channel_instance_failed")
		return
	}
	s.audit(request, "channel.instance.archive", "channel_instance", item.ID, map[string]any{"remote_application_deleted": false})
	writeChannelResource(writer, http.StatusOK, item.Revision, map[string]any{"ok": true, "instance": item})
}

func (s *Server) channelPurgePreview(writer http.ResponseWriter, request *http.Request) {
	session, _ := sessionFromContext(request.Context())
	preview, err := s.channels.PurgePreview(request.Context(), session.OwnerID, request.PathValue("id"))
	if err != nil {
		writeChannelError(writer, err, "channel_purge_preview_failed")
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"ok": true, "preview": preview})
}

func (s *Server) purgeChannelInstance(writer http.ResponseWriter, request *http.Request) {
	revision, ok := channelIfMatch(writer, request)
	if !ok {
		return
	}
	var payload struct {
		ConfirmationName string `json:"confirmation_name"`
	}
	if err := decodeJSON(request, &payload); err != nil {
		writeError(writer, http.StatusBadRequest, "invalid_json")
		return
	}
	session, _ := sessionFromContext(request.Context())
	preview, err := s.channels.PurgePreview(request.Context(), session.OwnerID, request.PathValue("id"))
	if err != nil {
		writeChannelError(writer, err, "purge_channel_instance_failed")
		return
	}
	if strings.TrimSpace(payload.ConfirmationName) != preview.Name {
		writeJSON(writer, http.StatusBadRequest, map[string]any{"ok": false, "error": "channel_purge_confirmation_mismatch", "message": "实例名称确认不匹配"})
		return
	}
	item, err := s.channels.PurgeInstance(request.Context(), session.OwnerID, request.PathValue("id"), revision)
	if err != nil {
		writeChannelError(writer, err, "purge_channel_instance_failed")
		return
	}
	s.audit(request, "channel.instance.purge", "channel_instance", item.ID, map[string]any{"tasks": preview.Tasks, "conversations": preview.Conversations, "messages": preview.Messages, "attachments": preview.Attachments, "remote_application_deleted": false})
	writeJSON(writer, http.StatusOK, map[string]any{"ok": true, "purged": preview})
}

func (s *Server) updateChannelCredentials(writer http.ResponseWriter, request *http.Request) {
	if s.channels == nil {
		writeError(writer, http.StatusServiceUnavailable, "channels_unavailable")
		return
	}
	revision, ok := channelIfMatch(writer, request)
	if !ok {
		return
	}
	var payload struct {
		AppID     string `json:"app_id"`
		AppSecret string `json:"app_secret"`
	}
	if err := decodeJSON(request, &payload); err != nil {
		writeError(writer, http.StatusBadRequest, "invalid_json")
		return
	}
	session, _ := sessionFromContext(request.Context())
	item, err := s.channels.StoreExistingCredential(request.Context(), session.OwnerID, request.PathValue("id"), payload.AppID, payload.AppSecret, revision)
	if err != nil {
		writeChannelError(writer, err, "update_channel_credentials_failed")
		return
	}
	s.audit(request, "channel.credentials.update", "channel_instance", item.ID, map[string]any{"credential_configured": true})
	writeChannelResource(writer, http.StatusOK, item.Revision, map[string]any{"ok": true, "instance": item})
}

func (s *Server) startChannelOnboarding(writer http.ResponseWriter, request *http.Request) {
	if s.channels == nil {
		writeError(writer, http.StatusServiceUnavailable, "channels_unavailable")
		return
	}
	idempotencyKey := strings.TrimSpace(request.Header.Get("Idempotency-Key"))
	if idempotencyKey == "" {
		writeError(writer, http.StatusBadRequest, "idempotency_key_required")
		return
	}
	var payload struct {
		PermissionIDs []string `json:"permission_ids"`
	}
	if err := decodeJSON(request, &payload); err != nil {
		writeError(writer, http.StatusBadRequest, "invalid_json")
		return
	}
	session, _ := sessionFromContext(request.Context())
	item, err := s.channels.StartOnboarding(
		request.Context(), session.OwnerID, session.ID, request.PathValue("id"), idempotencyKey,
		payload.PermissionIDs,
	)
	if err != nil {
		writeChannelError(writer, err, "start_channel_onboarding_failed")
		return
	}
	writer.Header().Set("Cache-Control", "private, no-store")
	s.audit(request, "channel.onboarding.start", "channel_instance", item.InstanceID, nil)
	writeJSON(writer, http.StatusAccepted, map[string]any{"ok": true, "onboarding": item})
}

func (s *Server) channelOnboardingOptions(writer http.ResponseWriter, request *http.Request) {
	if s.channels == nil {
		writeError(writer, http.StatusServiceUnavailable, "channels_unavailable")
		return
	}
	session, _ := sessionFromContext(request.Context())
	options, err := s.channels.OnboardingOptions(request.Context(), session.OwnerID, request.PathValue("id"))
	if err != nil {
		writeChannelError(writer, err, "get_channel_onboarding_options_failed")
		return
	}
	writer.Header().Set("Cache-Control", "private, no-store")
	writeJSON(writer, http.StatusOK, map[string]any{"ok": true, "options": options})
}

func (s *Server) resetChannelRuntimeMenus(writer http.ResponseWriter, request *http.Request) {
	if s.channels == nil {
		writeError(writer, http.StatusServiceUnavailable, "channels_unavailable")
		return
	}
	revision, ok := channelIfMatch(writer, request)
	if !ok {
		return
	}
	idempotencyKey := strings.TrimSpace(request.Header.Get("Idempotency-Key"))
	if idempotencyKey == "" {
		writeError(writer, http.StatusBadRequest, "idempotency_key_required")
		return
	}
	session, _ := sessionFromContext(request.Context())
	command, err := s.channels.ResetRuntimeMenus(request.Context(), session.OwnerID, request.PathValue("id"), idempotencyKey, revision)
	if err != nil {
		writeChannelError(writer, err, "reset_channel_runtime_menus_failed")
		return
	}
	s.audit(request, "channel.runtime_menus.reset", "channel_instance", request.PathValue("id"), map[string]any{"command_id": command.ID})
	writeJSON(writer, http.StatusAccepted, map[string]any{"ok": true, "command": command})
}

func (s *Server) channelOnboarding(writer http.ResponseWriter, request *http.Request) {
	if s.channels == nil {
		writeError(writer, http.StatusNotFound, "channel_onboarding_not_found")
		return
	}
	session, _ := sessionFromContext(request.Context())
	item, err := s.channels.OwnerOnboarding(request.Context(), session.OwnerID, session.ID, request.PathValue("id"))
	if err != nil {
		writeChannelError(writer, err, "get_channel_onboarding_failed")
		return
	}
	writer.Header().Set("Cache-Control", "private, no-store")
	writeJSON(writer, http.StatusOK, map[string]any{"ok": true, "onboarding": item})
}

func (s *Server) channelOnboardingQR(writer http.ResponseWriter, request *http.Request) {
	if s.channels == nil {
		writeError(writer, http.StatusNotFound, "channel_onboarding_not_found")
		return
	}
	session, _ := sessionFromContext(request.Context())
	item, err := s.channels.OwnerOnboarding(request.Context(), session.OwnerID, session.ID, request.PathValue("id"))
	if err != nil || item.VerificationURL == "" || item.Status != "qr_ready" {
		writeError(writer, http.StatusNotFound, "channel_onboarding_qr_not_ready")
		return
	}
	png, err := qrcode.Encode(item.VerificationURL, qrcode.Medium, 288)
	if err != nil {
		writeError(writer, http.StatusInternalServerError, "channel_onboarding_qr_failed")
		return
	}
	writer.Header().Set("Content-Type", "image/png")
	writer.Header().Set("Cache-Control", "private, no-store")
	writer.Header().Set("Content-Security-Policy", "default-src 'none'")
	writer.WriteHeader(http.StatusOK)
	_, _ = writer.Write(png)
}

func (s *Server) cancelChannelOnboarding(writer http.ResponseWriter, request *http.Request) {
	if s.channels == nil {
		writeError(writer, http.StatusNotFound, "channel_onboarding_not_found")
		return
	}
	session, _ := sessionFromContext(request.Context())
	item, err := s.channels.CancelOnboarding(request.Context(), session.OwnerID, session.ID, request.PathValue("id"))
	if err != nil {
		writeChannelError(writer, err, "cancel_channel_onboarding_failed")
		return
	}
	s.audit(request, "channel.onboarding.cancel", "channel_instance", item.InstanceID, nil)
	writeJSON(writer, http.StatusOK, map[string]any{"ok": true, "onboarding": item})
}

func (s *Server) channelHandoffs(writer http.ResponseWriter, request *http.Request) {
	if s.channels == nil {
		writeJSON(writer, http.StatusOK, map[string]any{"ok": true, "handoffs": []any{}})
		return
	}
	session, _ := sessionFromContext(request.Context())
	items, err := s.channels.OwnerHandoffs(request.Context(), session.OwnerID, request.PathValue("id"))
	if err != nil {
		writeChannelError(writer, err, "list_channel_handoffs_failed")
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"ok": true, "handoffs": items})
}

func (s *Server) channelDeliveries(writer http.ResponseWriter, request *http.Request) {
	if s.channels == nil {
		writeJSON(writer, http.StatusOK, map[string]any{"ok": true, "deliveries": []any{}})
		return
	}
	session, _ := sessionFromContext(request.Context())
	items, err := s.channels.OwnerDeliveries(request.Context(), session.OwnerID, request.PathValue("id"))
	if err != nil {
		writeChannelError(writer, err, "list_channel_deliveries_failed")
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"ok": true, "deliveries": items})
}

func (s *Server) channelDeliveryAttempts(writer http.ResponseWriter, request *http.Request) {
	if s.channels == nil {
		writeError(writer, http.StatusServiceUnavailable, "channels_unavailable")
		return
	}
	session, _ := sessionFromContext(request.Context())
	items, err := s.channels.OwnerDeliveryAttempts(request.Context(), session.OwnerID, request.PathValue("id"))
	if err != nil {
		writeChannelError(writer, err, "list_channel_delivery_attempts_failed")
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"ok": true, "attempts": items})
}

func (s *Server) replayChannelDelivery(writer http.ResponseWriter, request *http.Request) {
	if s.channels == nil {
		writeError(writer, http.StatusServiceUnavailable, "channels_unavailable")
		return
	}
	session, _ := sessionFromContext(request.Context())
	item, err := s.channels.ReplayOwnerDelivery(request.Context(), session.OwnerID, request.PathValue("id"))
	if err != nil {
		writeChannelError(writer, err, "replay_channel_delivery_failed")
		return
	}
	s.audit(request, "channel.delivery.replay", "channel_delivery", item.ID, map[string]any{"replay_of_id": item.ReplayOfID})
	writeJSON(writer, http.StatusCreated, map[string]any{"ok": true, "delivery": item})
}

func (s *Server) skipChannelDelivery(writer http.ResponseWriter, request *http.Request) {
	if s.channels == nil {
		writeError(writer, http.StatusServiceUnavailable, "channels_unavailable")
		return
	}
	session, _ := sessionFromContext(request.Context())
	if err := s.channels.SkipOwnerDelivery(request.Context(), session.OwnerID, request.PathValue("id")); err != nil {
		writeChannelError(writer, err, "skip_channel_delivery_failed")
		return
	}
	s.audit(request, "channel.delivery.skip", "channel_delivery", request.PathValue("id"), nil)
	writeJSON(writer, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) channelConversationSummaries(writer http.ResponseWriter, request *http.Request) {
	if s.channels == nil {
		writeJSON(writer, http.StatusOK, map[string]any{"ok": true, "conversations": []any{}})
		return
	}
	session, _ := sessionFromContext(request.Context())
	items, err := s.channels.OwnerConversationSummaries(request.Context(), session.OwnerID, request.PathValue("id"))
	if err != nil {
		writeChannelError(writer, err, "get_channel_conversations_failed")
		return
	}
	s.writeChannelConversations(writer, request, session.OwnerID, items)
}

// writeChannelConversations returns the conversation list together with the
// Workspaces a group may select, so the group cards can render their
// read-only Workspace picker from one response.
func (s *Server) writeChannelConversations(writer http.ResponseWriter, request *http.Request, ownerID string, items []domain.ChannelConversationSummary) {
	options, err := s.channels.GroupWorkspaceOptions(request.Context(), ownerID, request.PathValue("id"))
	if err != nil {
		writeChannelError(writer, err, "get_channel_conversations_failed")
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"ok": true, "conversations": items, "workspace_options": options})
}

func (s *Server) channelConversationsRefresh(writer http.ResponseWriter, request *http.Request) {
	if s.channels == nil {
		writeError(writer, http.StatusNotFound, "channel_resource_not_found")
		return
	}
	session, _ := sessionFromContext(request.Context())
	items, err := s.channels.RefreshFeishuConversations(request.Context(), session.OwnerID, request.PathValue("id"))
	if err != nil {
		writeChannelError(writer, err, "refresh_channel_conversations_failed")
		return
	}
	s.writeChannelConversations(writer, request, session.OwnerID, items)
}

// channelGroupAccess saves one group's read-only business Workspace and its
// project knowledge switch. Knowledge needs a Workspace, a group bound to an
// ordinary Task is managed by that Task, and a model that cannot run in the
// Workspace is refused at save time. Both settings apply from the group's
// next Turn.
func (s *Server) channelGroupAccess(writer http.ResponseWriter, request *http.Request) {
	if s.channels == nil {
		writeError(writer, http.StatusNotFound, "channel_resource_not_found")
		return
	}
	var payload struct {
		WorkspaceID      *string `json:"workspace_id"`
		KnowledgeEnabled *bool   `json:"knowledge_enabled"`
	}
	if err := decodeJSON(request, &payload); err != nil || payload.WorkspaceID == nil || payload.KnowledgeEnabled == nil {
		writeError(writer, http.StatusBadRequest, "invalid_json")
		return
	}
	session, _ := sessionFromContext(request.Context())
	result, err := s.channels.SetGroupAccess(request.Context(), session.OwnerID, request.PathValue("id"), request.PathValue("chatID"), *payload.WorkspaceID, *payload.KnowledgeEnabled)
	var runtimeErr channel.GroupRuntimeIncompatibleError
	switch {
	case err == nil:
	case errors.Is(err, channel.ErrGroupKnowledgeNeedsWorkspace):
		writeJSON(writer, http.StatusBadRequest, map[string]any{"ok": false, "error": "channel_group_knowledge_requires_workspace", "message": "先选择项目工作区，才能开启知识库"})
		return
	case errors.Is(err, channel.ErrGroupChatInvalid):
		writeError(writer, http.StatusBadRequest, "channel_group_chat_invalid")
		return
	case errors.Is(err, app.ErrChannelGroupWorkspaceInvalid):
		writeJSON(writer, http.StatusBadRequest, map[string]any{"ok": false, "error": "channel_group_workspace_invalid", "message": "所选工作区不存在，或不是可选的业务项目工作区"})
		return
	case errors.Is(err, channel.ErrGroupManagedByTask):
		writeJSON(writer, http.StatusConflict, map[string]any{"ok": false, "error": "channel_group_managed_by_task", "message": "该群已绑定普通任务，工作区和知识库由绑定任务接管"})
		return
	case errors.As(err, &runtimeErr):
		writeJSON(writer, http.StatusConflict, map[string]any{"ok": false, "error": "channel_group_runtime_incompatible", "message": runtimeErr.Error()})
		return
	case errors.Is(err, store.ErrChannelGroupUnknown):
		writeError(writer, http.StatusNotFound, "channel_group_not_found")
		return
	default:
		writeChannelError(writer, err, "update_channel_group_access_failed")
		return
	}
	if result.Changed {
		s.audit(request, "channel.group_access.update", "channel_instance", request.PathValue("id"), map[string]any{
			"chat_id": result.Access.ChatID, "workspace_id": result.Access.WorkspaceID,
			"project_id": result.Access.ProjectID, "knowledge_enabled": result.Access.KnowledgeEnabled,
		})
	}
	writeJSON(writer, http.StatusOK, map[string]any{"ok": true, "group_access": result.Access})
}

func (s *Server) channelGroupReception(writer http.ResponseWriter, request *http.Request) {
	if s.channels == nil {
		writeError(writer, http.StatusNotFound, "channel_resource_not_found")
		return
	}
	var payload struct {
		ReceiveAllMessages *bool `json:"receive_all_messages"`
		WakeOnOwnerMention *bool `json:"wake_on_owner_mention"`
	}
	if err := decodeJSON(request, &payload); err != nil || (payload.ReceiveAllMessages == nil) == (payload.WakeOnOwnerMention == nil) {
		writeError(writer, http.StatusBadRequest, "invalid_json")
		return
	}
	session, _ := sessionFromContext(request.Context())
	save, enabled := s.channels.SetFeishuGroupReception, payload.ReceiveAllMessages
	if payload.WakeOnOwnerMention != nil {
		save, enabled = s.channels.SetFeishuGroupOwnerWake, payload.WakeOnOwnerMention
	}
	group, err := save(request.Context(), session.OwnerID, request.PathValue("id"), request.PathValue("chatID"), *enabled)
	if err != nil {
		writeChannelError(writer, err, "update_channel_group_reception_failed")
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"ok": true, "group": group})
}

func (s *Server) channelGroupTopicWake(writer http.ResponseWriter, request *http.Request) {
	if s.channels == nil {
		writeError(writer, http.StatusNotFound, "channel_resource_not_found")
		return
	}
	var payload struct {
		Mode string `json:"topic_wake_mode"`
	}
	if err := decodeJSON(request, &payload); err != nil || (payload.Mode != domain.FeishuTopicWakeFull && payload.Mode != domain.FeishuTopicWakeMention) {
		writeError(writer, http.StatusBadRequest, "invalid_topic_wake_mode")
		return
	}
	session, _ := sessionFromContext(request.Context())
	group, err := s.channels.SetFeishuGroupTopicWakeMode(request.Context(), session.OwnerID, request.PathValue("id"), request.PathValue("chatID"), payload.Mode)
	if err != nil {
		writeChannelError(writer, err, "update_channel_group_topic_wake_failed")
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"ok": true, "group": group})
}

func channelIfMatch(writer http.ResponseWriter, request *http.Request) (int, bool) {
	return channelRevisionFromIfMatch(writer, request, 1)
}

func channelRevisionFromIfMatch(writer http.ResponseWriter, request *http.Request, minimum int) (int, bool) {
	value := strings.TrimSpace(request.Header.Get("If-Match"))
	value = strings.TrimPrefix(value, "W/")
	value = strings.Trim(value, `"`)
	revision, err := strconv.Atoi(value)
	if err != nil || revision < minimum {
		writeError(writer, http.StatusPreconditionRequired, "if_match_required")
		return 0, false
	}
	return revision, true
}

func writeChannelResource(writer http.ResponseWriter, status, revision int, payload any) {
	writer.Header().Set("ETag", `"`+strconv.Itoa(revision)+`"`)
	writeJSON(writer, status, payload)
}

func writeChannelError(writer http.ResponseWriter, err error, fallback string) {
	switch {
	case errors.Is(err, sql.ErrNoRows):
		writeError(writer, http.StatusNotFound, "channel_resource_not_found")
	case channel.IsRevisionConflict(err):
		writeError(writer, http.StatusPreconditionFailed, "channel_revision_conflict")
	case errors.Is(err, store.ErrChannelNotRetired):
		writeError(writer, http.StatusConflict, "channel_instance_not_archived")
	case errors.Is(err, store.ErrActiveTurn):
		writeError(writer, http.StatusConflict, "active_turn_exists")
	case errors.As(err, new(channel.GroupRuntimeIncompatibleError)):
		writeJSON(writer, http.StatusConflict, map[string]any{"ok": false, "error": "channel_group_runtime_incompatible", "message": err.Error()})
	case strings.Contains(err.Error(), "unavailable"):
		writeError(writer, http.StatusConflict, "channel_provider_unavailable")
	case strings.Contains(err.Error(), "idempotency key"):
		writeError(writer, http.StatusConflict, "idempotency_key_conflict")
	default:
		writeJSON(writer, http.StatusBadRequest, map[string]any{"ok": false, "error": fallback, "message": err.Error()})
	}
}

func (s *Server) channelDeadLetters(w http.ResponseWriter, r *http.Request) {
	if s.channels == nil {
		writeError(w, http.StatusServiceUnavailable, "channels_unavailable")
		return
	}
	q := r.URL.Query()
	limit := 50
	if q.Has("limit") {
		n, err := strconv.Atoi(q.Get("limit"))
		if err != nil || n < 1 || n > 100 {
			writeError(w, http.StatusBadRequest, "invalid_limit")
			return
		}
		limit = n
	}
	session, _ := sessionFromContext(r.Context())
	page, err := s.channels.OwnerDeadLetters(r.Context(), session.OwnerID, r.PathValue("id"), q.Get("conversation_id"), q.Get("cursor"), limit)
	if err != nil {
		writeChannelError(w, err, "list_dead_letters_failed")
		return
	}
	writeJSON(w, http.StatusOK, page)
}

func (s *Server) skipChannelDeadLetters(w http.ResponseWriter, r *http.Request) {
	if s.channels == nil {
		writeError(w, http.StatusServiceUnavailable, "channels_unavailable")
		return
	}
	var in struct {
		store.DeadLetterSelection
		Confirm bool `json:"confirm_skip_without_resend"`
	}
	if err := decodeJSON(r, &in); err != nil || !in.Confirm {
		writeError(w, http.StatusBadRequest, "invalid_skip_confirmation")
		return
	}
	session, _ := sessionFromContext(r.Context())
	result, err := s.channels.SkipOwnerDeadLetters(r.Context(), session.OwnerID, r.PathValue("id"), in.DeadLetterSelection)
	if err != nil {
		writeChannelError(w, err, "skip_dead_letters_failed")
		return
	}
	writeJSON(w, http.StatusOK, result)
}
