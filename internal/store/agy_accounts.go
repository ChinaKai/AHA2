package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

const schemaAgyAccounts = `
CREATE TABLE IF NOT EXISTS agy_accounts (
	id TEXT PRIMARY KEY,
	label TEXT NOT NULL,
	email TEXT NOT NULL,
	credential_ref TEXT NOT NULL UNIQUE,
	credential_configured INTEGER NOT NULL,
	deletion_pending INTEGER NOT NULL DEFAULT 0,
	last_used_at TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
`

func (s *Store) migrateAgyAccounts(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var applied bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=175)`).Scan(&applied); err != nil {
		return err
	}
	if !applied {
		if _, err := tx.ExecContext(ctx, schemaAgyAccounts); err != nil {
			return err
		}
		for _, table := range []string{"runtime_config_snapshots", "backend_sessions"} {
			var present bool
			if err := tx.QueryRowContext(ctx, `
				SELECT EXISTS(SELECT 1 FROM pragma_table_info(?) WHERE name='agy_account_id')`, table).Scan(&present); err != nil {
				return err
			}
			if present {
				continue
			}
			if _, err := tx.ExecContext(ctx, "ALTER TABLE "+table+" ADD COLUMN agy_account_id TEXT NOT NULL DEFAULT ''"); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `
			CREATE INDEX IF NOT EXISTS idx_runtime_snapshots_agy_account ON runtime_config_snapshots(agy_account_id) WHERE agy_account_id<>'';
			CREATE INDEX IF NOT EXISTS idx_backend_sessions_agy_account ON backend_sessions(agy_account_id) WHERE agy_account_id<>'';
			INSERT INTO schema_migrations(version, applied_at) VALUES(175, strftime('%Y-%m-%dT%H:%M:%fZ','now'));`); err != nil {
			return err
		}
	}
	for _, table := range []string{"tasks", "task_agents", "turns"} {
		for _, event := range []struct{ name, clause string }{
			{"insert", "INSERT"}, {"update", "UPDATE OF runtime_config_snapshot_id"},
		} {
			statement := fmt.Sprintf(`
				CREATE TRIGGER IF NOT EXISTS guard_agy_account_%s_%s BEFORE %s ON %s
				WHEN EXISTS (
					SELECT 1 FROM runtime_config_snapshots snapshot
					WHERE snapshot.id=NEW.runtime_config_snapshot_id AND snapshot.agy_account_id<>''
					  AND NOT EXISTS(SELECT 1 FROM agy_accounts
							WHERE id=snapshot.agy_account_id AND deletion_pending=0)
				)
				BEGIN SELECT RAISE(ABORT, 'selected agy account is unavailable'); END`,
				table, event.name, event.clause, table)
			if _, err := tx.ExecContext(ctx, statement); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

const agyAccountColumns = `id,label,email,credential_ref,credential_configured,deletion_pending,last_used_at,created_at,updated_at`

func scanAgyAccount(scanner interface{ Scan(...any) error }) (domain.AgyAccount, error) {
	var item domain.AgyAccount
	var used, created, updated string
	err := scanner.Scan(&item.ID, &item.Label, &item.Email, &item.CredentialRef, &item.CredentialConfigured,
		&item.DeletionPending, &used, &created, &updated)
	item.LastUsedAt, item.CreatedAt, item.UpdatedAt = parseTime(used), parseTime(created), parseTime(updated)
	return item, err
}

func (s *Store) AgyAccount(ctx context.Context, id string) (domain.AgyAccount, error) {
	return scanAgyAccount(s.db.QueryRowContext(ctx, `SELECT `+agyAccountColumns+` FROM agy_accounts WHERE id=?`, id))
}

func (s *Store) ListAgyAccounts(ctx context.Context) ([]domain.AgyAccount, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+agyAccountColumns+` FROM agy_accounts ORDER BY last_used_at DESC,label,id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var items []domain.AgyAccount
	for rows.Next() {
		item, err := scanAgyAccount(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (s *Store) InsertAgyAccount(ctx context.Context, item domain.AgyAccount) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO agy_accounts (`+agyAccountColumns+`) VALUES (?,?,?,?,?,?,?,?,?)`,
		item.ID, item.Label, item.Email, item.CredentialRef, item.CredentialConfigured, item.DeletionPending,
		timeString(item.LastUsedAt), timeString(item.CreatedAt), timeString(item.UpdatedAt))
	return err
}

func (s *Store) ReplaceAgyAccountCredential(ctx context.Context, item domain.AgyAccount) error {
	result, err := s.db.ExecContext(ctx, `
		UPDATE agy_accounts SET credential_ref=?,credential_configured=1,updated_at=? WHERE id=? AND deletion_pending=0`,
		item.CredentialRef, timeString(item.UpdatedAt), item.ID)
	if err != nil {
		return err
	}
	if count, err := result.RowsAffected(); err != nil || count != 1 {
		return errors.Join(sql.ErrNoRows, err)
	}
	return nil
}

// ResetAgyAccountCredential restores an account whose credential was missing
// before an interrupted or cancelled import. The new reference has no secret.
func (s *Store) ResetAgyAccountCredential(ctx context.Context, id, credentialRef string) error {
	result, err := s.db.ExecContext(ctx, `
		UPDATE agy_accounts SET credential_ref=?,credential_configured=0,updated_at=? WHERE id=? AND deletion_pending=0`,
		credentialRef, timeString(time.Now().UTC()), id)
	if err != nil {
		return err
	}
	if count, err := result.RowsAffected(); err != nil || count != 1 {
		return errors.Join(sql.ErrNoRows, err)
	}
	return nil
}

func (s *Store) TouchAgyAccount(ctx context.Context, id string, used time.Time) error {
	result, err := s.db.ExecContext(ctx, `
		UPDATE agy_accounts SET last_used_at=?,updated_at=? WHERE id=? AND deletion_pending=0`,
		timeString(used), timeString(used), id)
	if err != nil {
		return err
	}
	if count, err := result.RowsAffected(); err != nil || count == 0 {
		return errors.Join(sql.ErrNoRows, err)
	}
	return nil
}

var ErrAgyAccountInUse = errors.New("agy account is referenced by a Task, agent, Turn, or session")

// Guard the same references tracked by CodexAccountInUse. Mark the row before
// touching the secret so a failed or interrupted deletion can be retried.
func (s *Store) MarkAgyAccountForDeletion(ctx context.Context, id string) (domain.AgyAccount, error) {
	item, err := scanAgyAccount(s.db.QueryRowContext(ctx, `
		UPDATE agy_accounts SET deletion_pending=1 WHERE id=? AND NOT EXISTS(
			SELECT 1 FROM runtime_config_snapshots snapshot
			WHERE snapshot.agy_account_id=agy_accounts.id AND (
				EXISTS(SELECT 1 FROM tasks WHERE runtime_config_snapshot_id=snapshot.id) OR
				EXISTS(SELECT 1 FROM task_agents WHERE runtime_config_snapshot_id=snapshot.id) OR
				EXISTS(SELECT 1 FROM turns WHERE runtime_config_snapshot_id=snapshot.id)
			)
		) AND NOT EXISTS(SELECT 1 FROM backend_sessions WHERE agy_account_id=agy_accounts.id)
		RETURNING `+agyAccountColumns, id))
	if errors.Is(err, sql.ErrNoRows) {
		if _, lookupErr := s.AgyAccount(ctx, id); lookupErr == nil {
			return item, ErrAgyAccountInUse
		}
	}
	return item, err
}

func (s *Store) FinishAgyAccountDeletion(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM agy_accounts WHERE id=? AND deletion_pending=1`, id)
	return err
}
