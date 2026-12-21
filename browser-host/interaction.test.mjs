import test from "node:test";
import assert from "node:assert/strict";
import {mkdir, mkdtemp, readFile, readdir, stat, symlink, writeFile} from "node:fs/promises";
import {tmpdir} from "node:os";
import {dirname, join} from "node:path";
import {createHostServer} from "./server.mjs";
import {createDownloadStore} from "./downloads.mjs";
import {MAX_ACTION_TEXT_BYTES, captureElements, normalizeAction} from "./interact.mjs";

const futureFence = id => `${id}@${Date.now() + 60_000}`;

async function startHost({root: existingRoot, elements = [], cookieList = [], downloadBody = "download-body", downloadOptions = null} = {}) {
  const root = existingRoot ?? await mkdtemp(join(tmpdir(), "aha2-browser-interaction-"));
  const calls = {actions: [], uploads: [], addedCookies: [], cookieURLs: null, chooserFiles: null, screenshotOptions: null};
  const listeners = {};
  let currentURL = "https://example.com/login";
  const fixtureElements = elements.length
    ? elements
    : [
      {role: "textbox", name: "Email", bounds: {x: 10, y: 20, width: 200, height: 30}, actions: ["click", "type"], fileInput: false},
      {role: "textbox", name: "Password", bounds: {x: 10, y: 60, width: 200, height: 30}, actions: ["click", "type"], fileInput: false},
      {role: "button", name: "Sign in", bounds: {x: 10, y: 100, width: 90, height: 30}, actions: ["click", "double_click"], fileInput: false},
      {role: "button", name: "Upload", bounds: {x: 10, y: 140, width: 90, height: 30}, actions: ["click", "double_click"], fileInput: true},
    ];
  const entryFor = ref => fixtureElements[Number(String(ref).split("-")[1]) - 1] || null;
  const locatorFor = selector => {
    const ref = /data-aha2-ref="([^"]+)"/.exec(String(selector))?.[1] || "";
    const entry = entryFor(ref);
    const locator = {
      first() { return locator; },
      waitFor: async () => { if (!entry) throw new Error("not attached"); },
      count: async () => (entry ? 1 : 0),
      evaluate: async () => Boolean(entry && entry.fileInput),
      click: async options => {
        calls.actions.push({kind: "click", ref, button: options?.button || "left"});
        if (entry && entry.clickError) throw entry.clickError;
        if (entry && entry.opensChooser && typeof listeners.filechooser === "function") {
          listeners.filechooser(chooser);
        }
      },
      dblclick: async () => { calls.actions.push({kind: "double_click", ref}); },
      hover: async () => { calls.actions.push({kind: "hover", ref}); },
      setInputFiles: async files => { calls.uploads.push({ref, files}); },
    };
    return locator;
  };
  const chooser = {
    setFiles: async files => { calls.chooserFiles = files; },
  };
  const page = {
    closed: 0,
    url: () => currentURL,
    title: async () => "Login",
    goto: async target => { currentURL = target; },
    close: async () => { page.closed++; },
    bringToFront: async () => {},
    isClosed: () => false,
    on: (event, fn) => { listeners[event] = fn; },
    once: (event, fn) => { listeners[event] = fn; },
    removeListener: event => { delete listeners[event]; },
    screenshot: async options => {
      calls.screenshotOptions = options || null;
      return Buffer.from([0xff, 0xd8, 0xff, 0xd9]);
    },
    evaluate: async (fn, arg) => {
      if (typeof arg === "number") return "page text";
      if (arg && typeof arg === "object" && typeof arg.max === "number") {
        return fixtureElements.map((element, index) => ({
          ref: `${arg.prefix}${index + 1}`,
          role: element.role, name: element.name, bounds: element.bounds, actions: element.actions,
        }));
      }
      if (String(fn).includes("visibilityState")) return "visible";
      return {width: 1280, height: 800};
    },
    locator: locatorFor,
    mouse: {
      click: async (x, y, options = {}) => { calls.actions.push({kind: "mouse-click", x, y, button: options.button || "left"}); },
      dblclick: async (x, y) => { calls.actions.push({kind: "mouse-double-click", x, y}); },
      move: async (x, y) => { calls.actions.push({kind: "mouse-move", x, y}); },
      down: async () => { calls.actions.push({kind: "mouse-down"}); },
      up: async () => { calls.actions.push({kind: "mouse-up"}); },
      wheel: async (deltaX, deltaY) => { calls.actions.push({kind: "wheel", deltaX, deltaY}); },
    },
    keyboard: {
      insertText: async text => { calls.actions.push({kind: "insert", text}); },
      type: async text => { calls.actions.push({kind: "type", text}); },
      press: async keys => { calls.actions.push({kind: "press", keys}); },
    },
    waitForEvent: async event => {
      if (event !== "filechooser") throw new Error(`unexpected event ${event}`);
      return new Promise(resolve => {
        listeners.filechooser = resolve;
      });
    },
  };
  const context = {
    on: () => {},
    pages: () => [page],
    newPage: async () => page,
    close: async () => {},
    cookies: async urls => { calls.cookieURLs = urls || null; return cookieList; },
    addCookies: async cookies => { calls.addedCookies.push(...cookies); },
  };
  const chromium = {launchPersistentContext: async () => context};
  const host = createHostServer({
    root, token: "test-token", hostID: "test-host", chromium,
    displayAvailable: () => true,
    browserExecutable: kind => kind === "edge" ? "C:\\Program Files\\msedge.exe" : "",
    downloadOptions,
  });
  await new Promise(resolve => host.server.listen(0, "127.0.0.1", resolve));
  const base = `http://127.0.0.1:${host.server.address().port}`;
  const call = async (method, path, body) => {
    const response = await fetch(base + path, {
      method,
      headers: {"Authorization": "Bearer test-token", "Content-Type": "application/json"},
      body: body === undefined ? undefined : JSON.stringify(body),
    });
    const payload = await response.json();
    return {status: response.status, body: payload, headers: response.headers};
  };
  const raw = async path => {
    const response = await fetch(base + path, {headers: {"Authorization": "Bearer test-token"}});
    return {status: response.status, headers: response.headers, body: Buffer.from(await response.arrayBuffer())};
  };
  const close = async () => {
    await host.shutdown();
    await new Promise(resolve => host.server.close(resolve));
  };
  return {root, host, calls, listeners, downloadBody, page, fixtureElements, chooser, call, raw, close};
}

async function openSession(host, fence = "") {
  const opened = await host.call("POST", "/v1/profiles/browser_profile_1/session", {browser_kind: "edge"});
  assert.equal(opened.status, 200);
  if (fence) {
    const fenced = await host.call("POST", "/v1/profiles/browser_profile_1/fence", {expected_fence: "", fence});
    assert.equal(fenced.status, 200);
  }
  const tabs = await host.call("GET", "/v1/profiles/browser_profile_1/tabs");
  assert.equal(tabs.status, 200);
  return tabs.body.tabs[0].id;
}

test("structured snapshot returns bounded element refs without values", async () => {
  const host = await startHost();
  try {
    const tabID = await openSession(host);
    const snapshot = await host.call("GET", `/v1/profiles/browser_profile_1/tabs/${tabID}/snapshot`);
    assert.equal(snapshot.status, 200);
    assert.equal(snapshot.body.snapshot.text, "page text");
    assert.equal(snapshot.body.snapshot.elements.length, 4);
    assert.equal(snapshot.body.snapshot.elements[0].ref, "e1-1");
    assert.equal(snapshot.body.snapshot.elements[0].role, "textbox");
    assert.equal(snapshot.body.snapshot.elements[0].name, "Email");
    // No input value, cookie or HTML source is part of an element.
    assert.deepEqual(Object.keys(snapshot.body.snapshot.elements[0]).sort(),
      ["actions", "bounds", "name", "ref", "role"]);
    const again = await host.call("GET", `/v1/profiles/browser_profile_1/tabs/${tabID}/snapshot`);
    assert.equal(again.body.snapshot.elements[0].ref, "e2-1");
  } finally {
    await host.close();
  }
});

