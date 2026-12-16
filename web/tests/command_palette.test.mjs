import test from "node:test";
import assert from "node:assert/strict";
import {readFile} from "node:fs/promises";
import {resolve} from "node:path";
import {pathToFileURL} from "node:url";

const webRoot = resolve(import.meta.dirname, "..");
const palette = await import(pathToFileURL(resolve(webRoot, "build", "command_palette.js")).href);

function commandItem(kind, id, label, detail, target, keywords = []) {
  return {id: `${kind}:${id}`, kind, label, detail, target, keywords};
}

function sampleItems() {
  return [
    commandItem("task", "task-352", "AHA2 Web：全局搜索/命令面板", "task-352 · AHA2 · AHA2-BUILDER-SERVER · 执行中", "task-352", ["执行中", "active"]),
    commandItem("task", "task-101", "模型健康检测", "task-101 · AHA2 · AHA2-BUILDER-SERVER · 已完成", "task-101", ["已完成"]),
    commandItem("project", "project-aha2", "AHA2", "项目", "project-aha2", ["project"]),
    commandItem("workspace", "ws-builder", "AHA2-BUILDER-SERVER", "Workspace · AHA2 · /srv/build", "project-aha2", ["workspace"]),
    commandItem("page", "models", "模型", "模型列表与健康检测", "models", ["model"]),
    commandItem("action", "new-task", "新建任务", "打开创建任务面板", "new-task", ["create"]),
  ];
}

test("executing an item drops composer focus before navigation starts", async () => {
  const calls = [];
  let releaseNavigation;
  const navigation = new Promise(resolve => {
    releaseNavigation = resolve;
  });
  const running = palette.runPaletteSelection({
    closePalette(restorePreviousFocus) {
      calls.push(`close:${restorePreviousFocus}`);
    },
    focusTrigger() {
      calls.push("focus");
    },
    navigate() {
      calls.push("navigate");
      return navigation;
    },
  });
  // This is the regression: previously the palette closed with focus restored
  // to the old Task composer, and only then openTask changed state.
  assert.deepEqual(calls, ["close:false", "focus", "navigate"]);
  releaseNavigation();
  await running;
  assert.deepEqual(calls, ["close:false", "focus", "navigate"]);
});

test("Ctrl+K and Cmd+K open the palette while plain K does not", () => {
  assert.equal(palette.isPaletteShortcut({key: "k", ctrlKey: true}), true);
  assert.equal(palette.isPaletteShortcut({key: "K", metaKey: true}), true);
  assert.equal(palette.isPaletteShortcut({key: "k"}), false);
  assert.equal(palette.isPaletteShortcut({key: "k", ctrlKey: true, shiftKey: true}), false);
  assert.equal(palette.isPaletteShortcut({key: "k", metaKey: true, altKey: true}), false);
});

test("Alt+P opens the pet workbench by physical key and stays out of IME and other modifiers", () => {
  const shortcut = palette.isPetWorkbenchShortcut;
  assert.deepEqual(palette.PET_WORKBENCH_SHORTCUT, {code: "KeyP", label: "Alt+P", macLabel: "⌥P"});
  assert.equal(shortcut({key: "p", code: "KeyP", altKey: true}), true);
  // macOS Option+P types "π": the physical key still matches.
  assert.equal(shortcut({key: "π", code: "KeyP", altKey: true}), true);
  // A different layout puts another letter on the physical P key; the
  // shortcut follows the key, like Ctrl+K follows "k".
  assert.equal(shortcut({key: "p", code: "KeyP"}), false, "no modifier");
  assert.equal(shortcut({key: "p", code: "KeyP", altKey: true, shiftKey: true}), false);
  assert.equal(shortcut({key: "p", code: "KeyP", altKey: true, ctrlKey: true}), false, "AltGr reports Ctrl+Alt on Windows");
  assert.equal(shortcut({key: "p", code: "KeyP", altKey: true, metaKey: true}), false);
  assert.equal(shortcut({key: "o", code: "KeyO", altKey: true}), false);
  assert.equal(shortcut({key: "p", code: "KeyP", altKey: true, isComposing: true}), false, "IME composing");
  assert.equal(shortcut({key: "Process", code: "KeyP", altKey: true, keyCode: 229}), false, "IME keyCode 229");
  assert.equal(palette.petWorkbenchShortcutLabel("Win32"), "Alt+P");
  assert.equal(palette.petWorkbenchShortcutLabel("MacIntel"), "⌥P");
});

test("IME composition swallows Enter and arrows until the composition is committed", () => {
  const context = {count: 3, activeIndex: 1};
  assert.deepEqual(
    palette.paletteKeyAction({key: "Enter", isComposing: true}, context),
    {handled: false},
  );
  assert.deepEqual(
    palette.paletteKeyAction({key: "ArrowDown", keyCode: 229}, context),
    {handled: false},
  );
  assert.deepEqual(
    palette.paletteKeyAction({key: "Enter", isComposing: false}, {count: 3, activeIndex: 1, composing: true}),
    {handled: false},
  );
  assert.deepEqual(
    palette.paletteKeyAction({key: "Enter"}, {count: 3, activeIndex: 1}),
    {handled: true, action: "select", activeIndex: 1},
  );
});

test("WebKit's post-composition Enter is ignored even with isComposing=false", () => {
  assert.equal(palette.COMMAND_PALETTE_COMPOSITION_GUARD_MS, 50);
  assert.deepEqual(
    palette.paletteKeyAction({key: "Enter", keyCode: 13, isComposing: false}, {count: 2, activeIndex: 0, justComposed: true}),
    {handled: false},
    "Safari fires compositionend before the committing Enter keydown",
  );
  assert.equal(
    palette.paletteKeyAction({key: "Enter"}, {count: 2, activeIndex: 0, justComposed: false}).action,
    "select",
    "the guard must expire so a later Enter still selects",
  );
  assert.equal(
    palette.paletteKeyAction({key: "ArrowDown"}, {count: 2, activeIndex: 0, justComposed: true}).action,
    "down",
    "only Enter belongs to the composition commit",
  );
});

