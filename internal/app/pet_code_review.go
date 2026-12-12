package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/knowledgevault"
	workspacepkg "github.com/ChinaKai/AHA2/internal/workspace"
)

// PetRequestCodeReviewInput asks for an independent review Task using a model
// the owner considers strong enough to approve code changes. The run settings
// must be supplied at creation time because permission and Skill changes do not
// apply to a Review Task Turn that is already running.
type PetRequestCodeReviewInput struct {
	TaskID          string   `json:"task_id"`
	ReviewModelID   string   `json:"review_model_id"`
	ClaudeAccountID *string  `json:"claude_account_id"`
	Focus           string   `json:"focus"`
	Filesystem      string   `json:"filesystem"`
	ReasoningEffort string   `json:"reasoning_effort"`
	SkillIDs        []string `json:"skill_ids"`
}

// PetCodeReviewResult keeps the created Task's fields flat in MCP/JSON output
// while surfacing non-fatal setup notes, such as a missing auto-attach Skill.
type PetCodeReviewResult struct {
	domain.Task
	Warnings []string `json:"warnings,omitempty"`
}

const petCodeReviewApprove = "VERDICT: APPROVE"
const petCodeReviewRequestChanges = "VERDICT: REQUEST_CHANGES"

const (
	petCodeReviewFilesystem      = "read-only"
	petCodeReviewTieredSkillName = "tiered-code-review"
)

