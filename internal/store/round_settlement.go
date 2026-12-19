package store

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"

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

// Startup recovery and admission must agree even before the first scan.
const readyToCloseSQL = `SELECT ` + roundColumns + ` FROM task_rounds r
		WHERE status IN ('running','waiting')
		AND EXISTS(SELECT 1 FROM turns WHERE round_id=r.id)
		AND NOT EXISTS(SELECT 1 FROM turns WHERE round_id=r.id AND status IN ('queued','preparing','starting','running','waiting'))
		AND NOT EXISTS(SELECT 1 FROM agent_inbox WHERE task_id=r.task_id AND status='pending')
		AND NOT EXISTS(SELECT 1 FROM collaboration_batches WHERE round_id=r.id AND status<>'consumed')`

func (s *Store) RoundsReadyToClose(ctx context.Context) ([]domain.TaskRound, error) {
	return s.roundStatusRows(ctx, readyToCloseSQL+" ORDER BY task_id,sequence")
}

func (s *Store) TaskRoundReadyToClose(ctx context.Context, taskID string) (domain.TaskRound, error) {
	return scanRound(s.db.QueryRowContext(ctx, readyToCloseSQL+" AND r.task_id=?", taskID))
}

func (s *Store) PendingRoundStatuses(ctx context.Context) ([]domain.TaskRound, error) {
	return s.roundStatusRows(ctx, `SELECT `+roundColumns+` FROM task_rounds WHERE pending_task_status<>'' ORDER BY task_id,sequence`)
}

