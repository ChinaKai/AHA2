import test from "node:test";
import assert from "node:assert/strict";
import {resolve} from "node:path";
import {pathToFileURL} from "node:url";

const root = resolve(import.meta.dirname, "..");
const moduleURL = pathToFileURL(resolve(root, "build/browser_task_panel.js"));
const panel = await import(moduleURL);

test("frame signatures distinguish changed previews and tolerate short frames", () => {
  const first = panel.browserFrameSignature(new Uint8Array([1, 2, 3, 4]));
  const second = panel.browserFrameSignature(new Uint8Array([1, 2, 3, 5]));
  assert.notEqual(first, second);
  assert.equal(panel.browserFrameSignature(new Uint8Array([1, 2, 3, 4])), first);
  assert.equal(panel.browserFrameSignature(new Uint8Array()), "0");
});

test("unchanged pages back off the frame rate without exceeding the cap", () => {
  let delay = panel.BROWSER_FRAME_MIN_DELAY_MS;
  const same = "10:1:2:3:4:5:6";
  for (let index = 0; index < 10; index++) {
    delay = panel.nextBrowserFrameDelay(same, same, delay);
  }
  assert.equal(delay, panel.BROWSER_FRAME_MAX_DELAY_MS);
  assert.ok(delay >= 1000, "an unchanged page should drop below 1 fps");
});

test("a changed page returns to the live frame rate immediately", () => {
  const delay = panel.nextBrowserFrameDelay("10:1:2:3:4:5:6", "10:1:2:9:4:5:6", panel.BROWSER_FRAME_MAX_DELAY_MS);
  assert.equal(delay, panel.BROWSER_FRAME_MIN_DELAY_MS);
  assert.equal(panel.nextBrowserFrameDelay("", "10:1:2:3:4:5:6", panel.BROWSER_FRAME_MAX_DELAY_MS), panel.BROWSER_FRAME_MIN_DELAY_MS);
});

test("bookmark folder labels keep only the first level below the Edge bar root", () => {
  assert.equal(panel.browserBookmarkFolderLabel("收藏夹栏/Docs"), "Docs");
  assert.equal(panel.browserBookmarkFolderLabel("收藏夹栏/Docs/HUALAI"), "Docs");
  assert.equal(panel.browserBookmarkFolderLabel("收藏夹栏/Docs/蓝牙"), "Docs");
  assert.equal(panel.browserBookmarkFolderLabel("收藏夹/Bar"), "Bar");
  assert.equal(panel.browserBookmarkFolderLabel("收藏夹/工作/日报"), "工作");
  assert.equal(panel.browserBookmarkFolderLabel("Favorites/Work"), "Work");
  assert.equal(panel.browserBookmarkFolderLabel("favourites/work"), "work");
  assert.equal(panel.browserBookmarkFolderLabel(" 收藏夹栏 ／ Docs / HUALAI "), "Docs");
  assert.equal(panel.browserBookmarkFolderLabel("Bar"), "Bar");
  assert.equal(panel.browserBookmarkFolderLabel(""), "");
  // A bare root path is the bar itself, not a folder.
  assert.equal(panel.browserBookmarkFolderLabel("收藏夹栏"), "");
  assert.equal(panel.browserBookmarkFolderLabel("收藏夹"), "");
  assert.equal(panel.browserBookmarkFolderLabel("Favorites"), "");
  assert.equal(panel.browserBookmarkFolderLabel("favourites/"), "");
});

test("bookmarks group under one first-level folder without losing subfolder entries", () => {
  const grouped = panel.groupBookmarks([
    {title: "文档中心", url: "https://docs.example/", folder: "收藏夹栏/Docs"},
    {title: "HUALAI", url: "https://hualai.example/", folder: "收藏夹栏/Docs/HUALAI"},
    {title: "蓝牙", url: "https://bluetooth.example/", folder: "收藏夹栏/Docs/蓝牙"},
    {title: "Bar", url: "https://bar.example/", folder: "收藏夹/Bar"},
    {title: "未归档", url: "https://unfiled.example/", folder: ""},
    {title: "根目录直达", url: "https://root.example/", folder: "收藏夹栏"},
  ]);
  assert.deepEqual([...grouped].map(([folder, items]) => [folder, items.map(bookmark => bookmark.title)]), [
    ["Docs", ["文档中心", "HUALAI", "蓝牙"]],
    ["Bar", ["Bar"]],
    ["", ["未归档", "根目录直达"]],
  ]);
});

test("only bookmarks sitting on the bar root count as bookmark-bar level", () => {
  const bookmark = folder => ({title: "t", url: "https://x.example/", folder});
  for (const folder of ["", "收藏夹栏", "收藏夹", "Favorites", "favourites", "favourites/", " 收藏夹栏 ／ "]) {
    assert.equal(panel.isBookmarkBarLevel(bookmark(folder)), true, `"${folder}" is the bar itself`);
  }
  // Anything inside a first-level folder, or deeper, belongs to that folder.
  for (const folder of ["收藏夹栏/Work", "收藏夹/Work/网易邮箱", "收藏夹栏/Docs/HUALAI", "Bar", "收藏夹栏/Work/"]) {
    assert.equal(panel.isBookmarkBarLevel(bookmark(folder)), false, `"${folder}" is not on the bar`);
  }
});

test("the overflow menu lists hidden first-level folders plus bar-level urls only", () => {
  const bookmark = (folder, title) => ({title, url: `https://${title}.example/`, folder});
  const bookmarks = [
    bookmark("收藏夹栏", "根目录直达"),
    bookmark("收藏夹/", "另一根"),
    bookmark("收藏夹栏/Work", "Work 门户"),
    bookmark("收藏夹栏/Work/网易邮箱", "网易邮箱"),
    bookmark("收藏夹栏/Tools", "工具"),
  ];
  const hidden = panel.bookmarkOverflowEntries(bookmarks, ["Work"]);
  assert.deepEqual(hidden.folders.map(([folder, group]) => [folder, group.map(item => item.title)]), [
    ["Work", ["Work 门户", "网易邮箱"]],
  ], "a hidden first-level folder carries its whole subtree");
  assert.deepEqual(hidden.urls.map(item => item.title), ["根目录直达", "另一根"],
    "folder bookmarks never leak into the bar-level url list");

  // A visible folder must not be repeated in the overflow menu.
  const withVisible = panel.bookmarkOverflowEntries(bookmarks, ["Work"]);
  assert.equal(withVisible.folders.some(([folder]) => folder === "Tools"), false);

  // No hidden folder means no folder section at all - never a fallback that
  // turns the chevron into a second copy of the whole tree.
  const noneHidden = panel.bookmarkOverflowEntries(bookmarks, []);
  assert.deepEqual(noneHidden.folders, []);
  assert.deepEqual(noneHidden.urls.map(item => item.title), ["根目录直达", "另一根"]);

  assert.deepEqual(panel.bookmarkOverflowEntries([], []), {folders: [], urls: []});
});

