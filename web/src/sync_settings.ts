import {formatDateTime} from "./date_time.js";
import {api} from "./api.js";
import {icon} from "./icons.js";
import {t} from "./i18n.js";
import type {SyncConflict, SyncPreview, SyncRunProgress, SyncSettings, SyncState} from "./types.js";

function escapeHTML(value: unknown): string {
  return String(value ?? "").replaceAll("&", "&amp;").replaceAll("<", "&lt;").replaceAll(">", "&gt;").replaceAll('"', "&quot;").replaceAll("'", "&#039;");
}

function time(value?: string): string {
  if (!value) return "尚未同步";
  return formatDateTime(value) || "尚未同步";
}

function elapsedText(startedAt?: string): string {
  if (!startedAt) return "";
  const started = new Date(startedAt).getTime();
  if (Number.isNaN(started)) return "";
  const seconds = Math.max(0, Math.round((Date.now() - started) / 1000));
  if (seconds < 60) return `${seconds} 秒`;
  return `${Math.floor(seconds / 60)} 分 ${seconds % 60} 秒`;
}

function latestTime(...values: Array<string | undefined>): string {
  return values.filter((value): value is string => Boolean(value)).sort().pop() || "";
}

function syncDomainForType(value: string): string {
  if (["project", "product_line", "workspace"].includes(value)) return "项目";
  if (["task", "task_agent", "round", "turn", "conversation", "task_memory", "attachment"].includes(value)) return "任务";
  if (["provider", "model", "env_group", "codex_account", "secret_bundle"].includes(value)) return "模型";
  if (["prompt_override", "agent_profile"].includes(value)) return "代理";
  return "其他";
}

const phaseLabels: Record<string, string> = {
  preview: "分析差异", recovering: "补查旧版账号", preparing: "分析差异", pulling: "拉取远端变化", replaying: "回放远端历史",
  pushing: "上传本机变化", finalizing: "确认最终状态", complete: "同步完成", failed: "同步失败",
};

// The progress bar is hidden once the run finishes. Keep any additional
// completion detail visible for scheduled runs as well as manual ones.
function syncCompletionDetail(run: SyncRunProgress): string {
  if (run.running || run.phase !== "complete" || run.detail === phaseLabels.complete) return "";
  if (run.detail === "本轮同步完成，下轮继续扫描本地变更") return t("settings.nextScan");
  return run.detail || "";
}

function syncStatusHeadline(settings: SyncSettings, state: SyncState, run: SyncRunProgress): {text: string; level: string} {
  if (run.running) return {text: t("settings.syncRunning"), level: "running"};
  if (!settings.endpoint) return {text: t("sync.notConfigured"), level: "off"};
  if (!registeredDevice(settings)) return {text: t("settings.notRegistered"), level: "off"};
  if (state.last_error || run.error) return {text: t("settings.syncFailed"), level: "error"};
  if (!state.last_push_at && !state.last_pull_at) return {text: t("sync.never"), level: "off"};
  return {text: t("settings.synced"), level: "ok"};
}

interface SyncPayloadSummary {
  title: string;
  lines: string[];
  empty: boolean;
}

function parseSyncPayload(raw: unknown): Record<string, unknown> | null {
  if (raw && typeof raw === "object") return raw as Record<string, unknown>;
  const text = String(raw ?? "").trim();
  if (!text || text === "null") return null;
  try {
    const value = JSON.parse(text) as unknown;
    return value && typeof value === "object" ? value as Record<string, unknown> : null;
  } catch {
    return null;
  }
}

function syncPayloadSummary(objectType: string, raw: unknown): SyncPayloadSummary {
  if (objectType === "secret_bundle" && raw) return {title: "加密凭据包", lines: [], empty: false};
  let data = parseSyncPayload(raw);
  if (!data) return {title: "无内容（可能已删除）", lines: [], empty: true};
  // Project/task graph objects carry the real value inside an envelope.
  if (data.value && typeof data.value === "object") {
    const context = data.project_id || data.task_id ? {project_id: data.project_id, task_id: data.task_id} : {};
    data = {...(data.value as Record<string, unknown>), ...context};
  }
  const title = String(data.title || data.display_name || data.name || data.id || "").trim();
  const labels: Record<string, string> = {
    backend: "Backend", wire_api: "协议", context_window: "上下文", max_output_tokens: "最大输出", auto_compact_window: "自动压缩",
    updated_at: "更新时间", scope: "范围", project_id: "项目", status: "状态", project_type: "类型",
  };
  const order = objectType === "model"
    ? ["backend", "wire_api", "context_window", "max_output_tokens", "auto_compact_window", "updated_at"]
    : objectType === "project"
      ? ["project_type", "updated_at"]
      : ["status", "updated_at"];
  const lines: string[] = [];
  for (const key of order) {
    const value = data[key];
    if (value === undefined || value === null || value === "") continue;
    lines.push(`${labels[key] || key}：${String(value)}`);
  }
  return {title: title || "（无标题）", lines, empty: false};
}

