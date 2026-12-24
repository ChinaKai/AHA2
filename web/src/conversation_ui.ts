import {formatDateTime} from "./date_time.js";
import {icon} from "./icons.js";
import {t, tr} from "./i18n.js";
import {hasMarkdownTable, markdownSummary, renderMarkdown} from "./markdown.js";
import {channelTargetLabel, conversationItemsWithContent, renderConversationWithOrchestration, visibleAgentText} from "./task_agents.js";
import {stableTextSignature} from "./ui_helpers.js";
import type {ConversationItem, TaskDetail} from "./types.js";

const messageCollapseChars = 900;
const messagePreviewChars = 220;

function escapeHTML(value: unknown): string {
  return String(value ?? "")
    .replaceAll("&", "&amp;")
    .replaceAll("<", "&lt;")
    .replaceAll(">", "&gt;")
    .replaceAll('"', "&quot;")
    .replaceAll("'", "&#039;");
}

function messageTime(value: string): string {
  return formatDateTime(value);
}

function renderAttachments(item: ConversationItem): string {
  const values = Array.isArray(item.payload?.attachments) ? item.payload.attachments : [];
  if (!values.length) return "";
  const attachments = values.filter(value => value && typeof value === "object") as Array<Record<string, unknown>>;
  return `<div class="message-attachments">${attachments.map(attachment => {
    const id = String(attachment.id || "");
    const name = String(attachment.name || "attachment");
    const mediaType = String(attachment.media_type || "application/octet-stream");
    const size = Number(attachment.size || 0);
    const url = `/api/v1/tasks/${encodeURIComponent(item.task_id)}/attachments/${encodeURIComponent(id)}`;
    if (["image/png", "image/jpeg", "image/gif", "image/webp"].includes(mediaType)) {
      return `<button type="button" class="message-image" data-image-preview="${url}" data-image-name="${escapeHTML(name)}" aria-label="预览 ${escapeHTML(name)}"><img src="${url}" loading="lazy" alt="${escapeHTML(name)}"><span>${escapeHTML(name)}</span></button>`;
    }
    return `<a class="message-file" href="${url}" download>${icon("attachment")}<span><strong>${escapeHTML(name)}</strong><small>${size > 0 ? `${Math.max(1, Math.round(size / 1024))} KB` : mediaType}</small></span></a>`;
  }).join("")}</div>`;
}

function imagePreviewDialog(): string {
  return `<dialog id="image-preview-dialog" class="image-preview-dialog"><header><strong data-image-preview-title>图片预览</strong><div><a class="primary image-preview-download" data-image-preview-download download>${icon("attachment")}下载</a><button type="button" class="icon-button" data-image-preview-close aria-label="关闭">${icon("close")}</button></div></header><div class="image-preview-stage"><img data-image-preview-image alt=""></div></dialog>`;
}

export function readableConversationText(item: Pick<ConversationItem, "category" | "summary">): string {
  const text = visibleAgentText(item.summary);
  if (item.category === "update" && /\?{6,}/.test(text)) {
    return "该历史进度消息在旧版中发生编码损坏，原文无法恢复。";
  }
  return text;
}

const WATCHDOG_UPDATE_KINDS = new Set([
  "agent_stalled",
  "agent_stalled_heartbeat",
  "agent_resumed",
  "claude_exit_grace_expired",
]);

const WATCHDOG_SUMMARY_PATTERN = /^(?:Backend 已连续\s+.+?(?:无新事件|未产生新的流式事件)|Backend 仍未产生新的流式事件|Backend 已恢复活动|仍在等待未退出的工具：|Claude 已返回答复，但未按时退出|Backend has had no new events|Backend activity resumed)/i;

export function isSystemWatchdogUpdate(item: ConversationItem): boolean {
  if (item.kind === "user_message" || item.category !== "update") return false;
  if (WATCHDOG_UPDATE_KINDS.has(item.kind)) return true;
  return WATCHDOG_SUMMARY_PATTERN.test(visibleAgentText(item.summary));
}