test("tab selection follows a single real-window switch and leaves ambiguous windows alone", () => {
  const tabs = [
    {id: "a", active: false}, {id: "b", active: true},
  ];
  assert.equal(panel.browserFollowTabID(tabs, ""), "b");
  assert.equal(panel.browserFollowTabID(tabs, "a"), "b", "one active page wins");
  assert.equal(panel.browserFollowTabID(tabs, "a", false), "a", "manual selection is respected briefly");
  assert.equal(panel.browserFollowTabID([{id: "a", active: true}, {id: "b", active: true}], "a"), "a",
    "several active pages mean several windows; do not guess");
  assert.equal(panel.browserFollowTabID([{id: "a"}, {id: "b"}], "missing"), "a");
  assert.equal(panel.browserFollowTabID([], "a"), "");
});

test("one focused page wins over several active pages from other windows", () => {
  const tabs = [
    {id: "a", active: true, focused: false},
    {id: "b", active: true, focused: true},
  ];
  assert.equal(panel.browserFollowTabID(tabs, "a"), "b", "the foreground window wins");
  assert.equal(panel.browserFollowTabID(tabs, ""), "b");
  assert.equal(panel.browserFollowTabID(tabs, "a", false), "a", "manual selection is respected briefly");
});

test("a focused change moves the selection and the preview stream key", () => {
  const before = [
    {id: "a", active: true, focused: true},
    {id: "b", active: true, focused: false},
  ];
  const after = before.map(tab => ({...tab, focused: tab.id === "b"}));
  const next = panel.browserFollowTabID(after, "a");
  assert.equal(panel.browserFollowTabID(before, "a"), "a");
  assert.equal(next, "b", "selection follows the new foreground window");
  assert.notEqual(panel.browserPreviewStreamKey("browser_grant_1", "a"),
    panel.browserPreviewStreamKey("browser_grant_1", next),
    "a new tab id must start a new preview stream");
});

test("without a focused page the single active page still wins, ambiguity never guesses", () => {
  assert.equal(panel.browserFollowTabID([{id: "a", active: true}, {id: "b", active: false}], "b"), "a");
  assert.equal(panel.browserFollowTabID([{id: "a", active: true}, {id: "b", active: true}], "b"), "b",
    "several active pages without focus stay ambiguous");
});

test("several focused pages still fall back to the single active page", () => {
  // Review case: a and b are both focused, only b is active -> b wins.
  assert.equal(panel.browserFollowTabID([
    {id: "a", focused: true},
    {id: "b", focused: true, active: true},
  ], "a"), "b");
  // Several focused and several active is still ambiguous: keep the selection.
  assert.equal(panel.browserFollowTabID([
    {id: "a", focused: true, active: true},
    {id: "b", focused: true, active: true},
  ], "a"), "a");
  // Several focused with no active page cannot pick a window either.
  assert.equal(panel.browserFollowTabID([{id: "a", focused: true}, {id: "b", focused: true}], "b"), "b");
});

test("initial selection with multiple focused/active tabs prefers real business pages over browser-newtab", () => {
  const startURL = "https://aha2.invalid/browser-newtab";
  // Exact task_pet reproduction: [0] start page, [1] real page, [2] start page, all active & focused.
  assert.equal(panel.browserFollowTabID([
    {id: "t0", url: startURL, active: true, focused: true},
    {id: "t1", url: "https://app.example.com/dashboard", active: true, focused: true},
    {id: "t2", url: startURL, active: true, focused: true},
  ], ""), "t1");
  // If all tabs are start pages, pick the latest (last) one instead of stale tabs[0].
  assert.equal(panel.browserFollowTabID([
    {id: "t0", url: startURL, active: true, focused: true},
    {id: "t1", url: startURL, active: true, focused: true},
    {id: "t2", url: startURL, active: true, focused: true},
  ], ""), "t2");
  // Multiple active (no focused) tabs also prefer non-start-page business tabs.
  assert.equal(panel.browserFollowTabID([
    {id: "t0", url: startURL, active: true, focused: false},
    {id: "t1", url: "https://docs.example.com/spec", active: true, focused: false},
  ], ""), "t1");
  // Multiple focused real pages keep deterministic first-business-page fallback when no selection exists yet.
  assert.equal(panel.browserFollowTabID([
    {id: "t0", url: "https://a.example.com", active: true, focused: true},
    {id: "t1", url: "https://b.example.com", active: true, focused: true},
  ], ""), "t0");
});

