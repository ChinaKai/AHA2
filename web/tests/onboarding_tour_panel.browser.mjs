import assert from "node:assert/strict";
import {setTimeout as delay} from "node:timers/promises";
import {bubble, launchBrowser, mock, next, now, reset, startServer, waitStep} from "./onboarding_walk_server.mjs";

// The first task's tour, areas 4 and 5 (task-1119): they light the buttons in
// the Task's title bar (workspace folder, Context, Task Memory; then channel,
// hardware, mail, shared control), never the side panel. A closed panel
// stays in the page, moved off to the right inside the Task grid (an
// overflow: hidden box); lighting it made the spotlight scroll the grid
// sideways, so an empty "Task tools" panel covered the conversation through
// step 5 and after the tour. Here, at 1912x912 (the owner's screen) and
// narrower, with the panel closed and open, on Next, Finish, Skip, Hide and
// Resume, and Return to setup: nothing on the page scrolls, a closed panel
// stays wholly outside the screen and off the conversation, an open one
// stays as the owner left it, the lit buttons take a real pointer and one
// Next goes from step 4 to step 5. Buttons the page does not show are left
// out, and with none of them the step says so without scrolling anything.
// The bar and the end of the tour make no promise about the task running.
const server = await startServer();
const {url} = server;
const browser = await launchBrowser();

const firstTask = {id: "task_a", code: "task-001", project_id: "project_a", workspace_id: "workspace_a", title: "Look around", status: "waiting_user",
  current_goal: "Look around", created_at: now(), updated_at: now()};
// The interface language comes from the server's general settings.
function seed(language = "zh-CN", {dismissed = false} = {}) {
  reset({language});
  if (dismissed) mock.dismissedAt = now();
  Object.assign(mock.pet, {enabled: true, activated: true, model: true, name: "Pip", introStatus: "done", intro: "Hi"});
  mock.projects.push({id: "project_a", name: "Alpha", project_type: "git", created_at: now(), updated_at: now()});
  mock.workspaces.push({id: "workspace_a", project_id: "project_a", name: "Main", root_path: "/srv/a", transport: "native", locality: "local", health: "ready",
    capabilities: {codex: {status: "ready"}}, created_at: now()});
  mock.tasks.push({...firstTask});
}

// A conversation long enough to scroll, so its scroll position is part of
// what must not move.
const messages = Array.from({length: 80}, (_, index) => ({sequence: index + 1, id: `m-${index + 1}`, task_id: firstTask.id, agent_id: "main", category: "chat",
  kind: "agent_message", summary: `Message ${index + 1}: what the agent found while looking around the workspace.`, payload: {}, created_at: now()}));

const step4 = [".task-tool-actions .workspace-viewer-entry", '.task-tool-actions [data-task-tool="context"]', '.task-tool-actions [data-task-tool="memory"]'];
const step5 = ["channel", "hardware", "mail", "browser"].map(tool => `.task-tool-actions [data-task-tool="${tool}"]`);

async function open(viewport, locale) {
  const context = await browser.newContext({locale, viewport});
  const page = await context.newPage();
  page.errors = [];
  page.on("pageerror", error => page.errors.push(error.message));
  await page.route(/\/api\/v1\/tasks\/task_a\/(agents\/[^/]+\/)?conversation\?/, route => {
    const query = new URL(route.request().url()).searchParams;
    const items = query.has("after") || Number(query.get("before") || 0) > 0 ? [] : messages;
    return route.fulfill({contentType: "application/json", body: JSON.stringify({conversation: {items, has_more: false, next_before: 0, latest_sequence: messages.length}})});
  });
  return {context, page};
}

