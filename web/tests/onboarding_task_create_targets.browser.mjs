import assert from "node:assert/strict";
import {setTimeout as delay} from "node:timers/promises";
import {launchBrowser, mock, next, now, reset, startServer, waitStep} from "./onboarding_walk_server.mjs";

// The first task's last step (Create it yourself) lights the create buttons
// and, while they are there and visible, what the page puts up with them:
// the channel handoff panel and a create error (which may offer "Open the
// original task"). The panel here copies task-1107's DOM (e1b21b73): one
// hidden #task-channel-handoff in the Task settings section, up the dialog's
// scrolling body, filled and shown after the dialog opened, unfolding its
// channel list once a source is chosen; the error sits between the body and
// the buttons. Nothing scrolls or focuses for the test: what a real pointer
// at an element's centre reaches is checked with elementFromPoint and then
// clicked with the mouse, and Tab / Shift+Tab start from wherever focus is.
// Lit controls are reachable both ways and nothing under the shade is; the
// bubble keeps off them; without the panel and the error the step is as
// before. The real panel is verified with task-1107 on the merged copy.
const server = await startServer();
const browser = await launchBrowser();

const handoffStyle = `.task-handoff { display: grid; gap: 6px; margin-bottom: 13px; }
.task-handoff[hidden], .task-handoff [hidden] { display: none !important; }
.task-handoff-targets { display: grid; gap: 4px; padding: 6px 8px; border: 1px solid #ccc; border-radius: 6px; }
.task-handoff > label { margin-bottom: 0; }
.task-handoff-target { display: flex; align-items: flex-start; gap: 8px; margin: 0; font-weight: 400; }
.task-handoff-target input[type="checkbox"] { flex: 0 0 16px; width: 16px; height: 16px; min-width: 16px; min-height: 0; margin: 2px 0 0; padding: 0; }
.task-handoff .field-help { margin: 0; }`;

// As task-1107's dialog template: the placeholder is there, hidden.
function placeHandoff(page) {
  return page.evaluate(style => {
    document.head.insertAdjacentHTML("beforeend", `<style>${style}</style>`);
    // The form holds the real panel; replace it with this case's copy, so
    // the real module (mounted on the old node) cannot redraw it.
    document.querySelector("#task-channel-handoff").outerHTML = '<div id="task-channel-handoff" class="task-handoff" hidden></div>';
  }, handoffStyle);
}

// As its module once the channels load: filled, shown; choosing a source
// unfolds the channels to pick and a help line.
function showHandoff(page) {
  return page.evaluate(() => {
    const root = document.querySelector("#task-channel-handoff");
    root.innerHTML = `<label>接续渠道<select data-handoff-source><option value="">不接续</option><option value="task_src">task-007 · Source task</option></select></label>
      <div class="task-handoff-targets" data-handoff-targets role="group" aria-label="要转到新任务的渠道" hidden></div>
      <p class="field-help" data-handoff-help hidden>只转移勾选的渠道，来源任务的其他渠道不变。接续渠道需要用“创建任务”立即启动。</p>
      <p class="field-help task-handoff-shared" data-handoff-shared hidden></p>
      <p class="field-help task-handoff-changed" data-handoff-changed role="status" hidden></p>`;
    root.querySelector("select").addEventListener("change", event => {
      const list = root.querySelector("[data-handoff-targets]");
      const source = event.target.value;
      list.innerHTML = source ? ["Group A", "Group B"].map((name, index) => `<label class="task-handoff-target"><input type="checkbox" data-handoff-target value="conv_${index}"><span>${name}</span></label>`).join("") : "";
      list.hidden = !source;
      root.querySelector("[data-handoff-help]").hidden = !source;
    });
    root.hidden = false;
  });
}

