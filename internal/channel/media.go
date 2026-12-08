package channel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

const MaxMediaFileBytes int64 = 25 << 20
const MaxMediaImageBytes int64 = 10 * 1000 * 1000
const MaxMediaResources = 8

var errMediaRouteChanged = errors.New("media_route_changed")

func mediaImageType(mediaType string) bool {
	switch mediaType {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
		return true
	default:
		return false
	}
}

func (s *Service) inboundAttachments(ctx context.Context, receipt domain.ChannelInboxReceipt, conversation domain.ChannelConversation, taskID string, envelope domain.ChannelInboundEnvelope, feishu bool) ([]string, string, bool, error) {
	withFileNotice := func(warning string, missing []map[string]any) string {
		if feishu {
			if notice := domain.FeishuUndownloadedFileNotice(missing); notice != "" {
				return strings.TrimSpace(notice + " " + warning)
			}
		}
		return warning
	}
	if len(envelope.Resources) == 0 {
		return nil, "", false, nil
	}
	if len(envelope.Resources) > MaxMediaResources {
		return nil, withFileNotice("每条消息最多支持 8 个图片或文件，请分批发送。", envelope.Resources), false, nil
	}
	if envelope.ExternalMessageID == "" {
		return nil, withFileNotice("媒体消息缺少来源，无法读取附件，请重新发送。", envelope.Resources), false, nil
	}
	var ids []string
	var missing []map[string]any
	warning := ""
	pending := false
	for index, resource := range envelope.Resources {
		kind, key := stringField(resource, "type"), stringField(resource, "file_key")
		if kind != "image" && kind != "file" {
			warning = "本期仅支持图片和文件，其他媒体未读取。"
			continue
		}
		if key == "" || len(key) > 1024 {
			warning = "部分附件缺少可用的下载信息。"
			missing = append(missing, resource)
			continue
		}
		commandID := stableID("channel_media", receipt.ID, strconv.Itoa(index))
		command, err := s.store.ChannelCommand(ctx, receipt.InstanceID, commandID)
		if err != nil {
			command, err = s.store.EnqueueChannelCommand(ctx, domain.ChannelPluginCommand{
				ID: commandID, InstanceID: receipt.InstanceID, Kind: "download_resource", IdempotencyKey: commandID,
				Payload: map[string]any{"receipt_id": receipt.ID, "conversation_id": conversation.ID, "task_id": taskID, "message_id": envelope.ExternalMessageID, "resource_type": kind, "resource_key": key, "file_name": stringField(resource, "file_name")},
				State:   "pending", AvailableAt: s.now().UTC(), CreatedAt: s.now().UTC(),
			})
		}
		if err != nil {
			return nil, "", false, err
		}
		if stringField(command.Payload, "task_id") != taskID {
			return nil, "", false, errMediaRouteChanged
		}
		switch command.State {
		case "completed":
			attachmentID := stringField(command.Result, "attachment_id")
			item, err := s.store.Attachment(ctx, taskID, attachmentID)
			if err != nil || item.MessageID != "" {
				return nil, "", false, fmt.Errorf("media_attachment_unavailable")
			}
			ids = append(ids, attachmentID)
		case "failed":
			warning = "部分附件读取失败（诊断码：" + store.SafeChannelMediaErrorCode(command.LastErrorCode) + "）。请根据诊断码排查；通用失败不代表文件过大或缺少权限。"
			missing = append(missing, resource)
		default:
			if s.now().UTC().Sub(command.CreatedAt) > 10*time.Minute {
				warning = "附件读取超时，请检查渠道连接后重新发送。"
				missing = append(missing, resource)
			} else {
				pending = true
			}
		}
	}
	return ids, withFileNotice(warning, missing), pending, nil
}

func (s *Service) MediaCommand(ctx context.Context, claims RuntimeClaims, id, leaseID string) (domain.ChannelPluginCommand, error) {
	if !claims.Scopes["channel.media.upload"] {
		return domain.ChannelPluginCommand{}, ErrCapabilityScope
	}
	command, err := s.store.ChannelCommand(ctx, claims.InstanceID, id)
	if err != nil || command.Kind != "download_resource" {
		return domain.ChannelPluginCommand{}, ErrCapabilityScope
	}
	instance, err := s.store.ChannelInstance(ctx, claims.InstanceID)
	if err != nil || (instance.Status != "ready" && instance.Status != "degraded") {
		return domain.ChannelPluginCommand{}, ErrCapabilityScope
	}
	receipt, err := s.store.ChannelInboxReceipt(ctx, claims.InstanceID, stringField(command.Payload, "receipt_id"))
	if err != nil || (receipt.State != "processing" && receipt.State != "received" && command.State != "completed") {
		return domain.ChannelPluginCommand{}, ErrCapabilityScope
	}
	if command.State != "completed" && (command.State != "leased" || command.LeaseID != leaseID || !command.LeaseUntil.After(s.now().UTC())) {
		return domain.ChannelPluginCommand{}, store.ErrChannelRevision
	}
	conversation, err := s.store.ChannelConversation(ctx, stringField(command.Payload, "conversation_id"))
	if err != nil || conversation.InstanceID != claims.InstanceID {
		return domain.ChannelPluginCommand{}, ErrCapabilityScope
	}
	targetID := conversation.HostTaskID
	if route, routeErr := s.store.ActiveChannelTaskRoute(ctx, conversation.ID); routeErr == nil {
		targetID = route.TargetTaskID
	}
	if targetID != stringField(command.Payload, "task_id") {
		return domain.ChannelPluginCommand{}, ErrCapabilityScope
	}
	task, err := s.store.Task(ctx, targetID)
	if err != nil || task.ReadOnly {
		return domain.ChannelPluginCommand{}, ErrCapabilityScope
	}
	return command, nil
}

