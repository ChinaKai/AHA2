// Browser check for "continue channels" in the create-Task dialog: a source
// bound to several groups needs an explicit pick, an empty pick or a draft
// start is refused before anything is created, switching source clears the
// pick, a pick that went stale is re-checked, and a one-group source keeps the
// old one-click flow.
import assert from "node:assert/strict";
import {createServer} from "node:http";
import {readFile, mkdir} from "node:fs/promises";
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
const output = process.env.AHA_BROWSER_SCREENSHOT_DIR || resolve(tools, "screenshots");
await mkdir(output, {recursive: true});
const csp = (await readFile(resolve(root, "internal/httpapi/server.go"), "utf8")).match(/Set\("Content-Security-Policy", "([^"]+)"\)/)[1];

const bootstrap = `
const LANG = new URL(location.href).searchParams.get("lang") || "zh-CN";
const NOW = new Date().toISOString();
const base = {status: "waiting_user", project_id: "project-1", workspace_id: "workspace-1", channel_instance_id: "", collaboration_mode: "auto", max_agents: 3, created_at: NOW, updated_at: NOW};
const tasks = [
  {...base, id: "t-multi", code: "task-901", title: "Multi group"},
  {...base, id: "t-single", code: "task-902", title: "One group"},
  {...base, id: "t-none", code: "task-903", title: "No channel"},
];
const target = (id, instance, name) => ({route_id: "route-" + id, conversation_id: id, instance_id: "inst-" + instance, instance_name: instance, endpoint_kind: "group_digital_human", display_name: name});
// The two 研发群 share instance and name.
window.__routes = {
  "t-multi": [target("conv-0000a1", "飞书 A", "研发群"), target("conv-0000a2", "飞书 A", "研发群"), target("conv-0000b1", "飞书 B", "产品群")],
  "t-single": [target("conv-0000s1", "飞书 A", "单群")],
};
window.__creates = [];
window.__sourceReads = 0;
window.__createAnswers = [];
const json = (value, status = 200) => new Response(JSON.stringify(value), {status, headers: {"Content-Type": "application/json"}});
const MODEL = {id: "model-1", display_name: "Stub model", provider_id: "provider-1", source: "provider", backend: "codex", wire_model: "stub", default_env_group_id: "env-1", created_at: NOW, updated_at: NOW};
window.fetch = async (input, init = {}) => {
  const url = new URL(typeof input === "string" ? input : input.url, location.origin);
  const path = url.pathname;
  const method = (init.method || "GET").toUpperCase();
  if (path === "/api/v1/auth/status") return json({authenticated: true, csrf_token: "csrf", owner: {id: "owner-1", username: "owner"}});
  if (path === "/api/v1/settings/general") return json({ok: true, general: {language: LANG}});
  if (path === "/api/v1/assistant") return json({assistant: {character: "gugugaga", name: "AHA", nickname: "AHA", enabled: true}, messages: [], models: [], tools: []});
  if (path === "/api/v1/tasks" && method === "GET") return json({tasks, has_more: false, counts: {}});
  if (path === "/api/v1/task-clone-sources") {
    window.__sourceReads++;
    const routes = Object.fromEntries(Object.entries(window.__routes).filter(([, list]) => list.length));
    return json({tasks, channel_routes: routes});
  }
  if (path === "/api/v1/tasks" && method === "POST") {
    const body = JSON.parse(init.body || "{}");
    window.__creates.push(body);
    const answer = window.__createAnswers.shift();
    if (answer) return json(answer.body, answer.status);
    const created = {...base, id: "t-new-" + window.__creates.length, code: "task-99" + window.__creates.length, title: body.title};
    tasks.unshift(created);
    return json({task: created, started: true});
  }
  if (path === "/api/v1/projects") return json({projects: [{id: "project-1", name: "Project One", project_type: "folder", channel_retired: false, knowledge_policy: "enabled"}], has_more: false});
  if (path === "/api/v1/workspaces") return json({workspaces: [{id: "workspace-1", project_id: "project-1", name: "WS One", root_path: "/tmp/ws", transport: "native", health: "ready", read_only: false, capabilities: {codex: {status: "ready", auth_status: "logged_in"}}}]});
  if (path === "/api/v1/models") return json({models: [MODEL]});
  if (path === "/api/v1/providers") return json({providers: [{id: "provider-1", name: "Provider", auth_style: "none"}]});
  if (path === "/api/v1/env-groups") return json({env_groups: [{id: "env-1", name: "Env", provider_id: "provider-1", backend: "codex", revision: 1, environment: {}, secret_refs: {}}]});
  const parts = path.split("/");
  if (parts[3] === "tasks" && parts.length === 5 && method === "GET") {
    const task = tasks.find(item => item.id === parts[4]) || tasks[0];
    return json({task, turns: [], agents: [{task_id: task.id, agent_id: "main", role: "main", status: "idle", title: "Main", runtime_config_valid: true, unread_count: 0}], latest_round: null, hardware: [], memory: {}, permission_requests: []});
  }
  if (path.endsWith("/conversation")) return json({conversation: {items: [], has_more: false, next_before: 0, latest_sequence: 0}});
  if (path.endsWith("/channel-routes")) return json({destinations: [], routes: [], route: null, contacts: [], members: [], topics: []});
  return json({});
};
window.EventSource = class { constructor() {} close() {} addEventListener() {} };
sessionStorage.setItem("aha2.navigation", JSON.stringify({view: "tasks"}));
`;

