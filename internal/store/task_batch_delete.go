package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

var (
	ErrTaskDeleteSelection = errors.New("invalid task deletion selection")
	ErrTaskDeleteConflict  = errors.New("task selection changed or contains protected tasks")
)

const MaxTaskDeleteBatch = 2000

// A batch always belongs to one project. The device filter can narrow the
// scope to zero local results, but can never authorize a mirror deletion.
type TaskDeleteScope struct {
	ProjectID   string   `json:"project_id"`
	WorkspaceID string   `json:"workspace_id"`
	Search      string   `json:"search"`
	Statuses    []string `json:"statuses"`
	Devices     []string `json:"devices"`
}

type TaskDeleteTarget struct {
	ID        string            `json:"id"`
	Status    domain.TaskStatus `json:"status"`
	UpdatedAt string            `json:"updated_at"`
}

type TaskDeleteCandidate struct {
	TaskDeleteTarget
	Code      string `json:"code"`
	Eligible  bool   `json:"eligible"`
	createdAt time.Time
}

// TaskTextMatcher shares exact-code hints and term matching with the task list.
func TaskTextMatcher(query string) func(task domain.Task, projectName string) (matches, exact bool) {
	query = strings.ToLower(strings.TrimSpace(query))
	canonical := ""
	if digits, ok := strings.CutPrefix(query, "task-"); ok && strings.Trim(digits, "0123456789") == "" {
		if n, err := strconv.ParseUint(digits, 10, 63); err == nil && n > 0 {
			canonical = fmt.Sprintf("task-%03d", n)
		}
	}
	terms := strings.Fields(query)
	return func(task domain.Task, projectName string) (bool, bool) {
		if query == "" {
			return true, false
		}
		if strings.EqualFold(task.Code, query) || strings.EqualFold(task.Code, "task-"+query) || canonical != "" && strings.EqualFold(task.Code, canonical) {
			return true, true
		}
		fields := strings.ToLower(strings.Join([]string{task.Code, task.Title, projectName, task.ProjectID}, " "))
		for _, term := range terms {
			if !strings.Contains(fields, term) {
				return false, false
			}
		}
		return true, false
	}
}

const taskHasActiveTurnSQL = `EXISTS(SELECT 1 FROM turns WHERE task_id=t.id
 AND status IN ('queued','preparing','starting','running','waiting'))`

// Read the same compact projection for preview and commit. The preview is
// ordered by creation time across ALL matching local tasks, including those
// protected from deletion, independently of the list's attention ranking.
func taskDeleteCandidates(ctx context.Context, db interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, scope TaskDeleteScope, onlyID string) ([]TaskDeleteCandidate, error) {
	if strings.TrimSpace(scope.ProjectID) == "" {
		return nil, ErrTaskDeleteSelection
	}
	result := []TaskDeleteCandidate{}
	if len(scope.Devices) > 0 && !slices.Contains(scope.Devices, TaskDeviceLocalKey) {
		return result, nil
	}
	query := `
 SELECT t.id,t.code,t.title,t.status,t.updated_at,t.workspace_id,p.name,t.created_at,
   t.status IN ('draft','waiting_user','blocked','failed','completed','cancelled')
   AND t.updated_at<>'' AND t.id<>? AND t.id NOT GLOB 'remote_*'
   AND p.project_type NOT IN ('system','channel')
   AND w.read_only=0 AND w.project_id=t.project_id
   AND NOT EXISTS(SELECT 1 FROM owner_assistants WHERE pet_task_id=t.id)
   AND NOT EXISTS(SELECT 1 FROM channel_instances WHERE host_project_id=t.project_id OR host_workspace_id=t.workspace_id)
   AND NOT EXISTS(SELECT 1 FROM channel_conversations WHERE host_task_id=t.id)
   AND NOT EXISTS(SELECT 1 FROM channel_subscriptions WHERE source_task_id=t.id AND kind='conversation_host')
   AND NOT ` + taskHasActiveTurnSQL + `
   AND NOT EXISTS(SELECT 1 FROM task_rounds WHERE task_id=t.id AND status NOT IN ('completed','failed','interrupted'))
   AND NOT EXISTS(SELECT 1 FROM task_permission_requests WHERE task_id=t.id AND status='pending')
   AND NOT EXISTS(SELECT 1 FROM pet_approvals a WHERE a.status IN ('pending','executing') AND
      (a.task_id=t.id OR json_extract(CASE WHEN json_valid(a.payload_json) THEN a.payload_json ELSE '{}' END,'$.task_id')=t.id))
 FROM tasks t JOIN projects p ON p.id=t.project_id JOIN workspaces w ON w.id=t.workspace_id
 WHERE t.project_id=?`
	args := []any{domain.PetTaskID, scope.ProjectID}
	if onlyID != "" {
		query, args = query+" AND t.id=?", append(args, onlyID)
	}
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	match := TaskTextMatcher(scope.Search)
	for rows.Next() {
		var item TaskDeleteCandidate
		var title, workspace, name, created string
		if err := rows.Scan(&item.ID, &item.Code, &title, &item.Status, &item.UpdatedAt, &workspace, &name, &created, &item.Eligible); err != nil {
			return nil, err
		}
		if scope.WorkspaceID != "" && scope.WorkspaceID != workspace || len(scope.Statuses) > 0 && !slices.Contains(scope.Statuses, string(item.Status)) {
			continue
		}
		if ok, _ := match(domain.Task{Code: item.Code, Title: title, ProjectID: scope.ProjectID}, name); ok {
			item.createdAt = parseTime(created)
			result = append(result, item)
		}
	}
	return result, rows.Err()
}

