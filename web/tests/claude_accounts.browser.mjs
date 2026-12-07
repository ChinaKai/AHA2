import assert from "node:assert/strict";
import {createServer} from "node:http";
import {readFile} from "node:fs/promises";
import {resolve} from "node:path";
import {pathToFileURL} from "node:url";

const root = resolve(import.meta.dirname, "../..");
const tools = process.env.AHA2_WEB_VALIDATION_DIR || resolve(root, ".tools/web-validation");
const {chromium} = await import(pathToFileURL(resolve(tools, "node_modules/playwright/index.mjs")));

const html = `<!doctype html><meta charset="utf-8"><link rel="stylesheet" href="/styles.css">
<main id="accounts"></main><script type="module">
import {renderClaudeAccounts, bindClaudeAccounts} from "/claude_accounts.js";
window.calls = [];
let account = {id: "claude-1", label: "Managed Claude", email: "claude@example.test", subscription_type: "pro", status: "ready", credential_configured: true};
let login;
const json = value => new Response(JSON.stringify(value), {headers: {"Content-Type":"application/json"}});
window.fetch = async (input, init = {}) => {
  const method = init.method || "GET";
  const suffix = new URL(input, location.href).pathname.slice("/api/v1/claude-accounts".length);
  const body = JSON.parse(init.body || "{}");
  window.calls.push({method, suffix, body});
  if (!suffix) return json({accounts: account ? [account] : []});
  if (suffix === "/login" && method === "POST") {
    login = {id: "fixture", status: "awaiting_callback", authorization_url: "https://claude.ai/oauth/authorize?state=fixture"};
  }
  if (suffix.endsWith("/callback")) login = {id: "fixture", status: "succeeded"};
  if (suffix === "/login/fixture" && method === "DELETE") login = {id: "fixture", status: "cancelled"};
  if (suffix.startsWith("/login")) return json({login});
  if (suffix === "/import-json" || method === "PATCH") account = {...account, label: body.label};
  if (suffix === "/claude-1" && method === "DELETE") account = null;
  return json({account});
};
const render = async () => {
  const {accounts} = await (await fetch("/api/v1/claude-accounts")).json();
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
  const page = await browser.newPage();
  const errors = [];
  page.on("pageerror", error => errors.push(error.message));
  await page.goto(`http://127.0.0.1:${server.address().port}`);
  const panel = page.locator("#claude-accounts");
  await panel.getByText("Managed Claude").waitFor();
  const open = async () => {
    await panel.getByRole("button", {name: "OAuth 登录"}).click();
    return page.locator("dialog[open]").filter({hasText: "Claude OAuth 登录"});
  };
  let oauth = await open();
  await oauth.getByRole("checkbox").check();
  await oauth.getByRole("button", {name: /启动 claude auth login/}).click();
  const link = oauth.getByRole("link", {name: "打开授权链接"});
  await link.waitFor();
  assert.match(await link.getAttribute("href"), /^https:\/\/claude\.ai\/oauth\/authorize/);
  await oauth.getByRole("button", {name: "取消"}).click();
  await page.waitForFunction(() => window.calls.some(call => call.method === "DELETE" && call.suffix === "/login/fixture"));

  oauth = await open();
  await oauth.getByRole("button", {name: /启动 claude auth login/}).click();
  await oauth.getByRole("textbox", {name: "回调 URL 或授权码"}).fill("fixture-code");
  await oauth.getByRole("button", {name: "提交授权"}).click();
  await oauth.waitFor({state: "hidden"});
  assert.ok(await page.evaluate(() => window.calls.some(call => call.suffix === "/login" && call.body.proxy_enabled)));
  assert.ok(await page.evaluate(() => window.calls.some(call => call.suffix.endsWith("/callback") && call.body.callback === "fixture-code")));

  await panel.getByRole("button", {name: "导入本机登录"}).click();
  await page.waitForFunction(() => window.calls.some(call => call.suffix === "/import-local"));
  await panel.getByRole("button", {name: "导入 JSON"}).click();
  const imported = page.locator("dialog[open]").filter({hasText: "导入 Claude 凭据"});
  await imported.getByRole("textbox", {name: "备注名"}).fill("Imported Claude");
  await imported.getByRole("textbox", {name: ".credentials.json"}).fill('{"claudeAiOauth":{"accessToken":"fixture","refreshToken":"fixture","expiresAt":4102444800000}}');
  await imported.getByRole("button", {name: "导入", exact: true}).click();
  await panel.getByText("Imported Claude").waitFor();
  await page.evaluate(() => { window.prompt = () => "Renamed Claude"; window.confirm = () => true; });
  await panel.getByRole("button", {name: "改名"}).click();
  await panel.getByText("Renamed Claude").waitFor();
  await panel.getByRole("button", {name: "校验"}).click();
  await page.waitForFunction(() => window.calls.some(call => call.suffix === "/claude-1/refresh"));
  await panel.getByRole("button", {name: "删除"}).click();
  await panel.getByText("暂无托管账号").waitFor();
  assert.deepEqual(errors, []);
  console.log("Verified Claude OAuth, import, rename, refresh and delete in Chromium");
} finally {
  await browser?.close();
  server.close();
}
