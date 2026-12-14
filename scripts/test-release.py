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
stop the others; every failure is reported with its log.
"""

import argparse
import os
from pathlib import Path
import re
import shlex
import shutil
import signal
import subprocess
import sys
import tempfile
import time


ROOT = Path(__file__).resolve().parent.parent
VERSION = re.compile(r"^v?(\d+\.\d+\.\d+)$")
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
    go_release = [sys.executable, "-B", "scripts/test-release-go.py"]
    if go_log_dir:
        go_release += ["--log-dir", go_log_dir]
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
            self.finish(status)
        return self.status

    def finish(self, status):
        # Reap anything the step left behind so "finished" means every
        # subprocess has ended, not just the top-level shell.
        self.kill()
        self.status = 128 - status if status < 0 else status
        self.ended = time.monotonic()

    def kill(self):
        try:
            os.killpg(self.process.pid, signal.SIGKILL)
        except ProcessLookupError:
            pass


def interrupted(signum, _frame):
    raise SystemExit(128 + signum)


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

    signal.signal(signal.SIGTERM, interrupted)
    signal.signal(signal.SIGINT, interrupted)
    started = time.monotonic()
    logs = Path(tempfile.mkdtemp(prefix="aha2-release-check-", dir=args.log_dir or os.environ.get("TMPDIR")))
    work = Path(tempfile.mkdtemp(prefix="aha2-release-work-", dir=os.environ.get("TMPDIR")))
    package_dir = args.package_dir.resolve() if args.package_dir else work / "package"
    report(f"commit {commit}, version {version}, web version {web_version}")
    running = []
    ok = False
    try:
        bodies = steps(go, node, commit, version, web_version, package_dir, work / "release-notes.md",
                       str(logs) if args.log_dir else None)
        for name, body in bodies.items():
            running.append(Step(name, body, logs / f"{name}.log", env))
            report(f"{name}: started")
        # Poll every step on each pass so each one gets its own end time.
        pending = list(running)
        while pending:
            for step in list(pending):
                if step.poll() is not None:
                    pending.remove(step)
                    report(f"{step.name}: exit={step.status} wall={step.ended - step.started:.2f}s")
                    (logs / f"{step.name}.exit").write_text(f"{step.status}\n")
            if pending:
                time.sleep(0.2)
        failed = [step for step in running if step.status]
        for step in failed:
            report(f"--- {step.name} failed; last lines of {step.log}:")
            report("\n".join(step.log.read_text(encoding="utf-8", errors="replace").splitlines()[-40:]))
        end_commit, end_dirty = checkout_state()
        if (end_commit, end_dirty) != (commit, ""):
            report(f"the checkout changed during the run (HEAD {end_commit}); the result does not count:\n"
                   + end_dirty)
        ok = not failed and (end_commit, end_dirty) == (commit, "")
    finally:
        for step in running:
            if step.status is None:
                step.kill()
                step.process.wait()
        shutil.rmtree(work, ignore_errors=True)
        if args.log_dir or not ok:
            report(f"logs and exit codes: {logs}")
        else:
            shutil.rmtree(logs, ignore_errors=True)
        report(f"release checks: {'PASS' if ok else 'FAIL'} wall={time.monotonic() - started:.2f}s")
    return 0 if ok else 1


if __name__ == "__main__":
    raise SystemExit(main())