func (s *Store) PreviewTaskDeletion(ctx context.Context, scope TaskDeleteScope) ([]TaskDeleteCandidate, error) {
	items, err := taskDeleteCandidates(ctx, s.db, scope, "")
	if err != nil {
		return nil, err
	}
	// RFC3339Nano strings with and without a fractional part do not sort
	// chronologically. Match the list's time and ID tie-break exactly.
	slices.SortFunc(items, func(a, b TaskDeleteCandidate) int {
		if d := b.createdAt.Compare(a.createdAt); d != 0 {
			return d
		}
		return strings.Compare(b.ID, a.ID)
	})
	return items, nil
}

// CheckTaskDeleteSelection validates an explicit selection before a job is
// accepted and returns the Task codes by ID. It never expands a filter into a
// delete: every target must still match the preview and be eligible.
func (s *Store) CheckTaskDeleteSelection(ctx context.Context, ownerID string, scope TaskDeleteScope, targets []TaskDeleteTarget) (map[string]string, error) {
	if ownerID == "" || len(targets) == 0 || len(targets) > MaxTaskDeleteBatch {
		return nil, ErrTaskDeleteSelection
	}
	selected := make(map[string]TaskDeleteTarget, len(targets))
	for _, target := range targets {
		_, duplicate := selected[target.ID]
		if strings.TrimSpace(target.ID) == "" || target.UpdatedAt == "" || target.Status == "" || duplicate {
			return nil, ErrTaskDeleteSelection
		}
		selected[target.ID] = target
	}
	candidates, err := taskDeleteCandidates(ctx, s.db, scope, "")
	if err != nil {
		return nil, err
	}
	codes := make(map[string]string, len(targets))
	for _, item := range candidates {
		if item.Eligible && selected[item.ID] == item.TaskDeleteTarget {
			delete(selected, item.ID)
			codes[item.ID] = item.Code
		}
	}
	if len(selected) > 0 {
		return nil, ErrTaskDeleteConflict
	}
	return codes, nil
}

// DeleteTaskForJob removes one selected Task in its own short write
// transaction, so other writers run between the Tasks of a batch. The
// eligibility of the Task is checked again under BEGIN IMMEDIATE, and the
// audit row and the job progress commit together with the deletion. The
// returned snapshot is for host scratch cleanup.
func (s *Store) DeleteTaskForJob(ctx context.Context, ownerID, jobID string, scope TaskDeleteScope, target TaskDeleteTarget) (domain.Task, error) {
	var task domain.Task
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return task, fmt.Errorf("begin task delete: %w", err)
	}
	defer tx.Rollback()
	candidates, err := taskDeleteCandidates(ctx, tx, scope, target.ID)
	if err != nil {
		return task, fmt.Errorf("check task: %w", err)
	}
	if len(candidates) != 1 || !candidates[0].Eligible || candidates[0].TaskDeleteTarget != target {
		return task, ErrTaskDeleteConflict
	}
	if err := tx.QueryRowContext(ctx, `SELECT id,workspace_id,task_workspace_path,runtime_config_snapshot_id FROM tasks WHERE id=?`, target.ID).Scan(&task.ID, &task.WorkspaceID, &task.TaskWorkspacePath, &task.RuntimeConfigSnapshotID); err != nil {
		return task, fmt.Errorf("read task: %w", err)
	}
	resources := make(deletedTaskResources)
	hashes, err := s.deleteTaskTx(ctx, tx, target.ID, true, resources)
	if err != nil {
		return task, fmt.Errorf("delete task rows: %w", err)
	}
	if err := deleteUnusedTaskSnapshotTx(ctx, tx, task.RuntimeConfigSnapshotID); err != nil {
		return task, fmt.Errorf("delete runtime snapshot: %w", err)
	}
	now := timeString(time.Now().UTC())
	if err := appendAudit(ctx, tx, ownerID, "task.delete", "task", target.ID, nil, now); err != nil {
		return task, fmt.Errorf("audit task delete: %w", err)
	}
	if err := updateRunningTaskDeleteJob(ctx, tx, `deleted=deleted+1,updated_at=?`, jobID, now); err != nil {
		return task, fmt.Errorf("record progress: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return task, fmt.Errorf("commit task delete: %w", err)
	}
	resources.release(ctx, s)
	s.removeOrphanedAttachmentBlobs(context.WithoutCancel(ctx), hashes)
	s.removeTaskHardwareIOFiles(task.ID)
	return task, nil
}
