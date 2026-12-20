// "Continue a channel" in the create-Task dialog: hand some of an existing
// Task's channels to the new Task. A source bound to several groups names each
// one by instance and group, and nothing is picked until the owner picks it, so
// a handoff never guesses which group should move. The selection is checked
// again right before the Task is created; the server checks it once more
// before the Task exists, so a stale or empty pick never leaves a Task behind.
import {api} from "./api.js";
import {currentLocale, tr} from "./i18n.js";
import type {Task, TaskChannelRouteTarget} from "./types.js";

// Words only this lazy module shows live here rather than in the shared
// dictionary, which every page loads on first paint. Shared words use tr().
const ENGLISH: Record<string, string> = {
  "这些渠道的绑定已变化，已取消勾选，请重新选择": "These channels' bindings changed and they were unchecked; pick them again",
  "不接续": "Don't continue",
  "接续渠道": "Continue channels from",
  "要转到新任务的渠道": "Channels to move to the new Task",
  "只转移勾选的渠道，来源任务的其他渠道不变。接续渠道需要选择“创建并启动”。": "Only the checked channels move; the source Task keeps its other channels. Continuing channels needs \"Create and start\" to start right away.",
  "接续渠道需要创建后立即启动。请点“创建并启动”，或把接续渠道改为“不接续”。": "Continuing channels needs the Task to start right away. Click \"Create and start\", or set Continue channels from to \"Don't continue\".",
  "请勾选要转到新任务的渠道，或把接续渠道改为“不接续”。": "Check the channels to move to the new Task, or set Continue channels from to \"Don't continue\".",
  "创建任务对话框已重新打开，请重新确认接续渠道。": "The create dialog was reopened; confirm the channels to continue again.",
  "上次创建的结果还不确定，任务可能已经建好并转走了这些渠道，请先在任务列表中查看": "The last create's result is not known yet; the Task may already exist and have taken these channels. Check the task list first",
  "来源任务的渠道已变化，请重新确认要转移的渠道": "The source Task's channels changed; confirm the channels to move again",
  "任务已创建，但渠道未转移": "Task created, but its channels were not moved",
  "任务已创建，但硬件配置未复制": "Task created, but its hardware settings were not copied",
  "任务已创建，但有设置没有复制": "Task created, but some settings were not copied",
};

// What the server reports in clone_warnings after the Task exists, one
// prefix per part it could not copy (the guide's replay reports an
// unfinished handoff the same way). The part is named for what it is; a
// prefix that says more than the heading stays in the detail.
const CHANNELS = "任务已创建，但渠道未转移";
const NOT_COPIED: [prefix: string, heading: string, keep?: boolean][] = [
  ["渠道配置复制失败：", CHANNELS],
  ["渠道交接没有完成：", CHANNELS],
  ["这个任务现在没有任何渠道绑定：", CHANNELS, true],
  ["硬件配置复制失败：", "任务已创建，但硬件配置未复制"],
];
// Known channel details, said in the page's language. The Task exists by
// then, so a detail asking to pick again (as before a create) is said
// without that: the way on is the new Task, not another create. Only a whole
// known detail is said again, or one of GROUPS_NAMED followed by the
// channels it names, which are kept as sent. Any other detail (hardware, unknown, or
// a channel one that only starts like a known one) is kept as sent.
const CHANGED: [zh: string, en: string] = ["交接期间渠道绑定已变化，没有转移任何渠道", "the channel bindings changed during the handoff; no channel was moved"];
const SOURCE_CHANGED: [zh: string, en: string] = ["来源任务的渠道绑定已变化，没有转移任何渠道", "the source Task's channel bindings changed; no channel was moved"];
const PICKS_MISSING: [zh: string, en: string] = ["所选的部分渠道不在这个任务上，重试不会再次转移", "some picked channels are not on this Task, and a retry does not move them"];
const NONE_HELD: [zh: string, en: string] = ["这个任务现在没有任何渠道绑定：如果来源任务当时绑定了渠道，交接没有完成；重试不会再次转移", "this Task holds no channel now: if the source Task held channels then, the handoff did not finish, and a retry does not move them"];
const DETAILS: Record<string, [zh: string, en: string]> = {
  "渠道服务不可用": ["渠道服务不可用", "the channel service is unavailable"],
  "交接期间渠道绑定已变化，没有转移任何渠道": CHANGED,
  "交接期间渠道绑定已变化，没有转移任何渠道，请重新选择": CHANGED,
  "来源任务的渠道绑定已变化，没有转移任何渠道，请重新选择": SOURCE_CHANGED,
  "所选渠道与绑定不对应，请重新选择要转移的渠道": ["所选渠道与绑定不对应，没有转移任何渠道", "the picked channels did not match their bindings; no channel was moved"],
  "task is not eligible for a primary channel": ["新任务不能接收渠道", "the new Task cannot take channels"],
  "channel destination is not available": ["渠道目标不可用", "the channel destination is not available"],
  "channel destination is not eligible for this task": ["渠道目标不适用于这个任务", "the channel destination is not eligible for this Task"],
  "所选的部分渠道不在这个任务上，重试不会再次转移": PICKS_MISSING,
  "这个任务现在没有任何渠道绑定：如果来源任务当时绑定了渠道，交接没有完成；重试不会再次转移": NONE_HELD,
  // An older server said "群" for what may also be the private chat, and
  // once said the binding change with the pre-create request to pick again.
  "交接期间群绑定已变化，没有转移任何群": CHANGED,
  "交接期间群绑定已变化，没有转移任何群，请重新选择": CHANGED,
  "来源任务的渠道绑定已变化，没有转移任何群，请重新选择": SOURCE_CHANGED,
  "所选的部分群不在这个任务上，重试不会再次转移": PICKS_MISSING,
  "这个任务现在没有任何渠道绑定：如果来源任务当时绑定了群，交接没有完成；重试不会再次转移": NONE_HELD,
};

