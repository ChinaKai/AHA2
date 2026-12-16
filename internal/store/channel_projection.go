package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// ChannelProjection contains only the semantic whitelist, never raw Web data.
type ChannelProjection struct {
	Source      domain.ChannelSourceEvent
	CoalesceKey string
}

// For execution updates the event itself is the publication boundary. Final
// replies and status changes stage their projection in the business write.
func (s *Store) AppendEventWithChannel(ctx context.Context, event domain.Event, p *ChannelProjection) (int64, error) {
	if p == nil {
		return s.AppendEvent(ctx, event)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	seq, err := appendEvent(ctx, tx, event)
	if err != nil {
		return 0, err
	}
	if err := stageChannelTx(ctx, tx, event.AggregateID, p); err != nil {
		return 0, err
	}
	return seq, tx.Commit()
}

func stageChannelTx(ctx context.Context, tx *sql.Tx, taskID string, p *ChannelProjection) error {
	if p == nil {
		return nil
	}
	source := p.Source
	if taskID != source.TaskID || source.ID == "" {
		return errors.New("invalid channel projection scope")
	}
	switch {
	case source.EventType == "agent_reply":
		attachments, err := turnOutputAttachments(ctx, tx, taskID, source.TurnID)
		if err != nil {
			return err
		}
		if len(attachments) > 0 {
			source.SemanticPayload["attachments"] = attachments
		}
	case source.EventClass == "status":
		var code, title string
		if err := tx.QueryRowContext(ctx, `SELECT code,title FROM tasks WHERE id=?`, taskID).Scan(&code, &title); err != nil {
			return err
		}
		source.SemanticPayload["task_code"] = code
		source.SemanticPayload["task_title"] = title
	}
	targets, err := channelTargetsTx(ctx, tx, source, "")
	if err != nil {
		return err
	}
	payload, err := json.Marshal(source)
	if err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO pending_channel_projections(id,task_id,source_key,source_json,coalesce_key,targets_json) VALUES(?,?,?,?,?,?)`,
		source.ID, taskID, source.SourceKey, string(payload), p.CoalesceKey, encodeJSON(targets))
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return errors.New("channel projection was not staged")
	}
	return nil
}

func (s *Store) PendingChannelProjectionIDs(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM pending_channel_projections ORDER BY sequence`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

type channelProjectionBlocked struct {
	priorID  string
	sequence int64
}

func (e *channelProjectionBlocked) Error() string {
	return fmt.Sprintf("earlier channel projection pending before %d", e.sequence)
}

// RetryPendingChannel lets a delayed live retry advance its own blockers,
// even after their independent timers ran out. Each check releases the
// writer before the next attempt. A failed write ends this pass immediately.
func (s *Store) RetryPendingChannel(ctx context.Context, id string) error {
	// Allow eight direct predecessors (a check and a write each) and the
	// requested item. Indirect blockers share the same budget and deadline.
	const maxSteps = 2*8 + 1
	next := id
	for range maxSteps {
		err := s.ProjectPendingChannel(ctx, next)
		if blocked, ok := err.(*channelProjectionBlocked); ok {
			next = blocked.priorID
			continue
		}
		if err != nil || next == id {
			return err
		}
		next = id
	}
	return errors.New("channel projection retry step limit reached")
}

// ProjectPendingChannel consumes one snapshot. BEGIN IMMEDIATE serializes a
// live publisher, online retries and startup. The delete commits with all
// parts, route cards and cursors, or none of them do.
func (s *Store) ProjectPendingChannel(ctx context.Context, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var seq int64
	var payload, key, raw string
	err = tx.QueryRowContext(ctx, `SELECT sequence,source_json,coalesce_key,targets_json FROM pending_channel_projections WHERE id=?`, id).Scan(&seq, &payload, &key, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var source domain.ChannelSourceEvent
	if err := json.Unmarshal([]byte(payload), &source); err != nil {
		return err
	}
	var frozen []channelTarget
	if err := json.Unmarshal([]byte(raw), &frozen); err != nil {
		return err
	}
	// A slow write must not patch an older payload onto a newer pending
	// message. Distinct conversations with unrelated streams can progress.
	var prior sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT (
		SELECT p.id FROM pending_channel_projections p WHERE p.sequence<? AND
		(p.source_key=? OR EXISTS(
			SELECT 1 FROM json_each(p.targets_json) a JOIN json_each(?) b
			  ON json_extract(a.value,'$.ConversationID')=json_extract(b.value,'$.ConversationID')
		)) ORDER BY p.sequence LIMIT 1)`, seq, source.SourceKey, raw).Scan(&prior); err != nil {
		return err
	}
	if prior.Valid {
		return &channelProjectionBlocked{priorID: prior.String, sequence: seq}
	}
	if len(frozen) > 0 {
		current, err := channelTargetsTx(ctx, tx, source, raw)
		if err != nil {
			return err
		}
		// Intersect with the original scope. Bot history may grow while
		// offline. Keep the original count, but never change the decision.
		allowed := make(map[channelTarget]bool, len(current))
		for _, item := range current {
			item.BotTurns = 0
			allowed[item] = true
		}
		kept := frozen[:0]
		for _, item := range frozen {
			match := item
			match.BotTurns = 0
			if allowed[match] {
				kept = append(kept, item)
			}
		}
		frozen = kept
	}
	if err := projectChannelTx(ctx, tx, source, key, frozen); err != nil {
		return err
	}
	deleted, err := tx.ExecContext(ctx, `DELETE FROM pending_channel_projections WHERE id=?`, id)
	if err != nil {
		return err
	}
	if n, err := deleted.RowsAffected(); err != nil || n != 1 {
		return errors.New("channel projection was not consumed")
	}
	return tx.Commit()
}

// No history scan: old events carry no record of their original audience.
func (s *Store) migrateChannelProjections(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var applied bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=204)`).Scan(&applied); err != nil || applied {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS pending_channel_projections (
			sequence INTEGER PRIMARY KEY,
			id TEXT NOT NULL UNIQUE,
			task_id TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
			source_key TEXT NOT NULL,
			source_json TEXT NOT NULL,
			coalesce_key TEXT NOT NULL,
			targets_json TEXT NOT NULL
		);
		CREATE INDEX IF NOT EXISTS idx_pending_channel_task ON pending_channel_projections(task_id);
		INSERT INTO schema_migrations(version,applied_at) VALUES(204,strftime('%Y-%m-%dT%H:%M:%fZ','now'));`); err != nil {
		return err
	}
	return tx.Commit()
}
