import test from "node:test";
import assert from "node:assert/strict";
import {readFile} from "node:fs/promises";
import {resolve} from "node:path";
import {pathToFileURL} from "node:url";

const root = resolve(import.meta.dirname, "..");
const {modelSlotTagHtml, renderTaskModelSlot} = await import(pathToFileURL(resolve(root, "build", "task_agents.js")).href);

const agent = slot => ({agent_id: "main", status: "idle", backend: "codex", model_name: "M", model_slot: slot});
const detail = (slot, task = {}) => ({task: {id: "task_pet", status: "active", ...task}, agents: [agent(slot), {agent_id: "worker", status: "idle"}]});
const now = Date.parse("2026-12-17T07:00:00Z");
const coolingUntil = "2026-12-17T07:05:00Z";
const returnButton = /<button type="button" class="model-slot-return" data-model-return-primary[^>]*>切回主模型<\/button>/;

test("the main Agent of a pet or channel Task shows its chain slot", () => {
  assert.equal(modelSlotTagHtml({agent_id: "main"}), "");
  assert.match(modelSlotTagHtml(agent({slot: 0, can_return_to_primary: false})), />主模型</);
  assert.doesNotMatch(modelSlotTagHtml(agent({slot: 0, can_return_to_primary: false})), /off-primary/);
  assert.match(modelSlotTagHtml(agent({slot: 2, can_return_to_primary: false})), /off-primary[^>]*>备用 2</);
  assert.match(modelSlotTagHtml(agent({slot: -1, can_return_to_primary: false})), />手选模型</);
  const cooling = modelSlotTagHtml(agent({slot: 1, primary_name: "GPT <A>", primary_cooling_until: coolingUntil, can_return_to_primary: false}), now);
  assert.match(cooling, /title="主模型：GPT &lt;A&gt;，主模型冷却至 \d{4}-\d\d-\d\d \d\d:\d\d"/);
});

test("the task header region shows the slot, the cooldown end and the return button", () => {
  assert.equal(renderTaskModelSlot({task: {status: "active"}, agents: [{agent_id: "main", status: "idle"}]}, now), "");
  assert.equal(renderTaskModelSlot({task: {status: "active"}, agents: [{agent_id: "worker", status: "idle", model_slot: {slot: 1, can_return_to_primary: true}}]}, now), "");
  const onPrimary = renderTaskModelSlot(detail({slot: 0, primary_name: "P", can_return_to_primary: false}), now);
  assert.match(onPrimary, />主模型</);
  assert.doesNotMatch(onPrimary, /data-model-return-primary|model-slot-hint/);
  const cooling = renderTaskModelSlot(detail({slot: 1, primary_name: "P", primary_cooling_until: coolingUntil, can_return_to_primary: false}), now);
  assert.match(cooling, /off-primary[^>]*>备用 1</);
  assert.match(cooling, new RegExp(`<small class="model-slot-hint" data-cooling-until="${Date.parse(coolingUntil)}">主模型冷却至 \\d{4}-\\d\\d-\\d\\d \\d\\d:\\d\\d</small>`));
  assert.doesNotMatch(cooling, /data-model-return-primary/);
  assert.match(renderTaskModelSlot(detail({slot: 2, primary_name: "P", can_return_to_primary: true}), now), returnButton);
  assert.match(renderTaskModelSlot(detail({slot: -1, primary_name: "P", can_return_to_primary: true}), now), returnButton);
});

const pad = n => String(n).padStart(2, "0");
const localLabel = iso => {
  const d = new Date(iso);
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
};

