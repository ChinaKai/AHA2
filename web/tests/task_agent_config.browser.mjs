// Behavior-level verification for the Task detail Agent config dialog.
// The unit tests pin the shared markup and helpers; this harness drives the
// real built bundle so unsaved-close, cancel, and save are exercised against
// actual event handlers and PATCH requests.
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
  id: "t-active",
  code: "task-001",
  title: "Running work",
  original_request: "",
  current_goal: "",
  status: "active",
  project_id: "project-1",
  workspace_id: "workspace-1",
  collaboration_mode: "single",
  max_agents: 2,
  knowledge_policy: "disabled",
  skill_ids: ["vault-skill:project:project-1:beta"],
  mcp_server_ids: [],
  agent_capabilities: {workspace_read: false, task_create: false, clone_hardware: false},
  total_tokens: 0,
  created_at: "",
  updated_at: "",
};
const AGENT = {
  task_id: "t-active",
  agent_id: "main",
  role: "main",
  status: "idle",
  title: "Main",
  backend: "codex",
  model_source: "provider",
  model_id: "model-1",
  model_name: "Stub model",
  wire_model: "stub",
  codex_account_id: "",
  reasoning_effort: "high",
  stream_idle_timeout_ms: 180000,
  stream_max_retries: 3,
  filesystem: "read-only",
  approval: "auto",
  proxy_enabled: true,
  fast_mode: false,
  runtime_config_valid: true,
  inherit_main: false,
  unread_count: 0,
  created_at: "",
  updated_at: "",
};
// The Agent config picker reads vault packages only. The legacy rows stay in
// the stub so the test can prove they are not merged back into the picker.
const SKILLS = [
  {id: "skill-a", name: "Alpha skill", scope: "global", description: "first", enabled: true, status: "active"},
  {id: "skill-b", name: "Beta skill", scope: "project", project_id: "project-1", description: "second", enabled: true, status: "active"},
];
const VAULT_SKILLS = [
  {key: "vault-skill:global:alpha", id: "vs-alpha", slug: "alpha", name: "Alpha skill", scope: "global", library: "全局", description: "first", file_count: 1, files: ["SKILL.md"], relative_path: "skills/alpha", absolute_path: "/vault/skills/alpha", open_path: "/vault/skills/alpha", source: "vault", auto_attach: false, auto_attach_effective: false, auto_attach_confirmed: false, can_update: true, project_bound: true},
  {key: "vault-skill:project:project-1:beta", id: "vs-beta", slug: "beta", name: "Beta skill", scope: "project", project_id: "project-1", library: "Project One", description: "second", file_count: 1, files: ["SKILL.md"], relative_path: "projects/project-1/skills/beta", absolute_path: "/vault/projects/project-1/skills/beta", open_path: "/vault/projects/project-1/skills/beta", source: "vault", auto_attach: false, auto_attach_effective: false, auto_attach_confirmed: false, can_update: true, project_bound: true},
];
const MCP = {
  id: "mcp-1",
  name: "Tools",
  description: "Tool set",
  transport: "http",
  enabled: true,
  builtin: false,
  auto_inject: false,
  created_at: "",
  updated_at: "",
};

