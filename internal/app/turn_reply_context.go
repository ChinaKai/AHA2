package app

import (
	"context"
	"log"
	"strings"
	"unicode/utf8"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func imageFollowupAnchor(turn, previous domain.Turn, inbox []domain.AgentInboxItem, language string) string {
	if turn.TaskID == petTaskID || turn.AgentID != "main" || len(inbox) == 0 ||
		previous.Status != domain.TurnSucceeded || strings.TrimSpace(previous.Result) == "" {
		return ""
	}
	for _, item := range inbox {
		if item.SourceKind != "owner_message" || item.Payload["attachments"] == nil ||
			utf8.RuneCountInString(strings.TrimSpace(item.Content)) > 12 {
			return ""
		}
	}
	result := truncateAssistantText(previous.Result, 480)
	if language == domain.LanguageEnglish {
		return "\n\nImmediately preceding Turn result (context): " + result +
			"\nCheck this result against the attachments. If they conflict with the stored current goal, confirm the intended follow-up before acting."
	}
	return "\n\n紧邻上一轮结果锚点（供核对）：" + result +
		"\n请结合附件核对上一轮结果。若与保存的当前目标冲突，先确认这次要接着处理什么。"
}

func (s *Service) channelOnlyFinalMessage(ctx context.Context, turn domain.Turn, language string) string {
	if turn.AgentID != "main" {
		return ""
	}
	replied, ended, err := s.store.ExplicitChannelTurnOutcome(ctx, turn.TaskID, turn.ID)
	if err != nil {
		log.Printf("read channel closeout for Turn %s: %v", turn.ID, err)
		return ""
	}
	if replied {
		if language == domain.LanguageEnglish {
			return "This turn submitted its reply through the channel tool."
		}
		return "本轮已通过渠道工具提交回复。"
	}
	if ended {
		if language == domain.LanguageEnglish {
			return "This turn closed the channel messages without sending a reply."
		}
		return "本轮已在渠道结案，保持静默。"
	}
	return ""
}
