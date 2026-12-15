package store

import (
	"context"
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
