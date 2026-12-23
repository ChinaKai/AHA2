package app

import (
	"context"
	"fmt"
	"path"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/workspace"
)

const (
	// mergeStrategyFastForward means the target branch simply moved forward to
	// the task branch HEAD, so target_head_after == source_head.
	mergeStrategyFastForward = "fast_forward"
	// mergeStrategyMergeCommit means the branches had diverged and a new merge
	// commit was created on the target branch.
	mergeStrategyMergeCommit = "merge_commit"
	// mergeStrategyNone means the task branch had no commits to merge.
	mergeStrategyNone = "none"
)

// PetFinalizeTaskWorktreeResult reports what the worktree closeout actually did.
// The head fields let the pet quote the exact target branch HEAD and describe
// how the task commits landed without inspecting git again.
type PetFinalizeTaskWorktreeResult struct {
	TaskID           string `json:"task_id"`
	TargetBranch     string `json:"target_branch"`
	Commits          int    `json:"commits"`
	Merged           bool   `json:"merged"`
	NoChanges        bool   `json:"no_changes"`
	MergeStrategy    string `json:"merge_strategy"`
	SourceHead       string `json:"source_head"`
	TargetHeadBefore string `json:"target_head_before"`
	TargetHeadAfter  string `json:"target_head_after"`
	WorktreeRemoved  bool   `json:"worktree_removed"`
	BranchDeleted    bool   `json:"branch_deleted"`
}

