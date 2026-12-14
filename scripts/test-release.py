#!/usr/bin/env python3
"""Run every local pre-release check of one clean commit, independent steps in parallel.

The steps are the ones a release has to pass before its tag is pushed:

  go       scripts/test-release-go.py (full root Go suite, sharded, uncached)
  vet      go vet ./...
  web      Web build, then the complete Web unit tests
  notes    release notes for the tag, then the release notes script tests
  package  real Windows package build (it runs its own Web build test and the
           Feishu plugin tests and vet), then verify-windows-package.mjs

Each step runs the command a release would run by hand, in its own process
group with its own log. Test and vet commands run without inherited filters:
GOFLAGS (including a value saved with `go env -w`) and NODE_OPTIONS could
otherwise narrow or skip tests while still exiting 0. The run passes only when
every step exits 0, the checkout is clean, and HEAD did not move between the
start and the end, so every step saw the same input. A failing step does not
stop the others; every failure is reported with its log, and a failing Go step
also lists its failing shards and tests.

SIGINT or SIGTERM stops the run: each running step gets SIGTERM so it can clean
up (the Go entry stops its shards, the package build removes its temporary
copy), and whatever is still running after GRACE_SECONDS, or right away on a
second signal, is killed. The run then exits 128 + the first signal and keeps
its logs.
"""

import argparse
import inspect
import os
from pathlib import Path
import re
import secrets
import shlex
import shutil
import signal
import subprocess
import sys
import tempfile
import time


ROOT = Path(__file__).resolve().parent.parent
VERSION = re.compile(r"^v?(\d+\.\d+\.\d+)$")
GRACE_SECONDS = 30
# How long leftover processes of the run get to disappear after SIGKILL.
RECLAIM_SECONDS = 5
# Every process this run starts inherits RUN_MARK=<random value>, so anything
# still alive at the end is known to belong to this run and nothing else.
RUN_MARK = "AHA2_RELEASE_CHECK_RUN"
# The Web unit tests run with node directly, so an npm "node-options" setting
# cannot add test filters; the package.json script must still match.
WEB_TEST_SCRIPT = "node --test tests/*.test.mjs"


def report(message):
    print(message, flush=True)


def git(*args):
    return subprocess.check_output(["git", "-C", str(ROOT), *args], encoding="utf-8").strip()


def checkout_state():
    return git("rev-parse", "HEAD"), git("status", "--porcelain", "--untracked-files=normal")


def script(*commands):
    """Join commands into one bash script that stops at the first failure.

    A list is quoted word by word; a string is a shell line used as it is.
    """
    return "set -euo pipefail\n" + "\n".join(
        command if isinstance(command, str) else " ".join(shlex.quote(str(part)) for part in command)
        for command in commands
    )


def steps(go, node, commit, version, web_version, package_dir, notes, go_log_dir):
    tag = f"v{version}"
    go_release = [sys.executable, "-B", "scripts/test-release-go.py", "--log-dir", go_log_dir]
    package = Path(package_dir)
    feishu = package / "plugins/feishu/windows-amd64"
    web_test_script = " ".join(
        shlex.quote(part) for part in [node, "-p", 'require("./web/package.json").scripts.test'])
    return {
        "go": script(go_release),
        # A single space overrides GOFLAGS from the environment and from go env.
        "vet": script(["env", "GOFLAGS= ", go, "vet", "./..."]),
        "web": script(
            [node, "scripts/build-web.mjs"],
            f'[ "$({web_test_script})" = {shlex.quote(WEB_TEST_SCRIPT)} ] || '
            '{ echo "web/package.json has a new test script; update WEB_TEST_SCRIPT" >&2; exit 1; }',
            "cd web",
            # NODE_OPTIONS can carry --test-name-pattern or --test-skip-pattern.
            f"env -u NODE_OPTIONS -u NODE_TEST_CONTEXT {shlex.quote(node)} --test tests/*.test.mjs",
        ),
        # The notes go to a file so the log stays short; an empty result fails
        # like it does in the Release workflow.
        "notes": script(
            [sys.executable, "-B", "scripts/build-release-notes.py", tag],
            ["test", "-s", notes],
            [sys.executable, "-B", "scripts/test_build_release_notes.py"],
        ).replace(f"scripts/build-release-notes.py {tag}\n",
                  f"scripts/build-release-notes.py {tag} > {shlex.quote(str(notes))}\n", 1),
        "package": script(
            ["bash", "scripts/build-windows-package.sh", "--version", version, "--output-dir", package],
            [node, "scripts/verify-windows-package.mjs",
             "--manifest", package / "release-manifest.json", "--root", package,
             "--version", version, "--expected-commit", commit, "--expected-web-version", web_version,
             "--server", package / "aha2-windows-amd64.exe",
             "--tray", package / "aha2-tray-windows-amd64.exe",
             "--browser-host", package / "browser-host",
             "--node-exe", package / "node/node.exe", "--node-license", package / "node/LICENSE",
             "--feishu-plugin", feishu / "aha2-channel-feishu.exe",
             "--feishu-manifest", feishu / "plugin.json"],
        ),
    }