function syncPayloadBlock(summary: SyncPayloadSummary): string {
  if (summary.empty) return `<div class="sync-payload-empty">无内容</div>`;
  return `<div class="sync-payload-title">${escapeHTML(summary.title)}</div>${summary.lines.length ? `<ul>${summary.lines.map(line => `<li>${escapeHTML(line)}</li>`).join("")}</ul>` : ""}`;
}

function conflictDetailHTML(conflict: SyncConflict): string {
  const local = syncPayloadSummary(conflict.object_type, conflict.local_payload);
  const remote = syncPayloadSummary(conflict.object_type, conflict.remote_payload);
  return `<div class="sync-conflict-detail-head"><span class="sync-domain-badge">${syncDomainForType(conflict.object_type)}</span><strong>${escapeHTML(conflict.object_type)}</strong><small>${escapeHTML(conflict.object_id)}</small><small>${time(conflict.created_at)}</small></div><div class="sync-conflict-compare"><section><header>本机版本 ${escapeHTML(conflict.local_version || "—")}</header>${syncPayloadBlock(local)}</section><section><header>远端版本 ${escapeHTML(conflict.remote_version || "—")}</header>${syncPayloadBlock(remote)}</section></div><p class="field-help">保留本机会用本机内容强制覆盖远端；采用远端会把远端内容写入本机；忽略只停止跟踪这条冲突，不修改两端内容。</p>`;
}

function syncErrorHint(message: string): string {
  if (!message) return "";
  if (message.includes("deadline") || message.includes("timeout")) {
    return "正常同步超时。请稍后重试，已提交的页面会保留，未完成的页面会重新拉取。";
  }
  if (message.includes("429") || message.includes("503")) {
    return "中心暂时限流，请稍后重试。";
  }
  if (message.includes("token") || message.includes("401") || message.includes("403")) {
    return "设备凭据无效，请重新填写注册码完成设备注册。";
  }
  if (message.includes("dependency")) {
    return "有对象依赖缺失，部分内容暂时无法应用。";
  }
  return "同步未完成，请检查中心连接后重试。";
}

function syncProgressHTML(run: SyncRunProgress): string {
  const total = run.phase === "recovering" ? 0 : Math.max(0, Number(run.total || 0));
  const completed = run.phase === "recovering" ? 0 : Math.max(0, Number(run.completed || 0));
  const detail = run.detail || phaseLabels[run.phase] || "准备同步";
  const count = total > 0 ? `${Math.min(total, completed)} / ${total}` : completed > 0 ? `已处理 ${completed}` : "";
  return `<div id="sync-run-progress" class="sync-run-progress ${run.running ? "running" : ""}" ${run.running ? "" : "hidden"}><div class="sync-run-head"><strong data-sync-phase>${escapeHTML(phaseLabels[run.phase] || run.phase || "准备同步")}</strong><span data-sync-detail>${escapeHTML(detail)}</span><span data-sync-count>${escapeHTML(count)}</span><span data-sync-elapsed>${escapeHTML(elapsedText(run.started_at))}</span></div><progress data-sync-progress ${total > 0 ? `max="${total}" value="${Math.min(total, completed)}"` : ""}></progress></div>`;
}

