import assert from "node:assert/strict";
import {setTimeout as delay} from "node:timers/promises";
import {bubble, holdWrite, launchBrowser, mock, next, now, reset, startServer, waitStep} from "./onboarding_walk_server.mjs";

// One guide create, one object (task-1106, sixth review). A create the walk
// sends carries an operation id; until its outcome is known for sure every
// new attempt at that form sends the same id, and the server makes one
// object per id. So a save still on its way when its tab closed, reloaded or
// went quiet, and the retry the walk then allows, make one object between
// them, in either order. A proxy error after the server saved is "unknown",
// never "nothing was created". A late answer never reaches a later use of
// the form, and forms the walk did not open go out once, without an id.
// The counts below are what the tabs together sent and what the server made.
const server = await startServer();
const {url} = server;
const browser = await launchBrowser();

const freshContext = () => browser.newContext({locale: "en-US", viewport: {width: 1280, height: 860}});
async function newTab(context, init) {
  const page = await context.newPage();
  page.errors = [];
  page.on("pageerror", error => page.errors.push(error.message));
  if (init) await page.addInitScript(init);
  await page.goto(`${url}/`);
  return page;
}
async function openFromPalette(page) {
  await page.locator(".command-palette-trigger").first().waitFor({state: "attached"});
  await page.keyboard.press("Control+k");
  await page.locator("#command-palette-input").fill("open setup");
  await page.locator("#command-palette-input").press("Enter");
  await page.locator("dialog.onboarding-dialog[open]").waitFor();
}
async function takeOver(ctx) {
  const taker = await newTab(ctx);
  await openFromPalette(taker);
  return taker;
}
function wokenPet() {
  Object.assign(mock.pet, {enabled: true, activated: true, model: true, name: "Mochi", introStatus: "done", intro: "Hello", introTurn: "turn_1"});
}
const readyCaps = {codex: {status: "ready", version: "codex-cli 1.2.3"}};
function projectReady() {
  mock.projects.push({id: "project_a", name: "Alpha", project_type: "folder", created_at: now(), updated_at: now()});
  mock.workspaces.push({id: "workspace_A", project_id: "project_a", name: "Older", root_path: "/srv/a", transport: "native", locality: "local", health: "ready", capabilities: readyCaps, created_at: "2026-01-01T00:00:00Z"});
}
const barHint = page => page.locator(".onboarding-bar-hint");
const spotTitle = async page => (await page.locator("#ob-spot-title").textContent({timeout: 5000})).trim();
const waitTitle = (page, text, timeout = 6000) => page.locator("#ob-spot-title", {hasText: text}).waitFor({timeout});
const ops = posts => posts.map(post => post.onboarding_operation_id);
async function until(check, label, timeout = 5000) {
  const end = Date.now() + timeout;
  while (!check()) {
    if (Date.now() > end) throw new Error(`timed out: ${label}`);
    await delay(50);
  }
}

// The walk remembers the information steps already seen (also across a
// reload), so the form may open at Create the project directly.
async function openProjectStep(page, name, label) {
  await page.locator('[data-dialog="project"]').first().click();
  await page.locator("#project-dialog[open]").waitFor();
  await page.locator(".ob-spot-bubble #ob-spot-title").waitFor();
  await delay(300);
  await page.locator("#project-name").fill(name);
  for (let step = 0; step < 3 && await spotTitle(page) !== "Create the project"; step++) await next(page);
  await waitStep(page, "Create the project", `${label}: create`);
}
async function walkToCreate(page, name, label) {
  await page.locator("dialog.onboarding-dialog[open] #onboarding-projects").click();
  await openProjectStep(page, name, label);
}
async function takerWaits(taker) {
  await taker.locator("dialog.onboarding-dialog[open] #onboarding-projects").click();
  await taker.locator(".ob-spot").waitFor();
  await delay(700);
  return spotTitle(taker);
}
// The first task's walk up to its last step, the form filled.
async function walkToFirstTask(page, title, label) {
  await page.locator("dialog.onboarding-dialog[open] #onboarding-tasks").click();
  await page.locator('[data-dialog="task"]').first().click();
  await waitStep(page, "Choose the project and workspace", `${label}: where`);
  await next(page);
  await waitStep(page, "Check the model", `${label}: runtime`);
  await next(page);
  await waitStep(page, "Say what to do", `${label}: content`);
  await page.locator('#task-form input[name="title"]').fill(title);
  await page.locator('#task-form textarea[name="request"]').fill("Read only, please.");
  await next(page);
  await waitStep(page, "Create it yourself", `${label}: create`);
}
// The way back as stored, with failed: true while a check that did not get
// through is noted for it (its id, kept apart from the mark).
// The way back as the bar shows it: the stored mark, merged with the record
// each check keeps under its own key (a start in any of them ends it; else
// the answer to the check sent last, in one millisecond the one that tells
// more; a failure while it is the last check sent and no answer came back
// after it went). Older builds noted a
// failure in a key of its own (or in the mark): read that too, so the same
// assertions run against them.
const startMarkOf = page => page.evaluate(() => {
  const mark = JSON.parse(localStorage.getItem("aha2.onboarding.task-start") || "null");
  if (!mark) return null;
  if (mark.failed || (mark.check && localStorage.getItem("aha2.onboarding.task-start-failed") === mark.check)) mark.failed = true;
  const checks = [];
  for (let i = 0; i < localStorage.length; i++) {
    const key = localStorage.key(i);
    if (!key?.startsWith("aha2.onboarding.task-start.check.")) continue;
    const check = JSON.parse(localStorage.getItem(key) || "null");
    if (check?.task === mark.task && check.op === mark.op) checks.push(check);
  }
  if (!checks.length) return mark;
  if (checks.some(check => check.final)) return null;
  const weight = {start_unknown: 0, preparing: 1, start_failed: 2};
  let best = {state: mark.state, message: mark.message, at: mark.at || 0};
  for (const check of checks) {
    if (!check.state) continue;
    const more = check.at - best.at || weight[check.state] - weight[best.state] || ((check.message || "") > (best.message || "") ? 1 : 0);
    if (more > 0) best = check;
  }
  const latest = Math.max(mark.at || 0, ...checks.map(check => check.at));
  const failed = checks.some(check => check.failed && check.at === latest) && (mark.at || 0) !== latest
    && !checks.some(check => !check.failed && (check.at === latest || (check.state && (check.done ?? check.at) >= latest)));
  return {...mark, state: best.state, message: best.message, seen: best.at, ...(failed ? {failed: true} : {})};
});
const createButton = page => page.locator("#project-dialog .dialog-actions .primary");
const nothingCreated = /nothing was created|没有创建/;

