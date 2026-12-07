package store

import (
	"context"
	"database/sql"
	"errors"
)

func (s *Store) migrateVaultHelped(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var applied bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=179)`).Scan(&applied); err != nil || applied {
		return err
	}
	_, err = tx.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS knowledge_vault_helped_counts (
			entry_id TEXT PRIMARY KEY,
			helped_count INTEGER NOT NULL DEFAULT 0,
			last_helped_at TEXT NOT NULL DEFAULT ''
		);
		CREATE TABLE IF NOT EXISTS knowledge_vault_helped_keys (
			task_id TEXT NOT NULL,
			key TEXT NOT NULL,
			result BLOB NOT NULL,
			PRIMARY KEY(task_id, key)
		) WITHOUT ROWID;
		ALTER TABLE knowledge_vault_settings ADD COLUMN helped_backfilled INTEGER NOT NULL DEFAULT 0;
		INSERT INTO schema_migrations(version,applied_at) VALUES(179,strftime('%Y-%m-%dT%H:%M:%fZ','now'));`)
	if err != nil {
		return err
	}
	return tx.Commit()
}

// VaultHelpedFeedback is one vote and, for keyed requests, its replay result.
type VaultHelpedFeedback struct {
	EntryID string
	TaskID  string
	Key     string
	Result  []byte
	At      string
}

func (s *Store) VaultHelpedReplay(ctx context.Context, taskID, key string) ([]byte, error) {
	var result []byte
	err := s.db.QueryRowContext(ctx, `SELECT result FROM knowledge_vault_helped_keys WHERE task_id=? AND key=?`, taskID, key).Scan(&result)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return result, err
}

// RecordVaultHelped commits the replay key and increment together. If another
// writer already owns the key, the original response is returned.
func (s *Store) RecordVaultHelped(ctx context.Context, vote VaultHelpedFeedback) ([]byte, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	fresh, err := insertVaultHelpedKey(ctx, tx, vote)
	if err != nil {
		return nil, err
	}
	if !fresh {
		var result []byte
		err := tx.QueryRowContext(ctx, `SELECT result FROM knowledge_vault_helped_keys WHERE task_id=? AND key=?`, vote.TaskID, vote.Key).Scan(&result)
		return result, err
	}
	if err := addVaultHelpedCount(ctx, tx, vote.EntryID, 1, vote.At); err != nil {
		return nil, err
	}
	return nil, tx.Commit()
}

func insertVaultHelpedKey(ctx context.Context, tx *sql.Tx, vote VaultHelpedFeedback) (bool, error) {
	if vote.Key == "" {
		return true, nil
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO knowledge_vault_helped_keys(task_id,key,result) VALUES(?,?,?)
		ON CONFLICT(task_id,key) DO NOTHING`, vote.TaskID, vote.Key, vote.Result)
	if err != nil {
		return false, err
	}
	rows, err := result.RowsAffected()
	return rows == 1, err
}

func addVaultHelpedCount(ctx context.Context, tx *sql.Tx, id string, count int, at string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO knowledge_vault_helped_counts(entry_id,helped_count,last_helped_at) VALUES(?,?,?)
		ON CONFLICT(entry_id) DO UPDATE SET helped_count=helped_count+excluded.helped_count,
		last_helped_at=max(last_helped_at,excluded.last_helped_at)`, id, count, at)
	return err
}

func (s *Store) VaultHelpedBackfilled(ctx context.Context) (bool, error) {
	var done bool
	err := s.db.QueryRowContext(ctx, `SELECT helped_backfilled FROM knowledge_vault_settings WHERE id=1`).Scan(&done)
	return done, err
}

// BackfillVaultHelped commits the historical votes and marker together.
func (s *Store) BackfillVaultHelped(ctx context.Context, votes []VaultHelpedFeedback) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	marker, err := tx.ExecContext(ctx, `UPDATE knowledge_vault_settings SET helped_backfilled=1 WHERE id=1 AND helped_backfilled=0`)
	if err != nil {
		return err
	}
	rows, err := marker.RowsAffected()
	if err != nil || rows == 0 {
		return err
	}
	type countAndTime struct {
		count int
		at    string
	}
	counts := make(map[string]countAndTime)
	for _, vote := range votes {
		fresh, err := insertVaultHelpedKey(ctx, tx, vote)
		if err != nil {
			return err
		}
		if fresh {
			value := counts[vote.EntryID]
			value.count++
			value.at = max(value.at, vote.At)
			counts[vote.EntryID] = value
		}
	}
	for id, value := range counts {
		if err := addVaultHelpedCount(ctx, tx, id, value.count, value.at); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) VaultHelpedCount(ctx context.Context, id string) (int, error) {
	var count int
	err := s.db.QueryRowContext(ctx, `SELECT helped_count FROM knowledge_vault_helped_counts WHERE entry_id=?`, id).Scan(&count)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return count, err
}

func (s *Store) VaultHelpedCounts(ctx context.Context) (map[string]int, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT entry_id,helped_count FROM knowledge_vault_helped_counts`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	counts := make(map[string]int)
	for rows.Next() {
		var id string
		var count int
		if err := rows.Scan(&id, &count); err != nil {
			return nil, err
		}
		counts[id] = count
	}
	return counts, rows.Err()
}
