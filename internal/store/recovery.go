package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

type RecoveryResult struct {
	Turns              int `json:"turns"`
	Tasks              int `json:"tasks"`
	RequeuedInboxItems int `json:"requeued_inbox_items"`
	PetApprovals       int `json:"pet_approvals"`
}

// PetApprovalRestartInterrupted is written to an approval whose background
// execution was cut off by a service restart. The delete transaction rolled
// back with the process, so the row only needs to become retryable again.
const PetApprovalRestartInterrupted = "服务重启导致执行中断，请重试"

// A positive backend ACK proves delivery of this Round notification.
// Older rows without the source receipt and ordinary input retain their
// own replay rules. Keep the Turn id and delivery timestamp as evidence.
const confirmedLiveRoundNoteSQL = `task_id='task_pet' AND target_agent_id='main'
	AND source_kind='pet_wake' AND status='delivered_in_turn' AND steered_at<>''
	AND json_extract(payload_json,'$.wake_kind') IS 'task_status'
	AND json_type(payload_json,'$.status_round_id') IS 'text'
	AND json_type(payload_json,'$.status_receipt') IS 'text'`

// Explicit rollback, Turn cleanup and startup recovery must all respect
// cancellation recorded while a live status delivery was unconfirmed.
const cancelledLiveNoteSQL = `source_kind='pet_wake' AND status='claimed_in_turn'
 AND json_extract(payload_json,'$.cancel_on_rollback')=1`

// The collaboration event identifies results whose original delivery queue
// is the batch fallback. Standalone results use the ordinary Main inbox.
const requeueLiveInboxFields = `
	SET status=CASE WHEN ` + cancelledLiveNoteSQL + ` THEN 'cancelled'
	WHEN ` + orphanSteeringSQL + ` THEN 'cancelled'
	WHEN source_kind IN (` + liveInboxResultSources + `) AND EXISTS (
		SELECT 1 FROM collaboration_events event
		WHERE event.batch_id=json_extract(agent_inbox.payload_json,'$.batch_id')
		  AND event.child_turn_id=agent_inbox.source_turn_id
	) THEN 'pending_collaboration' ELSE 'pending' END,
	processed_at=CASE WHEN ` + cancelledLiveNoteSQL + ` OR ` + orphanSteeringSQL + ` THEN strftime('%Y-%m-%dT%H:%M:%fZ','now') ELSE processed_at END,
	batch_id='',claimed_at='',delivered_turn_id='',delivered_at='',
	recovery_attempts=recovery_attempts+1`

// recoverTerminalClaimedInboxSQL closes claimed inbox batches whose owning
// Turn already reached a terminal status before a crash skipped
// afterTurnTerminal. It runs after interrupted active Turns have had their
// own claimed rows requeued to pending, and strictly requires a matching
// terminal Turn on the same (round_id, task_id, agent_id, batch_id) so
// orphan or unlinked claimed rows are left untouched.
const recoverTerminalClaimedInboxSQL = `
	UPDATE agent_inbox
	SET status='processed',processed_at=?
	WHERE status='claimed' AND batch_id>''
	  AND EXISTS (
		SELECT 1 FROM turns finished
		WHERE finished.round_id=agent_inbox.round_id
		  AND finished.task_id=agent_inbox.task_id
		  AND finished.agent_id=agent_inbox.target_agent_id
		  AND finished.inbox_batch_id=agent_inbox.batch_id
		  AND finished.status IN ('succeeded','failed','interrupted','blocked')
	  )
	  AND NOT EXISTS (
		SELECT 1 FROM turns active
		WHERE active.round_id=agent_inbox.round_id
		  AND active.task_id=agent_inbox.task_id
		  AND active.agent_id=agent_inbox.target_agent_id
		  AND active.inbox_batch_id=agent_inbox.batch_id
		  AND active.status IN ('queued','preparing','starting','running','waiting')
	  )`

// An unresolved claim cancelled by the Owner is retired, not requeued.
// Count only the entries actually returned to a queue.
func countLiveRequeues(rows *sql.Rows, err error) (int, error) {
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	var count int
	for rows.Next() {
		var status string
		if err := rows.Scan(&status); err != nil {
			return 0, err
		}
		if status != "cancelled" {
			count++
		}
	}
	return count, rows.Err()
}