const html = `<!doctype html><html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="stylesheet" href="/styles.css"></head><body><main id="app"></main><script type="module" src="/fixture.js"></script><script type="module" src="/app.js"></script></body></html>`;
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
      if (!/^\/(?:[a-z0-9_]+\.(?:js|css)|assets\/[a-zA-Z0-9_/-]+\.(?:svg|png))$/.test(name)) { response.writeHead(404).end(); return; }
      response.setHeader("Content-Type", name.endsWith(".css") ? "text/css" : name.endsWith(".svg") ? "image/svg+xml" : name.endsWith(".png") ? "image/png" : "text/javascript");
      response.end(await readFile(resolve(root, "web/build", name.slice(1))));
    }
  } catch { response.writeHead(404).end(); }
});
await new Promise(resolve => server.listen(0, "127.0.0.1", resolve));
const url = `http://127.0.0.1:${server.address().port}`;

const targets = page => page.locator("#task-channel-handoff [data-handoff-target]").evaluateAll(nodes => nodes.map(node => ({id: node.value, checked: node.checked, label: node.closest("label").innerText.trim()})));
const creates = page => page.evaluate(() => window.__creates.length);
const formError = page => page.locator("#task-form [data-form-error]").innerText();

async function openDialog(page) {
  await page.locator('[data-dialog="task"]').first().click();
  await page.waitForSelector("#task-dialog[open]");
  await page.waitForFunction(() => document.querySelectorAll("#task-channel-handoff [data-handoff-source] option").length > 1);
  await page.fill('#task-form input[name="title"]', "Continue work");
  await page.fill('#task-form textarea[name="request"]', "Pick up the chosen groups");
}

