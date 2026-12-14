#!/usr/bin/env python3
"""Tests for the cleanup and cancellation of scripts/test-release.py.

The steps here are small bash scripts instead of the real release checks, so
the whole file runs in a few seconds:

  python3 -B scripts/test_test_release.py

No test creates a process that cannot be killed: a leftover that survives is
simulated by replacing the entry's kill function.
"""

import contextlib
import importlib.util
import io
import json
import os
from pathlib import Path
import re
import signal
import subprocess
import sys
import tempfile
import time
import unittest
from unittest import mock


SCRIPT = Path(__file__).resolve().with_name("test-release.py")
spec = importlib.util.spec_from_file_location("test_release", SCRIPT)
release = importlib.util.module_from_spec(spec)
spec.loader.exec_module(release)

# A process in a session of its own: the step's process group does not reach
# it, only the run's RUN_MARK does.
DETACHED_SLEEP = "setsid sleep 60 >/dev/null 2>&1 < /dev/null &"
# A directory the run's user cannot empty, so removing the work directory fails.
LOCKED_DIR = 'mkdir -p "$TMPDIR/locked/inner" && chmod 500 "$TMPDIR/locked"'


def pids(output):
    return [int(pid) for pid in re.findall(r"pid (\d+) \(", output)]


def kill(pid):
    try:
        os.kill(pid, signal.SIGKILL)
    except ProcessLookupError:
        pass


def kill_tagged(tag):
    needle = f"\0TEST_RELEASE_HARNESS={tag}\0".encode()
    for entry in Path("/proc").iterdir():
        if entry.name.isdigit():
            try:
                if needle in b"\0" + (entry / "environ").read_bytes():
                    kill(int(entry.name))
            except OSError:
                pass


def alive(pid):
    try:
        os.kill(pid, 0)
    except ProcessLookupError:
        return False
    stat = Path(f"/proc/{pid}/stat")
    return stat.exists() and stat.read_text().split()[2] != "Z"


class Fixture(unittest.TestCase):
    def setUp(self):
        self.root = Path(tempfile.mkdtemp(prefix="aha2-test-release-"))
        self.logs = self.root / "logs"
        self.work = self.root / "work"
        self.logs.mkdir()
        self.work.mkdir()
        self.addCleanup(self.remove_root)

    def remove_root(self):
        for directory, subdirectories, _files in os.walk(self.root):
            for name in subdirectories:
                os.chmod(Path(directory) / name, 0o700)
        subprocess.run(["rm", "-rf", "--", str(self.root)], check=True)

    def kill_later(self, output):
        # Not release.kill_process: a test may have replaced it with a no-op.
        for pid in pids(output):
            self.addCleanup(kill, pid)

    def run_steps(self, bodies, keep_logs=False):
        output = io.StringIO()
        with contextlib.redirect_stdout(output):
            status = release.run(bodies, dict(os.environ), self.logs, self.work, [], keep_logs=keep_logs)
        self.kill_later(output.getvalue())
        return status, output.getvalue()

    def require_locking(self):
        if os.geteuid() == 0:
            self.skipTest("root can remove a directory without write permission")



