import assert from "node:assert/strict";
import {createServer} from "node:http";
import {readFile} from "node:fs/promises";
import {resolve} from "node:path";
import {pathToFileURL} from "node:url";

const root = resolve(import.meta.dirname, "../..");
const tools = process.env.AHA_WEB_VALIDATION || resolve(root, ".tools/web-validation");
const {chromium} = await import(pathToFileURL(process.env.AHA_PLAYWRIGHT_MODULE || resolve(tools, "node_modules/playwright/index.mjs")));
const build = resolve(root, "web/build");
const at = "2026-12-02T01:57:52.0938287Z";
const projects = [
  {id: "p1", name: "First project", project_type: "folder", task_count: 81, active_task_count: 13},
  {id: "p2", name: "Older project", project_type: "folder", task_count: 17, active_task_count: 2},
];
const searchTask = {id: "old", code: "task-70", title: "Hardware report", status: "active", project_id: "p2", workspace_id: "w1",
  created_at: at, current_goal: "## Bringup\n**Ready** with `UART` and [logs](https://example.test/logs)"};
const initialTask = {...searchTask, id: "new", code: "task-100", title: "Initial page task", project_id: "p1", workspace_id: "w0", current_goal: ""};
const workspace = {name: "Local", root_path: "/tmp/ws", locality: "local", transport: "native", health: "ready",
  capabilities: {codex: {status: "ready"}}};
const hardware = [
  {id: "kit", description: "Control board", mode: "network", access: "read_only",
    network: {protocol: "ssh", host: "fixture.test", port: 22}, notes: "bench two"},
  {id: "uart", description: "Serial adapter", mode: "serial", access: "read_only", serial: {device: "/dev/ttyUSB0"}},
];
const channel = {id: "channel-1", name: "Fixture channel", provider_key: "feishu", status: "ready", owner_bound: true,
  config: {channel_permission_ids: ["group_message_read"], runtime_feishu_non_mention_bot_topic_at: at}};
