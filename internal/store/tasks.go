package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func (s *Store) CreateTask(ctx context.Context, item domain.Task) error {
	normalizeTaskCollaboration(&item)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	code, err := nextTaskCodeTx(ctx, tx)
	if err != nil {
		return err
	}
	item.Code = code
	if item.ID == "" {
		item.ID = domain.NewTaskID(code)
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO tasks(id,code,project_id,workspace_id,title,original_request,current_goal,status,target_branch,base_commit,task_branch,isolation,worktree_dir,task_workspace_path,runtime_config_snapshot_id,collaboration_mode,max_agents,knowledge_policy,skill_ids_json,agent_capabilities_json,mcp_server_ids_json,created_at,updated_at,completed_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		item.ID, item.Code, item.ProjectID, item.WorkspaceID, item.Title, item.OriginalRequest, item.CurrentGoal, item.Status,
		item.TargetBranch, item.BaseCommit, item.TaskBranch, item.Isolation, item.WorktreeDir, item.TaskWorkspacePath, item.RuntimeConfigSnapshotID,
		item.CollaborationMode, item.MaxAgents, item.KnowledgePolicy, encodeJSON(item.SkillIDs), encodeJSON(item.AgentCapabilities), encodeJSON(item.MCPServerIDs),
		timeString(item.CreatedAt), timeString(item.UpdatedAt), timeString(item.CompletedAt),
	)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO task_memory(task_id,current_goal,updated_at) VALUES(?,?,?)`, item.ID, item.CurrentGoal, timeString(item.CreatedAt))
	if err != nil {
		return err
	}
	if err := insertTaskGoalEventTx(ctx, tx, domain.TaskGoalChange{
		ID: domain.NewID("goal"), TaskID: item.ID, GoalAfter: item.CurrentGoal,
		ChangeType: "set", Reason: "Initial task goal", CreatedAt: item.CreatedAt,
	}); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO task_agents(task_id,agent_id,role,status,title,runtime_config_snapshot_id,inherit_main,last_read_sequence,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?)`,
		item.ID, "main", "main", "idle", "Main agent", item.RuntimeConfigSnapshotID, 0, 0,
		timeString(item.CreatedAt), timeString(item.UpdatedAt),
	); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) CreateTaskWithSnapshot(ctx context.Context, snapshot domain.RuntimeConfigSnapshot, item domain.Task) (domain.Task, error) {
	normalizeTaskCollaboration(&item)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.Task{}, err
	}
	defer tx.Rollback()
	if err := insertRuntimeSnapshot(ctx, tx, snapshot); err != nil {
		return domain.Task{}, err
	}
	code, err := nextTaskCodeTx(ctx, tx)
	if err != nil {
		return domain.Task{}, err
	}
	item.Code = code
	if item.ID == "" {
		item.ID = domain.NewTaskID(code)
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO tasks(id,code,project_id,workspace_id,title,original_request,current_goal,status,target_branch,base_commit,task_branch,isolation,worktree_dir,task_workspace_path,runtime_config_snapshot_id,collaboration_mode,max_agents,knowledge_policy,skill_ids_json,agent_capabilities_json,mcp_server_ids_json,created_at,updated_at,completed_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		item.ID, item.Code, item.ProjectID, item.WorkspaceID, item.Title, item.OriginalRequest, item.CurrentGoal, item.Status,
		item.TargetBranch, item.BaseCommit, item.TaskBranch, item.Isolation, item.WorktreeDir, item.TaskWorkspacePath, item.RuntimeConfigSnapshotID,
		item.CollaborationMode, item.MaxAgents, item.KnowledgePolicy, encodeJSON(item.SkillIDs), encodeJSON(item.AgentCapabilities), encodeJSON(item.MCPServerIDs),
		timeString(item.CreatedAt), timeString(item.UpdatedAt), timeString(item.CompletedAt),
	); err != nil {
		return domain.Task{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO task_memory(task_id,current_goal,updated_at) VALUES(?,?,?)`, item.ID, item.CurrentGoal, timeString(item.CreatedAt)); err != nil {
		return domain.Task{}, err
	}
	if err := insertTaskGoalEventTx(ctx, tx, domain.TaskGoalChange{
		ID: domain.NewID("goal"), TaskID: item.ID, GoalAfter: item.CurrentGoal,
		ChangeType: "set", Reason: "Initial task goal", CreatedAt: item.CreatedAt,
	}); err != nil {
		return domain.Task{}, err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO task_agents(task_id,agent_id,role,status,title,runtime_config_snapshot_id,inherit_main,last_read_sequence,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?)`,
		item.ID, "main", "main", "idle", "Main agent", item.RuntimeConfigSnapshotID, 0, 0,
		timeString(item.CreatedAt), timeString(item.UpdatedAt),
	); err != nil {
		return domain.Task{}, err
	}
	if err := bindOnboardingClaim(ctx, tx, "task", item.ID); err != nil {
		return domain.Task{}, err
	}
	return item, tx.Commit()
}

func normalizeTaskCollaboration(item *domain.Task) {
	if item.CollaborationMode == "" {
		item.CollaborationMode = "auto"
	}
	if item.MaxAgents < 1 {
		item.MaxAgents = 3
	}
	if item.KnowledgePolicy == "" {
		item.KnowledgePolicy = "inherit"
	}
	if item.AgentCapabilities == nil {
		item.AgentCapabilities = map[string]bool{}
	}
}

// nextTaskCodeTx computes the next human-friendly code (task-001, task-002, ...)
// inside an open transaction so concurrent task creation cannot collide.
func nextTaskCodeTx(ctx context.Context, tx *sql.Tx) (string, error) {
	var max int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(CAST(substr(code, 6) AS INTEGER)), 0) FROM tasks WHERE code LIKE 'task-%'`).Scan(&max); err != nil {
		return "", err
	}
	return fmt.Sprintf("task-%03d", max+1), nil
}

// BackfillTaskCodes assigns sequential codes to any tasks that predate the code
// column (returned true if any were changed).
func (s *Store) BackfillTaskCodes(ctx context.Context) (int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT id FROM tasks WHERE code='' ORDER BY created_at,id`)
	if err != nil {
		return 0, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	for _, id := range ids {
		code, err := nextTaskCodeTx(ctx, tx)
		if err != nil {
			return 0, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE tasks SET code=? WHERE id=?`, code, id); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return len(ids), nil
}

func scanTask(scanner interface{ Scan(...any) error }) (domain.Task, error) {
	var item domain.Task
	var skillIDsJSON, agentCapabilitiesJSON, mcpServerIDsJSON, createdAt, updatedAt, completedAt, reviewDecisionJSON string
	err := scanner.Scan(
		&item.ID, &item.Code, &item.ProjectID, &item.WorkspaceID, &item.Title, &item.OriginalRequest, &item.CurrentGoal,
		&item.Status, &item.TargetBranch, &item.BaseCommit, &item.TaskBranch, &item.Isolation, &item.WorktreeDir, &item.TaskWorkspacePath,
		&item.RuntimeConfigSnapshotID, &item.CollaborationMode, &item.MaxAgents, &item.KnowledgePolicy, &skillIDsJSON, &agentCapabilitiesJSON, &mcpServerIDsJSON, &createdAt, &updatedAt, &completedAt, &reviewDecisionJSON,
	)
	item.TaskReviewDecision = decodeJSON(reviewDecisionJSON, domain.TaskReviewDecision{})
	item.SkillIDs = decodeJSON(skillIDsJSON, []string{})
	item.AgentCapabilities = decodeJSON(agentCapabilitiesJSON, map[string]bool{})
	item.MCPServerIDs = decodeJSON(mcpServerIDsJSON, []string{})
	item.CreatedAt, item.UpdatedAt, item.CompletedAt = parseTime(createdAt), parseTime(updatedAt), parseTime(completedAt)
	return item, err
}

const taskColumns = `id,code,project_id,workspace_id,title,original_request,current_goal,status,target_branch,base_commit,task_branch,isolation,worktree_dir,task_workspace_path,runtime_config_snapshot_id,collaboration_mode,max_agents,knowledge_policy,skill_ids_json,agent_capabilities_json,mcp_server_ids_json,created_at,updated_at,completed_at,review_decision_json`

func (s *Store) Task(ctx context.Context, id string) (domain.Task, error) {
	return scanTask(s.db.QueryRowContext(ctx, `SELECT `+taskColumns+` FROM tasks WHERE id=?`, id))
}

// TaskByCode looks a Task up by its human-facing code (task-001).
func (s *Store) TaskByCode(ctx context.Context, code string) (domain.Task, error) {
	return scanTask(s.db.QueryRowContext(ctx, `SELECT `+taskColumns+` FROM tasks WHERE code=?`, code))
}

// TasksByReference returns at most two matches so callers can detect ambiguity
// between a legacy persistent ID and a short code, or between duplicate codes.
func (s *Store) TasksByReference(ctx context.Context, id, originalCode, canonicalCode string) ([]domain.Task, error) {
	query := `SELECT ` + taskColumns + ` FROM tasks WHERE id=? OR code IN (?, ?) LIMIT 2`
	rows, err := s.db.QueryContext(ctx, query, id, originalCode, canonicalCode)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var tasks []domain.Task
	for rows.Next() {
		task, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		tasks = append(tasks, task)
	}
	return tasks, rows.Err()
}

func (s *Store) UpdateTaskAgentCapabilities(ctx context.Context, taskID string, capabilities map[string]bool, updatedAt string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE tasks SET agent_capabilities_json=?,updated_at=? WHERE id=?`, encodeJSON(capabilities), updatedAt, taskID)
	return err
}

// ActiveTaskCount counts local Tasks that a control-plane restart can interrupt.
func (s *Store) ActiveTaskCount(ctx context.Context) (int, error) {
	var count int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM tasks WHERE status=?`, domain.TaskActive).Scan(&count)
	return count, err
}

func (s *Store) ListTasks(ctx context.Context, projectID string) ([]domain.Task, error) {
	query := `SELECT ` + taskColumns + ` FROM tasks`
	args := []any{}
	if projectID != "" {
		query += ` WHERE project_id=?`
		args = append(args, projectID)
	}
	return s.listTasks(ctx, query, args...)
}

// TaskSearchIndex avoids decoding goals, permissions and snapshots for every
// off-page task. Mirrors are supplied separately by the caller.
func (s *Store) TaskSearchIndex(ctx context.Context, projectID string) ([]domain.Task, error) {
	query := "SELECT id,code,project_id,workspace_id,title,status,created_at FROM tasks"
	args := []any{}
	if projectID != "" {
		query += " WHERE project_id=?"
		args = append(args, projectID)
	}
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []domain.Task{}
	for rows.Next() {
		var item domain.Task
		var created string
		if err := rows.Scan(&item.ID, &item.Code, &item.ProjectID, &item.WorkspaceID, &item.Title, &item.Status, &created); err != nil {
			return nil, err
		}
		item.CreatedAt = parseTime(created)
		result = append(result, item)
	}
	return result, rows.Err()
}

// FillTaskSearchPage preserves the cursor order and never overwrites a mirror.
func (s *Store) FillTaskSearchPage(ctx context.Context, items []domain.Task) ([]domain.Task, error) {
	for start := 0; start < len(items); start += 200 {
		positions := map[string]int{}
		var ids []any
		for i := start; i < min(start+200, len(items)); i++ {
			if items[i].ReadOnly {
				continue
			}
			positions[items[i].ID] = i
			ids = append(ids, items[i].ID)
		}
		if len(ids) == 0 {
			continue
		}
		full, err := s.listTasks(ctx, "SELECT "+taskColumns+" FROM tasks WHERE id IN ("+placeholders(len(ids))+")", ids...)
		if err != nil {
			return nil, err
		}

		for _, item := range full {
			items[positions[item.ID]] = item
			delete(positions, item.ID)
		}
		for _, pos := range positions {
			items[pos] = domain.Task{}
		}
	}
	return slices.DeleteFunc(items, func(task domain.Task) bool { return task.ID == "" }), nil
}

// ListSyncGraphTasks skips Tasks attached to read-only workspace mirrors,
// matching the eligibility check for the Sync history change queue.
func (s *Store) ListSyncGraphTasks(ctx context.Context, projectID string) ([]domain.Task, error) {
	return s.listTasks(ctx, `SELECT `+taskColumns+` FROM tasks WHERE project_id=?
		AND EXISTS(SELECT 1 FROM workspaces w WHERE w.id=tasks.workspace_id AND w.read_only=0)`, projectID)
}

func (s *Store) listTasks(ctx context.Context, query string, args ...any) ([]domain.Task, error) {
	rows, err := s.db.QueryContext(ctx, query+` ORDER BY created_at DESC,id DESC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []domain.Task{}
	for rows.Next() {
		item, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	return result, rows.Err()
}

// ListTaskCloneSources returns every Task whose Workspace executes on this
// machine. Task lists are paged, so task creation must not derive its source
// picker from the currently loaded list page.
func (s *Store) ListTaskCloneSources(ctx context.Context) ([]domain.Task, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT `+taskColumns+`
		FROM tasks
		WHERE workspace_id IN (
			SELECT id FROM workspaces WHERE locality='local' AND read_only=0
		)
		  AND NOT EXISTS (
			SELECT 1 FROM channel_conversations conversation WHERE conversation.host_task_id=tasks.id
		  )
		ORDER BY updated_at DESC,id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []domain.Task{}
	for rows.Next() {
		item, scanErr := scanTask(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		result = append(result, item)
	}
	return result, rows.Err()
}

func (s *Store) ListTasksPage(ctx context.Context, projectID string, cursorAt time.Time, cursorID string, limit int) ([]domain.Task, bool, error) {
	query := `SELECT ` + taskColumns + ` FROM tasks WHERE 1=1`
	args := []any{}
	if projectID != "" {
		query += ` AND project_id=?`
		args = append(args, projectID)
	}
	if !cursorAt.IsZero() && cursorID != "" {
		// The cursor tracks the ORDER BY column. Comparing it against a different
		// column silently skips or repeats rows at page boundaries.
		query += ` AND (created_at<? OR (created_at=? AND id<?))`
		cursor := timeString(cursorAt)
		args = append(args, cursor, cursor, cursorID)
	}
	query += ` ORDER BY created_at DESC,id DESC LIMIT ?`
	args = append(args, limit+1)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	items := make([]domain.Task, 0, limit+1)
	for rows.Next() {
		item, err := scanTask(rows)
		if err != nil {
			return nil, false, err
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	hasMore := len(items) > limit
	if hasMore {
		items = items[:limit]
	}
	return items, hasMore, nil
}

// TaskAttentionRank is the group a Task sorts into when the list puts the work
// that still needs the owner first: every unfinished or failed status is 0 and
// only completed is 1.
func TaskAttentionRank(status domain.TaskStatus) int {
	if status == domain.TaskCompleted {
		return 1
	}
	return 0
}

const taskAttentionRankSQL = `(CASE WHEN status='completed' THEN 1 ELSE 0 END)`

// ListTasksAttentionPage pages Tasks with every non-completed Task ahead of the
// completed ones, newest first within each group. The cursor carries the group
// as well as the creation time and id, because a cursor without the group
// cannot tell where the open group ends and skips or repeats rows there.
func (s *Store) ListTasksAttentionPage(ctx context.Context, projectID string, cursorRank int, cursorAt time.Time, cursorID string, limit int) ([]domain.Task, bool, error) {
	query := `SELECT ` + taskColumns + ` FROM tasks WHERE 1=1`
	args := []any{}
	if projectID != "" {
		query += ` AND project_id=?`
		args = append(args, projectID)
	}
	if !cursorAt.IsZero() && cursorID != "" {
		query += ` AND (` + taskAttentionRankSQL + `>? OR (` + taskAttentionRankSQL + `=? AND (created_at<? OR (created_at=? AND id<?))))`
		cursor := timeString(cursorAt)
		args = append(args, cursorRank, cursorRank, cursor, cursor, cursorID)
	}
	query += ` ORDER BY ` + taskAttentionRankSQL + ` ASC,created_at DESC,id DESC LIMIT ?`
	args = append(args, limit+1)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	items := make([]domain.Task, 0, limit+1)
	for rows.Next() {
		item, err := scanTask(rows)
		if err != nil {
			return nil, false, err
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	hasMore := len(items) > limit
	if hasMore {
		items = items[:limit]
	}
	return items, hasMore, nil
}

// TaskFacetCounts holds the total number of Tasks behind each list filter.
type TaskFacetCounts struct {
	Status           map[string]int
	Project          map[string]int
	ActiveProject    map[string]int
	LastTaskActiveAt map[string]time.Time
	Device           map[string]int
}

// Device filter keys. They must stay identical to the Web client's
// taskDeviceFilterKey, which produces the value a Task is matched against: a
// mismatch does not fail, it silently empties the device filter.
const (
	TaskDeviceLocalKey      = "local"
	TaskDeviceRemotePrefix  = "remote:"
	TaskDeviceRemoteUnknown = "remote:unknown"
)

func TaskDeviceFilterKey(readOnly bool, ownerDeviceID string) string {
	if !readOnly {
		return TaskDeviceLocalKey
	}
	if ownerDeviceID = strings.TrimSpace(ownerDeviceID); ownerDeviceID == "" {
		return TaskDeviceRemoteUnknown
	}
	return TaskDeviceRemotePrefix + ownerDeviceID
}

// taskFacetMirrorCountsQuery pins the partial index from schema v119. Left to
// itself the planner picks idx_sync_remote_task_objects_task, whose leading
// column cannot filter object_type, so it walks every mirror row (~133k on the
// production database) instead of the ~50 Task rows. Only lightweight scalar
// fields are projected so Go compares parsed timestamps rather than relying on
// SQLite text MAX over variable-precision RFC3339Nano strings.
const taskFacetMirrorCountsQuery = `
	SELECT owner_device_id,
	       json_extract(payload_json,'$.project_id'),
	       json_extract(payload_json,'$.status'),
	       json_extract(payload_json,'$.updated_at'),
	       updated_at
	FROM sync_remote_task_objects INDEXED BY idx_sync_remote_task_objects_task_updated
	WHERE object_type='task'`

// taskFacetMirrorCountsFallbackQuery is the same projection without the index
// hint. It is slower when the planner chooses the unfiltered task index, but it
// still returns the right rows if the v119 partial index is missing.
const taskFacetMirrorCountsFallbackQuery = `
	SELECT owner_device_id,
	       json_extract(payload_json,'$.project_id'),
	       json_extract(payload_json,'$.status'),
	       json_extract(payload_json,'$.updated_at'),
	       updated_at
	FROM sync_remote_task_objects
	WHERE object_type='task'`

func validActivityTime(raw string) time.Time {
	parsed := parseTime(raw)
	if parsed.IsZero() || parsed.UTC().Year() <= 1 {
		return time.Time{}
	}
	return parsed.UTC()
}

// isMissingIndexError reports whether SQLite rejected a query because an
// INDEXED BY hint names an index that does not exist.
func isMissingIndexError(err error) bool {
	return err != nil && strings.Contains(strings.ToLower(err.Error()), "no such index")
}

// queryWithIndexFallback runs query and, only when SQLite says an INDEXED BY
// hint names a missing index, retries fallback. The hint is a planner choice,
// not a correctness requirement, so a migrated or hand-edited database without
// the index must still produce the same rows. Any other error is returned
// unchanged: fallback is deliberately narrower than "query failed".
func (s *Store) queryWithIndexFallback(ctx context.Context, query, fallback string, args ...any) (*sql.Rows, error) {
	return queryWithIndexFallback(ctx, s.db.reader, query, fallback, args...)
}

func queryWithIndexFallback(ctx context.Context, db interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, query, fallback string, args ...any) (*sql.Rows, error) {
	rows, err := db.QueryContext(ctx, query, args...)
	if !isMissingIndexError(err) {
		return rows, err
	}
	return db.QueryContext(ctx, fallback, args...)
}

// TaskFacetCounts reports how many Tasks carry each status, belong to each
// project, and sit on each device. The Task list is paged, so counting the
// loaded page reports wrong numbers as soon as the list outgrows one page;
// these totals always cover the whole set, remote mirrors included.
func (s *Store) TaskFacetCounts(ctx context.Context) (TaskFacetCounts, error) {
	counts := TaskFacetCounts{
		Status:           map[string]int{},
		Project:          map[string]int{},
		ActiveProject:    map[string]int{},
		LastTaskActiveAt: map[string]time.Time{},
		Device:           map[string]int{},
	}
	add := func(project, status, device string, lastActive time.Time) {
		counts.Status[status]++
		counts.Project[project]++
		counts.Device[device]++
		if status == string(domain.TaskActive) {
			counts.ActiveProject[project]++
		}
		if !lastActive.IsZero() && (counts.LastTaskActiveAt[project].IsZero() || lastActive.After(counts.LastTaskActiveAt[project])) {
			counts.LastTaskActiveAt[project] = lastActive
		}
	}
	local, err := s.db.QueryContext(ctx, `SELECT project_id,status,updated_at FROM tasks`)
	if err != nil {
		return counts, err
	}
	defer local.Close()
	for local.Next() {
		var projectID, status string
		var updatedAt sql.NullString
		if err := local.Scan(&projectID, &status, &updatedAt); err != nil {
			return counts, err
		}
		add(projectID, status, TaskDeviceLocalKey, validActivityTime(updatedAt.String))
	}
	if err := local.Err(); err != nil {
		return counts, err
	}
	// Mirrors carry their Task as a synced payload, so the status and project
	// come from the JSON rather than from columns. When payload.updated_at is
	// missing or a zero timestamp, fall back to the mirror row's updated_at.
	mirrors, err := s.queryWithIndexFallback(ctx, taskFacetMirrorCountsQuery, taskFacetMirrorCountsFallbackQuery)
	if err != nil {
		return counts, err
	}
	defer mirrors.Close()
	for mirrors.Next() {
		var owner, projectID, status, payloadUpdatedAt, rowUpdatedAt sql.NullString
		if err := mirrors.Scan(&owner, &projectID, &status, &payloadUpdatedAt, &rowUpdatedAt); err != nil {
			return counts, err
		}
		lastActive := validActivityTime(payloadUpdatedAt.String)
		if lastActive.IsZero() {
			lastActive = validActivityTime(rowUpdatedAt.String)
		}
		add(projectID.String, status.String, TaskDeviceFilterKey(true, owner.String), lastActive)
	}
	return counts, mirrors.Err()
}

// TaskStatusSource describes the writer of this transition, independently of
// who created the Task or sent the message that started a Turn.
type TaskStatusSource string

const (
	TaskStatusSourceDefault    TaskStatusSource = ""
	TaskStatusSourcePetControl TaskStatusSource = "pet_control"
)

type TaskStatusChange struct {
	TaskID   string
	From     domain.TaskStatus
	To       domain.TaskStatus
	At       time.Time
	Source   TaskStatusSource
	PetEvent *PetTaskEvent
}

type TaskStatusListener func(context.Context, TaskStatusChange)

func (s *Store) SetTaskStatusListener(listener TaskStatusListener) {
	s.statusMu.Lock()
	s.statusListener = listener
	s.statusMu.Unlock()
}

func (s *Store) UpdateTaskStatus(ctx context.Context, id string, from, to domain.TaskStatus, updatedAt, completedAt string) error {
	return s.UpdateTaskStatusWithSource(ctx, id, from, to, updatedAt, completedAt, TaskStatusSourceDefault)
}

func (s *Store) UpdateTaskStatusWithSource(ctx context.Context, id string, from, to domain.TaskStatus, updatedAt, completedAt string, source TaskStatusSource) error {
	return s.updateTaskStatus(ctx, id, from, to, updatedAt, completedAt, nil, nil, false, source, nil)
}

// BeginPreparationRetry records the explicit reopen before invoking the
// preparer. If the binding is published and activation is interrupted,
// startup can resume this Task without re-running workspace creation.
func (s *Store) BeginPreparationRetry(ctx context.Context, id string, at time.Time) (bool, error) {
	result, err := s.db.ExecContext(ctx, `
		UPDATE tasks SET status='preparing',preparation_failed=0,updated_at=?
		WHERE id=? AND status='blocked'
		  AND NOT EXISTS (SELECT 1 FROM turns WHERE task_id=tasks.id)
		  AND (preparation_interrupted=1 OR preparation_failed=1)`, timeString(at), id)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n == 1, err
}

// ReopenTaskWithWorkspace publishes the replacement worktree and reopened
// status together. The existing binding is preserved when workspace is nil.
func (s *Store) ReopenTaskWithWorkspace(ctx context.Context, task domain.Task, workspace *domain.Task, updatedAt string, source TaskStatusSource) error {
	return s.updateTaskStatus(ctx, task.ID, task.Status, domain.TaskWaitingUser, updatedAt, "", nil, workspace, true, source, nil)
}

// runnablePendingInboxSQL matches input that is still owed execution in an
// open Round of the Task: pending inbox rows and Main's pending_collaboration
// results whose Round has not reached a terminal status, plus unconfirmed
// live-inbox claims or unconsumed child results whose Turn callback will
// requeue them in that open Round. Terminal Rounds' leftover rows and
// already-claimed/processed/cancelled rows are excluded so completion is never
// blocked by retired work.
const runnablePendingInboxSQL = `
	EXISTS (
		SELECT 1 FROM agent_inbox inbox
		JOIN task_rounds round ON round.id=inbox.round_id
		WHERE inbox.task_id=? AND inbox.status='pending'
		  AND round.status NOT IN ('completed','failed','interrupted')
	) OR EXISTS (
		SELECT 1 FROM agent_inbox inbox
		JOIN task_rounds round ON round.id=inbox.round_id
		WHERE inbox.task_id=? AND inbox.target_agent_id='main' AND inbox.status='pending_collaboration'
		  AND round.status NOT IN ('completed','failed','interrupted')
	) OR EXISTS (
		SELECT 1 FROM task_rounds round
		JOIN turns turn ON turn.round_id=round.id
		JOIN agent_inbox inbox ON inbox.delivered_turn_id=turn.id
		WHERE round.task_id=?
		  AND round.status NOT IN ('completed','failed','interrupted')
		  AND inbox.delivered_turn_id<>''
		  AND (
			(inbox.status='claimed_in_turn' AND (
				inbox.source_kind<>'pet_wake'
				OR CASE WHEN json_valid(inbox.payload_json) THEN json_extract(inbox.payload_json,'$.cancel_on_rollback') END IS NOT 1
			))
			OR (inbox.status='delivered_in_turn' AND inbox.source_kind IN (` + liveInboxResultSources + `))
		  )
	)`

// updateTaskStatus writes the status with a compare-and-set on the current
// value. guardNoActiveTurn additionally makes the write conditional on there
// being no queued/active Turn in the same statement, so guarded transitions
// (completion and reopen) cannot race a scheduler that just created a Turn.
// Guarded completion (guardNoActiveTurn && to == TaskCompleted) also checks
// that no runnable pending input remains in an open Round in the same statement.
func (s *Store) updateTaskStatus(ctx context.Context, id string, from, to domain.TaskStatus, updatedAt, completedAt string, decision *domain.TaskReviewDecision, workspace *domain.Task, guardNoActiveTurn bool, source TaskStatusSource, projection *ChannelProjection) error {
	if err := domain.ValidateTaskTransition(from, to); err != nil {
		return err
	}
	guardNoPendingInbox := guardNoActiveTurn && to == domain.TaskCompleted
	query := `UPDATE tasks SET status=?,updated_at=?,completed_at=?`
	args := []any{to, updatedAt, completedAt}
	if from == domain.TaskPreparing && to == domain.TaskBlocked {
		query += ",preparation_failed=1"
	} else if to != domain.TaskBlocked {
		query += ",preparation_interrupted=0,preparation_failed=0"
	}
	if from == domain.TaskCompleted && to != domain.TaskCompleted || to == domain.TaskCompleted && decision == nil {
		query += `,review_decision_json='{}'`
	} else if decision != nil {
		query += `,review_decision_json=?`
		args = append(args, encodeJSON(*decision))
	}
	if workspace != nil {
		query += `,task_workspace_path=?,base_commit=?,task_branch=?,target_branch=?`
		args = append(args, workspace.TaskWorkspacePath, workspace.BaseCommit, workspace.TaskBranch, workspace.TargetBranch)
	}
	query += ` WHERE id=? AND status=?`
	args = append(args, id, from)
	if from == domain.TaskDraft && to == domain.TaskCancelled {
		// Cancelling a draft is only safe while it never ran and never got a
		// workspace: check both in the same statement so a concurrent start
		// that already prepared it cannot be closed behind its back.
		query += ` AND task_workspace_path='' AND NOT EXISTS (SELECT 1 FROM turns WHERE turns.task_id=tasks.id)`
	}
	if guardNoActiveTurn {
		query += ` AND NOT EXISTS (
			SELECT 1 FROM turns
			WHERE turns.task_id=? AND turns.status IN ('queued','preparing','starting','running','waiting')
		)`
		args = append(args, id)
	}
	if guardNoPendingInbox {
		query += ` AND NOT (` + runnablePendingInboxSQL + `)`
		args = append(args, id, id, id)
	}
	s.statusMu.RLock()
	listener := s.statusListener
	s.statusMu.RUnlock()
	change := TaskStatusChange{TaskID: id, From: from, To: to, Source: source, At: time.Now().UTC()}
	var result sql.Result
	var err error
	watched := listener != nil && change.mayNotifyPet()
	// Publish the memory boundary before a scheduler can see a reopened
	// task. The status compare-and-set and boundary must succeed together.
	lifecycle := guardNoActiveTurn && (to == domain.TaskCompleted || to == domain.TaskWaitingUser)
	if watched || projection != nil || lifecycle {
		result, err = s.writeTaskStatus(ctx, &change, watched, lifecycle, projection, query, args...)
	} else {
		result, err = s.db.ExecContext(ctx, query, args...)
	}
	if err != nil {
		return err
	}
	count, _ := result.RowsAffected()
	if count != 1 {
		if guardNoActiveTurn {
			if guardNoPendingInbox {
				// Read both refusal causes in one snapshot so a concurrent
				// ClaimInboxAndCreateTurn turning pending inbox into a queued
				// Turn cannot slip between two separate queries.
				var hasActive, hasPending bool
				if diagErr := s.db.QueryRowContext(ctx, `
					SELECT EXISTS (
						SELECT 1 FROM turns
						WHERE turns.task_id=? AND turns.status IN ('queued','preparing','starting','running','waiting')
					), (`+runnablePendingInboxSQL+`)`, id, id, id, id,
				).Scan(&hasActive, &hasPending); diagErr == nil {
					if hasActive {
						return ErrActiveTurn
					}
					if hasPending {
						return ErrPendingInbox
					}
				}
			} else if _, activeErr := s.ActiveTurn(ctx, id); activeErr == nil {
				return ErrActiveTurn
			}
		}
		return fmt.Errorf("task status changed concurrently")
	}
	if to.Terminal() {
		s.releaseResources(ctx, id, nil)
	}
	if listener != nil {
		listener(ctx, change)
	}
	return nil
}

// CancelDraftTask closes a draft that never ran (no Turn, no workspace
// binding) through the normal draft -> cancelled transition, so status
// listeners and the compare-and-set behave as for any other status write.
func (s *Store) CancelDraftTask(ctx context.Context, id, updatedAt string, source TaskStatusSource) error {
	return s.updateTaskStatus(ctx, id, domain.TaskDraft, domain.TaskCancelled, updatedAt, "", nil, nil, false, source, nil)
}

// ResetTaskToDraft returns a system-managed Task to draft when it has no
// Turns. It deliberately bypasses the normal transition graph: the pet Task is
// created and started by the server, and a failed automatic start must be
// retryable on the next assistant page load instead of leaving a half-started
// Task. The NOT EXISTS guard keeps a Task that already queued a Turn active.
func (s *Store) ResetTaskToDraft(ctx context.Context, id, updatedAt string) error {
	result, err := s.db.ExecContext(ctx, `
		UPDATE tasks SET status=?,updated_at=?
		WHERE id=? AND status IN (?,?,?,?,?)
		  AND NOT EXISTS (SELECT 1 FROM turns WHERE turns.task_id=tasks.id)`,
		domain.TaskDraft, updatedAt, id,
		domain.TaskPreparing, domain.TaskActive, domain.TaskWaitingUser, domain.TaskBlocked, domain.TaskFailed,
	)
	if err != nil {
		return err
	}
	count, _ := result.RowsAffected()
	if count != 1 {
		return fmt.Errorf("task could not be reset to draft")
	}
	return nil
}

func (s *Store) UpdateTaskOriginalRequest(ctx context.Context, id, request, updatedAt string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE tasks SET original_request=?,updated_at=? WHERE id=?`, request, updatedAt, id)
	return err
}

func (s *Store) UpdateTaskGoal(ctx context.Context, id, goal, updatedAt string) error {
	return s.UpdateTaskGoalWithEvent(ctx, domain.TaskGoalChange{
		TaskID: id, GoalAfter: goal, ChangeType: "revise", Reason: "Goal updated",
		CreatedAt: parseTime(updatedAt),
	})
}

// UpdateTaskGoalIfCurrent changes a Task goal only when it still has the
// expected value. It returns false without writing when the goal has moved on,
// which keeps migrations exact-match and idempotent.
func (s *Store) UpdateTaskGoalIfCurrent(ctx context.Context, id, from, to, updatedAt string) (bool, error) {
	from = strings.TrimSpace(from)
	to = strings.TrimSpace(to)
	if to == "" || from == to {
		return false, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `UPDATE tasks SET current_goal=?,updated_at=? WHERE id=? AND current_goal=?`,
		to, updatedAt, id, from)
	if err != nil {
		return false, err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	if affected != 1 {
		return false, nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE task_memory SET current_goal=?,updated_at=? WHERE task_id=?`,
		to, updatedAt, id); err != nil {
		return false, err
	}
	if err := insertTaskGoalEventTx(ctx, tx, domain.TaskGoalChange{
		ID: domain.NewID("goal"), TaskID: id, GoalBefore: from, GoalAfter: to,
		ChangeType: "revise", Reason: "Migrate pet Task goal to mission",
		CreatedAt: parseTime(updatedAt),
	}); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

func (s *Store) UpdateTaskTitle(ctx context.Context, id, title, updatedAt string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE tasks SET title=?,updated_at=? WHERE id=?`, title, updatedAt, id)
	return err
}

// UpdateTaskCollaboration writes the collaboration mode and Max Agents in one
// write transaction that re-counts the Task's agents as part of the update.
// The caller's own count read can go stale: an agent creation may commit
// between that check and this call. The conditional UPDATE therefore refuses a
// limit below the live agent count (ErrTaskAgentLimitBelowCount) instead of
// writing a limit the Task is already over; existing agents are never revoked.
func (s *Store) UpdateTaskCollaboration(ctx context.Context, id, mode string, maxAgents int, updatedAt string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `
		UPDATE tasks SET collaboration_mode=?,max_agents=?,updated_at=?
		WHERE id=? AND ? >= (SELECT COUNT(*) FROM task_agents WHERE task_id=?)`,
		mode, maxAgents, updatedAt, id, maxAgents, id,
	)
	if err != nil {
		return err
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if changed == 0 {
		var exists int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM tasks WHERE id=?`, id).Scan(&exists); err != nil {
			return err
		}
		if exists == 0 {
			return sql.ErrNoRows
		}
		return ErrTaskAgentLimitBelowCount
	}
	return tx.Commit()
}

func (s *Store) UpdateTaskKnowledgePolicy(ctx context.Context, id, policy, updatedAt string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE tasks SET knowledge_policy=?,updated_at=? WHERE id=?`, policy, updatedAt, id)
	return err
}

func (s *Store) UpdateTaskSkills(ctx context.Context, id string, skillIDs []string, updatedAt string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE tasks SET skill_ids_json=?,updated_at=? WHERE id=?`, encodeJSON(skillIDs), updatedAt, id)
	return err
}

func (s *Store) UpdateTaskRuntimeSnapshot(ctx context.Context, id, snapshotID, updatedAt string) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE tasks SET runtime_config_snapshot_id=?,updated_at=? WHERE id=?`,
		snapshotID, updatedAt, id,
	)
	return err
}

func (s *Store) DeleteTask(ctx context.Context, id string) error {
	return s.deleteTask(ctx, id, false)
}

func (s *Store) DeleteTaskWithSyncTombstone(ctx context.Context, id string) error {
	return s.deleteTask(ctx, id, true)
}

func (s *Store) deleteTask(ctx context.Context, id string, tombstone bool) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	resources := make(deletedTaskResources)
	hashes, err := s.deleteTaskTx(ctx, tx, id, tombstone, resources)
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	resources.release(ctx, s)
	s.removeOrphanedAttachmentBlobs(ctx, hashes)
	s.removeTaskHardwareIOFiles(id)
	return nil
}

// removeTaskHardwareIOFiles deletes a deleted Task's terminal IO files. The
// rows used to cascade with the Task; a failure here is left to the periodic
// maintenance, which removes streams of Tasks that no longer exist.
func (s *Store) removeTaskHardwareIOFiles(taskIDs ...string) {
	for _, taskID := range taskIDs {
		_ = s.RemoveTaskHardwareIO(taskID)
	}
}

// deleteTaskTx removes one Task and its restricting dependents inside the
// caller's transaction. It returns the attachment hashes to prune after the
// transaction commits, because blob removal must not happen on a rollback.
func (s *Store) deleteTaskTx(ctx context.Context, tx *sql.Tx, id string, tombstone bool, resources deletedTaskResources) ([]string, error) {
	if err := resources.capture(ctx, tx, id); err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT sha256 FROM attachments WHERE task_id=?`, id)
	if err != nil {
		return nil, err
	}
	var hashes []string
	for rows.Next() {
		var hash string
		if err := rows.Scan(&hash); err != nil {
			rows.Close()
			return nil, err
		}
		hashes = append(hashes, hash)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	if tombstone {
		var ownerDeviceID string
		var active bool
		if err := tx.QueryRowContext(ctx, `SELECT w.owner_device_id,`+taskHasActiveTurnSQL+` FROM tasks t JOIN workspaces w ON w.id=t.workspace_id WHERE t.id=?`, id).Scan(&ownerDeviceID, &active); err != nil {
			return nil, err
		}
		if active {
			return nil, ErrActiveTurn
		}
		if err := enqueueOwnedGraphDeleteTx(ctx, tx, "task", id, ownerDeviceID, time.Now().UTC()); err != nil {
			return nil, err
		}
	}
	if _, err := s.DeleteMailBindingsForScopeInTx(ctx, tx, domain.MailBindingScopeTask, id); err != nil {
		return nil, err
	}
	// Delete build artifacts before the task cascade removes their attachment
	// rows; build_artifacts.attachment_id is ON DELETE RESTRICT.
	if _, err := tx.ExecContext(ctx, `DELETE FROM build_artifacts WHERE task_id=?`, id); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM task_permission_requests WHERE task_id=?`, id); err != nil {
		return nil, err
	}
	if err := s.purgeTaskChannelReferencesTx(ctx, tx, id, time.Now().UTC()); err != nil {
		return nil, err
	}
	result, err := tx.ExecContext(ctx, `DELETE FROM tasks WHERE id=?`, id)
	if err != nil {
		return nil, err
	}
	if tombstone {
		if n, err := result.RowsAffected(); err != nil {
			return nil, err
		} else if n != 1 {
			return nil, ErrTaskDeleteConflict
		}
	}
	return hashes, nil
}

// purgeTaskChannelReferencesTx clears the channel rows that point at a Task
// with ON DELETE RESTRICT. Routes and subscriptions belong to this Task's own
// channel binding, so they are removed with it. A handoff keeps its record and
// only forgets which Task it created. A conversation that the Task hosts is
// kept and only loses its host pointer: the channel instance still owns its
// inbox and handoff history (both reference conversations with RESTRICT),
// another Task may still be routed into it, and the Owner can bind a new Task
// to it from the channel destination list. Deleting the conversation instead
// would make the chat unrecoverable, because inbound lookup by scope keeps
// returning the row.
func (s *Store) purgeTaskChannelReferencesTx(ctx context.Context, tx *sql.Tx, taskID string, at time.Time) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM channel_subscriptions WHERE source_task_id=?`, taskID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM channel_task_routes WHERE target_task_id=?`, taskID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE channel_handoffs SET created_task_id=NULL,updated_at=? WHERE created_task_id=?`, timeString(at), taskID); err != nil {
		return err
	}
	// Deliveries replay through channel_delivery_outbox.replay_of_id, which is
	// ON DELETE RESTRICT. Deleting the Task cascades its channel_source_events
	// and then their deliveries; a replay row still pointing at an earlier
	// delivery makes SQLite refuse to delete that delivery, even though it is
	// cascading in the same statement. ReplayChannelDelivery copies the source
	// event, so both rows belong to this Task and clearing the link here covers
	// every replay generation.
	if _, err := tx.ExecContext(ctx, `UPDATE channel_delivery_outbox SET replay_of_id=NULL,updated_at=?
		WHERE replay_of_id IS NOT NULL
		  AND source_event_sequence IN (SELECT sequence FROM channel_source_events WHERE task_id=?)`,
		timeString(at), taskID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE channel_conversations SET host_task_id=NULL,updated_at=? WHERE host_task_id=?`, timeString(at), taskID)
	return err
}

func (s *Store) removeOrphanedAttachmentBlobs(ctx context.Context, hashes []string) {
	if len(hashes) == 0 {
		return
	}
	// Reserve the SQLite writer until unlinking is done. Publishers and
	// transfers of the same hash cannot insert a reference after our check.
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return
	}
	defer tx.Rollback()
	seen := make(map[string]bool, len(hashes))
	for _, hash := range hashes {
		if seen[hash] || len(hash) != 64 || strings.ContainsAny(hash, `/\`) {
			continue
		}
		seen[hash] = true
		var references int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM attachments WHERE sha256=?`, hash).Scan(&references); err == nil && references == 0 {
			_ = os.Remove(filepath.Join(s.dataDir, "attachments", "blobs", hash[:2], hash))
		}
	}
}

func (s *Store) DeleteRuntimeSnapshot(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM runtime_config_snapshots WHERE id=?`, id)
	return err
}

func (s *Store) UpdateTaskWorkspace(ctx context.Context, id, path, baseCommit, branch, targetBranch, updatedAt string) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE tasks SET task_workspace_path=?,base_commit=?,task_branch=?,target_branch=?,updated_at=? WHERE id=?`,
		path, baseCommit, branch, targetBranch, updatedAt, id,
	)
	return err
}

