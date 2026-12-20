import test from "node:test";
import assert from "node:assert/strict";
import {readFile} from "node:fs/promises";
import {resolve} from "node:path";
import {pathToFileURL} from "node:url";

const root = resolve(import.meta.dirname, "..");
const taskToolsURL = pathToFileURL(resolve(root, "build/task_tools.js"));
const desktopURL = pathToFileURL(resolve(root, "build/desktop_panel.js"));
const taskTools = await import(taskToolsURL);
const desktop = await import(desktopURL);
const mainSource = await readFile(resolve(root, "build/app.js"), "utf8");
const cssSource = await readFile(resolve(root, "build/styles.css"), "utf8");

test("all right-hand drawer panels omit the redundant shell header and legacy panel fullscreen control", () => {
  const detail = {
    task: {id: "t-1", status: "active", read_only: false},
    hardware: [{id: "hw-1", description: "Main board", mode: "serial", serial: {device: "COM3"}, network: {}, access: "read_write"}],
    memory: {current_goal: "Ship clean drawer"},
    turns: [],
  };
  for (const tool of ["channel", "hardware", "mail", "browser", "context", "memory"]) {
    const html = taskTools.renderTaskToolPanel(
      tool,
      detail,
      "main",
      '<div class="ctx-view">context</div>',
      "split",
      '<div class="task-channel-tool">channel</div>',
      true,
      '<section class="task-mail-panel">mail</section>',
      tool === "browser" ? desktop.renderDesktopPanel : "",
    );
    assert.doesNotMatch(html, /task-tool-panel-head|id="close-task-tool"|id="toggle-task-tool-mode"|desktop-task-header/,
      `${tool} panel must not render a redundant shell header or panel-fullscreen/close buttons`);
    assert.doesNotMatch(html, /class="task-tool-panel[^"]*fullscreen/, `${tool} panel must not render legacy panel fullscreen class`);
  }
  assert.equal(taskTools.normalizeTaskToolMode("fullscreen"), "split", "legacy fullscreen mode normalizes safely to split");
  assert.equal(taskTools.normalizeTaskToolMode(undefined), "split");
  assert.equal(taskTools.normalizeTaskToolMode(null), "split");
});

test("hardware group switcher and context agent scope are preserved inside their panel bodies", () => {
  const detail = {
    task: {id: "t-body", status: "active", read_only: false},
    hardware: [
      {id: "hw-1", description: "主控板", mode: "serial", serial: {device: "COM3"}, network: {}, access: "read_write"},
      {id: "hw-2", description: "测试板", mode: "network", serial: {}, network: {host: "10.0.0.2", port: 22, protocol: "ssh"}, access: "read_write"},
    ],
    memory: {},
    turns: [],
  };
  const hardwareHTML = taskTools.renderTaskToolPanel("hardware", detail, "main", "", "split");
  assert.match(hardwareHTML, /class="hardware-console-toolbar">\s*<button type="button" id="hardware-config-toggle" class="icon-button hardware-config-toggle" title="连接配置" aria-label="连接配置" aria-expanded="false" aria-controls="hardware-config">[\s\S]*?<\/button>\s*<div class="hardware-title-group-switcher">[\s\S]*id="hardware-title-group-trigger"[^>]*><span>主控板<\/span>/);
  assert.match(hardwareHTML, /data-hardware-title-group="hw-2"/);
  assert.doesNotMatch(hardwareHTML, /hardware-group-row|hardware-group-select|hardware-config-collapse|hardware-manage-resources/);
  assert.match(hardwareHTML, /<div class="hardware-config-body">\s*<div class="hardware-binding-config">\s*<div class="hardware-resource-picker-head"><strong>系统硬件资源<\/strong>/);

  const contextHTML = taskTools.renderTaskToolPanel("context", detail, "worker-a", '<div class="ctx-view">ctx</div>', "split");
  assert.match(contextHTML, /id="task-tool-panel-body">\s*<div class="task-tool-context-scope"><small class="task-tool-panel-scope" title="Agent · worker-a">Agent · worker-a<\/small><\/div>/);
});

