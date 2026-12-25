import test from "node:test";
import assert from "node:assert/strict";
import {readFile} from "node:fs/promises";
import {resolve} from "node:path";
import {pathToFileURL} from "node:url";

const root = resolve(import.meta.dirname, "..");
const moduleURL = pathToFileURL(resolve(root, "build/desktop_panel.js"));
const desktop = await import(moduleURL);
const source = await readFile(moduleURL, "utf8");
const apiURL = new URL(source.match(/from "(\.\/api\.js[^"]*)"/)[1], moduleURL);
const {api} = await import(apiURL);
const detail = id => ({task: {id}});
const sharedWindow = {id: "window-1", title: "<Editor & notes>", process: "editor.exe"};
const session = (overrides = {}) => ({
  id: "session-1", task_id: "task-1", window: sharedWindow, controller: "shared",
  revision: 1, claimed: false, expires_at: new Date(Date.now() + 600000).toISOString(), ...overrides,
});
const status = value => ({supported: true, foreground_supported: true, shared_control_supported: true, session: value});
const element = {
  id: "edit-1", name: "<untrusted>", role: "Edit", value: "original",
  actions: ["set_value", "invoke", "raw_input"], x: 10, y: 10, width: 40, height: 30,
};
const observation = (overrides = {}) => ({
  id: "observation-1", session_id: "session-1", revision: 1, window: sharedWindow,
  elements: [element], image: "", width: 100, height: 100, ...overrides,
});
const flush = () => new Promise(resolve => setImmediate(resolve));

test("preview fits both axes without cropping and zoom preserves aspect ratio", () => {
  for (const [w, h, vw, vh] of [[2560, 1440, 600, 300], [900, 1600, 300, 400], [1600, 900, 1440, 450], [800, 600, 280, 100]]) {
    const fit = desktop.desktopPreviewSize(w, h, vw, vh);
    assert.ok(fit.width <= vw + .001 && fit.height <= vh + .001);
    assert.ok(Math.abs(fit.width / fit.height - w / h) < .0001);
    const zoom = desktop.desktopPreviewSize(w, h, vw, vh, 2);
    assert.equal(zoom.width, fit.width * 2);
    assert.equal(zoom.height, fit.height * 2);
  }
  const fit = desktop.desktopPreviewSize(2560, 1440, 600, 300);
  const max = desktop.desktopPreviewSize(2560, 1440, 600, 300, 5);
  assert.equal(max.width, fit.width * 5);
  assert.equal(max.height, fit.height * 5);
  assert.deepEqual(desktop.desktopPreviewSize(2560, 1440, 600, 300, 9), max);
  assert.deepEqual(desktop.desktopPreviewSize(0, 100, 100, 100), {width: 0, height: 0});
});
function actionPayload(call) {
  const {view_id, action_id, ...payload} = call.payload;
  assert.match(view_id, /^[a-f0-9]{32}$/);
  assert.match(action_id, /^[a-f0-9]{32}$/);
  return payload;
}
const deferred = () => {
  let resolve;
  let reject;
  const promise = new Promise((yes, no) => { resolve = yes; reject = no; });
  return {promise, resolve, reject};
};

class Node {
  constructor(dataset = {}) {
    this.dataset = dataset;
    this.listeners = new Map();
    this.attributes = new Map();
    this.style = {};
    this.classes = new Set();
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
    this.innerHTML = "";
    this.scrollTop = 0;
  }
  addEventListener(name, callback) {
    if (!this.listeners.has(name)) this.listeners.set(name, new Set());
    this.listeners.get(name).add(callback);
  }
  removeEventListener(name, callback) { this.listeners.get(name)?.delete(callback); }
  fire(name, values = {}) {
    for (const listener of [...(this.listeners.get(name) || [])]) listener({target: this, currentTarget: this, preventDefault() {}, stopPropagation() {}, ...values});
  }
  setAttribute(name, value) { this.attributes.set(name, value); }
  getAttribute(name) { return this.attributes.get(name) ?? null; }
  removeAttribute(name) { this.attributes.delete(name); }
  closest() { return this; }
  contains() { return false; }
  querySelector() { return null; }
  querySelectorAll() { return []; }
  setPointerCapture() {}
  hasPointerCapture() { return false; }
  releasePointerCapture() {}
  focus() { globalThis.document.activeElement = this; }
  setSelectionRange(start, end) { this.selectionStart = start; this.selectionEnd = end; }
  getBoundingClientRect() { return {left: 0, top: 0, width: 200, height: 200}; }
}

function harness(id, responder) {
  const originals = Object.fromEntries(["window", "document", "HTMLElement", "Element"].map(key => [key, globalThis[key]]));
  const originalRequest = api.request;
  const timers = new Map();
  const calls = [];
  let timerID = 0;
  const document = new Node();
  document.hidden = false;
  document.activeElement = null;
  document.body = new Node();
  const makeRoot = taskID => {
    const panel = new Node({taskId: taskID});
    const nodes = new Map();
    panel.querySelector = selector => {
      if (!nodes.has(selector)) nodes.set(selector, new Node());
      return nodes.get(selector);
    };
    const owner = new Node({desktopController: "owner"});
    const agent = new Node({desktopController: "agent"});
    panel.querySelectorAll = selector => selector === "[data-desktop-controller]" ? [owner, agent] : [];
    panel.owner = owner;
    panel.agent = agent;
    const keys = ["start", "run", "enter"].map(desktopKey => new Node({desktopKey}));
    const surfaces = ["display", "browser", "apps"].map(desktopSurface => {
      const button = new Node({desktopSurface});
      const dot = new Node();
      dot.hidden = true;
      button.dot = dot;
      button.querySelector = sel => sel === ".desktop-surface-dot" ? dot : null;
      return button;
    });
    panel.querySelectorAll = selector => selector === "[data-desktop-controller]" ? [owner, agent]
      : selector === "[data-desktop-key]" ? keys
        : selector === "[data-desktop-surface]" ? surfaces : [];
    panel.keys = keys;
    panel.surfaces = surfaces;
    return panel;
  };
  let panel = makeRoot(id);
  document.querySelector = selector => selector === "#desktop-tool" ? panel : null;
  globalThis.window = {
    setTimeout(callback) { const id = ++timerID; timers.set(id, callback); return id; },
    clearTimeout(id) { timers.delete(id); },
    confirm() { return true; },
  };
  globalThis.document = document;
  globalThis.HTMLElement = Node;
  globalThis.Element = Node;
  api.request = async (url, options) => {
    const call = {url, options, payload: options.body ? JSON.parse(options.body) : null};
    calls.push(call);
    return responder(call);
  };
  const notices = [];
  const notify = (...args) => notices.push(args);
  return {
    get panel() { return panel; }, document, calls, timers, notices, notify,
    bind(task = detail(id)) { desktop.renderDesktopPanel(task); desktop.bindDesktopPanel(task, notify); },
    changeTask(nextID) { panel.isConnected = false; panel = makeRoot(nextID); this.bind(detail(nextID)); },
    tick() { const callbacks = [...timers.values()]; timers.clear(); callbacks.forEach(callback => callback()); },
    close() {
      desktop.stopDesktopPanel();
      api.request = originalRequest;
      for (const [key, value] of Object.entries(originals)) {
        if (value === undefined) delete globalThis[key]; else globalThis[key] = value;
      }
    },
  };
}

test("transient capture or enumeration contention preserves the displayed frame and retries reads", async () => {
  let captureFailure = "", windowFailure = "";
  let windowCalls = 0;
  const shared = session({mode: "foreground"});
  const frame = observation({image: "AA==", mime: "image/jpeg", elements: [], input_actions: ["click", "focus"]});
  const h = harness("capture-contention", call => {
    if (call.url.endsWith("/windows")) {
      windowCalls++;
      if (windowFailure) throw Object.assign(new Error(windowFailure), {status: 409, code: windowFailure});
      return {windows: [sharedWindow]};
    }
    if (call.url.includes("/observation?")) {
      if (captureFailure) throw Object.assign(new Error(captureFailure), {status: 409, code: captureFailure});
      return {observation: frame};
    }
    return {status: {...status(shared), foreground_supported: true}};
  });
  try {
    h.bind();
    await flush();
    const image = h.panel.querySelector("#desktop-image").src;
    for (const code of ["desktop_busy", "desktop_frame_superseded"]) {
      captureFailure = code;
      h.tick();
      await flush();
      assert.equal(h.panel.querySelector("#desktop-image").src, image);
      assert.equal(h.panel.querySelector("#desktop-focus").disabled, false);
      assert.equal(h.panel.querySelector("#desktop-error").textContent, "");
    }
    captureFailure = "";
    windowFailure = "desktop_busy";
    h.panel.querySelector("#desktop-change-target").fire("click");
    await flush();
    h.panel.querySelector("#desktop-refresh").fire("click");
    await flush();
    assert.equal(h.panel.querySelector("#desktop-focus").disabled, false);
    const attempts = windowCalls;
    windowFailure = "";
    h.tick();
    await flush();
    assert.ok(windowCalls > attempts, "failed enumeration stays scheduled for retry");
  } finally { h.close(); }
});

test("browser tool keeps its persisted ID and renders shared control, not a placeholder", async () => {
  const tools = await import(pathToFileURL(resolve(root, "build/task_tools.js")));
  assert.equal(tools.taskToolTitle("browser"), "共享控制");
  assert.match(tools.renderTaskToolButtons("browser"), /data-task-tool="browser"[^>]+title="共享控制"/);
  const html = tools.renderTaskToolPanel("browser", detail("render-test"), "main", "", "split", "", false, "", desktop.renderDesktopPanel);
  assert.match(html, /id="desktop-tool"/);
  assert.doesNotMatch(html, /后续版本|task-tool-placeholder/);
  assert.deepEqual(Array.from(html.matchAll(/data-desktop-surface="(.*?)"/g),m=>m[1]),["display","browser","apps"]);
  assert.match(html, /data-task-apps[^>]+aria-pressed="false"/);
  assert.doesNotMatch(html, /data-task-apps[^>]+aria-haspopup/);
  assert.match(html, /class="task-apps"[^>]+hidden/);
  assert.match(desktop.renderDesktopPanel(detail('task"><script>')), /data-task-id="task&quot;&gt;&lt;script&gt;"/);
});

test("unsupported, remote and unauthorized states do not grant controls", async () => {
  let h = harness("unsupported", () => ({status: {supported: false, reason: "Windows only", session: null}}));
  try {
    h.bind();
    await flush();
    assert.equal(h.calls.filter(call => call.url.includes("/desktop")).length, 1);
    assert.equal(h.panel.querySelector("#desktop-status").textContent, "Windows only");
    assert.equal(h.panel.querySelector("#desktop-share").disabled, true);
  } finally { h.close(); }
  h = harness("remote", () => { throw new Error("remote must not call host API"); });
  try {
    h.bind({task: {id: "remote", read_only: true}});
    await flush();
    assert.equal(h.calls.length, 0);
    assert.match(desktop.renderDesktopPanel({task: {id: "remote", read_only: true}}), /只读/);
  } finally { h.close(); }
  h = harness("denied", () => { throw Object.assign(new Error("not authorized"), {status: 403}); });
  try {
    h.bind();
    await flush();
    assert.equal(h.panel.querySelector("#desktop-status").textContent, "未授权访问共享控制");
    assert.equal(h.timers.size, 0);
    assert.equal(h.panel.querySelector("#desktop-share").disabled, true);
  } finally { h.close(); }
});

test("sharing confirms joint access once and never transfers exclusive control", async () => {
  let currentSession = null;
  const h = harness("lifecycle", ({url, payload}) => {
    if (url.endsWith("/windows")) return {windows: [sharedWindow]};
    if (url.endsWith("/session")) currentSession = session();
    if (url.endsWith("/stop")) currentSession = null;
    if (url.includes("/observation?")) return {observation: observation({revision: currentSession.revision})};
    return {status: status(currentSession)};
  });
  try {
    let confirmation = "";
    window.confirm = message => { confirmation = message; return true; };
    h.bind();
    await flush();
    const chooser = h.panel.querySelector("#desktop-window");
    assert.match(chooser.innerHTML, /&lt;Editor &amp; notes&gt;/);
    chooser.value = JSON.stringify({kind: "window", id: sharedWindow.id});
    chooser.fire("change");
    h.panel.querySelector("#desktop-share").fire("click");
    await flush();
    assert.deepEqual(h.calls.find(call => call.url.endsWith("/session")).payload, {target: {kind: "window", window_id: sharedWindow.id}, mode: "foreground", confirm_foreground: true, confirm_shared: true});
    assert.equal(h.panel.querySelector("#desktop-display-target").hidden, true);
    assert.equal(h.panel.querySelector("#desktop-share").disabled, true);
    assert.match(confirmation, /Main Agent 和 Owner 共同查看并操作/);
    assert.ok(!h.calls.some(call => call.url.endsWith("/control")));
    assert.match(h.panel.querySelector("#desktop-status").textContent, /共同控制/);
    assert.equal(currentSession.controller, "shared");
    h.panel.querySelector("#desktop-stop").fire("click");
    await flush();
    assert.deepEqual(h.calls.find(call => call.url.endsWith("/stop")).payload, {session_id: "session-1"});
    assert.equal(h.panel.querySelector("#desktop-status").textContent, "共享已停止");
  } finally { h.close(); }
});

test("clicking a disabled window chooser cannot keep it locked after stopping sharing", async () => {
  {
    let currentSession = null;
    const second = {...sharedWindow, id: "window-2", title: "Second window"};
    const h = harness("stop-chooser", ({url, payload}) => {
      if (url.endsWith("/windows")) return {windows: [sharedWindow, second]};
      if (url.endsWith("/session")) currentSession = session({window: {id: payload.target.window_id}});
      if (url.endsWith("/stop")) currentSession = null;
      if (url.includes("/observation?")) return {observation: observation()};
      return {status: {...status(currentSession), foreground_supported: true}};
    });
    try {
      h.bind();
      await flush();
      const chooser = h.panel.querySelector("#desktop-window");
      chooser.value = JSON.stringify({kind: "window", id: sharedWindow.id});
      chooser.fire("change");
      h.panel.querySelector("#desktop-share").fire("click");
      await flush();
      chooser.disabled = true;
      // Disabled selects can receive pointer events without focus/blur.
      chooser.fire("pointerdown");
      h.panel.querySelector("#desktop-stop").fire("click");
      await flush();
      assert.equal(h.panel.querySelector("#desktop-status").textContent, "共享已停止");
      assert.equal(chooser.disabled, false, "stopped chooser remains disabled");
      assert.equal(desktop.desktopPanelInteracting(), false);
      chooser.value = JSON.stringify({kind: "window", id: second.id});
      chooser.fire("change");
      h.panel.querySelector("#desktop-share").fire("click");
      await flush();
      assert.equal(h.calls.filter(call => call.url.endsWith("/session")).at(-1).payload.target.window_id, second.id);
    } finally { h.close(); }
  }
});

test("zoom cancels a pending gesture and resumes fallback observations", async () => {
  const h = harness("zoom-gesture", ({url}) => {
    if (url.endsWith("/windows")) return {windows: []};
    if (url.includes("/observation?")) return {observation: foregroundObservation()};
    return {status: foregroundStatus(foregroundSession())};
  });
  try {
    const view = h.panel.querySelector("#desktop-viewport");
    view.clientWidth = 300;
    view.clientHeight = 150;
    h.bind();
    await flush();
    const before = h.calls.filter(call => call.url.includes("/observation?")).length;
    const image = h.panel.querySelector("#desktop-image");
    image.fire("pointerdown", {button: 0, pointerId: 1, clientX: 20, clientY: 20});
    const zoom = h.panel.querySelector("#desktop-zoom");
    zoom.value = "200";
    zoom.fire("input");
    image.fire("pointerup", {button: 0, pointerId: 1, clientX: 40, clientY: 40});
    h.tick();
    await flush();
    assert.equal(h.calls.filter(call => call.url.endsWith("/actions")).length, 0);
    assert.ok(h.calls.filter(call => call.url.includes("/observation?")).length > before);
    assert.equal(h.panel.querySelector("#desktop-zoom-value").textContent, "200%");
    h.panel.querySelector("#desktop-fit").fire("click");
    assert.equal(zoom.value, "100");
  } finally { h.close(); }
});

test("ctrl wheel zooms without sending remote input while plain wheel still scrolls the target", async () => {
  const h = harness("zoom-wheel", ({url}) => {
    if (url.endsWith("/windows")) return {windows: []};
    if (url.includes("/observation?")) return {observation: foregroundObservation()};
    return {status: foregroundStatus(foregroundSession())};
  });
  try {
    const view = h.panel.querySelector("#desktop-viewport");
    view.clientWidth = 300;
    view.clientHeight = 150;
    h.bind();
    await flush();
    const image = h.panel.querySelector("#desktop-image");
    const zoom = h.panel.querySelector("#desktop-zoom");
    const actions = () => h.calls.filter(call => call.url.endsWith("/actions"));
    image.focus();
    let prevented = false;
    image.fire("wheel", {
      clientX: 190, clientY: 140, deltaX: 0, deltaY: -1, deltaMode: 0, ctrlKey: true,
      preventDefault() { prevented = true; },
    });
    await flush();
    assert.equal(prevented, true);
    assert.equal(zoom.value, "125");
    assert.equal(h.panel.querySelector("#desktop-zoom-value").textContent, "125%");
    assert.equal(actions().length, 0, "local zoom must not become remote scroll input");
    image.fire("wheel", {clientX: 50, clientY: 50, deltaX: 0, deltaY: 80, deltaMode: 0});
    await flush();
    assert.equal(actions().length, 1);
    assert.equal(actions()[0].payload.kind, "scroll");
    zoom.value = "900";
    zoom.fire("input");
    await flush();
    assert.equal(zoom.value, "500");
    assert.equal(h.panel.querySelector("#desktop-zoom-value").textContent, "500%");
  } finally { h.close(); }
});

