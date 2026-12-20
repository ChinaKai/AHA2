// Multi-group channel panel: rendering and binding confirmations without a browser.
import test from "node:test";
import assert from "node:assert/strict";
import {readFile} from "node:fs/promises";
import {resolve} from "node:path";
import {pathToFileURL} from "node:url";

const root = resolve(import.meta.dirname, "..");
const panel = await import(pathToFileURL(resolve(root, "build", "task_channel_panel.js")));
const tasks = await import(pathToFileURL(resolve(root, "build", "task_agents.js")));

const GROUP = "group_digital_human";
const destination = (id, instance, name, extra = {}) => ({
  conversation_id: id, instance_id: `inst-${instance}`, instance_name: instance, provider_key: "feishu",
  endpoint_kind: GROUP, display_name: name, status: "active", updated_at: "", ...extra,
});
const route = (id, instance, name, extra = {}) => ({
  id: `route-${id}`, conversation_id: id, instance_id: `inst-${instance}`, target_task_id: "task-1", state: "active",
  instance_name: instance, provider_key: "feishu", endpoint_kind: GROUP, display_name: name, status: "active",
  contact_count: 0, topic_count: 0, ...extra,
});

// Two groups in one instance share the name 研发群; a third lives in another instance.
function fixture(selected = "a1") {
  return {
    destinations: [
      destination("a1", "飞书 A", "研发群"),
      destination("a2", "飞书 A", "研发群", {target_task_id: "task-2", target_task_code: "task-2"}),
      destination("b1", "飞书 B", "产品群"),
      destination("dm", "飞书 A", "", {endpoint_kind: "assistant_dm"}),
    ],
    routes: [route("a1", "飞书 A", "研发群", {contact_count: 2, topic_count: 1}), route("b1", "飞书 B", "产品群")],
    selected_conversation_id: selected,
    shared_context_notice: panel.SHARED_CONTEXT_NOTICE,
    contacts: [], members: [], topics: [],
  };
}

const view = (result, extra = {}) => ({taskID: "task-1", loading: false, result, memberQuery: "", approvalsHTML: "<section id=\"approvals\"></section>", ...extra});

