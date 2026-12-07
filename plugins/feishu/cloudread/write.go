package cloudread

import (
	"context"
	"errors"
	"strings"
	"time"

	larkcore "github.com/larksuite/oapi-sdk-go/v3/core"
	larkdocx "github.com/larksuite/oapi-sdk-go/v3/service/docx/v1"
)

const (
	ListBlocks     = "list_blocks"
	InsertMarkdown = "insert_markdown"
	UpdateText     = "update_text"
	DeleteBlocks   = "delete_blocks"
	UploadFile     = "upload_file"
	UploadImage    = "upload_image"

	MaxEditBytes = 32 << 10
	WriteTimeout = 60 * time.Second
)

var (
	ErrInvalidWrite = Error{"channel_doc_write_invalid_arguments", "请检查操作所需的文档块、文本、索引和附件参数"}
	ErrUploadSize   = Error{"channel_doc_attachment_too_large", "附件大小必须为 1 字节至 20 MiB"}
	errWriteData    = errors.New("invalid cloud document API response")
)

type WriteInput struct {
	Action   string  `json:"action"`
	ParentID string  `json:"parent_block_id"`
	BlockID  string  `json:"block_id"`
	Index    *int    `json:"index"`
	Start    *int    `json:"start_index"`
	End      *int    `json:"end_index"`
	Markdown *string `json:"markdown"`
	Text     *string `json:"text"`
	Cursor   string  `json:"cursor"`
}

type WriteResult struct {
	Blocks      *[]BlockSummary `json:"blocks,omitempty"`
	Truncated   bool            `json:"truncated,omitempty"`
	NextCursor  string          `json:"next_cursor,omitempty"`
	BlockIDs    []string        `json:"block_ids,omitempty"`
	BlockID     string          `json:"block_id,omitempty"`
	ContainerID string          `json:"container_block_id,omitempty"`
	Revision    *int            `json:"document_revision_id,omitempty"`
}

func (in WriteInput) IsUpload() bool {
	return in.Action == UploadFile || in.Action == UploadImage
}

func ValidWriteAction(action string) bool {
	switch action {
	case ListBlocks, InsertMarkdown, UpdateText, DeleteBlocks, UploadFile, UploadImage:
		return true
	default:
		return false
	}
}

func (in WriteInput) Valid() bool {
	if in.ParentID != "" && !ValidBlockID(in.ParentID) || in.Index != nil && *in.Index < 0 {
		return false
	}
	if in.Cursor != "" && (in.Action != ListBlocks || len(in.Cursor) > 4096) {
		return false
	}
	switch in.Action {
	case ListBlocks:
		return in.ParentID == "" && in.Index == nil && in.BlockID == "" &&
			in.Markdown == nil && in.Text == nil && in.Start == nil && in.End == nil
	case InsertMarkdown:
		return in.Markdown != nil && len(*in.Markdown) <= MaxEditBytes && strings.TrimSpace(*in.Markdown) != "" &&
			in.BlockID == "" && in.Text == nil && in.Start == nil && in.End == nil
	case UpdateText:
		return ValidBlockID(in.BlockID) && in.Text != nil && len(*in.Text) <= MaxEditBytes &&
			in.ParentID == "" && in.Index == nil && in.Markdown == nil && in.Start == nil && in.End == nil
	case DeleteBlocks:
		return in.Start != nil && in.End != nil && *in.Start >= 0 && *in.Start < *in.End &&
			in.Index == nil && in.BlockID == "" && in.Markdown == nil && in.Text == nil
	case UploadFile, UploadImage:
		return in.BlockID == "" && in.Markdown == nil && in.Text == nil && in.Start == nil && in.End == nil
	default:
		return false
	}
}

type writeDocument struct {
	Reader
	id, token string
	options   []larkcore.RequestOptionFunc
}

