import assert from "node:assert/strict";
import {createServer} from "node:http";
import {readFile} from "node:fs/promises";
import {resolve} from "node:path";
import {pathToFileURL} from "node:url";

// Real surface switching, inline profile choice and lease release.
const root = resolve(import.meta.dirname, "../..");
const tools = resolve(root, ".tools/web-validation");
const playwrightModule = process.env.AHA_PLAYWRIGHT_MODULE || resolve(tools, "node_modules/playwright/index.mjs");
const {chromium} = await import(pathToFileURL(playwrightModule));
const launchOptions = process.env.AHA_BROWSER_EXECUTABLE
  ? {executablePath: process.env.AHA_BROWSER_EXECUTABLE, chromiumSandbox: true, ignoreDefaultArgs: ["--headless"],
      args: ["--headless=new", "--disable-background-networking", "--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1",
        "--proxy-server=http://127.0.0.1:1", "--proxy-bypass-list=127.0.0.1"]}
  : {};
const csp = (await readFile(resolve(root, "internal/httpapi/server.go"), "utf8")).match(/Set\("Content-Security-Policy", "([^"]+)"\)/)[1];

const now = "2026-11-17T09:00:00Z";
const grant = {
  id: "browser_grant_1", task_id: "task-1", profile_id: "browser_profile_1",
  session_id: "browser_session_1", capabilities: ["open_tab", "navigate", "snapshot"],
  expires_at: "2026-11-18T09:00:00Z", created_at: now, updated_at: now, status: "active",
  session: {id: "browser_session_1", profile_id: "browser_profile_1", host_id: "local", state: "ready", started_at: now, created_at: now, updated_at: now},
};
const tab = {
  id: "browser_tab_1", session_id: "browser_session_1", grant_id: "browser_grant_1", task_id: "task-1",
  url: "https://example.com/home", title: "首页", origin: "owner", active: true, created_at: now, updated_at: now,
};
const host = {available: true, host_id: "local", version: "0.1.0", platform: "win32", edge_available: true};
const bootstrap = `
import {renderDesktopPanel, bindDesktopPanel, stopDesktopPanel} from "/desktop_panel.js";
const json = (value, status = 200) => new Response(JSON.stringify(value), {status, headers: {"Content-Type": "application/json"}});
window.__granted = null;
window.__supportsWindows = true;
window.__frames = 0;
window.__opens = [];
window.__openDelay = 0;
window.__grantDeletes = 0;
const GRANT = ${JSON.stringify(grant)};
const TAB = ${JSON.stringify(tab)};
const HOST = ${JSON.stringify(host)};
const profiles = [{id: "browser_profile_1", name: "工作浏览器", browser_kind: "edge", host_id: "local",
  state: "ready", host_available: true, created_at: ${JSON.stringify(now)}, updated_at: ${JSON.stringify(now)},
  session: GRANT.session}];
profiles.push({...profiles[0], id:"browser_profile_2",name:"测试浏览器"});
const browserState = () => ({task_id: "task-1", supports_windows: window.__supportsWindows, profiles, grants: window.__granted ? [window.__granted] : [],
  tabs: window.__granted ? [TAB] : [], host: HOST});
window.fetch = async (input, init = {}) => {
  const url = new URL(typeof input === "string" ? input : input.url, location.origin);
  const path = url.pathname;
  const method = String(init.method || "GET").toUpperCase();
  if (path === "/api/v1/tasks/task-1/desktop") {
    return json({status: {supported: true, foreground_supported: true, targets_supported: true,
      shared_control_supported: true, stream_supported: false, session: null}});
  }
  if (path === "/api/v1/tasks/task-1/desktop/targets") {
    return json({targets: {windows: [], desktops: [], monitors: [], desktop_switch_supported: false}});
  }
  if (path === "/api/v1/tasks/task-1/browser") return json({ok: true, browser: browserState()});
  if (path === "/api/v1/tasks/task-1/browser-sessions" && method === "POST") {
    window.__request = JSON.parse(init.body);
    window.__granted = {...GRANT, profile_id:window.__request.profile_id, shared_window: window.__request.shared_window};
    return json({ok: true, grant: window.__granted, session: GRANT.session});
  }
  if (path === "/api/v1/browser-grants/browser_grant_1" && method === "DELETE") {
    window.__granted = null;
    window.__grantDeletes++;
    return json({ok: true, grant: {...GRANT, status: "revoked"}});
  }
  if (path === "/api/v1/browser-grants/browser_grant_1/bookmarks") return json({ok: true, bookmarks: []});
  if (path === "/api/v1/browser-grants/browser_grant_1/tabs" && method === "POST") {
    const payload = JSON.parse(String(init.body || "{}"));
    window.__opens.push(payload.url);
    if (window.__openDelay) await new Promise(resolve => setTimeout(resolve, window.__openDelay));
    return json({ok: true, tab: {...TAB, id: "browser_tab_opened", url: payload.url}});
  }
  if (/\\/tabs\\/[a-z0-9_]+\\/frame$/.test(path)) {
    window.__frames++;
    return new Response(new Uint8Array([0xff, 0xd8, 0xff, 1, 0xff, 0xd9]), {status: 200, headers: {"Content-Type": "image/jpeg"}});
  }
  if (path.startsWith("/api/v1/")) return json({ok: true});
  return json({});
};
window.mountPanel = () => {
  stopDesktopPanel();
  const fixture = document.querySelector("#fixture");
  fixture.innerHTML = "";
  const detail = {task: {id: "task-1", read_only: false}};
  fixture.innerHTML = renderDesktopPanel(detail);
  bindDesktopPanel(detail, () => {});
};
window.unmountPanel = () => stopDesktopPanel();
window.mountPanel();
`;
const html = `<!doctype html><html><head><meta charset="utf-8"><link rel="stylesheet" href="/styles.css"></head><body>
  <main id="fixture" style="width:720px;height:860px"></main><script type="module" src="/fixture.js"></script>
</body></html>`;
const server = createServer(async (request, response) => {
  const name = new URL(request.url, "http://localhost").pathname;
  try {
    response.setHeader("Content-Security-Policy", csp);
    if (name === "/" || name === "/index.html") {
      response.setHeader("Content-Type", "text/html");
      response.end(html);
    } else if (name === "/fixture.js") {
      response.setHeader("Content-Type", "text/javascript");
      response.end(bootstrap);
    } else if (name === "/browser-newtab") {
      response.setHeader("Content-Type", "text/html");
      response.end(await readFile(resolve(root, "web/build/browser-newtab.html")));
    } else {
      if (!/^\/(?:vendor\/)?[a-z0-9_-]+\.(?:js|css)$/.test(name)) { response.writeHead(404).end(); return; }
      response.setHeader("Content-Type", name.endsWith(".css") ? "text/css" : "text/javascript");
      response.end(await readFile(resolve(root, "web/build", name.slice(1))));
    }
  } catch { response.writeHead(404).end(); }
});
await new Promise(resolvePromise => server.listen(0, "127.0.0.1", resolvePromise));
const base = `http://127.0.0.1:${server.address().port}`;

