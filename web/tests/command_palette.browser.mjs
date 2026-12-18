// Real production-entry browser verification for the global command palette.
// Uses synthetic fixture data and a local HTTP/SSE server; never touches live data.
import assert from "node:assert/strict";
import {createServer} from "node:http";
import {readFile} from "node:fs/promises";
import {extname, resolve} from "node:path";
import {pathToFileURL} from "node:url";

const repoRoot = resolve(import.meta.dirname, "../..");
const assetRoot = process.env.AHA_WEB_ASSET_ROOT ? resolve(process.env.AHA_WEB_ASSET_ROOT) : resolve(repoRoot, "web", "dist");
const tools = resolve(repoRoot, ".tools/web-validation/node_modules");
const {chromium} = await import(pathToFileURL(process.env.AHA_PLAYWRIGHT_MODULE || resolve(tools, "playwright/index.mjs")));
const binary = process.env.AHA_BROWSER_EXECUTABLE
  ? null
  : (await import(pathToFileURL(resolve(tools, "@sparticuz/chromium/build/index.js")))).default;

const mime = {".html": "text/html", ".js": "text/javascript", ".css": "text/css", ".svg": "image/svg+xml", ".png": "image/png"};
const now = "2026-12-16T05:00:00Z";

function makeTask(id, code, title, status = "waiting_user") {
  return {
    id,
    code,
    title,
    status,
    project_id: "proj-alpha",
    workspace_id: "ws-alpha",
    current_goal: `Goal for ${code}`,
    created_at: now,
    updated_at: now,
  };
}

function makeDetail(task) {
  return {
    task,
    turns: [],
    agents: [{
      task_id: task.id,
      agent_id: "main",
      role: "main",
      status: "idle",
      title: "主 Agent",
      runtime_config_valid: true,
      unread_count: 0,
    }],
    latest_round: null,
    hardware: [],
    memory: {},
  };
}

const project = {id: "proj-alpha", name: "Alpha Project", description: "Fixture project", project_type: "folder", created_at: now};
const workspace = {id: "ws-alpha", project_id: "proj-alpha", name: "Alpha Workspace", root_path: "/tmp/alpha-fixture", transport: "native", health: "ready"};

let activeLanguage = "zh-CN";
let taskList = [
  makeTask("task-a", "task-352", "命令面板基线验证", "active"),
  makeTask("task-b", "task-101", "模型健康检测", "waiting_user"),
  makeTask("task-c", "task-202", "工作区索引检查", "waiting_user"),
  makeTask("task-d", "task-203", "最近记录项四", "completed"),
  makeTask("task-e", "task-204", "最近记录项五", "completed"),
  makeTask("task-f", "task-205", "最近记录项六", "completed"),
  makeTask("task-g", "task-206", "最近记录项七", "completed"),
];

const taskFetches = [];
let heldTaskID = "";
let heldTaskFail = false;
let holdTaskPromise = null;
let releaseHeldTask = null;
const eventStreams = new Set();

function holdNextTaskFetch(taskID, {fail = false} = {}) {
  heldTaskID = taskID;
  heldTaskFail = fail;
  holdTaskPromise = new Promise(done => {
    releaseHeldTask = done;
  });
}

function releaseNextTaskFetch() {
  heldTaskID = "";
  const fn = releaseHeldTask;
  releaseHeldTask = null;
  holdTaskPromise = null;
  fn?.();
}

