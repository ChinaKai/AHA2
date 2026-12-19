import test from "node:test";
import assert from "node:assert/strict";
import {readFile} from "node:fs/promises";
import {resolve} from "node:path";
import {pathToFileURL} from "node:url";

const root = resolve(import.meta.dirname, "..");
const fromBuild = name => pathToFileURL(resolve(root, "build", `${name}.js`)).href;

const {
  coalesceWatchdogUpdates,
  isSystemWatchdogUpdate,
  latestMainReplyId,
  renderConversationList,
} = await import(fromBuild("conversation_ui"));
const {hasMarkdownTable, markdownSummary} = await import(fromBuild("markdown"));
const {
  formatTaskHeaderAgents,
  renderAgentTurnCard,
  renderContextMetrics,
  renderConversationWithOrchestration,
  renderTaskMemory,
  shouldHideIdleRoundCard,
  summarizeContextUsage,
  turnTokenUsage,
} = await import(fromBuild("task_agents"));
const {
  hasActiveSharedControlTarget,
  renderTaskToolButtons,
  shouldAutoCollapseSharedControl,
} = await import(fromBuild("task_tools"));
const {renderDesktopPanel} = await import(fromBuild("desktop_panel"));

const baseTask = {
  id: "task-1207",
  code: "task-1207",
  project_id: "project-1",
  workspace_id: "workspace-1",
  title: "Task Detail UX",
  original_request: "",
  current_goal: "",
  status: "active",
  isolation: "inplace",
  collaboration_mode: "auto",
  max_agents: 3,
  knowledge_policy: "enabled",
  skill_ids: [],
  total_tokens: 0,
  created_at: "2026-12-19T00:00:00Z",
  updated_at: "2026-12-19T00:00:00Z",
};

