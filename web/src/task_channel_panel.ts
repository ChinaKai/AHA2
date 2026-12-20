// Task detail channel panel. A Task can be bound to one Owner private chat and
// several registered group chats (same or different channel instances) at
// once. The panel lists the bound conversations, adds one with the takeover /
// private-chat replacement / shared-context confirmations the server enforces,
// and manages contacts, members and topics for one selected group at a time.
// It is loaded on first use so it stays out of the first-screen bundle.
import {api} from "./api.js";
import {formatDateTime} from "./date_time.js";
import {t, tr} from "./i18n.js";
import {icon} from "./icons.js";
import type {ChannelContact, ChannelDestination, ChannelGroupMember, ChannelTaskRoute, TaskChannelRouteTarget, TaskChannelRouteView, TaskChannelTopic} from "./types.js";

export interface TaskChannelPanelData {
  destinations: ChannelDestination[];
  route?: ChannelTaskRoute | null;
  routes?: TaskChannelRouteView[];
  selected_conversation_id?: string;
  // Set when the selected group's contacts, members or topics cannot be read
  // (instance disabled, group archived); the route list stays usable.
  details_unavailable?: string;
  shared_context_notice?: string;
  contacts: ChannelContact[];
  members: ChannelGroupMember[];
  topics: TaskChannelTopic[];
}

export interface TaskChannelPanelView {
  taskID: string;
  loading: boolean;
  result: TaskChannelPanelData | null;
  memberQuery: string;
  approvalsHTML: string;
}

export interface TaskChannelPanelActions {
  // reload re-reads the panel for the given group ("" keeps the current one).
  reload: (conversationID?: string) => Promise<void>;
  select: (conversationID: string) => void;
  // The group the open panel shows now, so a slow add does not move the
  // panel away from a group picked while it was in flight.
  selected?: () => string;
  setMemberQuery: (value: string) => void;
  notify: (type: "error" | "notice", message: string) => void;
  runWithFeedback: (button: HTMLElement | null, label: string, action: () => Promise<void>, onError?: (message: string) => void) => Promise<void>;
  confirm: (message: string) => boolean;
}

const GROUP = "group_digital_human";
export const SHARED_CONTEXT_NOTICE = "同一任务的私聊和各群共享工作上下文：回复只发回来源会话，但不保证内容互不可见。保密范围不同请使用独立任务";

function escapeHTML(value: unknown): string {
  return String(value ?? "")
    .replaceAll("&", "&amp;").replaceAll("<", "&lt;").replaceAll(">", "&gt;")
    .replaceAll('"', "&quot;").replaceAll("'", "&#039;");
}

function conversationName(kind: string, name: string): string {
  return name || (kind === GROUP ? "未命名群聊" : "Owner 私聊");
}

// Instance plus conversation: two groups can share a name, so the instance and
// the position in the list are what tell them apart.
export function channelRouteLabel(item: {instance_name?: string; endpoint_kind?: string; display_name?: string}): string {
  const kind = item.endpoint_kind === GROUP ? "群聊" : "私聊";
  return `${item.instance_name || ""} · ${kind} · ${conversationName(item.endpoint_kind || "", item.display_name || "")}`;
}

type LabelledConversation = {conversation_id: string; instance_name?: string; endpoint_kind?: string; display_name?: string};

// Groups with the same instance and name get the tail of their conversation
// id (the tag the create-Task handoff and outreach cards show), so the Owner
// can tell which one a row, an option or a confirmation means.
export function sameNameTags(items: LabelledConversation[]): Map<string, string> {
  const ids = new Map<string, Set<string>>();
  for (const item of items) {
    const label = channelRouteLabel(item);
    if (!ids.has(label)) ids.set(label, new Set());
    ids.get(label)!.add(item.conversation_id);
  }
  const tags = new Map<string, string>();
  for (const item of items) {
    if ((ids.get(channelRouteLabel(item))?.size || 0) > 1) tags.set(item.conversation_id, `#${item.conversation_id.slice(-6)}`);
  }
  return tags;
}

function taggedLabel(item: LabelledConversation, tags: Map<string, string>): string {
  const tag = tags.get(item.conversation_id);
  return channelRouteLabel(item) + (tag ? ` · ${tag}` : "");
}

function tagHTML(conversationID: string, tags: Map<string, string>): string {
  const tag = tags.get(conversationID);
  return tag ? ` <span class="task-channel-tag" data-i18n-ignore>${escapeHTML(tag)}</span>` : "";
}

