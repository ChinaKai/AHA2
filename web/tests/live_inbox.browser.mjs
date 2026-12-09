import assert from "node:assert/strict";
import {readFile, mkdir} from "node:fs/promises";
import {createServer} from "node:http";
import {resolve, extname} from "node:path";
import {pathToFileURL} from "node:url";

const root = resolve(import.meta.dirname, "../..");
const {chromium} = await import(pathToFileURL(process.env.AHA_PLAYWRIGHT_MODULE || resolve(root, ".tools/web-validation/node_modules/playwright/index.mjs")));
const output = process.env.AHA_LIVE_INBOX_SCREENSHOTS;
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
const task = {id: "task_pet", code: "task-1049", title: "实时领取验证", status: "active", project_id: "project", workspace_id: "workspace", created_at: ago(600), updated_at: ago(60)};
const oldest = ago(132);
const pending = {turn_status: "running", count: 4, oldest_at: oldest, items: [
  {source_kind: "channel_group_message", preview: "同一话题的渠道消息", created_at: oldest, claimed_at: ago(8), status: "claimed_in_turn"},
  {source_kind: "pet_wake", wake_kind: "approval_result", preview: "审批结果已返回，可以继续处理。", created_at: ago(82), status: "pending"},
  {source_kind: "channel_group_message", preview: "这条渠道消息来自另一个话题。", created_at: ago(44), status: "pending", defer_reason: "channel_topic_mismatch"},
  {source_kind: "pet_wake", wake_kind: "autonomous", preview: "自主巡检提醒。", created_at: ago(24), status: "pending", defer_reason: "autonomous_wake"},
]};

let browser;
try {
  browser = await chromium.launch({executablePath: process.env.AHA_BROWSER_EXECUTABLE, headless: true, args: ["--no-sandbox"]});
  if (output) await mkdir(output, {recursive: true});
  const run = async (language, width, screenshots) => {
    const page = await browser.newPage({viewport: {width, height: 900}, locale: language});
    const errors = [];
    page.on("pageerror", error => errors.push(error.stack || error.message));
    let liveInbox = structuredClone(pending);
    await page.addInitScript(task => {
      sessionStorage.setItem("aha2.navigation", JSON.stringify({view: "tasks", taskID: task.id, task, agentID: "main"}));
      window.__taskStream = null;
      window.EventSource = class {
        listeners = new Map();
        constructor(url) {
          if (String(url).includes(`/tasks/${task.id}/events`)) window.__taskStream = this;
          queueMicrotask(() => this.listeners.get("open")?.({}));
        }
        addEventListener(type, listener) { this.listeners.set(type, listener); }
        close() { this.listeners.clear(); }
      };
    }, task);
    await page.route("**/api/v1/**", route => {
      const path = new URL(route.request().url()).pathname;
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
        [`/api/v1/tasks/${task.id}`]: {task, turns: [], agents: [{task_id: task.id, agent_id: "main", title: "Main", role: "main", status: "idle", runtime_config_valid: true}], hardware: [], memory: {}, permission_requests: [], event_cursor: 0, server_time_ms: Date.now()},
        [`/api/v1/tasks/${task.id}/channel-routes`]: {ok: true, destinations: [], contacts: [], members: [], route: null},
      };
      if (path.endsWith("/context")) return route.fulfill({json: {task, context: {agent_id: "main", live_inbox: liveInbox, prompt: "Fixture prompt."}}});
      if (path.endsWith("/conversation")) return route.fulfill({json: {conversation: {items: [], has_more: false, latest_sequence: 0}}});
      return route.fulfill({json: responses[path] || {ok: true}});
    });
    await page.goto(`http://127.0.0.1:${server.address().port}`);
    await page.locator('[data-task-tool="context"]').click();
    const panel = page.locator("#task-tool-panel-body");
    const queue = page.locator("#ctx-live-inbox");
    const summary = queue.locator("summary");
    await summary.waitFor({timeout: 10000}).catch(async error => {
      throw new Error(`${error.message}\nPage errors: ${errors.join("; ")}\n${(await page.locator("body").innerText()).slice(-1800)}`);
    });
    assert.match(await summary.innerText(), language === "zh-CN" ? /待注入领取.*4 条.*最长等待.*运行中/ : /Live inbox queue.*4 queued.*Oldest wait.*Running/);
    assert.equal(await queue.evaluate(element => element.open), false);
    if (output && screenshots) await panel.screenshot({path: resolve(output, "summary.png")});
    await summary.click();
    assert.equal(await queue.locator("li").count(), 4);
    assert.match(await queue.innerText(), language === "zh-CN" ? /注入中.*?待领取.*?与当前渠道话题不同.*?自主唤醒不实时注入/s : /Injecting.*?Pending.*?Different channel topic.*?Autonomous wakes are not injected live/s);
    assert.ok(await queue.evaluate(element => element.scrollWidth <= element.clientWidth + 1), "inbox overflows horizontally");
    if (output && screenshots) await panel.screenshot({path: resolve(output, "expanded.png")});
    const emit = sequence => page.evaluate(sequence => window.__taskStream.listeners.get("update")({data: JSON.stringify({type: "agent_inbox_live_steered", sequence})}), sequence);
    liveInbox.items[0].preview = "更新后的预览";
    await emit(1);
    await queue.getByText("更新后的预览").waitFor();
    assert.equal(await queue.evaluate(element => element.open), true, "SSE refresh collapsed the inbox");
    liveInbox = {turn_status: "idle", count: 0, items: []};
    await emit(2);
    await panel.getByText(language === "zh-CN" ? /没有待领取的消息/ : /No messages waiting to be claimed/).waitFor();
    if (output && screenshots) await panel.screenshot({path: resolve(output, "empty.png")});
    assert.deepEqual(errors, []);
    await page.close();
  };
  await run("zh-CN", 1440, true);
  await run("en-US", 390, false);
  console.log("Live inbox context UI: summary, expanded, empty, narrow screen, and SSE refresh passed");
} finally {
  await browser?.close();
  server.close();
}