const server = createServer(async (req, res) => {
  const {pathname} = new URL(req.url, "http://localhost");
  if (pathname === "/api/v1/events") {
    res.writeHead(200, {"Content-Type": "text/event-stream"}).write(": fixture\n\n");
    eventStreams.add(res);
    res.on("close", () => eventStreams.delete(res));
    return;
  }
  if (pathname.startsWith("/api/v1/")) {
    const key = pathname.slice(8);
    if (key === "auth/status") {
      return res.writeHead(200, {"Content-Type": "application/json"}).end(JSON.stringify({
        authenticated: true,
        csrf_token: "fixture-csrf",
        owner: {id: "owner", username: "Owner"},
      }));
    }
    if (key === "settings/general") {
      return res.writeHead(200, {"Content-Type": "application/json"}).end(JSON.stringify({
        ok: true,
        general: {language: activeLanguage},
      }));
    }
    if (key === "system") {
      return res.writeHead(200, {"Content-Type": "application/json"}).end(JSON.stringify({
        system: {version: "fixture", web_version: "fixture"},
      }));
    }
    if (key === "assistant") {
      return res.writeHead(200, {"Content-Type": "application/json"}).end(JSON.stringify({
        assistant: {character: "none", name: "AHA", nickname: "AHA", pet_enabled: true},
        messages: [],
        models: [],
        tools: [],
      }));
    }
    if (key === "projects") {
      return res.writeHead(200, {"Content-Type": "application/json"}).end(JSON.stringify({
        projects: [project],
        has_more: false,
      }));
    }
    if (key === "workspaces") {
      return res.writeHead(200, {"Content-Type": "application/json"}).end(JSON.stringify({
        workspaces: [workspace],
      }));
    }
    if (key === "tasks") {
      return res.writeHead(200, {"Content-Type": "application/json"}).end(JSON.stringify({
        tasks: taskList,
        has_more: false,
        counts: {status: {active: 1, waiting_user: 2, completed: 4}, project: {"proj-alpha": taskList.length}, device: {local: taskList.length}},
      }));
    }
    if (key.startsWith("tasks/")) {
      const rest = key.slice("tasks/".length);
      const [taskID, sub] = rest.split("/");
      const found = taskList.find(item => item.id === taskID);
      if (!sub) {
        taskFetches.push(taskID);
        if (heldTaskID === taskID && holdTaskPromise) {
          const shouldFail = heldTaskFail;
          await holdTaskPromise;
          if (shouldFail) {
            const msg = typeof shouldFail === "string" ? shouldFail : "simulated slow A failure";
            return res.writeHead(500, {"Content-Type": "application/json"}).end(JSON.stringify({error: msg}));
          }
        }
        return res.writeHead(200, {"Content-Type": "application/json"}).end(JSON.stringify(makeDetail(found || taskList[0])));
      }
      if (rest.endsWith("/conversation")) {
        return res.writeHead(200, {"Content-Type": "application/json"}).end(JSON.stringify({
          conversation: {
            items: [{
              id: `msg-${taskID}-1`,
              sequence: 1,
              task_id: taskID,
              agent_id: "main",
              kind: "agent_message",
              category: "chat",
              summary: `Conversation for ${taskID}`,
              payload: {},
              created_at: now,
            }],
            has_more: false,
            next_before: 0,
            latest_sequence: 1,
          },
        }));
      }
      if (sub === "lifecycle") {
        return res.writeHead(200, {"Content-Type": "application/json"}).end(JSON.stringify({
          ok: true,
          lifecycle: {
            task: {...(found || taskList[0]), project: project.name},
            now: {status: "等待确认"},
            lines: [],
            timeline: [],
            turns: [],
            parallel: {subs: [], reviews: []},
            stats: {turns: 0, duration_seconds: 0, tokens: 0},
          },
        }));
      }
      if (sub === "channel-routes") {
        return res.writeHead(200, {"Content-Type": "application/json"}).end(JSON.stringify({
          destinations: [],
          contacts: [],
          members: [],
        }));
      }
      if (sub === "events") {
        res.writeHead(200, {"Content-Type": "text/event-stream"}).write(": task-events\n\n");
        eventStreams.add(res);
        res.on("close", () => eventStreams.delete(res));
        return;
      }
    }
    if (key === "pet/approvals/pending-count") {
      return res.writeHead(200, {"Content-Type": "application/json"}).end(JSON.stringify({ok: true, pending: 0}));
    }
    if (key === "models") {
      return res.writeHead(200, {"Content-Type": "application/json"}).end(JSON.stringify({models: []}));
    }
    if (key === "providers") {
      return res.writeHead(200, {"Content-Type": "application/json"}).end(JSON.stringify({providers: []}));
    }
    return res.writeHead(200, {"Content-Type": "application/json"}).end(JSON.stringify({
      ok: true,
      items: [],
      skills: [],
      env_groups: [],
      accounts: [],
      servers: [],
      resources: [],
      profiles: [],
      destinations: [],
      contacts: [],
      members: [],
      host: {status: "ready"},
    }));
  }

  try {
    const name = pathname === "/" ? "/index.html" : pathname;
    if (!/^\/[a-zA-Z0-9/_.-]+$/.test(name) || name.includes("..")) return res.writeHead(404).end();
    const data = await readFile(resolve(assetRoot, name.slice(1)));
    res.writeHead(200, {
      "Content-Type": mime[extname(name)] || "application/octet-stream",
      "Content-Security-Policy": "default-src 'self'; connect-src 'self'; img-src 'self' data: blob:; style-src 'self' 'unsafe-inline'; script-src 'self'",
    });
    res.end(data);
  } catch {
    res.writeHead(404).end();
  }
});

