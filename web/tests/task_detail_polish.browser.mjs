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
const answer = "先看" + longLink + "这里。正文**加粗**之后查看 `__init__.py`。\n\n" + "长消息用于验证折叠和滚动。\n\n".repeat(390);
const conversation = [
  {...sequence, id: "receipt", sequence: 1, agent_id: "aha", category: "update", kind: "agent_channel_route", summary: "回复",
    payload: {status_card: true, message_status: "replied", delivery_state: "provider_accepted",
      reply_message: answer, channel: {display_name: "设备联调群"}}},
  {...sequence, id: "answer", sequence: 2, agent_id: "main", category: "chat", kind: "agent_message", summary: answer},
  {...sequence, id: "duration", sequence: 3, agent_id: "main", category: "update", kind: "turn_duration", summary: "",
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
          json = {conversation: {items: params.has("after") ? [] : conversation, latest_sequence: 3}};
        }
        if (pathInTask.includes("/context")) json = {context: {agent_id: "main", prompt: "Fixture prompt",
          metrics: {session_id: sessionID, session_active: true, total_tokens: 2000, cached_input_tokens: 1200}}};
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

async function testHeader(page, viewport) {
  const head = page.locator(".task-head");
  const tools = head.locator(".task-tool-actions");
  assert.equal(await page.locator(".task-action-menu, #task-title-dialog").count(), 0);
  assert.equal(await tools.locator(".task-tool-button").count(), 7);
  assert.equal(await tools.locator('[data-task-tool="hardware"] svg').innerHTML(),
    await page.locator('.bottom-nav [data-view="resources"] svg').innerHTML());

  if (viewport.width > 440) return;
  await fitsWidth(page.locator("body"));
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
  await slash.waitFor();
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

  const message = page.locator('[data-message-id="answer"]');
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

async function assertPanelHeader(panel, tool, label) {
  const header = panel.locator(".task-tool-panel-head");
  await header.waitFor();
  const scope = header.locator("small");
  if (tool === "context") {
    assert.equal(await scope.innerText(), "Agent · main", label);
  } else {
    assert.equal(await scope.count(), 0, label);
    assert.doesNotMatch(await header.innerText(), /当前任务|Current task/, label);
  }
  const layout = await header.evaluate((head, tool) => {
    const controls = ["#pin-task-tool", "#toggle-task-tool-mode", "#close-task-tool"];
    const labels = ["h3", "#toggle-task-tool-mode span"];
    if (tool === "hardware") {
      controls.push(".hardware-title-group-trigger");
      labels.push(".hardware-title-group-trigger span");
    }
    if (tool === "context") labels.push(".task-tool-panel-scope");
    const box = node => node.getBoundingClientRect().toJSON();
    const boxes = selectors => selectors.map(selector => ({selector, ...box(head.querySelector(selector))}));
    return {
      header: box(head),
      controls: boxes(controls),
      labels: boxes(labels),
      text: labels.map(selector => {
        const node = head.querySelector(selector);
        const range = document.createRange();
        range.selectNodeContents(node);
        const style = getComputedStyle(node);
        return {selector, lines: range.getClientRects().length, width: range.getBoundingClientRect().width,
          ellipsis: style.whiteSpace === "nowrap" && style.textOverflow === "ellipsis" && style.overflow === "hidden",
          height: node.getBoundingClientRect().height, fontSize: parseFloat(style.fontSize)};
      }),
      viewport: innerWidth,
      overlap: box(head.querySelector(".task-tool-panel-title-row")).right - box(head.querySelector(".task-tool-panel-actions")).left,
    };
  }, tool);
  const middle = box => (box.top + box.bottom) / 2;
  const aligned = (boxes, value, description) => {
    const positions = boxes.map(value);
    assert.ok(Math.max(...positions) - Math.min(...positions) <= 1, `${label} ${description}: ${positions.join(", ")}`);
  };
  assert.equal(layout.header.height, 52, label);
  aligned([layout.header, ...layout.controls, ...layout.labels], middle, "vertical centers");
  aligned(layout.controls, box => box.top, "control tops");
  aligned(layout.controls, box => box.bottom, "control bottoms");
  for (const box of layout.controls) assert.equal(box.height, 30, `${label} ${box.selector} height`);
  for (const box of [...layout.controls, ...layout.labels]) {
    assert.ok(box.width > 0 && box.left >= layout.header.left - 1 && box.right <= layout.header.right + 1,
      `${label} ${box.selector} is clipped: ${JSON.stringify(box)}`);
  }
  // The panel is a minmax(0, 1fr) column, so it never grows past the screen
  // (task-1083: before, a long hardware group name pushed the close button
  // 8px off a 360px phone). A long group name ends in an ellipsis instead.
  assert.ok(layout.header.right <= layout.viewport + 1, `${label} header overflows the viewport: ${layout.header.right}`);
  for (const [index, text] of layout.text.entries()) {
    if (text.selector === ".hardware-title-group-trigger span" && text.ellipsis) {
      assert.ok(text.height < text.fontSize * 2, `${label} ${text.selector} wraps`);
      continue;
    }
    assert.equal(text.lines, 1, `${label} ${text.selector} lines`);
    assert.ok(text.width <= layout.labels[index].width + 1, `${label} ${text.selector} text is clipped`);
  }
  assert.ok(layout.overlap <= 1, `${label} title overlaps actions by ${layout.overlap}px`);
}

async function testPanels(page, viewport) {
  const panel = page.locator(".task-tool-panel.open");
  const body = page.locator("#task-tool-panel-body");
  const switchMode = page.locator("#toggle-task-tool-mode");
  for (const tool of panelTools) {
    await page.locator(`[data-task-tool="${tool}"]`).click();
    await panel.waitFor();
    for (const mode of ["split", "fullscreen"]) {
      await assertPanelHeader(panel, tool, `${viewport.width}x${viewport.height} ${tool} ${mode}`);
      await fitsWidth(panel);
      await fitsInside(page.locator("#close-task-tool"), panel);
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
        await config.locator("summary").click();
        await page.locator("#hardware-tool:not(.config-collapsed) .hardware-config[open]").waitFor();
        await fitsWidth(config);
        assert.equal(await config.getByText(board.description, {exact: true}).filter({visible: true}).count(), 1);
        assert.equal(await config.getByRole("switch", {name: /T32P/}).getAttribute("aria-checked"), "true");
        assert.equal(await config.getByRole("switch", {name: /T32P/}).innerText(), "已启用");
        await fitsInside(config.locator("#hardware-manage-resources"), body);
        if (viewport.width === 1440 && mode === "fullscreen") {
          assert.equal(await console.isVisible(), true);
          await config.locator("#hardware-config-collapse").click();
        } else {
          assert.equal(await console.isVisible(), false);
          await config.locator("summary").click();
        }
      } else if (tool === "mail") {
        const mail = panel.locator(".task-mail-panel");
        const empty = mail.locator(".task-mail-empty");
        await empty.waitFor();
        assert.ok(await mail.evaluate(node => parseFloat(getComputedStyle(node).paddingLeft) > 0));
        assert.match(await empty.innerText(), /没有可用的邮箱账号。/);
        assert.match(await mail.innerText(), /每封邮件都需审批/);
        assert.doesNotMatch(await mail.innerText(), /一期固定/);
      } else if (tool === "channel") {
        const form = panel.locator("#task-channel-route-form");
        await form.waitFor();
        const submit = form.locator('button[type="submit"]');
        // The bound group is listed above the form and is not offered again.
        assert.deepEqual(await form.locator("select option").evaluateAll(nodes => nodes.map(node => node.value)), ["other"]);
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
        assert.match(await switchMode.getAttribute("aria-label"), /面板全屏|返回分栏/);
        assert.equal(await panel.locator("#desktop-fullscreen").getAttribute("aria-label"), "画面全屏");
        await panel.locator('[data-desktop-popover="targets"]').click();
        await page.waitForFunction(() => document.querySelector('#desktop-monitor option')?.textContent.includes("显示器 1"));
        assert.equal(await panel.locator("#desktop-monitor option").innerText(), "显示器 1 (主) · 2240 × 1400");
        await page.keyboard.press("Escape");
      } else if (tool === "context") {
        const grid = panel.locator(".ctx-token-grid");
        await grid.waitFor();
        const id = grid.locator(".session-id");
        assert.equal(await id.getAttribute("title"), sessionID);
        assert.equal(await id.evaluate(node => getComputedStyle(node).whiteSpace), "nowrap");
        assert.match(await grid.innerText(), /累计缓存[\s\S]*会话文件不可用/);
        assert.doesNotMatch(await grid.innerText(), /Session|Cache|history \+/);
        await page.waitForFunction(() => {
          const subtitles = [...document.querySelectorAll(".ctx-token-grid > div > span")];
          return subtitles.length === 8 && subtitles.every(node => {
            const style = getComputedStyle(node);
            return style.whiteSpace === "normal" && node.scrollWidth <= node.clientWidth + 1;
          });
        });
        await grid.getByRole("button", {name: "复制会话 ID"}).click();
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
      if (mode === "split" && viewport.width === 1440) {
        const input = await page.locator("#message-form textarea").boundingBox();
        assert.ok(input.width > 250, `composer width with ${tool} drawer: ${input.width}`);
      }
      await switchMode.click();
    }
    await page.locator("#close-task-tool").click();
    await panel.waitFor({state: "detached"});
  }
}

const browser = await chromium.launch({executablePath: process.env.AHA_BROWSER_EXECUTABLE, args: ["--no-sandbox"]});
try {
  for (const viewport of [{width: 1440, height: 900}, {width: 1440, height: 720}, {width: 390, height: 720}, {width: 360, height: 720}]) {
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
    await page.locator(`[data-task-tool="${tool}"]`).click();
    await assertPanelHeader(panel, tool, `en-US 360x720 ${tool}`);
    await page.locator("#close-task-tool").click();
    await panel.waitFor({state: "detached"});
  }
  await page.locator('[data-task-tool="context"]').click();
  const context = page.locator(".ctx-view");
  await context.waitFor();
  assert.match(await context.innerText(), /Cached input[\s\S]*Session file unavailable/);
  assert.doesNotMatch(await context.innerText(), /[\p{Script=Han}]/u);
  await page.locator("#close-task-tool").click();
  await page.locator('[data-task-tool="mail"]').click();
  await page.getByText("Approval required for each email").waitFor();
  assert.deepEqual(errors, []);
  console.log("All six panel headers, context copy, and mail copy passed in English");
} finally {
  await browser.close();
  await new Promise(done => server.close(done));
}
