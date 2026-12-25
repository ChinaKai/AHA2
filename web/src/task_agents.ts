import {formatDateTime} from "./date_time.js";
import {icon} from "./icons.js";
import {currentLocale, t, tr} from "./i18n.js";
import {CLAUDE_DEFAULT_EFFORT_LEVELS, DEFAULT_EFFORT_LEVELS, effortOptionsHTML, fastModeFieldHTML, isEffortToken, proxyOptionsHTML, runtimeBackendChoices, runtimeFieldsHTML, runtimeSelectionEffortLevels} from "./runtime_picker.js";
import type {RuntimeSelection} from "./runtime_picker.js";
import type {AgyAccount, ClaudeAccount, CodexAccount, ConversationItem, MCPServer, Model, Skill, MemoryState, MemoryView, MemoryWrite, Task, TaskGoalChange, TaskActivity, TaskAgent, TaskContextDetail, TaskDetail, TaskLine, TaskLiveInbox, TaskMemory, TaskUsageSummary, UsageGroup, Turn} from "./types.js";
import {stableTextSignature} from "./ui_helpers.js";

export type TaskRealtimeState = "connecting" | "live" | "fallback";

export function renderTaskReviewDecision(task: TaskDetail["task"], translate: (text: string) => string = text => text): string {
  if (task.review_decision !== "required" && task.review_decision !== "skipped") return "";
  const skipped = task.review_decision === "skipped";
  const label = translate(skipped ? "已跳过评审" : "需要评审");
  const detail = skipped ? task.review_reason : "";
  const audit = [skipped ? detail : task.review_task_id, task.review_decided_by, task.review_decided_at].filter(Boolean).join(" · ");
  return `<span class="task-review-decision" title="${escapeHTML(audit)}"><span class="status ${skipped ? "warn" : "info"}">${escapeHTML(label)}</span>${detail ? ` <span class="task-review-detail" data-i18n-ignore>${escapeHTML(detail)}</span>` : ""}</span>`;
}

export function renderReviewEvidence(detail: TaskDetail): string {
  if (detail.task.read_only) return "";
  const view = detail.memory?.view;
  const review = view?.review;
  const required = detail.task.review_decision === "required";
  const expected = detail.task.review_task_id;
  if (!review || expected && expected !== review.task_id) return required ? t("task.memory.unconfirmed") : "";
  const version = review.head?.slice(0, 10) || t("task.memory.headMissing");
  const verdict = review.verdict === "APPROVE" ? t("task.memory.approve")
    : review.verdict === "REQUEST_CHANGES" ? t("task.memory.changes") : t("task.memory.unconfirmed");
  const mismatch = review.head && view?.merge && review.head !== view.merge.source_head;
  const title = [verdict, review.code, version, mismatch ? t("task.memory.different") : ""].filter(Boolean).join(" · ");
  return `<button type="button" data-review-task="${escapeHTML(review.task_id)}" title="${escapeHTML(title)}">${escapeHTML(title)}</button>`;
}

// Local full date and minute (YYYY-MM-DD HH:MM): a multi-day cooldown must not
// read as "later today".
function clockLabel(value: Date): string {
  return formatDateTime(value, "minute");
}

// The primary's cooldown end as the server reported it, or null once it has
// passed on this clock (the server then treats the primary as usable).
function primaryCoolingUntil(agent: TaskAgent, now: number): Date | null {
  const raw = agent.model_slot?.primary_cooling_until;
  if (!raw) return null;
  const until = new Date(raw);
  return Number.isNaN(until.getTime()) || until.getTime() <= now ? null : until;
}

// Pet and channel-host Tasks stay on the model that last worked. The tag says
// which slot of the 0 → 1 → 2 → 3 chain the main Agent is on.
export function modelSlotTagHtml(agent: TaskAgent, now = Date.now()): string {
  const slot = agent.model_slot;
  if (!slot) return "";
  const label = slot.slot === 0 ? "主模型" : slot.slot > 0 ? `备用 ${slot.slot}` : "手选模型";
  const until = primaryCoolingUntil(agent, now);
  const title = [slot.primary_name ? `主模型：${slot.primary_name}` : "", until ? `主模型冷却至 ${clockLabel(until)}` : ""].filter(Boolean).join("，");
  return `<em class="model-slot-tag${slot.slot === 0 ? "" : " off-primary"}"${title ? ` title="${escapeHTML(title)}"` : ""}>${label}</em>`;
}

function taskWritable(task: TaskDetail["task"]): boolean {
  return task.status !== "completed" && !task.read_only && task.channel_retired !== true && task.read_only_reason !== "channel_retired";
}

// The task header's model-slot region (#task-model-slot): the main Agent's
// slot tag, the primary's cooldown end while it is cooling, and the "切回主模型"
// button once the primary is usable again. The button is a write, so completed
// and read-only Tasks only get the tag. A cooldown that ends on this clock
// shows the button without waiting for the server to report it.
export function renderTaskModelSlot(detail: TaskDetail, now = Date.now()): string {
  const main = (detail.agents || []).find(agent => agent.agent_id === "main");
  const slot = main?.model_slot;
  if (!main || !slot) return "";
  const until = primaryCoolingUntil(main, now);
  const expired = Boolean(slot.primary_cooling_until) && !until;
  const hint = slot.slot !== 0 && until
    ? `<small class="model-slot-hint" data-cooling-until="${until.getTime()}">主模型冷却至 ${clockLabel(until)}</small>` : "";
  const canReturn = slot.slot !== 0 && (slot.can_return_to_primary || expired) && taskWritable(detail.task);
  const button = canReturn
    ? `<button type="button" class="model-slot-return" data-model-return-primary title="主模型已可用，下一轮起切回">切回主模型</button>` : "";
  return `${modelSlotTagHtml(main, now)}${hint}${button}`;
}

export function visibleAgentText(value: string): string {
	return value.trim();
}

function escapeHTML(value: unknown): string {
  return String(value ?? "")
    .replaceAll("&", "&amp;")
    .replaceAll("<", "&lt;")
    .replaceAll(">", "&gt;")
    .replaceAll('"', "&quot;")
    .replaceAll("'", "&#039;");
}

function statusClass(status: string): string {
  if (["idle", "ready", "completed", "succeeded", "waiting_user"].includes(status)) return "good";
  if (["failed", "error", "cancelled"].includes(status)) return "bad";
  if (["active", "running", "starting", "preparing", "queued"].includes(status)) return "info";
  return "warn";
}

function statusLabel(status: string): string {
  const labels: Record<string, string> = {
    idle: "空闲",
    active: "执行中",
    completed: "已完成",
    failed: "失败",
    preparing: "准备中",
    queued: "排队",
    starting: "启动中",
    running: "执行中",
    waiting: "等待",
    succeeded: "成功",
    interrupted: "已中断",
    blocked: "阻塞",
    stalled: "停滞",
  };
  return labels[status] || status;
}

function timestampMs(value?: string | number): number {
  if (typeof value === "number") return Number.isFinite(value) ? value : 0;
  if (!value) return 0;
  if (/^\d+$/.test(value)) return Number(value);
  const parsed = new Date(value).getTime();
  return Number.isFinite(parsed) ? parsed : 0;
}

function durationMs(start?: string | number, end?: string | number): number {
  const startMs = timestampMs(start);
  const endMs = end ? timestampMs(end) : Date.now();
  return startMs > 0 && endMs > 0 ? Math.max(0, endMs - startMs) : 0;
}

export function formatDuration(ms: number): string {
  if (ms > 0 && ms < 1000) return `${Math.max(1, Math.round(ms))}ms`;
  const seconds = Math.max(0, Math.floor(ms / 1000));
  if (seconds < 60) return `${seconds}s`;
  return `${String(Math.floor(seconds / 60)).padStart(2, "0")}:${String(seconds % 60).padStart(2, "0")}`;
}

function liveElapsedAttributes(elapsedMs: number, running: boolean): string {
  return ` data-live-elapsed-ms="${Math.max(0, Math.round(elapsedMs))}" data-live-synced-at="${performance.now()}"${running ? ' data-live-running="true"' : ""}`;
}

export function isActiveTurn(status: string): boolean {
  return !["succeeded", "failed", "interrupted", "blocked"].includes(status);
}

// The running summary names the backend phase. A stall names the open tool:
// a command that has not exited is exactly what the owner needs to see.
function liveEventLabel(activity: TaskActivity | null | undefined): string {
  switch (activity?.phase) {
    case "queued": return t("round.activity.queued");
    case "preparing": return t("round.activity.preparing");
    case "session_wake": return t("round.activity.sessionWake");
    case "tool": return activity.tool_name?.trim() || t("round.activity.toolFallback");
    case "waiting_backend": {
      const tool = activity.tool_name?.trim();
      return tool ? t("round.activity.waitingTool", {tool}) : t("round.activity.waitingBackend");
    }
    case "retrying": return t("round.activity.retrying");
    case "finalizing": return t("round.activity.finalizing");
    case "thinking":
    default: return t("round.activity.thinking");
  }
}

function terminalRoundLabel(roundStatus: string, activity: TaskActivity | null | undefined): string {
  if (roundStatus === "completed") return t("round.summary.completed");
  if (roundStatus === "failed") return t("round.summary.failed");
  if (roundStatus === "interrupted") return t("round.summary.interrupted");
  if (activity?.phase === "done") return t("round.summary.completed");
  if (activity?.phase === "failed") return t("round.summary.failed");
  return statusLabel(roundStatus);
}

export function usageNumber(usage: Turn["usage"], key: string): number {
  const value = Number(usage?.[key] || 0);
  return Number.isFinite(value) ? value : 0;
}

export function compactNumber(value: number): string {
  if (!value) return "-";
  if (value >= 1_000_000) return `${(value / 1_000_000).toFixed(1)}M`;
  if (value >= 1_000) return `${(value / 1_000).toFixed(1)}K`;
  return String(Math.round(value));
}

export function formatTaskHeaderAgents(
  collaborationMode?: string,
  agentsCount?: number,
  maxAgents?: number,
): string {
  const mode = collaborationMode || "auto";
  if (mode === "single") return "single";
  const limit = Math.max(1, Number(maxAgents || 3));
  const existing = Math.max(0, Number(agentsCount ?? 0));
  return `${mode} · ${existing}/${limit} Agents`;
}

export interface TurnTokenUsage {
  input: number;
  output: number;
  contextTokens: number;
}

// Per-Turn token usage strictly isolated from session-cumulative context metrics.
// Codex includes cached tokens in input_tokens. Claude, agy and DSH report
// uncached input_tokens separately from cache read/creation tokens.
export function turnTokenUsage(usage: Turn["usage"], backend = ""): TurnTokenUsage {
  const rawInput = usageNumber(usage, "input_tokens");
  const cachedInput = usageNumber(usage, "cached_input_tokens");
  const cacheRead = usageNumber(usage, "cache_read_input_tokens");
  const cacheWrite = usageNumber(usage, "cache_creation_input_tokens");
  const normalizedBackend = backend.trim().toLowerCase();
  const separateCacheInput = normalizedBackend === "claude" || normalizedBackend === "dsh" || normalizedBackend === "agy"
    || (!normalizedBackend && (cacheRead > 0 || cacheWrite > 0));
  const subtractCached = !separateCacheInput && (
    normalizedBackend === "codex"
      ? (cachedInput > 0 || cacheWrite > 0)
      : (cachedInput > 0 && rawInput >= cachedInput)
  );
  const input = subtractCached
    ? Math.max(0, rawInput - cachedInput - cacheWrite)
    : Math.max(0, rawInput);
  return {
    input,
    output: Math.max(0, usageNumber(usage, "output_tokens")),
    contextTokens: Math.max(0, usageNumber(usage, "context_tokens")),
  };
}