const body = (response, value, status = 200) => response.writeHead(status, {"Content-Type": "application/json"}).end(JSON.stringify(value));
const requests = [];
let searchTaskDeleted = false;
let allowDeletedTaskSearch = Promise.resolve();
const server = createServer(async (request, response) => {
  try {
    const url = new URL(request.url, "http://localhost");
    const path = url.pathname;
    if (path === "/") return response.end(await readFile(resolve(build, "index.html")));
    if (!path.startsWith("/api/v1/")) {
      if (path.endsWith(".js")) response.setHeader("Content-Type", "text/javascript");
      if (path.endsWith(".css")) response.setHeader("Content-Type", "text/css");
      return response.end(await readFile(resolve(build, "." + path)));
    }
    if (path === "/api/v1/auth/status") return body(response, {authenticated: true, csrf_token: "fixture", owner: {username: "owner"}});
    if (path === "/api/v1/settings/general") return body(response, {general: {language: "en-US"}});
    if (path === "/api/v1/settings/knowledge-vault") return body(response, {settings: {
      enabled: true, configured: true, entry_count: 10, index_ready: true, vault_initialized: true,
      vault_path: "/srv/knowledge", index_path: "/srv/index.db", rebuilt_at: at,
      readiness: {status: "degraded", can_enable: true, unbound_projects: ["p1"],
        checks: [{id: "manifest_binding", status: "warn"}, {id: "index_schema", status: "ok"}]},
      legacy: {entries: 4, skills: 1},
    }});
    if (path === "/api/v1/settings/sync") return body(response, {sync: {enabled: true, endpoint: "https://sync.example.test", token_configured: true, device_name: "Laptop", device_id: "device-1", interval_seconds: 300}});
    if (path === "/api/v1/settings/sync/conflicts") return body(response, {conflicts: []});
    if (path === "/api/v1/prompts/templates") return body(response, {templates: Array.from({length: 30}, (_, i) => ({
      id: `context.${i}`, name: `Template ${i}`, source: "builtin", content: "Demo\n".repeat(150), layer: "context", version: 1,
    }))});
    if (path === "/api/v1/mcp-servers") return body(response, {servers: []});
    if (path === "/api/v1/system/data") return body(response, {inventory: {data_dir: "/srv/custom", total_bytes: 1, categories: []}});
    if (path === "/api/v1/system/update" || path === "/api/v1/system/update/check") return body(response, {current_version: "1", latest_version: "2", has_update: true, status: {state: "idle"}});
    if (path === "/api/v1/settings/proxy") return body(response, {proxy: {mode: "off", no_proxy: "localhost"}, managed: {profiles: []}});
    if (path === "/api/v1/settings/sync/status") return body(response, {state: {last_error: "timeout"}, run: {running: false}});
    if (path === "/api/v1/settings/security") return body(response, {security: {validate_origin: false, access_scope: "lan"}});
    if (path === "/api/v1/assistant") return body(response, {assistant: {character: "none", enabled: false}, messages: []});
    if (path === "/api/v1/system") return body(response, {system: {web_version: "fixture", started_at: at}});
    if (path === "/api/v1/projects") return body(response, {projects: url.searchParams.has("limit") ? projects.slice(0, 1) : projects,
      active_task_count: 15, has_more: url.searchParams.has("limit"), next_cursor: "cursor"});
    if (path === "/api/v1/workspaces") return body(response, {workspaces: [{...workspace, id: "w0", project_id: "p1"}, {...workspace, id: "w1", project_id: "p2"}]});
    if (path === "/api/v1/tasks" && request.method === "POST") {
      let data = "";
      for await (const chunk of request) data += chunk;
      requests.push(JSON.parse(data));
      return body(response, {task: {...searchTask, status: "draft"}}, 201);
    }
    if (path === "/api/v1/tasks") {
      const query = url.searchParams.get("q");
      if (query && searchTaskDeleted) await allowDeletedTaskSearch;
      return body(response, {tasks: query ? (searchTaskDeleted ? [] : [searchTask]) : [initialTask], counts: {status: {active: 15}, project: {p1: 81, p2: 17}, device: {local: 98}}});
    }
    if (path === "/api/v1/tasks/old" && request.method === "DELETE") {
      searchTaskDeleted = true;
      return body(response, {ok: true});
    }
    if (path === "/api/v1/tasks/old") return body(response, {task: {...searchTask, status: "draft"}, agents: [], rounds: [], turns: []});
    if (path === "/api/v1/models") return body(response, {models: [{id: "model", display_name: "Fixture", backend: "codex", source: "provider", wire_model: "fixture"}]});
    if (path === "/api/v1/knowledge-vault/libraries") return body(response, {enabled: true, index_ready: true, libraries: [
      {id: "global", kind: "global", count: 7}, {id: "project:p1", kind: "project", count: 11}, {id: "archive", kind: "archive", count: 99},
    ]});
    if (path === "/api/v1/hardware-resources") return body(response, {resources: hardware});
    if (path === "/api/v1/hardware-resources/kit/test") return body(response, {checks: {tcp: true}});
    if (path === "/api/v1/hardware-resources/uart/test") return body(response, {checks: {serial: false}});
    if (path === "/api/v1/channel-instances") return body(response, {instances: [channel]});
    if (path === "/api/v1/channel-providers") return body(response, {plugins: []});
    return body(response, {ok: true});
  } catch {
    response.writeHead(404).end();
  }
});