let browser;
const waitFor = async (page, predicate, options = {}) => {
  const timeout = options.timeout ?? 5000;
  const deadline = Date.now() + timeout;
  while (Date.now() < deadline) {
    if (await page.evaluate(predicate)) return;
    await page.waitForTimeout(50);
  }
  throw new Error("timed out waiting for the split browser panel");
};
try {
  browser = await chromium.launch({...launchOptions, headless: true});
  const page = await browser.newPage({viewport: {width: 1200, height: 900}});
  const errors = [];
  page.on("pageerror", error => errors.push(error.message));
  await page.goto(base, {waitUntil: "networkidle"});

  assert.equal(await page.locator('#desktop-control-mode,#desktop-targets-popover,[data-desktop-popover="targets"],#desktop-empty-target').count(),0);
  assert.equal(await page.locator("#desktop-window").isVisible(),true);
  await page.press('[data-desktop-surface="browser"]', "Enter");
  await page.waitForSelector("#desktop-browser-attach", {timeout: 5000});
  assert.equal(await page.locator("#desktop-display-target").isVisible(),false);
  assert.equal(await page.locator("#desktop-browser-open-targets").count(),0);
  assert.deepEqual(await page.evaluate(()=>[window.__request,window.__opens.length,window.__grantDeletes]),[undefined,0,0]);
  const picker = page.locator("#desktop-browser-target");
  assert.equal(await picker.locator("#desktop-browser-profile").count(), 1);
  assert.equal(await picker.locator("#desktop-browser-attach").count(), 1);
  for (const forbidden of ["#desktop-browser-frame", "[data-browser-tab]", "#desktop-browser-url", "#desktop-browser-bookmarks", ".desktop-browser-preview"]) {
    assert.equal(await picker.locator(forbidden).count(), 0, `picker must not contain ${forbidden}`);
  }

  // Window sharing is default when supported and is not exposed as a manual checkbox.
  assert.equal(await page.locator("#desktop-browser-window").count(), 0);
  // Attach requests shared_window: true with cookies, and shows bookmarks.
  await page.click("#desktop-browser-attach");
  await page.waitForSelector("#desktop-browser-tabs");
  assert.equal(await page.locator("#desktop-browser-control").isVisible(), true);
  assert.equal(await page.locator("#desktop-browser-tabs [data-browser-tab]").count(), 1);
  assert.equal(await page.locator("#desktop-browser-bookmarkbar").isVisible(), true);
  assert.equal(await page.evaluate(() => window.__request.shared_window), true);
  assert.equal(await page.evaluate(() => window.__request.capabilities.includes("cookies")), true);
  assert.equal(await page.locator(".desktop-browser-preview").isVisible(), true);
  assert.equal(await page.locator("#desktop-stop").isEnabled(), true);

  // Viewing the other surfaces must preserve the grant.
  await page.click('[data-desktop-surface="display"]');
  assert.equal(await picker.isVisible(),false);
  await page.click('[data-desktop-surface="browser"]');
  assert.equal(await picker.isVisible(),true);
  assert.equal(await page.evaluate(()=>window.__grantDeletes),0);
  assert.equal(await page.locator("#desktop-browser-release").innerText(), "关闭共享浏览器");
  assert.equal(await picker.locator(".desktop-browser-preview").count(), 0);
  assert.equal(await picker.locator("#desktop-browser-tabs").count(), 0);

  await page.selectOption("#desktop-browser-profile","browser_profile_2");
  assert.equal(await page.evaluate(()=>window.__granted.profile_id),"browser_profile_1");
  assert.equal(await page.evaluate(()=>window.__grantDeletes),0);
  await page.click("#desktop-browser-release");
  await page.waitForSelector("#desktop-browser-attach:enabled");
  assert.equal(await page.inputValue("#desktop-browser-profile"),"browser_profile_2");
  await page.click("#desktop-browser-attach");
  await waitFor(page,()=>window.__granted?.profile_id==="browser_profile_2");

  // Header stop closes the browser sharing switch instead of stopping a desktop share.
  const writesBefore = await page.evaluate(() => window.__opens.length);
  await page.click("#desktop-stop");
  await waitFor(page, () => window.__granted === null);
  await waitFor(page, () => document.querySelector("#desktop-browser-attach") !== null);
  assert.equal(await page.locator("#desktop-browser-control .desktop-browser-empty-state").count(), 1);
  assert.equal(await page.evaluate(() => window.__opens.length), writesBefore, "stop must not open pages");

  // Stopping restores the inline share action.
  assert.equal(await page.locator("#desktop-browser-attach").count(), 1);
  assert.equal(await page.locator("#desktop-browser-window").count(), 0);
  assert.equal(await picker.locator("#desktop-browser-frame").count(), 0);
  assert.equal(await picker.locator("#desktop-browser-bookmarks").count(), 0);

  // When host does not support shared windows, attach falls back to exclusive mode cleanly.
  await page.evaluate(() => { window.__supportsWindows = false; });
  await page.click("#desktop-browser-refresh");
  await waitFor(page, () => /全部页面/.test(document.querySelector("#desktop-browser-status")?.textContent || ""));
  await page.click("#desktop-browser-attach");
  await waitFor(page, () => window.__granted !== null);
  assert.equal(await page.evaluate(() => window.__request.shared_window), undefined);
  assert.equal(await page.evaluate(() => window.__request.capabilities.includes("cookies")), true);
  await page.waitForSelector("#desktop-browser-tabs");
  assert.equal(await page.locator("#desktop-browser-bookmarkbar").isVisible(), true);
  await page.click("#desktop-stop");
  await waitFor(page, () => window.__granted === null);
  await page.evaluate(() => { window.__supportsWindows = true; });
  await page.click("#desktop-browser-refresh");
  await waitFor(page, () => /独立窗口/.test(document.querySelector("#desktop-browser-status")?.textContent || ""));

  // Accepted stop survives a mode switch: start a delayed open, click the
  // header stop while it is in flight, then leave browser mode. The pending
  // release timer must not be cleared by dispose.
  await page.evaluate(() => { window.__opens = []; window.__grantDeletes = 0; });
  await page.click("#desktop-browser-attach");
  await waitFor(page, () => window.__granted !== null);
  await page.waitForSelector("#desktop-browser-newtab");
  await page.evaluate(() => { window.__openDelay = 1200; });
  await page.click("#desktop-browser-newtab");
  await waitFor(page, () => window.__opens.length === 1);
  await page.click("#desktop-stop");
  await page.click('[data-desktop-surface="display"]');
  await waitFor(page, () => window.__granted === null, {timeout: 5000});
  assert.ok(await page.evaluate(() => window.__grantDeletes >= 1), "the accepted stop must close sharing after dispose");
  assert.equal(await page.locator("#desktop-browser-control").isVisible(), false);
  await page.evaluate(() => window.unmountPanel());
  assert.deepEqual(errors, []);
  console.log("inline profile switching and header release verified");
} finally {
  await browser?.close();
  server.close();
}
