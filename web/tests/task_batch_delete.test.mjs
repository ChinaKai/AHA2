import assert from "node:assert/strict";
import test from "node:test";
import {TaskDeleteSelection} from "../build/task_filters.js";

const item = n => ({id: String(n), status: "completed", updated_at: String(n), eligible: true, code: `t-${n}`});

test("bulk selection spans pages and confirmation freezes explicit task versions", () => {
  const selection = new TaskDeleteSelection(Array.from({length: 916}, (_, n) => item(n)));
  selection.selectExceptNewest(16);
  const targets = selection.targets();
  assert.equal(targets.length, 900);
  assert.deepEqual(targets[0], {id: "16", status: "completed", updated_at: "16"});
  selection.toggle("16", false);
  selection.toggle("arrived-later", true);
  assert.equal(selection.selected.size, 899);
  selection.selected.clear();
  assert.equal(targets.length, 900);
  assert.equal(selection.targets().length, 0);
});

test("keep newest counts protected rows and selection never includes them", () => {
  const selection = new TaskDeleteSelection([
    {...item(1), eligible: false}, item(2), item(3), {...item(4), eligible: false},
  ]);
  selection.selectExceptNewest(2);
  assert.deepEqual([...selection.selected], ["3"]);
  selection.toggle("4", true);
  selection.selectExceptNewest(NaN);
  assert.deepEqual([...selection.selected], ["3"]);
  selection.selectExceptNewest(0);
  assert.deepEqual([...selection.selected], ["2", "3"]);
});
