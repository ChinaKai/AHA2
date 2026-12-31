import test from "node:test";
import assert from "node:assert/strict";
import {readFile} from "node:fs/promises";
import * as vault from "../build/knowledge_vault.js";
import {newVaultSetup, performVaultSetup, vaultActions, vaultIssues, vaultSetupHTML} from "../build/knowledge_vault_settings.js";

const source = await readFile(new URL("../build/knowledge_vault_settings.js", import.meta.url), "utf8");
const version = source.match(/api\.js(\?v=[a-f0-9]{12})/)[1];
const {api} = await import(`../build/api.js${version}`);
const {applyLocale} = await import(`../build/i18n.js${version}`);

const ready = {
  enabled: true, configured: true, vault_initialized: true, vault_ready: true,
  index_ready: true, vault_path: "/srv/vault", index_path: "/srv/index.db", entry_count: 42,
  legacy: {entries: 10, skills: 2, skill_packages: 1},
  readiness: {status: "ready", can_enable: true, rollback_allowed: false, checks: []},
};
const empty = {
  ...ready, vault_initialized: false, vault_ready: false, index_ready: false, entry_count: 0,
  legacy: {entries: 0, skills: 0, skill_packages: 0},
  readiness: {status: "needs_rebuild", can_enable: false, checks: []},
};
const upgrade = {
  ...empty, enabled: false, legacy: ready.legacy,
  readiness: {status: "needs_migration", can_enable: false, checks: [{id: "migration", status: "fail"}]},
};

function dialog(settings, patch = {}) {
  vault.__resetKnowledgeVaultStateForTest();
  vault.__setKnowledgeVaultStateForTest({initialized: true, loading: "ready", settingsState: "ready", settings, ...patch});
  return vault.renderKnowledgeVaultPage({render() {}, setMessage() {}}).split('<dialog id="kv-settings-dialog"')[1].split("</dialog>")[0];
}

