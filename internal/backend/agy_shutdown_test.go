package backend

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

	"github.com/ChinaKai/AHA2/internal/workspace"
)

func TestAgyACPReportsUnconfirmedProcessShutdown(t *testing.T) {
	for _, processTreeStopped := range []bool{false, true} {
		name := "unconfirmed"
		if processTreeStopped {
			name = "confirmed"
		}
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			runner := &agyTestRunner{run: func(processCtx context.Context, command workspace.Command, onLine workspace.LineHandler) (workspace.Result, error) {
				for line := range command.Input {
					var message agyRPCMessage
					if err := json.Unmarshal([]byte(line), &message); err != nil {
						return workspace.Result{}, err
					}
					var value any = map[string]any{}
					switch message.Method {
					case "initialize":
						value = map[string]any{"protocolVersion": 1}
					case "session/new":
						value = map[string]any{"sessionId": "fixture", "modes": map[string]any{"availableModes": []map[string]string{{"id": "default"}}}}
					case "session/prompt":
						agyTestEncode(t, onLine, agyRPCMessage{Method: "session/update", Params: map[string]any{
							"sessionId": "fixture", "update": map[string]any{
								"sessionUpdate": "agent_message_chunk", "content": map[string]string{"type": "text", "text": "answer"},
							},
						}})
						value = map[string]string{"stopReason": "end_turn"}
					}
					agyTestEncode(t, onLine, agyRPCMessage{ID: message.ID, Result: value})
				}
				// EOF arrives after the adapter has consumed end_turn. Cancel
				// now to force cleanup without relying on a timer.
				cancel()
				<-processCtx.Done()
				return workspace.Result{ProcessTreeStopped: processTreeStopped}, processCtx.Err()
			}}
			result, err := (Agy{Timeout: 10 * time.Second}).Execute(ctx, Request{
				Runner: runner, WorkDir: t.TempDir(), Filesystem: "danger-full-access", Approval: "never",
			}, nil)
			wantUnconfirmed := !processTreeStopped
			if result.AgyShutdownUnconfirmed != wantUnconfirmed {
				t.Fatalf("AgyShutdownUnconfirmed = %t, want %t", result.AgyShutdownUnconfirmed, wantUnconfirmed)
			}
			if !errors.Is(err, context.Canceled) || errors.Is(err, errAgyCleanupUnconfirmed) != wantUnconfirmed ||
				result.ExitCode != 1 || result.Reply != "answer" {
				t.Fatalf("result = %+v, err = %v, want cancelled shutdown with the received answer", result, err)
			}
		})
	}
}

func TestAgyACPShutdown(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell and process-state fixture requires Unix")
	}
	binary := filepath.Join(t.TempDir(), "fake-agy")
	if err := os.WriteFile(binary, []byte(agyShutdownFixture), 0700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, wantError string
	}{
		{name: "slow_exit"},
		{name: "kill_tree"},
		{name: "nonzero_exit", wantError: "agy process exited with code 7"},
		{name: "missing_response", wantError: "agy process exited before the ACP response"},
		{name: "missing_stop_reason", wantError: "unknown or missing stop reason"},
		{name: "cancelled", wantError: "agy cancelled the prompt"},
		{name: "cancelled_shutdown", wantError: "context deadline exceeded"},
		{name: "rpc_error", wantError: "JSON-RPC error -32603"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			timeout := 16 * time.Second
			if tc.name == "cancelled_shutdown" {
				timeout = 2 * time.Second
			}
			ctx, cancel := context.WithTimeout(context.Background(), timeout)
			defer cancel()
			start := time.Now()
			result, err := (Agy{Binary: binary}).Execute(ctx, Request{
				Runner: workspace.LocalRunner{}, WorkDir: dir, Filesystem: "danger-full-access", Approval: "never",
				Environment: map[string]string{"AGY_TEST_SHUTDOWN": tc.name},
			}, nil)
			if tc.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantError) || strings.Contains(err.Error(), "some provider detail") || result.ExitCode != 1 {
					t.Fatalf("result = %+v, err = %v, want sanitized failure %q", result, err, tc.wantError)
				}
				if tc.name == "cancelled_shutdown" && (!errors.Is(err, context.DeadlineExceeded) || result.Reply != "answer" || time.Since(start) >= agyEndTurnGrace) {
					t.Fatalf("cancellation during the shutdown grace was not propagated: result = %+v, err = %v", result, err)
				}
				return
			}
			if err != nil || result.ExitCode != 0 || result.Reply != "answer" || result.ProviderSessionID != "fixture" {
				t.Fatalf("result = %+v, err = %v, want successful answer", result, err)
			}
			switch tc.name {
			case "slow_exit":
				if _, err := os.Stat(filepath.Join(dir, "graceful")); err != nil {
					t.Fatalf("the process did not finish on its own after the original shutdown grace: %v", err)
				}
			case "kill_tree":
				if elapsed := time.Since(start); elapsed < agyEndTurnGrace || elapsed >= 16*time.Second {
					t.Fatalf("timed-out process returned after %s", elapsed)
				}
				pids, err := os.ReadFile(filepath.Join(dir, "pids"))
				if err != nil {
					t.Fatal(err)
				}
				field := strings.Fields(string(pids))
				if len(field) != 2 {
					t.Fatal("fixture did not record its parent and child PIDs")
				}
				for _, pid := range field {
					state, _ := exec.Command("ps", "-o", "stat=", "-p", pid).Output()
					if state := strings.TrimSpace(string(state)); state != "" && !strings.HasPrefix(state, "Z") {
						t.Errorf("timed-out process %s is still running (%s)", pid, state)
					}
				}
			}
		})
	}
}