// Only recovery sets this bit. A generic blocked Task must not be
// considered an interrupted first start merely because its path is empty.
func (s *Store) migrateInterruptedPreparation(ctx context.Context) error {
	var applied bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=200)`).Scan(&applied); err != nil || applied {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	cols, err := tableColumnsTx(ctx, tx, "tasks")
	if err != nil {
		return err
	}
	if !cols["preparation_interrupted"] {
		if _, err := tx.ExecContext(ctx, `ALTER TABLE tasks ADD COLUMN preparation_interrupted INTEGER NOT NULL DEFAULT 0 CHECK(preparation_interrupted IN (0,1))`); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations(version,applied_at) VALUES(200,strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return err
	}
	return tx.Commit()
}

// A reported preparation failure requires another explicit preparation,
// but unlike an interrupted start does not grant Web input admission.
// Earlier builds emitted task_workspace_failed on preparer errors. Do
// not infer failure from an empty inbox, a missing path or blocked alone.
func (s *Store) migrateFailedPreparation(ctx context.Context) error {
	var applied bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=201)`).Scan(&applied); err != nil || applied {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	cols, err := tableColumnsTx(ctx, tx, "tasks")
	if err != nil {
		return err
	}
	if !cols["preparation_failed"] {
		if _, err := tx.ExecContext(ctx, `ALTER TABLE tasks ADD COLUMN preparation_failed INTEGER NOT NULL DEFAULT 0 CHECK(preparation_failed IN (0,1))`); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE tasks SET preparation_failed=1
		WHERE status='blocked' AND preparation_interrupted=0 AND task_workspace_path=''
		  AND NOT EXISTS (SELECT 1 FROM turns WHERE task_id=tasks.id)
		  AND (SELECT type FROM events WHERE aggregate_type='task' AND aggregate_id=tasks.id
		       AND type IN ('task_workspace_failed','task_created','task_started','task_reopened')
		       ORDER BY sequence DESC LIMIT 1)='task_workspace_failed';
		INSERT INTO schema_migrations(version,applied_at) VALUES(201,strftime('%Y-%m-%dT%H:%M:%fZ','now'));`); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) RecoverInterrupted(ctx context.Context, now time.Time) (RecoveryResult, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return RecoveryResult{}, err
	}
	defer tx.Rollback()
	finishedAt := timeString(now)
	rows, err := tx.QueryContext(ctx, `
		UPDATE turns SET status=?,finished_at=?,exit_code=130,error='AHA service restarted during this turn'
		WHERE status IN (?,?,?,?,?)
		RETURNING task_id,agent_id,backend_session_id,sequence,usage_json,round_id`,
		domain.TurnInterrupted, finishedAt,
		domain.TurnQueued, domain.TurnPreparing, domain.TurnStarting, domain.TurnRunning, domain.TurnWaiting,
	)
	if err != nil {
		return RecoveryResult{}, fmt.Errorf("recover turns: %w", err)
	}
	type sessionKey struct {
		taskID, agentID, sessionID string
	}
	var turns int
	interruptedRounds := []string{}
	usages := make(map[sessionKey][]sessionUsageChange)
	for rows.Next() {
		var key sessionKey
		var sequence int
		var raw, roundID string
		if err := rows.Scan(&key.taskID, &key.agentID, &key.sessionID, &sequence, &raw, &roundID); err != nil {
			rows.Close()
			return RecoveryResult{}, err
		}
		turns++
		if roundID != "" {
			interruptedRounds = append(interruptedRounds, roundID)
		}
		if key.sessionID != "" {
			usage := decodeJSON(raw, map[string]any{})
			if len(usage) > 0 {
				usages[key] = append(usages[key], sessionUsageChange{sequence: sequence, current: usage})
			}
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return RecoveryResult{}, fmt.Errorf("recover turns: %w", err)
	}
	for key, changes := range usages {
		if err := updateSessionUsageBatch(ctx, tx, key.taskID, key.agentID, key.sessionID, changes); err != nil {
			return RecoveryResult{}, fmt.Errorf("recover turn usage: %w", err)
		}
	}
	// Steering is bound to the Turn just interrupted and is never replayed.
	if _, err := tx.ExecContext(ctx, `UPDATE agent_inbox SET status='cancelled',processed_at=?
		WHERE status='pending' AND `+orphanSteeringSQL, finishedAt); err != nil {
		return RecoveryResult{}, fmt.Errorf("recover main steering: %w", err)
	}
	requeueResult, err := tx.ExecContext(ctx, `
		UPDATE agent_inbox
		SET status='pending',batch_id='',claimed_at='',recovery_attempts=recovery_attempts+1
		WHERE status='claimed'
		  AND batch_id IN (
			SELECT interrupted.inbox_batch_id
			FROM turns interrupted
			WHERE interrupted.status=? AND interrupted.finished_at=? AND interrupted.inbox_batch_id<>''
		)`,
		domain.TurnInterrupted, finishedAt,
	)
	if err != nil {
		return RecoveryResult{}, fmt.Errorf("recover inbox: %w", err)
	}
	if _, err := tx.ExecContext(ctx, recoverTerminalClaimedInboxSQL, finishedAt); err != nil {
		return RecoveryResult{}, fmt.Errorf("recover terminal claimed inbox: %w", err)
	}
	// Finish confirmed notifications before replaying interrupted input.
	// The unconfirmed path below still obeys cancel_on_rollback.
	if _, err := tx.ExecContext(ctx, `UPDATE agent_inbox SET status='processed',processed_at=?
		WHERE `+confirmedLiveRoundNoteSQL+` AND delivered_turn_id<>''
		  AND EXISTS (SELECT 1 FROM turns WHERE id=agent_inbox.delivered_turn_id
		      AND status IN ('succeeded','failed','interrupted','blocked'))`, finishedAt); err != nil {
		return RecoveryResult{}, fmt.Errorf("recover confirmed pet notifications: %w", err)
	}
	liveRequeued, err := countLiveRequeues(tx.QueryContext(ctx, `
		UPDATE agent_inbox `+requeueLiveInboxFields+`
		WHERE status IN ('claimed_in_turn','delivered_in_turn')
		  AND (delivered_turn_id IN (
			SELECT interrupted.id
			FROM turns interrupted
			WHERE interrupted.status=? AND interrupted.finished_at=?
		  ) OR (status='delivered_in_turn' AND source_kind IN (`+liveInboxResultSources+`) AND delivered_turn_id IN (
			-- A crash can happen after the Turn ends but before its inbox sweep.
			SELECT id FROM turns WHERE agent_id='main' AND status IN ('succeeded','failed','interrupted','blocked')
		  )) OR (status='claimed_in_turn' AND source_kind IN (?,?) AND delivered_turn_id IN (
			-- The same crash leaves a pet notification or Main's steering
			-- claimed for a Turn
			-- that ended without receiving it. Nothing else returns it, and
			-- a watched Task's note may have no inspection item to repeat it.
			SELECT id FROM turns WHERE status IN ('succeeded','failed','interrupted','blocked')
		  ))) RETURNING status`,
		domain.TurnInterrupted, finishedAt, domain.PetWakeSourceKind, domain.MainSteeringSourceKind,
	))
	if err != nil {
		return RecoveryResult{}, fmt.Errorf("recover live inbox: %w", err)
	}
	// New batches with terminal parents can still deliver through fallback
	// after a restart, including a crash before the parent finalized them.
	if _, err := tx.ExecContext(ctx, `
		UPDATE collaboration_batches AS batch SET status='fallback',updated_at=?
		WHERE batch.live_result_delivery=1 AND status IN ('pending','complete') AND EXISTS (
			SELECT 1 FROM turns parent WHERE parent.id=batch.parent_turn_id
			  AND parent.status IN ('succeeded','failed','interrupted','blocked')
		)`, finishedAt); err != nil {
		return RecoveryResult{}, fmt.Errorf("recover live collaboration results: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE task_agents
		SET status='idle',updated_at=?
		WHERE status IN ('queued','preparing','starting','running','waiting')`,
		finishedAt,
	); err != nil {
		return RecoveryResult{}, fmt.Errorf("recover agents: %w", err)
	}
	// An open Round with only pre-existing terminal Turns may have failed
	// its first close write. Its result survives for ResumePending. Only
	// interrupt empty Rounds or ones whose Turns we actually interrupted.
	// Let collaboration recovery deliver outstanding fallback results, or
	// settle the Round from already consumed batches without waking Main.
	if _, err := tx.ExecContext(ctx, `
		UPDATE task_rounds
		SET status=?,finished_at=?
		WHERE status IN ('running','waiting')
		  AND (id IN (SELECT value FROM json_each(?)) OR NOT EXISTS (
			SELECT 1 FROM turns WHERE round_id=task_rounds.id
		  ))
		  AND NOT EXISTS (
			SELECT 1 FROM agent_inbox
			WHERE agent_inbox.round_id=task_rounds.id AND agent_inbox.status='pending'
		  ) AND NOT EXISTS (
			SELECT 1 FROM collaboration_batches
			WHERE round_id=task_rounds.id AND status IN ('fallback','consumed')
		  )`,
		domain.RoundInterrupted, finishedAt, encodeJSON(interruptedRounds),
	); err != nil {
		return RecoveryResult{}, fmt.Errorf("recover rounds: %w", err)
	}
	// A heavy approval executes in one transaction in a background goroutine.
	// A restart kills that goroutine before it can finalize, so the transaction
	// is rolled back and the approval may be retried by the owner.
	approvalResult, err := tx.ExecContext(ctx, `
		UPDATE pet_approvals SET status='pending',resolution=?,decision_reason=?,resolved_at=''
		WHERE status='executing'`,
		PetApprovalRestartInterrupted, PetApprovalRestartInterrupted,
	)
	if err != nil {
		return RecoveryResult{}, fmt.Errorf("recover pet approvals: %w", err)
	}
	// Only a published binding proves that preparation finished. Leave
	// unbound first inputs blocked for an explicit reopen: preparing again
	// on every boot can repeat worktree creation or other external effects.
	prepared, err := tx.ExecContext(ctx, `
		UPDATE tasks SET status=CASE WHEN trim(task_workspace_path)='' THEN 'blocked' ELSE 'active' END,
			preparation_interrupted=(trim(task_workspace_path)=''),preparation_failed=0,updated_at=?
		WHERE status='preparing'
		  AND NOT EXISTS (SELECT 1 FROM turns WHERE task_id=tasks.id)`, finishedAt)
	if err != nil {
		return RecoveryResult{}, fmt.Errorf("recover pending workspace preparation: %w", err)
	}
	// A requested interrupt may have closed its Round before the service
	// stopped. Let ResumePending apply its Task status with the original
	// source and watch, after the status listener is installed.
	taskResult, err := tx.ExecContext(ctx, `
		UPDATE tasks SET status=?,updated_at=?
		WHERE status IN (?,?) AND NOT EXISTS (
			SELECT 1 FROM task_rounds r WHERE r.task_id=tasks.id AND r.pending_task_status<>''
				AND r.sequence=(SELECT MAX(sequence) FROM task_rounds WHERE task_id=tasks.id)
		) AND EXISTS (
			SELECT 1 FROM turns WHERE turns.task_id=tasks.id AND turns.status=? AND turns.finished_at=?
		) AND NOT EXISTS (
			SELECT 1 FROM agent_inbox WHERE agent_inbox.task_id=tasks.id AND agent_inbox.status='pending'
		)`,
		domain.TaskWaitingUser, finishedAt, domain.TaskActive, domain.TaskPreparing, domain.TurnInterrupted, finishedAt,
	)
	if err != nil {
		return RecoveryResult{}, fmt.Errorf("recover tasks: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return RecoveryResult{}, err
	}
	tasks, _ := taskResult.RowsAffected()
	preparedTasks, _ := prepared.RowsAffected()
	tasks += preparedTasks
	requeued, _ := requeueResult.RowsAffected()

	approvals, _ := approvalResult.RowsAffected()
	return RecoveryResult{
		Turns: turns, Tasks: int(tasks),
		RequeuedInboxItems: int(requeued) + liveRequeued,
		PetApprovals:       int(approvals),
	}, nil
}
