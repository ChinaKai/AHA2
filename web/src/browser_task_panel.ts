import {layoutPixels, layoutRect, layoutViewportHeight} from "./ui_helpers.js";
// Profile controls and the preview have separate repaint lifetimes.
import {browserNames, installedBrowsers, displayLabel} from "./browser_kinds.js";
import {api} from "./api.js";
import {currentLocale, t, tr} from "./i18n.js";
import {icon} from "./icons.js";
import type {BrowserBookmark, BrowserHostView, BrowserPageAction, BrowserProfile, BrowserSession, BrowserTab, BrowserTaskGrant, TaskBrowserState} from "./types.js";

type Notice = (type: "error" | "notice", message: string) => void;

export interface BrowserTaskPanelOptions {
  // Main-panel control surface: tab strip, address bar, bookmark bar, preview.
  container: HTMLElement;
  // Inline profile picker and sharing controls.
  selector?: HTMLElement | null;
  taskID: string;
  readOnly?: boolean;
  notify: Notice;
  onChange: () => void;
  onStateChange?: (browser: Pick<TaskBrowserState, "grants" | "session">) => void;
}

export interface BrowserTaskPanelHandle {
  // Counts only. Never expose typed content or key names in diagnostics.
  inputBacklog: () => {queued: number; http: number; unconfirmed: number};
  dispose: () => void;
  pause: () => void;
  resume: () => void;
  // Returns true when a live grant existed and a release has started.
  release: () => boolean;
  granted: () => boolean;
  fullscreen: () => boolean;
}

interface PanelState {
  profiles: BrowserProfile[];
  host: BrowserHostView | null;
  grant: BrowserTaskGrant | null;
  tabs: BrowserTab[];
  tabsError: string;
  bookmarks: BrowserBookmark[];
  profileID: string;
  selectedTabID: string;
  loading: boolean;
  binding: boolean;
  bookmarksLoading: boolean;
  bookmarksLoaded: boolean;
  bookmarksError: string;
  bookmarksMenu: "" | "all" | "folder";
  bookmarksMenuFolder: string;
  // Folder labels whose bar chips are currently hidden by the overflow
  // measure. The "更多" menu lists these folders instead of every folder.
  bookmarkBarHiddenFolders: string[];
  inUseProfileID: string;
  supportsWindows: boolean;
  autoOpenEnabled: boolean;
  autoOpenProfileID: string;
  autoOpenSaving: boolean;
  urlDraft: string;
  error: string;
  frameError: string;
  frameLive: boolean;
  pendingStartPageGrantID: string;
  // Owner page control. Read-only is the default: input is only forwarded after
  // the explicit toggle, and the mode is dropped on lease/tab/host changes.
  controlMode: boolean;
  controlNotice: string;
  // CSS viewport captured with the currently displayed frame; 0 means unknown
  // and the mapper falls back to the image's own pixel size.
  frameViewportWidth: number;
  frameViewportHeight: number;
  stageFullscreen: boolean;
}

// Where Escape/close should put focus back. The menu and bar are rebuilt on
// every paint, so remember the trigger by role/label instead of by element.
type BookmarkMenuReturnFocus = {kind: "more"} | {kind: "folder"; folder: string};

// 300ms keeps the preview at ~3.3 fps; an unchanged page backs off to ~0.8 fps
// instead of re-encoding identical JPEGs forever.
export const BROWSER_FRAME_MIN_DELAY_MS = 300;
export const BROWSER_FRAME_MAX_DELAY_MS = 1200;
// The tab strip follows the real browser: new, closed and switched pages are
// re-read on a timer while the panel is open, independent of the frame stream.
// 3s is the middle of the 2-5s range the owner asked for.
export const BROWSER_STATE_SYNC_MS = 3000;
// A folder menu closes by itself once the pointer leaves the chip and the
// popover. The timer is short: it only bridges the few pixels between the two
// regions while the pointer crosses from one into the other.
export const BOOKMARK_MENU_HOVER_CLOSE_MS = 180;
// The chip and popover are separated by the bar's padding; pad the hover zone
// so crossing that gap never counts as leaving.
const BOOKMARK_MENU_HOVER_PAD = 8;
const httpStatusForbidden = 403;
const httpStatusNotFound = 404;
const httpStatusConflict = 409;
const httpStatusGone = 410;
const httpStatusServiceUnavailable = 503;
const browserHostUnavailableCode = "browser_host_unavailable";
const browserTabNotActiveCode = "browser_tab_not_active";
const searchEngine = "https://www.bing.com/search";
// The browser host serves this page inside Chromium without fetching the
// Owner Web origin. Keep it in sync with START_PAGE_URL in browser-host/tabs.mjs.
const BROWSER_START_PAGE_URL = "https://aha2.invalid/browser-newtab";

// Comparing a small sample is enough to tell unchanged previews apart without
// decoding the JPEG or keeping the full previous frame in memory.
export function browserFrameSignature(bytes: Uint8Array): string {
  if (!bytes.length) return "0";
  const middle = Math.floor(bytes.length / 2);
  return [
    bytes.length,
    bytes[0], bytes[1],
    bytes[middle - 1] ?? 0, bytes[middle] ?? 0,
    bytes[bytes.length - 2] ?? 0, bytes[bytes.length - 1] ?? 0,
  ].join(":");
}

export function nextBrowserFrameDelay(previous: string, current: string, delay: number): number {
  const bounded = Math.max(BROWSER_FRAME_MIN_DELAY_MS, Math.min(BROWSER_FRAME_MAX_DELAY_MS, delay));
  if (!previous) return BROWSER_FRAME_MIN_DELAY_MS;
  if (previous === current) return Math.min(BROWSER_FRAME_MAX_DELAY_MS, Math.round(bounded * 1.7));
  return BROWSER_FRAME_MIN_DELAY_MS;
}

// --- Owner control: viewport mapping, keyboard and text shaping ------------
//
// The preview is an <img> with object-fit: contain, so the page image is
// centered inside the stage and may be letterboxed. A click is mapped through
// the image's own natural pixel size and the CSS viewport captured with that
// frame: both are ratios, so a device scale factor never has to be known.

export const BROWSER_CONTROL_CLICK_DELAY_MS = 300;
export const BROWSER_CONTROL_MAX_TEXT_BYTES = 4096;
export const BROWSER_CONTROL_MAX_PASTE_BYTES = 16 * 1024;
export const BROWSER_CONTROL_MAX_QUEUE = 64;
export const BROWSER_CONTROL_MAX_SCROLL = 4000;

export interface BrowserDisplayRect {
  left: number;
  top: number;
  width: number;
  height: number;
}

export interface BrowserPoint {
  x: number;
  y: number;
}

const browserUTF8 = new TextEncoder();

export function browserTextByteLength(text: string): number {
  return browserUTF8.encode(String(text || "")).length;
}

// browserViewportPoint returns the page coordinate under a client point, or
// null when the point cannot be mapped safely: outside the displayed image
// (the letterbox bars), or the frame has no valid CSS viewport. A missing
// viewport is fail-closed: image pixels are not a substitute because a device
// scale factor would silently shift the click inside the viewport.
export const BROWSER_VIEWPORT_WAITING_NOTICE = "画面尺寸未知，坐标输入已暂停；请等待下一帧画面";

export function browserViewportPoint(
  clientX: number,
  clientY: number,
  rect: BrowserDisplayRect,
  imageWidth: number,
  imageHeight: number,
  viewportWidth: number,
  viewportHeight: number,
): BrowserPoint | null {
  if (!rect || !(rect.width > 0) || !(rect.height > 0) || !(imageWidth > 0) || !(imageHeight > 0)) return null;
  if (!(viewportWidth > 0) || !(viewportHeight > 0)) return null;
  const scale = Math.min(rect.width / imageWidth, rect.height / imageHeight);
  if (!Number.isFinite(scale) || scale <= 0) return null;
  const contentWidth = imageWidth * scale;
  const contentHeight = imageHeight * scale;
  const left = rect.left + (rect.width - contentWidth) / 2;
  const top = rect.top + (rect.height - contentHeight) / 2;
  if (clientX < left || clientX > left + contentWidth || clientY < top || clientY > top + contentHeight) return null;
  const x = Math.floor(((clientX - left) / contentWidth) * viewportWidth);
  const y = Math.floor(((clientY - top) / contentHeight) * viewportHeight);
  return {
    x: Math.max(0, Math.min(viewportWidth - 1, x)),
    y: Math.max(0, Math.min(viewportHeight - 1, y)),
  };
}

export type BrowserKeyCommand = {kind: "key"; keys: string[]} | {kind: "text"; text: string};

export interface BrowserKeyEventLike {
  key?: string;
  ctrlKey?: boolean;
  altKey?: boolean;
  shiftKey?: boolean;
  metaKey?: boolean;
  isComposing?: boolean;
}

// browserKeyCommand turns a Web keyboard event into the host's closed key/text
// vocabulary. Printable input becomes text (so IME and layout-produced
// characters survive); navigation keys and real combinations become keys.
// Meta/Win is deliberately never forwarded: on the host it is an OS-level
// modifier (Win+L locks the machine), not a page shortcut.
export function browserKeyCommand(event: BrowserKeyEventLike | null | undefined): BrowserKeyCommand | null {
  if (!event || event.isComposing) return null;
  const key = String(event.key || "");
  if (!key) return null;
  const ignored = new Set([
    "Control", "Shift", "Alt", "Meta", "AltGraph", "CapsLock", "NumLock", "ScrollLock",
    "OS", "Dead", "Unidentified", "Process", "Compose", "Super",
  ]);
  if (ignored.has(key)) return null;
  const ctrl = Boolean(event.ctrlKey);
  const alt = Boolean(event.altKey);
  const shift = Boolean(event.shiftKey);
  const meta = Boolean(event.metaKey);
  if (meta) return null;
  const names: Record<string, string> = {
    Enter: "Enter", Escape: "Escape", Tab: "Tab", Backspace: "Backspace", Delete: "Delete",
    Insert: "Insert", ArrowLeft: "ArrowLeft", ArrowRight: "ArrowRight",
    ArrowUp: "ArrowUp", ArrowDown: "ArrowDown", Home: "Home", End: "End",
    PageUp: "PageUp", PageDown: "PageDown", " ": "Space", ContextMenu: "ContextMenu",
  };
  const functionKey = /^F([1-9]|1[0-2])$/.test(key) ? key : "";
  const singleCharacter = [...key].length === 1;
  const printable = singleCharacter && key !== " " && /^[!-~]$/.test(key);
  if (ctrl || alt) {
    if (ctrl && alt && key === "Delete") return null; // OS secure attention
    let base = names[key] || functionKey;
    if (!base && printable) base = key;
    if (!base && singleCharacter && /^[a-z0-9]$/i.test(key)) base = key;
    if (!base) return null;
    // A letter combination is case-insensitive; Shift is its own modifier.
    if (/^[A-Z]$/.test(base)) base = base.toLowerCase();
    const keys = [
      ...(ctrl ? ["Control"] : []), ...(alt ? ["Alt"] : []),
      ...(shift ? ["Shift"] : []), base,
    ];
    if (keys.length > 4) return null;
    return {kind: "key", keys};
  }
  if (key === " " || printable || (singleCharacter && key !== "\u007f" && !names[key])) {
    // Shift already shaped event.key into the final character (e.g. "A", "?").
    return {kind: "text", text: key};
  }
  const special = names[key] || functionKey;
  if (!special) return null;
  return {kind: "key", keys: shift ? ["Shift", special] : [special]};
}

// splitBrowserText cuts text on UTF-8 byte boundaries, never splitting a
// code point, so one action stays inside the host's 4096-byte text budget.
export function splitBrowserText(text: string, maxBytes = BROWSER_CONTROL_MAX_TEXT_BYTES): string[] {
  const chunks: string[] = [];
  let current = "";
  let size = 0;
  for (const character of String(text || "")) {
    const bytes = browserUTF8.encode(character).length;
    if (current && size + bytes > maxBytes) {
      chunks.push(current);
      current = "";
      size = 0;
    }
    current += character;
    size += bytes;
  }
  if (current) chunks.push(current);
  return chunks;
}

// browserTextActions turns free text into ordered host actions. A newline is a
// real Enter press; everything else is chunked text typed at the page's focus.
export function browserTextActions(text: string, maxBytes = BROWSER_CONTROL_MAX_TEXT_BYTES): BrowserPageAction[] {
  const value = String(text || "").replace(/\r\n?/g, "\n");
  if (!value) return [];
  const actions: BrowserPageAction[] = [];
  value.split("\n").forEach((line, index) => {
    if (index > 0) actions.push({kind: "key", keys: ["Enter"]});
    for (const chunk of splitBrowserText(line, maxBytes)) actions.push({kind: "text", text: chunk});
  });
  return actions;
}

export function browserScrollStep(value: number, max = BROWSER_CONTROL_MAX_SCROLL): number {
  if (!Number.isFinite(value)) return 0;
  return Math.max(-max, Math.min(max, Math.trunc(value)));
}

// Edge's address bar doubles as a search box. A plain word becomes a search;
// a host-like token gets https://; only http(s) reaches the host API.
export function browserAddressTarget(raw: string): string {
  const value = String(raw || "").trim();
  if (!value) return "";
  try {
    const parsed = new URL(value);
    if (parsed.protocol === "http:" || parsed.protocol === "https:") return parsed.toString();
  } catch {
    // Not an absolute URL; fall through to host-like/search handling.
  }
  if (!/\s/.test(value) && /^[^\s/:]+\.[^\s/:]+/.test(value)) {
    try {
      const parsed = new URL(`https://${value}`);
      if (parsed.protocol === "https:" && parsed.hostname.includes(".")) return parsed.toString();
    } catch {
      // Fall through to search.
    }
  }
  return `${searchEngine}?q=${encodeURIComponent(value)}`;
}

function escapeHTML(value: unknown): string {
  return String(value ?? "")
    .replaceAll("&", "&amp;").replaceAll("<", "&lt;").replaceAll(">", "&gt;")
    .replaceAll('"', "&quot;").replaceAll("'", "&#039;");
}

function stateLabel(state: string): string {
  if (currentLocale() === "en-US") return state.replaceAll("_", " ");
  return {
    idle: "未初始化", starting: "启动中", ready: "可用", auth_required: "等待登录",
    busy: "使用中", closed: "已关闭", error: "异常",
  }[state] || state;
}

function profileOptions(profiles: BrowserProfile[], selectedID: string): string {
  if (!profiles.length) return `<option value="">${windowText("还没有 Profile，请先到资源页创建", "Create a profile in Resources first")}</option>`;
  return profiles.map(profile => {
    const state = profile.session && profile.session.state !== "closed" ? profile.session.state : profile.state;
    return `<option value="${escapeHTML(profile.id)}" ${profile.id === selectedID ? "selected" : ""}>${escapeHTML(profile.name)} · ${escapeHTML(stateLabel(state))}</option>`;
  }).join("");
}

// Keep the picker copy in the lazy browser panel.
const windowText = (zh: string, en: string) => currentLocale() === "en-US" ? en : zh;

export function browserGrantRequest(profileID: string, sharedWindow = false) {
  const capabilities = ["open_tab", "navigate", "snapshot", "interact", "files", "cookies"];
  return sharedWindow
    ? {profile_id: profileID, shared_window: true, capabilities}
    : {profile_id: profileID, capabilities};
}

function statusText(state: PanelState, session: BrowserSession | null): string {
  if (state.error) return state.error;
  if (state.loading && !state.host) return windowText("正在读取浏览器状态…", "Reading browser status…");
  if (state.host && !state.host.available) {
    if (state.host.code === "browser_host_starting") return windowText("浏览器宿主正在启动，请稍候…", "Starting the browser host…");
    return `${windowText("浏览器宿主不可用：", "Browser host unavailable. ")}${state.host.error || state.host.code || windowText("请查看 AHA2 启动日志", "Check the AHA2 startup log.")}`;
  }
  if (state.host && !installedBrowsers(state.host).length) return windowText("宿主未检测到支持的浏览器", "No supported browser detected on the host.");
  if (!state.profiles.length) return windowText("还没有浏览器 Profile，请先到资源页创建", "Create a browser profile in Resources first");
  const selected = state.profiles.find(profile => profile.id === state.profileID);
  if (!state.grant && state.host?.available && selected && !installedBrowsers(state.host).includes(selected.browser_kind)) {
    const name = browserNames[selected.browser_kind];
    return windowText(`该 Profile 需要 ${name}，请在宿主安装后刷新`, `This profile requires ${name}. Install it on the host and refresh.`);
  }
  if (state.grant) {
    const reachable = session?.host_reachable === false ? " · 宿主不可达" : "";
    const error = session?.error ? `：${session.error}` : "";
    if (state.grant.shared_window) return `${windowText("分窗共享中 · 仅控制本任务窗口，共用此 Profile 的登录状态与 Cookie", "Sharing · This task controls its window and shares this profile’s sign-in state and cookies")}${reachable}${error}`;
    return `${windowText("浏览器共享已开启 · 会话", "Sharing · Session")} ${stateLabel(session?.state || "ready")}${reachable}${error}${displayLabel(state.host, state.profileID) ? " · " + displayLabel(state.host, state.profileID) : ""}`;
  }
  if (state.inUseProfileID && state.inUseProfileID === state.profileID) {
    return windowText("该浏览器正由其他 Task 使用；请在对应 Task 关闭共享后再开启。", "Another task is using this profile. Stop sharing there first.");
  }
  if (!state.supportsWindows) return windowText("开启共享后，当前 Task 可操作这个浏览器的全部页面。", "Sharing lets this task control all pages in this browser.");
  if (selected?.shared_windows) return windowText("已有其他任务分窗使用此 Profile；开启后将为本任务打开独立窗口，共用此 Profile 的登录状态与 Cookie。", "Other tasks are using separate windows in this profile; sharing opens an isolated window for this task sharing this profile’s sign-in state and cookies.");
  return windowText("开启后将为本任务打开独立窗口，仅控制本任务窗口的标签页并共用此 Profile 的登录状态与 Cookie。", "Sharing opens an isolated window for this task’s tabs while sharing this profile’s sign-in state and cookies.");
}

function statusTone(state: PanelState, session: BrowserSession | null): "ok" | "warning" | "error" | "muted" {
  if (state.error || (state.host && !state.host.available)) return "error";
  if (state.loading && !state.host) return "muted";
  if (state.host && !installedBrowsers(state.host).length) return "warning";
  if (!state.profiles.length) return "warning";
  if (state.grant) return session?.error || session?.host_reachable === false ? "warning" : "ok";
  if (state.inUseProfileID && state.inUseProfileID === state.profileID) return "warning";
  return "muted";
}