test("inline pin renders only inside the active tab pill with distinct accessible states and stops click propagation", () => {
  const idle = taskTools.renderTaskToolButtons("", {pinned: false});
  assert.doesNotMatch(idle, /id="pin-task-tool"|data-task-tool-pin|task-tool-pill/);

  const activeUnpinned = taskTools.renderTaskToolButtons("browser", {browserActive: true, pinned: false});
  assert.equal((activeUnpinned.match(/id="pin-task-tool"/g) || []).length, 1);
  assert.match(activeUnpinned, /<span class="task-tool-pill active connected" data-task-tool-pill="browser"><button type="button" data-task-tool="browser"[^>]*aria-expanded="true"[^>]*>[\s\S]*?<\/button><button type="button" id="pin-task-tool" data-task-tool-pin="browser" class="icon-button task-tool-pin task-tool-inline-pin" title="固定面板" aria-label="固定面板" aria-pressed="false">/);
  // Main tab buttons use aria-expanded only (no duplicate aria-pressed); inline pin owns aria-pressed.
  assert.doesNotMatch(activeUnpinned, /data-task-tool="browser"[^>]*aria-pressed=/);
  // Inactive tabs stay plain buttons without a pin icon.
  assert.match(activeUnpinned, /<button type="button" data-task-tool="memory"[^>]*aria-expanded="false"/);
  assert.doesNotMatch(activeUnpinned, /data-task-tool="memory"[^>]*aria-pressed=/);
  assert.doesNotMatch(activeUnpinned, /data-task-tool-pin="memory"/);

  const activePinned = taskTools.renderTaskToolButtons("memory", {pinned: true});
  assert.match(activePinned, /id="pin-task-tool" data-task-tool-pin="memory" class="icon-button task-tool-pin task-tool-inline-pin active" title="取消固定" aria-label="取消固定" aria-pressed="true"/);
});

test("tab toggle closes even when pinned, inline pin toggles independently, and inactive tab switches smoothly", () => {
  // Verify the built app.js wiring directly so regressions in click/pin/backdrop/legacy-storage are caught.
  assert.match(mainSource, /if \(pinTaskTool\) pinTaskTool\.onclick = \(?event\)?\s*=>\s*\{\s*event\.stopPropagation\(\);/);
  assert.match(mainSource, /if \(state\.taskTool === tool\) \{\s*if \(state\.taskToolPinned === tool\) \{\s*state\.taskToolPinned = "";\s*persistTaskToolLayout\(\);\s*\}\s*state\.taskTool = "";\s*render\(\);\s*return;\s*\}/);
  assert.match(mainSource, /if \(state\.taskToolPinned\) \{\s*state\.taskToolPinned = tool;\s*persistTaskToolLayout\(\);\s*\}/);
  assert.match(mainSource, /\[data-task-tool-backdrop\]/);
  assert.match(mainSource, /layoutViewportWidth\(\) > 900 && state\.taskToolPinned === state\.taskTool/);
  assert.doesNotMatch(mainSource, /#close-task-tool|#toggle-task-tool-mode|task-tool-fullscreen/);
  assert.match(cssSource, /\.task-tool-panel\s*\{[^}]*grid-template-rows:\s*minmax\(0,1fr\)/);
  assert.match(cssSource, /\.task-tool-actions \.task-tool-inline-pin\.active \.icon\s*\{[^}]*transform:\s*rotate\(-45deg\)/);
  assert.match(cssSource, /\.desktop-observation\.is-stage-fullscreen,\s*\.desktop-browser-frame-stage\.is-stage-fullscreen\s*\{[^}]*position:\s*fixed !important;[^}]*inset:\s*0 !important;/);
  assert.match(cssSource, /\.hardware-xterm\s*\{[^}]*z-index:\s*1;[^}]*isolation:\s*isolate;/);
  assert.match(cssSource, /\.hardware-title-group-menu\.hardware-title-group-menu-portal\s*\{[^}]*position:\s*fixed;[^}]*z-index:\s*120;/);
  assert.match(cssSource, /\.desktop-stage-overlay\s*\{[^}]*z-index:\s*6;/);
  assert.match(cssSource, /@container ui-viewport \(max-width: 900px\)[\s\S]*?\.task-head \.task-tool-pill \.task-tool-inline-pin\s*\{\s*display:\s*none;\s*\}/);
});

