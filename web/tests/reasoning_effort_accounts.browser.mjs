// task-1093 behavior check in Chromium against the built bundle.
// 1. The Agent config effort select follows the selected Codex model: astra
//    offers max/ultra/persistent, sol stops at ultra, a model without a list
//    falls back to low..xhigh; a picked tier survives a switch when supported.
//    Fast follows the model's service tiers, and the dialog saves ultra.
// 2. An account refresh that finishes after the owner left the Models page
//    still reaches Create Task: the account list is not served from a stale
//    cache. A stale account whose refresh fails is not retried in a loop, and
//    Fast is not submitted for a model without a Fast tier (task-1094 review).
// 3. A refresh whose reload is still running when the owner opens Tasks does
//    not leave Tasks on the old account list; Create Task omits fast_mode for
//    a model without Fast.
// 4. Switching the model while the main Agent's Task PATCH runs does not
//    change the Fast field of the Agent PATCH that follows.
// 5. A Claude list read invalidated by a Codex refresh never writes its answer.
import assert from "node:assert/strict";
import {createServer} from "node:http";
import {readFile} from "node:fs/promises";
import {resolve} from "node:path";
import {pathToFileURL} from "node:url";

const root = resolve(import.meta.dirname, "../..");
const tools = process.env.AHA2_WEB_VALIDATION_DIR || resolve(root, ".tools/web-validation");
const {chromium} = await import(pathToFileURL(resolve(tools, "node_modules/playwright/index.mjs")));
const useInstalledBrowser = process.env.AHA2_PLAYWRIGHT_CHROMIUM === "1";

const TASK = {
  id: "t-effort", code: "task-001", title: "Effort work", original_request: "", current_goal: "", status: "active",
  project_id: "project-1", workspace_id: "workspace-1", collaboration_mode: "single", max_agents: 1,
  knowledge_policy: "disabled", skill_ids: [], mcp_server_ids: [],
  agent_capabilities: {workspace_read: false, task_create: false, clone_hardware: false},
  total_tokens: 0, created_at: "", updated_at: "",
};
const AGENT = {
  task_id: TASK.id, agent_id: "main", role: "main", status: "idle", title: "Main", backend: "codex",
  model_source: "official", account_mode: "managed", codex_account_id: "codex-1", wire_model: "gpt-6.3-astra",
  model_id: "", reasoning_effort: "persistent", filesystem: "workspace-write", approval: "never",
  proxy_enabled: false, fast_mode: true, runtime_config_valid: true, inherit_main: false, unread_count: 0,
  created_at: "", updated_at: "",
};

