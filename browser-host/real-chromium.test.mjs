// Opt-in real-browser regressions for the P1 review findings (task-595).
//
// The default `npm test` run skips these because a Chromium binary and the
// Playwright package are not repository dependencies. Set:
//   AHA2_PLAYWRIGHT_MODULE=/abs/path/to/playwright/index.mjs
//   AHA2_CHROMIUM_EXECUTABLE=/abs/path/to/full/chromium
//   AHA2_CHROMIUM_HEADED=1 (optional, requires an isolated display)
// to execute them. They use a local test server only; no account or real
// profile is touched.

import test from "node:test";
import assert from "node:assert/strict";
import {createHash} from "node:crypto";
import {createServer} from "node:http";
import {access, mkdtemp, readdir} from "node:fs/promises";
import {tmpdir} from "node:os";
import {join} from "node:path";
import {createHostServer} from "./server.mjs";
import {START_PAGE_URL} from "./tabs.mjs";

const playwrightModule = process.env.AHA2_PLAYWRIGHT_MODULE || "";
const chromiumExecutable = process.env.AHA2_CHROMIUM_EXECUTABLE || "";
const kind = /msedge(?:\.exe)?$/i.test(chromiumExecutable) ? "edge" : "chromium";
const headed = process.env.AHA2_CHROMIUM_HEADED === "1";
const enabled = Boolean(playwrightModule && chromiumExecutable);
const chromium = enabled ? (await import(playwrightModule)).chromium : null;
const PROFILE = "browser_profile_real";
const TOKEN = "real-chromium-token";

const sleep = ms => new Promise(resolve => setTimeout(resolve, ms));

function localServer() {
  return createServer((request, response) => {
    const path = request.url || "/";
    if (path.startsWith("/f/")) {
      response.writeHead(200, {
        "Content-Type": "application/octet-stream",
        "Content-Disposition": `attachment; filename="file-${path.slice(3)}.bin"`,
      });
      response.end(Buffer.alloc(1024, 0x61));
      return;
    }
    if (path === "/slow") {
      response.writeHead(200, {
        "Content-Type": "application/octet-stream",
        "Content-Disposition": 'attachment; filename="slow.bin"',
      });
      const timer = setInterval(() => {
        if (response.destroyed) {
          clearInterval(timer);
          return;
        }
        response.write(Buffer.alloc(64 * 1024, 0x62));
      }, 50);
      request.on("close", () => clearInterval(timer));
      return;
    }
    if (path === "/receive" && request.method === "POST") {
      const hash = createHash("sha256");
      request.on("data", data => hash.update(data));
      request.on("end", () => response.end(hash.digest("hex")));
      return;
    }
    if (path === "/blank") {
      response.writeHead(200, {"Content-Type": "text/html; charset=utf-8"});
      response.end("<!doctype html><html><body></body></html>");
      return;
    }
    if (path === "/page-discovery") {
      response.writeHead(200, {"Content-Type": "text/html; charset=utf-8"});
      response.end(`<!doctype html><title>Manual tab</title>
        <a id="link" href="/blank?linked" target="_blank">Open link</a>
        <button id="popup" onclick="window.open('/blank?popup')">Open window</button>`);
      return;
    }
    if (path === "/huge") {
      response.writeHead(200, {
        "Content-Type": "application/octet-stream",
        "Content-Disposition": 'attachment; filename="huge.bin"',
      });
      let sent = 0;
      const timer = setInterval(() => {
        if (response.destroyed || sent >= 40 * 1024 * 1024) {
          clearInterval(timer);
          if (!response.destroyed) response.end();
          return;
        }
        response.write(Buffer.alloc(64 * 1024, 0x63));
        sent += 64 * 1024;
      }, 10);
      request.on("close", () => clearInterval(timer));
      return;
    }
    if (path.startsWith("/size/")) {
      const megabytes = Number(path.slice(6));
      if (!Number.isInteger(megabytes) || megabytes < 1 || megabytes > 20) {
        response.writeHead(400, {"Content-Type": "text/plain"});
        response.end("invalid size");
        return;
      }
      response.writeHead(200, {
        "Content-Type": "application/octet-stream",
        "Content-Disposition": `attachment; filename="size-${megabytes}.bin"`,
      });
      response.end(Buffer.alloc(megabytes * 1024 * 1024, 0x64));
      return;
    }
    if (path === "/upload") {
      response.writeHead(200, {"Content-Type": "text/html; charset=utf-8"});
      response.end(`<!doctype html><html><body>
        <button id="upload">Upload</button>
        <input id="file" type="file" style="display:none">
        <script>document.getElementById("upload").addEventListener("click", () => document.getElementById("file").click())</script>
      </body></html>`);
      return;
    }
    if (path === "/two") {
      response.writeHead(200, {"Content-Type": "text/html; charset=utf-8"});
      response.end("<!doctype html><html><body><input id=\"alpha\"><input id=\"beta\"></body></html>");
      return;
    }
    if (path === "/slow-page") {
      response.writeHead(200, {"Content-Type": "text/html; charset=utf-8"});
      response.end('<!doctype html><html><body><a id="slow" href="/slow" download>slow</a></body></html>');
      return;
    }
    if (path === "/downloads") {
      const links = Array.from({length: 30}, (_, index) =>
        `<a id="d${index + 1}" href="/f/${index + 1}" download>d${index + 1}</a>`).join("");
      response.writeHead(200, {"Content-Type": "text/html; charset=utf-8"});
      response.end(`<!doctype html><html><body>${links}</body></html>`);
      return;
    }
    response.writeHead(404, {"Content-Type": "text/plain"});
    response.end("not found");
  });
}

