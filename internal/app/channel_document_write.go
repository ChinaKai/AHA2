package app

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"

	"github.com/ChinaKai/AHA2/internal/agentapi"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/gateway"
	"github.com/ChinaKai/AHA2/internal/store"
	"github.com/ChinaKai/AHA2/internal/workspace"
)

const (
	ChannelDocumentWriteToolName = "channel_doc_write"
	maxDocumentEditBytes         = 32 << 10
	documentListBlocks           = "list_blocks"
	documentUploadFile           = "upload_file"
	documentUploadImage          = "upload_image"
)

var (
	errInvalidDocumentWrite = channelDocumentError{"channel_doc_write_invalid_arguments", "请检查操作所需的文档块、文本、索引和附件参数"}
	errDocumentUploadSize   = channelDocumentError{"channel_doc_attachment_too_large", "附件大小必须为 1 字节至 20 MiB"}
)

func documentWriteActions() []string {
	return []string{documentListBlocks, "insert_markdown", "update_text", "delete_blocks", documentUploadFile, documentUploadImage}
}

func ChannelDocumentWriteTool() gateway.ChatTool {
	properties := map[string]any{
		"action": map[string]any{"type": "string", "enum": documentWriteActions()},
		"kind":   map[string]any{"type": "string", "enum": []string{"wiki", "docx"}},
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

// DocumentEdit excludes routing and local file references. Pointer fields
// distinguish omitted arguments from an empty string or a zero index.
type DocumentEdit struct {
	Action        string  `json:"action"`
	ParentBlockID string  `json:"parent_block_id"`
	BlockID       string  `json:"block_id"`
	Index         *int    `json:"index"`
	StartIndex    *int    `json:"start_index"`
	EndIndex      *int    `json:"end_index"`
	Markdown      *string `json:"markdown"`
	Text          *string `json:"text"`
	Cursor        string  `json:"cursor"`
}

func (in DocumentEdit) isUpload() bool {
	return in.Action == documentUploadFile || in.Action == documentUploadImage
}

type ChannelDocumentWriteResult struct {
	Blocks      *[]DocumentBlock `json:"blocks,omitempty"`
	Truncated   bool             `json:"truncated,omitempty"`
	NextCursor  string           `json:"next_cursor,omitempty"`
	BlockIDs    []string         `json:"block_ids,omitempty"`
	BlockID     string           `json:"block_id,omitempty"`
	ContainerID string           `json:"container_block_id,omitempty"`
	Revision    *int             `json:"document_revision_id,omitempty"`
}

type DocumentBlock struct {
	ID       string              `json:"block_id"`
	ParentID string              `json:"parent_id"`
	Type     int                 `json:"block_type"`
	Index    *int                `json:"index,omitempty"`
	Text     string              `json:"text,omitempty"`
	Media    *DocumentMediaBlock `json:"media,omitempty"`
}

type channelDocumentWriteInput struct {
	channelDocumentInput
	DocumentEdit
	Path         *string `json:"path"`
	AttachmentID *string `json:"attachment_id"`
	FileName     string  `json:"file_name"`
}

func (s *Service) AgentChannelDocumentWrite(ctx context.Context, claims agentapi.Claims, pet bool, args json.RawMessage) (ChannelDocumentWriteResult, error) {
	var input channelDocumentWriteInput
	validJSON := len(args) <= 6*maxDocumentEditBytes+16384 && decodePetMCPAdminJSON(args, &input) == nil
	action := input.Action
	if !slices.Contains(documentWriteActions(), action) {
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
		return ChannelDocumentWriteResult{}, err
	}
	write := action != "" && action != documentListBlocks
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
		return ChannelDocumentWriteResult{}, ambiguous
	}
	if !allowed {
		auditRejection("", "channel_doc_forbidden")
		return ChannelDocumentWriteResult{}, ErrAgentCallForbidden
	}
	if !validJSON || action == "" || (s.documents != nil && !s.documents.ValidEdit(input.DocumentEdit)) || !input.validSource() {
		auditRejection(access.boundID, errInvalidDocumentWrite.ResultCode())
		return ChannelDocumentWriteResult{}, errInvalidDocumentWrite
	}
	if write && !pet && !s.AgentWriteAllowed(ctx, call) {
		auditRejection(access.boundID, "agent_read_only")
		return ChannelDocumentWriteResult{}, ErrAgentReadOnly
	}
	if write && !access.writeAllowed {
		err := channelDocumentError{"channel_doc_permission_required", "请先调用 channel_request_permission 向 owner 申请批准，等批准后的续行 Turn 再写入文档"}
		auditRejection(access.boundID, err.ResultCode())
		return ChannelDocumentWriteResult{}, err
	}

	var result ChannelDocumentWriteResult
	apply := func(ctx context.Context, target DocumentTarget, instance domain.ChannelInstance, secret string) (string, error) {
		name, content, err := s.channelDocUploadSource(ctx, call, input)
		if err != nil {
			return "", err
		}
		result, err = target.Write(ctx, instance, secret, input.DocumentEdit, name, content)
		return "ok", err
	}
	err = s.withChannelDocument(ctx, ChannelDocumentWriteToolName, call.Task.ID, access, input.channelDocumentInput, action, apply)
	return result, err
}

func (in channelDocumentWriteInput) validSource() bool {
	if !in.isUpload() {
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
	if !input.isUpload() {
		return "", nil, nil
	}
	var name string
	var content []byte
	var err error
	if input.Path != nil {
		bound, workDir, lookupErr := s.agentAttachmentWorkspace(ctx, call.Task)
		if lookupErr != nil || bound.ReadOnly {
			return "", nil, errInvalidDocumentWrite
		}
		err = workspace.StreamWorkspaceAttachment(ctx, bound, workDir, call.Task.ID, call.Turn.AgentID, *input.Path, maxDocumentMediaBytes,
			func(_ context.Context, sourceName string, source io.Reader) error {
				name = sourceName
				content, err = readChannelDocUpload(source)
				return err
			})
	} else {
		name, content, err = s.readChannelDocTaskAttachment(ctx, call.Task.ID, *input.AttachmentID)
	}
	switch {
	case errors.Is(err, errDocumentUploadSize), errors.Is(err, workspace.ErrAttachmentUploadSize):
		return "", nil, errDocumentUploadSize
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
	if item.Size > maxDocumentMediaBytes || item.Size < 1 {
		return "", nil, errDocumentUploadSize
	}
	file, err := s.store.OpenAttachmentContent(item)
	if err != nil {
		return "", nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return "", nil, errInvalidDocumentWrite
	}
	if info.Size() > maxDocumentMediaBytes {
		return "", nil, errDocumentUploadSize
	}
	content, err := readChannelDocUpload(file)
	if err != nil {
		return "", nil, err
	}
	if int64(len(content)) != item.Size {
		return "", nil, errInvalidDocumentWrite
	}
	return item.Name, content, nil
}

func readChannelDocUpload(source io.Reader) ([]byte, error) {
	content, err := io.ReadAll(io.LimitReader(source, maxDocumentMediaBytes+1))
	if err != nil {
		return nil, err
	}
	if len(content) == 0 || len(content) > maxDocumentMediaBytes {
		return nil, errDocumentUploadSize
	}
	return content, nil
}