function updateSyncProgress(run: SyncRunProgress): void {
  const root = document.querySelector<HTMLElement>("#sync-run-progress");
  if (!root) return;
  root.hidden = !run.running;
  root.classList.toggle("running", run.running);
  const total = run.phase === "recovering" ? 0 : Math.max(0, Number(run.total || 0));
  const completed = run.phase === "recovering" ? 0 : Math.max(0, Number(run.completed || 0));
  const phase = root.querySelector<HTMLElement>("[data-sync-phase]");
  const detail = root.querySelector<HTMLElement>("[data-sync-detail]");
  const count = root.querySelector<HTMLElement>("[data-sync-count]");
  const elapsed = root.querySelector<HTMLElement>("[data-sync-elapsed]");
  const progress = root.querySelector<HTMLProgressElement>("[data-sync-progress]");
  if (phase) phase.textContent = phaseLabels[run.phase] || run.phase || "准备同步";
  if (detail) detail.textContent = run.detail || phaseLabels[run.phase] || "准备同步";
  if (count) count.textContent = total > 0 ? `${Math.min(total, completed)} / ${total}` : completed > 0 ? `已处理 ${completed}` : "";
  if (elapsed) elapsed.textContent = elapsedText(run.started_at);
  if (progress) {
    if (total > 0) {
      progress.max = total;
      progress.value = Math.min(total, completed);
    } else {
      progress.removeAttribute("max");
      progress.removeAttribute("value");
    }
  }
  const runButton = document.querySelector<HTMLButtonElement>("#run-sync");
  if (runButton) {
    runButton.disabled = run.running;
    runButton.innerHTML = run.running ? `${icon("spinner", true)}同步中…` : `${icon("refresh")}立即同步`;
  }
}

// Keep the commands in sync with docs/sync-center.md. Copy the same text
// that is displayed so command placeholders are never interpreted as HTML.
const guideCommands = {
  deb: "sudo apt install ./aha2-sync_<version>_amd64.deb",
  rpm: "sudo dnf install ./aha2-sync-<version>-1.x86_64.rpm",
  register: [
    "sudo -u aha2-sync /usr/bin/aha-sync --db /var/lib/aha2-sync/sync.db --generate-registration-code /var/lib/aha2-sync/registration-code",
    "sudo cat /var/lib/aha2-sync/registration-code",
    "sudo rm /var/lib/aha2-sync/registration-code",
  ].join("\n"),
};

function commandBlock(label: string, command: string): string {
  return `<div class="sync-command">
    <div><strong>${label}</strong><button type="button" data-sync-copy aria-label="${t("sync.copy")} · ${label}">${icon("copy")}<span aria-live="polite">${t("sync.copy")}</span></button></div>
    <pre><code>${escapeHTML(command)}</code></pre>
  </div>`;
}

function syncGuide(registered: boolean): string {
  const releases = '<a href="https://github.com/ChinaKai/AHA2/releases" target="_blank" rel="noopener noreferrer">AHA2 GitHub Releases</a>';
  return `<details class="panel sync-guide" data-ui-key="sync-guide-${registered ? "registered" : "new"}"${registered ? "" : " open"}>
    <summary>${t("sync.guide")}</summary>
    <ol>
      <li><strong>${t("sync.install")}</strong>
        <p>${escapeHTML(t("sync.download")).replace("{releases}", releases)}</p>
        ${commandBlock("Debian / Ubuntu", guideCommands.deb)}
        ${commandBlock("Fedora / RHEL", guideCommands.rpm)}
        <p>${t("sync.service")}</p>
      </li>
      <li><strong>${t("sync.https")}</strong><p>${t("sync.proxy")}</p></li>
      <li><strong>${t("sync.register")}</strong>
        <p>${t("sync.generate")}</p>
        ${commandBlock(t("sync.commands"), guideCommands.register)}
        <p>${t("sync.connect")}</p>
      </li>
    </ol>
  </details>`;
}

function registeredDevice(settings: SyncSettings): boolean {
  return Boolean(settings.device_id?.trim() && settings.token_configured);
}

function canSchedule(settings: SyncSettings): boolean {
  return Boolean(settings.endpoint?.trim() && registeredDevice(settings));
}

function nextSyncTime(settings: SyncSettings, nextRunAt: string): string {
  return settings.enabled ? (nextRunAt ? time(nextRunAt) : t("settings.waitingSchedule")) : t("sync.off");
}

