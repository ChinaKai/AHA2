#!/usr/bin/env python3
"""Print the release notes for a tag, using the checked-out repository."""

import argparse
from pathlib import Path
import re
import subprocess
import sys
import unicodedata


ROOT = Path(__file__).resolve().parents[1]
LANGUAGES = ("中文", "English")
VERSION = re.compile(r"v(\d+)\.(\d+)\.(\d+)")
NOISE = re.compile(
    r"\b(?:full changelog|new contributors)\b|完整(?:更新|变更)日志"
    r"|https://github\.com/ChinaKai/AHA2/compare/",
    re.IGNORECASE,
)
PLACEHOLDER = re.compile(
    r"^(?:(?:TODO|TBD|FIXME|TBA|placeholder)(?:\b|$)|待补充|待填写|待翻译|占位符"
    r"|(?:add|insert|write) (?:your |the )?(?:(?:Chinese|English) )?(?:release notes|changelog)"
    r"|(?:请)?(?:在此|此处)(?:添加|填写|撰写).*(?:说明|日志)"
    r"|(?:中文|英文)(?:发布|更新)说明$|(?:Chinese|English) release notes$"
    r"|\{\{.+\}\}$|\.{3,}$|…+$)",
    re.IGNORECASE,
)
HEADING = re.compile(r"^(#{1,6})\s+(.+?)\s*#*$")
DIFF = re.compile(r"^(?:diff --git |@@ |Index: )")
COMMENT = re.compile(r"<!--.*?-->", re.DOTALL)
TAG_SIGNATURE = re.compile(r"^-----BEGIN (?:PGP SIGNATURE|PGP MESSAGE|SIGNED MESSAGE|SSH SIGNATURE)-----", re.MULTILINE)


def git(*args):
    return subprocess.check_output(["git", *args], cwd=ROOT, encoding="utf-8")


def nonempty_sections(body):
    counts = dict.fromkeys(LANGUAGES, 0)
    nonempty = set()
    language = None
    fence = ""
    diff = False
    for line in body.splitlines():
        line = line.strip()
        delimiter = re.match(r"^(?:`{3,}|~{3,})", line)
        if delimiter:
            marker = delimiter[0]
            if not fence:
                fence = marker
            elif marker[0] == fence[0] and len(marker) >= len(fence):
                fence = ""
            continue
        if fence:
            continue
        heading = HEADING.fullmatch(line)
        if heading:
            diff = False
            level, title = heading.groups()
            if level == "##" and title in counts:
                language = title
                counts[language] += 1
            elif len(level) <= 2:
                language = None
            continue
        diff = diff or bool(DIFF.match(line))
        if language and not diff and re.search(r"\w", line):
            nonempty.add(language)
    return counts, nonempty


def validate_notes(body, source):
    if NOISE.search(body):
        raise ValueError(f"{source}: remove GitHub-generated release metadata")
    for line in body.replace("<!--", "\n").replace("-->", "\n").splitlines():
        if PLACEHOLDER.match(line.strip(" \t-*+_#<>[]()（）【】")):
            raise ValueError(f"{source}: remove template placeholders")
    body = COMMENT.sub("", body).strip()
    counts, nonempty = nonempty_sections(body)
    for language in LANGUAGES:
        if counts[language] != 1 or language not in nonempty:
            raise ValueError(f"{source}: expected exactly one non-empty '## {language}' section")
    return body + "\n"


def previous_release(target, tag):
    version = VERSION.match(tag)
    upper = tuple(map(int, version.groups())) if version else None
    for candidate in git("tag", "--merged", target, "--sort=-version:refname", "--list", "v*").splitlines():
        stable = VERSION.fullmatch(candidate)
        if stable and (upper is None or tuple(map(int, stable.groups())) < upper):
            candidate_target = git("rev-parse", "--verify", f"refs/tags/{candidate}^{{commit}}").strip()
            if candidate_target != target:
                return candidate
    return None


def commit_notes(tag):
    target = git("rev-parse", "--verify", f"refs/tags/{tag}^{{commit}}").strip()
    previous = previous_release(target, tag)
    revision = f"refs/tags/{previous}..{target}" if previous else target
    sections = {language: [] for language in LANGUAGES}
    for subject in git("log", "--no-merges", "--pretty=format:%s", revision).splitlines():
        subject = subject.strip()
        if not re.search(r"\w", subject) or NOISE.search(subject) or DIFF.match(subject):
            continue
        has_han = any(
            char == "〇" or unicodedata.name(char, "").startswith(
                ("CJK UNIFIED IDEOGRAPH", "CJK COMPATIBILITY IDEOGRAPH")
            )
            for char in subject
        )
        language = "中文" if has_han else "English"
        sections[language].append(f"- {subject}")
    body = "\n\n".join(
        f"## {language}\n\n" + "\n".join(entries) for language, entries in sections.items() if entries
    )
    return body + "\n" if body else ""


def annotated_notes(ref):
    if git("cat-file", "-t", ref).strip() != "tag":
        return ""
    _, _, message = git("cat-file", "tag", ref).partition("\n\n")
    signatures = list(TAG_SIGNATURE.finditer(message))
    if signatures:
        message = message[:signatures[-1].start()]
    message = message.lstrip()
    heading = HEADING.fullmatch(message.partition("\n")[0].strip())
    if heading and heading[1] == "##" and heading[2] in LANGUAGES:
        return message
    return message.partition("\n\n")[2]


def build_notes(tag):
    path = ROOT / "docs" / "releases" / f"{tag}.md"
    if path.exists():
        return validate_notes(path.read_text(encoding="utf-8"), f"docs/releases/{tag}.md")

    body = annotated_notes(f"refs/tags/{tag}")
    if nonempty_sections(COMMENT.sub("", body))[1] == set(LANGUAGES):
        return validate_notes(body, f"annotated tag {tag}")
    return commit_notes(tag)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("tag", help="Release tag, e.g. v0.5.647")
    args = parser.parse_args()
    if not re.fullmatch(r"v[A-Za-z0-9][A-Za-z0-9._+-]*", args.tag):
        parser.error("expected a v-prefixed release tag")
    try:
        notes = build_notes(args.tag)
        if not notes.strip():
            raise ValueError(f"{args.tag}: no usable release notes or commit subjects")
        sys.stdout.buffer.write(notes.encode("utf-8"))
    except (OSError, ValueError, subprocess.CalledProcessError) as error:
        parser.exit(1, f"{parser.prog}: {error}\n")


if __name__ == "__main__":
    main()
