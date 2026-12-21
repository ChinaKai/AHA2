// Invoked by TestDesktopFeedbackLoopback or TestDesktopFeedbackOwnedWindow.
import assert from "node:assert/strict";
import {readFile} from "node:fs/promises";
import {resolve} from "node:path";
import {pathToFileURL} from "node:url";
import {json} from "node:stream/consumers";

const {origin, id, csrf, cookies, x, y, recoveryKey, retryFocus, upgradeCase, expiryCase, deadlineCase} = await json(process.stdin);
assert.match(origin, /^http:\/\/127\.0\.0\.1:\d+$/);
const fallback = ["http-fallback", "http-boundary", "http-delivery", "http-upgrade", "http-expiry", "http-batch", "http-deadline"].includes(process.env.AHA_DESKTOP_FEEDBACK);
const slowWS = process.env.AHA_DESKTOP_FEEDBACK === "ws-slow";
const build = process.env.AHA_DESKTOP_BUILD || resolve(import.meta.dirname, "../build");
const tools = process.env.AHA2_WEB_VALIDATION_DIR || resolve(import.meta.dirname, "../../.tools/web-validation");
const {chromium} = await import(pathToFileURL(resolve(tools, "node_modules/playwright/index.mjs")));
const browser = await chromium.launch({executablePath: process.env.AHA_BROWSER_EXECUTABLE, headless: true, args: ["--no-proxy-server"]});
// CDP injects trusted contacts into the synthetic page only. Keep finger one
// down while changing the viewport or just the CSS box, then add finger two.
async function touchUpgrade(page, surface, scenario, refuse) {
  const client = await page.context().newCDPSession(page);
  const send = (type, ...touchPoints) => client.send("Input.dispatchTouchEvent", {type, touchPoints});
  const pair = rect => [-24, 24].map((offset, i) => ({
    id: i+1, x: rect.x + rect.width/2 + offset, y: rect.y + rect.height/2,
  }));
  const before = await surface.boundingBox();
  const [first, second] = pair(before);
  const drag = scenario.startsWith("touch-drag");
  const both = scenario.startsWith("touch-both");
  const css = scenario.startsWith("touch-css");
  const changed = both || css || scenario.startsWith("touch-resize");
  await surface.evaluate(el => {
    window.contacts = [];
    window.resizes = 0;
    window.addEventListener("resize", () => window.resizes++);
    for (const type of ["pointerdown", "pointerup"]) el.addEventListener(type, e => {
      if (e.pointerType === "touch" && e.isTrusted) window.contacts.push([type, e.clientX, e.clientY]);
    });
  });
  const center = {...first, x: first.x + 24};
  await send("touchStart", drag ? center : first);
  if (both) await send("touchStart", first, second);
  if (changed) {
    if (css) {
      await surface.evaluate(el => Object.assign(el.style, {
        position: "fixed", left: "168.5px", top: "86px", width: "1104px", height: "621px",
      }));
    } else {
      await page.setViewportSize({width: 1440, height: 760});
      await page.waitForFunction(() => window.resizes && document.querySelector("#desktop-image")
        .getBoundingClientRect().height === 621, null, {timeout: 3000});
    }
  }
  if (!both && !drag) await send("touchStart", first, second);
  if (!scenario.endsWith("after")) await refuse();
  const atRelease = await surface.boundingBox();
  if (drag) await send("touchMove", {...center, x: center.x + before.width/4});
  await send("touchEnd");
  if (changed && scenario.endsWith("after")) await refuse();
  const result = await page.evaluate(() => ({contacts: window.contacts, resizes: window.resizes, writes: stats.starts.length}));
  console.log(JSON.stringify({scenario, before, atRelease, ...result}));
  assert.deepEqual(atRelease, changed ? {x: 168.5, y: 86, width: 1104, height: 621} : before);
  assert.equal(result.resizes > 0, changed && !css);
  if (drag) return 1;
  const downs = result.contacts.filter(([type]) => type === "pointerdown").map(([,x,y]) => [x,y]);
  const ups = result.contacts.filter(([type]) => type === "pointerup").map(([,x,y]) => [x,y]);
  assert.deepEqual(downs, [[first.x, first.y], [second.x, second.y]]);
  assert.deepEqual(ups.sort((a,b) => a[0]-b[0]), downs);
  if (!changed) return 2;
  assert.equal(result.writes, 0, "a stale contact must not start a right click");
  await send("touchStart", ...pair(atRelease));
  await send("touchEnd");
  return 4;
}

function wheelWaits(end, settled) {
  // All events have the same direction. Compare the existing cumulative
  // measure with independent event-to-write associations when instrumented.
  const waits = end.wheelEnds.map((delta, i) =>
    settled.starts[settled.sentEnds.findIndex(sent => sent >= delta)] - end.inputs[i]);
  if (settled.groups) {
    const paired = end.inputs.map((at, i) =>
      settled.starts[settled.groups.findIndex(ids => ids.includes(i + 1))] - at);
    console.log(JSON.stringify({received: end.inputs, timeline: settled.wheelTrace,
      groups: settled.groups, fetchEntry: settled.fetchEntry, fetchMS: settled.starts, paired, waits}));
    assert.deepEqual(paired, waits);
  }
  return waits;
}

