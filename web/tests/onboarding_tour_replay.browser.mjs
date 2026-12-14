import assert from "node:assert/strict";
import {setTimeout as delay} from "node:timers/promises";
import {bubble, launchBrowser, mock, next, now, reset, startServer, waitStep} from "./onboarding_walk_server.mjs";

// The first task's tour (task-1119): it comes up by itself once, after the
// first task is created. Opening the first task from the guide (Open in the
// summary, or step 3's Open first task) always takes the tour from area 1:
// with the guide unfinished or finished, after the tour was finished or
// skipped, and while that task is already open. Opening the task from the
// Tasks list brings no tour, a reload never restarts a tour under way (nor
// brings back one that is over), and Hide/Resume works as before. Nothing
// here deletes the tour-seen mark (or any storage), and nothing changes the
// guide's finish or the task, or creates or starts a task. Areas 4 and 5
// leave the Task grid where it was. Desktop (1912x912, Chinese), 820x700
// and a phone (390x800, English).
const server = await startServer();
const {url} = server;
const browser = await launchBrowser();

const zh = {chat: "主对话", composer: "追问和纠偏", status: "任务状态与控制", panel: "目标、工作区与改动", extend: "扩展能力", next: "下一步", done: "完成导览", skip: "跳过介绍",
  hide: "暂时收起", resume: "继续引导", back: "返回首装引导", open: "打开"};
const en = {chat: "Conversation", composer: "Follow up and correct course", status: "Task status and controls", panel: "Goal, workspace and changes", extend: "Extensions",
  next: "Next", done: "Finish tour", skip: "Skip the tour", hide: "Hide for now", resume: "Resume guide", back: "Return to setup", open: "Open"};
const titles = words => [words.chat, words.composer, words.status, words.panel, words.extend];

function seed(language, {task = false, dismissed = false} = {}) {
  reset({language});
  Object.assign(mock.pet, {enabled: true, activated: true, model: true, name: "Pip", introStatus: "done", intro: "Hi"});
  mock.projects.push({id: "project_a", name: "Alpha", project_type: "git", created_at: now(), updated_at: now()});
  mock.workspaces.push({id: "workspace_a", project_id: "project_a", name: "Main", root_path: "/srv/a", transport: "native", locality: "local", health: "ready",
    capabilities: {codex: {status: "ready"}}, created_at: now()});
  if (task) mock.tasks.push({id: "task_a", code: "task-001", project_id: "project_a", workspace_id: "workspace_a", title: "Look around", status: "waiting_user",
    current_goal: "Look around", created_at: now(), updated_at: now()});
  if (dismissed) mock.dismissedAt = now();
}

async function newPage(viewport, locale) {
  const context = await browser.newContext({locale, viewport});
  const page = await context.newPage();
  page.errors = [];
  page.on("pageerror", error => page.errors.push(error.message));
  // Writes the page sends (none of them may finish the guide again, touch a
  // task or start one); reads and the guide's own state reads are fine.
  page.writes = [];
  page.on("request", request => {
    const path = new URL(request.url()).pathname;
    // The app's own background update check is not the guide's.
    if (request.method() !== "GET" && path.startsWith("/api/v1/") && path !== "/api/v1/system/update/check") page.writes.push(`${request.method()} ${path}`);
  });
  return {context, page};
}

const dialog = page => page.locator("dialog.onboarding-dialog[open]");
const bar = page => page.locator(".onboarding-return-bar");
const spot = page => page.locator(".ob-spot");
const progress = page => page.locator(".ob-spot-progress").textContent();

// Opening the guide on purpose: Ctrl+K, "setup".
async function openGuide(page) {
  await page.locator(".command-palette-trigger").first().waitFor({state: "attached"});
  await page.keyboard.press("Control+k");
  await page.locator("#command-palette-input").fill("setup");
  await page.locator("#command-palette-input").press("Enter");
  await dialog(page).waitFor();
}
// An ordinary open: the Tasks list, then the task's card.
async function openFromList(page, id) {
  await page.evaluate(() => { location.hash = "#tasks"; });
  const card = page.locator(`.task-card[data-task="${id}"] [data-task-open]`);
  await card.waitFor();
  await card.click();
  await page.locator("#message-form").waitFor();
}

