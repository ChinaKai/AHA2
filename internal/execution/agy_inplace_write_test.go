package execution

import (
	"context"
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

// agyInplaceProbe plays a minimal agy ACP session. During the prompt it
// performs AHA2_TEST_AGY_ACTION in its working directory, standing in for the
// edits agy makes itself in accept-edits mode.
const agyInplaceProbe = `#!/usr/bin/env bash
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
respond '{"sessionId":"fixture","modes":{"availableModes":[{"id":"plan"},{"id":"accept-edits"},{"id":"default"}]}}'
read_call session/set_mode
printf '%s\n%s\n' "$PWD" "$message" > "$AHA2_TEST_AGY_TRACE"
respond '{}'
read_call session/prompt
printf 'written by agy\n' > inplace-output.txt
case "$AHA2_TEST_AGY_ACTION" in
  config) printf '[core]\n\thooksPath = /tmp/fixture-hooks\n' >> .git/config ;;
  hook) printf '#!/bin/sh\nexit 0\n' > .git/hooks/pre-commit; chmod +x .git/hooks/pre-commit ;;
  marker) mv .git .git-moved ;;
esac
printf '%s\n' '{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"fixture","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"fixture complete"}}}}'
respond '{"stopReason":"end_turn"}'
`

func TestAgyInplaceWorkspaceWriteInMainCheckout(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("this ACP fixture uses Bash")
	}
	for _, executable := range []string{"bash", "git"} {
		if _, err := exec.LookPath(executable); err != nil {
			t.Skipf("agy inplace fixture requires %s", executable)
		}
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(dir, "agy-inplace-probe")
	if err := os.WriteFile(binary, []byte(agyInplaceProbe), 0700); err != nil {
		t.Fatal(err)
	}
	executor := Executor{Agy: backend.Agy{Binary: binary}}
	for _, tc := range []struct {
		name, kind, action, wantErr string
	}{
		{name: "git_main_checkout", kind: "git"},
		{name: "git_config_tampered", kind: "git", action: "config", wantErr: "Git config or hooks were modified"},
		{name: "git_hook_added", kind: "git", action: "hook", wantErr: "Git config or hooks were modified"},
		{name: "git_metadata_moved", kind: "git", action: "marker", wantErr: "Git metadata changed"},
		{name: "folder_workspace", kind: "folder"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := filepath.Join(dir, tc.name)
			if err := os.Mkdir(root, 0700); err != nil {
				t.Fatal(err)
			}
			if tc.kind == "git" {
				for _, args := range [][]string{
					{"init", "-q", "--initial-branch=main", root},
					{"-C", root, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgSign=false", "commit", "-qm", "fixture", "--allow-empty"},
				} {
					if output, err := exec.CommandContext(t.Context(), "git", args...).CombinedOutput(); err != nil {
						t.Fatalf("prepare Git fixture: %v\n%s", err, output)
					}
				}
				if err := os.MkdirAll(filepath.Join(root, ".git", "hooks"), 0700); err != nil {
					t.Fatal(err)
				}
			}
			trace := filepath.Join(t.TempDir(), "acp.trace")
			request := app.ExecutionRequest{
				Snapshot:   domain.RuntimeConfigSnapshot{Backend: "agy"},
				Task:       domain.Task{Isolation: "inplace", TaskWorkspacePath: root},
				Workspace:  domain.Workspace{RootPath: root},
				Filesystem: "workspace-write",
				Approval:   "never",
				Environment: map[string]string{
					"AHA2_TEST_AGY_TRACE":  trace,
					"AHA2_TEST_AGY_ACTION": tc.action,
				},
			}
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			result, err := executor.Execute(ctx, request, func(app.ExecutionEvent) {})
			data, readErr := os.ReadFile(trace)
			if readErr != nil {
				t.Fatalf("ACP probe did not start: %v (Execute err = %v)", readErr, err)
			}
			lines := strings.SplitN(string(data), "\n", 2)
			if lines[0] != root || !strings.Contains(lines[1], `"modeId":"accept-edits"`) {
				t.Fatalf("agy ran in %q with %q; want the Workspace root in accept-edits", lines[0], lines[1])
			}
			if output, err := os.ReadFile(filepath.Join(root, "inplace-output.txt")); err != nil || string(output) != "written by agy\n" {
				t.Fatalf("inplace write did not land in the main checkout: %q, %v", output, err)
			}
			if tc.wantErr != "" {
				if err == nil || result.ExitCode != 1 || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("tampered Git metadata was accepted: exit=%d err=%v", result.ExitCode, err)
				}
				return
			}
			if err != nil || result.Reply != "fixture complete" {
				t.Fatalf("Execute reply = %q, err = %v", result.Reply, err)
			}
		})
	}
}