test("browser task panel auto-activates once on 409/502 frame errors, recovers on manual retry, and pauses cleanly", async () => {
  const {readFile} = await import("node:fs/promises");
  const panelSource = await readFile(moduleURL, "utf8");
  const apiURL = new URL(panelSource.match(/from "(\.\/api\.js[^"]*)"/)[1], moduleURL);
  const {api} = await import(apiURL);
  const originals = Object.fromEntries(["window", "document", "HTMLElement", "Element", "URL", "requestAnimationFrame"]
    .map(key => [key, globalThis[key]]));
  const origTaskBrowser = api.taskBrowser;
  const origFrame = api.browserTabFrame;
  const origActivate = api.activateTaskBrowserTab;
  const origBookmarks = api.taskBrowserBookmarks;

  const timers = new Map();
  let timerID = 0;
  let blobSeq = 0;
  class FakeNode {
    constructor(id = "") {
      this.id = id;
      this.dataset = {};
      this.attributes = new Map();
      this.listeners = new Map();
      this.style = {};
      this.hidden = false;
      this.disabled = false;
      this.textContent = "";
      this.isConnected = true;
      this.children = new Map();
    }
    set innerHTML(html) {
      this._html = html;
      this.children.clear();
      for (const id of ["desktop-browser-frame", "desktop-browser-frame-empty", "desktop-browser-frame-empty-text",
        "desktop-browser-frame-activate", "desktop-browser-frame-status", "desktop-browser-control-status",
        "desktop-browser-control-hint", "desktop-browser-control-toggle", "desktop-browser-keyboard"]) {
        if (html.includes(`id="${id}"`)) this.children.set(`#${id}`, new FakeNode(id));
      }
    }
    get innerHTML() { return this._html || ""; }
    addEventListener(name, fn) {
      if (!this.listeners.has(name)) this.listeners.set(name, new Set());
      this.listeners.get(name).add(fn);
    }
    removeEventListener(name, fn) { this.listeners.get(name)?.delete(fn); }
    fire(name, event = {}) {
      for (const fn of [...(this.listeners.get(name) || [])]) fn({preventDefault() {}, stopPropagation() {}, target: this, ...event});
    }
    setAttribute(name, value) { this.attributes.set(name, String(value)); }
    getAttribute(name) { return this.attributes.get(name) ?? null; }
    removeAttribute(name) { this.attributes.delete(name); }
    closest(sel) { return sel === "#desktop-tool" ? this : null; }
    querySelector(sel) {
      if (this.children.has(sel)) return this.children.get(sel);
      for (const child of this.children.values()) {
        const nested = child.querySelector(sel);
        if (nested) return nested;
      }
      return null;
    }
    querySelectorAll() { return []; }
    getBoundingClientRect() { return {left: 0, top: 0, width: 400, height: 300, right: 400, bottom: 300}; }
  }

  const doc = new FakeNode("doc");
  doc.visibilityState = "visible";
  doc.activeElement = null;
  globalThis.document = doc;
  globalThis.HTMLElement = FakeNode;
  globalThis.Element = FakeNode;
  globalThis.requestAnimationFrame = () => 0;
  globalThis.URL = Object.assign(URL, {
    createObjectURL: () => `blob:test-${++blobSeq}`,
    revokeObjectURL: () => {},
  });
  globalThis.window = {
    setTimeout(fn) { const id = ++timerID; timers.set(id, fn); return id; },
    clearTimeout(id) { timers.delete(id); },
    addEventListener() {},
    removeEventListener() {},
    matchMedia: () => ({matches: false}),
  };

  const flush = async () => {
    for (let i = 0; i < 6; i++) await new Promise(resolve => setImmediate(resolve));
  };
  const tickTimers = () => {
    const callbacks = [...timers.values()];
    timers.clear();
    callbacks.forEach(fn => fn());
  };

  const grant = {id: "browser_grant_1", task_id: "t1", profile_id: "p1", status: "active", capabilities: ["snapshot", "interact"], session: {state: "ready"}};
  const tabs = [
    {id: "tab-0", url: "https://aha2.invalid/browser-newtab", title: "新标签页", origin: "owner", active: true, focused: true},
    {id: "tab-1", url: "https://work.example/app", title: "业务页", origin: "owner", active: true, focused: true},
  ];
  let failCode = "browser_tab_not_active";
  let failStatus = 409;
  let frameCalls = [];
  let activateCalls = [];
  api.taskBrowser = async () => ({
    browser: {
      profiles: [{id: "p1", name: "Edge", browser_kind: "edge", state: "ready"}],
      host: {available: true, browsers: ["edge"], edge_available: true},
      grants: [grant],
      tabs,
    },
  });
  api.taskBrowserBookmarks = async () => ({bookmarks: []});
  api.activateTaskBrowserTab = async (grantID, tabID) => {
    activateCalls.push({grantID, tabID});
    if (failCode === "browser_tab_not_active") {
      failCode = "";
      failStatus = 200;
    }
    return {tab: tabs.find(item => item.id === tabID)};
  };
  api.browserTabFrame = async (grantID, tabID) => {
    frameCalls.push({grantID, tabID});
    if (failCode) {
      throw Object.assign(new Error(failCode), {status: failStatus, code: failCode});
    }
    return {blob: new Blob([new Uint8Array([0xff, 0xd8, 0xff, 0xd9])], {type: "image/jpeg"}), viewportWidth: 1280, viewportHeight: 800};
  };

  const container = new FakeNode("desktop-browser-control");
  let handle = panel.mountBrowserTaskPanel({
    container,
    taskID: "t1",
    notify: () => {},
    onChange: () => {},
  });
  try {
    await flush();
    // Initial selection picked tab-1 (business page), first frame hit 409 browser_tab_not_active,
    // auto-activate fired once for tab-1, and immediate retry succeeded.
    tickTimers();
    await flush();
    tickTimers();
    await flush();
    assert.equal(frameCalls[0].tabID, "tab-1");
    assert.deepEqual(activateCalls, [{grantID: "browser_grant_1", tabID: "tab-1"}]);
    assert.ok(frameCalls.length >= 2);
    assert.equal(container.querySelector("#desktop-browser-frame").hidden, false);

    // Pausing stops background /frame polling while preserving selected tab; resuming restarts it.
    handle.pause();
    const callsWhilePaused = frameCalls.length;
    tickTimers();
    await flush();
    assert.equal(frameCalls.length, callsWhilePaused, "paused browser panel must not poll /frame");

    // Resuming and hitting persistent 502 browser_frame_failed exposes the manual recovery button without looping activate.
    failCode = "browser_frame_failed";
    failStatus = 502;
    handle.resume();
    await flush();
    tickTimers();
    await flush();
    const activatesBeforeRetry = activateCalls.length;
    tickTimers();
    await flush();
    assert.equal(activateCalls.length, activatesBeforeRetry, "auto-activation must not loop for the same stream key");
    assert.equal(container.querySelector("#desktop-browser-frame-activate").hidden, false);

    // Clicking manual recovery button triggers activate again and recovers once frame succeeds.
    failCode = "";
    failStatus = 200;
    container.querySelector("#desktop-browser-frame-activate").fire("click");
    await flush();
    tickTimers();
    await flush();
    assert.equal(activateCalls.length, activatesBeforeRetry + 1);
    assert.equal(container.querySelector("#desktop-browser-frame").hidden, false);

    // A suspended target is an old selection even if it never painted.
    // Neither a 409 during fallback nor a 502 may bring it to the front.
    for (const hidden of [false, true]) {
      for (const status of [409, 502]) {
        handle.dispose();
        failStatus = status;
        failCode = status === 409 ? "browser_tab_not_active" : "browser_frame_failed";
        frameCalls = [];
        activateCalls = [];
        handle = panel.mountBrowserTaskPanel({
          container: new FakeNode("desktop-browser-control"), taskID: "t1", notify() {}, onChange() {},
        });
        await flush();
        assert.equal(frameCalls.length, 0);
        if (hidden) {
          doc.visibilityState = "hidden";
          doc.fire("visibilitychange");
          doc.visibilityState = "visible";
          doc.fire("visibilitychange");
        } else {
          handle.pause();
          handle.resume();
        }
        await flush();
        tickTimers();
        await flush();
        assert.equal(frameCalls[0]?.tabID, "tab-1");
        assert.deepEqual(activateCalls, [], `automatic activation on resume, status=${status}, hidden=${hidden}`);
      }
    }
  } finally {
    handle.dispose();
    api.taskBrowser = origTaskBrowser;
    api.browserTabFrame = origFrame;
    api.activateTaskBrowserTab = origActivate;
    api.taskBrowserBookmarks = origBookmarks;
    for (const [key, value] of Object.entries(originals)) {
      if (value === undefined) delete globalThis[key]; else globalThis[key] = value;
    }
  }
});

test("clicks map through the letterboxed image and the frame's CSS viewport", () => {
  // A 1280x800 page shown in a 640x480 stage: scale .5, content 640x400,
  // letterboxed 40px at the top and bottom.
  const rect = {left: 100, top: 200, width: 640, height: 480};
  const center = panel.browserViewportPoint(420, 440, rect, 1280, 800, 1280, 800);
  assert.deepEqual(center, {x: 640, y: 400});
  // The letterbox bars are not part of the page.
  assert.equal(panel.browserViewportPoint(420, 210, rect, 1280, 800, 1280, 800), null);
  assert.equal(panel.browserViewportPoint(90, 440, rect, 1280, 800, 1280, 800), null);
  // The far content corner clamps to the last page pixel, never one past it.
  assert.deepEqual(panel.browserViewportPoint(740, 640, rect, 1280, 800, 1280, 800), {x: 1279, y: 799});
});

