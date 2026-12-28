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
	status TEXT NOT NULL DEFAULT 'active',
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
	return tx.Commit()
}

// migrateAgyAccountSoftDelete adds the lifecycle status used by soft deletion
// and refreshes the availability triggers, which older databases created
// without the status check.
func (s *Store) migrateAgyAccountSoftDelete(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var applied bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=189)`).Scan(&applied); err != nil {
		return err
	}
	if applied {
		// The column and trigger replacement commit atomically with this
		// version, so a normal open does not rewrite schema objects.
		return tx.Commit()
	}
	columns, err := tableColumnsTx(ctx, tx, "agy_accounts")
	if err != nil {
		return err
	}
	if !columns["status"] {
		if _, err := tx.ExecContext(ctx, `ALTER TABLE agy_accounts ADD COLUMN status TEXT NOT NULL DEFAULT 'active'`); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations(version, applied_at) VALUES(189, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return err
	}
	if err := ensureAgyAccountGuardTriggers(ctx, tx); err != nil {
		return err
	}
	return tx.Commit()
}

// ensureAgyAccountGuardTriggers drops and recreates the triggers so an upgraded
// database replaces the old reference-only definition. Soft-deleted rows stay
// in the table for history but must never satisfy a new runtime selection.
func ensureAgyAccountGuardTriggers(ctx context.Context, tx *sql.Tx) error {
	for _, table := range []string{"tasks", "task_agents", "turns"} {
		for _, event := range []struct{ name, clause string }{
			{"insert", "INSERT"}, {"update", "UPDATE OF runtime_config_snapshot_id"},
		} {
			if _, err := tx.ExecContext(ctx, fmt.Sprintf(`DROP TRIGGER IF EXISTS guard_agy_account_%s_%s`, table, event.name)); err != nil {
				return err
			}
			statement := fmt.Sprintf(`
				CREATE TRIGGER guard_agy_account_%s_%s BEFORE %s ON %s
				WHEN EXISTS (
					SELECT 1 FROM runtime_config_snapshots snapshot
					WHERE snapshot.id=NEW.runtime_config_snapshot_id AND snapshot.agy_account_id<>''
					  AND NOT EXISTS(SELECT 1 FROM agy_accounts
							WHERE id=snapshot.agy_account_id AND deletion_pending=0 AND status='active')
				)
				BEGIN SELECT RAISE(ABORT, 'selected agy account is unavailable'); END`,
				table, event.name, event.clause, table)
			if _, err := tx.ExecContext(ctx, statement); err != nil {
				return err
			}
		}
	}
	return nil
}

const agyAccountBaseColumns = `id,label,email,status,credential_ref,credential_configured,deletion_pending,last_used_at,created_at,updated_at`

const agyAccountColumns = agyAccountBaseColumns + ",usage_json"

func scanAgyAccount(scanner interface{ Scan(...any) error }) (domain.AgyAccount, error) {
	var item domain.AgyAccount
	var used, created, updated, quota string
	err := scanner.Scan(&item.ID, &item.Label, &item.Email, &item.Status, &item.CredentialRef, &item.CredentialConfigured,
		&item.DeletionPending, &used, &created, &updated, &quota)
	if quota != "" {
		item.Usage = decodeJSON(quota, (*domain.AgyUsage)(nil))
	}
	item.LastUsedAt, item.CreatedAt, item.UpdatedAt = parseTime(used), parseTime(created), parseTime(updated)
	return item, err
}

func (s *Store) AgyAccount(ctx context.Context, id string) (domain.AgyAccount, error) {
	return scanAgyAccount(s.db.QueryRowContext(ctx, `SELECT `+agyAccountColumns+` FROM agy_accounts WHERE id=?`, id))
}

func (s *Store) ListAgyAccounts(ctx context.Context) ([]domain.AgyAccount, error) {
	return s.listAgyAccounts(ctx, false)
}

// ListAgyAccountsIncludingDeleted is for reconciliation only: selectors must
// not offer rows that the owner already deleted.
func (s *Store) ListAgyAccountsIncludingDeleted(ctx context.Context) ([]domain.AgyAccount, error) {
	return s.listAgyAccounts(ctx, true)
}

func (s *Store) listAgyAccounts(ctx context.Context, includeDeleted bool) ([]domain.AgyAccount, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+agyAccountColumns+` FROM agy_accounts
		WHERE ? OR status<>'deleted' ORDER BY last_used_at DESC,label,id`, includeDeleted)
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
	status := item.Status
	if status == "" {
		status = domain.AgyAccountActive
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO agy_accounts (`+agyAccountBaseColumns+`,credential_at,label_at) VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`,
		item.ID, item.Label, item.Email, status, item.CredentialRef, item.CredentialConfigured, item.DeletionPending,
		timeString(item.LastUsedAt), timeString(item.CreatedAt), timeString(item.UpdatedAt), timeString(item.UpdatedAt), timeString(item.UpdatedAt))
	return err
}