func (s *Store) AddMessage(ctx context.Context, item domain.Message) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO messages(id,task_id,turn_id,role,sender,content,created_at) VALUES(?,?,?,?,?,?,?)`,
		item.ID, item.TaskID, item.TurnID, item.Role, item.Sender, item.Content, timeString(item.CreatedAt))
	return err
}

func (s *Store) LinkMessageTurn(ctx context.Context, messageID, turnID string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE messages SET turn_id=? WHERE id=?`, turnID, messageID)
	return err
}

const listMessagesSQL = `SELECT id,task_id,turn_id,role,sender,content,source,client_request_id,created_at FROM messages WHERE task_id=? ORDER BY created_at,id`

func (s *Store) ListMessages(ctx context.Context, taskID string) ([]domain.Message, error) {
	rows, err := s.db.QueryContext(ctx, listMessagesSQL, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []domain.Message
	for rows.Next() {
		var item domain.Message
		var createdAt string
		if err := rows.Scan(&item.ID, &item.TaskID, &item.TurnID, &item.Role, &item.Sender, &item.Content, &item.Source, &item.ClientRequestID, &createdAt); err != nil {
			return nil, err
		}
		item.CreatedAt = parseTime(createdAt)
		result = append(result, item)
	}
	return result, rows.Err()
}

func (s *Store) CreateTurn(ctx context.Context, item domain.Turn) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := insertTurnTx(ctx, tx, item); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) ActiveTurn(ctx context.Context, taskID string) (domain.Turn, error) {
	return scanTurn(s.db.QueryRowContext(ctx, `
		SELECT `+turnColumns+` FROM turns
		WHERE task_id=? AND status IN ('queued','preparing','starting','running','waiting')
		ORDER BY sequence DESC LIMIT 1`,
		taskID,
	))
}