// A reload of the open task: the page comes back to it (its address has
// no route of its own; a #tasks route would land on the list).
async function reloadTask(page) {
  await page.evaluate(() => history.replaceState(null, "", location.pathname));
  await page.reload();
  await page.locator("#message-form").waitFor();
}

// No tour comes up: wait a moment for one that would.
async function assertNoTour(page, label) {
  await delay(900);
  assert.equal(await spot(page).count(), 0, `${label}: a tour came up`);
}

// Areas 4 and 5 leave the Task grid alone: it is not scrolled sideways, a
// closed side panel stays past the grid's right edge, and the lit buttons
// take a pointer at their centre.
async function assertGridStill(page, label) {
  let state;
  for (let i = 0; i < 15; i++) {
    state = await page.evaluate(() => {
      const grid = document.querySelector(".task-screen .task-grid");
      const panel = document.querySelector(".task-screen .task-tool-panel");
      const g = grid.getBoundingClientRect(), p = panel.getBoundingClientRect();
      // One hole per target (the outline around several only places them).
      const parts = [...document.querySelectorAll(".ob-spot-ring-part")];
      const ring = (parts.length ? parts : [...document.querySelectorAll(".ob-spot-ring")]).map(item => item.getBoundingClientRect());
      const lit = [...document.querySelectorAll(".task-screen .task-tool-actions .task-tool-button")].filter(button => {
        const box = button.getBoundingClientRect();
        return box.width && ring.some(item => item.left <= box.left + 1 && item.top <= box.top + 1 && item.right >= box.right - 1 && item.bottom >= box.bottom - 1);
      });
      const hits = lit.every(button => {
        const box = button.getBoundingClientRect();
        const top = document.elementFromPoint((box.left + box.right) / 2, (box.top + box.bottom) / 2);
        return Boolean(top && button.contains(top));
      });
      return {scrollLeft: grid.scrollLeft, open: panel.classList.contains("open"), panelLeft: Math.round(p.left), gridRight: Math.round(g.right), lit: lit.length, hits};
    });
    if (state.scrollLeft === 0 && (state.open || state.panelLeft >= state.gridRight) && state.lit >= 3 && state.hits) return;
    if (state.scrollLeft) break;
    await delay(100);
  }
  assert.fail(`${label}: ${JSON.stringify(state)}`);
}

// Next through the five areas from where the tour stands, checking the
// title of each and the grid at areas 4 and 5; ends with Finish.
async function walkTour(page, words, from, label) {
  const names = titles(words);
  for (let index = from; index < 5; index++) {
    await waitStep(page, names[index], `${label} area ${index + 1}`);
    assert.equal(await progress(page), words === zh ? `第 ${index + 1} / 5 步` : `Step ${index + 1} of 5`);
    if (index >= 3) await assertGridStill(page, `${label} area ${index + 1}`);
    await next(page, index === 4 ? words.done : words.next);
  }
  await spot(page).waitFor({state: "detached"});
}

const seenMark = page => page.evaluate(() => localStorage.getItem("aha2.onboarding.tour-seen"));

// Open next to the first task in the guide's summary.
async function openFromSummary(page) {
  await dialog(page).locator(".onboarding-summary").waitFor();
  await dialog(page).locator("#onboarding-summary-task").click();
}