test("hardware group switcher menu portals to document.body above terminal layers, switches lower devices, and cleans up on dismiss/stop", async () => {
  const hwURL = pathToFileURL(resolve(root, "build/hardware_panel.js"));
  const hw = await import(hwURL);
  const hwSource = await readFile(hwURL, "utf8");
  const {api} = await import(new URL(hwSource.match(/from "(\.\/api\.js[^"]*)"/)[1], hwURL));

  // Pure positioning helper: normal downward placement, right-edge clamp, and bottom flip.
  const down = hw.computeHardwareGroupMenuPosition({left: 20, top: 80, right: 160, bottom: 108, width: 140, height: 28}, 390, 844, 210);
  assert.equal(down.flipped, false);
  assert.equal(down.left, 20);
  assert.equal(down.top, 112);
  assert.equal(down.width, 180);

  const clamped = hw.computeHardwareGroupMenuPosition({left: 310, top: 80, right: 380, bottom: 108, width: 70, height: 28}, 390, 844, 200);
  assert.equal(clamped.left, 390 - clamped.width - 8);

  const flipped = hw.computeHardwareGroupMenuPosition({left: 20, top: 760, right: 160, bottom: 788, width: 140, height: 28}, 390, 844, 200);
  assert.equal(flipped.flipped, true);
  assert.ok(flipped.top < 760);

  // Real portal lifecycle test with fake DOM nodes.
  const originals = Object.fromEntries(["window", "document", "Node", "HTMLElement", "Element"].map(key => [key, globalThis[key]]));
  const origTerminal = api.hardwareTerminal;
  const timers = new Map();
  let timerID = 0;

  class FakeEl {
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
      this.children = [];
      this.parentElement = null;
      this.isConnected = true;
      this.hidden = false;
      this.disabled = false;
      this.textContent = "";
      this.innerHTML = "";
      this.scrollHeight = 216;
      this.onclick = null;
    }
    appendChild(child) {
      if (child.parentElement) {
        const idx = child.parentElement.children.indexOf(child);
        if (idx >= 0) child.parentElement.children.splice(idx, 1);
      }
      child.parentElement = this;
      this.children.push(child);
      return child;
    }
    remove() {
      if (!this.parentElement) return;
      const idx = this.parentElement.children.indexOf(this);
      if (idx >= 0) this.parentElement.children.splice(idx, 1);
      this.parentElement = null;
    }
    contains(node) {
      let cur = node;
      while (cur) {
        if (cur === this) return true;
        cur = cur.parentElement;
      }
      return false;
    }
    addEventListener(name, fn) {
      if (!this.listeners.has(name)) this.listeners.set(name, new Set());
      this.listeners.get(name).add(fn);
    }
    removeEventListener(name, fn) { this.listeners.get(name)?.delete(fn); }
    fire(name, event = {}) {
      const payload = {preventDefault() {}, stopPropagation() {}, target: this, currentTarget: this, ...event};
      if (name === "click" && typeof this.onclick === "function") this.onclick(payload);
      for (const fn of [...(this.listeners.get(name) || [])]) fn(payload);
    }
    setAttribute(name, value) { this.attributes.set(name, String(value)); }
    getAttribute(name) { return this.attributes.get(name) ?? null; }
    focus() { globalThis.document.activeElement = this; }
    closest(sel) {
      let cur = this;
      while (cur) {
        if (sel.startsWith(".") && cur.classes.has(sel.slice(1))) return cur;
        if (sel.startsWith("#") && cur.id === sel.slice(1)) return cur;
        cur = cur.parentElement;
      }
      return null;
    }
    querySelector(sel) { return this.querySelectorAll(sel)[0] || null; }
    querySelectorAll(sel) {
      const results = [];
      const walk = node => {
        for (const child of node.children) {
          if (
            (sel.startsWith("#") && child.id === sel.slice(1))
            || (sel.startsWith(".") && child.classes.has(sel.slice(1)))
            || (sel === "[data-hardware-title-group]" && child.dataset.hardwareTitleGroup !== undefined)
            || (sel === "span" && child.tagName === "SPAN")
          ) results.push(child);
          walk(child);
        }
      };
      walk(this);
      return results;
    }
    getBoundingClientRect() { return {left: 16, top: 88, right: 166, bottom: 116, width: 150, height: 28}; }
  }

  const doc = new FakeEl("doc");
  const body = new FakeEl("body");
  doc.appendChild(body);
  doc.body = body;
  doc.activeElement = null;
  doc.documentElement = {style: {getPropertyValue: () => "1"}};
  const panelBody = new FakeEl("task-tool-panel-body");
  body.appendChild(panelBody);

  const devices = ["LUCKFOX", "编译服务器", "阿里云", "T32P-5166", "meizu18", "T23P-57A8"];
  const detail = {
    task: {id: "task-hw-portal", status: "active", read_only: false},
    hardware: devices.map((description, idx) => ({
      id: `hw-${idx}`,
      task_id: "task-hw-portal",
      position: idx,
      description,
      mode: "network",
      serial: {},
      network: {host: `10.0.0.${idx + 1}`, port: 22, protocol: "ssh"},
      access: "read_write",
    })),
    hardware_resources: [],
  };

  let hardwareRoot = null;
  let switcher = null;
  let trigger = null;
  let menu = null;
  let optionButtons = [];

  const mountHardwareDOM = () => {
    panelBody.children.length = 0;
    hardwareRoot = new FakeEl("hardware-tool", ["hardware-tool"]);
    hardwareRoot.dataset.taskId = detail.task.id;
    switcher = new FakeEl("", ["hardware-title-group-switcher"]);
    trigger = new FakeEl("hardware-title-group-trigger", ["hardware-title-group-trigger"]);
    const span = new FakeEl();
    span.tagName = "SPAN";
    trigger.appendChild(span);
    menu = new FakeEl("hardware-title-group-menu", ["hardware-title-group-menu"]);
    menu.hidden = true;
    optionButtons = detail.hardware.map(group => {
      const btn = new FakeEl();
      btn.dataset.hardwareTitleGroup = group.id;
      btn.textContent = group.description;
      menu.appendChild(btn);
      return btn;
    });
    switcher.appendChild(trigger);
    switcher.appendChild(menu);
    hardwareRoot.appendChild(switcher);
    panelBody.appendChild(hardwareRoot);
  };

  Object.defineProperty(panelBody, "innerHTML", {
    get() { return ""; },
    set() { mountHardwareDOM(); },
  });

  globalThis.Node = FakeEl;
  globalThis.HTMLElement = FakeEl;
  globalThis.Element = FakeEl;
  globalThis.document = doc;
  globalThis.window = {
    innerWidth: 390,
    innerHeight: 844,
    setTimeout(fn) { const id = ++timerID; timers.set(id, fn); return id; },
    clearTimeout(id) { timers.delete(id); },
    addEventListener(name, fn) { doc.addEventListener(`win:${name}`, fn); },
    removeEventListener(name, fn) { doc.removeEventListener(`win:${name}`, fn); },
  };
  api.hardwareTerminal = async () => ({status: {connected: false}, stream: {items: [], latest_sequence: 0}});

  try {
    mountHardwareDOM();
    hw.bindHardwarePanel(detail, () => {});

    // Opening the dropdown portals #hardware-title-group-menu directly onto document.body at z-index 120.
    trigger.fire("click");
    assert.equal(menu.hidden, false);
    assert.equal(menu.parentElement, body, "open menu must portal to document.body above xterm");
    assert.equal(menu.classList.contains("hardware-title-group-menu-portal"), true);
    assert.equal(menu.style.position, "fixed");
    assert.equal(menu.style.zIndex, "120");
    assert.equal(trigger.getAttribute("aria-expanded"), "true");

    // Clicking outside dismisses the portal and returns the menu home.
    const outside = new FakeEl("outside");
    doc.fire("pointerdown", {target: outside});
    assert.equal(menu.hidden, true);
    assert.equal(menu.parentElement, switcher);
    assert.equal(menu.classList.contains("hardware-title-group-menu-portal"), false);
    assert.equal(trigger.getAttribute("aria-expanded"), "false");

    // Re-open and click the bottom-most device ("T23P-57A8") -> switches cleanly and leaves no orphan portal on body.
    trigger.fire("click");
    assert.equal(menu.parentElement, body);
    const lastOption = optionButtons[optionButtons.length - 1];
    assert.equal(lastOption.textContent, "T23P-57A8 · SSH · 尚未读取连接状态");
    lastOption.fire("click");
    assert.equal(body.querySelectorAll(".hardware-title-group-menu-portal").length, 0);
    assert.equal(trigger.querySelector("span").textContent, "T23P-57A8");

    // Open again and stop panel (task switch / drawer close) -> cleans up portal with zero orphans.
    trigger.fire("click");
    assert.equal(menu.parentElement, body);
    hw.stopHardwarePanel();
    assert.equal(body.querySelectorAll(".hardware-title-group-menu-portal").length, 0);
    assert.equal(menu.hidden, true);
  } finally {
    hw.stopHardwarePanel();
    await new Promise(resolve => setImmediate(resolve));
    api.hardwareTerminal = origTerminal;
    for (const [key, value] of Object.entries(originals)) {
      if (value === undefined) delete globalThis[key]; else globalThis[key] = value;
    }
  }
});