// The tab strip shows the page title and host only. A full OAuth URL would be
// several wrapped lines wide; it stays in the button title for hover/inspection.
function tabHost(url: string): string {
  try {
    return new URL(url).host || url;
  } catch {
    return url.replace(/^[a-z]+:\/\//i, "").split("/")[0] || url;
  }
}

// Local, request-free favicon stand-in: loading the site's own favicon from the
// AHA origin would leak every visited host before the Owner acts on the page.
function faviconMark(url: string, className: string): string {
  const host = tabHost(url).replace(/^www\./i, "");
  const letter = (host.match(/[a-z0-9]/i)?.[0] || "?").toUpperCase();
  return `<span class="${className}" aria-hidden="true">${escapeHTML(letter)}</span>`;
}

// Edge stores the bookmark-bar root as part of every folder path. The bar
// itself already means that root, so drop it, tolerate the localized/English
// spellings (case-insensitive, optional spaces and full-width slashes), and
// group by the first remaining segment. That keeps "Docs", "Docs/HUALAI" and
// "Docs/蓝牙" behind one "Docs" chip instead of three parallel chips. A bare
// root path ("收藏夹栏") means the bookmark sits directly on the bar, so it
// belongs to the unfiled group instead of becoming its own folder chip.
const bookmarkRootPattern = /^(?:收藏夹栏|收藏夹|favorites?|favourites?)\s*[/／]\s*/i;
const bookmarkRootOnlyPattern = /^(?:收藏夹栏|收藏夹|favorites?|favourites?)\s*[/／]?\s*$/i;

function bookmarkFolderSegments(folder: string): string[] {
  const value = String(folder || "").trim();
  if (bookmarkRootOnlyPattern.test(value)) return [];
  return value.replace(bookmarkRootPattern, "").split(/[/／]/).map(segment => segment.trim()).filter(Boolean);
}

// The first segment below the Edge bookmark-bar root, or "" for an unfiled
// bookmark. This is the only label a bar chip may show.
export function browserBookmarkFolderLabel(folder: string): string {
  return bookmarkFolderSegments(folder)[0] || "";
}

// Everything below the first-level folder, for grouping a folder menu.
function bookmarkSubfolderLabel(folder: string): string {
  return bookmarkFolderSegments(folder).slice(1).join("/");
}

// "收藏栏级别" means the bookmark sits directly on the bar: its folder is
// empty, or only the bar root. A bookmark inside a first-level folder (or any
// deeper subfolder) belongs to that folder's menu and must never leak into the
// overflow menu's URL list.
export function isBookmarkBarLevel(bookmark: BrowserBookmark): boolean {
  return bookmarkFolderSegments(bookmark.folder || "").length === 0;
}

// Group the chevron menu's contents: only the first-level folders whose chips
// are currently hidden by overflow, plus the bookmark-bar's own URLs. An empty
// hidden list means the bar has no hidden folder — deliberately no "show every
// folder" fallback, because that turned the overflow entry into a second copy
// of the whole tree.
export function bookmarkOverflowEntries(
  bookmarks: BrowserBookmark[],
  hiddenFolders: string[],
): {folders: Array<[string, BrowserBookmark[]]>; urls: BrowserBookmark[]} {
  const folders = [...groupBookmarks(bookmarks)]
    .filter(([folder]) => Boolean(folder) && hiddenFolders.includes(folder));
  return {folders, urls: bookmarks.filter(isBookmarkBarLevel)};
}

function isBrowserStartPage(url?: string): boolean {
  return String(url || "").trim().replace(/\/+$/, "") === BROWSER_START_PAGE_URL;
}

function pickFallbackBrowserTab(tabs: BrowserTab[], focused: BrowserTab[], active: BrowserTab[]): BrowserTab {
  // In headless or background Chromium, every tab can simultaneously report
  // visible/focused. Prefer a non-start-page business tab over an initial
  // browser-newtab page; if all candidates are start pages, pick the latest one.
  const candidates = focused.length > 1 ? focused : active.length > 1 ? active : null;
  if (candidates) {
    const nonStart = candidates.filter(tab => tab.url && !isBrowserStartPage(tab.url));
    if (nonStart.length) return nonStart[0];
    return candidates[candidates.length - 1];
  }
  return tabs[0];
}

// Pick the tab the preview should show. `active` only means "visible in its
// own window", so a Profile with several Edge windows has several active pages
// and cannot say which window the Owner is looking at. `focused` is the
// foreground-window signal. The order is strict: exactly one focused page wins,
// otherwise exactly one active page wins, otherwise keep the current selection.
// Several focused pages never outrank a single active page, because the extra
// focus answers are stale or partial, while the single active page is the only
// unambiguous window. When no selection exists yet and multiple tabs claim
// focus/visibility, prefer the latest non-start-page tab over tabs[0].
export function browserFollowTabID(tabs: BrowserTab[], selectedID: string, followActive = true): string {
  if (!tabs.length) return "";
  const focused = tabs.filter(tab => tab.focused);
  const active = tabs.filter(tab => tab.active);
  const target = focused.length === 1
    ? focused[0]
    : active.length === 1 ? active[0] : null;
  if (!tabs.some(tab => tab.id === selectedID)) {
    return (target || pickFallbackBrowserTab(tabs, focused, active)).id;
  }
  if (followActive && target && target.id !== selectedID) return target.id;
  return selectedID;
}

// The preview stream is keyed by lease + selected tab, so a focus change that
// moves the selection also starts a new stream instead of reusing the old
// page's frames.
export function browserPreviewStreamKey(grantID: string, tabID: string): string {
  return grantID && tabID ? `${grantID}:${tabID}` : "";
}

export function groupBookmarks(bookmarks: BrowserBookmark[]): Map<string, BrowserBookmark[]> {
  const groups = new Map<string, BrowserBookmark[]>();
  for (const bookmark of bookmarks) {
    // Keying by the first-level label folds every subfolder into its parent
    // while keeping first-appearance order and every original bookmark.
    const folder = browserBookmarkFolderLabel(bookmark.folder || "");
    const items = groups.get(folder) || [];
    items.push(bookmark);
    groups.set(folder, items);
  }
  return groups;
}

function bookmarkChip(bookmark: BrowserBookmark, index: number): string {
  const title = bookmark.title || tabHost(bookmark.url);
  // The visible title comes from Edge. Tooltips stay at the host: a bookmark
  // URL may carry query tokens and must never leak through title/aria-label.
  return `<button type="button" class="desktop-browser-bookmark" data-browser-bookmark-index="${index}" title="${escapeHTML(tabHost(bookmark.url))}">
    ${faviconMark(bookmark.url, "desktop-browser-bookmark-favicon")}
    <span class="desktop-browser-bookmark-title">${escapeHTML(title)}</span>
  </button>`;
}

// The bar is a single horizontal row. Bookmarks with a folder collapse into a
// folder chip; unfiled bookmarks stay as chips. Neither renders a full URL.
function bookmarkBarHTML(bookmarks: BrowserBookmark[], loading: boolean, error: string): string {
  if (loading) return '<span class="desktop-browser-bookmark-empty" role="status">正在读取收藏夹…</span>';
  if (error) return `<span class="desktop-browser-bookmark-empty" role="status">收藏夹不可用：${escapeHTML(error)}</span>`;
  if (!bookmarks.length) return '<span class="desktop-browser-bookmark-empty">收藏夹为空</span>';
  // Click payloads are indexes into state.bookmarks, so no URL fragments or
  // tokens need to appear in the DOM at all.
  const indexes = new Map(bookmarks.map((bookmark, index) => [bookmark, index]));
  const parts: string[] = [];
  for (const [folder, items] of groupBookmarks(bookmarks)) {
    if (!folder) {
      parts.push(...items.map(bookmark => bookmarkChip(bookmark, indexes.get(bookmark) ?? -1)));
      continue;
    }
    parts.push(`<button type="button" class="desktop-browser-bookmark desktop-browser-bookmark-folder" data-browser-bookmark-folder="${escapeHTML(folder)}" title="${escapeHTML(folder)}" aria-label="收藏夹文件夹 ${escapeHTML(folder)}">
      ${icon("folder")}<span class="desktop-browser-bookmark-title">${escapeHTML(folder)}</span>
    </button>`);
  }
  return parts.join("");
}

function bookmarkMenuEntry(bookmark: BrowserBookmark, index: number): string {
  return `<li><button type="button" data-browser-bookmark-index="${index}" title="${escapeHTML(tabHost(bookmark.url))}"><span>${escapeHTML(bookmark.title || tabHost(bookmark.url))}</span><small>${escapeHTML(tabHost(bookmark.url))}</small></button></li>`;
}

function bookmarkMenuHTML(state: PanelState): string {
  if (!state.bookmarksMenu) return "";
  const all = state.bookmarksMenu === "all";
  const heading = all ? "更多收藏" : browserBookmarkFolderLabel(state.bookmarksMenuFolder);
  const indexes = new Map(state.bookmarks.map((bookmark, index) => [bookmark, index]));
  let items = "";
  if (all) {
    // The chevron is the overflow entry: only the first-level folders whose
    // chips do not fit, plus the bookmark-bar's own URLs. Both are actionable.
    const {folders, urls} = bookmarkOverflowEntries(state.bookmarks, state.bookmarkBarHiddenFolders);
    const parts: string[] = [];
    if (folders.length) {
      parts.push('<li class="desktop-browser-bookmark-menu-section">更多文件夹</li>');
      parts.push(...folders.map(([folder, group]) => `<li><button type="button" class="desktop-browser-bookmark-menu-folder-entry" data-browser-bookmark-menu-folder="${escapeHTML(folder)}" title="打开文件夹 ${escapeHTML(folder)}">${icon("folder")}<span>${escapeHTML(folder)}</span><small>${group.length} 个</small></button></li>`));
    }
    if (urls.length) {
      parts.push('<li class="desktop-browser-bookmark-menu-section">收藏栏网址</li>');
      parts.push(...urls.map(bookmark => bookmarkMenuEntry(bookmark, indexes.get(bookmark) ?? -1)));
    }
    items = parts.join("") || '<li class="desktop-browser-bookmark-menu-empty">没有隐藏的文件夹或收藏栏网址</li>';
  } else {
    const visible = state.bookmarks.filter(bookmark => browserBookmarkFolderLabel(bookmark.folder || "") === state.bookmarksMenuFolder);
    const groups = new Map<string, BrowserBookmark[]>();
    for (const bookmark of visible) {
      const subfolder = bookmarkSubfolderLabel(bookmark.folder || "");
      groups.set(subfolder, [...(groups.get(subfolder) || []), bookmark]);
    }
    items = visible.length
      ? [...groups].map(([subfolder, group]) => `${subfolder ? `<li class="desktop-browser-bookmark-menu-folder">${icon("folder")}<span>${escapeHTML(subfolder)}</span></li>` : ""}${group.map(bookmark => bookmarkMenuEntry(bookmark, indexes.get(bookmark) ?? -1)).join("")}`).join("")
      : '<li class="desktop-browser-bookmark-menu-empty">收藏夹为空</li>';
  }
  return `<div id="desktop-browser-bookmarks-menu" class="desktop-browser-bookmark-menu" role="menu" aria-label="${escapeHTML(heading)}">
    <div class="desktop-browser-bookmark-menu-head"><strong>${escapeHTML(heading)}</strong><button type="button" id="desktop-browser-bookmarks-menu-close" class="icon-button" title="关闭收藏菜单" aria-label="关闭收藏菜单">${icon("close")}</button></div>
    <ul>${items}</ul>
  </div>`;
}

export function mountBrowserTaskPanel(options: BrowserTaskPanelOptions): BrowserTaskPanelHandle {
  const {container, selector = null, taskID, readOnly = false, notify, onChange, onStateChange} = options;
  const state: PanelState = {
    profiles: [], host: null, grant: null, tabs: [], bookmarks: [], profileID: "", selectedTabID: "",
    loading: true, binding: false, bookmarksLoading: false, bookmarksLoaded: false, bookmarksError: "",
    bookmarksMenu: "", bookmarksMenuFolder: "", bookmarkBarHiddenFolders: [], inUseProfileID: "", supportsWindows: false,
    autoOpenEnabled: false, autoOpenProfileID: "", autoOpenSaving: false, urlDraft: "", error: "",
    frameError: "", frameLive: false, pendingStartPageGrantID: "", tabsError: "",
    controlMode: false, controlNotice: "", frameViewportWidth: 0, frameViewportHeight: 0,
    stageFullscreen: false,
  };

  // Keep the pending selection separate from the live lease. Only an explicit
  // release makes this profile the candidate for a subsequent share.
  let nextProfileID = "";
  let disposed = false;
  let paused = false;
  let bookmarkMenuReturnFocus: BookmarkMenuReturnFocus | null = null;
  let bookmarkHoverTimer = 0;
  const cancelBookmarkHoverClose = (): void => {
    window.clearTimeout(bookmarkHoverTimer);
    bookmarkHoverTimer = 0;
  };
  let socket: WebSocket | null = null;
  // Until a valid socket frame is decoded, keep HTTP as the input path.
  let socketReady = false;
  let httpSecondClick = false;
  // Observe replacement as soon as its header arrives, but do not let
  // input use that identity until the corresponding bitmap is presented.
  let observedEpoch = 0;
  let documentEpoch = 0;
  let editorId = 0, observedEditor = 0;
  let pasteTarget = 0, observedPasteTarget = 0;
  let replacedFrame = false;
  const stableEditor = () => editorId !== 0 && editorId === observedEditor;
  // A grant/tab that has been displayed or suspended must follow the host.
  // Only a first open can recover a background target by auto-activation.
  let passiveKey = "";
  let followHostSwitch = false;
  let legacyClickTimer = 0;
  let socketTimer = 0;
  let retryTimer = 0;
  let retryAfter = 0;
  let retryDelay = 1500;
  let inputSent = 0;
  let inputAck = 0;
  let pasteSeq = 0;
  let pasteGeneration = 0;
  let lastKeyboardSeq = 0;
  let frameTimer = 0;
  let frameAbort: AbortController | null = null;
  let frameURL = "";
  let frameSignature = "";
  let frameDelay = BROWSER_FRAME_MIN_DELAY_MS;
  let streamGeneration = 0;
  let syncTimer = 0;
  // State reads are asynchronous. A response that started before a release,
  // tab switch or hiding must never be applied afterwards: it carries the old
  // lease and would flip granted() back to true after the Owner released it.
  // The epoch invalidates in-flight reads on those actions; the request serial
  // makes only the newest concurrent read win.
  let stateSyncEpoch = 0;
  let stateSyncRequest = 0;
  // The explicit load() owns the loading flag through its own serial so a
  // superseded read cannot clear it while a newer read is still in flight.
  let stateLoadRequest = 0;
  // A terminal frame answer (403/404/409/410) must not be retried on the timer;
  // only a tab/lease change or an explicit reload clears this key.
  let terminalStreamKey = "";
  // Track one-shot automatic tab activation per grant:tab stream key so an
  // initially backgrounded tab recovers automatically without looping.
  let autoActivatedStreamKey = "";
  let activatingTabKey = "";
  let frameFailureCount = 0;
  let lastManualSelectAt = 0;
  let bookmarkRequest = 0;
  let releaseTimer = 0;
  let releaseRequested = false;
  const painted = new WeakMap<HTMLElement, string>();

  // --- Owner control state -------------------------------------------------
  // The socket pipelines complete actions. The server applies them
  // serially. HTTP sends one at a time.
  // Switching target or losing a connection discards unsent input.
  let controlGeneration = 0;
  const controlQueue: {action: BrowserPageAction; documentEpoch: number; width: number; height: number}[] = [];
  let controlInFlight: {generation: number; keyboard: boolean; paste: boolean} | null = null;
  let lastClick: {x: number; y: number; at: number} | null = null;
  let wheelFraction: {x: number; y: number; width: number; height: number; dx: number; dy: number} | null = null;
  let controlHover: {x: number; y: number} | null = null;
  let controlHoverTimer = 0;
  let controlComposing = false;
  let controlCompositionDone = {text: "", at: 0};
  let controlFocusWanted = false;
  // Relative position of the last pointer inside the stage, used to keep the
  // hidden input sink (and therefore the IME candidate window) near the click
  // even after a repaint.
  let controlLastPointer = {rx: 0.5, ry: 0.5};
  let controlNotifyAt = 0;
  interface ControlGesture {
    startX: number;
    startY: number;
    lastX: number;
    lastY: number;
    startPoint: BrowserPoint | null;
    viewportWidth: number;
    viewportHeight: number;
    pointerId: number;
    pointerType: string;
    button: number;
    startedAt: number;
    moved: boolean;
    scrolling: boolean;
    // Set once a contextmenu event has already claimed this gesture, so
    // pointerup cannot turn the same right-button press into a second click.
    contextQueued: boolean;
  }
  let controlGesture: ControlGesture | null = null;
  const controlPointers = new Map<number, {x: number; y: number}>();

  const coarsePointer = (): boolean =>
    typeof window.matchMedia === "function" && window.matchMedia("(pointer: coarse)").matches;
  const controlCapable = (): boolean => Boolean(state.grant?.capabilities?.includes("interact"));
  const controlReady = (text = false): boolean => state.controlMode && Boolean(state.grant) && Boolean(selectedTab())
    && Boolean(frameURL) && ((state.frameLive && observedEpoch === documentEpoch && editorId === observedEditor)
      || (text && stableEditor() && (state.frameLive || replacedFrame)))
    && !paused && !disposed && !followHostSwitch && document.visibilityState !== "hidden" && controlCapable()
    && (!socketReady || socket?.readyState === WebSocket.OPEN) && !(state.host && !state.host.available);
  // Coordinate actions need both the frame and the CSS viewport it belongs to.
  // Without that pair a click cannot be mapped safely (DPR is unknowable), so
  // the panel refuses the action instead of guessing from image pixels.
  const frameViewportReady = (): boolean => state.frameViewportWidth > 0 && state.frameViewportHeight > 0;
  const missingViewportNotice = (): void => controlNotice(BROWSER_VIEWPORT_WAITING_NOTICE);

  const controlHintText = (): string => {
    if (!state.grant) return "";
    if (!controlCapable()) return "当前授权不含页面操作能力；重新开启共享后可控制页面";
    if (state.host && !state.host.available) return "浏览器宿主不可用，输入已停用";
    if (!selectedTab()) return "当前没有可控制的页面";
    if (state.controlMode && stableEditor() && (observedEpoch !== documentEpoch || replacedFrame)) return "画面更新中，仅可向原输入框输入文字";
    if (state.controlMode && (observedEpoch !== documentEpoch || observedEditor !== editorId)) return "画面更新中，输入已暂停，请等新画面显示后再输入";
    if (state.controlMode && !frameViewportReady()) return BROWSER_VIEWPORT_WAITING_NOTICE;
    if (state.controlNotice) return state.controlNotice;
    if (state.controlMode) return "控制中 · 点击画面操作页面；Shift+Esc 退出";
    return "只读浏览 · 打开控制后可点击、输入和滚动";
  };

  const paintControlBar = (): void => {
    const hint = container.querySelector<HTMLElement>("#desktop-browser-control-hint");
    if (hint) {
      hint.textContent = controlHintText();
      hint.title = controlHintText();
    }
    const toggle = container.querySelector<HTMLButtonElement>("#desktop-browser-control-toggle");
    if (toggle) {
      toggle.setAttribute("aria-pressed", String(state.controlMode));
      toggle.textContent = state.controlMode ? "退出控制" : "控制页面";
    }
    const preview = container.querySelector<HTMLElement>(".desktop-browser-preview");
    if (preview) preview.dataset.control = state.controlMode ? "on" : "off";
    const keyboard = container.querySelector<HTMLButtonElement>("#desktop-browser-keyboard");
    if (keyboard) keyboard.hidden = !state.controlMode;
    syncStageFullscreenDOM();
  };

  const fullscreenStatusText = (): string =>
    state.controlMode ? tr("控制中 · Shift+Esc 退出控制") : tr("只读预览");

  const syncStageFullscreenHost = (activeStage: boolean): void => {
    container.closest?.(".desktop-tool")?.classList.toggle("stage-fullscreen-host", activeStage);
    container.closest?.(".task-tool-panel")?.classList.toggle("stage-fullscreen-host", activeStage);
    if (typeof document !== "undefined" && document.body?.classList) {
      if (activeStage) {
        document.body.classList.add("shared-stage-fullscreen");
      } else if (!document.querySelector(".desktop-observation.is-stage-fullscreen")) {
        document.body.classList.remove("shared-stage-fullscreen");
      }
    }
  };

  const syncStageFullscreenDOM = (): void => {
    const canFullscreen = Boolean(state.grant && !(state.host && !state.host.available) && !disposed && !paused);
    if (!canFullscreen && state.stageFullscreen) {
      state.stageFullscreen = false;
    }
    const stage = container.querySelector<HTMLElement>("#desktop-browser-stage");
    stage?.classList.toggle("is-stage-fullscreen", state.stageFullscreen);
    syncStageFullscreenHost(state.stageFullscreen);
    const button = container.querySelector<HTMLButtonElement>("#desktop-browser-fullscreen");
    if (button) {
      button.hidden = !canFullscreen;
      button.disabled = !canFullscreen;
      const label = t(state.stageFullscreen ? "desktop.pictureExitFullscreen" : "desktop.pictureFullscreen");
      button.setAttribute("title", label);
      button.setAttribute("aria-label", label);
      button.setAttribute("aria-pressed", String(state.stageFullscreen));
      const nextIcon = icon(state.stageFullscreen ? "compress" : "expand");
      if (button.innerHTML !== nextIcon) button.innerHTML = nextIcon;
    }
    const statusNode = container.querySelector<HTMLElement>("#desktop-browser-fullscreen-status");
    if (statusNode) {
      statusNode.hidden = !state.stageFullscreen;
      if (state.stageFullscreen) statusNode.textContent = fullscreenStatusText();
    }
  };

  const setStageFullscreen = (next: boolean): void => {
    const canFullscreen = Boolean(state.grant && !(state.host && !state.host.available) && !disposed && !paused);
    const allowed = next && canFullscreen;
    if (state.stageFullscreen === allowed) {
      syncStageFullscreenDOM();
      return;
    }
    state.stageFullscreen = allowed;
    if (allowed) closeBookmarksMenu();
    syncStageFullscreenDOM();
    if (state.controlMode && controlFocusWanted) {
      const sink = container.querySelector<HTMLTextAreaElement>("#desktop-browser-input");
      if (sink) {
        placeControlSink(sink);
        sink.focus({preventScroll: true});
      }
    }
  };

  const controlNotice = (message: string, tone: "error" | "notice" = "error"): void => {
    state.controlNotice = message;
    paintControlBar();
    if (Date.now() - controlNotifyAt > 1200) {
      controlNotifyAt = Date.now();
      notify(tone, message);
    }
  };

  const resetControlInput = (): void => {
    // Invalidate every in-flight and pending action. The request itself is not
    // aborted (the host may already be executing it), but its result can no
    // longer touch the new tab/mode.
    controlGeneration++;
    controlQueue.length = 0;
    window.clearTimeout(legacyClickTimer);
    legacyClickTimer = 0;
    // Keep the HTTP write slot until its own promise settles. An old
    // generation may release the slot, never restore its queue or UI.
    lastClick = null;
    wheelFraction = null;
    window.clearTimeout(controlHoverTimer);
    controlHoverTimer = 0;
    controlHover = null;
    controlGesture = null;
    controlPointers.clear();
    controlComposing = false;
    controlCompositionDone = {text: "", at: 0};
  };

  const isPaste = (action: BrowserPageAction): boolean => action.kind === "paste" || action.kind === "paste_chunk";
  const isKeyboardInput = (action: BrowserPageAction): boolean =>
    action.kind === "text" || isPaste(action) || action.kind === "key";
  const resetComposite = (): void => {
    // Keep only an uninterrupted run of text for the same visible field.
    // A queued click, paste or shortcut may have changed the intended target.
    const same = stableEditor() && controlQueue.every(item => item.action.editorId === editorId);
    const retained = same ? controlQueue.slice() : [];
    const composing = same && controlComposing;
    const pasteInterrupted = (pasteSeq !== 0 && pasteGeneration === controlGeneration)
      || (controlInFlight?.paste && controlInFlight.generation === controlGeneration)
      || controlQueue.some(item => isPaste(item.action));
    const interrupted = controlComposing || lastKeyboardSeq > inputAck
      || (controlInFlight?.generation === controlGeneration && controlInFlight.keyboard)
      || controlQueue.some(item => isKeyboardInput(item.action));
    resetControlInput();
    controlQueue.push(...retained);
    controlComposing = composing;
    if (pasteInterrupted && state.controlMode) controlNotice("粘贴目标已变化，请核对刚才的粘贴结果", "notice");
    else if (interrupted && !same && state.controlMode) controlNotice("画面正在切换，部分输入可能未送达，请核对内容");
    else if (state.controlMode) paintControlBar();
  };
  const observePasteTarget = (next: number): void => {
    if (observedPasteTarget === next) return;
    observedPasteTarget = next;
    // The previous write still owns its receipt slot. Retire its unsent
    // suffix now so a late rejection cannot cancel a new paste into B.
    const pending = controlQueue.some(item => isPaste(item.action));
    if (pending || (pasteSeq && pasteGeneration === controlGeneration) ||
        (controlInFlight?.paste && controlInFlight.generation === controlGeneration)) {
      resetControlInput();
      if (pending) controlNotice("粘贴目标已变化，剩余操作已取消，请核对内容");
      else controlNotice("粘贴目标已变化，请核对刚才的粘贴结果", "notice");
    }
  };
  const observeDocument = (epoch: number, editor: number): boolean => {
    if (epoch < observedEpoch) return false;
    if (epoch !== observedEpoch || editor !== observedEditor) {
      observedEpoch = epoch;
      observedEditor = editor;
      resetComposite();
    }
    return true;
  };

  const exitControlMode = (reason = ""): void => {
    if (!state.controlMode) return;
    if (controlGesture || inputSent !== inputAck) socket?.close();
    state.controlMode = false;
    state.controlNotice = reason;
    resetControlInput();
    controlFocusWanted = false;
    if (reason) notify("notice", reason);
  };

  const placeControlSink = (sink: HTMLTextAreaElement): void => {
    const rect = sink.parentElement ? layoutRect(sink.parentElement) : null;
    if (!rect || rect.width <= 0 || rect.height <= 0) return;
    const left = Math.max(0, Math.min(rect.width - 2, controlLastPointer.rx * rect.width - 1));
    const top = Math.max(0, Math.min(rect.height - 4, controlLastPointer.ry * rect.height - 2));
    sink.style.left = `${Math.round(left)}px`;
    sink.style.top = `${Math.round(top)}px`;
  };

  const focusControlInput = (force = false): void => {
    if (!state.controlMode) return;
    // A coarse pointer opens the virtual keyboard only from the explicit
    // keyboard button; otherwise every tap would cover the page.
    if (!force && coarsePointer()) return;
    const sink = container.querySelector<HTMLTextAreaElement>("#desktop-browser-input");
    if (!sink) return;
    placeControlSink(sink);
    controlFocusWanted = true;
    sink.focus({preventScroll: true});
  };

  const toggleControlMode = (): void => {
    if (state.controlMode) {
      exitControlMode();
      paint();
      return;
    }
    if (!state.grant) return;
    if (!controlCapable()) {
      controlNotice("当前授权不含页面操作能力；请重新开启共享后再控制页面");
      return;
    }
    if (state.host && !state.host.available) {
      controlNotice("浏览器宿主不可用，暂时无法控制页面");
      return;
    }
    if (!selectedTab()) {
      controlNotice("请先选择一个页面，再打开控制");
      return;
    }
    state.controlMode = true;
    state.controlNotice = "";
    resetControlInput();
    paint();
    focusControlInput(false);
  };

  const enqueueControl = (action: BrowserPageAction, deferClick = 0): boolean => {
    if (!controlReady(action.kind === "text")) return false;
    if (action.kind === "text" && stableEditor()) action = {...action,editorId};
    if (action.kind !== "scroll") wheelFraction = null;
    if (action.kind !== "hover") {
      window.clearTimeout(controlHoverTimer);
      controlHoverTimer = 0;
      controlHover = null;
    }
    const item = {action, documentEpoch, width: state.frameViewportWidth, height: state.frameViewportHeight};
    // When the delivery window fills, combine only unsent wheel deltas.
    // Never cross a key, pointer target, resize, direction change or limit.
    const tail = controlQueue.at(-1);
    if (action.kind === "scroll" && tail?.action.kind === "scroll"
      && tail.documentEpoch === item.documentEpoch && tail.width === item.width && tail.height === item.height
      && tail.action.x === action.x && tail.action.y === action.y) {
      const ax = tail.action.delta_x || 0, ay = tail.action.delta_y || 0;
      const bx = action.delta_x || 0, by = action.delta_y || 0;
      if (ax * by === ay * bx && ax * bx >= 0 && ay * by >= 0
          && Math.abs(ax + bx) <= BROWSER_CONTROL_MAX_SCROLL
          && Math.abs(ay + by) <= BROWSER_CONTROL_MAX_SCROLL) {
        tail.action.delta_x = ax + bx;
        tail.action.delta_y = ay + by;
        return true;
      }
    }
    if (legacyClickTimer) {
      // Only the tail may be deferred. Any subsequent intent commits it
      // first, except for a matching second press on a legacy host.
      window.clearTimeout(legacyClickTimer);
      legacyClickTimer = 0;
      if (action.kind === "double_click") controlQueue.pop();
      if (!deferClick) lastClick = null;
    }
    if (controlQueue.length >= BROWSER_CONTROL_MAX_QUEUE) {
      resetControlInput();
      if (socketReady) socket?.close();
      controlNotice("操作太频繁，已取消未发送的操作，请核对页面");
      return false;
    }
    if (action.kind !== "hover") state.controlNotice = "";
    controlQueue.push(item);
    if (deferClick) {
      legacyClickTimer = window.setTimeout(() => {
        legacyClickTimer = 0;
        lastClick = null;
        void pumpControl();
      }, deferClick);
    }
    paintControlBar();
    void pumpControl();
    return true;
  };

  const handleControlFailure = (error: unknown, paste = false): void => {
    const details = errorDetails(error);
    const status = (error as {status?: number}).status;
    if (details.code === "browser_document_changed") {
      resetControlInput();
      state.frameLive = false;
      controlNotice(paste ? "粘贴目标已变化，旧粘贴已取消，请核对内容" : "画面已切换，旧操作已取消");
      if (!socketReady && !frameAbort) schedule(0);
      return;
    }
    const terminal = status === 403 || status === 410
      || ["browser_grant_revoked", "browser_grant_expired", "browser_profile_in_use",
        "browser_session_changed", "browser_session_closed", "browser_tab_forbidden",
        "browser_tab_not_found", "browser_fence_stale", "browser_fence_expired",
        "browser_host_unavailable", "browser_host_timeout", "browser_lease_hold_failed"].includes(details.code);
    if (terminal) {
      const reason = details.code === "browser_host_unavailable" || details.code === "browser_host_timeout"
        ? "浏览器宿主不可用，已退出控制模式"
        : status === 403
          ? "浏览器授权已失效，已退出控制模式"
          : "浏览器状态已变化，已退出控制模式";
      exitControlMode(reason);
      paint();
      void syncState();
      return;
    }
    if (paste) {
      controlNotice("粘贴未完成，剩余操作已取消，请核对内容");
      return;
    }
    if (details.code === "browser_operation_busy") {
      controlNotice("页面正忙，操作未发送，请稍后重试");
      return;
    }
    if (details.code === "browser_action_invalid") {
      // Most often the Edge window was resized and the click now falls outside
      // the live viewport; the next frame carries the new size.
      controlNotice("页面尺寸已变化，操作未发送；请刷新画面后重试");
      return;
    }
    controlNotice(details.message || "页面操作失败");
  };

  const pumpControl = async (): Promise<void> => {
    if (controlInFlight || !controlQueue.length || !controlReady(controlQueue[0].action.kind === "text")) return;
    const grant = state.grant;
    const tab = selectedTab();
    if (!grant || !tab) return;
    if (legacyClickTimer && controlQueue.length === 1) return;
    if (socketReady && socket) {
      if (socket.readyState !== WebSocket.OPEN) return;
      // An edit can navigate. Keep later chunks and keys behind the
      // current paste receipt, while ordinary inputs still pipeline.
      while (!pasteSeq && controlQueue.length > (legacyClickTimer ? 1 : 0) && inputSent - inputAck < 4) {
        const item = controlQueue.shift()!;
        socket.send(JSON.stringify({type: "input", seq: ++inputSent, ...item}));
        if (isPaste(item.action)) {
          pasteSeq = inputSent;
          pasteGeneration = controlGeneration;
        }
        if (isKeyboardInput(item.action)) lastKeyboardSeq = inputSent;
      }
      return;
    }
    const item = controlQueue.shift();
    if (!item) return;
    const ticket = {generation: controlGeneration, keyboard: isKeyboardInput(item.action), paste: isPaste(item.action)};
    controlInFlight = ticket;
    try {
      await api.ownerBrowserAction(grant.id, tab.id, item.action, item.width, item.height, item.documentEpoch);
      if (ticket.generation === controlGeneration) {
        // The host invalidated its cached frame; fetch the result at the live
        // rate instead of waiting out an unchanged-page backoff.
        frameDelay = BROWSER_FRAME_MIN_DELAY_MS;
        if (!socketReady && !(item.action.editorId && frameTimer) && !disposed && !paused && current() && state.grant && selectedTab() && !frameAbort
          && terminalStreamKey !== streamKey()) schedule(0);
      }
    } catch (error) {
      if (ticket.generation === controlGeneration) {
        if (ticket.paste) resetControlInput();
        handleControlFailure(error, ticket.paste);
      }
    } finally {
      if (controlInFlight === ticket) {
        controlInFlight = null;
        if (controlQueue.length) void pumpControl();
      }
    }
  };

  const sendControlText = (text: string, paste = false): void => {
    const value = String(text || "");
    if (!value || !controlReady(!paste)) return;
    const bytes = browserTextByteLength(value);
    if (paste && bytes > BROWSER_CONTROL_MAX_PASTE_BYTES) {
      controlNotice("粘贴内容过长，一次最多 16 KB");
      return;
    }
    if (!paste && bytes > BROWSER_CONTROL_MAX_TEXT_BYTES * 4) {
      controlNotice("输入内容过长");
      return;
    }
    if (paste) {
      const normalized = value.replace(/\r\n?/g, "\n");
      if (/[\u0000\u007f]/.test(normalized)) {
        controlNotice("粘贴内容包含无效字符，未发送");
        return;
      }
      if (!documentEpoch || !frameViewportReady() || !pasteTarget || pasteTarget !== observedPasteTarget) {
        controlNotice("无法确认粘贴目标，本次粘贴未发送。请先聚焦输入框并等待画面更新");
        return;
      }
      // Reserve the complete paste before sending any part. Adjacent keys
      // stay behind its chunks, each pinned to this same displayed document.
      const chunks = splitBrowserText(normalized);
      if (controlQueue.length + chunks.length > BROWSER_CONTROL_MAX_QUEUE) {
        controlNotice("待发送的操作过多，本次粘贴未发送");
        return;
      }
      if (chunks.length === 1) {
        enqueueControl({kind: "paste", text: normalized, pasteTarget});
        return;
      }
      const pasteId = crypto.getRandomValues(new Uint32Array(1))[0] || 1;
      for (const [index, text] of chunks.entries()) {
        if (!enqueueControl({kind: "paste_chunk", text, pasteTarget, pasteId, part:index+1, parts:chunks.length})) break;
      }
      return;
    }
    for (const action of browserTextActions(value)) if (!enqueueControl(action)) break;
  };

  // The second press supplies clickCount=2. The first press is already
  // delivered, so sending a complete double_click here would triple-click.
  const secondClick = (point: BrowserPoint, touch: boolean): boolean => {
    const now = performance.now();
    const second = Boolean(lastClick && now - lastClick.at <= BROWSER_CONTROL_CLICK_DELAY_MS + (touch ? 60 : 0)
      && Math.hypot(point.x - lastClick.x, point.y - lastClick.y) <= 12);
    lastClick = second ? null : {...point, at: now};
    return second;
  };

  const queueControlClick = (point: BrowserPoint, kind: "click" | "context_click", pointerType: string): void => {
    const touch = pointerType === "touch";
    if (kind === "context_click") lastClick = null;
    const second = kind === "click" && secondClick(point, touch);
    // Before second_click existed the only safe double click was a single
    // double_click command. Never retry an already dispatched first press.
    if (kind === "click" && (legacyClickTimer || (!socketReady && !httpSecondClick))) {
      const double = second && Boolean(legacyClickTimer);
      enqueueControl({kind: double ? "double_click" : "click", ...point},
        double ? 0 : BROWSER_CONTROL_CLICK_DELAY_MS + (touch ? 60 : 0));
      return;
    }
    enqueueControl({kind: second ? "second_click" : kind, ...point});
  };

  const queueControlScroll = (point: BrowserPoint, dx: number, dy: number): void => {
    if (!controlReady() || !Number.isFinite(dx) || !Number.isFinite(dy)) return;
    const {x, y} = point;
    const width = state.frameViewportWidth, height = state.frameViewportHeight;
    const rest = wheelFraction;
    if (rest && rest.x === x && rest.y === y && rest.width === width && rest.height === height
        && rest.dx * dx >= 0 && rest.dy * dy >= 0) {
      dx += rest.dx;
      dy += rest.dy;
    }
    wheelFraction = null;
    // Put every whole pixel in the ordered, bounded input queue now.
    // A later coordinate or direction must never inherit an unsent chunk.
    while (Math.abs(dx) >= 1 || Math.abs(dy) >= 1) {
      const stepX = browserScrollStep(dx), stepY = browserScrollStep(dy);
      if (!enqueueControl({kind: "scroll", x, y, delta_x: stepX, delta_y: stepY})) return;
      dx -= stepX;
      dy -= stepY;
    }
    if (dx || dy) wheelFraction = {x, y, width, height, dx, dy};
  };

  // Hover is a best-effort pointer hint: one position at a time, skipped while
  // an explicit action is pending or in flight. Dropping an intermediate hover
  // never loses a click, key or text.
  const queueControlHover = (point: BrowserPoint): void => {
    controlHover = {x: point.x, y: point.y};
    if (controlHoverTimer) return;
    controlHoverTimer = window.setTimeout(() => {
      controlHoverTimer = 0;
      const hover = controlHover;
      controlHover = null;
      if (!hover || !controlReady() || controlInFlight || controlQueue.length
        || controlGesture) {
        if (hover) queueControlHover(hover);
        return;
      }
      const grant = state.grant;
      const tab = selectedTab();
      if (!grant || !tab) return;
      enqueueControl({kind: "hover", ...hover});
    }, 120);
  };

  const current = (): boolean => container.isConnected && Boolean(container.closest("#desktop-tool"));
  const selectedTab = (): BrowserTab | null =>
    state.tabs.find(tab => tab.id === state.selectedTabID) || null;
  const selectorTarget = (): HTMLElement | null => selector && selector.isConnected ? selector : null;
  const streamKey = (): string => browserPreviewStreamKey(state.grant?.id || "", state.selectedTabID);
  // Called whenever the lease or the visible selection changes underneath an
  // in-flight state read; see stateSyncEpoch.
  const invalidateStateSync = (): void => { stateSyncEpoch++; };

  const frameStatusText = (): string => {
    if (!state.grant) return windowText("先选择 Profile，再开启浏览器共享", "Choose a profile to start sharing.");
    if (state.binding) return "正在处理浏览器操作…";
    if (state.host && !state.host.available) return "浏览器宿主不可用，无法获取画面";
    if (state.frameError) return `画面暂不可用：${state.frameError}`;
    if (!state.tabs.length && state.tabsError) return state.tabsError;
    if (!state.tabs.length) return "当前没有打开的页面";
    if (!selectedTab()) return "选择页面后显示画面";
    if (!state.frameLive) return "正在获取画面…";
    return state.controlMode ? "实时画面 · 控制中" : "实时画面 · 只读";
  };

  // The preview bottom bar owns the two previously scattered status lines:
  // the exclusive-control state (left) and the read-only frame state (right).
  const controlStatusText = (session: BrowserSession | null): string => {
    if (state.error) return state.error;
    if (state.tabsError) return state.tabsError;
    if (!state.grant) return "尚未开启浏览器共享";
    if (session?.error) return `浏览器共享中 · ${session.error}`;
    if (session?.host_reachable === false) return "浏览器共享中 · 宿主不可达";
    if (state.grant.shared_window) return windowText("浏览器共享中 · 分窗共用此 Profile 的登录状态与 Cookie", "Browser sharing · Window shares this profile’s sign-in state and cookies");
    return "浏览器共享中";
  };

  const paintFrameStatus = (): void => {
    const session = state.grant?.session || state.profiles.find(item => item.id === state.profileID)?.session || null;
    const status = container.querySelector<HTMLElement>("#desktop-browser-frame-status");
    if (status) status.textContent = frameStatusText();
    const control = container.querySelector<HTMLElement>("#desktop-browser-control-status");
    if (control) {
      control.textContent = controlStatusText(session);
      control.title = statusText(state, session);
      control.dataset.tone = statusTone(state, session);
    }
    const image = container.querySelector<HTMLImageElement>("#desktop-browser-frame");
    const empty = container.querySelector<HTMLElement>("#desktop-browser-frame-empty");
    if (image && frameURL) {
      if (image.src !== frameURL) image.src = frameURL;
      image.hidden = false;
    }
    if (empty) {
      const live = Boolean(image && frameURL);
      empty.hidden = live;
      if (!live) {
        const label = empty.querySelector<HTMLElement>("#desktop-browser-frame-empty-text");
        const message = state.frameError ? frameStatusText() : frameStatusText();
        if (label) label.textContent = message;
        else empty.textContent = state.frameError ? "画面暂不可用" : frameStatusText();
      }
      const activateBtn = empty.querySelector<HTMLButtonElement>("#desktop-browser-frame-activate");
      if (activateBtn) {
        const canRecover = !live && Boolean(state.frameError && state.grant && selectedTab()
          && !(state.host && !state.host.available) && terminalStreamKey !== streamKey());
        activateBtn.hidden = !canRecover;
        activateBtn.disabled = activatingTabKey === streamKey();
      }
    }
    // Every frame may change whether coordinate mapping is possible.
    paintControlBar();
  };

  const syncShell = (session: BrowserSession | null, profileName: string): void => {
    const status = statusText(state, session);
    const shell = selectorTarget() || container;
    shell.dataset.status = status;
    shell.dataset.profile = profileName;
    shell.dataset.granted = String(Boolean(state.grant));
    container.dataset.granted = String(Boolean(state.grant));
    onChange();
  };

  const setNodeHTML = (node: HTMLElement, html: string): boolean => {
    if (painted.get(node) === html) return false;
    painted.set(node, html);
    node.innerHTML = html;
    return true;
  };

  const bindSelector = (): void => {
    const node = selectorTarget();
    if (!node) return;
    node.querySelector("#desktop-browser-profile")?.addEventListener("change", event => {
      const id = (event.target as HTMLSelectElement).value;
      if (state.grant) {
        nextProfileID = id === state.grant.profile_id ? "" : id;
        paint();
        return;
      }
      state.profileID = id;
      state.error = "";
      state.inUseProfileID = state.profiles.find(p => p.id === state.profileID)?.lease_task_id ? state.profileID : "";
      paint();
    });
    node.querySelector("#desktop-browser-refresh")?.addEventListener("click", () => {
      if (!state.loading) void reload();
    });
    node.querySelector("#desktop-browser-attach")?.addEventListener("click", () => {
      if (!state.loading) void attach();
    });
    node.querySelector("#desktop-browser-release")?.addEventListener("click", () => {
      if (!state.binding) void releaseControl();
    });
  };

  // bindControlSurface attaches the pointer/keyboard handlers that only exist
  // while the Owner enabled control mode. In read-only mode the stage has no
  // handlers at all, so a stray click can never reach the page.
  const bindControlSurface = (): void => {
    if (!state.controlMode) return;
    const stage = container.querySelector<HTMLElement>("#desktop-browser-stage");
    const image = container.querySelector<HTMLImageElement>("#desktop-browser-frame");
    const sink = container.querySelector<HTMLTextAreaElement>("#desktop-browser-input");
    if (!stage || !image || !sink) return;

    // Timestamp only for the "contextmenu arrived after pointerup" platform
    // order; the per-gesture contextQueued flag is what makes a held right
    // click produce exactly one context_click.
    let contextHandledAt = 0;
    const pointAt = (clientX: number, clientY: number): BrowserPoint | null =>
      browserViewportPoint(clientX, clientY, image.getBoundingClientRect(),
        image.naturalWidth, image.naturalHeight, state.frameViewportWidth, state.frameViewportHeight);

    const rememberPointer = (clientX: number, clientY: number): void => {
      const rect = image.getBoundingClientRect();
      if (rect.width <= 0 || rect.height <= 0) return;
      controlLastPointer = {
        rx: Math.max(0, Math.min(1, (clientX - rect.left) / rect.width)),
        ry: Math.max(0, Math.min(1, (clientY - rect.top) / rect.height)),
      };
    };

    const focusSinkAt = (clientX: number, clientY: number): void => {
      if (coarsePointer()) return;
      rememberPointer(clientX, clientY);
      placeControlSink(sink);
      controlFocusWanted = true;
      sink.focus({preventScroll: true});
    };

    // Touch drag scrolls by the equivalent page pixels. Moving the finger up
    // (decreasing clientY) must scroll the page down (positive deltaY).
    const controlScale = (): {x: number; y: number} => {
      const rect = image.getBoundingClientRect();
      if (rect.width <= 0 || rect.height <= 0 || image.naturalWidth <= 0 || image.naturalHeight <= 0) {
        return {x: 1, y: 1};
      }
      const scale = Math.min(rect.width / image.naturalWidth, rect.height / image.naturalHeight);
      const width = state.frameViewportWidth || image.naturalWidth;
      const height = state.frameViewportHeight || image.naturalHeight;
      return {x: width / (image.naturalWidth * scale), y: height / (image.naturalHeight * scale)};
    };

    const isOverlayTarget = (target: EventTarget | null): boolean =>
      target instanceof Element && Boolean(target.closest(".desktop-stage-overlay"));

    stage.addEventListener("pointerdown", event => {
      if (isOverlayTarget(event.target)) return;
      if (!controlReady()) return;
      if (event.pointerType === "mouse" && event.button !== 0 && event.button !== 2) return;
      event.preventDefault();
      focusSinkAt(event.clientX, event.clientY);
      controlPointers.set(event.pointerId, {x: event.clientX, y: event.clientY});
      if (controlPointers.size > 1) {
        // No pinch support: a second finger cancels the in-flight gesture
        // instead of turning it into an accidental drag or click.
        controlGesture = null;
        return;
      }
      // Chromium has no mouse cancellation that both clears arbitrary
      // document drag state and guarantees no click/drop. Commit a whole
      // gesture only after local pointerup, over either transport.
      window.clearTimeout(controlHoverTimer);
      controlHoverTimer = 0;
      controlHover = null;
      controlGesture = {
        startPoint: pointAt(event.clientX, event.clientY),
        viewportWidth: state.frameViewportWidth, viewportHeight: state.frameViewportHeight,
        startX: event.clientX, startY: event.clientY,
        lastX: event.clientX, lastY: event.clientY,
        pointerId: event.pointerId, pointerType: event.pointerType,
        button: event.button, startedAt: Date.now(), moved: false, scrolling: false,
        contextQueued: false,
      };
      try { stage.setPointerCapture(event.pointerId); } catch { /* synthetic pointer */ }
    });

    stage.addEventListener("pointermove", event => {
      if (isOverlayTarget(event.target)) return;
      if (!controlReady()) return;
      if (controlPointers.has(event.pointerId)) {
        controlPointers.set(event.pointerId, {x: event.clientX, y: event.clientY});
      }
      const gesture = controlGesture;
      if (!gesture || gesture.pointerId !== event.pointerId) {
        if (event.pointerType !== "touch" && controlPointers.size === 0) {
          const point = pointAt(event.clientX, event.clientY);
          if (point) queueControlHover(point);
        }
        return;
      }
      const distance = layoutPixels(Math.hypot(event.clientX - gesture.startX, event.clientY - gesture.startY));
      // A hand click wobbles a few pixels; only a deliberate move becomes a drag.
      if (distance > 8) gesture.moved = true;
      if (gesture.pointerType === "touch") {
        if (!gesture.scrolling && distance > 10) gesture.scrolling = true;
        if (gesture.scrolling) {
          event.preventDefault();
          const point = pointAt(gesture.lastX, gesture.lastY) || pointAt(event.clientX, event.clientY);
          const scale = controlScale();
          const dx = (gesture.lastX - event.clientX) * scale.x;
          const dy = (gesture.lastY - event.clientY) * scale.y;
          if (point && (dx || dy)) queueControlScroll(point, dx, dy);
        }
      }
      gesture.lastX = event.clientX;
      gesture.lastY = event.clientY;
    }, {passive: false});

    stage.addEventListener("pointerup", event => {
      if (!controlGesture && isOverlayTarget(event.target)) return;
      controlPointers.delete(event.pointerId);
      const gesture = controlGesture;
      if (!gesture || gesture.pointerId !== event.pointerId) return;
      controlGesture = null;
      try { stage.releasePointerCapture(event.pointerId); } catch { /* not captured */ }
      if (!controlReady()) return;
      // Without the frame's CSS viewport, a click/drag cannot be mapped safely;
      // refuse it and tell the Owner to wait for the next frame.
      if (!frameViewportReady()) {
        missingViewportNotice();
        return;
      }
      if (gesture.viewportWidth !== state.frameViewportWidth || gesture.viewportHeight !== state.frameViewportHeight) return;
      const startPoint = gesture.startPoint;
      const endPoint = pointAt(event.clientX, event.clientY);
      if (gesture.pointerType === "touch") {
        if (gesture.scrolling) {
          wheelFraction = null;
          return;
        }
        const distance = layoutPixels(Math.hypot(event.clientX - gesture.startX, event.clientY - gesture.startY));
        if (!startPoint || distance > 12) return;
        if (Date.now() - gesture.startedAt >= 500) {
          // Long press is the touch equivalent of the right mouse button.
          queueControlClick(startPoint, "context_click", "touch");
          return;
        }
        queueControlClick(startPoint, "click", "touch");
        return;
      }
      if (gesture.button === 2) {
        // contextmenu may fire before pointerup (Linux/macOS) or after
        // (Windows). contextQueued covers the first order regardless of how
        // long the button was held; contextHandledAt covers the second.
        if (!gesture.contextQueued && !gesture.moved && startPoint) {
          contextHandledAt = Date.now();
          queueControlClick(startPoint, "context_click", "mouse");
        } else {
          contextHandledAt = Date.now();
        }
        return;
      }
      // A contextmenu already consumed this gesture (macOS ctrl+left-click);
      // do not also send the normal click.
      if (gesture.contextQueued) return;
      if (!startPoint || !endPoint) return;
      if (gesture.moved || layoutPixels(Math.hypot(event.clientX - gesture.startX, event.clientY - gesture.startY)) > 8) {
        lastClick = null;
        if (Math.hypot(endPoint.x - startPoint.x, endPoint.y - startPoint.y) > 4) {
          enqueueControl({
            kind: "drag", x: startPoint.x, y: startPoint.y,
            to_x: endPoint.x, to_y: endPoint.y,
          });
        }
        return;
      }
      queueControlClick(startPoint, "click", "mouse");
    });

    stage.addEventListener("lostpointercapture", event => {
      if (controlGesture?.pointerId === event.pointerId) {
        controlGesture = null;
        controlPointers.clear();
      }
    });
    stage.addEventListener("pointercancel", () => {
      controlGesture = null;
      controlPointers.clear();
      wheelFraction = null;
    });
    stage.addEventListener("contextmenu", event => {
      if (isOverlayTarget(event.target)) return;
      event.preventDefault();
      if (!controlReady()) return;
      if (!frameViewportReady()) {
        missingViewportNotice();
        return;
      }
      const gesture = controlGesture;
      if (gesture) {
        // Linux/macOS can fire contextmenu while the button is still down.
        // Claim the gesture once; pointerup then only records the timestamp.
        const rightButton = gesture.button === 2;
        const macControlClick = gesture.button === 0 && event.ctrlKey;
        if ((!rightButton && !macControlClick) || gesture.contextQueued || gesture.moved) return;
        const point = pointAt(event.clientX, event.clientY);
        if (!point) return;
        gesture.contextQueued = true;
        contextHandledAt = Date.now();
        queueControlClick(point, "context_click", "mouse");
        return;
      }
      // Windows can fire it after pointerup. The pointerup path already set
      // contextHandledAt for a right-button gesture; do not queue a second one.
      if (Date.now() - contextHandledAt < 250) return;
      const point = pointAt(event.clientX, event.clientY);
      if (!point) return;
      contextHandledAt = Date.now();
      queueControlClick(point, "context_click", "mouse");
    });
    stage.addEventListener("dragstart", event => event.preventDefault());
    stage.addEventListener("wheel", event => {
      if (isOverlayTarget(event.target)) return;
      if (!controlReady()) return;
      // Ctrl/Cmd+wheel is the Owner zooming the panel, not page input.
      if (event.ctrlKey || event.metaKey) return;
      event.preventDefault();
      if (!frameViewportReady()) {
        missingViewportNotice();
        return;
      }
      const point = pointAt(event.clientX, event.clientY);
      if (!point || (!event.deltaX && !event.deltaY)) return;
      const scale = event.deltaMode === 1 ? 16 : event.deltaMode === 2 ? stage.clientHeight : 1;
      queueControlScroll(point, event.deltaX * scale, event.deltaY * scale);
    }, {passive: false});

    // A composition can end after the panel has replaced this sink for
    // another tab. Neither the commit nor its trailing input may follow it.
    const target = streamKey();
    const acceptsInput = (text = true) => {
      if (target !== streamKey() || container.querySelector("#desktop-browser-input") !== sink) return false;
      if (controlReady(text)) return true;
      if (state.controlMode && !paused && !disposed) controlNotice("正在切换画面，输入未发送");
      return false;
    };
    sink.addEventListener("keydown", event => {
      if (!acceptsInput()) {
        event.preventDefault();
        return;
      }
      if (event.key === "Escape" && event.shiftKey) {
        event.preventDefault();
        event.stopPropagation();
        exitControlMode("已退出控制模式");
        paint();
        return;
      }
      const command = browserKeyCommand(event);
      if (!command) return;
      event.preventDefault();
      event.stopPropagation();
      if (command.kind === "text") sendControlText(command.text);
      else if (acceptsInput(false)) enqueueControl({kind: "key", keys: command.keys});
    });
    sink.addEventListener("input", event => {
      if (!acceptsInput()) { sink.value = ""; return; }
      if (controlComposing) return;
      const input = event as InputEvent;
      const data = String(input.data || "");
      const inputType = String(input.inputType || "");
      // The sink is a transport, never a local editor.
      sink.value = "";
      if (data) {
        if (controlCompositionDone.text === data && Date.now() - controlCompositionDone.at < 150) return;
        sendControlText(data);
        return;
      }
      if (!acceptsInput(false)) return;
      if (inputType === "deleteContentBackward") enqueueControl({kind: "key", keys: ["Backspace"]});
      else if (inputType === "deleteContentForward") enqueueControl({kind: "key", keys: ["Delete"]});
      else if (inputType === "insertLineBreak" || inputType === "insertParagraph") {
        enqueueControl({kind: "key", keys: ["Enter"]});
      }
    });
    sink.addEventListener("compositionstart", () => {
      if (acceptsInput()) controlComposing = true;
    });
    sink.addEventListener("compositionend", event => {
      if (!acceptsInput()) return;
      const commit = controlComposing;
      controlComposing = false;
      const text = String(event.data || sink.value || "");
      sink.value = "";
      controlCompositionDone = {text, at: Date.now()};
      if (commit && text) sendControlText(text);
    });
    sink.addEventListener("paste", event => {
      event.preventDefault();
      if (!acceptsInput(false)) return;
      const text = event.clipboardData?.getData("text/plain") || "";
      sendControlText(text, true);
    });
    sink.addEventListener("focus", () => {
      controlFocusWanted = true;
    });
    sink.addEventListener("blur", () => {
      if (document.activeElement !== sink) controlFocusWanted = false;
    });
  };

  const resolvedAutoOpenProfileID = (): string => {
    if (state.profiles.length === 1) return state.profiles[0].id;
    if (state.autoOpenProfileID && state.profiles.some(p => p.id === state.autoOpenProfileID)) return state.autoOpenProfileID;
    if (state.profileID && state.profiles.some(p => p.id === state.profileID)) return state.profileID;
    return state.profiles[0]?.id || "";
  };

  const saveAutoOpen = async (enabled: boolean, profileID: string): Promise<void> => {
    if (readOnly || state.autoOpenSaving) return;
    if (enabled && !profileID) {
      notify("error", windowText("请先选择浏览器 Profile", "Select a browser profile first"));
      paint();
      return;
    }
    const prevEnabled = state.autoOpenEnabled;
    const prevProfileID = state.autoOpenProfileID;
    state.autoOpenSaving = true;
    state.autoOpenEnabled = enabled;
    if (profileID) state.autoOpenProfileID = profileID;
    paint();
    try {
      const result = await api.updateTaskBrowserAutoOpen(taskID, {enabled, profile_id: profileID});
      if (disposed) return;
      state.autoOpenEnabled = Boolean(result.auto_open?.enabled);
      if (result.auto_open?.profile_id) state.autoOpenProfileID = result.auto_open.profile_id;
      notify("notice", state.autoOpenEnabled
        ? windowText("已允许 Agent 按需打开共享浏览器", "Agent on-demand browser enabled")
        : result.has_active_session
          ? windowText("已关闭按需打开，当前会话保持运行", "On-demand disabled; active session stays open")
          : windowText("已关闭按需打开共享浏览器", "Agent on-demand browser disabled"));
    } catch (error) {
      if (disposed) return;
      state.autoOpenEnabled = prevEnabled;
      state.autoOpenProfileID = prevProfileID;
      notify("error", errorDetails(error).message);
    } finally {
      state.autoOpenSaving = false;
      if (!disposed) paint();
    }
  };

  const autoOpenBarHTML = (): string => {
    const profileID = resolvedAutoOpenProfileID();
    const disabled = readOnly || state.autoOpenSaving || (!state.autoOpenEnabled && !state.profiles.length);
    const label = windowText("允许 Agent 按需打开", "Allow Agent to open on demand");
    const picker = state.profiles.length === 1
      ? `<span id="desktop-browser-auto-open-profile-name" class="desktop-browser-auto-open-single">${escapeHTML(state.profiles[0].name)}</span>`
      : state.profiles.length > 1
        ? `<select id="desktop-browser-auto-open-profile" aria-label="${escapeHTML(windowText("按需打开使用的 Profile", "Profile for on-demand browser"))}" ${readOnly || state.autoOpenSaving ? "disabled" : ""}>${state.profiles.map(p => `<option value="${escapeHTML(p.id)}" ${p.id === profileID ? "selected" : ""}>${escapeHTML(p.name)}</option>`).join("")}</select>`
        : `<span class="desktop-browser-auto-open-single">${escapeHTML(windowText("暂无可用 Profile", "No profile available"))}</span>`;
    return `<div class="desktop-browser-auto-open" role="group" aria-label="${escapeHTML(label)}">
      <label class="desktop-browser-auto-open-toggle"><input type="checkbox" id="desktop-browser-auto-open-toggle" ${state.autoOpenEnabled ? "checked" : ""} ${disabled ? "disabled" : ""}><span>${escapeHTML(label)}</span></label>
      ${picker}
    </div>`;
  };

  const bindControl = (): void => {
    const autoOpenToggle = container.querySelector<HTMLInputElement>("#desktop-browser-auto-open-toggle");
    autoOpenToggle?.addEventListener("change", () => {
      if (readOnly || state.autoOpenSaving) return;
      void saveAutoOpen(Boolean(autoOpenToggle.checked), resolvedAutoOpenProfileID());
    });
    const autoOpenProfile = container.querySelector<HTMLSelectElement>("#desktop-browser-auto-open-profile");
    autoOpenProfile?.addEventListener("change", () => {
      if (readOnly || state.autoOpenSaving) return;
      const nextProfileID = autoOpenProfile.value;
      state.autoOpenProfileID = nextProfileID;
      if (state.autoOpenEnabled) {
        void saveAutoOpen(true, nextProfileID);
      } else {
        paint();
      }
    });
    container.querySelector("#desktop-browser-retry")?.addEventListener("click", () => {
      if (!state.loading) void reload();
    });
    container.querySelector("#desktop-browser-frame-activate")?.addEventListener("click", () => {
      const grant = state.grant;
      const tab = selectedTab();
      if (grant && tab) void activateAndRetryFrame(grant.id, tab.id, true);
    });
    container.querySelector("#desktop-browser-newtab")?.addEventListener("click", () => {
      if (!state.binding) void openStartPage();
    });
    container.querySelector("#desktop-browser-bookmarks-more")?.addEventListener("click", () => {
      if (!state.grant) return;
      if (state.bookmarksMenu) closeBookmarksMenu();
      else openBookmarksMenu("all", "", {kind: "more"});
    });
    container.querySelector("#desktop-browser-bookmarks-menu-close")?.addEventListener("click", () => {
      closeBookmarksMenu();
    });
    const urlInput = container.querySelector<HTMLInputElement>("#desktop-browser-url");
    urlInput?.addEventListener("input", () => {
      state.urlDraft = urlInput.value;
    });
    container.querySelector("#desktop-browser-open-form")?.addEventListener("submit", event => {
      event.preventDefault();
      if (!state.binding) void openPage();
    });
    container.querySelectorAll<HTMLElement>("[data-browser-tab]").forEach(button => {
      button.addEventListener("click", () => {
        const tabID = button.dataset.browserTab || "";
        if (tabID === state.selectedTabID) return;
        invalidateStateSync();
        lastManualSelectAt = Date.now();
        // Input aimed at the previous page must never land on the new tab.
        resetControlInput();
        state.controlNotice = "";
        state.frameViewportWidth = 0;
        state.frameViewportHeight = 0;
        state.selectedTabID = tabID;
        state.frameError = "";
        state.frameLive = false;
        autoActivatedStreamKey = "";
        frameFailureCount = 0;
        const tab = selectedTab();
        if (tab && document.activeElement?.id !== "desktop-browser-url") state.urlDraft = tab.url;
        paint();
        startStream();
        if (state.grant) {
          const grantID = state.grant.id;
          const expectedKey = browserPreviewStreamKey(grantID, tabID);
          autoActivatedStreamKey = expectedKey;
          activatingTabKey = expectedKey;
          void api.activateTaskBrowserTab(grantID, tabID).then(() => {
            if (activatingTabKey === expectedKey) activatingTabKey = "";
            if (!disposed && !paused && current() && streamKey() === expectedKey
              && !state.frameLive && !frameAbort && terminalStreamKey !== expectedKey) {
              state.frameError = "";
              frameFailureCount = 0;
              frameDelay = BROWSER_FRAME_MIN_DELAY_MS;
              paintFrameStatus();
              schedule(0);
            }
          }).catch(error => {
            if (activatingTabKey === expectedKey) activatingTabKey = "";
            const details = errorDetails(error);
            state.error = details.message;
            paint();
          });
        }
      });
    });
    container.querySelectorAll<HTMLElement>("[data-browser-tab-close]").forEach(button => {
      button.addEventListener("click", event => {
        event.stopPropagation();
        const tabID = button.dataset.browserTabClose || "";
        if (!state.binding && tabID) void closeTab(tabID);
      });
    });
    container.querySelectorAll<HTMLElement>("[data-browser-bookmark-index]").forEach(button => {
      button.addEventListener("click", () => {
        const index = Number.parseInt(button.dataset.browserBookmarkIndex || "", 10);
        const bookmark = Number.isInteger(index) && index >= 0 ? state.bookmarks[index] : undefined;
        const target = bookmark?.url || "";
        state.bookmarksMenu = "";
        state.bookmarksMenuFolder = "";
        bookmarkMenuReturnFocus = null;
        if (!state.binding && target) void openPage(target);
      });
    });
    container.querySelectorAll<HTMLElement>("[data-browser-bookmark-folder]").forEach(button => {
      button.addEventListener("click", () => {
        const folder = button.dataset.browserBookmarkFolder || "";
        openBookmarksMenu("folder", folder, {kind: "folder", folder});
      });
    });
    container.querySelectorAll<HTMLElement>("[data-browser-bookmark-menu-folder]").forEach(button => {
      button.addEventListener("click", () => {
        const folder = button.dataset.browserBookmarkMenuFolder || "";
        openBookmarksMenu("folder", folder, {kind: "folder", folder});
      });
    });
    container.querySelector("#desktop-browser-control-toggle")?.addEventListener("click", () => {
      toggleControlMode();
    });
    container.querySelector("#desktop-browser-keyboard")?.addEventListener("click", () => {
      // On touch this button is the only way to open the soft keyboard; the
      // same button closes it again so the page is not permanently covered.
      const sink = container.querySelector<HTMLTextAreaElement>("#desktop-browser-input");
      if (sink && document.activeElement === sink) {
        controlFocusWanted = false;
        sink.blur();
        return;
      }
      focusControlInput(true);
    });
    const fullscreenButton = container.querySelector<HTMLButtonElement>("#desktop-browser-fullscreen");
    fullscreenButton?.addEventListener("pointerdown", event => {
      event.stopPropagation();
    });
    fullscreenButton?.addEventListener("click", event => {
      event.stopPropagation();
      setStageFullscreen(!state.stageFullscreen);
    });
    bindControlSurface();
  };

  const selectorHTML = (session: BrowserSession | null): string => {
    const busy = state.loading || state.binding;
    const noProfiles = !state.profiles.length;
    const hostDown = Boolean(state.host && !state.host.available);
    const heldByOther = !state.grant && Boolean(state.inUseProfileID) && state.inUseProfileID === state.profileID;
    const sharedOnly = Boolean(state.profiles.find(p => p.id === state.profileID)?.shared_windows);
    // One Owner-facing switch. On creates the continuous grant (defaulting to
    // shared_window when supported); off releases it.
    const releaseLabel = nextProfileID ? windowText("关闭当前共享", "Stop current share") : tr("关闭共享浏览器");
    const primary = state.grant
      ? `<button type="button" id="desktop-browser-release" class="primary desktop-browser-control" ${busy ? "disabled" : ""}>${releaseLabel}</button>`
      : `<button type="button" id="desktop-browser-attach" class="primary desktop-browser-control" ${busy || noProfiles || hostDown || heldByOther || (sharedOnly && !state.supportsWindows) ? "disabled" : ""}>${icon("link")}<span>${tr("共享浏览器")}</span></button>`;
    const refresh = windowText("刷新浏览器状态", "Refresh browser status");
    const selection = nextProfileID || state.profileID;
    return `
      <div class="desktop-browser-toolbar" role="group" aria-label="${tr("共享浏览器")}">
        <label class="desktop-window-label desktop-browser-profile-label"><span>Profile</span><select id="desktop-browser-profile" aria-label="${windowText("浏览器 Profile", "Browser profile")}" ${busy || noProfiles ? "disabled" : ""}>${profileOptions(state.profiles, selection)}</select></label>
        <button type="button" id="desktop-browser-refresh" class="icon-button" title="${refresh}" aria-label="${refresh}" ${busy ? "disabled" : ""}>${icon("refresh")}</button>
        ${primary}
      </div>
      ${state.profiles.length ? `<p class="browser-profile-scope"><strong>${t(state.grant ? "browser.granted" : "browser.candidate")}</strong> · <span data-i18n-ignore>${escapeHTML(state.profiles.find(profile => profile.id === state.profileID)?.name || "—")}</span> · ${nextProfileID ? windowText("关闭当前共享后，可共享所选 Profile。", "Stop current sharing before sharing the selected profile.") : t("browser.reuse")}</p>` : ""}
      <p id="desktop-browser-status" class="desktop-browser-status" data-tone="${statusTone(state, session)}" role="status">${escapeHTML(statusText(state, session))}</p>`;
  };

  const controlHTML = (session: BrowserSession | null): string => {
    if (!state.grant) {
      // Before the first status read lands there is no basis for "create a
      // Profile" or "host down"; avoid a misleading flash in the main panel.
      if (state.loading && !state.host) {
        return `<p class="desktop-empty" role="status" aria-busy="true">${windowText("正在读取浏览器状态…", "Reading browser status…")}</p>`;
      }
      const noProfiles = !state.profiles.length;
      const hostDown = Boolean(state.host && !state.host.available);
      const title = noProfiles ? windowText("创建一个浏览器 Profile", "Create a browser profile") : hostDown ? windowText("重新连接浏览器宿主", "Reconnect to the browser host") : windowText("还没有开启浏览器共享", "Browser sharing is off");
      const hint = noProfiles
        ? windowText("创建后即可选择 Profile、开启共享并查看实时画面。", "Choose a profile to share it and see the live preview.")
        : hostDown ? windowText("确认 AHA2 的浏览器宿主进程正在运行，然后重新检测。", "Check that the AHA2 browser host is running, then retry.")
          : windowText("在上方选择 Profile 并开启共享，即可查看标签页和实时画面。", "Select a profile above and start sharing to see tabs and a live preview.");
      const action = noProfiles
        ? `<a class="desktop-browser-cta" data-view-link href="#resources?tab=browser">${windowText("前往资源页创建 Profile", "Create profile in Resources")}</a>`
        : hostDown
          ? `<button type="button" id="desktop-browser-retry" class="desktop-browser-cta">${windowText("重新检测浏览器宿主", "Retry browser host")}</button>`
          : "";
      return `${autoOpenBarHTML()}<div class="desktop-browser-empty-state" role="note">
        ${icon("browser")}
        <strong>${title}</strong>
        <p>${hint}</p>
        ${action}
      </div>`;
    }
    const tabs = state.tabs.length
      ? state.tabs.map(tab => {
        const selected = tab.id === state.selectedTabID;
        const host = tabHost(tab.url);
        // Only the page currently shown in the preview is "当前". Both the
        // preview and this strip read state.selectedTabID, so they cannot
        // diverge. The host's `active`/`focused` flags describe the real
        // windows and must never produce several "当前" labels or highlights.
        return `<li class="desktop-browser-tab-item ${selected ? "active" : ""}" data-browser-tab-item="${escapeHTML(tab.id)}">
          <button type="button" class="desktop-browser-tab ${selected ? "active" : ""}" data-browser-tab="${escapeHTML(tab.id)}" aria-pressed="${selected}" ${selected ? 'aria-current="page"' : ""} title="${escapeHTML(tab.url)}">
            ${faviconMark(tab.url, "desktop-browser-tab-favicon")}
            <span class="desktop-browser-tab-title">${escapeHTML(tab.title || host || "未命名页面")}</span>
            <span class="desktop-browser-tab-origin" title="页面来源">${tab.origin === "owner" ? "Owner" : "Agent"}</span>
          </button>
          <button type="button" class="icon-button desktop-browser-tab-close" data-browser-tab-close="${escapeHTML(tab.id)}" title="关闭页面" aria-label="关闭页面 ${escapeHTML(tab.title || host)}">${icon("close")}</button>
        </li>`;
      }).join("")
      : `<li class="desktop-empty desktop-browser-tabs-empty">当前没有打开的页面</li>`;
    const busy = state.binding;
    const menuOpen = Boolean(state.bookmarksMenu);
    return `<div class="desktop-browser-shell">
      ${autoOpenBarHTML()}
      <div class="desktop-browser-tabstrip" role="group" aria-label="浏览器标签页">
        <ul id="desktop-browser-tabs" class="desktop-browser-tabs" aria-label="浏览器页面">${tabs}</ul>
        <button type="button" id="desktop-browser-newtab" class="desktop-browser-newtab" title="新建标签页（AHA 开始页）" aria-label="新建标签页" ${busy ? "disabled" : ""}>${icon("plus")}</button>
      </div>
      <form id="desktop-browser-open-form" class="desktop-browser-open">
        <input id="desktop-browser-url" type="text" inputmode="url" placeholder="输入网址或搜索" aria-label="地址与搜索" value="${escapeHTML(state.urlDraft)}" ${busy ? "disabled" : ""} autocomplete="off" spellcheck="false">
        <button type="submit" ${busy ? "disabled" : ""}>打开</button>
      </form>
      <div class="desktop-browser-bookmarkbar" id="desktop-browser-bookmarkbar">
        <div class="desktop-browser-bookmark-items" id="desktop-browser-bookmarks">${bookmarkBarHTML(state.bookmarks, state.bookmarksLoading, state.bookmarksError)}</div>
        <button type="button" id="desktop-browser-bookmarks-more" class="icon-button desktop-browser-bookmarks-more" title="更多收藏" aria-label="更多收藏" aria-expanded="${menuOpen}" hidden>${icon("chevron-down")}</button>
        ${bookmarkMenuHTML(state)}
      </div>
      <div class="desktop-browser-controlbar" role="group" aria-label="页面控制">
        <button type="button" id="desktop-browser-control-toggle" class="desktop-browser-control-toggle" aria-pressed="${state.controlMode}" title="${state.controlMode ? "退出控制模式，回到只读浏览" : "打开控制模式后可点击、输入和滚动页面"}" ${controlCapable() && !(state.host && !state.host.available) && state.tabs.length ? "" : "disabled"}>${state.controlMode ? "退出控制" : "控制页面"}</button>
        <span id="desktop-browser-control-hint" class="desktop-browser-control-hint" role="status" aria-live="polite" title="${escapeHTML(controlHintText())}">${escapeHTML(controlHintText())}</span>
        <button type="button" id="desktop-browser-keyboard" class="desktop-browser-keyboard" title="打开输入键盘" ${state.controlMode ? "" : "hidden"}>键盘输入</button>
      </div>
      <figure class="desktop-browser-preview" data-control="${state.controlMode ? "on" : "off"}">
        <div id="desktop-browser-stage" class="desktop-browser-frame-stage">
          <div class="desktop-stage-overlay" data-stage-overlay="browser">
            <span id="desktop-browser-fullscreen-status" class="desktop-stage-overlay-status" role="status" hidden></span>
            <button type="button" id="desktop-browser-fullscreen" class="desktop-stage-fullscreen-btn" title="${escapeHTML(t("desktop.pictureFullscreen"))}" aria-label="${escapeHTML(t("desktop.pictureFullscreen"))}" aria-pressed="false">${icon("expand")}</button>
          </div>
          <img id="desktop-browser-frame" alt="${state.controlMode ? "内置浏览器画面，控制模式" : "内置浏览器只读画面"}" draggable="false" hidden>
          <div id="desktop-browser-frame-empty" class="desktop-browser-frame-empty" role="status">
            <span id="desktop-browser-frame-empty-text">${escapeHTML(frameStatusText())}</span>
            <button type="button" id="desktop-browser-frame-activate" class="desktop-browser-frame-retry" hidden>${windowText("切换到该标签页 / 重试画面", "Switch to tab / Retry preview")}</button>
          </div>
          ${state.controlMode ? '<textarea id="desktop-browser-input" class="desktop-browser-input" aria-label="页面键盘输入，按键将发送到当前页面" autocomplete="off" autocapitalize="off" autocorrect="off" spellcheck="false"></textarea>' : ""}
        </div>
        <figcaption class="desktop-browser-statusbar">
          <span id="desktop-browser-control-status" class="desktop-browser-control-status" data-tone="${statusTone(state, session)}" title="${escapeHTML(statusText(state, session))}">${escapeHTML(controlStatusText(session))}</span>
          <span id="desktop-browser-frame-status" class="desktop-browser-frame-status" role="status" title="${state.controlMode ? "实时画面，控制模式开启" : "只读预览，不转发点击、输入或滚动"}">${escapeHTML(frameStatusText())}</span>
        </figcaption>
      </figure>
    </div>`;
  };

  // The chip a folder menu is anchored to. A chip hidden by the overflow
  // measure cannot be an anchor (or a hover target); the chevron takes over.
  const visibleFolderChip = (folder: string): HTMLElement | null =>
    [...container.querySelectorAll<HTMLElement>("[data-browser-bookmark-folder]")]
      .find(chip => chip.dataset.browserBookmarkFolder === folder && !chip.hidden) || null;

  // One overflow entry only: chips that do not fit are hidden and the "更多"
  // menu is the single way to reach them (it lists the hidden folders and the
  // bar's own URLs). The bar itself never scrolls horizontally.
  const measureBookmarkOverflow = (): void => {
    const items = container.querySelector<HTMLElement>("#desktop-browser-bookmarks");
    const more = container.querySelector<HTMLElement>("#desktop-browser-bookmarks-more");
    if (!items || !more) return;
    const chips = [...items.querySelectorAll<HTMLElement>(".desktop-browser-bookmark")];
    if (!chips.length) {
      more.hidden = true;
      state.bookmarkBarHiddenFolders = [];
      return;
    }
    more.hidden = false;
    chips.forEach(chip => { chip.hidden = false; });
    const right = items.getBoundingClientRect().right;
    let overflow = false;
    for (const chip of chips) {
      if (chip.getBoundingClientRect().right > right + 1) {
        chip.hidden = true;
        overflow = true;
      }
    }
    more.hidden = !overflow;
    // The chevron menu is built during paint, so keep the hidden-folder list
    // current for the next paint (resize, state sync, reopen). An open "all"
    // menu is refreshed right away: shrinking the panel must not leave it
    // listing only the folders that were hidden at the previous width.
    const hiddenFolders = chips
      .filter(chip => chip.hidden && chip.dataset.browserBookmarkFolder)
      .map(chip => chip.dataset.browserBookmarkFolder || "");
    const hiddenChanged = hiddenFolders.length !== state.bookmarkBarHiddenFolders.length
      || hiddenFolders.some((folder, index) => folder !== state.bookmarkBarHiddenFolders[index]);
    state.bookmarkBarHiddenFolders = hiddenFolders;
    if (hiddenChanged && state.bookmarksMenu === "all") refreshOpenBookmarksMenu();
  };

  // Anchor the popover to the clicked folder chip: its left edge, immediately
  // below the bar. A chip hidden by overflow (or the chevron itself) anchors to
  // the "更多" toggle, and the panel/viewport edge wins when they conflict.
  const positionBookmarkMenu = (): void => {
    const bar = container.querySelector<HTMLElement>("#desktop-browser-bookmarkbar");
    const menu = container.querySelector<HTMLElement>("#desktop-browser-bookmarks-menu");
    if (!bar || !menu) return;
    let anchor: HTMLElement | null = null;
    if (state.bookmarksMenu === "folder") anchor = visibleFolderChip(state.bookmarksMenuFolder);
    anchor = anchor || container.querySelector<HTMLElement>("#desktop-browser-bookmarks-more");
    const barRect = layoutRect(bar);
    const style = getComputedStyle(bar);
    const borderLeft = Number.parseFloat(style.borderLeftWidth) || 0;
    const borderTop = Number.parseFloat(style.borderTopWidth) || 0;
    const anchorRect = anchor ? layoutRect(anchor) : null;
    // Absolute children are positioned from the bar's padding box.
    const maxLeft = Math.max(0, bar.clientWidth - menu.offsetWidth);
    const desiredLeft = anchorRect && anchorRect.width
      ? anchorRect.left - (barRect.left + borderLeft)
      : maxLeft; // Chevron not measured yet: start right-aligned, then relayout.
    menu.style.left = `${Math.round(Math.min(Math.max(0, desiredLeft), maxLeft))}px`;
    menu.style.right = "auto";
    // Same origin: place the outer top edge exactly at the bar's bottom edge.
    menu.style.top = `${Math.round(barRect.height - borderTop)}px`;
    // Never let the popover poke out of the panel or the viewport. The actual
    // available space wins over the CSS preferred height; a very short window
    // gets a short, internally scrollable menu instead of a 96px minimum that
    // overflows.
    const panelRect = layoutRect(container);
    const viewportBottom = Math.min(layoutViewportHeight(), panelRect.bottom) - 8;
    const menuRect = layoutRect(menu);
    const available = Math.max(0, viewportBottom - menuRect.top);
    const preferred = Math.min(layoutViewportHeight() * 0.45, 320);
    menu.style.maxHeight = `${Math.max(0, Math.floor(Math.min(available, preferred)))}px`;
  };

  const relayoutBookmarks = (): void => {
    measureBookmarkOverflow();
    positionBookmarkMenu();
  };

  const paint = (): void => {
    if (!current()) return;
    const session = state.grant?.session || state.profiles.find(item => item.id === state.profileID)?.session || null;
    const selectedProfile = state.profiles.find(item => item.id === state.profileID);
    const selectorNode = selectorTarget();
    if (selectorNode) {
      const restorePicker = document.activeElement && document.activeElement === selectorNode.querySelector("#desktop-browser-profile");
      if (setNodeHTML(selectorNode, selectorHTML(session))) {
        bindSelector();
        if (restorePicker) selectorNode.querySelector<HTMLSelectElement>("#desktop-browser-profile")?.focus({preventScroll: true});
      }
    }
    if (setNodeHTML(container, controlHTML(session))) {
      // Replacing the captured element can lose pointerup altogether.
      controlGesture = null;
      controlPointers.clear();
      bindControl();
      // A repaint while the Owner is typing must not steal focus from the
      // address bar or drop the page input sink. Only restore the sink when it
      // owned focus before the rebuild; never focus it proactively.
      if (state.controlMode && controlFocusWanted) {
        const sink = container.querySelector<HTMLTextAreaElement>("#desktop-browser-input");
        if (sink) {
          placeControlSink(sink);
          sink.focus({preventScroll: true});
        }
      }
      // The overflow measure decides which chips (and the chevron) are
      // visible; reposition once that layout pass has run.
      requestAnimationFrame(relayoutBookmarks);
    } else {
      measureBookmarkOverflow();
    }
    positionBookmarkMenu();
    paintFrameStatus();
    syncStageFullscreenDOM();
    syncShell(session, selectedProfile?.name || "");
  };

  // Rebuild an open "all" menu after the overflow set changes. Keep the
  // keyboard position on the same folder/bookmark when it still exists.
  const refreshOpenBookmarksMenu = (): void => {
    const menu = container.querySelector<HTMLElement>("#desktop-browser-bookmarks-menu");
    if (!menu) return;
    const active = document.activeElement instanceof HTMLElement && menu.contains(document.activeElement)
      ? document.activeElement
      : null;
    const folder = active?.dataset.browserBookmarkMenuFolder || "";
    const index = active?.dataset.browserBookmarkIndex || "";
    paint();
    if (!active) return;
    const next = container.querySelector<HTMLElement>("#desktop-browser-bookmarks-menu");
    if (!next) return;
    const folderEntry = folder
      ? [...next.querySelectorAll<HTMLElement>("[data-browser-bookmark-menu-folder]")].find(button => button.dataset.browserBookmarkMenuFolder === folder)
      : null;
    const bookmarkEntry = index
      ? [...next.querySelectorAll<HTMLElement>("[data-browser-bookmark-index]")].find(button => button.dataset.browserBookmarkIndex === index)
      : null;
    (folderEntry || bookmarkEntry || next.querySelector<HTMLElement>("[data-browser-bookmark-menu-folder], [data-browser-bookmark-index]"))?.focus({preventScroll: true});
  };

  // A socket always belongs to one selected grant + tab + display generation.
  // Reconnect from the HTTP loop, never replay an unacknowledged input.
  const connectView = (grantID: string, tabID: string): boolean => {
    if (typeof window.WebSocket !== "function" || !api.csrfToken() || Date.now() < retryAfter
        || controlInFlight || controlGesture || controlQueue.length) return false;
    const url = new URL(`/api/v1/browser-grants/${encodeURIComponent(grantID)}/tabs/${encodeURIComponent(tabID)}/stream`, location.href);
    url.protocol = location.protocol === "https:" ? "wss:" : "ws:";
    let ws: WebSocket;
    try { ws = new WebSocket(url); } catch { return false; }
    socket = ws;
    ws.binaryType = "arraybuffer";
    const key = streamKey();
    const active = () => socket === ws && ws.readyState === WebSocket.OPEN && !disposed && !paused && current()
      && document.visibilityState !== "hidden" && streamKey() === key;
    const fail = () => {
      if (socket !== ws) return;
      if (!socketReady) {
        // A failed upgrade owns no input. In particular it must not clear
        // a composing IME, an outstanding HTTP request or its followers.
        window.clearTimeout(socketTimer);
        socket = null;
        ws.close();
      } else {
        const interrupted = inputSent !== inputAck || controlQueue.length;
        stopStream(true);
        if (interrupted) controlNotice("连接中断，未确认的操作不会重发，请核对页面");
      }
      // A stalled HTTP screenshot must not prevent the next WS attempt.
      window.clearTimeout(retryTimer);
      retryTimer = window.setTimeout(() => {
        retryTimer = 0;
        if (disposed || paused || !current() || document.visibilityState === "hidden"
            || socket || key !== streamKey() || terminalStreamKey === key) return;
        retryAfter = 0;
        connectView(grantID, tabID);
      }, retryDelay);
      retryAfter = Date.now() + retryDelay;
      retryDelay = Math.min(30000, retryDelay * 2);
      if (!frameAbort && !disposed && !paused && current() && document.visibilityState !== "hidden") schedule(0);
    };
    socketTimer = window.setTimeout(fail, 3000);
    ws.onclose = ws.onerror = fail;
    ws.onopen = () => {
      if (!active()) return fail();
      ws.send(JSON.stringify({type: "start", csrf: api.csrfToken(), bindDocument:true, bindEditor:true, bindPaste:true}));
    };
    let last = 0;
    ws.onmessage = async event => {
      if (!active()) return fail();
      window.clearTimeout(socketTimer);
      socketTimer = window.setTimeout(fail, 12000);
      try {
        if (typeof event.data === "string") {
          const reply = JSON.parse(event.data);
          if (reply.type === "heartbeat") {
            ws.send(JSON.stringify({type: "pong"}));
            return;
          }
          if (reply.type !== "input" || reply.seq !== inputAck + 1 || reply.seq > inputSent) return fail();
          inputAck = reply.seq;
          const pasteReceipt = inputAck === pasteSeq;
          if (pasteReceipt) pasteSeq = 0;
          if ((!pasteReceipt || pasteGeneration === controlGeneration) && reply.staleEpoch && reply.staleEpoch === observedEpoch
              && (!reply.staleEditor || reply.staleEditor === observedEditor)) {
            resetControlInput();
            controlNotice(pasteReceipt ? "粘贴目标已变化，旧粘贴已取消，请核对内容" : "画面已切换，旧操作已取消");
          }
          void pumpControl();
          return;
        }
        const data = new DataView(event.data);
        const seq = data.getUint32(0);
        const width = data.getUint16(4), height = data.getUint16(6);
        const nextEpoch = data.getUint32(8), nextEditor = data.getUint32(12);
        if (!nextEpoch || seq <= last || !width || !height) return fail();
        last = seq;
        const nextTarget = data.getUint32(16);
        if (![137, 255].includes(data.getUint8(20)) || !observeDocument(nextEpoch, nextEditor)) return fail();
        observePasteTarget(nextTarget);
        const type = data.getUint8(20) === 137 ? "image/png" : "image/jpeg";
        const next = URL.createObjectURL(new Blob([new Uint8Array(event.data, 20)], {type}));
        try {
          const decoded = new Image();
          decoded.src = next;
          await decoded.decode();
          if (!active() || seq !== last) return;
          if (nextEpoch !== observedEpoch || nextEditor !== observedEditor || nextTarget !== observedPasteTarget) return fail();
          // A resize can race a compositor callback. Never expose a frame
          // whose aspect ratio disagrees with its advertised CSS viewport.
          if (Math.abs(decoded.naturalWidth * height - decoded.naturalHeight * width) > 2 * Math.max(width, height)) {
            ws.send(JSON.stringify({type: "ack", seq}));
            return;
          }
          if (controlGesture && (controlGesture.viewportWidth !== width || controlGesture.viewportHeight !== height)) {
            controlGesture = null;
            controlPointers.clear();
          }
          if (!socketReady) {
            httpSecondClick = true;
            passiveKey = key;
            followHostSwitch = false;
            // Retire only the HTTP preview. An outstanding HTTP action
            // retains the input slot until its response settles.
            streamGeneration++;
            window.clearTimeout(frameTimer);
            frameTimer = 0;
            frameAbort?.abort();
            frameAbort = null;
          }
          const previous = frameURL;
          frameURL = next;
          state.frameViewportWidth = width;
          state.frameViewportHeight = height;
          state.frameError = "";
          state.frameLive = true;
          replacedFrame = false;
          if (state.controlNotice === BROWSER_VIEWPORT_WAITING_NOTICE) state.controlNotice = "";
          socketReady = true;
          retryDelay = 1500;
          paintFrameStatus();
          if (previous) URL.revokeObjectURL(previous);
          await new Promise(requestAnimationFrame);
          if (active() && seq === last && frameURL === next) {
            pasteTarget = nextTarget;
            if (documentEpoch !== nextEpoch || editorId !== nextEditor) {
              editorId = nextEditor;
              documentEpoch = nextEpoch;
              paintControlBar();
            }
            ws.send(JSON.stringify({type: "ack", seq}));
          }
        } finally {
          if (frameURL !== next) URL.revokeObjectURL(next);
        }
      } catch { fail(); }
    };
    return true;
  };

  const stopStream = (handoff = false): void => {
    // Pause may win the race with the first decode. It still ends the
    // initial open, including if HTTP fallback is the first reply on resume.
    if (paused || document.visibilityState === "hidden") passiveKey = streamKey();
    resetControlInput();
    const previous = socket;
    socket = null;
    socketReady = false;
    window.clearTimeout(retryTimer);
    retryTimer = 0;
    inputSent = inputAck = pasteSeq = lastKeyboardSeq = 0;
    window.clearTimeout(socketTimer);
    previous?.close();
    streamGeneration++;
    window.clearTimeout(frameTimer);
    frameTimer = 0;
    frameAbort?.abort();
    frameAbort = null;
    // During transport handoff the displayed image can still identify the
    // old document. Keep its exact binding until replacement or invalidation.
    if (handoff && state.frameLive && documentEpoch && documentEpoch === observedEpoch && frameURL) return;
    httpSecondClick = false;
    observedEpoch = documentEpoch = editorId = observedEditor = 0;
    pasteTarget = observedPasteTarget = 0;
    replacedFrame = false;
    state.frameViewportWidth = state.frameViewportHeight = 0;
    if (frameURL) URL.revokeObjectURL(frameURL);
    frameURL = "";
    const image = container.querySelector<HTMLImageElement>("#desktop-browser-frame");
    if (image) {
      image.removeAttribute("src");
      image.hidden = true;
    }
    frameSignature = "";
    frameDelay = BROWSER_FRAME_MIN_DELAY_MS;
    state.frameLive = false;
  };

  const schedule = (delay: number): void => {
    window.clearTimeout(frameTimer);
    frameTimer = 0;
    if (disposed || paused || socketReady) return;
    // Clear the id when the timer fires: `frameTimer` then means "a frame is
    // pending", which lets the sync timer restart a loop that the host-down
    // early return left unscheduled.
    frameTimer = window.setTimeout(() => { frameTimer = 0; void tick(); }, delay);
  };

  const activateAndRetryFrame = async (grantID: string, tabID: string, manual = false): Promise<void> => {
    const key = browserPreviewStreamKey(grantID, tabID);
    if (!key || disposed || paused || !current()) return;
    if (activatingTabKey === key) return;
    if (!manual && autoActivatedStreamKey === key) return;
    autoActivatedStreamKey = key;
    activatingTabKey = key;
    window.clearTimeout(frameTimer);
    frameTimer = 0;
    paintFrameStatus();
    try {
      await api.activateTaskBrowserTab(grantID, tabID);
      if (disposed || paused || !current() || streamKey() !== key) return;
      frameFailureCount = 0;
      state.frameError = "";
      terminalStreamKey = "";
      frameDelay = BROWSER_FRAME_MIN_DELAY_MS;
      paintFrameStatus();
      schedule(0);
    } catch (error) {
      if (disposed || paused || !current() || streamKey() !== key) return;
      state.frameError = errorDetails(error).message || state.frameError || "切换标签页失败";
      paintFrameStatus();
      frameDelay = 2000;
      schedule(frameDelay);
    } finally {
      if (activatingTabKey === key) {
        activatingTabKey = "";
        if (!disposed && current()) paintFrameStatus();
      }
    }
  };

  const tick = async (): Promise<void> => {
    if (disposed || paused || !current()) return;
    // Hidden pages pause the stream; the visibility handler restarts it with a
    // fresh tab sync, so a stale screenshot is never left behind.
    if (document.visibilityState === "hidden") {
      stopStream();
      invalidateStateSync();
      resetControlInput();
      controlFocusWanted = false;
      return;
    }
    const grant = state.grant;
    const tab = selectedTab();
    if (!grant || !tab || (state.host && !state.host.available)) {
      // A dead host means the last bitmap is no longer a live view; clear it
      // and let the sync timer restart the loop when the host comes back.
      if (state.host && !state.host.available) stopStream();
      paintFrameStatus();
      return;
    }
    if (socketReady) return;
    if (!socket && connectView(grant.id, tab.id) && !state.frameLive) return;
    const controller = new AbortController();
    frameAbort = controller;
    const generation = streamGeneration;
    const key = browserPreviewStreamKey(grant.id, tab.id);
    let activating = false;
    try {
      const frame = await api.browserTabFrame(grant.id, tab.id, controller.signal);
      // The owner may have switched tabs or closed the panel while this frame
      // was in flight; a stale tab screenshot must never reach the new view.
      if (disposed || paused || generation !== streamGeneration || streamKey() !== key) return;
      const nextEpoch = frame.documentEpoch || 0, nextEditor = frame.editorId || 0;
      if (!observeDocument(nextEpoch, nextEditor)) return;
      const nextTarget = frame.pasteTarget || 0;
      observePasteTarget(nextTarget);
      const buffer = new Uint8Array(await frame.blob.arrayBuffer());
      if (disposed || paused || generation !== streamGeneration || streamKey() !== key) return;
      const nextURL = URL.createObjectURL(new Blob([buffer], {type: frame.blob.type || "image/jpeg"}));
      // Decode before swapping src. A second press can arrive immediately
      // after the first HTTP action triggered a refresh.
      if (typeof Image !== "undefined") {
        const decoded = new Image();
        decoded.src = nextURL;
        try {
          await decoded.decode();
        } catch (error) {
          URL.revokeObjectURL(nextURL);
          throw error;
        }
        if (disposed || paused || generation !== streamGeneration || streamKey() !== key || nextEpoch !== observedEpoch || nextEditor !== observedEditor || nextTarget !== observedPasteTarget) {
          URL.revokeObjectURL(nextURL);
          return;
        }
      }
      const nextSignature = browserFrameSignature(buffer);
      frameDelay = nextBrowserFrameDelay(frameSignature, nextSignature, frameDelay);
      frameSignature = nextSignature;
      frameFailureCount = 0;
      state.frameLive = true;
      replacedFrame = false;
      state.frameError = "";
      // The viewport belongs to this exact image. A frame without headers is
      // not mappable: coordinate input stays paused until a valid pair arrives.
      // Invalidate at the first changed frame, even if a later frame
      // restores the original size before the owner releases the mouse.
      if (controlGesture && (controlGesture.viewportWidth !== frame.viewportWidth ||
          controlGesture.viewportHeight !== frame.viewportHeight)) {
        resetControlInput();
      }
      passiveKey = key;
      followHostSwitch = false;
      httpSecondClick = Boolean(frame.supportsSecondClick);
      state.frameViewportWidth = frame.viewportWidth;
      state.frameViewportHeight = frame.viewportHeight;
      if (frame.viewportWidth > 0 && frame.viewportHeight > 0
        && state.controlNotice === BROWSER_VIEWPORT_WAITING_NOTICE) {
        state.controlNotice = "";
      }
      const previousURL = frameURL;
      frameURL = nextURL;
      const image = container.querySelector<HTMLImageElement>("#desktop-browser-frame");
      if (image) {
        image.src = nextURL;
        image.hidden = false;
      }
      if (previousURL) URL.revokeObjectURL(previousURL);
      paintFrameStatus();
      if (nextEpoch !== documentEpoch || nextEditor !== editorId || nextTarget !== pasteTarget) {
        await new Promise(requestAnimationFrame);
        if (generation === streamGeneration && frameURL === nextURL && nextEpoch === observedEpoch && nextEditor === observedEditor && nextTarget === observedPasteTarget) {
          pasteTarget = nextTarget;
          editorId = nextEditor;
          documentEpoch = nextEpoch;
          paintControlBar();
        }
      }
    } catch (error) {
      if (disposed || paused || (error instanceof DOMException && error.name === "AbortError")) return;
      // A stale tab's 403/404/409 must not hide or stop the new tab's stream.
      if (generation !== streamGeneration) return;
      const wasLive = state.frameLive;
      state.frameLive = false;
      state.frameError = error instanceof Error ? error.message : String(error);
      const status = (error as {status?: number}).status;
      const code = String((error as {code?: string}).code || "");
      // A dead host is not a terminal answer for this tab: clearing the bitmap
      // and stopping the loop avoids hammering a host that cannot answer. The
      // tab-sync timer restarts the preview once /browser reports it healthy.
      if (status === httpStatusServiceUnavailable || code === browserHostUnavailableCode) {
        stopStream();
        paintFrameStatus();
        return;
      }
      if (status === httpStatusConflict && code === "browser_document_changed") {
        // An obsolete HTTP screenshot was retired during navigation.
        // Retry the same selection without ever activating it.
        // Allow a single immediate acquisition after a discarded image.
        // Continuous navigation must not turn this into a polling loop.
        frameDelay = replacedFrame ? BROWSER_FRAME_MIN_DELAY_MS : 0;
        replacedFrame = true;
        resetComposite();
        passiveKey = key;
        retryAfter = 0;
        paintFrameStatus();
        return;
      }
      if (status === httpStatusConflict && code === browserTabNotActiveCode) {
        // A host-side switch must not be undone by auto-activating the
        // old viewer during fallback. Follow the host's selection instead.
        if (passiveKey === key) {
          followHostSwitch = true;
          stopStream();
          paintFrameStatus();
          schedule(2000);
          void syncState();
          return;
        }
        // A background tab cannot be captured until brought to front. Try a
        // one-shot activation automatically before falling back to retry.
        paintFrameStatus();
        if (autoActivatedStreamKey !== key && activatingTabKey !== key) {
          activating = true;
          void activateAndRetryFrame(grant.id, tab.id, false);
          return;
        }
        frameDelay = 2000;
        return;
      }
      // Revoked/closed/wrong-session answers are terminal for the preview; do
      // not keep hammering the API until the owner refreshes or the tab/lease
      // changes. A closed tab is removed immediately and the next page (or the
      // explicit empty state) takes over.
      if (status === httpStatusForbidden || status === httpStatusNotFound || status === httpStatusConflict || status === httpStatusGone) {
        const closed = status === httpStatusNotFound || status === httpStatusGone;
        if (closed) {
          state.tabs = state.tabs.filter(item => item.id !== tab.id);
          state.selectedTabID = browserFollowTabID(state.tabs, "", false);
          state.frameError = "";
          state.urlDraft = selectedTab()?.url || "";
        }
        stopStream();
        // The terminal answer belongs to the tab that just failed, never to the
        // next tab we switch to after a close.
        terminalStreamKey = closed ? "" : `${grant.id}:${tab.id}`;
        paint();
        if (closed && selectedTab()) startStream();
        void syncState();
        return;
      }
      frameFailureCount++;
      paintFrameStatus();
      // A 502/frame failure on an unactivated headless tab can also recover by
      // bringing the tab to front once; guard with autoActivatedStreamKey.
      if ((status === 502 || code === "browser_frame_failed" || (status !== undefined && status >= 500))
        && passiveKey !== key && autoActivatedStreamKey !== key && activatingTabKey !== key
        && (!wasLive || frameFailureCount >= 2)) {
        activating = true;
        void activateAndRetryFrame(grant.id, tab.id, false);
        return;
      }
      frameDelay = 2000;
    } finally {
      if (frameAbort === controller) frameAbort = null;
      // A tab switch, panel close or visibility pause bumps the generation;
      // the stale loop must not schedule another frame.
      if (!disposed && !paused && !activating && generation === streamGeneration) schedule(frameDelay);
    }
  };

  const startStream = (): void => {
    // Pausing or refreshing a viewer never grants permission to bring
    // the previous tab back if the host has since selected another one.
    if (passiveKey !== streamKey()) passiveKey = "";
    followHostSwitch = false;
    stopStream();
    terminalStreamKey = "";
    frameFailureCount = 0;
    if (disposed || paused || !current() || !state.grant || !selectedTab() || (state.host && !state.host.available)) {
      paintFrameStatus();
      return;
    }
    state.frameError = "";
    paintFrameStatus();
    schedule(0);
  };

  const loadBookmarks = async (grant: BrowserTaskGrant): Promise<void> => {
    const request = ++bookmarkRequest;
    state.bookmarksLoading = true;
    state.bookmarksError = "";
    paint();
    try {
      const result = await api.taskBrowserBookmarks(grant.id);
      if (request !== bookmarkRequest || state.grant?.id !== grant.id) return;
      state.bookmarks = result.bookmarks || [];
    } catch (error) {
      if (request !== bookmarkRequest || state.grant?.id !== grant.id) return;
      state.bookmarks = [];
      state.bookmarksError = errorDetails(error).message;
    } finally {
      if (request === bookmarkRequest) {
        state.bookmarksLoading = false;
        state.bookmarksLoaded = true;
        paint();
      }
    }
  };

  interface AppliedBrowserState {
    changed: boolean;
    grantChanged: boolean;
    selectionChanged: boolean;
    tabsChanged: boolean;
    setChanged: boolean;
  }

  // Shared by the explicit load and the tab-sync timer so both paths agree on
  // how grants, tabs and the preview selection are derived from one read.
  const applyBrowserState = (data: TaskBrowserState): AppliedBrowserState => {
    const beforeGrant = state.grant?.id || "";
    const beforeTabsError = state.tabsError;
    const beforeIDs = state.tabs.map(tab => tab.id).join("\n");
    const beforeTabs = state.tabs.map(tab => `${tab.id}|${tab.url}|${tab.title}|${tab.active ? 1 : 0}|${tab.focused ? 1 : 0}`).join("\n");
    const beforeProfile = state.profileID;
    const beforeSharing = state.profiles.map(p => [p.lease_task_id, p.shared_windows].join("/")).join(",");
    const beforeHost = state.host ? `${state.host.available}|${installedBrowsers(state.host).join(",")}|${displayLabel(state.host, state.profileID)}|${state.host.code || ""}` : "";
    const beforeControl = state.controlMode;
    const beforeAutoOpen = `${state.autoOpenEnabled ? 1 : 0}|${state.autoOpenProfileID}`;

    state.supportsWindows = data.supports_windows === true;
    state.profiles = data.profiles || [];
    state.host = data.host || null;
    if (data.auto_open && !state.autoOpenSaving) {
      state.autoOpenEnabled = Boolean(data.auto_open.enabled);
      const serverProfile = String(data.auto_open.profile_id || "");
      if (serverProfile && state.profiles.some(item => item.id === serverProfile)) {
        state.autoOpenProfileID = serverProfile;
      } else if (!state.profiles.some(item => item.id === state.autoOpenProfileID)) {
        state.autoOpenProfileID = "";
      }
    }
    const active = (data.grants || []).find(grant => grant.status === "active") || null;
    state.grant = active;
    // The server supplies only pages in this grant's scope.
    state.tabsError = active ? (data.tabs_error || "") : "";
    if (!active || active.id !== beforeGrant || !state.tabsError) {
      state.tabs = active ? (data.tabs || []) : [];
    }
    if (active) state.inUseProfileID = "";
    if (active && active.id !== beforeGrant) {
      state.bookmarks = [];
      state.bookmarksLoaded = false;
      state.bookmarksError = "";
      state.bookmarksMenu = "";
      state.urlDraft = "";
      state.pendingStartPageGrantID = "";
    }
    if (!active) {
      state.bookmarksLoaded = false;
      state.bookmarksMenu = "";
    }
    if (active) state.profileID = active.profile_id;
    if (!active || active.id !== beforeGrant || !state.profiles.some(item => item.id === nextProfileID)) nextProfileID = "";
    if (!state.profiles.some(item => item.id === state.profileID)) {
      state.profileID = active?.profile_id || state.profiles[0]?.id || "";
    }
    if (!state.profiles.some(item => item.id === state.autoOpenProfileID)) {
      state.autoOpenProfileID = state.profileID || state.profiles[0]?.id || "";
    }
    if (!active) {
      const profile = state.profiles.find(item => item.id === state.profileID);
      state.inUseProfileID = profile?.lease_task_id ? profile.id : "";
    }
    // A tab click in the panel is optimistic until the host confirms it; do
    // not let a sync that started earlier pull the selection back.
    const followActive = !state.tabsError && (followHostSwitch ||
      (state.host?.session_modes?.[state.profileID] !== "headless" && Date.now() - lastManualSelectAt > 2500));
    const nextSelected = browserFollowTabID(state.tabs, state.selectedTabID, followActive);
    const selectionChanged = nextSelected !== state.selectedTabID;
    if (selectionChanged) {
      // Input aimed at the previous page must never land on the new tab.
      resetControlInput();
      state.controlNotice = "";
      state.frameViewportWidth = 0;
      state.frameViewportHeight = 0;
      state.selectedTabID = nextSelected;
      state.frameError = "";
      state.frameLive = false;
      terminalStreamKey = "";
      autoActivatedStreamKey = "";
      frameFailureCount = 0;
    }
    if (active && active.id !== beforeGrant) {
      resetControlInput();
      state.controlNotice = "";
      state.frameViewportWidth = 0;
      state.frameViewportHeight = 0;
      autoActivatedStreamKey = "";
      frameFailureCount = 0;
    }
    // A revoked/expired/transferred lease or a dead host drops the mode back
    // to read-only immediately; pending input is cleared, never replayed.
    if (state.host && !state.host.available) stopStream();
    if (state.controlMode) {
      if (!active) exitControlMode("浏览器共享已结束，已退出控制模式");
      else if (!controlCapable()) exitControlMode("操作权限已撤销，已退出控制模式");
      else if (active.id !== beforeGrant) exitControlMode("浏览器共享已更换，已退出控制模式");
      else if (state.host && !state.host.available) exitControlMode("浏览器宿主不可用，已退出控制模式");
    }
    const selected = selectedTab();
    if (selected && document.activeElement?.id !== "desktop-browser-url") state.urlDraft = selected.url;
    const afterIDs = state.tabs.map(tab => tab.id).join("\n");
    const afterTabs = state.tabs.map(tab => `${tab.id}|${tab.url}|${tab.title}|${tab.active ? 1 : 0}|${tab.focused ? 1 : 0}`).join("\n");
    const afterHost = state.host ? `${state.host.available}|${installedBrowsers(state.host).join(",")}|${displayLabel(state.host, state.profileID)}|${state.host.code || ""}` : "";
    onStateChange?.(data);
    return {
      changed: beforeGrant !== (active?.id || "") || beforeTabs !== afterTabs
        || selectionChanged || beforeProfile !== state.profileID || beforeHost !== afterHost
        || beforeSharing !== state.profiles.map(p => [p.lease_task_id, p.shared_windows].join("/")).join(",")
        || beforeControl !== state.controlMode || beforeTabsError !== state.tabsError
        || beforeAutoOpen !== `${state.autoOpenEnabled ? 1 : 0}|${state.autoOpenProfileID}`,
      grantChanged: beforeGrant !== (active?.id || ""),
      selectionChanged,
      tabsChanged: beforeTabs !== afterTabs,
      setChanged: beforeIDs !== afterIDs,
    };
  };

  const syncState = async (): Promise<void> => {
    // Opening/closing a tab already reloads through load(); a sync racing it
    // would repaint a half-applied state. Hidden or paused panels wait until
    // visible/resumed instead of polling behind the Owner's back.
    if (disposed || paused || !current() || state.loading || state.binding || document.visibilityState === "hidden") return;
    const epoch = stateSyncEpoch;
    const request = ++stateSyncRequest;
    try {
      const result = await api.taskBrowser(taskID);
      // Drop a read that was invalidated (release/tab switch/hidden) or
      // superseded by a newer one; applying it could resurrect a stale lease.
      if (disposed || epoch !== stateSyncEpoch || request !== stateSyncRequest) return;
      const data = result?.browser;
      if (!data) return;
      const applied = applyBrowserState(data);
      // A successfully read, healthy state supersedes an error from an earlier
      // operation; leaving it pinned would keep the panel red after recovery.
      const clearedError = Boolean(state.error && state.tabs.length && !state.tabsError && state.host?.available);
      if (clearedError) state.error = "";
      // Only a tab added/removed is new evidence about the lease/session. A
      // title update is not, so it must not retry a terminal 403/409 frame.
      if (applied.setChanged) terminalStreamKey = "";
      // Rebuilding the surface while the Owner is typing in the address bar
      // would drop focus and the caret; restore both after the repaint.
      const urlInput = document.activeElement instanceof HTMLInputElement && document.activeElement.id === "desktop-browser-url"
        ? document.activeElement : null;
      const caretStart = urlInput?.selectionStart ?? null;
      const caretEnd = urlInput?.selectionEnd ?? null;
      if (applied.changed || clearedError) paint();
      if (urlInput && (applied.changed || clearedError)) {
        const next = container.querySelector<HTMLInputElement>("#desktop-browser-url");
        if (next) {
          next.focus({preventScroll: true});
          if (caretStart !== null && caretEnd !== null) next.setSelectionRange(caretStart, caretEnd);
        }
      }
      if (applied.selectionChanged || applied.grantChanged) {
        startStream();
      } else if (!socket && !frameTimer && !frameAbort && state.grant && selectedTab()
        && !(state.host && !state.host.available) && terminalStreamKey !== streamKey()) {
        startStream();
      } else {
        paintFrameStatus();
      }
    } catch {
      // A transient read failure must not blank the current tab or preview;
      // the next tick retries.
    }
    if (state.grant && !state.bookmarksLoaded && !state.bookmarksLoading) void loadBookmarks(state.grant);
    ensureStartPage();
  };

  const scheduleSync = (delay = BROWSER_STATE_SYNC_MS): void => {
    window.clearTimeout(syncTimer);
    syncTimer = 0;
    if (disposed || paused) return;
    syncTimer = window.setTimeout(() => {
      syncTimer = 0;
      void syncState().finally(() => scheduleSync());
    }, delay);
  };

  const load = async (): Promise<void> => {
    if (disposed) return;
    // An explicit read supersedes any tab-sync read already in flight. Capture
    // the epoch and a request serial of its own: a response that lands after a
    // release, tab switch or hide must not repaint the old lease, restart its
    // preview or open a start page.
    const epoch = stateSyncEpoch;
    const request = ++stateSyncRequest;
    const loadRequest = ++stateLoadRequest;
    state.loading = true;
    state.error = "";
    paint();
    const stale = (): boolean =>
      disposed || epoch !== stateSyncEpoch || request !== stateSyncRequest;
    let dropped = false;
    try {
      const result = await api.taskBrowser(taskID);
      // The Owner may have left browser mode, released the lease or switched
      // tabs while this read was in flight; a stale answer must not be applied.
      if (stale()) {
        dropped = true;
      } else {
        const data = result?.browser;
        if (!data) throw new Error("浏览器状态不可用");
        applyBrowserState(data);
      }
    } catch (error) {
      // A failure from a superseded read is equally stale: it must not pin an
      // error over the state the newer read already applied.
      if (stale()) {
        dropped = true;
      } else {
        state.error = error instanceof Error ? error.message : String(error);
      }
    } finally {
      // Only the newest load owns the loading flag; a superseded one must not
      // clear it while the newer read is still in flight.
      if (loadRequest === stateLoadRequest) state.loading = false;
    }
    if (dropped) {
      // The stale answer is not applied, but the loading flag it owned may
      // still be disabling the controls painted when the read started. Repaint
      // the current (never the stale) state so the buttons match the cleared
      // flag; a newer load owns the flag and will repaint for itself.
      if (!disposed && loadRequest === stateLoadRequest) paint();
      return;
    }
    // Dropped answers returned above, so none of the frame restart or
    // follow-up reads below can run for them.
    paint();
    startStream();
    if (state.grant && !state.bookmarksLoaded && !state.bookmarksLoading) void loadBookmarks(state.grant);
    ensureStartPage();
  };

  const reload = async (): Promise<void> => {
    autoActivatedStreamKey = "";
    frameFailureCount = 0;
    await load();
  };

  const errorDetails = (error: unknown): {message: string; code: string} => ({
    message: error instanceof Error ? error.message : String(error),
    code: String((error as {code?: unknown})?.code || ""),
  });

  // Selecting a freshly opened page must also refresh the address bar. load()
  // still points urlDraft at the previously selected tab, and changing only
  // the id would leave the old URL visible.
  const selectTab = (tabID: string, url = ""): void => {
    if (!tabID) return;
    invalidateStateSync();
    lastManualSelectAt = Date.now();
    stopStream();
    state.selectedTabID = tabID;
    if (url) state.urlDraft = url;
    state.frameError = "";
    state.frameLive = false;
  };

  // The exclusive holder may close any visible page, including one the Owner
  // opened by hand. origin is only a display label.
  const closeTab = async (tabID: string): Promise<void> => {
    if (!state.grant) return;
    state.binding = true;
    state.error = "";
    paint();
    try {
      await api.closeTaskBrowserTab(state.grant.id, tabID);
      await load();
      notify("notice", "页面已关闭");
    } catch (error) {
      const details = errorDetails(error);
      state.error = details.message;
      notify("error", details.message);
    } finally {
      state.binding = false;
    }
    paint();
    startStream();
  };

  const openPage = async (targetOverride?: string, quiet = false): Promise<void> => {
    const grant = state.grant;
    if (!grant) return;
    const target = browserAddressTarget(targetOverride ?? state.urlDraft);
    if (!target) {
      state.error = "请填写要打开的网址或搜索词";
      paint();
      return;
    }
    state.binding = true;
    state.error = "";
    paint();
    try {
      const {tab} = await api.openTaskBrowserTab(grant.id, target);
      if (disposed || state.grant?.id !== grant.id) return;
      if (targetOverride === undefined) state.urlDraft = "";
      // The open response is already persisted by AHA. Keep the new tab
      // usable even if the next list read temporarily fails.
      if (!state.tabs.some(existing => existing.id === tab.id)) state.tabs.push(tab);
      selectTab(tab.id, tab.url || target);
      await load();
      paint();
      startStream();
      if (!quiet) notify("notice", "页面已在内置浏览器中打开");
    } catch (error) {
      const details = errorDetails(error);
      state.error = details.message;
      notify("error", details.message);
    } finally {
      state.binding = false;
    }
    paint();
    startStream();
  };

  // The owner asked for a real http(s) start page instead of about:blank or an
  // Edge internal surface. Open it once per grant when the profile has no
  // enumerable page yet; never close pages the Owner opened by hand.
  const ensureStartPage = (): void => {
    const grant = state.grant;
    if (paused || disposed || !grant || grant.shared_window || state.tabsError || !state.host?.available || state.pendingStartPageGrantID !== grant.id) return;
    // The start page is only a bootstrap for a brand-new grant. Consume the
    // marker even when pages already exist, so the Owner closing the last real
    // page clears the panel instead of silently opening a replacement.
    state.pendingStartPageGrantID = "";
    if (state.tabs.length) return;
    void openStartPage();
  };

  const openStartPage = async (): Promise<void> => {
    if (!state.grant) return;
    await openPage(BROWSER_START_PAGE_URL, true);
  };

  const releaseControl = async (): Promise<void> => {
    if (!state.grant) return;
    // Any state read still in flight belongs to the lease being released.
    invalidateStateSync();
    stopStream();
    exitControlMode();
    const grantID = state.grant.id;
    const sharedWindow = state.grant.shared_window;
    state.binding = true;
    state.error = "";
    paint();
    try {
      await api.releaseTaskBrowserGrant(grantID);
      if (state.grant?.id === grantID) {
        state.grant = null;
        state.profileID = nextProfileID || state.profileID;
        nextProfileID = "";
      }
      state.tabs = [];
      state.tabsError = "";
      state.bookmarks = [];
      state.bookmarksLoaded = false;
      state.bookmarksMenu = "";
      state.pendingStartPageGrantID = "";
      onStateChange?.({grants: [], session: null});
      await load();
      notify("notice", sharedWindow ? windowText("已关闭本任务的窗口，其他窗口保持打开", "This task’s window was closed. Other windows remain open.") : windowText("已关闭浏览器共享，页面保持打开", "Browser sharing stopped. Pages remain open."));
    } catch (error) {
      const details = errorDetails(error);
      state.error = details.message;
      notify("error", details.message);
    } finally {
      state.binding = false;
    }
    paint();
    startStream();
  };

  const openBookmarksMenu = (kind: "all" | "folder", folder: string, returnFocus?: BookmarkMenuReturnFocus): void => {
    if (returnFocus) bookmarkMenuReturnFocus = returnFocus;
    // A pending hover-close belongs to the menu that was open before this
    // switch; it must not close the freshly opened one.
    cancelBookmarkHoverClose();
    state.bookmarksMenu = kind;
    state.bookmarksMenuFolder = folder;
    paint();
    // Focus a real menu entry, not just URL rows: an overflow menu that only
    // contains folder rows must still receive keyboard focus so Escape works.
    const menu = container.querySelector<HTMLElement>("#desktop-browser-bookmarks-menu");
    const first = menu?.querySelector<HTMLElement>("[data-browser-bookmark-menu-folder], [data-browser-bookmark-index]")
      || menu?.querySelector<HTMLElement>("#desktop-browser-bookmarks-menu-close");
    first?.focus({preventScroll: true});
  };

  const closeBookmarksMenu = (): void => {
    cancelBookmarkHoverClose();
    if (!state.bookmarksMenu) return;
    const returnFocus = bookmarkMenuReturnFocus;
    bookmarkMenuReturnFocus = null;
    state.bookmarksMenu = "";
    state.bookmarksMenuFolder = "";
    paint();
    // A fresh paint hides the chevron until the overflow pass runs again.
    measureBookmarkOverflow();
    const folderChip = returnFocus?.kind === "folder" ? visibleFolderChip(returnFocus.folder) : null;
    const visibleFolder = [...container.querySelectorAll<HTMLElement>("[data-browser-bookmark-folder]")]
      .find(chip => !chip.hidden);
    const target = returnFocus?.kind === "more"
      ? container.querySelector<HTMLElement>("#desktop-browser-bookmarks-more")
      : folderChip || container.querySelector<HTMLElement>("#desktop-browser-bookmarks-more:not([hidden])") || visibleFolder;
    target?.focus({preventScroll: true});
  };

  // A folder menu stays open while the pointer is over the chip that opened it
  // or over the popover itself. Leaving both closes it, so the Owner does not
  // have to hunt for the close button after looking through a folder.
  const bookmarkMenuZoneRects = (): DOMRect[] => {
    if (state.bookmarksMenu !== "folder") return [];
    const rects: DOMRect[] = [];
    const menu = container.querySelector<HTMLElement>("#desktop-browser-bookmarks-menu");
    if (menu) rects.push(menu.getBoundingClientRect());
    const anchor = visibleFolderChip(state.bookmarksMenuFolder)
      || container.querySelector<HTMLElement>("#desktop-browser-bookmarks-more:not([hidden])");
    if (anchor) rects.push(anchor.getBoundingClientRect());
    return rects;
  };

  const insideBookmarkMenuZone = (event: PointerEvent): boolean => {
    const target = event.target instanceof Element ? event.target : null;
    if (target?.closest("#desktop-browser-bookmarks-menu")) return true;
    const chip = visibleFolderChip(state.bookmarksMenuFolder);
    if (chip && target && chip.contains(target)) return true;
    if (!chip && target?.closest("#desktop-browser-bookmarks-more")) return true;
    return bookmarkMenuZoneRects().some(rect => event.clientX >= rect.left - BOOKMARK_MENU_HOVER_PAD
      && event.clientX <= rect.right + BOOKMARK_MENU_HOVER_PAD
      && event.clientY >= rect.top - BOOKMARK_MENU_HOVER_PAD
      && event.clientY <= rect.bottom + BOOKMARK_MENU_HOVER_PAD);
  };

  const onBookmarkPointerMove = (event: PointerEvent): void => {
    if (state.bookmarksMenu !== "folder") return;
    if (insideBookmarkMenuZone(event)) {
      cancelBookmarkHoverClose();
      return;
    }
    // Schedule once: a pointer that keeps travelling outside must still close
    // the menu after the grace period instead of postponing it forever.
    if (bookmarkHoverTimer) return;
    bookmarkHoverTimer = window.setTimeout(() => {
      bookmarkHoverTimer = 0;
      if (state.bookmarksMenu === "folder") closeBookmarksMenu();
    }, BOOKMARK_MENU_HOVER_CLOSE_MS);
  };

  const attach = async (): Promise<void> => {
    if (!state.profileID) {
      state.error = "请先选择浏览器 Profile";
      paint();
      return;
    }
    state.loading = true;
    state.error = "";
    paint();
    try {
      const result = await api.createTaskBrowserGrant(taskID, browserGrantRequest(state.profileID, state.supportsWindows));
      state.inUseProfileID = "";
      state.grant = result.grant;
      state.profileID = result.grant.profile_id;
      state.pendingStartPageGrantID = result.grant.id;
      onStateChange?.({grants: [result.grant], session: result.session || null});
      await load();
      notify("notice", result.grant.shared_window ? windowText("已为本任务打开独立窗口，共用此 Profile 的登录状态与 Cookie", "This task has its own window and shares this profile’s sign-in state and cookies.") : result.session
        ? `已开启浏览器共享（会话 ${stateLabel(result.session.state)}）`
        : "已开启该 Profile 的浏览器共享");
    } catch (error) {
      const details = errorDetails(error);
      state.error = details.message;
      if (details.code === "browser_profile_in_use") {
        notify("notice", details.message);
        await load();
      } else if (details.code === "browser_task_profile_limit") {
        notify("notice", "当前 Task 正在共享另一个浏览器 Profile；请先关闭该共享。");
      } else {
        notify("error", details.message);
      }
    } finally {
      state.loading = false;
    }
    paint();
    startStream();
  };

  const onWindowBlur = (): void => {
    if (controlGesture || inputSent !== inputAck) socket?.close();
    resetControlInput();
  };

  const onVisibility = (): void => {
    if (document.visibilityState === "hidden") {
      // Drop the bitmap as well as the timer: an AHA Web tab hidden behind the
      // real browser window must never come back showing a stale screenshot.
      stopStream();
      invalidateStateSync();
      // Pending input belongs to a view the Owner can no longer see.
      resetControlInput();
      controlFocusWanted = false;
      paintFrameStatus();
      return;
    }
    if (paused) return;
    // Coming back must both re-read the tab strip (the Owner may have opened,
    // switched or closed pages meanwhile) and restart the frame stream. A
    // terminal 403/409 answer survives the pause: syncState() only restarts on
    // a new selection/lease, and this fallback must not clear its suppression.
    void syncState().finally(() => {
      if (!disposed && !paused && !state.loading && !socket && !frameTimer && !frameAbort && terminalStreamKey !== streamKey()) startStream();
    });
  };

  // The bookmark menu is non-modal, so Escape is scoped to the panel and
  // returns focus to the overflow toggle.
  const onKeydown = (event: KeyboardEvent): void => {
    if (event.key !== "Escape" || !state.bookmarksMenu) return;
    event.stopPropagation();
    closeBookmarksMenu();
  };

  const onOutsidePointer = (event: Event): void => {
    if (!state.bookmarksMenu || !(event.target instanceof Element)) return;
    if (event.target.closest("#desktop-browser-bookmarkbar")) return;
    // Close without repainting: this runs on pointerdown, and rebuilding the
    // main surface here would detach the element that is about to receive the
    // click (for example the new-tab button).
    cancelBookmarkHoverClose();
    state.bookmarksMenu = "";
    state.bookmarksMenuFolder = "";
    bookmarkMenuReturnFocus = null;
    container.querySelector("#desktop-browser-bookmarks-menu")?.remove();
    container.querySelector("#desktop-browser-bookmarks-more")?.setAttribute("aria-expanded", "false");
    // The menu was removed outside paint(); drop the cached HTML so reopening
    // the same folder menu is not mistaken for an identical (already painted)
    // tree and skipped.
    painted.delete(container);
  };

  paint();
  void load();
  scheduleSync();
  window.addEventListener("blur", onWindowBlur);
  document.addEventListener("visibilitychange", onVisibility);
  document.addEventListener("pointerdown", onOutsidePointer, true);
  document.addEventListener("pointermove", onBookmarkPointerMove, {passive: true});
  container.addEventListener("keydown", onKeydown);
  const observer = typeof ResizeObserver === "undefined" ? null : new ResizeObserver(relayoutBookmarks);
  observer?.observe(container);
  window.addEventListener("resize", relayoutBookmarks);

  return {
    inputBacklog: () => ({
      queued: controlQueue.length, http: controlInFlight ? 1 : 0, unconfirmed: inputSent - inputAck,
    }),
    dispose: () => {
      disposed = true;
      paused = true;
      state.stageFullscreen = false;
      syncStageFullscreenDOM();
      bookmarkRequest++;
      state.controlMode = false;
      resetControlInput();
      window.clearTimeout(syncTimer);
      syncTimer = 0;
      // An accepted stop outlives the panel: dispose must not cancel the
      // pending release timer, or switching control mode mid-open would keep
      // the exclusive lease alive with no UI to release it.
      window.removeEventListener("blur", onWindowBlur);
      document.removeEventListener("visibilitychange", onVisibility);
      document.removeEventListener("pointerdown", onOutsidePointer, true);
      document.removeEventListener("pointermove", onBookmarkPointerMove);
      cancelBookmarkHoverClose();
      container.removeEventListener("keydown", onKeydown);
      window.removeEventListener("resize", relayoutBookmarks);
      observer?.disconnect();
      stopStream();
    },
    pause: () => {
      if (disposed || paused) return;
      paused = true;
      if (state.stageFullscreen) {
        state.stageFullscreen = false;
        syncStageFullscreenDOM();
      }
      window.clearTimeout(syncTimer);
      syncTimer = 0;
      invalidateStateSync();
      resetControlInput();
      controlFocusWanted = false;
      cancelBookmarkHoverClose();
      stopStream();
    },
    resume: () => {
      if (disposed || !paused) return;
      paused = false;
      paint();
      scheduleSync();
      if (state.grant && selectedTab() && !(state.host && !state.host.available) && terminalStreamKey !== streamKey()) {
        startStream();
      }
      void syncState().finally(() => {
        if (!disposed && !paused && !state.loading && !socket && !frameTimer && !frameAbort
          && state.grant && selectedTab() && !(state.host && !state.host.available)
          && terminalStreamKey !== streamKey()) {
          startStream();
        }
      });
    },
    release: () => {
      if (!state.grant) return false;
      releaseRequested = true;
      // The header stop stays available while a tab open/close is in flight;
      // release once the current operation settles instead of dropping it.
      // A wedged request must not delay the lease forever, so DELETE proceeds
      // after a bounded wait as well.
      const deadline = Date.now() + 15_000;
      const waitRelease = () => {
        if (!releaseRequested) return;
        if (state.binding && Date.now() < deadline) {
          window.clearTimeout(releaseTimer);
          releaseTimer = window.setTimeout(waitRelease, 120);
          return;
        }
        releaseRequested = false;
        if (state.grant) void releaseControl();
      };
      waitRelease();
      return true;
    },
    granted: () => Boolean(state.grant),
    fullscreen: () => Boolean(state.stageFullscreen && !disposed && !paused),
  };
}
