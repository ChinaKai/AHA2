// Optional browser verification; dependencies and browser files stay in .tools.
// A machine without .tools/web-validation can point AHA_PLAYWRIGHT_MODULE /
// AHA_BROWSER_EXECUTABLE at a local install.
//
// task-1096: the task tool panels' "go to Resources" entries used to leave the
// app on the task detail. Clicking one must leave the detail and open the
// matching Resources tab, also when the address bar already shows that hash
// and when the panel re-rendered after the page bound its listeners. A plain
// hashchange from the detail must leave it too.
import assert from "node:assert/strict";
import {createServer} from "node:http";
import {readFile} from "node:fs/promises";
import {resolve} from "node:path";
import {pathToFileURL} from "node:url";

const root = resolve(import.meta.dirname, "../..");
const tools = resolve(root, ".tools/web-validation");
const playwrightModule = process.env.AHA_PLAYWRIGHT_MODULE || resolve(tools, "node_modules/playwright/index.mjs");
const {chromium} = await import(pathToFileURL(playwrightModule));
const launchOptions = process.env.AHA_BROWSER_EXECUTABLE
  ? {executablePath: process.env.AHA_BROWSER_EXECUTABLE, args: ["--no-sandbox"]}
  : await (async () => {
      const {default: binary} = await import(pathToFileURL(resolve(tools, "node_modules/@sparticuz/chromium/build/index.js")));
      return {executablePath: await binary.executablePath(), args: binary.args};
    })();
const csp = (await readFile(resolve(root, "internal/httpapi/server.go"), "utf8")).match(/Set\("Content-Security-Policy", "([^"]+)"\)/)[1];

const stamp = {created_at: "2026-12-12T00:00:00Z", updated_at: "2026-12-12T00:00:00Z"};
const TASK = {
  id: "task-1", code: "task-1096", title: "资源跳转", status: "active",
  project_id: "project-1", workspace_id: "workspace-1", collaboration_mode: "single", max_agents: 1,
  original_request: "x", current_goal: "x", task_branch: "", runtime_config_snapshot_id: "runtime-1", total_tokens: 0, ...stamp,
};

const bootstrap = `
const json = (value, status = 200) => new Response(JSON.stringify(value), {status, headers: {"Content-Type": "application/json"}});
const TASK = ${JSON.stringify(TASK)};
window.fetch = async (input, init = {}) => {
  const url = new URL(typeof input === "string" ? input : input.url, location.origin);
  const path = url.pathname;
  if (path === "/api/v1/auth/status") return json({authenticated: true, csrf_token: "csrf", owner: {id: "owner-1", username: "owner"}});
  if (path === "/api/v1/settings/general") return json({ok: true, general: {language: "zh-CN"}});
  if (path === "/api/v1/assistant") return json({assistant: {character: "gugugaga", name: "AHA", nickname: "AHA", enabled: true}, messages: [], models: [], tools: []});
  if (path === "/api/v1/tasks/task-1") return json({
    task: TASK, turns: [], agents: [{agent_id: "main", status: "idle", title: "Main", runtime_config_valid: true, unread_count: 0}],
    latest_round: null, hardware: [], hardware_resources: [], memory: {},
  });
  if (path === "/api/v1/tasks/task-1/mail") return json({accounts: [], templates: [], messages: [], attachments: [], build_artifacts: []});
  if (path === "/api/v1/tasks/task-1/browser") return json({task_id: "task-1", profiles: [], grants: [], tabs: [], host: {available: true}});
  if (path === "/api/v1/mail-accounts") return json({ok: true, accounts: []});
  if (path === "/api/v1/projects") return json({projects: [{id: "project-1", name: "Project", project_type: "folder", channel_retired: false}], has_more: false});
  if (path === "/api/v1/workspaces") return json({workspaces: [{id: "workspace-1", project_id: "project-1", name: "Workspace", root_path: "/tmp/workspace", transport: "native", health: "ready"}]});
  if (path === "/api/v1/tasks/task-1/agents") return json({agents: [{agent_id: "main", status: "idle", title: "Main", runtime_config_valid: true, unread_count: 0}]});
  if (path === "/api/v1/tasks/task-1/channel-routes") return json({ok: true, destinations: [], route: null, contacts: [], members: []});
  if (path.includes("/conversation")) return json({conversation: {items: [], has_more: false, next_before: 0, latest_sequence: 0}});
  if (path.endsWith("/events")) return json({events: [], cursor: 0});
  if (path === "/api/v1/tasks") return json({tasks: [TASK], has_more: false});
  if (path === "/api/v1/channels") return json({channels: []});
  return json({});
};
window.EventSource = class { constructor() {} close() {} addEventListener() {} };
sessionStorage.setItem("aha2.navigation", JSON.stringify({view: "tasks", taskID: "task-1", task: TASK, agentID: "main"}));
`;

