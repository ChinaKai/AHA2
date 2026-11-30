package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/ChinaKai/AHA2/internal/domain"
)

const (
	petTaskDetailResultLimit = 2000
	petTaskTurnsResultLimit  = 3000
	petTaskWakeResultLimit   = 1200
)

// PetTurnResultMeta measures offsets and lengths in Unicode code points of
// the stored result. NextOffset is present when there is more to read.
type PetTurnResultMeta struct {
	Truncated  bool `json:"truncated"`
	TotalChars int  `json:"total_chars"`
	Offset     int  `json:"offset"`
	NextOffset *int `json:"next_offset,omitempty"`
}

type petTurnResultPage struct {
	offset int
	limit  int
}

func parsePetTurnResultPage(rawOffset, rawLimit json.RawMessage, maxLimit int, limitName string) (*petTurnResultPage, error) {
	if len(rawOffset) == 0 && len(rawLimit) == 0 {
		return nil, nil
	}
	page := &petTurnResultPage{limit: maxLimit}
	if len(rawOffset) != 0 {
		var offset *int
		if err := json.Unmarshal(rawOffset, &offset); err != nil || offset == nil || *offset < 0 {
			return nil, fmt.Errorf("offset must be a non-negative integer")
		}
		page.offset = *offset
	}
	if len(rawLimit) != 0 {
		var limit *int
		if err := json.Unmarshal(rawLimit, &limit); err != nil || limit == nil || *limit < 1 || *limit > maxLimit {
			return nil, fmt.Errorf("%s must be an integer between 1 and %d", limitName, maxLimit)
		}
		page.limit = *limit
	}
	return page, nil
}

func (page *petTurnResultPage) read(result string, previewLimit int) (*string, *PetTurnResultMeta) {
	if page == nil {
		text, meta := petTurnResultPreview(result, previewLimit)
		if text == "" {
			return nil, meta
		}
		return &text, meta
	}
	runes := []rune(result)
	meta := &PetTurnResultMeta{TotalChars: len(runes), Offset: page.offset}
	text := ""
	if page.offset < len(runes) {
		end := page.offset + min(page.limit, len(runes)-page.offset)
		text = string(runes[page.offset:end])
		if end < len(runes) {
			meta.Truncated, meta.NextOffset = true, &end
		}
	}
	return &text, meta
}

// petTurnResultPreview preserves the existing trim and ellipsis. Offsets
// refer to the stored text, so the ellipsis never counts toward NextOffset.
// If whitespace was trimmed, start an exact read at zero.
func petTurnResultPreview(result string, limit int) (string, *PetTurnResultMeta) {
	if result == "" {
		return "", nil
	}
	trimmed := strings.TrimSpace(result)
	meta := &PetTurnResultMeta{TotalChars: utf8.RuneCountInString(result)}
	next := 0
	if limit > 0 && utf8.RuneCountInString(trimmed) > limit {
		if trimmed == result {
			next = max(1, limit-1)
		}
		meta.Truncated, meta.NextOffset = true, &next
		return truncateAssistantText(trimmed, limit), meta
	}
	if trimmed != result {
		meta.Truncated, meta.NextOffset = true, &next
	}
	return trimmed, meta
}

func (s *Service) petResultTurn(ctx context.Context, taskID, turnID string) (domain.Turn, error) {
	turn, err := s.store.Turn(ctx, turnID)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && turn.TaskID != taskID) {
		return domain.Turn{}, fmt.Errorf("Turn 不存在")
	}
	return turn, err
}