export interface ContextUsageSummary {
  total: number;
  uncachedInput: number;
  cached: number;
  cacheRead: number;
  cacheWrite: number;
  output: number;
  reasoning: number;
}

// Normalizes session cumulative counters so Total >= Cached and the breakdown
// (uncached input + cached + output) stays self-consistent across backends.
export function summarizeContextUsage(metrics: TaskContextDetail["context"]["metrics"] = {}): ContextUsageSummary {
  const rawTotal = Math.max(0, Number(metrics.total_tokens || 0));
  const output = Math.max(0, Number(metrics.output_tokens || 0));
  const reasoning = Math.max(0, Number(metrics.reasoning_output_tokens || 0));
  if (metrics.uncached_input_tokens !== undefined) {
    const uncachedInput = Math.max(0, Number(metrics.uncached_input_tokens || 0));
    const cacheRead = Math.max(0, Number(metrics.cache_read_tokens ?? 0));
    const cacheWrite = Math.max(0, Number(metrics.cache_write_tokens ?? 0));
    const cached = Math.max(Math.max(0, Number(metrics.cached_input_tokens || 0)), cacheRead + cacheWrite);
    return {
      total: Math.max(rawTotal, uncachedInput + cached + output),
      uncachedInput,
      cached,
      cacheRead,
      cacheWrite,
      output,
      reasoning,
    };
  }
  const rawInput = Math.max(0, Number(metrics.input_tokens || 0));
  const cached = Math.max(0, Number(metrics.cached_input_tokens || 0));
  const codexInclusive = cached > 0 && rawInput >= cached && rawTotal > 0 && rawTotal <= rawInput + output + 1;
  const uncachedInput = codexInclusive ? Math.max(0, rawInput - cached) : rawInput;
  return {
    total: Math.max(rawTotal, uncachedInput + cached + output),
    uncachedInput,
    cached,
    cacheRead: cached,
    cacheWrite: 0,
    output,
    reasoning,
  };
}

function metricNumber(value: number): string {
  return Number.isFinite(value) && value > 0 ? new Intl.NumberFormat("en-US").format(Math.round(value)) : "0";
}

function metricBytes(value: number): string {
  if (!Number.isFinite(value) || value <= 0) return t("context.unknown");
  if (value < 1024) return `${metricNumber(value)} B`;
  if (value < 1024 * 1024) return `${(value / 1024).toFixed(1)} KB`;
  return `${(value / 1024 / 1024).toFixed(2)} MB`;
}

function usagePercent(value: number): string {
  return (100 * Math.max(0, Math.min(1, Number(value) || 0))).toFixed(1) + "%";
}

function renderUsageRow(row: UsageGroup, label: string, detail = ""): string {
  const share = usagePercent(row.share);
  const tokens = t("usage.breakdown", {
    input: metricNumber(row.uncached_input_tokens), read: metricNumber(row.cache_read_tokens),
    write: metricNumber(row.cache_write_tokens), output: metricNumber(row.output_tokens),
  });
  return `<div class="ctx-usage-row">
    <div><b data-i18n-ignore title="${escapeHTML(detail || label)}">${escapeHTML(label)}</b><strong>${share}</strong></div>
    <progress class="context-meter" max="1" value="${Math.max(0, Math.min(1, Number(row.share) || 0))}" aria-label="${escapeHTML(label)}"></progress>
    <small>${t("usage.turns", {count: metricNumber(row.turn_count)})} · ${metricNumber(row.total_tokens)} tokens</small>
    <small>${tokens}</small>
  </div>`;
}

export function renderTaskUsage(summary?: TaskUsageSummary): string {
  if (!summary) return "";
  const clock = summary.current || summary;
  const speed = clock.basis === "model" ? clock.model_tps : clock.effective_tps;
  const speedLabel = clock.estimated ? "usage.live" : clock.basis === "model" ? "usage.model"
    : clock.basis === "effective" ? "usage.effective" : "usage.speed";
  const rate = Number.isFinite(speed) && speed > 0 ? speed.toFixed(1) : "—";
  const hasInput = summary.uncached_input_tokens + summary.cache_read_tokens + summary.cache_write_tokens > 0;
  const models = (summary.by_model || []).map(row => {
    const name = row.model_name || row.wire_model || row.model_id || t("usage.noModel");
    const label = [name, row.backend].filter(Boolean).join(" · ");
    return renderUsageRow(row, label, [row.model_id, row.wire_model].filter(Boolean).join(" · "));
  }).join("");
  const byAgent = summary.by_agent || [];
  const agents = byAgent.length > 1 ? byAgent.map(row => renderUsageRow(row, row.agent_id)).join("") : "";
  const phases = [
    [t("usage.startup"), clock.startup_ms || undefined],
    [t("usage.active"), clock.model_active_ms || undefined],
    [t("usage.tools"), clock.model_active_ms || clock.tool_wait_ms ? clock.tool_wait_ms : undefined],
    [t("usage.elapsed"), clock.effective_ms || undefined],
  ] as const;
  return `<details id="ctx-task-usage" class="ctx-task-usage">
    <summary>
      <span>${t("usage.lifetime")}<strong>${metricNumber(summary.total_tokens)}</strong></span>
      <span>${t("usage.hit")}<strong>${hasInput ? usagePercent(summary.cache_hit_ratio) : "—"}</strong></span>
      <span>${t(speedLabel)}<strong>${rate} TPS</strong></span>
    </summary>
    ${models ? `<h4>${t("usage.models")}</h4>${models}` : ""}
    ${agents ? `<h4>${t("usage.agents")}</h4>${agents}` : ""}
    <h4>${t(summary.current ? "usage.currentTime" : "usage.time")}</h4>
    <div class="ctx-usage-time">${phases.map(([label, ms]) =>
      `<span>${label} <b>${ms === undefined ? "—" : formatDuration(ms)}</b></span>`
    ).join("")}</div>
    ${clock.longest_tool_ms ? `<p class="ctx-longest-wait">${t("usage.longest")} · <code>${escapeHTML(clock.longest_tool || t("round.activity.toolFallback"))}</code> · ${formatDuration(clock.longest_tool_ms)}</p>` : ""}
    <small>${t(clock.estimated ? "usage.liveNote" : "usage.note")}</small>
  </details>`;
}

export function renderContextMetrics(context: TaskContextDetail["context"], sessionActionDisabled = false): string {
  const metrics = context.metrics || {};
  const controlsDisabled = sessionActionDisabled || !metrics.session_active;
  const sessionID = String(metrics.session_id || "");
  const percent = Number(metrics.context_percent ?? context.context_percent ?? 0);
  const contextTokens = Number(metrics.context_tokens || context.usage?.context_tokens || 0);
  const contextWindow = Number(metrics.context_window || context.context_window || 0);
  const inconsistent = usageNumber(context.usage, "context_inconsistent") > 0;
  const contextCollected = !inconsistent && contextTokens > 0 && metrics.context_collected !== false;
  const windowValue = contextCollected
    ? (contextWindow > 0 ? `${percent.toFixed(1)}%` : compactNumber(contextTokens))
    : t("context.uncollected");
  const windowDetail = contextCollected
    ? (contextWindow > 0 ? `${compactNumber(contextTokens)} / ${compactNumber(contextWindow)}` : t("context.windowUnknown", {count: compactNumber(contextTokens)}))
    : (contextWindow > 0 ? t("context.uncollectedWithWindow", {window: compactNumber(contextWindow)}) : t("context.uncollectedDetail"));
  const meterPercent = contextCollected && contextWindow > 0 ? Math.max(0, Math.min(100, percent)) : 0;
  const summary = summarizeContextUsage(metrics);
  const cachedDetail = summary.cacheWrite > 0
    ? t("context.cachedBreakdown", {read: compactNumber(summary.cacheRead), write: compactNumber(summary.cacheWrite)})
    : t("context.cachedDetail");
  const outputDetail = summary.reasoning > 0
    ? t("context.outputReasoning", {count: compactNumber(summary.reasoning)})
    : t("context.outputDetail");
  const rows = [
    [t("context.total"), metricNumber(summary.total), t("context.totalDetail")],
    [t("context.uncachedInput"), metricNumber(summary.uncachedInput), t("context.uncachedInputDetail")],
    [t("context.cached"), metricNumber(summary.cached), cachedDetail],
    [t("context.output"), metricNumber(summary.output), outputDetail],
  ];
  const sessionLabel = t(metrics.session_exists ? "context.sessionFile" : "context.sessionUnavailable");
  const windowCap = contextWindow > 0 ? t("context.windowCap", {window: compactNumber(contextWindow)}) : "";
  return `<section class="ctx-window-card">
    <div class="ctx-window-head">
      <div class="ctx-window-title"><small>${t("context.windowTitle")}</small><strong>${escapeHTML(windowValue)}</strong></div>
      <span class="ctx-window-detail">${escapeHTML(contextCollected && windowCap ? windowCap : windowDetail)}</span>
    </div>
    <progress class="context-meter" max="100" value="${meterPercent.toFixed(1)}"></progress>
    ${contextCollected ? `<div class="ctx-window-foot"><span>${escapeHTML(windowDetail)}</span></div>` : ""}
  </section>
  <div class="ctx-section-head"><strong>${t("context.sessionTotalsTitle")}</strong><small>${t("context.sessionTotalsNote")}</small></div>
  <section class="ctx-token-grid">${rows.map(([label, value, detail]) =>
    `<div><small>${label}</small><strong>${value}</strong><span>${detail}</span></div>`
  ).join("")}</section>
  <section class="ctx-control-card">
    <div class="ctx-control-head">
      <strong>${t("context.sessionControl")}</strong>
      <small>${escapeHTML(context.agent_id || "main")} · ${metricBytes(Number(metrics.session_size_bytes || 0))} · ${sessionLabel}</small>
    </div>
    ${sessionID ? `<div class="session-id-row"><code class="session-id" title="${escapeHTML(sessionID)}">${escapeHTML(sessionID)}</code><button type="button" class="icon-button" data-copy-session-id="${escapeHTML(sessionID)}" title="${t("context.copySession")}" aria-label="${t("context.copySession")}">${icon("copy")}</button></div>` : ""}
    <div class="ctx-session-actions"><button type="button" data-session-action="compact" ${controlsDisabled ? "disabled" : ""}>${t("task.action.compact")}</button><button type="button" data-session-action="reset" class="danger" ${controlsDisabled ? "disabled" : ""}>${t("task.action.reset")}</button></div>
  </section>`;
}

