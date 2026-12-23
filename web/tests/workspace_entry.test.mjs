import test from "node:test";
import assert from "node:assert/strict";
import {setImmediate as settle} from "node:timers/promises";
import {bindWorkspaceLinks} from "../build/workspace_entry.js";
import {mountWorkspaceViewer} from "../build/workspace_viewer.js";

function globals(t, values) {
  for (const [name, value] of Object.entries(values)) {
    const previous = Object.getOwnPropertyDescriptor(globalThis, name);
    Object.defineProperty(globalThis, name, {configurable: true, value});
    t.after(() => previous ? Object.defineProperty(globalThis, name, previous) : delete globalThis[name]);
  }
}

class Element extends EventTarget {
  attributes = new Map();
  isConnected = true;
  setAttribute(name, value) { this.attributes.set(name, value); }
  getAttribute(name) { return this.attributes.get(name) ?? null; }
  hasAttribute(name) { return this.attributes.has(name); }
  removeAttribute(name) { this.attributes.delete(name); }
  set href(value) { this.setAttribute("href", value); }
  get href() { return this.getAttribute("href"); }
}

function entries(t, respond) {
  const calls = [], tabs = [], messages = [], saved = new Map();
  const window = Object.assign(new EventTarget(), {open() {
    const tab = Object.assign(new EventTarget(), {
      opener: window, document: {body: {}}, location: {replace(url) { tab.url = url; }},
      close() { tab.closed = true; tab.dispatchEvent(new Event("pagehide")); },
    });
    tabs.push(tab);
    return tab;
  }});
  globals(t, {window, localStorage: {setItem: (key, value) => saved.set(key, value)},
    fetch: async (path, {signal}) => {
      calls.push({path, signal});
      const body = await respond(path);
      return {ok: !body.error, status: body.error ? 404 : 200, json: async () => body};
    }});
  function link(dataset, dialog) {
    const reason = {hidden: true};
    const node = Object.assign(new Element(), {dataset, reason, closest: () => dialog, querySelector: () => reason});
    node.setAttribute("aria-label", "Open");
    node.setAttribute("aria-disabled", "true");
    return node;
  }
  const bind = (...links) => bindWorkspaceLinks({querySelectorAll: () => links}, text => messages.push(text));
  const click = node => node.onclick(new Event("click", {cancelable: true}));
  return {link, bind, click, calls, tabs, messages, saved, window};
}

test("binding and rebinding task, project and pet links never probes; only the chosen target is checked", async t => {
  const {link, bind, click, calls, tabs, saved} = entries(t, () => ({available: true}));
  const dialog = Object.assign(new EventTarget(), {open: true, close() {this.open = false;}});
  const task = link({workspaceEntry: "t 1"});
  const project = link({workspaceId: "w", workspaceProject: "p"}, dialog);
  const pet = link({workspaceId: "pet"});
  const denied = link({workspaceId: "", workspaceEntry: ""});
  denied.title = "Read-only";
  for (let i = 0; i < 3; i++) bind(task, project, pet, denied);
  assert.equal(calls.length, 0);
  assert.equal(denied.title, "Read-only");
  assert.equal(denied.href, null);
  assert.equal(denied.getAttribute("aria-disabled"), "true");
  assert.ok(!denied.onclick);
  await click(task);
  assert.equal(tabs[0].url, "/workspace-viewer?task=t+1");
  assert.equal(tabs[0].opener, null);
  tabs[0].close();
  await click(project);
  assert.equal(tabs[1].url, "/workspace-viewer?workspace=w");
  assert.equal(dialog.open, false);
  assert.equal(saved.get("aha2.projectWorkspace.p"), "w");
  assert.deepEqual(calls.map(c => c.path), [
    "/api/v1/tasks/t%201/workspace/state?availability=1",
    "/api/v1/workspaces/w/viewer/state?availability=1",
  ]);
});

test("unavailable workspaces keep their disabled label and inline reason; terminal fallback is scoped", async t => {
  const {link, bind, click, calls, tabs, messages, saved} = entries(t, path => {
    if (path.includes("/pet/")) return {error: "workspace_viewer_unavailable"};
    if (path.endsWith("/workspace-terminal")) return path.includes("/win/") ? {cwd: "root"} : {};
    return {error: "workspace_viewer_transport_unsupported"};
  });
  const pet = link({workspaceId: "pet"});
  const win = link({workspaceEntry: "win"});
  const bad = link({workspaceId: "bad", workspaceProject: "p"});
  bind(pet, win, bad);
  await click(pet);
  assert.equal(pet.href, null);
  assert.equal(pet.getAttribute("aria-disabled"), "true");
  assert.equal(pet.getAttribute("aria-label"), "Open — 无法访问该工作区。");
  assert.equal(pet.reason.hidden, false);
  assert.equal(pet.reason.textContent, messages[0]);
  assert.ok(tabs[0].closed);
  await click(win);
  assert.equal(tabs[1].url, "/workspace-viewer?task=win");
  await click(bad);
  assert.match(bad.title, /Python 3/);
  assert.ok(tabs[2].closed);
  assert.equal(saved.size, 0);
  assert.equal(calls.length, 5);
});

