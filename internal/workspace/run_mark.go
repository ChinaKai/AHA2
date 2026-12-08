package workspace

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"time"
)

// runMarkEnv names the environment variable that tags every process of one
// remote run. A remote command cannot be stopped the way a local one is: the
// local runner kills the process tree it started, but behind an SSH or WSL hop
// only the local client goes away. An SSH session without a terminal sends no
// signal when its connection closes, so an interrupted Agent, and whatever it
// had started, kept working on the remote host after AHA showed the Turn as
// interrupted.
//
// The mark is inherited by the whole tree, including children that detached
// themselves into another session or process group, so it finds processes a
// process-group kill would miss.
const runMarkEnv = "AHA2_RUN_MARK"

const turnScopeEnv = "AHA2_TURN_PROCESS_SCOPE"

type turnProcessScopeKey struct{}

// WithTurnProcessScope tags commands started for a Task Agent in a workdir.
// Unlike an individual run mark, this scope survives retries and a server restart.
func WithTurnProcessScope(ctx context.Context, taskID, agentID, workDir string) context.Context {
	return context.WithValue(ctx, turnProcessScopeKey{}, turnProcessScope(taskID, agentID, workDir))
}

func turnProcessScope(taskID, agentID, workDir string) string {
	sum := sha256.Sum256([]byte(taskID + "\x00" + agentID + "\x00" + workDir))
	return hex.EncodeToString(sum[:])
}

var ErrTurnProcessProbeUnavailable = errors.New("host does not support the Turn process probe")

// StopPreviousTurnProcesses converges only processes tagged for this Task
// Agent and workdir. It runs before the recovery Turn launches a backend.
func StopPreviousTurnProcesses(ctx context.Context, runner Runner, taskID, agentID, workDir string) error {
	ctx, cancel := context.WithTimeout(ctx, remoteKillTimeout)
	defer cancel()
	if ssh, ok := runner.(*SSHRunner); ok {
		if _, err := ssh.ResolvePlatform(ctx); err != nil {
			return err
		}
	}
	if IsWindowsRunner(runner) {
		if _, local := runner.(LocalRunner); local {
			// Native runs are contained in a kill-on-close Job Object.
			return nil
		}
		return ErrTurnProcessProbeUnavailable
	}
	result, err := runner.Run(ctx, Command{
		Executable: "sh",
		Args:       []string{"-c", killMarkedScript, "aha-kill", turnProcessScope(taskID, agentID, workDir), turnScopeEnv},
		Timeout:    remoteKillTimeout,
	}, nil)
	if err != nil {
		return err
	}
	switch result.ExitCode {
	case 0:
		return nil
	case 2:
		return ErrTurnProcessProbeUnavailable
	default:
		return fmt.Errorf("Turn process probe could not verify termination (exit %d)", result.ExitCode)
	}
}

// remoteKillTimeout bounds the cleanup, so a slow or dead remote host cannot
// keep an interrupt from returning.
const remoteKillTimeout = 8 * time.Second

// newRunMark returns a fresh mark, or "" when the system has no randomness to
// give; an unmarked run simply behaves as it did before.
func newRunMark() string {
	buffer := make([]byte, 12)
	if _, err := rand.Read(buffer); err != nil {
		return ""
	}
	return hex.EncodeToString(buffer)
}

// markCommand returns a copy of command whose environment carries a new run
// mark, and the mark. Only commands that asked for their tree to be killed are
// marked. The caller's Env map is never modified.
func markCommand(ctx context.Context, command Command) (Command, string) {
	if !command.KillTree {
		return command, ""
	}
	mark := newRunMark()
	if mark == "" {
		return command, ""
	}
	env := make(map[string]string, len(command.Env)+2)
	for key, value := range command.Env {
		env[key] = value
	}
	env[runMarkEnv] = mark
	if scope, ok := ctx.Value(turnProcessScopeKey{}).(string); ok {
		env[turnScopeEnv] = scope
	}
	command.Env = env
	return command, mark
}

// killMarkedScript ends every process whose environment carries the mark given
// as $1: TERM first so an Agent can flush its session file, KILL for whatever
// is still there three seconds later. It is POSIX sh because the remote "sh"
// is dash on Debian and Ubuntu, and it reads /proc, so a host without /proc is
// left as it was and the script reports failure. Exit status zero confirms
// that no visible process still carries the mark.
const killMarkedScript = `mark=$1
name=${2:-` + runMarkEnv + `}
[ -n "$mark" ] && [ -r /proc/self/environ ] || exit 2
# Check the exact NUL-delimited environment entry, never a substring of argv.
printf '%s\000' "$name=$mark" | grep -zqxF "$name=$mark" || exit 2
matches() {
  grep -zqxF "$name=$mark" "/proc/$1/environ" 2>/dev/null
}
marked() {
  for pid_dir in /proc/[0-9]*; do
    pid=${pid_dir#/proc/}
    [ "$pid" = "$$" ] && continue
    if matches "$pid"; then
      printf '%s ' "$pid"
    fi
  done
}
signal_marked() {
  signal=$1
  shift
  for pid do
    if matches "$pid"; then
      kill "-$signal" "$pid" 2>/dev/null || :
    fi
  done
}
pids=$(marked)
[ -n "$pids" ] || exit 0
signal_marked TERM $pids
tries=0
while [ "$tries" -lt 10 ]; do
  sleep 0.3 2>/dev/null || sleep 1
  pids=$(marked)
  [ -n "$pids" ] || exit 0
  tries=$((tries + 1))
done
tries=0
while [ "$tries" -lt 10 ]; do
  pids=$(marked)
  [ -n "$pids" ] || exit 0
  signal_marked KILL $pids
  sleep 0.1 2>/dev/null || sleep 1
  tries=$((tries + 1))
done
[ -z "$(marked)" ]`

// KillMarkedProcesses ends one marked run and reports whether the remote
// verification finished successfully.
func KillMarkedProcesses(runner Runner, mark string) bool {
	if mark == "" || runner == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), remoteKillTimeout)
	defer cancel()
	result, err := runner.Run(ctx, Command{
		Executable: "sh",
		Args:       []string{"-c", killMarkedScript, "aha-kill", mark},
		Timeout:    remoteKillTimeout,
	}, nil)
	return err == nil && result.ExitCode == 0
}