test("hardware panel CSS eliminates wide-screen row override, removes 42px collapsed rail, and keeps config overlay above xterm", () => {
  const baseConsoleIdx = cssSource.search(/\.hardware-console\s*\{[^}]*grid-row:\s*1;/);
  const wideContainerIdx = cssSource.indexOf("@container hardware-area (min-width: 760px)");
  assert.ok(baseConsoleIdx >= 0, "base .hardware-console rule must place console on grid-row: 1");
  assert.ok(wideContainerIdx > baseConsoleIdx, "@container hardware-area (min-width: 760px) must appear after base .hardware-console rule");
  assert.doesNotMatch(cssSource, /\.hardware-console\s*\{[^}]*grid-row:\s*2;/, ".hardware-console must not declare grid-row: 2");
  assert.match(cssSource, /\.hardware-config:not\(\[open\]\)\s*\{\s*display:\s*none;\s*\}/);
  assert.match(cssSource, /\.hardware-config\[open\]\s*\{[^}]*position:\s*absolute;[^}]*inset:\s*0;[^}]*z-index:\s*4;/);
  assert.doesNotMatch(cssSource, /\.hardware-group-row|#hardware-config-collapse/);
  const wideBlock = cssSource.slice(wideContainerIdx, cssSource.indexOf("\n}\n", wideContainerIdx) + 2);
  assert.match(wideBlock, /\.hardware-tool\.config-collapsed\s*\{[^}]*grid-template-columns:\s*minmax\(0,1fr\);/);
  assert.doesNotMatch(wideBlock, /42px/);
  assert.match(wideBlock, /\.hardware-tool \.hardware-config\[open\] \+ \.hardware-console\s*\{[^}]*grid-column:\s*2;[^}]*grid-row:\s*1;[^}]*visibility:\s*visible;/);
  assert.match(cssSource, /@container ui-viewport \(max-width: 900px\)[\s\S]*?\.task-grid\.task-tool-open \.task-tool-panel,\s*\.task-grid\.task-tool-open\.task-tool-split \.task-tool-panel\s*\{[^}]*position:\s*absolute;[^}]*inset:\s*0;[^}]*width:\s*100%;[^}]*border-left:\s*0;[^}]*box-shadow:\s*none;/);
  assert.match(cssSource, /@container ui-viewport \(max-width: 760px\)[\s\S]*?\.task-grid\.task-tool-open \.task-tool-panel,\s*\.task-grid\.task-tool-open\.task-tool-split \.task-tool-panel\s*\{[^}]*position:\s*absolute;[^}]*inset:\s*0;[^}]*width:\s*100%;[^}]*border-left:\s*0;[^}]*box-shadow:\s*none;/);
  assert.doesNotMatch(cssSource, /\.task-tool-panel\s*\{[^}]*calc\(100% - 24px\)/);
});