export function coalesceWatchdogUpdates(items: ConversationItem[]): ConversationItem[] {
  const result: ConversationItem[] = [];
  let index = 0;
  while (index < items.length) {
    const item = items[index];
    if (!isSystemWatchdogUpdate(item)) {
      result.push(item);
      index += 1;
      continue;
    }
    const run: ConversationItem[] = [item];
    while (index + 1 < items.length && isSystemWatchdogUpdate(items[index + 1])) {
      index += 1;
      run.push(items[index]);
    }
    if (run.length === 1) {
      result.push(item);
    } else {
      const latest = run[run.length - 1];
      result.push({
        ...run[0],
        kind: "watchdog_update_group",
        summary: latest.summary,
        created_at: latest.created_at,
        payload: {
          ...(run[0].payload || {}),
          watchdog_items: run.map(entry => ({
            id: entry.id,
            kind: entry.kind,
            summary: readableConversationText(entry),
            created_at: entry.created_at,
            agent_id: entry.from_agent_id || entry.agent_id || "main",
          })),
        },
      });
    }
    index += 1;
  }
  return result;
}

export function latestMainReplyId(items: ConversationItem[]): string {
  let fallback = "";
  for (let index = items.length - 1; index >= 0; index -= 1) {
    const item = items[index];
    if (item.kind !== "agent_message" || item.category !== "chat") continue;
    const sender = item.from_agent_id || item.agent_id || "main";
    if (sender === "main") return item.id;
    if (!fallback) fallback = item.id;
  }
  return fallback;
}

function renderWatchdogRow(item: ConversationItem): string {
  const text = readableConversationText(item);
  const time = messageTime(item.created_at);
  const sender = item.from_agent_id || item.agent_id || "main";
  const signature = stableTextSignature([item.kind, item.summary, item.created_at, sender]);
  return `<aside data-message-id="${escapeHTML(item.id)}" data-message-signature="${signature}" class="message-system-status-row"><span class="system-status-dot" aria-hidden="true"></span><strong>${escapeHTML(sender)}</strong><span class="system-status-text">${escapeHTML(text)}</span><time>${escapeHTML(time)}</time></aside>`;
}

function renderWatchdogGroup(item: ConversationItem): string {
  const entries = Array.isArray(item.payload?.watchdog_items)
    ? item.payload.watchdog_items as Array<{id?: string; summary?: string; created_at?: string; agent_id?: string}>
    : [];
  const latest = entries[entries.length - 1];
  const latestText = String(latest?.summary || readableConversationText(item));
  const latestTime = messageTime(String(latest?.created_at || item.created_at));
  const badge = t("conversation.watchdogBadge", {count: entries.length});
  const summary = t("conversation.watchdogSummary", {count: entries.length, latest: latestText});
  const signature = stableTextSignature([item.kind, entries]);
  const list = entries.map(entry =>
    `<li><time>${escapeHTML(messageTime(String(entry.created_at || "")))}</time><strong>${escapeHTML(entry.agent_id || "main")}</strong><span>${escapeHTML(entry.summary || "")}</span></li>`
  ).join("");
  return `<details data-message-id="${escapeHTML(item.id)}" data-message-signature="${signature}" class="message-system-status-group"><summary><span class="system-status-badge">${escapeHTML(badge)}</span><span class="system-status-summary">${escapeHTML(summary)}</span><time>${escapeHTML(latestTime)}</time></summary><ul class="message-system-status-list">${list}</ul></details>`;
}

