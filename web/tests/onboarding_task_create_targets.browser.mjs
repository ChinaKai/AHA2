import assert from "node:assert/strict";
import {setTimeout as delay} from "node:timers/promises";
import {bubble, launchBrowser, mock, next, now, reset, startServer, waitStep} from "./onboarding_walk_server.mjs";

// The first task's last step (Create it yourself) lights the create buttons
// and, while they are there and visible, what the page puts up beside them:
// the channel handoff panel (pick a group, an unknown result, open the
// original Task) and a create error. Here the panel is a minimal stand-in
// with the same id; the real one comes from another branch. Each of them
// stays visible and clickable, the bubble keeps off all of them and they
// keep off each other, the keyboard reaches them, and the rest of the form
// stays covered. Without the panel and the error the step is as before.
const server = await startServer();
const browser = await launchBrowser();

const panelHTML = `<section id="task-channel-handoff" class="field-help">
  <p id="handoff-note">Group handoff: the result is not known yet.</p>
  <label>Group <select id="handoff-group"><option>Group A</option><option>Group B</option></select></label>
  <button type="button" id="handoff-open">Open the original task</button>
</section>`;

// Rectangles and hit tests, all in the viewport.
function shape(page) {
  return page.evaluate(() => {
    const rect = selector => {
      const element = document.querySelector(selector);
      if (!element || !element.getClientRects().length) return null;
      const box = element.getBoundingClientRect();
      return {left: box.left, top: box.top, right: box.right, bottom: box.bottom};
    };
    const overlap = (a, b) => Boolean(a && b && a.left < b.right - 1 && b.left < a.right - 1 && a.top < b.bottom - 1 && b.top < a.bottom - 1);
    // What a click at the element's centre reaches: the element itself.
    const reachable = selector => {
      const element = document.querySelector(selector);
      if (!element) return null;
      element.scrollIntoView({block: "nearest"});
      const box = element.getBoundingClientRect();
      const hit = document.elementFromPoint(box.left + box.width / 2, box.top + box.height / 2);
      return Boolean(hit && element.contains(hit));
    };
    const bubbleBox = rect(".ob-spot-bubble");
    const parts = {actions: rect("#task-dialog .dialog-actions"), panel: rect("#task-channel-handoff"), error: rect("#task-dialog [data-form-error]")};
    const ring = rect(".ob-spot-ring");
    return {
      bubble: bubbleBox,
      // The outline around all holes, from the create buttons' edges.
      ringFromActions: ring && parts.actions && ["left", "top", "right", "bottom"].map(side => Math.round(ring[side] - parts.actions[side])),
      bubbleOver: Object.fromEntries(Object.entries(parts).map(([key, box]) => [key, overlap(bubbleBox, box)])),
      panelOverError: overlap(parts.panel, parts.error),
      reach: {
        create: reachable("#task-dialog .dialog-actions .primary"),
        group: parts.panel ? reachable("#handoff-group") : null,
        open: parts.panel ? reachable("#handoff-open") : null,
        error: parts.error ? reachable("#task-dialog [data-form-error]") : null,
        title: reachable('#task-form input[name="title"]'),
      },
    };
  });
}

// The spotlight follows within a frame or two.
async function settled(page, check, label) {
  let last;
  for (let i = 0; i < 30; i++) {
    last = await shape(page);
    if (check(last)) return last;
    await delay(100);
  }
  assert.fail(`${label}: ${JSON.stringify(last)}`);
}

