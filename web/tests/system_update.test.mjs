import assert from "node:assert/strict";
import {readFile} from "node:fs/promises";
import test from "node:test";
import {localizedNotes} from "../build/system_update.js";

test("v0.5.647 release notes select the matching language", async () => {
  const body = await readFile(new URL("../../docs/releases/v0.5.647.md", import.meta.url), "utf8");
  const [chinese, english] = body.split(/^## (?:中文|English)\s*$/m).slice(1).map(section => section.trim());
  assert.match(chinese, /高级设置/);
  assert.match(english, /Advanced settings/);
  assert.equal(localizedNotes(body, "zh-CN"), chinese);
  assert.equal(localizedNotes(body, "en-US"), english);
});

test("commit fallback notes do not fill in a missing language", () => {
  assert.equal(localizedNotes("## English\n\n- Fix the task list", "zh-CN"), "");
  assert.equal(localizedNotes("## 中文\n\n- 修复任务列表", "en-US"), "");
});

test("historical notes skip contributors until the next heading", () => {
  const body = [
    "## What's Changed",
    "- Fix the task list",
    "## nEw CoNtRiBuToRs ##",
    "- @octocat made their first contribution",
    "~~~markdown",
    "## Still inside the contributors section",
    "~~~",
    "- @another-contributor",
    "### Other changes",
    "- Fix account selection",
    "",
    "**Full Changelog**: https://github.com/ChinaKai/AHA2/compare/v0.5.608...v0.5.617",
  ].join("\r\n");
  assert.equal(localizedNotes(body, "en-US"), [
    "## What's Changed",
    "- Fix the task list",
    "### Other changes",
    "- Fix account selection",
  ].join("\n"));
  assert.equal(localizedNotes(body, "zh-CN"), "");
  assert.equal(localizedNotes("## New Contributors\n- @octocat", "en-US"), "");
});