await new Promise(done => server.listen(0, "127.0.0.1", done));
const base = "http://127.0.0.1:" + server.address().port;
async function verifySyncSettings(page, width) {
  let stored = {enabled: false, endpoint: "", device_id: "", device_name: "", interval_seconds: 300,
    token_configured: false, passphrase_configured: false};
  const writes = [];
  let rejectToggle = false;
  let rejectRegistration = false;
  let hold = null;
  let reads = 0;
  await page.route("**/api/v1/settings/sync**", async route => {
    const request = route.request();
    const path = new URL(request.url()).pathname;
    if (path.endsWith("/conflicts")) return route.fulfill({json: {conflicts: []}});
    if (path.endsWith("/status")) {
      reads++;
      return route.fulfill({json: {state: {last_push_at: at}, next_run_at: stored.enabled ? at : "", run: {running: false}}});
    }
    if (request.method() === "PUT") {
      const data = request.postDataJSON();
      writes.push({keys: Object.keys(data).sort(), enabled: data.enabled, endpoint: data.endpoint, name: data.device_name,
        id: data.device_id, interval: data.interval_seconds});
      if (hold) await hold;
      const renewing = stored.token_configured && Boolean(data.registration_code);
      if (renewing) {
        assert.equal(data.registration_code === "fixture-renew", true);
        if (rejectRegistration) return route.fulfill({status: 502, json: {error: "sync_registration_failed"}});
      }
      if (rejectToggle) return route.fulfill({status: 500, json: {error: "update_failed", message: "Save rejected"}});
      stored = {...stored, enabled: data.enabled, endpoint: data.endpoint, device_name: data.device_name,
        interval_seconds: data.interval_seconds, device_id: renewing ? "device-43" : stored.device_id || "device-42", token_configured: true, passphrase_configured: true};
    }
    return route.fulfill({json: {sync: stored}});
  });
  await page.goto(base + "/?sync-test=1#sync");
  const form = page.locator("#sync-settings-form");
  const save = form.locator("button[type=submit]");
  const toggle = page.locator("#sync-schedule");
  const guide = page.locator(".sync-guide");
  await form.locator("[name=registration_code]:enabled").waitFor();
  assert.ok(await toggle.isDisabled());
  assert.equal(await guide.evaluate(el => el.open), true);
  assert.equal(await guide.locator("li").count(), 3);
  assert.ok(await guide.evaluate(el => el.scrollWidth <= el.clientWidth));
  assert.ok(await page.locator(".sync-status-panel").evaluate(el => el.scrollWidth <= el.clientWidth));
  assert.equal(await page.locator(".sync-connection-fields input").count(), 4);
  await page.context().grantPermissions(["clipboard-read", "clipboard-write"]);
  const blocks = guide.locator(".sync-command");
  assert.equal(await blocks.count(), 3);
  for (const block of await blocks.all()) {
    await block.locator("button").click();
    await block.getByText("Copied", {exact: true}).waitFor();
    assert.equal(await page.evaluate(() => navigator.clipboard.readText()), await block.locator("code").textContent());
  }
  await form.locator("[name=endpoint]").fill("https://sync.example.test");
  await form.locator("[name=device_name]").fill("Laptop");
  await form.locator("[name=registration_code]").fill("fixture");
  await save.click();
  await page.locator("#sync-schedule:enabled").waitFor();
  assert.equal(await guide.evaluate(el => el.open), false);
  assert.equal(await toggle.getAttribute("aria-checked"), "false");
  assert.match(await page.locator("#sync-passphrase-help").innerText(), /keep the saved passphrase/);
  assert.equal(writes.length, 1);

  // While editing, all these pending changes must stay local on a schedule PUT.
  await form.locator("[name=endpoint]").fill("https://draft.example.test");
  await form.locator("[name=device_name]").fill("Edited");
  await form.locator("[name=interval_seconds]").fill("600");
  const secret = form.locator("[name=passphrase]");
  await secret.fill("x".repeat(14));
  assert.equal(await form.locator("[name=clear_passphrase]").count(), 0);
  const before = reads;
  const pending = Promise.withResolvers();
  hold = pending.promise;
  await toggle.click();
  assert.ok(await toggle.isDisabled());
  assert.ok(await save.isDisabled());
  pending.resolve();
  hold = null;
  await page.locator('#sync-schedule[aria-checked="true"]:enabled').waitFor();
  assert.equal(writes.length, 2);
  assert.deepEqual(writes[1], {keys: ["device_id", "device_name", "enabled", "endpoint", "interval_seconds"],
    enabled: true, endpoint: "https://sync.example.test", name: "Laptop", id: "device-42", interval: 300});
  assert.ok(reads > before);
  assert.equal(await form.locator("[name=device_name]").inputValue(), "Edited");
  assert.equal(await secret.evaluate(el => el.value.length), 14);
  assert.ok(!writes[1].keys.includes("clear_passphrase"));
  assert.match(await page.locator("#sync-schedule-feedback").innerText(), /enabled/);

  rejectToggle = true;
  await toggle.click();
  await page.locator("#sync-schedule-feedback.error").waitFor();
  assert.equal(await toggle.getAttribute("aria-checked"), "true");
  assert.ok(await toggle.isEnabled());
  rejectToggle = false;
  await secret.fill("");
  await save.click();
  await page.locator(".banner.success", {hasText: "Sync settings saved"}).waitFor();
  assert.equal(writes[3].enabled, true);
  assert.equal(writes[3].id, "device-42");
  assert.equal(writes[3].interval, 600);
  await toggle.click();
  await page.locator('#sync-schedule[aria-checked="false"]:enabled').waitFor();
  assert.equal(writes[4].name, "Edited");
  assert.equal(writes[4].enabled, false);
  assert.equal(await page.locator("[data-sync-next]").innerText(), "Off");
  // Exercise the same registered state in English on desktop and Chinese on mobile.
  const zh = width === 390;
  if (zh) {
    await page.route("**/api/v1/settings/general", route => route.fulfill({json: {general: {language: "zh-CN"}}}));
    await page.goto(base + "/?reregister=1#sync");
  }
  const renew = form.locator(".panel-head #sync-reregister");
  const code = form.locator("[name=registration_code]");
  const device = form.locator("[name=device_name]");
  const normal = async () => {
    await form.locator("#sync-reregister:enabled").waitFor();
    assert.equal(await renew.innerText(), zh ? "重新注册" : "Re-register");
    assert.equal(await save.innerText(), zh ? "保存设置" : "Save settings");
    assert.equal(await form.locator("details, [name=clear_passphrase]").count(), 0);
    assert.ok(await device.isVisible());
    assert.ok(await form.locator(".sync-device-wide").isVisible());
    assert.equal(await code.count(), 0);
  };
  await normal();
  await renew.click();
  assert.equal(await renew.innerText(), zh ? "取消重新注册" : "Cancel re-registration");
  assert.equal(await save.innerText(), zh ? "重新注册并保存" : "Re-register and save");
  assert.equal(await code.evaluate(el => el.required && el === document.activeElement), true);
  assert.equal(await form.locator(".sync-device-wide").count(), 0);
  await save.click();
  assert.equal(writes.length, 5, "empty registration must not use ordinary save");
  await code.fill("   ");
  assert.equal(await code.evaluate(el => el.checkValidity()), false);
  await code.fill("discard");
  const discarded = await code.elementHandle();
  await renew.click();
  await normal();
  assert.ok(await discarded.evaluate(el => !el.isConnected && !el.value));
  assert.notEqual(await form.getAttribute("data-sync-dirty"), "true");

  await device.fill("Reconnected");
  await secret.fill("y".repeat(14));
  await renew.click();
  assert.equal(await code.inputValue(), "");
  await code.fill("discard");
  await renew.click();
  await normal();
  assert.equal(await device.inputValue(), "Reconnected");
  assert.equal(await secret.evaluate(el => el.value.length), 14);
  assert.equal(await form.getAttribute("data-sync-dirty"), "true");
  assert.equal(writes.length, 5, "entering and canceling registration do not write");

  await secret.fill("");
  await renew.click();
  await form.locator("[name=endpoint]").fill("https://other.example.test");
  await form.locator("[name=interval_seconds]").fill("180");
  await code.fill("fixture-renew");
  rejectRegistration = true;
  await save.click();
  await form.locator(".sync-registration-error:not(:empty)").waitFor();
  assert.equal(stored.device_id, "device-42");
  assert.equal(stored.endpoint, "https://draft.example.test");
  assert.ok(await code.isVisible());
  assert.equal(await device.inputValue(), "Reconnected");
  assert.equal(writes[5].id, "device-42");
  assert.ok(writes[5].keys.includes("registration_code"));

  rejectRegistration = false;
  await save.click();
  await normal();
  assert.equal(stored.device_id, "device-43");
  assert.equal(stored.endpoint, "https://other.example.test");
  assert.equal(stored.interval_seconds, 180);
  assert.equal(stored.device_name, "Reconnected");
  assert.equal(writes[6].enabled, false);
  await toggle.click();
  await page.locator('#sync-schedule[aria-checked="true"]:enabled').waitFor();
  assert.equal(writes[7].id, "device-43");
  // If the page was remounted while the PUT was pending, a failure must
  // unlock the new controls without restoring the old registration code.
  if (!zh) {
    await renew.click();
    await code.fill("fixture-renew");
    const delayed = Promise.withResolvers();
    hold = delayed.promise;
    rejectRegistration = true;
    await save.click();
    try {
      assert.ok(await renew.isDisabled());
      await page.locator('.settings-nav [data-view="other"]').click();
      await page.locator("#listen-address-form").waitFor();
      await page.locator('.settings-nav [data-view="sync"]').click();
      await renew.waitFor();
      assert.ok(await renew.isDisabled());
    } finally {
      delayed.resolve();
      hold = null;
    }
    await page.locator(".banner.error", {hasText: "Re-registration failed"}).waitFor();
    await normal();
    assert.equal(stored.device_id, "device-43");
    assert.ok(await toggle.isEnabled());
  }
  assert.ok(writes.every(write => !write.keys.includes("clear_passphrase") && !write.keys.includes("clear_token")));
  console.log(`${width}px sync setup, schedule, re-registration cancel, failure, retry and credential preservation passed`);
}