await new Promise(done => server.listen(0, "127.0.0.1", done));
const baseURL = `http://127.0.0.1:${server.address().port}`;

let browser;
const pageErrors = [];
try {
  browser = await chromium.launch({
    executablePath: process.env.AHA_BROWSER_EXECUTABLE || await binary.executablePath(),
    args: ["--no-sandbox"],
  });

  // 1. Primary zh-CN context: lifecycle, search, keyboard, IME, focus, recents, SSE, storage faults.
  const zhContext = await browser.newContext({locale: "zh-CN", viewport: {width: 1440, height: 900}, reducedMotion: "reduce"});
  const page = await zhContext.newPage();
  page.setDefaultTimeout(8000);
  page.on("pageerror", error => {
    const msg = `zh-CN: ${error.stack || error.message}`;
    pageErrors.push(msg);
    console.error(msg);
  });

  // Pre-seed localStorage with deleted task, duplicates, and >5 entries.
  await page.addInitScript(() => {
    window.localStorage.setItem(
      "aha2.command-palette.recent-tasks",
      JSON.stringify(["task-deleted", "task-g", "task-f", "task-e", "task-d", "task-c", "task-b", "task-g"]),
    );
  });

  await page.goto(`${baseURL}/#tasks`, {waitUntil: "domcontentloaded"});
  await page.locator(".sidebar [data-command-palette-open]").first().waitFor();

  // 1a. Open via trigger click, verify a11y + centered + single mount + recent task filtering/cap.
  const sidebarTrigger = page.locator(".sidebar [data-command-palette-open]").first();
  await sidebarTrigger.click();
  await page.locator("#command-palette[open]").waitFor();
  await page.locator("#command-palette-input:focus").waitFor();

  const initialState = await page.evaluate(() => {
    const dialogs = document.querySelectorAll("#command-palette");
    const dialog = dialogs[0];
    const input = document.querySelector("#command-palette-input");
    const listbox = document.querySelector("#command-palette-listbox");
    const count = document.querySelector("#command-palette-count");
    const recentSection = document.querySelector('#command-palette-group-recent')?.closest("section");
    const recentLabels = recentSection
      ? Array.from(recentSection.querySelectorAll(".command-palette-option-label")).map(el => el.textContent)
      : [];
    const groupHeadings = Array.from(document.querySelectorAll(".command-palette-group > h3")).map(el => el.textContent);
    return {
      dialogCount: dialogs.length,
      inlineStyle: (dialog?.style.inset || "") + (dialog?.style.margin || ""),
      comboboxRole: input?.getAttribute("role"),
      ariaControls: input?.getAttribute("aria-controls"),
      listboxRole: listbox?.getAttribute("role"),
      countRole: count?.getAttribute("role"),
      countLive: count?.getAttribute("aria-live"),
      activeDesc: input?.getAttribute("aria-activedescendant"),
      groupHeadings,
      recentLabels,
    };
  });
  assert.equal(initialState.dialogCount, 1, "exactly one #command-palette dialog mounted");
  assert.equal(initialState.inlineStyle, "", "dialog opens centered without inline anchoring");
  assert.equal(initialState.comboboxRole, "combobox");
  assert.equal(initialState.ariaControls, "command-palette-listbox");
  assert.equal(initialState.listboxRole, "listbox");
  assert.equal(initialState.countRole, "status");
  assert.equal(initialState.countLive, "polite");
  assert.equal(initialState.activeDesc, "command-palette-option-0");
  assert.deepEqual(initialState.groupHeadings, ["最近打开", "页面", "动作"]);
  // Stale "task-deleted" filtered out; remaining unique tasks capped at 4 or 5 from the 5 stored valid IDs.
  // readRecentTaskIDs takes the first 5 unique IDs from storage:
  // ["task-deleted", "task-g", "task-f", "task-e", "task-d"] -> after filtering deleted => 4 live tasks.
  assert.deepEqual(initialState.recentLabels, ["最近记录项七", "最近记录项六", "最近记录项五", "最近记录项四"]);

  // 1b. Close paths & focus restoration: Escape, close button, backdrop click, Ctrl+K toggle.
  await page.keyboard.press("Escape");
  await page.locator("#command-palette").waitFor({state: "hidden"});
  assert.equal(await sidebarTrigger.evaluate(el => document.activeElement === el), true, "Escape returns focus to trigger");

  await page.keyboard.press("Control+k");
  await page.locator("#command-palette[open]").waitFor();
  await page.locator("[data-command-palette-close]").click();
  await page.locator("#command-palette").waitFor({state: "hidden"});
  assert.equal(await sidebarTrigger.evaluate(el => document.activeElement === el), true, "Close button returns focus");

  await page.keyboard.press("Control+k");
  await page.locator("#command-palette[open]").waitFor();
  await page.evaluate(() => {
    const dialog = document.querySelector("#command-palette");
    dialog.dispatchEvent(new MouseEvent("click", {bubbles: true}));
  });
  await page.locator("#command-palette").waitFor({state: "hidden"});
  assert.equal(await sidebarTrigger.evaluate(el => document.activeElement === el), true, "Backdrop click returns focus");

  await page.keyboard.press("Control+k");
  await page.locator("#command-palette[open]").waitFor();
  await page.keyboard.press("Control+k");
  await page.locator("#command-palette").waitFor({state: "hidden"});
  assert.equal(await sidebarTrigger.evaluate(el => document.activeElement === el), true, "Ctrl+K toggle closes and restores focus");

  // Re-render another view and verify no duplicate dialog / listeners.
  await page.locator('.sidebar [data-view="projects"]').click();
  await page.locator(".page-head").waitFor();
  await page.locator(".sidebar [data-command-palette-open]").first().click();
  await page.locator("#command-palette[open]").waitFor();
  assert.equal(await page.locator("#command-palette").count(), 1, "still single dialog after view re-render");

  // 2. Keyboard navigation wrap-around + empty search + no-op Enter on empty.
  const optionCount = await page.locator(".command-palette-option").count();
  assert.ok(optionCount > 3);
  await page.keyboard.press("ArrowUp");
  assert.equal(
    await page.locator("#command-palette-input").getAttribute("aria-activedescendant"),
    `command-palette-option-${optionCount - 1}`,
    "ArrowUp from 0 wraps to last option",
  );
  await page.keyboard.press("ArrowDown");
  assert.equal(
    await page.locator("#command-palette-input").getAttribute("aria-activedescendant"),
    "command-palette-option-0",
    "ArrowDown from last wraps to 0",
  );

  await page.locator("#command-palette-input").fill("zzzz-not-found-xyz");
  await page.waitForTimeout(160);
  assert.equal(await page.locator(".command-palette-empty").textContent(), "没有匹配结果");
  assert.equal(await page.locator("#command-palette-count").textContent(), "没有匹配结果");
  assert.equal(await page.locator("#command-palette-input").getAttribute("aria-activedescendant"), null);
  await page.keyboard.press("Enter");
  assert.equal(await page.evaluate(() => document.querySelector("#command-palette")?.open), true, "Enter on empty keeps palette open");

  // 3. IME composition blocks Enter/ArrowDown/cancel, and post-compositionend 50ms guard swallows Enter.
  await page.locator("#command-palette-input").fill("352");
  await page.waitForTimeout(160);
  assert.equal(await page.locator(".command-palette-option").count(), 1);
  const imeBlocked = await page.evaluate(() => {
    const input = document.querySelector("#command-palette-input");
    const dialog = document.querySelector("#command-palette");
    input.dispatchEvent(new Event("compositionstart", {bubbles: true}));
    const enterDuring = new KeyboardEvent("keydown", {key: "Enter", bubbles: true, cancelable: true});
    input.dispatchEvent(enterDuring);
    const cancelDuring = new Event("cancel", {cancelable: true});
    dialog.dispatchEvent(cancelDuring);
    const openDuring = dialog.open;
    input.dispatchEvent(new Event("compositionend", {bubbles: true}));
    const enterRightAfter = new KeyboardEvent("keydown", {key: "Enter", keyCode: 13, bubbles: true, cancelable: true});
    input.dispatchEvent(enterRightAfter);
    return {
      enterDuringPrevented: enterDuring.defaultPrevented,
      openDuring,
      enterRightAfterPrevented: enterRightAfter.defaultPrevented,
      openRightAfter: dialog.open,
    };
  });
  assert.equal(imeBlocked.enterDuringPrevented, false);
  assert.equal(imeBlocked.openDuring, true, "cancel ignored while composing");
  assert.equal(imeBlocked.enterRightAfterPrevented, false, "WebKit post-composition Enter swallowed");
  assert.equal(imeBlocked.openRightAfter, true);

  // Wait past the 50ms composition guard, then Enter executes task-a exactly once.
  await page.waitForTimeout(80);
  taskFetches.length = 0;
  await page.keyboard.press("Enter");
  await page.locator("#command-palette").waitFor({state: "hidden"});
  await page.locator(".task-screen").waitFor();
  assert.deepEqual(taskFetches, ["task-a"], "Enter executes selected task exactly once");

  // 4. Critical focus regression: while focused in #message-form textarea on task-a,
  // open palette, type "101", immediately press Enter (testing debounce flush too!)
  // while task-b fetch is held -> focus must leave textarea BEFORE task-b resolves so loading renders!
  const composer = page.locator("#message-form textarea").first();
  await composer.waitFor();
  await composer.focus();
  assert.equal(await composer.evaluate(el => document.activeElement === el), true, "composer focused before Ctrl+K");

  holdNextTaskFetch("task-b");
  taskFetches.length = 0;
  await page.keyboard.press("Control+k");
  await page.locator("#command-palette[open]").waitFor();
  // Type and press Enter immediately (before 100ms debounce) to test debounce flush + composer focus drop.
  await page.locator("#command-palette-input").fill("101");
  await page.keyboard.press("Enter");
  await page.locator("#command-palette").waitFor({state: "hidden"});

  // While task-b is still in flight, focus must NOT be in #message-form textarea and loading state must render!
  await page.locator(".task-detail-loading").waitFor({timeout: 3000});
  const activeTagDuringLoad = await page.evaluate(() => ({
    inMessageForm: Boolean(document.activeElement?.closest("#message-form")),
    tag: document.activeElement?.tagName,
  }));
  assert.equal(activeTagDuringLoad.inMessageForm, false, "composer focus must be dropped before openTask resolves");
  assert.deepEqual(taskFetches, ["task-b"], "flushed query executed task-b exactly once");
  releaseNextTaskFetch();
  await page.locator(".task-detail-loading").waitFor({state: "detached"});
  assert.match(await page.locator(".task-screen").innerText(), /模型健康检测/);

  // 5. Mouse click executes once & records recent task newest-first.
  taskFetches.length = 0;
  await page.keyboard.press("Control+k");
  await page.locator("#command-palette[open]").waitFor();
  await page.locator("#command-palette-input").fill("202");
  await page.waitForTimeout(160);
  await page.locator(".command-palette-option").first().click();
  await page.locator("#command-palette").waitFor({state: "hidden"});
  await page.waitForFunction(() => document.querySelector(".task-screen")?.textContent?.includes("工作区索引检查"));
  assert.deepEqual(taskFetches, ["task-c"], "mouse click executes task-c exactly once");

  const storedRecents = await page.evaluate(() => JSON.parse(window.localStorage.getItem("aha2.command-palette.recent-tasks") || "[]"));
  assert.equal(storedRecents[0], "task-c");
  assert.equal(storedRecents[1], "task-b");
  assert.equal(storedRecents[2], "task-a");
  assert.ok(storedRecents.length <= 5, "recent tasks capped at 5");

  // 5b. M1/M2/N1 regressions on the real production entry:
  // (1) Slow A held in-flight -> reopen via Ctrl+K -> select B executes B once immediately,
  // closes palette, and late A resolve does not overwrite B.
  taskFetches.length = 0;
  holdNextTaskFetch("task-a");
  await page.keyboard.press("Control+k");
  await page.locator("#command-palette[open]").waitFor();
  await page.locator("#command-palette-input").fill("352");
  await page.waitForTimeout(160);
  await page.keyboard.press("Enter");
  await page.locator("#command-palette").waitFor({state: "hidden"});
  await page.waitForFunction(() => document.querySelector(".task-detail-loading") !== null);

  await page.keyboard.press("Control+k");
  await page.locator("#command-palette[open]").waitFor();
  await page.locator("#command-palette-input:focus").waitFor();
  await page.locator("#command-palette-input").fill("101");
  await page.waitForTimeout(160);
  await page.keyboard.press("Enter");
  await page.locator("#command-palette").waitFor({state: "hidden", timeout: 2000});
  await page.waitForFunction(() => document.querySelector(".task-screen")?.textContent?.includes("模型健康检测"));
  assert.deepEqual(taskFetches, ["task-a", "task-b"], "selecting B while A is pending executes B immediately once");

  releaseNextTaskFetch();
  await page.waitForTimeout(150);
  assert.match(await page.locator(".task-screen").innerText(), /模型健康检测/, "late A resolve must not overwrite B");

  let resetSeq = 0;
  const resetToTasksView = async () => {
    await page.evaluate(() => { window.sessionStorage.clear(); });
    await page.goto(`${baseURL}/?m2=${++resetSeq}#tasks`, {waitUntil: "domcontentloaded"});
    await page.locator(".sidebar [data-command-palette-open]").first().waitFor();
    await page.locator(".task-card").first().waitFor();
  };

  // (2) M2 case 1 (Esc BEFORE A fails 500, no new selection):
  // Reopening and dismissing with Escape must NOT swallow A's failure or leave .task-detail-loading stuck.
  await resetToTasksView();
  taskFetches.length = 0;
  holdNextTaskFetch("task-a", {fail: "m2-esc-before-fail"});
  await page.keyboard.press("Control+k");
  await page.locator("#command-palette[open]").waitFor();
  await page.locator("#command-palette-input").fill("352");
  await page.waitForTimeout(160);
  await page.keyboard.press("Enter");
  await page.locator("#command-palette").waitFor({state: "hidden"});
  await page.locator(".task-detail-loading").waitFor();

  await page.keyboard.press("Control+k");
  await page.locator("#command-palette[open]").waitFor();
  await page.keyboard.press("Escape");
  await page.locator("#command-palette").waitFor({state: "hidden"});
  releaseNextTaskFetch();
  await page.locator(".banner.error").waitFor({timeout: 2000});
  await page.locator(".task-detail-loading").waitFor({state: "detached", timeout: 2000});
  assert.match(await page.locator(".banner.error").textContent() || "", /m2-esc-before-fail/);

  // (3) M2 case 2 (A fails 500 WHILE reopened palette is open, THEN Esc with NO new selection):
  // While open, focus stays on input and no banner flashes; on Esc, loading clears and error becomes visible.
  await resetToTasksView();
  taskFetches.length = 0;
  holdNextTaskFetch("task-a", {fail: "m2-fail-while-open-esc"});
  await page.keyboard.press("Control+k");
  await page.locator("#command-palette[open]").waitFor();
  await page.locator("#command-palette-input").fill("352");
  await page.waitForTimeout(160);
  await page.keyboard.press("Enter");
  await page.locator("#command-palette").waitFor({state: "hidden"});
  await page.locator(".task-detail-loading").waitFor();

  await page.keyboard.press("Control+k");
  await page.locator("#command-palette[open]").waitFor();
  await page.locator("#command-palette-input:focus").waitFor();
  releaseNextTaskFetch();
  await page.waitForTimeout(150);
  const whileOpenOnFail = await page.evaluate(() => ({
    open: Boolean(document.querySelector("#command-palette")?.open),
    activeID: document.activeElement?.id || "",
    errorBanner: document.querySelector(".banner.error")?.textContent?.trim() || "",
  }));
  assert.equal(whileOpenOnFail.open, true, "reopened palette stays open when A fails");
  assert.equal(whileOpenOnFail.activeID, "command-palette-input", "A failure while open must not steal focus from palette input");
  assert.equal(whileOpenOnFail.errorBanner, "", "error feedback waits while palette is open");

  await page.keyboard.press("Escape");
  await page.locator("#command-palette").waitFor({state: "hidden"});
  await page.locator(".banner.error").waitFor({timeout: 2000});
  await page.locator(".task-detail-loading").waitFor({state: "detached", timeout: 2000});
  assert.match(await page.locator(".banner.error").textContent() || "", /m2-fail-while-open-esc/);

  // (4a) M2 case 3 (A fails 500 WHILE reopened palette is open, THEN user selects C):
  // Focus stays on input while open; selecting C discards A's deferred error so C renders with zero error banner.
  await resetToTasksView();
  taskFetches.length = 0;
  holdNextTaskFetch("task-a", {fail: "m2-fail-while-open-select-c"});
  await page.keyboard.press("Control+k");
  await page.locator("#command-palette[open]").waitFor();
  await page.locator("#command-palette-input").fill("352");
  await page.waitForTimeout(160);
  await page.keyboard.press("Enter");
  await page.locator("#command-palette").waitFor({state: "hidden"});
  await page.locator(".task-detail-loading").waitFor();

  await page.keyboard.press("Control+k");
  await page.locator("#command-palette[open]").waitFor();
  await page.locator("#command-palette-input:focus").waitFor();
  releaseNextTaskFetch();
  await page.waitForTimeout(150);
  const afterStaleFailure = await page.evaluate(() => ({
    open: Boolean(document.querySelector("#command-palette")?.open),
    activeID: document.activeElement?.id || "",
  }));
  assert.equal(afterStaleFailure.open, true, "reopened palette stays open when stale A fails");
  assert.equal(afterStaleFailure.activeID, "command-palette-input", "stale A finally must not steal focus from reopened palette");

  await page.locator("#command-palette-input").fill("202");
  await page.waitForTimeout(160);
  await page.keyboard.press("Enter");
  await page.locator("#command-palette").waitFor({state: "hidden", timeout: 2000});
  await page.waitForFunction(() => document.querySelector(".task-screen")?.textContent?.includes("工作区索引检查"));
  assert.equal(await page.locator(".banner.error").count(), 0, "A's deferred error must not leak onto task-c");
  assert.deepEqual(taskFetches, ["task-a", "task-c"]);

  // (4b) M2 case 4 (A still pending -> reopen -> select B -> B loads -> THEN A fails 500 late):
  // Stale A failure after a newer command selection must NOT leak an error banner onto B.
  await resetToTasksView();
  taskFetches.length = 0;
  holdNextTaskFetch("task-a", {fail: "m2-late-fail-after-b"});
  await page.keyboard.press("Control+k");
  await page.locator("#command-palette[open]").waitFor();
  await page.locator("#command-palette-input").fill("352");
  await page.waitForTimeout(160);
  await page.keyboard.press("Enter");
  await page.locator("#command-palette").waitFor({state: "hidden"});
  await page.locator(".task-detail-loading").waitFor();

  await page.keyboard.press("Control+k");
  await page.locator("#command-palette[open]").waitFor();
  await page.locator("#command-palette-input").fill("101");
  await page.waitForTimeout(160);
  await page.keyboard.press("Enter");
  await page.locator("#command-palette").waitFor({state: "hidden", timeout: 2000});
  await page.waitForFunction(() => document.querySelector(".task-screen")?.textContent?.includes("模型健康检测"));
  releaseNextTaskFetch();
  await page.waitForTimeout(150);
  assert.match(await page.locator(".task-screen").innerText(), /模型健康检测/, "late A failure must not disturb B");
  assert.equal(await page.locator(".banner.error").count(), 0, "late A failure after selecting B must not leak an error banner onto B");
  assert.deepEqual(taskFetches, ["task-a", "task-b"]);

  // (5) Slow A succeeds while reopened palette is open -> must not steal focus from palette input.
  await resetToTasksView();
  holdNextTaskFetch("task-a");
  await page.keyboard.press("Control+k");
  await page.locator("#command-palette[open]").waitFor();
  await page.locator("#command-palette-input").fill("352");
  await page.waitForTimeout(160);
  await page.keyboard.press("Enter");
  await page.locator("#command-palette").waitFor({state: "hidden"});
  await page.keyboard.press("Control+k");
  await page.locator("#command-palette[open]").waitFor();
  await page.locator("#command-palette-input:focus").waitFor();
  releaseNextTaskFetch();
  await page.waitForTimeout(150);
  assert.equal(await page.evaluate(() => document.activeElement?.id), "command-palette-input", "late A success must not steal focus from reopened palette");
  await page.keyboard.press("Escape");
  await page.locator("#command-palette").waitFor({state: "hidden"});

  // 5c. Same-session keyboard Enter + mouse click on option executes task-a exactly once.
  taskFetches.length = 0;
  await page.keyboard.press("Control+k");
  await page.locator("#command-palette[open]").waitFor();
  await page.locator("#command-palette-input").fill("352");
  await page.waitForTimeout(160);
  await page.evaluate(() => {
    const input = document.querySelector("#command-palette-input");
    const opt = document.querySelector(".command-palette-option");
    input.dispatchEvent(new KeyboardEvent("keydown", {key: "Enter", bubbles: true, cancelable: true}));
    opt.dispatchEvent(new MouseEvent("click", {bubbles: true, cancelable: true}));
  });
  await page.locator("#command-palette").waitFor({state: "hidden"});
  await page.waitForFunction(() => document.querySelector(".task-screen")?.textContent?.includes("命令面板基线验证"));
  assert.deepEqual(taskFetches, ["task-a"], "same-session Enter + click must execute task-a once");

  // 6. Live SSE list refresh rebuilds an open palette index without closing it.
  await page.locator('.sidebar [data-view="tasks"]').click();
  await page.locator(".task-card").first().waitFor();
  await page.keyboard.press("Control+k");
  await page.locator("#command-palette[open]").waitFor();
  await page.locator("#command-palette-input").fill("999");
  await page.waitForTimeout(160);
  assert.equal(await page.locator(".command-palette-empty").count(), 1);

  taskList = [
    ...taskList.filter(item => item.id !== "task-b"),
    makeTask("task-live", "task-999", "SSE 新增实时任务", "active"),
  ];
  for (const stream of eventStreams) {
    stream.write(`event: update\ndata: ${JSON.stringify({type: "task_updated", data: {task_id: "task-live"}})}\n\n`);
  }
  await page.locator(".command-palette-option-label", {hasText: "SSE 新增实时任务"}).waitFor({timeout: 5000});
  await page.keyboard.press("Escape");
  await page.locator("#command-palette").waitFor({state: "hidden"});

  // 7. Storage faults: corrupt JSON and throwing getItem/setItem must not break palette or task open.
  await page.evaluate(() => {
    window.localStorage.setItem("aha2.command-palette.recent-tasks", "{corrupt-json");
  });
  await page.keyboard.press("Control+k");
  await page.locator("#command-palette[open]").waitFor();
  assert.equal(await page.locator('#command-palette-group-recent').count(), 0);
  await page.keyboard.press("Escape");
  await page.locator("#command-palette").waitFor({state: "hidden"});

  await page.evaluate(() => {
    const origGet = Storage.prototype.getItem;
    const origSet = Storage.prototype.setItem;
    Storage.prototype.getItem = function(key) {
      if (key === "aha2.command-palette.recent-tasks") throw new Error("storage read blocked");
      return origGet.call(this, key);
    };
    Storage.prototype.setItem = function(key, value) {
      if (key === "aha2.command-palette.recent-tasks") throw new Error("storage write blocked");
      return origSet.call(this, key, value);
    };
  });
  taskFetches.length = 0;
  await page.keyboard.press("Control+k");
  await page.locator("#command-palette[open]").waitFor();
  await page.locator("#command-palette-input").fill("999");
  await page.waitForTimeout(160);
  await page.keyboard.press("Enter");
  await page.locator("#command-palette").waitFor({state: "hidden"});
  await page.locator(".task-screen").waitFor();
  assert.deepEqual(taskFetches, ["task-live"], "task open works even when localStorage throws");

  await zhContext.close();

  // 8. en-US locale check: localized labels, placeholder, count, empty state, and close button.
  activeLanguage = "en-US";
  const enContext = await browser.newContext({locale: "en-US", viewport: {width: 1440, height: 900}, reducedMotion: "reduce"});
  const enPage = await enContext.newPage();
  enPage.setDefaultTimeout(8000);
  enPage.on("pageerror", error => pageErrors.push(`en-US: ${error.stack || error.message}`));
  await enPage.goto(`${baseURL}/#projects`, {waitUntil: "domcontentloaded"});
  await enPage.locator(".sidebar [data-command-palette-open]").first().waitFor();
  await enPage.keyboard.press("Control+k");
  await enPage.locator("#command-palette[open]").waitFor();
  const enCheck = await enPage.evaluate(() => ({
    placeholder: document.querySelector("#command-palette-input")?.getAttribute("placeholder"),
    closeLabel: document.querySelector("[data-command-palette-close]")?.getAttribute("aria-label"),
    headings: Array.from(document.querySelectorAll(".command-palette-group > h3")).map(el => el.textContent),
    countText: document.querySelector("#command-palette-count")?.textContent,
  }));
  assert.equal(enCheck.placeholder, "Search tasks, projects, pages or actions");
  assert.equal(enCheck.closeLabel, "Close search");
  assert.deepEqual(enCheck.headings, ["Pages", "Actions"]);
  assert.match(enCheck.countText || "", /^\d+ results$/);

  await enPage.locator("#command-palette-input").fill("no-match-in-en");
  await enPage.waitForTimeout(160);
  assert.equal(await enPage.locator(".command-palette-empty").textContent(), "No matching results");
  await enPage.keyboard.press("Escape");
  await enPage.locator("#command-palette").waitFor({state: "hidden"});

  // Selecting an action ("New task") opens #task-dialog cleanly.
  await enPage.keyboard.press("Control+k");
  await enPage.locator("#command-palette[open]").waitFor();
  await enPage.locator("#command-palette-input").fill("New task");
  await enPage.waitForTimeout(160);
  await enPage.keyboard.press("Enter");
  await enPage.locator("#task-dialog[open]").waitFor();
  await enContext.close();

  assert.deepEqual(pageErrors, [], `unexpected pageerrors: ${pageErrors.join("\n")}`);
  console.log("command palette browser verification passed (zh-CN + en-US)");
} finally {
  releaseNextTaskFetch();
  for (const stream of eventStreams) stream.end();
  await browser?.close();
  server.close();
}
