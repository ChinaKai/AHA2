import {loadTerminalAssets} from "./terminal_assets.js";
import {api} from "./api.js";
import {t, tr} from "./i18n.js";
import {mountHardwareTerminal} from "./hardware_terminal.js";
import type {HardwareTerminalBinding} from "./hardware_terminal.js";
import {icon} from "./icons.js";
import {copyText, layoutRect, layoutViewportHeight, layoutViewportWidth, resizeGrowingTextarea} from "./ui_helpers.js";
import type {
  HardwareGroup,
  HardwareIOEvent,
  HardwareResource,
  HardwareTerminalStatus,
  TaskDetail,
} from "./types.js";

type Transport = "serial" | "network";
type Notice = (type: "error" | "notice", message: string) => void;
type HardwareChange = (groups: HardwareGroup[]) => void;
type HardwareDraft = HardwareGroup & {_password?: string; _clearPassword?: boolean};

interface StreamState {
  items: Pick<HardwareIOEvent, "direction" | "data">[];
  latest: number;
  status: HardwareTerminalStatus | null;
  lastError: string;
}

interface PanelState {
  taskID: string;
  groups: HardwareDraft[];
  resources: HardwareResource[];
  selectedID: string;
  transport: Transport;
  sendEncoding: "text" | "hex";
  sendNewline: boolean;
  sendData: string;
  search?: string;
  configCollapsed: boolean;
  streams: Record<string, StreamState>;
}

const panelStates = new Map<string, PanelState>();
const terminalKeys: Record<string, string> = {
  enter: "\r",
  esc: "\x1b",
  tab: "\t",
  "ctrl-c": "\x03",
  up: "\x1b[A",
  down: "\x1b[B",
  left: "\x1b[D",
  right: "\x1b[C",
};
let pollGeneration = 0;
// True only while the panel's DOM is being swapped. Replacing the tree tears down
// whatever control had focus, and the browser fires a change event for it on the
// way out; that event must not be mistaken for a user edit.
let swappingPanelDOM = false;
let pollTimer = 0;
let pollEpoch = 0;
let realtime = false;
let activeTerminal: HardwareTerminalBinding | null = null;
let cleanupGroupMenuPortal: (() => void) | null = null;

function disposeGroupMenuPortal(): void {
  const cleanup = cleanupGroupMenuPortal;
  cleanupGroupMenuPortal = null;
  cleanup?.();
  if (typeof document !== "undefined" && document.body) {
    document.body.querySelectorAll?.(".hardware-title-group-menu-portal").forEach(node => node.remove());
  }
}

export function computeHardwareGroupMenuPosition(
  triggerRect: {left: number; top: number; right: number; bottom: number; width: number; height: number},
  viewportWidth: number,
  viewportHeight: number,
  contentHeight = 240,
): {left: number; top: number; width: number; maxHeight: number; flipped: boolean} {
  const pad = 8;
  const gap = 4;
  const safeVW = Math.max(200, viewportWidth || 360);
  const safeVH = Math.max(200, viewportHeight || 640);
  const maxAllowedWidth = Math.min(260, Math.max(160, safeVW - pad * 2));
  const width = Math.round(Math.min(Math.max(triggerRect.width, 180), maxAllowedWidth));
  const left = Math.round(Math.max(pad, Math.min(triggerRect.left, safeVW - width - pad)));
  const spaceBelow = Math.max(0, safeVH - triggerRect.bottom - gap - pad);
  const spaceAbove = Math.max(0, triggerRect.top - gap - pad);
  const flipped = spaceBelow < 140 && spaceAbove > spaceBelow;
  const available = flipped ? spaceAbove : spaceBelow;
  const maxHeight = Math.round(Math.max(80, Math.min(260, available)));
  const renderedHeight = Math.min(Math.max(contentHeight, 40), maxHeight);
  const top = flipped
    ? Math.round(Math.max(pad, triggerRect.top - gap - renderedHeight))
    : Math.round(Math.max(pad, Math.min(triggerRect.bottom + gap, safeVH - maxHeight - pad)));
  return {left, top, width, maxHeight, flipped};
}

const HARDWARE_AUTO_COPY_KEY = "aha2.hardware.autoCopy";

// Auto-copy is the default because selecting output is almost always followed by
// a paste somewhere; the toggle exists only for operators who want to select
// without touching the clipboard.
// localStorage is absent in the server-side render tests and can throw in a
// privacy-restricted context, so every access is best effort.
function hardwareAutoCopyStorage(): Storage | null {
  try {
    return typeof window === "undefined" ? null : window.localStorage ?? null;
  } catch {
    return null;
  }
}

export function hardwareAutoCopyEnabled(): boolean {
  return hardwareAutoCopyStorage()?.getItem(HARDWARE_AUTO_COPY_KEY) !== "0";
}

function setHardwareAutoCopy(enabled: boolean): void {
  try {
    hardwareAutoCopyStorage()?.setItem(HARDWARE_AUTO_COPY_KEY, enabled ? "1" : "0");
  } catch {
    // A blocked storage API must not break the console; the choice just does not
    // survive a reload.
  }
}

function escapeHTML(value: unknown): string {
  return String(value ?? "")
    .replaceAll("&", "&amp;").replaceAll("<", "&lt;").replaceAll(">", "&gt;")
    .replaceAll('"', "&quot;").replaceAll("'", "&#039;");
}

function cloneGroups(groups: HardwareGroup[] = []): HardwareDraft[] {
  return groups.map(group => ({
    ...group,
    serial: {...group.serial},
    network: {...group.network, ssh_auth: group.network.ssh_auth || "auto"},
    _password: "",
    _clearPassword: false,
  }));
}