test("a device scale factor cancels out because only the image/viewport ratio is used", () => {
  // A 2560x1600 screenshot of a 1280x800 CSS viewport displayed at 640x400.
  const rect = {left: 0, top: 0, width: 640, height: 400};
  assert.deepEqual(panel.browserViewportPoint(320, 200, rect, 2560, 1600, 1280, 800), {x: 640, y: 400});
  assert.deepEqual(panel.browserViewportPoint(160, 100, rect, 2560, 1600, 1280, 800), {x: 320, y: 200});
  // Missing or partial viewport metadata is fail-closed: image pixels are not
  // a safe substitute because a device scale factor would shift the click.
  assert.equal(panel.browserViewportPoint(160, 100, rect, 1280, 800, 0, 0), null);
  assert.equal(panel.browserViewportPoint(160, 100, rect, 1280, 800, 1280, 0), null);
  assert.equal(panel.browserViewportPoint(160, 100, rect, 1280, 800, 0, 800), null);
  assert.equal(panel.browserViewportPoint(0, 0, {left: 0, top: 0, width: 0, height: 0}, 1280, 800, 1280, 800), null);
});

test("keyboard mapping keeps printable input as text and forwards real shortcuts", () => {
  assert.deepEqual(panel.browserKeyCommand({key: "a"}), {kind: "text", text: "a"});
  assert.deepEqual(panel.browserKeyCommand({key: "你"}), {kind: "text", text: "你"});
  assert.deepEqual(panel.browserKeyCommand({key: "A", shiftKey: true}), {kind: "text", text: "A"});
  assert.deepEqual(panel.browserKeyCommand({key: " "}), {kind: "text", text: " "});
  assert.deepEqual(panel.browserKeyCommand({key: "Enter"}), {kind: "key", keys: ["Enter"]});
  assert.deepEqual(panel.browserKeyCommand({key: "Tab", shiftKey: true}), {kind: "key", keys: ["Shift", "Tab"]});
  assert.deepEqual(panel.browserKeyCommand({key: "ArrowLeft", altKey: true}), {kind: "key", keys: ["Alt", "ArrowLeft"]});
  assert.deepEqual(panel.browserKeyCommand({key: "l", ctrlKey: true, shiftKey: true}),
    {kind: "key", keys: ["Control", "Shift", "l"]});
  assert.deepEqual(panel.browserKeyCommand({key: "/", ctrlKey: true}), {kind: "key", keys: ["Control", "/"]});
  assert.deepEqual(panel.browserKeyCommand({key: "F5"}), {kind: "key", keys: ["F5"]});
  // IME composing events never leak as raw key presses.
  assert.equal(panel.browserKeyCommand({key: "Enter", isComposing: true}), null);
  assert.equal(panel.browserKeyCommand({key: "Process"}), null);
  // Win/Meta and the OS secure attention sequence are never forwarded.
  assert.equal(panel.browserKeyCommand({key: "l", metaKey: true}), null);
  assert.equal(panel.browserKeyCommand({key: "Delete", ctrlKey: true, altKey: true}), null);
  assert.equal(panel.browserKeyCommand({key: "Control"}), null);
});

test("text is chunked on UTF-8 boundaries and newlines become Enter presses", () => {
  assert.equal(panel.browserTextByteLength("你好"), 6);
  assert.deepEqual(panel.browserTextActions("你好\nworld"),
    [{kind: "text", text: "你好"}, {kind: "key", keys: ["Enter"]}, {kind: "text", text: "world"}]);
  assert.deepEqual(panel.browserTextActions("a\n"),
    [{kind: "text", text: "a"}, {kind: "key", keys: ["Enter"]}]);
  assert.deepEqual(panel.browserTextActions(""), []);
  const chunks = panel.splitBrowserText("你".repeat(3000), 4096);
  assert.equal(chunks.length, 3);
  for (const chunk of chunks) assert.ok(panel.browserTextByteLength(chunk) <= 4096);
  assert.equal(chunks.join(""), "你".repeat(3000));
  assert.deepEqual(panel.browserTextActions("x", 4096), [{kind: "text", text: "x"}]);
});

test("scroll steps stay inside the host's per-action budget without dropping distance", () => {
  assert.equal(panel.browserScrollStep(120), 120);
  assert.equal(panel.browserScrollStep(9000), 4000);
  assert.equal(panel.browserScrollStep(-9000), -4000);
  assert.equal(panel.browserScrollStep(Number.NaN), 0);
  assert.equal(panel.browserScrollStep(12.9), 12);
});

test("browser grant request includes cookies in both shared-window and exclusive modes", () => {
  const fullCaps = ["open_tab", "navigate", "snapshot", "interact", "files", "cookies"];
  assert.deepEqual(panel.browserGrantRequest("work"), {
    profile_id: "work", capabilities: fullCaps,
  });
  assert.deepEqual(panel.browserGrantRequest("work", true), {
    profile_id: "work", shared_window: true, capabilities: fullCaps,
  });
  assert.equal(panel.browserGrantRequest("work", false).shared_window, undefined);
});

