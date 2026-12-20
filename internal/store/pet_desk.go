package store

import (
	"context"
	"database/sql"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// petDeskBatchSize keeps every IN list far below SQLite's bound-variable
// limit, so a desk read over several thousand Tasks stays a few statements.
const petDeskBatchSize = 400

// TaskStateCard is the "now" part of a Task's memory: the short status the
// Agent wrote, what comes next and what waits on the Owner. It leaves out the
// goal history and constraints, which a list view never shows.
type TaskStateCard struct {
	LinesRecorded   bool
	TaskID          string
	Status          string
	StatusUpdatedAt time.Time
	NextSteps       []string
	OpenQuestions   []string
	Lines           []domain.TaskLine
}

// TaskStateCards reads the state cards of many Tasks at once. A Task that
// never wrote a card is absent from the result.
func (s *Store) TaskStateCards(ctx context.Context, taskIDs []string) (map[string]TaskStateCard, error) {
	result := make(map[string]TaskStateCard, len(taskIDs))
	for start := 0; start < len(taskIDs); start += petDeskBatchSize {
		end := start + petDeskBatchSize
		if end > len(taskIDs) {
			end = len(taskIDs)
		}
		batch := taskIDs[start:end]
		args := make([]any, len(batch))
		for index, id := range batch {
			args[index] = id
		}
		if err := s.taskStateCardBatch(ctx, args, result); err != nil {
			return nil, err
		}
	}
	return result, nil
}

func (s *Store) taskStateCardBatch(ctx context.Context, args []any, result map[string]TaskStateCard) error {
	rows, err := s.db.QueryContext(ctx, `
		SELECT task_id,status,status_updated_at,next_steps_json,open_questions_json,lines_json
		FROM task_memory WHERE task_id IN (`+placeholders(len(args))+`)`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var item TaskStateCard
		var statusUpdatedAt, nextSteps, openQuestions, lines string
		if err := rows.Scan(&item.TaskID, &item.Status, &statusUpdatedAt, &nextSteps, &openQuestions, &lines); err != nil {
			return err
		}
		item.StatusUpdatedAt = parseTime(statusUpdatedAt)
		item.NextSteps = decodeJSON(nextSteps, []string{})
		item.OpenQuestions = decodeJSON(openQuestions, []string{})
		item.Lines = decodeJSON[[]domain.TaskLine](lines, nil)
		result[item.TaskID] = item
	}
	return rows.Err()
}

// MainTurnBrief is the latest Main Turn of a Task, reduced to what a list
// needs to tell "still running", "finished cleanly" and "stopped with an
// error" apart.
type MainTurnBrief struct {
	ID         string
	TaskID     string
	Status     string
	Error      string
	Result     string
	QueuedAt   time.Time
	StartedAt  time.Time
	FinishedAt time.Time
}

// LatestMainTurnBriefs returns the newest Main Turn of each given Task. It
// selects the same row as LatestTurnForAgent(task, "main") for every Task in
// one statement per batch, so the query count does not grow with the list.
func (s *Store) LatestMainTurnBriefs(ctx context.Context, taskIDs []string) (map[string]MainTurnBrief, error) {
	return s.LatestMainTurnBriefsWithResults(ctx, taskIDs, false)
}

func (s *Store) LatestMainTurnBriefsWithResults(ctx context.Context, taskIDs []string, includeResult bool) (map[string]MainTurnBrief, error) {
	result := make(map[string]MainTurnBrief, len(taskIDs))
	err := petTaskIDBatches(taskIDs, func(args []any) error {
		return s.latestMainTurnBriefBatch(ctx, args, includeResult, result)
	})
	return result, err
}

func (s *Store) latestMainTurnBriefBatch(ctx context.Context, args []any, includeResult bool, result map[string]MainTurnBrief) error {
	rows, err := s.db.QueryContext(ctx, `
		SELECT t.id,t.task_id,t.status,t.error,CASE WHEN ? THEN t.result ELSE '' END,t.queued_at,t.started_at,t.finished_at
		FROM turns t
		WHERE t.agent_id='main' AND t.task_id IN (`+placeholders(len(args))+`)
		  AND t.sequence=(SELECT MAX(sequence) FROM turns WHERE task_id=t.task_id AND agent_id='main')`, append([]any{includeResult}, args...)...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var item MainTurnBrief
		var queuedAt, startedAt, finishedAt string
		if err := rows.Scan(&item.ID, &item.TaskID, &item.Status, &item.Error, &item.Result, &queuedAt, &startedAt, &finishedAt); err != nil {
			return err
		}
		item.QueuedAt = parseTime(queuedAt)
		item.StartedAt = parseTime(startedAt)
		item.FinishedAt = parseTime(finishedAt)
		result[item.TaskID] = item
	}
	return rows.Err()
}

// PetWorkbenchTasks reads the columns used for the desk, watches and inspection.
func (s *Store) PetWorkbenchTasks(ctx context.Context) ([]domain.Task, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,project_id,code,title,status,created_at,updated_at
		FROM tasks ORDER BY created_at DESC,id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	tasks := []domain.Task{}
	for rows.Next() {
		var task domain.Task
		var created, updated string
		if err := rows.Scan(&task.ID, &task.ProjectID, &task.Code, &task.Title, &task.Status, &created, &updated); err != nil {
			return nil, err
		}
		task.CreatedAt, task.UpdatedAt = parseTime(created), parseTime(updated)
		tasks = append(tasks, task)
	}
	return tasks, rows.Err()
}

// PetDeskHardwareLabels gives the running rows their hardware names in one read.
func (s *Store) PetDeskHardwareLabels(ctx context.Context, ids []string) (map[string][]string, error) {
	result := map[string][]string{}
	err := petTaskIDBatches(ids, func(args []any) error {
		rows, err := s.db.QueryContext(ctx, `
			SELECT b.task_id,b.resource_id,COALESCE(h.description,'')
			FROM task_hardware_bindings b LEFT JOIN hardware_resources h ON h.id=b.resource_id
			WHERE b.task_id IN (`+placeholders(len(args))+`) ORDER BY b.task_id,b.position,b.id`, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id, resource, description string
			if err := rows.Scan(&id, &resource, &description); err != nil {
				return err
			}
			name := strings.TrimSpace(description)
			if name == "" {
				name = resource
			}
			result[id] = append(result[id], name)
		}
		return rows.Err()
	})
	return result, err
}

// Stored times are UTC RFC3339Nano. Removing the Z makes a whole second
// sort before a fractional value in that same second.
// Pin the time index so SQLite bounds the scan before grouping by task_id.
const latestTaskTurnFinishesSinceQuery = `
	SELECT task_id, MAX(rtrim(finished_at,'Z'))
	FROM turns INDEXED BY idx_turns_finished_at
	WHERE finished_at<>'' AND rtrim(finished_at,'Z')>=rtrim(?,'Z')
	GROUP BY task_id`

func latestTaskTurnFinishesQuery(n int) string {
	return `
		SELECT t.id, (SELECT rtrim(finished_at,'Z') FROM turns
			WHERE task_id=t.id AND finished_at<>''
			ORDER BY rtrim(finished_at,'Z') DESC LIMIT 1)
		FROM tasks t WHERE t.id IN (` + placeholders(n) + `)`
}

// LatestTaskTurnFinishes finds the last finish from any agent for tasks with
// a finish at or after recentSince (omitted if zero). The listed tasks also
// get older finishes, which progress cards can display. Both reads share a
// snapshot so the recent list and progress cards agree on a task's activity.
func (s *Store) LatestTaskTurnFinishes(ctx context.Context, taskIDs []string, recentSince time.Time) (map[string]time.Time, error) {
	result := make(map[string]time.Time, len(taskIDs))
	if len(taskIDs) == 0 && recentSince.IsZero() {
		return result, nil
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if !recentSince.IsZero() {
		if err := readTaskTurnFinishes(ctx, tx, result, latestTaskTurnFinishesSinceQuery, timeString(recentSince)); err != nil {
			return nil, err
		}
	}
	if err := petTaskIDBatches(taskIDs, func(args []any) error {
		return readTaskTurnFinishes(ctx, tx, result, latestTaskTurnFinishesQuery(len(args)), args...)
	}); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return result, nil
}

func readTaskTurnFinishes(ctx context.Context, tx *sql.Tx, result map[string]time.Time, query string, args ...any) error {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var finished sql.NullString
		if err := rows.Scan(&id, &finished); err != nil {
			return err
		}
		if finished.Valid {
			result[id] = parseTime(finished.String + "Z")
		}
	}
	return rows.Err()
}

// TasksWithUnresolvedPetApproval reads the full set independently of the
// visible approval history limit. payload_json.task_id names the target;
// pet_approvals.task_id is the pet that requested the approval.
func (s *Store) TasksWithUnresolvedPetApproval(ctx context.Context) (map[string]bool, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT DISTINCT `+petApprovalTargetSQL+`
		FROM pet_approvals WHERE status IN ('pending','executing')`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	targets := map[string]bool{}
	for rows.Next() {
		var target *string
		if err := rows.Scan(&target); err != nil {
			return nil, err
		}
		if target != nil {
			if id := strings.TrimSpace(*target); id != "" {
				targets[id] = true
			}
		}
	}
	return targets, rows.Err()
}

// LatestTaskGoalChangeTypes reads each Task's latest goal event by sequence.
// Tasks with no goal history are absent from the result.
func (s *Store) LatestTaskGoalChangeTypes(ctx context.Context, taskIDs []string) (map[string]string, error) {
	result := make(map[string]string, len(taskIDs))
	for start := 0; start < len(taskIDs); start += petDeskBatchSize {
		end := min(start+petDeskBatchSize, len(taskIDs))
		args := make([]any, end-start)
		for index, id := range taskIDs[start:end] {
			args[index] = id
		}
		if err := s.latestTaskGoalChangeTypeBatch(ctx, args, result); err != nil {
			return nil, err
		}
	}
	return result, nil
}

func (s *Store) latestTaskGoalChangeTypeBatch(ctx context.Context, args []any, result map[string]string) error {
	rows, err := s.db.QueryContext(ctx, `
		SELECT t.id,COALESCE((
			SELECT change_type FROM task_goal_events WHERE task_id=t.id
			ORDER BY sequence DESC LIMIT 1
		),'')
		FROM tasks t WHERE t.id IN (`+placeholders(len(args))+`)`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, changeType string
		if err := rows.Scan(&id, &changeType); err != nil {
			return err
		}
		if changeType != "" {
			result[id] = changeType
		}
	}
	return rows.Err()
}

// CurrentTaskStateCards applies the detail memory projection before the desk
// or scheduler infers who has to act. Keep the raw bulk reader for history.
func (s *Store) CurrentTaskStateCards(ctx context.Context, ids []string, reviews map[string][]PetCodeReviewLink) (map[string]TaskStateCard, error) {
	current, _, err := s.PetWorkStateCards(ctx, ids, reviews, false)
	return current, err
}

// PetWorkVersion is private to work scheduling. The stored values identify
// edits even when a field is awaiting review or the task was reopened.
// Only the projected card may say who should act.
type PetWorkVersion struct {
	Stored          TaskStateCard
	UnwrittenTurnID string
}

// PetWorkStateCards obtains both views from the same row and batch.
func (s *Store) PetWorkStateCards(ctx context.Context, ids []string, reviews map[string][]PetCodeReviewLink, inspect bool) (map[string]TaskStateCard, map[string]PetWorkVersion, error) {
	out := make(map[string]TaskStateCard, len(ids))
	var versions map[string]PetWorkVersion
	tracked := "0"
	if inspect {
		versions = make(map[string]PetWorkVersion, len(ids))
		// The inspection may have marked the item absent while the Task
		// was active. Keep it eligible until SyncPetWorkItems forgets it.
		tracked = `EXISTS(SELECT 1 FROM pet_work_items WHERE item_key='task:'||tasks.id)`
	}
	err := petTaskIDBatches(ids, func(args []any) error {
		rows, err := s.db.QueryContext(ctx, `
   SELECT task_memory.task_id, tasks.status, task_memory.status, status_turn_id,
     status_updated_at,next_steps_json,open_questions_json,lines_json,writes_json,constraints_json,`+memoryEpochSQL+`,
     COALESCE((SELECT json_group_array(json_object('id',id,'sequence',sequence,'status',status,'finished_at',finished_at))
       FROM turns WHERE id IN (
        (SELECT id FROM turns WHERE task_id=tasks.id AND agent_id='main' ORDER BY sequence DESC LIMIT 1),
        (SELECT id FROM turns INDEXED BY idx_memory_finished WHERE task_id=tasks.id AND `+memoryFinishedPredicate+` ORDER BY sequence DESC LIMIT 1))), '[]'),
     COALESCE((SELECT json_group_array(json_object('change_type',change_type,'created_at',created_at,'turn_id',turn_id,'sequence',sequence))
       FROM (SELECT change_type,created_at,turn_id,sequence FROM task_goal_events WHERE task_id=tasks.id ORDER BY sequence DESC LIMIT 20)), '[]'),
     COALESCE(a.data_json,''),COALESCE(a.occurred_at,''),`+tracked+`
   FROM (SELECT * FROM task_memory WHERE task_id IN (`+placeholders(len(args))+`)) task_memory
   JOIN tasks ON tasks.id=task_memory.task_id
   LEFT JOIN audit_events a ON a.sequence=(SELECT sequence FROM audit_events
     WHERE resource_type='task' AND action='pet.worktree.finalize' AND resource_id=tasks.id ORDER BY sequence DESC LIMIT 1)
   `, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var task domain.Task
			var m domain.TaskMemory
			var seen bool
			var at, next, questions, lines, writes, notes, turnRows, goals, merge, mergedAt string

			if err := rows.Scan(&task.ID, &task.Status, &m.Status, &m.StatusTurnID, &at, &next, &questions, &lines, &writes, &notes, &m.Epoch, &turnRows, &goals, &merge, &mergedAt, &seen); err != nil {
				return err
			}
			m.StatusUpdatedAt = parseTime(at)
			m.EpochKnown = true
			m.Lines = decodeJSON[[]domain.TaskLine](lines, nil)
			m.NextSteps = decodeJSON[[]string](next, nil)
			m.OpenQuestions = decodeJSON[[]string](questions, nil)
			m.Writes = decodeJSON(writes, domain.MemoryWrites{})
			m.Constraints = decodeJSON[[]domain.TaskMemoryNote](notes, nil)
			// Older rows may have an empty timestamp. Parse each timestamp
			// independently, just as TaskGoalHistory does for a single task.
			for _, row := range decodeJSON[[]struct {
				Sequence int64  `json:"sequence"`
				Type     string `json:"change_type"`
				TurnID   string `json:"turn_id"`
				Created  string `json:"created_at"`
			}](goals, nil) {
				m.GoalHistory = append(m.GoalHistory, domain.TaskGoalChange{Sequence: row.Sequence, ChangeType: row.Type, TurnID: row.TurnID, CreatedAt: parseTime(row.Created)})
			}
			var turns []domain.Turn
			for _, t := range decodeJSON[[]struct {
				ID       string
				Sequence int
				Status   domain.TurnStatus
				Finished string `json:"finished_at"`
			}](turnRows, nil) {
				turns = append(turns, domain.Turn{ID: t.ID, AgentID: "main", Sequence: t.Sequence, Status: t.Status, FinishedAt: parseTime(t.Finished)})
			}
			facts := domain.MemoryFacts{Merge: memoryMergeFact(merge, mergedAt)}
			if links := reviews[task.ID]; len(links) > 0 {
				facts.Review = &domain.MemoryReview{At: links[len(links)-1].FinishedAt}
			}
			m = m.Project(task, turns, facts)
			out[task.ID] = projectedStateCard(m)
			if inspect {
				v := PetWorkVersion{Stored: TaskStateCard{
					TaskID: task.ID, Status: m.Status, NextSteps: m.NextSteps, OpenQuestions: m.OpenQuestions, Lines: m.Lines,
				}}
				// A new Main Turn may leave an existing watch without a fresh
				// handoff. Report the Turn once, never create work from old lines.
				if seen && m.View.Stale && m.View.LastMain != nil && m.Writes.Last != nil && m.Writes.Last.Epoch == m.Epoch {
					v.UnwrittenTurnID = m.View.LastMain.ID
				}
				versions[task.ID] = v
			}
		}
		return rows.Err()
	})
	return out, versions, err
}

func (card TaskStateCard) NeedsDecision() bool {
	for _, q := range card.OpenQuestions {
		if strings.TrimSpace(q) != "" {
			return true
		}
	}
	for _, line := range card.Lines {
		if line.Owner == domain.TaskLineOwnerOwner && line.State != domain.TaskLineClosed {
			return true
		}
	}
	return false
}

func projectedStateCard(m domain.TaskMemory) TaskStateCard {
	c := TaskStateCard{TaskID: m.TaskID, LinesRecorded: len(m.Lines) > 0}
	if m.View.Status == domain.MemoryCurrent {
		c.Status = m.Status
		c.StatusUpdatedAt = m.StatusUpdatedAt
	}
	if m.View.NextSteps == domain.MemoryCurrent {
		c.NextSteps = m.NextSteps
	}
	if m.View.OpenQuestions == domain.MemoryCurrent {
		c.OpenQuestions = m.OpenQuestions
	}
	for _, line := range m.Lines {
		if m.View.Lines[line.ID] == domain.MemoryCurrent {
			c.Lines = append(c.Lines, line)
		}
	}
	return c
}
