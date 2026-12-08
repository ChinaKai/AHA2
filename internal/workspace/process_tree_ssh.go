package workspace

import (
	"io"
	"strings"
)

const remoteProcessHeartbeat = "AHA2_SSH_PROCESS_LEASE"

func discardProcessLeaseProbes(destination io.Writer) LineHandler {
	return func(line string) {
		line, probe := strings.CutSuffix(line, remoteProcessHeartbeat)
		if !probe || line != "" {
			_, _ = io.WriteString(destination, line+"\n")
		}
	}
}

// The supervisor gives the backend its own session and leaves stdin alone.
// The watcher writes to SSH's stderr pipe to notice a dead channel even when
// the backend and all its children are silent. The runner strips these bytes
// from its diagnostics. The watcher never reads the backend's input.
const posixProcessSupervisor = `aha_launch() {
  if command -v setsid >/dev/null 2>&1; then
    exec setsid "$@"
  fi
  if command -v perl >/dev/null 2>&1; then
    exec perl -MPOSIX -e 'my $sid = POSIX::setsid(); defined($sid) && $sid >= 0 or die "setsid: $!"; exec @ARGV or die "exec: $!"' -- "$@"
  fi
  printf '%s\n' 'AHA2 SSH process supervision requires setsid or Perl POSIX' >&2
  exit 125
}
aha_cleanup() {
  trap '' HUP INT TERM
  if [ -n "$aha_watch" ]; then
    kill -TERM "$aha_watch" 2>/dev/null || :
  fi
  if [ -n "$aha_pid" ]; then
    if [ "$aha_waited" = 0 ]; then
      # Freeze the launcher in case it has not entered its new session yet.
      kill -STOP "$aha_pid" 2>/dev/null || :
    fi
    kill -KILL "-$aha_pid" 2>/dev/null || :
    if [ "$aha_waited" = 0 ]; then
      kill -KILL "$aha_pid" 2>/dev/null || :
      wait "$aha_pid" 2>/dev/null || :
    fi
  fi
}
aha_supervise() {
  aha_pid= aha_watch= aha_waited=0
  trap 'aha_cleanup' EXIT
  trap 'exit 143' HUP INT TERM
  # A POSIX shell gives async jobs /dev/null on fd 0. Save the caller's
  # stream in a separate descriptor before starting the background process.
  exec 4<&0
  if [ "${aha_encoded_stdin:-}" = 1 ]; then
    aha_launch sh -c 'base64 -d | "$@"' aha-input "$@" <&4 4<&- 3<&- &
  else
    aha_launch "$@" <&4 4<&- 3<&- &
  fi
  aha_pid=$!
  exec 4<&-
  (
    trap 'kill -TERM "$$" 2>/dev/null || :; exit 0' PIPE
    while sleep 2 </dev/null >/dev/null 2>&1; do
      if ! printf '%s\n' '` + remoteProcessHeartbeat + `' >&2; then
        kill -TERM "$$" 2>/dev/null || :
        exit 0
      fi
    done
  ) </dev/null 3<&- &
  aha_watch=$!
  aha_status=0
  wait "$aha_pid" || aha_status=$?
  aha_waited=1
  exit "$aha_status"
}
`