async function startRealHost({downloadOptions = null} = {}) {
  const server = localServer();
  await new Promise(resolve => server.listen(0, "127.0.0.1", resolve));
  const origin = `http://127.0.0.1:${server.address().port}`;
  const root = await mkdtemp(join(tmpdir(), "aha2-real-chromium-"));
  const host = createHostServer({
    root, token: TOKEN, hostID: "real",
    chromium: {launchPersistentContext: (dir, options) => chromium.launchPersistentContext(dir, {
      ...options, args: [...options.args, "--disable-background-networking",
        ...(headed && process.platform === "linux" && process.env.AHA2_CHROMIUM_OZONE === "1"
          ? ["--ozone-platform=headless", "--window-size=1280,900"] : []),
        "--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1",
        "--proxy-server=http://127.0.0.1:1", "--proxy-bypass-list=127.0.0.1"],
    })},
    browserExecutable: name => name === kind ? chromiumExecutable : "",
    displayAvailable: () => headed,
    downloadOptions,
  });
  await new Promise(resolve => host.server.listen(0, "127.0.0.1", resolve));
  const base = `http://127.0.0.1:${host.server.address().port}`;
  const call = async (method, path, body) => {
    const response = await fetch(base + path, {
      method,
      headers: {Authorization: `Bearer ${TOKEN}`, "Content-Type": "application/json"},
      body: body === undefined ? undefined : JSON.stringify(body),
    });
    if (response.headers.get("Content-Type") === "image/jpeg") {
      return {status: response.status, body: Buffer.from(await response.arrayBuffer())};
    }
    const payload = await response.json();
    return {status: response.status, body: payload};
  };
  const close = async () => {
    await host.shutdown();
    await new Promise(resolve => host.server.close(resolve));
    await new Promise(resolve => server.close(resolve));
  };
  const stream = (scope, tab, id) => fetch(base + `/v1/profiles/${PROFILE}/tabs/${tab}/view`, {
    headers: {Authorization: `Bearer ${TOKEN}`, "X-AHA2-Session-ID": scope.id,
      "X-AHA2-Grant": scope.grant, "X-AHA2-View": id},
    signal: AbortSignal.timeout(15000),
  });
  return {host, root, origin, call, close, stream};
}

async function openTab(host, url, fence = "") {
  const opened = await host.call("POST", `/v1/profiles/${PROFILE}/session`, {browser_kind: kind});
  assert.equal(opened.status, 200);
  if (fence) {
    const fenced = await host.call("POST", `/v1/profiles/${PROFILE}/fence`,
      {expected_fence: "", fence});
    assert.equal(fenced.status, 200);
  }
  const tab = await host.call("POST", `/v1/profiles/${PROFILE}/tabs`, fence ? {url, fence} : {url});
  assert.equal(tab.status, 201);
  return tab.body.tab.id;
}

function pageFor(host, tabID) {
  return host.host.state.get(PROFILE).tabs.get(tabID).page;
}

test("real chromium: start page, native tab and popups are discoverable", {
  skip: !enabled, timeout: 30_000,
}, async () => {
  const host = await startRealHost();
  const prefix = `/v1/profiles/${PROFILE}`;
  try {
    const startID = await openTab(host, START_PAGE_URL);
    const start = pageFor(host, startID);
    assert.match(await start.locator("h1").textContent(), /AHA 内置浏览器/);
    await start.reload();
    assert.equal(start.url(), START_PAGE_URL);
    const {context, id} = host.host.state.get(PROFILE);
    const native = context.pages().find(page => page.url() === "about:blank");
    assert.ok(native, "an Owner launch still provides its native page");
    await native.goto(host.origin + "/page-discovery");
    for (const selector of ["#link", "#popup"]) {
      const [popup] = await Promise.all([context.waitForEvent("page"), native.click(selector)]);
      await popup.waitForURL("**/blank?*");
    }
    const list = await host.call("GET", prefix + "/tabs?session_id=" + id);
    assert.equal(list.status, 200);
    assert.deepEqual(list.body.tabs.map(tab => tab.url).sort(), [
      START_PAGE_URL,
      host.origin + "/page-discovery",
      host.origin + "/blank?linked",
      host.origin + "/blank?popup",
    ].sort());
    for (const tab of list.body.tabs) {
      assert.equal((await host.call("POST", prefix + "/tabs/" + tab.id + "/activate")).status, 200);
      const frame = await fetch(`http://127.0.0.1:${host.host.server.address().port}${prefix}/tabs/${tab.id}/frame?session_id=${id}`,
        {headers: {Authorization: `Bearer ${TOKEN}`}});
      assert.equal(frame.status, 200);
      assert.equal(frame.headers.get("content-type"), "image/jpeg");
      assert.ok((await frame.arrayBuffer()).byteLength > 0);
    }
  } finally {
    await host.close();
  }
});

function downloadStats(host) {
  return host.host.state.get(PROFILE).downloads.stats();
}

async function waitFor(predicate, timeoutMs = 5000, label = "condition") {
  const deadline = Date.now() + timeoutMs;
  while (Date.now() < deadline) {
    if (await predicate()) return;
    await sleep(25);
  }
  throw new Error(`timed out waiting for ${label}`);
}

async function slowServer() {
  const server = createServer((request, response) => {
    response.writeHead(200, {
      "Content-Type": "application/octet-stream",
      "Content-Disposition": 'attachment; filename="slow.bin"',
    });
    const timer = setInterval(() => {
      if (response.destroyed) {
        clearInterval(timer);
        return;
      }
      response.write(Buffer.alloc(64 * 1024, 0x62));
    }, 50);
    request.on("close", () => clearInterval(timer));
  });
  await new Promise(resolve => server.listen(0, "127.0.0.1", resolve));
  return server;
}

