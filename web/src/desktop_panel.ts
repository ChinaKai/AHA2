import {mountTaskApps, taskAppLabel} from "./task_apps.js";
import {formatDateTime} from "./date_time.js";
import {layoutPixels, layoutRect} from "./ui_helpers.js";
import {api, type DesktopActionInit} from "./api.js";
import {t, tr} from "./i18n.js";
import {icon} from "./icons.js";
import {hasActiveBrowserTarget, hasActiveDesktopTarget, type SharedControlProbe} from "./shared_control_state.js";
import type {TaskDetail} from "./types.js";

type Notice = (type: "error" | "notice", message: string) => void;
export type SharedControlStateUpdate = SharedControlProbe;
type SharedControlChange = (update: SharedControlStateUpdate) => void;
type InputKind = "click" | "double_click" | "move" | "drag" | "scroll" | "text" | "key" | "focus";
interface SharedWindow {
  id: string; title: string; process: string; desktop_id?: string; monitor_id?: string;
  desktop_name?: string; other_desktop?: boolean;
}
interface Monitor { id: string; name: string; x: number; y: number; width: number; height: number; primary: boolean }
interface VirtualDesktop { id: string; name: string; current: boolean }
interface Targets { windows: SharedWindow[]; monitors: Monitor[]; desktops: VirtualDesktop[]; desktop_switch_supported: boolean; desktop_reason?: string }
interface TargetSelection { kind: "window" | "desktop" | "new-desktop"; window_id?: string; desktop_id?: string; monitor_id?: string }
interface SharedElement {
  id: string; name: string; role: string; value?: string; actions: string[];
  x: number; y: number; width: number; height: number;
}
interface Session {
  id: string; task_id: string; window: SharedWindow; controller: string;
  revision: number; expires_at: string; claimed: boolean; mode?: string; switching?: boolean;
}
interface Status { supported: boolean; foreground_supported?: boolean; stream_supported?: boolean; targets_supported?: boolean; shared_control_supported?: boolean; reason?: string; session: Session | null }
interface Observation {
  after_action_id?: string;
  id: string; session_id: string; revision: number; window: SharedWindow;
  elements: SharedElement[]; image: string; width: number; height: number; capture_error?: string; control_error?: string;
  input_actions?: string[]; surface?: string;
  cursor?: {x: number; y: number; visible: boolean};
  mime?: string; preview_width?: number; preview_height?: number;
}
type VideoMode = "auto" | "quality" | "bandwidth";
interface FrameOptions { max_width: number; max_height: number; quality: number; interval_ms: number }
interface AdaptiveState { level: number; slow: number; fast: number; probation?: number; recovery?: number }
interface StreamFrame { idle: boolean; observation: Observation; capture_ms: number; interval_ms: number; bytes: Uint8Array }
interface PanelState {
  taskID: string; remote: boolean; status: Status | null; windows: SharedWindow[];
  windowID: string; selectedID: string; observation: Observation | null; observedAt: number;
  draft: string; dirty: boolean; error: string; sessionNote: string;
  loading: boolean; busy: string; denied: boolean;
  windowsLoaded: boolean; inputDraft: string;
  actionError: string;
  videoMode: VideoMode; adaptive: AdaptiveState; transport: string; fps: number; cycleMS: number;
  zoom: number; mouseOpacity: number;
  pointerX: number; pointerY: number; pointerVisible: boolean;
  targets: Targets | null; desktopID: string; monitorID: string; targetKind: TargetSelection["kind"];
  popover: "" | "operations" | "keys";
  appMode: boolean; appShared: boolean;
  browserMode: boolean;
  modeManual: boolean;
  browserActive: boolean;
  browserKnown: boolean;
  probeDesktopActive: boolean;
  probeDesktopKnown: boolean;
}
interface Gesture {
  x: number; y: number; button: string; pointerID: number; observationID: string;
  bounds: DOMRectReadOnly;
}
type TouchGestureMode = "pending" | "pinch" | "scroll";
interface TouchGesture {
  pointers: Map<number, {x: number; y: number}>;
  startPointers: Map<number, {x: number; y: number}>;
  initialCenterX: number;
  initialCenterY: number;
  initialDistance: number;
  initialZoom: number;
  initialObservationID: string;
  startedAt: number;
  lastCenterX: number;
  lastCenterY: number;
  lastScrollCenterX: number;
  lastScrollCenterY: number;
  mode: TouchGestureMode;
  moved: boolean;
  classifyTimer: number;
}
interface WheelQueue {
  pendingX: number;
  pendingY: number;
  clientX: number;
  clientY: number;
  timer: number;
}
interface MouseControlDrag {
  pointerID: number;
  startX: number;
  startY: number;
  originLeft: number;
  originTop: number;
  moved: boolean;
}
interface PointerQueue {
  x: number;
  y: number;
  timer: number;
  dirty: boolean;
}
interface PointerDrag {
  pointerID: number;
  startX: number;
  startY: number;
  lastX: number;
  lastY: number;
  startedAt: number;
  moved: boolean;
}
// Structural copy of the lazy browser panel handle so this module never has to
// import the chunk statically.
interface BrowserPanelHandle {
  dispose: () => void;
  pause: () => void;
  resume: () => void;
  release: () => boolean;
  granted: () => boolean;
  fullscreen: () => boolean;
}
interface InputDeadline { until: number; monotonicUntil: number }
interface PendingInput extends InputDeadline {
  kind: InputKind; payload: Record<string, unknown>; target: string;
}
interface Binding {
  root: HTMLElement; state: PanelState; notify: Notice; timer: number;
  latestActionID?: string; continuousFrame?: string; releaseOnFrame?: () => void;
  slowPreview?: boolean; releaseOnInput?: () => void;
  previewRead?: AbortController; captureBudgetMS: number; feedbackTimer?: number;
  read: AbortController | null; write: AbortController | null; epoch: number;
  removeVisibility: () => void;
  changingTarget?: boolean;
  inputGeneration: number; chooserActive: boolean; inputKind: InputKind | null; inputs: PendingInput[]; gesture: Gesture | null;
  touchPointers: Map<number, {x: number; y: number}>; touchGesture: TouchGesture | null;
  touchBounds?: DOMRectReadOnly;
  wheelQueue: WheelQueue; scrollSpeedIndex: number;
  mouseOpen: boolean; mouseDrag: MouseControlDrag | null; mouseSuppressClick: boolean;
  pointerQueue: PointerQueue; pointerDrag: PointerDrag | null; pointerLocalAt: number;
  mousePadPointers: Map<number, {x: number; y: number}>; mousePadGesture: TouchGesture | null;
  targetRead?: AbortController;
  targetError?: string;
  refreshWindows: boolean;
  viewID: string; socket: WebSocket | null; socketKey: string; socketGeneration: number;
  changes: boolean; socketReady: boolean; socketTimer: number; retries: number; retryAt: number; retryKey: string;
  sequence: number; displayed: number; decoders: Map<HTMLImageElement, number>; blobURLs: Set<string>; imageURL: string;
  lastFrameAt: number; lastStatusAt: number; decodePending: number;
  pendingText: string | null;
  removeLayout: () => void;
  previewWidth: number; previewHeight: number;
  stageFullscreen: boolean;
  removePopover: () => void;
  apps?: ReturnType<typeof mountTaskApps>;
  taskCode?: string;
  browserHandle: BrowserPanelHandle | null;
  browserProbe: AbortController | null;
  onSharedControlChange?: SharedControlChange;
  listeners: Array<() => void>;
}

const frameProfiles: FrameOptions[] = [
  {max_width: 1920, max_height: 1080, quality: 80, interval_ms: 80},
  {max_width: 1440, max_height: 810, quality: 76, interval_ms: 100},
  {max_width: 960, max_height: 540, quality: 55, interval_ms: 160},
  {max_width: 640, max_height: 360, quality: 45, interval_ms: 250},
  {max_width: 320, max_height: 180, quality: 35, interval_ms: 500},
];
const maxDesktopZoom = 5;
const touchSettleMS = 80;
const touchScrollMin = 12;
const touchScrollScale = 2.5;
const wheelQueueStep = 24;
const wheelFlushMS = 40;
const wheelSpeeds = [1, 2, 4];
const defaultMouseOpacity = 70;
const minMouseOpacity = 30;
const maxMouseOpacity = 100;
const pointerFlushMS = 50;
const pendingInputLifetimeMS = 400;
const initialCaptureBudgetMS = 75;
const normalCaptureLimitMS = pendingInputLifetimeMS / 2;
const extendedCaptureLimitMS = pendingInputLifetimeMS * .75;
const captureMargin = 1.25;
// Leave about two 60 Hz ticks for timer jitter and dispatch. The actual expiry
// is still checked against the oldest event at the point of sending.
const dispatchReserveMS = 32;
const slowPreviewThresholdMS = pendingInputLifetimeMS - pointerFlushMS;
const pointerMoveScale = 1.6;

export function desktopPreviewSize(width: number, height: number, availableWidth: number, availableHeight: number, zoom = 1): {width: number; height: number} {
  if (![width, height, availableWidth, availableHeight, zoom].every(value => Number.isFinite(value) && value > 0)) return {width: 0, height: 0};
  const scale = Math.min(availableWidth / width, availableHeight / height) * Math.max(1, Math.min(maxDesktopZoom, zoom));
  return {width: width * scale, height: height * scale};
}

export function adaptDesktopVideo(state: AdaptiveState, cycleMS: number, bytes: number, decodeMS: number): AdaptiveState {
  const profile = frameProfiles[state.level] || frameProfiles[1];
  // Dense text can produce large JPEGs even over a fast link. A large
  // payload alone says nothing about the rate at which it was delivered.
  const slow = cycleMS > Math.max(260, profile.interval_ms * 2.5)
    || (bytes > 400000 && cycleMS > profile.interval_ms + 110) || decodeMS > 60;
  const fast = cycleMS < profile.interval_ms + 60 && bytes < 320000 && decodeMS < 30;
  const probation = Math.max(0, (state.probation || 0) - 1);
  const recovery = state.recovery || 8;
  const next = {level: state.level, slow: slow ? state.slow + 1 : 0, fast: fast ? state.fast + 1 : 0, probation};
  // If a promotion fails quickly, require a longer run of good frames
  // before probing that tier again. Slow links can still downgrade promptly.
  if (next.slow >= 2 && next.level < frameProfiles.length - 1) {
    return {level: next.level + 1, slow: 0, fast: 0, recovery: probation ? Math.min(64, recovery * 2) : 8};
  }
  if (next.fast >= recovery && next.level > 0) {
    return {level: next.level - 1, slow: 0, fast: 0, probation: 12, recovery};
  }
  return {...next, recovery: state.probation === 1 ? 8 : recovery};
}

export function desktopFrameOptions(mode: VideoMode, level = 1): FrameOptions {
  if (mode === "auto" && level === 0) return {...frameProfiles[0], quality: 82};
  return {...frameProfiles[mode === "quality" ? 0 : mode === "bandwidth" ? 3 : Math.max(0, Math.min(4, level))]};
}

export function parseDesktopFrame(buffer: ArrayBuffer): StreamFrame {
  if (buffer.byteLength < 5 || buffer.byteLength > 4 + 65536 + 8 * 1024 * 1024) throw new Error("视频帧大小无效");
  const length = new DataView(buffer).getUint32(0, false);
  if (length < 2 || length > 65536 || 4 + length > buffer.byteLength) throw new Error("视频帧头无效");
  const metadata = JSON.parse(new TextDecoder("utf-8", {fatal: true}).decode(new Uint8Array(buffer, 4, length)));
  const observation = metadata.observation as Observation;
  const size = buffer.byteLength - 4 - length;
  if (metadata.type !== "frame" || !observation || !["image/jpeg", "image/png"].includes(observation.mime || "")
    || typeof observation.id !== "string" || !observation.id || observation.id.length > 128
    || typeof observation.session_id !== "string" || !Number.isSafeInteger(observation.revision)
    || !Number.isFinite(observation.width) || !Number.isFinite(observation.height)
    || observation.width < 0 || observation.height < 0 || observation.width > 32768 || observation.height > 32768
    || !Array.isArray(observation.elements) || observation.image
    || !Number.isFinite(metadata.capture_ms) || metadata.capture_ms < 0
    || !Number.isFinite(metadata.interval_ms) || metadata.interval_ms < 0 || size > 8 * 1024 * 1024
    || (size > 0 && (!Number.isInteger(observation.preview_width) || !Number.isInteger(observation.preview_height)
      || observation.preview_width! < 1 || observation.preview_height! < 1
      || observation.preview_width! > 1920 || observation.preview_height! > 1080))) throw new Error("视频帧格式无效");
  return {idle: metadata.idle === true, observation, capture_ms: metadata.capture_ms, interval_ms: metadata.interval_ms,
    bytes: new Uint8Array(buffer, 4 + length, size)};
}

function randomID(): string {
  const bytes = crypto.getRandomValues(new Uint8Array(16));
  return Array.from(bytes, value => value.toString(16).padStart(2, "0")).join("");
}

const states = new Map<string, PanelState>();
let active: Binding | null = null;
const errorMessages: Record<string, string> = {
  desktop_windows_required: "当前宿主不是 Windows，无法共享本机软件窗口",
  desktop_interactive_required: "宿主需要已登录的 Windows 桌面会话",
  desktop_powershell_required: "宿主缺少 Windows PowerShell",
  desktop_native_unavailable: "宿主窗口接口当前不可用",
  desktop_native_failed: "目标软件操作失败，控制已暂停",
  desktop_focus_side_effect: "检测到输入焦点变化，已暂停此窗口的操作",
  desktop_focus_unverifiable: "无法确认输入焦点，已暂停操作",
  desktop_unsupported_action: "此控件没有支持的后台操作",
  desktop_unsupported_target: "无法访问此软件窗口",
  desktop_stale_target: "目标窗口已关闭或发生变化",
  desktop_background_control_changed: "窗口内的子控件已变化，请刷新画面后再操作",
  desktop_background_child_unverifiable: "无法核验窗口内嵌子进程的访问权限，暂不能读取画面",
  desktop_browser_accessibility_unavailable: "浏览器页面控件暂不可用，请等待页面就绪后刷新",
  desktop_browser_scope_changed: "浏览器控件已离开共享窗口，操作已停止",
  desktop_browser_page_unavailable: "浏览器尚未提供网页控件，当前不能后台操作此页面",
  desktop_window_gone: "目标窗口已关闭，请刷新窗口列表",
  desktop_window_in_use: "此窗口已由其他 Task 共享",
  desktop_session_exists: "请先停止当前窗口的共享",
  desktop_busy: "目标窗口正在处理上一项操作",
  desktop_stale_session: "控制状态已变化，请重新操作",
  desktop_stale_observation: "画面已更新，请重新选择目标控件",
  desktop_frame_superseded: "正在获取操作后的新画面",
  desktop_action_replayed: "此操作已提交，不会重复执行，请检查目标状态",
  desktop_action_limit: "本次共享的操作次数已达上限，请停止后重新共享",
  desktop_view_limit: "共享预览页面过多，请关闭部分页面后重试",
  desktop_view_in_use: "此预览连接尚未释放，正在等待重连",
  desktop_invalid_view: "预览标识无效，请重新打开面板",
  desktop_invalid_preview: "预览画质参数无效",
  desktop_not_shared: "窗口共享已结束，请重新共享",
  desktop_timeout: "目标软件响应超时，操作可能已经生效，请检查状态",
  desktop_cancelled: "操作已取消",
  desktop_password_element: "不能读取或修改密码控件",
  desktop_element_read_only: "此控件为只读",
  desktop_element_disabled: "此控件当前不可用",
  desktop_element_unavailable: "目标控件已变化，请刷新画面",
  desktop_element_limit: "窗口控件过多，当前无法完整读取",
  desktop_foreground_unsupported: "此宿主不支持前台控制",
  desktop_foreground_confirmation_required: "前台控制需要明确确认键鼠影响",
  desktop_shared_control: "共同控制会话无需交接控制权",
  desktop_foreground_in_use: "其他 Task 正在进行前台控制",
  desktop_focus_denied: "无法激活目标窗口，请在宿主确认窗口和权限后重试",
  desktop_geometry_changed: "目标窗口位置或大小已变化，请等待新画面后重试",
  desktop_surface_changed: "目标画面已变化，请等待新画面后重试",
  desktop_refresh_required: "窗口状态或尺寸已变化，请等待新画面后重试",
  desktop_foreground_denied: "目标窗口未能获得焦点，请在宿主确认后重试",
  desktop_caption_unavailable: "目标窗口没有可安全激活的可见标题栏，请在宿主选中它后重试",
  desktop_foreground_activation_unconfirmed: "已尝试激活目标，但未确认获得焦点，本次输入未继续",
  desktop_target_disabled: "目标被对话框或系统禁用，无法安全接管该窗口",
  desktop_target_state_unavailable: "无法确认目标窗口状态，当前不能安全操作",
  desktop_target_process_unavailable: "无法验证目标进程，当前不能安全操作",
  desktop_target_token_unavailable: "无法验证目标访问权限，当前不能安全操作",
  desktop_target_foreign_session: "目标不属于当前登录会话，不能共享或控制",
  desktop_target_foreign_user: "目标不属于当前用户，不能共享或控制",
  desktop_foreground_unavailable: "当前前台窗口暂不可用，请等待稳定画面后再操作",
  desktop_foreground_changed: "前台窗口已变化，输入未继续执行",
  desktop_secure_desktop: "宿主已锁定或处于安全桌面，无法控制",
  desktop_elevated_target: "目标软件权限较高，不能注入前台输入",
  desktop_input_busy: "宿主正在按键或拖动，请稍后重试",
  desktop_input_blocked: "宿主拒绝了输入，请检查目标窗口权限",
  desktop_input_partial: "部分输入可能已经生效，请检查目标状态后再操作",
  desktop_point_obscured: "目标位置被其他窗口遮挡，请恢复焦点后重试",
  desktop_creation_unverified: "未能确认新桌面已创建，未开始共享",
  desktop_creation_failed: "创建新桌面失败，未开始共享",
  desktop_identity_unavailable: "无法验证宿主桌面身份",
  desktop_desktop_changed: "宿主已切换到其他桌面，请先返回共享桌面",
  desktop_background_desktop_changed: "目标窗口所属桌面已变化，请重新选择共享目标",
  desktop_background_context_changed: "后台操作期间当前桌面发生变化，结果可能已生效，请检查后再操作",
  password_bounds_unavailable: "无法验证密码遮罩位置，已停止显示图像",
  desktop_changed: "宿主已切换到其他桌面，请先返回共享桌面",
  desktop_capture_unavailable: "目标画面暂不可用，可尝试恢复焦点",
  desktop_monitor_changed: "共享显示器的连接或布局已变化，请重新选择共享目标",
  desktop_monitor_required: "请选择要共享的显示器",
  desktop_monitor_unavailable: "所选显示器不可用，请刷新目标列表",
  desktop_foreground_outside_monitor: "当前前台窗口不在共享显示器内，本次输入未发送",
  desktop_enumeration_unavailable: "无法读取虚拟桌面列表，当前桌面仍可按宿主支持范围共享",
  desktop_state_inconsistent: "虚拟桌面状态不一致，无法安全切换，请刷新后重试",
  desktop_switch_unverified: "未能确认桌面切换结果，未开始新共享",
  desktop_switch_limit: "桌面切换超出安全步数限制，请在宿主切换后重试",
  window_minimized: "目标窗口已最小化，可恢复焦点",
  window_capture_blank: "目标窗口没有提供有效画面，可恢复焦点",
  window_capture_unavailable: "目标窗口画面暂不可用",
  window_capture_obscured: "目标窗口被遮挡，画面暂不可用",
  capture_size_limit: "共享画面尺寸超过当前限制",
  refresh_required: "窗口状态已变化，正在刷新画面",
};
const shortcuts = [
  {id: "start", label: "开始", keys: ["WIN"], icon: "menu"},
  {id: "run", label: "运行", keys: ["WIN", "R"], icon: "send"},
  {id: "enter", label: "Enter", keys: ["ENTER"]},
  {id: "escape", label: "Esc", keys: ["ESC"]},
  {id: "tab", label: "Tab", keys: ["TAB"]},
  {id: "backspace", label: "退格", keys: ["BACKSPACE"]},
  {id: "select-all", label: "全选", keys: ["CTRL", "A"]},
];

function escapeHTML(value: unknown): string {
  return String(value ?? "").replaceAll("&", "&amp;").replaceAll("<", "&lt;")
    .replaceAll(">", "&gt;").replaceAll('"', "&quot;").replaceAll("'", "&#039;");
}

