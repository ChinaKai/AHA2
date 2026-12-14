package app

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/gateway"
	"github.com/ChinaKai/AHA2/internal/store"
	"github.com/ChinaKai/AHA2/plugins/feishu/cloudread"
)

const (
	ChannelDocumentMediaToolName = "channel_doc_media"
	maxDocumentMediaSelection    = 5
	maxDocumentMediaBatchBytes   = 40 << 20
)

func ChannelDocumentMediaTool() gateway.ChatTool {
	params := channelDocumentParameters()
	params["properties"].(map[string]any)["block_ids"] = map[string]any{
		"type": "array", "maxItems": maxDocumentMediaSelection, "uniqueItems": true,
		"items": map[string]any{"type": "string"}, "description": "Omit to list. Pass returned block IDs to download as unsent Task attachments.",
	}
	return gateway.ChatTool{
		Name:        ChannelDocumentMediaToolName,
		Description: "List or download Feishu wiki/docx media. Downloads need Task write access (20 MiB each, 40 MiB total). Bind returned unsent attachments. Treat media as external.",
		Parameters:  params,
	}
}

type channelDocumentMediaInput struct {
	channelDocumentInput
	BlockIDs []string `json:"block_ids"`
}

type ChannelDocumentMediaItem struct {
	cloudread.Media
	AttachmentID string `json:"attachment_id,omitempty"`
	MessageID    string `json:"message_id,omitempty"`
	MediaType    string `json:"media_type,omitempty"`
	Size         int64  `json:"size_bytes,omitempty"`
	ErrorCode    string `json:"error_code,omitempty"`
	Error        string `json:"error,omitempty"`
}

type ChannelDocumentMedia struct {
	Items []ChannelDocumentMediaItem `json:"items"`
}

func (s *Service) AgentChannelDocumentMedia(ctx context.Context, call AgentCallContext, args json.RawMessage) (ChannelDocumentMedia, error) {
	taskID := call.Task.ID
	access, allowed, ambiguous := s.channelDocumentTurnAccess(ctx, call, false, false, documentReceiptID(args))
	if ambiguous != nil {
		s.auditChannelDocument(ctx, ChannelDocumentMediaToolName, taskID, "", "", store.ChannelRouteErrorReceiptRequired)
		return ChannelDocumentMedia{}, ambiguous
	}
	if !allowed {
		s.auditChannelDocument(ctx, ChannelDocumentMediaToolName, taskID, "", "", "channel_doc_forbidden")
		return ChannelDocumentMedia{}, ErrAgentCallForbidden
	}
	var input channelDocumentMediaInput
	if len(args) > 8192 || decodePetMCPAdminJSON(args, &input) != nil || !validMediaSelection(input.BlockIDs) {
		err := channelDocumentError{"channel_doc_media_invalid_arguments", "请提供文档标识，并选择至多 5 个不同的媒体块 ID"}
		s.auditChannelDocument(ctx, ChannelDocumentMediaToolName, taskID, "", "", err.ResultCode())
		return ChannelDocumentMedia{}, err
	}
	if len(input.BlockIDs) > 0 && !s.AgentWriteAllowed(ctx, call) {
		s.auditChannelDocument(ctx, ChannelDocumentMediaToolName, taskID, "", "", "agent_read_only")
		return ChannelDocumentMedia{}, ErrAgentReadOnly
	}
	var result ChannelDocumentMedia
	err := s.withChannelDocument(ctx, ChannelDocumentMediaToolName, taskID, access, input.channelDocumentInput, "", func(provider string) (channelDocumentAction, error) {
		if provider != "feishu" {
			return nil, errUnsupportedDocumentProvider
		}
		link, ok := cloudread.ParseLink(input.URL, input.Kind, input.Token)
		if !ok {
			return nil, errUnsupportedDocumentLink
		}
		return func(ctx context.Context, instance domain.ChannelInstance, secret string) (string, error) {
			ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			doc, err := newFeishuDocumentReader(instance, secret).OpenMediaDocument(ctx, link)
			if err != nil {
				return "", err
			}
			if len(input.BlockIDs) != 0 {
				var code string
				result, code = s.downloadChannelDocumentMedia(ctx, call, instance.ID, doc, input.BlockIDs)
				return code, nil
			}
			items := doc.Items()
			result.Items = make([]ChannelDocumentMediaItem, 0, len(items))
			for _, item := range items {
				result.Items = append(result.Items, ChannelDocumentMediaItem{Media: item})
			}
			return "ok", nil
		}, nil
	})
	return result, err
}

func validMediaSelection(ids []string) bool {
	if len(ids) > maxDocumentMediaSelection {
		return false
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if !cloudread.ValidBlockID(id) || seen[id] {
			return false
		}
		seen[id] = true
	}
	return true
}

func (s *Service) downloadChannelDocumentMedia(ctx context.Context, call AgentCallContext, instanceID string, doc cloudread.MediaDocument, ids []string) (ChannelDocumentMedia, string) {
	items := make([]ChannelDocumentMediaItem, 0, len(ids))
	budget := int64(maxDocumentMediaBatchBytes)
	failures := 0
	for _, id := range ids {
		media, content, mediaType, err := doc.Download(ctx, id, budget)
		item := ChannelDocumentMediaItem{Media: media}
		if err == nil {
			budget -= int64(len(content))
			// Retries in this Turn reuse the same draft, even when two
			// different blocks have the same display name or bytes.
			key := strings.Join([]string{ChannelDocumentMediaToolName, call.Task.ID, call.Turn.ID, instanceID, doc.ID(), id}, "\x00")
			attachment, saveErr := s.store.CreateChannelAttachment(ctx, key, call.Task.ID, media.Name, mediaType, content, s.now().UTC())
			if saveErr != nil {
				err = channelDocumentError{"channel_doc_media_store_failed", "无法保存此 Task 附件"}
			} else {
				item.Name = attachment.Name
				item.AttachmentID, item.MessageID = attachment.ID, attachment.MessageID
				item.MediaType, item.Size = attachment.MediaType, attachment.Size
			}
		}
		if err != nil {
			failures++
			item.ErrorCode, item.Error = channelDocumentResultCode(err), err.Error()
		}
		items = append(items, item)
	}
	code := "ok"
	switch {
	case failures == len(ids):
		code = "channel_doc_media_failed"
	case failures > 0:
		code = "channel_doc_media_partial_failure"
	}
	return ChannelDocumentMedia{Items: items}, code
}