func (s *Store) ReplaceAgyAccountCredential(ctx context.Context, item domain.AgyAccount) error {
	result, err := s.db.ExecContext(ctx, `
		UPDATE agy_accounts SET credential_ref=?,credential_configured=1,credential_at=?,updated_at=? WHERE id=? AND deletion_pending=0 AND status<>'deleted'`,
		item.CredentialRef, timeString(item.UpdatedAt), timeString(item.UpdatedAt), item.ID)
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
		UPDATE agy_accounts SET credential_ref=?,credential_configured=0,updated_at=? WHERE id=? AND deletion_pending=0 AND status<>'deleted'`,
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
		UPDATE agy_accounts SET last_used_at=?,updated_at=? WHERE id=? AND deletion_pending=0 AND status<>'deleted'`,
		timeString(used), timeString(used), id)
	if err != nil {
		return err
	}
	if count, err := result.RowsAffected(); err != nil || count == 0 {
		return errors.Join(sql.ErrNoRows, err)
	}
	return nil
}

// ErrAgyAccountInUse reports a running Turn that still holds the account lock.
var ErrAgyAccountInUse = errors.New("agy account is in use by a running Turn")

// Mark the row before touching the secret so a failed or interrupted deletion
// can be retried. Historical Task, Agent, Turn and session references do not
// block deletion; the caller separately refuses accounts locked by a running
// Turn.
func (s *Store) MarkAgyAccountForDeletion(ctx context.Context, id string) (domain.AgyAccount, error) {
	return scanAgyAccount(s.db.QueryRowWriteContext(ctx, `
		UPDATE agy_accounts SET deletion_pending=1 WHERE id=? AND status<>'deleted'
		RETURNING `+agyAccountColumns, id))
}

// DiscardAgyAccountImport removes a row created by an import or login that was
// rolled back before the account was ever exposed. It is not a user deletion
// and must not leave a soft-deleted tombstone behind.
func (s *Store) DiscardAgyAccountImport(ctx context.Context, id, credentialRef string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM agy_accounts
		WHERE id=? AND credential_ref=? AND deletion_pending=0 AND status<>'deleted'`, id, credentialRef)
	return err
}

// FinishAgyAccountDeletion keeps the row so historical snapshots can still
// resolve the original label and email. The credential reference is prefixed
// with the row ID to release the UNIQUE value without storing another secret.
func (s *Store) FinishAgyAccountDeletion(ctx context.Context, id string) error {
	return s.FinishAgyAccountDeletionAt(ctx, id, time.Now().UTC())
}

func (s *Store) FinishAgyAccountDeletionAt(ctx context.Context, id string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE agy_accounts
		SET status='deleted',usage_json='',deletion_pending=0,credential_configured=0,updated_at=?,
			credential_ref=CASE WHEN credential_ref='' THEN '' ELSE id || ':' || credential_ref END
		WHERE id=? AND deletion_pending=1 AND status<>'deleted'`, timeString(at), id)
	return err
}