function stateFor(detail: TaskDetail): PanelState {
  let state = states.get(detail.task.id);
  if (!state) {
    state = {
      taskID: detail.task.id, remote: Boolean(detail.task.read_only), status: null, windows: [],
      windowID: "new-desktop", selectedID: "", observation: null, observedAt: 0, draft: "", dirty: false,
      error: "", sessionNote: "", loading: false, busy: "", denied: false,
      windowsLoaded: false, inputDraft: "", actionError: "",
      videoMode: "auto", adaptive: {level: 1, slow: 0, fast: 0}, transport: "HTTP 预览", fps: 0, cycleMS: 0, zoom: 1,
      mouseOpacity: defaultMouseOpacity,
      pointerX: -1, pointerY: -1, pointerVisible: false,
      targets: null, desktopID: "", monitorID: "", targetKind: "new-desktop", popover: "",
      appMode: false, appShared: false, browserMode: false, modeManual: false, browserActive: false, browserKnown: false,
      probeDesktopActive: false, probeDesktopKnown: false,
    };
    states.set(state.taskID, state);
  }
  return state;
}

function current(binding: Binding): boolean {
  return active === binding && binding.root.isConnected;
}

function listen<K extends keyof (HTMLElementEventMap & DocumentEventMap)>(
  binding: Binding,
  target: EventTarget | null,
  type: K,
  handler: (event: (HTMLElementEventMap & DocumentEventMap)[K]) => void,
  options?: boolean | AddEventListenerOptions,
): void {
  if (!target || typeof target.addEventListener !== "function") return;
  const listener: EventListener = event => {
    if (current(binding) && !binding.state.remote) handler(event as (HTMLElementEventMap & DocumentEventMap)[K]);
  };
  target.addEventListener(type, listener, options);
  binding.listeners.push(() => target.removeEventListener(type, listener, options));
}

function expired(session: Session | null | undefined): boolean {
  return Boolean(session && (!Number.isFinite(Date.parse(session.expires_at)) || Date.parse(session.expires_at) <= Date.now()));
}

function selected(state: PanelState): SharedElement | undefined {
  return state.observation?.elements.find(element => element.id === state.selectedID);
}

function canAssist(state: PanelState): boolean {
  return !state.remote && !state.denied && state.status?.shared_control_supported === true && Boolean(state.status
    && (state.status.session?.mode === "foreground" ? state.status.foreground_supported : state.status.supported))
    && state.status?.session?.controller === "shared" && !expired(state.status?.session);
}

function actionable(state: PanelState, duringInput = false): boolean {
  const session = state.status?.session;
  const observation = state.observation;
  return !state.appMode && !state.browserMode && canAssist(state) && (!state.busy || duringInput) && !session?.switching && Boolean(observation
    && observation.window?.id === session?.window.id && !observation.control_error
    && observation.session_id === session?.id && observation.revision === session.revision
    && state.observedAt > 0 && Date.now() - state.observedAt < 25000);
}

// Control is foreground-only, so a live shared session is always foreground.
// The helper stays so the call sites read as "is this grant active".
function foreground(state: PanelState): boolean {
  return Boolean(state.status?.session);
}

function inputAllowed(state: PanelState, kind: InputKind): boolean {
  return foreground(state) && Boolean(state.observation?.input_actions?.includes(kind));
}

// Crossing to another virtual desktop is Owner-only and needs the explicit
// desktop-switch grant; there is no background mode to fall back on.
function windowSelectable(state: PanelState, window: SharedWindow): boolean {
  return !window.other_desktop || state.targets?.desktop_switch_supported === true;
}

function windowDesktopName(state: PanelState, window: SharedWindow): string {
  return window.desktop_name || state.targets?.desktops.find(item => item.id === window.desktop_id)?.name
    || (window.other_desktop ? "其他桌面" : "");
}

function inputTextError(value: string): string {
  if (new TextEncoder().encode(value).length > 4096) return "文字超过单次发送上限（4096 字节）";
  if (/[\u0000-\u0008\u000b\u000c\u000e-\u001f\u007f]/.test(value)) return "文字包含不支持的控制字符";
  return "";
}

export function desktopMonitorLabel(monitor: Pick<Monitor, "name" | "width" | "height" | "primary">, index = 0): string {
  const name = monitor.name.trim().replace(/^\\\\\.\\/, "");
  const display = /^DISPLAY(\d+)(?:\s*[-–—]\s*(.*))?$/i.exec(name);
  const model = display ? display[2] || "" : name;
  const generic = /^(?:generic (?:non-)?pnp monitor|default monitor|monitor|通用即插即用监视器)$/i;
  const label = display || !model || generic.test(model)
    ? [t("desktop.monitor", {number: display?.[1] || index + 1}), model && !generic.test(model) ? model : ""].filter(Boolean).join(" · ")
    : model;
  const primary = monitor.primary ? ` (${t("desktop.monitorPrimaryMarker")})` : "";
  return `${label}${primary} · ${monitor.width} × ${monitor.height}`;
}

function renderDesktopHeaderControls(state: PanelState): string {
  const desktopActive = state.probeDesktopKnown ? state.probeDesktopActive : hasActiveDesktopTarget(state.status);
  const browserActive = state.browserActive;
  return `<div class="desktop-header-controls" role="group" aria-label="${tr("共享控制操作")}">
    <div class="desktop-surface-switch" role="group" aria-label="${tr("切换共享视图")}">
      <button type="button" data-desktop-surface="display" class="${desktopActive ? "active-target" : ""}" aria-pressed="${!state.appMode && !state.browserMode}" title="${tr("桌面/窗口")}"><span class="desktop-surface-dot" aria-hidden="true"${desktopActive ? "" : " hidden"}></span><span>${tr("桌面/窗口")}</span></button>
      <button type="button" data-desktop-surface="browser" class="${browserActive ? "active-target" : ""}" aria-pressed="${state.browserMode}" title="${tr("共享浏览器")}"><span class="desktop-surface-dot" aria-hidden="true"${browserActive ? "" : " hidden"}></span><span>${tr("共享浏览器")}</span></button>
      <button type="button" data-task-apps data-desktop-surface="apps" class="${state.appShared ? "active-target" : ""}" aria-pressed="${state.appMode}" title="${taskAppLabel()}"><span class="desktop-surface-dot" aria-hidden="true"${state.appShared ? "" : " hidden"}></span><span>${taskAppLabel()}</span></button>
    </div>
    <button type="button" id="desktop-focus" title="${tr("恢复焦点")}" aria-label="${tr("恢复焦点")}" disabled>${icon("pointer")}<span>${tr("恢复焦点")}</span></button>
    <button type="button" data-desktop-popover="operations" title="${tr("操作与状态")}" aria-expanded="false" aria-controls="desktop-operations-popover">${icon("menu")}<span>${tr("操作与状态")}</span></button>
    <button type="button" id="desktop-stop" class="danger" title="${tr("停止共享")}" aria-label="${tr("停止共享")}" disabled>${icon("logout")}<span>${tr("停止共享")}</span></button>
  </div>`;
}

export function renderDesktopPanel(detail: TaskDetail, _header = ""): string {
  const state = stateFor(detail);
  if (detail.task.read_only) {
    return `<section id="desktop-tool" class="desktop-tool" data-task-id="${escapeHTML(state.taskID)}" data-read-only="true"><p class="desktop-empty" role="status">此 Task 为只读，无法共享或控制本机窗口。</p></section>`;
  }
  return `<section id="desktop-tool" class="desktop-tool" data-task-id="${escapeHTML(state.taskID)}" data-read-only="false">
    ${renderDesktopHeaderControls(state)}
    <section id="desktop-picture-controls" class="desktop-picture-bar" role="group" aria-label="画质与缩放" ${state.status?.session && !expired(state.status.session) && !state.browserMode ? "" : "hidden"}>
      <button type="button" id="desktop-change-target" aria-controls="desktop-display-target" aria-expanded="false" title="${tr("更换桌面或窗口")}" aria-label="${tr("更换桌面或窗口")}">${icon("monitor")}<span>${tr("更换桌面或窗口")}</span></button>
      <div class="desktop-controller" role="group" aria-label="画面质量">
        <button type="button" data-desktop-video="auto" title="自动调整画质">自动</button>
        <button type="button" data-desktop-video="quality" title="优先清晰度">清晰</button>
        <button type="button" data-desktop-video="bandwidth" title="降低带宽占用">省流</button>
      </div>
      <span id="desktop-video-metrics" role="status"></span>
      <div class="desktop-view-controls">
        <button type="button" id="desktop-fit" class="icon-button" title="完整适配画面" aria-label="完整适配画面">${icon("monitor")}</button>
        <input type="range" id="desktop-zoom" min="100" max="${maxDesktopZoom * 100}" step="25" value="${state.zoom * 100}" aria-label="画面放大比例，Ctrl 加滚轮以鼠标位置缩放" title="100%-${maxDesktopZoom * 100}%；Ctrl 加滚轮以鼠标位置缩放">
        <output id="desktop-zoom-value">100%</output>
      </div>
    </section>
    <div id="task-tool-panel-body" class="desktop-body">
      <p id="desktop-error" class="desktop-error desktop-alert" role="alert" hidden></p>
      <section class="task-apps" aria-label="${taskAppLabel()}" hidden></section>
      <section id="desktop-display-target" tabindex="-1" class="desktop-picker" aria-label="${tr("桌面/窗口")}">
        <div class="desktop-toolbar">
          <label class="desktop-window-label">${tr("桌面/窗口")}<select id="desktop-window" disabled><option value="">${tr("正在加载目标...")}</option></select></label>
          <button type="button" id="desktop-refresh" class="icon-button" title="${tr("刷新目标与画面")}" aria-label="${tr("刷新目标与画面")}">${icon("refresh")}</button>
        </div>
        <label>${tr("显示器")}<select id="desktop-monitor" disabled><option value="">${t("desktop.monitorPrimary")}</option></select></label>
        <p id="desktop-target-reason" class="desktop-empty" role="status"></p>
        <div class="desktop-target-actions">
          <button type="button" id="desktop-new-desktop">${icon("plus")}${tr("新建桌面")}</button>
          <button type="button" id="desktop-share" class="primary" disabled>${icon("link")}<span>${tr("共享所选目标")}</span></button>
        </div>
        <span id="desktop-mode-status"></span>
      </section>
      <section id="desktop-browser-target" class="desktop-picker desktop-browser-target" aria-label="${tr("共享浏览器")}" hidden>
        <p class="desktop-empty" role="status">${tr("正在加载浏览器 Profile…")}</p>
      </section>
      <section id="desktop-browser-control" class="desktop-browser-main" hidden></section>
      <div class="desktop-observation">
        <div class="desktop-stage-overlay" data-stage-overlay="desktop">
          <span id="desktop-fullscreen-status" class="desktop-stage-overlay-status" role="status" hidden></span>
          <button type="button" id="desktop-fullscreen" class="desktop-stage-fullscreen-btn" title="${t("desktop.pictureFullscreen")}" aria-label="${t("desktop.pictureFullscreen")}" aria-pressed="false" hidden>${icon("expand")}</button>
        </div>
        <div id="desktop-viewport" class="desktop-viewport" title="移动端：单指双击为双击，双指轻点为右键，双指平行滑动为滚轮，双指捏合为缩放"><div id="desktop-preview" class="desktop-preview" hidden>
          <img id="desktop-image" alt="共享窗口画面" aria-label="共享画面控制区，移动端双指轻点为右键，双指平行滑动为滚轮，双指捏合为缩放" draggable="false" tabindex="-1">
          <div id="desktop-pointer" class="desktop-pointer" aria-hidden="true" hidden>${icon("pointer")}</div>
          <div id="desktop-highlight" class="desktop-highlight" hidden></div>
        </div></div>
        <div id="desktop-mouse" class="desktop-mouse" hidden>
          <button type="button" id="desktop-mouse-ball" class="desktop-mouse-ball" title="虚拟鼠标" aria-label="虚拟鼠标" aria-controls="desktop-mouse-panel" aria-expanded="false">${icon("mouse")}</button>
          <div id="desktop-mouse-panel" class="desktop-mouse-panel" role="group" aria-label="虚拟鼠标" hidden>
            <div id="desktop-mouse-core" class="desktop-mouse-core">
              <button type="button" id="desktop-wheel-up" class="desktop-mouse-cardinal desktop-mouse-cardinal-up" title="向上滚动" aria-label="向上滚动">${icon("chevron-up")}</button>
              <button type="button" id="desktop-mouse-left" class="desktop-mouse-key desktop-mouse-key-left" title="左键" aria-label="鼠标左键">L</button>
              <div id="desktop-pointer-pad" class="desktop-pointer-pad" role="group" aria-label="拖动移动鼠标指针" title="拖动移动鼠标指针">
                <span class="desktop-pointer-pad-mark" aria-hidden="true">${icon("pointer")}</span>
              </div>
              <button type="button" id="desktop-mouse-right" class="desktop-mouse-key desktop-mouse-key-right" title="右键" aria-label="鼠标右键">R</button>
              <button type="button" id="desktop-wheel-down" class="desktop-mouse-cardinal desktop-mouse-cardinal-down" title="向下滚动" aria-label="向下滚动">${icon("chevron-down")}</button>
            </div>
            <label class="desktop-mouse-opacity" title="虚拟鼠标透明度">
              <span aria-hidden="true">${icon("contrast")}</span>
              <input id="desktop-mouse-opacity" type="range" min="${minMouseOpacity}" max="${maxMouseOpacity}" step="5" value="${defaultMouseOpacity}" aria-label="虚拟鼠标透明度">
              <output id="desktop-mouse-opacity-value" for="desktop-mouse-opacity">${defaultMouseOpacity}%</output>
            </label>
            <button type="button" id="desktop-wheel-speed" class="desktop-wheel-speed" title="滚动灵敏度：点击切换" aria-label="滚动灵敏度，当前 2 倍" aria-live="polite">2×</button>
          </div>
        </div>
        <div id="desktop-empty-stage" class="desktop-empty-stage">
          <span class="desktop-empty-icon" aria-hidden="true">${icon("monitor")}</span>
          <p id="desktop-capture-status" class="desktop-empty desktop-capture-notice" role="status">${tr("尚未共享桌面或窗口")}</p>
        </div>
      </div>
      <section id="desktop-operations-popover" class="desktop-popover" role="dialog" aria-label="操作与状态" hidden>
        <div class="desktop-target"><div><strong id="desktop-title">尚未共享窗口</strong><small id="desktop-process"></small></div></div>
        <p id="desktop-status" class="desktop-status" role="status">正在读取共享状态...</p>
        <p id="desktop-input-status" class="desktop-empty" role="status"></p>
      <details class="desktop-inspector">
        <summary>窗口元素</summary>
        <header><h4>窗口元素</h4><small id="desktop-element-count">0</small></header>
        <div id="desktop-elements" class="desktop-elements" role="group" aria-label="窗口元素"></div>
        <div class="desktop-selection"><strong id="desktop-selected">未选择元素</strong><small id="desktop-value"></small></div>
      </details>
      </section>
    </div>
    <section id="desktop-input" class="desktop-input-bar" role="group" aria-label="键盘和文字输入" hidden>
      <div class="desktop-input-toolbar" role="group" aria-label="快捷键">
        ${shortcuts.filter(item => ["enter", "escape"].includes(item.id)).map(item =>
          `<button type="button" data-desktop-key="${item.id}" title="${item.keys.join("+")}" hidden>${item.label}</button>`).join("")}
        <div id="desktop-keys-popover" class="desktop-key-options" role="group" aria-label="更多快捷键">
          ${shortcuts.filter(item => !["enter", "escape"].includes(item.id)).map(item =>
            `<button type="button" data-desktop-key="${item.id}" title="${item.keys.join("+")}" hidden>${item.icon ? icon(item.icon) : ""}<span>${item.label}</span></button>`).join("")}
        </div>
        <button type="button" id="desktop-more-keys" data-desktop-popover="keys" class="icon-button" title="更多快捷键" aria-label="更多快捷键" aria-expanded="false" aria-controls="desktop-keys-popover">${icon("menu")}</button>
      </div>
      <form id="desktop-text-form" class="desktop-text-form" hidden>
        <textarea id="desktop-text-input" name="text" rows="1" aria-label="输入文字" placeholder="输入文字" autocomplete="off" spellcheck="false">${escapeHTML(state.inputDraft)}</textarea>
        <button type="submit" class="icon-button" title="发送文字" aria-label="发送文字">${icon("send")}</button>
      </form>
    </section>
  </section>`;
}

function statusText(state: PanelState): string {
  const session = state.status?.session;
  if (state.denied) return "未授权访问共享控制";
  if (!state.status) return state.error ? "共享状态不可用" : "正在读取共享状态...";
  if (!state.status.supported && !state.status.foreground_supported) return errorMessages[state.status.reason || ""] || state.status.reason || "当前宿主不支持共享控制";
  if (!state.status.shared_control_supported) return "此服务不支持共同控制，请更新服务后重新共享";
  if (expired(session)) return "共享授权已过期，请重新共享窗口";
  if (session?.switching) return "正在切换共享目标...";
  if (session && session.controller !== "shared") return "旧版独占授权：请停止后重新共享，以授权共同控制";
  if (!session) return state.sessionNote || (!state.status.foreground_supported ? "此宿主不支持前台控制" : "尚未授权共享窗口");
  if (state.busy) return state.busy;
  return `共同控制 · ${session.claimed ? "Agent 已接入" : "Agent 可直接接入"} · 授权到期 ${formatDateTime(session.expires_at, "clock")}`;
}

function positionPointerMarker(binding: Binding): void {
  const {state, root} = binding;
  const marker = root.querySelector<HTMLElement>("#desktop-pointer");
  const observation = state.observation;
  if (!marker) return;
  marker.hidden = !state.pointerVisible || !observation || !(binding.imageURL || observation.image)
    || observation.width <= 0 || observation.height <= 0;
  if (marker.hidden || !observation) return;
  marker.style.left = `${state.pointerX / observation.width * 100}%`;
  marker.style.top = `${state.pointerY / observation.height * 100}%`;
}

function ensurePointer(binding: Binding): boolean {
  const {state} = binding;
  const observation = state.observation;
  if (!observation || observation.width <= 0 || observation.height <= 0) return false;
  if (!Number.isFinite(state.pointerX) || !Number.isFinite(state.pointerY) ||
    state.pointerX < 0 || state.pointerY < 0) {
    state.pointerX = observation.width / 2;
    state.pointerY = observation.height / 2;
  }
  state.pointerX = Math.max(0, Math.min(observation.width - 1, state.pointerX));
  state.pointerY = Math.max(0, Math.min(observation.height - 1, state.pointerY));
  state.pointerVisible = true;
  binding.pointerLocalAt = Date.now();
  positionPointerMarker(binding);
  return true;
}

function setVirtualPointer(binding: Binding, x: number, y: number): void {
  const {state} = binding;
  const observation = state.observation;
  if (!observation) return;
  state.pointerX = Math.max(0, Math.min(observation.width - 1, x));
  state.pointerY = Math.max(0, Math.min(observation.height - 1, y));
  state.pointerVisible = true;
  binding.pointerLocalAt = Date.now();
  positionPointerMarker(binding);
}

function pointerClientPoint(binding: Binding): {clientX: number; clientY: number} | null {
  if (!ensurePointer(binding) || !binding.state.observation) return null;
  const image = binding.root.querySelector<HTMLImageElement>("#desktop-image");
  const bounds = image?.getBoundingClientRect();
  if (!bounds || bounds.width <= 0 || bounds.height <= 0) return null;
  return {
    clientX: bounds.left + binding.state.pointerX / binding.state.observation.width * bounds.width,
    clientY: bounds.top + binding.state.pointerY / binding.state.observation.height * bounds.height,
  };
}

function schedulePointerMove(binding: Binding): void {
  if (binding.pointerQueue.timer || !binding.pointerQueue.dirty) return;
  binding.pointerQueue.timer = window.setTimeout(() => {
    binding.pointerQueue.timer = 0;
    flushPointerMove(binding);
  }, pointerFlushMS);
}

function flushPointerMove(binding: Binding): void {
  const {state, pointerQueue} = binding;
  if (!current(binding) || !pointerQueue.dirty || !state.observation || !state.pointerVisible ||
    !inputAllowed(state, "move")) return;
  if (!pointerReady(binding)) { pointerQueue.dirty = false; return; }
  pointerQueue.dirty = false;
  performInput(binding, "move", {x: pointerQueue.x, y: pointerQueue.y}, state.observation.id);
}

function queuePointerMove(binding: Binding, x: number, y: number, force = false): void {
  setVirtualPointer(binding, x, y);
  binding.pointerQueue.x = binding.state.pointerX;
  binding.pointerQueue.y = binding.state.pointerY;
  binding.pointerQueue.dirty = true;
  if (force) {
    window.clearTimeout(binding.pointerQueue.timer);
    binding.pointerQueue.timer = 0;
    flushPointerMove(binding);
  }
  else schedulePointerMove(binding);
}