test("observation polling is single-flight; refresh and chat updates preserve the editor", async () => {
  let held = null;
  const h = harness("single-flight", ({url}) => {
    if (url.includes("/observation?")) return held ? held.promise : {observation: observation()};
    if (url.endsWith("/windows")) return {windows: []};
    return {status: status(session())};
  });
  try {
    h.bind();
    await flush();
    const editor = h.panel.querySelector("#desktop-text-input");
    editor.value = "unfinished draft";
    editor.focus();
    editor.fire("input");
    held = deferred();
    h.tick();
    await flush();
    const count = h.calls.filter(call => call.url.includes("/observation?")).length;
    h.panel.querySelector("#desktop-refresh").fire("click");
    h.document.fire("visibilitychange");
    assert.equal(desktop.refreshDesktopPanel(detail("single-flight"), h.notify), false);
    await flush();
    assert.equal(h.calls.filter(call => call.url.includes("/observation?")).length, count);
    held.resolve({observation: observation({id: "next"})});
    await flush();
    assert.equal(document.activeElement, editor);
    assert.equal(editor.value, "unfinished draft");
    assert.equal(editor.readOnly, false);
    h.document.hidden = true;
    h.tick();
    await flush();
    assert.equal(h.calls.filter(call => call.url.includes("/observation?")).length, count);
    desktop.stopDesktopPanel();
    assert.equal(h.timers.size, 0);
  } finally { h.close(); }
});

test("late task responses are aborted and cannot overwrite another task", async () => {
  const late = deferred();
  const h = harness("old-task", ({url}) => {
    if (url.includes("/old-task/")) return late.promise;
    return {status: {supported: false, reason: "new-task status", session: null}};
  });
  try {
    h.bind();
    await flush();
    h.changeTask("new-task");
    await flush();
    assert.equal(h.calls[0].options.signal.aborted, true);
    late.resolve({status: status(session())});
    await flush();
    assert.equal(h.panel.querySelector("#desktop-status").textContent, "new-task status");
    assert.equal(h.calls.filter(call => call.url.includes("/desktop")).length, 2);
    assert.ok(h.calls.filter(call => call.url.includes("/old-task/")).every(call => call.options.signal.aborted));
  } finally { h.close(); }
});

// Element-shaped actions were the background adapter's interface. Control now
// goes through the trusted surface, so no element action may be dispatched at
// all, however the picture is clicked.
test("no element action can be dispatched from the panel", async () => {
  const h = harness("no-element-actions", ({url}) => {
    if (url.includes("/observation?")) return {observation: observation({elements: [element]})};
    if (url.endsWith("/windows")) return {windows: []};
    return {status: status(session())};
  });
  try {
    h.bind();
    await flush();
    assert.match(h.panel.querySelector("#desktop-elements").innerHTML, /&lt;untrusted&gt;/);
    for (const selector of ["[data-desktop-action]", "#desktop-value-form", "#desktop-actions"]) {
      assert.equal(h.panel.querySelectorAll(selector).length, 0, `${selector} still exposes element control`);
    }
    h.panel.querySelector("#desktop-image").fire("click", {clientX: 40, clientY: 40});
    await flush();
    const actions = h.calls.filter(call => call.url.endsWith("/actions") && call.payload);
    assert.deepEqual(actions, [], "a picture click dispatched an element action");
  } finally { h.close(); }
});

test("stale observations, agent control and expired grants cannot invoke owner actions", async () => {
  for (const [id, shared, observed] of [
    ["stale", session(), observation({revision: 99})],
    ["agent", session({controller: "agent", claimed: true}), observation()],
    ["expired", session({expires_at: "2000-01-01T00:00:00Z"}), observation()],
  ]) {
    const h = harness(id, ({url}) => {
      if (url.includes("/observation?")) return {observation: observed};
      if (url.endsWith("/windows")) return {windows: []};
      return {status: status(shared)};
    });
    try {
      h.bind();
      await flush();
      h.panel.querySelector("#desktop-elements").fire("click", {target: new Node({desktopElement: element.id})});
      h.panel.querySelector("#desktop-actions").fire("click", {target: new Node({desktopAction: "invoke"})});
      await flush();
      assert.equal(h.calls.filter(call => call.payload).length, 0, id);
      if (id === "expired") assert.match(h.panel.querySelector("#desktop-status").textContent, /过期/);
    } finally { h.close(); }
  }
});

test("stop interrupts an in-flight operation without waiting for its response", async () => {
  const held = deferred();
  let stopped = false;
  const h = harness("urgent-stop", ({url}) => {
    if (url.endsWith("/actions")) return held.promise;
    if (url.endsWith("/stop")) stopped = true;
    if (url.includes("/observation?")) return {observation: observation()};
    if (url.endsWith("/windows")) return {windows: []};
    return {status: status(stopped ? null : session())};
  });
  try {
    h.bind();
    await flush();
    h.panel.querySelector("#desktop-text-input").value = "queued";
    h.panel.querySelector("#desktop-text-input").fire("input");
    h.panel.querySelector("#desktop-text-form").fire("submit");
    await flush();
    assert.equal(h.panel.querySelector("#desktop-stop").disabled, false);
    h.panel.querySelector("#desktop-stop").fire("click");
    await flush();
    // Stop revokes and closes the session; the pending text write cannot land.
    assert.equal(h.panel.querySelector("#desktop-status").textContent, "共享已停止");
    held.resolve({status: status(session())});
    await flush();
    assert.equal(h.panel.querySelector("#desktop-status").textContent, "共享已停止");
  } finally { h.close(); }
});

test("a control-conflict 403 refreshes authority without disabling revocation", async () => {
  let agentControl = false;
  const h = harness("control-conflict", ({url}) => {
    if (url.endsWith("/actions")) {
      agentControl = true;
      throw Object.assign(new Error("desktop_agent_control"), {status: 403, code: "desktop_agent_control"});
    }
    if (url.includes("/observation?")) return {observation: observation({revision: agentControl ? 2 : 1})};
    if (url.endsWith("/windows")) return {windows: []};
    return {status: status(session(agentControl ? {controller: "agent", revision: 2} : {}))};
  });
  try {
    h.bind();
    await flush();
    h.panel.querySelector("#desktop-text-input").value = "queued";
    h.panel.querySelector("#desktop-text-input").fire("input");
    h.panel.querySelector("#desktop-text-form").fire("submit");
    await flush();
    // A conflict means another participant took over: the panel must refresh
    // the authority it shows while leaving revocation reachable.
    assert.equal(h.panel.querySelector("#desktop-stop").disabled, false);
    await flush();
    assert.equal(h.panel.querySelector("#desktop-stop").disabled, false);
  } finally { h.close(); }
});

test("capture failure preserves accessible elements, while a rejected observation clears actions", async () => {
  let failed = false;
  const h = harness("capture-error", ({url}) => {
    if (url.includes("/observation?")) {
      if (failed) throw new Error("desktop_timeout");
      return {observation: observation({capture_error: "Window capture unavailable"})};
    }
    if (url.endsWith("/windows")) return {windows: []};
    return {status: status(session())};
  });
  try {
    h.bind();
    await flush();
    assert.equal(h.panel.querySelector("#desktop-capture-status").textContent, "Window capture unavailable");
    assert.equal(h.panel.querySelector("#desktop-preview").hidden, true);
    assert.match(h.panel.querySelector("#desktop-elements").innerHTML, /edit-1/);
    failed = true;
    h.tick();
    await flush();
    assert.equal(h.panel.querySelector("#desktop-element-count").textContent, "0");
    assert.equal(h.panel.querySelector("#desktop-error").textContent, "desktop_timeout");
    assert.equal(h.panel.querySelector("#desktop-stop").disabled, false);
  } finally { h.close(); }
});

test("shared control has no global browser handlers or clipboard/storage side effects", async () => {
  assert.doesNotMatch(source, /localStorage|sessionStorage|clipboard|dispatchEvent|console\./);
  const main = await readFile(resolve(root, "src/main.ts"), "utf8");
  assert.match(main, /state\.taskTool === "browser"\) \{\s*desktopTaskPage\.loaded\(\)\?\.refreshDesktopPanel/);
  assert.match(main, /state\.taskTool === "browser"\) desktopTaskPage\.loaded\(\)\?\.stopDesktopPanel/);
  assert.match(source, /credentials|api\.request/);
});

test("quarantined target remains observable but advertises no actions", async () => {
  const h = harness("quarantined", ({url}) => {
    if (url.includes("/observation?")) return {observation: observation({
      control_error: "desktop_focus_side_effect", elements: [{...element, actions: []}],
    })};
    if (url.endsWith("/windows")) return {windows: []};
    return {status: status(session())};
  });
  try {
    h.bind();
    await flush();
    assert.match(h.panel.querySelector("#desktop-error").textContent, /输入焦点变化/);
    assert.equal(h.panel.querySelector("#desktop-stop").disabled, false);
    h.panel.querySelector("#desktop-elements").fire("click", {target: new Node({desktopElement: element.id})});
    assert.doesNotMatch(h.panel.querySelector("#desktop-actions").innerHTML, /data-desktop-action/);
  } finally { h.close(); }
});

const foregroundStatus = value => ({supported: true, foreground_supported: true, shared_control_supported: true, session: value});
const foregroundObservation = (overrides = {}) => observation({
  elements: [], surface: "geometry-1", image: "aGVsbG8=",
  input_actions: ["click", "double_click", "move", "drag", "scroll", "text", "key", "focus"], ...overrides,
});
const foregroundSession = (overrides = {}) => session({mode: "foreground", ...overrides});

test("new desktop is default and foreground creation requires explicit consent", async () => {
  const h = harness("foreground-create", ({url}) => url.endsWith("/windows") ? {windows: []} : {status: foregroundStatus(null)});
  try {
    h.bind();
    await flush();
    assert.equal(h.panel.querySelector("#desktop-window").value, "");
    let prompt = "";
    window.confirm = message => { prompt = message; return false; };
    h.panel.querySelector("#desktop-new-desktop").fire("click");
    assert.match(prompt, /宿主鼠标/);
    assert.match(prompt, /新建并切换 Windows 桌面/);
    assert.equal(h.calls.filter(call => call.payload).length, 0);
    window.confirm = () => true;
    h.panel.querySelector("#desktop-new-desktop").fire("click");
    await flush();
    assert.deepEqual(h.calls.find(call => call.url.endsWith("/session")).payload,
      {target: {kind: "new-desktop"}, mode: "foreground", confirm_foreground: true, confirm_shared: true});
  } finally { h.close(); }
});

test("window menu remains untouched across polls, explicit refresh and chat updates", async () => {
  let nextWindows = [sharedWindow];
  const h = harness("stable-chooser", ({url}) => url.endsWith("/windows")
    ? {windows: nextWindows} : {status: foregroundStatus(null)});
  try {
    h.bind();
    await flush();
    const chooser = h.panel.querySelector("#desktop-window");
    chooser.focus();
    chooser.fire("pointerdown");
    chooser.fire("focus");
    const writes = {innerHTML: 0, value: 0, disabled: 0};
    for (const property of Object.keys(writes)) {
      let value = chooser[property];
      Object.defineProperty(chooser, property, {
        configurable: true, get: () => value, set: next => { value = next; writes[property]++; },
      });
    }
    for (let n = 0; n < 3; n++) {
      h.tick();
      await flush();
      assert.equal(desktop.refreshDesktopPanel(detail("stable-chooser"), h.notify), false);
      assert.equal(desktop.desktopPanelInteracting(), true);
    }
    assert.deepEqual(writes, {innerHTML: 0, value: 0, disabled: 0});
    assert.equal(h.calls.filter(call => call.url.endsWith("/windows")).length, 1);
    nextWindows = [];
    h.panel.querySelector("#desktop-refresh").fire("click");
    await flush();
    assert.deepEqual(writes, {innerHTML: 0, value: 0, disabled: 0});
    chooser.value = JSON.stringify({kind: "window", id: sharedWindow.id});
    chooser.fire("change");
    assert.equal(writes.value, 1, "only the simulated user selection wrote value");
    h.document.activeElement = null;
    chooser.fire("blur");
    assert.equal(writes.innerHTML, 1, "deferred options apply only after interaction ends");
    h.tick();
    await flush();
    h.tick();
    await flush();
    assert.equal(h.calls.filter(call => call.url.endsWith("/windows")).length, 2, "empty lists do not auto-refresh");
  } finally { h.close(); }
});

test("valid foreground actions stay enabled during status refresh and do not depend on elements", async () => {
  let held = null;
  const h = harness("foreground-poll", ({url}) => {
    if (url.endsWith("/windows")) return {windows: []};
    if (url.includes("/observation?")) return {observation: foregroundObservation()};
    if (!url.endsWith("/actions") && held) return held.promise;
    return {status: foregroundStatus(foregroundSession())};
  });
  try {
    h.bind();
    await flush();
    assert.equal(h.panel.querySelector("#desktop-focus").disabled, false);
    held = deferred();
    h.tick();
    await flush();
    assert.equal(h.panel.querySelector("#desktop-focus").disabled, false);
    h.panel.querySelector("#desktop-focus").fire("click");
    await flush();
    assert.equal(h.calls.find(call => call.url.endsWith("/actions")).payload.kind, "focus");
    assert.equal(h.panel.querySelector("#desktop-stop").disabled, false);
    held.resolve({status: foregroundStatus(foregroundSession())});
    await flush();
  } finally { h.close(); }
});

test("foreground gestures map image pixels and serialize without replaying busy input", async () => {
  let held = null;
  const h = harness("foreground-input", ({url}) => {
    if (url.endsWith("/windows")) return {windows: []};
    if (url.includes("/observation?")) return {observation: foregroundObservation()};
    if (url.endsWith("/actions") && held) return held.promise;
    return {status: foregroundStatus(foregroundSession())};
  });
  try {
    h.bind();
    await flush();
    const image = h.panel.querySelector("#desktop-image");
    const pointer = (type, x, y) => image.fire(type, {clientX: x, clientY: y, button: 0, pointerId: 1});
    pointer("pointerdown", 20, 30);
    pointer("pointerup", 20, 30);
    pointer("pointerdown", 20, 30);
    pointer("pointerup", 20, 30);
    await flush();
    const writes = () => h.calls.filter(call => call.url.endsWith("/actions"));
    assert.equal(writes().length, 2);
    assert.deepEqual(actionPayload(writes()[1]), actionPayload(writes()[0]));
    assert.notEqual(writes()[0].payload.action_id, writes()[1].payload.action_id);
    assert.deepEqual(actionPayload(writes()[0]), {
      session_id: "session-1", revision: 1, observation_id: "observation-1",
      element_id: "$surface", kind: "click", x: 10, y: 15, button: "left",
    });
    pointer("pointerdown", 20, 30);
    pointer("pointerup", 90, 100);
    await flush();
    assert.equal(writes().at(-1).payload.kind, "drag");
    assert.equal(writes().at(-1).payload.end_x, 45);
    image.focus();
    image.fire("wheel", {clientX: 50, clientY: 50, deltaX: -5000, deltaY: 5000, deltaMode: 0});
    await flush();
    assert.equal(writes().at(-1).payload.delta_y, 2400);
    assert.equal(writes().at(-1).payload.delta_x, -2400);
    held = deferred();
    image.fire("keydown", {key: "L", ctrlKey: true});
    await flush();
    const count = writes().length;
    image.fire("keydown", {key: "a"});
    image.fire("keydown", {key: "b"});
    pointer("pointerdown", 20, 30);
    pointer("pointerup", 90, 100);
    assert.equal(writes().length, count);
    held.resolve({status: foregroundStatus(foregroundSession())});
    held = null;
    await flush();
    h.tick();
    await flush();
    assert.equal(writes().length, count);
  } finally { h.close(); }
});

test("mobile touch gestures distinguish double click, right click, wheel and pinch", async () => {
  const h = harness("touch-gestures", ({url}) => {
    if (url.endsWith("/windows")) return {windows: []};
    if (url.includes("/observation?")) return {observation: foregroundObservation()};
    return {status: foregroundStatus(foregroundSession())};
  });
  try {
    const view = h.panel.querySelector("#desktop-viewport");
    view.clientWidth = 300;
    view.clientHeight = 150;
    h.bind();
    await flush();
    const image = h.panel.querySelector("#desktop-image");
    const tap = (pointerId, x, y) => {
      image.fire("pointerdown", {pointerType: "touch", pointerId, clientX: x, clientY: y, button: 0});
      image.fire("pointerup", {pointerType: "touch", pointerId, clientX: x, clientY: y, button: 0});
    };
    const writes = () => h.calls.filter(call => call.url.endsWith("/actions"));
    tap(1, 40, 50);
    tap(2, 40, 50);
    await flush();
    assert.equal(writes().length, 2);
    assert.deepEqual(writes().map(w => w.payload.kind), ["click", "click"]);
    assert.equal(writes()[0].payload.button, "left");

    image.fire("pointerdown", {pointerType: "touch", pointerId: 3, clientX: 90, clientY: 100, button: 0});
    image.fire("pointerdown", {pointerType: "touch", pointerId: 4, clientX: 150, clientY: 100, button: 0});
    image.fire("pointerup", {pointerType: "touch", pointerId: 4, clientX: 150, clientY: 100, button: 0});
    image.fire("pointerup", {pointerType: "touch", pointerId: 3, clientX: 90, clientY: 100, button: 0});
    await flush();
    assert.equal(writes().length, 3);
    assert.equal(writes()[2].payload.kind, "click");
    assert.equal(writes()[2].payload.button, "right");

    image.fire("pointerdown", {pointerType: "touch", pointerId: 5, clientX: 90, clientY: 120, button: 0});
    image.fire("pointerdown", {pointerType: "touch", pointerId: 6, clientX: 150, clientY: 120, button: 0});
    image.fire("pointermove", {pointerType: "touch", pointerId: 5, clientX: 90, clientY: 80});
    image.fire("pointermove", {pointerType: "touch", pointerId: 6, clientX: 150, clientY: 80});
    await flush();
    assert.equal(writes().length, 4);
    assert.equal(writes()[3].payload.kind, "scroll");
    assert.equal(writes()[3].payload.delta_y, 100);
    image.fire("pointermove", {pointerType: "touch", pointerId: 5, clientX: 90, clientY: 40});
    image.fire("pointermove", {pointerType: "touch", pointerId: 6, clientX: 150, clientY: 40});
    await flush();
    h.tick();
    await flush();
    const continuedScroll = writes().slice(4)
      .filter(call => call.payload.kind === "scroll")
      .reduce((total, call) => total + call.payload.delta_y, 0);
    assert.ok(writes().length > 4, "parallel movement sends scroll before pointer-up");
    assert.equal(continuedScroll, 100);
    image.fire("pointerup", {pointerType: "touch", pointerId: 6, clientX: 150, clientY: 40, button: 0});
    image.fire("pointerup", {pointerType: "touch", pointerId: 5, clientX: 90, clientY: 40, button: 0});
    await flush();
    const writesBeforePinch = writes().length;

    image.fire("pointerdown", {pointerType: "touch", pointerId: 7, clientX: 90, clientY: 100, button: 0});
    image.fire("pointerdown", {pointerType: "touch", pointerId: 8, clientX: 150, clientY: 100, button: 0});
    image.fire("pointermove", {pointerType: "touch", pointerId: 8, clientX: 210, clientY: 100});
    await flush();
    assert.equal(writes().length, writesBeforePinch, "one moving pointer must wait for the second before deciding");
    h.tick();
    await flush();
    assert.equal(writes().length, writesBeforePinch, "pinch must not send remote pointer input");
    assert.ok(Number(h.panel.querySelector("#desktop-zoom").value) > 100);
    image.fire("pointerup", {pointerType: "touch", pointerId: 8, clientX: 210, clientY: 100, button: 0});
    image.fire("pointerup", {pointerType: "touch", pointerId: 7, clientX: 90, clientY: 100, button: 0});
    await flush();
    assert.equal(writes().length, writesBeforePinch);
  } finally { h.close(); }
});

