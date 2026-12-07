import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest


SCRIPT = Path(__file__).with_name("build-release-notes.py").resolve()
BILINGUAL = "## 中文\n\n- 修复任务列表\n\n## English\n\n- Fix the task list\n"


class ReleaseNotesTest(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory(dir=os.environ.get("AHA2_SCRATCH_DIR"))
        self.addCleanup(temp.cleanup)
        self.repo = Path(temp.name)
        self.script = self.repo / "scripts" / SCRIPT.name
        self.script.parent.mkdir()
        shutil.copyfile(SCRIPT, self.script)
        self.git("init", "--quiet", "--initial-branch=main")
        self.git("config", "user.name", "Release test")
        self.git("config", "user.email", "release-test@example.invalid")
        self.git("config", "commit.gpgSign", "false")
        self.git("config", "tag.gpgSign", "false")

    def git(self, *args):
        subprocess.run(["git", *args], cwd=self.repo, check=True, capture_output=True)

    def commit(self, subject, body=None):
        args = ["commit", "--allow-empty", "-m", subject]
        if body:
            args += ["-m", body]
        self.git(*args)

    def annotate(self, body):
        # Git's default tag cleanup strips Markdown headings as comments.
        self.git("tag", "-f", "-a", "--cleanup=verbatim", "v1.2.0", "-m", "Release title", "-m", body)

    def write_notes(self, content):
        path = self.repo / "docs" / "releases" / "v1.2.0.md"
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(content, encoding="utf-8")

    def run_notes(self, tag="v1.2.0", script=None):
        return subprocess.run(
            [sys.executable, script or self.script, tag],
            cwd=self.repo, capture_output=True, encoding="utf-8",
        )

    def test_repository_notes_take_precedence(self):
        self.commit("Fix a different problem")
        self.annotate(BILINGUAL.replace("Fix", "Update"))
        self.write_notes(BILINGUAL)
        result = self.run_notes()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout, BILINGUAL)

    def test_incomplete_repository_notes_fail_instead_of_falling_back(self):
        self.commit("Fix a different problem")
        self.annotate(BILINGUAL)
        for content, missing in [
            ("## English\n\n- Fix the task list\n", "中文"),
            ("## 中文\n\n- 修复任务列表\n", "English"),
            (BILINGUAL.replace("- 修复任务列表", "<!-- add details here -->"), "中文"),
            (BILINGUAL.replace("- Fix the task list", "~~~\nnot visible\n~~~"), "English"),
        ]:
            with self.subTest(missing=missing, content=content):
                self.write_notes(content)
                result = self.run_notes()
                self.assertEqual(result.returncode, 1)
                self.assertIn(f"'## {missing}'", result.stderr)
                self.assertEqual(result.stdout, "")

    def test_repository_notes_reject_noise_and_placeholders(self):
        for content in (
            "## New Contributors", "**Full Changelog**: compare", "- TODO: fill me",
            "<!-- 待补充 -->", "- [placeholder]", "- （待填写）",
        ):
            with self.subTest(content=content):
                self.write_notes(BILINGUAL + "\n" + content)
                result = self.run_notes()
                self.assertEqual(result.returncode, 1)
                self.assertIn("docs/releases/v1.2.0.md", result.stderr)
                self.assertEqual(result.stdout, "")

    def test_annotated_tag_body_is_used_and_validated(self):
        self.commit("Fix a different problem")
        for content, expected in [(BILINGUAL, 0), (BILINGUAL + "\n## New Contributors\n", 1)]:
            with self.subTest(expected=expected):
                self.annotate(content)
                result = self.run_notes()
                self.assertEqual(result.returncode, expected, result.stderr)
                self.assertEqual(result.stdout, BILINGUAL if expected == 0 else "")

    def test_commit_fallback_uses_previous_reachable_stable_tag_and_splits_languages(self):
        self.commit("Already released")
        self.git("tag", "v1.1.0")
        self.git("switch", "-c", "unrelated")
        self.commit("Unrelated history")
        self.git("tag", "v1.1.9")
        self.git("switch", "main")
        self.commit("Fix the task list")
        self.git("tag", "v1.2.0-rc.1")
        self.commit("修复 Windows任务的附件上传")
        self.commit("New Contributors: legacy metadata")
        self.commit("Full Changelog: legacy metadata")
        self.commit("diff --git a/log b/log")
        self.annotate("## English\n\nEnglish-only tag text")
        self.commit("After the tagged release")

        result = self.run_notes()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout, "## 中文\n\n- 修复 Windows任务的附件上传\n\n## English\n\n- Fix the task list\n")

    def test_single_language_fallback_keeps_only_languages_with_commits(self):
        for subject, heading, tag in [
            ("Fix the task list", "English", "v1.0.0"),
            ("修复任务列表", "中文", "v1.2.0"),
        ]:
            with self.subTest(heading=heading):
                self.commit(subject, BILINGUAL)
                self.git("tag", tag)
                result = self.run_notes(tag)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(result.stdout, f"## {heading}\n\n- {subject}\n")

    def test_v0_5_647_repository_notes_are_ready_before_tagging(self):
        result = self.run_notes("v0.5.647", script=SCRIPT)
        expected = SCRIPT.parents[1] / "docs" / "releases" / "v0.5.647.md"
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout, expected.read_text(encoding="utf-8"))


if __name__ == "__main__":
    unittest.main()
