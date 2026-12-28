// task-1093: reasoning tiers follow the selected model. gpt-6.3-astra declares
// low..max plus ultra and persistent, gpt-6.2-sol stops at ultra; the picker,
// the Agent config form and its validation used a fixed low..xhigh (Claude
// low..max) list and hid or rejected them. Fast is a per-model Codex tier too.
import test from "node:test";
import assert from "node:assert/strict";
import {resolve} from "node:path";
import {pathToFileURL} from "node:url";

const root = resolve(import.meta.dirname, "..");
const picker = await import(pathToFileURL(resolve(root, "build", "runtime_picker.js")).href);
const agents = await import(pathToFileURL(resolve(root, "build", "task_agents.js")).href);
const helpers = await import(pathToFileURL(resolve(root, "build", "ui_helpers.js")).href);

const ASTRA = ["low", "medium", "high", "xhigh", "max", "ultra", "persistent"];
const SOL = ["low", "medium", "high", "xhigh", "max", "ultra"];
const astra = {wire_model: "gpt-6.3-astra", display_name: "Astra", reasoning_efforts: ASTRA, default_reasoning_effort: "xhigh",
  service_tiers: [{id: "priority", name: "Fast", description: "2x speed, increased usage"}]};
const sol = {wire_model: "gpt-6.2-sol", display_name: "Sol", reasoning_efforts: SOL, service_tiers: []};
const legacy = {wire_model: "gpt-legacy", display_name: "Legacy"};
const account = {id: "codex-1", label: "Managed", status: "ready", credential_configured: true, available_models: [astra, sol, legacy]};

function options(html) {
  return [...html.matchAll(/<option value="([^"]*)"[^>]*>([^<]*)<\/option>/g)].map(match => match[1]);
}

test("Codex Official tiers come from the selected model and fall back to low..xhigh", () => {
  const levels = codexModel => picker.reasoningEffortLevels({backend: "codex", source: "official", codexModel});
  assert.deepEqual(levels(astra), ASTRA);
  assert.deepEqual(levels(sol), SOL);
  assert.deepEqual(levels(legacy), ["low", "medium", "high", "xhigh"]);
  assert.deepEqual(levels(undefined), ["low", "medium", "high", "xhigh"]);
  // Blank, duplicate and non-string entries are dropped in catalog order.
  assert.deepEqual(levels({wire_model: "x", reasoning_efforts: [" high ", "", "high", null, "ultra"]}), ["high", "ultra"]);
  assert.deepEqual(levels({wire_model: "x", reasoning_efforts: ["", "  "]}), ["low", "medium", "high", "xhigh"]);
});

test("Claude native tiers come from supported_effort_levels and fall back to low..max", () => {
  const levels = claudeModel => picker.reasoningEffortLevels({backend: "claude", source: "claude_native", claudeModel});
  assert.deepEqual(levels({wire_model: "opus", supported_effort_levels: ["low", "high", "max", "ultra"]}), ["low", "high", "max", "ultra"]);
  assert.deepEqual(levels({wire_model: "sonnet"}), ["low", "medium", "high", "xhigh", "max"]);
  assert.deepEqual(levels(undefined), ["low", "medium", "high", "xhigh", "max"]);
});

test("Provider models use capabilities.reasoning_efforts, else the Backend default; agy has none", () => {
  const provider = (backend, capabilities) => picker.reasoningEffortLevels({backend, source: "env", model: {id: "m", backend, capabilities}});
  assert.deepEqual(provider("codex", {reasoning_efforts: ["minimal", "high", "persistent"]}), ["minimal", "high", "persistent"]);
  assert.deepEqual(provider("codex", {}), ["low", "medium", "high", "xhigh"]);
  assert.deepEqual(provider("claude", {}), ["low", "medium", "high", "xhigh", "max"]);
  assert.deepEqual(provider("dsh", {reasoning_efforts: []}), ["low", "medium", "high", "xhigh"]);
  assert.deepEqual(picker.reasoningEffortLevels({backend: "agy", source: "agy_native"}), []);
});

test("resolveReasoningEffort keeps a supported choice and otherwise lands on the new model's default", () => {
  assert.equal(picker.resolveReasoningEffort(SOL, "ultra", "medium", false), "ultra");
  assert.equal(picker.resolveReasoningEffort(["low", "medium", "high", "xhigh"], "persistent", "high", false), "high");
  assert.equal(picker.resolveReasoningEffort(["low", "medium", "high", "xhigh"], "persistent", "", false), "medium");
});

