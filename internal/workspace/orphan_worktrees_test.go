package workspace

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func TestOrphanWorktreesInspectAndPrune(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("Git is unavailable")
	}
	parent := t.TempDir()
	repo := filepath.Join(parent, "primary")
	git := func(dir string, args ...string) {
		t.Helper()
		output, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, output)
		}
	}
	git(parent, "init", "-b", "main", repo)
	git(repo, "config", "user.name", "AHA2 Test")
	git(repo, "config", "user.email", "aha2-test@example.test")
	if err := os.WriteFile(filepath.Join(repo, ".gitignore"), []byte("ignored\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git(repo, "add", ".gitignore")
	git(repo, "commit", "-m", "base")
	paths := map[string]string{}
	for _, name := range []string{"clean", "dirty", "ignored", "assumed", "skipped", "unmerged", "active", "failed", "locked", "foreign", "completed", "detached"} {
		rel := "aha/task_" + name
		if name == "foreign" || name == "completed" {
			rel = name
		}
		path := filepath.Join(parent, ".aha2-worktrees", "task_"+name)
		if name == "foreign" || name == "completed" {
			path = filepath.Join(parent, name+" with space")
		}
		git(repo, "worktree", "add", "-b", rel, path)
		paths[name] = path
	}
	if err := os.WriteFile(filepath.Join(paths["dirty"], ".gitignore"), []byte("different\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(paths["ignored"], "ignored"), []byte("local\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git(paths["assumed"], "update-index", "--assume-unchanged", ".gitignore")
	git(paths["skipped"], "update-index", "--skip-worktree", ".gitignore")
	for _, name := range []string{"assumed", "skipped"} {
		if err := os.WriteFile(filepath.Join(paths[name], ".gitignore"), []byte("hidden change\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	git(paths["unmerged"], "commit", "--allow-empty", "-m", "unmerged")
	git(repo, "worktree", "lock", paths["locked"])
	git(paths["detached"], "switch", "--detach", "HEAD")
	tasks := []domain.Task{
		{ID: "task_active", Status: domain.TaskActive, TaskBranch: "aha/task_active"},
		{ID: "task_failed", Status: domain.TaskFailed, TaskWorkspacePath: paths["failed"]},
		{ID: "task_completed", Isolation: "worktree", Status: domain.TaskCompleted, TaskWorkspacePath: paths["completed"]},
		{ID: "task_inplace", Isolation: "inplace", Status: domain.TaskCompleted, TaskWorkspacePath: paths["foreign"]},
	}
	items, err := OrphanWorktrees(t.Context(), repo, tasks, false)
	if err != nil {
		t.Fatal(err)
	}
	byPath := map[string]OrphanWorktree{}
	for _, item := range items {
		byPath[orphanPath(item.Path)] = item
		if item.Removed {
			t.Fatalf("inspect removed a worktree: %+v", item)
		}
		if _, err := os.Stat(item.Path); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"active", "failed", "foreign"} {
		if _, ok := byPath[orphanPath(paths[name])]; ok {
			t.Fatalf("%s unexpectedly listed: %+v", name, byPath)
		}
	}
	for name, reason := range map[string]string{"clean": "", "completed": "", "dirty": "dirty", "ignored": "dirty", "unmerged": "HEAD is not merged", "locked": "locked", "detached": "detached HEAD"} {
		item, ok := byPath[orphanPath(paths[name])]
		dirty := name == "dirty" || name == "ignored"
		if !ok || (item.Branch == "") != (name == "detached") || item.Dirty == nil || *item.Dirty != dirty || !strings.HasPrefix(item.Reason, reason) || (reason == "" && item.Reason != "") {
			t.Fatalf("%s: got %+v, want dirty=%t and reason %q", name, item, dirty, reason)
		}
	}
	for _, name := range []string{"assumed", "skipped"} {
		if item := byPath[orphanPath(paths[name])]; item.Dirty != nil || item.Reason != "index flags may hide changes" {
			t.Fatalf("%s: potentially dirty checkout marked clean: %+v", name, item)
		}
	}
	items, err = OrphanWorktrees(t.Context(), repo, tasks, true)
	if err != nil {
		t.Fatal(err)
	}
	removed := 0
	for _, item := range items {
		if item.Removed {
			removed++
		}
	}
	if removed != 2 {
		t.Fatalf("pruned %+v", items)
	}
	for name, path := range paths {
		_, err := os.Stat(path)
		if name == "clean" || name == "completed" {
			if !os.IsNotExist(err) {
				t.Fatalf("checkout %s still exists: %v", path, err)
			}
		} else if err != nil {
			t.Fatalf("checkout %s was removed: %v", path, err)
		}
	}
	git(repo, "show-ref", "--verify", "refs/heads/aha/task_clean")
	git(repo, "show-ref", "--verify", "refs/heads/completed")
}
