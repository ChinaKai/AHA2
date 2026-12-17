import test from "node:test";
import assert from "node:assert/strict";
import {resolve} from "node:path";
import {pathToFileURL} from "node:url";

const root = resolve(import.meta.dirname, "..");
const {modelSlotTagHtml, renderTaskAgentSelectors} = await import(pathToFileURL(resolve(root, "build", "task_agents.js")).href);

const agent = slot => ({agent_id: "main", status: "idle", backend: "codex", model_name: "M", model_slot: slot});

test("the main Agent of a pet or channel Task shows its chain slot", () => {
  assert.equal(modelSlotTagHtml({agent_id: "main"}), "");
  assert.match(modelSlotTagHtml(agent({slot: 0, can_return_to_primary: false})), />主模型</);
  assert.doesNotMatch(modelSlotTagHtml(agent({slot: 0, can_return_to_primary: false})), /off-primary/);
  assert.match(modelSlotTagHtml(agent({slot: 2, can_return_to_primary: false})), /off-primary[^>]*>备用 2</);
  assert.match(modelSlotTagHtml(agent({slot: -1, can_return_to_primary: false})), />手选模型</);
  const cooling = modelSlotTagHtml(agent({slot: 1, primary_name: "GPT <A>", primary_cooling_until: "2026-12-17T07:05:00Z", can_return_to_primary: false}));
  assert.match(cooling, /title="主模型：GPT &lt;A&gt;，主模型冷却至 \d\d:\d\d"/);
});

test("the return-to-primary button appears only when the primary is usable again", () => {
  const html = slot => renderTaskAgentSelectors({agents: [agent(slot)]}, "main", "desktop");
  assert.doesNotMatch(html({slot: 1, primary_cooling_until: "2026-12-17T07:05:00Z", can_return_to_primary: false}), /data-model-return-primary/);
  assert.match(html({slot: 1, can_return_to_primary: true}), /<button type="button" class="model-slot-return" data-model-return-primary[^>]*>切回主模型<\/button>/);
  assert.doesNotMatch(renderTaskAgentSelectors({agents: [{agent_id: "main", status: "idle"}]}, "main", "desktop"), /model-slot/);
});
