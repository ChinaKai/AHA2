package store

import (
	"context"
	"fmt"
	"strings"
)

// Track changes in the transaction that made them, including recovery, bulk
// SQL and other connections. No Turn backfill or per-write aggregation.
// Seed one key per existing task from the tasks primary key once. Only a
// new task needs a fresh generation, even when a deleted ID is reused.
func (s *Store) migrateTaskUsageVersions(ctx context.Context) error {
	var applied bool
	if err := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=215)").Scan(&applied); err != nil || applied {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `CREATE TABLE task_usage_versions (
		generation INTEGER PRIMARY KEY AUTOINCREMENT,
		scope TEXT NOT NULL UNIQUE,
		revision INTEGER NOT NULL DEFAULT 0
	);
	INSERT INTO task_usage_versions(scope) VALUES('snapshots'),('models');
	INSERT INTO task_usage_versions(scope) SELECT 'task:'||id FROM tasks`); err != nil {
		return err
	}
	for _, trigger := range usageTriggers {
		if _, err := tx.ExecContext(ctx, "CREATE TRIGGER "+trigger); err != nil {
			return fmt.Errorf("create %s: %w", strings.Fields(trigger)[0], err)
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations(version,applied_at) VALUES(215,strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return err
	}
	return tx.Commit()
}

const (
	usageBump      = `UPDATE task_usage_versions SET revision=revision+1 WHERE scope=`
	usageNewTask   = usageBump + `'task:'||NEW.task_id; `
	usageOldTask   = usageBump + `'task:'||OLD.task_id; `
	usageMovedTask = usageBump + `'task:'||OLD.task_id AND OLD.task_id<>NEW.task_id; `
	// Two-element IN lists compile to comparisons. A single four-element IN
	// builds a transient index for every row of a bulk import.
	usageSettledNew = `(NEW.status IN ('succeeded','failed') OR NEW.status IN ('interrupted','blocked'))`
	usageSettledOld = `(OLD.status IN ('succeeded','failed') OR OLD.status IN ('interrupted','blocked'))`
	usageSnapshot   = usageBump + `'snapshots'; `
	usageModel      = usageBump + `'models'; `
)

// Keep the triggers cheap on the active Turn and on task deletion. A cascade
// has already removed its parent, and task_usage_delete removes the one key.
var usageTriggers = []string{
	`task_usage_insert AFTER INSERT ON tasks BEGIN INSERT INTO task_usage_versions(scope) VALUES('task:'||NEW.id); END`,
	`task_usage_delete AFTER DELETE ON tasks BEGIN DELETE FROM task_usage_versions WHERE scope='task:'||OLD.id; END`,

	`task_usage_turn_insert AFTER INSERT ON turns WHEN ` + usageSettledNew + ` BEGIN ` + usageNewTask + `END`,
	`task_usage_turn_delete AFTER DELETE ON turns WHEN ` + usageSettledOld + `
		AND EXISTS(SELECT 1 FROM tasks WHERE id=OLD.task_id) BEGIN ` + usageOldTask + `END`,
	`task_usage_turn_update AFTER UPDATE OF id,task_id,agent_id,sequence,status,backend_session_id,
		runtime_config_snapshot_id,usage_json,started_at,first_event_at,backend_finished_at ON turns
		WHEN ` + usageSettledOld + ` OR ` + usageSettledNew + `
		BEGIN ` + usageNewTask + usageMovedTask + `END`,

	`task_usage_session_insert AFTER INSERT ON backend_sessions BEGIN ` + usageNewTask + `END`,
	`task_usage_session_delete AFTER DELETE ON backend_sessions WHEN EXISTS(SELECT 1 FROM tasks WHERE id=OLD.task_id)
		BEGIN ` + usageOldTask + `END`,
	`task_usage_session_update AFTER UPDATE OF id,task_id,agent_id,backend,model_id,context_usage_json ON backend_sessions
		WHEN (OLD.id,OLD.task_id,OLD.agent_id,OLD.backend,OLD.model_id,OLD.context_usage_json)
		IS NOT (NEW.id,NEW.task_id,NEW.agent_id,NEW.backend,NEW.model_id,NEW.context_usage_json)
		BEGIN ` + usageNewTask + usageMovedTask + `END`,

	// Frozen snapshots are normally inserted before any Turn can name them.
	// Only changes to referenced metadata invalidate existing results. v214
	// indexes this existence check, even for large shared snapshots.
	`task_usage_snapshot_insert AFTER INSERT ON runtime_config_snapshots
		WHEN EXISTS(SELECT 1 FROM turns WHERE runtime_config_snapshot_id=NEW.id) BEGIN ` + usageSnapshot + `END`,
	`task_usage_snapshot_delete AFTER DELETE ON runtime_config_snapshots
		WHEN EXISTS(SELECT 1 FROM turns WHERE runtime_config_snapshot_id=OLD.id) BEGIN ` + usageSnapshot + `END`,
	`task_usage_snapshot_update AFTER UPDATE OF id,backend,model_id,wire_model ON runtime_config_snapshots
		WHEN (OLD.id,OLD.backend,OLD.model_id,OLD.wire_model) IS NOT (NEW.id,NEW.backend,NEW.model_id,NEW.wire_model)
		AND EXISTS(SELECT 1 FROM turns WHERE runtime_config_snapshot_id IN (OLD.id,NEW.id)) BEGIN ` + usageSnapshot + `END`,

	// Display names and wire names are read by detail only.
	`task_usage_model_insert AFTER INSERT ON models BEGIN ` + usageModel + `END`,
	`task_usage_model_delete AFTER DELETE ON models BEGIN ` + usageModel + `END`,
	`task_usage_model_update AFTER UPDATE OF id,display_name,wire_model ON models
		WHEN (OLD.id,OLD.display_name,OLD.wire_model) IS NOT (NEW.id,NEW.display_name,NEW.wire_model)
		BEGIN ` + usageModel + `END`,
}