export function renderLiveInbox(inbox?: TaskLiveInbox): string {
  if (!inbox) return "";
  const heading = t("context.inbox.title");
  const lookup = (key: string, fallback: string) => t(key) === key ? t(fallback) : t(key);
  const turn = lookup(`context.inbox.turn.${inbox.turn_status}`, "context.unknown");
  const turnLine = t("context.inbox.turnState", {state: turn});
  if (!inbox.count) {
    return `<section class="ctx-live-inbox"><strong>${heading}</strong> <span>${t("context.inbox.empty")} · ${turnLine}</span></section>`;
  }
  const elapsed = (at?: string) => {
    const ms = durationMs(at);
    return `<span${liveElapsedAttributes(ms, Boolean(at))}>${formatDuration(ms)}</span>`;
  };
  const rows = inbox.items.map(item => {
    const source = lookup(`context.inbox.source.${item.wake_kind || item.source_kind}`, "context.inbox.source.other");
    const status = item.status === "claimed_in_turn" ? t("context.inbox.claimed") : item.defer_reason
      ? t("context.inbox.deferred", {reason: lookup(`context.inbox.reason.${item.defer_reason}`, "context.inbox.reason.source_not_live")})
      : t("context.inbox.pending");
    return `<li class="ctx-live-inbox-row">
      <strong>${source}</strong><span class="ctx-live-inbox-preview" data-i18n-ignore title="${escapeHTML(item.preview)}">${escapeHTML(item.preview) || t("context.inbox.noPreview")}</span>
      <time datetime="${escapeHTML(item.created_at)}">${escapeHTML(formatDateTime(item.created_at))}</time>
      <span>${t("context.inbox.waited", {age: elapsed(item.created_at)})}</span><span>${status}</span>
    </li>`;
  }).join("");
  const more = inbox.count > inbox.items.length ? `<small>${t("context.inbox.more", {count: inbox.items.length})}</small>` : "";
  return `<details id="ctx-live-inbox" class="ctx-live-inbox"><summary>${heading} <span>${t("context.inbox.summary", {count: inbox.count, age: elapsed(inbox.oldest_at), turn: turnLine})}</span></summary>
    <ul class="ctx-live-inbox-list">${rows}</ul>${more}</details>`;
}

export function hasCollectedContext(turn: Turn): boolean {
  const usage = turn.usage;
  return usageNumber(usage, "context_tokens") > 0 && !usageNumber(usage, "context_inconsistent");
}

export function contextPercent(turn: Turn): number {
  const window = Number(turn.context_window || 0);
  if (!window || !hasCollectedContext(turn)) return 0;
  const contextTokens = usageNumber(turn.usage, "context_tokens");
  return Math.max(0, Math.min(100, contextTokens / window * 100));
}

export function latestAgentTurns(turns: Turn[]): Turn[] {
  const latest = new Map<string, Turn>();
  for (const turn of turns || []) {
    const current = latest.get(turn.agent_id);
    if (!current || turn.generation > current.generation ||
      (turn.generation === current.generation && turn.attempt >= current.attempt)) {
      latest.set(turn.agent_id, turn);
    }
  }
  return [...latest.values()].sort((left, right) =>
    left.agent_id === "main" ? -1 : right.agent_id === "main" ? 1 : left.agent_id.localeCompare(right.agent_id)
  );
}

// A duration is a reason to re-read the authoritative detail. It cannot
// decide the Round state, especially with retries or other Agents running.
export function hasTurnConflict(detail: TaskDetail, items: ConversationItem[]): boolean {
  const active = latestAgentTurns(detail.turns).filter(turn => isActiveTurn(turn.status));
  return items.some(item => {
    if (item.kind !== "turn_duration" || !item.turn_id || item.task_id !== detail.task.id) return false;
    const data = item.payload || {};
    return !isActiveTurn(String(data.status)) && active.some(turn =>
      turn.id === item.turn_id && (!item.round_id || item.round_id === turn.round_id)
      && (!item.stream_agent_id || item.stream_agent_id === turn.agent_id)
      && (!data.agent_id || data.agent_id === turn.agent_id)
      && (data.attempt == null || Number(data.attempt) === turn.attempt)
      && (data.generation == null || Number(data.generation) === turn.generation));
  });
}

export function shouldHideIdleRoundCard(
  detail: TaskDetail,
  conversationItems: ConversationItem[] = [],
  selectedAgentID = "",
): boolean {
  if (!conversationItems.length) return false;
  const round = detail.latest_round;
  const turns = latestAgentTurns(detail.turns || []);
  if (!round || !turns.length) return false;
  if (round.status && round.status !== "completed" && round.status !== "succeeded") return false;
  if (turns.some(turn => turn.status !== "succeeded")) return false;
  const multi = turns.length > 1;
  const focus = (multi ? turns.find(turn => turn.agent_id === selectedAgentID) : undefined)
    || turns.find(turn => turn.agent_id === "main")
    || turns[0];
  const lastDuration = [...conversationItems].reverse().find(item => item.kind === "turn_duration");
  if (!lastDuration) return false;
  const payload = lastDuration.payload || {};
  if (payload.status && payload.status !== "succeeded") return false;
  if (lastDuration.turn_id && focus.id && lastDuration.turn_id === focus.id) return true;
  if (Number(payload.turn_sequence || 0) > 0 && Number(payload.turn_sequence) === Number(focus.sequence || 0)) return true;
  return conversationItems[conversationItems.length - 1]?.kind === "turn_duration";
}

export function renderAgentTurnCard(
  detail: TaskDetail,
  realtimeState: TaskRealtimeState,
  _contextMetrics?: TaskContextDetail["context"]["metrics"],
  selectedAgentID = "",
  options: {conversationItems?: ConversationItem[]; canInterrupt?: boolean} = {},
): string {
  const round = detail.latest_round;
  const turns = latestAgentTurns(detail.turns || []);
  if (!round || !turns.length) {
    // A completed Task will not turn the next message into work on its own, so
    // the placeholder must not promise a new Turn.
    if (detail.task.status === "completed") {
      return "";
    }
    return `<section class="agent-turn-card empty-turn"><strong>等待下一轮</strong><small>新消息将创建 Agent Turn</small></section>`;
  }
  if (shouldHideIdleRoundCard(detail, options.conversationItems, selectedAgentID)) {
    return "";
  }
  const active = turns.filter(turn => isActiveTurn(turn.status));
  const failure = [...turns].reverse().find(turn => turn.status === "failed" || turn.status === "blocked");
  const roundElapsed = Number(round.elapsed_ms || durationMs(
    round.started_at_ms || round.started_at || round.created_at_ms || round.created_at,
    round.finished_at_ms || round.finished_at,
  ));
  const multi = turns.length > 1;
  const selectedTurn = multi ? turns.find(turn => turn.agent_id === selectedAgentID) : undefined;
  const rows = turns.map(turn => {
    const collected = hasCollectedContext(turn);
    const percent = collected ? contextPercent(turn) : 0;
    const stalled = isActiveTurn(turn.status) && timestampMs(turn.stalled_at_ms || turn.stalled_at) > 0;
    const state = stalled ? "stalled" : turn.attempt > 1 && isActiveTurn(turn.status) ? "retrying" : turn.status;
    const elapsed = Number(turn.elapsed_ms || durationMs(
      turn.started_at_ms || turn.started_at || turn.queued_at_ms || turn.queued_at,
      turn.finished_at_ms || turn.finished_at,
    ));
    const picked = multi && turn.agent_id === selectedAgentID;
    return `<div class="agent-turn-row${picked ? " selected" : ""}"${picked ? ' aria-current="true"' : ""}>
      <strong>${escapeHTML(turn.agent_id)}</strong>
      <span class="agent-state ${statusClass(state)}">${escapeHTML(state)}</span>
      <time${liveElapsedAttributes(elapsed, isActiveTurn(turn.status))}>${formatDuration(elapsed)}</time>
      <progress class="context-meter" max="100" value="${percent.toFixed(1)}"></progress>
      <code>${collected && percent > 0 ? `ctx ${percent.toFixed(1)}%` : escapeHTML(t("context.uncollected"))}</code>
      ${turn.attempt > 1 ? `<small>Attempt ${turn.attempt}</small>` : "<small></small>"}
    </div>`;
  }).join("");
  const focus = selectedTurn || active.find(turn => turn.agent_id === "main") || active[0] || turns[0];
  const usage = focus.usage || {};
  const focusAgent = (detail.agents || []).find(agent => agent.agent_id === focus.agent_id);
  // Strictly isolate per-Turn token usage from session-cumulative context metrics.
  const turnTokens = turnTokenUsage(usage, focusAgent?.backend || "");
  const focusWindow = Number(focus.context_window || 0);
  const focusContextCollected = hasCollectedContext(focus);
  const focusContextDisplay = focusContextCollected
    ? `${compactNumber(turnTokens.contextTokens)} / ${focusWindow > 0 ? compactNumber(focusWindow) : t("context.unknown")}`
    : (focusWindow > 0 ? `${t("context.uncollected")} / ${compactNumber(focusWindow)}` : t("context.uncollected"));
  const activity = detail.activity || null;
  // In a multi-Agent round the summary describes one Agent: the selected one, or
  // the focus Agent when the selection has no Turn this round. Activity is
  // server-wide for the Task, so it only counts when it belongs to that Agent;
  // otherwise another Agent's tool name would read as this Agent's.
  const subjectActive = multi ? isActiveTurn(focus.status) : active.length > 0;
  const subjectOwnsActivity = !multi || !activity?.agent_id || activity.agent_id === focus.agent_id;
  const liveActivity = subjectActive && subjectOwnsActivity && activity && activity.phase !== "done" && activity.phase !== "failed" ? activity : null;
  const activityElapsed = Number(liveActivity?.elapsed_ms);
  const focusElapsed = Number(focus.elapsed_ms || durationMs(
    focus.started_at_ms || focus.started_at || focus.queued_at_ms || focus.queued_at,
    focus.finished_at_ms || focus.finished_at,
  ));
  const stepElapsed = Number.isFinite(activityElapsed) && activityElapsed >= 0 ? activityElapsed : focusElapsed;
  const turnNumber = Number(focus.sequence || round.sequence || 0);
  // Both clocks tick every second through updateLiveDurations. The live region
  // only wraps the event word, so the clocks are never announced repeatedly.
  const subjectName = multi && (selectedTurn || active.length)
    ? `<strong class="round-summary-agent">${escapeHTML(focus.agent_id)}</strong><span class="round-summary-sep">·</span>` : "";
  const summaryLine = multi && !selectedTurn && !active.length && selectedAgentID
    ? `<span class="round-summary-phase"><strong class="round-summary-agent">${escapeHTML(selectedAgentID)}</strong><span class="round-summary-sep">·</span>${t("round.summary.noTurn")}<span class="round-summary-sep">·</span><time class="round-total-time" data-round-time="total">${formatDuration(roundElapsed)}</time></span>`
    : multi && !subjectActive
    ? `<span class="round-summary-phase">${subjectName}${escapeHTML(terminalRoundLabel(focus.status === "succeeded" ? "completed" : focus.status, null))}<span class="round-summary-sep">·</span><time class="round-total-time" data-round-time="total">${formatDuration(focusElapsed)}</time></span>`
    : subjectActive
    ? `<span class="round-summary-phase">${subjectName}<span class="round-activity" data-round-event="${escapeHTML(liveActivity?.phase || "thinking")}" role="status" aria-live="polite"><span class="round-activity-text">${escapeHTML(liveEventLabel(liveActivity))}</span></span><span class="round-summary-sep">·</span><span class="round-time-pair"><small>${escapeHTML(t("round.time.step"))}</small><time class="round-step-time" data-round-time="step"${liveElapsedAttributes(stepElapsed, true)}>${formatDuration(stepElapsed)}</time></span><span class="round-summary-sep">·</span><span class="round-time-pair"><small>${escapeHTML(t("round.time.total"))}</small><time class="round-total-time" data-round-time="total"${liveElapsedAttributes(roundElapsed, true)}>${formatDuration(roundElapsed)}</time></span></span>`
    : `<span class="round-summary-phase">${escapeHTML(terminalRoundLabel(round.status, activity))}<span class="round-summary-sep">·</span><time class="round-total-time" data-round-time="total">${formatDuration(roundElapsed)}</time></span>`;
  const interruptButton = active.length > 0 && options.canInterrupt !== false && taskWritable(detail.task)
    ? `<button type="button" class="turn-interrupt-button" data-interrupt-round="${escapeHTML(round.id)}" title="${escapeHTML(t("round.interruptTitle"))}">${escapeHTML(t("round.interrupt"))}</button>`
    : "";
  return `<section class="agent-turn-card ${active.length ? "active" : ""}">
    <div class="agent-turn-bar">
      <details>
        <summary><span>Turn ${turnNumber} · ${summaryLine}</span><small>${turns.length} Agents · ${active.length} active</small><code data-round-channel class="round-channel ${realtimeState}">${realtimeState === "live" ? "SSE" : realtimeState === "fallback" ? "2s" : "..."}</code></summary>
        <div class="agent-turn-rows">${rows}</div>
        <div class="turn-stage-grid">
          <span><small>${t("conversation.turn.queue")}</small><strong>${formatDuration(Number(focus.queue_duration_ms || 0))}</strong></span>
          <span><small>${t("conversation.turn.context")}</small><strong>${formatDuration(Number(focus.context_prepare_duration_ms || 0))}</strong></span>
          <span><small>${t("conversation.turn.session")}</small><strong>${formatDuration(Number(focus.session_wake_duration_ms || 0))}</strong></span>
          <span><small>${t("conversation.turn.backend")}</small><strong>${formatDuration(Number(focus.backend_start_duration_ms || 0))}</strong></span>
          <span><small>${t("conversation.turn.active")}</small><strong${liveElapsedAttributes(Number(focus.active_duration_ms || 0), isActiveTurn(focus.status) && Boolean(focus.first_event_at_ms || focus.first_event_at))}>${formatDuration(Number(focus.active_duration_ms || 0))}</strong></span>
          <span><small>${t("conversation.turn.finalize")}</small><strong>${formatDuration(Number(focus.finalize_duration_ms || 0))}</strong></span>
        </div>
        <div class="turn-stage-grid turn-token-grid">
          <span><small>${t("round.tokens.input")}</small><strong>${compactNumber(turnTokens.input)}</strong></span>
          <span><small>${t("round.tokens.output")}</small><strong>${compactNumber(turnTokens.output)}</strong></span>
          <span><small>${t("round.tokens.context")}</small><strong>${escapeHTML(focusContextDisplay)}</strong></span>
        </div>
        ${timestampMs(focus.stalled_at_ms || focus.stalled_at) > 0 ? `<div class="turn-stalled-note"><strong>等待 Backend 流事件</strong><span>可能处于模型推理、网络重连或上游排队，AHA 会在空闲超时后中断并自动重试一次；有工具未退出时，静默满 30 分钟才取消本轮。</span></div>` : ""}
        ${failure ? `<div class="turn-failure"><strong>${escapeHTML(failure.agent_id)} 失败</strong><span>${escapeHTML(failure.error || "Backend 执行失败，未返回详细原因")}</span></div>` : ""}
      </details>
      ${interruptButton}
    </div>
  </section>`;
}

