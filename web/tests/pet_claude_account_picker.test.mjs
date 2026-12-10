// task-1039: pet settings with Claude native. The owner's pet Workspace had
// Claude Code installed but not logged in. Switching the source from Provider
// to Claude native rendered a blank model field (one disabled ghost option built
// from the Provider's old wire model, none selected), the source stayed
// enabled, and the help text hid the real reason. Managed Claude official
// accounts could not be selected at all.
import test from "node:test";
import assert from "node:assert/strict";
import {readFile} from "node:fs/promises";
import {resolve} from "node:path";
import {pathToFileURL} from "node:url";

const root = resolve(import.meta.dirname, "..");
const picker = await import(pathToFileURL(resolve(root, "build", "model_source_picker.js")).href);
const {runtimeFieldsHTML, runtimeAccountPayload} = await import(pathToFileURL(resolve(root, "build", "runtime_picker.js")).href);
const {renderClaudeAccounts} = await import(pathToFileURL(resolve(root, "build", "claude_accounts.js")).href);
const {renderTaskAgentSelectors} = await import(pathToFileURL(resolve(root, "build", "task_agents.js")).href);
const assistant = await readFile(resolve(root, "build", "assistant.js"), "utf8");

const providerModels = [
  {id: "model-provider", display_name: "Provider Claude", provider_name: "Local", source: "provider", backend: "claude", wire_model: "claude-provider"},
];
const notLoggedIn = picker.claudeCatalogFromWorkspace({capabilities: {claude: {status: "ready", auth_status: "not_logged_in"}}});
const noCLI = picker.claudeCatalogFromWorkspace({capabilities: {}});
const claudeAccounts = [
  {id: "claude-a", label: "Max A", email: "a@example.test", status: "ready", credential_configured: true},
  {id: "claude-b", label: "Max B", status: "ready", credential_configured: true},
  {id: "claude-expired", label: "Max Old", status: "expired", credential_configured: true},
];
// The saved selection exactly as the pet settings readback sends it for a
// Provider pet: the Provider model's wire model is filled in.
const providerSaved = {source: "provider", modelID: "model-provider", wireModel: "claude-provider", accountID: ""};

test("deleted Claude accounts stay out of active lists and remain identifiable in history", () => {
  const deleted = {id: "claude-deleted", label: "Original Account", status: "deleted", credential_configured: false};
  const accounts = [...claudeAccounts, deleted];
  const accountPage = renderClaudeAccounts(accounts);
  assert.match(accountPage, /data-claude-id="claude-a"/);
  assert.doesNotMatch(accountPage, /claude-deleted|Original Account/);

  const render = selection => runtimeFieldsHTML("task", [], [], {backend: "claude", ...selection}, "", {claudeAccounts: accounts});
  const create = render({});
  assert.match(create, /value="managed:claude-a"/);
  assert.doesNotMatch(create, /claude-deleted|Original Account/);
  const edit = render({claude_account_id: deleted.id, account_mode: "managed"});
  assert.match(edit, /value="unavailable" selected/);
  assert.doesNotMatch(edit, /value="managed:claude-deleted"/);
  assert.throws(() => runtimeAccountPayload("claude_native", "unavailable"));

  const native = selection => picker.buildModelSourceOptions(providerModels, [], notLoggedIn, selection, {claudeAccounts: accounts})
    .find(item => item.source === "claude_native");
  assert.equal(native(providerSaved).entries.some(entry => entry.accountID === deleted.id), false);
  const saved = native({source: "claude_native", wireModel: "opus", accountID: deleted.id});
  const entries = saved.entries.filter(entry => entry.accountID === deleted.id);
  assert.equal(entries.length, 1);
  assert.equal(entries[0].disabled, true);
  assert.match(entries[0].label, /Original Account/);
  assert.match(entries[0].reason, /已不存在/);

  const history = renderTaskAgentSelectors({agents: [{
    agent_id: "main", status: "idle", backend: "claude", claude_account_name: deleted.label,
  }]}, "main", "desktop");
  assert.match(history, /Original Account/);
});

function parseOptions(html) {
  const options = [];
  const pattern = /<option\b([^>]*)>([\s\S]*?)<\/option>/g;
  let match;
  while ((match = pattern.exec(html))) {
    const attrs = match[1];
    options.push({
      value: attrs.match(/\bvalue="([^"]*)"/)?.[1] ?? "",
      label: match[2],
      dataset: {accountId: attrs.match(/\bdata-account-id="([^"]*)"/)?.[1] ?? ""},
      selected: /(^|\s)selected(\s|$)/.test(attrs),
      disabled: /(^|\s)disabled(\s|$)/.test(attrs),
    });
  }
  return options;
}

