// Invoked by TestHostLoginBrowser with a loopback-only, synthetic owner store.
import assert from "node:assert/strict";
import {resolve} from "node:path";
import {pathToFileURL} from "node:url";

const url = process.argv[2];
assert.match(url, /^http:\/\/127\.0\.0\.1:\d+$/);
const tools = process.env.AHA2_WEB_VALIDATION_DIR || resolve(import.meta.dirname, "../../.tools/web-validation");
const {chromium} = await import(pathToFileURL(resolve(tools, "node_modules/playwright/index.mjs")));
const browser = await chromium.launch({headless: true, executablePath: process.env.AHA_BROWSER_EXECUTABLE || undefined});
try {
  const page = await browser.newPage({viewport: {width: 390, height: 840}});
  page.setDefaultTimeout(8000);
  const calls = [];
  const actions = [];
  page.on("request", request => {
    const path = new URL(request.url()).pathname;
    calls.push(path);
    if (path.endsWith("/switch-local")) actions.push(request.postDataJSON().action);
  });
  await page.goto(url + "/styles.css");
  await page.evaluate(async () => {
    const source = await (await fetch("/claude_accounts.js")).text();
    const {api} = await import(source.match(/from "(\.\/api\.js[^"]*)"/)[1]);
    const {renderClaudeAccounts, bindClaudeAccounts} = await import("/claude_accounts.js");
    const owner = await api.register({setup_token: "setup-test", username: "owner", password: "correct-horse-battery"});
    api.setCSRF(owner.csrf_token);
    const render = async () => {
      const {accounts} = await api.claudeAccounts(true);
      document.body.innerHTML = renderClaudeAccounts(accounts);
      bindClaudeAccounts(render);
    };
    await render();
  });
  const swap = page.locator("[data-login-guide=Claude]");
  await swap.click();
  const modal = page.locator("#account-login-guide");
  assert.match(await modal.innerText(), /target@example\.test/);
  await modal.locator("[data-service-user]").waitFor();
  assert.ok((await modal.locator("[data-service-user]").innerText()).trim());
  assert.match(await modal.innerText(), /正在运行的任务|Running tasks/);
  await page.keyboard.press("Escape");
  await modal.waitFor({state: "detached"});
  assert.deepEqual(actions, ["preview"]);
  await swap.click();
  await modal.locator("[data-verify]").click();
  await modal.getByText(/另一个账号|different account/).waitFor();
  await modal.locator("[data-authorize]").click();
  await modal.getByText(/已核对|Verified the local/).waitFor();
  assert.doesNotMatch(await modal.innerText(), /private-marker/);
  await page.keyboard.press("Escape");
  await page.locator("[data-local-account=d]").waitFor();
  assert.equal(await swap.count(), 0);
  const refresh = page.locator("[data-account-action=refresh]");
  assert.equal(await refresh.count(), 1);
  await refresh.press("Enter");
  await page.locator('progress[value="83"]').waitFor();
  assert.equal(calls.filter(path => path.endsWith("/refresh")).length, 1);
  assert.deepEqual(actions, ["preview", "preview", "verify", "authorize"]);
} finally {
  await browser.close();
}