try {
  // 1. The old tab's create is held before the server handles it; the old
  // tab closes; the tab that took over reads again, finds nothing yet and
  // creates again. Then the old request goes on. Both orders: the retry
  // lands first, or the old request does while the retry waits.
  for (const order of ["retry lands first", "old request lands first"]) {
    const label = `closed tab, ${order}`;
    reset();
    wokenPet();
    const ctx = await freshContext();
    const old = await newTab(ctx);
    await walkToCreate(old, "Same name", label);
    const oldGate = holdWrite("project", "before");
    await createButton(old).click();
    await oldGate.reached;
    const taker = await takeOver(ctx);
    assert.equal(await takerWaits(taker), "Another tab is saving", `${label}: the taker did not wait`);
    await old.close();
    await waitTitle(taker, "Another tab's save has no known result");
    await bubble(taker).getByRole("button", {name: "Read again"}).click();
    await waitStep(taker, "Create a project", `${label}: read again found nothing yet`);
    assert.equal(mock.projects.length, 0);
    await taker.locator('[data-dialog="project"]').first().click();
    await waitStep(taker, "Name the project", `${label}: retry`);
    assert.match(await taker.locator("#project-dialog [data-onboarding-retry]").innerText(), /same operation/, `${label}: the retry form did not say it reuses the save`);
    await taker.locator("#project-name").fill("Same name");
    await next(taker);
    await next(taker);
    await waitStep(taker, "Create the project", `${label}: retry create`);
    if (order === "retry lands first") {
      await createButton(taker).click();
      await taker.locator("#project-dialog[open]").waitFor({state: "detached", timeout: 3000});
      assert.equal(mock.projects.length, 1);
      oldGate.release();
    } else {
      const retryGate = holdWrite("project", "before");
      await createButton(taker).click();
      await retryGate.reached;
      oldGate.release();
      await until(() => mock.projects.length === 1, "old request created");
      retryGate.release();
      await taker.locator("#project-dialog[open]").waitFor({state: "detached", timeout: 3000});
    }
    await waitStep(taker, "Open the project", `${label}: goes on from what was saved`);
    await delay(500);
    assert.equal(mock.projectPosts.length, 2, `${label}: posts`);
    assert.equal(mock.projects.length, 1, `${label}: ${mock.projects.length} projects`);
    const [first, second] = ops(mock.projectPosts);
    assert.ok(first && first === second, `${label}: the retry did not reuse the operation (${first} / ${second})`);
    assert.equal(await taker.evaluate(() => localStorage.getItem("aha2.onboarding.saving")), null, `${label}: the settled save left its mark`);
    assert.deepEqual(taker.errors, [], label);
    if (order === "retry lands first") {
      // An ordinary create with the same name is its own project.
      await bubble(taker).getByRole("button", {name: "Hide for now"}).click();
      await taker.locator(".ob-spot").waitFor({state: "detached"});
      await taker.locator('[data-dialog="project"]').first().click();
      await taker.locator("#project-dialog[open]").waitFor();
      await taker.locator("#project-name").fill("Same name");
      await createButton(taker).click();
      await taker.locator("#project-dialog[open]").waitFor({state: "detached", timeout: 3000});
      assert.equal(mock.projects.length, 2, "an ordinary create with the same name was refused");
      assert.equal(mock.projectPosts[2].onboarding_operation_id, undefined, "an ordinary create carried an operation id");
    }
    await ctx.close();
  }

  // 2. The old tab is alive but its "still saving" answer comes late: the
  // taker counts it gone, reads again, finds nothing and creates again.
  // The old request then lands: one project, and the old tab says it saved.
  {
    const label = "late answer from a live tab";
    reset();
    wokenPet();
    const ctx = await freshContext();
    const old = await newTab(ctx, () => {
      const post = BroadcastChannel.prototype.postMessage;
      BroadcastChannel.prototype.postMessage = function (data) {
        if (data?.type === "save!") {
          setTimeout(() => post.call(this, data), 6000);
          return;
        }
        return post.call(this, data);
      };
    });
    await walkToCreate(old, "Late", label);
    const oldGate = holdWrite("project", "before");
    await createButton(old).click();
    await oldGate.reached;
    const taker = await takeOver(ctx);
    await taker.locator("dialog.onboarding-dialog[open] #onboarding-projects").click();
    await waitTitle(taker, "Another tab's save has no known result");
    await bubble(taker).getByRole("button", {name: "Read again"}).click();
    await waitStep(taker, "Create a project", `${label}: read again found nothing yet`);
    await openProjectStep(taker, "Late", label);
    await createButton(taker).click();
    await taker.locator("#project-dialog[open]").waitFor({state: "detached", timeout: 3000});
    oldGate.release();
    await barHint(old).filter({hasText: /went through/}).waitFor({timeout: 4000});
    await waitStep(taker, "Open the project", `${label}: taker goes on`);
    assert.equal(mock.projects.length, 1, `${label}: ${mock.projects.length} projects`);
    assert.equal(mock.projectPosts.length, 2);
    assert.ok(ops(mock.projectPosts)[0] && ops(mock.projectPosts)[0] === ops(mock.projectPosts)[1], `${label}: operation not reused`);
    assert.deepEqual([...old.errors, ...taker.errors], [], label);
    await ctx.close();
  }

  // 3. The same tab reloads while its create is on its way: the mark stays,
  // the walk says the result is unknown and offers to read again; the
  // retry reuses the operation. The old request lands after the retry.
  {
    const label = "reload while saving";
    reset();
    wokenPet();
    const ctx = await freshContext();
    const page = await newTab(ctx);
    await walkToCreate(page, "Reloaded", label);
    const gate = holdWrite("project", "before");
    await createButton(page).click();
    await gate.reached;
    await page.reload();
    const mark = JSON.parse(await page.evaluate(() => localStorage.getItem("aha2.onboarding.saving")) || "null");
    assert.ok(mark?.op && mark.op === mock.projectPosts[0].onboarding_operation_id, `${label}: the reload dropped the mark (${JSON.stringify(mark)})`);
    assert.equal(Object.keys(mark).sort().join(), "dialog,op,outcome,tab", `${label}: the mark holds more than ids`);
    await waitTitle(page, "The last save has no known result");
    assert.doesNotMatch(await bubble(page).innerText(), nothingCreated);
    await bubble(page).getByRole("button", {name: "Read again"}).click();
    await waitStep(page, "Create a project", `${label}: read again found nothing yet`);
    await openProjectStep(page, "Reloaded", label);
    await createButton(page).click();
    await page.locator("#project-dialog[open]").waitFor({state: "detached", timeout: 3000});
    gate.release();
    await waitStep(page, "Open the project", `${label}: goes on`);
    await delay(500);
    assert.equal(mock.projects.length, 1, `${label}: ${mock.projects.length} projects`);
    assert.equal(mock.projectPosts.length, 2);
    assert.ok(ops(mock.projectPosts)[0] === ops(mock.projectPosts)[1], `${label}: operation not reused`);
    assert.deepEqual(page.errors, [], label);
    await ctx.close();
  }

  // 4. The server saved, a proxy answered 502. Alone: the form says the
  // result is unknown (not that nothing was created); reading again finds
  // the project. Taken over: the old tab says unknown, the taker reads
  // again and finds the same project.
  for (const after of ["sent again", "closed"]) {
    const label = `502 after the save, one tab, form ${after}`;
    reset();
    wokenPet();
    const ctx = await freshContext();
    const page = await newTab(ctx);
    await walkToCreate(page, "Masked", label);
    mock.maskWrites = {project: 502};
    await createButton(page).click();
    await page.locator("#project-dialog[open] [data-onboarding-retry]").waitFor({timeout: 4000});
    assert.equal(mock.projects.length, 1);
    assert.doesNotMatch(await page.locator("body").innerText(), nothingCreated, `${label}: said nothing was created`);
    const mark = JSON.parse(await page.evaluate(() => localStorage.getItem("aha2.onboarding.saving")) || "null");
    assert.equal(mark?.outcome, "unknown", `${label}: the unknown result was not kept`);
    if (after === "sent again") {
      // The same form sent again: the same operation, the same project.
      await waitStep(page, "Create the project", `${label}: the walk stays on the form`);
      await createButton(page).click();
      await page.locator("#project-dialog[open]").waitFor({state: "detached", timeout: 3000});
      assert.equal(mock.projectPosts.length, 2);
      assert.ok(ops(mock.projectPosts)[0] && ops(mock.projectPosts)[0] === ops(mock.projectPosts)[1], `${label}: operation not reused`);
    } else {
      // Closed: the walk holds on the unknown result until the owner reads
      // again, which finds what the server saved.
      await page.evaluate(() => document.querySelector("#project-dialog").close());
      await waitTitle(page, "The last save has no known result");
      assert.doesNotMatch(await bubble(page).innerText(), nothingCreated);
      await bubble(page).getByRole("button", {name: "Read again"}).click();
      assert.equal(mock.projectPosts.length, 1);
    }
    await waitStep(page, "Open the project", `${label}: goes on from what was saved`);
    assert.equal(mock.projects.length, 1);
    assert.deepEqual(page.errors, [], label);
    await ctx.close();
  }
  {
    const label = "502 after the save, taken over";
    reset();
    wokenPet();
    const ctx = await freshContext();
    const old = await newTab(ctx);
    await walkToCreate(old, "Masked", label);
    mock.maskWrites = {project: 502};
    const gate = holdWrite("project", "after");
    await createButton(old).click();
    await gate.reached;
    const taker = await takeOver(ctx);
    assert.equal(await takerWaits(taker), "Another tab is saving");
    gate.release();
    await old.locator("#project-dialog[open]").waitFor({state: "detached", timeout: 4000});
    await barHint(old).filter({hasText: /no clear answer/}).waitFor({timeout: 4000});
    assert.doesNotMatch(await barHint(old).innerText(), nothingCreated, `${label}: the old tab said nothing was created`);
    await waitTitle(taker, "Another tab's save has no known result");
    await bubble(taker).getByRole("button", {name: "Read again"}).click();
    await waitStep(taker, "Open the project", `${label}: the taker found the same project`);
    assert.equal(mock.projectPosts.length, 1);
    assert.equal(mock.projects.length, 1);
    assert.deepEqual([...old.errors, ...taker.errors], [], label);
    await ctx.close();
  }

  // 5. The old tab closes its busy form after the takeover and opens an
  // ordinary one in the same dialog: the old request's answer, refused or
  // saved, neither closes, resets nor writes into it, and it saves once,
  // without an operation id.
  for (const outcome of ["refused", "saved"]) {
    const label = `old answer ${outcome}, new form`;
    reset();
    wokenPet();
    const ctx = await freshContext();
    const old = await newTab(ctx);
    await walkToCreate(old, "Old", label);
    const gate = holdWrite("project", "before");
    await createButton(old).click();
    await gate.reached;
    const taker = await takeOver(ctx);
    await old.locator("#project-dialog[open] [data-onboarding-taken]").waitFor({timeout: 4000});
    await old.keyboard.press("Escape");
    await old.locator("#project-dialog[open]").waitFor({state: "detached"});
    await old.locator('[data-dialog="project"]').first().click();
    await old.locator("#project-dialog[open]").waitFor();
    await old.locator("#project-name").fill("Fresh");
    if (outcome === "refused") mock.failWrites = {project: 422};
    gate.release();
    await until(() => outcome === "refused" ? !mock.failWrites.project : mock.projects.length === 1, "old answer");
    await delay(800);
    assert.equal(await old.locator("#project-dialog[open]").count(), 1, `${label}: the old answer closed the new form`);
    assert.equal(await old.locator("#project-name").inputValue(), "Fresh", `${label}: the new form was reset`);
    assert.equal(await old.locator("#project-dialog [data-form-error], #project-dialog [data-onboarding-taken]").count(), 0, `${label}: the old answer wrote into the new form`);
    assert.equal(await old.locator("#project-form").getAttribute("data-submitting"), null, `${label}: the new form is stuck busy`);
    await createButton(old).click();
    await old.locator("#project-dialog[open]").waitFor({state: "detached", timeout: 3000});
    assert.equal(mock.projectPosts.length, 2, `${label}: the new form did not save once`);
    assert.equal(mock.projectPosts[1].name, "Fresh");
    assert.equal(mock.projectPosts[1].onboarding_operation_id, undefined, `${label}: the ordinary form carried an operation id`);
    assert.deepEqual(mock.projects.map(item => item.name), outcome === "refused" ? ["Fresh"] : ["Old", "Fresh"]);
    assert.deepEqual([...old.errors, ...taker.errors], [], label);
    await ctx.close();
  }

  // 6. Storage events never arrive in the old tab: an ordinary form opened
  // away from the walk saves on its first click, once, without an id.
  {
    const label = "missed storage event, ordinary form";
    reset();
    wokenPet();
    projectReady();
    const ctx = await freshContext();
    const old = await newTab(ctx);
    await old.locator("dialog.onboarding-dialog[open] #onboarding-tasks").click();
    await waitStep(old, "Create a task", `${label}: walk under way`);
    await old.evaluate(() => Object.defineProperty(StorageEvent.prototype, "key", {configurable: true, get: () => null}));
    for (let attempt = 0; attempt < 5 && !(await old.locator('[data-dialog="project"]').first().isVisible().catch(() => false)); attempt++) {
      await old.evaluate(() => { location.hash = "#projects"; });
      await delay(600);
    }
    await old.locator('[data-dialog="project"]').first().click();
    await old.locator("#project-dialog[open]").waitFor();
    await old.locator("#project-name").fill("Ordinary");
    const taker = await takeOver(ctx);
    await delay(800);
    await createButton(old).click();
    await old.locator("#project-dialog[open]").waitFor({state: "detached", timeout: 3000});
    assert.equal(mock.projectPosts.length, 1, `${label}: the first submit did not go out once`);
    assert.equal(mock.projectPosts[0].onboarding_operation_id, undefined);
    assert.deepEqual([...old.errors, ...taker.errors], [], label);
    await ctx.close();
  }

  // 7. The first task: the old tab closes with its create held, the taker
  // creates again; one task, started once.
  {
    const label = "first task, closed tab";
    reset();
    wokenPet();
    projectReady();
    const ctx = await freshContext();
    const toCreate = async (page, step) => {
      await page.locator('[data-dialog="task"]').first().click();
      await waitStep(page, "Choose the project and workspace", `${label}: ${step} where`);
      await next(page);
      await waitStep(page, "Check the model", `${label}: ${step} runtime`);
      await next(page);
      await waitStep(page, "Say what to do", `${label}: ${step} content`);
      await page.locator('#task-form input[name="title"]').fill("Same task");
      await page.locator('#task-form textarea[name="request"]').fill("Read only, please.");
      await next(page);
      await waitStep(page, "Create it yourself", `${label}: ${step} create`);
    };
    const old = await newTab(ctx);
    await old.locator("dialog.onboarding-dialog[open] #onboarding-tasks").click();
    await toCreate(old, "old");
    const gate = holdWrite("task", "before");
    await old.locator("#task-dialog .dialog-actions .primary").click();
    await gate.reached;
    const taker = await takeOver(ctx);
    await taker.locator("dialog.onboarding-dialog[open] #onboarding-tasks").click();
    await old.close();
    await waitTitle(taker, "Another tab's save has no known result");
    await bubble(taker).getByRole("button", {name: "Read again"}).click();
    await waitStep(taker, "Create a task", `${label}: read again found nothing yet`);
    await toCreate(taker, "retry");
    await taker.locator("#task-dialog .dialog-actions .primary").click();
    await taker.waitForFunction(() => !document.querySelector("#task-dialog[open]"));
    gate.release();
    await delay(1200);
    assert.equal(mock.taskPosts.length, 2);
    assert.ok(ops(mock.taskPosts)[0] && ops(mock.taskPosts)[0] === ops(mock.taskPosts)[1], `${label}: operation not reused`);
    assert.equal(mock.tasks.length, 1, `${label}: ${mock.tasks.length} tasks`);
    assert.equal(mock.taskStarts, 1, `${label}: started ${mock.taskStarts} times`);
    assert.deepEqual(taker.errors, [], label);
    await ctx.close();
  }

  // 8. The same tab, no takeover: the walk's busy form is closed and the
  // page's own form opened again (a new element: the page re-renders its
  // dialogs once one closes). The old answer, refused or saved, leaves it
  // alone; it saves once, without an operation id.
  for (const outcome of ["refused", "saved"]) {
    const label = `own tab, old answer ${outcome}`;
    reset();
    wokenPet();
    const ctx = await freshContext();
    const page = await newTab(ctx);
    await walkToCreate(page, "Old", label);
    const gate = holdWrite("project", "before");
    await createButton(page).click();
    await gate.reached;
    await page.evaluate(() => document.querySelector("#project-dialog").close());
    await delay(600);
    await bubble(page).getByRole("button", {name: "Hide for now"}).click().catch(() => {});
    await page.locator(".ob-spot").waitFor({state: "detached", timeout: 3000}).catch(() => {});
    await page.locator('[data-dialog="project"]').first().click();
    await page.locator("#project-dialog[open]").waitFor();
    await page.locator("#project-name").fill("Fresh");
    if (outcome === "refused") mock.failWrites = {project: 422};
    gate.release();
    await until(() => outcome === "refused" ? !mock.failWrites.project : mock.projects.length === 1, "old answer");
    await delay(800);
    assert.equal(await page.locator("#project-dialog[open]").count(), 1, `${label}: the old answer closed the new form`);
    assert.equal(await page.locator("#project-name").inputValue(), "Fresh", `${label}: the new form was reset`);
    assert.equal(await page.locator("#project-dialog [data-form-error]").count(), 0, `${label}: the old answer wrote into the new form`);
    assert.equal(await page.locator("#project-form").getAttribute("data-submitting"), null, `${label}: the new form is stuck busy`);
    await createButton(page).click();
    await page.locator("#project-dialog[open]").waitFor({state: "detached", timeout: 3000});
    assert.equal(mock.projectPosts.length, 2);
    assert.equal(mock.projectPosts[1].onboarding_operation_id, undefined, `${label}: the ordinary form carried an operation id`);
    assert.deepEqual(mock.projects.map(item => item.name), outcome === "refused" ? ["Fresh"] : ["Old", "Fresh"]);
    assert.deepEqual(page.errors, [], label);
    await ctx.close();
  }

  // 9. An SSH workspace with a password: the server saved it and a proxy
  // answered 502; the form sent again replays the same operation. The
  // server stores no password on a replay and says so; the page shows that
  // instead of "created" (seventh review).
  {
    const label = "SSH workspace 502, sent again";
    reset();
    wokenPet();
    mock.projects.push({id: "project_a", name: "Alpha", project_type: "folder", created_at: now(), updated_at: now()});
    const ctx = await freshContext();
    const page = await newTab(ctx);
    await page.locator("dialog.onboarding-dialog[open] #onboarding-projects").click();
    await page.locator('.project-row[data-project="project_a"]').click();
    await waitStep(page, "Add a workspace", `${label}: add`);
    await page.locator('[data-dialog="workspace"]').first().click();
    await waitStep(page, "Choose where it runs", `${label}: where`);
    await page.evaluate(() => {
      const form = document.querySelector("#workspace-form");
      const set = (name, value) => {
        const field = form.querySelector(`[name="${name}"]`);
        field.value = value;
        field.dispatchEvent(new Event("change", {bubbles: true}));
      };
      set("locality", "remote");
      set("transport", "ssh");
      set("ssh_host", "build.invalid");
      set("ssh_user", "owner");
      set("ssh_auth", "password");
      set("ssh_password", "mock-pass");
    });
    await next(page);
    await waitStep(page, "Enter the folder", `${label}: path`);
    await page.locator("#ws-root-path").fill("/home/owner/repo");
    await next(page);
    await waitStep(page, "Save the workspace", `${label}: save`);
    mock.maskWrites = {workspace: 502};
    await page.locator("#workspace-dialog .dialog-actions .primary").click();
    await page.locator("#workspace-dialog[open] [data-onboarding-retry]").waitFor({timeout: 4000});
    assert.equal(mock.workspaces.length, 1);
    mock.maskWrites = {};
    await page.locator("#workspace-dialog .dialog-actions .primary").click();
    await page.locator("#workspace-dialog[open]").waitFor({state: "detached", timeout: 3000});
    await page.locator(".banner.success", {hasText: "本次输入的密码未保存"}).waitFor({timeout: 3000});
    assert.doesNotMatch(await page.locator("body").innerText(), /Workspace 已创建/, `${label}: said the workspace was simply created`);
    assert.equal(mock.workspacePosts.length, 2);
    assert.ok(ops(mock.workspacePosts)[0] && ops(mock.workspacePosts)[0] === ops(mock.workspacePosts)[1], `${label}: operation not reused`);
    assert.deepEqual(mock.workspacePosts.map(post => [post.transport, Boolean(post.ssh_password)]), [["ssh", true], ["ssh", true]]);
    assert.equal(mock.workspaces.length, 1);
    assert.deepEqual(page.errors, [], label);
    await ctx.close();
  }

  // 10. The first task is created but whether its first Turn started is
  // unknown (the server could not read it). The page says exactly that,
  // never "started"; the bar keeps a way back across a reload and from
  // another page; a failed check keeps it; a check that goes through starts
  // the one first message and clears it. No second task, no second start.
  // An ordinary create with the same answer keeps no way back.
  {
    const label = "first task, start unknown";
    reset();
    wokenPet();
    projectReady();
    mock.taskStart = "start_unknown";
    const ctx = await freshContext();
    const page = await newTab(ctx);
    await page.locator("dialog.onboarding-dialog[open] #onboarding-tasks").click();
    await page.locator('[data-dialog="task"]').first().click();
    await waitStep(page, "Choose the project and workspace", `${label}: where`);
    await next(page);
    await waitStep(page, "Check the model", `${label}: runtime`);
    await next(page);
    await waitStep(page, "Say what to do", `${label}: content`);
    await page.locator('#task-form input[name="title"]').fill("Unknown start");
    await page.locator('#task-form textarea[name="request"]').fill("Read only, please.");
    await next(page);
    await waitStep(page, "Create it yourself", `${label}: create`);
    await page.locator("#task-dialog .dialog-actions .primary").click();
    await page.waitForFunction(() => !document.querySelector("#task-dialog[open]"));
    // In the page's language (en-US here), with the error's own words.
    const banner = page.locator(".banner.error", {hasText: "whether its first turn started is not known yet"});
    await banner.waitFor({timeout: 4000});
    assert.match(await banner.innerText(), /injected: turns unreadable/, `${label}: the error's words went`);
    assert.doesNotMatch(await page.locator("body").innerText(), /任务已创建|首轮|created and started/, `${label}: Chinese start words or said started`);
    const startBar = page.locator('[data-onboarding-start="start_unknown"]');
    await startBar.waitFor({timeout: 4000});
    assert.match(await startBar.innerText(), /not known yet\. injected: turns unreadable$/, `${label}: the bar's words`);
    const startMark = async () => JSON.parse(await page.evaluate(() => localStorage.getItem("aha2.onboarding.task-start")) || "null");
    const mark = await startMark();
    assert.equal(mark?.task, "task_1", `${label}: no way back kept`);
    assert.equal(mark?.op, ops(mock.taskPosts)[0], `${label}: the way back is not the create's operation`);
    assert.equal(mock.taskStarts || 0, 0);
    // A reload keeps it; another page offers to open the task.
    await page.reload();
    await startBar.waitFor({timeout: 6000});
    await page.evaluate(() => { location.hash = "#projects"; });
    await page.getByRole("button", {name: "Open the task"}).click({timeout: 6000});
    // On the task's own page the bar no longer offers to open it.
    await page.getByRole("button", {name: "Open the task"}).waitFor({state: "detached", timeout: 4000});
    await startBar.waitFor();
    // A failed check keeps the way back.
    mock.startCheckFailures = [500];
    await page.getByRole("button", {name: "Check the first turn again"}).click();
    await page.getByText("That check did not get through").waitFor({timeout: 4000});
    assert.equal((await startMark())?.task, "task_1", `${label}: a failed check dropped the way back`);
    // A check that goes through starts it and clears the way back.
    await page.getByRole("button", {name: "Check the first turn again"}).click();
    await startBar.waitFor({state: "detached", timeout: 4000});
    assert.equal(await startMark(), null, `${label}: the way back stayed after the start`);
    assert.equal(mock.taskStarts, 1, `${label}: started ${mock.taskStarts} times`);
    assert.deepEqual(mock.startChecks, [mark.op, mark.op]);
    assert.equal(mock.taskPosts.length, 1);
    assert.equal(mock.tasks.length, 1);
    assert.deepEqual(page.errors, [], label);
    await ctx.close();
  }
  // 11. The first task is saved but a step after it failed: 500 naming it
  // (onboarding_create_incomplete). Its start is unknown, so the bar keeps
  // the way back by the create's operation, also once reading again found
  // the task, beside the form's error and a handoff warning, which stay.
  // With the guide finished it is still there on Models after a reload. A
  // check the server applied whose answer never came (the page closed) does
  // not leave a disabled "Checking" behind: the next page checks again and
  // clears it. One task, started once.
  {
    const label = "first task, 500 naming it";
    reset();
    wokenPet();
    projectReady();
    mock.taskStart = "start_unknown";
    mock.incompleteWrites = {task: true};
    const ctx = await freshContext();
    const page = await newTab(ctx);
    await page.locator("dialog.onboarding-dialog[open] #onboarding-tasks").click();
    await page.locator('[data-dialog="task"]').first().click();
    await waitStep(page, "Choose the project and workspace", `${label}: where`);
    await next(page);
    await waitStep(page, "Check the model", `${label}: runtime`);
    await next(page);
    await waitStep(page, "Say what to do", `${label}: content`);
    await page.locator('#task-form input[name="title"]').fill("Half made");
    await page.locator('#task-form textarea[name="request"]').fill("Read only, please.");
    await next(page);
    await waitStep(page, "Create it yourself", `${label}: create`);
    // A stand-in for the channel handoff panel's warning (task-1107).
    await page.evaluate(() => document.querySelector("#task-form .dialog-actions")?.insertAdjacentHTML("beforebegin",
      '<section id="task-channel-handoff"><p class="field-help warning" id="handoff-warning">Handoff warning stays</p></section>'));
    await page.locator("#task-dialog .dialog-actions .primary").click();
    await page.locator("#task-dialog[open] [data-form-error]", {hasText: "后续步骤没有完成"}).waitFor({timeout: 4000});
    const startMark = async tab => JSON.parse(await tab.evaluate(() => localStorage.getItem("aha2.onboarding.task-start")) || "null");
    const mark = await startMark(page);
    assert.equal(mark?.task, "task_1", `${label}: no way back to the task the 500 named`);
    assert.equal(mark?.op, ops(mock.taskPosts)[0], `${label}: the way back is not the create's operation`);
    assert.equal(mark?.state, "start_unknown", `${label}: not kept as unknown`);
    assert.ok(await page.locator("#task-dialog[open] #handoff-warning").isVisible(), `${label}: the handoff warning went`);
    // The form closed, reading again finds the task; the bar offers the way back.
    const reads = mock.onboardingReads;
    await page.locator("#task-dialog[open] .dialog-actions button:not(.primary)").first().click();
    await until(() => mock.onboardingReads > reads, `${label}: read again`);
    const startBar = page.locator('[data-onboarding-start="start_unknown"]');
    await startBar.waitFor({timeout: 4000});
    assert.match(await startBar.innerText(), /not known/, `${label}: the bar does not say unknown`);
    assert.doesNotMatch(await page.locator("body").innerText(), /任务已创建并启动|did not start/, `${label}: said started or failed`);
    assert.equal(mock.tasks.length, 1);
    // The guide is finished; the next read drops its resume mark.
    mock.dismissedAt = now();
    await page.reload();
    await page.waitForFunction(() => !localStorage.getItem("aha2.onboarding.resume"), null, {timeout: 6000});
    await page.close();
    // On Models, in a new tab: the way back is there. The check reaches the
    // server, which starts the task, but its answer never comes back.
    const models = await newTab(ctx);
    await models.evaluate(() => { location.hash = "#models"; });
    await models.reload();
    const modelsBar = models.locator('[data-onboarding-start="start_unknown"]');
    await modelsBar.waitFor({timeout: 6000});
    // The answer never comes: the whole browser session ends with it held
    // (a page closed alone would send the request again), and what the
    // page had stored is opened again in a new one.
    let applied;
    const reached = new Promise(resolve => { applied = resolve; });
    await models.route("**/onboarding-start", async route => {
      await route.fetch();
      applied();
      await new Promise(() => {});
    });
    await models.getByRole("button", {name: "Check the first turn again"}).click();
    await reached;
    assert.equal(mock.taskStarts, 1, `${label}: the check did not start it`);
    assert.ok(await models.getByRole("button", {name: "Check the first turn again"}).isDisabled(), `${label}: no check under way shown`);
    const stored = await ctx.storageState();
    const errors = [...page.errors, ...models.errors];
    await ctx.close();
    // Opened again: ready to check, not stuck on a disabled "Checking".
    const ctx2 = await browser.newContext({locale: "en-US", viewport: {width: 1280, height: 860}, storageState: stored});
    const again = await newTab(ctx2);
    await again.evaluate(() => { location.hash = "#models"; });
    await again.reload();
    await again.locator('[data-onboarding-start="start_unknown"]').waitFor({timeout: 6000});
    const check = again.getByRole("button", {name: "Check the first turn again"});
    assert.equal(await check.isDisabled(), false, `${label}: stuck on a disabled check after the page closed`);
    assert.doesNotMatch(await again.locator(".onboarding-bar-hint").innerText(), /Checking/, `${label}: still says checking`);
    await check.click();
    await again.locator("[data-onboarding-start]").waitFor({state: "detached", timeout: 4000});
    assert.equal(await startMark(again), null, `${label}: the way back stayed after the start`);
    assert.equal(mock.taskStarts, 1, `${label}: started ${mock.taskStarts} times`);
    assert.deepEqual(mock.startChecks, [mark.op, mark.op]);
    assert.equal(mock.taskPosts.length, 1);
    assert.equal(mock.tasks.length, 1);
    assert.deepEqual([...errors, ...again.errors], [], label);
    await ctx2.close();
  }
  // 12. The create meets a conflict: this operation already belongs to an
  // earlier save whose task is gone (409 onboarding_operation_conflict
  // naming that old task, as the server answers). Nothing was made: no way
  // back to the old task, no "the last save has no known result" hold over
  // the page once the form closes, and the next create goes out under a new
  // operation and makes the one task.
  {
    const label = "first task, conflict naming a deleted task";
    reset();
    wokenPet();
    projectReady();
    mock.conflictWrites = {task: "task_gone"};
    const ctx = await freshContext();
    const page = await newTab(ctx);
    await walkToFirstTask(page, "Conflicted", label);
    await page.locator("#task-dialog .dialog-actions .primary").click();
    await page.locator("#task-dialog[open] [data-form-error]", {hasText: "新填写的内容没有保存"}).waitFor({timeout: 4000});
    assert.equal(await startMarkOf(page), null, `${label}: kept a way back to the deleted task`);
    assert.equal(await page.locator("[data-onboarding-retry]").count(), 0, `${label}: said the result is not known`);
    assert.match(await page.locator("#task-dialog[open] [data-onboarding-fresh]").innerText(), /new create/, `${label}: the form does not say the next save is new`);
    await page.locator("#task-dialog[open] .dialog-actions [data-close]").click();
    await page.waitForFunction(() => !document.querySelector("#task-dialog[open]"));
    await delay(600);
    const body = await page.locator("body").innerText();
    assert.doesNotMatch(body, /The last save has no known result|first task is created|首轮/, `${label}: an unknown hold or a created task after the conflict`);
    assert.equal(await page.locator("[data-onboarding-start]").count(), 0, `${label}: a way back after the conflict`);
    assert.equal(mock.tasks.length, 0);
    // Created again from the guide: a new operation, one task, started.
    mock.conflictWrites = {};
    await openFromPalette(page);
    await walkToFirstTask(page, "Created", `${label}: again`);
    await page.locator("#task-dialog .dialog-actions .primary").click();
    await page.waitForFunction(() => !document.querySelector("#task-dialog[open]"));
    const [conflicted, created] = ops(mock.taskPosts);
    assert.ok(conflicted && created && conflicted !== created, `${label}: the next create reused the conflicted operation`);
    assert.equal(mock.tasks.length, 1);
    assert.equal(mock.taskStarts, 1);
    assert.deepEqual(page.errors, [], label);
    await ctx.close();
  }

  // 13. Two tabs check the same way back. A check the other tab answers late
  // with a proxy 502 leaves what is stored alone: it never overwrites a
  // newer way back, and never brings back one the first tab's check cleared.
  // A real failure in the tab that checks still keeps it to check again.
  {
    const label = "two tabs check, a late 502";
    reset();
    wokenPet();
    projectReady();
    mock.taskStart = "start_unknown";
    const ctx = await freshContext();
    const page = await newTab(ctx);
    await walkToFirstTask(page, "Two tabs", label);
    await page.locator("#task-dialog .dialog-actions .primary").click();
    await page.waitForFunction(() => !document.querySelector("#task-dialog[open]"));
    await page.locator('[data-onboarding-start="start_unknown"]').waitFor({timeout: 4000});
    const mark = await startMarkOf(page);
    assert.equal(mark?.task, "task_1");
    // A real failure here keeps it.
    mock.startCheckFailures = [502];
    await page.getByRole("button", {name: "Check the first turn again"}).click();
    await page.getByText("That check did not get through").waitFor({timeout: 4000});
    assert.equal((await startMarkOf(page))?.op, mark.op, `${label}: a real failure dropped the way back`);
    const other = await newTab(ctx);
    await other.locator('[data-onboarding-start="start_unknown"]').waitFor({timeout: 6000});
    const held = [];
    let arrived;
    let sent = new Promise(resolve => { arrived = resolve; });
    await other.route("**/onboarding-start", route => { held.push(route); arrived(); });
    const late502 = async () => {
      await held.shift().fulfill({status: 502, contentType: "text/html", body: "<html>Bad Gateway</html>"});
      await delay(400);
    };
    // A newer way back replaces this one while the other tab's check is out.
    await other.getByRole("button", {name: "Check the first turn again"}).click();
    await sent;
    const newer = {task: "task_1", op: "guide_newer_operation", state: "preparing", message: ""};
    await page.evaluate(value => localStorage.setItem("aha2.onboarding.task-start", JSON.stringify(value)), newer);
    await late502();
    assert.deepEqual(await startMarkOf(page), newer, `${label}: a late 502 overwrote the newer way back`);
    await other.locator('[data-onboarding-start="preparing"]').waitFor({timeout: 4000});
    assert.equal(await other.getByText("That check did not get through").count(), 0, `${label}: the other tab shows a stale failure`);
    // The same with an answer that went through late: the start it reports
    // belongs to the replaced way back, so the newer one stays.
    await page.evaluate(value => localStorage.setItem("aha2.onboarding.task-start", JSON.stringify(value)), {...mark, failed: undefined});
    await other.locator('[data-onboarding-start="start_unknown"]').waitFor({timeout: 4000});
    sent = new Promise(resolve => { arrived = resolve; });
    await other.getByRole("button", {name: "Check the first turn again"}).click();
    await sent;
    await page.evaluate(value => localStorage.setItem("aha2.onboarding.task-start", JSON.stringify(value)), newer);
    await held.shift().continue();
    await until(() => mock.taskStarts === 1, `${label}: the late check did not reach the server`);
    await delay(400);
    assert.deepEqual(await startMarkOf(page), newer, `${label}: a late start answer cleared the newer way back`);
    // Back to the first way back; the other tab checks, the first tab's
    // check starts it and clears it, then the late 502 arrives.
    await page.evaluate(value => localStorage.setItem("aha2.onboarding.task-start", JSON.stringify(value)), {...mark, failed: undefined});
    await other.locator('[data-onboarding-start="start_unknown"]').waitFor({timeout: 4000});
    sent = new Promise(resolve => { arrived = resolve; });
    await other.getByRole("button", {name: "Check the first turn again"}).click();
    await sent;
    await page.getByRole("button", {name: "Check the first turn again"}).click();
    await page.locator("[data-onboarding-start]").waitFor({state: "detached", timeout: 4000});
    assert.equal(mock.taskStarts, 1);
    await late502();
    assert.equal(await startMarkOf(page), null, `${label}: a late 502 brought back the cleared way back`);
    for (const tab of [page, other]) assert.equal(await tab.locator("[data-onboarding-start]").count(), 0, `${label}: a way back is shown again`);
    await other.unroute("**/onboarding-start");
    assert.equal(mock.taskStarts, 1);
    assert.equal(mock.tasks.length, 1);
    assert.deepEqual([...page.errors, ...other.errors], [], label);
    await ctx.close();
  }
  // 14. The create went through but a proxy answered 502. The same form,
  // its title changed, goes out again under that operation and is refused
  // as a conflict: the form says the change was not saved and the earlier
  // save stands (not that the result is unknown, and no hold over the
  // page); the operation stays, so with the first title back it finds that
  // task. Three posts, one operation, one task, one start. Closed instead,
  // nothing is held: the walk goes on from the task that is there. With
  // that task deleted meanwhile, the changed form makes it again under the
  // operation.
  for (const variant of ["first title back", "form closed", "original deleted"]) {
    const label = `first task, 502 then a changed retry, ${variant}`;
    reset();
    wokenPet();
    projectReady();
    const ctx = await freshContext();
    const page = await newTab(ctx);
    await walkToFirstTask(page, "Original", label);
    const submit = page.locator("#task-dialog .dialog-actions .primary");
    mock.maskWrites = {task: 502};
    await submit.click();
    await page.locator("#task-dialog[open] [data-onboarding-retry]").waitFor({timeout: 4000});
    assert.equal(mock.tasks.length, 1);
    await page.locator('#task-form input[name="title"]').fill("Changed");
    if (variant === "original deleted") {
      mock.tasks.length = 0;
      await submit.click();
      await page.waitForFunction(() => !document.querySelector("#task-dialog[open]"));
      const [first, again] = ops(mock.taskPosts);
      assert.ok(first && first === again, `${label}: the operation changed`);
      assert.deepEqual(mock.tasks.map(task => task.title), ["Changed"]);
      assert.equal(await page.evaluate(() => localStorage.getItem("aha2.onboarding.saving")), null);
      assert.deepEqual(page.errors, [], label);
      await ctx.close();
      continue;
    }
    await submit.click();
    const kept = page.locator("#task-dialog[open] [data-onboarding-kept]");
    await kept.waitFor({timeout: 4000});
    assert.match(await kept.innerText(), /same operation/, `${label}: the form does not say the operation stays`);
    assert.equal(await page.locator("#task-dialog[open] [data-onboarding-retry]").count(), 0, `${label}: still says the result is unknown`);
    assert.match(await page.locator("#task-dialog[open] [data-form-error]").innerText(), /新填写的内容没有保存/);
    assert.equal((JSON.parse(await page.evaluate(() => localStorage.getItem("aha2.onboarding.saving")) || "null"))?.outcome, "kept");
    assert.doesNotMatch(await page.locator("body").innerText(), /The last save has no known result/, `${label}: an unknown hold after the conflict`);
    assert.equal(await startMarkOf(page), null, `${label}: a way back after the conflict`);
    assert.equal(mock.tasks.length, 1);
    if (variant === "form closed") {
      await page.locator("#task-dialog[open] .dialog-actions [data-close]").click();
      await page.waitForFunction(() => !document.querySelector("#task-dialog[open]"));
      await until(async () => !(await page.evaluate(() => localStorage.getItem("aha2.onboarding.saving"))), `${label}: the operation stayed once the walk went on`);
      await delay(400);
      assert.doesNotMatch(await page.locator("body").innerText(), /The last save has no known result|Another tab's save has no known result/, `${label}: an unknown hold once the form closed`);
      assert.equal(await page.locator("dialog.onboarding-dialog[open] #onboarding-tasks").count() + await page.locator("#task-dialog[open]").count(), 0, `${label}: asked to create the first task again`);
      assert.equal(mock.tasks.length, 1);
      assert.equal(mock.taskPosts.length, 2);
      assert.deepEqual(page.errors, [], label);
      await ctx.close();
      continue;
    }
    await page.locator('#task-form input[name="title"]').fill("Original");
    const answer = page.waitForResponse(response => response.request().method() === "POST" && new URL(response.url()).pathname === "/api/v1/tasks");
    await page.locator("#task-dialog .dialog-actions .primary").click();
    const found = await (await answer).json();
    await page.waitForFunction(() => !document.querySelector("#task-dialog[open]"));
    assert.equal(found.task?.id, "task_1", `${label}: the first content did not find the task`);
    assert.equal(found.replayed, true);
    const posted = ops(mock.taskPosts);
    assert.equal(posted.length, 3);
    assert.ok(posted[0] && posted.every(op => op === posted[0]), `${label}: operations ${posted.join(", ")}`);
    assert.equal(mock.tasks.length, 1);
    assert.equal(mock.taskStarts, 1);
    assert.equal(await page.evaluate(() => localStorage.getItem("aha2.onboarding.saving")), null, `${label}: the operation stayed after it found its task`);
    assert.deepEqual(page.errors, [], label);
    await ctx.close();
  }

  // 15. Two tabs check the same way back at once and the answers come back
  // in either order. The later check's start_failed with its reason stays,
  // whether the earlier check's proxy 502 comes after it or before it (and
  // before it, no failure is shown while the later check is still out),
  // and when the earlier check's older state comes after it; a start from
  // the earlier check ends it even after that. A failure of a check sent
  // after those still keeps it to check again, and one that goes through
  // starts the task once.
  for (const order of ["502 after", "502 before", "older state after", "started after"]) {
    const label = `two tabs check at once, ${order}`;
    reset();
    wokenPet();
    projectReady();
    mock.taskStart = "start_unknown";
    const ctx = await freshContext();
    const page = await newTab(ctx);
    await walkToFirstTask(page, "Rounds", label);
    await page.locator("#task-dialog .dialog-actions .primary").click();
    await page.waitForFunction(() => !document.querySelector("#task-dialog[open]"));
    await page.locator('[data-onboarding-start="start_unknown"]').waitFor({timeout: 4000});
    const other = await newTab(ctx);
    await other.locator('[data-onboarding-start="start_unknown"]').waitFor({timeout: 6000});
    const holdChecks = async tab => {
      const queue = [];
      let wake = () => {};
      await tab.route("**/onboarding-start", route => { queue.push(route); wake(); });
      return () => queue.length ? Promise.resolve(queue.shift()) : new Promise(resolve => { wake = () => { wake = () => {}; resolve(queue.shift()); }; });
    };
    const pageCheck = await holdChecks(page);
    const otherCheck = await holdChecks(other);
    const check = tab => tab.getByRole("button", {name: "Check the first turn again"}).click();
    await check(page);
    const early = await pageCheck();
    await check(other);
    const late = await otherCheck();
    const failedAnswer = {ok: true, task: mock.tasks[0], start_state: "start_failed", started: false, start_message: "首轮没有启动：工作区准备失败", start_error: "工作区准备失败"};
    const proxy = route => route.fulfill({status: 502, contentType: "text/html", body: "<html>Bad Gateway</html>"});
    if (order === "502 before") {
      await proxy(early);
      await delay(400);
      assert.ok(!(await startMarkOf(page))?.failed, `${label}: a failure shown while a later check was out`);
      assert.equal(await page.getByText("That check did not get through").count(), 0, `${label}: a failure shown while a later check was out`);
    }
    await late.fulfill({status: 200, contentType: "application/json", body: JSON.stringify(failedAnswer)});
    await other.locator('[data-onboarding-start="start_failed"]', {hasText: "工作区准备失败"}).waitFor({timeout: 4000});
    if (order === "502 after") await proxy(early);
    if (order === "older state after") {
      await early.fulfill({status: 200, contentType: "application/json", body: JSON.stringify({...failedAnswer, start_state: "start_unknown", start_message: "首轮是否已启动暂时无法确认", start_error: ""})});
    }
    if (order === "started after") {
      await early.continue();
      await until(() => mock.taskStarts === 1, `${label}: the earlier check did not reach the server`);
      await delay(400);
      assert.equal(await startMarkOf(page), null, `${label}: a start did not end the way back`);
      for (const tab of [page, other]) assert.equal(await tab.locator("[data-onboarding-start]").count(), 0, `${label}: a way back after the start`);
      assert.deepEqual([...page.errors, ...other.errors], [], label);
      await ctx.close();
      continue;
    }
    await delay(400);
    const mark = await startMarkOf(page);
    assert.equal(mark?.state, "start_failed", `${label}: the newer state was lost`);
    assert.equal(mark?.message, "工作区准备失败", `${label}: its reason was lost`);
    assert.ok(!mark?.failed, `${label}: an older failure was shown over the newer answer`);
    for (const tab of [page, other]) {
      await tab.locator('[data-onboarding-start="start_failed"]', {hasText: "工作区准备失败"}).waitFor({timeout: 4000});
      assert.equal(await tab.getByText("That check did not get through").count(), 0, `${label}: a stale failure shown`);
    }
    // A check sent now that fails: kept, with its reason, to check again.
    await check(page);
    await proxy(await pageCheck());
    await page.getByText("That check did not get through").waitFor({timeout: 4000});
    const failed = await startMarkOf(page);
    assert.ok(failed?.failed && failed.state === "start_failed" && failed.message === "工作区准备失败", `${label}: a real failure lost the way back or its reason`);
    // One that goes through starts the task once and ends it everywhere.
    await other.unroute("**/onboarding-start");
    await check(other);
    for (const tab of [page, other]) await tab.locator("[data-onboarding-start]").waitFor({state: "detached", timeout: 4000});
    await page.unroute("**/onboarding-start");
    assert.equal(mock.taskStarts, 1);
    assert.equal(mock.tasks.length, 1);
    assert.deepEqual([...page.errors, ...other.errors], [], label);
    await ctx.close();
  }
  // 16. Two tabs check the same way back in the same instant: both clicks
  // go out together, neither waiting for the other's request, and the
  // answers are then let back in a chosen order. Whichever tab gets the
  // start_failed with its reason, a proxy 502 to the other check (after it
  // or before it) leaves both bars on that state and reason, never on "did
  // not get through"; a start, before or after the other answer, ends it in
  // both tabs and is not brought back. One tab alone whose check fails is
  // kept with its reason, and checked again starts the task once. Each run
  // logs the order the requests arrived in, the order the answers went
  // back and what both bars say.
  {
    const label = "two tabs check in the same instant";
    const fresh = async () => {
      reset();
      wokenPet();
      projectReady();
      mock.taskStart = "start_unknown";
      const ctx = await freshContext();
      const page = await newTab(ctx);
      await walkToFirstTask(page, "Same instant", label);
      await page.locator("#task-dialog .dialog-actions .primary").click();
      await page.waitForFunction(() => !document.querySelector("#task-dialog[open]"));
      await page.locator('[data-onboarding-start="start_unknown"]').waitFor({timeout: 4000});
      const other = await newTab(ctx);
      await other.locator('[data-onboarding-start="start_unknown"]').waitFor({timeout: 6000});
      const arrived = [];
      const queues = {A: [], B: []};
      const tabs = {A: page, B: other};
      for (const name of ["A", "B"]) await tabs[name].route("**/onboarding-start", route => { arrived.push(name); queues[name].push(route); });
      return {ctx, tabs, arrived, queues, mark: await startMarkOf(page)};
    };
    const bar = async tab => await tab.locator("[data-onboarding-start]").count() ? tab.locator("[data-onboarding-start]").innerText() : "";
    const clickBoth = env => Promise.all(["A", "B"].map(name => env.tabs[name].evaluate(() => document.querySelector('[data-onboarding-bar="start-check"]').click())));
    const answer = async (env, name, kind, log) => {
      const route = env.queues[name].shift();
      log.push(`${name}:${kind}`);
      if (kind === "502") return route.fulfill({status: 502, contentType: "text/html", body: "<html>Bad Gateway</html>"});
      if (kind === "started") return route.continue();
      return route.fulfill({status: 200, contentType: "application/json", body: JSON.stringify({ok: true, task: mock.tasks[0], start_state: "start_failed", started: false, start_message: "首轮没有启动：工作区准备失败", start_error: "工作区准备失败"})});
    };
    const both = async (env, run) => {
      env.arrived.length = 0;
      await clickBoth(env);
      await until(() => env.queues.A.length === 1 && env.queues.B.length === 1, `${label}: ${run}: both checks did not go out`);
      return [...env.arrived];
    };
    const report = async (env, run, requests, answers) => {
      const bars = {A: await bar(env.tabs.A), B: await bar(env.tabs.B)};
      console.log(`  ${run}: requests ${requests.join(" ")}; answers ${answers.join(" ")}; bars ${JSON.stringify(bars)}`);
      return bars;
    };

    // start_failed and a 502, either way round, either tab, four times each.
    const env = await fresh();
    for (let run = 0; run < 8; run++) {
      const order = run < 4 ? "start_failed, then 502" : "502, then start_failed";
      const [told, proxied] = run % 2 ? ["B", "A"] : ["A", "B"];
      const name = `${order} (${told} told) #${run}`;
      await env.tabs.A.evaluate(value => {
        localStorage.removeItem("aha2.onboarding.task-start-failed");
        // And every check's record, kept under a key of its own.
        for (let i = localStorage.length; i--;) if (localStorage.key(i)?.startsWith("aha2.onboarding.task-start.check.")) localStorage.removeItem(localStorage.key(i));
        localStorage.setItem("aha2.onboarding.task-start", JSON.stringify(value));
        // The tab that writes hears no storage event of its own.
        window.dispatchEvent(new StorageEvent("storage", {key: "aha2.onboarding.task-start"}));
      }, env.mark);
      for (const tab of Object.values(env.tabs)) {
        await tab.locator('[data-onboarding-start="start_unknown"]').waitFor({timeout: 4000});
        await tab.locator('[data-onboarding-bar="start-check"]:not([disabled])').waitFor({timeout: 4000});
      }
      const requests = await both(env, name);
      const answers = [];
      if (order === "start_failed, then 502") {
        await answer(env, told, "start_failed", answers);
        for (const tab of Object.values(env.tabs)) await tab.locator('[data-onboarding-start="start_failed"]', {hasText: "工作区准备失败"}).waitFor({timeout: 4000});
        await answer(env, proxied, "502", answers);
      } else {
        await answer(env, proxied, "502", answers);
        await delay(300);
        await answer(env, told, "start_failed", answers);
      }
      await delay(500);
      const bars = await report(env, name, requests, answers);
      const mark = await startMarkOf(env.tabs.A);
      assert.equal(mark?.state, "start_failed", `${label}: ${name}: the newer state was lost`);
      assert.equal(mark?.message, "工作区准备失败", `${label}: ${name}: its reason was lost`);
      assert.ok(!mark?.failed, `${label}: ${name}: the other check's 502 was shown over the answer`);
      for (const [tab, text] of Object.entries(bars)) {
        assert.match(text, /工作区准备失败/, `${label}: ${name}: tab ${tab} lost the reason`);
        assert.doesNotMatch(text, /did not get through/, `${label}: ${name}: tab ${tab} says the check did not get through`);
      }
    }
    // One tab alone, its check fails for real: kept with its reason in
    // both tabs; checked again, the task starts once.
    {
      const name = "one tab's check fails, then checked again";
      await env.tabs.A.evaluate(() => document.querySelector('[data-onboarding-bar="start-check"]').click());
      await until(() => env.queues.A.length === 1, `${label}: ${name}: the check did not go out`);
      const answers = [];
      await answer(env, "A", "502", answers);
      for (const tab of Object.values(env.tabs)) await tab.getByText("That check did not get through").waitFor({timeout: 4000});
      const failed = await startMarkOf(env.tabs.A);
      assert.ok(failed?.failed && failed.state === "start_failed" && failed.message === "工作区准备失败", `${label}: ${name}: a real failure lost the way back or its reason`);
      await report(env, name, ["A"], answers);
      for (const tab of Object.values(env.tabs)) await tab.unroute("**/onboarding-start");
      await env.tabs.A.getByRole("button", {name: "Check the first turn again"}).click();
      for (const tab of Object.values(env.tabs)) await tab.locator("[data-onboarding-start]").waitFor({state: "detached", timeout: 4000});
      assert.equal(mock.taskStarts, 1);
      assert.equal(mock.tasks.length, 1);
      assert.deepEqual([...env.tabs.A.errors, ...env.tabs.B.errors], [], label);
      await env.ctx.close();
    }
    // A start, after the other check's start_failed or before its 502.
    for (const [order, run] of [["start_failed, then started", 0], ["start_failed, then started", 1], ["started, then 502", 0], ["started, then 502", 1]]) {
      const [first, second] = run ? ["B", "A"] : ["A", "B"];
      const name = `${order} (${first} first)`;
      const one = await fresh();
      const requests = await both(one, name);
      const answers = [];
      if (order === "start_failed, then started") {
        await answer(one, first, "start_failed", answers);
        for (const tab of Object.values(one.tabs)) await tab.locator('[data-onboarding-start="start_failed"]').waitFor({timeout: 4000});
        await answer(one, second, "started", answers);
      } else {
        await answer(one, first, "started", answers);
        for (const tab of Object.values(one.tabs)) await tab.locator("[data-onboarding-start]").waitFor({state: "detached", timeout: 4000});
        await answer(one, second, "502", answers);
      }
      await until(() => mock.taskStarts === 1, `${label}: ${name}: the start did not reach the server`);
      await delay(500);
      const bars = await report(one, name, requests, answers);
      assert.equal(await startMarkOf(one.tabs.A), null, `${label}: ${name}: the way back stayed or came back`);
      assert.deepEqual(bars, {A: "", B: ""}, `${label}: ${name}: a bar after the start`);
      assert.equal(mock.taskStarts, 1);
      assert.equal(mock.tasks.length, 1);
      assert.deepEqual([...one.tabs.A.errors, ...one.tabs.B.errors], [], label);
      await one.ctx.close();
    }
  }
  // 17. Two tabs check the same way back in the same millisecond (Date.now
  // held at one value in both tabs while both clicks go out together; the
  // check ids still differ), so which check is newer cannot be told. The
  // answer that tells more stays, whichever came back first: start_failed
  // with its reason over preparing (202) and over start_unknown, preparing
  // over start_unknown; both bars end on the same state and reason. A start
  // in the same millisecond still ends it, before or after the failure, and
  // nothing brings it back. With the real clock and one check sent after
  // the other, the later check's answer stays in either arrival order, also
  // preparing over an earlier start_failed; and both at once on the real
  // clock end the two tabs on the same state. Each run logs the requests,
  // the answers, the times the checks were sent at and both bars.
  {
    const label = "two tabs check in the same millisecond";
    const failedBody = {start_state: "start_failed", start_message: "首轮没有启动：工作区准备失败", start_error: "工作区准备失败"};
    const bodies = {
      start_failed: [200, failedBody],
      preparing: [202, {start_state: "preparing", start_message: "工作区正在准备"}],
      start_unknown: [200, {start_state: "start_unknown", start_message: "首轮状态未知"}],
    };
    const fresh = async () => {
      reset();
      wokenPet();
      projectReady();
      mock.taskStart = "start_unknown";
      const ctx = await freshContext();
      const page = await newTab(ctx);
      await walkToFirstTask(page, "Same millisecond", label);
      await page.locator("#task-dialog .dialog-actions .primary").click();
      await page.waitForFunction(() => !document.querySelector("#task-dialog[open]"));
      await page.locator('[data-onboarding-start="start_unknown"]').waitFor({timeout: 4000});
      const other = await newTab(ctx);
      await other.locator('[data-onboarding-start="start_unknown"]').waitFor({timeout: 6000});
      const arrived = [];
      const queues = {A: [], B: []};
      const tabs = {A: page, B: other};
      for (const name of ["A", "B"]) await tabs[name].route("**/onboarding-start", route => { arrived.push(name); queues[name].push(route); });
      return {ctx, tabs, arrived, queues, mark: await startMarkOf(page)};
    };
    const bar = async tab => await tab.locator("[data-onboarding-start]").count() ? tab.locator("[data-onboarding-start]").innerText() : "";
    // Clicks the check in a tab with Date.now held at `clock` (or the real
    // clock, recorded) while the click runs; gives the time it read and the
    // id the check marked the way back with.
    const click = (tab, clock) => tab.evaluate(held => {
      const real = Date.now;
      const read = [];
      const records = () => new Set(Array.from({length: localStorage.length}, (_, i) => localStorage.key(i)).filter(key => key?.startsWith("aha2.onboarding.task-start.check.")));
      const before = records();
      Date.now = () => { const value = held ?? real.call(Date); read.push(value); return value; };
      try {
        document.querySelector('[data-onboarding-bar="start-check"]').click();
      } finally {
        Date.now = real;
      }
      const written = [...records()].find(key => !before.has(key));
      return {at: read[0], check: written || JSON.parse(localStorage.getItem("aha2.onboarding.task-start") || "{}").check};
    }, clock);
    const answer = async (env, name, kind, log) => {
      const route = env.queues[name].shift();
      log.push(`${name}:${kind}`);
      if (kind === "started") return route.continue();
      if (kind === "502") return route.fulfill({status: 502, contentType: "text/html", body: "<html>Bad Gateway</html>"});
      const [status, body] = bodies[kind];
      return route.fulfill({status, contentType: "application/json", body: JSON.stringify({ok: true, task: mock.tasks[0], started: false, ...body})});
    };
    const resetMark = async env => {
      await env.tabs.A.evaluate(value => {
        localStorage.removeItem("aha2.onboarding.task-start-failed");
        // And every check's record, kept under a key of its own.
        for (let i = localStorage.length; i--;) if (localStorage.key(i)?.startsWith("aha2.onboarding.task-start.check.")) localStorage.removeItem(localStorage.key(i));
        localStorage.setItem("aha2.onboarding.task-start", JSON.stringify(value));
        // The tab that writes hears no storage event of its own.
        window.dispatchEvent(new StorageEvent("storage", {key: "aha2.onboarding.task-start"}));
      }, env.mark);
      for (const tab of Object.values(env.tabs)) {
        await tab.locator('[data-onboarding-start="start_unknown"]').waitFor({timeout: 4000});
        await tab.locator('[data-onboarding-bar="start-check"]:not([disabled])').waitFor({timeout: 4000});
      }
    };
    const report = async (env, run, requests, answers, sent) => {
      const bars = {A: await bar(env.tabs.A), B: await bar(env.tabs.B)};
      console.log(`  ${run}: requests ${requests.join(" ")}; answers ${answers.join(" ")}; sent at ${JSON.stringify(sent)}; bars ${JSON.stringify(bars)}`);
      return bars;
    };
    // Both clicks together; `clock` holds both clocks at one value.
    const both = async (env, run, clock) => {
      env.arrived.length = 0;
      const [a, b] = await Promise.all([click(env.tabs.A, clock), click(env.tabs.B, clock)]);
      await until(() => env.queues.A.length === 1 && env.queues.B.length === 1, `${label}: ${run}: both checks did not go out`);
      assert.ok(a.check && b.check && a.check !== b.check, `${label}: ${run}: the two checks share an id`);
      return {requests: [...env.arrived], sent: {A: a.at, B: b.at}};
    };
    const expectBars = (bars, state, run) => {
      const words = {start_failed: /did not start\. 工作区准备失败$/, preparing: /still being prepared/, start_unknown: /not known yet/}[state];
      for (const [tab, text] of Object.entries(bars)) {
        assert.match(text, words, `${label}: ${run}: tab ${tab} does not show ${state} and its words: ${text}`);
        assert.doesNotMatch(text, /did not get through/, `${label}: ${run}: tab ${tab} says the check did not get through`);
      }
      assert.equal(bars.A, bars.B, `${label}: ${run}: the two tabs differ`);
    };
    const settle = async (env, state) => {
      for (const tab of Object.values(env.tabs)) await tab.locator(`[data-onboarding-start="${state}"]`).waitFor({timeout: 4000});
      await delay(400);
    };

    // Same millisecond: each pair, either arrival order, either tab told first.
    const env = await fresh();
    const tied = [["preparing", "start_failed", "start_failed"], ["start_unknown", "start_failed", "start_failed"], ["start_unknown", "preparing", "preparing"]];
    let clock = 1_900_000_000_000;
    for (const [weak, strong, wins] of tied) {
      for (const [order, run] of [["weak first", 0], ["weak first", 1], ["strong first", 0], ["strong first", 1]]) {
        const [first, second] = run ? ["B", "A"] : ["A", "B"];
        const kinds = order === "weak first" ? [weak, strong] : [strong, weak];
        const name = `same ms: ${kinds[0]}, then ${kinds[1]} (${first} first)`;
        clock += 1000;
        await resetMark(env);
        const {requests, sent} = await both(env, name, clock);
        assert.deepEqual(sent, {A: clock, B: clock}, `${label}: ${name}: the checks were not sent in one millisecond`);
        const answers = [];
        await answer(env, first, kinds[0], answers);
        await settle(env, kinds[0]);
        await answer(env, second, kinds[1], answers);
        await delay(500);
        const bars = await report(env, name, requests, answers, sent);
        const mark = await startMarkOf(env.tabs.A);
        assert.equal(mark?.state, wins, `${label}: ${name}: ${wins} was lost`);
        assert.equal(mark?.seen, clock, `${label}: ${name}: the answer is not from the checks sent at ${clock}`);
        if (wins === "start_failed") assert.equal(mark?.message, "工作区准备失败", `${label}: ${name}: its reason was lost`);
        assert.ok(!mark?.failed, `${label}: ${name}: shown as a failed check`);
        expectBars(bars, wins, name);
      }
    }
    // The real clock, one check sent after the other: the later one's answer
    // stays, in either arrival order (preparing over an earlier failure too).
    for (const [early, late] of [["start_failed", "preparing"], ["preparing", "start_failed"]]) {
      for (const order of ["early answer first", "late answer first"]) {
        const name = `real clock, A sent ${early} then B ${late}, ${order}`;
        await resetMark(env);
        env.arrived.length = 0;
        const {at: a} = await click(env.tabs.A);
        await until(() => env.queues.A.length === 1, `${label}: ${name}: A did not go out`);
        await delay(20);
        const {at: b} = await click(env.tabs.B);
        await until(() => env.queues.B.length === 1, `${label}: ${name}: B did not go out`);
        assert.ok(b > a, `${label}: ${name}: B was not sent later`);
        const answers = [];
        const steps = order === "early answer first" ? [["A", early], ["B", late]] : [["B", late], ["A", early]];
        await answer(env, ...steps[0], answers);
        await settle(env, steps[0][1]);
        await answer(env, steps[1][0], steps[1][1], answers);
        await delay(500);
        const bars = await report(env, name, [...env.arrived], answers, {A: a, B: b});
        const mark = await startMarkOf(env.tabs.A);
        assert.equal(mark?.state, late, `${label}: ${name}: the later check's answer was lost`);
        assert.equal(mark?.seen, b, `${label}: ${name}: not the later check's answer`);
        expectBars(bars, late, name);
      }
    }
    // The real clock, both at once: whatever the clocks read, the two tabs end
    // on one state: the later check's, or with one millisecond the failure.
    const native = {tied: 0, apart: 0};
    for (let run = 0; run < 8; run++) {
      const kinds = run % 2 ? ["start_failed", "preparing"] : ["preparing", "start_failed"];
      const name = `real clock at once: ${kinds[0]} (A), then ${kinds[1]} (B) #${run}`;
      await resetMark(env);
      const {requests, sent} = await both(env, name);
      const answers = [];
      await answer(env, "A", kinds[0], answers);
      await settle(env, kinds[0]);
      await answer(env, "B", kinds[1], answers);
      await delay(500);
      const bars = await report(env, name, requests, answers, sent);
      const wins = sent.A === sent.B ? "start_failed" : sent.A > sent.B ? kinds[0] : kinds[1];
      native[sent.A === sent.B ? "tied" : "apart"]++;
      assert.equal((await startMarkOf(env.tabs.A))?.state, wins, `${label}: ${name}: ${wins} was lost`);
      expectBars(bars, wins, name);
    }
    console.log(`  real clock at once: ${native.tied} in one millisecond, ${native.apart} apart`);
    assert.deepEqual([...env.tabs.A.errors, ...env.tabs.B.errors], [], label);
    await env.ctx.close();

    // A start in the same millisecond ends it, before or after the failure,
    // and is not brought back.
    for (const [kinds, run] of [[["start_failed", "started"], 0], [["started", "start_failed"], 1]]) {
      const [first, second] = run ? ["B", "A"] : ["A", "B"];
      const name = `same ms: ${kinds[0]}, then ${kinds[1]} (${first} first)`;
      const one = await fresh();
      clock += 1000;
      const {requests, sent} = await both(one, name, clock);
      assert.deepEqual(sent, {A: clock, B: clock});
      const answers = [];
      await answer(one, first, kinds[0], answers);
      if (kinds[0] === "started") {
        for (const tab of Object.values(one.tabs)) await tab.locator("[data-onboarding-start]").waitFor({state: "detached", timeout: 4000});
      } else await settle(one, kinds[0]);
      await answer(one, second, kinds[1], answers);
      await until(() => mock.taskStarts === 1, `${label}: ${name}: the start did not reach the server`);
      await delay(500);
      const bars = await report(one, name, requests, answers, sent);
      assert.equal(await startMarkOf(one.tabs.A), null, `${label}: ${name}: the way back stayed or came back`);
      assert.deepEqual(bars, {A: "", B: ""}, `${label}: ${name}: a bar after the start`);
      assert.equal(mock.taskStarts, 1);
      assert.equal(mock.tasks.length, 1);
      assert.deepEqual([...one.tabs.A.errors, ...one.tabs.B.errors], [], label);
      await one.ctx.close();
    }
    // Both answers handled at the same moment: the two held answers are let
    // go together, neither waiting for the other's to be written, so each
    // tab works on what it holds before the other's write reaches it. Both
    // bars still end on the same state: start_failed and its reason over a
    // preparing to a check sent in the same millisecond (on a held clock and
    // on the real one, where the later check's answer stays when the clocks
    // differ); a start ends it in both tabs, started once, and a failure
    // written at that moment brings back neither the bar nor a retry, also
    // after a reload. An answer written while the other tab sends a new
    // check keeps its state and reason in both tabs, whether that check's
    // 502 then shows (the answer came back before it went) or not (after).
    // The two checks go on to the server, which holds both and then lets
    // both answers out in one go (not one browser command after the other).
    const release = async (env, kinds, log) => {
      mock.holdStarts = true;
      mock.startsHeld = [];
      await Promise.all(["A", "B"].map(name => {
        const route = env.queues[name].shift();
        return route.continue({headers: {...route.request().headers(), "x-test-tab": name}});
      }));
      await until(() => mock.startsHeld.length === 2, `${label}: the server did not get both checks`);
      const held = mock.startsHeld.splice(0);
      mock.holdStarts = false;
      for (const check of held) log.push(`${check.tab}:${kinds[check.tab]}`);
      for (const check of held) check.answer(kinds[check.tab]);
    };
    {
      const env = await fresh();
      const tally = {tied: 0, apart: 0};
      for (let run = 0; run < 16; run++) {
        const held = run < 8;
        const kinds = run % 2 ? {A: "start_failed", B: "preparing"} : {A: "preparing", B: "start_failed"};
        const name = `released together, ${held ? "same ms" : "real clock"}: A ${kinds.A}, B ${kinds.B} #${run}`;
        await resetMark(env);
        if (held) clock += 1000;
        const {requests, sent} = await both(env, name, held ? clock : undefined);
        const answers = [];
        await release(env, kinds, answers);
        await delay(600);
        const bars = await report(env, name, requests, answers, sent);
        const wins = sent.A === sent.B ? "start_failed" : sent.A > sent.B ? kinds.A : kinds.B;
        if (!held) tally[sent.A === sent.B ? "tied" : "apart"]++;
        const mark = await startMarkOf(env.tabs.A);
        assert.equal(mark?.state, wins, `${label}: ${name}: ${wins} was lost`);
        if (wins === "start_failed") assert.equal(mark?.message, "工作区准备失败", `${label}: ${name}: its reason was lost`);
        assert.ok(!mark?.failed, `${label}: ${name}: shown as a failed check`);
        expectBars(bars, wins, name);
      }
      console.log(`  released together on the real clock: ${tally.tied} in one millisecond, ${tally.apart} apart`);
      for (let run = 0; run < 6; run++) {
        const [told, next] = run % 2 ? ["B", "A"] : ["A", "B"];
        const name = `an answer to ${told} and a new check from ${next} at once #${run}`;
        await resetMark(env);
        env.arrived.length = 0;
        const first = await click(env.tabs[told]);
        await until(() => env.queues[told].length === 1, `${label}: ${name}: the first check did not go out`);
        await delay(5);
        const answers = [];
        const [, second] = await Promise.all([answer(env, told, "start_failed", answers), click(env.tabs[next])]);
        await until(() => env.queues[next].length === 1, `${label}: ${name}: the new check did not go out`);
        await answer(env, next, "502", answers);
        await delay(600);
        const bars = await report(env, name, [...env.arrived], answers, {[told]: first.at, [next]: second.at});
        const mark = await startMarkOf(env.tabs.A);
        assert.equal(mark?.state, "start_failed", `${label}: ${name}: the answer's state was lost`);
        assert.equal(mark?.message, "工作区准备失败", `${label}: ${name}: the answer's reason was lost`);
        for (const [tab, text] of Object.entries(bars)) assert.match(text, mark?.failed ? /did not get through.* 工作区准备失败$/ : /did not start\. 工作区准备失败$/, `${label}: ${name}: tab ${tab}: ${text}`);
        assert.equal(bars.A, bars.B, `${label}: ${name}: the two tabs differ`);
      }
      // Checked again from one tab, it starts once.
      for (const tab of Object.values(env.tabs)) await tab.unroute("**/onboarding-start");
      await env.tabs.B.getByRole("button", {name: "Check the first turn again"}).click();
      for (const tab of Object.values(env.tabs)) await tab.locator("[data-onboarding-start]").waitFor({state: "detached", timeout: 4000});
      assert.equal(mock.taskStarts, 1, `${label}: checked again, not started once`);
      assert.deepEqual([...env.tabs.A.errors, ...env.tabs.B.errors], [], label);
      await env.ctx.close();
    }
    for (let run = 0; run < 8; run++) {
      const held = run < 4;
      const kinds = run % 2 ? {A: "start_failed", B: "started"} : {A: "started", B: "start_failed"};
      const name = `released together, ${held ? "same ms" : "real clock"}: A ${kinds.A}, B ${kinds.B} #${run}`;
      const one = await fresh();
      if (held) clock += 1000;
      const {requests, sent} = await both(one, name, held ? clock : undefined);
      const answers = [];
      await release(one, kinds, answers);
      await until(() => mock.taskStarts === 1, `${label}: ${name}: the start did not reach the server`);
      await delay(600);
      const bars = await report(one, name, requests, answers, sent);
      assert.equal(await startMarkOf(one.tabs.A), null, `${label}: ${name}: the way back stayed or came back`);
      assert.deepEqual(bars, {A: "", B: ""}, `${label}: ${name}: a bar after the start`);
      for (const tab of Object.values(one.tabs)) assert.equal(await tab.getByRole("button", {name: "Check the first turn again"}).count(), 0, `${label}: ${name}: offers to check again after the start`);
      await one.tabs.B.reload();
      await one.tabs.B.locator("#app, body").first().waitFor();
      await delay(800);
      assert.equal(await one.tabs.B.locator("[data-onboarding-start]").count(), 0, `${label}: ${name}: the bar is back after a reload`);
      assert.equal(mock.taskStarts, 1, `${label}: ${name}: started ${mock.taskStarts} times`);
      assert.equal(mock.tasks.length, 1);
      assert.deepEqual([...one.tabs.A.errors, ...one.tabs.B.errors], [], label);
      await one.ctx.close();
    }
  }
  // 18. A check answered without a start state the server's protocol names
  // (a 200 page, a 204, 200 JSON without start_state or with one it does not
  // name, even saying started: true): it starts nothing,
  // so it counts as a check that did not get through. Both tabs keep the
  // way back with the earlier start_failed and its reason, also after a
  // reload, and checking again under the same operation starts it once.
  // At the same moment as another tab's start_failed (checks sent in one
  // millisecond, both answers let out together) that failure and its reason
  // stay; at the same moment as a start, the start ends it in both tabs and
  // nothing brings it back, also after a reload.
  {
    const label = "a check answered without a start state";
    const fresh = async () => {
      reset();
      wokenPet();
      projectReady();
      mock.taskStart = "start_unknown";
      const ctx = await freshContext();
      const page = await newTab(ctx);
      await walkToFirstTask(page, "No state", label);
      await page.locator("#task-dialog .dialog-actions .primary").click();
      await page.waitForFunction(() => !document.querySelector("#task-dialog[open]"));
      await page.locator('[data-onboarding-start="start_unknown"]').waitFor({timeout: 4000});
      const other = await newTab(ctx);
      await other.locator('[data-onboarding-start="start_unknown"]').waitFor({timeout: 6000});
      return {ctx, tabs: {A: page, B: other}, mark: await startMarkOf(page)};
    };
    const bar = async tab => await tab.locator("[data-onboarding-start]").count() ? tab.locator("[data-onboarding-start]").innerText() : "";
    const bars = async env => ({A: await bar(env.tabs.A), B: await bar(env.tabs.B)});
    const ready = tab => tab.locator('[data-onboarding-bar="start-check"]:not([disabled])').waitFor({timeout: 6000});
    const check = async tab => {
      await ready(tab);
      await tab.getByRole("button", {name: "Check the first turn again"}).click();
    };
    for (const kind of ["html200", "204", "nostate", "oddstate"]) {
      const env = await fresh();
      mock.startReplies.push("start_failed");
      await check(env.tabs.A);
      for (const tab of Object.values(env.tabs)) await tab.locator('[data-onboarding-start="start_failed"]', {hasText: "工作区准备失败"}).waitFor({timeout: 4000});
      mock.startReplies.push(kind);
      await check(env.tabs.B);
      await until(() => mock.startChecks.length === 2, `${label}: ${kind}: the check did not go out`);
      await env.tabs.B.waitForFunction(() => !document.querySelector('[data-onboarding-bar="start-check"][disabled]'));
      await delay(500);
      const after = await bars(env);
      console.log(`  ${kind} after start_failed: bars ${JSON.stringify(after)}; starts ${mock.taskStarts || 0}`);
      const mark = await startMarkOf(env.tabs.A);
      assert.equal(mark?.state, "start_failed", `${label}: ${kind}: the way back or its state was lost`);
      assert.equal(mark?.message, "工作区准备失败", `${label}: ${kind}: its reason was lost`);
      for (const [tab, text] of Object.entries(after)) assert.match(text, /did not get through.* 工作区准备失败$/, `${label}: ${kind}: tab ${tab}: ${text}`);
      assert.equal(mock.taskStarts || 0, 0, `${label}: ${kind}: started`);
      for (const tab of Object.values(env.tabs)) {
        await tab.reload();
        await tab.locator("[data-onboarding-start]").waitFor({timeout: 6000}).catch(() => {});
      }
      const reloaded = await bars(env);
      console.log(`  ${kind} after reloading both: bars ${JSON.stringify(reloaded)}`);
      for (const [tab, text] of Object.entries(reloaded)) assert.match(text, / 工作区准备失败$/, `${label}: ${kind}: tab ${tab} after a reload: ${text}`);
      if (!await env.tabs.A.getByRole("button", {name: "Check the first turn again"}).count()) {
        assert.fail(`${label}: ${kind}: nothing left to check again`);
        await env.ctx.close();
        continue;
      }
      await check(env.tabs.A);
      for (const tab of Object.values(env.tabs)) await tab.locator("[data-onboarding-start]").waitFor({state: "detached", timeout: 4000});
      assert.equal(mock.taskStarts, 1, `${label}: ${kind}: checked again, not started once`);
      assert.equal(mock.tasks.length, 1);
      assert.deepEqual([...new Set(mock.startChecks)], [env.mark.op], `${label}: ${kind}: a check under another operation`);
      assert.deepEqual([...env.tabs.A.errors, ...env.tabs.B.errors], [], label);
      await env.ctx.close();
    }
    // At the same moment as another tab's start_failed or start.
    let clock = 1_950_000_000_000;
    const runs = [["html200", "start_failed"], ["204", "start_failed"], ["nostate", "start_failed"], ["oddstate", "start_failed"], ["html200", "started"], ["204", "started"], ["nostate", "started"], ["oddstate", "started"]];
    for (const [index, [odd, known]] of runs.entries()) {
      const kinds = index % 2 ? {A: known, B: odd} : {A: odd, B: known};
      const name = `same moment: A ${kinds.A}, B ${kinds.B}`;
      const env = await fresh();
      const queues = {A: [], B: []};
      for (const tab of ["A", "B"]) await env.tabs[tab].route("**/onboarding-start", route => { queues[tab].push(route); });
      clock += 1000;
      const sent = await Promise.all(["A", "B"].map(tab => env.tabs[tab].evaluate(held => {
        const real = Date.now;
        let read = 0;
        Date.now = () => (read = held);
        try {
          document.querySelector('[data-onboarding-bar="start-check"]').click();
        } finally {
          Date.now = real;
        }
        return read;
      }, clock)));
      assert.deepEqual(sent, [clock, clock], `${label}: ${name}: not sent in one millisecond`);
      await until(() => queues.A.length === 1 && queues.B.length === 1, `${label}: ${name}: both checks did not go out`);
      mock.holdStarts = true;
      mock.startsHeld = [];
      await Promise.all(["A", "B"].map(tab => {
        const route = queues[tab].shift();
        return route.continue({headers: {...route.request().headers(), "x-test-tab": tab}});
      }));
      await until(() => mock.startsHeld.length === 2, `${label}: ${name}: the server did not get both checks`);
      const held = mock.startsHeld.splice(0);
      mock.holdStarts = false;
      for (const each of held) each.answer(kinds[each.tab]);
      if (known === "started") await until(() => mock.taskStarts === 1, `${label}: ${name}: the start did not reach the server`);
      await delay(600);
      const shown = await bars(env);
      console.log(`  ${name}: answers ${held.map(each => `${each.tab}:${kinds[each.tab]}`).join(" ")}; bars ${JSON.stringify(shown)}; starts ${mock.taskStarts || 0}`);
      if (known === "started") {
        assert.equal(await startMarkOf(env.tabs.A), null, `${label}: ${name}: the way back stayed or came back`);
        assert.deepEqual(shown, {A: "", B: ""}, `${label}: ${name}: a bar after the start`);
        for (const tab of Object.values(env.tabs)) assert.equal(await tab.getByRole("button", {name: "Check the first turn again"}).count(), 0, `${label}: ${name}: offers to check again after the start`);
        await env.tabs.B.reload();
        await env.tabs.B.locator("body").waitFor();
        await delay(800);
        assert.equal(await env.tabs.B.locator("[data-onboarding-start]").count(), 0, `${label}: ${name}: the bar is back after a reload`);
        assert.equal(mock.taskStarts, 1);
      } else {
        const mark = await startMarkOf(env.tabs.A);
        assert.equal(mark?.state, "start_failed", `${label}: ${name}: the failure was lost`);
        assert.equal(mark?.message, "工作区准备失败", `${label}: ${name}: its reason was lost`);
        for (const [tab, text] of Object.entries(shown)) assert.match(text, /did not start\. 工作区准备失败$/, `${label}: ${name}: tab ${tab}: ${text}`);
        await env.tabs.B.reload();
        await env.tabs.B.locator("[data-onboarding-start]").waitFor({timeout: 6000}).catch(() => {});
        assert.match(await bar(env.tabs.B), / 工作区准备失败$/, `${label}: ${name}: the failure is gone after a reload`);
        assert.equal(mock.taskStarts || 0, 0, `${label}: ${name}: started`);
      }
      assert.equal(mock.tasks.length, 1);
      assert.deepEqual([...env.tabs.A.errors, ...env.tabs.B.errors], [], label);
      await env.ctx.close();
    }
  }
  {
    const label = "ordinary task, start unknown";
    reset();
    wokenPet();
    projectReady();
    mock.tasks.push({id: "task_old", code: "task-000", project_id: "project_a", workspace_id: "workspace_A", title: "Earlier", status: "waiting_user", created_at: now(), updated_at: now()});
    mock.dismissedAt = now();
    mock.taskStart = "start_failed";
    const ctx = await freshContext();
    const page = await newTab(ctx);
    await page.evaluate(() => { location.hash = "#tasks"; });
    await page.locator('[data-dialog="task"]').first().click();
    await page.locator("#task-dialog[open]").waitFor();
    await page.locator('#task-form input[name="title"]').fill("Ordinary");
    await page.locator('#task-form textarea[name="request"]').fill("Read only, please.");
    await page.locator("#task-dialog .dialog-actions .primary").click();
    await page.waitForFunction(() => !document.querySelector("#task-dialog[open]"));
    await page.locator(".banner.error", {hasText: "首轮未能启动"}).waitFor({timeout: 4000});
    assert.doesNotMatch(await page.locator("body").innerText(), /任务已创建并启动/, `${label}: said started`);
    assert.equal(mock.taskPosts[0].onboarding_operation_id, undefined);
    assert.equal(await page.evaluate(() => localStorage.getItem("aha2.onboarding.task-start")), null, `${label}: kept a way back`);
    assert.equal(await page.locator("[data-onboarding-start]").count(), 0);
    assert.deepEqual(page.errors, [], label);
    await ctx.close();
  }

  console.log("Onboarding retry passed (one guide create, one object: a held create whose tab closed, went quiet or reloaded and the retry the walk then allows reuse one operation and make one project or task, started once, in either order; ordinary same-name creates stay separate; a proxy 502 after the save reads as unknown in both tabs and reading again finds it; a late answer never touches a later form, taken over or not; ordinary forms save once without an id, also when storage events are missed; an SSH workspace sent again after a 502 says its password was not saved; a first task whose start is unknown says so, keeps a way back by its operation across a reload and pages, and starts once when checked; a create answered 500 naming the task keeps that way back next to the form error and handoff warning, also on Models after the guide is finished, and a check whose answer was lost leaves it ready to check again; a conflict naming a deleted task keeps no way back and no unknown hold, and the next create makes the task under a new operation; a late 502 from another tab's check never overwrites a newer way back or brings back a cleared one; a changed retry after a 502 is refused as a conflict, keeps its operation without an unknown hold, and the first content finds the one task; checks from two tabs answered in either order keep the newest state and its reason, also when both go out in the same instant; in one millisecond the answer that tells more stays in both tabs whichever came first, a start still ends it, and on the real clock the later check wins; with both answers handled at the same moment both tabs still end on one state, a start is started once and never brought back as a retry; a check answered without a start state keeps the way back, its state and reason in both tabs and after a reload, starts once when checked again, and never undoes a start)");
} finally {
  await browser.close();
  await server.close();
}
