package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// Window reads for the pet workbench "last 7 days" block. Every query bounds
// its rows in SQL by a [from, to) time window, so the work is proportional to
// the rows inside the window rather than to the whole table.

// The window queries are constants so the store tests can EXPLAIN them.
const (
	petEventCountQuery = `SELECT COUNT(*) FROM pet_events WHERE at>=? AND at<? AND kind=?`

	petApprovalWindowCountsQuery = `SELECT kind,status,COUNT(*) FROM pet_approvals
		WHERE created_at>=? AND created_at<?
		GROUP BY kind,status ORDER BY kind,status`

	petMainTurnWindowPredicate = `task_id='` + domain.PetTaskID + `' AND agent_id='main' AND started_at<>''`

	// SQLite otherwise favors the smaller started_at index, which has to
	// look up each wide Turn row for its result and usage.
	petMainTurnWindowFilter = ` FROM turns INDEXED BY idx_turns_pet_insights WHERE ` + petMainTurnWindowPredicate + `
		AND rtrim(started_at,'Z')>=rtrim(?,'Z') AND rtrim(started_at,'Z')<rtrim(?,'Z')`

	petMainTurnIsNoop = `CASE WHEN UPPER(SUBSTR(LTRIM(result, ' '||char(9)||char(10)||char(13)),1,4))='NOOP' THEN 1 ELSE 0 END`

	petMainTurnWindowCountQuery = `SELECT COUNT(*),COALESCE(SUM(` + petMainTurnIsNoop + `),0)` + petMainTurnWindowFilter

	petMainTurnWindowQuery = `SELECT ` + turnTokenUsageColumns + `,` + petMainTurnIsNoop +
		petMainTurnWindowFilter + ` ORDER BY sequence`
)

