package store

import (
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func TestClaudeAccountUsageUpgradeAndPersistence(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "claude.db")
	open := func() *Store {
		t.Helper()
		db, err := Open(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		return db
	}
	db := open()
	account := domain.ClaudeAccount{ID: "legacy-claude", Label: "Legacy", Status: "ready", CredentialRef: "stored", CredentialConfigured: true}
	if err := db.InsertClaudeAccount(ctx, account); err != nil {
		t.Fatal(err)
	}
	// Model an interrupted v181 with one column already added to a v180 row.
	if _, err := db.db.ExecContext(ctx, `
		ALTER TABLE claude_accounts DROP COLUMN usage_updated_at;
		ALTER TABLE claude_accounts DROP COLUMN usage_error;
		DELETE FROM schema_migrations WHERE version=181;`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	db = open()
	legacy, err := db.ClaudeAccount(ctx, account.ID)
	if err != nil || legacy.Label != account.Label || legacy.Usage != nil || legacy.UsageError != "" || legacy.UsageUpdatedAt != "" {
		t.Fatalf("legacy account changed after upgrade: %+v (%v)", legacy, err)
	}
	if count := migrationVersionCount(t, db, 181); count != 1 {
		t.Fatalf("v181 recorded %d times", count)
	}
	legacyJSON := `{"five_hour":{"utilization":9.75,"remaining_percent":90.25}}`
	if _, err := db.db.ExecContext(ctx, `UPDATE claude_accounts SET usage_json=? WHERE id=?`, legacyJSON, account.ID); err != nil {
		t.Fatal(err)
	}
	legacy, err = db.ClaudeAccount(ctx, account.ID)
	if err != nil || legacy.Usage == nil || legacy.Usage.FiveHour == nil || legacy.Usage.FiveHour.RemainingPercent != 90.25 || len(legacy.Usage.ModelLimits) != 0 {
		t.Fatalf("legacy usage JSON changed: %+v (%v)", legacy, err)
	}
	usage := &domain.ClaudeAccountUsage{
		FiveHour:    legacy.Usage.FiveHour,
		ModelLimits: []domain.ClaudeScopedUsageWindow{{DisplayName: "Fable", Utilization: 77.25, RemainingPercent: 22.75, ResetsAt: "2026-12-11T22:00:00Z"}},
	}
	now := time.Date(2026, 12, 7, 2, 0, 0, 0, time.UTC)
	if err := db.UpdateClaudeAccountUsage(ctx, account.ID, usage, "", "ready", now); err != nil {
		t.Fatal(err)
	}
	if err := db.UpdateClaudeAccountUsage(ctx, account.ID, nil, "rate limit", "", now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	db = open()
	items, err := db.ListClaudeAccounts(ctx)
	if err != nil || len(items) != 1 || !reflect.DeepEqual(items[0].Usage, usage) || items[0].UsageUpdatedAt != timeString(now) || items[0].UsageError != "rate limit" {
		t.Fatalf("reopened snapshot differs after failure: %+v (%v)", items, err)
	}
	if count := migrationVersionCount(t, db, 181); count != 1 {
		t.Fatalf("v181 recorded %d times after reopening", count)
	}
	if _, err := db.db.ExecContext(ctx, `UPDATE claude_accounts SET usage_json='{"five_hour":{"utilization":99},"seven_day":[]}' WHERE id=?`, account.ID); err != nil {
		t.Fatal(err)
	}
	items, err = db.ListClaudeAccounts(ctx)
	if err != nil || len(items) != 1 || items[0].Usage != nil {
		t.Fatalf("corrupt quota blocked the list or produced partial data: %+v (%v)", items, err)
	}
}
