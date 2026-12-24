import assert from "node:assert/strict";
import {readFile, mkdir} from "node:fs/promises";
import {createServer} from "node:http";
import {resolve, extname} from "node:path";
import {pathToFileURL} from "node:url";

// The task context shows the live inbox of the selected Agent, and a slower
// answer for the previous Agent never replaces it.
const root = resolve(import.meta.dirname, "../..");
const {chromium} = await import(pathToFileURL(process.env.AHA_PLAYWRIGHT_MODULE || resolve(root, ".tools/web-validation/node_modules/playwright/index.mjs")));
const output = process.env.AHA_SUB_INBOX_SCREENSHOTS;
const mime = {".html": "text/html", ".js": "text/javascript", ".css": "text/css", ".svg": "image/svg+xml", ".png": "image/png"};
const dist = resolve(root, "web/dist");
const server = createServer(async (request, response) => {
  const path = new URL(request.url, "http://localhost").pathname;
  const file = resolve(dist, path === "/" ? "index.html" : `.${path}`);
  if (!file.startsWith(dist + "/")) return response.writeHead(404).end();
  try {
    const asset = await readFile(file);
    response.setHeader("Content-Type", mime[extname(file)] || "application/octet-stream");
    response.end(asset);
  } catch {
    response.writeHead(404).end();
  }
});
await new Promise(resolve => server.listen(0, "127.0.0.1", resolve));

const ago = seconds => new Date(Date.now() - seconds * 1000).toISOString();
const task = {id: "task_sub", code: "task-1305", title: "子 Agent 队列", status: "active", project_id: "project", workspace_id: "workspace", created_at: ago(600), updated_at: ago(60)};
const agent = (id, role) => ({task_id: task.id, agent_id: id, title: id, role, status: "running", runtime_config_valid: true});
const turn = id => ({id: `turn_${id}`, task_id: task.id, round_id: "round", agent_id: id, status: "running", attempt: 1, queued_at: ago(90), started_at: ago(80)});
const inbox = (sourceKind, preview) => ({turn_status: "running", count: 1, oldest_at: ago(30), items: [
  {source_kind: sourceKind, preview, created_at: ago(30), status: "pending"},
]});
const queues = {
  "main": inbox("owner_message", "MAIN-QUEUE"),
  "sub-001": inbox("main_steering", "SUB-QUEUE"),
};
const message = (id, kind, from, summary) => ({id, task_id: task.id, agent_id: from === "main" ? "main" : "sub-001", stream_agent_id: "sub-001", from_agent_id: from, to_agent_id: "sub-001",
  route_kind: kind === "agent_main_steering" ? "main_steering" : "", category: kind === "user_message" ? "chat" : "update", kind, summary, sequence: id === "steer" ? 2 : 1, created_at: ago(20)});