// Exercise the wire protocol and keep the page idle until the host has replied.
// Repeating the file name with different bytes catches path reuse.
async function sendStream(host, session, tabID, fence, ref, files, expectedStatus = 200) {
  async function* frames() {
    for (const {name, size, byte} of files) {
      const filename = Buffer.from(name);
      const start = Buffer.alloc(3);
      start[0] = 1;
      start.writeUInt16BE(filename.length, 1);
      yield start;
      yield filename;
      const block = Buffer.alloc(Math.min(size, 1024 * 1024), byte);
      for (let left = size; left > 0; left -= block.length) {
        const data = block.subarray(0, left);
        const header = Buffer.alloc(5);
        header[0] = 2;
        header.writeUInt32BE(data.length, 1);
        yield header;
        yield data;
      }
      yield Buffer.from([3]);
    }
    yield Buffer.from([4]);
  }
  const response = await fetch(`http://127.0.0.1:${host.host.server.address().port}/v1/profiles/${PROFILE}/tabs/${tabID}/uploads/stream`, {
    method: "POST", duplex: "half", body: frames(),
    headers: {
      Authorization: `Bearer ${TOKEN}`, "Content-Type": "application/x-aha2-upload-stream",
      "X-AHA2-Session-Id": session.id, "X-AHA2-Fence": fence, "X-AHA2-Upload-Ref": ref,
    },
  });
  const result = await response.json();
  assert.equal(response.status, expectedStatus, JSON.stringify(result));
  if (expectedStatus !== 200) return assert.equal(result.error.code, "browser_upload_failed");
  assert.equal(result.upload.file_count, files.length);
  assert.equal(result.upload.total_bytes, files.reduce((sum, file) => sum + file.size, 0));
}

for (const mode of ["input", "chooser", "200 MiB"]) {
  test("real chromium: delayed path upload " + mode, {skip: !enabled, timeout: 90_000}, async () => {
    const host = await startRealHost();
    try {
      const fence = "grant-stream@" + (Date.now() + 60_000);
      const id = await openTab(host, host.origin + "/blank", fence);
      const page = pageFor(host, id);
      await page.setContent(`<button onclick="document.querySelector('input').click()">Choose</button>
        <input type="file" multiple aria-label="Direct">`);
      await page.evaluate(() => {
        window.saved = [];
        document.querySelector("input").onchange = event => {
          const [first, second] = event.target.files;
          window.saved.push({first, immediate: first.size, second});
          event.target.value = "";
        };
      });
      const snapshot = await host.call("GET", `/v1/profiles/${PROFILE}/tabs/${id}/snapshot`);
      const label = mode === "chooser" ? "Choose" : "Direct";
      const ref = snapshot.body.snapshot.elements.find(item => item.name === label).ref;
      const large = mode === "200 MiB";
      const batches = large ? [[{name: "large.bin", size: 200 * 1024 * 1024, byte: 121}]]
        : [3, 4].map(byte => [{name: "中文.zip", size: 350766, byte}, {name: "test.zip", size: 350766, byte: byte + 10}]);
      await Promise.all(batches.map(files => sendStream(host, host.host.state.get(PROFILE), id, fence, ref, files)));
      await sleep(350);
      const actual = await page.evaluate(async large => {
        const results = [];
        for (const {first, second, immediate} of window.saved) {
          for (const file of second ? [first, second] : [first]) {
            const result = {name: file.name, size: file.size, immediate: first === file ? immediate : null};
            try {
              if (large) {
                result.digest = await (await fetch("/receive", {method: "POST", body: file})).text();
              } else {
                const bytes = new Uint8Array(await file.arrayBuffer());
                result.byte = bytes[0];
                result.complete = bytes.length === file.size && bytes.every(value => value === bytes[0]);
              }
            } catch (error) {
              result.error = error.name;
            }
            results.push(result);
          }
        }
        return results;
      }, large);
      if (large) {
        const [file] = batches[0];
        const hash = createHash("sha256");
        const block = Buffer.alloc(1024 * 1024, file.byte);
        for (let i = 0; i < 200; i++) hash.update(block);
        assert.deepEqual(actual, [{name: file.name, size: file.size, immediate: file.size, digest: hash.digest("hex")}]);
      } else {
        const expected = batches.flatMap(files => files.map((file, i) => ({
          ...file, immediate: i ? null : file.size, complete: true,
        })));
        assert.deepEqual(actual.sort((a, b) => a.byte - b.byte), expected.sort((a, b) => a.byte - b.byte));
      }
      await page.close();
      await waitFor(async () => !(await readdir(join(host.root, ".uploads", PROFILE))).length);
    } finally {
      await host.close();
    }
  });
}

test("real chromium: path upload survives a setter timeout after change", {
  skip: !enabled, timeout: 30_000,
}, async () => {
  const host = await startRealHost();
  try {
    const fence = "grant-slow@" + (Date.now() + 60_000);
    const id = await openTab(host, host.origin + "/blank", fence);
    const page = pageFor(host, id);
    await page.setContent('<input type="file" aria-label="Direct">');
    // Hold the synchronous change handler until Playwright times out. The
    // page already owns the File, but the HTTP caller must still see failure.
    let pending;
    await page.route("**/hold", route => { pending = route; });
    await page.evaluate(() => {
      document.querySelector("input").onchange = event => {
        window.saved = event.target.files[0];
        const xhr = new XMLHttpRequest();
        xhr.open("GET", "/hold", false);
        xhr.send();
      };
    });
    const snap = await host.call("GET", `/v1/profiles/${PROFILE}/tabs/${id}/snapshot`);
    const ref = snap.body.snapshot.elements.find(item => item.name === "Direct").ref;
    await sendStream(host, host.host.state.get(PROFILE), id, fence, ref, [{name: "a.txt", size: 3, byte: 65}], 502);
    await pending.fulfill({body: "ok"});
    assert.equal(await page.evaluate(() => window.saved.text()), "AAA");
    await page.close();
    await waitFor(async () => !(await readdir(join(host.root, ".uploads", PROFILE))).length);
  } finally {
    await host.close();
  }
});