function agentSummary(agent: TaskAgent): string {
  const runtime = [agent.backend, agent.model_name || agent.model_id, agent.agy_account_name, agent.claude_account_name].filter(Boolean).join(" · ");
  return runtime || (agent.inherit_main ? "继承 Main 配置" : "等待配置");
}

export function renderTaskAgentSelectors(
  detail: TaskDetail,
  selectedAgentID: string,
  variant: "desktop" | "mobile",
): string {
  const agents = detail.agents || [];
  if (!agents.length) return "<p>尚无 Agent</p>";
  return agents.map(agent => `<div class="task-agent-selector ${variant} ${agent.agent_id === selectedAgentID ? "selected" : ""}">
    <button type="button" data-agent-select="${escapeHTML(agent.agent_id)}">
      <span><strong>${escapeHTML(agent.agent_id)}</strong><small>${escapeHTML(agentSummary(agent))}</small></span>
      <span class="agent-selector-state ${statusClass(agent.status)}">${statusLabel(agent.status)}</span>
      ${agent.unread_count ? `<b>${agent.unread_count > 99 ? "99+" : agent.unread_count}</b>` : ""}
    </button>
    <button type="button" data-agent-config="${escapeHTML(agent.agent_id)}" class="icon-button" title="编辑 Agent 配置">${icon("edit")}</button>
  </div>`).join("");
}

export function renderTaskContextSummary(detail: TaskDetail): string {
  return latestAgentTurns(detail.turns || []).map(turn => {
    const percent = contextPercent(turn);
    return `${escapeHTML(turn.agent_id)} · ${hasCollectedContext(turn) && percent > 0 ? `ctx ${percent.toFixed(1)}%` : escapeHTML(t("context.uncollected"))}`;
  }).join("<br>") || "-";
}

function memoryTime(value?: string): string {
  return formatDateTime(value, "minute");
}

function memoryMeta(...parts: (string | undefined)[]): string {
  return parts.filter(Boolean).map(part => escapeHTML(part!)).join(" · ");
}

function memorySource(write?: MemoryWrite): string {
  return memoryMeta(t("task.memory.agentNote"), write?.sequence ? `Turn #${write.sequence}` : "", memoryTime(write?.at) || t("task.memory.unknown"));
}

function renderTaskLines(lines: TaskLine[]): string {
  if (!lines.length) return "";
  const active = lines.filter(line => line.state !== "closed");
  const closed = lines.filter(line => line.state === "closed");
  const list = (items: TaskLine[]) => items.length ? `<ul class="memory-list">${items.map(line => {
    const owner = line.owner === "other" && line.who ? line.who : t(`task.memory.${line.owner}`);
    const updated = memoryTime(line.updated_at);
    return `<li><strong data-i18n-ignore>${escapeHTML(line.title)}</strong> · ${escapeHTML(t(`task.memory.${line.state}`))}
      <div>${t("task.memory.responsible")} <span data-i18n-ignore>${escapeHTML(owner)}</span>
        ${line.turn_sequence ? ` · Turn #${escapeHTML(String(line.turn_sequence))}` : ""}
        ${updated ? `<time datetime="${escapeHTML(line.updated_at)}">${escapeHTML(updated)}</time>` : ` · ${t("task.memory.unknown")}`}</div>
      ${line.step ? `<div>${t("task.memory.step")} <span data-i18n-ignore>${escapeHTML(line.step)}</span></div>` : ""}
      ${line.blocker ? `<div>${t("task.memory.blocker")} <span data-i18n-ignore>${escapeHTML(line.blocker)}</span></div>` : ""}
      ${line.plan ? `<div>${t("task.memory.plan")} <span data-i18n-ignore>${escapeHTML(line.plan)}</span></div>` : ""}</li>`;
  }).join("")}</ul>` : "";
  return `<section class="memory-section memory-lines"><header><strong>${t("task.memory.lines")}</strong></header>${list(active)}
    ${closed.length ? `<details><summary>${t("task.memory.closedCount", {count: closed.length})}</summary>${list(closed)}</details>` : ""}</section>`;
}

function renderMemoryFacts(view: MemoryView): string {
  const state = (value: string) => tr(({draft: "草稿", cancelled: "已取消", waiting_user: "等待输入"} as Record<string, string>)[value] || statusLabel(value));
  const facts = [memoryMeta(t("task.memory.system"), state(view.task_status), memoryTime(view.task_at))];
  const {last_main: last, current_main: current, review, merge} = view;
  if (current) facts.push(memoryMeta(t("task.memory.now"), `Main #${current.sequence}`, state(current.status)));
  if (last) facts.push(memoryMeta(t("task.memory.last"), `Main #${last.sequence}`, state(last.status), memoryTime(last.finished_at)));
  if (view.review_decision) {
    facts.push(memoryMeta(tr(view.review_decision === "skipped" ? "已跳过评审" : "需要评审"), review?.task_id === view.review_task_id ? review?.code : "", memoryTime(view.review_decided_at)));
  }
  const evidence = (heading: string, detail: string) =>
    `<details class="memory-evidence"><summary>${heading}</summary><div>${detail}</div></details>`;
  if (review) {
    const verdict = review.verdict === "APPROVE" ? "approve" : review.verdict === "REQUEST_CHANGES" ? "changes" : "unconfirmed";
    facts.push(evidence(
      memoryMeta(t("task.memory.reviewTask"), review.code || review.task_id, state(review.status), t(`task.memory.${verdict}`), review.head?.slice(0, 10) || t("task.memory.headMissing"), memoryTime(review.at)),
      memoryMeta(review.task_id, review.head),
    ));
  }
  if (merge) {
    const from = merge.source_head.slice(0, 10);
    const to = merge.target_head.slice(0, 10);
    facts.push(evidence(
      memoryMeta(t("task.memory.merged"), merge.strategy, t("task.memory.count", {count: merge.commits}), merge.source_head === merge.target_head ? from : `${from} → ${to}`, memoryTime(merge.at)),
      memoryMeta(`${merge.source_head} → ${merge.target_head}`),
    ));
    if (review?.head && review.head !== merge.source_head) facts.push(t("task.memory.different"));
  }
  if (last?.status && last.status !== "succeeded") facts.push(t("task.memory.interrupted"));
  return `<div class="memory-facts" data-i18n-ignore>${facts.map(text => `<div>${text}</div>`).join("")}</div>`;
}

function goalTimeline(events: TaskGoalChange[]): TaskGoalChange[][] {
  const groups: TaskGoalChange[][] = [];
  for (const event of events) {
    const prior = groups.at(-1);
    const agent = prior?.[0];
    if (prior?.length === 1 && agent?.turn_id && !event.turn_id && agent.change_type === "complete" && event.change_type === "complete" &&
        agent.task_id === event.task_id && agent.goal_after && agent.goal_after === event.goal_after && (!event.goal_before || event.goal_before === agent.goal_after)) {
      prior.push(event);
    } else {
      groups.push([event]);
    }
  }
  return groups.reverse();
}

// Older servers supply only a shared write time and the latest round. That
// time cannot date individual fields or resurrect actions across a reopen.
function legacyMemoryView(memory: TaskMemory, turns: Turn[], task?: Task): MemoryView {
  const main = turns.filter(turn => turn.agent_id === "main").sort((a, b) => b.sequence - a.sequence);
  const terminal = ["succeeded", "failed", "interrupted", "blocked"];
  const last = main.find(turn => (!turn.status || terminal.includes(turn.status)) && memoryTime(turn.finished_at));
  const current = main.find(turn => turn.status && !terminal.includes(turn.status) && (!last || turn.sequence > last.sequence));
  const closed = ["completed", "cancelled"].includes(task?.status || "") || memory.goal_history?.some(e => !e.turn_id && ["complete", "reopen"].includes(e.change_type));
  const field = closed ? "history" : "unknown";
  return {
    task_status: task?.status || "", task_at: task?.updated_at, last_main: last, current_main: current,
    stale: !!last && last.id !== memory.status_turn_id && (!current || current.id !== memory.status_turn_id),
    status: field, next_steps: field, open_questions: field,
    lines: Object.fromEntries((memory.lines || []).map(line => [line.id, field])),
  };
}

