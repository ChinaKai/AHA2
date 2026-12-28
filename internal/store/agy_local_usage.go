package store

import (
	"context"
	"database/sql"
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

func (s *Store) migrateAgyUsageByAccount(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var applied bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=218)").Scan(&applied); err != nil || applied {
		return err
	}
	cols, err := tableColumnsTx(ctx, tx, "agy_accounts")
	if err != nil {
		return err
	}
	if !cols["usage_json"] {
		if _, err := tx.ExecContext(ctx, "ALTER TABLE agy_accounts ADD COLUMN usage_json TEXT NOT NULL DEFAULT ''"); err != nil {
			return err
		}
	}
	// v176 constrained id to 1. Preserve the last probe across upgrades and
	// retain only one local result per email even after switching back.
	if _, err = tx.ExecContext(ctx, `
		ALTER TABLE agy_local_usage RENAME TO agy_local_usage_old;
		CREATE TABLE agy_local_usage (id INTEGER PRIMARY KEY, email TEXT NOT NULL UNIQUE, usage_json TEXT NOT NULL);
		INSERT INTO agy_local_usage SELECT id,email,usage_json FROM agy_local_usage_old;
		DROP TABLE agy_local_usage_old;
		INSERT INTO schema_migrations(version,applied_at) VALUES(218,strftime('%Y-%m-%dT%H:%M:%fZ','now'));
	`); err != nil {
		return err
	}
	return tx.Commit()
}

// Quota is device-local. Never advance account, sync or Task timestamps.
func (s *Store) SaveAgyManagedUsage(ctx context.Context, before domain.AgyAccount, usage domain.AgyUsage) error {
	payload, err := json.Marshal(usage)
	if err != nil {
		return err
	}
	result, err := s.db.ExecContext(ctx, `UPDATE agy_accounts SET usage_json=?
		WHERE id=? AND email=? AND credential_ref=? AND created_at=? AND status='active'
		AND deletion_pending=0 AND credential_configured=1 AND usage_json=?`,
		string(payload), before.ID, before.Email, before.CredentialRef, timeString(before.CreatedAt), agyUsageJSON(before.Usage))
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n != 1 {
		return sql.ErrNoRows
	}
	return err
}

func agyUsageJSON(usage *domain.AgyUsage) string {
	if usage == nil {
		return ""
	}
	return encodeJSON(usage)
}

func (s *Store) SaveAgyLocalUsage(ctx context.Context, result domain.AgyLocalUsage) error {
	payload, err := json.Marshal(result.Usage)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT OR REPLACE INTO agy_local_usage(email,usage_json) VALUES(?,?)
	`, result.Email, string(payload))
	return err
}

// AgyLocalUsage keeps the pet catalog's last-login-only semantics.
func (s *Store) AgyLocalUsage(ctx context.Context, email string) (domain.AgyLocalUsage, error) {
	return s.readAgyLocalUsage(ctx, email, true)
}

func (s *Store) AgyLocalUsageForLogin(ctx context.Context, email string) (domain.AgyLocalUsage, error) {
	return s.readAgyLocalUsage(ctx, email, false)
}

func (s *Store) readAgyLocalUsage(ctx context.Context, email string, latestOnly bool) (domain.AgyLocalUsage, error) {
	var payload string
	if err := s.db.QueryRowContext(ctx, `SELECT usage_json FROM agy_local_usage WHERE email=? AND (NOT ? OR id=(SELECT max(id) FROM agy_local_usage))`, email, latestOnly).Scan(&payload); err != nil {
		return domain.AgyLocalUsage{}, err
	}
	result := domain.AgyLocalUsage{Email: email}
	err := json.Unmarshal([]byte(payload), &result.Usage)
	return result, err
}
