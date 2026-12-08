package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func (s *Store) migratePetWorkFingerprint(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var applied bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=172)`).Scan(&applied); err != nil || applied {
		return err
	}
	columns, err := tableColumnsTx(ctx, tx, "agent_inbox")
	if err != nil {
		return err
	}
	if !columns["pet_work_fingerprint"] {
		if _, err := tx.ExecContext(ctx, `ALTER TABLE agent_inbox ADD COLUMN pet_work_fingerprint TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations(version,applied_at) VALUES(172,strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return err
	}
	return tx.Commit()
}

type PetWorkWake struct {
	TurnID      string
	Fingerprint string
	Reply       string
	FinishedAt  time.Time
}

// LatestPetWorkWake pairs the enqueue-time snapshot with the committed
// result. Using the latest Main Turn also invalidates the snapshot when a
// newer dialogue or wake ends, even if the newer Turn has no reply.
func (s *Store) LatestPetWorkWake(ctx context.Context, taskID string) (PetWorkWake, error) {
	return latestPetWorkWake(ctx, s.db, taskID)
}

const latestPetWorkWakeQuery = `
		WITH latest AS (
			SELECT id,task_id,inbox_batch_id,status,finished_at,result FROM turns
			WHERE task_id=? AND agent_id='main' ORDER BY sequence DESC LIMIT 1
		)
		SELECT t.id,i.pet_work_fingerprint,t.result,t.finished_at
		FROM latest t JOIN agent_inbox i ON i.task_id=t.task_id AND i.batch_id=t.inbox_batch_id
		WHERE t.status='succeeded' AND t.finished_at<>'' AND t.inbox_batch_id<>''
		  AND i.source_kind=? AND i.pet_work_fingerprint<>''
		  AND NOT EXISTS (
			SELECT 1 FROM agent_inbox other WHERE other.task_id=t.task_id AND other.sequence<>i.sequence
			  AND other.batch_id=t.inbox_batch_id
		  )
		  AND NOT EXISTS (
			SELECT 1 FROM agent_inbox other INDEXED BY idx_agent_inbox_live_delivery
			WHERE other.task_id=t.task_id AND other.sequence<>i.sequence
			  AND other.delivered_turn_id=t.id AND other.delivered_turn_id<>''
		  )
		  AND NOT EXISTS (
			SELECT 1 FROM agent_inbox other WHERE other.task_id=t.task_id AND other.target_agent_id='main'
			  AND other.sequence>i.sequence AND other.source_kind<>?
		  )`

func latestPetWorkWake(ctx context.Context, db attachmentQueryer, taskID string) (PetWorkWake, error) {
	var wake PetWorkWake
	var finishedAt string
	err := db.QueryRowContext(ctx, latestPetWorkWakeQuery,
		taskID, domain.PetWakeSourceKind, domain.PetWakeSourceKind).Scan(&wake.TurnID, &wake.Fingerprint, &wake.Reply, &finishedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return PetWorkWake{}, nil
	}
	wake.FinishedAt = parseTime(finishedAt)
	return wake, err
}
