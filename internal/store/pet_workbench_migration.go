package store

import "context"

func (s *Store) migratePetWorkbenchIndexes(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var applied bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=190)`).Scan(&applied); err != nil || applied {
		return err
	}
	// Only the pet's started Main Turns need the NOOP expression and token
	// projection in their index. This keeps the window read off the wide table.
	if _, err := tx.ExecContext(ctx, `
		CREATE INDEX IF NOT EXISTS idx_conversation_pet_delegate
			ON conversation_items(task_id, sequence DESC) WHERE `+petTaskMessagePredicate+`;
		CREATE INDEX IF NOT EXISTS idx_turns_finished_at
			ON turns(rtrim(finished_at,'Z'), task_id) WHERE finished_at<>'';
		CREATE INDEX IF NOT EXISTS idx_turns_task_finished_at
			ON turns(task_id, rtrim(finished_at,'Z') DESC) WHERE finished_at<>'';
		CREATE INDEX IF NOT EXISTS idx_turns_pet_insights
			ON turns(task_id, agent_id, rtrim(started_at,'Z'), sequence, id,
				backend_session_id, runtime_config_snapshot_id, (`+petMainTurnIsNoop+`), usage_json)
			WHERE `+petMainTurnWindowPredicate+`;
		INSERT INTO schema_migrations(version,applied_at) VALUES(190,strftime('%Y-%m-%dT%H:%M:%fZ','now'));`); err != nil {
		return err
	}
	return tx.Commit()
}