func (s *Service) PetRequestCodeReview(ctx context.Context, input PetRequestCodeReviewInput) (PetCodeReviewResult, error) {
	assistant, err := s.petAssistant(ctx)
	if err != nil {
		return PetCodeReviewResult{}, err
	}
	if !assistant.PetAllowCreateTasks {
		return PetCodeReviewResult{}, fmt.Errorf("owner 未开启主动创建任务权限")
	}
	source, err := s.resolveTaskRef(ctx, input.TaskID)
	if err != nil {
		return PetCodeReviewResult{}, err
	}
	sourceID := source.ID
	if sourceID == petTaskID {
		return PetCodeReviewResult{}, fmt.Errorf("task_id 无效")
	}
	project, err := s.store.Project(ctx, source.ProjectID)
	if err != nil {
		return PetCodeReviewResult{}, fmt.Errorf("Task 所属项目不存在")
	}
	if domain.IsSystemManagedProject(project) {
		return PetCodeReviewResult{}, fmt.Errorf("系统托管任务不能创建代码评审")
	}
	reviewModelID := strings.TrimSpace(input.ReviewModelID)
	if reviewModelID == "" {
		return PetCodeReviewResult{}, fmt.Errorf("review_model_id 不能为空；请选择更强的评审模型")
	}
	reviewModel, err := s.store.Model(ctx, reviewModelID)
	if err != nil {
		return PetCodeReviewResult{}, fmt.Errorf("评审模型不存在")
	}
	reviewSource := strings.TrimSpace(reviewModel.Source)
	if reviewSource == "" {
		reviewSource = domain.ModelSourceProvider
	}
	reviewAccountID := strings.TrimSpace(reviewModel.CodexAccountID)
	// An official catalog entry without an account must not fall through to
	// deriveModelSelection's lax resolver: that one picks the most recently used
	// configured account regardless of readiness and never reports ambiguity.
	// As a pet tool, this path only auto-selects when exactly one ready account
	// offers the wire model; with zero or several candidates the owner must name
	// the account.
	if reviewSource == domain.ModelSourceOfficial && reviewAccountID == "" &&
		strings.TrimSpace(reviewModel.WireModel) != "" {
		resolved, resolveErr := s.petCodexAccountForWireModel(ctx, reviewModel.WireModel)
		if resolveErr != nil {
			return PetCodeReviewResult{}, codedErrorf(
				ErrCodeCodexAccountUnavailable, http.StatusConflict, "%s", resolveErr.Error(),
			)
		}
		reviewAccountID = resolved
	}
	// Resolve the review model through the same catalog inference as an agent
	// config edit. The catalog entry carries the runtime source (provider,
	// official or claude_native) plus wire_model/backend/account, so a managed
	// review model must not fall back to the provider source in CreateTask.
	selection, err := s.deriveModelSelection(
		ctx, "", reviewModel.ID, "", "", reviewAccountID, "", domain.RuntimeConfigSnapshot{},
	)
	if err != nil {
		return PetCodeReviewResult{}, err
	}
	workspace, err := s.store.Workspace(ctx, source.WorkspaceID)
	if err != nil {
		return PetCodeReviewResult{}, fmt.Errorf("Task 的 Workspace 不存在")
	}
	if workspace.ReadOnly {
		return PetCodeReviewResult{}, fmt.Errorf("Task 的 Workspace 只读，不能创建评审任务")
	}
	filesystem := strings.TrimSpace(input.Filesystem)
	if filesystem == "" {
		filesystem = petCodeReviewFilesystem
	}
	switch filesystem {
	case "read-only", "workspace-write", "danger-full-access":
	default:
		return PetCodeReviewResult{}, fmt.Errorf("filesystem 必须是 read-only、workspace-write 或 danger-full-access")
	}
	reasoningEffort, err := normalizeReasoningEffort(input.ReasoningEffort)
	if err != nil {
		return PetCodeReviewResult{}, err
	}
	effortSelection := selection
	effortSelection.WorkspaceID = source.WorkspaceID
	declaredEfforts := s.declaredReasoningEfforts(ctx, effortSelection)
	if reasoningEffort == "" {
		// high by default, or the lowest declared tier above it.
		var ok bool
		if reasoningEffort, ok = defaultReasoningEffort(declaredEfforts, true); !ok {
			return PetCodeReviewResult{}, fmt.Errorf("评审模型没有声明不低于 high 的推理档位（%s）", strings.Join(declaredEfforts, "、"))
		}
	}
	// A review must stay strong: only known tiers at or above high qualify, and
	// the review model must actually offer the chosen one.
	if !reasoningEffortAtLeastHigh(reasoningEffort) {
		return PetCodeReviewResult{}, fmt.Errorf("评审 reasoning_effort 至少为 high，可选：%s", reviewReasoningEfforts)
	}
	if err := checkDeclaredReasoningEffort(reasoningEffort, declaredEfforts); err != nil {
		return PetCodeReviewResult{}, err
	}
	sourceAgent := "main"
	sourceModelID := ""
	claudeAccountID := ""
	if agents, agentErr := s.TaskAgents(ctx, source.ID); agentErr == nil && len(agents) > 0 {
		sourceAgent = agents[0].AgentID
		sourceModelID = agents[0].ModelID
		if selection.ModelSource == domain.ModelSourceClaudeNative {
			claudeAccountID = agents[0].ClaudeAccountID
		}
	}
	if input.ClaudeAccountID != nil {
		claudeAccountID = strings.TrimSpace(*input.ClaudeAccountID)
	}
	if sourceModelID == "" {
		return PetCodeReviewResult{}, fmt.Errorf("无法读取源 Task 模型，不能创建独立评审")
	}
	if sourceModelID == reviewModel.ID {
		return PetCodeReviewResult{}, fmt.Errorf("评审模型必须与源 Task 模型不同，避免同模型自审")
	}
	// A catalog id is not necessarily the id the runtime snapshot carries:
	// official models are keyed by account + wire model, and claude_native ids
	// are derived from the lowercased wire model. Compare the resolved identity
	// too, so a non-canonical catalog row cannot bypass the different-model
	// rule.
	resolvedReviewModel, _, _, err := s.resolveRuntimeSelection(ctx, runtimeSelectionInput{
		WorkspaceID: source.WorkspaceID, Backend: selection.Backend, ModelSource: selection.ModelSource,
		ModelID: selection.ModelID, WireModel: selection.WireModel, CodexAccountID: selection.CodexAccountID, ClaudeAccountID: claudeAccountID,
	})
	if err != nil {
		return PetCodeReviewResult{}, err
	}
	if sourceModelID == resolvedReviewModel.ID {
		return PetCodeReviewResult{}, fmt.Errorf("评审模型必须与源 Task 模型不同，避免同模型自审")
	}
	skillIDs, warning, err := s.petCodeReviewSkillIDs(ctx, project.ID, input.SkillIDs)
	if err != nil {
		return PetCodeReviewResult{}, err
	}
	sourceHead, err := s.petCodeReviewSourceHead(ctx, source, project, workspace)
	if err != nil {
		return PetCodeReviewResult{}, err
	}
	request := petCodeReviewRequest(source, input.Focus, sourceAgent, sourceHead)
	title := truncateAssistantText("代码评审："+source.Code+" "+source.Title, 120)
	review, err := s.CreateTask(ctx, CreateTaskInput{
		ProjectID: source.ProjectID, WorkspaceID: source.WorkspaceID, Title: title, Request: request,
		Backend: selection.Backend, ModelSource: selection.ModelSource, ModelID: selection.ModelID,
		WireModel: selection.WireModel, CodexAccountID: selection.CodexAccountID, ClaudeAccountID: claudeAccountID,
		ReasoningEffort: reasoningEffort, Filesystem: filesystem, Approval: "never",
		CollaborationMode: "single", MaxAgents: 1, KnowledgePolicy: "enabled",
		Isolation: "inplace", StartMode: "manual", SkillIDs: skillIDs,
	})
	if err != nil {
		return PetCodeReviewResult{}, err
	}
	if err := s.store.CreatePetCodeReviewLinkAtHead(ctx, review.ID, source.ID, sourceHead); err != nil {
		return PetCodeReviewResult{Task: review}, fmt.Errorf("Review Task 已创建但关联失败，未启动：%w", err)
	}
	s.watchPetTask(ctx, review.ID, "review")
	started, err := s.StartTask(ctx, review.ID)
	if err != nil {
		result := PetCodeReviewResult{Task: review}
		if warning != "" {
			result.Warnings = []string{warning}
		}
		return result, fmt.Errorf("Review Task 已创建但启动失败：%w", err)
	}
	review = started
	if _, err := s.SubmitPetDelegatedMessage(ctx, review.ID, request); err != nil {
		result := PetCodeReviewResult{Task: review}
		if warning != "" {
			result.Warnings = []string{warning}
		}
		return result, fmt.Errorf("Review Task 已启动但首条消息提交失败：%w", err)
	}
	s.recordPetWork(ctx, "task_created", review.ID, string(review.Status))
	result := PetCodeReviewResult{Task: review}
	if warning != "" {
		result.Warnings = []string{warning}
	}
	return result, nil
}