test("arrow keys move the selection and wrap at both ends", () => {
  assert.equal(palette.paletteKeyAction({key: "ArrowDown"}, {count: 3, activeIndex: 2}).activeIndex, 0);
  assert.equal(palette.paletteKeyAction({key: "ArrowUp"}, {count: 3, activeIndex: 0}).activeIndex, 2);
  assert.equal(palette.paletteKeyAction({key: "ArrowDown"}, {count: 3, activeIndex: 0}).activeIndex, 1);
  assert.deepEqual(palette.paletteKeyAction({key: "Escape"}, {count: 3, activeIndex: 0}), {handled: true, action: "close"});
  // An empty result list must not select anything.
  assert.deepEqual(palette.paletteKeyAction({key: "Enter"}, {count: 0, activeIndex: 0}), {handled: true, action: "none"});
});

test("the task code, project name, workspace name and status all filter", () => {
  const items = sampleItems();
  const byCode = palette.buildCommandSections({query: "352", items, recent: []});
  assert.deepEqual(byCode.map(section => section.id), ["tasks"]);
  assert.equal(byCode[0].items[0].target, "task-352");

  const byProject = palette.buildCommandSections({query: "AHA2", items, recent: []});
  assert.equal(byProject[0].id, "tasks");
  // Project and workspace rows are found by the same term and stay in their
  // own groups; Task rows sort above them.
  assert.ok(byProject.some(section => section.id === "projects" && section.items.some(item => item.target === "project-aha2")));
  assert.ok(byProject.some(section => section.id === "workspaces" && section.items.some(item => item.label === "AHA2-BUILDER-SERVER")));

  const byStatus = palette.buildCommandSections({query: "执行中", items, recent: []});
  assert.deepEqual(byStatus[0].items.map(item => item.target), ["task-352"]);

  const byPage = palette.buildCommandSections({query: "模型", items, recent: []});
  assert.ok(byPage.some(section => section.id === "pages" && section.items.some(item => item.target === "models")));

  const byAction = palette.buildCommandSections({query: "新建", items, recent: []});
  assert.ok(byAction.some(section => section.id === "actions" && section.items.some(item => item.target === "new-task")));

  assert.deepEqual(palette.buildCommandSections({query: "没有这个任务", items, recent: []}), []);
});

test("empty input shows page entries, actions and at most five recent Tasks", () => {
  const items = sampleItems();
  const recent = [1, 2, 3, 4, 5, 6].map(index => commandItem("task", `recent-${index}`, `最近任务 ${index}`, "", `recent-${index}`));
  const sections = palette.buildCommandSections({query: "   ", items, recent});
  assert.deepEqual(sections.map(section => section.id), ["pages", "actions", "recent"]);
  assert.deepEqual(sections.map(section => section.label), ["页面", "动作", "最近打开"]);
  assert.equal(sections[2].items.length, 5);
  assert.ok(!sections.some(section => section.id === "tasks"), "an empty query must not dump every Task");
});

test("selecting a result keeps the routing target for Tasks, Projects and pages", () => {
  const items = sampleItems();
  const sections = palette.buildCommandSections({query: "", items, recent: []});
  const flattened = palette.flattenCommandSections(sections);
  assert.equal(palette.activeCommandItem(sections, 0).target, "models");
  assert.equal(flattened[1].target, "new-task");
  assert.equal(palette.activeCommandItem(sections, -1).target, "new-task", "negative indexes wrap");

  const taskSections = palette.buildCommandSections({query: "352", items, recent: []});
  const selected = palette.activeCommandItem(taskSections, 0);
  const action = palette.paletteKeyAction({key: "Enter"}, {count: palette.flattenCommandSections(taskSections).length, activeIndex: 0});
  assert.equal(action.action, "select");
  assert.equal(selected.target, "task-352");
});

test("the filter debounces by 100ms and only runs the latest query", () => {
  const calls = [];
  const handles = [];
  const timers = {
    setTimeout(callback, delayMs) {
      const handle = {callback, delayMs, cancelled: false};
      handles.push(handle);
      return handle;
    },
    clearTimeout(handle) {
      handle.cancelled = true;
    },
  };
  const debouncer = palette.createDebouncer(100, value => calls.push(value), timers);
  debouncer.schedule("gl");
  debouncer.schedule("glob");
  assert.equal(handles.length, 2);
  assert.equal(handles[0].cancelled, true);
  assert.equal(handles[1].cancelled, false);
  assert.equal(handles[1].delayMs, 100);
  assert.equal(debouncer.pending(), true);
  handles[1].callback();
  assert.deepEqual(calls, ["glob"]);
  assert.equal(debouncer.pending(), false);
  debouncer.schedule("stale");
  debouncer.cancel();
  assert.equal(handles[2].cancelled, true);
  assert.deepEqual(calls, ["glob"]);
});

test("Enter flushes the pending debounced query instead of using stale results", () => {
  const calls = [];
  let pending = null;
  const timers = {
    setTimeout(callback) {
      pending = callback;
      return 1;
    },
    clearTimeout() {
      pending = null;
    },
  };
  const debouncer = palette.createDebouncer(100, value => calls.push(value), timers);
  debouncer.schedule("352");
  assert.deepEqual(calls, []);
  assert.equal(debouncer.flush(), true);
  assert.deepEqual(calls, ["352"]);
  assert.equal(debouncer.pending(), false);
  assert.equal(debouncer.flush(), false, "nothing is left to flush");
  assert.equal(pending, null, "the timer was cleared, not run twice");
});

