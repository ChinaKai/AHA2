import test from "node:test";
import assert from "node:assert/strict";
import {readFileSync} from "node:fs";
import {resolve} from "node:path";
import {pathToFileURL} from "node:url";

const root = resolve(import.meta.dirname, "..");
const {composerEnterSubmits, pointerEnvironment} = await import(pathToFileURL(resolve(root, "build", "ui_helpers.js")));

const enter = {key: "Enter", shiftKey: false, ctrlKey: false, metaKey: false, altKey: false};
const desktop = {coarse: false, fine: true, maxTouchPoints: 0};
const touchDesktop = {coarse: false, fine: true, maxTouchPoints: 10};

test("composer Enter truth table: width, primary pointer and touch points", () => {
  // width, coarse, fine, maxTouchPoints, Enter submits
  const table = [
    [1280, false, true, 0, true], // desktop with mouse
    [1280, false, true, 10, true], // touch-screen PC driven by mouse and keyboard
    [1280, true, false, 5, false], // tablet
    [1280, true, false, 0, false],
    [1280, true, true, 5, false], // coarse wins over fine
    [1280, true, true, 0, false],
    [1280, false, false, 5, false], // touch points without a fine pointer
    [1280, false, false, 0, true],
    [760, false, true, 0, false], // narrow window or phone, whatever the pointer
    [760, false, true, 10, false],
    [760, true, false, 5, false],
    [760, true, false, 0, false],
    [760, true, true, 5, false],
    [760, true, true, 0, false],
    [760, false, false, 5, false],
    [760, false, false, 0, false],
    [761, false, true, 10, true], // just above the narrow breakpoint
  ];
  for (const [width, coarse, fine, maxTouchPoints, submits] of table) {
    assert.equal(composerEnterSubmits(enter, width, {coarse, fine, maxTouchPoints}), submits,
      JSON.stringify({width, coarse, fine, maxTouchPoints}));
  }
});

test("modified Enter and other keys never submit on a desktop", () => {
  for (const pointer of [desktop, touchDesktop]) {
    for (const modifier of ["shiftKey", "ctrlKey", "metaKey", "altKey"]) {
      assert.equal(composerEnterSubmits({...enter, [modifier]: true}, 1280, pointer), false, modifier);
    }
    assert.equal(composerEnterSubmits({...enter, key: "a"}, 1280, pointer), false);
  }
});

test("pointer environment reads the primary pointer and touch points", t => {
  const saved = ["window", "navigator"].map(name => [name, Object.getOwnPropertyDescriptor(globalThis, name)]);
  t.after(() => {
    for (const [name, descriptor] of saved) {
      if (descriptor) Object.defineProperty(globalThis, name, descriptor);
      else delete globalThis[name];
    }
  });
  const define = (name, value) => Object.defineProperty(globalThis, name, {configurable: true, value});
  define("navigator", {maxTouchPoints: 10});
  define("window", {matchMedia: query => ({matches: query === "(pointer: fine)"})});
  assert.deepEqual(pointerEnvironment(), touchDesktop);
  define("window", {matchMedia: query => ({matches: query === "(pointer: coarse)"})});
  assert.deepEqual(pointerEnvironment(), {coarse: true, fine: false, maxTouchPoints: 10});
});

test("the composer keydown handler skips IME composition before deciding on Enter", () => {
  const app = readFileSync(resolve(root, "build", "app.js"), "utf8");
  assert.match(app, /if \(event\.isComposing \|\| event\.keyCode === 229\) return;(?:(?!addEventListener)[\s\S])*?composerEnterSubmits\(event, layoutViewportWidth\(\), pointerEnvironment\(\)\)/);
  assert.doesNotMatch(app, /maxTouchPoints/);
});