test("page actions run through the fence and reject stale refs", async () => {
  const host = await startHost();
  try {
    const fence = futureFence("grant-1");
    const tabID = await openSession(host, fence);
    await host.call("GET", `/v1/profiles/browser_profile_1/tabs/${tabID}/snapshot`);

    let result = await host.call("POST", `/v1/profiles/browser_profile_1/tabs/${tabID}/actions`,
      {session_id: "", fence, kind: "click", ref: "e1-1"});
    assert.equal(result.status, 200);
    assert.equal(result.body.action.kind, "click");
    result = await host.call("POST", `/v1/profiles/browser_profile_1/tabs/${tabID}/actions`,
      {fence, kind: "type", ref: "e1-2", text: "owner-secret"});
    assert.equal(result.status, 200);
    result = await host.call("POST", `/v1/profiles/browser_profile_1/tabs/${tabID}/actions`,
      {fence, kind: "key", keys: ["CTRL", "L"]});
    assert.equal(result.status, 200);
    result = await host.call("POST", `/v1/profiles/browser_profile_1/tabs/${tabID}/actions`,
      {fence, kind: "scroll", delta_y: 400});
    assert.equal(result.status, 200);
    assert.ok(host.calls.actions.some(call => call.kind === "type" && call.text === "owner-secret"));
    assert.ok(host.calls.actions.some(call => call.kind === "press" && call.keys === "Control+L"));
    assert.ok(host.calls.actions.some(call => call.kind === "wheel" && call.deltaY === 400));

    // A newer snapshot advances the generation; the old ref is stale.
    await host.call("GET", `/v1/profiles/browser_profile_1/tabs/${tabID}/snapshot`);
    result = await host.call("POST", `/v1/profiles/browser_profile_1/tabs/${tabID}/actions`,
      {fence, kind: "click", ref: "e1-1"});
    assert.equal(result.status, 409);
    assert.equal(result.body.error.code, "browser_element_stale");

    result = await host.call("POST", `/v1/profiles/browser_profile_1/tabs/${tabID}/actions`,
      {fence, kind: "click", ref: "e2-99"});
    assert.equal(result.status, 404);
    assert.equal(result.body.error.code, "browser_element_not_found");

    result = await host.call("POST", `/v1/profiles/browser_profile_1/tabs/${tabID}/actions`,
      {fence, kind: "type", ref: "e2-1", text: "x".repeat(MAX_ACTION_TEXT_BYTES + 1)});
    assert.equal(result.status, 400);
    assert.equal(result.body.error.code, "browser_action_invalid");
    // The typed payload never appears in an error body.
    result = await host.call("POST", `/v1/profiles/browser_profile_1/tabs/${tabID}/actions`,
      {fence: "stale@1", kind: "type", ref: "e2-1", text: "must-not-leak"});
    assert.equal(result.status, 409);
    assert.doesNotMatch(JSON.stringify(result.body), /must-not-leak/);
  } finally {
    await host.close();
  }
});

test("owner action kinds type at the current focus, right-click and drag", async () => {
  const host = await startHost();
  try {
    const fence = futureFence("grant-owner");
    const tabID = await openSession(host, fence);
    const url = `/v1/profiles/browser_profile_1/tabs/${tabID}/actions`;

    // text never clicks a target: the Owner's preceding click owns the focus.
    const beforeText = host.calls.actions.length;
    let result = await host.call("POST", url, {fence, kind: "text", text: "你好, owner"});
    assert.equal(result.status, 200);
    assert.equal(result.body.action.kind, "text");
    assert.equal(host.calls.actions.length, beforeText + 1);
    assert.equal(host.calls.actions[beforeText].kind, "insert");
    assert.equal(host.calls.actions[beforeText].text, "你好, owner");

    result = await host.call("POST", url, {fence, kind: "context_click", x: 120, y: 80});
    assert.equal(result.status, 200);
    assert.ok(host.calls.actions.some(call => call.kind === "mouse-click" && call.button === "right"
      && call.x === 120 && call.y === 80));

    result = await host.call("POST", url, {fence, kind: "drag", x: 10, y: 20, to_x: 210, to_y: 120});
    assert.equal(result.status, 200);
    assert.equal(result.body.action.to_x, 210);
    const dragKinds = host.calls.actions.map(call => call.kind);
    const down = dragKinds.lastIndexOf("mouse-down");
    assert.ok(down > 0 && dragKinds[down + 1] === "mouse-move" && dragKinds.includes("mouse-up"),
      `drag sequence=${dragKinds.join(",")}`);

    // Malformed owner actions fail before any page side effect.
    result = await host.call("POST", url, {fence, kind: "text", text: "x", x: 1, y: 2});
    assert.equal(result.status, 400);
    result = await host.call("POST", url, {fence, kind: "context_click"});
    assert.equal(result.status, 400);
    result = await host.call("POST", url, {fence, kind: "drag", x: 1, y: 2});
    assert.equal(result.status, 400);
    result = await host.call("POST", url, {fence, kind: "drag", x: 1, y: 2, to_x: -1, to_y: 5});
    assert.equal(result.status, 400);
    result = await host.call("POST", url, {fence, kind: "click", x: 1, y: 2, to_x: 3, to_y: 4});
    assert.equal(result.status, 400);
    result = await host.call("POST", url, {fence, kind: "key", keys: ["Control", "/"]});
    assert.equal(result.status, 200);
    assert.ok(host.calls.actions.some(call => call.kind === "press" && call.keys === "Control+/"));
  } finally {
    await host.close();
  }
});

test("frame carries the CSS viewport that belongs to the image", async () => {
  const host = await startHost();
  try {
    const tabID = await openSession(host);
    const first = await host.raw(`/v1/profiles/browser_profile_1/tabs/${tabID}/frame`);
    assert.equal(first.status, 200);
    assert.equal(first.headers.get("x-aha2-viewport-width"), "1280");
    assert.equal(first.headers.get("x-aha2-viewport-height"), "800");
    assert.equal(first.headers.get("x-aha2-second-click"), "1");
    assert.equal(first.headers.get("x-aha2-frame-cached"), "0");
    // CSS-scale screenshots keep image pixels equal to CSS pixels on a DPR≠1
    // display; the viewport headers still drive the Web mapping.
    assert.equal(host.calls.screenshotOptions?.scale, "css");
    // A throttled cached frame must describe the same viewport as its image.
    const cached = await host.raw(`/v1/profiles/browser_profile_1/tabs/${tabID}/frame`);
    assert.equal(cached.status, 200);
    assert.equal(cached.headers.get("x-aha2-second-click"), "1");
    assert.equal(cached.headers.get("x-aha2-frame-cached"), "1");
    assert.equal(cached.headers.get("x-aha2-viewport-width"), "1280");
    assert.equal(cached.headers.get("x-aha2-viewport-height"), "800");
  } finally {
    await host.close();
  }
});