const html = `<!doctype html><html><head><meta charset="utf-8"><link rel="stylesheet" href="/styles.css"></head><body><main id="app"></main><script src="/fixture.js"></script><script type="module" src="/app.js"></script></body></html>`;
const server = createServer(async (request, response) => {
  const name = new URL(request.url, "http://localhost").pathname;
  try {
    response.setHeader("Content-Security-Policy", csp);
    if (name === "/" || name === "/index.html") {
      response.setHeader("Content-Type", "text/html");
      response.end(html);
    } else if (name === "/fixture.js") {
      response.setHeader("Content-Type", "text/javascript");
      response.end(bootstrap);
    } else {
      if (!/^\/(?:vendor\/)?[a-z0-9_]+\.(?:js|css)$/.test(name)) { response.writeHead(404).end(); return; }
      const file = name.startsWith("/vendor/") ? resolve(root, "web", name.slice(1)) : resolve(root, "web/build", name.slice(1));
      response.setHeader("Content-Type", name.endsWith(".css") ? "text/css" : "text/javascript");
      response.end(await readFile(file));
    }
  } catch { response.writeHead(404).end(); }
});
await new Promise(done => server.listen(0, "127.0.0.1", done));
const url = `http://127.0.0.1:${server.address().port}`;

let browser;
let load = 0;
try {
  browser = await chromium.launch({...launchOptions, headless: true});
  const page = await browser.newPage({viewport: {width: 1280, height: 900}});
  const errors = [];
  page.on("pageerror", error => errors.push(error.message));

  const openTask = async tool => {
    // A fresh query string forces a reload even when only the hash differs.
    await page.goto(`${url}/?load=${++load}`, {waitUntil: "networkidle"});
    await page.waitForSelector("#back-tasks", {timeout: 15000});
    if (tool) {
      await page.click(`[data-task-tool="${tool}"]`);
    }
  };
  const expectResources = async (tab, label) => {
    await page.waitForSelector(`[data-resources-tab="${tab}"][aria-selected="true"]`, {timeout: 5000})
      .catch(() => { throw new Error(`${label}: Resources → ${tab} did not open`); });
    const left = await page.evaluate(() => ({
      detail: Boolean(document.querySelector("#back-tasks")),
      taskView: document.body.classList.contains("task-view-active"),
      hash: location.hash,
    }));
    assert.deepEqual(left, {detail: false, taskView: false, hash: `#resources?tab=${tab}`}, label);
  };

  // The browser panel's no-Profile entry. Reaching it for real needs the
  // whole shared-target fixture, so insert the exact markup the panel renders
  // (view_links.test.mjs pins it) into the open task detail after render.
  await openTask();
  // The header lays it out off-screen, so dispatch the click on the element.
  await page.evaluate(() => {
    document.querySelector(".task-head")?.insertAdjacentHTML("beforeend",
      '<a id="browser-cta-probe" class="desktop-browser-cta" data-view-link href="#resources?tab=browser">前往资源页创建 Profile</a>');
    document.querySelector("#browser-cta-probe").click();
  });
  await expectResources("browser", "browser panel entry");

  // Hardware panel empty state, rendered by the panel after the page bound
  // its global listeners.
  await openTask("hardware");
  await page.getByText("前往硬件资源页添加").click();
  await expectResources("hardware", "hardware empty state");

  // Clicking the hardware empty-state link while the address bar already shows
  // the target hash: no hashchange fires, the click alone has to navigate.
  await openTask("hardware");
  await page.evaluate(() => history.replaceState(null, "", "#resources?tab=hardware"));
  await page.waitForSelector("#back-tasks");
  await page.getByText("前往硬件资源页添加").click();
  await expectResources("hardware", "hardware empty-state link with the same hash");

  // Mail panel without any account.
  await openTask("mail");
  await page.getByText("前往资源页添加邮箱账号").click();
  await expectResources("mail", "mail empty state");

  // A plain hashchange (typed URL, other links) leaves the detail as well.
  await openTask();
  await page.evaluate(() => { location.hash = "#resources?tab=mail"; });
  await expectResources("mail", "hashchange from the task detail");

  assert.deepEqual(errors, []);
  console.log("task panel resource links verified");
} finally {
  await browser?.close();
  server.close();
}
