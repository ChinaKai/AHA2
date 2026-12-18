import {formatDateTime} from "./date_time.js";
// Pet workbench page renderers that only the workbench needs: the overview
// (the desk and the pre-desk fallback), the "last 7 days" block and the
// records tab. They load as a route chunk when the workbench opens, so the
// first screen of every other page does not carry them. The loader, page
// keeper, tab mapping and approvals-tab helpers stay in pet_workbench.ts,
// which the shell needs before this chunk arrives.
import type {PetApproval, PetChannelHealth, PetCorrectionRecord, PetDesk, PetDeskCorrection, PetDeskLastReply, PetDeskLine, PetLedgerSource, PetWorkspaceDocument, PetDeskNeed, PetDeskProgress, PetDeskRecent, PetDeskRun, PetDeskStalled, PetDeskWait, PetInsights, PetInspection, PetLedgerCounts, PetTaskWatch, PetWatchState, PetWorkbench, TaskLifecycle} from "./types.js";
import {currentLocale} from "./i18n.js";
import {icon} from "./icons.js";
import {renderMarkdown, renderMarkdownInline} from "./markdown.js";
import {petApprovalMentionPreview, renderPetApprovalMentions, petApprovalActivityTime, petApprovalResolvedTime, petApprovalDurationText, petApprovalKindLabel, petApprovalRiskLabel, petApprovalStatusLabel, petApprovalWaitingMinutes, petApprovalWaitingText} from "./pet_approvals.js";
import type {PetRecordGroup} from "./pet_workbench.js";
import {petWatchActionKeys} from "./ui_helpers.js";

type Translate = (key: string, values?: Record<string, string | number>) => string;
type FormatTime = (value: string) => string;

function escapeHTML(value: unknown): string {
  return String(value ?? "")
    .replaceAll("&", "&amp;")
    .replaceAll("<", "&lt;")
    .replaceAll(">", "&gt;")
    .replaceAll('"', "&quot;")
    .replaceAll("'", "&#039;");
}

function textValue(value: unknown): string {
  return typeof value === "string" ? value.trim() : "";
}

// Counts come from JSON as numbers. Reject strings, null and NaN instead of
// coercing them to 0, which would render dirty values as a fake healthy zero.
function countValue(value: unknown): number | null {
  if (typeof value !== "number" || !Number.isFinite(value) || value < 0) return null;
  return Math.trunc(value);
}

function uptimeText(minutes: number, translate: Translate): string {
  if (minutes < 60) return translate("petWorkbench.uptimeMinutes", {minutes});
  const hours = Math.floor(minutes / 60);
  if (hours < 24) return translate("petWorkbench.uptimeHours", {hours, minutes: minutes % 60});
  return translate("petWorkbench.uptimeDays", {days: Math.floor(hours / 24), hours: hours % 24});
}

export interface PetDocEditorBinding {
  /** Fallback section for entries without their own data attribute. */
  section?: string;
  translate: Translate;
  save: (section: string, name: string, content: string) => Promise<void>;
  reload: () => Promise<void>;
  /** Restore the read-only view, normally by re-selecting the section tab. */
  cancel: () => void;
}

// bindPetDocEditorButtons wires every rendered `.pet-doc-entry` edit button.
// The button is identified by `data-pet-doc-edit` (the reader and writer must
// agree on that attribute), and the enclosing details is opened first: core
// documents now start collapsed, so an editor inserted into a closed details
// would be invisible and focus would land off screen.
export function bindPetDocEditorButtons(root: ParentNode, binding: PetDocEditorBinding): void {
  root.querySelectorAll<HTMLButtonElement>("[data-pet-doc-edit]").forEach(button => {
    button.addEventListener("click", event => {
      event.preventDefault();
      event.stopPropagation();
      const details = button.closest("details");
      const entry = details ?? button.closest(".pet-doc-entry");
      const content = entry?.querySelector<HTMLElement>("[data-pet-doc-source]") ?? entry?.querySelector<HTMLElement>("pre");
      if (!content) return;
      if (details) details.open = true;
      const name = button.dataset.petDocName || "";
      // The merged records tab renders core and worklog entries in one body,
      // so each button carries its own section instead of relying on one
      // section per binding.
      const section = button.dataset.petDocSection || binding.section || "";
      const editor = document.createElement("div");
      editor.className = "pet-doc-editor";
      const textarea = document.createElement("textarea");
      const raw = content.dataset.petDocSource;
      textarea.value = raw === undefined ? content.textContent || "" : JSON.parse(raw);
      textarea.ariaLabel = name;
      textarea.rows = Math.max(8, Math.min(24, textarea.value.split("\n").length + 2));
      const actions = document.createElement("div");
      actions.className = "pet-doc-editor-actions";
      const save = document.createElement("button");
      save.type = "button";
      save.className = "primary";
      save.textContent = binding.translate("common.save");
      const cancel = document.createElement("button");
      cancel.type = "button";
      cancel.textContent = binding.translate("common.cancel");
      actions.append(save, cancel);
      editor.append(textarea, actions);
      content.replaceWith(editor);
      button.remove();
      textarea.focus();
      cancel.addEventListener("click", binding.cancel);
      save.addEventListener("click", async () => {
        save.disabled = true;
        try {
          await binding.save(section, name, textarea.value);
          await binding.reload();
        } catch (error) {
          save.disabled = false;
          editor.insertAdjacentHTML("beforeend", `<div class="field-help" role="alert" data-i18n-ignore>${escapeHTML(error instanceof Error ? error.message : String(error))}</div>`);
        }
      });
    });
  });
}


// Task states that mean the pet's watched work needs the owner. "waiting_user"
// is not an anomaly: it is normally the approval itself.
export const PET_WATCH_ANOMALY_STATUSES = ["failed", "blocked", "interrupted", "error"] as const;

export function petWatchAnomaly(item: {status?: string}): boolean {
  const status = String(item.status ?? "").trim().toLowerCase();
  return (PET_WATCH_ANOMALY_STATUSES as readonly string[]).includes(status);
}

export function countPetWatchAnomalies(items: Array<{status?: string; state?: PetWatchState; watched?: boolean; ignored?: boolean}>): number {
  return items.filter(item => petWatchState(item) === "followed" && petWatchAnomaly(item)).length;
}

export interface PetOverviewOptions {
  inspection?: PetInspection | null;
  approvals?: PetApproval[];
  watches?: PetTaskWatch[];
  channels?: PetChannelHealth[];
  channelTotal?: number;
  pendingApprovals?: number;
  translate: Translate;
  formatTime: FormatTime;
  statusLabel?: (status: string) => string;
  now?: number;
  insights?: PetInsights | null;
  /** The desk view; absent means an older server or a failed desk read. */
  desk?: PetDesk | null;
  /** True for an approval that needs a choice in the detail dialog first. */
  approvalNeedsChoice?: (approvalID: string) => boolean;
  approvalRecommendation?: (approvalID: string) => string;
}

function overviewStatusLabel(status: string, options: PetOverviewOptions): string {
  if (options.statusLabel) return options.statusLabel(status);
  const key = `petWorkbench.status.${status}`;
  const label = options.translate(key);
  return label === key ? status : label;
}

function watchReasonLabel(reason: string, translate: Translate): string {
  const key = `petWorkbench.reason.${reason}`;
  const label = translate(key);
  return label === key ? reason : label;
}

const PET_WATCH_COPY = {
  "zh-CN": {followed: "宠物跟进", unfollowed: "仅展示", ignored: "已忽略", all: "全部", cancelIgnore: "取消忽略", ignoredAt: "忽略于 {time}", count: "{state}（{count}）", handedBack: "已交还，宠物不催办", handedBackTag: "已交还", filters: "筛选"},
  "en-US": {followed: "Pet follows", unfollowed: "Display only", ignored: "Ignored", all: "All", cancelIgnore: "Stop ignoring", ignoredAt: "Ignored at {time}", count: "{state} ({count})", handedBack: "Handed back; the pet does not nudge it", handedBackTag: "Handed back", filters: "Filter"},
};

function watchCopy(key: keyof typeof PET_WATCH_COPY["en-US"], values: Record<string, string> = {}): string {
  return PET_WATCH_COPY[currentLocale() === "en-US" ? "en-US" : "zh-CN"][key].replace(/\{(\w+)\}/g, (_, key) => values[key] ?? "");
}

// Older servers can still supply both booleans on an ignored row.
function petWatchState(item: {state?: PetWatchState; watched?: boolean; ignored?: boolean}): PetWatchState {
  return item.state ?? (item.ignored ? "ignored" : item.watched ? "followed" : "unfollowed");
}

function petWatchTerminal(status: string): boolean {
  return status === "completed" || status === "failed" || status === "cancelled";
}

function watchActionButtons(taskID: string, state: PetWatchState, translate: Translate, terminal = false): string {
  const target = `data-pet-watch-task="${escapeHTML(taskID)}"`;
  return petWatchActionKeys(state).map(action => {
    // The server only refuses a finished Task that has no choice yet. A
    // followed or ignored one can still move between the three states.
    const disabled = terminal && state === "unfollowed" ? " disabled" : "";
    switch (action) {
      case "follow": return `<button type="button" data-pet-watch-follow ${target}${disabled}>${escapeHTML(translate("petWorkbench.followTask"))}</button>`;
      case "unfollow": return `<button type="button" data-pet-watch-unfollow ${target}>${escapeHTML(translate("petWorkbench.unfollowTask"))}</button>`;
      case "ignore": return `<button type="button" data-pet-watch-ignore="true" ${target}${disabled}>${escapeHTML(translate("petWorkbench.ignoreTask"))}</button>`;
      case "cancelIgnore": return `<button type="button" data-pet-watch-ignore="false" ${target}>${escapeHTML(watchCopy("cancelIgnore"))}</button>`;
    }
  }).join("");
}

function renderWatchRow(item: PetTaskWatch, options: PetOverviewOptions): string {
  const title = `${item.code || item.task_id} · ${item.title || item.task_id}`;
  const state = petWatchState(item);
  const terminal = petWatchTerminal(item.status);
  const time = petDeskElapsedMinutes(item.updated_at, Date.now()) === null ? "" : options.formatTime(item.updated_at);
  const metadata = [overviewStatusLabel(item.status, options)];
  if (state === "ignored" && item.ignored_at && petDeskElapsedMinutes(item.ignored_at, Date.now()) !== null) {
    metadata.push(watchCopy("ignoredAt", {time: options.formatTime(item.ignored_at)}));
    if (item.updated_at !== item.ignored_at) metadata.push(time);
  } else {
    metadata.push(time);
    if (state === "followed" && item.reason) metadata.push(watchReasonLabel(item.reason, options.translate));
  }
  if (item.handed_back === true) metadata.push(watchCopy("handedBack"));
  const details = escapeHTML(metadata.filter(Boolean).join(" · "));
  return `<article class="pet-watch-row${petWatchAnomaly(item) ? " anomaly" : ""}">
    <button type="button" class="pet-watch-row-main" data-pet-task-lifecycle="${escapeHTML(item.task_id)}">
      <strong data-i18n-ignore title="${escapeHTML(title)}">${escapeHTML(title)}</strong>
      <small data-i18n-ignore title="${details}">${details}</small>
    </button>
    <div class="pet-watch-row-actions">
      <button type="button" data-pet-overview-task="${escapeHTML(item.task_id)}">${escapeHTML(options.translate("petWorkbench.openTask"))}</button>
      ${watchActionButtons(item.task_id, state, options.translate, terminal)}
    </div>
  </article>`;
}

function overviewCard(jump: string, count: number, label: string, hint: string, extraClass = ""): string {
  return `<button type="button" class="pet-overview-card ${extraClass}" data-pet-overview-jump="${jump}">
    <strong>${count}</strong>
    <span class="pet-overview-card-label">${escapeHTML(label)}</span>
    <small>${escapeHTML(hint)}</small>
  </button>`;
}

function renderOverviewWatchLists(watches: PetTaskWatch[], options: PetOverviewOptions): string {
  const groups = [
    {state: "followed", id: "follows", className: "pet-overview-follows", empty: options.translate("petWorkbench.emptyFollows")},
    {state: "unfollowed", id: "unfollowed", className: "pet-overview-other", empty: deskCopy("emptyUnfollowed")},
    {state: "ignored", id: "ignored", className: "pet-overview-other", empty: options.translate("petWorkbench.emptyIgnored")},
  ] as const;
  const lists = groups.map(({state, id: key, className, empty}) => {
    const items = watches.filter(item => petWatchState(item) === state);
    const id = "pet-overview-" + key;
    const title = watchCopy("count", {state: watchCopy(state), count: String(items.length)});
    const focus = items.length ? ` tabindex="0" aria-labelledby="${id}-title"` : "";
    const content = items.length ? items.map(item => renderWatchRow(item, options)).join("") : `<div class="field-help pet-follow-empty">${escapeHTML(empty)}</div>`;
    return `<section class="${className} pet-follow-list" id="${id}" aria-labelledby="${id}-title"><h3 class="pet-follow-title" id="${id}-title">${escapeHTML(title)}</h3><div class="${className}-body pet-follow-body"${focus}>${content}</div></section>`;
  });
  return `<div class="pet-desk-follows">${lists.join("")}</div>`;
}

// Reflect a successful mutation immediately, even if the workbench GET is
// still in flight. That read supplies server order, timestamps and backfill.
export function applyPetWatchState(view: PetWorkbench, taskID: string, state: PetWatchState): void {
  const desk = view.desk;
  const recent = desk?.recent?.find(row => row.task_id === taskID);
  const progress = desk?.progress?.find(row => row.task_id === taskID);
  const watched = state === "followed";
  const ignored = state === "ignored";
  const previous = view.watches.find(row => row.task_id === taskID);
  if (previous || (state !== "unfollowed" && (recent || progress))) {
    const now = new Date().toISOString();
    const row = {
      task_id: taskID, code: recent?.task_code ?? progress?.task_code ?? "", title: recent?.title ?? progress?.title ?? "",
      status: recent?.status ?? "", created_at: now, ...previous,
      state, watched, ignored, updated_at: now, ignored_at: ignored ? now : undefined,
      reason: ignored ? "ignored" : watched ? "manual" : "",
    };
    view.watches = [row, ...view.watches.filter(item => item.task_id !== taskID)];
  }
  if (recent) Object.assign(recent, {state, watched, ignored});
  if (progress && desk) {
    progress.watched = watched;
    if (ignored) {
      desk.progress = desk.progress?.filter(row => row !== progress);
      if (typeof desk.progress_total === "number") desk.progress_total--;
      if (desk.progress_counts) {
        const count = progress.state === "blocked" || progress.state === "failed" || progress.state === "stopped" ? "trouble" : progress.state;
        desk.progress_counts[count] = Math.max(0, (desk.progress_counts[count] ?? 0) - 1);
      }
    }
  }
}

// renderPetOverview is the landing tab. With a desk (task-813) it is the pet's
// desk: what waits on the Owner, what moves without them, what runs, and the
// pet's own side. Without one it is the pre-desk overview: three numerals that
// jump to their page, the compact follow list and the last few changes.
export function renderPetOverview(options: PetOverviewOptions): string {
  if (petDeskPresent(options.desk)) return Array.isArray(options.desk.progress) ? renderPetProgress(options.desk, options) : renderPetDesk(options.desk, options);
  return renderLegacyPetOverview(options);
}

// A desk is a JSON object. An array (or anything else) from a broken server is
// treated like a missing desk, so the pre-desk overview renders instead of an
// empty desk built from an array's missing fields.
export function petDeskPresent(desk: unknown): desk is PetDesk {
  return Boolean(desk) && typeof desk === "object" && !Array.isArray(desk);
}

// renderLegacyPetOverview is the pre-desk overview, kept for servers that do
// not return `desk` and for a desk read that failed on the server.
function renderLegacyPetOverview(options: PetOverviewOptions): string {
  const translate = options.translate;
  const inspection = options.inspection;
  const approvals = options.approvals || [];
  const watches = options.watches || [];
  const channels = options.channels || [];
  const pending = typeof options.pendingApprovals === "number" && Number.isFinite(options.pendingApprovals)
    ? Math.max(0, Math.trunc(options.pendingApprovals))
    : approvals.filter(item => item.status === "pending").length;
  const anomalies = countPetWatchAnomalies(watches);
  const degraded = channels.filter(item => item.degraded).length;
  const channelTotal = typeof options.channelTotal === "number" && options.channelTotal >= 0 ? options.channelTotal : channels.length;
  const health = textValue(inspection?.health);
  const healthLabel = health === "ok"
    ? translate("petWorkbench.inspectionHealthy")
    : health === "degraded"
      ? translate("petWorkbench.inspectionDegraded")
      : translate("petWorkbench.inspectionUnknown");
  const healthClass = health === "ok" ? "ok" : health === "degraded" ? "degraded" : "unknown";

  const meta: string[] = [];
  const version = textValue(inspection?.version);
  const webVersion = textValue(inspection?.web_version);
  if (version) meta.push(`${translate("petWorkbench.inspectionVersion")}: ${escapeHTML(version)}`);
  if (webVersion) meta.push(`${translate("petWorkbench.inspectionWebVersion")}: ${escapeHTML(webVersion)}`);
  const uptime = countValue(inspection?.uptime_minutes);
  if (uptime !== null) meta.push(`${translate("petWorkbench.inspectionUptime")}: ${escapeHTML(uptimeText(uptime, translate))}`);
  const checkedAt = textValue(inspection?.checked_at);
  if (checkedAt) meta.push(`${translate("petWorkbench.inspectionCheckedAt")}: ${escapeHTML(options.formatTime(checkedAt))}`);

  const watched = watches.filter(item => petWatchState(item) === "followed");

  const activities: Array<{time: number; html: string}> = [];
  for (const item of approvals) {
    activities.push({
      time: petApprovalActivityTime(item),
      html: `<button type="button" class="pet-overview-activity" data-pet-approval-open="${escapeHTML(item.id)}"><span class="pet-overview-activity-kind">${escapeHTML(translate("petWorkbench.overviewApprovalKind"))}</span><strong>${escapeHTML(item.title || "")}</strong><small>${escapeHTML(options.formatTime(item.created_at || ""))}</small></button>`,
    });
  }
  for (const item of watched) {
    activities.push({
      time: Date.parse(item.updated_at || "") || 0,
      html: `<button type="button" class="pet-overview-activity" data-pet-task-lifecycle="${escapeHTML(item.task_id)}"><span class="pet-overview-activity-kind">${escapeHTML(translate("petWorkbench.overviewTaskKind"))}</span><strong data-i18n-ignore>${escapeHTML(item.title || item.task_id)}</strong><small>${escapeHTML(options.formatTime(item.updated_at || ""))}</small></button>`,
    });
  }
  activities.sort((left, right) => right.time - left.time);
  const recent = activities.length
    ? activities.slice(0, 5).map(item => item.html).join("")
    : `<div class="field-help">${escapeHTML(translate("petWorkbench.overviewEmptyActivity"))}</div>`;

  return `<div class="pet-overview pet-overview-legacy">
    <section class="pet-overview-status">
      <header><strong>${escapeHTML(translate("petWorkbench.overviewStatusTitle"))}</strong><span class="pet-inspection-health ${healthClass}">${escapeHTML(healthLabel)}</span></header>
      ${meta.length ? `<div class="pet-inspection-meta">${meta.map(item => `<span>${item}</span>`).join("")}</div>` : ""}
    </section>
    <div class="pet-overview-cards">
      ${overviewCard("approvals", pending, translate("petWorkbench.overviewPending"), translate("petWorkbench.overviewPendingHint"))}
      ${overviewCard("follows", anomalies, translate("petWorkbench.overviewAnomalies"), translate("petWorkbench.overviewAnomaliesHint"), anomalies ? "attention" : "")}
      ${overviewCard("channels", degraded, translate("petWorkbench.overviewChannels"), translate("petWorkbench.overviewChannelsHint", {total: String(channelTotal)}), degraded ? "attention" : "")}
    </div>
    ${renderOverviewWatchLists(watches, options)}
    <section class="pet-overview-recent" id="pet-overview-legacy-recent">
      <h3>${escapeHTML(translate("petWorkbench.overviewRecent"))}</h3>
      <div class="pet-overview-activity-list">${recent}</div>
    </section>
  </div>`;
}