class Step:
    def __init__(self, name, body, log, env):
        self.name = name
        self.log = log
        self.started = time.monotonic()
        self.ended = None
        self.status = None
        with log.open("wb") as output:
            self.process = subprocess.Popen(
                ["bash", "-c", body], cwd=ROOT, env=env, stdout=output, stderr=subprocess.STDOUT,
                start_new_session=True,
            )

    def poll(self):
        if self.status is None and (status := self.process.poll()) is not None:
            self.status = 128 - status if status < 0 else status
            self.ended = time.monotonic()
        return self.status

    def alive(self):
        """Whether any process is left in the step's own process group."""
        self.poll()
        try:
            os.killpg(self.process.pid, 0)
        except ProcessLookupError:
            return False
        return True

    def signal(self, signum):
        try:
            os.killpg(self.process.pid, signum)
        except ProcessLookupError:
            pass


def kill_process(pid):
    """SIGKILL one process; a separate function so tests can simulate one that stays."""
    try:
        os.kill(pid, signal.SIGKILL)
    except ProcessLookupError:
        pass


def process_name(pid):
    # Only the executable name: command lines can carry tokens or other secrets.
    try:
        return (Path("/proc") / str(pid) / "comm").read_text(encoding="utf-8", errors="replace").strip()
    except OSError:
        return "?"


def marked_processes(mark):
    """PIDs of processes started under this run: they inherited its RUN_MARK value.

    Some steps start subprocesses in process groups of their own (the Go entry
    does for every shard, and some tests do), so the step's process group
    alone does not reach them. Reading /proc/<pid>/environ only works for our
    own processes, so other users' processes are never matched.
    """
    needle = f"\0{RUN_MARK}={mark}\0".encode()
    found = set()
    for entry in Path("/proc").iterdir():
        if not entry.name.isdigit() or int(entry.name) == os.getpid():
            continue
        try:
            if needle in b"\0" + (entry / "environ").read_bytes():
                found.add(int(entry.name))
        except OSError:
            continue
    return found


def reclaim(mark):
    """Kill what is left of this run and check again until RECLAIM_SECONDS pass.

    Returns the processes found at any point and those still there at the end,
    each as {pid: name}.
    """
    found = {}
    deadline = time.monotonic() + RECLAIM_SECONDS
    while True:
        remaining = marked_processes(mark)
        if not remaining or time.monotonic() >= deadline:
            break
        for pid in sorted(remaining):
            found.setdefault(pid, process_name(pid))
            kill_process(pid)
        time.sleep(0.1)
    return found, {pid: found.get(pid) or process_name(pid) for pid in remaining}


def remove_tree(path):
    """Remove a directory tree; returns False, after saying why, if anything is left."""
    failures = []

    def failed(_function, entry, error):
        # onexc (Python 3.12+) passes the exception; onerror, the only hook
        # before 3.12, passes sys.exc_info().
        failures.append((entry, error[1] if isinstance(error, tuple) else error))

    if path.exists():
        if "onexc" in inspect.signature(shutil.rmtree).parameters:
            shutil.rmtree(path, onexc=failed)
        else:
            shutil.rmtree(path, onerror=failed)
    if not path.exists():
        return True
    first = f"; first: {failures[0][0]}: {failures[0][1]}" if failures else ""
    report(f"ERROR: could not remove {path} ({len(failures)} entries failed{first})")
    return False


