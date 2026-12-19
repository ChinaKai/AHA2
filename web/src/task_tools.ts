import {t, tr} from "./i18n.js";
import {icon} from "./icons.js";
import {renderHardwareGroupSwitcher, renderHardwarePanel} from "./hardware_panel.js";
import {renderTaskMemory} from "./task_agents.js";
import type {TaskDetail} from "./types.js";

export type TaskTool = "channel" | "context" | "hardware" | "mail" | "browser" | "memory";
export type TaskToolMode = "split" | "fullscreen";

export const TASK_TOOL_DEFAULT_WIDTH = 42;

export function normalizeTaskToolMode(value: unknown): TaskToolMode {
  return value === "fullscreen" ? "fullscreen" : "split";
}

export function normalizeTaskToolWidth(value: unknown): number {
  const width = Number(value);
  if (!Number.isFinite(width)) return TASK_TOOL_DEFAULT_WIDTH;
  return Math.min(70, Math.max(30, Math.round(width * 1000) / 1000));
}

export function normalizePinnedTaskTool(value: unknown): TaskTool | "" {
  // Permission requests used to live in their own tool; old saved layouts map
  // to the channel page that now owns them instead of leaving a blank panel.
  if (value === "permissions") return "channel";
  return tools.some(tool => tool.id === value) ? value as TaskTool : "";
}

const tools: Array<{id: TaskTool; label: string; iconName: string; group: "collab" | "inspect"; secondary?: boolean}> = [
  {id: "channel", label: "渠道", iconName: "channel", group: "collab"},
  {id: "hardware", label: "硬件调试", iconName: "hardware", group: "collab"},
  {id: "mail", label: "邮件", iconName: "mail", group: "collab", secondary: true},
  {id: "browser", label: "共享控制", iconName: "browser", group: "collab", secondary: true},
  {id: "context", label: "Context", iconName: "context", group: "inspect"},
  {id: "memory", label: "Task Memory", iconName: "knowledge", group: "inspect"},
];

export interface SharedControlProbe {
  desktop?: {session?: {id?: string; expires_at?: string} | null} | null;
  browser?: {
    grants?: Array<{status?: string; expires_at?: string; session?: {state?: string} | null}>;
    session?: {state?: string} | null;
  } | null;
}

function isActiveBrowserSessionState(state?: string): boolean {
  return Boolean(state && state !== "closed" && state !== "error");
}

function isExpiredSharedControlTime(expiresAt: string | undefined, now: number): boolean {
  if (!expiresAt) return false;
  const parsed = Date.parse(expiresAt);
  if (!Number.isFinite(parsed)) return false;
  // Go zero time.Time (e.g. "0001-01-01T00:00:00Z", or year <= 1 with tz offset) means no expiry.
  if (new Date(parsed).getUTCFullYear() <= 1) return false;
  return parsed <= now;
}

export function hasActiveSharedControlTarget(probe?: SharedControlProbe | null, now = Date.now()): boolean {
  const session = probe?.desktop?.session;
  if (session?.id && !isExpiredSharedControlTime(session.expires_at, now)) return true;
  const browser = probe?.browser;
  if (isActiveBrowserSessionState(browser?.session?.state)) return true;
  if ((browser?.grants || []).some(grant => {
    if (grant.status !== "active") return false;
    if (isExpiredSharedControlTime(grant.expires_at, now)) return false;
    return !grant.session || isActiveBrowserSessionState(grant.session.state);
  })) return true;
  return false;
}

export function shouldAutoCollapseSharedControl(
  detail: Pick<TaskDetail, "task">,
  probe?: SharedControlProbe | null,
  now = Date.now(),
): boolean {
  if (detail.task.read_only || detail.task.status === "draft") return true;
  return !hasActiveSharedControlTarget(probe, now);
}

function escapeHTML(value: unknown): string {
  return String(value ?? "")
    .replaceAll("&", "&amp;").replaceAll("<", "&lt;").replaceAll(">", "&gt;")
    .replaceAll('"', "&quot;").replaceAll("'", "&#039;");
}

export function taskToolShortLabel(tool: TaskTool | "workspace"): string {
  return t(`task.tool.short.${tool}`);
}

