package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

const backendSessionUsageVersion = 174
const backendSessionUsageBatch = 256

// Only terminal rows with an actual usage object belong in the summary. Keep
// the same predicate in the partial index and the projected usage queries.
const sessionUsageTurn = `backend_session_id<>'' AND status IN ('succeeded','failed','interrupted','blocked')
	AND CASE WHEN json_valid(usage_json) THEN json_type(usage_json)='object' AND json(usage_json)<>'{}' ELSE 0 END`

const backendSessionUsageSchema = `
CREATE TABLE IF NOT EXISTS backend_session_usage (
	task_id TEXT NOT NULL,
	agent_id TEXT NOT NULL,
	backend_session_id TEXT NOT NULL REFERENCES backend_sessions(id) ON DELETE CASCADE,
	input_tokens REAL NOT NULL,
	cached_input_tokens REAL NOT NULL,
	cache_read_input_tokens REAL NOT NULL,
	cache_write_tokens REAL NOT NULL,
	output_tokens REAL NOT NULL,
	reasoning_tokens REAL NOT NULL,
	reported_total_tokens REAL NOT NULL,
	total_tokens REAL NOT NULL,
	source_turn_sequence INTEGER,
	updated_at TEXT NOT NULL CHECK(updated_at<>''),
	backfill_cursor INTEGER,
	PRIMARY KEY(task_id,agent_id,backend_session_id)
) STRICT;
CREATE INDEX IF NOT EXISTS idx_backend_session_usage_session ON backend_session_usage(backend_session_id);
CREATE INDEX IF NOT EXISTS idx_turns_session_usage ON turns(task_id,agent_id,backend_session_id,sequence,usage_json)
	WHERE ` + sessionUsageTurn

type SessionUsage struct {
	domain.BackendSession
	Counters           domain.TokenUsage
	Total              float64
	SourceTurnSequence sql.NullInt64

	updatedAt string
	cursor    sql.NullInt64
}

const sessionUsageColumns = `u.input_tokens,u.cached_input_tokens,u.cache_read_input_tokens,u.cache_write_tokens,
	u.output_tokens,u.reasoning_tokens,u.reported_total_tokens,u.total_tokens,
	u.source_turn_sequence,u.updated_at,u.backfill_cursor`

const sessionUsageJoin = ` FROM backend_sessions b LEFT JOIN backend_session_usage u
	ON u.task_id=b.task_id AND u.agent_id=b.agent_id AND u.backend_session_id=b.id`

// Keep the parent metadata and summary in a single SQLite snapshot. Session
// status lives only on backend_sessions, so resets never copy or erase totals.
const sessionUsageSelect = `SELECT b.id,b.task_id,b.agent_id,b.workspace_id,b.backend,b.model_id,b.env_group_revision,
	b.codex_account_id,b.agy_account_id,b.claude_account_id,b.identity_context,b.provider_session_id,b.status,b.context_usage_json,b.created_at,b.last_used_at,
	` + sessionUsageColumns + sessionUsageJoin

func scanSessionUsage(scanner interface{ Scan(...any) error }) (SessionUsage, error) {
	var result SessionUsage
	var createdAt, lastUsedAt string
	err := result.scanUsage(scanner,
		&result.ID, &result.TaskID, &result.AgentID, &result.WorkspaceID, &result.Backend, &result.ModelID,
		&result.EnvGroupRevision, &result.CodexAccountID, &result.AgyAccountID, &result.ClaudeAccountID, &result.IdentityContext, &result.ProviderSession,
		&result.Status, &result.ContextUsageJSON, &createdAt, &lastUsedAt,
	)
	result.CreatedAt, result.LastUsedAt = parseTime(createdAt), parseTime(lastUsedAt)
	return result, err
}

// scanUsage reads sessionUsageColumns after the session fields selected by the caller.
func (u *SessionUsage) scanUsage(scanner interface{ Scan(...any) error }, sessionFields ...any) error {
	var updatedAt sql.NullString
	var input, cached, read, write, output, reasoning, reported, total sql.NullFloat64
	err := scanner.Scan(append(sessionFields,
		&input, &cached, &read, &write, &output, &reasoning, &reported, &total, &u.SourceTurnSequence, &updatedAt, &u.cursor,
	)...)
	u.Counters = domain.TokenUsage{
		Input: input.Float64, CachedInput: cached.Float64, CacheRead: read.Float64, CacheWrite: write.Float64,
		Output: output.Float64, Reasoning: reasoning.Float64, ReportedTotal: reported.Float64,
	}
	u.Total, u.updatedAt = total.Float64, updatedAt.String
	return err
}

