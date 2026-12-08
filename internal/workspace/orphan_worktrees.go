package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/ChinaKai/AHA2/internal/domain"
)

type OrphanWorktree struct {
	Path    string `json:"path"`
	Branch  string `json:"branch"`
	Dirty   *bool  `json:"dirty"`
	Removed bool   `json:"removed"`
	Reason  string `json:"reason,omitempty"`
}

type registeredWorktree struct {
	path, branch string
	locked, bare bool
}

func parseRegisteredWorktrees(raw string) []registeredWorktree {
	var trees []registeredWorktree
	var tree registeredWorktree
	for _, field := range strings.Split(raw, "\x00") {
		key, value, _ := strings.Cut(field, " ")
		switch key {
		case "worktree":
			tree.path = value
		case "branch":
			tree.branch = strings.TrimPrefix(value, "refs/heads/")
		case "locked":
			tree.locked = true
		case "bare":
			tree.bare = true
		case "":
			if tree.path != "" {
				trees = append(trees, tree)
				tree = registeredWorktree{}
			}
		}
	}
	return trees
}

// OrphanWorktrees inspects registered AHA worktrees in one local repository.
// The caller must hold the control-plane instance lock while pruning so the
// task snapshot stays valid. Git removes only the checkout, keeping its branch.
func OrphanWorktrees(ctx context.Context, repo string, tasks []domain.Task, prune bool) ([]OrphanWorktree, error) {
	raw, err := orphanWorktreeGit(ctx, repo, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return nil, err
	}
	trees := parseRegisteredWorktrees(raw)
	if len(trees) == 0 || trees[0].bare || !sameOrphanPath(repo, trees[0].path) {
		return nil, fmt.Errorf("--repo must be the primary Git checkout")
	}
	var currentDir string
	if prune {
		currentDir, err = os.Getwd()
		if err != nil {
			return nil, err
		}
	}
	primary := trees[0]
	common, err := worktreeCommonDir(ctx, primary.path)
	if err != nil {
		return nil, err
	}
	taskPaths, taskBranches := orphanWorktreeTaskIndex(tasks)
	orphans := make([]OrphanWorktree, 0)
	for _, tree := range trees[1:] {
		pathProtected, pathKnown := taskPaths[orphanPath(tree.path)]
		branchProtected, branchKnown := taskBranches[tree.branch]
		if pathProtected || branchProtected {
			continue
		}
		taskID, ahaBranch := strings.CutPrefix(tree.branch, "aha/")
		managedBranch := ahaBranch && isManagedTaskWorktreeName(taskID)
		managedPath := filepath.Base(filepath.Dir(tree.path)) == ".aha2-worktrees" && isManagedTaskWorktreeName(filepath.Base(tree.path))
		if !pathKnown && !branchKnown && !managedBranch && !managedPath {
			continue
		}
		item := inspectOrphanWorktree(ctx, tree, primary, common)
		if prune && item.Reason == "" {
			if containsOrphanPath(tree.path, currentDir) {
				item.Reason = "current working directory"
			} else if _, err := orphanWorktreeGit(ctx, primary.path, "worktree", "remove", "--", tree.path); err != nil {
				item.Reason = err.Error()
			} else {
				item.Removed = true
			}
		}
		orphans = append(orphans, item)
	}
	return orphans, ctx.Err()
}

func orphanWorktreeTaskIndex(tasks []domain.Task) (paths, branches map[string]bool) {
	paths, branches = map[string]bool{}, map[string]bool{}
	for _, task := range tasks {
		protected := task.Status != domain.TaskCompleted && task.Status != domain.TaskCancelled
		worktree := task.Isolation == "worktree" ||
			(task.Isolation == "" && (task.WorktreeDir != "" || task.TaskBranch != ""))
		if task.TaskWorkspacePath != "" && (protected || worktree) {
			key := orphanPath(task.TaskWorkspacePath)
			paths[key] = paths[key] || protected
		}
		if !worktree {
			continue
		}
		if task.WorktreeDir != "" {
			key := orphanPath(filepath.Join(task.WorktreeDir, task.ID))
			paths[key] = paths[key] || protected
		}
		if task.TaskBranch != "" {
			branches[task.TaskBranch] = branches[task.TaskBranch] || protected
		}
		if task.ID != "" {
			key := "aha/" + task.ID
			branches[key] = branches[key] || protected
		}
	}
	return paths, branches
}

