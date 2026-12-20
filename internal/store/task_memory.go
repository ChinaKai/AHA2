package store

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// The lifecycle boundary must survive the card's twenty-event display limit.
// A system event has no originating Turn. Agent declarations cannot close or
// reopen a Task. Use insertion order even when two writes share a timestamp.
const memoryEpochSQL = `COALESCE((SELECT sequence FROM task_goal_events
	WHERE task_id=task_memory.task_id AND turn_id='' AND change_type IN ('complete','reopen')
	ORDER BY sequence DESC LIMIT 1),0)`

const memoryFinishedPredicate = `agent_id='main' AND status IN ('succeeded','failed','blocked','interrupted')
			AND finished_at<>'' AND substr(finished_at,1,10)<>'0001-01-01'`

func (s *Store) migrateMemoryWrites(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var applied bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=210)`).Scan(&applied); err != nil || applied {
		return err
	}
	var hasWrites bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pragma_table_info('task_memory') WHERE name='writes_json')`).Scan(&hasWrites); err != nil {
		return err
	}
	if !hasWrites {
		if _, err := tx.ExecContext(ctx, `ALTER TABLE task_memory ADD COLUMN writes_json TEXT NOT NULL DEFAULT '{}'`); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `
		CREATE INDEX IF NOT EXISTS idx_memory_finished ON turns(task_id,sequence)
			WHERE `+memoryFinishedPredicate+`;
		CREATE INDEX IF NOT EXISTS idx_memory_epoch ON task_goal_events(task_id,sequence)
			WHERE turn_id='' AND change_type IN ('complete','reopen');
		CREATE INDEX IF NOT EXISTS idx_memory_finalize ON audit_events(resource_id,sequence)
			WHERE resource_type='task' AND action='pet.worktree.finalize';
		INSERT INTO schema_migrations(version,applied_at) VALUES(210,strftime('%Y-%m-%dT%H:%M:%fZ','now'));`); err != nil {
		return err
	}
	return tx.Commit()
}

// Bound both index walks, including on imports with thousands of missing
// finish times. Read only leading columns. The two rows can be identical.
const memoryTurnsSQL = `
	SELECT * FROM (SELECT id,sequence,status,finished_at FROM turns
		WHERE task_id=?1 AND agent_id='main' ORDER BY sequence DESC LIMIT 1)
	UNION ALL
	SELECT * FROM (SELECT id,sequence,status,finished_at FROM turns INDEXED BY idx_memory_finished
		WHERE task_id=?1 AND ` + memoryFinishedPredicate + ` ORDER BY sequence DESC LIMIT 1)`