function classifyMousePadGesture(binding: Binding, gesture: TouchGesture, settle = false): void {
  if (gesture.mode !== "pending") return;
  const geometry = pinchGeometry(binding.mousePadPointers);
  if (!geometry || gesture.initialDistance <= 0) return;
  const centerMoved = Math.hypot(geometry.centerX - gesture.initialCenterX, geometry.centerY - gesture.initialCenterY);
  const distanceMoved = Math.abs(geometry.distance - gesture.initialDistance);
  const movements = Array.from(binding.mousePadPointers).flatMap(([id, point]) => {
    const start = gesture.startPointers.get(id);
    return start ? [{x: point.x - start.x, y: point.y - start.y}] : [];
  });
  const bothMoving = movements.length === 2
    && movements.every(move => Math.hypot(move.x, move.y) >= 6);
  const sameDirection = bothMoving
    && movements[0].x * movements[1].x + movements[0].y * movements[1].y > 0;
  const strongPinch = bothMoving
    && distanceMoved > Math.max(12, gesture.initialDistance * .1)
    && distanceMoved >= centerMoved * .85;
  if (bothMoving && sameDirection && centerMoved >= touchScrollMin && centerMoved >= distanceMoved * .75) {
    gesture.mode = "scroll";
  } else if (strongPinch) {
    gesture.mode = "pinch";
  } else if (settle && centerMoved >= touchScrollMin && centerMoved >= distanceMoved * .8) {
    gesture.mode = "scroll";
  } else if (settle && distanceMoved > 10 && distanceMoved > centerMoved * .9) {
    gesture.mode = "pinch";
  }
  if (gesture.mode === "pending") return;
  if (gesture.classifyTimer) {
    window.clearTimeout(gesture.classifyTimer);
    gesture.classifyTimer = 0;
  }
  gesture.lastScrollCenterX = geometry.centerX;
  gesture.lastScrollCenterY = geometry.centerY;
  if (gesture.mode === "scroll") {
    const point = pointerClientPoint(binding);
    if (point) queueWheel(binding, (gesture.initialCenterX - geometry.centerX) * touchScrollScale,
      (gesture.initialCenterY - geometry.centerY) * touchScrollScale, point.clientX, point.clientY);
  } else {
    const point = pointerClientPoint(binding);
    applyZoomAt(binding, gesture.initialZoom * geometry.distance / gesture.initialDistance, point || undefined);
  }
}

function cancelMousePadGesture(binding: Binding): void {
  if (binding.mousePadGesture?.classifyTimer) window.clearTimeout(binding.mousePadGesture.classifyTimer);
  binding.mousePadGesture = null;
  binding.mousePadPointers.clear();
  binding.pointerDrag = null;
}

function constrainMouseControl(binding: Binding): void {
  if (!current(binding)) return;
  const control = binding.root.querySelector<HTMLElement>("#desktop-mouse");
  const observation = binding.root.querySelector<HTMLElement>(".desktop-observation");
  const ball = binding.root.querySelector<HTMLElement>("#desktop-mouse-ball");
  const panel = binding.root.querySelector<HTMLElement>("#desktop-mouse-panel");
  if (!control || control.hidden || !observation || !ball) return;
  const bounds = layoutRect(observation);
  if (bounds.width <= 0 || bounds.height <= 0) return;
  const ballWidth = layoutRect(ball).width || 44;
  const ballHeight = layoutRect(ball).height || 44;
  const panelWidth = panel?.offsetWidth || 238;
  const panelHeight = panel?.offsetHeight || 214;
  const currentLeft = Number.parseFloat(control.style.left);
  const currentTop = Number.parseFloat(control.style.top);
  const left = Math.max(8, Math.min(bounds.width - ballWidth - 8,
    Number.isFinite(currentLeft) ? currentLeft : bounds.width - ballWidth - 18));
  const top = Math.max(8, Math.min(bounds.height - ballHeight - 8,
    Number.isFinite(currentTop) ? currentTop : 16));
  control.style.left = `${left}px`;
  control.style.top = `${top}px`;
  control.style.right = "auto";
  control.classList.toggle("expand-left", left + ballWidth + panelWidth + 8 > bounds.width);
  control.classList.toggle("expand-up", top + ballHeight + panelHeight + 8 > bounds.height);
}

function updateDOM(binding: Binding): void {
  if (!current(binding) || binding.state.remote) return;
  const {root, state} = binding;
  const session = state.status?.session;
  root.classList.toggle("desktop-sharing", Boolean(session));
  const observation = state.observation;
  const element = selected(state);
  const text = (selector: string, value: string) => {
    const node = root.querySelector<HTMLElement>(selector);
    if (node && node.textContent !== value) node.textContent = value;
  };
  const canShare = state.status?.foreground_supported === true && state.status?.shared_control_supported === true
    && state.windowsLoaded && !binding.targetRead && (!session || session.controller === "shared") && !state.denied && !state.busy && !session?.switching;
  const chooser = root.querySelector<HTMLSelectElement>("#desktop-window")!;
  const choiceValue = (kind: string, id: string) => JSON.stringify({kind, id});
  const options = `<option value="">${tr("选择已有桌面或窗口")}</option>`
    + (state.targets?.desktops.length ? `<optgroup label="${tr("已有桌面")}">${state.targets.desktops.map(item =>
      `<option value="${escapeHTML(choiceValue("desktop", item.id))}" ${!state.targets!.desktop_switch_supported && !item.current ? "disabled" : ""}>${escapeHTML(item.name)}${item.current ? tr("（当前）") : ""}</option>`).join("")}</optgroup>` : "")
    + `<optgroup label="${tr("窗口")}">${state.windows.map(item => {
      const desktop = windowDesktopName(state, item);
      return `<option value="${escapeHTML(choiceValue("window", item.id))}" ${windowSelectable(state, item) ? "" : "disabled"}>${escapeHTML(item.process)} · ${escapeHTML(item.title || tr("无标题窗口"))}${desktop ? ` · ${escapeHTML(desktop)}${item.other_desktop ? tr("（其他桌面）") : ""}` : ""}</option>`;
    }).join("")}</optgroup>`;
  // Native select menus close even on redundant disabled/value writes.
  // Disabled selects may receive pointerdown without a later focus/blur pair.
  if (chooser.disabled) binding.chooserActive = false;
  const chooserInteracting = state.windowsLoaded && !chooser.disabled && (binding.chooserActive || document.activeElement === chooser);
  if (!chooserInteracting) {
    if (chooser.dataset.options !== options) {
      chooser.innerHTML = options;
      chooser.dataset.options = options;
    }
    const value = state.targetKind === "desktop" ? choiceValue("desktop", state.desktopID)
      : state.targetKind === "window" && state.windowID ? choiceValue("window", state.windowID) : "";
    if (chooser.value !== value) chooser.value = value;
    if (chooser.disabled !== !canShare) chooser.disabled = !canShare;
  }
  text("#desktop-mode-status", session ? tr("前台 · 共享期间会影响宿主键鼠") : "");
  root.classList.toggle("browser-mode", state.browserMode);
  root.classList.toggle("app-mode", state.appMode);
  const appRoot = root.querySelector<HTMLElement>(".task-apps");
  if (appRoot) appRoot.hidden = !state.appMode;
  const displayTarget = root.querySelector<HTMLElement>("#desktop-display-target");
  if (displayTarget) displayTarget.hidden = state.browserMode || state.appMode || Boolean(session && !expired(session) && !binding.changingTarget);
  root.querySelector("#desktop-change-target")!.setAttribute("aria-expanded", String(!displayTarget?.hidden));
  const browserTarget = root.querySelector<HTMLElement>("#desktop-browser-target");
  if (browserTarget) browserTarget.hidden = !state.browserMode;
  const browserControl = root.querySelector<HTMLElement>("#desktop-browser-control");
  if (browserControl) browserControl.hidden = !state.browserMode;
  const browserGranted = state.browserMode && browserTarget?.dataset.granted === "true";
  const desktopActive = state.probeDesktopKnown ? state.probeDesktopActive : hasActiveDesktopTarget(state.status);
  const browserActive = state.browserActive;
  root.querySelectorAll<HTMLButtonElement>("[data-desktop-surface]").forEach(button => {
    const surface = button.dataset.desktopSurface;
    const pressed = surface === "apps" ? state.appMode : surface === "browser" ? state.browserMode : !state.appMode && !state.browserMode;
    const activeTarget = surface === "apps" ? state.appShared : surface === "browser" ? browserActive : desktopActive;
    button.setAttribute("aria-pressed", String(pressed));
    button.classList.toggle("active-target", activeTarget);
    if (activeTarget) button.setAttribute("aria-description", tr("已共享"));
    else button.removeAttribute("aria-description");
    const dot = button.querySelector<HTMLElement>(".desktop-surface-dot");
    if (dot) dot.hidden = !activeTarget;
  });
  if (state.browserMode) {
    text("#desktop-title", "内置浏览器");
    text("#desktop-process", browserTarget?.dataset.profile || "");
    text("#desktop-status", browserTarget?.dataset.status || "正在读取内置浏览器状态...");
  }
  root.querySelector<HTMLButtonElement>("#desktop-share")!.disabled = !canShare || state.targetKind === "new-desktop"
    || (state.targetKind === "window" && !state.windows.some(item => item.id === state.windowID && windowSelectable(state, item)))
    || (state.targetKind === "desktop" && (!state.targets?.desktops.some(item =>
      item.id === state.desktopID && (item.current || state.targets!.desktop_switch_supported))));
  text("#desktop-share span", tr(session ? "切换到所选目标" : "共享所选目标"));
  const monitor = root.querySelector<HTMLSelectElement>("#desktop-monitor")!;
  const monitorOptions = state.targets?.monitors.map((item, index) => `<option value="${escapeHTML(item.id)}">${escapeHTML(desktopMonitorLabel(item, index))}</option>`).join("")
    || `<option value="">${t("desktop.monitorPrimary")}</option>`;
  if (!state.windowsLoaded || document.activeElement !== monitor) {
    if (monitor.dataset.options !== monitorOptions) { monitor.innerHTML = monitorOptions; monitor.dataset.options = monitorOptions; }
    if (monitor.value !== state.monitorID) monitor.value = state.monitorID;
    monitor.disabled = !canShare || !state.targets?.monitors.length;
  }
  root.querySelector<HTMLButtonElement>("#desktop-new-desktop")!.disabled = !canShare
    || Boolean(state.targets && !state.targets.desktop_switch_supported);
  text("#desktop-target-reason", binding.targetRead ? tr("正在加载目标...") :
    binding.targetError || errorMessages[state.targets?.desktop_reason || ""] || state.targets?.desktop_reason || "");
  const showEmptyTarget = !session && !state.browserMode;
  const emptyStage = root.querySelector<HTMLElement>("#desktop-empty-stage");
  if (emptyStage) {
    emptyStage.classList.toggle("is-empty-target", showEmptyTarget);
    const emptyIcon = emptyStage.querySelector<HTMLElement>(".desktop-empty-icon");
    if (emptyIcon) emptyIcon.hidden = !showEmptyTarget;
  }
  root.querySelector<HTMLButtonElement>("#desktop-refresh")!.disabled = Boolean(state.busy);
  // Revocation remains available even while a native operation is pending.
  // In browser mode the same header button closes the browser sharing switch,
  // so the tooltip follows the mode instead of always saying "停止共享".
  const stopButton = root.querySelector<HTMLButtonElement>("#desktop-stop")!;
  const stopLabel = state.browserMode ? "关闭共享浏览器" : "停止共享";
  stopButton.disabled = state.browserMode
    ? !browserGranted
    : !session || state.denied || state.busy === "正在停止共享...";
  const localizedStop = tr(stopLabel);
  if (stopButton.title !== localizedStop) stopButton.title = localizedStop;
  if (stopButton.getAttribute("aria-label") !== localizedStop) stopButton.setAttribute("aria-label", localizedStop);
  text("#desktop-stop span", localizedStop);
  if (!state.browserMode) {
    text("#desktop-title", session?.window.title || (session ? "无标题窗口" : "尚未共享窗口"));
    text("#desktop-process", session?.window.process || "");
  }
  text("#desktop-status", state.browserMode
    ? (browserTarget?.dataset.status || "正在读取内置浏览器状态...")
    : statusText(state));
  const controlsBar = root.querySelector<HTMLElement>(".desktop-header-controls");
  if (controlsBar) controlsBar.title = state.appMode ? taskAppLabel() : session ? `${session.window.title} · ${statusText(state)}` : statusText(state);
  text("#desktop-error", state.error);
  root.querySelectorAll<HTMLButtonElement>("[data-desktop-video]").forEach(button => {
    const pressed = button.dataset.desktopVideo === state.videoMode;
    button.classList.toggle("active", pressed);
    button.setAttribute("aria-pressed", String(pressed));
  });
  const pictureControls = root.querySelector<HTMLElement>("#desktop-picture-controls")!;
  pictureControls.hidden = !session || expired(session) || state.browserMode || state.appMode;
  if (pictureControls.hidden && binding.stageFullscreen) setDesktopStageFullscreen(binding, false);
  pictureControls.title = `画质与缩放：${{auto: "自动", quality: "清晰", bandwidth: "省流"}[state.videoMode]}`;
  text("#desktop-video-metrics", `${state.transport} · ${observation?.preview_width || observation?.width || 0} × ${observation?.preview_height || observation?.height || 0} · ${state.fps.toFixed(1)} FPS · 帧周期 ${Math.round(state.cycleMS)} ms`);
  root.querySelector<HTMLElement>("#desktop-error")!.hidden = state.browserMode || state.appMode || !state.error;
  const image = root.querySelector<HTMLImageElement>("#desktop-image")!;
  // The picture is the surface the Owner works on in both modes: foreground
  // sends gestures, background resolves a click to the element underneath.
  image.tabIndex = pointerReady(binding) ? 0 : -1;
  image.classList.toggle("desktop-input-surface", true);
  image.setAttribute("aria-disabled", String(!pointerReady(binding)));
  const mime = observation?.mime || "image/png";
  const hasImage = Boolean(observation && (binding.imageURL || (observation.image
    && ["image/png", "image/jpeg"].includes(mime) && /^[A-Za-z0-9+/=\r\n]+$/.test(observation.image)))
    && observation.width > 0 && observation.height > 0);
  const cursorMatchesLocal = observation?.cursor && Math.hypot(
    observation.cursor.x - state.pointerX, observation.cursor.y - state.pointerY) < 2;
  if (observation?.cursor?.visible && !binding.pointerDrag && !binding.pointerQueue.dirty && !state.busy &&
    (cursorMatchesLocal || Date.now() - binding.pointerLocalAt > 2000)) {
    state.pointerX = observation.cursor.x;
    state.pointerY = observation.cursor.y;
    state.pointerVisible = true;
  }
  const preview = root.querySelector<HTMLElement>("#desktop-preview")!;
  preview.hidden = !hasImage;
  const scrollReady = hasImage && pointerReady(binding) && inputAllowed(state, "scroll");
  const clickReady = hasImage && pointerReady(binding) && inputAllowed(state, "click");
  const moveReady = hasImage && inputAllowed(state, "move") &&
    (Boolean(binding.pointerDrag || binding.mousePadGesture) || actionable(state));
  root.querySelector<HTMLElement>("#desktop-mouse")!.hidden = !hasImage;
  root.querySelector<HTMLButtonElement>("#desktop-mouse-ball")!.setAttribute("aria-expanded", String(binding.mouseOpen));
  root.querySelector<HTMLElement>("#desktop-mouse-panel")!.hidden = !binding.mouseOpen || !hasImage;
  root.querySelectorAll<HTMLButtonElement>("#desktop-mouse-left, #desktop-mouse-right")
    .forEach(button => { button.disabled = !clickReady; });
  root.querySelectorAll<HTMLButtonElement>("#desktop-wheel-up, #desktop-wheel-down")
    .forEach(button => { button.disabled = !scrollReady; });
  const opacityInput = root.querySelector<HTMLInputElement>("#desktop-mouse-opacity")!;
  opacityInput.value = String(state.mouseOpacity);
  text("#desktop-mouse-opacity-value", `${state.mouseOpacity}%`);
  root.querySelector<HTMLElement>("#desktop-mouse-core")!.style.opacity = String(state.mouseOpacity / 100);
  const wheelSpeed = root.querySelector<HTMLButtonElement>("#desktop-wheel-speed")!;
  const speed = wheelSpeeds[binding.scrollSpeedIndex];
  text("#desktop-wheel-speed", `${speed}×`);
  wheelSpeed.setAttribute("aria-label", `滚动灵敏度，当前 ${speed} 倍`);
  root.querySelector<HTMLElement>("#desktop-pointer-pad")!.classList.toggle("disabled", !moveReady);
  constrainMouseControl(binding);
  positionPointerMarker(binding);
  if (hasImage && observation) {
    const src = binding.imageURL || `data:${mime};base64,${observation.image}`;
    if (image.getAttribute("src") !== src) image.src = src;
    image.width = observation.width;
    image.height = observation.height;
    preview.style.aspectRatio = `${observation.width} / ${observation.height}`;
  } else {
    image.removeAttribute("src");
  }
  const accessNotice = state.status && (!state.status.shared_control_supported || (session && session.controller !== "shared")) ? statusText(state) : "";
  const captureStatus = errorMessages[observation?.capture_error || ""] || observation?.capture_error || accessNotice
    || (hasImage ? "" : session ? (session.switching ? "正在切换共享目标..." : "窗口画面不可用")
      : state.sessionNote || (state.status && !state.status.supported && !state.status.foreground_supported ? statusText(state) : tr("尚未共享桌面或窗口")));
  text("#desktop-capture-status", captureStatus);
  root.querySelector<HTMLElement>("#desktop-capture-status")!.hidden = !captureStatus;
  if (emptyStage) emptyStage.hidden = !showEmptyTarget && !captureStatus;
  const highlight = root.querySelector<HTMLElement>("#desktop-highlight")!;
  // Shown in both modes: it marks the element the next click would act on.
  highlight.hidden = !hasImage || !element || element.width <= 0 || element.height <= 0;
  if (!highlight.hidden && element && observation) {
    const left = Math.max(0, Math.min(observation.width, element.x));
    const top = Math.max(0, Math.min(observation.height, element.y));
    const right = Math.max(left, Math.min(observation.width, element.x + element.width));
    const bottom = Math.max(top, Math.min(observation.height, element.y + element.height));
    highlight.style.left = `${left / observation.width * 100}%`;
    highlight.style.top = `${top / observation.height * 100}%`;
    highlight.style.width = `${(right - left) / observation.width * 100}%`;
    highlight.style.height = `${(bottom - top) / observation.height * 100}%`;
  }
  const elements = observation?.elements || [];
  text("#desktop-element-count", String(elements.length));
  const list = root.querySelector<HTMLElement>("#desktop-elements")!;
  const listHTML = elements.map(item => `<button type="button" class="desktop-element" data-desktop-element="${escapeHTML(item.id)}" aria-pressed="${item.id === state.selectedID}"><span>${escapeHTML(item.name || "未命名元素")}</span><small>${escapeHTML(item.role)}</small></button>`).join("")
    || '<p class="desktop-empty">暂无可访问元素</p>';
  if (list.dataset.content !== listHTML) {
    const focusedID = document.activeElement instanceof HTMLElement && list.contains(document.activeElement) ? document.activeElement.dataset.desktopElement : undefined;
    const scroll = list.scrollTop;
    list.innerHTML = listHTML;
    list.dataset.content = listHTML;
    list.scrollTop = scroll;
    if (focusedID) Array.from(list.querySelectorAll<HTMLButtonElement>("[data-desktop-element]"))
      .find(button => button.dataset.desktopElement === focusedID)?.focus({preventScroll: true});
  }
  text("#desktop-selected", element ? `${element.name || "未命名元素"} · ${element.role}` : "未选择元素");
  text("#desktop-value", element?.value || "");
  // The element list is read-only now: it reports what the adapter saw, and all
  // input goes through the surface below.
  root.querySelector<HTMLElement>(".desktop-inspector")!.hidden = !session;
  root.querySelector<HTMLElement>("#desktop-input")!.hidden = !foreground(state) || !session;
  const focus = root.querySelector<HTMLButtonElement>("#desktop-focus")!;
  focus.hidden = false;
  focus.disabled = !inputAllowed(state, "focus") || !actionable(state);
  focus.title = !session ? "恢复焦点（尚未共享）" : !inputAllowed(state, "focus") ? "当前目标不支持恢复焦点"
    : !canAssist(state) ? "当前未授权共同控制，不能恢复焦点" : state.busy ? "恢复焦点（操作进行中）"
      : !actionable(state) ? "恢复焦点（等待有效画面）" : "恢复并聚焦共享目标";
  root.querySelectorAll<HTMLButtonElement>("[data-desktop-key]").forEach(button => {
    button.hidden = !inputAllowed(state, "key");
    button.disabled = !actionable(state);
  });
  root.querySelector<HTMLButtonElement>("#desktop-more-keys")!.hidden = !inputAllowed(state, "key");
  const textForm = root.querySelector<HTMLFormElement>("#desktop-text-form")!;
  textForm.hidden = !inputAllowed(state, "text");
  const textError = inputTextError(state.inputDraft);
  root.querySelector<HTMLButtonElement>("#desktop-text-form button")!.disabled = !actionable(state) || !state.inputDraft || Boolean(textError);
  const textInput = root.querySelector<HTMLTextAreaElement>("#desktop-text-input")!;
  textInput.readOnly = !canAssist(state);
  textInput.setAttribute("aria-invalid", String(Boolean(textError)));
  textInput.title = textError || "输入文字";
  root.querySelector<HTMLButtonElement>("#desktop-text-form button")!.title = textError || "发送文字";
  if (textInput.value !== state.inputDraft) textInput.value = state.inputDraft;
  text("#desktop-input-status", textError || (!state.observation?.input_actions?.length ? "当前画面没有可用的前台操作" : ""));
  layoutPreview(binding);
  syncPopovers(binding);
}