func (s *Store) roundStatusRows(ctx context.Context, query string) ([]domain.TaskRound, error) {
	rows, err := s.db.QueryContext(ctx, query)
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

// FinishRoundStatus changes the Task, records the watched event and moves
// the receipt to notification delivery in one transaction. The listener is
// called outside both locks. Replaying delivery never rewrites the Task.
func (s *Store) FinishRoundStatus(ctx context.Context, round domain.TaskRound, main domain.Turn, repairInterrupt bool, source TaskStatusSource) (bool, error) {
	return s.FinishRoundStatusWithChannel(ctx, round, main, repairInterrupt, source, nil)
}

func (s *Store) FinishRoundStatusWithChannel(ctx context.Context, round domain.TaskRound, main domain.Turn, repairInterrupt bool, source TaskStatusSource, projection *ChannelProjection) (bool, error) {
	if !round.Status.Terminal() || main.ID != "" && (main.RoundID != round.ID || main.TaskID != round.TaskID || main.AgentID != "main") {
		return false, fmt.Errorf("round status update does not match its Main Turn")
	}
	s.statusMu.RLock()
	listener := s.statusListener
	s.statusMu.RUnlock()
	var change TaskStatusChange
	s.petWorkSeq.mu.Lock()
	applied, err := s.finishRoundStatus(ctx, round, main, repairInterrupt, source, listener != nil, &change, projection)
	s.petWorkSeq.mu.Unlock()
	if err == nil && change.From != "" && change.To.Terminal() {
		s.releaseResources(ctx, change.TaskID, nil)
	}
	if err == nil && listener != nil && change.TaskID != "" {
		listener(context.WithoutCancel(ctx), change)
	}
	return applied, err
}

func (s *Store) finishRoundStatus(ctx context.Context, round domain.TaskRound, main domain.Turn, repairInterrupt bool, source TaskStatusSource, notify bool, change *TaskStatusChange, projection *ChannelProjection) (bool, error) {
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
	// InterruptRound accepts cancellation immediately. The Turn's own
	// terminal callback (or recovery) supplies the final notification.
	if round.Status == domain.RoundInterrupted && main.ID != "" && !main.Status.Terminal() {
		return false, nil
	}
	to := domain.TaskWaitingUser
	at := timeString(round.FinishedAt)
	completed := ""
	if round.Status == domain.RoundFailed {
		to, completed = domain.TaskFailed, at
	}
	if value, ok := strings.CutPrefix(pending, roundNotifyPrefix); ok {
		// Delivery may have stopped after commit but before the inbox write.
		// Read the original Round's Main Turn, never the latest of another Round.
		if !notify {
			return false, nil
		}
		seq, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			return false, err
		}
		if err := roundNoteTx(ctx, tx, round, main, to, seq, change); err != nil {
			return false, err
		}
		return false, tx.Commit()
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
	// Only the current, still active execution owns the Task. An Owner
	// completion and reopen can supersede it without creating a new Round.
	if !latest || from != domain.TaskActive {
		// If a newer Round won the race with a failed commit, the original
		// failure is still news, but cannot change or confirm the new Task.
		if pending == "watched_failure" && notify && round.TaskID != domain.PetTaskID {
			if err := roundNoteTx(ctx, tx, round, main, to, 0, change); err != nil {
				return false, err
			}
		}
	} else {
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
	}
	if event := change.PetEvent; event != nil {
		event.StatusRoundID = round.ID
		saved, err := tx.ExecContext(ctx, `UPDATE task_rounds SET pending_task_status=? WHERE id=?`, roundNotifyKey(event.Seq), round.ID)
		if err != nil {
			return false, err
		}
		if n, _ := saved.RowsAffected(); n != 1 {
			return false, fmt.Errorf("could not record pending round notification")
		}
	}
	if pending != "" {
		if err := stageChannelTx(ctx, tx, round.TaskID, projection); err != nil {
			return false, err
		}
	}
	return pending != "", tx.Commit()
}

// v199 uses an empty string for completed work. A positive sequence
// identifies the watched event. Zero means report the old failure only.
const roundNotifyPrefix = "notify:"

func roundNotifyKey(seq int64) string { return roundNotifyPrefix + strconv.FormatInt(seq, 10) }

func roundNoteTx(ctx context.Context, tx *sql.Tx, round domain.TaskRound, main domain.Turn, to domain.TaskStatus, seq int64, change *TaskStatusChange) error {
	task, err := scanTask(tx.QueryRowContext(ctx, `SELECT `+taskColumns+` FROM tasks WHERE id=?`, round.TaskID))
	if err != nil {
		return err
	}
	task.Status, task.UpdatedAt = to, round.FinishedAt
	*change = TaskStatusChange{TaskID: task.ID, To: to, At: round.FinishedAt, PetEvent: &PetTaskEvent{Task: task, Turn: main, Seq: seq, StatusRoundID: round.ID}}
	return nil
}

func consumeRoundNote(ctx context.Context, db petWorkItemExecer, roundID string, seq int64) (bool, error) {
	result, err := db.ExecContext(ctx, `UPDATE task_rounds SET pending_task_status='' WHERE id=? AND pending_task_status=?`, roundID, roundNotifyKey(seq))
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	return count == 1, err
}

// DismissRoundNote discards only this delivery when the pet or watch
// was explicitly disabled. A failed read is not a dismissal.
func (s *Store) DismissRoundNote(ctx context.Context, roundID string, seq int64) error {
	_, err := consumeRoundNote(ctx, s.db, roundID, seq)
	return err
}

// Cancel only deliveries already produced by settlement. In particular,
// watched_failure still owes its Task transition and must survive a reopen.
// A nil taskID means a global disable or reset.
func cancelRoundNotesTx(ctx context.Context, tx *sql.Tx, taskID *string) error {
	query := `UPDATE task_rounds SET pending_task_status='' WHERE pending_task_status<>'' AND pending_task_status LIKE 'notify:%'`
	var args []any
	if taskID != nil {
		query += " AND task_id=?"
		args = append(args, *taskID)
	}
	if _, err := tx.ExecContext(ctx, query, args...); err != nil {
		return err
	}
	// The backend still decides whether its live claim was delivered.
	// Record cancellation on the specific unconfirmed row so a rollback
	// cannot revive it, even after a refollow or restart. A positive ack
	// still wins. Older rows without a source receipt are not inferred.
	scope := `task_id='task_pet' AND target_agent_id='main' AND source_kind='pet_wake'
		AND json_type(payload_json,'$.status_round_id')='text'
		AND json_type(payload_json,'$.status_receipt')='text'`
	if taskID != nil {
		scope += ` AND json_extract(payload_json,'$.status_round_id') IN (SELECT id FROM task_rounds WHERE task_id=?)`
	}
	_, err := tx.ExecContext(ctx, `UPDATE agent_inbox SET
		status=CASE WHEN status='pending' THEN 'cancelled' ELSE status END,
		processed_at=CASE WHEN status='pending' THEN strftime('%Y-%m-%dT%H:%M:%fZ','now') ELSE processed_at END,
		payload_json=CASE WHEN status='claimed_in_turn' THEN json_set(payload_json,'$.cancel_on_rollback',1) ELSE payload_json END
		WHERE status IN ('pending','claimed_in_turn') AND `+scope, args...)
	return err
}

func (s *Store) HasPendingRoundNotes(ctx context.Context) (bool, error) {
	var pending bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM task_rounds WHERE pending_task_status<>'' AND pending_task_status LIKE 'notify:%')`).Scan(&pending)
	return pending, err
}
