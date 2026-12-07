package cloudread

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"slices"
	"strconv"
	"time"

	larkcore "github.com/larksuite/oapi-sdk-go/v3/core"
	larkdocx "github.com/larksuite/oapi-sdk-go/v3/service/docx/v1"
)

const (
	fileBlockType          = 23
	imageBlockType         = 27
	viewBlockType          = 33
	maxUploadResponseBytes = 1 << 20
)

func (d writeDocument) upload(ctx context.Context, parent string, index int, image bool, name string, content []byte) (WriteResult, error) {
	blockType, parentType := fileBlockType, "docx_file"
	empty := &larkdocx.Block{BlockType: &blockType, File: &larkdocx.File{}}
	if image {
		blockType, parentType = imageBlockType, "docx_image"
		empty.File, empty.Image = nil, &larkdocx.Image{}
	}
	req := larkdocx.NewCreateDocumentBlockChildrenReqBuilder().DocumentId(d.id).BlockId(parent).
		DocumentRevisionId(-1).Body(&larkdocx.CreateDocumentBlockChildrenReqBody{
		Index: &index, Children: []*larkdocx.Block{empty},
	}).Build()
	created, err := d.docx.DocumentBlockChildren.Create(ctx, req, d.options...)
	if err != nil {
		return WriteResult{}, attachmentStageError(ctx, "创建附件块", readError{cause: err})
	}
	if !created.Success() {
		return WriteResult{}, attachmentStageError(ctx, "创建附件块", readError{code: created.Code, status: created.StatusCode})
	}
	if created.Data == nil || len(created.Data.Children) != 1 || created.Data.Children[0] == nil {
		return WriteResult{}, attachmentStageError(ctx, "创建附件块", errWriteData)
	}
	outer := created.Data.Children[0]
	outerID := larkcore.StringValue(outer.BlockId)
	if !ValidBlockID(outerID) {
		return WriteResult{}, attachmentStageError(ctx, "创建附件块", errWriteData)
	}
	attached := false
	defer func() {
		if !attached {
			d.rollbackAttachment(ctx, parent, outerID, created.Data.DocumentRevisionId)
		}
	}()

	blockID := outerID
	switch actual := larkcore.IntValue(outer.BlockType); {
	case actual == blockType:
	case !image && actual == viewBlockType && len(outer.Children) > 0 && ValidBlockID(outer.Children[0]):
		blockID = outer.Children[0]
	default:
		return WriteResult{}, attachmentStageError(ctx, "解析附件块", errWriteData)
	}
	token, err := d.uploadMedia(ctx, parentType, blockID, name, content)
	if err != nil {
		return WriteResult{}, attachmentStageError(ctx, "上传素材", err)
	}
	update := &larkdocx.UpdateBlockRequest{ReplaceFile: &larkdocx.ReplaceFileRequest{Token: &token}}
	if image {
		update.ReplaceFile, update.ReplaceImage = nil, &larkdocx.ReplaceImageRequest{Token: &token}
	}
	revision, err := d.patchBlock(ctx, blockID, update)
	if err != nil {
		return WriteResult{}, attachmentStageError(ctx, "绑定素材", err)
	}
	attached = true
	result := WriteResult{BlockID: blockID, Revision: revision}
	if blockID != outerID {
		result.ContainerID = outerID
	}
	return result, nil
}

func (d writeDocument) rollbackAttachment(ctx context.Context, parent, outerID string, revision *int) {
	if revision == nil || *revision < 1 {
		return
	}
	// Resolve the position by ID and delete against the creation revision. A
	// concurrent change or a bind whose response was lost can advance it.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	block, err := d.getBlock(ctx, parent, *revision)
	if err != nil {
		return
	}
	if index := slices.Index(block.Children, outerID); index >= 0 {
		_, _ = d.deleteChildren(ctx, parent, index, index+1, *revision)
	}
}

func attachmentStageError(ctx context.Context, stage string, err error) error {
	mapped := writeToolError(ctx, err, false)
	mapped.message = stage + "失败。" + mapped.message
	return mapped
}

func (d writeDocument) uploadMedia(ctx context.Context, parentType, blockID, name string, content []byte) (string, error) {
	// Keep multipart headers separate so the bounded file buffer need not be
	// copied. Supplying Content-Length also avoids chunked upload.
	var framing bytes.Buffer
	writer := multipart.NewWriter(&framing)
	for _, field := range []struct{ name, value string }{
		{"file_name", name}, {"parent_type", parentType}, {"parent_node", blockID}, {"size", strconv.Itoa(len(content))},
	} {
		if err := writer.WriteField(field.name, field.value); err != nil {
			return "", err
		}
	}
	if _, err := writer.CreateFormFile("file", name); err != nil {
		return "", err
	}
	headerSize := framing.Len()
	if err := writer.Close(); err != nil {
		return "", err
	}
	body := io.MultiReader(bytes.NewReader(framing.Bytes()[:headerSize]), bytes.NewReader(content), bytes.NewReader(framing.Bytes()[headerSize:]))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.baseURL+"/open-apis/drive/v1/medias/upload_all", body)
	if err != nil {
		return "", err
	}
	req.ContentLength = int64(framing.Len() + len(content))
	req.Header.Set("Authorization", "Bearer "+d.token)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	resp, err := d.mediaClient.Do(req)
	if err != nil {
		return "", readError{cause: err}
	}
	defer resp.Body.Close()
	var result struct {
		Code int `json:"code"`
		Data struct {
			Token string `json:"file_token"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxUploadResponseBytes)).Decode(&result); err != nil {
		return "", errWriteData
	}
	if result.Code != 0 {
		return "", readError{code: result.Code, status: resp.StatusCode}
	}
	if !validToken(result.Data.Token) {
		return "", errWriteData
	}
	return result.Data.Token, nil
}