// PetFinalizeTaskWorktree merges a completed Task's worktree back into its
// target branch, then removes the worktree and task branch. It refuses to
// touch a dirty worktree, a dirty primary working tree, or a merge conflict.
//
// Before deleting anything it verifies that the worktree is still clean, that
// its HEAD is already an ancestor of the target branch, that it is not
// git-locked, and that it has no submodules. Only after those checks may a
// local Windows worktree fall back to a long-path aware directory delete when
// git's own removal hits MAX_PATH; --force is never used.
//
// Existing leftover .aha2-worktrees/<task> directories were created by older
// builds. They are not cleaned automatically. Manual removal is safe only
// after confirming all of the following for that specific directory:
//   - it is not listed by `git worktree list` (metadata was already pruned),
//   - `git -C <dir> status --porcelain` is empty (or the directory no longer
//     contains a usable checkout),
//   - every commit you care about is already on the target branch
//     (`git -C <repo> merge-base --is-ancestor <task-head> <target>`),
//   - it is not git-locked and contains no submodules with unpushed commits.
//
// When in doubt, keep the directory; it costs disk space, not correctness.
func (s *Service) PetFinalizeTaskWorktree(ctx context.Context, taskID string) (_ PetFinalizeTaskWorktreeResult, retErr error) {
	s.worktreeLifecycleMu.Lock()
	defer s.worktreeLifecycleMu.Unlock()
	task, _, err := s.petManageableTask(ctx, taskID)
	if err != nil {
		return PetFinalizeTaskWorktreeResult{}, err
	}
	if task.Status != domain.TaskCompleted {
		return PetFinalizeTaskWorktreeResult{}, fmt.Errorf("只有已完成的 Task 才能收尾 worktree；当前状态为 %s", task.Status)
	}
	worktreePath := strings.TrimSpace(task.TaskWorkspacePath)
	taskBranch := strings.TrimSpace(task.TaskBranch)
	if task.Isolation != "worktree" || worktreePath == "" || taskBranch == "" {
		return PetFinalizeTaskWorktreeResult{}, fmt.Errorf("该 Task 不是 worktree 隔离，或没有可清理的 worktree")
	}
	if err := validateGitRef(taskBranch); err != nil {
		return PetFinalizeTaskWorktreeResult{}, fmt.Errorf("Task 分支名不合法：%w", err)
	}
	item, err := s.store.Workspace(ctx, task.WorkspaceID)
	if err != nil {
		return PetFinalizeTaskWorktreeResult{}, fmt.Errorf("Workspace 不存在")
	}
	s.loadWorkspaceSSHPassword(&item)
	defer func() { retErr = redactWorkspaceSSHError(item, retErr) }()
	runner, closeRunner := workspace.RunnerForOperation(item)
	defer closeRunner()
	if gitLongPathConfigRequired(item) {
		// Git for Windows only descends past MAX_PATH when core.longpaths is
		// enabled. Without it, status can report a clean tree while missing
		// untracked files in deep directories, so every finalize git command
		// runs with the config explicitly enabled.
		runner = longPathsGitRunner{Runner: runner}
	}
	root := item.RootPath
	if sameGitPath(worktreePath, root) {
		return PetFinalizeTaskWorktreeResult{}, fmt.Errorf("Task 没有实际创建独立 worktree（路径等于 Workspace 根目录），拒绝合并/清理")
	}
	registered, err := gitWorktreePaths(ctx, runner, root)
	if err != nil {
		return PetFinalizeTaskWorktreeResult{}, fmt.Errorf("读取 Workspace worktree 列表失败：%w", err)
	}
	if !containsGitPath(registered, worktreePath) {
		return PetFinalizeTaskWorktreeResult{}, fmt.Errorf("worktree 未注册在 Workspace 仓库中，拒绝清理：%s", worktreePath)
	}
	if err := verifyTaskGitMetadata(ctx, runner, root, worktreePath); err != nil {
		return PetFinalizeTaskWorktreeResult{}, err
	}
	toplevel, err := gitText(ctx, runner, worktreePath, "rev-parse", "--show-toplevel")
	if err != nil || !sameGitPath(toplevel, worktreePath) {
		return PetFinalizeTaskWorktreeResult{}, fmt.Errorf("worktree 路径与仓库记录不一致，拒绝清理：%s", worktreePath)
	}
	status, err := gitWorktreeStatus(ctx, runner, worktreePath)
	if err != nil {
		return PetFinalizeTaskWorktreeResult{}, fmt.Errorf("检查 worktree 状态失败：%w", err)
	}
	if status != "" {
		return PetFinalizeTaskWorktreeResult{}, fmt.Errorf("worktree 有未提交改动；请先在 Task 内提交或处理，未合并/清理：%s", worktreePath)
	}
	// The source head is the branch ref that will actually be merged, not the
	// worktree checkout state. In a normal worktree they are identical; if a
	// detached worktree ever diverged, the pre-delete ancestor check still
	// refuses to remove it.
	sourceHead, err := gitText(ctx, runner, root, "rev-parse", "--verify", taskBranch+"^{commit}")
	if err != nil {
		return PetFinalizeTaskWorktreeResult{}, fmt.Errorf("读取 Task 分支 HEAD 失败：%w", err)
	}

	target := strings.TrimSpace(task.TargetBranch)
	if target == "" {
		target, err = gitText(ctx, runner, root, "symbolic-ref", "--short", "HEAD")
		if err != nil || strings.TrimSpace(target) == "" {
			return PetFinalizeTaskWorktreeResult{}, fmt.Errorf("无法确定目标分支；请在 Task 中设置 Target Branch")
		}
	}
	target = strings.TrimSpace(target)
	if err := validateGitRef(target); err != nil {
		return PetFinalizeTaskWorktreeResult{}, fmt.Errorf("目标分支名不合法：%w", err)
	}
	targetHeadBefore, err := gitText(ctx, runner, root, "rev-parse", "--verify", target+"^{commit}")
	if err != nil {
		return PetFinalizeTaskWorktreeResult{}, fmt.Errorf("目标分支 %s 不存在：%w", target, err)
	}
	countText, err := gitText(ctx, runner, worktreePath, "rev-list", "--count", target+"..HEAD")
	if err != nil {
		return PetFinalizeTaskWorktreeResult{}, fmt.Errorf("比较目标分支与 Task 分支失败：%w", err)
	}
	commits, _ := strconv.Atoi(strings.TrimSpace(countText))
	result := PetFinalizeTaskWorktreeResult{
		TaskID: task.ID, TargetBranch: target, Commits: commits,
		SourceHead: sourceHead, TargetHeadBefore: targetHeadBefore,
	}
	previousBranch := ""
	switched := false
	if commits == 0 {
		result.NoChanges = true
		result.MergeStrategy = mergeStrategyNone
		result.TargetHeadAfter = targetHeadBefore
		current, currentErr := gitText(ctx, runner, root, "symbolic-ref", "--short", "HEAD")
		if currentErr != nil || strings.TrimSpace(current) == "" {
			return result, fmt.Errorf("原 Workspace 处于 detached HEAD，无法安全清理")
		}
		current = strings.TrimSpace(current)
		if current != target {
			if output, checkoutErr := gitRun(ctx, runner, root, "checkout", target); checkoutErr != nil {
				return result, fmt.Errorf("切换到目标分支 %s 清理失败：%s", target, gitErrorText(output, checkoutErr))
			}
			previousBranch, switched = current, true
		}
	} else {
		previousBranch, switched, err = s.mergeTaskWorktree(ctx, runner, root, target, taskBranch, worktreePath, &result)
		if err != nil {
			return result, err
		}
	}

	// Re-check immediately before deleting: the merge must have landed and the
	// worktree must still be clean. A failed check keeps the worktree intact.
	if err := verifyWorktreeSafeToRemove(ctx, runner, root, worktreePath, target); err != nil {
		return result, err
	}
	if err := s.removeFinalizedWorktree(ctx, item, runner, root, worktreePath); err != nil {
		return result, err
	}
	result.WorktreeRemoved = true
	deleted, err := gitRun(ctx, runner, root, "branch", "-d", taskBranch)
	if err != nil {
		return result, fmt.Errorf("worktree 已删除，但删除临时分支 %s 失败：%s", taskBranch, gitErrorText(deleted, err))
	}
	result.BranchDeleted = true
	if switched {
		if output, checkoutErr := gitRun(ctx, runner, root, "checkout", previousBranch); checkoutErr != nil {
			return result, fmt.Errorf("worktree 和分支已清理，但切回原分支 %s 失败：%s", previousBranch, gitErrorText(output, checkoutErr))
		}
	}
	if err := s.store.UpdateTaskWorkspace(ctx, task.ID, "", task.BaseCommit, task.TaskBranch, task.TargetBranch, timeString(s.now().UTC())); err != nil {
		return result, fmt.Errorf("worktree 已清理，但更新 Task 记录失败：%w", err)
	}
	_ = s.store.AppendPetEvent(ctx, domain.PetEvent{
		ID: domain.NewID("pet_event"), At: s.now().UTC(), Actor: "pet",
		Kind: "worktree_finalized", Detail: task.ID, Status: "completed",
	})
	s.auditWorktreeFinalize(ctx, result)
	return result, nil
}