// The shell defers full renders while the connection form has a draft.
// Update the status controls without replacing unsaved password fields.
export function updateScheduleDisplay(settings: SyncSettings, state: SyncState, run: SyncRunProgress, nextRunAt: string): void {
  const toggle = document.querySelector<HTMLButtonElement>("#sync-schedule");
  if (!toggle) return;
  toggle.setAttribute("aria-checked", String(settings.enabled));
  toggle.disabled = savingSettings || !canSchedule(settings);
  const label = toggle.querySelector<HTMLElement>("[data-schedule-state]");
  if (label) label.textContent = t(settings.enabled ? "sync.on" : "sync.off");
  const next = document.querySelector<HTMLElement>("[data-sync-next]");
  if (next) next.textContent = nextSyncTime(settings, nextRunAt);
  const pill = document.querySelector<HTMLElement>(".sync-status-pill");
  if (pill) {
    const headline = syncStatusHeadline(settings, state, run);
    pill.className = `sync-status-pill ${headline.level}`;
    pill.textContent = headline.text;
  }
}

function registrationField(disabled = false): string {
  return `<label>${t("sync.registrationCode")}<input name="registration_code" type="password" autocomplete="one-time-code" placeholder="${t("sync.registrationHint")}" pattern=".*\\S.*" required${disabled ? " disabled" : ""}></label>`;
}