test("Fast follows the model's service tiers", () => {
  assert.deepEqual(picker.codexFastTier(astra), {supported: true, description: "2x speed, increased usage"});
  assert.deepEqual(picker.codexFastTier(sol), {supported: false, description: ""});
  // Older cached catalogs did not report tiers: keep the switch as before.
  assert.deepEqual(picker.codexFastTier(legacy), {supported: true, description: ""});
  assert.deepEqual(picker.codexFastTier(undefined), {supported: true, description: ""});
  assert.deepEqual(picker.codexFastTier({wire_model: "x", service_tiers: [{id: "flex"}]}), {supported: false, description: ""});
});

test("validateAgentConfigInput accepts the model's declared tiers and rejects anything else", () => {
  const base = {backend: "codex", modelSource: "official", modelID: "gpt-6.3-astra"};
  for (const effort of ["max", "ultra", "persistent"]) {
    assert.deepEqual(agents.validateAgentConfigInput({...base, reasoningEffort: effort, effortLevels: ASTRA}), [], effort);
  }
  for (const effort of ["", "bogus", "ULTRA", "ultra "]) {
    const errors = agents.validateAgentConfigInput({...base, reasoningEffort: effort, effortLevels: ASTRA});
    assert.equal(errors.length, 1, effort);
    assert.match(errors[0], /推理强度无效，可选值：low \/ medium \/ high \/ xhigh \/ max \/ ultra \/ persistent/);
  }
  // A model without ultra still rejects it; without a list the Backend fallback applies.
  assert.match(agents.validateAgentConfigInput({...base, reasoningEffort: "persistent", effortLevels: SOL})[0], /推理强度无效/);
  assert.match(agents.validateAgentConfigInput({...base, reasoningEffort: "ultra"})[0], /low \/ medium \/ high \/ xhigh$/);
  assert.deepEqual(agents.validateAgentConfigInput({backend: "agy", modelSource: "agy_native", modelID: "x", reasoningEffort: "ultra"}), []);
});

