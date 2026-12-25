import assert from "node:assert/strict";
import {createServer} from "node:http";
import {readFile} from "node:fs/promises";
import {extname, resolve} from "node:path";
import {pathToFileURL} from "node:url";

const root = resolve(import.meta.dirname, "../..");
const assets = resolve(root, "web/dist");
const {chromium} = await import(pathToFileURL(process.env.AHA_PLAYWRIGHT_MODULE ||
  resolve(root, ".tools/web-validation/node_modules/playwright/index.mjs")));
const csp = (await readFile(resolve(root, "internal/httpapi/server.go"), "utf8")).match(/Set\("Content-Security-Policy", "([^"]+)"\)/)[1];
const mime = {".html": "text/html", ".js": "text/javascript", ".css": "text/css", ".png": "image/png"};
const server = createServer(async (request, response) => {
  const path = new URL(request.url, "http://localhost").pathname;
  const file = resolve(assets, path === "/" ? "index.html" : "." + path);
  try {
    assert.ok(file.startsWith(assets + "/"));
    response.setHeader("Content-Security-Policy", csp);
    response.setHeader("Content-Type", mime[extname(file)] || "application/octet-stream");
    response.end(await readFile(file));
  } catch {
    response.writeHead(404).end();
  }
});
await new Promise(done => server.listen(0, "127.0.0.1", done));
const origin = "http://127.0.0.1:" + server.address().port;

const at = "2026-12-02T13:00:00Z";
const task = {id: "fixture", code: "task-039", title: "Panel fixture with a long task title for narrow screens", status: "waiting_user",
  project_id: "project_pet", workspace_id: "workspace", collaboration_mode: "single",
  max_agents: 3, created_at: at, updated_at: at};
const agent = {agent_id: "main", role: "main", status: "idle", runtime_config_valid: true, backend: "agy",
  model_source: "agy_native", wire_model: "default", filesystem: "workspace-write", approval: "never"};
const turn = {id: "turn-1", round_id: "round-1", agent_id: "main", status: "succeeded",
  generation: 1, attempt: 1, sequence: 1, started_at: at, finished_at: at};
const board = {id: "uart", resource_id: "uart", mode: "serial", description: "T32P-5166", access: "read_write",
  serial: {device: "/dev/ttyUSB0"}, network: {}};
const sequence = {task_id: task.id, turn_id: turn.id, created_at: at};
const longLink = "[media-link.mk](file:///srv/" + "segment/".repeat(35) + "artifact.mk)";
const wideText = "A long paragraph that wraps across the conversation. ".repeat(12);
const answer = "先看" + longLink + "这里。正文**加粗**之后查看 `__init__.py`。\n\n" + wideText + "\n\n" + "长消息用于验证折叠和滚动。\n\n".repeat(390);
const conversation = [
  {...sequence, id: "question", sequence: 1, category: "chat", kind: "user_message", summary: wideText},
  {...sequence, id: "receipt", sequence: 2, agent_id: "aha", category: "update", kind: "agent_channel_route", summary: "回复",
    payload: {status_card: true, message_status: "replied", delivery_state: "provider_accepted",
      reply_message: answer, channel: {display_name: "设备联调群"}}},
  {...sequence, id: "answer", sequence: 3, agent_id: "main", category: "chat", kind: "agent_message", summary: answer},
  {...sequence, id: "duration", sequence: 4, agent_id: "main", category: "update", kind: "turn_duration", summary: "",
    payload: {turn_sequence: 1, elapsed_ms: 23400, active_duration_ms: 21000, finalize_duration_ms: 2000}},
];
const group = {conversation_id: "group", endpoint_kind: "group_digital_human",
  display_name: "设备联调群", instance_name: "飞书", target_task_id: task.id};
const channel = {destinations: [group, {...group, conversation_id: "other", display_name: "其他群", target_task_id: ""}],
  route: {id: "route", conversation_id: "group", instance_id: "channel"}, contacts: [],
  members: Array.from({length: 24}, (_, i) => ({identity_link_id: "member-" + i, display_name: "成员 " + i, source: "provider"}))};
const sessionID = "81fcc43f-a615-4b2e-874e-59bab65d6000";