export function boundRoutes(result: TaskChannelPanelData | null): TaskChannelRouteView[] {
  if (!result) return [];
  if (result.routes) return result.routes;
  // Older servers return a single route.
  const route = result.route;
  if (!route) return [];
  const destination = result.destinations.find(item => item.conversation_id === route.conversation_id);
  return [{
    ...route, instance_name: destination?.instance_name || "", provider_key: destination?.provider_key || "",
    endpoint_kind: destination?.endpoint_kind || "", display_name: destination?.display_name || "",
    status: destination?.status || "unavailable", contact_count: result.contacts?.length || 0, topic_count: result.topics?.length || 0,
  }];
}

export function selectedRoute(result: TaskChannelPanelData | null): TaskChannelRouteView | undefined {
  const routes = boundRoutes(result);
  return routes.find(route => route.conversation_id === result?.selected_conversation_id) || routes[0];
}

function memberSourceLabel(member: ChannelGroupMember): string {
  if (member.is_self) return "当前渠道机器人";
  if (member.is_bot) return "渠道已观察机器人";
  return member.source === "provider" ? "群成员" : "已观察成员";
}

function memberMatches(member: ChannelGroupMember, query: string): boolean {
  return !query || member.display_name.toLocaleLowerCase().includes(query);
}

function topicsHTML(topics: TaskChannelTopic[], emptyText = "这个 Task 暂未参与群聊话题。"): string {
  const rows = topics.map(topic => {
    const summary = topic.summary
      ? [topic.sender_name, topic.summary].filter(Boolean).join(" · ")
      : `${tr("话题")} ${topic.thread_id.slice(-12)}`;
    return `<li class="task-channel-topic">
      <strong data-i18n-ignore>${escapeHTML(summary)}</strong>
      <code>${escapeHTML(topic.thread_id)}</code>
      <div class="task-channel-topic-meta">
        <time datetime="${escapeHTML(topic.last_activity_at)}" title="${escapeHTML(tr("最后活动"))}">${escapeHTML(formatDateTime(topic.last_activity_at, "minute"))}</time>
        <span>${escapeHTML(tr("入站"))} ${topic.inbound_count} · ${escapeHTML(tr("出站"))} ${topic.outbound_count}</span>
      </div>
    </li>`;
  }).join("");
  return `<section class="task-channel-topics" aria-labelledby="task-channel-topics-title">
    <h3 id="task-channel-topics-title">${tr("参与的话题")}</h3>
    ${rows ? `<ul class="task-channel-topic-list" tabindex="0" aria-labelledby="task-channel-topics-title">${rows}</ul>`
      : `<p class="task-channel-topics-empty">${tr(emptyText)}</p>`}
  </section>`;
}

function routeListHTML(routes: TaskChannelRouteView[], selected: TaskChannelRouteView | undefined, tags: Map<string, string>): string {
  if (!routes.length) {
    return `<section class="task-channel-bound"><p class="task-channel-bound-empty">${tr("还没有绑定渠道。在下方添加已登记的群聊或 Owner 私聊；一个 Task 可以同时绑定一个 Owner 私聊和多个群聊。")}</p></section>`;
  }
  const rows = routes.map(route => {
    const current = route.conversation_id === selected?.conversation_id;
    const unavailable = route.status === "unavailable";
    const kind = tr(route.endpoint_kind === GROUP ? "群聊" : "私聊");
    const counts = route.endpoint_kind === GROUP ? ` · ${tr("话题")} ${route.topic_count} · ${tr("联调人")} ${route.contact_count}` : "";
    return `<li class="task-channel-route-item${current ? " selected" : ""}${unavailable ? " unavailable" : ""}">
      <button type="button" class="task-channel-route-pick" data-task-channel-select="${escapeHTML(route.conversation_id)}" aria-pressed="${current}">
        <strong data-i18n-ignore>${escapeHTML(conversationName(route.endpoint_kind, route.display_name))}${tagHTML(route.conversation_id, tags)}</strong>
        <small data-i18n-ignore>${escapeHTML(route.instance_name)} · ${kind} · ${tr(unavailable ? "不可用" : "已连接")}${counts}</small>
        ${unavailable ? "" : `<small>${t(route.endpoint_kind === GROUP ? "channel.groupInfo" : "channel.dmInfo")}</small>`}
        ${route.quota_limited ? `<small class="channel-limit">${t(route.endpoint_kind === GROUP ? "channel.limit" : "channel.limitDM")}</small>` : ""}
      </button>
      <button type="button" class="danger-quiet task-channel-route-unbind" data-task-channel-unbind="${escapeHTML(route.id)}" data-task-channel-label="${escapeHTML(taggedLabel(route, tags))}">解绑</button>
    </li>`;
  }).join("");
  return `<section class="task-channel-bound" aria-labelledby="task-channel-bound-title">
    <h3 id="task-channel-bound-title">${tr("已绑定渠道")} <small>${routes.length}</small></h3>
    <ul class="task-channel-route-list">${rows}</ul>
  </section>`;
}

