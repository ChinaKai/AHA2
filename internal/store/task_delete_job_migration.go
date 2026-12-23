package store

import "context"

// Deleting a Task cascades through many tables. SQLite looks up the child rows
// of every deleted parent row by the foreign key columns, and without an index
// that lookup reads the whole child table. agent_inbox(round_id) alone was one
// full scan per deleted Round, which held the writer for minutes on a large
// database. The new table records the progress of a background batch delete.
func (s *Store) migrateTaskDeleteJobs(ctx context.Context) error {
	var applied bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=214)`).Scan(&applied); err != nil || applied {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `
		CREATE INDEX IF NOT EXISTS idx_agent_inbox_round ON agent_inbox(round_id);
		CREATE INDEX IF NOT EXISTS idx_channel_delivery_source_event ON channel_delivery_outbox(source_event_sequence);
		CREATE INDEX IF NOT EXISTS idx_channel_delivery_replay_of ON channel_delivery_outbox(replay_of_id) WHERE replay_of_id IS NOT NULL;
		CREATE INDEX IF NOT EXISTS idx_channel_delivery_subscription ON channel_delivery_outbox(subscription_id) WHERE subscription_id IS NOT NULL;
		CREATE INDEX IF NOT EXISTS idx_channel_subscriptions_source_task ON channel_subscriptions(source_task_id);
		CREATE INDEX IF NOT EXISTS idx_channel_subscriptions_route ON channel_subscriptions(route_id);
		CREATE INDEX IF NOT EXISTS idx_channel_group_listening_route ON channel_group_listening(route_id);
		CREATE INDEX IF NOT EXISTS idx_channel_handoffs_created_task ON channel_handoffs(created_task_id);
		CREATE INDEX IF NOT EXISTS idx_agent_session_handoffs_source_session ON agent_session_handoffs(source_backend_session_id);
		CREATE INDEX IF NOT EXISTS idx_mail_deliveries_replay_of ON mail_deliveries(replay_of_id);
		CREATE INDEX IF NOT EXISTS idx_build_artifacts_attachment ON build_artifacts(attachment_id);
		CREATE INDEX IF NOT EXISTS idx_browser_tabs_task ON browser_tabs(task_id);
		CREATE INDEX IF NOT EXISTS idx_tasks_runtime_snapshot ON tasks(runtime_config_snapshot_id);
		CREATE INDEX IF NOT EXISTS idx_task_agents_runtime_snapshot ON task_agents(runtime_config_snapshot_id);
		CREATE INDEX IF NOT EXISTS idx_turns_runtime_snapshot ON turns(runtime_config_snapshot_id);
		CREATE TABLE IF NOT EXISTS task_delete_jobs (
			id TEXT PRIMARY KEY,
			owner_id TEXT NOT NULL,
			project_id TEXT NOT NULL,
			status TEXT NOT NULL CHECK(status IN ('running','completed','failed')),
			total INTEGER NOT NULL,
			deleted INTEGER NOT NULL DEFAULT 0,
			failed INTEGER NOT NULL DEFAULT 0,
			cleanup_failed INTEGER NOT NULL DEFAULT 0,
			error TEXT NOT NULL DEFAULT '',
			failures_json TEXT NOT NULL DEFAULT '[]',
			started_at TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			finished_at TEXT NOT NULL DEFAULT ''
		);
		CREATE UNIQUE INDEX IF NOT EXISTS idx_task_delete_jobs_running ON task_delete_jobs(status) WHERE status='running';
		INSERT OR IGNORE INTO schema_migrations(version,applied_at) VALUES(214,strftime('%Y-%m-%dT%H:%M:%fZ','now'));`); err != nil {
		return err
	}
	return tx.Commit()
}
