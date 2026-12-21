// Invoked by TestDesktopFeedbackLoopback or TestDesktopFeedbackOwnedWindow.
import assert from "node:assert/strict";
import {readFile} from "node:fs/promises";
import {resolve} from "node:path";
import {pathToFileURL} from "node:url";
import {json} from "node:stream/consumers";

const {origin, id, csrf, cookies, x, y} = await json(process.stdin);
assert.match(origin, /^http:\/\/127\.0\.0\.1:\d+$/);
const build = process.env.AHA_DESKTOP_BUILD || resolve(import.meta.dirname, "../build");
const tools = process.env.AHA2_WEB_VALIDATION_DIR || resolve(import.meta.dirname, "../../.tools/web-validation");
const {chromium} = await import(pathToFileURL(resolve(tools, "node_modules/playwright/index.mjs")));
const browser = await chromium.launch({executablePath: process.env.AHA_BROWSER_EXECUTABLE, headless: true, args: ["--no-proxy-server"]});
try {
  const page = await browser.newPage({viewport: {width: 1440, height: 900}, deviceScaleFactor: 1.5});
  await page.context().addCookies(Object.entries(cookies).map(([name, value]) => ({name, value, url: origin})));
  await page.route("**/*", async route => {
    const url = new URL(route.request().url());
    if (url.origin !== origin) return route.abort();
    if (url.pathname.startsWith("/api/")) return route.continue();
    if (url.pathname === "/") return route.continue();
    if (!/^\/[a-z0-9_]+\.(css|js)$/.test(url.pathname)) return route.abort();
    return route.fulfill({path: resolve(build, url.pathname.slice(1))});
  });
  await page.goto(origin);
  const source = await readFile(resolve(build, "desktop_panel.js"), "utf8");
  const apiPath = source.match(/from "(\.\/api\.js[^"]*)"/)[1];
  await page.evaluate(async ({apiPath, id, csrf, x, y}) => {
    const {api} = await import(apiPath);
    api.setCSRF(csrf);
    const desktop = await import("/desktop_panel.js");
    const {renderTaskToolPanel} = await import("/task_tools.js");
    const detail = {task: {id}};
    document.querySelector("main").innerHTML = renderTaskToolPanel("browser", detail, "main", "", "split", "", false, "", desktop.renderDesktopPanel);
    const stats = window.stats = {bytes: 0, drawn: 0, changes: 0, capture: [], decode: [], inputs: [], starts: [], color: 0, sizes: []};
    window.WebSocket = class extends WebSocket {
      constructor(...args) {
        super(...args);
        this.addEventListener("message", ({data}) => {
          if (!(data instanceof ArrayBuffer)) return;
          stats.bytes += data.byteLength;
          const frame = desktop.parseDesktopFrame(data);
          stats.capture.push(frame.capture_ms);
          stats.sizes.push(frame.observation.preview_width);
        });
      }
    };
    const decode = Image.prototype.decode;
    Image.prototype.decode = async function() {
      const start = performance.now();
      await decode.call(this);
      if (!this.isConnected) stats.decode.push(performance.now() - start);
    };
    const fetch = window.fetch;
    window.fetch = async (...args) => {
      if (!String(args[0]).endsWith("/actions")) return fetch(...args);
      stats.starts.push(performance.now());
      const response = await fetch(...args);
      if (!response.ok) stats.failed = response.status;
      if (window.lag) await new Promise(resolve => setTimeout(resolve, window.lag));
      return response;
    };
    const image = document.querySelector("#desktop-image");
    for (const name of ["pointerup", "wheel"]) image.addEventListener(name, () => stats.inputs.push(performance.now()), true);
    const ctx = document.createElement("canvas").getContext("2d", {willReadFrequently: true});
    let previous = "";
    function paint() {
      requestAnimationFrame(paint);
      if (!image.complete || !image.naturalWidth || !image.src.startsWith("blob:") || previous === image.currentSrc || !image.getClientRects().length) return;
      previous = image.currentSrc;
      ctx.drawImage(image, Math.floor(image.naturalWidth*x), Math.floor(image.naturalHeight*y), 1, 1, 0, 0, 1, 1);
      const [red,,blue] = ctx.getImageData(0, 0, 1, 1).data;
      const color = Math.sign(red - blue);
      stats.drawn++;
      if (Math.abs(red - blue) > 120 && color !== stats.color) {
        stats.changes++;
        stats.color = color;
        stats.changedAt = performance.now();
      }
    }
    requestAnimationFrame(paint);
    desktop.bindDesktopPanel(detail, () => {});
  }, {id, csrf, apiPath, x, y});
  await page.waitForFunction(() => stats.color);
  await page.waitForTimeout(1500);
  const snapshot = () => page.evaluate(() => ({...stats, now: performance.now()}));
  const before = await snapshot();
  await page.waitForTimeout(4000);
  const idle = await snapshot();
  // Sample only the synthetic text band, above the changing marker.
  // Restore logical size for a 1:1 comparison against the known glyphs.
  const textMAE = process.env.AHA_DESKTOP_FEEDBACK === "synthetic" ? await page.evaluate(async () => {
    const image = document.querySelector("#desktop-image");
    await image.decode();
    const canvas = document.createElement("canvas");
    canvas.width = 1920;
    canvas.height = 360;
    const ctx = canvas.getContext("2d");
    ctx.drawImage(image, 0, 0, 1920, 1080);
    const pixels = ctx.getImageData(0, 0, 1920, 360).data;
    const glyphs = [[14,17,17,31,17,17,17], [17,17,17,31,17,17,17], [14,17,19,21,25,17,14], [14,17,1,2,4,8,31]];
    let error = 0;
    for (let y = 0; y < 360; y++) for (let x = 0; x < 1920; x++) {
      const index = 4 * (1920*y+x);
      const ink = x%96 < 56 && y%24 < 14 && (glyphs[Math.floor(x/14)%4][Math.floor(y%24/2)] & (16 >> Math.floor(x%14/2)));
      error += Math.abs(pixels[index] - (ink ? 24 : 255)) + Math.abs(pixels[index+1] - (ink ? 43 : 255))
        + Math.abs(pixels[index+2] - (ink ? 76 : 255));
    }
    return +(error / (1920*360*3)).toFixed(2);
  }) : undefined;
  const bounds = await page.locator("#desktop-image").boundingBox();
  const px = bounds.x + bounds.width*x, py = bounds.y + bounds.height*y;
  const feedback = {click: [], wheel: []}, waits = [];
  for (let i = 0; i < 40; i++) {
    const kind = i%2 ? "wheel" : "click";
    const color = await page.evaluate(() => stats.color);
    if (kind === "click") await page.mouse.click(px, py);
    else await page.mouse.wheel(0, 120);
    await page.waitForFunction(old => stats.color !== old || stats.failed, color, {timeout: 5000});
    const sample = await snapshot();
    assert.ok(!sample.failed);
    assert.equal(sample.starts.length, i + 1);
    feedback[kind].push(sample.changedAt - sample.inputs[i]);
    waits.push(sample.starts[i] - sample.inputs[i]);
    await page.waitForFunction(() => document.querySelector("#desktop-image").getAttribute("aria-disabled") === "false");
  }
  const bursts = [];
  for (const lag of [0, 110]) {
    await page.waitForTimeout(500);
    await page.evaluate(ms => window.lag = ms, lag);
    const start = await snapshot();
    for (let i = 0; i < 50; i++) {
      await page.mouse.wheel(0, 120);
      await page.waitForTimeout(80);
    }
    const end = await snapshot();
    assert.ok(!end.failed);
    bursts.push({lag, start, end});
  }
  const end = bursts.at(-1).end;
  const distribution = values => {
    const sorted = [...values].sort((a,b) => a-b);
    return [values.length, ...[.5,.95].map(q => +sorted[Math.ceil(q*sorted.length)-1].toFixed(1))];
  };
  const rate = (a,b,key) => +((b[key]-a[key])*1000/(b.now-a.now)).toFixed(2);
  console.log({browser: browser.version(), mode: process.env.AHA_DESKTOP_FEEDBACK, idleWidth: idle.sizes.at(-1), textMAE,
    idleBytesSec: rate(before,idle,"bytes"), click: distribution(feedback.click), wheel: distribution(feedback.wheel),
    dispatch: distribution(waits), capture: distribution(end.capture), decode: distribution(end.decode),
    bursts: bursts.map(({lag, start, end}) => [lag, +((end.now-start.now)/1000).toFixed(2), rate(start,end,"bytes"),
      rate(start,end,"drawn"), rate(start,end,"changes"), end.starts.length-start.starts.length])});
} finally {
  await browser.close();
}