// auditWorktreeFinalize records the merge shape in audit_events. Details carry
// only the merge strategy and commit ids; no credentials or workspace paths.
func (s *Service) auditWorktreeFinalize(ctx context.Context, result PetFinalizeTaskWorktreeResult) {
	ownerID, _ := s.store.PrimaryOwnerID(ctx)
	details := map[string]any{
		"merge_strategy":     result.MergeStrategy,
		"source_head":        result.SourceHead,
		"target_head_before": result.TargetHeadBefore,
		"target_head_after":  result.TargetHeadAfter,
		"commits":            result.Commits,
	}
	_ = s.store.AppendAudit(ctx, ownerID, "pet.worktree.finalize", "task", result.TaskID, details, s.now().UTC().Format(time.RFC3339Nano))
}

func (s *Service) mergeTaskWorktree(ctx context.Context, runner workspace.Runner, root, target, taskBranch, worktreePath string, result *PetFinalizeTaskWorktreeResult) (string, bool, error) {
	rootStatus, err := gitText(ctx, runner, root, "status", "--porcelain")
	if err != nil {
		return "", false, fmt.Errorf("检查原 Workspace 状态失败：%w", err)
	}
	if strings.TrimSpace(rootStatus) != "" {
		return "", false, fmt.Errorf("原 Workspace 有未提交改动；未合并/清理")
	}
	current, err := gitText(ctx, runner, root, "symbolic-ref", "--short", "HEAD")
	if err != nil || strings.TrimSpace(current) == "" {
		return "", false, fmt.Errorf("原 Workspace 处于 detached HEAD，无法安全合并")
	}
	current = strings.TrimSpace(current)
	switched := current != target
	if switched {
		if output, err := gitRun(ctx, runner, root, "checkout", target); err != nil {
			return "", false, fmt.Errorf("切换到目标分支 %s 失败：%s", target, gitErrorText(output, err))
		}
	}
	if _, ffErr := gitRun(ctx, runner, root, "merge", "--ff-only", taskBranch); ffErr == nil {
		result.Merged = true
		result.MergeStrategy = mergeStrategyFastForward
	} else {
		message := fmt.Sprintf("merge %s into %s", taskBranch, target)
		if output, err := gitRun(ctx, runner, root, "merge", "--no-ff", "-m", message, taskBranch); err != nil {
			_, _ = gitRun(ctx, runner, root, "merge", "--abort")
			if switched {
				_, _ = gitRun(ctx, runner, root, "checkout", current)
			}
			return "", false, fmt.Errorf("合并失败（可能有冲突），worktree 已保留：%s（%s）", worktreePath, gitErrorText(output, err))
		}
		result.Merged = true
		result.MergeStrategy = mergeStrategyMergeCommit
	}
	targetHeadAfter, err := gitText(ctx, runner, root, "rev-parse", "--verify", target+"^{commit}")
	if err != nil {
		return "", false, fmt.Errorf("合并已执行，但读取目标分支 %s 的 HEAD 失败（worktree 已保留）：%w", target, err)
	}
	result.TargetHeadAfter = targetHeadAfter
	return current, switched, nil
}