test("browser task panel hides the window checkbox, defaults to shared_window when supported, and loads bookmarks in shared_window mode", async () => {
  const {readFile} = await import("node:fs/promises");
  const panelSource = await readFile(moduleURL, "utf8");
  const apiURL = new URL(panelSource.match(/from "(\.\/api\.js[^"]*)"/)[1], moduleURL);
  const {api} = await import(apiURL);
  const originals = Object.fromEntries(["window", "document", "HTMLElement", "Element", "URL", "requestAnimationFrame"]
    .map(key => [key, globalThis[key]]));
  const origTaskBrowser = api.taskBrowser;
  const origCreateGrant = api.createTaskBrowserGrant;
  const origFrame = api.browserTabFrame;
  const origBookmarks = api.taskBrowserBookmarks;

  const timers = new Map();
  let timerID = 0;
  class FakeNode {
    constructor(id = "") {
      this.id = id;
      this.dataset = {};
      this.attributes = new Map();
      this.listeners = new Map();
      this.style = {};
      this.hidden = false;
      this.disabled = false;
      this.textContent = "";
      this.isConnected = true;
      this.children = new Map();
    }
    set innerHTML(html) {
      this._html = html;
      this.children.clear();
      for (const id of ["desktop-browser-attach", "desktop-browser-profile", "desktop-browser-window",
        "desktop-browser-bookmarkbar", "desktop-browser-bookmarks", "desktop-browser-frame",
        "desktop-browser-frame-empty", "desktop-browser-frame-empty-text", "desktop-browser-frame-activate",
        "desktop-browser-frame-status", "desktop-browser-control-status", "desktop-browser-control-hint",
        "desktop-browser-control-toggle", "desktop-browser-keyboard"]) {
        if (html.includes(`id="${id}"`)) this.children.set(`#${id}`, new FakeNode(id));
      }
    }
    get innerHTML() { return this._html || ""; }
    addEventListener(name, fn) {
      if (!this.listeners.has(name)) this.listeners.set(name, new Set());
      this.listeners.get(name).add(fn);
    }
    removeEventListener(name, fn) { this.listeners.get(name)?.delete(fn); }
    fire(name, event = {}) {
      for (const fn of [...(this.listeners.get(name) || [])]) fn({preventDefault() {}, stopPropagation() {}, target: this, ...event});
    }
    setAttribute(name, value) { this.attributes.set(name, String(value)); }
    getAttribute(name) { return this.attributes.get(name) ?? null; }
    removeAttribute(name) { this.attributes.delete(name); }
    closest(sel) { return sel === "#desktop-tool" ? this : null; }
    querySelector(sel) { return this.children.get(sel) || null; }
    querySelectorAll() { return []; }
    getBoundingClientRect() { return {left: 0, top: 0, width: 400, height: 300, right: 400, bottom: 300}; }
  }

  const doc = new FakeNode("doc");
  doc.visibilityState = "visible";
  doc.activeElement = null;
  globalThis.document = doc;
  globalThis.HTMLElement = FakeNode;
  globalThis.Element = FakeNode;
  globalThis.requestAnimationFrame = () => 0;
  globalThis.URL = Object.assign(URL, {createObjectURL: () => "blob:ok", revokeObjectURL: () => {}});
  globalThis.window = {
    setTimeout(fn) { const id = ++timerID; timers.set(id, fn); return id; },
    clearTimeout(id) { timers.delete(id); },
    addEventListener() {},
    removeEventListener() {},
    matchMedia: () => ({matches: false}),
  };
  const flush = async () => {
    for (let i = 0; i < 6; i++) await new Promise(resolve => setImmediate(resolve));
  };

  let supportsWindows = true;
  let activeGrant = null;
  const grantRequests = [];
  const bookmarkCalls = [];
  api.taskBrowser = async () => ({
    browser: {
      supports_windows: supportsWindows,
      profiles: [{id: "p1", name: "Edge", browser_kind: "edge", state: "ready"}],
      host: {available: true, browsers: ["edge"], edge_available: true},
      grants: activeGrant ? [activeGrant] : [],
      tabs: activeGrant ? [{id: "tab-1", url: "https://aha2.invalid/browser-newtab", title: "新标签页", origin: "agent", active: true}] : [],
    },
  });
  api.createTaskBrowserGrant = async (_taskID, payload) => {
    grantRequests.push(payload);
    activeGrant = {
      id: "browser_grant_sw", task_id: "t1", profile_id: payload.profile_id,
      shared_window: Boolean(payload.shared_window), status: "active",
      capabilities: payload.capabilities, session: {state: "ready"},
    };
    return {grant: activeGrant, session: activeGrant.session};
  };
  api.taskBrowserBookmarks = async grantID => {
    bookmarkCalls.push(grantID);
    return {bookmarks: [{title: "Docs", url: "https://docs.example/", folder: ""}]};
  };
  api.browserTabFrame = async () => ({
    blob: new Blob([new Uint8Array([0xff, 0xd8, 0xff, 0xd9])], {type: "image/jpeg"}),
    viewportWidth: 1280, viewportHeight: 800,
  });

  try {
    // 1. supports_windows=true: no checkbox, attach defaults to shared_window:true with cookies, bookmark bar visible and loaded.
    const container1 = new FakeNode("desktop-browser-control");
    const selector1 = new FakeNode("desktop-browser-target");
    const h1 = panel.mountBrowserTaskPanel({
      container: container1, selector: selector1, taskID: "t1", notify: () => {}, onChange: () => {},
    });
    try {
      await flush();
      assert.equal(selector1.querySelector("#desktop-browser-window"), null, "shared-window checkbox must not be rendered");
      assert.doesNotMatch(selector1.innerHTML, /desktop-browser-window-choice/);
      selector1.querySelector("#desktop-browser-attach").fire("click");
      await flush();
      assert.deepEqual(grantRequests[0], {
        profile_id: "p1",
        shared_window: true,
        capabilities: ["open_tab", "navigate", "snapshot", "interact", "files", "cookies"],
      });
      assert.deepEqual(bookmarkCalls, ["browser_grant_sw"]);
      assert.match(container1.innerHTML, /id="desktop-browser-bookmarkbar">/);
      assert.doesNotMatch(container1.innerHTML, /id="desktop-browser-bookmarkbar"\s+hidden/);
    } finally { h1.dispose(); }

    // 2. supports_windows=false: attach smoothly falls back to exclusive mode without shared_window.
    supportsWindows = false;
    activeGrant = null;
    const container2 = new FakeNode("desktop-browser-control");
    const selector2 = new FakeNode("desktop-browser-target");
    const h2 = panel.mountBrowserTaskPanel({
      container: container2, selector: selector2, taskID: "t1", notify: () => {}, onChange: () => {},
    });
    try {
      await flush();
      assert.equal(selector2.querySelector("#desktop-browser-window"), null);
      selector2.querySelector("#desktop-browser-attach").fire("click");
      await flush();
      assert.deepEqual(grantRequests[1], {
        profile_id: "p1",
        capabilities: ["open_tab", "navigate", "snapshot", "interact", "files", "cookies"],
      });
      assert.equal(grantRequests[1].shared_window, undefined);
    } finally { h2.dispose(); }
  } finally {
    api.taskBrowser = origTaskBrowser;
    api.createTaskBrowserGrant = origCreateGrant;
    api.browserTabFrame = origFrame;
    api.taskBrowserBookmarks = origBookmarks;
    for (const [key, value] of Object.entries(originals)) {
      if (value === undefined) delete globalThis[key]; else globalThis[key] = value;
    }
  }
});