func (s *Store) migratePetInsightsIndexes(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var applied bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=178)`).Scan(&applied); err != nil || applied {
		return err
	}
	// Strip the UTC suffix so whole-second timestamps sort before timestamps
	// with a fraction in the same second. Leave wide Turn payloads out of the
	// index: only rows in the selected window need a table lookup.
	// Include the event type in the partial index so the count is covered.
	if _, err := tx.ExecContext(ctx, `
		CREATE INDEX IF NOT EXISTS idx_pet_silent_inspection_task_at
			ON events(aggregate_type, aggregate_id, rtrim(occurred_at,'Z'), type)
			WHERE type='pet_silent_inspection';
		CREATE INDEX IF NOT EXISTS idx_turns_agent_started_at
			ON turns(task_id, agent_id, rtrim(started_at,'Z')) WHERE started_at<>'';
		CREATE INDEX IF NOT EXISTS idx_agent_inbox_task_batch_source
			ON agent_inbox(task_id, batch_id, source_kind);
		INSERT INTO schema_migrations(version,applied_at) VALUES(178,strftime('%Y-%m-%dT%H:%M:%fZ','now'));`); err != nil {
		return err
	}
	return tx.Commit()
}

func petActionEventsQuery(kinds int) string {
	return `SELECT kind,detail FROM pet_events
		WHERE at>=? AND at<? AND actor=? AND kind IN (` + placeholders(kinds) + `)`
}

// PetActionEvent is the part of a pet event the insights count needs.
type PetActionEvent struct {
	Kind   string
	Detail string
}

// ListPetActionEventsInWindow returns events by the given actor whose kind is
// one of kinds and whose time is in [from, to). pet_events has an index on
// `at`, so this is a range scan over the window.
func (s *Store) ListPetActionEventsInWindow(ctx context.Context, actor string, kinds []string, from, to time.Time) ([]PetActionEvent, error) {
	if len(kinds) == 0 {
		return []PetActionEvent{}, nil
	}
	args := []any{timeString(from), timeString(to), actor}
	for _, kind := range kinds {
		args = append(args, kind)
	}
	rows, err := s.db.QueryContext(ctx, petActionEventsQuery(len(kinds)), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []PetActionEvent{}
	for rows.Next() {
		var item PetActionEvent
		if err := rows.Scan(&item.Kind, &item.Detail); err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	return result, rows.Err()
}

// CountPetEventsInWindow counts events of one kind in [from, to).
func (s *Store) CountPetEventsInWindow(ctx context.Context, kind string, from, to time.Time) (int, error) {
	var count int
	err := s.db.QueryRowContext(ctx, petEventCountQuery, timeString(from), timeString(to), kind).Scan(&count)
	return count, err
}

// PetApprovalCountsInWindow groups approvals created in [from, to) by kind and
// status. pet_approvals has no index that starts with created_at
// (idx_pet_approvals_status leads with status), so SQLite scans the table;
// the table holds the pet's requests and stays small. Adding an index is a
// schema change and is left out on purpose.
func (s *Store) PetApprovalCountsInWindow(ctx context.Context, from, to time.Time) ([]domain.PetApprovalCount, error) {
	rows, err := s.db.QueryContext(ctx, petApprovalWindowCountsQuery, timeString(from), timeString(to))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	counts := []domain.PetApprovalCount{}
	for rows.Next() {
		var item domain.PetApprovalCount
		if err := rows.Scan(&item.Kind, &item.Status, &item.Count); err != nil {
			return nil, err
		}
		counts = append(counts, item)
	}
	return counts, rows.Err()
}

// PetTurnWindowCounts is the wake-up count for one Task's Main Agent Turns
// that started in a window.
type PetTurnWindowCounts struct {
	Started int
	Noop    int
}

// PetMainTurnsStartedInWindow counts the pet's Main Agent Turns that started in
// [from, to) and how many replied with NOOP. The NOOP count is only meaningful
// for legacy Turns from before per-item scheduling (see PetWorkLegacyBoundary). When requested, the same read
// returns partial Turns for the token counter, ordered by sequence.
func (s *Store) PetMainTurnsStartedInWindow(ctx context.Context, from, to time.Time, includeUsage bool) (PetTurnWindowCounts, []domain.Turn, error) {
	var counts PetTurnWindowCounts
	args := []any{timeString(from), timeString(to)}
	if !includeUsage {
		err := s.db.QueryRowContext(ctx, petMainTurnWindowCountQuery, args...).Scan(&counts.Started, &counts.Noop)
		return counts, nil, err
	}
	rows, err := s.db.QueryContext(ctx, petMainTurnWindowQuery, args...)
	if err != nil {
		return counts, nil, err
	}
	defer rows.Close()
	result := []domain.Turn{}
	for rows.Next() {
		var item domain.Turn
		var usage string
		var isNoop bool
		if err := rows.Scan(&item.ID, &item.TaskID, &item.Sequence, &item.BackendSessionID, &item.RuntimeConfigSnapshotID, &usage, &isNoop); err != nil {
			return PetTurnWindowCounts{}, nil, err
		}
		counts.Started++
		if isNoop {
			counts.Noop++
		}
		item.Usage = decodeJSON(usage, map[string]any{})
		result = append(result, item)
	}
	if err := rows.Err(); err != nil {
		return PetTurnWindowCounts{}, nil, err
	}
	return counts, result, nil
}

// PetLastReply is the latest finished Main Agent Turn of a Task, with whether
// the inbox batch it answered contained a server wake.
type PetLastReply struct {
	TurnID     string
	BatchID    string
	Status     string
	Result     string
	StartedAt  time.Time
	FinishedAt time.Time
	// FromWake is true when the batch the Turn consumed held at least one
	// pet_wake inbox item. Mixed is true when the same batch also held a
	// message from someone else (the Owner, a channel, the pet's delegate).
	FromWake bool
	Mixed    bool
}

// LatestFinishedMainTurnAt also includes turns that ended without a reply.
func (s *Store) LatestFinishedMainTurnAt(ctx context.Context, taskID string) (time.Time, error) {
	var finished string
	err := s.db.QueryRowContext(ctx, `
		SELECT finished_at FROM turns
		WHERE task_id=? AND agent_id='main' AND finished_at<>''
		ORDER BY rtrim(finished_at,'Z') DESC LIMIT 1`, taskID).Scan(&finished)
	return parseTime(finished), err
}

// LatestFinishedMainTurnReply returns the Task's most recent Main Agent Turn
// that has finished (finished_at set), plus the source kinds of the inbox
// batch it consumed. Only Turns with a non-empty result are considered:
// a Turn that failed before replying has nothing to show. When wakeOnly is
// true the newest such Turn whose batch held a pet_wake item is returned
// instead. sql.ErrNoRows means there is none.
func (s *Store) LatestFinishedMainTurnReply(ctx context.Context, taskID string, wakeOnly bool) (PetLastReply, error) {
	query := `
		WITH latest AS (
			SELECT t.id,t.status,t.result,t.started_at,t.finished_at,t.task_id,t.inbox_batch_id
			FROM turns t
			WHERE t.task_id=? AND t.agent_id='main' AND t.finished_at<>'' AND TRIM(t.result)<>''`
	args := []any{taskID}
	if wakeOnly {
		query += ` AND t.inbox_batch_id<>'' AND EXISTS(SELECT 1 FROM agent_inbox i WHERE i.batch_id=t.inbox_batch_id AND i.task_id=t.task_id AND i.source_kind=?)`
		args = append(args, domain.PetWakeSourceKind)
	}
	query += `
			ORDER BY t.sequence DESC LIMIT 1
		)
		SELECT t.id,t.inbox_batch_id,t.status,t.result,t.started_at,t.finished_at,
		       EXISTS(SELECT 1 FROM agent_inbox i WHERE t.inbox_batch_id<>'' AND i.batch_id=t.inbox_batch_id AND i.task_id=t.task_id AND i.source_kind=?),
		       EXISTS(SELECT 1 FROM agent_inbox i WHERE t.inbox_batch_id<>'' AND i.batch_id=t.inbox_batch_id AND i.task_id=t.task_id AND i.source_kind<>?)
		FROM latest t`
	args = append(args, domain.PetWakeSourceKind, domain.PetWakeSourceKind)
	var reply PetLastReply
	var started, finished string
	var fromWake, mixed int
	err := s.db.QueryRowContext(ctx, query, args...).Scan(&reply.TurnID, &reply.BatchID, &reply.Status, &reply.Result, &started, &finished, &fromWake, &mixed)
	if err != nil {
		return PetLastReply{}, err
	}
	reply.StartedAt, reply.FinishedAt = parseTime(started), parseTime(finished)
	reply.FromWake = fromWake != 0
	reply.Mixed = reply.FromWake && mixed != 0
	return reply, nil
}

// IsNoRows reports a missing row from the helpers above without making
// callers import database/sql.
func IsNoRows(err error) bool {
	return errors.Is(err, sql.ErrNoRows)
}

// ListPetEventsByKind returns the newest events of one kind in any status.
func (s *Store) ListPetEventsByKind(ctx context.Context, kind string, limit int) ([]domain.PetEvent, error) {
	if limit <= 0 || limit > 1000 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id,at,device_id,actor,kind,page,detail,status FROM pet_events
		WHERE kind=? ORDER BY at DESC,id DESC LIMIT ?`, kind, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []domain.PetEvent{}
	for rows.Next() {
		var item domain.PetEvent
		var at string
		if err := rows.Scan(&item.ID, &at, &item.DeviceID, &item.Actor, &item.Kind, &item.Page, &item.Detail, &item.Status); err != nil {
			return nil, err
		}
		item.At = parseTime(at)
		result = append(result, item)
	}
	return result, rows.Err()
}