let browser;
try {
  browser = await chromium.launch({...launchOptions, headless: true});
  for (const viewport of [{width: 1280, height: 900}, {width: 390, height: 800}]) {
    const label = viewport.width;
    const page = await browser.newPage({viewport});
    const errors = [];
    page.on("pageerror", error => { errors.push(error.message); console.error("pageerror:", error.message); });
    await page.goto(url, {waitUntil: "networkidle"});
    await page.waitForSelector(".task-card", {timeout: 15000});
    await openDialog(page);

    // Only sources that hold a channel are offered, and nothing continues by default.
    const source = page.locator("#task-channel-handoff [data-handoff-source]");
    assert.deepEqual(await source.locator("option").evaluateAll(nodes => nodes.map(node => node.value)), ["", "t-multi", "t-single"]);
    assert.equal(await source.inputValue(), "");
    assert.equal(await page.locator("#task-channel-handoff [data-handoff-targets]").isVisible(), false);

    // Several groups: each named by instance and group, same names told apart, none picked.
    await source.selectOption("t-multi");
    assert.deepEqual(await targets(page), [
      {id: "conv-0000a1", checked: false, label: "飞书 A · 群聊 · 研发群 · #0000a1"},
      {id: "conv-0000a2", checked: false, label: "飞书 A · 群聊 · 研发群 · #0000a2"},
      {id: "conv-0000b1", checked: false, label: "飞书 B · 群聊 · 产品群"},
    ]);
    assert.equal(await page.locator("[data-handoff-shared]").isVisible(), false);

    // An empty pick is refused in place; nothing is created.
    await page.locator("#task-form button.primary").click();
    await page.waitForSelector("#task-form [data-form-error]");
    assert.match(await formError(page), /请勾选要转到新任务的渠道/);
    assert.equal(await creates(page), 0);
    assert.equal(await page.locator("#task-dialog[open]").count(), 1);

    // Two groups show the shared-context notice; a draft start is refused.
    await page.check('#task-channel-handoff input[value="conv-0000a2"]');
    await page.check('#task-channel-handoff input[value="conv-0000b1"]');
    assert.equal(await page.locator("[data-handoff-shared]").isVisible(), true);
    await page.locator('#task-form button[value="manual"]').click();
    await page.waitForFunction(() => document.querySelector("#task-form [data-form-error]")?.textContent.includes("立即启动"));
    assert.equal(await creates(page), 0);

    // Switching source clears the pick; a one-group source starts picked.
    await source.selectOption("t-single");
    assert.deepEqual(await targets(page), [{id: "conv-0000s1", checked: true, label: "飞书 A · 群聊 · 单群"}]);
    await source.selectOption("t-multi");
    assert.ok((await targets(page)).every(item => !item.checked), `${label}: pick survived a source switch`);

    // A picked group that left the source meanwhile is named and dropped; nothing is created.
    await page.check('#task-channel-handoff input[value="conv-0000a1"]');
    await page.check('#task-channel-handoff input[value="conv-0000a2"]');
    await page.evaluate(() => { window.__routes["t-multi"] = window.__routes["t-multi"].filter(item => item.conversation_id !== "conv-0000a2"); });
    await page.locator("#task-form button.primary").click();
    await page.waitForFunction(() => document.querySelector("#task-form [data-form-error]")?.textContent.includes("来源任务的渠道已变化"));
    assert.match(await formError(page), /飞书 A · 群聊 · 研发群 · #0000a2/);
    assert.equal(await creates(page), 0);
    assert.deepEqual(await targets(page), [
      {id: "conv-0000a1", checked: true, label: "飞书 A · 群聊 · 研发群"},
      {id: "conv-0000b1", checked: false, label: "飞书 B · 群聊 · 产品群"},
    ]);
    const overflow = await page.locator("#task-dialog .dialog-body").evaluate(node => node.scrollWidth - node.clientWidth);
    assert.ok(overflow <= 1, `${label}: dialog overflows by ${overflow}px`);
    await page.locator("#task-channel-handoff").scrollIntoViewIfNeeded();
    await page.screenshot({path: resolve(output, `task-channel-handoff-${label}.png`)});

    // A picked group unbound and bound to the same source again is a new
    // binding: it is named as changed, unpicked, and nothing is created.
    await page.evaluate(() => { window.__routes["t-multi"].find(item => item.conversation_id === "conv-0000a1").route_id = "route-conv-0000a1-rebound"; });
    await page.locator("#task-form button.primary").click();
    await page.waitForFunction(() => document.querySelector("#task-form [data-form-error]")?.textContent.includes("来源任务的渠道已变化"));
    assert.match(await formError(page), /飞书 A · 群聊 · 研发群/);
    assert.equal(await creates(page), 0);
    assert.deepEqual(await targets(page), [
      {id: "conv-0000a1", checked: false, label: "飞书 A · 群聊 · 研发群"},
      {id: "conv-0000b1", checked: false, label: "飞书 B · 群聊 · 产品群"},
    ]);
    await page.check('#task-channel-handoff input[value="conv-0000a1"]');

    // The server refusing the handoff (it moved between the two checks) creates
    // nothing, keeps the dialog and reloads the source's channels.
    const reads = await page.evaluate(() => window.__sourceReads);
    await page.evaluate(() => { window.__createAnswers.push({status: 409, body: {ok: false, error: "channel_route_changed", message: "渠道绑定已变化，请刷新后重试"}}); });
    await page.locator("#task-form button.primary").click();
    await page.waitForFunction(() => document.querySelector("#task-form [data-form-error]")?.textContent.includes("渠道绑定已变化"));
    assert.equal(await page.locator("#task-dialog[open]").count(), 1);
    await page.waitForFunction(count => window.__sourceReads >= count + 2, reads);

    // The accepted pick names only the checked group; a handoff warning after
    // the Task exists says it was created, so it is not retried.
    await page.evaluate(() => { window.__createAnswers.push({status: 201, body: {task: {id: "t-new-warn", code: "task-990", title: "Continue work", status: "active", project_id: "project-1", workspace_id: "workspace-1"}, started: true, clone_warnings: ["渠道配置复制失败：模拟"]}}); });
    await page.locator("#task-form button.primary").click();
    await page.waitForFunction(() => !document.querySelector("#task-dialog")?.open);
    const sent = await page.evaluate(() => window.__creates.at(-1));
    assert.equal(sent.source_task_id, "t-multi");
    assert.equal(sent.clone_channel, true);
    assert.deepEqual(sent.clone_channel_conversation_ids, ["conv-0000a1"]);
    assert.deepEqual(sent.clone_channel_route_ids, ["route-conv-0000a1-rebound"]);
    assert.equal(sent.start_mode, "immediate");
    assert.equal(Object.keys(sent).some(key => key.startsWith("handoff")), false);
    await page.waitForFunction(() => document.body.innerText.includes("任务已创建，但渠道未转移"));

    // One-group source: the old flow sends that group.
    await page.evaluate(() => { window.__routes["t-multi"].push({route_id: "route-conv-0000a2", conversation_id: "conv-0000a2", instance_id: "inst-飞书 A", instance_name: "飞书 A", endpoint_kind: "group_digital_human", display_name: "研发群"}); });
    await page.locator("#back-tasks").click().catch(() => undefined);
    await page.waitForSelector('[data-dialog="task"]', {timeout: 15000});
    await openDialog(page);
    assert.equal(await page.locator("#task-channel-handoff [data-handoff-source]").inputValue(), "");
    await page.locator("#task-channel-handoff [data-handoff-source]").selectOption("t-single");
    await page.locator("#task-form button.primary").click();
    await page.waitForFunction(() => !document.querySelector("#task-dialog")?.open);
    const single = await page.evaluate(() => window.__creates.at(-1));
    assert.equal(single.source_task_id, "t-single");
    assert.deepEqual(single.clone_channel_conversation_ids, ["conv-0000s1"]);
    assert.deepEqual(single.clone_channel_route_ids, ["route-conv-0000s1"]);

    // Without a source the request carries no handoff fields.
    await page.locator("#back-tasks").click().catch(() => undefined);
    await page.waitForSelector('[data-dialog="task"]', {timeout: 15000});
    await openDialog(page);
    await page.locator("#task-form button.primary").click();
    await page.waitForFunction(() => !document.querySelector("#task-dialog")?.open);
    const plain = await page.evaluate(() => window.__creates.at(-1));
    assert.equal("clone_channel" in plain || "source_task_id" in plain || "clone_channel_conversation_ids" in plain, false);

    assert.deepEqual(errors, []);
    await page.close();
    console.log(`channel handoff passed at ${label}px`);
  }

  const page = await browser.newPage({viewport: {width: 1280, height: 900}});
  await page.goto(`${url}?lang=en-US`, {waitUntil: "networkidle"});
  await page.waitForSelector(".task-card", {timeout: 15000});
  await openDialog(page);
  assert.match(await page.locator("#task-channel-handoff label").first().innerText(), /Continue channels from/);
  assert.equal(await page.locator("#task-channel-handoff [data-handoff-source] option").first().innerText(), "Don't continue");
  await page.locator("#task-channel-handoff [data-handoff-source]").selectOption("t-multi");
  assert.match((await targets(page))[2].label, /飞书 B · Group chat · 产品群/);
  await page.locator("#task-form button.primary").click();
  await page.waitForFunction(() => document.querySelector("#task-form [data-form-error]")?.textContent.includes("Check the channels to move to the new Task"));
  assert.match(await page.locator("[data-handoff-help]").innerText(), /Only the checked channels move/);
  await page.close();
  console.log("channel handoff passed in English");
} finally {
  await browser?.close();
  server.close();
}
