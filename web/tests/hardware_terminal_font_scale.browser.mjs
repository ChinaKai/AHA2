// task-1085 review M2: Settings -> Font size must not reach the hardware
// terminal's fixed character grid. On a touch screen the panel draws a
// 13px/15px mirror of the xterm rows; when the build rewrite scaled that font to
// 16.9px while the rows stayed 15px high, real console output was cut off.
//
// task-1086: the font size is saved on the server, injected onto <html> and
// applied on desktop only. Two runs with 200% saved: a 390px touch phone (the
// setting must not apply at all) and a 1440x900 touch screen (desktop width; it applies,
// the panel still uses the touch terminal, and the grid keeps its size).
//
// Real Chromium, the built bundle with the real vendored xterm and ui-scale.js
// in the head. Console
// bytes arrive through the hardware stream the panel replays on mount, exactly as
// in hardware_copy.browser.mjs. Every output row that holds text is checked: the
// glyphs fit inside the row vertically and the row does not overflow its width.
// The surrounding chrome still follows the font size.
import assert from "node:assert/strict";
import {createServer} from "node:http";
import {readFile, mkdir} from "node:fs/promises";
import {resolve} from "node:path";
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
const output = resolve(tools, "screenshots");
await mkdir(output, {recursive: true});
const csp = (await readFile(resolve(root, "internal/httpapi/server.go"), "utf8")).match(/Set\("Content-Security-Policy", "([^"]+)"\)/)[1];

const TASK = {id: "t-hw", code: "task-900", title: "Hardware console", status: "active", project_id: "project-1", workspace_id: "workspace-1"};
const HARDWARE = [{
  id: "hw-1", task_id: "t-hw", position: 1, description: "Debug board", mode: "serial",
  serial: {device: "/dev/ttyUSB0", baudrate: 115200},
  network: {host: "", port: 0, protocol: "tcp", ssh_auth: "auto"},
  username: "", password_configured: false, access: "read_write",
  created_at: "2026-09-23T00:00:00Z", updated_at: "2026-09-23T00:00:00Z",
}];

// Tall capitals, descenders and a line longer than any phone-width terminal, so
// xterm wraps it into full rows that use every column.
const LONG = Array.from({length: 12}, (_, index) => `${index}`.padStart(2, "0") + ":DEADBEEF").join(" ");
const CONSOLE_TEXT = `AT+GMR\r\nBOOT gpio=jq yg\r\nTEMP 42C | HUMIDITY 58%\r\n${LONG}\r\nOK\r\n`;
const STATUS = {connected: true, read_only: false, status: "connected", endpoint: "/dev/ttyUSB0", error: ""};

const html = `<!doctype html><html data-font-scale-preference="200"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<script src="/assets/assistant/ui-scale.js"></script><link rel="stylesheet" href="/styles.css"></head>
<body><div id="app"></div><script src="/fixture.js"></script><script type="module" src="/app.js"></script></body></html>`;

