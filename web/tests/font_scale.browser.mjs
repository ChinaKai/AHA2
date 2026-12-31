// task-1083 / task-1086: Settings -> Font size and Interface scale. Real
// Chromium, the built index.html (so ui-scale.js runs in the head before the
// stylesheet paints) and a small server that behaves like the Go one: it keeps
// general settings, merges partial PUTs, rejects unknown values with 400 and
// writes the saved sizes onto <html> (internal/httpapi/web.go localizeIndex).
//   - desktop: choosing a size PUTs only that key, applies at once and grows
//     text by exactly that factor (sidebar and padding stay);
//   - a fresh browser profile (new context, nothing stored) gets the saved
//     sizes from the HTML, already on the boot card before the app loads;
//   - a failed save rolls the select and the page back and says so;
//   - a late response to an older choice never undoes a newer one, even after
//     a re-render replaced the select (task-1087 review M1);
//   - each size has one save in flight at a time, so two quick choices that
//     both succeed end with the newer one on the server, and a size reply
//     never brings back an older language (task-1087 R3 M and S);
//   - stale per-browser values from the old local storage scheme are ignored;
//   - mobile (390px touch) hides both controls and stays at 1x / 100% even with
//     200% saved; resizing across the 760px breakpoint switches both ways;
//   - a touch-screen laptop (fine pointer that hovers) is still a desktop at
//     1280x720, while a touch-only device of the same size is mobile;
//   - English copy is complete.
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

const UI = ["auto", "100", "125", "150", "175", "200"];
const FONT = ["100", "110", "120", "130", "150", "175", "200"];
const general = {language: "zh-CN", ui_scale: "auto", font_scale: "100"};
const writes = [];
let failNextWrite = false;
// Holds the next settings PUT until the test releases it with a status.
// "reply" saves it at once and only holds the answer (as it was then).
let holdNextWrite = false;
const heldWrites = [];
const releaseHeld = status => {
  const {patch, response, reply} = heldWrites.shift();
  if (reply) return response.end(reply);
  if (status !== 200) return response.writeHead(status).end(JSON.stringify({error: "update_general_settings_failed"}));
  Object.assign(general, patch);
  response.end(JSON.stringify({ok: true, general}));
};

