package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// v205: the shared model cooldown table. Pet and channel-host failover used to
// rebuild cooldowns by scanning the pet's recent Turn history, which only the
// pet could see. One explicit row per model identity is shared by the pet and
// every channel instance and survives a restart.
//
// Rows carry identifiers only. A credential, token or provider reply never
// belongs here.
func (s *Store) migrateModelCooldowns(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var applied bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=205)`).Scan(&applied); err != nil || applied {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS model_cooldowns (
			model_identity TEXT PRIMARY KEY NOT NULL CHECK(model_identity <> ''),
			model_source TEXT NOT NULL DEFAULT '',
			model_id TEXT NOT NULL DEFAULT '',
			provider_id TEXT NOT NULL DEFAULT '',
			codex_account_id TEXT NOT NULL DEFAULT '',
			claude_account_id TEXT NOT NULL DEFAULT '',
			agy_account_id TEXT NOT NULL DEFAULT '',
			cooldown_until TEXT NOT NULL,
			reason TEXT NOT NULL DEFAULT '',
			reset_source TEXT NOT NULL DEFAULT 'backoff' CHECK(reset_source IN ('backoff','quota_reset')),
			consecutive_failures INTEGER NOT NULL DEFAULT 1 CHECK(consecutive_failures >= 1),
			updated_at TEXT NOT NULL
		);
		CREATE INDEX IF NOT EXISTS idx_model_cooldowns_codex ON model_cooldowns(codex_account_id) WHERE codex_account_id <> '';
		CREATE INDEX IF NOT EXISTS idx_model_cooldowns_provider ON model_cooldowns(provider_id) WHERE provider_id <> '';
		INSERT INTO schema_migrations(version,applied_at) VALUES(205,strftime('%Y-%m-%dT%H:%M:%fZ','now'));`); err != nil {
		return err
	}
	return tx.Commit()
}

const modelCooldownColumns = `model_identity,model_source,model_id,provider_id,codex_account_id,claude_account_id,
	agy_account_id,cooldown_until,reason,reset_source,consecutive_failures,updated_at`

func scanModelCooldown(row interface{ Scan(...any) error }) (domain.ModelCooldown, error) {
	var item domain.ModelCooldown
	var until, updated string
	if err := row.Scan(&item.ModelIdentity, &item.ModelSource, &item.ModelID, &item.ProviderID, &item.CodexAccountID,
		&item.ClaudeAccountID, &item.AgyAccountID, &until, &item.Reason, &item.ResetSource,
		&item.ConsecutiveFailures, &updated); err != nil {
		return domain.ModelCooldown{}, err
	}
	item.CooldownUntil, item.UpdatedAt = parseTime(until), parseTime(updated)
	return item, nil
}

// ModelCooldown returns one row, or sql.ErrNoRows.
func (s *Store) ModelCooldown(ctx context.Context, identity string) (domain.ModelCooldown, error) {
	return scanModelCooldown(s.db.QueryRowContext(ctx,
		`SELECT `+modelCooldownColumns+` FROM model_cooldowns WHERE model_identity=?`, strings.TrimSpace(identity)))
}

// ModelCooldowns returns every stored row keyed by identity, expired ones
// included: an expired row still carries the failure streak that sizes the
// next backoff. Callers decide what is active with ModelCooldown.Active.
func (s *Store) ModelCooldowns(ctx context.Context) (map[string]domain.ModelCooldown, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+modelCooldownColumns+` FROM model_cooldowns`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := map[string]domain.ModelCooldown{}
	for rows.Next() {
		item, err := scanModelCooldown(rows)
		if err != nil {
			return nil, err
		}
		result[item.ModelIdentity] = item
	}
	return result, rows.Err()
}

// UpsertModelCooldown replaces the row for item.ModelIdentity.
func (s *Store) UpsertModelCooldown(ctx context.Context, item domain.ModelCooldown) error {
	item.ModelIdentity = strings.TrimSpace(item.ModelIdentity)
	if item.ModelIdentity == "" {
		return errors.New("model cooldown requires a model identity")
	}
	if item.ConsecutiveFailures < 1 {
		item.ConsecutiveFailures = 1
	}
	if item.ResetSource != domain.ModelCooldownResetQuota {
		item.ResetSource = domain.ModelCooldownResetBackoff
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO model_cooldowns(`+modelCooldownColumns+`)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(model_identity) DO UPDATE SET
			model_source=excluded.model_source, model_id=excluded.model_id, provider_id=excluded.provider_id,
			codex_account_id=excluded.codex_account_id, claude_account_id=excluded.claude_account_id,
			agy_account_id=excluded.agy_account_id, cooldown_until=excluded.cooldown_until,
			reason=excluded.reason, reset_source=excluded.reset_source,
			consecutive_failures=excluded.consecutive_failures, updated_at=excluded.updated_at`,
		item.ModelIdentity, item.ModelSource, item.ModelID, item.ProviderID, item.CodexAccountID,
		item.ClaudeAccountID, item.AgyAccountID, timeString(item.CooldownUntil), item.Reason, item.ResetSource,
		item.ConsecutiveFailures, timeString(item.UpdatedAt))
	return err
}

// ClearModelCooldown removes one identity. It reports whether a row existed.
func (s *Store) ClearModelCooldown(ctx context.Context, identity string) (bool, error) {
	return s.clearModelCooldowns(ctx, `model_identity=?`, strings.TrimSpace(identity))
}

// ClearModelCooldownsForCodexAccount removes every model of a Codex account,
// after its quota refresh says requests are allowed or its credential changed.
func (s *Store) ClearModelCooldownsForCodexAccount(ctx context.Context, accountID string) (bool, error) {
	return s.clearModelCooldowns(ctx, `codex_account_id=?`, strings.TrimSpace(accountID))
}

// ClearModelCooldownsForClaudeAccount removes every model of a managed Claude
// account after its credential was replaced.
func (s *Store) ClearModelCooldownsForClaudeAccount(ctx context.Context, accountID string) (bool, error) {
	return s.clearModelCooldowns(ctx, `claude_account_id=?`, strings.TrimSpace(accountID))
}

// ClearModelCooldownsForAgyAccount removes every model of an Antigravity
// account after its credential was replaced.
func (s *Store) ClearModelCooldownsForAgyAccount(ctx context.Context, accountID string) (bool, error) {
	return s.clearModelCooldowns(ctx, `agy_account_id=?`, strings.TrimSpace(accountID))
}

// ClearModelCooldownsForProvider removes every model served by a Provider
// after the owner updated it.
func (s *Store) ClearModelCooldownsForProvider(ctx context.Context, providerID string) (bool, error) {
	return s.clearModelCooldowns(ctx, `provider_id=?`, strings.TrimSpace(providerID))
}

func (s *Store) clearModelCooldowns(ctx context.Context, where, value string) (bool, error) {
	if value == "" {
		return false, nil
	}
	result, err := s.db.ExecContext(ctx, `DELETE FROM model_cooldowns WHERE `+where, value)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	count, _ := result.RowsAffected()
	return count > 0, nil
}