const browser = await chromium.launch({ignoreDefaultArgs: ["--hide-scrollbars"], executablePath: process.env.AHA_BROWSER_EXECUTABLE, args: ["--no-sandbox"]});
try {
  for (const viewport of [{width: 1280, height: 900}, {width: 390, height: 640}]) {
    searchTaskDeleted = false;
    const page = await browser.newPage({viewport, timezoneId: "America/Los_Angeles"});
    page.setDefaultTimeout(6000);
    const noOverflow = async (selector) => {
      assert.ok(await page.locator(selector).evaluate(element => element.scrollWidth <= element.clientWidth + 1), selector);
    };
    let navigation = 0;
    const goto = view => page.goto(base + "/?regression=" + (++navigation) + "#" + view);
    await goto("projects");
    await page.waitForFunction(() => document.querySelector("[data-project-knowledge-count]")?.textContent === "18");
    assert.match(await page.locator('[data-project="p1"]').innerText(), /81[\s\S]*13/);
    await noOverflow(".page");
    await goto("tasks");
    const search = page.locator("#task-list-search");
    await search.fill("task-70 older");
    await page.locator('[data-task="old"]').waitFor();
    assert.equal(await page.locator('[data-task="old"] .task-goal').innerText(), "Bringup Ready with UART and logs");
    assert.equal(await page.locator('[data-task="new"]').count(), 0);
    await page.locator('[data-task-filter="status"] summary').click();
    await page.locator('[data-task-filter-option="status"][value="open"]').uncheck();
    await page.locator('[data-task="old"]').waitFor({state: "detached"});
    await page.locator('[data-task-filter-option="status"][value="open"]').check();
    await page.locator('[data-task="old"]').waitFor();
    await page.locator('[data-task-filter="status"][open] summary').click();
    // Hold the search response after DELETE to verify the cached card is
    // removed as soon as the deletion succeeds.
    const {promise: allowSearch, resolve: resumeSearch} = Promise.withResolvers();
    allowDeletedTaskSearch = allowSearch;
    page.once("dialog", dialog => void dialog.accept());
    try {
      await page.locator('[data-delete-task="old"]').click();
      await page.locator('[data-task="old"]').waitFor({state: "detached"});
      assert.equal(await search.inputValue(), "task-70 older");
    } finally {
      resumeSearch();
    }
    await search.fill("");
    await page.locator('[data-task="new"]').waitFor();
    await page.locator('[data-dialog="task"]').click();
    const dialog = page.locator("#task-dialog[open]");
    await dialog.waitFor();
    assert.equal(await page.inputValue("#task-project"), "p1");
    assert.match(await dialog.innerText(), /Provider model/);
    assert.doesNotMatch(await dialog.innerText(), /Env Provider|Env model/);
    await noOverflow("#task-dialog");
    assert.equal(await dialog.evaluate(el => getComputedStyle(el).overflowY), "hidden");
    assert.equal(await dialog.locator(".dialog-body").evaluate(el => getComputedStyle(el).overflowY), "auto");
    assert.ok(await dialog.locator(".dialog-actions").evaluate(el => el.getBoundingClientRect().bottom <= innerHeight));
    await page.selectOption("#task-project", "p2");
    await dialog.locator('input[name="title"]').fill("Remember this project");
    await dialog.locator('textarea[name="request"]').fill("Verify saved project");
    await dialog.locator('button[value="manual"]').click();
    await page.waitForFunction(() => localStorage.getItem("aha2.recentTaskProject") === "p2");
    assert.equal(requests.at(-1).project_id, "p2");
    await goto("tasks");
    await page.locator('[data-dialog="task"]').click();
    await dialog.waitFor();
    assert.equal(await page.inputValue("#task-project"), "p2");

    await goto("channels");
    const actions = page.locator(".channel-instance-actions");
    await actions.waitFor();
    assert.ok(await actions.locator("[data-channel-conversations-open]").evaluate(button => button.classList.contains("primary")));
    assert.ok(await actions.locator("[data-channel-onboard]").evaluate(button => !button.classList.contains("primary")));
    const hint = await page.locator(".channel-instance-hint").last().innerText();
    assert.match(hint, /2026-12-01 17:57:52/);
    await noOverflow(".channel-instance-card");

    await goto("resources?tab=hardware");
    await page.locator('[data-hardware-resource="kit"]').waitFor();
    await page.fill("#hardware-resource-search", "fixture bench");
    assert.equal(await page.locator(".hardware-resource-row:visible").count(), 1);
    await page.selectOption("#hardware-resource-protocol", "serial");
    await page.locator("[data-hardware-no-match]").waitFor();
    await page.fill("#hardware-resource-search", "");
    await page.locator('[data-hardware-resource-test="uart"]').click();
    await page.getByText("Serial port not detected").waitFor().catch(async error => {
      throw new Error(await page.locator('[data-hardware-resource="uart"]').innerText(), {cause: error});
    });
    await page.selectOption("#hardware-resource-protocol", "ssh");
    await page.locator('[data-hardware-resource-test="kit"]').click();
    await page.getByText("TCP port reachable (login unverified)").waitFor();
    await noOverflow(".hardware-resource-row:visible");

    await goto("advanced");
    if (viewport.width > 760) {
      await page.locator("#ui-scale-setting").waitFor();
      const alignment = await page.evaluate(() => {
        const rect = id => document.getElementById(id).getBoundingClientRect();
        const language = rect("language-setting");
        const scale = rect("ui-scale-setting");
        return [Math.abs(language.left - scale.left), Math.abs(language.width - scale.width)];
      });
      assert.ok(alignment.every(delta => delta <= 1), alignment.join(", "));
    } else {
      // The interface scale and font size are desktop-only (task-1086).
      await page.locator("#language-setting").waitFor();
      assert.equal(await page.locator("#ui-scale-setting").isVisible(), false);
      assert.equal(await page.locator("#font-scale-setting").isVisible(), false);
    }
    const svg = view => page.locator('.settings-nav [data-view="' + view + '"]').locator("svg").innerHTML();
    assert.notEqual(await svg("prompts"), await svg("mcp"));
    await noOverflow(".advanced-settings-page");
    const nav = page.locator(".settings-nav");
    const checkSync = async columns => {
      const cards = page.locator(".sync-conflicts");
      const fields = page.locator(".sync-connection-fields input");
      await fields.last().waitFor();
      assert.equal(await cards.count(), 0);
      assert.equal(await page.locator("#sync-settings-form [name=enabled], #sync-settings-form [readonly], .sync-advanced").count(), 0);
      assert.equal(await page.locator(".sync-status-panel .panel-head #sync-schedule").getAttribute("aria-checked"), "true");
      assert.equal(await page.locator(".sync-guide").evaluate(el => el.open), false);
      assert.match(await page.locator("#sync-passphrase-help").innerText(), /Choose your own passphrase.*12 characters/);
      assert.equal(await page.locator(".sync-summary-grid strong").last().innerText(), "0");
      const positions = await fields.evaluateAll(nodes => nodes.map(input => {
        const {x, y} = input.getBoundingClientRect();
        return {x, y};
      }));
      assert.equal(positions.length, 3);
      assert.equal(new Set(positions.map(p => p.x)).size, columns);
      assert.equal(new Set(positions.map(p => p.y)).size, Math.ceil(3 / columns));
    };
    await page.locator("#system-update .panel-head").waitFor();
    assert.equal(await page.locator(".advanced-settings-home > .panel > .panel-head").count(), 4);
    assert.equal(await nav.evaluate(element => getComputedStyle(element).display), viewport.width > 760 ? "grid" : "flex");
    await nav.locator('[data-view="sync"] .warning').waitFor();
    assert.equal(await nav.locator('[data-view="other"] small').count(), 0);
    assert.equal(await nav.locator("button").count(), 8);
    if (viewport.width > 760) {
      const controls = {advanced: "#language-setting", other: "#origin-validation-form", runtime: "#agent-api-override-form",
        prompts: ".prompt-editor", sync: "#sync-settings-form", proxy: "#proxy-mode", mcp: "#mcp-add", data: ".data-summary"};
      const sequence = ["advanced", "other", "runtime", "prompts", "sync", "proxy", "sync", "prompts", "sync", "mcp", "data", "advanced"];
      for (const width of [1280, 1920]) {
        await page.setViewportSize({width, height: 740});
        const measurements = [];
        for (const id of sequence) {
          await nav.locator(`[data-view="${id}"]`).click();
          await page.locator(controls[id]).waitFor();
          await page.evaluate(() => new Promise(done => requestAnimationFrame(() => requestAnimationFrame(done))));
          const result = await page.evaluate(() => {
            const box = selector => document.querySelector(selector).getBoundingClientRect();
            const workspace = box(".workspace"), nav = box(".settings-nav"), content = box(".settings-content");
            return {x: nav.left, y: nav.top, left: content.left, scrollY,
              inset: nav.left - workspace.left, end: workspace.right - content.right,
              gutter: getComputedStyle(document.documentElement).scrollbarGutter,
              buttons: [...document.querySelectorAll(".settings-nav button")].map(node => node.getBoundingClientRect().top)};
          });
          assert.equal(result.gutter, "stable");
          assert.equal(result.inset, 30);
          assert.equal(result.end, 30);
          assert.equal(result.scrollY, 0, id);
          if (measurements.length) assert.deepEqual(result, measurements[0], id);
          measurements.push(result);
          if (id === "other" || id === "runtime") {
            const subtitle = await page.locator(".settings-content .page-head h1 + p").innerText();
            assert.ok(subtitle.length > 15 && !/settings\.|\p{Script=Han}/u.test(subtitle), subtitle);
          }
          if (id === "prompts") {
            const sizes = await page.evaluate(() => {
              const overflow = element => element.scrollHeight - element.clientHeight;
              return {
                outer: overflow(document.scrollingElement),
                list: overflow(document.querySelector(".prompt-template-list")),
                editor: overflow(document.querySelector(".prompt-editor textarea")),
              };
            });
            console.log(`${width}px prompt overflow: outer=${sizes.outer}px, list=${sizes.list}px, editor=${sizes.editor}px`);
            assert.equal(sizes.outer, 0);
            assert.ok(sizes.list > 0 && sizes.editor > 0);
          }
          if (id === "sync") {
            await checkSync(2);
            // The compact registered form can now fit in a short desktop viewport.
            await page.locator(".sync-guide summary").click();
            await page.evaluate(() => window.scrollTo(0, document.body.scrollHeight));
            assert.ok(await page.evaluate(() => window.scrollY > 0), "long sync page was scrolled before switching");
          }
        }
        for (const key of ["x", "left"]) {
          const values = measurements.map(m => m[key]);
          const delta = Math.max(...values) - Math.min(...values);
          assert.equal(delta, 0);
          console.log(`${width}px ${key === "x" ? ".settings-nav" : ".settings-content"} left=${values[0]}px delta=${delta}px, ${sequence.join(" → ")}`);
        }
      }
      await page.setViewportSize(viewport);
    } else {
      await nav.locator('[data-view="sync"]').click();
      await checkSync(1);
      await nav.locator('[data-view="advanced"]').click();
    }
    // Read both rects from the same live render after the update panel loads.
    await page.locator("#system-update .panel-head").waitFor();
    const inset = await page.evaluate(() => {
      const help = document.querySelector(".perf-preference .field-help");
      return help.getBoundingClientRect().left - help.closest(".panel").getBoundingClientRect().left;
    });
    assert.ok(inset >= 16, `performance panel inset = ${inset}px`);
    await nav.locator('[data-view="proxy"]').click();
    const mode = page.locator("#proxy-mode");
    await mode.waitFor();
    assert.equal(await nav.locator('[aria-current="page"]').getAttribute("data-view"), "proxy");
    assert.equal(await page.locator("#proxy-test-status").isVisible(), false);
    for (const value of ["off", "external", "managed_hysteria2", "off", "external"]) {
      if (await mode.inputValue() !== value) await mode.selectOption(value);
      const enabled = value !== "off";
      assert.equal(await page.locator("#proxy-bypass").isVisible(), enabled);
      assert.equal(await page.locator("#test-proxy").isVisible(), enabled);
      assert.equal(await page.locator("#proxy-bypass").inputValue(), "localhost");
      assert.equal(await page.locator(".proxy-actions button:visible").count(), enabled ? 2 : 1);
      const gap = await page.evaluate(enabled => document.querySelector(".proxy-actions").getBoundingClientRect().top
        - document.querySelector(enabled ? "#proxy-bypass" : "#proxy-mode").getBoundingClientRect().bottom, enabled);
      assert.ok(gap >= 8 && gap <= 32, `${value} proxy actions gap = ${gap}`);
    }
    // The shell restores edited selects after mounting the page again.
    await mode.evaluate(select => {
      select.dataset.beforeRestore = "true";
      window.location.hash = "#proxy";
    });
    await page.locator("#proxy-mode:not([data-before-restore])").waitFor();
    assert.equal(await mode.inputValue(), "external");
    assert.equal(await page.locator("#proxy-http").isVisible(), true);
    assert.equal(await page.locator("#proxy-bypass").isVisible(), true);
    assert.equal(await page.locator("#test-proxy").isVisible(), true);
    await noOverflow(".proxy-page");
    await nav.locator('[data-view="other"]').click();
    await page.locator("#listen-address-form").waitFor();
    await noOverflow(".settings-content");
    await page.keyboard.press("Control+k");
    await page.locator("#command-palette-input").fill("Agent runtime");
    await page.keyboard.press("Enter");
    await page.locator("#agent-api-override-form").waitFor();
    assert.match(await page.locator(".agent-api-override-panel").innerText(), /Troubleshooting only/);
    await page.evaluate(() => window.dispatchEvent(new Event("aha:open-vault-settings")));
    const warning = page.locator("#kv-settings-dialog[open] .kv-storage-issues");
    await warning.waitFor();
    assert.match(await warning.innerText(), /1 project is unbound/);
    assert.equal(await page.locator("#kv-settings-dialog .knowledge-vault-import").count(), 0);
    assert.equal(await page.locator("#kv-settings-dialog dt").filter({hasText: /^Index$/}).count(), 1);
    if (viewport.width > 760) {
      const deltas = await page.locator("#kv-settings-dialog .kv-settings-body > dl > div").evaluateAll(rows =>
        rows.map(row => {
          const [label, value] = Array.from(row.children, cell => {
            const probe = document.createElement("span");
            probe.style.display = "inline-block";
            (cell.querySelector(":scope > span") || cell).prepend(probe);
            const baseline = probe.getBoundingClientRect().top;
            probe.remove();
            return baseline;
          });
          return Math.abs(label - value);
        }));
      assert.equal(deltas.length, 6);
      assert.ok(deltas.every(delta => delta <= 1), deltas.join(", "));
    }
    await goto("other");
    await page.locator("#listen-address-form").waitFor();
    assert.equal(await nav.locator('[aria-current="page"]').getAttribute("data-view"), "other");
    await verifySyncSettings(page, viewport.width);
    await page.close();
  }
  console.log("Web UI polish passed on desktop and narrow Chromium viewports");
} finally {
  await browser.close();
  server.close();
}
