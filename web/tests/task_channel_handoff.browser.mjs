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
// The order of source reads and create requests, to check a read came first.
window.__log = [];
const json = (value, status = 200) => new Response(JSON.stringify(value), {status, headers: {"Content-Type": "application/json"}});
const MODEL = {id: "model-1", display_name: "Stub model", provider_id: "provider-1", source: "provider", backend: "codex", wire_model: "stub", default_env_group_id: "env-1", created_at: NOW, updated_at: NOW};
// Guide cases install window.__guide to answer creates that carry an operation id.
window.__fake = {json, tasks, base};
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
    window.__log.push("read");
    // __failSources: that many reads fail, as a refresh that could not load.
    if (window.__failSources > 0) {
      window.__failSources--;
      return json({ok: false, error: "list_task_clone_sources_failed"}, 500);
    }
    // A held read waits for the test, to model a slow refresh.
    if (window.__holdSources) {
      window.__holdSources = false;
      await new Promise(resume => { window.__releaseSources = resume; });
      window.__releaseSources = null;
    }
    const routes = Object.fromEntries(Object.entries(window.__routes).filter(([, list]) => list.length));
    return json({tasks, channel_routes: routes});
  }
  if (path === "/api/v1/tasks" && method === "POST") {
    const body = JSON.parse(init.body || "{}");
    window.__creates.push(body);
    window.__log.push("create");
    if (body.onboarding_operation_id && window.__guide) return window.__guide(body, body.onboarding_operation_id);
    const answer = window.__createAnswers.shift();
    // "then" changes the bindings while the server refuses, as a concurrent rebind would.
    if (answer) { answer.then?.(); return json(answer.body, answer.status); }
    const created = {...base, id: "t-new-" + window.__creates.length, code: "task-99" + window.__creates.length, title: body.title};
    tasks.unshift(created);
    return json({task: created, started: true, start_state: "started", start_message: "任务已创建并启动"});
  }
  if (path === "/api/v1/projects") return json({projects: [{id: "project-1", name: "Project One", project_type: "folder", channel_retired: false, knowledge_policy: "enabled"}], has_more: false});
  if (path === "/api/v1/workspaces") return json({workspaces: [{id: "workspace-1", project_id: "project-1", name: "WS One", root_path: "/tmp/ws", transport: "native", health: "ready", read_only: false, capabilities: {codex: {status: "ready", auth_status: "logged_in"}}}]});
  if (path === "/api/v1/models") return json({models: [MODEL]});
  if (path === "/api/v1/providers") return json({providers: [{id: "provider-1", name: "Provider", auth_style: "none"}]});
  if (path === "/api/v1/env-groups") return json({env_groups: [{id: "env-1", name: "Env", provider_id: "provider-1", backend: "codex", revision: 1, environment: {}, secret_refs: {}}]});
  const parts = path.split("/");
  if (parts[3] === "tasks" && parts.length === 5 && method === "GET") {
    window.__opened = parts[4];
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

// What the page says when the Task exists but something was not copied: the
// server's clone_warnings carry one prefix per part (channels, hardware).
// Each part is named for what it is, in the page's language; a detail the
// page does not know is kept as sent; a start failure said before stays.
// raw: the text each case must show as sent (the only Chinese the English
// page may show).
async function warningCases(browser, viewport, lang = "") {
  const en = lang === "en-US";
  const say = {
    channels: en ? "Task created, but its channels were not moved" : "任务已创建，但渠道未转移",
    hardware: en ? "Task created, but its hardware settings were not copied" : "任务已创建，但硬件配置未复制",
    other: en ? "Task created, but some settings were not copied" : "任务已创建，但有设置没有复制",
    changed: en ? "the channel bindings changed during the handoff; no channel was moved" : "交接期间渠道绑定已变化，没有转移任何渠道",
    // The words an older server used; a page never says them again.
    oldWords: en ? ["group"] : ["没有转移任何群", "部分群", "绑定了群"],
    unavailable: en ? "the channel service is unavailable" : "渠道服务不可用",
  };
  const LABEL = "飞书 A · 群聊 · 研发群";
  const SENT = `${LABEL} (conversation_id=conv-0000a1)`;
  const cases = [
    {name: "hardware only", warnings: ["硬件配置复制失败：disk gone"], has: [say.hardware, "disk gone"], not: [say.channels, say.other]},
    // The server says a binding change after the create without asking to
    // pick again, naming the changed groups as sent (label and ID kept).
    {name: "channels only", warnings: [`渠道配置复制失败：交接期间渠道绑定已变化，没有转移任何渠道：${SENT}`], has: [say.channels, say.changed, SENT], not: [say.hardware, say.other, "重新选择", "again", ...say.oldWords], raw: [SENT]},
    {name: "binding change without groups", warnings: ["渠道配置复制失败：交接期间渠道绑定已变化，没有转移任何渠道"], has: [say.channels, say.changed], not: [say.other, "重新选择", "again", ...say.oldWords]},
    // A server that still says "群" (the handoff may carry the private chat
    // too) is said in this server's words.
    {name: "channels only, server saying groups", warnings: [`渠道配置复制失败：交接期间群绑定已变化，没有转移任何群：${SENT}`], has: [say.channels, say.changed, SENT], not: [say.hardware, say.other, "重新选择", "again", ...say.oldWords], raw: [SENT]},
    {name: "binding change without groups, server saying groups", warnings: ["渠道配置复制失败：交接期间群绑定已变化，没有转移任何群"], has: [say.channels, say.changed], not: [say.other, "重新选择", "again", ...say.oldWords]},
    // An older server added the pre-create request to pick again; the page
    // says it the same way, without that request.
    {name: "channels only, older server", warnings: [`渠道配置复制失败：交接期间群绑定已变化，没有转移任何群，请重新选择：${LABEL}`], has: [say.channels, say.changed, LABEL], not: [say.hardware, say.other, "重新选择", "again", ...say.oldWords], raw: [LABEL]},
    {name: "channels only, pick-again wording", warnings: [`渠道配置复制失败：交接期间渠道绑定已变化，没有转移任何渠道，请重新选择：${LABEL}`], has: [say.channels, say.changed, LABEL], not: [say.hardware, say.other, "重新选择", "again", ...say.oldWords], raw: [LABEL]},
    // Only a known channel detail is said again; a hardware detail, an
    // unknown warning, or a channel detail that only starts like a known
    // one stays as sent.
    {name: "hardware detail like a channel one", warnings: ["硬件配置复制失败：渠道服务不可用"], has: [say.hardware, "渠道服务不可用"], not: [say.channels, "the channel service is unavailable"], raw: ["渠道服务不可用"]},
    {name: "unknown like a known detail", warnings: ["channel destination is not available yet"], has: [say.other, "channel destination is not available yet"], not: ["渠道目标不可用", "the channel destination"]},
    {name: "channel detail longer than a known one", warnings: ["渠道配置复制失败：channel destination is not available yet"], has: [say.channels, "channel destination is not available yet"], not: ["渠道目标不可用", "the channel destination"]},
    {name: "group-naming detail without groups", warnings: ["渠道配置复制失败：交接期间渠道绑定已变化，没有转移任何渠道，请重新选择后再试"], has: [say.channels, "交接期间渠道绑定已变化，没有转移任何渠道，请重新选择后再试"], not: en ? [say.changed] : [],
      raw: ["交接期间渠道绑定已变化，没有转移任何渠道，请重新选择后再试"]},
    {name: "channel detail named like an object key", warnings: ["渠道配置复制失败：toString"], has: [say.channels, "toString"], not: ["undefined"]},
    {name: "channel detail with more words", warnings: ["渠道配置复制失败：渠道服务不可用（维护中）"], has: [say.channels, "渠道服务不可用（维护中）"], not: en ? [say.unavailable] : [], raw: ["渠道服务不可用（维护中）"]},
    {name: "both", warnings: ["硬件配置复制失败：disk gone", "渠道配置复制失败：渠道服务不可用"], has: [say.hardware, "disk gone", say.channels, say.unavailable], not: [say.other]},
    // The guide's replay of an operation whose handoff did not finish.
    {name: "replay, picked channels missing", warnings: ["渠道交接没有完成：所选的部分渠道不在这个任务上，重试不会再次转移"],
      has: [say.channels, en ? "some picked channels are not on this Task, and a retry does not move them" : "所选的部分渠道不在这个任务上，重试不会再次转移"], not: [say.hardware, say.other, ...say.oldWords]},
    {name: "replay, picked groups missing, server saying groups", warnings: ["渠道交接没有完成：所选的部分群不在这个任务上，重试不会再次转移"],
      has: [say.channels, en ? "some picked channels are not on this Task, and a retry does not move them" : "所选的部分渠道不在这个任务上，重试不会再次转移"], not: [say.hardware, say.other, ...say.oldWords]},
    {name: "replay, default choice", warnings: ["这个任务现在没有任何渠道绑定：如果来源任务当时绑定了渠道，交接没有完成；重试不会再次转移"],
      has: [say.channels, en ? "if the source Task held channels then" : "如果来源任务当时绑定了渠道"], not: [say.hardware, say.other, ...say.oldWords]},
    {name: "replay, default choice, server saying groups", warnings: ["这个任务现在没有任何渠道绑定：如果来源任务当时绑定了群，交接没有完成；重试不会再次转移"],
      has: [say.channels, en ? "if the source Task held channels then" : "如果来源任务当时绑定了渠道"], not: [say.hardware, say.other, ...say.oldWords]},
    {name: "unknown", warnings: ["新的提示 something new"], has: [say.other, "新的提示 something new"], not: [say.channels, say.hardware], raw: ["新的提示 something new"]},
    // The start failure line is the first-install branch's to word (start_message).
    {name: "start failure and channels", warnings: ["渠道配置复制失败：渠道服务不可用"], start: "模拟启动失败 start-failed", has: ["模拟启动失败 start-failed", say.channels, say.unavailable], not: [say.hardware],
      raw: ["任务已创建，但首轮未能启动：模拟启动失败 start-failed"]},
    {name: "start failure and binding change", warnings: [`渠道配置复制失败：交接期间渠道绑定已变化，没有转移任何渠道：${SENT}`], start: "模拟启动失败 start-failed",
      has: ["模拟启动失败 start-failed", say.channels, say.changed, SENT], not: [say.hardware, "重新选择", "again"],
      raw: ["任务已创建，但首轮未能启动：模拟启动失败 start-failed", SENT]},
    // Without the handoff module (its chunk failed) the warnings are shown as
    // sent, still saying the Task exists.
    {name: "no handoff module", noModule: true, warnings: ["渠道配置复制失败：渠道服务不可用"], has: [en ? "Task created：" : "任务已创建：", "渠道配置复制失败：渠道服务不可用"], not: [say.channels],
      raw: ["渠道配置复制失败：渠道服务不可用"]},
    {name: "no handoff module, binding change", noModule: true, warnings: [`渠道配置复制失败：交接期间渠道绑定已变化，没有转移任何渠道：${SENT}`],
      has: [en ? "Task created：" : "任务已创建：", `渠道配置复制失败：交接期间渠道绑定已变化，没有转移任何渠道：${SENT}`], not: [say.channels, "重新选择", "again"],
      raw: [`渠道配置复制失败：交接期间渠道绑定已变化，没有转移任何渠道：${SENT}`]},
  ];
  for (const item of cases) {
    const label = `${viewport.width}${en ? " en" : ""} ${item.name}`;
    const page = await browser.newPage({viewport});
    const errors = [];
    page.on("pageerror", error => errors.push(error.message));
    if (item.noModule) await page.route(/task_channel_handoff\.js/, route => route.abort());
    await page.goto(lang ? `${url}?lang=${lang}` : url, {waitUntil: "networkidle"});
    await page.waitForSelector(".task-card", {timeout: 15000});
    if (item.noModule) {
      await page.locator('[data-dialog="task"]').first().click();
      await page.waitForSelector("#task-dialog[open]");
      await page.fill('#task-form input[name="title"]', "Continue work");
      await page.fill('#task-form textarea[name="request"]', "Pick up the chosen groups");
    } else {
      await openDialog(page);
      await page.locator("#task-channel-handoff [data-handoff-source]").selectOption("t-multi");
      await page.check('#task-channel-handoff input[value="conv-0000a1"]');
    }
    await page.evaluate(([warnings, start]) => window.__createAnswers.push({status: 201, body: {
      task: {id: "t-new-warn", code: "task-990", title: "Continue work", status: "active", project_id: "project-1", workspace_id: "workspace-1"},
      started: !start, ...(start ? {start_error: start, start_state: "start_failed", start_message: `任务已创建，但首轮未能启动：${start}`} : {start_state: "started", start_message: "任务已创建并启动"}), clone_warnings: warnings,
    }}), [item.warnings, item.start || ""]);
    await page.locator("#task-form button.primary").click();
    await page.waitForFunction(() => !document.querySelector("#task-dialog")?.open);
    const banner = page.locator(".banner.error");
    await banner.waitFor({timeout: 10000});
    const shown = await banner.innerText();
    for (const text of item.has) assert.ok(shown.includes(text), `${label}: "${text}" is missing from: ${shown}`);
    for (const text of item.not) assert.ok(!shown.includes(text), `${label}: "${text}" is shown in: ${shown}`);
    if (en) {
      let said = shown;
      for (const text of item.raw || []) {
        assert.ok(said.includes(text), `${label}: "${text}" is not shown as sent: ${shown}`);
        said = said.replace(text, "");
      }
      assert.doesNotMatch(said, /[\u4e00-\u9fff]/, `${label}: a known warning is shown in Chinese: ${shown}`);
    }
    assert.equal(await page.locator("#task-dialog[open]").count(), 0, `${label}: a warning reopened the create`);
    assert.equal(await page.evaluate(() => window.__creates.length), 1, `${label}: created again`);
    assert.deepEqual(errors, []);
    await page.close();
  }
}

// Refreshes after a refusal or a stale pick keep only what the owner picked,
// on the binding they picked it on. Each case starts on a fresh page whose
// "No channel" Task holds groups C and D.
async function refreshCases(browser, viewport, lang = "") {
  const C = "conv-0000c1", D = "conv-0000d1";
  const fresh = async () => {
    const page = await browser.newPage({viewport});
    const errors = [];
    page.on("pageerror", error => { errors.push(error.message); console.error("pageerror:", error.message); });
    await page.goto(lang ? `${url}?lang=${lang}` : url, {waitUntil: "networkidle"});
    await page.waitForSelector(".task-card", {timeout: 15000});
    await page.evaluate(([C, D]) => {
      const target = (id, instance, name) => ({route_id: "route-" + id, conversation_id: id, instance_id: "inst-" + instance, instance_name: instance, endpoint_kind: "group_digital_human", display_name: name});
      window.__routes["t-none"] = [target(C, "飞书 C", "测试群"), target(D, "飞书 D", "运维群")];
      window.__rebind = id => { const item = window.__routes["t-none"].find(target => target.conversation_id === id); item.route_id += "-again"; };
      window.__drop = id => { window.__routes["t-none"] = window.__routes["t-none"].filter(target => target.conversation_id !== id); };
    }, [C, D]);
    await openDialog(page);
    await page.locator("#task-channel-handoff [data-handoff-source]").selectOption("t-none");
    return {page, errors};
  };
  const picked = async page => (await targets(page)).map(item => `${item.id.slice(-2)}:${item.checked ? "on" : "off"}`).join(",");
  const submit = page => page.locator("#task-form button.primary").click();
  const errorIncludes = (page, text) => page.waitForFunction(text => document.querySelector("#task-form [data-form-error]")?.textContent.includes(text), text);
  // The server refuses the next create and, while refusing, applies fn to group id.
  const refuse = (page, fn, id) => page.evaluate(([fn, id]) => window.__createAnswers.push({
    status: 409, body: {ok: false, error: "channel_route_changed", message: "交接期间渠道绑定已变化，没有转移任何渠道，请重新选择"},
    then: () => window[fn](id),
  }), [fn, id]);
  const afterRefresh = async (page, reads) => page.waitForFunction(count => window.__sourceReads >= count + 2, reads);
  const pickedNote = page => page.locator("#task-channel-handoff [data-handoff-changed]");
  const en = lang === "en-US";

  // Only C picked; C leaves the source and only unpicked D remains. D stays
  // unpicked, and submitting again moves nothing instead of handing over D.
  {
    const {page, errors} = await fresh();
    assert.equal(await picked(page), "c1:off,d1:off");
    await page.check(`#task-channel-handoff input[value="${C}"]`);
    await page.evaluate(id => window.__drop(id), C);
    await submit(page);
    await errorIncludes(page, en ? "The source Task's channels changed" : "来源任务的渠道已变化");
    assert.equal(await picked(page), "d1:off", `${viewport.width}: a lone remaining group was picked for the owner`);
    await submit(page);
    await errorIncludes(page, en ? "Check the channels to move" : "请勾选要转到新任务的渠道");
    assert.equal(await creates(page), 0, `${viewport.width}: an unpicked group was handed over`);
    assert.deepEqual(errors, []);
    await page.close();
  }

  // C is rebound (same group, new binding) while the server refuses; the
  // refresh unpicks it with a notice and does not move the new binding.
  {
    const {page, errors} = await fresh();
    await page.check(`#task-channel-handoff input[value="${C}"]`);
    const reads = await page.evaluate(() => window.__sourceReads);
    await refuse(page, "__rebind", C);
    await submit(page);
    await afterRefresh(page, reads);
    await page.waitForFunction(() => document.querySelector("#task-channel-handoff [data-handoff-changed]")?.hidden === false);
    assert.equal(await picked(page), "c1:off,d1:off", `${viewport.width}: a rebound pick survived the refresh`);
    assert.match(await pickedNote(page).innerText(), /飞书 C/);
    assert.match(await pickedNote(page).innerText(), en ? /These channels' bindings changed and they were unchecked; pick them again/ : /这些渠道的绑定已变化，已取消勾选，请重新选择/);
    await submit(page);
    await errorIncludes(page, en ? "Check the channels to move" : "请勾选要转到新任务的渠道");
    assert.equal(await creates(page), 1, `${viewport.width}: the new binding was handed over without a new pick`);
    // Picking it again sends the new binding.
    await page.check(`#task-channel-handoff input[value="${C}"]`);
    await submit(page);
    await page.waitForFunction(() => !document.querySelector("#task-dialog")?.open);
    const sent = await page.evaluate(() => window.__creates.at(-1));
    assert.deepEqual([sent.clone_channel_conversation_ids, sent.clone_channel_route_ids], [[C], [`route-${C}-again`]]);
    assert.deepEqual(errors, []);
    await page.close();
  }

  // C and D picked; only D is rebound. C stays picked, D is unpicked and named.
  {
    const {page, errors} = await fresh();
    await page.check(`#task-channel-handoff input[value="${C}"]`);
    await page.check(`#task-channel-handoff input[value="${D}"]`);
    const reads = await page.evaluate(() => window.__sourceReads);
    await refuse(page, "__rebind", D);
    await submit(page);
    await afterRefresh(page, reads);
    await page.waitForFunction(() => document.querySelector("#task-channel-handoff [data-handoff-changed]")?.hidden === false);
    assert.equal(await picked(page), "c1:on,d1:off");
    assert.match(await pickedNote(page).innerText(), /飞书 D/);
    assert.doesNotMatch(await pickedNote(page).innerText(), /飞书 C/);
    await submit(page);
    await page.waitForFunction(() => !document.querySelector("#task-dialog")?.open);
    const sent = await page.evaluate(() => window.__creates.at(-1));
    assert.deepEqual([sent.clone_channel_conversation_ids, sent.clone_channel_route_ids], [[C], [`route-${C}`]]);
    assert.deepEqual(errors, []);
    await page.close();
  }

  // A slow refresh does not undo what the owner did meanwhile: a changed
  // pick, or a switched source, stays as the owner left it.
  for (const meanwhile of ["pick", "source"]) {
    const {page, errors} = await fresh();
    await page.check(`#task-channel-handoff input[value="${C}"]`);
    await page.check(`#task-channel-handoff input[value="${D}"]`);
    await refuse(page, "__rebind", D);
    await page.evaluate(() => { const answer = window.__createAnswers.at(-1); const then = answer.then; answer.then = () => { then(); window.__holdSources = true; }; });
    await submit(page);
    await page.waitForFunction(() => typeof window.__releaseSources === "function");
    if (meanwhile === "pick") await page.uncheck(`#task-channel-handoff input[value="${C}"]`);
    else await page.locator("#task-channel-handoff [data-handoff-source]").selectOption("t-single");
    await page.evaluate(() => window.__releaseSources());
    await page.waitForFunction(() => !window.__releaseSources);
    await page.waitForTimeout(200);
    if (meanwhile === "pick") {
      assert.equal(await picked(page), "c1:off,d1:on", `${viewport.width}: a slow refresh replaced the owner's pick`);
      // D was rebound: the next submit catches it and hands over nothing.
      const before = await creates(page);
      await submit(page);
      await errorIncludes(page, en ? "The source Task's channels changed" : "来源任务的渠道已变化");
      assert.equal(await creates(page), before);
      assert.equal(await picked(page), "c1:off,d1:off");
    } else {
      assert.equal(await page.locator("#task-channel-handoff [data-handoff-source]").inputValue(), "t-single", `${viewport.width}: a slow refresh switched the source back`);
      assert.equal(await picked(page), "s1:on");
    }
    assert.deepEqual(errors, []);
    await page.close();
  }
}

// A create the setup guide sent carries onboarding_operation_id; the server
// makes one Task per operation, answers the same content again with that
// Task and refuses other content naming it. When the answer to such a create
// is lost the groups may already have left the source: sending the same form
// again repeats the operation with the pairs it carried. Changing the pick,
// reopening the dialog, an explicit refusal and creates without an operation
// keep the usual checks.
async function guideCases(browser, viewport, lang = "") {
  const A1 = "conv-0000a1", A2 = "conv-0000a2", B1 = "conv-0000b1";
  const OP = "op_guide_000001";
  const en = lang === "en-US";
  const text = {
    unknown: en ? "The create's result is not known" : "创建结果还不确定",
    maybeMade: en ? "The last create's result is not known yet" : "上次创建的结果还不确定",
    changed: en ? "The source Task's channels changed" : "来源任务的渠道已变化",
    pick: en ? "Check the channels to move" : "请勾选要转到新任务的渠道",
    open: en ? "Open the original Task" : "打开原任务",
    notMoved: en ? "Task created, but its channels were not moved" : "任务已创建，但渠道未转移",
  };
  const fresh = async () => {
    const page = await browser.newPage({viewport});
    const errors = [];
    page.on("pageerror", error => { errors.push(error.message); console.error("pageerror:", error.message); });
    await page.goto(lang ? `${url}?lang=${lang}` : url, {waitUntil: "networkidle"});
    await page.waitForSelector(".task-card", {timeout: 15000});
    await page.evaluate(() => {
      window.__ops = {};
      window.__handoffs = 0;
      window.__made = 0;
      window.__modes = [];
      window.__guide = async (body, op) => {
        const {json, tasks, base} = window.__fake;
        const ids = body.clone_channel_conversation_ids || [];
        const routes = body.clone_channel_route_ids || [];
        const key = JSON.stringify([body.source_task_id || "", Boolean(body.clone_channel), ids.map((id, index) => `${id}/${routes[index] || ""}`).sort()]);
        const known = window.__ops[op];
        if (known) {
          if (known.key !== key) return json({ok: false, error: "onboarding_operation_conflict", message: "这次引导创建已经保存过，新填写的内容没有保存", kind: "task", object_id: known.task.id}, 409);
          const missing = known.moved ? [] : ids;
          // __replayStart: how the replay's start went (a queued first
          // message that failed to start answers started:false, start_error).
          return json({ok: true, task: known.task, replayed: true, started: true, start_state: "started", start_message: "任务已创建并启动", ...(window.__replayStart || {}), channel_handoff: {missing_conversation_ids: missing},
            clone_warnings: missing.length ? ["渠道交接没有完成：所选的部分渠道不在这个任务上，重试不会再次转移"] : []});
        }
        const mode = window.__modes.shift() || "ok";
        // drop: lost on the way, nothing made. refuse-same: refused for a
        // binding change the source does not show yet. busy: an earlier
        // attempt still holds the operation; nothing is known yet.
        if (mode === "drop") throw new TypeError("Failed to fetch");
        // held: answered only when the test releases it, with the answer it
        // names: "refuse" (a binding changed, nothing made), "made" (the
        // operation already made a Task) or "unknown" (a gateway 502).
        if (mode === "held") {
          const answer = await new Promise(resume => { window.__releaseGuide = resume; });
          if (answer === "refuse") return json({ok: false, error: "channel_route_changed", message: "旧请求：交接期间渠道绑定已变化"}, 409);
          if (answer === "made") return json({ok: false, error: "onboarding_operation_conflict", message: "旧请求：这次引导创建已经保存过", kind: "task", object_id: "t-guide-old"}, 409);
          return json({}, 502);
        }
        if (mode === "refuse-same") return json({ok: false, error: "channel_route_changed", message: "交接期间渠道绑定已变化，没有转移任何渠道，请重新选择"}, 409);
        if (mode === "busy") return json({ok: false, error: "onboarding_operation_in_progress", message: "上一次保存仍在处理，结果还不确定，请稍后重新读取"}, 409);
        if (mode === "refuse") {
          window.__routes[body.source_task_id] = window.__routes[body.source_task_id].map(target => target.conversation_id === ids[0] ? {...target, route_id: target.route_id + "-again"} : target);
          return json({ok: false, error: "channel_route_changed", message: "交接期间渠道绑定已变化，没有转移任何渠道，请重新选择"}, 409);
        }
        const task = {...base, id: `t-guide-${++window.__made}`, code: `task-80${window.__made}`, title: body.title};
        tasks.unshift(task);
        const moved = mode !== "cut";
        if (moved && body.clone_channel) {
          window.__handoffs++;
          window.__routes[body.source_task_id] = window.__routes[body.source_task_id].filter(target => !ids.includes(target.conversation_id));
        }
        window.__ops[op] = {key, task, moved};
        if (mode === "lose" || mode === "cut") throw new TypeError("Failed to fetch");
        if (mode === "502") return json({}, 502);
        return json({ok: true, task, started: true, start_state: "started", start_message: "任务已创建并启动", clone_warnings: []});
      };
    });
    await openDialog(page);
    await markGuide(page);
    await page.locator("#task-channel-handoff [data-handoff-source]").selectOption("t-multi");
    await page.check(`#task-channel-handoff input[value="${A1}"]`);
    await page.check(`#task-channel-handoff input[value="${B1}"]`);
    return {page, errors};
  };
  // What the guide's markOperation adds to its form as the submit goes out.
  // The guide does that in a capture listener that also strips the field
  // from a form its walk did not open, so this one (added later, so run
  // after it) sets the field on every submit of the task form.
  const markGuide = page => page.evaluate(op => {
    window.__guideOp = op;
    if (window.__guideMarker) return;
    window.__guideMarker = true;
    document.addEventListener("submit", event => {
      const form = event.target;
      if (!window.__guideOp || !(form instanceof HTMLFormElement) || form.id !== "task-form") return;
      let input = form.querySelector('input[name="onboarding_operation_id"]');
      if (!input) {
        input = document.createElement("input");
        input.type = "hidden";
        input.name = "onboarding_operation_id";
        form.prepend(input);
      }
      input.value = window.__guideOp;
    }, true);
  }, OP);
  const submit = page => page.locator("#task-form button.primary").click();
  const errorIncludes = (page, value) => page.waitForFunction(value => document.querySelector("#task-form [data-form-error]")?.textContent.includes(value), value);
  const closed = page => page.waitForFunction(() => !document.querySelector("#task-dialog")?.open);
  const picked = async page => (await targets(page)).filter(item => item.checked).map(item => item.id.slice(-2)).join(",");
  const sent = page => page.evaluate(() => window.__creates.map(body => ({op: body.onboarding_operation_id || "", ids: body.clone_channel_conversation_ids, routes: body.clone_channel_route_ids})));
  const counts = page => page.evaluate(() => ({made: window.__made, handoffs: window.__handoffs, creates: window.__creates.length}));
  const original = {op: OP, ids: [A1, B1], routes: [`route-${A1}`, `route-${B1}`]};

  // A: the create moved A1 and B1, then its answer was lost (or a gateway
  // answered 502). The picks stay as sent; sending again repeats the same
  // operation and pairs, and the Task it made opens. One Task, one handoff.
  for (const mode of ["lose", "502"]) {
    const {page, errors} = await fresh();
    await page.evaluate(mode => window.__modes.push(mode), mode);
    await submit(page);
    await errorIncludes(page, text.unknown);
    assert.equal(await picked(page), "a1,b1", `${viewport.width} ${mode}: the picks were cleared after an unknown outcome`);
    await submit(page);
    await closed(page);
    assert.deepEqual(await sent(page), [original, original], `${viewport.width} ${mode}: the retry did not repeat the operation`);
    assert.deepEqual(await counts(page), {made: 1, handoffs: 1, creates: 2});
    assert.equal(await page.evaluate(() => window.__opened), "t-guide-1");
    // The retry settled it: the "not known" note does not stay up beside it.
    assert.equal(await page.evaluate(value => document.body.innerText.includes(value), text.unknown), false, `${viewport.width} ${mode}: a stale "not known" note stayed after the retry`);
    // Nor does the operation still count as maybe created: the dialog opened
    // again on the same operation refuses a stale pick without that hint.
    await page.locator("#back-tasks").click().catch(() => undefined);
    await openDialog(page);
    await page.locator("#task-channel-handoff [data-handoff-source]").selectOption("t-multi");
    assert.equal(await picked(page), "a2");
    await page.evaluate(A2 => { window.__routes["t-multi"] = window.__routes["t-multi"].map(target => target.conversation_id === A2 ? {...target, route_id: target.route_id + "-again"} : target); }, A2);
    await submit(page);
    await errorIncludes(page, text.changed);
    assert.doesNotMatch(await formError(page), new RegExp(text.maybeMade), `${viewport.width} ${mode}: a finished operation still says it may have been created`);
    assert.equal((await counts(page)).creates, 2);
    assert.deepEqual(errors, []);
    await page.close();
  }

  // B: the Task was made but the groups did not move before the answer was
  // lost. The retry gets that Task back with a warning; nothing is moved for it.
  {
    const {page, errors} = await fresh();
    await page.evaluate(() => window.__modes.push("cut"));
    await submit(page);
    await errorIncludes(page, text.unknown);
    // The replay also says its start failed: the handoff warning must not
    // hide that, and neither reads as a reason to create again.
    await page.evaluate(() => { window.__replayStart = {started: false, start_state: "start_failed", start_message: "任务已创建，但首轮未能启动：模拟启动失败 start-failed", start_error: "模拟启动失败 start-failed"}; });
    await submit(page);
    await closed(page);
    await page.waitForFunction(value => document.body.innerText.includes(value), text.notMoved);
    const shown = await page.locator("body").innerText();
    assert.ok(shown.includes("模拟启动失败 start-failed"), `${viewport.width}: the handoff warning hid the start failure`);
    assert.equal(await page.locator("#task-dialog[open]").count(), 0, `${viewport.width}: a handoff warning reopened the create`);
    assert.deepEqual(await sent(page), [original, original]);
    assert.deepEqual(await counts(page), {made: 1, handoffs: 0, creates: 2});
    assert.deepEqual(await page.evaluate(() => window.__routes["t-multi"].map(target => target.conversation_id)), [A1, A2, B1], `${viewport.width}: groups moved for an unfinished handoff`);
    assert.deepEqual(errors, []);
    await page.close();
  }

  // C: after a lost answer the owner changes the pick. The old pick is not
  // sent; the stale pick is refused in place with a hint that the Task may
  // exist, and a new pick is refused by the server with a way to the Task.
  {
    const {page, errors} = await fresh();
    await page.evaluate(() => window.__modes.push("lose"));
    await submit(page);
    await errorIncludes(page, text.unknown);
    await page.uncheck(`#task-channel-handoff input[value="${B1}"]`);
    await submit(page);
    await errorIncludes(page, text.changed);
    assert.match(await formError(page), new RegExp(text.maybeMade));
    assert.equal((await counts(page)).creates, 1, `${viewport.width}: a changed pick sent the old selection`);
    await page.check(`#task-channel-handoff input[value="${A2}"]`);
    await submit(page);
    const open = page.locator("#task-form [data-form-error] [data-open-original-task]");
    await open.waitFor();
    assert.equal(await open.innerText(), text.open);
    assert.match(await formError(page), /这次引导创建已经保存过/);
    const box = await open.boundingBox();
    assert.ok(box && box.x >= 0 && box.x + box.width <= viewport.width, `${viewport.width}: the open button is off screen`);
    assert.deepEqual((await sent(page)).at(-1), {op: OP, ids: [A2], routes: [`route-${A2}`]});
    // The conflict settled the operation: a later stale pick is refused
    // without saying the Task may have been created.
    await page.evaluate(A2 => { window.__routes["t-multi"] = window.__routes["t-multi"].map(target => target.conversation_id === A2 ? {...target, route_id: target.route_id + "-again"} : target); }, A2);
    await submit(page);
    await errorIncludes(page, text.changed);
    assert.doesNotMatch(await formError(page), new RegExp(text.maybeMade), `${viewport.width}: a conflict left the "may have been created" hint`);
    assert.equal((await counts(page)).creates, 2);
    await page.locator("#task-dialog").evaluate(dialog => dialog.close());
    await openDialog(page);
    await markGuide(page);
    await page.locator("#task-channel-handoff [data-handoff-source]").selectOption("t-multi");
    await submit(page);
    await open.waitFor();
    await open.click();
    await closed(page);
    assert.equal(await page.evaluate(() => window.__opened), "t-guide-1");
    assert.deepEqual(await counts(page), {made: 1, handoffs: 1, creates: 3});
    assert.deepEqual(errors, []);
    await page.close();
  }

  // Reopening the dialog after a lost answer never brings the old pick back:
  // only the group left on the source is offered (and, as the one channel of
  // a just-chosen source, starts picked); sending it is a new choice.
  {
    const {page, errors} = await fresh();
    await page.evaluate(() => window.__modes.push("lose"));
    await submit(page);
    await errorIncludes(page, text.unknown);
    await page.locator("#task-dialog").evaluate(dialog => dialog.close());
    await openDialog(page);
    await markGuide(page);
    await page.locator("#task-channel-handoff [data-handoff-source]").selectOption("t-multi");
    assert.equal(await picked(page), "a2", `${viewport.width}: a reopened dialog kept the old pick`);
    await submit(page);
    await page.locator("#task-form [data-form-error] [data-open-original-task]").waitFor();
    assert.deepEqual((await sent(page)).at(-1), {op: OP, ids: [A2], routes: [`route-${A2}`]});
    assert.deepEqual(await counts(page), {made: 1, handoffs: 1, creates: 2});
    assert.deepEqual(errors, []);
    await page.close();
  }

  // D: the first attempt's answer is lost (nothing was made), the owner's
  // retry repeats it and is refused outright. The refused attempt's handoff
  // is never sent again: whatever the refresh shows (the same picks, or
  // nothing because it failed), the next submit reads the source first, so
  // a change since is caught and an unchanged pick goes out as checked now.
  // The refusal settles the operation: no "may have been created" hint after.
  for (const [refresh, change] of [["same", true], ["fail", true], ["same", false]]) {
    const label = `${viewport.width} ${refresh}/${change ? "changed" : "unchanged"}`;
    const {page, errors} = await fresh();
    await page.evaluate(() => window.__modes.push("drop", "refuse-same"));
    await submit(page);
    await errorIncludes(page, text.unknown);
    if (refresh === "fail") await page.evaluate(() => { window.__failSources = 1; });
    const readsBefore = await page.evaluate(() => window.__sourceReads);
    await submit(page);
    await errorIncludes(page, "交接期间渠道绑定已变化");
    await page.waitForFunction(count => window.__sourceReads > count, readsBefore);
    await page.waitForTimeout(300);
    assert.equal(await picked(page), "a1,b1", `${label}: the refresh did not show the same picks`);
    assert.deepEqual(await sent(page), [original, original], `${label}: the retry did not repeat the operation`);
    assert.equal(await page.evaluate(value => document.body.innerText.includes(value), text.unknown), false, `${label}: the "not known" note stayed after a refusal`);
    if (change) await page.evaluate(B1 => { window.__routes["t-multi"] = window.__routes["t-multi"].map(target => target.conversation_id === B1 ? {...target, route_id: target.route_id + "-again"} : target); }, B1);
    const mark = await page.evaluate(() => window.__log.length);
    await submit(page);
    if (change) {
      await errorIncludes(page, text.changed);
      assert.doesNotMatch(await formError(page), new RegExp(text.maybeMade), `${label}: a settled operation still says it may have been created`);
      assert.deepEqual(await page.evaluate(mark => window.__log.slice(mark), mark), ["read"], `${label}: the third submit did not read the source first, or sent the old handoff`);
      assert.deepEqual(await counts(page), {made: 0, handoffs: 0, creates: 2});
    } else {
      await closed(page);
      assert.deepEqual(await page.evaluate(mark => window.__log.slice(mark), mark), ["read", "create"], `${label}: the third submit did not read the source first`);
      assert.deepEqual((await sent(page)).at(-1), original, `${label}: an unchanged pick did not go out as checked`);
      assert.deepEqual(await counts(page), {made: 1, handoffs: 1, creates: 3});
      assert.equal(await page.evaluate(value => document.body.innerText.includes(value), text.unknown), false, `${label}: a stale "not known" note stayed`);
    }
    assert.deepEqual(errors, []);
    await page.close();
  }

  // E: the owner closes the dialog while a guide create is out and opens it
  // again, on the same dialog node or on a new one after the page redrew.
  // The old answer (refused, already made, or unknown) belongs to the earlier
  // opening: it writes no error, "Open the original Task" or hint into the
  // new form, keeps what the owner typed and picked there, and does not
  // refresh it; once the old request has finished, the new form sends.
  for (const path of ["same", "redrawn"]) {
    for (const answer of ["refuse", "made", "unknown"]) {
      const label = `${viewport.width} ${path}/${answer}`;
      const {page, errors} = await fresh();
      await page.evaluate(() => { window.__modes.push("held"); window.__oldForm = document.querySelector("#task-form"); });
      await submit(page);
      await page.waitForFunction(() => typeof window.__releaseGuide === "function");
      await page.locator("#task-dialog[open] .dialog-head [data-close]").click();
      await page.waitForFunction(() => !document.querySelector("#task-dialog")?.open);
      // A redraw while no dialog is open rebuilds the page, dialog included.
      if (path === "redrawn") await page.locator('[data-view="tasks"]:visible').first().click();
      await page.locator('[data-dialog="task"]').first().click();
      await page.waitForSelector("#task-dialog[open]");
      assert.equal(await page.evaluate(() => document.querySelector("#task-form") === window.__oldForm), path === "same", `${label}: not the dialog path under test`);
      await page.waitForFunction(() => document.querySelectorAll("#task-channel-handoff [data-handoff-source] option").length > 1);
      await page.fill('#task-form input[name="title"]', "New work");
      await page.fill('#task-form textarea[name="request"]', "A new request");
      await page.locator("#task-channel-handoff [data-handoff-source]").selectOption("t-multi");
      await page.check(`#task-channel-handoff input[value="${A2}"]`);
      const reads = await page.evaluate(() => window.__sourceReads);
      await page.evaluate(answer => window.__releaseGuide(answer), answer);
      // The old submit has run to its end (its finally cleared the busy mark).
      await page.waitForFunction(() => !window.__oldForm.dataset.submitting && !window.__oldForm.hasAttribute("aria-busy"));
      await page.waitForTimeout(300);
      assert.equal(await page.locator("#task-form [data-form-error]").count(), 0, `${label}: the old answer wrote an error into the new form: ${await page.locator("#task-form [data-form-error]").allInnerTexts()}`);
      assert.equal(await page.locator("#task-form [data-open-original-task]").count(), 0, `${label}: the old answer offered its Task in the new form`);
      assert.equal(await page.locator("#task-channel-handoff [data-handoff-changed]").isHidden(), true, `${label}: the old answer named changed picks`);
      assert.equal(await page.locator("#task-dialog[open]").count(), 1, `${label}: the old answer closed the new form`);
      assert.equal(await page.evaluate(() => window.__sourceReads), reads, `${label}: the old answer refreshed the new opening`);
      assert.equal(await page.inputValue('#task-form input[name="title"]'), "New work");
      assert.equal(await picked(page), "a2", `${label}: the new picks changed`);
      const button = page.locator("#task-form button.primary");
      assert.equal(await button.isEnabled(), true, `${label}: the new form's Create stayed busy`);
      await submit(page);
      await closed(page);
      const last = await page.evaluate(() => window.__creates.at(-1));
      assert.equal(last.title, "New work", `${label}: the new form did not send`);
      assert.deepEqual(last.clone_channel_conversation_ids, [A2]);
      assert.equal(await page.evaluate(() => window.__creates.length), 2);
      assert.deepEqual(errors, []);
      await page.close();
    }
  }

  // An attempt still in progress (409 onboarding_operation_in_progress) is
  // not a refusal: the operation and its picks stay for an explicit retry.
  {
    const {page, errors} = await fresh();
    await page.evaluate(() => window.__modes.push("busy"));
    await submit(page);
    await errorIncludes(page, text.unknown);
    assert.equal(await picked(page), "a1,b1", `${viewport.width} busy: the picks were cleared`);
    await submit(page);
    await closed(page);
    assert.deepEqual(await sent(page), [original, original], `${viewport.width} busy: the retry did not repeat the operation`);
    assert.deepEqual(await counts(page), {made: 1, handoffs: 1, creates: 2});
    assert.deepEqual(errors, []);
    await page.close();
  }

  // A guide create the server refused because a binding changed refreshes
  // the source as before: the stale pick is unpicked and named.
  {
    const {page, errors} = await fresh();
    await page.evaluate(() => window.__modes.push("refuse"));
    await submit(page);
    await page.waitForFunction(() => document.querySelector("#task-channel-handoff [data-handoff-changed]")?.hidden === false);
    assert.equal(await picked(page), "b1", `${viewport.width}: a refused pick survived`);
    assert.deepEqual(await counts(page), {made: 0, handoffs: 0, creates: 1});
    assert.deepEqual(errors, []);
    await page.close();
  }

  // An ordinary create (no operation) whose answer is a 502 refreshes and
  // checks the picks as before; nothing is held for a retry.
  {
    const page = await browser.newPage({viewport});
    await page.goto(lang ? `${url}?lang=${lang}` : url, {waitUntil: "networkidle"});
    await page.waitForSelector(".task-card", {timeout: 15000});
    await openDialog(page);
    await page.locator("#task-channel-handoff [data-handoff-source]").selectOption("t-multi");
    await page.check(`#task-channel-handoff input[value="${A1}"]`);
    const reads = await page.evaluate(() => window.__sourceReads);
    await page.evaluate(A1 => window.__createAnswers.push({status: 502, body: {}, then: () => { window.__routes["t-multi"] = window.__routes["t-multi"].filter(target => target.conversation_id !== A1); }}), A1);
    await submit(page);
    await page.waitForFunction(count => window.__sourceReads >= count + 2, reads);
    assert.equal(await picked(page), "", `${viewport.width}: an ordinary create kept a pick after a 502`);
    await submit(page);
    await errorIncludes(page, text.pick);
    assert.equal(await creates(page), 1);
    await page.close();
  }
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
    await page.evaluate(() => { window.__createAnswers.push({status: 201, body: {task: {id: "t-new-warn", code: "task-990", title: "Continue work", status: "active", project_id: "project-1", workspace_id: "workspace-1"}, started: true, start_state: "started", start_message: "任务已创建并启动", clone_warnings: ["渠道配置复制失败：模拟"]}}); });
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
    const beforeSingle = await creates(page);
    if (viewport.width === 1280) await page.locator('#task-form input[name="title"]').press("Enter");
    else await page.locator("#task-form").evaluate(form => form.requestSubmit());
    await page.waitForFunction(() => !document.querySelector("#task-dialog")?.open);
    assert.equal(await creates(page), beforeSingle + 1);
    const single = await page.evaluate(() => window.__creates.at(-1));
    assert.equal(single.start_mode, "immediate");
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
    await warningCases(browser, viewport);
    await refreshCases(browser, viewport);
    await guideCases(browser, viewport);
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
  await warningCases(browser, {width: 1280, height: 900}, "en-US");
  await refreshCases(browser, {width: 1280, height: 900}, "en-US");
  await guideCases(browser, {width: 1280, height: 900}, "en-US");
  console.log("channel handoff passed in English");
} finally {
  await browser?.close();
  server.close();
}