func (s *Service) ReceiveMediaAttachment(ctx context.Context, claims RuntimeClaims, id, leaseID, name string, content []byte) (domain.Attachment, error) {
	command, err := s.MediaCommand(ctx, claims, id, leaseID)
	if err != nil {
		return domain.Attachment{}, err
	}
	kind := stringField(command.Payload, "resource_type")
	limit := MaxMediaFileBytes
	mediaType := http.DetectContentType(content)
	if kind == "image" {
		limit = MaxMediaImageBytes
		if !mediaImageType(mediaType) {
			return domain.Attachment{}, fmt.Errorf("resource_type_unsupported")
		}
		if strings.TrimSpace(name) == "" {
			name = "image." + strings.TrimPrefix(mediaType, "image/")
		}
	} else if original := stringField(command.Payload, "file_name"); original != "" {
		name = original
	}
	if len(content) == 0 || int64(len(content)) > limit {
		return domain.Attachment{}, fmt.Errorf("resource_size_invalid")
	}
	item, err := s.store.CreateChannelAttachment(ctx, command.ID, stringField(command.Payload, "task_id"), name, mediaType, content, s.now().UTC())
	if err != nil {
		return domain.Attachment{}, err
	}
	result := map[string]any{"attachment_id": item.ID}
	if err := s.store.CompleteChannelCommand(ctx, claims.InstanceID, id, leaseID, true, result, "", s.now().UTC()); err != nil {
		return domain.Attachment{}, err
	}
	return item, nil
}

func (s *Service) MediaDelivery(ctx context.Context, claims RuntimeClaims, id, leaseID string) (domain.ChannelDelivery, error) {
	if !claims.Scopes["channel.media.read"] {
		return domain.ChannelDelivery{}, ErrCapabilityScope
	}
	item, err := s.store.ChannelDelivery(ctx, id)
	if err != nil || item.InstanceID != claims.InstanceID {
		return domain.ChannelDelivery{}, ErrCapabilityScope
	}
	kind := stringField(item.SemanticPayload, "kind")
	if kind != "attachment" && (kind != "agent_outreach" || len(deliveryImageAttachments(item.SemanticPayload)) == 0) {
		return domain.ChannelDelivery{}, ErrCapabilityScope
	}
	instance, err := s.store.ChannelInstance(ctx, claims.InstanceID)
	if err != nil || (instance.Status != "ready" && instance.Status != "degraded") {
		return domain.ChannelDelivery{}, ErrCapabilityScope
	}
	if item.State != "leased" || item.LeaseID != leaseID || !item.LeaseUntil.After(s.now().UTC()) {
		return domain.ChannelDelivery{}, store.ErrChannelRevision
	}
	return item, nil
}

type deliveryImageReference struct {
	AttachmentID string `json:"attachment_id"`
	TaskID       string `json:"task_id"`
	Name         string `json:"name"`
	MediaType    string `json:"media_type"`
	Size         int64  `json:"size"`
}

func deliveryImageAttachments(payload map[string]any) []deliveryImageReference {
	raw, _ := json.Marshal(payload["image_attachments"])
	var attachments []deliveryImageReference
	if json.Unmarshal(raw, &attachments) != nil {
		return nil
	}
	return attachments
}

func deliveryImageAttachment(payload map[string]any, attachmentID string) (deliveryImageReference, bool) {
	for _, item := range deliveryImageAttachments(payload) {
		if item.AttachmentID == attachmentID && item.TaskID == stringField(payload, "task_id") && mediaImageType(item.MediaType) {
			return item, true
		}
	}
	return deliveryImageReference{}, false
}

func (s *Service) DeliveryAttachment(ctx context.Context, claims RuntimeClaims, id, leaseID, attachmentID string) (domain.Attachment, []byte, error) {
	delivery, err := s.MediaDelivery(ctx, claims, id, leaseID)
	if err != nil {
		return domain.Attachment{}, nil, err
	}
	kind := stringField(delivery.SemanticPayload, "kind")
	if kind == "attachment" {
		attachmentID = stringField(delivery.SemanticPayload, "attachment_id")
	} else if _, ok := deliveryImageAttachment(delivery.SemanticPayload, attachmentID); !ok {
		return domain.Attachment{}, nil, ErrCapabilityScope
	}
	item, err := s.store.Attachment(ctx, stringField(delivery.SemanticPayload, "task_id"), attachmentID)
	if err != nil || item.MessageID == "" {
		return domain.Attachment{}, nil, ErrCapabilityScope
	}
	if item.Size > MaxMediaFileBytes {
		return domain.Attachment{}, nil, fmt.Errorf("resource_size_invalid")
	}
	content, err := s.store.AttachmentContent(item)
	return item, content, err
}

func (s *Service) RecordMediaUpload(ctx context.Context, claims RuntimeClaims, id, leaseID, attachmentID, kind, key string) error {
	delivery, err := s.MediaDelivery(ctx, claims, id, leaseID)
	if err != nil {
		return err
	}
	if key != "" && (len(key) > 1024 || (kind != "image" && kind != "file")) {
		return fmt.Errorf("invalid_envelope")
	}
	if stringField(delivery.SemanticPayload, "kind") == "agent_outreach" {
		if _, ok := deliveryImageAttachment(delivery.SemanticPayload, attachmentID); !ok || (kind != "" && kind != "image") {
			return ErrCapabilityScope
		}
	} else if attachmentID != "" {
		return ErrCapabilityScope
	}
	return s.store.SaveChannelMediaUpload(ctx, claims.InstanceID, id, leaseID, attachmentID, kind, key, s.now().UTC())
}