function layoutPreview(binding: Binding): void {
  if (!current(binding)) return;
  const {root, state} = binding;
  const viewport = root.querySelector<HTMLElement>("#desktop-viewport");
  const preview = root.querySelector<HTMLElement>("#desktop-preview");
  const observation = state.observation;
  if (viewport && preview && observation && viewport.clientWidth > 0 && viewport.clientHeight > 0) {
    const size = desktopPreviewSize(observation.width, observation.height, viewport.clientWidth, viewport.clientHeight, state.zoom);
    if (size.width && size.height) {
      const width = `${size.width}px`, height = `${size.height}px`;
      if (Math.abs(binding.previewWidth - size.width) > .1 || Math.abs(binding.previewHeight - size.height) > .1) {
        if (binding.gesture || binding.touchGesture?.mode === "pending") {
          cancelGesture(binding);
          if (binding.touchPointers.size) invalidateTouchMapping(binding);
          binding.epoch++;
          schedule(binding);
        }
        preview.style.width = width;
        preview.style.height = height;
        binding.previewWidth = size.width;
        binding.previewHeight = size.height;
      }
    }
  }
  const zoom = root.querySelector<HTMLInputElement>("#desktop-zoom");
  if (zoom && zoom.value !== String(state.zoom * 100)) zoom.value = String(state.zoom * 100);
  const output = root.querySelector<HTMLOutputElement>("#desktop-zoom-value");
  if (output) output.textContent = `${Math.round(state.zoom * 100)}%`;
  root.querySelector("#desktop-fit")?.setAttribute("aria-pressed", String(state.zoom === 1));
  syncDesktopStageFullscreenUI(binding);
}

function desktopFullscreenStatusText(state: PanelState): string {
  const title = state.status?.session?.window.title || "";
  const status = statusText(state);
  return title ? `${title} · ${status}` : status;
}

function syncDesktopStageFullscreenHost(binding: Binding): void {
  const activeStage = binding.stageFullscreen || Boolean(binding.browserHandle?.fullscreen?.());
  binding.root.classList.toggle("stage-fullscreen-host", activeStage);
  binding.root.closest?.(".task-tool-panel")?.classList.toggle("stage-fullscreen-host", activeStage);
  if (typeof document !== "undefined" && document.body?.classList) {
    document.body.classList.toggle("shared-stage-fullscreen", activeStage);
  }
}

function syncDesktopStageFullscreenUI(binding: Binding): void {
  const {root, state} = binding;
  const session = state.status?.session;
  const canFullscreen = Boolean(session && !expired(session) && !state.browserMode && !state.appMode && !state.remote);
  if (!canFullscreen && binding.stageFullscreen) {
    binding.stageFullscreen = false;
  }
  const observation = root.querySelector<HTMLElement>(".desktop-observation");
  observation?.classList.toggle("is-stage-fullscreen", binding.stageFullscreen);
  syncDesktopStageFullscreenHost(binding);
  const fullscreen = root.querySelector<HTMLButtonElement>("#desktop-fullscreen");
  if (fullscreen) {
    fullscreen.hidden = !canFullscreen;
    fullscreen.disabled = !canFullscreen;
    const title = t(binding.stageFullscreen ? "desktop.pictureExitFullscreen" : "desktop.pictureFullscreen");
    fullscreen.setAttribute("title", title);
    fullscreen.setAttribute("aria-label", title);
    fullscreen.setAttribute("aria-pressed", String(binding.stageFullscreen));
    const nextIcon = icon(binding.stageFullscreen ? "compress" : "expand");
    if (fullscreen.innerHTML !== nextIcon) fullscreen.innerHTML = nextIcon;
  }
  const statusNode = root.querySelector<HTMLElement>("#desktop-fullscreen-status");
  if (statusNode) {
    statusNode.hidden = !binding.stageFullscreen;
    if (binding.stageFullscreen) statusNode.textContent = desktopFullscreenStatusText(state);
  }
}

function setDesktopStageFullscreen(binding: Binding, next: boolean): void {
  const session = binding.state.status?.session;
  const allowed = next && Boolean(session && !expired(session) && !binding.state.browserMode && !binding.state.appMode && !binding.state.remote);
  if (binding.stageFullscreen === allowed) {
    syncDesktopStageFullscreenUI(binding);
    return;
  }
  cancelPendingInput(binding);
  binding.stageFullscreen = allowed;
  if (allowed) setPopover(binding, "");
  syncDesktopStageFullscreenUI(binding);
  layoutPreview(binding);
  constrainMouseControl(binding);
  if (typeof requestAnimationFrame === "function") {
    requestAnimationFrame(() => {
      if (!current(binding)) return;
      layoutPreview(binding);
      constrainMouseControl(binding);
    });
  }
}

function frameOptions(binding: Binding): FrameOptions {
  // The fitted CSS width is not the source resolution. Let the native
  // capture fit both axes without upscaling, including when zoom or DPR changes.
  return desktopFrameOptions(binding.state.videoMode, binding.state.adaptive.level);
}

function clearImage(binding: Binding): void {
  for (const url of binding.blobURLs) URL.revokeObjectURL(url);
  binding.blobURLs.clear();
  binding.imageURL = "";
}

function closeStream(binding: Binding, keepHTTP = false): void {
  binding.socketGeneration++;
  window.clearTimeout(binding.socketTimer);
  for (const [decoder, timer] of binding.decoders) {
    window.clearTimeout(timer);
    decoder.src = "";
  }
  binding.decoders.clear();
  // A failed upgrade owns neither the live HTTP receipt nor its input.
  if (!keepHTTP) cancelPendingInput(binding);
  binding.decodePending = 0;
  const socket = binding.socket;
  binding.socket = null;
  binding.socketReady = false;
  binding.changes = false;
  binding.socketKey = "";
  if (socket) {
    socket.onopen = socket.onmessage = socket.onclose = socket.onerror = null;
    socket.close();
    if (!keepHTTP) {
      binding.state.observation = null;
      binding.state.observedAt = 0;
    }
  }
  if (!keepHTTP) {
    binding.captureBudgetMS = initialCaptureBudgetMS;
    binding.slowPreview = false;
  }
  binding.lastFrameAt = 0;
  binding.state.fps = 0;
  binding.state.transport = "预览已暂停";
  clearImage(binding);
}

function notifyDesktopSharedControl(binding: Binding): void {
  binding.state.probeDesktopKnown = false;
  binding.onSharedControlChange?.({desktop: binding.state.status});
}

function setStatus(binding: Binding, status: Status): void {
  const old = binding.state.status?.session;
  if (old?.id !== status.session?.id || old?.revision !== status.session?.revision ||
      binding.state.status?.targets_supported !== status.targets_supported || status.session?.switching ||
      !(status.supported || status.foreground_supported)) clearTargets(binding);
  if (old?.id !== status.session?.id) {
    binding.state.popover = "";
    binding.changingTarget = false;
    binding.root.querySelector<HTMLDetailsElement>(".desktop-inspector")!.open = false;
    binding.state.zoom = 1;
  }
  if (old?.id !== status.session?.id || old?.revision !== status.session?.revision ||
    old?.controller !== status.session?.controller || old?.window.id !== status.session?.window.id ||
    status.session?.switching || expired(status.session)) cancelPendingInput(binding);
  if (old?.id !== status.session?.id || old?.revision !== status.session?.revision
    || old?.controller !== status.session?.controller || !status.stream_supported || expired(status.session)) {
    if (binding.socket) closeStream(binding);
    if (old?.id !== status.session?.id || old?.revision !== status.session?.revision) clearImage(binding);
  }
  applyStatus(binding.state, status);
  notifyDesktopSharedControl(binding);
}

function streamFailure(binding: Binding, message: string, terminal = false): void {
  if (!current(binding)) return;
  // A pending action temporarily disables controls but does not revoke
  // the HTTP receipt. Keep the image focused without granting another write.
  const keepHTTP = !terminal && !binding.socketReady && binding.socket?.readyState !== WebSocket.OPEN && !binding.imageURL &&
    Boolean(binding.state.observation?.image) && actionable(binding.state, Boolean(binding.write && binding.inputKind));
  closeStream(binding, keepHTTP);
  binding.lastStatusAt = 0;
  binding.retries++;
  binding.retryAt = Date.now() + [1000, 3000, 8000][Math.min(binding.retries - 1, 2)];
  binding.state.transport = terminal ? "视频流未授权" : "HTTP 预览（视频流中断）";
  if (terminal) {
    binding.retries = 3;
    pauseObservation(binding);
    clearTargets(binding);
    binding.state.denied = true;
    binding.state.error = message;
  } else if (message && !keepHTTP) {
    // The transport label already reports fallback. A transient banner
    // would resize a live HTTP image and invalidate the pinned coordinates.
    binding.state.error = binding.state.actionError || message;
  }
  updateDOM(binding);
  if (!terminal && !binding.read && !binding.write) void poll(binding);
}

function recordFrame(binding: Binding, bytes: number, decodeMS: number, cycleMS: number, idle = false): void {
  const state = binding.state;
  state.cycleMS = cycleMS;
  state.fps = cycleMS > 0 ? 1000 / cycleMS : 0;
  if (!idle && state.videoMode === "auto") state.adaptive = adaptDesktopVideo(state.adaptive, cycleMS, bytes, decodeMS);
}

// Element ids are single-use receipts minted per capture, so every refresh
// replaces them. Carrying the Owner's selection across a refresh therefore means
// re-resolving it to the new receipt for the same element, by the identity that
// does survive: name, role and geometry. Without this the panel drops whatever
// was selected on every frame and a form the Owner just opened closes itself.
function reselectAfterRefresh(state: PanelState, previous: SharedElement | undefined): void {
  if (!previous) return;
  const match = (state.observation?.elements || []).find(element =>
    element.name === previous.name && element.role === previous.role
    && element.x === previous.x && element.y === previous.y
    && element.width === previous.width && element.height === previous.height);
  if (match) {
    state.selectedID = match.id;
    return;
  }
  state.selectedID = "";
  state.draft = "";
  state.dirty = false;
}

function acceptObservation(binding: Binding, observation: Observation): void {
  const state = binding.state;
  const previous = selected(state);
  if (state.observation && (inputTarget(state.observation) !== inputTarget(observation)
    || observation.control_error || observation.capture_error)) cancelPendingInput(binding);
  state.observation = observation;
  state.observedAt = Date.now();
  state.error = state.actionError || (observation.control_error
    ? errorMessages[observation.control_error] || observation.control_error : "");
  if (!previous) return;
  const stillCurrent = selected(state);
  if (stillCurrent && stillCurrent.id === previous.id) {
    if (!state.dirty) state.draft = stillCurrent.value || "";
    return;
  }
  reselectAfterRefresh(state, previous);
  const reselected = selected(state);
  if (reselected && !state.dirty) state.draft = reselected.value || "";
}

async function receiveFrame(binding: Binding, socket: WebSocket, data: ArrayBuffer | Blob): Promise<void> {
  const generation = binding.socketGeneration;
  const valid = () => current(binding) && binding.socket === socket && generation === binding.socketGeneration && !document.hidden;
  binding.decodePending++;
  if (binding.decodePending > 2) {
    streamFailure(binding, "视频流超过帧缓冲限制");
    return;
  }
  let ownedURL = "";
  // Order by socket delivery, even when Blob conversion/decode finish out of order.
  const sequence = ++binding.sequence;
  const epoch = binding.epoch;
  let decoder: HTMLImageElement | null = null;
  try {
    if (data instanceof Blob && data.size > 4 + 65536 + 8 * 1024 * 1024) throw new Error("视频帧大小无效");
    const buffer = data instanceof Blob ? await data.arrayBuffer() : data;
    if (!valid()) return;
    const frame = parseDesktopFrame(buffer);
    const session = binding.state.status?.session;
    if (!binding.socketReady || !session || frame.observation.session_id !== session.id
      || frame.observation.revision !== session.revision || frame.observation.window?.id !== session.window.id || expired(session)) {
      streamFailure(binding, "视频会话已变化，正在刷新");
      return;
    }
    const shown = binding.state.observation;
    if (sequence > binding.displayed && shown && (inputTarget(shown) !== inputTarget(frame.observation)
      || frame.observation.control_error || frame.observation.capture_error)) {
      // A replacement surface invalidates even a gesture which pinned the old image.
      cancelPendingInput(binding);
      binding.displayed = sequence - 1;
      binding.state.observedAt = 0;
    }
    const ack = (displayed = false) => {
      if (valid() && socket.readyState === WebSocket.OPEN) socket.send(JSON.stringify({
        type: "ack", frame_id: frame.observation.id, ...frameOptions(binding),
        ...(displayed && binding.changes && binding.state.videoMode === "auto" ? {changes: true} : {}),
      }));
    };
    // A pointer-down pins the receipt until release. HTTP input runs on
    // its own lane and must never freeze the video while awaiting its reply.
    const dropped = () => sequence <= binding.displayed || epoch !== binding.epoch || binding.gesture
      || binding.touchGesture?.mode === "pending" || expired(binding.state.status?.session);
    if (dropped()) { ack(); return; }
    const start = performance.now();
    if (frame.bytes.length) {
      ownedURL = URL.createObjectURL(new Blob([frame.bytes as BlobPart], {type: frame.observation.mime}));
      binding.blobURLs.add(ownedURL);
      decoder = new Image();
      decoder.src = ownedURL;
      try {
        await Promise.race([
          decoder.decode(),
          new Promise<never>((_, reject) => {
            binding.decoders.set(decoder!, window.setTimeout(() => reject(new Error("视频帧解码超时")), 5000));
          }),
        ]);
      } catch (error) {
        if (valid() && sequence <= binding.displayed) { ack(); return; }
        throw error;
      }
      if (!valid()) return;
      if (decoder.naturalWidth !== frame.observation.preview_width || decoder.naturalHeight !== frame.observation.preview_height) {
        throw new Error("视频帧分辨率不匹配");
      }
    }
    if (!valid()) return;
    if (dropped()) { ack(); return; }
    binding.displayed = sequence;
    const now = performance.now();
    const cycle = binding.lastFrameAt ? now - binding.lastFrameAt : frame.interval_ms;
    binding.lastFrameAt = now;
    const oldURL = binding.imageURL;
    binding.imageURL = ownedURL;
    ownedURL = "";
    acceptObservation(binding, frame.observation);
    recordFrame(binding, frame.bytes.length, performance.now() - start, cycle, frame.idle);
    binding.state.transport = "视频流";
    updateDOM(binding);
    if (oldURL) { URL.revokeObjectURL(oldURL); binding.blobURLs.delete(oldURL); }
    ack(true);
    binding.releaseOnFrame?.();
  } catch (error) {
    if (valid()) streamFailure(binding, error instanceof Error ? error.message : "视频帧不可用");
  } finally {
    if (ownedURL && binding.blobURLs.delete(ownedURL)) URL.revokeObjectURL(ownedURL);
    if (generation === binding.socketGeneration) {
      binding.decodePending--;
      if (decoder) {
        window.clearTimeout(binding.decoders.get(decoder));
        binding.decoders.delete(decoder);
      }
    }
  }
}

function ensureStream(binding: Binding): boolean {
  const state = binding.state;
  const session = state.status?.session;
  if (state.appMode || state.browserMode || !foreground(state) || !state.status?.stream_supported || !session || session.switching || state.denied || expired(session) || document.hidden
    || typeof WebSocket === "undefined") {
    if (binding.socket) closeStream(binding);
    return false;
  }
  const key = `${session.id}:${session.revision}`;
  if (binding.retryKey !== key) {
    binding.retries = 0;
    binding.retryAt = 0;
    binding.retryKey = key;
  }
  if (binding.socket && binding.socketKey === key) return true;
  if (binding.retries >= 3 || Date.now() < binding.retryAt) return false;
  if (binding.socket) closeStream(binding);
  try {
    const url = new URL(`/api/v1/tasks/${encodeURIComponent(state.taskID)}/desktop/stream`, location.href);
    url.protocol = url.protocol === "https:" ? "wss:" : "ws:";
    url.searchParams.set("session_id", session.id);
    const socket = new WebSocket(url);
    socket.binaryType = "arraybuffer";
    binding.socket = socket;
    binding.socketKey = key;
    binding.socketReady = false;
    state.transport = "视频流连接中";
    const valid = () => current(binding) && binding.socket === socket;
    const watchdog = () => {
      window.clearTimeout(binding.socketTimer);
      binding.socketTimer = window.setTimeout(() => {
        if (valid()) streamFailure(binding, "视频流超时，已切换 HTTP 预览");
      }, binding.socketReady ? 15000 : 5000);
    };
    watchdog();
    socket.onopen = () => {
      if (!valid()) return;
      socket.send(JSON.stringify({type: "start", csrf_token: api.csrfToken(), view_id: binding.viewID, ...frameOptions(binding)}));
    };
    socket.onmessage = event => {
      if (!valid()) return;
      watchdog();
      if (typeof event.data !== "string") {
        if (!(event.data instanceof ArrayBuffer) && !(event.data instanceof Blob)) { streamFailure(binding, "视频帧格式无效"); return; }
        void receiveFrame(binding, socket, event.data);
        return;
      }
      try {
        if (event.data.length > 65536) throw new Error("视频消息过大");
        const message = JSON.parse(event.data);
        if (message.type === "ready" || message.type === "status") {
          if (message.type === "ready" && message.protocol !== 1) throw new Error("视频协议版本不支持");
          if (!message.status || typeof message.status.supported !== "boolean") throw new Error("视频状态无效");
          const next = message.status as Status;
          if (next.session?.id !== session.id || next.session?.revision !== session.revision || expired(next.session)) {
            setStatus(binding, next);
            if (binding.socket === socket) closeStream(binding);
            updateDOM(binding);
            schedule(binding);
            return;
          }
          setStatus(binding, next);
          if (!valid()) return;
          if (message.type === "ready") binding.changes = message.changes === true;
          binding.socketReady = true;
          state.transport = "视频流";
          updateDOM(binding);
        } else if (message.type === "error") {
          const code = String(message.error || "desktop_stream_error");
          streamFailure(binding, errorMessages[code] || code,
            /csrf|unauthorized|forbidden|auth_required|session_expired/.test(code));
        } else throw new Error("视频消息类型无效");
      } catch (error) { if (valid()) streamFailure(binding, error instanceof Error ? error.message : "视频消息无效"); }
    };
    socket.onerror = () => { if (valid()) streamFailure(binding, "视频流不可用，已切换 HTTP 预览"); };
    socket.onclose = () => { if (valid()) streamFailure(binding, "视频流已断开，已切换 HTTP 预览"); };
    return true;
  } catch {
    streamFailure(binding, "视频流连接失败，已切换 HTTP 预览");
    return false;
  }
}

function applyStatus(state: PanelState, status: Status): void {
  const previous = state.status?.session;
  const sameSharedSession = previous?.id === status.session?.id && previous?.controller === "shared"
    && status.session?.controller === "shared" && previous?.mode === status.session?.mode && !expired(status.session);
  if (previous && !status.session) state.sessionNote = expired(previous) ? "共享授权已过期，请重新共享窗口" : "共享已结束，请重新选择窗口";
  if (previous?.id !== status.session?.id || previous?.revision !== status.session?.revision || expired(status.session)) {
    state.observation = null;
    state.observedAt = 0;
    state.selectedID = "";
    state.draft = "";
    state.dirty = false;
    if (!sameSharedSession) {
      state.inputDraft = "";
      state.actionError = "";
    }
  }
  state.status = status;
  if (status.session && !state.windowID) state.windowID = status.session.window.id;
}

function fail(binding: Binding, error: unknown, announce = false): void {
  if (!current(binding)) return;
  const {state} = binding;
  cancelPendingInput(binding);
  if (announce) binding.epoch++;
  const typed = error as Error & {status?: number; code?: string; body?: {occupied_by?: {task_code?: string; task_title?: string}}};
  state.error = error instanceof Error ? error.message : String(error);
  if (typed.code && errorMessages[typed.code]) state.error = errorMessages[typed.code];
  if (typed.code === "desktop_foreground_in_use" || typed.code === "desktop_window_in_use") {
    const holder = typed.body?.occupied_by;
    const code = holder?.task_code?.trim();
    const title = holder?.task_title?.trim();
    const name = code && title ? `${code}（${title}）` : code || title;
    if (name) state.error = typed.code === "desktop_window_in_use" ? `此窗口正由 ${name} 共享` : `桌面共享正被 ${name} 占用`;
  }
  state.observation = null;
  binding.lastStatusAt = 0;
  const controlConflict = ["desktop_owner_control", "desktop_agent_control", "desktop_claim_required"].includes(typed.code || "");
  if (controlConflict) state.error = "控制权已变化，正在重新读取";
  if (typed.status === 401 || (typed.status === 403 && !controlConflict)) state.denied = true;
  if (state.denied || typed.status === 404) clearTargets(binding);
  if (state.denied && binding.socket) closeStream(binding);
  clearImage(binding);
  if (announce) {
    state.actionError = state.error;
    binding.notify("error", state.error);
  }
}

