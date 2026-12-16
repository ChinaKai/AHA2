package app

import (
	"context"
	"log"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

func (s *Service) finalizeLiveTurnReply(turnID string, projection *store.ChannelProjection) domain.ConversationItem {
	ctx, cancel := terminalWriteContext()
	defer cancel()
	item, err := s.store.FinalizeLiveTurnReply(ctx, turnID, projection)
	if err != nil {
		log.Printf("finish turn reply %s: %v", turnID, err)
		s.retryPendingWrites([]string{turnID}, 0, "turn reply", s.restoreTurnReply)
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
	s.restorePendingWrites(ctx, pending, 0, "turn reply", s.restoreTurnReply)
}

func (s *Service) restoreTurnReply(ctx context.Context, id string) error {
	_, err := s.store.FinalizePendingTurnReply(ctx, id)
	return err
}

func (s *Service) restorePendingWrites(ctx context.Context, ids []string, attempt int, kind string, restore func(context.Context, string) error) {
	var failed []string
	for i, id := range ids {
		if ctx.Err() != nil {
			failed = append(failed, ids[i:]...)
			break
		}
		if err := restore(ctx, id); err != nil {
			log.Printf("restore %s %s (attempt %d): %v", kind, id, attempt+1, err)
			failed = append(failed, id)
		}
	}
	s.retryPendingWrites(failed, attempt, kind, restore)
}

// Each pass has one shared timeout. Exhaustion leaves the durable markers
// for the next ResumePending; shutdown never waits for a backoff timer.
func (s *Service) retryPendingWrites(ids []string, attempt int, kind string, restore func(context.Context, string) error) {
	if len(ids) == 0 {
		return
	}
	delays := [...]time.Duration{250 * time.Millisecond, time.Second, 4 * time.Second}
	if attempt >= len(delays) {
		log.Printf("%s retries exhausted: %d pending, first %s; retry on next resume", kind, len(ids), ids[0])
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
		s.restorePendingWrites(ctx, ids, attempt+1, kind, restore)
	})
}
