import test from "node:test";
import assert from "node:assert/strict";
import {readFile} from "node:fs/promises";
import {isSettingsView, settingsLayout, settingsSections, recoveryFile} from "../build/settings_nav.js";
import {renderSyncSettings, schedulePayload, syncSettingsPayload} from "../build/sync_settings.js";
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
    {endpoint: "https://example.com", enabled: true, token_configured: true, device_id: "d"},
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
  assert.match(clean, /sync-connection-fields[\s\S]*name="endpoint"[\s\S]*name="interval_seconds"[\s\S]*name="device_name"/);
  assert.doesNotMatch(clean, /value="d" readonly|name="device_id"/);
  const pending = render([{id: "conflict-1", object_type: "project", object_id: "p1"}]);
  assert.match(pending, /class="panel sync-conflicts"/);
  assert.match(pending, /data-sync-conflict="conflict-1"/);
});

const connection = {enabled: true, endpoint: "https://sync.example.test", device_id: "device-123",
  device_name: "Desktop", interval_seconds: 600, token_configured: true, passphrase_configured: true};
const syncHTML = (settings, ready = true) => renderSyncSettings(settings, {cursor: "internal-marker"}, 0, [], {running: false}, ready);

test("scheduled sync sends only the saved public connection fields, and the form preserves enabled", () => {
  const fields = new FormData();
  fields.set("endpoint", "https://edited.example.test");
  for (const enabled of [false, true]) {
    const settings = {...connection, enabled};
    assert.deepEqual(schedulePayload(settings), {enabled: !enabled, endpoint: connection.endpoint,
      device_id: "device-123", device_name: "Desktop", interval_seconds: 600});
    const form = syncSettingsPayload(settings, fields);
    assert.equal(form.enabled, enabled);
    assert.equal(form.endpoint, "https://edited.example.test");
    assert.equal(form.device_id, "device-123");
    assert.ok(!("clear_passphrase" in form));
    assert.ok(!("clear_token" in form));
    assert.ok(!("registration_code" in form));
  }
});

test("the status switch is gated by loaded settings, a server address and device registration", () => {
  for (const settings of [{...connection, endpoint: ""}, {...connection, device_id: ""}, {...connection, token_configured: false}]) {
    const html = syncHTML(settings);
    assert.match(html, /id="sync-schedule"[^>]*disabled/);
    assert.match(html, /id="sync-schedule-help"/);
  }
  assert.match(syncHTML(connection, false), /id="sync-schedule"[^>]*disabled/);
  const html = syncHTML(connection);
  assert.match(html, /sync-status-panel[\s\S]*panel-head[\s\S]*id="sync-schedule" role="switch"[^>]*aria-checked="true">/);
  assert.doesNotMatch(html, /internal-marker|device-123|name="enabled"|name="registration_code"|高级详情/);
  assert.match(html, /name="passphrase"[^>]*minlength="12"[^>]*aria-describedby="sync-passphrase-help"/);
  assert.match(html, /留空会保留已保存的口令/);
});

test("both locales show the three documented setup steps with exact copyable commands", async () => {
  const docs = await readFile(new URL("../../docs/sync-center.md", import.meta.url), "utf8");
  const commands = [...docs.matchAll(/```bash\n([\s\S]*?)\n```/g)].map(match =>
    match[1].replace(/\\\n\s*/g, "").replace(/\n#.*/g, ""));
  const expected = commands.filter(cmd => /^(sudo apt install|sudo dnf install|sudo -u aha2-sync)/.test(cmd));
  assert.equal(expected.length, 3);
  for (const locale of ["zh-CN", "en-US"]) {
    applyLocale(locale);
    try {
      const html = syncHTML({...connection, enabled: false, device_id: "", token_configured: false, passphrase_configured: false});
      const guide = html.match(/<details class="panel sync-guide"[^>]* open>([\s\S]*?)<\/details>/)?.[1];
      assert.ok(guide);
      assert.equal(guide.match(/<li>/g)?.length, 3);
      assert.equal(guide.match(/data-sync-copy/g)?.length, 3);
      assert.match(guide, /github\.com\/ChinaKai\/AHA2\/releases/);
      assert.match(guide, /aha2-sync\.service.*127\.0\.0\.1:8770/);
      assert.match(guide, /Nginx.*Caddy.*http:\/\/127\.0\.0\.1:8770/);
      assert.deepEqual([...guide.matchAll(/<code>(.*?)<\/code>/gs)].map(match =>
        match[1].replaceAll("&lt;", "<").replaceAll("&gt;", ">")), expected);
      assert.doesNotMatch(syncHTML(connection), /<details class="panel sync-guide"[^>]* open/);
      assert.match(html, /name="registration_code"/);
      if (locale === "en-US") {
        assert.doesNotMatch(guide, /\p{Script=Han}|sync\.guide/u);
        assert.match(html, /Choose your own passphrase.*12 characters.*same passphrase.*non-secret data only/);
      }
    } finally { applyLocale("zh-CN"); }
  }
});

test("registered devices have a re-registration button and an open connection form in both languages", () => {
  for (const [locale, action, save, hint] of [
    ["zh-CN", "重新注册", "保存设置", "输入新口令并保存即可替换"],
    ["en-US", "Re-register", "Save settings", "Enter a new one and save to replace it"],
  ]) {
    applyLocale(locale);
    try {
      const html = syncHTML(connection);
      const form = html.match(/<form id="sync-settings-form"[\s\S]*?<\/form>/)[0];
      assert.match(form, /class="panel-head"[\s\S]*id="sync-reregister" class="secondary" aria-expanded="false"/);
      assert.ok(form.includes(`>${action}</button>`));
      assert.ok(form.includes(`>${save}</span>`));
      assert.ok(form.includes(hint));
      assert.match(form, /sync-device-wide/);
      assert.doesNotMatch(form, /<details|clear_passphrase|clear_token|清除已保存加密口令|Clear saved passphrase|设备已注册|Device registered|name="registration_code"/);
      assert.doesNotMatch(syncHTML(connection, false), /id="sync-reregister"/);
      assert.doesNotMatch(syncHTML({...connection, token_configured: false}), /id="sync-reregister"/);
    } finally { applyLocale("zh-CN"); }
  }
  assert.match(syncHTML(connection, false), /正在读取本地设置/);
  assert.match(syncHTML({...connection, device_id: ""}), /未注册设备/);
});

test("registration forwards a new code and preserves the device and schedule without any clearing flags", () => {
  const fields = new FormData();
  fields.set("endpoint", "https://new.example.test");
  fields.set("device_name", "New laptop");
  fields.set("interval_seconds", "120");
  fields.set("registration_code", "  fixture  ");
  fields.set("clear_passphrase", "on");
  fields.set("clear_token", "on");
  const payload = syncSettingsPayload(connection, fields);
  assert.deepEqual(payload, {endpoint: "https://new.example.test", enabled: true, device_id: "device-123",
    device_name: "New laptop", interval_seconds: 120, registration_code: "fixture", passphrase: ""});
  fields.delete("registration_code");
  fields.set("passphrase", "x".repeat(14));
  const saved = syncSettingsPayload(connection, fields);
  assert.equal(saved.passphrase.length, 14);
  assert.ok(!("registration_code" in saved));
  assert.ok(!("clear_passphrase" in saved));
});
