import test from "node:test";
import assert from "node:assert/strict";
import {readFile} from "node:fs/promises";

const fromBuild = name => new URL(`../build/${name}.js`, import.meta.url);
const agentsURL = fromBuild("task_agents");
const {agentConfigSummary, renderAgentConfigForm, renderConversationWithOrchestration, renderContextMetrics} = await import(agentsURL);
const {renderTaskToolPanel} = await import(fromBuild("task_tools"));
const {desktopMonitorLabel} = await import(fromBuild("desktop_panel"));
const source = await readFile(agentsURL, "utf8");
const {applyLocale} = await import(new URL(source.match(/from "(\.\/i18n\.js[^"]*)"/)[1], agentsURL));

test("monitor labels keep meaningful models and render a friendly Windows display name", () => {
  const monitor = {width: 2240, height: 1400, primary: true};
  assert.equal(desktopMonitorLabel({...monitor, name: String.raw`\\.\DISPLAY1 - Generic PnP Monitor`}), "显示器 1 (主) · 2240 × 1400");
  assert.equal(desktopMonitorLabel({...monitor, primary: false, name: String.raw`\\.\DISPLAY2 - Dell U2724D`}), "显示器 2 · Dell U2724D · 2240 × 1400");
  assert.equal(desktopMonitorLabel({...monitor, name: "Studio Display"}), "Studio Display (主) · 2240 × 1400");
  assert.equal(desktopMonitorLabel({...monitor, name: ""}, 2), "显示器 3 (主) · 2240 × 1400");
});

test("only the context panel renders an escaped scope label at the top of its body without a redundant shell header", () => {
  for (const locale of ["zh-CN", "en-US"]) {
    applyLocale(locale);
    try {
      const panel = tool => renderTaskToolPanel(tool, {task: {}}, '<worker "x">', "", "split");
      for (const tool of ["hardware", "mail", "browser", "channel", "memory", "context"]) {
        assert.doesNotMatch(panel(tool), /task-tool-panel-head|id="close-task-tool"|id="toggle-task-tool-mode"/, `${locale} ${tool}`);
      }
      for (const tool of ["hardware", "mail", "browser", "channel", "memory"]) {
        assert.doesNotMatch(panel(tool), /task-tool-panel-scope/, `${locale} ${tool}`);
      }
      assert.match(panel("context"), /<div class="task-tool-context-scope"><small class="task-tool-panel-scope" title="Agent · &lt;worker &quot;x&quot;&gt;">Agent · &lt;worker &quot;x&quot;&gt;<\/small><\/div>/);
    } finally {
      applyLocale("zh-CN");
    }
  }
});

test("session labels follow the active language", () => {
  const context = {agent_id: "worker", metrics: {session_active: true, session_id: "abc-123"}};
  const chinese = renderContextMetrics(context);
  assert.match(chinese, /<small>会话内多轮累计，非单轮窗口占用<\/small>/);
  assert.match(chinese, /累计缓存.*会话文件不可用/s);
  assert.match(chinese, /class="session-id" title="abc-123".*data-copy-session-id="abc-123"/s);
  applyLocale("en-US");
  try {
    const english = renderContextMetrics(context);
    assert.match(english, /<small>Cumulative across turns in this session, distinct from context window<\/small>/);
    assert.match(english, /Cached input.*worker · Unknown · Session file unavailable/s);
    assert.match(english, /Compact context.*Reset session/s);
  } finally {
    applyLocale("zh-CN");
  }
});

test("approval choices describe backend behavior and hide unsupported Fast summary", () => {
  const form = backend => renderAgentConfigForm({prefix: "fixture", models: [], accounts: [], skills: [], mcpServers: [],
    projectID: "project", selection: {backend, approval: "auto"}});
  assert.equal(agentConfigSummary(2, 1, true, "agy"), "技能 2 · MCP 1");
  assert.equal(agentConfigSummary(2, 1, false, "codex"), "技能 2 · MCP 1 · Fast 关");
  const chinese = form("agy");
  assert.match(chinese, /value="never"[^>]*>不请求审批（按后端规则执行）/);
  assert.match(chinese, /value="auto" selected>自动批准（支持的后端跳过权限检查）/);
  assert.match(chinese, /id="fixture-fast-fold" hidden/);
  assert.doesNotMatch(chinese.match(/data-advanced-summary>([^<]+)/)[1], /Fast/);
  applyLocale("en-US");
  try {
    const english = form("codex");
    assert.match(english, /No approval prompts \(use backend rules\)/);
    assert.match(english, /Auto-approve \(skip permission checks where supported\)/);
    assert.match(english, /Skills 0 · MCP 0 · Fast off/);
  } finally {
    applyLocale("zh-CN");
  }
});

test("channel receipt remains visible and folds an exact main reply even outside the virtual window", () => {
  const receipt = {id: "receipt", task_id: "t", turn_id: "turn-1", kind: "agent_channel_route", category: "update",
    payload: {status_card: true, message_status: "replied", reply_message: "回复正文",
      delivery_state: "provider_accepted", channel: {display_name: "测试群"}}};
  const answer = {task_id: "t", turn_id: "turn-1", kind: "agent_message", agent_id: "main", category: "chat", summary: "回复正文"};
  const render = reply => renderConversationWithOrchestration([receipt], null, () => "", [receipt, reply]);
  const html = render(answer);
  assert.match(html, /测试群/);
  assert.match(html, /飞书已接受/);
  assert.match(html, /<details class="aha-channel-reply-details"><summary>查看渠道回复<\/summary>[\s\S]*回复正文/);
  assert.doesNotMatch(render({...answer, turn_id: "other"}), /aha-channel-reply-details/);
  assert.doesNotMatch(render({...answer, summary: "其他回复"}), /aha-channel-reply-details/);
});

test("Turn duration starts collapsed and keeps all six stages", () => {
  const item = {id: "duration", kind: "turn_duration", payload: {turn_sequence: 7, elapsed_ms: 12000, active_duration_ms: 10000}};
  const html = renderConversationWithOrchestration([item], null, () => "");
  assert.match(html, /<details><summary>[\s\S]*Turn 7 耗时[\s\S]*<b>[^<]*12[^<]*<\/b><span/);
  for (const label of ["排队", "准备上下文", "唤醒会话", "启动后端", "执行", "收尾"]) {
    assert.ok(html.includes(`<small>${label}</small>`));
  }
});
