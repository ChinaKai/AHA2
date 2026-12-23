import {t, tr} from "./i18n.js";
import type {DetectedModel, PetWatchState, Project, Task, Workspace, WorkspaceProbe} from "./types.js";

export type PetWatchAction = "follow" | "unfollow" | "ignore" | "cancelIgnore";

export function petWatchActionKeys(state: PetWatchState): PetWatchAction[] {
  if (state === "ignored") return ["follow", "cancelIgnore"];
  return [state === "followed" ? "unfollow" : "follow", "ignore"];
}

export interface NavigationSnapshot {
  view?: string;
  projectID?: string;
  project?: Project;
  taskID?: string;
  task?: Task;
  agentID?: string;
  taskTab?: string;
  draft?: string;
  drafts?: Record<string, string>;
}

export function eventRefreshesTaskList(type: string): boolean {
  return ["task_", "turn_", "round_", "knowledge_"].some(prefix => type.startsWith(prefix));
}

// Only a Task settling into a state the reader must know about is announced.
// Running-to-running refreshes, list patches, and ordinary renders stay silent.
export function taskStatusNeedsAnnouncement(previous: string, next: string): boolean {
  return previous !== next && ["completed", "failed", "blocked", "cancelled"].includes(next);
}

// Collapses an event and a duplicate report of the same event (for example two
// refreshes that both observed the same status transition) into one write.
export function createStatusAnnouncer(dedupMs = 3000, now: () => number = Date.now) {
  let last = "";
  let lastAt = 0;
  return {
    claim(message: string): boolean {
      if (!message) return false;
      const at = now();
      if (message === last && at - lastAt < dedupMs) return false;
      last = message;
      lastAt = at;
      return true;
    },
  };
}

export interface ResourceStateLike {
  loading: boolean;
  loaded: boolean;
  error: string;
  updatedAt: number;
}

export interface ResourceLoaderOptions {
  states: Record<string, ResourceStateLike>;
  requests: Map<string, Promise<void>>;
  onStart?: (key: string) => void;
  onFinish?: (key: string) => void;
}

// Cache plus single-flight for lazily loaded view resources. Both the cached-hit
// early return and the in-flight dedupe happen before onStart, so a caller can
// count real requests instead of prefetch attempts. Every view resource must go
// through this loader; a fetch helper that bypasses it is re-requested by the
// idle prefetch even when its data is already on screen.
// A forced load must read data newer than the call (for example after an
// account refresh), so it does not reuse a read already in flight: it queues
// one follow-up read after it, shared by every forced caller meanwhile.
// invalidate(key) marks the data stale. A read started before it may still
// finish, but it does not mark the resource loaded, and later callers wait for
// a read started after the invalidation instead of reusing the old one. The
// action gets isCurrent() and must check it after its await, before writing
// state, so a stale response never lands in the cache.
export type ResourceAction = (isCurrent: () => boolean) => Promise<void>;
export type ResourceLoader = ((key: string, force: boolean, action: ResourceAction) => Promise<void>) & {
  invalidate: (key: string) => void;
};

export function createResourceLoader(options: ResourceLoaderOptions): ResourceLoader {
  const followUps = new Map<string, Promise<void>>();
  // Requests started before an invalidate(): nobody new joins them and their
  // completion does not mark the resource loaded.
  const stale = new WeakSet<Promise<void>>();
  const load = (key: string, force: boolean, action: ResourceAction): Promise<void> => {
    const state = options.states[key];
    if (!force && state.loaded) return Promise.resolve();
    const current = options.requests.get(key);
    if (current && !force && !stale.has(current)) return current;
    if (current) {
      const queued = followUps.get(key);
      if (queued) return queued;
      const next = current.then(() => {
        followUps.delete(key);
        return options.requests.get(key) || load(key, true, action);
      });
      followUps.set(key, next);
      return next;
    }
    state.loading = true;
    state.error = "";
    options.onStart?.(key);
    // WeakSet.has(undefined) is false: a read checking before its promise
    // exists is still current.
    let request: Promise<void> | undefined;
    const isCurrent = () => !stale.has(request!);
    request = action(isCurrent).then(() => {
      if (!isCurrent()) return;
      state.loaded = true;
      state.updatedAt = Date.now();
    }).catch(error => {
      state.error = error instanceof Error ? error.message : String(error);
    }).finally(() => {
      state.loading = false;
      options.requests.delete(key);
      options.onFinish?.(key);
    });
    options.requests.set(key, request);
    return request;
  };
  return Object.assign(load, {
    invalidate(key: string) {
      const current = options.requests.get(key);
      if (current) stale.add(current);
      options.states[key].loaded = false;
    },
  });
}

// Loads where the newest started load decides the result. A slower, older
// response is dropped instead of overwriting a newer one, an older load's
// failure is ignored once superseded, and every caller resolves only after the
// newest load has applied.
export function createLatestLoader<T>(fetch: () => Promise<T>, apply: (value: T) => void): () => Promise<void> {
  let generation = 0;
  let latest: Promise<void> = Promise.resolve();
  return async () => {
    const mine = ++generation;
    const request = fetch().then(value => {
      if (mine === generation) apply(value);
    }, error => {
      if (mine === generation) throw error;
    });
    latest = request;
    let waiting = request;
    await waiting;
    while (latest !== waiting) {
      waiting = latest;
      await waiting;
    }
  };
}

export interface ListRefreshSchedulerOptions {
  debounceMs: number;
  maxWaitMs: number;
  now: () => number;
  schedule: (callback: () => void, delay: number) => number;
  cancel: (handle: number) => void;
  canRefresh: () => boolean;
  isInFlight: () => boolean;
  refresh: () => Promise<void>;
}

export interface ListRefreshScheduler {
  request: () => void;
  flush: () => void;
  pending: () => boolean;
  scheduled: () => boolean;
}

export function stableTextSignature(parts: unknown[]): string {
  const text = JSON.stringify(parts);
  let hash = 2166136261;
  for (let index = 0; index < text.length; index++) {
    hash ^= text.charCodeAt(index);
    hash = Math.imul(hash, 16777619);
  }
  return (hash >>> 0).toString(36);
}

export interface KeyedNodeState {
  key: string;
  signature: string;
}

export interface KeyedNodePlan {
  order: string[];
  replace: string[];
  insert: string[];
  remove: string[];
}

// List and conversation refreshes keep unchanged nodes as-is. A node is only
// replaced when its key survives with a different content signature; rows that
// disappeared are removed and new keys are inserted. Order is reported so the
// caller can move only the nodes that actually changed position.
export function planKeyedNodes(current: KeyedNodeState[], desired: KeyedNodeState[]): KeyedNodePlan {
  const currentByKey = new Map(current.map(item => [item.key, item]));
  const desiredKeys = new Set(desired.map(item => item.key));
  const plan: KeyedNodePlan = {order: [], replace: [], insert: [], remove: []};
  for (const item of current) {
    if (!desiredKeys.has(item.key)) plan.remove.push(item.key);
  }
  for (const item of desired) {
    plan.order.push(item.key);
    const previous = currentByKey.get(item.key);
    if (!previous) plan.insert.push(item.key);
    else if (previous.signature !== item.signature) plan.replace.push(item.key);
  }
  return plan;
}