test("an enabled and locked vault has no switch, legacy card or destructive import", () => {
  const html = dialog(ready);
  assert.doesNotMatch(html, /导入已有知识库|knowledge-vault-import|kv-storage"/);
  assert.match(dialog({...ready, entry_count: 0}), /当前目录已有知识库/);
  assert.doesNotMatch(html, /knowledge-vault-(enabled|legacy)|data-vault-action|旧库保留|已锁定/);
  assert.match(html, /kv-git/);
  assert.match(html, /kv-autosync/);
  assert.match(html, /\/srv\/index\.db/);
  assert.match(html, /索引条数<\/dt><dd[^>]*>42/);
});

test("only a server-approved initial scaffold can be replaced", () => {
  const html = dialog({...ready, can_import_over_bootstrap: true});
  assert.match(html, /id="knowledge-vault-import"/);
  assert.match(html, /保留原目录的备份/);
  assert.doesNotMatch(html, /id="knowledge-vault-(init|migrate|enable)"/);
  assert.equal(vaultActions({...ready, entry_count: 0}).import, false);
});

test("a fresh directory offers samples and import inside the blocked dialog", () => {
  const html = dialog(empty, {blocked: true, blockedStatus: "needs_rebuild"});
  assert.match(html, /id="knowledge-vault-init"/);
  assert.match(html, /id="knowledge-vault-import"/);
  assert.doesNotMatch(html, /data-vault-action="migrate"|id="kv-git-init"/);
});

test("migration is restricted to the blocked upgrade, even with retained legacy entries", () => {
  const html = dialog(upgrade, {blocked: true, blockedStatus: "needs_migration"});
  assert.match(html, /data-vault-action="migrate"/);
  assert.match(html, /data-vault-action="import"/);
  assert.doesNotMatch(html, /data-vault-action="(init|enable)"/);
  assert.equal(vaultActions({...upgrade, enabled: true}).migrate, false);
  assert.equal(vaultActions({...empty, legacy: {skill_packages: 2}}).init, false);
});

test("an existing disabled vault can be re-enabled only when ready", () => {
  assert.match(dialog({...ready, enabled: false}, {blocked: true}), /id="knowledge-vault-enable"/);
  assert.equal(vaultActions({...empty, enabled: false}).enable, false);
});

test("the import form preserves a draft through renders, escapes text and disables writes when busy", () => {
  const draft = {...newVaultSetup(), kind: "git", open: true, path: '"/><script>', remote: "git@example.test:a/b", branch: "main"};
  const html = vaultSetupHTML(empty, draft, true);
  assert.match(html, /class="knowledge-vault-import" open/);
  assert.match(html, /value="git" checked/);
  assert.match(html, /data-import-kind="local" hidden/);
  assert.match(html, /data-import-kind="git">/);
  assert.match(html, /value="main"/);
  assert.match(html, /<fieldset disabled/);
  assert.match(html, /&quot;\/&gt;&lt;script&gt;/);
  assert.doesNotMatch(html, /<script>/);
});

test("health keeps simultaneous issues even in the presence of legacy data", () => {
  const settings = {...ready, entry_count: 0, index_warnings: 2,
    readiness: {status: "degraded", unbound_projects: ["p1"], checks: [
      {id: "index_schema", status: "ok"}, {id: "index_entries", status: "warn"},
      {id: "manifest_binding", status: "warn"}, {id: "index_warnings", status: "warn"},
    ]}};
  assert.equal(vaultIssues(settings).length, 3);
  const html = dialog(settings);
  for (const pattern of [/索引为空/g, /2 条索引警告/g, /1 个项目未绑定/g]) assert.equal(html.match(pattern)?.length, 1);
  assert.doesNotMatch(html, /其余通过/);
});

test("missing checks, backend messages and paths are escaped once", () => {
  const html = dialog({...ready, vault_path: "<vault>", index_path: "<index>", readiness: {
    status: "error", missing: ["<unknown>"], checks: [{id: "future", status: "warn", message: "<warning>"}],
  }});
  for (const text of ["vault", "index", "unknown", "warning"]) assert.ok(html.includes(`&lt;${text}&gt;`));
  assert.doesNotMatch(html, /&amp;lt;|<warning>/);
  assert.match(dialog({...ready, readiness: {status: "degraded", message: "<detail>"}}), /&lt;detail&gt;/);
});

test("English copy covers actions, import fields, diagnostics and a non-empty destination", () => {
  applyLocale("en-US");
  try {
    for (const settings of [empty, upgrade, ready, {...ready, can_import_over_bootstrap: true}]) {
      const html = vaultSetupHTML(settings, newVaultSetup(), false);
      if (settings === ready) assert.equal(html, "");
      else assert.match(html, /Import an existing vault/);
      assert.doesNotMatch(html, /\p{Script=Han}|kvs\./u);
    }
    assert.match(dialog(empty), /Initialize sample vault/);
    assert.match(dialog(upgrade), /Migrate and verify legacy knowledge/);
    assert.match(dialog(ready), /Index path/);
  } finally { applyLocale("zh-CN"); }
});

function harness(t) {
  const previous = globalThis.window;
  const confirmations = [];
  globalThis.window = {confirm: message => { confirmations.push(message); return true; }};
  t.after(() => { if (previous === undefined) delete globalThis.window; else globalThis.window = previous; });
  const requests = [];
  t.mock.method(api, "request", async (path, options) => {
    requests.push({path, method: options.method, body: options.body && JSON.parse(options.body)});
    return {settings: ready, samples: 4, migration: {verified_entries: 10, verified_skills: 2, backup_path: "/backup", warnings: ["note"]},
      import: {indexed_entries: 42, project_count: 1, unbound_projects: ["p1"]}};
  });
  return {requests, confirmations};
}

test("only the selected import source is submitted, with the optional branch", async t => {
  const {requests, confirmations} = harness(t);
  const draft = {...newVaultSetup(), path: " /srv/test ", remote: " git@example.test:a/b ", branch: " docs "};
  const result = await performVaultSetup(empty, draft, "import", () => {});
  assert.match(result, /42 条索引.*1 个项目未绑定/);
  draft.kind = "git";
  await performVaultSetup({...ready, can_import_over_bootstrap: true}, draft, "import", () => {});
  assert.deepEqual(requests.map(r => r.body), [{kind: "local", path: "/srv/test"}, {kind: "git", remote: "git@example.test:a/b", branch: "docs"}]);
  assert.ok(requests.every(r => r.path === "/api/v1/settings/knowledge-vault/import" && r.method === "POST"));
  assert.match(confirmations[1], /备份并替换/);
});

test("missing source, canceled confirmation and unavailable operations cause no writes", async t => {
  const {requests} = harness(t);
  for (const kind of ["local", "git"]) {
    const draft = {...newVaultSetup(), kind};
    await performVaultSetup(empty, draft, "import", () => {});
    assert.match(draft.error, /请填写/);
  }
  for (const action of ["import", "enable", "init", "migrate"]) {
    await performVaultSetup(ready, newVaultSetup(), action, () => {});
  }
  window.confirm = () => false;
  await performVaultSetup(empty, newVaultSetup(), "init", () => {});
  await performVaultSetup(upgrade, newVaultSetup(), "migrate", () => {});
  assert.deepEqual(requests, []);
});

test("initialization and migration retain backup, warning and sample feedback", async t => {
  const {requests, confirmations} = harness(t);
  const draft = newVaultSetup();
  const init = await performVaultSetup(empty, draft, "init", () => {});
  assert.match(init, /4 个示例文档/);
  assert.deepEqual(requests[0].body, {samples: true});
  const migrated = await performVaultSetup(upgrade, draft, "migrate", () => {});
  assert.match(confirmations[1], /10 条知识和 2 个技能/);
  assert.match(migrated, /\/backup.*1 条警告/);
  assert.equal(requests[1].path, "/api/v1/settings/knowledge-vault/migrate");
  await performVaultSetup({...ready, enabled: false}, draft, "enable", () => {});
  assert.deepEqual(requests[2].body, {enabled: true});
});

test("failed requests keep the draft available for retry and cannot be submitted twice", async t => {
  const {requests} = harness(t);
  const draft = {...newVaultSetup(), path: "/srv/existing"};
  const pending = Promise.withResolvers();
  api.request.mock.mockImplementationOnce(() => pending.promise);
  const attempt = performVaultSetup(empty, draft, "import", () => {});
  await performVaultSetup(empty, draft, "import", () => {});
  assert.equal(api.request.mock.callCount(), 1);
  pending.reject(new Error("read failed <reason>"));
  await attempt;
  assert.equal(draft.busy, "");
  assert.match(vaultSetupHTML(empty, draft, false), /read failed &lt;reason&gt;/);
  await performVaultSetup(empty, draft, "import", () => {});
  assert.equal(requests[0].body.path, "/srv/existing");
});