function panelState(detail: TaskDetail): PanelState {
  let state = panelStates.get(detail.task.id);
  if (!state) {
    const groups = cloneGroups(detail.hardware || []);
    const selectedID = groups[0]?.id || "";
    state = {
      taskID: detail.task.id,
      groups,
      resources: detail.hardware_resources || [],
      selectedID,
      transport: groups[0]?.mode === "network" ? "network" : "serial",
      sendEncoding: "text",
      sendNewline: true,
      sendData: "",
      configCollapsed: groups.length > 0,
      streams: {},
    };
    panelStates.set(detail.task.id, state);
  } else if (detail.hardware) {
    const selected = state.selectedID;
    state.groups = cloneGroups(detail.hardware);
    state.resources = detail.hardware_resources || state.resources;
    state.selectedID = state.groups.some(group => group.id === selected) ? selected : (state.groups[0]?.id || "");
    if (selected !== state.selectedID) state.sendData = "";
    reconcileTransport(state);
  }
  return state;
}

function selectedGroup(state: PanelState): HardwareDraft | undefined {
  return state.groups.find(group => group.id === state.selectedID);
}

function supports(group: HardwareDraft | undefined, transport: Transport): boolean {
  if (!group) return false;
  if (transport === "serial") {
    return (group.mode === "serial" || group.mode === "both") && Boolean(group.serial.device);
  }
  if (!(group.mode === "network" || group.mode === "both")) return false;
  return adbUSB(group.network) ? Boolean(group.network.adb_serial) : Boolean(group.network.host);
}

// ADB USB direct is addressed by device serial only; a row without
// adb_connection predates the split and is wireless debugging.
function adbUSB(network: HardwareResource["network"]): boolean {
  return network.protocol === "adb" && network.adb_connection === "usb";
}

function networkEndpointText(network: HardwareResource["network"]): string {
  if (adbUSB(network)) return network.adb_serial ? `USB ${network.adb_serial}` : "";
  return network.host ? `${network.host}:${network.port}` : "";
}

// Whenever the group list or the selection changes without the user picking a
// transport, the transport has to be one the selected group actually supports.
// Otherwise the console stays bound to the previous group's transport: 连接 is
// disabled and the terminal never mounts, which reads as "the new hardware needs
// a page reload before it can be used".
function reconcileTransport(state: PanelState): void {
  const group = selectedGroup(state);
  if (!supports(group, state.transport)) {
    state.transport = group?.mode === "network" ? "network" : "serial";
  }
}

function streamKey(state: PanelState): string {
  return `${state.selectedID}:${state.transport}`;
}

function currentStream(state: PanelState): StreamState {
  const key = streamKey(state);
  return state.streams[key] ||= {items: [], latest: 0, status: null, lastError: ""};
}

function selectedGroupLabel(state: PanelState): string {
  const index = state.groups.findIndex(group => group.id === state.selectedID);
  const group = index >= 0 ? state.groups[index] : undefined;
  return group?.description || (group ? `硬件 ${index + 1}` : "暂无硬件资源");
}

function protocol(group?: HardwareGroup, transport?: Transport): string {
  if (transport === "serial" || group?.mode === "serial") return t("hw.serial");
  if (!group || group.mode === "off") return "—";
  const name = adbUSB(group.network) ? "USB ADB" : (group.network.protocol === "telnet" ? "Telnet" : (group.network.protocol || "TCP").toUpperCase());
  return !transport && group.mode === "both" ? t("hw.serial") + " / " + name : name;
}

function groupText(state: PanelState, group: HardwareGroup, index: number): string {
  const status = (["network", "serial"] as const).map(kind => state.streams[`${group.id}:${kind}`]?.status).filter(Boolean);
  const connection = status.find(item => item?.connected) || status[0];
  return [group.description || `硬件 ${index + 1}`, protocol(group), connection ? tr(statusText(connection)) : t("hw.none")].join(" · ");
}

function groupOption(state: PanelState, group: HardwareGroup, index: number): string {
  const text = groupText(state, group, index);
  return `<button type="button" data-hardware-title-group="${escapeHTML(group.id)}" class="${group.id === state.selectedID ? "active" : ""}" title="${escapeHTML(text)}">${escapeHTML(text)}</button>`;
}

function syncTitleGroupSwitcher(state: PanelState): void {
  const trigger = document.querySelector<HTMLButtonElement>("#hardware-title-group-trigger");
  const menu = document.querySelector<HTMLElement>("#hardware-title-group-menu");
  if (!trigger || !menu) return;
  const label = trigger.querySelector<HTMLElement>("span");
  if (label) label.textContent = selectedGroupLabel(state);
  trigger.disabled = state.groups.length === 0;
  menu.innerHTML = state.groups.map((group, index) => groupOption(state, group, index)).join("");
}

function hardwareGroupsSignature(groups: HardwareGroup[]): string {
  return JSON.stringify(groups.map(group => ({
    id: group.id,
    resource_id: group.resource_id || "",
    position: group.position,
    description: group.description,
    mode: group.mode,
    serial: group.serial,
    network: group.network,
    username: group.username || "",
    password_configured: group.password_configured,
    access: group.access,
  })));
}

export function renderHardwareGroupSwitcher(detail: TaskDetail): string {
  const state = panelState(detail);
  const options = state.groups.map((group, index) => groupOption(state, group, index)).join("");
  return `<div class="hardware-title-group-switcher">
    <button type="button" id="hardware-title-group-trigger" class="hardware-title-group-trigger" aria-haspopup="menu" aria-expanded="false" ${state.groups.length ? "" : "disabled"}><span>${escapeHTML(selectedGroupLabel(state))}</span>${icon("chevron-down")}</button>
    <div id="hardware-title-group-menu" class="hardware-title-group-menu" role="menu" hidden>${options}</div>
  </div>`;
}

function statusClass(status: HardwareTerminalStatus | null): string {
  if (status?.connected) return "good";
  if (status?.status === "error") return "bad";
  return "muted";
}

function statusText(status: HardwareTerminalStatus | null): string {
  if (status?.connected) return "已连接";
  if (status?.status === "error") return "连接错误";
  return "未连接";
}

function terminalStatusText(status: HardwareTerminalStatus | null): string {
  if (!status?.connected) return tr(statusText(status));
  return realtime ? t("hw.realtime") : t("hw.polling");
}

