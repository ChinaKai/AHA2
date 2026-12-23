import test from "node:test";
import assert from "node:assert/strict";
import {readFileSync} from "node:fs";
import {resolve} from "node:path";

const source = readFileSync(resolve(import.meta.dirname, "..", "build", "hardware_terminal.js"), "utf8");

// The mobile input covers xterm and forwards only text, Enter and Backspace, so
// a touch-capable desktop must not get it: it would lose Tab, arrows, Ctrl+C
// and mouse selection.
test("the terminal switches to the mobile input only when touch is the primary input", () => {
  assert.match(source, /const touchInput = touchIsPrimaryInput\(pointerEnvironment\(\)\);/);
  assert.doesNotMatch(source, /maxTouchPoints/);
  assert.match(source, /from "\.\/ui_helpers\.js\?v=[0-9a-f]{12}"/);
});