test("closing a pending tab cancels its probe; a detached entry cannot navigate a replacement", async t => {
  const pending = Promise.withResolvers();
  const {link, bind, click, calls, tabs, saved} = entries(t, () => pending.promise);
  const a = link({workspaceId: "a", workspaceProject: "p"});
  const b = link({workspaceId: "b", workspaceProject: "p"});
  bind(a, b);
  const first = click(a);
  await click(a);
  assert.equal(calls.length, 1);
  tabs[0].close();
  assert.ok(calls[0].signal.aborted);
  const second = click(b);
  b.isConnected = false;
  pending.resolve({available: true});
  await Promise.all([first, second]);
  assert.ok(tabs[1].closed);
  assert.ok(tabs.every(tab => !tab.url));
  assert.equal(saved.size, 0);
});

test("a blocked popup can be retried and closing the picker cancels the pending selection", async t => {
  const pending = Promise.withResolvers();
  const {window, link, bind, click, calls, tabs, saved} = entries(t, () => pending.promise);
  const dialog = Object.assign(new EventTarget(), {open: true});
  const option = link({workspaceId: "remote", workspaceProject: "p"}, dialog);
  bind(option);
  const open = window.open;
  window.open = () => null;
  await click(option);
  assert.equal(calls.length, 0);
  assert.match(option.reason.textContent, /新标签页/);
  window.open = open;
  const check = click(option);
  assert.ok(option.reason.hidden);
  dialog.open = false;
  dialog.dispatchEvent(new Event("close"));
  assert.ok(calls[0].signal.aborted);
  pending.resolve({available: true});
  await check;
  assert.ok(tabs[0].closed);
  assert.equal(tabs[0].url, undefined);
  assert.equal(saved.size, 0);
});

test("the mounted viewer polls only while visible, switches endpoints and stops on close", async t => {
  const calls = [], timers = new Map(), nodes = new Map();
  const window = Object.assign(new EventTarget(), {
    location: {href: "http://localhost/workspace-viewer?task=t"},
    setInterval(fn, ms) { timers.set(ms, fn); return ms; },
    clearInterval(id) { timers.delete(id); },
  });
  function node(selector) {
    if (selector === '[aria-pressed="true"]') return null;
    if (!nodes.has(selector)) nodes.set(selector, Object.assign(new Element(), {
      querySelector: node, contains: () => false, parentElement: {}, clientWidth: 800,
      classList: {toggle() {}, remove() {}}, style: {removeProperty() {}},
      getBoundingClientRect: () => ({width: 300}),
    }));
    return nodes.get(selector);
  }
  // Leave the terminal stylesheet pending. The file viewer's own timer,
  // abort handling and workspace selector are driven by the built module.
  const document = {hidden: false, querySelector: () => null, head: {append() {}}, createElement: () => ({})};
  const state = {name: "Fixture", version: "1", isGit: true, commits: [], baseChanges: [], uncommitted: []};
  globals(t, {window, document, history: {replaceState() {}}, ResizeObserver: class {observe() {}},
    fetch: async (path, {signal}) => {
      calls.push({path, signal});
      return {ok: true, status: 200, json: async () => path.endsWith("workspace-targets") ? {workspaces: []} : state};
    }});
  mountWorkspaceViewer(node("host"), async () => {});
  await settle();
  const tick = () => timers.get(10_000)?.();
  assert.equal(calls.length, 2);
  document.hidden = true;
  tick();
  assert.equal(calls.length, 2);
  document.hidden = false;
  tick();
  assert.match(calls.at(-1).path, /tasks\/t\/workspace\/state\?summary=1$/);
  const old = calls.at(-1);
  const header = node(".wv-header");
  header.value = "second";
  header.setAttribute("data-wv-workspace", "");
  header.dispatchEvent(new Event("change"));
  assert.ok(old.signal.aborted);
  await settle();
  tick();
  assert.match(calls.at(-1).path, /workspace-target\/second\/state\?summary=1$/);
  window.dispatchEvent(new Event("pagehide"));
  assert.ok(calls.at(-1).signal.aborted);
  const before = calls.length;
  tick();
  await settle();
  assert.equal(timers.size, 0);
  assert.equal(calls.length, before);
});