test("real chromium: path uploads follow their page through release and expiry", {
  skip: !enabled, timeout: 30_000,
}, async () => {
  const host = await startRealHost();
  const prefix = `/v1/profiles/${PROFILE}`;
  const directory = join(host.root, ".uploads", PROFILE);
  try {
    await openTab(host, host.origin + "/blank");
    const session = host.host.state.get(PROFILE);
    async function configure(name, action, expires_at = 0) {
      const result = await host.call("POST", prefix + "/windows", {
        session_id: session.id, grant_id: "browser_grant_" + name, task_id: name,
        action, expected_fence: session.fence, expires_at,
      });
      assert.equal(result.status, 200);
    }
    async function select(name, byte) {
      const grant = "browser_grant_" + name;
      const scope = session.windows.get(session.id + "#" + grant);
      const {page, id} = scope.tabs.values().next().value;
      await page.goto(host.origin + "/blank");
      await page.setContent('<input type="file" aria-label="Pick">');
      const snap = await host.call("GET", prefix + "/tabs/" + id + "/snapshot?session_id=" + encodeURIComponent(scope.id));
      const ref = snap.body.snapshot.elements.find(item => item.name === "Pick").ref;
      await sendStream(host, scope, id, grant + "|" + (Date.now() + 60_000), ref,
        [{name: "same.txt", size: 5, byte}]);
      return page;
    }
    await configure("a", "open");
    await configure("b", "open");
    const [a, b] = await Promise.all([select("a", 65), select("b", 66)]);
    assert.equal((await readdir(directory)).length, 2);
    await configure("a", "release");
    await waitFor(async () => (await readdir(directory)).length === 1);
    assert.ok(a.isClosed());
    assert.equal(await b.locator("input").evaluate(input => input.files[0].text()), "BBBBB");
    await configure("b", "open", Date.now() + 250);
    await waitFor(async () => b.isClosed() && !(await readdir(directory)).length);
    assert.equal(host.host.state.get(PROFILE), session);
  } finally {
    await host.close();
  }
});

test("real chromium: disabled upload target fails cleanly and host stays alive", {
  skip: !enabled, timeout: 40_000,
}, async () => {
  const host = await startRealHost();
  try {
    const fence = `grant-real-1@${Date.now() + 60_000}`;
    const tabID = await openTab(host, `${host.origin}/upload`, fence);
    const snapshot = await host.call("GET", `/v1/profiles/${PROFILE}/tabs/${tabID}/snapshot`);
    assert.equal(snapshot.status, 200);
    const upload = snapshot.body.snapshot.elements.find(element => element.name === "Upload");
    assert.ok(upload, "upload button was not snapshotted");
    const page = pageFor(host, tabID);
    // Snapshot first, then disable the button. A click now waits for the
    // element to become enabled and must not leave the file-chooser timer as an
    // unhandled rejection.
    await page.evaluate(() => { document.getElementById("upload").disabled = true; });
    const started = Date.now();
    const result = await host.call("POST", `/v1/profiles/${PROFILE}/tabs/${tabID}/uploads`, {
      fence, ref: upload.ref,
      files: [{filename: "note.txt", content_base64: Buffer.from("hello").toString("base64")}],
    });
    const elapsed = Date.now() - started;
    assert.equal(result.status, 502);
    assert.equal(result.body.error.code, "browser_upload_failed");
    assert.ok(elapsed >= 4000, `click/chooser timeout was not exercised (${elapsed}ms)`);
    const alive = await host.call("GET", `/v1/profiles/${PROFILE}/tabs`);
    assert.equal(alive.status, 200);
  } finally {
    await host.close();
  }
});

test("real chromium: concurrent typing is serialized to one focused field", {
  skip: !enabled, timeout: 40_000,
}, async () => {
  const host = await startRealHost();
  try {
    const fence = `grant-real-2@${Date.now() + 60_000}`;
    const tabID = await openTab(host, `${host.origin}/two`, fence);
    const snapshot = await host.call("GET", `/v1/profiles/${PROFILE}/tabs/${tabID}/snapshot`);
    const inputs = snapshot.body.snapshot.elements.filter(element => element.role === "textbox");
    assert.equal(inputs.length, 2);
    const page = pageFor(host, tabID);
    for (let round = 0; round < 5; round++) {
      await page.evaluate(() => {
        document.getElementById("alpha").value = "";
        document.getElementById("beta").value = "";
      });
      const sensitiveA = `alpha-secret-${round}`;
      const sensitiveB = `beta-secret-${round}`;
      const [left, right] = await Promise.all([
        host.call("POST", `/v1/profiles/${PROFILE}/tabs/${tabID}/actions`,
          {fence, kind: "type", ref: inputs[0].ref, text: sensitiveA}),
        host.call("POST", `/v1/profiles/${PROFILE}/tabs/${tabID}/actions`,
          {fence, kind: "type", ref: inputs[1].ref, text: sensitiveB}),
      ]);
      assert.equal(left.status, 200);
      assert.equal(right.status, 200);
      const values = await page.evaluate(() => ({
        alpha: document.getElementById("alpha").value,
        beta: document.getElementById("beta").value,
      }));
      assert.equal(values.alpha, sensitiveA, `round ${round}: alpha=${values.alpha}`);
      assert.equal(values.beta, sensitiveB, `round ${round}: beta=${values.beta}`);
    }
  } finally {
    await host.close();
  }
});