test("upload sends bytes to a file input or a file chooser without a host path", async () => {
  const host = await startHost();
  try {
    const fence = futureFence("grant-1");
    const tabID = await openSession(host, fence);
    await host.call("GET", `/v1/profiles/browser_profile_1/tabs/${tabID}/snapshot`);

    let result = await host.call("POST", `/v1/profiles/browser_profile_1/tabs/${tabID}/uploads`,
      {fence, ref: "e1-4", files: [{filename: "note.txt", content_base64: Buffer.from("hello").toString("base64")}]});
    assert.equal(result.status, 200);
    assert.equal(result.body.upload.file_count, 1);
    assert.equal(host.calls.uploads.length, 1);
    assert.equal(host.calls.uploads[0].files[0].name, "note.txt");
    assert.equal(host.calls.uploads[0].files[0].buffer.toString(), "hello");

    result = await host.call("POST", `/v1/profiles/browser_profile_1/tabs/${tabID}/uploads`,
      {fence, ref: "e1-4", files: [{filename: "../escape.txt", content_base64: "YQ=="}]});
    assert.equal(result.status, 400);
    assert.equal(result.body.error.code, "browser_upload_invalid");

    result = await host.call("POST", `/v1/profiles/browser_profile_1/tabs/${tabID}/uploads`,
      {fence, files: [{filename: "note.txt", content_base64: "YQ=="}]});
    assert.equal(result.status, 400);
    assert.equal(result.body.error.code, "browser_upload_invalid");
  } finally {
    await host.close();
  }
});

test("captured downloads list, fetch raw bytes, reject traversal and clear", async () => {
  const host = await startHost({downloadBody: "download-body"});
  try {
    const tabID = await openSession(host);
    let deleted = 0;
    let canceled = 0;
    const download = {
      suggestedFilename: () => "report.csv",
      createReadStream: async () => {
        const {Readable} = await import("node:stream");
        return Readable.from([Buffer.from(host.downloadBody)]);
      },
      cancel: async () => { canceled++; },
      delete: async () => { deleted++; },
    };
    host.listeners.download(download);
    let listed = {body: {downloads: []}};
    for (let attempt = 0; attempt < 50; attempt++) {
      listed = await host.call("GET", "/v1/profiles/browser_profile_1/downloads");
      if (listed.body.downloads.length) break;
      await new Promise(resolve => setTimeout(resolve, 10));
    }
    assert.equal(listed.status, 200);
    assert.equal(listed.body.downloads.length, 1);
    assert.equal(listed.body.downloads[0].filename, "report.csv");
    const id = listed.body.downloads[0].id;
    assert.match(id, /^download-[a-f0-9]{24}$/);

    const fetched = await host.raw(`/v1/profiles/browser_profile_1/downloads/${id}`);
    assert.equal(fetched.status, 200);
    assert.equal(fetched.body.toString(), "download-body");
    assert.equal(decodeURIComponent(fetched.headers.get("x-aha2-download-filename")), "report.csv");
    // The raw Playwright artifact is removed after the controlled copy exists.
    assert.ok(deleted >= 1, "download artifact was not deleted");
    assert.equal(canceled, 0);

    // A new lease fence cannot see the previous holder's download.
    const fenced = await host.call("POST", "/v1/profiles/browser_profile_1/fence",
      {expected_fence: "", fence: futureFence("grant-next")});
    assert.equal(fenced.status, 200);
    const hidden = await host.call("GET", "/v1/profiles/browser_profile_1/downloads");
    assert.deepEqual(hidden.body.downloads, []);
    const hiddenFetch = await host.raw(`/v1/profiles/browser_profile_1/downloads/${id}`);
    assert.equal(hiddenFetch.status, 404);

    for (const bad of ["../../etc/passwd", "download/../../x", "not-a-download"]) {
      const denied = await host.raw(`/v1/profiles/browser_profile_1/downloads/${encodeURIComponent(bad)}`);
      assert.equal(denied.status, 404);
    }
    const cleared = await host.call("DELETE", "/v1/profiles/browser_profile_1/downloads");
    assert.equal(cleared.status, 200);
    const after = await host.call("GET", "/v1/profiles/browser_profile_1/downloads");
    assert.deepEqual(after.body.downloads, []);
    const directory = join(host.root, ".downloads", "browser_profile_1");
    const {readdir} = await import("node:fs/promises");
    for (const session of await readdir(directory).catch(() => [])) {
      const entries = await readdir(join(directory, session)).catch(() => []);
      assert.deepEqual(entries.filter(name => name !== "raw"), []);
      assert.deepEqual(await readdir(join(directory, session, "raw")).catch(() => []), []);
    }
  } finally {
    await host.close();
  }
});

test("cookie export is scoped and cookie import never echoes values", async () => {
  const cookies = [
    {name: "session", value: "cookie-secret", domain: ".example.com", path: "/", expires: -1, httpOnly: true, secure: true, sameSite: "Lax"},
    {name: "other", value: "other-secret", domain: "other.example", path: "/", expires: -1, httpOnly: false, secure: false, sameSite: "Lax"},
  ];
  const host = await startHost({cookieList: cookies});
  try {
    const fence = futureFence("grant-1");
    await openSession(host, fence);
    let result = await host.call("GET", "/v1/profiles/browser_profile_1/cookies?domain=example.com");
    assert.equal(result.status, 200);
    assert.equal(result.body.cookies.length, 1, "only matching-domain cookies are exported");
    assert.equal(result.body.cookies[0].http_only, true);
    assert.equal(result.body.cookies[0].same_site, "Lax");
    assert.equal(result.body.cookies[0].value, "cookie-secret");

    result = await host.call("GET", "/v1/profiles/browser_profile_1/cookies");
    assert.equal(result.status, 400);
    assert.equal(result.body.error.code, "browser_cookie_invalid");

    result = await host.call("POST", "/v1/profiles/browser_profile_1/cookies", {
      fence,
      cookies: [{name: "imported", value: "import-secret", domain: "example.com", path: "/", expires: -1,
        http_only: true, secure: true, same_site: "None"}],
    });
    assert.equal(result.status, 200);
    assert.equal(result.body.count, 1);
    assert.equal(host.calls.addedCookies[0].httpOnly, true);
    assert.equal(host.calls.addedCookies[0].sameSite, "None");
    assert.doesNotMatch(JSON.stringify(result.body), /import-secret/);

    result = await host.call("POST", "/v1/profiles/browser_profile_1/cookies", {
      fence,
      cookies: [{name: "bad", value: "bad-secret", domain: "example.com", path: "/", expires: -1,
        secure: false, same_site: "None"}],
    });
    assert.equal(result.status, 400);
    assert.equal(result.body.error.code, "browser_cookie_invalid");
    assert.doesNotMatch(JSON.stringify(result.body), /bad-secret/);
  } finally {
    await host.close();
  }
});