test("auto-open switch handles single-profile auto-select, multi-profile switching, read-only disable, and S2 cookie copy", async () => {
  const {readFile} = await import("node:fs/promises");
  const panelSource = await readFile(moduleURL, "utf8");
  const apiURL = new URL(panelSource.match(/from "(\.\/api\.js[^"]*)"/)[1], moduleURL);
  const {api} = await import(apiURL);
  const originals = Object.fromEntries(["window", "document", "HTMLElement", "Element", "URL", "requestAnimationFrame"]
    .map(key => [key, globalThis[key]]));
  const origTaskBrowser = api.taskBrowser;
  const origUpdateAutoOpen = api.updateTaskBrowserAutoOpen;
  const origFrame = api.browserTabFrame;
  const origBookmarks = api.taskBrowserBookmarks;

  const timers = new Map();
  let timerID = 0;
  class FakeNode {
    constructor(id = "") {
      this.id = id;
      this.dataset = {};
      this.attributes = new Map();
      this.listeners = new Map();
      this.style = {};
      this.hidden = false;
      this.disabled = false;
      this.checked = false;
      this.value = "";
      this.textContent = "";
      this.isConnected = true;
      this.children = new Map();
    }
    set innerHTML(html) {
      this._html = html;
      this.children.clear();
      for (const id of [
        "desktop-browser-auto-open-toggle", "desktop-browser-auto-open-profile",
        "desktop-browser-auto-open-profile-name", "desktop-browser-status",
        "desktop-browser-control-status", "desktop-browser-frame-status",
      ]) {
        if (html.includes(`id="${id}"`)) {
          const child = new FakeNode(id);
          const tagMatch = html.match(new RegExp(`<[^>]*id="${id}"[^>]*>`));
          if (tagMatch) {
            child.disabled = /\bdisabled\b/.test(tagMatch[0]);
            child.checked = /\bchecked\b/.test(tagMatch[0]);
          }
          if (id === "desktop-browser-auto-open-profile") {
            const selectedMatch = html.match(/<option value="([^"]+)"\s+selected>/);
            if (selectedMatch) child.value = selectedMatch[1];
          }
          this.children.set(`#${id}`, child);
        }
      }
    }
    get innerHTML() { return this._html || ""; }
    addEventListener(name, fn) {
      if (!this.listeners.has(name)) this.listeners.set(name, new Set());
      this.listeners.get(name).add(fn);
    }
    removeEventListener(name, fn) { this.listeners.get(name)?.delete(fn); }
    fire(name, event = {}) {
      for (const fn of [...(this.listeners.get(name) || [])]) fn({preventDefault() {}, stopPropagation() {}, target: this, ...event});
    }
    setAttribute(name, value) { this.attributes.set(name, String(value)); }
    getAttribute(name) { return this.attributes.get(name) ?? null; }
    removeAttribute(name) { this.attributes.delete(name); }
    closest(sel) { return sel === "#desktop-tool" ? this : null; }
    querySelector(sel) { return this.children.get(sel) || null; }
    querySelectorAll() { return []; }
    getBoundingClientRect() { return {left: 0, top: 0, width: 400, height: 300, right: 400, bottom: 300}; }
  }

  const doc = new FakeNode("doc");
  doc.visibilityState = "visible";
  doc.activeElement = null;
  globalThis.document = doc;
  globalThis.HTMLElement = FakeNode;
  globalThis.Element = FakeNode;
  globalThis.requestAnimationFrame = () => 0;
  globalThis.URL = Object.assign(URL, {createObjectURL: () => "blob:ok", revokeObjectURL: () => {}});
  globalThis.window = {
    setTimeout(fn) { const id = ++timerID; timers.set(id, fn); return id; },
    clearTimeout(id) { timers.delete(id); },
    addEventListener() {},
    removeEventListener() {},
    matchMedia: () => ({matches: false}),
  };
  const flush = async () => {
    for (let i = 0; i < 6; i++) await new Promise(resolve => setImmediate(resolve));
  };

  let profiles = [{id: "p1", name: "工作 Edge", browser_kind: "edge", state: "idle"}];
  let autoOpen = {enabled: false, profile_id: ""};
  let grants = [];
  const updates = [];
  api.taskBrowser = async () => ({
    browser: {
      supports_windows: true,
      auto_open: autoOpen,
      profiles,
      host: {available: true, browsers: ["edge"], edge_available: true},
      grants,
      tabs: grants.length ? [{id: "tab-1", url: "https://example.com", title: "Example", origin: "agent", active: true}] : [],
    },
  });
  api.updateTaskBrowserAutoOpen = async (taskID, payload) => {
    updates.push({taskID, payload});
    autoOpen = {enabled: payload.enabled, profile_id: payload.profile_id || autoOpen.profile_id};
    return {auto_open: autoOpen, has_active_session: grants.length > 0};
  };
  api.taskBrowserBookmarks = async () => ({bookmarks: []});
  api.browserTabFrame = async () => ({
    blob: new Blob([new Uint8Array([0xff, 0xd8, 0xff, 0xd9])], {type: "image/jpeg"}),
    viewportWidth: 1280, viewportHeight: 800,
  });

  try {
    // 1. Single profile: toggling on automatically selects the only profile and saves in one step.
    const c1 = new FakeNode("desktop-browser-control");
    const s1 = new FakeNode("desktop-browser-target");
    const h1 = panel.mountBrowserTaskPanel({
      container: c1, selector: s1, taskID: "task-single", notify: () => {}, onChange: () => {},
    });
    try {
      await flush();
      assert.equal(c1.querySelector("#desktop-browser-auto-open-profile"), null, "single profile needs no dropdown");
      assert.match(c1.innerHTML, /工作 Edge/);
      // S2: shared-window explanation mentions login state and cookies.
      assert.match(s1.innerHTML, /登录状态与 Cookie/);
      const toggle = c1.querySelector("#desktop-browser-auto-open-toggle");
      assert.equal(toggle.disabled, false);
      toggle.checked = true;
      toggle.fire("change");
      await flush();
      assert.deepEqual(updates[0], {taskID: "task-single", payload: {enabled: true, profile_id: "p1"}});
    } finally { h1.dispose(); }

    // 2. Multiple profiles: preselects first profile, saves on toggle and on profile switch.
    profiles = [
      {id: "p1", name: "工作 Edge", browser_kind: "edge", state: "idle"},
      {id: "p2", name: "测试 Chrome", browser_kind: "chrome", state: "idle"},
    ];
    autoOpen = {enabled: false, profile_id: ""};
    const c2 = new FakeNode("desktop-browser-control");
    const s2 = new FakeNode("desktop-browser-target");
    const h2 = panel.mountBrowserTaskPanel({
      container: c2, selector: s2, taskID: "task-multi", notify: () => {}, onChange: () => {},
    });
    try {
      await flush();
      const select = c2.querySelector("#desktop-browser-auto-open-profile");
      assert.equal(select.value, "p1");
      const toggle = c2.querySelector("#desktop-browser-auto-open-toggle");
      toggle.checked = true;
      toggle.fire("change");
      await flush();
      assert.deepEqual(updates[1], {taskID: "task-multi", payload: {enabled: true, profile_id: "p1"}});
      const selectAfter = c2.querySelector("#desktop-browser-auto-open-profile");
      selectAfter.value = "p2";
      selectAfter.fire("change");
      await flush();
      assert.deepEqual(updates[2], {taskID: "task-multi", payload: {enabled: true, profile_id: "p2"}});
    } finally { h2.dispose(); }

    // 3. Read-only task disables toggle and profile picker and ignores change events.
    const updatesBeforeRO = updates.length;
    const c3 = new FakeNode("desktop-browser-control");
    const s3 = new FakeNode("desktop-browser-target");
    const h3 = panel.mountBrowserTaskPanel({
      container: c3, selector: s3, taskID: "task-ro", readOnly: true, notify: () => {}, onChange: () => {},
    });
    try {
      await flush();
      const toggle = c3.querySelector("#desktop-browser-auto-open-toggle");
      const select = c3.querySelector("#desktop-browser-auto-open-profile");
      assert.equal(toggle.disabled, true);
      assert.equal(select.disabled, true);
      toggle.checked = false;
      toggle.fire("change");
      await flush();
      assert.equal(updates.length, updatesBeforeRO);
    } finally { h3.dispose(); }

    // 4. S2: active shared_window grant mentions shared sign-in state and cookies in both status surfaces.
    grants = [{
      id: "g1", task_id: "task-sw", profile_id: "p1", shared_window: true,
      status: "active", capabilities: ["open_tab", "navigate", "snapshot", "interact", "files", "cookies"],
      session: {state: "ready"},
    }];
    const c4 = new FakeNode("desktop-browser-control");
    const s4 = new FakeNode("desktop-browser-target");
    const h4 = panel.mountBrowserTaskPanel({
      container: c4, selector: s4, taskID: "task-sw", notify: () => {}, onChange: () => {},
    });
    try {
      await flush();
      assert.match(s4.innerHTML, /登录状态与 Cookie/);
      assert.match(c4.innerHTML, /浏览器共享中.*登录状态与 Cookie/);
    } finally { h4.dispose(); }
  } finally {
    api.taskBrowser = origTaskBrowser;
    api.updateTaskBrowserAutoOpen = origUpdateAutoOpen;
    api.browserTabFrame = origFrame;
    api.taskBrowserBookmarks = origBookmarks;
    for (const [key, value] of Object.entries(originals)) {
      if (value === undefined) delete globalThis[key]; else globalThis[key] = value;
    }
  }
});