func scanTurn(scanner interface{ Scan(...any) error }) (domain.Turn, error) {
	var item domain.Turn
	var queuedAt, preparedAt, startedAt, finishedAt string
	var contextReadyAt, sessionReadyAt, firstEventAt, lastActivityAt, stalledAt, backendFinishedAt string
	var exitCode sql.NullInt64
	var required int
	var usage string
	err := scanner.Scan(
		&item.ID, &item.TaskID, &item.AgentID, &item.Sequence, &item.InputMessageID, &item.Status,
		&item.WaitingReason, &item.BackendSessionID, &item.RuntimeConfigSnapshotID,
		&queuedAt, &preparedAt, &startedAt, &finishedAt, &exitCode, &item.Result, &item.Error,
		&item.RoundID, &item.ParentTurnID, &item.Attempt, &item.Generation, &required, &item.Title, &item.Instruction,
		&item.ContextWindow, &item.PromptChars, &item.PromptSnapshot, &item.InboxBatchID, &usage,
		&item.ChannelReplyDecision, &contextReadyAt, &sessionReadyAt, &firstEventAt, &lastActivityAt, &stalledAt, &backendFinishedAt,
	)
	item.QueuedAt, item.PreparedAt = parseTime(queuedAt), parseTime(preparedAt)
	item.StartedAt, item.FinishedAt = parseTime(startedAt), parseTime(finishedAt)
	item.ContextReadyAt, item.SessionReadyAt = parseTime(contextReadyAt), parseTime(sessionReadyAt)
	item.FirstEventAt, item.LastActivityAt = parseTime(firstEventAt), parseTime(lastActivityAt)
	item.StalledAt, item.BackendFinishedAt = parseTime(stalledAt), parseTime(backendFinishedAt)
	item.QueuedAtMS = unixMilli(item.QueuedAt)
	item.PreparedAtMS = unixMilli(item.PreparedAt)
	item.StartedAtMS = unixMilli(item.StartedAt)
	item.FinishedAtMS = unixMilli(item.FinishedAt)
	item.ContextReadyAtMS = unixMilli(item.ContextReadyAt)
	item.SessionReadyAtMS = unixMilli(item.SessionReadyAt)
	item.FirstEventAtMS = unixMilli(item.FirstEventAt)
	item.LastActivityAtMS = unixMilli(item.LastActivityAt)
	item.StalledAtMS = unixMilli(item.StalledAt)
	item.BackendFinishedAtMS = unixMilli(item.BackendFinishedAt)
	item.Required = required != 0
	item.Usage = decodeJSON(usage, map[string]any{})
	if exitCode.Valid {
		value := int(exitCode.Int64)
		item.ExitCode = &value
	}
	return item, err
}

