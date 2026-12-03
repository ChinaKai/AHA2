package store

import (
	"context"
	"database/sql"
	"time"
)

// Refresh default sessions in place so group policy, receipt history, members
// and delivery links stay attached to the same external conversation. Wait for
// the winning Turn's round to settle so its final reply has been queued.
func refreshChannelRuntimeSessionsTx(ctx context.Context, tx *sql.Tx, instanceID, projectID string, at time.Time) error {
	rows, err := tx.QueryContext(ctx, `
		SELECT c.id, EXISTS (
			SELECT 1 FROM turns t LEFT JOIN task_rounds round ON round.id=t.round_id
			WHERE (t.status IN ('queued','preparing','starting','running','waiting')
			    OR (t.status='succeeded' AND round.status IN ('running','waiting')))
			AND (t.task_id=c.host_task_id OR t.task_id IN (
				SELECT r.target_task_id FROM channel_task_routes r
				WHERE r.conversation_id=c.id AND r.state='active'
			))
		) FROM channel_conversations c
		JOIN channel_endpoints e ON e.id=c.endpoint_id
		WHERE c.instance_id=? AND c.status='active' AND e.kind IN ('assistant_dm','group_digital_human')
			AND NOT EXISTS (
				SELECT 1 FROM channel_task_routes r JOIN tasks t ON t.id=r.target_task_id
				WHERE r.conversation_id=c.id AND r.state='active' AND t.project_id<>?
			)`, instanceID, projectID)
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var id string
		var active bool
		if err := rows.Scan(&id, &active); err != nil {
			rows.Close()
			return err
		}
		if active {
			rows.Close()
			return ErrActiveTurn
		}
		ids = append(ids, id)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, id := range ids {
		if err := detachChannelRuntimeSessionTx(ctx, tx, id, at); err != nil {
			return err
		}
	}
	return nil
}

func detachChannelRuntimeSessionTx(ctx context.Context, tx *sql.Tx, conversationID string, at time.Time) error {
	stamp := timeString(at)
	for _, statement := range []string{
		`UPDATE channel_subscriptions SET state='closed',updated_at=?
			WHERE conversation_id=? AND kind IN ('conversation_host','task_route') AND state='active'`,
		`UPDATE channel_task_routes SET state='exited',revision=revision+1,exited_at=?,exit_reason='runtime workspace changed'
			WHERE conversation_id=? AND state='active'`,
		`UPDATE channel_sessions SET status='closed',closed_at=? WHERE conversation_id=? AND status='active'`,
		`UPDATE channel_conversations SET host_task_id=NULL,updated_at=? WHERE id=?`,
	} {
		if _, err := tx.ExecContext(ctx, statement, stamp, conversationID); err != nil {
			return err
		}
	}
	return nil
}