// Mirrors a browser <select>: with no selected option it falls back to the
// first enabled one, and with every option disabled it shows nothing.
class FakeSelect {
  constructor(id) {
    this.id = id;
    this.options = [];
    this.selectedOptions = [];
    this.disabled = false;
    this.listeners = new Map();
    this._value = "";
  }
  addEventListener(type, handler) {
    this.listeners.set(type, [...(this.listeners.get(type) || []), handler]);
  }
  dispatch(type) {
    for (const handler of this.listeners.get(type) || []) handler();
  }
  set innerHTML(html) {
    this._innerHTML = html;
    this.options = parseOptions(html);
    const selected = this.options.find(option => option.selected) || this.options.find(option => !option.disabled);
    this.selectedOptions = selected ? [selected] : [];
    this._value = selected?.value ?? "";
  }
  get innerHTML() {
    return this._innerHTML;
  }
  get value() {
    return this._value;
  }
  set value(next) {
    this._value = String(next ?? "");
    const selected = this.options.find(option => option.value === this._value);
    this.selectedOptions = selected ? [selected] : [];
  }
  // Picks a specific option, including one that shares its value with another
  // account's entry.
  pick(accountID, value) {
    const selected = this.options.find(option => option.dataset.accountId === accountID && option.value === value);
    assert.ok(selected, `option ${accountID}/${value} must exist`);
    this.selectedOptions = [selected];
    this._value = selected.value;
  }
  get shownText() {
    return this.selectedOptions[0]?.label ?? "";
  }
}

function selectInnerHTML(html, id) {
  return html.match(new RegExp(`<select id="${id}"[^>]*>([\\s\\S]*?)</select>`))?.[1] ?? "";
}

