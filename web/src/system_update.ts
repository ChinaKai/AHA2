import {api} from "./api.js";
import {t, currentLocale, formatLocaleDateTime, type Locale} from "./i18n.js";
import {renderMarkdown} from "./markdown.js";
import {applyUpdateView} from "./update_badge.js";

type Phase = "idle" | "checking" | "downloading" | "verifying" | "installing" | "restarting" | "succeeded" | "failed";
type UpdateStatus = {
  state: Phase;
  target_version?: string;
  from_version?: string;
  downloaded_bytes: number;
  total_bytes: number;
  error?: string;
  log_path?: string;
  started_at?: string;
};
type UpdateView = {
  current_version: string;
  can_upgrade: boolean;
  reason?: string;
  reason_code?: "development" | "platform" | "installation" | "missing_assets" | "oversize";
  latest_version?: string;
  release_url?: string;
  published_at?: string;
  checked_at?: string;
  has_update: boolean;
  active_task_count: number;
  status: UpdateStatus;
};
type Changes = {
  from_version: string;
  target_version: string;
  releases: {version: string; release_url: string; published_at?: string; body?: string}[];
  complete: boolean;
};
type UpdateError = Error & {code?: string; body?: {active_task_count?: number}};
const copy = {
  title: ["版本更新", "Software update"],
  current: ["当前版本 {version}", "Current version {version}"],
  latest: ["GitHub 最新版本 {version}", "Latest GitHub version {version}"],
  checked: ["上次检查 {date}", "Last checked {date}"],
  published: ["发布于 {date}", "Published {date}"],
  check: ["检查更新", "Check for updates"],
  upgrade: ["立即升级", "Upgrade now"],
  found: ["发现新版本 {version}", "Update available: {version}"],
  upToDate: ["当前已是最新版本", "You're up to date"],
  release: ["查看 GitHub Release", "View GitHub release"],
  manual: ["前往 Release 下载", "Download from GitHub"],
  notes: ["更新日志", "Release notes"],
  loadingNotes: ["正在读取更新说明…", "Loading release notes…"],
  noNotes: ["此 Release 暂无当前语言的更新说明。", "No release notes are available in this language."],
  notesUnavailable: ["暂时无法读取这个版本范围的更新说明。", "Release notes for this version range are unavailable."],
  notesPartial: ["GitHub 只返回了部分 Release。", "GitHub returned only part of the release history."],
  notesRange: ["{from} 至 {to}", "{from} to {to}"],
  confirm: ["升级会中断 {count} 个正在运行的任务并重启 AHA2。继续升级？", "Upgrading will interrupt {count} running task(s) and restart AHA2. Continue?"],
  checking: ["正在检查更新…", "Checking for updates…"],
  starting: ["正在准备升级…", "Preparing the update…"],
  downloading: ["正在下载升级包", "Downloading the update"],
  verifying: ["正在校验 SHA-256", "Verifying SHA-256"],
  installing: ["正在启动安装器", "Starting the installer"],
  restarting: ["AHA2 正在安装并重启，完成后将自动刷新。", "AHA2 is installing and restarting. This page will reload when it is ready."],
  succeeded: ["升级成功，当前运行 {version}。", "Update complete. AHA2 is running {version}."],
  failed: ["升级失败", "Update failed"],
  log: ["安装日志 {path}", "Install log {path}"],
  checkFailed: ["检查更新失败。", "Couldn't check for updates."],
  applyFailed: ["启动升级失败。", "Couldn't start the update."],
  reconnectFailed: ["暂未确认服务恢复，请查看安装日志。", "AHA2 hasn't confirmed its restart. Check the install log."],
  development: ["开发或非标准构建不支持一键升级。", "One-click updates require a versioned release build."],
  platform: ["当前系统或架构没有一键升级安装包。", "One-click updates aren't available for this OS or architecture."],
  installation: ["当前安装环境不支持一键升级。", "This installation doesn't support one-click updates or automatic restart."],
  missing_assets: ["此 Release 缺少当前平台安装包或 SHA256SUMS。", "This release is missing the package for this platform or SHA256SUMS."],
  oversize: ["当前平台安装包超过 512 MiB，无法一键升级。", "The package exceeds the 512 MiB one-click update limit."],
} satisfies Record<string, readonly [string, string]>;

const statusEndpoint = "/api/v1/system/update";
const marker = "aha2.system-update.target";
const maxReconnectMs = 34 * 60_000;
let view: UpdateView | undefined;
let container: HTMLElement | null = null;
let checking = false;
let applying = false;
let reconnecting = false;
let pollTimer: number | undefined;
let polling = false;
let error = "";
let pendingTarget = "";
let changes: Changes | undefined;
let changesFor = "";
let loadingChanges = false;

