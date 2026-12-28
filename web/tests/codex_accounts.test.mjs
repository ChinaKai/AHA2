import test from "node:test";
import assert from "node:assert/strict";
import {readFile} from "node:fs/promises";
import {bindCodexAccounts, formatCodexImportSummary, renderCodexAccounts} from "../build/codex_accounts.js";

const moduleURL = new URL("../build/codex_accounts.js", import.meta.url);
const source = await readFile(moduleURL, "utf8");
const {applyLocale} = await import(new URL(source.match(/from "(\.\/i18n\.js[^"]*)"/)[1], moduleURL));

test("Codex JSON import displays bilingual counts and known row reasons only", () => {
  const result = {
    imported: 1,
    updated: 1,
    failed: 4,
    results: [
      {index: 1, status: "imported", warning: "invalid_expired"},
      {index: 2, status: "updated"},
      {index: 3, status: "failed", reason: "missing_refresh_token", email: "test-payload-marker"},
      {index: 4, status: "failed", reason: "test-payload-marker"},
      {index: 5, status: "failed", reason: "invalid_type"},
      {index: 6, status: "failed", reason: "missing_account_id"},
    ],
  };
  applyLocale("zh-CN");
  assert.equal(formatCodexImportSummary(result),
    "新增 1 个，更新 1 个，失败 4 个。 第 3 项：缺少 refresh_token。 第 4 项：导入失败。 第 5 项：type 必须为 codex。 第 1 项：expired 时间格式无效，账号已保存。");
  assert.match(renderCodexAccounts([]), /accept="\.json,application\/json" hidden/);
  assert.match(renderCodexAccounts([]), /导入 JSON 文件/);

  try {
    applyLocale("en-US");
    assert.equal(formatCodexImportSummary(result),
      "1 added, 1 updated, 4 failed. Entry 3: Missing refresh_token. Entry 4: Import failed. Entry 5: type must be codex. Entry 1: Invalid expired timestamp. The account was saved.");
    assert.match(renderCodexAccounts([]), /Import JSON file/);
  } finally {
    applyLocale("zh-CN");
  }
});

test("Codex import summary surfaces validation failures and unverified warnings", () => {
  const result = {
    imported: 1,
    updated: 0,
    failed: 3,
    results: [
      {index: 1, status: "failed", reason: "unverified"},
      {index: 2, status: "failed", reason: "invalid_refresh_token"},
      {index: 3, status: "failed", reason: "refresh_failed"},
      {index: 4, status: "imported", warning: "unverified"},
    ],
  };
  try {
    applyLocale("zh-CN");
    assert.equal(formatCodexImportSummary(result),
      "新增 1 个，更新 0 个，失败 3 个。 第 1 项：未覆盖，原凭据保留，可稍后重试。 第 2 项：账号的 refresh_token 已被来源端刷新或失效，未导入。 第 3 项：凭据刷新失败，未导入。 第 4 项：已导入，但尚未验证。");
    assert.match(renderCodexAccounts([]), /单次会话快照/);
    applyLocale("en-US");
    assert.equal(formatCodexImportSummary(result),
      "1 added, 0 updated, 3 failed. Entry 1: Not overwritten; the original credentials are kept. Try again later. Entry 2: The refresh_token was already rotated or rejected by its source; nothing was imported. Entry 3: Credentials could not be refreshed; nothing was imported. Entry 4: Imported, but not yet verified.");
    assert.match(renderCodexAccounts([]), /single-session snapshots/);
  } finally {
    applyLocale("zh-CN");
  }
});

test("Codex import summary explains non-overwrite outcomes and generic warnings", () => {
  const result = {
    imported: 0,
    updated: 0,
    failed: 3,
    results: [
      {index: 1, status: "failed", reason: "already_present"},
      {index: 2, status: "failed", reason: "identity_mismatch"},
      {index: 3, status: "failed", reason: "duplicate"},
      {index: 4, status: "imported", warning: "unknown_warning"},
    ],
  };
  try {
    applyLocale("zh-CN");
    assert.equal(formatCodexImportSummary(result),
      "新增 0 个，更新 0 个，失败 3 个。 第 1 项：已有账号凭据仍可用，未覆盖。 第 2 项：刷新后的账号身份与导入条目不一致，未覆盖。 第 3 项：同一批导入中重复的账号或 refresh_token，已跳过。 第 4 项：有警告，详情见条目。");
    applyLocale("en-US");
    assert.equal(formatCodexImportSummary(result),
      "0 added, 0 updated, 3 failed. Entry 1: The existing account credentials still work; nothing was overwritten. Entry 2: The refreshed account identity does not match the imported entry; nothing was overwritten. Entry 3: Duplicate account or refresh_token in the same import; skipped. Entry 4: Warning; see the entry for details.");
  } finally {
    applyLocale("zh-CN");
  }
});

test("A missing Codex credential is shown even with a cached plan and cannot refresh", () => {
  const accounts = [
    {id: "broken", label: "Broken", credential_configured: false, plan_type: "plus"},
    {id: "healthy", label: "Healthy", credential_configured: true, plan_type: "pro"},
  ];
  try {
    applyLocale("en-US");
    const html = renderCodexAccounts(accounts);
    assert.match(html, /class="status warn">Credential missing</);
    assert.match(html, /data-refresh-codex-account="broken"[^>]* disabled>/);
    assert.match(html, /class="status good">pro</);
    assert.doesNotMatch(html, /data-refresh-codex-account="healthy"[^>]* disabled>/);
  } finally {
    applyLocale("zh-CN");
  }
});

const quotaAccount = {
  id: "quota", label: "Test", credential_configured: true,
  usage_updated_at: "2026-12-01T10:00:00Z",
  usage: {rate_limits: [{id: "codex", primary_window: {used_percent: 31, limit_window_seconds: 604800}}]},
};

test("Codex combines repeated failures, keeps cached quota and never renders remote text", () => {
  applyLocale("zh-CN");
  const raw = 'Get "https://private-marker": dial tcp [2001:db8::1]:443: connectex: i/o timeout';
  const card = (usage_error, models_error) => renderCodexAccounts([{...quotaAccount, usage_error, models_error}]).split("</article>")[0];
  const both = card(raw, raw + " stack trace");
  assert.equal(both.match(/刷新超时，请稍后重试/g)?.length, 1);
  assert.match(both, /周额度[\s\S]*69% 剩余[\s\S]*缓存/);
  assert.doesNotMatch(both, /private-marker|2001:|connectex|stack|额度更新于|https:/);
  assert.match(card("auth"), /额度刷新失败，登录已失效/);
  assert.match(card("", "rate_limit"), /模型目录刷新受限/);
  assert.doesNotMatch(card("", "timeout"), /缓存/);
  assert.match(card("network", "HTTP 403: private-marker"), /额度刷新失败，网络连接异常.*模型目录刷新失败，访问被拒绝/);
  assert.doesNotMatch(card("private-marker", "unknown stack"), /private-marker|stack/);
  assert.match(card(), /额度更新于/);
  assert.doesNotMatch(card(), /缓存|codex-account-error/);
  try {
    applyLocale("en-US");
    assert.match(card("timeout", "timeout"), /Showing cached quota.*Refresh timed out/);
    assert.match(card("", "auth"), /Model catalog refresh failed. Sign in again/);
  } finally { applyLocale("zh-CN"); }
});

test("manual Codex refresh uses safe account reasons for warnings and rejected requests", async t => {
  const old = globalThis.document;
  t.after(() => { globalThis.document = old; });
  let click, resolve, reply;
  const button = {dataset: {refreshCodexAccount: quotaAccount.id}, addEventListener: (_, cb) => { click = cb; },
    innerHTML: "", getAttribute() {}, setAttribute() {}, removeAttribute(name) { if (name === "disabled") resolve(); }};
  globalThis.document = {querySelector: () => null,
    querySelectorAll: selector => selector === "[data-refresh-codex-account]" ? [button] : []};
  t.mock.method(globalThis, "fetch", async () => reply);
  const messages = [];
  bindCodexAccounts({accounts: [], onChanged: async () => {}, setMessage: (...args) => messages.push(args)});
  for (reply of [
    Response.json({account: {...quotaAccount, usage_error: "timeout", models_error: "timeout"}, warnings: ["private-marker"]}),
    Response.json({error: "bad", message: "private-marker"}, {status: 502}),
    Response.json({account: quotaAccount}),
  ]) {
    await new Promise(done => { resolve = done; click(); });
  }
  assert.deepEqual(messages, [["error", "刷新超时，请稍后重试"], ["error", "刷新失败，请稍后重试"], ["notice", "账号额度和模型目录已刷新"]]);
});

test("manual and stale Codex refresh both ignore an expired host login for a configured account", async t => {
  const original = globalThis.document;
  t.after(() => { globalThis.document = original; });
  const account = {...quotaAccount, id: "managed-with-expired-host", credential_configured: true, local_login: true,
    usage_updated_at: "2000-01-01T00:00:00Z", models_updated_at: "2000-01-01T00:00:00Z"};
  let click;
  const button = {dataset: {refreshCodexAccount: account.id}, addEventListener: (_, cb) => { click = cb; },
    innerHTML: "", getAttribute() {}, setAttribute() {}, removeAttribute() {}};
  globalThis.document = {querySelector: () => null, querySelectorAll: s => s === "[data-refresh-codex-account]" ? [button] : []};
  const calls = [];
  t.mock.method(globalThis, "fetch", async (path, init) => {
    calls.push([path, init.method, init.headers.get("X-AHA-Local-Login")]);
    return Response.json({account});
  });
  let changed = Promise.withResolvers();
  bindCodexAccounts({accounts: [account], onChanged: async () => changed.resolve(), setMessage: () => {}});
  await changed.promise;
  changed = Promise.withResolvers();
  click();
  await changed.promise;
  assert.deepEqual(calls, Array(2).fill([`/api/v1/codex-accounts/${account.id}/refresh`, "POST", null]));
});

test("Codex timestamp hints follow visible quota rows across empty, unrelated, and 0% remaining windows", () => {
  const card = account => renderCodexAccounts([account]).split("</article>")[0];
  for (const [locale, never, unavailable, lastChecked, refreshUpdated, zeroLeft] of [
    ["zh-CN", /尚未更新额度/, /暂不可用/, /上次更新/, /额度更新于/, /0% 剩余/],
    ["en-US", /Quota not checked yet/, /Unavailable/, /Last updated/, /Quota updated/, /0% left/],
  ]) {
    applyLocale(locale);
    try {
      // Case 1: empty rate_limits array -> no visible rows, no stale timestamp hint.
      const emptyLimits = card({...quotaAccount, usage: {rate_limits: []}});
      assert.doesNotMatch(emptyLimits, never);
      assert.match(emptyLimits, unavailable);
      assert.doesNotMatch(emptyLimits, lastChecked);
      assert.doesNotMatch(emptyLimits, refreshUpdated);

      // Case 2: only non-codex rate limits -> no visible rows, no stale timestamp hint.
      const unrelatedOnly = card({
        ...quotaAccount,
        usage: {rate_limits: [{id: "other", primary_window: {used_percent: 25, limit_window_seconds: 18000}}]},
      });
      assert.doesNotMatch(unrelatedOnly, never);
      assert.match(unrelatedOnly, unavailable);
      assert.doesNotMatch(unrelatedOnly, lastChecked);
      assert.doesNotMatch(unrelatedOnly, refreshUpdated);

      // Case 3: valid codex window with 0% remaining -> keeps quota row and timestamp hints.
      const zeroRemaining = card({
        ...quotaAccount,
        usage: {rate_limits: [{id: "codex", primary_window: {used_percent: 100, limit_window_seconds: 18000}}]},
      });
      assert.match(zeroRemaining, zeroLeft);
      assert.match(zeroRemaining, lastChecked);
      assert.match(zeroRemaining, refreshUpdated);

      // Unchecked account without usage_updated_at still claims never checked.
      const fresh = card({...quotaAccount, usage: undefined, usage_updated_at: ""});
      assert.match(fresh, never);
      assert.doesNotMatch(fresh, lastChecked);
      assert.doesNotMatch(fresh, refreshUpdated);
    } finally { applyLocale("zh-CN"); }
  }
});
