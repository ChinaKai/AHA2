package app

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/workspace"
)

type workspacePreparerFunc func(context.Context, domain.Workspace, string, string, string, string, string) (PreparedWorkspace, error)

func (prepare workspacePreparerFunc) Prepare(ctx context.Context, item domain.Workspace, taskID, target, branch, isolation, worktreeDir string) (PreparedWorkspace, error) {
	return prepare(ctx, item, taskID, target, branch, isolation, worktreeDir)
}

func TestSSHPasswordWorktreeAndWorkspaceEntrypoints(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the test SSH host executes commands through the local POSIX shell")
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("Git is unavailable")
	}
	fixture, project, item, root := petGitFixture(t)
	var counts viewerSSHCounts
	sshRunner := countedViewerSSHFixture(t, &counts)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv(workspace.ClaudeCodeOAuthTokenEnv, "")
	if err := os.Mkdir(filepath.Join(home, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	knownHosts, err := os.ReadFile(sshRunner.KnownHostsPaths[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".ssh", "known_hosts"), knownHosts, 0o600); err != nil {
		t.Fatal(err)
	}
	item.ID = "workspace-password-only"
	item.Locality, item.Transport, item.Platform = "remote", "ssh", sshRunner.Platform
	item.SSHHost, item.SSHPort, item.SSHUser, item.SSHAuth = sshRunner.Host, sshRunner.Port, sshRunner.User, sshRunner.Auth
	item.SSHCredentialRef = "workspace/" + item.ID + "/ssh/credential"
	item.SSHPasswordConfigured = true
	if err := fixture.database.CreateWorkspace(fixture.ctx, item); err != nil {
		t.Fatal(err)
	}
	if err := fixture.service.secrets.PutMany(map[string]string{item.SSHCredentialRef: sshRunner.Password}); err != nil {
		t.Fatal(err)
	}
	t.Run("viewer", func(t *testing.T) {
		if _, err := exec.LookPath("python3"); err != nil {
			t.Skip("POSIX viewer requires python3")
		}
		var version string
		for _, summary := range []bool{false, true} {
			val, err := fixture.service.ReadWorkspaceViewerTarget(fixture.ctx, "", item.ID, WorkspaceViewerRequest{View: "state", Summary: summary})
			if err != nil {
				t.Fatal(err)
			}
			state := val.(viewerState)
			if !state.IsGit || state.Version == "" || summary && state.Version != version {
				t.Fatal("state and summary disagree")
			}
			version = state.Version
			counts.checkOperation(t, fmt.Sprintf("viewer summary=%t", summary))
		}
	})

	var passwordReceived string
	fixture.service.SetWorkspacePreparer(workspacePreparerFunc(func(ctx context.Context, ws domain.Workspace, id, target, branch, isolation, dir string) (PreparedWorkspace, error) {
		passwordReceived = ws.SSHPassword
		prepared, err := workspace.PrepareTaskWorkspace(ctx, ws, id, target, branch, isolation, dir)
		if err == nil {
			counts.checkOperation(t, "prepare")
		}
		return PreparedWorkspace(prepared), err
	}))
	input := CreateTaskInput{
		ProjectID: project.ID, WorkspaceID: item.ID, Title: "Password-only SSH", Request: "Change a file",
		ModelID: fixture.model.ID, Isolation: "worktree", TargetBranch: "main", WorktreeDir: realTempDir(t),
	}
	for _, mode := range []string{"immediate", "manual"} {
		t.Run(mode, func(t *testing.T) {
			passwordReceived = ""
			taskInput := input
			taskInput.StartMode = mode
			if mode == "manual" {
				taskInput.TargetBranch = "missing-target"
			}
			task, err := fixture.service.CreateTask(fixture.ctx, taskInput)
			if err != nil {
				t.Fatal(err)
			}
			if mode == "manual" {
				if task.Status != domain.TaskDraft || passwordReceived != "" {
					t.Fatal("manual creation should defer workspace preparation")
				}
				task, err = fixture.service.StartTask(fixture.ctx, task.ID)
				if err != nil {
					t.Fatal(err)
				}
			}
			if passwordReceived != sshRunner.Password {
				t.Fatal("workspace preparer did not receive the stored SSH password")
			}
			if task.Status != domain.TaskActive || task.TaskWorkspacePath == "" || task.TaskWorkspacePath == root || task.TaskBranch == "" || task.BaseCommit == "" || task.TargetBranch != "main" {
				t.Fatal("task did not activate with a separate Git worktree")
			}

			content := []byte("inbox attachment")
			attachment, err := fixture.database.CreateAttachment(fixture.ctx, task.ID, "inbox.txt", "text/plain", content, fixture.createdAt)
			if err != nil {
				t.Fatal(err)
			}
			other, err := fixture.database.CreateAttachment(fixture.ctx, task.ID, "second.txt", "text/plain", []byte("second"), fixture.createdAt)
			if err != nil {
				t.Fatal(err)
			}
			paths, _ := fixture.service.materializeLiveInboxAttachments(fixture.ctx, task, []domain.AgentInboxItem{
				{Payload: map[string]any{"attachments": []domain.Attachment{attachment, other}}},
			})
			counts.checkOperation(t, "live inbox attachments")
			if paths[other.ID] == "" {
				t.Fatal("second attachment missing")
			}
			materialized, err := os.ReadFile(filepath.Join(task.TaskWorkspacePath, filepath.FromSlash(paths[attachment.ID])))
			if err != nil || string(materialized) != string(content) {
				t.Fatalf("live Inbox attachment missing from the SSH worktree: %v", err)
			}
			// Remove the generated attachment so its path cannot make the worktree dirty.
			if err := os.RemoveAll(filepath.Join(task.TaskWorkspacePath, ".aha2-context")); err != nil {
				t.Fatal(err)
			}
			completeTaskForTest(t, fixture, task)
			finalized, err := fixture.service.PetFinalizeTaskWorktree(fixture.ctx, task.ID)
			if err != nil || !finalized.WorktreeRemoved || !finalized.BranchDeleted {
				t.Fatalf("password-authenticated worktree finalization = %+v, %v", finalized, err)
			}
			counts.checkOperation(t, "finalize unchanged worktree")
		})
	}

	t.Run("Claude native auth", func(t *testing.T) {
		bin := filepath.Join(home, ".local", "bin")
		if err := os.MkdirAll(bin, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\nprintf '%s\\n' '{\"loggedIn\":true}'\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		if available, detail := fixture.service.WorkspaceClaudeNativeAuth(fixture.ctx, item.ID); !available {
			t.Fatalf("password-authenticated Claude native probe failed: %s", detail)
		}
	})

	t.Run("authentication failure blocks the task", func(t *testing.T) {
		const wrongPassword = "wrong fixture SSH password"
		if err := fixture.service.secrets.PutMany(map[string]string{item.SSHCredentialRef: wrongPassword}); err != nil {
			t.Fatal(err)
		}
		task, err := fixture.service.CreateTask(fixture.ctx, input)
		assertBlockedWorktreePreparation(t, fixture, task, err, wrongPassword, "unable to authenticate")
	})

	t.Run("request cancellation records a redacted failure", func(t *testing.T) {
		if err := fixture.service.secrets.PutMany(map[string]string{item.SSHCredentialRef: sshRunner.Password}); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(fixture.ctx)
		defer cancel()
		fixture.service.SetWorkspacePreparer(workspacePreparerFunc(func(_ context.Context, ws domain.Workspace, _, _, _, _, _ string) (PreparedWorkspace, error) {
			cancel()
			return PreparedWorkspace{}, fmt.Errorf("SSH probe stopped: %s: %w", ws.SSHPassword, context.Canceled)
		}))
		task, err := fixture.service.CreateTask(ctx, input)
		assertBlockedWorktreePreparation(t, fixture, task, err, sshRunner.Password, "SSH probe stopped")
	})
}

func assertBlockedWorktreePreparation(t *testing.T, fixture *petTaskFixture, task domain.Task, prepareErr error, password, reason string) {
	t.Helper()
	if task.Status != domain.TaskBlocked || prepareErr == nil {
		t.Fatalf("workspace preparation returned status %s with error present=%v", task.Status, prepareErr != nil)
	}
	if strings.Contains(prepareErr.Error(), password) || !strings.Contains(prepareErr.Error(), reason) {
		t.Fatal("workspace preparation error leaks the password or lacks the failure reason")
	}
	stored, err := fixture.database.Task(fixture.ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Status != domain.TaskBlocked || stored.TaskWorkspacePath != "" || stored.BaseCommit != "" {
		t.Fatalf("invalid persisted workspace after preparation failure: %+v", stored)
	}
	events, err := fixture.database.EventsAfter(fixture.ctx, "task", task.ID, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range events {
		if event.Type != "task_workspace_failed" {
			continue
		}
		detail, ok := event.Data["error"].(string)
		if !ok || strings.Contains(detail, password) || !strings.Contains(detail, reason) {
			t.Fatal("workspace failure event leaks the password or lacks the failure reason")
		}
		return
	}
	t.Fatal("task_workspace_failed event was not recorded")
}