// verifyWorktreeSafeToRemove is the delete-time guard. It repeats the clean
// check and additionally requires the worktree HEAD to be an ancestor of the
// target branch, so a worktree can never be deleted before its commits are
// merged. Force deletion is never used.
func verifyWorktreeSafeToRemove(ctx context.Context, runner workspace.Runner, root, worktreePath, target string) error {
	if err := verifyTaskGitMetadata(ctx, runner, root, worktreePath); err != nil {
		return err
	}
	status, err := gitWorktreeStatus(ctx, runner, worktreePath)
	if err != nil {
		return fmt.Errorf("删除前检查 worktree 状态失败（路径 %s）：%w", worktreePath, err)
	}
	if status != "" {
		return fmt.Errorf("worktree 有未提交改动，已保留：%s", worktreePath)
	}
	head, err := gitText(ctx, runner, worktreePath, "rev-parse", "HEAD")
	if err != nil {
		return fmt.Errorf("删除前读取 worktree HEAD 失败（路径 %s）：%w", worktreePath, err)
	}
	if output, err := gitRun(ctx, runner, root, "merge-base", "--is-ancestor", head, target); err != nil {
		return fmt.Errorf("worktree HEAD %s 尚未合入目标分支 %s，已保留：%s（%s）", head, target, worktreePath, gitErrorText(output, err))
	}
	return nil
}

func verifyTaskGitMetadata(ctx context.Context, runner workspace.Runner, root, worktreePath string) error {
	metadata, err := workspace.CheckGitCheckoutMetadata(ctx, runner, root, worktreePath)
	if err != nil || metadata.GitDir == metadata.CommonDir {
		return fmt.Errorf("Task worktree 的 Git 元数据与 Workspace 不匹配，拒绝合并或清理")
	}
	return nil
}

