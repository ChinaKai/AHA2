import test from "node:test";
import assert from "node:assert/strict";
import {readFile} from "node:fs/promises";
import {formatCodexImportSummary, renderCodexAccounts} from "../build/codex_accounts.js";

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
