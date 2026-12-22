import assert from "node:assert/strict";
import {createServer} from "node:http";
import {readFile, mkdir} from "node:fs/promises";
import {resolve} from "node:path";
import {pathToFileURL} from "node:url";

const root = resolve(import.meta.dirname, "../..");
const tools = process.env.AHA_WEB_VALIDATION_DIR || resolve(root, ".tools/web-validation");
const {chromium} = await import(pathToFileURL(resolve(tools, "node_modules/playwright/index.mjs")));
const {default: binary} = await import(pathToFileURL(resolve(tools, "node_modules/@sparticuz/chromium/build/index.js")));
const output = resolve(tools, "screenshots");
await mkdir(output, {recursive: true});
const csp = (await readFile(resolve(root, "internal/httpapi/server.go"), "utf8")).match(/Set\("Content-Security-Policy", "([^"]+)"\)/)[1];

const bootstrap = `
window.__patch = null;
window.__onboard = null;
window.__resetMenus = null;
let channelRevision = 7;
let hook = {mode: "app", ready: true, revision: "", topics: false, configured: false, verified: false};
window.hookEvents = [];
window.groupAccessSaves = [];
const workspaceOptions = [{id: "ws-api", name: "main", project_id: "p-api", project_name: "API 服务", transport: "native", locality: "local"}];
let groupAccess = {chat_id: "oc_demo", workspace_id: "", knowledge_enabled: false, workspace_available: false};
let staleAccess = {chat_id: "oc_stale", workspace_id: "ws-gone", knowledge_enabled: false, workspace_available: false};
const json = (value, status = 200) => new Response(JSON.stringify(value), {status, headers: {"Content-Type": "application/json"}});
const instance = () => ({
  id: "channel-1", plugin_id: "feishu", provider_key: "feishu", owner_id: "owner-1", runtime_device_id: "device-1",
  name: "团队飞书", status: "ready", effective_availability: "available", revision: channelRevision,
  credential_configured: true, owner_bound: true, host_project_id: "project-1", host_workspace_id: "workspace-1",
  config: {}, created_at: "2026-10-22T00:00:00Z", updated_at: "2026-10-22T00:00:00Z"
});
const options = {
  mode: "existing_app", permission_catalog_version: 1,
  permissions: [
    {id: "messages_core", name: "基础消息与机器人身份", description: "基础权限", required: true, enabled: true},
    {id: "group_messages", name: "群聊消息", description: "群聊权限", required: false, enabled: true},
    {id: "cloud_docs_read", name: "云文档只读", description: "云文档权限", required: false, enabled: false},
    {id: "media", name: "图片与文件", description: "附件权限", required: false, enabled: false},
    {id: "cards", name: "交互卡片与菜单", description: "卡片权限", required: false, enabled: true},
  ],
};
window.fetch = async (input, init = {}) => {
  const url = new URL(typeof input === "string" ? input : input.url, location.origin);
  const path = url.pathname;
  const method = (init.method || "GET").toUpperCase();
  if (path === "/api/v1/auth/status") return json({authenticated: true, csrf_token: "csrf", owner: {id: "owner-1", username: "owner"}});
  if (path === "/api/v1/settings/general") return json({ok: true, general: {language: "zh-CN"}});
  if (path === "/api/v1/assistant") return json({assistant: {character: "gugugaga", name: "AHA", nickname: "AHA", enabled: true}, messages: [], models: [], tools: []});
  if (path === "/api/v1/channel-providers") return json({providers: [{id: "feishu", provider_key: "feishu", display_name: "飞书", package_version: "1.1.3", install_state: "installed", enabled: true, available: true, revision: 1}]});
  if (path === "/api/v1/channel-instances") return json({instances: [instance()]});
  if (path === "/api/v1/channel-instances/channel-1/onboarding-options") return json({options});
  if (path === "/api/v1/channel-instances/channel-1/conversations/groups/oc_demo/access" && method === "PUT") {
    const data = JSON.parse(init.body);
    window.groupAccessSaves.push(data);
    if (data.knowledge_enabled && !data.workspace_id) return json({error: "channel_group_knowledge_requires_workspace"}, 400);
    const option = workspaceOptions.find(item => item.id === data.workspace_id);
    groupAccess = {chat_id: "oc_demo", workspace_id: data.workspace_id, workspace_name: option?.name || "", project_id: option?.project_id || "", project_name: option?.project_name || "", knowledge_enabled: data.knowledge_enabled, workspace_available: Boolean(option)};
    return json({ok: true, group_access: groupAccess});
  }
  if (path === "/api/v1/channel-instances/channel-1/conversations/groups/oc_stale/access" && method === "PUT") {
    const data = JSON.parse(init.body);
    window.groupAccessSaves.push({chat: "oc_stale", ...data});
    const option = workspaceOptions.find(item => item.id === data.workspace_id);
    staleAccess = {chat_id: "oc_stale", workspace_id: data.workspace_id, workspace_name: option?.name || "", project_id: option?.project_id || "", project_name: option?.project_name || "", knowledge_enabled: data.knowledge_enabled, workspace_available: Boolean(option)};
    return json({ok: true, group_access: staleAccess});
  }
  if (path === "/api/v1/channel-instances/channel-1/conversations/groups/oc_demo/webhook") {
    if (method === "POST") {
      const data = JSON.parse(init.body);
      if (data.revision !== hook.revision) return json({error: "channel_revision_conflict"}, 409);
      window.hookEvents.push(data.action);
      if (data.action === "save") {
        hook.mode = data.mode;
        hook.topics = Boolean(data.topics);
        hook.configured = data.mode !== "app";
        if (data.address || !hook.configured) hook.verified = false;
        hook.wake_bot_id = hook.verified ? data.wake_bot_id : "";
        hook.signed = Boolean(data.signing_key);
        hook.cleanup_failed = data.mode === "app";
      }
      if (data.action === "test" && data.confirm_send) hook.awaiting_code = true;
      if (data.action === "confirm") {
        if (data.code !== "sample") return json({error: "feishu_webhook_code_invalid"}, 400);
        hook.awaiting_code = false;
        hook.verified = hook.wake_available = true;
        hook.wake_bots = [{id:"ou_one",name:"@@同名"}, {id:"ou_two",name:"@@同名"}];
      }
      hook.revision += "x";
    }
    return json({webhook: hook});
  }
  if (path === "/api/v1/channel-instances/channel-1/conversations" || path === "/api/v1/channel-instances/channel-1/conversations/refresh") return json({conversations: [
    {id: "dm-1", endpoint_kind: "assistant_dm", display_name: "Owner 私聊", status: "active", bound_task_id: "task-1", bound_task_code: "task-001", bound_task_title: "Task One", inbound_count: 3, outbound_count: 2, last_inbound_at: "2026-10-22T00:00:00Z", last_inbound_state: "processed", last_inbound_outcome: "delivered_to_task", last_outbound_at: "2026-10-22T00:00:01Z", last_outbound_state: "delivered"},
    {id: "group-1", group: {chat_id: "oc_demo", receive_all_messages: false}, group_access: groupAccess, endpoint_kind: "group_digital_human", display_name: "研发群", status: "active", inbound_count: 5, outbound_count: 4, last_inbound_at: "2026-10-22T00:00:02Z", last_inbound_state: "processed", last_inbound_outcome: "delivered_to_task", last_outbound_at: "2026-10-22T00:00:03Z", last_outbound_state: "delivered"},
    {id: "group-2", group: {chat_id: "oc_bound", receive_all_messages: false}, group_access: {chat_id: "oc_bound", workspace_id: "", knowledge_enabled: false, workspace_available: false, managed_by_task: true}, endpoint_kind: "group_digital_human", display_name: "绑定群", status: "active", bound_task_id: "task-2", bound_task_code: "task-002", inbound_count: 1, outbound_count: 0},
    {id: "group-3", group: {chat_id: "oc_stale", receive_all_messages: false}, group_access: staleAccess, endpoint_kind: "group_digital_human", display_name: "旧工作区群", status: "active", inbound_count: 0, outbound_count: 0}
  ], workspace_options: workspaceOptions});
  if (path === "/api/v1/channel-instances/channel-1/runtime-menus/reset" && method === "POST") {
    window.__resetMenus = {revision: channelRevision};
    channelRevision++;
    return json({command: {id: "reset-menu-command", kind: "reset_menu", state: "pending"}}, 202);
  }
  if (path === "/api/v1/channel-instances/channel-1" && method === "PATCH") {
    window.__patch = JSON.parse(init.body || "{}");
    channelRevision++;
    return json({instance: {...instance(), config: window.__patch.config || {}}});
  }
  if (path === "/api/v1/channel-instances/channel-1/onboarding-sessions" && method === "POST") {
    window.__onboard = JSON.parse(init.body || "{}");
    return json({onboarding: {id: "onboarding-1", instance_id: "channel-1", mode: "existing_app", status: "pending", step: "starting", expires_at: "2026-10-22T01:00:00Z"}}, 202);
  }
  if (path === "/api/v1/channel-onboarding-sessions/onboarding-1") return json({onboarding: {id: "onboarding-1", instance_id: "channel-1", mode: "existing_app", status: "qr_ready", step: "awaiting_scan", verification_url: "https://accounts.feishu.cn/qr", expires_at: "2026-10-22T01:00:00Z"}});
  if (path === "/api/v1/projects") return json({projects: [{id: "project-1", name: "Project One", project_type: "folder"}], has_more: false});
  if (path === "/api/v1/workspaces") return json({workspaces: [{id: "workspace-1", project_id: "project-1", name: "Local", read_only: false}]});
  if (path === "/api/v1/tasks") return json({tasks: [], has_more: false});
  if (path === "/api/v1/models") return json({models: []});
  if (path === "/api/v1/providers") return json({providers: []});
  if (path === "/api/v1/codex/accounts") return json({accounts: []});
  if (path === "/api/v1/knowledge") return json({knowledge: [], proposals: [], has_more: false});
  if (path === "/api/v1/knowledge/libraries") return json({libraries: []});
  if (path === "/api/v1/knowledge/indexes") return json({indexes: []});
  if (path === "/api/v1/skills") return json({skills: []});
  if (path.startsWith("/api/v1/")) return json({});
  return json({});
};
window.EventSource = class { constructor() {} close() {} addEventListener() {} };
sessionStorage.setItem("aha2.navigation", JSON.stringify({view: "channels"}));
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
  browser = await chromium.launch({executablePath: await binary.executablePath(), args: binary.args, headless: true});
  const page = await browser.newPage({viewport: {width: 1280, height: 900}});
  const errors = [];
  page.on("pageerror", error => errors.push(error.message));
  let accept = true;
  page.on("dialog", dialog => accept ? dialog.accept() : dialog.dismiss());
  await page.goto(url, {waitUntil: "networkidle"});
  await page.waitForSelector('[data-channel-onboard="channel-1"]', {timeout: 15000});
  await page.click('[data-channel-onboard="channel-1"]');
  await page.waitForSelector("#channel-onboarding-setup[open]");
  assert.equal(await page.locator('input[value="messages_core"]').isDisabled(), true);
  assert.equal(await page.locator('input[value="group_messages"]').isDisabled(), true);
  assert.equal(await page.locator('input[value="group_messages"]').isChecked(), true);
  assert.equal(await page.locator('input[value="group_message_read"]').count(), 0);
  assert.equal(await page.locator('input[value="cloud_docs_read"]').isChecked(), false);
  assert.equal(await page.locator('input[value="media"]').isDisabled(), false);
  assert.equal(await page.locator('input[value="media"]').isChecked(), false);
  assert.equal(await page.locator('input[name="channel_runtime_menu"]').count(), 0);
  assert.equal(await page.locator("[data-reset-runtime-menus]").count(), 1);
  assert.equal(await page.locator("[data-onboarding-confirm]").isDisabled(), false);
  assert.match(await page.locator("[data-onboarding-summary]").innerText(), /没有权限变更/);
  assert.match(await page.locator("[data-onboarding-summary]").innerText(), /仍会提交应用版本发布/);
  assert.match(await page.locator("[data-onboarding-confirm]").innerText(), /扫码并发布/);
  await page.click("[data-onboarding-confirm]");
  await page.waitForSelector("#channel-onboarding-dialog[open]");
  const noChangeOnboarding = await page.evaluate(() => window.__onboard);
  assert.deepEqual(noChangeOnboarding.permission_ids, ["messages_core", "group_messages", "cards"]);
  await page.locator("#channel-onboarding-dialog [data-onboarding-close]").click();
  await page.waitForSelector('[data-channel-onboard="channel-1"]');
  await page.click('[data-channel-onboard="channel-1"]');
  await page.waitForSelector("#channel-onboarding-setup[open]");
  await page.click("[data-reset-runtime-menus]");
  await page.waitForFunction(() => window.__resetMenus !== null);
  assert.equal((await page.evaluate(() => window.__resetMenus)).revision, 7);

  await page.evaluate(() => { window.__onboard = null; });
  await page.waitForSelector('[data-channel-onboard="channel-1"]');
  await page.click('[data-channel-onboard="channel-1"]');
  await page.waitForSelector("#channel-onboarding-setup[open]");
  await page.locator('input[value="cloud_docs_read"]').check();
  assert.equal(await page.locator("[data-onboarding-confirm]").isDisabled(), false);
  const summary = await page.locator("[data-onboarding-summary]").innerText();
  assert.match(summary, /本次请求：云文档只读/);
  assert.doesNotMatch(summary, /群消息|群聊引用/);
  assert.match(await page.locator("[data-onboarding-confirm]").innerText(), /扫码并发布/);
  await page.screenshot({path: resolve(output, "channel-onboarding-options.png")});
  await page.click("[data-onboarding-confirm]");
  await page.waitForFunction(() => window.__onboard !== null);
  const onboarding = await page.evaluate(() => window.__onboard);
  assert.deepEqual(onboarding.permission_ids, ["messages_core", "group_messages", "cloud_docs_read", "cards"]);
  assert.equal(Object.hasOwn(onboarding, "runtime_menu_keys"), false);
  await page.waitForSelector("#channel-onboarding-dialog[open]");
  assert.match(await page.locator("#channel-onboarding-dialog").innerText(), /扫码更新飞书权限/);
  assert.match(await page.locator("#channel-onboarding-dialog").innerText(), /自动提交应用版本发布/);
  assert.deepEqual(errors, []);

  await page.setViewportSize({width: 390, height: 844});
  await page.locator("#channel-onboarding-dialog [data-onboarding-close]").click();
  await page.click('[data-channel-onboard="channel-1"]');
  await page.waitForSelector("#channel-onboarding-setup[open]");
  assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth), true);
  await page.screenshot({path: resolve(output, "channel-onboarding-options-mobile.png")});
  await page.locator("#channel-onboarding-setup [data-setup-close]").first().click();
  await page.click('[data-channel-settings-open="channel-1"]');
  await page.waitForSelector("#channel-settings-dialog[open]");
  assert.equal(await page.locator("#channel-settings-dialog select[name=\"model_source\"]").count(), 1);
  assert.equal(await page.locator("#channel-settings-dialog select[name=\"model_id\"]").count(), 1);
  assert.equal(await page.locator("#channel-settings-dialog input[name=\"runtime_bot_display_name_override\"]").count(), 0);
  const settingsText = await page.locator("#channel-settings-dialog").innerText();
  assert.doesNotMatch(settingsText, /Knowledge 访问范围/);
  assert.match(settingsText, /群聊的只读工作区和知识库按群在「会话」里配置/);
  assert.equal(await page.locator("#channel-settings-dialog [data-channel-vault-knowledge], #channel-settings-dialog [name=\"include_global\"]").count(), 0);
  await page.click("#channel-settings-dialog [data-save]");
  await page.waitForSelector("#channel-settings-dialog", {state: "detached"});
  const savedConfig = await page.evaluate(() => window.__patch?.config || {});
  assert.ok(savedConfig.runtime_default);
  assert.equal(Object.hasOwn(savedConfig, "runtime_bot_display_name_override"), false);
  assert.equal(Object.hasOwn(savedConfig, "bot_dialogue_max_turns"), false);
  await page.click('[data-channel-conversations-open="channel-1"]');
  await page.waitForSelector("#channel-conversations-dialog[open]");
  await page.waitForSelector("#channel-conversations-dialog .channel-conversation-card");
  const conversationsText = await page.locator("#channel-conversations-dialog").innerText();
  assert.match(conversationsText, /私聊/);
  assert.match(conversationsText, /群聊/);
  assert.match(conversationsText, /task-001/);
  assert.match(conversationsText, /入站 3/);
  assert.match(conversationsText, /出站 4/);
  assert.match(conversationsText, /最近入站/);
  assert.match(conversationsText, /最近出站/);
  // Per-group access: a read-only workspace picker and a knowledge switch
  // that stays disabled until a workspace is picked; the bound group shows the
  // takeover hint instead.
  const demoAccess = page.locator('#channel-conversations-dialog [data-group-access="oc_demo"]');
  assert.match(await demoAccess.innerText(), /只读工作区[\s\S]*开启知识库[\s\S]*先选择项目工作区/);
  const workspacePicker = demoAccess.locator("[data-group-access-workspace]");
  const knowledgeSwitch = demoAccess.locator("[data-group-access-knowledge]");
  assert.equal(await workspacePicker.inputValue(), "");
  assert.equal(await knowledgeSwitch.isDisabled(), true);
  assert.match(await page.locator("#channel-conversations-dialog [data-group-access-managed]").innerText(), /已绑定普通任务，工作区和知识库由绑定任务接管/);
  assert.equal(await page.locator('#channel-conversations-dialog [data-group-access="oc_bound"]').count(), 0);
  await workspacePicker.selectOption("ws-api");
  await page.waitForFunction(() => !document.querySelector('[data-group-access="oc_demo"] [data-group-access-knowledge]').disabled);
  assert.match(await demoAccess.innerText(), /只读「API 服务」的项目知识库，不含全局知识/);
  await demoAccess.locator(".kv-skill-auto").click();
  await page.waitForFunction(() => window.groupAccessSaves.length === 2 && !document.querySelector('[data-group-access="oc_demo"] [data-group-access-knowledge]').disabled);
  await workspacePicker.selectOption("");
  await page.waitForFunction(() => window.groupAccessSaves.length === 3 && !document.querySelector('[data-group-access="oc_demo"] [data-group-access-workspace]').disabled);
  assert.deepEqual(await page.evaluate(() => window.groupAccessSaves), [
    {workspace_id: "ws-api", knowledge_enabled: false},
    {workspace_id: "ws-api", knowledge_enabled: true},
    {workspace_id: "", knowledge_enabled: false},
  ]);
  assert.equal(await knowledgeSwitch.isChecked(), false);
  assert.equal(await knowledgeSwitch.isDisabled(), true);
  assert.match(await page.locator("#channel-conversations-dialog").innerText(), /已保存，群里下一句起生效。/);
  // A group whose saved Workspace was deleted shows it as invalid until the
  // owner picks a valid one; the invalid entry then leaves the picker.
  const staleGroup = page.locator('#channel-conversations-dialog [data-group-access="oc_stale"]');
  const stalePicker = staleGroup.locator("[data-group-access-workspace]");
  assert.equal(await staleGroup.locator("option[data-group-access-stale]").count(), 1);
  assert.equal(await stalePicker.inputValue(), "ws-gone");
  await stalePicker.selectOption("ws-api");
  await page.waitForFunction(() => window.groupAccessSaves.length === 4 && !document.querySelector('[data-group-access="oc_stale"] [data-group-access-workspace]').disabled);
  assert.deepEqual((await page.evaluate(() => window.groupAccessSaves))[3], {chat: "oc_stale", workspace_id: "ws-api", knowledge_enabled: false});
  assert.equal(await staleGroup.locator("option[data-group-access-stale]").count(), 0);
  assert.equal(await stalePicker.inputValue(), "ws-api");
  assert.equal(await staleGroup.locator("[data-group-access-knowledge]").isDisabled(), false);
  assert.equal(await page.locator("[data-group-webhook]").count(), 3);
  await page.click('[data-group-webhook="oc_demo"]');
  const panel = page.locator(".channel-hook-dialog");
  const action = id => panel.locator('[data-hook-action="' + id + '"]').click();
  await panel.locator("[data-hook-mode]").selectOption("webhook");
  assert.match(await panel.innerText(), /未确认.*死信.*不会改用原机器人/);
  await panel.locator("[data-hook-mode]").selectOption("auto");
  await panel.locator("[data-hook-topics]").check();
  assert.ok(await panel.locator("[data-hook-wake]").isDisabled());
  assert.match(await panel.innerText(), /旧记录.*同一条消息里重新点选/);
  assert.match(await panel.innerText(), /不在原话题内/);
  assert.match(await panel.innerText(), /oc_demo/);
  await panel.locator("[data-hook-url]").fill("https://open.feishu.cn/open-apis/bot/v2/hook/synthetic-demo");
  await panel.locator("[data-hook-key]").fill("fixture-signing-key");
  await action("save");
  await panel.locator('[data-hook-action="test"]').waitFor();
  assert.equal(await panel.locator("[data-hook-url]").inputValue(), "");
  assert.equal(await panel.locator("[data-hook-key]").inputValue(), "");
  assert.equal(await page.evaluate(() => /synthetic-demo|fixture-signing-key/.test(JSON.stringify([localStorage, sessionStorage]) + document.body.innerHTML)), false);
  accept = false;
  await action("test");
  assert.deepEqual(await page.evaluate(() => window.hookEvents), ["save"]);
  accept = true;
  await action("test");
  await panel.locator("[data-hook-code]").fill("wrong");
  await action("confirm");
  await panel.getByText(/确认码错误/).waitFor();
  await panel.locator("[data-hook-code]").fill("sample");
  await action("confirm");
  await panel.getByText("已确认目标群").waitFor();
  const wake = panel.locator("[data-hook-wake]");
  const bot = panel.locator("[data-hook-bot]");
  await wake.check();
  assert.equal(await bot.inputValue(), "");
  await action("save");
  await panel.getByText("请先选择本群的备用机器人。").waitFor();
  await bot.selectOption("ou_two");
  assert.equal(await panel.locator("[data-hook-open-id]").innerText(), "ou_two");
  await action("save");
  await panel.locator("[data-hook-reload]").click();
  assert.ok(await wake.isChecked());
  assert.equal(await bot.inputValue(), "ou_two");
  for (const width of [390, 760, 1200]) {
    await page.setViewportSize({width, height: 844});
    assert.ok(await panel.evaluate(d => d.scrollWidth <= d.clientWidth && d.querySelector(".dialog-body").scrollWidth <= d.querySelector(".dialog-body").clientWidth));
  }
  await wake.uncheck();
  await action("save");
  await panel.locator("[data-hook-reload]").click();
  assert.ok(!await wake.isChecked());
  assert.ok(await bot.isHidden());
  await panel.locator("[data-hook-mode]").selectOption("app");
  await action("save");
  await panel.getByText("未设置备用机器人").waitFor();
  assert.match(await panel.innerText(), /已保存.*旧凭据.*无需重新提交/);
  assert.doesNotMatch(await panel.innerText(), /保存失败/);
  assert.deepEqual(await page.evaluate(() => window.hookEvents), ["save", "test", "confirm", "confirm", "save", "save", "save"]);
  await panel.locator("[data-hook-close]").first().click();
  await panel.waitFor({state: "detached"});
  assert.deepEqual(errors, []);
  await page.locator("#channel-conversations-dialog [data-close]").first().click();
  console.log("channel onboarding options verified");
} finally {
  await browser?.close();
  server.close();
}
