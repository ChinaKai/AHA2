// Playwright, built Web modules, a fresh profile and a fully intercepted origin.
import assert from "node:assert/strict";
import {resolve} from "node:path";
import {pathToFileURL} from "node:url";

const root = resolve(import.meta.dirname, "../..");
const modulePath = process.env.AHA_PLAYWRIGHT_MODULE || resolve(root, ".tools/web-validation/node_modules/playwright/index.mjs");
const {chromium} = await import(pathToFileURL(modulePath));
const browser = await chromium.launch({executablePath: process.env.AHA_BROWSER_EXECUTABLE, args: ["--no-sandbox"]});
try {
  const page = await browser.newPage({viewport: {width: 1280, height: 800}});
  page.setDefaultTimeout(8000);
  const errors = [];
  const requests = [];
  const previews = [];
  page.on("pageerror", error => errors.push(error.message));
  let fail = true;
  // The server-side job: the page only ever reads it.
  let job = null;
  let targets = [];
  let jobFails = false;
  let jobReads = 0;
  let dismissals = 0;
  let language = "zh-CN";
  const task = i => ({
    id: `id-${i}`, code: `task-${1000 + i}`, title: `示例任务 ${i}`, project_id: "p1", workspace_id: "w1",
    status: "completed", created_at: new Date(Date.UTC(2026, 1, 1) - i * 1000).toISOString(),
    updated_at: "2026-02-01T00:00:00Z",
  });
  let tasks = Array.from({length: 916}, (_, i) => task(i));
  await page.addInitScript(() => {
    sessionStorage.setItem("aha2.navigation", JSON.stringify({view: "tasks"}));
    window.EventSource = class {
      listeners = {};
      constructor() { window.__events = this; }
      addEventListener(name, listener) { this.listeners[name] = listener; }
      close() {}
      emit(type) { this.listeners.update?.({data: JSON.stringify({type})}); }
    };
  });
  await page.route("**/*", async route => {
    const request = route.request();
    const url = new URL(request.url());
    if (url.origin !== "http://aha.test") return route.abort();
    const path = url.pathname;
    const json = (json, status = 200) => route.fulfill({status, json});
    if (path === "/api/v1/auth/status") return json({authenticated: true, owner: {id: "owner", username: "owner"}, csrf_token: "test"});
    if (path === "/api/v1/settings/general") return json({general: {language}});
    if (path === "/api/v1/assistant") return json({assistant: {enabled: false}, messages: [], models: [], tools: []});
    if (path === "/api/v1/projects") return json({projects: [{id: "p1", name: "示例项目"}, {id: "p2", name: "另一个项目"}]});
    if (path === "/api/v1/workspaces") return json({workspaces: [{id: "w1", project_id: "p1", name: "示例", root_path: "/demo"}]});
    if (path === "/api/v1/tasks") {
      const start = Number(url.searchParams.get("cursor") || 0);
      const end = start + Number(url.searchParams.get("limit") || 50);
      const counts = {status: {completed: tasks.length}, project: {p1: tasks.length}, device: {local: tasks.length}};
      const statuses = url.searchParams.getAll("search_status");
      const items = !statuses.length || statuses.includes("completed") ? tasks : [];
      return json({tasks: items.slice(start, end), counts, scope: {status: counts.status, matched: items.length},
        has_more: end < items.length, next_cursor: String(end)});
    }
    if (path === "/api/v1/tasks/batch-delete-preview") {
      previews.push(request.postDataJSON());
      return json({ok: true, limit: 2000, tasks: tasks.map(({id, code, status, updated_at}) =>
        ({id, code, status, updated_at, eligible: id !== "id-1"}))});
    }
    if (path === "/api/v1/tasks/batch-delete") {
      const body = request.postDataJSON();
      requests.push(body);
      if (fail) return json({error: "task_delete_conflict", message: "任务已变化，未删除任何任务"}, 409);
      targets = body.targets.map(item => item.id);
      job = {id: "job-1", project_id: "p1", status: "running", total: targets.length, deleted: 0, failed: 0,
        cleanup_failed: 0, error: "", failures: [], current_task_id: targets[0], current_code: "task-1016"};
      return json({ok: true, job}, 202);
    }
    if (path === "/api/v1/tasks/batch-delete/job") {
      jobReads++;
      return jobFails ? json({error: "task_delete_job_failed"}, 500) : json({ok: true, job});
    }
    if (path === "/api/v1/tasks/batch-delete/job/job-1/dismiss" || path === "/api/v1/tasks/batch-delete/job/job-2/dismiss") {
      dismissals++;
      job = null;
      return json({ok: true});
    }
    const detail = path.match(/^\/api\/v1\/tasks\/(id-\d+)$/)?.[1];
    if (detail) {
      const item = tasks.find(value => value.id === detail);
      return item ? json({task: item, turns: [], agents: [{agent_id: "main"}],
        hardware: [], hardware_resources: [], permission_requests: [], event_cursor: 0, server_time_ms: Date.now()})
        : json({error: "task_not_found"}, 404);
    }
    if (path.endsWith("/conversation")) return json({conversation: {items: [], has_more: false, latest_sequence: 0}});
    if (path.endsWith("/channel-routes")) return json({routes: [], destinations: []});
    if (path.startsWith("/api/v1/")) return json({});
    if (path === "/" || /^\/[a-zA-Z0-9_.\/-]+\.(js|css|svg|png|ico)$/.test(path)) {
      return route.fulfill({path: resolve(root, "web/build", path === "/" ? "index.html" : path.slice(1))});
    }
    return route.abort();
  });
  await page.goto("http://aha.test/");
  const toggle = page.locator("[data-task-batch-toggle]");
  const project = page.locator('[data-task-filter="project"]');
  await toggle.click();
  await project.locator('input[value="p1"]').check();
  await project.locator("summary").click();
  await page.locator("[data-task-show-all]").click();
  await page.locator('[data-task="id-0"]').waitFor();
  await toggle.click();
  const all = page.locator("[data-task-batch-all]");
  const remove = page.locator("[data-task-batch-delete]");
  await all.click();
  assert.match(await remove.innerText(), /915/);
  assert.equal(await page.locator('[data-task-pick="id-1"]').isDisabled(), true);
  await page.locator("[data-task-keep]").fill("16");
  assert.ok(await remove.isDisabled(), "an unapplied keep count must not leave delete-all armed");
  await page.locator("[data-task-batch-none]").click();
  assert.ok(await remove.isDisabled());
  await page.locator('[data-task="id-2"] .task-card-main').click();
  await page.locator('[data-load-more="tasks"]').click();
  await page.locator('[data-task-pick="id-60"]').check();
  assert.match(await remove.innerText(), /\(2\)/);
  const search = page.locator("#task-list-search");
  await search.fill("示例");
  assert.equal(await remove.count(), 0);
  await toggle.click();
  await all.click();
  assert.equal(previews.at(-1).search, "示例");
  await project.locator("summary").click();
  await project.locator('input[value="p2"]').check();
  assert.equal(await remove.count(), 0);
  await project.locator('input[value="p2"]').uncheck();
  await project.locator("summary").click();
  await search.fill("");
  await toggle.click();
  const keepNewest = async () => {
    await page.locator("[data-task-keep]").fill("16");
    await page.locator("[data-task-batch-rest]").click();
    assert.match(await remove.innerText(), /900/);
    assert.match(await page.locator(".task-batch-summary").innerText(), /保留 16/);
  };
  await keepNewest();
  let prompt;
  page.once("dialog", dialog => { prompt = dialog.message(); return dialog.dismiss(); });
  await remove.click();
  assert.match(prompt, /示例项目.*\n.*900.*16/);
  assert.equal(requests.length, 0);
  page.once("dialog", dialog => dialog.accept());
  await remove.click();
  await page.getByText("任务已变化，未删除任何任务").first().waitFor();
  assert.equal(tasks.length, 916);
  await page.setViewportSize({width: 360, height: 800});
  await toggle.click();
  await keepNewest();
  assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
  tasks.unshift(task(-1));
  fail = false;
  page.once("dialog", dialog => dialog.accept());
  const pending = page.waitForRequest(request => request.url().endsWith("/batch-delete"));
  await remove.click();
  await pending;
  const panel = page.locator("#task-delete-job");
  const summary = panel.locator("[data-task-delete-summary]");
  const close = panel.locator("[data-task-delete-dismiss]");
  const advance = deleted => {
    const gone = new Set(targets.slice(0, deleted));
    tasks = tasks.filter(item => !gone.has(item.id));
    job = {...job, deleted};
  };
  const says = text => page.waitForFunction(value => document.querySelector("#task-delete-job")?.textContent.includes(value), text);
  await panel.waitFor();
  await says("已删除 0 / 900");
  assert.ok(await close.isHidden(), "a running job cannot be dismissed");
  assert.ok(await toggle.isDisabled(), "no second batch while one runs");
  advance(300);
  await says("已删除 300 / 900");
  assert.equal(await panel.locator("progress").evaluate(node => node.value / node.max), 1 / 3);

  assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
  await page.setViewportSize({width: 1280, height: 800});

  // Switching views keeps the panel: it lives outside the page.
  await page.locator('.sidebar [data-view="projects"]').click();
  await page.locator(".page-head").waitFor();
  assert.ok(await panel.isVisible());
  advance(450);
  await says("已删除 450 / 900");

  // A reload rebuilds it from the server, on whatever view comes back.
  await page.reload();
  await says("已删除 450 / 900");
  await says("当前 task-1016");
  await page.locator('.sidebar [data-view="tasks"]').click();
  assert.ok(await toggle.isDisabled());

  // A lost connection keeps the last state and says so; the job goes on.
  jobFails = true;
  await says("暂时连不上服务器");
  jobFails = false;
  advance(600);
  await says("已删除 600 / 900");
  assert.ok(!(await panel.textContent()).includes("暂时连不上服务器"));

  await panel.locator("[data-task-delete-collapse]").click();
  assert.ok(await panel.locator("progress").isHidden());
  await says("600/900");
  await panel.locator("[data-task-delete-collapse]").click();
  assert.ok(await panel.locator("progress").isVisible());

  // A task may open through the assistant while deletion is still in flight.
  await page.evaluate(() => window.dispatchEvent(new CustomEvent("aha:assistant-open-task", {detail: "id-700"})));
  await page.locator(".task-screen").waitFor();
  assert.ok(await panel.isVisible());
  advance(900);
  job = {...job, status: "completed", current_task_id: "", current_code: ""};
  await says("批量删除完成");
  await says("已删除 900 个，共 900 个");
  await page.locator(".task-screen").waitFor({state: "detached"});

  // The result stays across a reload until the owner closes it.
  const reads = jobReads;
  await page.reload();
  await says("批量删除完成");
  await page.locator('.sidebar [data-view="tasks"]').click();
  if (await page.locator("[data-task-show-all]").count()) await page.locator("[data-task-show-all]").first().click();
  await page.waitForFunction(() => document.querySelectorAll(".task-card").length === 17);
  assert.equal(await page.locator("[data-delete-task]").count(), 17);
  assert.match(await page.locator(".task-count").innerText(), /17/);
  assert.ok(!(await toggle.isDisabled()));
  await page.waitForTimeout(1500);
  assert.equal(jobReads, reads + 1, "a finished job is read once on load and not polled");
  await close.click();
  await panel.waitFor({state: "detached"});
  assert.equal(dismissals, 1);
  await page.reload();
  await page.locator("[data-task-batch-toggle]").waitFor();
  assert.equal(await panel.count(), 0);

  // Another page starts a job: the event stream brings it here, in English too.
  language = "en-US";
  await page.reload();
  await page.locator("[data-task-batch-toggle]").waitFor();
  job = {id: "job-2", project_id: "p1", status: "running", total: 3, deleted: 1, failed: 1, cleanup_failed: 0, error: "",
    failures: [{task_id: "id-1", code: "task-1001", reason: "changed", message: "x"}], current_task_id: "id-2", current_code: "task-1002"};
  await page.evaluate(() => window.__events.emit("task_delete_job"));
  await says("Deleted 1 / 3 · 1 failed · Now task-1002");
  job = {...job, status: "completed", deleted: 2, cleanup_failed: 2};
  await says("Bulk delete partly finished");
  await panel.locator("summary").click();
  await says("task-1001: The task changed or became protected before deletion");
  await says("Scratch folders of 2 tasks were not removed");
  if (process.env.AHA_BROWSER_SCREENSHOT_DIR) await page.screenshot({path: resolve(process.env.AHA_BROWSER_SCREENSHOT_DIR, "task-delete-partial-en-wide.png")});
  await page.setViewportSize({width: 360, height: 800});
  assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
  const box = await panel.boundingBox();
  assert.ok(box.x >= 0 && box.x + box.width <= 360, `panel outside a narrow page: ${box.x} ${box.width}`);
  if (process.env.AHA_BROWSER_SCREENSHOT_DIR) await page.screenshot({path: resolve(process.env.AHA_BROWSER_SCREENSHOT_DIR, "task-delete-partial-en.png")});
  job = {...job, status: "failed", error: "interrupted", deleted: 1, failed: 0, failures: []};
  await page.evaluate(() => window.__events.emit("task_delete_job"));
  await says("Bulk delete interrupted");
  await says("2 not processed");
  await close.click();
  await panel.waitFor({state: "detached"});
  assert.equal(requests.length, 2);
  assert.equal(requests[1].scope.project_id, "p1");
  assert.deepEqual(requests[1].targets.map(item => item.id), Array.from({length: 900}, (_, i) => `id-${i + 16}`));
  assert.deepEqual(errors, []);
  console.log("task_batch_delete.browser: ok");
} finally {
  await browser.close();
}
