package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

func (s *Service) petManageableTask(ctx context.Context, taskID string) (domain.Task, domain.OwnerAssistant, error) {
	assistant, err := s.petAssistant(ctx)
	if err != nil {
		return domain.Task{}, domain.OwnerAssistant{}, err
	}
	if !assistant.PetAllowCreateTasks {
		return domain.Task{}, domain.OwnerAssistant{}, codedErrorf(
			ErrCodePetPermissionDenied, http.StatusForbidden, "owner 未开启主动创建/管理任务权限",
		)
	}
	task, err := s.resolveTaskRef(ctx, taskID)
	if err != nil {
		return domain.Task{}, domain.OwnerAssistant{}, err
	}
	if task.ReadOnly {
		return domain.Task{}, domain.OwnerAssistant{}, codedErrorf(
			ErrCodeTaskReadOnly, http.StatusForbidden, "该 Task 只读",
		)
	}
	return task, assistant, nil
}

func (s *Service) PetCompleteTask(ctx context.Context, taskID string) (domain.Task, error) {
	return s.PetCompleteTaskWithDecision(ctx, taskID, "", "", "")
}

// PetCompleteTaskWithReview explicitly requests an independent review.
func (s *Service) PetCompleteTaskWithReview(ctx context.Context, taskID, reviewTaskID string) (domain.Task, error) {
	return s.PetCompleteTaskWithDecision(ctx, taskID, "required", "", reviewTaskID)
}