test("real chromium: 25 downloads exceed the old 20-file cap and clear removes them", {
  skip: !enabled, timeout: 90_000,
}, async () => {
  const host = await startRealHost();
  try {
    const tabID = await openTab(host, `${host.origin}/downloads`);
    const page = pageFor(host, tabID);
    const downloads = [];
    page.on("download", download => downloads.push(download));

    // Trigger more downloads than the removed 20-file cap. Every download
    // must be accepted and retained.
    for (let index = 1; index <= 25; index++) {
      // Keep the sequential retention test below Chromium's burst limit.
      // The separate concurrent case still exercises simultaneous captures.
      if (index % 8 === 0) await sleep(1100);
      await page.click(`#d${index}`);
    }
    let listed = [];
    for (let attempt = 0; attempt < 200; attempt++) {
      listed = (await host.call("GET", `/v1/profiles/${PROFILE}/downloads`)).body.downloads;
      if (listed.length >= 25) break;
      await sleep(50);
    }
    assert.equal(listed.length, 25, `download list length: ${listed.length}`);
    const session = await host.call("GET", `/v1/profiles/${PROFILE}/session`);
    const directory = join(host.root, ".downloads", PROFILE, session.body.session.id);
    const files = await readdir(directory).catch(() => []);
    assert.equal(files.filter(name => name !== "raw").length, 25, `download directory: ${files.length}`);

    // The Playwright artifact must be gone after the controlled copy exists.
    const first = downloads[0];
    assert.ok(first, "no download event observed");
    await sleep(300);
    const artifact = await first.path().catch(() => "");
    if (artifact) await assert.rejects(access(artifact), "raw download artifact still exists");

    // Clear (the release path) removes copies and cancels in-flight work.
    const cleared = await host.call("DELETE", `/v1/profiles/${PROFILE}/downloads`);
    assert.equal(cleared.status, 200);
    const afterClear = await readdir(directory).catch(() => []);
    assert.deepEqual(afterClear.filter(name => name !== "raw"), []);
    assert.equal((await host.call("GET", `/v1/profiles/${PROFILE}/downloads`)).body.downloads.length, 0);
    assert.equal((await host.call("GET", "/v1/health")).status, 200);
  } finally {
    await host.close();
  }
});

test("real chromium: a download larger than the old 10 MiB cap succeeds", {
  skip: !enabled, timeout: 90_000,
}, async () => {
  const host = await startRealHost();
  try {
    const tabID = await openTab(host, `${host.origin}/blank`);
    const page = pageFor(host, tabID);
    await page.evaluate(() => {
      const anchor = document.createElement("a");
      anchor.id = "huge";
      anchor.href = "/huge";
      anchor.download = "huge.bin";
      anchor.textContent = "huge";
      document.body.appendChild(anchor);
    });
    await page.click("#huge");
    await waitFor(() => {
      const current = downloadStats(host);
      return current.entries === 1 && current.totalBytes >= 40 * 1024 * 1024 && current.inFlight === 0;
    }, 30_000, "large download retained");
    const stats = downloadStats(host);
    assert.ok(stats.totalBytes >= 40 * 1024 * 1024, JSON.stringify(stats));
    const listed = (await host.call("GET", `/v1/profiles/${PROFILE}/downloads`)).body.downloads;
    assert.equal(listed.length, 1, JSON.stringify(listed));
    assert.ok(listed[0].size >= 40 * 1024 * 1024, JSON.stringify(listed));
    const rawDirectory = join(host.root, ".downloads", PROFILE,
      (await host.call("GET", `/v1/profiles/${PROFILE}/session`)).body.session.id, "raw");
    await waitFor(async () => (await readdir(rawDirectory).catch(() => [])).length === 0,
      5_000, "raw artifact cleanup");
    const cleared = await host.call("DELETE", `/v1/profiles/${PROFILE}/downloads`);
    assert.equal(cleared.status, 200);
    await waitFor(() => downloadStats(host).entries === 0, 5_000, "clear");
    assert.equal((await host.call("GET", "/v1/health")).status, 200);
  } finally {
    await host.close();
  }
});

test("real chromium: 25 concurrent downloads are all accepted", {
  skip: !enabled, timeout: 90_000,
}, async () => {
  const slowServers = [];
  for (let index = 0; index < 25; index++) slowServers.push(await slowServer());
  const host = await startRealHost();
  try {
    const tabID = await openTab(host, `${host.origin}/blank`);
    const page = pageFor(host, tabID);
    const ports = slowServers.map(server => server.address().port);
    await page.evaluate(ports => {
      document.body.innerHTML = ports.map((port, index) =>
        `<a id="s${index}" href="http://127.0.0.1:${port}/slow" download>s${index}</a>`).join("");
    }, ports);
    for (let index = 0; index < 25; index++) await page.click(`#s${index}`);
    await waitFor(() => {
      const current = downloadStats(host);
      return current.entries === 25 && current.inFlight === 25;
    }, 15_000, "all 25 concurrent downloads accepted");
    const stats = downloadStats(host);
    console.log("concurrent download stats:", JSON.stringify(stats));
    assert.equal(stats.entries, 25, JSON.stringify(stats));
    assert.equal(stats.inFlight, 25, JSON.stringify(stats));
    const session = await host.call("GET", `/v1/profiles/${PROFILE}/session`);
    const rawDirectory = join(host.root, ".downloads", PROFILE, session.body.session.id, "raw");
    const cleared = await host.call("DELETE", `/v1/profiles/${PROFILE}/downloads`);
    assert.equal(cleared.status, 200);
    await waitFor(() => downloadStats(host).entries === 0 && downloadStats(host).inFlight === 0,
      5_000, "clear");
    await waitFor(async () => (await readdir(rawDirectory).catch(() => [])).length === 0,
      5_000, "raw directory cleanup");
    assert.deepEqual(await readdir(rawDirectory).catch(() => []), [], "raw directory is not empty");
    assert.equal((await host.call("GET", "/v1/health")).status, 200);
  } finally {
    await host.close();
    for (const server of slowServers) {
      server.closeAllConnections?.();
      await new Promise(resolve => server.close(resolve));
    }
  }
});

test("real chromium: downloads stay available until release clear", {
  skip: !enabled, timeout: 40_000,
}, async () => {
  const host = await startRealHost();
  try {
    const tabID = await openTab(host, `${host.origin}/downloads`);
    const page = pageFor(host, tabID);
    await page.click("#d1");
    let listed = [];
    for (let attempt = 0; attempt < 100; attempt++) {
      listed = (await host.call("GET", `/v1/profiles/${PROFILE}/downloads`)).body.downloads;
      if (listed.length > 0) break;
      await sleep(20);
    }
    assert.ok(listed.length > 0, "download did not arrive");
    await sleep(1500);
    const retained = await host.call("GET", `/v1/profiles/${PROFILE}/downloads`);
    assert.equal(retained.body.downloads.length, 1, "a download must not expire on a timer");
    const cleared = await host.call("DELETE", `/v1/profiles/${PROFILE}/downloads`);
    assert.equal(cleared.status, 200);
    assert.deepEqual((await host.call("GET", `/v1/profiles/${PROFILE}/downloads`)).body.downloads, []);
    assert.equal((await host.call("GET", "/v1/health")).status, 200);
  } finally {
    await host.close();
  }
});