export function renderTaskToolButtons(
  active: TaskTool | "",
  options: {
    includeChannel?: boolean;
    channelConnected?: boolean;
    channelLabel?: string;
    pendingPermissions?: number;
    pendingMail?: number;
    hardwareActive?: boolean;
    browserActive?: boolean;
    workspaceMenuHTML?: string;
  } = {},
): string {
  const visible = tools.filter(tool => tool.id !== "channel" || options.includeChannel !== false);
  const renderButton = (tool: typeof tools[number], inMenu: boolean): string => {
    const connected = (tool.id === "channel" && Boolean(options.channelConnected))
      || (tool.id === "hardware" && Boolean(options.hardwareActive))
      || (tool.id === "browser" && Boolean(options.browserActive));
    const label = tool.id === "channel" && options.channelLabel ? options.channelLabel : taskToolTitle(tool.id);
    // Permission requests belong to the channel page, so its badge carries the
    // same pending count the removed permissions tool used to show.
    const pending = tool.id === "channel" || tool.id === "mail"
      ? Math.max(0, Number(tool.id === "channel" ? options.pendingPermissions : options.pendingMail) || 0)
      : 0;
    const labelWithPending = pending > 0 ? `${label}（${pending > 99 ? "99+" : pending} 条待审批）` : label;
    const badge = pending > 0 ? `<span class="task-tool-badge">${pending > 99 ? "99+" : pending}</span>` : "";
    const shortLabel = taskToolShortLabel(tool.id);
    const dot = connected ? `<span class="task-tool-status-dot" aria-hidden="true"></span>` : "";
    if (inMenu) {
      return `<button type="button" role="menuitem" data-task-tool="${tool.id}" data-task-tool-overflow="true" class="task-tool-more-item ${active === tool.id ? "active" : ""} ${connected ? "connected" : ""} ${pending > 0 ? "has-pending" : ""}" title="${escapeHTML(labelWithPending)}" aria-label="${escapeHTML(label)}">${dot}<span class="task-tool-label">${escapeHTML(shortLabel)}</span>${badge}</button>`;
    }
    return `<button type="button" data-task-tool="${tool.id}" data-tool-priority="${tool.secondary ? "secondary" : "primary"}" class="icon-button task-tool-button ${active === tool.id ? "active" : ""} ${connected ? "connected" : ""} ${pending > 0 ? "has-pending" : ""}" title="${escapeHTML(labelWithPending)}" aria-label="${escapeHTML(label)}"><span class="task-tool-icon" aria-hidden="true">${icon(tool.iconName)}</span>${dot}<span class="task-tool-label">${escapeHTML(shortLabel)}</span>${badge}</button>`;
  };

  const parts: string[] = [];
  let prevGroup = "";
  for (const tool of visible) {
    if (prevGroup && prevGroup !== tool.group) {
      parts.push(`<span class="task-tool-divider" data-tool-divider="inspect" aria-hidden="true"></span>`);
    }
    parts.push(renderButton(tool, false));
    prevGroup = tool.group;
  }

  const secondary = visible.filter(tool => tool.secondary);
  const moreActive = secondary.some(tool => tool.id === active);
  const morePending = secondary.reduce((sum, tool) => sum + (tool.id === "mail" ? Math.max(0, Number(options.pendingMail) || 0) : 0), 0);
  const moreBadge = morePending > 0 ? `<span class="task-tool-badge">${morePending > 99 ? "99+" : morePending}</span>` : "";
  const moreItems = `${options.workspaceMenuHTML || ""}${secondary.map(tool => renderButton(tool, true)).join("")}`;
  parts.push(`<span class="task-tool-divider task-tool-more-divider" aria-hidden="true"></span><details class="task-tool-more" data-task-tool-more>
    <summary class="task-tool-button task-tool-more-trigger ${moreActive ? "active" : ""} ${morePending > 0 ? "has-pending" : ""}" title="${escapeHTML(t("task.tool.more"))}" aria-label="${escapeHTML(t("task.tool.more"))}" aria-haspopup="menu" aria-expanded="false"><span class="task-tool-label">${escapeHTML(t("task.tool.more"))} ▾</span>${moreBadge}</summary>
    <div class="task-tool-more-menu" role="menu">${moreItems}</div>
  </details>`);
  return parts.join("");
}

export interface TaskToolMoreSummaryLike {
  setAttribute(name: string, value: string): void;
  focus?: () => void;
}

export interface TaskToolMoreDetailsLike {
  open: boolean;
  contains?: (node: unknown) => boolean;
  querySelector(selector: string): TaskToolMoreSummaryLike | null;
}

export interface TaskToolMoreRootLike {
  querySelectorAll(selector: string): Iterable<TaskToolMoreDetailsLike>;
}

export function syncTaskToolMoreExpanded(details: TaskToolMoreDetailsLike): void {
  details.querySelector("summary")?.setAttribute("aria-expanded", details.open ? "true" : "false");
}

export interface TaskToolMoreClickTargetLike {
  closest(selector: string): {getAttribute?(name: string): string | null} | null;
}