const turnColumns = `id,task_id,agent_id,sequence,input_message_id,status,waiting_reason,backend_session_id,runtime_config_snapshot_id,queued_at,prepared_at,started_at,finished_at,exit_code,result,error,round_id,parent_turn_id,attempt,generation,required,title,instruction,context_window,prompt_chars,prompt_snapshot,inbox_batch_id,usage_json,channel_reply_decision,context_ready_at,session_ready_at,first_event_at,last_activity_at,stalled_at,backend_finished_at`

func (s *Store) TaskTurnCount(ctx context.Context, taskID string) (int, error) {
	var count int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM turns WHERE task_id=?`, taskID).Scan(&count)
	return count, err
}

// TaskHasUserMessage reports whether the Task has any user message (from
// the owner or the pet), queued or delivered (idx_messages_task).
func (s *Store) TaskHasUserMessage(ctx context.Context, taskID string) (bool, error) {
	var found bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM messages WHERE task_id=? AND role='user')`, taskID).Scan(&found)
	return found, err
}

func (s *Store) Turn(ctx context.Context, id string) (domain.Turn, error) {
	return scanTurn(s.db.QueryRowContext(ctx, `SELECT `+turnColumns+` FROM turns WHERE id=?`, id))
}

// FirstMainTurn is a Task's first Turn of its main Agent (idx_turns_agent).
func (s *Store) FirstMainTurn(ctx context.Context, taskID string) (domain.Turn, error) {
	return scanTurn(s.db.QueryRowContext(ctx, `SELECT `+turnColumns+` FROM turns WHERE task_id=? AND agent_id='main' ORDER BY sequence LIMIT 1`, taskID))
}