const profilePath = "/v1/profiles/" + PROFILE;

async function openAutoWindow(host, name) {
  const opened = await host.call("POST", profilePath + "/session", {browser_kind: kind, auto_open: true});
  assert.equal(opened.status, 200);
  const session = host.host.state.get(PROFILE);
  assert.equal(session.displayMode, headed ? "headed" : "headless");
  assert.equal(session.context.pages().length, 0, "no native placeholder at launch");
  const request = {session_id: session.id, grant_id: "browser_grant_" + name, task_id: name};
  const result = await host.call("POST", profilePath + "/windows", {
    ...request, action: "open", expected_fence: "", expires_at: 0,
  });
  assert.equal(result.status, 200);
  const session_id = session.id + "#" + request.grant_id;
  const scope = session.windows.get(session_id);
  const fence = request.grant_id + "|" + (Date.now() + 60000);
  const release = () => host.call("POST", profilePath + "/windows", {...request, action: "release"});
  const closeTab = id => host.call("DELETE", profilePath + "/tabs/" + id +
    "?session_id=" + encodeURIComponent(session_id) + "&fence=" + encodeURIComponent(fence));
  const openTab = url => host.call("POST", profilePath + "/tabs", {url, session_id, fence});
  return {session, scope, release, closeTab, openTab};
}

async function actualWindows(context) {
  const ids = new Set();
  for (const page of context.pages()) {
    const client = await context.newCDPSession(page);
    try {
      ids.add((await client.send("Browser.getWindowForTarget")).windowId);
    } finally {
      await client.detach();
    }
  }
  return ids;
}

async function assertDrained(host, session) {
  assert.equal(host.host.state.get(PROFILE), null);
  assert.equal(session.context.pages().length, 0);
  const names = await readdir(join(host.root, PROFILE));
  assert.equal(names.includes(".aha2-host.lock"), false);
  assert.equal(names.includes("SingletonLock"), false);
}

test("real chromium: auto-open leaves no native window after last close, release or interruption", {
  skip: !enabled, timeout: 60_000,
}, async () => {
  const host = await startRealHost();
  try {
    let previous;
    for (const mode of ["last", "release", "interrupt", "again"]) {
      const task = await openAutoWindow(host, mode);
      const {session, scope} = task;
      const {context} = session;
      const [start] = scope.tabs.values();
      assert.equal(context.pages().length, 1);
      assert.equal(context.pages()[0], start.page);
      if (previous) {
        assert.notEqual(previous.session.id, session.id);
        assert.notEqual((await previous.release()).status, 200);
        assert.equal(start.page.isClosed(), false);
      }
      const opened = await task.openTab(host.origin + "/blank");
      assert.equal(opened.status, 201);
      assert.equal(context.pages().length, 2);
      assert.deepEqual(await actualWindows(context), new Set([scope.window.windowId]));
      const closed = context.waitForEvent("close");
      if (mode === "last") {
        assert.equal((await task.closeTab(opened.body.tab.id)).status, 200);
        assert.deepEqual(context.pages(), [start.page]);
        assert.equal((await task.closeTab(start.id)).status, 200);
      } else if (mode === "release") {
        const sibling = {session_id: session.id, grant_id: "browser_grant_b", task_id: "b"};
        const configure = action => host.call("POST", profilePath + "/windows", {
          ...sibling, action, expected_fence: "shared", expires_at: 0,
        });
        assert.equal((await configure("open")).status, 200);
        assert.equal((await actualWindows(context)).size, 2);
        const other = session.windows.get(session.id + "#" + sibling.grant_id);
        const [tab] = other.tabs.values();
        assert.equal((await task.release()).status, 200);
        assert.deepEqual(context.pages(), [tab.page]);
        assert.equal(await tab.page.locator("h1").textContent(), "AHA 内置浏览器");
        assert.equal((await configure("release")).status, 200);
      } else if (mode === "interrupt") {
        await context.close();
        await waitFor(async () => !(await readdir(join(host.root, PROFILE))).includes(".aha2-host.lock"));
      } else {
        assert.equal((await task.release()).status, 200);
      }
      await closed;
      await assertDrained(host, session);
      previous = task;
    }
  } finally {
    await host.close();
  }
});

test("real chromium: auto-open preserves native blanks and a page navigated back to blank", {
  skip: !enabled, timeout: 40_000,
}, async () => {
  const host = await startRealHost();
  try {
    const {session, release} = await openAutoWindow(host, "native");
    const {context} = session;
    const native = await context.newPage();
    const used = await context.newPage();
    await used.goto(host.origin + "/two");
    await used.goto("about:blank");
    assert.equal((await release()).status, 200);
    assert.equal((await release()).status, 200);
    assert.equal(host.host.state.get(PROFILE), session);
    assert.deepEqual(new Set(context.pages()), new Set([native, used]));
    await used.goto(host.origin + "/two");
    await used.fill("#alpha", "owner");
    assert.equal(await used.inputValue("#alpha"), "owner");
    assert.equal(native.url(), "about:blank");
    await used.close();
    const closed = context.waitForEvent("close");
    await native.close();
    await closed;
    await waitFor(async () => !(await readdir(join(host.root, PROFILE))).includes(".aha2-host.lock"));
    await assertDrained(host, session);
  } finally {
    await host.close();
  }
});

