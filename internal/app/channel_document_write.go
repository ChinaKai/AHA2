package app

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"

	"github.com/ChinaKai/AHA2/internal/agentapi"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/gateway"
	"github.com/ChinaKai/AHA2/internal/store"
	"github.com/ChinaKai/AHA2/internal/workspace"
	"github.com/ChinaKai/AHA2/plugins/feishu/cloudread"
)

const ChannelDocumentWriteToolName = "channel_doc_write"

func newFeishuDocumentReader(instance domain.ChannelInstance, secret string) cloudread.Reader {
	brand, _ := instance.Config["tenant_brand"].(string)
	return cloudread.NewReader(instance.AppID, secret, strings.ToLower(strings.TrimSpace(brand)))
}

func ChannelDocumentWriteTool() gateway.ChatTool {
	properties := map[string]any{
		"action": map[string]any{"type": "string", "enum": []string{
			cloudread.ListBlocks, cloudread.InsertMarkdown, cloudread.UpdateText, cloudread.DeleteBlocks, cloudread.UploadFile, cloudread.UploadImage,
		}},
		"kind": map[string]any{"type": "string", "enum": []string{"wiki", "docx"}},
	}
	for _, name := range []string{"url", "token", "channel_instance_id", "parent_block_id", "block_id", "markdown", "text", "path", "attachment_id", "file_name", "cursor"} {
		properties[name] = map[string]any{"type": "string"}
	}
	for _, name := range []string{"index", "start_index", "end_index"} {
		properties[name] = map[string]any{"type": "integer"}
	}
	return gateway.ChatTool{
		Name: ChannelDocumentWriteToolName,
		Description: "Feishu wiki/docx: url or kind+token. Markdown and text: 32 KiB. Delete [start_index,end_index). " +
			"Upload workspace path or Task attachment_id (20 MiB). Defaults: root, append. Use channel_request_permission for non-Owner writes.",
		Parameters: map[string]any{"type": "object", "properties": properties, "required": []string{"action"}, "additionalProperties": false},
	}
}

type channelDocumentWriteInput struct {
	channelDocumentInput
	cloudread.WriteInput
	Path         *string `json:"path"`
	AttachmentID *string `json:"attachment_id"`
	FileName     string  `json:"file_name"`
}

func (s *Service) AgentChannelDocumentWrite(ctx context.Context, claims agentapi.Claims, pet bool, args json.RawMessage) (cloudread.WriteResult, error) {
	var input channelDocumentWriteInput
	validJSON := len(args) <= 6*cloudread.MaxEditBytes+16384 && decodePetMCPAdminJSON(args, &input) == nil
	action := input.Action
	if !cloudread.ValidWriteAction(action) {
		action = ""
	}
	auditRejection := func(instanceID, code string) {
		var provider string
		if instanceID != "" {
			if instance, err := s.store.ChannelInstance(ctx, instanceID); err == nil {
				provider = instance.ProviderKey
			}
		}
		s.auditChannelDocument(ctx, ChannelDocumentWriteToolName, claims.TaskID, instanceID, provider, code, channelDocumentWriteAudit{action: action})
	}

	call, err := s.AgentCallContext(ctx, claims, true)
	if err != nil {
		auditRejection("", "channel_doc_forbidden")
		return cloudread.WriteResult{}, err
	}
	write := action != "" && action != cloudread.ListBlocks
	var access channelDocumentAccess
	var allowed bool
	var ambiguous error
	if pet {
		access, allowed = s.petChannelDocumentAccess(ctx, call, true, write)
	} else {
		access, allowed, ambiguous = s.channelDocumentTurnAccess(ctx, call, false, write, documentReceiptID(args))
	}
	if ambiguous != nil {
		auditRejection("", store.ChannelRouteErrorReceiptRequired)
		return cloudread.WriteResult{}, ambiguous
	}
	if !allowed {
		auditRejection("", "channel_doc_forbidden")
		return cloudread.WriteResult{}, ErrAgentCallForbidden
	}
	if !validJSON || !input.Valid() || !input.validSource() {
		auditRejection(access.boundID, cloudread.ErrInvalidWrite.ResultCode())
		return cloudread.WriteResult{}, cloudread.ErrInvalidWrite
	}
	if write && !pet && !s.AgentWriteAllowed(ctx, call) {
		auditRejection(access.boundID, "agent_read_only")
		return cloudread.WriteResult{}, ErrAgentReadOnly
	}
	if write && !access.writeAllowed {
		err := channelDocumentError{"channel_doc_permission_required", "请先调用 channel_request_permission 向 owner 申请批准，等批准后的续行 Turn 再写入文档"}
		auditRejection(access.boundID, err.ResultCode())
		return cloudread.WriteResult{}, err
	}

	var result cloudread.WriteResult
	err = s.withChannelDocument(ctx, ChannelDocumentWriteToolName, call.Task.ID, access, input.channelDocumentInput, action, func(provider string) (channelDocumentAction, error) {
		if provider != "feishu" {
			return nil, channelDocumentError{"channel_doc_unsupported_provider", "该渠道暂不支持云文档编辑"}
		}
		link, ok := cloudread.ParseLink(input.URL, input.Kind, input.Token)
		if !ok {
			return nil, errUnsupportedDocumentLink
		}
		return func(ctx context.Context, instance domain.ChannelInstance, secret string) (string, error) {
			name, content, err := s.channelDocUploadSource(ctx, call, input)
			if err != nil {
				return "", err
			}
			result, err = newFeishuDocumentReader(instance, secret).WriteDocument(ctx, link, input.WriteInput, name, content)
			return "ok", err
		}, nil
	})
	return result, err
}

