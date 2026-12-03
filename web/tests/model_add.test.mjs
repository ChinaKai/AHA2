import test from "node:test";
import assert from "node:assert/strict";
import {addedModelBackends, healthFromModelProbe, planModelAdd, preferredModelWire} from "../build/model_add.js";

const detected = (id, capabilities) => ({id, capabilities});

test("auto protocol prefers coverage, then successful probes, for each backend", () => {
  const models = [
    detected("first", {chat_completions: "supported", responses: "supported"}),
    detected("second", {chat_completions: "rate_limited", responses: "unsupported"}),
  ];
  assert.equal(preferredModelWire("codex", models), "chat_completions");
  assert.equal(preferredModelWire("claude", models), "anthropic_messages");
  assert.equal(preferredModelWire("dsh", [detected("first", {responses: "rate_limited", anthropic_messages: "supported"})]), "anthropic_messages");
  assert.equal(preferredModelWire("codex", []), "responses");
});

test("plan deduplicates by provider, wire model and backend and accounts for unverified combinations", () => {
  const added = addedModelBackends([
    {provider_id: "p", wire_model: "shared", display_name: "Shared [1m]", backend: "codex"},
    {provider_id: "other", wire_model: "shared", backend: "dsh"},
  ], "p");
  assert.deepEqual([...added.get("shared")], ["codex"]);
  const catalog = [{id: "shared", max_input_tokens: 128000}];
  const probes = new Map([["shared", {...detected("shared", {responses: "supported", anthropic_messages: "unsupported"}), max_input_tokens: 128000}]]);
  const targets = [
    {backend: "codex", wire: "responses"},
    {backend: "claude", wire: "anthropic_messages"},
    {backend: "dsh", wire: "responses"},
  ];
  const safe = planModelAdd(["shared"], targets, added, catalog, probes, false);
  assert.equal(safe.duplicates, 1);
  assert.equal(safe.unverified, 1);
  assert.deepEqual(safe.models, [{id: "shared", backend: "dsh", wire_api: "responses", max_input_tokens: 128000, max_output_tokens: 0}]);
  const confirmed = planModelAdd(["shared"], targets, added, catalog, probes, true);
  assert.deepEqual(confirmed.models.map(model => model.backend), ["claude", "dsh"]);
});

test("catalog-only metadata does not pass a probe and manual IDs can be added without catalog data", () => {
  const targets = [{backend: "codex", wire: "responses"}];
  const catalog = [{...detected("catalog-model", {responses: "supported"}), max_input_tokens: 64000}];
  const ids = ["catalog-model", "qwen4-max-preview[1m]"];
  const add = allow => planModelAdd(ids, targets, new Map(), catalog, new Map(), allow);
  assert.equal(add(false).unverified, 2);
  assert.deepEqual(add(false).models, []);
  assert.deepEqual(add(true).models.map(model => [model.id, model.max_input_tokens]), [[ids[0], 64000], [ids[1], 0]]);
});

test("new model health reflects only its saved protocol's probe", () => {
  const model = detected("first", {chat_completions: "supported", responses: "rate_limited", anthropic_messages: "inconclusive"});
  assert.equal(healthFromModelProbe(model, "chat")?.status, "ok");
  assert.equal(healthFromModelProbe(model, "responses")?.status, "rate_limited");
  assert.equal(healthFromModelProbe(model, "anthropic_messages"), undefined);
  assert.equal(healthFromModelProbe(undefined, "responses"), undefined);
});
