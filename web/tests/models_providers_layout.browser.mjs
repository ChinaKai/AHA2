import assert from "node:assert/strict";
import {createServer} from "node:http";
import {readFile} from "node:fs/promises";
import {extname, resolve} from "node:path";
import {pathToFileURL} from "node:url";

const root = resolve(import.meta.dirname, "../..");
const types = {".html": "text/html", ".js": "text/javascript", ".css": "text/css", ".svg": "image/svg+xml"};

function fixture(language) {
  const now = new Date().toISOString();
  const reset = "2026-12-11T22:00:00Z";
  const windowUsage = utilization => ({utilization, remaining_percent: 100 - utilization, resets_at: reset});
  const codex = Array.from({length: 3}, (_, index) => ({
    id: "codex-" + index, label: "Codex " + index, email: "codex" + index + "@example.test",
    plan_type: "pro", status: "ready", credential_configured: true, usage_updated_at: now, models_updated_at: now,
    usage: {reset_credits_available: index === 0 ? 1 : 0, rate_limits: [{
      id: "codex", primary_window: {used_percent: 90, limit_window_seconds: 18000, reset_at: Date.parse(reset) / 1000},
      secondary_window: {used_percent: 54, limit_window_seconds: 604800, reset_at: Date.parse(reset) / 1000},
    }]},
  }));
  const claude = Array.from({length: 3}, (_, index) => ({
    id: "claude-" + index, label: "Claude " + index, email: "claude" + index + "@example.test",
    subscription_type: "max", status: "ready", credential_configured: true, last_used_at: now, usage_updated_at: now,
    usage: {five_hour: windowUsage(12), seven_day: windowUsage(59), model_limits: [{display_name: "Fable", ...windowUsage(77.3)}]},
  }));
  const agy = {id: "agy-0", label: "Antigravity", email: "agy@example.test", credential_configured: true, last_used_at: now};
  const local = {email: agy.email, account_id: agy.id};
  const usage = {checked_at: now, groups: ["Gemini Models", "Claude and GPT models"].map(name => ({
    name, weekly: {remaining_fraction: 0.71, reset_time: reset}, "5h": {remaining_fraction: 0.45, reset_time: reset},
  }))};
  const requests = window.fixtureRequests = [];
  window.EventSource = class { close() {} addEventListener() {} };
  window.fetch = async (input, init = {}) => {
    const path = new URL(input instanceof Request ? input.url : input, location.origin).pathname;
    requests.push([path, init.method || "GET"]);
    const responses = {
      "/api/v1/auth/status": {authenticated: true, csrf_token: "test", owner: {id: "owner", username: "owner"}},
      "/api/v1/settings/general": {general: {language}},
      "/api/v1/assistant": {assistant: {character: "none", enabled: false}, messages: []},
      "/api/v1/tasks": {tasks: [], counts: {status: {}, project: {}, device: {}}},
      "/api/v1/providers": {providers: []},
      "/api/v1/models": {models: []},
      "/api/v1/codex-accounts": {accounts: codex},
      "/api/v1/codex-accounts/codex-0/refresh": {account: codex[0]},
      "/api/v1/claude-accounts": {accounts: claude},
      "/api/v1/agy-accounts": {accounts: [agy], local_login: local, local_usage: {email: agy.email, usage}},
      "/api/v1/agy-accounts/local-usage": {usage},
      "/api/v1/agy-accounts/agy-0/usage": {account_id: agy.id, usage},
    };
    return Response.json(responses[path] || {});
  };
}

