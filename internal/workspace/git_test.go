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
	"testing"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func TestPrepareTaskWorkspaceSSHProbeErrors(t *testing.T) {
	t.Parallel()
	const password = "fixture  password with spaces"
	item := domain.Workspace{Transport: "ssh", RootPath: "/repos/project", SSHPassword: password}
	cases := []struct {
		name string
		ref  string
		fail string
		err  error
		want string
	}{
		{"root", "main", "--show-toplevel", fmt.Errorf("SSH authentication rejected %s", password), "check Git workspace root: SSH authentication rejected [已隐藏]"},
		{"target", "main", "main", fmt.Errorf("SSH connection lost for %s", password), "resolve worktree base: SSH connection lost for [已隐藏]"},
		{"fallback HEAD", "missing", "HEAD", fmt.Errorf("SSH connection lost for %s", password), "resolve worktree base from HEAD: SSH connection lost for [已隐藏]"},
		{"canceled HEAD", "HEAD", "HEAD", context.Canceled, "resolve worktree base: context canceled"},
		{"timed out HEAD", "HEAD", "HEAD", context.DeadlineExceeded, "resolve worktree base: context deadline exceeded"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runner := detectRunnerFunc(func(command Command) (Result, error) {
				ref := command.Args[len(command.Args)-1]
				switch ref {
				case tc.fail:
					return Result{}, tc.err
				case "--show-toplevel":
					return Result{Stdout: item.RootPath}, nil
				case "missing":
					return Result{ExitCode: 128}, nil
				default:
					t.Fatalf("unexpected command after a probe failure: %v", command.Args)
					return Result{}, nil
				}
			})
			prepared, err := prepareGitWorktree(t.Context(), item, runner, "task", tc.ref, "", "", "")
			if prepared != (PreparedTaskWorkspace{}) || err == nil {
				t.Fatal("probe failure should return an error with no workspace")
			}
			if strings.Contains(err.Error(), password) {
				t.Fatal("probe failure exposed the SSH password")
			}
			if err.Error() != tc.want {
				t.Fatalf("probe error = %q, want %q", err, tc.want)
			}
			if (tc.err == context.Canceled || tc.err == context.DeadlineExceeded) && !errors.Is(err, tc.err) {
				t.Fatal("probe error lost its context cause")
			}
		})
	}
}

func TestPrepareTaskWorkspaceGitFallback(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("Git is unavailable")
	}
	root := t.TempDir()
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(root))
	item := domain.Workspace{Transport: "native", Locality: "local", RootPath: root}
	check := func(item domain.Workspace, target string) {
		t.Helper()
		prepared, err := PrepareTaskWorkspace(t.Context(), item, "task", target, "", "worktree", t.TempDir())
		if err != nil || prepared != (PreparedTaskWorkspace{Path: item.RootPath}) {
			t.Fatalf("fallback = %+v, err = %v", prepared, err)
		}
	}
	check(item, "")
	if output, err := exec.Command("git", "init", root).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, output)
	}
	check(item, "HEAD")
	check(item, "nonexistent-branch")
	item.RootPath = filepath.Join(root, "subdirectory")
	if err := os.Mkdir(item.RootPath, 0o700); err != nil {
		t.Fatal(err)
	}
	check(item, "")
}

func TestWorktreePathUsesTaskLevelRoot(t *testing.T) {
	t.Parallel()
	item := domain.Workspace{RootPath: "/repos/project", Locality: "remote", Transport: "ssh"}
	if got := worktreePath(item, "task-002", "/custom/worktrees"); got != "/custom/worktrees/task-002" {
		t.Fatalf("custom worktree path = %q", got)
	}
	if got := worktreePath(item, "task-002", ""); got != "/repos/.aha2-worktrees/task-002" {
		t.Fatalf("default worktree path = %q", got)
	}
}

func TestWorktreePathDefaultsBesideLocalRepository(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		item := domain.Workspace{RootPath: `E:\repos\project`, Locality: "local", Transport: "native"}
		want := filepath.Join(`E:\repos`, ".aha2-worktrees", "task-002")
		if got := worktreePath(item, "task-002", ""); got != want {
			t.Fatalf("default local worktree path = %q, want %q", got, want)
		}
	}
}

func TestWindowsSSHWorktreePathsUseRemoteDriveAndUNCSemantics(t *testing.T) {
	t.Parallel()
	item := domain.Workspace{RootPath: `C:\repos\project`, Locality: "remote", Transport: "ssh", Platform: "windows/amd64"}
	if got := worktreePath(item, "task-002", ""); got != `C:\repos\.aha2-worktrees\task-002` {
		t.Fatalf("Windows SSH worktree path = %q", got)
	}
	item.RootPath = `\\server\share\project`
	if got := worktreePath(item, "task-002", ""); got != `\\server\share\.aha2-worktrees\task-002` {
		t.Fatalf("Windows SSH UNC worktree path = %q", got)
	}
}