test("recent Tasks are de-duplicated, kept newest-first and capped at five", () => {
  const values = new Map();
  const storage = {
    getItem(key) { return values.get(key) ?? null; },
    setItem(key, value) { values.set(key, value); },
  };
  for (const id of ["t1", "t2", "t3", "t4", "t5", "t6"]) palette.rememberRecentTaskID(storage, id);
  assert.deepEqual(palette.readRecentTaskIDs(storage), ["t6", "t5", "t4", "t3", "t2"]);
  palette.rememberRecentTaskID(storage, "t4");
  assert.deepEqual(palette.readRecentTaskIDs(storage), ["t4", "t6", "t5", "t3", "t2"]);
  assert.equal(palette.readRecentTaskIDs({getItem: () => "not json", setItem() {}}).length, 0);
  assert.equal(palette.rememberRecentTaskID(storage, "t4", 2).length, 2);
});

function createFakeDOM() {
  class FakeEvent {
    constructor(type, init = {}) {
      this.type = type;
      this.key = init.key ?? "";
      this.code = init.code;
      this.keyCode = init.keyCode ?? 0;
      this.ctrlKey = Boolean(init.ctrlKey);
      this.metaKey = Boolean(init.metaKey);
      this.altKey = Boolean(init.altKey);
      this.shiftKey = Boolean(init.shiftKey);
      this.isComposing = Boolean(init.isComposing);
      this.bubbles = Boolean(init.bubbles);
      this.target = init.target ?? null;
      this.defaultPrevented = false;
    }
    preventDefault() { this.defaultPrevented = true; }
  }

  class FakeElement {
    constructor(tag, doc) {
      this.tagName = tag.toUpperCase();
      this.doc = doc;
      this.id = "";
      this.className = "";
      this.dataset = {};
      this.attributes = new Map();
      this.children = [];
      this.parent = null;
      this.listeners = new Map();
      this.value = "";
      this.textContent = "";
      this.open = false;
      this.visible = true;
      this.focusCount = 0;
      this._innerHTML = "";
    }
    get isConnected() {
      let cur = this;
      while (cur) {
        if (cur === this.doc.body) return true;
        cur = cur.parent;
      }
      return false;
    }
    get classList() {
      return {
        toggle: (name, force) => {
          const set = new Set(this.className.split(/\s+/).filter(Boolean));
          if (force) set.add(name);
          else set.delete(name);
          this.className = [...set].join(" ");
        },
        contains: name => this.className.split(/\s+/).includes(name),
      };
    }
    set innerHTML(html) {
      this._innerHTML = String(html);
      this.children = [];
      if (this._innerHTML.includes('id="command-palette-input"')) {
        const input = new FakeElement("input", this.doc);
        input.id = "command-palette-input";
        input.setAttribute("role", "combobox");
        input.setAttribute("aria-controls", "command-palette-listbox");
        const listbox = new FakeElement("div", this.doc);
        listbox.id = "command-palette-listbox";
        listbox.setAttribute("role", "listbox");
        const count = new FakeElement("p", this.doc);
        count.id = "command-palette-count";
        count.setAttribute("role", "status");
        count.setAttribute("aria-live", "polite");
        const closeBtn = new FakeElement("button", this.doc);
        closeBtn.setAttribute("data-command-palette-close", "");
        this.appendChild(input);
        this.appendChild(listbox);
        this.appendChild(count);
        this.appendChild(closeBtn);
      }
      for (const match of this._innerHTML.matchAll(/id="(command-palette-option-(\d+))" data-command-index="(\d+)"/g)) {
        const opt = new FakeElement("div", this.doc);
        opt.id = match[1];
        opt.dataset.commandIndex = match[3];
        opt.setAttribute("data-command-index", match[3]);
        opt.setAttribute("role", "option");
        opt.setAttribute("aria-selected", "false");
        this.appendChild(opt);
      }
    }
    get innerHTML() { return this._innerHTML; }
    appendChild(child) {
      child.parent = this;
      if (!this.children.includes(child)) this.children.push(child);
      return child;
    }
    remove() {
      if (!this.parent) return;
      this.parent.children = this.parent.children.filter(item => item !== this);
      this.parent = null;
    }
    setAttribute(name, value) { this.attributes.set(name, String(value)); }
    getAttribute(name) { return this.attributes.has(name) ? this.attributes.get(name) : null; }
    removeAttribute(name) { this.attributes.delete(name); }
    addEventListener(type, fn) {
      if (!this.listeners.has(type)) this.listeners.set(type, []);
      this.listeners.get(type).push(fn);
    }
    removeEventListener(type, fn) {
      const list = this.listeners.get(type);
      if (!list) return;
      this.listeners.set(type, list.filter(item => item !== fn));
    }
    dispatchEvent(event) {
      if (!event.target) event.target = this;
      for (const fn of [...(this.listeners.get(event.type) || [])]) fn(event);
      if (event.bubbles) {
        if (this.parent) this.parent.dispatchEvent(event);
        else this.doc.dispatchEvent(event);
      }
      return !event.defaultPrevented;
    }
    matches(selector) {
      if (selector.startsWith("#")) return this.id === selector.slice(1);
      if (selector.startsWith("[") && selector.endsWith("]")) {
        const attr = selector.slice(1, -1);
        return this.attributes.has(attr) || (attr === "data-command-index" && this.dataset.commandIndex !== undefined);
      }
      return false;
    }
    closest(selector) {
      let cur = this;
      while (cur) {
        if (cur.matches(selector)) return cur;
        cur = cur.parent;
      }
      return null;
    }
    querySelectorAll(selector) {
      const found = [];
      const walk = node => {
        for (const child of node.children) {
          if (child.matches(selector)) found.push(child);
          walk(child);
        }
      };
      walk(this);
      return found;
    }
    querySelector(selector) { return this.querySelectorAll(selector)[0] || null; }
    getClientRects() { return this.visible ? [{width: 100, height: 32}] : []; }
    focus() {
      this.focusCount++;
      this.doc.activeElement = this;
    }
    showModal() { this.open = true; }
    close() { this.open = false; }
    scrollIntoView() {}
  }

  const doc = {
    activeElement: null,
    listeners: new Map(),
    addedListeners: [],
    removedListeners: [],
    body: null,
    createElement(tag) { return new FakeElement(tag, doc); },
    querySelectorAll(selector) { return doc.body.querySelectorAll(selector); },
    querySelector(selector) { return doc.body.querySelector(selector); },
    addEventListener(type, fn) {
      doc.addedListeners.push({type, fn});
      if (!doc.listeners.has(type)) doc.listeners.set(type, []);
      doc.listeners.get(type).push(fn);
    },
    removeEventListener(type, fn) {
      doc.removedListeners.push({type, fn});
      const list = doc.listeners.get(type);
      if (!list) return;
      doc.listeners.set(type, list.filter(item => item !== fn));
    },
    dispatchEvent(event) {
      for (const fn of [...(doc.listeners.get(event.type) || [])]) fn(event);
      return !event.defaultPrevented;
    },
  };
  doc.body = new FakeElement("body", doc);
  return {doc, FakeEvent, FakeElement};
}

