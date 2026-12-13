import assert from "node:assert/strict";
import {setTimeout as delay} from "node:timers/promises";
import {assertSpot, bubble, codexAccount, launchBrowser, mock, next, now, providerModel, reset, startServer, waitStep} from "./onboarding_walk_server.mjs";

// What the task-1106 review asked the setup guide to hold to (M1–M7, S),
// against the isolated fake server: a wake never switches a pet off or
// overrides one that is already awake, a failed introduction is retried
// only on request and a reload shows this wake's, late answers never undo
// the owner's choice or send them to the wrong step, an unprobed workspace is
// not "ready", a save is confirmed before the walk moves on, the mask lets
// nothing but the area through (mouse or Enter), and a hidden walk leaves
// the forms alone. Real source choices on the pet settings page reach the
// wake request as chosen.
const server = await startServer();
const {url} = server;
const browser = await launchBrowser();

// Holds matching requests until released, so a test can act while a read
// is still under way (no timing guesses).
function hold(page, match) {
  const held = [];
  let on = true;
  const handler = route => {
    if (on && match(new URL(route.request().url()), route.request().method())) held.push(route);
    else route.continue();
  };
  return {
    start: () => page.route("**/api/v1/onboarding**", handler),
    count: () => held.length,
    async release() {
      on = false;
      for (const route of held.splice(0)) await route.continue();
      await page.unroute("**/api/v1/onboarding**", handler);
    },
  };
}
const guideRead = (target, method) => target.pathname === "/api/v1/onboarding" && method === "GET";
const petStatusRead = (target, method) => target.pathname === "/api/v1/onboarding/pet" && method === "GET";

async function newPage(options = {}) {
  const context = await browser.newContext({locale: "en-US", viewport: {width: 1280, height: 860}, ...options});
  const page = await context.newPage();
  const errors = [];
  page.on("pageerror", error => errors.push(error.message));
  return {context, page, errors};
}

// Pet settings with the guide already closed: only the page's own wake.
async function openPetSettings(page) {
  await page.goto(`${url}/#pet-settings`);
  await page.locator("#pet-settings-host #pet-enabled").waitFor();
  await page.locator('#pet-first-wake:not([hidden])').waitFor();
}

async function wake(page) {
  await page.locator("#pet-enabled").check();
  await page.locator("#pet-first-wake-button").click();
  await page.locator('#pet-first-wake[data-state="done"]').waitFor();
}

// Opening the guide on purpose: Ctrl+K, "open setup".
async function openFromPalette(page) {
  await page.locator(".command-palette-trigger").first().waitFor({state: "attached"});
  await page.keyboard.press("Control+k");
  await page.locator("#command-palette-input").fill("open setup");
  await page.locator("#command-palette-input").press("Enter");
  await page.locator("dialog.onboarding-dialog[open]").waitFor();
}

// Whether a click at the center of selector would reach it or the shade.
function hitAt(page, selector) {
  return page.evaluate(selector => {
    const target = document.querySelector(selector);
    const rect = target.getBoundingClientRect();
    const hit = document.elementFromPoint(rect.left + rect.width / 2, rect.top + rect.height / 2);
    return hit === target || target.contains(hit) ? "target" : hit?.closest(".ob-spot-shade") ? "shade" : hit?.closest(".ob-spot-bubble") ? "bubble" : hit?.outerHTML.slice(0, 60);
  }, selector);
}

