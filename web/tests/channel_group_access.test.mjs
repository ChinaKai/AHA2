import test from "node:test";
import assert from "node:assert/strict";
import {readFile} from "node:fs/promises";
import {resolve} from "node:path";
import {pathToFileURL} from "node:url";

const root = resolve(import.meta.dirname, "..");
const channels = await import(pathToFileURL(resolve(root, "build", "channels.js")).href);

const options = [
  {id: "ws-api", name: "main", project_id: "p-api", project_name: "API", transport: "native", locality: "local"},
  {id: "ws-wsl", name: "wsl", project_id: "p-web", project_name: "Web", transport: "wsl", locality: "local"},
];
const access = (extra = {}) => ({chat_id: "oc_alpha", workspace_id: "", knowledge_enabled: false, workspace_available: false, ...extra});
const groupCard = (extra = {}) => channels.conversationCard({
  id: "group-1", endpoint_kind: "group_digital_human", display_name: "研发群", status: "active", inbound_count: 0, outbound_count: 0,
  group: {chat_id: "oc_alpha", receive_all_messages: false}, group_access: access(), ...extra,
}, options);

test("a new group card offers a read-only workspace and a disabled knowledge switch", () => {
  const html = groupCard();
  assert.match(html, /只读工作区/);
  assert.match(html, /开启知识库/);
  assert.match(html, /data-group-access="oc_alpha"/);
  assert.match(html, /<option value="" selected>无（渠道默认空工作区）<\/option>/);
  assert.match(html, /<option value="ws-api" >API \/ main<\/option>/);
  assert.match(html, /<option value="ws-wsl" >Web \/ wsl<\/option>/);
  assert.match(html, /data-group-access-knowledge  disabled>/);
  assert.match(html, /data-group-knowledge-hint>先选择项目工作区</);
  assert.doesNotMatch(html, /data-group-access-managed/);
});

test("a configured group card selects its workspace and enables knowledge", () => {
  const html = groupCard({group_access: access({workspace_id: "ws-api", workspace_name: "main", project_id: "p-api", project_name: "API", knowledge_enabled: true, workspace_available: true})});
  assert.match(html, /<option value="ws-api" selected>API \/ main<\/option>/);
  assert.match(html, /data-group-access-workspace="ws-api"/);
  assert.match(html, /data-group-access-knowledge checked >/);
  assert.match(html, /只读「API」的项目知识库，不含全局知识/);
});

test("a stale workspace is shown as invalid and keeps knowledge off", () => {
  const html = groupCard({group_access: access({workspace_id: "ws-gone", knowledge_enabled: true, workspace_available: false})});
  assert.match(html, /<option value="ws-gone" selected disabled data-group-access-stale>已失效的工作区<\/option>/);
  assert.match(html, /data-group-access-workspace=""/);
  assert.match(html, /data-group-access-knowledge  disabled>/);
});

test("a group bound to an ordinary task shows the takeover hint instead of controls", () => {
  const html = groupCard({bound_task_id: "task-1", group_access: access({managed_by_task: true})});
  assert.match(html, /data-group-access-managed/);
  assert.match(html, /已绑定普通任务，工作区和知识库由绑定任务接管。/);
  assert.doesNotMatch(html, /data-group-access-workspace|data-group-access-knowledge/);
});

test("private chats never render group access controls", () => {
  const html = channels.conversationCard({id: "dm", endpoint_kind: "assistant_dm", status: "active", inbound_count: 0, outbound_count: 0, group_access: access()}, options);
  assert.doesNotMatch(html, /只读工作区|开启知识库|data-group-access/);
});

test("workspace and project names are escaped", () => {
  const html = channels.groupAccessControls(access({chat_id: "oc_\"x"}), [{id: "ws\"1", name: "<b>", project_id: "p", project_name: "<img>", transport: "native", locality: "local"}]);
  assert.doesNotMatch(html, /<b>|<img>/);
  assert.match(html, /&lt;img&gt; \/ &lt;b&gt;/);
  assert.match(html, /data-group-access="oc_&quot;x"/);
});

test("global channel settings no longer carry the group knowledge scope", async () => {
  const source = await readFile(resolve(root, "src", "channels.ts"), "utf8");
  const built = await readFile(resolve(root, "build", "channels.js"), "utf8");
  for (const text of [source, built]) {
    assert.doesNotMatch(text, /Knowledge 访问范围/);
    assert.doesNotMatch(text, /knowledge-policy|knowledge-bindings|include_global/);
  }
  assert.match(source, /群聊的只读工作区和知识库按群在「会话」里配置/);
  // The save sends both fields and never knowledge without a workspace.
  assert.match(source, /if \(!workspace\.value\) knowledge\.checked = false;/);
  assert.match(source, /body: JSON\.stringify\(\{workspace_id: workspace\.value, knowledge_enabled: knowledge\.checked\}\)/);
  assert.match(source, /已保存，群里下一句起生效。/);
});

test("owner mention wake preserves the saved preference and explains disabled states", () => {
  const render = (receive, bound, enabled, needsPermission = false) => channels.conversationCard({
    endpoint_kind: "group_digital_human",
    group: {chat_id: "oc_test", receive_all_messages: receive, wake_on_owner_mention: enabled, topic_wake_mode: "mention"},
  }, [], bound, needsPermission);
  assert.match(render(false, true, true), /data-owner-wake-hint>请先开启「接收全量消息」。[\s\S]*data-group-owner-wake checked disabled/);
  assert.match(render(true, false), /请先绑定 owner。[\s\S]*data-group-owner-wake +disabled/);
  assert.match(render(true, true, false, true), /请先授权读取群消息。[\s\S]*data-group-owner-wake +disabled/);
  assert.match(render(true, true), /话题唤醒方式[\s\S]*role="switch" aria-label="@owner 也唤醒" data-group-owner-wake +>/);
  assert.match(render(true, true, true), /话题内需 @机器人或 @owner。[\s\S]*发送者权限不变，不适合代答时可静默跳过。[\s\S]*data-group-owner-wake checked >/);
});

test("the group switch sends just the selected flag to the group reception endpoint", async t => {
  const request = t.mock.method(globalThis, "fetch", async () => Response.json({ok: true}));
  for (const field of ["wake_on_owner_mention", "receive_all_messages"]) {
    for (const checked of [true, false]) {
      await channels.saveGroupReception({id: "feishu/a"}, "oc_demo", field, checked);
      const [path, options] = request.mock.calls.at(-1).arguments;
      assert.equal(path, "/api/v1/channel-instances/feishu%2Fa/conversations/groups/oc_demo/reception");
      assert.equal(options.method, "PUT");
      assert.deepEqual(JSON.parse(options.body), {[field]: checked});
    }
  }
  assert.equal(request.mock.callCount(), 4);
});
