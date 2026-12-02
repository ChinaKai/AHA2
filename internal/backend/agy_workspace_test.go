package backend

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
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
	if _, err := prepareAgyWorkspaceCheck(ctx, request, false); err == nil {
		t.Fatal("main checkout accepted for write mode")
	}

	worktree := filepath.Join(t.TempDir(), "task")
	if runtime.GOOS == "windows" {
		git(root, "worktree", "add", "-q", "--detach", worktree)
		request.WorkDir = worktree
		for _, readOnly := range []bool{true, false} {
			if _, err := prepareAgyWorkspaceCheck(ctx, request, readOnly); err != nil {
				t.Fatalf("worktree outside the Windows Workspace root rejected, read-only=%v: %v", readOnly, err)
			}
		}
		worktree = filepath.Join(root, "task")
	}
	git(root, "worktree", "add", "-q", "--detach", worktree)
	request.WorkDir = worktree
	if _, err := prepareAgyWorkspaceCheck(ctx, request, false); err != nil {
		t.Fatalf("linked worktree rejected for write mode: %v", err)
	}
	fingerprint := func() string {
		t.Helper()
		check, err := prepareAgyWorkspaceCheck(ctx, request, true)
		if err != nil {
			t.Fatal(err)
		}
		return check.fingerprint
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

	runner := &agyWorkspaceRecordingRunner{}
	request.Runner = runner
	read, err := prepareAgyWorkspaceCheck(ctx, request, true)
	if err != nil {
		t.Fatal(err)
	}
	if runner.gitChecks != 1 {
		t.Fatal("the initial fingerprint did not invoke Git exactly once")
	}
	writable, err := prepareAgyWorkspaceCheck(ctx, request, false)
	if err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(worktree, ".git")
	data, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	runner.gitChecks = 0
	// Keep the destination valid while changing the exact marker contents.
	write(worktree, ".git", string(bytes.TrimRight(data, "\r\n")))
	for _, snapshot := range []agyWorkspaceSnapshot{read, writable} {
		if err := snapshot.verify(ctx, request); err == nil || !strings.Contains(err.Error(), "Git metadata changed") {
			t.Fatalf("changed .git marker was accepted: %v", err)
		}
	}
	write(worktree, ".git", "invalid marker\n")
	if _, err := prepareAgyWorkspaceCheck(ctx, request, true); err == nil {
		t.Fatal("read-only Turn accepted an invalid .git marker")
	}
	if runner.gitChecks != 0 {
		t.Fatal("the workspace check invoked Git after .git changed")
	}
}

type agyWorkspaceRecordingRunner struct {
	workspace.LocalRunner
	gitChecks int
}

func (r *agyWorkspaceRecordingRunner) Run(ctx context.Context, command workspace.Command, onLine workspace.LineHandler) (workspace.Result, error) {
	if command.Env["AHA2_AGY_CHECK"] == "read" ||
		(command.Executable == "bash" && len(command.Args) == 4 &&
			command.Args[2] == "aha2-agy-workspace" && command.Args[3] == "read") {
		r.gitChecks++
	}
	return r.LocalRunner.Run(ctx, command, onLine)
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
			got, err := checkAgyWorkspaceRoot(t.Context(), workspace.LocalRunner{}, tc.workDir)
			if got != tc.want || (err != nil) != (tc.want == "") {
				t.Fatalf("resolved root = %q, err = %v, want %q", got, err, tc.want)
			}
		})
	}
}