// LatestInboxRequestTurn finds the newest request with exactly this content
// and source in a Task's main inbox, and the Turn that answered it. found is
// false when there is no such request; turn.ID stays empty while the request
// waits for a Turn (status tells pending from cancelled).
func (s *Store) LatestInboxRequestTurn(ctx context.Context, taskID, sourceKind, content string) (status string, turn domain.Turn, found bool, err error) {
	var batchID string
	err = s.db.QueryRowContext(ctx, `
		SELECT status,batch_id FROM agent_inbox
		WHERE task_id=? AND target_agent_id='main' AND source_kind=? AND content=?
		ORDER BY sequence DESC LIMIT 1`, taskID, sourceKind, content).Scan(&status, &batchID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", domain.Turn{}, false, nil
	}
	if err != nil || batchID == "" {
		return status, domain.Turn{}, err == nil, err
	}
	turn, err = scanTurn(s.db.QueryRowContext(ctx, `SELECT `+turnColumns+` FROM turns
		WHERE task_id=? AND agent_id='main' AND inbox_batch_id=? ORDER BY sequence DESC LIMIT 1`, taskID, batchID))
	if errors.Is(err, sql.ErrNoRows) {
		return status, domain.Turn{}, true, nil
	}
	return status, turn, err == nil, err
}