/* Pet desk (task-813): the overview grouped by who has to move ------------- */

// Circled numerals cover the 50-row needs_owner bound: ①–⑳ U+2460, ㉑–㉟
// U+3251, ㊱–㊿ U+32B1. Anything past that (a future bigger bound) falls back
// to a plain number instead of an unrelated glyph.
export function petDeskIndexLabel(position: number): string {
  const value = Math.trunc(position);
  if (value >= 1 && value <= 20) return String.fromCodePoint(0x2460 + value - 1);
  if (value >= 21 && value <= 35) return String.fromCodePoint(0x3251 + value - 21);
  if (value >= 36 && value <= 50) return String.fromCodePoint(0x32b1 + value - 36);
  return `(${value})`;
}

// petDeskElapsedMinutes is how long an item has waited or run. The server
// sends Go's zero time ("0001-01-01T00:00:00Z") when it has no timestamp, so
// anything at or before the Unix epoch is unknown rather than "2000 years". A
// timestamp slightly ahead of the browser clock counts as zero.
export function petDeskElapsedMinutes(since: unknown, now: number): number | null {
  if (typeof since !== "string" || !since.trim()) return null;
  const start = Date.parse(since);
  if (!Number.isFinite(start) || start <= 0 || !Number.isFinite(now)) return null;
  return Math.max(0, Math.floor((now - start) / 60_000));
}

// petDeskElapsedText renders the elapsed time with `key` ("waited" or "ran"),
// or "" when the timestamp is unknown so the row shows no duration at all.
export function petDeskElapsedText(since: unknown, now: number, key: string, translate: Translate): string {
  const minutes = petDeskElapsedMinutes(since, now);
  if (minutes === null) return "";
  const duration = petApprovalDurationText(minutes, translate);
  return key ? translate(key, {duration}) : duration;
}

// deskElapsed is an elapsed-time label that can be recomputed in place: the
// span keeps its start time and catalog key, so tickPetDeskElapsed rewrites
// the text every half minute without a new read. "" when the time is unknown.
function deskElapsed(since: unknown, now: number, key: string, translate: Translate): string {
  const text = petDeskElapsedText(since, now, key, translate);
  if (!text) return "";
  return `<span class="pet-desk-elapsed" data-pet-desk-since="${escapeHTML(String(since))}" data-pet-desk-elapsed-key="${escapeHTML(key)}">${escapeHTML(text)}</span>`;
}

// tickPetDeskElapsed recomputes every elapsed-time label under root and
// returns how many it updated.
export function tickPetDeskElapsed(root: ParentNode, now: number, translate: Translate): number {
  let updated = 0;
  root.querySelectorAll<HTMLElement>("[data-pet-desk-since]").forEach(node => {
    const text = petDeskElapsedText(node.dataset.petDeskSince, now, node.dataset.petDeskElapsedKey || "", translate);
    if (text && node.textContent !== text) {
      node.textContent = text;
      updated++;
    }
  });
  return updated;
}

function deskTotal(total: unknown, shown: number): number {
  const value = countValue(total);
  return value === null ? shown : Math.max(value, shown);
}

// List rows are objects; a nested array or a scalar is not a row.
function deskList<T>(value: unknown): T[] {
  return Array.isArray(value) ? value.filter(item => item && typeof item === "object" && !Array.isArray(item)) as T[] : [];
}

function deskStrings(value: unknown): string[] {
  return Array.isArray(value) ? value.map(textValue).filter(Boolean) : [];
}

// Server text is user content (titles, questions, notes). It is escaped and
// marked data-i18n-ignore so the English UI pass never rewrites it.
function deskText(value: string, tag = "span", className = ""): string {
  return `<${tag}${className ? ` class="${className}"` : ""} data-i18n-ignore>${escapeHTML(value)}</${tag}>`;
}

function deskTruncated(total: number, shown: number, translate: Translate): string {
  if (total <= shown) return "";
  return `<div class="field-help pet-desk-more">${escapeHTML(translate("petWorkbench.desk.notShown", {count: String(total - shown)}))}</div>`;
}

// deskScroll wraps a block's rows. On a wide screen the desk fits the
// viewport and each block scrolls inside this wrapper under its fixed header;
// tabindex lets the keyboard reach a wrapper whose rows have no buttons.
function deskScroll(inner: string, labelID?: string): string {
  const label = labelID ? ` role="region" aria-labelledby="${labelID}"` : "";
  return `<div class="pet-desk-scroll" tabindex="0"${label}>${inner}</div>`;
}

// deskDetail is a row's explanatory line. CSS clamps it to two lines; the
// full text stays in the hover hint, and focusing the line (click or Tab)
// lifts the clamp so keyboard and touch users can read all of it.
function deskDetail(text: string, label = ""): string {
  // The hint sits on the ignored span: it is server text, not UI copy.
  return `<p class="pet-desk-detail" tabindex="0">${label}<span data-i18n-ignore title="${escapeHTML(text)}">${escapeHTML(text)}</span></p>`;
}

// The kinds below are the desk API contract (internal/app/pet_desk.go). A kind
// this page does not know yet gets the generic label of its list instead of an
// empty cell or a raw catalog key.
const PET_DESK_KINDS: Record<string, readonly string[]> = {
  need: ["approval", "question", "blocked", "failed", "stopped"],
  later: ["idea", "next_step"],
  wait: ["review", "executing", "channel", "loop", "line"],
};

export function petDeskKnownKind(list: "need" | "later" | "wait", kind: unknown): boolean {
  return typeof kind === "string" && PET_DESK_KINDS[list].includes(kind);
}

function deskKindLabel(list: "need" | "later", kind: string, translate: Translate, values: Record<string, string> = {}): string {
  const key = petDeskKnownKind(list, kind) ? kind : "other";
  return translate(`petWorkbench.desk.${list}.${key}`, values);
}

// Kinds become a class name; anything outside the contract's alphabet is
// "other" so a server value can never add arbitrary classes.
function deskKindClass(kind: string): string {
  return /^[a-z_]+$/.test(kind) ? kind : "other";
}

function deskTaskLabel(item: {task_code?: string; task_id?: string}): string {
  return textValue(item.task_code) || textValue(item.task_id);
}

// deskTitleHTML is the row title: the server title, else the task code, else
// a translated placeholder (UI text, so it is not marked data-i18n-ignore).
function deskTitleHTML(item: {title?: string; task_code?: string; task_id?: string}, translate: Translate): string {
  const title = textValue(item.title) || deskTaskLabel(item);
  return title ? deskText(title) : escapeHTML(translate("petWorkbench.desk.untitled"));
}

// deskHeadlineHTML leads with the task code when it adds something, so a
// review or running row reads "task-805 · title".
function deskHeadlineHTML(item: {title?: string; task_code?: string; task_id?: string}, translate: Translate): string {
  const code = deskTaskLabel(item);
  const title = textValue(item.title);
  if (code && title && code !== title) return `${deskText(code)} · ${deskText(title)}`;
  return deskTitleHTML(item, translate);
}

function deskOpenTaskButton(taskID: string, translate: Translate, compact = false): string {
  const label = escapeHTML(translate("petWorkbench.desk.openTask"));
  const target = `data-pet-overview-task="${escapeHTML(taskID)}"`;
  if (!compact) return `<button type="button" ${target}>${label}</button>`;
  return `<button type="button" class="pet-desk-open-task" ${target} title="${label}" aria-label="${label}"><span class="pet-desk-open-label">${label}</span><span class="pet-desk-open-mark" aria-hidden="true">↗</span></button>`;
}

function deskLifecycleTarget(taskID: string): string {
  return taskID ? `data-pet-task-lifecycle="${escapeHTML(taskID)}"` : "";
}

function deskWorkflowLines(lines: PetDeskLine[]): string {
  return `<ul class="pet-desk-questions">${lines.map(line => `<li>
    ${deskText(line.title, "strong")}
    ${line.step ? deskText(line.step, "div") : ""}
    ${line.blocker ? `<div>${escapeHTML(deskCopy("blocker"))} ${deskText(line.blocker)}</div>` : ""}
  </li>`).join("")}</ul>`;
}

function deskContinueForm(taskID: string): string {
  return `  <div class="pet-desk-continue-form" data-pet-desk-continue-form hidden>
        <p data-pet-desk-continue-message></p>
        <div class="pet-desk-item-actions">
          <button type="button" class="primary" data-pet-desk-send="${escapeHTML(taskID)}">${escapeHTML(deskCopy("send"))}</button>
          <button type="button" data-pet-desk-cancel-continue="${escapeHTML(taskID)}">${escapeHTML(deskCopy("cancel"))}</button>
        </div>
      </div>
      <p class="pet-desk-decision-status" data-pet-desk-continue-status role="status" data-i18n-ignore></p>`;
}

function renderDeskStalled(item: PetDeskStalled, options: PetOverviewOptions, now: number): string {
  const id = escapeHTML(item.task_id);
  const elapsed = deskElapsed(item.since, now, "petWorkbench.desk.waited", options.translate);
  const meta = [item.line_title ? deskText(item.line_title) : "", elapsed].filter(Boolean).join(" · ");
  return `<li class="pet-desk-item pet-desk-stalled-item" data-pet-desk-stalled="${id}">
    <div class="pet-desk-item-body">
      <button type="button" class="pet-desk-item-main" ${deskLifecycleTarget(item.task_id)}>
        <strong>${deskHeadlineHTML(item, options.translate)}</strong>${meta ? `<small>${meta}</small>` : ""}
      </button>
      ${item.detail ? deskDetail(item.detail) : ""}
      ${deskContinueForm(item.task_id)}
    </div>
    <div class="pet-desk-item-actions">
      <button type="button" data-pet-desk-continue="${id}" aria-expanded="false">${escapeHTML(deskCopy("continueTask"))}</button>
      ${deskOpenTaskButton(item.task_id, options.translate)}
    </div>
  </li>`;
}

/* Inline approve / reject (task-813 round 4) ------------------------------ */

// Approval kinds the server runs as a background delete
// (petApprovalRunsInBackground in internal/app/pet_delegate.go).
const PET_DESK_HEAVY_DELETES = ["delete_task", "delete_project", "delete_workspace"];

// petDeskApprovalNeedsConfirm decides which approvals need a second click on
// the desk: a high-risk approval, or one that deletes something directly
// (the server's background deletes and any other delete_* kind). Everything
// else is approved with one click.
export function petDeskApprovalNeedsConfirm(item: {approval_kind?: unknown; risk?: unknown}): boolean {
  const kind = textValue(item.approval_kind);
  const risk = textValue(item.risk).toLowerCase();
  return risk === "high" || PET_DESK_HEAVY_DELETES.includes(kind) || kind.startsWith("delete_");
}

// How long the "Approve?" confirmation waits before it folds back.
export const PET_DESK_CONFIRM_MS = 5000;

export interface PetDeskApprovalChoice {
  /** The approval needs a choice in the detail dialog before it can be approved. */
  needsChoice: boolean;
}

// The inline controls for one approval or idea row. An approval that asks for
// a choice gets only "Review" (the choice is made in the detail dialog). The
// buttons' names include the approval title (server text), so they carry
// data-i18n-ignore like other desk text; their own words are already in the
// page's language.
export function petDeskRecommendationLabel(): string {
  return deskCopy("recommendation");
}

function deskRecommendedApproval(id: string, recommendation: string, confirm: boolean): string {
  const label = deskCopy("approveRecommended", {option: recommendation});
  return `<button type="button" class="pet-desk-approve" data-pet-desk-approve="${id}" data-pet-desk-approve-option="${escapeHTML(recommendation)}" title="${escapeHTML(label)}"${confirm ? " data-pet-desk-confirm" : ""} data-i18n-ignore>${escapeHTML(label)}</button>`;
}

function deskDecisionControls(approvalID: string, title: string, needsChoice: boolean, confirm: boolean, translate: Translate, recommendation = ""): string {
  const id = escapeHTML(approvalID);
  const name = escapeHTML(title);
  if (needsChoice) {
    return (recommendation ? deskRecommendedApproval(id, recommendation, confirm) : "") + `<button type="button" data-pet-approval-open="${id}" data-i18n-ignore aria-label="${escapeHTML(deskCopy("reviewNamed", {title}))}">${escapeHTML(translate("petWorkbench.desk.review"))}</button>`;
  }
  return `<button type="button" class="pet-desk-approve" data-pet-desk-approve="${id}"${confirm ? " data-pet-desk-confirm" : ""} data-i18n-ignore aria-label="${escapeHTML(deskCopy("approveNamed", {title}))}" data-pet-desk-title="${name}">${escapeHTML(deskCopy("approve"))}</button><button type="button" class="pet-desk-reject" data-pet-desk-reject="${id}" data-i18n-ignore aria-label="${escapeHTML(deskCopy("rejectNamed", {title}))}" data-pet-desk-title="${name}">${escapeHTML(deskCopy("reject"))}</button>`;
}

// renderPetDeskRejectForm is the one-line form under a row: a reason (the
// pet's correction record) and confirm / never mind. The confirm button stays
// disabled until there is a reason, because the server requires one.
export function renderPetDeskRejectForm(approvalID: string, title: string, reason = ""): string {
  const id = escapeHTML(approvalID);
  const label = deskCopy("rejectReasonNamed", {title});
  return `<form class="pet-desk-reject-form" data-pet-desk-reject-form="${id}">
    <input type="text" data-pet-desk-reject-reason="${id}" data-i18n-ignore aria-label="${escapeHTML(label)}" placeholder="${escapeHTML(deskCopy("rejectReason"))}" maxlength="500" value="${escapeHTML(reason)}" autocomplete="off">
    <button type="submit" class="danger" data-pet-desk-reject-confirm="${id}"${reason.trim() ? "" : " disabled"}>${escapeHTML(deskCopy("rejectConfirm"))}</button>
    <button type="button" data-pet-desk-reject-cancel="${id}">${escapeHTML(deskCopy("cancel"))}</button>
  </form>`;
}

// A needs/later row: the main button opens the approval detail for approvals
// and ideas, otherwise the task lifecycle. Approvals tied to a Task also get an explicit
// open-task button. Approvals and ideas carry inline approve / reject
// (task-813 round 4); high-risk and delete approvals ask once more.
function renderDeskNeed(item: PetDeskNeed, position: number | null, options: PetOverviewOptions, now: number): string {
  const translate = options.translate;
  const kind = textValue(item.kind);
  const approvalID = textValue(item.approval_id);
  const taskID = textValue(item.task_id);
  const isApproval = (kind === "approval" || kind === "idea") && approvalID !== "";
  const questions = deskStrings(item.questions);
  const lines = deskList<PetDeskLine>(item.lines);
  const showLines = kind === "question" && Array.isArray(item.lines);
  const list = position === null && kind !== "approval" ? "later" : "need";
  const kindLabel = showLines
    ? deskCopy("linesForYou", {count: String(lines.length)})
    : deskKindLabel(list, kind, translate, {count: String(questions.length)});
  const meta: string[] = [escapeHTML(kindLabel)];
  const taskLabel = deskTaskLabel(item);
  if (taskLabel && textValue(item.title) !== taskLabel) meta.push(deskText(taskLabel));
  if (kind === "approval" && textValue(item.risk)) meta.push(escapeHTML(petApprovalRiskLabel(String(item.risk), translate)));
  const waited = deskElapsed(item.since, now, "petWorkbench.desk.waited", translate);
  if (waited) meta.push(waited);
  if (taskID && item.stuck_on === "unknown") meta.push(escapeHTML(deskCopy("noLines")));
  const target = isApproval
    ? `data-pet-approval-open="${escapeHTML(approvalID)}"`
    : deskLifecycleTarget(taskID);
  const head = `<strong>${deskTitleHTML(item, translate)}</strong><small>${meta.join(" · ")}</small>`;
  const main = target
    ? `<button type="button" class="pet-desk-item-main" ${target}>${head}</button>`
    : `<div class="pet-desk-item-main">${head}</div>`;
  const detail = textValue(item.detail);
  let body = "";
  if (showLines) {
    if (lines.length) body = deskWorkflowLines(lines);
  } else if (kind === "question" && questions.length) {
    body = `<ul class="pet-desk-questions">${questions.map(question => deskText(question, "li")).join("")}</ul>`;
  } else if (detail) {
    body = deskDetail(detail, kind === "next_step" ? escapeHTML(translate("petWorkbench.desk.nextStep")) : "");
  }
  let channelMentions = "";
  if (item.approval_kind === "external_channel_send") {
    const approval = item.mentions ? undefined : options.approvals?.find(approval => approval.id === approvalID);
    const mentions = item.mentions ?? (approval ? petApprovalMentionPreview(approval.payload) : undefined);
    if (mentions) channelMentions = renderPetApprovalMentions(mentions, translate);
  }
  const actions: string[] = [];
  const needsChoice = isApproval && Boolean(options.approvalNeedsChoice?.(approvalID));
  if (isApproval) actions.push(deskDecisionControls(approvalID, textValue(item.title) || approvalID, needsChoice, petDeskApprovalNeedsConfirm(item), translate, options.approvalRecommendation?.(approvalID)));
  if (taskID) actions.push(deskOpenTaskButton(taskID, translate));
  const index = position === null ? "" : `<span class="pet-desk-index" aria-hidden="true">${petDeskIndexLabel(position)}</span>`;
  // The status line (busy, error, confirmation) is announced to screen readers.
  const status = isApproval ? `<p class="pet-desk-decision-status" data-pet-desk-status="${escapeHTML(approvalID)}" role="status" aria-live="polite"></p>` : "";
  return `<li class="pet-desk-item kind-${deskKindClass(kind)}"${isApproval ? ` data-pet-desk-approval="${escapeHTML(approvalID)}"` : ""}>
    ${index}
    <div class="pet-desk-item-body">${main}${body}${channelMentions}${status}</div>
    ${actions.length ? `<div class="pet-desk-item-actions">${actions.join("")}</div>` : ""}
  </li>`;
}