export function renderTaskMemory(memory: TaskMemory = {task_id: "", current_goal: ""}, turns: Turn[] = [], task?: Task): string {
  const view = memory.view && (!task?.status || task.status === memory.view.task_status)
    ? memory.view : legacyMemoryView(memory, turns, task);
  const history = goalTimeline([...(memory.goal_history || [])].slice(-20));
  const labels: Record<string, string> = {set: "设定", revise: "调整", pause: "暂停", resume: "恢复", complete: "完成", reopen: "重新打开"};
  const source = (event: TaskGoalChange) => event.turn_id ? t("task.memory.agentNote") :
    ["complete", "reopen"].includes(event.change_type) ? t("task.memory.system") : t("task.memory.source");
  const timeline = history.map((group, i) => {
    const event = group[0];
    const before = event.goal_before && event.goal_before !== event.goal_after
      ? `<details class="memory-goal-before"><summary>${tr("调整前的目标")}</summary><p>${escapeHTML(event.goal_before)}</p></details>` : "";
    const repeated = event.goal_after && (event.goal_before === event.goal_after || history[i + 1]?.[0].goal_after === event.goal_after);
    const goal = `<div class="memory-goal-transition"><strong>${escapeHTML(event.goal_after || "-")}</strong></div>`;
    return `<li class="memory-goal-event">
      <div class="memory-goal-event-head">${escapeHTML(tr(labels[event.change_type] || event.change_type))}</div>
      ${group.map(item => `<p class="memory-goal-reason">${memoryMeta(source(item), memoryTime(item.created_at) || t("task.memory.unknown"), item.reason)}</p>`).join("")}
      ${repeated ? `<details><summary>${t("task.memory.unchanged")}</summary>${goal}</details>` : goal}${before}
    </li>`;
  }).join("");
  const goalText = (task?.current_goal ?? memory.current_goal) || "-";
  const goalLong = goalText.length > 260 || goalText.split("\n").length > 5;
  const goalBody = `<p class="memory-goal-body${goalLong ? " clamped" : ""}">${escapeHTML(goalText)}</p>${goalLong ? `<button type="button" class="memory-goal-toggle" data-memory-goal-toggle aria-expanded="false">${tr("展开完整目标")}</button>` : ""}`;
  const latest = history[0]?.at(-1);
  const goalMeta = latest?.goal_after === goalText
    ? memoryMeta(source(latest), memoryTime(latest.created_at), tr(labels[latest.change_type] || latest.change_type), latest.turn_id ? latest.reason : "") : t("task.memory.source");
  const stale = view.stale && !["completed", "cancelled"].includes(view.task_status);
  const hasWriting = memory.writes?.last || memory.status_turn_id;
  const hasNotes = memory.status || memory.lines?.length || memory.next_steps?.length || memory.open_questions?.length || memory.constraints?.length || memory.goal_history?.some(event => event.turn_id);
  const warning = hasWriting ? t("task.memory.stale") : hasNotes ? t("task.memory.noRecord") : tr("Agent 还没有写过这张卡。");
  const legacyTurn = !memory.writes && turns.find(turn => turn.id === memory.status_turn_id);
  const current: string[] = [], review: string[] = [], archive: string[] = [];
  const bucket = (state?: MemoryState) => state === "history" ? archive : state === "current" ? current : review;
  const field = (key: "status" | "next_steps" | "open_questions", title: string) => {
    const value = memory[key];
    const write = memory.writes?.[key];
    if (!value?.length && !write) return;
    const tag = key === "next_steps" ? "ol" : "ul";
    const content = !value?.length ? `<p class="memory-empty">${t("task.memory.cleared")}</p>` : typeof value === "string"
      ? `<p class="memory-status">${escapeHTML(value)}</p>`
      : `<${tag} class="memory-list">${value.map(item => `<li>${escapeHTML(item)}</li>`).join("")}</${tag}>`;
    bucket(view[key]).push(`<section class="memory-section"><header><strong>${tr(title)}</strong><small>${memorySource(write)}</small></header>${content}</section>`);
  };
  field("status", "现在到哪了");
  field("open_questions", "等你决定");
  field("next_steps", "下一步");
  for (const items of [current, review, archive]) {
    const lines = (memory.lines || []).filter(line => bucket(view.lines?.[line.id]) === items);
    if (lines.length) items.push(renderTaskLines(lines));
  }
  const constraints = memory.constraints || [];
  const limits = constraints.length ? `<section class="memory-section"><header><strong>${tr("已定的约束")}</strong></header>
    <ul class="memory-list">${constraints.map(note => `<li>${escapeHTML(note.text)}<time>${memoryMeta(t("task.memory.agentNote"), memoryTime(note.created_at) || t("task.memory.unknown"))}</time></li>`).join("")}</ul>
    ${constraints.length > 1 ? `<small class="memory-meta">${t("task.memory.scope")}</small>` : ""}</section>` : "";
  return `<div class="memory-card">
    <section class="memory-goal">
      ${view.task_status ? renderMemoryFacts(view) : ""}
      <header><strong>${tr("目标")}</strong></header>${goalBody}<small class="memory-meta">${goalMeta}</small>
      ${view.pet_goal ? `<small class="memory-meta">${t("task.memory.petGoal")}</small>` : ""}
      ${legacyTurn ? `<small class="memory-meta">${memoryMeta(t("task.memory.agentNote"), `Turn #${legacyTurn.sequence}`, memoryTime(memory.status_updated_at))}</small>` : ""}
      ${stale ? `<p class="memory-stale">${warning}</p>` : ""}
    </section>
    ${current.join("")}${limits}
    ${review.length ? `<details class="memory-group" open><summary>${t("task.memory.previous")}</summary>${review.join("")}</details>` : ""}
    ${archive.length ? `<details class="memory-group memory-archive"><summary>${t("task.memory.archived")}</summary>${archive.join("")}</details>` : ""}
  </div>
  <details class="memory-goal-timeline"><summary>${icon("chevron-right")}<strong>${tr("目标变更")}</strong><small>${t("task.memory.history", {count: history.length})}</small></summary>${timeline ? `<ol>${timeline}</ol>` : `<p class="memory-empty">${tr("尚无目标变更记录")}</p>`}</details>`;
}

function renderOrchestrationCard(item: ConversationItem, detail: TaskDetail): string {
  const payload = item.payload || {};
  const parentTurnID = String(payload.parent_turn_id || item.turn_id || "");
  const agentIDs = Array.isArray(payload.agent_ids) ? payload.agent_ids.map(String) : [];
  const routeDetails = Array.isArray(payload.agent_routes) ? payload.agent_routes as Array<Record<string, unknown>> : [];
  const rows = agentIDs.map(agentID => {
    const route = routeDetails.find(candidate => String(candidate.agent_id || "") === agentID);
    const turn = [...(detail.turns || [])].reverse().find(candidate =>
      candidate.agent_id === agentID && candidate.parent_turn_id === parentTurnID
    );
    const agent = (detail.agents || []).find(candidate => candidate.agent_id === agentID);
    const status = String(route?.status || turn?.status || agent?.status || "queued");
    return `<div><strong>${escapeHTML(agentID)}</strong><span title="${escapeHTML(route?.assignment || "")}">${escapeHTML(route?.title || agent?.title || turn?.title || "子 Agent")}</span><b class="${statusClass(status)}">${statusLabel(status)}</b></div>`;
  }).join("");
  const time = formatDateTime(item.created_at, "clock-seconds");
  return `<article data-message-id="${escapeHTML(item.id)}" data-message-signature="${stableTextSignature([item, detail.turns])}" class="aha-orchestration-card"><header><strong>${icon("bot")}AHA 系统路由</strong><time>${time}</time></header><p>${escapeHTML(item.summary || `AHA 已向 ${agentIDs.length} 个子 Agent 路由任务`)}</p><div>${rows}</div></article>`;
}

// A Task can be bound to the Owner private chat and several groups, possibly
// with the same name, so cards name the channel instance, the private chat or
// the group (with its conversation tag) and, when present, the topic.
export function channelTargetLabel(channel: Record<string, unknown>, fallback: string, withConversationTag = false): string {
  const instance = String(channel.instance_name || "").trim();
  const privateChat = String(channel.endpoint_kind || channel.endpoint || "") === "assistant_dm";
  const name = String(channel.display_name || channel.chat_display_name || "").trim() || (privateChat ? tr("Owner 私聊") : "");
  const thread = String(channel.thread_id || "").trim();
  const conversationID = String(channel.conversation_id || "").trim();
  const parts = [instance, name].filter(Boolean);
  if (!parts.length) parts.push(fallback);
  // The same tag the channel panel shows for same-name groups. A Task has at
  // most one private chat per instance, so it needs none.
  if (withConversationTag && conversationID && !privateChat) parts.push(`#${conversationID.slice(-6)}`);
  if (thread) parts.push(`${tr("话题")} ${thread.slice(-8)}`);
  return parts.join(" · ");
}

function renderChannelOutreachCard(item: ConversationItem): string {
  const payload = item.payload || {};
  const recipients = Array.isArray(payload.recipients) ? payload.recipients as Array<Record<string, unknown>> : [];
  const channel = payload.channel && typeof payload.channel === "object" ? payload.channel as Record<string, unknown> : {};
  const destination = channelTargetLabel(channel, "群聊", true);
  const message = String(payload.message || item.summary || "");
  const purposeLabel = payload.purpose === "owner_request" ? "按 Owner 要求发送" : "阻塞协调";
  const status = channelDeliveryStateLabel(String(payload.delivery_state || "pending"));
  const rows = recipients.map(recipient => {
    const name = String(recipient.display_name || "联调人");
    const role = String(recipient.collaboration_role || (recipient.is_bot ? "机器人" : "群成员"));
    return `<div><strong>${escapeHTML(name)}</strong><span>${escapeHTML(role)}</span><b>${escapeHTML(status)}</b></div>`;
  }).join("");
  return `<article data-message-id="${escapeHTML(item.id)}" data-message-signature="${stableTextSignature([item])}" class="aha-orchestration-card aha-channel-route-card"><header><strong>${icon("send")}AHA 主动路由</strong><span>${purposeLabel}</span><time>${systemCardTime(item)}</time></header>${rows ? `<p class="aha-channel-route-target" data-i18n-ignore>${escapeHTML(destination)}</p>` : ""}<div class="aha-route-message aha-channel-outreach-message">${escapeHTML(message)}</div><div>${rows || `<div><strong>${escapeHTML(destination)}</strong><span>群聊</span><b>${escapeHTML(status)}</b></div>`}</div></article>`;
}

function renderChannelReplyCard(item: ConversationItem, repeatedReply: boolean): string {
  const payload = item.payload || {};
  const channel = payload.channel && typeof payload.channel === "object" ? payload.channel as Record<string, unknown> : {};
  const recipient = payload.recipient && typeof payload.recipient === "object" ? payload.recipient as Record<string, unknown> : {};
  const destination = channelTargetLabel(channel, "外部渠道", true);
  const recipientName = String(recipient.display_name || "渠道参与者");
  const endpointKind = String(channel.endpoint_kind || "");
  const sourceLabel = endpointKind === "group_digital_human" ? "群聊" : endpointKind === "assistant_dm" ? "私聊" : "渠道";
  const state = String(payload.delivery_state || "pending");
  const status = channelDeliveryStateLabel(state);
  const message = String(payload.message || item.summary || "");
  return `<article data-message-id="${escapeHTML(item.id)}" data-message-signature="${stableTextSignature([item, repeatedReply])}" class="aha-orchestration-card aha-channel-route-card aha-channel-reply-card"><header><strong>${icon("send")}AHA 渠道回复</strong><span>${escapeHTML(status)}</span><time>${systemCardTime(item)}</time></header><p>${escapeHTML(destination)} · 回复 ${escapeHTML(recipientName)}</p>${channelReplyBody(message, "", repeatedReply)}<div><div><strong>${escapeHTML(recipientName)}</strong><span>${escapeHTML(sourceLabel)}</span><b>${escapeHTML(status)}</b></div></div></article>`;
}

function channelReplyBody(message: string, label = "", collapsed = false): string {
  if (!message) return "";
  const body = `<div class="aha-route-message">${label ? `<strong>${escapeHTML(label)}：</strong>` : ""}${escapeHTML(message)}</div>`;
  if (!collapsed && message.length <= 300) return body;
  return `<details class="aha-channel-reply-details"><summary>${t("conversation.viewChannelReply")}</summary>${body}</details>`;
}