test("real chromium: shared windows isolate two grants and the owner across focus and release", {
  skip: !enabled, timeout: 45_000,
}, async () => {
  const host = await startRealHost();
  const prefix = `/v1/profiles/${PROFILE}`;
  try {
    const ownerID = await openTab(host, host.origin + "/two");
    const owner = pageFor(host, ownerID);
    const session = host.host.state.get(PROFILE);
    assert.equal(session.displayMode, headed ? "headed" : "headless");
    const original = session.context.pages().find(page => page.url() === "about:blank");
    assert.ok(original);
    const reused = await host.call("POST", prefix + "/session", {browser_kind: kind, auto_open: true});
    assert.equal(reused.body.session.id, session.id);
    const configure = (name, action, expires_at = 0) => host.call("POST", prefix + "/windows", {
      session_id: session.id, grant_id: "browser_grant_" + name, task_id: name, action,
      expected_fence: session.fence, expires_at,
    });
    const api = name => {
      const session_id = session.id + "#browser_grant_" + name;
      const fence = "browser_grant_" + name + "|" + (Date.now() + 60000);
      const call = (method, path, body) => host.call(method,
        prefix + path + "?session_id=" + encodeURIComponent(session_id) + "&fence=" + encodeURIComponent(fence),
        body && {...body, session_id, fence});
      return {scope: session.windows.get(session_id), call,
        list: async () => (await call("GET", "/tabs")).body.tabs};
    };
    assert.equal((await configure("a", "open")).status, 200);
    assert.equal((await configure("b", "open")).status, 200);
    const a = api("a"), b = api("b");
    const cdp = await session.context.newCDPSession(owner);
    const {windowId} = await cdp.send("Browser.getWindowForTarget");
    await cdp.detach();
    assert.equal(new Set([windowId, a.scope.window.windowId, b.scope.window.windowId]).size, 3);
    assert.equal((await host.call("GET", prefix + "/tabs")).status, 409);
    assert.equal((await host.call("POST", prefix + "/fence", {expected_fence: "shared", fence: "other"})).status, 409);
    await owner.bringToFront();
    await owner.fill("#alpha", "owner");
    await owner.evaluate(() => localStorage.setItem("synthetic", "same-profile"));
    const open = async client => {
      const result = await client.call("POST", "/tabs", {url: host.origin + "/two"});
      assert.equal(result.status, 201);
      return result.body.tab.id;
    };
    const [left, right] = await Promise.all([open(a), open(b)]);
    const pageA = a.scope.tabs.get(left).page, pageB = b.scope.tabs.get(right).page;
    for (const [client, id, page, text] of [[a, left, pageA, "first"], [b, right, pageB, "second"]]) {
      assert.equal(await page.evaluate(() => localStorage.getItem("synthetic")), "same-profile");
      const snapshot = await client.call("GET", "/tabs/" + id + "/snapshot");
      const ref = snapshot.body.snapshot.elements.find(item => item.role === "textbox").ref;
      await owner.bringToFront();
      assert.equal((await client.call("POST", "/tabs/" + id + "/actions", {kind: "type", ref, text})).status, 200);
      assert.equal(await page.inputValue("#alpha"), text);
    }
    assert.equal(await owner.inputValue("#alpha"), "owner");
    for (const foreign of [right, ownerID]) {
      assert.equal((await host.stream(a.scope, foreign, "wrong-window")).status, 404);
      for (const suffix of ["/snapshot", "/frame"]) assert.equal((await a.call("GET", "/tabs/" + foreign + suffix)).status, 404);
      for (const suffix of ["/activate", "/navigate", "/uploads", "/actions"]) {
        assert.equal((await a.call("POST", "/tabs/" + foreign + suffix, {})).status, 404);
      }
      assert.equal((await a.call("DELETE", "/tabs/" + foreign)).status, 404);
    }
    await pageA.bringToFront();
    const live = await host.stream(a.scope, left, "left-view");
    assert.equal(live.status, 200);
    const reader = live.body.getReader();
    assert.equal((await reader.read()).done, false);
    const size = await pageA.evaluate(() => ({width: innerWidth, height: innerHeight}));
    const action = {kind:"click", view_id:"left-view", x:30, y:15, ...size};
    assert.equal((await b.call("POST", "/tabs/" + right + "/actions", action)).status, 409);
    assert.equal((await a.call("POST", "/tabs/" + left + "/actions", {...action, width:size.width+1})).status, 400);
    await owner.bringToFront();
    assert.equal((await a.call("POST", "/tabs/" + left + "/actions", action)).status, 200);
    // Keep two grant-bound live views. Opening another tab in A must
    // invalidate only A's old stream, even if both tabs report visible.
    const sibling = await host.stream(b.scope, right, "right-view");
    assert.equal(sibling.status, 200);
    const siblingReader = sibling.body.getReader();
    assert.equal((await siblingReader.read()).done, false);
    const next = await open(a);
    const nextPage = a.scope.tabs.get(next).page;
    await waitFor(() => !a.scope.tabs.get(left).view, 5000, "old A view detached");
    assert.equal(a.scope.activeTabId, next);
    assert.equal((await a.call("GET", "/tabs/" + left + "/frame")).status, 409);
    assert.equal((await a.call("POST", "/tabs/" + left + "/actions", action)).status, 409);
    assert.equal((await a.call("POST", "/tabs/" + left + "/actions", {...action,view_id:""})).status, 400);
    const current = await host.stream(a.scope, next, "next-view");
    assert.equal(current.status, 200);
    const currentReader = current.body.getReader();
    assert.equal((await currentReader.read()).done, false);
    for (const [client, target, page, view_id] of [
      [a, next, nextPage, "next-view"], [b, right, pageB, "right-view"],
    ]) {
      const dimensions = await page.evaluate(() => {
        window.presses = 0;
        document.addEventListener("click", () => window.presses++);
        return {width:innerWidth,height:innerHeight};
      });
      assert.equal((await client.call("POST", "/tabs/" + target + "/actions", {
        ...action, ...dimensions, view_id,
      })).status, 200);
      assert.equal(await page.evaluate(() => window.presses), 1);
    }
    await Promise.all([reader.cancel(), siblingReader.cancel(), currentReader.cancel()]);
    assert.equal((await a.call("DELETE", "/tabs/" + next)).status, 200);
    assert.equal((await a.call("POST", "/tabs/" + left + "/activate", {})).status, 200);
    await pageA.bringToFront();
    const frame = await a.call("GET", "/tabs/" + left + "/frame");
    assert.equal(frame.status, 200);
    assert.equal(frame.body.readUInt16BE(0), 0xffd8);
    await pageA.evaluate(() => {
      const input = document.createElement("input");
      input.type = "file";
      input.id = "upload-only-a";
      input.setAttribute("aria-label", "Choose file");
      document.body.append(input);
    });
    const capture = await a.call("GET", "/tabs/" + left + "/snapshot");
    const ref = capture.body.snapshot.elements.find(item => item.name === "Choose file").ref;
    const upload = await a.call("POST", "/tabs/" + left + "/uploads", {
      ref, files: [{filename: "local.txt", content_base64: Buffer.from("fixture").toString("base64")}],
    });
    assert.equal(upload.status, 200);
    assert.equal(await pageA.locator("#upload-only-a").evaluate(input => input.files.length), 1);
    // An unowned native page is not claimed, even with this task in front.
    const native = await session.context.newPage();
    await native.goto(host.origin + "/blank");
    assert.equal((await a.list()).length, 2);
    assert.equal((await b.list()).length, 2);
    const popup = pageA.waitForEvent("popup");
    await pageA.evaluate(() => { window.open("/downloads", "_blank"); });
    const child = await popup;
    await child.waitForLoadState();
    for (let i = 0; i < 50 && (await a.list()).length < 3; i++) await child.waitForTimeout(20);
    assert.equal((await a.list()).length, 3);
    assert.equal((await b.list()).length, 2);
    await child.click("#d1");
    let downloads = [];
    for (let i = 0; i < 50 && !downloads.length; i++) {
      await child.waitForTimeout(30);
      downloads = (await a.call("GET", "/downloads")).body.downloads;
    }
    assert.equal(downloads.length, 1);
    assert.deepEqual((await b.call("GET", "/downloads")).body.downloads, []);
    assert.equal((await b.call("GET", "/downloads/" + downloads[0].id)).status, 404);
    assert.equal((await configure("a", "release")).status, 200);
    assert.equal(native.isClosed(), false);
    assert.equal(pageA.isClosed(), true);
    assert.equal(child.isClosed(), true);
    assert.equal((await a.call("GET", "/tabs")).status, 409);
    assert.equal((await b.call("POST", "/tabs/" + right + "/navigate", {url: host.origin + "/blank"})).status, 200);
    assert.equal(await owner.inputValue("#alpha"), "owner");
    for (const tab of [...b.scope.tabs.values()]) await tab.page.close();
    for (let i = 0; i < 50 && session.windows.size; i++) await owner.waitForTimeout(20);
    assert.equal(session.windows.size, 0);
    assert.equal((await configure("c", "open", Date.now() + 1200)).status, 200);
    for (let i = 0; i < 100 && session.windows.size; i++) await owner.waitForTimeout(30);
    assert.equal(session.windows.size, 0);
    assert.equal(owner.isClosed(), false);
    assert.deepEqual(new Set(session.context.pages()), new Set([original, native, owner]));
  } finally {
    await host.close();
  }
});