function renderConversationItem(item: ConversationItem, defaultExpanded = false): string {
  if (isPetSilentInspection(item)) return renderPetSilentInspection(item);
  if (item.kind === "watchdog_update_group") return renderWatchdogGroup(item);
  if (isSystemWatchdogUpdate(item)) return renderWatchdogRow(item);
  const time = messageTime(item.created_at);
  const routeKind = item.route_kind || "";
  const routed = ["assignment", "agent_result", "agent_error", "main_followup", "collaboration_fallback", "collaboration_result", "channel_reply", "session_control", "main_steering"].includes(routeKind) || ["agent_assignment", "agent_result_routed", "agent_error_routed", "agent_main_followup", "agent_collaboration_fallback", "collaboration_result_routed", "collaboration_error_routed", "agent_channel_reply", "backend_session_compacted", "backend_session_reset", "agent_main_steering"].includes(item.kind);
  const user = item.kind === "user_message";
  const update = !user && item.category === "update";
  const reasoning = update && item.kind === "agent_reasoning_update";
  const tool = !user && item.category === "tool";
  const error = !user && item.category === "error";
  const payload = item.payload || {};
  const channelContext = payload.channel_context && typeof payload.channel_context === "object" ? payload.channel_context as Record<string, unknown> : {};
  const actor = channelContext.actor && typeof channelContext.actor === "object" ? channelContext.actor as Record<string, unknown> : {};
  const actorName = String(actor.display_name || "").trim();
  // Inbound source: instance, the private chat or the group with its tag, and
  // the topic, so the private chat and two bound groups with the same name
  // stay distinguishable in one Turn.
  const chatName = String(channelContext.chat_display_name || "").trim() || channelContext.endpoint === "assistant_dm" ? channelTargetLabel(channelContext, "", true) : "";
  const sender = actorName ? `${actorName}${chatName ? ` · ${chatName}` : ""}` : item.from_agent_id || item.agent_id || (user ? "owner" : "main");
  const steering = routeKind === "main_steering";
  const badge = error ? "错误" : tool ? "工具" : steering ? "中途消息" : routed ? "路由" : actorName ? "渠道" : reasoning ? "思考" : update ? "Update" : "";
  // Say which sub-agent an Owner or mid-Turn Main message went to.
  const target = (user || steering) && item.to_agent_id && item.to_agent_id !== "main" ? item.to_agent_id : "";
  const targetLabel = target ? `<span class="message-target" data-i18n-ignore>→ ${escapeHTML(target)}</span>` : "";
  const text = readableConversationText(item);
  const characters = Array.from(text);
  const characterCount = characters.length;
  const collapsible = characterCount > messageCollapseChars;
  const expandedByDefault = Boolean(collapsible && defaultExpanded);
  const hasTable = collapsible && hasMarkdownTable(text);
  const preview = collapsible ? `${Array.from(markdownSummary(text)).slice(0, messagePreviewChars - 1).join("").trimEnd()}…` : text;
  const previewTag = hasTable ? ` <span class="message-preview-tag">${escapeHTML(t("conversation.hasTable"))}</span>` : "";
  const output = String(payload.output_tail || "");
  const signature = stableTextSignature([item.kind, item.category, item.route_kind, item.summary, payload, item.created_at, sender, expandedByDefault]);
  const latestNote = expandedByDefault ? `<em class="message-latest-note">${escapeHTML(t("conversation.latestExpandedNote"))}</em>` : "";
  return `<article data-message-signature="${signature}" data-default-expanded="${expandedByDefault ? "true" : "false"}" class="message ${user ? "user" : "agent"} ${expandedByDefault ? "expanded" : ""} ${update ? "agent-update-message" : ""} ${reasoning ? "agent-reasoning-message" : ""} ${tool ? "agent-tool-message" : ""} ${routed ? "agent-routed-message" : ""} ${error ? "agent-error-message" : ""}" data-message-id="${escapeHTML(item.id)}" data-message-chars="${characterCount}" data-copy-message-source="${escapeHTML(text)}"><header><strong>${escapeHTML(sender)}</strong>${targetLabel}${badge ? `<span>${badge}</span>` : ""}<time>${time}</time>${latestNote}${collapsible ? `<button type="button" data-collapse-message class="message-toggle"${expandedByDefault ? "" : " hidden"}>${tr("收起")}</button>` : ""}<button type="button" data-copy-message class="message-copy icon-button" title="复制">${icon("copy")}</button></header><div class="message-bubble"><div class="message-text markdown-body message-preview"${expandedByDefault ? " hidden" : ""}>${collapsible ? `${escapeHTML(preview)}${previewTag}` : renderMarkdown(text)}</div>${collapsible ? `<div class="message-text markdown-body message-full-text"${expandedByDefault ? "" : " hidden"}>${renderMarkdown(text)}</div><button type="button" data-toggle-message class="message-toggle" aria-expanded="${expandedByDefault ? "true" : "false"}">${expandedByDefault ? tr("收起") : t("conversation.expandMessage", {count: characterCount.toLocaleString()})}</button>` : ""}${renderAttachments(item)}${output ? `<details class="message-output"><summary>查看输出摘要</summary><pre>${escapeHTML(output)}</pre></details>` : ""}</div></article>`;
}

export function isPetSilentInspection(item: ConversationItem): boolean {
  return item.kind === "pet_silent_inspection";
}

export function applyPetSilentInspectionUpdate(items: ConversationItem[], update?: ConversationItem): boolean {
  if (!update || !isPetSilentInspection(update)) return false;
  const index = items.findIndex(item => item.id === update.id);
  if (index < 0 || Number(items[index].payload?.skip_count) >= Number(update.payload?.skip_count)) return false;
  items[index] = update;
  return true;
}

