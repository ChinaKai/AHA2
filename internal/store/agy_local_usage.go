package store

import (
	"context"
	"encoding/json"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func (s *Store) migrateAgyLocalUsage(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var applied bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=176)`).Scan(&applied); err != nil || applied {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS agy_local_usage (
			id INTEGER PRIMARY KEY CHECK(id=1),
			email TEXT NOT NULL,
			usage_json TEXT NOT NULL
		);
		INSERT INTO schema_migrations(version, applied_at)
		VALUES(176, strftime('%Y-%m-%dT%H:%M:%fZ','now'));
	`); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) SaveAgyLocalUsage(ctx context.Context, result domain.AgyLocalUsage) error {
	payload, err := json.Marshal(result.Usage)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO agy_local_usage(id,email,usage_json) VALUES(1,?,?)
		ON CONFLICT(id) DO UPDATE SET email=excluded.email,usage_json=excluded.usage_json
	`, result.Email, string(payload))
	return err
}

func (s *Store) AgyLocalUsage(ctx context.Context, email string) (domain.AgyLocalUsage, error) {
	var payload string
	if err := s.db.QueryRowContext(ctx, `SELECT usage_json FROM agy_local_usage WHERE id=1 AND email=?`, email).Scan(&payload); err != nil {
		return domain.AgyLocalUsage{}, err
	}
	result := domain.AgyLocalUsage{Email: email}
	err := json.Unmarshal([]byte(payload), &result.Usage)
	return result, err
}