test("real chromium: reject partial mouse gestures and detach on disconnect, tab switch and revocation", {
  skip: !enabled, timeout: 45_000,
}, async () => {
  const host = await startRealHost();
  const prefix = `/v1/profiles/${PROFILE}`;
  try {
    const id = await openTab(host, host.origin + "/blank");
    const session = host.host.state.get(PROFILE);
    assert.equal(session.displayMode, headed ? "headed" : "headless");
    const tab = session.tabs.get(id);
    const page = tab.page;
    const grant = "browser_grant_cancel";
    const fence = grant + "|" + (Date.now() + 60000);
    assert.equal((await host.call("POST", prefix + "/fence", {expected_fence:"", fence:grant})).status, 200);
    const path = prefix + "/tabs/" + id;
    for (const reason of ["disconnect", "switch", "revoke"]) {
      await page.evaluate(() => {
        document.body.innerHTML = '<button style="position:fixed;inset:0">Test</button>';
        const b = document.querySelector("button");
        window.events = [];
        b.onpointerdown = e => { b.setPointerCapture(e.pointerId); events.push("down"); };
        b.onpointerup = () => events.push("up");
        b.onclick = () => events.push("click");
        b.onauxclick = () => events.push("auxclick");
      });
      const stream = await host.stream({id:session.id, grant}, id, reason);
      assert.equal(stream.status, 200);
      const reader = stream.body.getReader();
      assert.equal((await reader.read()).done, false);
      const size = await page.evaluate(() => ({width: innerWidth, height: innerHeight}));
      const action = {view_id:reason, fence, ...size, x:70, y:70, kind:"down"};
      for (const kind of ["down", "down2", "move", "up"]) {
        assert.equal((await host.call("POST", path + "/actions", {...action, kind})).status, 400);
      }
      assert.deepEqual(await page.evaluate(() => events), []);
      if (reason === "disconnect") {
        await reader.cancel();
      } else if (reason === "switch") {
        assert.equal((await host.call("POST", prefix + "/tabs", {url:host.origin + "/blank?other", fence})).status, 201);
      } else {
        assert.equal((await host.call("POST", prefix + "/fence", {expected_fence:grant, fence:""})).status, 200);
      }
      await waitFor(() => !tab.view, 5000, "cancelled view detached");
      if (reason === "switch") {
        assert.equal((await host.call("POST", path + "/activate", {fence})).status, 200);
      }
      assert.deepEqual(await page.evaluate(() => {
        const button = document.querySelector("button");
        return [events, button.hasPointerCapture(1), button.matches(":active")];
      }), [[],false,false], reason);
      await page.mouse.click(70,70);
      assert.deepEqual(await page.evaluate(() => events), ["down","up","click"], reason);
    }
  } finally {
    await host.close();
  }
});
