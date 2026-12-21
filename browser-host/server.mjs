// Loopback HTTP route layer for the AHA2 browser host. host.mjs is the CLI
// entry point; this module is injectable so route failures can be tested with a
// fake Playwright implementation and no real Edge install.

import {browserKinds, launchBrowser} from "./browsers.mjs";
import {createServer} from "node:http";
import {randomBytes, timingSafeEqual} from "node:crypto";
import {constants as fsConstants, promises as fs} from "node:fs";
import {basename, dirname, join} from "node:path";
import {createProfileLocks, profileDir, safeProfileID} from "./lock.mjs";
import {openView, viewport, withEmulatedSurface, captureEditor, confirmEditor, forgetEditor, insertBoundText} from "./view.mjs";
import {createTaskWindow, nativeWindowID} from "./windows.mjs";
import {navigatePage, openTabPage, START_PAGE_URL} from "./tabs.mjs";
import {
  cancelPaste, captureElements, performAction, performUpload, performUploadFiles, normalizeAction,
  validateUploadFilename, MAX_UPLOAD_BODY_BYTES, MAX_UPLOAD_FILES, MAX_STREAM_UPLOAD_TOTAL_BYTES,
} from "./interact.mjs";
import {createDownloadStore} from "./downloads.mjs";
import {
  cookieDomainMatches, exportCookie, normalizeCookie, normalizeCookieDomain,
  toPlaywrightCookie, MAX_COOKIES,
} from "./cookies.mjs";

export const VERSION = "0.1.0";
export const LOOPBACK = "127.0.0.1";
const MAX_BODY = 64 * 1024;
const MAX_COOKIE_BODY = 2 * 1024 * 1024;
const MAX_SNAPSHOT_TEXT = 200_000;
const MAX_FRAME_BYTES = 4 * 1024 * 1024;
const FRAME_MIN_INTERVAL_MS = 200;
const FRAME_QUALITY = 55;

function fail(status, code, message) {
  return {status, body: {error: {code, message}}};
}

function json(response, status, body) {
  const payload = JSON.stringify(body);
  response.writeHead(status, {
    "Content-Type": "application/json; charset=utf-8",
    "Cache-Control": "no-store",
    "Content-Length": Buffer.byteLength(payload),
  });
  response.end(payload);
}

async function readJSON(request, limit = MAX_BODY) {
  const chunks = [];
  let size = 0;
  for await (const chunk of request) {
    size += chunk.length;
    if (size > limit) throw new Error("request body too large");
    chunks.push(chunk);
  }
  if (!chunks.length) return {};
  return JSON.parse(Buffer.concat(chunks).toString("utf8"));
}

// Chromium may open a path for the first time long after setInputFiles returns.
// A selection belongs to the actual Page, even if it moves between windows,
// resets its input, navigates (bfcache), or outlives an exclusive lease.
const MAX_STAGED_BYTES = 1024 * 1024 * 1024;
const MAX_STAGED_BATCHES = 128;

function createUploadStore(root, profileID) {
  const base = join(root, ".uploads");
  const directory = join(base, profileID);
  const entries = new Set();
  let bytes = 0;
  let closed = false;

  // Refuse links/junctions, including a replaced parent at cleanup time.
  async function checkDirectory(create = false) {
    for (const path of [base, directory]) {
      if (create) await fs.mkdir(path, {recursive: true, mode: 0o700});
      if (!(await fs.lstat(path)).isDirectory()) throw new Error("unsafe upload directory");
    }
  }

  // Run only under the profile lock, after launching its persistent context.
  // Never sweep the root by age. Other hosts/profiles can still be live.
  async function recover() {
    try {
      await checkDirectory();
    } catch (error) {
      if (error.code === "ENOENT") return;
      throw error;
    }
    for (const item of await fs.readdir(directory, {withFileTypes: true})) {
      if (!item.isDirectory() || !/^aha2-upload-v1-[0-9a-f]{24}$/.test(item.name)) continue;
      const path = join(directory, item.name);
      const slots = await fs.readdir(path, {withFileTypes: true});
      if (slots.every(slot => slot.isDirectory() && /^\d$/.test(slot.name) && Number(slot.name) < MAX_UPLOAD_FILES)) {
        await fs.rm(path, {recursive: true, force: true, maxRetries: 3});
      }
    }
  }
  // Fail closed for further uploads if a prior generation cannot be cleared.
  const ready = recover().then(() => true, () => false);

  function discard(entry) {
    if (entry.removing) return entry.removing;
    entry.removing = (async () => {
      if (entry.request && !entry.request.complete) entry.request.destroy();
      await entry.reading.catch(() => {});
      if (entry.created) {
        await checkDirectory();
        await fs.rm(entry.path, {recursive: true, force: true, maxRetries: 3});
      }
      if (entries.delete(entry)) bytes -= entry.bytes;
    })().catch(() => {
      // Keep charging for failed deletions. Retry at session close or recovery.
      entry.removing = null;
      console.warn("browser upload cleanup deferred");
    });
    return entry.removing;
  }

  function storageFull() {
    return Object.assign(new Error("upload storage full"), {code: "browser_upload_storage_full"});
  }

  async function receive(request, page) {
    if (!await ready || closed || page.isClosed?.()) throw new Error("upload storage unavailable");
    const path = join(directory, "aha2-upload-v1-" + randomBytes(12).toString("hex"));
    const entry = {page, request, path, bytes: 0};
    if (entries.size >= MAX_STAGED_BATCHES) throw storageFull();
    entries.add(entry);
    entry.reading = (async () => {
      await checkDirectory(true);
      await fs.mkdir(path, {mode: 0o700});
      entry.created = true;
      // Charge before writing each chunk, including concurrent requests.
      return readUploadStreamToTemp(request, path, count => {
        if (bytes + count > MAX_STAGED_BYTES) throw storageFull();
        bytes += count;
        entry.bytes += count;
      });
    })().finally(() => { entry.request = null; });
    try {
      const staged = await entry.reading;
      return {...staged, discard: () => discard(entry)};
    } catch (error) {
      await discard(entry);
      throw error;
    }
  }

  return {
    receive,
    releasePage(page) {
      return Promise.all([...entries].filter(entry => entry.page === page).map(discard));
    },
    async close() {
      closed = true;
      await ready;
      await Promise.all([...entries].map(discard));
    },
  };
}

// Binary framed upload stream protocol between AHA2 Go HTTPHost and browser-host:
//   0x01 + uint16(nameLen) + nameBytes : begin file
//   0x02 + uint32(chunkLen) + data     : file data chunk (<= 1 MiB)
//   0x03                               : end file
//   0x04                               : commit stream (must arrive before EOF)
async function readUploadStreamToTemp(request, tempDir, reserve) {
  const iterator = request[Symbol.asyncIterator]();
  let pending = Buffer.alloc(0);
  let eof = false;
  const readExact = async count => {
    while (pending.length < count) {
      if (eof) return null;
      const next = await iterator.next();
      if (next.done) {
        eof = true;
        return null;
      }
      const chunk = Buffer.isBuffer(next.value) ? next.value : Buffer.from(next.value);
      if (!chunk.length) continue;
      pending = pending.length ? Buffer.concat([pending, chunk]) : chunk;
    }
    const slice = pending.subarray(0, count);
    pending = pending.subarray(count);
    return slice;
  };
  const drainSome = async (maxBytes, onChunk) => {
    let remaining = maxBytes;
    while (remaining > 0) {
      if (!pending.length) {
        if (eof) return false;
        const next = await iterator.next();
        if (next.done) {
          eof = true;
          return false;
        }
        const chunk = Buffer.isBuffer(next.value) ? next.value : Buffer.from(next.value);
        if (!chunk.length) continue;
        pending = chunk;
      }
      const take = Math.min(remaining, pending.length);
      const slice = pending.subarray(0, take);
      pending = pending.subarray(take);
      await onChunk(slice);
      remaining -= take;
    }
    return true;
  };

  let handle = null;
  let currentPath = "";
  let currentBytes = 0;
  let totalBytes = 0;
  const filePaths = [];
  const failStream = (code, message) => Object.assign(new Error(message), {code});
  try {
    let committed = false;
    while (true) {
      const kindBuf = await readExact(1);
      if (!kindBuf) throw failStream("browser_upload_transfer_interrupted", "upload stream ended before commit");
      const kind = kindBuf[0];
      if (kind === 0x01) {
        if (handle) throw failStream("browser_upload_invalid", "nested file frame");
        if (filePaths.length >= MAX_UPLOAD_FILES) {
          throw failStream("browser_upload_invalid", "invalid upload file count");
        }
        const lenBuf = await readExact(2);
        if (!lenBuf) throw failStream("browser_upload_transfer_interrupted", "truncated filename header");
        const nameLen = lenBuf.readUInt16BE(0);
        if (nameLen < 1 || nameLen > 1024) throw failStream("browser_upload_invalid", "invalid filename length");
        const nameBuf = await readExact(nameLen);
        if (!nameBuf) throw failStream("browser_upload_transfer_interrupted", "truncated filename");
        const name = validateUploadFilename(nameBuf.toString("utf8"));
        const slotDir = join(tempDir, String(filePaths.length));
        await fs.mkdir(slotDir, {recursive: true, mode: 0o700});
        currentPath = join(slotDir, name);
        handle = await fs.open(currentPath, "wx", 0o600);
        currentBytes = 0;
      } else if (kind === 0x02) {
        if (!handle) throw failStream("browser_upload_invalid", "chunk outside file frame");
        const lenBuf = await readExact(4);
        if (!lenBuf) throw failStream("browser_upload_transfer_interrupted", "truncated chunk header");
        const chunkLen = lenBuf.readUInt32BE(0);
        if (chunkLen < 1 || chunkLen > 1024 * 1024) {
          throw failStream("browser_upload_invalid", "invalid chunk length");
        }
        if (totalBytes + chunkLen > MAX_STREAM_UPLOAD_TOTAL_BYTES) {
          throw failStream("browser_upload_too_large", "upload exceeds maximum stream size");
        }
        reserve(chunkLen);
        const ok = await drainSome(chunkLen, async piece => {
          await handle.writeFile(piece);
          currentBytes += piece.length;
          totalBytes += piece.length;
        });
        if (!ok) throw failStream("browser_upload_transfer_interrupted", "truncated chunk payload");
      } else if (kind === 0x03) {
        if (!handle) throw failStream("browser_upload_invalid", "end outside file frame");
        await handle.close();
        handle = null;
        if (currentBytes < 1) throw failStream("browser_upload_invalid", "empty upload file");
        filePaths.push(currentPath);
        currentPath = "";
      } else if (kind === 0x04) {
        if (handle || filePaths.length < 1) {
          throw failStream("browser_upload_invalid", "incomplete upload stream");
        }
        committed = true;
        break;
      } else {
        throw failStream("browser_upload_invalid", "unknown upload frame type");
      }
    }
    if (!committed) throw failStream("browser_upload_transfer_interrupted", "upload stream not committed");
    return {filePaths, totalBytes};
  } catch (error) {
    if (handle) {
      await handle.close().catch(() => {});
    }
    throw error;
  }
}