test("hardware toolbar config toggle stays synchronized with details toggle events", async () => {
  const hwURL = pathToFileURL(resolve(root, "build/hardware_panel.js"));
  const hw = await import(hwURL);
  const hwSource = await readFile(hwURL, "utf8");
  const {api} = await import(new URL(hwSource.match(/from "(\.\/api\.js[^"]*)"/)[1], hwURL));

  const originals = Object.fromEntries(["window", "document", "Node", "HTMLElement", "Element"].map(key => [key, globalThis[key]]));
  const origTerminal = api.hardwareTerminal;
  const timers = new Map();
  let timerID = 0;

  class FakeEl {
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
      this.children = [];
      this.parentElement = null;
      this.isConnected = true;
      this.open = false;
      this.hidden = false;
      this.onclick = null;
    }
    appendChild(child) {
      child.parentElement = this;
      this.children.push(child);
      return child;
    }
    contains(node) {
      let cur = node;
      while (cur) {
        if (cur === this) return true;
        cur = cur.parentElement;
      }
      return false;
    }
    addEventListener(name, fn) {
      if (!this.listeners.has(name)) this.listeners.set(name, new Set());
      this.listeners.get(name).add(fn);
    }
    removeEventListener(name, fn) { this.listeners.get(name)?.delete(fn); }
    fire(name, event = {}) {
      const payload = {preventDefault() {}, stopPropagation() {}, target: this, currentTarget: this, ...event};
      if (name === "click" && typeof this.onclick === "function") this.onclick(payload);
      for (const fn of [...(this.listeners.get(name) || [])]) fn(payload);
    }
    setAttribute(name, value) { this.attributes.set(name, String(value)); }
    getAttribute(name) { return this.attributes.get(name) ?? null; }
    focus() { globalThis.document.activeElement = this; }
    querySelector(sel) { return this.querySelectorAll(sel)[0] || null; }
    querySelectorAll(sel) {
      const results = [];
      const walk = node => {
        for (const child of node.children) {
          if ((sel.startsWith("#") && child.id === sel.slice(1)) || (sel.startsWith(".") && child.classes.has(sel.slice(1)))) {
            results.push(child);
          }
          walk(child);
        }
      };
      walk(this);
      return results;
    }
  }

  const doc = new FakeEl("doc");
  const body = new FakeEl("body");
  doc.appendChild(body);
  doc.body = body;
  doc.activeElement = null;
  const hardwareRoot = new FakeEl("hardware-tool", ["hardware-tool", "config-collapsed"]);
  const config = new FakeEl("hardware-config", ["hardware-config"]);
  const toggleBtn = new FakeEl("hardware-config-toggle", ["icon-button", "hardware-config-toggle"]);
  toggleBtn.setAttribute("aria-expanded", "false");
  hardwareRoot.appendChild(config);
  hardwareRoot.appendChild(toggleBtn);
  body.appendChild(hardwareRoot);

  const detail = {
    task: {id: "task-hw-config-sync", status: "active", read_only: false},
    hardware: [{id: "hw-1", task_id: "task-hw-config-sync", position: 0, description: "Board", mode: "serial", serial: {device: "/dev/ttyUSB0"}, network: {}, access: "read_write"}],
    hardware_resources: [],
  };

  globalThis.Node = FakeEl;
  globalThis.HTMLElement = FakeEl;
  globalThis.Element = FakeEl;
  globalThis.document = doc;
  globalThis.window = {
    setTimeout(fn) { const id = ++timerID; timers.set(id, fn); return id; },
    clearTimeout(id) { timers.delete(id); },
  };
  api.hardwareTerminal = async () => ({status: {connected: false}, stream: {items: [], latest_sequence: 0}});

  try {
    hw.bindHardwarePanel(detail, () => {});

    // Clicking toolbar toggle opens config and highlights the button.
    toggleBtn.fire("click");
    assert.equal(config.open, true);
    assert.equal(hardwareRoot.classList.contains("config-collapsed"), false);
    assert.equal(toggleBtn.classList.contains("active"), true);
    assert.equal(toggleBtn.getAttribute("aria-expanded"), "true");

    // Clicking toolbar toggle a second time collapses config.
    toggleBtn.fire("click");
    assert.equal(config.open, false);
    assert.equal(hardwareRoot.classList.contains("config-collapsed"), true);
    assert.equal(toggleBtn.classList.contains("active"), false);
    assert.equal(toggleBtn.getAttribute("aria-expanded"), "false");

    // Native <details> toggle (e.g. clicking narrow-screen <summary>返回终端</summary> or setting details.open) stays in sync.
    config.open = true;
    config.fire("toggle");
    assert.equal(hardwareRoot.classList.contains("config-collapsed"), false);
    assert.equal(toggleBtn.classList.contains("active"), true);
    assert.equal(toggleBtn.getAttribute("aria-expanded"), "true");

    doc.activeElement = config;
    config.open = false;
    config.fire("toggle");
    assert.equal(hardwareRoot.classList.contains("config-collapsed"), true);
    assert.equal(toggleBtn.classList.contains("active"), false);
    assert.equal(toggleBtn.getAttribute("aria-expanded"), "false");
    assert.equal(doc.activeElement, toggleBtn);
  } finally {
    hw.stopHardwarePanel();
    await new Promise(resolve => setImmediate(resolve));
    api.hardwareTerminal = origTerminal;
    for (const [key, value] of Object.entries(originals)) {
      if (value === undefined) delete globalThis[key]; else globalThis[key] = value;
    }
  }
});
