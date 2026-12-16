package httpapi

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/ChinaKai/AHA2/internal/app"
)

// Exercise the same service constructor as runControlPlane with a ready
// instance. Only the HTTP origin is replaced, downstream of the real client.
func TestChannelDocumentProductionRead(t *testing.T) {
	f := newDocumentMediaMCPFixture(t)
	content := strings.Repeat("甲", 30000)
	mockDocumentMediaOrigin(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/open-apis/wiki/v2/spaces/get_node":
			fmt.Fprint(w, `{"code":0,"data":{"node":{"obj_type":"docx","obj_token":"doc","title":"标题"}}}`)
		case "/open-apis/docx/v1/documents/doc/raw_content":
			fmt.Fprintf(w, `{"code":0,"data":{"content":"%s乙"}}`, content)
		case "/open-apis/docx/v1/documents/denied/raw_content":
			fmt.Fprint(w, `{"code":99991672,"msg":"private diagnostic"}`)
		default:
			t.Error("unexpected document request")
			w.WriteHeader(http.StatusNotFound)
		}
	})
	read := func(args map[string]string) coreMCPToolCall {
		return coreMCPCallTool(t, f.channelURL, f.token, app.ChannelDocumentToolName, args)
	}
	got := read(map[string]string{"url": "https://example.feishu.cn/wiki/page"})
	want := `{"doc_type":"docx","title":"标题","text":"` + content + `","char_count":30000,"truncated":true}`
	if got.IsError || got.Text != want {
		t.Fatalf("wiki result mismatch, error=%v bytes=%d", got.IsError, len(got.Text))
	}
	got = read(map[string]string{"kind": "docx", "token": "denied"})
	if !got.IsError || got.Text != "channel_doc_scope_denied: 请为所选渠道实例扫码授权 cloud_docs_read" {
		t.Fatalf("unexpected read error: %q", got.Text)
	}
	audits, err := f.database.BrowserAuditEvents(f.ctx, app.ChannelDocumentToolName, 2)
	if err != nil || len(audits) != 2 || audits[0].Data["result_code"] != "channel_doc_scope_denied" ||
		audits[0].Data["channel_instance_id"] != f.instance.ID || audits[1].Data["result_code"] != "ok" {
		t.Fatalf("unexpected read audits: %+v, %v", audits, err)
	}
}

// Even with a ready channel and valid fixture credentials an unconfigured
// service cannot fall back to the SDK or to a different instance.
func TestChannelDocumentUnconfigured(t *testing.T) {
	f := newDocumentMCPFixture(t, app.NewService)
	mockDocumentMediaOrigin(t, func(w http.ResponseWriter, _ *http.Request) {
		t.Error("unconfigured service contacted the provider")
		w.WriteHeader(http.StatusForbidden)
	})
	for tool, args := range map[string]map[string]string{
		app.ChannelDocumentToolName:      {"kind": "docx", "token": "doc"},
		app.ChannelDocumentMediaToolName: {"kind": "docx", "token": "doc"},
	} {
		args["channel_instance_id"] = f.instance.ID
		got := coreMCPCallTool(t, f.channelURL, f.token, tool, args)
		const want = "channel_doc_instance_unavailable: 没有可用的渠道实例，请检查实例状态和应用凭据"
		if !got.IsError || got.Text != want {
			t.Fatalf("%s without provider: %q", tool, got.Text)
		}
		audits, err := f.database.BrowserAuditEvents(f.ctx, tool, 1)
		if err != nil || len(audits) != 1 || audits[0].Data["channel_instance_id"] != f.instance.ID ||
			audits[0].Data["result_code"] != "channel_doc_instance_unavailable" {
			t.Fatalf("unexpected %s audit: %+v, %v", tool, audits, err)
		}
	}
}

func TestChannelDocumentMediaBlockMapping(t *testing.T) {
	f := newDocumentMediaMCPFixture(t)
	mockDocumentMediaOrigin(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/open-apis/docx/v1/documents/doc/blocks":
			fmt.Fprint(w, `{"code":0,"data":{"items":[{"block_type":27,"block_id":"pic","image":{"token":"asset","width":10,"height":20}}]}}`)
		case "/open-apis/drive/v1/medias/asset/download":
			fmt.Fprint(w, `{"code":99991672}`)
		default:
			t.Error("unexpected request outside the listed blocks")
			w.WriteHeader(http.StatusNotFound)
		}
	})
	args := map[string]any{"kind": "docx", "token": "doc"}
	list := f.call(t, args)
	if list.IsError || list.Text != `{"items":[{"block_id":"pic","kind":"image","name":"image-pic","width":10,"height":20}]}` {
		t.Fatalf("media fields: %q", list.Text)
	}
	args["block_ids"] = []string{"missing", "pic"}
	items := f.read(t, args).Items
	if len(items) != 2 || items[0].BlockID != "missing" || items[0].Error != "channel_doc_media_not_found: 该文档中没有此媒体块" ||
		items[1].BlockID != "pic" || items[1].ErrorCode != "channel_doc_scope_denied" ||
		items[1].Error != "channel_doc_scope_denied: 请为所选渠道实例授权 docs:document.media:download" {
		t.Fatalf("media failures: %+v", items)
	}
	audits, err := f.database.BrowserAuditEvents(f.ctx, app.ChannelDocumentMediaToolName, 1)
	if err != nil || len(audits) != 1 || audits[0].Data["result_code"] != "channel_doc_media_failed" {
		t.Fatalf("unexpected media audit: %+v, %v", audits, err)
	}
}