test("floating virtual mouse drags, expands and sends button and wheel input", async () => {
  const h = harness("virtual-wheel", ({url}) => {
    if (url.endsWith("/windows")) return {windows: []};
    if (url.includes("/observation?")) return {observation: foregroundObservation()};
    return {status: foregroundStatus(foregroundSession())};
  });
  try {
    h.bind();
    await flush();
    const mouse = h.panel.querySelector("#desktop-mouse");
    const toggle = h.panel.querySelector("#desktop-mouse-ball");
    const wheel = h.panel.querySelector("#desktop-mouse-panel");
    const pointerPad = h.panel.querySelector("#desktop-pointer-pad");
    const pointerMarker = h.panel.querySelector("#desktop-pointer");
    const speed = h.panel.querySelector("#desktop-wheel-speed");
    const opacity = h.panel.querySelector("#desktop-mouse-opacity");
    const opacityValue = h.panel.querySelector("#desktop-mouse-opacity-value");
    const mouseCore = h.panel.querySelector("#desktop-mouse-core");
    const writes = () => h.calls.filter(call => call.url.endsWith("/actions"));
    assert.equal(toggle.hidden, false);
    assert.equal(wheel.hidden, true);
    assert.equal(pointerMarker.hidden, true);
    toggle.fire("click");
    assert.equal(toggle.getAttribute("aria-expanded"), "true");
    assert.equal(wheel.hidden, false);
    assert.equal(pointerMarker.hidden, false);
    assert.equal(opacity.value, "70");
    assert.equal(opacityValue.textContent, "70%");
    assert.equal(mouseCore.style.opacity, "0.7");
    opacity.value = "55";
    opacity.fire("input");
    assert.equal(opacityValue.textContent, "55%");
    assert.equal(mouseCore.style.opacity, "0.55");
    h.panel.querySelector("#desktop-mouse-left").fire("click");
    await flush();
    assert.equal(writes().at(-1).payload.kind, "click");
    assert.equal(writes().at(-1).payload.button, "left");
    h.panel.querySelector("#desktop-mouse-right").fire("click");
    await flush();
    assert.equal(writes().at(-1).payload.kind, "click");
    assert.equal(writes().at(-1).payload.button, "right");
    h.panel.querySelector("#desktop-wheel-up").fire("click");
    await flush();
    assert.equal(writes().at(-1).payload.kind, "scroll");
    assert.equal(writes().at(-1).payload.delta_y, -240);
    assert.equal(speed.textContent, "2×");
    speed.fire("click");
    assert.equal(speed.textContent, "4×");
    h.panel.querySelector("#desktop-wheel-down").fire("click");
    await flush();
    assert.equal(writes().at(-1).payload.kind, "scroll");
    assert.equal(writes().at(-1).payload.delta_y, 480);
    speed.fire("click");
    assert.equal(speed.textContent, "1×");
    h.panel.querySelector("#desktop-wheel-up").fire("click");
    await flush();
    assert.equal(writes().at(-1).payload.delta_y, -120);
    pointerPad.fire("pointerdown", {pointerId: 10, clientX: 100, clientY: 100});
    pointerPad.fire("pointermove", {pointerId: 10, clientX: 130, clientY: 120});
    pointerPad.fire("pointerup", {pointerId: 10, clientX: 130, clientY: 120});
    await flush();
    assert.equal(writes().at(-1).payload.kind, "move");
    assert.ok(writes().at(-1).payload.x > 50);
    assert.ok(writes().at(-1).payload.y > 50);
    assert.equal(pointerMarker.style.left, "74%");
    assert.equal(pointerMarker.style.top, "66%");
    h.panel.querySelector("#desktop-mouse-left").fire("click");
    await flush();
    assert.equal(writes().at(-1).payload.kind, "click");
    assert.equal(writes().at(-1).payload.x, 74);
    assert.equal(writes().at(-1).payload.y, 66);
    toggle.fire("pointerdown", {pointerId: 12, clientX: 100, clientY: 100});
    toggle.fire("pointermove", {pointerId: 12, clientX: 70, clientY: 120});
    toggle.fire("pointerup", {pointerId: 12, clientX: 70, clientY: 120});
    assert.equal(mouse.style.left, "8px");
    assert.equal(wheel.hidden, false);
    toggle.fire("click");
    assert.equal(wheel.hidden, false, "synthetic click after a drag must not close the panel");
    toggle.fire("click");
    assert.equal(toggle.getAttribute("aria-expanded"), "false");
    assert.equal(wheel.hidden, true);
  } finally { h.close(); }
});

test("host cursor observation drives the visible virtual pointer", async () => {
  const h = harness("cursor-observation", ({url}) => {
    if (url.endsWith("/windows")) return {windows: []};
    if (url.includes("/observation?")) return {
      observation: foregroundObservation({cursor: {x: 25, y: 35, visible: true}}),
    };
    return {status: foregroundStatus(foregroundSession())};
  });
  try {
    h.bind();
    await flush();
    const pointer = h.panel.querySelector("#desktop-pointer");
    assert.equal(pointer.hidden, false);
    assert.equal(pointer.style.left, "25%");
    assert.equal(pointer.style.top, "35%");
  } finally { h.close(); }
});

test("keyboard capture is focused-surface-only and explicit Unicode text form preserves drafts", async () => {
  const h = harness("keyboard-scope", ({url}) => {
    if (url.endsWith("/windows")) return {windows: []};
    if (url.includes("/observation?")) return {observation: foregroundObservation()};
    return {status: foregroundStatus(foregroundSession())};
  });
  try {
    h.bind();
    await flush();
    const image = h.panel.querySelector("#desktop-image");
    let prevented = false;
    image.fire("keydown", {key: "a", preventDefault() { prevented = true; }});
    assert.equal(prevented, false);
    image.focus();
    image.fire("keydown", {key: "Delete", ctrlKey: true, altKey: true});
    image.fire("keydown", {key: "F4", ctrlKey: true, metaKey: true});
    image.fire("keydown", {key: "l", metaKey: true});
    image.fire("keydown", {key: "a", repeat: true});
    assert.equal(h.calls.filter(call => call.payload).length, 0);
    image.fire("keydown", {key: "ArrowLeft"});
    await flush();
    assert.deepEqual(h.calls.filter(call => call.payload).at(-1).payload.keys, ["LEFT"]);
    const text = h.panel.querySelector("#desktop-text-input");
    text.focus();
    text.value = "中文 😀";
    text.fire("input");
    h.tick();
    await flush();
    assert.equal(text.value, "中文 😀");
    assert.equal(document.activeElement, text);
    h.panel.querySelector("#desktop-text-form").fire("submit");
    await flush();
    assert.equal(h.calls.filter(call => call.payload).at(-1).payload.value, "中文 😀");
    assert.equal(text.value, "");
  } finally { h.close(); }
});

test("capture failures still expose advertised focus, unsupported inputs never send", async () => {
  const h = harness("foreground-minimized", ({url}) => {
    if (url.endsWith("/windows")) return {windows: []};
    if (url.includes("/observation?")) return {observation: foregroundObservation({
      image: "", width: 0, height: 0, capture_error: "minimized", input_actions: ["focus"],
    })};
    return {status: foregroundStatus(foregroundSession())};
  });
  try {
    h.bind();
    await flush();
    assert.equal(h.panel.querySelector("#desktop-focus").hidden, false);
    assert.equal(h.panel.querySelector("#desktop-focus").disabled, false);
    assert.equal(h.panel.querySelector("#desktop-text-form").hidden, true);
    h.panel.keys[0].fire("click");
    assert.equal(h.calls.filter(call => call.payload).length, 0);
    h.panel.querySelector("#desktop-focus").fire("click");
    await flush();
    assert.equal(h.calls.filter(call => call.payload).at(-1).payload.kind, "focus");
  } finally { h.close(); }
});

test("a gesture freezes its observed image despite an in-flight refresh", async () => {
  let held = null;
  const h = harness("gesture-refresh", ({url}) => {
    if (url.endsWith("/windows")) return {windows: []};
    if (url.includes("/observation?")) return held ? held.promise : {observation: foregroundObservation()};
    return {status: foregroundStatus(foregroundSession())};
  });
  try {
    h.bind();
    await flush();
    held = deferred();
    h.tick();
    await flush();
    const refreshing = h.calls.filter(call => call.url.includes("/observation?")).at(-1);
    const image = h.panel.querySelector("#desktop-image");
    image.fire("pointerdown", {clientX: 40, clientY: 40, button: 0, pointerId: 1});
    assert.equal(refreshing.options.signal.aborted, true);
    held.resolve({observation: foregroundObservation({id: "late-refresh"})});
    held = null;
    await flush();
    image.fire("pointerup", {clientX: 40, clientY: 40, button: 0, pointerId: 1});
    h.tick();
    await flush();
    const action = h.calls.find(call => call.url.endsWith("/actions"));
    assert.equal(action.payload.kind, "click");
    assert.equal(action.payload.observation_id, "observation-1");
  } finally { h.close(); }
});

test("rapid printable typing moves to a draft instead of being lost during a native action", async () => {
  let held = null;
  const h = harness("rapid-typing", ({url}) => {
    if (url.endsWith("/windows")) return {windows: []};
    if (url.includes("/observation?")) return {observation: foregroundObservation()};
    if (url.endsWith("/actions") && held) return held.promise;
    return {status: foregroundStatus(foregroundSession())};
  });
  try {
    h.bind();
    await flush();
    const image = h.panel.querySelector("#desktop-image");
    image.focus();
    held = deferred();
    image.fire("keydown", {key: "l", ctrlKey: true});
    await flush();
    image.fire("keydown", {key: "g"});
    const editor = h.panel.querySelector("#desktop-text-input");
    assert.equal(document.activeElement, editor);
    assert.equal(editor.value, "g");
    editor.value = "github.com";
    editor.fire("input");
    assert.equal(h.calls.filter(call => call.url.endsWith("/actions")).length, 1);
    held.resolve({status: foregroundStatus(foregroundSession())});
    held = null;
    await flush();
    h.tick();
    await flush();
    assert.equal(editor.value, "github.com");
    assert.equal(document.activeElement, editor);
    assert.equal(h.calls.filter(call => call.url.endsWith("/actions")).length, 1);
    h.panel.querySelector("#desktop-text-form").fire("submit");
    await flush();
    assert.equal(h.calls.filter(call => call.url.endsWith("/actions")).at(-1).payload.value, "github.com");
  } finally { h.close(); }
});

test("text edited while an earlier submission runs is neither dropped nor duplicated", async () => {
  const held = deferred();
  let hold = true;
  const h = harness("text-submit-race", ({url}) => {
    if (url.endsWith("/windows")) return {windows: []};
    if (url.includes("/observation?")) return {observation: foregroundObservation()};
    if (url.endsWith("/actions") && hold) return held.promise;
    return {status: foregroundStatus(foregroundSession())};
  });
  try {
    h.bind();
    await flush();
    const editor = h.panel.querySelector("#desktop-text-input");
    editor.value = "first";
    editor.fire("input");
    h.panel.querySelector("#desktop-text-form").fire("submit");
    await flush();
    assert.equal(editor.value, "");
    editor.value = "next";
    editor.fire("input");
    held.resolve({status: foregroundStatus(foregroundSession())});
    hold = false;
    await flush();
    assert.equal(editor.value, "next");
    h.panel.querySelector("#desktop-text-form").fire("submit");
    await flush();
    assert.deepEqual(h.calls.filter(call => call.url.endsWith("/actions")).map(call => call.payload.value), ["first", "next"]);
  } finally { h.close(); }
});

test("failed text is returned to the editor and oversized text never reaches the host", async () => {
  let revision = 1;
  const h = harness("text-failure", ({url}) => {
    if (url.endsWith("/windows")) return {windows: []};
    if (url.includes("/observation?")) return {observation: foregroundObservation({revision})};
    if (url.endsWith("/actions")) {
      revision++;
      throw Object.assign(new Error("failed"), {code: "desktop_input_partial"});
    }
    return {status: foregroundStatus(foregroundSession({revision}))};
  });
  try {
    h.bind();
    await flush();
    const editor = h.panel.querySelector("#desktop-text-input");
    editor.value = "中".repeat(2000);
    editor.fire("input");
    assert.equal(h.panel.querySelector("#desktop-text-form button").disabled, true);
    h.panel.querySelector("#desktop-text-form").fire("submit");
    await flush();
    assert.equal(h.calls.filter(call => call.url.endsWith("/actions")).length, 0);
    editor.value = "recoverable";
    editor.fire("input");
    h.panel.querySelector("#desktop-text-form").fire("submit");
    await flush();
    assert.equal(editor.value, "recoverable");
    assert.match(h.panel.querySelector("#desktop-error").textContent, /部分输入可能已经生效/);
    assert.equal(h.calls.filter(call => call.url.endsWith("/actions")).length, 1);
    h.tick();
    await flush();
    assert.equal(editor.value, "recoverable", "same-owner recovery must retain unsent/recoverable text");
    assert.match(h.panel.querySelector("#desktop-error").textContent, /部分输入可能已经生效/,
      "refresh must not erase the uncertain-action warning");
  } finally { h.close(); }
});

function framePacket(overrides = {}, bytes = new Uint8Array([255, 216, 255, 217])) {
  const metadata = {type: "frame", capture_ms: 40, interval_ms: 100, observation: foregroundObservation({
    image: "", mime: "image/jpeg", width: 2560, height: 1440,
    preview_width: 320, preview_height: 180, ...overrides,
  })};
  const json = new TextEncoder().encode(JSON.stringify(metadata));
  const buffer = new ArrayBuffer(4 + json.length + bytes.length);
  new DataView(buffer).setUint32(0, json.length, false);
  new Uint8Array(buffer, 4, json.length).set(json);
  new Uint8Array(buffer, 4 + json.length).set(bytes);
  return buffer;
}

test("binary frame parser bounds metadata, images, mime and logical/preview sizes", () => {
  const frame = desktop.parseDesktopFrame(framePacket());
  assert.equal(frame.observation.width, 2560);
  assert.equal(frame.observation.preview_width, 320);
  assert.equal(frame.bytes.length, 4);
  assert.throws(() => desktop.parseDesktopFrame(new ArrayBuffer(3)));
  const badLength = framePacket();
  new DataView(badLength).setUint32(0, 65537);
  assert.throws(() => desktop.parseDesktopFrame(badLength));
  assert.throws(() => desktop.parseDesktopFrame(framePacket({mime: "text/html"})));
  assert.throws(() => desktop.parseDesktopFrame(framePacket({mime: "image/svg+xml"})));
  assert.throws(() => desktop.parseDesktopFrame(framePacket({preview_width: 3000})));
  assert.throws(() => desktop.parseDesktopFrame(framePacket({width: -1})));
  assert.throws(() => desktop.parseDesktopFrame(framePacket({image: "base64-not-allowed"})));
  assert.throws(() => desktop.parseDesktopFrame(framePacket({}, new Uint8Array(8 * 1024 * 1024 + 1))));
});

test("adaptive video uses bounded downgrade/recovery hysteresis and explicit modes", () => {
  let adaptive = {level: 1, slow: 0, fast: 0};
  adaptive = desktop.adaptDesktopVideo(adaptive, 900, 400000, 80);
  assert.equal(adaptive.level, 1);
  adaptive = desktop.adaptDesktopVideo(adaptive, 900, 400000, 80);
  assert.equal(adaptive.level, 2);
  for (let i = 0; i < 7; i++) adaptive = desktop.adaptDesktopVideo(adaptive, 100, 20000, 5);
  assert.equal(adaptive.level, 2);
  adaptive = desktop.adaptDesktopVideo(adaptive, 100, 20000, 5);
  assert.equal(adaptive.level, 1);
  for (let i = 0; i < 30; i++) adaptive = desktop.adaptDesktopVideo(adaptive, 2000, 500000, 100);
  assert.equal(adaptive.level, 4);
  assert.deepEqual(desktop.desktopFrameOptions("auto", adaptive.level),
    {max_width: 320, max_height: 180, quality: 35, interval_ms: 500});
  assert.equal(desktop.desktopFrameOptions("quality", 4).max_width, 1920);
  assert.equal(desktop.desktopFrameOptions("bandwidth", 0).max_width, 640);
});

test("HTTP previews carry view and compressed options; independent actions reuse displayed frames with unique IDs", async () => {
  const h = harness("view-ids", ({url}) => {
    if (url.endsWith("/windows")) return {windows: []};
    if (url.includes("/observation?")) return {observation: foregroundObservation()};
    return {status: foregroundStatus(foregroundSession())};
  });
  try {
    h.bind();
    await flush();
    const query = new URL(h.calls.find(call => call.url.includes("/observation?")).url, "http://localhost").searchParams;
    assert.match(query.get("view_id"), /^[a-f0-9]{32}$/);
    assert.equal(query.get("max_width"), "1440");
    assert.equal(query.get("max_height"), "810");
    assert.equal(query.get("quality"), "76");
    h.panel.querySelector("#desktop-focus").fire("click");
    await flush();
    h.panel.querySelector("#desktop-focus").fire("click");
    await flush();
    const writes = h.calls.filter(call => call.url.endsWith("/actions"));
    assert.equal(writes.length, 2);
    assert.equal(writes[0].payload.view_id, query.get("view_id"));
    assert.equal(writes[1].payload.observation_id, writes[0].payload.observation_id);
    assert.notEqual(writes[1].payload.action_id, writes[0].payload.action_id);
    h.changeTask("different-view");
    await flush();
    const next = new URL(h.calls.filter(call => call.url.includes("/observation?")).at(-1).url, "http://localhost").searchParams;
    assert.notEqual(next.get("view_id"), query.get("view_id"));
  } finally { h.close(); }
});

