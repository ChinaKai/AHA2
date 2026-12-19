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
  assert.match(hardwareHTML, /class="hardware-console-toolbar">[\s\S]*id="hardware-title-group-trigger"[^>]*><span>主控板<\/span>/);
  assert.match(hardwareHTML, /data-hardware-title-group="hw-2"/);

  const contextHTML = taskTools.renderTaskToolPanel("context", detail, "worker-a", '<div class="ctx-view">ctx</div>', "split");
  assert.match(contextHTML, /id="task-tool-panel-body">\s*<div class="task-tool-context-scope"><small class="task-tool-panel-scope" title="Agent · worker-a">Agent · worker-a<\/small><\/div>/);
});

test("inline pin renders only inside the active tab pill with distinct accessible states and stops click propagation", () => {
  const idle = taskTools.renderTaskToolButtons("", {pinned: false});
  assert.doesNotMatch(idle, /id="pin-task-tool"|data-task-tool-pin|task-tool-pill/);

  const activeUnpinned = taskTools.renderTaskToolButtons("browser", {browserActive: true, pinned: false});
  assert.equal((activeUnpinned.match(/id="pin-task-tool"/g) || []).length, 1);
  assert.match(activeUnpinned, /<span class="task-tool-pill active connected" data-task-tool-pill="browser"><button type="button" data-task-tool="browser"[^>]*aria-expanded="true" aria-pressed="true"[^>]*>[\s\S]*?<\/button><button type="button" id="pin-task-tool" data-task-tool-pin="browser" class="icon-button task-tool-pin task-tool-inline-pin" title="固定面板" aria-label="固定面板" aria-pressed="false">/);
  // Inactive tabs stay plain buttons without a pin icon.
  assert.match(activeUnpinned, /<button type="button" data-task-tool="memory"[^>]*aria-expanded="false" aria-pressed="false"/);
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
  assert.match(mainSource, /if \(!state\.taskTool \|\| state\.taskToolPinned === state\.taskTool\) return;/);
  assert.doesNotMatch(mainSource, /#close-task-tool|#toggle-task-tool-mode|task-tool-fullscreen/);
  assert.match(cssSource, /\.task-tool-panel\s*\{[^}]*grid-template-rows:\s*minmax\(0,1fr\)/);
  assert.match(cssSource, /\.task-tool-actions \.task-tool-inline-pin\.active \.icon\s*\{[^}]*transform:\s*rotate\(-45deg\)/);
  assert.match(cssSource, /\.desktop-observation\.is-stage-fullscreen,\s*\.desktop-browser-frame-stage\.is-stage-fullscreen\s*\{[^}]*position:\s*fixed !important;[^}]*inset:\s*0 !important;/);
});
