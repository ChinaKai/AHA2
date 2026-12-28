package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

const schemaClaudeAccounts = `
CREATE TABLE IF NOT EXISTS claude_accounts (
	id TEXT PRIMARY KEY,
	label TEXT NOT NULL,
	email TEXT NOT NULL COLLATE NOCASE,
 org_name TEXT NOT NULL,
 subscription_type TEXT NOT NULL,
 status TEXT NOT NULL,
	credential_ref TEXT NOT NULL UNIQUE,
	credential_configured INTEGER NOT NULL,
	deletion_pending INTEGER NOT NULL DEFAULT 0,
	last_used_at TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
`

func (s *Store) migrateClaudeAccounts(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var applied bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=180)`).Scan(&applied); err != nil {
		return err
	}
	if !applied {
		if _, err := tx.ExecContext(ctx, schemaClaudeAccounts); err != nil {
			return err
		}
		for _, table := range []string{"runtime_config_snapshots", "backend_sessions"} {
			var present bool
			if err := tx.QueryRowContext(ctx, `
				SELECT EXISTS(SELECT 1 FROM pragma_table_info(?) WHERE name='claude_account_id')`, table).Scan(&present); err != nil {
				return err
			}
			if present {
				continue
			}
			if _, err := tx.ExecContext(ctx, "ALTER TABLE "+table+" ADD COLUMN claude_account_id TEXT NOT NULL DEFAULT ''"); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `
			CREATE UNIQUE INDEX IF NOT EXISTS idx_claude_accounts_email ON claude_accounts(email) WHERE email<>'';
   CREATE INDEX IF NOT EXISTS idx_runtime_snapshots_claude_account ON runtime_config_snapshots(claude_account_id) WHERE claude_account_id<>'';
			CREATE INDEX IF NOT EXISTS idx_backend_sessions_claude_account ON backend_sessions(claude_account_id) WHERE claude_account_id<>'';
			INSERT INTO schema_migrations(version, applied_at) VALUES(180, strftime('%Y-%m-%dT%H:%M:%fZ','now'));`); err != nil {
			return err
		}
	}
	for _, table := range []string{"tasks", "task_agents", "turns"} {
		for _, event := range []struct{ name, clause string }{
			{"insert", "INSERT"}, {"update", "UPDATE OF runtime_config_snapshot_id"},
		} {
			statement := fmt.Sprintf(`
				CREATE TRIGGER IF NOT EXISTS guard_claude_account_%s_%s BEFORE %s ON %s
				WHEN EXISTS (
					SELECT 1 FROM runtime_config_snapshots snapshot
					WHERE snapshot.id=NEW.runtime_config_snapshot_id AND snapshot.claude_account_id<>''
					  AND NOT EXISTS(SELECT 1 FROM claude_accounts
							WHERE id=snapshot.claude_account_id AND deletion_pending=0 AND credential_configured=1)
				)
				BEGIN SELECT RAISE(ABORT, 'selected claude account is unavailable'); END`,
				table, event.name, event.clause, table)
			if _, err := tx.ExecContext(ctx, statement); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

func (s *Store) migrateClaudeAccountUsage(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var applied bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=181)`).Scan(&applied); err != nil || applied {
		return err
	}
	for _, column := range []string{"usage_json", "usage_updated_at", "usage_error"} {
		var present bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pragma_table_info('claude_accounts') WHERE name=?)`, column).Scan(&present); err != nil {
			return err
		}
		if !present {
			if _, err := tx.ExecContext(ctx, `ALTER TABLE claude_accounts ADD COLUMN `+column+` TEXT NOT NULL DEFAULT ''`); err != nil {
				return err
			}
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations(version, applied_at) VALUES(181, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return err
	}
	return tx.Commit()
}

const claudeAccountBaseColumns = `id,label,email,org_name,subscription_type,status,credential_ref,credential_configured,deletion_pending,last_used_at,created_at,updated_at`
const claudeAccountColumns = claudeAccountBaseColumns + `,usage_json,usage_updated_at,usage_error`

func scanClaudeAccount(scanner interface{ Scan(...any) error }) (domain.ClaudeAccount, error) {
	var item domain.ClaudeAccount
	var used, created, updated, usageJSON string
	err := scanner.Scan(&item.ID, &item.Label, &item.Email, &item.OrgName, &item.SubscriptionType, &item.Status, &item.CredentialRef, &item.CredentialConfigured,
		&item.DeletionPending, &used, &created, &updated, &usageJSON, &item.UsageUpdatedAt, &item.UsageError)
	if item.Status == domain.ClaudeAccountDeleted {
		item.Email = strings.TrimPrefix(item.Email, item.ID+":")
	}
	item.LastUsedAt, item.CreatedAt, item.UpdatedAt = parseTime(used), parseTime(created), parseTime(updated)
	if usageJSON != "" {
		var usage *domain.ClaudeAccountUsage
		if json.Unmarshal([]byte(usageJSON), &usage) == nil {
			item.Usage = usage
		}
	}
	return item, err
}

func (s *Store) ClaudeAccount(ctx context.Context, id string) (domain.ClaudeAccount, error) {
	return scanClaudeAccount(s.db.QueryRowContext(ctx, `SELECT `+claudeAccountColumns+` FROM claude_accounts WHERE id=?`, id))
}

func (s *Store) ClaudeAccountByEmail(ctx context.Context, email string) (domain.ClaudeAccount, error) {
	return scanClaudeAccount(s.db.QueryRowContext(ctx, `SELECT `+claudeAccountColumns+` FROM claude_accounts WHERE email=? AND status<>'deleted'`, email))
}

func (s *Store) ListClaudeAccounts(ctx context.Context) ([]domain.ClaudeAccount, error) {
	return s.listClaudeAccounts(ctx, false)
}

func (s *Store) ListClaudeAccountsIncludingPending(ctx context.Context) ([]domain.ClaudeAccount, error) {
	return s.listClaudeAccounts(ctx, true)
}

func (s *Store) listClaudeAccounts(ctx context.Context, includePending bool) ([]domain.ClaudeAccount, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+claudeAccountColumns+` FROM claude_accounts
		WHERE status<>'deleted' AND (deletion_pending=0 OR ?) ORDER BY last_used_at DESC,label,id`, includePending)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var items []domain.ClaudeAccount
	for rows.Next() {
		item, err := scanClaudeAccount(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (s *Store) InsertClaudeAccount(ctx context.Context, item domain.ClaudeAccount) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO claude_accounts (`+claudeAccountBaseColumns+`,credential_at,label_at) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		item.ID, item.Label, item.Email, item.OrgName, item.SubscriptionType, item.Status, item.CredentialRef, item.CredentialConfigured, item.DeletionPending,
		timeString(item.LastUsedAt), timeString(item.CreatedAt), timeString(item.UpdatedAt), timeString(item.UpdatedAt), timeString(item.UpdatedAt))
	return err
}

func (s *Store) ReplaceClaudeAccountCredential(ctx context.Context, item domain.ClaudeAccount) error {
	result, err := s.db.ExecContext(ctx, `
  UPDATE claude_accounts SET
    usage_json=CASE WHEN org_name=?1 THEN usage_json ELSE '' END,
    usage_updated_at=CASE WHEN org_name=?1 THEN usage_updated_at ELSE '' END,
    usage_error=CASE WHEN org_name=?1 THEN usage_error ELSE '' END,
    org_name=?1,credential_ref=?,credential_configured=1,subscription_type=?,status=?,credential_at=?,updated_at=?
  WHERE id=? AND deletion_pending=0 AND status<>'deleted'`, item.OrgName, item.CredentialRef, item.SubscriptionType, item.Status, timeString(item.UpdatedAt), timeString(item.UpdatedAt), item.ID)
	return requireClaudeAccountUpdate(result, err)
}

// UpdateClaudeAccountUsage records the result of a query. A missing usage value
// preserves the previous successful snapshot and timestamp.
func (s *Store) UpdateClaudeAccountUsage(ctx context.Context, id string, usage *domain.ClaudeAccountUsage, usageError, status string, now time.Time) error {
	before, err := s.ClaudeAccount(ctx, id)
	if err != nil {
		return err
	}
	return s.UpdateClaudeUsageIfCurrent(ctx, before, usage, usageError, status, now)
}

// A query may finish after a credential replacement or a newer success.
func (s *Store) UpdateClaudeUsageIfCurrent(ctx context.Context, before domain.ClaudeAccount, usage *domain.ClaudeAccountUsage, usageError, status string, now time.Time) error {
	var usageJSON, usageUpdatedAt string
	if usage != nil {
		encoded, err := json.Marshal(usage)
		if err != nil {
			return err
		}
		usageJSON, usageUpdatedAt, usageError = string(encoded), timeString(now), ""
	}
	result, err := s.db.ExecContext(ctx, `UPDATE claude_accounts SET
		usage_json=COALESCE(NULLIF(?,''),usage_json), usage_updated_at=COALESCE(NULLIF(?,''),usage_updated_at), usage_error=?,
		updated_at=CASE WHEN ?<>'' AND status<>? THEN ? ELSE updated_at END,
		status=COALESCE(NULLIF(?,''),status)
		WHERE id=? AND deletion_pending=0 AND status<>'deleted' AND credential_ref=? AND org_name=? AND email=? AND created_at=? AND usage_updated_at=?`,
		usageJSON, usageUpdatedAt, usageError, status, status, timeString(now), status, before.ID, before.CredentialRef, before.OrgName, before.Email, timeString(before.CreatedAt), before.UsageUpdatedAt)
	return requireClaudeAccountUpdate(result, err)
}

func (s *Store) RenameClaudeAccount(ctx context.Context, id, label string) error {
	now := timeString(time.Now().UTC())
	result, err := s.db.ExecContext(ctx, `UPDATE claude_accounts SET label=?,label_at=?,updated_at=? WHERE id=? AND deletion_pending=0 AND status<>'deleted'`, label, now, now, id)
	return requireClaudeAccountUpdate(result, err)
}

func requireClaudeAccountUpdate(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err == nil && count != 1 {
		return sql.ErrNoRows
	}
	return err
}

func (s *Store) TouchClaudeAccount(ctx context.Context, id string, used time.Time) error {
	result, err := s.db.ExecContext(ctx, `
		UPDATE claude_accounts SET last_used_at=?,updated_at=? WHERE id=? AND deletion_pending=0 AND status<>'deleted'`,
		timeString(used), timeString(used), id)
	return requireClaudeAccountUpdate(result, err)
}

// Mark the row before touching the secret so an interrupted deletion can be retried.
func (s *Store) MarkClaudeAccountForDeletion(ctx context.Context, id string) (domain.ClaudeAccount, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.ClaudeAccount{}, err
	}
	defer tx.Rollback()
	item, err := scanClaudeAccount(tx.QueryRowContext(ctx, `
		UPDATE claude_accounts SET deletion_pending=CASE WHEN status='deleted' THEN 0 ELSE 1 END WHERE id=?
		RETURNING `+claudeAccountColumns, id))
	if err != nil {
		return domain.ClaudeAccount{}, err
	}
	return item, tx.Commit()
}

func (s *Store) FinishClaudeAccountDeletion(ctx context.Context, id string) error {
	return s.FinishClaudeAccountDeletionAt(ctx, id, time.Now().UTC())
}

func (s *Store) FinishClaudeAccountDeletionAt(ctx context.Context, id string, at time.Time) error {
	// Release the existing unique email for a new login. The ID prefix is
	// outside the syntax of saved login emails and lets reads recover the original.
	_, err := s.db.ExecContext(ctx, `UPDATE claude_accounts
		SET status='deleted',deletion_pending=0,credential_configured=0,updated_at=?,
			email=CASE WHEN email='' THEN '' ELSE id || ':' || email END
		WHERE id=? AND deletion_pending=1 AND status<>'deleted'`, timeString(at), id)
	return err
}