// A dense SSE burst can outrun a list request by an order of magnitude. Coalesce
// events into one trailing refresh at min(last event + debounce, first event +
// maxWait), keep a minimum gap between request starts, and never overlap
// requests. The scheduler owns no DOM or API knowledge: the caller decides when
// a refresh is allowed and performs the fetch.
//
// A flush that cannot run (hidden page, open task detail, request in flight)
// leaves the request pending so the caller can retry it when the obstacle
// clears; the in-flight case is retried from the refresh promise's finally.
export function createListRefreshScheduler(options: ListRefreshSchedulerOptions): ListRefreshScheduler {
  let timer = 0;
  let windowStartedAt: number | null = null;
  let lastStartedAt = 0;
  let pending = false;

  function schedule(): void {
    if (!pending) return;
    const now = options.now();
    if (windowStartedAt === null) windowStartedAt = now;
    if (timer) options.cancel(timer);
    // Fire at the earlier of "quiet for one debounce window" and "the first
    // event has waited the maximum". A request start gap is a lower bound only:
    // it must not pin a continuous stream to the debounce cadence, because then
    // the max wait would never apply after the first refresh.
    const debounceAt = now + options.debounceMs;
    const maxWaitAt = windowStartedAt + options.maxWaitMs;
    const gapAt = lastStartedAt ? lastStartedAt + options.debounceMs : 0;
    const fireAt = Math.max(gapAt, Math.min(debounceAt, maxWaitAt));
    timer = options.schedule(flush, Math.max(0, fireAt - now));
  }

  function flush(): void {
    timer = 0;
    if (!pending) {
      windowStartedAt = null;
      return;
    }
    // Keep the request pending: a hidden page, an open task detail, or an
    // in-flight refresh must not drop the event. The caller retries this flush
    // when the page becomes visible or the detail closes, and the finally below
    // retries after the in-flight request settles.
    if (!options.canRefresh() || options.isInFlight()) return;
    pending = false;
    windowStartedAt = null;
    lastStartedAt = options.now();
    void options.refresh().catch(() => undefined).finally(() => {
      if (pending) schedule();
    });
  }

  return {
    request(): void {
      pending = true;
      schedule();
    },
    flush,
    pending: () => pending,
    scheduled: () => timer !== 0,
  };
}

function escapeWorkspaceHTML(value: unknown): string {
  return String(value ?? "")
    .replaceAll("&", "&amp;")
    .replaceAll("<", "&lt;")
    .replaceAll(">", "&gt;")
    .replaceAll('"', "&quot;")
    .replaceAll("'", "&#039;");
}

function failedProbe(label: string, probe?: WorkspaceProbe): string {
  if (probe?.status === "not_installed") return probe.error || `${label} 未安装`;
  if (probe?.status === "execution_failed") return probe.error || `${label} 检测执行失败`;
  if (probe?.status === "unsupported") return probe.error || `当前 Workspace 不支持 ${label}`;
  return "";
}

function backendBadge(label: string, className: string, probe: WorkspaceProbe): string {
  const version = String(probe.version || "").trim();
  const text = version ? `${label} · ${version}` : label;
  return `<span class="proto ${className}" title="${escapeWorkspaceHTML(text)}">${escapeWorkspaceHTML(text)}</span>`;
}

export function renderWorkspaceDetection(workspace: Workspace): string {
  const capabilities = workspace.capabilities || {};
  const repository = workspace.repository || {};
  const workspaceProbe = capabilities.workspace;
  const agentAPIProbe = capabilities.agent_api;
  const badges: string[] = [];
  const details: Array<{kind: "bad" | "muted"; text: string}> = [];
  if (capabilities.codex?.status === "ready") {
    badges.push(backendBadge("Codex", "codex", capabilities.codex));
  }
  if (capabilities.claude?.status === "ready") {
    badges.push(backendBadge("Claude", "claude", capabilities.claude));
  }
  if (capabilities.dsh?.status === "ready") {
    badges.push(backendBadge("DSH", "dsh", capabilities.dsh));
  }
  if (capabilities.agy?.status === "ready") {
    badges.push(backendBadge("agy", "agy", capabilities.agy));
    details.push({kind: "muted", text: `agy Official · ${capabilities.agy.model_ids?.length || 0} 个模型 · 当前 ${capabilities.agy.current_model_id || "未知"}`});
  }
  if (workspaceProbe?.status === "unavailable") {
    details.push({kind: "bad", text: workspaceProbe.error || "Workspace 不可访问"});
  } else {
    if (repository.status === "ready") {
      details.push({kind: "muted", text: `Git${repository.branch ? ` · ${repository.branch}` : ""}`});
    } else if (repository.status === "not_repository") {
      details.push({kind: "muted", text: repository.message || "非 Git 仓库"});
    } else if (repository.status === "execution_failed") {
      details.push({kind: "bad", text: repository.error || "Git 检测执行失败"});
    }
    if (capabilities.platform?.status === "execution_failed") {
      details.push({kind: "bad", text: capabilities.platform.error || "平台检测执行失败"});
    }
    for (const [label, probe] of [["Codex", capabilities.codex], ["Claude", capabilities.claude], ["DSH", capabilities.dsh], ["agy", capabilities.agy]] as Array<[string, WorkspaceProbe | undefined]>) {
      const text = failedProbe(label, probe);
      if (text) details.push({kind: probe?.status === "execution_failed" ? "bad" : "muted", text});
    }
    if (agentAPIProbe?.status === "ready" || workspace.agent_api_status === "ready") {
      // A tunnel-reached workspace is reached over a per-Turn port, not at the
      // stored address. Showing the stored loopback address on its own would claim
      // the workspace connects to 127.0.0.1, which is never true remotely.
      const via = (agentAPIProbe as {via?: string} | undefined)?.via;
      const address = agentAPIProbe?.url || workspace.agent_api_resolved_url || "";
      const text = via === "stdio"
        ? "Agent API · SSH stdio"
        : via === "tunnel"
          ? "Agent API · SSH 反向隧道已连通"
          : `Agent API · 直连 ${address || "已连接"}`;
      details.push({kind: "muted", text});
    } else if (agentAPIProbe?.status === "unavailable" || workspace.agent_api_status === "error") {
      details.push({kind: "bad", text: `Agent API · 不可用：${agentAPIProbe?.error || workspace.agent_api_error || "反向连接失败"}`});
    } else {
      // Never probed. Naming that state is the point: it previously rendered
      // nothing, so a workspace whose address could not work looked identical to
      // a healthy one until an Agent Turn started failing part-way through.
      details.push({kind: "muted", text: "Agent API · 自动选择（未检测）"});
    }
    if (workspace.agent_api_migration_note) {
      details.push({kind: "muted", text: `Agent API 配置迁移：${workspace.agent_api_migration_note}`});
    }
  }
  const summary = badges.length
    ? `<span class="proto-badges">${badges.join("")}</span>`
    : workspace.health === "unknown"
      ? `<span class="status warn">未检测</span>`
      : workspaceProbe?.status === "unavailable"
        ? `<span class="status bad">Workspace 不可访问</span>`
        : `<span class="status warn">无可用 Backend</span>`;
  return `<div class="workspace-detection">${summary}${details.map(detail => `<small class="${detail.kind}" title="${escapeWorkspaceHTML(detail.text)}">${escapeWorkspaceHTML(detail.text)}</small>`).join("")}</div>`;
}