function schedule(binding: Binding): void {
  window.clearTimeout(binding.timer);
  binding.timer = 0;
  if (!current(binding) || binding.state.remote || binding.state.denied || document.hidden) return;
  if (binding.state.appMode || binding.state.browserMode) {
    // Pause desktop frame/stream polling while another view is shown.
    // Only keep a low-frequency status check when a desktop session is live.
    if (!foreground(binding.state)) return;
    binding.timer = window.setTimeout(() => {
      if (!current(binding)) { if (active === binding) stopDesktopPanel(); return; }
      void poll(binding);
    }, 10000);
    return;
  }
  binding.timer = window.setTimeout(() => {
    if (!current(binding)) { if (active === binding) stopDesktopPanel(); return; }
    void poll(binding);
  }, foreground(binding.state) && !binding.socket ? Math.max(120, frameOptions(binding).interval_ms) : 2500);
}

async function request<T>(binding: Binding, suffix: string, signal: AbortSignal, payload?: object,
  checkDesktopInput?: () => void): Promise<T> {
  const path = `/api/v1/tasks/${encodeURIComponent(binding.state.taskID)}/desktop${suffix}`;
  const options: DesktopActionInit = {signal, ...(payload ? {method: "POST", body: JSON.stringify(payload)} : {})};
  if (checkDesktopInput) {
    checkDesktopInput();
    options.checkDesktopInput = checkDesktopInput;
  }
  return api.request<T>(path, options);
}

function clearTargets(binding: Binding): void {
  binding.targetRead?.abort();
  binding.targetRead = undefined;
  binding.refreshWindows = false;
  binding.targetError = "";
  binding.chooserActive = false;
  resetTargetList(binding.state);
}

function resetTargetList(state: PanelState): void {
  state.windowsLoaded = false;
  state.windows = [];
  state.targets = null;
  state.targetKind = "new-desktop";
  state.windowID = state.desktopID = state.monitorID = "";
}

// Enumeration has its own lifetime. A slow picker must never own the preview
// read slot, and input/preview traffic must not restart an enumeration.
async function loadTargets(binding: Binding, refresh = false): Promise<void> {
  const {state} = binding;
  const session = state.status?.session;
  if (!current(binding) || document.hidden || state.remote || state.denied || state.appMode || state.browserMode ||
      !(state.status?.supported || state.status?.foreground_supported) || session?.switching ||
      (session && !expired(session) && !binding.changingTarget)) return;
  if (binding.targetRead) {
    // One trailing read covers every explicit refresh during the same request.
    if (refresh) binding.refreshWindows = true;
    return;
  }
  if (!refresh && (state.windowsLoaded || binding.targetError)) return;
  const controller = new AbortController();
  binding.targetRead = controller;
  binding.targetError = "";
  const valid = () => current(binding) && binding.targetRead === controller && !controller.signal.aborted;
  updateDOM(binding);
  try {
    const result = state.status.targets_supported
      ? await request<{targets: Targets}>(binding, "/targets", controller.signal)
      : await request<{windows: SharedWindow[]}>(binding, "/windows", controller.signal);
    if (!valid() || binding.refreshWindows) return;
    state.targets = "targets" in result ? result.targets : null;
    state.windows = ("targets" in result ? result.targets.windows : result.windows) || [];
    const monitors = state.targets?.monitors || [];
    if (!monitors.some(item => item.id === state.monitorID)) {
      state.monitorID = monitors.find(item => item.primary)?.id || monitors[0]?.id || "";
    }
    if ((state.targetKind === "window" && !state.windows.some(item => item.id === state.windowID)) ||
        (state.targetKind === "desktop" && !state.targets?.desktops.some(item => item.id === state.desktopID))) {
      state.targetKind = "new-desktop";
      state.windowID = state.desktopID = "";
    }
    state.windowsLoaded = true;
  } catch (error) {
    if (!valid()) return;
    const {code, status} = error as {code?: string; status?: number};
    if (status === 401 || status === 403) {
      pauseObservation(binding);
      fail(binding, error);
      updateDOM(binding);
      return;
    }
    resetTargetList(state);
    // Busy is retried by the next regular poll. Other errors stay visible
    // until the owner retries, without revoking an unrelated live preview.
    if (code !== "desktop_busy" && code !== "desktop_frame_superseded") {
      binding.targetError = errorMessages[code || ""] || (error instanceof Error ? error.message : String(error));
    }
  } finally {
    if (valid()) {
      binding.targetRead = undefined;
      if (binding.refreshWindows) {
        binding.refreshWindows = false;
        void loadTargets(binding, true);
      } else {
        updateDOM(binding);
        if (state.windowsLoaded && document.activeElement === binding.root.querySelector("#desktop-display-target")) {
          binding.root.querySelector<HTMLSelectElement>("#desktop-window")!.focus({preventScroll: true});
        }
      }
    }
  }
}

async function poll(binding: Binding, windows = false, feedback = false, afterAction = ""): Promise<void> {
  if (!current(binding) || binding.state.remote || (binding.state.denied && !windows) || binding.read ||
      (binding.write && !afterAction)) return;
  if (document.hidden) { schedule(binding); return; }
  const controller = new AbortController();
  binding.read = controller;
  const epoch = binding.epoch;
  const valid = () => current(binding) && !controller.signal.aborted && binding.epoch === epoch;
  const {state} = binding;
  let previewStarted: number | undefined;
  state.loading = true;
  updateDOM(binding);
  try {
    if (!feedback && (!state.status || Date.now() - binding.lastStatusAt >= 2500 || windows || !foreground(state))) {
      const response = await request<{status: Status}>(binding, "", controller.signal);
      if (!valid()) return;
      binding.lastStatusAt = Date.now();
      setStatus(binding, response.status);
      maybeAutoSelectSharedSurface(binding);
    } else if (state.status?.session) {
      notifyDesktopSharedControl(binding);
    }
    state.denied = false;
    state.error = state.actionError;
    if (state.appMode || state.browserMode) {
      if (binding.socket) closeStream(binding);
      return;
    }
    if (!feedback) void loadTargets(binding);
    const session = state.status?.session;
    const streaming = feedback ? Boolean(binding.socket) : ensureStream(binding);
    // A previous 409 can wake the idle poll during wheel coalescing.
    // Keep status and WS retries, but let the queued write own the next GET.
    const awaitingBatch = !feedback && !windows && binding.inputs.length > 0 && !!binding.releaseOnInput;
    if (!streaming && !awaitingBatch && (state.status?.supported || state.status?.foreground_supported) && session &&
        !session.switching && !expired(session) && !binding.gesture && binding.touchGesture?.mode !== "pending") {
      const options = frameOptions(binding);
      const query = new URLSearchParams({session_id: session.id, view_id: binding.viewID,
        max_width: String(options.max_width), max_height: String(options.max_height), quality: String(options.quality)});
      previewStarted = performance.now();
      binding.previewRead = controller;
      // Retire a hung download before the displayed receipt ages out.
      const signal = AbortSignal.any([controller.signal, AbortSignal.timeout(10000)]);
      const result = await request<{observation: Observation}>(binding, `/observation?${query}`, signal);
      signal.throwIfAborted();
      if (!valid()) return;
      const observation = result.observation;
      const live = state.status?.session;
      if (!live || live.switching || expired(live) || live.id !== session.id || live.revision !== session.revision ||
          live.controller !== session.controller || observation.session_id !== live.id || observation.revision !== live.revision ||
          observation.window?.id !== live.window.id) {
        cancelPendingInput(binding);
        binding.lastStatusAt = 0;
        state.observation = null;
        state.error = state.actionError || "控制状态已变化，正在重新读取";
      } else {
        // This read may have outrun its POST. Never display it unless
        // the manager confirms that the exact write preceded capture.
        if (afterAction && (observation.after_action_id !== afterAction || binding.latestActionID !== afterAction)) {
          if (state.observation && (inputTarget(state.observation) !== inputTarget(observation) ||
              observation.control_error || observation.capture_error)) {
            cancelPendingInput(binding);
            state.observedAt = 0;
          }
          return;
        }
        clearImage(binding);
        acceptObservation(binding, observation);
        const now = performance.now();
        const elapsed = now - previewStarted;
        if (elapsed <= slowPreviewThresholdMS) binding.slowPreview = false;
        // A fast response bounds the capture time from above. Decay any
        // extra allowance gradually, without penalizing a slow download.
        if (elapsed < binding.captureBudgetMS / 2) {
          binding.captureBudgetMS = Math.max(initialCaptureBudgetMS, binding.captureBudgetMS * .75);
        }
        recordFrame(binding, Math.round((observation.image?.length || 0) * .75), 0,
          binding.lastFrameAt ? now - binding.lastFrameAt : elapsed);
        binding.lastFrameAt = now;
        state.transport = foreground(state) && state.status?.stream_supported ? "HTTP 预览（视频流不可用）" : "HTTP 预览";
      }
    } else if (!session || expired(session)) state.observation = null;
  } catch (error) {
    if (valid()) {
      const code = (error as {code?: string}).code;
      if (previewStarted !== undefined && code === "desktop_frame_superseded") {
        // Only a confirmed overlap earns a larger window. A late successful
        // download can overlap the next action without losing a capture.
        const elapsed = performance.now() - previewStarted;
        // A capture that actually took longer than the ordinary allowance
        // can borrow one more quarter of the queue lifetime for scrolling.
        binding.slowPreview = elapsed > slowPreviewThresholdMS;
        const limit = elapsed > normalCaptureLimitMS ? extendedCaptureLimitMS : normalCaptureLimitMS;
        binding.captureBudgetMS = Math.min(limit, Math.max(binding.captureBudgetMS * 1.5, elapsed * captureMargin));
      }
      // An early request can reach the manager while native input is
      // still running. Fall back to the normal read timing in that case.
      if (afterAction && code === "desktop_busy") binding.slowPreview = false;
      if (code === "desktop_busy" || code === "desktop_frame_superseded") {
        // Capture contention is not an input failure. Preserve the displayed
        // frame and its original expiry while the next poll obtains a new one.
        state.error = state.actionError;
      } else {
        fail(binding, error);
      }
    }
  } finally {
    if (binding.previewRead === controller) binding.previewRead = undefined;
    if (binding.read === controller) binding.read = null;
    if (valid()) {
      state.loading = false;
      updateDOM(binding);
      schedule(binding);
    }
  }
}

function clearFeedbackWait(binding: Binding): void {
  window.clearTimeout(binding.feedbackTimer);
  binding.feedbackTimer = undefined;
  binding.releaseOnFrame = undefined;
  binding.releaseOnInput = undefined;
}

// The POST has already completed. Only pace continuous pointer events;
// with an empty queue a key can interrupt this read like any other preview.
function refreshBetweenInputs(binding: Binding, kind: InputKind | null, early?: Promise<void>, deferToNextWrite = false,
  earlyPending = false): boolean {
  const {state, inputs} = binding;
  const continuous = kind === "scroll" || kind === "move";
  if (binding.gesture || binding.touchGesture?.mode === "pending" || !actionable(state)) return false;
  const head = inputs[0];
  const remaining = head ? inputRemaining(head) : pendingInputLifetimeMS;
  const age = Date.now() - state.observedAt;
  if (binding.socket) {
    // Two consecutive scroll/move ACKs on the same aging image can keep
    // superseding every capture. Yield one bounded slot to the live stream.
    const id = continuous && binding.socketReady ? state.observation?.id : undefined;
    const stuck = id && id === binding.continuousFrame && age >= normalCaptureLimitMS;
    binding.continuousFrame = stuck ? undefined : id;
    if (!stuck || (head && head.kind !== "scroll" && head.kind !== "move")) return false;
    return waitForPreview(binding, Math.min(extendedCaptureLimitMS, remaining - pointerFlushMS), "stream");
  }
  const recovering = continuous && binding.captureBudgetMS > initialCaptureBudgetMS;
  if ((!inputs.length && !recovering) || (binding.read && !early)) return false;
  if (binding.slowPreview && kind === "scroll" && typeof state.observation?.after_action_id === "string") {
    // A second, incompatible batch needs its own round trip. Give it priority.
    if (inputs.length > 1 || (head && head.kind !== "scroll")) return false;
    // A fast ACK can beat the early timer. Start the stamped read now.
    if (early || earlyPending) {
      const read = early ?? poll(binding, false, true, binding.latestActionID);
      return waitForPreview(binding, remaining - dispatchReserveMS, "delivery", read);
    }
    // Starting at ACK misses the entire overlap with this POST. Instead let
    // the next wheel finish one batch and start the next capture together.
    // A missing wheel cannot hold a write for more than a quarter lifetime.
    if (!head) {
      schedule(binding);
      return true;
    }
    const budget = Math.min(pendingInputLifetimeMS / 4, remaining - normalCaptureLimitMS);
    return waitForPreview(binding, budget, "batch");
  }
  // A collision can arrive while the next POST is in flight. Starting
  // another read only at ACK would repeat the same losing schedule.
  if (deferToNextWrite && head && continuous && binding.captureBudgetMS >= extendedCaptureLimitMS &&
      (head.kind === "scroll" || head.kind === "move")) return false;
  const canExtend = continuous && (!head || head.kind === "scroll" || head.kind === "move");
  const allowance = canExtend ? binding.captureBudgetMS : Math.min(normalCaptureLimitMS, binding.captureBudgetMS);
  let budget = Math.min(allowance, remaining - pointerFlushMS);
  if (!early && allowance > normalCaptureLimitMS && age < 2 * pendingInputLifetimeMS) {
    // Prefer a fresh scroll batch for a long capture. Send an older one
    // now if a capture would push its total wait past 300 ms. When the
    // display is overdue, still give it a bounded turn to avoid starvation.
    const available = remaining - (pendingInputLifetimeMS - extendedCaptureLimitMS);
    if (available < allowance / captureMargin || age < allowance) return false;
    budget = Math.min(budget, available);
  }
  if (age < frameOptions(binding).interval_ms) return false;
  return waitForPreview(binding, budget, "http", early);
}

function waitForPreview(binding: Binding, budget: number, mode: "stream" | "http" | "batch" | "delivery",
  early?: Promise<void>): boolean {
  if (budget <= 0) return false;
  const release = () => {
    if (binding.feedbackTimer !== timer) return;
    clearFeedbackWait(binding);
    if (current(binding) && !binding.write && binding.inputs.length && !flushNextInput(binding)) {
      updateDOM(binding);
      // A batch has no GET of its own. If its write expired, neither a
      // read nor a write completion will restart the HTTP preview.
      const {state} = binding;
      if (mode === "batch" && !binding.read && !binding.socket && canAssist(state) &&
          !state.status?.session?.switching && !state.appMode && !state.browserMode) schedule(binding);
    }
  };
  let timer = window.setTimeout(release, budget);
  binding.feedbackTimer = timer;
  if (mode === "stream") binding.releaseOnFrame = release;
  else if (mode === "batch") binding.releaseOnInput = release;
  else {
    if (mode === "delivery") {
      let awaitingFirst = !binding.inputs.length;
      binding.releaseOnInput = () => {
        if (binding.inputs.length > 1) return release();
        // Start the input clock on the first actual queued event, never
        // on a subsequent merge. The same read still releases it on arrival.
        if (!awaitingFirst) return;
        awaitingFirst = false;
        const left = inputRemaining(binding.inputs[0]) - dispatchReserveMS;
        if (left <= 0) return release();
        window.clearTimeout(timer);
        timer = window.setTimeout(release, left);
        binding.feedbackTimer = timer;
      };
    }
    void (early || poll(binding, false, true)).finally(release);
  }
  return true;
}

const expiredBeforeSend = Symbol("expired desktop input");

async function mutate(binding: Binding, suffix: string, payload: object, busy: string, urgent = false,
  deadline?: InputDeadline): Promise<void> {
  if (!current(binding) || binding.state.remote || (binding.write && !urgent)) return;
  const {state} = binding;
  window.clearTimeout(binding.timer);
  clearFeedbackWait(binding);
  if (suffix !== "/actions") {
    binding.epoch++;
    clearTargets(binding);
  }
  const kind = suffix === "/actions" ? (payload as {kind: InputKind}).kind : null;
  if (!binding.previewRead || binding.read !== binding.previewRead || (kind !== "scroll" && kind !== "move")) {
    binding.read?.abort();
    binding.read = null;
  }
  binding.write?.abort();
  const controller = new AbortController();
  binding.write = controller;
  binding.inputKind = kind;
  const generation = binding.inputGeneration;
  let confirmed = false;
  let early: Promise<void> | undefined;
  let earlyTimer = 0;
  const canOverlap = typeof state.observation?.after_action_id === "string";
  const readAtDispatch = Boolean(binding.previewRead);
  const valid = () => current(binding) && binding.write === controller && !controller.signal.aborted;
  state.loading = false;
  state.busy = busy;
  state.error = "";
  state.actionError = "";
  if (suffix === "/switch") {
    state.popover = "";
    state.selectedID = "";
    state.draft = "";
    state.inputDraft = "";
  }
  const sentText = suffix === "/actions" && (payload as {kind?: string}).kind === "text"
    ? String((payload as {value?: string}).value || "") : null;
  const draftSubmitted = sentText !== null && state.inputDraft === sentText;
  binding.pendingText = draftSubmitted ? sentText : null;
  if (draftSubmitted) state.inputDraft = "";
  if (suffix !== "/actions") {
    closeStream(binding);
    state.observation = null;
  }
  updateDOM(binding);
  try {
    const actionID = kind ? randomID() : "";
    if (kind) payload = {...payload, view_id: binding.viewID, action_id: actionID};
    binding.latestActionID = actionID;
    // Updating the panel or preparing the request can consume the last
    // few milliseconds after dequeue. Only a pre-send refusal is certain.
    const checkDesktopInput = deadline ? () => {
      if (!valid() || document.hidden || binding.inputGeneration !== generation ||
          !actionable(state, true) || inputRemaining(deadline) <= 0) throw expiredBeforeSend;
    } : undefined;
    const pendingReply = request<{status: Status}>(binding, suffix, controller.signal, payload, checkDesktopInput);
    // After a long collision, start near dispatch to use the gap before
    // the next wheel. Only the manager's stamp proves ordering.
    const slowScroll = binding.slowPreview && kind === "scroll";
    const minAge = slowScroll ? frameOptions(binding).interval_ms : extendedCaptureLimitMS;
    if (canOverlap && (kind === "scroll" || kind === "move") && binding.captureBudgetMS >= extendedCaptureLimitMS &&
        !binding.socket && !binding.read && Date.now() - state.observedAt >= minAge) {
      earlyTimer = window.setTimeout(() => {
        earlyTimer = 0;
        if (!valid() || binding.socket || binding.read || binding.gesture || !actionable(state, true)) return;
        early = poll(binding, false, true, actionID);
      }, slowScroll ? 4 : 16);
    }
    const response = await pendingReply;
    if (!valid()) return;
    if (suffix === "/actions") {
      const session = state.status?.session;
      const reply = response.status.session;
      if (!session || !reply || session.id !== reply.id || session.revision !== reply.revision ||
        session.controller !== reply.controller || session.window.id !== reply.window.id || session.switching ||
        reply.switching || expired(reply) || state.denied) {
        binding.lastStatusAt = 0;
        if (binding.previewRead) pauseObservation(binding);
        closeStream(binding);
        state.observation = null;
        state.observedAt = 0;
        return;
      }
      confirmed = true;
    }
    setStatus(binding, response.status);
    binding.lastStatusAt = Date.now();
    if (suffix === "/session") state.sessionNote = "";
    if (suffix === "/switch") {
      binding.changingTarget = false;
      state.sessionNote = "";
    }
    if (suffix === "/stop") state.sessionNote = "共享已停止";
    if (suffix === "/actions") state.dirty = false;
  } catch (error) {
    if (valid()) {
      if (binding.previewRead) pauseObservation(binding);
      if (error === expiredBeforeSend) {
        discardPendingInput(binding);
        return;
      }
      if (draftSubmitted) state.inputDraft = sentText + state.inputDraft;
      fail(binding, error, true);
      if (suffix === "/switch") {
        state.status = null;
        binding.lastStatusAt = 0;
        notifyDesktopSharedControl(binding);
      }
    }
  } finally {
    window.clearTimeout(earlyTimer);
    if (valid()) {
      binding.pendingText = null;
      binding.write = null;
      binding.inputKind = null;
      state.busy = "";
      const feedbackStarted = confirmed && refreshBetweenInputs(binding, kind, binding.previewRead ? early : undefined,
        canOverlap && readAtDispatch, !!earlyTimer);
      if (confirmed && !feedbackStarted && flushNextInput(binding)) return;
      updateDOM(binding);
      if (binding.wheelQueue.pendingX || binding.wheelQueue.pendingY) scheduleWheelFlush(binding);
      if (binding.pointerDrag && binding.pointerQueue.dirty) schedulePointerMove(binding);
      if (feedbackStarted && !binding.socket) return; // HTTP schedules its own next read.
      // Retain operation errors until the next scheduled status refresh.
      if (suffix === "/switch" && state.error) void poll(binding);
      else if (state.error) schedule(binding);
      else if (confirmed && binding.socketReady) schedule(binding);
      else void poll(binding);
    }
  }
}