test("the panel lists every bound group with its instance and marks only the selected one", () => {
  const html = panel.renderTaskChannelPanel(view(fixture("b1")));
  assert.match(html, /已绑定渠道 <small>2<\/small>/);
  assert.equal((html.match(/data-task-channel-select=/g) || []).length, 2);
  assert.match(html, /data-task-channel-select="b1" aria-pressed="true"/);
  assert.match(html, /data-task-channel-select="a1" aria-pressed="false"/);
  assert.match(html, /飞书 A · 群聊 · 已连接 · 话题 1 · 联调人 2/);
  // a1 and a2 share instance and name, so both carry their conversation tag.
  assert.match(html, /data-task-channel-unbind="route-a1" data-task-channel-label="飞书 A · 群聊 · 研发群 · #a1"/);
  assert.match(html, /data-task-channel-select="a1"[^>]*>\s*<strong data-i18n-ignore>研发群 <span class="task-channel-tag" data-i18n-ignore>#a1<\/span><\/strong>/);
  // 产品群 has no namesake and stays untagged.
  assert.match(html, /data-task-channel-unbind="route-b1" data-task-channel-label="飞书 B · 群聊 · 产品群"/);
  // The contacts form is drawn for the selected group and names it.
  assert.match(html, /id="task-channel-contacts-form" data-conversation-id="b1"/);
  assert.match(html, /id="approvals"/);
});

test("bound groups are not offered again and same-name groups stay distinguishable", () => {
  const html = panel.renderTaskChannelPanel(view(fixture()));
  const options = html.match(/<option value="[^"]*">[^<]*<\/option>/g) || [];
  assert.deepEqual(options.map(option => option.match(/value="([^"]*)"/)[1]), ["a2", "dm"]);
  assert.match(html, /<option value="a2">飞书 A · 群聊 · 研发群 · #a2 · 将从 task-2 接管<\/option>/);
  assert.match(html, /task-channel-shared-note">同一任务的私聊和各群共享工作上下文：回复只发回来源会话，但不保证内容互不可见。保密范围不同请使用独立任务/);
});

test("a selection that is no longer bound falls back to the first route", () => {
  const result = fixture("gone");
  assert.equal(panel.selectedRoute(result).conversation_id, "a1");
  assert.equal(panel.selectedRoute({...result, routes: []}), undefined);
});

test("an unavailable group is listed and unbindable but shows no contacts form", () => {
  const result = fixture("a1");
  result.routes[0] = {...result.routes[0], status: "unavailable"};
  result.details_unavailable = "channel unavailable";
  const html = panel.renderTaskChannelPanel(view(result));
  assert.match(html, /task-channel-route-item selected unavailable/);
  assert.match(html, /飞书 A · 群聊 · 不可用/);
  assert.match(html, /data-task-channel-unbind="route-a1"/);
  assert.match(html, /data-channel-unavailable/);
  assert.doesNotMatch(html, /task-channel-contacts-form/);
  // The usable group still opens with its form.
  const other = panel.renderTaskChannelPanel(view({...result, selected_conversation_id: "b1", details_unavailable: ""}));
  assert.match(other, /id="task-channel-contacts-form" data-conversation-id="b1"/);
  // Only the server's explicit flag hides the form: an older server's route
  // without a status keeps it.
  const legacy = panel.renderTaskChannelPanel(view({...result, details_unavailable: undefined}));
  assert.match(legacy, /id="task-channel-contacts-form" data-conversation-id="a1"/);
});

test("an older server's single route still renders", () => {
  const result = {...fixture(), routes: undefined, route: {id: "route-b1", conversation_id: "b1", instance_id: "inst-飞书 B"}};
  const routes = panel.boundRoutes(result);
  assert.equal(routes.length, 1);
  assert.equal(routes[0].display_name, "产品群");
  assert.equal(routes[0].instance_name, "飞书 B");
});

test("binding confirmations name the takeover, the replaced private chat and the shared context", () => {
  const result = fixture();
  const [a1, a2, b1, dm] = result.destinations;
  // A free second group needs only the shared-context acknowledgement.
  let plan = panel.bindConfirmations("task-1", {...a1, conversation_id: "a3"}, result.routes, panel.SHARED_CONTEXT_NOTICE);
  assert.deepEqual(plan.options, {takeover_from_task_id: "", replace_existing: false, replace_route_ids: [], shared_context_acknowledged: true});
  assert.deepEqual(plan.messages, [panel.SHARED_CONTEXT_NOTICE]);
  // An occupied group names its holder and moves only that group.
  plan = panel.bindConfirmations("task-1", a2, result.routes, panel.SHARED_CONTEXT_NOTICE);
  assert.equal(plan.options.takeover_from_task_id, "task-2");
  assert.match(plan.messages[0], /该群当前绑定 task-2。继续会把它转到当前 Task，只转移这一个会话，不影响两个 Task 的其他绑定/);
  // The private chat joins a Task with groups: nothing is released, the
  // groups stay and share the context.
  plan = panel.bindConfirmations("task-1", dm, result.routes, panel.SHARED_CONTEXT_NOTICE);
  assert.deepEqual(plan.options, {takeover_from_task_id: "", replace_existing: false, replace_route_ids: [], shared_context_acknowledged: true});
  assert.deepEqual(plan.messages, [panel.SHARED_CONTEXT_NOTICE]);
  // A group joining a Task with only the private chat keeps it too.
  const dmRoute = route("dm", "飞书 A", "", {endpoint_kind: "assistant_dm"});
  plan = panel.bindConfirmations("task-1", b1, [dmRoute], panel.SHARED_CONTEXT_NOTICE);
  assert.deepEqual(plan.options, {takeover_from_task_id: "", replace_existing: false, replace_route_ids: [], shared_context_acknowledged: true});
  // Another instance's private chat replaces only the current private chat;
  // the groups stay bound.
  const otherDM = destination("dm-b", "飞书 B", "", {endpoint_kind: "assistant_dm", target_task_id: "task-2", target_task_code: "task-2"});
  plan = panel.bindConfirmations("task-1", otherDM, [...result.routes, dmRoute], panel.SHARED_CONTEXT_NOTICE);
  assert.deepEqual(plan.options, {takeover_from_task_id: "task-2", replace_existing: true, replace_route_ids: ["route-dm"], shared_context_acknowledged: true});
  assert.match(plan.messages[0], /该私聊当前绑定 task-2/);
  assert.match(plan.messages[1], /一个 Task 只能绑定一个 Owner 私聊，继续会解除：飞书 A · 私聊 · Owner 私聊。群聊绑定不变。/);
  assert.equal(plan.messages[2], panel.SHARED_CONTEXT_NOTICE);
  // The first conversation on an empty Task needs no confirmation.
  plan = panel.bindConfirmations("task-1", b1, [], panel.SHARED_CONTEXT_NOTICE);
  assert.deepEqual(plan.messages, []);
  plan = panel.bindConfirmations("task-1", dm, [], panel.SHARED_CONTEXT_NOTICE);
  assert.deepEqual(plan.messages, []);
});

test("conversation cards name the instance, group and topic of the source or target", () => {
  assert.equal(tasks.channelTargetLabel({instance_name: "飞书 A", display_name: "研发群", thread_id: "omt_0123456789abcdef"}, "群聊"), "飞书 A · 研发群 · 话题 89abcdef");
  assert.equal(tasks.channelTargetLabel({instance_name: "飞书 B", chat_display_name: "研发群"}, ""), "飞书 B · 研发群");
  assert.equal(tasks.channelTargetLabel({}, "外部渠道"), "外部渠道");
  assert.equal(tasks.channelTargetLabel({instance_name: "飞书 A", display_name: "研发群", conversation_id: "conversation_0000a2b3c4", thread_id: "omt_0123456789abcdef"}, "群聊", true), "飞书 A · 研发群 · #a2b3c4 · 话题 89abcdef");
});

test("one Turn's status cards tell the private chat and same-name groups apart", () => {
  // The private chat has no name and needs no tag; groups carry their tag.
  assert.equal(tasks.channelTargetLabel({instance_name: "飞书 A", endpoint: "assistant_dm", conversation_id: "conversation_9999ffffff"}, "", true), "飞书 A · Owner 私聊");
  assert.equal(tasks.channelTargetLabel({instance_name: "飞书 A", endpoint_kind: "assistant_dm", conversation_id: "conversation_9999ffffff"}, "外部渠道", true), "飞书 A · Owner 私聊");
  const card = (id, channel, receipt) => ({id, task_id: "task-1", agent_id: "aha", kind: "agent_channel_route", category: "update", summary: "", created_at: "2026-12-12T00:00:00Z",
    payload: {status_card: true, message_status: id === "dm" ? "pending_reply" : "replied", delivery_state: "pending", reply_message: `回复 ${id}`, inbound_message: `问题 ${id}`, inbound_receipt_id: receipt, channel, actor: {display_name: id === "dm" ? "Owner" : "李四"}}});
  const html = tasks.renderConversationWithOrchestration([
    card("a", {conversation_id: "conversation_1111aaaaaa", instance_name: "飞书 A", display_name: "研发群", endpoint_kind: GROUP, thread_id: "omt_0000aaaa1111"}, "receipt-a"),
    card("b", {conversation_id: "conversation_2222bbbbbb", instance_name: "飞书 A", display_name: "研发群", endpoint_kind: GROUP, thread_id: "omt_0000bbbb2222"}, "receipt-b"),
    card("dm", {conversation_id: "conversation_9999ffffff", instance_name: "飞书 A", endpoint_kind: "assistant_dm"}, "receipt-dm"),
  ], null, () => "");
  assert.match(html, /<p>飞书 A · 研发群 · #aaaaaa · 话题 aaaa1111 · 李四<\/p>/);
  assert.match(html, /<p>飞书 A · 研发群 · #bbbbbb · 话题 bbbb2222 · 李四<\/p>/);
  assert.match(html, /data-channel-status="pending_reply"><header><strong>[^<]*<svg[\s\S]*?<\/svg>AHA 渠道消息<\/strong><span>等待回复<\/span>[\s\S]*?<p>飞书 A · Owner 私聊 · Owner<\/p>/);
});

test("the status cards the server rebuilt for one mixed Turn keep each message's source", async () => {
  // Written by TestStatusCardsKeepEachMessagesSource from the real cards: A
  // acknowledged then answered (two cards, one receipt), B's first topic
  // answered, B's second topic closed without a reply, the private chat answered.
  const cards = JSON.parse(await readFile(resolve(import.meta.dirname, "fixtures", "multi_source_status_cards.json"), "utf8"));
  assert.equal(cards.length, 5);
  assert.equal(new Set(cards.map(card => card.payload.inbound_receipt_id)).size, 4);
  const html = tasks.renderConversationWithOrchestration(cards, null, () => "");
  const lines = [...html.matchAll(/data-channel-status="([a-z_]+)">[\s\S]*?<p>([^<]*)<\/p>/g)].map(match => `${match[1]}: ${match[2]}`);
  assert.deepEqual(lines, [
    "replied: 团队飞书 · 研发群 · #urce-a · 话题 omt_a1 · 李四",
    "replied: 团队飞书 · 研发群 · #urce-b · 话题 omt_b1 · 李四",
    "not_replied: 团队飞书 · 研发群 · #urce-b · 话题 omt_b2 · 李四",
    "replied: 团队飞书 · Owner 私聊 · Owner",
    "replied: 团队飞书 · 研发群 · #urce-a · 话题 omt_a1 · 李四",
  ]);
  assert.match(html, /data-channel-status="not_replied"><header><strong>[^<]*<svg[\s\S]*?<\/svg>AHA 渠道消息<\/strong><span>无需回复<\/span>[\s\S]*?<strong>无需回复：<\/strong>通知类消息，无需回复<\/div><div class="aha-route-message">B：仅通知，无需回复<\/div>/);
});

test("same-name tags come from the conversation id and only mark real namesakes", () => {
  const tags = panel.sameNameTags([
    destination("conversation_1111aaaaaa", "飞书 A", "研发群"), destination("conversation_2222bbbbbb", "飞书 A", "研发群"),
    destination("conversation_3333cccccc", "飞书 B", "研发群"), destination("conversation_4444dddddd", "飞书 A", "产品群"),
  ]);
  assert.deepEqual([...tags], [["conversation_1111aaaaaa", "#aaaaaa"], ["conversation_2222bbbbbb", "#bbbbbb"]]);
});

test("an outreach card that mentions people still names its group and instance", () => {
  const card = tasks.renderConversationWithOrchestration([{
    id: "out-1", task_id: "task-1", agent_id: "aha", kind: "agent_channel_outreach", category: "update", summary: "协调", created_at: "2026-12-12T00:00:00Z",
    payload: {message: "请看一下", delivery_state: "pending", purpose: "blocker",
      channel: {conversation_id: "conversation_2222bbbbbb", instance_name: "飞书 A", display_name: "研发群", endpoint_kind: GROUP, thread_id: "omt_0000cccc3333"},
      recipients: [{display_name: "Alice", collaboration_role: "APP"}]},
  }], null, () => "");
  assert.match(card, /class="aha-channel-route-target" data-i18n-ignore>飞书 A · 研发群 · #bbbbbb · 话题 cccc3333<\/p>/);
  assert.match(card, /<strong>Alice<\/strong><span>APP<\/span>/);
});

test("an unsaved contact draft is redrawn only for its own Task, group and route", () => {
  const members = [
    {identity_link_id: "bob", display_name: "Bob", is_bot: false, source: "provider"},
    {identity_link_id: "cara", display_name: "Cara", is_bot: false, source: "provider"},
  ];
  const withContacts = (selected, extra = {}) => ({...fixture(selected), members, contacts: [{identity_link_id: "bob", display_name: "Bob", collaboration_role: "APP", is_bot: false}], ...extra});
  const checked = html => [...html.matchAll(/name="contact_id" value="([^"]+)"[^>]*\schecked/g)].map(match => match[1]);
  panel.storeContactDraft("task-1", "b1", "route-b1", "飞书 B · 产品群", new Map([["cara", ["云端", "Cara"]]]));

  let html = panel.renderTaskChannelPanel(view(withContacts("b1")));
  assert.deepEqual(checked(html), ["cara"]);
  assert.match(html, /name="role_cara" [^>]*value="云端"/);
  assert.match(html, /data-draft-pending/);
  assert.match(html, /已选 1 \/ 共 2/);
  assert.doesNotMatch(html, /data-draft-missing|data-draft-discarded/);

  // Another group of the same Task shows the server's contacts.
  html = panel.renderTaskChannelPanel(view(withContacts("a1")));
  assert.deepEqual(checked(html), ["bob"]);
  assert.doesNotMatch(html, /data-draft-pending/);

  // A drafted member who left the group is named and not drawn as a row.
  html = panel.renderTaskChannelPanel(view(withContacts("b1", {members: members.slice(0, 1)})));
  assert.match(html, /data-draft-missing>这些已勾选的成员已不在群成员列表中，保存时不会包含：<span data-i18n-ignore>Cara<\/span>/);
  assert.deepEqual(checked(html), []);

  // A rebind (new route ID) drops the draft once, with a notice.
  const rebound = withContacts("b1");
  rebound.routes = rebound.routes.map(item => item.conversation_id === "b1" ? {...item, id: "route-b1-2"} : item);
  html = panel.renderTaskChannelPanel(view(rebound));
  assert.match(html, /data-draft-discarded>绑定已变化，未保存的联调人修改已丢弃：<span data-i18n-ignore>飞书 B · 产品群<\/span>/);
  assert.deepEqual(checked(html), ["bob"]);
  assert.doesNotMatch(html, /data-draft-pending/);
  // The redraw also gets new control keys, so the page cannot restore old edits.
  assert.match(html, /data-ui-key="contact:route-b1-2:1:cara"/);
  html = panel.renderTaskChannelPanel(view(rebound));
  assert.doesNotMatch(html, /data-draft-discarded/);

  // An unbound group's draft is dropped too, even if the group comes back.
  panel.storeContactDraft("task-1", "b1", "route-b1", "飞书 B · 产品群", new Map([["cara", ["", "Cara"]]]));
  const unbound = withContacts("a1");
  unbound.routes = unbound.routes.filter(item => item.conversation_id !== "b1");
  assert.match(panel.renderTaskChannelPanel(view(unbound)), /data-draft-discarded>[^<]*<span data-i18n-ignore>飞书 B · 产品群/);
  assert.doesNotMatch(panel.renderTaskChannelPanel(view(withContacts("b1"))), /data-draft-pending/);

  // Another Task never sees this Task's draft, and coming back finds none.
  panel.storeContactDraft("task-1", "b1", "route-b1", "飞书 B · 产品群", new Map([["cara", ["", "Cara"]]]));
  assert.doesNotMatch(panel.renderTaskChannelPanel(view(withContacts("b1"), {taskID: "task-2"})), /data-draft-pending|data-draft-discarded/);
  assert.doesNotMatch(panel.renderTaskChannelPanel(view(withContacts("b1"))), /data-draft-pending|data-draft-discarded/);
});

test("a late save clears only the exact draft it sent, on its own binding", () => {
  const b1 = route("b1", "飞书 B", "产品群");
  const draft = (routeID, id) => panel.storeContactDraft("task-3", "b1", routeID, "飞书 B · 产品群", new Map([[id, ["", id]]]));
  // The draft a save sent is cleared when that save finishes.
  const sent = draft("route-b1", "bob");
  panel.finishContactSave("task-3", "b1", "route-b1", sent.version);
  assert.equal(panel.contactDraftFor("task-3", b1), undefined);

  // Saved, then dropped (discard, a finished save, a rebind) and drafted
  // again: the new draft never reuses the version the old save sent.
  const first = draft("route-b1", "bob");
  panel.finishContactSave("task-3", "b1", "route-b1", first.version);
  const again = draft("route-b1", "cara");
  assert.notEqual(again.version, first.version);
  panel.finishContactSave("task-3", "b1", "route-b1", first.version);
  assert.equal(panel.contactDraftFor("task-3", b1)?.contacts.has("cara"), true, "a late save cleared a newer draft");

  // A save sent for an earlier binding leaves a draft for the current one,
  // even when it names the same version.
  const current = draft("route-b1-2", "cara");
  panel.finishContactSave("task-3", "b1", "route-b1", current.version);
  assert.equal(panel.contactDraftFor("task-3", {...b1, id: "route-b1-2"})?.version, current.version, "a save for another binding cleared the draft");
  panel.finishContactSave("task-3", "b1", "route-b1-2", current.version);
  assert.equal(panel.contactDraftFor("task-3", {...b1, id: "route-b1-2"}), undefined);
});

test("handoff choices tell same-name groups apart by a stable suffix", async () => {
  const handoff = await import(pathToFileURL(resolve(root, "build", "task_channel_handoff.js")));
  const target = (id, instance, name, kind = GROUP) => ({route_id: `route-${id}`, conversation_id: id, instance_name: instance, endpoint_kind: kind, display_name: name});
  assert.deepEqual(handoff.handoffTargetLabels([
    target("conv-0000a1", "飞书 A", "研发群"), target("conv-0000a2", "飞书 A", "研发群"),
    target("conv-0000b1", "飞书 B", "研发群"), target("dm-1", "飞书 A", "", "assistant_dm"),
  ]), ["飞书 A · 群聊 · 研发群 · #0000a1", "飞书 A · 群聊 · 研发群 · #0000a2", "飞书 B · 群聊 · 研发群", "飞书 A · 私聊 · Owner 私聊"]);
});

test("channel routes distinguish receive, original reply, outreach and observed quota", () => {
  const data = fixture("dm");
  data.routes.push(route("dm", "A", "", {endpoint_kind:"assistant_dm", quota_limited:true}));
  const html = panel.renderTaskChannelPanel(view(data));
  assert.match(html, /凭来信原路回复 · 不支持工具主动发送/);
  assert.match(html, /授权后可向本群主动发送/);
  assert.match(html, /私聊无法走群机器人备用通道/);
  assert.equal((html.match(/本月额度已用尽/g) || []).length,1);
  assert.match(html, /<option value="" selected disabled>请选择渠道/);
});