// petCodeReviewSkillIDs keeps explicitly requested vault Skills. When none are
// requested it resolves the tiered-code-review package from the vault, with the
// source project's library taking precedence over global. Legacy skills-table
// ids are not aliases: they are reported as unavailable, and a missing Skill is
// a warning instead of a fabricated selection, so the Review Task can still run.
func (s *Service) petCodeReviewSkillIDs(ctx context.Context, projectID string, requested []string) ([]string, string, error) {
	ids := make([]string, 0, len(requested))
	skipped := make([]string, 0)
	for _, id := range requested {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if !knowledgevault.IsVaultSkillID(id) {
			// Never fall back to the legacy skills table after the cutover.
			skipped = append(skipped, id)
			continue
		}
		ids = append(ids, id)
	}
	warning := ""
	if len(skipped) > 0 {
		warning = fmt.Sprintf("旧技能 ID 已不可用，已忽略：%s", strings.Join(skipped, ", "))
	}
	if len(ids) > 0 {
		return ids, warning, nil
	}
	if key, ok := s.vaultSkillKeyForName(ctx, projectID, petCodeReviewTieredSkillName); ok &&
		s.vaultSkillExistsInProject(ctx, projectID, key) {
		return []string{key}, warning, nil
	}
	missing := fmt.Sprintf("未找到可用的 %s Skill，Review Task 没有附加该 Skill", petCodeReviewTieredSkillName)
	if warning != "" {
		missing = warning + "；" + missing
	}
	return nil, missing, nil
}

func petCodeReviewRequest(source domain.Task, focus, sourceAgent, sourceHead string) string {
	var b strings.Builder
	b.WriteString("你是独立的高级代码评审 Agent。可以运行 git diff、测试和构建，但不得修改、提交、合并或部署源码。\n")
	fmt.Fprintf(&b, "源 Task：%s「%s」（%s，agent=%s）\n", source.Code, source.Title, source.ID, sourceAgent)
	if strings.TrimSpace(source.TaskBranch) != "" {
		fmt.Fprintf(&b, "源分支：%s\n", source.TaskBranch)
	}
	if strings.TrimSpace(source.TargetBranch) != "" {
		fmt.Fprintf(&b, "目标分支：%s\n", source.TargetBranch)
	}
	if strings.TrimSpace(source.WorktreeDir) != "" {
		fmt.Fprintf(&b, "源 Worktree：%s\n", source.WorktreeDir)
	} else {
		b.WriteString("源 Task 原地执行，直接检查当前 Workspace 的改动。\n")
	}
	if sourceHead != "" {
		fmt.Fprintf(&b, "评审基线（源 HEAD）：%s。评审前请核对。\n", sourceHead)
	}
	b.WriteString("临时文件和 go test -overlay 副本只放在 AHA2_SCRATCH_DIR。main/ 和 shared-* 上下文会重写。\n")
	if strings.TrimSpace(focus) != "" {
		fmt.Fprintf(&b, "owner 额外关注：%s\n", strings.TrimSpace(focus))
	}
	b.WriteString("\n请检查源 Task 的完整改动（git diff、变更文件、测试和构建证据），重点看：正确性、回归风险、测试覆盖、安全与数据风险。\n")
	b.WriteString("最终结果第一行必须是以下二选一：\n")
	b.WriteString("Verdict: APPROVE\n")
	b.WriteString("Verdict: REQUEST_CHANGES\n")
	b.WriteString("随后给出证据和必须修复项。没有明确 APPROVE 不得通过；不要只复述源码。\n")
	return b.String()
}

