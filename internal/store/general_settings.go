package store

import (
	"context"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func (s *Store) GeneralSettings(ctx context.Context) (domain.GeneralSettings, error) {
	var item domain.GeneralSettings
	var updatedAt string
	err := s.db.QueryRowContext(ctx, `SELECT language,ui_scale,font_scale,updated_at FROM general_settings WHERE id=1`).
		Scan(&item.Language, &item.UIScale, &item.FontScale, &updatedAt)
	item.Language = domain.NormalizeLanguage(item.Language)
	item.UIScale = domain.NormalizeUIScale(item.UIScale)
	item.FontScale = domain.NormalizeFontScale(item.FontScale)
	item.UpdatedAt = parseTime(updatedAt)
	return item, err
}

// UpdateGeneralSettings replaces every field; values outside the whitelists are
// stored as their defaults. Use PatchGeneralSettings to change one field.
func (s *Store) UpdateGeneralSettings(ctx context.Context, item domain.GeneralSettings) (domain.GeneralSettings, error) {
	language := domain.NormalizeLanguage(item.Language)
	uiScale := domain.NormalizeUIScale(item.UIScale)
	fontScale := domain.NormalizeFontScale(item.FontScale)
	return s.PatchGeneralSettings(ctx, domain.GeneralSettingsPatch{
		Language: &language, UIScale: &uiScale, FontScale: &fontScale, UpdatedAt: item.UpdatedAt,
	})
}

// PatchGeneralSettings writes only the non-nil fields in one statement, so two
// concurrent saves of different fields (language in one tab, font size in
// another) both survive. Values are normalized; callers that must reject bad
// input validate before calling.
func (s *Store) PatchGeneralSettings(ctx context.Context, patch domain.GeneralSettingsPatch) (domain.GeneralSettings, error) {
	if patch.UpdatedAt.IsZero() {
		patch.UpdatedAt = time.Now().UTC()
	}
	normalized := func(value *string, normalize func(string) string) any {
		if value == nil {
			return nil
		}
		return normalize(*value)
	}
	language := normalized(patch.Language, domain.NormalizeLanguage)
	uiScale := normalized(patch.UIScale, domain.NormalizeUIScale)
	fontScale := normalized(patch.FontScale, domain.NormalizeFontScale)
	var item domain.GeneralSettings
	var updatedAt string
	err := s.db.QueryRowWriteContext(ctx, `
		INSERT INTO general_settings(id,language,ui_scale,font_scale,updated_at)
		VALUES(1,coalesce(?1,'auto'),coalesce(?2,'auto'),coalesce(?3,'100'),?4)
		ON CONFLICT(id) DO UPDATE SET
			language=coalesce(?1,language),
			ui_scale=coalesce(?2,ui_scale),
			font_scale=coalesce(?3,font_scale),
			updated_at=?4
		RETURNING language,ui_scale,font_scale,updated_at`,
		language, uiScale, fontScale, timeString(patch.UpdatedAt),
	).Scan(&item.Language, &item.UIScale, &item.FontScale, &updatedAt)
	item.Language = domain.NormalizeLanguage(item.Language)
	item.UIScale = domain.NormalizeUIScale(item.UIScale)
	item.FontScale = domain.NormalizeFontScale(item.FontScale)
	item.UpdatedAt = parseTime(updatedAt)
	return item, err
}

// migrateGeneralSettingsScales adds the desktop interface scale and font size
// (schema v191). Both columns are additive with defaults: the stored language
// is untouched, and an older binary that reads or upserts only language and
// updated_at keeps working after a rollback.
func (s *Store) migrateGeneralSettingsScales(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var applied bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=191)`).Scan(&applied); err != nil || applied {
		return err
	}
	columns, err := tableColumnsTx(ctx, tx, "general_settings")
	if err != nil {
		return err
	}
	if !columns["ui_scale"] {
		if _, err := tx.ExecContext(ctx, `ALTER TABLE general_settings ADD COLUMN ui_scale TEXT NOT NULL DEFAULT 'auto'`); err != nil {
			return err
		}
	}
	if !columns["font_scale"] {
		if _, err := tx.ExecContext(ctx, `ALTER TABLE general_settings ADD COLUMN font_scale TEXT NOT NULL DEFAULT '100'`); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO general_settings(id,language,updated_at)
		VALUES(1,'auto',strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations(version,applied_at) VALUES(191,strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return err
	}
	return tx.Commit()
}
