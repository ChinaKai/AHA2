import assert from "node:assert/strict";
import {setTimeout as delay} from "node:timers/promises";
import {codexAccount, launchBrowser, mock, now, providerModel, reset, startServer} from "./onboarding_walk_server.mjs";

// What the task-1106 review asked of the pet's first wake (M1–M3, S),
// against the isolated fake server: a wake never switches a pet off or
// overrides one that is already awake, a failed introduction is retried
// only on request and a reload shows this wake's, and a late status read
// never undoes the owner's model. Real source choices on the pet settings
// page reach the wake request as chosen.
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

  console.log("Onboarding walk guards passed (old tab wake keeps the awake pet and saves nothing, reload restores this wake's introduction, failed introduction retried once on request, late status read keeps the owner's model, managed Codex account and SSH-only agy reach the wake request)");
} finally {
  await browser.close();
  await server.close();
}
