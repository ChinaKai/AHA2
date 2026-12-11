package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func TestGeneralSettingsDefaultsAndUpdate(t *testing.T) {
	ctx := context.Background()
	database, err := Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	settings, err := database.GeneralSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if settings.Language != domain.LanguageAuto {
		t.Fatalf("default language = %q, want auto", settings.Language)
	}

	updated, err := database.UpdateGeneralSettings(ctx, domain.GeneralSettings{
		Language:  domain.LanguageEnglish,
		UpdatedAt: time.Now().UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if updated.Language != domain.LanguageEnglish {
		t.Fatalf("updated language = %q", updated.Language)
	}
	reloaded, err := database.GeneralSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Language != domain.LanguageEnglish {
		t.Fatalf("reloaded language = %q", reloaded.Language)
	}
	if normalized := domain.NormalizeLanguage("fr-FR"); normalized != domain.LanguageAuto {
		t.Fatalf("unknown language normalized to %q", normalized)
	}
}

// task-1086: v191 adds ui_scale and font_scale. Upgrading keeps the saved
// language, rerunning is a no-op, a half-upgraded table (columns present but
// the version not recorded) still upgrades, and an older binary's statements
// keep working on the new table.
func TestGeneralSettingsScalesMigrationV191(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "aha2.db")
	database, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	// Rebuild the table as it was before v191 (language and updated_at only,
	// plus the v159 onboarding column) with a saved English language.
	if _, err := database.db.ExecContext(ctx, `
		ALTER TABLE general_settings DROP COLUMN ui_scale;
		ALTER TABLE general_settings DROP COLUMN font_scale;
		UPDATE general_settings SET language='en-US', updated_at='2026-01-02T03:04:05Z' WHERE id=1;
		DELETE FROM schema_migrations WHERE version=191;`); err != nil {
		t.Fatal(err)
	}
	database.Close()

	database, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	settings, err := database.GeneralSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if settings.Language != domain.LanguageEnglish || settings.UIScale != "auto" || settings.FontScale != "100" {
		t.Fatalf("upgraded settings = %+v", settings)
	}
	if !settings.UpdatedAt.Equal(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)) {
		t.Fatalf("upgrade touched updated_at: %v", settings.UpdatedAt)
	}
	var appliedAt string
	if err := database.db.QueryRowContext(ctx, `SELECT applied_at FROM schema_migrations WHERE version=191`).Scan(&appliedAt); err != nil {
		t.Fatal(err)
	}
	if _, err := database.PatchGeneralSettings(ctx, domain.GeneralSettingsPatch{UIScale: ptr("150"), FontScale: ptr("200")}); err != nil {
		t.Fatal(err)
	}
	// Rerun directly and through a second Open: nothing changes.
	if err := database.migrateGeneralSettingsScales(ctx); err != nil {
		t.Fatal(err)
	}
	database.Close()
	database, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	var again string
	var count int
	if err := database.db.QueryRowContext(ctx, `SELECT applied_at,(SELECT COUNT(*) FROM schema_migrations WHERE version=191) FROM schema_migrations WHERE version=191`).Scan(&again, &count); err != nil {
		t.Fatal(err)
	}
	if again != appliedAt || count != 1 {
		t.Fatalf("v191 reapplied: %q -> %q (%d rows)", appliedAt, again, count)
	}
	if settings, err = database.GeneralSettings(ctx); err != nil || settings.UIScale != "150" || settings.FontScale != "200" || settings.Language != domain.LanguageEnglish {
		t.Fatalf("settings after rerun = %+v err=%v", settings, err)
	}

	// Columns already there but v191 not recorded (for example restored from a
	// backup taken mid-upgrade): the migration must not try to add them again.
	if _, err := database.db.ExecContext(ctx, `DELETE FROM schema_migrations WHERE version=191`); err != nil {
		t.Fatal(err)
	}
	if err := database.migrateGeneralSettingsScales(ctx); err != nil {
		t.Fatalf("half-upgraded table: %v", err)
	}
	if settings, err = database.GeneralSettings(ctx); err != nil || settings.UIScale != "150" || settings.FontScale != "200" {
		t.Fatalf("half-upgraded rerun lost values: %+v err=%v", settings, err)
	}

	// Rollback to an older binary: its read and its language upsert (copied
	// from the pre-v191 store) still work and keep the new columns.
	var language, updatedAt string
	if err := database.db.QueryRowContext(ctx, `SELECT language,updated_at FROM general_settings WHERE id=1`).Scan(&language, &updatedAt); err != nil || language != domain.LanguageEnglish {
		t.Fatalf("old read = %q %q err=%v", language, updatedAt, err)
	}
	if _, err := database.db.ExecContext(ctx, `
		INSERT INTO general_settings(id,language,updated_at) VALUES(1,?,?)
		ON CONFLICT(id) DO UPDATE SET language=excluded.language,updated_at=excluded.updated_at`,
		domain.LanguageSimplified, timeString(time.Now().UTC())); err != nil {
		t.Fatalf("old upsert: %v", err)
	}
	if settings, err = database.GeneralSettings(ctx); err != nil || settings.Language != domain.LanguageSimplified || settings.UIScale != "150" || settings.FontScale != "200" {
		t.Fatalf("after old upsert = %+v err=%v", settings, err)
	}
	// A fresh table created by an older binary's insert gets the defaults.
	if _, err := database.db.ExecContext(ctx, `DELETE FROM general_settings;
		INSERT INTO general_settings(id,language,updated_at) VALUES(1,'auto','2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if settings, err = database.GeneralSettings(ctx); err != nil || settings.UIScale != "auto" || settings.FontScale != "100" {
		t.Fatalf("old insert defaults = %+v err=%v", settings, err)
	}
}

func TestGeneralSettingsPatchKeepsOtherFields(t *testing.T) {
	ctx := context.Background()
	database, err := Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	check := func(label, language, uiScale, fontScale string) {
		t.Helper()
		settings, err := database.GeneralSettings(ctx)
		if err != nil || settings.Language != language || settings.UIScale != uiScale || settings.FontScale != fontScale {
			t.Fatalf("%s = %+v err=%v", label, settings, err)
		}
	}
	check("defaults", domain.LanguageAuto, "auto", "100")
	if _, err := database.PatchGeneralSettings(ctx, domain.GeneralSettingsPatch{FontScale: ptr("175")}); err != nil {
		t.Fatal(err)
	}
	check("font", domain.LanguageAuto, "auto", "175")
	returned, err := database.PatchGeneralSettings(ctx, domain.GeneralSettingsPatch{Language: ptr(domain.LanguageEnglish)})
	if err != nil || returned.Language != domain.LanguageEnglish || returned.FontScale != "175" || returned.UIScale != "auto" {
		t.Fatalf("patch result = %+v err=%v", returned, err)
	}
	check("language", domain.LanguageEnglish, "auto", "175")
	if _, err := database.PatchGeneralSettings(ctx, domain.GeneralSettingsPatch{UIScale: ptr("125")}); err != nil {
		t.Fatal(err)
	}
	check("ui", domain.LanguageEnglish, "125", "175")
	// The store normalizes; the HTTP layer is what rejects bad input.
	if _, err := database.PatchGeneralSettings(ctx, domain.GeneralSettingsPatch{UIScale: ptr("bogus"), FontScale: ptr(" 200 ")}); err != nil {
		t.Fatal(err)
	}
	check("normalized", domain.LanguageEnglish, "auto", "200")
	// UpdateGeneralSettings replaces everything.
	if _, err := database.UpdateGeneralSettings(ctx, domain.GeneralSettings{Language: domain.LanguageSimplified}); err != nil {
		t.Fatal(err)
	}
	check("full update", domain.LanguageSimplified, "auto", "100")
	// Without the singleton row (deleted by hand) a patch recreates it.
	if _, err := database.db.ExecContext(ctx, `DELETE FROM general_settings`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.PatchGeneralSettings(ctx, domain.GeneralSettingsPatch{FontScale: ptr("150")}); err != nil {
		t.Fatal(err)
	}
	check("recreated row", domain.LanguageAuto, "auto", "150")

	for value, want := range map[string]bool{"auto": true, "100": true, "125": true, "200": true, "110": false, "": false, " 150": false} {
		if domain.ValidUIScale(value) != want {
			t.Fatalf("ValidUIScale(%q) != %v", value, want)
		}
	}
	for value, want := range map[string]bool{"100": true, "110": true, "130": true, "150": true, "175": true, "200": true, "125": false, "auto": false, "": false} {
		if domain.ValidFontScale(value) != want {
			t.Fatalf("ValidFontScale(%q) != %v", value, want)
		}
	}
	if domain.NormalizeUIScale(" 175 ") != "175" || domain.NormalizeUIScale("300") != "auto" ||
		domain.NormalizeFontScale("999") != "100" || domain.NormalizeFontScale("200") != "200" {
		t.Fatal("normalize functions")
	}
}

func ptr(value string) *string { return &value }