function addFormHTML(view: TaskChannelPanelView, routes: TaskChannelRouteView[], tags: Map<string, string>): string {
  const result = view.result!;
  const bound = new Set(routes.map(route => route.conversation_id));
  const options = result.destinations.filter(item => !bound.has(item.conversation_id)).map(item => {
    const occupied = Boolean(item.target_task_id && item.target_task_id !== view.taskID);
    const suffix = occupied ? ` · 将从 ${item.target_task_code || item.target_task_name || "其他 Task"} 接管` : "";
    return `<option value="${escapeHTML(item.conversation_id)}">${escapeHTML(taggedLabel(item, tags) + suffix)}</option>`;
  }).join("");
  return `<form id="task-channel-route-form" class="task-channel-switcher">
    <label>添加渠道<select name="conversation_id" required><option value="" selected disabled>${options ? t("channel.chooseTarget") : tr("暂无可添加的渠道")}</option>${options}</select></label>
    <button type="submit" class="primary" disabled>${icon("link")}<span>${t("channel.add")}</span></button>
    <p class="task-channel-transfer-note" data-transfer-note role="status" hidden>${t("channel.transferHint")}</p>
    ${routes.length ? `<p class="task-channel-shared-note">${escapeHTML(result.shared_context_notice || SHARED_CONTEXT_NOTICE)}</p>` : ""}
  </form>`;
}

// Unsaved contact edits survive re-renders (live refresh, member sync, another
// panel reload) for the same Task, group and route. A draft is keyed by Task
// and conversation and pinned to the route it was made under, so switching
// groups never shows another group's picks, and an unbind, rebind or takeover
// in the meantime discards it instead of carrying it to the new binding.
export interface ContactDraft {
  routeID: string;
  label: string;
  // identity_link_id -> [role, display name at the time of the edit]
  contacts: Map<string, [string, string]>;
  version: number;
}
const contactDrafts = new Map<string, ContactDraft>();
// Bumped whenever a draft is dropped. The page restores edited controls by key
// after a redraw; keying the contact controls by route and epoch keeps a
// discarded, saved or rebound group from getting the old edits back.
const draftEpochs = new Map<string, number>();
// Draft versions count up across every group and are never reused, so a save
// that finishes late can only clear the exact draft it sent, not a draft made
// after that one was discarded, saved or dropped by a rebind.
let lastDraftVersion = 0;
let contactDraftTaskID = "";
let discardedDraftLabels: string[] = [];

function draftKey(taskID: string, conversationID: string): string {
  return `${taskID}\u0000${conversationID}`;
}

function forgetDraft(key: string): void {
  contactDrafts.delete(key);
  draftEpochs.set(key, (draftEpochs.get(key) || 0) + 1);
}

// Only the open Task's drafts are kept; another Task's edits never come back
// after the panel moved on.
function useDraftTask(taskID: string): void {
  if (contactDraftTaskID === taskID) return;
  for (const key of contactDrafts.keys()) forgetDraft(key);
  discardedDraftLabels = [];
  contactDraftTaskID = taskID;
}

export function contactDraftFor(taskID: string, route: TaskChannelRouteView): ContactDraft | undefined {
  useDraftTask(taskID);
  const key = draftKey(taskID, route.conversation_id);
  const draft = contactDrafts.get(key);
  if (draft && draft.routeID !== route.id) {
    forgetDraft(key);
    discardedDraftLabels.push(draft.label);
    return undefined;
  }
  return draft;
}

// Drafts for conversations no longer bound are dropped with a notice, so a
// later rebind of the same group starts from the server's contacts.
function pruneDrafts(taskID: string, routes: TaskChannelRouteView[]): void {
  useDraftTask(taskID);
  for (const [key, draft] of contactDrafts) {
    if (!routes.some(route => draftKey(taskID, route.conversation_id) === key && route.id === draft.routeID)) {
      forgetDraft(key);
      discardedDraftLabels.push(draft.label);
    }
  }
}