func (in channelDocumentWriteInput) validSource() bool {
	if !in.IsUpload() {
		return in.Path == nil && in.AttachmentID == nil && in.FileName == ""
	}
	if len(in.FileName) > 1024 {
		return false
	}
	if in.Path != nil {
		return in.AttachmentID == nil && *in.Path != "" && len(*in.Path) <= workspace.MaxAttachmentUploadPath
	}
	return in.AttachmentID != nil && agentAttachmentID.MatchString(*in.AttachmentID)
}

func (s *Service) channelDocUploadSource(ctx context.Context, call AgentCallContext, input channelDocumentWriteInput) (string, []byte, error) {
	if !input.IsUpload() {
		return "", nil, nil
	}
	var name string
	var content []byte
	var err error
	if input.Path != nil {
		bound, workDir, lookupErr := s.agentAttachmentWorkspace(ctx, call.Task)
		if lookupErr != nil || bound.ReadOnly {
			return "", nil, cloudread.ErrInvalidWrite
		}
		err = workspace.StreamWorkspaceAttachment(ctx, bound, workDir, call.Task.ID, call.Turn.AgentID, *input.Path, cloudread.MaxMediaBytes,
			func(_ context.Context, sourceName string, source io.Reader) error {
				name = sourceName
				content, err = readChannelDocUpload(source)
				return err
			})
	} else {
		name, content, err = s.readChannelDocTaskAttachment(ctx, call.Task.ID, *input.AttachmentID)
	}
	switch {
	case errors.Is(err, cloudread.ErrUploadSize), errors.Is(err, workspace.ErrAttachmentUploadSize):
		return "", nil, cloudread.ErrUploadSize
	case errors.Is(err, context.DeadlineExceeded):
		return "", nil, channelDocumentError{"channel_doc_timeout", "读取附件超时"}
	case err != nil:
		return "", nil, channelDocumentError{"channel_doc_write_invalid_arguments", "请提供当前 Task 内可读取的普通文件或附件"}
	}
	if input.FileName != "" {
		name = input.FileName
	}
	return name, content, nil
}

func (s *Service) readChannelDocTaskAttachment(ctx context.Context, taskID, id string) (string, []byte, error) {
	item, err := s.store.Attachment(ctx, taskID, id)
	if err != nil {
		return "", nil, err
	}
	if item.Size > cloudread.MaxMediaBytes || item.Size < 1 {
		return "", nil, cloudread.ErrUploadSize
	}
	file, err := s.store.OpenAttachmentContent(item)
	if err != nil {
		return "", nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return "", nil, cloudread.ErrInvalidWrite
	}
	if info.Size() > cloudread.MaxMediaBytes {
		return "", nil, cloudread.ErrUploadSize
	}
	content, err := readChannelDocUpload(file)
	if err != nil {
		return "", nil, err
	}
	if int64(len(content)) != item.Size {
		return "", nil, cloudread.ErrInvalidWrite
	}
	return item.Name, content, nil
}

func readChannelDocUpload(source io.Reader) ([]byte, error) {
	content, err := io.ReadAll(io.LimitReader(source, cloudread.MaxMediaBytes+1))
	if err != nil {
		return nil, err
	}
	if len(content) == 0 || len(content) > cloudread.MaxMediaBytes {
		return nil, cloudread.ErrUploadSize
	}
	return content, nil
}