// petCodeReviewVerdict accepts only a complete verdict on the first non-empty
// line, never a quoted example or a verdict-like prefix elsewhere in the result.
func petCodeReviewVerdict(result string) string {
	for _, line := range strings.Split(result, "\n") {
		line = strings.ToUpper(strings.TrimSpace(line))
		if line == "" {
			continue
		}
		switch line {
		case petCodeReviewApprove, petCodeReviewRequestChanges:
			return line
		default:
			return ""
		}
	}
	return ""
}

func (s *Service) requirePetCodeReview(ctx context.Context, source domain.Task, reviewTaskID string) error {
	if _, err := s.store.PetCodeReviewSource(ctx, source.ID); err == nil {
		// Finishing an actual review is not approval of its source. In particular,
		// REQUEST_CHANGES may finish the review but must still block the source.
		if source.Status != domain.TaskWaitingUser && source.Status != domain.TaskCompleted {
			return fmt.Errorf("Review Task 尚未结束评审执行")
		}
		turn, err := s.store.LatestSucceededTurnForAgent(ctx, source.ID, "main")
		if err != nil {
			return fmt.Errorf("Review Task 没有成功的评审结果")
		}
		if petCodeReviewVerdict(turn.Result) == "" {
			return fmt.Errorf("Review Task 最新结果首个非空行必须是 Verdict: APPROVE 或 Verdict: REQUEST_CHANGES")
		}
		return nil
	} else if !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("无法读取 Review Task 关联：%w", err)
	}
	agents, err := s.TaskAgents(ctx, source.ID)
	if err != nil {
		return fmt.Errorf("无法读取源 Task 的权限配置：%w", err)
	}
	reviewTaskID = strings.TrimSpace(reviewTaskID)
	if reviewTaskID == "" || reviewTaskID == source.ID {
		return fmt.Errorf("review_decision=required 时必须提供独立 Review Task 的 review_task_id")
	}
	review, err := s.store.Task(ctx, reviewTaskID)
	if err != nil {
		return fmt.Errorf("Review Task 不存在")
	}
	if review.ProjectID != source.ProjectID {
		return fmt.Errorf("Review Task 必须与源 Task 属于同一项目")
	}
	linkedSourceID, err := s.store.PetCodeReviewSource(ctx, review.ID)
	if err != nil || linkedSourceID != source.ID {
		return fmt.Errorf("Review Task 未关联到源 Task")
	}
	// Only the latest associated review can approve the source, even if an
	// older review passed. A later review supersedes every earlier verdict.
	reviews, err := s.store.PetCodeReviewsForSource(ctx, source.ID)
	if err != nil {
		return fmt.Errorf("无法读取源 Task 的评审关联：%w", err)
	}
	if len(reviews) == 0 || reviews[len(reviews)-1] != review.ID {
		return fmt.Errorf("必须提供源 Task 最新关联 Review Task 的 review_task_id")
	}
	if review.Status != domain.TaskCompleted {
		return fmt.Errorf("Review Task 尚未完成")
	}
	reviewAgents, err := s.TaskAgents(ctx, review.ID)
	if err != nil || len(reviewAgents) == 0 {
		return fmt.Errorf("无法读取 Review Task 的权限配置")
	}
	// The review must remain an independent, strong review regardless of how
	// the task was created or later edited.
	if len(agents) == 0 {
		return fmt.Errorf("无法读取源 Task 的模型配置")
	}
	sourceModelID := strings.TrimSpace(agents[0].ModelID)
	reviewAgent := reviewAgents[0]
	if err := validatePetCodeReviewRuntime(sourceModelID, reviewAgent.ModelID, reviewAgent.Filesystem, reviewAgent.ReasoningEffort, reviewAgent.Approval); err != nil {
		return err
	}
	if strings.TrimSpace(review.Isolation) != "inplace" {
		return fmt.Errorf("Review Task 必须使用 inplace 隔离")
	}
	turn, err := s.store.LatestSucceededTurnForAgent(ctx, review.ID, "main")
	if err != nil {
		return fmt.Errorf("Review Task 没有成功的评审结果")
	}
	if err := s.checkPetCodeReviewSourceHead(ctx, source, turn); err != nil {
		return err
	}
	if turn.RuntimeConfigSnapshotID != reviewAgent.RuntimeConfigSnapshotID {
		// A later interrupted attempt may have changed the current runtime.
		// Validate the snapshot that actually produced the retained verdict.
		snapshot, err := s.store.RuntimeSnapshot(ctx, turn.RuntimeConfigSnapshotID)
		if err != nil {
			return fmt.Errorf("无法读取评审结果对应的运行配置")
		}
		filesystem, approval := parsePermissionsJSON(snapshot.PermissionsJSON)
		if err := validatePetCodeReviewRuntime(sourceModelID, snapshot.ModelID, filesystem, snapshot.ReasoningEffort, approval); err != nil {
			return err
		}
	}
	result := strings.ToUpper(turn.Result)
	if strings.Contains(result, petCodeReviewRequestChanges) {
		return fmt.Errorf("Review Task 要求修改，不能完成源 Task")
	}
	if petCodeReviewVerdict(turn.Result) != petCodeReviewApprove {
		return fmt.Errorf("Review Task 未给出 Verdict: APPROVE")
	}
	return nil
}

