import assert from "node:assert/strict";
import test from "node:test";
import {bindHardwarePanel, stopHardwarePanel} from "../build/hardware_panel.js";

const settle = () => new Promise(resolve => setImmediate(resolve));
const status = {connected: true, read_only: false, status: "running"};

function mount(t, touch = false) {
  let id = 0, terminal, clones = 0;
  const timers = new Map(), frames = new Map(), sockets = [], reads = [];
  const element = () => ({
    classList: {add() {}, remove() {}, toggle() {}},
    querySelector() { return null; }, querySelectorAll() { return []; },
    getBoundingClientRect() { return {width: 640, height: 420}; },
    getAttribute() { return null; }, setAttribute() {}, appendChild() {},
    addEventListener() {}, removeEventListener() {}, replaceChildren() {},
  });
  const root = element(), container = element(), label = element(), error = element();
  const elements = {"#hardware-tool": root, "#hardware-xterm": container, "#hardware-status": label, "#hardware-inline-error": error};
  container.querySelector = selector => selector === ".xterm-rows"
    ? {children: [{textContent: "row", cloneNode() { clones++; }}]} : null;
  class Terminal {
    options = {};
    cols = 80;
    rows = 28;
    writes = [];
    constructor() { terminal = this; }
    open() {}
    resize() {}
    dispose() {}
    write(bytes, done) { this.writes.push(bytes); done?.(); }
    onRender(fn) { this.render = fn; return {dispose() {}}; }
    onData(fn) { this.type = fn; return {dispose() {}}; }
    onBinary() { return {dispose() {}}; }
  }
  class Socket extends EventTarget {
    static OPEN = 1;
    readyState = 1;
    sent = [];
    constructor(url) { super(); this.url = new URL(url); sockets.push(this); }
    send(data) { this.sent.push(data); }
    receive(data) { this.dispatchEvent(new MessageEvent("message", {data})); }
    ready(cursor = false) { this.receive(JSON.stringify({type: "ready", status, cursor})); }
    close() { this.readyState = 3; this.dispatchEvent(new Event("close")); }
  }
  const clearTimer = key => timers.delete(key);
  const globals = {
    window: {Terminal, addEventListener() {}, removeEventListener() {},
      matchMedia: query => ({matches: touch && query.includes("coarse")}),
      setTimeout(fn, ms) { timers.set(++id, {fn, ms}); return id; }, clearTimeout: clearTimer},
    clearTimeout: clearTimer,
    requestAnimationFrame(fn) { frames.set(++id, fn); return id; },
    cancelAnimationFrame(key) { frames.delete(key); },
    location: {protocol: "http:", host: "localhost"},
    document: {querySelector: selector => elements[selector] || null, querySelectorAll: () => [], createElement: element},
    WebSocket: Socket,
    async fetch(path) {
      reads.push(path);
      return Response.json({status, stream: {items: [], latest_sequence: 0}});
    },
  };
  const saved = new Map(Object.keys(globals).map(key => [key, Object.getOwnPropertyDescriptor(globalThis, key)]));
  Object.assign(globalThis, globals);
  t.after(() => {
    stopHardwarePanel();
    for (const [key, descriptor] of saved) {
      if (descriptor) Object.defineProperty(globalThis, key, descriptor);
      else delete globalThis[key];
    }
  });
  bindHardwarePanel({task: {id: t.name}, hardware: [{id: "board", mode: "serial", serial: {device: "COM4"}, network: {}}]}, () => {});
  return {
    sockets, reads, label, error, frames, get terminal() { return terminal; }, get clones() { return clones; },
    waiting: ms => [...timers.values()].some(timer => timer.ms === ms),
    run(ms) {
      const entry = [...timers].find(([, timer]) => timer.ms === ms);
      assert.ok(entry, "no timer for " + ms);
      timers.delete(entry[0]);
      entry[1].fn();
    },
  };
}