// Opening the guide on purpose (Ctrl+K) and the first task from its summary,
// which always takes its tour from area 1 (onboarding_tour_replay covers it).
async function startTour(page, title) {
  await page.goto(url);
  await page.locator(".command-palette-trigger").first().waitFor({state: "attached"});
  await page.keyboard.press("Control+k");
  await page.locator("#command-palette-input").fill("setup");
  await page.locator("#command-palette-input").press("Enter");
  await page.locator("dialog.onboarding-dialog[open] #onboarding-summary-task").click();
  await page.locator(".task-screen .conversation-stream .conversation-item, .task-screen .conversation-stream [data-sequence]").first().waitFor({timeout: 8000}).catch(() => {});
  await waitStep(page, title, "tour starts");
}

// Every scrolled box on the page (and the page itself), the side panel, the
// conversation and the bar, as they stand.
function snapshot(page) {
  return page.evaluate(() => {
    const conversationScroller = () => [document.querySelector(".task-screen .conversation"), ...document.querySelectorAll(".task-screen .conversation *")]
      .find(element => element && element.scrollHeight > element.clientHeight + 2 && /auto|scroll/.test(getComputedStyle(element).overflowY));
    const rect = element => {
      if (!element || !element.getClientRects().length) return null;
      const box = element.getBoundingClientRect();
      return {left: Math.round(box.left), top: Math.round(box.top), right: Math.round(box.right), bottom: Math.round(box.bottom)};
    };
    const name = element => `${element.tagName.toLowerCase()}${element.id ? `#${element.id}` : ""}${[...element.classList].slice(0, 2).map(item => `.${item}`).join("")}`;
    const scrolls = {};
    for (const element of [document.scrollingElement, ...document.querySelectorAll(".task-screen, .task-screen *, main, .app, .content")]) {
      // Where it is scrolled to, from the top and from the bottom.
      if (element && (element.scrollLeft || element.scrollTop)) scrolls[name(element)] = [Math.round(element.scrollLeft), Math.round(element.scrollTop), Math.round(element.scrollHeight - element.clientHeight - element.scrollTop)];
    }
    const grid = document.querySelector(".task-screen .task-grid");
    const panel = document.querySelector(".task-screen .task-tool-panel");
    return {
      scrolls, gridScroll: grid ? grid.scrollLeft : null, gridClass: grid?.className || "", grid: rect(grid),
      panel: rect(panel), panelOpen: Boolean(panel?.classList.contains("open")), panelTool: panel?.dataset.taskPanel ?? null, panelMode: panel?.classList.contains("fullscreen") ? "fullscreen" : "split",
      conversation: rect(document.querySelector(".task-screen .conversation")), stream: rect(document.querySelector(".task-screen .conversation-stream")),
      streamScroll: Math.round(conversationScroller()?.scrollTop ?? -1),
      // The newest message (the fixture's last) wholly inside the list.
      lastShown: (() => {
        const list = document.querySelector("#conversation-list");
        const last = list && [...list.querySelectorAll("*")].find(element => !element.children.length && element.textContent.includes(`Message ${80}:`));
        if (!last) return false;
        const box = last.getBoundingClientRect(), edge = list.getBoundingClientRect();
        return box.height > 0 && box.top >= edge.top - 1 && box.bottom <= edge.bottom + 1;
      })(),
      layout: localStorage.getItem("aha2.task-tool-layout") ?? Object.keys(localStorage).filter(key => /tool/i.test(key)).map(key => `${key}=${localStorage.getItem(key)}`).join(";"),
      width: innerWidth, height: innerHeight, title: document.querySelector("#ob-spot-title")?.textContent || "", spot: Boolean(document.querySelector(".ob-spot")),
    };
  });
}

// The owner has scrolled the conversation back a bit (the page follows the
// newest message otherwise), so its position is not just the end.
async function scrollConversationBack(page) {
  const top = await page.evaluate(() => {
    const scroller = [...document.querySelectorAll(".task-screen .conversation *")]
      .find(element => element.scrollHeight > element.clientHeight + 2 && /auto|scroll/.test(getComputedStyle(element).overflowY));
    if (!scroller) return -1;
    scroller.scrollTop = Math.round((scroller.scrollHeight - scroller.clientHeight) / 2);
    return scroller.scrollTop;
  });
  assert.ok(top > 0, `the conversation does not scroll (${top})`);
  await delay(300);
}