let browser;
try {
  browser = await chromium.launch({executablePath: process.env.AHA_BROWSER_EXECUTABLE, headless: true, args: ["--no-sandbox"]});
  if (output) await mkdir(output, {recursive: true});
  const run = async (language, width) => {
    const page = await browser.newPage({viewport: {width, height: 900}, locale: language});
    const errors = [];
    const posted = [];
    let held = null;
    let holdMain = false;
    page.on("pageerror", error => errors.push(error.stack || error.message));
    await page.addInitScript(task => {
      sessionStorage.setItem("aha2.navigation", JSON.stringify({view: "tasks", taskID: task.id, task, agentID: "main"}));
      window.EventSource = class {
        listeners = new Map();
        constructor() { queueMicrotask(() => this.listeners.get("open")?.({})); }
        addEventListener(type, listener) { this.listeners.set(type, listener); }
        close() { this.listeners.clear(); }
      };
    }, task);
    await page.route("**/api/v1/**", route => {
      const request = route.request();
      const path = new URL(request.url()).pathname;
      const agentPath = path.match(/\/agents\/([^/]+)\/(context|conversation|messages)$/);
      if (agentPath) {
        const [, agentID, kind] = agentPath;
        if (kind === "messages") {
          posted.push({path, body: request.postDataJSON()});
          return route.fulfill({status: 202, json: {ok: true, queued: true, started: false}});
        }
        if (kind === "conversation") {
          const items = agentID === "sub-001"
            ? [message("owner", "user_message", "owner", "owner to sub"), message("steer", "agent_main_steering", "main", "main to sub")]
            : [];
          return route.fulfill({json: {conversation: {items, has_more: false, latest_sequence: items.length}}});
        }
        const json = {task, context: {agent_id: agentID, live_inbox: queues[agentID], prompt: "Fixture prompt."}};
        if (agentID === "main" && holdMain) {
          held = () => route.fulfill({json});
          return;
        }
        return route.fulfill({json});
      }
      const responses = {
        "/api/v1/auth/status": {authenticated: true, csrf_token: "fixture", owner: {id: "owner", username: "owner"}},
        "/api/v1/settings/general": {ok: true, general: {language}},
        "/api/v1/assistant": {assistant: {enabled: false}, messages: [], models: [], tools: []},
        "/api/v1/tasks": {tasks: [task], has_more: false},
        "/api/v1/projects": {projects: [{id: task.project_id, name: "AHA2", project_type: "folder"}], has_more: false},
        "/api/v1/workspaces": {workspaces: [{id: task.workspace_id, project_id: task.project_id, name: "Workspace", transport: "native", health: "ready"}]},
        "/api/v1/models": {models: []},
        "/api/v1/providers": {providers: []},
        "/api/v1/env-groups": {env_groups: []},
        "/api/v1/skills": {skills: []},
        "/api/v1/codex-accounts": {accounts: []},
        "/api/v1/mcp-servers": {servers: []},
        [`/api/v1/tasks/${task.id}`]: {task, turns: [turn("main"), turn("sub-001")], agents: [agent("main", "main"), agent("sub-001", "sub")], hardware: [], memory: {}, permission_requests: [], event_cursor: 0, server_time_ms: Date.now()},
        [`/api/v1/tasks/${task.id}/channel-routes`]: {ok: true, destinations: [], contacts: [], members: [], route: null},
      };
      return route.fulfill({json: responses[path] || {ok: true}});
    });
    await page.goto(`http://127.0.0.1:${server.address().port}`);
    const panel = page.locator("#task-tool-panel-body");
    const queue = page.locator("#ctx-live-inbox");
    const select = page.locator("#composer-agent");
    await select.waitFor({timeout: 10000}).catch(async error => {
      throw new Error(`${error.message}\nPage errors: ${errors.join("; ")}\n${(await page.locator("body").innerText()).slice(-1800)}`);
    });

    // Main's context is still in flight when the Owner switches to the sub-agent.
    holdMain = true;
    await page.locator('[data-task-tool="context"]').click();
    for (let waited = 0; !held && waited < 100; waited++) await page.waitForTimeout(50);
    assert.ok(held, "main context was not requested");
    await select.selectOption("sub-001");
    await queue.locator("summary").waitFor();
    held();
    holdMain = false;
    await page.waitForTimeout(400);
    await queue.locator("summary").click();
    assert.match(await queue.innerText(), /SUB-QUEUE/);
    assert.doesNotMatch(await panel.innerText(), /MAIN-QUEUE/);
    assert.match(await queue.innerText(), language === "zh-CN" ? /Main 中途消息/ : /Main mid-turn message/);
    if (output) await page.screenshot({path: resolve(output, `sub-${width}.png`)});

    // Messages to the sub-agent say where they went.
    const targets = page.locator(".message .message-target");
    await targets.first().waitFor({state: "attached"});
    assert.deepEqual(await targets.allTextContents(), ["→ sub-001", "→ sub-001"]);
    assert.ok((await page.locator(".message header").allTextContents()).some(text => text.includes(language === "zh-CN" ? "中途消息" : "Mid-turn")));

    // A running sub-agent does not lock the composer.
    if (width < 700) await page.locator('[data-task-tool="context"]').click();
    const input = page.locator('#message-form textarea[name="content"]');
    assert.equal(await input.isEnabled(), true);
    await input.fill("extra constraint");
    await page.locator("#message-send").click();
    for (let waited = 0; !posted.length && waited < 100; waited++) await page.waitForTimeout(50);
    assert.deepEqual(posted.map(item => [item.path, item.body.content]), [[`/api/v1/tasks/${task.id}/agents/sub-001/messages`, "extra constraint"]]);

    // Switching back shows Main's own queue again.
    await select.selectOption("main");
    if (width < 700) await page.locator('[data-task-tool="context"]').click();
    await queue.getByText("MAIN-QUEUE").waitFor({state: "attached"});
    assert.doesNotMatch(await queue.textContent(), /SUB-QUEUE/);
    assert.deepEqual(errors, []);
    await page.close();
  };
  await run("zh-CN", 1440);
  await run("en-US", 390);
  console.log("Sub-agent live inbox UI: per-Agent queue, late answer ignored, target labels and composer passed");
} finally {
  await browser?.close();
  server.close();
}