func (s *Store) MemoryMainTurns(ctx context.Context, id string) ([]domain.Turn, error) {
	rows, err := s.db.QueryContext(ctx, memoryTurnsSQL, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var turns []domain.Turn
	for rows.Next() {
		t := domain.Turn{TaskID: id, AgentID: "main"}
		var finished string
		if err := rows.Scan(&t.ID, &t.Sequence, &t.Status, &finished); err != nil {
			return nil, err
		}
		t.FinishedAt = parseTime(finished)
		if len(turns) == 0 || turns[0].ID != t.ID {
			turns = append(turns, t)
		}
	}
	return turns, rows.Err()
}

func memoryCommit(value string) bool {
	if len(value) != 40 && len(value) != 64 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil && strings.Trim(value, "0") != ""
}

const memoryFinalizeSQL = `SELECT data_json,occurred_at FROM audit_events
	WHERE resource_type='task' AND action='pet.worktree.finalize' AND resource_id=?
	ORDER BY sequence DESC LIMIT 1`

func (s *Store) MemoryMerge(ctx context.Context, id string) *domain.MemoryMerge {
	var raw, at string
	if err := s.db.QueryRowContext(ctx, memoryFinalizeSQL, id).Scan(&raw, &at); err != nil {
		return nil
	}
	var audit struct {
		Strategy string `json:"merge_strategy"`
		Source   string `json:"source_head"`
		Target   string `json:"target_head_after"`
		Before   string `json:"target_head_before"`
		Commits  int    `json:"commits"`
	}
	audit = decodeJSON(raw, audit)
	when := parseTime(at)
	if when.IsZero() || audit.Commits <= 0 || !memoryCommit(audit.Source) || !memoryCommit(audit.Target) ||
		!memoryCommit(audit.Before) || audit.Target == audit.Before {
		return nil
	}
	switch audit.Strategy {
	case "fast_forward":
		if audit.Source != audit.Target {
			return nil
		}
	case "merge_commit":
		if audit.Source == audit.Target {
			return nil
		}
	default:
		return nil
	}
	return &domain.MemoryMerge{Strategy: audit.Strategy, SourceHead: audit.Source, TargetHead: audit.Target, Commits: audit.Commits, At: when}
}

// Read only the verdict-bearing Turn. The caller interprets the existing
// first-line verdict protocol and never exports the review body.
func (s *Store) MemoryReview(ctx context.Context, id string) (*domain.MemoryReview, string) {
	links, err := s.PetCodeReviewLinksBySource(ctx, []string{id})
	if err != nil || len(links[id]) == 0 {
		return nil, ""
	}
	link := links[id][len(links[id])-1]
	r := &domain.MemoryReview{TaskID: link.ReviewTaskID, Code: link.Code, Status: link.Status}
	t := domain.Turn{TaskID: link.ReviewTaskID}
	var finished string
	err = s.db.QueryRowContext(ctx, `SELECT sequence,status,finished_at,inbox_batch_id,result FROM turns
		WHERE task_id=? AND agent_id='main' ORDER BY sequence DESC LIMIT 1`, t.TaskID).
		Scan(&t.Sequence, &t.Status, &finished, &t.InboxBatchID, &t.Result)
	if err != nil || !t.Status.EndedCleanly() || parseTime(finished).IsZero() {
		return r, ""
	}
	r.At = parseTime(finished)
	if head, err := s.PetCodeReviewVerdictHead(ctx, t, id); err == nil && memoryCommit(head) {
		r.Head = head
	}
	return r, t.Result
}

// Snapshot the goal in the status transaction. Reapplying a goal read before
// the transaction could overwrite a concurrent goal change.
func recordMemoryBoundaryTx(ctx context.Context, tx *sql.Tx, change *TaskStatusChange) error {
	kind, reason := "reopen", "Task 重新打开（系统记录）"
	if change.To == domain.TaskCompleted {
		kind, reason = "complete", "Task 标记为完成（系统记录）"
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO task_goal_events(id,task_id,goal_before,goal_after,change_type,reason,created_at)
		SELECT ?,id,current_goal,current_goal,?,?,updated_at FROM tasks WHERE id=?`,
		domain.NewID("goal"), kind, reason, change.TaskID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE task_memory SET updated_at=(SELECT updated_at FROM tasks WHERE id=?) WHERE task_id=?`, change.TaskID, change.TaskID)
	return err
}

// HandoffCard serves single-task lookups. The pet scheduler separately uses
// the stored batch snapshot to deduplicate its notifications.
func (s *Store) HandoffCard(ctx context.Context, task domain.Task) (TaskStateCard, error) {
	m, err := readTaskMemory(ctx, s.db, task.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return TaskStateCard{}, nil
	}
	if err != nil {
		return TaskStateCard{}, err
	}
	archived := func(w *domain.MemoryWrite) bool {
		var epoch int64
		if w != nil {
			epoch = w.Epoch
		}
		return m.Archived(task.Status, epoch)
	}
	if archived(m.Writes.NextSteps) {
		m.NextSteps = nil
	}
	if archived(m.Writes.OpenQuestions) {
		m.OpenQuestions = nil
	}
	if archived(m.Writes.Status) {
		m.Status = ""
		m.StatusUpdatedAt = time.Time{}
	}
	m.Lines = slices.DeleteFunc(m.Lines, func(l domain.TaskLine) bool { return m.Archived(task.Status, l.Epoch) })
	return TaskStateCard{TaskID: task.ID, Status: m.Status, StatusUpdatedAt: m.StatusUpdatedAt, NextSteps: m.NextSteps, OpenQuestions: m.OpenQuestions, Lines: m.Lines}, nil
}