func isManagedTaskWorktreeName(name string) bool {
	if suffix, ok := strings.CutPrefix(name, "task_"); ok {
		return suffix != ""
	}
	suffix, ok := strings.CutPrefix(name, "task-")
	return ok && suffix != "" && strings.Trim(suffix, "0123456789") == ""
}

func orphanPath(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	if absolute, err := filepath.Abs(path); err == nil {
		path = absolute
	}
	if runtime.GOOS == "windows" {
		path = strings.ToLower(path)
	}
	return filepath.Clean(path)
}

func sameOrphanPath(left, right string) bool {
	return orphanPath(left) == orphanPath(right)
}

func containsOrphanPath(parent, child string) bool {
	rel, err := filepath.Rel(orphanPath(parent), orphanPath(child))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func worktreeCommonDir(ctx context.Context, dir string) (string, error) {
	result, err := orphanWorktreeGit(ctx, dir, "rev-parse", "--path-format=absolute", "--git-common-dir")
	return strings.TrimSuffix(result, "\n"), err
}

func inspectOrphanWorktree(ctx context.Context, tree, primary registeredWorktree, common string) OrphanWorktree {
	item := OrphanWorktree{Path: tree.path, Branch: tree.branch}
	root, err := orphanWorktreeGit(ctx, tree.path, "rev-parse", "--show-toplevel")
	if err != nil || !sameOrphanPath(tree.path, strings.TrimSuffix(root, "\n")) {
		item.Reason = "worktree path is missing or invalid"
		return item
	}
	treeCommon, err := worktreeCommonDir(ctx, tree.path)
	if err != nil || !sameOrphanPath(treeCommon, common) {
		item.Reason = "worktree does not belong to the primary checkout"
		return item
	}
	status, err := orphanWorktreeGit(ctx, tree.path, "status", "--porcelain=v1", "-z", "--untracked-files=all", "--ignored=matching", "--ignore-submodules=none")
	if err != nil {
		item.Reason = err.Error()
		return item
	}
	dirty := status != ""
	item.Dirty = &dirty
	if dirty {
		item.Reason = "dirty (including untracked or ignored files)"
		return item
	}
	// Git status and worktree remove both skip files marked assume-unchanged
	// or skip-worktree. Refuse to remove a checkout where changes may be hidden.
	index, err := orphanWorktreeGit(ctx, tree.path, "ls-files", "-v", "-z")
	if err != nil {
		item.Dirty = nil
		item.Reason = err.Error()
		return item
	}
	for entry := range strings.SplitSeq(index, "\x00") {
		if entry != "" && (entry[0] == 'S' || (entry[0] >= 'a' && entry[0] <= 'z')) {
			item.Dirty = nil
			item.Reason = "index flags may hide changes"
			return item
		}
	}
	switch {
	case tree.locked:
		item.Reason = "locked"
	case tree.branch == "":
		item.Reason = "detached HEAD"
	case primary.branch == "":
		item.Reason = "primary checkout has detached HEAD"
	default:
		ref, err := orphanWorktreeGit(ctx, tree.path, "symbolic-ref", "HEAD")
		if err != nil || strings.TrimSuffix(ref, "\n") != "refs/heads/"+tree.branch {
			item.Reason = "worktree branch changed during inspection"
			return item
		}
		_, err = orphanWorktreeGit(ctx, primary.path, "merge-base", "--is-ancestor", "refs/heads/"+tree.branch, "refs/heads/"+primary.branch)
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
			item.Reason = "HEAD is not merged into " + primary.branch
		} else if err != nil {
			item.Reason = err.Error()
		}
	}
	return item
}

func orphanWorktreeGit(ctx context.Context, dir string, args ...string) (string, error) {
	gitArgs := append([]string{"--no-optional-locks", "-C", dir}, GitSafetyArgs(runtime.GOOS == "windows")...)
	cmd := exec.CommandContext(ctx, "git", append(gitArgs, args...)...)
	output, err := cmd.Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && len(exitErr.Stderr) != 0 {
			return "", fmt.Errorf("git %s in %q: %w: %s", args[0], dir, err, strings.TrimSpace(string(exitErr.Stderr)))
		}
		return "", fmt.Errorf("git %s in %q: %w", args[0], dir, err)
	}
	return string(output), nil
}