function createFakeTimers() {
  const handles = [];
  return {
    handles,
    timers: {
      setTimeout(callback, delayMs) {
        const handle = {callback, delayMs, cancelled: false};
        handles.push(handle);
        return handle;
      },
      clearTimeout(handle) { handle.cancelled = true; },
    },
    flushLast() {
      const active = [...handles].reverse().find(item => !item.cancelled);
      if (active) active.callback();
    },
  };
}

test("controller owns single mount, idempotent attach, search/IME, execute-once, focus restore and storage faults", async () => {
  const {doc, FakeEvent} = createFakeDOM();
  const fakeTimers = createFakeTimers();
  let clockMs = 1000;
  const trigger = doc.createElement("button");
  trigger.setAttribute("data-command-palette-open", "");
  doc.body.appendChild(trigger);
  const composer = doc.createElement("textarea");
  doc.body.appendChild(composer);

  const selected = [];
  const errors = [];
  let releaseNav = null;
  let customFocusCalls = 0;
  let storeMap = new Map([[palette.RECENT_TASKS_STORAGE_KEY, JSON.stringify(["deleted-task", "task-101"])]]);
  let throwOnStorage = false;
  const storage = () => ({
    getItem(key) {
      if (throwOnStorage) throw new Error("read denied");
      return storeMap.get(key) ?? null;
    },
    setItem(key, value) {
      if (throwOnStorage) throw new Error("write denied");
      storeMap.set(key, value);
    },
  });

  let liveItems = [
    ...sampleItems(),
    palette.createCommandItem(
      "action",
      "custom-focus",
      "自定义聚焦命令",
      "验证自描述扩展",
      ["custom", "focus"],
      "custom-focus",
      () => { selected.push("custom-run"); },
      () => { customFocusCalls++; return true; },
    ),
  ];

  const controller = palette.createCommandPaletteController({
    canOpen: () => true,
    items: () => liveItems,
    select: item => {
      selected.push(`select:${item.kind}:${item.target}`);
      if (item.target === "task-352") {
        return new Promise(resolve => { releaseNav = resolve; });
      }
      if (item.target === "fail-task") throw new Error("boom");
    },
    storage,
    onError: error => errors.push(error instanceof Error ? error.message : String(error)),
    doc,
    now: () => clockMs,
    timers: fakeTimers.timers,
  });

  // Calling attach() twice must not register duplicate shortcut or trigger listeners.
  const detach1 = controller.attach();
  const detach2 = controller.attach();
  assert.equal(detach1, detach2);

  // Trigger click opens once and mounts exactly one dialog.
  trigger.focus();
  trigger.dispatchEvent(new FakeEvent("click", {bubbles: true}));
  assert.equal(controller.isOpen(), true);
  assert.equal(doc.querySelectorAll("#command-palette").length, 1);
  // Redundant open() while open keeps single dialog and preserves original openedFrom.
  controller.open();
  assert.equal(doc.querySelectorAll("#command-palette").length, 1);

  // Escape closes and restores focus to trigger.
  const input = doc.querySelector("#command-palette-input");
  const dialog = doc.querySelector("#command-palette");
  input.dispatchEvent(new FakeEvent("keydown", {key: "Escape"}));
  assert.equal(controller.isOpen(), false);
  assert.equal(doc.activeElement, trigger);

  // Single Ctrl+K opens cleanly (would immediately re-close if shortcut were duplicated).
  doc.dispatchEvent(new FakeEvent("keydown", {key: "k", ctrlKey: true}));
  assert.equal(controller.isOpen(), true);
  // Second Ctrl+K closes and restores focus.
  doc.dispatchEvent(new FakeEvent("keydown", {key: "k", ctrlKey: true}));
  assert.equal(controller.isOpen(), false);
  assert.equal(doc.activeElement, trigger);

  // Self-describing command executes its co-located run + focusAfter without touching select().
  const flushMicrotasks = () => new Promise(resolve => setImmediate(resolve));
  controller.open();
  input.value = "custom";
  input.dispatchEvent(new FakeEvent("input"));
  // Immediate Enter flushes debounce before timer fires.
  input.dispatchEvent(new FakeEvent("keydown", {key: "Enter"}));
  await flushMicrotasks();
  assert.deepEqual(selected, ["custom-run"]);
  assert.equal(customFocusCalls, 1, "co-located focusAfter handled focus");

  // IME composition blocks Enter/cancel; post-compositionend 50ms guard swallows Enter.
  selected.length = 0;
  composer.focus();
  controller.open();
  input.value = "352";
  input.dispatchEvent(new FakeEvent("input"));
  fakeTimers.flushLast();
  input.dispatchEvent(new FakeEvent("compositionstart"));
  input.dispatchEvent(new FakeEvent("keydown", {key: "Enter"}));
  dialog.dispatchEvent(new FakeEvent("cancel"));
  assert.equal(controller.isOpen(), true, "cancel ignored while composing");
  assert.deepEqual(selected, []);
  clockMs = 2000;
  input.dispatchEvent(new FakeEvent("compositionend"));
  clockMs = 2030;
  input.dispatchEvent(new FakeEvent("keydown", {key: "Enter", keyCode: 13}));
  assert.equal(controller.isOpen(), true, "Enter within 50ms guard swallowed");
  assert.deepEqual(selected, []);

  // After 50ms guard expires, same-session Enter + duplicate Enter + mouse click execute task-352 EXACTLY ONCE!
  clockMs = 2060;
  const option0 = doc.querySelector("[data-command-index]");
  input.dispatchEvent(new FakeEvent("keydown", {key: "Enter"}));
  input.dispatchEvent(new FakeEvent("keydown", {key: "Enter"}));
  option0.dispatchEvent(new FakeEvent("click", {bubbles: true}));
  assert.equal(controller.isOpen(), false);
  assert.equal(doc.activeElement, trigger, "composer focus dropped to trigger before async task resolves");
  assert.deepEqual(selected, ["select:task:task-352"], "same-session keyboard + mouse dedupe prevents double navigation");
  releaseNav();
  await flushMicrotasks();

  // Stale click after close() (Escape) must not execute anything.
  selected.length = 0;
  controller.open();
  const staleOption = doc.querySelector("[data-command-index]");
  input.dispatchEvent(new FakeEvent("keydown", {key: "Escape"}));
  assert.equal(controller.isOpen(), false);
  staleOption.dispatchEvent(new FakeEvent("click", {bubbles: true}));
  await flushMicrotasks();
  assert.deepEqual(selected, [], "stale click on closed palette must not execute");

  // Live rebuildIfOpen refreshes open results; closed rebuildIfOpen is a no-op.
  controller.open();
  input.value = "live-999";
  input.dispatchEvent(new FakeEvent("input"));
  fakeTimers.flushLast();
  assert.equal(doc.querySelectorAll("[data-command-index]").length, 0);
  liveItems = [
    ...liveItems,
    palette.createCommandItem("task", "live-999", "实时任务 999", "live-999", ["live-999"]),
  ];
  controller.rebuildIfOpen();
  assert.equal(doc.querySelectorAll("[data-command-index]").length, 1);

  // Storage throwing read/write errors must not break opening or selecting a task.
  throwOnStorage = true;
  selected.length = 0;
  controller.open();
  input.value = "live-999";
  input.dispatchEvent(new FakeEvent("input"));
  fakeTimers.flushLast();
  input.dispatchEvent(new FakeEvent("keydown", {key: "Enter"}));
  await flushMicrotasks();
  assert.deepEqual(selected, ["select:task:live-999"]);
  assert.deepEqual(errors, []);

  // Unregistered/unknown item without run is safely ignored; errors are forwarded and do not wedge executing lock.
  throwOnStorage = false;
  liveItems = [
    palette.createCommandItem("task", "fail-task", "失败任务", "fail-task", ["fail-task"]),
    palette.createCommandItem("action", "unregistered", "未注册动作", "none", ["unregistered"]),
  ];
  controller.open();
  input.value = "fail-task";
  input.dispatchEvent(new FakeEvent("input"));
  fakeTimers.flushLast();
  input.dispatchEvent(new FakeEvent("keydown", {key: "Enter"}));
  await flushMicrotasks();
  assert.deepEqual(errors, ["boom"]);

  // After an error, subsequent selections still run (executing lock was released in finally).
  selected.length = 0;
  controller.open();
  input.value = "unregistered";
  input.dispatchEvent(new FakeEvent("input"));
  fakeTimers.flushLast();
  input.dispatchEvent(new FakeEvent("keydown", {key: "Enter"}));
  await flushMicrotasks();
  assert.deepEqual(selected, ["select:action:unregistered"]);

  // destroy() detaches listeners and removes mounted dialog.
  controller.destroy();
  assert.equal(doc.querySelectorAll("#command-palette").length, 0);
  doc.dispatchEvent(new FakeEvent("keydown", {key: "k", ctrlKey: true}));
  assert.equal(controller.isOpen(), false);
});