function renderChannelRouteCard(item: ConversationItem, repeatedReply: boolean): string {
  const payload = item.payload || {};
  const channel = payload.channel && typeof payload.channel === "object" ? payload.channel as Record<string, unknown> : {};
  const destination = channelTargetLabel(channel, "外部渠道", true);
  if (payload.status_card === true) {
    const messageStatus = String(payload.message_status || "");
    const reason = String(payload.status_reason || "");
    const reasonText = String(payload.status_reason_text || "");
    const deliveryState = String(payload.delivery_state || "");
    const deliveryStatus = channelDeliveryStateLabel(deliveryState);
    const status = messageStatus === "replied" ? repliedDeliveryLabel(deliveryState, deliveryStatus) :
      messageStatus === "pending_reply" ? "等待回复" :
        messageStatus === "not_replied" ? (reason === "reply_decision_end" ? "无需回复" : "未回复") :
        messageStatus === "failed" ? "处理失败" : messageStatus === "interrupted" ? "已中断" : "已处理";
    const detail = reasonText || (reason === "reply_decision_end" ? "Agent 明确选择不回复" :
      reason === "reply_decision_continue" ? "等待渠道回复生成" :
        reason === "no_channel_reply" ? "模型结束本轮时未提交渠道回复或无需回复决策" :
          reason === "bot_dialogue_max_turns" ? "达到最大连续机器人轮数" :
            reason === "turn_failed" ? "本轮处理失败" :
              reason === "turn_interrupted" ? "本轮处理已中断" :
                messageStatus === "replied" ? "渠道回复已生成" : "渠道消息处理结果");
    const who = String((payload.actor as Record<string, unknown> | undefined)?.display_name || "渠道参与者");
    const replyMessage = String(payload.reply_message || (messageStatus === "replied" ? payload.message : "") || "");
    const inboundMessage = String(payload.inbound_message || (messageStatus !== "replied" ? payload.message : "") || "");
    // Only provider-accepted replies are "已回复"; queued or failed deliveries
    // still show the generated body, but the label must not claim it went out.
    const replyAccepted = deliveryState === "provider_accepted" || deliveryState === "delivered";
    const resultLabel = messageStatus === "replied" ? (replyAccepted ? "已回复" : "回复内容") :
      messageStatus === "not_replied" ? (reason === "reply_decision_end" ? "无需回复" : "未回复") : status;
    const result = messageStatus === "replied" ? replyMessage : detail;
    return `<article data-message-id="${escapeHTML(item.id)}" data-message-signature="${stableTextSignature([item, repeatedReply])}" class="aha-orchestration-card aha-channel-route-card aha-channel-status-card" data-channel-status="${escapeHTML(messageStatus)}"><header><strong>${icon("send")}AHA 渠道消息</strong><span>${escapeHTML(status)}</span><time>${systemCardTime(item)}</time></header><p>${escapeHTML(destination)} · ${escapeHTML(who)}</p>${messageStatus === "replied" ? channelReplyBody(result, resultLabel, repeatedReply) : `<div class="aha-route-message"><strong>${escapeHTML(resultLabel)}：</strong>${escapeHTML(result)}</div>`}${messageStatus !== "replied" && inboundMessage ? `<div class="aha-route-message">${escapeHTML(inboundMessage)}</div>` : ""}</article>`;
  }
  const state = String(payload.delivery_state || "pending");
  const status = channelDeliveryStateLabel(state);
  const reason = String(payload.suppression_reason || "");
  const bot = Boolean(payload.is_bot_dialogue);
  const decision = String(payload.reply_decision || "");
  const detail = reason === "bot_dialogue_max_turns" ? "达到机器人最大连续轮数" :
    reason === "bot_dialogue_ended" ? "机器人对话已结束" : bot ? `机器人对话 · ${decision || "未设置决策"}` : "最终回复";
  return `<article data-message-id="${escapeHTML(item.id)}" data-message-signature="${stableTextSignature([item, repeatedReply])}" class="aha-orchestration-card aha-channel-route-card"><header><strong>${icon("send")}AHA 外部路由</strong><span>${escapeHTML(status)}</span><time>${systemCardTime(item)}</time></header><p>${escapeHTML(destination)} · ${escapeHTML(detail)}</p>${channelReplyBody(String(payload.message || ""), "", repeatedReply)}</article>`;
}

// "delivered"/"provider_accepted" only mean the provider accepted the message
// and returned an ID. They are not client delivery/read receipts, so no label
// may claim the recipient saw it.
function channelDeliveryStateLabel(state: string): string {
  switch (state) {
    case "mention_unavailable": return "指定的 @ 对象不可用，未发送";
    case "delivery_unknown": return "结果未知，请先核对群消息";
    case "attachment_unknown": return "飞书已接受正文，附件结果未知";
    case "attachment_failed": return "飞书已接受正文，部分或全部附件未发出";
    case "attachment_pending": return "飞书已接受正文，附件发送中";
    case "pending": return "已排队";
    case "leased": return "发送中";
    case "provider_accepted":
    case "delivered": return "飞书已接受";
    case "replayed": return "已重新排队";
    case "failed": return "发送失败";
    case "dead_letter": return "投递失败（待重放）";
    case "suppressed":
    case "skipped": return "未外发";
    default: return state || "已排队";
  }
}

// A replied status card reports the delivery of the generated reply, not just
// the inbound message status. Pending/sending messages are not "replied yet"
// from the provider's point of view, and failures must not look delivered.
function repliedDeliveryLabel(state: string, deliveryStatus: string): string {
  switch (state) {
    case "":
    case "pending": return "回复已排队";
    case "leased": return "回复发送中";
    case "provider_accepted":
    case "delivered": return `已回复（${deliveryStatus}）`;
    case "replayed": return "回复已重新排队";
    case "mention_unavailable":
    case "delivery_unknown":
    case "attachment_unknown":
    case "attachment_failed":
    case "attachment_pending": return deliveryStatus;
    case "failed":
    case "dead_letter":
    case "suppressed":
    case "skipped": return `回复${deliveryStatus}`;
    default: return `已回复（${deliveryStatus}）`;
  }
}

function systemCardTime(item: ConversationItem): string {
  return formatDateTime(item.created_at, "clock-seconds");
}

function renderAgentConfigCard(item: ConversationItem): string {
  const payload = item.payload || {};
  const inherited = Boolean(payload.inherit_main);
  const rows = inherited ? [["配置", "继承 Main"]] : [
    ["Backend", String(payload.backend || "-")],
    ["模型", `${["official", "claude_native", "agy_native"].includes(String(payload.model_source)) ? "Official" : "Env"} · ${String(payload.model_name || payload.wire_model || "-")}`],
    ...(payload.model_source === "agy_native"
      ? [["账号", String(payload.agy_account_name || payload.agy_account_id || t("task.account.workspace"))]]
      : payload.model_source === "claude_native"
        ? [["账号", String(payload.claude_account_name || payload.claude_account_id || t("task.account.workspace"))]]
        : payload.codex_account_name ? [["账号", String(payload.codex_account_name)]] : []),
    ["推理", String(payload.reasoning_effort || "-")],
    ...(payload.backend === "codex" ? [
      ["Fast", payload.fast_mode ? "开启" : "关闭"],
      ["SSE 超时", `${Math.round(Number(payload.stream_idle_timeout_ms || 300000) / 1000)} 秒`],
      ["流重试", String(Number(payload.stream_max_retries || 0) || 5)],
    ] : []),
    ["权限", `${String(payload.filesystem || "-")} · ${String(payload.approval || "-")}`],
    ["代理", payload.proxy_enabled ? "启用" : "关闭"],
  ];
  return `<article data-message-id="${escapeHTML(item.id)}" data-message-signature="${stableTextSignature([item])}" class="aha-status-card aha-config-card"><header><strong>${icon("edit")}Agent 配置更新</strong><time>${systemCardTime(item)}</time></header><div class="aha-status-grid">${rows.map(([label, value]) => `<span><small>${escapeHTML(label)}</small><b>${escapeHTML(value)}</b></span>`).join("")}</div></article>`;
}

function renderTurnDurationCard(item: ConversationItem): string {
  const payload = item.payload || {};
  const status = String(payload.status || "completed");
  const elapsed = formatDuration(Number(payload.elapsed_ms || 0));
  const stages = [
    [t("conversation.turn.queue"), payload.queue_duration_ms],
    [t("conversation.turn.context"), payload.context_prepare_duration_ms],
    [t("conversation.turn.session"), payload.session_wake_duration_ms],
    [t("conversation.turn.backend"), payload.backend_start_duration_ms],
    [t("conversation.turn.active"), payload.active_duration_ms],
    [t("conversation.turn.finalize"), payload.finalize_duration_ms],
  ];
  return `<article data-message-id="${escapeHTML(item.id)}" data-message-signature="${stableTextSignature([item])}" class="aha-status-card aha-duration-card"><details><summary>${icon("clock")}<strong>${escapeHTML(t("conversation.turn.duration", {turn: String(payload.turn_sequence || "")}))}</strong><b>${elapsed}</b><span class="${statusClass(status)}">${tr(statusLabel(status))}</span></summary><div class="aha-status-grid duration">${stages.map(([label, duration]) => `<span><small>${label}</small><b>${formatDuration(Number(duration || 0))}</b></span>`).join("")}</div></details></article>`;
}

function repliedChannelReceipts(items: ConversationItem[]): Set<string> {
  return new Set(items.filter(item => {
    const payload = item.payload || {};
    return item.kind === "agent_channel_route" && payload.status_card === true && payload.message_status === "replied";
  }).map(item => String((item.payload || {}).inbound_receipt_id || "")).filter(Boolean));
}

// A channel reply whose delivery is already represented by its replied status
// card renders as an empty string. The virtual list needs item positions that
// match the DOM, so callers drop these invisible rows before measuring.
export function conversationItemsWithContent(items: ConversationItem[]): ConversationItem[] {
  const repliedReceipts = repliedChannelReceipts(items);
  return items.filter(item => {
    if (item.kind !== "agent_channel_reply") return true;
    const receiptID = String((item.payload || {}).inbound_receipt_id || "");
    return !receiptID || !repliedReceipts.has(receiptID);
  });
}

function channelReplyKey(item: ConversationItem, text: unknown): string {
  return item.turn_id && typeof text === "string" && text.trim()
    ? JSON.stringify([item.task_id, item.turn_id, text.trim()]) : "";
}

export function renderConversationWithOrchestration(
  items: ConversationItem[],
  detail: TaskDetail | null,
  renderItem: (item: ConversationItem) => string,
  history: ConversationItem[] = items,
): string {
  const repliedReceipts = repliedChannelReceipts(history);
  const mainReplies = new Set(history.filter(item =>
    item.kind === "agent_message" && item.category === "chat" && (item.from_agent_id || item.agent_id) === "main",
  ).map(item => channelReplyKey(item, item.summary)).filter(Boolean));
  return items.map(item => {
    if (item.kind === "agent_batch_dispatched" && detail) return renderOrchestrationCard(item, detail);
    if (item.kind === "agent_channel_outreach") return renderChannelOutreachCard(item);
    if (item.kind === "agent_channel_reply") {
      const payload = item.payload || {};
      const receiptID = String(payload.inbound_receipt_id || "");
      return receiptID && repliedReceipts.has(receiptID) ? ""
        : renderChannelReplyCard(item, mainReplies.has(channelReplyKey(item, payload.message || item.summary)));
    }
    if (item.kind === "agent_channel_route") {
      const payload = item.payload || {};
      return renderChannelRouteCard(item, mainReplies.has(channelReplyKey(item, payload.reply_message || payload.message)));
    }
    if (item.kind === "agent_config_updated") return renderAgentConfigCard(item);
    if (item.kind === "turn_duration") return renderTurnDurationCard(item);
    return renderItem(item);
  }).join("");
}