func (s *Service) PetCompleteTaskWithDecision(ctx context.Context, taskID, decision, reason, reviewTaskID string) (domain.Task, error) {
	task, _, err := s.petManageableTask(ctx, taskID)
	if err != nil {
		return domain.Task{}, err
	}
	decision, reason, reviewTaskID = strings.TrimSpace(decision), strings.TrimSpace(reason), strings.TrimSpace(reviewTaskID)
	if decision != "required" && decision != "skipped" {
		return task, fmt.Errorf("review_decision 必填，必须是 required 或 skipped")
	}
	if decision == "skipped" && reason == "" {
		return task, fmt.Errorf("skipped 时 review_reason 必填且不能为空（建议至少 8 字符）")
	}
	if decision == "skipped" && reviewTaskID != "" {
		return task, fmt.Errorf("skipped 时不能提供 review_task_id")
	}
	// Linked review Tasks still need a final verdict even when review is skipped.
	if _, err := s.store.PetCodeReviewSource(ctx, task.ID); err == nil {
		if decision != "skipped" {
			return task, fmt.Errorf("Review Task 自身只能申报 skipped 并提供理由，不能提供 review_task_id")
		}
		if err := s.requirePetCodeReview(ctx, task, reviewTaskID); err != nil {
			return task, err
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return task, fmt.Errorf("无法读取 Review Task 关联：%w", err)
	} else if decision == "required" {
		if reviewTaskID != "" {
			review, err := s.resolveTaskRef(ctx, reviewTaskID)
			if err != nil {
				return task, fmt.Errorf("review_task_id: %w", err)
			}
			reviewTaskID = review.ID
		}
		if err := s.requirePetCodeReview(ctx, task, reviewTaskID); err != nil {
			return task, err
		}
	} else {
		reviews, err := s.store.PetCodeReviewsForSource(ctx, task.ID)
		if err != nil {
			return task, fmt.Errorf("无法读取源 Task 的评审关联：%w", err)
		}
		// No review is required when none exists. Otherwise, as with required,
		// only the latest associated review determines whether completion is safe.
		if len(reviews) > 0 {
			reviewID := reviews[len(reviews)-1]
			if err := s.requirePetCodeReview(ctx, task, reviewID); err != nil {
				return task, fmt.Errorf("不能 skipped 绕过最新 Review Task %s：%w", reviewID, err)
			}
		}
	}
	audit := &domain.TaskReviewDecision{
		ReviewDecision: decision, ReviewReason: reason, ReviewTaskID: reviewTaskID,
		ReviewDecidedAt: s.now().UTC(), ReviewDecidedBy: "pet",
	}
	if err := s.completeTask(ctx, task.ID, audit, store.TaskStatusSourcePetControl); err != nil {
		return task, err
	}
	return s.store.Task(ctx, task.ID)
}

func (s *Service) PetReopenTask(ctx context.Context, taskID string) (domain.Task, error) {
	task, _, err := s.petManageableTask(ctx, taskID)
	if err != nil {
		return domain.Task{}, err
	}
	if err := s.reopenTask(ctx, task.ID, store.TaskStatusSourcePetControl); err != nil {
		return task, err
	}
	return s.store.Task(ctx, task.ID)
}

// PetInterruptTask interrupts whichever execution is active for the task.
func (s *Service) PetInterruptTask(ctx context.Context, taskID string) (domain.Task, error) {
	task, _, err := s.petManageableTask(ctx, taskID)
	if err != nil {
		return domain.Task{}, err
	}
	if turn, activeErr := s.store.ActiveTurn(ctx, task.ID); activeErr == nil {
		if err := s.InterruptTurn(ctx, turn.ID); err != nil {
			return task, err
		}
		return s.store.Task(ctx, task.ID)
	} else if !errors.Is(activeErr, sql.ErrNoRows) {
		return task, activeErr
	}
	if round, activeErr := s.store.ActiveRound(ctx, task.ID); activeErr == nil {
		if err := s.interruptRound(ctx, round.ID, store.TaskStatusSourcePetControl); err != nil {
			return task, err
		}
		return s.store.Task(ctx, task.ID)
	} else if !errors.Is(activeErr, sql.ErrNoRows) {
		return task, activeErr
	}
	return task, fmt.Errorf("Task 当前没有执行中的 Turn 或 Round")
}

type PetUpdateTaskInput struct {
	TaskID            string  `json:"task_id"`
	Title             *string `json:"title"`
	CurrentGoal       *string `json:"current_goal"`
	CollaborationMode *string `json:"collaboration_mode"`
	MaxAgents         *int    `json:"max_agents"`
	// SkillIDs replaces the Task's whole Skill selection when present, like the
	// Web PATCH; an empty list clears it. Omitted or null leaves it unchanged.
	SkillIDs *[]string `json:"skill_ids"`
}

func (s *Service) PetUpdateTask(ctx context.Context, input PetUpdateTaskInput) (domain.Task, error) {
	task, _, err := s.petManageableTask(ctx, input.TaskID)
	if err != nil {
		return domain.Task{}, err
	}
	if task.Status == domain.TaskCompleted || task.Status == domain.TaskCancelled {
		return task, fmt.Errorf("Task 已处于 %s，不能修改", task.Status)
	}
	changed := false
	// Skills go first: UpdateTaskSkills validates every ID before writing, so an
	// unavailable Skill rejects the call before any other field is touched.
	if input.SkillIDs != nil {
		if _, err := s.UpdateTaskSkills(ctx, task.ID, *input.SkillIDs); err != nil {
			return task, err
		}
		changed = true
	}
	if input.Title != nil {
		title := strings.TrimSpace(*input.Title)
		if title == "" || len([]rune(title)) > 120 {
			return task, fmt.Errorf("标题不能为空且不能超过 120 个字符")
		}
		if err := s.store.UpdateTaskTitle(ctx, task.ID, title, timeString(s.now().UTC())); err != nil {
			return task, err
		}
		changed = true
	}
	if input.CurrentGoal != nil {
		goal := strings.TrimSpace(*input.CurrentGoal)
		if goal == "" || len([]rune(goal)) > 2000 {
			return task, fmt.Errorf("Current Goal 不能为空且不能超过 2000 个字符")
		}
		if err := s.store.UpdateTaskGoalWithEvent(ctx, domain.TaskGoalChange{
			TaskID: task.ID, GoalAfter: goal, ChangeType: "revise",
			Reason: "宠物代 owner 修改目标", CreatedAt: s.now().UTC(),
		}); err != nil {
			return task, err
		}
		changed = true
	}
	if input.CollaborationMode != nil || input.MaxAgents != nil {
		mode := task.CollaborationMode
		if input.CollaborationMode != nil {
			mode = strings.TrimSpace(*input.CollaborationMode)
		}
		maxAgents := task.MaxAgents
		if input.MaxAgents != nil {
			maxAgents = *input.MaxAgents
		}
		if _, err := s.UpdateTaskCollaboration(ctx, task.ID, mode, maxAgents); err != nil {
			return task, err
		}
		changed = true
	}
	if !changed {
		return task, fmt.Errorf("没有需要修改的字段")
	}
	return s.store.Task(ctx, task.ID)
}

func (s *Service) PetDeleteTask(ctx context.Context, taskID string, reason ...string) (domain.PetApproval, error) {
	reasonText, reasonErr := requiredPetApprovalReason(reason...)
	if reasonErr != nil {
		return domain.PetApproval{}, reasonErr
	}
	task, _, err := s.petManageableTask(ctx, taskID)
	if err != nil {
		return domain.PetApproval{}, err
	}
	if task.ID == petTaskID {
		return domain.PetApproval{}, fmt.Errorf("不能删除宠物自己的 Task")
	}
	if s.store.IsManagedChannelTask(ctx, task.ID) {
		return domain.PetApproval{}, fmt.Errorf("渠道宿主 Task 不能在宠物流程中删除")
	}
	if _, activeErr := s.store.ActiveTurn(ctx, task.ID); activeErr == nil {
		return domain.PetApproval{}, fmt.Errorf("Task 正在执行，请先中断或等待完成")
	} else if !errors.Is(activeErr, sql.ErrNoRows) {
		return domain.PetApproval{}, activeErr
	}
	return s.CreatePetApproval(ctx, PetApprovalInput{
		Kind: "delete_task", Title: "删除 Task「" + task.Title + "」",
		Summary: "宠物请求删除这个 Task，需要 owner 确认。",
		Reason:  reasonText, Risk: "high", Payload: mustJSON(map[string]string{"task_id": task.ID}),
	})
}

// petCancelDraftTool is the aha_task_lifecycle cancel_draft action. It has
// no standalone tool name, so the live permission is checked here as well as
// in PetCancelDraftTask.
func (s *Service) petCancelDraftTool(ctx context.Context, args json.RawMessage) (string, error) {
	assistant, err := s.petAssistant(ctx)
	if err != nil {
		return "", err
	}
	if !petToolAllowed(assistant, petTaskCancelDraft) {
		return "", codedErrorf(ErrCodePetPermissionDenied, http.StatusForbidden, "owner 未开启主动创建/管理任务权限")
	}
	var input struct {
		TaskID string `json:"task_id"`
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal(args, &input); err != nil {
		return "", fmt.Errorf("invalid cancel draft request")
	}
	if strings.TrimSpace(input.TaskID) == "" {
		return "", fmt.Errorf("task_id 不能为空")
	}
	task, err := s.PetCancelDraftTask(ctx, input.TaskID, input.Reason)
	if err != nil {
		return "", err
	}
	data, _ := json.Marshal(map[string]any{
		"ok": true, "task_id": task.ID, "code": task.Code, "title": task.Title,
		"status": task.Status, "previous_status": domain.TaskDraft,
	})
	return string(data), nil
}

// PetCancelDraftTask closes a draft Task the owner withdrew before it ever
// ran. It needs the same create_tasks permission as start/reopen and never
// deletes anything: the Task stays as cancelled and can be reopened. Anything
// that ran, got a workspace or is system-managed is refused; deleting such a
// Task still goes through request_delete and owner approval.
func (s *Service) PetCancelDraftTask(ctx context.Context, taskID, reason string) (domain.Task, error) {
	task, _, err := s.petManageableTask(ctx, taskID)
	if err != nil {
		return domain.Task{}, err
	}
	reason = strings.TrimSpace(reason)
	if len([]rune(reason)) > 500 {
		return task, fmt.Errorf("reason 不能超过 500 个字符")
	}
	refuse := func(format string, args ...any) (domain.Task, error) {
		return task, codedErrorf(ErrCodeTaskNotCancellableDraft, http.StatusConflict, format, args...)
	}
	if IsPetTaskID(task.ID) {
		return refuse("不能取消宠物自己的 Task")
	}
	if s.store.IsManagedChannelTask(ctx, task.ID) {
		return refuse("渠道宿主 Task 是系统托管任务，不能取消")
	}
	if project, projectErr := s.store.Project(ctx, task.ProjectID); projectErr != nil {
		return task, projectErr
	} else if domain.IsSystemManagedProject(project) {
		return refuse("系统托管项目里的 Task 不能取消")
	}
	if task.Status != domain.TaskDraft {
		return refuse("Task 状态为 %s，只能取消从未启动的草稿；已启动的 Task 用 interrupt，删除用 request_delete", task.Status)
	}
	turns, err := s.store.TaskTurnCount(ctx, task.ID)
	if err != nil {
		return task, err
	}
	if turns > 0 {
		return refuse("草稿已有 %d 个 Turn 记录，不能取消；删除请用 request_delete", turns)
	}
	if strings.TrimSpace(task.TaskWorkspacePath) != "" {
		return refuse("草稿已绑定工作目录，不能直接取消；删除请用 request_delete")
	}
	now := s.now().UTC()
	if err := s.store.CancelDraftTask(ctx, task.ID, timeString(now), store.TaskStatusSourcePetControl); err != nil {
		if current, readErr := s.store.Task(ctx, task.ID); readErr == nil && current.Status != domain.TaskDraft {
			return refuse("Task 状态已变为 %s，只能取消从未启动的草稿", current.Status)
		}
		return task, err
	}
	// The pet closed it itself, so the status listener sends no wake and the
	// follow would otherwise linger on a closed Task. Only the follow goes:
	// an Owner ignore stays, exactly like the final-notification cleanup
	// (RemoveFinalWatch) and the unwatch paths, so a later reopen cannot be
	// used to follow a Task the Owner told the pet to leave alone.
	s.petTaskMu.Lock()
	_, err = s.store.RemovePetTaskFollow(ctx, task.ID)
	s.petTaskMu.Unlock()
	if err != nil {
		log.Printf("remove pet follow for cancelled draft %s: %v", task.ID, err)
	}
	status := "draft_cancelled"
	if reason != "" {
		status += ": " + truncateAssistantText(reason, 200)
	}
	s.recordPetWork(ctx, "task_cancelled", task.ID, status)
	s.emit(ctx, task.ID, "task", task.ID, "task_cancelled", map[string]any{
		"previous_status": string(domain.TaskDraft), "by": "pet", "reason": reason,
	})
	return s.store.Task(ctx, task.ID)
}

func (s *Service) deleteTaskNow(ctx context.Context, taskID string) error {
	task, _, err := s.petManageableTask(ctx, taskID)
	if err != nil {
		return err
	}
	if task.ID == petTaskID {
		return fmt.Errorf("不能删除宠物自己的 Task")
	}
	if s.store.IsManagedChannelTask(ctx, task.ID) {
		return fmt.Errorf("渠道宿主 Task 不能在宠物流程中删除")
	}
	if _, activeErr := s.store.ActiveTurn(ctx, task.ID); activeErr == nil {
		return fmt.Errorf("Task 正在执行，请先中断或等待完成")
	} else if !errors.Is(activeErr, sql.ErrNoRows) {
		return activeErr
	}
	if cleanupErr := s.CleanupTaskScratch(ctx, task); cleanupErr != nil {
		log.Printf("cleanup task scratch %s: %v", task.ID, cleanupErr)
	}
	if err := s.store.DeleteTaskWithSyncTombstone(ctx, task.ID); err != nil {
		return err
	}
	if task.RuntimeConfigSnapshotID != "" {
		_ = s.store.DeleteRuntimeSnapshot(ctx, task.RuntimeConfigSnapshotID)
	}
	_ = s.store.DeletePetTaskWatch(ctx, task.ID)
	_ = s.store.AppendPetEvent(ctx, domain.PetEvent{
		ID: domain.NewID("pet_event"), At: s.now().UTC(), Actor: "pet", Kind: "task_deleted",
		Detail: task.ID, Status: task.Title,
	})
	return nil
}

type PetUpdateTaskAgentInput struct {
	TaskID             string  `json:"task_id"`
	AgentID            string  `json:"agent_id"`
	Backend            string  `json:"backend"`
	ModelSource        string  `json:"model_source"`
	ModelID            string  `json:"model_id"`
	WireModel          string  `json:"wire_model"`
	CodexAccountID     string  `json:"codex_account_id"`
	AgyAccountID       *string `json:"agy_account_id"`
	ClaudeAccountID    *string `json:"claude_account_id"`
	AccountMode        string  `json:"account_mode"`
	ReasoningEffort    string  `json:"reasoning_effort"`
	Filesystem         string  `json:"filesystem"`
	Approval           string  `json:"approval"`
	FastMode           *bool   `json:"fast_mode"`
	InheritMain        *bool   `json:"inherit_main"`
	inheritMainPresent bool
}

// PetApplyTaskAgent applies a model source / model change and reports whether it
// actually changed the persisted runtime. Only the pet Task's own Turn
// capability may reach it: the loopback HTTP boundary alone does not identify
// the caller, and create_tasks is a pet-wide permission. The identity check is
// deliberately first so a rejected call cannot read or write any Task state.
func (s *Service) PetApplyTaskAgent(ctx context.Context, callerTaskID string, input PetUpdateTaskAgentInput) (AgentConfigUpdateResult, error) {
	if strings.TrimSpace(callerTaskID) != petTaskID {
		return AgentConfigUpdateResult{}, codedErrorf(
			ErrCodePetIdentityRequired, http.StatusForbidden,
			"只有宠物 Task 的 Turn Token 可以修改 Task Agent 配置",
		)
	}
	task, _, err := s.petManageableTask(ctx, input.TaskID)
	if err != nil {
		return AgentConfigUpdateResult{}, err
	}
	if task.Status == domain.TaskCompleted || task.Status == domain.TaskCancelled {
		return AgentConfigUpdateResult{}, codedErrorf(
			ErrCodeTaskNotEditable, http.StatusConflict, "Task 已处于 %s，不能修改 Agent", task.Status,
		)
	}
	agentID := strings.TrimSpace(input.AgentID)
	if agentID == "" {
		agentID = "main"
	}
	config := UpdateAgentConfigInput{
		Backend: strings.TrimSpace(input.Backend), ModelSource: strings.TrimSpace(input.ModelSource),
		ModelID: strings.TrimSpace(input.ModelID), WireModel: strings.TrimSpace(input.WireModel),
		CodexAccountID: strings.TrimSpace(input.CodexAccountID),
		AgyAccountID:   input.AgyAccountID, ClaudeAccountID: input.ClaudeAccountID,
		AccountMode:     strings.TrimSpace(input.AccountMode),
		ReasoningEffort: strings.TrimSpace(input.ReasoningEffort), FastMode: input.FastMode,
	}
	// Preserve a workspace-default Codex catalog row's intent on the pet update
	// path when the caller did not explicitly pick an account or mode.
	if config.ModelID != "" && config.AccountMode == "" && config.CodexAccountID == "" {
		if normalizedSource, ok := domain.NormalizeModelSource(config.ModelSource); ok &&
			(normalizedSource == "" || normalizedSource == domain.ModelSourceOfficial) {
			if model, modelErr := s.store.Model(ctx, config.ModelID); modelErr == nil && isWorkspaceCodexModelRow(model) {
				config.AccountMode = domain.AccountModeWorkspace
			}
		}
	}
	if agentID == "main" {
		if input.inheritMainPresent || input.InheritMain != nil {
			return AgentConfigUpdateResult{}, codedErrorf(ErrCodeAgentConfigForbidden, http.StatusBadRequest, "inherit_main 仅适用于子 Agent")
		}
		config.Filesystem, config.Approval = strings.TrimSpace(input.Filesystem), strings.TrimSpace(input.Approval)
	} else {
		if input.Filesystem != "" || input.Approval != "" {
			return AgentConfigUpdateResult{}, petSubAgentConfigFieldsError()
		}
		config.InheritMain = input.InheritMain
		config.subModelOnly = true
	}
	result, err := s.ApplyAgentConfig(ctx, task.ID, agentID, config)
	if err != nil {
		return AgentConfigUpdateResult{}, err
	}
	// Persist an explicit pet audit record next to the conversation card. It
	// carries identifiers only -- never environment values or credentials.
	detail, _ := json.Marshal(map[string]any{
		"task_id": task.ID, "agent_id": agentID, "status": result.Status,
		"changed":  result.Changed,
		"previous": result.Previous, "current": result.Current,
	})
	_ = s.store.AppendPetEvent(ctx, domain.PetEvent{
		ID: domain.NewID("pet_event"), At: s.now().UTC(), Actor: "pet",
		Kind: "task_agent_config_updated", Detail: string(detail), Status: result.Status,
	})
	return result, nil
}

func petSubAgentConfigFieldsError() error {
	return codedErrorf(ErrCodeAgentConfigForbidden, http.StatusBadRequest, "子 Agent 只接受模型、账号、推理和继承设置，请省略 filesystem、approval 等字段")
}

func (s *Service) PetCompactTaskSession(ctx context.Context, taskID string) (domain.BackendSession, error) {
	task, _, err := s.petManageableTask(ctx, taskID)
	if err != nil {
		return domain.BackendSession{}, err
	}
	return s.CompactAgentSession(ctx, task.ID, "main")
}

func (s *Service) PetResetTaskSession(ctx context.Context, taskID string) (domain.BackendSession, error) {
	task, _, err := s.petManageableTask(ctx, taskID)
	if err != nil {
		return domain.BackendSession{}, err
	}
	return s.ResetAgentSession(ctx, task.ID, "main")
}

func (s *Service) petViewableTask(ctx context.Context, taskID string) (domain.Task, error) {
	assistant, err := s.petAssistant(ctx)
	if err != nil {
		return domain.Task{}, err
	}
	if !assistant.PetAllowViewTasks {
		return domain.Task{}, fmt.Errorf("owner 未开启查看其他任务信息权限")
	}
	task, err := s.resolveTaskRef(ctx, taskID)
	if coded, ok := AsCodedError(err); ok && coded.Code == ErrCodeTaskNotFound {
		return domain.Task{}, errors.New(coded.Message)
	}
	return task, err
}

type PetConversationItem struct {
	Sequence  int64  `json:"sequence"`
	ID        string `json:"id"`
	AgentID   string `json:"agent_id,omitempty"`
	Category  string `json:"category"`
	Kind      string `json:"kind"`
	Summary   string `json:"summary"`
	CreatedAt string `json:"created_at"`
	TurnID    string `json:"turn_id,omitempty"`
	*PetTurnResultMeta
}

const petTaskConversationSummaryLimit = 2000

func (s *Service) PetTaskConversation(ctx context.Context, taskID string, limit int) ([]PetConversationItem, error) {
	task, err := s.petViewableTask(ctx, taskID)
	if err != nil {
		return nil, err
	}
	page, err := s.store.ConversationPageForAgent(ctx, task.ID, "main", 0, 0, limit, nil)
	if err != nil {
		return nil, err
	}
	items := make([]PetConversationItem, 0, len(page.Items))
	for _, item := range page.Items {
		row := PetConversationItem{
			Sequence: item.Sequence, ID: item.ID, AgentID: item.AgentID,
			Category: item.Category, Kind: item.Kind,
			CreatedAt: item.CreatedAt.Format(time.RFC3339),
		}
		switch {
		case item.TurnID != "" && (item.RouteKind == "turn_result" ||
			(item.RouteKind == "" && (item.Kind == "agent_message" || item.Kind == "agent_result"))):
			row.TurnID = item.TurnID
			row.Summary, row.PetTurnResultMeta = petTurnResultPreview(item.Summary, petTaskConversationSummaryLimit)
		default:
			row.Summary = truncateAssistantText(item.Summary, petTaskConversationSummaryLimit)
			if item.TurnID != "" && (item.Kind == "agent_result_routed" || item.Kind == "collaboration_result_routed") {
				if result, _ := item.Payload["result"].(string); result != "" {
					row.TurnID = item.TurnID
					_, row.PetTurnResultMeta = petTurnResultPreview(result, 0)
					// The summary includes a routing header. Restart at zero
					// when it no longer contains all of the raw result.
					if row.Summary != item.Summary {
						start := 0
						row.Truncated, row.NextOffset = true, &start
					}
				}
			}
		}
		items = append(items, row)
	}
	return items, nil
}

type PetTurnBrief struct {
	ID        string  `json:"id"`
	AgentID   string  `json:"agent_id"`
	Sequence  int     `json:"sequence"`
	Status    string  `json:"status"`
	Result    *string `json:"result,omitempty"`
	Error     string  `json:"error,omitempty"`
	CreatedAt string  `json:"created_at,omitempty"`
	*PetTurnResultMeta
}

func (s *Service) PetTaskTurns(ctx context.Context, taskID string, limit int) ([]PetTurnBrief, error) {
	return s.petTaskTurns(ctx, taskID, limit, "", nil)
}

func (s *Service) petTaskTurns(ctx context.Context, taskID string, limit int, turnID string, page *petTurnResultPage) ([]PetTurnBrief, error) {
	task, err := s.petViewableTask(ctx, taskID)
	if err != nil {
		return nil, err
	}
	var turns []domain.Turn
	if turnID = strings.TrimSpace(turnID); turnID != "" {
		turn, err := s.petResultTurn(ctx, task.ID, turnID)
		if err != nil {
			return nil, err
		}
		turns = []domain.Turn{turn}
	} else {
		if limit <= 0 || limit > 50 {
			limit = 20
		}
		turns, err = s.store.ListTurns(ctx, task.ID)
		if err != nil {
			return nil, err
		}
		if len(turns) > limit {
			turns = turns[len(turns)-limit:]
		}
	}
	items := make([]PetTurnBrief, 0, len(turns))
	for _, turn := range turns {
		result, meta := page.read(turn.Result, petTaskTurnsResultLimit)
		items = append(items, PetTurnBrief{
			ID: turn.ID, AgentID: turn.AgentID, Sequence: turn.Sequence,
			Status: string(turn.Status), Result: result, PetTurnResultMeta: meta,
			Error: truncateAssistantText(turn.Error, 2000), CreatedAt: turn.QueuedAt.Format(time.RFC3339),
		})
	}
	return items, nil
}
