import test from "node:test";
import assert from "node:assert/strict";
import {browserExecutable, launchBrowser} from "./browsers.mjs";

test("finds the three brands independently on each platform", () => {
  for (const [platform, kind, expected] of [
    ["win32", "edge", "C:\\Program Files (x86)\\Microsoft\\Edge\\Application\\msedge.exe"],
    ["win32", "chrome", "C:\\Program Files\\Google\\Chrome\\Application\\chrome.exe"],
    ["win32", "chromium", "C:\\Program Files\\Chromium\\Application\\chrome.exe"],
    ["linux", "edge", "/opt/microsoft/msedge/msedge"], ["linux", "chrome", "/usr/bin/google-chrome"],
    ["linux", "chromium", "/usr/bin/chromium"],
    ["darwin", "edge", "/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge"],
    ["darwin", "chrome", "/Users/test/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"],
    ["darwin", "chromium", "/Applications/Chromium.app/Contents/MacOS/Chromium"],
  ]) {
    assert.equal(browserExecutable(kind, {platform, env: {}, home: "/Users/test",
      usable: file => file === expected}), expected);
  }
  assert.equal(browserExecutable("chrome", {platform: "win32", env: {PATH: "D:\\Portable"},
    usable: file => file === "D:\\Portable\\chrome.exe"}), "");
  assert.equal(browserExecutable("chrome", {platform: "linux", env: {AHA2_CHROME_PATH: "/missing"},
    usable: file => file === "/usr/bin/google-chrome"}), "");
  assert.equal(browserExecutable("chrome", {platform: "linux", env: {AHA2_CHROME_PATH: "/private/chrome"},
    usable: () => true}), "/private/chrome");
});

test("falls back only for a missing display, preserves the browser and enables Linux sandbox", async () => {
  const calls = [];
  const chromium = {async launchPersistentContext(_, opts) {
    calls.push(opts);
    if (!opts.headless) throw new Error("Missing X server or $DISPLAY");
    return {};
  }};
  const options = {args: [], executablePath: "/test/chrome"};
  const result = await launchBrowser(chromium, "/profile", options, true, "linux");
  assert.equal(result.displayMode, "headless");
  assert.deepEqual(calls.map(c => [c.executablePath, c.headless, c.chromiumSandbox]), [
    ["/test/chrome", false, true], ["/test/chrome", true, true]]);
  assert.deepEqual(calls[1].viewport, {width: 1280, height: 800});
  assert.equal(calls[1].env.DISPLAY, undefined);
  assert.equal(calls[1].env.WAYLAND_DISPLAY, undefined);
  assert.deepEqual(calls[1].ignoreDefaultArgs, ["--headless"]);
  assert.deepEqual(calls[1].args, ["--headless=new"]);
  let attempts = 0;
  await assert.rejects(launchBrowser({launchPersistentContext() {
    attempts++; throw Error("No usable sandbox");
  }}, "/profile", options, true, "linux"), /sandbox/);
  assert.equal(attempts, 1);
});

test("Task launch starts without a window and keeps the Profile, pipe and Linux sandbox", async () => {
  const calls = [];
  const chromium = {launchPersistentContext(directory, options) {
    calls.push(options);
    return {};
  }};
  const options = {autoOpen: true, args: ["--disable-features=msEdgeSidebar,msDownloadsHub"]};
  for (const headed of [true, false]) {
    await launchBrowser(chromium, "/profile", options, headed, "linux");
    const launch = calls.at(-1);
    assert.equal(launch.ignoreDefaultArgs, true);
    assert.equal(launch.chromiumSandbox, true);
    for (const flag of ["--no-startup-window", "--remote-debugging-pipe", "--user-data-dir=/profile", options.args[0]]) {
      assert.ok(launch.args.includes(flag));
    }
    assert.equal(launch.args.includes("--headless=new"), !headed);
    assert.ok(!launch.args.some(arg => arg === "--no-sandbox" || arg.startsWith("--remote-debugging-port")));
  }
});