def describe(processes):
    return ", ".join(f"pid {pid} ({name})" for pid, name in sorted(processes.items()))


def go_failures(log):
    """Failing shards and tests, with their logs, from the Go step log."""
    lines = log.read_text(encoding="utf-8", errors="replace").splitlines()
    summary = [line for line in lines if re.search(r": exit=[1-9]|coverage mismatch| failed=[1-9]", line)]
    directory = next((line.split(": ", 1)[1] for line in lines if line.startswith("logs and exit codes: ")), None)
    if directory and Path(directory).is_dir():
        for path in sorted(Path(directory).rglob("*.log")):
            with path.open(encoding="utf-8", errors="replace") as output:
                for line in output:
                    if match := re.match(r"\s*--- FAIL: (\S+)", line):
                        summary.append(f"FAIL {match[1]}  ({path})")
                    elif match := re.match(r"FAIL\s+(\S+)\s", line):
                        summary.append(f"FAIL package {match[1]}  ({path})")
    return summary


def catch_signals():
    """Record SIGINT and SIGTERM instead of dying, so the run can clean up."""
    signals = []
    signal.signal(signal.SIGTERM, lambda signum, _frame: signals.append(signum))
    signal.signal(signal.SIGINT, lambda signum, _frame: signals.append(signum))
    return signals


