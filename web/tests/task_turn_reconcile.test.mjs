import assert from "node:assert/strict";
import test from "node:test";
import {hasTurnConflict} from "../build/task_agents.js";

const turn = {id: "t", round_id: "r", agent_id: "main", status: "running", generation: 2, attempt: 3};
const detail = {task: {id: "task"}, turns: [turn]};
const duration = {
  kind: "turn_duration", task_id: "task", round_id: "r", turn_id: "t", agent_id: "aha", stream_agent_id: "main",
  payload: {agent_id: "main", attempt: 3, status: "succeeded"},
};

test("only a terminal duration for the current Turn calls for a new snapshot", () => {
  for (const status of ["succeeded", "failed", "interrupted", "blocked"]) {
    assert.ok(hasTurnConflict(detail, [{...duration, payload: {...duration.payload, status}}]));
  }
  for (const change of [
    {kind: "agent_message", summary: "done"}, {turn_id: ""}, {turn_id: "other"}, {task_id: "other"},
    {round_id: "other"}, {stream_agent_id: "other"}, {payload: {status: "running"}},
    {payload: {...duration.payload, attempt: 2}}, {payload: {...duration.payload, generation: 1}},
    {payload: {...duration.payload, agent_id: "worker"}},
  ]) {
    assert.equal(hasTurnConflict(detail, [{...duration, ...change}]), false, JSON.stringify(change));
  }
  assert.equal(turn.status, "running");
});

test("a settled Agent and a superseded generation cannot trigger rechecks for another active Turn", () => {
  const worker = {...turn, id: "worker-turn", agent_id: "worker"};
  const next = {...turn, id: "next", generation: 3, attempt: 1};
  for (const main of [next, {...next, status: "succeeded"}]) {
    assert.equal(hasTurnConflict({...detail, turns: [turn, worker, main]}, [duration]), false);
  }
});