// Where things are, and what a pointer at an element's centre reaches, as
// the page stands (no scrolling here).
function shape(page) {
  return page.evaluate(() => {
    const rect = element => {
      if (!element || !element.getClientRects().length) return null;
      const box = element.getBoundingClientRect();
      return {left: box.left, top: box.top, right: box.right, bottom: box.bottom};
    };
    const overlap = (a, b) => Boolean(a && b && a.left < b.right - 1 && b.left < a.right - 1 && a.top < b.bottom - 1 && b.top < a.bottom - 1);
    const hit = selector => {
      const element = document.querySelector(selector);
      const box = rect(element);
      if (!box) return null;
      const x = (box.left + box.right) / 2, y = (box.top + box.bottom) / 2;
      if (x < 0 || y < 0 || x > innerWidth || y > innerHeight) return false;
      const top = document.elementFromPoint(x, y);
      return Boolean(top && (element.contains(top) || top.contains(element) && top.tagName === "LABEL"));
    };
    const bubble = rect(document.querySelector(".ob-spot-bubble"));
    const controls = {source: "[data-handoff-source]", pickA: '[data-handoff-target][value="conv_0"]', pickB: '[data-handoff-target][value="conv_1"]',
      open: "[data-open-original-task]", create: "#task-dialog .dialog-actions .primary", manual: '#task-dialog .dialog-actions [value="manual"]', cancel: "#task-dialog .dialog-actions [data-close]"};
    const ring = rect(document.querySelector(".ob-spot-ring"));
    const actions = rect(document.querySelector("#task-dialog .dialog-actions"));
    return {
      spot: Boolean(document.querySelector(".ob-spot")),
      ringFromActions: ring && actions && ["left", "top", "right", "bottom"].map(side => Math.round(ring[side] - actions[side])),
      hit: Object.fromEntries(Object.entries(controls).map(([key, selector]) => [key, hit(selector)])),
      // The rest of the form stays under the shade.
      covered: ['#task-form input[name="title"]', '#task-form textarea[name="request"]', "#task-isolation", '#task-form [name="knowledge_policy"]'].map(hit).every(value => value !== true),
      bubbleOver: Object.fromEntries(Object.entries(controls).map(([key, selector]) => [key, overlap(bubble, rect(document.querySelector(selector)))])),
      // The part of the panel its scrolling body shows stays clear of the error.
      errorOverPanel: (() => {
        const panel = rect(document.querySelector("#task-channel-handoff")), body = rect(document.querySelector("#task-dialog .dialog-body"));
        const shown = panel && body && {left: Math.max(panel.left, body.left), top: Math.max(panel.top, body.top), right: Math.min(panel.right, body.right), bottom: Math.min(panel.bottom, body.bottom)};
        return Boolean(shown && shown.bottom > shown.top && overlap(rect(document.querySelector("#task-dialog [data-form-error]")), shown));
      })(),
      focus: document.activeElement?.closest("#task-channel-handoff") ? "panel" : "",
    };
  });
}

async function settled(page, check, label) {
  let last;
  for (let i = 0; i < 30; i++) {
    last = await shape(page);
    if (check(last)) return last;
    await delay(100);
  }
  assert.fail(`${label}: ${JSON.stringify(last)}`);
}

// Where focus is: which lit area (or OUT) and which control.
function focused(page) {
  return page.evaluate(() => {
    const a = document.activeElement;
    if (!a || a === document.body) return "body";
    const zone = a.closest("#task-channel-handoff") ? "panel" : a.closest("[data-form-error]") ? "error"
      : a.closest("#task-dialog .dialog-actions") ? "actions" : a.closest(".ob-spot-bubble") ? "bubble" : "OUT";
    const name = a.matches("[data-handoff-source]") ? "source" : a.matches("[data-handoff-target]") ? `pick:${a.value}`
      : a.matches("[data-open-original-task]") ? "open" : a.matches("[data-close]") ? "cancel" : a.dataset.obSpotAction || a.getAttribute("value") || a.textContent.trim().slice(0, 16) || a.tagName;
    return `${zone}:${name}`;
  });
}

// Presses Tab (or Shift+Tab) count times, recording each stop.
async function walk(page, shift, count = 18) {
  const stops = [];
  for (let i = 0; i < count; i++) {
    await page.keyboard.press(shift ? "Shift+Tab" : "Tab");
    stops.push(await focused(page));
  }
  return stops;
}

