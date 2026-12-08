package store

import (
	"context"
	"fmt"
)

// turnInboxSequences takes SQL expressions for the Task, agent, batch and Turn.
// Select row identities first so both branches can use their indexes without
// copying wide inbox payloads into the UNION or counting a row twice.
// Pin the indexes because SQLite can prefer the Task/agent index for the
// ordered merge, which would read the entire inbox history of that agent.
func turnInboxSequences(task, agent, batch, turn string) string {
	return fmt.Sprintf(`
		SELECT sequence FROM agent_inbox INDEXED BY idx_agent_inbox_task_batch_source
		WHERE task_id=%[1]s AND target_agent_id=%[2]s AND batch_id=%[3]s AND batch_id<>''
		UNION
		SELECT sequence FROM agent_inbox INDEXED BY idx_agent_inbox_live_delivery
		WHERE task_id=%[1]s AND target_agent_id=%[2]s AND delivered_turn_id=%[4]s AND delivered_turn_id<>''`,
		task, agent, batch, turn)
}

var turnInboxScope = turnInboxSequences("?1", "?2", "?3", "?4")

func (s *Store) migrateInboxLookupIndexes(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var applied bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=183)`).Scan(&applied); err != nil || applied {
		return err
	}
	// Batch-only reads have no task_id for the existing task/batch index.
	// The newer-input check needs a sequence range independently of status.
	if _, err := tx.ExecContext(ctx, `
		CREATE INDEX IF NOT EXISTS idx_agent_inbox_batch ON agent_inbox(batch_id);
		CREATE INDEX IF NOT EXISTS idx_agent_inbox_agent_sequence ON agent_inbox(task_id,target_agent_id,sequence);
		INSERT INTO schema_migrations(version,applied_at) VALUES(183,strftime('%Y-%m-%dT%H:%M:%fZ','now'));`); err != nil {
		return err
	}
	return tx.Commit()
}
