package assembly

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/plugins/feishu/cloudread"
)

type documentTransport func(*http.Request) (*http.Response, error)

func (f documentTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestDocumentContextAndErrors(t *testing.T) {
	original := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = original })
	http.DefaultTransport = documentTransport(func(req *http.Request) (*http.Response, error) {
		if req.Context().Err() == nil {
			t.Error("lost caller deadline")
		}
		return nil, context.DeadlineExceeded
	})
	ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	target, ok := (feishuDocuments{}).ParseLink("", "docx", "fixture")
	if !ok {
		t.Fatal("rejected valid document link")
	}
	_, err := target.Read(ctx, domain.ChannelInstance{AppID: "fixture-app"}, "dummy")
	checkDocumentError(t, err, "channel_doc_timeout", "飞书云文档读取超时")
	_, err = target.OpenMedia(ctx, domain.ChannelInstance{AppID: "fixture-app"}, "dummy")
	checkDocumentError(t, err, "channel_doc_timeout", "飞书云文档读取超时")
	_, err = target.Write(ctx, domain.ChannelInstance{AppID: "fixture-app"}, "dummy", app.DocumentEdit{Action: "update_text", BlockID: "text", Text: new("edit")}, "", nil)
	checkDocumentError(t, err, "channel_doc_timeout", "飞书云文档写入超时")
	checkDocumentError(t, documentError(errors.New("private diagnostic")), "channel_doc_upstream_error", "飞书云文档接口返回异常")
}

func checkDocumentError(t *testing.T, err error, code, message string) {
	t.Helper()
	var coded interface{ ResultCode() string }
	if !errors.As(err, &coded) || coded.ResultCode() != code || err.Error() != code+": "+message {
		t.Fatalf("error = %v, want %s", err, code)
	}
}

func TestDocumentWriteResultCompatibility(t *testing.T) {
	for _, original := range []cloudread.WriteResult{
		{Blocks: &[]cloudread.BlockSummary{}},
		{Blocks: &[]cloudread.BlockSummary{
			{ID: "block", ParentID: "parent", Type: 2, Index: new(0), Text: "正文"},
			{ID: "image", Type: 27, Media: &cloudread.Media{BlockID: "image", Kind: "image", Name: "image.png", Width: 32, Height: 48}},
		}, Truncated: true, NextCursor: "next"},
		{BlockID: "inner", ContainerID: "outer", Revision: new(5)},
		{BlockIDs: []string{"one", "two"}, Revision: new(6)},
	} {
		want, err := json.Marshal(original)
		if err != nil {
			t.Fatal(err)
		}
		got, err := json.Marshal(writeResult(original))
		if err != nil || string(got) != string(want) {
			t.Fatalf("write result = %s, %v; want %s", got, err, want)
		}
	}
}

func TestDocumentEditCompatibility(t *testing.T) {
	for _, want := range []cloudread.WriteInput{
		{Action: cloudread.ListBlocks, Cursor: "page"},
		{Action: cloudread.InsertMarkdown, ParentID: "parent", Index: new(0), Markdown: new("# Title")},
		{Action: cloudread.UpdateText, BlockID: "text", Text: new("")},
		{Action: cloudread.DeleteBlocks, Start: new(0), End: new(1)},
		{Action: cloudread.UploadFile, ParentID: "parent"},
		{Action: cloudread.UploadImage, Index: new(2)},
	} {
		t.Run(want.Action, func(t *testing.T) {
			raw, err := json.Marshal(want)
			if err != nil {
				t.Fatal(err)
			}
			var edit app.DocumentEdit
			if err := json.Unmarshal(raw, &edit); err != nil {
				t.Fatal(err)
			}
			if got := writeInput(edit); !got.Valid() || !reflect.DeepEqual(got, want) {
				t.Fatalf("edit changed: got %+v, want %+v", got, want)
			}
		})
	}
}

func TestDocumentCancelInFlight(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	original := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = original })
	http.DefaultTransport = documentTransport(func(req *http.Request) (*http.Response, error) {
		if req.URL.Host != "open.feishu.cn" {
			t.Error("document URL overrode the selected instance's API origin")
		}
		cancel()
		if req.Context().Err() != context.Canceled {
			t.Error("transport did not observe caller cancellation")
		}
		return nil, context.Canceled
	})
	target, ok := (feishuDocuments{}).ParseLink("https://team.larksuite.com/docx/doc", "", "")
	if !ok {
		t.Fatal("rejected valid document URL")
	}
	_, err := target.Read(ctx, domain.ChannelInstance{AppID: "fixture-app"}, "dummy")
	if ctx.Err() != context.Canceled {
		t.Fatal("did not reach the mock transport")
	}
	checkDocumentError(t, err, "channel_doc_upstream_error", "飞书云文档接口返回异常")
}