export async function verifyModelsProvidersLayout(browser) {
  const server = createServer(async (request, response) => {
    try {
      const path = new URL(request.url, "http://localhost").pathname;
      const asset = path === "/" ? "/index.html" : path;
      const bytes = await readFile(resolve(root, "web/dist", "." + asset));
      response.setHeader("Content-Type", types[extname(asset)] || "application/octet-stream");
      response.end(bytes);
    } catch { response.writeHead(404).end(); }
  });
  await new Promise(resolve => server.listen(0, "127.0.0.1", resolve));
  try {
    for (const {width, height, language} of [
      {width: 1440, height: 900, language: "zh-CN"},
      {width: 1920, height: 1080, language: "zh-CN"},
      {width: 350, height: 720, language: "en"},
    ]) {
      const desktop = width >= 1440;
      const page = await browser.newPage({viewport: {width, height}, locale: language, timezoneId: "UTC"});
      try {
        page.setDefaultTimeout(6000);
        const errors = [];
        page.on("pageerror", error => errors.push(error.message));
        await page.addInitScript(fixture, language);
        await page.goto(`http://127.0.0.1:${server.address().port}/#models`);

        const sidebar = page.locator(".provider-sidebar");
        const codex = sidebar.locator(".codex-account-card:not([data-claude-id])");
        const claude = sidebar.locator("[data-claude-id]");
        const agy = sidebar.locator(".agy-account-row");
        await claude.last().getByRole("progressbar", {name: /Fable/}).waitFor();
        await agy.getByRole("progressbar", {name: /Gemini Models/}).first().waitFor();
        await page.evaluate(() => document.fonts.ready);
        assert.deepEqual(await sidebar.locator(":scope > .panel").evaluateAll(panels => panels.map(panel => panel.id || panel.classList[1])),
          ["codex-account-panel", "agy-account-panel", "claude-accounts"]);
        assert.deepEqual([await codex.count(), await claude.count(), await agy.count()], [3, 3, 1]);
        for (const card of await codex.all()) {
          assert.deepEqual(await card.locator(".codex-limit-row > span").allTextContents(), ["周额度", "5 小时额度"]);
        }
        for (const card of await claude.all()) {
          assert.deepEqual(await card.locator(".codex-limit-row > span").allTextContents(), ["5小时", "周额度", "Fable"]);
          assert.match(await card.locator(".item-title small").innerText(), /^claude\d@example\.test · 最近使用 /);
        }
        assert.equal(await agy.getByRole("progressbar").count(), 4);
        assert.match(await agy.locator(".agy-account-detail > small").innerText(), /^agy@example\.test · /);

        const measurements = await sidebar.evaluate(sidebar => {
          const rect = element => element.getBoundingClientRect();
          const spill = [...sidebar.querySelectorAll(".panel, article, .codex-account-head, .agy-account-actions, .codex-limit-row, .codex-limit-row > *")]
            .filter(element => element.scrollWidth > element.clientWidth + 1)
            .map(element => element.textContent.trim());
          const rows = [...sidebar.querySelectorAll(".codex-account-card .codex-limit-row")].map(row => {
            const [label, bar, percent, reset] = [...row.children].map(rect);
            return {
              barLeft: bar.left,
              sameLine: reset.top < percent.bottom && reset.bottom > percent.top,
              overlaps: label.right > bar.left + 1 || bar.right > percent.left + 1
                || (reset.top < percent.bottom && percent.right > reset.left + 1),
            };
          });
          const pageMain = sidebar.nextElementSibling.getBoundingClientRect();
          const box = rect(sidebar);
          const heights = selector => [...sidebar.querySelectorAll(selector)].map(card => rect(card).height);
          return {
            sidebar: box.height, top: box.top, bottom: box.bottom, mainTop: pageMain.top, width: box.width,
            codex: heights(".codex-account-card:not([data-claude-id])"),
            claude: heights("[data-claude-id]"), agy: heights(".agy-account-row"),
            rows, spill, pageOverflow: document.documentElement.scrollWidth > innerWidth,
          };
        });
        const {rows, spill, pageOverflow, ...boxes} = measurements;
        console.log(`${width}×${height} ${JSON.stringify(boxes)}`);
        assert.deepEqual(spill, [], "account content overflows horizontally");
        assert.equal(pageOverflow, false, "page overflows horizontally");
        assert.ok(rows.every(row => !row.overlaps && row.sameLine === desktop), "quota rows must fit without overlap");
        if (desktop) {
          assert.equal(new Set(rows.map(row => row.barLeft)).size, 1, "quota bars share a start column");
          assert.equal(measurements.top, measurements.mainTop);
          assert.ok(measurements.sidebar <= 850, `sidebar height is ${measurements.sidebar}px`);
          await sidebar.evaluate(element => element.scrollIntoView({block: "start", behavior: "instant"}));
          const visible = await sidebar.boundingBox();
          assert.ok(visible.y >= -1 && visible.y + visible.height <= height + 1,
            "all seven accounts must fit together when viewing the accounts section");
          const refresh = codex.first().locator("[data-refresh-codex-account]");
          assert.match(await refresh.getAttribute("title"), /刷新额度和模型.*额度更新于/);
          const claudeRefresh = claude.first().getByRole("button", {name: "刷新额度与校验"});
          assert.match(await claudeRefresh.getAttribute("title"), /上次更新/);
          assert.equal(Math.round((await claudeRefresh.boundingBox()).height), 28);
          const check = agy.locator("#check-local-agy-usage");
          const requests = () => page.evaluate(() => window.fixtureRequests);
          assert.ok((await requests()).every(([path, method]) => method === "GET" || (path === "/api/v1/system/update/check" && method === "POST")), "initial render keeps quota reads on demand");
          await refresh.click();
          await page.waitForFunction(() => window.fixtureRequests.some(([path, method]) =>
            path === "/api/v1/codex-accounts/codex-0/refresh" && method === "POST"));
          await check.click();
          await page.waitForFunction(() => window.fixtureRequests.some(([path, method]) =>
            path === "/api/v1/agy-accounts/local-usage" && method === "POST"));
          await agy.getByRole("progressbar", {name: /Gemini Models/}).first().waitFor();
          await agy.locator("[data-managed-usage]").click();
          await agy.locator("[data-managed-result] progress").first().waitFor();
          assert.equal(await agy.locator("#local-agy-usage-result progress").count(), 4);
          assert.equal((await requests()).filter(([path, method]) =>
            path === "/api/v1/agy-accounts/agy-0/usage" && method === "POST").length, 1);
        } else {
          assert.ok(measurements.mainTop > measurements.bottom);
          assert.equal(Math.round((await claude.first().getByRole("button", {name: "改名"}).boundingBox()).height), 36);
        }
        assert.deepEqual(errors, []);
      } finally {
        await page.close();
      }
    }
  } finally {
    server.close();
  }
}

if (import.meta.main) {
  const tools = process.env.AHA2_WEB_VALIDATION_DIR || resolve(root, ".tools/web-validation");
  const {chromium} = await import(pathToFileURL(resolve(tools, "node_modules/playwright/index.mjs")));
  const executablePath = process.env.AHA_BROWSER_EXECUTABLE || undefined;
  const browser = await chromium.launch({headless: true, executablePath});
  try {
    await verifyModelsProvidersLayout(browser);
    console.log("Verified desktop and mobile accounts layout in Chromium");
  } finally {
    await browser.close();
  }
}
