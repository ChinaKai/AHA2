import assert from "node:assert/strict";
import test from "node:test";
import {formatDateTime} from "../build/date_time.js";
import {markdownSummary} from "../build/markdown.js";
import {matchesHardwareResource} from "../build/hardware_resources.js";

test("task summaries preserve text while removing Markdown and link targets", () => {
  assert.equal(markdownSummary("## Setup\n- **Ready** with `UART` and [logs](https://example.test/a)\n> Next"), "Setup Ready with UART and logs Next");
  assert.equal(markdownSummary("Use AUDIT_ID and C++"), "Use AUDIT_ID and C++");
  assert.equal(markdownSummary(""), "");
});

test("task summaries preserve identifiers, file paths, and globs", () => {
  for (const text of [
    "task_count / active_task_count",
    "internal/httpapi/hardware_handlers.go、web/src/hardware_resources.ts",
    "aha/task_852f55db86ca5708c9dc 检查 pet_desk.browser.mjs",
    "AHA2_SCRATCH_DIR",
    "web/tests/*.browser.mjs 和 web/tests/*.test.mjs",
    "*.mjs and **/*.ts",
  ]) {
    assert.equal(markdownSummary(text), text);
  }
  assert.equal(
    markdownSummary("**加粗**、*斜体*、_斜体_、~~过时~~。检查 **hardware_handlers.go** 和 web/tests/*.test.mjs"),
    "加粗、斜体、斜体、过时。检查 hardware_handlers.go 和 web/tests/*.test.mjs",
  );
});

test("timestamps display local time at the chosen precision", () => {
  const local = new Date(2026, 11, 2, 1, 2, 3, 456);
  assert.equal(formatDateTime(local.toISOString()), "2026-12-02 01:02:03");
  assert.equal(formatDateTime(local, "minute"), "2026-12-02 01:02");
  assert.equal(formatDateTime(local, "clock"), "01:02");
  assert.equal(formatDateTime("2026-12-02T01:57:52.0938287Z"), formatDateTime("2026-12-02T02:57:52.093+01:00"));
  assert.equal(formatDateTime("0001-01-01T00:00:00Z"), "");
  assert.equal(formatDateTime("invalid"), "");
});

test("hardware search intersects text with enabled transport", () => {
  const combined = {id: "board-1", description: "Control Board", notes: "Bench two", mode: "both",
    serial: {device: "/dev/ttyUSB1"}, network: {host: "bench.example", protocol: "ssh"}};
  assert.ok(matchesHardwareResource(combined, "BOARD-1 Two", "serial"));
  assert.ok(matchesHardwareResource(combined, "control bench.example", "ssh"));
  assert.equal(matchesHardwareResource(combined, "board", "adb"), false);
  assert.equal(matchesHardwareResource({...combined, mode: "serial"}, "", "ssh"), false);
  assert.equal(matchesHardwareResource(combined, "absent", ""), false);
});