// Runs before every page script: everything but the settings API is stubbed in
// the page; the settings API goes to the server above.
const fixture = () => {
  const json = value => new Response(JSON.stringify(value), {status: 200, headers: {"Content-Type": "application/json"}});
  const language = new URLSearchParams(location.search).get("language");
  const realFetch = window.fetch.bind(window);
  window.fetch = async (input, init = {}) => {
    const url = new URL(typeof input === "string" ? input : input.url, location.origin);
    const path = url.pathname;
    if (path === "/api/v1/settings/general") {
      const response = await realFetch(url, init);
      if (!language || !response.ok) return response;
      const body = await response.json();
      return json({...body, general: {...body.general, language}});
    }
    if (path === "/api/v1/auth/status") return json({authenticated: true, csrf_token: "csrf", owner: {id: "owner-1", username: "owner"}});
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
assert.ok(index.includes('<html lang="zh-CN">'), "the server injection anchor is missing from index.html");
const mime = {".js": "text/javascript", ".css": "text/css", ".svg": "image/svg+xml", ".png": "image/png"};
let holdApp = false;
const held = [];
const server = createServer(async (request, response) => {
  const name = new URL(request.url, "http://localhost").pathname;
  response.setHeader("Content-Security-Policy", csp);
  if (name === "/api/v1/settings/general") {
    response.setHeader("Content-Type", "application/json");
    if (request.method === "PUT") {
      let body = "";
      for await (const chunk of request) body += chunk;
      const patch = JSON.parse(body);
      writes.push(patch);
      if (holdNextWrite) {
        const reply = holdNextWrite === "reply" && JSON.stringify({ok: true, general: Object.assign(general, patch)});
        holdNextWrite = false;
        return heldWrites.push({patch, response, reply});
      }
      if (failNextWrite) {
        failNextWrite = false;
        return response.writeHead(500).end(JSON.stringify({error: "update_general_settings_failed"}));
      }
      if ("ui_scale" in patch && !UI.includes(patch.ui_scale)) return response.writeHead(400).end(JSON.stringify({error: "invalid_ui_scale"}));
      if ("font_scale" in patch && !FONT.includes(patch.font_scale)) return response.writeHead(400).end(JSON.stringify({error: "invalid_font_scale"}));
      Object.assign(general, patch);
    }
    return response.end(JSON.stringify({ok: true, general}));
  }
  if (name === "/" || name === "/index.html") {
    response.setHeader("Content-Type", "text/html");
    return response.end(index.replace('<html lang="zh-CN">',
      `<html lang="zh-CN" data-ui-scale-preference="${general.ui_scale}" data-font-scale-preference="${general.font_scale}">`));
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
  const newPage = async (options = {}) => {
    const context = await browser.newContext({viewport: {width: 1440, height: 900}, reducedMotion: "reduce", ...options});
    await context.addInitScript(fixture);
    const page = await context.newPage();
    const errors = [];
    page.on("pageerror", error => errors.push(error.message));
    return {context, page, errors};
  };
  const open = async (page, query = "") => {
    await page.goto(`${url}/${query}`);
    await page.locator("#language-setting").waitFor({timeout: 20000});
  };
  // Text in a rule with a literal px size, text sized by a token, the
  // sidebar and the padding of the settings card.
  const measure = page => page.evaluate(() => {
    const px = (selector, property) => parseFloat(getComputedStyle(document.querySelector(selector))[property]);
    const root = document.documentElement;
    return {
      heading: px(".page-head h1", "fontSize"),
      headingLine: px(".page-head h1", "lineHeight"),
      label: px(".language-settings-control > span", "fontSize"),
      token: px(".language-settings-panel .panel-head strong", "fontSize"),
      sidebar: document.querySelector(".sidebar").getBoundingClientRect().width,
      padding: px(".language-settings-body", "paddingTop"),
      scale: root.style.getPropertyValue("--font-scale"),
      zoom: root.style.zoom,
      uiScale: root.style.getPropertyValue("--ui-scale"),
      mobile: root.hasAttribute("data-mobile-scale"),
      stored: Object.keys(localStorage).filter(key => /scale/.test(key)),
      overflow: document.scrollingElement.scrollWidth - innerWidth,
    };
  });
  const visible = (page, selector) => page.locator(selector).isVisible();
  // Runs a select change and waits for the settings PUT it sends to finish.
  const saved = (page, action) => Promise.all([
    page.waitForResponse(response => response.url().endsWith("/api/v1/settings/general") && response.request().method() === "PUT"),
    action(),
  ]);
  // Waits for the PUT that sends exactly this patch.
  const sent = (page, patch, status = 200) => page.waitForResponse(response => response.request().method() === "PUT" &&
    response.request().postData() === JSON.stringify(patch) && response.status() === status);
  const frames = page => page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))));
  // The resize listener runs after the viewport change lands.
  const resizeTo = async (page, width, height, mobile) => {
    await page.setViewportSize({width, height});
    await page.waitForFunction(expected => document.documentElement.hasAttribute("data-mobile-scale") === expected, mobile);
  };

  // --- Desktop: save, apply, persist ----------------------------------------
  const desktop = await newPage();
  const {page} = desktop;
  const select = page.locator("#font-scale-setting");
  const uiSelect = page.locator("#ui-scale-setting");
  await open(page);
  assert.equal(await select.inputValue(), "100");
  assert.deepEqual(await select.locator("option").allInnerTexts(), ["标准 100%", "偏大 110%", "大 120%", "特大 130%", "超大 150%", "巨大 175%", "最大 200%"]);
  assert.equal(await page.locator(".language-settings-control:has(#font-scale-setting) > span").innerText(), "字体大小");
  assert.match(await page.locator(".language-settings-field:has(#font-scale-setting) .field-help").innerText(), /保存到服务端，仅桌面端生效/);
  assert.match(await page.locator(".language-settings-field:has(#ui-scale-setting) .field-help").innerText(), /保存到服务端，仅桌面端生效/);
  assert.equal(await uiSelect.inputValue(), "auto", "the interface scale stays a separate control");
  const base = await measure(page);
  assert.equal(base.scale, "1");
  assert.equal(base.mobile, false);
  assert.equal(base.heading, 24);

  for (const [value, factor] of [["110", 1.1], ["130", 1.3], ["150", 1.5], ["175", 1.75], ["200", 2]]) {
    await saved(page, () => select.selectOption(value));
    const after = await measure(page);
    assert.equal(after.scale, String(factor));
    close(after.heading, base.heading * factor, `heading at ${value}`);
    close(after.headingLine, base.headingLine * factor, `heading line-height at ${value}`);
    close(after.label, base.label * factor, `label at ${value}`);
    close(after.token, base.token * factor, `token text at ${value}`);
    assert.equal(after.sidebar, base.sidebar, `sidebar width at ${value}`);
    assert.equal(after.padding, base.padding, `card padding at ${value}`);
    assert.ok(after.overflow <= 0, `no horizontal overflow at ${value}`);
    assert.deepEqual(writes.at(-1), {font_scale: value}, "only the font size is sent");
    assert.equal(general.font_scale, value);
    assert.deepEqual(after.stored, [], "nothing is kept in local storage");
  }
  await saved(page, () => uiSelect.selectOption("125"));
  assert.deepEqual(writes.at(-1), {ui_scale: "125"});
  const zoomed = await measure(page);
  assert.equal(zoomed.zoom, "1.25");
  assert.equal(zoomed.scale, "2", "changing the zoom keeps the font size");
  assert.equal(general.language, "zh-CN", "size changes never touch the language");

  // Language changes keep both sizes on the server.
  await saved(page, () => page.locator("#language-setting").selectOption("zh-CN"));
  assert.deepEqual(writes.at(-1), {language: "zh-CN"});
  assert.equal(general.ui_scale, "125");
  assert.equal(general.font_scale, "200");

  // A failed save puts the previous value back on the select and the page.
  failNextWrite = true;
  await select.selectOption("110");
  await page.locator(".banner-stack, .banner").filter({hasText: "显示设置保存失败"}).first().waitFor({timeout: 10000});
  assert.equal(await select.inputValue(), "200");
  assert.equal((await measure(page)).scale, "2");
  assert.equal(general.font_scale, "200");

  // Review M1, in the reported order: 150% is chosen and its save hangs; a
  // language change re-renders the page (a new select); 175% is chosen; then
  // the old 150% save fails. 175% is sent only after that (one save per field
  // in flight). Page, select and server end at 175%, with no error shown for
  // the stale request.
  // The banner, not the live region (which keeps its last announcement).
  const saveError = page.locator(".banner").filter({hasText: /显示设置保存失败|Could not save the display setting/});
  await saveError.first().waitFor({state: "detached", timeout: 10000});
  const fontState = () => page.evaluate(() => [document.documentElement.style.getPropertyValue("--font-scale"),
    document.documentElement.dataset.fontScalePreference, document.querySelector("#font-scale-setting").value]);
  const fontSize = value => page.waitForFunction(value => document.documentElement.style.getPropertyValue("--font-scale") === value, value);
  holdNextWrite = true;
  await select.selectOption("150");
  await fontSize("1.5");
  while (heldWrites.length === 0) await page.waitForTimeout(20);
  const oldSelect = await select.elementHandle();
  await saved(page, () => page.locator("#language-setting").selectOption("en-US"));
  await page.waitForFunction(element => !element.isConnected, oldSelect);
  let count = writes.length;
  let next = sent(page, {font_scale: "175"});
  await select.selectOption("175");
  await fontSize("1.75");
  await page.waitForTimeout(200);
  assert.equal(writes.length, count, "a second font size save waits for the one in flight");
  releaseHeld(500);
  await next;
  assert.deepEqual(writes.slice(count), [{font_scale: "175"}]);
  await frames(page);
  await page.waitForTimeout(300);
  assert.deepEqual(await fontState(), ["1.75", "175", "175"], "a stale failed save rolled back a newer font size");
  assert.equal(general.font_scale, "175");
  assert.equal(await saveError.count(), 0, "a stale failure must not report an error");

  // The converse: an older save succeeds, then the newest choice fails; the
  // page shows what the server holds now.
  holdNextWrite = true;
  await select.selectOption("130");
  while (heldWrites.length === 0) await page.waitForTimeout(20);
  failNextWrite = true;
  next = sent(page, {font_scale: "110"}, 500);
  await select.selectOption("110");
  await fontSize("1.1");
  releaseHeld(200);
  await next;
  await saveError.first().waitFor({timeout: 10000});
  await fontSize("1.3");
  assert.deepEqual(await fontState(), ["1.3", "130", "130"], "the failed newest choice goes back to the confirmed size");
  assert.equal(general.font_scale, "130");
  await saved(page, () => page.locator("#language-setting").selectOption("zh-CN"));
  await saved(page, () => select.selectOption("200"));
  assert.equal(general.font_scale, "200");

  // Review R3 M: two quick choices that both succeed, the first one slow. The
  // second goes out only after the first settles, so the server keeps the
  // newer one and a reload shows it. The same for the interface scale.
  for (const [control, field, first, second] of [[select, "font_scale", "175", "200"], [uiSelect, "ui_scale", "150", "125"]]) {
    holdNextWrite = true;
    await control.selectOption(first);
    while (heldWrites.length === 0) await page.waitForTimeout(20);
    count = writes.length;
    next = sent(page, {[field]: second});
    await control.selectOption(second);
    await page.waitForTimeout(200);
    assert.equal(writes.length, count, `a second ${field} save waits for the one in flight`);
    releaseHeld(200);
    await next;
    assert.deepEqual(writes.slice(count - 1), [{[field]: first}, {[field]: second}]);
    assert.equal(general[field], second, `the server keeps the newer ${field}`);
  }
  await open(page);
  assert.deepEqual([await select.inputValue(), await uiSelect.inputValue()], ["200", "125"], "a reload keeps the newer sizes");
  assert.deepEqual([(await measure(page)).scale, (await measure(page)).zoom], ["2", "1.25"]);

  // Review R3 S: a size reply only updates that size. This font save is stored
  // at once but answered late, after a language change, so its reply still
  // says zh-CN; the settings page must keep showing en-US when it comes back.
  holdNextWrite = "reply";
  await select.selectOption("175");
  while (heldWrites.length === 0) await page.waitForTimeout(20);
  await saved(page, () => page.locator("#language-setting").selectOption("en-US"));
  next = sent(page, {font_scale: "175"});
  releaseHeld(200);
  assert.equal(JSON.parse(await (await next).text()).general.language, "zh-CN", "the held reply is the old snapshot");
  await page.locator('button[data-view="other"]').click();
  await page.locator('.settings-nav button[data-view="advanced"]').click();
  await page.locator("#language-setting").waitFor();
  assert.equal(await page.locator("#language-setting").inputValue(), "en-US", "a late size reply brought the old language back");
  assert.equal(await select.inputValue(), "175");
  await saved(page, () => page.locator("#language-setting").selectOption("zh-CN"));
  await saved(page, () => select.selectOption("200"));
  assert.deepEqual(general, {language: "zh-CN", ui_scale: "125", font_scale: "200"});

  // --- A new browser profile: sizes come from the server, before the app ----
  const fresh = await newPage();
  holdApp = true;
  await fresh.page.goto(url, {waitUntil: "commit"});
  await fresh.page.waitForFunction(() => document.querySelector('link[rel="stylesheet"]')?.sheet?.cssRules.length > 0 && document.querySelector(".boot-loading strong"));
  const boot = await fresh.page.evaluate(() => [document.documentElement.style.zoom, document.documentElement.style.getPropertyValue("--font-scale"),
    parseFloat(getComputedStyle(document.querySelector(".boot-loading strong")).fontSize)]);
  holdApp = false;
  for (const response of held.splice(0)) response.writeHead(503).end();
  assert.deepEqual(boot.slice(0, 2), ["1.25", "2"], "the boot card is already at the saved sizes");
  await fresh.context.close();
  const plain = await newPage();
  await plain.page.route(/\/app\.js/, route => route.abort());
  general.font_scale = "100";
  await plain.page.goto(url, {waitUntil: "commit"});
  await plain.page.waitForFunction(() => document.querySelector('link[rel="stylesheet"]')?.sheet?.cssRules.length > 0 && document.querySelector(".boot-loading strong"));
  close(boot[2], 2 * parseFloat(await plain.page.locator(".boot-loading strong").evaluate(el => getComputedStyle(el).fontSize)), "boot card text at 200%");
  await plain.context.close();
  general.font_scale = "200";

  // Old per-browser values are not a source any more.
  await page.evaluate(() => {
    localStorage.setItem("aha2.font-scale", "110");
    localStorage.setItem("aha2.ui-scale", "200");
  });
  await open(page);
  assert.equal(await select.inputValue(), "200");
  assert.equal(await uiSelect.inputValue(), "125");
  assert.equal((await measure(page)).zoom, "1.25");

  // --- Resize across the mobile breakpoint ----------------------------------
  // The breakpoint is the window: 1440 at 125% is a 1152px layout, still a
  // desktop. 760px wide is mobile; 761px is desktop again.
  await resizeTo(page, 760, 900, true);
  let state = await measure(page);
  assert.deepEqual([state.mobile, state.zoom, state.uiScale, state.scale], [true, "1", "1", "1"], "mobile ignores the saved sizes");
  assert.equal(await visible(page, "#font-scale-setting"), false);
  assert.equal(await visible(page, "#ui-scale-setting"), false);
  assert.equal(await visible(page, "#language-setting"), true, "the language stays available on mobile");
  await resizeTo(page, 761, 900, false);
  state = await measure(page);
  assert.deepEqual([state.mobile, state.zoom, state.scale], [false, "1.25", "2"]);
  assert.equal(await visible(page, "#font-scale-setting"), true);
  await resizeTo(page, 1440, 900, false);
  assert.deepEqual(desktop.errors, [], `page errors: ${desktop.errors.join(" | ")}`);

  // English copy.
  await open(page, "?language=en-US");
  assert.deepEqual(await select.locator("option").allInnerTexts(),
    ["Standard 100%", "Large 110%", "Larger 120%", "Very large 130%", "Extra large 150%", "Huge 175%", "Maximum 200%"]);
  assert.equal(await page.locator(".language-settings-control:has(#font-scale-setting) > span").innerText(), "Font size");
  assert.match(await page.locator(".language-settings-field:has(#font-scale-setting) .field-help").innerText(), /^Enlarges text only.*Saved on the server; desktop only\.$/);
  await desktop.context.close();

  // --- Phone: 390px touch with 200% saved -----------------------------------
  general.ui_scale = "200";
  const phone = await newPage({viewport: {width: 390, height: 844}, isMobile: true, hasTouch: true, deviceScaleFactor: 2});
  await open(phone.page);
  state = await measure(phone.page);
  assert.deepEqual([state.mobile, state.zoom, state.uiScale, state.scale], [true, "1", "1", "1"]);
  // Same text size as a phone with nothing saved.
  Object.assign(general, {ui_scale: "auto", font_scale: "100"});
  await open(phone.page);
  close(state.heading, (await measure(phone.page)).heading, "phone heading stays at 100%");
  Object.assign(general, {ui_scale: "200", font_scale: "200"});
  await open(phone.page);
  assert.equal(await phone.page.locator(".language-settings-field.desktop-scale").count(), 2);
  assert.equal(await visible(phone.page, "#font-scale-setting"), false);
  assert.equal(await visible(phone.page, "#ui-scale-setting"), false);
  assert.equal(await visible(phone.page, "#language-setting"), true);
  // Held sideways the touch-only phone is still mobile, past 760px.
  await phone.page.setViewportSize({width: 844, height: 390});
  await phone.page.waitForFunction(() => innerWidth === 844);
  await phone.page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))));
  state = await measure(phone.page);
  assert.deepEqual([state.mobile, state.zoom, state.scale], [true, "1", "1"]);
  assert.deepEqual(phone.errors, [], `phone page errors: ${phone.errors.join(" | ")}`);
  await phone.context.close();

  // --- 1280x720: touch-screen laptop vs touch-only device ------------------
  // The short side is under 760px, so ui-scale.js decides by the pointer.
  // Chromium's hasTouch also switches the media queries to a coarse pointer
  // that cannot hover (a touch-only device). A touch laptop keeps its mouse or
  // touchpad, so it is emulated with the normal pointer plus touch points.
  general.ui_scale = "125";
  const laptop = await newPage({viewport: {width: 1280, height: 720}});
  await laptop.context.addInitScript(() => Object.defineProperty(Navigator.prototype, "maxTouchPoints", {get: () => 10}));
  await open(laptop.page);
  assert.deepEqual(await laptop.page.evaluate(() => [navigator.maxTouchPoints, matchMedia("(pointer: fine)").matches, matchMedia("(hover: hover)").matches,
    matchMedia("(pointer: coarse) and (hover: none)").matches]), [10, true, true, false], "laptop emulation");
  state = await measure(laptop.page);
  assert.deepEqual([state.mobile, state.zoom, state.scale], [false, "1.25", "2"], "a 1280x720 touch laptop is a desktop");
  assert.equal(await visible(laptop.page, "#font-scale-setting"), true);
  await laptop.context.close();
  const touchOnly = await newPage({viewport: {width: 1280, height: 720}, hasTouch: true});
  await open(touchOnly.page);
  assert.equal(await touchOnly.page.evaluate(() => matchMedia("(pointer: coarse) and (hover: none)").matches), true);
  state = await measure(touchOnly.page);
  assert.deepEqual([state.mobile, state.zoom, state.scale], [true, "1", "1"], "a 1280x720 touch-only device is mobile");
  assert.equal(await visible(touchOnly.page, "#font-scale-setting"), false);
  await touchOnly.context.close();
} finally {
  await browser?.close();
  for (const response of held.splice(0)) response.destroy();
  server.close();
}
console.log("font scale browser checks passed");
