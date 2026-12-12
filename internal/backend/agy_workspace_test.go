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

// Inplace write Turns run in the Workspace root itself. A Git root records its
// checkout metadata plus a digest of the Git config and hooks; a root without
// any .git entry is a folder Workspace with no Git metadata to record.
func TestAgyInplaceWriteWorkspaceCheck(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("agy workspace checks use Bash here; Windows has its own fixture")
	}
	for _, executable := range []string{"bash", "git"} {
		if _, err := exec.LookPath(executable); err != nil {
			t.Skipf("%s is unavailable", executable)
		}
	}
	ctx := t.Context()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) {
		t.Helper()
		if out, err := exec.CommandContext(ctx, "git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	main := filepath.Join(dir, "main")
	git("init", "-q", main)
	git("-C", main, "-c", "user.name=Agy Test", "-c", "user.email=agy-test@example.invalid", "commit", "-qm", "fixture", "--allow-empty")
	linked := filepath.Join(dir, "linked")
	git("-C", main, "worktree", "add", "-q", "--detach", linked)
	folder := filepath.Join(dir, "folder")
	if err := os.Mkdir(folder, 0700); err != nil {
		t.Fatal(err)
	}
	request := func(root string) Request {
		return Request{Runner: workspace.LocalRunner{}, WorkDir: root, AgyWorkspaceRoot: root, AgyInplace: true}
	}

	for _, root := range []string{main, linked} {
		check, err := prepareAgyWorkspaceCheck(ctx, request(root), false)
		if err != nil || check.folder || check.admin == "" || check.metadata.Directory != root {
			t.Fatalf("inplace Git root %s: check = %+v, err = %v", root, check, err)
		}
		if err := os.WriteFile(filepath.Join(root, "agy-output.txt"), []byte("ok"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := check.verify(ctx, request(root)); err != nil {
			t.Fatalf("an ordinary inplace write failed verification in %s: %v", root, err)
		}
	}

	hooks := filepath.Join(main, ".git", "hooks")
	if err := os.MkdirAll(hooks, 0700); err != nil {
		t.Fatal(err)
	}
	sample := filepath.Join(hooks, "pre-commit.sample")
	if err := os.WriteFile(sample, []byte("#!/bin/sh\n"), 0600); err != nil {
		t.Fatal(err)
	}
	// git init may have created the sample as executable already.
	if err := os.Chmod(sample, 0600); err != nil {
		t.Fatal(err)
	}
	for name, tamper := range map[string]func() error{
		"config": func() error {
			file, err := os.OpenFile(filepath.Join(main, ".git", "config"), os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				return err
			}
			defer file.Close()
			_, err = file.WriteString("[core]\n\thooksPath = /tmp/elsewhere\n")
			return err
		},
		"config.worktree": func() error {
			return os.WriteFile(filepath.Join(main, ".git", "config.worktree"), []byte("[core]\n\tfsmonitor = true\n"), 0600)
		},
		"hook made executable": func() error { return os.Chmod(sample, 0700) },
		"hook renamed":         func() error { return os.Rename(sample, filepath.Join(hooks, "pre-commit")) },
		"hook directory linked": func() error {
			if err := os.Rename(hooks, hooks+"-real"); err != nil {
				return err
			}
			return os.Symlink(hooks+"-real", hooks)
		},
	} {
		t.Run(name, func(t *testing.T) {
			// Each case starts from the clean checkout state above.
			check, err := prepareAgyWorkspaceCheck(ctx, request(main), false)
			if err != nil {
				t.Fatal(err)
			}
			restore := snapshotGitAdmin(t, filepath.Join(main, ".git"))
			defer restore()
			if err := tamper(); err != nil {
				t.Fatal(err)
			}
			if err := check.verify(ctx, request(main)); err == nil || !strings.Contains(err.Error(), "Git config or hooks were modified") {
				t.Fatalf("%s was not detected: %v", name, err)
			}
		})
	}

	check, err := prepareAgyWorkspaceCheck(ctx, request(folder), false)
	if err != nil || !check.folder || check.root != folder {
		t.Fatalf("folder Workspace: check = %+v, err = %v", check, err)
	}
	if err := check.verify(ctx, request(folder)); err != nil {
		t.Fatalf("folder Workspace failed verification: %v", err)
	}
	mismatched := request(folder)
	mismatched.WorkDir = main
	if _, err := prepareAgyWorkspaceCheck(ctx, mismatched, false); err == nil {
		t.Fatal("a folder inplace Turn accepted a working directory outside the root")
	}
	mismatched = request(main)
	mismatched.WorkDir = linked
	if _, err := prepareAgyWorkspaceCheck(ctx, mismatched, false); err == nil || !strings.Contains(err.Error(), "does not match the Workspace root") {
		t.Fatalf("a Git inplace Turn accepted a linked worktree as its working directory: %v", err)
	}
	// A dangling .git link marks a Git Workspace; it must not pass as a folder.
	broken := filepath.Join(dir, "broken")
	if err := os.Mkdir(broken, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "missing"), filepath.Join(broken, ".git")); err != nil {
		t.Fatal(err)
	}
	if _, err := prepareAgyWorkspaceCheck(ctx, request(broken), false); err == nil {
		t.Fatal("a dangling .git link was treated as a folder Workspace")
	}
}

// snapshotGitAdmin restores config, config.worktree and hooks after a tamper
// case so the next case starts from the same Git state.
func snapshotGitAdmin(t *testing.T, gitDir string) func() {
	t.Helper()
	config, err := os.ReadFile(filepath.Join(gitDir, "config"))
	if err != nil {
		t.Fatal(err)
	}
	return func() {
		hooks := filepath.Join(gitDir, "hooks")
		if info, err := os.Lstat(hooks); err == nil && info.Mode()&os.ModeSymlink != 0 {
			_ = os.Remove(hooks)
			_ = os.Rename(hooks+"-real", hooks)
		}
		_ = os.Remove(filepath.Join(gitDir, "config.worktree"))
		if _, err := os.Stat(filepath.Join(hooks, "pre-commit")); err == nil {
			_ = os.Rename(filepath.Join(hooks, "pre-commit"), filepath.Join(hooks, "pre-commit.sample"))
		}
		_ = os.Chmod(filepath.Join(hooks, "pre-commit.sample"), 0600)
		if err := os.WriteFile(filepath.Join(gitDir, "config"), config, 0600); err != nil {
			t.Error(err)
		}
	}
}