// ListTurns reads every column of every Turn of a Task, prompt snapshots
// included. A long-lived Task makes that tens of megabytes; prefer the
// bounded reads in turn_history.go unless the caller needs it all.
func (s *Store) ListTurns(ctx context.Context, taskID string) ([]domain.Turn, error) {
	return s.listTurnsWith(ctx, `SELECT `+turnColumns+` FROM turns WHERE task_id=? ORDER BY sequence`, taskID)
}

// The task list totals tokens per Turn, and those totals only read the
// session, snapshot, sequence and usage fields. A full Turn also carries
// result, prompt_snapshot and instruction; across one list page those reach
// tens of megabytes (task-341 measured ~34MB for 50 Tasks), so the list
// projection below deliberately leaves the wide text columns in SQLite and
// returns partial Turns. Callers must not read other fields of these Turns.
const turnTokenUsageColumns = `id,task_id,sequence,backend_session_id,runtime_config_snapshot_id,usage_json`

// turnTokenUsageQuery returns both forms of the projection query. The hinted
// one pins the schema v134 covering index: left to itself SQLite prefers the
// narrower idx_turns_task and then visits every wide row page for the usage
// column, which is exactly the I/O this query exists to avoid. The fallback
// keeps a hand-edited or partially migrated database working, like
// TaskFacetCounts does for its index hint. Kept apart from
// ListTurnTokenUsageForTasks so tests can assert the exact column list: adding
// a wide column such as prompt_snapshot back here silently undoes the list
// optimization.
func turnTokenUsageQuery(taskIDs []string) (hinted, fallback string, args []any) {
	args = make([]any, 0, len(taskIDs))
	for _, id := range taskIDs {
		args = append(args, id)
	}
	tail := ` WHERE task_id IN (` + placeholders(len(taskIDs)) + `) ORDER BY task_id,sequence`
	fallback = `SELECT ` + turnTokenUsageColumns + ` FROM turns` + tail
	hinted = `SELECT ` + turnTokenUsageColumns + ` FROM turns INDEXED BY idx_turns_token_usage` + tail
	return hinted, fallback, args
}

// ListTurnTokenUsageForTasks loads only the Turn fields taskTotalTokens needs
// for a list page. The returned Turns are partial: ID, TaskID, Sequence,
// BackendSessionID, RuntimeConfigSnapshotID and Usage are populated; every
// other field is zero.
func (s *Store) ListTurnTokenUsageForTasks(ctx context.Context, taskIDs []string) (map[string][]domain.Turn, error) {
	result := make(map[string][]domain.Turn, len(taskIDs))
	if len(taskIDs) == 0 {
		return result, nil
	}
	for _, id := range taskIDs {
		result[id] = []domain.Turn{}
	}
	hinted, fallback, args := turnTokenUsageQuery(taskIDs)
	rows, err := s.queryWithIndexFallback(ctx, hinted, fallback, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var item domain.Turn
		var usage string
		if err := rows.Scan(&item.ID, &item.TaskID, &item.Sequence, &item.BackendSessionID, &item.RuntimeConfigSnapshotID, &usage); err != nil {
			return nil, err
		}
		item.Usage = decodeJSON(usage, map[string]any{})
		result[item.TaskID] = append(result[item.TaskID], item)
	}
	return result, rows.Err()
}

// ListTurnsForTasks loads turn histories for a task list in one query. It is
// intended for list-level aggregation where calling ListTurns per task would
// amplify database work linearly.
func (s *Store) ListTurnsForTasks(ctx context.Context, taskIDs []string) (map[string][]domain.Turn, error) {
	result := make(map[string][]domain.Turn, len(taskIDs))
	if len(taskIDs) == 0 {
		return result, nil
	}
	args := make([]any, 0, len(taskIDs))
	for _, id := range taskIDs {
		args = append(args, id)
		result[id] = []domain.Turn{}
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+turnColumns+` FROM turns WHERE task_id IN (`+placeholders(len(taskIDs))+`) ORDER BY task_id,sequence`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		item, err := scanTurn(rows)
		if err != nil {
			return nil, err
		}
		result[item.TaskID] = append(result[item.TaskID], item)
	}
	return result, rows.Err()
}

func (s *Store) PreviousTurnUsage(ctx context.Context, turn domain.Turn) (map[string]any, error) {
	previous, err := s.PreviousTurnForSession(ctx, turn)
	if err != nil {
		return nil, err
	}
	return previous.Usage, nil
}

func (s *Store) PreviousTurnForSession(ctx context.Context, turn domain.Turn) (domain.Turn, error) {
	if turn.BackendSessionID == "" {
		return domain.Turn{}, sql.ErrNoRows
	}
	return scanTurn(s.db.QueryRowContext(ctx, `
		SELECT `+turnColumns+` FROM turns
		WHERE task_id=? AND agent_id=? AND sequence<? AND backend_session_id=?
		  AND status IN ('succeeded','failed','interrupted','blocked')
		ORDER BY sequence DESC LIMIT 1`,
		turn.TaskID, turn.AgentID, turn.Sequence, turn.BackendSessionID,
	))
}

func (s *Store) UpdateTurn(ctx context.Context, item domain.Turn, from domain.TurnStatus) error {
	if item.Status.Terminal() {
		return s.finishTurn(ctx, item, from, nil, false, nil)
	}
	return writeTurn(ctx, s.db, item, from)
}

