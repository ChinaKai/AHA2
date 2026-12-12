package store

import (
	"context"

	"github.com/ChinaKai/AHA2/internal/domain"
)

const settleRoundSQL = `
	UPDATE task_rounds SET status=?,started_at=?,finished_at=?
	WHERE id=? AND task_id=? AND status=? AND (
		SELECT sequence FROM turns WHERE round_id=task_rounds.id ORDER BY sequence DESC LIMIT 1
	)=? AND NOT EXISTS (
		SELECT 1 FROM agent_inbox WHERE task_id=task_rounds.task_id AND status='pending'
	) AND NOT EXISTS (
		SELECT 1 FROM collaboration_batches WHERE round_id=task_rounds.id AND status<>'consumed'
	)`

// SettleRound commits the outcome from a terminal Turn snapshot only while
// that snapshot still describes the Round. Enqueue and claim transactions
// otherwise can add work after the caller decides the Round is finished.
func (s *Store) SettleRound(ctx context.Context, round domain.TaskRound, from domain.RoundStatus, lastSequence int) (bool, error) {
	result, err := s.db.ExecContext(ctx, settleRoundSQL,
		round.Status, timeString(round.StartedAt), timeString(round.FinishedAt),
		round.ID, round.TaskID, from, lastSequence)
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	return count == 1, err
}