function renderPetSilentInspection(item: ConversationItem): string {
  const snapshot = item.payload || {};
  const checked = messageTime(String(snapshot.last_checked_at || item.created_at)).slice(0, 16);
  const started = messageTime(String(snapshot.started_at || item.created_at)).slice(0, 16);
  const count = Number(snapshot.skip_count) || 0;
  const tasks = Number(snapshot.tasks_total) || 0;
  const channels = Number(snapshot.channels_total) || 0;
  const summary = t("pet.inspection.summary", {started, count, tasks, channels});
  const signature = stableTextSignature([checked, summary, snapshot]);
  return `<aside class="pet-silent-inspection" data-message-id="${escapeHTML(item.id)}" data-message-signature="${signature}">
    <strong>${escapeHTML(t("pet.inspection.healthy"))}</strong>
    <time datetime="${escapeHTML(snapshot.last_checked_at || item.created_at)}">${escapeHTML(checked)}</time>
    <span>${escapeHTML(summary)}</span>
  </aside>`;
}

function toolLifecycleKey(item: ConversationItem): string {
  if (item.category !== "tool" || !["agent_command_started", "agent_command_finished"].includes(item.kind)) return "";
  const payload = item.payload || {};
  const lifecycleID = String(payload.tool_call_id || payload.tool_use_id || "").trim();
  const scope = `${item.task_id}:${item.turn_id || item.round_id || ""}:${item.agent_id || item.from_agent_id || ""}`;
  if (lifecycleID) return `${scope}:id:${lifecycleID}`;
  const command = String(payload.command || item.summary || "").trim();
  return command ? `${scope}:command:${command}` : "";
}

// Backends emit separate lifecycle events for one tool call. Keep the started
// row visible while it is running, then fold the matching completion payload
// into that row. The command fallback also repairs history recorded before
// tool-call IDs were persisted.
export function coalesceToolConversationItems(items: ConversationItem[]): ConversationItem[] {
  const result: ConversationItem[] = [];
  const pending = new Map<string, number[]>();
  for (const item of items) {
    const key = toolLifecycleKey(item);
    if (key && item.kind === "agent_command_started") {
      const indices = pending.get(key) || [];
      indices.push(result.length);
      pending.set(key, indices);
      result.push(item);
      continue;
    }
    if (key && item.kind === "agent_command_finished") {
      const indices = pending.get(key);
      const index = indices?.pop();
      if (index !== undefined) {
        if (!indices?.length) pending.delete(key);
        const started = result[index];
        result[index] = {
          ...started,
          kind: item.kind,
          summary: item.summary && item.summary !== item.kind ? item.summary : started.summary,
          payload: {...(started.payload || {}), ...(item.payload || {})},
        };
        continue;
      }
    }
    result.push(item);
  }
  return result;
}

// The rows the conversation actually renders. Tool lifecycles are folded into
// one row and delivered channel replies are hidden by their status card, so
// these are also the only rows that can be measured or windowed.
export function conversationRenderableItems(items: ConversationItem[]): ConversationItem[] {
  return coalesceWatchdogUpdates(
    conversationItemsWithContent(coalesceToolConversationItems(withoutSupersededStreamItems(items))),
  );
}

// A Turn keeps at most one backend stream placeholder (route_kind
// backend_stream): text a backend has shown before it knows whether the text
// is a progress update or the final reply. The server replaces it with a newer
// placeholder, deletes it when the same text is stored as a durable update, and
// deletes it when the final reply is stored. The live list only appends rows
// after the newest sequence, so hide the copies the server already superseded;
// otherwise the same text would show twice until the next full reload.
export function withoutSupersededStreamItems(items: ConversationItem[]): ConversationItem[] {
  // Per Turn, the newest sequence a stream placeholder must reach to stay:
  // newer placeholders and durable updates raise it, the final reply hides all.
  const keepFrom = new Map<string, number>();
  for (const item of items) {
    if (!item.turn_id) continue;
    const sequence = item.route_kind === "turn_result" ? Infinity
      : item.kind === "agent_message_update" ? item.sequence : -1;
    if (sequence > (keepFrom.get(item.turn_id) ?? -1)) keepFrom.set(item.turn_id, sequence);
  }
  return items.filter(item => item.route_kind !== "backend_stream" || item.sequence >= (keepFrom.get(item.turn_id || "") ?? -1));
}

export function conversationItemKeys(items: ConversationItem[]): string[] {
  return conversationRenderableItems(items).map(item => item.id);
}

export interface ConversationWindowOptions {
  heights: ReadonlyMap<string, number>;
  scrollTop: number;
  clientHeight: number;
  /** Height of the "load earlier" row above the items, including its margin. */
  headerHeight?: number;
  /** Padding at the top of the scroll container. */
  paddingTop?: number;
  overscanPx?: number;
  estimateHeight?: number;
  /** The reader is at (or is being sent to) the newest message. */
  atBottom?: boolean;
  /** First item currently in view; the window must keep it rendered. */
  anchorKey?: string;
  /** Focused message; recycling must not drop its focus. */
  pinnedKey?: string;
}

