package cloudread

import (
	"context"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	larkcore "github.com/larksuite/oapi-sdk-go/v3/core"
	larkdocx "github.com/larksuite/oapi-sdk-go/v3/service/docx/v1"
)

const (
	MaxMediaBytes = 20 << 20
	blockPageSize = 500
	maxBlockPages = 100
)

type Media struct {
	BlockID string `json:"block_id"`
	Kind    string `json:"kind"`
	Name    string `json:"name"`
	Width   int    `json:"width,omitempty"`
	Height  int    `json:"height,omitempty"`
}

type mediaBlock struct {
	Media
	token string
}

// MediaDocument keeps the credentials and media tokens private. Each download
// must select a block returned by the list endpoint for this document.
type MediaDocument struct {
	reader Reader
	id     string
	token  string
	items  []Media
	blocks map[string]mediaBlock
}

func (d MediaDocument) Items() []Media { return append([]Media{}, d.items...) }
func (d MediaDocument) ID() string     { return d.id }

func ValidBlockID(id string) bool { return validToken(id) }

func (r Reader) OpenMediaDocument(ctx context.Context, link Link) (MediaDocument, error) {
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	if !validKind(link.Kind) || !validToken(link.Token) {
		return MediaDocument{}, Error{"channel_doc_unsupported_link", "请提供有效的飞书 wiki 或 docx 标识"}
	}
	if r.tenantToken == nil || r.mediaClient.client == nil {
		return MediaDocument{}, Error{"channel_doc_upstream_error", "飞书云文档客户端不可用"}
	}
	token, err := r.tenantToken(ctx)
	if err != nil {
		return MediaDocument{}, toolError(ctx, err)
	}
	options := []larkcore.RequestOptionFunc{larkcore.WithTenantAccessToken(token)}
	id, _, err := r.resolveDocx(ctx, link, options)
	if err != nil {
		return MediaDocument{}, toolError(ctx, err)
	}
	doc := MediaDocument{reader: r, id: id, token: token, blocks: make(map[string]mediaBlock)}
	if err := doc.listBlocks(ctx, options); err != nil {
		return MediaDocument{}, err
	}
	return doc, nil
}

func (d *MediaDocument) listBlocks(ctx context.Context, options []larkcore.RequestOptionFunc) error {
	var cursor string
	seen := make(map[string]bool)
	for range maxBlockPages {
		data, err := d.reader.readBlockPage(ctx, d.id, cursor, blockPageSize, options)
		if err != nil {
			return toolError(ctx, err)
		}
		for _, block := range data.Items {
			item, ok := parseMediaBlock(block)
			if !ok {
				continue
			}
			if old, exists := d.blocks[item.BlockID]; exists {
				if old != item {
					return Error{"channel_doc_upstream_error", "分页期间文档媒体块发生变化，请重试"}
				}
				continue
			}
			d.items = append(d.items, item.Media)
			d.blocks[item.BlockID] = item
		}
		if data.HasMore == nil || !*data.HasMore {
			return nil
		}
		cursor = larkcore.StringValue(data.PageToken)
		if cursor == "" || len(cursor) > 4096 || seen[cursor] {
			return Error{"channel_doc_upstream_error", "飞书返回了无效的文档块分页标记"}
		}
		seen[cursor] = true
		// The block list API permits five requests per second per app.
		select {
		case <-ctx.Done():
			return toolError(ctx, ctx.Err())
		case <-time.After(210 * time.Millisecond):
		}
	}
	return Error{"channel_doc_media_page_limit", "文档块分页超过读取上限"}
}

func (r Reader) readBlockPage(ctx context.Context, id, cursor string, size int, options []larkcore.RequestOptionFunc) (*larkdocx.ListDocumentBlockRespData, error) {
	req := larkdocx.NewListDocumentBlockReqBuilder().DocumentId(id).DocumentRevisionId(-1).PageSize(size)
	if cursor != "" {
		req.PageToken(cursor)
	}
	resp, err := r.docx.DocumentBlock.List(ctx, req.Build(), options...)
	if err != nil {
		return nil, readError{cause: err}
	}
	if !resp.Success() {
		return nil, readError{code: resp.Code, status: resp.StatusCode}
	}
	if resp.Data == nil || len(resp.Data.Items) > size {
		return nil, Error{"channel_doc_upstream_error", "飞书返回了无效的文档块分页数据"}
	}
	return resp.Data, nil
}