test("shared browser stage viewport fullscreen toggles cleanly, ignores overlay clicks in control mode, preserves Escape & coordinates, and exits on stop/pause/dispose", async () => {
  const {readFile} = await import("node:fs/promises");
  const panelSource = await readFile(moduleURL, "utf8");
  const {api} = await import(new URL(panelSource.match(/from "(\.\/api\.js[^"]*)"/)[1], moduleURL));
  const originals = Object.fromEntries(["window", "document", "HTMLElement", "Element", "requestAnimationFrame"].map(key => [key, globalThis[key]]));
  const origTaskBrowser = api.taskBrowser;
  const origFrame = api.browserTabFrame;
  const origBookmarks = api.taskBrowserBookmarks;
  const origRelease = api.releaseTaskBrowserGrant;
  const origAction = api.ownerBrowserAction;
  const timers = new Map();
  let timerID = 0;

  class FakeNode {
    constructor(id = "", classes = []) {
      this.id = id;
      this.dataset = {};
      this.attributes = new Map();
      this.listeners = new Map();
      this.style = {};
      this.classes = new Set(classes);
      this.classList = {
        add: (...names) => names.forEach(name => this.classes.add(name)),
        remove: (...names) => names.forEach(name => this.classes.delete(name)),
        contains: name => this.classes.has(name),
        toggle: (name, force) => {
          const next = force === undefined ? !this.classes.has(name) : Boolean(force);
          if (next) this.classes.add(name); else this.classes.delete(name);
          return next;
        },
      };
      this.isConnected = true;
      this.hidden = false;
      this.disabled = false;
      this.value = "";
      this.textContent = "";
      this.children = new Map();
      this.parent = null;
      this.naturalWidth = 1280;
      this.naturalHeight = 800;
      this._html = "";
    }
    get innerHTML() { return this._html; }
    set innerHTML(html) {
      this._html = html;
      this.children.clear();
      const stage = html.includes('id="desktop-browser-stage"') ? new FakeNode("desktop-browser-stage", ["desktop-browser-frame-stage"]) : null;
      const overlay = html.includes('class="desktop-stage-overlay"') ? new FakeNode("", ["desktop-stage-overlay"]) : null;
      const fsBtn = html.includes('id="desktop-browser-fullscreen"') ? new FakeNode("desktop-browser-fullscreen", ["desktop-stage-fullscreen-btn"]) : null;
      const fsStatus = html.includes('id="desktop-browser-fullscreen-status"') ? new FakeNode("desktop-browser-fullscreen-status", ["desktop-stage-overlay-status"]) : null;
      const frame = html.includes('id="desktop-browser-frame"') ? new FakeNode("desktop-browser-frame") : null;
      const sink = html.includes('id="desktop-browser-input"') ? new FakeNode("desktop-browser-input") : null;
      const controlToggle = html.includes('id="desktop-browser-control-toggle"') ? new FakeNode("desktop-browser-control-toggle") : null;
      const preview = html.includes('class="desktop-browser-preview"') ? new FakeNode("", ["desktop-browser-preview"]) : null;
      if (overlay && stage) overlay.parent = stage;
      if (fsBtn && overlay) fsBtn.parent = overlay;
      if (fsStatus && overlay) fsStatus.parent = overlay;
      if (frame && stage) frame.parent = stage;
      if (sink && stage) sink.parent = stage;
      if (stage) this.children.set("#desktop-browser-stage", stage);
      if (fsBtn) this.children.set("#desktop-browser-fullscreen", fsBtn);
      if (fsStatus) this.children.set("#desktop-browser-fullscreen-status", fsStatus);
      if (frame) this.children.set("#desktop-browser-frame", frame);
      if (sink) this.children.set("#desktop-browser-input", sink);
      if (controlToggle) this.children.set("#desktop-browser-control-toggle", controlToggle);
      if (preview) this.children.set(".desktop-browser-preview", preview);
    }
    addEventListener(name, fn) {
      if (!this.listeners.has(name)) this.listeners.set(name, new Set());
      this.listeners.get(name).add(fn);
    }
    removeEventListener(name, fn) { this.listeners.get(name)?.delete(fn); }
    fire(name, event = {}) {
      let stopped = false;
      const payload = {
        preventDefault() {},
        stopPropagation() { stopped = true; },
        target: this,
        currentTarget: this,
        ...event,
      };
      for (const fn of [...(this.listeners.get(name) || [])]) fn(payload);
      if (!stopped && this.parent) this.parent.fire(name, {...event, target: payload.target});
    }
    setAttribute(name, value) { this.attributes.set(name, String(value)); }
    getAttribute(name) { return this.attributes.get(name) ?? null; }
    removeAttribute(name) { this.attributes.delete(name); }
    focus() { globalThis.document.activeElement = this; }
    blur() { if (globalThis.document.activeElement === this) globalThis.document.activeElement = null; }
    setPointerCapture() {}
    releasePointerCapture() {}
    closest(sel) {
      let cur = this;
      while (cur) {
        if (sel.startsWith("#") && cur.id === sel.slice(1)) return cur;
        if (sel.startsWith(".") && cur.classes.has(sel.slice(1))) return cur;
        cur = cur.parent;
      }
      return null;
    }
    querySelector(sel) { return this.children.get(sel) || null; }
    querySelectorAll() { return []; }
    getBoundingClientRect() { return {left: 0, top: 0, width: 1280, height: 800, right: 1280, bottom: 800}; }
  }

  const doc = new FakeNode("doc");
  doc.visibilityState = "visible";
  doc.activeElement = null;
  doc.body = new FakeNode("body");
  globalThis.document = doc;
  globalThis.HTMLElement = FakeNode;
  globalThis.Element = FakeNode;
  globalThis.requestAnimationFrame = () => 0;
  globalThis.window = {
    setTimeout(fn, delay) { const id = ++timerID; timers.set(id, {fn,delay}); return id; },
    clearTimeout(id) { timers.delete(id); },
    addEventListener() {},
    removeEventListener() {},
    matchMedia: () => ({matches: false}),
  };
  const flush = async () => {
    for (let i = 0; i < 6; i++) await new Promise(resolve => setImmediate(resolve));
  };

  let grants = [{
    id: "grant-fs", task_id: "task-fs", profile_id: "p1", mode: "shared_window",
    status: "active", capabilities: ["open_tab", "navigate", "snapshot", "interact"],
    session: {state: "ready"},
  }];
  const actions = [];
  api.taskBrowser = async () => ({
    browser: {
      supports_windows: true,
      profiles: [{id: "p1", name: "Edge", browser_kind: "edge", state: "running"}],
      host: {available: true, browsers: ["edge"], edge_available: true},
      grants,
      tabs: grants.length ? [{id: "tab-1", url: "https://example.com", title: "Example", origin: "agent", active: true}] : [],
    },
  });
  api.taskBrowserBookmarks = async () => ({bookmarks: []});
  api.browserTabFrame = async () => ({
    blob: new Blob([new Uint8Array([0xff, 0xd8, 0xff, 0xd9])], {type: "image/jpeg"}),
    viewportWidth: 1280, viewportHeight: 800,
  });
  api.ownerBrowserAction = async (_grantID, _tabID, action) => {
    actions.push(action);
    return {ok: true};
  };
  api.releaseTaskBrowserGrant = async () => {
    grants = [];
    return {ok: true};
  };

  const panelHost = new FakeNode("", ["task-tool-panel"]);
  const desktopHost = new FakeNode("desktop-tool", ["desktop-tool"]);
  desktopHost.parent = panelHost;
  const container = new FakeNode("desktop-browser-control");
  container.parent = desktopHost;
  const selector = new FakeNode("desktop-browser-target");
  selector.parent = desktopHost;

  const handle = panel.mountBrowserTaskPanel({
    container, selector, taskID: "task-fs", notify: () => {}, onChange: () => {},
  });
  try {
    await flush();
    const stage = container.querySelector("#desktop-browser-stage");
    const fsBtn = container.querySelector("#desktop-browser-fullscreen");
    const fsStatus = container.querySelector("#desktop-browser-fullscreen-status");
    assert.ok(stage && fsBtn && fsStatus, "browser stage fullscreen overlay must render");
    assert.equal(handle.fullscreen(), false);
    assert.equal(fsBtn.getAttribute("aria-pressed"), "false");

    // Toggle viewport fullscreen on.
    fsBtn.fire("click");
    assert.equal(handle.fullscreen(), true);
    assert.equal(stage.classList.contains("is-stage-fullscreen"), true);
    assert.equal(desktopHost.classList.contains("stage-fullscreen-host"), true);
    assert.equal(panelHost.classList.contains("stage-fullscreen-host"), true);
    assert.equal(doc.body.classList.contains("shared-stage-fullscreen"), true);
    assert.equal(fsBtn.getAttribute("aria-pressed"), "true");
    assert.equal(fsBtn.getAttribute("aria-label"), "退出全屏");
    assert.equal(fsStatus.hidden, false);

    // Turn on control mode while fullscreen: fullscreen stays intact, Escape forwards to page, overlay click does not send remote click.
    container.querySelector("#desktop-browser-control-toggle").fire("click");
    await flush();
    assert.equal(handle.fullscreen(), true);
    assert.equal(container.querySelector("#desktop-browser-stage").classList.contains("is-stage-fullscreen"), true);

    const sink = container.querySelector("#desktop-browser-input");
    sink.fire("keydown", {key:"q"});
    assert.deepEqual(actions, [], "no input before the first image");
    const firstFrame = [...timers.values()].find(timer => timer.delay === 0);
    assert.ok(firstFrame);
    firstFrame.fn();
    await flush();
    sink.fire("keydown", {key: "Escape"});
    await flush();
    assert.equal(handle.fullscreen(), true, "plain Escape must not exit browser viewport fullscreen");
    assert.deepEqual(actions[0], {kind: "key", keys: ["Escape"]});

    // Clicking the overlay fullscreen button in control mode must NOT send a remote pointer click.
    const actionsBeforeOverlayClick = actions.length;
    const liveFsBtn = container.querySelector("#desktop-browser-fullscreen");
    liveFsBtn.fire("pointerdown", {pointerId: 1, pointerType: "mouse", button: 0, clientX: 1260, clientY: 20});
    liveFsBtn.fire("click");
    await flush();
    assert.equal(handle.fullscreen(), false);
    assert.equal(actions.length, actionsBeforeOverlayClick, "clicking fullscreen overlay must not forward pointer clicks");
    assert.equal(doc.body.classList.contains("shared-stage-fullscreen"), false);

    // Re-enter fullscreen and verify pause() (switching surface) exits fullscreen cleanly.
    liveFsBtn.fire("click");
    assert.equal(handle.fullscreen(), true);
    handle.pause();
    assert.equal(handle.fullscreen(), false);
    assert.equal(doc.body.classList.contains("shared-stage-fullscreen"), false);

    // Resume, re-enter fullscreen, and verify releasing browser sharing exits fullscreen cleanly.
    handle.resume();
    await flush();
    container.querySelector("#desktop-browser-fullscreen").fire("click");
    assert.equal(handle.fullscreen(), true);
    handle.release();
    await flush();
    assert.equal(handle.fullscreen(), false);
    assert.equal(doc.body.classList.contains("shared-stage-fullscreen"), false);
  } finally {
    handle.dispose();
    api.taskBrowser = origTaskBrowser;
    api.browserTabFrame = origFrame;
    api.taskBrowserBookmarks = origBookmarks;
    api.releaseTaskBrowserGrant = origRelease;
    api.ownerBrowserAction = origAction;
    for (const [key, value] of Object.entries(originals)) {
      if (value === undefined) delete globalThis[key]; else globalThis[key] = value;
    }
  }
});