// removeFinalizedWorktree removes a worktree whose contents were already
// verified clean and merged. It first asks git (never with --force); when a
// local worktree cannot be deleted (on Windows usually because nested paths
// exceed MAX_PATH), it removes the tree through the extended-length path and
// prunes the stale git worktree metadata. Locked worktrees and worktrees with
// checked-out submodules are never bypassed, because their git-level safety
// cannot be reproduced by a plain directory delete.
func (s *Service) removeFinalizedWorktree(ctx context.Context, item domain.Workspace, runner workspace.Runner, root, worktreePath string) error {
	locked, err := gitWorktreeLocked(ctx, runner, root, worktreePath)
	if err != nil {
		return fmt.Errorf("删除 worktree 前检查 lock 状态失败（路径 %s）：%w", worktreePath, err)
	}
	if locked {
		return fmt.Errorf("worktree 已被 git lock，拒绝自动清理；请先确认原因后执行 git worktree unlock：%s", worktreePath)
	}
	hasSubmodules, err := worktreeHasInitializedSubmodules(ctx, runner, worktreePath)
	if err != nil {
		return fmt.Errorf("删除 worktree 前检查子模块失败（路径 %s）：%w", worktreePath, err)
	}
	if hasSubmodules {
		return fmt.Errorf("worktree 含已初始化的子模块，git 需要 --force 才能删除；为安全起见拒绝自动清理：%s", worktreePath)
	}

	removed, removeErr := gitRun(ctx, runner, root, "worktree", "remove", "--", worktreePath)
	if removeErr == nil {
		return nil
	}
	gitReason := gitErrorText(removed, removeErr)
	// Only a MAX_PATH failure may use the long-path fallback. Other failures
	// (permissions, dirty contents, submodules, corrupt metadata, ...) must be
	// reported and must keep the directory; bypassing git there could destroy
	// data it deliberately refused to remove.
	if !isPathTooLongFailure(gitReason) || !workspace.SupportsLocalRemoval(item) {
		return fmt.Errorf("删除 worktree 失败（路径 %s）：%s", worktreePath, gitReason)
	}
	if err := workspace.RemoveAllLongPath(worktreePath); err != nil {
		return fmt.Errorf("删除 worktree 失败（路径 %s）：git worktree remove: %s；本地长路径删除: %v", worktreePath, gitReason, err)
	}
	pruned, pruneErr := gitRun(ctx, runner, root, "worktree", "prune")
	if pruneErr != nil {
		return fmt.Errorf("worktree 目录已删除（路径 %s），但清理 git worktree 元数据失败：%s", worktreePath, gitErrorText(pruned, pruneErr))
	}
	return nil
}

func gitWorktreeLocked(ctx context.Context, runner workspace.Runner, root, worktreePath string) (bool, error) {
	output, err := gitText(ctx, runner, root, "worktree", "list", "--porcelain")
	if err != nil {
		return false, err
	}
	current := ""
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "worktree ") {
			current = strings.TrimSpace(strings.TrimPrefix(line, "worktree "))
			continue
		}
		if current == "" {
			continue
		}
		if line == "locked" || strings.HasPrefix(line, "locked ") {
			// Git records the canonical (usually uppercase-drive) path while
			// Task records may use lowercase or backslashes. Compare with the
			// same case-insensitive path rule used for registration checks.
			if sameGitPath(current, worktreePath) {
				return true, nil
			}
		}
	}
	return false, nil
}

// worktreeHasInitializedSubmodules reports whether any submodule has a
// checkout in this worktree. "git submodule status" prefixes uninitialized
// entries with '-', which git worktree remove can still handle; every other
// status means real submodule content that a plain directory delete must not
// discard.
func worktreeHasInitializedSubmodules(ctx context.Context, runner workspace.Runner, worktreePath string) (bool, error) {
	result, err := gitRun(ctx, runner, worktreePath, "submodule", "status", "--recursive")
	if err != nil {
		return false, fmt.Errorf("%s", gitErrorText(result, err))
	}
	for _, line := range strings.Split(result.Stdout, "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		if !strings.HasPrefix(line, "-") {
			return true, nil
		}
	}
	return false, nil
}

// longPathsGitRunner injects -c core.longpaths=true into git -C commands so
// Git for Windows can traverse and delete deep paths. It is only applied when
// the git process itself runs on Windows.
type longPathsGitRunner struct {
	workspace.Runner
}

func (r longPathsGitRunner) DetectedPlatform() string { return "windows" }

