import assert from "node:assert/strict";
import {readFile} from "node:fs/promises";
import {resolve} from "node:path";
import {pathToFileURL} from "node:url";

const root = resolve(import.meta.dirname, "../..");
const tools = process.env.AHA_WEB_VALIDATION_DIR || resolve(root, ".tools/web-validation");
const {chromium} = await import(pathToFileURL(process.env.AHA_PLAYWRIGHT_MODULE || resolve(tools, "node_modules/playwright/index.mjs")));
const executablePath = process.env.AHA_BROWSER_EXECUTABLE;
// Use the same versioned module as channels.js so locale changes reach the page.
const source = await readFile(resolve(root, "web/build/channels.js"), "utf8");
const localeModule = source.match(/from "(\.\/i18n\.js[^"]*)"/)[1];
const browser = await chromium.launch({executablePath, headless: true});

try {
  for (const locale of ["zh-CN", "en-US"]) {
    const page = await browser.newPage({locale, viewport: {width: locale === "en-US" ? 420 : 1200, height: 800}});
    page.setDefaultTimeout(6000);
    const posts = [], errors = [];
    const items = Array.from({length: 136}, (_, i) => ({
      id: "delivery-" + i, conversation_id: "private", attempts: 1, version: String(i).padStart(43, "0"),
      unknown: i < 5, created_at: "2026-01-01T00:00:00Z", updated_at: new Date(Date.UTC(2026, 0, 1, 0, 0, i)).toISOString(),
    }));
    page.on("pageerror", error => errors.push(error.message));
    await page.route("**/*", async route => {
      const request = route.request(), url = new URL(request.url());
      if (url.pathname === "/") return route.fulfill({contentType: "text/html", body: '<link rel="stylesheet" href="/styles.css"><div data-channel-deliveries="demo" hidden></div><output></output>'});
      if (/^\/[\w-]+\.(js|css)$/.test(url.pathname)) return route.fulfill({path: resolve(root, "web/build", url.pathname.slice(1))});
      if (url.pathname === "/api/v1/channel-instances/demo/dead-letters" && request.method() === "GET") {
        const offset = Number(url.searchParams.get("cursor")), limit = Number(url.searchParams.get("limit"));
        const scoped = url.searchParams.get("conversation_id");
        const rows = scoped ? items.filter(item => item.conversation_id === scoped) : [...items, {...items[0], id: "excluded", conversation_id: "group"}];
        return route.fulfill({json: {items: rows.slice(offset, offset + limit), total: rows.length, unknown: scoped ? 5 : 6,
          next_cursor: offset + limit < rows.length ? String(offset + limit) : ""}});
      }
      if (url.pathname === "/api/v1/channel-instances/demo/dead-letters/skip" && request.method() === "POST") {
        posts.push(request.postDataJSON());
        return route.fulfill({json: {batch_id: "batch-demo", skipped: 133, already_processed: 1, rejected: 1, remaining: 4}});
      }
      errors.push(url.pathname);
      await route.abort();
    });
    await page.goto("http://127.0.0.1/");
    await page.evaluate(async ({locale, localeModule}) => {
      const {bindChannels} = await import("/channels.js");
      const {applyLocale} = await import(localeModule);
      applyLocale(locale);
      bindChannels({instances: [], context: {}, refresh: async () => {}, setMessage: (_, text) => { document.querySelector("output").textContent = text; }});
    }, {locale, localeModule});
    await page.locator(".channel-delivery-issue").first().waitFor();
    assert.match(await page.locator(".channel-delivery-issues header").innerText(), /137.*6/);
    assert.equal(await page.locator('[data-channel-delivery-action="skip"]').count(), 25);
    await page.locator("nav button").last().click();
    await page.getByText("delivery-25", {exact: true}).waitFor();
    await page.locator("nav button").first().click();
    await page.getByText("delivery-0", {exact: true}).waitFor();
    await page.locator("[data-skip-conversation]").click();
    await page.locator("[data-confirm-skip]").waitFor();
    assert.equal(await page.locator("dialog code").count(), 136);
    await page.locator("dialog [data-close]").click();
    assert.equal(posts.length, 0);
    await page.locator("[data-skip-conversation]").click();
    await page.locator("dialog input[type=number]").fill("135");
    const first = page.locator("dialog input[type=checkbox]").first();
    await first.uncheck();
    assert.match(await page.locator("dialog footer strong").innerText(), /134.*4/);
    await first.check();
    assert.match(await page.locator("dialog footer strong").innerText(), /135.*5/);
    if (locale === "en-US") assert.doesNotMatch(await page.locator("body").innerText(), /[\u3400-\u9fff]/);
    assert.ok(await page.locator("dialog").evaluate(d => d.scrollWidth <= d.clientWidth + 1));
    items.push({...items[0], id: "concurrent"});
    await page.locator("[data-confirm-skip]").click();
    await page.getByText(/batch-demo/).waitFor();
    assert.match(await page.locator("output").innerText(), /133.*1.*1.*4/);
    assert.deepEqual(posts, [{conversation_id: "private", confirm_skip_without_resend: true,
      items: items.slice(0, 135).map(({id, version, unknown}) => ({id, version, unknown}))}]);
    assert.deepEqual(errors, []);
    console.log(locale, "PASS: paging, cancel, 135 fixed IDs, 5 unknown, no replay");
    await page.close();
  }
} finally {
  await browser.close();
}