// Selecting an element is what a click on the picture does; the element list is
// the Agent's and the debugger's view, so it is revealed only when the Owner
// opens it deliberately (surface = "list").
// Selecting an element is what a click on the picture does. The value editor and
// the element list both live inside the operations popover's inspector <details>,
// which renders nothing while closed. Opening them on every picture click would
// cover the picture the Owner is working on, so a picture click only records the
// selection: the actions-bar entry points open the editor when a value actually
// needs typing, and the Owner opens the list deliberately.
// The element list is a read-only inspection aid now: control goes through the
// surface, so selecting an entry only shows what the adapter reported.
function chooseElement(binding: Binding, id: string): void {
  const {state} = binding;
  const element = state.observation?.elements.find(item => item.id === id);
  if (!element) return;
  binding.root.querySelector<HTMLDetailsElement>(".desktop-inspector")!.open = true;
  setPopover(binding, "operations");
  if (state.selectedID !== id) {
    state.selectedID = id;
    state.draft = element.value || "";
    state.dirty = false;
  }
  updateDOM(binding);
}

function cancelGesture(binding: Binding): void {
  binding.gesture = null;
}

function cancelPendingInput(binding: Binding): void {
  binding.inputGeneration++;
  clearFeedbackWait(binding);
  binding.continuousFrame = undefined;
  binding.inputs.length = 0;
  cancelGesture(binding);
  cancelTouchGesture(binding);
  cancelMousePadGesture(binding);
  window.clearTimeout(binding.wheelQueue.timer);
  binding.wheelQueue = {pendingX: 0, pendingY: 0, clientX: 0, clientY: 0, timer: 0};
  window.clearTimeout(binding.pointerQueue.timer);
  binding.pointerQueue = {x: 0, y: 0, timer: 0, dirty: false};
}

function inputTarget(o: Observation): string {
  return JSON.stringify([o.session_id, o.revision, o.window?.id, o.surface, o.width, o.height, o.input_actions]);
}

function pointerReady(binding: Binding): boolean {
  return actionable(binding.state, Boolean(binding.write && binding.inputKind &&
    ["click", "move", "scroll"].includes(binding.inputKind)));
}

function inputDeadline(state: PanelState): InputDeadline {
  // Retain the wall-clock receipt limit as well as the monotonic event age.
  return {monotonicUntil: performance.now() + pendingInputLifetimeMS,
    until: Math.min(Date.now() + pendingInputLifetimeMS, state.observedAt + 25000)};
}

function inputRemaining(deadline: InputDeadline): number {
  return Math.min(deadline.until - Date.now(), deadline.monotonicUntil - performance.now());
}

function discardPendingInput(binding: Binding): void {
  cancelPendingInput(binding);
  binding.state.error = binding.state.actionError = "画面或控制状态已变化，本次输入未发送";
}

// Only unsent physical events may wait, never a failed/uncertain request.
// Keep the exact displayed receipt, even if newer frames have arrived.
function flushNextInput(binding: Binding): boolean {
  const next = binding.inputs.shift();
  if (!next) return false;
  const {state} = binding;
  if (document.hidden || !actionable(state) || inputRemaining(next) <= 0 ||
      !inputAllowed(state, next.kind) || inputTarget(state.observation!) !== next.target) {
    discardPendingInput(binding);
    return false;
  }
  void mutate(binding, "/actions", next.payload, "正在操作目标软件...", false, next);
  return true;
}

function pauseObservation(binding: Binding): void {
  window.clearTimeout(binding.timer);
  binding.epoch++;
  binding.read?.abort();
  binding.read = null;
  binding.state.loading = false;
}

function performInput(binding: Binding, kind: InputKind, fields: Record<string, unknown> = {}, observationID?: string,
  deadline?: InputDeadline): void {
  const {state} = binding;
  if (!current(binding)) return;
  if (!inputAllowed(state, kind)) {
    state.error = "目标当前不支持这项前台操作";
    updateDOM(binding);
    schedule(binding);
    return;
  }
  if (binding.gesture && !["click", "double_click", "drag"].includes(kind)) {
    state.error = "点击或拖动尚未完成，本次输入未发送";
    updateDOM(binding);
    return;
  }
  const canWait = ["click", "scroll", "move", "drag"].includes(kind) && pointerReady(binding);
  if (document.hidden || ((!actionable(state) || binding.inputs.length) && !canWait) ||
      (observationID && state.observation?.id !== observationID)) {
    state.error = state.busy || binding.inputs.length ? "上一项操作尚未完成，本次输入未发送" : "画面或控制状态已变化，本次输入未发送";
    updateDOM(binding);
    if (!binding.write) schedule(binding);
    return;
  }
  if (kind === "text") {
    const error = inputTextError(String(fields.value || ""));
    if (error) {
      state.error = error;
      updateDOM(binding);
      return;
    }
  }
  const session = state.status!.session!;
  const frame = state.observation!;
  const payload: Record<string, unknown> = {...fields, session_id: session.id, revision: session.revision,
    observation_id: frame.id, kind, element_id: "$surface"};
  const paced = binding.feedbackTimer !== undefined && (kind === "scroll" || kind === "move");
  if (!binding.write && !binding.inputs.length && !paced) {
    void mutate(binding, "/actions", payload, "正在操作目标软件...", false, deadline);
    return;
  }
  const target = inputTarget(frame);
  const tail = binding.inputs.at(-1);
  if (kind === "scroll" && tail?.kind === kind && tail.target === target &&
    tail.payload.observation_id === frame.id && Number(tail.payload.delta_x) * Number(fields.delta_x) >= 0 &&
    Number(tail.payload.delta_y) * Number(fields.delta_y) >= 0 &&
    tail.payload.x === fields.x && tail.payload.y === fields.y) {
    const dx = Number(fields.delta_x) + Number(tail.payload.delta_x);
    const dy = Number(fields.delta_y) + Number(tail.payload.delta_y);
    if (Math.abs(dx) <= 2400 && Math.abs(dy) <= 2400) {
      Object.assign(tail.payload, {delta_x: dx, delta_y: dy});
      binding.releaseOnInput?.();
      return;
    }
  }
  if (binding.inputs.length >= 4 || !frame.surface) {
    state.error = state.actionError = "上一项操作尚未完成，本次输入未发送";
    updateDOM(binding);
    return;
  }
  binding.inputs.push({kind, payload, target, ...(deadline ?? inputDeadline(state))});
  binding.releaseOnInput?.();
}

// Centering can translate the image without resizing it. Both ends of a
// press must use the same viewport-to-image mapping, even before resize fires.
function sameImageBounds(a: DOMRectReadOnly, b: DOMRectReadOnly): boolean {
  return a.left === b.left && a.top === b.top && a.width === b.width && a.height === b.height;
}

function imagePointAt(binding: Binding, clientX: number, clientY: number,
  bounds = binding.root.querySelector<HTMLImageElement>("#desktop-image")?.getBoundingClientRect()): {x: number; y: number} | null {
  const observation = binding.state.observation;
  if (!observation || (!observation.image && !binding.imageURL) || observation.width <= 0 || observation.height <= 0) return null;
  if (!bounds || bounds.width <= 0 || bounds.height <= 0) return null;
  return {
    x: Math.max(0, Math.min(observation.width - 1, (clientX - bounds.left) / bounds.width * observation.width)),
    y: Math.max(0, Math.min(observation.height - 1, (clientY - bounds.top) / bounds.height * observation.height)),
  };
}

function imagePoint(binding: Binding, event: MouseEvent): {x: number; y: number} | null {
  return imagePointAt(binding, event.clientX, event.clientY);
}

function scheduleWheelFlush(binding: Binding): void {
  const wheel = binding.wheelQueue;
  if (wheel.timer || (!wheel.pendingX && !wheel.pendingY)) return;
  wheel.timer = window.setTimeout(() => {
    wheel.timer = 0;
    flushWheel(binding);
  }, wheelFlushMS);
}

function flushWheel(binding: Binding, force = false): void {
  const {state, wheelQueue: wheel} = binding;
  if (!current(binding) || (!wheel.pendingX && !wheel.pendingY)) return;
  if (!force && Math.max(Math.abs(wheel.pendingX), Math.abs(wheel.pendingY)) < wheelQueueStep) return;
  if (!state.status?.session || !inputAllowed(state, "scroll")) {
    wheel.pendingX = 0;
    wheel.pendingY = 0;
    return;
  }
  if (!pointerReady(binding)) { wheel.pendingX = wheel.pendingY = 0; return; }
  const point = imagePointAt(binding, wheel.clientX, wheel.clientY);
  if (!point) {
    wheel.pendingX = wheel.pendingY = 0;
    return;
  }
  const deltaX = clampScrollDelta(wheel.pendingX);
  const deltaY = clampScrollDelta(wheel.pendingY);
  wheel.pendingX -= deltaX;
  wheel.pendingY -= deltaY;
  if (Math.abs(wheel.pendingX) < 1) wheel.pendingX = 0;
  if (Math.abs(wheel.pendingY) < 1) wheel.pendingY = 0;
  performInput(binding, "scroll", {
    ...point, delta_x: deltaX, delta_y: deltaY,
  }, state.observation!.id);
  scheduleWheelFlush(binding);
}

function queueWheel(binding: Binding, deltaX: number, deltaY: number,
  clientX: number, clientY: number, force = false): void {
  const wheel = binding.wheelQueue;
  if (!pointerReady(binding)) return;
  wheel.pendingX = Math.max(-2400, Math.min(2400, wheel.pendingX + (Number.isFinite(deltaX) ? deltaX : 0)));
  wheel.pendingY = Math.max(-2400, Math.min(2400, wheel.pendingY + (Number.isFinite(deltaY) ? deltaY : 0)));
  wheel.clientX = clientX;
  wheel.clientY = clientY;
  if (force || Math.max(Math.abs(wheel.pendingX), Math.abs(wheel.pendingY)) >= wheelQueueStep) {
    flushWheel(binding, force);
  }
}

function applyZoomAt(binding: Binding, zoom: number, anchor?: {clientX: number; clientY: number}): void {
  if (!current(binding)) return;
  const {root, state} = binding;
  const viewport = root.querySelector<HTMLElement>("#desktop-viewport");
  const image = root.querySelector<HTMLImageElement>("#desktop-image");
  if (!viewport) return;
  const viewportBounds = viewport.getBoundingClientRect();
  const before = image?.getBoundingClientRect();
  const clientX = anchor?.clientX ?? viewportBounds.left + viewportBounds.width / 2;
  const clientY = anchor?.clientY ?? viewportBounds.top + viewportBounds.height / 2;
  const ratioX = before && before.width > 0
    ? Math.max(0, Math.min(1, (clientX - before.left) / before.width)) : .5;
  const ratioY = before && before.height > 0
    ? Math.max(0, Math.min(1, (clientY - before.top) / before.height)) : .5;
  state.zoom = Number.isFinite(zoom) ? Math.max(1, Math.min(maxDesktopZoom, zoom)) : 1;
  layoutPreview(binding);
  const after = image?.getBoundingClientRect();
  if (before && after && before.width > 0 && before.height > 0 && after.width > 0 && after.height > 0) {
    viewport.scrollLeft += layoutPixels(after.left + after.width * ratioX - clientX);
    viewport.scrollTop += layoutPixels(after.top + after.height * ratioY - clientY);
  }
}

// Keep the contact IDs until their ups. Clearing them on resize would let
// the next finger start a new press while the original one is still down.
function invalidateTouchMapping(binding: Binding): void {
  if (binding.touchGesture?.classifyTimer) window.clearTimeout(binding.touchGesture.classifyTimer);
  binding.touchGesture = null;
  binding.touchBounds = undefined;
}

function cancelTouchGesture(binding: Binding): void {
  invalidateTouchMapping(binding);
  binding.touchPointers.clear();
}

function setZoom(binding: Binding, zoom: number, anchor?: {clientX: number; clientY: number}): void {
  cancelPendingInput(binding);
  pauseObservation(binding);
  applyZoomAt(binding, zoom, anchor);
  schedule(binding);
}

function pinchGeometry(pointers: Map<number, {x: number; y: number}>): {centerX: number; centerY: number; distance: number} | null {
  const points = Array.from(pointers.values());
  if (points.length < 2) return null;
  const [first, second] = points;
  const deltaX = second.x - first.x;
  const deltaY = second.y - first.y;
  return {
    centerX: (first.x + second.x) / 2,
    centerY: (first.y + second.y) / 2,
    distance: Math.hypot(deltaX, deltaY),
  };
}

function classifyTouchGesture(binding: Binding, touch: TouchGesture, settle = false): void {
  if (touch.mode !== "pending") return;
  // CSS can change the image box without a resize event. Check before a
  // deferred classification can turn a stale tap into a remote scroll.
  const image = binding.root.querySelector<HTMLImageElement>("#desktop-image");
  if (!image || !binding.touchBounds || !sameImageBounds(binding.touchBounds, image.getBoundingClientRect())) {
    invalidateTouchMapping(binding);
    schedule(binding);
    return;
  }
  const geometry = pinchGeometry(binding.touchPointers);
  if (!geometry || touch.initialDistance <= 0) return;
  const centerMoved = Math.hypot(geometry.centerX - touch.initialCenterX, geometry.centerY - touch.initialCenterY);
  const distanceMoved = Math.abs(geometry.distance - touch.initialDistance);
  const movements = Array.from(touch.pointers).flatMap(([id, point]) => {
    const start = touch.startPointers.get(id);
    return start ? [{x: point.x - start.x, y: point.y - start.y}] : [];
  });
  const bothMoving = movements.length === 2
    && movements.every(move => Math.hypot(move.x, move.y) >= 6);
  const sameDirection = bothMoving
    && movements[0].x * movements[1].x + movements[0].y * movements[1].y > 0;
  const strongPinch = bothMoving
    && distanceMoved > Math.max(14, touch.initialDistance * .12)
    && distanceMoved >= centerMoved * .9;
  if (bothMoving && sameDirection && centerMoved >= touchScrollMin && centerMoved >= distanceMoved * .75) {
    touch.mode = "scroll";
  } else if (strongPinch) {
    touch.mode = "pinch";
  } else if (settle && centerMoved >= touchScrollMin && centerMoved >= distanceMoved * .8) {
    touch.mode = "scroll";
  } else if (settle && distanceMoved > 10 && distanceMoved > centerMoved * .9) {
    touch.mode = "pinch";
  }
  if (touch.mode === "pending") return;
  if (touch.classifyTimer) {
    window.clearTimeout(touch.classifyTimer);
    touch.classifyTimer = 0;
  }
  touch.lastScrollCenterX = geometry.centerX;
  touch.lastScrollCenterY = geometry.centerY;
  if (touch.mode === "scroll") {
    const pointer = imagePointAt(binding, geometry.centerX, geometry.centerY);
    if (pointer) setVirtualPointer(binding, pointer.x, pointer.y);
    queueWheel(binding, (touch.initialCenterX - geometry.centerX) * touchScrollScale,
      (touch.initialCenterY - geometry.centerY) * touchScrollScale,
      geometry.centerX, geometry.centerY);
  } else if (touch.mode === "pinch") {
    applyZoomAt(binding, touch.initialZoom * geometry.distance / touch.initialDistance,
      {clientX: geometry.centerX, clientY: geometry.centerY});
  }
}

function clampScrollDelta(value: number): number {
  return Math.max(-2400, Math.min(2400, Math.round(value)));
}

function keyboardCommand(event: KeyboardEvent): {kind: "text" | "key"; fields: Record<string, unknown>} | null {
  if (event.isComposing || ["Control", "Alt", "Shift", "Meta", "Dead", "Unidentified"].includes(event.key)) return null;
  if (!event.ctrlKey && !event.altKey && !event.metaKey && [...event.key].length === 1) {
    return {kind: "text", fields: {value: event.key}};
  }
  const names: Record<string, string> = {
    Enter: "ENTER", Escape: "ESC", Tab: "TAB", Backspace: "BACKSPACE", Delete: "DELETE",
    ArrowLeft: "LEFT", ArrowRight: "RIGHT", ArrowUp: "UP", ArrowDown: "DOWN",
    Home: "HOME", End: "END", PageUp: "PAGEUP", PageDown: "PAGEDOWN", Insert: "INSERT", " ": "SPACE",
  };
  const key = names[event.key] || (/^[a-z0-9]$/i.test(event.key) || /^F(?:[1-9]|1[0-2])$/.test(event.key) ? event.key.toUpperCase() : "");
  if (!key) return null;
  const keys = [...(event.ctrlKey ? ["CTRL"] : []), ...(event.altKey ? ["ALT"] : []),
    ...(event.shiftKey ? ["SHIFT"] : []), ...(event.metaKey ? ["WIN"] : []), key];
  if (keys.length > 4 || (keys.includes("CTRL") && keys.includes("ALT") && key === "DELETE")
    || (keys.includes("CTRL") && keys.includes("WIN") && ["D", "LEFT", "RIGHT", "F4"].includes(key))
    || (keys.includes("WIN") && ["L", "U"].includes(key))) return null;
  return {kind: "key", fields: {keys}};
}

