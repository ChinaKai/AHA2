package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

type PreparedTaskWorkspace struct {
	Path         string
	BaseCommit   string
	Branch       string
	TargetBranch string
}

func PrepareTaskWorkspace(ctx context.Context, item domain.Workspace, taskID, targetBranch, taskBranch, isolation, worktreeDir string) (PreparedTaskWorkspace, error) {
	if isolation != "worktree" {
		return PreparedTaskWorkspace{Path: item.RootPath}, nil
	}
	return prepareGitWorktree(ctx, item, RunnerFor(item), taskID, targetBranch, taskBranch, worktreeDir)
}

func prepareGitWorktree(ctx context.Context, item domain.Workspace, runner Runner, taskID, targetBranch, taskBranch, worktreeDir string) (PreparedTaskWorkspace, error) {
	if targetBranch == "" {
		targetBranch = "HEAD"
	}
	if taskBranch == "" {
		taskBranch = "aha/" + taskID
	}
	gitArgs := append([]string{"-C", item.RootPath}, GitSafetyArgs(IsWindowsWorkspace(item) || IsWindowsRunner(runner))...)
	gitCheck, err := runner.Run(ctx, Command{
		Executable: "git", Args: append(gitArgs, "rev-parse", "--show-toplevel"),
		Timeout: 20 * time.Second,
	}, nil)
	if err != nil {
		return PreparedTaskWorkspace{}, worktreePreparationError(item, "check Git workspace root", err)
	}
	if gitCheck.ExitCode != 0 || !sameWorkspaceRoot(item, strings.TrimSpace(gitCheck.Stdout)) {
		return PreparedTaskWorkspace{Path: item.RootPath}, nil
	}
	baseRef := targetBranch
	base, err := runner.Run(ctx, Command{
		Executable: "git", Args: append(gitArgs, "rev-parse", baseRef),
		Timeout: 20 * time.Second,
	}, nil)
	if err != nil {
		return PreparedTaskWorkspace{}, worktreePreparationError(item, "resolve worktree base", err)
	}
	if base.ExitCode != 0 && baseRef != "HEAD" {
		// A missing target branch can still use the current checkout.
		baseRef = "HEAD"
		base, err = runner.Run(ctx, Command{
			Executable: "git", Args: append(gitArgs, "rev-parse", baseRef),
			Timeout: 20 * time.Second,
		}, nil)
		if err != nil {
			return PreparedTaskWorkspace{}, worktreePreparationError(item, "resolve worktree base from HEAD", err)
		}
	}
	if base.ExitCode != 0 {
		// HEAD has no resolvable commit yet.
		return PreparedTaskWorkspace{Path: item.RootPath}, nil
	}
	resolvedTarget := baseRef
	if resolvedTarget == "HEAD" {
		branchName, err := runner.Run(ctx, Command{
			Executable: "git", Args: append(gitArgs, "symbolic-ref", "--short", "HEAD"),
			Timeout: 20 * time.Second,
		}, nil)
		if err != nil {
			return PreparedTaskWorkspace{}, worktreePreparationError(item, "resolve worktree target branch", err)
		}
		if branchName.ExitCode == 0 {
			resolvedTarget = strings.TrimSpace(branchName.Stdout)
		} else {
			resolvedTarget = ""
		}
	}
	worktree := worktreePath(item, taskID, worktreeDir)
	if item.Locality == "remote" || item.Transport == "ssh" || item.Transport == "wsl" {
		parent := path.Dir(worktree)
		if IsWindowsWorkspace(item) {
			parent = windowsRemotePathDir(worktree)
		}
		if err := EnsureRemoteDirectory(ctx, runner, parent); err != nil {
			return PreparedTaskWorkspace{}, worktreePreparationError(item, "create remote worktree parent", err)
		}
	} else if err := os.MkdirAll(filepath.Dir(worktree), 0o700); err != nil {
		return PreparedTaskWorkspace{}, fmt.Errorf("create worktree parent: %w", err)
	}
	branchExists, err := runner.Run(ctx, Command{
		Executable: "git", Args: append(gitArgs, "show-ref", "--verify", "--quiet", "refs/heads/"+taskBranch),
		Timeout: 20 * time.Second,
	}, nil)
	if err != nil {
		return PreparedTaskWorkspace{}, worktreePreparationError(item, "check task branch", err)
	}
	args := append(gitArgs, "worktree", "add")
	if branchExists.ExitCode == 0 {
		args = append(args, worktree, taskBranch)
	} else {
		args = append(args, "-b", taskBranch, worktree, baseRef)
	}
	created, err := runner.Run(ctx, Command{Executable: "git", Args: args, Timeout: 2 * time.Minute}, nil)
	if err != nil {
		return PreparedTaskWorkspace{}, worktreePreparationError(item, "create task worktree", err)
	}
	if created.ExitCode != 0 {
		return PreparedTaskWorkspace{}, fmt.Errorf("create task worktree: %s", safeDisplayText(item, remoteCommandDetail(created)))
	}
	return PreparedTaskWorkspace{
		Path: worktree, BaseCommit: strings.TrimSpace(base.Stdout), Branch: taskBranch,
		TargetBranch: resolvedTarget,
	}, nil
}

func worktreePreparationError(item domain.Workspace, operation string, err error) error {
	switch {
	case errors.Is(err, context.Canceled):
		return fmt.Errorf("%s: %w", operation, context.Canceled)
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Errorf("%s: %w", operation, context.DeadlineExceeded)
	default:
		return fmt.Errorf("%s: %s", operation, safeDisplayText(item, err.Error()))
	}
}

func worktreePath(item domain.Workspace, taskID, worktreeDir string) string {
	if strings.TrimSpace(worktreeDir) != "" {
		base := strings.ReplaceAll(strings.TrimSpace(worktreeDir), "\\", "/")
		return path.Join(base, taskID)
	}
	return worktreePathFromRoot(DefaultWorktreeDir(item), taskID, item)
}

// DefaultWorktreeDir returns the stable task-worktree root beside the primary
// repository, using the path rules of the workspace host.
func DefaultWorktreeDir(item domain.Workspace) string {
	if IsWindowsWorkspace(item) {
		return windowsRemotePathJoin(windowsRemotePathDir(item.RootPath), ".aha2-worktrees")
	}
	if item.Locality == "remote" || item.Transport == "ssh" || item.Transport == "wsl" || runtime.GOOS != "windows" {
		return path.Join(path.Dir(strings.ReplaceAll(item.RootPath, "\\", "/")), ".aha2-worktrees")
	}
	return filepath.Join(filepath.Dir(item.RootPath), ".aha2-worktrees")
}

func worktreePathFromRoot(root, taskID string, item domain.Workspace) string {
	if IsWindowsWorkspace(item) {
		return windowsRemotePathJoin(root, taskID)
	}
	if item.Locality == "remote" || item.Transport == "ssh" || item.Transport == "wsl" || runtime.GOOS != "windows" {
		return path.Join(strings.ReplaceAll(root, "\\", "/"), taskID)
	}
	return filepath.Join(root, taskID)
}