test("shared window scope permits bookmarks and cookies via parent context while enforcing grant fence", async () => {
  const {mkdir, writeFile} = await import("node:fs/promises");
  const cookies = [
    {name: "sid", value: "shared-secret", domain: ".example.com", path: "/", expires: -1, httpOnly: true, secure: true, sameSite: "Lax"},
  ];
  const host = await startHost({cookieList: cookies});
  try {
    const opened = await host.call("POST", "/v1/profiles/browser_profile_1/session", {browser_kind: "edge"});
    assert.equal(opened.status, 200);
    const parent = host.host.state.get("browser_profile_1");
    const grantID = "browser_grant_shared_1";
    const scopedSessionID = `${parent.id}#${grantID}`;
    parent.fence = "shared";
    parent.windows.set(scopedSessionID, {
      id: scopedSessionID,
      profileID: "browser_profile_1",
      grant: grantID,
      task: "task_1",
      displayMode: parent.displayMode,
      activeTabId: "",
      activationSeq: 0,
      tabs: new Map(),
      gate: parent.gate,
      inputSlot: parent.inputSlot,
      fence: grantID,
      downloads: {close: async () => {}},
      window: {windowId: 2, owns: async () => true, close: async () => {}},
      context: {windowId: 2, owns: async () => true, close: async () => {}},
    });
    const defaultDir = join(host.root, "browser_profile_1", "Default");
    await mkdir(defaultDir, {recursive: true});
    await writeFile(join(defaultDir, "Bookmarks"), JSON.stringify({
      roots: {bookmark_bar: {name: "Bar", children: [{type: "url", name: "Docs", url: "https://docs.example/"}]}},
    }));

    // Unscoped requests against parent.fence === "shared" must still fail closed.
    let result = await host.call("GET", "/v1/profiles/browser_profile_1/bookmarks");
    assert.equal(result.status, 409);
    assert.equal(result.body.error.code, "browser_fence_stale");
    result = await host.call("GET", "/v1/profiles/browser_profile_1/cookies?domain=example.com");
    assert.equal(result.status, 409);
    assert.equal(result.body.error.code, "browser_fence_stale");

    // Scoped shared-window session reads bookmarks and exports/imports cookies via parent BrowserContext.
    const qs = `session_id=${encodeURIComponent(scopedSessionID)}`;
    result = await host.call("GET", `/v1/profiles/browser_profile_1/bookmarks?${qs}`);
    assert.equal(result.status, 200);
    assert.equal(result.body.bookmarks.length, 1);
    assert.equal(result.body.bookmarks[0].url, "https://docs.example/");

    result = await host.call("GET", `/v1/profiles/browser_profile_1/cookies?${qs}&domain=example.com`);
    assert.equal(result.status, 200);
    assert.equal(result.body.cookies.length, 1);
    assert.equal(result.body.cookies[0].name, "sid");

    const staleImport = await host.call("POST", "/v1/profiles/browser_profile_1/cookies", {
      session_id: scopedSessionID,
      fence: futureFence("browser_grant_other"),
      cookies: [{name: "k", value: "v", domain: "example.com", path: "/", expires: -1, http_only: false, secure: false, same_site: "Lax"}],
    });
    assert.equal(staleImport.status, 409);
    assert.equal(staleImport.body.error.code, "browser_fence_stale");

    const okImport = await host.call("POST", "/v1/profiles/browser_profile_1/cookies", {
      session_id: scopedSessionID,
      fence: futureFence(grantID),
      cookies: [{name: "k", value: "v", domain: "example.com", path: "/", expires: -1, http_only: false, secure: false, same_site: "Lax"}],
    });
    assert.equal(okImport.status, 200);
    assert.equal(okImport.body.count, 1);
    assert.equal(host.calls.addedCookies.length, 1);

    // Retired window scope fails closed for bookmarks and cookies.
    parent.windows.get(scopedSessionID).retired = true;
    result = await host.call("GET", `/v1/profiles/browser_profile_1/bookmarks?${qs}`);
    assert.equal(result.status, 409);
    result = await host.call("GET", `/v1/profiles/browser_profile_1/cookies?${qs}&domain=example.com`);
    assert.equal(result.status, 409);
  } finally {
    await host.close();
  }
});

test("file chooser upload succeeds and a failed click leaves the host alive", async () => {
  const host = await startHost();
  try {
    const fence = futureFence("grant-1");
    const tabID = await openSession(host, fence);
    await host.call("GET", `/v1/profiles/browser_profile_1/tabs/${tabID}/snapshot`);
    const button = host.fixtureElements[2];
    button.opensChooser = true;

    let result = await host.call("POST", `/v1/profiles/browser_profile_1/tabs/${tabID}/uploads`,
      {fence, ref: "e1-3", files: [{filename: "note.txt", content_base64: "aGVsbG8="}]});
    assert.equal(result.status, 200);
    assert.equal(host.calls.chooserFiles[0].name, "note.txt");

    // A disabled target makes Playwright's click fail. The chooser waiter must
    // be canceled instead of surfacing an unhandled TimeoutError.
    button.clickError = new Error("element is not enabled");
    result = await host.call("POST", `/v1/profiles/browser_profile_1/tabs/${tabID}/uploads`,
      {fence, ref: "e1-3", files: [{filename: "note.txt", content_base64: "aGVsbG8="}]});
    assert.equal(result.status, 502);
    assert.equal(result.body.error.code, "browser_upload_failed");
    const alive = await host.call("GET", "/v1/profiles/browser_profile_1/tabs");
    assert.equal(alive.status, 200);
  } finally {
    await host.close();
  }
});

test("downloads beyond the old 10 MiB, 20-file and 50 MiB limits all succeed", async () => {
  const root = await mkdtemp(join(tmpdir(), "aha2-download-unlimited-"));
  const {Readable} = await import("node:stream");
  const store = createDownloadStore(root, "profile", "session", {clearGraceMs: 200});
  const chunk = Buffer.alloc(1024 * 1024, 0x61);
  const make = size => ({
    suggestedFilename: () => "large.bin",
    createReadStream: async () => Readable.from((async function* () {
      for (let sent = 0; sent < size; sent += chunk.length) {
        yield chunk.subarray(0, Math.min(chunk.length, size - sent));
      }
    })()),
    cancel: async () => {},
    delete: async () => {},
  });
  try {
    // 21 files at 3 MiB each = 63 MiB; the first is 12 MiB, beyond the old
    // 10 MiB per-file cap. Together they exceed the old 20-file and 50 MiB
    // cumulative caps.
    const captured = [];
    for (let index = 0; index < 21; index++) {
      const size = (index === 0 ? 12 : 3) * 1024 * 1024;
      captured.push(await store.capture(make(size), "f"));
    }
    const listed = await store.list("f");
    assert.equal(listed.length, 21, "all downloads must be retained");
    const total = listed.reduce((sum, item) => sum + item.size, 0);
    assert.ok(total > 50 * 1024 * 1024, `total ${total} did not exceed the old 50 MiB cap`);
    const largest = listed.find(item => item.size > 10 * 1024 * 1024);
    assert.ok(largest, "the >10 MiB download was not retained");
    const fetched = await store.read(largest.id, "f");
    assert.equal(fetched.data.length, 12 * 1024 * 1024, "the >10 MiB body was truncated");
    assert.equal((await store.stats()).entries, 21);

    // The release clear is the only cleanup path; there is no age-based timer.
    await store.clear();
    assert.deepEqual(await store.list("f"), []);
    assert.equal((await store.stats()).entries, 0);
  } finally {
    await store.close();
  }
});

test("download entries do not expire on a timer; only clear removes them", async () => {
  const root = await mkdtemp(join(tmpdir(), "aha2-download-no-ttl-"));
  const {Readable} = await import("node:stream");
  const store = createDownloadStore(root, "profile", "session", {clearGraceMs: 100});
  const download = {
    suggestedFilename: () => "retained.bin",
    createReadStream: async () => Readable.from([Buffer.from("retained-body")]),
    cancel: async () => {},
    delete: async () => {},
  };
  try {
    const entry = await store.capture(download, "f");
    await new Promise(resolve => setTimeout(resolve, 300));
    const listed = await store.list("f");
    assert.equal(listed.length, 1, "an old download must stay listed");
    assert.equal(listed[0].id, entry.id);
    assert.equal((await store.read(entry.id, "f")).data.toString(), "retained-body");
    // The HTTP path opens a stream instead of buffering the whole file.
    const opened = await store.open(entry.id, "f");
    assert.equal(opened.size, Buffer.byteLength("retained-body"));
    const chunks = [];
    for await (const chunk of opened.stream) chunks.push(chunk);
    assert.equal(Buffer.concat(chunks).toString(), "retained-body");
    assert.equal(await store.open(entry.id, "wrong-fence"), null);
    await store.clear();
    assert.deepEqual(await store.list("f"), []);
  } finally {
    await store.close();
  }
});

