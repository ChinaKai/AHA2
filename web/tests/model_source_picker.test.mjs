import test from "node:test";
import assert from "node:assert/strict";
import {readFile} from "node:fs/promises";
import {resolve} from "node:path";
import {pathToFileURL} from "node:url";

const root = resolve(import.meta.dirname, "..");
const module = await import(pathToFileURL(resolve(root, "build", "model_source_picker.js")));

const providerModels = [
  {id: "model-provider", display_name: "Provider Claude", provider_name: "Local", source: "provider", backend: "claude", wire_model: "claude-provider"},
];
const accounts = [
  {
    id: "account-ready", label: "Ready Account", status: "ready", credential_configured: true,
    available_models: [{wire_model: "gpt-ready", display_name: "GPT Ready"}],
  },
  {
    id: "account-expired", label: "Expired Account", status: "expired", credential_configured: true,
    available_models: [{wire_model: "gpt-expired", display_name: "GPT Expired"}],
  },
  {
    id: "account-no-credentials", label: "No Credentials", status: "ready", credential_configured: false,
    available_models: [{wire_model: "gpt-anon", display_name: "GPT Anon"}],
  },
];
const claudeReady = {
  availability: "ready",
  models: [{wire_model: "claude-sonnet", display_name: "Sonnet"}],
  message: "ready",
};

test("source picker lists Provider, Codex official account, Claude native and Antigravity CLI", () => {
  const options = module.buildModelSourceOptions(providerModels, accounts, claudeReady, {source: "provider", modelID: "model-provider"});
  assert.deepEqual(options.map(item => item.source), ["provider", "official", "claude_native", "agy_native"]);
  assert.equal(options[0].entries[0].value, "model-provider");
  assert.ok(options[1].entries.some(entry => entry.value === "gpt-ready" && !entry.disabled));
  assert.ok(options[1].entries.some(entry => entry.value === "gpt-expired" && entry.disabled && entry.reason.includes("expired")));
  assert.ok(options[1].entries.some(entry => entry.value === "gpt-anon" && entry.disabled && entry.reason.length > 0));
  assert.ok(options[2].entries.some(entry => entry.value === "claude-sonnet" && !entry.disabled));
});

test("Antigravity CLI has a default, uses the detected catalog, and preserves unavailable saved values", () => {
  const probe = {status: "ready", model_ids: ["fixture-model", "fixture-model", "default"], current_model_id: "fixture-model"};
  const selection = {source: "agy_native", wireModel: "fixture-model"};
  const options = module.buildModelSourceOptions([], [], undefined, selection, {agyProbe: probe});
  const agy = options.find(item => item.source === "agy_native");
  assert.equal(agy.label, "Antigravity CLI");
  assert.equal(agy.disabled, false);
  assert.deepEqual(agy.entries.map(entry => entry.value), ["default", "fixture-model"]);
  assert.match(agy.entries[0].label, /fixture-model/);
  assert.match(module.modelSourceFieldsHTML("probe", options, selection), /value="fixture-model"[^>]*\sselected/);

  const missing = module.buildModelSourceOptions([], [], undefined, selection, {agyProbe: {status: "not_installed"}});
  const disabled = missing.find(item => item.source === "agy_native");
  assert.equal(disabled.disabled, true);
  assert.match(disabled.reason, /未安装/);
  assert.match(module.modelSourceFieldsHTML("probe", missing, selection), /value="agy_native"[^>]*\sselected[^>]*\sdisabled/);
  assert.match(module.modelSourceFieldsHTML("probe", missing, selection), /value="fixture-model"[^>]*\sselected[^>]*\sdisabled/);

  const stale = {source: "agy_native", wireModel: "stale-model"};
  const staleOptions = module.buildModelSourceOptions([], [], undefined, stale, {agyProbe: probe});
  assert.match(module.modelSourceFieldsHTML("probe", staleOptions, stale), /value="stale-model"[^>]*\sselected[^>]*\sdisabled/);
  assert.match(module.buildModelSourceOptions([], [], undefined).find(item => item.source === "agy_native").reason, /未检测到/);
});

test("source picker keeps an unavailable saved selection instead of falling back", () => {
  const options = module.buildModelSourceOptions(providerModels, accounts, {availability: "not_logged_in", models: [], message: "not signed in"}, {
    source: "claude_native", wireModel: "claude-opus",
  });
  const native = options.find(item => item.source === "claude_native");
  assert.equal(native.entries.length, 1);
  assert.equal(native.entries[0].value, "claude-opus");
  assert.equal(native.entries[0].disabled, true);
  assert.match(native.entries[0].reason, /not signed in/);

  const html = module.modelSourceFieldsHTML("probe", options, {source: "claude_native", wireModel: "claude-opus"});
  assert.match(html, /value="claude_native"[^>]*\sselected/);
  assert.match(html, /value="claude-opus"[^>]*\sselected[^>]*\sdisabled/);
  assert.doesNotMatch(html, /value="model-provider"[^>]*\sselected/);
});

