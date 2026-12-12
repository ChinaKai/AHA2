package store

import "context"

func (s *Store) migrateTurnCloseoutIndexes(ctx context.Context) error {
	var applied bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=193)`).Scan(&applied); err != nil || applied {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `
		CREATE INDEX IF NOT EXISTS idx_messages_assistant_turn
			ON messages(task_id,turn_id,created_at,id) WHERE role='assistant' AND turn_id<>'';
		CREATE INDEX IF NOT EXISTS idx_turns_input_message ON turns(input_message_id);
		CREATE INDEX IF NOT EXISTS idx_rounds_input_message ON task_rounds(input_message_id);
		CREATE INDEX IF NOT EXISTS idx_conversation_channel_receipt
			ON conversation_items(task_id,(`+channelStatusReceiptSQL+`),sequence DESC)
			WHERE (`+channelStatusReceiptSQL+`) IS NOT NULL;
		CREATE INDEX IF NOT EXISTS idx_agent_inbox_pending_task
			ON agent_inbox(task_id) WHERE status='pending';
		CREATE INDEX IF NOT EXISTS idx_collaboration_batches_open_round
			ON collaboration_batches(round_id) WHERE status<>'consumed';
		INSERT OR IGNORE INTO schema_migrations(version,applied_at) VALUES(193,strftime('%Y-%m-%dT%H:%M:%fZ','now'));`); err != nil {
		return err
	}
	return tx.Commit()
}
