package workspace

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"
)

func processAlive(pid int) bool {
	// Signal 0 checks existence; a zombie still "exists", so read its state too.
	if syscall.Kill(pid, 0) != nil {
		return false
	}
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return false
	}
	fields := strings.Fields(string(stat[strings.LastIndex(string(stat), ")")+1:]))
	return len(fields) > 0 && fields[0] != "Z"
}

// The kill script must end every process of a marked run, including a child
// that moved into its own session (which a process-group kill would miss), and
// must leave a process without the mark alone.
func TestKillMarkedProcessesEndsTheWholeMarkedTree(t *testing.T) {
	mark := newRunMark()
	if mark == "" {
		t.Fatal("no run mark")
	}
	start := func(env string, script string) *exec.Cmd {
		t.Helper()
		process := exec.Command("sh", "-c", script)
		process.Env = append(os.Environ(), env)
		process.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := process.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = process.Process.Kill(); _, _ = process.Process.Wait() })
		return process
	}
	// A parent that starts a child and waits, like an Agent running a tool.
	marked := start(runMarkEnv+"="+mark, "sleep 300 & echo $! > "+t.TempDir()+"/child; wait")
	// An unrelated process with a different mark.
	other := start(runMarkEnv+"="+newRunMark(), "sleep 300")
	time.Sleep(300 * time.Millisecond)

	waited := make(chan struct{})
	go func() { _, _ = marked.Process.Wait(); close(waited) }()
	if !KillMarkedProcesses(LocalRunner{}, mark) {
		t.Fatal("marked process cleanup did not confirm termination")
	}
	select {
	case <-waited:
	case <-time.After(10 * time.Second):
		t.Fatal("the marked process survived the kill")
	}
	if !processAlive(other.Process.Pid) {
		t.Fatal("a process with another mark was killed")
	}
	// Nothing carrying the mark is left, child included.
	result, err := LocalRunner{}.Run(context.Background(), Command{
		Executable: "sh", Timeout: 10 * time.Second,
		Args: []string{"-c", `for d in /proc/[0-9]*; do tr '\0' '\n' < "$d/environ" 2>/dev/null | grep -qxF "` + runMarkEnv + `=$1" && echo "${d#/proc/}"; done; exit 0`, "scan", mark},
	}, nil)
	if err != nil || strings.TrimSpace(result.Stdout) != "" {
		t.Fatalf("processes still carry the mark: %q err=%v", result.Stdout, err)
	}
	// An empty mark must never match anything.
	if KillMarkedProcesses(LocalRunner{}, "") {
		t.Fatal("empty mark reported termination")
	}
	if !processAlive(other.Process.Pid) {
		t.Fatal("an empty mark killed a process")
	}
}
