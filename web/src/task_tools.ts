import {t, tr} from "./i18n.js";
import {icon} from "./icons.js";
import {renderHardwarePanel} from "./hardware_panel.js";
import {renderTaskMemory} from "./task_agents.js";
import type {HardwareGroup, TaskDetail, TaskMailOptions} from "./types.js";

export type TaskTool = "channel" | "context" | "hardware" | "mail" | "browser" | "memory";
export type TaskToolMode = "split";

export const TASK_TOOL_DEFAULT_WIDTH = 42;

export function normalizeTaskToolMode(_value: unknown): TaskToolMode {
  return "split";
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

const tools: Array<{id: TaskTool; label: string; iconName: string; group: "collab" | "inspect"}> = [
  {id: "channel", label: "渠道", iconName: "channel", group: "collab"},
  {id: "hardware", label: "硬件调试", iconName: "hardware", group: "collab"},
  {id: "mail", label: "邮件", iconName: "mail", group: "collab"},
  {id: "browser", label: "共享控制", iconName: "browser", group: "collab"},
  {id: "context", label: "Context", iconName: "context", group: "inspect"},
  {id: "memory", label: "Task Memory", iconName: "knowledge", group: "inspect"},
];

export {
  SHARED_CONTROL_FALLBACK_PROBE_MS,
  hasActiveBrowserTarget,
  hasActiveDesktopTarget,
  hasActiveSharedControlTarget,
  resolveInitialSharedControlMode,
  shouldRefreshSharedControlOnFallback,
  type SharedControlProbe,
} from "./shared_control_state.js";

function escapeHTML(value: unknown): string {
  return String(value ?? "")
    .replaceAll("&", "&amp;").replaceAll("<", "&lt;").replaceAll(">", "&gt;")
    .replaceAll('"', "&quot;").replaceAll("'", "&#039;");
}

export function taskToolShortLabel(tool: TaskTool | "workspace"): string {
  return t(`task.tool.short.${tool}`);
}

export function isTaskHardwareActive(groups?: ReadonlyArray<Pick<HardwareGroup, "mode">> | null): boolean {
  return Boolean(groups?.some(group => {
    const mode = String(group?.mode || "").trim();
    return Boolean(mode) && mode !== "off";
  }));
}

export function isTaskMailActive(options?: Pick<TaskMailOptions, "accounts"> | null): boolean {
  return Boolean(options?.accounts?.length);
}

export function syncTaskToolConnectedButton(button: Element, connected: boolean): void {
  button.classList.toggle("connected", connected);
  if (button.getAttribute?.("data-task-tool") === "browser") {
    if (connected) button.setAttribute("aria-description", tr("已共享"));
    else button.removeAttribute("aria-description");
  }
  button.closest?.(".task-tool-pill")?.classList.toggle("connected", connected);
  const dots = button.querySelectorAll(".task-tool-status-dot");
  if (connected) {
    if (!dots.length) {
      const label = button.querySelector(".task-tool-label");
      const doc = button.ownerDocument;
      if (doc && typeof doc.createElement === "function") {
        const dot = doc.createElement("span");
        dot.className = "task-tool-status-dot";
        dot.setAttribute("aria-hidden", "true");
        if (label && label.parentNode === button) button.insertBefore(dot, label);
        else button.appendChild(dot);
      } else if (label && "insertAdjacentHTML" in label) {
        (label as HTMLElement).insertAdjacentHTML("beforebegin", `<span class="task-tool-status-dot" aria-hidden="true"></span>`);
      }
    } else if (dots.length > 1) {
      for (let i = 1; i < dots.length; i++) dots[i].remove();
    }
  } else {
    dots.forEach(dot => dot.remove());
  }
}

export function syncTaskToolConnected(
  tool: TaskTool,
  connected: boolean,
  root: ParentNode | null = typeof document !== "undefined" ? document : null,
): void {
  if (!root) return;
  root.querySelectorAll(`[data-task-tool="${tool}"]`).forEach(button => {
    syncTaskToolConnectedButton(button, connected);
  });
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
    mailActive?: boolean;
    browserActive?: boolean;
    pinned?: boolean;
  } = {},
): string {
  const visible = tools.filter(tool => tool.id !== "channel" || options.includeChannel !== false);
  const renderButton = (tool: typeof tools[number]): string => {
    const connected = (tool.id === "channel" && Boolean(options.channelConnected))
      || (tool.id === "hardware" && Boolean(options.hardwareActive))
      || (tool.id === "mail" && Boolean(options.mailActive))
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
    const isActive = active === tool.id;
    const classes = `icon-button task-tool-button${isActive ? " active" : ""}${connected ? " connected" : ""}${pending > 0 ? " has-pending" : ""}`;
    const mainButton = `<button type="button" data-task-tool="${tool.id}" class="${classes}" title="${escapeHTML(labelWithPending)}" aria-label="${escapeHTML(label)}" aria-expanded="${isActive}"${tool.id === "browser" && connected ? ` aria-description="${tr("已共享")}"` : ""}><span class="task-tool-icon" aria-hidden="true">${icon(tool.iconName)}</span>${dot}<span class="task-tool-label">${escapeHTML(shortLabel)}</span>${badge}</button>`;
    if (!isActive) return mainButton;
    const pinned = Boolean(options.pinned);
    const pinLabel = tr(pinned ? "取消固定" : "固定面板");
    const pillClasses = `task-tool-pill active${connected ? " connected" : ""}${pending > 0 ? " has-pending" : ""}`;
    return `<span class="${pillClasses}" data-task-tool-pill="${tool.id}">${mainButton}<button type="button" id="pin-task-tool" data-task-tool-pin="${tool.id}" class="icon-button task-tool-pin task-tool-inline-pin${pinned ? " active" : ""}" title="${escapeHTML(pinLabel)}" aria-label="${escapeHTML(pinLabel)}" aria-pressed="${pinned}">${icon("pin")}</button></span>`;
  };

  const parts: string[] = [];
  let prevGroup = "";
  for (const tool of visible) {
    if (prevGroup && prevGroup !== tool.group) {
      parts.push(`<span class="task-tool-divider" data-tool-divider="inspect" aria-hidden="true"></span>`);
    }
    parts.push(renderButton(tool));
    prevGroup = tool.group;
  }
  return parts.join("");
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
  agentID = "",
): string {
  // A saved or linked "permissions" entry resolves to the channel page; the
  // approval section is part of channelHTML now, so there is never a blank page.
  if ((tool as string) === "permissions") tool = "channel";
  if (tool === "channel") return channelHTML;
  if (tool === "context") {
    const scope = escapeHTML(taskToolScope(tool, agentID));
    const scopeBar = scope ? `<div class="task-tool-context-scope"><small class="task-tool-panel-scope" title="${scope}">${scope}</small></div>` : "";
    return `${scopeBar}${contextHTML}`;
  }
  if (tool === "memory") return `<div class="task-memory-tool">${renderTaskMemory(detail.memory, detail.turns || [], detail.task)}</div>`;
  if (tool === "hardware") return renderHardwarePanel(detail);
  if (tool === "mail") return mailHTML;
  return "";
}