func (u SessionUsage) valid() bool {
	// Repair older summaries where a context-only update hid a legacy snapshot.
	if domain.SessionSumsTurns(u.Backend) && !u.cursor.Valid && u.SourceTurnSequence.Valid && u.Total == 0 &&
		domain.ReadTokenUsage(decodeJSON(u.ContextUsageJSON, map[string]any{})).Total(u.Backend) > 0 {
		return false
	}
	return !parseTime(u.updatedAt).IsZero() && u.Total == u.Counters.Total(u.Backend) &&
		(!u.cursor.Valid || domain.SessionSumsTurns(u.Backend) && (!u.SourceTurnSequence.Valid || u.cursor.Int64 >= u.SourceTurnSequence.Int64))
}

func (u SessionUsage) ready() bool {
	return u.valid() && !u.cursor.Valid
}

func saveSessionUsage(ctx context.Context, tx *sql.Tx, u SessionUsage) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO backend_session_usage(task_id,agent_id,backend_session_id,input_tokens,cached_input_tokens,
			cache_read_input_tokens,cache_write_tokens,output_tokens,reasoning_tokens,reported_total_tokens,
			total_tokens,source_turn_sequence,updated_at,backfill_cursor)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(task_id,agent_id,backend_session_id) DO UPDATE SET
			input_tokens=excluded.input_tokens,cached_input_tokens=excluded.cached_input_tokens,
			cache_read_input_tokens=excluded.cache_read_input_tokens,cache_write_tokens=excluded.cache_write_tokens,
			output_tokens=excluded.output_tokens,reasoning_tokens=excluded.reasoning_tokens,
			reported_total_tokens=excluded.reported_total_tokens,total_tokens=excluded.total_tokens,
			source_turn_sequence=excluded.source_turn_sequence,updated_at=excluded.updated_at,
			backfill_cursor=excluded.backfill_cursor`,
		u.TaskID, u.AgentID, u.ID, u.Counters.Input, u.Counters.CachedInput, u.Counters.CacheRead, u.Counters.CacheWrite,
		u.Counters.Output, u.Counters.Reasoning, u.Counters.ReportedTotal, u.Counters.Total(u.Backend),
		u.SourceTurnSequence, timeString(time.Now()), u.cursor)
	return err
}

const selectSessionUsageTurns = `SELECT sequence,usage_json FROM turns INDEXED BY idx_turns_session_usage
	WHERE task_id=? AND agent_id=? AND backend_session_id=? AND ` + sessionUsageTurn

// rebuildSessionUsagePage processes one indexed page in the caller's write
// transaction. The accumulator and its cursor commit together.
func rebuildSessionUsagePage(ctx context.Context, tx *sql.Tx, u SessionUsage) (bool, error) {
	if !u.valid() || !u.cursor.Valid {
		u.SourceTurnSequence, u.Counters = sql.NullInt64{}, domain.TokenUsage{}
		u.cursor = sql.NullInt64{}
	}
	if !domain.SessionSumsTurns(u.Backend) {
		snapshot := decodeJSON(u.ContextUsageJSON, map[string]any{})
		// Codex turn usage may be a baseline-relative delta. The provider's
		// session snapshot is absolute. DSH context likewise uses the last
		// reported total, including its explicit total_tokens when available.
		var raw string
		err := tx.QueryRowContext(ctx, selectSessionUsageTurns+` ORDER BY sequence DESC LIMIT 1`,
			u.TaskID, u.AgentID, u.ID).Scan(&u.SourceTurnSequence, &raw)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return false, err
		}
		if len(snapshot) == 0 {
			snapshot = decodeJSON(raw, map[string]any{})
		}
		u.Counters = domain.ReadTokenUsage(snapshot)
		return true, saveSessionUsage(ctx, tx, u)
	}
	query := selectSessionUsageTurns
	args := []any{u.TaskID, u.AgentID, u.ID}
	if u.cursor.Valid {
		query += ` AND sequence>?`
		args = append(args, u.cursor.Int64)
	}
	rows, err := tx.QueryContext(ctx, query+` ORDER BY sequence LIMIT ?`, append(args, backendSessionUsageBatch)...)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var raw string
		if err := rows.Scan(&u.SourceTurnSequence, &raw); err != nil {
			return false, err
		}
		u.Counters.Add(additiveTurnCounters(decodeJSON(raw, map[string]any{})))
		count++
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	u.cursor = sql.NullInt64{Int64: u.SourceTurnSequence.Int64, Valid: count == backendSessionUsageBatch}
	u.useSnapshotIfEmpty()
	return !u.cursor.Valid, saveSessionUsage(ctx, tx, u)
}

// Context occupancy alone is not a consumption record. Mark fallback
// counters as a snapshot so the first real delta replaces them.
func (u *SessionUsage) useSnapshotIfEmpty() {
	if !u.cursor.Valid && (!u.SourceTurnSequence.Valid || u.Counters.Total(u.Backend) == 0) {
		u.SourceTurnSequence = sql.NullInt64{}
		u.Counters = domain.ReadTokenUsage(decodeJSON(u.ContextUsageJSON, map[string]any{}))
	}
}

func additiveTurnCounters(raw map[string]any) domain.TokenUsage {
	counters := domain.ReadTokenUsage(raw)
	counters.ReportedTotal = 0 // Sum components, ignoring any reported total.
	return counters
}

// updateSessionUsage records a change to a terminal turn in the same write
// transaction. Snapshot sessions have an indexed latest-usage lookup.
// Additive usage applies both sides of a correction, including writes to old turns.
func updateSessionUsage(ctx context.Context, tx *sql.Tx, taskID, agentID, sessionID string, sequence int,
	previous, current map[string]any,
) error {
	return updateSessionUsageBatch(ctx, tx, taskID, agentID, sessionID, []sessionUsageChange{
		{sequence: sequence, previous: previous, current: current},
	})
}

type sessionUsageChange struct {
	sequence          int
	previous, current map[string]any
}

// Recovery marks a batch terminal before recording its usage. If the summary
// needs a rebuild, the scan already sees every terminal turn in that batch.
func updateSessionUsageBatch(ctx context.Context, tx *sql.Tx, taskID, agentID, sessionID string, changes []sessionUsageChange) error {
	if sessionID == "" {
		return nil
	}
	u, err := scanSessionUsage(tx.QueryRowContext(ctx, sessionUsageSelect+` WHERE b.task_id=? AND b.agent_id=? AND b.id=?`,
		taskID, agentID, sessionID))
	if errors.Is(err, sql.ErrNoRows) {
		// A provider session might never have been registered (for example
		// execution failed on its first attempt). Leave its raw usage on the turn.
		return nil
	}
	if err != nil {
		return err
	}
	if !u.valid() || !domain.SessionSumsTurns(u.Backend) {
		_, err := rebuildSessionUsagePage(ctx, tx, u)
		return err
	}
	if !u.SourceTurnSequence.Valid {
		// There is no sum yet. The row may be displaying a legacy snapshot.
		u.Counters = domain.TokenUsage{}
	}
	advance := false
	for _, change := range changes {
		if u.cursor.Valid && int64(change.sequence) > u.cursor.Int64 {
			advance = true
			continue
		}
		if err := applyAdditiveUsageChange(ctx, tx, &u, change); err != nil {
			return err
		}
	}
	if advance {
		u.Total = u.Counters.Total(u.Backend)
		_, err := rebuildSessionUsagePage(ctx, tx, u)
		return err
	}
	u.useSnapshotIfEmpty()
	return saveSessionUsage(ctx, tx, u)
}

func applyAdditiveUsageChange(ctx context.Context, tx *sql.Tx, u *SessionUsage, change sessionUsageChange) error {
	sequence, previous, current := int64(change.sequence), change.previous, change.current
	u.Counters.Subtract(additiveTurnCounters(previous))
	u.Counters.Add(additiveTurnCounters(current))
	switch {
	case len(current) > 0:
		if !u.SourceTurnSequence.Valid || sequence > u.SourceTurnSequence.Int64 {
			u.SourceTurnSequence = sql.NullInt64{Int64: sequence, Valid: true}
		}
	case len(previous) > 0 && u.SourceTurnSequence.Valid && u.SourceTurnSequence.Int64 == sequence:
		limit := u.SourceTurnSequence.Int64
		if u.cursor.Valid {
			limit = u.cursor.Int64
		}
		u.SourceTurnSequence = sql.NullInt64{}
		err := tx.QueryRowContext(ctx, selectSessionUsageTurns+` AND sequence<=? ORDER BY sequence DESC LIMIT 1`,
			u.TaskID, u.AgentID, u.ID, limit).Scan(&u.SourceTurnSequence, new(string))
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	return nil
}

func (s *Store) repairSessionUsage(ctx context.Context, taskID, agentID, sessionID string) error {
	for {
		ready, err := s.repairSessionUsagePage(ctx, taskID, agentID, sessionID)
		if err != nil || ready {
			return err
		}
	}
}

func (s *Store) repairSessionUsagePage(ctx context.Context, taskID, agentID, sessionID string) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	// The v174 backfill runs before later session metadata columns exist.
	row := tx.QueryRowContext(ctx, `SELECT b.id,b.task_id,b.agent_id,b.backend,b.context_usage_json,`+
		sessionUsageColumns+sessionUsageJoin+` WHERE b.task_id=? AND b.agent_id=? AND b.id=?`,
		taskID, agentID, sessionID)
	var u SessionUsage
	err = u.scanUsage(row, &u.ID, &u.TaskID, &u.AgentID, &u.Backend, &u.ContextUsageJSON)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return true, nil
	case err != nil:
		return false, err
	case u.ready():
		return true, nil
	}
	ready, err := rebuildSessionUsagePage(ctx, tx, u)
	if err != nil {
		return false, err
	}
	return ready, tx.Commit()
}

func (s *Store) ListSessionUsageForAgent(ctx context.Context, taskID, agentID string) ([]SessionUsage, error) {
	for {
		result, err := s.listSessionUsageForAgent(ctx, taskID, agentID)
		if err != nil {
			return nil, err
		}
		repaired := false
		for _, u := range result {
			if u.ready() {
				continue
			}
			if err := s.repairSessionUsage(ctx, taskID, agentID, u.ID); err != nil {
				return nil, err
			}
			repaired = true
		}
		if !repaired {
			return result, nil
		}
	}
}

func (s *Store) listSessionUsageForAgent(ctx context.Context, taskID, agentID string) ([]SessionUsage, error) {
	rows, err := s.db.QueryContext(ctx, sessionUsageSelect+` WHERE b.task_id=? AND b.agent_id=? ORDER BY b.created_at`, taskID, agentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []SessionUsage
	for rows.Next() {
		u, err := scanSessionUsage(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, u)
	}
	return result, rows.Err()
}

func (s *Store) migrateBackendSessionUsage(ctx context.Context) error {
	var applied bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=?)`,
		backendSessionUsageVersion).Scan(&applied); err != nil || applied {
		return err
	}
	if _, err := s.db.ExecContext(ctx, backendSessionUsageSchema); err != nil {
		return fmt.Errorf("create session usage schema: %w", err)
	}
	return s.backfillSessionUsage(ctx, backendSessionUsageVersion)
}