export function supportedWireAPIs(model: DetectedModel): string[] {
  const caps = model.capabilities || {};
  const order = ["responses", "chat_completions", "anthropic_messages"] as const;
  // rate_limited means the endpoint exists and accepted the request but the
  // gateway throttled the burst probe — the protocol is still usable.
  return order.filter(api => caps[api] === "supported" || caps[api] === "rate_limited").map(api => api === "chat_completions" ? "chat" : api);
}

export function protoBadges(model: DetectedModel): string {
  const wire = supportedWireAPIs(model);
  const parts: string[] = [];
  if (wire.includes("responses")) parts.push(`<span class="proto codex">Responses</span>`);
  if (wire.includes("chat")) parts.push(`<span class="proto codex">Chat</span>`);
  if (wire.includes("anthropic_messages")) parts.push(`<span class="proto claude">Messages</span>`);
  if (parts.length) return parts.join("");
  // "不支持" is only earned by confirmed missing endpoints (404/405/501).
  // A 400, 422, auth failure, or 5xx leaves the protocol unconfirmed, so the
  // badge must stay neutral instead of contradicting the per-protocol result.
  const statuses = Object.values(model.capabilities || {});
  const confirmedAbsent = statuses.length > 0 && statuses.every(status => status === "unsupported");
  return confirmedAbsent ? `<span class="proto none">不支持</span>` : `<span class="proto none">未确认</span>`;
}

// Per-protocol probe results for the detection row. "unsupported" stays muted
// because an absent endpoint is normal; "rejected" (HTTP 400) keeps neutral
// wording because the status alone cannot say whether the protocol, model,
// parameters, or auth is at fault. Only transport failures use fault wording.
const PROBE_WIRE_ORDER = ["responses", "chat_completions", "anthropic_messages"] as const;
const PROBE_WIRE_LABELS: Record<string, string> = {
  responses: "Responses",
  chat_completions: "Chat",
  anthropic_messages: "Messages",
};

export interface ProtocolProbeFailure {
  wire: string;
  label: string;
  status: string;
  tone: "bad" | "muted";
  message: string;
  hint: string;
  detail: string;
}

// probeHTTPStatus picks the HTTP code that matches the classified status out
// of the candidate evidence (Anthropic probes can list several URLs). The
// first matching code is the one the backend used to pick the status.
function probeHTTPStatus(status: string, detail: string): number | undefined {
  const codes = Array.from(detail.matchAll(/HTTP\s+(\d{3})/g), match => Number(match[1]));
  const matchesStatus = (code: number): boolean => {
    if (status === "unsupported") return [404, 405, 501].includes(code);
    if (status === "rejected") return code === 400;
    if (status === "unauthorized") return code === 401 || code === 403;
    if (status === "unavailable") return code >= 500;
    return code < 500 && ![400, 401, 403, 404, 405, 429, 501].includes(code);
  };
  return codes.find(matchesStatus) ?? codes[0];
}

export function protocolProbeFailures(capabilities: Record<string, string> | undefined, protocolErrors: Record<string, string> | undefined): ProtocolProbeFailure[] {
  const caps = capabilities || {};
  const errors = protocolErrors || {};
  const failures: ProtocolProbeFailure[] = [];
  for (const wire of PROBE_WIRE_ORDER) {
    const status = caps[wire];
    if (!status || status === "supported" || status === "rate_limited") continue;
    const label = PROBE_WIRE_LABELS[wire] || wire;
    const detail = String(errors[wire] || "");
    const code = probeHTTPStatus(status, detail);
    const suffix = code ? `（HTTP ${code}）` : "";
    let message = `${label} ${status}`;
    let hint = "可展开详情查看探测结果。";
    let tone: "bad" | "muted" = "bad";
    switch (status) {
      case "unsupported":
        message = `${label} 不可用${suffix}`;
        hint = "该网关没有提供这个协议端点，不是网络故障。";
        tone = "muted";
        break;
      case "rejected":
        // A bare HTTP 400 cannot distinguish an unsupported protocol from an
        // unknown model, bad parameters, or auth/gateway policy. Keep the
        // wording neutral instead of claiming the endpoint is absent.
        message = `${label} 请求被拒绝${suffix}`;
        hint = "可能不支持该协议，也可能是模型、参数或鉴权配置错误。";
        break;
      case "unauthorized":
        message = `${label} 鉴权失败${suffix}`;
        hint = "检查 API Key 或鉴权方式。";
        break;
      case "unavailable":
        if (code && code >= 500) {
          message = `${label} 服务异常${suffix}`;
          hint = "网关返回服务端错误，稍后重试；若持续失败请检查 Base URL 或代理。";
        } else {
          message = `${label} 传输错误${suffix}`;
          hint = "检查网络连接、代理或 Base URL 后重试。";
        }
        break;
      case "inconclusive":
        message = `${label} 未确认${suffix}`;
        hint = "网关拒绝了这次探测，可展开详情查看。";
        break;
    }
    failures.push({wire, label, status, tone, message, hint, detail});
  }
  return failures;
}

// renderProtocolProbeStatus renders the per-protocol result for one detected
// model. The default line states what happened in plain terms; the candidate
// URLs and HTTP statuses stay available behind "查看详情".
export function renderProtocolProbeStatus(capabilities: Record<string, string> | undefined, protocolErrors: Record<string, string> | undefined): string {
  const failures = protocolProbeFailures(capabilities, protocolErrors);
  if (!failures.length) return "";
  const summary = failures.map(failure => `<span class="proto-result ${failure.tone}">${escapeWorkspaceHTML(failure.message)}</span>`).join("");
  const hints = [...new Set(failures.map(failure => failure.hint))];
  const details = failures.filter(failure => failure.detail);
  const detailHTML = details.length
    ? `<details class="proto-detail"><summary>查看详情</summary>${details.map(failure => `<small>${escapeWorkspaceHTML(failure.label)}：${escapeWorkspaceHTML(failure.detail)}</small>`).join("")}</details>`
    : "";
  return `<div class="proto-failures">${summary}<small class="proto-hint">${escapeWorkspaceHTML(hints.join(" "))}</small>${detailHTML}</div>`;
}

