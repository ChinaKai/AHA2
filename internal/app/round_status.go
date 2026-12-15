package app

import (
	"context"
	"log"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

// Retry only the Task transition, never the executor or inbox batch. The
// original Round remains the authority for the Turn, error and outcome.
func (s *Service) finishRoundStatus(ctx context.Context, round domain.TaskRound, origin *domain.Turn, interrupt bool, source store.TaskStatusSource) error {
	if origin == nil {
		turns, err := s.store.TurnsForRound(ctx, round.ID)
		if err != nil {
			s.scheduleRoundStatusRetry()
			return err
		}
		main := latestTurnsByAgent(turns)["main"]
		origin = &main
	}
	applied, err := s.store.FinishRoundStatus(ctx, round, *origin, interrupt, source)
	if applied && err == nil {
		s.emit(ctx, round.TaskID, "round", round.ID, "round_"+string(round.Status), map[string]any{"round_id": round.ID, "round_sequence": round.Sequence})
	}
	if err != nil {
		s.scheduleRoundStatusRetry()
	}
	return err
}

func (s *Service) resumeRoundStatuses(ctx context.Context) {
	rounds, err := s.store.PendingRoundStatuses(ctx)
	if err != nil {
		log.Printf("load unfinished round status updates: %v", err)
		s.scheduleRoundStatusRetry()
		return
	}
	for _, round := range rounds {
		if err := s.finishRoundStatus(ctx, round, nil, false, store.TaskStatusSourceDefault); err != nil {
			log.Printf("resume round %s status: %v", round.ID, err)
		}
	}
}

// Coalesce failures into one sweep. Shutdown leaves pending rows for
// ResumePending, after the new process has installed its status listener.
func (s *Service) scheduleRoundStatusRetry() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing || s.roundRetry != nil {
		return
	}
	s.roundRetry = time.AfterFunc(5*time.Second, func() {
		s.mu.Lock()
		s.roundRetry = nil
		if s.closing {
			s.mu.Unlock()
			return
		}
		s.runWG.Add(1)
		s.mu.Unlock()
		defer s.runWG.Done()
		ctx, cancel := terminalWriteContext()
		defer cancel()
		s.resumeRoundStatuses(ctx)
	})
}