function apiFixture(language) {
  const detail = {task, agents: [agent], turns: [turn],
    latest_round: {id: "round-1", sequence: 1, status: "completed", elapsed_ms: 23400},
    hardware: [board], hardware_resources: [board],
    memory: {current_goal: "测试目标", status: "测试进展", goal_history: [{
      change_type: "set", created_at: at, reason: "确认回归范围", goal_after: "回归详情页",
    }]}};
  const workspace = {id: "workspace", project_id: task.project_id, name: "Fixture workspace", root_path: "/fixture",
    transport: "native", health: "ready", capabilities: {agy: {status: "ready"}}};
  return async route => {
    const path = new URL(route.request().url()).pathname;
    const pathInTask = path.slice(("/api/v1/tasks/" + task.id).length);
    let json = {};
    switch (path) {
      case "/api/v1/auth/status":
        json = {authenticated: true, csrf_token: "fixture", owner: {username: "owner"}};
        break;
      case "/api/v1/settings/general":
        json = {general: {language}};
        break;
      case "/api/v1/assistant":
        json = {assistant: {character: "none", enabled: false}, messages: []};
        break;
      case "/api/v1/projects":
        json = {projects: []};
        break;
      case "/api/v1/workspaces":
        json = {workspaces: [workspace]};
        break;
      case "/api/v1/tasks":
        json = {tasks: [task]};
        break;
      default:
        if (!path.startsWith("/api/v1/tasks/" + task.id)) break;
        if (pathInTask === "") json = detail;
        if (pathInTask.includes("/conversation")) {
          const params = new URL(route.request().url()).searchParams;
          json = {conversation: {items: params.has("after") ? [] : conversation, latest_sequence: conversation.length}};
        }
        if (pathInTask.includes("/context")) json = {context: {agent_id: "main", prompt: "Fixture prompt",
          metrics: {session_id: sessionID, session_active: true, total_tokens: 2000, cached_input_tokens: 1200}}};
        if (pathInTask === "/attachments") {
          json = {attachment: {id: "file", task_id: task.id, name: "note.txt", media_type: "text/plain", size: 4}};
        }
        if (pathInTask === "/channel-routes") json = channel;
        if (pathInTask === "/mail") json = {accounts: [], messages: [], templates: []};
        if (pathInTask === "/desktop") json = {status: {supported: true, foreground_supported: true,
          shared_control_supported: true, targets_supported: true, session: null}};
        if (pathInTask === "/desktop/targets") json = {targets: {windows: [], desktops: [],
          monitors: [{name: String.raw`\\.\DISPLAY1 - Generic PnP Monitor`, id: "display-1", primary: true, width: 2240, height: 1400}]}};
        if (pathInTask.endsWith("/terminal")) json = {status: {connected: true, read_only: false,
          status: "connected", endpoint: "/dev/ttyUSB0"}, stream: {items: [], latest_sequence: 0}};
    }
    await route.fulfill({json});
  };
}

async function openFixture(browser, viewport, language = "zh-CN") {
  const page = await browser.newPage({viewport, locale: language, permissions: ["clipboard-read", "clipboard-write"]});
  const errors = [];
  page.on("pageerror", error => errors.push(error.message));
  page.setDefaultTimeout(8000);
  await page.route("**/api/v1/**", apiFixture(language));
  await page.addInitScript(initialTask => {
    window.EventSource = class extends EventTarget {
      constructor() {
        super();
        queueMicrotask(() => this.dispatchEvent(new Event("open")));
        this.timer = setInterval(() => this.dispatchEvent(new Event("heartbeat")), 2000);
      }
      close() { clearInterval(this.timer); }
    };
    sessionStorage.setItem("aha2.navigation", JSON.stringify({view: "tasks", taskID: initialTask.id, task: initialTask, agentID: "main"}));
  }, task);
  await page.goto(origin);
  await page.locator("#message-form textarea:enabled").waitFor();
  await page.locator('[data-message-id="answer"]').waitFor();
  return {page, errors};
}

async function fitsWidth(locator) {
  const {scroll, client} = await locator.evaluate(node => ({scroll: node.scrollWidth, client: node.clientWidth}));
  assert.ok(scroll <= client + 1, `${locator} has horizontal overflow (${scroll} > ${client})`);
}

async function fitsInside(locator, container) {
  const child = await locator.boundingBox();
  const parent = await container.boundingBox();
  assert.ok(child && parent && child.x >= parent.x - 1 && child.y >= parent.y - 1
    && child.x + child.width <= parent.x + parent.width + 1 && child.y + child.height <= parent.y + parent.height + 1,
  `${locator} is clipped: ${JSON.stringify({child, parent})}`);
}