// Route refusals that name their channels after "：" (ChannelRouteError),
// from this server and an older one.
const GROUPS_NAMED = [
  "交接期间渠道绑定已变化，没有转移任何渠道", "交接期间渠道绑定已变化，没有转移任何渠道，请重新选择", "来源任务的渠道绑定已变化，没有转移任何渠道，请重新选择",
  "交接期间群绑定已变化，没有转移任何群", "交接期间群绑定已变化，没有转移任何群，请重新选择", "来源任务的渠道绑定已变化，没有转移任何群，请重新选择",
];

export function cloneWarningsText(warnings: string[]): string {
  const en = currentLocale() === "en-US";
  const parts = new Map<string, string[]>();
  for (const warning of warnings) {
    const [prefix, heading, keep] = NOT_COPIED.find(([prefix]) => warning.startsWith(prefix)) || ["", "任务已创建，但有设置没有复制"];
    let detail = keep ? warning : warning.slice(prefix.length);
    const known = heading !== CHANNELS ? "" : Object.hasOwn(DETAILS, detail) ? detail : GROUPS_NAMED.find(text => detail.startsWith(text + "："));
    if (known) detail = DETAILS[known][en ? 1 : 0] + (detail.length > known.length ? (en ? ": " : "：") + detail.slice(known.length + 1) : "");
    parts.set(heading, [...(parts.get(heading) || []), detail]);
  }
  return [...parts].map(([heading, details]) => say(heading) + (en ? ": " : "：") + details.join(en ? "; " : "；")).join(en ? "; " : "；");
}

function say(text: string): string {
  return currentLocale() === "en-US" ? ENGLISH[text] ?? text : text;
}

const GROUP = "group_digital_human";
const SHARED_CONTEXT = "同一任务的私聊和各群共享工作上下文：回复只发回来源会话，但不保证内容互不可见。保密范围不同请使用独立任务";

interface HandoffSources {
  tasks: Task[];
  routes: Record<string, TaskChannelRouteTarget[]>;
}

// One dialog at a time; a reopened dialog ignores answers meant for the last one.
let mountVersion = 0;
// Only the latest refresh may redraw the picks.
let refreshVersion = 0;
const loaded = new WeakMap<HTMLElement, HandoffSources>();

// A setup-guide create (it carries onboarding_operation_id) whose answer never
// came: the server may already have moved the picked groups, so they can be
// missing from the source now. Sending the same form again with the same
// operation repeats exactly the handoff it carried, and the server answers it
// as that operation. Kept in memory for this opening of the dialog only, and
// dropped as soon as the owner changes the source or a pick, or any answer
// settles the operation (made, refused or done).
interface PendingHandoff {
  operation: string;
  version: number;
  source: string;
  picks: string;
  payload: Record<string, unknown>;
}
const pendingHandoffs = new WeakMap<HTMLElement, PendingHandoff>();
// What each returned payload was built from (also an empty one), to hold it
// after the request or tell a late answer for an earlier opening apart.
const sentHandoffs = new WeakMap<object, {root: HTMLElement; version: number; source: string; picks: string}>();
// Guide operations whose create may have happened, for a hint on a stale pick.
const uncertainOperations = new Set<string>();

