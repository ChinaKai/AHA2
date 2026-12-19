package store

import "context"

// migrateBrowserTaskAutoOpen adds per-Task on-demand shared-browser binding.
// Deleting a Task or its bound Profile cascades automatically so no dangling
// reference can survive.
func (s *Store) migrateBrowserTaskAutoOpen(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var applied bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=208)`).Scan(&applied); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS browser_task_auto_open(
			task_id TEXT PRIMARY KEY REFERENCES tasks(id) ON DELETE CASCADE,
			enabled INTEGER NOT NULL DEFAULT 0 CHECK(enabled IN (0,1)),
			profile_id TEXT REFERENCES browser_profiles(id) ON DELETE CASCADE,
			updated_at TEXT NOT NULL,
			CHECK(enabled=0 OR (profile_id IS NOT NULL AND profile_id<>''))
		);
		CREATE INDEX IF NOT EXISTS idx_browser_task_auto_open_profile
			ON browser_task_auto_open(profile_id) WHERE profile_id IS NOT NULL;`); err != nil {
		return err
	}
	if !applied {
		if _, err := tx.ExecContext(ctx, `
			INSERT OR IGNORE INTO schema_migrations(version,applied_at)
			VALUES(208,strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
			return err
		}
	}
	return tx.Commit()
}
