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
const skillCase = new URLSearchParams(location.search).get("skillCase");
window.__skillReads = 0;
window.__patches = [];
window.__creates = [];
window.__takeovers = [];
window.__detectCalls = [];
window.__detectPlans = [];
window.__hostKeyCalls = [];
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
const claude = sessionStorage.getItem("fixture.claudeHostLoggedOut")
  ? {status: "ready", version: "2.1.337", auth_status: "not_logged_in"}
  : {status: "ready", auth_status: "logged_in", models: [{wire_model: "default", display_name: "Claude default"}]};
const codex = {status: "ready", auth_status: "logged_in"};
const WORKSPACE = {id: "workspace-1", project_id: "project-1", name: "WS One", root_path: "/tmp/ws", transport: "native", health: "ready", read_only: false, capabilities: {codex, agy, claude}};
const SECOND_WORKSPACE = {...WORKSPACE, id: "workspace-2", name: "WS Two", root_path: "/tmp/ws-two",
  capabilities: {...WORKSPACE.capabilities, claude: {status: "ready"}}};
const SKILLS = ${JSON.stringify(SKILLS)};
const VAULT_SKILLS = ${JSON.stringify(VAULT_SKILLS)};
const MCP = ${JSON.stringify(MCP)};
const detail = () => ({
  task: {...TASK},
  turns: sessionStorage.getItem("fixture.running")
    ? [{id: "turn-running", task_id: TASK.id, agent_id: "main", sequence: 1, status: "running"}] : [],
  agents: skillCase === "worker" ? [{...AGENT}, {...AGENT, agent_id: "worker", role: "worker", inherit_main: true}] : [{...AGENT}],
  latest_round: null,
  hardware: [],
  memory: {},
});
const secondTask = {...TASK, id: "t-second", code: "task-002", title: "Second task", skill_ids: ["vault-skill:global:alpha"]};
window.fetch = async (input, init = {}) => {
  const url = new URL(typeof input === "string" ? input : input.url, location.origin);
  const path = url.pathname;
  const method = (init.method || "GET").toUpperCase();
  if (path === "/api/v1/auth/status") return json({authenticated: true, csrf_token: "csrf", owner: {id: "owner-1", username: "owner"}});
  if (path === "/api/v1/settings/general") return json({ok: true, general: {language: sessionStorage.getItem("fixture.language") || "zh-CN"}});
  if (path === "/api/v1/assistant") return json({assistant: {character: "gugugaga", name: "AHA", nickname: "AHA", enabled: true}, messages: [], models: [], tools: []});
  if (path === "/api/v1/tasks" && method === "GET") return json({tasks: skillCase === "switch" ? [TASK, secondTask] : [TASK], has_more: false, counts: {}});
  if (path === "/api/v1/tasks" && method === "POST") {
    window.__creates.push(JSON.parse(init.body || "{}"));
    return json({task: {...TASK, status: "draft"}});
  }
  if (path === "/api/v1/projects") return json({projects: [{id: "project-1", name: "Project One", project_type: "folder", channel_retired: false, knowledge_policy: "enabled"}], has_more: false});
  if (path === "/api/v1/workspaces") return json({workspaces: [WORKSPACE, SECOND_WORKSPACE]});
  if (method === "POST" && path.startsWith("/api/v1/workspaces/") && path.endsWith("/detect")) {
    const workspace = path.includes("/workspace-2/") ? SECOND_WORKSPACE : WORKSPACE;
    const plan = window.__detectPlans.shift() || {};
    window.__detectCalls.push(workspace.id);
    if (plan.pause) await new Promise(resolve => { plan.release = resolve; });
    if (plan.error) return json({error: plan.code || "workspace_detection_failed", message: plan.error}, plan.code ? 409 : 502);
    Object.assign(workspace.capabilities, {claude}, plan.capabilities);
    return json({workspace});
  }
  if (path.endsWith("/host-key")) {
    window.__hostKeyCalls.push("get");
    return json({host_key: {endpoint: "test.example:22", algorithm: "ssh-ed25519", fingerprint: "SHA256:test"}});
  }
  if (path.endsWith("/host-key/trust")) {
    window.__hostKeyCalls.push("trust");
    return json({ok: true});
  }
  if (path === "/api/v1/skills") return json({skills: SKILLS});
  if (path === "/api/v1/knowledge-vault/libraries") return json({enabled: true, vault_ready: true, index_ready: true, libraries: [{id: "global", kind: "global", name: "Global", count: 1}], projects: []});
  if (path === "/api/v1/knowledge-vault/tree") return json({nodes: [], index_ready: true});
  if (path === "/api/v1/knowledge-vault/recent" || path === "/api/v1/knowledge-vault/inbox") return json({items: [], counts: [], index_ready: true});
  if (path === "/api/v1/knowledge-vault/health") return json({spaces: [], pending_items: []});
  if (path === "/api/v1/knowledge-vault/skills") {
    window.__skillReads++;
    if (window.__failSkills) {
      window.__failSkills = false;
      return json({error: "catalog_failure"}, 500);
    }
    if (skillCase === "invalidate" && window.__skillReads === 1) {
      await new Promise(resolve => { window.__releaseVault = resolve; });
    } else if ((skillCase === "invalidate" && window.__skillReads === 2) ||
        (window.__skillReads === 1 && ["slow", "switch", "worker", "logout"].includes(skillCase))) {
      await new Promise(resolve => { window.__releaseSkills = resolve; });
    }
    if (skillCase === "disabled") return json({error: "knowledge_vault_disabled"}, 404);
    const skills = skillCase === "hidden" ? VAULT_SKILLS.slice(0, 1) : VAULT_SKILLS;
    return json({ok: true, enabled: true, index_ready: true, runtime_read: true, bound_project_ids: ["project-1"], skills});
  }
  if (path === "/api/v1/tasks/t-second" && method === "GET") return json({...detail(), task: secondTask, agents: [{...AGENT, task_id: secondTask.id}]});
  if (path === "/api/v1/tasks/t-second/channel-routes") return json({destinations: [], route: null, contacts: [], members: []});
  if (method === "PATCH" && ["/api/v1/tasks/t-second", "/api/v1/tasks/t-second/agents/main", "/api/v1/tasks/t-active/agents/worker"].includes(path)) {
    window.__patches.push({method, path, body: JSON.parse(init.body)});
    return json(path.includes("/agents/") ? {agent: AGENT} : {task: secondTask});
  }
  if (path === "/api/v1/mcp-servers") return json({servers: [MCP]});
  if (path === "/api/v1/models") return json({models: [{id: "model-1", display_name: "Stub model", provider_id: "provider-1", source: "provider", backend: "codex", wire_model: "stub", default_env_group_id: "env-1", created_at: new Date().toISOString(), updated_at: new Date().toISOString()}]});
  if (path === "/api/v1/providers") return json({providers: [{id: "provider-1", name: "Provider", auth_style: "none"}]});
  if (path === "/api/v1/env-groups") return json({env_groups: [{id: "env-1", name: "Env", provider_id: "provider-1", backend: "stub", revision: 1, environment: {}, secret_refs: {}}]});
  if (path === "/api/v1/codex-accounts") return json({accounts: [{id: "codex-1", label: "Managed Codex", status: accountsUnavailable ? "disabled" : "ready", credential_configured: true, available_models: [{wire_model: "managed-model", display_name: "Managed model"}]}]});
  if (path === "/api/v1/claude-accounts") return json({accounts: [{
    id: "claude-1", label: "Managed Claude", status: "ready", credential_configured: true,
  }]});
  if (path === "/api/v1/agy-accounts") return json({accounts: sessionStorage.getItem("fixture.noAgyAccounts") ? [] : [{id: "agy-1", label: "Managed agy", email: "user@example.test", credential_configured: !accountsUnavailable}]});
  if (path.includes("/conversation")) return json({conversation: {items: [], has_more: false, next_before: 0, latest_sequence: 0}});
  if (path === "/api/v1/tasks/t-active" && method === "GET") return json(detail());
  if (path === "/api/v1/tasks/t-active/channel-routes" && method === "GET") return json({destinations: [], route: null, contacts: [], members: []});
  if (path === "/api/v1/tasks/t-active/takeover" && method === "POST") {
    const body = JSON.parse(init.body || "{}");
    window.__takeovers.push(body);
    return json({task: {...TASK, id: "t-taken", read_only: false}});
  }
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
sessionStorage.setItem("aha2.navigation", JSON.stringify(TASK.read_only || (skillCase && !["palette", "retry"].includes(skillCase))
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
// Exercise the real dialog and inspect both PATCH bodies. Task PATCH treats an
// absent skill_ids as "leave unchanged" and [] as an explicit removal.
async function verifySkillSaves(browser) {
  for (const scenario of ["palette", "slow", "retry", "invalidate", "switch", "worker", "logout", "hidden", "disabled", "clear"]) {
    const page = await browser.newPage({viewport: {width: 1280, height: 1000}});
    page.setDefaultTimeout(6000);
    const errors = [];
    page.on("pageerror", error => errors.push(error.message));
    try {
      const route = scenario === "invalidate" ? "#knowledge" : "";
      await page.goto(url + "?skillCase=" + scenario + route, {waitUntil: "networkidle"});
      const fromPalette = async title => {
        await page.keyboard.press("Control+k");
        await page.fill("#command-palette-input", title);
        await page.locator(".command-palette-option").filter({hasText: title}).first().click();
        await page.locator(".task-title-text").filter({hasText: title}).waitFor();
      };
      const saved = () => page.evaluate(() => window.__patches);
      const open = () => page.locator('[data-agent-config="main"]').click();
      const dialog = page.locator("#agent-config-dialog[open]");
      const release = (key = "__releaseSkills") => page.evaluate(async key => {
        window[key]();
        await new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)));
      }, key);
      if (["palette", "retry", "invalidate"].includes(scenario)) {
        if (!route) await page.evaluate(() => document.querySelector('[data-view="knowledge"]').click());
        await page.locator('[data-kv-tab-button="skills"]').click();
        if (scenario === "invalidate") await page.waitForFunction(() => !!window.__releaseVault);
        else await page.locator("[data-kv-skill-card]").first().waitFor();
        await fromPalette(TASK.title);
        if (scenario === "retry") await page.evaluate(() => { window.__failSkills = true; });
      }
      const reads = await page.evaluate(() => window.__skillReads);
      await open();
      if (scenario === "invalidate") {
        // The Skills tab finishes after leaving it and invalidates the
        // pending task catalog without changing the selected task or agent.
        await page.waitForFunction(() => !!window.__releaseSkills);
        await release("__releaseVault");
        await release();
        assert.equal(await dialog.count(), 0, "an invalidated catalog opened the dialog");
        assert.deepEqual(await saved(), []);
        await open();
      }
      if (scenario === "retry") {
        await page.locator(".banner.error").filter({hasText: "技能目录加载失败"}).waitFor();
        assert.equal(await dialog.count(), 0);
        assert.deepEqual(await saved(), []);
        await open();
      }
      if (["slow", "switch", "worker", "logout"].includes(scenario)) {
        assert.equal(await dialog.count(), 0, "main opened before the catalog arrived");
        assert.equal(await page.evaluate(() => window.__skillReads), 1, "main must join the pending catalog");
        if (scenario === "switch") {
          await fromPalette("Second task");
          await release();
          assert.equal(await dialog.count(), 0, "a late response opened the other Task's dialog");
          assert.deepEqual(await saved(), []);
          await open();
        } else if (scenario === "logout") {
          await page.evaluate(() => document.querySelector("#logout").click());
          await page.locator("#auth-form").waitFor();
          await release();
          assert.equal(await dialog.count(), 0);
          assert.deepEqual(await saved(), []);
          continue;
        } else if (scenario === "worker") {
          await page.selectOption("#composer-agent", "worker");
          await page.locator('[data-agent-config="worker"]').click();
          await dialog.waitFor();
          assert.equal(await dialog.locator('[name="skill_ids"]').count(), 0);
          await dialog.locator("button.primary").click();
          await page.waitForFunction(() => window.__patches.length > 0);
          await release();
          const patches = await saved();
          assert.deepEqual(patches.map(call => call.path), ["/api/v1/tasks/t-active/agents/worker"]);
          assert.equal(Object.hasOwn(patches[0].body, "skill_ids"), false);
          await dialog.waitFor({state: "hidden"});
          continue;
        } else {
          await release();
        }
      }
      await dialog.waitFor();
      const second = scenario === "switch";
      const binding = second ? "vault-skill:global:alpha" : TASK.skill_ids[0];
      const control = dialog.locator('input[name="skill_ids"][value="' + binding + '"]');
      const beforeSave = await page.evaluate(() => window.__skillReads);
      const checked = await control.count() > 0 && await control.isChecked();
      await page.selectOption("#agent-config-effort", "medium");
      if (scenario === "clear") {
        await dialog.locator("#agent-config-skills-fold summary").click();
        await control.uncheck();
      }
      await dialog.locator("button.primary").click();
      await page.waitForFunction(() => window.__patches.length >= 2);
      const patches = await saved();
      const taskPath = "/api/v1/tasks/" + (second ? "t-second" : TASK.id);
      assert.deepEqual(patches.map(call => call.path), [taskPath, taskPath + "/agents/main"]);
      assert.equal(patches[1].body.reasoning_effort, "medium");
      if (scenario === "clear") assert.deepEqual(patches[0].body.skill_ids, []);
      else assert.equal(Object.hasOwn(patches[0].body, "skill_ids"), false,
        scenario + ": untouched bindings were overwritten with " + JSON.stringify(patches[0].body.skill_ids));
      assert.equal(checked, !["hidden", "disabled"].includes(scenario), scenario + ": incorrect bound option");
      if (scenario === "palette") assert.equal(beforeSave - reads, 1);
      if (scenario === "retry" || scenario === "invalidate") assert.equal(beforeSave - reads, 2);
    } finally {
      await page.close();
      assert.deepEqual(errors, [], scenario);
    }
  }
  console.log("Verified skill PATCH payloads after invalidation, delayed load, retry, task/agent switches, hidden bindings and clear");
}