def run(bodies, env, logs, work, signals, keep_logs=False, still_same=lambda: True):
    """Run the steps in parallel, clean up after them and return the exit code.

    bodies maps step names to bash scripts. logs and work are directories this
    run owns; work is always removed, logs only after a pass when keep_logs is
    false. still_same says whether the input is unchanged at the end.
    """
    started = time.monotonic()
    mark = secrets.token_hex(8)
    env = dict(env, **{RUN_MARK: mark})
    running = []
    steps_ok = False
    try:
        for name, body in bodies.items():
            if signals:
                break
            # Each step gets its own temporary directory inside the run's work
            # directory, so whatever a step leaves there (go build directories
            # of a killed go command, files of tests that do not clean up) is
            # removed with the run and nothing is left in the shared TMPDIR.
            temp = work / "tmp" / name
            temp.mkdir(parents=True)
            step_env = dict(env, TMPDIR=str(temp), GOTMPDIR=str(temp))
            running.append(Step(name, body, logs / f"{name}.log", step_env))
            report(f"{name}: started")
        # Poll every step on each pass so each one gets its own end time.
        pending = list(running)
        while pending and not signals:
            for step in list(pending):
                if step.poll() is not None:
                    pending.remove(step)
                    report(f"{step.name}: exit={step.status} wall={step.ended - step.started:.2f}s")
                    (logs / f"{step.name}.exit").write_text(f"{step.status}\n")
                    if step.alive():
                        report(f"WARNING {step.name}: processes left in its process group; killing them")
                        step.signal(signal.SIGKILL)
            if pending:
                time.sleep(0.2)
        if signals:
            report(f"{signal.Signals(signals[0]).name}: stopping the running steps")
            stop(running, signals)
        else:
            failed = [step for step in running if step.status]
            for step in failed:
                report(f"--- {step.name} failed; last lines of {step.log}:")
                report("\n".join(step.log.read_text(encoding="utf-8", errors="replace").splitlines()[-40:]))
                if step.name == "go":
                    summary = go_failures(step.log)
                    report("--- failing Go shards and tests:")
                    report("\n".join(summary[:40]) if summary else "(none found; read the log above)")
                    if len(summary) > 40:
                        report(f"... and {len(summary) - 40} more lines")
            steps_ok = not failed and still_same()
    finally:
        for step in running:
            if step.status is None:  # only after an error in this script
                step.signal(signal.SIGKILL)
                step.process.wait()
                step.poll()
        # Steps can start process groups of their own (every Go shard runs in
        # one), which outlive the step's group if nothing stops them. Some
        # tests also leave processes behind after they pass (internal/workspace
        # does with plain go test too). Leftovers that are gone after this only
        # warn; any that are still running, or a work directory that cannot be
        # removed, fail the run.
        found, remaining = reclaim(mark)
        if found:
            report(f"WARNING: killed processes of this run that outlived their step: {describe(found)}")
        if remaining:
            report(f"ERROR: processes of this run still running {RECLAIM_SECONDS}s after SIGKILL: "
                   f"{describe(remaining)}")
        cleaned = remove_tree(work) and not remaining
        ok = steps_ok and cleaned and not signals
        if not ok or keep_logs:
            report(f"logs and exit codes: {logs}")
        elif not remove_tree(logs):
            cleaned = ok = False
            report(f"logs and exit codes: {logs}")
        if signals:
            result = f"CANCELLED ({signal.Signals(signals[0]).name})" + ("" if cleaned else "; cleanup failed")
        else:
            result = "PASS" if ok else "FAIL" + ("" if cleaned else " (cleanup failed)")
        report(f"release checks: {result} wall={time.monotonic() - started:.2f}s")
    if signals:
        return 128 + signals[0]
    return 0 if ok else 1


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--version", required=True, help="release version, x.y.z or vx.y.z")
    parser.add_argument("--package-dir", type=Path,
                        help="empty or missing directory to keep the Windows package in (default: removed)")
    parser.add_argument("--log-dir", type=Path, help="existing directory under which to keep all logs")
    args = parser.parse_args()
    match = VERSION.fullmatch(args.version)
    if not match:
        parser.error("--version must look like x.y.z or vx.y.z")
    version = match[1]
    go = shutil.which(os.environ.get("GO_BIN", "go"))
    node = shutil.which("node")
    if go is None or node is None:
        parser.error("go and node must be on PATH (or set GO_BIN)")
    go = os.path.abspath(go)
    if args.package_dir and args.package_dir.exists() and any(args.package_dir.iterdir()):
        parser.error("--package-dir must be empty or missing so no old file is verified")

    signals = catch_signals()
    commit, dirty = checkout_state()
    if dirty:
        report("the checkout has uncommitted or untracked files; commit or remove them first:\n" + dirty)
        return 1
    # One build date for the whole run, so the package and the expected Web
    # version agree even across midnight. web-version.sh also proves the tree
    # is clean (no .dirty suffix).
    env = dict(os.environ, AHA2_BUILD_DATE=time.strftime("%Y%m%d", time.gmtime()))
    web_version = subprocess.check_output(
        ["bash", "scripts/web-version.sh", version], cwd=ROOT, env=env, encoding="utf-8").strip()

    logs = Path(tempfile.mkdtemp(prefix="aha2-release-check-", dir=args.log_dir or os.environ.get("TMPDIR")))
    work = Path(tempfile.mkdtemp(prefix="aha2-release-work-", dir=os.environ.get("TMPDIR")))
    package_dir = args.package_dir.resolve() if args.package_dir else work / "package"
    report(f"commit {commit}, version {version}, web version {web_version}")

    def still_same():
        end_commit, end_dirty = checkout_state()
        if (end_commit, end_dirty) != (commit, ""):
            report(f"the checkout changed during the run (HEAD {end_commit}); the result does not count:\n"
                   + end_dirty)
            return False
        return True

    bodies = steps(go, node, commit, version, web_version, package_dir, work / "release-notes.md", logs)
    return run(bodies, env, logs, work, signals, keep_logs=bool(args.log_dir), still_same=still_same)


def stop(running, signals):
    """Give every step GRACE_SECONDS to clean up after SIGTERM, then kill it.

    A second signal skips the rest of the wait.
    """
    first = len(signals)
    live = [step for step in running if step.alive()]
    for step in live:
        step.signal(signal.SIGTERM)
    deadline = time.monotonic() + GRACE_SECONDS
    while live and time.monotonic() < deadline and len(signals) == first:
        time.sleep(0.2)
        live = [step for step in live if step.alive()]
    for step in live:
        report(f"{step.name}: still running after SIGTERM; killing its process group")
        step.signal(signal.SIGKILL)
    for step in running:
        step.process.wait()
        step.poll()
        (step.log.parent / f"{step.name}.exit").write_text(f"{step.status}\n")


if __name__ == "__main__":
    raise SystemExit(main())
