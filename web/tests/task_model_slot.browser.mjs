import assert from "node:assert/strict";
import {createServer} from "node:http";
import {readFile} from "node:fs/promises";
import {extname, resolve} from "node:path";
import {pathToFileURL} from "node:url";

// The real Task page (production bundle) shows a pet / channel-host Task's
// model slot in the header: the slot tag, the primary's cooldown end, and the
// "切回主模型" button once the primary is usable. The region updates live, and
// completed or read-only Tasks never get a clickable button.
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

const at = "2026-12-17T07:00:00Z";
const baseTask = {id: "task_pet", code: "task-pet", title: "宠物", status: "waiting_user", project_id: "project_pet",
  workspace_id: "workspace_pet", collaboration_mode: "single", max_agents: 1, created_at: at, updated_at: at};
const mainAgent = {agent_id: "main", role: "main", status: "idle", runtime_config_valid: true, backend: "codex",
  model_source: "provider", model_id: "fallback-1", model_name: "Fallback 1", filesystem: "danger-full-access", approval: "never",
  runtime_config_snapshot_id: "runtime-1", unread_count: 0, updated_at: at};

function fixture(state) {
  return async route => {
    const request = route.request();
    const path = new URL(request.url()).pathname;
    const pathInTask = path.slice(("/api/v1/tasks/" + baseTask.id).length);
    let json = {};
    switch (path) {
      case "/api/v1/auth/status":
        json = {authenticated: true, csrf_token: "fixture", owner: {username: "owner"}};
        break;
      case "/api/v1/settings/general":
        json = {general: {language: "zh-CN"}};
        break;
      case "/api/v1/assistant":
        json = {assistant: {character: "none", enabled: false}, messages: []};
        break;
      case "/api/v1/projects":
        json = {projects: []};
        break;
      case "/api/v1/workspaces":
        json = {workspaces: [{id: "workspace_pet", project_id: "project_pet", name: "Pet", root_path: "/pet", transport: "native", health: "ready", capabilities: {}}]};
        break;
      case "/api/v1/tasks":
        json = {tasks: [state.task]};
        break;
      default:
        if (!path.startsWith("/api/v1/tasks/" + baseTask.id)) break;
        if (pathInTask === "/model:primary" && request.method() === "POST") {
          state.returns += 1;
          state.slot = {slot: 0, primary_name: "Primary", can_return_to_primary: false};
          json = {ok: true, agents: [{...mainAgent, model_slot: state.slot}]};
          break;
        }
        if (pathInTask === "") json = {task: state.task, agents: [{...mainAgent, model_slot: state.slot}], turns: []};
        if (pathInTask.includes("/conversation")) json = {conversation: {items: [], latest_sequence: 0}};
        if (pathInTask.includes("/context")) json = {context: {agent_id: "main", prompt: "", metrics: {}}};
        if (pathInTask === "/channel-routes") json = {destinations: [], contacts: [], members: []};
        if (pathInTask === "/mail") json = {accounts: [], messages: [], templates: []};
    }
    await route.fulfill({json});
  };
}

async function openTask(browser, state, viewport = {width: 1280, height: 800}) {
  const page = await browser.newPage({viewport, locale: "zh-CN"});
  const errors = [];
  page.on("pageerror", error => errors.push(error.message));
  page.setDefaultTimeout(8000);
  await page.route("**/api/v1/**", fixture(state));
  await page.addInitScript(initialTask => {
    window.EventSource = class extends EventTarget {
      constructor(url) {
        super();
        // The app also opens a global stream; keep the Task's own one.
        if (String(url).includes("/api/v1/tasks/")) window.__taskEvents = this;
        queueMicrotask(() => this.dispatchEvent(new Event("open")));
        this.timer = setInterval(() => this.dispatchEvent(new Event("heartbeat")), 2000);
      }
      close() { clearInterval(this.timer); }
    };
    sessionStorage.setItem("aha2.navigation", JSON.stringify({view: "tasks", taskID: initialTask.id, task: initialTask, agentID: "main"}));
  }, state.task);
  await page.goto(origin);
  await page.locator("#task-model-slot").waitFor({state: "attached"});
  return {page, errors};
}

let sequence = 0;
async function pushUpdate(page) {
  sequence += 1;
  await page.evaluate(value => window.__taskEvents.dispatchEvent(new MessageEvent("update", {
    data: JSON.stringify({sequence: value, type: "agent_config_updated"}),
  })), sequence);
}

