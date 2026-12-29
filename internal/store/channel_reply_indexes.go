package store

import "context"

// Keep the JSON expressions identical in the partial indexes and their
// lookups. Legacy malformed payloads must not prevent an upgrade.
const (
	channelInboxReceiptSQL      = `CASE WHEN json_valid(payload_json) THEN json_extract(payload_json,'$.channel_receipt_id') END`
	channelInboxReceiptFilter   = `(` + channelInboxReceiptSQL + `)=? AND (` + channelInboxReceiptSQL + `) IS NOT NULL`
	channelBotConversationSQL   = `CASE WHEN json_valid(payload_json) THEN json_extract(payload_json,'$.channel_context.conversation_id') END`
	channelBotDialoguePredicate = `category='chat' AND kind='user_message' AND (` + channelBotConversationSQL + `) IS NOT NULL`
)

func (s *Store) migrateChannelReplyIndexes(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var applied bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=219)`).Scan(&applied); err != nil || applied {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		CREATE INDEX IF NOT EXISTS idx_agent_inbox_channel_receipt
			ON agent_inbox(task_id,(`+channelInboxReceiptSQL+`),sequence DESC)
			WHERE (`+channelInboxReceiptSQL+`) IS NOT NULL;
		CREATE INDEX IF NOT EXISTS idx_conversation_channel_dialogue
			ON conversation_items(task_id,(`+channelBotConversationSQL+`),sequence DESC)
			WHERE `+channelBotDialoguePredicate+`;
		INSERT INTO schema_migrations(version,applied_at) VALUES(219,strftime('%Y-%m-%dT%H:%M:%fZ','now'));`); err != nil {
		return err
	}
	return tx.Commit()
}