export function closeTaskToolMoreOnItemClick(
  more: TaskToolMoreDetailsLike,
  target: TaskToolMoreClickTargetLike | null | undefined,
): boolean {
  if (!more.open || !target) return false;
  const item = target.closest(".task-tool-more-item");
  if (!item || item.getAttribute?.("aria-disabled") === "true") return false;
  more.open = false;
  syncTaskToolMoreExpanded(more);
  return true;
}

export function closeTaskToolMoreMenus(
  root: TaskToolMoreRootLike,
  options: {exceptTarget?: unknown; restoreFocus?: boolean} = {},
): boolean {
  let closed = false;
  for (const menu of root.querySelectorAll(".task-tool-more[open]")) {
    if (options.exceptTarget && typeof menu.contains === "function" && menu.contains(options.exceptTarget)) continue;
    menu.open = false;
    syncTaskToolMoreExpanded(menu);
    if (options.restoreFocus) menu.querySelector("summary")?.focus?.();
    closed = true;
  }
  return closed;
}

export function taskToolTitle(tool: TaskTool | ""): string {
  if (tool === "context" || tool === "memory") return t(`task.tool.${tool}`);
  return tr(tools.find(item => item.id === tool)?.label || "Task 工具");
}

export function renderTaskToolContent(
  tool: TaskTool | "",
  detail: TaskDetail,
  contextHTML: string,
  channelHTML = "",
  mailHTML = "",
): string {
  // A saved or linked "permissions" entry resolves to the channel page; the
  // approval section is part of channelHTML now, so there is never a blank page.
  if ((tool as string) === "permissions") tool = "channel";
  if (tool === "channel") return channelHTML;
  if (tool === "context") return contextHTML;
  if (tool === "memory") return `<div class="task-memory-tool">${renderTaskMemory(detail.memory, detail.turns || [])}</div>`;
  if (tool === "hardware") return renderHardwarePanel(detail);
  if (tool === "mail") return mailHTML;
  return "";
}

export function taskToolScope(tool: TaskTool | "", agentID: string): string {
  return tool === "context" ? t("task.tool.agentScope", {agent: agentID}) : "";
}

export function renderTaskToolPanel(
  tool: TaskTool | "",
  detail: TaskDetail,
  agentID: string,
  contextHTML: string,
  mode: TaskToolMode,
  channelHTML = "",
  pinned = false,
  mailHTML = "",
  desktopContent: string | ((detail: TaskDetail, header?: string) => string) = "",
): string {
  const switchLabel = t(mode === "split" ? "task.tool.expand" : "task.tool.split");
  const hardwareSwitcher = tool === "hardware" ? renderHardwareGroupSwitcher(detail) : "";
  const scope = escapeHTML(taskToolScope(tool, agentID));
  const scopeLabel = scope ? `<small class="task-tool-panel-scope" title="${scope}">${scope}</small>` : "";
  const pinLabel = tr(pinned ? "取消固定" : "固定面板");
  const close = tr("关闭");
  const actions = `<div class="task-tool-panel-actions">
    <button type="button" id="pin-task-tool" class="icon-button task-tool-pin ${pinned ? "active" : ""}" title="${pinLabel}" aria-label="${pinLabel}" aria-pressed="${pinned}">${icon("pin")}</button>
    <button type="button" id="toggle-task-tool-mode" class="task-tool-mode-toggle" title="${switchLabel}" aria-label="${switchLabel}">${icon("panel")}<span>${switchLabel}</span></button>
    <button type="button" id="close-task-tool" class="icon-button" title="${close}" aria-label="${close}">${icon("close")}</button>
  </div>`;
  const desktop = tool === "browser" && typeof desktopContent === "function" && !detail.task.read_only;
  const header = `<header class="task-tool-panel-head${desktop ? " desktop-task-header" : ""}"><div class="task-tool-panel-title"><div class="task-tool-panel-title-row"><h3>${escapeHTML(taskToolTitle(tool))}</h3>${scopeLabel}${hardwareSwitcher}</div></div>${actions}</header>`;
  const resizer = `<div id="task-tool-resizer" class="task-tool-resizer" role="separator" aria-label="调整工具面板宽度" aria-orientation="vertical" aria-valuemin="30" aria-valuemax="70" tabindex="0" title="拖动调整宽度，双击恢复默认"></div>`;
  const panel = `<aside class="task-tool-panel ${tool ? "open" : ""} ${mode}${desktop ? " desktop-task-panel" : ""}" data-task-panel="${tool}">${resizer}`;
  if (desktop && typeof desktopContent === "function") return `${panel}${desktopContent(detail, header)}</aside>`;
  const body = tool === "browser" ? (typeof desktopContent === "function" ? desktopContent(detail) : desktopContent)
    : renderTaskToolContent(tool, detail, contextHTML, channelHTML, mailHTML);
  return `${panel}${header}
    <div id="task-tool-panel-body">${body}</div>
  </aside>`;
}
