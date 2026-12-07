import assert from "node:assert/strict";
import {createServer} from "node:http";
import {readFile} from "node:fs/promises";
import {resolve} from "node:path";
import {pathToFileURL} from "node:url";

const root = resolve(import.meta.dirname, "../..");
const tools = process.env.AHA2_WEB_VALIDATION_DIR || resolve(root, ".tools/web-validation");
const {chromium} = await import(pathToFileURL(resolve(tools, "node_modules/playwright/index.mjs")));

const html = `<!doctype html><html lang="zh-CN"><meta charset="utf-8"><link rel="stylesheet" href="/styles.css">
<main id="accounts"></main><script type="module">
import {renderClaudeAccounts, bindClaudeAccounts} from "/claude_accounts.js";

const base = "/api/v1/claude-accounts";
const json = value => new Response(JSON.stringify(value), {headers: {"Content-Type": "application/json"}});
let account = {id: "claude-1", label: "Managed <Claude>", email: "claude@example.test", subscription_type: "pro",
  status: "ready", credential_configured: true, last_used_at: "2026-12-01T08:00:00Z"};
const logins = new Map();
window.calls = [];
window.fixture = {
  completeLogin(id) {
    const login = logins.get(id);
    login.status = "succeeded";
    if (login.label) account = {...account, label: login.label};
    login.account = account;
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
      window.fixture.completeLogin(id);
    }
    return json({login});
  }

  if (suffix === "/import-local") account = {...account, label: "Local Claude"};
  if (suffix === "/import-json" || method === "PATCH") account = {...account, label: body.label};
  if (suffix === "/claude-1/refresh") {
    await new Promise(resolve => { window.fixture.releaseRefresh = resolve; });
    account = {...account, status: "invalid"};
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
  const page = await browser.newPage({permissions: ["clipboard-read", "clipboard-write"]});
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

  await panel.getByText("Managed <Claude>", {exact: true}).waitFor();
  await panel.getByText("claude@example.test · pro", {exact: true}).waitFor();
  await panel.getByText(/^最近使用 /).waitFor();
  await panel.getByText("可用", {exact: true}).waitFor();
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
  await selectFile(JSON.stringify(credentials));
  await dialog.waitFor({state: "hidden"});
  await waitCall("DELETE", "/login/login-8");
  await panel.getByText("Imported JSON Claude", {exact: true}).waitFor();
  assert.deepEqual((await calls()).find(call => call.suffix === "/import-json")?.body, {label: "Imported JSON Claude", credentials});
  assert.equal(await panel.getByText("fixture", {exact: true}).count(), 0);

  const refresh = panel.getByRole("button", {name: "校验"});
  await refresh.click();
  await page.waitForFunction(() => Boolean(window.fixture.releaseRefresh));
  assert.equal(await refresh.isDisabled(), true);
  assert.equal(await refresh.locator(".spin").count(), 1);
  await page.evaluate(() => window.fixture.releaseRefresh());
  await panel.getByText("凭据不可用", {exact: true}).waitFor();
  await waitForPanelStatus("校验完成，Claude 账号凭据不可用。");
  assert.equal(await refresh.isEnabled(), true);
  assert.equal(await refresh.locator(".spin").count(), 0);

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
  assert.deepEqual(errors, []);
  console.log("Verified Claude account dialog, OAuth, imports and row actions in Chromium");
} finally {
  await browser?.close();
  server.close();
}