try {
  for (const viewport of [{width: 1280, height: 860}, {width: 390, height: 844}]) {
    const label = `${viewport.width}px`;
    reset();
    Object.assign(mock.pet, {enabled: true, activated: true, model: true, name: "Mochi", introStatus: "done", intro: "Hello", introTurn: "turn_1"});
    mock.projects.push({id: "project_a", name: "Alpha", project_type: "folder", created_at: now(), updated_at: now()});
    mock.workspaces.push({id: "workspace_A", project_id: "project_a", name: "Older", root_path: "/srv/a", transport: "native", locality: "local", health: "ready",
      capabilities: {codex: {status: "ready", version: "codex-cli 1.2.3"}}, created_at: "2026-01-01T00:00:00Z"});
    const ctx = await browser.newContext({locale: "en-US", viewport});
    const page = await ctx.newPage();
    const errors = [];
    page.on("pageerror", error => errors.push(error.message));
    await page.goto(`${server.url}/`);
    await page.locator("dialog.onboarding-dialog[open] #onboarding-tasks").click();
    await page.locator('[data-dialog="task"]').first().click();
    await waitStep(page, "Choose the project and workspace", `${label}: where`);
    await next(page);
    await waitStep(page, "Check the model", `${label}: runtime`);
    await next(page);
    await waitStep(page, "Say what to do", `${label}: content`);
    await page.locator('#task-form input[name="title"]').fill("Handoff");
    await page.locator('#task-form textarea[name="request"]').fill("Read only, please.");
    await next(page);
    await waitStep(page, "Create it yourself", `${label}: create`);

    // No panel, no error: the buttons are the hole, the form is covered.
    const plain = await settled(page, s => s.reach.create && s.reach.title === false && !s.bubbleOver.actions, `${label}: plain step`);

    // The panel comes up beside the buttons: its note, select and button
    // are reachable, by pointer and keyboard; the bubble moves off it.
    await page.evaluate(html => {
      document.querySelector("#task-form .dialog-actions").insertAdjacentHTML("beforebegin", html);
      document.querySelector("#handoff-open").addEventListener("click", () => { window.handoffOpened = true; });
    }, panelHTML);
    await settled(page, s => s.reach.create && s.reach.group && s.reach.open && s.reach.title === false && !s.bubbleOver.actions && !s.bubbleOver.panel,
      `${label}: with the handoff panel`);
    await page.locator("#handoff-open").click({timeout: 3000});
    assert.equal(await page.evaluate(() => window.handoffOpened), true, `${label}: the panel button did not get the click`);
    await page.locator("#handoff-group").focus();
    await delay(150);
    assert.equal(await page.evaluate(() => document.activeElement?.id), "handoff-group", `${label}: focus was taken off the panel`);
    await page.keyboard.press("Tab");
    await delay(150);
    assert.equal(await page.evaluate(() => document.activeElement?.id), "handoff-open", `${label}: Tab did not reach the panel button`);
    await page.locator("#handoff-group").selectOption("Group B");
    assert.equal(await page.locator("#handoff-group").inputValue(), "Group B");

    // A refused create puts its error beside them too: all three stay clear
    // of the bubble and of each other.
    mock.failWrites = {task: 422};
    await page.locator("#task-dialog .dialog-actions .primary").click();
    await page.locator("#task-dialog [data-form-error]").waitFor({timeout: 4000});
    await settled(page, s => s.reach.create && s.reach.open && s.reach.error && s.reach.title === false && !s.panelOverError
      && !s.bubbleOver.actions && !s.bubbleOver.panel && !s.bubbleOver.error, `${label}: with the panel and an error`);
    assert.equal(await page.locator("#task-dialog[open]").count(), 1, `${label}: the refused create closed the form`);

    // Hidden panel, error gone: back to the step as it was.
    await page.evaluate(() => {
      document.querySelector("#task-channel-handoff").hidden = true;
      document.querySelector("#task-dialog [data-form-error]")?.remove();
    });
    // The holes are the buttons' alone again: the outline (which moves with
    // a short transition) settles around them as it was before the panel.
    const same = s => JSON.stringify(s.ringFromActions) === JSON.stringify(plain.ringFromActions);
    await settled(page, s => s.reach.create && s.reach.title === false && !s.bubbleOver.actions && same(s), `${label}: panel hidden, no error`);
    // And the step still saves with the buttons it always had.
    mock.failWrites = {};
    await page.locator("#task-dialog .dialog-actions .primary").click();
    await page.locator("#task-dialog[open]").waitFor({state: "detached", timeout: 4000});
    assert.equal(mock.tasks.length, 1, `${label}: ${mock.tasks.length} tasks`);
    assert.deepEqual(errors, [], label);
    await ctx.close();
  }
  console.log("Onboarding task-create targets passed (1280px and 390px: the channel handoff panel and a create error beside the create buttons are reachable by pointer and keyboard and kept clear of the bubble and of each other, the rest of the form stays covered, and without them the step is as before)");
} finally {
  await browser.close();
  await server.close();
}
