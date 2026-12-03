package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// The scheduler has already claimed the inbox for a queued Turn. Cancel only
// wake-only batches whose worker has yet to take them into preparing. SQLite
// serializes that status transition with the settings transaction.
func cancelQueuedPetWakeForWorkspaceSwitchTx(ctx context.Context, tx *sql.Tx, at time.Time) error {
	stamp := timeString(at)
	var batchID string
	err := tx.QueryRowContext(ctx, `
		UPDATE turns SET status='interrupted',finished_at=?,exit_code=130
		WHERE task_id='task_pet' AND agent_id='main' AND status='queued'
		  AND EXISTS (
			SELECT 1 FROM agent_inbox i WHERE i.batch_id=turns.inbox_batch_id
			  AND i.status='claimed' AND i.source_kind=?
		  )
		  AND NOT EXISTS (
			SELECT 1 FROM agent_inbox i WHERE i.batch_id=turns.inbox_batch_id AND i.source_kind<>?
		  )
		RETURNING inbox_batch_id`, stamp, domain.PetWakeSourceKind, domain.PetWakeSourceKind).Scan(&batchID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE agent_inbox SET status='cancelled',processed_at=?
		WHERE task_id='task_pet' AND batch_id=? AND status='claimed'`, stamp, batchID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE task_agents SET status='interrupted',updated_at=?
		WHERE task_id='task_pet' AND agent_id='main' AND status='queued'`, stamp); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE task_rounds SET status='interrupted',finished_at=?
		WHERE task_id='task_pet' AND status IN ('running','waiting')
		  AND id IN (SELECT round_id FROM agent_inbox WHERE batch_id=?)
		  AND NOT EXISTS (
			SELECT 1 FROM agent_inbox i WHERE i.round_id=task_rounds.id AND i.status IN ('pending','claimed')
		  )
		  AND NOT EXISTS (
			SELECT 1 FROM turns t WHERE t.round_id=task_rounds.id AND t.status IN ('queued','preparing','starting','running','waiting')
		  )`, stamp, batchID); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE tasks SET status='waiting_user',updated_at=?
		WHERE id='task_pet' AND status='active'
		  AND NOT EXISTS (SELECT 1 FROM task_rounds r WHERE r.task_id=tasks.id AND r.status IN ('running','waiting'))`, stamp)
	return err
}