function terminalReplayData(stream: StreamState): string {
  return stream.items
    .filter(item => item.direction === "rx")
    .map(item => item.data)
    .join("");
}

function bytesToBase64(data: Uint8Array): string {
  let value = "";
  for (let offset = 0; offset < data.length; offset += 0x8000) {
    value += String.fromCharCode(...data.subarray(offset, offset+0x8000));
  }
  return btoa(value);
}

function networkProtocolLabel(resource: HardwareResource): string {
  if (resource.network.protocol === "adb") {
    if (adbUSB(resource.network)) return "ADB（USB 直连）";
    return resource.network.adb_connection === "tcp" ? "ADB（网络直连）" : "ADB（无线调试）";
  }
  return {telnet: "Telnet", raw: "Raw TCP", ssh: "SSH", adb: "ADB"}[resource.network.protocol] || resource.network.protocol;
}

function resourceNetworkPort(resource: HardwareResource): number {
  if (resource.network.port) return resource.network.port;
  if (resource.network.protocol === "ssh") return 22;
  if (resource.network.protocol === "adb") return 5555;
  return 23;
}

function resourceEndpoints(resource: HardwareResource): string {
  const endpoints: string[] = [];
  if (resource.serial.device) endpoints.push(resource.serial.device);
  if (adbUSB(resource.network)) {
    if (resource.network.adb_serial) endpoints.push(`${networkProtocolLabel(resource)} ${resource.network.adb_serial}`);
  } else if (resource.network.host) endpoints.push(`${networkProtocolLabel(resource)} ${resource.network.host}:${resourceNetworkPort(resource)}`);
  return endpoints.join(" / ") || "未配置端点";
}

function resourcePicker(state: PanelState, locked = false): string {
  return state.resources.map(resource => {
    const binding = state.groups.find(group => (group.resource_id || group.id) === resource.id);
    const resourceState = adbUSB(resource.network) || resource.network.adb_connection === "tcp"
      ? ""
      : resource.network.protocol === "adb"
      ? (resource.adb_paired_at ? " · 已配对" : " · 未配对")
      : (resource.password_configured ? " · 凭据已配置" : "");
    return `<article class="hardware-resource-choice ${binding ? "enabled" : ""} ${binding?.id === state.selectedID ? "selected" : ""}">
      <button type="button" class="hardware-resource-copy" data-hardware-resource-select="${escapeHTML(resource.id)}" ${binding ? "" : "disabled"}><span><strong>${escapeHTML(resource.description || resource.id)}</strong><small>${escapeHTML(resourceEndpoints(resource))}${resourceState}</small></span><em>${binding ? (binding.access === "read_write" ? "任务读写" : "任务只读") : (resource.access === "read_write" ? "读写" : "只读")}</em></button>
      <button type="button" class="hardware-toggle ${binding ? "active" : ""}" data-hardware-resource-toggle="${escapeHTML(resource.id)}" role="switch" ${locked ? "disabled" : ""} aria-label="启用 ${escapeHTML(resource.description || resource.id)}" aria-checked="${Boolean(binding)}">${binding ? "已启用" : "未启用"}</button>
    </article>`;
  }).join("");
}