function label(key: keyof typeof copy, data: Record<string, string | number> = {}): string {
  return copy[key][currentLocale() === "zh-CN" ? 0 : 1].replace(/\{(\w+)\}/g, (_, name) => String(data[name] ?? ""));
}

function escape(value: unknown): string {
  return String(value ?? "").replaceAll("&", "&amp;").replaceAll("<", "&lt;").replaceAll(">", "&gt;")
    .replaceAll('"', "&quot;").replaceAll("'", "&#39;");
}

function active(status = view?.status.state): boolean {
  return status === "downloading" || status === "verifying" || status === "installing" || status === "restarting";
}

function releaseLink(value?: string): string {
  try {
    const url = new URL(value || "");
    if (url.origin === "https://github.com" && url.pathname.startsWith("/ChinaKai/AHA2/releases/tag/")) return url.href;
  } catch { /* The version panel still works without a link. */ }
  return "";
}

export function localizedNotes(body: string, locale: Locale): string {
  const sections: Record<Locale, string[]> = {"zh-CN": [], "en-US": []};
  const common: string[] = [];
  let language: Locale | undefined;
  let fence = "";
  let diff = false;
  let contributors = false;
  for (const line of body.split(/\r?\n/)) {
    const lineText = line.trim();
    const delimiter = lineText.match(/^(`{3,}|~{3,})/)?.[1];
    if (delimiter) {
      if (!fence) fence = delimiter;
      else if (delimiter[0] === fence[0] && delimiter.length >= fence.length) fence = "";
      continue;
    }
    if (fence) continue;
    // Also drop a pasted raw diff and GitHub's comparison-only placeholder.
    if (/^(diff --git |@@ |Index: )/.test(lineText)) diff = true;
    if (diff && !/^#{1,6}\s/.test(lineText)) continue;
    if (/^(?:\*{1,3}|__)?(?:full changelog|完整更新日志|完整变更日志)(?:\*{1,3}|__)?[:：]/i.test(lineText) ||
        /^<?https:\/\/github\.com\/ChinaKai\/AHA2\/compare\//i.test(lineText)) continue;
    const heading = lineText.match(/^#{1,6}\s+(.+?)\s*#*$/)?.[1];
    if (heading) {
      diff = false;
      contributors = /^new contributors$/i.test(heading);
      if (contributors) continue;
      if (/^(zh(?:[-_]cn)?\b|中文|简体中文|chinese\b)/i.test(heading)) {
        language = "zh-CN";
        continue;
      }
      if (/^(en(?:[-_]us)?\b|english\b|英文)/i.test(heading)) {
        language = "en-US";
        continue;
      }
    }
    if (!contributors) (language ? sections[language] : common).push(line);
  }
  const commonText = common.join("\n").trim();
  const commonLocale = /\p{Script=Han}/u.test(commonText) ? "zh-CN" : "en-US";
  const selected = [...(commonLocale === locale ? common : []), ...sections[locale]];
  return selected.some(line => line.trim() && !/^#{1,6}\s/.test(line.trim())) ? selected.join("\n").trim() : "";
}

function notesMarkup(open: boolean): string {
  if (!view?.latest_version || (!view.has_update && view.reason_code !== "development")) return "";
  let content = escape(label(loadingChanges ? "loadingNotes" : "notesUnavailable"));
  if (changes?.target_version && changes.releases?.length) {
    const range = changes.from_version ? label("notesRange", {from: changes.from_version, to: changes.target_version}) : "";
    content = `${range ? `<p class="field-help">${escape(range)}</p>` : ""}
      ${changes.complete ? "" : `<p>${label("notesPartial")}</p>`}
      ${changes.releases.map(note => {
        const link = releaseLink(note.release_url);
        const name = escape(note.version);
        const body = localizedNotes(note.body || "", currentLocale());
        return `<section><h3>${link ? `<a href="${escape(link)}" target="_blank" rel="noopener noreferrer">${name}</a>` : name}</h3>
          ${body ? renderMarkdown(body) : `<p class="field-help">${label("noNotes")}</p>`}</section>`;
      }).join("")}`;
  }
  return `<details class="system-update-notes" ${open ? "open" : ""}>
    <summary>${label("notes")}</summary>
    <div class="markdown-body" style="max-height:15rem;overflow:auto;overscroll-behavior:contain">${content}</div>
  </details>`;
}

async function loadNotes(force: boolean): Promise<void> {
  const target = view?.latest_version;
  if (!target || (!view?.has_update && view?.reason_code !== "development")) return;
  if (loadingChanges || (!force && target === changesFor)) return;
  loadingChanges = true;
  changesFor = target;
  changes = undefined;
  render();
  try {
    const result = await api.request<Changes>("/api/v1/system/update/changes", {signal: AbortSignal.timeout(18_000)});
    if (view?.latest_version === target && result.target_version === target) changes = result;
  } catch { /* Version detection and upgrades remain usable if GitHub comparison fails. */ }
  finally {
    loadingChanges = false;
    render();
    if (view?.latest_version !== target) void loadNotes(false);
  }
}

function bytes(value: number): string {
  return new Intl.NumberFormat(currentLocale(), {
    style: "unit", unit: "megabyte", unitDisplay: "short", maximumFractionDigits: 1,
  }).format(value / 1_000_000);
}

let dismissedVersion = "";
const dismissalKey = "aha2.dismissedUpdate";
try { dismissedVersion = localStorage.getItem(dismissalKey) || ""; } catch { /* Storage may be disabled. */ }

function statusMarkup(status: UpdateStatus | undefined): string {
  if (!status) return "";
  if (reconnecting || status.state === "restarting") return escape(label("restarting"));
  if (status.state === "succeeded") {
    const version = view?.current_version || "";
    if (version === dismissedVersion || view?.has_update) return "";
    return `<span>${escape(label("succeeded", {version}))}</span> <button type="button" data-dismiss-update>${t("settings.dismissUpdate")}</button>`;
  }
  if (status.state === "failed") return `<strong>${escape(label("failed"))}</strong><div>${escape(status.error)}</div>`;
  if (status.state === "verifying" || status.state === "installing") return escape(label(status.state));
  if (status.state !== "downloading") return "";
  const total = status.total_bytes;
  const percent = total > 0 ? Math.min(100, Math.floor(status.downloaded_bytes * 100 / total)) : 0;
  const title = label("downloading");
  const amount = total > 0 ? `${percent}% · ${bytes(status.downloaded_bytes)} / ${bytes(total)}` : bytes(status.downloaded_bytes);
  return `${escape(title)} · ${escape(amount)} <progress aria-label="${escape(title)}" max="100"${total > 0 ? ` value="${percent}"` : ""}></progress>`;
}

function render(): void {
  if (!container?.isConnected) return;
  const notes = container.querySelector<HTMLDetailsElement>(".system-update-notes");
  const notesOpen = notes?.open ?? true;
  const busy = checking || applying || (active() && !error);
  const release = releaseLink(view?.release_url);
  const checked = view?.checked_at ? label("checked", {date: formatLocaleDateTime(view.checked_at)}) : "";
  const report = view?.has_update ? label("found", {version: view.latest_version || ""})
    : view?.reason_code === "development" && view.latest_version ? label("latest", {version: view.latest_version})
    : view?.latest_version ? label("upToDate") : "";
  const reason = view?.reason_code
    ? currentLocale() === "zh-CN" && view.reason ? view.reason : label(view.reason_code)
    : "";
  const banner = applying ? escape(label("starting")) : checking ? escape(label("checking")) : statusMarkup(view?.status);
  const log = view?.status.log_path && (view.status.state === "failed" || error)
    ? label("log", {path: view.status.log_path}) : "";
  container.innerHTML = `<div class="panel-head">
      <strong>${label("title")}</strong>
      <button type="button" data-update-check ${busy ? "disabled" : ""}>${label("check")}</button>
    </div>
    <div style="display:grid;gap:8px;padding:12px 15px;overflow-wrap:anywhere">
      <div class="field-help">${view ? escape(label("current", {version: view.current_version})) : ""}${checked ? ` · ${escape(checked)}` : ""}</div>
      ${report ? `<div><strong ${view?.has_update ? 'style="color:var(--color-accent)"' : ""}>${escape(report)}</strong>
        ${view?.published_at ? ` <small>${escape(label("published", {date: formatLocaleDateTime(view.published_at)}))}</small>` : ""}
        ${release ? ` <a class="system-update-link" href="${escape(release)}" target="_blank" rel="noopener noreferrer">${label(view?.can_upgrade ? "release" : "manual")}</a>` : ""}</div>` : ""}
      ${notesMarkup(notesOpen)}
      ${reason ? `<div class="field-help">${escape(reason)}</div>` : ""}
      ${view?.has_update && view.can_upgrade ? `<div><button type="button" class="primary" data-update-apply ${busy ? "disabled" : ""}>${label("upgrade")}</button></div>` : ""}
      ${banner ? `<div role="status">${banner}</div>` : ""}
      ${error ? `<div class="form-error" role="alert">${escape(error)}</div>` : ""}
      ${log ? `<small>${escape(log)}</small>` : ""}
    </div>`;
  container.querySelector<HTMLButtonElement>("[data-update-check]")!.onclick = () => { void check(true); };
  const dismiss = container.querySelector<HTMLButtonElement>("[data-dismiss-update]");
  if (dismiss) dismiss.onclick = () => {
    dismissedVersion = view?.current_version || "";
    try { localStorage.setItem(dismissalKey, dismissedVersion); } catch { /* Keep the in-memory dismissal. */ }
    render();
  };
  const upgrade = container.querySelector<HTMLButtonElement>("[data-update-apply]");
  if (upgrade) upgrade.onclick = () => { void apply(); };
}

function rememberTarget(target: string): void {
  pendingTarget = target;
  try {
    if (target) sessionStorage.setItem(marker, target);
    else sessionStorage.removeItem(marker);
  } catch { /* In-memory recovery still works without storage. */ }
}

function accept(next: UpdateView): void {
  if (!next?.status || typeof next.current_version !== "string") throw new Error(label("checkFailed"));
  view = next;
  // A previous successful upgrade can coexist with a newer release.
  applyUpdateView(next);
  reconnecting = false;
  if (active() && next.status.target_version) rememberTarget(next.status.target_version);
  if (next.status.state === "succeeded" && pendingTarget && next.status.target_version === pendingTarget &&
      next.current_version !== next.status.from_version) {
    rememberTarget("");
    window.location.reload();
  }
  if (next.status.state === "failed") rememberTarget("");
  render();
}

function errorMessage(key: "checkFailed" | "applyFailed", detail: unknown): string {
  return `${label(key)} ${detail instanceof Error ? detail.message : ""}`.trim();
}

async function check(force: boolean): Promise<void> {
  if (checking || applying) return;
  checking = true;
  error = "";
  render();
  try {
    if (!force || active()) accept(await api.request<UpdateView>(statusEndpoint, {signal: AbortSignal.timeout(6000)}));
    if (!active()) {
      accept(await api.request<UpdateView>("/api/v1/system/update/check", {
        method: "POST", body: JSON.stringify({force}), signal: AbortSignal.timeout(20_000),
      }));
    }
    void loadNotes(force);
  } catch (reason) {
    error = errorMessage("checkFailed", reason);
  } finally {
    checking = false;
    render();
    schedulePoll();
  }
}

async function apply(): Promise<void> {
  const target = view?.latest_version;
  if (!target || applying || checking || active()) return;
  const count = view?.active_task_count ?? 0;
  if (count && !window.confirm(label("confirm", {count}))) return;
  applying = true;
  error = "";
  render();
  const send = (confirm: boolean) => api.request<UpdateView>("/api/v1/system/update/apply", {
    method: "POST", body: JSON.stringify({target_version: target, confirm_interrupt_active_tasks: confirm}),
    signal: AbortSignal.timeout(25_000),
  });
  try {
    try {
      accept(await send(count > 0));
    } catch (reason) {
      const conflict = reason as UpdateError;
      const activeCount = conflict?.body?.active_task_count;
      if (conflict?.code === "system_update_busy") {
        accept(await api.request<UpdateView>(statusEndpoint, {signal: AbortSignal.timeout(6000)}));
      } else if (conflict?.code === "system_update_active_tasks" && activeCount) {
        if (window.confirm(label("confirm", {count: activeCount}))) accept(await send(true));
      } else {
        throw reason;
      }
    }
  } catch (reason) {
    error = errorMessage("applyFailed", reason);
  } finally {
    applying = false;
    render();
    schedulePoll();
  }
}

function schedulePoll(): void {
  if (polling || pollTimer !== undefined || !active()) return;
  pollTimer = window.setTimeout(() => {
    pollTimer = undefined;
    void poll();
  }, reconnecting || view?.status.state === "restarting" ? 2500 : 800);
}

async function poll(): Promise<void> {
  polling = true;
  try {
    if (reconnecting || view?.status.state === "restarting") {
      const health = await api.request<{service: string}>("/api/v1/health", {signal: AbortSignal.timeout(5000)});
      if (health.service !== "aha2") throw new Error("AHA2 unavailable");
    }
    accept(await api.request<UpdateView>(statusEndpoint, {signal: AbortSignal.timeout(5000)}));
  } catch {
    reconnecting = true;
    const started = Date.parse(view?.status.started_at || "");
    if (Number.isFinite(started) && Date.now() - started > maxReconnectMs) {
      error = label("reconnectFailed");
      render();
      return;
    }
    render();
  } finally {
    polling = false;
  }
  schedulePoll();
}

try { pendingTarget = sessionStorage.getItem(marker) || ""; } catch { /* Storage may be disabled. */ }

export function bindSystemUpdate(): void {
  const previous = container;
  container = document.getElementById("system-update");
  if (!container || container === previous) return;
  render();
  if (!previous && !polling && pollTimer === undefined) void check(false);
}