function bindInput(binding: Binding): void {
  const {root, state} = binding;
  const image = root.querySelector<HTMLImageElement>("#desktop-image")!;
  listen(binding, image, "pointerdown", event => {
    if (document.hidden) return;
    if (event.pointerType === "touch") {
      if (!binding.touchPointers.size) binding.touchBounds = image.getBoundingClientRect();
      binding.touchPointers.set(event.pointerId, {x: event.clientX, y: event.clientY});
      if (binding.touchPointers.size >= 2) {
        if (!binding.touchBounds || !sameImageBounds(binding.touchBounds, image.getBoundingClientRect())) {
          cancelGesture(binding);
          invalidateTouchMapping(binding);
          schedule(binding);
          event.preventDefault();
          return;
        }
        const geometry = pinchGeometry(binding.touchPointers);
        if (geometry) {
          cancelGesture(binding);
          pauseObservation(binding);
          binding.touchGesture ||= {
            pointers: binding.touchPointers,
            startPointers: new Map(binding.touchPointers),
            initialCenterX: geometry.centerX,
            initialCenterY: geometry.centerY,
            initialDistance: geometry.distance,
            initialZoom: state.zoom,
            initialObservationID: state.observation?.id || "",
            startedAt: Date.now(),
            lastCenterX: geometry.centerX,
            lastCenterY: geometry.centerY,
            lastScrollCenterX: geometry.centerX,
            lastScrollCenterY: geometry.centerY,
            mode: "pending",
            moved: false,
            classifyTimer: 0,
          };
          image.setPointerCapture(event.pointerId);
          event.preventDefault();
          return;
        }
      }
    }
    if (binding.gesture || binding.touchGesture) return;
    if (!foreground(state)) return; // background pointer handling lives on click
    if (!pointerReady(binding) || !["click", "drag"].some(kind => inputAllowed(state, kind as InputKind))) return;
    const bounds = event.pointerType === "touch" ? binding.touchBounds : image.getBoundingClientRect();
    if (!bounds) return;
    const point = imagePointAt(binding, event.clientX, event.clientY, bounds);
    if (!point || ![0, 1, 2].includes(event.button)) return;
    setVirtualPointer(binding, point.x, point.y);
    pauseObservation(binding);
    image.focus({preventScroll: true});
    event.preventDefault();
    binding.gesture = {...point, bounds, button: ["left", "middle", "right"][event.button],
      pointerID: event.pointerId, observationID: state.observation!.id};
    image.setPointerCapture(event.pointerId);
  });
  listen(binding, image, "pointermove", event => {
    if (event.pointerType !== "touch" || !binding.touchGesture) return;
    binding.touchPointers.set(event.pointerId, {x: event.clientX, y: event.clientY});
    const touch = binding.touchGesture;
    const start = touch.startPointers.get(event.pointerId);
    if (start && Math.hypot(event.clientX - start.x, event.clientY - start.y) > 8) touch.moved = true;
    const geometry = pinchGeometry(binding.touchPointers);
    if (!geometry || touch.initialDistance <= 0) return;
    event.preventDefault();
    touch.lastCenterX = geometry.centerX;
    touch.lastCenterY = geometry.centerY;
    classifyTouchGesture(binding, touch);
    if (binding.touchGesture !== touch) return;
    if (touch.mode === "pending" && touch.moved && !touch.classifyTimer) {
      touch.classifyTimer = window.setTimeout(() => {
        touch.classifyTimer = 0;
        if (binding.touchGesture === touch) classifyTouchGesture(binding, touch, true);
      }, touchSettleMS);
    }
    if (touch.mode === "pinch") {
      applyZoomAt(binding, touch.initialZoom * geometry.distance / touch.initialDistance,
        {clientX: geometry.centerX, clientY: geometry.centerY});
    } else if (touch.mode === "scroll") {
      const pointer = imagePointAt(binding, geometry.centerX, geometry.centerY);
      if (pointer) setVirtualPointer(binding, pointer.x, pointer.y);
      queueWheel(binding, (touch.lastScrollCenterX - geometry.centerX) * touchScrollScale,
        (touch.lastScrollCenterY - geometry.centerY) * touchScrollScale,
        geometry.centerX, geometry.centerY);
      touch.lastScrollCenterX = geometry.centerX;
      touch.lastScrollCenterY = geometry.centerY;
    }
  });
  listen(binding, image, "pointerup", event => {
    const touchGesture = event.pointerType === "touch";
    if (touchGesture && binding.touchGesture) {
      binding.touchPointers.set(event.pointerId, {x: event.clientX, y: event.clientY});
      classifyTouchGesture(binding, binding.touchGesture, true);
    }
    if (touchGesture) binding.touchPointers.delete(event.pointerId);
    if (touchGesture && binding.touchGesture) {
      if (image.hasPointerCapture(event.pointerId)) image.releasePointerCapture(event.pointerId);
      event.preventDefault();
      if (binding.touchPointers.size > 0) return;
      const gesture = binding.touchGesture;
      if (gesture.classifyTimer) window.clearTimeout(gesture.classifyTimer);
      binding.touchGesture = null;
      schedule(binding);
      if (gesture.mode === "pending" && !gesture.moved && Date.now() - gesture.startedAt <= 500) {
        const bounds = image.getBoundingClientRect();
        if (!binding.touchBounds || !sameImageBounds(binding.touchBounds, bounds)) return;
        const point = imagePointAt(binding, gesture.initialCenterX, gesture.initialCenterY, bounds);
        if (point && pointerReady(binding) && inputAllowed(state, "click")) {
          setVirtualPointer(binding, point.x, point.y);
          performInput(binding, "click", {...point, button: "right"}, gesture.initialObservationID);
        }
      } else if (gesture.mode === "scroll") {
        flushWheel(binding, true);
      }
      return;
    }
    const gesture = binding.gesture;
    if (!gesture || gesture.pointerID !== event.pointerId) return;
    binding.gesture = null;
    schedule(binding);
    if (image.hasPointerCapture(event.pointerId)) image.releasePointerCapture(event.pointerId);
    const bounds = image.getBoundingClientRect();
    if (!sameImageBounds(gesture.bounds, bounds)) return;
    const point = imagePointAt(binding, event.clientX, event.clientY, bounds);
    if (!point) return;
    const moved = Math.hypot(point.x - gesture.x, point.y - gesture.y) > 5;
    if (moved) {
      cancelGesture(binding);
      performInput(binding, "drag", {x: gesture.x, y: gesture.y, end_x: point.x, end_y: point.y, button: gesture.button}, gesture.observationID);
      return;
    }
    // Each physical up contributes exactly one down/up pair. Windows
    // recognizes the second pair using its own double-click settings.
    performInput(binding, "click", {...point, button: gesture.button}, gesture.observationID);
  });
  const cancel = () => {
    cancelPendingInput(binding);
    schedule(binding);
  };
  listen(binding, image, "pointercancel", cancel);
  listen(binding, image, "lostpointercapture", event => {
    if (binding.gesture?.pointerID === event.pointerId || binding.touchPointers.has(event.pointerId)) cancel();
  });
  listen(binding, image, "blur", cancel);
  listen(binding, window, "blur", cancel);
  listen(binding, image, "contextmenu", event => {
    if (foreground(state) && inputAllowed(state, "click")) event.preventDefault();
  });
  listen(binding, image, "wheel", event => {
    const deadline = inputDeadline(state);
    if (event.ctrlKey || event.metaKey) {
      if (!event.deltaY) return;
      event.preventDefault();
      const direction = event.deltaY < 0 ? 1 : -1;
      setZoom(binding, Math.round(state.zoom * 4 + direction) / 4, {clientX: event.clientX, clientY: event.clientY});
      return;
    }
    if (document.activeElement !== image || !inputAllowed(state, "scroll")) return;
    event.preventDefault();
    const point = imagePoint(binding, event);
    if (!point || !pointerReady(binding) || (!event.deltaX && !event.deltaY)) return;
    setVirtualPointer(binding, point.x, point.y);
    const scale = event.deltaMode === 1 ? 16 : event.deltaMode === 2 ? image.clientHeight : 1;
    const clamp = (value: number) => Math.max(-2400, Math.min(2400, value * scale));
    performInput(binding, "scroll", {...point, delta_x: clamp(event.deltaX), delta_y: clamp(event.deltaY)}, undefined, deadline);
  }, {passive: false});
  listen(binding, image, "keydown", event => {
    if (document.activeElement !== image) return;
    const command = keyboardCommand(event);
    if (!command || !inputAllowed(state, command.kind)) return;
    event.preventDefault();
    if (event.repeat) return;
    if (command.kind === "text" && canAssist(state) && !binding.stageFullscreen) {
      // Move printable typing into a real editor so fast input and IME are not
      // discarded while a native action or screenshot request is pending.
      state.inputDraft += String(command.fields.value || "");
      setPopover(binding, "");
      updateDOM(binding);
      const editor = root.querySelector<HTMLTextAreaElement>("#desktop-text-input")!;
      editor.focus();
      editor.setSelectionRange(editor.value.length, editor.value.length);
      return;
    }
    performInput(binding, command.kind, command.fields);
  });
  listen(binding, root.querySelector("#desktop-focus"), "click", () => performInput(binding, "focus"));
  root.querySelectorAll<HTMLButtonElement>("[data-desktop-key]").forEach(button => listen(binding, button, "click", () => {
    const shortcut = shortcuts.find(item => item.id === button.dataset.desktopKey);
    if (shortcut) performInput(binding, "key", {keys: shortcut.keys});
  }));
  listen(binding, root.querySelector("#desktop-text-input"), "input", event => {
    state.inputDraft = (event.target as HTMLTextAreaElement).value;
    updateDOM(binding);
  });
  listen(binding, root.querySelector("#desktop-text-form"), "submit", event => {
    event.preventDefault();
    if (state.inputDraft) performInput(binding, "text", {value: state.inputDraft});
  });
}

export function desktopPanelInteracting(): boolean {
  return Boolean(active && current(active) && (active.state.popover || active.stageFullscreen || Boolean(active.browserHandle?.fullscreen?.()) || active.chooserActive || active.gesture
    || active.touchGesture
    || (document.activeElement instanceof HTMLElement && active.root.contains(document.activeElement))));
}

function syncPopovers(binding: Binding): void {
  binding.root.querySelector("#desktop-keys-popover")?.classList.toggle("open", binding.state.popover === "keys");
  binding.root.querySelectorAll<HTMLElement>(".desktop-popover").forEach(popover => {
    popover.hidden = popover.id !== `desktop-${binding.state.popover}-popover`;
  });
  binding.root.querySelectorAll<HTMLButtonElement>("[data-desktop-popover]").forEach(button => {
    const expanded = button.dataset.desktopPopover === binding.state.popover;
    button.setAttribute("aria-expanded", String(expanded));
    button.classList.toggle("active", expanded);
  });
}

function setPopover(binding: Binding, name: PanelState["popover"], restoreFocus = false): void {
  if (!current(binding) || binding.state.remote) return;
  const previous = binding.state.popover;
  binding.state.popover = name;
  syncPopovers(binding);
  if (name) {
    const popover = binding.root.querySelector<HTMLElement>(`#desktop-${name}-popover`);
    Array.from(popover?.querySelectorAll<HTMLElement>("button:not([disabled]), select:not([disabled]), textarea:not([hidden])") || [])
      .find(element => element.getClientRects().length > 0)?.focus({preventScroll: true});
  } else if (restoreFocus && previous) {
    binding.root.querySelector<HTMLElement>(`[data-desktop-popover="${previous}"]`)?.focus({preventScroll: true});
  }
}

function bindPopovers(binding: Binding): void {
  const {root} = binding;
  root.querySelectorAll<HTMLButtonElement>("[data-desktop-popover]").forEach(button => listen(binding, button, "click", () => {
    const name = button.dataset.desktopPopover as PanelState["popover"];
    setPopover(binding, binding.state.popover === name ? "" : name);
  }));
  const outside = (event: Event) => {
    if (!current(binding) || !binding.state.popover || !(event.target instanceof Element)) return;
    if (event.target.closest(".desktop-popover, .desktop-key-options, [data-desktop-popover]")) return;
    setPopover(binding, "");
  };
  const keyboard = (event: KeyboardEvent) => {
    if (!current(binding) || !binding.state.popover || (event.target instanceof Element && event.target.closest(".hosted-viewer"))) return;
    if (event.key === "Escape") {
      event.preventDefault();
      event.stopPropagation();
      setPopover(binding, "", true);
    }
    if (event.key === "Tab") {
      const popover = root.querySelector<HTMLElement>(`#desktop-${binding.state.popover}-popover`);
      const controls = Array.from(popover?.querySelectorAll<HTMLElement>("button:not([disabled]), input:not([disabled]), select:not([disabled]), textarea:not([disabled]), summary") || [])
        .filter(element => element.getClientRects().length > 0);
      if (!controls.length) return;
      if (event.shiftKey && document.activeElement === controls[0]) {
        event.preventDefault(); controls.at(-1)!.focus();
      } else if (!event.shiftKey && document.activeElement === controls.at(-1)) {
        event.preventDefault(); controls[0].focus();
      }
    }
  };
  listen(binding, document, "pointerdown", outside, true);
  listen(binding, document, "keydown", keyboard, true);
  binding.removePopover = () => {
    binding.state.popover = "";
    syncPopovers(binding);
  };
}

function shareTarget(binding: Binding, createDesktop = false): void {
  if (!current(binding) || binding.state.remote) return;
  const {state} = binding;
  const supported = state.status?.foreground_supported;
  if (!state.windowsLoaded || binding.targetRead || !supported || state.status?.shared_control_supported !== true || state.denied || state.busy || state.status?.session?.switching
    || (state.status?.session && state.status.session.controller !== "shared")) return;
  const target: TargetSelection = createDesktop ? {kind: "new-desktop"}
    : state.targetKind === "desktop" ? {kind: "desktop", desktop_id: state.desktopID}
      : {kind: "window", window_id: state.windowID};
  const selectedWindow = target.kind === "window" ? state.windows.find(item => item.id === target.window_id) : undefined;
  if (target.kind === "window" && (!selectedWindow || !windowSelectable(state, selectedWindow))) return;
  if (target.kind === "desktop" && !state.targets?.desktops.some(item => item.id === target.desktop_id
    && (state.targets!.desktop_switch_supported || item.current))) return;
  if (target.kind === "new-desktop" && state.targets && !state.targets.desktop_switch_supported) return;
  if (target.kind !== "window" && state.monitorID) target.monitor_id = state.monitorID;
  const label = target.kind === "new-desktop" ? "新建并切换 Windows 桌面"
    : target.kind === "desktop" ? state.targets?.desktops.find(item => item.id === target.desktop_id)?.name
      : state.windows.find(item => item.id === target.window_id)?.title;
  const monitor = state.targets?.monitors.find(item => item.id === target.monitor_id);
  const switchNotice = selectedWindow?.other_desktop
    ? `\n将切换到窗口所属桌面：${windowDesktopName(state, selectedWindow)}。`
    : "";
  const effects = "会移动宿主鼠标、输入键盘、改变窗口焦点或切换桌面。不是虚拟机，也不提供输入隔离。";
  const consent = window.confirm(`共同控制：${label || "共享目标"}${switchNotice}${monitor ? `\n显示器：${desktopMonitorLabel(monitor, state.targets?.monitors.indexOf(monitor))}` : ""}\n\n授权当前任务的 Main Agent 和 Owner 共同查看并操作这个目标，无需交接控制权。\n${effects}\n\n${state.status?.session ? "更换共享目标后旧目标授权立即失效。" : ""}确认共同共享？`);
  if (!consent) return;
  setPopover(binding, "");
  const session = state.status?.session;
  void mutate(binding, session ? "/switch" : "/session", {
    ...(session ? {session_id: session.id, revision: session.revision} : {}),
    target, mode: "foreground", confirm_foreground: true, confirm_shared: true,
  }, session ? "正在切换共享目标..." : "正在共享目标...");
}

function maybeAutoSelectSharedSurface(binding: Binding): void {
  const {state} = binding;
  if (!current(binding) || state.remote || state.modeManual || state.browserMode) return;
  const desktopKnown = Boolean(state.status) || state.probeDesktopKnown;
  if (!desktopKnown || !state.browserKnown) return;
  const desktopActive = state.probeDesktopKnown ? state.probeDesktopActive : hasActiveDesktopTarget(state.status);
  if (!desktopActive && state.browserActive) {
    setSurface(binding, "browser", false);
  }
}

function applySharedControlProbe(binding: Binding, probe?: SharedControlProbe | null): void {
  if (!probe || !current(binding) || binding.state.remote) return;
  const {state} = binding;
  if (probe.appShared !== undefined) state.appShared = probe.appShared;
  if ("desktop" in probe && probe.desktop !== undefined) {
    state.probeDesktopKnown = true;
    state.probeDesktopActive = hasActiveDesktopTarget(probe.desktop);
  }
  if ("browser" in probe && probe.browser !== undefined) {
    binding.browserProbe?.abort();
    binding.browserProbe = null;
    state.browserKnown = true;
    state.browserActive = hasActiveBrowserTarget(probe.browser);
  }
  if ("desktop" in probe || "browser" in probe) maybeAutoSelectSharedSurface(binding);
  updateDOM(binding);
}

function probeBrowserSharedControl(binding: Binding): void {
  if (!current(binding) || binding.state.remote || binding.browserProbe) return;
  const controller = new AbortController();
  binding.browserProbe = controller;
  void api.taskBrowser(binding.state.taskID, controller.signal).then(result => {
    if (binding.browserProbe === controller) binding.browserProbe = null;
    if (!current(binding) || controller.signal.aborted) return;
    const browser = result?.browser || null;
    binding.state.browserKnown = true;
    binding.state.browserActive = hasActiveBrowserTarget(browser);
    binding.onSharedControlChange?.({browser});
    maybeAutoSelectSharedSurface(binding);
    updateDOM(binding);
  }).catch(() => {
    if (binding.browserProbe === controller) binding.browserProbe = null;
  });
}

function mountApps(binding: Binding) {
  const root = binding.root.querySelector<HTMLElement>(".task-apps")!;
  root.hidden = false;
  binding.apps ??= mountTaskApps(root, binding.state.taskID, binding.taskCode, shared => {
    if (!current(binding)) return;
    binding.state.appShared = shared;
    binding.onSharedControlChange?.({appShared: shared});
    updateDOM(binding);
  });
  binding.apps.resume();
}

function setSurface(binding: Binding, surface: string, manual = true): void {
  if (!current(binding) || binding.state.remote) return;
  const {state} = binding;
  if (manual) state.modeManual = true;
  const changed = state.browserMode !== (surface === "browser") || state.appMode !== (surface === "apps");
  if (!changed) return;
  clearTargets(binding);
  state.browserMode = surface === "browser";
  state.appMode = surface === "apps";
  if (!state.appMode && binding.apps) {
    binding.root.querySelector<HTMLElement>(".task-apps")!.hidden = true;
    binding.apps.pause();
  }
  if (state.appMode || state.browserMode) {
    if (binding.stageFullscreen) setDesktopStageFullscreen(binding, false);
    pauseObservation(binding);
    cancelPendingInput(binding);
    if (binding.socket) closeStream(binding);
    if (state.appMode) {
      binding.browserHandle?.pause();
      setPopover(binding, "");
      mountApps(binding);
    } else if (binding.browserHandle) binding.browserHandle.resume();
    else mountBrowserTaskPanel(binding);
    if (state.popover) setPopover(binding, "");
    updateDOM(binding);
    schedule(binding);
  } else {
    binding.browserHandle?.pause();
    binding.retries = 0;
    binding.retryAt = 0;
    updateDOM(binding);
    void poll(binding, true);
  }
}

export function followTaskApp(taskID: string, id: string, openedAt: number, onTask: () => boolean): void {
  if (active && current(active) && active.state.taskID === taskID && active.state.appMode && !active.state.remote) {
    active.apps?.follow(id, openedAt, onTask);
  }
}

export function refreshVisibleTaskApps(taskID: string): void {
  if (active && current(active) && active.state.taskID === taskID && active.state.appMode) active.apps?.refresh();
}

export function syncDesktopPanelSharedControl(taskID: string, probe: SharedControlProbe): void {
  const state = states.get(taskID);
  if (active && current(active) && active.state.taskID === taskID) {
    applySharedControlProbe(active, probe);
    return;
  }
  if (state && !state.remote) {
    if (probe.appShared !== undefined) state.appShared = probe.appShared;
    if ("desktop" in probe && probe.desktop !== undefined) {
      state.probeDesktopKnown = true;
      state.probeDesktopActive = hasActiveDesktopTarget(probe.desktop);
    }
    if ("browser" in probe && probe.browser !== undefined) {
      state.browserKnown = true;
      state.browserActive = hasActiveBrowserTarget(probe.browser);
    }
  }
}

// The Task browser controls live in a lazy chunk; loading them only when the
// Owner switches the shared-control mode keeps the first-screen bundle flat.
// The returned dispose stops the frame polling and revokes its object URLs.
function mountBrowserTaskPanel(binding: Binding): void {
  const selector = binding.root.querySelector<HTMLElement>("#desktop-browser-target");
  const container = binding.root.querySelector<HTMLElement>("#desktop-browser-control");
  if (!selector || !container || binding.browserHandle) return;
  binding.browserProbe?.abort();
  binding.browserProbe = null;
  selector.dataset.mounted = "true";
  let cancelled = false;
  let paused = false;
  binding.browserHandle = {
    dispose: () => { cancelled = true; },
    pause: () => { paused = true; },
    resume: () => { paused = false; },
    release: () => false,
    granted: () => false,
    fullscreen: () => false,
  };
  void import("./browser_task_panel.js").then(module => {
    if (cancelled || !selector.isConnected || !container.isConnected) return;
    const handle = module.mountBrowserTaskPanel({
      container,
      selector,
      taskID: binding.state.taskID,
      readOnly: binding.state.remote,
      notify: binding.notify,
      onChange: () => updateDOM(binding),
      onStateChange: browser => {
        if (!current(binding)) return;
        binding.state.browserKnown = true;
        binding.state.browserActive = hasActiveBrowserTarget(browser);
        updateDOM(binding);
        binding.onSharedControlChange?.({browser});
      },
    });
    if (cancelled) { handle.dispose(); return; }
    if (paused) handle.pause();
    binding.browserHandle = {
      dispose: () => {
        handle.dispose();
        selector.dataset.mounted = "";
        selector.dataset.granted = "false";
        delete selector.dataset.status;
        delete selector.dataset.profile;
        updateDOM(binding);
      },
      pause: handle.pause,
      resume: handle.resume,
      release: handle.release,
      granted: handle.granted,
      fullscreen: handle.fullscreen,
    };
    updateDOM(binding);
  }).catch(error => {
    binding.browserHandle = null;
    selector.dataset.mounted = "";
    container.innerHTML = `<p class="desktop-empty" role="alert">浏览器控制面板加载失败：${escapeHTML(error instanceof Error ? error.message : String(error))}</p>`;
  });
}

function disposeBrowserPanel(binding: Binding): void {
  const handle = binding.browserHandle;
  binding.browserHandle = null;
  handle?.dispose();
  const selector = binding.root.querySelector<HTMLElement>("#desktop-browser-target");
  if (selector) {
    selector.dataset.mounted = "";
    selector.dataset.granted = "false";
    delete selector.dataset.status;
    delete selector.dataset.profile;
  }
}