export type AgentEffortLevel = string;

// Fallback tiers for a Backend when no model list is known. The selected
// model's own list comes from reasoningEffortLevels in runtime_picker.
export function effortLevelsForBackend(backend: string): AgentEffortLevel[] {
  if (backend === "agy") return [];
  return [...(backend === "claude" ? CLAUDE_DEFAULT_EFFORT_LEVELS : DEFAULT_EFFORT_LEVELS)];
}

// New Agent config starts at high rather than whatever the selected model
// happens to prefer; an existing value is never replaced.
export function defaultAgentEffort(backend: string, levels: AgentEffortLevel[] = effortLevelsForBackend(backend)): AgentEffortLevel {
  return levels.includes("high") ? "high" : levels.includes("medium") ? "medium" : (levels[0] || "");
}

export function agentConfigSummary(skillCount: number, mcpCount: number, fastMode: boolean, backend = "codex"): string {
  const modules = t("task.config.modules", {skills: skillCount, mcp: mcpCount});
  return backend === "codex" ? `${modules} · ${t(fastMode ? "task.config.fastOn" : "task.config.fastOff")}` : modules;
}

// Used by both dialogs to decide whether closing would lose edits. The values
// are normalised (sorted keys, sorted multi-values) so DOM order cannot look
// like a change on its own.
export function agentConfigSnapshot(values: Record<string, unknown>): string {
  const parts: string[] = [];
  for (const key of Object.keys(values).sort()) {
    if (key === "agent_id" || key === "start_mode") continue;
    const raw = values[key];
    const items = Array.isArray(raw) ? raw.map(String).sort() : [String(raw ?? "")];
    parts.push(`${key}=${items.join(",")}`);
  }
  return parts.join("&");
}

export function agentConfigChanged(baseline: string, current: string): boolean {
  return Boolean(baseline) && baseline !== current;
}

// Task PATCH leaves omitted fields untouched. Only enabled checkboxes
// represent edits. An empty selection clears just those editable bindings.
export function agentSkillPatch(bound: string[], editable: string[], selected: string[]): {skill_ids?: string[]} {
  const original = new Set(bound);
  const checked = new Set(selected);
  if (editable.every(id => original.has(id) === checked.has(id))) return {};
  const offered = new Set(editable);
  return {skill_ids: [...bound.filter(id => !offered.has(id)), ...selected]};
}

export type AgentConfigValidationInput = {
  backend?: string;
  modelSource?: string;
  modelID?: string;
  reasoningEffort?: string;
  /** Tiers the selected model allows (runtimeEffortChoices); Backend fallback when absent. */
  effortLevels?: string[];
  skillIDs?: string[];
  availableSkillIDs?: string[];
  mcpIDs?: string[];
  availableMCPIDs?: string[];
};

// Server-side validation still owns the final word; this catches the cases the
// dialog can explain better and keeps both submit paths consistent.
export function validateAgentConfigInput(input: AgentConfigValidationInput): string[] {
  const errors: string[] = [];
  const backend = String(input.backend || "");
  if (!backend) errors.push("请选择模型 Backend");
  const source = String(input.modelSource || "env");
  const modelID = String(input.modelID || "");
  if (source === "env" && !modelID) errors.push("请选择模型");
  if (source === "official" && !modelID) errors.push("请选择 Codex 官方模型");
  if (source === "claude_native" && !modelID) errors.push("请选择 Claude 官方模型");
  if (source === "agy_native" && !modelID) errors.push("请选择 agy Official 模型");
  // The same shape check as cleanEffortLevels, whatever the caller passed.
  const declared = input.effortLevels?.filter(isEffortToken);
  const levels = declared?.length ? declared : effortLevelsForBackend(backend);
  const effort = String(input.reasoningEffort || "");
  if (backend !== "agy" && !levels.includes(effort)) errors.push(`推理强度无效，可选值：${levels.join(" / ")}`);
  if (input.availableSkillIDs) {
    const available = new Set(input.availableSkillIDs);
    const invalid = (input.skillIDs || []).filter(id => !available.has(id));
    if (invalid.length) errors.push(`所选技能不可用，请重新选择：${invalid.join("、")}`);
  }
  if (input.availableMCPIDs) {
    const available = new Set(input.availableMCPIDs);
    const invalid = (input.mcpIDs || []).filter(id => !available.has(id));
    if (invalid.length) errors.push(`所选 MCP 工具不可用，请重新选择：${invalid.join("、")}`);
  }
  return errors;
}

// The Pet Task's system project. Keeping the literal here avoids pulling the
// lazy vault-skill module into the first-screen bundle.
const PET_TASK_PROJECT_ID = "project_pet";

function taskSkillUnavailableText(skill: Skill, pet: boolean): string {
  if (!pet) return "";
  if (skill.enabled === false) return t("knowledge.skill.task.disabled");
  if (skill.status && skill.status !== "active") return t("knowledge.skill.task.status", {status: skill.status});
  switch (skill.unavailable_reason) {
    case "runtime_read_off":
      return t("knowledge.skill.task.runtimeOff");
    case "index_not_ready":
      return t("knowledge.skill.task.indexNotReady");
    case "project_not_bound":
      return t("knowledge.skill.task.projectNotBound");
    case "archive_read_only":
      return t("knowledge.skill.task.archiveReadOnly");
  }
  return "";
}

// taskSkillSearchText is the lower-cased haystack the Pet Task picker filters
// on. It includes the owning project so searching "BU2" finds its skills.
export function taskSkillSearchText(skill: Skill): string {
  return [
    skill.name,
    skill.description,
    skill.project_name,
    skill.project_id,
    skill.scope === "global" ? "全局 global" : `项目 project ${skill.project_name || skill.project_id || ""}`,
    `v${skill.version || 1}`,
    skill.id,
  ].join(" ").toLowerCase();
}

export function taskSkillMatchesSearch(skill: Skill, query: string): boolean {
  const tokens = String(query || "").trim().toLowerCase().split(/\s+/).filter(Boolean);
  if (!tokens.length) return true;
  const text = taskSkillSearchText(skill);
  return tokens.every(token => text.includes(token));
}

// filterTaskSkillOptions hides non-matching entries and empty groups in place.
// The picker keeps its checkbox state, so a search never changes the selection.
export function filterTaskSkillOptions(root: ParentNode, query: string): number {
  const tokens = String(query || "").trim().toLowerCase().split(/\s+/).filter(Boolean);
  const options = [...root.querySelectorAll<HTMLElement>("[data-skill-search]")];
  let visible = 0;
  for (const option of options) {
    const text = option.dataset.skillSearch || "";
    const match = tokens.every(token => text.includes(token));
    option.style.display = match ? "" : "none";
    if (match) visible += 1;
  }
  root.querySelectorAll<HTMLElement>("[data-task-skill-project]").forEach(group => {
    const any = [...group.querySelectorAll<HTMLElement>("[data-skill-search]")].some(option => option.style.display !== "none");
    group.style.display = any ? "" : "none";
  });
  root.querySelectorAll<HTMLElement>("[data-task-skill-group]").forEach(section => {
    const any = [...section.querySelectorAll<HTMLElement>("[data-skill-search]")].some(option => option.style.display !== "none");
    section.style.display = any ? "" : "none";
  });
  const empty = root.querySelector<HTMLElement>("[data-task-skill-empty]");
  if (empty) empty.hidden = tokens.length === 0 || visible > 0;
  return visible;
}

export function renderTaskSkills(
  skills: Skill[],
  projectID: string,
  selected: string[],
  options: {query?: string} = {},
): string {
  const pet = projectID === PET_TASK_PROJECT_ID;
  const query = String(options.query || "");
  const visible = skills
    .filter(item => {
      if (item.scope !== "global" && item.scope !== "project") return false;
      if (item.can_update === false) return false;
      // The Pet Task sees every project's entries, including disabled ones, so
      // it can explain why an entry cannot be selected. Normal Tasks keep the
      // existing project-scoped visibility (the catalog mapping used to force
      // every entry to enabled, so filtering here would narrow the old list).
      if (pet) return true;
      return item.scope === "global" || item.project_id === projectID || item.bound_project_id === projectID;
    })
    .filter(item => taskSkillMatchesSearch(item, query))
    .sort((left, right) => {
      if (left.scope !== right.scope) return left.scope === "global" ? -1 : 1;
      return left.name.localeCompare(right.name) || left.id.localeCompare(right.id);
    });
  const renderOption = (item: Skill): string => {
    const auto = item.auto_attach ? ' <span class="capability-badge">自动</span>' : "";
    const source = "vault 技能";
    const projectName = item.project_name || item.bound_project_id || item.project_id || "";
    const scope = item.scope === "global" ? "全局" : `项目 · ${projectName}`;
    const unavailable = taskSkillUnavailableText(item, pet);
    const disabled = pet && Boolean(unavailable);
    const meta = [source, scope, `v${item.version || 1}`, unavailable].filter(Boolean).join(" · ");
    return `<label class="task-skill-option${disabled ? " task-skill-disabled" : ""}" data-skill-search="${escapeHTML(taskSkillSearchText(item))}"><input type="checkbox" name="skill_ids" value="${escapeHTML(item.id)}" ${selected.includes(item.id) ? "checked" : ""}${disabled ? " disabled" : ""}><span><strong>${escapeHTML(item.name)}${auto}</strong><small>${escapeHTML(meta)} · ${escapeHTML(item.description || "无描述")}</small></span></label>`;
  };
  // The picker reuses the skill page grouping: global first, then project
  // skills grouped by their owning project so the same package name under two
  // projects is never ambiguous.
  const global = visible.filter(item => item.scope === "global");
  const projectSkills = visible.filter(item => item.scope === "project");
  const sections: string[] = [];
  if (global.length) {
    sections.push(`<section class="task-skill-group" data-task-skill-group="global"><header><strong>${escapeHTML(t("knowledge.skill.group.global"))}</strong><span>${global.length}</span></header>${global.map(renderOption).join("")}</section>`);
  }
  if (projectSkills.length) {
    const byProject = new Map<string, Skill[]>();
    for (const item of projectSkills) {
      const key = item.bound_project_id || item.project_id || "project";
      byProject.set(key, [...(byProject.get(key) || []), item]);
    }
    const groups = [...byProject.entries()]
      .map(([key, items]) => ({key, items, label: items[0]?.project_name || key}))
      .sort((left, right) => left.label.localeCompare(right.label) || left.key.localeCompare(right.key))
      .map(({key, items, label}) => `<div class="task-skill-project" data-task-skill-project="${escapeHTML(key)}">${pet ? `<div class="task-skill-project-label" data-task-skill-project-label="${escapeHTML(key)}">${escapeHTML(label)}</div>` : ""}${items.map(renderOption).join("")}</div>`);
    sections.push(`<section class="task-skill-group" data-task-skill-group="project"><header><strong>${escapeHTML(t("knowledge.skill.group.projects"))}</strong><span>${projectSkills.length}</span></header>${groups.join("")}</section>`);
  }
  // A historical Task can still store a legacy skill id. After the vault-only
  // cutover it cannot be resolved, so show it as unavailable instead of
  // silently dropping it (and never fall back to the legacy skills table).
  const visibleIDs = new Set(visible.map(item => item.id));
  const unavailable = [...new Set(selected)].filter(id => !visibleIDs.has(id));
  if (unavailable.length) {
    sections.push(`<section class="task-skill-group" data-task-skill-group="unavailable"><header><strong>${escapeHTML(t("knowledge.skill.group.unavailable"))}</strong><span>${unavailable.length}</span></header>${unavailable.map(id => `<div class="task-skill-option task-skill-unavailable"><span><strong>${escapeHTML(id)}</strong><small>${escapeHTML(t("knowledge.skill.unavailableHint"))}</small></span></div>`).join("")}</section>`);
  }
  const search = pet
    ? `<label class="task-skill-search">${icon("search")}<input type="search" data-task-skill-search autocomplete="off" placeholder="${escapeHTML(t("knowledge.skill.task.search"))}"></label><div class="field-help task-skill-search-empty" data-task-skill-empty hidden>${escapeHTML(t("knowledge.skill.task.searchEmpty"))}</div>`
    : "";
  return search + (sections.join("") || `<div class="field-help">当前 Project 没有可用 Skill。</div>`);
}