function pickKey(ids: string[]): string {
  return [...ids].sort().join("\u0000");
}

function escapeHTML(value: unknown): string {
  return String(value ?? "").replace(/[&<>"']/g, char => ({"&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;"})[char] || char);
}

export function handoffTargetLabel(target: TaskChannelRouteTarget): string {
  const kind = target.endpoint_kind === GROUP ? tr("群聊") : tr("私聊");
  const name = target.display_name || (target.endpoint_kind === GROUP ? tr("未命名群聊") : tr("Owner 私聊"));
  return `${target.instance_name} · ${kind} · ${name}`;
}

function sourceLabel(task: Task): string {
  return [task.code, task.title].filter(Boolean).join(" · ");
}

async function fetchSources(): Promise<HandoffSources> {
  const result = await api.taskCloneSources();
  return {tasks: result.tasks || [], routes: result.channel_routes || {}};
}

function sourceSelect(root: HTMLElement): HTMLSelectElement | null {
  return root.querySelector<HTMLSelectElement>("[data-handoff-source]");
}

function checkedIDs(root: HTMLElement): string[] {
  return [...root.querySelectorAll<HTMLInputElement>("[data-handoff-target]:checked")].map(input => input.value);
}

// Groups with the same instance and name get the end of their conversation ID,
// which stays the same for that group, so the owner can tell them apart.
export function handoffTargetLabels(targets: TaskChannelRouteTarget[]): string[] {
  const labels = targets.map(handoffTargetLabel);
  return labels.map((label, index) => labels.indexOf(label) !== labels.lastIndexOf(label) ? `${label} · #${targets[index].conversation_id.slice(-6)}` : label);
}

// pickSingle is set only when the owner has just chosen the source: a source
// with one channel is the old one-click handoff and starts picked. A redraw
// after a refresh never picks for the owner, even when one channel is left.
function renderTargets(root: HTMLElement, targets: TaskChannelRouteTarget[], checked: string[], pickSingle = false): void {
  const list = root.querySelector<HTMLElement>("[data-handoff-targets]");
  if (!list) return;
  const picked = new Set(pickSingle && targets.length === 1 && !checked.length ? [targets[0].conversation_id] : checked);
  const labels = handoffTargetLabels(targets);
  list.innerHTML = targets.map((target, index) => `<label class="task-handoff-target"><input type="checkbox" data-handoff-target value="${escapeHTML(target.conversation_id)}" ${picked.has(target.conversation_id) ? "checked" : ""}><span data-i18n-ignore>${escapeHTML(labels[index])}</span></label>`).join("");
  list.hidden = targets.length === 0;
  syncShared(root);
}

function syncShared(root: HTMLElement): void {
  const sources = loaded.get(root);
  const source = sourceSelect(root)?.value || "";
  const targets = sources?.routes[source] || [];
  // A private chat and groups handed over together share the new Task's
  // context just like several groups do.
  const picked = checkedIDs(root).filter(id => targets.some(target => target.conversation_id === id));
  const shared = root.querySelector<HTMLElement>("[data-handoff-shared]");
  if (shared) shared.hidden = picked.length < 2;
  const help = root.querySelector<HTMLElement>("[data-handoff-help]");
  if (help) help.hidden = !source;
}

// Names the picks a refresh dropped because their binding changed or could
// not be confirmed; an empty list hides the note.
function showDroppedPicks(root: HTMLElement, labels: string[]): void {
  const note = root.querySelector<HTMLElement>("[data-handoff-changed]");
  if (!note) return;
  note.hidden = labels.length === 0;
  note.innerHTML = labels.length ? `${escapeHTML(say("这些渠道的绑定已变化，已取消勾选，请重新选择"))}：<span data-i18n-ignore>${escapeHTML(labels.join("、"))}</span>` : "";
}

function renderSources(root: HTMLElement, sources: HandoffSources, keepSource = ""): void {
  loaded.set(root, sources);
  const usable = sources.tasks.filter(task => (sources.routes[task.id] || []).length > 0);
  root.hidden = usable.length === 0;
  const select = sourceSelect(root);
  if (!select) return;
  const previous = keepSource || select.value;
  select.innerHTML = `<option value="">${escapeHTML(say("不接续"))}</option>${usable.map(task => `<option value="${escapeHTML(task.id)}">${escapeHTML(sourceLabel(task))}</option>`).join("")}`;
  select.value = usable.some(task => task.id === previous) ? previous : "";
}

// Fills the placeholder once the dialog opens. Safe to call on every open.
export async function mountTaskChannelHandoff(root: HTMLElement): Promise<void> {
  const version = ++mountVersion;
  pendingHandoffs.delete(root);
  root.hidden = true;
  root.innerHTML = `<label>${escapeHTML(say("接续渠道"))}<select data-handoff-source><option value="">${escapeHTML(say("不接续"))}</option></select></label>
    <div class="task-handoff-targets" data-handoff-targets role="group" aria-label="${escapeHTML(say("要转到新任务的渠道"))}" hidden></div>
    <p class="field-help" data-handoff-help hidden>${escapeHTML(say("只转移勾选的渠道，来源任务的其他渠道不变。接续渠道需要选择“创建并启动”。"))}</p>
    <p class="field-help task-handoff-shared" data-handoff-shared hidden>${escapeHTML(tr(SHARED_CONTEXT))}</p>
    <p class="field-help task-handoff-changed" data-handoff-changed role="status" hidden></p>`;
  const select = sourceSelect(root)!;
  select.addEventListener("change", () => {
    pendingHandoffs.delete(root);
    // A new source starts with nothing picked from the previous one.
    showDroppedPicks(root, []);
    renderTargets(root, loaded.get(root)?.routes[select.value] || [], [], true);
  });
  root.addEventListener("change", event => {
    if (event.target instanceof HTMLInputElement && event.target.matches("[data-handoff-target]")) {
      pendingHandoffs.delete(root);
      syncShared(root);
    }
  });
  let sources: HandoffSources;
  try {
    sources = await fetchSources();
  } catch {
    return;
  }
  if (version !== mountVersion || !root.isConnected) return;
  renderSources(root, sources);
}

// The fields to add to the create request, or none when no channel continues.
// Throws a message for the dialog when the pick is empty, needs a started Task
// or no longer matches the source's bindings; nothing has been created then.
// operation is the setup guide's onboarding_operation_id ("" for ordinary
// creates): the same form sent again for a guide create whose answer was lost
// repeats the handoff it carried instead of checking it against a source the
// first attempt may already have changed.
export async function taskChannelHandoffPayload(root: HTMLElement, startMode: string, operation = ""): Promise<Record<string, unknown>> {
  const source = sourceSelect(root)?.value || "";
  if (root.hidden || !source) {
    const none = {};
    sentHandoffs.set(none, {root, version: mountVersion, source: "", picks: ""});
    return none;
  }
  const picked = checkedIDs(root);
  if (startMode === "manual") throw new Error(say("接续渠道需要创建后立即启动。请点“创建并启动”，或把接续渠道改为“不接续”。"));
  if (!picked.length) throw new Error(say("请勾选要转到新任务的渠道，或把接续渠道改为“不接续”。"));
  const version = mountVersion;
  const pending = pendingHandoffs.get(root);
  if (operation && pending && pending.operation === operation && pending.version === version && pending.source === source && pending.picks === pickKey(picked)) {
    const repeat = {...pending.payload};
    sentHandoffs.set(repeat, {root, version, source, picks: pending.picks});
    return repeat;
  }
  const fresh = await fetchSources();
  if (version !== mountVersion || !root.isConnected) throw new Error(say("创建任务对话框已重新打开，请重新确认接续渠道。"));
  const before = loaded.get(root)?.routes[source] || [];
  const now = fresh.routes[source] || [];
  // A group counts as changed when it left the source, and also when it was
  // bound to the source again: the binding the owner picked is gone.
  const seen = (id: string) => before.find(target => target.conversation_id === id)?.route_id || "";
  const current = (id: string) => now.find(target => target.conversation_id === id && (!seen(id) || target.route_id === seen(id)));
  const gone = picked.filter(id => !current(id));
  if (gone.length || !fresh.tasks.some(task => task.id === source)) {
    const beforeLabels = handoffTargetLabels(before);
    const names = gone.map(id => beforeLabels[before.findIndex(target => target.conversation_id === id)]).filter(Boolean);
    renderSources(root, fresh, source);
    renderTargets(root, fresh.routes[sourceSelect(root)?.value || ""] || [], picked.filter(id => !gone.includes(id)));
    // A guide create that may already have happened could have moved them.
    const maybeMade = operation && uncertainOperations.has(operation) ? `${say("上次创建的结果还不确定，任务可能已经建好并转走了这些渠道，请先在任务列表中查看")}。` : "";
    throw new Error(`${maybeMade}${say("来源任务的渠道已变化，请重新确认要转移的渠道")}${names.length ? `：${names.join("、")}` : ""}`);
  }
  loaded.set(root, fresh);
  // The server moves only these bindings and refuses if any changed since.
  const payload = {source_task_id: source, clone_channel: true, clone_channel_conversation_ids: picked, clone_channel_route_ids: picked.map(id => current(id)?.route_id || "")};
  sentHandoffs.set(payload, {root, version, source, picks: pickKey(picked)});
  return payload;
}

// After a guide create's answer was lost (or the server could not say), keeps
// the handoff it carried for a retry of the same operation, as long as the
// dialog that sent it is still the open one and its picks are unchanged.
// Reports whether it was kept; the picks on screen are left as they were.
export function holdTaskChannelHandoff(root: HTMLElement, operation: string, payload: Record<string, unknown>): boolean {
  const sent = sentHandoffs.get(payload);
  if (!operation || !sent || sent.root !== root || sent.version !== mountVersion || !root.isConnected) return false;
  uncertainOperations.add(operation);
  if ((sourceSelect(root)?.value || "") !== sent.source || pickKey(checkedIDs(root)) !== sent.picks) return false;
  pendingHandoffs.set(root, {operation, version: sent.version, source: sent.source, picks: sent.picks, payload: {...payload}});
  return true;
}

// The create that sent payload got a sure answer (made, refused or done):
// the operation is settled, so nothing is kept to repeat it and a later stale
// pick no longer says it may have been created. Runs before anything awaits.
// An answer for an earlier opening of the dialog changes nothing; reports
// whether the answer belongs to the open one.
export function settleTaskChannelHandoff(root: HTMLElement, operation: string, payload: Record<string, unknown>): boolean {
  const sent = sentHandoffs.get(payload);
  if (!sent) return true;
  if (sent.root !== root || sent.version !== mountVersion) return false;
  if (operation) {
    if (pendingHandoffs.get(root)?.operation === operation) pendingHandoffs.delete(root);
    uncertainOperations.delete(operation);
  }
  return true;
}

// After the server refused the handoff, show the source's current channels.
// A pick stays only when its source Task, group and binding are all unchanged;
// a group that left, was bound again or cannot be confirmed is unpicked and
// named, so it is never handed over on a binding the owner did not pick.
export async function refreshTaskChannelHandoff(root: HTMLElement): Promise<void> {
  // Whatever this shows, the next submit checks the source again.
  pendingHandoffs.delete(root);
  const version = mountVersion;
  const refresh = ++refreshVersion;
  const source = sourceSelect(root)?.value || "";
  const before = loaded.get(root)?.routes[source] || [];
  const labels = handoffTargetLabels(before);
  const picks = checkedIDs(root).map(id => {
    const index = before.findIndex(target => target.conversation_id === id);
    return {id, routeID: before[index]?.route_id || "", label: labels[index] || ""};
  });
  const shown = () => `${sourceSelect(root)?.value || ""}\u0000${checkedIDs(root).join("\u0000")}`;
  const started = shown();
  const fresh = await fetchSources().catch(() => null);
  if (!fresh || version !== mountVersion || refresh !== refreshVersion || !root.isConnected) return;
  // The owner changed the source or the picks while this loaded: their choice
  // stands, and the next submit checks it against the server again.
  if (shown() !== started) return;
  renderSources(root, fresh, source);
  const current = sourceSelect(root)?.value || "";
  const now = current === source ? fresh.routes[source] || [] : [];
  const kept = picks.filter(pick => pick.routeID && now.some(target => target.conversation_id === pick.id && target.route_id === pick.routeID));
  renderTargets(root, fresh.routes[current] || [], kept.map(pick => pick.id));
  showDroppedPicks(root, picks.filter(pick => !kept.includes(pick)).map(pick => pick.label || pick.id));
}
