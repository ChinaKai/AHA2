// task-1083: Settings -> Font size. Real Chromium, the built index.html (so
// ui-scale.js runs in the head before the stylesheet paints) and a stubbed API.
//   - the default is 100% and nothing is stored;
//   - choosing a size stores it in this browser only (no settings request),
//     enlarges text by exactly that factor and leaves the sidebar width and
//     panel padding alone;
//   - a reload restores it, and the boot card is already scaled while the app
//     bundle is still on its way (no flash at 100%);
//   - it stacks with the interface scale instead of replacing it;
//   - an unknown stored value falls back to 100%, and English copy is complete.
import assert from "node:assert/strict";
import {createServer} from "node:http";
import {readFile} from "node:fs/promises";
import {resolve, extname} from "node:path";
import {pathToFileURL} from "node:url";

const root = resolve(import.meta.dirname, "../..");
const tools = resolve(root, ".tools/web-validation");
const playwright = process.env.AHA_PLAYWRIGHT_MODULE || resolve(tools, "node_modules/playwright/index.mjs");
const {chromium} = await import(pathToFileURL(playwright));
const executablePath = process.env.AHA_BROWSER_EXECUTABLE;
const launchOptions = executablePath ? {executablePath, args: ["--no-sandbox"]} : await (async () => {
  const {default: binary} = await import(pathToFileURL(resolve(tools, "node_modules/@sparticuz/chromium/build/index.js")));
  return {executablePath: await binary.executablePath(), args: binary.args};
})();
const csp = (await readFile(resolve(root, "internal/httpapi/server.go"), "utf8")).match(/Set\("Content-Security-Policy", "([^"]+)"\)/)[1];

// Runs before every page script. language comes from ?language=.
const fixture = () => {
  const json = (value, status = 200) => new Response(JSON.stringify(value), {status, headers: {"Content-Type": "application/json"}});
  const language = new URLSearchParams(location.search).get("language") || "zh-CN";
  window.__writes = [];
  window.fetch = async (input, init = {}) => {
    const url = new URL(typeof input === "string" ? input : input.url, location.origin);
    const path = url.pathname;
    const method = (init.method || "GET").toUpperCase();
    if (method !== "GET" && path.startsWith("/api/v1/settings")) window.__writes.push(method + " " + path);
    if (path === "/api/v1/auth/status") return json({authenticated: true, csrf_token: "csrf", owner: {id: "owner-1", username: "owner"}});
    if (path === "/api/v1/settings/general") return json({ok: true, general: {language}});
    if (path === "/api/v1/system") return json({system: {web_version: "v0.0.0.test", version: "v0.0.0.test", started_at: new Date().toISOString()}});
    if (path === "/api/v1/assistant") return json({assistant: {character: "gugugaga", name: "AHA", enabled: false}, messages: [], models: [], tools: []});
    if (path === "/api/v1/tasks") return json({tasks: [], has_more: false});
    if (path === "/api/v1/projects") return json({projects: [], has_more: false});
    if (path === "/api/v1/workspaces") return json({workspaces: []});
    return json({});
  };
  window.EventSource = class { close() {} addEventListener() {} };
  sessionStorage.setItem("aha2.navigation", JSON.stringify({view: "advanced"}));
};

const index = await readFile(resolve(root, "web/build/index.html"), "utf8");
const mime = {".js": "text/javascript", ".css": "text/css", ".svg": "image/svg+xml", ".png": "image/png"};
let holdApp = false;
const held = [];
const server = createServer(async (request, response) => {
  const name = new URL(request.url, "http://localhost").pathname;
  response.setHeader("Content-Security-Policy", csp);
  if (name === "/" || name === "/index.html") {
    response.setHeader("Content-Type", "text/html");
    return response.end(index);
  }
  if (name === "/app.js" && holdApp) return held.push(response);
  try {
    const data = await readFile(resolve(root, "web/build", name.slice(1)));
    response.setHeader("Content-Type", mime[extname(name)] || "application/octet-stream");
    response.end(data);
  } catch {
    response.writeHead(404).end();
  }
});
await new Promise(resolve => server.listen(0, "127.0.0.1", resolve));
const url = `http://127.0.0.1:${server.address().port}`;

const close = (actual, expected, message) => assert.ok(Math.abs(actual - expected) < 0.05, `${message}: ${actual} vs ${expected}`);