test("ready sends keys and writes ArrayBuffer synchronously, preserving order around Blob", async t => {
  const ui = mount(t);
  await settle();
  const [ws] = ui.sockets;
  ws.ready();
  ui.terminal.type("A");
  assert.deepEqual(ws.sent.at(-1), Uint8Array.of(65));
  assert.equal(ui.waiting(16), false);
  ws.receive(Uint8Array.of(1).buffer);
  assert.deepEqual(ui.terminal.writes.at(-1), Uint8Array.of(1));
  ws.receive(new Blob([Uint8Array.of(2)]));
  ws.receive(Uint8Array.of(3).buffer);
  await settle();
  assert.deepEqual(ui.terminal.writes.slice(-2), [Uint8Array.of(2), Uint8Array.of(3)]);
  ws.receive(Uint8Array.of(4).buffer);
  assert.deepEqual(ui.terminal.writes.at(-1), Uint8Array.of(4));
});

test("ready cancels polling, close resumes at the delivered cursor and reconnect deduplicates", async t => {
  const ui = mount(t);
  await settle();
  const [ws] = ui.sockets;
  assert.ok(ui.waiting(600) && ui.waiting(8000));
  ws.ready(true);
  assert.equal(ui.label.textContent, "实时连接");
  assert.equal(ui.waiting(600), false);
  assert.equal(ui.reads.length, 1);
  ws.receive(JSON.stringify({type: "status", status: {...status, record_error: "disk full"}}));
  assert.equal(ui.error.textContent, "disk full");
  const frame = Uint8Array.of(0,0,0,0,0,0,0,42,65).buffer;
  ws.receive(frame);
  assert.deepEqual(ui.terminal.writes.at(-1), Uint8Array.of(65));
  ws.close();
  await settle();
  assert.equal(ui.label.textContent, "轮询降级");
  assert.match(ui.reads.at(-1), /after=42/);
  ui.run(600);
  await settle();
  assert.equal(ui.reads.length, 3);
  for (const delay of [1000, 2000, 5000]) {
    ui.run(delay);
    const socket = ui.sockets.at(-1);
    assert.equal(socket.url.searchParams.get("after"), "42");
    if (delay < 5000) socket.close();
    else socket.ready(true);
  }
  const count = ui.terminal.writes.length;
  ui.sockets.at(-1).receive(frame);
  assert.equal(ui.terminal.writes.length, count);
  assert.equal(ui.label.textContent, "实时连接");
  assert.equal(ui.waiting(600), false);
});

test("touch output clones rows once per frame, dispose cancels pending rendering", async t => {
  const ui = mount(t, true);
  await settle();
  for (let i = 0; i < 50; i++) ui.terminal.render();
  assert.equal(ui.frames.size, 1);
  assert.equal(ui.clones, 0);
  const draw = [...ui.frames.values()][0];
  ui.frames.clear();
  draw();
  assert.equal(ui.clones, 1);
  ui.terminal.render();
  assert.equal(ui.frames.size, 1);
  stopHardwarePanel();
  assert.equal(ui.frames.size, 0);
});

test("a poll finishing after ready cannot overwrite status or replay output", async t => {
  const ui = mount(t);
  await settle();
  let finish;
  globalThis.fetch = () => new Promise(resolve => { finish = resolve; });
  ui.run(600);
  const [ws] = ui.sockets;
  ws.ready();
  const count = ui.terminal.writes.length;
  finish(Response.json({
    status: {...status, connected: false},
    stream: {items: [{direction: "rx", data: "stale"}], latest_sequence: 42},
  }));
  await settle();
  assert.equal(ui.label.textContent, "实时连接");
  assert.equal(ui.terminal.writes.length, count);
  assert.equal(ui.waiting(600), false);
});

test("disabling a terminal cancels backoff and a new connection starts immediately", async t => {
  const ui = mount(t);
  await settle();
  ui.sockets[0].close();
  ui.run(1000);
  ui.sockets[1].close();
  assert.ok(ui.waiting(2000));
  let connected = false;
  globalThis.fetch = async () => Response.json({
    status: {...status, connected},
    stream: {items: [], latest_sequence: 0},
  });
  ui.run(600);
  await settle();
  assert.equal(ui.waiting(2000), false);
  connected = true;
  ui.run(600);
  await settle();
  assert.equal(ui.sockets.length, 3);
  ui.sockets[2].close();
  assert.ok(ui.waiting(1000));
});
