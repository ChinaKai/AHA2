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
	shell := "bash"
	if runtime.GOOS == "windows" {
		shell = "powershell.exe"
	}
	for _, executable := range []string{shell, "git"} {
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
	request := Request{Runner: workspace.LocalRunner{}, WorkDir: root, AgyWorkspaceRoot: root}
	if _, err := checkAgyWorkspace(ctx, request, "write"); err == nil {
		t.Fatal("main checkout accepted for write mode")
	}

	worktree := filepath.Join(t.TempDir(), "task")
	if runtime.GOOS == "windows" {
		git(root, "worktree", "add", "-q", "--detach", worktree)
		request.WorkDir = worktree
		for _, mode := range []string{"read", "write"} {
			if _, err := checkAgyWorkspace(ctx, request, mode); err != nil {
				t.Fatalf("worktree outside the Windows Workspace root rejected in %s mode: %v", mode, err)
			}
		}
		scope := agyWriteScope{runner: request.Runner, root: root, workDir: worktree}
		for _, target := range []string{"tracked file", filepath.Join(worktree, "tracked file")} {
			if scope.allows(ctx, target) {
				t.Fatalf("write outside the Windows Workspace root allowed: %q", target)
			}
		}
		if !scope.allows(ctx, filepath.Join(root, "tracked file")) {
			t.Fatal("root-contained absolute write from an external worktree was rejected")
		}
		worktree = filepath.Join(root, "task")
	}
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
	beforeStage := fingerprint()
	git(worktree, "add", "tracked file")
	staged := fingerprint()
	if staged == beforeStage {
		t.Fatal("staged changes were missed")
	}
	git(worktree, "-c", "user.name=Agy Test", "-c", "user.email=agy-test@example.invalid", "commit", "-qm", "advance HEAD")
	if fingerprint() == staged {
		t.Fatal("HEAD change was missed")
	}
	if runtime.GOOS == "windows" {
		scope := agyWriteScope{runner: request.Runner, root: root, workDir: worktree}
		if !scope.allows(ctx, "tracked file") || !scope.allows(ctx, `nested\new file`) {
			t.Fatal("ordinary writes within the Windows worktree were rejected")
		}
		hardlink := filepath.Join(worktree, "hardlink")
		if err := os.Link(filepath.Join(worktree, "tracked file"), hardlink); err != nil {
			t.Fatal(err)
		}
		for _, target := range []string{hardlink, `..\outside`, `.git`, `tracked file:stream`, `NUL.txt`, filepath.Join(t.TempDir(), "outside")} {
			if scope.allows(ctx, target) {
				t.Fatalf("unsafe Windows write was allowed: %q", target)
			}
		}
	}
}

func TestAgyInplaceWorkspaceRoot(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("agy workspace checks use Bash")
	}
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash is unavailable")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(root, "alias")
	if err := os.Symlink(root, alias); err != nil {
		t.Fatal(err)
	}
	metadata := filepath.Join(root, ".git")
	if err := os.Mkdir(metadata, 0700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, workDir, want string }{
		{"plain workspace", root, root},
		{"trailing slash", root + "/", root},
		{"empty", "", ""},
		{"relative", ".", ""},
		{"symlink", alias, ""},
		{"missing", filepath.Join(root, "missing"), ""},
		{"parent traversal", alias + "/..", ""},
		{"git metadata", metadata, ""},
		{"filesystem root", "/", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := Request{Runner: workspace.LocalRunner{}, WorkDir: tc.workDir}
			got, err := checkAgyWorkspace(context.Background(), request, "root")
			if got != tc.want || (err != nil) != (tc.want == "") {
				t.Fatalf("resolved root = %q, err = %v, want %q", got, err, tc.want)
			}
		})
	}
}