const bootstrap = `
window.__patches = [];
window.__creates = [];
window.__detectCalls = 0;
window.__confirms = [];
window.__confirmAnswer = false;
window.confirm = message => {
  window.__confirms.push(String(message));
  return Boolean(window.__confirmAnswer);
};
const json = (value, status = 200) => new Response(JSON.stringify(value), {status, headers: {"Content-Type": "application/json"}});
const TASK = ${JSON.stringify(TASK)};
if (sessionStorage.getItem("fixture.readOnly") === "true") {
  Object.assign(TASK, {read_only: true, read_only_reason: "remote_device", owner_device_id: "device-remote"});
}
const AGENT = {...${JSON.stringify(AGENT)}, ...JSON.parse(sessionStorage.getItem("fixture.agent") || "{}")};
const accountsUnavailable = sessionStorage.getItem("fixture.managedAccountsUnavailable") === "true";
const agy = sessionStorage.getItem("fixture.agyUnavailable")
  ? {status: "execution_failed", error: "Workspace 主机上的 agy 登录已失效，请刷新。"}
  : {status: "ready", version: "1.5.20", current_model_id: "current-id", model_ids: ["current-id", "selected-id"]};
const claude = {status: "ready", auth_status: "logged_in", models: [{wire_model: "default", display_name: "Claude default"}]};
const WORKSPACE = {id: "workspace-1", project_id: "project-1", name: "WS One", root_path: "/tmp/ws", transport: "native", health: "ready", read_only: false, capabilities: {codex: {status: "ready"}, agy, claude}};
const SECOND_WORKSPACE = {...WORKSPACE, id: "workspace-2", name: "WS Two", root_path: "/tmp/ws-two",
  capabilities: {...WORKSPACE.capabilities, claude: {status: "ready"}}};
const SKILLS = ${JSON.stringify(SKILLS)};
const VAULT_SKILLS = ${JSON.stringify(VAULT_SKILLS)};
const MCP = ${JSON.stringify(MCP)};
const detail = () => ({
  task: {...TASK},
  turns: sessionStorage.getItem("fixture.running")
    ? [{id: "turn-running", task_id: TASK.id, agent_id: "main", sequence: 1, status: "running"}] : [],
  agents: [{...AGENT}],
  latest_round: null,
  hardware: [],
  memory: {},
});
window.fetch = async (input, init = {}) => {
  const url = new URL(typeof input === "string" ? input : input.url, location.origin);
  const path = url.pathname;
  const method = (init.method || "GET").toUpperCase();
  if (path === "/api/v1/auth/status") return json({authenticated: true, csrf_token: "csrf", owner: {id: "owner-1", username: "owner"}});
  if (path === "/api/v1/settings/general") return json({ok: true, general: {language: "zh-CN"}});
  if (path === "/api/v1/assistant") return json({assistant: {character: "gugugaga", name: "AHA", nickname: "AHA", enabled: true}, messages: [], models: [], tools: []});
  if (path === "/api/v1/tasks" && method === "GET") return json({tasks: [TASK], has_more: false, counts: {}});
  if (path === "/api/v1/tasks" && method === "POST") {
    window.__creates.push(JSON.parse(init.body || "{}"));
    return json({task: {...TASK, status: "draft"}});
  }
  if (path === "/api/v1/projects") return json({projects: [{id: "project-1", name: "Project One", project_type: "folder", channel_retired: false, knowledge_policy: "enabled"}], has_more: false});
  if (path === "/api/v1/workspaces") return json({workspaces: [WORKSPACE, SECOND_WORKSPACE]});
  if (method === "POST" && path.startsWith("/api/v1/workspaces/") && path.endsWith("/detect")) {
    window.__detectCalls++;
    const workspace = path.includes("/workspace-2/") ? SECOND_WORKSPACE : WORKSPACE;
    workspace.capabilities.claude = claude;
    return json({workspace});
  }
  if (path === "/api/v1/skills") return json({skills: SKILLS});
  if (path === "/api/v1/knowledge-vault/skills") return json({ok: true, enabled: true, index_ready: true, runtime_read: true, bound_project_ids: ["project-1"], skills: VAULT_SKILLS});
  if (path === "/api/v1/mcp-servers") return json({servers: [MCP]});
  if (path === "/api/v1/models") return json({models: [{id: "model-1", display_name: "Stub model", provider_id: "provider-1", source: "provider", backend: "codex", wire_model: "stub", default_env_group_id: "env-1", created_at: new Date().toISOString(), updated_at: new Date().toISOString()}]});
  if (path === "/api/v1/providers") return json({providers: [{id: "provider-1", name: "Provider", auth_style: "none"}]});
  if (path === "/api/v1/env-groups") return json({env_groups: [{id: "env-1", name: "Env", provider_id: "provider-1", backend: "stub", revision: 1, environment: {}, secret_refs: {}}]});
  if (path === "/api/v1/codex-accounts") return json({accounts: [{id: "codex-1", label: "Managed Codex", status: accountsUnavailable ? "disabled" : "ready", credential_configured: true, available_models: [{wire_model: "managed-model", display_name: "Managed model"}]}]});
  if (path === "/api/v1/agy-accounts") return json({accounts: [{id: "agy-1", label: "Managed agy", email: "user@example.test", credential_configured: !accountsUnavailable}]});
  if (path.includes("/conversation")) return json({conversation: {items: [], has_more: false, next_before: 0, latest_sequence: 0}});
  if (path === "/api/v1/tasks/t-active" && method === "GET") return json(detail());
  if (path === "/api/v1/tasks/t-active/channel-routes" && method === "GET") return json({destinations: [], route: null, contacts: [], members: []});
  if (path === "/api/v1/tasks/t-active" && method === "PATCH") {
    const body = JSON.parse(init.body || "{}");
    window.__patches.push({method, path, body});
    return json({task: {...TASK, ...body}});
  }
  if (path === "/api/v1/tasks/t-active/agents/main" && method === "PATCH") {
    const body = JSON.parse(init.body || "{}");
    window.__patches.push({method, path, body});
    Object.assign(AGENT, body);
    sessionStorage.setItem("fixture.agent", JSON.stringify(AGENT));
    return json({agent: AGENT});
  }
  if (path.startsWith("/api/v1/")) return json({});
  return json({});
};
window.EventSource = class { constructor() {} close() {} addEventListener() {} };
sessionStorage.setItem("aha2.navigation", JSON.stringify(TASK.read_only
  ? {view: "tasks", taskID: TASK.id, task: TASK, agentID: "main"}
  : {view: "tasks"}));
`;