async function checkDesktopLayout(page, {split = false, collapsed = false} = {}) {
  // A wheel gesture cancels the initial bottom pin. Setting scrollTop alone
  // lets a pending pin evict the first rows between waiting and measuring.
  const messages = page.locator(".messages");
  await messages.hover();
  const scrollHeight = await messages.evaluate(node => node.scrollHeight);
  await page.mouse.wheel(0, -scrollHeight);
  const snapshot = await page.waitForFunction(({split, collapsed}) => {
    const list = document.querySelector(".messages");
    const question = list?.querySelector('[data-message-id="question"]');
    if (!question) return false;
    // Replacing the top spacer can adjust scrollTop to preserve the anchor.
    const viewport = list.getBoundingClientRect();
    const first = question.getBoundingClientRect();
    if (first.top < viewport.top || first.bottom > viewport.bottom) return false;
    // Read the current virtual rows and measure them in the same frame.
    const rows = ['[data-message-id="question"] .message-bubble', '[data-message-id="receipt"]'];
    if (!split) rows.push('[data-message-id="answer"] .message-bubble');
    const nodes = rows.map(selector => list.querySelector(selector));
    if (!nodes.every(node => node?.checkVisibility({visibilityProperty: true})
      && node.offsetWidth > 0 && node.offsetHeight > 0)) return false;
    const rect = selector => document.querySelector(selector).getBoundingClientRect();
    const workspace = rect(".workspace"), head = rect(".task-head"), grid = rect(".task-grid");
    const column = rect(".conversation"), messages = rect(".messages"), form = rect("#message-form");
    const gaps = [head.top - workspace.top, head.left - rect(".task-band").right,
      head.right - workspace.right, grid.top - head.bottom, grid.bottom - workspace.bottom,
      column.left - grid.left, column.right - (split ? rect(".task-tool-panel.open").left : grid.right),
      messages.left - column.left, messages.right - column.right, form.left - column.left, form.right - column.right];
    if (!collapsed) {
      const band = rect(".task-band-head");
      gaps.push(head.bottom - band.bottom, head.height - band.height);
    }
    const send = rect("#message-send"), input = rect("#message-form textarea");
    const left = rect(".composer-target-wrap").left, right = send.right;
    const inputGaps = [input.left - rect("#message-attachment-pick").right, send.left - input.right];
    gaps.push(rect(".conversation-filter-trigger").right - right);
    const scrollbar = list.offsetWidth - list.clientWidth;
    const rowGaps = nodes.map((node, index) => {
      const row = node.getBoundingClientRect();
      return {selector: rows[index], left: row.left - left, right: right - scrollbar - row.right};
    });
    return {gaps, rowGaps, inputGaps, height: head.height, insets: [left - column.left, column.right - right]};
  }, {split, collapsed});
  const layout = await snapshot.jsonValue();
  await snapshot.dispose();
  assert.equal(layout.height, 60);
  assert.ok(layout.gaps.every(gap => Math.abs(gap) <= 1), JSON.stringify(layout));
  for (const row of layout.rowGaps) {
    assert.ok(Math.abs(row.left) <= 1 && Math.abs(row.right) <= 1, JSON.stringify(row));
  }
  assert.ok(layout.inputGaps.every(gap => gap >= 0 && gap <= 12), JSON.stringify(layout));
  assert.ok(layout.insets.every(inset => inset >= 12 && inset <= 20), JSON.stringify(layout));
  for (const selector of ["html", ".task-grid", ".conversation", ".messages", "#message-form"]) {
    await fitsWidth(page.locator(selector));
  }
  if (!collapsed) await fitsWidth(page.locator(".task-band-head small"));
}