try {
  // M1. Two tabs on pet settings. B wakes the pet; A, still showing "Save
  // and wake", wakes too. A saves nothing (no disabled draft that would
  // switch the pet off or cancel its pending wake) and shows B's wake.
  reset({dismissedAt: now()});
  {
    const {context, page: tabA, errors} = await newPage();
    await openPetSettings(tabA);
    const tabB = await context.newPage();
    await openPetSettings(tabB);
    await tabB.locator("#pet-first-name").fill("Bee");
    await wake(tabB);
    assert.equal(mock.pet.name, "Bee");
    await tabA.locator("#pet-first-name").fill("Ay");
    await wake(tabA);
    assert.equal(mock.petPuts.length, 0, "a wake saved a disabled draft");
    assert.equal(mock.cancelledWakes, 0, "a wake cancelled the pending one");
    assert.equal(mock.pet.enabled, true, "the old tab switched the pet off");
    assert.equal(mock.pet.name, "Bee", "the old tab overrode the wake in effect");
    assert.equal(mock.petPosts.length, 2);
    assert.match(await tabA.locator("#pet-first-wake-status").textContent(), /already woken in another tab/);
    assert.equal(await tabA.locator("#pet-first-intro [data-intro-state]").getAttribute("data-intro-state"), "pending", "the other tab's wake is shown, not as old");
    assert.deepEqual(errors, []);
    await context.close();
  }

  // M2. A reload while the introduction is written shows this wake's
  // introduction again; a failed one offers a retry, which sends one request
  // naming that Turn however often it is clicked.
  reset({dismissedAt: now()});
  {
    const {context, page, errors} = await newPage();
    await openPetSettings(page);
    await wake(page);
    await page.reload();
    await page.locator("#pet-settings-host #pet-enabled").waitFor();
    const intro = page.locator("#pet-first-intro .pet-first-intro-bubble");
    await intro.waitFor();
    assert.equal(await intro.getAttribute("data-intro-state"), "pending", "a reload lost this wake's introduction");
    Object.assign(mock.pet, {introStatus: "failed", introError: "backend exited: 1", introTurn: "turn_intro_1"});
    await page.locator('#pet-first-intro [data-intro-state="failed"]').waitFor({timeout: 6000});
    assert.match(await intro.innerText(), /backend exited: 1/);
    mock.wakeDelay = 400;
    const retry = page.locator("#pet-first-intro-retry");
    await retry.click();
    await retry.click({force: true, timeout: 1000}).catch(() => {});
    await page.locator('#pet-first-intro [data-intro-state="pending"]').waitFor();
    mock.wakeDelay = 0;
    assert.equal(mock.introRetries, 1);
    const retries = mock.petPosts.filter(item => item.retry_intro);
    assert.equal(retries.length, 1, "one retry request per failure");
    assert.deepEqual(retries[0], {retry_intro: true, intro_turn_id: "turn_intro_1"});
    Object.assign(mock.pet, {introStatus: "done", intro: "I'm back, and I'm Pip.", introTurn: "turn_intro_2"});
    await page.locator('#pet-first-intro [data-intro-state="done"]').getByText("I'm back, and I'm Pip.").waitFor({timeout: 6000});
    assert.equal(await page.locator("#pet-first-intro-retry").count(), 0, "a done introduction offers no retry");
    assert.equal(mock.petPuts.length, 0);
    assert.deepEqual(errors, []);
    await context.close();
  }

  // M2b (second round). The server has woken the pet but its answer is
  // held back, and the page reloads: the reload finds this wake and shows
  // its introduction. Nothing is sent again and nothing of the draft (the
  // typed name) is kept in the tab.
  reset({dismissedAt: now()});
  {
    const {context, page, errors} = await newPage();
    await openPetSettings(page);
    let fetched;
    const served = new Promise(done => { fetched = done; });
    let drop;
    const dropped = new Promise(done => { drop = done; });
    await page.route("**/api/v1/onboarding/pet", async route => {
      if (route.request().method() !== "POST") return route.continue();
      await route.fetch();
      fetched();
      await dropped;
      await route.abort().catch(() => {});
    });
    await page.locator("#pet-first-name").fill("Draftname");
    await page.locator("#pet-enabled").check();
    await page.locator("#pet-first-wake-button").click();
    await served;
    assert.equal(mock.pet.activated, true, "precondition: the server woke the pet");
    assert.equal(await page.locator('#pet-first-wake[data-state="busy"]').count(), 1, "precondition: the answer has not arrived");
    const marker = await page.evaluate(() => sessionStorage.getItem("aha2.pet.first-wake"));
    assert.deepEqual(Object.keys(JSON.parse(marker)).sort(), ["at", "before"]);
    await page.reload();
    drop();
    await page.locator("#pet-settings-host #pet-enabled").waitFor();
    const intro = page.locator("#pet-first-intro .pet-first-intro-bubble");
    await intro.waitFor({timeout: 6000});
    assert.equal(await intro.getAttribute("data-intro-state"), "pending", "a reload before the answer lost this wake");
    Object.assign(mock.pet, {introStatus: "done", intro: "Hi there, nice to meet you.", introTurn: "turn_intro_1"});
    await page.locator('#pet-first-intro [data-intro-state="done"]').getByText("Hi there, nice to meet you.").waitFor({timeout: 6000});
    assert.equal(await page.locator("#pet-first-wake-button:visible").count(), 0, "the form came back after the reload");
    assert.equal(mock.petPosts.length, 1, "the reload sent the wake again");
    const stored = await page.evaluate(() => JSON.stringify({...sessionStorage}) + JSON.stringify({...localStorage}));
    assert.doesNotMatch(stored, /Draftname/, "the draft was kept in the tab");
    assert.deepEqual(errors, []);
    await context.close();
  }

  // S (third round). Tab A's wake is refused (409); tab B then wakes the
  // pet. A reload of A shows B's wake as another tab's, saying A's choices
  // were not saved, never as A's own; nothing of A's draft is kept.
  reset({dismissedAt: now()});
  {
    const {context, page: tabA, errors} = await newPage();
    await openPetSettings(tabA);
    const tabB = await context.newPage();
    await openPetSettings(tabB);
    mock.wakeFailures = 1;
    await tabA.locator("#pet-first-name").fill("Refused name");
    await tabA.locator("#pet-enabled").check();
    await tabA.locator("#pet-first-wake-button").click();
    await tabA.locator('#pet-first-wake[data-state="failed"]').waitFor();
    assert.equal(mock.pet.activated, false, "precondition: A's wake was refused");
    await tabB.locator("#pet-first-name").fill("Bee");
    await wake(tabB);
    await tabA.reload();
    await tabA.locator("#pet-settings-host #pet-enabled").waitFor();
    await tabA.locator('#pet-first-wake[data-state="done"]').waitFor({timeout: 6000});
    assert.match(await tabA.locator("#pet-first-wake-status").textContent(), /already woken in another tab, so nothing here was saved/, "A took B's wake for its own");
    assert.equal(await tabA.locator("#pet-first-intro [data-intro-state]").getAttribute("data-intro-state"), "pending", "B's wake is shown, not as old");
    assert.equal(mock.petPosts.length, 2);
    assert.equal(mock.pet.name, "Bee");
    const stored = await tabA.evaluate(() => JSON.stringify({...sessionStorage}) + JSON.stringify({...localStorage}));
    assert.doesNotMatch(stored, /Refused name/, "A's draft was kept in the tab");
    assert.deepEqual(errors, []);
    await context.close();
  }

  // M3a. The status read is slow and the owner picks a model meanwhile: the
  // late answer must not put the guide's source back over that choice.
  reset({dismissedAt: now(), extraModels: [{...providerModel, id: "model-two", display_name: "two-chat", wire_model: "two-chat"}]});
  {
    const {context, page, errors} = await newPage();
    await page.goto(url);
    // The shell is up before the hash moves, or the move can be lost.
    await page.locator(".command-palette-trigger").waitFor({state: "attached"});
    await page.evaluate(() => sessionStorage.setItem("aha2.onboarding.pet-source", JSON.stringify({model_source: "provider", model_id: "model-dsh"})));
    const status = hold(page, petStatusRead);
    await status.start();
    await page.evaluate(() => { location.hash = "#pet-settings"; });
    await page.locator("#pet-model-model").waitFor();
    await page.waitForFunction(() => document.querySelector("#pet-model-model option[value='model-two']"));
    await page.locator("#pet-model-model").selectOption("model-two");
    assert.ok(status.count() >= 1, "the status read was not held");
    await status.release();
    await page.locator('#pet-first-wake:not([hidden])').waitFor();
    await delay(200);
    assert.equal(await page.locator("#pet-model-model").inputValue(), "model-two", "a late status read replaced the owner's model");
    assert.deepEqual(errors, []);
    await context.close();
  }

  // M3b. "Return to setup and create the first task" right after the wake,
  // before any guide read has it: the guide opens on step 3 (the wake's own
  // result decides, as it decided the button), and later reads keep it.
  reset();
  {
    const {context, page, errors} = await newPage();
    await page.goto(url);
    const dialog = page.locator("dialog.onboarding-dialog[open]");
    await dialog.locator("#onboarding-pet-go").click();
    await waitStep(page, "look", "M3b pet look");
    const reads = hold(page, guideRead);
    await reads.start();
    await next(page);
    await waitStep(page, "Name", "M3b identity");
    await next(page);
    await waitStep(page, "model", "M3b model");
    await next(page);
    await waitStep(page, "Enable it yourself", "M3b enable");
    await page.locator("#pet-enabled").check();
    await waitStep(page, "wake", "M3b wake");
    await page.locator("#pet-first-wake-button").click();
    await page.locator('#pet-first-wake[data-state="done"]').waitFor();
    const back = page.locator(".onboarding-return-bar").getByRole("button", {name: "Return to setup and create the first task"});
    await back.click();
    await dialog.waitFor();
    assert.equal(await dialog.locator('[aria-current="step"]').getAttribute("data-onboarding-step"), "2", "the return button led to step 2");
    await reads.release();
    await delay(400);
    assert.equal(await dialog.locator('[aria-current="step"]').getAttribute("data-onboarding-step"), "2", "a later read moved the guide back");
    assert.deepEqual(errors, []);
    await context.close();
  }

  // M4. A saved SSH workspace that was never detected is not ready: step 3
  // says so and offers to check it; the walk leads to its Refresh status
  // and moves on once the detection's result is read back.
  reset();
  Object.assign(mock.pet, {enabled: true, activated: true, model: true, name: "Mochi"});
  mock.projects.push({id: "project_r", name: "Remote box", project_type: "git", created_at: now(), updated_at: now()});
  mock.workspaces.push({id: "workspace_r", project_id: "project_r", name: "Build host", root_path: "/home/owner/repo", transport: "ssh", locality: "remote",
    ssh_host: "build.example.test", ssh_user: "owner", ssh_port: 22, health: "unknown", check: "unprobed", created_at: now()});
  {
    const {context, page, errors} = await newPage();
    await page.goto(url);
    const dialog = page.locator("dialog.onboarding-dialog[open]");
    const reason = dialog.locator('#onboarding-workspace-empty[data-workspace-check="unprobed"]');
    await reason.waitFor();
    assert.match(await reason.innerText(), /Build host/);
    assert.match(await reason.innerText(), /hasn't been checked/);
    assert.equal(await dialog.locator("#onboarding-tasks").isDisabled(), true, "an unprobed workspace made the first task possible");
    assert.equal(await dialog.locator("#onboarding-workspace-ready").count(), 0);
    await dialog.getByRole("button", {name: "Check the workspace on the Projects page"}).click();
    await waitStep(page, "Open the project", "M4 enter");
    await page.locator('.project-row[data-project="project_r"]').click();
    await waitStep(page, "Check this workspace", "M4 detect");
    await assertSpot(page, '[data-detect="workspace_r"]', "M4 detect");
    // Edit from the check step (second round): the form takes input and
    // saves, and the walk comes back to the check.
    await page.locator('[data-edit-workspace="workspace_r"]').click();
    await page.locator("#workspace-dialog[open]").waitFor();
    await waitStep(page, "Fix this workspace", "M4 edit");
    for (const field of ["#ws-root-path", "#ws-name", "#workspace-dialog .dialog-actions .primary"]) {
      assert.equal(await hitAt(page, `#workspace-dialog[open] ${field.replace("#workspace-dialog ", "")}`), "target", `M4 edit: ${field} is under the mask`);
    }
    await page.locator("#ws-root-path").fill("/home/owner/fixed-repo");
    assert.equal(await page.locator("#workspace-form").evaluate(form => form.checkValidity()), true, "precondition: the edit form is valid");
    await page.locator("#workspace-dialog .dialog-actions .primary").click();
    await page.locator("#workspace-dialog[open]").waitFor({state: "detached"});
    await waitStep(page, "Check this workspace", "M4 back to the check");
    assert.equal(mock.workspacePuts?.length, 1, "the edit was not saved");
    assert.equal(mock.workspacePuts[0].root_path, "/home/owner/fixed-repo");
    assert.equal(mock.detections || 0, 0, "precondition: not detected yet");
    await page.locator('[data-detect="workspace_r"]').click();
    await page.locator(".ob-spot").waitFor({state: "detached", timeout: 8000});
    assert.equal(mock.detections, 1);
    await page.locator(".onboarding-return-bar").getByText(/Remote box/).waitFor();
    assert.deepEqual(errors, []);
    await context.close();
  }

  // M5. The read after "Create project" is slow: the walk waits on the save
  // (whole page dimmed, "New project" out of reach) instead of offering it
  // again, then goes on to the new project.
  reset();
  Object.assign(mock.pet, {enabled: true, activated: true, model: true, name: "Mochi"});
  {
    const {context, page, errors} = await newPage();
    await page.goto(url);
    await page.locator("dialog.onboarding-dialog[open] #onboarding-projects").click();
    await waitStep(page, "Create a project", "M5 new");
    await page.locator('[data-dialog="project"]').first().click();
    await waitStep(page, "Name the project", "M5 name");
    await page.locator("#project-name").fill("Docs site");
    await next(page);
    await waitStep(page, "type", "M5 type");
    await next(page);
    await waitStep(page, "Create the project", "M5 create");
    const reads = hold(page, guideRead);
    await reads.start();
    await page.locator("#project-dialog .dialog-actions .primary").click();
    await waitStep(page, "Checking what you saved", "M5 confirming");
    await page.locator('.project-row[data-project="project_1"]').waitFor();
    assert.ok(["shade", "bubble"].includes(await hitAt(page, '[data-dialog="project"]')), "New project stayed clickable while the save was confirmed");
    assert.equal(await page.locator(".ob-spot").evaluate(root => root.classList.contains("ob-spot-block")), true);
    await delay(300);
    assert.notEqual(await page.locator("#ob-spot-title").textContent(), "Create a project", "a slow read offered New project again");
    await reads.release();
    await waitStep(page, "Open the project", "M5 next");
    assert.equal(mock.projectPosts.length, 1);
    assert.deepEqual(errors, []);
    await context.close();
  }

  // M5b (second round). The read after "Create project" fails (503): the
  // walk keeps the save's hold and offers to read again, never "New
  // project"; Hide for now still works; the retry only reads, and the walk
  // goes on to the new project. One project created.
  reset();
  Object.assign(mock.pet, {enabled: true, activated: true, model: true, name: "Mochi"});
  {
    const {context, page, errors} = await newPage();
    await page.goto(url);
    await page.locator("dialog.onboarding-dialog[open] #onboarding-projects").click();
    await waitStep(page, "Create a project", "M5b new");
    await page.locator('[data-dialog="project"]').first().click();
    await waitStep(page, "Name the project", "M5b name");
    await page.locator("#project-name").fill("Docs site");
    await next(page);
    await next(page);
    await waitStep(page, "Create the project", "M5b create");
    let failing = true;
    const fail = route => failing && guideRead(new URL(route.request().url()), route.request().method())
      ? route.fulfill({status: 503, contentType: "application/json", body: JSON.stringify({ok: false, error: "unavailable", message: "busy"})})
      : route.continue();
    await page.route("**/api/v1/onboarding**", fail);
    const reads = mock.onboardingReads;
    await page.locator("#project-dialog .dialog-actions .primary").click();
    await waitStep(page, "Couldn't confirm the save", "M5b failed read");
    await page.locator('.project-row[data-project="project_1"]').waitFor();
    assert.equal(await page.locator(".ob-spot").evaluate(root => root.classList.contains("ob-spot-block")), true, "the hold let go after a failed read");
    assert.ok(["shade", "bubble"].includes(await hitAt(page, '[data-dialog="project"]')), "New project was offered again after a failed read");
    await delay(2500);
    assert.equal(await page.locator("#ob-spot-title").textContent(), "Couldn't confirm the save", "a failed read let the walk fall back");
    // A retry that fails again keeps the hold.
    await bubble(page).getByRole("button", {name: "Retry"}).click();
    await waitStep(page, "Couldn't confirm the save", "M5b failed again");
    // Hide for now and back: still holding.
    await bubble(page).getByRole("button", {name: "Hide for now"}).click();
    await page.locator(".ob-spot").waitFor({state: "detached"});
    await page.locator(".onboarding-return-bar").getByRole("button", {name: "Resume guide"}).click();
    await waitStep(page, "Couldn't confirm the save", "M5b resumed");
    failing = false;
    await bubble(page).getByRole("button", {name: "Retry"}).click();
    await waitStep(page, "Open the project", "M5b next");
    assert.ok(mock.onboardingReads > reads, "the retry did not read");
    assert.equal(mock.projectPosts.length, 1, "a project was created twice");
    await page.unroute("**/api/v1/onboarding**", fail);
    assert.deepEqual(errors.filter(message => !/busy|503/.test(message)), []);
    await context.close();
  }

  // M9 (second round). Finished in another tab while an old tab still waits:
  // its "who owns the guide?" wait is slow (3 s here) and its first guide
  // read was answered before the finish but arrives after it. Neither the
  // wait ending nor the stale answer brings the guide or its bar back.
  reset();
  Object.assign(mock.pet, {enabled: true, activated: true, model: true, name: "Mochi"});
  mock.projects.push({id: "project_a", name: "Alpha", project_type: "git", created_at: now(), updated_at: now()});
  mock.workspaces.push({id: "workspace_a", project_id: "project_a", name: "Main", root_path: "/srv/a", transport: "native", locality: "local", health: "ready", capabilities: {codex: {status: "ready"}}, created_at: now()});
  mock.tasks.push({id: "task_a", code: "task-001", project_id: "project_a", workspace_id: "workspace_a", title: "Look around", status: "waiting_user", current_goal: "Look around", created_at: now(), updated_at: now()});
  {
    const {context, page: first, errors} = await newPage();
    await first.goto(url);
    await openFromPalette(first);
    await first.locator("#onboarding-park").click();
    await first.locator(".onboarding-return-bar").waitFor();
    await first.close();
    const old = await context.newPage();
    old.on("pageerror", error => errors.push(error.message));
    await old.addInitScript(() => {
      const later = window.setTimeout;
      window.setTimeout = (fn, ms, ...rest) => later(fn, ms === 400 ? 3000 : ms, ...rest);
    });
    let answered;
    const fetched = new Promise(done => { answered = done; });
    let deliver;
    const delivered = new Promise(done => { deliver = done; });
    let held = false;
    await old.route("**/api/v1/onboarding**", async route => {
      if (held || !guideRead(new URL(route.request().url()), route.request().method())) return route.continue();
      held = true;
      const response = await route.fetch();
      answered();
      await delivered;
      await route.fulfill({response}).catch(() => {});
    });
    await old.goto(`${url}/#models`);
    await fetched;
    // Another tab takes the hidden guide up from its bar and finishes it.
    const finisher = await context.newPage();
    await finisher.goto(url);
    await finisher.locator(".onboarding-return-bar").getByRole("button", {name: "Return to setup"}).click();
    const finishDialog = finisher.locator("dialog.onboarding-dialog[open]");
    await finishDialog.locator('[data-onboarding-step="3"]:not([disabled])').click();
    await finishDialog.locator("#onboarding-finish").click();
    await finishDialog.locator("#onboarding-finish-confirm").click();
    await finisher.waitForFunction(() => !document.querySelector("dialog.onboarding-dialog")?.open);
    assert.ok(mock.dismissedAt, "precondition: the guide was finished");
    // The old tab's wait ends after the finish, then its stale read arrives.
    await delay(3300);
    deliver();
    await delay(1500);
    assert.equal(await old.locator(".onboarding-return-bar, .ob-spot, dialog.onboarding-dialog[open]").count(), 0, "a finished guide came back in the old tab");
    assert.equal(await old.evaluate(() => localStorage.getItem("aha2.onboarding.resume")), null, "the old tab wrote the resume mark again");
    assert.deepEqual(errors, []);
    await context.close();
  }

  // M6 + M7 share a project with two workspaces: A comes first in the form,
  // B is the newer one the walk preselects.
  const twoWorkspaces = () => {
    reset();
    Object.assign(mock.pet, {enabled: true, activated: true, model: true, name: "Mochi"});
    mock.projects.push({id: "project_a", name: "Alpha", project_type: "folder", created_at: now(), updated_at: now()});
    const capabilities = {codex: {status: "ready", version: "codex-cli 1.2.3"}};
    mock.workspaces.push({id: "workspace_A", project_id: "project_a", name: "Older", root_path: "/srv/a", transport: "native", locality: "local", health: "ready", capabilities, created_at: "2026-01-01T00:00:00Z"});
    mock.workspaces.push({id: "workspace_B", project_id: "project_a", name: "Newer", root_path: "/srv/b", transport: "native", locality: "local", health: "ready", capabilities, created_at: "2026-06-01T00:00:00Z"});
  };

  // M6. On "Say what to do" only the title and goal take input: the
  // workspace select between them is under the mask, and Enter in a field
  // does not create the task before the create step.
  twoWorkspaces();
  {
    const {context, page, errors} = await newPage();
    await page.goto(url);
    await page.locator("dialog.onboarding-dialog[open] #onboarding-tasks").click();
    await waitStep(page, "Create a task", "M6 new");
    await page.locator('[data-dialog="task"]').first().click();
    await waitStep(page, "Choose the project and workspace", "M6 where");
    assert.equal(await page.locator("#task-workspace").inputValue(), "workspace_B", "the walk preselects the newest workspace");
    await next(page);
    await waitStep(page, "Check the model", "M6 runtime");
    await next(page);
    await waitStep(page, "Say what to do", "M6 content");
    await delay(150);
    assert.equal(await hitAt(page, '#task-form input[name="title"]'), "target");
    assert.equal(await hitAt(page, '#task-form textarea[name="request"]'), "target");
    assert.equal(await hitAt(page, "#task-workspace"), "shade", "the workspace select between the two fields took clicks");
    assert.equal(await page.locator(".ob-spot-ring-part").count(), 2, "one edge per field");
    await page.locator('#task-form input[name="title"]').fill("Look around");
    await page.locator('#task-form textarea[name="request"]').fill("Read only, please.");
    assert.equal(await page.locator("#task-form").evaluate(form => form.checkValidity()), true, "the form must be valid, so only the guide can stop Enter");
    await page.locator('#task-form input[name="title"]').press("Enter");
    await delay(300);
    assert.equal(mock.taskPosts.length, 0, "Enter created the task before the create step");
    assert.equal(await page.locator("#task-dialog[open]").count(), 1);
    assert.equal(await page.locator("#ob-spot-title").textContent(), "Say what to do");
    await next(page);
    await waitStep(page, "Create it yourself", "M6 create");
    await page.locator("#task-dialog .dialog-actions .primary").click();
    await page.waitForFunction(() => !document.querySelector("#task-dialog[open]"));
    assert.equal(mock.taskPosts.length, 1);
    assert.equal(mock.taskPosts[0].workspace_id, "workspace_B");
    assert.deepEqual(errors, []);
    await context.close();
  }

  // M7. With the task walk hidden, Create Task keeps the form's own default
  // and the owner's pick, and Enter submits as it always does.
  twoWorkspaces();
  {
    const {context, page, errors} = await newPage();
    await page.goto(url);
    await page.locator("dialog.onboarding-dialog[open] #onboarding-tasks").click();
    await waitStep(page, "Create a task", "M7 new");
    await bubble(page).getByRole("button", {name: "Hide for now"}).click();
    await page.locator(".ob-spot").waitFor({state: "detached"});
    await page.locator('[data-dialog="task"]').first().click();
    await page.locator("#task-dialog[open]").waitFor();
    assert.equal(await page.locator("#task-workspace option").first().getAttribute("value"), "workspace_A");
    await delay(300);
    assert.equal(await page.locator("#task-workspace").inputValue(), "workspace_A", "a hidden walk changed the workspace");
    await page.locator('#task-form input[name="title"]').fill("My own task");
    await page.locator('#task-form textarea[name="request"]').fill("Something else.");
    await page.locator("#task-workspace").selectOption("workspace_A");
    await delay(300);
    assert.equal(await page.locator("#task-workspace").inputValue(), "workspace_A");
    await page.locator('#task-form input[name="title"]').press("Enter");
    await page.waitForFunction(() => !document.querySelector("#task-dialog[open]"));
    assert.equal(mock.taskPosts.length, 1, "Enter did not submit with the walk hidden");
    assert.equal(mock.taskPosts[0].workspace_id, "workspace_A");
    assert.deepEqual(errors, []);
    await context.close();
  }

  // S1. The settings page's model picker: a managed Codex account's model
  // reaches the wake as chosen (official, managed, that account, its model).
  reset({dismissedAt: now(), codexAccounts: [codexAccount]});
  {
    const {context, page, errors} = await newPage();
    await openPetSettings(page);
    await page.locator("#pet-model-source").selectOption("official");
    await page.locator("#pet-model-model").selectOption({label: "Work · GPT-5"});
    await page.locator("#pet-first-name").fill("Mochi");
    await wake(page);
    const sent = mock.petPosts.at(-1);
    assert.deepEqual([sent.model_source, sent.account_mode, sent.codex_account_id, sent.wire_model, sent.backend, sent.name],
      ["official", "managed", "acc1", "gpt-5", "codex", "Mochi"]);
    assert.equal(sent.settings.pet_codex_account_id, "acc1");
    assert.deepEqual(errors, []);
    await context.close();
  }

  // S2. The pet runs on an SSH host whose only CLI is agy: the picker offers
  // agy there and the wake asks for it on the host login.
  reset({dismissedAt: now(), petOnSSH: true});
  {
    const {context, page, errors} = await newPage();
    await openPetSettings(page);
    assert.equal(await page.locator("#pet-runtime-workspace").inputValue(), "workspace_pet_ssh");
    await page.locator("#pet-model-source").selectOption("agy_native");
    await page.locator("#pet-model-model").selectOption("default");
    await wake(page);
    const sent = mock.petPosts.at(-1);
    assert.deepEqual([sent.model_source, sent.wire_model, sent.agy_account_id, sent.backend, sent.account_mode],
      ["agy_native", "default", "", "agy", "workspace"]);
    assert.equal(sent.settings.pet_workspace_id, "workspace_pet_ssh");
    assert.deepEqual(errors, []);
    await context.close();
  }

  console.log("Onboarding walk guards passed (old tab wake keeps the awake pet and saves nothing, reload restores this wake's introduction, failed introduction retried once on request, late status read keeps the owner's model, return after wake opens step 3 and stays, unprobed SSH workspace checked through Refresh status, slow read after Create project holds the walk, per-field holes and no Enter submit before the create step, hidden walk leaves the task form alone, managed Codex account and SSH-only agy reach the wake request)");
} finally {
  await browser.close();
  await server.close();
}
