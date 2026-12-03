import base64
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch

from internal.app import task_workspace_viewer_remote as worker


class WorkspaceViewerRemoteGitTest(unittest.TestCase):
    @unittest.skipUnless(shutil.which("git") and os.name == "posix", "requires Git on POSIX")
    def test_worktree_uses_each_submodule_git_directory(self):
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            upstream, main, linked = (root / name for name in ("upstream", "main", "linked"))
            env = dict(worker.git_environment(), GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL=os.devnull,
                       GIT_AUTHOR_NAME="Viewer", GIT_AUTHOR_EMAIL="viewer@example.test",
                       GIT_COMMITTER_NAME="Viewer", GIT_COMMITTER_EMAIL="viewer@example.test")

            def git(directory, *args):
                result = subprocess.run(["git", "-C", directory, *args], env=env,
                                        check=True, capture_output=True, text=True)
                return result.stdout.strip()

            for repo in (upstream, main):
                repo.mkdir()
                git(repo, "init", "-b", "main")
            (upstream / "source.txt").write_text("Original\n")
            git(upstream, "add", "source.txt")
            git(upstream, "commit", "-m", "Child history")
            child_head = git(upstream, "rev-parse", "HEAD")
            (main / "parent.txt").write_text("Parent data\n")
            git(main, "add", "parent.txt")
            for child in ("application", "cellfdk"):
                git(main, "-c", "protocol.file.allow=always", "submodule", "add", str(upstream), child)
            git(main, "commit", "-m", "Parent history")
            git(main, "worktree", "add", "--detach", str(linked), "HEAD")
            git(linked, "-c", "protocol.file.allow=always", "submodule", "update", "--init", "cellfdk")
            git(linked, "clone", str(upstream), "application")
            self.assertTrue((linked / "application/.git").is_dir())
            marker = linked / "cellfdk/.git"
            target = (marker.parent / marker.read_text().removeprefix("gitdir: ").strip()).resolve()
            self.assertIn(Path(git(linked, "rev-parse", "--absolute-git-dir")) / "modules", target.parents)
            git(linked / "application", "checkout", "-b", "feature")
            (linked / "application/source.txt").write_text("Changed\n")
            (linked / "cellfdk/new.txt").write_text("Untracked\n")

            def request(op, **args):
                req = {"root": str(main), "op": op, "checkout": {"dir": str(linked), "common": str(main / ".git")}}
                result = subprocess.run([sys.executable, "-I", worker.__file__],
                                        input=json.dumps({**req, **args}), env=env,
                                        check=True, capture_output=True, text=True)
                result = json.loads(base64.b64decode(result.stdout))
                self.assertNotIn("error", result)
                return result

            repos = request("repositories", probe_dirty=True)["repositories"]
            self.assertEqual([(repo["id"], repo["head"], repo.get("dirty", False)) for repo in repos[1:]],
                             [("application", child_head, True), ("cellfdk", child_head, True)])
            for child, header, change in (("application", b"# branch.head feature", b"source.txt\x00"),
                                          ("cellfdk", b"# branch.head (detached)", b"? new.txt\x00")):
                with self.subTest(child=child):
                    status = request("git", repo=child, limit=4096, args=[
                        "--work-tree=.", "status", "--porcelain=v2", "-z", "--branch", "--ignore-submodules=all",
                    ])
                    self.assertEqual(status["exit"], 0)
                    output = base64.b64decode(status["data"])
                    self.assertIn(b"# branch.oid " + child_head.encode(), output)
                    self.assertIn(header, output)
                    self.assertIn(change, output)
                    self.assertNotIn(b"parent.txt", output)
                    history = request("git", repo=child, limit=4096, args=["log", "-1", "--format=%s"])
                    self.assertEqual(base64.b64decode(history["data"]), b"Child history\n")

    @patch.object(worker, "run_git_command", return_value=(b"", 0, False))
    def test_worker_honors_caller_timeout_and_keeps_the_existing_ceiling(self, run):
        request = {"args": ["for-each-ref", "--", "refs/remotes/origin/topic"], "limit": 8192}
        for timeout_ms, seconds in [(None, 12), (3500, 3.5), (15000, 12)]:
            with self.subTest(timeout_ms=timeout_ms):
                options = {"timeout_ms": timeout_ms} if timeout_ms is not None else {}
                worker.run_git({**request, **options}, ".git")
                argv, env, limit = run.call_args.args
                self.assertEqual(argv[-3:], request["args"])
                self.assertEqual(env["GIT_ALLOW_PROTOCOL"], "")
                self.assertEqual(env["GIT_OPTIONAL_LOCKS"], "0")
                self.assertEqual(limit, request["limit"])
                self.assertEqual(run.call_args.kwargs["timeout"], seconds)

    def test_killed_command_fails_and_budgeted_output_is_marked_truncated(self):
        data, exit_code, truncated = worker.run_git_command(
            [sys.executable, "-I", "-c", "import time; time.sleep(5)"], os.environ, 16, timeout=0.1,
        )
        self.assertEqual(data, b"")
        self.assertNotEqual(exit_code, 0)
        self.assertFalse(truncated)

        data, _, truncated = worker.run_git_command(
            [sys.executable, "-I", "-c", "print('a' * 100)"], os.environ, 16, timeout=5,
        )
        self.assertEqual(data, b"a" * 16)
        self.assertTrue(truncated)


if __name__ == "__main__":
    unittest.main()