export const TASK_SLASH_COMMANDS = [
  {name: "/interrupt", insert: "/interrupt", desc: "中断当前 Round"},
  {name: "/complete", insert: "/complete", desc: "将当前 Task 标记为完成"},
  {name: "/reopen", insert: "/reopen", desc: "重新打开已完成或失败的 Task"},
  {name: "/compact", insert: "/compact", desc: "压缩并重置当前 Agent Session"},
  {name: "/reset", insert: "/reset", desc: "重置当前 Agent Session"},
] as const;

export type TaskSlashCommand = typeof TASK_SLASH_COMMANDS[number];

export function matchingSlashCommands(value: string, commands: TaskSlashCommand[]): TaskSlashCommand[] {
  const text = String(value || "").trimStart().toLowerCase();
  if (!text.startsWith("/") || /\s/.test(text)) return [];
  return commands.filter(command => command.name.startsWith(text));
}

export function exactSlashCommand(value: string, commands: readonly TaskSlashCommand[]): TaskSlashCommand | undefined {
  const text = String(value || "").trim().toLowerCase();
  return commands.find(command => command.name === text);
}

// The performance panel is a local debugging preference. It lives only in this
// browser's localStorage and is never sent to the server.
export const PERF_PANEL_STORAGE_KEY = "aha.perfPanel";

// localStorage access throws in some privacy modes. A missing or broken storage
// means "off" rather than a boot failure.
function defaultPerfPanelStorage(): Storage | null {
  try {
    return window.localStorage;
  } catch {
    return null;
  }
}

export function readPerfPanelPreference(storage: Storage | null = defaultPerfPanelStorage()): boolean {
  try {
    return storage?.getItem(PERF_PANEL_STORAGE_KEY) === "1";
  } catch {
    return false;
  }
}

export function writePerfPanelPreference(enabled: boolean, storage: Storage | null = defaultPerfPanelStorage()): void {
  try {
    if (!storage) return;
    if (enabled) storage.setItem(PERF_PANEL_STORAGE_KEY, "1");
    else storage.removeItem(PERF_PANEL_STORAGE_KEY);
  } catch {
    // Quota/security failures must not break the page; the in-memory toggle
    // still works for the current visit.
  }
}

const navigationKey = "aha2.navigation";

export function loadNavigationSnapshot(): NavigationSnapshot {
  try {
    return JSON.parse(sessionStorage.getItem(navigationKey) || "{}") as NavigationSnapshot;
  } catch {
    return {};
  }
}

export function saveNavigationSnapshot(value: NavigationSnapshot): void {
  try {
    sessionStorage.setItem(navigationKey, JSON.stringify(value));
  } catch {
    // Navigation persistence is best-effort in restricted WebViews.
  }
}

export function clearNavigationSnapshot(): void {
  try {
    sessionStorage.removeItem(navigationKey);
  } catch {
    // Ignore unavailable session storage.
  }
}