function socketHarness(id, onAction) {
  const originals = {WebSocket: globalThis.WebSocket, Image: globalThis.Image, location: globalThis.location};
  const sockets = [];
  let decode = () => Promise.resolve();
  class Socket {
    static OPEN = 1;
    readyState = 0;
    sent = [];
    constructor(url) { this.url = String(url); sockets.push(this); }
    send(data) { this.sent.push(JSON.parse(data)); }
    open() { this.readyState = 1; this.onopen?.(); }
    message(data) { this.onmessage?.({data}); }
    close() { this.readyState = 3; this.onclose?.(); }
  }
  globalThis.WebSocket = Socket;
  globalThis.location = {href: "https://aha.example.test/"};
  globalThis.Image = class extends Node {
    naturalWidth = 320;
    naturalHeight = 180;
    decode() { return decode(); }
  };
  const currentStatus = {...foregroundStatus(foregroundSession()), stream_supported: true};
  const h = harness(id, ({url}) => {
    if (url.endsWith("/actions") && onAction) return onAction();
    if (url.endsWith("/windows")) return {windows: []};
    if (url.includes("/observation?")) return {observation: foregroundObservation({id: "http-preview"})};
    return {status: currentStatus};
  });
  return {
    h, sockets, currentStatus,
    setDecode(callback) { decode = callback; },
    ready() {
      const socket = sockets.at(-1);
      socket.open();
      socket.message(JSON.stringify({type: "ready", protocol: 1, status: currentStatus}));
      return socket;
    },
    close() {
      h.close();
      for (const [key, value] of Object.entries(originals)) {
        if (value === undefined) delete globalThis[key]; else globalThis[key] = value;
      }
    },
  };
}

test("socket start carries CSRF only in text; frame ACK follows decode and gestures freeze logical coordinates", async () => {
  const fixture = socketHarness("socket-frame");
  const {h} = fixture;
  api.setCSRF("test-only-csrf");
  try {
    h.bind();
    await flush();
    const socket = fixture.ready();
    assert.match(socket.url, /^wss:/);
    assert.doesNotMatch(socket.url, /test-only-csrf|csrf_token/);
    assert.equal(socket.sent[0].type, "start");
    assert.equal(socket.sent[0].csrf_token, "test-only-csrf");
    assert.match(socket.sent[0].view_id, /^[a-f0-9]{32}$/);
    const decoding = deferred();
    fixture.setDecode(() => decoding.promise);
    socket.message(framePacket());
    await flush();
    assert.equal(socket.sent.filter(message => message.type === "ack").length, 0);
    decoding.resolve();
    await flush();
    assert.equal(socket.sent.at(-1).type, "ack");
    const image = h.panel.querySelector("#desktop-image");
    assert.match(image.src, /^blob:/);
    const firstSrc = image.src;
    image.fire("pointerdown", {clientX: 25, clientY: 50, pointerId: 1, button: 0});
    socket.message(framePacket({id: "newer-but-frozen"}));
    await flush();
    assert.equal(image.src, firstSrc);
    assert.equal(socket.sent.at(-1).frame_id, "newer-but-frozen");
    image.fire("pointerup", {clientX: 75, clientY: 100, pointerId: 1, button: 0});
    await flush();
    const action = h.calls.find(call => call.url.endsWith("/actions")).payload;
    assert.equal(action.observation_id, "observation-1");
    assert.equal(action.x, 320);
    assert.equal(action.y, 360);
    assert.equal(action.end_x, 960);
    assert.equal(action.end_y, 720);
    assert.equal(action.view_id, socket.sent[0].view_id);
  } finally { api.setCSRF(); fixture.close(); }
});

test("malformed stream downgrades to compressed HTTP, hidden/unmount releases URLs and stops reconnect", async () => {
  const fixture = socketHarness("socket-cleanup");
  const {h} = fixture;
  const revoke = URL.revokeObjectURL;
  const revoked = [];
  URL.revokeObjectURL = url => { revoked.push(url); revoke(url); };
  try {
    h.bind();
    await flush();
    const socket = fixture.ready();
    socket.message(framePacket());
    await flush();
    const blob = h.panel.querySelector("#desktop-image").src;
    socket.message(new ArrayBuffer(2));
    await flush();
    assert.equal(socket.readyState, 3);
    assert.ok(revoked.includes(blob));
    assert.ok(h.calls.some(call => call.url.includes("/observation?") && call.url.includes("max_width=")));
    assert.match(h.panel.querySelector("#desktop-video-metrics").textContent, /HTTP/);
    h.document.hidden = true;
    h.document.fire("visibilitychange");
    assert.equal(h.timers.size, 0);
    assert.equal(h.panel.querySelector("#desktop-preview").hidden, true);
    desktop.stopDesktopPanel();
    assert.equal(h.timers.size, 0);
  } finally { fixture.close(); URL.revokeObjectURL = revoke; }
});

test("expired or unauthorized streams cannot reconnect or retain valid input snapshots", async () => {
  const fixture = socketHarness("socket-denied");
  const {h} = fixture;
  try {
    h.bind();
    await flush();
    const socket = fixture.ready();
    socket.message(framePacket());
    await flush();
    socket.message(JSON.stringify({type: "error", error: "desktop_csrf_invalid"}));
    await flush();
    assert.equal(socket.readyState, 3);
    assert.equal(h.panel.querySelector("#desktop-preview").hidden, true);
    h.panel.querySelector("#desktop-focus").fire("click");
    assert.equal(h.calls.filter(call => call.payload).length, 0);
    h.tick();
    await flush();
    assert.equal(fixture.sockets.length, 1);
  } finally { fixture.close(); }
});

test("hidden page cancels pending decode, releases every Blob once and rechecks status before reconnecting", async () => {
  const fixture = socketHarness("socket-hidden");
  const {h} = fixture;
  const create = URL.createObjectURL;
  const revoke = URL.revokeObjectURL;
  const created = [];
  const revoked = [];
  URL.createObjectURL = value => { const url = create(value); created.push(url); return url; };
  URL.revokeObjectURL = url => { revoked.push(url); revoke(url); };
  try {
    h.bind();
    await flush();
    const socket = fixture.ready();
    const decoding = deferred();
    fixture.setDecode(() => decoding.promise);
    socket.message(new Blob([framePacket()]));
    await flush();
    assert.equal(created.length, 1);
    h.document.hidden = true;
    h.document.fire("visibilitychange");
    assert.equal(socket.readyState, 3);
    assert.equal(h.timers.size, 0);
    decoding.resolve();
    await flush();
    assert.deepEqual(revoked, created);
    const before = h.calls.length;
    fixture.currentStatus.session = null;
    h.document.hidden = false;
    h.document.fire("visibilitychange");
    await flush();
    assert.ok(h.calls.length > before);
    assert.equal(fixture.sockets.length, 1, "revoked session must not reconnect");
  } finally {
    fixture.close();
    URL.createObjectURL = create;
    URL.revokeObjectURL = revoke;
  }
});

test("hiding during text input restores uncertain text without replaying it on return", async () => {
  const pending = deferred();
  const h = harness("hidden-text", ({url}) => {
    if (url.endsWith("/windows")) return {windows: []};
    if (url.includes("/observation?")) return {observation: foregroundObservation()};
    if (url.endsWith("/actions")) return pending.promise;
    return {status: foregroundStatus(foregroundSession())};
  });
  try {
    h.bind();
    await flush();
    const editor = h.panel.querySelector("#desktop-text-input");
    editor.value = "pending";
    editor.fire("input");
    h.panel.querySelector("#desktop-text-form").fire("submit");
    await flush();
    editor.value = " next";
    editor.fire("input");
    h.document.hidden = true;
    h.document.fire("visibilitychange");
    pending.resolve({status: foregroundStatus(foregroundSession())});
    await flush();
    h.document.hidden = false;
    h.document.fire("visibilitychange");
    await flush();
    assert.equal(editor.value, "pending next");
    assert.match(h.panel.querySelector("#desktop-error").textContent, /结果未确认/);
    assert.equal(h.calls.filter(call => call.url.endsWith("/actions")).length, 1);
  } finally { h.close(); }
});

const sharedTargets = {
  windows: [sharedWindow, {...sharedWindow, id: "other-window", title: "Other"}],
  desktops: [{id: "desktop-one", name: "Desktop 1", current: true}, {id: "desktop-two", name: "Desktop 2", current: false}],
  monitors: [{id: "monitor-left", name: "Left", x: -1920, y: 0, width: 1920, height: 1080, primary: false},
    {id: "monitor-main", name: "Main", x: 0, y: 0, width: 2560, height: 1440, primary: true}],
  desktop_switch_supported: true,
};