// Records a draft for one group. Exported so the rendering rules can be tested
// without a DOM form.
export function storeContactDraft(taskID: string, conversationID: string, routeID: string, label: string, contacts: Map<string, [string, string]>): ContactDraft {
  useDraftTask(taskID);
  const key = draftKey(taskID, conversationID);
  const draft = {routeID, label, contacts, version: ++lastDraftVersion};
  contactDrafts.set(key, draft);
  return draft;
}

function captureDraft(taskID: string, conversationID: string, routeID: string, form: HTMLFormElement): ContactDraft {
  const contacts = new Map<string, [string, string]>();
  form.querySelectorAll<HTMLInputElement>('input[name="contact_id"]:checked').forEach(input => {
    const role = form.querySelector<HTMLInputElement>(`input[name="role_${CSS.escape(input.value)}"]`);
    contacts.set(input.value, [role?.value.trim() || "", input.dataset.memberName || input.value]);
  });
  return storeContactDraft(taskID, conversationID, routeID, form.dataset.routeLabel || "", contacts);
}

function dropDraft(taskID: string, conversationID: string): void {
  forgetDraft(draftKey(taskID, conversationID));
}

// A finished save clears its draft only when that exact draft, on the binding
// the save was sent for, is still the current one. Edits made meanwhile, or a
// draft for a newer binding of the group, stay. Exported for tests.
export function finishContactSave(taskID: string, conversationID: string, routeID: string, version: number): void {
  const key = draftKey(taskID, conversationID);
  const draft = contactDrafts.get(key);
  if (draft && draft.version === version && draft.routeID === routeID) forgetDraft(key);
}

function draftPendingHTML(): string {
  return `<p class="task-channel-draft-note" role="status" data-draft-pending><span>${escapeHTML(tr("有未保存的联调人修改"))}</span><button type="button" id="task-channel-discard-draft" class="task-channel-member-action">${escapeHTML(tr("放弃修改"))}</button></p>`;
}