try {
  // 1. Desktop, Chinese: the first task made through the guide's task walk,
  // its tour comes up by itself once.
  seed("zh-CN");
  const {context, page} = await newPage({width: 1912, height: 912}, "zh-CN");
  await page.goto(url);
  await dialog(page).locator("#onboarding-tasks").click();
  await waitStep(page, "创建任务", "task walk");
  await page.locator('[data-dialog="task"]').first().click();
  await waitStep(page, "选项目和工作区", "task where");
  await next(page, zh.next);
  await waitStep(page, "确认模型和运行方式", "task runtime");
  await next(page, zh.next);
  await waitStep(page, "写下要做的事", "task content");
  await bubble(page).getByRole("button", {name: "填入示例"}).click();
  await next(page, zh.next);
  await waitStep(page, "由你确认创建", "task create");
  await page.locator("#task-dialog .dialog-actions .primary").click();
  await page.locator("#message-form").waitFor();
  assert.equal(mock.tasks.length, 1);
  assert.equal(await seenMark(page), null);
  assert.match(await bar(page).innerText(), /首个任务导览中，随时可以跳过。/);
  await walkTour(page, zh, 0, "first tour");
  assert.equal(await seenMark(page), "1", "the first tour leaves its mark");
  assert.match(await bar(page).innerText(), /导览结束。点击「返回首装引导」进入最后一步。/);

  // The Tasks list and reloads bring no tour back.
  await openFromList(page, "task_1");
  await assertNoTour(page, "list open after the first tour");
  await reloadTask(page);
  await assertNoTour(page, "reload after the first tour");

  // 2. The guide unfinished: Open in the summary, with that task open here,
  // takes the tour from area 1 as a replay. Skip at area 2, then Open
  // again: area 1, all the way through.
  await bar(page).getByRole("button", {name: zh.back}).click();
  await openFromSummary(page);
  await waitStep(page, zh.chat, "Open on the open task");
  assert.equal(await progress(page), "第 1 / 5 步");
  assert.match(await bar(page).innerText(), /正在重新体验首个任务导览，随时可以跳过。/);
  await next(page, zh.next);
  await waitStep(page, zh.composer, "replay area 2");
  await bubble(page).getByRole("button", {name: zh.skip, exact: true}).click();
  await spot(page).waitFor({state: "detached"});
  assert.match(await bar(page).innerText(), /导览结束。点击「返回首装引导」进入最后一步。/);
  await bar(page).getByRole("button", {name: zh.back}).click();
  await openFromSummary(page);
  await walkTour(page, zh, 0, "Open after Skip");

  // Step 3's Open first task, from the Tasks list (not on the task): the
  // same, from area 1.
  await page.evaluate(() => { location.hash = "#tasks"; });
  await page.locator('.task-card[data-task="task_1"]').waitFor();
  await bar(page).getByRole("button", {name: zh.back}).click();
  await dialog(page).locator('[data-onboarding-step="2"]').click();
  await dialog(page).locator("#onboarding-open-task").click();
  await page.locator("#message-form").waitFor();
  await waitStep(page, zh.chat, "step 3 Open first task");
  assert.equal(await progress(page), "第 1 / 5 步");
  await bubble(page).getByRole("button", {name: zh.skip, exact: true}).click();
  await spot(page).waitFor({state: "detached"});

  // 3. Finish the guide; the Tasks list still brings no tour; Open from the
  // finished guide twice in a row (palette, then the bar).
  await bar(page).getByRole("button", {name: zh.back}).click();
  await dialog(page).locator("#onboarding-finish").click();
  await dialog(page).locator("#onboarding-finish-confirm").click();
  await page.waitForFunction(() => !document.querySelector("dialog.onboarding-dialog")?.open);
  const finishedAt = mock.dismissedAt;
  assert.ok(finishedAt, "the guide is finished");
  await openFromList(page, "task_1");
  await assertNoTour(page, "list open after finishing");
  await openGuide(page);
  await openFromSummary(page);
  await walkTour(page, zh, 0, "Open 1 after finishing");
  assert.match(await bar(page).innerText(), /导览结束。需要时可以点击「返回首装引导」再次体验。/, "a finished guide has no last step to go to");
  await bar(page).getByRole("button", {name: zh.back}).click();
  await openFromSummary(page);
  await waitStep(page, zh.chat, "Open 2 after finishing");
  assert.equal(await progress(page), "第 1 / 5 步");
  // Hide, then Resume: back at its area.
  await next(page, zh.next);
  await waitStep(page, zh.composer, "Open 2 area 2");
  await bubble(page).getByRole("button", {name: zh.hide, exact: true}).click();
  await spot(page).waitFor({state: "detached"});
  await bar(page).getByRole("button", {name: zh.resume}).click();
  await waitStep(page, zh.composer, "Open 2 resumed");
  // A reload in the middle does not restart it.
  await next(page, zh.next);
  await waitStep(page, zh.status, "Open 2 area 3");
  await reloadTask(page);
  await waitStep(page, zh.status, "Open 2 after a reload");
  assert.equal(await progress(page), "第 3 / 5 步");
  await walkTour(page, zh, 2, "Open 2 to the end");

  // Over: reloads and the Tasks list bring no tour back.
  await reloadTask(page);
  await assertNoTour(page, "reload after a tour from the guide");
  await openFromList(page, "task_1");
  await assertNoTour(page, "list open after a tour from the guide");

  // Nothing but reads, the create and the guide's one finish went out.
  assert.equal(mock.dismissedAt, finishedAt, "the finish was not redone");
  assert.equal(mock.tasks.length, 1);
  assert.equal(mock.taskPosts.length, 1);
  assert.deepEqual(mock.startChecks, []);
  assert.deepEqual(page.writes.filter(write => write !== "POST /api/v1/tasks" && write !== "PUT /api/v1/onboarding/dismiss"), [], "writes besides the create and the finish");
  assert.equal(await seenMark(page), "1");
  assert.deepEqual(page.errors, []);
  await context.close();

  // 4. A finished guide and an existing task, at 820x700 (Chinese) and on a
  // phone (English): never seen first (a plain tour, not a replay), then
  // seen; Open takes it from area 1 each time and fits a phone; a reload
  // after it is over and the Tasks list bring none back.
  for (const [viewport, language, words] of [[{width: 820, height: 700}, "zh-CN", zh], [{width: 390, height: 800}, "en-US", en]]) {
    const label = `${viewport.width}x${viewport.height} finished guide`;
    seed(language, {task: true, dismissed: true});
    const {context, page} = await newPage(viewport, language);
    await page.goto(url);
    // The guide opened and hidden (its bar up), the tour never seen: the
    // task from the Tasks list brings no tour, also after a reload.
    await openGuide(page);
    await dialog(page).locator("#onboarding-park").click();
    await bar(page).waitFor();
    await openFromList(page, "task_a");
    await assertNoTour(page, `${label} list open with the guide hidden`);
    await reloadTask(page);
    await assertNoTour(page, `${label} reload with the guide hidden`);
    assert.equal(await seenMark(page), null);
    for (const round of [1, 2, 3]) {
      await openGuide(page);
      await dialog(page).locator(".onboarding-summary").waitFor();
      const fits = await dialog(page).locator("#onboarding-summary-task").evaluate(button => {
        button.scrollIntoView({block: "nearest"});
        const box = button.getBoundingClientRect();
        const top = document.elementFromPoint((box.left + box.right) / 2, (box.top + box.bottom) / 2);
        return {inside: box.left >= 0 && box.right <= innerWidth + 1 && box.height >= 16, hit: Boolean(top && button.contains(top)), box: [box.left, box.top, box.right, box.bottom].map(Math.round)};
      });
      assert.ok(fits.inside && fits.hit, `${label} Open round ${round}: ${JSON.stringify(fits)}`);
      await dialog(page).locator("#onboarding-summary-task").click();
      await page.locator("#message-form").waitFor();
      await waitStep(page, words.chat, `${label} round ${round}`);
      const plain = words === zh ? /首个任务导览中，随时可以跳过。/ : /Touring your first task\. Skip any time\./;
      const replay = words === zh ? /正在重新体验首个任务导览/ : /Replaying the first task tour/;
      assert.match(await bar(page).innerText(), round === 1 ? plain : replay, `${label} round ${round} bar`);
      if (round === 2) {
        await bubble(page).getByRole("button", {name: words.skip, exact: true}).click();
        await spot(page).waitFor({state: "detached"});
      } else {
        await walkTour(page, words, 0, `${label} round ${round}`);
      }
      await reloadTask(page);
      await assertNoTour(page, `${label} reload after round ${round}`);
    }
    await openFromList(page, "task_a");
    await assertNoTour(page, `${label} list open`);
    assert.deepEqual(page.writes, [], `${label}: writes`);
    assert.equal(await seenMark(page), "1");
    assert.deepEqual(page.errors, []);
    await context.close();
  }

  // 5. An existing first task, the guide unfinished and the tour never seen:
  // the guide opened, then only hidden (no task walk), and the task opened
  // from the Tasks list brings no tour, nor does a reload. Open in the
  // guide's summary then takes it from area 1 (not as a replay).
  for (const [viewport, language, words] of [[{width: 1912, height: 912}, "zh-CN", zh], [{width: 820, height: 700}, "en-US", en], [{width: 390, height: 800}, "en-US", en]]) {
    const label = `${viewport.width}x${viewport.height} unfinished guide hidden`;
    seed(language, {task: true});
    const {context, page} = await newPage(viewport, language);
    await page.goto(url);
    // With a task already there the guide may not show by itself.
    await dialog(page).waitFor({timeout: 3000}).catch(() => {});
    if (!await dialog(page).count()) await openGuide(page);
    await dialog(page).locator("#onboarding-park").click();
    await bar(page).waitFor();
    await openFromList(page, "task_a");
    await assertNoTour(page, `${label}, list open`);
    await reloadTask(page);
    await assertNoTour(page, `${label}, reload`);
    assert.equal(await seenMark(page), null);
    await bar(page).getByRole("button", {name: words.back}).click();
    await openFromSummary(page);
    await waitStep(page, words.chat, `${label}, Open`);
    assert.equal(await progress(page), words === zh ? "第 1 / 5 步" : "Step 1 of 5");
    assert.match(await bar(page).innerText(), words === zh ? /首个任务导览中，随时可以跳过。/ : /Touring your first task\. Skip any time\./, `${label}, Open bar`);
    assert.equal(mock.dismissedAt, null, `${label}: the guide stays unfinished`);
    assert.deepEqual(page.writes, [], `${label}: writes`);
    assert.deepEqual(page.errors, []);
    await context.close();
  }

  // 6. No task: the summary offers no Open.
  seed("zh-CN", {dismissed: true});
  {
    const {context, page} = await newPage({width: 1912, height: 912}, "zh-CN");
    await page.goto(url);
    await openGuide(page);
    await delay(300);
    assert.equal(await dialog(page).locator("#onboarding-summary-task, #onboarding-open-task").count(), 0, "no task, no Open");
    assert.deepEqual(page.errors, []);
    await context.close();
  }

  console.log("Onboarding tour replay passed (first tour by itself once after the first task is created; Open in the summary and step 3's Open first task take it from area 1 every time: on the open task, after Skip, after Finish, twice in a row with the guide finished, never seen and seen, at 1912x912, 820x700 and 390x800; the Tasks list and reloads bring none back (also with the guide hidden, finished or not, and the tour never seen; at 1912x912, 820x700 and 390x800) and a reload mid-tour keeps its area; Hide/Resume; the bar words a replay and its end by the guide's state; areas 4 and 5 leave the grid still; no task, no Open; no storage deleted, nothing written but the create and the finish)");
} finally {
  await browser.close();
  await server.close();
}
