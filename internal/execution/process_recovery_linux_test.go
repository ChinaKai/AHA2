package execution

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/backend"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/workspace"
)

func TestExecutorMarksBackendForTurnProcessRecovery(t *testing.T) {
	workDir := t.TempDir()
	binary := filepath.Join(workDir, "test-claude")
	if err := os.WriteFile(binary, []byte(`#!/bin/sh
printf '%s\n' '{"type":"system","subtype":"init","session_id":"test-session"}'
exec sleep 60
`), 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	started := make(chan struct{}, 1)
	done := make(chan error, 1)
	executor := Executor{Claude: backend.Claude{Binary: binary}}
	go func() {
		_, err := executor.Execute(ctx, app.ExecutionRequest{
			Task: domain.Task{ID: "test-recovery", TaskWorkspacePath: workDir},
			Turn: domain.Turn{AgentID: "main"}, Snapshot: domain.RuntimeConfigSnapshot{Backend: "claude"},
			Workspace: domain.Workspace{Transport: "native"},
		}, func(event app.ExecutionEvent) {
			if event.Type == "agent_session" {
				started <- struct{}{}
			}
		})
		done <- err
	}()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("backend did not start: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := workspace.StopPreviousTurnProcesses(ctx, workspace.LocalRunner{}, "test-recovery", "main", workDir); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("stopped backend returned success")
		}
	case <-time.After(time.Second):
		t.Fatal("backend was not stopped by the recovery probe")
	}
}