function mountPicker(prefix, options, selection) {
  const html = picker.modelSourceFieldsHTML(prefix, options, selection);
  const source = new FakeSelect(`${prefix}-source`);
  const model = new FakeSelect(`${prefix}-model`);
  const help = {id: `${prefix}-help`, textContent: html.match(/<small id="[^"]+-help"[^>]*>([\s\S]*?)<\/small>/)?.[1] ?? ""};
  source.innerHTML = selectInnerHTML(html, source.id);
  model.innerHTML = selectInnerHTML(html, model.id);
  const previous = globalThis.document;
  globalThis.document = {querySelector: selector => [source, model, help].find(node => `#${node.id}` === selector) || null};
  picker.bindModelSourceFields(prefix, options);
  return {html, source, model, help, restore: () => {
    if (previous === undefined) delete globalThis.document;
    else globalThis.document = previous;
  }};
}

test("unavailable Claude native is greyed out with its reason and never builds a ghost entry", () => {
  const options = picker.buildModelSourceOptions(providerModels, [], notLoggedIn, providerSaved);
  const native = options.find(item => item.source === "claude_native");
  assert.equal(native.disabled, true, "a source with nothing selectable must be disabled");
  assert.match(native.reason, /尚未登录 Claude Code，请先执行 claude auth login/);
  assert.equal(native.entries.length, 0, "the Provider's wire model must not become a Claude entry");
  const official = options.find(item => item.source === "official");
  assert.equal(official.disabled, true);
  assert.equal(official.entries.length, 0);
  const html = picker.modelSourceFieldsHTML("probe", options, providerSaved);
  assert.match(html, /value="claude_native"[^>]*\sdisabled[^>]*>Claude native · 尚未登录 Claude Code/);

  const missing = picker.buildModelSourceOptions(providerModels, [], noCLI, providerSaved).find(item => item.source === "claude_native");
  assert.equal(missing.disabled, true);
  assert.match(missing.reason, /未检测到 Claude Code CLI/);
});

test("ghost entries from another source no longer leak into Provider or Codex official", () => {
  const claudeSaved = {source: "claude_native", modelID: "model_claude_native_x", wireModel: "sonnet", accountID: ""};
  const accounts = [{id: "codex-a", label: "Codex A", status: "ready", credential_configured: true, available_models: [{wire_model: "gpt-a", display_name: "GPT A"}]}];
  const options = picker.buildModelSourceOptions(providerModels, accounts, notLoggedIn, claudeSaved);
  const provider = options.find(item => item.source === "provider");
  assert.deepEqual(provider.entries.map(entry => entry.value), ["model-provider"]);
  const official = options.find(item => item.source === "official");
  assert.deepEqual(official.entries.map(entry => entry.value), ["gpt-a"]);
});

test("switching to an unavailable source never leaves the model field blank", () => {
  // Codex accounts exist but none has a model: every entry is disabled.
  const accounts = [{id: "codex-empty", label: "Codex Empty", status: "ready", credential_configured: true, available_models: []}];
  const options = picker.buildModelSourceOptions(providerModels, accounts, notLoggedIn, providerSaved);
  const mounted = mountPicker("probe", options, providerSaved);
  try {
    for (const source of ["official", "claude_native"]) {
      mounted.source.value = source;
      mounted.source.dispatch("change");
      assert.notEqual(mounted.model.shownText, "", `${source} must show a reason, not a blank field`);
      assert.equal(mounted.model.disabled, true);
      assert.ok(mounted.help.textContent.length > 0);
      assert.doesNotMatch(mounted.help.textContent, /使用当前 Workspace 的 Claude Code 登录/);
    }
    assert.match(mounted.help.textContent, /尚未登录 Claude Code/);
  } finally {
    mounted.restore();
  }
});

test("pet settings can pick a managed Claude account and model while the Workspace is not logged in", () => {
  const options = picker.buildModelSourceOptions(providerModels, [], notLoggedIn, providerSaved, {claudeAccounts});
  const native = options.find(item => item.source === "claude_native");
  assert.equal(native.disabled, false, "ready managed accounts make Claude native selectable");
  const workspaceLogin = native.entries.find(entry => entry.accountID === "");
  assert.equal(workspaceLogin.disabled, true);
  assert.match(workspaceLogin.reason, /尚未登录 Claude Code/, "the Workspace login keeps its reason");
  for (const id of ["claude-a", "claude-b"]) {
    assert.deepEqual(native.entries.filter(entry => entry.accountID === id).map(entry => entry.value), ["default", "sonnet", "opus", "haiku"]);
  }
  const expired = native.entries.filter(entry => entry.accountID === "claude-expired");
  assert.equal(expired.length, 1);
  assert.equal(expired[0].disabled, true);
  assert.match(expired[0].reason, /expired/);

  const mounted = mountPicker("pet-model", options, providerSaved);
  try {
    mounted.source.value = "claude_native";
    mounted.source.dispatch("change");
    assert.match(mounted.model.innerHTML, /<optgroup label="Max A · a@example.test">/);
    assert.equal(mounted.model.selectedOptions[0].dataset.accountId, "claude-a", "first ready account is preselected, not a blank field");
    assert.match(mounted.help.textContent, /Claude 官方账号/);
    mounted.model.pick("claude-b", "opus");
    mounted.model.dispatch("change");
    assert.deepEqual(picker.readModelSourceSelection("pet-model"), {
      model_source: "claude_native", model_id: "", wire_model: "opus", codex_account_id: "",
      agy_account_id: "",
    });
    assert.equal(picker.readModelSourceClaudeAccount("pet-model"), "claude-b");
  } finally {
    mounted.restore();
  }
});

test("a saved managed Claude account reads back selected, and an unavailable one keeps its reason", () => {
  const saved = {source: "claude_native", modelID: "model_claude_native_opus", wireModel: "opus", accountID: "claude-b"};
  const options = picker.buildModelSourceOptions(providerModels, [], notLoggedIn, saved, {claudeAccounts});
  const html = picker.modelSourceFieldsHTML("pet-model", options, saved);
  const selected = parseOptions(selectInnerHTML(html, "pet-model-model")).filter(option => option.selected);
  assert.deepEqual(selected.map(option => [option.dataset.accountId, option.value]), [["claude-b", "opus"]]);

  const gone = {...saved, accountID: "claude-deleted"};
  const goneHTML = picker.modelSourceFieldsHTML("pet-model", picker.buildModelSourceOptions(providerModels, [], notLoggedIn, gone, {claudeAccounts}), gone);
  assert.match(goneHTML, /value="opus"[^>]*data-account-id="claude-deleted"[^>]*\sselected[^>]*\sdisabled[^>]*>[^<]*已不存在/);

  // The Workspace login (no account) is a separate saved choice.
  const host = {...saved, accountID: ""};
  const hostHTML = picker.modelSourceFieldsHTML("pet-model", picker.buildModelSourceOptions(providerModels, [], notLoggedIn, host, {claudeAccounts}), host);
  const hostSelected = parseOptions(selectInnerHTML(hostHTML, "pet-model-model")).filter(option => option.selected);
  assert.deepEqual(hostSelected.map(option => [option.dataset.accountId, option.value, option.disabled]), [["", "opus", true]]);
  assert.match(hostHTML, /当前配置不可用：尚未登录 Claude Code/);
});

test("pet settings load Claude accounts and send the selected account", () => {
  assert.match(assistant, /api\.claudeAccounts\(\)/);
  assert.match(assistant, /claudeAccounts: petModelContext\.claudeAccounts/);
  assert.match(assistant, /pet_claude_account_id: claudeAccountID/);
  assert.match(assistant, /readModelSourceClaudeAccount\("pet-model"\)/);
  assert.match(assistant, /source === "claude_native" \? view\?\.pet_claude_account_id\s*:\s*source === "agy_native" \? view\?\.pet_agy_account_id\s*:\s*view\?\.pet_codex_account_id/);
});

test("a logged-in Workspace login and managed accounts are both offered, each labelled with its owner", () => {
  const ready = {availability: "ready", models: [{wire_model: "claude-sonnet", display_name: "Sonnet"}], message: "ready"};
  const native = picker.buildModelSourceOptions(providerModels, [], ready, providerSaved, {claudeAccounts})
    .find(item => item.source === "claude_native");
  assert.deepEqual(native.entries.filter(entry => !entry.disabled).map(entry => [entry.accountID, entry.value, entry.label]), [
    ["", "claude-sonnet", "Workspace 登录 · Sonnet"],
    ["claude-a", "claude-sonnet", "Max A · a@example.test · Sonnet"],
    ["claude-b", "claude-sonnet", "Max B · Sonnet"],
  ]);
  // Channel settings pass no accounts and keep their plain model list.
  const channel = picker.buildModelSourceOptions(providerModels, [], ready, providerSaved).find(item => item.source === "claude_native");
  assert.deepEqual(channel.entries.map(entry => [entry.accountID, entry.value, entry.label, entry.group]), [["", "claude-sonnet", "Sonnet", undefined]]);
});

// task-1040 review: when GET /claude-accounts fails the pet picker falls back to
// the flat (channel) list. A saved managed account must still be the selected
// entry, so saving unrelated settings sends the same account and model back
// instead of an explicit "" (switch to the Workspace login).
test("a failed Claude account list keeps the saved managed account selected in the flat fallback", () => {
  const saved = {source: "claude_native", modelID: "model_claude_native_opus", wireModel: "opus", accountID: "claude-a"};
  const loggedIn = {availability: "ready", models: [
    {wire_model: "default", display_name: "Default"}, {wire_model: "opus", display_name: "Opus"},
  ], message: "ready"};
  for (const [name, catalog] of [["workspace logged in", loggedIn], ["workspace not logged in", notLoggedIn]]) {
    const options = picker.buildModelSourceOptions(providerModels, [], catalog, saved, {claudeAccounts: undefined});
    const native = options.find(item => item.source === "claude_native");
    const kept = native.entries.find(entry => entry.accountID === "claude-a");
    assert.ok(kept, `${name}: saved account entry must be kept`);
    assert.equal(kept.value, "opus");
    assert.match(kept.reason, /暂时读不到 Claude 账号列表/);
    assert.doesNotMatch(kept.reason, /已不存在/, `${name}: a failed list is not a deleted account`);

    const mounted = mountPicker("pet-model", options, saved);
    try {
      assert.equal(mounted.source.value, "claude_native", name);
      assert.deepEqual([mounted.model.selectedOptions[0]?.dataset.accountId, mounted.model.value], ["claude-a", "opus"], name);
      assert.deepEqual(picker.readModelSourceSelection("pet-model"), {
        model_source: "claude_native", model_id: "", wire_model: "opus", codex_account_id: "",
        agy_account_id: "",
      }, name);
      assert.equal(picker.readModelSourceClaudeAccount("pet-model"), "claude-a", name);
      assert.match(mounted.help.textContent, /保存会保留当前账号/, name);
    } finally {
      mounted.restore();
    }
  }
  // Channels never send an account for Claude native and keep the plain list.
  const channelSaved = {source: "claude_native", wireModel: "opus", accountID: ""};
  const channel = picker.buildModelSourceOptions(providerModels, [], loggedIn, channelSaved).find(item => item.source === "claude_native");
  assert.deepEqual(channel.entries.map(entry => [entry.accountID, entry.value, entry.disabled]), [["", "default", false], ["", "opus", false]]);
});