export function taskToolScope(tool: TaskTool | "", agentID: string): string {
  return tool === "context" && agentID ? t("task.tool.agentScope", {agent: agentID}) : "";
}

export function renderTaskToolPanel(
  tool: TaskTool | "",
  detail: TaskDetail,
  agentID: string,
  contextHTML: string,
  _mode: TaskToolMode = "split",
  channelHTML = "",
  _pinned = false,
  mailHTML = "",
  desktopContent: string | ((detail: TaskDetail, header?: string) => string) = "",
): string {
  const desktop = tool === "browser" && typeof desktopContent === "function" && !detail.task.read_only;
  const resizer = `<div id="task-tool-resizer" class="task-tool-resizer" role="separator" aria-label="调整工具面板宽度" aria-orientation="vertical" aria-valuemin="30" aria-valuemax="70" tabindex="0" title="拖动调整宽度，双击恢复默认"></div>`;
  const panel = `<aside class="task-tool-panel ${tool ? "open" : ""} split${desktop ? " desktop-task-panel" : ""}" data-task-panel="${tool}">${resizer}`;
  if (desktop && typeof desktopContent === "function") return `${panel}${desktopContent(detail)}</aside>`;
  const body = tool === "browser" ? (typeof desktopContent === "function" ? desktopContent(detail) : desktopContent)
    : renderTaskToolContent(tool, detail, contextHTML, channelHTML, mailHTML, agentID);
  return `${panel}
    <div id="task-tool-panel-body">${body}</div>
  </aside>`;
}
