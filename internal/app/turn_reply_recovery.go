package app

import (
	"context"
	"log"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func (s *Service) finalizeLiveTurnReply(turnID string) domain.ConversationItem {
	ctx, cancel := terminalWriteContext()
	defer cancel()
	item, err := s.store.FinalizePendingTurnReply(ctx, turnID)
	if err != nil {
		log.Printf("finish turn reply %s: %v", turnID, err)
		s.retryTurnReplies([]string{turnID}, 0)
		return domain.ConversationItem{}
	}
	return item
}

// Rebuild chat only. Never replay the executor, an agent_reply event or a
// channel delivery. The live Turn owns its first attempt and publication.
func (s *Service) resumeTurnReplies(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, terminalWriteTimeout)
	defer cancel()
	ids, err := s.store.PendingTurnReplyIDs(ctx)
	if err != nil {
		log.Printf("load pending turn replies: %v", err)
		return
	}
	pending := ids[:0]
	for _, id := range ids {
		s.mu.Lock()
		live := s.cancels[id] != nil
		s.mu.Unlock()
		if !live {
			pending = append(pending, id)
		}
	}
	s.restoreTurnReplies(ctx, pending, 0)
}

func (s *Service) restoreTurnReplies(ctx context.Context, ids []string, attempt int) {
	var failed []string
	for i, id := range ids {
		if ctx.Err() != nil {
			failed = append(failed, ids[i:]...)
			break
		}
		if _, err := s.store.FinalizePendingTurnReply(ctx, id); err != nil {
			log.Printf("restore turn reply %s (attempt %d): %v", id, attempt+1, err)
			failed = append(failed, id)
		}
	}
	s.retryTurnReplies(failed, attempt)
}

// Each pass has one shared timeout. Exhaustion leaves the durable markers
// for the next ResumePending; shutdown never waits for a backoff timer.
func (s *Service) retryTurnReplies(ids []string, attempt int) {
	if len(ids) == 0 {
		return
	}
	delays := [...]time.Duration{250 * time.Millisecond, time.Second, 4 * time.Second}
	if attempt >= len(delays) {
		log.Printf("turn reply retries exhausted: %d pending, first %s; retry on next resume", len(ids), ids[0])
		return
	}
	time.AfterFunc(delays[attempt], func() {
		s.mu.Lock()
		if s.closing {
			s.mu.Unlock()
			return
		}
		s.runWG.Add(1)
		s.mu.Unlock()
		defer s.runWG.Done()
		ctx, cancel := terminalWriteContext()
		defer cancel()
		s.restoreTurnReplies(ctx, ids, attempt+1)
	})
}