test("a stream failure surfaces and leaves no artifact or listed entry", async () => {
  const root = await mkdtemp(join(tmpdir(), "aha2-download-write-fail-"));
  const {Readable} = await import("node:stream");
  const {readdir} = await import("node:fs/promises");
  const store = createDownloadStore(root, "profile", "session", {clearGraceMs: 100});
  let deleted = 0;
  const download = {
    suggestedFilename: () => "broken.bin",
    createReadStream: async () => Readable.from((async function* () {
      yield Buffer.alloc(1024 * 1024, 0x61);
      throw new Error("disk full");
    })()),
    cancel: async () => {},
    delete: async () => { deleted += 1; },
  };
  try {
    await assert.rejects(store.capture(download, "f"), /disk full/);
    assert.deepEqual(await store.list("f"), [], "a failed write must not be listed as success");
    assert.equal((await store.stats()).entries, 0);
    assert.ok(deleted >= 1, "the raw artifact was not deleted");
    const directory = join(root, ".downloads", "profile", "session");
    assert.deepEqual(await readdir(directory).catch(() => []), []);
  } finally {
    await store.close();
  }
});

test("clear waits out an old capture so it cannot publish into the new generation", async () => {
  const root = await mkdtemp(join(tmpdir(), "aha2-download-clear-"));
  const {Readable} = await import("node:stream");
  const store = createDownloadStore(root, "profile", "session", {clearGraceMs: 200});
  let release;
  const gate = new Promise(resolve => { release = resolve; });
  let canceled = 0;
  let settled = false;
  const oldDownload = {
    suggestedFilename: () => "old.bin",
    createReadStream: async () => Readable.from((async function* () {
      yield Buffer.alloc(1024 * 1024, 0x61);
      await gate;
    })()),
    cancel: async () => { canceled += 1; },
    delete: async () => {},
  };
  const oldCapture = store.capture(oldDownload, "f").catch(error => { settled = error; });
  for (let attempt = 0; attempt < 100 && store.stats().inFlight === 0; attempt++) {
    await new Promise(resolve => setTimeout(resolve, 10));
  }
  assert.equal(store.stats().inFlight, 1);
  // Give the capture time to consume its first chunk, then clear while it is
  // still parked. The generation guard must reject it, not publish it.
  await new Promise(resolve => setTimeout(resolve, 100));
  const clearPromise = store.clear();
  release();
  await oldCapture;
  await clearPromise;
  assert.ok(settled instanceof Error, "old capture published into the new generation");
  assert.ok(canceled >= 1);
  const cleared = store.stats();
  assert.deepEqual({entries: cleared.entries, totalBytes: cleared.totalBytes}, {entries: 0, totalBytes: 0});
  assert.deepEqual(await store.list("f"), []);

  const fresh = {
    suggestedFilename: () => "fresh.bin",
    createReadStream: async () => Readable.from([Buffer.alloc(1024 * 1024, 0x62)]),
    cancel: async () => {},
    delete: async () => {},
  };
  await store.capture(fresh, "f");
  const after = store.stats();
  assert.equal(after.totalBytes, 1024 * 1024, JSON.stringify(after));
  await store.close();
});

test("clear during concurrent fills resets entries and accepts fresh downloads", async () => {
  const root = await mkdtemp(join(tmpdir(), "aha2-download-clear-stress-"));
  const {PassThrough} = await import("node:stream");
  const store = createDownloadStore(root, "profile", "session", {clearGraceMs: 200});
  const streams = [];
  const captures = [];
  for (let index = 0; index < 10; index++) {
    const stream = new PassThrough();
    streams.push(stream);
    const download = {
      suggestedFilename: () => `stress-${index}.bin`,
      createReadStream: async () => stream,
      cancel: async () => { stream.destroy(new Error("canceled by clear")); },
      delete: async () => {},
    };
    captures.push(store.capture(download, "f").catch(() => {}));
  }
  for (const stream of streams) {
    for (let chunk = 0; chunk < 6; chunk++) stream.write(Buffer.alloc(1024 * 1024, 0x63));
  }
  await new Promise(resolve => setTimeout(resolve, 50));
  await store.clear();
  await Promise.allSettled(captures);
  const cleared = store.stats();
  assert.equal(cleared.entries, 0, JSON.stringify(cleared));
  assert.equal(cleared.totalBytes, 0, JSON.stringify(cleared));
  assert.deepEqual(await store.list("f"), []);

  const fresh = {
    suggestedFilename: () => "fresh.bin",
    createReadStream: async () => {
      const {Readable} = await import("node:stream");
      return Readable.from([Buffer.alloc(4 * 1024 * 1024, 0x64)]);
    },
    cancel: async () => {},
    delete: async () => {},
  };
  await store.capture(fresh, "f");
  assert.equal(store.stats().totalBytes, 4 * 1024 * 1024, JSON.stringify(store.stats()));
  await store.close();
});

test("a late fs.open after clear leaves no empty orphan artifact", async () => {
  const root = await mkdtemp(join(tmpdir(), "aha2-download-late-open-"));
  const {Readable} = await import("node:stream");
  const fsPromises = await import("node:fs/promises");
  const directory = join(root, ".downloads", "profile", "session");
  let releaseOpen;
  let requestedResolve;
  const openGate = new Promise(resolve => { releaseOpen = resolve; });
  const requested = new Promise(resolve => { requestedResolve = resolve; });
  const oldDownload = {
    suggestedFilename: () => "late.bin",
    createReadStream: async () => {
      requestedResolve();
      await openGate;
      return Readable.from([Buffer.alloc(64 * 1024, 0x61)]);
    },
    cancel: async () => {},
    delete: async () => {},
  };
  const store = createDownloadStore(root, "profile", "session", {clearGraceMs: 50});
  const oldCapture = store.capture(oldDownload, "f").catch(error => error);
  await requested;
  assert.equal(store.stats().inFlight, 1, JSON.stringify(store.stats()));
  // clear() returns within its grace even though the old capture is parked
  // before fs.open(); its row and directory are gone.
  await store.clear();
  assert.deepEqual(await fsPromises.readdir(directory).catch(() => []), []);

  // A fresh-generation download recreates the directory, so the old pending
  // fs.open() will now succeed and create an empty artifact at its old path.
  const fresh = await store.capture({
    suggestedFilename: () => "fresh.bin",
    createReadStream: async () => Readable.from([Buffer.alloc(1024 * 1024, 0x62)]),
    cancel: async () => {},
    delete: async () => {},
  }, "f");
  releaseOpen();
  const outcome = await oldCapture;
  assert.ok(outcome instanceof Error, "late capture unexpectedly succeeded");

  const files = await fsPromises.readdir(directory);
  assert.deepEqual(files, [fresh.id], "late fs.open left an empty orphan artifact");
  const freshStat = await fsPromises.stat(join(directory, fresh.id));
  assert.equal(freshStat.size, 1024 * 1024);
  const stats = store.stats();
  assert.equal(stats.entries, 1, JSON.stringify(stats));
  assert.equal(stats.inFlight, 0, JSON.stringify(stats));
  assert.equal(stats.totalBytes, 1024 * 1024, JSON.stringify(stats));
  const listed = await store.list("f");
  assert.equal(listed.length, 1, JSON.stringify(listed));
  assert.equal(listed[0].id, fresh.id);
  assert.equal(listed[0].size, 1024 * 1024);
  await store.close();
});