const html = `<!doctype html><html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="stylesheet" href="/styles.css"></head><body><main id="app"></main><script type="module" src="/fixture.js"></script><script type="module" src="/app.js"></script></body></html>`;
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
  await page.locator('.task-card[data-task="t-active"]').click();
  await page.waitForSelector('[data-agent-config="main"]', {timeout: 10000});

  const openDialog = async () => {
    await page.locator('[data-agent-config="main"]').click();
    await page.waitForSelector("#agent-config-dialog[open]", {timeout: 5000});
  };
  const patches = () => page.evaluate(() => window.__patches);
  const confirms = () => page.evaluate(() => window.__confirms);
  const isOpen = () => page.locator("#agent-config-dialog").evaluate(dialog => dialog.open);
  const detectCalls = () => page.evaluate(() => window.__detectCalls);
  const assertCachedClaude = async prefix => {
    assert.equal(await detectCalls(), 0, `${prefix} automatically detected the Workspace`);
    const model = page.locator(`#${prefix}-claude-native-model`);
    assert.equal(await model.isEnabled(), true, `${prefix} did not enable the cached Claude model`);
    assert.equal(await model.inputValue(), "default");
    assert.equal(await model.locator("option:checked").textContent(), "Claude default");
    assert.match(await page.locator(`#${prefix}-claude-native-help`).textContent(), /最近一次检测结果.*刷新状态/);
  };

  // 1. An edit followed by Esc asks first. Dismissing keeps the dialog and its
  //    edit in place and still writes nothing.
  await openDialog();
  assert.equal(await page.locator("#agent-config-capabilities-fold").count(), 0, "the project-level authorization module is still rendered");
  assert.equal(await page.locator('#agent-config-form input[name="cap_workspace_read"]').count(), 0, "the capability checkboxes are still rendered");
  await page.selectOption("#agent-config-effort", "low");
  await page.evaluate(() => { window.__confirmAnswer = false; });
  await page.keyboard.press("Escape");
  await page.waitForTimeout(100);
  assert.equal(await isOpen(), true, "rejecting the unsaved prompt closed the dialog");
  assert.equal((await confirms()).length, 1, "Esc did not ask before discarding edits");
  assert.match((await confirms())[0], /Agent 配置尚未保存/);
  assert.equal(await page.locator("#agent-config-effort").inputValue(), "low", "the rejected close lost the edit");
  assert.deepEqual(await patches(), [], "rejecting the unsaved prompt wrote config");

  // 2. Accepting the same prompt closes the dialog without writing.
  await page.evaluate(() => { window.__confirmAnswer = true; });
  await page.keyboard.press("Escape");
  await page.waitForFunction(() => !document.querySelector("#agent-config-dialog")?.open, null, {timeout: 5000});
  assert.equal((await confirms()).length, 2, "accepting the prompt did not use the same guard");
  assert.deepEqual(await patches(), [], "discarding unsaved config wrote PATCH requests");

  // 3. Reopening and cancelling without another edit asks nothing and writes
  //    nothing. The dialog baselines itself on open, not on page load.
  await openDialog();
  await page.locator("#agent-config-dialog .agent-config-actions [data-close]").click();
  await page.waitForFunction(() => !document.querySelector("#agent-config-dialog")?.open, null, {timeout: 5000});
  assert.equal((await confirms()).length, 2, "a clean cancel asked about unsaved changes");
  assert.deepEqual(await patches(), [], "a clean cancel wrote config");

  // 4. Saving sends the task-level and agent-level PATCH payloads in order,
  //    then closes the dialog.
  await openDialog();
  await page.selectOption("#agent-config-effort", "medium");
  await page.selectOption('#agent-config-form select[name="collaboration_mode"]', "auto");
  await page.fill('#agent-config-form input[name="max_agents"]', "3");
  await page.selectOption('#agent-config-form select[name="knowledge_policy"]', "enabled");
  await page.locator("#agent-config-skills-fold summary").click();
  const offeredSkills = await page.locator('#agent-config-skills-fold input[name="skill_ids"]').evaluateAll(nodes => nodes.map(node => node.value));
  assert.deepEqual(offeredSkills.sort(), ["vault-skill:global:alpha", "vault-skill:project:project-1:beta"], `agent config picker is not vault-only: ${offeredSkills}`);
  await page.locator('#agent-config-skills-fold input[value="vault-skill:global:alpha"]').setChecked(true);
  await page.locator('#agent-config-skills-fold input[value="vault-skill:project:project-1:beta"]').setChecked(false);
  await page.locator("#agent-config-mcp-fold summary").click();
  await page.locator('#agent-config-mcp-fold input[value="mcp-1"]').setChecked(true);
  await page.locator("#agent-config-fast-fold summary").click();
  await page.locator('#agent-config-fast-mode-row input[name="fast_mode"]').setChecked(true);
  await page.locator("#agent-config-form button.primary").click();
  await page.waitForFunction(() => window.__patches.length === 2, null, {timeout: 8000});
  await page.waitForFunction(() => !document.querySelector("#agent-config-dialog")?.open, null, {timeout: 5000});
  const saved = await patches();
  assert.deepEqual(saved.map(call => call.path), ["/api/v1/tasks/t-active", "/api/v1/tasks/t-active/agents/main"]);
  assert.deepEqual(saved.map(call => call.method), ["PATCH", "PATCH"]);
  assert.deepEqual(saved[0].body.skill_ids.sort(), ["vault-skill:global:alpha"], "task Skills were not saved");
  assert.deepEqual(saved[0].body.mcp_server_ids, ["mcp-1"], "task MCP tools were not saved");
  assert.equal(saved[0].body.collaboration_mode, "auto", "collaboration mode was not saved");
  assert.equal(saved[0].body.max_agents, 3, "max agents was not saved");
  assert.equal(saved[0].body.knowledge_policy, "enabled", "knowledge policy was not saved");
  assert.equal("agent_capabilities" in saved[0].body, false, "the Agent config PATCH still carries capability grants");
  assert.equal(saved[1].body.inherit_main, false);
  assert.equal(saved[1].body.backend, "codex");
  assert.equal(saved[1].body.reasoning_effort, "medium", "reasoning effort was not saved");
  assert.equal(saved[1].body.fast_mode, true, "Fast mode was not saved");
  assert.equal(saved[1].body.filesystem, "read-only");
  assert.equal((await confirms()).length, 2, "saving should not ask about unsaved changes");

  const runtime = ({backend, model_source, wire_model}) => ({backend, model_source, wire_model});
  const agyRuntime = wire_model => ({backend: "agy", model_source: "agy_native", wire_model});
  await openDialog();
  assert.equal(await page.locator("#agent-config-effort").isVisible(), true);
  await page.selectOption("#agent-config-backend", "agy");
  assert.equal(await page.locator("#agent-config-effort").isVisible(), false);
  assert.equal(await page.locator("#agent-config-effort").isDisabled(), true);
  await page.selectOption("#agent-config-backend", "codex");
  assert.equal(await page.locator("#agent-config-effort").isVisible(), true);
  assert.equal(await page.locator("#agent-config-effort").inputValue(), "medium");
  await page.selectOption("#agent-config-backend", "agy");
  assert.equal(await page.locator("#agent-config-model-source").inputValue(), "agy_native");
  assert.equal(await page.locator("#agent-config-agy-native-model").inputValue(), "default");
  await page.selectOption("#agent-config-agy-native-model", "selected-id");
  await page.locator("#agent-config-form button.primary").click();
  await page.waitForFunction(() => window.__patches.length === 4);
  await page.waitForFunction(() => !document.querySelector("#agent-config-dialog")?.open);
  assert.deepEqual(runtime((await patches()).at(-1).body), agyRuntime("selected-id"));
  await openDialog();
  assert.equal(await page.locator("#agent-config-agy-native-model").inputValue(), "selected-id");
  await page.locator("#agent-config-dialog .agent-config-actions [data-close]").click();
  assert.equal(await detectCalls(), 0);

  await page.locator("#back-tasks").click();
  await page.locator('[data-dialog="task"]').click();
  await page.fill('#task-form input[name="title"]', "Create agy Task");
  await page.fill('#task-form textarea[name="request"]', "Use the current CLI model");
  const accountOptions = prefix => page.locator(`#${prefix}-account option`).evaluateAll(options => options.map(item => item.value));
  assert.equal(await page.locator("#task-account").isVisible(), false);
  await page.selectOption("#task-model-source", "official");
  assert.deepEqual(await accountOptions("task"), ["workspace", "managed:codex-1"]);
  assert.equal(await page.locator("#task-account").inputValue(), "workspace");
  assert.equal(await page.locator("#task-wire-model").inputValue(), "default");
  await page.selectOption("#task-account", "managed:codex-1");
  assert.equal(await page.locator("#task-wire-model").inputValue(), "managed-model");
  await page.selectOption("#task-backend", "claude");
  await page.selectOption("#task-model-source", "claude_native");
  await assertCachedClaude("task");
  assert.deepEqual(await accountOptions("task"), ["workspace"]);
  assert.equal(await page.locator("#task-account-field a").count(), 0);

  // A CLI can be available before its sign-in and model list have been cached.
  await page.selectOption("#task-workspace", "workspace-2");
  assert.equal(await page.locator("#task-claude-native-model").isDisabled(), true);
  await page.locator("#task-form button.primary").click();
  const claudeError = page.locator("#task-form [data-form-error]");
  await claudeError.waitFor();
  assert.match(await claudeError.textContent(), /尚未完成 Claude Code 登录状态检测。.*刷新状态/);
  assert.deepEqual(await page.evaluate(() => window.__creates), []);
  assert.equal(await detectCalls(), 0);
  await page.selectOption("#task-workspace", "workspace-1");
  await assertCachedClaude("task");

  await page.selectOption("#task-backend", "agy");
  assert.deepEqual(await accountOptions("task"), ["workspace", "managed:agy-1"]);
  await page.selectOption("#task-account", "managed:agy-1");
  await page.selectOption("#task-account", "workspace");
  assert.equal(await page.locator("#task-effort").isVisible(), false);
  assert.equal(await page.locator("#task-effort").isDisabled(), true);
  assert.equal(await page.locator("#task-model-source").inputValue(), "agy_native");
  assert.deepEqual(await page.locator("#task-agy-native-model option").evaluateAll(options => options.map(item => item.value)),
    ["default", "current-id", "selected-id"]);
  await page.locator("#task-form button.primary").click();
  await page.waitForFunction(() => window.__creates.length === 1);
  const created = await page.evaluate(() => window.__creates[0]);
  assert.deepEqual(runtime(created), agyRuntime("default"));
  assert.equal("model_id" in created, false);
  assert.equal("reasoning_effort" in created, false);
  assert.equal(created.account_mode, "workspace");
  assert.equal("agy_account_id" in created, false);
  assert.equal(await detectCalls(), 0);

  await page.evaluate(() => sessionStorage.setItem("fixture.agyUnavailable", "true"));
  await page.reload({waitUntil: "networkidle"});
  const card = page.locator('.task-card[data-task="t-active"]');
  if (await card.isVisible()) await card.click();
  await openDialog();
  assert.equal(await page.locator("#agent-config-backend").inputValue(), "agy");
  assert.equal(await page.locator("#agent-config-effort").isVisible(), false);
  assert.equal(await page.locator("#agent-config-agy-native-model").inputValue(), "selected-id");
  assert.match(await page.locator("#agent-config-agy-native-help").textContent(), /登录已失效/);
  await page.locator("#agent-config-form button.primary").click();
  await page.waitForFunction(() => window.__patches.length === 2);
  assert.deepEqual(runtime((await patches()).at(-1).body), agyRuntime("selected-id"));
  assert.equal(await detectCalls(), 0);

  await page.evaluate(() => sessionStorage.setItem("fixture.running", "true"));
  await page.reload({waitUntil: "networkidle"});
  if (await card.isVisible()) await card.click();
  await openDialog();
  assert.equal(await page.locator("#agent-config-account").isEnabled(), true);
  await page.selectOption("#agent-config-backend", "codex");
  await page.selectOption("#agent-config-model-source", "official");
  await page.selectOption("#agent-config-account", "managed:codex-1");
  await page.locator("#agent-config-form button.primary").click();
  await page.waitForFunction(() => window.__patches.length === 2);
  assert.equal((await patches()).at(-1).body.account_mode, "managed");
  assert.equal((await patches()).at(-1).body.codex_account_id, "codex-1");
  await page.waitForFunction(() => !document.querySelector("#agent-config-dialog")?.open);
  await openDialog();
  assert.equal(await page.locator("#agent-config-account").inputValue(), "managed:codex-1");

  const unavailableMessage = "当前账号不可用，请改选其他账号或使用工作区默认登录。";
  for (const selection of [
    {backend: "codex", model_source: "official", wire_model: "managed-model", codex_account_id: "codex-1"},
    {...agyRuntime("selected-id"), agy_account_id: "agy-1"},
  ]) {
    await page.evaluate(selection => {
      sessionStorage.setItem("fixture.managedAccountsUnavailable", "true");
      sessionStorage.setItem("fixture.agent", JSON.stringify({...selection, account_mode: "managed"}));
    }, selection);
    await page.reload({waitUntil: "networkidle"});
    if (await card.isVisible()) await card.click();
    await openDialog();

    const account = page.locator("#agent-config-account");
    const help = page.locator("#agent-config-account-help");
    const save = page.locator("#agent-config-form button.primary");
    assert.match(await account.locator("option:checked").textContent(), /账号不可用/);
    assert.equal(await help.textContent(), unavailableMessage);
    assert.equal(await help.isVisible(), true);
    if (selection.backend === "codex") await page.selectOption("#agent-config-effort", "low");
    await save.click();
    const error = page.locator("#agent-config-form [data-form-error]");
    await error.waitFor();
    assert.equal(await error.textContent(), unavailableMessage);
    assert.deepEqual(await patches(), [], "an unavailable account must not send any PATCH requests");

    await account.selectOption("workspace");
    assert.match(await help.textContent(), /工作区默认登录使用/);
    await save.click();
    await page.waitForFunction(() => window.__patches.length === 2);
    const {body} = (await patches()).at(-1);
    assert.equal(body.account_mode, "workspace");
    assert.ok(!body.codex_account_id && !body.agy_account_id);
    if (selection.backend === "codex") assert.equal(body.reasoning_effort, "low");
    await page.waitForFunction(() => !document.querySelector("#agent-config-dialog")?.open);
    assert.equal(await detectCalls(), 0);
  }

  await page.evaluate(() => sessionStorage.setItem("fixture.agent", JSON.stringify({
    backend: "claude", model_source: "claude_native", account_mode: "workspace", wire_model: "default",
  })));
  await page.reload({waitUntil: "networkidle"});
  if (await card.isVisible()) await card.click();
  await openDialog();
  await assertCachedClaude("agent-config");
  await page.locator("#agent-config-dialog .agent-config-actions [data-close]").click();

  await page.evaluate(() => sessionStorage.setItem("fixture.readOnly", "true"));
  await page.reload({waitUntil: "networkidle"});
  await page.locator("#takeover-task").click();
  await page.selectOption("#takeover-task-backend", "claude");
  await page.selectOption("#takeover-task-model-source", "claude_native");
  await assertCachedClaude("takeover-task");
  await page.selectOption("#takeover-task-workspace", "workspace-2");
  assert.equal(await page.locator("#takeover-task-claude-native-model").isDisabled(), true);
  await page.selectOption("#takeover-task-workspace", "workspace-1");
  await assertCachedClaude("takeover-task");
  await page.locator("#task-takeover-dialog .dialog-actions [data-close]").click();

  await page.getByRole("button", {name: "项目", exact: true}).click();
  await page.locator('.project-row[data-project="project-1"]').click();
  const refreshWorkspace = page.locator('[data-detect="workspace-2"]');
  await refreshWorkspace.click();
  await page.getByText(/状态已刷新/).first().waitFor();
  assert.equal(await detectCalls(), 1, "the manual Workspace refresh must detect exactly once");

  assert.deepEqual(errors, [], "the Agent config dialog threw while being driven");
  console.log("Task account choices, cached Claude and agy models, takeover, and manual Workspace refresh verified in Chromium");
} finally {
  await browser?.close();
  server.close();
}