const bootstrap = `
window.__patches = [];
window.__accountReads = 0;
window.__accountVersion = 1;
window.__badPosts = 0;
window.__creates = [];
window.__holdProjects = false;
window.__claudeReads = 0;
window.__claudeHolds = [];
window.__holdClaude = false;
window.__holdTaskPatch = false;
window.confirm = () => true;
const json = (value, status = 200) => new Response(JSON.stringify(value), {status, headers: {"Content-Type": "application/json"}});
const TASK = ${JSON.stringify(TASK)};
const AGENT = ${JSON.stringify(AGENT)};
const now = new Date().toISOString();
const astra = {wire_model: "gpt-6.3-astra", display_name: "Astra", default_reasoning_effort: "xhigh",
  reasoning_efforts: ["low", "medium", "high", "xhigh", "max", "ultra", "persistent"],
  service_tiers: [{id: "priority", name: "Fast", description: "2x speed, increased usage"}]};
const sol = {wire_model: "gpt-6.2-sol", display_name: "Sol", default_reasoning_effort: "medium",
  reasoning_efforts: ["low", "medium", "high", "xhigh", "max", "ultra"], service_tiers: []};
const legacy = {wire_model: "gpt-legacy", display_name: "Legacy", default_reasoning_effort: "high"};
const nova = {wire_model: "gpt-6.4-nova", display_name: "Nova", reasoning_efforts: ["high", "max", "persistent"]};
const zen = {wire_model: "gpt-6.5-zen", display_name: "Zen", reasoning_efforts: ["xhigh", "ultra"]};
const account = () => ({id: "codex-1", label: "Managed Codex", status: "ready", credential_configured: true,
  usage_updated_at: now, models_updated_at: now,
  available_models: [astra, sol, legacy, ...(window.__accountVersion > 1 ? [nova] : []), ...(window.__accountVersion > 2 ? [zen] : [])]});
const WORKSPACE = {id: "workspace-1", project_id: "project-1", name: "WS One", root_path: "/tmp/ws", transport: "native",
  health: "ready", read_only: false, capabilities: {codex: {status: "ready", auth_status: "logged_in"}}};
window.fetch = async (input, init = {}) => {
  const url = new URL(typeof input === "string" ? input : input.url, location.origin);
  const path = url.pathname;
  const method = (init.method || "GET").toUpperCase();
  if (path === "/api/v1/auth/status") return json({authenticated: true, csrf_token: "csrf", owner: {id: "owner-1", username: "owner"}});
  if (path === "/api/v1/settings/general") return json({ok: true, general: {language: "zh-CN"}});
  if (path === "/api/v1/assistant") return json({assistant: {character: "none", enabled: false}, messages: [], models: [], tools: []});
  if (path === "/api/v1/tasks" && method === "GET") return json({tasks: [TASK], has_more: false, counts: {}});
  if (path === "/api/v1/projects" && window.__holdProjects) {
    // Holds one core reload (the one accountsChanged() starts) open.
    window.__holdProjects = false;
    await new Promise(resolve => { window.__releaseProjects = resolve; });
  }
  if (path === "/api/v1/tasks" && method === "POST") {
    window.__creates.push(JSON.parse(init.body || "{}"));
    return json({task: TASK});
  }
  if (path === "/api/v1/projects") return json({projects: [{id: "project-1", name: "Project One", project_type: "folder", channel_retired: false, knowledge_policy: "enabled"}], has_more: false});
  if (path === "/api/v1/workspaces") return json({workspaces: [WORKSPACE]});
  if (path === "/api/v1/models") return json({models: []});
  if (path === "/api/v1/providers") return json({providers: []});
  if (path === "/api/v1/env-groups") return json({env_groups: []});
  if (path === "/api/v1/codex-accounts") {
    window.__accountReads++;
    // codex-bad has expired credentials: its refresh fails early and leaves
    // the old timestamps, so it looks stale on every render.
    return json({accounts: [account(), {id: "codex-bad", label: "Expired Codex", status: "ready", credential_configured: true,
      usage_updated_at: "2020-01-01T00:00:00Z", models_updated_at: "2020-01-01T00:00:00Z", available_models: []}]});
  }
  if (path === "/api/v1/codex-accounts/codex-bad/refresh" && method === "POST") {
    window.__badPosts++;
    return json({error: "refresh_failed", message: "凭据已失效"}, 502);
  }
  if (path === "/api/v1/codex-accounts/codex-1/refresh" && method === "POST") {
    await new Promise(resolve => { window.__releaseRefresh = resolve; });
    window.__releaseRefresh = null;
    window.__accountVersion++;
    return json({account: account()});
  }
  if (path === "/api/v1/claude-accounts") {
    // Each read answers with its own number, so a late old answer is visible.
    const n = ++window.__claudeReads;
    if (window.__holdClaude) await new Promise(resolve => window.__claudeHolds.push(resolve));
    return json({accounts: [{id: "claude-1", label: "Claude read " + n, email: "c@example.test", status: "ready", credential_configured: true}]});
  }
  if (path === "/api/v1/claude-accounts/claude-1/refresh" && method === "POST") {
    return json({account: {id: "claude-1", label: "Claude", status: "ready", credential_configured: true}});
  }
  if (path === "/api/v1/tasks/" + TASK.id && method === "PATCH") {
    if (window.__holdTaskPatch) await new Promise(resolve => { window.__releaseTaskPatch = resolve; });
    return json({task: TASK});
  }
  if (path === "/api/v1/agy-accounts") return json({accounts: [], local_login: null});
  if (path.includes("/conversation")) return json({conversation: {items: [], has_more: false, next_before: 0, latest_sequence: 0}});
  if (path === "/api/v1/tasks/" + TASK.id && method === "GET") return json({task: {...TASK}, turns: [], agents: [{...AGENT}], latest_round: null, hardware: [], memory: {}});
  if (path === "/api/v1/tasks/" + TASK.id + "/channel-routes") return json({destinations: [], route: null, contacts: [], members: []});
  if (path === "/api/v1/tasks/" + TASK.id + "/agents/main" && method === "PATCH") {
    const body = JSON.parse(init.body || "{}");
    window.__patches.push(body);
    Object.assign(AGENT, body);
    return json({agent: AGENT});
  }
  return json({});
};
window.EventSource = class { constructor() {} close() {} addEventListener() {} };
sessionStorage.setItem("aha2.navigation", JSON.stringify({view: "tasks"}));
`;

