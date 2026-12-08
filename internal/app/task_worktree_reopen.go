package app

import (
	"context"
	"fmt"
	"strings"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/workspace"
)

func (s *Service) reopenTaskWorktree(ctx context.Context, task domain.Task) (_ *domain.Task, retErr error) {
	if task.Isolation != "worktree" {
		return nil, nil
	}
	project, err := s.store.Project(ctx, task.ProjectID)
	if err != nil || project.ProjectType != "git" {
		return nil, err
	}
	item, err := s.store.Workspace(ctx, task.WorkspaceID)
	if err != nil {
		return nil, err
	}
	s.loadWorkspaceSSHPassword(&item)
	defer func() { retErr = redactWorkspaceSSHError(item, retErr) }()
	runner := workspace.RunnerFor(item)
	root := item.RootPath
	if workDir := strings.TrimSpace(task.TaskWorkspacePath); workDir != "" && !sameGitPath(workDir, root) {
		checkout, err := gitText(ctx, runner, workDir, "rev-parse", "--show-toplevel")
		if err == nil && sameGitPath(checkout, workDir) {
			if err := verifyTaskGitMetadata(ctx, runner, root, workDir); err != nil {
				return nil, err
			}
			return nil, nil
		}
	}
	if s.preparer == nil {
		return nil, fmt.Errorf("无法重建隔离 worktree：Workspace 准备器不可用")
	}
	target := strings.TrimSpace(task.TargetBranch)
	if target == "" {
		target = strings.TrimSpace(project.DefaultBranch)
	}
	if target == "" {
		target, err = gitText(ctx, runner, root, "symbolic-ref", "--short", "HEAD")
		if err != nil {
			return nil, fmt.Errorf("无法确定 worktree 的目标分支：%w", err)
		}
	}
	if err := validateGitRef(target); err != nil {
		return nil, fmt.Errorf("目标分支无效：%w", err)
	}
	if _, err := gitText(ctx, runner, root, "rev-parse", "--verify", "refs/heads/"+target+"^{commit}"); err != nil {
		return nil, fmt.Errorf("无法解析 worktree 的目标分支 %s：%w", target, err)
	}
	if err := removeMissingTaskWorktree(ctx, runner, root, task.TaskWorkspacePath); err != nil {
		return nil, err
	}
	prepared, err := s.preparer.Prepare(ctx, item, task.ID, target, task.TaskBranch, "worktree", task.WorktreeDir)
	if err != nil {
		return nil, fmt.Errorf("重建隔离 worktree 失败：%w", err)
	}
	if prepared.Path == "" || sameGitPath(prepared.Path, root) ||
		prepared.Branch == "" || prepared.BaseCommit == "" || prepared.TargetBranch != target {
		return nil, fmt.Errorf("重开任务需要有效的独立 worktree")
	}
	if err := verifyTaskGitMetadata(ctx, runner, root, prepared.Path); err != nil {
		return nil, err
	}

	task.TaskWorkspacePath = prepared.Path
	task.BaseCommit = prepared.BaseCommit
	task.TaskBranch = prepared.Branch
	task.TargetBranch = prepared.TargetBranch
	return &task, nil
}

// When a checkout was deleted outside AHA, Git can still consider its branch
// checked out. Remove only that missing registration, and keep the branch.
func removeMissingTaskWorktree(ctx context.Context, runner workspace.Runner, root, workDir string) error {
	if workDir == "" || sameGitPath(root, workDir) {
		return nil
	}
	listing, err := gitText(ctx, runner, root, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return err
	}
	for _, entry := range strings.Split(listing, "\x00\x00") {
		record, fields, _ := strings.Cut(entry, "\x00")
		path, ok := strings.CutPrefix(record, "worktree ")
		if ok && sameGitPath(path, workDir) && strings.Contains("\x00"+fields, "\x00prunable ") {
			if _, err := gitText(ctx, runner, root, "worktree", "remove", "--", path); err != nil {
				return fmt.Errorf("无法清理已不存在的 worktree 注册：%w", err)
			}
			return nil
		}
	}
	return nil
}
