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

func (feishuDocuments) ValidBlockID(id string) bool {
	return cloudread.ValidBlockID(id)
}

func (d feishuDocument) OpenMedia(ctx context.Context, instance domain.ChannelInstance, secret string) (app.DocumentMedia, error) {
	doc, err := documentReader(instance, secret).OpenMediaDocument(ctx, d.link)
	if err != nil {
		return nil, documentError(err)
	}
	return feishuMedia{doc}, nil
}

type feishuMedia struct{ doc cloudread.MediaDocument }

func (m feishuMedia) ID() string { return m.doc.ID() }

func (m feishuMedia) Items() []app.DocumentMediaBlock {
	items := m.doc.Items()
	blocks := make([]app.DocumentMediaBlock, len(items))
	for i, item := range items {
		blocks[i] = mediaBlock(item)
	}
	return blocks
}

func (m feishuMedia) Download(ctx context.Context, id string, limit int64) (app.DocumentMediaBlock, []byte, string, error) {
	item, data, mime, err := m.doc.Download(ctx, id, limit)
	return mediaBlock(item), data, mime, documentError(err)
}

func mediaBlock(item cloudread.Media) app.DocumentMediaBlock {
	return app.DocumentMediaBlock{
		BlockID: item.BlockID, Kind: item.Kind, Name: item.Name, Width: item.Width, Height: item.Height,
	}
}

func (feishuDocuments) ValidEdit(edit app.DocumentEdit) bool {
	return writeInput(edit).Valid()
}

func writeInput(edit app.DocumentEdit) cloudread.WriteInput {
	return cloudread.WriteInput{
		Action: edit.Action, ParentID: edit.ParentBlockID, BlockID: edit.BlockID,
		Index: edit.Index, Start: edit.StartIndex, End: edit.EndIndex,
		Markdown: edit.Markdown, Text: edit.Text, Cursor: edit.Cursor,
	}
}

func (d feishuDocument) Write(ctx context.Context, instance domain.ChannelInstance, secret string, edit app.DocumentEdit, name string, content []byte) (app.ChannelDocumentWriteResult, error) {
	result, err := documentReader(instance, secret).WriteDocument(ctx, d.link, writeInput(edit), name, content)
	if err != nil {
		return app.ChannelDocumentWriteResult{}, documentError(err)
	}
	return writeResult(result), nil
}

func writeResult(result cloudread.WriteResult) app.ChannelDocumentWriteResult {
	out := app.ChannelDocumentWriteResult{
		Truncated: result.Truncated, NextCursor: result.NextCursor, BlockIDs: result.BlockIDs,
		BlockID: result.BlockID, ContainerID: result.ContainerID, Revision: result.Revision,
	}
	// An empty list is "blocks":[]; mutations omit blocks entirely.
	if result.Blocks != nil {
		blocks := make([]app.DocumentBlock, len(*result.Blocks))
		for i, b := range *result.Blocks {
			blocks[i] = app.DocumentBlock{ID: b.ID, ParentID: b.ParentID, Type: b.Type, Index: b.Index, Text: b.Text}
			if b.Media != nil {
				media := mediaBlock(*b.Media)
				blocks[i].Media = &media
			}
		}
		out.Blocks = &blocks
	}
	return out
}