const overlap = (a, b) => Boolean(a && b && a.left < b.right - 1 && b.left < a.right - 1 && a.top < b.bottom - 1 && b.top < a.bottom - 1);

// The page as the owner left it: no box scrolled anywhere, a closed panel
// wholly outside the screen (past the grid that clips it) and off the
// conversation, an open one as it was,
// the conversation on screen with its scroll position.
// With barChanged, the guide's bar above the Task is gone (its dialog is
// open), the conversation grows and a list kept at its newest message keeps
// its distance from the bottom instead.
// barChanged "top": a list the reader scrolled back keeps its offset from
// the top instead.
function assertUndisturbed(state, base, label, {barChanged = false} = {}) {
  const where = `${label}: ${JSON.stringify(state)}`;
  assert.equal(state.gridScroll, 0, `task grid scrolled sideways — ${where}`);
  const scrolled = scrolls => Object.fromEntries(Object.entries(scrolls).map(([key, [left, top, gap]]) => [key, barChanged === "top" ? [left, top] : barChanged ? [left, gap] : [left, top]]));
  assert.deepEqual(scrolled(state.scrolls), scrolled(base.scrolls), `something on the page scrolled — ${where}`);
  if (!barChanged) assert.equal(state.streamScroll, base.streamScroll, `conversation scroll moved — ${where}`);
  assert.equal(state.panelOpen, base.panelOpen, `panel opened or closed — ${where}`);
  assert.equal(state.panelTool, base.panelTool, `panel tool changed — ${where}`);
  assert.equal(state.panelMode, base.panelMode, `panel mode changed — ${where}`);
  assert.equal(state.gridClass, base.gridClass, `task layout changed — ${where}`);
  assert.equal(state.layout, base.layout, `saved tool layout changed — ${where}`);
  assert.ok(state.conversation && state.conversation.right > 0 && state.conversation.left < state.width, `conversation off screen — ${where}`);
  // Sideways it never moves; the guide's own bar above the Task may come
  // and go (the guide dialog replaces it) and shift it up or down.
  assert.deepEqual([state.conversation.left, state.conversation.right], [base.conversation.left, base.conversation.right], `conversation moved — ${where}`);
  if (base.lastShown) assert.equal(state.lastShown, true, `newest message hidden — ${where}`);
  if (!state.panelOpen) {
    // Off to the right of the grid, which clips it: none of it is drawn.
    assert.ok(state.panel.left >= Math.min(state.grid.right, state.width), `closed panel came into the screen — ${where}`);
    assert.equal(overlap(state.panel, state.conversation), false, `closed panel over the conversation — ${where}`);
  } else {
    assert.deepEqual(state.panel, base.panel, `open panel moved — ${where}`);
  }
}

// The spotlight follows within a frame or two (and the guide may redraw the
// page on a read); look again for a moment before failing.
async function settled(page, base, label, options) {
  let state;
  let failure;
  for (let i = 0; i < 15; i++) {
    state = await snapshot(page);
    try {
      assertUndisturbed(state, base, label, options);
      failure = null;
    } catch (error) {
      failure = error;
      // A scroll that already happened never comes back by itself.
      if (state.gridScroll) break;
    }
    if (!failure && i >= 3) return state;
    await delay(100);
  }
  throw failure;
}

