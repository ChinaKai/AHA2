import assert from "node:assert/strict";
import {createServer} from "node:http";
import {readFile} from "node:fs/promises";
import {extname, resolve} from "node:path";
import {pathToFileURL} from "node:url";

const root = resolve(import.meta.dirname, "../..");
const tools = process.env.AHA_WEB_VALIDATION || resolve(root, ".tools/web-validation");
const {chromium} = await import(pathToFileURL(process.env.AHA_PLAYWRIGHT_MODULE || resolve(tools, "node_modules/playwright/index.mjs")));
const dist = resolve(root, "web/dist");
const mime = {".js": "text/javascript", ".css": "text/css", ".html": "text/html", ".svg": "image/svg+xml", ".png": "image/png"};
const server = createServer(async (request, response) => {
  try {
    const path = new URL(request.url, "http://localhost").pathname;
    const file = path === "/" ? "/index.html" : path;
    response.setHeader("Content-Type", mime[extname(file)] || "application/octet-stream");
    response.end(await readFile(resolve(dist, "." + file)));
  } catch {
    response.writeHead(404).end();
  }
});
await new Promise(resolve => server.listen(0, "127.0.0.1", resolve));
const origin = `http://127.0.0.1:${server.address().port}`;
const now = new Date().toISOString();
let browser;
try {
  browser = await chromium.launch({executablePath: process.env.AHA_BROWSER_EXECUTABLE, args: ["--no-sandbox"]});
  const page = await browser.newPage({viewport: {width: 1000, height: 850}, locale: "zh-CN"});
  await page.addInitScript(() => {
    window.EventSource = class { close() {} addEventListener() {} };
  });
  const errors = [];
  const requests = [];
  const checks = [];
  const applications = [];
  const dialogs = [];
  let language = "zh-CN";
  let phase = "idle";
  let current = "0.5.91";
  let latest = "v0.5.100";
  let found = true;
  let supported = true;
  let activeTasks = 2;
  let newTasksConflict = 0;
  let decline = true;
  let brokenCheck = false;
  let healthOnline = false;
  let healthCalls = 0;
  const status = () => ({
    current_version: current, latest_version: latest, can_upgrade: supported, has_update: found,
    platform: "linux/amd64", active_task_count: activeTasks,
    ...(supported ? {} : {reason_code: "development", reason: "开发构建不可自动升级"}),
    release_url: "https://github.com/ChinaKai/AHA2/releases/tag/" + latest, published_at: now, checked_at: now,
    status: {
      state: phase, target_version: latest, from_version: "0.5.91", started_at: now,
      downloaded_bytes: 5_000_000, total_bytes: 10_000_000,
      ...(phase === "failed" ? {error: "SHA-256 mismatch", log_path: "/data/self-update/logs/upgrade.log"} : {}),
    },
  });
  page.on("pageerror", error => errors.push(error.message));
  page.on("request", request => requests.push(new URL(request.url()).pathname));
  page.on("dialog", async dialog => {
    dialogs.push(dialog.message());
    if (decline) await dialog.dismiss();
    else await dialog.accept();
  });
  await page.route("**/api/v1/**", async route => {
    const request = route.request();
    const path = new URL(request.url()).pathname;
    const respond = (json, status = 200) => route.fulfill({status, json});
    switch (path) {
    case "/api/v1/auth/status": return respond({authenticated: true, csrf_token: "csrf", owner: {id: "owner", username: "owner"}});
    case "/api/v1/settings/general":
      if (request.method() === "PUT") language = request.postDataJSON().language;
      return respond({ok: true, general: {language}});
    case "/api/v1/system": return respond({system: {version: current, web_version: "fixture", started_at: now}});
    case "/api/v1/projects": return respond({projects: [], has_more: false});
    case "/api/v1/tasks": return respond({tasks: [], has_more: false, counts: {status: {}, project: {}, device: {}}});
    case "/api/v1/workspaces": return respond({workspaces: []});
    case "/api/v1/events": return respond({events: [], cursor: 0});
    case "/api/v1/assistant":
      return respond({assistant: {character: "gugugaga", name: "AHA", enabled: false}, messages: [], models: [], tools: []});
    case "/api/v1/system/update": return respond(status());
    case "/api/v1/system/update/check":
      assert.equal(request.headers()["x-csrf-token"], "csrf");
      checks.push(request.postDataJSON().force);
      if (brokenCheck) return respond({error: "system_update_check_failed", message: "GitHub temporarily unavailable"}, 502);
      return respond(status());
    case "/api/v1/system/update/changes":
      return respond({
        from_version: "v0.5.91", target_version: latest, complete: true,
        releases: [
          {version: latest, body: "## 中文\n新增模型账号\n\n## English\nNew model accounts\n\n~~~diff\ndiff --git never render this\n~~~"},
          {version: "v0.5.96", body: "## 中文\n改进任务设置\n\n## English\nImproved task settings"},
          {version: "v0.5.95", body: "**Full Changelog**: https://github.com/ChinaKai/AHA2/compare/v0.5.91...v0.5.95"},
          {version: "v0.5.94", body: "## What's Changed\n- Fixed a legacy issue\n\n## New Contributors\n- @octocat made their first contribution"},
        ],
      });
    case "/api/v1/system/update/apply": {
      const input = request.postDataJSON();
      applications.push(input);
      if (newTasksConflict && !input.confirm_interrupt_active_tasks) {
        return respond({error: "system_update_active_tasks", active_task_count: newTasksConflict}, 409);
      }
      phase = "downloading";
      return respond(status(), 202);
    }
    case "/api/v1/health":
      healthCalls++;
      return healthOnline ? respond({ok: true, service: "aha2"}) : respond({error: "offline"}, 503);
    default: return respond({});
    }
  });

  const startupCheck = page.waitForResponse(response => response.url().endsWith("/api/v1/system/update/check"));
  await page.goto(origin);
  await page.locator("[data-view=advanced]").first().waitFor();
  await startupCheck;
  assert.equal(requests.some(path => path.startsWith("/system_update.")), false, "the update panel stays lazy");
  assert.deepEqual(checks, [false], "startup detection is a single non-forced check");
  await page.locator("#advanced-settings .update-badge").waitFor();
  checks.length = 0;
  await page.evaluate(() => document.querySelector("[data-view=advanced]")?.click());
  const panel = page.locator("#system-update");
  await page.locator("#settings-update").waitFor();
  await panel.getByText("发现新版本 v0.5.100").waitFor();
  assert.equal(await panel.evaluate(el => el.previousElementSibling.matches("header.page-head") &&
    el.nextElementSibling.matches(".language-settings-panel")), true);
  await panel.getByText("v0.5.91 至 v0.5.100", {exact: false}).waitFor();
  await panel.getByText("新增模型账号").waitFor();
  await panel.getByText("改进任务设置").waitFor();
  await panel.getByText("此 Release 暂无当前语言的更新说明。").first().waitFor();
  assert.equal(await panel.getByText("New model accounts").count(), 0);
  assert.match(await panel.getByText("发布于", {exact: false}).textContent(), /发布于/);
  assert.equal(await panel.getByRole("link", {name: "查看 GitHub Release"}).getAttribute("href"), "https://github.com/ChinaKai/AHA2/releases/tag/v0.5.100");
  assert.doesNotMatch(await panel.textContent(), /diff --git/);
  assert.deepEqual(checks, [false]);

  // The panel's own check must drive the badge in the same page session: no
  // reload and no startup detection is involved in this pair.
  found = false;
  await panel.getByRole("button", {name: "检查更新"}).click();
  await page.locator("#advanced-settings .update-badge").waitFor({state: "detached"});
  found = true;
  await panel.getByRole("button", {name: "检查更新"}).click();
  await page.locator("#advanced-settings .update-badge").waitFor();
  await panel.getByText("发现新版本 v0.5.100").waitFor();

  const upgrade = panel.getByRole("button", {name: "立即升级"});
  await upgrade.click();
  assert.match(dialogs[0], /中断 2 个/);
  assert.deepEqual(applications, []);
  decline = false;
  await upgrade.click();
  await panel.getByText(/正在下载升级包.*50%/).waitFor();
  assert.deepEqual(applications, [{target_version: "v0.5.100", confirm_interrupt_active_tasks: true}]);
  phase = "verifying";
  await panel.getByText("正在校验 SHA-256").waitFor();
  phase = "installing";
  await panel.getByText("正在启动安装器").waitFor();
  phase = "restarting";
  await panel.getByText(/AHA2 正在安装并重启/).waitFor();
  await page.waitForResponse(response => response.url().endsWith("/api/v1/health") && response.status() === 503);
  const navigation = page.waitForEvent("framenavigated", {predicate: frame => frame === page.mainFrame()});
  current = "0.5.100";
  phase = "succeeded";
  found = false;
  activeTasks = 0;
  healthOnline = true;
  await navigation;
  await panel.getByText("升级成功，当前运行 0.5.100。").waitFor();
  await panel.locator("[data-dismiss-update]").click();
  assert.equal(await panel.getByText("升级成功，当前运行 0.5.100。").count(), 0);
  assert.equal(await page.locator("#settings-update").isVisible(), false);
  await page.locator('.settings-nav [data-view="other"]').click();
  await page.locator('.settings-nav [data-view="advanced"]').click();
  await panel.getByText("当前已是最新版本").waitFor();
  assert.equal(await panel.locator("[data-dismiss-update]").count(), 0);
  await page.locator("#advanced-settings .update-badge").waitFor({state: "detached"});
  assert.equal(healthCalls >= 2, true);
  assert.equal(await upgrade.count(), 0);

  await page.selectOption("#language-setting", "en-US");
  await panel.getByRole("button", {name: "Check for updates"}).waitFor();
  phase = "idle";
  latest = "v0.5.101";
  found = true;
  await panel.getByRole("button", {name: "Check for updates"}).click();
  await panel.getByText("Update available: v0.5.101").waitFor();
  await panel.getByText("New model accounts").waitFor();
  await panel.getByText("Improved task settings").waitFor();
  await panel.getByText("Fixed a legacy issue").waitFor();
  assert.equal(await panel.getByText("新增模型账号").count(), 0);
  assert.doesNotMatch(await panel.textContent(), /diff --git|Full Changelog|New Contributors|@octocat/);
  assert.equal(checks.at(-1), true);

  newTasksConflict = 3;
  const upgradeEnglish = panel.getByRole("button", {name: "Upgrade now"});
  await upgradeEnglish.click();
  await panel.getByText(/Downloading the update.*50%/).waitFor();
  assert.match(dialogs.at(-1), /interrupt 3 running task/);
  assert.deepEqual(applications.slice(-2), [
    {target_version: latest, confirm_interrupt_active_tasks: false},
    {target_version: latest, confirm_interrupt_active_tasks: true},
  ]);
  phase = "failed";
  await panel.getByText("SHA-256 mismatch").waitFor();
  await panel.getByText(/upgrade\.log/).waitFor();

  brokenCheck = true;
  await panel.getByRole("button", {name: "Check for updates"}).click();
  await panel.getByRole("alert").getByText(/GitHub temporarily unavailable/).waitFor();
  brokenCheck = false;
  supported = false;
  phase = "idle";
  current = "dev";
  found = false;
  await panel.getByRole("button", {name: "Check for updates"}).click();
  await panel.getByText("One-click updates require a versioned release build.").waitFor();
  await panel.getByRole("link", {name: "Download from GitHub"}).waitFor();
  assert.equal(await upgradeEnglish.count(), 0);
  assert.deepEqual(errors, []);
} finally {
  await browser?.close();
  await new Promise(resolve => server.close(resolve));
}
console.log("system update browser check passed");