function groupDetailHTML(view: TaskChannelPanelView, route: TaskChannelRouteView, tags: Map<string, string>): string {
  const result = view.result!;
  const draft = contactDraftFor(view.taskID, route);
  const selected = new Map<string, {collaboration_role?: string}>(draft
    ? [...draft.contacts].map(([id, [role]]) => [id, {collaboration_role: role}])
    : result.contacts.map(contact => [contact.identity_link_id, contact]));
  const memberIDs = new Set(result.members.map(member => member.identity_link_id));
  const missing = draft ? [...draft.contacts].filter(([id]) => !memberIDs.has(id)).map(([, [, name]]) => name) : [];
  const selectedCount = result.members.filter(member => selected.has(member.identity_link_id)).length;
  const uiScope = `${route.id}:${draftEpochs.get(draftKey(view.taskID, route.conversation_id)) || 0}`;
  const query = view.memberQuery.trim().toLocaleLowerCase();
  const memberRows = result.members.map(member => {
    const contact = selected.get(member.identity_link_id);
    const hidden = !memberMatches(member, query);
    return `<div class="task-channel-member ${member.is_bot ? "bot" : ""} ${member.is_self ? "self" : ""}" data-member-name="${escapeHTML(member.display_name)}" ${hidden ? "hidden" : ""}>
      <label class="task-channel-member-pick">
        <input type="checkbox" name="contact_id" value="${escapeHTML(member.identity_link_id)}" data-ui-key="${escapeHTML(`contact:${uiScope}:${member.identity_link_id}`)}" data-member-name="${escapeHTML(member.display_name)}" data-member-bot="${member.is_bot}" ${member.is_self ? "disabled" : ""} ${contact ? "checked" : ""}>
        <span class="task-channel-member-text"><strong>${escapeHTML(member.display_name)}</strong><small class="task-channel-member-tag">${memberSourceLabel(member)}</small></span>
      </label>
      <label class="task-channel-member-role">
        <span class="visually-hidden">身份</span>
        <input name="role_${escapeHTML(member.identity_link_id)}" data-ui-key="${escapeHTML(`role:${uiScope}:${member.identity_link_id}`)}" list="task-channel-role-options" maxlength="40" value="${escapeHTML(contact?.collaboration_role || "")}" placeholder="APP / 云端 / 固件" aria-label="身份" ${contact ? "" : "disabled"}>
      </label>
    </div>`;
  }).join("");
  const memberEmpty = result.members.length
    ? `<div class="task-channel-member-empty empty-state" ${query ? "" : "hidden"}>没有匹配的成员</div>`
    : '<div class="empty-state">暂无成员，点击“同步群成员”读取。</div>';
  const tag = tags.get(route.conversation_id);
  return `<div class="task-channel-group-head"><div><strong data-i18n-ignore>${escapeHTML(conversationName(route.endpoint_kind, route.display_name))}${tagHTML(route.conversation_id, tags)}</strong><small>${escapeHTML(route.instance_name)} · ${result.members.length} 名已登记成员</small></div></div>
    ${route.provider_key === "feishu" ? topicsHTML(result.topics ?? []) : ""}
    <form id="task-channel-contacts-form" data-conversation-id="${escapeHTML(route.conversation_id)}" data-route-id="${escapeHTML(route.id)}" data-route-label="${escapeHTML(`${route.instance_name} · ${conversationName(route.endpoint_kind, route.display_name)}${tag ? ` · ${tag}` : ""}`)}">
      ${draft ? draftPendingHTML() : ""}
      ${missing.length ? `<p class="task-channel-draft-note warning" role="alert" data-draft-missing>${escapeHTML(tr("这些已勾选的成员已不在群成员列表中，保存时不会包含"))}：<span data-i18n-ignore>${escapeHTML(missing.join("、"))}</span></p>` : ""}
      <div class="task-channel-people">
        <section class="task-channel-members-section">
          <header><div><strong>群聊成员</strong><small>勾选加入联调 · Agent 只会看到这里的人</small></div><button type="button" id="refresh-task-channel-members">${icon("refresh")}同步群成员</button></header>
          <div class="task-channel-member-tools">
            <label class="task-channel-member-search"><span class="visually-hidden">按姓名搜索成员</span><input id="task-channel-member-search" type="search" placeholder="按姓名搜索" value="${escapeHTML(view.memberQuery)}" autocomplete="off"></label>
            <button type="button" id="task-channel-select-all" class="task-channel-member-action">全选</button>
            <button type="button" id="task-channel-clear" class="task-channel-member-action">清空</button>
            <small id="task-channel-member-count" class="task-channel-member-count" aria-live="polite">已选 ${draft ? selectedCount : result.contacts.length} / 共 ${result.members.length}</small>
          </div>
          <div class="task-channel-member-list" data-task-channel-member-list>${memberRows}${memberEmpty}</div>
        </section>
      </div>
      <datalist id="task-channel-role-options"><option value="APP"><option value="云端"><option value="固件"></datalist>
      <footer><small>群成员来自渠道同步；观察其他机器人时，请在同一条群消息里同时 @ 当前渠道机器人和目标机器人。</small><button type="submit" class="primary">${icon("save")}保存联调人</button></footer>
    </form>`;
}

export function renderTaskChannelPanel(view: TaskChannelPanelView): string {
  if (view.loading) {
    return `<div class="task-channel-tool"><div class="ctx-loading">${icon("spinner", true)}正在读取可用渠道...</div>${view.approvalsHTML}</div>`;
  }
  const result = view.result;
  if (!result) {
    return `<div class="task-channel-tool"><div class="task-channel-empty"><strong>渠道信息尚未加载</strong><button type="button" id="reload-task-channel">${icon("refresh")}重新加载</button></div>${view.approvalsHTML}</div>`;
  }
  const routes = boundRoutes(result);
  const route = selectedRoute(result);
  const tags = sameNameTags([...result.destinations, ...routes.filter(item => !result.destinations.some(destination => destination.conversation_id === item.conversation_id))]);
  pruneDrafts(view.taskID, routes);
  if (route) contactDraftFor(view.taskID, route);
  const discarded = discardedDraftLabels.splice(0);
  const discardedNote = discarded.length
    ? `<p class="task-channel-draft-note warning" role="status" data-draft-discarded>${escapeHTML(tr("绑定已变化，未保存的联调人修改已丢弃"))}：<span data-i18n-ignore>${escapeHTML(discarded.join("、"))}</span></p>`
    : "";
  let detail = "";
  if (!route) {
    detail = topicsHTML([], "连接飞书群聊后可查看参与的话题。");
  } else if (result.details_unavailable) {
    // No contacts form: a save would target a group that cannot be read. The
    // server says so explicitly; an older server's route without a status
    // keeps its form.
    detail = `<section class="task-channel-unavailable" role="status" data-channel-unavailable><strong data-i18n-ignore>${escapeHTML(conversationName(route.endpoint_kind, route.display_name))}${tagHTML(route.conversation_id, tags)}</strong><small data-i18n-ignore>${escapeHTML(route.instance_name)}</small><p>${escapeHTML(tr("这个渠道当前不可用（实例已停用或群已归档），联调人和成员暂时无法读取。可以在上方解绑它，其他渠道不受影响。"))}</p></section>`;
  } else if (route.endpoint_kind === GROUP) {
    detail = groupDetailHTML(view, route, tags);
  } else {
    detail = `<section class="task-channel-private"><span class="channel-route-icon">${icon("channel")}</span><div><strong>${escapeHTML(conversationName(route.endpoint_kind, route.display_name))}</strong><small>${escapeHTML(route.instance_name)} · 私聊</small></div></section>`;
  }
  return `<div class="task-channel-tool">${routeListHTML(routes, route, tags)}${addFormHTML(view, routes, tags)}${discardedNote}${detail}${view.approvalsHTML}</div>`;
}