export function renderHardwarePanel(detail: TaskDetail): string {
  const state = panelState(detail);
  const group = selectedGroup(state);
  const stream = currentStream(state);
  const canConnect = supports(group, state.transport);
  const connected = Boolean(stream.status?.connected);
  const readOnly = Boolean(detail.task.read_only || stream.status?.read_only || group?.access !== "read_write" || detail.task.status === "completed" || detail.task.status === "failed" || detail.task.status === "cancelled");
  const remoteReadOnly = Boolean(detail.task.read_only);
  const serialSelected = state.transport === "serial";
  const sendEncoding = serialSelected ? state.sendEncoding : "text";
  return `<div data-hw-locked="${Boolean(detail.task.read_only || group?.access !== "read_write" || ["completed", "failed", "cancelled"].includes(detail.task.status))}" id="hardware-tool" class="hardware-tool ${state.configCollapsed ? "config-collapsed" : ""}" data-task-id="${escapeHTML(detail.task.id)}">
    <details id="hardware-config" class="hardware-config" ${state.configCollapsed ? "" : "open"}>
      <summary>${icon("chevron-left")}<span class="hardware-config-back-label">返回终端</span></summary>
      <div class="hardware-config-body">
        <div class="hardware-binding-config">
          ${remoteReadOnly ? `<div class="field-help">这是其他设备的只读 Task，硬件绑定仅供查看；在本机接管后才能重新选择资源。</div>` : `<div class="hardware-resource-picker-head"><strong>系统硬件资源</strong><span>开启后仅供当前任务使用</span></div>
          ${state.resources.length ? `<input type="search" data-hardware-search value="${escapeHTML(state.search)}" placeholder="${t("hw.find")}" aria-label="${t("hw.find")}"><small data-hardware-no-results hidden>${t("hw.empty")}</small>` : ""}
          <div class="hardware-resource-picker">${resourcePicker(state, remoteReadOnly || detail.task.status === "completed") || `<div class="hardware-empty"><p>系统还没有硬件资源</p><a class="desktop-browser-cta" data-view-link href="#resources?tab=hardware">前往硬件资源页添加</a></div>`}</div>`}
        </div>
      </div>
    </details>
    <section class="hardware-console">
      <header class="hardware-console-toolbar">
        <button type="button" id="hardware-config-toggle" class="icon-button hardware-config-toggle${state.configCollapsed ? "" : " active"}" title="连接配置" aria-label="连接配置" aria-expanded="${state.configCollapsed ? "false" : "true"}" aria-controls="hardware-config">${icon("hardware")}</button>
        ${renderHardwareGroupSwitcher(detail)}
        <span class="hardware-transport-label">${escapeHTML(protocol(group, state.transport))}</span>
        <span id="hardware-status" class="hardware-status ${statusClass(stream.status)}">${terminalStatusText(stream.status)}</span>
        <span id="hardware-endpoint">${escapeHTML(stream.status?.endpoint || (serialSelected ? group?.serial.device : group ? networkEndpointText(group.network) : "") || "-")}</span>
        <div class="hardware-console-actions">
          <button type="button" id="hardware-connect" ${canConnect && !connected ? "" : "disabled"}>连接</button>
          <button type="button" id="hardware-disconnect" ${connected ? "" : "disabled"}>断开</button>
          <button type="button" id="hardware-auto-copy" class="terminal-toggle${hardwareAutoCopyEnabled() ? " active" : ""}" aria-pressed="${hardwareAutoCopyEnabled() ? "true" : "false"}" title="选中终端内容后自动复制到剪贴板">选中即复制</button>
          <button type="button" id="hardware-copy-output" title="复制终端内容（有选中时只复制选中部分）">${icon("copy")}</button>
          <button type="button" id="hardware-clear-output" title="清空当前显示">${icon("close")}</button>
        </div>
      </header>
      <div id="hardware-xterm" class="hardware-xterm"></div>
      <div class="hardware-terminal-keys">
        <button type="button" data-hardware-terminal-key="enter" title="Enter" ${readOnly || !connected ? "disabled" : ""}>↵</button>
        <button type="button" data-hardware-terminal-key="esc" title="Escape" ${readOnly || !connected ? "disabled" : ""}>Esc</button>
        <button type="button" data-hardware-terminal-key="tab" title="Tab" ${readOnly || !connected ? "disabled" : ""}>Tab</button>
        <button type="button" data-hardware-terminal-key="ctrl-c" title="Ctrl+C" ${readOnly || !connected ? "disabled" : ""}>^C</button>
        <button type="button" data-hardware-terminal-key="left" title="Left" ${readOnly || !connected ? "disabled" : ""}>←</button>
        <button type="button" data-hardware-terminal-key="up" title="Up" ${readOnly || !connected ? "disabled" : ""}>↑</button>
        <button type="button" data-hardware-terminal-key="down" title="Down" ${readOnly || !connected ? "disabled" : ""}>↓</button>
        <button type="button" data-hardware-terminal-key="right" title="Right" ${readOnly || !connected ? "disabled" : ""}>→</button>
      </div>
      <form id="hardware-send-form" class="hardware-send">
        <small data-hardware-target title="${escapeHTML(selectedGroupLabel(state))}">${t("hw.target")} · ${escapeHTML(selectedGroupLabel(state))} · ${escapeHTML(protocol(group, state.transport))}
          <b data-hardware-history ${connected || !stream.items.length ? "hidden" : ""}>${t("hw.history")}</b>
        </small>
        <select name="encoding" aria-label="发送格式" ${serialSelected ? "" : "disabled"}><option value="text" ${sendEncoding === "text" ? "selected" : ""}>文本</option><option value="hex" ${sendEncoding === "hex" ? "selected" : ""}>HEX</option></select>
        <textarea name="data" rows="1" placeholder="${readOnly ? "当前为只读" : "输入命令或数据"}" ${readOnly || !connected ? "disabled" : ""}>${escapeHTML(state.sendData)}</textarea>
        <button type="button" id="hardware-newline" class="terminal-toggle${state.sendNewline ? " active" : ""}" aria-pressed="${state.sendNewline ? "true" : "false"}" title="仅文本模式发送后追加回车换行" ${sendEncoding === "hex" ? "disabled" : ""}>CRLF</button>
        <button type="submit" class="primary" title="${t("hw.send")}" aria-label="${t("hw.send")}" ${readOnly || !connected ? "disabled" : ""}><span>${t("hw.send")}</span></button>
      </form>
      <div id="hardware-inline-error" class="hardware-inline-error">${escapeHTML(stream.lastError || stream.status?.error || stream.status?.record_error || "")}</div>
    </section>
  </div>`;
}