// Only deep links put a view in the address bar; every other page is restored
// from NavigationSnapshot. So a hash that names another view must be removed
// when the user leaves it, or the next load routes straight back there. Anchors
// like `#heading-slug` are not view names and are left alone. Returns the URL
// to replace, or null when the hash already belongs to `view`.
export function staleViewHashTarget(
  hash: string,
  pathname: string,
  search: string,
  view: string,
  isViewName: (name: string) => boolean,
): string | null {
  const raw = String(hash || "").replace(/^#/, "");
  if (!raw) return null;
  const name = raw.split("?")[0];
  if (!isViewName(name) || name === view) return null;
  return `${pathname}${search}`;
}

// In-page entries that open another top-level view (a task tool's empty state
// linking to 资源 → 浏览器/硬件/邮箱) are plain links marked data-view-link.
// The app handles the click itself instead of waiting for hashchange: when the
// address bar already shows the target hash no hashchange fires, and panels
// re-render their markup asynchronously, so a per-element listener would be
// lost. Disabled buttons never produce a click event. Returns the hash to navigate to, or null to leave the click alone
// (Ctrl/Cmd/Shift clicks keep the browser's own new-tab behaviour).
// Only the primary button fires click (others fire auxclick).
export function viewLinkClickHash(event: Pick<MouseEvent, "target" | "defaultPrevented" | "metaKey" | "ctrlKey" | "shiftKey">, isViewName: (name: string) => unknown): string | null {
  if (event.defaultPrevented || event.metaKey || event.ctrlKey || event.shiftKey) return null;
  const link = (event.target as Element | null)?.closest?.("[data-view-link]");
  // A link carries the hash in href; a button names it in data-view-link.
  const hash = link?.getAttribute("data-view-link") || link?.getAttribute("href") || "";
  return hash[0] === "#" && isViewName(hash.slice(1).split("?")[0]) ? hash : null;
}

export interface InteractiveRegionState {
  rootScrollTop: number;
  rootScrollLeft: number;
  scroll: Array<{key: string; top: number; left: number}>;
  details: Array<{key: string; open: boolean}>;
  controls: Array<{
    key: string;
    value: string;
    checked?: boolean;
    selected?: string[];
    disabled: boolean;
    pristine: boolean;
    selectionStart?: number | null;
    selectionEnd?: number | null;
  }>;
  expanded: string[];
  focusKey: string;
  focusSelectionStart?: number | null;
  focusSelectionEnd?: number | null;
}

function regionElements(root: HTMLElement): HTMLElement[] {
  return [root, ...root.querySelectorAll<HTMLElement>("*")];
}

function regionElementPath(root: HTMLElement, element: HTMLElement): string {
  const parts: number[] = [];
  let current: HTMLElement | null = element;
  while (current && current !== root) {
    const parent = current.parentElement;
    if (!parent) break;
    parts.push(Array.prototype.indexOf.call(parent.children, current));
    current = parent;
  }
  return parts.reverse().join(".");
}

function regionElementKey(root: HTMLElement, element: HTMLElement): string {
  if (element === root) return "$root";
  if (element.id) return `id:${element.id}`;
  if (element.dataset.uiKey) return `ui:${element.dataset.uiKey}`;
  if (element.dataset.messageId) return `message:${element.dataset.messageId}`;
  // A virtual conversation recycles whole message rows. A positional path is
  // not stable across that recycle and would hand focus to whichever new row
  // happens to occupy the same offset; anchor the path inside the message so a
  // kept row can restore its own control and a recycled row has no match.
  const message = element.closest<HTMLElement>("[data-message-id]");
  if (message && root.contains(message)) {
    return `message:${message.dataset.messageId}:path:${regionElementPath(message, element)}`;
  }
  const tag = element.tagName.toLowerCase();
  const control = element as HTMLInputElement | HTMLSelectElement | HTMLTextAreaElement;
  if (["input", "select", "textarea"].includes(tag) && control.name) {
    const input = element as HTMLInputElement;
    const choice = tag === "input" && ["checkbox", "radio"].includes(input.type) ? `:${input.type}:${input.value}` : "";
    return `control:${tag}:${control.name}${choice}`;
  }
  return `path:${regionElementPath(root, element)}`;
}

function isRegionControl(element: HTMLElement): element is HTMLInputElement | HTMLSelectElement | HTMLTextAreaElement {
  return ["INPUT", "SELECT", "TEXTAREA"].includes(element.tagName);
}

// A closed dialog is not a draft in progress: its fields get re-filled from the
// current data when it opens, so carrying them across renders would only paste
// the previous scope's values (e.g. another Agent's model) into it.
function insideClosedDialog(element: HTMLElement): boolean {
  for (let node = element.parentElement; node; node = node.parentElement) {
    if (node.tagName === "DIALOG" && !(node as HTMLDialogElement).open) return true;
  }
  return false;
}

function shouldCaptureControl(element: HTMLInputElement | HTMLSelectElement | HTMLTextAreaElement): boolean {
  if (element.tagName !== "INPUT") return true;
  return !["button", "submit", "reset", "file", "hidden", "password"].includes((element as HTMLInputElement).type);
}

// Whether a control still holds exactly what its markup rendered. A control the
// user has not touched is "pristine": restoring its captured value would only
// replay the old render. That replay is wrong once the new render learned
// something the old DOM did not know — a settings field captured while its async
// load was still pending is empty, and writing that empty value back wipes the
// saved value the render just filled in. Only a control that moved away from its
// rendered default carries state the fresh markup cannot reproduce.
function controlIsPristine(element: HTMLInputElement | HTMLSelectElement | HTMLTextAreaElement): boolean {
  if (element.tagName === "SELECT") {
    const select = element as HTMLSelectElement;
    if (select.multiple) {
      const selected = [...select.selectedOptions].map(option => option.value);
      const defaults = [...select.options].filter(option => option.defaultSelected).map(option => option.value);
      return selected.length === defaults.length && selected.every((value, index) => value === defaults[index]);
    }
    // HTMLSelectElement has no defaultValue, so compare against the option the
    // markup selected: the first defaultSelected one, else the first enabled
    // option (what a browser shows for a select with no selected attribute).
    const options = [...select.options];
    const rendered = options.find(option => option.defaultSelected)
      ?? options.find(option => !option.disabled) ?? options[0];
    return select.value === (rendered?.value ?? "");
  }
  if (element.tagName === "INPUT") {
    const input = element as HTMLInputElement;
    if (["checkbox", "radio"].includes(input.type)) return input.checked === input.defaultChecked;
  }
  return element.value === (element as HTMLInputElement | HTMLTextAreaElement).defaultValue;
}

function shouldCaptureScroll(root: HTMLElement, element: HTMLElement): boolean {
  if (element === root || element.dataset.preserveScroll !== undefined) return true;
  if (["detected-list", "table-wrap", "channel-checkbox-list", "ctx-scroll", "ctx-view", "hardware-config", "terminal-history"].some(name => element.classList.contains(name))) return true;
  if (element.tagName === "PRE") return true;
  return element.scrollHeight > element.clientHeight || element.scrollWidth > element.clientWidth;
}

export function captureInteractiveRegion(root: HTMLElement | null): InteractiveRegionState | null {
  if (!root) return null;
  const elements = regionElements(root);
  const focus = document.activeElement instanceof HTMLElement && elements.includes(document.activeElement) ? document.activeElement : null;
  const selection = focus && isRegionControl(focus) ? focus : null;
  return {
    rootScrollTop: root.scrollTop,
    rootScrollLeft: root.scrollLeft,
    scroll: elements.filter(element => shouldCaptureScroll(root, element)).map(element => ({
      key: regionElementKey(root, element), top: element.scrollTop, left: element.scrollLeft,
    })),
    details: elements.filter(element => element.tagName === "DETAILS").map(element => ({
      key: regionElementKey(root, element), open: (element as HTMLDetailsElement).open,
    })),
    controls: elements.filter(isRegionControl).filter(shouldCaptureControl).filter(element => !insideClosedDialog(element)).map(element => {
      const input = element as HTMLInputElement;
      const select = element as HTMLSelectElement;
      return {
        key: regionElementKey(root, element),
        value: element.value,
        checked: element.tagName === "INPUT" && ["checkbox", "radio"].includes(input.type) ? input.checked : undefined,
        selected: element.tagName === "SELECT" && select.multiple ? [...select.selectedOptions].map(option => option.value) : undefined,
        disabled: element.disabled,
        pristine: controlIsPristine(element),
        selectionStart: "selectionStart" in element ? element.selectionStart : undefined,
        selectionEnd: "selectionEnd" in element ? element.selectionEnd : undefined,
      };
    }),
    expanded: elements.filter(element => element.classList.contains("expanded")).map(element => regionElementKey(root, element)),
    focusKey: focus ? regionElementKey(root, focus) : "",
    focusSelectionStart: selection && "selectionStart" in selection ? selection.selectionStart : undefined,
    focusSelectionEnd: selection && "selectionEnd" in selection ? selection.selectionEnd : undefined,
  };
}

// A select can only hold a value one of its options carries; an empty value is
// valid only when a placeholder option exists for it.
function selectValueSupported(select: HTMLSelectElement, value: string): boolean {
  return [...select.options].some(option => option.value === value);
}

export function restoreInteractiveRegion(root: HTMLElement | null, state: InteractiveRegionState | null, restoreRootScroll = true): void {
  if (!root || !state) return;
  const elements = regionElements(root);
  const byKey = new Map(elements.map(element => [regionElementKey(root, element), element]));
  for (const detail of state.details) {
    const element = byKey.get(detail.key);
    if (element?.tagName === "DETAILS") (element as HTMLDetailsElement).open = detail.open;
  }
  for (const saved of state.controls) {
    const element = byKey.get(saved.key);
    if (!element || !isRegionControl(element) || !shouldCaptureControl(element)) continue;
    // A disabled placeholder becoming enabled represents new live data. Keep
    // its newly rendered default rather than restoring the placeholder value.
    if (saved.disabled && !element.disabled) continue;
    // An untouched control has nothing of its own to restore: the fresh markup
    // already carries whatever the render knows now. Replaying the captured
    // value would undo an async load that finished between the two renders.
    if (saved.pristine) continue;
    const input = element as HTMLInputElement;
    const select = element as HTMLSelectElement;
    if (saved.checked !== undefined && element.tagName === "INPUT") input.checked = saved.checked;
    else if (saved.selected && element.tagName === "SELECT") {
      const selected = new Set(saved.selected);
      [...select.options].forEach(option => { option.selected = selected.has(option.value); });
    } else if (element.tagName === "SELECT") {
      // A select must never be left holding a value none of its options carry:
      // that is selectedIndex -1, and everything derived from the control (the
      // workspace list, the offered skills, the runtime fields) silently empties
      // out. The saved value can be stale this way when the previous render
      // captured the select before its options loaded or its option was removed,
      // so an unsupported value falls back to the freshly rendered default.
      if (selectValueSupported(select, saved.value)) element.value = saved.value;
      else if (select.selectedIndex < 0 && select.options.length > 0) select.selectedIndex = 0;
    } else element.value = saved.value;
    if (saved.selectionStart !== undefined && "setSelectionRange" in element) {
      try { element.setSelectionRange(saved.selectionStart, saved.selectionEnd ?? saved.selectionStart); } catch { /* unsupported input type */ }
    }
  }
  const expanded = new Set(state.expanded);
  for (const element of elements) {
    if (expanded.has(regionElementKey(root, element))) element.classList.add("expanded");
  }
  const focus = state.focusKey ? byKey.get(state.focusKey) : null;
  if (focus && !focus.hasAttribute("disabled")) {
    try { focus.focus({preventScroll: true}); } catch { focus.focus(); }
    if (isRegionControl(focus) && state.focusSelectionStart !== undefined && "setSelectionRange" in focus) {
      try { focus.setSelectionRange(state.focusSelectionStart, state.focusSelectionEnd ?? state.focusSelectionStart); } catch { /* unsupported input type */ }
    }
  }
  for (const saved of state.scroll) {
    if (!restoreRootScroll && saved.key === "$root") continue;
    const element = byKey.get(saved.key);
    if (element) {
      element.scrollTop = saved.top;
      element.scrollLeft = saved.left;
    }
  }
  if (restoreRootScroll) {
    root.scrollTop = state.rootScrollTop;
    root.scrollLeft = state.rootScrollLeft;
  }
}

export function replaceInteractiveRegion(root: HTMLElement, html: string, restoreRootScroll = true): void {
  const state = captureInteractiveRegion(root);
  root.innerHTML = html;
  restoreInteractiveRegion(root, state, restoreRootScroll);
}

interface AgentSessionAPI {
  compactAgentSession(taskID: string, agentID: string): Promise<unknown>;
  resetAgentSession(taskID: string, agentID: string): Promise<unknown>;
}

export async function executeAgentSessionAction(
  api: AgentSessionAPI,
  taskID: string,
  agentID: string,
  action: "compact" | "reset",
): Promise<boolean> {
  if (!window.confirm(t(action === "compact" ? "task.action.compactConfirm" : "task.action.resetConfirm", {agent: agentID}))) return false;
  if (action === "compact") await api.compactAgentSession(taskID, agentID);
  else await api.resetAgentSession(taskID, agentID);
  return true;
}

// Shared so the hardware terminal copies through the same path as message
// bubbles: the async clipboard API where it exists, and a hidden-textarea
// fallback where it does not (plain HTTP, or a browser that withholds it).
export async function copyText(value: string): Promise<void> {
  if (navigator.clipboard?.writeText) {
    await navigator.clipboard.writeText(value);
    return;
  }
  const textarea = document.createElement("textarea");
  textarea.value = value;
  textarea.style.position = "fixed";
  textarea.style.opacity = "0";
  document.body.append(textarea);
  textarea.select();
  document.execCommand("copy");
  textarea.remove();
}

export function resizeGrowingTextarea(textarea: HTMLTextAreaElement): void {
  if (!textarea.clientWidth) return;
  const {borderTopWidth, borderBottomWidth, maxHeight} = getComputedStyle(textarea);
  const scrollTop = textarea.scrollTop;
  textarea.style.overflowY = "hidden";
  textarea.style.height = "0px";
  const height = textarea.scrollHeight + parseFloat(borderTopWidth) + parseFloat(borderBottomWidth);
  const limit = parseFloat(maxHeight);
  textarea.style.height = `${Math.min(height, limit)}px`;
  if (height > limit) {
    textarea.style.overflowY = "auto";
    textarea.scrollTop = scrollTop;
  }
}

export function setMessageExpanded(message: HTMLElement, expanded: boolean): void {
  const preview = message.querySelector<HTMLElement>(".message-preview");
  const full = message.querySelector<HTMLElement>(".message-full-text");
  const toggle = message.querySelector<HTMLButtonElement>("[data-toggle-message]");
  const top = message.querySelector<HTMLButtonElement>("[data-collapse-message]");
  if (!preview || !full || !toggle || !top) return;
  message.classList.toggle("expanded", expanded);
  preview.hidden = expanded;
  full.hidden = !expanded;
  top.hidden = !expanded;
  toggle.setAttribute("aria-expanded", String(expanded));
  toggle.textContent = expanded ? tr("收起") : t("conversation.expandMessage", {
    count: Number(message.dataset.messageChars || 0).toLocaleString(),
  });
}

const boundMessageBubbleControls = new WeakSet<Element>();

export function bindMessageBubbleControls(root: ParentNode = document): void {
  const each = <T extends Element>(selector: string, setup: (element: T) => void) => {
    root.querySelectorAll<T>(selector).forEach(element => {
      if (boundMessageBubbleControls.has(element)) return;
      boundMessageBubbleControls.add(element);
      setup(element);
    });
  };
  root.querySelectorAll<HTMLElement>(".message").forEach(message => {
    if (boundMessageBubbleControls.has(message)) return;
    boundMessageBubbleControls.add(message);
    const preview = message.querySelector<HTMLElement>(".message-preview");
    const full = message.querySelector<HTMLElement>(".message-full-text");
    const toggle = message.querySelector<HTMLButtonElement>("[data-toggle-message]");
    toggle?.addEventListener("click", () => setMessageExpanded(message, !message.classList.contains("expanded")));
    message.querySelector("[data-collapse-message]")?.addEventListener("click", () => {
      setMessageExpanded(message, false);
      toggle?.focus({preventScroll: true});
    });
    const copy = message.querySelector<HTMLButtonElement>("[data-copy-message]");
    copy?.addEventListener("click", async () => {
      const text = full || preview;
      if (!text) return;
      await copyText(message.dataset.copyMessageSource ?? text.innerText);
      copy.classList.add("copied");
      window.setTimeout(() => copy.classList.remove("copied"), 1200);
    });
  });
  const dialog = root.querySelector<HTMLDialogElement>("#image-preview-dialog");
  const previewImage = dialog?.querySelector<HTMLImageElement>("[data-image-preview-image]");
  const previewTitle = dialog?.querySelector<HTMLElement>("[data-image-preview-title]");
  const download = dialog?.querySelector<HTMLAnchorElement>("[data-image-preview-download]");
  each<HTMLButtonElement>("[data-image-preview]", button => button.addEventListener("click", () => {
    if (!dialog || !previewImage || !download) return;
    const url = button.dataset.imagePreview || "";
    const name = button.dataset.imageName || "图片";
    previewImage.src = url;
    previewImage.alt = name;
    download.href = url;
    download.download = name;
    if (previewTitle) previewTitle.textContent = name;
    dialog.showModal();
  }));
  each<HTMLElement>("[data-image-preview-close]", button => button.addEventListener("click", () => dialog?.close()));
  if (dialog && !boundMessageBubbleControls.has(dialog)) {
    boundMessageBubbleControls.add(dialog);
    dialog.addEventListener("click", event => {
      if (event.target === dialog) dialog.close();
    });
    dialog.addEventListener("close", () => {
      if (previewImage) previewImage.removeAttribute("src");
    });
  }
}

const dialogDismissSelector = "[data-close],[data-setup-close],[data-onboarding-close],[data-kb-close],[data-mcp-close]";

function dialogEntryVisible(element: HTMLElement): boolean {
  return element.getClientRects().length > 0;
}

// Native showModal() focuses the first tabbable element, which is the icon-only
// close button in every AHA dialog header. Land on the first meaningful control
// instead; read-only dialogs focus their heading.
function dialogEntryTarget(dialog: HTMLDialogElement): HTMLElement | null {
  const control = [...dialog.querySelectorAll<HTMLElement>(
    "input:not([type='hidden']):not([disabled]), select:not([disabled]), textarea:not([disabled])",
  )].find(dialogEntryVisible);
  if (control) return control;
  const heading = dialog.querySelector<HTMLElement>(".dialog-head h2, h2, h3");
  if (heading) {
    if (!heading.hasAttribute("tabindex")) heading.setAttribute("tabindex", "-1");
    return heading;
  }
  const action = [...dialog.querySelectorAll<HTMLElement>("button:not([disabled]), a[href]")]
    .find(element => !element.matches(dialogDismissSelector) && dialogEntryVisible(element));
  return action || dialog;
}

let dialogEntryFocusInstalled = false;
const dialogEntrySeen = new WeakSet<HTMLDialogElement>();

// One document-level listener covers every dialog, including the ones created
// dynamically by the channel and workbench code, without touching each opener.
export function installDialogEntryFocus(): void {
  if (typeof document === "undefined" || dialogEntryFocusInstalled) return;
  dialogEntryFocusInstalled = true;
  document.addEventListener("focusin", event => {
    const target = event.target;
    if (!(target instanceof HTMLElement)) return;
    const dialog = target.closest("dialog[open]");
    if (!(dialog instanceof HTMLDialogElement) || dialogEntrySeen.has(dialog)) return;
    dialogEntrySeen.add(dialog);
    if (!target.matches(dialogDismissSelector)) return;
    const next = dialogEntryTarget(dialog);
    if (next && next !== target) next.focus({preventScroll: true});
  });
  // close does not bubble, but capture still reaches the document.
  document.addEventListener("close", event => {
    if (event.target instanceof HTMLDialogElement) dialogEntrySeen.delete(event.target);
  }, true);
}

export interface PageSlice<T> {
  items: T[];
  page: number;
  pages: number;
  total: number;
}

// Client-side list pagination. The requested page is clamped rather than
// trusted: a filter, delete, or data refresh can shrink the list between the
// click and the next render.
export function paginateItems<T>(items: T[], requestedPage: number, pageSize: number): PageSlice<T> {
  const size = Math.max(1, Math.floor(pageSize) || 1);
  const total = items.length;
  const pages = Math.max(1, Math.ceil(total / size));
  const page = Math.min(pages, Math.max(1, Math.floor(requestedPage) || 1));
  const start = (page - 1) * size;
  return {items: items.slice(start, start + size), page, pages, total};
}

export function textMatchesQuery(values: Array<string | null | undefined>, query: string): boolean {
  const needle = query.trim().toLowerCase();
  if (!needle) return true;
  return values.some(value => String(value ?? "").toLowerCase().includes(needle));
}

export function paginationHTML(kind: string, slice: PageSlice<unknown>, totalLabel = ""): string {
  if (slice.total === 0) return "";
  const label = totalLabel || `共 ${slice.total} 个`;
  const controls = slice.pages > 1
    ? `<div class="pager-controls"><button type="button" data-page-kind="${kind}" data-page-delta="-1"${slice.page <= 1 ? " disabled" : ""}>上一页</button><span>第 ${slice.page}/${slice.pages} 页</span><button type="button" data-page-kind="${kind}" data-page-delta="1"${slice.page >= slice.pages ? " disabled" : ""}>下一页</button></div>`
    : "";
  return `<div class="list-footer list-footer-${kind}"><span>${label}</span>${controls}</div>`;
}

// Form checkbox state as bindForm sees it. Its callback receives a FormData,
// not the form element, and a checkbox appears in FormData only when it is
// checked; calling querySelector on FormData throws before any request is made.
export function formCheckbox(form: FormData, name: string): boolean {
  return form.get(name) !== null;
}

// Model health status describes whether the configured account can call this
// model right now. It is a different question from the protocol probe above:
// 429 is throttling, 402/quota wording is an exhausted balance, and 404 means
// the gateway does not serve this model. The wording must not collapse those
// into "protocol unsupported".
export type ModelHealthTone = "good" | "warn" | "bad" | "muted";

export interface ModelHealthView {
  status: string;
  source?: "protocol_probe";
  http_status?: number;
  endpoint?: string;
  retry_after_seconds?: number;
  detail?: string;
}

export interface ModelHealthDisplay {
  label: string;
  tone: ModelHealthTone;
  hint: string;
}

export function modelHealthDisplay(health?: ModelHealthView): ModelHealthDisplay | undefined {
  if (!health) return undefined;
  const retry = Number(health.retry_after_seconds || 0);
  switch (health.status) {
    case "checking":
      return {label: "检测中…", tone: "muted", hint: "正在向模型端点发送一次最小请求。"};
    case "ok":
      return {label: "可用", tone: "good", hint: health.source === "protocol_probe"
        ? "添加前的协议探测已通过。点击检测可验证当前后端配置。" : "当前账号可以正常调用该模型。"};
    case "rate_limited":
      return {label: retry > 0 ? `限流 · ${retry} 秒后重试` : "限流", tone: "warn", hint: health.source === "protocol_probe"
        ? "添加前的协议探测遇到限流。可以稍后再次检测。" : "账号被限流，稍后重试；这不是模型或协议不可用。"};
    case "unauthorized":
      return {label: "鉴权失败", tone: "bad", hint: "API Key 无效、已过期，或没有该模型的权限。"};
    case "quota_exhausted":
      return {label: "余额不足", tone: "bad", hint: "账号余额或配额不足，需要充值或提升配额。"};
    case "model_not_found":
      return {label: "模型不存在", tone: "bad", hint: "Provider 不提供这个模型名，检查 wire_model 是否写错。"};
    case "rejected":
      return {label: "请求被拒绝", tone: "warn", hint: "请求参数或模型配置被拒绝；这不是余额或鉴权结论。"};
    case "unavailable":
      return {label: "不可用", tone: "bad", hint: "网关超时、不可达或返回服务端错误。"};
    case "error":
      return {label: "检测失败", tone: "muted", hint: "检测请求没有完成，可重试。"};
    default:
      return {label: "未确认", tone: "muted", hint: "网关响应无法判断账号当前是否可用。"};
  }
}

// The badge title carries the same HTTP/endpoint/summary evidence the old
// inline <details> exposed. Keeping it in the tooltip means the compact action
// cell has a bounded width: a long endpoint or error summary cannot push the
// model name down to zero at narrow desktop widths.
function modelHealthEvidence(health?: ModelHealthView): string {
  if (!health || health.status === "checking") return "";
  const facts: string[] = [];
  if (health.http_status) facts.push(`HTTP ${health.http_status}`);
  if (health.endpoint) facts.push(String(health.endpoint));
  if (health.detail) facts.push(String(health.detail));
  return facts.join(" · ");
}

export function renderModelHealthBadge(health?: ModelHealthView): string {
  const display = modelHealthDisplay(health);
  if (!display) return `<span class="status">未检测</span>`;
  const tone = display.tone === "muted" ? "" : ` ${display.tone}`;
  const evidence = modelHealthEvidence(health);
  const title = evidence ? `${display.hint} · ${evidence}` : display.hint;
  return `<span class="status${tone}" title="${escapeWorkspaceHTML(title)}">${escapeWorkspaceHTML(display.label)}</span>`;
}

// renderModelHealthCell is the whole row control: badge and one-shot button.
// Only this row's health state changes, so a failure or a slow gateway cannot
// disable checks on other rows.
export function renderModelHealthCell(modelID: string, health?: ModelHealthView): string {
  const checking = health?.status === "checking";
  return `<div class="model-health">${renderModelHealthBadge(health)}<button type="button" data-check-model="${escapeWorkspaceHTML(modelID)}" class="health-check-button"${checking ? " disabled" : ""}>${checking ? "检测中…" : "检测"}</button></div>`;
}

export interface LatestRequestOptions<T> {
  load: () => Promise<T>;
  onResolve: (value: T) => void;
  onError: (message: string) => void;
  // Runs once for the newest request only, whether it resolved or failed.
  // Callers use it to render after the outcome lands.
  onSettled?: () => void;
}

export interface LatestRequestController {
  start: () => void;
  invalidate: () => void;
}

// createLatestRequest keeps a modal's async state from being written by an
// older response. A second start (retry, reopen) or invalidate (close) makes
// every earlier promise a no-op, so a slow failure cannot overwrite a newer
// preview and a late success cannot reopen a closed dialog.
export function createLatestRequest<T>(options: LatestRequestOptions<T>): LatestRequestController {
  let token = 0;
  return {
    start() {
      const current = ++token;
      void options.load().then(value => {
        if (current !== token) return;
        options.onResolve(value);
      }, error => {
        if (current !== token) return;
        options.onError(error instanceof Error ? error.message : String(error));
      }).finally(() => {
        if (current !== token) return;
        options.onSettled?.();
      });
    },
    invalidate() {
      token++;
    },
  };
}

// CSS zoom leaves client coordinates and bounding rects in viewport pixels.
// Layout sizes (clientHeight, scrollTop and lengths written to CSS) are local.
export function uiScale(): number {
  return typeof document === "undefined" ? 1
    : Number(document.documentElement?.style?.getPropertyValue("--ui-scale")) || 1;
}

export function layoutPixels(viewportPixels: number): number {
  return viewportPixels / uiScale();
}

export function layoutViewportWidth(): number {
  return typeof window === "undefined" ? 0 : layoutPixels(window.innerWidth);
}

export function layoutViewportHeight(): number {
  return typeof window === "undefined" ? 0 : layoutPixels(window.innerHeight);
}

export interface PointerEnvironment {
  coarse: boolean;
  fine: boolean;
  maxTouchPoints: number;
}

export function pointerEnvironment(): PointerEnvironment {
  return {
    coarse: Boolean(window.matchMedia?.("(pointer: coarse)").matches),
    fine: Boolean(window.matchMedia?.("(pointer: fine)").matches),
    maxTouchPoints: navigator.maxTouchPoints,
  };
}

// Touch points alone do not make touch the primary input: a PC with a touch
// screen, pen tablet or remote-desktop touch forwarding reports them while it is
// driven by mouse and keyboard. They only count without a fine primary pointer.
export function touchIsPrimaryInput({coarse, fine, maxTouchPoints}: PointerEnvironment): boolean {
  return coarse || (!fine && maxTouchPoints > 0);
}

// Unmodified Enter submits the composer. Narrow and touch-first screens keep it
// as a newline for their soft keyboard.
export function composerEnterSubmits(
  event: Pick<KeyboardEvent, "key" | "shiftKey" | "ctrlKey" | "metaKey" | "altKey">,
  layoutWidth: number,
  pointer: PointerEnvironment,
): boolean {
  return event.key === "Enter" && !event.shiftKey && !event.ctrlKey && !event.metaKey && !event.altKey
    && layoutWidth > 760 && !touchIsPrimaryInput(pointer);
}

export function layoutRect(element: Element): DOMRect {
  const rect = element.getBoundingClientRect();
  const scale = uiScale();
  return scale === 1 ? rect : new DOMRect(rect.x / scale, rect.y / scale, rect.width / scale, rect.height / scale);
}

// Keep an anchored top-layer dialog inside the logical viewport, including
// after lazy content changes its height. Native dialog focus/trapping stays
// in effect. Keyboard-only opens can keep the normal modal position.
export function anchorViewportDialog(dialog: HTMLDialogElement, trigger: Element | null): void {
  if (!trigger?.isConnected || trigger === document.body) return;
  const place = () => {
    if (!dialog.open || !trigger.isConnected || layoutViewportWidth() <= 760) {
      dialog.style.removeProperty("inset");
      dialog.style.removeProperty("margin");
      return;
    }
    const anchor = layoutRect(trigger);
    if (!anchor.width || !anchor.height) return;
    const {width, height} = layoutRect(dialog);
    const gap = 8;
    const maxX = Math.max(gap, layoutViewportWidth() - width - gap);
    const maxY = Math.max(gap, layoutViewportHeight() - height - gap);
    const side = anchor.right + gap <= maxX ? anchor.right + gap
      : anchor.left - width - gap >= gap ? anchor.left - width - gap : null;
    const left = Math.max(gap, Math.min(maxX, side ?? anchor.left));
    const top = Math.max(gap, Math.min(maxY, side === null ? anchor.bottom + gap : anchor.top));
    dialog.style.margin = "0";
    dialog.style.inset = `${top}px auto auto ${left}px`;
  };
  const observer = new ResizeObserver(place);
  const start = () => {
    if (!dialog.open) return;
    opening.disconnect();
    place();
    observer.observe(dialog);
    window.addEventListener("resize", place);
  };
  const opening = new MutationObserver(start);
  dialog.addEventListener("close", () => {
    opening.disconnect();
    observer.disconnect();
    window.removeEventListener("resize", place);
    dialog.style.removeProperty("inset");
    dialog.style.removeProperty("margin");
  }, {once: true});
  if (dialog.open) start();
  else opening.observe(dialog, {attributes: true, attributeFilter: ["open"]});
}