test("slow A -> reopen Ctrl+K -> select B runs B once immediately; stale A never steals focus or overwrites errors", async () => {
  const {doc, FakeEvent} = createFakeDOM();
  const fakeTimers = createFakeTimers();
  const flushMicrotasks = () => new Promise(resolve => setImmediate(resolve));
  const trigger = doc.createElement("button");
  trigger.setAttribute("data-command-palette-open", "");
  doc.body.appendChild(trigger);

  const selected = [];
  const errors = [];
  const pending = new Map();
  let customBFocus = 0;
  const items = [
    palette.createCommandItem("task", "task-a", "慢任务 A", "task-a", ["task-a"]),
    palette.createCommandItem("task", "task-b", "新任务 B", "task-b", ["task-b"]),
    palette.createCommandItem("action", "fast-c", "快速动作 C", "fast-c", ["fast-c"], "fast-c", () => { selected.push("run:fast-c"); }, () => { customBFocus++; return true; }),
  ];

  const controller = palette.createCommandPaletteController({
    canOpen: () => true,
    items: () => items,
    select: item => {
      selected.push(item.target);
      return new Promise((resolve, reject) => {
        pending.set(item.target, {resolve, reject});
      });
    },
    storage: () => null,
    onError: error => errors.push(error instanceof Error ? error.message : String(error)),
    doc,
    timers: fakeTimers.timers,
  });
  controller.attach();

  // 1. Open and select slow A (stays pending).
  doc.dispatchEvent(new FakeEvent("keydown", {key: "k", ctrlKey: true}));
  const input = doc.querySelector("#command-palette-input");
  input.value = "task-a";
  input.dispatchEvent(new FakeEvent("input"));
  fakeTimers.flushLast();
  input.dispatchEvent(new FakeEvent("keydown", {key: "Enter"}));
  assert.equal(controller.isOpen(), false);
  assert.deepEqual(selected, ["task-a"]);

  // 2. While A is still pending, Ctrl+K reopens palette and input takes focus.
  doc.dispatchEvent(new FakeEvent("keydown", {key: "k", ctrlKey: true}));
  assert.equal(controller.isOpen(), true);
  assert.equal(doc.activeElement, input);

  // 3. Slow A fails WHILE the reopened palette is open -> must NOT steal focus from input or surface stale error.
  pending.get("task-a").reject(new Error("late A failed"));
  await flushMicrotasks();
  assert.equal(controller.isOpen(), true, "reopened palette stays open when stale A rejects");
  assert.equal(doc.activeElement, input, "stale A finally must not steal focus from reopened palette input");
  assert.deepEqual(errors, [], "stale A rejection must not overwrite new session");

  // 4. Select B in the reopened session -> executes immediately once and closes palette.
  input.value = "task-b";
  input.dispatchEvent(new FakeEvent("input"));
  fakeTimers.flushLast();
  input.dispatchEvent(new FakeEvent("keydown", {key: "Enter"}));
  assert.equal(controller.isOpen(), false, "selecting B must close palette immediately even after slow A");
  assert.deepEqual(selected, ["task-a", "task-b"]);

  // 5. While B is still pending, reopen again and select fast-c (with custom focusAfter); B resolves late.
  doc.dispatchEvent(new FakeEvent("keydown", {key: "k", ctrlKey: true}));
  input.value = "fast-c";
  input.dispatchEvent(new FakeEvent("input"));
  fakeTimers.flushLast();
  input.dispatchEvent(new FakeEvent("keydown", {key: "Enter"}));
  await flushMicrotasks();
  assert.equal(controller.isOpen(), false);
  assert.deepEqual(selected, ["task-a", "task-b", "run:fast-c"]);
  assert.equal(customBFocus, 1);

  // Late B resolve must not call focusTrigger() over fast-c's focus.
  const triggerFocusBefore = trigger.focusCount;
  pending.get("task-b").resolve();
  await flushMicrotasks();
  assert.equal(trigger.focusCount, triggerFocusBefore, "late B finally must not steal focus after fast-c");

  // 6. Normal failure in the active session (no reopen) still calls onError and restores trigger focus.
  doc.dispatchEvent(new FakeEvent("keydown", {key: "k", ctrlKey: true}));
  input.value = "task-a";
  input.dispatchEvent(new FakeEvent("input"));
  fakeTimers.flushLast();
  input.dispatchEvent(new FakeEvent("keydown", {key: "Enter"}));
  pending.get("task-a").reject(new Error("active A failed"));
  await flushMicrotasks();
  assert.deepEqual(errors, ["active A failed"]);
  controller.destroy();
});