export function bindHardwarePanel(detail: TaskDetail, notify: Notice, onChange?: HardwareChange): void {
  stopHardwarePanel();
  const root = document.querySelector<HTMLElement>("#hardware-tool");
  if (!root) return;
  const state = panelState(detail);
  const generation = ++pollGeneration;
  syncTitleGroupSwitcher(state);
  const config = root.querySelector<HTMLDetailsElement>(".hardware-config");
  const configToggle = root.querySelector<HTMLButtonElement>("#hardware-config-toggle");
  const commandInput = root.querySelector<HTMLTextAreaElement>("#hardware-send-form textarea");
  const syncConfigState = (collapsed: boolean) => {
    state.configCollapsed = collapsed;
    if (config && config.open === collapsed) config.open = !collapsed;
    root.classList.toggle("config-collapsed", collapsed);
    if (configToggle) {
      configToggle.classList.toggle("active", !collapsed);
      configToggle.setAttribute("aria-expanded", collapsed ? "false" : "true");
    }
    if (!collapsed) cleanupGroupMenuPortal?.();
    if (commandInput) resizeGrowingTextarea(commandInput);
  };
  config?.addEventListener("toggle", () => {
    const collapsed = !config.open;
    syncConfigState(collapsed);
    if (collapsed && (!document.activeElement || config.contains(document.activeElement))) {
      configToggle?.focus();
    }
  });
  configToggle?.addEventListener("click", () => {
    syncConfigState(!state.configCollapsed);
  });

  const search = root.querySelector<HTMLInputElement>("[data-hardware-search]");
  function filterChoices(): void {
    if (!search) return;
    const query = search.value.trim().toLowerCase();
    state.search = search.value;
    let count = 0;
    root!.querySelectorAll<HTMLElement>(".hardware-resource-choice").forEach((row, index) => {
      const resource = state.resources[index];
      const tokens = resource ? [resource.network.protocol, resource.network.adb_connection, resource.mode, resource.serial.device ? t("hw.serial") : ""] : [];
      row.hidden = ![row.textContent, ...tokens].join(" ").toLowerCase().includes(query);
      if (!row.hidden) count++;
    });
    root!.querySelector<HTMLElement>("[data-hardware-no-results]")!.hidden = count > 0;
  }
  search?.addEventListener("input", filterChoices);
  filterChoices();
  const rerender = (focus?: string) => {
    if (!root.isConnected || generation !== pollGeneration) return;
    const restore = hardwarePanelPosition(focus);
    const body = document.querySelector<HTMLElement>("#task-tool-panel-body");
    if (!body) return;
    disposeGroupMenuPortal();
    swappingPanelDOM = true;
    try {
      body.innerHTML = renderHardwarePanel(detail);
    } finally {
      swappingPanelDOM = false;
    }
    bindHardwarePanel(detail, notify, onChange);
    restore();
  };
  const reportError = (error: unknown) => {
    if (!root.isConnected || generation !== pollGeneration) return;
    const message = error instanceof Error ? error.message : String(error);
    currentStream(state).lastError = message;
    const inline = document.querySelector<HTMLElement>("#hardware-inline-error");
    if (inline) inline.textContent = message;
    notify("error", message);
  };
  const saveBindings = async (resourceIDs: string[], message: string, changedID: string, enabling: boolean) => {
    if (detail.task.read_only || detail.task.status === "completed") {
      notify("error", "任务已完成，硬件启用关系只读；请先重新打开任务");
      return;
    }
    const bindings = resourceIDs.map(resourceID => {
      const existing = state.groups.find(group => (group.resource_id || group.id) === resourceID);
      return {id: existing?.id || resourceID, resource_id: resourceID};
    });
    const response = await api.updateTaskHardwareBindings(detail.task.id, bindings);
    if (generation !== pollGeneration || !root.isConnected) return;
    detail.hardware = response.groups;
    detail.hardware_resources = response.resources;
    state.groups = cloneGroups(response.groups);
    state.resources = response.resources;
    const next = state.groups.find(group => enabling && (group.resource_id || group.id) === changedID) ||
      state.groups.find(group => group.id === state.selectedID) || state.groups[0];
    if (state.selectedID !== next?.id) state.sendData = "";
    state.selectedID = next?.id || "";
    // A group saved with a mode the current transport cannot serve (a new SSH
    // group while the console sits on 串口) would otherwise leave 连接 disabled
    // until the page is reloaded.
    reconcileTransport(state);
    onChange?.(response.groups);
    notify("notice", message);
    rerender(`[data-hardware-resource-toggle="${CSS.escape(changedID)}"]`);
  };
  root.querySelectorAll<HTMLButtonElement>("[data-hardware-resource-toggle]").forEach(button => {
    button.addEventListener("click", () => {
      const resourceID = button.dataset.hardwareResourceToggle || "";
      const enabled = state.groups.some(group => (group.resource_id || group.id) === resourceID);
      const resourceIDs = state.groups.map(group => group.resource_id || group.id).filter(id => id !== resourceID);
      if (!enabled) resourceIDs.push(resourceID);
      button.disabled = true;
      void saveBindings(resourceIDs, enabled ? "已从任务关闭硬件" : "已为任务开启硬件", resourceID, !enabled).catch(reportError).finally(() => {
        if (button.isConnected) button.disabled = false;
      });
    });
  });
  root.querySelectorAll<HTMLButtonElement>("[data-hardware-resource-select]").forEach(button => {
    button.addEventListener("click", () => {
      const id = button.dataset.hardwareResourceSelect;
      const group = state.groups.find(item => (item.resource_id || item.id) === id);
      if (group && id) selectGroup(group.id, `[data-hardware-resource-select="${CSS.escape(id)}"]`);
    });
  });
  const selectGroup = (value: string, focus = "#hardware-title-group-trigger") => {
    if (state.selectedID !== value) state.sendData = "";
    state.selectedID = value;
    const group = selectedGroup(state);
    state.transport = group?.mode === "network" ? "network" : "serial";
    rerender(focus);
  };
  const titleGroupTrigger = root.querySelector<HTMLButtonElement>("#hardware-title-group-trigger")
    || document.querySelector<HTMLButtonElement>("#hardware-title-group-trigger");
  const titleGroupMenu = root.querySelector<HTMLElement>("#hardware-title-group-menu")
    || document.querySelector<HTMLElement>("#hardware-title-group-menu");
  if (titleGroupTrigger && titleGroupMenu) {
    const switcher = titleGroupTrigger.closest<HTMLElement>(".hardware-title-group-switcher");
    let menuListeners: Array<() => void> = [];
    const detachMenuListeners = () => {
      for (const off of menuListeners.splice(0)) off();
    };
    const clearMenuInlinePosition = () => {
      titleGroupMenu.classList.remove("hardware-title-group-menu-portal");
      titleGroupMenu.style.position = "";
      titleGroupMenu.style.left = "";
      titleGroupMenu.style.top = "";
      titleGroupMenu.style.width = "";
      titleGroupMenu.style.maxHeight = "";
      titleGroupMenu.style.zIndex = "";
    };
    const restoreMenuHome = () => {
      if (switcher && switcher.isConnected && titleGroupMenu.parentElement !== switcher) {
        switcher.appendChild(titleGroupMenu);
      } else if ((!switcher || !switcher.isConnected) && titleGroupMenu.parentElement === document.body) {
        titleGroupMenu.remove();
      }
    };
    const closeTitleGroupMenu = () => {
      detachMenuListeners();
      titleGroupMenu.hidden = true;
      titleGroupTrigger.setAttribute("aria-expanded", "false");
      clearMenuInlinePosition();
      restoreMenuHome();
      if (cleanupGroupMenuPortal === closeTitleGroupMenu) cleanupGroupMenuPortal = null;
    };
    const positionTitleGroupMenu = () => {
      if (!titleGroupTrigger.isConnected) {
        closeTitleGroupMenu();
        return;
      }
      const rect = layoutRect(titleGroupTrigger);
      const vw = layoutViewportWidth();
      const vh = layoutViewportHeight();
      if ((rect.width <= 0 && rect.height <= 0) || rect.bottom < 0 || rect.top > vh) {
        closeTitleGroupMenu();
        return;
      }
      const pos = computeHardwareGroupMenuPosition(rect, vw, vh, titleGroupMenu.scrollHeight || 240);
      titleGroupMenu.style.position = "fixed";
      titleGroupMenu.style.left = `${pos.left}px`;
      titleGroupMenu.style.top = `${pos.top}px`;
      titleGroupMenu.style.width = `${pos.width}px`;
      titleGroupMenu.style.maxHeight = `${pos.maxHeight}px`;
      titleGroupMenu.style.zIndex = "120";
    };
    const openTitleGroupMenu = () => {
      disposeGroupMenuPortal();
      // Mount as a direct child of document.body so xterm.js and mobile
      // terminal input overlays can never paint over or intercept menu taps.
      if (document.body && titleGroupMenu.parentElement !== document.body) {
        document.body.appendChild(titleGroupMenu);
      }
      titleGroupMenu.classList.add("hardware-title-group-menu-portal");
      for (const button of titleGroupMenu.querySelectorAll<HTMLButtonElement>("[data-hardware-title-group]")) {
        const index = state.groups.findIndex(item => item.id === button.dataset.hardwareTitleGroup);
        if (index < 0) continue;
        const updated = groupText(state, state.groups[index], index);
        button.title = button.textContent = updated;
      }
      titleGroupMenu.hidden = false;
      titleGroupTrigger.setAttribute("aria-expanded", "true");
      positionTitleGroupMenu();
      const onOutsidePointer = (event: Event) => {
        const target = event.target;
        if (target instanceof Node && (titleGroupMenu.contains(target) || titleGroupTrigger.contains(target))) return;
        closeTitleGroupMenu();
      };
      const onKeydown = (event: KeyboardEvent) => {
        if (event.key !== "Escape") return;
        event.preventDefault();
        event.stopPropagation();
        closeTitleGroupMenu();
        titleGroupTrigger.focus();
      };
      const onFocusIn = (event: FocusEvent) => {
        const target = event.target;
        if (target instanceof Node && (titleGroupMenu.contains(target) || titleGroupTrigger.contains(target))) return;
        closeTitleGroupMenu();
      };
      const onViewportResize = () => positionTitleGroupMenu();
      const onViewportScroll = (event: Event) => {
        if (event.target instanceof Node && titleGroupMenu.contains(event.target)) return;
        positionTitleGroupMenu();
      };
      document.addEventListener("pointerdown", onOutsidePointer, true);
      document.addEventListener("keydown", onKeydown, true);
      document.addEventListener("focusin", onFocusIn, true);
      window.addEventListener?.("resize", onViewportResize);
      window.addEventListener?.("scroll", onViewportScroll, true);
      menuListeners = [
        () => document.removeEventListener("pointerdown", onOutsidePointer, true),
        () => document.removeEventListener("keydown", onKeydown, true),
        () => document.removeEventListener("focusin", onFocusIn, true),
        () => window.removeEventListener?.("resize", onViewportResize),
        () => window.removeEventListener?.("scroll", onViewportScroll, true),
      ];
      cleanupGroupMenuPortal = closeTitleGroupMenu;
    };
    titleGroupTrigger.onclick = () => {
      if (titleGroupMenu.hidden) openTitleGroupMenu();
      else closeTitleGroupMenu();
    };
    titleGroupMenu.querySelectorAll<HTMLButtonElement>("[data-hardware-title-group]").forEach(button => {
      button.onclick = () => {
        const groupID = button.dataset.hardwareTitleGroup || "";
        closeTitleGroupMenu();
        selectGroup(groupID);
      };
    });
  }
  root.querySelector("#hardware-connect")?.addEventListener("click", () => {
    const button = root.querySelector<HTMLButtonElement>("#hardware-connect");
    if (button) button.disabled = true;
    const connect = async () => {
      try {
        return await api.connectHardware(detail.task.id, state.selectedID, state.transport);
      } catch (error) {
        const code = String((error as Error & {code?: string}).code || "");
        if (generation !== pollGeneration || state.transport !== "network" || code !== "ssh_host_key_unknown") throw error;
        const {host_key: hostKey} = await api.hardwareHostKey(detail.task.id, state.selectedID);
        if (generation !== pollGeneration) return null;
        const confirmed = window.confirm(`首次连接 SSH 主机：${hostKey.endpoint}\n算法：${hostKey.algorithm}\nSHA256 指纹：${hostKey.fingerprint}\n\n请与设备控制台或可信渠道提供的指纹核对。确认信任并继续连接？`);
        if (!confirmed) return null;
        await api.trustHardwareHostKey(detail.task.id, state.selectedID, hostKey.fingerprint);
        if (generation !== pollGeneration) return null;
        notify("notice", `已信任 ${hostKey.endpoint} 的 SSH 主机键`);
        return api.connectHardware(detail.task.id, state.selectedID, state.transport);
      }
    };
    void connect().then(response => {
      if (!response || generation !== pollGeneration) return;
      currentStream(state).status = response.status;
      currentStream(state).lastError = "";
      notify("notice", `${response.status.endpoint} 已连接`);
      rerender();
    }).catch(reportError).finally(() => { if (button) button.disabled = false; });
  });
  root.querySelector("#hardware-disconnect")?.addEventListener("click", () => {
    void api.disconnectHardware(detail.task.id, state.selectedID, state.transport).then(response => {
      if (generation !== pollGeneration) return;
      currentStream(state).status = response.status;
      currentStream(state).lastError = "";
      activeTerminal?.setStatus(response.status);
      updateTerminalDOM(currentStream(state));
    }).catch(reportError);
  });
  root.querySelector<HTMLButtonElement>("#hardware-auto-copy")?.addEventListener("click", event => {
    const button = event.currentTarget as HTMLButtonElement;
    const enabled = button.getAttribute("aria-pressed") !== "true";
    setHardwareAutoCopy(enabled);
    button.setAttribute("aria-pressed", enabled ? "true" : "false");
    button.classList.toggle("active", enabled);
  });
  root.querySelector("#hardware-copy-output")?.addEventListener("click", () => {
    if (!activeTerminal) return;
    const selected = activeTerminal.selectedText();
    const text = selected || activeTerminal.bufferText();
    if (!text.trim()) {
      notify("notice", "终端没有可复制的内容");
      return;
    }
    void copyText(text).then(
      () => notify("notice", selected ? "已复制选中内容" : "已复制终端内容"),
      () => notify("error", "复制失败，请手动选择后复制"),
    );
  });
  root.querySelector("#hardware-clear-output")?.addEventListener("click", () => {
    currentStream(state).items = [];
    updateTerminalDOM(currentStream(state));
    activeTerminal?.clear();
  });
  root.querySelectorAll<HTMLElement>("[data-hardware-terminal-key]").forEach(button => button.addEventListener("click", () => {
    const data = terminalKeys[button.dataset.hardwareTerminalKey || ""];
    if (data) activeTerminal?.send(data);
  }));
  const sendForm = root.querySelector<HTMLFormElement>("#hardware-send-form");
  const readSendForm = () => {
    if (!sendForm) return;
    const data = new FormData(sendForm);
    const newline = sendForm.querySelector<HTMLButtonElement>("#hardware-newline");
    state.sendEncoding = state.transport === "serial"
      ? String(data.get("encoding") || "text") as "text" | "hex"
      : "text";
    state.sendNewline = newline?.getAttribute("aria-pressed") === "true";
    state.sendData = String(data.get("data") || "");
    if (newline) newline.disabled = state.sendEncoding === "hex";
  };
  sendForm?.querySelector<HTMLButtonElement>("#hardware-newline")?.addEventListener("click", event => {
    const button = event.currentTarget as HTMLButtonElement;
    state.sendNewline = button.getAttribute("aria-pressed") !== "true";
    button.setAttribute("aria-pressed", state.sendNewline ? "true" : "false");
    button.classList.toggle("active", state.sendNewline);
  });
  if (commandInput) resizeGrowingTextarea(commandInput);
  sendForm?.addEventListener("input", () => {
    readSendForm();
    if (commandInput) resizeGrowingTextarea(commandInput);
  });
  sendForm?.addEventListener("change", readSendForm);
  sendForm?.addEventListener("submit", event => {
    event.preventDefault();
    if (generation !== pollGeneration || !commandInput || commandInput.disabled || !currentStream(state).status?.connected) return;
    readSendForm();
    let value = state.sendData;
    if (state.sendEncoding === "text" && state.sendNewline) value += "\r\n";
    void api.sendHardware(detail.task.id, state.selectedID, state.transport, value, state.sendEncoding).then(() => {
      if (generation !== pollGeneration) return;
      state.sendData = "";
      if (commandInput) {
        commandInput.value = "";
        resizeGrowingTextarea(commandInput);
      }
    }).catch(reportError);
  });
  void pollHardware(detail, state, generation);
  ensureHardwareTerminal(detail, state);
}