func (r longPathsGitRunner) Run(ctx context.Context, command workspace.Command, handler workspace.LineHandler) (workspace.Result, error) {
	if command.Executable == "git" && len(command.Args) >= 2 && command.Args[0] == "-C" {
		args := make([]string, 0, len(command.Args)+2)
		args = append(args, command.Args[0], command.Args[1], "-c", "core.longpaths=true")
		args = append(args, command.Args[2:]...)
		command.Args = args
	}
	return r.Runner.Run(ctx, command, handler)
}

func gitLongPathConfigRequired(item domain.Workspace) bool {
	if workspace.IsWindowsWorkspace(item) {
		return true
	}
	return runtime.GOOS == "windows" && workspace.SupportsLocalRemoval(item)
}

// gitWorktreeStatus returns porcelain status and treats a MAX_PATH warning on
// stderr as an inspection failure. Git for Windows can exit 0 while silently
// skipping deep untracked files; treating that as clean would delete data.
func gitWorktreeStatus(ctx context.Context, runner workspace.Runner, worktreePath string) (string, error) {
	result, err := gitRun(ctx, runner, worktreePath, "status", "--porcelain")
	if err != nil {
		return "", fmt.Errorf("%s", gitErrorText(result, err))
	}
	if isPathTooLongFailure(result.Stderr) {
		return "", fmt.Errorf("git status 无法检查超长路径，拒绝判定为干净：%s", strings.TrimSpace(result.Stderr))
	}
	return strings.TrimSpace(result.Stdout), nil
}

func isPathTooLongFailure(text string) bool {
	lower := strings.ToLower(text)
	return strings.Contains(lower, "filename too long") ||
		strings.Contains(lower, "file name too long") ||
		strings.Contains(lower, "filename or extension is too long")
}

func gitWorktreePaths(ctx context.Context, runner workspace.Runner, root string) ([]string, error) {
	output, err := gitText(ctx, runner, root, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}
	paths := []string{}
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "worktree ") {
			paths = append(paths, strings.TrimSpace(strings.TrimPrefix(line, "worktree ")))
		}
	}
	return paths, nil
}

func containsGitPath(paths []string, want string) bool {
	for _, candidate := range paths {
		if sameGitPath(candidate, want) {
			return true
		}
	}
	return false
}

func sameGitPath(left, right string) bool {
	return strings.EqualFold(cleanGitPath(left), cleanGitPath(right))
}

func cleanGitPath(value string) string {
	value = strings.ReplaceAll(strings.TrimSpace(value), "\\", "/")
	value = strings.TrimRight(value, "/")
	if value == "" {
		return ""
	}
	return path.Clean(value)
}

func validateGitRef(value string) error {
	value = strings.TrimSpace(value)
	if value == "" {
		return fmt.Errorf("不能为空")
	}
	if strings.HasPrefix(value, "-") || strings.ContainsAny(value, " \t\r\n") {
		return fmt.Errorf("包含非法字符")
	}
	return nil
}

func gitText(ctx context.Context, runner workspace.Runner, dir string, args ...string) (string, error) {
	result, err := gitRun(ctx, runner, dir, args...)
	if err != nil {
		return "", fmt.Errorf("%s", gitErrorText(result, err))
	}
	return strings.TrimSpace(result.Stdout), nil
}

func gitRun(ctx context.Context, runner workspace.Runner, dir string, args ...string) (workspace.Result, error) {
	command := append([]string{"-C", dir}, workspace.GitSafetyArgs(workspace.IsWindowsRunner(runner))...)
	command = append(command, args...)
	result, err := runner.Run(ctx, workspace.Command{
		Executable: "git", Args: command, Timeout: 2 * time.Minute,
	}, nil)
	if err != nil {
		return result, err
	}
	if result.ExitCode != 0 {
		return result, fmt.Errorf("git exited with code %d", result.ExitCode)
	}
	return result, nil
}

func gitErrorText(result workspace.Result, err error) string {
	message := strings.TrimSpace(result.Stderr)
	if message == "" {
		message = strings.TrimSpace(result.Stdout)
	}
	if message != "" {
		return message
	}
	if err != nil {
		return err.Error()
	}
	return "git command failed"
}
