package assembly

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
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
	_, err := target.Read(ctx, domain.ChannelInstance{}, "")
	checkDocumentError(t, err, "channel_doc_timeout", "飞书云文档读取超时")
	_, err = target.OpenMedia(ctx, domain.ChannelInstance{}, "")
	checkDocumentError(t, err, "channel_doc_timeout", "飞书云文档读取超时")
	checkDocumentError(t, documentError(errors.New("private diagnostic")), "channel_doc_upstream_error", "飞书云文档接口返回异常")
}

func checkDocumentError(t *testing.T, err error, code, message string) {
	t.Helper()
	var coded interface{ ResultCode() string }
	if !errors.As(err, &coded) || coded.ResultCode() != code || err.Error() != code+": "+message {
		t.Fatalf("error = %v, want %s", err, code)
	}
}