function syncMemberCounts(form: HTMLFormElement): void {
  const count = form.querySelector<HTMLElement>("#task-channel-member-count");
  if (!count) return;
  // The count stays a whole-list number: filtering only hides rows and never
  // clears a selected member. Select all/clear act on the filtered rows only.
  const total = form.querySelectorAll<HTMLInputElement>('input[name="contact_id"]').length;
  const checked = form.querySelectorAll<HTMLInputElement>('input[name="contact_id"]:checked').length;
  count.textContent = `已选 ${checked} / 共 ${total}`;
}

// Filtering is purely visual so typing in the search box never re-renders the
// form and never drops an edited role or an in-flight checkbox choice.
function applyMemberFilter(form: HTMLFormElement, value: string): void {
  const query = value.trim().toLocaleLowerCase();
  let visible = 0;
  form.querySelectorAll<HTMLElement>(".task-channel-member").forEach(chip => {
    const hidden = Boolean(query) && !(chip.dataset.memberName || "").toLocaleLowerCase().includes(query);
    chip.hidden = hidden;
    if (!hidden) visible += 1;
  });
  const empty = form.querySelector<HTMLElement>(".task-channel-member-empty");
  if (empty) empty.hidden = !query || visible > 0;
}

// Unchecking a member removes their identity. The role control lives in the
// same row and stays hidden until the member is selected again; clearing and
// disabling it keeps a re-check from restoring a stale identity and keeps the
// value out of FormData for members that are not selected.
function syncContactSelection(form: HTMLFormElement): void {
  form.querySelectorAll<HTMLInputElement>('input[name="contact_id"]').forEach(input => {
    const role = form.querySelector<HTMLInputElement>(`input[name="role_${CSS.escape(input.value)}"]`);
    if (!role) return;
    role.disabled = !input.checked;
    if (!input.checked) role.value = "";
  });
  syncMemberCounts(form);
}

function targetLabels(targets: Array<{instance_name?: string; endpoint_kind?: string; display_name?: string}>): string {
  return targets.map(channelRouteLabel).join("、");
}

// The confirmations the server would otherwise refuse with 409. Each one names
// exactly what changes so nothing is released or shared silently. Only a
// second Owner private chat releases anything: the Task's current one.
export function bindConfirmations(taskID: string, destination: ChannelDestination, routes: TaskChannelRouteView[], notice: string): {messages: string[]; options: {takeover_from_task_id: string; replace_existing: boolean; replace_route_ids: string[]; shared_context_acknowledged: boolean}} {
  const group = destination.endpoint_kind === GROUP;
  const occupant = destination.target_task_id && destination.target_task_id !== taskID ? destination.target_task_id : "";
  const others = routes.filter(route => route.conversation_id !== destination.conversation_id);
  const conflicts = group ? [] : others.filter(route => route.endpoint_kind !== GROUP);
  const staying = others.filter(route => !conflicts.includes(route));
  const messages: string[] = [];
  if (occupant) {
    messages.push(`该${group ? "群" : "私聊"}当前绑定 ${destination.target_task_code || destination.target_task_name || "其他 Task"}。继续会把它转到当前 Task，只转移这一个会话，不影响两个 Task 的其他绑定。`);
  }
  if (conflicts.length) {
    messages.push(`一个 Task 只能绑定一个 Owner 私聊，继续会解除：${targetLabels(conflicts)}。群聊绑定不变。`);
  }
  const shared = staying.length > 0;
  if (shared) messages.push(notice);
  // The server releases only the routes named here; one bound after this
  // confirmation was shown is refused and confirmed again.
  return {messages, options: {takeover_from_task_id: occupant, replace_existing: conflicts.length > 0, replace_route_ids: conflicts.map(route => route.id), shared_context_acknowledged: shared}};
}

