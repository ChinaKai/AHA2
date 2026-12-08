package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

const (
	// petNavigationTTL bounds how long an open_task request waits for a Web
	// session before it is expired instead of navigating the owner much later.
	petNavigationTTL = 10 * time.Minute
	// petNavigationClaimLimit keeps one Web reconnection from replaying an
	// unbounded backlog of stale navigation requests.
	petNavigationClaimLimit = 20
)

// QueuePetNavigation persists one open_task request. The live SSE event is
// still published for connected clients, but the row makes the request
// survive a background Turn with no Web client attached.
func (s *Service) QueuePetNavigation(ctx context.Context, taskID string) (domain.PetNavigationAction, error) {
	now := s.now().UTC()
	action := domain.PetNavigationAction{
		ID:        domain.NewID("pet_nav"),
		TaskID:    strings.TrimSpace(taskID),
		Status:    domain.PetNavigationQueued,
		CreatedAt: now,
		ExpiresAt: now.Add(petNavigationTTL),
	}
	if action.TaskID == "" {
		return domain.PetNavigationAction{}, fmt.Errorf("pet_open_task 需要 task ID 或编号")
	}
	if err := s.store.CreatePetNavigationAction(ctx, action); err != nil {
		return domain.PetNavigationAction{}, err
	}
	return action, nil
}

// ClaimPetNavigation consumes pending navigation requests for one Web session.
// The store performs the atomic pending -> consumed transition; expired rows
// are reported separately and never returned for navigation.
func (s *Service) ClaimPetNavigation(ctx context.Context, sessionID string, ids []string) ([]domain.PetNavigationAction, int, error) {
	return s.store.ClaimPetNavigationActions(ctx, s.now().UTC(), sessionID, ids, petNavigationClaimLimit)
}

func (s *Service) resolvePetOpenTask(ctx context.Context, value string) (domain.Task, error) {
	task, err := s.resolveTaskRef(ctx, value)
	if coded, ok := AsCodedError(err); ok && coded.Code == ErrCodeTaskNotFound {
		return domain.Task{}, fmt.Errorf("找不到要打开的 Task：%s", strings.TrimSpace(value))
	}
	return task, err
}

// resolveTaskRef accepts persistent IDs (including existing opaque IDs) and
// short Task codes. Only successful lookups yield an ID usable for writes.
func (s *Service) resolveTaskRef(ctx context.Context, ref string) (domain.Task, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return domain.Task{}, newCodedError("task_id_required", "task_id 不能为空")
	}
	if strings.ContainsAny(ref, " \t\r\n\x00") {
		return domain.Task{}, newCodedError("invalid_task_id", "task_id 格式无效")
	}
	if code := canonicalPetTaskCode(ref); code != "" {
		tasks, err := s.store.TasksByReference(ctx, ref, ref, code)
		if err != nil {
			return domain.Task{}, err
		}
		switch len(tasks) {
		case 1:
			return tasks[0], nil
		case 2:
			return domain.Task{}, codedErrorf("ambiguous_task_id", http.StatusConflict, "Task 编号有歧义，请使用持久 ID")
		}
	} else {
		task, err := s.store.Task(ctx, ref)
		if !errors.Is(err, sql.ErrNoRows) {
			return task, err
		}
		if strings.HasPrefix(ref, "task-") || ref == "task_" {
			return domain.Task{}, newCodedError("invalid_task_id", "task_id 格式无效，请使用 task-N 或持久 ID")
		}
	}
	return domain.Task{}, codedErrorf(ErrCodeTaskNotFound, http.StatusNotFound, "Task 不存在")
}

func canonicalPetTaskCode(ref string) string {
	digits, ok := strings.CutPrefix(ref, "task-")
	if !ok || digits == "" || strings.Trim(digits, "0123456789") != "" {
		return ""
	}
	number, err := strconv.ParseUint(digits, 10, 63)
	if err != nil || number == 0 {
		return ""
	}
	return fmt.Sprintf("task-%03d", number)
}

// Remote mirrors have their own ID namespace and can reuse short codes
// across devices. Refuse to choose between two matching mirrors.
func (s *Service) resolveRemotePetTaskRef(ctx context.Context, ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	code := canonicalPetTaskCode(ref)
	if code == "" {
		return ref, nil
	}
	mirrors, err := s.store.RemoteTaskMirrors(ctx, "")
	if err != nil {
		return "", err
	}
	id := ""
	for _, mirror := range mirrors {
		if mirror.Task.Code == ref || mirror.Task.Code == code {
			if id != "" {
				return "", codedErrorf("ambiguous_task_id", http.StatusConflict, "远程 Task 编号有歧义，请使用持久 ID")
			}
			id = mirror.Task.ID
		}
	}
	return id, nil
}

// isPetTaskReference is the cheap shape check used by the model-facing action
// parsers before the store confirms the Task actually exists.
func isPetTaskReference(value string) bool {
	value = strings.TrimSpace(value)
	return strings.HasPrefix(value, "task_") || strings.HasPrefix(value, "task-")
}