// Even a numerically consistent agy snapshot (e.g. a final turn with no
// cache reads) must be invalidated. Reuse the indexed, paged v174 repair.
func (s *Store) migrateAgySessionUsage(ctx context.Context) error {
	const version = 209
	var applied bool
	if err := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=?)", version).Scan(&applied); err != nil || applied {
		return err
	}
	if _, err := s.db.ExecContext(ctx, taskUsageTimingIndex); err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, "DELETE FROM backend_session_usage WHERE backend_session_id IN (SELECT id FROM backend_sessions WHERE backend='agy')"); err != nil {
		return err
	}
	return s.backfillSessionUsage(ctx, version)
}

func (s *Store) backfillSessionUsage(ctx context.Context, version int) error {
	type sessionKey struct {
		rowID               int64
		taskID, agentID, id string
	}
	var after int64
	for {
		rows, err := s.db.QueryContext(ctx, `
			SELECT b.rowid,b.task_id,b.agent_id,b.id `+sessionUsageJoin+`
			WHERE b.rowid>? AND (u.updated_at IS NULL OR u.backfill_cursor IS NOT NULL)
			ORDER BY b.rowid LIMIT ?`,
			after, backendSessionUsageBatch)
		if err != nil {
			return err
		}
		var page []sessionKey
		for rows.Next() {
			var key sessionKey
			if err := rows.Scan(&key.rowID, &key.taskID, &key.agentID, &key.id); err != nil {
				rows.Close()
				return err
			}
			page = append(page, key)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if len(page) == 0 {
			break
		}
		for _, key := range page {
			if err := s.repairSessionUsage(ctx, key.taskID, key.agentID, key.id); err != nil {
				return err
			}
			after = key.rowID
		}
	}
	_, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version,applied_at) VALUES(?,?)`,
		version, timeString(time.Now()))
	return err
}