// The lit buttons: each inside the hole, reachable by a real pointer at its
// centre, clear of the bubble.
async function assertLit(page, selectors, label) {
  let shape;
  for (let i = 0; i < 20; i++) {
    shape = await page.evaluate(selectors => {
      const ring = [document.querySelector(".ob-spot-ring"), ...document.querySelectorAll(".ob-spot-ring-part")].filter(Boolean).map(item => item.getBoundingClientRect());
      const bubble = document.querySelector(".ob-spot-bubble").getBoundingClientRect();
      const missing = document.querySelector(".ob-spot")?.classList.contains("ob-spot-missing");
      return {missing, buttons: selectors.map(selector => {
        const element = document.querySelector(`.task-screen ${selector}`);
        if (!element || !element.getClientRects().length) return {selector, shown: false};
        const box = element.getBoundingClientRect();
        const x = (box.left + box.right) / 2, y = (box.top + box.bottom) / 2;
        const top = document.elementFromPoint(x, y);
        const inRing = ring.some(item => item.left <= box.left + 1 && item.top <= box.top + 1 && item.right >= box.right - 1 && item.bottom >= box.bottom - 1);
        const underBubble = x >= bubble.left && x <= bubble.right && y >= bubble.top && y <= bubble.bottom;
        return {selector, shown: true, inRing, hit: Boolean(top && element.contains(top)), underBubble, onScreen: x >= 0 && y >= 0 && x <= innerWidth && y <= innerHeight};
      })};
    }, selectors);
    if (!shape.missing && shape.buttons.every(item => !item.shown || (item.inRing && item.hit && !item.underBubble && item.onScreen))
      && shape.buttons.some(item => item.shown)) return shape;
    await delay(100);
  }
  assert.fail(`${label}: ${JSON.stringify(shape)}`);
}

// Clicks Next on the step and waits for the following one (one click each).
async function nextTo(page, title, label) {
  await next(page, label);
  await waitStep(page, title, title);
}

const zh = {chat: "主对话", composer: "追问和纠偏", status: "任务状态与控制", panel: "目标、工作区与改动", extend: "扩展能力", next: "下一步", done: "完成导览", skip: "跳过介绍", hide: "暂时收起", resume: "继续引导"};
const en = {chat: "Conversation", composer: "Follow up and correct course", status: "Task status and controls", panel: "Goal, workspace and changes", extend: "Extensions",
  next: "Next", done: "Finish tour", skip: "Skip the tour", hide: "Hide for now", resume: "Resume guide"};

// 3 -> 4 -> 5 -> Finish with the panel closed, on one screen size.
async function walkClosed(viewport, locale, words) {
  const label = `${viewport.width}x${viewport.height} closed panel`;
  seed(locale);
  const {context, page} = await open(viewport, locale);
  await startTour(page, words.chat);
  if (locale === "zh-CN") assert.equal((await page.locator(".onboarding-return-bar").innerText()).includes("首个任务导览中，随时可以跳过。"), true, "bar during the tour");
  await nextTo(page, words.composer, words.next);
  await nextTo(page, words.status, words.next);
  await scrollConversationBack(page);
  const base = await snapshot(page);
  assert.equal(base.panelOpen, false, `${label}: the panel starts closed`);
  assert.ok(base.streamScroll > 0, `${label}: conversation scrolled back ${JSON.stringify(base)}`);
  assert.equal(base.gridScroll, 0);
  assertUndisturbed(base, base, `${label} step 3`);
  await nextTo(page, words.panel, words.next);
  assert.equal(await page.locator(".ob-spot-progress").textContent(), locale === "zh-CN" ? "第 4 / 5 步" : "Step 4 of 5");
  await settled(page, base, `${label} step 4`);
  await assertLit(page, step4, `${label} step 4 buttons`);
  // One Next from step 4 is step 5.
  await next(page, words.next);
  await waitStep(page, words.extend, `${label} one Next to step 5`);
  await settled(page, base, `${label} step 5`);
  await assertLit(page, step5, `${label} step 5 buttons`);
  await bubble(page).getByRole("button", {name: words.done, exact: true}).click();
  await page.locator(".ob-spot").waitFor({state: "detached"});
  const after = await settled(page, base, `${label} after Finish`);
  // With the spotlight gone the conversation takes the pointer again.
  const hit = await page.evaluate(() => {
    const box = document.querySelector(".task-screen .conversation-stream").getBoundingClientRect();
    const top = document.elementFromPoint((box.left + box.right) / 2, (box.top + box.bottom) / 2);
    return Boolean(top?.closest(".conversation"));
  });
  assert.equal(hit, true, `${label}: conversation covered after the tour ${JSON.stringify(after)}`);
  const bar = await page.locator(".onboarding-return-bar").innerText();
  if (locale === "zh-CN") assert.equal(bar.includes("导览结束。点击「返回首装引导」进入最后一步。"), true, `end of tour: ${bar}`);
  else assert.equal(bar.includes("Tour finished. Choose Return to setup for the last step."), true, `end of tour: ${bar}`);
  assert.doesNotMatch(bar, /继续运行|照常运行|keeps running/, "the bar promises the task keeps running");
  assert.deepEqual(page.errors, [], `${label}: page errors`);
  await context.close();
}