class RunTest(Fixture):
    def test_pass_removes_work_and_logs(self):
        status, output = self.run_steps({"a": "true", "b": "echo hello"})
        self.assertEqual(status, 0, output)
        self.assertIn("release checks: PASS", output)
        self.assertFalse(self.work.exists())
        self.assertFalse(self.logs.exists())

    def test_reclaimed_leftover_only_warns(self):
        status, output = self.run_steps({"a": DETACHED_SLEEP})
        self.assertEqual(status, 0, output)
        self.assertIn("WARNING: killed processes of this run", output)
        self.assertIn("(sleep)", output)
        self.assertNotIn("sleep 60", output, "only process names, never command lines")
        self.assertIn("release checks: PASS", output)
        self.assertTrue(pids(output))
        for pid in pids(output):
            self.assertFalse(alive(pid), output)

    def test_leftover_that_stays_fails(self):
        with mock.patch.object(release, "kill_process", lambda pid: None), \
                mock.patch.object(release, "RECLAIM_SECONDS", 0.5):
            status, output = self.run_steps({"a": DETACHED_SLEEP})
        self.assertEqual(status, 1, output)
        self.assertIn("ERROR: processes of this run still running", output)
        self.assertIn("release checks: FAIL (cleanup failed)", output)
        self.assertIn(f"logs and exit codes: {self.logs}", output)
        self.assertTrue((self.logs / "a.log").exists())
        self.assertTrue(any(alive(pid) for pid in pids(output)), "the simulation must leave the process")

    def test_work_directory_that_stays_fails(self):
        self.require_locking()
        status, output = self.run_steps({"a": LOCKED_DIR})
        self.assertEqual(status, 1, output)
        self.assertIn(f"ERROR: could not remove {self.work}", output)
        self.assertIn("release checks: FAIL (cleanup failed)", output)
        self.assertTrue((self.logs / "a.log").exists())

    def test_step_failure_is_still_reported_with_cleanup_problems(self):
        self.require_locking()
        status, output = self.run_steps({"a": "echo broken; exit 3", "b": f"{DETACHED_SLEEP}\n{LOCKED_DIR}"})
        self.assertEqual(status, 1, output)
        self.assertIn("a: exit=3", output)
        self.assertIn("--- a failed; last lines of", output)
        self.assertIn("broken", output)
        self.assertIn("WARNING: killed processes of this run", output)
        self.assertIn("ERROR: could not remove", output)
        self.assertIn("release checks: FAIL", output)

    def test_failing_step_keeps_logs_without_cleanup_problems(self):
        status, output = self.run_steps({"a": "exit 2"})
        self.assertEqual(status, 1, output)
        self.assertIn("release checks: FAIL wall=", output)
        self.assertFalse(self.work.exists())
        self.assertEqual((self.logs / "a.exit").read_text().strip(), "2")


class RemoveTreeTest(Fixture):
    """remove_tree with the rmtree of Python before 3.12 and of 3.12+.

    Both run on any Python, so the interpreter running these tests does not
    decide which form is covered. The fakes keep the real signatures: passing a
    keyword the version lacks raises TypeError, as the real rmtree does.
    """

    def remove(self, rmtree):
        target = self.work / "tree"
        (target / "inner").mkdir(parents=True)
        output = io.StringIO()
        with mock.patch.object(release.shutil, "rmtree", rmtree), contextlib.redirect_stdout(output):
            removed = release.remove_tree(target)
        return removed, output.getvalue(), target

    def test_rmtree_before_3_12_reports_through_onerror(self):
        def rmtree(path, ignore_errors=False, onerror=None):
            try:
                raise PermissionError(13, "Permission denied", str(path / "inner"))
            except PermissionError:
                onerror(os.rmdir, str(path / "inner"), sys.exc_info())

        removed, output, target = self.remove(rmtree)
        self.assertFalse(removed)
        self.assertIn(f"ERROR: could not remove {target} (1 entries failed; first: {target / 'inner'}: "
                      f"[Errno 13] Permission denied: '{target / 'inner'}')", output)

    def test_rmtree_since_3_12_reports_through_onexc(self):
        def rmtree(path, ignore_errors=False, onerror=None, *, onexc=None, dir_fd=None):
            self.assertIsNone(onerror, "onerror is deprecated where onexc exists")
            onexc(os.rmdir, str(path / "inner"), PermissionError(13, "Permission denied", str(path / "inner")))

        removed, output, target = self.remove(rmtree)
        self.assertFalse(removed)
        self.assertIn(f"ERROR: could not remove {target} (1 entries failed; first: {target / 'inner'}: "
                      f"[Errno 13] Permission denied: '{target / 'inner'}')", output)

    def test_type_error_from_rmtree_is_not_swallowed(self):
        def rmtree(path, ignore_errors=False, onerror=None):
            raise TypeError("broken rmtree")

        with self.assertRaisesRegex(TypeError, "broken rmtree"):
            self.remove(rmtree)


HARNESS = """
import importlib.util, json, os, sys
from pathlib import Path
spec = importlib.util.spec_from_file_location("test_release", sys.argv[1])
release = importlib.util.module_from_spec(spec)
spec.loader.exec_module(release)
signals = release.catch_signals()
bodies = json.loads(sys.argv[4])
raise SystemExit(release.run(bodies, dict(os.environ), Path(sys.argv[2]), Path(sys.argv[3]), signals))
"""


