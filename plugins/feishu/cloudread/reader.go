package cloudread

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	larkcore "github.com/larksuite/oapi-sdk-go/v3/core"
	larkdocx "github.com/larksuite/oapi-sdk-go/v3/service/docx/v1"
	larkwiki "github.com/larksuite/oapi-sdk-go/v3/service/wiki/v2"
)

const (
	Timeout  = 10 * time.Second
	MaxRunes = 30000
)

type Reader struct {
	wiki        *larkwiki.V2
	docx        *larkdocx.V1
	tenantToken func(context.Context) (string, error)
}

func FromServices(wiki *larkwiki.V2, docx *larkdocx.V1) Reader {
	return Reader{wiki: wiki, docx: docx}
}

type Document struct {
	Type       string `json:"doc_type"`
	Title      string `json:"title"`
	Text       string `json:"text"`
	Characters int    `json:"char_count"`
	Truncated  bool   `json:"truncated"`
}

// ReadForInbound keeps the legacy annotation's error format, trimmed content
// and title behavior. Its caller supplies the shared batch deadline.
func (r Reader) ReadForInbound(ctx context.Context, link Link) (string, string, error) {
	doc, err := r.read(ctx, link, false, nil)
	return doc.Title, strings.TrimSpace(doc.Text), err
}

func (r Reader) ReadDocument(ctx context.Context, link Link) (Document, error) {
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	if !validKind(link.Kind) || !validToken(link.Token) {
		return Document{}, Error{"channel_doc_unsupported_link", "请提供有效的飞书 wiki 或 docx 标识"}
	}
	var options []larkcore.RequestOptionFunc
	if r.tenantToken != nil {
		token, err := r.tenantToken(ctx)
		if err != nil {
			return Document{}, toolError(ctx, err)
		}
		options = append(options, larkcore.WithTenantAccessToken(token))
	}
	doc, err := r.read(ctx, link, true, options)
	if err != nil {
		return Document{}, toolError(ctx, err)
	}
	// Count Unicode code points and slice on a UTF-8 boundary without making
	// a full copy of an oversized document.
	for offset := range doc.Text {
		if doc.Characters == MaxRunes {
			doc.Text = doc.Text[:offset]
			doc.Truncated = true
			break
		}
		doc.Characters++
	}
	return doc, nil
}

func (r Reader) read(ctx context.Context, link Link, metadata bool, options []larkcore.RequestOptionFunc) (Document, error) {
	if r.wiki == nil || r.docx == nil {
		return Document{}, errors.New("cloud_doc_client_missing")
	}
	id, kind, title := link.Token, link.Kind, ""
	if kind == "wiki" {
		response, err := r.wiki.Space.GetNode(ctx, larkwiki.NewGetNodeSpaceReqBuilder().Token(id).ObjType("wiki").Build(), options...)
		if err != nil {
			return Document{}, readError{cause: err}
		}
		if !response.Success() {
			return Document{}, readError{code: response.Code, status: response.StatusCode}
		}
		if response.Data == nil || response.Data.Node == nil {
			return Document{}, errors.New("cloud_doc_node_missing")
		}
		node := response.Data.Node
		id = strings.TrimSpace(larkcore.StringValue(node.ObjToken))
		kind = strings.ToLower(strings.TrimSpace(larkcore.StringValue(node.ObjType)))
		title = strings.TrimSpace(larkcore.StringValue(node.Title))
	}
	if metadata && kind != "docx" {
		return Document{}, errUnsupportedType
	}
	if id == "" {
		return Document{}, errors.New("cloud_doc_token_missing")
	}
	if kind != "docx" {
		return Document{}, errUnsupportedType
	}
	if metadata && !validToken(id) {
		return Document{}, errors.New("cloud_doc_token_invalid")
	}
	response, err := r.docx.Document.RawContent(ctx, larkdocx.NewRawContentDocumentReqBuilder().DocumentId(id).Build(), options...)
	if err != nil {
		return Document{}, readError{cause: err}
	}
	if !response.Success() {
		return Document{}, readError{code: response.Code, status: response.StatusCode}
	}
	if response.Data == nil || response.Data.Content == nil {
		return Document{}, errors.New("cloud_doc_content_missing")
	}
	if metadata && link.Kind == "docx" {
		info, err := r.docx.Document.Get(ctx, larkdocx.NewGetDocumentReqBuilder().DocumentId(id).Build(), options...)
		if err != nil {
			return Document{}, readError{cause: err}
		}
		if !info.Success() {
			return Document{}, readError{code: info.Code, status: info.StatusCode}
		}
		if info.Data == nil || info.Data.Document == nil {
			return Document{}, errors.New("cloud_doc_metadata_missing")
		}
		title = larkcore.StringValue(info.Data.Document.Title)
	}
	return Document{Type: kind, Title: title, Text: *response.Data.Content}, nil
}

var errUnsupportedType = errors.New("cloud_doc_type_unsupported")

type readError struct {
	code, status int
	cause        error
}

func (e readError) Error() string {
	if e.cause != nil {
		return "cloud_doc_transport_failed"
	}
	return fmt.Sprintf("cloud_doc_provider_%d", e.code)
}

type Error struct {
	code, message string
}

func (e Error) Error() string      { return e.code + ": " + e.message }
func (e Error) ResultCode() string { return e.code }

func toolError(ctx context.Context, err error) error {
	var response readError
	var clientTimeout *larkcore.ClientTimeoutError
	var serverTimeout *larkcore.ServerTimeoutError
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return Error{"channel_doc_timeout", "飞书云文档读取超时"}
	}
	if errors.Is(err, errUnsupportedType) {
		return Error{"channel_doc_unsupported_type", "只支持新版飞书文档 docx，知识库节点指向的其他类型暂不支持"}
	}
	if errors.As(err, &response) {
		// A non-2xx HTTP response is intercepted before SDK JSON decoding so
		// bare 403/404 errors are still distinguishable from transport failure.
		var failure readError
		if errors.As(response.cause, &failure) {
			response = failure
		}
		switch {
		case response.code == 99991672:
			return Error{"channel_doc_scope_denied", "请为所选渠道实例扫码授权 cloud_docs_read"}
		case response.code == 131006 || response.code == 1770032 || response.code == 91403:
			return resourcePermissionError()
		case response.code == 131005 || response.code == 1770002 || response.code == 1770003 || response.code == 91402:
			return Error{"channel_doc_not_found", "飞书返回文档或知识库节点不存在"}
		case response.status == http.StatusForbidden || response.status == http.StatusNotFound:
			return resourcePermissionError()
		case response.status == http.StatusRequestTimeout || response.status == http.StatusGatewayTimeout ||
			errors.As(response.cause, &clientTimeout) || errors.As(response.cause, &serverTimeout):
			return Error{"channel_doc_timeout", "飞书云文档读取超时"}
		}
	}
	return Error{"channel_doc_upstream_error", "飞书云文档接口返回异常"}
}

func resourcePermissionError() error {
	return Error{"channel_doc_resource_denied", "请将所选渠道的机器人添加为文档协作者，或将应用加入知识库成员"}
}
