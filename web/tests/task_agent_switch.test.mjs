// Switching the viewed Agent must not leak the previous Agent's values into the
// config dialog, and the Round card must describe the selected Agent.
import test from "node:test";
import assert from "node:assert/strict";
import {resolve} from "node:path";
import {pathToFileURL} from "node:url";

const build = name => pathToFileURL(resolve(import.meta.dirname, "..", "build", `${name}.js`)).href;
const {renderAgentTurnCard} = await import(build("task_agents"));

class FakeElement {
  constructor(tagName, options = {}) {
    this.tagName = tagName.toUpperCase();
    this.id = options.id || "";
    this.dataset = {};
    this.classList = {contains: () => false, add() {}};
    this.parentElement = null;
    this.children = [];
    this.scrollTop = 0; this.scrollLeft = 0; this.scrollHeight = 0; this.scrollWidth = 0;
    this.clientHeight = 0; this.clientWidth = 0;
    this.disabled = false;
    this.open = Boolean(options.open);
    this.name = options.name || "";
    this.type = options.type || "";
    this.selectionStart = null; this.selectionEnd = null;
  }
  append(...kids) { for (const kid of kids) { kid.parentElement = this; this.children.push(kid); } }
  querySelectorAll(selector) {
    if (selector !== "*") return [];
    const out = [];
    const visit = el => { for (const kid of el.children) { out.push(kid); visit(kid); } };
    visit(this);
    return out;
  }
  closest() { return null; }
  hasAttribute() { return false; }
  focus() {}
}

// A real HTMLSelectElement has no defaultValue; model that faithfully.
function makeSelect(name, values, {selected, defaultSelected, multiple = false, disabledFirst = false} = {}) {
  const select = new FakeElement("select", {name});
  select.multiple = multiple;
  select.options = values.map((value, index) => ({
    value, defaultSelected: value === defaultSelected, selected: false, disabled: disabledFirst && index === 0,
  }));
  select.selectedIndex = -1;
  Object.defineProperty(select, "value", {
    get() { return select.options[select.selectedIndex]?.value ?? ""; },
    set(next) {
      select.selectedIndex = select.options.findIndex(option => option.value === next);
      select.options.forEach((option, index) => { option.selected = index === select.selectedIndex; });
    },
  });
  Object.defineProperty(select, "selectedOptions", {get: () => select.options.filter(option => option.selected)});
  select.value = selected ?? defaultSelected ?? values.find((_, index) => !(disabledFirst && index === 0)) ?? "";
  assert.equal("defaultValue" in select, false);
  return select;
}

async function withDom(fn) {
  const previous = {HTMLElement: globalThis.HTMLElement, document: globalThis.document};
  globalThis.HTMLElement = FakeElement;
  globalThis.document = {activeElement: null};
  try {
    const helpers = await import(build("ui_helpers"));
    await fn(helpers);
  } finally {
    for (const [key, value] of Object.entries(previous)) {
      if (value === undefined) delete globalThis[key]; else globalThis[key] = value;
    }
  }
}

const capturePristine = (helpers, select) => {
  const root = new FakeElement("div");
  root.append(select);
  return helpers.captureInteractiveRegion(root).controls[0].pristine;
};

test("single select pristine follows the option the markup selected", async () => {
  await withDom(async helpers => {
    const models = ["opus", "fable", "sonnet"];
    assert.equal(capturePristine(helpers, makeSelect("m", models, {defaultSelected: "fable"})), true, "selected attribute kept");
    assert.equal(capturePristine(helpers, makeSelect("m", models, {defaultSelected: "fable", selected: "opus"})), false, "user picked another option");
    assert.equal(capturePristine(helpers, makeSelect("m", models)), true, "no selected attribute: first option");
    assert.equal(capturePristine(helpers, makeSelect("m", models, {selected: "sonnet"})), false, "no default, user moved off first");
    assert.equal(capturePristine(helpers, makeSelect("m", ["", "a"], {disabledFirst: true})), true, "first enabled option is the default");
    assert.equal(capturePristine(helpers, makeSelect("m", [])), true, "empty select");
    const multi = makeSelect("m", models, {multiple: true, defaultSelected: "opus"});
    multi.options[0].selected = true;
    assert.equal(capturePristine(helpers, multi), true, "multi untouched");
    multi.options[1].selected = true;
    assert.equal(capturePristine(helpers, multi), false, "multi changed");
  });
});

function agentTree(agentModel, {dialogOpen}) {
  const root = new FakeElement("div");
  const dialog = new FakeElement("dialog", {id: "agent-config-dialog", open: dialogOpen});
  const form = new FakeElement("form");
  const select = makeSelect("wire_model", ["opus", "fable"], {defaultSelected: agentModel});
  form.append(select);
  dialog.append(form);
  root.append(dialog);
  return {root, select};
}

