package app

import (
	"context"
	"database/sql"
	"errors"
	"log"

	"github.com/ChinaKai/AHA2/internal/backend"
	"github.com/ChinaKai/AHA2/internal/domain"
)

func (s *Service) claudeBillingPausesWake(ctx context.Context, taskID, agentID string, current domain.RuntimeConfigSnapshot) (bool, error) {
	if current.Backend != "claude" {
		return false, nil
	}
	turn, err := s.store.LatestBackendTurnResult(ctx, taskID, agentID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil || turn.Status != domain.TurnFailed {
		return false, err
	}
	if turn.WaitingReason != waitingReasonClaudeBilling && !backend.IsClaudeBillingFailure(turn.Error) {
		return false, nil
	}
	failed := current
	if turn.RuntimeConfigSnapshotID != current.ID {
		failed, err = s.store.RuntimeSnapshot(ctx, turn.RuntimeConfigSnapshotID)
		if err != nil {
			return false, err
		}
	}
	if current.Backend != failed.Backend || current.ModelID != failed.ModelID || current.WireModel != failed.WireModel ||
		current.EnvGroupID != failed.EnvGroupID || current.EnvGroupRevision != failed.EnvGroupRevision ||
		current.AccountMode != failed.AccountMode || current.ClaudeAccountID != failed.ClaudeAccountID {
		return false, nil
	}
	ownerMessage, err := s.store.ExplicitOwnerMessageAfter(ctx, taskID, agentID, turn.FinishedAt)
	if err != nil || ownerMessage {
		return false, err
	}
	sessions, err := s.store.ListBackendSessionsForAgent(ctx, taskID, agentID)
	if err != nil {
		return false, err
	}
	for _, session := range sessions {
		if session.ID == turn.BackendSessionID {
			return session.Status == "active", nil
		}
	}
	// The first failure can occur before the CLI creates a provider session.
	return true, nil
}

func (s *Service) dropBillingPausedWakes(ctx context.Context, items []domain.AgentInboxItem, agent domain.TaskAgent) ([]domain.AgentInboxItem, error) {
	for _, item := range items {
		if item.SourceKind != domain.PetWakeSourceKind {
			continue
		}
		snapshot, err := s.store.RuntimeSnapshot(ctx, agent.RuntimeConfigSnapshotID)
		if err != nil {
			return nil, err
		}
		paused, err := s.claudeBillingPausesWake(ctx, agent.TaskID, agent.AgentID, snapshot)
		if err != nil || !paused {
			return items, err
		}
		s.petWorkStage("billing-return")
		if err := s.store.CancelPendingPetWakes(ctx, agent.TaskID, agent.AgentID, s.now().UTC()); err != nil {
			return nil, err
		}
		// A reset may have committed after the pause check but before
		// the returned receipt was visible to the recovery signal.
		s.retryPetNotesAfterRecovery(ctx, agent.TaskID, agent.AgentID)
		log.Printf("skipped queued pet wakes for %s/%s: Claude billing is paused", agent.TaskID, agent.AgentID)
		kept := items[:0]
		for _, pending := range items {
			if pending.SourceKind != domain.PetWakeSourceKind {
				kept = append(kept, pending)
			}
		}
		return kept, nil
	}
	return items, nil
}

// A billing pause leaves status deliveries in their durable notify phase.
// Explicit recovery signals re-arm the shared sweep. It rechecks billing
// at delivery and claims the receipt atomically with the inbox insert.
// Nothing needs to poll or invoke a model while the account stays paused.
func (s *Service) retryPetNotesAfterRecovery(ctx context.Context, taskID, agentID string) {
	if taskID != petTaskID || agentID != "main" {
		return
	}
	// Check the durable receipt first, then the current runtime. Whichever
	// side committed last (return or recovery) can see the other one.
	if ready, err := s.roundNotesReady(ctx, taskID, agentID); err != nil || ready {
		s.scheduleRoundStatusRetry()
	}
}

func (s *Service) roundNotesReady(ctx context.Context, taskID, agentID string) (bool, error) {
	pending, err := s.store.HasPendingRoundNotes(ctx)
	if err != nil || !pending {
		return false, err
	}
	agent, err := s.store.TaskAgent(ctx, taskID, agentID)
	if err != nil {
		return false, err
	}
	snapshot, err := s.store.RuntimeSnapshot(ctx, agent.RuntimeConfigSnapshotID)
	if err != nil {
		return false, err
	}
	paused, err := s.claudeBillingPausesWake(ctx, taskID, agentID, snapshot)
	return !paused, err
}