function hardwarePanelPosition(explicitFocus?: string): () => void {
  let focus = explicitFocus;
  let selection: {start: number; end: number; direction: "forward" | "backward" | "none"} | undefined;
  const before = document.querySelector<HTMLElement>("#hardware-config");
  const top = before?.scrollTop || 0;
  const active = document.activeElement as HTMLElement | null;
  if (!focus && active && before?.contains(active)) {
    for (const key of ["data-hardware-search", "data-hardware-resource-select", "data-hardware-resource-toggle"]) {
      if (!active.hasAttribute(key)) continue;
      focus = `[${key}="${CSS.escape(active.getAttribute(key) || "")}"]`;
      if (key === "data-hardware-search" && active instanceof HTMLInputElement) {
        selection = {
          start: active.selectionStart ?? 0,
          end: active.selectionEnd ?? 0,
          direction: active.selectionDirection ?? "none",
        };
      }
      break;
    }
  }
  return () => {
    const next = document.querySelector<HTMLElement>("#hardware-config");
    if (next) next.scrollTop = top;
    if (!focus) return;
    // Removing a focused field normally returns focus to the body. Respect
    // another control if it took focus while the replacement was mounted.
    if (!explicitFocus && document.activeElement !== document.body && document.activeElement !== active) return;
    const target = document.querySelector<HTMLElement>(focus);
    target?.focus({preventScroll: true});
    if (selection && document.activeElement === target && target instanceof HTMLInputElement) {
      target.setSelectionRange(selection.start, selection.end, selection.direction);
    }
  };
}

