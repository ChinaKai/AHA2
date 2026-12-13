import assert from "node:assert/strict";
import {mkdtemp, rm} from "node:fs/promises";
import {tmpdir} from "node:os";
import {join} from "node:path";
import {setTimeout as delay} from "node:timers/promises";
import {bubble, chromium, launchBrowser, mock, next, now, reset, startServer, waitStep} from "./onboarding_walk_server.mjs";

// Closing the tab (or the whole browser) in the middle of the setup guide
// (task-1106): a new tab offers the unfinished walk on the bar with "Resume
// guide" and goes straight back to it, checked against the server. It never
// resumes, masks or opens anything by itself, a live tab that still owns the
// walk keeps it, only one tab shows a spotlight, and a finished guide leaves
// nothing behind. Tabs are really closed and new ones opened, not reloaded.
const server = await startServer();
const {url} = server;
const browser = await launchBrowser();

const offerBar = page => page.locator('.onboarding-return-bar[data-onboarding-page$="-offer"]');
const resumeMark = page => page.evaluate(() => localStorage.getItem("aha2.onboarding.resume"));
async function newTab(context, path = "") {
  const page = await context.newPage();
  page.errors = [];
  page.on("pageerror", error => page.errors.push(error.message));
  await page.goto(`${url}/${path}`);
  return page;
}
// Nothing pops up or dims on its own while the offer waits.
async function assertQuiet(page, label) {
  await delay(600);
  assert.equal(await page.locator(".ob-spot").count(), 0, `${label}: a spotlight came back by itself`);
  assert.equal(await page.locator("dialog.onboarding-dialog[open]").count(), 0, `${label}: the guide popped up over the offer`);
}
function wokenPet() {
  Object.assign(mock.pet, {enabled: true, activated: true, model: true, name: "Mochi", introStatus: "done", intro: "Hello", introTurn: "turn_1"});
}