test("M2: reopening/closing palette without a new selection preserves active error feedback, defers while open, and isolates onboarding/destroy", async () => {
  const {doc, FakeEvent} = createFakeDOM();
  const fakeTimers = createFakeTimers();
  const flushMicrotasks = () => new Promise(resolve => setImmediate(resolve));
  const trigger = doc.createElement("button");
  trigger.setAttribute("data-command-palette-open", "");
  const outside = doc.createElement("button");
  doc.body.appendChild(trigger);
  doc.body.appendChild(outside);

  const selected = [];
  const errors = [];
  const pending = new Map();
  let onboardingFocusCalls = 0;

  const items = [
    palette.createCommandItem("task", "task-a", "慢任务 A", "task-a", ["task-a"]),
    palette.createCommandItem("task", "task-b", "新任务 B", "task-b", ["task-b"]),
    palette.createCommandItem(
      "action",
      "open-onboarding",
      "首装引导",
      "onboarding",
      ["onboarding"],
      "onboarding",
      () => new Promise((resolve, reject) => {
        selected.push("run:onboarding");
        pending.set("onboarding", {resolve, reject});
      }),
      () => { onboardingFocusCalls++; return true; },
    ),
  ];

  const controller = palette.createCommandPaletteController({
    canOpen: () => true,
    items: () => items,
    select: item => {
      selected.push(item.target);
      return new Promise((resolve, reject) => {
        pending.set(item.target, {resolve, reject});
      });
    },
    storage: () => null,
    onError: error => errors.push(error instanceof Error ? error.message : String(error)),
    doc,
    timers: fakeTimers.timers,
  });
  controller.attach();

  const pick = query => {
    doc.dispatchEvent(new FakeEvent("keydown", {key: "k", ctrlKey: true}));
    const input = doc.querySelector("#command-palette-input");
    input.value = query;
    input.dispatchEvent(new FakeEvent("input"));
    fakeTimers.flushLast();
    input.dispatchEvent(new FakeEvent("keydown", {key: "Enter"}));
    return input;
  };

  // Case 1: Esc BEFORE A fails (no new selection) -> error still reported, stale finally does not steal focus.
  const input = pick("task-a");
  assert.equal(controller.isOpen(), false);
  doc.dispatchEvent(new FakeEvent("keydown", {key: "k", ctrlKey: true}));
  assert.equal(controller.isOpen(), true);
  input.dispatchEvent(new FakeEvent("keydown", {key: "Escape"}));
  assert.equal(controller.isOpen(), false);
  outside.focus();
  pending.get("task-a").reject(new Error("esc-before-fail"));
  await flushMicrotasks();
  assert.deepEqual(errors, ["esc-before-fail"], "Esc without new selection must not swallow A's error");
  assert.equal(doc.activeElement, outside, "stale A finally must not steal focus after Esc");

  // Case 2: A fails WHILE reopened palette is open -> focus stays on input, error deferred until Esc.
  errors.length = 0;
  pick("task-a");
  doc.dispatchEvent(new FakeEvent("keydown", {key: "k", ctrlKey: true}));
  assert.equal(doc.activeElement, input);
  pending.get("task-a").reject(new Error("fail-while-open"));
  await flushMicrotasks();
  assert.equal(controller.isOpen(), true);
  assert.equal(doc.activeElement, input, "deferred failure must not steal focus from open palette");
  assert.deepEqual(errors, [], "error is deferred while palette remains open");
  input.dispatchEvent(new FakeEvent("keydown", {key: "Escape"}));
  assert.equal(controller.isOpen(), false);
  assert.deepEqual(errors, ["fail-while-open"], "dismissing without new selection flushes deferred error once");

  // Case 3: A fails WHILE reopened palette is open, then user selects B -> A's deferred error is discarded.
  errors.length = 0;
  pick("task-a");
  doc.dispatchEvent(new FakeEvent("keydown", {key: "k", ctrlKey: true}));
  pending.get("task-a").reject(new Error("discarded-before-b"));
  await flushMicrotasks();
  assert.deepEqual(errors, []);
  input.value = "task-b";
  input.dispatchEvent(new FakeEvent("input"));
  fakeTimers.flushLast();
  input.dispatchEvent(new FakeEvent("keydown", {key: "Enter"}));
  assert.equal(controller.isOpen(), false);
  pending.get("task-b").resolve();
  await flushMicrotasks();
  assert.deepEqual(errors, [], "selecting B must discard A's deferred error");

  // Case 4: A still pending -> reopen -> select B -> B resolves -> A rejects late -> ignored.
  errors.length = 0;
  pick("task-a");
  const lateA = pending.get("task-a");
  pick("task-b");
  pending.get("task-b").resolve();
  await flushMicrotasks();
  lateA.reject(new Error("late-a-after-b"));
  await flushMicrotasks();
  assert.deepEqual(errors, [], "late A failure after selecting B must not leak onto B");

  // Case 5: Shared onError onboarding path follows the same execID/focusID/deferredError semantics.
  errors.length = 0;
  onboardingFocusCalls = 0;
  pick("onboarding");
  doc.dispatchEvent(new FakeEvent("keydown", {key: "k", ctrlKey: true}));
  pending.get("onboarding").reject(new Error("onboarding-chunk-failed"));
  await flushMicrotasks();
  assert.equal(doc.activeElement, input, "onboarding failure while open must not steal focus");
  assert.equal(onboardingFocusCalls, 0, "stale onboarding focusAfter must not run while palette is open");
  assert.deepEqual(errors, []);
  input.dispatchEvent(new FakeEvent("keydown", {key: "Escape"}));
  assert.deepEqual(errors, ["onboarding-chunk-failed"], "Esc flushes deferred onboarding failure");

  // Case 6: destroy() invalidates pending execution so late rejection never calls onError.
  errors.length = 0;
  pick("task-a");
  const destroyedA = pending.get("task-a");
  controller.destroy();
  destroyedA.reject(new Error("after-destroy"));
  await flushMicrotasks();
  assert.deepEqual(errors, [], "destroy() must invalidate pending execution errors");
});

