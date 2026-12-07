package cloudread

import (
	"context"
	"strings"
	"time"

	larkcore "github.com/larksuite/oapi-sdk-go/v3/core"
	larkdocx "github.com/larksuite/oapi-sdk-go/v3/service/docx/v1"
)

const (
	writeBlockPageSize = 100
	writeBlockMaxPages = 5
	maxParentLookups   = 5
	maxBlockSummary    = 240
)

type BlockSummary struct {
	ID       string `json:"block_id"`
	ParentID string `json:"parent_id"`
	Type     int    `json:"block_type"`
	Index    *int   `json:"index,omitempty"`
	Text     string `json:"text,omitempty"`
	Media    *Media `json:"media,omitempty"`
}

func (d writeDocument) listBlockSummaries(ctx context.Context, cursor string) (WriteResult, error) {
	summaries := make([]BlockSummary, 0, writeBlockPageSize)
	type position struct {
		parent string
		index  int
	}
	positions := make(map[string]position)
	seenCursors := map[string]bool{cursor: true}
	seenBlocks := make(map[string]bool)
	var nextCursor string
	remaining := MaxRunes
	for page := range writeBlockMaxPages {
		data, err := d.readBlockPage(ctx, d.id, cursor, writeBlockPageSize, d.options)
		if err != nil {
			return WriteResult{}, err
		}
		for _, block := range data.Items {
			if block == nil || block.BlockType == nil || !ValidBlockID(larkcore.StringValue(block.BlockId)) {
				return WriteResult{}, errWriteData
			}
			id := *block.BlockId
			if seenBlocks[id] {
				return WriteResult{}, errWriteData
			}
			seenBlocks[id] = true
			for i, child := range block.Children {
				if other, exists := positions[child]; exists && other != (position{id, i}) {
					return WriteResult{}, errWriteData
				}
				positions[child] = position{id, i}
			}
			summary := BlockSummary{ID: id, ParentID: larkcore.StringValue(block.ParentId), Type: *block.BlockType}
			summary.Text = blockText(block, min(maxBlockSummary, remaining))
			for range summary.Text {
				remaining--
			}
			if media, ok := parseMediaBlock(block); ok {
				summary.Media = &media.Media
			}
			summaries = append(summaries, summary)
		}
		if data.HasMore == nil || !*data.HasMore {
			break
		}
		cursor = larkcore.StringValue(data.PageToken)
		if cursor == "" || len(cursor) > 4096 || seenCursors[cursor] {
			return WriteResult{}, errWriteData
		}
		seenCursors[cursor] = true
		if page == writeBlockMaxPages-1 {
			nextCursor = cursor
			break
		}
		// Feishu limits this endpoint to five requests per second per app.
		select {
		case <-ctx.Done():
			return WriteResult{}, ctx.Err()
		case <-time.After(210 * time.Millisecond):
		}
	}
	parentLookups := 0
	for i := range summaries {
		block := &summaries[i]
		parent := block.ParentID
		// A parent can be on an earlier page. Get its child order when it
		// was outside the current window, with a separate lookup budget.
		if ValidBlockID(parent) && !seenBlocks[parent] && parentLookups < maxParentLookups {
			parentLookups++
			seenBlocks[parent] = true
			parentBlock, err := d.getBlock(ctx, parent, -1)
			if err != nil {
				return WriteResult{}, err
			}
			for index, child := range parentBlock.Children {
				positions[child] = position{parent, index}
			}
		}
		if pos, exists := positions[block.ID]; exists && pos.parent == parent {
			block.Index = &pos.index
		}
	}
	return WriteResult{Blocks: &summaries, Truncated: nextCursor != "", NextCursor: nextCursor}, nil
}

func blockText(block *larkdocx.Block, limit int) string {
	var summary strings.Builder
	appendText := func(value *string) {
		if value == nil {
			return
		}
		for _, r := range *value {
			if limit == 0 {
				break
			}
			summary.WriteRune(r)
			limit--
		}
	}
	for _, text := range []*larkdocx.Text{
		block.Page, block.Text, block.Heading1, block.Heading2, block.Heading3, block.Heading4,
		block.Heading5, block.Heading6, block.Heading7, block.Heading8, block.Heading9,
		block.Bullet, block.Ordered, block.Code, block.Quote, block.Todo, block.Equation,
	} {
		if text == nil {
			continue
		}
		for _, element := range text.Elements {
			if element == nil || limit == 0 {
				continue
			}
			switch {
			case element.TextRun != nil:
				appendText(element.TextRun.Content)
			case element.Equation != nil:
				appendText(element.Equation.Content)
			case element.MentionDoc != nil:
				appendText(element.MentionDoc.Title)
			}
		}
	}
	return summary.String()
}