export function bindDesktopPanel(
  detail: TaskDetail,
  notify: Notice,
  onSharedControlChange?: SharedControlChange,
  initialProbe?: SharedControlProbe | null,
): void {
  const root = document.querySelector<HTMLElement>("#desktop-tool");
  if (active?.root === root && active.state.taskID === detail.task.id && active.state.remote === Boolean(detail.task.read_only)) {
    if (onSharedControlChange) active.onSharedControlChange = onSharedControlChange;
    if (initialProbe) applySharedControlProbe(active, initialProbe);
    return;
  }
  stopDesktopPanel();
  if (!root || root.dataset.taskId !== detail.task.id) return;
  const state = stateFor(detail);
  state.remote = Boolean(detail.task.read_only);
  const binding: Binding = {root, state, taskCode: detail.task.code, notify, timer: 0, read: null, write: null, epoch: 0,
    removeVisibility: () => {}, inputGeneration: 0, chooserActive: false, inputKind: null, inputs: [], gesture: null, refreshWindows: false,
    touchPointers: new Map(), touchGesture: null,
    wheelQueue: {pendingX: 0, pendingY: 0, clientX: 0, clientY: 0, timer: 0}, scrollSpeedIndex: 1,
    mouseOpen: false, mouseDrag: null, mouseSuppressClick: false,
    pointerQueue: {x: 0, y: 0, timer: 0, dirty: false}, pointerDrag: null, pointerLocalAt: 0,
    mousePadPointers: new Map(), mousePadGesture: null,
    viewID: randomID(), socket: null, socketKey: "", socketGeneration: 0, changes: false, socketReady: false, socketTimer: 0,
    retries: 0, retryAt: 0, retryKey: "", sequence: 0, displayed: 0, decoders: new Map(), blobURLs: new Set(),
    captureBudgetMS: initialCaptureBudgetMS, imageURL: "", lastFrameAt: 0, lastStatusAt: 0, decodePending: 0, pendingText: null, removeLayout: () => {},
    previewWidth: 0, previewHeight: 0, stageFullscreen: false, removePopover: () => {}, browserHandle: null, browserProbe: null,
    onSharedControlChange, listeners: []};
  active = binding;
  root.querySelectorAll<HTMLInputElement | HTMLButtonElement | HTMLTextAreaElement>(
    ".desktop-picker button, .desktop-picker select, .desktop-picture-bar button, .desktop-picture-bar input, .desktop-input-bar button, .desktop-input-bar textarea, .desktop-mouse button, .desktop-mouse input",
  ).forEach(control => { control.disabled = state.remote; });
  if (state.remote) {
    root.querySelectorAll<HTMLButtonElement>(".desktop-header-controls button").forEach(button => { button.disabled = true; });
    return;
  }
  root.querySelectorAll<HTMLButtonElement>("[data-desktop-popover]").forEach(button => { button.disabled = false; });
  bindPopovers(binding);
  root.querySelectorAll<HTMLButtonElement>("[data-desktop-surface]").forEach(button => listen(binding, button, "click", () => {
    setSurface(binding, button.dataset.desktopSurface || "display");
  }));
  const changeTarget = root.querySelector<HTMLButtonElement>("#desktop-change-target")!;
  listen(binding, changeTarget, "click", () => {
    binding.changingTarget = !binding.changingTarget;
    if (binding.changingTarget) void loadTargets(binding);
    else clearTargets(binding);
    updateDOM(binding);
    if (binding.changingTarget) {
      root.querySelector<HTMLElement>(state.windowsLoaded ? "#desktop-window" : "#desktop-display-target")!.focus({preventScroll: true});
    }
  });
  listen(binding, root.querySelector("#desktop-display-target"), "keydown", event => {
    if (event.key !== "Escape" || !binding.changingTarget) return;
    event.stopPropagation();
    binding.changingTarget = false;
    clearTargets(binding);
    updateDOM(binding);
    changeTarget.focus({preventScroll: true});
  });
  const layout = () => {
    if (state.popover === "keys" && !root.querySelector("#desktop-more-keys")?.getClientRects().length) setPopover(binding, "");
    layoutPreview(binding);
    constrainMouseControl(binding);
  };
  const observer = typeof ResizeObserver === "undefined" ? null : new ResizeObserver(layout);
  const viewport = root.querySelector<HTMLElement>("#desktop-viewport")!;
  observer?.observe(viewport);
  listen(binding, window, "resize", layout);
  root.querySelectorAll("details").forEach(node => listen(binding, node, "toggle", layout));
  binding.removeLayout = () => {
    observer?.disconnect();
    if (binding.stageFullscreen) {
      binding.stageFullscreen = false;
      syncDesktopStageFullscreenUI(binding);
    }
  };
  listen(binding, root.querySelector("#desktop-fit"), "click", () => setZoom(binding, 1));
  listen(binding, root.querySelector("#desktop-zoom"), "input", event => setZoom(binding, Number((event.target as HTMLInputElement).value) / 100));
  const mouseControl = root.querySelector<HTMLElement>("#desktop-mouse");
  const mouseBall = root.querySelector<HTMLButtonElement>("#desktop-mouse-ball");
  listen(binding, mouseBall, "click", () => {
    if (binding.mouseSuppressClick) {
      binding.mouseSuppressClick = false;
      return;
    }
    binding.mouseOpen = !binding.mouseOpen;
    if (!binding.mouseOpen) {
      flushWheel(binding, true);
    } else {
      ensurePointer(binding);
    }
    updateDOM(binding);
  });
  listen(binding, mouseBall, "pointerdown", event => {
    const observation = root.querySelector<HTMLElement>(".desktop-observation");
    const ballBounds = mouseBall?.getBoundingClientRect();
    const bounds = observation?.getBoundingClientRect();
    if (!mouseControl || !mouseBall || !ballBounds || !bounds) return;
    binding.mouseDrag = {
      pointerID: event.pointerId,
      startX: event.clientX,
      startY: event.clientY,
      originLeft: layoutPixels(ballBounds.left - bounds.left),
      originTop: layoutPixels(ballBounds.top - bounds.top),
      moved: false,
    };
    binding.mouseSuppressClick = false;
    mouseBall.setPointerCapture(event.pointerId);
  });
  listen(binding, mouseBall, "pointermove", event => {
    const drag = binding.mouseDrag;
    const observation = root.querySelector<HTMLElement>(".desktop-observation");
    if (!drag || drag.pointerID !== event.pointerId || !mouseControl || !observation) return;
    const deltaX = layoutPixels(event.clientX - drag.startX);
    const deltaY = layoutPixels(event.clientY - drag.startY);
    if (!drag.moved && Math.hypot(deltaX, deltaY) < 5) return;
    drag.moved = true;
    binding.mouseSuppressClick = true;
    const bounds = layoutRect(observation);
    mouseControl.style.left = `${drag.originLeft + deltaX}px`;
    mouseControl.style.top = `${drag.originTop + deltaY}px`;
    constrainMouseControl(binding);
    event.preventDefault();
  });
  listen(binding, mouseBall, "pointerup", event => {
    if (binding.mouseDrag?.pointerID !== event.pointerId) return;
    const moved = binding.mouseDrag.moved;
    binding.mouseDrag = null;
    if (mouseBall?.hasPointerCapture(event.pointerId)) mouseBall.releasePointerCapture(event.pointerId);
    if (moved) event.preventDefault();
  });
  listen(binding, mouseBall, "pointercancel", event => {
    if (binding.mouseDrag?.pointerID !== event.pointerId) return;
    binding.mouseDrag = null;
    binding.mouseSuppressClick = false;
    constrainMouseControl(binding);
  });
  const pointerPad = root.querySelector<HTMLElement>("#desktop-pointer-pad");
  const clickPointer = (button: "left" | "right") => {
    ensurePointer(binding);
    if (pointerReady(binding) && inputAllowed(state, "click")) {
      performInput(binding, "click", {x: state.pointerX, y: state.pointerY, button}, state.observation?.id);
    }
  };
  listen(binding, pointerPad, "pointerdown", event => {
    if (!ensurePointer(binding) || !inputAllowed(state, "move")) return;
    cancelGesture(binding);
    pauseObservation(binding);
    pointerPad?.setPointerCapture(event.pointerId);
    pointerPad?.classList.toggle("dragging", true);
    binding.mousePadPointers.set(event.pointerId, {x: event.clientX, y: event.clientY});
    if (binding.mousePadPointers.size === 1) {
      binding.pointerDrag = {
        pointerID: event.pointerId, startX: event.clientX, startY: event.clientY,
        lastX: event.clientX, lastY: event.clientY, startedAt: Date.now(), moved: false,
      };
    } else if (binding.mousePadPointers.size === 2) {
      binding.pointerDrag = null;
      const geometry = pinchGeometry(binding.mousePadPointers);
      if (geometry) binding.mousePadGesture = {
        pointers: binding.mousePadPointers,
        startPointers: new Map(binding.mousePadPointers),
        initialCenterX: geometry.centerX,
        initialCenterY: geometry.centerY,
        initialDistance: geometry.distance,
        initialZoom: state.zoom,
        initialObservationID: state.observation?.id || "",
        startedAt: Date.now(),
        lastCenterX: geometry.centerX,
        lastCenterY: geometry.centerY,
        lastScrollCenterX: geometry.centerX,
        lastScrollCenterY: geometry.centerY,
        mode: "pending",
        moved: false,
        classifyTimer: 0,
      };
    }
    event.preventDefault();
  });
  listen(binding, pointerPad, "pointermove", event => {
    if (!binding.mousePadPointers.has(event.pointerId)) return;
    binding.mousePadPointers.set(event.pointerId, {x: event.clientX, y: event.clientY});
    const gesture = binding.mousePadGesture;
    const observation = state.observation;
    const image = root.querySelector<HTMLImageElement>("#desktop-image");
    const bounds = image?.getBoundingClientRect();
    if (gesture) {
      const start = gesture.startPointers.get(event.pointerId);
      if (start && Math.hypot(event.clientX - start.x, event.clientY - start.y) > 8) gesture.moved = true;
      const geometry = pinchGeometry(binding.mousePadPointers);
      if (!geometry) return;
      event.preventDefault();
      classifyMousePadGesture(binding, gesture);
      if (gesture.mode === "pending" && gesture.moved && !gesture.classifyTimer) {
        gesture.classifyTimer = window.setTimeout(() => {
          gesture.classifyTimer = 0;
          if (binding.mousePadGesture === gesture) classifyMousePadGesture(binding, gesture, true);
        }, touchSettleMS);
      }
      if (gesture.mode === "pinch") {
        applyZoomAt(binding, gesture.initialZoom * geometry.distance / gesture.initialDistance,
          pointerClientPoint(binding) || undefined);
      } else if (gesture.mode === "scroll") {
        const point = pointerClientPoint(binding);
        if (point) queueWheel(binding, (gesture.lastScrollCenterX - geometry.centerX) * touchScrollScale,
          (gesture.lastScrollCenterY - geometry.centerY) * touchScrollScale, point.clientX, point.clientY);
        gesture.lastScrollCenterX = geometry.centerX;
        gesture.lastScrollCenterY = geometry.centerY;
      }
      return;
    }
    const drag = binding.pointerDrag;
    if (!drag || drag.pointerID !== event.pointerId || !observation || !bounds || bounds.width <= 0 || bounds.height <= 0) return;
    event.preventDefault();
    if (!drag.moved && Math.hypot(event.clientX - drag.startX, event.clientY - drag.startY) < 6) return;
    drag.moved = true;
    const deltaX = (event.clientX - drag.lastX) / bounds.width * observation.width * pointerMoveScale;
    const deltaY = (event.clientY - drag.lastY) / bounds.height * observation.height * pointerMoveScale;
    setVirtualPointer(binding, state.pointerX + deltaX, state.pointerY + deltaY);
    queuePointerMove(binding, state.pointerX, state.pointerY);
    drag.lastX = event.clientX;
    drag.lastY = event.clientY;
  });
  listen(binding, pointerPad, "pointerup", event => {
    if (!binding.mousePadPointers.has(event.pointerId)) return;
    binding.mousePadPointers.set(event.pointerId, {x: event.clientX, y: event.clientY});
    const gesture = binding.mousePadGesture;
    if (gesture) {
      classifyMousePadGesture(binding, gesture, true);
      if (pointerPad?.hasPointerCapture(event.pointerId)) pointerPad.releasePointerCapture(event.pointerId);
      binding.mousePadPointers.delete(event.pointerId);
      event.preventDefault();
      if (binding.mousePadPointers.size > 0) return;
      if (gesture.classifyTimer) window.clearTimeout(gesture.classifyTimer);
      binding.mousePadGesture = null;
      pointerPad?.classList.toggle("dragging", false);
      if (gesture.mode === "pending" && !gesture.moved && Date.now() - gesture.startedAt <= 500) {
        clickPointer("right");
      } else if (gesture.mode === "scroll") {
        flushWheel(binding, true);
      }
      schedule(binding);
      return;
    }
    const drag = binding.pointerDrag;
    if (!drag || drag.pointerID !== event.pointerId) return;
    const observation = state.observation;
    const image = root.querySelector<HTMLImageElement>("#desktop-image");
    const bounds = image?.getBoundingClientRect();
    if (drag.moved && observation && bounds && bounds.width > 0 && bounds.height > 0) {
      setVirtualPointer(binding,
        state.pointerX + (event.clientX - drag.lastX) / bounds.width * observation.width * pointerMoveScale,
        state.pointerY + (event.clientY - drag.lastY) / bounds.height * observation.height * pointerMoveScale);
      queuePointerMove(binding, state.pointerX, state.pointerY, true);
    }
    const tapped = !drag.moved && Date.now() - drag.startedAt <= 350;
    if (tapped) clickPointer("left");
    binding.pointerDrag = null;
    binding.mousePadPointers.delete(event.pointerId);
    pointerPad?.classList.toggle("dragging", false);
    if (pointerPad?.hasPointerCapture(event.pointerId)) pointerPad.releasePointerCapture(event.pointerId);
    event.preventDefault();
  });
  listen(binding, pointerPad, "pointercancel", event => {
    if (!binding.mousePadPointers.has(event.pointerId)) return;
    cancelMousePadGesture(binding);
    pointerPad?.classList.toggle("dragging", false);
  });
  const mouseButton = (selector: string, button: "left" | "right") =>
    listen(binding, root.querySelector(selector), "click", () => clickPointer(button));
  mouseButton("#desktop-mouse-left", "left");
  mouseButton("#desktop-mouse-right", "right");
  listen(binding, root.querySelector("#desktop-mouse-opacity"), "input", event => {
    state.mouseOpacity = Math.max(minMouseOpacity,
      Math.min(maxMouseOpacity, Number((event.target as HTMLInputElement).value) || defaultMouseOpacity));
    updateDOM(binding);
  });
  listen(binding, root.querySelector("#desktop-wheel-speed"), "click", () => {
    binding.scrollSpeedIndex = (binding.scrollSpeedIndex + 1) % wheelSpeeds.length;
    updateDOM(binding);
  });
  const wheelButton = (selector: string, deltaY: number) => listen(binding, root.querySelector(selector), "click", () => {
    const point = pointerClientPoint(binding);
    const speed = wheelSpeeds[binding.scrollSpeedIndex];
    if (point) queueWheel(binding, 0, deltaY * speed, point.clientX, point.clientY, true);
  });
  wheelButton("#desktop-wheel-up", -120);
  wheelButton("#desktop-wheel-down", 120);
  listen(binding, root.querySelector("#desktop-fullscreen"), "pointerdown", event => {
    event.stopPropagation();
  });
  listen(binding, root.querySelector("#desktop-fullscreen"), "click", event => {
    event.stopPropagation();
    setDesktopStageFullscreen(binding, !binding.stageFullscreen);
  });
  root.querySelectorAll<HTMLButtonElement>("[data-desktop-video]").forEach(button => listen(binding, button, "click", () => {
    const mode = button.dataset.desktopVideo;
    if (mode !== "auto" && mode !== "quality" && mode !== "bandwidth") return;
    state.videoMode = mode;
    state.adaptive = {level: 1, slow: 0, fast: 0};
    updateDOM(binding);
    if (!binding.socket) void poll(binding);
  }));
  const chooser = root.querySelector<HTMLSelectElement>("#desktop-window")!;
  const beginChoosing = () => { if (!chooser.disabled) { state.modeManual = true; binding.chooserActive = true; } };
  listen(binding, chooser, "pointerdown", beginChoosing);
  listen(binding, chooser, "focus", beginChoosing);
  listen(binding, chooser, "blur", () => { binding.chooserActive = false; updateDOM(binding); });
  listen(binding, root.querySelector("#desktop-window"), "change", event => {
    const value = (event.target as HTMLSelectElement).value;
    try {
      const choice = JSON.parse(value) as {kind: string; id: string};
      if (choice.kind === "window" && state.windows.some(item => item.id === choice.id)) {
        state.windowID = choice.id;
        state.targetKind = "window";
      } else if (choice.kind === "desktop" && state.targets?.desktops.some(item => item.id === choice.id)) {
        state.desktopID = choice.id;
        state.targetKind = "desktop";
      }
    } catch { state.targetKind = "new-desktop"; }
    updateDOM(binding);
  });
  listen(binding, root.querySelector("#desktop-monitor"), "change", event => {
    const id = (event.target as HTMLSelectElement).value;
    if (state.targets?.monitors.some(item => item.id === id)) state.monitorID = id;
  });
  listen(binding, root.querySelector("#desktop-refresh"), "click", () => {
    if (!state.denied) void loadTargets(binding, true);
    state.denied = false;
    void poll(binding, true);
  });
  listen(binding, root.querySelector("#desktop-share"), "click", () => shareTarget(binding));
  listen(binding, root.querySelector("#desktop-new-desktop"), "click", () => shareTarget(binding, true));
  listen(binding, root.querySelector("#desktop-stop"), "click", () => {
    // In browser mode the header stop closes the browser sharing switch,
    // mirroring the shared-desktop stop button.
    if (state.appMode) return;
    if (state.browserMode) {
      binding.browserHandle?.release();
      setPopover(binding, "");
      return;
    }
    const session = state.status?.session;
    if (session) {
      setPopover(binding, "");
      void mutate(binding, "/stop", {session_id: session.id}, "正在停止共享...", true);
    }
  });
  listen(binding, root.querySelector("#desktop-elements"), "click", event => {
    const button = event.target instanceof Element ? event.target.closest<HTMLElement>("[data-desktop-element]") : null;
    if (button) chooseElement(binding, button.dataset.desktopElement || "");
  });
  listen(binding, root.querySelector("#desktop-image"), "error", () => {
    if (!current(binding)) return;
    root.querySelector<HTMLElement>("#desktop-preview")!.hidden = true;
    const message = root.querySelector<HTMLElement>("#desktop-capture-status")!;
    message.textContent = "窗口截图无法显示";
    message.hidden = false;
  });
  bindInput(binding);
  const visibility = () => {
    window.clearTimeout(binding.timer);
    if (document.hidden) {
      clearTargets(binding);
      pauseObservation(binding);
      if (binding.write) {
        state.actionError = "页面已隐藏，上一项操作结果未确认，请检查目标状态";
        state.error = state.actionError;
        if (binding.pendingText !== null) state.inputDraft = binding.pendingText + state.inputDraft;
      }
      binding.pendingText = null;
      binding.inputKind = null;
      binding.write?.abort();
      binding.write = null;
      state.busy = "";
      binding.lastStatusAt = 0;
      closeStream(binding);
      state.observation = null;
      state.observedAt = 0;
      updateDOM(binding);
    }
    if (!document.hidden && current(binding)) {
      if ((!state.appMode && !state.browserMode) || foreground(state)) void poll(binding);
    }
  };
  listen(binding, document, "visibilitychange", visibility);
  if (initialProbe) applySharedControlProbe(binding, initialProbe);
  if (state.appMode) mountApps(binding);
  else if (state.browserMode) mountBrowserTaskPanel(binding);
  updateDOM(binding);
  if ((!state.appMode && !state.browserMode) || !state.status) void poll(binding, !state.appMode && !state.browserMode);
  else schedule(binding);
  if (!state.browserMode && (!initialProbe || initialProbe.browser === undefined)) {
    probeBrowserSharedControl(binding);
  }
}

export function stopDesktopPanel(): void {
  const binding = active;
  active = null;
  if (!binding) return;
  binding.browserProbe?.abort();
  binding.browserProbe = null;
  clearTargets(binding);
  // A read-only remount can reuse the same root without running updateDOM.
  for (const selector of ["#desktop-window", "#desktop-monitor"]) {
    const menu = binding.root.querySelector<HTMLSelectElement>(selector);
    if (menu) {
      menu.innerHTML = "";
      delete menu.dataset.options;
    }
  }
  binding.apps?.dispose();
  disposeBrowserPanel(binding);
  for (const remove of binding.listeners.splice(0)) remove();
  window.clearTimeout(binding.timer);
  binding.removeVisibility();
  binding.removeLayout();
  binding.removePopover();
  binding.read?.abort();
  binding.write?.abort();
  closeStream(binding);
  binding.pointerLocalAt = 0;
  binding.mouseOpen = false;
  binding.mouseDrag = null;
  binding.mouseSuppressClick = false;
  // Captures and element contents are transient, never browser storage or logs.
  binding.state.observation = null;
  binding.state.loading = false;
  binding.state.busy = "";
}

export function refreshDesktopPanel(
  detail: TaskDetail,
  notify: Notice,
  onSharedControlChange?: SharedControlChange,
  initialProbe?: SharedControlProbe | null,
): boolean {
  const root = document.querySelector<HTMLElement>("#desktop-tool");
  if (!root || root.dataset.taskId !== detail.task.id) return false;
  if (active?.root === root && active.state.remote === Boolean(detail.task.read_only)) {
    if (onSharedControlChange) active.onSharedControlChange = onSharedControlChange;
    if (initialProbe) applySharedControlProbe(active, initialProbe);
    return false;
  }
  if (!root.parentElement) return false;
  stopDesktopPanel();
  stateFor(detail).remote = Boolean(detail.task.read_only);
  const container = document.createElement("div");
  container.innerHTML = renderDesktopPanel(detail);
  const next = container.firstElementChild!;
  root.replaceWith(next);
  bindDesktopPanel(detail, notify, onSharedControlChange, initialProbe);
  return true;
}