function renderDeskWait(item: PetDeskWait, options: PetOverviewOptions, now: number): string {
  const translate = options.translate;
  const kind = textValue(item.kind);
  const taskID = textValue(item.task_id);
  const on = textValue(item.on);
  const count = countValue(item.count) ?? 0;
  const meta: string[] = [];
  let headline: string;
  let target = deskLifecycleTarget(taskID);
  if (kind === "review") {
    headline = deskHeadlineHTML(item, translate);
    meta.push(escapeHTML(translate("petWorkbench.desk.wait.review")) + (on ? ` → ${deskText(on)}` : ""));
  } else if (kind === "line") {
    headline = deskHeadlineHTML(item, translate);
    meta.push(escapeHTML(deskCopy("waitingOn")) + (on ? ` ${deskText(on)}` : ""));
  } else if (kind === "executing") {
    headline = deskTitleHTML(item, translate);
    meta.push(escapeHTML(translate("petWorkbench.desk.wait.executing")));
    const taskLabel = deskTaskLabel(item);
    if (taskLabel) meta.push(deskText(taskLabel));
  } else if (kind === "channel") {
    headline = deskTitleHTML(item, translate);
    meta.push(escapeHTML(translate("petWorkbench.desk.wait.channel", {count: String(count)})));
    // Channel rows jump to the channel cards; their `on` is the channel id.
    target = `data-pet-overview-jump="channels"`;
  } else if (kind === "loop") {
    // A waiting row the pet wrote in its ledger; the file has no time, so
    // the row shows the next step instead of a duration.
    headline = deskTitleHTML(item, translate);
    meta.push(escapeHTML(translate("petWorkbench.desk.wait.loop")));
    if (on) meta.push(deskText(on));
    target = `data-pet-overview-jump="records"`;
  } else {
    // Unknown wait kind: keep the row readable with the generic label.
    headline = deskTitleHTML(item, translate);
    meta.push(escapeHTML(translate("petWorkbench.desk.wait.other")));
  }
  const waited = deskElapsed(item.since, now, kind === "channel" ? "petWorkbench.desk.oldestWaited" : "petWorkbench.desk.waited", translate);
  if (waited) meta.push(waited);
  const head = `<strong>${headline}</strong><small>${meta.join(" · ")}</small>`;
  const main = target
    ? `<button type="button" class="pet-desk-item-main" ${target}>${head}</button>`
    : `<div class="pet-desk-item-main">${head}</div>`;
  const detail = textValue(item.detail);
  const lines = kind === "line" ? deskList<PetDeskLine>(item.lines) : [];
  const next = kind === "loop" && detail
    ? deskDetail(detail, escapeHTML(translate("petWorkbench.desk.nextStep")))
    : lines.length ? deskWorkflowLines(lines) : "";
  const actions = taskID ? `<div class="pet-desk-item-actions">${deskOpenTaskButton(taskID, translate, true)}</div>` : "";
  return `<li class="pet-desk-item kind-${deskKindClass(kind)}"><div class="pet-desk-item-body">${main}${next}</div>${actions}</li>`;
}

function renderDeskRun(item: PetDeskRun, options: PetOverviewOptions, now: number): string {
  const translate = options.translate;
  const taskID = textValue(item.task_id);
  const meta: string[] = [];
  const status = textValue(item.status);
  if (status) meta.push(deskText(overviewStatusLabel(status, options)));
  const ran = deskElapsed(item.since, now, "petWorkbench.desk.ran", translate);
  if (ran) meta.push(ran);
  const head = `<strong>${deskHeadlineHTML(item, translate)}</strong><small>${meta.join(" · ")}</small>`;
  const main = taskID
    ? `<button type="button" class="pet-desk-item-main" ${deskLifecycleTarget(taskID)}>${head}</button>`
    : `<div class="pet-desk-item-main">${head}</div>`;
  const detail = textValue(item.detail);
  const hardware = deskStrings(item.hardware);
  const lines = [
    detail ? deskDetail(detail) : "",
    hardware.length ? `<p class="pet-desk-hardware">${escapeHTML(translate("petWorkbench.desk.hardware"))}${hardware.map(name => deskText(name)).join(", ")}</p>` : "",
  ].join("");
  const actions = taskID ? `<div class="pet-desk-item-actions">${deskOpenTaskButton(taskID, translate, true)}</div>` : "";
  return `<li class="pet-desk-item kind-running"><div class="pet-desk-item-body">${main}${lines}</div>${actions}</li>`;
}

function renderDeskSection(id: string, className: string, title: string, rows: string[], total: number, empty: string, translate: Translate, extra = "", leading = ""): string {
  const content = rows.length
    ? `<ol class="pet-desk-list">${rows.join("")}</ol>${deskTruncated(total, rows.length, translate)}`
    : `<div class="field-help pet-desk-empty">${escapeHTML(empty)}</div>`;
  const list = rows.length || leading ? deskScroll(leading + content) : content;
  return `<section class="pet-desk-section ${className}" id="${id}" aria-label="${escapeHTML(title)}">
    <header><h3 tabindex="-1">${escapeHTML(title)}</h3></header>
    ${list}
    ${extra}
  </section>`;
}

function renderDeskStatus(desk: PetDesk, options: PetOverviewOptions, totals: {needs: number; stalled: number; waiting: number; running: number}): string {
  const translate = options.translate;
  const inspection = options.inspection;
  const health = textValue(inspection?.health);
  const healthLabel = health === "ok"
    ? translate("petWorkbench.inspectionHealthy")
    : health === "degraded"
      ? translate("petWorkbench.inspectionDegraded")
      : translate("petWorkbench.inspectionUnknown");
  const healthClass = health === "ok" ? "ok" : health === "degraded" ? "degraded" : "unknown";
  // Version and uptime are rarely needed on the desk; they move to the hover
  // hint of the status row.
  const hint: string[] = [];
  const version = textValue(inspection?.version);
  const webVersion = textValue(inspection?.web_version);
  if (version) hint.push(`${translate("petWorkbench.inspectionVersion")}: ${version}`);
  if (webVersion) hint.push(`${translate("petWorkbench.inspectionWebVersion")}: ${webVersion}`);
  const uptime = countValue(inspection?.uptime_minutes);
  if (uptime !== null) hint.push(`${translate("petWorkbench.inspectionUptime")}: ${uptimeText(uptime, translate)}`);
  const counts = [
    translate("petWorkbench.desk.statusNeeds", {count: String(totals.needs)}),
    ...(totals.stalled ? [deskCopy("stalledCount", {count: String(totals.stalled)})] : []),
    translate("petWorkbench.desk.statusWaiting", {count: String(totals.waiting)}),
    translate("petWorkbench.desk.statusRunning", {count: String(totals.running)}),
  ];
  const degraded = (options.channels || []).filter(item => item.degraded).length;
  const channelAlert = degraded > 0
    ? `<button type="button" class="pet-desk-channel-alert" data-pet-overview-jump="channels">${escapeHTML(translate("petWorkbench.desk.statusChannels", {count: String(degraded)}))}</button>`
    : "";
  const checkedAt = textValue(inspection?.checked_at);
  const checked = checkedAt
    ? `<small class="pet-desk-checked">${escapeHTML(translate("petWorkbench.desk.checkedAt", {time: options.formatTime(checkedAt)}))}</small>`
    : "";
  return `<section class="pet-desk-status"${hint.length ? ` title="${escapeHTML(hint.join(" · "))}"` : ""}>
    <strong>${escapeHTML(translate("petWorkbench.overviewStatusTitle"))}</strong>
    <span class="pet-inspection-health ${healthClass}">${escapeHTML(healthLabel)}</span>
    <span class="pet-desk-status-counts">${counts.map(text => `<span>${escapeHTML(text)}</span>`).join("")}</span>
    ${channelAlert}
    ${checked}
    <small class="pet-desk-updated" data-pet-desk-updated role="status" aria-live="polite"></small>
  </section>`;
}

// The source sends pipe-separated ledger rows, sometimes cut off by the
// digest's text limit. A null result preserves the whole original row.
export function parsePetLedgerLine(row: string): {status: string; title: string; date: string; detail: string} | null {
  const [status, first, ...rest] = row.split("|").map(part => part.trim());
  const date = /^(?:\d{4}-\d{2}-\d{2}|\d{4}\/\d{2}\/\d{2}|\d{4}\.\d{2}\.\d{2})(?: \d{2}:\d{2})?$/.test(first ?? "") ? first : "";
  const [title, ...detail] = date ? rest : [first, ...rest];
  return title ? {status, title, date, detail: detail.filter(Boolean).join(" · ")} : null;
}

const LEDGER_STATUS_KEYS = {
  waiting: "ledgerWaiting", open: "ledgerOpen", blocked: "ledgerBlocked", next: "ledgerNext",
  doing: "ledgerDoing", done: "ledgerDone", closed: "ledgerClosed", cancelled: "ledgerCancelled", failed: "ledgerFailed",
} as const;

const LEDGER_STATUS_ALIASES = {
  in_progress: "doing", completed: "done", canceled: "cancelled",
  已完成: "done", 已关闭: "closed", 已闭环: "closed", 已取消: "cancelled",
} as const satisfies Record<string, keyof typeof LEDGER_STATUS_KEYS>;

function petLedgerStatus(status: string): string {
  const key = status.replace(/^\[+|\]+$/g, "").trim().toLowerCase();
  if (Object.hasOwn(LEDGER_STATUS_ALIASES, key)) return LEDGER_STATUS_ALIASES[key as keyof typeof LEDGER_STATUS_ALIASES];
  return Object.hasOwn(LEDGER_STATUS_KEYS, key) ? key : status;
}

function renderPetLedgerStatus(status: string, chip = false): string {
  if (Object.hasOwn(LEDGER_STATUS_KEYS, status)) {
    const label = escapeHTML(deskCopy(LEDGER_STATUS_KEYS[status as keyof typeof LEDGER_STATUS_KEYS]));
    return chip ? `<span class="pet-ledger-state" data-ledger-state="${status}">${label}</span>` : label;
  }
  return status ? deskText(status, "span", chip ? "pet-ledger-state" : "") : "";
}

interface PetLedgerTarget {
  name: string;
  hash: string;
  line: number;
}

function petLedgerAge(date: string): number {
  const day = date.slice(0, 10).replace(/[/.]/g, "-");
  const at = new Date(day + "T00:00:00Z");
  if (!Number.isFinite(at.getTime()) || at.toISOString().slice(0, 10) !== day) return -1;
  const today = new Date();
  const midnight = Date.UTC(today.getFullYear(), today.getMonth(), today.getDate());
  return Math.max(0, Math.round((midnight - at.getTime()) / 86_400_000));
}

function petLedgerTarget(name: string, source: PetLedgerSource | undefined, line: number): PetLedgerTarget | undefined {
  return source?.hash && line > 0 ? {name, hash: source.hash, line} : undefined;
}

function renderPetLedgerLine(row: string, target?: PetLedgerTarget): string {
  const fields = parsePetLedgerLine(row);
  if (!fields) return deskText(row, "li");
  const chip = renderPetLedgerStatus(petLedgerStatus(fields.status), true);
  const days = target ? petLedgerAge(fields.date) : -1;
  const age = days >= 0 ? `<span class="pet-ledger-age${days > 14 ? " overdue" : ""}">${escapeHTML(deskCopy("ledgerAge", {count: String(days)}))}</span>` : "";
  const controls = target ? `<div class="pet-ledger-controls" data-ledger-file="${escapeHTML(target.name)}" data-ledger-hash="${escapeHTML(target.hash)}" data-ledger-line="${target.line}">
    <button type="button" data-pet-ledger-close="done">${escapeHTML(deskCopy("ledgerResolve"))}</button>
    <button type="button" data-pet-ledger-close="cancelled">${escapeHTML(deskCopy("ledgerCancel"))}</button>
  </div>` : "";
  return `<li class="pet-ledger-entry"><div>${chip}<strong data-i18n-ignore>${renderMarkdownInline(fields.title)}</strong>${fields.date ? `<time datetime="${escapeHTML(fields.date)}" data-i18n-ignore>${escapeHTML(fields.date)}</time>` : ""}${age}</div>
    ${fields.detail ? `<p class="pet-ledger-detail" data-i18n-ignore>${renderMarkdownInline(fields.detail)}</p>` : ""}${controls}</li>`;
}

export function bindPetLedgerActions(root: HTMLElement, close: (name: string, hash: string, line: number, status: string) => Promise<unknown>, reload: () => Promise<void>): void {
  root.querySelectorAll<HTMLButtonElement>("[data-pet-ledger-close]").forEach(button => {
    button.addEventListener("click", async () => {
      const controls = button.closest<HTMLElement>(".pet-ledger-controls");
      if (!controls || button.disabled) return;
      const buttons = controls.querySelectorAll<HTMLButtonElement>("button");
      buttons.forEach(item => { item.disabled = true; });
      try {
        await close(controls.dataset.ledgerFile ?? "", controls.dataset.ledgerHash ?? "", Number(controls.dataset.ledgerLine), button.dataset.petLedgerClose ?? "");
        await reload();
      } catch (error) {
        const stale = (error as {status?: number})?.status === 409;
        if (stale) await reload();
        const notice = document.createElement("p");
        notice.className = "field-help";
        notice.setAttribute("role", "status");
        notice.textContent = deskCopy(stale ? "ledgerChanged" : "ledgerCloseFailed");
        (root.querySelector(".pet-record-scroll, .pet-progress-table, .pet-desk-pet") ?? root).prepend(notice);
      } finally {
        buttons.forEach(item => { item.disabled = false; });
      }
    });
  });
}

function renderDeskPetSide(desk: PetDesk, translate: Translate, sweep = ""): string {
  const corrections = deskList<PetDeskCorrection>(desk.corrections).filter(item => textValue(item.owner_note));
  const loops = deskStrings(desk.open_loops);
  const agenda = deskStrings(desk.agenda);
  const loopsTotal = deskTotal(desk.open_loops_total, loops.length);
  const agendaTotal = deskTotal(desk.agenda_total, agenda.length);
  const title = translate("petWorkbench.desk.petSide");
  const correctionRows = corrections.map(item => `<li><strong>${deskTitleHTML(item, translate)}</strong><span class="pet-desk-quote">${deskText(textValue(item.owner_note))}</span></li>`).join("");
  const groups = [
    {key: "openLoops", empty: "noLedgerLoops", rows: loops.map((row, i) => renderPetLedgerLine(row, petLedgerTarget("loops.md", desk.open_loop_source, desk.open_loop_source?.lines[i] ?? 0))).join(""), total: loopsTotal, shown: loops.length},
    {key: "corrections", empty: "noLedgerCorrections", rows: correctionRows, total: corrections.length, shown: corrections.length},
    {key: "agenda", empty: "noLedgerAgenda", rows: agenda.map((row, i) => renderPetLedgerLine(row, petLedgerTarget("agenda.md", desk.agenda_source, desk.agenda_source?.lines[i] ?? 0))).join(""), total: agendaTotal, shown: agenda.length},
  ] as const;
  const filled = groups.filter(group => group.total > 0);
  const header = `<header><h3 id="pet-desk-pet-title">${escapeHTML(title)}</h3><button type="button" data-pet-overview-jump="records">${escapeHTML(translate("petWorkbench.desk.toRecords"))}</button></header>`;
  const text = filled.length
    ? filled.map(({key, total, rows, shown}) => `<div class="pet-desk-ledger-group">
        <h4>${escapeHTML(translate("petWorkbench.desk." + key, {count: String(total)}))}</h4>
        ${rows ? `<ul class="pet-desk-ledger">${rows}</ul>` : ""}${deskTruncated(total, shown, translate)}
      </div>`).join("") +
      (filled.length < groups.length ? `<p class="pet-ledger-empty">${escapeHTML(groups.filter(group => !group.total).map(group => deskCopy(group.empty)).join(" · "))}</p>` : "")
    : `<div class="field-help pet-desk-empty">${escapeHTML(translate("petWorkbench.desk.emptyPetSide"))}</div>`;
  return `<section class="pet-desk-section pet-desk-pet" id="pet-desk-pet" aria-labelledby="pet-desk-pet-title">
    ${header}
    ${filled.length || sweep ? deskScroll(sweep + text, "pet-desk-pet-title") : text}
  </section>`;
}