const pageErrors = [];
async function measure() {
  const page = await browser.newPage({viewport: {width: 1440, height: 900}, deviceScaleFactor: 1.5});
  await page.context().addCookies(Object.entries(cookies).map(([name, value]) => ({name, value, url: origin})));
  const trace = fallback && process.env.AHA_DESKTOP_TRACE === "1";
  page.on("pageerror", error => pageErrors.push(error.name));
  if (trace) page.on("console", msg => {
    if (msg.text().startsWith("preview-test ")) console.log(msg.text());
  });
  await page.route("**/*", async route => {
    const url = new URL(route.request().url());
    if (url.origin !== origin) return route.abort();
    if (url.pathname.startsWith("/api/")) return route.continue();
    if (url.pathname === "/") return route.continue();
    if (!/^\/[a-z0-9_]+\.(css|js)$/.test(url.pathname)) return route.abort();
    // Only the opt-in synthetic diagnostic decorates the test copy of the module.
    // Never export the binding, frame IDs, image contents or credentials.
    if ((trace || deadlineCase) && url.pathname === "/desktop_panel.js") {
      let js = await readFile(resolve(build, "desktop_panel.js"), "utf8");
      const instrument = (anchor, extra) => {
        assert.equal(js.split(anchor).length, 2, "expected one trace site for " + anchor);
        js = js.replace(anchor, () => anchor + "\n" + extra);
      };
      // Associate event ordinals by payload identity across queue merges.
      // No IDs, input bodies or credentials leave this synthetic page.
      instrument('const paced = binding.feedbackTimer !== undefined && (kind === "scroll" || kind === "move");',
        'if (kind === "scroll") window.noteWheel("input", payload);');
      instrument("const next = binding.inputs.shift();",
        'if (next?.kind === "scroll") window.noteWheel("check", next.payload, next);');
      instrument("let confirmed = false;", 'if (kind === "scroll") window.noteWheel("dispatch", payload);');
      // Both the new-item and merge paths notify the scheduler after updating the queue.
      const notify = "binding.releaseOnInput?.();";
      assert.equal(js.split(notify).length, 3);
      js = js.replaceAll(notify, `if (kind === "scroll") window.noteWheel("queue", payload, binding.inputs.at(-1));
        ${notify}`);
      if (deadlineCase === "before-queue") instrument("const point = imagePoint(binding, event);",
        'window.stallWheel("before-queue");');
      if (deadlineCase === "after-check") instrument("binding.latestActionID = actionID;",
        'window.stallWheel("after-check");');
      // Use only variables in scope at each site. Correlate reads by ordinal,
      // and report receipt comparisons as booleans without exposing IDs.
      instrument("const recovering = continuous && binding.captureBudgetMS > initialCaptureBudgetMS;", `
        console.log("preview-test ack", Date.now(), window.stats.starts.length, inputs.length, remaining,
          !!binding.read, !!early, earlyPending, !!binding.slowPreview, binding.captureBudgetMS);`);
      instrument("timer = window.setTimeout(release, budget);", `
        console.log("preview-test budget", Date.now(), budget, binding.inputs.length ?
          binding.inputs[0].until - Date.now() : pendingInputLifetimeMS, !!early, mode);`);
      instrument("previewStarted = performance.now();", `
        const readNo = window.stats.reads.length + 1;
        console.log("preview-test read", Date.now(), readNo, window.stats.starts.length, !!afterAction);`);
      instrument("signal.throwIfAborted();", `
        console.log("preview-test body", Date.now(), readNo, window.stats.starts.length, valid(),
          !afterAction || afterAction === result.observation.after_action_id,
          !afterAction || afterAction === binding.latestActionID);`);
      instrument("acceptObservation(binding, observation);", `
        console.log("preview-test accepted", Date.now(), readNo);`);
      return route.fulfill({contentType: "text/javascript", body: js + `
      window.readDesktopProbe = event => {
        const b = active;
        if (!b) return {};
        return {session: canAssist(b.state), allowed: inputAllowed(b.state, "scroll"), ready: pointerReady(b),
          point: !!imagePoint(b, event), queued: b.inputs.length, writing: !!b.write,
          mode: b.socketReady ? "ws" : b.socket ? "connecting" : "http"};
      };`});
    }
    return route.fulfill({path: resolve(build, url.pathname.slice(1))});
  });
  await page.goto(origin);
  const source = await readFile(resolve(build, "desktop_panel.js"), "utf8");
  const apiPath = source.match(/from "(\.\/api\.js[^"]*)"/)[1];
  await page.evaluate(async ({apiPath, id, csrf, x, y, fallback, recoveryKey, trace, slowWS, deadlineCase}) => {
    const {api} = await import(apiPath);
    api.setCSRF(csrf);
    const desktop = await import("/desktop_panel.js");
    const {renderTaskToolPanel} = await import("/task_tools.js");
    const detail = {task: {id}};
    document.querySelector("main").innerHTML = renderTaskToolPanel("browser", detail, "main", "", "split", "", false, "", desktop.renderDesktopPanel);
    const stats = window.stats = {bytes: 0, drawn: 0, changes: 0, capture: [], decode: [], inputs: [], starts: [], color: 0};
    window.WebSocket = class extends WebSocket {
      constructor(...args) {
        super(...args);
        if (fallback) this.addEventListener("close", () => { stats.closedSockets++; });
        if (trace) this.addEventListener("close", () => console.log("preview-test close", Date.now()));
        this.addEventListener("message", ({data}) => {
          if (!(data instanceof ArrayBuffer)) return;
          stats.bytes += data.byteLength;
          const frame = desktop.parseDesktopFrame(data);
          stats.capture.push(frame.capture_ms);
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
    if (fallback || slowWS) {
      Object.assign(stats, {closedSockets: 0, reads: [], replies: [], receipts: [], wheelEnds: [], sentEnds: [],
        pageEvents: 0, pageDelta: 0, inputDelta: 0, wheelTotal: 0, inFlight: 0, maxInFlight: 0,
        sequence: -1, visibleChanges: [], parityChanges: []});
      document.addEventListener("wheel", event => {
        stats.pageEvents++;
        stats.pageDelta += event.deltaY;
      }, true);
    }
    if (trace || deadlineCase) {
      const groups = new WeakMap();
      stats.groups = [];
      stats.wheelTrace = [];
      window.noteWheel = (stage, payload, item) => {
        if (stage === "input") groups.set(payload, [stats.inputs.length]);
        const ids = groups.get(item?.payload || payload);
        if (stage === "queue" && payload !== item.payload) ids.push(stats.inputs.length);
        if (stage === "dispatch") window.sendingWheels = ids;
        const at = performance.now();
        const until = item && (item.monotonicUntil ?? at + item.until - Date.now());
        stats.wheelTrace.push({stage, ids: ids.slice(), at, until});
      };
    }
    if (deadlineCase) {
      window.stallWheel = stage => {
        if (stats.inputs.length < 2 || stats.stall || deadlineCase !== stage) return;
        const start = performance.now();
        const end = stage === "before-queue" ? start + 160 : stats.inputs[1] + 460;
        while (performance.now() < end) {}
        stats.stall = {stage, start, end: performance.now()};
      };
      const {setAPIWriteHook} = await import(apiPath);
      setAPIWriteHook((method, path, send) => {
        if (path.endsWith("/actions")) window.stallWheel("before-send");
        return send();
      });
    }
    window.fetch = async (...args) => {
      if (fallback && String(args[0]).includes("/observation?")) {
        const index = stats.reads.push("pending") - 1;
        if (recoveryKey && stats.replies.length === 2) stats.recoveryRead = index;
        const response = await fetch(...args);
        stats.reads[index] = response.status;
        if (trace) console.log("preview-test headers", Date.now(), index+1, response.status);
        if (response.status === 409) {
          if ((await response.clone().json()).error !== "desktop_frame_superseded") stats.failed = response.status;
        } else if (!response.ok) stats.failed = response.status;
        return response;
      }
      if (!String(args[0]).endsWith("/actions")) return fetch(...args);
      if (stats.groups) {
        (stats.fetchEntry ??= []).push(performance.now());
        if ("checkDesktopInput" in args[1]) stats.failed = "unexpected fetch option";
      }
      if (fallback || slowWS) {
        const payload = JSON.parse(args[1].body);
        stats.receipts.push(payload.observation_id);
        stats.wheelTotal += payload.delta_y || 0;
        stats.sentEnds.push(stats.wheelTotal);
        stats.maxInFlight = Math.max(stats.maxInFlight, ++stats.inFlight);
      }
      if (trace) console.log("preview-test dispatch",Date.now(),stats.starts.length+1);
      if (stats.groups) stats.groups.push(window.sendingWheels || []);
      stats.starts.push(performance.now());
      const response = await fetch(...args);
      if (!response.ok) stats.failed = response.status;
      if (window.holdReply) {
        stats.heldStatus = response.status;
        await window.holdReply;
      }
      if (window.lag) await new Promise(resolve => setTimeout(resolve, window.lag));
      if (fallback || slowWS) {
        stats.inFlight--;
        stats.replies.push({status: response.status, at: performance.now()});
      }
      return response;
    };
    const image = document.querySelector("#desktop-image");
    if (trace) {
      image.addEventListener("load", () => console.log("preview-test load", Date.now()));
      for (const type of ["focus","blur"]) image.addEventListener(type, () => console.log("preview-test",type,Date.now()));
      document.addEventListener("wheel", event => {
        const b = image.getBoundingClientRect();
        const record = {t:Date.now(), hit:event.target===image, focused:document.activeElement===image,
          xy:[event.clientX,event.clientY], rect:[b.x,b.y,b.width,b.height].map(Math.round),
          ...window.readDesktopProbe(event)};
        window.addEventListener("wheel", e => console.log("preview-test wheel", JSON.stringify({
          ...record, prevented:e.defaultPrevented})), {once:true, passive:true});
      }, {capture:true,passive:true});
    }
    if (recoveryKey) image.addEventListener("keydown", event => {
      if (event.key === "ArrowLeft") stats.key = {
        focused: document.activeElement === image, trusted: event.isTrusted, inFlight: stats.inFlight,
        pending: stats.reads[stats.recoveryRead] === "pending", at: performance.now(),
      };
    }, true);
    for (const name of ["pointerup", "wheel"]) image.addEventListener(name, event => {
      stats.inputs.push(performance.now());
      // Chromium converts wheel injection to CSS pixels at the current DPR.
      if ((fallback || slowWS) && name === "wheel") {
        stats.inputDelta += event.deltaY;
        stats.wheelEnds.push(stats.inputDelta);
      }
    }, true);
    const ctx = document.createElement("canvas").getContext("2d", {willReadFrequently: true});
    // Both rows, the parity marker and the dimensions come from one
    // synchronous read of a ready frame, before the next src assignment.
    function readSequence(width, height) {
      // Sample cell centers 1:1. Downsampling the whole band blends
      // adjacent bits at the boundaries of the JPEG blocks.
      for (let bit = 0; bit < 8; bit++) {
        const column = Math.floor((bit + .5) * width / 8);
        ctx.drawImage(image, column, Math.floor(height * 13/16), 1, 1, bit, 0, 1, 1);
        ctx.drawImage(image, column, Math.floor(height * 15/16), 1, 1, bit, 1, 1, 1);
      }
      const cells = ctx.getImageData(0, 0, 8, 2).data;
      let sequence = 0;
      for (let bit = 0; bit < 8; bit++) {
        const difference = cells[bit*4] - cells[bit*4+32];
        if (Math.abs(difference) < 160) return -1;
        if (difference > 0) sequence |= 1 << bit;
      }
      return sequence;
    }
    let previous = "";
    let patch;
    stats.pixelUpdates = [];
    function paint() {
      requestAnimationFrame(paint);
      if (!image.complete || !image.naturalWidth || image.currentSrc !== image.src ||
          !image.src.startsWith(fallback ? "data:image/" : "blob:") || previous === image.currentSrc ||
          !image.getClientRects().length) return;
      previous = image.currentSrc;
      ctx.drawImage(image, Math.floor(image.naturalWidth*x), Math.floor(image.naturalHeight*y), 1, 1, 0, 0, 1, 1);
      const [red,,blue] = ctx.getImageData(0, 0, 1, 1).data;
      const color = Math.sign(red - blue);
      stats.drawn++;
      if (!fallback && !slowWS) {
        // The central color may repeat after an even number of actions.
        // Compare a second small patch from the same painted image.
        ctx.drawImage(image, 0, 0, image.naturalWidth/10, image.naturalHeight/10, 0, 0, 96, 54);
        const pixels = ctx.getImageData(0, 0, 96, 54).data;
        if (patch && (color !== stats.color || pixels.some((v, i) => v !== patch[i]))) {
          stats.pixelUpdates.push(stats.inputs.length);
        }
        patch = pixels;
      }
      if (fallback || slowWS) {
        const sequence = readSequence(image.naturalWidth, image.naturalHeight);
        if (trace) console.log("preview-test paint", Date.now(), sequence, stats.inputs.length);
        if (sequence < 0 || sequence < stats.sequence || sequence > stats.starts.length ||
            color !== (sequence % 2 ? 1 : -1)) stats.invalidFrame = true;
        if (sequence > stats.sequence && stats.inputs.length) {
          stats.visibleChanges.push({sequence, input: stats.inputs.length, ms: Math.round(performance.now() - stats.inputs[0])});
        }
        stats.sequence = sequence;
      }
      if (Math.abs(red - blue) > 120 && color !== stats.color) {
        stats.changes++;
        stats.color = color;
        stats.changedAt = performance.now();
        if (fallback && stats.inputs.length) stats.parityChanges.push(stats.inputs.length);
      }
    }
    requestAnimationFrame(paint);
    desktop.bindDesktopPanel(detail, () => {});
  }, {id, csrf, apiPath, x, y, fallback, recoveryKey, trace, slowWS, deadlineCase});
  await page.waitForFunction(() => stats.color);
  const snapshot = () => page.evaluate(() => ({...stats, now: performance.now()}));
  if (fallback) {
    await page.waitForFunction(() => document.querySelector("#desktop-video-metrics").textContent.includes("HTTP"));
    const surface = page.locator("#desktop-image");
    await surface.focus();
    const box = await surface.boundingBox();
    await page.mouse.move(box.x + box.width*x, box.y + box.height*y);
    await page.evaluate(() => window.lag = 110);
    const executed = () => page.evaluate(async () => (await fetch("/api/fixture/executed")).json());
    if (deadlineCase) {
      const control = deadlineCase === "merge-control";
      const beforeQueue = deadlineCase === "before-queue";
      await page.evaluate(() => {
        window.lag = 0;
        window.holdReply = new Promise(resolve => window.releaseReply = resolve);
      });
      await page.mouse.wheel(0, 120);
      await page.waitForFunction(() => stats.heldStatus === 200);
      await page.mouse.wheel(0, 120);
      await page.waitForFunction(() => stats.inputs.length === 2);
      if (!beforeQueue) await page.mouse.wheel(0, 120);
      await page.waitForFunction(pre => stats.inputs.length === (pre ? 2 : 3) &&
        performance.now() - stats.inputs[1] >= (pre ? 460 : 315), beforeQueue, {polling: 2, timeout: 3000});
      await page.evaluate(() => window.releaseReply());
      await page.waitForTimeout(1200);
      const end = await snapshot(), applied = await executed();
      const expected = control ? 2 : 1;
      const waits = wheelWaits(end, end);
      console.log(JSON.stringify({deadlineCase, stall: end.stall, waits, applied, shown: end.sequence}));
      assert.equal(end.inputs.length, beforeQueue ? 2 : 3);
      assert.equal(end.inputDelta, beforeQueue ? 160 : 240);
      if (!control) assert.equal(end.stall?.stage, deadlineCase);
      assert.equal(end.maxInFlight, 1);
      assert.equal(end.inFlight, 0);
      assert.deepEqual(end.groups, control ? [[1],[2,3]] : [[1]]);
      assert.deepEqual(applied, {actions: expected, delta: control ? 240 : 80});
      assert.equal(end.sequence, expected);
      assert.ok(!end.failed && !end.invalidFrame);
      assert.ok(waits.slice(0, control ? 3 : 1).every(ms => ms >= 0 && ms < 400));
      return;
    }
    if (expiryCase) {
      const late = expiryCase === "expired";
      const batchPoll = expiryCase === "batch-poll";
      // The crossed GET schedules an idle poll. In the expiry cases let it
      // fire during the POST. In batch-poll put it inside the next batch.
      await page.evaluate(late => {
        window.lag = 0; // The held response already spans the slow capture.
        window.holdReply = new Promise(resolve => window.releaseReply = resolve);
        const later = window.setTimeout.bind(window);
        window.setTimeout = (fn, delay, ...args) => {
          if (delay === 120 && stats.reads[1] === 409 && stats.inFlight && !stats.pollDue) {
            stats.pollDue = performance.now() + delay;
            return later(() => {
              stats.pollTick = performance.now();
              fn(...args);
              stats.pollDuringWrite = stats.inFlight === 1 && stats.reads.length === 2;
            }, delay);
          }
          if (delay !== 100 || fn.name !== "release" || stats.batchAt) return later(fn, delay, ...args);
          stats.batchAt = performance.now();
          if (late) later(() => {
            // A real long task on this isolated page. Do not change the
            // deadline, timestamps, callback order or the browser's clock.
            while (performance.now() - stats.batchAt < 490) {}
          }, 0);
          return later(() => {
            stats.releaseAt = performance.now();
            stats.readsAtRelease = stats.reads.length;
            fn(...args);
          }, delay);
        };
      }, late);
      await page.waitForFunction(() => stats.reads[1] === "pending", null, {timeout: 3000});
      await page.mouse.wheel(0, 120);
      await page.waitForFunction(batch => (batch ? stats.pollDue : stats.pollDuringWrite) &&
        stats.heldStatus === 200, batchPoll, {timeout: 3000});
      await page.mouse.wheel(0, 120);
      await page.waitForFunction(batch => stats.inputs.length === 2 && stats.inFlight === 1 &&
        (!batch || performance.now() >= stats.pollDue - 55), batchPoll, {polling: batchPoll ? 2 : "raf", timeout: 3000});
      await page.evaluate(() => window.releaseReply());
      await page.waitForFunction(() => stats.releaseAt, null, {timeout: 3000});
      await page.waitForTimeout(2400);
      const end = await snapshot(), applied = await executed();
      const expected = late ? 1 : 2;
      const stopped = end.inputs[1];
      const callbackMS = Math.round(end.releaseAt - end.batchAt);
      const age = Math.round(end.releaseAt - stopped);
      const first = end.visibleChanges.find(v => v.sequence === expected);
      const visibleMS = first ? Math.round(first.ms + end.inputs[0] - stopped) : null;
      console.log(JSON.stringify({expiryCase, callbackMS, age, visibleMS, reads: end.reads, shown: end.sequence,
        pollTickMS: Math.round(end.pollTick - end.batchAt), readsAtRelease: end.readsAtRelease,
        inputs: end.inputDelta, sent: end.wheelTotal, writes: end.starts.length, peak: end.maxInFlight, applied}));
      assert.ok(await surface.evaluate(el => el.getClientRects().length && document.activeElement === el));
      assert.equal(end.reads[1], 409);
      assert.ok(end.batchAt >= stopped && end.batchAt - stopped < 400);
      if (late) assert.ok(end.releaseAt - end.batchAt >= 490);
      assert.equal(age >= 400, late);
      assert.equal(end.inputDelta, 160);
      assert.equal(end.inputs.length, 2);
      assert.equal(end.starts.length, expected);
      assert.equal(end.wheelTotal, expected * 80);
      assert.deepEqual(end.replies.map(r => r.status), Array(expected).fill(200));
      assert.equal(end.maxInFlight, 1);
      assert.equal(end.inFlight, 0);
      assert.deepEqual(applied, {actions: expected, delta: expected * 80});
      assert.ok(!end.invalidFrame && !end.failed);
      assert.equal(end.sequence, expected, "the last executed wheel must become visible without another input");
      assert.ok(first && visibleMS >= 0 && end.reads.slice(2).includes(200));
      if (batchPoll) {
        assert.ok(end.batchAt < end.pollTick && end.pollTick < end.releaseAt, "poll must fall inside batch wait");
        assert.equal(end.readsAtRelease, 2, "idle GET must not race a queued wheel");
        assert.equal(end.reads[2], 200);
      }
      return;
    }
    if (upgradeCase) {
      const touch = upgradeCase.startsWith("touch-");
      const drag = upgradeCase === "drag-during";
      const press = drag || upgradeCase.startsWith("click");
      const shift = upgradeCase.startsWith("click-shift");
      const resize = upgradeCase.startsWith("click-resize");
      const remapped = shift || resize;
      const key = upgradeCase.startsWith("key");
      const blur = upgradeCase === "key-blur";
      const during = !upgradeCase.endsWith("after");
      const count = touch || press || blur ? 1 : 2;
      const retry = origin + "/api/fixture/retry";
      assert.ok((await page.request.get(retry, {timeout: 5000})).ok());
      const imageState = () => surface.evaluate(el => ({
        focused: document.activeElement === el,
        editor: document.activeElement === document.querySelector("#desktop-text-input"),
        visible: el.complete && el.naturalWidth > 0 && el.getClientRects().length > 0,
        enabled: el.getAttribute("aria-disabled") === "false",
      }));
      let atRefusal, pinned, atRelease;
      const refuse = async () => {
        assert.ok((await page.request.post(retry)).ok());
        await page.waitForFunction(() => stats.closedSockets === 2, null, {timeout: 3000});
        atRefusal = await imageState();
      };
      assert.deepEqual(await imageState(), {focused: true, editor: false, visible: true, enabled: true});
      let expectedInputs = key ? 1 : remapped ? 2 : count;
      if (touch) {
        expectedInputs = await touchUpgrade(page, surface, upgradeCase, refuse);
      } else if (press) {
        await surface.evaluate(el => {
          window.pressPoints = [];
          for (const type of ["pointerdown", "pointerup"]) {
            el.addEventListener(type, e => window.pressPoints.push([e.clientX, e.clientY]), {once: true});
          }
        });
        await page.mouse.down();
        pinned = await surface.boundingBox();
        if (remapped) {
          await page.setViewportSize(shift ? {width: 1600, height: 900} : {width: 1440, height: 760});
          await page.waitForFunction(({shift, pinned}) => {
            const rect = document.querySelector("#desktop-image").getBoundingClientRect();
            return shift ? rect.x === pinned.x + 80 : rect.height !== pinned.height;
          }, {shift, pinned}, {timeout: 3000});
        }
        if (during) await refuse();
        atRelease = await surface.boundingBox();
        if (drag) await page.mouse.move(pinned.x + pinned.width*.75, pinned.y + pinned.height*y);
        await page.mouse.up();
        if (remapped) {
          const points = await page.evaluate(() => window.pressPoints);
          const writesAtRelease = (await snapshot()).starts.length;
          console.log(JSON.stringify({upgradeCase, pinned, atRelease, points, writesAtRelease}));
          assert.equal(points.length, 2);
          assert.deepEqual(points[0], points[1]);
          if (shift) assert.deepEqual(atRelease, {...pinned, x: pinned.x + 80});
          else assert.notEqual(atRelease.height, pinned.height);
          assert.equal(writesAtRelease, 0, "a changed mapping must cancel the original press");
          await page.mouse.click(atRelease.x + atRelease.width*x, atRelease.y + atRelease.height*y);
        }
      } else {
        // Keep the first write outstanding until the input sequence lands.
        // Only the position of the 503 differs between the paired runs.
        await page.evaluate(() => { window.holdReply = new Promise(resolve => window.releaseReply = resolve); });
        if (key) await page.keyboard.press("ArrowLeft");
        else {
          await page.mouse.wheel(0, 120);
          await page.mouse.wheel(0, 120);
        }
        await page.waitForFunction(isKey => (isKey || stats.inputs.length === 2) &&
          stats.inFlight === 1 && stats.heldStatus === 200 && !stats.replies.length, key, {timeout: 3000});
        if (blur) await page.locator("#desktop-text-input").focus();
        if (during) await refuse();
        await page.evaluate(() => window.releaseReply());
      }
      if (!during && !atRefusal) {
        await page.waitForFunction(n => stats.replies.length === n && !stats.inFlight, key ? 1 : count, {timeout: 3000});
        await refuse();
      }
      if (key) {
        await page.waitForFunction(() => stats.replies.length === 1 && stats.replies[0].status === 200 &&
          !stats.inFlight && stats.sequence === 1, null, {timeout: 3000});
        // No refocusing: dispatch only if focus survived the rejected upgrade.
        await page.mouse.wheel(0, 120);
      }
      await page.waitForTimeout(600);
      const end = await snapshot(), applied = await executed(), final = await imageState();
      console.log(JSON.stringify({upgradeCase, atRefusal, final, inputs: end.inputs.length, delta: end.inputDelta,
        writes: end.starts.length, sent: end.wheelTotal, peak: end.maxInFlight, applied, shown: end.sequence}));
      assert.deepEqual(atRefusal, {focused: !blur, editor: blur, visible: true, enabled: !(key && during)});
      assert.deepEqual(final, {focused: !blur, editor: blur, visible: true, enabled: true});
      if (press && !remapped) assert.deepEqual(atRelease, pinned);
      assert.equal(end.inputs.length, expectedInputs);
      assert.equal(end.starts.length, count);
      assert.deepEqual(end.replies.map(r => r.status), Array(count).fill(200));
      assert.equal(end.maxInFlight, 1);
      assert.equal(end.inFlight, 0);
      assert.ok(!end.failed && !end.invalidFrame);
      assert.equal(new Set(end.receipts).size, key && !blur ? 2 : 1);
      assert.equal(end.inputDelta, touch || press ? 0 : key ? 80 : 160);
      assert.equal(end.wheelTotal, blur ? 0 : end.inputDelta);
      assert.deepEqual(applied, {actions: count, delta: end.wheelTotal});
      assert.equal(end.sequence, count);
      return;
    }
    if (recoveryKey) {
      await page.mouse.wheel(0, 120);
      await page.mouse.wheel(0, 120);
      // Synchronize on completed writes AND an in-flight recovery read.
      await page.waitForFunction(() => stats.reads.includes(409) && stats.inFlight === 0 &&
        stats.replies.length === 2 && stats.replies.every(reply => reply.status === 200) &&
        stats.reads[stats.recoveryRead] === "pending" && performance.now() - stats.replies[1].at >= 22,
        null, {polling: 2, timeout: 3000});
      await page.keyboard.press("ArrowLeft");
      const keyState = await snapshot();
      const key = keyState.key;
      const delay = key.at - keyState.replies[1].at;
      const dispatch = keyState.starts[2] - key.at;
      console.log({key, afterAckMS: delay, dispatchMS: dispatch, writes: keyState.starts.length,
        error: await page.locator("#desktop-error").textContent()});
      assert.ok(key.trusted && key.focused && key.pending && key.inFlight === 0);
      assert.ok(!keyState.failed && delay >= 22);
      assert.equal(keyState.inputs.length, 2);
      assert.equal(keyState.starts.length, 3, "key must dispatch before the recovery image arrives");
      assert.ok(dispatch >= 0 && dispatch < 50);
      await page.waitForFunction(() => stats.sequence === 3 && stats.inFlight === 0, null, {timeout: 3000});
      const end = await snapshot();
      const applied = await executed();
      console.log({shown: end.sequence, peak: end.maxInFlight, replies: end.replies.map(reply => reply.status),
        panelEvents: end.inputs.length, inputDelta: end.inputDelta, sentDelta: end.wheelTotal, applied});
      assert.deepEqual(applied, {actions: 3, delta: end.inputDelta});
      assert.equal(end.wheelTotal, end.inputDelta);
      assert.deepEqual(end.replies.map(reply => reply.status), [200, 200, 200]);
      assert.equal(end.maxInFlight, 1);
      assert.ok(!end.failed && !end.invalidFrame);
      return;
    }
    // Let the first rejected reconnect happen after the single focus call.
    // Do not focus again. The browser must keep the HTTP image active.
    if (retryFocus) await page.waitForFunction(() => stats.closedSockets >= 2, null, {timeout: 5000});
    const start = await snapshot();
    const focused = await surface.evaluate(el => document.activeElement === el);
    for (let i = 0; i < 32; i++) {
      await page.mouse.wheel(0, 120);
      await page.waitForTimeout(75);
    }
    const end = await snapshot();
    await page.waitForTimeout(600);
    const settled = await snapshot();
    const applied = await executed();
    const visible = end.visibleChanges.filter(v => v.input < 32);
    const distinct = new Set(end.receipts).size;
    // Only account for reads begun during the burst. A response can
    // finish later, but a late paint never counts as live feedback.
    const reads = settled.reads.slice(start.reads.length, end.reads.length);
    const waits = wheelWaits(end, settled);
    const sorted = [...waits].sort((a,b) => a-b);
    const waitMS = [.5, .95, 1].map(q => Math.round(sorted[Math.ceil(q * sorted.length) - 1]));
    // Every input is positive. After 600 ms even the final event is past
    // its 400 ms lifetime. Unsent distance and unacknowledged POSTs differ.
    console.log(JSON.stringify({mode: "http-fallback", waitMS, ms: Math.round(end.now-start.now),
      meanGapMS: Math.round((end.inputs.at(-1) - end.inputs[0]) / (end.inputs.length - 1)),
      secondHalf: visible.filter(v => v.input > 16).length,
      focused, injected: 32, pageEvents: end.pageEvents, pageDelta: end.pageDelta, panelEvents: end.inputs.length,
      inputDelta: end.inputDelta, writes: end.starts.length, sentDelta: end.wheelTotal, inFlight: end.inFlight,
      settledEvents: settled.inputs.length, settledInput: settled.inputDelta, settledWrites: settled.starts.length,
      settledInFlight: settled.inFlight, applied, expiredOrDroppedDelta: settled.inputDelta-settled.wheelTotal,
      reads: reads.length, frames: reads.filter(s => s === 200).length, conflicts: reads.filter(s => s === 409).length,
      pending: reads.filter(s => s === "pending").length, distinct, visible: visible.map(v => v.sequence),
      last: visible.at(-1), parityChanges: end.parityChanges.filter(n => n < 32).length,
      maxInFlight: settled.maxInFlight, settledReads: settled.reads.length-end.reads.length,
      settledDelta: settled.wheelTotal}));
    assert.ok(focused, "shared image lost focus before the burst");
    assert.equal(end.pageEvents, 32, "expected 32 browser wheel events before the cutoff");
    assert.equal(end.inputs.length, 32);
    assert.equal(end.inputDelta, end.pageDelta);
    assert.equal(settled.inputs.length, end.inputs.length);
    assert.equal(settled.inFlight, 0, "writes still in progress after settling");
    assert.deepEqual(applied, {actions: settled.starts.length, delta: settled.wheelTotal});
    assert.equal(settled.maxInFlight, 1);
    assert.ok(!settled.failed);
    assert.equal(start.sequence, 0);
    assert.ok(!settled.invalidFrame, "corrupt or regressing sequence on the visible image");
    assert.ok(visible.length >= 2 && visible.some(v => v.input > 16), "the visible sequence must progress in the second half before the last wheel event");
    assert.ok(reads.filter(s => s === 200).length >= 2 && distinct >= 2, "expected actions on refreshed receipts");
    assert.ok(end.inputDelta > 0);
    assert.ok(waits.every(ms => ms >= 0 && ms < 400), "no wheel may outlive the original input deadline");
    assert.equal(settled.wheelTotal, end.inputDelta, "coalescing must preserve the wheel distance");
    return;
  }
  await page.waitForTimeout(1500);
  const before = await snapshot();
  await page.waitForTimeout(4000);
  const idle = await snapshot();
  // Sample only the synthetic text band, above the changing marker.
  // Restore logical size for a 1:1 comparison against the known glyphs.
  // Pin the already painted image synchronously in this animation frame.
  // A decode promise on the live element can be invalidated by the next src.
  const sampleHandle = await page.waitForFunction(synthetic => {
    const image = document.querySelector("#desktop-image");
    if (!image.complete || !image.naturalWidth || image.currentSrc !== image.src ||
        !image.currentSrc.startsWith("blob:") || !image.getClientRects().length) return false;
    const width = image.naturalWidth, height = image.naturalHeight;
    if (!synthetic) return {width, height};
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
    return {width, height, textMAE: +(error / (1920*360*3)).toFixed(2)};
  }, process.env.AHA_DESKTOP_FEEDBACK === "synthetic", {polling: "raf", timeout: 5000});
  const {width: idleWidth, height: idleHeight, textMAE} = await sampleHandle.jsonValue();
  await sampleHandle.dispose();
  if (process.env.AHA_DESKTOP_FEEDBACK === "synthetic") {
    assert.ok(idleWidth <= 1920 && Math.abs(idleWidth * 9 / 16 - idleHeight) < 1);
    assert.ok(Number.isFinite(textMAE));
  }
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
    if (slowWS) {
      await page.waitForTimeout(600);
      const settled = await snapshot();
      const applied = await page.evaluate(async () => (await fetch("/api/fixture/executed")).json());
      const visible = end.visibleChanges.filter(v => v.input > start.inputs.length &&
        v.input < end.inputs.length && v.sequence > start.starts.length);
      const wheelWaits = end.wheelEnds.slice(start.wheelEnds.length).map((distance, i) =>
        settled.starts[settled.sentEnds.findIndex(sent => sent >= distance)] - end.inputs[start.inputs.length+i]);
      console.log(JSON.stringify({lag, visible: visible.map(v => v.sequence), lastInput: visible.at(-1)?.input - start.inputs.length,
        writes: settled.starts.length-start.starts.length, peak: settled.maxInFlight,
        events: end.inputs.length-start.inputs.length, delta: end.inputDelta-start.inputDelta,
        executedDelta: applied.delta-start.inputDelta, maxWaitMS: Math.round(Math.max(...wheelWaits))}));
      assert.equal(end.inputs.length-start.inputs.length, 50);
      assert.ok(wheelWaits.every(ms => ms >= 0 && ms < 400));
      assert.equal(settled.maxInFlight, 1);
      assert.equal(settled.inFlight, 0);
      assert.equal(settled.wheelTotal, end.inputDelta);
      assert.deepEqual(applied, {actions: settled.starts.length, delta: end.inputDelta});
      assert.ok(!settled.invalidFrame && !settled.failed);
      assert.ok(visible.length >= 2 && visible.some(v => v.input > start.inputs.length + 25),
        "the visible WS sequence must advance in the second half of the burst");
    }
    bursts.push({lag, start, end});
  }
  const end = bursts.at(-1).end;
  const distribution = values => {
    const sorted = [...values].sort((a,b) => a-b);
    return [values.length, ...[.5,.95].map(q => +sorted[Math.ceil(q*sorted.length)-1].toFixed(1))];
  };
  const rate = (a,b,key) => +((b[key]-a[key])*1000/(b.now-a.now)).toFixed(2);
  console.log({browser: browser.version(), mode: process.env.AHA_DESKTOP_FEEDBACK, idleWidth, idleHeight, textMAE,
    idleBytesSec: rate(before,idle,"bytes"), click: distribution(feedback.click), wheel: distribution(feedback.wheel),
    dispatch: distribution(waits), capture: distribution(end.capture), decode: distribution(end.decode),
    bursts: bursts.map(({lag, start, end}) => [lag, +((end.now-start.now)/1000).toFixed(2), rate(start,end,"bytes"),
      rate(start,end,"drawn"), rate(start,end,"changes"), end.starts.length-start.starts.length])});
  for (const {start, end} of bursts) {
    assert.ok(end.drawn - start.drawn >= 2, "WS burst did not display two fresh images");
    if (!slowWS) {
      const changes = end.pixelUpdates.filter(n => n > start.inputs.length && n < end.inputs.length);
      console.log("WS visible changes before last event", changes.length);
      assert.ok(changes.length >= 2 && changes.some(n => n > start.inputs.length + 25),
        "visible WS pixels must keep changing before the last event");
    }
  }
}

try {
  await measure();
  assert.deepEqual(pageErrors, [], "unexpected exception in diagnostic page");
} finally {
  await browser.close();
}