test("official saved account and model stay selected when the account is unavailable", () => {
  const html = module.modelSourceFieldsHTML("probe", module.buildModelSourceOptions(providerModels, accounts, claudeReady, {
    source: "official", wireModel: "gpt-expired", accountID: "account-expired",
  }), {source: "official", wireModel: "gpt-expired", accountID: "account-expired"});
  assert.match(html, /value="official"[^>]*\sselected/);
  // Standard HTML data attribute, so dataset.accountId reads it back in the DOM.
  assert.match(html, /value="gpt-expired"[^>]*\sdata-account-id="account-expired"[^>]*\sselected[^>]*\sdisabled/);
  assert.doesNotMatch(html, /data-accountId/);
  assert.equal((html.match(/ selected/g) || []).length, 2);
});

const agyAccounts = [
  {id: "agy-a", label: "Agy A", email: "a@example.test", credential_configured: true},
  {id: "agy-b", label: "Agy B", credential_configured: true},
  {id: "agy-no-credential", label: "No Cred", credential_configured: false},
];

test("Antigravity CLI offers the Workspace login and every managed account with the same detected models", () => {
  const probe = {status: "ready", model_ids: ["fixture-model"], current_model_id: "fixture-model"};
  const selection = {source: "agy_native", wireModel: "fixture-model", accountID: "agy-a"};
  const options = module.buildModelSourceOptions([], [], undefined, selection, {agyProbe: probe, agyAccounts});
  const agy = options.find(item => item.source === "agy_native");
  assert.equal(agy.disabled, false);
  // Workspace login rows first, then one optgroup per account.
  assert.deepEqual(
    agy.entries.filter(entry => !entry.disabled).map(entry => [entry.group, entry.accountID, entry.value]),
    [
      ["Workspace 登录", "", "default"],
      ["Workspace 登录", "", "fixture-model"],
      ["Agy A · a@example.test", "agy-a", "default"],
      ["Agy A · a@example.test", "agy-a", "fixture-model"],
      ["Agy B", "agy-b", "default"],
      ["Agy B", "agy-b", "fixture-model"],
    ],
  );
  const unavailable = agy.entries.find(entry => entry.accountID === "agy-no-credential");
  assert.equal(unavailable.disabled, true);
  assert.match(unavailable.reason, /未配置凭据/);

  const html = module.modelSourceFieldsHTML("agy", options, selection);
  assert.match(html, /<optgroup label="Workspace 登录">/);
  assert.match(html, /<optgroup label="Agy A · a@example.test">/);
  assert.match(html, /value="fixture-model"[^>]*data-account-id="agy-a"[^>]*\sselected/);
});

test("a saved Antigravity account stays selected when it is missing or the account list failed to load", () => {
  const probe = {status: "ready", model_ids: ["fixture-model"]};
  const saved = {source: "agy_native", wireModel: "fixture-model", accountID: "agy-gone"};
  const gone = module.buildModelSourceOptions([], [], undefined, saved, {agyProbe: probe, agyAccounts})
    .find(item => item.source === "agy_native");
  const ghost = gone.entries.find(entry => entry.accountID === "agy-gone");
  assert.equal(ghost.disabled, true);
  assert.match(ghost.reason, /已不存在/);
  assert.match(module.modelSourceFieldsHTML("agy", [gone], saved), /data-account-id="agy-gone"[^>]*\sselected[^>]*\sdisabled/);

  // An unloaded list must not read as "the account was deleted": the entry is
  // kept so saving unrelated settings still sends the same account back.
  const unloaded = module.buildModelSourceOptions([], [], undefined, saved, {agyProbe: probe})
    .find(item => item.source === "agy_native");
  const kept = unloaded.entries.find(entry => entry.accountID === "agy-gone");
  assert.equal(kept.kept, true);
  assert.match(kept.reason, /暂时读不到 Antigravity 账号列表/);
});

test("unknown source values normalize to provider", () => {
  assert.equal(module.normalizeModelSource("env"), "provider");
  assert.equal(module.normalizeModelSource("codex_official"), "official");
  assert.equal(module.normalizeModelSource("claude_native"), "claude_native");
  assert.equal(module.normalizeModelSource("mystery"), "provider");
});

test("picker labels come from the shared versioned i18n catalog", async () => {
  const source = await readFile(resolve(root, "build", "model_source_picker.js"), "utf8");
  const specifier = source.match(/from "\.\/(i18n\.js\?v=[a-f0-9]{12})"/)?.[1];
  assert.ok(specifier, "the picker must import the versioned i18n singleton");
  const i18n = await import(new URL(specifier, pathToFileURL(`${resolve(root, "build")}/`)).href);
  try {
    i18n.applyLocale("zh-CN");
    const zh = module.buildModelSourceOptions(providerModels, accounts, claudeReady, {source: "provider", modelID: "model-provider"});
    assert.equal(zh.find(item => item.source === "provider").label, "Provider 模型");
    assert.equal(zh.find(item => item.source === "official").label, "Codex 官方账号");

    i18n.applyLocale("en-US");
    const en = module.buildModelSourceOptions(providerModels, accounts, claudeReady, {source: "provider", modelID: "model-provider"});
    assert.equal(en.find(item => item.source === "provider").label, "Provider model");
    assert.equal(en.find(item => item.source === "official").label, "Codex official account");
  } finally {
    i18n.applyLocale("zh-CN");
  }
});