// petDeskReplyPreview is the one-line preview of the last reply: the reply
// is Markdown-ish chat text, so bold, underline and code markers are dropped
// and line breaks fold into spaces. The expanded text keeps the original.
export function petDeskReplyPreview(text: string): string {
  return text.replace(/\*\*|__|`/g, "").replace(/\s+/g, " ").trim();
}

function petDeskReplyFirstSentence(text: string): string {
  const firstLine = text.trim().split(/[\r\n]/, 1)[0];
  const plain = petDeskReplyPreview(firstLine.replace(/^\s*(?:#{1,6}\s+|[-+*]\s+|>\s*)/, ""));
  const end = plain.search(/。|\.(?=\s|$)/u);
  const chars = Array.from(end < 0 ? plain : plain.slice(0, end + 1));
  return chars.length > 60 ? chars.slice(0, 59).join("") + "…" : chars.join("");
}

// The expand control's copy lives in this chunk, like the records copy, so
// the shared first-screen catalog does not grow for a desk-only button.
export const PET_DESK_COPY = {
  "zh-CN": {expand: "展开", collapse: "收起", emptyUnfollowed: "没有未关注的任务。", updating: "更新中", updatedAt: "更新于 {time}", updateFailed: "刷新失败，稍后会再试；显示的是 {time} 的数据",
    lastInspection: "上次巡检", lastPetReply: "宠物上次回复", noLedgerLoops: "没有未闭环的事", noLedgerCorrections: "没有待消化的纠正", noLedgerAgenda: "没有议程",
    ledgerAge: "已等 {count} 天", ledgerResolve: "已解决", ledgerCancel: "不做了", ledgerChanged: "清单已变化，已重新读取。", ledgerCloseFailed: "没能结掉这条，请重试。",
    ledgerWaiting: "等待", ledgerOpen: "未闭环", ledgerBlocked: "卡住", ledgerNext: "待推进",
    ledgerDoing: "进行中", ledgerDone: "已完成", ledgerClosed: "已闭环", ledgerCancelled: "已取消", ledgerFailed: "失败",
    insightActions: "宠物自己办了", insightAsked: "提给你", insightCorrections: "你纠正了", insightWakes: "模型唤醒",
    insightNoop: "无动作 {count} 次",
    wakeTokens: "用了约 {count} 万 token", wakeTokensHistory: "用了约 {count} 万 token（全部历史）",
    wakeNoopSummary: "上次巡检{time}：没有执行动作", wakeSummaryTime: "（{time}）",
    ledgerWaitTotal: "承诺和议程里仍在等 {count} 条（已提待审批的不计）",
    stalled: "停着没人推", stalledCount: "{count} 个停着", continueTask: "让它继续", send: "发送", sending: "发送中…", sent: "已发送继续消息",
    continueMessage: "继续：按状态卡上的下一步往下做；做不了就说明卡在哪。", sendFailed: "发送失败：{message}", sendFailedUnknown: "没有收到失败原因",
    noLines: "没有记录分线", linesForYou: "有 {count} 条线等你", blocker: "卡点：", waitingOn: "等", recent: "最近活动（{count}）", emptyRecent: "没有最近活动。",
    lifecycleTitle: "任务生命周期", lifecycleOpen: "打开任务", lifecycleRefresh: "刷新", lifecycleClose: "关闭", lifecycleRetry: "重试",
    lifecycleLoading: "正在读取任务生命周期…", lifecycleLoaded: "已读取任务生命周期。",
    lifecycleMissing: "这个任务已不存在。", lifecycleUnavailable: "当前服务端无法提供任务生命周期。", lifecycleFailed: "读取任务生命周期失败。", lifecycleTimedOut: "请求超时。",
    recommendation: "宠物建议", approveRecommended: "按建议办：{option}", confirmRecommended: "确认按建议办：{option}？",
    approve: "批准", reject: "否决", approveNamed: "批准：{title}", rejectNamed: "否决：{title}", reviewNamed: "去处理：{title}",
    confirmApprove: "确认批准？", confirm: "确认", cancel: "算了", working: "处理中…", approveFailed: "没有处理成功：{message}",
    rejectReason: "原因（宠物会记下来，写一句）", rejectReasonNamed: "否决“{title}”的原因", rejectConfirm: "确认否决", rejectNeedsReason: "写一句原因再否决"},
  "en-US": {expand: "Expand", collapse: "Collapse", emptyUnfollowed: "No unfollowed tasks.", updating: "Updating…", updatedAt: "Updated {time}", updateFailed: "Refresh failed, will retry; showing data from {time}",
    lastInspection: "Last check", lastPetReply: "Last pet reply", noLedgerLoops: "No open loops", noLedgerCorrections: "No pending corrections", noLedgerAgenda: "No agenda items",
    ledgerAge: "Waiting days: {count}", ledgerResolve: "Resolved", ledgerCancel: "Won’t do", ledgerChanged: "The ledger changed and was reloaded.", ledgerCloseFailed: "Could not close this entry. Try again.",
    ledgerWaiting: "Waiting", ledgerOpen: "Open", ledgerBlocked: "Blocked", ledgerNext: "Next",
    ledgerDoing: "In progress", ledgerDone: "Done", ledgerClosed: "Closed", ledgerCancelled: "Cancelled", ledgerFailed: "Failed",
    insightActions: "Handled by the pet", insightAsked: "Put to you", insightCorrections: "Your corrections", insightWakes: "Model wake-ups",
    insightNoop: "{count} with no action",
    wakeTokens: "About {count}k tokens", wakeTokensHistory: "About {count}k tokens (all history)",
    wakeNoopSummary: "Last check{time}: no action taken", wakeSummaryTime: " ({time})",
    ledgerWaitTotal: "Waiting entries in open loops and agenda: {count} (excludes pending approvals)",
    stalled: "Stalled", stalledCount: "{count} stalled", continueTask: "Ask to continue", send: "Send", sending: "Sending…", sent: "Continue message sent",
    continueMessage: "Continue with the next step on your status card. If you cannot proceed, say what is blocking you.", sendFailed: "Could not send: {message}", sendFailedUnknown: "No reason was returned",
    noLines: "No workstreams recorded", linesForYou: "Workstreams for you ({count})", blocker: "Blocker:", waitingOn: "Waiting for", recent: "Recent activity ({count})", emptyRecent: "No recent activity.",
    lifecycleTitle: "Task lifecycle", lifecycleOpen: "Open task", lifecycleRefresh: "Refresh", lifecycleClose: "Close", lifecycleRetry: "Retry",
    lifecycleLoading: "Loading task lifecycle…", lifecycleLoaded: "Task lifecycle loaded.",
    lifecycleMissing: "This task no longer exists.", lifecycleUnavailable: "Task lifecycle is unavailable on this server.", lifecycleFailed: "Could not load the task lifecycle.", lifecycleTimedOut: "The request timed out.",
    recommendation: "Pet recommendation", approveRecommended: "Approve recommendation: {option}", confirmRecommended: "Approve the recommendation: {option}?",
    approve: "Approve", reject: "Reject", approveNamed: "Approve: {title}", rejectNamed: "Reject: {title}", reviewNamed: "Review: {title}",
    confirmApprove: "Approve?", confirm: "Confirm", cancel: "Never mind", working: "Working…", approveFailed: "That did not work: {message}",
    rejectReason: "Reason (the pet keeps it; one line)", rejectReasonNamed: "Reason for rejecting “{title}”", rejectConfirm: "Confirm reject", rejectNeedsReason: "Write a reason to reject"},
} satisfies Record<"zh-CN" | "en-US", Record<string, string>>;
type PetDeskCopyKey = keyof (typeof PET_DESK_COPY)["en-US" | "zh-CN"];

function deskCopy(key: PetDeskCopyKey, values: Record<string, string> = {}): string {
  return PET_DESK_COPY[currentLocale() === "en-US" ? "en-US" : "zh-CN"][key].replace(/\{(\w+)\}/g, (_, name: string) => values[name] ?? `{${name}}`);
}

// petDeskClock is HH:MM:SS in local time, the "updated at" stamp.
export function petDeskClock(at: number): string {
  return formatDateTime(at, "clock-seconds");
}

// paintPetDeskUpdated writes the status row's freshness note: when the data
// on screen was fetched, and whether the last refresh failed.
export function paintPetDeskUpdated(root: ParentNode, fetchedAt: number, failed: boolean, updating = false): void {
  const node = root.querySelector<HTMLElement>("[data-pet-desk-updated]");
  if (!node || !fetchedAt) return;
  const time = petDeskClock(fetchedAt);
  node.textContent = deskCopy(updating ? "updating" : failed ? "updateFailed" : "updatedAt", {time});
  node.classList.toggle("failed", failed);
}

// A reply this short, without markers or line breaks, already fits the
// preview line on the narrowest board, so it gets no expand button.
const PET_DESK_REPLY_SHORT = 40;

// renderDeskLastReply is one line under the status row: what the pet said
// in its latest finished round. No reply, no line. A longer reply shows a
// one-line preview and an expand button; bindPetDesk wires the button.
function renderDeskLastReply(reply: PetDeskLastReply | undefined, options: PetOverviewOptions, now: number, inPetCard = false): string {
  if (!reply || typeof reply !== "object" || Array.isArray(reply)) return "";
  const text = textValue(inPetCard ? reply.full_text ?? reply.text : reply.text);
  if (!text && !reply.noop) return "";
  const translate = options.translate;
  const label = translate(reply.from_wake ? "petWorkbench.desk.lastWake" : "petWorkbench.desk.lastReply");
  const finished = textValue(reply.finished_at);
  // A zero or unparsable time shows no time rather than year 1.
  const time = finished && petDeskElapsedMinutes(finished, now) !== null
    ? `<small>${escapeHTML(options.formatTime(finished))}</small>`
    : "";
  if (inPetCard) {
    const title = escapeHTML(deskCopy(reply.from_wake ? "lastInspection" : "lastPetReply"));
    const content = text
      ? `<div class="pet-sweep-markdown markdown-body" data-i18n-ignore>${renderMarkdown(text)}</div>`
      : `<p class="pet-desk-reply-noop">${escapeHTML(translate("petWorkbench.desk.lastNoop"))}</p>`;
    return `<div class="pet-desk-reply pet-side-sweep"><div class="pet-sweep-head"><h4>${title}</h4>${time}</div>${content}</div>`;
  }
  if (reply.noop) {
    return `<section class="pet-desk-reply" aria-label="${escapeHTML(label)}"><strong>${escapeHTML(label)}</strong><span class="pet-desk-reply-noop">${escapeHTML(translate("petWorkbench.desk.lastNoop"))}</span>${time}</section>`;
  }
  const preview = petDeskReplyPreview(text);
  if (preview === text && text.length <= PET_DESK_REPLY_SHORT) {
    return `<section class="pet-desk-reply" aria-label="${escapeHTML(label)}"><strong>${escapeHTML(label)}</strong>${deskText(text, "span", "pet-desk-reply-text")}${time}</section>`;
  }
  const toggle = `<button type="button" class="pet-desk-reply-toggle" data-pet-desk-reply-toggle aria-expanded="false" aria-controls="pet-desk-reply-full">${escapeHTML(deskCopy("expand"))}</button>`;
  return `<section class="pet-desk-reply" aria-label="${escapeHTML(label)}"><strong>${escapeHTML(label)}</strong>${deskText(preview, "span", "pet-desk-reply-text")}${toggle}${time}<div class="pet-desk-reply-full" id="pet-desk-reply-full" tabindex="0" data-i18n-ignore hidden>${escapeHTML(text)}</div></section>`;
}

// Keep room for the actual first card, whose workstreams can wrap to
// different heights even when the number of tasks stays the same.
function fitProgressApprovals(root: ParentNode): void {
  const board = root.querySelector<HTMLElement>(".pet-progress-desk");
  const approvals = board?.querySelector<HTMLElement>(".pet-progress-approvals");
  const taskList = board?.querySelector<HTMLElement>(".pet-progress-list");
  const firstTask = taskList?.querySelector<HTMLElement>(":scope > .pet-progress-task");
  const table = taskList?.parentElement;
  if (!board || !approvals || !taskList || !firstTask || !table) return;
  const fit = () => {
    if (!board.isConnected) {
      observer.disconnect();
      return;
    }
    const style = getComputedStyle(board);
    if (style.display !== "flex") return;
    const surrounding = Array.from(board.children).filter((section): section is HTMLElement =>
      section instanceof HTMLElement && section !== approvals && section !== table && section.offsetHeight > 0);
    const gaps = parseFloat(style.rowGap) * (surrounding.length + 1);
    const reserved = surrounding.reduce((sum, section) => sum + section.offsetHeight, gaps);
    const tableChrome = table.offsetHeight - taskList.clientHeight;
    // Even an exceptionally tall task must leave an operable approval row.
    const room = Math.max(48, board.clientHeight - reserved - tableChrome - firstTask.offsetHeight);
    approvals.style.setProperty("--pet-approval-room", room + "px");
  };
  const observer = new ResizeObserver(fit);
  observer.observe(board);
  observer.observe(firstTask);
  for (const section of board.children) {
    if (section !== approvals && section !== table) observer.observe(section);
  }
  fit();
}

// bindPetDesk wires the desk's own controls after every paint: the last
// reply's expand button swaps the preview line for the full text.
export function bindPetDesk(root: ParentNode): void {
  fitProgressApprovals(root);
  bindPetProgressFilters(root);
  root.querySelectorAll<HTMLButtonElement>("[data-pet-desk-reply-toggle]").forEach(button => {
    const section = button.closest(".pet-desk-reply");
    const preview = section?.querySelector<HTMLElement>(".pet-desk-reply-text");
    const full = section?.querySelector<HTMLElement>(".pet-desk-reply-full");
    if (!preview || !full) return;
    button.addEventListener("click", () => {
      const open = button.getAttribute("aria-expanded") !== "true";
      button.setAttribute("aria-expanded", String(open));
      button.textContent = deskCopy(open ? "collapse" : "expand");
      preview.hidden = open;
      full.hidden = !open;
    });
  });
}

/* Last 7 days ------------------------------------------------------------- */

// The block starts as a placeholder inside the desk; the page fills it after
// the insights request settles, so a slow or failed count never holds up the
// desk itself.
export function renderPetInsightsPlaceholder(translate: Translate, footer = false): string {
  const title = translate("petWorkbench.insights.title");
  return `<section class="pet-desk-section pet-desk-insights" id="pet-desk-insights" aria-label="${escapeHTML(title)}" data-pet-insights${footer ? '="footer"' : ""}>
    <header><h3>${escapeHTML(title)}</h3></header>
    <div class="field-help pet-desk-empty">${escapeHTML(translate("common.loading"))}</div>
  </section>`;
}

// petInsightsDate renders a window bound as the browser's local date
// (YYYY-MM-DD). The server aligns the window to its local midnight; for an
// Owner in the same time zone the two agree. Unparsable input is "".
export function petInsightsDate(value: unknown): string {
  if (typeof value !== "string" || !value.trim()) return "";
  const date = new Date(value);
  if (Number.isNaN(date.getTime()) || date.getTime() <= 0) return "";
  const pad = (n: number): string => String(n).padStart(2, "0");
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}`;
}

function insightCount(value: unknown): number {
  return countValue(value) ?? 0;
}

export interface PetInsightsRenderOptions {
  footer?: boolean;
  translate: Translate;
  formatTime: FormatTime;
}

// renderPetInsightsBody fills the "last 7 days" block. `insights` null means
// the read failed, timed out or the server has no such endpoint.
export function renderPetInsightsBody(insights: PetInsights | null | undefined, options: PetInsightsRenderOptions): string {
  const translate = options.translate;
  const title = translate("petWorkbench.insights.title");
  const header = `<header><h3>${escapeHTML(title)}</h3></header>`;
  if (!insights || typeof insights !== "object" || Array.isArray(insights)) {
    return `${header}<div class="field-help pet-desk-empty" role="status">${escapeHTML(translate("petWorkbench.insights.unavailable"))}</div>`;
  }
  const approvals = insights.approvals && typeof insights.approvals === "object" ? insights.approvals : ({} as PetInsights["approvals"]);
  const wakes = insights.wakes && typeof insights.wakes === "object" ? insights.wakes : ({} as PetInsights["wakes"]);
  const from = textValue(insights.from);
  const to = textValue(insights.to);
  // The window is whole local days ending today, so only the first day is
  // worth printing; the end is always "today".
  const fromDate = petInsightsDate(from);
  const range = fromDate && to
    ? `<small class="pet-desk-insights-range">${escapeHTML(translate("petWorkbench.insights.range", {from: fromDate}))}</small>`
    : "";
  const outcomeLabels = [
    translate("petWorkbench.insights.approved", {count: insightCount(approvals.approved)}),
    translate("petWorkbench.insights.rejected", {count: insightCount(approvals.rejected)}),
    translate("petWorkbench.insights.cancelled", {count: insightCount(approvals.cancelled)}),
    translate("petWorkbench.insights.pending", {count: insightCount(approvals.pending)}),
  ];
  const outcomes = outcomeLabels.join(" · ");
  const skipped = translate("petWorkbench.insights.silentSkipped", {count: insightCount(wakes.silent_skipped)});
  const tokens = wakes.token_scope === "window" && typeof wakes.tokens === "number" && Number.isFinite(wakes.tokens) && wakes.tokens >= 0
    ? translate("petWorkbench.insights.tokensWindow", {tokens: formatTokens(Math.trunc(wakes.tokens))})
    : "";
  if (options.footer) {
    const distribution = outcomeLabels.map(label => `<span>${escapeHTML(label)}</span>`)
      .join('<span class="pet-week-separator" aria-hidden="true"> · </span>');
    const stats = [
      [deskCopy("insightActions"), insightCount(insights.actions), ""],
      [deskCopy("insightAsked"), insightCount(approvals.total), `<small class="pet-week-outcomes">${distribution}</small>`],
      [deskCopy("insightCorrections"), insightCount(insights.corrections), ""],
      [deskCopy("insightWakes"), insightCount(wakes.turns), `<small>${escapeHTML(deskCopy("insightNoop", {count: String(insightCount(wakes.noop))}))}</small><small>${escapeHTML(skipped)}</small>${petWakeTokenNote(wakes)}`],
    ] as const;
    const ideas = translate("petWorkbench.insights.ideas", {count: insightCount(approvals.ideas)});
    return `<header><h3 id="pet-desk-insights-title">${escapeHTML(title)}</h3>${range}</header>
      ${deskScroll(`<ul class="pet-week-grid">${stats.map(([label, count, note]) => `<li><strong>${count}</strong><span>${escapeHTML(label)}</span>${note}</li>`).join("")}</ul>
        <p class="pet-week-extras">${escapeHTML(ideas)}</p>`, "pet-desk-insights-title")}`;
  }
  const rows: Array<[string, string]> = [
    [translate("petWorkbench.insights.actions", {count: insightCount(insights.actions)}), ""],
    [translate("petWorkbench.insights.asked", {count: insightCount(approvals.total)}), outcomes],
    [translate("petWorkbench.insights.ideas", {count: insightCount(approvals.ideas)}), ""],
    [translate("petWorkbench.insights.corrections", {count: insightCount(insights.corrections)}), ""],
    [translate("petWorkbench.insights.wakes", {count: insightCount(wakes.turns), noop: insightCount(wakes.noop)}), tokens],
    [skipped, ""],
  ];
  return `${header}${deskScroll(`${range}<ul class="pet-desk-insights-list">${rows.map(([line, detail]) => `<li><strong>${escapeHTML(line)}</strong>${detail ? `<small>${escapeHTML(detail)}</small>` : ""}</li>`).join("")}</ul>`)}`;
}

function petWakeTokenNote(wakes: PetInsights["wakes"]): string {
  const total = countValue(wakes.tokens);
  if (total === null) return "";
  const locale = currentLocale();
  const scale = locale === "zh-CN" ? 10_000 : 1_000;
  const amount = new Intl.NumberFormat(locale, {maximumFractionDigits: total < scale / 100 ? 4 : 2}).format(total / scale);
  return `<small class="pet-week-wake-tokens">${escapeHTML(deskCopy(wakes.token_scope === "window" ? "wakeTokens" : "wakeTokensHistory", {count: amount}))}</small>`;
}

function formatTokens(value: number): string {
  return new Intl.NumberFormat(typeof document !== "undefined" ? document.documentElement.lang || undefined : undefined).format(value);
}

// renderPetDesk keeps the server's order in every list: the server already
// sorts needs_owner longest-wait first and later newest first, and it chose
// which rows survive truncation by that order. Counts come from the
// untruncated *_total fields.
function renderPetDesk(desk: PetDesk, options: PetOverviewOptions): string {
  const translate = options.translate;
  const now = typeof options.now === "number" && Number.isFinite(options.now) ? options.now : Date.now();
  const needs = deskList<PetDeskNeed>(desk.needs_owner);
  const stalled = deskList<PetDeskStalled>(desk.stalled);
  const later = deskList<PetDeskNeed>(desk.later);
  const waiting = deskList<PetDeskWait>(desk.waiting_others);
  const running = deskList<PetDeskRun>(desk.running);
  const totals = {
    needs: deskTotal(desk.needs_owner_total, needs.length),
    stalled: deskTotal(desk.stalled_total, stalled.length),
    later: deskTotal(desk.later_total, later.length),
    waiting: deskTotal(desk.waiting_others_total, waiting.length),
    running: deskTotal(desk.running_total, running.length),
  };
  const laterTitle = translate("petWorkbench.desk.laterTitle", {count: String(totals.later)});
  const laterBody = later.length
    ? `<ol class="pet-desk-list">${later.map(item => renderDeskNeed(item, null, options, now)).join("")}</ol>${deskTruncated(totals.later, later.length, translate)}`
    : `<div class="field-help pet-desk-empty">${escapeHTML(translate("petWorkbench.desk.emptyLater"))}</div>`;
  const laterDetails = `<details class="pet-desk-later" id="pet-desk-later"><summary>${escapeHTML(laterTitle)}</summary><div class="pet-desk-later-body">${laterBody}</div></details>`;
  const stalledGroup = totals.stalled
    ? `<section class="pet-desk-stalled" aria-labelledby="pet-desk-stalled-title">
      <h4 id="pet-desk-stalled-title">${escapeHTML(deskCopy("stalled"))}</h4>
      <ul class="pet-desk-list">${stalled.map(item => renderDeskStalled(item, options, now)).join("")}</ul>
      ${deskTruncated(totals.stalled, stalled.length, translate)}
    </section>` : "";
  const needsSection = renderDeskSection(
    "pet-desk-needs", "pet-desk-needs",
    translate("petWorkbench.desk.needsTitle", {count: String(totals.needs)}),
    needs.map((item, index) => renderDeskNeed(item, index + 1, options, now)),
    totals.needs, translate("petWorkbench.desk.emptyNeeds"), translate, laterDetails, stalledGroup,
  );
  const waitingSection = renderDeskSection(
    "pet-desk-waiting", "pet-desk-waiting",
    translate("petWorkbench.desk.waitingTitle", {count: String(totals.waiting)}),
    waiting.map(item => renderDeskWait(item, options, now)),
    totals.waiting, translate("petWorkbench.desk.emptyWaiting"), translate,
  );
  const runningSection = renderDeskSection(
    "pet-desk-running", "pet-desk-running",
    translate("petWorkbench.desk.runningTitle", {count: String(totals.running)}),
    running.map(item => renderDeskRun(item, options, now)),
    totals.running, translate("petWorkbench.desk.emptyRunning"), translate,
  );
  // The board is three columns on a wide screen: for-you in the middle (first
  // in the markup, so it is also first for the keyboard and on a phone),
  // waiting and the pet's side on the left, running and the last 7 days on
  // the right. Narrower screens dissolve the columns back into one flow.
  return `<div class="pet-overview pet-desk">
    ${renderDeskStatus(desk, options, totals)}
    ${renderDeskLastReply(desk.last_reply, options, now)}
    <div class="pet-desk-board">
      <div class="pet-desk-col pet-desk-col-main">${needsSection}</div>
      <div class="pet-desk-col pet-desk-col-side">${waitingSection}${renderDeskPetSide(desk, translate)}</div>
      <div class="pet-desk-col pet-desk-col-run">${runningSection}${renderPetInsightsPlaceholder(translate)}</div>
    </div>
    ${renderOverviewWatchLists(options.watches || [], options)}
  </div>`;
}

const PROGRESS_COPY = {
  "zh-CN": {
    tasks: "任务", table: "正在推进的事", approvals: "要你批的", empty: "没有正在推进的事。",
    total: "{n} 件事在推进", needs: "{n} 件等你", approvalCount: "{n} 条要你批", attachedApprovals: "另 {n} 条在下面的任务里", trouble: "{n} 件出了问题",
    needs_owner: "等你", stalled: "停着没人推", blocked: "受阻", failed: "失败", stopped: "这一轮没跑完",
    waiting_others: "等别人", running: "在跑", idle: "等你下一句话",
    stream: "线", owner: "谁负责", step: "走到哪", blocker: "卡点", plan: "怎么解",
    you: "你", selfDoing: "任务自己（在做）", selfPending: "任务自己（待做）", other: "别人", now: "现在：", next: "下一步：", questions: "等你定：",
    petMessage: "宠物 {n} 分钟前：", review: "代码评审", reviewTarget: "评审对象：",
  },
  "en-US": {
    tasks: "Tasks", table: "Work in progress", approvals: "Approvals for you", empty: "No work in progress.",
    total: "{n} in progress", needs: "{n} waiting on you", approvalCount: "{n} to approve", attachedApprovals: "{n} more in the tasks below", trouble: "{n} need attention",
    needs_owner: "Waiting on you", stalled: "Stalled", blocked: "Blocked", failed: "Failed", stopped: "Turn did not finish",
    waiting_others: "Waiting for others", running: "Running", idle: "Waiting for your next message",
    stream: "Workstream", owner: "Responsible", step: "Current step", blocker: "Blocker", plan: "How to unblock",
    you: "You", selfDoing: "Task itself (doing)", selfPending: "Task itself (to do)", other: "Someone else", now: "Now: ", next: "Next: ", questions: "For you: ",
    petMessage: "Pet {n} min ago: ", review: "Code review", reviewTarget: "Reviewing: ",
  },
};
function progressCopy(key: keyof typeof PROGRESS_COPY["en-US"], n?: number): string {
  return PROGRESS_COPY[currentLocale()][key].replace("{n}", String(n ?? 0));
}

function progressApprovalCount(pending: number): string {
  return pending > 0 ? progressCopy("approvalCount", pending) : "";
}

export function paintPetProgressApprovalCount(root: ParentNode, pending: number): void {
  const node = root.querySelector<HTMLElement>("[data-pet-progress-approval-count]");
  if (!node) return;
  node.textContent = progressApprovalCount(pending);
  node.hidden = !node.textContent;
}

function progressText(text: string | undefined, className = ""): string {
  return text ? `<span class="${className}" title="${escapeHTML(text)}" data-i18n-ignore>${escapeHTML(text)}</span>` : "—";
}

function mobileTableHead(labels: string[]): string {
  return `<thead role="rowgroup"><tr role="row">${labels.map(label => `<th scope="col">${escapeHTML(label)}</th>`).join("")}</tr></thead>`;
}

function mobileTableCell(label: string, html: string): string {
  return `<td role="cell"><span class="pet-mobile-cell-label" aria-hidden="true">${escapeHTML(label)}</span><div class="pet-mobile-cell-value">${html}</div></td>`;
}

function progressLineRank(line: NonNullable<PetDeskProgress["lines"]>[number]): number {
  if (line.owner === "owner") return 0;
  const blocked = !!textValue(line.blocker);
  const waits = line.state === "waiting" || line.state === "blocked";
  if (line.owner === "self" && !blocked && (line.state === "open" || waits)) return 1;
  if (blocked || (line.owner === "other" && waits)) return 2;
  return 3;
}

function progressLineTable(lines: NonNullable<PetDeskProgress["lines"]>, running: boolean): string {
  const ordered = [...lines].sort((a, b) => progressLineRank(a) - progressLineRank(b));
  const labels = (["stream", "owner", "step", "blocker", "plan"] as const).map(key => progressCopy(key));
  return `<table class="pet-progress-lines pet-mobile-table" role="table"><colgroup><col><col><col><col><col></colgroup>${mobileTableHead(labels)}<tbody role="rowgroup">
    ${ordered.map(line => {
      let responsible = escapeHTML(progressCopy(line.owner === "owner" ? "you" : "other"));
      if (line.owner === "self") {
        responsible = running ? escapeHTML(progressCopy("selfDoing"))
          : `<span class="pet-progress-self-pending">${escapeHTML(progressCopy("selfPending"))}</span>`;
      } else if (line.owner === "other" && line.who) {
        responsible = progressText(line.who, "pet-progress-clamp");
      }
      return `<tr role="row"${line.owner === "owner" ? ' class="pet-progress-owner"' : ""}>
      <th scope="row" role="rowheader">${progressText(line.title, "pet-progress-clamp")}</th>
      ${mobileTableCell(labels[1], responsible)}
      ${[line.step, line.blocker, line.plan].map((value, index) => mobileTableCell(labels[index + 2], progressText(value, "pet-progress-clamp"))).join("")}
    </tr>`;
    }).join("")}</tbody></table>`;
}

// Failed / blocked work is the most urgent, then what waits on the owner,
// then waiting on others, then running, then the rest. Array.sort is stable,
// so the server's order holds inside one rank.
const PROGRESS_STATE_RANK: Record<string, number> = {failed: 0, blocked: 0, stopped: 0, needs_owner: 1, stalled: 1, waiting_others: 2, running: 3};
export function sortPetProgress<T extends {state?: string}>(items: T[]): T[] {
  return [...items].sort((a, b) => (PROGRESS_STATE_RANK[a.state ?? ""] ?? 4) - (PROGRESS_STATE_RANK[b.state ?? ""] ?? 4));
}

// Drops markdown punctuation so a pet message reads as plain prose on a card.
export function petCleanMarkdown(text: string): string {
  return text
    .replace(/```[^\n]*\n?/g, " ").replace(/`+/g, "")
    .replace(/^\s{0,3}#{1,6}\s+/gm, "").replace(/^\s*(?:[-*+]|\d+[.)])\s+/gm, "")
    .replace(/^\s*>\s?/gm, "")
    .replace(/!?\[([^\]]*)\]\([^)]*\)/g, "$1")
    .replace(/(\*\*|__)(.+?)\1/g, "$2").replace(/(^|[\s(])[*_]([^*_\n]+)[*_](?=[\s).,;:]|$)/g, "$1$2")
    .replace(/\s+/g, " ").trim();
}

