package store

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// v205 creates the shared cooldown table on an upgraded database, and a row
// written before a restart is still there after it.
func TestModelCooldownsMigrationAndRestartPersistence(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "cooldowns.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate a database from before v205.
	projectionSQL(t, db, `DROP TABLE model_cooldowns; DELETE FROM schema_migrations WHERE version=205;`)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	until := time.Now().UTC().Add(20 * time.Minute).Truncate(time.Millisecond)
	for pass := range 2 {
		db, err = Open(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		if migrationVersionCount(t, db, 205) != 1 {
			t.Fatal("missing v205")
		}
		projectionCount(t, db, pass, "SELECT count(*) FROM model_cooldowns")
		if pass == 0 {
			if err := db.UpsertModelCooldown(ctx, domain.ModelCooldown{
				ModelIdentity: "official|gpt-x|account-a", ModelSource: domain.ModelSourceOfficial, ModelID: "official-gpt-x",
				CodexAccountID: "account-a", CooldownUntil: until, Reason: "限速或额度不足",
				ResetSource: domain.ModelCooldownResetQuota, ConsecutiveFailures: 2, UpdatedAt: time.Now().UTC(),
			}); err != nil {
				t.Fatal(err)
			}
		} else {
			row, err := db.ModelCooldown(ctx, "official|gpt-x|account-a")
			if err != nil {
				t.Fatal(err)
			}
			if !row.CooldownUntil.Equal(until) || row.ConsecutiveFailures != 2 || row.ResetSource != domain.ModelCooldownResetQuota ||
				row.CodexAccountID != "account-a" || !row.Active(time.Now()) || row.Active(until) {
				t.Fatalf("row after restart=%#v", row)
			}
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

// The clear helpers remove exactly the rows of one identity, account or
// Provider, and an upsert replaces the previous row.
func TestModelCooldownsClearScopes(t *testing.T) {
	ctx := t.Context()
	db, err := Open(ctx, filepath.Join(t.TempDir(), "clear.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	now := time.Now().UTC()
	rows := []domain.ModelCooldown{
		{ModelIdentity: "official|gpt-a|codex-1", CodexAccountID: "codex-1"},
		{ModelIdentity: "official|gpt-b|codex-1", CodexAccountID: "codex-1"},
		{ModelIdentity: "official|gpt-a|codex-2", CodexAccountID: "codex-2"},
		{ModelIdentity: "claude_native|opus|claude-1", ClaudeAccountID: "claude-1"},
		{ModelIdentity: "agy_native|gemini|agy-1", AgyAccountID: "agy-1"},
		{ModelIdentity: "provider|model-p", ProviderID: "provider-1"},
		{ModelIdentity: "provider|model-q", ProviderID: "provider-2"},
	}
	for _, row := range rows {
		row.CooldownUntil, row.UpdatedAt = now.Add(time.Hour), now
		if err := db.UpsertModelCooldown(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.UpsertModelCooldown(ctx, domain.ModelCooldown{ModelIdentity: "provider|model-q", ProviderID: "provider-2",
		CooldownUntil: now.Add(2 * time.Hour), ConsecutiveFailures: 3, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if row, _ := db.ModelCooldown(ctx, "provider|model-q"); row.ConsecutiveFailures != 3 {
		t.Fatalf("upsert did not replace: %#v", row)
	}
	steps := []struct {
		clear func() (bool, error)
		left  int
	}{
		{func() (bool, error) { return db.ClearModelCooldownsForCodexAccount(ctx, "codex-1") }, 5},
		{func() (bool, error) { return db.ClearModelCooldownsForClaudeAccount(ctx, "claude-1") }, 4},
		{func() (bool, error) { return db.ClearModelCooldownsForAgyAccount(ctx, "agy-1") }, 3},
		{func() (bool, error) { return db.ClearModelCooldownsForProvider(ctx, "provider-1") }, 2},
		{func() (bool, error) { return db.ClearModelCooldown(ctx, "official|gpt-a|codex-2") }, 1},
	}
	for index, step := range steps {
		cleared, err := step.clear()
		if err != nil || !cleared {
			t.Fatalf("step %d: cleared=%v err=%v", index, cleared, err)
		}
		all, err := db.ModelCooldowns(ctx)
		if err != nil || len(all) != step.left {
			t.Fatalf("step %d: rows=%v err=%v", index, all, err)
		}
	}
	if cleared, err := db.ClearModelCooldownsForCodexAccount(ctx, ""); err != nil || cleared {
		t.Fatalf("empty account cleared=%v err=%v", cleared, err)
	}
}