test("clear returns within its deadline when cancel hangs", async () => {
  const root = await mkdtemp(join(tmpdir(), "aha2-download-hang-"));
  const {PassThrough} = await import("node:stream");
  const store = createDownloadStore(root, "profile", "session", {clearGraceMs: 100});
  const stream = new PassThrough();
  const hanging = {
    suggestedFilename: () => "hang.bin",
    createReadStream: async () => stream,
    cancel: () => new Promise(() => {}),
    delete: () => new Promise(() => {}),
  };
  const capture = store.capture(hanging, "f").catch(() => {});
  for (let attempt = 0; attempt < 100 && store.stats().inFlight === 0; attempt++) {
    await new Promise(resolve => setTimeout(resolve, 10));
  }
  const started = Date.now();
  await store.clear();
  const elapsed = Date.now() - started;
  assert.ok(elapsed >= 90, `clear returned too early: ${elapsed}ms`);
  assert.ok(elapsed < 1000, `clear exceeded its bounded deadline: ${elapsed}ms`);
  const stats = store.stats();
  assert.equal(stats.entries, 0, JSON.stringify(stats));
  assert.equal(stats.totalBytes, 0, JSON.stringify(stats));

  const fresh = {
    suggestedFilename: () => "fresh.bin",
    createReadStream: async () => {
      const {Readable} = await import("node:stream");
      return Readable.from([Buffer.alloc(1024 * 1024, 0x64)]);
    },
    cancel: async () => {},
    delete: async () => {},
  };
  await store.capture(fresh, "f");
  assert.equal(store.stats().totalBytes, 1024 * 1024, JSON.stringify(store.stats()));
  stream.destroy(new Error("test complete"));
  // cancel() never resolves, so this capture intentionally never settles; the
  // bounded clear must still have released the store for new work.
  void capture;
  await store.close();
});

test("captureElements collects non-standard icon buttons, custom radio/label, filters huge containers and deduplicates", async () => {
  function makeNode({
    tag = "div", id = "", attrs = {}, text = "", rect = {x: 10, y: 10, width: 32, height: 32},
    style = {}, disabled = false, children = [], htmlFor = "", control = null,
  } = {}) {
    const node = {
      tagName: tag.toUpperCase(),
      id,
      attrs: {...attrs},
      innerText: text,
      textContent: text,
      disabled,
      htmlFor,
      control,
      parentElement: null,
      children: [],
      style: {display: "block", visibility: "visible", opacity: "1", pointerEvents: "auto", cursor: "default", ...style},
      rect: {...rect, right: rect.x + rect.width, bottom: rect.y + rect.height},
      getAttribute(name) { return Object.prototype.hasOwnProperty.call(this.attrs, name) ? this.attrs[name] : null; },
      setAttribute(name, value) { this.attrs[name] = String(value); },
      removeAttribute(name) { delete this.attrs[name]; },
      getBoundingClientRect() { return this.rect; },
      contains(other) {
        let cur = other;
        while (cur) {
          if (cur === this) return true;
          cur = cur.parentElement;
        }
        return false;
      },
      querySelector(sel) {
        const matches = this.querySelectorAll(sel);
        return matches[0] || null;
      },
      querySelectorAll(sel) {
        const out = [];
        const parts = sel.split(",").map(s => s.trim()).filter(Boolean);
        const walk = el => {
          for (const child of el.children) {
            if (parts.some(p => matchSimple(child, p))) out.push(child);
            walk(child);
          }
        };
        walk(this);
        return out;
      },
    };
    for (const child of children) {
      child.parentElement = node;
      node.children.push(child);
    }
    return node;
  }

  function matchSimple(el, sel) {
    const tag = el.tagName.toLowerCase();
    if (sel === "[data-aha2-ref]") return el.getAttribute("data-aha2-ref") !== null;
    if (sel === "a[href]") return tag === "a" && el.getAttribute("href") !== null;
    if (sel === "a:not([href])") return tag === "a" && el.getAttribute("href") === null;
    if (sel === "input:not([type=hidden])") return tag === "input" && el.getAttribute("type") !== "hidden";
    if (sel === "[contenteditable=true]") return el.getAttribute("contenteditable") === "true";
    if (sel.startsWith("[role=") && sel.endsWith("]")) return el.getAttribute("role") === sel.slice(6, -1);
    if (sel.startsWith("[") && sel.endsWith("]")) return el.getAttribute(sel.slice(1, -1)) !== null;
    return tag === sel;
  }

  const innerBtnIcon = makeNode({tag: "span", text: "↓", style: {cursor: "pointer"}, rect: {x: 12, y: 12, width: 16, height: 16}});
  const stdButton = makeNode({tag: "button", text: "保存", rect: {x: 10, y: 10, width: 80, height: 32}, children: [innerBtnIcon]});

  const hiddenRadio = makeNode({tag: "input", attrs: {type: "radio"}, style: {opacity: "0"}, rect: {x: 0, y: 0, width: 0, height: 0}});
  const customRadioLabel = makeNode({
    tag: "label", text: "所有内容", style: {cursor: "pointer"}, rect: {x: 20, y: 60, width: 140, height: 28},
    children: [hiddenRadio],
  });

  const roleOption = makeNode({tag: "div", attrs: {role: "option"}, text: "导出为 Markdown", rect: {x: 20, y: 96, width: 180, height: 30}});
  const roleMenuItemRadio = makeNode({tag: "div", attrs: {role: "menuitemradio"}, text: "含子文档", rect: {x: 20, y: 132, width: 180, height: 30}});

  const svgChild = makeNode({tag: "svg", style: {cursor: "pointer"}, rect: {x: 204, y: 24, width: 16, height: 16}});
  const iconButtonDiv = makeNode({
    tag: "div", attrs: {"data-tooltip": "下载附件"}, style: {cursor: "pointer"},
    rect: {x: 200, y: 20, width: 28, height: 28}, children: [svgChild],
  });

  const titleSpan = makeNode({
    tag: "span", attrs: {title: "更多操作"}, text: "···", style: {cursor: "pointer"},
    rect: {x: 240, y: 20, width: 28, height: 28},
  });

  const priorityDiv = makeNode({
    tag: "div", attrs: {"aria-label": "优先标签", title: "次级标题", "data-tooltip": "提示文本"}, text: "可见文字",
    style: {cursor: "pointer"}, rect: {x: 280, y: 20, width: 40, height: 28},
  });

  const focusableCard = makeNode({
    tag: "div", attrs: {tabindex: "0"}, text: "需求规格说明书.zip",
    rect: {x: 20, y: 180, width: 320, height: 64},
  });

  const zeroSized = makeNode({tag: "div", attrs: {title: "隐藏图标"}, style: {cursor: "pointer"}, rect: {x: 0, y: 0, width: 0, height: 0}});
  const hugeBackdrop = makeNode({tag: "div", text: "整页遮罩", style: {cursor: "pointer"}, rect: {x: 0, y: 0, width: 1200, height: 700}});

  const rootNode = makeNode({
    tag: "body",
    children: [hugeBackdrop, stdButton, customRadioLabel, roleOption, roleMenuItemRadio, iconButtonDiv, titleSpan, priorityDiv, focusableCard, zeroSized],
  });

  const origDoc = globalThis.document;
  const origWin = globalThis.window;
  globalThis.document = {
    querySelectorAll: sel => rootNode.querySelectorAll(sel),
    getElementById: id => rootNode.querySelectorAll("*").find(n => n.id === id) || null,
  };
  globalThis.window = {
    innerWidth: 1280,
    innerHeight: 800,
    getComputedStyle: el => el.style,
  };
  try {
    const fakePage = {evaluate: async (fn, arg) => fn(arg)};
    const elements = await captureElements(fakePage, "e1-");
    const names = elements.map(e => `${e.role}:${e.name}`);
    assert.ok(names.includes("button:保存"), `missing standard button: ${JSON.stringify(names)}`);
    assert.ok(names.includes("option:导出为 Markdown"), `missing role=option: ${JSON.stringify(names)}`);
    assert.ok(names.includes("menuitemradio:含子文档"), `missing role=menuitemradio: ${JSON.stringify(names)}`);
    assert.ok(names.includes("radio:所有内容"), `missing custom radio label: ${JSON.stringify(names)}`);
    assert.ok(names.includes("button:下载附件"), `missing div icon button: ${JSON.stringify(names)}`);
    assert.ok(names.includes("button:更多操作"), `missing span tooltip button: ${JSON.stringify(names)}`);
    assert.ok(names.includes("button:优先标签"), `name priority wrong: ${JSON.stringify(names)}`);
    assert.ok(names.includes("button:需求规格说明书.zip"), `missing tabindex card: ${JSON.stringify(names)}`);

    // Standard controls must appear before supplemental Pass-2 controls.
    assert.ok(names.indexOf("button:保存") < names.indexOf("button:下载附件"));
    // Deduplication & filtering: child inside <button>, svg inside icon div, 0x0, and huge container excluded.
    assert.equal(innerBtnIcon.getAttribute("data-aha2-ref"), null, "child inside standard button was duplicated");
    assert.equal(svgChild.getAttribute("data-aha2-ref"), null, "child inside captured icon div was duplicated");
    assert.equal(zeroSized.getAttribute("data-aha2-ref"), null, "0x0 element should be excluded");
    assert.equal(hugeBackdrop.getAttribute("data-aha2-ref"), null, "oversized container should be excluded");
    // Captured non-standard elements carry data-aha2-ref for browser_action(ref=...).
    assert.match(iconButtonDiv.getAttribute("data-aha2-ref") || "", /^e1-\d+$/);
    assert.match(customRadioLabel.getAttribute("data-aha2-ref") || "", /^e1-\d+$/);
  } finally {
    globalThis.document = origDoc;
    globalThis.window = origWin;
  }
});