class CancelTest(Fixture):
    def start(self, bodies):
        """Start the entry's run() in a child process; returns the process."""
        # Every process of this child carries the tag, so a test that times out
        # can still remove all of them, steps included.
        tag = os.urandom(8).hex()
        process = subprocess.Popen(
            [sys.executable, "-B", "-c", HARNESS, str(SCRIPT), str(self.logs), str(self.work), json.dumps(bodies)],
            stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, start_new_session=True,
            env=dict(os.environ, TEST_RELEASE_HARNESS=tag))
        self.addCleanup(process.stdout.close)
        self.addCleanup(kill_tagged, tag)
        return process

    def finish(self, process, output):
        try:
            rest, _ = process.communicate(timeout=60)
        except subprocess.TimeoutExpired:
            self.fail("the run did not end within 60s after the signal:\n" + output)
        output += rest
        self.kill_later(output)
        return process.returncode, output

    def cancel(self, signum, bodies):
        process = self.start(bodies)
        lines = []
        for line in process.stdout:
            lines.append(line)
            if len(lines) == len(bodies):
                break
        # Let every step get past its first command before the signal.
        deadline = time.monotonic() + 10
        while time.monotonic() < deadline and not all(
                (self.logs / f"{name}.log").exists() and (self.logs / f"{name}.log").read_text().startswith("ready")
                for name in bodies):
            time.sleep(0.05)
        os.kill(process.pid, signum)
        return self.finish(process, "".join(lines))

    def test_sigterm_while_running(self):
        started = time.monotonic()
        status, output = self.cancel(signal.SIGTERM, {
            "a": "echo ready; sleep 60",
            "b": f"{DETACHED_SLEEP}\necho ready; sleep 60",
        })
        self.assertEqual(status, 143, output)
        # The steps end on the forwarded SIGTERM, well within the grace period.
        self.assertLess(time.monotonic() - started, 15, output)
        self.assertNotIn("still running after SIGTERM", output)
        self.assertIn("SIGTERM: stopping the running steps", output)
        self.assertIn("release checks: CANCELLED (SIGTERM) wall=", output)
        self.assertFalse(self.work.exists(), output)
        self.assertTrue((self.logs / "a.log").exists())
        self.assertTrue(pids(output), "the detached sleep is reclaimed and listed")
        for pid in pids(output):
            self.assertFalse(alive(pid), output)

    def test_sigint_with_cleanup_failure_keeps_exit_code(self):
        self.require_locking()
        status, output = self.cancel(signal.SIGINT, {"a": f"{LOCKED_DIR}\necho ready; sleep 60"})
        self.assertEqual(status, 130, output)
        self.assertIn(f"ERROR: could not remove {self.work}", output)
        self.assertIn("release checks: CANCELLED (SIGINT); cleanup failed", output)
        self.assertTrue((self.logs / "a.log").exists())

    def test_step_that_ignores_sigterm_is_killed_on_a_second_signal(self):
        bodies = {"a": "trap '' TERM; echo ready; while :; do sleep 0.1; done"}
        status, output = self.cancel_twice(signal.SIGTERM, bodies)
        self.assertEqual(status, 143, output)
        self.assertIn("a: still running after SIGTERM; killing its process group", output)
        self.assertIn("release checks: CANCELLED (SIGTERM)", output)
        self.assertFalse(self.work.exists(), output)

    def cancel_twice(self, signum, bodies):
        process = self.start(bodies)
        first = process.stdout.readline()
        deadline = time.monotonic() + 10
        while time.monotonic() < deadline and not (
                (self.logs / "a.log").exists() and (self.logs / "a.log").read_text().startswith("ready")):
            time.sleep(0.05)
        started = time.monotonic()
        os.kill(process.pid, signum)
        line = process.stdout.readline()  # "SIGTERM: stopping the running steps"
        time.sleep(0.5)
        os.kill(process.pid, signum)
        status, output = self.finish(process, first + line)
        self.assertLess(time.monotonic() - started, 10, "the second signal must not wait out the grace period")
        return status, output


if __name__ == "__main__":
    unittest.main()
