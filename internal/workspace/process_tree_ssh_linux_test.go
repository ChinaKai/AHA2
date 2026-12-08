package workspace

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestSSHProcessSupervisorStopsSilentTreeOnDisconnect(t *testing.T) {
	const worker = `sleep 60 & child=$!; printf '%s %s\n' "$$" "$child"; wait`
	for _, streamed := range []bool{false, true} {
		name := "one-shot"
		if streamed {
			name = "streamed"
		}
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
			defer cancel()
			command := Command{Executable: "sh", Args: []string{"-c", worker}, KillTree: true}
			var process *exec.Cmd
			if streamed {
				metadata, err := streamRemoteMetadata(command)
				if err != nil {
					t.Fatal(err)
				}
				process = exec.CommandContext(ctx, "sh", "-c", streamBootstrapCommand())
				process.Stdin = strings.NewReader(metadata)
			} else {
				script, err := remoteScript(command)
				if err != nil {
					t.Fatal(err)
				}
				process = exec.CommandContext(ctx, "sh", "-s")
				process.Stdin = strings.NewReader(script)
			}
			stdout, err := process.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			read, write, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer read.Close()
			defer write.Close()
			process.Stderr = write
			if err := process.Start(); err != nil {
				t.Fatal(err)
			}
			defer process.Process.Kill()
			_ = write.Close()

			line, err := bufio.NewReader(stdout).ReadString('\n')
			if err != nil {
				t.Fatalf("backend did not start: %v", err)
			}
			fields := strings.Fields(line)
			if len(fields) != 2 {
				t.Fatalf("backend and child PIDs missing: %q", line)
			}
			pids := make([]int, 0, 2)
			for _, field := range fields {
				pid, err := strconv.Atoi(field)
				if err != nil || !processAlive(pid) {
					t.Fatalf("process %q did not start", field)
				}
				pids = append(pids, pid)
				t.Cleanup(func() {
					if processAlive(pid) {
						_ = syscall.Kill(pid, syscall.SIGKILL)
					}
				})
			}
			// SSH closes the pipe to the server process on disconnect. No
			// input or output from the child is needed to notice the closure.
			_ = read.Close()
			_, _ = io.Copy(io.Discard, stdout)
			var exit *exec.ExitError
			if err := process.Wait(); !errors.As(err, &exit) || exit.ExitCode() != 143 {
				t.Fatalf("expected supervisor shutdown after pipe close: %v", err)
			}
			for _, pid := range pids {
				until := time.Now().Add(time.Second)
				for processAlive(pid) && time.Now().Before(until) {
					time.Sleep(time.Millisecond)
				}
				if processAlive(pid) {
					t.Fatalf("process %d survived SSH disconnect", pid)
				}
			}
		})
	}
}

func TestSSHProcessSupervisorPreservesStdin(t *testing.T) {
	const input = "first\nsecond\x00last"
	command := Command{Executable: "cat", Stdin: input, KillTree: true}
	script, err := remoteScript(command)
	if err != nil {
		t.Fatal(err)
	}
	process := exec.CommandContext(t.Context(), "sh", "-s")
	process.Stdin = strings.NewReader(script)
	if output, err := process.CombinedOutput(); err != nil || string(output) != input {
		t.Fatalf("one-shot input changed: %q, %v", output, err)
	}
	metadata, err := streamRemoteMetadata(command)
	if err != nil {
		t.Fatal(err)
	}
	process = exec.CommandContext(t.Context(), "sh", "-c", streamBootstrapCommand())
	process.Stdin = strings.NewReader(metadata + input)
	if output, err := process.CombinedOutput(); err != nil || string(output) != input {
		t.Fatalf("streamed input changed: %q, %v", output, err)
	}
}