const html = `<!doctype html><html><head><meta charset="utf-8"><link rel="stylesheet" href="/styles.css"></head><body><main id="app"></main><script type="module" src="/fixture.js"></script><script type="module" src="/app.js"></script></body></html>`;
const server = createServer(async (request, response) => {
  const name = new URL(request.url, "http://localhost").pathname;
  try {
    if (name === "/" || name === "/index.html") {
      response.setHeader("Content-Type", "text/html");
      response.end(html);
    } else if (name === "/fixture.js") {
      response.setHeader("Content-Type", "text/javascript");
      response.end(bootstrap);
    } else {
      if (!/^\/[a-z0-9_]+\.(?:js|css)$/.test(name)) { response.writeHead(404).end(); return; }
      response.setHeader("Content-Type", name.endsWith(".css") ? "text/css" : "text/javascript");
      response.end(await readFile(resolve(root, "web/build", name.slice(1))));
    }
  } catch { response.writeHead(404).end(); }
});
await new Promise(resolve => server.listen(0, "127.0.0.1", resolve));
const url = `http://127.0.0.1:${server.address().port}`;
let browser;
try {
  if (useInstalledBrowser) {
    browser = await chromium.launch({headless: true});
  } else {
    const {default: binary} = await import(pathToFileURL(resolve(tools, "node_modules/@sparticuz/chromium/build/index.js")));
    browser = await chromium.launch({executablePath: await binary.executablePath(), args: binary.args, headless: true});
  }
  const page = await browser.newPage({viewport: {width: 1280, height: 1000}});
  const errors = [];
  page.on("pageerror", error => errors.push(error.stack || error.message));
  await page.goto(url, {waitUntil: "networkidle"});
  await page.waitForSelector(".task-card", {timeout: 15000});
  await page.locator(`.task-card[data-task="${TASK.id}"]`).click();
  await page.waitForSelector('[data-agent-config="main"]', {timeout: 10000});
  await page.locator('[data-agent-config="main"]').click();
  await page.waitForSelector("#agent-config-dialog[open]", {timeout: 5000});

  const effort = page.locator("#agent-config-effort");
  const effortValues = () => effort.locator("option").evaluateAll(items => items.map(item => item.value));
  const fastRow = page.locator("#agent-config-fast-mode-row");
  const fastInput = fastRow.locator('input[name="fast_mode"]');
  const wire = page.locator("#agent-config-wire-model");

  // Stored astra + persistent: every declared tier is offered and kept.
  assert.equal(await wire.inputValue(), "gpt-6.3-astra");
  assert.deepEqual(await effortValues(), ["low", "medium", "high", "xhigh", "max", "ultra", "persistent"]);
  assert.equal(await effort.inputValue(), "persistent");
  assert.equal(await page.locator("#agent-config-fast-fold").isHidden(), false);
  assert.equal(await fastInput.isDisabled(), false);
  assert.equal(await fastInput.isChecked(), true);
  assert.equal(await fastRow.locator("[data-fast-mode-help]").textContent(), "2x speed, increased usage（仅对 Codex 生效）");

  // Sol has no persistent: land on Sol's default. Sol has no Fast tier.
  await wire.selectOption("gpt-6.2-sol");
  assert.deepEqual(await effortValues(), ["low", "medium", "high", "xhigh", "max", "ultra"]);
  assert.equal(await effort.inputValue(), "medium");
  assert.equal(await page.locator("#agent-config-fast-fold").isHidden(), true);
  assert.equal(await fastInput.isDisabled(), true, "a model without Fast still submits fast_mode");
  assert.equal(await fastInput.isChecked(), true, "hiding Fast lost the stored switch");

  // A picked tier survives a switch to a model that also has it.
  await effort.selectOption("ultra");
  await wire.selectOption("gpt-6.3-astra");
  assert.equal(await effort.inputValue(), "ultra");
  assert.equal(await fastInput.isDisabled(), false);

  // A model without a list falls back to low..xhigh and its own default.
  await wire.selectOption("gpt-legacy");
  assert.deepEqual(await effortValues(), ["low", "medium", "high", "xhigh"]);
  assert.equal(await effort.inputValue(), "high");
  assert.equal(await fastRow.locator("[data-fast-mode-help]").textContent(), "更快，但按更高费率计费。仅对 Codex 生效。");

  // Saving astra + ultra passes the front-end check and reaches the server.
  await wire.selectOption("gpt-6.3-astra");
  await effort.selectOption("ultra");
  await page.locator("#agent-config-form button.primary").click();
  await page.waitForFunction(() => window.__patches.length === 1, null, {timeout: 5000});
  const patch = await page.evaluate(() => window.__patches[0]);
  assert.equal(patch.reasoning_effort, "ultra");
  assert.equal(patch.wire_model, "gpt-6.3-astra");
  assert.equal(patch.fast_mode, true);
  await page.waitForFunction(() => !document.querySelector("#agent-config-dialog")?.open, null, {timeout: 5000});

  // M6: the stored Fast choice is not submitted for a model without Fast, and
  // the summary says so.
  await page.locator('[data-agent-config="main"]').click();
  await page.waitForSelector("#agent-config-dialog[open]", {timeout: 5000});
  assert.equal(await fastInput.isChecked(), true);
  assert.match(await page.locator("#agent-config-advanced-summary").textContent(), /Fast 开/);
  await wire.selectOption("gpt-6.2-sol");
  assert.match(await page.locator("#agent-config-advanced-summary").textContent(), /Fast 关/);
  assert.equal(await effort.inputValue(), "ultra", "sol also has ultra");
  await page.locator("#agent-config-form button.primary").click();
  await page.waitForFunction(() => window.__patches.length === 2, null, {timeout: 5000});
  const solPatch = await page.evaluate(() => window.__patches[1]);
  assert.equal(solPatch.wire_model, "gpt-6.2-sol");
  assert.ok(!("fast_mode" in solPatch), `a disabled Fast switch still sent fast_mode: ${JSON.stringify(solPatch)}`);
  assert.equal(solPatch.reasoning_effort, "ultra");
  await page.waitForFunction(() => !document.querySelector("#agent-config-dialog")?.open, null, {timeout: 5000});

  // 2. Refresh the account on the Models page, leave before it answers.
  await page.locator('nav [data-view="models"], [data-view="models"]').first().click();
  await page.waitForSelector('[data-refresh-codex-account="codex-1"]', {timeout: 10000});
  await page.locator('[data-refresh-codex-account="codex-1"]').click();
  await page.waitForFunction(() => typeof window.__releaseRefresh === "function", null, {timeout: 5000});
  await page.locator('[data-view="knowledge"]').first().click();
  await page.waitForFunction(() => document.querySelector('[data-view="knowledge"]')?.classList.contains("active"), null, {timeout: 5000});
  const readsBefore = await page.evaluate(() => window.__accountReads);
  await page.evaluate(() => window.__releaseRefresh());
  await page.waitForTimeout(300);

  // M1: the expired account was auto-refreshed once on the first Models visit.
  // Its failure must not start a retry loop across re-renders or revisits.
  await page.locator('[data-view="models"]').first().click();
  await page.waitForSelector('[data-refresh-codex-account="codex-bad"]', {timeout: 10000});
  await page.waitForTimeout(800);
  await page.locator('[data-view="knowledge"]').first().click();
  await page.locator('[data-view="models"]').first().click();
  await page.waitForSelector('[data-refresh-codex-account="codex-bad"]', {timeout: 10000});
  await page.waitForTimeout(800);
  assert.equal(await page.evaluate(() => window.__badPosts), 1, "a failed stale refresh was retried on re-render");

  await page.locator('[data-view="tasks"]').first().click();
  await page.waitForSelector('[data-dialog="task"]', {timeout: 10000});
  await page.waitForFunction(before => window.__accountReads > before, readsBefore, {timeout: 5000})
    .catch(() => { throw new Error("the Tasks view served the account list cached before the refresh"); });
  await page.locator('[data-dialog="task"]').click();
  await page.waitForSelector("#task-dialog[open]", {timeout: 5000});
  await page.selectOption("#task-backend", "codex");
  await page.selectOption("#task-model-source", "official");
  await page.selectOption("#task-account", "managed:codex-1");
  const taskWire = await page.locator("#task-wire-model option").evaluateAll(items => items.map(item => item.value));
  assert.ok(taskWire.includes("gpt-6.4-nova"), `Create Task still lists the pre-refresh models: ${taskWire.join(", ")}`);
  await page.selectOption("#task-wire-model", "gpt-6.4-nova");
  assert.deepEqual(await page.locator("#task-effort option").evaluateAll(items => items.map(item => item.value)), ["high", "max", "persistent"]);
  assert.equal(await page.locator("#task-effort").inputValue(), "high");
  await page.locator("#task-dialog [data-close]").first().click();
  await page.waitForFunction(() => !document.querySelector("#task-dialog")?.open, null, {timeout: 5000});

  // 3. M2: the refresh finishes on a view without account lists and the owner
  // moves to Tasks while accountsChanged() is still reloading. The account
  // list must be read again there, not served from the pre-refresh cache.
  await page.locator('[data-view="models"]').first().click();
  await page.waitForSelector('[data-refresh-codex-account="codex-1"]', {timeout: 10000});
  await page.locator('[data-refresh-codex-account="codex-1"]').click();
  await page.waitForFunction(() => typeof window.__releaseRefresh === "function", null, {timeout: 5000});
  await page.locator('[data-view="knowledge"]').first().click();
  await page.waitForFunction(() => document.querySelector('[data-view="knowledge"]')?.classList.contains("active"), null, {timeout: 5000});
  await page.evaluate(() => { window.__holdProjects = true; window.__releaseRefresh(); });
  await page.waitForFunction(() => typeof window.__releaseProjects === "function", null, {timeout: 5000});
  const readsMidReload = await page.evaluate(() => window.__accountReads);
  await page.locator('[data-view="tasks"]').first().click();
  await page.waitForSelector('[data-dialog="task"]', {timeout: 10000});
  await page.waitForFunction(before => window.__accountReads > before, readsMidReload, {timeout: 5000})
    .catch(() => { throw new Error("Tasks reused the account list cached before a refresh whose reload was still running"); });
  await page.evaluate(() => window.__releaseProjects());
  await page.waitForTimeout(300);
  await page.locator('[data-dialog="task"]').click();
  await page.waitForSelector("#task-dialog[open]", {timeout: 5000});
  await page.selectOption("#task-backend", "codex");
  await page.selectOption("#task-model-source", "official");
  await page.selectOption("#task-account", "managed:codex-1");
  const zenWire = await page.locator("#task-wire-model option").evaluateAll(items => items.map(item => item.value));
  assert.ok(zenWire.includes("gpt-6.5-zen"), `Create Task missed the model the second refresh added: ${zenWire.join(", ")}`);

  // M6: Create Task with a model without Fast sends no fast_mode at all.
  await page.selectOption("#task-wire-model", "gpt-6.2-sol");
  assert.equal(await page.locator('#task-fast-mode-row input[name="fast_mode"]').isDisabled(), true);
  await page.fill('#task-dialog [name="title"]', "Fast omitted");
  await page.fill('#task-dialog [name="request"]', "check the payload");
  await page.locator("#task-form button.primary").click();
  await page.waitForFunction(() => window.__creates.length === 1, null, {timeout: 5000})
    .catch(async () => { throw new Error(`Create Task did not submit: ${await page.locator(".message, [role=alert]").allTextContents()}`); });
  const created = await page.evaluate(() => window.__creates[0]);
  assert.equal(created.wire_model, "gpt-6.2-sol");
  assert.ok(!("fast_mode" in created), `Create Task sent fast_mode for a model without Fast: ${JSON.stringify(created)}`);

  // 4. M6: the main Agent save PATCHes the Task first. Switching the model
  // while that PATCH runs must not change the Fast field of the Agent PATCH:
  // it is read with the rest of the form when the owner pressed Save.
  // Start from a fresh page: the stub's Create Task answer leaves the task
  // dialog in an odd state, and steps 4 and 5 do not depend on steps 1-3.
  await page.reload({waitUntil: "networkidle"});
  await page.waitForSelector(".task-card", {timeout: 15000});
  await page.locator(`.task-card[data-task="${TASK.id}"]`).click();
  await page.waitForSelector('[data-agent-config="main"]', {timeout: 10000});
  await page.locator('[data-agent-config="main"]').click();
  await page.waitForSelector("#agent-config-dialog[open]", {timeout: 5000});
  await wire.selectOption("gpt-6.2-sol");
  assert.equal(await fastInput.isDisabled(), true);
  const patchesBefore = await page.evaluate(() => window.__patches.length);
  await page.evaluate(() => { window.__holdTaskPatch = true; });
  await page.locator("#agent-config-form button.primary").click();
  await page.waitForFunction(() => typeof window.__releaseTaskPatch === "function", null, {timeout: 5000});
  await wire.selectOption("gpt-6.3-astra");
  assert.equal(await fastInput.isDisabled(), false);
  assert.equal(await fastInput.isChecked(), true);
  await page.evaluate(() => { window.__holdTaskPatch = false; window.__releaseTaskPatch(); });
  await page.waitForFunction(before => window.__patches.length === before + 1, patchesBefore, {timeout: 5000});
  const racedPatch = await page.evaluate(() => window.__patches.at(-1));
  assert.equal(racedPatch.wire_model, "gpt-6.2-sol", "the Agent PATCH should carry the model chosen at Save");
  assert.ok(!("fast_mode" in racedPatch), `a model switch during the Task PATCH leaked Fast into the Agent PATCH: ${JSON.stringify(racedPatch)}`);
  await page.waitForFunction(() => !document.querySelector("#agent-config-dialog")?.open, null, {timeout: 5000});

  // 5. M2: a Claude list read started by the Claude panel's refresh is
  // invalidated by a Codex refresh; its late answer must not land.
  await page.locator('[data-view="models"]').first().click();
  await page.waitForSelector('#claude-accounts [data-claude="refresh"]', {timeout: 10000});
  const shownClaude = async () => (await page.locator("#claude-accounts [data-claude-id]").first().textContent()) || "";
  assert.match(await shownClaude(), /Claude read \d+/, "the Claude account row did not render");
  await page.evaluate(() => { window.__holdClaude = true; });
  const heldRead = await page.evaluate(() => window.__claudeReads + 1);
  await page.locator('#claude-accounts [data-claude="refresh"]').click();
  await page.waitForFunction(() => window.__claudeHolds.length === 1, null, {timeout: 5000});
  await page.locator('[data-refresh-codex-account="codex-1"]').click();
  await page.waitForFunction(() => typeof window.__releaseRefresh === "function", null, {timeout: 5000});
  await page.evaluate(() => window.__releaseRefresh());
  // accountsChanged() invalidates the held read and queues a fresh one.
  await page.waitForFunction(() => window.__claudeReads > window.__claudeHolds.length && window.__claudeHolds.length >= 1, null, {timeout: 5000});
  await page.waitForTimeout(200);
  await page.evaluate(() => window.__claudeHolds.shift()());
  await page.waitForFunction(() => window.__claudeHolds.length >= 1, null, {timeout: 5000});
  await page.waitForTimeout(300);
  const midLabel = await shownClaude();
  assert.ok(!midLabel.includes(`Claude read ${heldRead}`), `the invalidated Claude read wrote its answer: ${midLabel}`);
  await page.evaluate(() => { window.__holdClaude = false; while (window.__claudeHolds.length) window.__claudeHolds.shift()(); });
  await page.waitForFunction(held => {
    const text = document.querySelector("#claude-accounts [data-claude-id]")?.textContent || "";
    return Number(text.match(/Claude read (\d+)/)?.[1] || 0) > held;
  }, heldRead, {timeout: 5000}).catch(async () => { throw new Error(`the fresh Claude read never showed: ${await shownClaude()}`); });

  assert.deepEqual(errors, [], "the page threw while being driven");

  console.log("Verified model-driven reasoning tiers, Fast per model, and account refresh reaching Create Task in Chromium");
} finally {
  await browser?.close();
  server.close();
}
