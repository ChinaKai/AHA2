package backend

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/ChinaKai/AHA2/internal/workspace"
)

func TestAgyWorkspaceChecks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("agy workspace checks use Bash")
	}
	for _, executable := range []string{"bash", "git"} {
		if _, err := exec.LookPath(executable); err != nil {
			t.Skipf("%s is unavailable", executable)
		}
	}
	ctx := context.Background()
	root := t.TempDir()
	git := func(path string, args ...string) {
		t.Helper()
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = path
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %s: %v: %s", args[0], err, out)
		}
	}
	write := func(directory, path, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(directory, path), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	git(root, "init", "-q")
	write(root, "tracked file", "HEAD")
	git(root, "add", "tracked file")
	git(root, "-c", "user.name=Agy Test", "-c", "user.email=agy-test@example.invalid", "commit", "-qm", "fixture")
	request := Request{Runner: workspace.LocalRunner{}, WorkDir: root}
	if _, err := checkAgyWorkspace(ctx, request, "write"); err == nil {
		t.Fatal("main checkout accepted for write mode")
	}

	worktree := filepath.Join(t.TempDir(), "task")
	git(root, "worktree", "add", "-q", "--detach", worktree)
	request.WorkDir = worktree
	if _, err := checkAgyWorkspace(ctx, request, "write"); err != nil {
		t.Fatalf("linked worktree rejected for write mode: %v", err)
	}
	fingerprint := func() string {
		t.Helper()
		value, err := checkAgyWorkspace(ctx, request, "read")
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	write(worktree, "tracked file", "before")
	write(worktree, "untracked file", "before")
	original := fingerprint()
	if fingerprint() != original {
		t.Fatal("repeated checks differ on an unchanged worktree")
	}
	write(worktree, "tracked file", "after")
	trackedChanged := fingerprint()
	if trackedChanged == original {
		t.Fatal("tracked content change with the same status was missed")
	}
	write(worktree, "untracked file", "after")
	if fingerprint() == trackedChanged {
		t.Fatal("untracked content change with the same status was missed")
	}
}