export function renderSyncSettings(settings: SyncSettings, state: SyncState, pending: number, conflicts: SyncConflict[], run: SyncRunProgress, settingsReady = true, nextRunAt = ""): string {
  const settingsDisabled = settingsReady ? "" : "disabled";
  const headline = syncStatusHeadline(settings, state, run);
  const lastSuccess = latestTime(state.last_push_at, state.last_pull_at);
  const errorHint = syncErrorHint(run.error || state.last_error || "");
  const completion = errorHint ? "" : syncCompletionDetail(run);
  const registered = registeredDevice(settings);
  const scheduleReady = settingsReady && canSchedule(settings);
  const statusPanel = `<section class="panel sync-status-panel">
      <div class="panel-head">
        <div class="sync-headline"><strong>同步状态</strong><span class="sync-status-pill ${headline.level}">${headline.text}</span></div>
        <button type="button" id="sync-schedule" role="switch" aria-label="${t("sync.schedule")}" aria-checked="${Boolean(settings.enabled)}"${scheduleReady && !savingSettings ? "" : " disabled"}${settingsReady && !scheduleReady ? ' aria-describedby="sync-schedule-help"' : ""}>
          <span class="sync-switch-track" aria-hidden="true"></span>${t("sync.schedule")}<span data-schedule-state>${t(settings.enabled ? "sync.on" : "sync.off")}</span>
        </button>
      </div>
      ${settingsReady && !scheduleReady ? `<p id="sync-schedule-help" class="field-help">${t("sync.needsSetup")}</p>` : ""}
      <div id="sync-schedule-feedback" role="status"></div>
      <div class="sync-summary-grid">
        <div><small>上次成功</small><strong>${time(lastSuccess)}</strong></div>
        <div><small>下次自动同步</small><strong data-sync-next>${nextSyncTime(settings, nextRunAt)}</strong></div>
        <div><small>待推送</small><strong>${pending}</strong></div>
        <div><small>待处理冲突</small><strong>${conflicts.length}</strong></div>
      </div>${syncProgressHTML(run)}${errorHint ? `<div class="sync-error-hint" role="alert"><strong>上次失败</strong><span>${escapeHTML(errorHint)}</span></div>` : ""}
      ${completion ? `<div class="sync-completion" role="status"><strong>${t("settings.lastSync")}</strong> <span>${escapeHTML(completion)}</span></div>` : ""}
    </section>`;
  return `<section class="page sync-page">
    <header class="page-head"><div><h1>同步</h1><p>本机与 AHA 中心的对象同步。认证口令只保存在本机 Secret Store。</p></div><div class="actions"><button id="preview-sync" ${run.running ? "disabled" : ""}>${icon("filter")}查看差异</button><button id="run-sync" class="primary" ${run.running ? "disabled" : ""}>${run.running ? `${icon("spinner", true)}同步中…` : `${icon("refresh")}立即同步`}</button></div></header>
    ${statusPanel}
    ${settingsReady ? syncGuide(registered) : ""}
      <form id="sync-settings-form" class="panel sync-settings-panel">
        <div class="panel-head"><strong>连接设置</strong>
          ${settingsReady && registered
            ? `<button type="button" id="sync-reregister" class="secondary" aria-expanded="false"${savingSettings ? " disabled" : ""}>${t("sync.reregister")}</button>`
            : `<span>${settingsReady ? t("settings.notRegistered") : "正在读取本地设置"}</span>`}
        </div>
        <div class="sync-settings-body">
          <div class="sync-connection-fields">
            <label>中心地址<input name="endpoint" type="url" value="${escapeHTML(settings.endpoint)}" placeholder="https://sync.example.com" required ${settingsDisabled}></label>
            <label>同步间隔（秒）<input name="interval_seconds" type="number" min="10" max="86400" value="${settings.interval_seconds || 300}" required ${settingsDisabled}></label>
            <label class="${registered ? "sync-device-wide" : ""}">设备名称<input name="device_name" value="${escapeHTML(settings.device_name || "")}" required ${settingsDisabled}></label>
            ${registered ? "" : registrationField(!settingsReady)}
          </div>
          <label>${t("sync.passphrase")}<input name="passphrase" type="password" minlength="12" autocomplete="new-password" aria-describedby="sync-passphrase-help" placeholder="${settings.passphrase_configured ? "留空以保留现有加密口令" : "至少 12 位，各设备必须一致"}" ${settingsDisabled}>
            <small class="field-help" id="sync-passphrase-help">${t("sync.passphraseHelp")} ${t(settings.passphrase_configured ? "sync.keep" : "sync.blank")}</small>
          </label>
          <div class="field-help">${t("sync.scope")}</div>
        </div>
        <div class="dialog-actions sync-actions">
          <span class="sync-registration-error" role="alert"></span>
          <button class="primary" type="submit" ${savingSettings ? "disabled" : settingsDisabled}>${icon("save")}<span data-sync-save-label>${t("sync.save")}</span></button>
        </div>
      </form>
    ${conflicts.length ? `<section class="panel sync-conflicts"><div class="panel-head"><strong>待处理冲突</strong><span>${conflicts.length} 项</span></div><div class="sync-conflict-list">${conflicts.map(item => {
      const remote = syncPayloadSummary(item.object_type, item.remote_payload);
      const local = syncPayloadSummary(item.object_type, item.local_payload);
      const title = !remote.empty ? remote.title : !local.empty ? local.title : item.object_id;
      return `<article class="sync-conflict-card"><header><span class="sync-domain-badge">${syncDomainForType(item.object_type)}</span><strong>${escapeHTML(item.object_type)}</strong><small>${time(item.created_at)}</small></header><div class="sync-conflict-title">${escapeHTML(title)}</div><div class="sync-conflict-meta"><span>本机 ${escapeHTML(item.local_version || "—")}</span><span>远端 ${escapeHTML(item.remote_version || "—")}</span><span class="sync-conflict-id">${escapeHTML(item.object_id)}</span></div><button type="button" data-sync-conflict="${escapeHTML(item.id)}">查看并处理</button></article>`;
    }).join("")}</div></section>` : ""}
    <dialog id="sync-conflict-dialog"><div class="dialog-head"><h2>处理同步冲突</h2><button type="button" data-close class="icon-button" aria-label="${t("common.closeDialog")}">${icon("close")}</button></div><div class="dialog-body"><div id="sync-conflict-detail"></div><div class="dialog-actions"><button type="button" data-sync-resolution="local">保留本机</button><button type="button" data-sync-resolution="remote">采用远端</button><button type="button" data-sync-resolution="ignore">忽略</button><button type="button" data-close>取消</button></div></div></dialog>
  </section>`;
}

export function syncSettingsPayload(settings: SyncSettings, form: Pick<FormData, "get" | "getAll">): Record<string, unknown> {
  const code = String(form.get("registration_code") || "").trim();
  return {
    enabled: settings.enabled,
    endpoint: String(form.get("endpoint") || ""),
    device_id: settings.device_id,
    device_name: String(form.get("device_name") || ""),
    interval_seconds: Number(form.get("interval_seconds") || 300),
    ...(code ? {registration_code: code} : {}),
    passphrase: String(form.get("passphrase") || ""),
  };
}