export type MCPOptionsResult = {body: string; total: number};

export function renderMCPOptions(
  mcpServers: MCPServer[],
  selected: string[],
  options: {petTask?: boolean; excludeBuiltin?: boolean} = {},
): MCPOptionsResult {
  const items = mcpServers.filter(item => item.enabled && !item.auto_inject
    && (item.id !== "mcp_pet" || options.petTask)
    && (!options.excludeBuiltin || !item.builtin));
  const chosen = new Set(selected);
  const body = items.map(item => {
    const forced = Boolean(options.petTask && item.id === "mcp_pet");
    return `<label class="task-skill-option"><input type="checkbox" name="mcp_server_ids" value="${escapeHTML(item.id)}" ${chosen.has(item.id) ? "checked" : ""} ${forced ? "disabled checked" : ""}><span><strong>${escapeHTML(item.name)}</strong><small>${escapeHTML(item.description || item.transport)}</small></span></label>`;
  }).join("");
  return {
    body: body || `<div class="field-help">${items.length ? "没有可供选择的 MCP。" : "还没有可用 MCP。"}</div>`,
    total: items.length,
  };
}

export function agentSkillsFold(
  prefix: string,
  body: string,
  count: number,
  options: {bodyID?: string} = {},
): string {
  const bodyID = options.bodyID ? ` id="${options.bodyID}"` : "";
  return `<details class="task-form-fold" id="${prefix}-skills-fold">
    <summary><strong>技能</strong><b data-fold-count>${count ? `已选 ${count}` : "未选择"}</b></summary>
    <div class="task-form-fold-body"><div class="task-skill-options"${bodyID}>${body}</div></div>
  </details>`;
}

export function agentMCPFold(prefix: string, body: string, count: number, total: number, options: {bodyID?: string} = {}): string {
  const bodyID = options.bodyID ? ` id="${options.bodyID}"` : "";
  return `<details class="task-form-fold" id="${prefix}-mcp-fold">
    <summary><strong>MCP 工具</strong><b data-fold-count>${count ? `已选 ${count}` : (total ? "未选择" : "无可用")}</b></summary>
    <div class="task-form-fold-body"><div class="task-skill-options"${bodyID}>${body}</div></div>
  </details>`;
}

// Fast only exists for Codex. syncRuntimeFields hides the fold for every other
// Backend, exactly as it hides the row inside it.
export function agentFastFold(prefix: string, checked: boolean, backend: string): string {
  const supported = backend === "codex";
  return `<details class="task-form-fold" id="${prefix}-fast-fold" ${supported ? "" : "hidden"}>
    <summary><strong>Fast 模式</strong><b data-fold-count>${checked ? "开" : "关"}</b></summary>
    <div class="task-form-fold-body">${fastModeFieldHTML(prefix, checked, backend, "agent-fast-mode")}</div>
  </details>`;
}

export type AgentConfigFormOptions = {
  prefix: string;
  models: Model[];
  accounts: CodexAccount[];
  agyAccounts?: AgyAccount[];
  claudeAccounts?: ClaudeAccount[];
  skills: Skill[];
  mcpServers: MCPServer[];
  projectID: string;
  selection?: RuntimeSelection;
  effort?: string;
  // An existing Agent's stored tier stays selectable even when the current
  // model does not declare it, instead of being silently replaced.
  preserveSavedEffort?: boolean;
  skillIDs?: string[];
  mcpIDs?: string[];
  fastMode?: boolean;
  petTask?: boolean;
  excludeBuiltinMCP?: boolean;
  skillsBody?: string;
  skillsBodyID?: string;
  mcpBody?: string;
  mcpBodyID?: string;
  mcpTotal?: number;
  // Skills and MCP belong to the Task, not to one Agent. Sub-agent dialogs show
  // only their own runtime fields, so they do not offer controls that would not
  // be saved by updateTaskAgent.
  showTaskModules?: boolean;
};

// The one Agent config component. Create Task and the Task detail dialog both
// render this exact block, so order, copy, folding and defaults cannot diverge.
export function renderAgentConfigForm(options: AgentConfigFormOptions): string {
  const selection = options.selection || {};
  const backends = runtimeBackendChoices(options.models, options.accounts, selection);
  const backend = String(selection.backend || backends[0] || "");
  const levels = runtimeSelectionEffortLevels(options.prefix, options.models, options.accounts, {...selection, backend});
  const requestedEffort = String(options.effort || selection.reasoning_effort || "");
  const savedEffort = options.preserveSavedEffort && backend !== "agy" && isEffortToken(requestedEffort) ? requestedEffort : "";
  const effort = levels.includes(requestedEffort) || (savedEffort && requestedEffort === savedEffort) ? requestedEffort : defaultAgentEffort(backend, levels);
  const skillIDs = options.skillIDs || [];
  const mcpIDs = options.mcpIDs || [];
  const fastMode = options.fastMode ?? Boolean(selection.fast_mode);
  const showTaskModules = options.showTaskModules !== false;
  const skillsBody = options.skillsBody ?? renderTaskSkills(options.skills, options.projectID, skillIDs);
  const mcp = options.mcpBody === undefined
    ? renderMCPOptions(options.mcpServers, mcpIDs, {petTask: options.petTask, excludeBuiltin: options.excludeBuiltinMCP})
    : {body: options.mcpBody, total: options.mcpTotal || 0};
  const filesystem = String(selection.filesystem || "workspace-write");
  const approval = String(selection.approval || "never");
  // A sub-agent whose Backend has no Fast tier has nothing to put in Advanced.
  const advanced = showTaskModules || backend === "codex" ? `<section class="agent-config-section agent-config-advanced agent-runtime-fields">
    <h3>高级配置<small class="agent-config-summary" id="${options.prefix}-advanced-summary" data-advanced-summary>${showTaskModules ? agentConfigSummary(skillIDs.length, mcpIDs.length, fastMode, backend) : t(fastMode ? "task.config.fastOn" : "task.config.fastOff")}</small></h3>
    ${showTaskModules ? agentSkillsFold(options.prefix, skillsBody, skillIDs.length, {bodyID: options.skillsBodyID}) : ""}
    ${showTaskModules ? agentMCPFold(options.prefix, mcp.body, mcpIDs.length, mcp.total, {bodyID: options.mcpBodyID}) : ""}
    ${agentFastFold(options.prefix, fastMode, backend)}
  </section>` : "";
  return `<section class="agent-config-section agent-config-execution agent-runtime-fields">
    <h3>执行配置</h3>
    ${runtimeFieldsHTML(options.prefix, options.models, options.accounts, selection, "", {fastMode: "external", agyAccounts: options.agyAccounts, claudeAccounts: options.claudeAccounts})}
    <div class="two agent-config-primary">
      <label class="agent-effort-field" ${backend === "agy" ? "hidden" : ""}>推理强度<select name="reasoning_effort" id="${options.prefix}-effort" ${backend === "agy" ? "disabled" : "required"} data-effort-levels="${escapeHTML(JSON.stringify(levels))}" data-saved-effort="${escapeHTML(savedEffort)}">${effortOptionsHTML(levels, savedEffort, effort)}</select></label>
      <label>沙箱（文件访问）<select name="filesystem"><option value="workspace-write" ${filesystem === "workspace-write" ? "selected" : ""}>工作区可写</option><option value="read-only" ${filesystem === "read-only" ? "selected" : ""}>只读</option><option value="danger-full-access" ${filesystem === "danger-full-access" ? "selected" : ""}>完全访问</option></select></label>
    </div>
    <div class="two">
      <label>审批<select name="approval"><option value="never" ${approval !== "auto" ? "selected" : ""}>${t("task.config.approvalNever")}</option><option value="auto" ${approval === "auto" ? "selected" : ""}>${t("task.config.approvalAuto")}</option></select></label>
      <label>Backend 代理<select name="proxy_enabled">${proxyOptionsHTML(Boolean(selection.proxy_enabled))}</select></label>
    </div>
  </section>
  ${advanced}`;
}

function renderTaskPolicySection(detail: TaskDetail): string {
  return `<section class="agent-config-section agent-config-task">
    <h3>任务设置</h3>
    <div class="two">
      <label>协作模式<select name="collaboration_mode"><option value="single" ${detail.task.collaboration_mode === "single" ? "selected" : ""}>Single</option><option value="auto" ${detail.task.collaboration_mode !== "single" ? "selected" : ""}>Auto</option></select></label>
      <label>最大 Agent 数<input name="max_agents" type="number" min="1" value="${Math.max(1, Number(detail.task.max_agents || 3))}"></label>
    </div>
    <label>Knowledge<select name="knowledge_policy"><option value="enabled" ${detail.task.knowledge_policy !== "disabled" ? "selected" : ""}>开启</option><option value="disabled" ${detail.task.knowledge_policy === "disabled" ? "selected" : ""}>关闭</option></select></label>
  </section>`;
}

export function renderAgentConfigDialog(detail: TaskDetail, agentID: string, models: Model[], accounts: CodexAccount[], skills: Skill[], mcpServers: MCPServer[] = [], agyAccounts?: AgyAccount[], claudeAccounts?: ClaudeAccount[]): string {
  const agent = (detail.agents || []).find(item => item.agent_id === agentID);
  if (!agent) return "";
  const isMain = agent.agent_id === "main";
  const inheritToggle = isMain ? "" : `<label class="agent-inherit-toggle"><input name="inherit_main" type="checkbox" ${agent.inherit_main ? "checked" : ""}>继承 Main 当前配置</label>`;
  const form = renderAgentConfigForm({
    prefix: "agent-config",
    models,
    accounts,
    agyAccounts,
    claudeAccounts,
    skills,
    mcpServers,
    projectID: detail.task.project_id,
    selection: agent,
    effort: agent.reasoning_effort,
    preserveSavedEffort: true,
    skillIDs: detail.task.skill_ids || [],
    mcpIDs: detail.task.mcp_server_ids || [],
    fastMode: agent.fast_mode,
    petTask: detail.task.project_id === "project_pet",
    showTaskModules: isMain,
  });
  return `<dialog id="agent-config-dialog" class="wide agent-config-dialog"><form id="agent-config-form" method="dialog">
    <div class="dialog-head"><div><h2>${escapeHTML(agent.agent_id)} 配置</h2><small>${escapeHTML(agent.title || agent.role)}</small></div><button type="button" data-close class="icon-button" aria-label="${t("common.closeDialog")}">${icon("close")}</button></div>
    <div class="dialog-body">
      <input type="hidden" name="agent_id" value="${escapeHTML(agent.agent_id)}">
      ${inheritToggle}
      ${form}
      ${isMain ? renderTaskPolicySection(detail) : ""}
    </div>
    <div class="dialog-actions agent-config-actions"><button type="button" data-close>取消</button><button class="primary" value="default">保存 Agent 配置</button></div>
  </form></dialog>`;
}
