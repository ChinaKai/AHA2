// Each shared grant owns only targets created for it and their verified
// popups. A foreground window, a URL or a matching title is never proof.
import {randomUUID} from "node:crypto";
import {setTimeout as sleep} from "node:timers/promises";
import {openTabPage, START_PAGE_URL} from "./tabs.mjs";

async function withCDP(context, page, fn) {
  const client = await context.newCDPSession(page);
  try {
    return await fn(client);
  } finally {
    await client.detach().catch(() => {});
  }
}

async function identity(context, page, liveClient) {
  // A live viewer already has a CDP session bound to this exact page.
  // Reuse the transport only. Always re-read target and native window IDs.
  const read = async client => {
    const {targetInfo} = await client.send("Target.getTargetInfo");
    const {windowId} = await client.send("Browser.getWindowForTarget");
    if (!targetInfo.targetId || !Number.isInteger(windowId)) throw new Error("unknown target");
    return {target: targetInfo.targetId, windowId};
  };
  return liveClient ? read(liveClient) : withCDP(context, page, read);
}

// Used for grouping tabs of an exclusive profile, never as proof of
// ownership of a shared window (which still checks both IDs on every use).
export async function nativeWindowID(page) {
  return (await identity(page.context(), page)).windowId;
}

async function newWindow(context, autoOpen) {
  const existing = context.pages();
  if (autoOpen && !existing.length) {
    // A windowless launch has no CDP page to send Target.createTarget
    // through. Only the Page returned by our own request can be the first
    // Task page. Never adopt a startup/restored/native page.
    const page = await context.newPage();
    const info = await identity(context, page);
    for (const other of context.pages()) {
      if (other !== page && (await identity(context, other)).windowId === info.windowId) {
        throw new Error("no distinct browser window");
      }
    }
    return {page, ...info};
  }
  const before = await Promise.all(existing.map(page => identity(context, page)));
  const {targetId} = await withCDP(context, existing[0], client =>
    client.send("Target.createTarget", {url: "about:blank", newWindow: true}));
  // A concurrent native page event may arrive first. Match the exact target
  // before navigating or closing anything, and reject tab-only runtimes.
  for (let i = 0; i < 60; i++) {
    for (const page of context.pages()) {
      if (existing.includes(page)) continue;
      const info = await identity(context, page).catch(() => null);
      if (!info || info.target !== targetId) continue;
      if (!before.some(old => old.windowId === info.windowId)) return {page, ...info};
      await page.close().catch(() => {});
      throw new Error("no distinct browser window");
    }
    await sleep(50);
  }
  throw new Error("window target unavailable");
}

export async function createTaskWindow(context, attach, onEmpty, autoOpen = false) {
  const first = await newWindow(context, autoOpen);
  const pages = new Map();
  let closed = false;
  const forget = page => {
    if (pages.delete(page) && !pages.size && !closed) onEmpty();
  };
  const owns = async (page, liveClient) => {
    const target = pages.get(page);
    if (closed || !target) return false;
    const info = await identity(context, page, liveClient).catch(() => null);
    if (!info) return false;
    if (info.target !== target || info.windowId !== first.windowId) {
      forget(page); // A tab moved out of this window is no longer ours.
      return false;
    }
    return !closed && pages.has(page);
  };
  const register = (page, target) => {
    if (closed || pages.has(page)) return;
    pages.set(page, target);
    page.on("close", () => forget(page));
    page.on("popup", child => { void admit(page, child).catch(() => {}); });
    attach(page);
  };
  const admit = async (opener, page) => {
    if (await page.opener() !== opener || !await owns(opener)) return false;
    const info = await identity(context, page);
    if (info.windowId !== first.windowId || closed || !pages.has(opener) || page.isClosed()) return false;
    register(page, info.target);
    return true;
  };
  const newPage = async () => {
    const opener = pages.keys().next().value;
    if (!await owns(opener)) throw new Error("window no longer available");
    // context.newPage() may pick another task's foreground window. Open from
    // our target in an isolated world, then verify both opener and window.
    const url = "about:blank#" + randomUUID();
    const page = await withCDP(context, opener, async client => {
      const {frameTree} = await client.send("Page.getFrameTree");
      const {executionContextId} = await client.send("Page.createIsolatedWorld", {frameId: frameTree.frame.id});
      const [child] = await Promise.all([
        opener.waitForEvent("popup", {timeout: 5000, predicate: async p => {
          await p.waitForURL(url, {timeout: 3000}).catch(() => {});
          return p.url() === url;
        }}),
        client.send("Runtime.evaluate", {
          contextId: executionContextId, userGesture: true,
          expression: `void window.open(${JSON.stringify(url)}, "_blank")`,
        }),
      ]);
      return child;
    });
    if (!await admit(opener, page)) throw new Error("unverified tab");
    return page;
  };
  const close = async () => {
    const candidates = [...pages.keys()];
    closed = true;
    await Promise.all(candidates.map(async page => {
      const info = await identity(context, page).catch(() => null);
      if (info?.windowId === first.windowId && info.target === pages.get(page)) {
        await page.close().catch(() => {});
      }
    }));
    pages.clear();
  };
  register(first.page, first.target);
  try {
    await openTabPage({newPage: async () => first.page}, START_PAGE_URL);
    if (!await owns(first.page)) throw new Error("lost window");
    return {windowId: first.windowId, owns, newPage, close};
  } catch (error) {
    await close();
    throw error;
  }
}