const REVIEW_TITLE = /(代码评审|评审|审查|code\s*review|\breview\b)/i;
export function petReviewTarget(title: string): string | null {
  if (!REVIEW_TITLE.test(title)) return null;
  return title.replace(/^[\s\[【(（]*(?:AHA2[：:\s]*)?(?:独立)?(?:代码)?(?:评审|审查|review)[\]】)）]?[：:\s-]*/i, "").trim() || title;
}

type PetProgressFilter = "all" | "followed" | "unfollowed" | "ignored";
const PROGRESS_FILTERS: readonly PetProgressFilter[] = ["all", "followed", "unfollowed", "ignored"];
// Survives the overview's repaints; the page shows "all" on first load.
let petProgressFilter: PetProgressFilter = "all";
export function resetPetProgressFilter(): void { petProgressFilter = "all"; }

function progressWatchState(item: PetDeskProgress, watches: PetTaskWatch[]): PetWatchState {
  const row = watches.find(watch => watch.task_id === item.task_id);
  return row ? petWatchState(row) : item.watched ? "followed" : "unfollowed";
}

function renderProgressFilters(counts: Record<PetProgressFilter, number>): string {
  return `<div class="pet-progress-filters" role="group" aria-label="${escapeHTML(watchCopy("filters"))}">${PROGRESS_FILTERS.map(key =>
    `<button type="button" class="pet-progress-filter" data-pet-progress-filter="${key}" aria-pressed="${petProgressFilter === key}" aria-controls="pet-progress-pane-${key}">${escapeHTML(watchCopy("count", {state: watchCopy(key), count: String(counts[key])}))}</button>`).join("")}</div>`;
}

function renderProgressPanes(progress: PetDeskProgress[], total: number, options: PetOverviewOptions, now: number): string {
  const watches = options.watches || [];
  const translate = options.translate;
  const panes: string[] = [];
  // "All" leaves out what the owner ignored; the Ignored pane lists it.
  progress = progress.filter(item => progressWatchState(item, watches) !== "ignored");
  const pane = (key: PetProgressFilter, body: string) =>
    `<div class="pet-desk-scroll pet-progress-list" id="pet-progress-pane-${key}" data-pet-progress-pane="${key}" tabindex="0" role="region" aria-labelledby="pet-progress-title"${petProgressFilter === key ? "" : " hidden"}>${body}</div>`;
  panes.push(pane("all", progress.length ? sortPetProgress(progress).map(item => renderProgressTask(item, options, now)).join("") + deskTruncated(total, progress.length, translate) : `<p class="field-help">${escapeHTML(progressCopy("empty"))}</p>`));
  const empties = {followed: translate("petWorkbench.emptyFollows"), unfollowed: deskCopy("emptyUnfollowed"), ignored: translate("petWorkbench.emptyIgnored")};
  for (const key of ["followed", "unfollowed", "ignored"] as const) {
    const rows = watches.filter(item => petWatchState(item) === key);
    panes.push(pane(key, rows.length ? rows.map(item => renderWatchRow(item, options)).join("") : `<p class="field-help pet-follow-empty">${escapeHTML(empties[key])}</p>`));
  }
  return panes.join("");
}

// Filter pills swap the visible pane; every pane is already in the page.
export function bindPetProgressFilters(root: ParentNode): void {
  const buttons = Array.from(root.querySelectorAll<HTMLButtonElement>("[data-pet-progress-filter]"));
  for (const button of buttons) {
    button.addEventListener("click", () => {
      const key = button.dataset.petProgressFilter as PetProgressFilter;
      if (!PROGRESS_FILTERS.includes(key)) return;
      petProgressFilter = key;
      for (const other of buttons) other.setAttribute("aria-pressed", String(other === button));
      root.querySelectorAll<HTMLElement>("[data-pet-progress-pane]").forEach(node => { node.hidden = node.dataset.petProgressPane !== key; });
    });
  }
}

function renderProgressTask(item: PetDeskProgress, options: PetOverviewOptions, now: number): string {
  const translate = options.translate;
  const id = escapeHTML(item.task_id);
  const state = Object.hasOwn(PROGRESS_COPY["en-US"], item.state) ? item.state : "idle";
  const label = "pet-progress-task-title-" + id;
  const elapsed = state === "idle" && petDeskElapsedMinutes(item.last_active, now) !== null
    ? escapeHTML(options.formatTime(item.last_active))
    : deskElapsed(item.since, now, state === "running" ? "petWorkbench.desk.ran" : "petWorkbench.desk.waited", translate);
  const lines = deskList<NonNullable<PetDeskProgress["lines"]>[number]>(item.lines);
  const questions = deskStrings(item.questions);
  const approval = item.approval;
  const message = item.pet_last_message;
  const minutes = petDeskElapsedMinutes(message?.at, now);
  const watchState = progressWatchState(item, options.watches || []);
  const handedBack = options.watches?.find(watch => watch.task_id === item.task_id)?.handed_back === true;
  const failed = state === "failed" || state === "blocked" || state === "stopped";
  const review = petReviewTarget(item.title || "");
  // The note is the pet's raw dispatch text. A card that already says what is
  // happening (now / error) or is a review does not repeat it.
  const showNote = message && minutes !== null && now - Date.parse(message.at) <= 24 * 60 * 60_000 && !item.now && !item.error && !review;
  return `<section class="pet-progress-task" data-progress-state="${escapeHTML(state)}" aria-labelledby="${label}"${state === "stalled" ? ` data-pet-desk-stalled="${id}"` : ""}>
    <header class="pet-progress-task-head">
      <h4><button class="pet-desk-item-main" id="${label}" type="button" ${deskLifecycleTarget(item.task_id)}>${progressText([item.task_code || item.task_id, item.title].filter(Boolean).join(" · "))}</button></h4>
      <span class="pet-progress-chip">${escapeHTML(progressCopy(state))}${state === "waiting_others" && item.who ? `: ${progressText(item.who)}` : ""}</span>
      ${elapsed ? `<small class="pet-progress-age">${elapsed}</small>` : ""}
      <div class="pet-progress-actions pet-desk-item-actions">
        <span class="pet-progress-watch-tag" data-pet-progress-watch-tag="${watchState}">${escapeHTML(handedBack ? watchCopy("handedBackTag") : watchCopy(watchState))}</span>
        ${state === "stalled" ? `<button class="pet-progress-continue" type="button" data-pet-desk-continue="${id}" aria-expanded="false">${escapeHTML(deskCopy("continueTask"))}</button>` : ""}
        ${deskOpenTaskButton(item.task_id, translate)}
        ${watchActionButtons(item.task_id, watchState, translate)}
      </div>
    </header>
    ${failed && item.error ? `<p class="pet-progress-error" role="alert"><strong>${escapeHTML(progressCopy(state))}</strong> ${progressText(item.error)}</p>` : ""}
    ${approval ? `<ul class="pet-desk-list pet-progress-linked">${renderDeskNeed({kind: "approval", approval_id: approval.id, approval_kind: approval.kind, mentions: approval.mentions, title: approval.title, risk: approval.risk, since: ""}, null, options, now)}</ul>` : ""}
    ${item.now || (!lines.length && item.next) ? `<p class="pet-progress-now">${item.now ? `<span>${escapeHTML(progressCopy("now"))}</span> ${progressText(item.now)}` : ""}
      ${!lines.length && item.next ? `<span>${escapeHTML(progressCopy("next"))}</span> ${progressText(item.next)}` : ""}</p>` : ""}
    ${lines.length ? progressLineTable(lines, state === "running") : `${questions.length ? `<p class="pet-progress-prose"><span>${escapeHTML(progressCopy("questions"))}</span> ${questions.map(value => progressText(value)).join(" · ")}</p>` : ""}
      ${item.error && !failed ? `<p class="pet-progress-prose">${progressText(item.error)}</p>` : ""}`}
    ${review ? `<p class="pet-progress-note pet-progress-review"><span class="pet-progress-tag">${escapeHTML(progressCopy("review"))}</span> <span>${escapeHTML(progressCopy("reviewTarget"))}</span>${progressText(review)}</p>` : ""}
    ${showNote ? `<p class="pet-progress-note">${escapeHTML(progressCopy("petMessage", minutes!))}<strong>${progressText(petCleanMarkdown(message!.text))}</strong></p>` : ""}
    ${state === "stalled" ? deskContinueForm(item.task_id) : ""}
  </section>`;
}

export function renderPetProgressWeek(insights: PetInsights | null | undefined, translate: Translate): string {
  if (!insights) return "";
  const counts = (["actions", "asked", "corrections"] as const).map((key, i) =>
    translate("petWorkbench.insights." + key, {count: insightCount([insights.actions, insights.approvals?.total, insights.corrections][i])}));
  counts.push(translate("petWorkbench.insights.wakes", {count: insightCount(insights.wakes?.turns), noop: insightCount(insights.wakes?.noop)}));
  return escapeHTML(counts.join(" · "));
}

function renderPetProgress(desk: PetDesk, options: PetOverviewOptions): string {
  const translate = options.translate;
  const now = options.now ?? Date.now();
  const counts = desk.progress_counts;
  const progress = deskList<PetDeskProgress>(desk.progress);
  const total = deskTotal(desk.progress_total, progress.length);
  const attachedApprovalIDs = new Set<string>();
  for (const item of progress) {
    if (item.approval?.id) attachedApprovalIDs.add(item.approval.id);
  }
  const approvals = [...deskList<PetDeskNeed>(desk.needs_owner), ...deskList<PetDeskNeed>(desk.later)]
    .filter(item => item.approval_id && (item.kind === "approval" || item.kind === "idea") && !attachedApprovalIDs.has(item.approval_id));
  const attachedApprovals = attachedApprovalIDs.size;
  // The global count comes from the sidebar's unpaginated pending endpoint.
  const approvalCount = progressApprovalCount(countValue(options.pendingApprovals) ?? 0);
  const checks = [
    counts?.stalled ? deskCopy("stalledCount", {count: String(counts.stalled)}) : "",
    counts?.trouble ? progressCopy("trouble", counts.trouble) : "",
  ].filter(Boolean);
  const health = options.inspection?.health;
  const healthClass = health === "ok" ? "ok" : health === "degraded" ? "degraded" : "unknown";
  const checkedAt = textValue(options.inspection?.checked_at);
  const reply = desk.last_reply;
  const watchRows = options.watches || [];
  const filterCounts: Record<PetProgressFilter, number> = {
    all: total - progress.filter(item => progressWatchState(item, watchRows) === "ignored").length,
    followed: watchRows.filter(item => petWatchState(item) === "followed").length,
    unfollowed: watchRows.filter(item => petWatchState(item) === "unfollowed").length,
    ignored: watchRows.filter(item => petWatchState(item) === "ignored").length,
  };
  const recordedWaits = deskTotal(desk.ledger_waits_total, deskList<PetDeskWait>(desk.waiting_others).filter(item => item.kind === "loop").length);
  const waitSummary = recordedWaits
    ? `<p class="field-help pet-ledger-wait-total">${escapeHTML(deskCopy("ledgerWaitTotal", {count: String(recordedWaits)}))}</p>` : "";
  return `<div class="pet-overview pet-desk pet-progress-desk">
    <section class="pet-desk-status">
      <strong>${escapeHTML(translate("petWorkbench.overviewStatusTitle"))}</strong>
      <span class="pet-inspection-health ${healthClass}">${escapeHTML(translate(health === "ok" ? "petWorkbench.inspectionHealthy" : health === "degraded" ? "petWorkbench.inspectionDegraded" : "petWorkbench.inspectionUnknown"))}</span>
      <span class="pet-desk-status-counts">
        <span>${escapeHTML(progressCopy("total", total))}</span><span>${escapeHTML(progressCopy("needs", counts?.needs_owner ?? 0))}</span>
        <span data-pet-progress-approval-count${approvalCount ? "" : " hidden"}>${escapeHTML(approvalCount)}</span>
        ${checks.map(value => `<span>${escapeHTML(value)}</span>`).join("")}
      </span>
      ${checkedAt ? `<small class="pet-desk-checked">${escapeHTML(translate("petWorkbench.desk.checkedAt", {time: options.formatTime(checkedAt)}))}</small>` : ""}
      <small class="pet-desk-updated" data-pet-desk-updated role="status" aria-live="polite"></small>
    </section>
    ${approvals.length || attachedApprovals ? `<section id="pet-desk-needs" class="pet-desk-section pet-progress-approvals" aria-labelledby="pet-progress-approvals-title">
      <h3 id="pet-progress-approvals-title" tabindex="-1">${escapeHTML(progressCopy("approvals"))} <small>${approvals.length}</small>${attachedApprovals ? ` <small data-pet-progress-attached>· ${escapeHTML(progressCopy("attachedApprovals", attachedApprovals))}</small>` : ""}</h3>
      ${approvals.length ? `<ul class="pet-desk-list pet-desk-scroll" tabindex="0" aria-labelledby="pet-progress-approvals-title">${approvals.map(item => renderDeskNeed(item, null, options, now)).join("")}</ul>` : ""}
    </section>` : ""}
    <section class="pet-desk-section pet-progress-table" id="pet-progress-table" aria-labelledby="pet-progress-title">
      <header><h3 tabindex="-1" id="pet-progress-title">${escapeHTML(progressCopy("table"))}</h3>${renderProgressFilters(filterCounts)}</header>
      ${renderProgressPanes(progress, total, options, now)}
    </section>
    <details class="pet-progress-footer" id="pet-progress-footer">
      <summary id="pet-progress-toggle">
        <span class="pet-progress-summary"><strong>${escapeHTML(translate("petWorkbench.insights.title"))}</strong> <span class="pet-progress-summary-text" data-pet-progress-week>${renderPetProgressWeek(options.insights, translate)}</span></span>
        <span class="pet-progress-expand">${escapeHTML(deskCopy("expand"))}</span><span class="pet-progress-collapse">${escapeHTML(deskCopy("collapse"))}</span>
      </summary>
      <div class="pet-progress-foot-body">
        ${renderDeskPetSide(desk, translate, renderDeskLastReply(reply, options, now, true) + waitSummary)}
        ${renderPetInsightsPlaceholder(translate, true)}
      </div>
    </details>
  </div>`;
}