test("downloads endpoint exposes in_progress metadata and streaming upload cleans temp files", async () => {
  const {PassThrough} = await import("node:stream");
  const {promises: fsPromises} = await import("node:fs");
  const host = await startHost();
  const base = `http://127.0.0.1:${host.host.server.address().port}`;
  try {
    const fence = futureFence("grant-stream");
    const tabID = await openSession(host, fence);
    const session = host.host.state.get("browser_profile_1");

    // 1. In-progress download visibility while stream is open.
    const stream = new PassThrough();
    const pendingDownload = {
      suggestedFilename: () => "feishu-export.zip",
      createReadStream: async () => stream,
      cancel: async () => {},
      delete: async () => {},
    };
    const capturePromise = session.downloads.capture(pendingDownload, fence);
    for (let i = 0; i < 50 && session.downloads.stats().inFlight === 0; i++) {
      await new Promise(resolve => setTimeout(resolve, 10));
    }
    const whileSaving = await host.call("GET", "/v1/profiles/browser_profile_1/downloads");
    assert.equal(whileSaving.status, 200);
    assert.equal(whileSaving.body.downloads.length, 0);
    assert.equal(whileSaving.body.in_progress_count, 1);
    assert.equal(whileSaving.body.in_progress.length, 1);
    assert.equal(whileSaving.body.in_progress[0].filename, "feishu-export.zip");
    assert.equal(whileSaving.body.in_progress[0].state, "in_progress");
    assert.equal("path" in whileSaving.body.in_progress[0], false);

    stream.end(Buffer.from("zip-bytes"));
    await capturePromise;
    const afterDone = await host.call("GET", "/v1/profiles/browser_profile_1/downloads");
    assert.equal(afterDone.status, 200);
    assert.equal(afterDone.body.downloads.length, 1);
    assert.equal(afterDone.body.in_progress_count, 0);
    assert.deepEqual(afterDone.body.in_progress, []);

    // 2. Streaming upload >2 MiB stages to temp dir, keeps the path readable until the page closes.
    await host.call("GET", `/v1/profiles/browser_profile_1/tabs/${tabID}/snapshot`);
    const bigPayload = Buffer.alloc(3 * 1024 * 1024 + 321, 0x5a);
    let capturedBytesDuringUpload = null;
    let capturedPathDuringUpload = "";
    const origLocator = host.page.locator;
    host.page.locator = selector => {
      const loc = origLocator(selector);
      const origSetInput = loc.setInputFiles;
      loc.setInputFiles = async files => {
        capturedPathDuringUpload = files[0];
        capturedBytesDuringUpload = await fsPromises.readFile(files[0]);
        return origSetInput(files);
      };
      return loc;
    };

    const nameBuf = Buffer.from("large-archive.zip", "utf8");
    const frames = [];
    const begin = Buffer.alloc(3 + nameBuf.length);
    begin[0] = 0x01;
    begin.writeUInt16BE(nameBuf.length, 1);
    nameBuf.copy(begin, 3);
    frames.push(begin);
    for (let offset = 0; offset < bigPayload.length; offset += 65536) {
      const slice = bigPayload.subarray(offset, Math.min(offset + 65536, bigPayload.length));
      const hdr = Buffer.alloc(5);
      hdr[0] = 0x02;
      hdr.writeUInt32BE(slice.length, 1);
      frames.push(hdr, slice);
    }
    frames.push(Buffer.from([0x03, 0x04]));

    const uploadResp = await fetch(`${base}/v1/profiles/browser_profile_1/tabs/${tabID}/uploads/stream`, {
      method: "POST",
      headers: {
        "Authorization": "Bearer test-token",
        "Content-Type": "application/x-aha2-upload-stream",
        "X-AHA2-Session-Id": session.id,
        "X-AHA2-Fence": fence,
        "X-AHA2-Upload-Ref": "e1-4",
      },
      body: Buffer.concat(frames),
    });
    const uploadJSON = await uploadResp.json();
    assert.equal(uploadResp.status, 200, JSON.stringify(uploadJSON));
    assert.equal(uploadJSON.upload.file_count, 1);
    assert.equal(uploadJSON.upload.total_bytes, bigPayload.length);
    assert.ok(capturedPathDuringUpload.endsWith("large-archive.zip"));
    assert.equal(capturedBytesDuringUpload.length, bigPayload.length);
    assert.equal(Buffer.compare(capturedBytesDuringUpload, bigPayload), 0);
    assert.deepEqual(await readFile(capturedPathDuringUpload), bigPayload);

    // 3. Aborted stream without commit byte fails with 408 and leaves no temp files.
    const abortedResp = await fetch(`${base}/v1/profiles/browser_profile_1/tabs/${tabID}/uploads/stream`, {
      method: "POST",
      headers: {
        "Authorization": "Bearer test-token",
        "Content-Type": "application/x-aha2-upload-stream",
        "X-AHA2-Session-Id": session.id,
        "X-AHA2-Fence": fence,
        "X-AHA2-Upload-Ref": "e1-4",
      },
      body: Buffer.concat(frames.slice(0, 3)),
    });
    const abortedJSON = await abortedResp.json();
    assert.equal(abortedResp.status, 408);
    assert.equal(abortedJSON.error.code, "browser_upload_transfer_interrupted");
    // Only the successful batch survives an interrupted second request.
    const directory = join(host.root, ".uploads", "browser_profile_1");
    assert.equal((await readdir(directory)).length, 1);
    assert.deepEqual(await readFile(capturedPathDuringUpload), bigPayload);
    await host.host.closeSession(session.profileID, "test");
    await assert.rejects(() => fsPromises.stat(capturedPathDuringUpload), {code: "ENOENT"});
    const uploadRootEntries = await fsPromises.readdir(directory);
    assert.deepEqual(uploadRootEntries, []);
  } finally {
    await host.close();
  }
});

const streamProfile = "/v1/profiles/browser_profile_1";
const tinyBatch = Buffer.from([1, 0, 1, 97, 2, 0, 0, 0, 1, 98, 3, 4]); // file "a", contents "b"

