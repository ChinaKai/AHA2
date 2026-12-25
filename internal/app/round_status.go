package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"maps"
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
	s.petWorkStage("round-before-write")
	s.mu.Lock()
	if s.closing {
		s.mu.Unlock()
		return context.Canceled
	}
	s.runWG.Add(1)
	s.mu.Unlock()
	defer s.runWG.Done()
	event, projection := s.taskEvent(round.TaskID, "round", round.ID, "round_"+string(round.Status), map[string]any{"round_id": round.ID, "round_sequence": round.Sequence})
	applied, err := s.store.FinishRoundStatusWithChannel(ctx, round, *origin, interrupt, source, projection)
	if applied && err == nil {
		s.publishCommittedEvent(ctx, event, projection)
	}
	if err != nil {
		s.scheduleRoundStatusRetry()
	}
	return err
}

// ErrRoundClosePending means no input was committed. A leased channel
// receipt can be retried without creating a duplicate message.
var ErrRoundClosePending = errors.New("preceding round not closed")

// A persisted terminal Turn can still belong to this process: its
// callback may be creating a retry or routing a result. Both recovery
// scans and input admission defer to that callback.
func (s *Service) roundHasLocalTurn(turns []domain.Turn) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, turn := range turns {
		if s.cancels[turn.ID] != nil {
			return true
		}
	}
	return false
}

// A failed first close leaves a running row that must not be reused as
// if its Main Turn were still executing. Retry only known failed closes.
// The original sweep remains responsible for finishing the status receipt,
// even if enqueue subsequently fails. Ordinary live input still joins its
// open Round. Startup reconstructs the same set from persisted Turns.
func (s *Service) admitRoundInput(ctx context.Context, taskID string, enqueue func() error) error {
	wait := time.Now()
	s.settleMu.Lock()
	store.RecordReadTime(ctx, "admission_wait", wait)
	defer store.RecordReadTime(ctx, "admission_hold", time.Now())
	defer s.settleMu.Unlock()
	// Channels can accept input while ResumePending is still starting.
	// Consult the same durable eligibility rule for this Task until the
	// scan has either closed each Round or registered its retry.
	if !s.roundRecoveryDone {
		round, err := s.store.TaskRoundReadyToClose(ctx, taskID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: %w", ErrRoundClosePending, err)
		}
		if err == nil {
			turns, err := s.store.TurnsForRound(ctx, round.ID)
			if err != nil {
				return fmt.Errorf("%w: %w", ErrRoundClosePending, err)
			}
			if !s.roundHasLocalTurn(turns) {
				s.retryRoundClose(taskID, round.ID)
			}
		}
	}
	s.mu.Lock()
	var failed []string
	for id, task := range s.roundCloses {
		if task == taskID {
			failed = append(failed, id)
		}
	}
	s.mu.Unlock()
	for _, id := range failed {
		if _, _, err := s.closeRoundLocked(ctx, taskID, id, false); err != nil {
			return fmt.Errorf("%w (%s): %w", ErrRoundClosePending, id, err)
		}
	}
	return enqueue()
}

// Only retry known failed closes online. Scanning all idle Rounds could
// race an automatic Turn retry or a collaboration result still being routed.
func (s *Service) retryRoundClose(taskID, roundID string) {
	s.mu.Lock()
	if s.roundCloses == nil {
		s.roundCloses = make(map[string]string)
	}
	s.roundCloses[roundID] = taskID
	s.mu.Unlock()
	s.scheduleRoundStatusRetry()
}

func (s *Service) resumeRoundStatuses(ctx context.Context) {
	s.mu.Lock()
	closes := maps.Clone(s.roundCloses)
	billingRound := s.billingRetryRound
	s.billingRetryRound = ""
	s.mu.Unlock()
	if billingRound != "" {
		s.resumeBillingReturn(ctx, billingRound)
	}
	for id, taskID := range closes {
		s.settleRound(ctx, taskID, id)
	}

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
