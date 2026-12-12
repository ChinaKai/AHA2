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
  assert.equal(healthFromModelProbe(model, "chat", "codex")?.status, "ok");
  assert.equal(healthFromModelProbe(model, "responses", "codex")?.status, "rate_limited");
  assert.equal(healthFromModelProbe(model, "anthropic_messages", "dsh"), undefined);
  assert.equal(healthFromModelProbe(undefined, "responses", "codex"), undefined);
});

// Claude Code strips a trailing "[1m]" before calling the gateway; DSH sends the
// id as given. A marked id's probe reports both requests, and each backend
// must read its own.
test("claude reads the Claude-shaped probe of a marked id, dsh reads the id as given", () => {
  const targets = [{backend: "claude", wire: "anthropic_messages"}, {backend: "dsh", wire: "anthropic_messages"}];
  const plan = (id, capabilities) => planModelAdd([id], targets, new Map(), [], new Map([[id, detected(id, capabilities)]]), false);

  // Only "vendor-model[1m]" is served upstream: DSH works, Claude does not.
  const onlyMarked = {anthropic_messages: "supported", claude_anthropic_messages: "unsupported"};
  assert.deepEqual(plan("vendor-model[1m]", onlyMarked).models.map(model => model.backend), ["dsh"]);
  assert.equal(healthFromModelProbe(detected("vendor-model[1m]", onlyMarked), "anthropic_messages", "claude"), undefined);
  assert.equal(healthFromModelProbe(detected("vendor-model[1m]", onlyMarked), "anthropic_messages", "dsh")?.status, "ok");

  // Only "vendor-model" is served: Claude works, DSH does not.
  const onlyBare = {anthropic_messages: "rejected", claude_anthropic_messages: "supported"};
  assert.deepEqual(plan("vendor-model[1m]", onlyBare).models.map(model => model.backend), ["claude"]);
  assert.equal(healthFromModelProbe(detected("vendor-model[1m]", onlyBare), "anthropic_messages", "claude")?.status, "ok");
  assert.equal(healthFromModelProbe(detected("vendor-model[1m]", onlyBare), "anthropic_messages", "dsh"), undefined);
  assert.equal(preferredModelWire("dsh", [detected("vendor-model[1m]", {...onlyBare, responses: "supported"})]), "responses");

  // A marker-only id leaves Claude nothing to send.
  const markerOnly = {anthropic_messages: "unsupported", claude_anthropic_messages: "rejected"};
  assert.deepEqual(plan("[1M]", markerOnly).models, []);

  // A clean id has no Claude-specific key, so Claude reads anthropic_messages.
  assert.deepEqual(plan("glm-5.4", {anthropic_messages: "supported"}).models.map(model => model.backend), ["claude", "dsh"]);
});