const browser = await chromium.launch({executablePath: process.env.AHA_BROWSER_EXECUTABLE, args: ["--no-sandbox"]});
try {
  // 1. On fallback 1 while the primary cools down for a few more seconds.
  const state = {task: {...baseTask}, returns: 0, slot: {
    slot: 1, primary_name: "Primary", primary_cooling_until: new Date(Date.now() + 3000).toISOString(), can_return_to_primary: false,
  }};
  const {page, errors} = await openTask(browser, state);
  const region = page.locator(".task-head #task-model-slot");
  await region.locator(".model-slot-tag.off-primary", {hasText: "备用 1"}).waitFor();
  assert.match(await region.locator(".model-slot-hint").innerText(), /^主模型冷却至 \d{4}-\d\d-\d\d \d\d:\d\d$/);
  assert.equal(await region.locator("[data-model-return-primary]").count(), 0, "no return while the primary cools down");

  // An unchanged region is never rewritten by the periodic/live sync.
  await region.evaluate(node => { node.querySelector(".model-slot-tag").dataset.probe = "kept"; });
  await pushUpdate(page);
  await page.waitForTimeout(400);
  assert.equal(await region.locator('.model-slot-tag[data-probe="kept"]').count(), 1, "unchanged slot region was rewritten");

  // 2. The cooldown ends with no server event: the button appears on its own.
  const button = region.locator("button[data-model-return-primary]");
  await button.waitFor({timeout: 12000});
  assert.equal(await region.locator(".model-slot-hint").count(), 0);
  assert.equal(await button.innerText(), "切回主模型");

  // 3. Clicking it calls the API and the header settles on the primary.
  await button.click();
  await region.locator(".model-slot-tag:not(.off-primary)", {hasText: "主模型"}).waitFor();
  assert.equal(state.returns, 1);
  assert.equal(await region.locator("[data-model-return-primary]").count(), 0);

  // 4. A later failover reaches the page through the live update path
  //    (runtime signature + updateTaskLiveRegions), and the redrawn button works.
  state.slot = {slot: 2, primary_name: "Primary", can_return_to_primary: true};
  await pushUpdate(page);
  await region.locator(".model-slot-tag.off-primary", {hasText: "备用 2"}).waitFor();
  await region.locator("button[data-model-return-primary]").click();
  await region.locator(".model-slot-tag:not(.off-primary)", {hasText: "主模型"}).waitFor();
  assert.equal(state.returns, 2);

  // 5. Once the Task completes, the tag stays but no button is offered.
  state.slot = {slot: 1, primary_name: "Primary", can_return_to_primary: true};
  state.task = {...state.task, status: "completed", updated_at: "2026-12-17T07:10:00Z"};
  await pushUpdate(page);
  await region.locator(".model-slot-tag.off-primary", {hasText: "备用 1"}).waitFor();
  await page.locator("#message-form.composer-completed").waitFor();
  assert.equal(await region.locator("button").count(), 0, "completed Task must not offer the return button");
  assert.deepEqual(errors, []);
  await page.close();

  // 6. A read-only Task (another device's mirror) shows the tag only.
  const readOnly = {task: {...baseTask, read_only: true, owner_device_id: "other"}, returns: 0,
    slot: {slot: 1, primary_name: "Primary", can_return_to_primary: true}};
  const second = await openTask(browser, readOnly);
  const readOnlyRegion = second.page.locator(".task-head #task-model-slot");
  await readOnlyRegion.locator(".model-slot-tag", {hasText: "备用 1"}).waitFor();
  assert.equal(await readOnlyRegion.locator("button").count(), 0, "read-only Task must not offer the return button");
  assert.deepEqual(second.errors, []);
  await second.page.close();

  // 7. On a 360px phone the compact header still fits the button and a tap
  //    lands on it, not on the tool buttons beside the title.
  const phone = {task: {...baseTask}, returns: 0, slot: {slot: 2, primary_name: "Primary", can_return_to_primary: true}};
  const third = await openTask(browser, phone, {width: 360, height: 720});
  const phoneButton = third.page.locator(".task-head #task-model-slot button[data-model-return-primary]");
  await phoneButton.waitFor();
  // The page renders more than once while it loads, so query the live button
  // each time instead of holding one node.
  const probeReach = () => third.page.evaluate(() => {
    const button = document.querySelector(".task-head #task-model-slot button[data-model-return-primary]");
    if (!button) return {inside: false, hit: false};
    const box = button.getBoundingClientRect();
    const block = button.closest(".task-title-block").getBoundingClientRect();
    const hit = document.elementFromPoint(box.x + box.width / 2, box.y + box.height / 2);
    return {inside: box.right <= block.right + 0.5, hit: hit === button || button.contains(hit)};
  });
  let reachable = await probeReach();
  for (let attempt = 0; attempt < 20 && !(reachable.inside && reachable.hit); attempt += 1) {
    await third.page.waitForTimeout(100);
    reachable = await probeReach();
  }
  assert.deepEqual(reachable, {inside: true, hit: true});
  await phoneButton.click();
  await third.page.locator(".task-head #task-model-slot .model-slot-tag", {hasText: "主模型"}).waitFor();
  assert.equal(phone.returns, 1);
  assert.deepEqual(third.errors, []);
  console.log("Task header model slot: cooldown hint, local expiry, return, live update, frozen Tasks and 360px header passed");
} finally {
  await browser.close();
  await new Promise(done => server.close(done));
}
