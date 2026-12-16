package store

import "context"

// The old partial index represents an exclusive holder. Permit several
// window grants, but never mix the two modes, even across concurrent writers.
func (s *Store) migrateBrowserWindows(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var applied bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=203)`).Scan(&applied); err != nil {
		return err
	}
	if !applied {
		if _, err := tx.ExecContext(ctx, `
          ALTER TABLE browser_task_grants ADD COLUMN shared_window INTEGER NOT NULL DEFAULT 0 CHECK(shared_window IN (0,1));
          DROP INDEX IF EXISTS idx_browser_task_grants_profile_active;
          INSERT INTO schema_migrations(version,applied_at) VALUES(203,strftime('%Y-%m-%dT%H:%M:%fZ','now'));`); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `
        CREATE UNIQUE INDEX IF NOT EXISTS idx_browser_task_grants_profile_active
            ON browser_task_grants(profile_id) WHERE revoked_at='' AND shared_window=0;
        CREATE UNIQUE INDEX IF NOT EXISTS idx_browser_window_task
            ON browser_task_grants(task_id) WHERE revoked_at='' AND shared_window=1;
        CREATE TRIGGER IF NOT EXISTS browser_window_mode BEFORE INSERT ON browser_task_grants
        WHEN NEW.revoked_at='' AND EXISTS(
            SELECT 1 FROM browser_task_grants g WHERE g.revoked_at='' AND
              ((g.shared_window<>NEW.shared_window AND (g.profile_id=NEW.profile_id OR g.task_id=NEW.task_id))
                OR (g.profile_id=NEW.profile_id AND NEW.shared_window=1 AND g.session_id<>NEW.session_id)))
        BEGIN SELECT RAISE(ABORT,'browser profile mode conflict'); END;
        CREATE TRIGGER IF NOT EXISTS browser_grant_identity BEFORE UPDATE OF shared_window,task_id,profile_id,session_id ON browser_task_grants
        WHEN OLD.shared_window<>NEW.shared_window OR OLD.task_id<>NEW.task_id OR OLD.profile_id<>NEW.profile_id OR OLD.session_id<>NEW.session_id
        BEGIN SELECT RAISE(ABORT,'browser grant identity is immutable'); END;`); err != nil {
		return err
	}
	return tx.Commit()
}
