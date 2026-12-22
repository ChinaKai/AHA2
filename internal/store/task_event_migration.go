package store

import "context"

// Events are polymorphic. Give just the task aggregate the same lifetime as
// messages, including deletes during channel retirement. Reject late
// writers in the insert itself so they cannot publish a nonexistent sequence.
func (s *Store) migrateTaskEvents(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var applied bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=213)").Scan(&applied); err != nil || applied {
		return err
	}

	// Only an exact local deletion audit is evidence. Do not infer ownership
	// from missing parents, sync tombstone suffixes, payload text or short codes.
	// Preserve ambiguous legacy links to another task's messages or inbox.
	_, err = tx.ExecContext(ctx, `
 CREATE TRIGGER task_delete_events AFTER DELETE ON tasks BEGIN
   DELETE FROM events WHERE aggregate_type='task' AND aggregate_id=OLD.id;
 END;
 CREATE TRIGGER task_event_parent BEFORE INSERT ON events
 WHEN NEW.aggregate_type='task' AND NOT EXISTS(SELECT 1 FROM tasks WHERE id=NEW.aggregate_id)
 BEGIN
   SELECT RAISE(ABORT,'task event has no parent');
 END;

 CREATE TEMP TABLE deleted_task_ids(id TEXT PRIMARY KEY);
 INSERT INTO deleted_task_ids
 SELECT DISTINCT a.resource_id FROM audit_events a
 WHERE a.action='task.delete' AND a.resource_type='task'
   AND trim(a.resource_id)<>'' AND trim(a.resource_id)=a.resource_id AND a.resource_id NOT GLOB 'remote_*'
   AND NOT EXISTS(SELECT 1 FROM tasks WHERE id=a.resource_id)
   AND NOT EXISTS(SELECT 1 FROM sync_remote_task_objects WHERE object_type='task' AND task_id=a.resource_id);
 DELETE FROM deleted_task_ids AS d
 WHERE EXISTS(SELECT 1 FROM messages m JOIN turns t ON t.input_message_id=m.id WHERE m.task_id=d.id AND t.task_id<>d.id)
    OR EXISTS(SELECT 1 FROM messages m JOIN task_rounds r ON r.input_message_id=m.id WHERE m.task_id=d.id AND r.task_id<>d.id)
    OR EXISTS(SELECT 1 FROM task_rounds r JOIN agent_inbox i ON i.round_id=r.id WHERE r.task_id=d.id AND i.task_id<>d.id);
 DELETE FROM events WHERE aggregate_type='task' AND aggregate_id IN (SELECT id FROM deleted_task_ids);
 DELETE FROM conversation_items WHERE task_id IN (SELECT id FROM deleted_task_ids);
 DELETE FROM turns WHERE task_id IN (SELECT id FROM deleted_task_ids);
 DELETE FROM task_rounds WHERE task_id IN (SELECT id FROM deleted_task_ids);
 DELETE FROM messages WHERE task_id IN (SELECT id FROM deleted_task_ids);
 DROP TABLE deleted_task_ids;
 INSERT INTO schema_migrations(version,applied_at) VALUES(213,strftime('%Y-%m-%dT%H:%M:%fZ','now'));`)
	if err != nil {
		return err
	}
	return tx.Commit()
}