test("real task tool renderer removes redundant shell header and keeps two persistent control rows", async () => {
  const {renderTaskToolPanel} = await import(pathToFileURL(resolve(root, "build/task_tools.js")));
  const html = renderTaskToolPanel("browser", detail("real-header"), "main", "", "split", "", false, "", desktop.renderDesktopPanel);
  assert.doesNotMatch(html, /task-tool-panel-head|desktop-task-header|id="close-task-tool"|id="toggle-task-tool-mode"/);
  assert.equal((html.match(/id="task-tool-panel-body"/g) || []).length, 1);
  assert.doesNotMatch(html, /class="desktop-session"|class="desktop-tools"|class="desktop-video-toolbar"/);
  assert.equal((html.match(/class="desktop-picture-bar"/g) || []).length, 1);
  assert.equal((html.match(/class="desktop-input-bar"/g) || []).length, 1);
  assert.ok(html.indexOf('id="desktop-picture-controls"') < html.indexOf('id="task-tool-panel-body"'));
  assert.ok(html.indexOf('id="desktop-fullscreen"') > html.indexOf('class="desktop-observation"'));
  assert.ok(html.indexOf('id="desktop-input"') > html.indexOf('id="desktop-viewport"'));
  assert.ok(html.indexOf('id="desktop-operations-popover"') < html.indexOf('id="desktop-input"'));
  assert.match(html, /desktop-popover" role="dialog"/);
});

test("target metadata groups and explicit monitor selection produce direct owner-authorized switch", async () => {
  let currentSession = foregroundSession({claimed: true});
  const h = harness("target-switch", ({url, payload}) => {
    if (url.endsWith("/targets")) return {targets: sharedTargets};
    if (url.endsWith("/switch")) currentSession = foregroundSession({id: "new-session", window: {
      id: "opaque-desktop-monitor-target", title: "Desktop 2", process: "Windows", desktop_id: payload.target.desktop_id, monitor_id: payload.target.monitor_id,
    }});
    if (url.includes("/observation?")) return {observation: foregroundObservation({session_id: currentSession.id})};
    return {status: {...foregroundStatus(currentSession), targets_supported: true}};
  });
  try {
    h.bind();
    await flush();
    h.panel.querySelector("#desktop-change-target").fire("click");
    await flush();
    assert.equal(h.calls.filter(call => call.url.endsWith("/targets")).length, 1);
    assert.ok(!h.calls.some(call => call.url.endsWith("/windows")));
    const chooser = h.panel.querySelector("#desktop-window");
    assert.match(chooser.innerHTML, /optgroup label="已有桌面"/);
    assert.match(chooser.innerHTML, /optgroup label="窗口"/);
    assert.doesNotMatch(chooser.innerHTML, /新建桌面/);
    assert.equal(chooser.disabled, false);
    const monitor = h.panel.querySelector("#desktop-monitor");
    assert.equal(monitor.value, "monitor-main");
    chooser.value = JSON.stringify({kind: "desktop", id: "desktop-two"});
    chooser.fire("change");
    monitor.value = "monitor-left";
    monitor.fire("change");
    window.confirm = () => false;
    h.panel.querySelector("#desktop-share").fire("click");
    assert.equal(h.calls.filter(call => call.payload).length, 0);
    window.confirm = () => true;
    h.panel.querySelector("#desktop-share").fire("click");
    await flush();
    const writes = h.calls.filter(call => call.payload);
    assert.equal(writes.length, 1);
    assert.ok(writes[0].url.endsWith("/switch"));
    assert.deepEqual(writes[0].payload, {session_id: "session-1", revision: 1,
      target: {kind: "desktop", desktop_id: "desktop-two", monitor_id: "monitor-left"},
      mode: "foreground", confirm_foreground: true, confirm_shared: true});
    assert.equal(currentSession.controller, "shared");
    assert.equal(currentSession.claimed, false);
    assert.match(h.panel.querySelector("#desktop-status").textContent, /共同控制/);
  } finally { h.close(); }
});

test("stop cancels pending target switch and a late success cannot re-enable old or new input", async () => {
  const switching = deferred();
  let stopped = false;
  const h = harness("switch-stop", ({url}) => {
    if (url.endsWith("/targets")) return {targets: sharedTargets};
    if (url.endsWith("/switch")) return switching.promise;
    if (url.endsWith("/stop")) stopped = true;
    if (url.includes("/observation?")) return {observation: foregroundObservation()};
    return {status: {...foregroundStatus(stopped ? null : foregroundSession()), targets_supported: true}};
  });
  try {
    h.bind();
    await flush();
    h.panel.querySelector("#desktop-change-target").fire("click");
    await flush();
    const chooser = h.panel.querySelector("#desktop-window");
    chooser.value = JSON.stringify({kind: "window", id: "other-window"});
    chooser.fire("change");
    const image = h.panel.querySelector("#desktop-image");
    image.fire("pointerdown", {clientX: 40, clientY: 40, pointerId: 1, button: 0});
    h.panel.querySelector("#desktop-share").fire("click");
    await flush();
    assert.equal(h.panel.querySelector("#desktop-preview").hidden, true);
    assert.equal(h.panel.querySelector("#desktop-stop").disabled, false);
    image.fire("pointerup", {clientX: 80, clientY: 80, pointerId: 1, button: 0});
    h.panel.querySelector("#desktop-stop").fire("click");
    await flush();
    assert.equal(h.calls.find(call => call.url.endsWith("/switch")).options.signal.aborted, true);
    switching.resolve({status: {...foregroundStatus(foregroundSession({id: "late-new-session"})), targets_supported: true}});
    await flush();
    assert.match(h.panel.querySelector("#desktop-status").textContent, /已停止/);
    assert.ok(!h.calls.some(call => call.url.endsWith("/actions")));
  } finally { h.close(); }
});

test("failed selection refreshes revoked status, and unsupported desktop switching fails closed", async () => {
  let revoked = false;
  const h = harness("switch-failure", ({url}) => {
    if (url.endsWith("/targets")) return {targets: {...sharedTargets, desktop_switch_supported: false, desktop_reason: "Unavailable"}};
    if (url.endsWith("/switch")) { revoked = true; throw new Error("Selection failed"); }
    if (url.includes("/observation?")) return {observation: foregroundObservation()};
    return {status: {...foregroundStatus(revoked ? null : foregroundSession()), targets_supported: true}};
  });
  try {
    h.bind();
    await flush();
    h.panel.querySelector("#desktop-change-target").fire("click");
    await flush();
    h.panel.querySelector("#desktop-new-desktop").fire("click");
    assert.ok(!h.calls.some(call => call.payload));
    const chooser = h.panel.querySelector("#desktop-window");
    chooser.value = JSON.stringify({kind: "desktop", id: "desktop-two"});
    chooser.fire("change");
    h.panel.querySelector("#desktop-share").fire("click");
    assert.ok(!h.calls.some(call => call.payload));
    chooser.value = JSON.stringify({kind: "window", id: "other-window"});
    chooser.fire("change");
    h.panel.querySelector("#desktop-share").fire("click");
    await flush();
    assert.equal(h.panel.querySelector("#desktop-stop").disabled, true);
    assert.equal(h.panel.querySelector("#desktop-error").textContent, "Selection failed");
    assert.ok(h.calls.at(-1).url.endsWith("/desktop") || h.calls.at(-1).url.endsWith("/targets"));
  } finally { h.close(); }
});

test("desktop listeners are removed on stop and rebind without removing unrelated listeners", async () => {
  let currentSession = foregroundSession();
  const h = harness("listener-lifetime", ({url, payload}) => {
    if (url.endsWith("/windows")) return {windows: []};
    if (url.includes("/observation?")) return {observation: foregroundObservation({revision: currentSession.revision})};
    return {status: foregroundStatus(currentSession)};
  });
  try {
    h.bind();
    await flush();
    let externalClicks = 0;
    const focus = h.panel.querySelector("#desktop-focus");
    const external = () => { externalClicks++; };
    focus.addEventListener("click", external);
    const stale = [...focus.listeners.get("click")].filter(callback => callback !== external);
    for (let cycle = 0; cycle < 3; cycle++) {
      desktop.stopDesktopPanel();
      assert.equal(focus.listeners.get("click").size, 1, "only unrelated listener survives");
      for (const callback of stale) callback({target: focus});
      focus.fire("click");
      assert.equal(h.calls.filter(call => call.url.endsWith("/actions")).length, cycle);
      h.bind();
      await flush();
      assert.equal(focus.listeners.get("click").size, 2, "one desktop and one unrelated listener");
      focus.fire("click");
      await flush();
    }
    assert.equal(externalClicks, 6);
    assert.equal(h.calls.filter(call => call.url.endsWith("/actions")).length, 3);
  } finally { h.close(); }
});

test("native target errors and desktop_reason use exact codes without adding prefixes", async () => {
  const cases = [
    ["desktop_monitor_changed", /显示器.*变化/],
    ["desktop_monitor_required", /请选择.*显示器/],
    ["desktop_monitor_unavailable", /显示器不可用/],
    ["desktop_foreground_outside_monitor", /不在共享显示器/],
    ["desktop_enumeration_unavailable", /无法读取虚拟桌面列表/],
    ["desktop_state_inconsistent", /桌面状态不一致/],
    ["desktop_switch_unverified", /未能确认桌面切换/],
    ["desktop_switch_limit", /安全步数限制/],
  ];
  for (const [code, message] of cases) {
    const h = harness(`error-${code}`, ({url}) => {
      if (url.endsWith("/targets")) return {targets: {...sharedTargets, desktop_reason: code}};
      if (url.includes("/observation?")) return {observation: foregroundObservation()};
      if (url.endsWith("/actions")) throw Object.assign(new Error(code), {code});
      return {status: {...foregroundStatus(foregroundSession()), targets_supported: true}};
    });
    try {
      h.bind();
      await flush();
      h.panel.querySelector("#desktop-change-target").fire("click");
      await flush();
      assert.match(h.panel.querySelector("#desktop-target-reason").textContent, message);
      h.panel.querySelector("#desktop-focus").fire("click");
      await flush();
      assert.match(h.panel.querySelector("#desktop-error").textContent, message);
    } finally { h.close(); }
  }
});

test("generic key input rejects cross-desktop chords but allows Run", async () => {
  const h = harness("desktop-key-boundary", ({url}) => {
    if (url.endsWith("/windows")) return {windows: []};
    if (url.includes("/observation?")) return {observation: foregroundObservation()};
    return {status: foregroundStatus(foregroundSession())};
  });
  try {
    h.bind();
    await flush();
    const image = h.panel.querySelector("#desktop-image");
    image.focus();
    for (const key of ["d", "D", "ArrowLeft", "ArrowRight", "F4"]) {
      image.fire("keydown", {key, ctrlKey: true, metaKey: true});
    }
    await flush();
    assert.equal(h.calls.filter(call => call.url.endsWith("/actions")).length, 0);
    image.fire("keydown", {key: "r", metaKey: true});
    await flush();
    assert.deepEqual(h.calls.find(call => call.url.endsWith("/actions")).payload.keys, ["WIN", "R"]);
  } finally { h.close(); }
});

test("shared controls are labeled and stage fullscreen lives on the live observation overlay", async () => {
  const {renderTaskToolPanel} = await import(pathToFileURL(resolve(root, "build/task_tools.js")));
  const html = renderTaskToolPanel("browser", detail("left-controls"), "main", "", "split", "", false, "", desktop.renderDesktopPanel);
  for (const marker of ['id="desktop-stop"', 'id="desktop-focus"']) {
    assert.ok(html.includes(marker));
    assert.equal(html.split(marker).length - 1, 1);
  }
  assert.doesNotMatch(html, /data-desktop-controller/);
  assert.doesNotMatch(source, /"\/control"|data-desktop-controller|requestFullscreen/);
  assert.doesNotMatch(html, /id="toggle-task-tool-mode"|task-tool-panel-head/);
  assert.match(html, /desktop-header-controls" role="group" aria-label="共享控制操作"/);
  assert.match(html, /id="desktop-focus" title="恢复焦点"[^>]*>.*<span>恢复焦点<\/span>/);
  assert.match(html, /class="desktop-stage-overlay"[^>]*>[\s\S]*id="desktop-fullscreen"[^>]*aria-label="画面全屏"/);
  assert.doesNotMatch(html, /desktop-picture-popover/);
  assert.match(html, /id="desktop-picture-controls" class="desktop-picture-bar" role="group" aria-label="画质与缩放"/);
});

test("direct focus icon remains visible but unsupported or Agent-owned focus is disabled", async () => {
  for (const [id, shared, inputActions] of [
    ["focus-unshared", null, []],
    ["focus-background", session(), []],
    ["focus-unsupported", foregroundSession(), ["key"]],
    ["focus-agent-owned", foregroundSession({controller: "agent"}), ["focus"]],
    ["focus-owner", foregroundSession(), ["focus"]],
  ]) {
    const h = harness(id, ({url}) => {
      if (url.endsWith("/windows")) return {windows: []};
      if (url.includes("/observation?")) return {observation: foregroundObservation({input_actions: inputActions})};
      return {status: foregroundStatus(shared)};
    });
    try {
      h.bind();
      await flush();
      const focus = h.panel.querySelector("#desktop-focus");
      assert.equal(focus.hidden, false);
      assert.equal(focus.disabled, id !== "focus-owner");
      focus.fire("click");
      await flush();
      assert.equal(h.calls.filter(call => call.url.endsWith("/actions")).length, id === "focus-owner" ? 1 : 0);
      assert.ok(h.panel.querySelector("#desktop-picture-controls").title.includes("自动"));
    } finally { h.close(); }
  }
});

test("cross-desktop windows show escaped desktop labels and require supported foreground consent", async () => {
  const remoteWindow = {...sharedWindow, id: "other-desktop-window", desktop_id: "desktop-two",
    desktop_name: '<Review & "notes">', other_desktop: true};
  for (const switchSupported of [true, false]) {
    const h = harness(`cross-desktop-${switchSupported}`, ({url}) => {
      if (url.endsWith("/targets")) return {targets: {...sharedTargets, windows: [sharedWindow, remoteWindow], desktop_switch_supported: switchSupported}};
      return {status: {...foregroundStatus(null), targets_supported: true}};
    });
    try {
      let confirmed = "";
      window.confirm = message => { confirmed = message; return false; };
      h.bind();
      await flush();
      const chooser = h.panel.querySelector("#desktop-window");
      assert.match(chooser.innerHTML, /&lt;Review &amp; &quot;notes&quot;&gt;（其他桌面）/);
      const remoteOption = chooser.innerHTML.match(/<option[^>]*other-desktop-window[^>]*>/)[0];
      // Crossing desktops is Owner-only and needs the desktop-switch grant.
      const allowed = switchSupported;
      assert.equal(remoteOption.includes("disabled"), !allowed);
      chooser.value = JSON.stringify({kind: "window", id: remoteWindow.id});
      chooser.fire("change");
      h.tick();
      await flush();
      assert.equal(h.calls.filter(call => call.payload).length, 0, "selection/polling cannot switch desktops");
      assert.equal(h.panel.querySelector("#desktop-share").disabled, !allowed);
      h.panel.querySelector("#desktop-share").fire("click");
      assert.equal(h.calls.filter(call => call.payload).length, 0);
      if (allowed) {
        assert.match(confirmed, /将切换到窗口所属桌面：<Review & "notes">/);
        window.confirm = () => true;
        h.panel.querySelector("#desktop-share").fire("click");
        await flush();
        assert.deepEqual(h.calls.find(call => call.url.endsWith("/session")).payload,
          {target: {kind: "window", window_id: remoteWindow.id}, mode: "foreground", confirm_foreground: true, confirm_shared: true});
      } else assert.equal(confirmed, "", "unavailable targets cannot request consent");
    } finally { h.close(); }
  }
});

test("legacy windows without other_desktop remain selectable and an unswitched desktop stays disabled", async () => {
  const h = harness("cross-desktop-mode-change", ({url}) => {
    if (url.endsWith("/targets")) return {targets: {...sharedTargets, windows: [sharedWindow,
      {...sharedWindow, id: "remote", desktop_id: "desktop-two", other_desktop: true}]}};
    return {status: {...foregroundStatus(null), targets_supported: true}};
  });
  try {
    h.bind();
    await flush();
    const chooser = h.panel.querySelector("#desktop-window");
    assert.match(chooser.innerHTML, /Desktop 2（其他桌面）/);
    chooser.value = JSON.stringify({kind: "window", id: "remote"});
    chooser.fire("change");
    assert.equal(h.panel.querySelector("#desktop-share").disabled, false);
    chooser.value = JSON.stringify({kind: "window", id: sharedWindow.id});
    chooser.fire("change");
    assert.equal(h.panel.querySelector("#desktop-share").disabled, false);
  } finally { h.close(); }
});

test("authorized frames survive foreground control errors while every input path stays disabled", async () => {
  for (const code of ["desktop_foreground_unavailable", "desktop_foreground_changed"]) {
    const h = harness(`readonly-frame-${code}`, ({url}) => {
      if (url.endsWith("/windows")) return {windows: []};
      if (url.includes("/observation?")) return {observation: foregroundObservation({control_error: code, input_actions: []})};
      return {status: foregroundStatus(foregroundSession())};
    });
    try {
      h.bind();
      await flush();
      assert.equal(h.panel.querySelector("#desktop-preview").hidden, false);
      const image = h.panel.querySelector("#desktop-image");
      assert.match(image.src, /^data:image\/png;base64,/);
      assert.equal(image.getAttribute("aria-disabled"), "true");
      assert.equal(h.panel.querySelector("#desktop-focus").disabled, true);
      assert.equal(h.panel.querySelector("#desktop-text-form button").disabled, true);
      assert.equal(h.panel.querySelector("#desktop-stop").disabled, false);
      const editor = h.panel.querySelector("#desktop-text-input");
      editor.value = "retain pending draft";
      editor.fire("input");
      image.focus();
      image.fire("pointerdown", {clientX: 20, clientY: 20, pointerId: 1, button: 0});
      image.fire("pointerup", {clientX: 80, clientY: 80, pointerId: 1, button: 0});
      image.fire("keydown", {key: "Enter"});
      image.fire("wheel", {clientX: 20, clientY: 20, deltaY: 80, deltaX: 0});
      h.panel.querySelector("#desktop-focus").fire("click");
      h.panel.querySelector("#desktop-text-form").fire("submit");
      h.tick();
      await flush();
      assert.equal(h.calls.filter(call => call.url.endsWith("/actions")).length, 0);
      assert.equal(h.panel.querySelector("#desktop-preview").hidden, false);
      assert.equal(editor.value, "retain pending draft");
      assert.match(h.panel.querySelector("#desktop-error").textContent, /前台窗口/);
    } finally { h.close(); }
  }
});

test("new capture access rejection codes have safe user-facing messages", async () => {
  for (const code of ["desktop_target_state_unavailable", "desktop_target_process_unavailable", "desktop_target_token_unavailable",
    "desktop_target_foreign_session", "desktop_target_foreign_user", "desktop_foreground_unavailable", "desktop_elevated_target",
    "desktop_background_control_changed", "desktop_background_child_unverifiable",
    "desktop_browser_accessibility_unavailable", "desktop_browser_scope_changed", "desktop_browser_page_unavailable"]) {
    const h = harness(`access-code-${code}`, () => { throw Object.assign(new Error(code), {code}); });
    try {
      h.bind();
      await flush();
      const message = h.panel.querySelector("#desktop-error").textContent;
      assert.ok(message && !message.includes("desktop_"), code);
      if (code.startsWith("desktop_background_")) assert.doesNotMatch(message, /目标窗口已关闭/);
      if (code === "desktop_foreground_unavailable") {
        assert.doesNotMatch(message, /仍可查看/);
        assert.equal(h.panel.querySelector("#desktop-preview").hidden, true);
      }
    } finally { h.close(); }
  }
});

test("unsupported servers and legacy exclusive sessions never silently gain shared access", async () => {
  for (const [id, supported, shared] of [
    ["old-server", undefined, null],
    ["unsupported-server", false, session()],
    ["legacy-owner", true, session({controller: "owner"})],
    ["legacy-agent", true, session({controller: "agent", claimed: true})],
  ]) {
    const h = harness(id, ({url}) => {
      if (url.endsWith("/windows")) return {windows: [sharedWindow]};
      if (url.includes("/observation?")) return {observation: foregroundObservation()};
      return {status: {...foregroundStatus(shared), shared_control_supported: supported}};
    });
    try {
      let confirmations = 0;
      window.confirm = () => { confirmations++; return true; };
      h.bind();
      await flush();
      assert.equal(h.panel.querySelector("#desktop-new-desktop").disabled, true);
      h.panel.querySelector("#desktop-new-desktop").fire("click");
      h.panel.querySelector("#desktop-share").fire("click");
      h.panel.querySelector("#desktop-focus").fire("click");
      await flush();
      assert.equal(confirmations, 0);
      assert.equal(h.calls.filter(call => call.payload).length, 0);
      assert.match(h.panel.querySelector("#desktop-status").textContent, supported ? /停止后重新共享/ : /不支持共同控制/);
      if (shared) assert.equal(h.panel.querySelector("#desktop-stop").disabled, false);
    } finally { h.close(); }
  }
});

test("sharing requires one explicit joint-access consent", async () => {
  {
    const h = harness("joint-consent", ({url}) => {
      if (url.endsWith("/windows")) return {windows: [sharedWindow]};
      return {status: foregroundStatus(null)};
    });
    try {
      h.bind();
      await flush();
      const chooser = h.panel.querySelector("#desktop-window");
      chooser.value = JSON.stringify({kind: "window", id: sharedWindow.id});
      chooser.fire("change");
      let confirmations = 0;
      window.confirm = message => { confirmations++; assert.match(message, /Main Agent 和 Owner 共同查看并操作/); return false; };
      h.panel.querySelector("#desktop-share").fire("click");
      assert.equal(h.calls.filter(call => call.payload).length, 0);
      window.confirm = message => { confirmations++; assert.match(message, /无需交接控制权/); return true; };
      h.panel.querySelector("#desktop-share").fire("click");
      await flush();
      assert.equal(confirmations, 2);
      const writes = h.calls.filter(call => call.payload);
      assert.equal(writes.length, 1);
      assert.deepEqual(writes[0].payload, {target: {kind: "window", window_id: sharedWindow.id},
        mode: "foreground", confirm_foreground: true, confirm_shared: true});
    } finally { h.close(); }
  }
});

test("Agent claim preserves Owner input, draft, revision and the existing image stream", async () => {
  const fixture = socketHarness("shared-claim");
  const {h} = fixture;
  try {
    h.bind();
    await flush();
    const socket = fixture.ready();
    socket.message(framePacket());
    await flush();
    const image = h.panel.querySelector("#desktop-image");
    const src = image.src;
    const editor = h.panel.querySelector("#desktop-text-input");
    editor.value = "Owner can assist";
    editor.fire("input");
    for (const claimed of [true, false, true]) {
      fixture.currentStatus.session = {...fixture.currentStatus.session, claimed};
      socket.message(JSON.stringify({type: "status", status: fixture.currentStatus}));
      await flush();
      assert.equal(socket.readyState, 1);
      assert.equal(fixture.sockets.length, 1);
      assert.equal(image.src, src);
      assert.equal(editor.value, "Owner can assist");
      assert.equal(editor.readOnly, false);
      assert.equal(h.panel.querySelector("#desktop-focus").disabled, false);
      assert.equal(fixture.currentStatus.session.revision, 1);
    }
    h.panel.querySelector("#desktop-focus").fire("click");
    await flush();
    assert.equal(h.calls.filter(call => call.url.endsWith("/actions")).length, 1);
    assert.equal(h.calls.filter(call => call.url.endsWith("/control")).length, 0);
    assert.equal(socket.readyState, 1);
  } finally { fixture.close(); }
});

test("cooperative busy and stale-frame errors refresh observations without retrying input", async () => {
  for (const code of ["desktop_busy", "desktop_stale_observation", "desktop_shared_control"]) {
    const h = harness(`shared-error-${code}`, ({url}) => {
      if (url.endsWith("/windows")) return {windows: []};
      if (url.includes("/observation?")) return {observation: foregroundObservation()};
      if (url.endsWith("/actions")) throw Object.assign(new Error(code), {code});
      return {status: foregroundStatus(foregroundSession({claimed: true}))};
    });
    try {
      h.bind();
      await flush();
      h.panel.querySelector("#desktop-focus").fire("click");
      await flush();
      for (let i = 0; i < 3; i++) { h.tick(); await flush(); }
      assert.equal(h.calls.filter(call => call.url.endsWith("/actions")).length, 1);
      assert.equal(h.calls.filter(call => call.url.endsWith("/control")).length, 0);
      assert.equal(h.panel.querySelector("#desktop-stop").disabled, false);
      assert.ok(h.panel.querySelector("#desktop-error").textContent);
    } finally { h.close(); }
  }
});



test("an unverifiable password mask withholds the frame", async () => {
  const h = harness("password-mask", ({url}) => {
    if (url.endsWith("/windows")) return {windows: []};
    if (url.includes("/observation?")) return {observation: observation({image: "", capture_error: "password_bounds_unavailable"})};
    return {status: foregroundStatus(session())};
  });
  try {
    h.bind();
    await flush();
    assert.equal(h.panel.querySelector("#desktop-preview").hidden, true);
    assert.match(h.panel.querySelector("#desktop-capture-status").textContent, /无法验证密码遮罩位置/);
    assert.equal(h.panel.querySelector("#desktop-image").getAttribute("src"), null);
  } finally { h.close(); }
});

test("desktop panel notifies shared-control status changes across poll and stop", async () => {
  const {hasActiveSharedControlTarget} = await import(pathToFileURL(resolve(root, "build/task_tools.js")));
  let currentSession = null;
  const h = harness("shared-indicator", ({url}) => {
    if (url.endsWith("/windows")) return {windows: [sharedWindow]};
    if (url.endsWith("/stop")) {
      currentSession = null;
      return {status: status(null)};
    }
    if (url.includes("/observation?")) return {observation: observation()};
    return {status: status(currentSession)};
  });
  const updates = [];
  try {
    const task = detail("shared-indicator");
    desktop.renderDesktopPanel(task);
    desktop.bindDesktopPanel(task, h.notify, update => updates.push(update));
    await flush();
    assert.ok(updates.length >= 1);
    assert.equal(hasActiveSharedControlTarget(updates.at(-1)), false);

    currentSession = session({task_id: "shared-indicator", expires_at: "0001-01-01T00:00:00Z"});
    h.tick();
    await flush();
    assert.equal(hasActiveSharedControlTarget(updates.at(-1)), true);

    h.panel.querySelector("#desktop-stop").fire("click");
    await flush();
    assert.equal(hasActiveSharedControlTarget(updates.at(-1)), false);
  } finally { h.close(); }
});

test("shared control auto-selects browser mode when only browser is active, keeps desktop when active, and supports top switcher", async () => {
  // 1. Only active browser grant -> automatically enters browser mode on init.
  {
    const h = harness("auto-browser-only", ({url}) => {
      if (url.endsWith("/browser")) {
        return {browser: {grants: [{id: "browser_grant_1", status: "active", session: {state: "ready"}}], profiles: [], tabs: []}};
      }
      if (url.endsWith("/windows")) return {windows: []};
      return {status: status(null)};
    });
    try {
      h.bind();
      await flush();
      await flush();
      assert.equal(h.panel.querySelector("#desktop-browser-target").hidden, false);
      assert.equal(h.panel.querySelector("#desktop-browser-control").hidden, false);
      assert.equal(h.panel.surfaces[0].getAttribute("aria-pressed"), "false");
      assert.equal(h.panel.surfaces[0].dot.hidden, true);
      assert.equal(h.panel.surfaces[1].getAttribute("aria-pressed"), "true");
      assert.equal(h.panel.surfaces[1].dot.hidden, false);
    } finally { h.close(); }
  }

  // 2. Only active desktop session -> stays in desktop mode with desktop dot lit.
  {
    const h = harness("auto-desktop-only", ({url}) => {
      if (url.endsWith("/browser")) return {browser: {grants: [], profiles: [], tabs: []}};
      if (url.endsWith("/windows")) return {windows: [sharedWindow]};
      if (url.includes("/observation?")) return {observation: observation()};
      return {status: status(session({task_id: "auto-desktop-only"}))};
    });
    try {
      h.bind();
      await flush();
      assert.equal(h.panel.querySelector("#desktop-browser-target").hidden, true);
      assert.equal(h.panel.surfaces[0].getAttribute("aria-pressed"), "true");
      assert.equal(h.panel.surfaces[0].dot.hidden, false);
      assert.equal(h.panel.surfaces[1].getAttribute("aria-pressed"), "false");
      assert.equal(h.panel.surfaces[1].dot.hidden, true);
    } finally { h.close(); }
  }

  // 3. Both desktop and browser active -> starts on desktop, both dots lit, top switcher toggles cleanly and updates the inline pickers.
  {
    const h = harness("auto-both-active", ({url}) => {
      if (url.endsWith("/browser")) {
        return {browser: {grants: [{id: "browser_grant_2", status: "active", session: {state: "ready"}}], profiles: [], tabs: []}};
      }
      if (url.endsWith("/windows")) return {windows: [sharedWindow]};
      if (url.includes("/observation?")) return {observation: observation()};
      return {status: status(session({task_id: "auto-both-active"}))};
    });
    try {
      h.bind();
      await flush();
      assert.equal(h.panel.querySelector("#desktop-browser-target").hidden, true);
      assert.equal(h.panel.surfaces[0].dot.hidden, false);
      assert.equal(h.panel.surfaces[1].dot.hidden, false);

      h.panel.surfaces[1].fire("click");
      await flush();
      assert.equal(h.panel.querySelector("#desktop-browser-target").hidden, false);
      assert.equal(h.panel.surfaces[1].getAttribute("aria-pressed"), "true");
      assert.equal(h.panel.surfaces[0].getAttribute("aria-pressed"), "false");

      h.panel.surfaces[0].fire("click");
      await flush();
      assert.equal(h.panel.querySelector("#desktop-browser-target").hidden, true);
      assert.equal(h.panel.surfaces[0].getAttribute("aria-pressed"), "true");
      assert.equal(h.panel.surfaces[1].getAttribute("aria-pressed"), "false");
    } finally { h.close(); }
  }
});

test("returning to Desktop retries an interrupted first window list and ignores its late result", async () => {
  const first = deferred();
  let reads = 0;
  const h = harness("interrupted-picker", ({url}) => {
    if (url.endsWith("/browser")) return {browser: {profiles: [], grants: [], tabs: []}};
    if (url.endsWith("/windows")) return ++reads === 1 ? first.promise : {windows: [sharedWindow]};
    return {status: status(null)};
  });
  try {
    h.bind();
    await flush();
    assert.equal(reads, 1);
    h.panel.surfaces[1].fire("click");
    h.panel.surfaces[0].fire("click");
    await flush();
    assert.equal(reads, 2);
    first.resolve({windows: []});
    await flush();
    assert.match(h.panel.querySelector("#desktop-window").innerHTML, /editor.exe/);
    assert.equal(h.calls.some(call => call.options.method === "POST"), false);
  } finally { h.close(); }
});

test("switching to browser mode closes desktop WebSocket stream and pauses /observation polling until returning to desktop mode", async () => {
  // 1. WebSocket stream path
  {
    const fixture = socketHarness("pause-stream-on-browser");
    const {h} = fixture;
    try {
      h.bind();
      await flush();
      const firstSocket = fixture.ready();
      assert.equal(firstSocket.readyState, 1);
      assert.equal(fixture.sockets.length, 1);

      // Switch to browser mode: closes WebSocket and never opens a new one or polls /observation.
      h.panel.surfaces[1].fire("click");
      await flush();
      assert.equal(firstSocket.readyState, 3, "desktop WebSocket must close when entering browser mode");
      const obsBefore = h.calls.filter(call => call.url.includes("/observation?")).length;
      h.tick();
      await flush();
      h.tick();
      await flush();
      assert.equal(fixture.sockets.length, 1, "must not open desktop WebSocket while in browser mode");
      assert.equal(h.calls.filter(call => call.url.includes("/observation?")).length, obsBefore,
        "must not fetch desktop /observation while in browser mode");

      // Switch back to desktop mode: immediately resumes WebSocket stream.
      h.panel.surfaces[0].fire("click");
      await flush();
      assert.equal(fixture.sockets.length, 2, "switching back to desktop mode must reconnect WebSocket stream");
    } finally { fixture.close(); }
  }

  // 2. HTTP /observation polling path (stream_supported: false)
  {
    const h = harness("pause-http-obs-on-browser", ({url}) => {
      if (url.endsWith("/browser")) return {browser: {grants: [], profiles: [], tabs: []}};
      if (url.endsWith("/windows")) return {windows: [sharedWindow]};
      if (url.includes("/observation?")) return {observation: foregroundObservation()};
      return {status: {...foregroundStatus(foregroundSession()), stream_supported: false}};
    });
    try {
      h.bind();
      await flush();
      const obsInitial = h.calls.filter(call => call.url.includes("/observation?")).length;
      assert.ok(obsInitial >= 1);

      h.panel.surfaces[1].fire("click");
      await flush();
      const obsPaused = h.calls.filter(call => call.url.includes("/observation?")).length;
      h.tick();
      await flush();
      h.tick();
      await flush();
      assert.equal(h.calls.filter(call => call.url.includes("/observation?")).length, obsPaused,
        "HTTP desktop /observation polling must stay paused in browser mode");

      h.panel.surfaces[0].fire("click");
      await flush();
      assert.ok(h.calls.filter(call => call.url.includes("/observation?")).length > obsPaused,
        "returning to desktop mode must resume /observation polling");
    } finally { h.close(); }
  }
});

test("S1: returning to a task in browser mode restarts low-frequency desktop status polling so display dot updates", async () => {
  let desktopLive = true;
  const h = harness("s1-browser-rebind-schedule", ({url}) => {
    if (url.endsWith("/browser")) return {browser: {grants: [], profiles: [], tabs: []}};
    if (url.endsWith("/windows")) return {windows: [sharedWindow]};
    if (url.includes("/observation?")) return {observation: foregroundObservation()};
    return {status: {...foregroundStatus(desktopLive ? foregroundSession() : null), stream_supported: false}};
  });
  try {
    h.bind();
    await flush();
    // Enter browser mode while desktop session is active.
    h.panel.surfaces[1].fire("click");
    await flush();
    assert.equal(h.panel.surfaces[0].dot.hidden, false);

    // Simulate switching away to another task and coming back to this task (still in browserMode with cached state.status).
    desktop.stopDesktopPanel();
    desktopLive = false;
    const statusCallsBefore = h.calls.filter(call => call.url.endsWith("/desktop")).length;
    const obsBefore = h.calls.filter(call => call.url.includes("/observation?")).length;
    h.bind();
    await flush();
    // Low-frequency timer must have been scheduled by bindDesktopPanel (else schedule(binding)).
    h.tick();
    await flush();
    const statusCallsAfter = h.calls.filter(call => call.url.endsWith("/desktop")).length;
    assert.ok(statusCallsAfter > statusCallsBefore, "re-entering task in browser mode must schedule desktop status poll");
    assert.equal(h.calls.filter(call => call.url.includes("/observation?")).length, obsBefore,
      "low-frequency check in browser mode must not fetch /observation");
    assert.equal(h.panel.surfaces[0].dot.hidden, true,
      "desktop green dot must clear once low-frequency poll sees ended desktop session");
  } finally { h.close(); }
});

test("desktop stage viewport fullscreen toggles cleanly, keeps Escape & coordinate mapping, and exits on stop/task switch", async () => {
  let currentSession = foregroundSession();
  const h = harness("stage-viewport-fullscreen", ({url}) => {
    if (url.endsWith("/windows")) return {windows: [sharedWindow]};
    if (url.includes("/observation?")) return {observation: foregroundObservation({width: 1000, height: 500, input_actions: ["click", "key", "text"]})};
    if (url.endsWith("/stop")) { currentSession = null; return {status: foregroundStatus(null)}; }
    if (url.endsWith("/actions")) return {status: foregroundStatus(currentSession), observation: foregroundObservation({width: 1000, height: 500, input_actions: ["click", "key", "text"]})};
    return {status: foregroundStatus(currentSession)};
  });
  try {
    h.bind();
    await flush();
    const observation = h.panel.querySelector(".desktop-observation");
    const button = h.panel.querySelector("#desktop-fullscreen");
    const statusLabel = h.panel.querySelector("#desktop-fullscreen-status");
    const image = h.panel.querySelector("#desktop-image");
    const viewport = h.panel.querySelector("#desktop-viewport");
    viewport.clientWidth = 500;
    viewport.clientHeight = 250;

    assert.equal(button.hidden, false);
    assert.equal(button.getAttribute("aria-pressed"), "false");
    assert.equal(observation.classList.contains("is-stage-fullscreen"), false);

    // Enter viewport fullscreen without browser Fullscreen API.
    button.fire("click");
    assert.equal(observation.classList.contains("is-stage-fullscreen"), true);
    assert.equal(h.panel.classList.contains("stage-fullscreen-host"), true);
    assert.equal(h.document.body.classList.contains("shared-stage-fullscreen"), true);
    assert.equal(button.getAttribute("aria-pressed"), "true");
    assert.equal(button.getAttribute("aria-label"), "退出全屏");
    assert.equal(statusLabel.hidden, false);
    assert.equal(desktop.desktopPanelInteracting(), true);

    // Escape forwards to the remote desktop instead of exiting viewport fullscreen.
    image.focus();
    image.fire("keydown", {key: "Escape"});
    await flush();
    assert.equal(observation.classList.contains("is-stage-fullscreen"), true);
    assert.deepEqual(actionPayload(h.calls.find(call => call.url.endsWith("/actions"))).keys, ["ESC"]);

    // Resize container to fullscreen dimensions and verify pointer coordinate mapping.
    viewport.clientWidth = 1600;
    viewport.clientHeight = 800;
    image.getBoundingClientRect = () => ({left: 100, top: 50, width: 1000, height: 500});
    image.fire("pointerdown", {pointerId: 1, pointerType: "mouse", button: 0, clientX: 600, clientY: 300});
    image.fire("pointerup", {pointerId: 1, pointerType: "mouse", button: 0, clientX: 600, clientY: 300});
    h.tick();
    await flush();
    const clickCall = h.calls.filter(call => call.url.endsWith("/actions")).at(-1);
    assert.equal(actionPayload(clickCall).kind, "click");
    assert.equal(actionPayload(clickCall).x, 500);
    assert.equal(actionPayload(clickCall).y, 250);

    // Stopping sharing automatically exits stage fullscreen and clears host classes.
    h.panel.querySelector("#desktop-stop").fire("click");
    await flush();
    assert.equal(observation.classList.contains("is-stage-fullscreen"), false);
    assert.equal(h.document.body.classList.contains("shared-stage-fullscreen"), false);
    assert.equal(button.hidden, true);

    // Re-enter fullscreen on an active shared task, then switch tasks -> must auto-exit cleanly.
    currentSession = foregroundSession({id: "session-2"});
    h.changeTask("stage-viewport-fullscreen-2");
    await flush();
    h.panel.querySelector("#desktop-fullscreen").fire("click");
    assert.equal(h.panel.querySelector(".desktop-observation").classList.contains("is-stage-fullscreen"), true);
    h.changeTask("other-task");
    assert.equal(h.document.body.classList.contains("shared-stage-fullscreen"), false);
  } finally { h.close(); }
});

test("sharing conflicts identify the holder without taking control", async () => {
  for (const [code, holder, message] of [
    ["desktop_foreground_in_use", {task_code: "task-1240", task_title: "<编辑器>"}, "桌面共享正被 task-1240（<编辑器>） 占用"],
    ["desktop_window_in_use", {task_code: "task-1240"}, "此窗口正由 task-1240 共享"],
    ["desktop_foreground_in_use", undefined, "其他 Task 正在进行前台控制"],
  ]) {
    const h = harness("conflict-" + message, ({url}) => {
      if (url.endsWith("/windows")) return {windows: [sharedWindow]};
      if (url.endsWith("/session")) throw Object.assign(new Error(code), {status: 409, code, body: {occupied_by: holder}});
      return {status: status(null)};
    });
    try {
      h.bind();
      await flush();
      const chooser = h.panel.querySelector("#desktop-window");
      chooser.value = JSON.stringify({kind: "window", id: sharedWindow.id});
      chooser.fire("change");
      h.panel.querySelector("#desktop-share").fire("click");
      await flush();
      assert.equal(h.panel.querySelector("#desktop-error").textContent, message);
      assert.deepEqual(h.notices.at(-1), ["error", message]);
      assert.ok(!h.calls.some(call => /\/(stop|control)$/.test(call.url)));
    } finally { h.close(); }
  }
});

test("newer decode can overtake a stalled frame without a visual or receipt rollback", async () => {
  const fixture = socketHarness("reordered");
  const {h} = fixture;
  try {
    h.bind();
    await flush();
    const socket = fixture.ready();
    const held = deferred();
    fixture.setDecode(() => held.promise);
    socket.message(framePacket({id: "slow"}));
    fixture.setDecode(() => Promise.resolve());
    socket.message(framePacket({id: "fast"}));
    await flush();
    const image = h.panel.querySelector("#desktop-image");
    const fast = image.src;
    assert.equal(socket.sent.at(-1).frame_id, "fast");
    held.resolve();
    await flush();
    assert.equal(socket.sent.at(-1).frame_id, "slow");
    assert.equal(image.src, fast);
    h.panel.querySelector("#desktop-focus").fire("click");
    await flush();
    assert.equal(h.calls.find(c => c.payload)?.payload.observation_id, "fast");
  } finally { fixture.close(); }
});

test("immediate click, bounded serialized wheel and exact second click survive delayed HTTP only on the original surface", async () => {
  for (const reason of ["ok", "blur", "failed", "replaced", "resized", "restricted", "revoked", "lost", "expired", "overflow"]) {
    const held = deferred();
    const fixture = socketHarness("held-" + reason, () => held.promise);
    const {h} = fixture;
    const now = Date.now;
    try {
      h.bind();
      await flush();
      const socket = fixture.ready();
      socket.message(framePacket());
      await flush();
      const image = h.panel.querySelector("#desktop-image");
      const previous = image.src;
      const point = {clientX: 25, clientY: 50, pointerId: 1, button: 0};
      const click = () => { image.fire("pointerdown", point); image.fire("pointerup", point); };
      const writes = () => h.calls.filter(c => c.url.endsWith("/actions")).map(c => c.payload);
      click();
      assert.equal(writes().length, 1, "no timer or microtask before dispatch");
      click();
      socket.message(framePacket({id: "fresh"}));
      await flush();
      assert.notEqual(image.src, previous, "video updates before HTTP confirmation");
      for (let i = 0; i < 8; i++) image.fire("wheel", {...point, deltaX: 0, deltaY: 120});
      assert.equal(writes().length, 1);
      if (reason === "blur") image.fire("blur");
      if (reason === "failed") held.reject(new Error("uncertain"));
      if (reason === "lost") socket.close();
      if (reason === "expired") Date.now = () => now() + 500;
      if (reason === "replaced") socket.message(framePacket({id: "next", surface: "other"}));
      if (reason === "restricted") socket.message(framePacket({id: "next", input_actions: ["focus"]}));
      if (reason === "resized") socket.message(framePacket({id: "next", width: 2500}));
      if (reason === "revoked") socket.message(JSON.stringify({type: "status", status: foregroundStatus(null)}));
      if (reason === "overflow") for (let i = 0; i < 100; i++) click();
      held.resolve({status: fixture.currentStatus});
      await flush();
      if (reason === "ok") {
        assert.deepEqual(writes().map(a => a.kind), ["click","click","scroll"]);
        assert.deepEqual(writes().map(a => a.observation_id), ["observation-1","observation-1","fresh"]);
        assert.equal(writes()[2].delta_y, 960);
        assert.equal(new Set(writes().map(a => a.action_id)).size, 3);
      } else if (reason === "overflow") assert.equal(writes().length, 5);
      else assert.equal(writes().length, 1, reason);
    } finally { Date.now = now; fixture.close(); }
  }
});

test("dense text is stable and failed promotions back off", () => {
  let adaptive = {level: 1, slow: 0, fast: 0};
  const run = (n, cycle, size) => {
    for (let i = 0; i < n; i++) adaptive = desktop.adaptDesktopVideo(adaptive, cycle, size, 5);
  };
  run(40, 80, 450000);
  assert.equal(adaptive.level, 1);
  run(8, 80, 90000);
  assert.equal(adaptive.level, 0);
  run(2, 500, 600000);
  run(15, 80, 90000);
  assert.equal(adaptive.level, 1);
  run(1, 80, 90000);
  assert.equal(adaptive.level, 0);
});

test("HTTP feedback gets a turn during serialized input and revalidates queued receipts", async () => {
  for (const reason of ["ok", "slow", "blur", "surface", "revoked", "stop", "rejected", "gesture"]) {
    const first = deferred(), second = deferred(), preview = deferred();
    let reads = 0, writes = 0, stopped = false;
    const status = foregroundStatus(foregroundSession());
    const h = harness("http-feedback-" + reason, ({url}) => {
      if (url.endsWith("/windows")) return {windows: []};
      if (url.endsWith("/actions")) return ++writes === 1 ? first.promise : second.promise;
      if (url.includes("/observation?")) {
        if (++reads === 2) return preview.promise;
        return {observation: foregroundObservation({id: "http-" + reads})};
      }
      if (url.endsWith("/stop")) stopped = true;
      return {status: stopped ? foregroundStatus(null) : status};
    });
    const now = Date.now;
    try {
      h.bind();
      await flush();
      const image = h.panel.querySelector("#desktop-image");
      const point = {clientX: 25, clientY: 50, pointerId: 1, button: 0};
      const wheel = () => image.fire("wheel", {...point, deltaX: 0, deltaY: 120});
      image.focus();
      wheel();
      wheel();
      assert.equal(writes, 1);
      Date.now = () => now() + 115;
      first.resolve({status});
      await flush();
      assert.equal(reads, 2, "preview must start before draining the queue");
      assert.equal(writes, 1);
      const get = h.calls.filter(call => call.url.includes("/observation?")).at(-1);
      if (reason === "slow") {
        h.tick();
        await flush();
        assert.equal(writes, 2, "a stalled preview must not hold the input lane indefinitely");
        assert.equal(get.options.signal.aborted, false, "give the slow download a chance to complete");
      }
      if (reason === "blur") image.fire("blur");
      if (reason === "stop") h.panel.querySelector("#desktop-stop").fire("click");
      if (reason === "gesture") image.fire("pointerdown", point);
      if (reason === "rejected") preview.reject(Object.assign(new Error("denied"), {status: 403}));
      preview.resolve({observation: foregroundObservation({id: "updated", image: "YmFy",
        ...(reason === "surface" ? {surface: "replacement"} : {}),
        ...(reason === "revoked" ? {revision: 2} : {})})});
      await flush();
      if (reason === "ok" || reason === "slow") {
        assert.match(image.src, /YmFy$/);
        assert.equal(writes, 2);
        wheel();
        second.resolve({status});
        await flush();
        const actions = h.calls.filter(call => call.url.endsWith("/actions"));
        assert.deepEqual(actions.map(call => call.payload.observation_id), ["http-1", "http-1", "updated"]);
        assert.equal(new Set(actions.map(call => call.payload.action_id)).size, 3);
      } else if (reason === "gesture") {
        assert.equal(get.options.signal.aborted, true);
        assert.doesNotMatch(image.src, /YmFy$/);
      } else {
        assert.equal(writes, 1, reason);
        if (reason === "stop") assert.equal(get.options.signal.aborted, true);
      }
    } finally { Date.now = now; h.close(); }
  }
});

test("HTTP capture learns from supersession, bounds a hung read and lets stop preempt it", async () => {
  const status = foregroundStatus(foregroundSession());
  const writes = [], previews = [];
  const h = harness("http-budget", ({url, options, payload}) => {
    if (url.endsWith("/windows")) return {windows: []};
    if (url.endsWith("/stop")) return {status: foregroundStatus(null)};
    if (url.endsWith("/actions")) {
      const reply = deferred();
      writes.push({payload, reply});
      return reply.promise;
    }
    if (url.includes("/observation?")) {
      if (!writes.length) return {observation: foregroundObservation()};
      const reply = deferred();
      previews.push({reply, signal: options.signal});
      return reply.promise;
    }
    return {status};
  });
  const realNow = Date.now, realPerformance = globalThis.performance;
  let time = 0;
  const origin = realNow();
  Date.now = () => origin + time;
  globalThis.performance = {now: () => time};
  const delays = [];
  const setTimer = window.setTimeout;
  window.setTimeout = (callback, delay) => {
    delays.push(delay);
    return setTimer(callback, delay);
  };
  try {
    h.bind();
    await flush();
    const image = h.panel.querySelector("#desktop-image");
    image.focus();
    const wheel = () => image.fire("wheel", {clientX: 25, clientY: 50, deltaX: 0, deltaY: 120});
    const ack = async () => {
      time += 110;
      writes.at(-1).reply.resolve({status});
      await flush();
      return delays.at(-1);
    };
    wheel();
    wheel();
    const firstBudget = await ack();
    assert.equal(previews.length, 1);
    time += firstBudget;
    h.tick();
    await flush();
    assert.equal(writes.length, 2);
    time += 130 - firstBudget;
    previews[0].reply.reject(Object.assign(new Error("superseded"), {code: "desktop_frame_superseded"}));
    await flush();
    // Even if no input is queued at ACK time, the next wheel must not
    // preempt a recovering capture.
    const learned = await ack();
    assert.ok(learned >= 130 && learned <= 200, "allow the measured capture, bounded by half the queue lifetime");
    wheel();
    assert.equal(writes.length, 2);
    time += 130;
    previews[1].reply.resolve({observation: foregroundObservation({id: "new", image: "YmFy"})});
    await flush();
    assert.equal(writes.length, 3);
    assert.equal(writes[2].payload.observation_id, "observation-1");
    assert.match(image.src, /YmFy$/);
    wheel();
    const stalledBudget = await ack();
    assert.ok(stalledBudget <= 200);
    time += stalledBudget;
    h.tick();
    await flush();
    assert.equal(writes.length, 4);
    assert.equal(writes[3].payload.observation_id, "new");
    assert.equal(new Set(writes.map(w => w.payload.action_id)).size, 4);
    assert.equal(previews.length, 3);
    assert.equal(previews[2].signal.aborted, false);
    wheel();
    h.panel.querySelector("#desktop-stop").fire("click");
    assert.equal(previews[2].signal.aborted, true);
    assert.equal(h.calls.at(-1).url.endsWith("/stop"), true);
    writes[3].reply.resolve({status});
    previews[2].reply.resolve({observation: foregroundObservation({id: "late"})});
    await flush();
    assert.equal(writes.length, 4);
    assert.equal(h.panel.querySelector("#desktop-preview").hidden, true);
  } finally {
    Date.now = realNow;
    globalThis.performance = realPerformance;
    h.close();
  }
});

test("a completed scroll releases the keyboard while recovery still protects continuous input", async () => {
  const status = foregroundStatus(foregroundSession());
  const first = deferred(), key = deferred(), read = deferred();
  let reads = 0;
  const h = harness("recovery-key", ({url, payload}) => {
    if (url.endsWith("/windows")) return {windows: []};
    if (url.includes("/observation?")) {
      if (++reads === 2) throw Object.assign(new Error("superseded"), {code: "desktop_frame_superseded"});
      if (reads === 3) return read.promise;
      return {observation: foregroundObservation({id: "frame-" + reads})};
    }
    if (url.endsWith("/actions")) return payload.kind === "key" ? key.promise : first.promise;
    return {status};
  });
  const now = Date.now;
  let ms = now();
  Date.now = () => ms;
  try {
    h.bind();
    await flush();
    const image = h.panel.querySelector("#desktop-image");
    image.focus();
    const left = () => image.fire("keydown", {key: "ArrowLeft"});
    const writes = () => h.calls.filter(c => c.url.endsWith("/actions"));
    h.tick();
    await flush();
    image.fire("wheel", {clientX: 25, clientY: 50, deltaX: 0, deltaY: 120});
    left();
    assert.equal(writes().length, 1, "an unconfirmed write still blocks a key");
    ms += 110;
    first.resolve({status});
    await flush();
    assert.equal(reads, 3);
    const preview = h.calls.filter(c => c.url.includes("/observation?")).at(-1);
    assert.equal(preview.options.signal.aborted, false);
    assert.equal(writes().length, 1, "no replay of the previously rejected key");
    ms += 25;
    left();
    assert.deepEqual(writes().map(c => c.payload.kind), ["scroll", "key"]);
    assert.deepEqual(writes()[1].payload.keys, ["LEFT"]);
    assert.equal(writes()[1].payload.observation_id, "frame-1");
    assert.equal(preview.options.signal.aborted, true);
    read.resolve({observation: foregroundObservation({id: "late", image: "YmFy"})});
    await flush();
    assert.doesNotMatch(image.src, /YmFy$/);
    left();
    assert.equal(writes().length, 2, "late GET completion cannot release a real key POST");
    key.resolve({status});
    await flush();
    h.tick();
    await flush();
    assert.equal(writes().length, 2);
  } finally { Date.now = now; h.close(); }
});

test("a lost stream cannot replay an unconfirmed key after HTTP fallback and reconnect", async () => {
  const held = deferred();
  const fixture = socketHarness("lost-key", () => held.promise);
  const {h} = fixture;
  const now = Date.now;
  try {
    h.bind();
    await flush();
    const socket = fixture.ready();
    socket.message(framePacket());
    await flush();
    const image = h.panel.querySelector("#desktop-image");
    image.focus();
    image.fire("keydown", {key: "ArrowLeft"});
    socket.close();
    held.reject(new Error("unknown delivery"));
    await flush();
    h.tick();
    await flush();
    assert.match(h.panel.querySelector("#desktop-video-metrics").textContent, /HTTP/);
    Date.now = () => now() + 1500;
    h.tick();
    await flush();
    assert.equal(fixture.sockets.length, 2);
    fixture.ready().message(framePacket({id: "reconnected"}));
    await flush();
    assert.match(image.src, /^blob:/);
    const writes = h.calls.filter(c => c.url.endsWith("/actions"));
    assert.equal(writes.length, 1);
    assert.deepEqual(writes[0].payload.keys, ["LEFT"]);
  } finally { Date.now = now; fixture.close(); }
});

test("a rejected upgrade preserves only a live HTTP frame, without refocusing or reviving revoked input", async () => {
  const now = Date.now;
  for (const outcome of ["retry", "blur", "denied"]) {
    const fixture = socketHarness("upgrade-" + outcome);
    const {h} = fixture;
    try {
      h.bind();
      await flush();
      fixture.sockets[0].close();
      await flush();
      const image = h.panel.querySelector("#desktop-image");
      image.focus();
      Date.now = () => now() + 1200;
      h.tick();
      await flush();
      const retry = fixture.sockets[1];
      assert.ok(retry);
      if (outcome === "denied") {
        retry.open();
        retry.message(JSON.stringify({type: "error", error: "desktop_stream_unauthorized"}));
        assert.equal(h.panel.querySelector("#desktop-preview").hidden, true);
      } else {
        if (outcome === "blur") {
          h.document.activeElement = null;
          image.fire("blur");
        }
        retry.close();
        assert.equal(h.panel.querySelector("#desktop-preview").hidden, false, "never hide the HTTP image on failed handshake");
      }
      image.fire("wheel", {clientX: 20, clientY: 50, deltaX: 0, deltaY: 120});
      await flush();
      assert.equal(h.calls.filter(c => c.url.endsWith("/actions")).length, outcome === "retry" ? 1 : 0);
    } finally { Date.now = now; fixture.close(); }
  }
});

test("overlapping preview must follow the exact completed write and remain current", async () => {
  const now = Date.now, clock = globalThis.performance;
  for (const outcome of ["ok", "older", "late", "stop", "failed", "old-server"]) {
    const status = foregroundStatus(foregroundSession());
    const conflict = deferred(), preview = deferred(), write = deferred(), second = deferred();
    let time = 0, reads = 0, writes = 0;
    Date.now = () => now() + time;
    globalThis.performance = {now: () => time};
    const h = harness("preview-stamp-" + outcome, ({url}) => {
      if (url.endsWith("/windows")) return {windows: []};
      if (url.endsWith("/stop")) return {status: foregroundStatus(null)};
      if (url.endsWith("/actions")) return ++writes === 1 ? write.promise : second.promise;
      if (url.includes("/observation?")) {
        if (++reads === 2) return conflict.promise;
        if (reads === 3) return preview.promise;
        return {observation: foregroundObservation({after_action_id: outcome === "old-server" ? undefined : ""})};
      }
      return {status};
    });
    try {
      h.bind();
      await flush();
      const image = h.panel.querySelector("#desktop-image");
      const wheel = () => image.fire("wheel", {clientX: 20, clientY: 50, deltaX: 0, deltaY: 120});
      image.focus();
      h.tick();
      time += 345;
      conflict.reject(Object.assign(new Error("crossed action"), {code: "desktop_frame_superseded"}));
      await flush();
      wheel();
      time += 16;
      h.tick();
      await flush();
      if (outcome === "old-server") {
        assert.equal(reads, 2, "no speculation with a legacy provider");
        continue;
      }
      assert.equal(reads, 3);
      const id = h.calls.find(c => c.url.endsWith("/actions")).payload.action_id;
      const read = h.calls.filter(c => c.url.includes("/observation?")).at(-1);
      wheel();
      assert.equal(writes, 1);
      time += 94;
      if (outcome === "failed") write.reject(new Error("uncertain"));
      else write.resolve({status});
      await flush();
      assert.equal(writes, 1, "confirmed write may wait on the one outstanding capture");
      if (outcome === "stop") h.panel.querySelector("#desktop-stop").fire("click");
      if (outcome === "late") {
        time += 300;
        h.tick();
        await flush();
        assert.equal(writes, 2);
      }
      preview.resolve({observation: foregroundObservation({id: "fresh", image: "YmFy",
        after_action_id: outcome === "older" ? "another" : id})});
      await flush();
      if (outcome === "ok") assert.match(image.src, /YmFy$/);
      else assert.doesNotMatch(image.src || "", /YmFy$/);
      if (outcome === "stop" || outcome === "failed") {
        assert.equal(read.options.signal.aborted, true);
        assert.equal(writes, 1);
      } else assert.equal(writes, 2);
    } finally { Date.now = now; globalThis.performance = clock; h.close(); }
  }
});

test("oldest wheel keeps its 400 ms deadline across layout, merging and request preparation", async () => {
  const now = Date.now, clock = globalThis.performance;
  for (const reason of ["399", "400", "layout", "send", "blur", "immediate", "wall-back"]) {
    let ms = 0, wall = 0, reads = 0;
    const held = deferred();
    const status = foregroundStatus(foregroundSession());
    const h = harness("wheel-age-" + reason, ({url}) => {
      if (url.endsWith("/windows")) return {windows: []};
      if (url.includes("/observation?")) {
        reads++;
        return {observation: foregroundObservation({id: "frame-" + reads})};
      }
      if (url.endsWith("/actions") && reads === 1) return held.promise;
      return {status};
    });
    const started = now();
    Date.now = () => started + wall;
    globalThis.performance = {now: () => ms};
    try {
      h.bind();
      await flush();
      const image = h.panel.querySelector("#desktop-image");
      image.focus();
      const wheel = () => image.fire("wheel", {deltaX: 0, deltaY: 80, clientX: 25, clientY: 50});
      const writes = () => h.calls.filter(c => c.url.endsWith("/actions"));
      const original = api.request;
      api.request = async (path, options) => {
        if (path.endsWith("/actions") && (writes().length || reason === "immediate")) {
          if (reason === "send" || reason === "immediate") ms = 460;
          if (reason === "blur") image.fire("blur");
          options.checkDesktopInput?.();
        }
        return original(path, options);
      };
      if (reason === "immediate") {
        wheel();
        await flush();
        assert.equal(writes().length, 0);
        continue;
      }
      wheel();
      const bounds = image.getBoundingClientRect.bind(image);
      if (reason === "layout") image.getBoundingClientRect = () => {
        ms = wall = 160;
        return bounds();
      };
      wheel();
      image.getBoundingClientRect = bounds;
      ms = wall = 200;
      wheel();
      ms = reason === "399" ? 399 : reason === "send" || reason === "blur" ? 350 : 400;
      wall = reason === "wall-back" ? 100 : ms;
      held.resolve({status});
      await flush();
      const sent = writes().map(c => c.payload.delta_y);
      assert.deepEqual(sent, reason === "399" ? [80, 160] : [80], reason);
      h.tick();
      await flush();
      assert.equal(writes().length, sent.length, "no automatic replay");
      assert.ok(reads >= 2, "preview continues after discard");
    } finally { Date.now = now; globalThis.performance = clock; h.close(); }
  }
});

test("long HTTP capture aligns a batch, never renews its oldest wheel and rejects late receipts", async () => {
  const now = Date.now, clock = globalThis.performance;
  for (const outcome of ["shown", "fast-ack", "no-merge", "reverse", "late", "expired", "blur", "stop", "surface", "key", "busy",
    "batch-poll", "batch-expired", "batch-read", "batch-revoked", "batch-blur", "batch-closed"]) {
    let ms = 0, reads = 0;
    const writes = [], timers = new Map();
    const status = foregroundStatus(foregroundSession());
    const conflict = deferred(), preview = deferred();
    const h = harness("long-read-" + outcome, ({url, payload}) => {
      if (url.endsWith("/windows")) return {windows: []};
      if (url.endsWith("/stop")) return {status: foregroundStatus(null)};
      if (url.endsWith("/actions")) {
        const reply = deferred();
        writes.push({payload, reply, at: ms});
        return reply.promise;
      }
      if (url.includes("/observation?")) {
        if (++reads === 2) return conflict.promise;
        if (reads === 3) return preview.promise;
        return {observation: foregroundObservation({after_action_id: ""})};
      }
      return {status};
    });
    Date.now = () => now() + ms;
    globalThis.performance = {now: () => ms};
    const set = window.setTimeout;
    window.setTimeout = (fn, delay) => {
      const id = set(fn);
      timers.set(id, ms + delay);
      return id;
    };
    // Deliver due timers at the indicated instant, including late wakeups.
    const advance = async time => {
      ms = time;
      for (const [id, fn] of [...h.timers]) {
        if (timers.get(id) <= ms && h.timers.delete(id)) fn();
      }
      await flush();
    };
    try {
      h.bind();
      await flush();
      const image = h.panel.querySelector("#desktop-image");
      image.focus();
      const wheel = (deltaY = 80) => image.fire("wheel", {clientX: 25, clientY: 50, deltaX: 0, deltaY});
      h.tick();
      await flush();
      ms = 350;
      wheel();
      if (outcome.startsWith("batch-")) {
        ms = 437;
        conflict.reject(Object.assign(new Error("overlap"), {code: "desktop_frame_superseded"}));
        await flush();
        if (outcome === "batch-poll") {
          await advance(470);
          wheel();
          ms = 490;
          writes[0].reply.resolve({status});
          await flush();
          await advance(557); // Retry due 120 ms after the crossed GET.
          assert.equal(reads, 2, "do not start an idle capture before the queued write");
          assert.equal(writes.length, 1);
          await advance(590); // The original 100 ms batch timer still fires.
          assert.equal(writes.length, 2);
          assert.equal(writes[1].payload.observation_id, "observation-1");
          await advance(594);
          assert.equal(reads, 3);
          writes[1].reply.resolve({status});
          await flush();
          preview.resolve({observation: foregroundObservation({id: "fresh", image: "YmFy",
            after_action_id: writes[1].payload.action_id})});
          await flush();
          assert.match(image.src, /YmFy$/);
          assert.equal(writes.length, 2);
          continue;
        }
        await advance(570); // The scheduled poll returned while the first POST was pending.
        assert.equal(reads, 2);
        wheel();
        ms = 590;
        writes[0].reply.resolve({status});
        await flush();
        assert.equal(writes.length, 1);
        if (outcome === "batch-closed") desktop.stopDesktopPanel();
        if (outcome === "batch-revoked") status.session.controller = "owner";
        if (outcome === "batch-blur") image.fire("blur");
        if (outcome === "batch-read") {
          h.panel.querySelector("#desktop-refresh").fire("click");
          await flush();
          assert.equal(reads, 3);
        }
        await advance(1080); // Callback delayed 490 ms, past the wheel deadline.
        const inactive = outcome === "batch-revoked" || outcome === "batch-closed";
        assert.equal(h.timers.size, outcome === "batch-expired" ? 1 : 0, outcome);
        await advance(1300);
        assert.equal(writes.length, 1, outcome);
        assert.equal(reads, inactive ? 2 : 3, outcome);
        if (!inactive) {
          preview.resolve({observation: foregroundObservation({id: "last", image: "YmFy"})});
          await flush();
          assert.match(image.src, /YmFy$/);
          assert.equal(h.timers.size, 1, "exactly one successor poll");
        }
        continue;
      }
      ms = 420;
      wheel();
      ms = 437;
      conflict.reject(Object.assign(new Error("overlap"), {code: "desktop_frame_superseded"}));
      await flush();
      ms = 460;
      writes[0].reply.resolve({status});
      await flush();
      assert.equal(writes.length, 1, outcome);
      if (outcome === "no-merge") {
        await advance(560);
        assert.equal(writes.length, 2);
        assert.equal(writes[1].payload.delta_y, 80);
        continue;
      }
      await advance(520);
      wheel();
      assert.equal(writes.length, 2);
      assert.equal(writes[1].payload.delta_y, 160);
      if (outcome === "fast-ack" || outcome === "key") {
        ms = 521;
        writes[1].reply.resolve({status});
        await flush();
      }
      await advance(524);
      assert.equal(reads, 3, "use the write round trip for capture");
      if (outcome === "key") {
        image.fire("keydown", {key: "ArrowLeft"});
        assert.deepEqual(writes[2].payload.keys, ["LEFT"]);
        assert.equal(writes[2].at, 524);
        assert.equal(h.calls.filter(c => c.url.includes("/observation?")).at(-1).options.signal.aborted, true);
        continue;
      }
      if (outcome === "busy") {
        preview.reject(Object.assign(new Error("busy"), {code: "desktop_busy"}));
        await flush();
        ms = 630;
        writes[1].reply.resolve({status});
        await flush();
        assert.equal(reads, 4, "resume normal preview after a busy early read");
        assert.equal(writes.length, 2, "do not replay an action");
        continue;
      }
      await advance(620);
      wheel();
      if (outcome !== "fast-ack") {
        ms = 630;
        writes[1].reply.resolve({status});
        await flush();
      }
      if (outcome === "blur") image.fire("blur");
      if (outcome === "stop") h.panel.querySelector("#desktop-stop").fire("click");
      if (outcome === "reverse") {
        wheel(-80);
        assert.equal(writes[2].payload.delta_y, 80);
        writes[2].reply.resolve({status});
        await flush();
        assert.equal(writes[3].payload.delta_y, -80);
        continue;
      }
      if (!["stop", "blur"].includes(outcome)) {
        await advance(720);
        wheel();
      }
      await advance(977); // 437 ms capture plus 16 ms return, oldest event age 357 ms.
      assert.equal(writes.length, 2);
      if (outcome === "late") await advance(988);
      if (outcome === "expired") await advance(1020);
      const shown = outcome === "shown" || outcome === "fast-ack";
      preview.resolve({observation: foregroundObservation({
        id: "fresh", image: "YmFy", after_action_id: writes[1].payload.action_id,
        surface: outcome === "surface" ? "other" : "geometry-1",
      })});
      await flush();
      if (shown || outcome === "late") {
        assert.equal(writes.length, 3);
        assert.equal(writes[2].payload.observation_id, "observation-1");
        assert.equal(writes[2].payload.delta_y, 160);
        assert.equal(writes[2].at, shown ? 977 : 988);
        assert.equal(image.src.endsWith("YmFy"), shown, outcome);
      } else assert.equal(writes.length, 2, outcome);
    } finally { Date.now = now; globalThis.performance = clock; h.close(); }
  }
});

test("a stalled video stream paces only continuous input and releases on frame or deadline", async () => {
  for (const reason of ["frame", "deadline", "blur", "lost", "expired", "key", "stop"]) {
    const fixture = socketHarness("paced-stream-" + reason);
    const {h} = fixture;
    const now = Date.now;
    let ms = now();
    Date.now = () => ms;
    const setTimer = window.setTimeout;
    let release;
    window.setTimeout = (fn, delay) => {
      if (delay === 300) release = fn;
      return setTimer(fn, delay);
    };
    try {
      h.bind();
      await flush();
      const socket = fixture.ready();
      socket.message(framePacket());
      await flush();
      const image = h.panel.querySelector("#desktop-image");
      const wheel = () => image.fire("wheel", {clientX: 30, clientY: 50, deltaX: 0, deltaY: 120});
      const writes = () => h.calls.filter(c => c.url.endsWith("/actions")).map(c => c.payload);
      image.focus();
      for (let n = 0; n < 2; n++) {
        ms += 110;
        wheel();
        await flush();
      }
      assert.equal(writes().length, 2);
      assert.equal(typeof release, "function");
      if (reason === "key") {
        image.fire("keydown", {key: "ArrowLeft"});
        assert.equal(writes()[2].kind, "key");
      } else {
        wheel();
        wheel();
        assert.equal(writes().length, 2);
        if (reason === "blur") image.fire("blur");
        if (reason === "lost") socket.close();
        if (reason === "stop") h.panel.querySelector("#desktop-stop").fire("click");
        if (reason === "expired") ms += 401;
        if (reason === "deadline") { ms += 300; release(); }
      }
      socket.message(framePacket({id: "next"}));
      await flush();
      release();
      await flush();
      const sent = writes();
      const resumed = reason === "frame" || reason === "deadline";
      assert.equal(sent.length, resumed || reason === "key" ? 3 : 2, reason);
      if (resumed) {
        assert.equal(sent[2].observation_id, "observation-1");
        assert.equal(sent[2].delta_y, 240);
      }
    } finally { Date.now = now; fixture.close(); }
  }
});

test("refused upgrade keeps the pinned HTTP gesture but a real resize or blur cancels it", async () => {
  const now = Date.now;
  for (const reason of ["live", "resize", "blur", "revoked"]) {
    const fixture = socketHarness("retry-pointer-" + reason);
    const {h} = fixture;
    try {
      const viewport = h.panel.querySelector("#desktop-viewport");
      viewport.clientWidth = viewport.clientHeight = 200;
      h.bind();
      await flush();
      fixture.sockets[0].close();
      await flush();
      Date.now = () => now() + 1200;
      h.tick();
      await flush();
      const retry = fixture.sockets[1];
      const image = h.panel.querySelector("#desktop-image");
      const point = {clientX: 40, clientY: 50, button: 0, pointerId: 1};
      image.fire("pointerdown", point);
      if (reason === "resize") viewport.clientHeight = 100;
      if (reason === "blur") image.fire("blur");
      if (reason === "revoked") retry.message(JSON.stringify({type: "status", status: foregroundStatus(null)}));
      else retry.close();
      await flush();
      image.fire("pointerup", point);
      await flush();
      const actions = h.calls.filter(c => c.url.endsWith("/actions"));
      assert.equal(actions.length, reason === "live" ? 1 : 0, reason);
      if (reason === "live") {
        assert.equal(actions[0].payload.kind, "click");
        assert.equal(actions[0].payload.observation_id, "http-preview");
      }
    } finally { Date.now = now; fixture.close(); }
  }
});

test("a resize invalidates all contacts until the final finger lifts, including a pending two-finger scroll", async () => {
  for (const phase of ["first", "both", "css", "timer"]) {
    const h = harness("touch-invalid-" + phase, ({url}) => {
      if (url.endsWith("/windows")) return {windows: []};
      if (url.includes("/observation?")) return {observation: foregroundObservation()};
      return {status: foregroundStatus(foregroundSession())};
    });
    try {
      const view = h.panel.querySelector("#desktop-viewport");
      view.clientWidth = view.clientHeight = 200;
      const events = new Node();
      window.addEventListener = events.addEventListener.bind(events);
      window.removeEventListener = events.removeEventListener.bind(events);
      h.bind();
      await flush();
      const image = h.panel.querySelector("#desktop-image");
      let size = 200;
      image.getBoundingClientRect = () => ({left: 0, top: 0, width: size, height: size});
      const finger = (type, id, y = 80) => image.fire(type, {
        pointerType: "touch", pointerId: id, button: 0, clientX: id === 1 ? 60 : 100, clientY: y,
      });
      finger("pointerdown", 1);
      if (phase === "both" || phase === "timer") finger("pointerdown", 2);
      if (phase === "timer") finger("pointermove", 2, 45);
      size = 160;
      if (phase === "first" || phase === "both") {
        view.clientHeight = size;
        events.fire("resize");
      }
      if (phase === "first" || phase === "css") finger("pointerdown", 2);
      if (phase === "timer") h.tick();
      finger("pointermove", 1, 45);
      finger("pointermove", 2, 45);
      finger("pointerup", 1, 45);
      // A third finger must not revive the pair, even at the new size.
      finger("pointerdown", 3);
      finger("pointerup", 2, 45);
      finger("pointerup", 3);
      await flush();
      const writes = () => h.calls.filter(call => call.url.endsWith("/actions"));
      assert.equal(writes().length, 0, phase);
      finger("pointerdown", 1);
      finger("pointerdown", 2);
      finger("pointerup", 2);
      finger("pointerup", 1);
      await flush();
      assert.deepEqual(writes().map(({payload: a}) => [a.kind, a.button, a.x, a.y]), [["click", "right", 50, 50]], phase);
    } finally { h.close(); }
  }
});

test("a translated or rescaled image cancels only the press pinned to its old coordinates", async () => {
  const h = harness("moved-image", ({url}) => {
    if (url.endsWith("/windows")) return {windows: []};
    if (url.includes("/observation?")) return {observation: foregroundObservation()};
    return {status: foregroundStatus(foregroundSession())};
  });
  try {
    h.bind();
    await flush();
    const image = h.panel.querySelector("#desktop-image");
    let rect = image.getBoundingClientRect();
    image.getBoundingClientRect = () => ({...rect});
    const press = (type, id = 1, pointerType = "mouse") =>
      image.fire(type, {pointerType, pointerId: id, clientX: 80 + 10*id, clientY: 100, button: 0});
    const writes = () => h.calls.filter(call => call.url.endsWith("/actions"));
    // No resize notification. Even a shift below the drag threshold invalidates a click.
    for (const change of [{left: 40}, {top: 1}, {width: 180}, {height: 180}]) {
      press("pointerdown");
      Object.assign(rect, change);
      press("pointerup");
    }
    press("pointerdown", 1, "touch");
    press("pointerdown", 2, "touch");
    rect.top += 20;
    press("pointerup", 2, "touch");
    press("pointerup", 1, "touch");
    await flush();
    assert.equal(writes().length, 0);
    press("pointerdown");
    press("pointerup");
    await flush();
    assert.deepEqual(writes().map(w => w.payload.kind), ["click"]);
    assert.equal(writes()[0].payload.x, (90 - rect.left) / rect.width * 100);
    assert.equal(writes()[0].payload.y, (100 - rect.top) / rect.height * 100);
  } finally { h.close(); }
});

test("only unsent valid wheel input survives a refused upgrade, without replaying an uncertain POST", async () => {
  const now = Date.now;
  for (const reason of ["live", "blur", "expired", "stop", "lost", "revision", "denied", "uncertain"]) {
    const held = deferred();
    const fixture = socketHarness("retry-wheel-" + reason, () => held.promise);
    const {h} = fixture;
    try {
      h.bind();
      await flush();
      fixture.sockets[0].close();
      await flush();
      let clock = now() + 1200;
      Date.now = () => clock;
      h.tick();
      await flush();
      const image = h.panel.querySelector("#desktop-image");
      image.focus();
      const wheel = () => image.fire("wheel", {clientX: 30, clientY: 50, deltaX: 0, deltaY: 80});
      const writes = () => h.calls.filter(c => c.url.endsWith("/actions"));
      wheel();
      wheel();
      const retry = fixture.sockets[1];
      if (reason === "lost") fixture.ready().close();
      else if (reason === "denied") retry.message(JSON.stringify({type: "error", error: "desktop_stream_unauthorized"}));
      else retry.close();
      assert.equal(writes().length, 1, "disconnect must not release an in-flight write");
      if (reason === "blur") image.fire("blur");
      if (reason === "expired") clock += 401;
      if (reason === "stop") h.panel.querySelector("#desktop-stop").fire("click");
      if (reason === "uncertain") held.reject(new Error("unknown POST outcome"));
      else held.resolve({status: reason === "revision" ? foregroundStatus(foregroundSession({revision: 2})) : fixture.currentStatus});
      await flush();
      h.tick();
      await flush();
      assert.equal(writes().length, reason === "live" ? 2 : 1, reason);
      if (reason === "live") {
        const [a, b] = writes().map(c => c.payload);
        assert.equal(a.delta_y + b.delta_y, 160);
        assert.equal(a.observation_id, b.observation_id);
        assert.notEqual(a.action_id, b.action_id);
      }
    } finally { Date.now = now; fixture.close(); }
  }
});

test("a live session gets its first frame before the picker, and keeps polling during a slow enumeration", async () => {
  const pending = deferred();
  const h = harness("picker-frame", ({url}) => {
    if (url.endsWith("/targets")) return pending.promise;
    if (url.includes("/observation?")) return {observation: foregroundObservation()};
    return {status: {...foregroundStatus(foregroundSession()), targets_supported: true}};
  });
  try {
    h.bind();
    await flush();
    assert.equal(h.calls.filter(c => c.url.endsWith("/targets")).length, 0);
    assert.equal(h.calls.filter(c => c.url.includes("/observation?")).length, 1);
    const change = h.panel.querySelector("#desktop-change-target");
    change.fire("click");
    h.tick();
    await flush();
    assert.equal(h.calls.filter(c => c.url.includes("/observation?")).length, 2);
    const list = h.calls.filter(c => c.url.endsWith("/targets"));
    assert.equal(list.length, 1);
    change.fire("click");
    assert.equal(list[0].options.signal.aborted, true);
    pending.resolve({targets: sharedTargets});
    await flush();
    assert.doesNotMatch(h.panel.querySelector("#desktop-window").innerHTML, /editor.exe/);
  } finally { h.close(); }
});

test("refresh bursts get one fresh list, removed targets cannot be shared, errors can be retried", async () => {
  const pending = deferred();
  const responses = [pending.promise, {targets: sharedTargets}, {targets: {...sharedTargets, windows: []}},
    new Error("list failed"), {targets: sharedTargets}];
  const h = harness("picker-refresh", ({url}) => {
    if (!url.endsWith("/targets")) return {status: {...foregroundStatus(null), targets_supported: true}};
    const next = responses.shift();
    if (next instanceof Error) throw next;
    return next;
  });
  try {
    h.bind();
    await flush();
    const refresh = () => h.panel.querySelector("#desktop-refresh").fire("click");
    const chooser = h.panel.querySelector("#desktop-window");
    for (let i = 0; i < 8; i++) { refresh(); h.tick(); await flush(); }
    assert.equal(responses.length, 4);
    pending.resolve({targets: {...sharedTargets, windows: []}});
    await flush();
    assert.equal(responses.length, 3);
    assert.match(chooser.innerHTML, /editor.exe/);
    chooser.value = JSON.stringify({kind: "window", id: sharedWindow.id});
    chooser.fire("change");
    assert.equal(h.panel.querySelector("#desktop-share").disabled, false);
    refresh();
    await flush();
    assert.equal(chooser.value, "");
    h.panel.querySelector("#desktop-share").fire("click");
    assert.ok(!h.calls.some(c => c.payload));
    refresh();
    await flush();
    h.tick();
    await flush();
    assert.equal(h.panel.querySelector("#desktop-target-reason").textContent, "list failed");
    refresh();
    await flush();
    assert.match(chooser.innerHTML, /editor.exe/);
    assert.equal(responses.length, 0);
  } finally { h.close(); }
});

test("task, app and browser transitions abort the picker and discard even late same-task replies", async () => {
  const lists = [];
  const h = harness("picker-A", ({url, options}) => {
    if (url.endsWith("/targets")) {
      const d = deferred();
      lists.push({...d, signal: options.signal});
      return d.promise;
    }
    if (url.endsWith("/apps")) return {instances: []};
    if (url.endsWith("/browser")) return {browser: {profiles: [], grants: [], tabs: []}};
    return {status: {...foregroundStatus(null), targets_supported: true}};
  });
  try {
    h.bind();
    await flush();
    h.changeTask("picker-B");
    await flush();
    h.changeTask("picker-A");
    await flush();
    const apps = h.panel.querySelector(".task-apps");
    apps.querySelector = () => new Node();
    apps.closest = () => h.panel;
    for (const index of [2, 1]) {
      h.panel.surfaces[index].fire("click");
      await flush();
      h.panel.surfaces[0].fire("click");
      await flush();
    }
    assert.equal(lists.length, 5);
    lists.pop().resolve({targets: sharedTargets});
    await flush();
    for (const old of lists) {
      assert.equal(old.signal.aborted, true);
      old.resolve({targets: {...sharedTargets, windows: [{...sharedWindow, title: "private-old"}]}});
    }
    await flush();
    const chooser = h.panel.querySelector("#desktop-window");
    assert.match(chooser.innerHTML, /editor.exe/);
    assert.doesNotMatch(chooser.innerHTML, /private-old/);
  } finally { h.close(); }
});

test("denial and a read-only remount remove window metadata even on the same root", async () => {
  let denied = false;
  const h = harness("picker-private", ({url}) => {
    if (url.endsWith("/targets")) {
      if (denied) throw Object.assign(new Error("denied"), {status: 403});
      return {targets: sharedTargets};
    }
    return {status: {...foregroundStatus(null), targets_supported: true}};
  });
  try {
    h.bind();
    await flush();
    const chooser = h.panel.querySelector("#desktop-window");
    assert.match(chooser.innerHTML, /editor.exe/);
    denied = true;
    h.panel.querySelector("#desktop-refresh").fire("click");
    await flush();
    assert.doesNotMatch(chooser.innerHTML, /editor.exe/);
    assert.equal(chooser.disabled, true);
    denied = false;
    h.panel.querySelector("#desktop-refresh").fire("click");
    await flush();
    assert.match(chooser.innerHTML, /editor.exe/);
    h.bind({task: {id: "picker-private", read_only: true}});
    assert.doesNotMatch(chooser.innerHTML, /editor.exe/);
    assert.equal(chooser.dataset.options, undefined);
  } finally { h.close(); }
});
