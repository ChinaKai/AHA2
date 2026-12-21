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
  contextPercent,
  formatTaskHeaderAgents,
  hasCollectedContext,
  renderAgentTurnCard,
  renderContextMetrics,
  renderConversationWithOrchestration,
  renderTaskContextSummary,
  renderTaskMemory,
  shouldHideIdleRoundCard,
  summarizeContextUsage,
  turnTokenUsage,
} = await import(fromBuild("task_agents"));
const {
  hasActiveBrowserTarget,
  hasActiveDesktopTarget,
  SHARED_CONTROL_FALLBACK_PROBE_MS,
  hasActiveSharedControlTarget,
  isTaskHardwareActive,
  isTaskMailActive,
  renderTaskToolButtons,
  shouldRefreshSharedControlOnFallback,
  resolveInitialSharedControlMode,
  syncTaskToolConnected,
  syncTaskToolConnectedButton,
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

test("desktop and mobile top bar always render all 7 tool entries without More overflow menu", async () => {
  const buttons = renderTaskToolButtons("context", {
    channelConnected: true,
    pendingPermissions: 1,
    pendingMail: 2,
  });
  // Group order: channel, hardware, mail, browser | context, memory (plus workspace in main.ts = 7 total)
  const labels = [...buttons.matchAll(/data-task-tool="([^"]+)"[\s\S]*?<span class="task-tool-label">([^<]+)<\/span>/g)]
    .map(([, id, text]) => `${id}:${text}`);
  assert.deepEqual(labels, [
    "channel:渠道",
    "hardware:硬件",
    "mail:邮件",
    "browser:共享",
    "context:上下文",
    "memory:记忆",
  ]);
  assert.match(buttons, /data-task-tool="channel"[\s\S]*?class="task-tool-status-dot"/);
  assert.match(buttons, /data-tool-divider="inspect"/);
  assert.doesNotMatch(buttons, /task-tool-more|data-tool-priority|更多/);

  const mainSource = await readFile(resolve(root, "src", "main.ts"), "utf8");
  assert.match(mainSource, /<div class="actions task-tool-actions">\$\{workspaceToolbarEntry\}<span class="task-tool-divider" data-tool-divider="workspace" aria-hidden="true"><\/span>\$\{renderTaskToolButtons\(/);
  assert.doesNotMatch(mainSource, /has-tool-open|task-tool-more|workspaceMenuHTML|closeTaskToolMore|data-tool-priority/);

  const css = await readFile(resolve(root, "src", "styles.css"), "utf8");
  // Desktop (>900px) renders pure-text segmented toolbar and never collapses entries into a More menu
  assert.match(css, /\.task-tool-actions \.task-tool-icon \{ display: none;/);
  assert.match(css, /\.task-tool-actions \.task-tool-label \{ display: inline;/);
  assert.doesNotMatch(css, /\.task-tool-more|has-tool-open|data-tool-priority|max-width:\s*1220px/);

  // Extract balanced @container blocks to verify <=900px switches to pure icons without hiding any button
  const extractAtBlocks = (source, header) => {
    const blocks = [];
    let from = 0;
    while (true) {
      const idx = source.indexOf(header, from);
      if (idx === -1) break;
      const open = source.indexOf("{", idx);
      let depth = 0;
      let end = open;
      for (; end < source.length; end++) {
        if (source[end] === "{") depth++;
        else if (source[end] === "}") {
          depth--;
          if (depth === 0) break;
        }
      }
      blocks.push({start: idx, body: source.slice(open + 1, end)});
      from = end + 1;
    }
    return blocks;
  };
  const mobileIconBlock = extractAtBlocks(css, "@container ui-viewport (max-width: 900px)")[0];
  assert.ok(mobileIconBlock, "expected @container ui-viewport (max-width: 900px) block");
  assert.match(mobileIconBlock.body, /\.task-head \.task-tool-actions \.task-tool-divider,\s*\.task-head \.task-tool-actions \.task-tool-label,\s*\.task-head \.task-tool-actions :not\(\[data-task-tool="browser"\]\) > \.task-tool-status-dot \{ display: none !important; \}/);
  assert.match(mobileIconBlock.body, /\[data-task-tool="browser"\] \.task-tool-status-dot \{ position: absolute;/);
  assert.match(mobileIconBlock.body, /\.task-head \.task-tool-actions \.task-tool-icon \{ display: inline-flex; \}/);
  assert.match(mobileIconBlock.body, /\.task-head \.task-tool-button \{ width: 30px;/);
  assert.doesNotMatch(mobileIconBlock.body, /\.task-tool-button[^{]*\{[^}]*display:\s*none/);

  // Verify 360px-430px phone width budget fits back button + title (>=60px) + all 7 tool icons without overflow.
  const narrowPhoneBlock = extractAtBlocks(css, "@container ui-viewport (max-width: 440px)")[0];
  assert.ok(narrowPhoneBlock, "expected @container ui-viewport (max-width: 440px) block");
  const iconWidth = Number(narrowPhoneBlock.body.match(/\.task-head\s+\.task-tool-button\s*\{[^}]*width:\s*(\d+)px/)?.[1]);
  assert.ok(Number.isFinite(iconWidth) && iconWidth > 0, "expected mobile phone icon width in <=440px block");
  const totalFixedWidthAt360 = 16 /* padding-inline 8px*2 */ + 12 /* gap 6px*2 */ + 36 /* back */ + (7 * iconWidth + 2 /* border */);
  assert.ok(360 - totalFixedWidthAt360 >= 60, `360px phone header should keep >=60px for title/status with 7 icons, got ${360 - totalFixedWidthAt360}px`);

  assert.equal(formatTaskHeaderAgents("auto", 2, 3), "auto · 2/3 Agents");
  assert.equal(formatTaskHeaderAgents("auto", 1, 3), "auto · 1/3 Agents");
  assert.equal(formatTaskHeaderAgents("single", 1, 1), "single");
});

test("Turn token usage is isolated from session context metrics and context totals stay self-consistent", () => {
  // Isolate Turn usage from session cumulative metrics (task-1122 jump bug)
  const claudeTurn = turnTokenUsage({input_tokens: 14, cache_read_input_tokens: 12000, output_tokens: 6200, context_tokens: 0}, "claude");
  assert.deepEqual(claudeTurn, {input: 14, output: 6200, contextTokens: 0});
  const codexTurn = turnTokenUsage({input_tokens: 1000, cached_input_tokens: 800, output_tokens: 50, context_tokens: 128000}, "codex");
  assert.deepEqual(codexTurn, {input: 200, output: 50, contextTokens: 128000});
  // M1: DSH reports non-cached input_tokens separately from cached_input_tokens (even when cache_write == 0).
  const dshTurn = turnTokenUsage({input_tokens: 120, cached_input_tokens: 80, output_tokens: 30, context_tokens: 200}, "dsh");
  assert.deepEqual(dshTurn, {input: 120, output: 30, contextTokens: 200});
  const dshReadHeavyTurn = turnTokenUsage({input_tokens: 40, cached_input_tokens: 800, output_tokens: 15, context_tokens: 840}, "dsh");
  assert.deepEqual(dshReadHeavyTurn, {input: 40, output: 15, contextTokens: 840});
  const agyTurn = turnTokenUsage({input_tokens: 1500, cached_input_tokens: 800, cache_creation_input_tokens: 500, output_tokens: 100, context_tokens: 1500}, "agy");
  assert.deepEqual(agyTurn, {input: 1500, output: 100, contextTokens: 1500});
  const dshCardHTML = renderAgentTurnCard({
    task: baseTask,
    latest_round: {id: "round-dsh", task_id: "task-1207", sequence: 10, status: "running", elapsed_ms: 5000, created_at: ""},
    agents: [{task_id: "task-1207", agent_id: "main", role: "main", status: "running", title: "", runtime_config_snapshot_id: "snap-1", inherit_main: false, backend: "dsh", proxy_enabled: false, fast_mode: false, runtime_config_valid: true, unread_count: 0, created_at: "", updated_at: ""}],
    turns: [{
      id: "turn-dsh", task_id: "task-1207", round_id: "round-dsh", agent_id: "main", sequence: 10,
      generation: 1, attempt: 1, status: "running", instruction: "", prompt_chars: 0,
      context_window: 1_000_000, usage: {input_tokens: 120, cached_input_tokens: 80, output_tokens: 30}, created_at: "",
    }],
    event_cursor: 0,
    server_time_ms: 0,
  }, "live", undefined, "main");
  assert.match(dshCardHTML, /<small>本轮输入<\/small><strong>120<\/strong>/);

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

test("pinned shared control stays open across task switches and auto-detects active target mode", async () => {
  const now = Date.parse("2026-12-19T10:00:00Z");
  assert.equal(hasActiveSharedControlTarget(null, now), false);
  const mixed = {appShared: true, desktop: {session: {id: "s1"}}, browser: {grants: [{status: "active"}]}};
  assert.equal(hasActiveSharedControlTarget(mixed, now), true);
  mixed.desktop.session = null;
  assert.equal(hasActiveSharedControlTarget(mixed, now), true);
  mixed.browser.grants[0].status = "revoked";
  assert.equal(hasActiveSharedControlTarget(mixed, now), true);
  mixed.appShared = false;
  assert.equal(hasActiveSharedControlTarget(mixed, now), false);
  assert.equal(hasActiveDesktopTarget({session: null}, now), false);
  assert.equal(hasActiveDesktopTarget({session: {id: "s1", expires_at: "2026-12-19T09:00:00Z"}}, now), false);
  assert.equal(hasActiveDesktopTarget({session: {id: "s1", expires_at: "2026-12-19T11:00:00Z"}}, now), true);
  assert.equal(hasActiveBrowserTarget({grants: [{status: "active"}]}, now), true);
  // S1: BrowserSession uses `state` (starting/ready/auth_required/busy vs closed/error), not `status`.
  assert.equal(hasActiveSharedControlTarget({browser: {session: {state: "ready"}}}, now), true);
  assert.equal(hasActiveSharedControlTarget({browser: {session: {state: "busy"}}}, now), true);
  assert.equal(hasActiveSharedControlTarget({browser: {session: {state: "closed"}}}, now), false);
  assert.equal(hasActiveSharedControlTarget({browser: {session: {state: "error"}}}, now), false);
  assert.equal(hasActiveSharedControlTarget({browser: {grants: [{status: "active", session: {state: "closed"}}]}}, now), false);
  assert.equal(hasActiveSharedControlTarget({browser: {grants: [{status: "active", session: {state: "ready"}}]}}, now), true);
  assert.equal(hasActiveSharedControlTarget({browser: {grants: [{status: "active", expires_at: "2026-12-19T09:00:00Z", session: {state: "ready"}}]}}, now), false);
  // Go zero time.Time (year <= 1) means "no expiry" and must not be treated as expired.
  assert.equal(hasActiveSharedControlTarget({desktop: {session: {id: "s1", expires_at: "0001-01-01T00:00:00Z"}}}, now), true);
  assert.equal(hasActiveSharedControlTarget({desktop: {session: {id: "s1", expires_at: "0001-01-01T00:00:00+08:00"}}}, now), true);
  assert.equal(hasActiveSharedControlTarget({browser: {grants: [{status: "active", expires_at: "0001-01-01T00:00:00Z", session: {state: "ready"}}]}}, now), true);
  assert.equal(hasActiveSharedControlTarget({browser: {grants: [{status: "active", expires_at: "0001-01-01T08:00:00+08:00"}]}}, now), true);
  assert.equal(hasActiveSharedControlTarget({browser: {grants: [{status: "active", expires_at: "0000-01-01T00:00:00Z"}]}}, now), true);
  assert.equal(hasActiveSharedControlTarget({desktop: {session: {id: "s1", expires_at: "2026-12-19T10:00:00Z"}}}, now), false);

  // Initial mode selection: only active browser -> "browser"; desktop active or both or neither -> "display".
  assert.equal(resolveInitialSharedControlMode({desktop: {session: null}, browser: {grants: [{status: "active"}]}}, now), "browser");
  assert.equal(resolveInitialSharedControlMode({desktop: {session: {id: "s1", expires_at: "2026-12-19T11:00:00Z"}}, browser: {grants: []}}, now), "display");
  assert.equal(resolveInitialSharedControlMode({desktop: {session: {id: "s1", expires_at: "2026-12-19T11:00:00Z"}}, browser: {grants: [{status: "active"}]}}, now), "display");
  assert.equal(resolveInitialSharedControlMode({desktop: {session: null}, browser: {grants: []}}, now), "display");

  // Main task switch keeps state.taskTool === state.taskToolPinned for all tasks (no auto-collapse).
  const mainSource = await readFile(resolve(root, "src", "main.ts"), "utf8");
  assert.doesNotMatch(mainSource, /shouldAutoCollapseSharedControl|shouldProbeSharedControl/);
  assert.match(mainSource, /state\.taskTool = state\.taskToolPinned;\s*state\.taskDetailLoading = false;/);
  assert.match(mainSource, /syncDesktopPanelSharedControl\(taskID, nextProbe\)/);

  // Empty-state and read-only panels stay intact without outdated auto-collapse copy.
  const desktopEmptyHTML = renderDesktopPanel({task: baseTask, agents: [], turns: [], memory: {}});
  assert.doesNotMatch(desktopEmptyHTML, /切换到未共享的任务时会自动收起本面板/);
  assert.doesNotMatch(desktopEmptyHTML, /desktop-control-mode|desktop-targets-popover|id="desktop-empty-target"|data-desktop-popover="targets"/);
  assert.match(desktopEmptyHTML, /id="desktop-display-target"[\s\S]*id="desktop-window"[\s\S]*id="desktop-monitor"[\s\S]*id="desktop-share"/);
  assert.match(desktopEmptyHTML, /data-desktop-surface="apps"/);
  assert.match(desktopEmptyHTML, /data-desktop-surface="display"/);
  assert.match(desktopEmptyHTML, /data-desktop-surface="browser"/);

  const readOnlyHTML = renderDesktopPanel({task: {...baseTask, read_only: true}, agents: [], turns: [], memory: {}});
  assert.match(readOnlyHTML, /data-read-only="true"[\s\S]*?只读/);
  const draftHTML = renderDesktopPanel({task: {...baseTask, status: "draft"}, agents: [], turns: [], memory: {}});
  assert.match(draftHTML, /id="desktop-empty-stage"[\s\S]*?尚未共享桌面或窗口/);

  const i18nSource = await readFile(resolve(root, "src", "i18n.ts"), "utf8");
  assert.doesNotMatch(i18nSource, /切换到未共享的任务时会自动收起本面板/);
  assert.match(i18nSource, /"桌面\/窗口": "Desktop \/ Window"/);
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

  // M2: interrupted Turn must never be hidden even when trailing turn_duration exists.
  const interruptedDetail = {
    ...idleDetail,
    latest_round: {...idleDetail.latest_round, status: "interrupted"},
    turns: [{...idleDetail.turns[0], status: "interrupted"}],
  };
  const interruptedDuration = [{
    ...trailingDuration[0],
    payload: {turn_sequence: 76, elapsed_ms: 12000, status: "interrupted"},
  }];
  assert.equal(shouldHideIdleRoundCard(interruptedDetail, interruptedDuration, "main"), false);
  const interruptedHTML = renderAgentTurnCard(interruptedDetail, "live", undefined, "main", {conversationItems: interruptedDuration});
  assert.match(interruptedHTML, /Turn 76 ·/);
  assert.match(interruptedHTML, /interrupted/);

  // M3: prompt_chars > 0 with context_tokens === 0 must show "未采集" and 0.0 meter across rows & summary (no fake estimate).
  const uncollectedTurn = {
    ...idleDetail.turns[0],
    status: "running",
    prompt_chars: 12000,
    context_window: 1_000_000,
    usage: {input_tokens: 14, output_tokens: 6200, context_tokens: 0},
  };
  assert.equal(hasCollectedContext(uncollectedTurn), false);
  assert.equal(contextPercent(uncollectedTurn), 0);
  const uncollectedRunningDetail = {
    ...idleDetail,
    latest_round: {...idleDetail.latest_round, status: "running"},
    turns: [uncollectedTurn],
  };
  const uncollectedRowHTML = renderAgentTurnCard(uncollectedRunningDetail, "live", undefined, "main");
  assert.match(uncollectedRowHTML, /<progress class="context-meter" max="100" value="0\.0"><\/progress>/);
  assert.match(uncollectedRowHTML, /<code>未采集<\/code>/);
  assert.doesNotMatch(uncollectedRowHTML, /ctx 0\.3%/);
  const uncollectedSummaryHTML = renderTaskContextSummary(uncollectedRunningDetail);
  assert.equal(uncollectedSummaryHTML, "main · 未采集");
  assert.doesNotMatch(uncollectedSummaryHTML, /ctx 0\.3%/);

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
  assert.match(desktopEmptyHTML, /id="desktop-empty-stage"[\s\S]*?尚未共享桌面或窗口/);

  const css = await readFile(resolve(root, "src", "styles.css"), "utf8");
  assert.doesNotMatch(css, /\.memory-goal p \{ max-height: 120px; overflow: auto; \}/);
  assert.doesNotMatch(css, /\.task-channel-member-list \{[^}]*max-height:/);
  assert.doesNotMatch(css, /\.task-channel-topic-list \{[^}]*max-height:/);
  assert.match(css, /\.conversation-toolbar \{ position: absolute;/);
});

test("top-bar hardware, mail, and shared-control status indicators use consistent active rules and DOM sync", async () => {
  // 1. hardwareActive: ignore global hardware_resources; only active task bindings (mode !== "off") light up.
  const detailWithGlobalResourcesOnly = {
    task: baseTask,
    hardware: [],
    hardware_resources: [{id: "res-1", mode: "serial"}],
  };
  assert.equal(isTaskHardwareActive(detailWithGlobalResourcesOnly.hardware), false);
  assert.equal(isTaskHardwareActive(undefined), false);
  assert.equal(isTaskHardwareActive(null), false);
  assert.equal(isTaskHardwareActive([{mode: "off"}]), false);
  assert.equal(isTaskHardwareActive([{mode: ""}]), false);
  assert.equal(isTaskHardwareActive([{mode: "serial"}]), true);
  assert.equal(isTaskHardwareActive([{mode: "network"}]), true);
  assert.equal(isTaskHardwareActive([{mode: "both"}]), true);
  assert.equal(isTaskHardwareActive([{mode: "off"}, {mode: "network"}]), true);

  const hardwareOffBtn = renderTaskToolButtons("", {hardwareActive: isTaskHardwareActive(detailWithGlobalResourcesOnly.hardware)})
    .match(/<button[^>]*data-task-tool="hardware"[^>]*>.*?<\/button>/)?.[0] || "";
  assert.doesNotMatch(hardwareOffBtn, /\bconnected\b/);
  assert.doesNotMatch(hardwareOffBtn, /task-tool-status-dot/);

  const hardwareOnBtn = renderTaskToolButtons("", {hardwareActive: isTaskHardwareActive([{mode: "both"}])})
    .match(/<button[^>]*data-task-tool="hardware"[^>]*>.*?<\/button>/)?.[0] || "";
  assert.match(hardwareOnBtn, /\bconnected\b/);
  assert.match(hardwareOnBtn, /<span class="task-tool-status-dot" aria-hidden="true"><\/span><span class="task-tool-label">硬件<\/span>/);

  // 2. mailActive: off without accounts, on with effective accounts, coexists with pending badge.
  assert.equal(isTaskMailActive(null), false);
  assert.equal(isTaskMailActive({accounts: []}), false);
  assert.equal(isTaskMailActive({accounts: [{account: {id: "mail-1"}}]}), true);

  const mailOffBtn = renderTaskToolButtons("", {mailActive: isTaskMailActive({accounts: []})})
    .match(/<button[^>]*data-task-tool="mail"[^>]*>.*?<\/button>/)?.[0] || "";
  assert.doesNotMatch(mailOffBtn, /\bconnected\b/);
  assert.doesNotMatch(mailOffBtn, /task-tool-status-dot/);

  const mailOnAndPendingBtn = renderTaskToolButtons("", {
    mailActive: isTaskMailActive({accounts: [{account: {id: "mail-1"}}]}),
    pendingMail: 3,
  }).match(/<button[^>]*data-task-tool="mail"[^>]*>.*?<\/button>/)?.[0] || "";
  assert.match(mailOnAndPendingBtn, /\bconnected\b/);
  assert.match(mailOnAndPendingBtn, /\bhas-pending\b/);
  assert.match(mailOnAndPendingBtn, /<span class="task-tool-status-dot" aria-hidden="true"><\/span><span class="task-tool-label">邮件<\/span><span class="task-tool-badge">3<\/span>/);

  // 3. browserActive: active desktop (incl. Go zero expires_at) or browser grant lights up; stopped/revoked/expired turns off.
  const now = Date.parse("2026-12-19T10:00:00Z");
  const activeDesktopZeroExpiry = hasActiveSharedControlTarget({
    desktop: {session: {id: "s-zero", expires_at: "0001-01-01T00:00:00Z"}},
    browser: {grants: [], session: null},
  }, now);
  assert.equal(activeDesktopZeroExpiry, true);
  const browserOnBtn = renderTaskToolButtons("", {browserActive: activeDesktopZeroExpiry})
    .match(/<button[^>]*data-task-tool="browser"[^>]*>.*?<\/button>/)?.[0] || "";
  assert.match(browserOnBtn, /\bconnected\b/);
  assert.match(browserOnBtn, /<span class="task-tool-status-dot" aria-hidden="true"><\/span><span class="task-tool-label">共享<\/span>/);

  assert.equal(hasActiveSharedControlTarget({
    desktop: {session: null},
    browser: {grants: [{status: "active", expires_at: "2026-12-19T11:00:00Z", session: {state: "ready"}}]},
  }, now), true);
  assert.equal(hasActiveSharedControlTarget({
    desktop: {session: null},
    browser: {grants: [{status: "revoked", expires_at: "2026-12-19T11:00:00Z", session: {state: "ready"}}]},
  }, now), false);
  assert.equal(hasActiveSharedControlTarget({
    desktop: {session: {id: "s-exp", expires_at: "2026-12-19T09:59:59Z"}},
    browser: {grants: [{status: "active", expires_at: "2026-12-19T09:59:59Z"}]},
  }, now), false);

  const browserOffBtn = renderTaskToolButtons("", {browserActive: false})
    .match(/<button[^>]*data-task-tool="browser"[^>]*>.*?<\/button>/)?.[0] || "";
  assert.doesNotMatch(browserOffBtn, /\bconnected\b/);
  assert.doesNotMatch(browserOffBtn, /task-tool-status-dot/);

  // 4. DOM sync helper: false -> true -> true (no duplicate dot) -> false, preserving pending badge.
  class FakeEl {
    constructor(tag, className = "", attrs = {}) {
      this.tagName = tag.toUpperCase();
      this._classes = new Set(className.split(/\s+/).filter(Boolean));
      this.attributes = new Map(Object.entries(attrs));
      this.children = [];
      this.parentNode = null;
      this.ownerDocument = fakeDoc;
      this.classList = {
        toggle: (name, force) => {
          const on = force === undefined ? !this._classes.has(name) : Boolean(force);
          if (on) this._classes.add(name);
          else this._classes.delete(name);
          return on;
        },
        contains: name => this._classes.has(name),
      };
    }
    set className(value) { this._classes = new Set(String(value).split(/\s+/).filter(Boolean)); }
    get className() { return [...this._classes].join(" "); }
    setAttribute(name, value) { this.attributes.set(name, String(value)); }
    getAttribute(name) { return this.attributes.get(name) ?? null; }
    appendChild(child) {
      child.parentNode = this;
      this.children.push(child);
      return child;
    }
    insertBefore(child, ref) {
      child.parentNode = this;
      const idx = this.children.indexOf(ref);
      if (idx >= 0) this.children.splice(idx, 0, child);
      else this.children.push(child);
      return child;
    }
    remove() {
      if (!this.parentNode) return;
      const idx = this.parentNode.children.indexOf(this);
      if (idx >= 0) this.parentNode.children.splice(idx, 1);
      this.parentNode = null;
    }
    matches(selector) {
      if (selector.startsWith(".")) return this._classes.has(selector.slice(1));
      const attrMatch = selector.match(/^\[([^=\]]+)="([^"]*)"\]$/);
      if (attrMatch) return this.attributes.get(attrMatch[1]) === attrMatch[2];
      return false;
    }
    querySelectorAll(selector) {
      const out = [];
      const walk = node => {
        for (const child of node.children) {
          if (child.matches(selector)) out.push(child);
          walk(child);
        }
      };
      walk(this);
      return out;
    }
    querySelector(selector) { return this.querySelectorAll(selector)[0] || null; }
  }
  const fakeDoc = {createElement: tag => new FakeEl(tag)};
  const rootEl = new FakeEl("div");
  const mailButton = new FakeEl("button", "icon-button task-tool-button has-pending", {"data-task-tool": "mail"});
  const iconEl = new FakeEl("span", "task-tool-icon", {"aria-hidden": "true"});
  const labelEl = new FakeEl("span", "task-tool-label");
  const badgeEl = new FakeEl("span", "task-tool-badge");
  mailButton.appendChild(iconEl);
  mailButton.appendChild(labelEl);
  mailButton.appendChild(badgeEl);
  rootEl.appendChild(mailButton);

  syncTaskToolConnected("mail", false, rootEl);
  assert.equal(mailButton.classList.contains("connected"), false);
  assert.equal(mailButton.querySelectorAll(".task-tool-status-dot").length, 0);
  assert.equal(mailButton.classList.contains("has-pending"), true);
  assert.equal(mailButton.querySelectorAll(".task-tool-badge").length, 1);

  syncTaskToolConnected("mail", true, rootEl);
  assert.equal(mailButton.classList.contains("connected"), true);
  assert.equal(mailButton.querySelectorAll(".task-tool-status-dot").length, 1);
  assert.deepEqual(mailButton.children.map(el => el.className), [
    "task-tool-icon",
    "task-tool-status-dot",
    "task-tool-label",
    "task-tool-badge",
  ]);
  assert.equal(mailButton.querySelector(".task-tool-status-dot").getAttribute("aria-hidden"), "true");

  // Idempotent on repeated true calls: never inserts duplicate dots.
  syncTaskToolConnectedButton(mailButton, true);
  assert.equal(mailButton.querySelectorAll(".task-tool-status-dot").length, 1);

  syncTaskToolConnected("mail", false, rootEl);
  assert.equal(mailButton.classList.contains("connected"), false);
  assert.equal(mailButton.querySelectorAll(".task-tool-status-dot").length, 0);
  assert.equal(mailButton.classList.contains("has-pending"), true);
  assert.equal(mailButton.querySelectorAll(".task-tool-badge").length, 1);

  // 5. main.ts wiring regressions: no hardware_resources fallback, passes all active flags, resets on task switch.
  const mainSource = await readFile(resolve(root, "src", "main.ts"), "utf8");
  assert.doesNotMatch(mainSource, /hardwareActive:\s*Boolean\(detail\.hardware\?\.length \|\| detail\.hardware_resources\?\.length\)/);
  assert.match(mainSource, /hardwareActive:\s*isTaskHardwareActive\(detail\.hardware\),\s*mailActive:\s*isTaskMailActive\(state\.taskMailOptions\),\s*browserActive:\s*state\.taskSharedControlActive/);
  assert.match(mainSource, /if \(!detail\.task\.read_only && detail\.task\.status !== "draft"\) \{\s*void probeTaskApps\(taskID\);\s*void probeTaskSharedControl\(detail, version\);/);
  assert.match(mainSource, /syncTaskHardwareIndicator\(detail\);/);
  assert.match(mainSource, /syncTaskSharedControlIndicator\(\);/);

  // 6. S2: runtime refresh never amplifies /desktop and /browser while SSE is live,
  // and throttles fallback polling to >=10s; auto_open alone never lights the top-bar dot.
  assert.equal(SHARED_CONTROL_FALLBACK_PROBE_MS >= 10_000, true);
  assert.equal(shouldRefreshSharedControlOnFallback({realtimeState: "live", lastProbeAt: 0, now: 50_000}), false);
  assert.equal(shouldRefreshSharedControlOnFallback({realtimeState: "connecting", lastProbeAt: 0, now: 50_000}), false);
  assert.equal(shouldRefreshSharedControlOnFallback({realtimeState: "fallback", lastProbeAt: 0, now: 50_000}), true);
  assert.equal(shouldRefreshSharedControlOnFallback({realtimeState: "fallback", lastProbeAt: 45_000, now: 50_000}), false);
  assert.equal(shouldRefreshSharedControlOnFallback({realtimeState: "fallback", lastProbeAt: 40_000, now: 50_000}), true);
  assert.equal(hasActiveSharedControlTarget({
    desktop: {session: null},
    browser: {auto_open: {enabled: true, profile_id: "p1"}, grants: [], session: null},
  }, now), false);
  assert.match(mainSource, /shouldRefreshSharedControlOnFallback\(\{/);
  assert.match(mainSource, /eventType\.startsWith\("browser_"\)/);
});
