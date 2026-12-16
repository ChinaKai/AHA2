package assembly

import (
	"context"
	"errors"
	"strings"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/plugins/feishu/cloudread"
)

type feishuDocuments struct{}
type feishuDocument struct{ link cloudread.Link }

func (feishuDocuments) ParseLink(url, kind, token string) (app.DocumentTarget, bool) {
	link, ok := cloudread.ParseLink(url, kind, token)
	if !ok {
		return nil, false
	}
	return feishuDocument{link}, true
}

func documentReader(instance domain.ChannelInstance, secret string) cloudread.Reader {
	brand, _ := instance.Config["tenant_brand"].(string)
	return cloudread.NewReader(instance.AppID, secret, strings.ToLower(strings.TrimSpace(brand)))
}

func (d feishuDocument) Read(ctx context.Context, instance domain.ChannelInstance, secret string) (app.ChannelDocument, error) {
	doc, err := documentReader(instance, secret).ReadDocument(ctx, d.link)
	return app.ChannelDocument{
		Type: doc.Type, Title: doc.Title, Text: doc.Text, Characters: doc.Characters, Truncated: doc.Truncated,
	}, documentError(err)
}

// Only cloudread's public errors may cross the adapter. Never forward raw
// transport responses or SDK diagnostics to a tool or the audit log.
func documentError(err error) error {
	if err == nil {
		return nil
	}
	var safe cloudread.Error
	if errors.As(err, &safe) {
		return app.NewChannelDocumentError(safe.ResultCode(), safe.Message())
	}
	return app.NewChannelDocumentError("channel_doc_upstream_error", "飞书云文档接口返回异常")
}