export function bindTaskChannelPanel(taskID: string, result: TaskChannelPanelData | null, actions: TaskChannelPanelActions): void {
  document.querySelector("#reload-task-channel")?.addEventListener("click", () => {
    void actions.reload().catch(error => actions.notify("error", error instanceof Error ? error.message : String(error)));
  });
  if (!result) return;
  const routes = boundRoutes(result);
  const notice = result.shared_context_notice || SHARED_CONTEXT_NOTICE;
  document.querySelectorAll<HTMLButtonElement>("[data-task-channel-select]").forEach(button => button.addEventListener("click", () => {
    const conversationID = button.dataset.taskChannelSelect || "";
    if (conversationID && button.getAttribute("aria-pressed") !== "true") actions.select(conversationID);
  }));
  document.querySelectorAll<HTMLButtonElement>("[data-task-channel-unbind]").forEach(button => button.addEventListener("click", () => {
    const routeID = button.dataset.taskChannelUnbind || "";
    const label = button.dataset.taskChannelLabel || "";
    if (!routeID || !actions.confirm(`解绑「${label}」？只影响这个渠道，Task 状态和其他渠道不变。`)) return;
    void actions.runWithFeedback(button, "解除中", async () => {
      await api.unbindTaskChannelRoute(taskID, routeID);
      const unbound = routes.find(route => route.id === routeID);
      if (unbound) dropDraft(taskID, unbound.conversation_id);
      await actions.reload();
      actions.notify("notice", `已解绑：${label}`);
    });
  }));
  const addForm = document.querySelector<HTMLFormElement>("#task-channel-route-form");
  if (addForm) {
    const picker = addForm.querySelector<HTMLSelectElement>("select")!;
    const submit = addForm.querySelector<HTMLButtonElement>("button[type=submit]")!;
    const sync = () => {
      const choice = result.destinations.find(item => item.conversation_id === picker.value);
      const takeover = choice?.target_task_id && choice.target_task_id !== taskID;
      submit.disabled = !choice;
      submit.querySelector("span")!.textContent = takeover ? t("channel.takeTarget", {task: choice.target_task_code || choice.target_task_name || tr("其他任务")}) : t("channel.add");
      addForm.querySelector<HTMLElement>("[data-transfer-note]")!.hidden = !takeover;
    };
    picker.addEventListener("change", sync);
    sync();
  }
  addForm?.addEventListener("submit", event => {
    event.preventDefault();
    const conversationID = String(new FormData(event.currentTarget as HTMLFormElement).get("conversation_id") || "");
    const destination = result.destinations.find(item => item.conversation_id === conversationID);
    if (!destination) return;
    const plan = bindConfirmations(taskID, destination, routes, notice);
    if (plan.messages.length && !actions.confirm(`${plan.messages.join("\n\n")}\n\n继续？`)) return;
    const label = taggedLabel(destination, sameNameTags([...result.destinations, ...routes]));
    const startedOn = actions.selected?.();
    void actions.runWithFeedback(event.submitter as HTMLElement | null, "添加中", async () => {
      const options = {...plan.options};
      for (let attempt = 0; ; attempt++) {
        try {
          await api.bindTaskChannelRoute(taskID, conversationID, options);
          break;
        } catch (error) {
          const failure = error as Error & {code?: string; body?: {targets?: TaskChannelRouteTarget[]; notice?: string}};
          // The binding changed after the panel loaded: confirm what the
          // server now reports instead of guessing.
          if (attempt === 0 && failure.code === "channel_route_shared_context_required" && actions.confirm(`${failure.body?.notice || notice}\n\n继续？`)) {
            options.shared_context_acknowledged = true;
            continue;
          }
          if (attempt === 0 && failure.code === "channel_route_private_exclusive" && actions.confirm(`${failure.message}：${targetLabels(failure.body?.targets || [])}\n\n继续？`)) {
            options.replace_existing = true;
            options.replace_route_ids = (failure.body?.targets || []).map(target => target.route_id);
            continue;
          }
          if (failure.code === "channel_route_occupant_changed") {
            await actions.reload();
            throw new Error("该渠道的绑定刚刚发生变化，已刷新，请确认后重新添加");
          }
          throw error;
        }
      }
      // Show the added group unless another one was picked meanwhile.
      await actions.reload(actions.selected && actions.selected() !== startedOn ? "" : conversationID);
      actions.notify("notice", plan.options.takeover_from_task_id ? `已接管：${label}` : `已添加：${label}`);
      // Binding starts a member sync in the background; pick it up shortly.
      window.setTimeout(() => void actions.reload().catch(() => undefined), 2200);
    });
  });
  const form = document.querySelector<HTMLFormElement>("#task-channel-contacts-form");
  if (!form) return;
  // The form names the group it was rendered for, so a save never lands on a
  // group selected after the form was drawn.
  const conversationID = form.dataset.conversationId || "";
  const routeID = form.dataset.routeId || "";
  const bindDiscard = () => form.querySelector("#task-channel-discard-draft")?.addEventListener("click", () => {
    dropDraft(taskID, conversationID);
    void actions.reload().catch(() => undefined);
  });
  const remember = () => {
    captureDraft(taskID, conversationID, routeID, form);
    if (form.querySelector("[data-draft-pending]")) return;
    form.insertAdjacentHTML("afterbegin", draftPendingHTML());
    bindDiscard();
  };
  const editsContacts = (target: EventTarget | null) => target instanceof HTMLInputElement && (target.name === "contact_id" || target.name.startsWith("role_"));
  form.addEventListener("change", event => { if (editsContacts(event.target)) remember(); });
  form.addEventListener("input", event => { if (editsContacts(event.target)) remember(); });
  bindDiscard();
  document.querySelector("#refresh-task-channel-members")?.addEventListener("click", () => {
    void actions.runWithFeedback(document.querySelector<HTMLElement>("#refresh-task-channel-members"), "同步中", async () => {
      const refreshed = await api.refreshTaskChannelMembers(taskID, conversationID);
      await actions.reload();
      actions.notify("notice", refreshed.completed ? "群成员目录已同步" : "同步请求已提交，渠道恢复后会自动完成");
    });
  });
  form.querySelectorAll<HTMLInputElement>('input[name="contact_id"]').forEach(input => input.addEventListener("change", () => syncContactSelection(form)));
  form.querySelector<HTMLInputElement>("#task-channel-member-search")?.addEventListener("input", event => {
    const value = (event.currentTarget as HTMLInputElement).value;
    actions.setMemberQuery(value);
    applyMemberFilter(form, value);
  });
  const pickVisible = (checked: boolean) => {
    form.querySelectorAll<HTMLInputElement>('.task-channel-member:not([hidden]) input[name="contact_id"]:not(:disabled)').forEach(input => {
      input.checked = checked;
    });
    syncContactSelection(form);
    remember();
  };
  form.querySelector("#task-channel-select-all")?.addEventListener("click", () => pickVisible(true));
  form.querySelector("#task-channel-clear")?.addEventListener("click", () => pickVisible(false));
  form.addEventListener("submit", event => {
    event.preventDefault();
    form.querySelector<HTMLElement>("[data-form-error]")?.remove();
    const values = new FormData(form);
    const contacts = values.getAll("contact_id").map(value => {
      const identityID = String(value);
      return {identity_link_id: identityID, collaboration_role: String(values.get(`role_${identityID}`) || "").trim()};
    });
    // Saving names the group the form was drawn for. A draft edited again while
    // the save was in flight is newer than what was sent and stays.
    const saved = captureDraft(taskID, conversationID, routeID, form).version;
    // A submit without a submitter (Enter, requestSubmit) still reports errors on the form.
    const button = (event.submitter as HTMLElement | null) || form.querySelector<HTMLElement>('button[type="submit"]');
    void actions.runWithFeedback(button, "保存中", async () => {
      await api.updateTaskChannelContacts(taskID, contacts, conversationID, routeID);
      finishContactSave(taskID, conversationID, routeID, saved);
      await actions.reload();
      actions.notify("notice", "联调人及身份已保存");
    }, message => {
      const feedback = document.createElement("div");
      feedback.className = "form-error";
      feedback.dataset.formError = "true";
      feedback.setAttribute("role", "alert");
      feedback.textContent = message;
      form.querySelector("footer")?.before(feedback);
    });
  });
}