let browser;
try {
  browser = await chromium.launch({...launchOptions, headless: true});
  const context = await browser.newContext({viewport: {width: 1440, height: 900}, reducedMotion: "reduce"});
  await context.addInitScript(fixture);
  const page = await context.newPage();
  const errors = [];
  page.on("pageerror", error => errors.push(error.message));
  const select = page.locator("#font-scale-setting");
  const open = async (query = "") => {
    await page.goto(`${url}/${query}`);
    await select.waitFor({timeout: 20000});
  };
  // Text in a rule with a literal px size, text sized by a token, the
  // sidebar and the padding of the settings card.
  const measure = () => page.evaluate(() => {
    const px = (selector, property) => parseFloat(getComputedStyle(document.querySelector(selector))[property]);
    return {
      heading: px(".page-head h1", "fontSize"),
      headingLine: px(".page-head h1", "lineHeight"),
      label: px(".language-settings-control > span", "fontSize"),
      token: px(".language-settings-copy strong", "fontSize"),
      sidebar: document.querySelector(".sidebar").getBoundingClientRect().width,
      padding: px(".language-settings-panel", "paddingTop"),
      scale: document.documentElement.style.getPropertyValue("--font-scale"),
      stored: localStorage.getItem("aha2.font-scale"),
      overflow: document.scrollingElement.scrollWidth - innerWidth,
    };
  });

  await open();
  assert.equal(await select.inputValue(), "100");
  assert.deepEqual(await select.locator("option").allInnerTexts(), ["标准 100%", "偏大 110%", "大 120%", "特大 130%"]);
  assert.equal(await page.locator(".language-settings-control:has(#font-scale-setting) > span").innerText(), "字体大小");
  assert.equal(await page.locator("#ui-scale-setting").inputValue(), "auto", "the interface scale stays a separate control");
  const base = await measure();
  assert.equal(base.scale, "1");
  assert.equal(base.stored, null);
  assert.equal(base.heading, 24);

  for (const [value, factor] of [["110", 1.1], ["120", 1.2], ["130", 1.3]]) {
    await select.selectOption(value);
    const after = await measure();
    assert.equal(after.stored, value);
    assert.equal(after.scale, String(factor));
    close(after.heading, base.heading * factor, `heading at ${value}`);
    close(after.headingLine, base.headingLine * factor, `heading line-height at ${value}`);
    close(after.label, base.label * factor, `label at ${value}`);
    close(after.token, base.token * factor, `token text at ${value}`);
    assert.equal(after.sidebar, base.sidebar, `sidebar width at ${value}`);
    assert.equal(after.padding, base.padding, `card padding at ${value}`);
    assert.ok(after.overflow <= 0, `no horizontal overflow at ${value}`);
  }
  assert.deepEqual(await page.evaluate(() => window.__writes), [], "the font size never reaches the server");

  // Reload: restored before the app runs. Hold the app bundle so only the
  // head script and the stylesheet have run, then compare the boot card.
  holdApp = true;
  // The held module script delays load and DOMContentLoaded; wait for the
  // stylesheet instead.
  const boot = async () => {
    await page.goto(url, {waitUntil: "commit"});
    await page.waitForFunction(() => document.querySelector('link[rel="stylesheet"]')?.sheet?.cssRules.length > 0 && document.querySelector(".boot-loading strong"));
  };
  await boot();
  const bootScaled = await page.evaluate(() => [document.documentElement.style.getPropertyValue("--font-scale"),
    parseFloat(getComputedStyle(document.querySelector(".boot-loading strong")).fontSize)]);
  await page.evaluate(() => localStorage.removeItem("aha2.font-scale"));
  await boot();
  const bootBase = parseFloat(await page.locator(".boot-loading strong").evaluate(el => getComputedStyle(el).fontSize));
  assert.equal(bootScaled[0], "1.3");
  close(bootScaled[1], bootBase * 1.3, "boot card before the app bundle");
  holdApp = false;
  for (const response of held.splice(0)) response.writeHead(503).end();
  await page.evaluate(() => localStorage.setItem("aha2.font-scale", "130"));
  await open();
  assert.equal(await select.inputValue(), "130");
  close((await measure()).heading, base.heading * 1.3, "heading after reload");

  // Interface scale on top: zoom grows everything, font size only text.
  await page.locator("#ui-scale-setting").selectOption("125");
  const zoomed = await measure();
  assert.equal(await page.evaluate(() => document.documentElement.style.zoom), "1.25");
  assert.equal(zoomed.scale, "1.3");
  await select.selectOption("100");
  const zoomedBase = await measure();
  close(zoomed.heading / zoomedBase.heading, 1.3, "font size ratio under 125% interface scale");
  assert.equal(zoomed.sidebar, zoomedBase.sidebar, "font size leaves the zoomed sidebar alone");
  assert.equal(await page.evaluate(() => localStorage.getItem("aha2.ui-scale")), "125");
  assert.equal(await page.evaluate(() => localStorage.getItem("aha2.font-scale")), "100");

  // Unknown stored values fall back to 100%.
  await page.evaluate(() => {
    localStorage.setItem("aha2.font-scale", "999");
    localStorage.removeItem("aha2.ui-scale");
  });
  await open();
  assert.equal(await select.inputValue(), "100");
  assert.equal((await measure()).scale, "1");

  // English copy.
  await open("?language=en-US");
  assert.deepEqual(await select.locator("option").allInnerTexts(), ["Standard 100%", "Large 110%", "Larger 120%", "Largest 130%"]);
  assert.equal(await page.locator(".language-settings-control:has(#font-scale-setting) > span").innerText(), "Font size");
  assert.match(await page.locator(".language-settings-field:has(#font-scale-setting) .field-help").innerText(), /^Enlarges text only/);
  assert.deepEqual(errors, [], `page errors: ${errors.join(" | ")}`);
  await context.close();

  // Storage blocked by browser policy: the page still boots at 100% and a
  // choice applies to this tab.
  const blocked = await browser.newContext({viewport: {width: 1280, height: 800}});
  await blocked.addInitScript(() => {
    Object.defineProperty(window, "localStorage", {get() { throw new DOMException("blocked", "SecurityError"); }});
  });
  await blocked.addInitScript(fixture);
  const blockedPage = await blocked.newPage();
  const blockedErrors = [];
  blockedPage.on("pageerror", error => blockedErrors.push(error.message));
  await blockedPage.goto(url);
  await blockedPage.locator("#font-scale-setting").waitFor({timeout: 20000});
  assert.equal(await blockedPage.evaluate(() => document.documentElement.style.getPropertyValue("--font-scale")), "1");
  await blockedPage.locator("#font-scale-setting").selectOption("120");
  assert.equal(await blockedPage.evaluate(() => document.documentElement.style.getPropertyValue("--font-scale")), "1.2");
  assert.deepEqual(blockedErrors, [], `page errors with blocked storage: ${blockedErrors.join(" | ")}`);
  await blocked.close();
} finally {
  await browser?.close();
  for (const response of held.splice(0)) response.destroy();
  server.close();
}
console.log("font scale browser checks passed");