// UpdateTurnRuntimeSnapshot switches the runtime a not-yet-executed Turn will
// use. Channel host Tasks use it to start each new message from the primary
// model again without rewriting the Task's persisted runtime.
func (s *Store) UpdateTurnRuntimeSnapshot(ctx context.Context, id, snapshotID string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE turns SET runtime_config_snapshot_id=? WHERE id=?`, snapshotID, id)
	return err
}

// FinishTurn commits the provider session snapshot and the terminal turn
// together. A losing terminal transition cannot publish a new baseline.
func (s *Store) FinishTurn(ctx context.Context, item domain.Turn, from domain.TurnStatus, session domain.BackendSession, supersede bool) error {
	return s.FinishTurnWithReply(ctx, item, from, session, supersede, nil)
}

// FinishTurnWithReply records the obligation to write a single reply in the
// terminal transaction. Pass nil for a Turn with no reply or its own writer.
func (s *Store) FinishTurnWithReply(ctx context.Context, item domain.Turn, from domain.TurnStatus, session domain.BackendSession, supersede bool, reply *TurnReplyIntent) error {
	if !item.Status.Terminal() {
		return fmt.Errorf("finish turn requires a terminal status")
	}
	if from.Terminal() {
		return fmt.Errorf("turn is already terminal")
	}
	return s.finishTurn(ctx, item, from, &session, supersede, reply)
}

const runtimeAccountIdentityChangedSQL = `(frozen.account_mode<>configured.account_mode
	OR frozen.codex_account_id<>configured.codex_account_id
	OR frozen.agy_account_id<>configured.agy_account_id
 OR frozen.claude_account_id<>configured.claude_account_id
	OR (frozen.account_mode<>'' AND frozen.backend<>configured.backend))`

func (s *Store) finishTurn(ctx context.Context, item domain.Turn, from domain.TurnStatus, session *domain.BackendSession, supersede bool, reply *TurnReplyIntent) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var taskID, agentID, oldSessionID, oldRaw string
	var sequence int
	err = tx.QueryRowContext(ctx, `SELECT task_id,agent_id,sequence,backend_session_id,usage_json FROM turns WHERE id=? AND status=?`,
		item.ID, from).Scan(&taskID, &agentID, &sequence, &oldSessionID, &oldRaw)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("turn status changed concurrently")
	}
	if err != nil {
		return err
	}
	var accountChanged bool
	if !from.Terminal() {
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(
			SELECT 1 FROM turns t
			JOIN runtime_config_snapshots frozen ON frozen.id=t.runtime_config_snapshot_id
			JOIN task_agents a ON a.task_id=t.task_id AND a.agent_id=t.agent_id
			JOIN runtime_config_snapshots configured ON configured.id=a.runtime_config_snapshot_id
			WHERE t.id=? AND `+runtimeAccountIdentityChangedSQL+`)`, item.ID).Scan(&accountChanged); err != nil {
			return err
		}
	}
	if accountChanged || (session != nil && supersede) {
		keepSessionID := ""
		if !accountChanged && session != nil {
			keepSessionID = session.ID
		}
		if _, err := tx.ExecContext(ctx, `UPDATE backend_sessions SET status='superseded'
			WHERE task_id=? AND agent_id=? AND status='active' AND id<>?`, taskID, agentID, keepSessionID); err != nil {
			return err
		}
	}
	if session != nil {
		if session.TaskID != taskID || session.AgentID != agentID || session.ID == "" || session.ID != item.BackendSessionID {
			return fmt.Errorf("backend session does not belong to the turn")
		}
		if accountChanged {
			session.Status = "superseded"
		}
		if err := upsertBackendSession(ctx, tx, *session, true); err != nil {
			return err
		}
	}
	if err := writeTurn(ctx, tx, item, from); err != nil {
		return err
	}
	if item.Status.Terminal() && agentID != "main" {
		if err := cancelTurnSteeringTx(ctx, tx, item.ID, time.Now().UTC()); err != nil {
			return err
		}
	}
	if reply != nil {
		if item.Status != domain.TurnSucceeded || item.Result == "" || item.TaskID != taskID || item.AgentID != agentID {
			return fmt.Errorf("invalid pending Turn reply")
		}
		if err := queueTurnReply(ctx, tx, item, *reply); err != nil {
			return fmt.Errorf("queue turn reply: %w", err)
		}
	}
	var previous map[string]any
	if from.Terminal() {
		previous = decodeJSON(oldRaw, map[string]any{})
	}
	currentRaw := encodeJSON(item.Usage)
	current := decodeJSON(currentRaw, map[string]any{})
	switch {
	case oldSessionID != item.BackendSessionID && len(previous) > 0:
		if err := updateSessionUsage(ctx, tx, taskID, agentID, oldSessionID, sequence, previous, nil); err != nil {
			return err
		}
		previous = nil
	case from.Terminal() && oldSessionID == item.BackendSessionID && oldRaw == currentRaw && session == nil:
		return tx.Commit()
	}
	if err := updateSessionUsage(ctx, tx, taskID, agentID, item.BackendSessionID, sequence, previous, current); err != nil {
		return err
	}
	return tx.Commit()
}

func writeTurn(ctx context.Context, exec sqlExecer, item domain.Turn, from domain.TurnStatus) error {
	if err := domain.ValidateTurnTransition(from, item.Status); err != nil {
		return err
	}
	result, err := exec.ExecContext(ctx, `
		UPDATE turns SET status=?,waiting_reason=?,backend_session_id=?,prepared_at=?,started_at=?,finished_at=?,exit_code=?,result=?,error=?,context_window=?,prompt_chars=?,prompt_snapshot=?,usage_json=?,
			channel_reply_decision=CASE WHEN ?='' THEN channel_reply_decision ELSE ? END,
			context_ready_at=?,session_ready_at=?,first_event_at=?,last_activity_at=?,stalled_at=?,backend_finished_at=?
		WHERE id=? AND status=?`,
		item.Status, item.WaitingReason, item.BackendSessionID, timeString(item.PreparedAt), timeString(item.StartedAt),
		timeString(item.FinishedAt), item.ExitCode, item.Result, item.Error, item.ContextWindow, item.PromptChars,
		item.PromptSnapshot, encodeJSON(item.Usage), item.ChannelReplyDecision, item.ChannelReplyDecision, timeString(item.ContextReadyAt), timeString(item.SessionReadyAt),
		timeString(item.FirstEventAt), timeString(item.LastActivityAt), timeString(item.StalledAt), timeString(item.BackendFinishedAt), item.ID, from,
	)
	if err != nil {
		return err
	}
	count, _ := result.RowsAffected()
	if count != 1 {
		return fmt.Errorf("turn status changed concurrently")
	}
	return nil
}

func (s *Store) SetTurnChannelReplyDecision(ctx context.Context, turnID, taskID, agentID, decision string) error {
	result, err := s.db.ExecContext(ctx, `
		UPDATE turns SET channel_reply_decision=?
		WHERE id=? AND task_id=? AND agent_id=?
		  AND status IN ('queued','preparing','starting','running','waiting')`,
		decision, turnID, taskID, agentID)
	if err != nil {
		return err
	}
	if count, _ := result.RowsAffected(); count != 1 {
		return fmt.Errorf("turn is no longer active")
	}
	return nil
}

func (s *Store) UpsertBackendSession(ctx context.Context, item domain.BackendSession) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := upsertBackendSession(ctx, tx, item, false); err != nil {
		return err
	}
	if err := updateSessionUsage(ctx, tx, item.TaskID, item.AgentID, item.ID, 0, nil, nil); err != nil {
		return err
	}
	return tx.Commit()
}

func upsertBackendSession(ctx context.Context, exec sqlExecer, item domain.BackendSession, preserveClosed bool) error {
	_, err := exec.ExecContext(ctx, `
		INSERT INTO backend_sessions(id,task_id,agent_id,workspace_id,backend,model_id,env_group_revision,codex_account_id,agy_account_id,claude_account_id,identity_context,provider_session_id,status,context_usage_json,created_at,last_used_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET model_id=excluded.model_id,env_group_revision=excluded.env_group_revision,
			codex_account_id=excluded.codex_account_id,agy_account_id=excluded.agy_account_id,claude_account_id=excluded.claude_account_id,identity_context=excluded.identity_context,
			provider_session_id=excluded.provider_session_id,
			status=CASE WHEN ? AND backend_sessions.status<>'active' THEN backend_sessions.status ELSE excluded.status END,
			context_usage_json=excluded.context_usage_json,last_used_at=excluded.last_used_at`,
		item.ID, item.TaskID, item.AgentID, item.WorkspaceID, item.Backend, item.ModelID, item.EnvGroupRevision,
		item.CodexAccountID, item.AgyAccountID, item.ClaudeAccountID, item.IdentityContext, item.ProviderSession, item.Status, item.ContextUsageJSON, timeString(item.CreatedAt), timeString(item.LastUsedAt), preserveClosed,
	)
	return err
}

// ReusableDSHBackendSession finds the active DSH session across model changes.
// The caller must still validate that both models share one provider security
// domain before resuming it.
func (s *Store) ReusableDSHBackendSession(ctx context.Context, taskID, agentID, workspaceID, identityContext string) (domain.BackendSession, error) {
	return scanBackendSession(s.db.QueryRowContext(ctx, `
		SELECT `+backendSessionColumns+`
		FROM backend_sessions
		WHERE task_id=? AND agent_id=? AND workspace_id=? AND backend='dsh' AND identity_context=?
		  AND status='active'
		ORDER BY last_used_at DESC LIMIT 1`,
		taskID, agentID, workspaceID, identityContext,
	))
}

const backendSessionColumns = `id,task_id,agent_id,workspace_id,backend,model_id,env_group_revision,codex_account_id,agy_account_id,claude_account_id,identity_context,provider_session_id,status,context_usage_json,created_at,last_used_at`

func scanBackendSession(scanner interface{ Scan(...any) error }) (domain.BackendSession, error) {
	var item domain.BackendSession
	var createdAt, lastUsedAt string
	err := scanner.Scan(
		&item.ID, &item.TaskID, &item.AgentID, &item.WorkspaceID, &item.Backend, &item.ModelID,
		&item.EnvGroupRevision, &item.CodexAccountID, &item.AgyAccountID, &item.ClaudeAccountID, &item.IdentityContext, &item.ProviderSession, &item.Status, &item.ContextUsageJSON,
		&createdAt, &lastUsedAt,
	)
	item.CreatedAt, item.LastUsedAt = parseTime(createdAt), parseTime(lastUsedAt)
	return item, err
}

func (s *Store) ReusableBackendSession(ctx context.Context, taskID, agentID, workspaceID, backend, modelID string, envRevision int, codexAccountID, identityContext string) (domain.BackendSession, error) {
	return s.ReusableBackendSessionForAccounts(ctx, taskID, agentID, workspaceID, backend, modelID, envRevision, codexAccountID, "", "", identityContext)
}

func (s *Store) ReusableBackendSessionForAccounts(ctx context.Context, taskID, agentID, workspaceID, backend, modelID string, envRevision int, codexAccountID, agyAccountID, claudeAccountID, identityContext string) (domain.BackendSession, error) {
	return scanBackendSession(s.db.QueryRowContext(ctx, `
		SELECT `+backendSessionColumns+`
		FROM backend_sessions
		WHERE task_id=? AND agent_id=? AND workspace_id=? AND backend=? AND model_id=? AND env_group_revision=? AND codex_account_id=? AND agy_account_id=? AND claude_account_id=? AND identity_context=?
		  AND status='active'
		ORDER BY last_used_at DESC LIMIT 1`,
		taskID, agentID, workspaceID, backend, modelID, envRevision, codexAccountID, agyAccountID, claudeAccountID, identityContext,
	))
}