func TestAgyRPCShutdownPreservesExitAndRequiresTerminationEvidence(t *testing.T) {
	for _, tc := range []struct {
		name     string
		cause    error
		exit     agyProcessResult
		want     error
		wantText string
	}{
		{
			name: "acknowledged forced termination", cause: errAgyShutdownTimeout, want: errAgyShutdownTimeout,
			exit: agyProcessResult{err: context.Canceled, status: workspace.Result{ProcessTreeStopped: true}},
		},
		{
			name: "unconfirmed termination", cause: errAgyShutdownTimeout, want: errAgyCleanupUnconfirmed,
			exit: agyProcessResult{err: context.Canceled},
		},
		{
			name: "unconfirmed termination after caller cancellation", cause: context.Canceled, want: errAgyCleanupUnconfirmed,
			exit: agyProcessResult{err: context.Canceled},
		},
		{name: "graceful exit races timeout", cause: errAgyShutdownTimeout},
		{
			name: "abnormal exit races timeout", cause: errAgyShutdownTimeout, wantText: "agy process exited with code 7",
			exit: agyProcessResult{status: workspace.Result{ExitCode: 7, Stderr: "fixture-private-detail"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rpc := &agyRPC{done: make(chan struct{})}
			rpc.stop = func() {
				rpc.exit = tc.exit
				close(rpc.done)
			}
			err := rpc.killAndWait(tc.cause)
			switch {
			case tc.wantText != "":
				if err == nil || err.Error() != tc.wantText {
					t.Fatalf("error = %v, want sanitized exit error %q", err, tc.wantText)
				}
			case !errors.Is(err, tc.want):
				t.Fatalf("error = %v, want %v", err, tc.want)
			case tc.want == errAgyCleanupUnconfirmed:
				if !errors.Is(err, tc.cause) || err == tc.cause {
					t.Fatalf("error = %v, want distinct unconfirmed error preserving %v", err, tc.cause)
				}
			}
		})
	}
}

const agyShutdownFixture = `#!/bin/sh
while IFS= read -r line; do
  case "$line" in
    *'"method":"initialize"'*) printf '%s\n' '{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1}}' ;;
    *'"method":"session/new"'*) printf '%s\n' '{"jsonrpc":"2.0","id":2,"result":{"sessionId":"fixture","modes":{"availableModes":[{"id":"default"}]}}}' ;;
    *'"method":"session/set_mode"'*) printf '%s\n' '{"jsonrpc":"2.0","id":3,"result":{}}' ;;
    *'"method":"session/prompt"'*)
      printf '%s\n' '{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"fixture","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"answer"}}}}'
      case "$AGY_TEST_SHUTDOWN" in
        missing_response) exit 0 ;;
        rpc_error) printf '%s\n' '{"jsonrpc":"2.0","id":4,"error":{"code":-32603,"message":"some provider detail"}}' ;;
        missing_stop_reason) printf '%s\n' '{"jsonrpc":"2.0","id":4,"result":{}}' ;;
        cancelled) printf '%s\n' '{"jsonrpc":"2.0","id":4,"result":{"stopReason":"cancelled"}}' ;;
        *) printf '%s\n' '{"jsonrpc":"2.0","id":4,"result":{"stopReason":"end_turn"}}' ;;
      esac ;;
  esac
done
case "$AGY_TEST_SHUTDOWN" in
  slow_exit) sleep 2.3; touch graceful ;;
  kill_tree|cancelled_shutdown) sleep 60 & printf '%s\n' "$$ $!" > pids; wait ;;
  nonzero_exit|rpc_error) printf '%s\n' 'some provider detail' >&2; exit 7 ;;
esac
`