export function stopHardwarePanel(): void {
  pollGeneration++;
  realtime = false;
  disposeGroupMenuPortal();
  if (pollTimer) window.clearTimeout(pollTimer);
  pollTimer = 0;
  activeTerminal?.dispose();
  activeTerminal = null;
}

export function refreshHardwarePanel(detail: TaskDetail, notify: Notice, onChange?: HardwareChange): boolean {
  const state = panelStates.get(detail.task.id);
  if (!state) return false;
  const groups = cloneGroups(detail.hardware || []);
  const resources = detail.hardware_resources || [];
  if (hardwareGroupsSignature(state.groups) === hardwareGroupsSignature(groups)
    && JSON.stringify(state.resources) === JSON.stringify(resources)) return false;
  const selected = state.selectedID;
  state.groups = groups;
  state.resources = resources;
  state.selectedID = groups.some(group => group.id === selected) ? selected : (groups[0]?.id || "");
  if (selected !== state.selectedID) state.sendData = "";
  reconcileTransport(state);
  const body = document.querySelector<HTMLElement>("#task-tool-panel-body");
  if (!body) return false;
  const restore = hardwarePanelPosition();
  disposeGroupMenuPortal();
  body.innerHTML = renderHardwarePanel(detail);
  bindHardwarePanel(detail, notify, onChange);
  restore();
  return true;
}