test("real attach() wiring checks: missing attach ignores triggers/shortcut, repeat attach is idempotent, duplicate controllers double-mount", () => {
  const {doc, FakeEvent} = createFakeDOM();
  const trigger = doc.createElement("button");
  trigger.setAttribute("data-command-palette-open", "");
  doc.body.appendChild(trigger);

  // Check 1: missing attach() wiring -> neither Ctrl+K nor trigger click opens or mounts the palette.
  const unwired = palette.createCommandPaletteController({
    canOpen: () => true,
    items: sampleItems,
    select() {},
    storage: () => null,
    doc,
  });
  doc.dispatchEvent(new FakeEvent("keydown", {key: "k", ctrlKey: true}));
  trigger.dispatchEvent(new FakeEvent("click", {bubbles: true}));
  assert.equal(unwired.isOpen(), false, "without attach(), shortcut and trigger click must not open");
  assert.equal(doc.querySelectorAll("#command-palette").length, 0);
  assert.equal(doc.addedListeners.length, 0);

  // Check 2: real attach() called repeatedly registers exactly 1 keydown + 1 click listener and toggles cleanly.
  const detach1 = unwired.attach();
  const detach2 = unwired.attach();
  assert.equal(detach1, detach2);
  assert.deepEqual(doc.addedListeners.map(entry => entry.type), ["keydown", "click"]);
  doc.dispatchEvent(new FakeEvent("keydown", {key: "k", ctrlKey: true}));
  assert.equal(unwired.isOpen(), true, "single Ctrl+K opens once");
  detach1();
  assert.deepEqual(doc.removedListeners.map(entry => entry.type), ["keydown", "click"]);
  unwired.destroy();

  // Check 3: accidental duplicate controller wiring on the same document (two real attach() calls)
  // registers 4 listeners and mounts 2 #command-palette dialogs on a single trigger click.
  doc.addedListeners.length = 0;
  const first = palette.createCommandPaletteController({canOpen: () => true, items: sampleItems, select() {}, storage: () => null, doc});
  const second = palette.createCommandPaletteController({canOpen: () => true, items: sampleItems, select() {}, storage: () => null, doc});
  first.attach();
  second.attach();
  assert.equal(doc.addedListeners.length, 4, "two separate attach() calls double-register listeners");
  trigger.dispatchEvent(new FakeEvent("click", {bubbles: true}));
  assert.equal(doc.querySelectorAll("#command-palette").length, 2, "duplicate controller attach() violates single-dialog invariant");
  first.destroy();
  second.destroy();
});