func validatePetCodeReviewRuntime(sourceModelID, modelID, filesystem, effort, approval string) error {
	if sourceModelID == "" || strings.TrimSpace(modelID) == "" || modelID == sourceModelID {
		return fmt.Errorf("Review Task 必须使用与源 Task 不同的模型")
	}
	switch strings.TrimSpace(filesystem) {
	case "read-only", "workspace-write", "danger-full-access":
	default:
		return fmt.Errorf("Review Task 的 filesystem 配置无效")
	}
	if !reasoningEffortAtLeastHigh(effort) {
		return fmt.Errorf("Review Task 的推理强度至少为 high（%s）", reviewReasoningEfforts)
	}
	if approval != "never" {
		return fmt.Errorf("Review Task 必须使用 never 审批")
	}
	return nil
}

func (s *Service) petCodeReviewFollowupHead(ctx context.Context, reviewID string) (string, error) {
	sourceID, err := s.store.PetCodeReviewSource(ctx, reviewID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	source, err := s.store.Task(ctx, sourceID)
	if err != nil {
		return "", err
	}
	project, err := s.store.Project(ctx, source.ProjectID)
	if err != nil {
		return "", err
	}
	workspace, err := s.store.Workspace(ctx, source.WorkspaceID)
	if err != nil {
		return "", err
	}
	return s.petCodeReviewSourceHead(ctx, source, project, workspace)
}

func (s *Service) checkPetCodeReviewSourceHead(ctx context.Context, source domain.Task, turn domain.Turn) error {
	project, err := s.store.Project(ctx, source.ProjectID)
	if err != nil {
		return err
	}
	baseline, err := s.store.PetCodeReviewVerdictHead(ctx, turn, source.ID)
	if err != nil {
		return fmt.Errorf("无法读取评审基线：%w", err)
	}
	if baseline == "" && project.ProjectType != "git" {
		return nil
	}
	if baseline == "" {
		return fmt.Errorf("Review Task 缺少源 HEAD 基线，请重新评审")
	}
	workspace, err := s.store.Workspace(ctx, source.WorkspaceID)
	if err != nil {
		return err
	}
	head, err := s.petCodeReviewSourceHead(ctx, source, project, workspace)
	if err != nil {
		return err
	}
	if head != baseline {
		return fmt.Errorf("源 Task 的 HEAD 已偏离评审基线（%s → %s），请重新评审", baseline, head)
	}
	return nil
}

func (s *Service) petCodeReviewSourceHead(ctx context.Context, source domain.Task, project domain.Project, workspace domain.Workspace) (string, error) {
	if project.ProjectType != "git" {
		return "", nil
	}
	dir := source.TaskWorkspacePath
	if dir == "" {
		dir = workspace.RootPath
	}
	s.loadWorkspaceSSHPassword(&workspace)
	head, err := gitText(ctx, workspacepkg.RunnerFor(workspace), dir, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil || head == "" {
		return "", fmt.Errorf("无法读取源 Task 的 Git HEAD")
	}
	return head, nil
}