async function pollHardware(detail: TaskDetail, state: PanelState, generation: number): Promise<void> {
  if (generation !== pollGeneration || realtime || !document.querySelector("#hardware-tool")) return;
  const epoch = pollEpoch;
  const group = selectedGroup(state);
  if (!group || !supports(group, state.transport)) {
    pollTimer = window.setTimeout(() => void pollHardware(detail, state, generation), 1000);
    return;
  }
  const stream = currentStream(state);
  try {
    const terminalKey = `${detail.task.id}:${group.id}:${state.transport}`;
    const response = await api.hardwareTerminal(detail.task.id, group.id, state.transport, stream.latest);
    if (generation !== pollGeneration || epoch !== pollEpoch || currentStream(state) !== stream) return;
    const existingTerminal = activeTerminal?.key === terminalKey;
    stream.status = response.status;
    if (response.status.connected) stream.lastError = "";
    if (response.stream.items?.length) {
      stream.items.push(...response.stream.items);
      if (stream.items.length > 2000) stream.items.splice(0, stream.items.length - 2000);
    }
    stream.latest = Math.max(stream.latest, response.stream.latest_sequence || 0);
    activeTerminal?.setStatus(response.status);
    updateTerminalDOM(stream);
    ensureHardwareTerminal(detail, state);
    if (existingTerminal) {
      for (const item of response.stream.items || []) {
        if (item.direction === "rx" && item.data) {
          activeTerminal?.writeFallback(new TextEncoder().encode(item.data));
        }
      }
    }
  } catch (error) {
    if (generation !== pollGeneration || epoch !== pollEpoch) return;
    const message = error instanceof Error ? error.message : String(error);
    const inline = document.querySelector<HTMLElement>("#hardware-inline-error");
    if (inline) inline.textContent = message;
  }
  if (generation === pollGeneration && epoch === pollEpoch) {
    pollTimer = window.setTimeout(() => void pollHardware(detail, state, generation), 600);
  }
}

function ensureHardwareTerminal(detail: TaskDetail, state: PanelState): void {
  const stream = currentStream(state);
  const container = document.querySelector<HTMLElement>("#hardware-xterm");
  const group = selectedGroup(state);
  if (!container || !group || !stream.status) {
    activeTerminal?.dispose();
    activeTerminal = null;
    if (container) container.replaceChildren();
    return;
  }
  const generation = pollGeneration;
  const key = `${detail.task.id}:${group.id}:${state.transport}`;
  if (activeTerminal?.key === key) return;
  if (!window.Terminal) {
    container.textContent = "正在加载终端组件…";
    void loadTerminalAssets().then(() => {if (generation === pollGeneration && container.isConnected) ensureHardwareTerminal(detail, state);}).catch(error => {
      container.textContent = error instanceof Error ? error.message : String(error);
    });
    return;
  }
  activeTerminal?.dispose();
  const transport = state.transport;
  const decoder = new TextDecoder();
  activeTerminal = mountHardwareTerminal({
    taskID: detail.task.id,
    hardwareID: group.id,
    transport,
    status: stream.status,
    initialData: terminalReplayData(stream),
    get afterSequence() { return stream.latest; },
    onOutput(sequence, bytes) {
      stream.latest = Math.max(stream.latest, sequence);
      stream.items.push({direction: "rx", data: decoder.decode(bytes, {stream: true})});
      if (stream.items.length > 2000) stream.items.shift();
    },
    onRealtime(ready) {
      if (generation !== pollGeneration) return;
      realtime = ready;
      pollEpoch++; // Ignore HTTP responses from before this transition.
      if (pollTimer) window.clearTimeout(pollTimer);
      pollTimer = 0;
      updateTerminalDOM(stream);
      if (!ready) void pollHardware(detail, state, generation);
    },
    container,
    onSelectionCopy(text) {
      if (!hardwareAutoCopyEnabled()) return;
      void copyText(text).then(
        () => notify("notice", `已复制选中内容（${text.length} 字符）`),
        () => notify("error", "自动复制失败，可用复制按钮或手动复制"),
      );
    },
    onFallbackSend(data) {
      return api.sendHardware(
        detail.task.id,
        group.id,
        transport,
        bytesToBase64(data),
        "base64",
      ).then(() => undefined);
    },
    onStatus(status) {
      if (generation !== pollGeneration) return;
      stream.status = status;
      if (status.connected) stream.lastError = "";
      updateTerminalDOM(stream);
    },
    onError(message) {
      if (generation !== pollGeneration) return;
      stream.lastError = message;
      const inline = document.querySelector<HTMLElement>("#hardware-inline-error");
      if (inline) inline.textContent = message;
    },
  });
}

function updateTerminalDOM(stream: StreamState): void {
  const status = document.querySelector<HTMLElement>("#hardware-status");
  if (status) {
    status.className = `hardware-status ${statusClass(stream.status)}`;
    status.textContent = terminalStatusText(stream.status);
  }
  const endpoint = document.querySelector<HTMLElement>("#hardware-endpoint");
  if (endpoint && stream.status?.endpoint) endpoint.textContent = stream.status.endpoint;
  const connect = document.querySelector<HTMLButtonElement>("#hardware-connect");
  const disconnect = document.querySelector<HTMLButtonElement>("#hardware-disconnect");
  if (connect) connect.disabled = Boolean(stream.status?.connected);
  if (disconnect) disconnect.disabled = !stream.status?.connected;
  const history = document.querySelector<HTMLElement>("[data-hardware-history]");
  if (history) history.hidden = Boolean(stream.status?.connected || !stream.items.length);
  const readOnly = Boolean(stream.status?.read_only || document.querySelector("#hardware-tool")?.getAttribute("data-hw-locked") === "true");
  document.querySelectorAll<HTMLInputElement | HTMLTextAreaElement | HTMLButtonElement>("#hardware-send-form textarea, #hardware-send-form button").forEach(element => {
    element.disabled = !stream.status?.connected || readOnly;
  });
  document.querySelectorAll<HTMLButtonElement>("[data-hardware-terminal-key]").forEach(element => {
    element.disabled = !stream.status?.connected || readOnly;
  });
  const inline = document.querySelector<HTMLElement>("#hardware-inline-error");
  if (inline) inline.textContent = stream.lastError || stream.status?.error || stream.status?.record_error || "";
}
