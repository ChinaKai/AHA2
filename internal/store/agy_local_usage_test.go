package store

import (
	"database/sql"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func TestAgyLocalUsageUpgradeAndReplace(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "aha2.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	// Re-create the state of a database before the quota migration.
	if _, err := db.db.ExecContext(ctx, `DROP TABLE agy_local_usage; DELETE FROM schema_migrations WHERE version IN (176,218)`); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	const firstEmail = "first@example.test"
	if _, err := db.AgyLocalUsage(ctx, firstEmail); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("expected an empty quota table after upgrade, got %v", err)
	}
	fraction := 0.25
	checked := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	want := domain.AgyLocalUsage{Email: firstEmail, Usage: domain.AgyUsage{
		Groups:    []domain.AgyUsageGroup{{Name: "Gemini Models", Weekly: &domain.AgyUsageWindow{RemainingFraction: &fraction}}},
		CheckedAt: checked,
	}}
	if err := db.SaveAgyLocalUsage(ctx, want); err != nil {
		t.Fatal(err)
	}
	if got, err := db.AgyLocalUsage(ctx, want.Email); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("initial quota did not round trip: %v", err)
	}
	want.Email = "second@example.test"
	want.Usage.CheckedAt = checked.Add(time.Hour)
	if err := db.SaveAgyLocalUsage(ctx, want); err != nil {
		t.Fatal(err)
	}
	if got, err := db.AgyLocalUsage(ctx, want.Email); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("replacement quota did not round trip: %v", err)
	}
	if _, err := db.AgyLocalUsage(ctx, firstEmail); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("expected the old account's result to be replaced, got %v", err)
	}
}
