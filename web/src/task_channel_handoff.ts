// "Continue a channel" in the create-Task dialog: hand some of an existing
// Task's channels to the new Task. A source bound to several groups names each
// one by instance and group, and nothing is picked until the owner picks it, so
// a handoff never guesses which group should move. The selection is checked
// again right before the Task is created; the server checks it once more
// before the Task exists, so a stale or empty pick never leaves a Task behind.
import {api} from "./api.js";
import {tr} from "./i18n.js";
import type {Task, TaskChannelRouteTarget} from "./types.js";

const GROUP = "group_digital_human";
const SHARED_CONTEXT = "这些群会共享同一个任务的工作上下文。保密范围不同请使用独立任务";

interface HandoffSources {
  tasks: Task[];
  routes: Record<string, TaskChannelRouteTarget[]>;
}

// One dialog at a time; a reopened dialog ignores answers meant for the last one.
let mountVersion = 0;
// Only the latest refresh may redraw the picks.
let refreshVersion = 0;
const loaded = new WeakMap<HTMLElement, HandoffSources>();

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
  const groups = checkedIDs(root).filter(id => targets.some(target => target.conversation_id === id && target.endpoint_kind === GROUP));
  const shared = root.querySelector<HTMLElement>("[data-handoff-shared]");
  if (shared) shared.hidden = groups.length < 2;
  const help = root.querySelector<HTMLElement>("[data-handoff-help]");
  if (help) help.hidden = !source;
}

// Names the picks a refresh dropped because their binding changed or could
// not be confirmed; an empty list hides the note.
function showDroppedPicks(root: HTMLElement, labels: string[]): void {
  const note = root.querySelector<HTMLElement>("[data-handoff-changed]");
  if (!note) return;
  note.hidden = labels.length === 0;
  note.innerHTML = labels.length ? `${escapeHTML(tr("这些渠道的绑定已变化，已取消勾选，请重新选择"))}：<span data-i18n-ignore>${escapeHTML(labels.join("、"))}</span>` : "";
}

function renderSources(root: HTMLElement, sources: HandoffSources, keepSource = ""): void {
  loaded.set(root, sources);
  const usable = sources.tasks.filter(task => (sources.routes[task.id] || []).length > 0);
  root.hidden = usable.length === 0;
  const select = sourceSelect(root);
  if (!select) return;
  const previous = keepSource || select.value;
  select.innerHTML = `<option value="">${escapeHTML(tr("不接续"))}</option>${usable.map(task => `<option value="${escapeHTML(task.id)}">${escapeHTML(sourceLabel(task))}</option>`).join("")}`;
  select.value = usable.some(task => task.id === previous) ? previous : "";
}

// Fills the placeholder once the dialog opens. Safe to call on every open.
export async function mountTaskChannelHandoff(root: HTMLElement): Promise<void> {
  const version = ++mountVersion;
  root.hidden = true;
  root.innerHTML = `<label>${escapeHTML(tr("接续渠道"))}<select data-handoff-source><option value="">${escapeHTML(tr("不接续"))}</option></select></label>
    <div class="task-handoff-targets" data-handoff-targets role="group" aria-label="${escapeHTML(tr("要转到新任务的渠道"))}" hidden></div>
    <p class="field-help" data-handoff-help hidden>${escapeHTML(tr("只转移勾选的渠道，来源任务的其他渠道不变。接续渠道需要用“创建任务”立即启动。"))}</p>
    <p class="field-help task-handoff-shared" data-handoff-shared hidden>${escapeHTML(tr(SHARED_CONTEXT))}</p>
    <p class="field-help task-handoff-changed" data-handoff-changed role="status" hidden></p>`;
  const select = sourceSelect(root)!;
  select.addEventListener("change", () => {
    // A new source starts with nothing picked from the previous one.
    showDroppedPicks(root, []);
    renderTargets(root, loaded.get(root)?.routes[select.value] || [], [], true);
  });
  root.addEventListener("change", event => {
    if (event.target instanceof HTMLInputElement && event.target.matches("[data-handoff-target]")) syncShared(root);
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
export async function taskChannelHandoffPayload(root: HTMLElement, startMode: string): Promise<Record<string, unknown>> {
  const source = sourceSelect(root)?.value || "";
  if (root.hidden || !source) return {};
  const picked = checkedIDs(root);
  if (startMode === "manual") throw new Error(tr("接续渠道需要创建后立即启动。请点“创建任务”，或把接续渠道改为“不接续”。"));
  if (!picked.length) throw new Error(tr("请勾选要转到新任务的渠道，或把接续渠道改为“不接续”。"));
  const version = mountVersion;
  const fresh = await fetchSources();
  if (version !== mountVersion || !root.isConnected) throw new Error(tr("创建任务对话框已重新打开，请重新确认接续渠道。"));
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
    throw new Error(`${tr("来源任务的渠道已变化，请重新确认要转移的渠道")}${names.length ? `：${names.join("、")}` : ""}`);
  }
  loaded.set(root, fresh);
  // The server moves only these bindings and refuses if any changed since.
  return {source_task_id: source, clone_channel: true, clone_channel_conversation_ids: picked, clone_channel_route_ids: picked.map(id => current(id)?.route_id || "")};
}

// After the server refused the handoff, show the source's current channels.
// A pick stays only when its source Task, group and binding are all unchanged;
// a group that left, was bound again or cannot be confirmed is unpicked and
// named, so it is never handed over on a binding the owner did not pick.
export async function refreshTaskChannelHandoff(root: HTMLElement): Promise<void> {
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