let browser;
try {
  if (useInstalledBrowser) {
    browser = await chromium.launch({headless: true});
  } else {
    const {default: binary} = await import(pathToFileURL(resolve(tools, "node_modules/@sparticuz/chromium/build/index.js")));
    browser = await chromium.launch({executablePath: await binary.executablePath(), args: binary.args, headless: true});
  }
  await verifySkillSaves(browser);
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
  const detectionStatus = prefix => page.locator(`#${prefix}-workspace-detection`);
  const planDetection = async (plan = {}) => {
    const index = await page.evaluate(plan => {
      const pending = {...plan, pause: true};
      (window.__pendingDetections ||= []).push(pending);
      window.__detectPlans.push(pending);
      return window.__pendingDetections.length - 1;
    }, plan);
    return async () => {
      await page.waitForFunction(index => window.__pendingDetections[index].release, index);
      await page.evaluate(index => window.__pendingDetections[index].release(), index);
    };
  };
  const changeAndDetect = async (prefix, change, plan, workspace = "workspace-1") => {
    const before = await detectCalls();
    const release = await planDetection(plan);
    await change();
    await detectionStatus(prefix).waitFor();
    const language = await page.locator("html").getAttribute("lang");
    assert.equal(await detectionStatus(prefix).textContent(), language === "en-US" ? "Detecting Workspace…" : "正在检测 Workspace…");
    assert.deepEqual(await detectCalls(), [...before, workspace]);
    await release();
    if (!plan?.error) await detectionStatus(prefix).waitFor({state: "hidden"});
    assert.deepEqual(await detectCalls(), [...before, workspace]);
  };
  const assertCachedClaude = async prefix => {
    const model = page.locator(`#${prefix}-claude-native-model`);
    assert.equal(await model.isEnabled(), true, `${prefix} did not enable the cached Claude model`);
    assert.equal(await model.inputValue(), "default");
    assert.equal(await model.locator("option:checked").textContent(), "Claude default");
    assert.match(await page.locator(`#${prefix}-claude-native-help`).textContent(), /工作区默认登录时会自动检测.*刷新状态/);
  };

  // 1. An edit followed by Esc asks first. Dismissing keeps the dialog and its
  //    edit in place and still writes nothing.
  await openDialog();
  assert.deepEqual(await detectCalls(), [], "opening Agent config must not detect");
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
  await changeAndDetect("agent-config", () => page.selectOption("#agent-config-backend", "agy"));
  assert.equal(await page.locator("#agent-config-effort").isVisible(), false);
  assert.equal(await page.locator("#agent-config-effort").isDisabled(), true);
  await page.selectOption("#agent-config-backend", "codex");
  assert.equal(await page.locator("#agent-config-effort").isVisible(), true);
  assert.equal(await page.locator("#agent-config-effort").inputValue(), "medium");
  await changeAndDetect("agent-config", () => page.selectOption("#agent-config-backend", "agy"));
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
  assert.deepEqual(await detectCalls(), ["workspace-1", "workspace-1"], "reopening a saved default login must not detect");

  await page.locator("#back-tasks").click();
  const beforeCreate = await detectCalls();
  await page.locator('[data-dialog="task"]').click();
  assert.deepEqual(await detectCalls(), beforeCreate, "opening Create Task must not detect");
  await page.fill('#task-form input[name="title"]', "Create agy Task");
  await page.fill('#task-form textarea[name="request"]', "Use the current CLI model");
  const accountOptions = prefix => page.locator(`#${prefix}-account option`).evaluateAll(options => options.map(item => item.value));
  assert.equal(await page.locator("#task-account").isVisible(), false);
  const codexStatus = page.locator("#task-codex-workspace-status");
  const codexOptions = prefix => page.locator(`#${prefix}-wire-model option`).evaluateAll(options => options.map(item => item.value));
  const firstCodexCatalog = {status: "ready", auth_status: "logged_in", version: "codex-cli 1.2.3", models: [
    {wire_model: "first-codex", display_name: "First Codex", default_reasoning_effort: "medium", reasoning_efforts: ["low", "medium", "high"]},
  ]};
  const secondCodexCatalog = {status: "ready", auth_status: "logged_in", version: "codex-cli 1.4.0", models: [
    {wire_model: "second-codex", display_name: "Second Codex"},
  ]};
  const failedCodexCatalog = {status: "ready", auth_status: "logged_in", version: "codex-cli 1.2.3", models_error: "codex debug models exited with code 2"};
  await changeAndDetect("task", () => page.selectOption("#task-model-source", "official"), {
    capabilities: {codex: firstCodexCatalog},
  });
  assert.equal(await codexStatus.textContent(), "已检测到 Codex CLI 1.2.3");
  assert.equal(await codexStatus.isVisible(), true);
  assert.deepEqual(await accountOptions("task"), ["workspace", "managed:codex-1"]);
  assert.equal(await page.locator("#task-account").inputValue(), "workspace");
  assert.equal(await page.locator("#task-wire-model").inputValue(), "default");
  assert.deepEqual(await codexOptions("task"), ["default", "first-codex"]);
  assert.equal(await page.locator('#task-wire-model option[value="first-codex"]').textContent(), "First Codex");
  await page.selectOption("#task-account", "managed:codex-1");
  assert.equal(await codexStatus.isVisible(), false);
  assert.equal(await page.locator("#task-wire-model").inputValue(), "managed-model");
  assert.deepEqual(await codexOptions("task"), ["managed-model"]);
  assert.equal((await detectCalls()).length, beforeCreate.length + 1);
  await changeAndDetect("task", () => page.selectOption("#task-account", "workspace"), {error: "SSH connection timed out"});
  await page.waitForFunction(() => document.querySelector("#task-workspace-detection")?.textContent.includes("SSH connection timed out"));
  assert.equal(await detectionStatus("task").textContent(), "检测失败：SSH connection timed out");
  assert.equal(await codexStatus.isVisible(), false, "a failed request must hide the old success message");

  await page.selectOption("#task-wire-model", "first-codex");
  await changeAndDetect("task", () => page.selectOption("#task-workspace", "workspace-2"), {
    capabilities: {codex: secondCodexCatalog},
  }, "workspace-2");
  assert.deepEqual(await codexOptions("task"), ["default", "second-codex"]);
  assert.equal(await page.locator("#task-wire-model").inputValue(), "default");
  await changeAndDetect("task", () => page.selectOption("#task-workspace", "workspace-1"));
  assert.deepEqual(await codexOptions("task"), ["default", "first-codex"]);

  const detectedClaude = {status: "ready", auth_status: "logged_in", models: [
    {wire_model: "default", display_name: "Claude default"},
    {wire_model: "sonnet-detected", display_name: "Detected Sonnet"},
  ]};
  await changeAndDetect("task", () => page.selectOption("#task-workspace", "workspace-2"), {
    capabilities: {codex: {status: "not_installed"}, claude: detectedClaude},
  }, "workspace-2");
  assert.equal(await page.locator("#task-backend").inputValue(), "codex");
  assert.equal(await codexStatus.textContent(), "未安装 Codex CLI");
  assert.equal(await codexStatus.isVisible(), true);
  await changeAndDetect("task", () => page.selectOption("#task-workspace", "workspace-1"));
  await changeAndDetect("task", () => page.selectOption("#task-workspace", "workspace-2"), {
    capabilities: {codex: {}, claude: detectedClaude},
  }, "workspace-2");
  assert.equal(await codexStatus.textContent(), "Codex 登录状态未检测/未知，请刷新 Workspace 状态");
  assert.deepEqual(await codexOptions("task"), []);
  assert.equal(await page.locator("#task-wire-model").isDisabled(), true);
  await changeAndDetect("task", () => page.selectOption("#task-workspace", "workspace-1"));

  await page.selectOption("#task-backend", "claude");
  const claudeModel = page.locator("#task-claude-native-model");
  await changeAndDetect("task", () => page.selectOption("#task-model-source", "claude_native"), {
    capabilities: {claude: detectedClaude},
  });
  await assertCachedClaude("task");
  assert.equal(await claudeModel.locator('option[value="sonnet-detected"]').textContent(), "Detected Sonnet");
  assert.deepEqual(await accountOptions("task"), ["workspace", "managed:claude-1"]);
  assert.equal(await page.locator("#task-account-field a").count(), 0);

  // A deferred response exercises a rapid switch away from a Workspace and back.
  await claudeModel.selectOption("sonnet-detected");
  const beforeRace = await detectCalls();
  const releaseOld = await planDetection({capabilities: {claude: {status: "ready", auth_status: "logged_in", models: [
    {wire_model: "stale-model", display_name: "Stale"},
  ]}}});
  await page.selectOption("#task-workspace", "workspace-2");
  await detectionStatus("task").waitFor();
  await changeAndDetect("task", () => page.selectOption("#task-workspace", "workspace-1"), {
    capabilities: {claude: detectedClaude},
  });
  await changeAndDetect("task", () => page.selectOption("#task-workspace", "workspace-2"), {
    capabilities: {claude: detectedClaude},
  }, "workspace-2");
  assert.equal(await claudeModel.inputValue(), "sonnet-detected");
  await releaseOld();
  assert.deepEqual(await detectCalls(), [...beforeRace, "workspace-2", "workspace-1", "workspace-2"]);
  assert.equal(await page.locator("#task-workspace").inputValue(), "workspace-2");
  assert.equal(await claudeModel.inputValue(), "sonnet-detected");
  assert.equal(await claudeModel.locator('option[value="stale-model"]').count(), 0);

  const uncached = {status: "ready"};
  await changeAndDetect("task", () => page.selectOption("#task-workspace", "workspace-1"), {capabilities: {claude: uncached}});
  assert.equal(await claudeModel.isDisabled(), true);
  await page.locator("#task-form button.primary").click();
  const claudeError = page.locator("#task-form [data-form-error]");
  await claudeError.waitFor();
  assert.match(await claudeError.textContent(), /尚未完成 Claude Code 登录状态检测。.*刷新状态/);
  assert.deepEqual(await page.evaluate(() => window.__creates), []);
  await changeAndDetect("task", () => page.selectOption("#task-workspace", "workspace-2"), {
    capabilities: {claude: detectedClaude},
  }, "workspace-2");
  assert.equal(await claudeModel.isEnabled(), true);
  await changeAndDetect("task", () => page.selectOption("#task-workspace", "workspace-1"), {
    capabilities: {claude: detectedClaude},
  });

  await changeAndDetect("task", () => page.selectOption("#task-backend", "agy"));
  assert.deepEqual(await accountOptions("task"), ["workspace", "managed:agy-1"]);
  await page.selectOption("#task-account", "managed:agy-1");
  await changeAndDetect("task", () => page.selectOption("#task-account", "workspace"), {
    capabilities: {agy: {status: "ready", version: "1.5.20", current_model_id: "current-id", model_ids: ["current-id", "selected-id", "agy-detected"]}},
  });
  assert.equal(await page.locator("#task-effort").isVisible(), false);
  assert.equal(await page.locator("#task-effort").isDisabled(), true);
  assert.equal(await page.locator("#task-model-source").inputValue(), "agy_native");
  assert.deepEqual(await page.locator("#task-agy-native-model option").evaluateAll(options => options.map(item => item.value)),
    ["default", "current-id", "selected-id", "agy-detected"]);
  assert.match(await page.locator("#task-agy-native-help").textContent(), /工作区默认登录时会自动检测.*刷新状态/);
  await page.locator("#task-form button.primary").click();
  await page.waitForFunction(() => window.__creates.length === 1);
  const created = await page.evaluate(() => window.__creates[0]);
  assert.deepEqual(runtime(created), agyRuntime("default"));
  assert.equal(created.title, "Create agy Task");
  assert.equal(created.request, "Use the current CLI model");
  assert.equal("model_id" in created, false);
  assert.equal("reasoning_effort" in created, false);
  assert.equal(created.account_mode, "workspace");
  assert.equal("agy_account_id" in created, false);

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
  assert.deepEqual(await detectCalls(), []);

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

    await changeAndDetect("agent-config", () => account.selectOption("workspace"));
    assert.match(await help.textContent(), /工作区默认登录使用/);
    await save.click();
    await page.waitForFunction(() => window.__patches.length === 2);
    const {body} = (await patches()).at(-1);
    assert.equal(body.account_mode, "workspace");
    assert.ok(!body.codex_account_id && !body.agy_account_id);
    if (selection.backend === "codex") assert.equal(body.reasoning_effort, "low");
    await page.waitForFunction(() => !document.querySelector("#agent-config-dialog")?.open);
    assert.deepEqual(await detectCalls(), ["workspace-1"]);
  }

  await page.evaluate(() => sessionStorage.setItem("fixture.agent", JSON.stringify({
    backend: "claude", model_source: "claude_native", account_mode: "workspace", wire_model: "default",
  })));
  await page.reload({waitUntil: "networkidle"});
  if (await card.isVisible()) await card.click();
  await openDialog();
  assert.deepEqual(await detectCalls(), [], "opening a saved Claude Official configuration must not detect");
  await assertCachedClaude("agent-config");
  await page.locator("#agent-config-dialog .agent-config-actions [data-close]").click();

  await page.evaluate(() => {
    sessionStorage.setItem("fixture.readOnly", "true");
    sessionStorage.setItem("fixture.noAgyAccounts", "true");
    sessionStorage.removeItem("fixture.agyUnavailable");
  });
  await page.reload({waitUntil: "networkidle"});
  await page.locator("#takeover-task").click();
  assert.deepEqual(await detectCalls(), [], "opening Takeover Task must not detect");
  await page.selectOption("#takeover-task-backend", "claude");
  await changeAndDetect("takeover-task", () => page.selectOption("#takeover-task-model-source", "claude_native"));
  await assertCachedClaude("takeover-task");

  const releaseClaude = await planDetection({capabilities: {claude: detectedClaude}});
  await page.selectOption("#takeover-task-workspace", "workspace-2");
  await detectionStatus("takeover-task").waitFor();
  const takeoverClaude = page.locator("#takeover-task-claude-native-model");
  assert.equal(await takeoverClaude.isDisabled(), true);
  await releaseClaude();
  await detectionStatus("takeover-task").waitFor({state: "hidden"});
  assert.equal(await takeoverClaude.isEnabled(), true);
  assert.equal(await takeoverClaude.locator('option[value="sonnet-detected"]').count(), 1);

  await changeAndDetect("takeover-task", () => page.selectOption("#takeover-task-backend", "agy"), {
    capabilities: {agy: {status: "ready", version: "1.5.20", current_model_id: "fresh-agy", model_ids: ["fresh-agy"]}},
  }, "workspace-2");
  assert.deepEqual(await accountOptions("takeover-task"), ["workspace"]);
  assert.equal(await page.locator('#takeover-task-agy-native-model option[value="fresh-agy"]').count(), 1);

  await page.selectOption("#takeover-task-backend", "codex");
  const unknownHost = {code: "ssh_host_key_unknown", error: "SSH host key is unknown"};
  const releaseHostKey = await planDetection(unknownHost);
  await page.selectOption("#takeover-task-model-source", "official");
  await detectionStatus("takeover-task").waitFor();
  await releaseHostKey();
  await detectionStatus("takeover-task").waitFor({state: "hidden"});
  assert.deepEqual(await page.evaluate(() => window.__hostKeyCalls), ["get"]);
  assert.match((await confirms()).at(-1), /SHA256:test/);
  assert.equal(await detectionStatus("takeover-task").textContent(), "", "declining SSH trust is not an error");
  await page.selectOption("#takeover-task-model-source", "env");
  await page.evaluate(plan => {
    window.__confirmAnswer = true;
    window.__detectPlans.push(plan, {capabilities: {codex: {status: "execution_failed", error: "CLI returned exit code 1"}}});
  }, unknownHost);
  const beforeTrust = await detectCalls();
  await page.selectOption("#takeover-task-model-source", "official");
  await page.waitForFunction(() => document.querySelector("#takeover-task-codex-workspace-status")?.textContent.includes("CLI returned exit code 1"));
  assert.deepEqual(await detectCalls(), [...beforeTrust, "workspace-2", "workspace-2"]);
  assert.deepEqual(await page.evaluate(() => window.__hostKeyCalls), ["get", "get", "trust"]);
  assert.equal(await page.locator("#takeover-task-codex-workspace-status").textContent(), "检测失败：CLI returned exit code 1");
  await page.locator("#task-takeover-dialog .dialog-actions [data-close]").click();

  await page.getByRole("button", {name: "项目", exact: true}).click();
  await page.locator('.project-row[data-project="project-1"]').click();
  const refreshWorkspace = page.locator('[data-detect="workspace-2"]');
  const beforeManual = await detectCalls();
  await refreshWorkspace.click();
  await page.getByText(/状态已刷新/).first().waitFor();
  assert.deepEqual(await detectCalls(), [...beforeManual, "workspace-2"], "the manual Workspace refresh must detect exactly once");

  await page.evaluate(() => sessionStorage.setItem("fixture.language", "en-US"));
  await page.reload({waitUntil: "networkidle"});
  await page.locator("#takeover-task").click();
  await page.selectOption("#takeover-task-backend", "claude");
  await page.selectOption("#takeover-task-model-source", "claude_native");
  assert.match(await page.locator("#takeover-task-claude-native-help").textContent(), /automatically runs detection.*Refresh Status/);
  await page.selectOption("#takeover-task-backend", "agy");
  assert.match(await page.locator("#takeover-task-agy-native-help").textContent(), /automatically runs detection.*Refresh Status/);

  for (const [language, backendMessage, noAlternativeMessage, agyMessage] of [
    ["zh-CN", "当前 Backend 在此 Workspace 不可用，请重新选择。", "当前 Backend 在此 Workspace 不可用，且没有其他可选 Backend。", "未安装 agy"],
    ["en-US", "The selected Backend is unavailable in this Workspace. Choose another Backend.",
      "The selected Backend is unavailable in this Workspace. No other Backends are available.", "agy is not installed"],
  ]) {
    await page.evaluate(language => {
      sessionStorage.setItem("fixture.language", language);
      sessionStorage.removeItem("fixture.readOnly");
    }, language);
    await page.reload({waitUntil: "networkidle"});
    await page.locator('[data-dialog="task"]').click();
    const backend = page.locator("#task-backend");
    const backendError = page.locator("#task-backend-error");
    const agyStatus = page.locator("#task-agy-native-status");
    const submit = page.locator("#task-form button.primary");
    await page.fill('#task-form input[name="title"]', "Keep this title");
    await page.fill('#task-form textarea[name="request"]', "Keep this request");
    await changeAndDetect("task", () => backend.selectOption("agy"));
    await changeAndDetect("task", () => page.selectOption("#task-workspace", "workspace-2"), {
      capabilities: {agy: {status: "not_installed"}},
    }, "workspace-2");

    assert.equal(await backend.inputValue(), "agy");
    assert.equal(await agyStatus.isVisible(), true);
    assert.equal(await agyStatus.textContent(), agyMessage);
    assert.equal(await backendError.isVisible(), true);
    assert.equal(await backendError.textContent(), backendMessage);
    assert.equal(await backend.getAttribute("aria-invalid"), "true");
    assert.equal(await backend.evaluate(select => select.validationMessage), backendMessage);
    await submit.click();
    assert.deepEqual(await page.evaluate(() => window.__creates), []);
    assert.equal(await page.locator("#task-dialog[open]").count(), 1);

    const missing = {status: "not_installed"};
    await changeAndDetect("task", () => page.selectOption("#task-workspace", "workspace-1"), {
      capabilities: {agy: missing, claude: missing, codex: missing},
    });
    assert.equal(await backend.inputValue(), "agy");
    assert.equal(await backendError.textContent(), noAlternativeMessage);
    await changeAndDetect("task", () => page.selectOption("#task-workspace", "workspace-2"), {
      capabilities: {agy: missing},
    }, "workspace-2");

    await backend.selectOption("codex");
    assert.equal(await backendError.isVisible(), false);
    assert.equal(await backend.getAttribute("aria-invalid"), null);
    assert.equal(await backend.evaluate(select => select.validity.valid), true);
    await submit.click();
    await page.waitForFunction(() => window.__creates.length === 1);
    const recovered = await page.evaluate(() => window.__creates[0]);
    assert.equal(recovered.backend, "codex");
    assert.equal(recovered.workspace_id, "workspace-2");
    assert.equal(recovered.title, "Keep this title");
    assert.equal(recovered.request, "Keep this request");
  }

  await page.evaluate(() => {
    sessionStorage.setItem("fixture.language", "zh-CN");
    sessionStorage.setItem("fixture.agent", JSON.stringify({
      backend: "codex", model_source: "official", wire_model: "old-codex",
      account_mode: "workspace", codex_account_id: "",
    }));
  });
  await page.reload({waitUntil: "networkidle"});
  await card.click();
  await openDialog();
  const savedCodex = page.locator("#agent-config-wire-model");
  assert.equal(await savedCodex.inputValue(), "old-codex");
  assert.equal(await savedCodex.locator("option:checked").textContent(), "old-codex（当前工作区未检测到）");
  assert.deepEqual(await codexOptions("agent-config"), ["default", "old-codex"]);
  assert.deepEqual(await detectCalls(), []);
  await page.locator("#agent-config-dialog .agent-config-actions [data-close]").click();

  for (const [probe, wireModel] of [[failedCodexCatalog, "default"], [firstCodexCatalog, "first-codex"]]) {
    await page.locator("#back-tasks").click();
    await page.locator('[data-dialog="task"]').click();
    await page.fill('#task-form input[name="title"]', "Create Codex Task");
    await page.fill('#task-form textarea[name="request"]', "Use the Workspace login");
    await page.selectOption("#task-model-source", "env");
    await changeAndDetect("task", () => page.selectOption("#task-model-source", "official"), {capabilities: {codex: probe}});
    assert.deepEqual(await codexOptions("task"), ["default", ...(probe.models || []).map(model => model.wire_model)]);
    if (probe.models_error) {
      const text = await codexStatus.textContent();
      assert.match(text, /模型列表读取失败.*exited with code 2/);
      assert.doesNotMatch(text, /未登录/);
    }
    await page.selectOption("#task-wire-model", wireModel);
    const count = await page.evaluate(() => window.__creates.length);
    await page.locator("#task-form button.primary").click();
    await page.waitForFunction(count => window.__creates.length === count + 1, count);
    const payload = await page.evaluate(() => window.__creates.at(-1));
    assert.equal(payload.model_source, "official");
    assert.equal(payload.wire_model, wireModel);
    assert.equal(payload.account_mode, "workspace");
    assert.equal("codex_account_id" in payload, false);
    await page.waitForSelector('[data-agent-config="main"]');
  }

  // Codex Workspace auth guards: not_logged_in, unknown + auth_error, and legacy
  // capabilities missing auth_status must clear the catalog and block submit,
  // while managed Codex accounts remain usable across Create, Agent Config, and Takeover.
  const codexNotLoggedInMessage = "Codex CLI 未登录：请先在 Workspace 主机执行 codex login；未登录时不能用工作区默认登录创建或修改 Task。托管 Codex 账号不受影响。";
  const codexNotLoggedInProbe = {
    status: "ready", auth_status: "not_logged_in", version: "codex-cli 0.168.0",
    models: [{wire_model: "stale-codex", display_name: "Stale Codex"}],
  };
  const codexUnknownProbe = {
    status: "ready", auth_status: "unknown", version: "codex-cli 0.168.0",
    auth_error: "检测 Codex CLI 登录状态超时",
  };
  const codexLegacyProbe = {
    status: "ready", version: "codex-cli 0.168.0",
    models: [{wire_model: "legacy-codex", display_name: "Legacy Codex"}],
  };

  await page.evaluate(() => {
    sessionStorage.setItem("fixture.language", "zh-CN");
    sessionStorage.removeItem("fixture.managedAccountsUnavailable");
    sessionStorage.removeItem("fixture.readOnly");
  });
  await page.reload({waitUntil: "networkidle"});
  await page.locator('[data-dialog="task"]').click();
  await page.fill('#task-form input[name="title"]', "Blocked Codex Task");
  await page.fill('#task-form textarea[name="request"]', "Should require login");
  for (const [probe, expectedStatus] of [
    [codexNotLoggedInProbe, codexNotLoggedInMessage],
    [codexUnknownProbe, "Codex 登录状态未检测/未知（检测 Codex CLI 登录状态超时），请刷新 Workspace 状态"],
    [codexLegacyProbe, "Codex 登录状态未检测/未知，请刷新 Workspace 状态"],
  ]) {
    await page.selectOption("#task-model-source", "env");
    await changeAndDetect("task", () => page.selectOption("#task-model-source", "official"), {capabilities: {codex: probe}});
    assert.equal(await codexStatus.textContent(), expectedStatus);
    assert.deepEqual(await codexOptions("task"), []);
    assert.equal(await page.locator("#task-wire-model").isDisabled(), true);
    const beforeCreates = await page.evaluate(() => window.__creates.length);
    await page.locator("#task-form button.primary").click();
    const formError = page.locator("#task-form [data-form-error]");
    await formError.waitFor();
    assert.equal(await formError.textContent(), expectedStatus);
    assert.equal(await page.evaluate(() => window.__creates.length), beforeCreates);
  }

  await page.selectOption("#task-model-source", "env");
  await changeAndDetect("task", () => page.selectOption("#task-model-source", "official"), {capabilities: {codex: codexNotLoggedInProbe}});
  await page.selectOption("#task-account", "managed:codex-1");
  assert.equal(await page.locator("#task-wire-model").isEnabled(), true);
  assert.deepEqual(await codexOptions("task"), ["managed-model"]);
  const createsBeforeManaged = await page.evaluate(() => window.__creates.length);
  await page.locator("#task-form button.primary").click();
  await page.waitForFunction(count => window.__creates.length === count + 1, createsBeforeManaged);
  const managedCreate = await page.evaluate(() => window.__creates.at(-1));
  assert.equal(managedCreate.account_mode, "managed");
  assert.equal(managedCreate.codex_account_id, "codex-1");
  assert.equal(managedCreate.wire_model, "managed-model");
  await page.waitForSelector('[data-agent-config="main"]');

  await openDialog();
  await page.selectOption("#agent-config-model-source", "env");
  await changeAndDetect("agent-config", () => page.selectOption("#agent-config-model-source", "official"), {capabilities: {codex: codexNotLoggedInProbe}});
  assert.equal(await page.locator("#agent-config-codex-workspace-status").textContent(), codexNotLoggedInMessage);
  assert.deepEqual(await codexOptions("agent-config"), []);
  assert.equal(await page.locator("#agent-config-wire-model").isDisabled(), true);
  const patchesBeforeBlocked = (await patches()).length;
  await page.locator("#agent-config-form button.primary").click();
  const agentError = page.locator("#agent-config-form [data-form-error]");
  await agentError.waitFor();
  assert.equal(await agentError.textContent(), codexNotLoggedInMessage);
  assert.equal((await patches()).length, patchesBeforeBlocked);
  await page.selectOption("#agent-config-account", "managed:codex-1");
  assert.equal(await page.locator("#agent-config-wire-model").isEnabled(), true);
  assert.deepEqual(await codexOptions("agent-config"), ["managed-model"]);
  await page.locator("#agent-config-form button.primary").click();
  await page.waitForFunction(count => window.__patches.length === count + 2, patchesBeforeBlocked);
  assert.equal((await patches()).at(-1).body.account_mode, "managed");
  assert.equal((await patches()).at(-1).body.codex_account_id, "codex-1");
  assert.equal((await patches()).at(-1).body.wire_model, "managed-model");

  await page.evaluate(() => {
    sessionStorage.setItem("fixture.language", "zh-CN");
    sessionStorage.setItem("fixture.readOnly", "true");
  });
  await page.reload({waitUntil: "networkidle"});
  await page.locator("#takeover-task").click();
  await page.selectOption("#takeover-task-backend", "codex");
  await changeAndDetect("takeover-task", () => page.selectOption("#takeover-task-model-source", "official"), {capabilities: {codex: codexNotLoggedInProbe}});
  assert.equal(await page.locator("#takeover-task-codex-workspace-status").textContent(), codexNotLoggedInMessage);
  assert.deepEqual(await codexOptions("takeover-task"), []);
  assert.equal(await page.locator("#takeover-task-wire-model").isDisabled(), true);
  await page.locator('#task-takeover-form button[type="submit"]').click();
  await page.waitForFunction(expected => document.body.textContent?.includes(expected), codexNotLoggedInMessage);
  assert.deepEqual(await page.evaluate(() => window.__takeovers), []);
  await page.selectOption("#takeover-task-account", "managed:codex-1");
  assert.equal(await page.locator("#takeover-task-wire-model").isEnabled(), true);
  assert.deepEqual(await codexOptions("takeover-task"), ["managed-model"]);
  await page.locator('#task-takeover-form button[type="submit"]').click();
  await page.waitForFunction(() => window.__takeovers.length === 1);
  const managedTakeover = await page.evaluate(() => window.__takeovers[0]);
  assert.equal(managedTakeover.account_mode, "managed");
  assert.equal(managedTakeover.codex_account_id, "codex-1");
  assert.equal(managedTakeover.wire_model, "managed-model");

  await page.evaluate(() => {
    sessionStorage.removeItem("fixture.readOnly");
    sessionStorage.setItem("fixture.claudeHostLoggedOut", "true");
    sessionStorage.setItem("fixture.agent", JSON.stringify({
      backend: "claude", model_source: "claude_native", account_mode: "managed",
      claude_account_id: "claude-1", wire_model: "sonnet",
    }));
  });
  await page.reload({waitUntil: "networkidle"});
  if (await card.isVisible()) await card.click();
  await openDialog();
  const managedClaudeSelect = page.locator("#agent-config-account");
  assert.equal(await managedClaudeSelect.inputValue(), "managed:claude-1");
  assert.match(await managedClaudeSelect.locator("option:checked").textContent(), /Managed Claude/);
  assert.equal(await page.locator("#agent-config-claude-native-model").isEnabled(), true);
  await page.locator("#agent-config-form button.primary").click();
  await page.waitForFunction(() => window.__patches.length === 2);
  assert.equal((await patches()).at(-1).body.claude_account_id, "claude-1");
  assert.equal((await patches()).at(-1).body.account_mode, "managed");
  assert.equal((await patches()).at(-1).body.wire_model, "sonnet");

  assert.deepEqual(errors, [], "the Agent config dialog threw while being driven");
  console.log("Verified runtime Workspace detection, model refresh, stale responses, SSH trust, and manual refresh in Chromium");
} finally {
  await browser?.close();
  server.close();
}