test("the Agent config form renders the stored model's tiers on first paint", () => {
  const selection = {backend: "codex", model_source: "official", account_mode: "managed", codex_account_id: "codex-1", wire_model: "gpt-6.3-astra"};
  const render = extra => agents.renderAgentConfigForm({
    prefix: "agent-config", models: [], accounts: [account], skills: [], mcpServers: [], projectID: "p",
    selection, skillsBody: "", mcpBody: "", ...extra,
  });
  const effortSelect = html => html.match(/<select name="reasoning_effort"[\s\S]*?<\/select>/)[0];
  const stored = effortSelect(render({effort: "persistent", preserveSavedEffort: true}));
  assert.deepEqual(options(stored), ASTRA);
  assert.match(stored, /<option value="persistent" selected>/);
  assert.match(stored, /data-effort-levels="\[&quot;low&quot;,/);

  // A stored tier the model does not declare stays visible and selected.
  const legacySelection = {...selection, wire_model: "gpt-legacy"};
  const kept = effortSelect(render({selection: legacySelection, effort: "ultra", preserveSavedEffort: true}));
  assert.deepEqual(options(kept), ["low", "medium", "high", "xhigh", "ultra"]);
  assert.match(kept, /<option value="ultra" selected>ultra（当前模型未声明）<\/option>/);
  assert.match(kept, /data-saved-effort="ultra"/);

  // A new form (Create Task) has no stored tier and starts at high.
  const fresh = effortSelect(render({selection: legacySelection, effort: "ultra"}));
  assert.deepEqual(options(fresh), ["low", "medium", "high", "xhigh"]);
  assert.match(fresh, /<option value="high" selected>/);

  // The detail dialog passes the stored tier through.
  const dialog = agents.renderAgentConfigDialog({
    task: {id: "t", project_id: "p", skill_ids: [], mcp_server_ids: [], collaboration_mode: "single", max_agents: 1},
    agents: [{agent_id: "main", role: "main", title: "Main", reasoning_effort: "persistent", ...selection}],
  }, "main", [], [account], [], []);
  assert.match(effortSelect(dialog), /<option value="persistent" selected>persistent<\/option>/);
});

test("Fast help text no longer claims a fixed 1.5x speed-up", () => {
  const html = picker.fastModeFieldHTML("task", false, "codex");
  assert.doesNotMatch(html, /1\.5/);
  assert.match(html, /data-fast-mode-help>更快，但按更高费率计费。仅对 Codex 生效。</);
});

test("a forced resource load reads again after a read that was already in flight", async () => {
  const states = {accounts: {loading: false, loaded: false, error: "", updatedAt: 0}};
  const requests = new Map();
  const load = helpers.createResourceLoader({states, requests});
  let version = 1;
  const reads = [];
  const releases = [];
  let value = "";
  const action = () => {
    const seen = version;
    reads.push(seen);
    return new Promise(resolve => releases.push(() => { value = `v${seen}`; resolve(); }));
  };
  const first = load("accounts", false, action);
  // The account refresh finishes while that read is in flight.
  version = 2;
  const forced = load("accounts", true, action);
  const forcedAgain = load("accounts", true, action);
  assert.equal(forced, forcedAgain, "forced callers share one follow-up read");
  assert.equal(load("accounts", false, action), first, "unforced callers still share the in-flight read");
  releases.shift()();
  await first;
  assert.equal(value, "v1");
  await new Promise(resolve => setTimeout(resolve, 0));
  assert.deepEqual(reads, [1, 2], "the forced load did not issue a fresh read");
  releases.shift()();
  await forced;
  assert.equal(value, "v2");
  assert.equal(states.accounts.loaded, true);
  // With nothing in flight a forced load reads once.
  const again = load("accounts", true, action);
  assert.deepEqual(reads, [1, 2, 2]);
  releases.shift()();
  await again;
});

test("createLatestLoader keeps the newest load when an older one answers last", async () => {
  const pending = [];
  let applied = [];
  const load = helpers.createLatestLoader(
    () => new Promise((resolve, reject) => pending.push({resolve, reject})),
    value => applied.push(value),
  );
  const older = load();
  const newer = load();
  let olderDone = false;
  older.then(() => { olderDone = true; });
  pending[1].resolve("new accounts");
  await newer;
  pending[0].resolve("old accounts");
  await older;
  assert.deepEqual(applied, ["new accounts"], "the late old response overwrote the newer catalog");

  // An older caller waits for the newest load before resolving.
  applied = [];
  pending.length = 0;
  const first = load();
  const second = load();
  let firstDone = false;
  first.then(() => { firstDone = true; });
  pending[0].resolve("stale");
  await new Promise(resolve => setTimeout(resolve, 0));
  assert.equal(firstDone, false, "the older caller resolved before the newest load applied");
  pending[1].resolve("fresh");
  await Promise.all([first, second]);
  assert.deepEqual(applied, ["fresh"]);
  assert.equal(olderDone, true);

  // A superseded failure is ignored; the newest failure is reported.
  pending.length = 0;
  const failedOld = load();
  const failedNew = load();
  pending[0].reject(new Error("old failed"));
  pending[1].reject(new Error("new failed"));
  await assert.rejects(failedOld, /new failed/);
  await assert.rejects(failedNew, /new failed/);
});

// ---- L2 review follow-ups (task-1094) ----
const accountsModule = await import(pathToFileURL(resolve(root, "build", "codex_accounts.js")).href);
const {readFile} = await import("node:fs/promises");

test("M5: tier lists keep only lowercase tier words, and validation uses the same shape", () => {
  assert.deepEqual(picker.cleanEffortLevels([" High ", "high max", "x!", "ultra", "", 4, "a".repeat(33), "persistent"]), ["high", "ultra", "persistent"]);
  const base = {backend: "codex", modelSource: "official", modelID: "m"};
  // The validator gets runtimeEffortChoices(), which is cleanEffortLevels() of
  // the catalog, so a malformed catalog entry never becomes a valid choice.
  const levels = picker.cleanEffortLevels(["high max", "high", "x!"]);
  assert.equal(agents.validateAgentConfigInput({...base, reasoningEffort: "high max", effortLevels: levels}).length, 1);
  assert.deepEqual(agents.validateAgentConfigInput({...base, reasoningEffort: "high", effortLevels: levels}), []);
  assert.equal(agents.validateAgentConfigInput({...base, reasoningEffort: "x!", effortLevels: levels}).length, 1);
  assert.equal(agents.validateAgentConfigInput({...base, reasoningEffort: "x!"}).length, 1);
  // A caller that skips cleaning cannot get a malformed tier through either.
  assert.equal(agents.validateAgentConfigInput({...base, reasoningEffort: "high max", effortLevels: ["high max", "high"]}).length, 1);
  assert.equal(agents.validateAgentConfigInput({...base, reasoningEffort: "x!", effortLevels: ["x!"]}).length, 1);
  assert.deepEqual(agents.validateAgentConfigInput({...base, reasoningEffort: "high", effortLevels: ["high max", "high"]}), []);
});

test("M5: the model edit dialog lists the model's declared tiers only, keeping a stored valid default", () => {
  const generic = ["low", "medium", "high", "xhigh", "max"];
  assert.deepEqual(picker.modelEditEffortOptions(generic, ["high", "persistent"], ""), ["high", "persistent"]);
  assert.deepEqual(picker.modelEditEffortOptions(generic, ["high", "persistent"], "medium"), ["high", "persistent", "medium"]);
  assert.deepEqual(picker.modelEditEffortOptions(generic, [], "ultra"), [...generic, "ultra"]);
  assert.deepEqual(picker.modelEditEffortOptions(generic, undefined, "bad value"), generic);
});

test("M2: an invalidated resource is not restored by a read started before the invalidation", async () => {
  const states = {accounts: {loading: false, loaded: false, error: "", updatedAt: 0}};
  const requests = new Map();
  const load = helpers.createResourceLoader({states, requests});
  let version = 1;
  const releases = [];
  const reads = [];
  let value = "";
  // Like main.ts's account actions: write only while the read is current.
  const action = isCurrent => {
    const seen = version;
    reads.push(seen);
    return new Promise(resolve => releases.push(() => { if (isCurrent()) value = `v${seen}`; resolve(); }));
  };
  const old = load("accounts", false, action);
  // The refresh finishes on another view: the list is invalidated, not reloaded.
  version = 2;
  load.invalidate("accounts");
  releases.shift()();
  await old;
  assert.equal(states.accounts.loaded, false, "a pre-invalidation read marked the stale list loaded");
  assert.equal(value, "", "a pre-invalidation read wrote its stale data");
  // The next consumer reads again instead of trusting the stale data.
  const fresh = load("accounts", false, action);
  assert.deepEqual(reads, [1, 2]);
  releases.shift()();
  await fresh;
  assert.equal(value, "v2");
  assert.equal(states.accounts.loaded, true);

  // Invalidated while the old read is still in flight: a new caller waits for
  // a read started after the invalidation instead of sharing the old one.
  const inflight = load("accounts", true, action);
  version = 3;
  load.invalidate("accounts");
  const waiting = load("accounts", false, action);
  assert.notEqual(waiting, inflight);
  releases.shift()();
  await inflight;
  assert.equal(states.accounts.loaded, false);
  assert.equal(value, "v2", "the read in flight at the invalidation overwrote the cache");
  await new Promise(resolve => setTimeout(resolve, 0));
  assert.deepEqual(reads, [1, 2, 2, 3]);
  releases.shift()();
  await waiting;
  assert.equal(value, "v3");
  assert.equal(states.accounts.loaded, true);
});

test("M1: stale auto-refresh runs one batch, backs off failed accounts and still publishes the others", async () => {
  let clock = 1_000_000;
  const refresher = accountsModule.createStaleCodexRefresher(60_000, () => clock);
  const old = new Date(0).toISOString();
  const accounts = ["bad", "good"].map(id => ({id, label: id, credential_configured: true, usage_updated_at: old, models_updated_at: old}));
  const posts = [];
  let changed = 0;
  let release;
  const deps = {
    refresh: async id => {
      posts.push(id);
      if (id === "bad") throw new Error("凭据无效");
      await new Promise(resolve => { release = resolve; });
      return true;
    },
    onChanged: async () => { changed++; },
  };
  const batch = refresher.run(accounts, deps);
  assert.ok(batch);
  await new Promise(resolve => setTimeout(resolve, 0));
  // The page re-renders while the batch runs: no second batch starts.
  assert.equal(refresher.run(accounts, deps), null);
  release();
  await assert.rejects(batch, /凭据无效/);
  assert.deepEqual(posts, ["bad", "good"]);
  assert.equal(changed, 1, "the good account's models were not published");
  // Re-binding right after (onChanged re-renders) does not POST again.
  assert.equal(refresher.run(accounts, deps), null);
  clock += 59_999;
  assert.equal(refresher.run(accounts, deps), null);
  assert.deepEqual(posts, ["bad", "good"]);
  // After the back-off window the account is tried once more.
  clock += 1;
  const retry = refresher.run([accounts[0]], deps);
  await assert.rejects(retry, /凭据无效/);
  assert.deepEqual(posts, ["bad", "good", "bad"]);
  assert.equal(changed, 1, "a batch where every account failed still reloaded the lists");
  // A refresh skipped because a manual refresh holds the account resolves
  // false and does not count: a batch of one failure plus one skip publishes
  // nothing.
  clock += 60_000;
  const skipped = refresher.run(accounts, {...deps, refresh: async id => {
    posts.push(id);
    if (id === "bad") throw new Error("凭据无效");
    return false;
  }});
  await assert.rejects(skipped, /凭据无效/);
  assert.deepEqual(posts, ["bad", "good", "bad", "bad", "good"]);
  assert.equal(changed, 1, "a skipped refresh was counted as a success");
  // Fresh accounts are not refreshed at all.
  const fresh = {id: "fresh", credential_configured: true, usage_updated_at: new Date(clock).toISOString(), models_updated_at: new Date(clock).toISOString()};
  assert.deepEqual(accountsModule.staleCodexAccounts([fresh], clock), []);
});

test("M2: an account change invalidates every account list before reloading the current view", async () => {
  const source = await readFile(resolve(root, "build", "app.js"), "utf8");
  const body = source.slice(source.indexOf("async function accountsChanged"));
  assert.match(body, /^async function accountsChanged\(\)\s*\{(?:\s*\/\/[^\n]*)*\s*for \(const key of ACCOUNT_RESOURCES\)\s*loadResource\.invalidate\(key\);\s*await loadAll\(\);/);
  // Every account list action checks isCurrent() before it writes state.
  for (const key of ["models", "accounts", "agy-accounts"]) {
    const start = source.search(new RegExp(`loadResource\\("${key}", force, async \\(?current\\)?\\s*=>`));
    assert.ok(start > 0, `${key} action does not take isCurrent`);
    const action = source.slice(start, source.indexOf("}));", start));
    assert.match(action, /await [\s\S]*current\(\)/, `${key} writes before checking isCurrent`);
  }
  // Claude has a second reader (the Claude panel's refresh): both use the one
  // guarded list read, and nothing else writes state.claudeAccounts.
  const claudeReader = source.slice(source.indexOf("async function loadClaudeAccountList"));
  assert.match(claudeReader, /^async function loadClaudeAccountList\(current\)\s*\{\s*const accounts = \(await api\.claudeAccounts\(true\)\)\.accounts \|\| \[\];\s*if \(current\(\)\) state\.claudeAccounts = accounts;/);
  assert.equal(source.match(/loadResource\("claude-accounts", (?:force|true), loadClaudeAccountList\)/g)?.length, 2);
  assert.equal(source.match(/state\.claudeAccounts = /g)?.length, 1);
});

test("M3: only the newest pet settings open may mount and render", async () => {
  const source = await readFile(resolve(root, "build", "assistant.js"), "utf8");
  const body = source.slice(source.indexOf("async function showPetSettings"), source.indexOf("function mountPetInspectionSettings"));
  assert.match(body, /const open = \+\+petSettingsOpens;\s*const current = \(\)\s*=>\s*open === petSettingsOpens;/);
  // Every await is followed by a check before the panel is mounted or rendered.
  assert.match(body, /await refreshAssistant\(\);\s*\}\s*if \(!view \|\| !current\(\)\) return;/);
  assert.match(body, /\]\);\s*if \(!current\(\)\) return;\s*mountPetInspectionSettings\(\);/);
  assert.match(body, /const mountInline = \(\)\s*=>\s*\{\s*if \(!current\(\)\) return;/);
});