function parseStreamUploadTarget(headers) {
  const ref = String(headers["x-aha2-upload-ref"] || "").trim();
  const rawX = String(headers["x-aha2-upload-x"] || "").trim();
  const rawY = String(headers["x-aha2-upload-y"] || "").trim();
  const hasX = rawX !== "";
  const hasY = rawY !== "";
  if (hasX !== hasY) {
    throw Object.assign(new Error("invalid upload target"), {code: "browser_upload_invalid"});
  }
  const target = {ref, x: null, y: null};
  if (hasX) {
    const x = Number(rawX);
    const y = Number(rawY);
    if (!Number.isInteger(x) || !Number.isInteger(y)) {
      throw Object.assign(new Error("invalid upload target"), {code: "browser_upload_invalid"});
    }
    target.x = x;
    target.y = y;
  }
  if ((ref !== "") === (hasX && hasY)) {
    throw Object.assign(new Error("invalid upload target"), {code: "browser_upload_invalid"});
  }
  return target;
}

function validateURL(raw) {
  let parsed;
  try {
    parsed = new URL(String(raw || "").trim());
  } catch {
    return "";
  }
  if (parsed.protocol !== "http:" && parsed.protocol !== "https:") return "";
  if (!parsed.hostname) return "";
  return parsed.toString();
}

function diagnostics(error, root, edge) {
  let text = String(error && error.message || error);
  for (const [value, label] of [[root, "[profile-root]"], [edge, "[edge]"]]) {
    if (value) text = text.split(value).join(label);
  }
  return text.slice(0, 500);
}

class HostState {
  constructor(root) {
    this.root = root;
    this.sessions = new Map();
    this.locks = createProfileLocks(root);
  }

  get(profileID) {
    return this.sessions.get(profileID) || null;
  }
}

const PAGE_METADATA_TIMEOUT_MS = 1500;

// A page can be wedged by a dialog or a crashed renderer. Never let one page's
// title/visibility probe hold up the whole Owner-facing page list.
function settleWithin(probe, timeoutMs, fallback) {
  return new Promise(resolve => {
    let done = false;
    const finish = value => {
      if (done) return;
      done = true;
      clearTimeout(timer);
      resolve(value);
    };
    const timer = setTimeout(() => finish(fallback), timeoutMs);
    Promise.resolve().then(probe).then(finish).catch(() => finish(fallback));
  });
}

function newTabID() {
  return `host-tab-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 8)}`;
}

// A task window is a single scope. An exclusive headed session can contain
// several native windows, each with its own foreground tab.
async function previewGroup(session, tab, refresh = false) {
  if (session.window || session.displayMode === "headless") return 0;
  // Grouping is a selection hint, not authorization. Refresh it on tab
  // discovery and activation, not once per frame in another native window.
  if (refresh || !tab.previewGroup) {
    tab.previewGroup = settleWithin(() => nativeWindowID(tab.page), PAGE_METADATA_TIMEOUT_MS, null);
  }
  return tab.previewGroup;
}

async function previewSelected(session, tab) {
  if (!session.activeTabId || session.activeTabId === tab.id) return true;
  if (session.window || session.displayMode === "headless") {
    return !isTabPageLive(session.tabs.get(session.activeTabId));
  }
  const group = await previewGroup(session, tab);
  if (group === null) return false;
  for (const other of session.tabs.values()) {
    if (other.activationSeq <= tab.activationSeq || !isTabPageLive(other)) continue;
    const otherGroup = await previewGroup(session, other);
    if (otherGroup === null || otherGroup === group) return false;
  }
  return true;
}

function markTabActive(session, tab) {
  if (!session || !tab) return;
  if (session.activeTabId !== tab.id) {
    // A delayed HTTP input from an earlier visit cannot become valid again
    // merely because the same document was selected a second time.
    cancelPaste(tab);
    tab.documentEpoch++;
    tab.frame = tab.framePending = null;
    forgetEditor(tab);
    tab.view?.refresh();
  }
  session.activationSeq = (session.activationSeq || 0) + 1;
  tab.lastActivatedAt = Date.now();
  tab.activationSeq = session.activationSeq;
  session.activeTabId = tab.id;
  for (const other of session.tabs.values()) {
    if (other === tab || !other.view) continue;
    const view = other.view;
    if (session.window || session.displayMode === "headless") view.close();
    else void Promise.all([previewGroup(session, tab, true), previewGroup(session, other, true)]).then(([a,b]) => {
      if (a === null || b === null || a === b) view.close();
    });
  }
}

function refreshActiveTabAfterClose(session, closedTabID) {
  if (!session || session.activeTabId !== closedTabID) return;
  let best = null;
  for (const candidate of session.tabs.values()) {
    if ((candidate.activationSeq || 0) > (best?.activationSeq || 0)) best = candidate;
  }
  if (best) markTabActive(session, best);
  else session.activeTabId = "";
}

function isTabPageLive(tab) {
  if (!tab || !tab.page) return false;
  try {
    return typeof tab.page.isClosed === "function" ? !tab.page.isClosed() : true;
  } catch {
    return false;
  }
}

function isStartPageURL(url) {
  return String(url || "").trim().replace(/\/+$/, "") === START_PAGE_URL;
}

function pickPreferredEntry(session, entries) {
  if (!entries.length) return null;
  if (session.activeTabId) {
    const tracked = entries.find(entry => entry.tab.id === session.activeTabId);
    if (tracked) return tracked;
  }
  let latestTracked = null;
  for (const entry of entries) {
    if ((entry.tab.activationSeq || 0) > (latestTracked?.tab.activationSeq || 0)) {
      latestTracked = entry;
    }
  }
  if (latestTracked) return latestTracked;
  const nonStart = entries.filter(entry => !isStartPageURL(entry.info.url));
  if (nonStart.length) return nonStart[nonStart.length - 1];
  return entries[entries.length - 1];
}

// Owner-opened pages live only in the Playwright context. Give every page a
// stable host tab id the first time it is seen so AHA can bind and address it
// without ever receiving a CDP endpoint or a profile path.
function attachPage(session, page, id = "", options = {}) {
  for (const tab of session.tabs.values()) {
    if (tab.page === page) {
      if (options.activate) markTabActive(session, tab);
      return tab;
    }
  }
  const tab = {
    id: id || newTabID(), page, url: "", title: "", frame: null, framePending: null, documentEpoch: 1,
    lastActivatedAt: 0, activationSeq: 0,
    // Structured-snapshot refs carry this generation; navigation and a newer
    // snapshot invalidate every earlier ref.
    refGeneration: 0, refsAt: 0,
  };
  try {
    tab.url = page.url();
  } catch {
    // A page that is already gone is listed only if its URL can still be read.
  }
  session.tabs.set(tab.id, tab);
  if (options.activate) markTabActive(session, tab);
  // The bitmap covers the frame tree, not just the main document. Never
  // let a replacement child inherit input from the previous document.
  const invalidate = frame => {
    cancelPaste(tab);
    tab.documentEpoch++;
    tab.frame = tab.framePending = null;
    if (frame === page.mainFrame()) {
      forgetEditor(tab);
      tab.cancelPreview?.();
      tab.view?.close();
    } else tab.view?.refresh();
  };
  page.on?.("framenavigated", invalidate);
  page.on?.("framedetached", invalidate);
  try {
    page.on("close", () => {
      cancelPaste(tab);
      forgetEditor(tab);
      void session.uploads.releasePage(page);
      const current = session.tabs.get(tab.id);
      if (current && current.page === page) {
        session.tabs.delete(tab.id);
        refreshActiveTabAfterClose(session, tab.id);
      }
    });
  } catch {
    // A page that cannot accept listeners is still addressable until it closes.
  }
  try {
    // Downloads are captured into the per-session controlled directory. The
    // suggested name is metadata only; the file on disk uses an opaque id.
    page.on("download", async download => {
      if (session.fence === "shared" || session.retired ||
          (session.window && (!await session.window.owns(page) || session.retired))) return;
      session.downloads.capture(download, session.fence).catch(error => {
        // Do not log the suggested name or any path: a download name can carry
        // task content. Only the stable error code belongs in the host log.
        console.error(`download capture failed profile=${session.profileID} code=${String(error && error.code || "error")}`);
      });
    });
  } catch {
    // Fakes and unusual pages may not support download events.
  }
  return tab;
}