try {
  // 1. Project and workspace, closed half way twice.
  reset();
  wokenPet();
  const context = await browser.newContext({locale: "en-US", viewport: {width: 1280, height: 860}});
  let page = await newTab(context);
  await page.locator("dialog.onboarding-dialog[open] #onboarding-projects").click();
  await waitStep(page, "Create a project", "walk starts");
  await page.locator('[data-dialog="project"]').first().click();
  await waitStep(page, "Name the project", "project name");
  await page.locator("#project-name").fill("Typed but never saved");
  await next(page);
  await waitStep(page, "Choose the project type", "project type");
  // Only the resume marker is kept: no typed text.
  const mark = JSON.parse(await resumeMark(page));
  assert.deepEqual(Object.keys(mark).sort(), ["flow", "seen", "step", "tab"]);
  assert.equal(mark.flow, "project");
  assert.doesNotMatch(JSON.stringify(mark), /Typed but never saved/);
  await page.close();

  page = await newTab(context);
  const offer = offerBar(page);
  await offer.getByText(/stopped at “Project and workspace”/).waitFor();
  await assertQuiet(page, "after closing mid project");
  assert.equal(mock.projectPosts.length, 0, "nothing was submitted for the owner");
  // The page is free to use meanwhile.
  await page.locator('[data-dialog="project"]').first().click();
  await page.locator("#project-dialog[open]").waitFor();
  await page.keyboard.press("Escape");
  await page.locator("#project-dialog[open]").waitFor({state: "detached"});
  // Resume: back where the walk stopped; the dialog closed with the tab, so
  // its steps start over.
  await offer.getByRole("button", {name: "Resume guide"}).click();
  await waitStep(page, "Create a project", "resumed project walk");
  await page.locator('[data-dialog="project"]').first().click();
  await waitStep(page, "Name the project", "project name again");
  await page.locator("#project-name").fill("Docs site");
  await next(page);
  await next(page);
  await waitStep(page, "Create the project", "project create");
  await page.locator("#project-dialog .dialog-actions .primary").click();
  await waitStep(page, "Open the project", "project enter");
  await page.locator('.project-row[data-project="project_1"]').click();
  await waitStep(page, "Add a workspace", "workspace add");
  await page.locator('[data-dialog="workspace"]').first().click();
  await waitStep(page, "Choose where it runs", "workspace where");
  await next(page);
  await waitStep(page, "Enter the folder", "workspace path");
  await page.locator("#ws-root-path").fill("/home/owner/docs");
  assert.deepEqual(page.errors, []);
  await page.close();

  // Closed with the workspace form unsaved: the project is kept, the walk
  // goes on from the missing part and asks again where the workspace runs.
  page = await newTab(context);
  await offerBar(page).getByRole("button", {name: "Resume guide"}).click();
  await waitStep(page, "Open the project", "resumed at the project");
  assert.match(await page.locator(".ob-spot-progress").textContent(), /Step 5 of 9/);
  await page.locator('.project-row[data-project="project_1"]').click();
  await page.locator('[data-dialog="workspace"]').first().click();
  await waitStep(page, "Choose where it runs", "workspace where again");
  await next(page);
  await page.locator("#ws-root-path").fill("/home/owner/docs");
  await next(page);
  await waitStep(page, "Save the workspace", "workspace save");
  await page.locator("#workspace-dialog .dialog-actions .primary").click();
  await page.locator(".ob-spot").waitFor({state: "detached"});
  assert.equal(mock.projectPosts.length, 1, "the project was created once");
  assert.equal(mock.workspacePosts.length, 1, "the workspace was created once");
  await page.locator(".onboarding-return-bar").getByText(/Docs site/).waitFor();
  assert.deepEqual(page.errors, []);
  await page.close();

  // The walk is done: a new tab offers the next step, not the walk again.
  page = await newTab(context);
  const bar = page.locator(".onboarding-return-bar");
  await bar.getByText(/Docs site/).waitFor();
  assert.equal(await bar.getByRole("button", {name: "Resume guide"}).count(), 0);
  await bar.getByRole("button", {name: "Return to setup"}).click();
  const dialog = page.locator("dialog.onboarding-dialog[open]");
  await dialog.locator("#onboarding-workspace-ready").waitFor();
  assert.equal(await dialog.locator('[aria-current="step"]').getAttribute("data-onboarding-step"), "2");
  await context.close();

  // 2. Hidden for now, a live owner, and one spotlight at a time.
  reset();
  wokenPet();
  const shared = await browser.newContext({locale: "en-US", viewport: {width: 1280, height: 860}});
  const owner = await newTab(shared);
  await owner.locator("dialog.onboarding-dialog[open] #onboarding-projects").click();
  await waitStep(owner, "Create a project", "owner walk");
  await bubble(owner).getByRole("button", {name: "Hide for now"}).click();
  await owner.locator(".ob-spot").waitFor({state: "detached"});
  // While the owner tab is open, another tab is an ordinary visit.
  const visitor = await newTab(shared);
  await visitor.locator('[data-dialog="project"]').first().waitFor();
  await delay(800);
  assert.equal(await offerBar(visitor).count(), 0, "a live tab's walk was offered elsewhere");
  assert.equal(await visitor.locator(".ob-spot").count(), 0);
  await visitor.close();
  // Closed while hidden: the next tab offers it and stays quiet until asked.
  await owner.close();
  const first = await newTab(shared);
  await offerBar(first).waitFor();
  await assertQuiet(first, "after closing a hidden walk");
  await offerBar(first).getByRole("button", {name: "Resume guide"}).click();
  await waitStep(first, "Create a project", "resumed hidden walk");
  // Another tab that starts the walk takes it over: the first one lets go.
  const second = await newTab(shared);
  await delay(800);
  assert.equal(await offerBar(second).count(), 0);
  await second.locator("dialog.onboarding-dialog[open] #onboarding-projects").click();
  await waitStep(second, "Create a project", "second tab walk");
  await first.locator(".ob-spot").waitFor({state: "detached", timeout: 5000});
  assert.deepEqual([...first.errors, ...second.errors], []);
  await shared.close();

  // 3. The first task's tour on a phone, a task that went away, and a
  // finish in another tab.
  reset();
  wokenPet();
  mock.projects.push({id: "project_a", name: "Alpha", project_type: "git", created_at: now(), updated_at: now()});
  mock.workspaces.push({id: "workspace_a", project_id: "project_a", name: "Main", root_path: "/srv/a", transport: "native", locality: "local", health: "ready", capabilities: {codex: {status: "ready"}}, created_at: now()});
  const firstTask = {id: "task_a", code: "task-001", project_id: "project_a", workspace_id: "workspace_a", title: "Look around", status: "waiting_user", current_goal: "Look around", created_at: now(), updated_at: now()};
  mock.tasks.push(firstTask);
  const phone = await browser.newContext({locale: "en-US", viewport: {width: 390, height: 800}});
  page = await newTab(phone);
  await page.locator(".command-palette-trigger").first().waitFor({state: "attached"});
  await page.keyboard.press("Control+k");
  await page.locator("#command-palette-input").fill("setup");
  await page.locator("#command-palette-input").press("Enter");
  await page.locator("dialog.onboarding-dialog[open] #onboarding-summary-task").click();
  await waitStep(page, "Conversation", "tour starts");
  await next(page);
  await waitStep(page, "Follow up", "tour composer");
  await next(page);
  await waitStep(page, "Task status", "tour status");
  await page.close();

  page = await newTab(phone);
  await offerBar(page).getByText(/“First task tour”/).waitFor();
  await assertQuiet(page, "after closing mid tour");
  // The bar's buttons fit a phone.
  const fits = await offerBar(page).evaluate(element => [...element.querySelectorAll("button")].every(button => {
    const rect = button.getBoundingClientRect();
    return rect.width > 0 && rect.left >= 0 && rect.right <= innerWidth + 1;
  }));
  assert.equal(fits, true, "offer bar buttons off screen");
  await offerBar(page).getByRole("button", {name: "Resume guide"}).click();
  await page.locator("#message-form").waitFor();
  await waitStep(page, "Task status", "tour resumed at its area");
  assert.equal(await page.locator(".ob-spot-progress").textContent(), "Step 3 of 5");
  assert.equal(mock.taskPosts.length, 0, "no task created again");
  await page.close();

  // The first task is gone: resuming falls back to the guide's step 3.
  mock.tasks.length = 0;
  page = await newTab(phone);
  await offerBar(page).getByRole("button", {name: "Resume guide"}).click();
  const phoneDialog = page.locator("dialog.onboarding-dialog[open]");
  await phoneDialog.waitFor();
  assert.equal(await phoneDialog.locator('[aria-current="step"]').getAttribute("data-onboarding-step"), "2");
  await phoneDialog.locator("#onboarding-tasks").waitFor();
  mock.tasks.push(firstTask);
  await phoneDialog.locator("#onboarding-park").click();
  await page.close();

  // That tab hid the guide itself (no walk): new tabs get its bar back at
  // the same step. Two of them; one finishes the guide, the other loses its
  // bar, and nothing comes back afterwards.
  const stale = await newTab(phone);
  await stale.locator(".onboarding-return-bar").getByRole("button", {name: "Return to setup"}).waitFor();
  assert.equal(await stale.evaluate(() => sessionStorage.getItem("aha2.onboarding.parked")), "open:2", "the hidden step came along");
  await assertQuiet(stale, "after closing a hidden guide");
  const finisher = await newTab(phone);
  await finisher.locator(".onboarding-return-bar").waitFor();
  await finisher.locator(".onboarding-return-bar").getByRole("button", {name: "Return to setup"}).click();
  const finishDialog = finisher.locator("dialog.onboarding-dialog[open]");
  await finishDialog.locator('[data-onboarding-step="3"]:not([disabled])').click();
  await finishDialog.locator("#onboarding-finish").click();
  await finishDialog.locator("#onboarding-finish-confirm").click();
  await finisher.waitForFunction(() => !document.querySelector("dialog.onboarding-dialog")?.open);
  assert.ok(mock.dismissedAt);
  assert.equal(await resumeMark(finisher), null, "a finished guide left its resume marker");
  await stale.locator(".onboarding-return-bar").waitFor({state: "detached", timeout: 5000});
  await stale.reload();
  await delay(800);
  assert.equal(await stale.locator(".onboarding-return-bar, .ob-spot, dialog.onboarding-dialog[open]").count(), 0, "a stale tab revived the finished guide");
  assert.equal(await resumeMark(stale), null);
  const later = await newTab(phone);
  await later.locator('[data-dialog="project"]').first().waitFor();
  await delay(800);
  assert.equal(await later.locator(".onboarding-return-bar, .ob-spot, dialog.onboarding-dialog[open]").count(), 0);
  assert.deepEqual([...stale.errors, ...finisher.errors, ...later.errors], []);
  await phone.close();

  // 4. The whole browser closed and opened again on the same profile.
  reset();
  wokenPet();
  const profile = await mkdtemp(join(tmpdir(), "aha-onboarding-profile-"));
  try {
    const launch = () => chromium.launchPersistentContext(profile, {executablePath: process.env.AHA_BROWSER_EXECUTABLE, args: ["--no-sandbox"], locale: "en-US", viewport: {width: 1280, height: 860}});
    let persistent = await launch();
    page = persistent.pages()[0] || await persistent.newPage();
    await page.goto(url);
    await page.locator("dialog.onboarding-dialog[open] #onboarding-projects").click();
    await page.locator('[data-dialog="project"]').first().click();
    await waitStep(page, "Name the project", "before the browser closes");
    await persistent.close();
    persistent = await launch();
    page = persistent.pages()[0] || await persistent.newPage();
    await page.goto(url);
    await offerBar(page).getByRole("button", {name: "Resume guide"}).click();
    await waitStep(page, "Create a project", "after the browser reopened");
    await persistent.close();
  } finally {
    await rm(profile, {recursive: true, force: true});
  }

  // 5. Storage that throws (a locked-down browser): the walk still works in
  // its tab and survives a reload there; nothing breaks.
  reset();
  wokenPet();
  const locked = await browser.newContext({locale: "en-US", viewport: {width: 1280, height: 860}});
  await locked.addInitScript(() => {
    Object.defineProperty(window, "localStorage", {configurable: true, get() { throw new DOMException("blocked", "SecurityError"); }});
  });
  page = await newTab(locked);
  await page.locator("dialog.onboarding-dialog[open] #onboarding-projects").click();
  await waitStep(page, "Create a project", "walk without localStorage");
  await page.reload();
  await waitStep(page, "Create a project", "reload without localStorage");
  await page.close();
  page = await newTab(locked);
  await delay(800);
  assert.equal(await offerBar(page).count(), 0);
  assert.deepEqual(page.errors, []);
  await locked.close();

  // 6. A copied tab: window.open copies sessionStorage (this tab's id, its
  // walk, its bar). The copy finds the original still live and becomes a new
  // tab of its own: no second mask or bar, the original keeps its walk, and a
  // reload of the original is not mistaken for a copy. A late answer (the
  // original busy) still takes a walk the copy already showed away again.
  reset();
  wokenPet();
  const dup = await browser.newContext({locale: "en-US", viewport: {width: 1280, height: 860}});
  const original = await newTab(dup);
  await original.locator("dialog.onboarding-dialog[open] #onboarding-projects").click();
  await waitStep(original, "Create a project", "copy: original walk");
  const tabOf = target => target.evaluate(() => sessionStorage.getItem("aha2.onboarding.tab"));
  const flowOf = target => target.evaluate(() => sessionStorage.getItem("aha2.onboarding.flow"));
  const originalTab = await tabOf(original);
  const openCopy = async () => {
    const [copy] = await Promise.all([dup.waitForEvent("page"), original.evaluate(() => { window.open(location.href); })]);
    copy.errors = [];
    copy.on("pageerror", error => copy.errors.push(error.message));
    await copy.waitForLoadState();
    return copy;
  };
  const copy = await openCopy();
  await copy.locator('[data-dialog="project"]').first().waitFor();
  await delay(900);
  assert.equal(await copy.locator(".ob-spot").count(), 0, "the copy showed a second spotlight");
  assert.equal(await copy.locator(".onboarding-return-bar").count(), 0, "the copy showed the original's bar");
  assert.notEqual(await tabOf(copy), originalTab, "the copy kept the original's tab id");
  assert.equal(await flowOf(copy), null, "the copy kept the original's walk");
  // Like any new tab next to a live one, the copy may show the guide itself
  // (show_automatically), never the original's walk.
  await waitStep(original, "Create a project", "copy: original keeps its walk");
  assert.equal(await tabOf(original), originalTab);
  // A reload of the original: the copy (another id now) does not answer, so
  // the walk comes back there and only there.
  await original.reload();
  await waitStep(original, "Create a project", "copy: original reloaded");
  assert.equal(await tabOf(original), originalTab);
  assert.equal(await copy.locator(".ob-spot").count(), 0);
  // The original answers late, as a busy tab would: its "this id is mine"
  // goes out 1.5 s after the copy asked.
  await original.evaluate(() => {
    const post = BroadcastChannel.prototype.postMessage;
    BroadcastChannel.prototype.postMessage = function (data) {
      if (data?.type === "tab!") setTimeout(() => post.call(this, data), 1500);
      else post.call(this, data);
    };
  });
  const lateCopy = await openCopy();
  // No answer within the wait: the copy takes itself for a reload at first…
  await lateCopy.locator(".ob-spot").waitFor({timeout: 4000});
  // …and gives the walk back once the original's answer arrives.
  await lateCopy.locator(".ob-spot").waitFor({state: "detached", timeout: 5000});
  assert.equal(await flowOf(lateCopy), null);
  assert.notEqual(await tabOf(lateCopy), originalTab);
  assert.equal(await lateCopy.locator(".onboarding-return-bar").count(), 0);
  await waitStep(original, "Create a project", "copy: original after a late answer");
  assert.equal(mock.projectPosts.length, 0, "a copy submitted something");
  assert.deepEqual([...original.errors, ...copy.errors, ...lateCopy.errors], []);
  await dup.close();

  console.log("Onboarding resume passed (copied tab via window.open gets no second mask or bar and a new id, original keeps its walk and survives a reload, a late answer takes a copy's walk back, closed tab mid project dialog and mid workspace form resumed from the bar with no typed text kept and nothing submitted twice, done walk offers the next step, hidden walk stays quiet, live owner tab keeps its walk, takeover leaves one spotlight, phone tour resumed at its area, missing first task falls back to step 3, finish in another tab clears stale tabs and new tabs, whole browser closed and reopened, storage that throws)");
} finally {
  await browser.close();
  await server.close();
}
