import test from "node:test";
import assert from "node:assert/strict";
import {readFile} from "node:fs/promises";
import {isSettingsView, settingsLayout, settingsSections, recoveryFile} from "../build/settings_nav.js";
import {renderSyncSettings} from "../build/sync_settings.js";
import {renderPromptAdmin} from "../build/prompt_admin.js";
import {renderProxySettings} from "../build/proxy_settings.js";
import {renderMCPPage, renderMCPRow} from "../build/mcp_page.js";

const source = name => readFile(new URL(`../build/${name}`, import.meta.url), "utf8");
const version = (await source("settings_nav.js")).match(/i18n\.js(\?v=\w+)/)[1];
const {applyLocale} = await import(`../build/i18n.js${version}`);
const status = {syncError: false, conflicts: 3, proxyEnabled: true};

test("each settings view links to every sibling, with one current page and status badges", () => {
  for (const [id] of settingsSections) {
    assert.ok(isSettingsView(id));
    const html = settingsLayout(id, "content", status);
    assert.equal(html.match(/aria-current="page"/g).length, 1);
    assert.match(html, new RegExp(`data-view="${id}" aria-current="page"`));
    assert.deepEqual([...html.matchAll(/data-view="([^"]+)"/g)].map(m => m[1]), settingsSections.map(([view]) => view));
    assert.match(html, /3 项冲突/);
    assert.doesNotMatch(html, /Origin|data-view="vault"|settings-wide/);
    assert.equal(settingsSections.length, 8);
    assert.match(html, /已启用/);
  }
  assert.equal(isSettingsView("tasks"), false);
  assert.match(settingsLayout("sync", "", {...status, syncError: true}), /失败/);
});

test("legacy hashes, gear, search, onboarding and vault CTA use the same view router", async () => {
  const app = await source("app.js");
  for (const id of ["advanced", "other", "prompts", "proxy", "sync", "data", "mcp"]) assert.ok(isSettingsView(id));
  assert.match(app, /function viewFromName[\s\S]*?if \(isSettingsView\(value\)\) return value/);
  assert.match(app, /id="advanced-settings"[^>]+data-view="advanced"/);
  assert.match(app, /page\("advanced", t\("nav.advancedSettings"\)/);
  assert.match(app, /data-onboarding-return/);
  assert.match(app, /if \(value === "vault"\) return "knowledge"/);
  assert.match(app, /savedNavigation.view === "vault"/);
  assert.match(app, /module\.openSettingsDialog\(\)/);
  assert.match(app, /isSettingsView\(nextView\)\) window.scrollTo\(0, 0\)/);
  assert.match(app, /if \(view === "data"\) jobs.push\(loadDataInventory\(force\), loadDatabaseStats\(force\)\)/);
});

test("recovery uses the host's data directory with Windows or Unix separators", () => {
  assert.equal(recoveryFile("E:\\AHA data\\"), "E:\\AHA data\\setup-token");
  assert.equal(recoveryFile("/mnt/app"), "/mnt/app/setup-token");
  assert.equal(recoveryFile(""), "setup-token");
});

test("completed sync detail is a status, only failures render an alert", () => {
  const run = {phase: "complete", detail: "本轮同步完成，下轮继续扫描本地变更"};
  const render = (last_error, progress = run) => renderSyncSettings(
    {endpoint: "https://example.com", enabled: true, token_configured: true},
    {last_error, last_push_at: "2026-11-01T00:00:00Z"}, 0, [], progress);
  assert.match(render(""), /sync-status-pill ok/);
  assert.match(render(""), /sync-completion" role="status".*本轮同步完成/);
  assert.doesNotMatch(render(""), /sync-error-hint/);
  for (const html of [render("timeout"), render("", {phase: "failed", error: "timeout"})]) {
    assert.match(html, /sync-error-hint" role="alert"/);
    assert.doesNotMatch(html, /sync-completion/);
  }
});

test("off hides external fields and empty test output but retains real proxy errors", async () => {
  const html = renderProxySettings({mode: "off"}, {profiles: []});
  assert.match(html, /proxy-mode-fields hidden/);
  assert.match(html, /id="proxy-test-status" class="detect-status"><\/div>/);
  assert.match(renderProxySettings({mode: "off"}, {last_error: "offline"}), /detect-status bad">offline/);
  const css = await source("styles.css");
  assert.match(css, /\.proxy-settings-body \.detect-status:empty\s*\{\s*display: none/);
  assert.match(css, /\.proxy-mode-fields.hidden\s*\{\s*display: none/);
});

test("localized prompt labels match in both panes and MCP groups keep custom names intact", () => {
  const builtin = {id: "mcp_channel", name: "渠道（内置）", builtin: true, transport: "builtin"};
  const user = {id: "user", name: "User (builtin)", transport: "stdio"};
  for (const [locale, required, label, external] of [["zh-CN", "必需", "内置", "外部 MCP"], ["en-US", "Required", "Built-in", "External MCP"]]) {
    applyLocale(locale);
    const html = renderPromptAdmin({loaded: true, templates: [{id: "context.mail", name: "Mail", layer: "context", source: "builtin", required: true, content: "Hello"}]});
    assert.equal(html.split(`>${required}<`).length - 1, 2);
    assert.doesNotMatch(html, /旧模板 ID|>required<|>REQUIRED</);
    const row = renderMCPRow(builtin);
    assert.equal(row.split(label).length - 1, 1);
    assert.doesNotMatch(row, /（内置）|data-mcp-delete/);
    const groups = renderMCPPage([user, builtin]);
    assert.ok(groups.includes(external));
    assert.match(groups, /User \(builtin\)/);
    assert.ok(groups.indexOf('data-mcp-row="mcp_channel"') < groups.indexOf('data-mcp-row="user"'));
  }
  applyLocale("zh-CN");
});

test("proxy off hides both conditional controls and preserves the bypass list", () => {
  for (const mode of ["off", "external", "managed_hysteria2"]) {
    const html = renderProxySettings({mode, no_proxy: "localhost"}, {profiles: []});
    assert.equal(html.match(/data-proxy-enabled hidden/g)?.length || 0, mode === "off" ? 2 : 0);
    assert.match(html, /id="proxy-bypass" value="localhost"/);
    assert.match(html, /id="test-proxy" data-proxy-enabled/);
    assert.match(html, /class="primary" type="submit"/);
  }
});

test("the sync summary is permanent, the conflict card only appears for actionable items", () => {
  const render = conflicts => renderSyncSettings({device_id: "d"}, {}, 0, conflicts, {running: false});
  const clean = render([]);
  assert.match(clean, /sync-summary-grid[\s\S]*待处理冲突<\/small><strong>0/);
  assert.doesNotMatch(clean, /class="panel sync-conflicts"|当前没有同步冲突/);
  assert.match(clean, /sync-connection-fields[\s\S]*name="endpoint"[\s\S]*name="interval_seconds"[\s\S]*name="device_name"[\s\S]*value="d" readonly/);
  const pending = render([{id: "conflict-1", object_type: "project", object_id: "p1"}]);
  assert.match(pending, /class="panel sync-conflicts"/);
  assert.match(pending, /data-sync-conflict="conflict-1"/);
});