test("the cooldown end always shows the local YYYY-MM-DD HH:MM in the title and the hint", () => {
  const base = Date.parse("2026-12-18T07:00:00Z");
  // same day, next day, multi-day, across the new year
  for (const iso of ["2026-12-18T07:30:00Z", "2026-12-19T07:00:00Z", "2026-12-22T06:03:00Z", "2027-01-03T02:09:00Z"]) {
    const slot = {slot: 1, primary_name: "P", primary_cooling_until: iso, can_return_to_primary: false};
    const want = `主模型冷却至 ${localLabel(iso)}`;
    assert.match(want, /冷却至 \d{4}-\d\d-\d\d \d\d:\d\d$/);
    assert.ok(modelSlotTagHtml(agent(slot), base).includes(`，${want}"`), iso);
    assert.ok(renderTaskModelSlot(detail(slot), base).includes(`${want}</small>`), iso);
  }
});

test("an invalid or already passed cooldown end shows no cooldown text", () => {
  for (const raw of ["not-a-date", "2026-12-18T06:59:00Z", "2026-12-18T07:00:00Z"]) {
    const slot = {slot: 1, primary_name: "P", primary_cooling_until: raw, can_return_to_primary: false};
    const at = Date.parse("2026-12-18T07:00:00Z");
    assert.doesNotMatch(modelSlotTagHtml(agent(slot), at), /冷却至/, raw);
    assert.doesNotMatch(renderTaskModelSlot(detail(slot), at), /冷却至/, raw);
  }
});

test("a cooldown that ends on the local clock shows the return button without a server refresh", () => {
  const slot = {slot: 1, primary_name: "P", primary_cooling_until: coolingUntil, can_return_to_primary: false};
  const later = Date.parse(coolingUntil) + 1000;
  const html = renderTaskModelSlot(detail(slot), later);
  assert.match(html, returnButton);
  assert.doesNotMatch(html, /model-slot-hint/);
});

test("completed and read-only Tasks show the slot without a clickable return button", () => {
  const usable = {slot: 1, primary_name: "P", can_return_to_primary: true};
  for (const task of [{status: "completed"}, {read_only: true}, {channel_retired: true}, {read_only_reason: "channel_retired"}]) {
    const html = renderTaskModelSlot(detail(usable, task), now);
    assert.match(html, /model-slot-tag/, JSON.stringify(task));
    assert.doesNotMatch(html, /data-model-return-primary|<button/, JSON.stringify(task));
  }
  const expired = {slot: 1, primary_name: "P", primary_cooling_until: coolingUntil, can_return_to_primary: false};
  assert.doesNotMatch(renderTaskModelSlot(detail(expired, {status: "completed"}), Date.parse(coolingUntil) + 1000), /data-model-return-primary/);
});

// The Task page renders through main.ts: the header carries #task-model-slot,
// updateTaskLiveRegions redraws it, and the return button is bound there. The
// production entry bundle must still contain all of it after tree-shaking.
test("the shipped app bundle renders and live-updates the header model slot", async () => {
  const main = await readFile(resolve(root, "build", "app.js"), "utf8");
  assert.match(main, /<span id="task-model-slot" class="task-model-slot">\$\{renderTaskModelSlot\(detail\)\}<\/span>/);
  assert.match(main, /function updateTaskLiveRegions\(\)[\s\S]*?syncTaskModelSlot\(detail\);[\s\S]*?\n\}/);
  assert.match(main, /function syncTaskModelSlot\(detail\) \{[\s\S]*?#task-model-slot[\s\S]*?bindModelReturnPrimary\(\);/);
  assert.match(main, /querySelectorAll\("\[data-model-return-primary\]"\)/);
  assert.match(main, /agent\.model_slot\s*\]/, "taskRuntimeSignature must include model_slot");
  const index = await readFile(resolve(root, "dist", "index.html"), "utf8");
  const entry = index.match(/src="\/(app\.[a-f0-9]{12}\.js)/)?.[1];
  assert.ok(entry, "production entry bundle");
  const bundle = await readFile(resolve(root, "dist", entry), "utf8");
  for (const marker of ["task-model-slot", "model-slot-tag", "data-model-return-primary", "[data-model-return-primary]", "切回主模型"]) {
    assert.ok(bundle.includes(marker), `${entry} lacks ${marker}`);
  }
});
