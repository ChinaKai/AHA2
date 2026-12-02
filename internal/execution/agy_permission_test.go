package execution

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/backend"
	"github.com/ChinaKai/AHA2/internal/domain"
)

// The probe records the selected mode and permission response. It never
// performs the requested operation.
const agyPermissionProbe = `#!/usr/bin/env bash
set -euo pipefail
read_call() {
  IFS= read -r message
  [[ $message == *"\"method\":\"$1\""* ]]
  [[ $message =~ \"id\":([0-9]+) ]]
  id=${BASH_REMATCH[1]}
}
respond() {
  printf '{"jsonrpc":"2.0","id":%s,"result":%s}\n' "$id" "$1"
}
read_call initialize
respond '{"protocolVersion":1}'
read_call session/new
respond '{"sessionId":"fixture","modes":{"availableModes":[{"id":"plan"},{"id":"default"}]}}'
read_call session/set_mode
printf '%s\n' "$message" > "$AHA2_TEST_AGY_PERMISSION_TRACE"
respond '{}'
read_call session/prompt
printf '%s\n' "$AHA2_TEST_AGY_PERMISSION_REQUEST"
IFS= read -r permission
printf '%s\n' "$permission" >> "$AHA2_TEST_AGY_PERMISSION_TRACE"
printf '%s\n' '{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"fixture","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"fixture complete"}}}}'
respond '{"stopReason":"end_turn"}'
`

func TestAgyExecuteWritePermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("agy requires a Unix workspace")
	}
	for _, executable := range []string{"bash", "git"} {
		if _, err := exec.LookPath(executable); err != nil {
			t.Skipf("agy permission fixture requires %s", executable)
		}
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(dir, "workspace")
	worktree := filepath.Join(dir, "worktree")
	alias := filepath.Join(dir, "alias")
	git := func(args ...string) {
		t.Helper()
		if output, err := exec.CommandContext(t.Context(), "git", args...).CombinedOutput(); err != nil {
			t.Fatalf("prepare Git fixture: %v\n%s", err, output)
		}
	}
	git("init", "-q", "--initial-branch=main", root)
	git("-C", root, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgSign=false", "commit", "-qm", "fixture", "--allow-empty")
	git("-C", root, "worktree", "add", "-q", "--detach", worktree)
	if err := os.Symlink(root, alias); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(dir, "agy-permission-probe")
	if err := os.WriteFile(binary, []byte(agyPermissionProbe), 0700); err != nil {
		t.Fatal(err)
	}
	executor := Executor{Agy: backend.Agy{Binary: binary}}
	inside := filepath.Join(root, "inside.txt")
	outside := filepath.Join(dir, "outside.txt")
	for _, tc := range []struct {
		name, filesystem, approval, target, toolName, kind string
		workspaceRoot, worktree, wantErr                   string
		workspaceReadOnly, taskReadOnly                    bool
		wantPlan, wantAllow                                bool
	}{
		{name: "filesystem_read_only", filesystem: "read-only", approval: "auto", target: inside, wantPlan: true},
		{name: "workspace_read_only", filesystem: "danger-full-access", approval: "never", target: inside, workspaceReadOnly: true, wantPlan: true},
		{name: "task_read_only", filesystem: "danger-full-access", approval: "auto", target: inside, taskReadOnly: true, wantPlan: true},
		{name: "scoped_workspace_root", filesystem: "workspace-write", approval: "never", target: inside, worktree: worktree, wantAllow: true},
		{name: "scoped_outside_workspace", filesystem: "workspace-write", approval: "auto", target: outside},
		{name: "scoped_sibling_worktree", filesystem: "workspace-write", approval: "never", target: "inside-worktree.txt", worktree: worktree},
		{name: "scoped_wrong_kind", filesystem: "workspace-write", approval: "never", target: inside, kind: "other"},
		{name: "full_access", filesystem: "danger-full-access", approval: "auto", target: outside, wantAllow: true},
		{name: "full_wrong_kind", filesystem: "danger-full-access", approval: "never", target: outside, kind: "other"},
		{name: "scoped_on_request", filesystem: "workspace-write", approval: "on-request", target: inside, wantPlan: true},
		{name: "scoped_untrusted", filesystem: "workspace-write", approval: "untrusted", target: inside, wantPlan: true},
		{name: "scoped_missing_approval", filesystem: "workspace-write", target: inside, wantPlan: true},
		{name: "full_on_request", filesystem: "danger-full-access", approval: "on-request", target: inside, wantPlan: true},
		{name: "full_untrusted", filesystem: "danger-full-access", approval: "untrusted", target: inside, wantPlan: true},
		{name: "full_missing_approval", filesystem: "danger-full-access", target: inside, wantPlan: true},
		{name: "full_command_never", filesystem: "danger-full-access", approval: "never", toolName: "run_command", kind: "execute", wantAllow: true},
		{name: "full_command_auto", filesystem: "danger-full-access", approval: "auto", toolName: "run_command", kind: "execute", wantAllow: true},
		{name: "full_command_on_request", filesystem: "danger-full-access", approval: "on-request", toolName: "run_command", kind: "execute", wantPlan: true},
		{name: "full_command_untrusted", filesystem: "danger-full-access", approval: "untrusted", toolName: "run_command", kind: "execute", wantPlan: true},
		{name: "full_command_missing_approval", filesystem: "danger-full-access", toolName: "run_command", kind: "execute", wantPlan: true},
		{name: "scoped_command", filesystem: "workspace-write", approval: "never", toolName: "run_command", kind: "execute"},
		{name: "read_only_command", filesystem: "read-only", approval: "auto", toolName: "run_command", kind: "execute", wantPlan: true},
		{name: "full_unlisted_mcp", filesystem: "danger-full-access", approval: "never", toolName: "mcp_aha2_core_unknown", kind: "other"},
		{name: "full_mcp_as_command", filesystem: "danger-full-access", approval: "never", toolName: "mcp_aha2_core_unknown", kind: "execute"},
		{name: "full_write_as_command", filesystem: "danger-full-access", approval: "never", toolName: "write_file", kind: "execute"},
		{name: "invalid_workspace_root", filesystem: "workspace-write", approval: "never", workspaceRoot: alias, target: inside, wantErr: "could not resolve the Workspace root"},
		{name: "invalid_worktree", filesystem: "workspace-write", approval: "never", worktree: root, target: inside, wantErr: "require an independent Git worktree"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			toolName := tc.toolName
			if toolName == "" {
				toolName = "write_file"
			}
			kind := tc.kind
			if kind == "" {
				kind = "edit"
			}
			input := map[string]any{"Path": tc.target}
			if toolName == "run_command" {
				input = map[string]any{"CommandLine": "pwd", "WaitMsBeforeAsync": 5000}
			}
			message, err := json.Marshal(map[string]any{
				"jsonrpc": "2.0", "id": "permission", "method": "session/request_permission",
				"params": map[string]any{
					"sessionId": "fixture",
					"toolCall": map[string]any{
						"name": toolName, "kind": kind,
						"rawInput": input,
					},
					"options": []map[string]string{
						{"optionId": "allow", "kind": "allow_once"},
						{"optionId": "reject", "kind": "reject_once"},
					},
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			trace := filepath.Join(t.TempDir(), "acp.jsonl")
			request := app.ExecutionRequest{
				Snapshot:   domain.RuntimeConfigSnapshot{Backend: "agy"},
				Task:       domain.Task{Isolation: "inplace", ReadOnly: tc.taskReadOnly},
				Workspace:  domain.Workspace{RootPath: root, ReadOnly: tc.workspaceReadOnly},
				Filesystem: tc.filesystem,
				Approval:   tc.approval,
				Environment: map[string]string{
					"AHA2_TEST_AGY_PERMISSION_REQUEST": string(message),
					"AHA2_TEST_AGY_PERMISSION_TRACE":   trace,
				},
			}
			if tc.workspaceRoot != "" {
				request.Workspace.RootPath = tc.workspaceRoot
			}
			if tc.worktree != "" {
				request.Task.Isolation = "worktree"
				request.Task.TaskWorkspacePath = tc.worktree
			}
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			result, err := executor.Execute(ctx, request, func(app.ExecutionEvent) {})
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("Execute error = %v, want %q before startup", err, tc.wantErr)
				}
				if _, err := os.Stat(trace); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("ACP probe started despite invalid workspace: %v", err)
				}
				return
			}
			if err != nil || result.Reply != "fixture complete" {
				t.Fatalf("Execute reply = %q, err = %v", result.Reply, err)
			}
			mode, option := readAgyPermissionTrace(t, trace)
			wantMode, wantOption := "default", "reject"
			if tc.wantPlan {
				wantMode = "plan"
			}
			if tc.wantAllow {
				wantOption = "allow"
			}
			if mode != wantMode || option != wantOption {
				t.Errorf("ACP mode, permission = %q, %q; want %q, %q", mode, option, wantMode, wantOption)
			}
		})
	}
}

func readAgyPermissionTrace(t *testing.T, path string) (string, string) {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	var mode struct {
		Params struct {
			ID string `json:"modeId"`
		} `json:"params"`
	}
	var permission struct {
		ID     string `json:"id"`
		Result struct {
			Outcome struct {
				Kind string `json:"outcome"`
				ID   string `json:"optionId"`
			} `json:"outcome"`
		} `json:"result"`
	}
	decoder := json.NewDecoder(file)
	if err := decoder.Decode(&mode); err != nil {
		t.Fatal(err)
	}
	if err := decoder.Decode(&permission); err != nil {
		t.Fatal(err)
	}
	if permission.ID != "permission" || permission.Result.Outcome.Kind != "selected" {
		t.Fatalf("invalid ACP permission reply: %+v", permission)
	}
	return mode.Params.ID, permission.Result.Outcome.ID
}