async function streamFixture(t, root) {
  const host = await startHost({root});
  t.after(() => host.close());
  const fence = futureFence("stream");
  const id = await openSession(host, fence);
  const session = host.host.state.get("browser_profile_1");
  const path = streamProfile + "/tabs/" + id;
  await host.call("GET", path + "/snapshot");
  const upload = (target = "e1-4", body = tinyBatch, signal) =>
    fetch(`http://127.0.0.1:${host.host.server.address().port}${path}/uploads/stream`, {
      method: "POST", body, signal, duplex: "half",
      headers: {
        Authorization: "Bearer test-token", "X-AHA2-Session-Id": session.id,
        "X-AHA2-Fence": fence,
        ...(typeof target === "string" ? {"X-AHA2-Upload-Ref": target}
          : {"X-AHA2-Upload-X": String(target.x), "X-AHA2-Upload-Y": String(target.y)}),
      },
    });
  return {host, upload, fence, directory: join(host.root, ".uploads", session.profileID)};
}

async function waitForBatches(directory, count) {
  for (let i = 0; i < 200; i++) {
    const names = await readdir(directory).catch(error => {
      if (error.code !== "ENOENT") throw error;
    });
    if (names?.length === count) return;
    await new Promise(resolve => setTimeout(resolve, 10));
  }
  assert.fail("unexpected number of staged upload batches");
}

test("path upload rolls back chooser, setter, transport and fence failures", async t => {
  const {PassThrough} = await import("node:stream");
  const {host, upload, directory, fence} = await streamFixture(t);
  host.fixtureElements[2].clickError = true;
  assert.equal((await upload("e1-3")).status, 502);
  const locator = host.page.locator;
  host.page.locator = selector => {
    const target = locator(selector);
    target.setInputFiles = async () => { throw Object.assign(new Error(directory), {code: "EACCES"}); };
    return target;
  };
  const failed = await upload();
  assert.equal(failed.status, 502);
  const failure = await failed.text();
  assert.equal(JSON.parse(failure).error.code, "browser_upload_failed");
  assert.ok(!failure.includes(host.root));
  host.page.locator = locator;
  assert.deepEqual(await readdir(directory), []);

  const interrupted = new PassThrough();
  const abort = new AbortController();
  const aborted = assert.rejects(upload("e1-4", interrupted, abort.signal), {name: "AbortError"});
  interrupted.write(tinyBatch.subarray(0, -2));
  await waitForBatches(directory, 1);
  abort.abort();
  interrupted.end();
  await aborted;
  await waitForBatches(directory, 0);

  const pending = new PassThrough();
  const response = upload("e1-4", pending);
  pending.write(tinyBatch.subarray(0, -2));
  await waitForBatches(directory, 1);
  assert.equal((await host.call("POST", streamProfile + "/fence", {
    expected_fence: fence, fence: "another",
  })).status, 200);
  pending.end(tinyBatch.subarray(-2));
  assert.equal((await response).status, 409);
  await waitForBatches(directory, 0);
  assert.deepEqual(host.calls.uploads, []);
});

test("path upload preserves out-of-viewport errors and refuses excess batches without eviction", async t => {
  const {host, upload, directory, fence} = await streamFixture(t);
  const outside = await upload({x: 1281, y: 1});
  assert.equal(outside.status, 502);
  assert.equal((await outside.json()).error.code, "browser_action_invalid");
  assert.deepEqual(host.calls.actions, []);
  assert.deepEqual(host.calls.uploads, []);
  assert.deepEqual(await readdir(directory), []);

  // The rejected selection must leave all 128 batch slots available.
  for (let i = 0; i < 127; i++) assert.equal((await upload()).status, 200);
  const results = await Promise.all([upload(), upload()]);
  assert.deepEqual(results.map(result => result.status).sort(), [200, 409]);
  assert.equal((await readdir(directory)).length, 128);
  // Exclusive lease release does not close the actual page.
  assert.equal((await host.call("POST", streamProfile + "/fence", {expected_fence: fence, fence: ""})).status, 200);
  assert.equal(await readFile(host.calls.uploads[0].files[0], "utf8"), "b");
  host.listeners.close();
  await waitForBatches(directory, 0);
});

test("path upload recovery runs under the profile lock and leaves unrelated files intact", async t => {
  const root = await mkdtemp(join(tmpdir(), "aha2-recovery-"));
  const directory = join(root, ".uploads", "browser_profile_1");
  const orphan = "aha2-upload-v1-" + "a".repeat(24);
  const foreign = join(root, ".uploads", "other", orphan);
  for (const dir of [join(directory, orphan), foreign]) {
    await mkdir(join(dir, "0"), {recursive: true});
    await writeFile(join(dir, "0", "partial"), "old");
  }
  await writeFile(join(directory, "keep"), "user");
  const {host, upload} = await streamFixture(t, root);
  assert.equal((await upload()).status, 200);
  await assert.rejects(stat(join(directory, orphan)), {code: "ENOENT"});
  assert.equal(await readFile(join(foreign, "0", "partial"), "utf8"), "old");
  assert.equal(await readFile(join(directory, "keep"), "utf8"), "user");

  const competing = await startHost({root});
  t.after(() => competing.close());
  const attempt = await competing.call("POST", streamProfile + "/session", {browser_kind: "edge"});
  assert.equal(attempt.status, 409);
  assert.equal(attempt.body.error.code, "browser_profile_locked");
  assert.equal(await readFile(host.calls.uploads[0].files[0], "utf8"), "b");
});

test("path upload rejects linked staging directories without sweeping the link target", async t => {
  const root = await mkdtemp(join(tmpdir(), "aha2-linked-"));
  const target = join(root, "user");
  const keep = join(target, "aha2-upload-v1-" + "b".repeat(24), "0", "keep");
  await mkdir(dirname(keep), {recursive: true});
  await writeFile(keep, "user");
  await mkdir(join(root, ".uploads"));
  await symlink(target, join(root, ".uploads", "browser_profile_1"), "junction");
  const {upload} = await streamFixture(t, root);
  assert.equal((await upload()).status, 502);
  assert.equal(await readFile(keep, "utf8"), "user");
});

test("only a document-bound owner paste accepts literal line feeds", () => {
  const input = {kind:"paste", text:"a\nb", width:900, height:600, document_epoch:3, paste_target:2};
  assert.equal(normalizeAction(input).text,input.text);
  for (const change of [{paste_target:0},{paste_target:undefined},{kind:"text"},{kind:"type",x:1,y:1},{width:0},{document_epoch:0},
    {text:"a\r"},{text:"a\x00"},{text:"a\x7f"},{text:"a".repeat(4097)},{keys:["Enter"]},{x:1,y:1}]) {
    assert.throws(()=>normalizeAction({...input,...change}),{code:"browser_action_invalid"});
  }
});

test("a paste suffix cannot start a fresh edit or reuse another group", async () => {
  const {performAction} = await import("./interact.mjs");
  const wire = {kind:"paste_chunk", paste_id:17, part:2, parts:2,
    width:970, height:610, document_epoch:3, paste_target:2, text:"ABCDEF"};
  const suffix = normalizeAction(wire);
  const changed = {code:"browser_document_changed"};
  await assert.rejects(performAction({}, {}, suffix, ()=>{}), changed);
  let writes = 0;
  const handle = {evaluate:async(fn, value)=>{if (value) writes++; return true;}, dispose:async()=>{}};
  const editor = {handle,id:2,visible:async()=>true};
  const tab = {editor,paste:{editor,pasteId:18,epoch:3,parts:2,next:2,bytes:4096}};
  await assert.rejects(performAction({}, tab, suffix, ()=>{}), changed);
  assert.equal(writes,0);
  assert.equal(tab.paste.pasteId,18);
  await performAction({},tab,normalizeAction({...wire,paste_id:18}),()=>{});
  assert.equal(writes,1);
  assert.equal(tab.paste,null);
  for (const change of [{paste_target:0},{kind:"paste"},{paste_id:0},{part:3},{part:0},{parts:1},{parts:6},{document_epoch:0}]) {
    assert.throws(()=>normalizeAction({...wire,...change}),{code:"browser_action_invalid"});
  }
});
