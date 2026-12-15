package execution

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/backend"
)

type emptyClaudeInbox struct{}

func (emptyClaudeInbox) Claim(context.Context) (backend.LiveBatch, error) {
	return backend.LiveBatch{}, nil
}

func (emptyClaudeInbox) Ack(context.Context, backend.LiveBatch, bool) error { return nil }

// Use a disposable loopback SSH server and a fake CLI, including a background
// child that escaped the launcher's process group but inherited the run mark.
func TestClaudeExitGraceSSHStopsOnlyThisRun(t *testing.T) {
	for _, bin := range []string{"sshd", "ssh-keygen", "setsid"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("loopback SSH fixture requires %s", bin)
		}
	}
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	runner := startAgyTestSSH(t, ctx, dir)
	other := exec.Command("sleep", "60")
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Process.Kill(); _ = other.Wait() }()
	binary := filepath.Join(dir, "fake-claude")
	const script = `#!/bin/sh
IFS= read -r prompt || exit 3
setsid sleep 60 &
echo "$$ $!" > pids
echo '{"type":"result","subtype":"success","result":"ssh answer","session_id":"ssh-test"}'
cat >/dev/null
wait
`
	if err := os.WriteFile(binary, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	var stopped bool
	adapter := backend.Claude{Binary: binary, ExitGrace: 100 * time.Millisecond, IdleTimeout: 10 * time.Second}
	result, err := adapter.Execute(ctx, backend.Request{
		Runner: runner, WorkDir: dir, LiveInbox: emptyClaudeInbox{}, Prompt: "test",
	}, func(event backend.Event) {
		if event.Type == "claude_exit_grace_expired" {
			stopped = event.Data["process_tree_stopped"] == true
		}
	})
	pids, readErr := os.ReadFile(filepath.Join(dir, "pids"))
	var parent, child int
	if n, _ := fmt.Sscan(string(pids), &parent, &child); readErr != nil || n != 2 || parent < 2 || child < 2 {
		t.Fatalf("fake CLI did not start, read=%v run=%v", readErr, err)
	}
	alive := func(pid int) bool {
		stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		return err == nil && !strings.HasPrefix(string(stat)[strings.LastIndex(string(stat), ")")+1:], " Z")
	}
	for _, pid := range []int{parent, child} {
		if alive(pid) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			t.Errorf("run process %d still alive", pid)
		}
	}
	if err != nil || !stopped || !alive(other.Process.Pid) || result.Reply != "ssh answer" || result.ProviderSessionID != "ssh-test" {
		t.Fatalf("result=%+v err=%v stopped=%t unrelated alive=%t", result, err, stopped, alive(other.Process.Pid))
	}
}
