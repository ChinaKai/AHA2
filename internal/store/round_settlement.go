package store

import (
	"context"
	"fmt"

	"github.com/ChinaKai/AHA2/internal/domain"
)

const settleRoundSQL = `
	UPDATE task_rounds SET status=?,started_at=?,finished_at=?,
		pending_task_status=CASE WHEN ?1='failed'
			AND NOT EXISTS (SELECT 1 FROM task_rounds newer WHERE newer.task_id=task_rounds.task_id AND newer.sequence>task_rounds.sequence)
			AND EXISTS (SELECT 1 FROM pet_task_watches w WHERE w.task_id=task_rounds.task_id AND w.ignored_at='' AND w.reason<>'ignored')
			THEN 'watched_failure' ELSE 'settle' END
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

// A closed Round is the durable receipt for the Turn. Only its Task
// transition may need replay. Never infer debt from an old terminal Round
// and a currently active Task: the Owner may already have started new work.
func (s *Store) migratePendingRoundStatus(ctx context.Context) error {
	var applied bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=199)`).Scan(&applied); err != nil || applied {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	columns, err := tableColumnsTx(ctx, tx, "task_rounds")
	if err != nil {
		return err
	}
	if !columns["pending_task_status"] {
		if _, err := tx.ExecContext(ctx, `ALTER TABLE task_rounds ADD COLUMN pending_task_status TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `
		CREATE INDEX IF NOT EXISTS idx_round_pending_status ON task_rounds(task_id,sequence) WHERE pending_task_status<>'';
		INSERT INTO schema_migrations(version,applied_at) VALUES(199,strftime('%Y-%m-%dT%H:%M:%fZ','now'));`); err != nil {
		return err
	}
	return tx.Commit()
}

// InterruptRound records the source before cancelling Turns. A retried pet
// interrupt must remain silent, even when resumed by a different caller.
func (s *Store) InterruptRound(ctx context.Context, round domain.TaskRound, from domain.RoundStatus, source TaskStatusSource) error {
	pending := "interrupt"
	if source == TaskStatusSourcePetControl {
		pending = string(source)
	}
	result, err := s.db.ExecContext(ctx, `UPDATE task_rounds SET status='interrupted',finished_at=?,pending_task_status=?
		WHERE id=? AND task_id=? AND status=?`, timeString(round.FinishedAt), pending, round.ID, round.TaskID, from)
	if err != nil {
		return err
	}
	if n, _ := result.RowsAffected(); n != 1 {
		return fmt.Errorf("round status changed concurrently")
	}
	return nil
}

func (s *Store) PendingRoundStatuses(ctx context.Context) ([]domain.TaskRound, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+roundColumns+` FROM task_rounds WHERE pending_task_status<>'' ORDER BY task_id,sequence`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var rounds []domain.TaskRound
	for rows.Next() {
		r, err := scanRound(rows)
		if err != nil {
			return nil, err
		}
		rounds = append(rounds, r)
	}
	return rounds, rows.Err()
}

// FinishRoundStatus consumes the receipt, changes the Task and records the
// watch marker and event in one transaction. Only the winner calls the
// listener, after releasing the writer and the observation sequence lock.
func (s *Store) FinishRoundStatus(ctx context.Context, round domain.TaskRound, main domain.Turn, repairInterrupt bool, source TaskStatusSource) (bool, error) {
	if !round.Status.Terminal() || main.ID != "" && (main.RoundID != round.ID || main.TaskID != round.TaskID || main.AgentID != "main") {
		return false, fmt.Errorf("round status update does not match its Main Turn")
	}
	s.statusMu.RLock()
	listener := s.statusListener
	s.statusMu.RUnlock()
	var change TaskStatusChange
	s.petWorkSeq.mu.Lock()
	applied, err := s.finishRoundStatus(ctx, round, main, repairInterrupt, source, listener != nil, &change)
	s.petWorkSeq.mu.Unlock()
	if err == nil && listener != nil && change.TaskID != "" {
		listener(context.WithoutCancel(ctx), change)
	}
	return applied, err
}

func (s *Store) finishRoundStatus(ctx context.Context, round domain.TaskRound, main domain.Turn, repairInterrupt bool, source TaskStatusSource, notify bool, change *TaskStatusChange) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var pending string
	var latest bool
	var from domain.TaskStatus
	if err := tx.QueryRowContext(ctx, `SELECT r.pending_task_status,t.status,
		r.id=(SELECT id FROM task_rounds WHERE task_id=t.id ORDER BY sequence DESC LIMIT 1)
		FROM task_rounds r JOIN tasks t ON t.id=r.task_id WHERE r.id=? AND t.id=? AND r.status=?`, round.ID, round.TaskID, round.Status).Scan(&pending, &from, &latest); err != nil {
		return false, err
	}
	if pending == "" {
		// Keep the legacy idempotent interrupt path for an interrupted Round
		// closed before this migration. Never repair a newer or failed Round.
		if !repairInterrupt || !latest || round.Status != domain.RoundInterrupted || from != domain.TaskActive {
			return false, nil
		}
	} else {
		source = TaskStatusSourceDefault
		if pending == string(TaskStatusSourcePetControl) {
			source = TaskStatusSourcePetControl
		}
		cleared, err := tx.ExecContext(ctx, `UPDATE task_rounds SET pending_task_status='' WHERE id=?`, round.ID)
		if err != nil {
			return false, err
		}
		if n, _ := cleared.RowsAffected(); n != 1 {
			return false, fmt.Errorf("could not clear pending round status")
		}
	}
	to := domain.TaskWaitingUser
	at := timeString(round.FinishedAt)
	completed := ""
	if round.Status == domain.RoundFailed {
		to, completed = domain.TaskFailed, at
	}
	if !latest || from.Terminal() || from == to {
		// If a newer Round won the race with a failed commit, the original
		// failure is still news, but cannot change or confirm the new Task.
		if pending == "watched_failure" && notify && round.TaskID != domain.PetTaskID {
			task, err := scanTask(tx.QueryRowContext(ctx, `SELECT `+taskColumns+` FROM tasks WHERE id=?`, round.TaskID))
			if err != nil {
				return false, err
			}
			task.Status = to
			*change = TaskStatusChange{TaskID: task.ID, To: to, At: round.FinishedAt, PetEvent: &PetTaskEvent{Task: task, Turn: main}}
		}
		return pending != "", tx.Commit()
	}
	if err := domain.ValidateTaskTransition(from, to); err != nil {
		return false, err
	}
	result, err := tx.ExecContext(ctx, `UPDATE tasks SET status=?,updated_at=?,completed_at=? WHERE id=? AND status=?`, to, at, completed, round.TaskID, from)
	if err != nil {
		return false, err
	}
	if n, _ := result.RowsAffected(); n != 1 {
		return false, fmt.Errorf("round task status was not updated")
	}
	*change = TaskStatusChange{TaskID: round.TaskID, From: from, To: to, At: round.FinishedAt, Source: source}
	if notify && change.mayNotifyPet() {
		if err := s.recordWatchedStatusTx(ctx, tx, change, &main); err != nil {
			return false, err
		}
	}
	return pending != "", tx.Commit()
}