const bootstrap = `
const json = (value, status = 200) => new Response(JSON.stringify(value), {status, headers: {"Content-Type": "application/json"}});
const TASK = ${JSON.stringify(TASK)};
const HARDWARE = ${JSON.stringify(HARDWARE)};
const STATUS = ${JSON.stringify(STATUS)};
const CONSOLE_TEXT = ${JSON.stringify(CONSOLE_TEXT)};
const detail = () => ({
  task: TASK, turns: [],
  agents: [{agent_id: "main", status: "idle", title: "Main", runtime_config_valid: true, unread_count: 0}],
  latest_round: null, hardware: HARDWARE, memory: {}, skills: [], knowledge: {},
});
window.fetch = async (input, init) => {
  const url = typeof input === "string" ? input : input.url;
  const path = new URL(url, location.href).pathname;
  const method = (init?.method || "GET").toUpperCase();
  if (path === "/api/v1/tasks/t-hw" && method === "GET") return json(detail());
  if (path === "/api/v1/tasks/t-hw/hardware/serial-ports") return json({ports: []});
  if (path.endsWith("/terminal")) {
    const after = Number(new URL(url, location.href).searchParams.get("after") || 0);
    return json({
      status: STATUS,
      stream: {items: after < 1 ? [{sequence: 1, direction: "rx", data: CONSOLE_TEXT}] : [], latest_sequence: 1},
    });
  }
  if (path === "/api/v1/system") return json({ok: true, web_version: "v0.0.0.test"});
  return json({ok: true});
};
window.WebSocket = class {
  constructor() { this.readyState = 0; }
  addEventListener() {} removeEventListener() {} send() {} close() {}
};
`;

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
    } else {
      if (!/^\/(?:vendor\/|assets\/assistant\/)?[a-z0-9_-]+\.(?:js|css)$/.test(name)) { response.writeHead(404).end(); return; }
      const file = name.startsWith("/vendor/")
        ? resolve(root, "web", name.slice(1))
        : resolve(root, "web/build", name.slice(1));
      response.setHeader("Content-Type", name.endsWith(".css") ? "text/css" : "text/javascript");
      response.end(await readFile(file));
    }
  } catch { response.writeHead(404).end(); }
});
await new Promise(resolve => server.listen(0, "127.0.0.1", resolve));
const url = `http://127.0.0.1:${server.address().port}`;