func (s *Store) ListBackendSessionsForAgent(ctx context.Context, taskID, agentID string) ([]domain.BackendSession, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT `+backendSessionColumns+`
		FROM backend_sessions
		WHERE task_id=? AND agent_id=?
		ORDER BY created_at`,
		taskID, agentID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []domain.BackendSession
	for rows.Next() {
		item, err := scanBackendSession(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	return result, rows.Err()
}

func (s *Store) ListBackendSessionsForTask(ctx context.Context, taskID string) ([]domain.BackendSession, error) {
	return s.listTaskSessions(ctx, taskID, "")
}

func (s *Store) ActiveBackendSessionsForTask(ctx context.Context, taskID string) ([]domain.BackendSession, error) {
	return s.listTaskSessions(ctx, taskID, " AND status='active'")
}

func (s *Store) listTaskSessions(ctx context.Context, taskID, filter string) ([]domain.BackendSession, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT `+backendSessionColumns+`
		FROM backend_sessions
		WHERE task_id=?`+filter+`
		ORDER BY created_at`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []domain.BackendSession
	for rows.Next() {
		item, err := scanBackendSession(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	return result, rows.Err()
}

// ListBackendSessionsForTasks is the batch companion to
// ListBackendSessionsForTask for list-level token aggregation.
func (s *Store) ListBackendSessionsForTasks(ctx context.Context, taskIDs []string) (map[string][]domain.BackendSession, error) {
	result := make(map[string][]domain.BackendSession, len(taskIDs))
	if len(taskIDs) == 0 {
		return result, nil
	}
	args := make([]any, 0, len(taskIDs))
	for _, id := range taskIDs {
		args = append(args, id)
		result[id] = []domain.BackendSession{}
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+backendSessionColumns+` FROM backend_sessions WHERE task_id IN (`+placeholders(len(taskIDs))+`) ORDER BY task_id,created_at`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		item, err := scanBackendSession(rows)
		if err != nil {
			return nil, err
		}
		result[item.TaskID] = append(result[item.TaskID], item)
	}
	return result, rows.Err()
}

func (s *Store) TaskMemory(ctx context.Context, taskID string) (domain.TaskMemory, error) {
	item, err := readTaskMemory(ctx, s.db, taskID)
	if err != nil {
		return item, err
	}
	item.GoalHistory, err = s.TaskGoalHistory(ctx, taskID, 20)
	return item, err
}

func readTaskMemory(ctx context.Context, query interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, taskID string) (domain.TaskMemory, error) {
	var item domain.TaskMemory
	var nextSteps, constraints, openQuestions, lines, extra, statusUpdatedAt, updatedAt, writes string
	err := query.QueryRowContext(ctx, `
		SELECT task_id,current_goal,status,status_turn_id,status_updated_at,next_steps_json,constraints_json,open_questions_json,lines_json,extra_json,updated_at,writes_json,`+memoryEpochSQL+`
		FROM task_memory WHERE task_id=?`, taskID).
		Scan(&item.TaskID, &item.CurrentGoal, &item.Status, &item.StatusTurnID, &statusUpdatedAt,
			&nextSteps, &constraints, &openQuestions, &lines, &extra, &updatedAt, &writes, &item.Epoch)
	item.Writes = decodeJSON(writes, domain.MemoryWrites{})
	item.EpochKnown = err == nil
	item.StatusUpdatedAt = parseTime(statusUpdatedAt)
	item.NextSteps = decodeJSON(nextSteps, []string{})
	item.Constraints = decodeJSON(constraints, []domain.TaskMemoryNote{})
	item.OpenQuestions = decodeJSON(openQuestions, []string{})
	item.Lines = decodeJSON[[]domain.TaskLine](lines, nil)
	item.Extra = decodeJSON(extra, map[string]any{})
	item.UpdatedAt = parseTime(updatedAt)
	return item, err
}

func (s *Store) TaskGoalHistory(ctx context.Context, taskID string, limit int) ([]domain.TaskGoalChange, error) {
	if limit <= 0 || limit > 20 {
		limit = 20
	}
	return s.taskGoalHistory(ctx, taskID, limit)
}

// TaskLifecycleMemory reads the state card with its full goal history. The
// ordinary state-card endpoint keeps its existing twenty-event limit.
func (s *Store) TaskLifecycleMemory(ctx context.Context, taskID string) (domain.TaskMemory, error) {
	item, err := readTaskMemory(ctx, s.db, taskID)
	if err != nil && err != sql.ErrNoRows {
		return item, err
	}
	item.GoalHistory, err = s.taskGoalHistory(ctx, taskID, -1)
	return item, err
}

func (s *Store) taskGoalHistory(ctx context.Context, taskID string, limit int) ([]domain.TaskGoalChange, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT sequence,id,task_id,round_id,turn_id,source_message_id,
		       goal_before,goal_after,change_type,reason,created_at
		FROM (
			SELECT sequence,id,task_id,round_id,turn_id,source_message_id,
			       goal_before,goal_after,change_type,reason,created_at
			FROM task_goal_events
			WHERE task_id=?
			ORDER BY sequence DESC
			LIMIT ?
		)
		ORDER BY sequence`, taskID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []domain.TaskGoalChange{}
	for rows.Next() {
		var item domain.TaskGoalChange
		var createdAt string
		if err := rows.Scan(
			&item.Sequence, &item.ID, &item.TaskID, &item.RoundID, &item.TurnID,
			&item.SourceMessageID, &item.GoalBefore, &item.GoalAfter,
			&item.ChangeType, &item.Reason, &createdAt,
		); err != nil {
			return nil, err
		}
		item.CreatedAt = parseTime(createdAt)
		result = append(result, item)
	}
	return result, rows.Err()
}

func (s *Store) UpdateTaskGoalWithEvent(ctx context.Context, event domain.TaskGoalChange) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := updateTaskGoalWithEvent(ctx, tx, event); err != nil {
		return err
	}
	return tx.Commit()
}

func updateTaskGoalWithEvent(ctx context.Context, tx *sql.Tx, event domain.TaskGoalChange) error {
	if err := tx.QueryRowContext(ctx, `SELECT current_goal FROM tasks WHERE id=?`, event.TaskID).Scan(&event.GoalBefore); err != nil {
		return err
	}
	event.GoalAfter = strings.TrimSpace(event.GoalAfter)
	event.Reason = strings.TrimSpace(event.Reason)
	event.ChangeType = strings.TrimSpace(event.ChangeType)
	if event.GoalAfter == "" || event.Reason == "" || !validGoalChangeType(event.ChangeType) {
		return fmt.Errorf("invalid task goal change")
	}
	if event.ID == "" {
		event.ID = domain.NewID("goal")
	}
	if event.CreatedAt.IsZero() {
		event.CreatedAt = time.Now().UTC()
	}
	if event.GoalBefore == event.GoalAfter && event.ChangeType != "pause" &&
		event.ChangeType != "resume" && event.ChangeType != "complete" && event.ChangeType != "reopen" {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE tasks SET current_goal=?,updated_at=? WHERE id=?`,
		event.GoalAfter, timeString(event.CreatedAt), event.TaskID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE task_memory SET current_goal=?,updated_at=? WHERE task_id=?`,
		event.GoalAfter, timeString(event.CreatedAt), event.TaskID); err != nil {
		return err
	}
	return insertTaskGoalEventTx(ctx, tx, event)
}

func validGoalChangeType(value string) bool {
	switch value {
	case "set", "revise", "pause", "resume", "complete", "reopen":
		return true
	default:
		return false
	}
}

func insertTaskGoalEventTx(ctx context.Context, tx *sql.Tx, event domain.TaskGoalChange) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO task_goal_events(
			id,task_id,round_id,turn_id,source_message_id,goal_before,
			goal_after,change_type,reason,created_at
		) VALUES(?,?,?,?,?,?,?,?,?,?)`,
		event.ID, event.TaskID, event.RoundID, event.TurnID, event.SourceMessageID,
		event.GoalBefore, event.GoalAfter, event.ChangeType, event.Reason, timeString(event.CreatedAt),
	)
	return err
}

// memoryTimeString keeps "never updated" as an empty column instead of the
// year-1 timestamp a zero time would format to.
func memoryTimeString(value time.Time) string {
	if value.IsZero() {
		return ""
	}
	return timeString(value)
}

func emptyIfNil(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}

func notesOrEmpty(values []domain.TaskMemoryNote) []domain.TaskMemoryNote {
	if values == nil {
		return []domain.TaskMemoryNote{}
	}
	return values
}

// UpsertTaskMemory writes the legacy card fields. Lines are only written with their events.
func (s *Store) UpsertTaskMemory(ctx context.Context, item domain.TaskMemory) error {
	return upsertTaskMemory(ctx, s.db, item)
}

func upsertTaskMemory(ctx context.Context, query interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, item domain.TaskMemory) error {
	_, err := query.ExecContext(ctx, `
		INSERT INTO task_memory(task_id,current_goal,status,status_turn_id,status_updated_at,next_steps_json,constraints_json,open_questions_json,extra_json,updated_at,writes_json)
		VALUES(?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(task_id) DO UPDATE SET current_goal=excluded.current_goal,status=excluded.status,
			status_turn_id=excluded.status_turn_id,status_updated_at=excluded.status_updated_at,
			next_steps_json=excluded.next_steps_json,constraints_json=excluded.constraints_json,
			open_questions_json=excluded.open_questions_json,
			extra_json=excluded.extra_json,updated_at=excluded.updated_at,writes_json=excluded.writes_json`,
		item.TaskID, item.CurrentGoal, item.Status, item.StatusTurnID, memoryTimeString(item.StatusUpdatedAt),
		encodeJSON(emptyIfNil(item.NextSteps)), encodeJSON(notesOrEmpty(item.Constraints)), encodeJSON(emptyIfNil(item.OpenQuestions)),
		encodeJSON(item.Extra), timeString(item.UpdatedAt), encodeJSON(item.Writes),
	)
	return err
}
