package store

import (
	"context"
	"fmt"
	"strings"

	"github.com/ChinaKai/AHA2/internal/domain"
)

const syncHistoryChangesVersion = 173

func (s *Store) migrateSyncHistoryChanges(ctx context.Context) error {
	var applied bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=?)`, syncHistoryChangesVersion).Scan(&applied); err != nil || applied {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS sync_history_changes (
		sequence INTEGER PRIMARY KEY AUTOINCREMENT,
		kind TEXT NOT NULL,
		object_id TEXT NOT NULL,
		task_id TEXT NOT NULL,
		UNIQUE(kind, object_id)
	)`); err != nil {
		return fmt.Errorf("create sync history changes: %w", err)
	}
	// Track exactly the columns that define export versions. Older rows
	// remain discoverable via the history cursor, so migration needs no scan.
	for _, source := range []struct {
		table, kind, version string
	}{
		{"task_rounds", "round", "finished_at"},
		{"turns", "turn", "finished_at"},
		{"conversation_items", "conversation", "created_at"},
	} {
		record := fmt.Sprintf(`BEGIN
			INSERT INTO sync_history_changes(kind,object_id,task_id) VALUES('%s',NEW.id,NEW.task_id)
			ON CONFLICT(kind,object_id) DO UPDATE SET sequence=excluded.sequence,task_id=excluded.task_id;
		END`, source.kind)
		// Profile Sync is opt-in. A paused but configured instance still
		// records changes so it can resume without waiting for a sweep.
		configured := `EXISTS(SELECT 1 FROM sync_settings)`
		for _, trigger := range []string{
			fmt.Sprintf("CREATE TRIGGER IF NOT EXISTS sync_history_%s_insert AFTER INSERT ON %s WHEN %s %s",
				source.kind, source.table, configured, record),
			fmt.Sprintf("CREATE TRIGGER IF NOT EXISTS sync_history_%s_update AFTER UPDATE OF %s ON %s WHEN NEW.%s IS NOT OLD.%s AND %s %s",
				source.kind, source.version, source.table, source.version, source.version, configured, record),
		} {
			if _, err := tx.ExecContext(ctx, trigger); err != nil {
				return fmt.Errorf("track sync history changes for %s: %w", source.table, err)
			}
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version,applied_at)
		VALUES(?,strftime('%Y-%m-%dT%H:%M:%fZ','now'))`, syncHistoryChangesVersion); err != nil {
		return err
	}
	return tx.Commit()
}

type SyncHistoryChange struct {
	Sequence                          int64
	Kind, ObjectID, TaskID, ProjectID string
	ReadOnly                          bool
}

// Incoming Task mirrors are stored separately. A change is writable only if
// its local Task and workspace still exist and that workspace is writable.
const syncHistoryChangesQuery = `SELECT c.sequence,c.kind,c.object_id,c.task_id,COALESCE(t.project_id,''),COALESCE(w.read_only,1)
	FROM sync_history_changes c LEFT JOIN tasks t ON t.id=c.task_id
	LEFT JOIN workspaces w ON w.id=t.workspace_id ORDER BY c.sequence LIMIT ?`

func (s *Store) SyncHistoryChanges(ctx context.Context, limit int) ([]SyncHistoryChange, error) {
	rows, err := s.db.QueryContext(ctx, syncHistoryChangesQuery, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var changes []SyncHistoryChange
	for rows.Next() {
		var change SyncHistoryChange
		if err := rows.Scan(&change.Sequence, &change.Kind, &change.ObjectID, &change.TaskID, &change.ProjectID, &change.ReadOnly); err != nil {
			return nil, err
		}
		changes = append(changes, change)
	}
	return changes, rows.Err()
}

// A new write to the same row increments its sequence, so acknowledging a
// flushed page cannot discard a change committed while it was being read.
func (s *Store) AckSyncHistoryChanges(ctx context.Context, changes []SyncHistoryChange) error {
	if len(changes) == 0 {
		return nil
	}
	args := make([]any, len(changes))
	for i, change := range changes {
		args[i] = change.Sequence
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM sync_history_changes WHERE sequence IN (?`+strings.Repeat(",?", len(args)-1)+")", args...)
	return err
}

func (s *Store) SyncRoundByID(ctx context.Context, id string) (domain.TaskRound, error) {
	return scanRound(s.db.QueryRowContext(ctx, `SELECT `+roundColumns+` FROM task_rounds WHERE id=?`, id))
}

func (s *Store) SyncTurnByID(ctx context.Context, id string) (domain.Turn, error) {
	return scanSyncTurn(s.db.QueryRowContext(ctx, `SELECT `+syncTurnColumns+` FROM turns WHERE id=?`, id))
}