async function testHeader(page, viewport) {
  const head = page.locator(".task-head");
  const tools = head.locator(".task-tool-actions");
  assert.equal(await page.locator(".task-action-menu, #task-title-dialog").count(), 0);
  assert.equal(await tools.locator(".task-tool-button").count(), 7);
  assert.equal(await tools.locator('[data-task-tool="hardware"] svg').innerHTML(),
    await page.locator('.bottom-nav [data-view="resources"] svg').innerHTML());

  if (viewport.width > 1100) {
    await checkDesktopLayout(page);
    await page.locator(".task-band-head [data-task-band-toggle]").click();
    await page.locator(".task-band.collapsed").waitFor();
    await checkDesktopLayout(page, {collapsed: true});
    await page.locator(".task-band-rail[data-task-band-toggle]").click();
    await page.locator(".task-band:not(.collapsed)").waitFor();
  }
  if (viewport.width > 440) return;
  await fitsWidth(page.locator("body"));
  await fitsWidth(page.locator(".messages"));
  await fitsWidth(page.locator("#message-form"));
  await fitsWidth(head);
  await fitsWidth(tools);
  const {height, bottom} = await head.evaluate(node => node.getBoundingClientRect().toJSON());
  assert.ok(height <= 60, `Task header is ${height}px tall`);
  const back = await head.locator("#back-tasks").boundingBox();
  const title = await head.locator(".task-title-block").boundingBox();
  const toolbar = await tools.boundingBox();
  const middle = box => box.y + box.height / 2;
  assert.ok(title.x >= back.x + back.width && toolbar.x >= title.x + title.width);
  assert.ok(Math.abs(middle(back) - middle(title)) <= 1 && Math.abs(middle(title) - middle(toolbar)) <= 1,
    "Back, title and tools share one row");
  const titleText = await head.locator(".task-title-text").evaluate(node => ({
    width: node.clientWidth, fullWidth: node.scrollWidth, ellipsis: getComputedStyle(node).textOverflow,
  }));
  assert.ok(titleText.width > 0 && titleText.fullWidth > titleText.width);
  assert.equal(titleText.ellipsis, "ellipsis");

  const grid = await page.locator(".task-screen .task-grid").boundingBox();
  const screen = await page.locator(".task-screen").boundingBox();
  assert.ok(Math.abs(grid.y - bottom) <= 1, "Conversation starts directly below the header");
  assert.ok(Math.abs(grid.y + grid.height - (screen.y + screen.height)) <= 1, "Conversation fills the remaining height");
}

async function checkComposerEdges(page, overlay) {
  await overlay.waitFor();
  const box = await overlay.boundingBox();
  // On phones, focusing the textarea hides the target selector.
  const target = await page.locator(".composer-target-wrap").boundingBox()
    || await page.locator("#message-form textarea").boundingBox();
  const send = await page.locator("#message-send").boundingBox();
  assert.ok(Math.abs(box.x - target.x) <= 1 && Math.abs(box.x + box.width - send.x - send.width) <= 1,
    `${overlay} does not align with composer controls`);
}