// Keep the live connection fields in place. A full render would discard
// unsaved password inputs, which the shell deliberately never snapshots.
function setReregisterMode(form: HTMLFormElement, button: HTMLButtonElement, active: boolean): void {
  const device = form.querySelector<HTMLInputElement>('[name="device_name"]')!.closest("label")!;
  device.classList.toggle("sync-device-wide", !active);
  button.setAttribute("aria-expanded", String(active));
  button.textContent = t(active ? "sync.cancelReregister" : "sync.reregister");
  form.querySelector<HTMLElement>("[data-sync-save-label]")!.textContent = t(active ? "sync.reregisterSave" : "sync.save");
  form.querySelector<HTMLElement>(".sync-registration-error")!.textContent = "";
  if (active) {
    form.dataset.syncDirty = "true";
    device.insertAdjacentHTML("afterend", registrationField());
    form.querySelector<HTMLInputElement>('[name="registration_code"]')!.focus();
  } else {
    const code = form.querySelector<HTMLInputElement>('[name="registration_code"]')!;
    code.value = "";
    code.closest("label")!.remove();
    form.dataset.syncDirty = String([...form.querySelectorAll("input")].some(input => input.value !== input.defaultValue));
  }
}

export function syncPreviewMessage(preview: SyncPreview, completed = false): string {
  if (completed) return `同步完成：上传 ${preview.upserts}，本机删除 ${preview.deletes}，拉取更新 ${preview.remote_upserts || 0}，远端删除 ${preview.remote_deletes || 0}，剩余 ${preview.pending}，冲突 ${preview.conflicts}`;
  return `本机将上传 ${preview.upserts} 项、删除 ${preview.deletes} 项；远端将更新本机 ${preview.remote_upserts || 0} 项、删除 ${preview.remote_deletes || 0} 项；当前队列 ${preview.pending} 项、冲突 ${preview.conflicts} 项。`;
}

function syncRunResultMessage(run: SyncRunProgress): string {
  if (run.error) return syncErrorHint(run.error);
  const detail = syncCompletionDetail(run);
  if (detail) return detail;
  const summary = run.summary;
  if (!summary) return "同步完成";
  return `同步完成：上传 ${summary.upserts}，本机删除 ${summary.deletes}，拉取更新 ${summary.remote_upserts || 0}，远端删除 ${summary.remote_deletes || 0}`;
}

interface SyncSettingsFormState {
  dataset?: {syncDirty?: string};
  contains?: (node: Node | null) => boolean;
}

export function isSyncSettingsFormEditing(form: SyncSettingsFormState | null, activeElement: Node | null): boolean {
  if (!form) return false;
  return form.dataset?.syncDirty === "true" || Boolean(activeElement && form.contains?.(activeElement));
}

let syncPollTimer = 0;
let syncConflictBusy = false;

let savingSettings = false;

interface SyncSettingsOptions {
  settings: SyncSettings;
  refresh: (saved?: SyncSettings) => Promise<void>;
  pollStatus?: () => Promise<SyncRunProgress>;
  setMessage: (kind: "error" | "notice", message: string) => void;
  updateSettings?: (payload: Record<string, unknown>) => Promise<{sync: SyncSettings}>;
  copyText: (text: string) => Promise<void>;
  render: () => void;
  flushDeferredRender?: () => void;
  initialRun?: SyncRunProgress;
  conflicts?: SyncConflict[];
}

// This is a full settings PUT. Send only the saved connection fields, never
// registration codes, secret-management flags or unsaved form values.
export function schedulePayload(settings: SyncSettings) {
  const {enabled, endpoint, device_id, device_name, interval_seconds} = settings;
  return {enabled: !enabled, endpoint, device_id, device_name, interval_seconds};
}

