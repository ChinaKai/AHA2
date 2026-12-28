import assert from "node:assert/strict";
import {createServer} from "node:http";
import {readFile} from "node:fs/promises";
import {resolve} from "node:path";
import {pathToFileURL} from "node:url";
import {verifyModelsProvidersLayout} from "./models_providers_layout.browser.mjs";

const root = resolve(import.meta.dirname, "../..");
const tools = process.env.AHA2_WEB_VALIDATION_DIR || resolve(root, ".tools/web-validation");
const {chromium} = await import(pathToFileURL(resolve(tools, "node_modules/playwright/index.mjs")));
const unsafeName = '<img src="fixture" data-unsafe="true">';

const html = `<!doctype html><html lang="zh-CN"><meta charset="utf-8"><link rel="stylesheet" href="/styles.css">
<main id="accounts"></main><script type="module">
import {renderClaudeAccounts, bindClaudeAccounts} from "/claude_accounts.js";

const base = "/api/v1/claude-accounts";
const json = (value, status = 200) => new Response(JSON.stringify(value), {status, headers: {"Content-Type": "application/json"}});
const initialUsage = {
  five_hour: {utilization: 58.75, remaining_percent: 41.25, resets_at: "2026-12-08T02:00:00Z"},
  seven_day: {utilization: 70, remaining_percent: 30, resets_at: "2026-12-12T04:15:00Z"},
  model_limits: [
    {display_name: "Fable", utilization: 77.3, remaining_percent: 22.7, resets_at: "2026-12-11T22:00:00Z"},
    {display_name: "fABLE", utilization: 95, remaining_percent: 5},
    {display_name: ${JSON.stringify(unsafeName)}, utilization: 5, remaining_percent: 95},
  ],
};
let account = {id: "claude-1", label: "", email: "claude@example.test", subscription_type: "pro",
  status: "ready", credential_configured: true, last_used_at: "2026-12-01T08:00:00Z",
  usage: initialUsage, usage_updated_at: "2026-12-07T18:00:00Z"};
const logins = new Map();
window.calls = [];
window.fixture = {
  completeLogin(id) {
    const login = logins.get(id);
    login.status = "succeeded";
    if (login.label) account = {...account, label: login.label};
    login.account = account;
  },
  async renderWithoutUsage() {
    const previous = account;
    account = {...account, usage: null, usage_updated_at: ""};
    await render();
    account = previous;
  },
  async setLabel(label) {
    account = {...account, label};
    await render();
  },
};

window.fetch = async (input, init = {}) => {
  const method = init.method || "GET";
  const suffix = new URL(input, location.href).pathname.slice(base.length);
  const body = JSON.parse(init.body || "{}");
  window.calls.push({method, suffix, body});
  if (!suffix) return json({accounts: account ? [account] : []});

  if (suffix === "/login" && method === "POST") {
    const id = "login-" + (logins.size + 1);
    const login = {id, status: "starting", label: body.label};
    logins.set(id, login);
    if (window.fixture.holdStart) {
      window.fixture.holdStart = false;
      await new Promise(resolve => { window.fixture.releaseStart = resolve; });
    }
    return json({login});
  }
  if (suffix.startsWith("/login/")) {
    const id = suffix.split("/")[2];
    const login = logins.get(id);
    if (method === "DELETE") {
      if (login.status === "succeeded") throw new Error("Unexpected cancellation of completed login");
      login.status = "cancelled";
    } else if (suffix.endsWith("/callback")) {
      login.status = "verifying";
    } else if (login.status === "starting") {
      login.status = "awaiting_callback";
      const scheme = window.fixture.insecure ? "http" : "https";
      login.authorization_url = scheme + "://claude.ai/oauth/authorize?state=" + id;
    } else if (login.status === "verifying") {
      if (window.fixture.deleting) {
        login.status = "failed";
        login.error_code = "claude_account_deletion_pending";
      } else {
        window.fixture.completeLogin(id);
      }
    }
    return json({login});
  }

  if (suffix === "/import-local") account = {...account, label: "Local Claude"};
  if (suffix === "/import-json" && window.fixture.deleting) return json({error: "claude_account_deletion_pending"}, 409);
  if (suffix === "/import-json" || method === "PATCH") account = {...account, label: body.label};
  if (suffix === "/claude-1/refresh") {
    if (window.fixture.busy) return json({error: "claude_account_in_use"}, 409);
    if (window.fixture.rateLimited) {
      account = {...account, usage_error: "额度查询过于频繁，请稍后重试（90 秒后）"};
    } else {
      await new Promise(resolve => { window.fixture.releaseRefresh = resolve; });
      account = {...account, usage_updated_at: "2026-12-07T19:00:00Z", usage: {
        ...initialUsage,
        five_hour: {...initialUsage.five_hour, utilization: 90, remaining_percent: 10},
        model_limits: [...initialUsage.model_limits,
          {display_name: "oPuS", utilization: 95, remaining_percent: 5},
          {display_name: "sOnNeT", utilization: 20, remaining_percent: 80},
        ],
        seven_day_opus: {utilization: 90, remaining_percent: 10},
        seven_day_sonnet: {utilization: 25, remaining_percent: 75},
        extra_usage: {utilization: 15, remaining_percent: 85},
      }};
    }
  }
  if (suffix === "/claude-1" && method === "DELETE") account = null;
  return json({account});
};

const render = async () => {
  const {accounts} = await (await fetch(base)).json();
  document.querySelector("#accounts").innerHTML = renderClaudeAccounts(accounts);
  bindClaudeAccounts(render);
};
await render();
</script>`;
const server = createServer(async (request, response) => {
  const name = new URL(request.url, "http://localhost").pathname;
  try {
    if (name === "/") {
      response.setHeader("Content-Type", "text/html");
      response.end(html);
    } else if (/^\/[a-z0-9_]+\.(js|css)$/.test(name)) {
      const body = await readFile(resolve(root, "web/build", name.slice(1)));
      response.setHeader("Content-Type", name.endsWith(".css") ? "text/css" : "text/javascript");
      response.end(body);
    } else { response.writeHead(404).end(); }
  } catch { response.writeHead(404).end(); }
});
await new Promise(resolve => server.listen(0, "127.0.0.1", resolve));
let browser;
try {
  const executablePath = process.env.AHA_BROWSER_EXECUTABLE || undefined;
  browser = await chromium.launch({headless: true, executablePath});
  const page = await browser.newPage({permissions: ["clipboard-read", "clipboard-write"], timezoneId: "UTC"});
  const errors = [];
  page.on("pageerror", error => errors.push(error.message));
  await page.goto(`http://127.0.0.1:${server.address().port}`);
  const panel = page.locator("#claude-accounts");
  const add = panel.locator(".panel-head #add-claude-account");
  const dialog = page.getByRole("dialog", {name: "添加 Claude 账号"});
  const note = dialog.getByRole("textbox", {name: "账号备注"});
  const auth = dialog.getByRole("textbox", {name: "授权链接"});
  const proxy = dialog.getByRole("checkbox", {name: "OAuth 登录使用共享代理"});
  const cancel = dialog.getByRole("button", {name: "取消"});
  const submit = dialog.getByRole("button", {name: "添加账号"});
  const copy = dialog.getByRole("button", {name: "复制授权链接"});
  const fileInput = dialog.locator("#claude-account-json");
  const importStatus = dialog.locator("#claude-import-status");
  const panelStatus = panel.locator("[data-claude-feedback]");
  const progress = panel.getByRole("progressbar");
  const refresh = panel.getByRole("button", {name: "刷新额度与校验"});
  const calls = () => page.evaluate(() => window.calls);
  const waitCall = (method, suffix) => page.waitForFunction(({method, suffix}) =>
    window.calls.some(call => call.method === method && call.suffix === suffix), {method, suffix});
  const countCalls = async (method, suffix) => (await calls()).filter(call => call.method === method && call.suffix === suffix).length;
  const open = async () => {
    await add.click();
    await dialog.waitFor();
  };
  const authorization = id => `https://claude.ai/oauth/authorize?state=login-${id}`;
  const waitForAuth = id => page.waitForFunction(value => document.querySelector("#claude-auth-url")?.value === value, authorization(id));
  const waitForPanelStatus = message => panelStatus.getByText(message, {exact: true}).waitFor();

  await panel.locator(".item-title strong").getByText("claude@example.test", {exact: true}).waitFor();
  assert.equal(await panel.getByText("claude@example.test", {exact: true}).count(), 1);
  assert.deepEqual(await progress.evaluateAll(elements => elements.map(el => [el.max, el.value, el.parentElement.classList[1]])),
    [[100, 41.25, "good"], [100, 30, "warn"], [100, 22.7, "warn"], [100, 95, "good"]]);
  assert.deepEqual(await panel.locator(".codex-limit-row > span").allTextContents(), ["5小时", "周额度", "Fable", unsafeName]);
  assert.equal(await panel.getByRole("progressbar", {name: unsafeName + "剩余 95%", exact: true}).count(), 1);
  assert.equal(await panel.locator("img, [data-unsafe]").count(), 0);
  for (const text of ["41.25% 剩余", "30% 剩余", "22.7% 剩余", "12-08 02:00 重置", "12-12 04:15 重置", "12-11 22:00 重置"]) {
    await panel.getByText(text, {exact: true}).waitFor();
  }
  assert.match(await refresh.getAttribute("title"), /上次更新 2026-12-07 18:00/);
  await page.evaluate(() => window.fixture.renderWithoutUsage());
  await panel.getByText("尚未更新额度", {exact: true}).waitFor();
  assert.equal(await progress.count(), 0);
  await page.evaluate(() => window.fixture.setLabel("Managed <Claude>"));
  await panel.getByText("Managed <Claude>", {exact: true}).waitFor();
  await panel.locator(".item-title small").getByText("claude@example.test · 最近使用 2026-12-01 08:00", {exact: true}).waitFor();
  await panel.locator(".codex-account-meta .status.good").getByText("pro", {exact: true}).waitFor();
  assert.equal(await countCalls("POST", "/claude-1/refresh"), 0);
  assert.equal(await panel.locator(".panel-head strong").innerText(), "Claude 官方账号");
  assert.equal(await add.innerText(), "添加账号");
  assert.equal(await add.locator("svg").count(), 1);
  assert.equal(await panel.getByRole("button", {name: /导入|选择 JSON|OAuth 登录/}).count(), 0);

  await open();
  assert.equal(await dialog.getAttribute("id"), "claude-account-dialog");
  assert.equal(await dialog.getAttribute("class"), "wide");
  assert.equal(await auth.getAttribute("readonly"), "");
  assert.equal(await proxy.isChecked(), true);
  assert.deepEqual(await dialog.locator(".dialog-actions > button").allTextContents(), ["取消", "导入本机登录", "选择 JSON 文件", "添加账号"]);
  assert.equal(await submit.getAttribute("class"), "primary");
  await waitForAuth(1);
  await copy.click();
  await dialog.getByText("授权链接已复制。", {exact: true}).waitFor();
  assert.equal(await page.evaluate(() => navigator.clipboard.readText()), authorization(1));

  await note.fill("Proxy switch note");
  await proxy.uncheck();
  await waitForAuth(2);
  const initialLoginCalls = (await calls()).filter(call => call.method !== "GET");
  assert.deepEqual(initialLoginCalls, [
    {method: "POST", suffix: "/login", body: {label: "", proxy_enabled: true}},
    {method: "DELETE", suffix: "/login/login-1", body: {}},
    {method: "POST", suffix: "/login", body: {label: "Proxy switch note", proxy_enabled: false}},
  ]);
  const callback = dialog.getByRole("textbox", {name: "Callback URL / 授权码"});
  const callbackURL = "http://localhost:1455/auth/callback?code=fixture-code&state=fixture-state";
  await note.fill("OAuth Claude");
  await callback.fill(callbackURL);
  await submit.click();
  await dialog.waitFor({state: "hidden"});
  await panel.getByText("OAuth Claude", {exact: true}).waitFor();
  assert.deepEqual((await calls()).find(call => call.suffix === "/login/login-2/callback")?.body, {callback: callbackURL});
  assert.equal(await countCalls("DELETE", "/login/login-2"), 0);

  await open();
  await waitForAuth(3);
  await note.fill("Automatic Claude");
  await page.evaluate(() => window.fixture.completeLogin("login-3"));
  await dialog.waitFor({state: "hidden"});
  await panel.getByText("Automatic Claude", {exact: true}).waitFor();
  assert.equal(await countCalls("DELETE", "/login/login-3"), 0);

  await open();
  await waitForAuth(4);
  await cancel.click();
  await waitCall("DELETE", "/login/login-4");

  await page.evaluate(() => { window.fixture.insecure = true; });
  await open();
  await dialog.getByText("授权链接无效。请关闭弹窗后重新添加账号。", {exact: true}).waitFor();
  assert.equal(await auth.inputValue(), "");
  assert.equal(await copy.isDisabled(), true);
  assert.equal(await submit.isDisabled(), true);
  await dialog.locator(".dialog-head .icon-button").click();
  await waitCall("DELETE", "/login/login-5");
  await page.evaluate(() => { window.fixture.insecure = false; });

  await page.evaluate(() => { window.fixture.holdStart = true; });
  await open();
  await page.waitForFunction(() => Boolean(window.fixture.releaseStart));
  await page.keyboard.press("Escape");
  await dialog.waitFor({state: "hidden"});
  await open();
  await page.evaluate(() => window.fixture.releaseStart());
  await waitCall("DELETE", "/login/login-6");
  await waitForAuth(7);
  assert.equal(await countCalls("GET", "/login/login-6"), 0);

  await note.fill("Imported local Claude");
  await dialog.getByRole("button", {name: "导入本机登录"}).click();
  await dialog.waitFor({state: "hidden"});
  await waitCall("DELETE", "/login/login-7");
  await panel.getByText("Imported local Claude", {exact: true}).waitFor();
  assert.deepEqual((await calls()).find(call => call.suffix === "/import-local")?.body, {label: "Imported local Claude"});

  await open();
  await waitForAuth(8);
  await note.fill("Imported JSON Claude");
  const selectFile = async content => {
    const chooser = page.waitForEvent("filechooser");
    await dialog.getByRole("button", {name: "选择 JSON 文件"}).click();
    const selected = await chooser;
    assert.equal(await selected.element().getAttribute("id"), await fileInput.getAttribute("id"));
    await selected.setFiles({name: ".credentials.json", mimeType: "application/json", buffer: Buffer.from(content)});
  };
  await selectFile("{invalid");
  await importStatus.getByText("无法读取有效的 JSON，请选择 Claude 凭据文件。", {exact: true}).waitFor();
  assert.equal(await countCalls("POST", "/import-json"), 0);
  const credentials = {claudeAiOauth: {accessToken: "fixture", refreshToken: "fixture", expiresAt: 4102444800000}};
  const credentialJSON = JSON.stringify(credentials);
  await selectFile(credentialJSON.padEnd(256 * 1024 + 1));
  await importStatus.getByText("Claude 凭据 JSON 文件不能超过 256 KiB。", {exact: true}).waitFor();
  assert.equal(await countCalls("POST", "/import-json"), 0);
  await selectFile(credentialJSON.padEnd(256 * 1024));
  await dialog.waitFor({state: "hidden"});
  await waitCall("DELETE", "/login/login-8");
  await panel.getByText("Imported JSON Claude", {exact: true}).waitFor();
  assert.deepEqual((await calls()).find(call => call.suffix === "/import-json")?.body, {label: "Imported JSON Claude", credentials});
  assert.equal(await panel.getByText("fixture", {exact: true}).count(), 0);

  await refresh.click();
  await page.waitForFunction(() => Boolean(window.fixture.releaseRefresh));
  assert.equal(await refresh.isDisabled(), true);
  assert.equal(await refresh.locator(".spin").count(), 1);
  await page.evaluate(() => window.fixture.releaseRefresh());
  await waitForPanelStatus("Claude 账号额度已刷新。");
  assert.equal(await refresh.isEnabled(), true);
  assert.equal(await refresh.locator(".spin").count(), 0);
  assert.match(await refresh.getAttribute("title"), /上次更新 2026-12-07 19:00/);
  const readBars = () => progress.evaluateAll(elements => elements.map(el => [el.value, el.parentElement.classList[1], getComputedStyle(el).accentColor]));
  const refreshedBars = await readBars();
  assert.deepEqual(refreshedBars.map(([value, tone]) => [value, tone]),
    [[10, "bad"], [30, "warn"], [22.7, "warn"], [95, "good"], [5, "bad"], [80, "good"], [85, "good"]]);
  assert.deepEqual(await panel.locator(".codex-limit-row > span").allTextContents(),
    ["5小时", "周额度", "Fable", unsafeName, "oPuS", "sOnNeT", "额外用量"]);
  assert.equal(new Set(refreshedBars.map(([, , color]) => color)).size, 3);
  const quotaError = panel.locator(".codex-account-error");
  await page.evaluate(() => { window.fixture.rateLimited = true; });
  await refresh.click();
  await quotaError.getByText("额度查询过于频繁，请稍后重试（90 秒后）", {exact: true}).waitFor();
  assert.deepEqual(await readBars(), refreshedBars);
  assert.match(await refresh.getAttribute("title"), /上次更新 2026-12-07 19:00/);
  await page.evaluate(() => { window.fixture.busy = true; });
  await refresh.click();
  await waitForPanelStatus("该账号正在运行任务或刷新额度，请稍后重试。");
  assert.deepEqual(await readBars(), refreshedBars);

  page.once("dialog", nativeDialog => {
    assert.equal(nativeDialog.type(), "prompt");
    assert.equal(nativeDialog.defaultValue(), "Imported JSON Claude");
    void nativeDialog.accept("Renamed Claude");
  });
  await panel.getByRole("button", {name: "改名"}).click();
  await panel.getByText("Renamed Claude", {exact: true}).waitFor();
  await waitForPanelStatus("Claude 账号备注已更新。");

  const remove = panel.getByRole("button", {name: "删除"});
  page.once("dialog", nativeDialog => { void nativeDialog.dismiss(); });
  await remove.click();
  assert.equal(await countCalls("DELETE", "/claude-1"), 0);
  page.once("dialog", nativeDialog => {
    assert.equal(nativeDialog.type(), "confirm");
    void nativeDialog.accept();
  });
  await remove.click();
  await panel.getByText("添加 Claude Code 账号后，可在 Task 与 Agent 配置中选择独立账号。").waitFor();
  await waitForPanelStatus("Claude 账号已删除。");
  assert.deepEqual((await calls()).filter(call => call.method === "DELETE").map(call => call.suffix),
    ["/login/login-1", "/login/login-4", "/login/login-5", "/login/login-6", "/login/login-7", "/login/login-8", "/claude-1"]);

  await page.evaluate(() => { window.fixture.deleting = true; });
  await open();
  await waitForAuth(9);
  await selectFile(credentialJSON);
  const retryMessage = "该 Claude 账号正在删除，请在删除完成后重试。";
  await importStatus.getByText(retryMessage, {exact: true}).waitFor();
  await waitForAuth(10);
  await callback.fill(callbackURL);
  await submit.click();
  await dialog.locator("#claude-login-status").getByText(retryMessage + "请关闭弹窗后重新添加账号。", {exact: true}).waitFor();
  await cancel.click();
  await dialog.waitFor({state: "hidden"});
  assert.deepEqual(errors, []);
  console.log("Verified Claude OAuth, imports, quota bars, refresh and retained snapshots in Chromium");
  await verifyModelsProvidersLayout(browser);
} finally {
  await browser?.close();
  server.close();
}