async function testConversation(page, viewport) {
  const input = page.locator("#message-form textarea");
  const filter = page.locator(".conversation-filter-popover");
  const slash = page.locator("#slash-command-menu");
  async function textareaSize() {
    return input.evaluate(node => ({height: node.offsetHeight, overflow: getComputedStyle(node).overflowY}));
  }
  const initial = await textareaSize();
  await filter.locator("summary").click();
  assert.equal(await filter.getAttribute("open"), "");
  await input.focus();
  await input.pressSequentially("/");
  await checkComposerEdges(page, slash);
  assert.equal(await filter.getAttribute("open"), null);
  assert.deepEqual(await textareaSize(), {height: initial.height, overflow: "hidden"});
  await input.press("Escape");
  assert.equal(await slash.isVisible(), false);
  await input.fill("/c");
  await slash.waitFor();
  await filter.locator("summary").click();
  assert.equal(await slash.isVisible(), false);
  assert.equal(await filter.getAttribute("open"), "");
  await page.keyboard.press("Escape");
  assert.equal(await filter.getAttribute("open"), null);
  await filter.locator("summary").click();
  await page.locator(".task-title-text").click();
  assert.equal(await filter.getAttribute("open"), null);
  await input.fill("/r");
  await slash.waitFor();
  await page.locator(".conversation-toolbar").click({position: {x: 8, y: 8}});
  assert.equal(await slash.isVisible(), false);
  await input.fill("a\n".repeat(30));
  assert.deepEqual(await textareaSize(), {height: 130, overflow: "auto"});
  await input.fill("");
  await input.blur();

  await page.locator("#message-attachment-input").setInputFiles({
    name: "note.txt", mimeType: "text/plain", buffer: Buffer.from("test"),
  });
  const tray = page.locator(".composer-attachment-tray");
  await checkComposerEdges(page, tray);
  await tray.locator("[data-remove-attachment]").click();
  await tray.waitFor({state: "detached"});

  const message = page.locator('[data-message-id="answer"]');
  // The latest main reply starts expanded. Collapse it to check its preview.
  await message.locator("header [data-collapse-message]").click();
  const preview = await message.locator(".message-preview").innerText();
  assert.match(preview, /先看media-link\.mk这里。正文加粗之后查看 __init__\.py/);
  assert.doesNotMatch(preview, /file:\/\/|\[media-link|\*\*/);
  await message.locator("[data-toggle-message]").click();
  const top = message.locator("header [data-collapse-message]");
  await top.waitFor();
  await top.click();
  assert.equal(await message.locator(".message-full-text").isVisible(), false);

  const receipt = page.locator('[data-message-id="receipt"]');
  assert.match(await receipt.innerText(), /设备联调群/);
  assert.match(await receipt.innerText(), /飞书已接受/);
  assert.doesNotMatch(await receipt.innerText(), /长消息用于验证/);
  await receipt.locator("summary").click();
  const reply = receipt.locator(".aha-route-message");
  await reply.waitFor();
  assert.equal(await reply.evaluate(node => node.scrollHeight === node.clientHeight), true);
  await receipt.locator("summary").click();

  const duration = page.locator('[data-message-id="duration"]');
  await duration.scrollIntoViewIfNeeded();
  assert.match(await duration.innerText(), /Turn 1 耗时/);
  assert.ok(await duration.evaluate(node => node.offsetHeight < 40));
  assert.equal(await duration.locator(".duration").isVisible(), false);
  await duration.locator("summary").click();
  assert.equal(await duration.locator(".duration > span").count(), 6);
  await duration.locator("summary").click();

  if (viewport.width === 1440) {
    const owner = page.locator(".sidebar .owner-block");
    const sidebar = page.locator(".sidebar").first();
    const bounds = await sidebar.boundingBox();
    const block = await owner.boundingBox();
    assert.ok(bounds.y + bounds.height - block.y - block.height < 23);
    const rail = page.locator('[data-task-band-open="' + task.id + '"]');
    assert.match(await rail.innerText(), /宠物/);
    assert.doesNotMatch(await rail.innerText(), /project_pet/);
    if (viewport.height === 720) {
      await page.locator("#back-tasks").click();
      await page.locator(".app-shell:not(.task-shell)").waitFor();
      assert.equal(await page.locator(".sidebar-memo").isVisible(), false);
      await page.locator('[data-task="fixture"] .task-card-main').click();
      await page.locator("#message-form textarea:enabled").waitFor();
    }
  }
}

const panelTools = ["hardware", "mail", "channel", "browser", "context", "memory"];

async function assertPanelShell(page, panel, tool, viewport, label) {
  assert.equal(await panel.locator(".task-tool-panel-head").count(), 0, `${label} must not render redundant shell header`);
  assert.equal(await panel.locator("#close-task-tool").count(), 0, `${label} must not render shell close button`);
  assert.equal(await panel.locator("#toggle-task-tool-mode").count(), 0, `${label} must not render panel fullscreen button`);
  const pin = page.locator(`#pin-task-tool[data-task-tool-pin="${tool}"]`);
  assert.equal(await pin.count(), 1, `${label} active tab renders inline pin button`);
  if (viewport.width > 900) {
    await pin.waitFor({state: "visible"});
    assert.equal(await pin.getAttribute("aria-pressed"), "false", `${label} inline pin starts unpinned`);
  } else {
    assert.equal(await pin.isVisible(), false, `${label} inline pin hides on narrow icon toolbar to avoid overflow`);
  }
  if (tool === "context") {
    assert.equal(await panel.locator(".task-tool-panel-scope").innerText(), "Agent · main", label);
  } else {
    assert.equal(await panel.locator(".task-tool-panel-scope").count(), 0, label);
  }
  if (tool === "hardware") {
    assert.equal(await panel.locator(".hardware-title-group-trigger").count(), 1, `${label} hardware switcher lives inside body`);
  }
}

async function testPanels(page, viewport) {
  const panel = page.locator(".task-tool-panel.open");
  const body = page.locator("#task-tool-panel-body");
  for (const tool of panelTools) {
    const tab = page.locator(`[data-task-tool="${tool}"]`);
    await tab.click();
    await panel.waitFor();
    await assertPanelShell(page, panel, tool, viewport, `${viewport.width}x${viewport.height} ${tool}`);
    await fitsWidth(panel);
    if (viewport.width <= 760) {
      const panelRect = await panel.boundingBox();
      assert.ok(panelRect && Math.abs(panelRect.x) <= 1 && Math.abs(panelRect.width - viewport.width) <= 1,
        `${viewport.width}x${viewport.height} ${tool} panel must be edge-to-edge full width, got ${JSON.stringify(panelRect)}`);
    }
    if (tool === "hardware") {
      const hardware = page.locator("#hardware-tool");
      const config = hardware.locator(".hardware-config");
      const console = hardware.locator(".hardware-console");
      const command = hardware.locator("#hardware-send-form textarea");
      await command.waitFor();
      await page.waitForFunction(() => !document.querySelector("#hardware-send-form textarea")?.disabled);
      const startHeight = await command.evaluate(node => node.offsetHeight);
      await command.fill("/");
      assert.deepEqual(await command.evaluate(node => [node.offsetHeight, getComputedStyle(node).overflowY]), [startHeight, "hidden"]);
      await command.fill("");
      await fitsInside(command, body);
      await fitsInside(hardware.locator('#hardware-send-form button[type="submit"]'), body);
      await fitsInside(hardware.locator("#hardware-disconnect"), body);
      await hardware.locator("#hardware-config-toggle").click();
      await page.locator("#hardware-tool:not(.config-collapsed) .hardware-config[open]").waitFor();
      await fitsWidth(config);
      assert.equal(await config.getByText(board.description, {exact: true}).filter({visible: true}).count(), 1);
      assert.equal(await config.getByRole("switch", {name: /T32P/}).getAttribute("aria-checked"), "true");
      assert.equal(await config.getByRole("switch", {name: /T32P/}).innerText(), "已启用");
      assert.equal(await config.locator(".hardware-group-row, #hardware-group-select, #hardware-config-collapse, #hardware-manage-resources").count(), 0);
      await fitsInside(config.locator(".hardware-resource-picker-head"), body);
      assert.equal(await console.isVisible(), false);
      await config.locator("summary").click();
      await page.locator("#hardware-tool.config-collapsed").waitFor();
    } else if (tool === "mail") {
      const mail = panel.locator(".task-mail-panel");
      const empty = mail.locator(".task-mail-empty");
      await empty.waitFor();
      assert.ok(await mail.evaluate(node => parseFloat(getComputedStyle(node).paddingLeft) > 0));
      assert.match(await empty.innerText(), /系统尚未配置邮箱账号。/);
      assert.match(await mail.innerText(), /每封邮件都需审批/);
      assert.doesNotMatch(await mail.innerText(), /一期固定/);
    } else if (tool === "channel") {
      const form = panel.locator("#task-channel-route-form");
      await form.waitFor();
      const submit = form.locator('button[type="submit"]');
      // The bound group is listed above the form and is not offered again.
      assert.deepEqual(await form.locator("select option:enabled").evaluateAll(nodes => nodes.map(node => node.value)), ["other"]);
      assert.equal(await submit.isDisabled(), true);
      await form.locator("select").selectOption("other");
      assert.equal(await submit.isEnabled(), true);
      assert.equal(await panel.locator(".task-channel-route-item").count(), 1);
      assert.equal(await panel.locator('[data-task-channel-unbind="route"]').innerText(), "解绑");
      assert.equal(await panel.locator(".task-channel-members-section header #refresh-task-channel-members").count(), 1);
      assert.equal(await form.evaluate(node => getComputedStyle(node).position), "static");
      await body.evaluate(node => { node.scrollTop = node.querySelector(".task-channel-group-head").offsetTop; });
      const top = await panel.locator(".task-channel-group-head").boundingBox();
      const formBox = await form.boundingBox();
      assert.ok(top.y >= formBox.y + formBox.height - 1);
      await body.evaluate(node => { node.scrollTop = 0; });
    } else if (tool === "browser") {
      await panel.locator("#desktop-tool").waitFor();
      assert.equal(await panel.locator("#desktop-picture-controls").isVisible(), false);
      assert.equal(await panel.locator("#desktop-fullscreen").getAttribute("aria-label"), "画面全屏");
      assert.ok(await panel.locator("#desktop-window").isVisible());
      assert.ok(await panel.locator("#desktop-monitor").isVisible());
      await page.waitForFunction(() => document.querySelector('#desktop-monitor option')?.textContent.includes("显示器 1"));
      assert.equal(await panel.locator("#desktop-monitor option").innerText(), "显示器 1 (主) · 2240 × 1400");
      await page.keyboard.press("Escape");
    } else if (tool === "context") {
      if (viewport.width > 1100) await checkDesktopLayout(page, {split: true});
      const context = panel.locator(".ctx-view");
      await context.waitFor();
      assert.equal(await context.locator(".ctx-section-head small").innerText(), "会话内多轮累计，非单轮窗口占用");
      const id = context.locator(".session-id");
      assert.equal(await id.getAttribute("title"), sessionID);
      assert.equal(await id.evaluate(node => getComputedStyle(node).whiteSpace), "nowrap");
      assert.match(await context.innerText(), /累计缓存[\s\S]*会话文件不可用/);
      assert.doesNotMatch(await context.innerText(), /Session|Cache|history \+/);
      await page.waitForFunction(() => {
        const subtitles = [...document.querySelectorAll(".ctx-token-grid > div > span")];
        return subtitles.length === 4 && subtitles.every(node => {
          const style = getComputedStyle(node);
          return style.whiteSpace === "normal" && node.scrollWidth <= node.clientWidth + 1;
        });
      });
      await context.getByRole("button", {name: "复制会话 ID"}).click();
      assert.equal(await page.evaluate(() => navigator.clipboard.readText()), sessionID);
      assert.equal(await panel.locator('[data-session-action="compact"]').innerText(), "压缩上下文");
      assert.equal(await panel.locator('[data-session-action="reset"]').innerText(), "重置会话");
    } else {
      const history = panel.locator(".memory-goal-timeline");
      await history.locator("summary").click();
      assert.match(await history.innerText(), /确认回归范围/);
      await page.waitForFunction(() => {
        const memory = document.querySelector(".task-memory-tool");
        return memory && parseFloat(getComputedStyle(memory).paddingBottom) >= 24;
      });
      await history.locator("summary").click();
    }
    await fitsWidth(body);
    if (viewport.width === 1440) {
      const input = await page.locator("#message-form textarea").boundingBox();
      assert.ok(input.width > 250, `composer width with ${tool} drawer: ${input.width}`);
    }
    await tab.click();
    await panel.waitFor({state: "detached"});
  }
}

const browser = await chromium.launch({executablePath: process.env.AHA_BROWSER_EXECUTABLE, args: ["--no-sandbox"]});
try {
  for (const viewport of [{width: 1920, height: 1080}, {width: 1440, height: 900}, {width: 1440, height: 720}, {width: 390, height: 720}, {width: 360, height: 720}]) {
    const {page, errors} = await openFixture(browser, viewport);
    await fitsWidth(page.locator("html"));
    await testHeader(page, viewport);
    await testConversation(page, viewport);
    await testPanels(page, viewport);
    assert.deepEqual(errors, []);
    console.log(`Task detail and six panels passed at ${viewport.width} × ${viewport.height}`);
    await page.close();
  }
  const {page, errors} = await openFixture(browser, {width: 360, height: 720}, "en-US");
  const panel = page.locator(".task-tool-panel.open");
  for (const tool of panelTools) {
    const tab = page.locator(`[data-task-tool="${tool}"]`);
    await tab.click();
    await panel.waitFor();
    await assertPanelShell(page, panel, tool, {width: 360, height: 720}, `en-US 360x720 ${tool}`);
    await tab.click();
    await panel.waitFor({state: "detached"});
  }
  await page.locator('[data-task-tool="context"]').click();
  const context = page.locator(".ctx-view");
  await context.waitFor();
  assert.equal(await context.locator(".ctx-section-head small").innerText(), "Cumulative across turns in this session, distinct from context window");
  assert.match(await context.innerText(), /Cached input[\s\S]*Session file unavailable/);
  assert.doesNotMatch(await context.innerText(), /[\p{Script=Han}]/u);
  await page.locator('[data-task-tool="context"]').click();
  await page.locator('[data-task-tool="mail"]').click();
  await page.getByText("Approval required for each email").waitFor();
  assert.deepEqual(errors, []);
  console.log("All six panel headers, context copy, and mail copy passed in English");
} finally {
  await browser.close();
  await new Promise(done => server.close(done));
}