test("resolveRecentCommandItems filters deleted tasks and respects storage faults", () => {
  const items = sampleItems();
  const storage = {
    getItem: () => JSON.stringify(["missing-1", "task-101", "task-352", "task-101"]),
    setItem() {},
  };
  const recent = palette.resolveRecentCommandItems(items, storage);
  assert.deepEqual(recent.map(item => item.target), ["task-101", "task-352"]);
  assert.deepEqual(palette.resolveRecentCommandItems(items, {getItem() { throw new Error("denied"); }, setItem() {}}), []);
  assert.equal(palette.paletteShortcutLabel("MacIntel"), "⌘K");
  assert.equal(palette.paletteShortcutLabel("Win32"), "Ctrl K");
});

test("main.ts delegates interaction state to command_palette.ts and keeps app routing/lifecycle wiring", async () => {
  const main = await readFile(resolve(webRoot, "src", "main.ts"), "utf8");
  const paletteSource = await readFile(resolve(webRoot, "src", "command_palette.ts"), "utf8");
  const buildScript = await readFile(resolve(webRoot, "..", "scripts", "build-web.mjs"), "utf8");

  // Interaction state is consolidated in command_palette.ts, not scattered across main.ts globals.
  assert.doesNotMatch(main, /\blet commandPaletteRoot\b/);
  assert.doesNotMatch(main, /\blet commandPaletteVisible\b/);
  assert.doesNotMatch(main, /\blet commandPaletteComposing\b/);
  assert.doesNotMatch(main, /\bfunction runCommandPaletteAction\b/);

  // Real lifecycle assembly in main.ts.
  assert.match(main, /const commandPalette = createCommandPaletteController\(/);
  assert.match(main, /commandPalette\.attach\(\);/);
  assert.match(main, /commandPalette\.rebuildIfOpen\(\);/);
  assert.match(main, /commandPalette\.rememberTask\(taskID\);/);
  assert.match(main, /data-command-palette-open/);
  assert.match(main, /command-palette-trigger/);
  assert.match(main, /command-palette-fab/);

  // Combobox/listbox semantics, IME guard, and 100ms debounce live in command_palette.ts.
  assert.match(paletteSource, /role="combobox"/);
  assert.match(paletteSource, /role="listbox"/);
  assert.match(paletteSource, /aria-activedescendant/);
  assert.match(paletteSource, /aria-selected="false"/);
  assert.match(paletteSource, /role="status" aria-live="polite"/);
  assert.match(paletteSource, /compositionstart/);
  assert.match(paletteSource, /compositionend/);
  assert.match(paletteSource, /COMMAND_PALETTE_DEBOUNCE_MS = 100/);
  assert.match(paletteSource, /COMMAND_PALETTE_COMPOSITION_GUARD_MS = 50/);
  assert.match(paletteSource, /close\(false\);\s*focusTrigger\(\);/);

  // Routing reuses the existing pages and Task detail flow.
  assert.match(main, /return openTask\(item\.target\)/);
  assert.match(main, /state\.selectedProject = project;/);
  assert.match(main, /switchView\(view\)/);
  assert.match(main, /openTaskCreateDialog/);
  assert.match(main, /openPetWorkbenchFor\("handle-pending"\)/);
  assert.match(main, /openPetWorkbenchFor\("approval-history"\)/);
  assert.doesNotMatch(main, /petWorkbenchTab = "approvals";/);

  assert.match(buildScript, /"command_palette", "main"/);

  const styles = await readFile(resolve(webRoot, "src", "styles.css"), "utf8");
  assert.match(styles, /#command-palette \{ width: min\(680px/);
  assert.match(styles, /@container ui-viewport \(max-width: 760px\)[\s\S]*?#command-palette \{ position: fixed;[\s\S]*?height: var\(--visual-viewport-height\)/);
  assert.match(styles, /env\(safe-area-inset-bottom\)/);
});

test("the palette always opens as a centered dialog, never anchored to its trigger", async () => {
  const paletteSource = await readFile(resolve(webRoot, "src", "command_palette.ts"), "utf8");
  const main = await readFile(resolve(webRoot, "src", "main.ts"), "utf8");
  const css = await readFile(resolve(webRoot, "src", "styles.css"), "utf8");
  const start = paletteSource.indexOf("const open = (): void => {");
  assert.ok(start >= 0, "controller open() must exist");
  const body = paletteSource.slice(start, paletteSource.indexOf("\n  const rebuildIfOpen", start));
  assert.doesNotMatch(body, /anchorViewportDialog/);
  assert.doesNotMatch(body, /\.style\.(inset|margin|left|top)/);
  assert.match(body, /dialog\.showModal\(\)/);
  assert.match(css, /#command-palette \{ width: min\(680px,[^}]*margin: calc\(10 \* var\(--layout-vh\)\) auto auto;/);
  assert.match(css, /#command-palette \{ position: fixed; top: var\(--visual-viewport-offset-top\); right: 0; bottom: auto; left: 0;[^}]*margin: 0;/);
  assert.match(main, /anchorViewportDialog\(dialog, trigger\);/);
});