func (r Reader) WriteDocument(ctx context.Context, link Link, input WriteInput, fileName string, content []byte) (WriteResult, error) {
	if !input.Valid() {
		return WriteResult{}, ErrInvalidWrite
	}
	if !validKind(link.Kind) || !validToken(link.Token) {
		return WriteResult{}, Error{"channel_doc_unsupported_link", "请提供有效的飞书 wiki 或 docx 标识"}
	}
	if input.IsUpload() && (len(content) == 0 || len(content) > MaxMediaBytes) {
		return WriteResult{}, ErrUploadSize
	}
	if r.tenantToken == nil {
		return WriteResult{}, Error{"channel_doc_upstream_error", "飞书云文档客户端不可用"}
	}
	timeout := WriteTimeout
	if input.Action == ListBlocks {
		timeout = Timeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	token, err := r.tenantToken(ctx)
	if err != nil {
		return WriteResult{}, writeToolError(ctx, err, input.Action == ListBlocks)
	}
	options := []larkcore.RequestOptionFunc{larkcore.WithTenantAccessToken(token)}
	id, _, err := r.resolveDocx(ctx, link, options)
	if err != nil {
		return WriteResult{}, writeToolError(ctx, err, true)
	}
	doc := writeDocument{Reader: r, id: id, token: token, options: options}
	result, err := doc.run(ctx, input, safeMediaName(fileName), content)
	if err != nil {
		return WriteResult{}, writeToolError(ctx, err, input.Action == ListBlocks)
	}
	return result, nil
}

func writeToolError(ctx context.Context, err error, reading bool) Error {
	var coded Error
	if errors.As(err, &coded) {
		return coded
	}
	mapped := toolError(ctx, err)
	if !reading {
		switch mapped.code {
		case "channel_doc_scope_denied":
			mapped.message = "请勾选 cloud_docs_write，扫码增量授权并发布应用版本"
		case "channel_doc_resource_denied":
			mapped.message = "请为所选渠道的机器人开通目标文档的编辑权限"
		case "channel_doc_timeout":
			mapped.message = "飞书云文档写入超时"
		}
	}
	return mapped
}

func (d writeDocument) run(ctx context.Context, input WriteInput, name string, content []byte) (WriteResult, error) {
	parent := input.ParentID
	if parent == "" {
		parent = d.id
	}
	index := -1 // Append by default.
	if input.Index != nil {
		index = *input.Index
	}
	switch input.Action {
	case ListBlocks:
		return d.listBlockSummaries(ctx, input.Cursor)
	case InsertMarkdown:
		return d.insertMarkdown(ctx, parent, index, *input.Markdown)
	case UpdateText:
		update := &larkdocx.UpdateBlockRequest{UpdateTextElements: &larkdocx.UpdateTextElementsRequest{
			Elements: []*larkdocx.TextElement{{TextRun: &larkdocx.TextRun{Content: input.Text}}},
		}}
		revision, err := d.patchBlock(ctx, input.BlockID, update)
		return WriteResult{BlockID: input.BlockID, Revision: revision}, err
	case DeleteBlocks:
		revision, err := d.deleteChildren(ctx, parent, *input.Start, *input.End, -1)
		return WriteResult{Revision: revision}, err
	case UploadFile, UploadImage:
		if name == "" {
			return WriteResult{}, ErrInvalidWrite
		}
		return d.upload(ctx, parent, index, input.Action == UploadImage, name, content)
	}
	return WriteResult{}, ErrInvalidWrite
}

func (d writeDocument) insertMarkdown(ctx context.Context, parent string, index int, markdown string) (WriteResult, error) {
	format := "markdown"
	convert := larkdocx.NewConvertDocumentReqBuilder().Body(&larkdocx.ConvertDocumentReqBody{
		ContentType: &format, Content: &markdown,
	}).Build()
	converted, err := d.docx.Document.Convert(ctx, convert, d.options...)
	if err != nil {
		return WriteResult{}, readError{cause: err}
	}
	if !converted.Success() {
		return WriteResult{}, readError{code: converted.Code, status: converted.StatusCode}
	}
	if converted.Data == nil || len(converted.Data.FirstLevelBlockIds) == 0 || len(converted.Data.Blocks) == 0 {
		return WriteResult{}, errWriteData
	}
	if len(converted.Data.BlockIdToImageUrls) != 0 {
		return WriteResult{}, Error{"channel_doc_write_invalid_arguments", "请用 upload_image 插入 Markdown 中的图片"}
	}
	for _, block := range converted.Data.Blocks {
		if block == nil {
			return WriteResult{}, errWriteData
		}
		block.ParentId, block.CommentIds = nil, nil
		if block.Table != nil {
			block.Table.Cells = nil
			if block.Table.Property != nil {
				block.Table.Property.MergeInfo = nil
			}
		}
	}
	req := larkdocx.NewCreateDocumentBlockDescendantReqBuilder().DocumentId(d.id).BlockId(parent).
		DocumentRevisionId(-1).Body(&larkdocx.CreateDocumentBlockDescendantReqBody{
		ChildrenId: converted.Data.FirstLevelBlockIds, Index: &index, Descendants: converted.Data.Blocks,
	}).Build()
	created, err := d.docx.DocumentBlockDescendant.Create(ctx, req, d.options...)
	if err != nil {
		return WriteResult{}, readError{cause: err}
	}
	if !created.Success() {
		return WriteResult{}, readError{code: created.Code, status: created.StatusCode}
	}
	if created.Data == nil {
		return WriteResult{}, errWriteData
	}
	ids := make([]string, 0, len(created.Data.BlockIdRelations))
	for _, relation := range created.Data.BlockIdRelations {
		if relation != nil && ValidBlockID(larkcore.StringValue(relation.BlockId)) {
			ids = append(ids, *relation.BlockId)
		}
	}
	if len(ids) == 0 {
		for _, block := range created.Data.Children {
			if block != nil && ValidBlockID(larkcore.StringValue(block.BlockId)) {
				ids = append(ids, *block.BlockId)
			}
		}
	}
	if len(ids) == 0 {
		return WriteResult{}, errWriteData
	}
	return WriteResult{BlockIDs: ids, Revision: created.Data.DocumentRevisionId}, nil
}

func (d writeDocument) getBlock(ctx context.Context, id string, revision int) (*larkdocx.Block, error) {
	req := larkdocx.NewGetDocumentBlockReqBuilder().DocumentId(d.id).BlockId(id).
		DocumentRevisionId(revision).Build()
	resp, err := d.docx.DocumentBlock.Get(ctx, req, d.options...)
	if err != nil {
		return nil, readError{cause: err}
	}
	if !resp.Success() {
		return nil, readError{code: resp.Code, status: resp.StatusCode}
	}
	if resp.Data == nil || resp.Data.Block == nil {
		return nil, errWriteData
	}
	return resp.Data.Block, nil
}

func (d writeDocument) patchBlock(ctx context.Context, id string, update *larkdocx.UpdateBlockRequest) (*int, error) {
	req := larkdocx.NewPatchDocumentBlockReqBuilder().DocumentId(d.id).BlockId(id).
		DocumentRevisionId(-1).UpdateBlockRequest(update).Build()
	resp, err := d.docx.DocumentBlock.Patch(ctx, req, d.options...)
	if err != nil {
		return nil, readError{cause: err}
	}
	if !resp.Success() {
		return nil, readError{code: resp.Code, status: resp.StatusCode}
	}
	if resp.Data == nil {
		return nil, errWriteData
	}
	return resp.Data.DocumentRevisionId, nil
}

func (d writeDocument) deleteChildren(ctx context.Context, parent string, start, end, revision int) (*int, error) {
	req := larkdocx.NewBatchDeleteDocumentBlockChildrenReqBuilder().DocumentId(d.id).BlockId(parent).
		DocumentRevisionId(revision).Body(&larkdocx.BatchDeleteDocumentBlockChildrenReqBody{
		StartIndex: &start, EndIndex: &end,
	}).Build()
	resp, err := d.docx.DocumentBlockChildren.BatchDelete(ctx, req, d.options...)
	if err != nil {
		return nil, readError{cause: err}
	}
	if !resp.Success() {
		return nil, readError{code: resp.Code, status: resp.StatusCode}
	}
	if resp.Data == nil {
		return nil, errWriteData
	}
	return resp.Data.DocumentRevisionId, nil
}