export interface ConversationWindow {
  /** First rendered item index (inclusive). */
  start: number;
  /** Last rendered item index (exclusive). */
  end: number;
  topHeight: number;
  bottomHeight: number;
  totalHeight: number;
}

const conversationWindowMaxSpan = 240;

// Window math for the variable-height message list. Item offsets come from the
// measured-height cache with an estimate for rows that have never been on
// screen; spacers stand in for everything outside [start, end), so the scroll
// height stays continuous while only a bounded set of rows is in the DOM.
export function conversationWindow(keys: string[], options: ConversationWindowOptions): ConversationWindow {
  const count = keys.length;
  if (!count) return {start: 0, end: 0, topHeight: 0, bottomHeight: 0, totalHeight: 0};
  const estimate = Number.isFinite(options.estimateHeight) && (options.estimateHeight || 0) > 0
    ? options.estimateHeight as number : 96;
  const overscan = Math.max(0, options.overscanPx ?? 600);
  const clientHeight = Math.max(0, options.clientHeight || 0);
  const prefix = new Array<number>(count + 1);
  prefix[0] = 0;
  for (let index = 0; index < count; index += 1) {
    const measured = options.heights.get(keys[index]);
    prefix[index + 1] = prefix[index] + (Number.isFinite(measured) && (measured as number) >= 0 ? measured as number : estimate);
  }
  const totalHeight = prefix[count];
  const chrome = Math.max(0, (options.headerHeight || 0) + (options.paddingTop || 0));
  const viewTop = options.atBottom
    ? Math.max(0, totalHeight - clientHeight)
    : Math.max(0, (options.scrollTop || 0) - chrome);
  const viewBottom = viewTop + clientHeight;
  // First item whose bottom edge is past the overscanned top of the viewport.
  const startAt = (offset: number): number => {
    let low = 0;
    let high = count;
    while (low < high) {
      const middle = (low + high) >> 1;
      if (prefix[middle + 1] > offset) high = middle;
      else low = middle + 1;
    }
    return Math.min(count - 1, low);
  };
  // First item whose top edge is at/after the overscanned bottom edge.
  const endAt = (offset: number): number => {
    let low = 1;
    let high = count;
    while (low < high) {
      const middle = (low + high) >> 1;
      if (prefix[middle] >= offset) high = middle;
      else low = middle + 1;
    }
    return low;
  };
  let start = startAt(viewTop - overscan);
  let end = Math.max(start + 1, endAt(viewBottom + overscan));
  for (const key of [options.anchorKey, options.pinnedKey]) {
    if (!key) continue;
    const index = keys.indexOf(key);
    // Keep the anchor/pinned row rendered. The span cap protects the DOM bound
    // if focus or the scrollbar sits far outside the viewport.
    if (index < start && end - index <= conversationWindowMaxSpan) start = index;
    else if (index >= end && index + 1 - start <= conversationWindowMaxSpan) end = index + 1;
  }
  return {
    start,
    end,
    topHeight: prefix[start],
    bottomHeight: totalHeight - prefix[end],
    totalHeight,
  };
}

function conversationSpacer(position: "top" | "bottom", height: number): string {
  if (height <= 0) return "";
  return `<div class="conversation-spacer" data-ui-key="conversation-spacer-${position}" aria-hidden="true" style="height:${Math.round(height * 100) / 100}px"></div>`;
}

export function renderConversationList(
  items: ConversationItem[],
  detail: TaskDetail | null,
  hasMore: boolean,
  windowOptions?: ConversationWindowOptions,
): string {
  const renderable = conversationRenderableItems(items);
  const latestReply = latestMainReplyId(renderable);
  const window = windowOptions
    ? conversationWindow(renderable.map(item => item.id), windowOptions)
    : null;
  const visible = window ? renderable.slice(window.start, window.end) : renderable;
  const history = (renderConversationWithOrchestration(visible, detail, item => renderConversationItem(item, item.id === latestReply), renderable) || `<div class="empty">暂无符合筛选条件的记录。</div>`) + imagePreviewDialog();
  return `${hasMore ? `<button type="button" id="load-older-conversation" class="load-older">加载更早记录</button>` : ""}${window ? conversationSpacer("top", window.topHeight) : ""}${history}${window ? conversationSpacer("bottom", window.bottomHeight) : ""}`;
}
