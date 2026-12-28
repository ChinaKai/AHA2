// Run via TestQuotaBrowser against a disposable owner server.
import assert from "node:assert/strict";
import {resolve} from "node:path";
import {pathToFileURL} from "node:url";

const url = process.argv[2];
assert.match(url, /^http:\/\/127\.0\.0\.1:\d+$/);
const tools = process.env.AHA2_WEB_VALIDATION_DIR || resolve(import.meta.dirname, "../../.tools/web-validation");
const {chromium} = await import(pathToFileURL(resolve(tools, "node_modules/playwright/index.mjs")));
const browser = await chromium.launch({headless: true, executablePath: process.env.AHA_BROWSER_EXECUTABLE || undefined});
try {
  const page = await browser.newPage({viewport: {width: 390, height: 844}});
  page.setDefaultTimeout(5000);
  const posts = [];
  page.on("request", r => { if (r.method() === "POST") posts.push(new URL(r.url()).pathname); });
  await page.goto(url + "/styles.css");
  const enter = (provider, locale) => page.evaluate(async ({provider, locale}) => {
    const module = "/" + provider + "_accounts.js";
    const src = await (await fetch(module)).text();
    const {api} = await import(src.match(/from "(\.\/api\.js[^"]*)"/)[1]);
    const {applyLocale} = await import(src.match(/from "(\.\/i18n\.js[^"]*)"/)[1]);
    let owner = await api.authStatus();
    if (!owner.authenticated) {
      owner = await api.register({setup_token: "setup-test", username: "owner", password: "correct-horse-battery"});
    }
    api.setCSRF(owner.csrf_token);
    if (!document.querySelector("link[rel=stylesheet]")) {
      const css = document.createElement("link");
      css.rel = "stylesheet";
      css.href = "/styles.css";
      await new Promise((ok, fail) => {
        css.onload = ok;
        css.onerror = fail;
        document.head.append(css);
      });
    }
    document.body.replaceChildren();
    applyLocale(locale);
    const ui = await import(module);
    const render = async () => {
      const data = provider === "agy" ? await ui.loadAgyAccounts() : await api[provider + "Accounts"]();
      const {accounts} = data;
      const setMessage = () => {};
      if (provider === "agy") {
        document.body.innerHTML = ui.renderAgyAccounts(accounts, data.local_login);
        ui.bindAgyAccounts({changed: render, setMessage});
      } else if (provider === "codex") {
        document.body.innerHTML = ui.renderCodexAccounts(accounts);
        ui.bindCodexAccounts({accounts, onChanged: render, setMessage});
      } else {
        document.body.innerHTML = ui.renderClaudeAccounts(accounts);
        ui.bindClaudeAccounts(render);
      }
    };
    await render();
  }, {provider, locale});
  for (const [provider, value] of [["agy", 25], ["claude", 83], ["codex", 82]]) {
    const savedTime = () => page.evaluate(async name => {
      const list = await (await fetch("/api/v1/" + name + "-accounts")).json();
      const row = list.accounts[0];
      return row.usage?.checked_at ?? row.usage_updated_at;
    }, provider);
    const refresh = page.locator('[data-account-action="refresh"]');
    const bar = page.locator('progress:not([aria-hidden])').first();
    const error = page.locator(".codex-account-error, [data-managed-result] .bad.detect-status");
    await enter(provider, "zh-CN");
    if (provider !== "codex") {
      assert.equal(await bar.count(), 0);
      await refresh.click();
    } // Codex already auto-refreshes a never-checked account.
    await page.locator('progress[value="' + value + '"]').first().waitFor();
    const first = await savedTime();
    assert.ok(Number.isFinite(Date.parse(first)), provider + " missing original check time");
    const count = posts.length;
    await page.reload();
    await enter(provider, "en-US");
    assert.equal(await bar.count(), 1, provider + " lost quota after F5");
    assert.equal(await bar.getAttribute("value"), String(value));
    assert.match(await page.locator("article").innerText(), /Last (checked|updated)/);
    assert.equal(await savedTime(), first);
    assert.equal(await page.evaluate(() => document.body.scrollWidth <= innerWidth), true);
    await enter(provider, "zh-CN");
    assert.equal(await bar.getAttribute("value"), String(value));
    assert.match(await page.locator("article").innerText(), /上次/);
    assert.equal(posts.length, count);
    for (let i = 0; i < 2; i++) {
      await refresh.click();
      await error.waitFor();
      await page.locator('[data-account-action="refresh"]:enabled').waitFor();
      assert.equal(await bar.getAttribute("value"), String(value));
      assert.match(await page.locator("article").innerText(), /上次/);
      assert.equal(await savedTime(), first);
    }
    await refresh.click();
    await page.locator('progress[value="0"]:not([aria-hidden])').first().waitFor();
    assert.equal(await error.count(), 0);
    assert.ok(Date.parse(await savedTime()) > Date.parse(first));
    assert.equal(posts.length, count + 3);
    assert.equal(await page.evaluate(() => document.body.scrollWidth <= innerWidth), true);
    console.log(provider, "reload / re-entry / error / empty / zero OK");
  }
  assert.equal(posts.some(p => p.endsWith("/switch-local")), false);
} finally {
  await browser.close();
}
