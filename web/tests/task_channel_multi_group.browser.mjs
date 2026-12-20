// Browser check for a Task bound to several groups: list, add with the shared
// context and takeover confirmations, per-group contacts, unbind, Task switch,
// live route changes and the source/target labels in the conversation.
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

const now = new Date().toISOString();
// The status cards the server rebuilt for one mixed Turn (A acknowledged and
// answered, B's two topics, the private chat), written by the Go test
// TestStatusCardsKeepEachMessagesSource.
const statusCards = JSON.parse(await readFile(resolve(root, "web/tests/fixtures/multi_source_status_cards.json"), "utf8"))
  .map((card, index) => ({...card, task_id: "t-a", sequence: 10 + index}));
const bootstrap = `
const LANG = new URL(location.href).searchParams.get("lang") || "zh-CN";
const NOW = ${JSON.stringify(now)};
const taskA = {id: "t-a", code: "task-901", title: "Multi group", status: "waiting_user", project_id: "project-1", workspace_id: "workspace-1", channel_instance_id: "", collaboration_mode: "auto", max_agents: 3};
const taskB = {id: "t-b", code: "task-902", title: "Other task", status: "waiting_user", project_id: "project-1", workspace_id: "workspace-1", channel_instance_id: "", collaboration_mode: "auto", max_agents: 3};
// a1 and a2 share instance and name; b1 lives in another instance.
const conversations = {
  a1: {conversation_id: "a1", instance_id: "inst-a", instance_name: "飞书 A", provider_key: "feishu", endpoint_kind: "group_digital_human", display_name: "研发群", status: "active", updated_at: NOW},
  a2: {conversation_id: "a2", instance_id: "inst-a", instance_name: "飞书 A", provider_key: "feishu", endpoint_kind: "group_digital_human", display_name: "研发群", status: "active", updated_at: NOW},
  b1: {conversation_id: "b1", instance_id: "inst-b", instance_name: "飞书 B", provider_key: "feishu", endpoint_kind: "group_digital_human", display_name: "产品群", status: "active", updated_at: NOW},
  dm: {conversation_id: "dm", instance_id: "inst-a", instance_name: "飞书 A", provider_key: "feishu", endpoint_kind: "assistant_dm", display_name: "", status: "active", updated_at: NOW},
};
const owner = {a1: "t-a", b1: "t-a", a2: "t-b"};
const order = ["a1", "b1", "a2", "dm"];
const members = {
  a1: [{identity_link_id: "alice", display_name: "Alice A1", is_bot: false, source: "provider"}],
  a2: [{identity_link_id: "dora", display_name: "Dora A2", is_bot: false, source: "provider"}],
  b1: [{identity_link_id: "bob", display_name: "Bob B1", is_bot: false, source: "provider"}, {identity_link_id: "cara", display_name: "Cara B1", is_bot: false, source: "provider"}],
};
const contacts = {a1: [{identity_link_id: "alice", display_name: "Alice A1", collaboration_role: "APP", is_bot: false}], a2: [], b1: []};
const topics = {a1: [{thread_id: "omt_a1_topic", sender_name: "Alice A1", summary: "A1 话题", last_activity_at: NOW, inbound_count: 1, outbound_count: 1}], a2: [], b1: []};
window.__requests = [];
// A rebind elsewhere gives the group a new route ID.
window.__routeRev = {};
window.__setMembers = (id, list) => { members[id] = list; };
// Held requests wait until the test releases them, to model slow responses.
window.__holds = {};
window.__held = key => typeof window.__holds[key] === "function";
window.__release = key => { const resume = window.__holds[key]; delete window.__holds[key]; if (typeof resume === "function") resume(); };
const routeID = id => "route-" + id + (window.__routeRev[id] ? "-" + window.__routeRev[id] : "");
const routesFor = taskID => order.filter(id => owner[id] === taskID).map(id => ({
  id: routeID(id), conversation_id: id, instance_id: conversations[id].instance_id, target_task_id: taskID, state: "active", revision: 1,
  instance_name: conversations[id].instance_name, provider_key: "feishu", endpoint_kind: conversations[id].endpoint_kind,
  display_name: conversations[id].display_name, status: "active", contact_count: (contacts[id] || []).length, topic_count: (topics[id] || []).length,
}));
const channelState = (taskID, selected) => {
  const routes = routesFor(taskID);
  const current = routes.find(route => route.conversation_id === selected) || routes[0];
  const id = current?.conversation_id || "";
  return {
    destinations: order.map(key => ({...conversations[key], target_task_id: owner[key] || "", target_task_code: owner[key] === "t-b" ? "task-902" : owner[key] === "t-a" ? "task-901" : ""})),
    route: routes.length === 1 ? routes[0] : null, routes, selected_conversation_id: id,
    shared_context_notice: "同一任务的私聊和各群共享工作上下文：回复只发回来源会话，但不保证内容互不可见。保密范围不同请使用独立任务",
    contacts: contacts[id] || [], members: members[id] || [], topics: topics[id] || [],
  };
};
const conversationItems = [
  {id: "in-a1", task_id: "t-a", agent_id: "main", kind: "user_message", category: "chat", summary: "A1 的提问", created_at: NOW, sequence: 1,
    payload: {channel_context: {instance_name: "飞书 A", conversation_id: "a1", endpoint: "group_digital_human", chat_display_name: "研发群", thread_id: "omt_0000aaaa1111", actor: {display_name: "Alice A1"}}}},
  {id: "in-a2", task_id: "t-a", agent_id: "main", kind: "user_message", category: "chat", summary: "A2 的提问", created_at: NOW, sequence: 2,
    payload: {channel_context: {instance_name: "飞书 A", conversation_id: "a2", endpoint: "group_digital_human", chat_display_name: "研发群", actor: {display_name: "Dora A2"}}}},
  {id: "out-b1", task_id: "t-a", agent_id: "aha", from_agent_id: "aha", kind: "agent_channel_reply", category: "update", route_kind: "channel_route", summary: "回复 B1", created_at: NOW, sequence: 3,
    payload: {message: "B1 的回复", delivery_state: "provider_accepted", channel: {instance_name: "飞书 B", display_name: "产品群", endpoint_kind: "group_digital_human", thread_id: "omt_0000bbbb2222"}, recipient: {display_name: "Bob B1"}}},
  // The Owner private chat in the same Turn: no name, so it is named as such.
  {id: "in-dm", task_id: "t-a", agent_id: "main", kind: "user_message", category: "chat", summary: "私聊的提问", created_at: NOW, sequence: 4,
    payload: {channel_context: {instance_name: "飞书 A", conversation_id: "dm", endpoint: "assistant_dm", chat_display_name: "", actor: {display_name: "Owner"}}}},
  ...${JSON.stringify(statusCards)},
];
const detailFor = id => ({task: id === "t-b" ? taskB : taskA, turns: [],
  agents: [{task_id: id, agent_id: "main", role: "main", status: "idle", title: "Main", runtime_config_valid: true, unread_count: 0}],
  latest_round: null, hardware: [], memory: {}, permission_requests: []});
const json = (value, status = 200) => new Response(JSON.stringify(value), {status, headers: {"Content-Type": "application/json"}});
window.__setOwner = (id, taskID) => { if (taskID) owner[id] = taskID; else delete owner[id]; };
window.fetch = async (input, init = {}) => {
  const url = new URL(typeof input === "string" ? input : input.url, location.origin);
  const path = url.pathname;
  const method = (init.method || "GET").toUpperCase();
  const parts = path.split("/");
  if (path.includes("/channel")) window.__requests.push({method, path, query: url.search, body: init.body ? JSON.parse(init.body) : null});
  const holdKey = method === "PUT" ? "PUT" : method === "POST" && path.endsWith("/channel-routes") ? "POST" : method === "GET" && path.endsWith("/channel-routes") ? "GET:" + (url.searchParams.get("conversation_id") || "") : "";
  if (holdKey && window.__holds[holdKey] === true) await new Promise(resume => { window.__holds[holdKey] = resume; });
  if (path === "/api/v1/auth/status") return json({authenticated: true, csrf_token: "csrf", owner: {id: "owner-1", username: "owner"}});
  if (path === "/api/v1/settings/general") return json({ok: true, general: {language: LANG}});
  if (path === "/api/v1/assistant") return json({assistant: {character: "gugugaga", name: "AHA", nickname: "AHA", enabled: true}, messages: [], models: [], tools: []});
  if (path === "/api/v1/tasks" && method === "GET") return json({tasks: [taskA, taskB], has_more: false, counts: {status: {waiting_user: 2}, project: {"project-1": 2}, device: {local: 2}}});
  if (path === "/api/v1/projects") return json({projects: [{id: "project-1", name: "Project One", project_type: "folder", channel_retired: false, knowledge_policy: "enabled"}], has_more: false});
  if (path === "/api/v1/workspaces") return json({workspaces: [{id: "workspace-1", project_id: "project-1", name: "WS One", root_path: "/tmp/ws", transport: "native", health: "ready", read_only: false, capabilities: {}}]});
  if (path === "/api/v1/models" || path === "/api/v1/providers" || path === "/api/v1/env-groups") return json({models: [], providers: [], env_groups: []});
  if (path === "/api/v1/codex/accounts") return json({accounts: []});
  if (["t-a", "t-b"].includes(parts[4]) && parts.length === 5 && method === "GET") return json(detailFor(parts[4]));
  if (path.endsWith("/channel-routes") && method === "GET") return json(channelState(parts[4], url.searchParams.get("conversation_id") || ""));
  if (path.endsWith("/channel-routes") && method === "POST") {
    const body = JSON.parse(init.body || "{}");
    const id = body.conversation_id;
    const occupant = owner[id] && owner[id] !== parts[4] ? owner[id] : "";
    if ((body.takeover_from_task_id || "") !== occupant) return json({ok: false, error: "channel_route_occupant_changed", message: "binding changed"}, 409);
    const groups = routesFor(parts[4]).filter(route => route.endpoint_kind === "group_digital_human");
    if (groups.length && !body.shared_context_acknowledged) return json({ok: false, error: "channel_route_shared_context_required", message: "ack", notice: "ack"}, 409);
    owner[id] = parts[4];
    return json({route: routesFor(parts[4]).find(route => route.conversation_id === id), previous_task_id: occupant});
  }
  if (path.includes("/channel-routes/") && method === "DELETE") {
    delete owner[parts[6].replace(/^route-/, "").replace(/-\d+$/, "")];
    return json({ok: true});
  }
  if (path.endsWith("/channel-contacts") && method === "PUT") {
    const body = JSON.parse(init.body || "{}");
    // Like the server: only this Task's group, and only the binding the form was drawn for.
    if (owner[body.conversation_id] !== parts[4] || (body.route_id && body.route_id !== routeID(body.conversation_id))) {
      return json({ok: false, error: "channel_route_changed", message: "这个群的绑定已变化，联调人没有保存，请按当前绑定重新选择"}, 409);
    }
    contacts[body.conversation_id] = body.contacts.map(contact => ({...contact, display_name: contact.identity_link_id, is_bot: false}));
    return json({contacts: contacts[body.conversation_id]});
  }
  if (path === "/api/v1/tasks/t-a/agents/main/conversation") return json({conversation: {items: conversationItems, has_more: false, next_before: 0, latest_sequence: 14}});
  if (path.startsWith("/api/v1/tasks/") && path.endsWith("/agents/main/conversation")) return json({conversation: {items: [], has_more: false, next_before: 0, latest_sequence: 0}});
  return json({});
};
window.__sources = [];
window.__sequence = 100;
window.EventSource = class {
  constructor(url) { this.url = url; this.listeners = {}; window.__sources.push(this); }
  close() {}
  addEventListener(name, fn) { (this.listeners[name] ||= []).push(fn); }
};
window.__emit = type => {
  const sequence = ++window.__sequence;
  window.__sources.forEach(source => (source.listeners.update || []).forEach(fn => fn({data: JSON.stringify({sequence, type})})));
};
if (!sessionStorage.getItem("aha2.navigation")) sessionStorage.setItem("aha2.navigation", JSON.stringify({view: "tasks"}));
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

const requests = page => page.evaluate(() => window.__requests.splice(0));
const statusLines = page => page.locator(".aha-channel-status-card").evaluateAll(nodes => nodes.map(node => `${node.dataset.channelStatus} ${node.querySelector(":scope > p").innerText}`));
const formGroup = page => page.locator("#task-channel-contacts-form").getAttribute("data-conversation-id");
const routeItems = page => page.locator(".task-channel-route-pick strong").allInnerTexts();
const selected = page => page.locator('.task-channel-route-pick[aria-pressed="true"]').getAttribute("data-task-channel-select");

async function openTask(page, taskID) {
  await page.waitForSelector(`.task-card[data-task="${taskID}"]`, {timeout: 15000});
  await page.click(`.task-card[data-task="${taskID}"]`);
  await page.waitForSelector('[data-task-tool="channel"]', {timeout: 15000});
}

async function backToList(page) {
  await page.click("#back-tasks");
  await page.waitForSelector('.task-card[data-task="t-b"]', {timeout: 15000});
}

let browser;
try {
  browser = await chromium.launch({...launchOptions, headless: true});
  for (const viewport of [{width: 1280, height: 900}, {width: 390, height: 800}]) {
    const page = await browser.newPage({viewport});
    const errors = [];
    page.on("pageerror", error => { errors.push(error.message); console.error("pageerror:", error.message); });
    // Recorded on the Node side: evaluating in the page while a dialog is open blocks.
    const dialogs = [];
    page.on("dialog", dialog => { dialogs.push(dialog.message()); void dialog.accept(); });
    await page.goto(url, {waitUntil: "networkidle"});
    await openTask(page, "t-a");
    const label = viewport.width;

    // Source and target labels name the instance, the private chat or the
    // group with its tag, and the topic, so the two groups called 研发群 and
    // the private chat stay apart in one Turn.
    await page.waitForSelector('[data-message-id="in-a1"]', {timeout: 8000});
    assert.equal(await page.locator('[data-message-id="in-a1"] header strong').innerText(), "Alice A1 · 飞书 A · 研发群 · #a1 · 话题 aaaa1111");
    assert.equal(await page.locator('[data-message-id="in-a2"] header strong').innerText(), "Dora A2 · 飞书 A · 研发群 · #a2");
    assert.equal(await page.locator('[data-message-id="in-dm"] header strong').innerText(), "Owner · 飞书 A · Owner 私聊");
    assert.match(await page.locator('[data-message-id="out-b1"]').innerText(), /飞书 B · 产品群 · 话题 bbbb2222 · 回复 Bob B1/);
    assert.deepEqual(await statusLines(page), [
      "replied 团队飞书 · 研发群 · #urce-a · 话题 omt_a1 · 李四",
      "replied 团队飞书 · 研发群 · #urce-b · 话题 omt_b1 · 李四",
      "not_replied 团队飞书 · 研发群 · #urce-b · 话题 omt_b2 · 李四",
      "replied 团队飞书 · Owner 私聊 · Owner",
      "replied 团队飞书 · 研发群 · #urce-a · 话题 omt_a1 · 李四",
    ], `${label}: status card sources`);
    assert.match(await page.locator('[data-channel-status="not_replied"] header span').innerText(), /无需回复/);
    const cardOverflow = await page.locator(".aha-channel-status-card").evaluateAll(nodes => Math.max(...nodes.map(node => node.scrollWidth - node.clientWidth)));
    assert.ok(cardOverflow <= 1, `${label}: a status card overflows by ${cardOverflow}px`);
    await page.locator('[data-channel-status="not_replied"]').screenshot({path: resolve(output, `task-channel-status-cards-${label}.png`)});

    // Toolbar: several groups are summarised, not one picked.
    await page.waitForFunction(() => document.querySelector('[data-task-tool="channel"]')?.getAttribute("aria-label") === "已绑定 2 个渠道");
    await page.locator('[data-task-tool="channel"]').click();
    await page.waitForSelector("#task-channel-contacts-form", {timeout: 8000});
    // a1 and a2 share instance and name; both carry their conversation tag.
    assert.deepEqual(await routeItems(page), ["研发群 #a1", "产品群"], `${label}: bound list`);
    assert.equal(await selected(page), "a1");
    assert.equal(await formGroup(page), "a1");
    assert.match(await page.locator(".task-channel-route-item").first().innerText(), /飞书 A · 群聊 · 已连接 · 话题 1 · 联调人 1/);
    assert.equal(await page.locator("#task-channel-route-form select").inputValue(), "");
    assert.equal(await page.locator("#task-channel-route-form button").isDisabled(), true);
    assert.deepEqual(await page.locator("#task-channel-route-form select option").evaluateAll(nodes => nodes.map(node => node.value)), ["", "a2", "dm"]);
    assert.match(await page.locator('#task-channel-route-form option[value="a2"]').innerText(), /飞书 A · 群聊 · 研发群 · #a2 · 将从 task-902 接管/);
    assert.match(await page.locator(".task-channel-shared-note").innerText(), /同一任务的私聊和各群共享工作上下文/);
    const overflow = await page.locator(".task-channel-tool").evaluate(node => node.scrollWidth - node.clientWidth);
    assert.ok(overflow <= 1, `${label}: panel overflows by ${overflow}px`);
    await page.screenshot({path: resolve(output, `task-channel-multi-group-${label}.png`)});
    await requests(page);

    // Switch to b1: details reload for that group only.
    await page.click('[data-task-channel-select="b1"]');
    await page.waitForFunction(() => document.querySelector("#task-channel-contacts-form")?.dataset.conversationId === "b1");
    assert.deepEqual(await page.locator(".task-channel-member-text strong").allInnerTexts(), ["Bob B1", "Cara B1"]);
    assert.ok((await requests(page)).some(item => item.method === "GET" && item.query === "?conversation_id=b1"));
    // Saving contacts names b1, never a1.
    await page.check('#task-channel-contacts-form input[value="bob"]');
    await page.click('#task-channel-contacts-form button[type="submit"]');
    await page.waitForFunction(() => window.__requests.some(item => item.method === "PUT"));
    const put = (await requests(page)).find(item => item.method === "PUT");
    assert.equal(put.body.conversation_id, "b1");
    assert.deepEqual(put.body.contacts.map(contact => contact.identity_link_id), ["bob"]);
    await page.waitForFunction(() => document.querySelector("#task-channel-contacts-form")?.dataset.conversationId === "b1");
    await page.waitForFunction(() => document.querySelector("#task-channel-member-count")?.textContent.includes("已选 1"));

    // Unsaved contact edits survive a live refresh of the same group.
    const reloaded = async () => {
      const before = await page.evaluate(() => window.__requests.filter(item => item.method === "GET").length);
      return () => page.waitForFunction(count => window.__requests.filter(item => item.method === "GET").length > count && document.querySelector("#task-channel-contacts-form"), before);
    };
    const checkedMembers = () => page.locator('#task-channel-contacts-form input[name="contact_id"]:checked').evaluateAll(nodes => nodes.map(node => node.value));
    await page.check('#task-channel-contacts-form input[value="cara"]');
    await page.fill('#task-channel-contacts-form input[name="role_cara"]', "云端");
    // A focused text field defers redraws; leave it so the refresh really redraws.
    await page.locator('#task-channel-contacts-form input[name="role_cara"]').blur();
    await page.waitForSelector("[data-draft-pending]");
    let waitReload = await reloaded();
    await page.evaluate(() => window.__emit("channel_routes_changed"));
    await waitReload();
    await page.waitForSelector("[data-draft-pending]");
    assert.deepEqual(await checkedMembers(), ["bob", "cara"], `${label}: draft lost on refresh`);
    assert.equal(await page.locator('#task-channel-contacts-form input[name="role_cara"]').inputValue(), "云端");
    assert.match(await page.locator("#task-channel-member-count").innerText(), /已选 2/);

    // A drafted member who left the group is named, and is not saved.
    await page.evaluate(() => window.__setMembers("b1", [{identity_link_id: "bob", display_name: "Bob B1", is_bot: false, source: "provider"}]));
    waitReload = await reloaded();
    await page.evaluate(() => window.__emit("channel_routes_changed"));
    await waitReload();
    await page.waitForSelector("[data-draft-missing]");
    assert.match(await page.locator("[data-draft-missing]").innerText(), /这些已勾选的成员已不在群成员列表中，保存时不会包含：Cara B1/);
    await page.evaluate(() => window.__setMembers("b1", [{identity_link_id: "bob", display_name: "Bob B1", is_bot: false, source: "provider"}, {identity_link_id: "cara", display_name: "Cara B1", is_bot: false, source: "provider"}]));
    waitReload = await reloaded();
    await page.evaluate(() => window.__emit("channel_routes_changed"));
    await waitReload();
    await page.waitForFunction(() => !document.querySelector("[data-draft-missing]"));
    assert.deepEqual(await checkedMembers(), ["bob", "cara"]);

    // Another group never shows b1's draft; coming back to b1 does.
    await page.click('[data-task-channel-select="a1"]');
    await page.waitForFunction(() => document.querySelector("#task-channel-contacts-form")?.dataset.conversationId === "a1");
    assert.equal(await page.locator("[data-draft-pending]").count(), 0);
    assert.deepEqual(await checkedMembers(), ["alice"]);
    assert.equal(await page.locator('#task-channel-contacts-form input[name="role_alice"]').inputValue(), "APP");
    await page.click('[data-task-channel-select="b1"]');
    await page.waitForFunction(() => document.querySelector("#task-channel-contacts-form")?.dataset.conversationId === "b1");
    await page.waitForSelector("[data-draft-pending]");
    assert.deepEqual(await checkedMembers(), ["bob", "cara"]);

    // A slow save sends what was on screen; edits made meanwhile stay as a draft.
    await requests(page);
    await page.evaluate(() => { window.__holds.PUT = true; });
    await page.click('#task-channel-contacts-form button[type="submit"]');
    await page.waitForFunction(() => window.__held("PUT"));
    await page.uncheck('#task-channel-contacts-form input[value="bob"]');
    await page.evaluate(() => window.__release("PUT"));
    await page.waitForFunction(() => document.querySelector(".message")?.textContent.includes("联调人及身份已保存") || document.body.innerText.includes("联调人及身份已保存"));
    const slowPut = (await requests(page)).find(item => item.method === "PUT");
    assert.equal(slowPut.body.conversation_id, "b1");
    assert.deepEqual(slowPut.body.contacts, [{identity_link_id: "bob", collaboration_role: ""}, {identity_link_id: "cara", collaboration_role: "云端"}]);
    await page.waitForSelector("[data-draft-pending]");
    assert.deepEqual(await checkedMembers(), ["cara"], `${label}: edit made during the save was lost`);
    // Discarding returns to what the server holds.
    await page.click("#task-channel-discard-draft");
    await page.waitForFunction(() => document.querySelector("#task-channel-contacts-form") && !document.querySelector("[data-draft-pending]"));
    assert.deepEqual(await checkedMembers(), ["bob", "cara"]);

    // A save still in flight when its draft was discarded must not take a
    // draft made later: discard, visit another group, come back, edit, and
    // only then let the old save finish. Each edit below records the draft
    // exactly once, so with per-group numbering the new draft would get the
    // same version as the one the old save sent; versions are never reused.
    const toggle = (id, checked) => page.evaluate(([id, checked]) => {
      const input = document.querySelector(`#task-channel-contacts-form input[value="${id}"]`);
      input.checked = checked;
      input.dispatchEvent(new Event("change", {bubbles: true}));
    }, [id, checked]);
    await toggle("cara", false);
    await page.waitForSelector("[data-draft-pending]");
    await toggle("cara", true);
    await page.evaluate(() => { window.__holds.PUT = true; });
    await page.click('#task-channel-contacts-form button[type="submit"]');
    await page.waitForFunction(() => window.__held("PUT"));
    await page.click("#task-channel-discard-draft");
    await page.waitForFunction(() => document.querySelector("#task-channel-contacts-form") && !document.querySelector("[data-draft-pending]"));
    await page.click('[data-task-channel-select="a1"]');
    await page.waitForFunction(() => document.querySelector("#task-channel-contacts-form")?.dataset.conversationId === "a1");
    await page.click('[data-task-channel-select="b1"]');
    await page.waitForFunction(() => document.querySelector("#task-channel-contacts-form")?.dataset.conversationId === "b1");
    assert.equal(await page.locator("[data-draft-pending]").count(), 0);
    for (const [id, checked] of [["bob", false], ["cara", false], ["cara", true]]) await toggle(id, checked);
    await page.waitForSelector("[data-draft-pending]");
    waitReload = await reloaded();
    await page.evaluate(() => window.__release("PUT"));
    await waitReload();
    await page.waitForSelector("[data-draft-pending]");
    assert.deepEqual(await checkedMembers(), ["cara"], `${label}: a late save completion dropped a newer draft`);
    await page.click("#task-channel-discard-draft");
    await page.waitForFunction(() => document.querySelector("#task-channel-contacts-form") && !document.querySelector("[data-draft-pending]"));
    assert.deepEqual(await checkedMembers(), ["bob", "cara"]);

    // A rebind made elsewhere (new route) discards the draft with a notice.
    await page.uncheck('#task-channel-contacts-form input[value="cara"]');
    await page.waitForSelector("[data-draft-pending]");
    waitReload = await reloaded();
    await page.evaluate(() => { window.__routeRev.b1 = 2; window.__emit("channel_routes_changed"); });
    await waitReload();
    await page.waitForSelector("[data-draft-discarded]");
    assert.match(await page.locator("[data-draft-discarded]").innerText(), /绑定已变化，未保存的联调人修改已丢弃：飞书 B · 产品群/);
    assert.equal(await page.locator("[data-draft-pending]").count(), 0);
    assert.deepEqual(await checkedMembers(), ["bob", "cara"]);
    const noteOverflow = await page.locator(".task-channel-tool").evaluate(node => node.scrollWidth - node.clientWidth);
    assert.ok(noteOverflow <= 1, `${label}: draft notice overflows by ${noteOverflow}px`);
    await page.screenshot({path: resolve(output, `task-channel-draft-discarded-${label}.png`)});
    waitReload = await reloaded();
    await page.evaluate(() => { delete window.__routeRev.b1; window.__emit("channel_routes_changed"); });
    await waitReload();

    // A takeover by another Task drops the draft too; giving the group back
    // starts from the server's contacts.
    await page.uncheck('#task-channel-contacts-form input[value="bob"]');
    await page.waitForSelector("[data-draft-pending]");
    waitReload = await reloaded();
    await page.evaluate(() => { window.__setOwner("b1", "t-b"); window.__emit("channel_routes_changed"); });
    await waitReload();
    await page.waitForFunction(() => document.querySelectorAll(".task-channel-route-item").length === 1);
    assert.match(await page.locator("[data-draft-discarded]").innerText(), /飞书 B · 产品群/);
    await page.evaluate(() => { window.__setOwner("b1", "t-a"); window.__emit("channel_routes_changed"); });
    await page.waitForFunction(() => document.querySelectorAll(".task-channel-route-item").length === 2);
    await page.click('[data-task-channel-select="b1"]');
    await page.waitForFunction(() => document.querySelector("#task-channel-contacts-form")?.dataset.conversationId === "b1");
    assert.equal(await page.locator("[data-draft-pending]").count(), 0);
    assert.deepEqual(await checkedMembers(), ["bob", "cara"]);

    // A slow live refresh for b1 cannot replace a group picked meanwhile.
    await page.evaluate(() => { window.__holds["GET:b1"] = true; window.__emit("channel_routes_changed"); });
    await page.waitForFunction(() => window.__held("GET:b1"));
    await page.click('[data-task-channel-select="a1"]');
    await page.waitForFunction(() => document.querySelector("#task-channel-contacts-form")?.dataset.conversationId === "a1");
    await page.evaluate(() => window.__release("GET:b1"));
    await page.waitForTimeout(300);
    assert.equal(await formGroup(page), "a1", `${label}: stale group answer replaced the selection`);
    assert.equal(await selected(page), "a1");
    await page.click('[data-task-channel-select="b1"]');
    await page.waitForFunction(() => document.querySelector("#task-channel-contacts-form")?.dataset.conversationId === "b1");
    await requests(page);

    // a1 and a2 are in one instance, so they share Alice. A takeover of a1
    // falls back to a2; a1's unsaved edit must never be shown on or saved to a2.
    const alice = {identity_link_id: "alice", display_name: "Alice A1", is_bot: false, source: "provider"};
    const dora = {identity_link_id: "dora", display_name: "Dora A2", is_bot: false, source: "provider"};
    const formIs = id => page.waitForFunction(group => document.querySelector("#task-channel-contacts-form")?.dataset.conversationId === group, id);
    await page.evaluate(member => { window.__setMembers("a2", [member]); window.__setOwner("a2", "t-a"); window.__setOwner("b1", ""); window.__emit("channel_routes_changed"); }, alice);
    await page.waitForFunction(() => document.querySelector('[data-task-channel-select="a2"]') && document.querySelectorAll(".task-channel-route-item").length === 2);
    await page.click('[data-task-channel-select="a1"]');
    await formIs("a1");
    await page.fill('#task-channel-contacts-form input[name="role_alice"]', "固件");
    await page.locator('#task-channel-contacts-form input[name="role_alice"]').blur();
    await page.waitForSelector("[data-draft-pending]");
    await page.evaluate(() => { window.__setOwner("a1", "t-b"); window.__emit("channel_routes_changed"); });
    await formIs("a2");
    await page.waitForSelector("[data-draft-discarded]");
    assert.deepEqual(await checkedMembers(), [], `${label}: a1's picks showed on a2`);
    assert.equal(await page.locator('#task-channel-contacts-form input[name="role_alice"]').inputValue(), "");
    await requests(page);
    await page.click('#task-channel-contacts-form button[type="submit"]');
    await page.waitForFunction(() => window.__requests.some(item => item.method === "PUT"));
    let fallbackPut = (await requests(page)).find(item => item.method === "PUT");
    assert.deepEqual(fallbackPut.body, {contacts: [], conversation_id: "a2", route_id: "route-a2"}, `${label}: a2 save carried a1's values`);
    await page.waitForFunction(() => document.body.innerText.includes("联调人及身份已保存"));
    // While typing, the a1 form stays on screen (redraws wait for the field).
    // Its save still names a1 and that binding, and is refused.
    await page.evaluate(() => { window.__setOwner("a1", "t-a"); window.__emit("channel_routes_changed"); });
    await page.waitForFunction(() => document.querySelector('[data-task-channel-select="a1"]'));
    await page.click('[data-task-channel-select="a1"]');
    await formIs("a1");
    await page.fill('#task-channel-contacts-form input[name="role_alice"]', "云端");
    waitReload = await reloaded();
    await page.evaluate(() => { window.__setOwner("a1", "t-b"); window.__emit("channel_routes_changed"); });
    await waitReload();
    await requests(page);
    await page.evaluate(() => document.querySelector("#task-channel-contacts-form").requestSubmit());
    await page.waitForFunction(() => window.__requests.some(item => item.method === "PUT"));
    fallbackPut = (await requests(page)).find(item => item.method === "PUT");
    assert.equal(fallbackPut.body.conversation_id, "a1", `${label}: a typed edit was saved to ${fallbackPut.body.conversation_id}`);
    assert.equal(fallbackPut.body.route_id, "route-a1");
    await page.waitForSelector("[data-form-error]");
    assert.match(await page.locator("[data-form-error]").innerText(), /绑定已变化/);
    await page.locator('#task-channel-contacts-form input[name="role_alice"]').blur();
    await page.evaluate(() => window.__emit("channel_routes_changed"));
    await formIs("a2");
    assert.deepEqual(await checkedMembers(), []);
    await page.evaluate(member => {
      window.__setMembers("a2", [member]); window.__setOwner("a1", "t-a"); window.__setOwner("a2", "t-b"); window.__setOwner("b1", "t-a");
      window.__emit("channel_routes_changed");
    }, dora);
    await page.waitForFunction(() => document.querySelector('[data-task-channel-select="b1"]') && document.querySelectorAll(".task-channel-route-item").length === 2);
    await page.click('[data-task-channel-select="b1"]');
    await formIs("b1");
    await requests(page);

    // Add a2, which Task B holds: one confirmation names the takeover and the shared context.
    // The add is slow; a group picked meanwhile stays selected afterwards.
    dialogs.length = 0;
    await page.evaluate(() => { window.__holds.POST = true; });
    await page.selectOption("#task-channel-route-form select", "a2");
    assert.match(await page.locator("#task-channel-route-form button").innerText(), /从 task-902 接管/);
    await page.click('#task-channel-route-form button[type="submit"]');
    await page.waitForFunction(() => window.__held("POST"));
    await page.click('[data-task-channel-select="a1"]');
    await formIs("a1");
    await page.evaluate(() => window.__release("POST"));
    await page.waitForFunction(() => document.querySelectorAll(".task-channel-route-item").length === 3);
    assert.equal(dialogs.length, 1, `${label}: ${JSON.stringify(dialogs)}`);
    assert.match(dialogs[0], /该群当前绑定 task-902。继续会把它转到当前 Task，只转移这一个会话，不影响两个 Task 的其他绑定/);
    assert.match(dialogs[0], /同一任务的私聊和各群共享工作上下文：回复只发回来源会话，但不保证内容互不可见。保密范围不同请使用独立任务/);
    const post = (await requests(page)).find(item => item.method === "POST");
    assert.deepEqual(post.body, {conversation_id: "a2", takeover_from_task_id: "t-b", replace_existing: false, replace_route_ids: [], shared_context_acknowledged: true});
    await page.waitForTimeout(300);
    assert.equal(await formGroup(page), "a1", `${label}: a slow add moved the panel off the group picked meanwhile`);
    assert.deepEqual(await routeItems(page), ["研发群 #a1", "产品群", "研发群 #a2"]);
    assert.deepEqual(await page.locator("#task-channel-route-form select option").evaluateAll(nodes => nodes.map(node => node.value)), ["", "dm"]);

    // Unbind the selected group: only that group goes, the panel falls back to a1.
    await page.click('[data-task-channel-select="b1"]');
    await page.waitForFunction(() => document.querySelector("#task-channel-contacts-form")?.dataset.conversationId === "b1");
    await page.click('[data-task-channel-unbind="route-b1"]');
    await page.waitForFunction(() => document.querySelectorAll(".task-channel-route-item").length === 2);
    assert.match(dialogs.at(-1), /解绑「飞书 B · 群聊 · 产品群」？只影响这个渠道/);
    assert.equal(await page.locator('[data-task-channel-select="b1"]').count(), 0);
    await page.waitForFunction(() => document.querySelector("#task-channel-contacts-form")?.dataset.conversationId === "a1");
    assert.equal(await selected(page), "a1");

    // A route change made elsewhere (pet, another page) refreshes the open panel.
    await page.evaluate(() => { window.__setOwner("a2", "t-b"); window.__emit("channel_routes_changed"); });
    await page.waitForFunction(() => document.querySelectorAll(".task-channel-route-item").length === 1);
    assert.deepEqual(await routeItems(page), ["研发群 #a1"]);

    // Switching Tasks keeps nothing from Task A's panel.
    // An unsaved edit on Task A is not carried to Task B.
    await page.uncheck('#task-channel-contacts-form input[value="alice"]');
    await page.waitForSelector("[data-draft-pending]");
    // An add still in flight when the page moves to Task B must not reload
    // Task B with Task A's group.
    await page.evaluate(() => { window.__holds.POST = true; });
    await page.selectOption("#task-channel-route-form select", "b1");
    await page.click('#task-channel-route-form button[type="submit"]');
    await page.waitForFunction(() => window.__held("POST"));
    await backToList(page);
    await openTask(page, "t-b");
    await page.locator('[data-task-tool="channel"]').click().catch(() => undefined);
    await page.waitForSelector("#task-channel-route-form", {timeout: 8000});
    await page.waitForFunction(() => document.querySelectorAll(".task-channel-route-item").length === 1);
    assert.equal(await selected(page), "a2");
    assert.equal(await formGroup(page), "a2");
    assert.deepEqual(await page.locator(".task-channel-member-text strong").allInnerTexts(), ["Dora A2"]);
    assert.equal(await page.locator('[data-task-channel-select="a1"]').count(), 0);
    await page.evaluate(() => window.__release("POST"));
    await page.waitForTimeout(600);
    assert.equal(await formGroup(page), "a2");
    const switchRequests = (await requests(page)).filter(item => item.method === "GET" && item.path === "/api/v1/tasks/t-b/channel-routes");
    // The first read carries no group; later reads only name Task B's own group.
    assert.ok(switchRequests.length > 0 && switchRequests[0].query === "" && switchRequests.every(item => ["", "?conversation_id=a2"].includes(item.query)), `${label}: Task B asked for ${JSON.stringify(switchRequests)}`);

    // Restore Task A for the next viewport.
    await page.evaluate(() => { window.__setOwner("b1", "t-a"); window.__setOwner("a2", "t-b"); window.__setOwner("a1", "t-a"); });
    // Task A's draft does not come back after visiting Task B.
    await backToList(page);
    await openTask(page, "t-a");
    await page.locator('[data-task-tool="channel"]').click().catch(() => undefined);
    await page.waitForFunction(() => document.querySelector("#task-channel-contacts-form")?.dataset.conversationId === "a1");
    assert.equal(await page.locator("[data-draft-pending]").count(), 0, `${label}: Task A draft survived a Task switch`);
    assert.deepEqual(await checkedMembers(), ["alice"]);
    assert.deepEqual(errors, []);
    await page.close();
    console.log(`multi-group channel panel passed at ${label}px`);
  }

  // English: the new copy is translated.
  const page = await browser.newPage({viewport: {width: 1280, height: 900}});
  await page.goto(`${url}?lang=en-US`, {waitUntil: "networkidle"});
  await openTask(page, "t-a");
  await page.waitForSelector('[data-message-id="in-dm"]', {timeout: 8000});
  assert.equal(await page.locator('[data-message-id="in-dm"] header strong').innerText(), "Owner · 飞书 A · Owner direct chat");
  assert.deepEqual(await statusLines(page), [
    "replied 团队飞书 · 研发群 · #urce-a · Topic omt_a1 · 李四",
    "replied 团队飞书 · 研发群 · #urce-b · Topic omt_b1 · 李四",
    "not_replied 团队飞书 · 研发群 · #urce-b · Topic omt_b2 · 李四",
    "replied 团队飞书 · Owner direct chat · Owner",
    "replied 团队飞书 · 研发群 · #urce-a · Topic omt_a1 · 李四",
  ]);
  assert.match(await page.locator('[data-channel-status="not_replied"] header span').innerText(), /No reply needed/);
  await page.waitForFunction(() => document.querySelector('[data-task-tool="channel"]')?.getAttribute("aria-label")?.includes("2"));
  await page.locator('[data-task-tool="channel"]').click();
  await page.waitForSelector("#task-channel-contacts-form", {timeout: 8000});
  await page.waitForFunction(() => document.querySelector(".task-channel-bound h3")?.textContent.includes("Bound channels"));
  assert.match(await page.locator(".task-channel-shared-note").innerText(), /A Task's private chat and groups share its working context/);
  assert.match(await page.locator(".task-channel-route-item").first().innerText(), /飞书 A · Group chat · Connected · Topic 1 · Contacts 1/);
  assert.match(await page.locator('label:has(select[name="conversation_id"])').innerText(), /Add channel/);
  // Draft notices in English.
  await page.fill('#task-channel-contacts-form input[name="role_alice"]', "Firmware");
  await page.locator('#task-channel-contacts-form input[name="role_alice"]').blur();
  await page.waitForFunction(() => document.querySelector("[data-draft-pending]")?.textContent.includes("Unsaved contact changes"));
  assert.match(await page.locator("#task-channel-discard-draft").innerText(), /Discard changes/);
  await page.evaluate(() => { window.__setMembers("a1", []); window.__emit("channel_routes_changed"); });
  await page.waitForFunction(() => document.querySelector("[data-draft-missing]")?.textContent.includes("These selected members are no longer in the group and will not be saved"));
  assert.match(await page.locator("[data-draft-missing]").innerText(), /Alice A1/);
  await page.evaluate(() => { window.__setOwner("a1", "t-b"); window.__emit("channel_routes_changed"); });
  await page.waitForFunction(() => document.querySelector("[data-draft-discarded]")?.textContent.includes("The binding changed; unsaved contact changes were discarded"));
  await page.close();
  console.log("multi-group channel panel passed in English");
} finally {
  await browser?.close();
  server.close();
}
