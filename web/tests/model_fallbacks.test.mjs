import test from "node:test";
import assert from "node:assert/strict";
import {readFile} from "node:fs/promises";
import {resolve} from "node:path";

const root = resolve(import.meta.dirname, "..");

test("pet settings ship the ordered fallback-model editor", async () => {
  const assistant = await readFile(resolve(root, "build", "assistant.js"), "utf8");
  assert.match(assistant, /pet-fallback-models-host/);
  assert.match(assistant, /id="pet-fallback-add"/);
  assert.match(assistant, /备用模型（最多 3 个）/);
  assert.match(assistant, /data-pet-fallback-up/);
  assert.match(assistant, /data-pet-fallback-down/);
  assert.match(assistant, /data-pet-fallback-remove/);
  assert.match(assistant, /pet_fallback_models/);
  // The add button is disabled at the configured limit.
  assert.match(assistant, /petFallbackDraft\.length >= 3/);
});

test("channel settings ship the ordered fallback-model editor", async () => {
  const channels = await readFile(resolve(root, "build", "channels.js"), "utf8");
  assert.match(channels, /channelFallbackEntries/);
  assert.match(channels, /data-channel-fallback-row/);
  assert.match(channels, /data-channel-fallback-add/);
  assert.match(channels, /channel-fallback-/);
  assert.match(channels, /fallback_models/);
  assert.match(channels, /length >= 3/);
});

test("fallback editors reuse the shared model source picker", async () => {
  const assistant = await readFile(resolve(root, "build", "assistant.js"), "utf8");
  const channels = await readFile(resolve(root, "build", "channels.js"), "utf8");
  assert.match(assistant, /modelSourceFieldsHTML\(prefix/);
  assert.match(channels, /modelSourceFieldsHTML\(prefix/);
  assert.match(channels, /bindModelSourceFields\(`channel-fallback-/);
});