export interface PetRecordEntry {
  date: string;
  content: string;
}

export interface PetRecordsOptions {
  translate: Translate;
  emptyCore: string;
  emptyWorklog: string;
  group?: PetRecordGroup;
  file?: string;
  date?: string;
  approvalTotal?: number;
  worklogTotal?: number;
  worklogMore?: string;
  counts?: PetInsights | null;
  tasks?: PetOverviewOptions;
  // main.ts's Workspace Viewer link builder; the page binds and probes it.
  workspaceEntry?: (className: string, options: {workspace: string; label: string; content: string}) => string;
}

// The control-plane pet workspace (internal/app petWorkspaceID).
const PET_WORKSPACE_ID = "workspace_pet";

// Worklog entries are dated filenames, so newest-first is a plain string sort.
// Copy first: the tab keeps the server response for pagination counts.
export function sortPetWorklog<T extends {date?: string}>(entries: T[]): T[] {
  return [...entries].sort((left, right) => String(right.date || "").localeCompare(String(left.date || "")));
}

function renderRecordLedger(content: string, name: string, source?: PetLedgerSource, offset = 0): string {
  const blocks: string[] = [];
  let entries: {html: string; active: boolean; age: number}[] = [];
  const active = new Set(source?.lines);
  let prose: string[] = [];
  const flushEntries = () => {
    if (entries.length) {
      const ordered = entries.filter(entry => entry.active).sort((left, right) => right.age - left.age);
      let index = 0;
      blocks.push(`<ul>${entries.map(entry => entry.active ? ordered[index++].html : entry.html).join("")}</ul>`);
    }
    entries = [];
  };
  const flushProse = () => {
    if (prose.some(line => line.trim())) blocks.push(deskText(prose.join("\n").trimEnd(), "p", "pet-record-ledger-prose"));
    prose = [];
  };
  for (const [index, line] of content.split(/\r?\n/).entries()) {
    const heading = line.match(/^#{1,6}\s+(.+?)\s*$/);
    if (heading) {
      flushEntries();
      flushProse();
      blocks.push(deskText(heading[1], "h5"));
      continue;
    }
    const entry = line === line.trim() ? line.match(/^[-*] (.+)$/)?.[1] : undefined;
    const status = entry?.split("|", 1)[0].trim().replace(/^\[+|\]+$/g, "").trim() ?? "";
    const fields = entry && /^[\p{L}_-]{1,16}$/u.test(status) ? parsePetLedgerLine(entry) : null;
    if (entry && fields) {
      flushProse();
      const lineNumber = index + 1 + offset;
      const target = active.has(lineNumber) ? petLedgerTarget(name, source, lineNumber) : undefined;
      entries.push({html: renderPetLedgerLine(entry, target), active: Boolean(target), age: petLedgerAge(fields.date)});
    } else {
      flushEntries();
      if (prose.length || line.trim()) prose.push(line);
    }
  }
  flushEntries();
  flushProse();
  return blocks.join("");
}

export function bindPetRecordLedger(root: ParentNode, translate: Translate): () => void {
  const details = root.querySelectorAll<HTMLElement>(".pet-record-ledger .pet-ledger-detail");
  if (!details.length) return () => {};
  const buttons = new Map<Element, HTMLButtonElement>();
  const observer = new ResizeObserver(entries => {
    for (const {target} of entries) {
      const button = buttons.get(target);
      if (button?.getAttribute("aria-expanded") === "false") button.hidden = target.scrollHeight <= target.clientHeight + 1;
    }
  });
  const labels = petRecordsText(translate);
  details.forEach((detail, index) => {
    detail.id = `pet-record-ledger-detail-${index}`;
    const button = document.createElement("button");
    button.type = "button";
    button.className = "pet-record-ledger-toggle";
    button.hidden = true;
    button.setAttribute("aria-controls", detail.id);
    const setExpanded = (open: boolean) => {
      button.setAttribute("aria-expanded", String(open));
      button.textContent = labels(open ? "petWorkbench.records.ledgerCollapse" : "petWorkbench.records.ledgerExpand");
      detail.classList.toggle("expanded", open);
    };
    setExpanded(false);
    button.addEventListener("click", () => setExpanded(button.getAttribute("aria-expanded") !== "true"));
    detail.after(button);
    buttons.set(detail, button);
    observer.observe(detail);
  });
  return () => observer.disconnect();
}

function recordDocumentPreview(name: string, content: string): string {
  const lines = content.split(/\r\n?|\n/);
  const first = lines.findIndex(line => line.trim());
  const heading = lines[first]?.match(/^ {0,3}#[ \t]+(.*)$/)?.[1].replace(/\s+#+\s*$/, "").trim();
  return heading === name.trim() ? lines.slice(first + 1).join("\n") : content;
}

function renderRecordDocument(name: string, content: string, section: "core" | "worklog", translate: Translate, isLedger = false, source?: PetLedgerSource): string {
  const counts = isLedger ? `<span data-pet-ledger-counts="${escapeHTML(name)}">${escapeHTML(translate("common.loading"))}</span>` : "";
  const filename = section === "worklog" ? name + ".md" : name;
  const preview = recordDocumentPreview(name, content);
  const offset = content.split("\n").length - preview.split("\n").length;
  const scrollRegion = section === "worklog" ? ` tabindex="0" aria-label="${escapeHTML(name)}"` : "";
  return `<section class="pet-doc-entry pet-record-document"${scrollRegion}><header><h4>${deskText(name)}</h4>${counts}
    <button type="button" class="pet-doc-edit" data-pet-doc-edit data-pet-doc-section="${section}" data-pet-doc-name="${escapeHTML(filename)}">${escapeHTML(translate("common.edit"))}</button>
    </header><div class="${isLedger ? "pet-record-ledger" : "pet-document-markdown markdown-body"}" data-pet-doc-source="${escapeHTML(JSON.stringify(content))}" data-i18n-ignore>${isLedger ? renderRecordLedger(preview, name, source, offset) : renderMarkdown(preview)}</div></section>`;
}

const PET_RECORD_JUDGMENT = ["identity.md", "principles.md", "changes.md"];
const PET_RECORD_PROMISES = ["loops.md", "agenda.md"];

function recordPicker(items: string[], selected: string, field: "file" | "date", label: string): string {
  return `<div class="pet-record-picker" role="group" aria-label="${escapeHTML(label)}">${items.map(item =>
    `<button type="button" data-pet-record-${field}="${escapeHTML(item)}" aria-pressed="${item === selected}" data-i18n-ignore>${escapeHTML(item)}</button>`).join("")}</div>`;
}

export function petRecordCorrectionCount(insights: PetInsights | null | undefined): string {
  return Array.isArray(insights?.correction_history) && !insights.corrections_error ? String(insights.correction_history.length) : "—";
}

function renderRecentActivity(options: PetOverviewOptions): string {
  const translate = petRecordsText(options.translate);
  const rows = deskList<PetDeskRecent>(options.desk?.recent);
  if (!rows.length) return `<p class="field-help">${escapeHTML(deskCopy("emptyRecent"))}</p>`;
  const watches = new Map(options.watches?.map(row => [row.task_id, petWatchState(row)]));
  const labels = ["recentTask", "state", "recentAt", "recentWatch", "recentActions"]
    .map(key => translate("petWorkbench.records." + key));
  return `<table class="pet-record-table pet-recent-table pet-mobile-table" role="table">
    ${mobileTableHead(labels)}
    <tbody role="rowgroup">${rows.map(item => {
      const id = escapeHTML(item.task_id);
      const state = item.state ?? watches.get(item.task_id) ?? petWatchState(item);
      const terminal = petWatchTerminal(item.status);
      const title = `${item.task_code || item.task_id} · ${item.title || item.task_id}`;
      return `<tr role="row">
        <th scope="row" role="rowheader"><button type="button" class="pet-watch-row-main" data-pet-task-lifecycle="${id}">${deskText(title)}</button></th>
        ${mobileTableCell(labels[1], deskText(overviewStatusLabel(item.status, options)))}
        ${mobileTableCell(labels[2], `<time datetime="${escapeHTML(item.last_active)}" data-i18n-ignore>${escapeHTML(options.formatTime(item.last_active))}</time>`)}
        ${mobileTableCell(labels[3], escapeHTML(watchCopy(state)))}
        ${mobileTableCell(labels[4], `<div class="pet-watch-row-actions">
          <button type="button" data-pet-overview-task="${id}">${escapeHTML(options.translate("petWorkbench.openTask"))}</button>
          ${terminal && state === "unfollowed" ? "" : watchActionButtons(item.task_id, state, options.translate)}
        </div>`)}
      </tr>`;
    }).join("")}</tbody></table>
    ${deskTruncated(deskTotal(options.desk?.recent_total, rows.length), rows.length, options.translate)}`;
}

export function renderPetRecords(
  core: PetWorkspaceDocument[],
  worklog: PetRecordEntry[],
  options: PetRecordsOptions,
): string {
  const translate = petRecordsText(options.translate);
  const copy = (key: string, values?: Record<string, string | number>) => escapeHTML(translate("petWorkbench.records." + key, values));
  const group = options.group ?? "tasks";
  const documents = [...core.filter(file => !PET_RECORD_PROMISES.includes(file.name))].sort((left, right) => {
    const rank = (name: string) => PET_RECORD_JUDGMENT.includes(name) ? PET_RECORD_JUDGMENT.indexOf(name) : PET_RECORD_JUDGMENT.length;
    return rank(left.name) - rank(right.name);
  });
  const promises = PET_RECORD_PROMISES.flatMap(name => core.filter(file => file.name === name));
  const dated = sortPetWorklog(worklog);
  const selectedFile = documents.find(file => file.name === options.file) ?? documents[0];
  const selectedDate = dated.find(entry => entry.date === options.date) ?? dated[0];
  const count: Record<PetRecordGroup, string> = {
    tasks: String(options.tasks?.desk?.recent_total ?? options.tasks?.desk?.recent?.length ?? 0),
    approvals: String(countValue(options.approvalTotal) ?? 0),
    corrections: petRecordCorrectionCount(options.counts),
    judgment: copy("fileCount", {count: documents.length}),
    promises: copy("promiseCount", {count: options.tasks?.desk?.open_loops_total ?? options.tasks?.desk?.open_loops?.length ?? 0}),
    worklog: copy("dayCount", {count: options.worklogTotal ?? dated.length}),
  };
  const nav = (Object.keys(count) as PetRecordGroup[]).map(key =>
    `<button type="button" data-pet-record-group="${key}"${key === group ? ' aria-current="page"' : ""}>
      <span>${copy(key)}</span><small data-pet-record-count="${key}">${count[key]}</small></button>`).join("");
  const loading = `<p class="field-help" role="status">${escapeHTML(translate("common.loading"))}</p>`;
  let body: string;
  switch (group) {
    case "tasks":
      body = options.tasks ? renderRecentActivity(options.tasks) : "";
      break;
    case "approvals":
      body = '<div id="pet-approval-rows-host" aria-live="polite"></div><div id="pet-approval-more-host"></div>';
      break;
    case "corrections":
      body = `<div data-pet-record-corrections>${loading}</div>`;
      break;
    case "judgment":
      body = selectedFile ? recordPicker(documents.map(file => file.name), selectedFile.name, "file", translate("petWorkbench.records.filePicker")) +
        renderRecordDocument(selectedFile.name, selectedFile.content, "core", translate) : `<p class="field-help">${escapeHTML(options.emptyCore)}</p>`;
      break;
    case "promises":
      body = promises.length ? `<div class="pet-record-promises">${promises.map(file => renderRecordDocument(file.name, file.content, "core", translate, true, file.ledger)).join("")}</div>` :
        `<p class="field-help">${escapeHTML(options.emptyCore)}</p>`;
      break;
    case "worklog":
      body = selectedDate ? `<div class="pet-record-worklog-layout">
        <div class="pet-record-dates">${recordPicker(dated.map(entry => entry.date), selectedDate.date, "date", translate("petWorkbench.records.datePicker"))}${options.worklogMore ?? ""}</div>
        ${renderRecordDocument(selectedDate.date, selectedDate.content, "worklog", translate)}</div>` :
        `<p class="field-help">${escapeHTML(options.emptyWorklog)}</p>`;
      break;
  }
  const id = "pet-record-" + group;
  return `<div class="pet-records">
    <nav id="pet-record-toc-nav" class="pet-record-toc" aria-label="${escapeHTML(translate("petWorkbench.recordsToc"))}">${nav}${options.workspaceEntry?.("pet-record-workspace", {
      workspace: PET_WORKSPACE_ID, label: translate("petWorkbench.records.browseWorkspace"),
      content: `${icon("folder")}<span>${copy("browseWorkspace")}</span><small data-workspace-entry-reason hidden></small>`,
    }) ?? ""}</nav>
    <section class="pet-record-section" id="${id}" aria-labelledby="${id}-title">
      <header><div><h3 id="${id}-title" tabindex="-1">${copy(group)}</h3><p class="pet-record-intro">${copy(group + "Intro")}</p></div>
      ${group === "approvals" ? '<div class="pet-approvals-toolbar" data-pet-approval-toolbar></div>' : ""}<small class="pet-desk-updated" data-pet-desk-updated role="status"></small></header>
      <div class="pet-record-scroll" tabindex="0" role="region" aria-labelledby="${id}-title">${body}</div>
    </section>
  </div>`;
}

/* Records page copy -------------------------------------------------------- */

// The records page's copy lives in this route chunk instead of the shared
// catalog, so it costs the first screen nothing (task-813 step three). Keys
// are looked up through recordsText, which falls back to the shared
// translate for anything else.
const PET_RECORDS_COPY: Record<"zh-CN" | "en-US", Record<string, string>> = {
  "zh-CN": {
    "tasks": "最近活动",
    "tasksIntro": "最近 7 天有动静的任务，新的在上。",
    "recentTask": "任务",
    "recentAt": "最后活动时间",
    "recentWatch": "对宠物的状态",
    "recentActions": "动作",
    "fileCount": "{count} 个文件",
    "promiseCount": "未闭环 {count}",
    "dayCount": "{count} 天",
    "filePicker": "核心文件",
    "datePicker": "记录日期",
    "at": "时间",
    "approvalTitle": "提的什么",
    "kind": "种类",
    "risk": "风险",
    "result": "结果",
    "duration": "你多久处理的",
    "decision": "你写的原因 / 选的方案",
    "linkedApproval": "针对哪条审批",
    "reason": "你写的原因",
    "state": "状态",
    "judgment": "它是谁、怎么判断",
    "judgmentIntro": "宠物的身份和做事准则，以及 AHA 自动记下的每次修改。",
    "corrections": "你的纠正",
    "correctionsIntro": "你否决审批时写的原因。宠物把判断写进做事准则后，这些纠正就算消化了。",
    "correctionsEmpty": "你还没有纠正过宠物。",
    "correctionsUnavailable": "暂时读不到纠正记录。",
    "correctionState.open": "还没消化",
    "correctionState.absorbed": "已写进原则",
    "correctionState.expired": "已过期",
    "approvals": "审批记录",
    "approvalsIntro": "宠物提给你的审批和想法，新的在上，可以按种类和状态筛选。待处理的在概览的“要你定”里。",
    "approvalsEmpty": "还没有审批记录。",
    "promises": "它答应的事",
    "promisesIntro": "宠物记下的未闭环事项和自己的议程，标题旁是各状态的条数。",
    "ledgerExpand": "展开说明",
    "ledgerCollapse": "收起说明",
    "ledgerEmpty": "没有条目",
    "ledgerUnavailable": "暂时读不到状态计数。",
    "worklog": "它做过的事",
    "worklogIntro": "宠物按日期写的工作记录，新的在上。",
    "browseWorkspace": "浏览宠物工作区",
  },
  "en-US": {
    "tasks": "Recent activity",
    "tasksIntro": "Tasks active in the last 7 days, newest first.",
    "recentTask": "Task",
    "recentAt": "Last active",
    "recentWatch": "Watch state",
    "recentActions": "Actions",
    "fileCount": "Files: {count}",
    "promiseCount": "Open: {count}",
    "dayCount": "Days: {count}",
    "filePicker": "Core files",
    "datePicker": "Work log dates",
    "at": "Time",
    "approvalTitle": "Request",
    "kind": "Kind",
    "risk": "Risk",
    "result": "Outcome",
    "duration": "Time to handle",
    "decision": "Your reason / selected option",
    "linkedApproval": "Related approval",
    "reason": "Your reason",
    "state": "Status",
    "judgment": "Who it is and how it judges",
    "judgmentIntro": "The pet's identity and principles, and every change AHA recorded.",
    "corrections": "Your corrections",
    "correctionsIntro": "The reasons you wrote when rejecting approvals. A correction is absorbed once the pet writes the judgment into its principles.",
    "correctionsEmpty": "You have not corrected the pet yet.",
    "correctionsUnavailable": "Corrections are not available right now.",
    "correctionState.open": "Not absorbed yet",
    "correctionState.absorbed": "In its principles",
    "correctionState.expired": "Expired",
    "approvals": "Approval history",
    "approvalsIntro": "Approvals and ideas the pet put to you, newest first, filterable by kind and status. Pending ones are on the overview under “For you”.",
    "approvalsEmpty": "No approvals yet.",
    "promises": "What it promised",
    "promisesIntro": "The pet's open loops and its own agenda, with the count per status next to each title.",
    "ledgerExpand": "Expand details",
    "ledgerCollapse": "Collapse details",
    "ledgerEmpty": "no entries",
    "ledgerUnavailable": "Status counts are not available right now.",
    "worklog": "What it did",
    "worklogIntro": "The pet's dated work log, newest first.",
    "browseWorkspace": "Browse pet workspace",
  },
};

function recordsLocale(): "zh-CN" | "en-US" {
  return currentLocale() === "en-US" ? "en-US" : "zh-CN";
}

// recordsText resolves "petWorkbench.records.*" keys from this chunk and
// everything else through the page's translate.
export function petRecordsText(translate: Translate): Translate {
  return (key, values = {}) => {
    if (!key.startsWith("petWorkbench.records.")) return translate(key, values);
    const name = key.slice("petWorkbench.records.".length);
    const template = PET_RECORDS_COPY[recordsLocale()][name] ?? PET_RECORDS_COPY["zh-CN"][name] ?? key;
    return template.replace(/\{(\w+)\}/g, (_, field: string) => String(values[field] ?? `{${field}}`));
  };
}

/* Records page: approval history ------------------------------------------- */

// Newest first by when the pet raised it, which is the time the first column
// shows: the history is for looking back, unlike the old approvals tab, which
// was the pending queue (oldest pending first). Sorting resolved rows by their
// resolution time made the visible column jump around (owner, 2026-11-27).
// Rows without a readable creation time go last. The input array is not touched.
export function sortPetApprovalHistory<T extends {created_at?: string}>(items: T[]): T[] {
  const created = (item: T): number => Date.parse(item.created_at || "") || 0;
  return [...items].sort((left, right) => created(right) - created(left));
}

export interface PetApprovalHistoryOptions {
  translate: Translate;
  now: number;
  /** Shown when nothing matches; the caller picks "no approvals" or "no matches". */
  empty: string;
}

function recordTable(heads: string[], rows: string[], className = ""): string {
  const variant = className ? ` ${className}` : "";
  return `<table class="pet-record-table${variant} pet-mobile-table" role="table">${mobileTableHead(heads)}
    <tbody role="rowgroup">${rows.join("")}</tbody></table>`;
}

export function renderPetApprovalHistory(items: PetApproval[], options: PetApprovalHistoryOptions & {formatTime?: FormatTime}): string {
  const rows = items.filter(item => item && typeof item === "object" && !Array.isArray(item));
  if (!rows.length) return `<div class="field-help">${escapeHTML(options.empty)}</div>`;
  const translate = petRecordsText(options.translate);
  const heads = ["at", "approvalTitle", "kind", "risk", "result", "duration", "decision"].map(key => translate("petWorkbench.records." + key));
  return recordTable(heads, sortPetApprovalHistory(rows).map(item => {
    const pending = item.status === "pending" || item.status === "executing";
    const minutes = petApprovalWaitingMinutes(item, options.now);
    const duration = pending ? petApprovalWaitingText(item, options.now, translate) :
      petApprovalResolvedTime(item.resolved_at) !== undefined && minutes !== null ? petApprovalDurationText(minutes, translate) : "";
    const decision = item.decision_reason || (item.kind === "owner_decision" && item.status === "approved" ? item.resolution : undefined);
    return `<tr role="row" data-pet-record-approval-row>
      ${mobileTableCell(heads[0], deskText(options.formatTime?.(item.created_at) ?? formatDateTime(item.created_at)))}
      <th scope="row" role="rowheader"><button type="button" data-pet-approval-open="${escapeHTML(item.id)}">${deskText(item.title)}</button></th>
      ${mobileTableCell(heads[2], escapeHTML(petApprovalKindLabel(item.kind, translate)))}
      ${mobileTableCell(heads[3], item.risk ? `<span class="pet-record-tag" data-level="${escapeHTML(item.risk)}">${escapeHTML(petApprovalRiskLabel(item.risk, translate))}</span>` : "—")}
      ${mobileTableCell(heads[4], `<span class="pet-record-tag" data-level="${escapeHTML(item.status)}">${escapeHTML(petApprovalStatusLabel(item.status, translate))}</span>`)}
      ${mobileTableCell(heads[5], escapeHTML(duration || "—"))}
      ${mobileTableCell(heads[6], decision ? deskText(decision) : "—")}
    </tr>`;
  }), "pet-record-approval-table");
}

/* Records page data filled after render ----------------------------------- */

export interface PetRecordsDataOptions {
  translate: Translate;
  formatTime: FormatTime;
}

const PET_CORRECTION_STATES = ["open", "absorbed", "expired"];

// renderPetCorrectionHistory fills the corrections group. `records` null
// means the read failed or the server has no such data.
export function renderPetCorrectionHistory(records: PetCorrectionRecord[] | null | undefined, options: PetRecordsDataOptions): string {
  const translate = petRecordsText(options.translate);
  if (!Array.isArray(records)) {
    return `<div class="field-help" role="status">${escapeHTML(translate("petWorkbench.records.correctionsUnavailable"))}</div>`;
  }
  const rows = records.filter(item => item && typeof item === "object" && !Array.isArray(item));
  if (!rows.length) {
    return `<div class="field-help">${escapeHTML(translate("petWorkbench.records.correctionsEmpty"))}</div>`;
  }
  const heads = ["at", "linkedApproval", "reason", "state"].map(key => translate("petWorkbench.records." + key));
  return recordTable(heads, rows.map(item => {
    const state = PET_CORRECTION_STATES.includes(item.state) ? item.state : "open";
    const title = textValue(item.title);
    return `<tr role="row" class="pet-record-correction">
      ${mobileTableCell(heads[0], petDeskElapsedMinutes(item.at, Date.now()) !== null ? deskText(options.formatTime(item.at)) : "—")}
      <th scope="row" role="rowheader">${title ? deskText(title) : escapeHTML(translate("petWorkbench.desk.untitled"))}</th>
      ${mobileTableCell(heads[2], deskText(textValue(item.owner_note)))}
      ${mobileTableCell(heads[3], `<span class="pet-record-tag pet-record-correction-state" data-level="${state}">${escapeHTML(translate(`petWorkbench.records.correctionState.${state}`))}</span>`)}
    </tr>`;
  }));
}

// Keep counts ordered by size, combining spellings of the same status.
export function renderPetLedgerCounts(counts: PetLedgerCounts | undefined, pageTranslate: Translate): string {
  const translate = petRecordsText(pageTranslate);
  if (!counts || typeof counts !== "object" || !counts.counts || typeof counts.counts !== "object") return "";
  const totals = new Map<string, number>();
  for (const [status, count] of Object.entries(counts.counts)) {
    if (!status || typeof count !== "number" || !(count > 0)) continue;
    const key = petLedgerStatus(status);
    totals.set(key, (totals.get(key) ?? 0) + count);
  }
  const parts = [...totals]
    .sort((left, right) => right[1] - left[1] || left[0].localeCompare(right[0]))
    .map(([status, count]) => `${renderPetLedgerStatus(status)} ${count}`);
  if (!parts.length) return `<span class="pet-record-ledger-counts">${escapeHTML(translate("petWorkbench.records.ledgerEmpty"))}</span>`;
  return `<span class="pet-record-ledger-counts">${parts.join(" · ")}</span>`;
}

/* Live overview refresh (task-813 round 4) ----------------------------------- */

// Global event types that change what the overview shows. Task, Turn and
// Round events move items between "for you", "waiting", "running" and the
// last reply (the same prefixes the task list refreshes on, minus knowledge:
// the overview shows no knowledge). pet_approval adds or settles approvals
// and ideas; pet_event is a knowledge-sync note in the pet's work state.
// pet_state and pet_action are the pet character's animation and speech and
// do not change the desk, so they are not listed.
const PET_DESK_EVENT_PREFIXES = ["task_", "turn_", "round_"];
const PET_DESK_EVENT_TYPES = ["pet_approval", "pet_event", "pet_silent_inspection"];

export function petDeskRefreshEvent(type: string): boolean {
  return PET_DESK_EVENT_TYPES.includes(type) || PET_DESK_EVENT_PREFIXES.some(prefix => type.startsWith(prefix));
}

export const PET_DESK_REFRESH = {
  /** A burst of events collapses into one refresh this long after the last. */
  debounceMs: 1000,
  /** A stream of events that never pauses still refreshes this often. */
  maxWaitMs: 5000,
  /** Two refreshes are at least this far apart. */
  minIntervalMs: 3000,
  /** Fallback refresh while the overview is visible. */
  pollMs: 60_000,
  /** Elapsed times ("waited 5 min") are recomputed this often without a read. */
  tickMs: 30_000,
  /** The last-7-days block is re-read at most this often. */
  insightsMinMs: 60_000,
} as const;

export interface PetDeskRefresherOptions {
  /** Read the workbench; resolves when it settles. */
  refresh: () => Promise<unknown>;
  /** Repaint elapsed times from the data already on screen. */
  tick: () => void;
  /** True while the overview tab is mounted and the document is visible. */
  active: () => boolean;
  now?: () => number;
  setTimer?: (callback: () => void, ms: number) => unknown;
  clearTimer?: (handle: unknown) => void;
}

export interface PetDeskRefresher {
  /** An event that may change the overview arrived. */
  notify: () => void;
  /** Refresh now (visibility regained, focus, reconnect), still rate limited. */
  wake: () => void;
  /** Start or resume the fallback poll and the elapsed-time tick. */
  start: () => void;
  /** Stop every timer (left the overview, page hidden or released). */
  stop: () => void;
  /** For tests: whether a read is in flight. */
  busy: () => boolean;
}

// createPetDeskRefresher owns the overview's refresh timing: events are
// debounced with a bounded wait, refreshes keep a minimum interval, a read in flight is never
// doubled (one follow-up is queued instead), and a fallback poll and an
// elapsed-time tick run only while active() holds. Time and timers are
// injectable so the behaviour is testable without waiting.
export function createPetDeskRefresher(options: PetDeskRefresherOptions): PetDeskRefresher {
  const now = options.now ?? Date.now;
  const setTimer = options.setTimer ?? ((callback: () => void, ms: number) => globalThis.setTimeout(callback, ms));
  const clearTimer = options.clearTimer ?? ((handle: unknown) => globalThis.clearTimeout(handle as ReturnType<typeof setTimeout>));
  let pending: unknown = null;
  let poll: unknown = null;
  let tick: unknown = null;
  let inFlight = false;
  let queued = false;
  let lastStart = Number.NEGATIVE_INFINITY;
  let running = false;
  // When the oldest event not yet covered by a read arrived. A plain trailing
  // debounce is pushed back by every new event, so while several Tasks stream
  // events the desk would only move with the fallback poll; this bounds the
  // wait.
  let burstStart: number | null = null;

  const clear = (handle: unknown) => { if (handle !== null) clearTimer(handle); };

  const run = (): void => {
    pending = null;
    if (!options.active()) {
      burstStart = null;
      return;
    }
    if (inFlight) {
      // The follow-up read covers every event seen so far.
      queued = true;
      burstStart = null;
      return;
    }
    const wait = lastStart + PET_DESK_REFRESH.minIntervalMs - now();
    if (wait > 0) {
      schedule(wait);
      return;
    }
    inFlight = true;
    burstStart = null;
    lastStart = now();
    void Promise.resolve().then(options.refresh).catch(() => undefined).finally(() => {
      inFlight = false;
      if (queued) {
        queued = false;
        schedule(0);
      }
      armPoll();
    });
  };

  const schedule = (ms: number): void => {
    clear(pending);
    pending = setTimer(run, Math.max(0, ms));
  };

  const armPoll = (): void => {
    clear(poll);
    poll = running ? setTimer(() => { poll = null; schedule(0); }, PET_DESK_REFRESH.pollMs) : null;
  };

  const armTick = (): void => {
    clear(tick);
    tick = running ? setTimer(() => {
      tick = null;
      if (options.active()) options.tick();
      armTick();
    }, PET_DESK_REFRESH.tickMs) : null;
  };

  return {
    notify() {
      if (!running) return;
      const at = now();
      if (burstStart === null) burstStart = at;
      schedule(Math.min(PET_DESK_REFRESH.debounceMs, Math.max(0, burstStart + PET_DESK_REFRESH.maxWaitMs - at)));
    },
    wake() {
      if (!running) return;
      schedule(0);
    },
    start() {
      if (running) return;
      running = true;
      armPoll();
      armTick();
    },
    stop() {
      running = false;
      queued = false;
      burstStart = null;
      clear(pending); clear(poll); clear(tick);
      pending = poll = tick = null;
    },
    busy: () => inFlight,
  };
}

/* Keeping the owner's place across a background repaint ------------------- */

// petDeskNodeKey is a CSS selector that finds the same control again after
// the overview repaints: the block id plus the control's data attribute and
// target (for example the scroll area of #pet-desk-needs, or the button that
// opens approval a-1). "" when the node has no stable identity.
export function petDeskNodeKey(node: HTMLElement): string {
  const block = node.closest<HTMLElement>("[id]");
  const scope = block?.id ? `#${CSS.escape(block.id)}` : "";
  if (node.id) return `#${CSS.escape(node.id)}`;
  for (const attribute of ["data-pet-approval-open", "data-pet-task-lifecycle", "data-pet-overview-task", "data-pet-desk-continue", "data-pet-desk-send", "data-pet-desk-cancel-continue", "data-pet-desk-approve", "data-pet-desk-reject", "data-pet-watch-task"]) {
    const value = node.getAttribute(attribute);
    if (value !== null) {
      const action = attribute === "data-pet-watch-task"
        ? ["data-pet-watch-follow", "data-pet-watch-unfollow", "data-pet-watch-ignore"].find(name => node.hasAttribute(name))
        : undefined;
      const suffix = action === "data-pet-watch-ignore" ? `[${action}="${node.dataset.petWatchIgnore}"]`
        : action ? `[${action}]` : node.classList.contains("pet-desk-item-main") ? ".pet-desk-item-main" : "";
      return `${scope} [${attribute}="${CSS.escape(value)}"]${suffix}`.trim();
    }
  }
  for (const className of ["pet-desk-scroll", "pet-follow-body", "pet-desk-col", "pet-desk-later-body", "pet-desk-reply-full", "pet-record-scroll"]) {
    if (node.classList.contains(className)) {
      if (className === "pet-desk-col") return `.pet-desk-col.${CSS.escape(node.classList[1] || "")}`;
      return scope ? `${scope} .${className}` : "";
    }
  }
  return "";
}


const PET_DESK_SCROLLERS = ".pet-desk-scroll, .pet-follow-body, .pet-desk-col, .pet-desk-later-body, .pet-desk-reply-full, .pet-record-scroll";

export interface PetDeskPlace {
  scrolls: Array<[string, number]>;
  laterOpen: boolean;
  progressFooterOpen: boolean;
  replyOpen: boolean;
  focused: string;
  focusedWatchTask?: string;
}

// capturePetDeskState records what the owner did to the overview: every
// block's scroll position, the open "later" list and reply, and the focused
// control. restorePetDeskState puts it back after the repaint.
export function capturePetDeskState(root: HTMLElement): PetDeskPlace {
  const scrolls: Array<[string, number]> = [];
  root.querySelectorAll<HTMLElement>(PET_DESK_SCROLLERS).forEach(node => {
    const key = petDeskNodeKey(node);
    if (key && node.scrollTop) scrolls.push([key, node.scrollTop]);
  });
  const active = document.activeElement;
  return {
    scrolls,
    progressFooterOpen: root.querySelector<HTMLDetailsElement>("#pet-progress-footer")?.open ?? false,
    laterOpen: root.querySelector<HTMLDetailsElement>("#pet-desk-later")?.open ?? false,
    replyOpen: root.querySelector("[data-pet-desk-reply-toggle]")?.getAttribute("aria-expanded") === "true",
    focused: active instanceof HTMLElement && root.contains(active) ? petDeskNodeKey(active) : "",
    focusedWatchTask: active instanceof HTMLElement && root.contains(active)
      ? active.dataset.petWatchTask ?? (active.classList.contains("pet-watch-row-main") ? active.dataset.petTaskLifecycle : undefined)
      : undefined,
  };
}

export function restorePetDeskState(root: HTMLElement, place: PetDeskPlace, restoreFocus: boolean): void {
  const later = root.querySelector<HTMLDetailsElement>("#pet-desk-later");
  if (later && place.laterOpen) later.open = true;
  const footer = root.querySelector<HTMLDetailsElement>("#pet-progress-footer");
  if (footer && place.progressFooterOpen) footer.open = true;
  if (place.replyOpen) {
    const toggle = root.querySelector<HTMLButtonElement>("[data-pet-desk-reply-toggle]");
    if (toggle?.getAttribute("aria-expanded") === "false") toggle.click();
  }
  for (const [key, top] of place.scrolls) {
    const node = root.querySelector<HTMLElement>(key);
    if (node) node.scrollTop = top;
  }
  if (restoreFocus && place.focused) {
    const target = root.querySelector<HTMLElement>(place.focused);
    const task = place.focusedWatchTask ? CSS.escape(place.focusedWatchTask) : "";
    (target ?? (task ? root.querySelector<HTMLElement>(`[data-pet-task-lifecycle="${task}"]`) : null))?.focus({preventScroll: true});
  }
}

/* Inline approve / reject controller -------------------------------------- */

export interface PetDeskDecisionOptions {
  root: HTMLElement;
  /** Resolve the approval; reason is "" for approve. Rejects with an error. */
  resolve: (approvalID: string, decision: "approve" | "reject", reason: string) => Promise<void>;
  /** After a successful decision: refresh the overview (the row leaves). */
  done: () => void;
  setTimer?: (callback: () => void, ms: number) => unknown;
  clearTimer?: (handle: unknown) => void;
}

interface PetDeskRejectDraft {
  approvalID: string;
  reason: string;
  selectionStart: number | null;
  selectionEnd: number | null;
  focused: boolean;
}

interface PetDeskApprovalConfirmation {
  approvalID: string;
  expiresAt: number;
  focused: "yes" | "no" | "";
}

export interface PetDeskDecisionState {
  rejection?: PetDeskRejectDraft;
  confirmation?: PetDeskApprovalConfirmation;
}

export interface PetDeskDecisions {
  /** Wire the controls of a freshly painted overview. */
  bind: () => void;
  /** Inline decision state that a repaint must retain. */
  capture: () => PetDeskDecisionState | null;
  restore: (state: PetDeskDecisionState) => void;
}

// createPetDeskDecisions drives the desk's inline approve / reject:
// - approve: one click; for high-risk and delete approvals the row first asks
//   "Approve?" with Confirm / Never mind, folding back after
//   PET_DESK_CONFIRM_MS without a click;
// - reject: opens a one-line reason form; Enter confirms (once there is a
//   reason), Escape folds it;
// - while a decision runs the row's buttons are disabled and the row says
//   "Working…"; a failure says why in the row and re-enables them.
export function createPetDeskDecisions(options: PetDeskDecisionOptions): PetDeskDecisions {
  const setTimer = options.setTimer ?? ((callback: () => void, ms: number) => globalThis.setTimeout(callback, ms));
  const clearTimer = options.clearTimer ?? ((handle: unknown) => globalThis.clearTimeout(handle as ReturnType<typeof setTimeout>));
  const root = options.root;
  let confirmTimer: unknown = null;
  let confirmation: {approvalID: string; expiresAt: number} | undefined;
  const busy = new Set<string>();

  const row = (id: string) => root.querySelector<HTMLElement>(`[data-pet-desk-approval="${CSS.escape(id)}"]`);
  const status = (id: string, text: string, failed = false) => {
    const node = root.querySelector<HTMLElement>(`[data-pet-desk-status="${CSS.escape(id)}"]`);
    if (!node) return;
    node.textContent = text;
    node.classList.toggle("failed", failed);
  };
  const setBusy = (id: string, on: boolean) => {
    const item = row(id);
    if (!item) return;
    item.classList.toggle("busy", on);
    item.setAttribute("aria-busy", String(on));
    item.querySelectorAll<HTMLButtonElement | HTMLInputElement>("button, input").forEach(control => {
      if (on) control.disabled = true;
      else control.disabled = control.matches("[data-pet-desk-reject-confirm]") && !(item.querySelector<HTMLInputElement>("[data-pet-desk-reject-reason]")?.value.trim());
    });
  };

  const run = async (id: string, decision: "approve" | "reject", reason: string) => {
    if (busy.has(id)) return;
    busy.add(id);
    setBusy(id, true);
    status(id, deskCopy("working"));
    try {
      await options.resolve(id, decision, reason);
      busy.delete(id);
      options.done();
    } catch (error) {
      busy.delete(id);
      setBusy(id, false);
      status(id, deskCopy("approveFailed", {message: error instanceof Error ? error.message : String(error)}), true);
      row(id)?.querySelector<HTMLElement>(decision === "reject" ? "[data-pet-desk-reject-reason]" : "[data-pet-desk-approve]")?.focus();
    }
  };

  const foldConfirm = () => {
    if (confirmTimer !== null) clearTimer(confirmTimer);
    confirmTimer = null;
    confirmation = undefined;
    root.querySelectorAll<HTMLElement>(".pet-desk-confirm").forEach(node => {
      const id = node.dataset.petDeskConfirmFor || "";
      node.remove();
      const item = row(id);
      item?.querySelectorAll<HTMLElement>("[data-pet-desk-approve], [data-pet-desk-reject]").forEach(button => { button.hidden = false; });
      if (item && !busy.has(id)) status(id, "");
    });
  };

  const askConfirm = (button: HTMLButtonElement, id: string, expiresAt = Date.now() + PET_DESK_CONFIRM_MS, focus = "yes") => {
    foldConfirm();
    const actions = button.closest(".pet-desk-item-actions");
    if (!actions || expiresAt <= Date.now()) return;
    confirmation = {approvalID: id, expiresAt};
    actions.querySelectorAll<HTMLElement>("[data-pet-desk-approve], [data-pet-desk-reject]").forEach(other => { other.hidden = true; });
    const holder = document.createElement("span");
    holder.className = "pet-desk-confirm";
    holder.dataset.petDeskConfirmFor = id;
    holder.innerHTML = `<button type="button" class="primary" data-pet-desk-confirm-yes>${escapeHTML(deskCopy("confirm"))}</button><button type="button" data-pet-desk-confirm-no>${escapeHTML(deskCopy("cancel"))}</button>`;
    actions.prepend(holder);
    const option = button.dataset.petDeskApproveOption || "";
    status(id, option ? deskCopy("confirmRecommended", {option}) : deskCopy("confirmApprove"));
    holder.querySelector<HTMLButtonElement>("[data-pet-desk-confirm-yes]")?.addEventListener("click", () => {
      foldConfirm();
      void run(id, "approve", option);
    });
    holder.querySelector<HTMLButtonElement>("[data-pet-desk-confirm-no]")?.addEventListener("click", () => {
      foldConfirm();
      row(id)?.querySelector<HTMLElement>("[data-pet-desk-approve]")?.focus();
    });
    if (focus) holder.querySelector<HTMLButtonElement>(`[data-pet-desk-confirm-${focus}]`)?.focus({preventScroll: true});
    confirmTimer = setTimer(foldConfirm, Math.max(0, expiresAt - Date.now()));
  };

  const closeReject = (id: string, focusButton = true) => {
    const form = root.querySelector<HTMLElement>(`[data-pet-desk-reject-form="${CSS.escape(id)}"]`);
    form?.remove();
    if (focusButton) row(id)?.querySelector<HTMLElement>("[data-pet-desk-reject]")?.focus();
  };

  const openReject = (id: string, title: string, reason = "") => {
    root.querySelectorAll<HTMLElement>("[data-pet-desk-reject-form]").forEach(form => form.remove());
    foldConfirm();
    const body = row(id)?.querySelector<HTMLElement>(".pet-desk-item-body");
    if (!body) return null;
    body.insertAdjacentHTML("beforeend", renderPetDeskRejectForm(id, title, reason));
    const form = body.querySelector<HTMLFormElement>(`[data-pet-desk-reject-form="${CSS.escape(id)}"]`);
    const input = form?.querySelector<HTMLInputElement>("[data-pet-desk-reject-reason]");
    const confirm = form?.querySelector<HTMLButtonElement>("[data-pet-desk-reject-confirm]");
    if (!form || !input || !confirm) return null;
    input.addEventListener("input", () => {
      confirm.disabled = !input.value.trim() || busy.has(id);
      status(id, "");
    });
    input.addEventListener("keydown", event => {
      if (event.key === "Escape") {
        event.preventDefault();
        event.stopPropagation();
        closeReject(id);
      }
    });
    form.addEventListener("submit", event => {
      event.preventDefault();
      const reason = input.value.trim();
      if (!reason) {
        status(id, deskCopy("rejectNeedsReason"), true);
        input.focus();
        return;
      }
      void run(id, "reject", reason);
    });
    form.querySelector<HTMLButtonElement>("[data-pet-desk-reject-cancel]")?.addEventListener("click", () => closeReject(id));
    return input;
  };

  return {
    bind() {
      foldConfirm();
      // A repaint replaces the rows; an approval that is still on its way keeps
      // its row disabled and says so.
      for (const id of busy) {
        setBusy(id, true);
        status(id, deskCopy("working"));
      }
      root.querySelectorAll<HTMLButtonElement>("[data-pet-desk-approve]").forEach(button => button.addEventListener("click", () => {
        const id = button.dataset.petDeskApprove || "";
        if (!id || busy.has(id)) return;
        if (button.hasAttribute("data-pet-desk-confirm")) askConfirm(button, id);
        else void run(id, "approve", button.dataset.petDeskApproveOption || "");
      }));
      root.querySelectorAll<HTMLButtonElement>("[data-pet-desk-reject]").forEach(button => button.addEventListener("click", () => {
        const id = button.dataset.petDeskReject || "";
        if (!id || busy.has(id)) return;
        openReject(id, button.dataset.petDeskTitle || "")?.focus();
      }));
    },
    capture() {
      const form = root.querySelector<HTMLElement>("[data-pet-desk-reject-form]");
      const input = form?.querySelector<HTMLInputElement>("[data-pet-desk-reject-reason]");
      const active = root.contains(document.activeElement) ? document.activeElement : null;
      if (!confirmation && (!form || !input)) return null;
      const state: PetDeskDecisionState = {};
      if (form && input) {
        state.rejection = {approvalID: form.dataset.petDeskRejectForm || "", reason: input.value,
          selectionStart: input.selectionStart, selectionEnd: input.selectionEnd, focused: active === input};
      }
      if (confirmation) {
        state.confirmation = {...confirmation, focused: active?.hasAttribute("data-pet-desk-confirm-yes") ? "yes" :
          active?.hasAttribute("data-pet-desk-confirm-no") ? "no" : ""};
      }
      return state;
    },
    restore(state) {
      if (state.rejection) {
        const {approvalID, reason, selectionStart, selectionEnd, focused} = state.rejection;
        const title = row(approvalID)?.querySelector<HTMLElement>("[data-pet-desk-reject]")?.dataset.petDeskTitle;
        const input = title === undefined ? null : openReject(approvalID, title, reason);
        if (input && focused) {
          input.focus({preventScroll: true});
          if (selectionStart !== null) input.setSelectionRange(selectionStart, selectionEnd ?? selectionStart);
        }
      }
      if (state.confirmation) {
        const {approvalID, expiresAt, focused} = state.confirmation;
        const button = row(approvalID)?.querySelector<HTMLButtonElement>("[data-pet-desk-approve][data-pet-desk-confirm]");
        if (button && !busy.has(approvalID)) askConfirm(button, approvalID, expiresAt, focused);
      }
    },
  };
}

/* Continue a stalled task -------------------------------------------------- */

interface PetDeskContinueOptions {
  root: HTMLElement;
  send: (taskID: string, message: string) => Promise<unknown>;
  done: () => void;
}

export function createPetDeskContinue(options: PetDeskContinueOptions) {
  const {root} = options;
  const confirming = new Map<string, {message: string; busy: boolean; error?: string}>();
  const sent = new Set<string>();
  const live = document.createElement("span");
  live.className = "visually-hidden";
  live.setAttribute("role", "status");
  root.before(live);

  const rowFor = (id: string) => root.querySelector<HTMLElement>(`[data-pet-desk-stalled="${CSS.escape(id)}"]`);
  const paint = (row: HTMLElement, id: string): void => {
    const state = confirming.get(id);
    const form = row.querySelector<HTMLElement>("[data-pet-desk-continue-form]")!;
    const toggle = row.querySelector<HTMLButtonElement>("[data-pet-desk-continue]")!;
    const quote = row.querySelector<HTMLElement>("[data-pet-desk-continue-message]")!;
    const status = row.querySelector<HTMLElement>("[data-pet-desk-continue-status]")!;
    form.hidden = state === undefined;
    toggle.setAttribute("aria-expanded", String(Boolean(state)));
    quote.textContent = state?.message ?? "";
    const busy = state?.busy ?? false;
    row.classList.toggle("busy", busy);
    form.setAttribute("aria-busy", String(busy));
    row.querySelectorAll<HTMLButtonElement>("button").forEach(button => { button.disabled = busy; });
    status.classList.toggle("failed", Boolean(state?.error));
    status.textContent = state?.error ? deskCopy("sendFailed", {message: state.error}) : busy ? deskCopy("sending") : "";
  };

  root.addEventListener("click", event => {
    if (!(event.target instanceof Element)) return;
    const button = event.target.closest<HTMLButtonElement>("button");
    const row = button?.closest<HTMLElement>("[data-pet-desk-stalled]");
    const id = row?.dataset.petDeskStalled;
    if (!button || !row || !id) return;
    const state = confirming.get(id);
    if (state?.busy || sent.has(id)) return;
    if (button.hasAttribute("data-pet-desk-continue")) {
      if (!state) confirming.set(id, {message: deskCopy("continueMessage"), busy: false});
      paint(row, id);
      row.querySelector<HTMLButtonElement>("[data-pet-desk-send]")?.focus();
    } else if (button.hasAttribute("data-pet-desk-cancel-continue")) {
      confirming.delete(id);
      paint(row, id);
      row.querySelector<HTMLButtonElement>("[data-pet-desk-continue]")?.focus();
    } else if (state && button.hasAttribute("data-pet-desk-send")) {
      state.busy = true;
      state.error = undefined;
      const returnFocus = document.activeElement === button;
      live.textContent = "";
      paint(row, id);
      void options.send(id, state.message).then(() => {
        confirming.delete(id);
        sent.add(id);
        options.done();
        live.textContent = deskCopy("sent");
        if (returnFocus && document.activeElement === document.body) {
          root.querySelector<HTMLElement>("#pet-desk-needs h3, #pet-progress-title")?.focus({preventScroll: true});
        }
      }, error => {
        state.busy = false;
        state.error = (error instanceof Error ? error.message : String(error)) || deskCopy("sendFailedUnknown");
        const current = rowFor(id);
        if (!current) return;
        paint(current, id);
        if (returnFocus && document.activeElement === document.body) {
          current.querySelector<HTMLButtonElement>("[data-pet-desk-send]")?.focus({preventScroll: true});
        }
      });
    }
  });

  return {
    // A refresh begun before the send can still return the just-sent row.
    // Keep it out of the UI until the server no longer lists that task.
    visible(desk: PetDesk | undefined): PetDesk | undefined {
      if (!desk || !sent.size) return desk;
      const rows = deskList<PetDeskStalled>(desk.stalled);
      const visible = rows.filter(item => !sent.has(item.task_id));
      const progress = desk.progress?.filter(item => item.state !== "stalled" || !sent.has(item.task_id));
      const hidden = (desk.progress?.length ?? 0) - (progress?.length ?? 0);
      if (rows.length === visible.length && hidden === 0) return desk;
      return {...desk, stalled: visible, stalled_total: deskTotal(desk.stalled_total, rows.length) - (rows.length - visible.length),
        progress, progress_total: deskTotal(desk.progress_total, desk.progress?.length ?? 0) - hidden,
        progress_counts: desk.progress_counts ? {...desk.progress_counts, stalled: desk.progress_counts.stalled - hidden} : undefined};
    },
    accept(desk: PetDesk | undefined): void {
      if (!desk || (!confirming.size && !sent.size)) return;
      const listed = new Set(deskList<PetDeskStalled>(desk.stalled).map(item => item.task_id));
      for (const item of desk.progress ?? []) if (item.state === "stalled") listed.add(item.task_id);
      for (const id of sent) if (!listed.has(id)) sent.delete(id);
      for (const [id, state] of confirming) if (!state.busy && !listed.has(id)) confirming.delete(id);
    },
    restore(): void {
      for (const id of confirming.keys()) {
        const row = rowFor(id);
        if (row) paint(row, id);
      }
    },
  };
}


/* Task lifecycle ---------------------------------------------------------- */

interface PetDeskLifecycleOptions {
  createDialog: () => HTMLDialogElement;
  read: (taskID: string, signal: AbortSignal) => Promise<TaskLifecycle>;
  timeoutMs: number;
  openTask: (taskID: string) => void;
  close: () => void;
  canReturnFocus: () => boolean;
  formatTime: FormatTime;
  formatDuration: (milliseconds: number) => string;
  statusLabel: (status: string) => string;
  translate: Translate;
}

export function bindPetDeskLifecycle(root: HTMLElement, options: PetDeskLifecycleOptions): void {
  root.querySelectorAll<HTMLButtonElement>("[data-pet-task-lifecycle]").forEach(button => {
    button.addEventListener("click", () => {
      const taskID = button.dataset.petTaskLifecycle;
      if (!taskID) return;
      const key = petDeskNodeKey(button);
      bindTaskLifecycleDialog(options.createDialog(), {
        ...options,
        triggerTitle: button.querySelector("strong")?.textContent || "",
        read: signal => options.read(taskID, signal),
        openTask: () => options.openTask(taskID),
        returnFocus: () => {
          if (!root.isConnected || !options.canReturnFocus()) return;
          const target = (key && root.querySelector<HTMLElement>(key)) || root.querySelector<HTMLElement>("#pet-desk-needs h3");
          target?.focus({preventScroll: true});
        },
        elapsed: since => petDeskElapsedText(since, Date.now(), "", options.translate),
      });
    });
  });
}

function bindTaskLifecycleDialog(dialog: HTMLDialogElement, options: Pick<PetDeskLifecycleOptions, "close" | "formatTime" | "formatDuration" | "statusLabel" | "timeoutMs"> & {
  read: (signal: AbortSignal) => Promise<TaskLifecycle>;
  openTask: () => void;
  returnFocus: () => void;
  triggerTitle: string;
  elapsed: (since: string) => string;
}): void {
  dialog.setAttribute("aria-modal", "true");
  dialog.setAttribute("aria-labelledby", "pet-lifecycle-title");
  dialog.firstElementChild!.innerHTML = `<header>
    <div><p>${deskCopy("lifecycleTitle")}</p><h2 id="pet-lifecycle-title" data-i18n-ignore></h2><div data-pet-lifecycle-meta></div></div>
    <div class="pet-lifecycle-actions">
      <button type="button" data-pet-lifecycle-open>${deskCopy("lifecycleOpen")}</button>
      <button type="button" data-pet-lifecycle-refresh>${deskCopy("lifecycleRefresh")}</button>
      <button type="button" data-pet-lifecycle-close autofocus>${deskCopy("lifecycleClose")}</button>
    </div>
  </header>
  <div class="visually-hidden" role="status" data-pet-lifecycle-live></div>
  <div class="pet-lifecycle-scroll" tabindex="0" aria-labelledby="pet-lifecycle-title"></div>`;
  const title = dialog.querySelector<HTMLElement>("#pet-lifecycle-title")!;
  title.textContent = options.triggerTitle || deskCopy("lifecycleTitle");
  const meta = dialog.querySelector<HTMLElement>("[data-pet-lifecycle-meta]")!;
  const content = dialog.querySelector<HTMLElement>(".pet-lifecycle-scroll")!;
  const live = dialog.querySelector<HTMLElement>("[data-pet-lifecycle-live]")!;
  const refresh = dialog.querySelector<HTMLButtonElement>("[data-pet-lifecycle-refresh]")!;
  let controller: AbortController | null = null;
  const message = (key: PetDeskCopyKey, detail?: string) => {
    live.textContent = deskCopy(key);
    content.innerHTML = `<p>${deskCopy(key)}${detail ? ` ${deskText(detail)}` : ""}</p>`;
  };
  const read = async (): Promise<void> => {
    if (controller || !dialog.open) return;
    const requested = new AbortController();
    controller = requested;
    refresh.setAttribute("aria-disabled", "true");
    refresh.textContent = deskCopy("lifecycleRefresh");
    content.setAttribute("aria-busy", "true");
    message("lifecycleLoading");
    let timeout: ReturnType<typeof setTimeout> | undefined;
    try {
      const [lifecycle, renderer] = await Promise.race([
        Promise.all([options.read(requested.signal), import("./pet_lifecycle.js")]),
        new Promise<never>((_, reject) => {
          timeout = setTimeout(() => reject(new Error(deskCopy("lifecycleTimedOut"))), options.timeoutMs);
        }),
      ]);
      if (requested.signal.aborted || !dialog.open) return;
      const task = lifecycle.task;
      const html = renderer.renderTaskLifecycle(lifecycle, {...options, idleDuration: options.elapsed});
      title.textContent = [task.code, task.title].filter(Boolean).join(" · ") || deskCopy("lifecycleTitle");
      meta.innerHTML = [task.project ? deskText(task.project) : "", task.status ? deskText(options.statusLabel(task.status)) : ""].filter(Boolean).join(" · ");
      content.innerHTML = html;
      content.scrollTop = 0;
      live.textContent = deskCopy("lifecycleLoaded");
    } catch (error) {
      if (requested.signal.aborted || !dialog.open) return;
      requested.abort();
      const failure = error as {status?: number; code?: string; message?: string};
      if (failure?.status === 404) message(failure.code === "task_not_found" ? "lifecycleMissing" : "lifecycleUnavailable");
      else {
        message("lifecycleFailed", failure?.message);
        refresh.textContent = deskCopy("lifecycleRetry");
      }
    } finally {
      clearTimeout(timeout);
      if (controller === requested) controller = null;
      refresh.removeAttribute("aria-disabled");
      content.setAttribute("aria-busy", "false");
    }
  };
  refresh.addEventListener("click", () => void read());
  dialog.querySelector("[data-pet-lifecycle-close]")?.addEventListener("click", () => {
    controller?.abort();
    options.close();
  });
  dialog.querySelector("[data-pet-lifecycle-open]")?.addEventListener("click", options.openTask);
  dialog.addEventListener("close", () => {
    controller?.abort();
    options.returnFocus();
  }, {once: true});
  dialog.showModal();
  void read();
}