try {
  // 1. The owner's screen, Chinese, panel closed.
  await walkClosed({width: 1912, height: 912}, "zh-CN", zh);
  // 2. Medium and narrow screens, English: the panel overlays the
  // conversation when open below 900px, the title bar shrinks its buttons.
  await walkClosed({width: 1024, height: 768}, "en-US", en);
  await walkClosed({width: 820, height: 700}, "en-US", en);
  await walkClosed({width: 390, height: 800}, "en-US", en);

  // 3. Hide at step 3, open Task Memory, resume: steps 4 and 5 leave the
  // open panel (split, then the overlay on a narrower screen) as it is, and
  // so does Finish.
  for (const viewport of [{width: 1912, height: 912}, {width: 820, height: 700}]) {
    const label = `${viewport.width}x${viewport.height} open panel`;
    seed();
    const {context, page} = await open(viewport, "zh-CN");
    await startTour(page, zh.chat);
    await nextTo(page, zh.composer, zh.next);
    await nextTo(page, zh.status, zh.next);
    await bubble(page).getByRole("button", {name: zh.hide, exact: true}).click();
    await page.locator(".ob-spot").waitFor({state: "detached"});
    await page.locator('.task-screen .task-tool-actions [data-task-tool="memory"]').click();
    await page.locator('.task-screen .task-tool-panel.open[data-task-panel="memory"]').waitFor();
    await delay(400);
    await page.locator(".onboarding-return-bar").getByRole("button", {name: zh.resume}).click();
    await waitStep(page, zh.status, `${label} resumed`);
    const base = await snapshot(page);
    assert.equal(base.panelOpen, true, `${label}: the panel is open`);
    await nextTo(page, zh.panel, zh.next);
    await settled(page, base, `${label} step 4`);
    await assertLit(page, step4, `${label} step 4 buttons`);
    await nextTo(page, zh.extend, zh.next);
    await settled(page, base, `${label} step 5`);
    await assertLit(page, step5, `${label} step 5 buttons`);
    // The last step offers Finish only.
    await bubble(page).getByRole("button", {name: zh.done, exact: true}).click();
    await page.locator(".ob-spot").waitFor({state: "detached"});
    await settled(page, base, `${label} after Finish`);
    assert.deepEqual(page.errors, [], `${label}: page errors`);
    await context.close();
  }

  // 4. Panel closed: Return to setup from step 4, the guide's tour button
  // on the same (not redrawn) task, then Skip from step 4, at the owner's
  // size. The guide's dialog takes the bar above the Task away and gives it
  // back: a conversation at its newest message is there again afterwards,
  // one the reader scrolled back keeps its place, all as before Return.
  for (const [viewport, reading] of [[{width: 1912, height: 912}, false], [{width: 1912, height: 912}, true], [{width: 390, height: 800}, false]]) {
    const label = `${viewport.width}x${viewport.height} skip and return, ${reading ? "scrolled back" : "at the newest message"}`;
    seed();
    const {context, page} = await open(viewport, "zh-CN");
    await startTour(page, zh.chat);
    await nextTo(page, zh.composer, zh.next);
    await nextTo(page, zh.status, zh.next);
    if (reading) await scrollConversationBack(page);
    const base = await snapshot(page);
    const [, top, gap] = base.scrolls["div#conversation-list.messages"];
    if (reading) assert.ok(top > 0 && gap > 2 && !base.lastShown, `${label}: ${JSON.stringify(base)}`);
    else assert.ok(top > 0 && gap <= 2 && base.lastShown, `${label}: ${JSON.stringify(base)}`);
    await nextTo(page, zh.panel, zh.next);
    await settled(page, base, `${label} step 4`);
    await page.locator(".onboarding-return-bar").getByRole("button", {name: "返回首装引导"}).click();
    await page.locator("dialog.onboarding-dialog[open]").waitFor();
    await settled(page, base, `${label} guide open over step 4`, {barChanged: reading ? "top" : true});
    // Open in the guide's summary starts the tour over on the task already open.
    await page.locator("dialog.onboarding-dialog[open] #onboarding-summary-task").click();
    await waitStep(page, zh.chat, `${label} tour again`);
    await settled(page, base, `${label} area 1 again`);
    await nextTo(page, zh.composer, zh.next);
    await nextTo(page, zh.status, zh.next);
    await nextTo(page, zh.panel, zh.next);
    await settled(page, base, `${label} step 4 again`);
    await assertLit(page, step4, `${label} step 4 buttons again`);
    await bubble(page).getByRole("button", {name: zh.skip, exact: true}).click();
    await page.locator(".ob-spot").waitFor({state: "detached"});
    await settled(page, base, `${label} after Skip`);
    assert.equal(await page.evaluate(() => localStorage.getItem("aha2.onboarding.tour-seen")), "1");
    assert.deepEqual(page.errors, [], `${label}: page errors`);
    await context.close();
  }

  // 4b. A finished guide and no bar: the first task opened from the Tasks
  // list (no bar above it), the conversation at its newest message or
  // scrolled back, the tour seen or not. The guide from the palette, then
  // Open in its summary on the same task: the bar comes up above the Task
  // for the first time and the conversation loses height. One at its newest
  // message stays there (the newest message in view), one scrolled back
  // keeps its place, through area 1, Skip or Finish, and after.
  for (const [viewport, language, words, reading, seen] of [
    [{width: 390, height: 800}, "en-US", en, false, false], [{width: 390, height: 800}, "en-US", en, false, true],
    [{width: 390, height: 800}, "en-US", en, true, true], [{width: 1912, height: 912}, "zh-CN", zh, false, true]]) {
    const label = `${viewport.width}x${viewport.height} no bar, ${reading ? "scrolled back" : "at the newest message"}, tour ${seen ? "seen" : "never seen"}`;
    seed(language, {dismissed: true});
    const {context, page} = await open(viewport, language);
    // Straight onto the Tasks list (a hash set while the app still starts
    // may be lost).
    if (seen) await context.addInitScript(() => localStorage.setItem("aha2.onboarding.tour-seen", "1"));
    await page.goto(`${url}#tasks`);
    await page.locator(`.task-card[data-task="${firstTask.id}"] [data-task-open]`).click();
    await page.locator("#message-form").waitFor();
    await page.waitForFunction(() => [...document.querySelectorAll("#conversation-list *")].some(element => !element.children.length && element.textContent.includes("Message 80:")));
    await delay(500);
    if (reading) {
      // A real wheel: a task just opened keeps a list set by script at its
      // newest message.
      const box = await page.locator("#conversation-list").boundingBox();
      await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
      await page.mouse.wheel(0, -1500);
      await delay(600);
    }
    const base = await snapshot(page);
    assert.equal(await page.locator(".onboarding-return-bar").count(), 0, `${label}: no bar to start with`);
    const [, top, gap] = base.scrolls["div#conversation-list.messages"];
    if (reading) assert.ok(top > 0 && gap > 2 && !base.lastShown, `${label}: ${JSON.stringify(base)}`);
    else assert.ok(top > 0 && gap <= 2 && base.lastShown, `${label}: ${JSON.stringify(base)}`);
    const moved = {barChanged: reading ? "top" : true};
    await page.keyboard.press("Control+k");
    await page.locator("#command-palette-input").fill("setup");
    await page.locator("#command-palette-input").press("Enter");
    await page.locator("dialog.onboarding-dialog[open] #onboarding-summary-task").click();
    await waitStep(page, words.chat, `${label} area 1`);
    await page.locator(".onboarding-return-bar").waitFor();
    await settled(page, base, `${label} area 1`, moved);
    if (seen) {
      await bubble(page).getByRole("button", {name: words.skip, exact: true}).click();
    } else {
      for (const title of [words.composer, words.status, words.panel, words.extend]) await nextTo(page, title, words.next);
      await settled(page, base, `${label} area 5`, moved);
      await bubble(page).getByRole("button", {name: words.done, exact: true}).click();
    }
    await page.locator(".ob-spot").waitFor({state: "detached"});
    await settled(page, base, `${label} after the tour`, moved);
    assert.deepEqual(page.errors, [], `${label}: page errors`);
    await context.close();
  }

  // 5. Buttons the page does not show: the step lights the rest; with none
  // of them it says the area is not shown, dims nothing and scrolls nothing.
  {
    const label = "1912x912 missing buttons";
    seed();
    const {context, page} = await open({width: 1912, height: 912}, "zh-CN");
    await startTour(page, zh.chat);
    await page.addStyleTag({content: '.task-tool-actions [data-task-tool="context"], .task-tool-actions [data-task-tool="hardware"] { display: none !important; }'});
    await nextTo(page, zh.composer, zh.next);
    await nextTo(page, zh.status, zh.next);
    const base = await snapshot(page);
    await nextTo(page, zh.panel, zh.next);
    await settled(page, base, `${label} step 4 without Context`);
    const lit4 = await assertLit(page, step4, `${label} step 4 buttons`);
    assert.deepEqual(lit4.buttons.map(item => item.shown), [true, false, true]);
    await page.addStyleTag({content: ".task-tool-actions .task-tool-button { display: none !important; }"});
    await nextTo(page, zh.extend, zh.next);
    await page.locator(".ob-spot.ob-spot-missing").waitFor();
    assert.equal(await page.locator("#ob-spot-body").textContent(), "这块区域在当前窗口里没有显示，可以先看下一项。");
    await settled(page, base, `${label} step 5 with no buttons`);
    await bubble(page).getByRole("button", {name: zh.done, exact: true}).click();
    await page.locator(".ob-spot").waitFor({state: "detached"});
    await settled(page, base, `${label} after Finish`);
    assert.deepEqual(page.errors, [], `${label}: page errors`);
    await context.close();
  }

  console.log("Onboarding tour panel passed (steps 4 and 5 light the title bar's buttons and never the side panel: at 1912x912, 1024x768, 820x700 and 390x800 nothing scrolls, the closed panel stays outside the screen and off the conversation through Next, one Next from 4 to 5, Finish and after; an open panel (split and overlay) stays as left through Hide/Resume, 4, 5 and Finish; Return to setup and back on the same task with the conversation at its newest message (1912x912, 390x800; the newest message stays in view) or scrolled back (its place kept), Skip from 4; the same with a finished guide and no bar before (390x800 seen and never seen, scrolled back; 1912x912); missing buttons left out and none at all reported without scrolling; the bar and the end of the tour promise nothing about the task running)");
} finally {
  await browser.close();
  await server.close();
}
