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
  page.on("request", request => calls.push([new URL(request.url()).pathname, request.method()]));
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
  const swap = page.locator('[data-login-guide="Claude"][data-id="claude-b"]');
  await swap.click();
  const modal = page.locator("#account-login-guide");
  await modal.waitFor();
  const confirm = modal.locator("[data-authorize]");
  await page.waitForFunction(() => {
    const btn = document.querySelector("#account-login-guide [data-authorize]");
    return Boolean(btn && !btn.disabled);
  });
  const modalText = await modal.innerText();
  assert.match(modalText, /b@example\.test/);
  assert.match(modalText, /Linux|macOS|Windows/);
  assert.match(modalText, /OAuth/);
  assert.equal(calls.filter(([path]) => path.endsWith("/switch-local")).length, 0);
  await confirm.click();
  await modal.waitFor({state: "detached"});
  await page.locator('[data-local-account="claude-b"]').waitFor();
  assert.equal(await swap.count(), 0);
  assert.doesNotMatch(await page.locator("body").innerText(), /private-marker|claude-access-|claude-refresh-/);
  const rowB = page.locator('[data-claude-id="claude-b"]');
  const refresh = rowB.locator("[data-account-action=refresh]");
  assert.equal(await refresh.count(), 1);
  await refresh.press("Enter");
  await rowB.locator('progress[value="83"]').waitFor();
  assert.equal(calls.filter(([path]) => path.endsWith("/claude-b/refresh")).length, 1);
  assert.equal(calls.filter(([path]) => path.endsWith("/claude-b/switch-local")).length, 1);
} finally {
  await browser.close();
}