export function bindSyncSettings(options: SyncSettingsOptions): void {
  document.querySelectorAll<HTMLButtonElement>("[data-sync-copy]").forEach(button => {
    button.addEventListener("click", async () => {
      const code = button.closest(".sync-command")?.querySelector("code")?.textContent;
      const label = button.querySelector("span");
      if (!code || !label) return;
      try {
        await options.copyText(code);
        label.textContent = t("sync.copied");
      } catch {
        label.textContent = t("sync.copyFailed");
      }
      window.setTimeout(() => { label.textContent = t("sync.copy"); }, 3000);
    });
  });
  const stopPolling = () => {
    if (syncPollTimer) window.clearInterval(syncPollTimer);
    syncPollTimer = 0;
  };
  const poll = async () => {
    if (!document.querySelector("#sync-run-progress")) {
      stopPolling();
      return;
    }
    try {
      const run = await options.pollStatus?.();
      if (!run) return;
      updateSyncProgress(run);
      if (run.running) return;
      stopPolling();
      options.setMessage(run.error ? "error" : "notice", syncRunResultMessage(run));
      await options.refresh();
    } catch {
      stopPolling();
    }
  };
  const startPolling = () => {
    stopPolling();
    if (!options.pollStatus) return;
    syncPollTimer = window.setInterval(() => void poll(), 800);
    void poll();
  };
  if (options.initialRun?.running) startPolling();

  const settingsForm = document.querySelector<HTMLFormElement>("#sync-settings-form");
  settingsForm?.addEventListener("input", () => { settingsForm.dataset.syncDirty = "true"; });
  settingsForm?.addEventListener("change", () => { settingsForm.dataset.syncDirty = "true"; });
  settingsForm?.addEventListener("focusout", () => {
    window.setTimeout(() => {
      if (!isSyncSettingsFormEditing(settingsForm, document.activeElement)) options.flushDeferredRender?.();
    }, 0);
  });
  const toggle = document.querySelector<HTMLButtonElement>("#sync-schedule");
  const submit = settingsForm?.querySelector<HTMLButtonElement>('button[type="submit"]');
  const reregister = document.querySelector<HTMLButtonElement>("#sync-reregister");
  reregister?.addEventListener("click", () => {
    if (savingSettings || !settingsForm) return;
    setReregisterMode(settingsForm, reregister, reregister.getAttribute("aria-expanded") !== "true");
  });
  const save = async (connection?: FormData) => {
    if (savingSettings || !settingsForm) return;
    const settings = options.settings;
    if (!connection && (!canSchedule(settings) || toggle?.disabled)) return;
    if (connection && submit?.disabled) return;
    const renewing = Boolean(connection && reregister?.getAttribute("aria-expanded") === "true");
    const payload = connection ? syncSettingsPayload(settings, connection) : schedulePayload(settings);
    if (renewing && !("registration_code" in payload)) {
      settingsForm.querySelector<HTMLInputElement>('[name="registration_code"]')?.focus();
      return;
    }
    const update = options.updateSettings || (value => api.updateSyncSettings(value));
    savingSettings = true;
    if (submit) submit.disabled = true;
    if (reregister) reregister.disabled = true;
    if (toggle) toggle.disabled = true;
    const label = toggle?.querySelector<HTMLElement>("[data-schedule-state]");
    if (!connection && label) label.textContent = t("sync.saving");
    let saved: SyncSettings | undefined;
    let message: string;
    let failed = false;
    try {
      saved = (await update(payload)).sync;
      if (connection) {
        if (renewing && reregister) setReregisterMode(settingsForm, reregister, false);
        settingsForm.dataset.syncDirty = "false";
        const active = document.activeElement as HTMLElement | null;
        if (active && settingsForm.contains(active)) active.blur();
      }
      await options.refresh(saved);
      message = connection ? t(renewing ? "sync.reregisterDone" : "sync.saved") : t(saved.enabled ? "sync.enabled" : "sync.disabled");
    } catch (error) {
      failed = true;
      if (saved) {
        message = t("sync.refreshFailed");
      } else if (renewing) {
        message = t("sync.reregisterFailed");
        // A pending request can outlive its form. Only offer an inline retry
        // on the original page, otherwise let the shell report the failure.
        if (settingsForm.isConnected) {
          settingsForm.querySelector<HTMLElement>(".sync-registration-error")!.textContent = message;
          settingsForm.querySelector<HTMLInputElement>('[name="registration_code"]')?.focus();
          return;
        }
      } else {
        message = error instanceof Error ? error.message : t("sync.saveFailed");
      }
    } finally {
      savingSettings = false;
      if (submit) submit.disabled = false;
      if (reregister) reregister.disabled = false;
      if (toggle) toggle.disabled = !canSchedule(saved || settings);
    }
    // A dirty form defers the shell banner. Give immediate feedback locally
    // and leave the registration and passphrase inputs untouched.
    const feedback = document.querySelector<HTMLElement>("#sync-schedule-feedback");
    if (feedback && settingsForm.isConnected && isSyncSettingsFormEditing(settingsForm, document.activeElement)) {
      feedback.classList.toggle("error", failed);
      feedback.textContent = message;
      window.setTimeout(() => { if (feedback.textContent === message) feedback.textContent = ""; }, 4000);
      options.render();
    } else {
      options.setMessage(failed ? "error" : "notice", message);
    }
  };
  toggle?.addEventListener("click", () => { void save(); });
  settingsForm?.addEventListener("submit", event => {
    event.preventDefault();
    void save(new FormData(event.currentTarget));
  });
  document.querySelector<HTMLButtonElement>("#preview-sync")?.addEventListener("click", async event => {
    const button = event.currentTarget;
    const originalHTML = button.innerHTML;
    button.disabled = true;
    button.innerHTML = `${icon("spinner", true)}分析差异…`;
    try {
      const {preview} = await api.syncPreview();
      options.setMessage("notice", syncPreviewMessage(preview));
    } catch (error) {
      options.setMessage("error", error instanceof Error ? error.message : String(error));
    } finally {
      button.disabled = false;
      button.innerHTML = originalHTML;
    }
  });
  document.querySelector<HTMLButtonElement>("#run-sync")?.addEventListener("click", async event => {
    const button = event.currentTarget;
    button.disabled = true;
    button.innerHTML = `${icon("spinner", true)}同步中…`;
    updateSyncProgress({running: true, phase: "preparing", detail: "分析差异", completed: 0, total: 0});
    try {
      await api.runSync();
      options.setMessage("notice", "同步已在后台开始，可以离开此页面");
      startPolling();
    } catch (error) {
      const code = (error as {code?: string}).code || "";
      if (code === "sync_already_running") {
        options.setMessage("notice", "同步已在进行中");
        startPolling();
        return;
      }
      button.disabled = false;
      button.innerHTML = `${icon("refresh")}立即同步`;
      options.setMessage("error", error instanceof Error ? error.message : String(error));
    }
  });

  const conflictDialog = document.querySelector<HTMLDialogElement>("#sync-conflict-dialog");
  const conflictDetail = document.querySelector<HTMLElement>("#sync-conflict-detail");
  const resolutionButtons = [...document.querySelectorAll<HTMLButtonElement>("[data-sync-resolution]")];
  let activeConflict: SyncConflict | null = null;
  const applyResolutionState = (conflict: SyncConflict) => {
    const local = syncPayloadSummary(conflict.object_type, conflict.local_payload);
    const remote = syncPayloadSummary(conflict.object_type, conflict.remote_payload);
    for (const button of resolutionButtons) {
      const action = button.dataset.syncResolution;
      button.disabled = syncConflictBusy || (action === "local" && local.empty) || (action === "remote" && remote.empty);
    }
  };
  document.querySelectorAll<HTMLElement>("[data-sync-conflict]").forEach(button => button.addEventListener("click", () => {
    const conflict = (options.conflicts || []).find(item => item.id === button.dataset.syncConflict);
    if (!conflict || !conflictDialog || !conflictDetail) return;
    activeConflict = conflict;
    conflictDetail.innerHTML = conflictDetailHTML(conflict);
    applyResolutionState(conflict);
    if (!conflictDialog.open) conflictDialog.showModal();
  }));
  conflictDialog?.addEventListener("close", () => { activeConflict = null; });
  for (const button of resolutionButtons) {
    button.addEventListener("click", async () => {
      if (!activeConflict || syncConflictBusy) return;
      const action = button.dataset.syncResolution as "local" | "remote" | "ignore";
      syncConflictBusy = true;
      applyResolutionState(activeConflict);
      const original = button.textContent || "处理";
      button.textContent = "处理中…";
      try {
        await api.resolveSyncConflict(activeConflict.id, action);
        conflictDialog?.close();
        options.setMessage("notice", action === "local" ? "已保留本机并推送到中心" : action === "remote" ? "已采用远端内容" : "已忽略这条冲突");
        await options.refresh();
      } catch (error) {
        // Show the failure where the dialog used to be and refresh the card so
        // a rebased/updated conflict is visible instead of silently staying put.
        options.setMessage("error", error instanceof Error ? error.message : String(error));
        conflictDialog?.close();
        await options.refresh();
        document.querySelector(".banner")?.scrollIntoView({block: "start", behavior: "smooth"});
      } finally {
        syncConflictBusy = false;
        button.textContent = original;
        if (activeConflict) applyResolutionState(activeConflict);
      }
    });
  }
}