function wantWalk(stops, must, label) {
  const out = stops.filter(stop => !/^(panel|error|actions|bubble):/.test(stop));
  assert.deepEqual(out, [], `${label}: Tab left the lit areas: ${stops.join(" ")}`);
  for (const stop of must) assert.ok(stops.includes(stop), `${label}: Tab never reached ${stop}: ${stops.join(" ")}`);
}

async function mouseClick(page, selector) {
  const box = await page.locator(selector).boundingBox();
  await page.mouse.click(box.x + box.width / 2, box.y + box.height / 2);
}

const buttons = ["actions:cancel", "actions:manual", "actions:immediate", "bubble:hide"];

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
    // This case's copy of the panel stands alone: the real handoff module
    // (covered by task_channel_handoff.browser.mjs) would check its sources.
    await page.route(/task_channel_handoff\.js/, route => route.abort());
    const errors = [];
    page.on("pageerror", error => errors.push(error.message));
    await page.goto(`${server.url}/`);
    await page.locator("dialog.onboarding-dialog[open] #onboarding-tasks").click();
    await page.locator('[data-dialog="task"]').first().click();
    await page.locator("#task-dialog[open]").waitFor();
    await placeHandoff(page);
    await waitStep(page, "Choose the project and workspace", `${label}: where`);
    await next(page);
    await waitStep(page, "Check the model", `${label}: runtime`);
    await next(page);
    await waitStep(page, "Say what to do", `${label}: content`);
    await page.locator('#task-form input[name="title"]').fill("Handoff");
    await page.locator('#task-form textarea[name="request"]').fill("Read only, please.");
    await next(page);
    await waitStep(page, "Create it yourself", `${label}: create`);

    // The hidden placeholder changes nothing: the buttons are the hole;
    // from the step's own first focus, Tab and Shift+Tab stay on them and
    // the bubble.
    const plain = await settled(page, s => s.hit.create && s.covered && !s.bubbleOver.create, `${label}: plain step`);
    wantWalk(await walk(page, false), buttons, `${label}: plain, Tab`);
    wantWalk(await walk(page, true), buttons, `${label}: plain, Shift+Tab`);

    // The panel comes up up the form: brought into view and lit, the
    // bubble off it, focus left where it was.
    await showHandoff(page);
    await settled(page, s => s.hit.source && s.hit.create && s.covered && !s.bubbleOver.source && !s.bubbleOver.create && s.focus === "",
      `${label}: with the handoff panel`);
    wantWalk(await walk(page, false), [...buttons, "panel:source"], `${label}: panel, Tab`);
    wantWalk(await walk(page, true), [...buttons, "panel:source"], `${label}: panel, Shift+Tab`);
    // Chosen by keyboard: the channels unfold, lit and reachable.
    for (let i = 0; i < 18 && await focused(page) !== "panel:source"; i++) await page.keyboard.press("Tab");
    assert.equal(await focused(page), "panel:source", `${label}: Tab did not stop at the source`);
    await page.keyboard.press("ArrowDown");
    assert.equal(await page.locator("[data-handoff-source]").inputValue(), "task_src", `${label}: the source did not change`);
    await settled(page, s => s.hit.pickA && s.hit.pickB && s.hit.create && s.covered && !s.bubbleOver.pickA && !s.bubbleOver.pickB, `${label}: unfolded`);
    await mouseClick(page, '[data-handoff-target][value="conv_1"]');
    assert.equal(await page.locator('[data-handoff-target][value="conv_1"]').isChecked(), true, `${label}: the pointer did not pick Group B`);
    wantWalk(await walk(page, false), [...buttons, "panel:source", "panel:pick:conv_0", "panel:pick:conv_1"], `${label}: unfolded, Tab`);
    wantWalk(await walk(page, true), [...buttons, "panel:source", "panel:pick:conv_0", "panel:pick:conv_1"], `${label}: unfolded, Shift+Tab`);

    // A refused create puts its error, offering the original task, between
    // the body and the buttons: it is lit and reachable too, the panel still
    // by Tab, and the bubble keeps off all of it.
    mock.failWrites = {task: 422};
    await mouseClick(page, "#task-dialog .dialog-actions .primary");
    await page.locator("#task-dialog [data-form-error]").waitFor({timeout: 4000});
    await page.evaluate(() => {
      const error = document.querySelector("#task-dialog [data-form-error]");
      error.insertAdjacentHTML("beforeend", ' <button type="button" class="link-button" data-open-original-task="task_7">打开原任务</button>');
      error.querySelector("[data-open-original-task]").addEventListener("click", () => { window.openedOriginal = true; });
    });
    await settled(page, s => s.hit.open && s.hit.create && s.covered && !s.bubbleOver.open && !s.bubbleOver.create && !s.errorOverPanel, `${label}: with the error`);
    await mouseClick(page, "[data-open-original-task]");
    assert.equal(await page.evaluate(() => window.openedOriginal), true, `${label}: the pointer did not open the original task`);
    wantWalk(await walk(page, false), [...buttons, "panel:source", "error:open"], `${label}: error, Tab`);
    wantWalk(await walk(page, true), [...buttons, "panel:source", "error:open"], `${label}: error, Shift+Tab`);
    for (let i = 0; i < 18 && await focused(page) !== "panel:source"; i++) await page.keyboard.press("Shift+Tab");
    await settled(page, s => s.hit.source && s.covered, `${label}: the source, reached by Shift+Tab, is lit`);
    assert.equal(await page.locator("#task-dialog[open]").count(), 1, `${label}: the refused create closed the form`);

    // The open-original offer alone (no channel to continue): the same.
    await page.evaluate(() => { document.querySelector("#task-channel-handoff").hidden = true; });
    await settled(page, s => s.hit.open && s.hit.create && s.covered && !s.bubbleOver.open, `${label}: error alone`);
    wantWalk(await walk(page, false), [...buttons, "error:open"], `${label}: error alone, Tab`);
    wantWalk(await walk(page, true), [...buttons, "error:open"], `${label}: error alone, Shift+Tab`);

    // Hidden panel, error gone: the step as it was.
    await page.evaluate(() => document.querySelector("#task-dialog [data-form-error]")?.remove());
    const same = s => JSON.stringify(s.ringFromActions) === JSON.stringify(plain.ringFromActions);
    await settled(page, s => s.hit.create && s.covered && !s.bubbleOver.create && same(s), `${label}: panel hidden, no error`);
    wantWalk(await walk(page, false), buttons, `${label}: as before, Tab`);

    // Hide: the shade goes, the whole form takes Tab and the pointer again.
    await page.locator('.ob-spot-bubble [data-ob-spot-action="hide"]').click();
    await settled(page, s => !s.spot, `${label}: hidden`);
    const free = await walk(page, true, 30);
    assert.ok(free.some(stop => stop.startsWith("OUT:")), `${label}: still held after Hide: ${free.join(" ")}`);
    mock.failWrites = {};
    await mouseClick(page, "#task-dialog .dialog-actions .primary");
    await page.locator("#task-dialog[open]").waitFor({state: "detached", timeout: 4000});
    assert.equal(mock.tasks.length, 1, `${label}: ${mock.tasks.length} tasks`);
    assert.deepEqual(errors, [], label);
    await ctx.close();
  }
  console.log("Onboarding task-create targets passed (1280px and 390px, task-1107's handoff DOM: the panel up the Task settings section, shown and unfolded after the dialog opened, and a create error offering the original task are brought into view, lit and clicked with the pointer at their centres, reached both ways by Tab and Shift+Tab from the step's own focus without leaving the lit areas, kept clear of the bubble, never focused for the owner; the rest of the form stays covered, the step is as before without them, and Hide frees the form)");
} finally {
  await browser.close();
  await server.close();
}
