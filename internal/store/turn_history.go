package store

import (
	"context"
	"database/sql"
	"slices"
	"strings"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// A long-lived Task keeps every Turn. task_pet reached 7,479 Turns whose
// prompt_snapshot, instruction and result columns hold about 87 MiB in
// overflow pages, and ListTurns reads all of it. SQLite reads overflow pages
// straight from the file (they bypass the page cache), so a larger cache_size
// does not help; only reading fewer rows and fewer wide columns does.
//
// Column order matters too. instruction and prompt_snapshot sit in the middle
// of the row, and every column stored after them (usage_json, inbox_batch_id,
// the phase timestamps, ...) can only be reached by walking their overflow
// chain. The projections below therefore bound the number of rows first; the
// wide columns are left out where the caller never reads them.

// turnColumnsWithoutPrompts is turnColumns with instruction and
// prompt_snapshot replaced by empty strings, so scanTurn still applies. The
// returned Turns are complete except for Instruction and PromptSnapshot.
var turnColumnsWithoutPrompts = strings.NewReplacer(
	",instruction,", ",'',",
	",prompt_snapshot,", ",'',",
).Replace(turnColumns)

// turnOutlineColumns reads only the leading columns of a Turn row: identity,
// status, phase timestamps up to finished_at, round linkage and title. Every
// value lies before instruction and prompt_snapshot. The placeholders keep the
// scanTurn column order; the fields they stand for stay zero.
const turnOutlineColumns = `id,task_id,agent_id,sequence,input_message_id,status,waiting_reason,backend_session_id,runtime_config_snapshot_id,queued_at,prepared_at,started_at,finished_at,exit_code,'','',round_id,parent_turn_id,attempt,generation,required,title,'',0,0,'','','{}','','','','','','',''`

// turnDiagnosticsPredicate selects the Turns the prompt's turn diagnostics
// may list (prompt.turnNeedsDiagnostics). idx_turns_diagnostics is a partial
// index on exactly this expression, and SQLite only uses a partial index when
// the query repeats its WHERE term, so the index and the query share it.
const turnDiagnosticsPredicate = `(status IN ('failed','interrupted','blocked') OR stalled_at<>'' OR attempt>1)`

// The bounded reads behind PreviousAgentTurn and TurnHistoryForPrompt. Each
// one is an index walk; turn_history_test.go checks their query plans.
var (
	previousAgentTurnQuery = `SELECT ` + turnColumnsWithoutPrompts + ` FROM turns
		WHERE task_id=? AND agent_id=? AND sequence<? ORDER BY sequence DESC LIMIT 1`
	// The newest main Turns are normally finished; the caller stops at the
	// first one that is, so it reads a row or two.
	latestMainTurnsQuery = `SELECT ` + turnColumnsWithoutPrompts + ` FROM turns
		WHERE task_id=? AND agent_id='main' ORDER BY sequence DESC`
	// "+task_id" keeps SQLite on idx_turns_round. Without table statistics it
	// otherwise picks an index on task_id and scans the Task's whole history.
	roundTurnsQuery = `SELECT ` + turnColumnsWithoutPrompts + ` FROM turns
		WHERE round_id=? AND +task_id=?`
	diagnosticTurnsQuery = `SELECT ` + turnColumnsWithoutPrompts + ` FROM turns
		WHERE task_id=? AND agent_id=? AND ` + turnDiagnosticsPredicate + ` ORDER BY sequence DESC`
)

// abnormalTurnsByRoundQuery and abnormalTurnsByIDQuery take keys followed by
// the Task ID. A Turn without a Round is keyed by its own ID.
func abnormalTurnsByRoundQuery(keys int) string {
	return `SELECT ` + turnColumnsWithoutPrompts + ` FROM turns
		WHERE round_id IN (` + placeholders(keys) + `) AND +task_id=? AND status IN ('failed','interrupted')`
}

func abnormalTurnsByIDQuery(keys int) string {
	return `SELECT ` + turnColumnsWithoutPrompts + ` FROM turns
		WHERE id IN (` + placeholders(keys) + `) AND task_id=? AND round_id='' AND status IN ('failed','interrupted')`
}

// turnDiagnosticsLimit mirrors the prompt's limit of ten diagnostic entries.
const turnDiagnosticsLimit = 10

// v207: indexes for the Turn preparation reads of a long-lived Task.
//
// idx_conversation_user_claims serves ClaimedUserConversationItemIDs. It only
// holds user chat messages, the rows a claimed inbox batch can resolve to.
// idx_turns_diagnostics holds the few Turns that can appear in turn
// diagnostics, so the latest ten no longer require a scan of the Task's Turns.
const migrateTurnHistoryIndexesSQL = `
CREATE INDEX IF NOT EXISTS idx_conversation_user_claims
	ON conversation_items(task_id,round_id,created_at) WHERE category='chat' AND kind='user_message';
CREATE INDEX IF NOT EXISTS idx_turns_diagnostics
	ON turns(task_id,agent_id,sequence) WHERE ` + turnDiagnosticsPredicate + `;
INSERT OR IGNORE INTO schema_migrations(version,applied_at) VALUES(207,strftime('%Y-%m-%dT%H:%M:%fZ','now'));`

func (s *Store) migrateTurnHistoryIndexes(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var applied bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=207)`).Scan(&applied); err != nil || applied {
		return err
	}
	if _, err := tx.ExecContext(ctx, migrateTurnHistoryIndexesSQL); err != nil {
		return err
	}
	return tx.Commit()
}

// PreviousAgentTurn returns the latest Turn of agentID in the Task whose
// sequence is below beforeSequence (idx_turns_agent). Instruction and
// PromptSnapshot are left empty. sql.ErrNoRows means there is none.
func (s *Store) PreviousAgentTurn(ctx context.Context, taskID, agentID string, beforeSequence int) (domain.Turn, error) {
	return scanTurn(s.db.QueryRowContext(ctx, previousAgentTurnQuery, taskID, agentID, beforeSequence))
}

// TurnHistoryForPrompt loads the Turns that prompt building reads for the
// current Turn, instead of the Task's whole history. Given the same database
// state, the prompt built from the returned Turns equals the one built from
// ListTurns:
//
//   - the current Turn, which supplies the current sequence;
//   - the latest earlier Turn of the current Agent (process recovery,
//     recovery-context needs);
//   - the latest finished main Turn other than the current one (state card
//     staleness);
//   - every Turn of the current Round (same-Round recent context, inbox
//     claims and the recovery handoff);
//   - every failed or interrupted Turn keyed by conversationKeys, the round
//     key (round ID, or turn ID without a round) of each conversation item
//     the prompt renders (incomplete rounds in recent context);
//   - the latest ten Turns of the current Agent that need turn diagnostics.
//
// Each set is either complete or holds the latest rows a consumer selects,
// and the extra rows one set adds never change what another consumer
// selects. The result is ordered by sequence like ListTurns. Instruction and
// PromptSnapshot are empty; the prompt reads neither from history.
func (s *Store) TurnHistoryForPrompt(ctx context.Context, current domain.Turn, conversationKeys []string) ([]domain.Turn, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	byID := map[string]domain.Turn{}
	add := func(query string, args []any, keep func(domain.Turn) (bool, bool)) error {
		rows, err := tx.QueryContext(ctx, query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			item, err := scanTurn(rows)
			if err != nil {
				return err
			}
			include, done := true, false
			if keep != nil {
				include, done = keep(item)
			}
			if include {
				byID[item.ID] = item
			}
			if done {
				return nil
			}
		}
		return rows.Err()
	}
	if err := add(`SELECT `+turnColumnsWithoutPrompts+` FROM turns WHERE id=?`, []any{current.ID}, nil); err != nil {
		return nil, err
	}
	if err := add(previousAgentTurnQuery, []any{current.TaskID, current.AgentID, current.Sequence}, nil); err != nil {
		return nil, err
	}
	if err := add(latestMainTurnsQuery, []any{current.TaskID}, func(item domain.Turn) (bool, bool) {
		found := item.ID != current.ID && item.Status.Terminal() && !item.FinishedAt.IsZero()
		return found, found
	}); err != nil {
		return nil, err
	}
	if current.RoundID != "" {
		if err := add(roundTurnsQuery, []any{current.RoundID, current.TaskID}, nil); err != nil {
			return nil, err
		}
	}
	keys := make([]string, 0, len(conversationKeys))
	for _, key := range conversationKeys {
		if key != "" && !slices.Contains(keys, key) {
			keys = append(keys, key)
		}
	}
	if len(keys) > 0 {
		args := make([]any, 0, len(keys)+1)
		for _, key := range keys {
			args = append(args, key)
		}
		args = append(args, current.TaskID)
		if err := add(abnormalTurnsByRoundQuery(len(keys)), args, nil); err != nil {
			return nil, err
		}
		if err := add(abnormalTurnsByIDQuery(len(keys)), args, nil); err != nil {
			return nil, err
		}
	}
	diagnostics := 0
	if err := add(diagnosticTurnsQuery, []any{current.TaskID, current.AgentID}, func(item domain.Turn) (bool, bool) {
		if turnNeedsDiagnostics(item) {
			diagnostics++
		}
		return true, diagnostics >= turnDiagnosticsLimit
	}); err != nil {
		return nil, err
	}
	result := make([]domain.Turn, 0, len(byID))
	for _, item := range byID {
		result = append(result, item)
	}
	slices.SortFunc(result, func(left, right domain.Turn) int { return left.Sequence - right.Sequence })
	return result, nil
}

// turnNeedsDiagnostics is prompt.turnNeedsDiagnostics. The SQL predicate above
// may also match a Turn whose stalled_at does not parse; such a Turn does not
// count toward the ten.
func turnNeedsDiagnostics(turn domain.Turn) bool {
	return turn.Status == domain.TurnFailed || turn.Status == domain.TurnInterrupted || turn.Status == domain.TurnBlocked || !turn.StalledAt.IsZero() || turn.Attempt > 1
}

// ListTurnOutlines lists every Turn of a Task with only the leading columns
// (see turnOutlineColumns): ID, TaskID, AgentID, Sequence, InputMessageID,
// Status, WaitingReason, BackendSessionID, RuntimeConfigSnapshotID, the queued,
// prepared, started and finished times, ExitCode, RoundID, ParentTurnID,
// Attempt, Generation, Required and Title. Result, Error, Instruction,
// PromptSnapshot, Usage and the later phase times stay zero.
func (s *Store) ListTurnOutlines(ctx context.Context, taskID string) ([]domain.Turn, error) {
	return s.listTurnsWith(ctx, `SELECT `+turnOutlineColumns+` FROM turns WHERE task_id=? ORDER BY sequence`, taskID)
}

// ListTurnsWithoutPrompts is ListTurns without Instruction and PromptSnapshot.
// Both are hidden from JSON, so a caller that serializes Turns gets the same
// output while the largest text never leaves SQLite.
func (s *Store) ListTurnsWithoutPrompts(ctx context.Context, taskID string) ([]domain.Turn, error) {
	return s.listTurnsWith(ctx, `SELECT `+turnColumnsWithoutPrompts+` FROM turns WHERE task_id=? ORDER BY sequence`, taskID)
}

// ListRecentTurns returns the latest limit Turns of a Task in sequence order
// (idx_turns_task), without Instruction and PromptSnapshot.
func (s *Store) ListRecentTurns(ctx context.Context, taskID string, limit int) ([]domain.Turn, error) {
	if limit <= 0 {
		return nil, nil
	}
	result, err := s.listTurnsWith(ctx, `SELECT `+turnColumnsWithoutPrompts+` FROM turns WHERE task_id=? ORDER BY sequence DESC LIMIT ?`, taskID, limit)
	slices.Reverse(result)
	return result, err
}

// LatestTurn returns a Task's latest Turn without Instruction and
// PromptSnapshot. sql.ErrNoRows means the Task has none.
func (s *Store) LatestTurn(ctx context.Context, taskID string) (domain.Turn, error) {
	return scanTurn(s.db.QueryRowContext(ctx, `SELECT `+turnColumnsWithoutPrompts+` FROM turns WHERE task_id=? ORDER BY sequence DESC LIMIT 1`, taskID))
}

// FirstTurn returns a Task's earliest Turn without Instruction and
// PromptSnapshot. sql.ErrNoRows means the Task has none.
func (s *Store) FirstTurn(ctx context.Context, taskID string) (domain.Turn, error) {
	return scanTurn(s.db.QueryRowContext(ctx, `SELECT `+turnColumnsWithoutPrompts+` FROM turns WHERE task_id=? ORDER BY sequence LIMIT 1`, taskID))
}

func (s *Store) listTurnsWith(ctx context.Context, query string, args ...any) ([]domain.Turn, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []domain.Turn
	for rows.Next() {
		item, err := scanTurn(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	return result, rows.Err()
}