// The list is the Owner-visible page picker. Only ordinary web pages are
// returned: devtools://, edge://, chrome:// and about: pages must never appear
// in AHA or the Web UI. Every page is enumerated (no silent truncation), with
// bounded concurrency so one wedged page does not serialize the whole list.
async function describePage(tab) {
  let page;
  try {
    page = tab.page;
    if (typeof page.isClosed === "function" && page.isClosed()) return null;
  } catch {
    return null;
  }
  let url = "";
  try {
    url = page.url();
  } catch {
    return null;
  }
  if (!/^https?:\/\//i.test(url)) return null;
  // Title and visibility are independent probes, so they start together.
  // The whole page description shares PAGE_METADATA_TIMEOUT_MS as its wait
  // budget: a wedged page costs one timeout instead of three serialized ones.
  const startedAt = Date.now();
  const titleProbe = settleWithin(() => page.title(), PAGE_METADATA_TIMEOUT_MS, "");
  const visibility = await settleWithin(
    () => page.evaluate(() => document.visibilityState),
    PAGE_METADATA_TIMEOUT_MS,
    "",
  );
  const active = visibility === "visible";
  // visibilityState is per page and cannot tell two browser windows apart: a
  // Profile with several windows has one visible tab in each. document.hasFocus
  // is per top-level browsing context, so only the foreground window's current
  // tab reports true. It is an independent field; `active` keeps its meaning.
  // Only a visible page can own the focus, so hidden or timed-out pages skip
  // the probe. It starts before the title settles and uses whatever budget is
  // left; a page without hasFocus, or one that throws, is not focused.
  let focusProbe = Promise.resolve(false);
  if (active) {
    focusProbe = settleWithin(
      () => page.evaluate(() => (typeof document.hasFocus === "function" ? document.hasFocus() === true : false)),
      Math.max(0, PAGE_METADATA_TIMEOUT_MS - (Date.now() - startedAt)),
      false,
    );
  }
  const [title, focusedValue] = await Promise.all([titleProbe, focusProbe]);
  return {id: tab.id, url, title, active, focused: focusedValue === true, hidden: visibility === "hidden"};
}

async function listSessionPages(session) {
  // Page events attach downloads promptly. Reconcile against the live
  // context too, so a missed event cannot permanently hide a native tab.
  const registered = new Set([...session.tabs.values()].map(tab => tab.page));
  if (!session.window) {
    for (const page of session.context.pages()) {
      if (!registered.has(page)) attachPage(session, page);
    }
  }
  const tabs = [...session.tabs.values()];
  const selection = session.activationSeq;
  const result = new Array(tabs.length);
  let next = 0;
  const worker = async () => {
    while (true) {
      const index = next++;
      if (index >= tabs.length) return;
      if (!session.window || await session.window.owns(tabs[index].page)) {
        const info = await describePage(tabs[index]);
        if (info) result[index] = {tab: tabs[index], info, group: await previewGroup(session, tabs[index], true)};
      }
    }
  };
  const workers = Math.min(8, Math.max(1, tabs.length));
  await Promise.all(Array.from({length: workers}, worker));
  const entries = result.filter(Boolean);
  // On an offscreen desktop more than one page in the SAME window can
  // report visible. Even hasFocus() may select the old start page after an
  // iframe loses focus. Prefer the host's explicit selection in that case.
  if (session.displayMode === "headed") {
    const groups = new Map();
    for (const entry of entries) {
      if (entry.group == null) continue;
      if (!groups.has(entry.group)) groups.set(entry.group, []);
      groups.get(entry.group).push(entry);
    }
    for (const group of groups.values()) {
      const visible = group.filter(entry => entry.info.active);
      const tracked = pickPreferredEntry(session, group);
      if (!tracked.tab.activationSeq) continue;
      if (visible.length === 1 && tracked.info.hidden && session.activationSeq === selection) {
        // A native switch can happen outside AHA.
        markTabActive(session, visible[0].tab);
      } else if (visible.length > 1 && tracked.info.active) {
        for (const entry of visible) {
          if (entry !== tracked) entry.info.active = entry.info.focused = false;
        }
      }
    }
  }
  // In headless/background Chromium, every tab can simultaneously report
  // visible/focused. Narrow ambiguous multi-focused (and headless multi-active)
  // results to the tracked foreground tab so clients do not fall back to a
  // backgrounded tabs[0] page whose compositor is throttled.
  const focusedEntries = entries.filter(entry => entry.info.focused);
  if (focusedEntries.length > 1) {
    const winner = pickPreferredEntry(session, focusedEntries);
    for (const entry of focusedEntries) {
      entry.info.focused = entry === winner;
      if (session.displayMode === "headless") entry.info.active = entry === winner;
    }
  } else if (session.displayMode === "headless" && focusedEntries.length === 0) {
    const activeEntries = entries.filter(entry => entry.info.active);
    if (activeEntries.length > 1) {
      const winner = pickPreferredEntry(session, activeEntries);
      for (const entry of activeEntries) {
        entry.info.active = entry === winner;
      }
    }
  }
  return entries.map(({info: {hidden, ...info}}) => info);
}

const FENCE_WAIT_TIMEOUT_MS = 5000;
const OPERATION_WAIT_TIMEOUT_MS = 30_000;

function gateError(code, message) {
  return Object.assign(new Error(message), {code});
}

// Per-session reader/writer gate. Mutating page operations hold a read slot
// until the Playwright call finishes; fence switches take the write slot and
// wait for all in-flight page operations. A write that cannot be isolated in
// time fails closed without changing the fence.
function createSessionGate() {
  let readers = 0;
  let writer = false;
  const readQueue = [];
  const writeQueue = [];
  const pump = () => {
    while (!writer && readQueue.length) {
      const request = readQueue.shift();
      readers++;
      clearTimeout(request.timer);
      request.resolve(() => { readers--; pump(); });
    }
    if (!writer && readers === 0 && writeQueue.length) {
      const request = writeQueue.shift();
      writer = true;
      clearTimeout(request.timer);
      request.resolve(() => { writer = false; pump(); });
    }
  };
  const acquire = (type, timeoutMs) => new Promise((resolve, reject) => {
    const request = {type, resolve};
    if (timeoutMs > 0) {
      request.timer = setTimeout(() => {
        const queue = type === "write" ? writeQueue : readQueue;
        const index = queue.indexOf(request);
        if (index < 0) return;
        queue.splice(index, 1);
        reject(gateError(type === "write" ? "browser_fence_timeout" : "browser_operation_busy",
          "timed out waiting for in-flight browser operations"));
      }, timeoutMs);
    }
    (type === "write" ? writeQueue : readQueue).push(request);
    pump();
  });
  return {acquire};
}

async function withSessionGate(session, type, timeoutMs, fn) {
  const release = await session.gate.acquire(type, timeoutMs);
  try {
    return await fn();
  } finally {
    release();
  }
}

// The session gate isolates fence switches; it deliberately allows concurrent
// readers. Page input, however, is a compound gesture (focus/click then type)
// that must not interleave with another input. This slot serializes whole
// actions/uploads for one browser session.
function createSerialSlot() {
  let tail = Promise.resolve();
  return {
    run(fn) {
      const next = tail.then(() => fn(), () => fn());
      tail = next.then(() => {}, () => {});
      return next;
    },
  };
}

const MAX_BOOKMARKS = 500;
const MAX_BOOKMARK_DEPTH = 8;
const MAX_BOOKMARK_FILE = 16 * 1024 * 1024;

function bookmarkPathError(message) {
  return Object.assign(new Error(message), {code: "browser_bookmarks_failed"});
}

// Edge stores bookmarks in <profile>/Default/Bookmarks. Only title, URL and
// folder names leave the host; the file path never appears in a response.
// Symlinked profiles/Default/Bookmarks are rejected so Profile A cannot read
// Profile B's file through a link or a .. traversal.
async function readProfileBookmarks(root, profileID, directory, beforeBookmarkOpen) {
  let rootReal;
  try {
    rootReal = await fs.realpath(root);
  } catch (error) {
    if (error && error.code === "ENOENT") return [];
    throw error;
  }
  let profileReal;
  try {
    profileReal = await fs.realpath(directory);
  } catch (error) {
    if (error && error.code === "ENOENT") return [];
    throw error;
  }
  if (dirname(profileReal) !== rootReal || basename(profileReal) !== profileID) {
    throw bookmarkPathError("profile directory resolves outside the profile root");
  }
  const defaultDir = join(profileReal, "Default");
  const file = join(defaultDir, "Bookmarks");
  let defaultStat;
  try {
    defaultStat = await fs.lstat(defaultDir);
  } catch (error) {
    if (error && error.code === "ENOENT") return [];
    throw error;
  }
  if (defaultStat.isSymbolicLink() || !defaultStat.isDirectory()) {
    throw bookmarkPathError("bookmark directory must be a real directory");
  }
  const defaultReal = await fs.realpath(defaultDir);
  if (defaultReal !== join(profileReal, "Default")) {
    throw bookmarkPathError("bookmark directory resolves outside the profile");
  }
  let fileStat;
  try {
    fileStat = await fs.lstat(file);
  } catch (error) {
    if (error && error.code === "ENOENT") return [];
    throw error;
  }
  if (fileStat.isSymbolicLink() || !fileStat.isFile()) {
    throw bookmarkPathError("bookmark file must be a real file");
  }
  if (fileStat.size > MAX_BOOKMARK_FILE) throw bookmarkPathError("bookmark file is too large");
  const realFile = await fs.realpath(file);
  if (realFile !== join(profileReal, "Default", "Bookmarks")) {
    throw bookmarkPathError("bookmark file resolves outside the profile");
  }
  if (typeof beforeBookmarkOpen === "function") {
    await beforeBookmarkOpen({profileID, directory});
  }
  const handle = await fs.open(file, fsConstants.O_RDONLY | fsConstants.O_NOFOLLOW);
  let raw;
  try {
    // Re-validate the actual opened object, not just the path. A parent
    // directory replaced between lstat and open changes the opened dev/ino and
    // the real path; fail closed instead of returning another Profile's data.
    const openedStat = await handle.stat();
    const sameFile = String(openedStat.dev) === String(fileStat.dev) &&
      String(openedStat.ino) === String(fileStat.ino) &&
      openedStat.size === fileStat.size &&
      openedStat.mtimeMs === fileStat.mtimeMs;
    if (!sameFile) throw bookmarkPathError("bookmark file identity changed during open");
    const defaultAfter = await fs.lstat(defaultDir);
    if (defaultAfter.isSymbolicLink() || !defaultAfter.isDirectory() ||
        String(defaultAfter.dev) !== String(defaultStat.dev) ||
        String(defaultAfter.ino) !== String(defaultStat.ino)) {
      throw bookmarkPathError("bookmark directory changed during open");
    }
    const realAfter = await fs.realpath(file);
    if (realAfter !== join(profileReal, "Default", "Bookmarks")) {
      throw bookmarkPathError("bookmark file moved outside the profile during open");
    }
    raw = await handle.readFile("utf8");
  } finally {
    await handle.close();
  }
  const parsed = JSON.parse(raw);
  const result = [];
  const walk = (node, folder, depth) => {
    if (!node || depth > MAX_BOOKMARK_DEPTH || result.length >= MAX_BOOKMARKS) return;
    if (node.type === "url") {
      const target = validateURL(node.url);
      if (!target) return;
      result.push({
        title: String(node.name || "").slice(0, 300),
        url: target,
        folder: String(folder || "").slice(0, 300),
      });
      return;
    }
    if (!Array.isArray(node.children)) return;
    const next = node.name ? (folder ? `${folder}/${String(node.name).slice(0, 120)}` : String(node.name).slice(0, 120)) : folder;
    for (const child of node.children) walk(child, next, depth + 1);
  };
  const roots = parsed && parsed.roots ? parsed.roots : {};
  for (const key of ["bookmark_bar", "other", "synced"]) {
    walk(roots[key], "", 0);
  }
  return result;
}

const OPERATION_DEADLINE_MAX_MS = 5 * 60 * 1000;
const OPERATION_CLOCK_SKEW_MS = 30 * 1000;

// Parse the per-operation fence without ever treating a malformed deadline as
// unlimited authority. Persistent session fences hold only the lease identity.
function parseOperationFence(value) {
  const raw = String(value || "");
  if (!raw) return null;
  const pipe = raw.indexOf("|");
  if (pipe >= 0) {
    if (pipe === 0 || raw.indexOf("|", pipe + 1) >= 0) return null;
    const identity = raw.slice(0, pipe);
    const deadlineText = raw.slice(pipe + 1);
    if (!identity || identity.includes("@") || !/^[0-9]+$/.test(deadlineText)) return null;
    const expiresAt = Number(deadlineText);
    if (!Number.isSafeInteger(expiresAt) || expiresAt <= 0) return null;
    return {identity, expiresAt};
  }
  // Legacy "<leaseID>@<expiry>" is accepted only with a strict numeric
  // deadline; a bare lease ID is not a valid mutation token.
  const at = raw.indexOf("@");
  if (at <= 0 || raw.indexOf("@", at + 1) >= 0) return null;
  const identity = raw.slice(0, at);
  const deadlineText = raw.slice(at + 1);
  if (!identity || identity.includes("|") || !/^[0-9]+$/.test(deadlineText)) return null;
  const expiresAt = Number(deadlineText);
  if (!Number.isSafeInteger(expiresAt) || expiresAt <= 0) return null;
  return {identity, expiresAt};
}

function fenceIdentity(fence) {
  const parsed = parseOperationFence(fence);
  if (parsed) return parsed.identity;
  const raw = String(fence || "");
  const pipe = raw.indexOf("|");
  if (pipe > 0) return raw.slice(0, pipe);
  const at = raw.lastIndexOf("@");
  return at > 0 ? raw.slice(0, at) : raw;
}

// A mutation holds its already-admitted lease for the duration of the
// Playwright call. The original fence token may expire while a
// close/navigate/open is in flight; the operation that was admitted while the
// token was live must still finish, so its expiry is suspended until fn()
// returns. The hold is local to this operation, so revocation/release still
// proceed through the session gate and are not blocked indefinitely.
function beginOperationHold(session, failHold) {
  if (!session.fence) return {fence: "", release() {}};
  if (typeof failHold === "function" ? failHold() : failHold) return null;
  return {fence: session.fence, release() {}};
}

// Returns "" when the call may proceed, otherwise the fence error code. The
// caller-provided deadline is a hint with a hard upper bound, never an
// unlimited lease: malformed, oversized or expired values fail closed.
function fenceStatus(session, supplied, hold = null) {
  if (!session.fence) return String(supplied || "").startsWith("browser_login_") ? "browser_fence_stale" : "";
  const parsed = parseOperationFence(supplied);
  if (!parsed) return "browser_fence_invalid";
  if (parsed.identity !== fenceIdentity(session.fence)) return "browser_fence_stale";
  const now = Date.now();
  if (parsed.expiresAt > now + OPERATION_DEADLINE_MAX_MS + OPERATION_CLOCK_SKEW_MS) {
    return "browser_fence_invalid";
  }
  const held = Boolean(hold && hold.fence === session.fence);
  if (parsed.expiresAt <= now && !held) return "browser_fence_expired";
  return "";
}

function fenceFailure(response, code) {
  if (code === "browser_fence_invalid") {
    return json(response, 400, fail(400, code, "operation fence deadline is invalid").body);
  }
  const message = code === "browser_fence_expired"
    ? "browser control lease expired"
    : code === "browser_lease_hold_failed"
      ? "browser lease hold could not be established"
      : "browser control lease changed";
  return json(response, 409, fail(409, code, message).body);
}

async function runMutation(response, session, suppliedFence, beforeMutation, failLeaseHold, fn) {
  try {
    return await withSessionGate(session, "read", OPERATION_WAIT_TIMEOUT_MS, async () => {
      let code = fenceStatus(session, suppliedFence);
      if (code) return fenceFailure(response, code);
      const hold = beginOperationHold(session, failLeaseHold);
      if (!hold) return fenceFailure(response, "browser_lease_hold_failed");
      try {
        if (typeof beforeMutation === "function") {
          await beforeMutation({session, fence: suppliedFence});
        }
        code = fenceStatus(session, suppliedFence, hold);
        if (code) return fenceFailure(response, code);
        // The callback receives the hold so a serialized operation can re-run
        // the fence check inside the execution slot.
        return await fn(hold);
      } finally {
        hold.release();
      }
    });
  } catch (error) {
    if (error && error.code === "browser_operation_busy") {
      return json(response, 409, fail(409, "browser_operation_busy", "browser is busy").body);
    }
    throw error;
  }
}

function sessionPayload(session, reused = false) {
  return {
    session: {
      id: session.id,
      profile_id: session.profileID,
      state: session.state,
      error: session.error || "",
      fence: session.fence || "",
      display_mode: session.displayMode,
      window_grants: [...session.windows.values()].filter(scope => !scope.retired).map(scope => scope.grant),
      window_tasks: Object.fromEntries([...session.windows.values()].map(scope => [scope.grant, scope.task])),
      reused,
    },
  };
}

function tabPayload(tab) {
  return {tab: {id: tab.id, url: tab.url, title: tab.title}};
}

// Playwright serializes screenshots. A capture already waiting on a
// replaced document can occupy its queue for the full five seconds. Stop
// waiting for that result immediately, but keep at most one such capture
// and one short-lived CDP read until Playwright releases the slot.
async function previewJPEG(tab) {
  const native = tab.page.viewportSize?.() === null && typeof tab.page.context?.().newCDPSession === "function";
  if (tab.pendingJPEG) return unclippedJPEG(tab, "recoveryJPEG");
  const shot = native ? unclippedJPEG(tab, "nativeJPEG") :
    withEmulatedSurface(tab.page, () => tab.page.screenshot({type:"jpeg", quality:FRAME_QUALITY, timeout:5000, scale:"css"}));
  tab.pendingJPEG = shot;
  const changed = new Promise(resolve => { tab.cancelPreview = () => resolve(null); });
  shot.finally(() => { tab.pendingJPEG = tab.cancelPreview = null; }).catch(() => {});
  return Promise.race([shot, changed]);
}

// Keep recovery independent of a stalled capture on the old document.
async function unclippedJPEG(tab, slot) {
  if (tab[slot]) return null;
  let expired = false, client;
  const read = (async () => {
    client = await tab.page.context().newCDPSession(tab.page);
    if (expired) {
      await client.detach().catch(() => {});
      return null;
    }
    const {data} = await client.send("Page.captureScreenshot", {
      format:"jpeg", quality:FRAME_QUALITY, fromSurface:true, captureBeyondViewport:false,
    });
    return Buffer.from(data,"base64");
  })();
  tab[slot] = read;
  read.finally(() => { tab[slot] = null; }).catch(() => {});
  try {
    return await settleWithin(() => read, 5000, null);
  } finally {
    expired = true;
    if (client) void client.detach().catch(() => {});
  }
}

// The frame is a screenshot of the page viewport, but its pixel size can differ
// from the CSS viewport (device scale factor, browser window resizing). AHA and
// the Web UI need the CSS viewport size that belongs to this exact image to map
// a click on the displayed, letterboxed picture back to page coordinates.
function sendFrame(response, buffer, cached, viewport, epoch, editorId, pasteTarget) {
  const headers = {
    "Content-Type": "image/jpeg",
    "Cache-Control": "no-store",
    "Content-Length": buffer.length,
    "X-AHA2-Second-Click": "1",
    "X-AHA2-Document": String(epoch),
    "X-AHA2-Editor": String(editorId || 0),
    "X-AHA2-Paste-Target": String(pasteTarget || 0),
    "X-AHA2-Frame-Cached": cached ? "1" : "0",
  };
  if (viewport && Number.isInteger(viewport.width) && Number.isInteger(viewport.height) &&
      viewport.width > 0 && viewport.height > 0) {
    headers["X-AHA2-Viewport-Width"] = String(viewport.width);
    headers["X-AHA2-Viewport-Height"] = String(viewport.height);
  }
  response.writeHead(200, headers);
  response.end(buffer);
}

// Inject browser discovery and display detection so tests can exercise the real routes.
export function createHostServer(options) {
  const {root, token, hostID = "local", chromium, browserExecutable: resolveBrowser, displayAvailable: canDisplay, onShutdown, fenceWaitTimeoutMs = FENCE_WAIT_TIMEOUT_MS, beforeBookmarkOpen, beforeMutation, failLeaseHold, downloadOptions = null} = options;
  if (!chromium || typeof chromium.launchPersistentContext !== "function") {
    throw new Error("createHostServer requires a Playwright-compatible chromium");
  }
  if (typeof resolveBrowser !== "function" || typeof canDisplay !== "function") {
    throw new Error("createHostServer requires browserExecutable and displayAvailable");
  }
  const state = new HostState(root);
  const authorized = request => {
    const header = String(request.headers.authorization || "");
    if (!header.startsWith("Bearer ")) return false;
    const supplied = Buffer.from(header.slice(7));
    const expected = Buffer.from(token);
    if (supplied.length !== expected.length) return false;
    return timingSafeEqual(supplied, expected);
  };

  // --no-startup-window keeps Chromium alive even with zero pages. Drain
  // only the same auto-launched session, under its window queue. A native
  // page (including about:blank) or a moved tab keeps the Profile alive.
  const draining = new Map();
  const closeIfEmpty = async session => {
    if (!session.autoOpen || state.get(session.profileID) !== session ||
        (session.fence && session.fence !== "shared") ||
        session.windows.size || session.context.pages().length) return;
    const closing = closeSession(session.profileID, "task_windows_closed");
    draining.set(session.profileID, closing);
    try {
      await closing;
    } finally {
      draining.delete(session.profileID);
    }
  };

  // A scoped session ID is understood only by this host instance. All tab,
  // frame and download routes, including reads, must resolve the same scope.
  const dropWindow = async (session, scope) => {
    if (scope.closing) return scope.closing;
    clearTimeout(scope.timer);
    scope.retired = true;
    scope.fence = "released:" + scope.grant;
    for (const tab of scope.tabs.values()) { cancelPaste(tab); forgetEditor(tab); tab.view?.close(); }
    scope.closing = withSessionGate(scope, "write", fenceWaitTimeoutMs, async () => {
      await scope.window?.close();
      await scope.downloads.close();
      if (session.windows.get(scope.id) === scope) {
        session.windows.delete(scope.id);
        if (session.fence === "shared") await closeIfEmpty(session);
      }
    }).catch(error => {
      scope.closing = null;
      scope.timer = setTimeout(() => void session.windowOps.run(() => dropWindow(session, scope)).catch(() => {}), 1000);
      scope.timer.unref();
      throw error;
    });
    return scope.closing;
  };

  const manageWindow = async (session, body, response) => {
    const {session_id, grant_id, task_id, expires_at, action} = body;
    if (session_id !== session.id || typeof grant_id !== "string" || !/^browser_grant_[A-Za-z0-9_-]{1,128}$/.test(grant_id) ||
        typeof task_id !== "string" || !task_id) return fenceFailure(response, "browser_fence_invalid");
    const id = session.id + "#" + grant_id;
    let scope = session.windows.get(id);
    if (scope && scope.task !== task_id) return fenceFailure(response, "browser_fence_stale");
    if (action === "release") {
      if (scope) await dropWindow(session, scope);
      return json(response, 200, {ok: true});
    }
    if (action !== "open" || !Number.isSafeInteger(expires_at) || expires_at < 0 ||
        (expires_at && expires_at <= Date.now())) return fenceFailure(response, "browser_fence_invalid");
    if (session.fence !== body.expected_fence || scope?.retired || session.state !== "ready") {
      return fenceFailure(response, "browser_fence_stale");
    }
    if (!scope) {
      const previous = session.fence;
      session.fence = "shared";
      scope = {
        id, profileID: session.profileID, grant: grant_id, task: task_id,
        displayMode: session.displayMode, activeTabId: "", activationSeq: 0,
        tabs: new Map(), gate: createSessionGate(), inputSlot: session.inputSlot, fence: grant_id,
        uploads: session.uploads,
        downloads: createDownloadStore(root, session.profileID, session.id + "-" + grant_id),
      };
      const firstAutoWindow = session.autoOpen && !session.context.pages().length;
      const empty = () => void session.windowOps.run(() => dropWindow(session, scope)).catch(() => {});
      try {
        scope.window = await createTaskWindow(session.context, page => attachPage(scope, page, "", {activate: true}), empty, session.autoOpen);
        if (session.state !== "ready") throw new Error("session closed");
        scope.context = scope.window;
        session.windows.set(id, scope);
        clearTimeout(session.startTimer);
        session.startTimer = null;
      } catch {
        session.fence = previous;
        await scope.window?.close();
        await scope.downloads.close();
        // A target appeared during a failed windowless start. It may now
        // belong to the Owner. Never trigger the exclusive fallback on it.
        if (firstAutoWindow && session.context.pages().length) {
          return json(response, 409, fail(409, "browser_session_changed", "unverified window at startup").body);
        }
        return json(response, 409, fail(409, "browser_window_unsupported", "cannot verify a separate window").body);
      }
    }
    clearTimeout(scope.timer);
    scope.expiry = expires_at;
    if (expires_at) {
      scope.timer = setTimeout(() => {
        void session.windowOps.run(() => {
          if (scope.expiry === expires_at) return dropWindow(session, scope);
        }).catch(() => {});
      }, Math.max(0, expires_at - Date.now()));
      scope.timer.unref();
    }
    return json(response, 200, {ok: true});
  };

  const closeSession = async (profileID, reason) => {
    const session = state.get(profileID);
    if (!session) return false;
    session.state = "closed";
    clearTimeout(session.startTimer);
    state.sessions.delete(profileID);
    await Promise.allSettled([...session.windows.values()].map(scope => dropWindow(session, scope)));
    try {
      await session.context.close();
    } catch {
      // The browser may already be gone; the lock still has to be released.
    }
    // Download artifacts are scoped to this browser session. Remove the
    // directory so a later session cannot address an old Task's files.
    try {
      await session.downloads.close();
    } catch {
      // Cleanup is best-effort; the directory is outside every profile.
    }
    await session.uploads.close();
    await state.locks.release(session.lock);
    console.log(`session closed profile=${profileID} reason=${reason}`);
    return true;
  };

  const route = async (request, response) => {
    if (request.url === "/v1/health" && request.method === "GET") {
      if (!authorized(request)) return json(response, 401, fail(401, "host_unauthorized", "invalid host token").body);
      const browsers = browserKinds.filter(kind => resolveBrowser(kind));
      return json(response, 200, {
        host_id: hostID,
        version: VERSION,
        platform: process.platform,
        edge_available: browsers.includes("edge"),
        browsers,
        session_modes: Object.fromEntries([...state.sessions].map(([id, session]) => [id, session.displayMode])),
        active_profiles: [...state.sessions.keys()],
      });
    }
    if (!authorized(request)) {
      return json(response, 401, fail(401, "host_unauthorized", "invalid host token").body);
    }
    // AHA's supervisor asks the host to close every browser session and exit
    // before it falls back to killing the process tree.
    if (request.url === "/v1/shutdown" && request.method === "POST") {
      await shutdown();
      json(response, 202, {ok: true});
      if (typeof onShutdown === "function") {
        setTimeout(() => {
          try {
            onShutdown();
          } catch {
            // The supervisor still has the process kill as a fallback.
          }
        }, 10);
      }
      return;
    }
    const url = new URL(request.url, `http://${LOOPBACK}`);
    const parts = url.pathname.split("/").filter(Boolean);
    if (parts[0] !== "v1" || parts[1] !== "profiles" || !safeProfileID(parts[2])) {
      return json(response, 404, fail(404, "not_found", "unknown route").body);
    }
    const profileID = parts[2];
    const directory = profileDir(root, profileID);
    if (!directory) {
      return json(response, 400, fail(400, "browser_profile_invalid", "invalid profile id").body);
    }
    let body = {};
    const isStreamUpload = request.method === "POST" && parts[3] === "tabs" &&
      parts.length === 7 && parts[5] === "uploads" && parts[6] === "stream";
    if (request.method === "POST" && !isStreamUpload) {
      const isUpload = parts[3] === "tabs" && parts.length === 6 && parts[5] === "uploads";
      const isCookieImport = parts[3] === "cookies" && parts.length === 4;
      const limit = isUpload ? MAX_UPLOAD_BODY_BYTES : isCookieImport ? MAX_COOKIE_BODY : MAX_BODY;
      try {
        body = await readJSON(request, limit);
      } catch {
        const code = isUpload ? "browser_upload_invalid" : isCookieImport ? "browser_cookie_invalid" : "invalid_json";
        return json(response, 400, fail(400, code, "invalid request body").body);
      }
    }

    // /v1/profiles/{id}/session
    if (parts[3] === "session" && parts.length === 4) {
      // Closing the last tab queues a window release. Don't return its old
      // session ID or race the directory lock on an immediate reopen.
      const current = state.get(profileID);
      if (request.method !== "DELETE") {
        if (current?.autoOpen) await current.windowOps.run(() => {});
        if (draining.has(profileID)) await draining.get(profileID);
      }
      if (request.method === "GET") {
        const session = state.get(profileID);
        if (!session) return json(response, 404, fail(404, "browser_session_not_found", "no active session").body);
        return json(response, 200, sessionPayload(session));
      }
      if (request.method === "POST") {
        const browserKind = body.browser_kind;
        if (!browserKinds.includes(browserKind)) {
          return json(response, 400, fail(400, "browser_kind_unsupported", "unsupported browser kind").body);
        }
        const existing = state.get(profileID);
        if (existing) {
          if (existing.browserKind !== browserKind) return json(response, 409, fail(409, "browser_kind_mismatch", "profile browser differs").body);
          return json(response, 200, sessionPayload(existing, true));
        }
        const binary = resolveBrowser(browserKind);
        if (!binary) {
          return json(response, 503, fail(503, "browser_" + browserKind + "_unavailable", "selected browser not found").body);
        }
        let lock = null;
        try {
          lock = await state.locks.acquire(profileID);
        } catch (error) {
          const code = error && error.code === "browser_profile_locked" ? "browser_profile_locked" : "browser_profile_unavailable";
          return json(response, 409, fail(409, code,
            "该 Profile 的用户数据目录已被另一个浏览器进程占用").body);
        }
        const sessionID = `host-session-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 8)}`;
        // Chromium writes raw download artifacts here (allowAndName). The
        // store copies each artifact into the controlled directory and removes
        // the raw copy; it never enforces a size or count quota.
        const rawDownloads = join(root, ".downloads", profileID, sessionID, "raw");
        try {
          await fs.mkdir(rawDownloads, {recursive: true, mode: 0o700});
          const autoOpen = body.auto_open === true;
          const {context, displayMode} = await launchBrowser(chromium, directory, {
            autoOpen,
            executablePath: binary, downloadsPath: rawDownloads,
            // Edge's download flyout creates a transient target that can
            // crash Playwright 1.49 when its parent window closes.
            args: browserKind === "edge" ? ["--disable-features=msEdgeSidebar,msDownloadsHub"] : [],
          }, await canDisplay());
          const session = {
            browserKind, displayMode, autoOpen,
            id: sessionID,
            profileID,
            state: "ready",
            context,
            tabs: new Map(),
            activeTabId: "",
            activationSeq: 0,
            windows: new Map(),
            windowOps: createSerialSlot(),
            uploads: createUploadStore(root, profileID),
            downloads: createDownloadStore(root, profileID, sessionID,
              {...(downloadOptions || {}), rawDir: rawDownloads}),
            lock,
            fence: "",
            gate: createSessionGate(),
            inputSlot: createSerialSlot(),
          };
          // A normal persistent context starts with a page and the Owner can
          // open more at any time. Register them now and on every new page so a
          // later Task binding can address the page the Owner is looking at.
          try {
            for (const page of context.pages()) attachPage(session, page);
          } catch {
            // Older test doubles may not implement pages(); tab open still works.
          }
          try {
            context.on("page", page => {
              attachPage(session, page, "", {activate: true});
              if (autoOpen) page.on("close", () => {
                if (!session.windows.size && !session.startTimer) {
                  void session.windowOps.run(() => closeIfEmpty(session)).catch(() => {});
                }
              });
            });
          } catch {
            // Listener support is optional for injected fakes.
          }
          context.on("close", () => {
            if (state.get(profileID) === session) {
              clearTimeout(session.startTimer);
              state.sessions.delete(profileID);
              session.state = "closed";
              for (const scope of session.windows.values()) void dropWindow(session, scope).catch(() => {});
              const cleanup = session.uploads.close().then(() => state.locks.release(lock));
              draining.set(profileID, cleanup);
              void cleanup.finally(() => draining.delete(profileID));
              void session.downloads.close().catch(() => {});
              console.log(`browser window closed profile=${profileID}`);
            }
          });
          state.sessions.set(profileID, session);
          if (autoOpen) {
            // Also cover a client interrupted between /session and /windows.
            session.startTimer = setTimeout(() => {
              session.startTimer = null;
              void session.windowOps.run(() => {
                if (!session.fence) return closeIfEmpty(session);
              }).catch(() => {});
            }, options.autoOpenTimeoutMs ?? 60_000);
            session.startTimer.unref();
          }
          console.log(`session opened profile=${profileID}`);
          return json(response, 200, sessionPayload(session));
        } catch (error) {
          await fs.rm(rawDownloads, {recursive: true, force: true}).catch(() => {});
          await state.locks.release(lock);
          // Raw Playwright text can contain the user-data directory or Edge
          // executable path; keep it in the host-local log only, sanitized.
          console.error(`browser launch failed profile=${profileID} diagnostic=${diagnostics(error, root, binary)}`);
          if (/No usable sandbox|running as root without --no-sandbox|failed to move to new namespace|sandbox.*operation not permitted/i.test(String(error))) {
            return json(response, 503, fail(503, "browser_sandbox_unavailable", "browser sandbox unavailable").body);
          }
          return json(response, 500, fail(500, "browser_launch_failed",
            "浏览器启动失败，请查看浏览器宿主本地日志").body);
        }
      }
      if (request.method === "DELETE") {
        const closed = await closeSession(profileID, "owner_closed");
        if (!closed) return json(response, 404, fail(404, "browser_session_not_found", "no active session").body);
        return json(response, 200, {ok: true});
      }
    }

    if (parts[3] === "windows" && parts.length === 4 && request.method === "POST") {
      const session = state.get(profileID);
      if (!session) return json(response, 404, fail(404, "browser_session_not_found", "no active session").body);
      return session.windowOps.run(async () => {
        session.switching = true;
        try {
          return await withSessionGate(session, "write", fenceWaitTimeoutMs, () => manageWindow(session, body, response));
        } catch {
          return fenceFailure(response, "browser_fence_timeout");
        } finally {
          session.switching = false;
        }
      });
    }

    // /v1/profiles/{id}/fence
    if (parts[3] === "fence" && parts.length === 4 && request.method === "POST") {
      const session = state.get(profileID);
      if (!session) return json(response, 404, fail(404, "browser_session_not_found", "no active session").body);
      const suppliedSession = String(body.session_id || "");
      if (suppliedSession && suppliedSession !== session.id) {
        return json(response, 409, fail(409, "browser_session_changed", "session id mismatch").body);
      }
      if (session.switching || session.windows.size) return fenceFailure(response, "browser_fence_stale");
      const expected = String(body.expected_fence || "");
      const nextFence = String(body.fence || "");
      if ((session.fence || "") !== expected) return fenceFailure(response, "browser_fence_stale");
      // Invalidate the old fence immediately so paused operations abort at
      // their side-effect boundary, then wait for in-flight operations. New
      // readers may still run (and fail if their fence is stale), which lets
      // the next holder take a snapshot while an old operation is paused.
      session.fence = nextFence;
      for (const tab of session.tabs.values()) { cancelPaste(tab); forgetEditor(tab); tab.view?.close(); }
      try {
        const release = await session.gate.acquire("write", fenceWaitTimeoutMs);
        session.autoOpen = false; // Owner login or exclusive control took over.
        clearTimeout(session.startTimer);
        release();
        return json(response, 200, {ok: true});
      } catch (error) {
        if (error && error.code === "browser_fence_timeout") {
          if (session.fence === nextFence) session.fence = expected;
          return json(response, 409, fail(409, "browser_fence_timeout", "timed out waiting for in-flight browser operations").body);
        }
        throw error;
      }
    }

    const parent = state.get(profileID);
    if (!parent) return json(response, 404, fail(404, "browser_session_not_found", "no active session").body);
    const suppliedSession = String(body.session_id || request.headers["x-aha2-session-id"] || url.searchParams.get("session_id") || "");
    const session = parent.windows.get(suppliedSession) || parent;
    if (suppliedSession && suppliedSession !== session.id) {
      return json(response, 409, fail(409, "browser_session_changed", "session id mismatch").body);
    }
    if (session.fence === "shared" || session.switching || session.retired || (session.expiry && session.expiry <= Date.now()) ||
        (session.window && !["tabs", "downloads", "bookmarks", "cookies"].includes(parts[3]))) {
      return fenceFailure(response, "browser_fence_stale");
    }

    // /v1/profiles/{id}/bookmarks
    if (parts[3] === "bookmarks" && parts.length === 4 && request.method === "GET") {
      try {
        return json(response, 200, {bookmarks: await readProfileBookmarks(root, profileID, directory, beforeBookmarkOpen)});
      } catch (error) {
        console.error(`bookmarks failed profile=${profileID} diagnostic=${diagnostics(error, root, "")}`);
        return json(response, 502, fail(502, "browser_bookmarks_failed", "读取收藏夹失败").body);
      }
    }

    // /v1/profiles/{id}/downloads[/{download}]
    if (parts[3] === "downloads" && parts.length >= 4 && parts.length <= 5) {
      if (parts.length === 4 && request.method === "GET") {
        try {
          const downloads = await session.downloads.list(session.fence);
          const inProgress = await session.downloads.listInProgress(session.fence);
          return json(response, 200, {
            downloads,
            in_progress: inProgress,
            in_progress_count: inProgress.length,
          });
        } catch {
          return json(response, 502, fail(502, "browser_download_failed", "读取下载列表失败").body);
        }
      }
      if (parts.length === 4 && request.method === "DELETE") {
        await session.downloads.clear();
        return json(response, 200, {ok: true});
      }
      if (parts.length === 5 && request.method === "GET") {
        let item = null;
        try {
          item = await session.downloads.open(parts[4], session.fence);
        } catch {
          item = null;
        }
        if (!item) {
          return json(response, 404, fail(404, "browser_download_not_found", "download not found").body);
        }
        response.writeHead(200, {
          "Content-Type": "application/octet-stream",
          "Content-Length": item.size,
          "Cache-Control": "no-store",
          "X-Content-Type-Options": "nosniff",
          "X-AHA2-Download-Filename": encodeURIComponent(item.entry.name),
        });
        // Never materialize the file in the host process. Destroy the read
        // stream when the client goes away or the response fails so a large
        // download cannot keep a file descriptor open.
        const stream = item.stream;
        response.on("close", () => {
          if (!stream.destroyed) stream.destroy();
        });
        stream.on("error", () => {
          if (!response.writableEnded) response.destroy();
        });
        stream.pipe(response);
        return;
      }
    }

    // /v1/profiles/{id}/cookies
    if (parts[3] === "cookies" && parts.length === 4) {
      // Shared windows share the persistent profile's BrowserContext cookies
      // while still enforcing per-grant fence/session boundaries on `session`.
      const cookieContext = parent.context;
      if (request.method === "GET") {
        const targetURL = validateURL(url.searchParams.get("url") || "");
        const rawDomain = String(url.searchParams.get("domain") || "").trim();
        if (!targetURL && !rawDomain) {
          return json(response, 400, fail(400, "browser_cookie_invalid", "url or domain is required").body);
        }
        let domain = "";
        try {
          if (rawDomain) domain = normalizeCookieDomain(rawDomain);
        } catch {
          return json(response, 400, fail(400, "browser_cookie_invalid", "invalid cookie domain").body);
        }
        let cookies;
        try {
          const raw = targetURL
            ? await cookieContext.cookies([targetURL])
            : await cookieContext.cookies();
          cookies = (Array.isArray(raw) ? raw : []).map(exportCookie);
        } catch {
          return json(response, 502, fail(502, "browser_cookie_export_failed", "读取 Cookie 失败").body);
        }
        if (domain) cookies = cookies.filter(cookie => cookieDomainMatches(cookie.domain, domain));
        let truncated = false;
        if (cookies.length > MAX_COOKIES) {
          cookies = cookies.slice(0, MAX_COOKIES);
          truncated = true;
        }
        return json(response, 200, {cookies, truncated});
      }
      if (request.method === "POST") {
        let cookies;
        try {
          if (!Array.isArray(body.cookies) || body.cookies.length < 1 || body.cookies.length > MAX_COOKIES) {
            throw new Error("invalid cookie count");
          }
          cookies = body.cookies.map(cookie => normalizeCookie(cookie));
        } catch {
          return json(response, 400, fail(400, "browser_cookie_invalid", "invalid cookie body").body);
        }
        return runMutation(response, session, body.fence, beforeMutation, failLeaseHold, async () => {
          if (session.window && session.retired) return fenceFailure(response, "browser_fence_stale");
          try {
            if (typeof cookieContext.addCookies !== "function") throw new Error("cookies unavailable");
            await cookieContext.addCookies(cookies.map(toPlaywrightCookie));
            return json(response, 200, {count: cookies.length});
          } catch {
            // Never include a cookie value in the response or a log line.
            return json(response, 502, fail(502, "browser_cookie_import_failed", "写入 Cookie 失败").body);
          }
        });
      }
    }

    // /v1/profiles/{id}/tabs and /v1/profiles/{id}/tabs/{tab}[/...]
    if (parts[3] === "tabs") {
      if (parts.length === 4 && request.method === "GET") {
        try {
          return json(response, 200, {tabs: await listSessionPages(session)});
        } catch (error) {
          console.error(`tab list failed profile=${profileID} diagnostic=${diagnostics(error, root, "")}`);
          return json(response, 502, fail(502, "browser_tab_list_failed", "读取当前页面失败").body);
        }
      }
      if (parts.length === 4 && request.method === "POST") {
        const target = validateURL(body.url);
        if (!target) return json(response, 400, fail(400, "browser_url_invalid", "only http/https URLs are accepted").body);
        return runMutation(response, session, body.fence, beforeMutation, failLeaseHold, async () => {
          try {
            const id = newTabID();
            const opened = await openTabPage(session.context, target, id);
            const tab = attachPage(session, opened.page, id, {activate: true});
            tab.url = opened.url;
            tab.title = opened.title;
            return json(response, 201, tabPayload(tab));
          } catch (error) {
            // Do not reference Edge here: this path must work even when the
            // failure happened outside a launch, and the variable does not exist
            // in this scope.
            console.error(`tab open failed profile=${profileID} diagnostic=${diagnostics(error, root, "")}`);
            return json(response, 502, fail(502, "browser_navigation_failed",
              "页面打开失败或超时").body);
          }
        });
      }
      const tab = parts[4] ? session.tabs.get(parts[4]) : null;
      const owns = () => tab.view && tab.view.id === body.view_id
        ? tab.view.owns() : session.window.owns(tab.page);
      if (!tab || (session.window && !await owns()) ||
          ((session.window || session.fence.startsWith("browser_login_")) && !validateURL(tab.page.url()))) {
        return json(response, 404, fail(404, "browser_tab_not_found", "tab not found").body);
      }
      // A page may have moved while this request waited behind the gate.
      const stillOwned = async () => await owns() && !session.retired && validateURL(tab.page.url());
      if (parts.length === 5 && request.method === "DELETE") {
        const closed = await runMutation(response, session, url.searchParams.get("fence") || "", beforeMutation, failLeaseHold, async () => {
          if (session.window && !await stillOwned()) return fenceFailure(response, "browser_fence_stale");
          await tab.page.close().catch(() => {});
          session.tabs.delete(tab.id);
          refreshActiveTabAfterClose(session, tab.id);
          return true;
        });
        if (!closed) return;
        // onEmpty takes the scope's write gate. Wait only after releasing
        // the read gate above, so a successful last close includes cleanup.
        if (parent.autoOpen && session.window && !session.tabs.size) await parent.windowOps.run(() => {});
        return json(response, 200, {ok: true});
      }
      if (parts.length === 6 && parts[5] === "navigate" && request.method === "POST") {
        const target = validateURL(body.url);
        if (!target) return json(response, 400, fail(400, "browser_url_invalid", "only http/https URLs are accepted").body);
        return runMutation(response, session, body.fence, beforeMutation, failLeaseHold, async () => {
          if (session.window && !await stillOwned()) return fenceFailure(response, "browser_fence_stale");
          try {
            const navigated = await navigatePage(tab.page, target);
            tab.url = navigated.url;
            tab.title = navigated.title;
            tab.frame = null;
            tab.framePending = null;
            // A document change invalidates every element ref from the old page.
            tab.refGeneration += 1;
            tab.refsAt = 0;
            return json(response, 200, tabPayload(tab));
          } catch (error) {
            console.error(`tab navigation failed profile=${profileID} diagnostic=${diagnostics(error, root, "")}`);
            return json(response, 502, fail(502, "browser_navigation_failed",
              "页面打开失败或超时").body);
          }
        });
      }
      if (parts.length === 6 && parts[5] === "activate" && request.method === "POST") {
        return runMutation(response, session, body.fence, beforeMutation, failLeaseHold, async () => {
          if (session.window && !await stillOwned()) return fenceFailure(response, "browser_fence_stale");
          try {
            await tab.page.bringToFront();
            markTabActive(session, tab);
            return json(response, 200, tabPayload(tab));
          } catch (error) {
            console.error(`tab activate failed profile=${profileID} diagnostic=${diagnostics(error, root, "")}`);
            return json(response, 502, fail(502, "browser_activation_failed", "切换浏览器页面失败").body);
          }
        });
      }
      if (parts.length === 6 && parts[5] === "view" && request.method === "GET") {
        const id = request.headers["x-aha2-view"];
        const fence = request.headers["x-aha2-grant"];
        if (!id || !fence || fence !== session.fence || suppliedSession !== session.id || tab.view) {
          return fenceFailure(response, "browser_fence_stale");
        }
        const valid = async client => await previewSelected(session, tab) && (!session.window ||
          (await session.window.owns(tab.page, client) && validateURL(tab.page.url()))) &&
          state.get(profileID) === parent && !session.retired && !session.switching &&
          session.fence === fence && (!session.expiry || session.expiry > Date.now()) &&
          session.tabs.get(tab.id) === tab && isTabPageLive(tab);
        return openView({tab, session, response, id, valid, maxBytes:MAX_FRAME_BYTES,
          bindDocument: ["epoch32","editor32","paste32"].includes(request.headers["x-aha2-view-format"]),
          bindEditor: ["editor32","paste32"].includes(request.headers["x-aha2-view-format"]),
          bindPaste: request.headers["x-aha2-view-format"] === "paste32"});
      }
      if (parts.length === 6 && parts[5] === "frame" && request.method === "GET") {
        // Read-only preview: one JPEG of the page viewport. Frames are throttled
        // to FRAME_MIN_INTERVAL_MS and reused while the tab is unchanged, so a
        // fast client cannot turn into an unbounded screenshot loop.
        const epoch = tab.documentEpoch;
        if (!await previewSelected(session, tab)) {
          return json(response, 409, fail(409, "browser_tab_not_active", "页面在后台，请切换到该标签页后重试").body);
        }
        const now = Date.now();
        if (tab.frame && now - tab.frame.at < FRAME_MIN_INTERVAL_MS) {
          return sendFrame(response, tab.frame.buffer, true, tab.frame.viewport, tab.documentEpoch, tab.frame.editorId, tab.frame.pasteTarget);
        }
        try {
          if (!tab.framePending) {
            const visibility = await settleWithin(
              () => tab.page.evaluate(() => document.visibilityState), PAGE_METADATA_TIMEOUT_MS, "",
            );
            if (visibility === "hidden") {
              return json(response, 409, fail(409, "browser_tab_not_active",
                "页面在后台，请切换到该标签页后重试").body);
            }
          }
          if (!tab.framePending) {
            const capture = (async () => {
              // Read the CSS viewport together with the screenshot. The image
              // pixel size may include a device scale factor; the Web UI uses
              // both sizes as a ratio, so DPI never has to be guessed.
              const viewportProbe = (async () => {
                try {
                  // A wedged page must not hold the whole frame request; the
                  // same short budget as the other page metadata probes.
                  const size = await settleWithin(() => tab.page.evaluate(() => ({
                    width: Math.round(Number(window.innerWidth || document.documentElement?.clientWidth || 0)),
                    height: Math.round(Number(window.innerHeight || document.documentElement?.clientHeight || 0)),
                  })), PAGE_METADATA_TIMEOUT_MS, null);
                  if (size && Number.isInteger(size.width) && Number.isInteger(size.height) &&
                      size.width > 0 && size.height > 0) {
                    return {width: size.width, height: size.height};
                  }
                } catch {
                  // Fallback to Playwright's tracked viewportSize below.
                }
                try {
                  const fallback = typeof tab.page.viewportSize === "function" ? tab.page.viewportSize() : null;
                  if (fallback && Number.isInteger(fallback.width) && Number.isInteger(fallback.height) &&
                      fallback.width > 0 && fallback.height > 0) {
                    return {width: fallback.width, height: fallback.height};
                  }
                } catch {
                  // No valid viewport: callers receive 0 and fail closed for
                  // coordinate scaling instead of guessing from image pixels.
                }
                return {width: 0, height: 0};
              })();
              const editor = await captureEditor(tab);
              const [buffer, viewport] = await Promise.all([
                // Recovery images can use device pixels. Always pair
                // the actual image with its explicit CSS viewport.
                previewJPEG(tab),
                viewportProbe,
              ]);
              if (epoch !== tab.documentEpoch) return null;
              if (!Buffer.isBuffer(buffer) || buffer.length === 0) {
                throw new Error("browser screenshot returned no data");
              }
              if (buffer.length > MAX_FRAME_BYTES) {
                throw new Error("browser screenshot exceeded the frame size limit");
              }
              const pasteTarget = await confirmEditor(tab, editor, epoch);
              // Focus moved while the pixels were being read. Discard this
              // capture instead of publishing a new field with the old ID.
              if (editor ? !pasteTarget : await captureEditor(tab)) return null;
              return {buffer, viewport, pasteTarget, editorId:editor?.continuous ? pasteTarget : 0};
            })();
            tab.framePending = capture;
            capture.finally(() => {
              if (tab.framePending === capture) tab.framePending = null;
            }).catch(() => {});
          }
          const result = await tab.framePending;
          if (!await previewSelected(session, tab) || (session.window && !await stillOwned())) {
            return json(response, 409, fail(409, "browser_tab_not_active", "页面已切换").body);
          }
          if (!result || epoch !== tab.documentEpoch) {
            return json(response, 409, fail(409, "browser_document_changed", "页面已更新").body);
          }
          const {buffer, viewport, editorId, pasteTarget} = result;
          tab.frame = {at: Date.now(), buffer, viewport, editorId, pasteTarget};
          return sendFrame(response, buffer, false, viewport, epoch, editorId, pasteTarget);
        } catch (error) {
          console.error(`tab frame failed profile=${profileID} diagnostic=${diagnostics(error, root, "")}`);
          const timedOut = error && (error.name === "TimeoutError" || /Timeout \d+ms exceeded/i.test(String(error.message || "")));
          const liveTabs = [...session.tabs.values()].filter(isTabPageLive);
          if (timedOut && liveTabs.length > 1 && session.activeTabId !== tab.id) {
            return json(response, 409, fail(409, "browser_tab_not_active",
              "页面在后台或暂未前置，请切换到该标签页后重试").body);
          }
          return json(response, 502, fail(502, "browser_frame_failed", "读取页面画面失败").body);
        }
      }
      if (parts.length === 6 && parts[5] === "snapshot" && request.method === "GET") {
        try {
          const current = {url: tab.page.url(), title: await tab.page.title()};
          // Structured text and a bounded element list only: no cookies,
          // storage, input values, HTML or CDP URL leave the host.
          const text = await tab.page.evaluate(limit => {
            const body = document.body ? document.body.innerText : "";
            return String(body || "").slice(0, limit);
          }, MAX_SNAPSHOT_TEXT);
          let elements = [];
          try {
            tab.refGeneration += 1;
            tab.refsAt = Date.now();
            elements = await captureElements(tab.page, `e${tab.refGeneration}-`);
          } catch {
            // A page that cannot be introspected still yields its text; every
            // earlier ref is stale because the generation advanced.
            elements = [];
          }
          return json(response, 200, {snapshot: {...current, text, elements}});
        } catch (error) {
          console.error(`tab snapshot failed profile=${profileID} diagnostic=${diagnostics(error, root, "")}`);
          return json(response, 502, fail(502, "browser_snapshot_failed",
            "读取页面失败").body);
        }
      }
      if (parts.length === 6 && parts[5] === "actions" && request.method === "POST") {
        let action = null;
        try {
          action = normalizeAction(body);
        } catch (error) {
          const code = error && error.code ? error.code : "browser_action_invalid";
          return json(response, 400, fail(400, code, "invalid page action").body);
        }
        return runMutation(response, session, body.fence, beforeMutation, failLeaseHold, async hold => {
          // Serialize the whole focused-click/type sequence. The session gate
          // admits concurrent readers for fence isolation, so it cannot order
          // two input gestures by itself.
          return session.inputSlot.run(async () => {
            // The fence may have changed while this request waited in the
            // slot; re-check before touching the page.
            if (session.window && !await stillOwned()) return fenceFailure(response, "browser_fence_stale");
            const fenceCode = fenceStatus(session, body.fence, hold);
            if (fenceCode) return fenceFailure(response, fenceCode);
            try {
              if (!body.view_id && (body.width || body.height)) {
                const size = await viewport(tab.page);
                if (size.width !== body.width || size.height !== body.height ||
                    !await previewSelected(session, tab)) {
                  return json(response, 400, fail(400, "browser_action_invalid", "viewport changed").body);
                }
                if ((session.window && !await stillOwned()) || fenceStatus(session, body.fence, hold)) {
                  return fenceFailure(response, "browser_fence_stale");
                }
              }
              const view = tab.view;
              if (body.view_id && (!view || view.id !== body.view_id)) return fenceFailure(response, "browser_fence_stale");
              const epoch = body.document_epoch ?? tab.documentEpoch;
              // A child-only navigation may leave a previously presented
              // top-level editor intact. No pointer/shortcut/paste exception.
              const editor = body.editor_id && tab.editor;
              const bound = editor?.continuous && editor.id === body.editor_id && action.kind === "text" &&
                body.width && body.height && body.document_epoch && editor.first &&
                epoch >= editor.first && epoch <= tab.documentEpoch && (!body.view_id || view.bindEditor);
              const paste = action.kind === "paste" || action.kind === "paste_chunk";
              const target = paste && tab.editor;
              if ((paste && (!target || !target.first || target.id !== body.paste_target ||
                  target.first > epoch || (body.view_id && !view.bindPaste))) ||
                  (body.editor_id && !bound) || (!bound && epoch !== tab.documentEpoch) ||
                  (body.view_id && view.bindDocument && !body.document_epoch)) {
                return json(response, 409, fail(409, "browser_document_changed", "document changed").body);
              }
              const selection = session.activationSeq;
              const checkInput = body.view_id || body.width ? (nextCell = false) => {
                if ((paste && !nextCell && tab.editor !== target) || (bound ? tab.editor !== editor : epoch !== tab.documentEpoch) || selection !== session.activationSeq || (body.view_id && !view.active())) {
                  throw Object.assign(new Error("document changed"), {code:"browser_document_changed"});
                }
              } : undefined;
              const perform = () => {
                if (action.kind !== "paste_chunk") cancelPaste(tab);
                if (!bound) return performAction(tab.page, tab, action, checkInput);
                checkInput();
                return insertBoundText(editor, action.text);
              };
              const result = body.view_id ? await view.input(action, body.width, body.height, perform) : await perform();
              if (!body.view_id && !body.width) markTabActive(session, tab);
              tab.frame = null;
              return json(response, 200, {action: result});
            } catch (error) {
              const code = error && error.code ? error.code : "browser_action_failed";
              const status = code === "browser_element_not_found" ? 404
                : code === "browser_element_stale" || code === "browser_document_changed" ? 409
                  : code === "browser_action_invalid" ? 400 : 502;
              // Never echo Playwright's diagnostic: it can contain typed text
              // or page-derived selectors.
              return json(response, status, fail(status, code, "page action failed").body);
            }
          });
        });
      }
      if (parts.length === 7 && parts[5] === "uploads" && parts[6] === "stream" && request.method === "POST") {
        let target;
        try {
          target = parseStreamUploadTarget(request.headers);
        } catch (error) {
          const code = error && error.code ? error.code : "browser_upload_invalid";
          return json(response, 400, fail(400, code, "invalid upload target").body);
        }
        const suppliedFence = String(request.headers["x-aha2-fence"] || "");
        const initialFence = fenceStatus(session, suppliedFence);
        if (initialFence) return fenceFailure(response, initialFence);
        let staged;
        try {
          staged = await parent.uploads.receive(request, tab.page);
        } catch (error) {
          if (error?.code === "browser_upload_storage_full") {
            return json(response, 409, fail(409, "browser_upload_failed", "profile upload storage full").body);
          }
          const code = error?.code?.startsWith("browser_upload_") ? error.code : "browser_upload_failed";
          const status = code === "browser_upload_too_large" ? 413
            : code === "browser_upload_transfer_interrupted" ? 408
              : code === "browser_upload_invalid" ? 400 : 502;
          return json(response, status, fail(status, code, "file upload stream failed").body);
        }
        let uploadResult = null;
        let uploadErr = null;
        try {
          await runMutation(response, session, suppliedFence, beforeMutation, failLeaseHold, async hold => {
            return session.inputSlot.run(async () => {
              if (session.window && !await stillOwned()) return fenceFailure(response, "browser_fence_stale");
              const fenceCode = fenceStatus(session, suppliedFence, hold);
              if (fenceCode) return fenceFailure(response, fenceCode);
              try {
                if (state.get(profileID) !== parent || !isTabPageLive(tab) || response.destroyed) {
                  return fenceFailure(response, "browser_fence_stale");
                }
                uploadResult = await performUploadFiles(tab.page, tab, target, staged.filePaths, staged.totalBytes);
                tab.frame = null;
              } catch (error) {
                uploadErr = error;
              }
            });
          });
        } finally {
          // Click/chooser failures are normalized before reaching here. A
          // Playwright setter timeout can fire *inside* a change handler:
          // report the failure but keep its possibly delivered File alive.
          if (!uploadResult && uploadErr?.name !== "TimeoutError") await staged.discard();
        }
        if (response.headersSent) return;
        if (uploadErr) {
          const code = ["browser_element_not_found", "browser_element_stale", "browser_upload_invalid", "browser_action_invalid"].includes(uploadErr.code)
            ? uploadErr.code : "browser_upload_failed";
          const status = code === "browser_element_not_found" ? 404
            : code === "browser_element_stale" ? 409
              : code === "browser_upload_invalid" ? 400 : 502;
          return json(response, status, fail(status, code, "file upload failed").body);
        }
        return json(response, 200, {upload: uploadResult});
      }
      if (parts.length === 6 && parts[5] === "uploads" && request.method === "POST") {
        return runMutation(response, session, body.fence, beforeMutation, failLeaseHold, async hold => {
          return session.inputSlot.run(async () => {
            if (session.window && !await stillOwned()) return fenceFailure(response, "browser_fence_stale");
            const fenceCode = fenceStatus(session, body.fence, hold);
            if (fenceCode) return fenceFailure(response, fenceCode);
            try {
              const result = await performUpload(tab.page, tab, body);
              tab.frame = null;
              return json(response, 200, {upload: result});
            } catch (error) {
              const code = error && error.code ? error.code : "browser_upload_failed";
              const status = code === "browser_element_not_found" ? 404
                : code === "browser_element_stale" ? 409
                  : code === "browser_upload_invalid" ? 400 : 502;
              return json(response, status, fail(status, code, "file upload failed").body);
            }
          });
        });
      }
    }
    return json(response, 404, fail(404, "not_found", "unknown route").body);
  };

  const server = createServer((request, response) => {
    route(request, response).catch(error => {
      console.error("host request failed", diagnostics(error, root, ""));
      if (!response.headersSent) {
        json(response, 500, fail(500, "host_internal_error", "host request failed").body);
      }
    });
  });

  const shutdown = async () => {
    for (const profileID of [...state.sessions.keys()]) {
      await closeSession(profileID, "host_shutdown");
    }
    await Promise.allSettled(draining.values());
  };

  return {server, state, shutdown, closeSession};
}