test("latest main reply expands by default while earlier long replies stay collapsed", () => {
  const longBody = (title) => `# ${title}\n\n${"结论详情 ".repeat(220)}`;
  const items = [
    {
      id: "msg-old", task_id: "task-1207", agent_id: "main", stream_agent_id: "main",
      category: "chat", kind: "agent_message", summary: longBody("历史结论"), created_at: "2026-12-19T01:00:00Z",
    },
    {
      id: "msg-user", task_id: "task-1207", agent_id: "main", stream_agent_id: "main",
      category: "chat", kind: "user_message", summary: "再看下最新进展", created_at: "2026-12-19T01:05:00Z",
    },
    {
      id: "msg-latest", task_id: "task-1207", agent_id: "main", stream_agent_id: "main",
      category: "chat", kind: "agent_message", summary: longBody("最新结论"), created_at: "2026-12-19T01:10:00Z",
    },
  ];
  assert.equal(latestMainReplyId(items), "msg-latest");
  const html = renderConversationList(items, null, false);
  const oldNode = html.match(/<article[^>]*data-message-id="msg-old"[\s\S]*?<\/article>/)?.[0] || "";
  const latestNode = html.match(/<article[^>]*data-message-id="msg-latest"[\s\S]*?<\/article>/)?.[0] || "";

  assert.match(oldNode, /data-default-expanded="false"/);
  assert.doesNotMatch(oldNode, /class="message agent expanded/);
  assert.match(oldNode, /class="message-text markdown-body message-preview">/);
  assert.match(oldNode, /class="message-text markdown-body message-full-text" hidden/);
  assert.match(oldNode, /data-toggle-message[^>]*aria-expanded="false"/);

  assert.match(latestNode, /data-default-expanded="true"/);
  assert.match(latestNode, /class="message agent expanded/);
  assert.match(latestNode, /class="message-text markdown-body message-preview" hidden>/);
  assert.match(latestNode, /class="message-text markdown-body message-full-text">/);
  assert.match(latestNode, /data-toggle-message[^>]*aria-expanded="true">收起<\/button>/);
});

test("collapsed preview strips markdown table pipe syntax and adds a table tag", () => {
  const tableMessage = [
    "已完成 3 个仓库核对：",
    "",
    "| 仓库 | MR | 内容 |",
    "|---|---|---|",
    "| aha2 | !42 | 修复 Token 跳变 |",
    "| web | !43 | 精简顶栏入口 |",
    "",
    "补充说明：".repeat(220),
  ].join("\n");
  assert.equal(hasMarkdownTable(tableMessage), true);
  assert.equal(hasMarkdownTable("普通正文没有表格"), false);

  const summary = markdownSummary(tableMessage);
  assert.doesNotMatch(summary, /\|/);
  assert.doesNotMatch(summary, /---/);
  assert.match(summary, /仓库 \/ MR \/ 内容/);
  assert.match(summary, /aha2 · !42 · 修复 Token 跳变/);

  const html = renderConversationList([
    {
      id: "hist-table", task_id: "task-1207", agent_id: "main", stream_agent_id: "main",
      category: "chat", kind: "agent_message", summary: tableMessage, created_at: "2026-12-19T01:00:00Z",
    },
    {
      id: "latest-msg", task_id: "task-1207", agent_id: "main", stream_agent_id: "main",
      category: "chat", kind: "agent_message", summary: "最新简短结论", created_at: "2026-12-19T01:10:00Z",
    },
  ], null, false);
  const histNode = html.match(/<article[^>]*data-message-id="hist-table"[\s\S]*?<\/article>/)?.[0] || "";
  const preview = histNode.match(/class="message-text markdown-body message-preview">([\s\S]*?)<\/div>/)?.[1] || "";
  assert.doesNotMatch(preview, /\|/);
  assert.doesNotMatch(preview, /---/);
  assert.match(preview, /class="message-preview-tag">含表格<\/span>/);
});

test("desktop top bar renders grouped pure-text labels with overflow menu while mobile CSS stays pure icons", async () => {
  const buttons = renderTaskToolButtons("context", {
    channelConnected: true,
    pendingPermissions: 1,
    pendingMail: 2,
    workspaceMenuHTML: '<a class="task-tool-more-item workspace-viewer-entry" role="menuitem"><span class="task-tool-label">工作区</span></a>',
  });
  // Group order: channel, hardware, mail, browser | context, memory + overflow menu
  const labels = [...buttons.matchAll(/data-task-tool="([^"]+)"[^>]*data-tool-priority="(primary|secondary)"[\s\S]*?<span class="task-tool-label">([^<]+)<\/span>/g)]
    .map(([, id, priority, text]) => `${id}:${priority}:${text}`);
  assert.deepEqual(labels, [
    "channel:primary:渠道",
    "hardware:primary:硬件",
    "mail:secondary:邮件",
    "browser:secondary:共享",
    "context:primary:上下文",
    "memory:primary:记忆",
  ]);
  assert.match(buttons, /data-task-tool="channel"[\s\S]*?class="task-tool-status-dot"/);
  assert.match(buttons, /data-tool-divider="inspect"/);
  assert.match(buttons, /class="task-tool-more"[^>]*>[\s\S]*?>更多 ▾<\/span>[\s\S]*?工作区[\s\S]*?邮件[\s\S]*?共享/);

  const css = await readFile(resolve(root, "src", "styles.css"), "utf8");
  // Desktop hides icons and collapses secondary entries when drawer opens or header narrows
  assert.match(css, /\.task-tool-actions \.task-tool-icon \{ display: none;/);
  assert.match(css, /\.task-screen\.has-tool-open \.task-tool-actions \[data-tool-priority="secondary"\]/);
  assert.match(css, /@container ui-viewport \(max-width: 1220px\)/);
  // Mobile restores icons and hides text labels, status dots, dividers and More trigger
  assert.match(css, /@container ui-viewport \(max-width: 900px\)[\s\S]*?\.task-head \.task-tool-actions \.task-tool-label[\s\S]*?display: none !important;[\s\S]*?\.task-head \.task-tool-actions \.task-tool-icon \{ display: inline-flex; \}/);

  assert.equal(formatTaskHeaderAgents("auto", 2, 3), "auto · 2/3 Agents");
  assert.equal(formatTaskHeaderAgents("auto", 1, 3), "auto · 1/3 Agents");
  assert.equal(formatTaskHeaderAgents("single", 1, 1), "single");
});

test("Turn token usage is isolated from session context metrics and context totals stay self-consistent", () => {
  // Isolate Turn usage from session cumulative metrics (task-1122 jump bug)
  const claudeTurn = turnTokenUsage({input_tokens: 14, cache_read_input_tokens: 12000, output_tokens: 6200, context_tokens: 0});
  assert.deepEqual(claudeTurn, {input: 14, output: 6200, contextTokens: 0});
  const codexTurn = turnTokenUsage({input_tokens: 1000, cached_input_tokens: 800, output_tokens: 50, context_tokens: 128000});
  assert.deepEqual(codexTurn, {input: 200, output: 50, contextTokens: 128000});

  // Heavy-cache Claude session: Total >= Cached and Total == uncached + cached + output
  const heavySummary = summarizeContextUsage({
    total_tokens: 1_027_907_637,
    uncached_input_tokens: 420_000,
    cached_input_tokens: 1_050_128_763,
    cache_read_tokens: 1_020_000_000,
    cache_write_tokens: 30_128_763,
    output_tokens: 2_800_000,
  });
  assert.ok(heavySummary.total >= heavySummary.cached);
  assert.equal(heavySummary.total, heavySummary.uncachedInput + heavySummary.cached + heavySummary.output);

  // Uncollected occupancy renders "未采集" instead of misleading 0.0% / - / 1.0M
  const uncollectedHTML = renderContextMetrics({
    agent_id: "main",
    context_window: 1_000_000,
    metrics: {
      total_tokens: 1_053_348_763,
      uncached_input_tokens: 420_000,
      cached_input_tokens: 1_050_128_763,
      cache_read_tokens: 1_020_000_000,
      cache_write_tokens: 30_128_763,
      output_tokens: 2_800_000,
      context_tokens: 0,
      context_window: 1_000_000,
      context_percent: 0,
      context_collected: false,
      session_active: true,
      session_exists: false,
    },
  });
  assert.match(uncollectedHTML, /当前上下文窗口/);
  assert.match(uncollectedHTML, /未采集/);
  assert.match(uncollectedHTML, /窗口 1\.0M · 未采集/);
  assert.doesNotMatch(uncollectedHTML, /0\.0%/);
  assert.doesNotMatch(uncollectedHTML, /- \/ 1\.0M/);
  assert.match(uncollectedHTML, /非缓存输入/);
  assert.match(uncollectedHTML, /读取 1020\.0M · 写入 30\.1M/);
});

test("empty shared control panel auto-collapses across task switches unless target has an active session", () => {
  const now = Date.parse("2026-12-19T10:00:00Z");
  assert.equal(hasActiveSharedControlTarget(null, now), false);
  assert.equal(shouldAutoCollapseSharedControl({task: baseTask}, {desktop: {session: null}, browser: {grants: [], session: null}}, now), true);
  assert.equal(shouldAutoCollapseSharedControl({task: {...baseTask, read_only: true}}, {desktop: {session: {id: "s1"}}}, now), true);
  assert.equal(shouldAutoCollapseSharedControl({task: baseTask}, {desktop: {session: {id: "s1", expires_at: "2026-12-19T09:00:00Z"}}}, now), true);
  assert.equal(shouldAutoCollapseSharedControl({task: baseTask}, {desktop: {session: {id: "s1", expires_at: "2026-12-19T11:00:00Z"}}}, now), false);
  assert.equal(shouldAutoCollapseSharedControl({task: baseTask}, {browser: {grants: [{status: "active"}]}}, now), false);
});

test("Turn/Round bar unifies 6 Chinese stages, deduplicates idle card when turn_duration exists, and exposes interrupt when running", () => {
  const idleDetail = {
    task: baseTask,
    latest_round: {id: "round-72", task_id: "task-1207", sequence: 72, status: "completed", elapsed_ms: 627000, created_at: ""},
    agents: [],
    turns: [{
      id: "turn-76", task_id: "task-1207", round_id: "round-72", agent_id: "main", sequence: 76,
      generation: 1, attempt: 1, status: "succeeded", instruction: "", prompt_chars: 0,
      context_window: 1_000_000, usage: {input_tokens: 14, output_tokens: 6200}, created_at: "",
    }],
    event_cursor: 0,
    server_time_ms: 0,
  };
  const trailingDuration = [{
    id: "dur-76", task_id: "task-1207", turn_id: "turn-76", kind: "turn_duration", category: "update",
    summary: "", payload: {turn_sequence: 76, elapsed_ms: 319000, status: "succeeded"}, created_at: "",
  }];
  assert.equal(shouldHideIdleRoundCard(idleDetail, trailingDuration, "main"), true);
  assert.equal(renderAgentTurnCard(idleDetail, "live", undefined, "main", {conversationItems: trailingDuration}), "");

  const runningDetail = {
    ...idleDetail,
    latest_round: {...idleDetail.latest_round, status: "running"},
    turns: [{...idleDetail.turns[0], status: "running"}],
    activity: {phase: "thinking", elapsed_ms: 4000, attempt: 1, round_id: "round-72", turn_id: "turn-76", agent_id: "main"},
  };
  assert.equal(shouldHideIdleRoundCard(runningDetail, trailingDuration, "main"), false);
  const runningHTML = renderAgentTurnCard(runningDetail, "live", {input_tokens: 99_000_000, output_tokens: 8_000_000}, "main", {
    conversationItems: trailingDuration,
  });
  assert.match(runningHTML, /Turn 76 ·/);
  assert.match(runningHTML, /<small>本步<\/small>/);
  assert.match(runningHTML, /<small>本轮累计<\/small>/);
  assert.match(runningHTML, /data-interrupt-round="round-72"/);
  assert.doesNotMatch(runningHTML, /ctx \?/);
  assert.match(runningHTML, /未采集/);
  assert.doesNotMatch(runningHTML, /99\.0M|8\.0M/);
  for (const stage of ["排队", "准备上下文", "唤醒会话", "启动后端", "执行", "收尾"]) {
    assert.ok(runningHTML.includes(`<small>${stage}</small>`), `missing unified stage ${stage}`);
  }
  assert.doesNotMatch(runningHTML, /Context 准备|Session 唤醒|Backend 启动|Agent 活跃|结果收尾/);
});

test("proactive outreach card preserves line breaks, watchdog updates fold cleanly, and panel layouts avoid nested scroll traps", async () => {
  const outreach = renderConversationWithOrchestration([{
    id: "out-1", task_id: "task-1207", agent_id: "aha", kind: "agent_channel_outreach", category: "update",
    summary: "第一行\n第二行\n- 第三行",
    payload: {message: "第一行\n第二行\n- 第三行", delivery_state: "delivered", channel: {display_name: "联调群"}},
    created_at: "2026-12-19T02:00:00Z",
  }], null, () => "");
  assert.match(outreach, /class="aha-route-message aha-channel-outreach-message">第一行\n第二行\n- 第三行<\/div>/);

  const watchdogs = [
    {id: "w-1", task_id: "task-1207", agent_id: "main", category: "update", kind: "agent_stalled", summary: "Backend 已连续 2m 无新事件，正在等待未退出的工具：Bash", created_at: "2026-12-19T02:01:00Z"},
    {id: "w-2", task_id: "task-1207", agent_id: "main", category: "update", kind: "agent_stalled_heartbeat", summary: "仍在等待未退出的工具：Bash，已静默 4m", created_at: "2026-12-19T02:03:00Z"},
    {id: "w-3", task_id: "task-1207", agent_id: "main", category: "update", kind: "agent_resumed", summary: "Backend 已恢复活动", created_at: "2026-12-19T02:04:00Z"},
  ];
  assert.equal(watchdogs.every(isSystemWatchdogUpdate), true);
  assert.equal(coalesceWatchdogUpdates(watchdogs).length, 1);
  const groupedHTML = renderConversationList(watchdogs, null, false);
  assert.match(groupedHTML, /class="message-system-status-group"/);
  assert.match(groupedHTML, /3 条系统状态 · 最新：Backend 已恢复活动/);
  const singleHTML = renderConversationList([watchdogs[0]], null, false);
  assert.match(singleHTML, /class="message-system-status-row"/);

  const longGoalHTML = renderTaskMemory({task_id: "task-1207", current_goal: "长目标说明\n".repeat(40)}, []);
  assert.match(longGoalHTML, /class="memory-goal-body clamped"/);
  assert.match(longGoalHTML, /data-memory-goal-toggle[^>]*>展开完整目标<\/button>/);

  const desktopEmptyHTML = renderDesktopPanel({task: baseTask, agents: [], turns: [], memory: {}});
  assert.match(desktopEmptyHTML, /id="desktop-empty-stage"[\s\S]*?当前任务尚无共享目标[\s\S]*?选择共享目标/);

  const css = await readFile(resolve(root, "src", "styles.css"), "utf8");
  assert.doesNotMatch(css, /\.memory-goal p \{ max-height: 120px; overflow: auto; \}/);
  assert.doesNotMatch(css, /\.task-channel-member-list \{[^}]*max-height:/);
  assert.doesNotMatch(css, /\.task-channel-topic-list \{[^}]*max-height:/);
  assert.match(css, /\.conversation-toolbar \{ position: absolute;/);
});