func parseMediaBlock(block *larkdocx.Block) (mediaBlock, bool) {
	if block == nil || block.BlockType == nil {
		return mediaBlock{}, false
	}
	item := mediaBlock{Media: Media{BlockID: larkcore.StringValue(block.BlockId)}}
	if !ValidBlockID(item.BlockID) {
		return mediaBlock{}, false
	}
	switch *block.BlockType {
	case 23: // File
		if block.File == nil {
			return mediaBlock{}, false
		}
		item.Kind, item.token = "file", larkcore.StringValue(block.File.Token)
		item.Name = safeMediaName(larkcore.StringValue(block.File.Name))
	case 27: // Image
		if block.Image == nil {
			return mediaBlock{}, false
		}
		item.Kind, item.token = "image", larkcore.StringValue(block.Image.Token)
		item.Width, item.Height = larkcore.IntValue(block.Image.Width), larkcore.IntValue(block.Image.Height)
	default:
		return mediaBlock{}, false
	}
	if !validToken(item.token) {
		item.token = ""
	}
	if item.Name == "" {
		item.Name = safeMediaName(item.Kind + "-" + item.BlockID)
	}
	return item, true
}

func safeMediaName(name string) string {
	name = name[strings.LastIndexAny(name, `/\`)+1:]
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		if strings.ContainsRune(`<>:"|?*`, r) {
			return '_'
		}
		return r
	}, name)
	if len(name) > 180 {
		end := 180
		for !utf8.RuneStart(name[end]) {
			end--
		}
		name = name[:end]
	}
	name = strings.TrimRight(strings.TrimSpace(name), ". ")
	stem, _, _ := strings.Cut(strings.ToUpper(name), ".")
	switch strings.TrimSpace(stem) {
	case "CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$",
		"COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9", "COM¹", "COM²", "COM³",
		"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9", "LPT¹", "LPT²", "LPT³":
		name = "_" + name
	}
	return name
}

// Download returns bytes for a block of this document, using the same app
// identity that listed the blocks. The caller may lower the per-file cap.
func (d MediaDocument) Download(ctx context.Context, blockID string, limit int64) (Media, []byte, string, error) {
	item, found := d.blocks[blockID]
	if !found {
		return Media{BlockID: blockID}, nil, "", Error{"channel_doc_media_not_found", "该文档中没有此媒体块"}
	}
	if item.token == "" {
		return item.Media, nil, "", Error{"channel_doc_media_invalid", "媒体块缺少有效的素材标识"}
	}
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	content, mediaType, err := d.download(ctx, item.token, min(limit, MaxMediaBytes))
	if err != nil {
		return item.Media, nil, "", err
	}
	if item.Kind == "image" {
		switch mediaType {
		case "image/png":
			item.Name += ".png"
		case "image/jpeg":
			item.Name += ".jpg"
		case "image/gif":
			item.Name += ".gif"
		case "image/webp":
			item.Name += ".webp"
		}
	}
	return item.Media, content, mediaType, nil
}

func (d MediaDocument) download(ctx context.Context, token string, limit int64) ([]byte, string, error) {
	tooLarge := Error{"channel_doc_media_too_large", "素材超过下载大小上限"}
	if limit <= 0 {
		return nil, "", tooLarge
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.reader.baseURL+"/open-apis/drive/v1/medias/"+token+"/download", nil)
	if err != nil {
		return nil, "", toolError(ctx, err)
	}
	req.Header.Set("Authorization", "Bearer "+d.token)
	resp, err := d.reader.mediaClient.do(req)
	if err != nil {
		return nil, "", mediaToolError(ctx, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, "", Error{"channel_doc_upstream_error", "飞书未返回完整素材"}
	}
	if resp.ContentLength > limit {
		return nil, "", tooLarge
	}
	content, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, "", toolError(ctx, err)
	}
	if int64(len(content)) > limit {
		return nil, "", tooLarge
	}
	if len(content) == 0 {
		return nil, "", Error{"channel_doc_media_empty", "飞书返回了空素材"}
	}
	mediaType, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	_, params, _ := mime.ParseMediaType(resp.Header.Get("Content-Disposition"))
	if mediaType == "application/json" && params["filename"] == "" {
		var envelope struct{ Code int }
		if json.Unmarshal(content, &envelope) == nil && envelope.Code != 0 {
			return nil, "", mediaToolError(ctx, readError{code: envelope.Code})
		}
	}
	// The Task UI previews only specific image MIME types. Classify the bytes
	// here so an upstream MIME header alone cannot mark content for preview.
	return content, http.DetectContentType(content), nil
}

func mediaToolError(ctx context.Context, err error) error {
	if failure, ok := err.(readError); ok {
		switch {
		case failure.code == 99991672:
			return Error{"channel_doc_scope_denied", "请为所选渠道实例授权 docs:document.media:download"}
		case failure.status == http.StatusNotFound:
			return Error{"channel_doc_media_not_found", "飞书返回素材不存在或已删除"}
		case failure.status == http.StatusForbidden:
			return Error{"channel_doc_resource_denied", "所选渠道应用无权下载此素材，请检查文档资源权限和下载限制"}
		}
	}
	return toolError(ctx, err)
}