let browser;
try {
  browser = await chromium.launch({...launchOptions, headless: true});
  for (const run of [
    {name: "390px touch phone", width: 390, height: 844, isMobile: true, scale: 1},
    {name: "1440px touch screen", width: 1440, height: 900, isMobile: false, scale: 2},
  ]) {
  const context = await browser.newContext({viewport: {width: run.width, height: run.height}, isMobile: run.isMobile, hasTouch: true, deviceScaleFactor: 2});
  const page = await context.newPage();
  const errors = [];
  page.on("pageerror", error => errors.push(error.message));
  await page.goto(url, {waitUntil: "networkidle"});

  await page.evaluate(async () => {
    if (!window.Terminal) {
      await new Promise((resolve, reject) => {
        const script = document.createElement("script");
        script.src = "/vendor/xterm.js";
        script.onload = resolve;
        script.onerror = () => reject(new Error("xterm failed to load"));
        document.head.appendChild(script);
      });
    }
    const mod = await import("/hardware_panel.js");
    const detail = await (await fetch("/api/v1/tasks/t-hw")).json();
    document.querySelector("#app").innerHTML = mod.renderHardwarePanel(detail);
    mod.bindHardwarePanel(detail, () => {});
  });
  await page.waitForFunction(() => {
    const view = document.querySelector(".hardware-mobile-terminal-view");
    return Boolean(view && view.textContent.includes("AT+GMR") && view.textContent.includes("OK"));
  }, null, {timeout: 15000});
  // xterm opens at 80 columns and fit() shrinks it to the panel on the next
  // frame. Wait for that, judged by xterm's own grid (its font option, not the
  // stylesheet), so a CSS font that is too big still fails below.
  await page.waitForFunction(() => {
    const screen = document.querySelector(".hardware-xterm .xterm-screen");
    const panel = document.querySelector(".hardware-xterm");
    return Boolean(screen && panel && screen.getBoundingClientRect().width <= panel.getBoundingClientRect().width);
  }, null, {timeout: 15000});
  await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))));
  assert.deepEqual(errors, [], "the hardware panel threw while rendering");

  const result = await page.evaluate(() => {
    const canvas = document.createElement("canvas").getContext("2d");
    // Ink box of the row text in the row's own font, placed the way CSS places
    // a single line: centred in the line box by half-leading around the
    // font's ascent/descent.
    const inspect = row => {
      const style = getComputedStyle(row);
      const text = row.textContent.replace(/\s+$/, "");
      canvas.font = `${style.fontStyle} ${style.fontWeight} ${style.fontSize} ${style.fontFamily}`;
      const metrics = canvas.measureText(text);
      const lineHeight = parseFloat(style.lineHeight);
      const halfLeading = (lineHeight - (metrics.fontBoundingBoxAscent + metrics.fontBoundingBoxDescent))/2;
      const baseline = halfLeading + metrics.fontBoundingBoxAscent;
      return {
        text,
        fontSize: parseFloat(style.fontSize),
        lineHeight,
        height: row.clientHeight,
        inkTop: baseline - metrics.actualBoundingBoxAscent,
        inkBottom: baseline + metrics.actualBoundingBoxDescent,
        textWidth: metrics.width,
        width: row.clientWidth,
        scrollWidth: row.scrollWidth,
      };
    };
    const rows = selector => Array.from(document.querySelectorAll(selector)).filter(row => row.textContent.trim()).map(inspect);
    const view = document.querySelector(".hardware-mobile-terminal-view");
    const viewStyle = getComputedStyle(view);
    const keys = document.querySelector(".hardware-terminal-keys button");
    return {
      scale: getComputedStyle(document.documentElement).getPropertyValue("--font-scale").trim(),
      touch: document.querySelector(".hardware-xterm").classList.contains("mobile-terminal-compat"),
      viewDisplay: viewStyle.display,
      viewFont: parseFloat(viewStyle.fontSize),
      viewOverflowsX: view.scrollWidth > view.clientWidth + 1,
      mirror: rows(".hardware-mobile-terminal-view > div"),
      xterm: rows(".hardware-xterm .xterm-rows > div"),
      keysFont: keys ? parseFloat(getComputedStyle(keys).fontSize) : 0,
    };
  });

  assert.equal(result.scale, String(run.scale), `${run.name}: wrong font scale`);
  assert.equal(result.touch, true, "the panel did not switch to the touch terminal");
  // The mirror is the mobile layout's; a desktop-width touch screen shows xterm itself.
  assert.equal(result.viewDisplay, run.isMobile ? "block" : "none", `${run.name}: touch terminal mirror display`);
  if (run.isMobile) assert.equal(result.viewFont, 13, "the terminal mirror font followed the font size setting");
  assert.equal(result.viewOverflowsX, false, "terminal rows are wider than the touch terminal");
  // The terminal grid is fixed; the chrome around it follows the font size.
  // (Soft keys, like the mirror, only show in the mobile layout.)
  if (run.isMobile) assert.ok(Math.abs(result.keysFont - 10 * run.scale) < 0.05, `${run.name}: terminal shortcut keys did not follow the font size: ${result.keysFont}`);
  for (const [name, rows] of run.isMobile ? [["mirror", result.mirror], ["xterm", result.xterm]] : [["xterm", result.xterm]]) {
    assert.ok(rows.length >= 5, `${name}: expected the replayed console rows, got ${JSON.stringify(rows.map(row => row.text))}`);
    assert.ok(rows.some(row => row.text.includes("DEADBEEF")) && rows.some(row => row.text.startsWith("OK")), `${name}: console output missing`);
    for (const row of rows) {
      const label = `${run.name} ${name} row ${JSON.stringify(row.text)} (${row.fontSize}px in ${row.height}px)`;
      assert.equal(row.fontSize, 13, `${label}: font size changed`);
      assert.ok(row.inkTop >= -0.5 && row.inkBottom <= row.height + 0.5, `${label}: glyphs clipped vertically (ink ${row.inkTop.toFixed(1)}..${row.inkBottom.toFixed(1)})`);
      assert.ok(row.scrollWidth <= row.width + 1 && row.textWidth <= row.width + 1, `${label}: text ${row.textWidth.toFixed(1)}px overflows ${row.width}px`);
    }
  }

  await page.screenshot({path: resolve(output, `hardware-terminal-font-scale-${run.width}.png`)});
  console.log(`hardware terminal on a ${run.name}, 200% saved, --font-scale ${result.scale}:`, result.mirror.length, "mirror rows,", result.xterm.length, "xterm rows,", `${result.xterm[0].fontSize}px/${result.xterm[0].lineHeight}px`);
  await context.close();
  }
} finally {
  if (browser) await browser.close();
  server.close();
}