test("redraw after switching Agent keeps the target Agent's model in the config dialog", async () => {
  await withDom(async helpers => {
    // main is rendered with opus; the user picks sub-001 (fable) and the page redraws.
    const old = agentTree("opus", {dialogOpen: false});
    const state = helpers.captureInteractiveRegion(old.root);
    const next = agentTree("fable", {dialogOpen: false});
    helpers.restoreInteractiveRegion(next.root, state);
    assert.equal(next.select.value, "fable");

    // Even a select that moved off its default inside a closed dialog is not a draft.
    const edited = agentTree("opus", {dialogOpen: false});
    edited.select.value = "fable";
    const editedState = helpers.captureInteractiveRegion(edited.root);
    assert.equal(editedState.controls.length, 0);
    const target = agentTree("opus", {dialogOpen: false});
    helpers.restoreInteractiveRegion(target.root, editedState);
    assert.equal(target.select.value, "opus");

    // An open dialog keeps the user's edit across a same-scope redraw.
    const open = agentTree("opus", {dialogOpen: true});
    open.select.value = "fable";
    const openState = helpers.captureInteractiveRegion(open.root);
    const again = agentTree("opus", {dialogOpen: true});
    helpers.restoreInteractiveRegion(again.root, openState);
    assert.equal(again.select.value, "fable");

    // A select outside any dialog that the user changed is also kept.
    const filterRoot = new FakeElement("div");
    const filter = makeSelect("sort", ["a", "b"], {defaultSelected: "a", selected: "b"});
    filterRoot.append(filter);
    const filterState = helpers.captureInteractiveRegion(filterRoot);
    const filterNext = new FakeElement("div");
    const filterFresh = makeSelect("sort", ["a", "b"], {defaultSelected: "a"});
    filterNext.append(filterFresh);
    helpers.restoreInteractiveRegion(filterNext, filterState);
    assert.equal(filterFresh.value, "b");
  });
});

const turn = (agent, status, extra = {}) => ({
  id: `turn-${agent}`, agent_id: agent, status, generation: 1, attempt: 1,
  elapsed_ms: 5000, queue_duration_ms: 1000, usage: {}, ...extra,
});
const detailFor = (turns, activity) => ({
  task: {status: "active"},
  latest_round: {sequence: 3, status: "running", elapsed_ms: 60000},
  turns, activity,
  agents: turns.map(item => ({agent_id: item.agent_id})),
});
const mainTool = {phase: "tool", tool_name: "Bash", elapsed_ms: 32000, attempt: 1, round_id: "r", turn_id: "turn-main", agent_id: "main"};
const summary = html => html.match(/<summary>[\s\S]*?<\/summary>/)[0];
const text = html => html.replace(/<[^>]+>/g, " ").replace(/\s+/g, " ");

test("round card summary follows the selected Agent", () => {
  const mainRunning = turn("main", "running", {queue_duration_ms: 1000});
  const subIdle = turn("sub-001", "succeeded", {queue_duration_ms: 7000, elapsed_ms: 9000});

  // main active, sub-001 idle and selected: main's Bash must not show up as sub-001's.
  const idle = renderAgentTurnCard(detailFor([mainRunning, subIdle], mainTool), "live", undefined, "sub-001");
  assert.doesNotMatch(summary(idle), /Bash/);
  assert.match(text(summary(idle)), /sub-001 · 完成/);
  assert.match(summary(idle), /2 Agents · 1 active/);
  assert.match(idle, /agent-turn-row selected" aria-current="true">\s*<strong>sub-001/);
  assert.doesNotMatch(idle, /agent-turn-row selected[^>]*>\s*<strong>main/);
  assert.match(idle, /<small>排队<\/small><strong>00:07<\/strong>|<small>排队<\/small><strong>7s<\/strong>/);

  // Selecting main shows main's live activity.
  const onMain = renderAgentTurnCard(detailFor([mainRunning, subIdle], mainTool), "live", undefined, "main");
  assert.match(summary(onMain), /main/);
  assert.match(summary(onMain), /Bash/);
  assert.match(summary(onMain), /data-round-event="tool"/);

  // Both active: the selected Agent's own activity wins; a foreign one is not borrowed.
  const subRunning = turn("sub-001", "running");
  const both = renderAgentTurnCard(detailFor([mainRunning, subRunning], mainTool), "live", undefined, "sub-001");
  assert.doesNotMatch(summary(both), /Bash/);
  assert.match(summary(both), /sub-001/);
  assert.match(summary(both), /data-round-event="thinking"/);
  const subTool = {...mainTool, agent_id: "sub-001", tool_name: "Read", turn_id: "turn-sub-001"};
  assert.match(summary(renderAgentTurnCard(detailFor([mainRunning, subRunning], subTool), "live", undefined, "sub-001")), /Read/);

  // Both idle.
  const bothIdle = renderAgentTurnCard(detailFor([turn("main", "succeeded"), subIdle], null), "live", undefined, "sub-001");
  assert.match(text(summary(bothIdle)), /sub-001 · 完成/);
  assert.match(bothIdle, /class="agent-turn-card "/);

  // Selected Agent has no Turn this round: say so, or name the active Agent.
  const none = renderAgentTurnCard(detailFor([turn("main", "succeeded"), turn("sub-002", "succeeded")], null), "live", undefined, "sub-001");
  assert.match(text(summary(none)), /sub-001 · 本轮无记录/);
  const noneActive = renderAgentTurnCard(detailFor([mainRunning, subIdle], mainTool), "live", undefined, "sub-009");
  assert.match(summary(noneActive), /main/);
  assert.match(summary(noneActive), /Bash/);
  assert.doesNotMatch(noneActive, /agent-turn-row selected/);
});

test("single-Agent round card is unchanged by the selection", () => {
  const only = detailFor([turn("main", "running")], mainTool);
  const withSelection = renderAgentTurnCard(only, "live", undefined, "main");
  const without = renderAgentTurnCard(only, "live");
  const stable = html => html.replace(/data-live-synced-at="[^"]*"/g, "");
  assert.equal(stable(withSelection), stable(without));
  assert.doesNotMatch(withSelection, /round-summary-agent|selected/);
  assert.match(summary(withSelection), /Bash/);
  const done = renderAgentTurnCard(detailFor([turn("main", "succeeded")], null), "live", undefined, "main");
  assert.doesNotMatch(done, /round-summary-agent/);
});
