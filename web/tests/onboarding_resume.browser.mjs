import assert from "node:assert/strict";
import {mkdtemp, rm} from "node:fs/promises";
import {tmpdir} from "node:os";
import {join} from "node:path";
import {setTimeout as delay} from "node:timers/promises";
import {bubble, chromium, holdWrite, launchBrowser, mock, next, now, reset, startServer, waitStep} from "./onboarding_walk_server.mjs";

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
// Opening the guide on purpose: Ctrl+K, "open setup".
async function openFromPalette(page) {
  await page.locator(".command-palette-trigger").first().waitFor({state: "attached"});
  await page.keyboard.press("Control+k");
  await page.locator("#command-palette-input").fill("open setup");
  await page.locator("#command-palette-input").press("Enter");
  await page.locator("dialog.onboarding-dialog[open]").waitFor();
}
// An ordinary visit: no guide dialog, spotlight or bar of its own, and the
// page takes clicks (New project opens its dialog; closed without saving).
async function assertOrdinary(page, label) {
  await page.locator(".command-palette-trigger").waitFor();
  await delay(900);
  assert.equal(await page.locator("dialog.onboarding-dialog[open]").count(), 0, `${label}: the guide dialog opened by itself`);
  assert.equal(await page.locator(".ob-spot, .onboarding-return-bar").count(), 0, `${label}: a spotlight or bar showed`);
  if (!new URL(page.url()).hash.startsWith("#/projects")) await page.evaluate(() => { location.hash = "#/projects"; });
  await page.locator('[data-dialog="project"]').first().click();
  await page.locator("#project-dialog[open]").waitFor();
  await page.keyboard.press("Escape");
  await page.locator("#project-dialog[open]").waitFor({state: "detached"});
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
  await assertOrdinary(visitor, "visitor next to a hidden walk");
  assert.equal(await offerBar(visitor).count(), 0, "a live tab's walk was offered elsewhere");
  await visitor.close();
  // Closed while hidden: the next tab offers it and stays quiet until asked.
  await owner.close();
  const first = await newTab(shared);
  await offerBar(first).waitFor();
  await assertQuiet(first, "after closing a hidden walk");
  await offerBar(first).getByRole("button", {name: "Resume guide"}).click();
  await waitStep(first, "Create a project", "resumed hidden walk");
  // Another tab that opens the guide on purpose and starts the walk takes it
  // over: the first one lets go.
  const second = await newTab(shared);
  await assertOrdinary(second, "tab next to a resumed walk");
  assert.equal(await offerBar(second).count(), 0);
  await openFromPalette(second);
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
  // The summary's tour button (Open task next to it never tours).
  await page.locator("dialog.onboarding-dialog[open] #onboarding-summary-tour").click();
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
  // reload of the original is not mistaken for a copy. While no answer has
  // come (the original busy), the copy only offers the walk on its bar:
  // nothing dims, runs or submits there, and the late answer takes even the
  // offer back (task-1106 review M8, second round).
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
  // Nor the guide dialog the server shows a fresh visitor: the original has
  // the guide in hand.
  await assertOrdinary(copy, "copy of a walking tab");
  await waitStep(original, "Create a project", "copy: original keeps its walk");
  assert.equal(await tabOf(original), originalTab);
  // A reload of the original: the copy (another id now) does not answer, so
  // the walk comes back there and only there.
  await original.reload();
  await waitStep(original, "Create a project", "copy: original reloaded");
  assert.equal(await tabOf(original), originalTab);
  assert.equal(await copy.locator(".ob-spot").count(), 0);
  // The original answers late, as a busy tab would: what it says while
  // busy ("this id is mine", "the guide is mine") goes out 3.5 s later.
  await original.evaluate(() => {
    const post = BroadcastChannel.prototype.postMessage;
    window.busyTab = true;
    BroadcastChannel.prototype.postMessage = function (data) {
      if (window.busyTab && (data?.type === "tab!" || data?.type === "owner")) {
        setTimeout(() => {
          window.busyTab = false;
          post.call(this, data);
        }, 3500);
      } else post.call(this, data);
    };
  });
  const lateCopy = await openCopy();
  // No answer within the wait: the copy has not got the walk, it only
  // offers it. No spotlight at any point, no dialog, and the page is usable.
  await offerBar(lateCopy).getByRole("button", {name: "Resume guide"}).waitFor({timeout: 3000});
  const spotSeen = lateCopy.locator(".ob-spot").waitFor({timeout: 2500}).then(() => true, () => false);
  assert.equal(await spotSeen, false, "the copy showed the walk before the original answered");
  assert.equal(await lateCopy.locator("dialog.onboarding-dialog[open]").count(), 0);
  assert.equal(mock.projectPosts.length, 0, "the copy submitted before the original answered");
  // The answer arrives: even the offer goes.
  await offerBar(lateCopy).waitFor({state: "detached", timeout: 5000});
  assert.equal(await flowOf(lateCopy), null);
  assert.notEqual(await tabOf(lateCopy), originalTab);
  assert.equal(await lateCopy.locator(".onboarding-return-bar").count(), 0);
  await assertOrdinary(lateCopy, "copy after a late answer");
  await waitStep(original, "Create a project", "copy: original after a late answer");
  assert.equal(mock.projectPosts.length, 0, "a copy submitted something");
  // The owner chooses Resume guide in such a copy before the busy original
  // answers (task-1106 review M8, third round). The original is already on
  // "Create the project" with the form filled. The copy takes the walk up
  // under an id of its own, as a new tab would. The original has not heard
  // (its storage events held back here): its Create checks that it still
  // holds the walk and lets go instead of submitting, and its Next would
  // not write the walk back either. The late answer for the old id takes
  // nothing from the copy. One project, the copy's.
  await original.locator('[data-dialog="project"]').first().click();
  await waitStep(original, "Name the project", "active copy: original name");
  await original.locator("#project-name").fill("From the original");
  await next(original);
  await next(original);
  await waitStep(original, "Create the project", "active copy: original create");
  await original.evaluate(() => {
    window.busyTab = true;
    Object.defineProperty(StorageEvent.prototype, "key", {configurable: true, get: () => null});
  });
  const activeCopy = await openCopy();
  const askedAt = Date.now();
  await offerBar(activeCopy).getByRole("button", {name: "Resume guide"}).click();
  await waitStep(activeCopy, "Create a project", "active copy: walk taken up");
  const copyTab = await tabOf(activeCopy);
  assert.notEqual(copyTab, originalTab, "the copy took the walk up under the original's id");
  assert.equal(JSON.parse(await resumeMark(activeCopy)).tab, copyTab, "the walk was not handed to the copy");
  assert.ok(Date.now() - askedAt < 3500, "precondition: taken up before the original answered");
  await activeCopy.locator('[data-dialog="project"]').first().click();
  await waitStep(activeCopy, "Name the project", "active copy: name");
  await activeCopy.locator("#project-name").fill("From the copy");
  await next(activeCopy);
  await next(activeCopy);
  await waitStep(activeCopy, "Create the project", "active copy: create");
  // The original still shows its walk (it has not heard of the takeover).
  await waitStep(original, "Create the project", "active copy: original unaware");
  await activeCopy.locator("#project-dialog .dialog-actions .primary").click();
  await activeCopy.locator("#project-dialog[open]").waitFor({state: "detached"});
  await original.locator("#project-dialog .dialog-actions .primary").click();
  await original.locator(".ob-spot").waitFor({state: "detached", timeout: 3000});
  // The form the walk opened there is ended, not left as an ordinary
  // filled-in form: a second click or Enter has nothing to send
  // (task-1106 review M8, fourth round).
  await original.locator("#project-dialog .dialog-actions .primary").click({timeout: 800}).catch(() => {});
  await delay(500);
  assert.deepEqual(mock.projectPosts.map(item => item.name), ["From the copy"], "the original's second Create sent its form");
  assert.equal(await original.locator("#project-dialog[open]").count(), 0, "the original kept the walk's form open");
  await original.keyboard.press("Enter");
  await delay(500);
  assert.deepEqual(mock.projectPosts.map(item => item.name), ["From the copy"], "both tabs created a project");
  if (await original.locator("#project-dialog[open]").count()) await original.keyboard.press("Escape");
  assert.equal(await flowOf(original), null, "the original kept a walk the copy took over");
  assert.equal(JSON.parse(await resumeMark(original)).tab, copyTab, "the original wrote the walk back");
  // The late answer for the old id arrives: the copy keeps its walk.
  await delay(Math.max(0, 3800 - (Date.now() - askedAt)));
  assert.equal(await tabOf(activeCopy), copyTab);
  assert.notEqual(await flowOf(activeCopy), null, "the late answer took the copy's walk away");
  await activeCopy.locator(".ob-spot").waitFor({timeout: 4000});
  assert.deepEqual([...original.errors, ...copy.errors, ...lateCopy.errors, ...activeCopy.errors], []);
  await dup.close();

  // 7. Only one tab opens the guide by itself (task-1106 review): next to a
  // live tab with the guide open or hidden for now, a new tab or a copy is
  // an ordinary visit, also with a slow first read or a late answer. The
  // first tab still opens it, the guide can be opened on purpose anywhere,
  // and once the owning tab is gone a new tab offers to continue.
  reset();
  wokenPet();
  const quiet = await browser.newContext({locale: "en-US", viewport: {width: 1280, height: 860}});
  const opened = async target => {
    const [tab] = await Promise.all([quiet.waitForEvent("page"), target.evaluate(() => { window.open(location.href); })]);
    tab.errors = [];
    tab.on("pageerror", error => tab.errors.push(error.message));
    await tab.waitForLoadState();
    return tab;
  };
  const home = await newTab(quiet);
  // The very first tab: the guide opens by itself.
  await home.locator("dialog.onboarding-dialog[open]").waitFor();
  assert.equal(await resumeMark(home), null, "precondition: a guide only shown leaves no resume mark");
  // Guide shown, nothing touched: a new tab and a copy stay ordinary.
  const plain = await newTab(quiet);
  await assertOrdinary(plain, "new tab next to an open guide");
  await plain.close();
  const shownCopy = await opened(home);
  await assertOrdinary(shownCopy, "copy of a tab with the guide open");
  assert.notEqual(await shownCopy.evaluate(() => sessionStorage.getItem("aha2.onboarding.tab")), await home.evaluate(() => sessionStorage.getItem("aha2.onboarding.tab")));
  await shownCopy.close();
  await home.locator("dialog.onboarding-dialog[open]").waitFor();
  // The walk, hidden for now.
  await home.locator("dialog.onboarding-dialog[open] #onboarding-projects").click();
  await waitStep(home, "Create a project", "quiet: walk");
  await bubble(home).getByRole("button", {name: "Hide for now"}).click();
  await home.locator(".ob-spot").waitFor({state: "detached"});
  await home.locator(".onboarding-return-bar").waitFor();
  const hiddenCopy = await opened(home);
  await assertOrdinary(hiddenCopy, "copy of a hidden walk");
  await hiddenCopy.close();
  // A slow first read: the answer from the live tab comes first, the read
  // after it, and still nothing opens.
  const slow = await quiet.newPage();
  slow.errors = [];
  slow.on("pageerror", error => slow.errors.push(error.message));
  let releaseRead;
  const readHeld = new Promise(done => { releaseRead = done; });
  let readSent;
  const readSeen = new Promise(done => { readSent = done; });
  await slow.route(/\/api\/v1\/onboarding(\?|$)/, async route => { readSent(); await readHeld; await route.continue(); });
  await slow.goto(url);
  await readSeen;
  await delay(900);
  const readDone = slow.waitForResponse(response => /\/api\/v1\/onboarding(\?|$)/.test(response.url()));
  releaseRead();
  await readDone;
  await assertOrdinary(slow, "slow first read next to a hidden walk");
  await slow.close();
  // A busy owner answers late: the new tab first offers the walk on its
  // bar, as for a closed tab, and takes the offer back when the answer comes.
  await home.evaluate(() => {
    const post = BroadcastChannel.prototype.postMessage;
    window.lateOwner = true;
    BroadcastChannel.prototype.postMessage = function (data) {
      if (window.lateOwner && data?.type === "owner") setTimeout(() => post.call(this, data), 1500);
      else post.call(this, data);
    };
  });
  const late = await newTab(quiet);
  await offerBar(late).waitFor({timeout: 4000});
  await offerBar(late).waitFor({state: "detached", timeout: 5000});
  assert.equal(await late.evaluate(() => sessionStorage.getItem("aha2.onboarding.flow")), null, "the late answer left the offer's walk behind");
  await assertOrdinary(late, "new tab after a late owner answer");
  assert.equal(JSON.parse(await resumeMark(home)).tab, await home.evaluate(() => sessionStorage.getItem("aha2.onboarding.tab")), "the late tab took the resume mark");
  await home.evaluate(() => { window.lateOwner = false; });
  // The owner tab still has its walk and resumes it.
  await home.locator(".onboarding-return-bar").getByRole("button", {name: "Resume guide"}).click();
  await waitStep(home, "Create a project", "quiet: owner resumes after the others");
  await bubble(home).getByRole("button", {name: "Hide for now"}).click();
  await home.locator(".ob-spot").waitFor({state: "detached"});
  assert.deepEqual([...home.errors, ...late.errors, ...slow.errors], []);
  await late.close();
  // The owning tab gone: the next one offers to continue, and continues.
  await home.close();
  const after = await newTab(quiet);
  await offerBar(after).waitFor();
  assert.equal(await after.locator("dialog.onboarding-dialog[open]").count(), 0);
  await offerBar(after).getByRole("button", {name: "Resume guide"}).click();
  await waitStep(after, "Create a project", "quiet: continued after the owner closed");
  // Next to it, opened on purpose in an ordinary tab: the guide shows there.
  const purpose = await newTab(quiet);
  await assertOrdinary(purpose, "new tab next to a continued walk");
  await openFromPalette(purpose);
  await purpose.locator("dialog.onboarding-dialog[open] .onboarding-body h3").waitFor();
  assert.equal(mock.projectPosts.length, 0, "a quiet tab submitted something");
  assert.deepEqual([...after.errors, ...purpose.errors], []);
  await quiet.close();

  // 8. The original only shows the guide dialog by itself (no resume mark)
  // and answers late (task-1106 review M10). A new tab and a copy may open
  // their own dialog after the wait, but the late answer takes it down again
  // and the page takes clicks. A dialog opened there on purpose stays. The
  // first tab still opens it by itself, also after a reload.
  reset();
  wokenPet();
  const shown = await browser.newContext({locale: "en-US", viewport: {width: 1280, height: 860}});
  const shownHome = await newTab(shown);
  await shownHome.locator("dialog.onboarding-dialog[open]").waitFor();
  await shownHome.reload();
  await shownHome.locator("dialog.onboarding-dialog[open]").waitFor();
  assert.equal(await resumeMark(shownHome), null, "precondition: no resume mark");
  // What the original says while busy (owner, tab! or both) goes out 1.5 s
  // later; the first late message ends the busy spell.
  const slowAnswers = (types = ["owner"]) => shownHome.evaluate(types => {
    window.busyTypes = types;
    if (window.slowPatched) return;
    window.slowPatched = true;
    const post = BroadcastChannel.prototype.postMessage;
    BroadcastChannel.prototype.postMessage = function (data) {
      if (window.busyTypes.includes(data?.type)) {
        setTimeout(() => {
          window.busyTypes = [];
          post.call(this, data);
        }, 1500);
      } else post.call(this, data);
    };
  }, types);
  await slowAnswers();
  const slowVisitor = await newTab(shown);
  await slowVisitor.locator("dialog.onboarding-dialog[open]").waitFor({timeout: 1400});
  await slowVisitor.locator("dialog.onboarding-dialog[open]").waitFor({state: "detached", timeout: 4000});
  await assertOrdinary(slowVisitor, "new tab after a late answer to an auto-shown guide");
  await slowVisitor.close();
  // A copy, with "the guide is mine" late, then with "this id is mine" late.
  const copyErrors = [];
  for (const late of [["owner"], ["tab!"]]) {
    await slowAnswers(late);
    const [slowCopy] = await Promise.all([shown.waitForEvent("page"), shownHome.evaluate(() => { window.open(location.href); })]);
    slowCopy.on("pageerror", error => copyErrors.push(error.message));
    await slowCopy.waitForLoadState();
    await delay(2500);
    await assertOrdinary(slowCopy, `copy after a late ${late[0]} to an auto-shown guide`);
    await slowCopy.close();
  }
  // Opened on purpose while the answer is late: it stays.
  await slowAnswers();
  const purposeful = await newTab(shown);
  await openFromPalette(purposeful);
  await delay(2500);
  assert.equal(await purposeful.locator("dialog.onboarding-dialog[open]").count(), 1, "a late answer closed a guide opened on purpose");
  await shownHome.locator("dialog.onboarding-dialog[open]").waitFor();
  assert.equal(mock.projectPosts.length, 0);
  await purposeful.close();
  // Used before the late answer (task-1106 review M10, fourth round): a
  // new tab whose auto-opened dialog changed step, and a copy that started
  // the project walk from its auto-opened dialog. Both took the guide up
  // there, under an id of their own: the late "the guide is mine" or "this
  // id is mine" closes or resets neither.
  await shownHome.evaluate(() => localStorage.removeItem("aha2.onboarding.resume"));
  await slowAnswers();
  const stepper = await newTab(shown);
  const stepperDialog = stepper.locator("dialog.onboarding-dialog[open]");
  await stepperDialog.waitFor({timeout: 1400});
  const otherStep = stepperDialog.locator("[data-onboarding-step]:not([disabled]):not([aria-current])").first();
  const picked = await otherStep.getAttribute("data-onboarding-step");
  await otherStep.click();
  await stepperDialog.locator(`[data-onboarding-step="${picked}"][aria-current="step"]`).waitFor({timeout: 1000});
  await delay(2500);
  assert.equal(await stepper.locator("dialog.onboarding-dialog[open]").count(), 1, "a late answer closed a guide the owner had moved on");
  assert.equal(await stepperDialog.locator("[aria-current=step]").getAttribute("data-onboarding-step"), picked, "a late answer reset the step");
  await stepper.close();
  await shownHome.evaluate(() => localStorage.removeItem("aha2.onboarding.resume"));
  const homeTab = await shownHome.evaluate(() => sessionStorage.getItem("aha2.onboarding.tab"));
  for (const late of [["owner", "tab!"], ["tab!", "owner"]]) {
    // Both answers late; the first named comes first, the other 0.4 s later.
    await shownHome.evaluate(late => {
      window.lateOrder = late;
      if (window.orderPatched) return;
      window.orderPatched = true;
      const post = BroadcastChannel.prototype.postMessage;
      BroadcastChannel.prototype.postMessage = function (data) {
        const at = window.lateOrder.indexOf(data?.type);
        if (at >= 0) setTimeout(() => post.call(this, data), 1500 + 400 * at);
        else post.call(this, data);
      };
    }, late);
    const [walker] = await Promise.all([shown.waitForEvent("page"), shownHome.evaluate(() => { window.open(location.href); })]);
    walker.errors = [];
    walker.on("pageerror", error => walker.errors.push(error.message));
    const startedAt = Date.now();
    await walker.locator("dialog.onboarding-dialog[open] #onboarding-projects").click({timeout: 1400});
    await waitStep(walker, "Create a project", `copy walk, late ${late[0]} first`);
    assert.ok(Date.now() - startedAt < 1500, "precondition: the walk started before the late answers");
    const walkerTab = await walker.evaluate(() => sessionStorage.getItem("aha2.onboarding.tab"));
    await delay(Math.max(0, 2600 - (Date.now() - startedAt)));
    const kept = JSON.parse(await walker.evaluate(() => sessionStorage.getItem("aha2.onboarding.flow")) || "null");
    assert.ok(kept && !kept.offer && !kept.paused, `a late ${late.join(" and ")} took the copy's walk away (left ${JSON.stringify(kept)})`);
    assert.notEqual(walkerTab, homeTab, "a copy started the walk under the original's id");
    assert.equal(await walker.evaluate(() => sessionStorage.getItem("aha2.onboarding.tab")), walkerTab);
    await waitStep(walker, "Create a project", `copy walk kept, late ${late[0]} first`);
    assert.deepEqual(walker.errors, []);
    await walker.close();
    await shownHome.evaluate(() => localStorage.removeItem("aha2.onboarding.resume"));
  }
  await shownHome.locator("dialog.onboarding-dialog[open]").waitFor();
  assert.equal(mock.projectPosts.length, 0);
  assert.deepEqual([...shownHome.errors, ...purposeful.errors, ...copyErrors, ...stepper.errors], []);
  await shown.close();

  // 9. Same takeover, the original on an information step: its Next does
  // not write the walk back over the copy's; it lets go, and the copy keeps
  // its walk (task-1106 review M8, third round).
  reset();
  wokenPet();
  const nextCtx = await browser.newContext({locale: "en-US", viewport: {width: 1280, height: 860}});
  const unaware = await newTab(nextCtx);
  await unaware.locator("dialog.onboarding-dialog[open] #onboarding-projects").click();
  await unaware.locator('[data-dialog="project"]').first().click();
  await waitStep(unaware, "Name the project", "next: original name");
  await unaware.evaluate(() => {
    const post = BroadcastChannel.prototype.postMessage;
    BroadcastChannel.prototype.postMessage = function (data) {
      if (data?.type === "tab!" || data?.type === "owner") setTimeout(() => post.call(this, data), 3500);
      else post.call(this, data);
    };
    Object.defineProperty(StorageEvent.prototype, "key", {configurable: true, get: () => null});
  });
  const [taker] = await Promise.all([nextCtx.waitForEvent("page"), unaware.evaluate(() => { window.open(location.href); })]);
  taker.errors = [];
  taker.on("pageerror", error => taker.errors.push(error.message));
  await taker.waitForLoadState();
  await offerBar(taker).getByRole("button", {name: "Resume guide"}).click();
  await waitStep(taker, "Create a project", "next: copy took the walk up");
  const takerTab = await taker.evaluate(() => sessionStorage.getItem("aha2.onboarding.tab"));
  await next(unaware);
  await unaware.locator(".ob-spot").waitFor({state: "detached", timeout: 3000});
  assert.equal(JSON.parse(await resumeMark(unaware)).tab, takerTab, "the original's Next wrote the walk back");
  await delay(800);
  await waitStep(taker, "Create a project", "next: copy keeps its walk");
  assert.deepEqual([...unaware.errors, ...taker.errors], []);
  await nextCtx.close();

  // 10. The forms a walk opened, when another tab takes the guide over
  // (task-1106 review M8, fourth round): the project, workspace and task
  // dialogs, with the takeover's storage event heard (the form ends at
  // once, before any click) and missed (the first Create finds out and ends
  // it, also when the walk was hidden meanwhile with its form still up).
  // Neither a click nor Enter sends anything afterwards, the bar says why,
  // and a form the owner opens afterwards saves as usual.
  const capabilities = {codex: {status: "ready", version: "codex-cli 1.2.3"}};
  const kinds = {
    project: {
      setup: () => {},
      walk: async page => {
        await page.locator("dialog.onboarding-dialog[open] #onboarding-projects").click();
        await page.locator('[data-dialog="project"]').first().click();
        await waitStep(page, "Name the project", "taken project: name");
        await page.locator("#project-name").fill("Old tab");
        await next(page);
        await next(page);
        await waitStep(page, "Create the project", "taken project: create");
      },
      dialog: "#project-dialog", field: "#project-name", sent: () => mock.projectPosts.length,
    },
    workspace: {
      setup: () => {
        mock.projects.push({id: "project_r", name: "Remote box", project_type: "git", created_at: now(), updated_at: now()});
        mock.workspaces.push({id: "workspace_r", project_id: "project_r", name: "Build host", root_path: "/home/owner/repo", transport: "ssh", locality: "remote",
          ssh_host: "build.example.test", ssh_user: "owner", ssh_port: 22, health: "unknown", check: "unprobed", created_at: now()});
      },
      walk: async page => {
        await page.locator("dialog.onboarding-dialog[open]").getByRole("button", {name: "Check the workspace on the Projects page"}).click();
        await page.locator('.project-row[data-project="project_r"]').click();
        await waitStep(page, "Check this workspace", "taken workspace: detect");
        await page.locator('[data-edit-workspace="workspace_r"]').click();
        await waitStep(page, "Fix this workspace", "taken workspace: edit");
        await page.locator("#ws-name").fill("Old tab");
      },
      dialog: "#workspace-dialog", field: "#ws-name", sent: () => (mock.workspacePuts || []).length + mock.workspacePosts.length,
    },
    task: {
      setup: () => {
        mock.projects.push({id: "project_a", name: "Alpha", project_type: "folder", created_at: now(), updated_at: now()});
        mock.workspaces.push({id: "workspace_A", project_id: "project_a", name: "Older", root_path: "/srv/a", transport: "native", locality: "local", health: "ready", capabilities, created_at: "2026-01-01T00:00:00Z"});
      },
      walk: async page => {
        await page.locator("dialog.onboarding-dialog[open] #onboarding-tasks").click();
        await page.locator('[data-dialog="task"]').first().click();
        await waitStep(page, "Choose the project and workspace", "taken task: where");
        await next(page);
        await waitStep(page, "Check the model", "taken task: runtime");
        await next(page);
        await waitStep(page, "Say what to do", "taken task: content");
        await page.locator('#task-form input[name="title"]').fill("Old tab");
        await page.locator('#task-form textarea[name="request"]').fill("Read only, please.");
        await next(page);
        await waitStep(page, "Create it yourself", "taken task: create");
      },
      dialog: "#task-dialog", field: '#task-form input[name="title"]', sent: () => mock.taskPosts.length,
    },
  };
  for (const [kind, spec] of Object.entries(kinds)) {
    for (const mode of kind === "project" ? ["heard", "missed", "hidden"] : ["heard", "missed"]) {
      const heard = mode === "heard";
      const label = `taken ${kind} form, storage event ${heard ? "heard" : "missed"}${mode === "hidden" ? ", walk hidden" : ""}`;
      reset();
      wokenPet();
      spec.setup();
      const ctx = await browser.newContext({locale: "en-US", viewport: {width: 1280, height: 860}});
      const old = await newTab(ctx);
      await spec.walk(old);
      if (mode === "hidden") {
        await bubble(old).getByRole("button", {name: "Hide for now"}).click();
        await old.locator(".ob-spot").waitFor({state: "detached"});
      }
      const primary = old.locator(`${spec.dialog} .dialog-actions .primary`);
      if (!heard) await old.evaluate(() => Object.defineProperty(StorageEvent.prototype, "key", {configurable: true, get: () => null}));
      const taker = await newTab(ctx);
      await openFromPalette(taker);
      await delay(500);
      if (!heard) {
        assert.equal(await old.locator(`${spec.dialog}[open]`).count(), 1, `${label}: precondition, the old tab heard of the takeover`);
        // The first try is Create, or Enter in a field (the workspace form).
        if (kind === "workspace") await old.locator(spec.field).press("Enter");
        else await primary.click();
        await delay(600);
        assert.equal(spec.sent(), 0, `${label}: the first try sent the old tab's form`);
      }
      // (Another) try at Create: the form is gone, nothing to click.
      await primary.click({timeout: 800}).catch(() => {});
      await delay(600);
      assert.equal(spec.sent(), 0, `${label}: Create sent the old tab's form`);
      assert.equal(await old.locator(`${spec.dialog}[open]`).count(), 0, `${label}: the walk's form stayed open`);
      // And Enter: it lands where focus went back to (the button that
      // opened the form), which at most opens a new form of the page's own.
      await old.keyboard.press("Enter");
      await delay(600);
      assert.equal(spec.sent(), 0, `${label}: Enter sent the old tab's form`);
      if (await old.locator(`${spec.dialog}[open]`).count()) {
        await old.keyboard.press("Escape");
        await old.locator(`${spec.dialog}[open]`).waitFor({state: "detached", timeout: 2000});
      }
      assert.equal(await old.locator(".ob-spot").count(), 0, `${label}: the old tab kept a spotlight`);
      assert.match(await old.locator(".onboarding-bar-hint").innerText(), /another tab.*closed without saving/, `${label}: the bar does not say why the form went`);
      if (kind === "project" && heard) {
        // The page is the owner's again: a form opened now saves.
        await old.locator('[data-dialog="project"]').first().click();
        await old.locator("#project-dialog[open]").waitFor();
        await old.locator("#project-name").fill("Opened later");
        await primary.click();
        await old.locator("#project-dialog[open]").waitFor({state: "detached", timeout: 3000});
        assert.deepEqual(mock.projectPosts.map(item => item.name), ["Opened later"], `${label}: a form opened afterwards did not save`);
      }
      assert.deepEqual([...old.errors, ...taker.errors], [], label);
      await ctx.close();
    }
  }

  // 11. Forms the walk did not open (task-1106 review, fifth round): only
  // the opening the walk's own step made is the walk's. With a walk under
  // way but away from its page, the owner opens an ordinary form and types;
  // another tab takes the guide over: the form stays open with what was
  // typed and saves once. So does the walk's own form type opened again
  // after the walk's opening of it closed.
  const freshContext = () => browser.newContext({locale: "en-US", viewport: {width: 1280, height: 860}});
  const takeOver = async ctx => {
    const taker = await newTab(ctx);
    await openFromPalette(taker);
    return taker;
  };
  const barHint = page => page.locator(".onboarding-bar-hint");
  const readyCaps = {codex: {status: "ready", version: "codex-cli 1.2.3"}};
  const projectReady = () => {
    mock.projects.push({id: "project_a", name: "Alpha", project_type: "folder", created_at: now(), updated_at: now()});
    mock.workspaces.push({id: "workspace_A", project_id: "project_a", name: "Older", root_path: "/srv/a", transport: "native", locality: "local", health: "ready", capabilities: readyCaps, created_at: "2026-01-01T00:00:00Z"});
  };
  const startTaskWalk = page => page.locator("dialog.onboarding-dialog[open] #onboarding-tasks").click();
  // Goes to another page the way a link does; the walk's own navigation
  // to its page may still land just after, so check and go again.
  async function goTo(page, hash, selector) {
    for (let attempt = 0; attempt < 5; attempt++) {
      await page.evaluate(hash => { location.hash = hash; }, hash);
      if (await page.locator(selector).first().waitFor({timeout: 1500}).then(() => true, () => false)) {
        await delay(300);
        if (await page.locator(selector).first().isVisible()) return;
      }
    }
    throw new Error(`could not reach ${hash}`);
  }
  const ordinaryForms = {
    "project form during the task walk": {
      setup: projectReady, start: startTaskWalk, step: "Create a task",
      open: async page => {
        await goTo(page, "#projects", '[data-dialog="project"]');
        await page.locator('[data-dialog="project"]').first().click();
        await page.locator("#project-dialog[open]").waitFor();
        await page.locator("#project-name").fill("Ordinary");
      },
      dialog: "#project-dialog", field: "#project-name", sent: () => mock.projectPosts.length,
    },
    "workspace form during the task walk": {
      setup: projectReady, start: startTaskWalk, step: "Create a task",
      open: async page => {
        await goTo(page, "#projects", '.project-row[data-project="project_a"]');
        await page.locator('.project-row[data-project="project_a"]').click();
        await page.locator('[data-dialog="workspace"]').first().click();
        await page.locator("#workspace-dialog[open]").waitFor();
        await page.locator("#ws-root-path").fill("/srv/ordinary");
        await page.locator("#ws-name").fill("Ordinary");
      },
      dialog: "#workspace-dialog", field: "#ws-name", sent: () => mock.workspacePosts.length,
    },
    "task form during the pet walk": {
      setup: () => {
        projectReady();
        Object.assign(mock.pet, {enabled: false, activated: false, name: "", introStatus: "", intro: "", introTurn: ""});
      },
      start: page => page.locator("dialog.onboarding-dialog[open] #onboarding-pet-go").click(), step: "look",
      open: async page => {
        await goTo(page, "#tasks", '[data-dialog="task"]');
        await page.locator('[data-dialog="task"]').first().click();
        await page.locator("#task-dialog[open]").waitFor();
        await page.locator('#task-form input[name="title"]').fill("Ordinary");
        await page.locator('#task-form textarea[name="request"]').fill("Read only, please.");
      },
      dialog: "#task-dialog", field: '#task-form input[name="title"]', sent: () => mock.taskPosts.length,
    },
    "project form opened again after the walk's opening closed": {
      setup: () => {}, start: page => page.locator("dialog.onboarding-dialog[open] #onboarding-projects").click(), step: "Create a project",
      open: async page => {
        await page.locator('[data-dialog="project"]').first().click();
        await waitStep(page, "Name the project", "reopened: walk's form");
        await page.keyboard.press("Escape");
        await page.locator("#project-dialog[open]").waitFor({state: "detached"});
        await bubble(page).getByRole("button", {name: "Hide for now"}).click();
        await page.locator(".ob-spot").waitFor({state: "detached"});
        await page.locator('[data-dialog="project"]').first().click();
        await page.locator("#project-dialog[open]").waitFor();
        await page.locator("#project-name").fill("Ordinary");
      },
      dialog: "#project-dialog", field: "#project-name", sent: () => mock.projectPosts.length,
    },
  };
  for (const [label, spec] of Object.entries(ordinaryForms)) {
    reset();
    wokenPet();
    spec.setup();
    const ctx = await freshContext();
    const old = await newTab(ctx);
    await spec.start(old);
    await waitStep(old, spec.step, `${label}: walk under way`);
    await spec.open(old);
    const taker = await takeOver(ctx);
    await delay(800);
    assert.equal(await old.locator(`${spec.dialog}[open]`).count(), 1, `${label}: the takeover closed a form the walk did not open`);
    assert.equal(await old.locator(spec.field).inputValue(), "Ordinary", `${label}: what was typed went`);
    assert.doesNotMatch(await barHint(old).innerText().catch(() => ""), /closed without saving/, `${label}: the bar says a form was closed`);
    await old.locator(`${spec.dialog} .dialog-actions .primary`).click();
    await old.locator(`${spec.dialog}[open]`).waitFor({state: "detached", timeout: 3000});
    assert.equal(spec.sent(), 1, `${label}: the ordinary form did not save once`);
    assert.deepEqual([...old.errors, ...taker.errors], [], label);
    await ctx.close();
  }

  // 12. A save the walk's form had already sent when another tab took the
  // guide over (task-1106 review, fifth round). The old tab neither closes
  // the busy form nor says nothing was saved: it says the save is waiting
  // for the server, then what came of it. The tab that took over holds its
  // walk ("Another tab is saving") and goes on from what was really saved
  // once the outcome is known; with the result unknown (the old tab closed)
  // it only offers to read again. Where the walk would offer New project
  // again, the owner creates it again: so the counts below are what two
  // tabs together sent and created.
  async function walkToCreate(page, name, label) {
    await page.locator("dialog.onboarding-dialog[open] #onboarding-projects").click();
    await page.locator('[data-dialog="project"]').first().click();
    await waitStep(page, "Name the project", `${label}: name`);
    await page.locator("#project-name").fill(name);
    await next(page);
    await next(page);
    await waitStep(page, "Create the project", `${label}: create`);
  }
  async function createProjectAgain(page, name, label) {
    await page.locator('[data-dialog="project"]').first().click();
    await waitStep(page, "Name the project", `${label}: again, name`);
    await page.locator("#project-name").fill(name);
    await next(page);
    await next(page);
    await waitStep(page, "Create the project", `${label}: again, create`);
    await page.locator("#project-dialog .dialog-actions .primary").click();
    await page.locator("#project-dialog[open]").waitFor({state: "detached", timeout: 3000});
  }
  const spotTitle = async page => (await page.locator("#ob-spot-title").textContent({timeout: 5000})).trim();
  async function takerWalkTitle(taker, start) {
    await taker.locator(`dialog.onboarding-dialog[open] ${start}`).click();
    await taker.locator(".ob-spot").waitFor();
    await delay(700);
    return spotTitle(taker);
  }
  const flights = [
    {label: "in flight", phase: "before"},
    {label: "201 on its way", phase: "after"},
    // Refused for sure (the server answered and made nothing): a 4xx. A
    // 5xx or a proxy error leaves it unknown (onboarding_retry.browser.mjs).
    {label: "refused", phase: "before", fail: 422},
    {label: "old tab closed", phase: "before", close: true},
  ];
  for (const flight of flights) {
    const label = `project save ${flight.label}`;
    reset();
    wokenPet();
    if (flight.fail) mock.failWrites = {project: flight.fail};
    const ctx = await freshContext();
    const old = await newTab(ctx);
    await walkToCreate(old, "Same name", label);
    const gate = holdWrite("project", flight.phase);
    await old.locator("#project-dialog .dialog-actions .primary").click();
    await gate.reached;
    const taker = await takeOver(ctx);
    const first = await takerWalkTitle(taker, "#onboarding-projects");
    const seen = {first, oldForm: await old.locator("#project-dialog[open]").count(), oldNote: await old.locator("#project-dialog[open] [data-onboarding-taken]").innerText().catch(() => "")};
    if (first === "Create a project") await createProjectAgain(taker, "Same name", label);
    if (flight.close) {
      await old.close();
      await taker.locator("#ob-spot-title", {hasText: "Another tab's save has no known result"}).waitFor({timeout: 6000}).catch(() => {});
      seen.unknown = await spotTitle(taker);
    }
    gate.release();
    await delay(1500);
    if (flight.close) await bubble(taker).getByRole("button", {name: "Read again"}).click({timeout: 2000}).catch(() => {});
    const expectPosts = flight.fail ? 1 : 1;
    assert.equal(mock.projectPosts.length, expectPosts, `${label}: the two tabs sent ${mock.projectPosts.length} creates (${JSON.stringify(seen)})`);
    assert.equal(mock.projects.length, flight.fail ? 0 : 1, `${label}: ${mock.projects.length} projects created`);
    assert.equal(seen.first, "Another tab is saving", `${label}: the walk that took over did not wait for the save`);
    if (!flight.close) {
      assert.equal(seen.oldForm, 1, `${label}: the old tab closed its busy form`);
      assert.match(seen.oldNote, /waiting for the server's answer/, `${label}: the old tab's busy form did not say its save is waiting`);
      const outcome = flight.fail ? /failed and nothing was created/ : /went through/;
      await barHint(old).filter({hasText: outcome}).waitFor({timeout: 3000});
      await old.locator("#project-dialog[open]").waitFor({state: "detached", timeout: 3000});
    } else {
      assert.equal(seen.unknown, "Another tab's save has no known result", `${label}: the closed tab's save was not reported unknown`);
    }
    if (flight.fail) {
      // Refused for sure: the walk offers New project again, and creating
      // it from here works.
      await waitStep(taker, "Create a project", `${label}: taker after the refusal`);
      await createProjectAgain(taker, "Same name", label);
      assert.equal(mock.projectPosts.length, 2);
      assert.deepEqual(mock.projects.map(item => item.name), ["Same name"]);
    }
    await waitStep(taker, "Open the project", `${label}: taker goes on from what was saved`);
    // The old tab's late answer did not take the guide back.
    assert.equal(JSON.parse(await resumeMark(taker)).tab, await taker.evaluate(() => sessionStorage.getItem("aha2.onboarding.tab")), `${label}: the old tab took the guide back`);
    assert.deepEqual([...(flight.close ? [] : old.errors), ...taker.errors], [], label);
    await ctx.close();
  }
  // The same with the task walk's Create (another kind of form).
  {
    const label = "task save in flight";
    reset();
    wokenPet();
    projectReady();
    const ctx = await freshContext();
    const old = await newTab(ctx);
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
    await startTaskWalk(old);
    await toCreate(old, "old");
    const gate = holdWrite("task", "before");
    await old.locator("#task-dialog .dialog-actions .primary").click();
    await gate.reached;
    const taker = await takeOver(ctx);
    const first = await takerWalkTitle(taker, "#onboarding-tasks");
    if (first === "Create a task") {
      await toCreate(taker, "again");
      await taker.locator("#task-dialog .dialog-actions .primary").click();
      await taker.waitForFunction(() => !document.querySelector("#task-dialog[open]"));
    }
    gate.release();
    await delay(1500);
    assert.equal(mock.taskPosts.length, 1, `${label}: the two tabs sent ${mock.taskPosts.length} creates`);
    assert.equal(mock.tasks.length, 1);
    assert.equal(first, "Another tab is saving", `${label}: the walk that took over did not wait for the save`);
    await barHint(old).filter({hasText: /went through/}).waitFor({timeout: 3000});
    await taker.locator("#ob-spot-title", {hasText: "Another tab"}).waitFor({state: "detached", timeout: 3000});
    assert.equal(JSON.parse(await resumeMark(taker)).tab, await taker.evaluate(() => sessionStorage.getItem("aha2.onboarding.tab")), `${label}: the old tab's late result took the guide back (its tour)`);
    assert.equal(await old.locator(".ob-spot").count(), 0, `${label}: the old tab started the first task's tour`);
    assert.deepEqual([...old.errors, ...taker.errors], [], label);
    await ctx.close();
  }

  // 13. The step the owner moved to is the one a closed tab resumes at
  // (task-1106 review, fifth round): the auto-opened dialog moved from step
  // 3 to step 2, the tab closed, a new tab's Return to setup opens step 2.
  // A tab that lost the guide to another does not write its step over that
  // tab's. With the server changed so the saved step no longer applies, the
  // guide falls back to one that does.
  {
    reset();
    wokenPet();
    projectReady();
    const ctx = await freshContext();
    const first = await newTab(ctx);
    const dialog = first.locator("dialog.onboarding-dialog[open]");
    await dialog.locator('[data-onboarding-step="2"][aria-current="step"]').waitFor();
    await dialog.locator('[data-onboarding-step="1"]').click();
    await dialog.locator('[data-onboarding-step="1"][aria-current="step"]').waitFor();
    await first.close();
    const second = await newTab(ctx);
    await second.locator(".onboarding-return-bar [data-onboarding-return]").click();
    const reopened = second.locator("dialog.onboarding-dialog[open]");
    await reopened.waitFor();
    await delay(600);
    assert.equal(await reopened.locator('[aria-current="step"]').getAttribute("data-onboarding-step"), "1", "the guide came back to the step before the owner moved");
    // Another tab takes the guide; this one, now stale, changes step: the
    // other tab keeps the guide.
    const other = await takeOver(ctx);
    const otherTab = await other.evaluate(() => sessionStorage.getItem("aha2.onboarding.tab"));
    await reopened.locator('[data-onboarding-step="0"]').click();
    await delay(300);
    assert.equal(JSON.parse(await resumeMark(second)).tab, otherTab, "a stale tab wrote its step over the guide's new tab");
    assert.deepEqual([...first.errors, ...second.errors, ...other.errors], []);
    await other.close();
    await second.close();
    await ctx.close();
  }
  {
    // The saved step 4 no longer applies (the first task went away).
    reset();
    wokenPet();
    projectReady();
    mock.tasks.push({id: "task_1", code: "task-001", project_id: "project_a", workspace_id: "workspace_A", title: "First", status: "waiting_user", collaboration_mode: "single", max_agents: 1,
      original_request: "Look", current_goal: "Look", runtime_config_snapshot_id: "runtime-1", total_tokens: 0, created_at: now(), updated_at: now()});
    const ctx = await freshContext();
    const third = await newTab(ctx);
    await openFromPalette(third);
    const thirdDialog = third.locator("dialog.onboarding-dialog[open]");
    await thirdDialog.locator('[data-onboarding-step="3"]').click();
    await thirdDialog.locator('[data-onboarding-step="3"][aria-current="step"]').waitFor();
    await third.close();
    mock.tasks = [];
    const fourth = await newTab(ctx);
    await fourth.locator(".onboarding-return-bar [data-onboarding-return]").click();
    const fallback = fourth.locator("dialog.onboarding-dialog[open]");
    await fallback.waitFor();
    await delay(600);
    assert.notEqual(await fallback.locator('[aria-current="step"]').getAttribute("data-onboarding-step"), "3", "a step the server no longer allows came back");
    assert.deepEqual([...fourth.errors], []);
    await ctx.close();
  }

  console.log("Onboarding resume passed (only a form the walk's step opened ends on a takeover, ordinary forms keep their input and save, a save already sent is waited for by the tab that took over and reported as it really ended, also refused or with its tab closed, with one create in all, the step moved to is the one resumed, the forms a walk opened end when another tab takes the guide over, heard or not, for projects, workspaces and tasks, with nothing sent twice and later forms usable, a dialog used before a late answer keeps its step and a copy's walk keeps its own id, a copy that takes the walk up before a late answer gets its own id and the only create, a late answer takes down an auto-opened second dialog but not one opened on purpose, only one tab opens the guide by itself: new tabs and copies next to an open or hidden guide stay ordinary and usable, also with a slow first read or a late answer, the first tab still opens it, opening on purpose works anywhere, copied tab via window.open gets no second mask or bar and a new id, original keeps its walk and survives a reload, a late answer takes a copy's walk back, closed tab mid project dialog and mid workspace form resumed from the bar with no typed text kept and nothing submitted twice, done walk offers the next step, hidden walk stays quiet, live owner tab keeps its walk, takeover leaves one spotlight, phone tour resumed at its area, missing first task falls back to step 3, finish in another tab clears stale tabs and new tabs, whole browser closed and reopened, storage that throws)");
} finally {
  await browser.close();
  await server.close();
}
