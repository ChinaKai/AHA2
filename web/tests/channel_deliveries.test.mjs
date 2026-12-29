import test from "node:test";
import assert from "node:assert/strict";
import {readFile} from "node:fs/promises";
import {resolve} from "node:path";
import {pathToFileURL} from "node:url";

const root = resolve(import.meta.dirname, "..");
const channels = await import(pathToFileURL(resolve(root, "build", "channels.js")).href);

const delivery = (id, state, extra = {}) => ({
  id, instance_id: "channel-1", stream_sequence: 1, replay_generation: 0, semantic_payload: {}, state,
  attempts: 5, created_at: "2026-11-01T02:03:04Z", ...extra,
});

test("delivery issues list only dead letters with id, time, attempts, and error", () => {
  const html = channels.renderChannelDeliveryIssues("channel-1", [
    delivery("delivery-dead", "dead_letter", {last_error_code: "rate_limited"}),
    delivery("delivery-ok", "delivered"),
    delivery("delivery-skipped", "skipped"),
    delivery("delivery-dead-2", "dead_letter", {attempts: 2}),
  ]);
  assert.match(html, /投递异常/);
  assert.match(html, /死信 2/);
  assert.match(html, /<code>delivery-dead<\/code>/);
  assert.match(html, /尝试 5 次 · 错误 rate_limited/);
  assert.match(html, /尝试 2 次 · 错误 —/);
  assert.match(html, /创建于 /);
  assert.doesNotMatch(html, /delivery-ok|delivery-skipped/);
  assert.match(html, /data-channel-delivery-action="replay" data-channel-delivery-id="delivery-dead" data-channel-instance-id="channel-1">重放</);
  assert.match(html, /data-channel-delivery-action="skip" data-channel-delivery-id="delivery-dead" data-channel-instance-id="channel-1">跳过</);
  assert.equal(channels.renderChannelDeliveryIssues("channel-1", [delivery("delivery-ok", "delivered")]), "");
  assert.equal(channels.renderChannelDeliveryIssues("channel-1", []), "");
});

test("delivery issue fields are escaped", () => {
  const html = channels.renderChannelDeliveryIssues("c\"1", [delivery("<img src=x>", "dead_letter", {last_error_code: "<script>"})]);
  assert.doesNotMatch(html, /<img|<script>/);
  assert.match(html, /&lt;img src=x&gt;/);
  assert.match(html, /data-channel-instance-id="c&quot;1"/);
});

test("confirm copy names the real-channel resend and the archive-without-send", () => {
  assert.match(channels.channelDeliveryConfirmMessages.replay, /重新发送到真实渠道/);
  assert.match(channels.channelDeliveryConfirmMessages.skip, /归档不再发送/);
});

test("active channel cards host the issues list; retired cards do not", () => {
  const instance = {id: "channel-1", plugin_id: "feishu", name: "团队飞书", status: "ready", effective_availability: "available", revision: 1, credential_configured: true, owner_bound: true, host_project_id: "p", host_workspace_id: "w"};
  const context = {models: [], accounts: [], projects: [], workspaces: [], knowledgeIndexes: [], libraries: []};
  assert.match(channels.renderChannels([], [instance], context), /data-channel-deliveries="channel-1" hidden/);
  assert.doesNotMatch(channels.renderChannels([], [{...instance, status: "retired"}], context), /data-channel-deliveries=/);
});

test("replay and skip require confirmation, disable buttons, and refresh after success", async () => {
  const source = await readFile(resolve(root, "src", "channels.ts"), "utf8");
  const binder = source.slice(source.indexOf("const bindDeliveryActions"));
  assert.ok(binder.indexOf("window.confirm(channelDeliveryConfirmMessages[action])") < binder.indexOf("api.replayChannelDelivery(deliveryID)"));
  assert.ok(binder.indexOf("item.disabled = true") < binder.indexOf("api.replayChannelDelivery(deliveryID)"));
  assert.match(binder, /api\.skipChannelDelivery\(deliveryID\)/);
  assert.match(binder, /deliveryIssueCache\.delete\(instanceID\);[\s\S]{0,240}await refresh\(\)/);
  assert.match(binder, /\.catch\(error => \{\s*buttons\.forEach\(item => \{ item\.disabled = false; \}\)/);
  assert.doesNotMatch(source, /channel_delivery_[0-9a-f]{20}/);
  // The archive export keeps reading the same deliveries endpoint.
  assert.match(source, /api\.channelHandoffs\(instanceID\), api\.channelDeliveries\(instanceID\)/);
});

test("group webhook requires explicit confirmation and keeps secrets write-only", () => {
  const group = {chat_id: "oc_alpha", topic_wake_mode: "full"};
  const html = channels.conversationCard({endpoint_kind: "group_digital_human", group});
  assert.match(html, /data-group-webhook="oc_alpha"/);
  assert.doesNotMatch(channels.conversationCard({endpoint_kind: "assistant_dm"}), /data-group-webhook/);
  const fields = channels.groupWebhookFields({mode: "auto", topics: false, ready: true, configured: true, limited: true, last_failure: "feishu_webhook_unknown", address: "must-not-echo", signing_key: "must-not-echo"});
  assert.doesNotMatch(fields, /must-not-echo|data-hook-code/);
  assert.equal(fields.match(/type="password"/g).length, 2);
  assert.match(fields, /data-hook-action="test"/);
  assert.match(fields, /data-hook-action="resume"/);
  assert.match(fields, /全群可见/);
  assert.match(fields, /图片需由原应用上传/);
  for (const [reason, label] of [
    ["mention_unavailable", /@ 对象不可用/], ["file_unsupported", /不支持普通文件/], ["image_unavailable", /图片上传失败/],
    ["lease_expired", /投递租约已失效/], ["reserve_timeout", /发送前检查超时/],
    ["reserve_canceled", /发送前检查已取消/], ["reserve_failed", /发送前检查失败/],
  ]) {
    assert.match(channels.renderChannelDeliveryIssues("id", [delivery("bad", "dead_letter", {last_error_code: "feishu_webhook_" + reason})]), label);
  }
  assert.match(fields, /上次失败/);
  const failure = channels.renderChannelDeliveryIssues("id", [delivery("too-long", "dead_letter", {last_error_code: "feishu_webhook_too_large"})]);
  assert.match(failure, /超过 20 KB/);
});

test("webhook settings distinguish dead letters from delayed delivery and cleanup warnings", () => {
  const pending = channels.groupWebhookFields({mode: "webhook", configured: true, verified: false, ready: true});
  assert.match(pending, /未确认.*死信.*不会改用原机器人/);
  const limited = channels.groupWebhookFields({mode: "app", limited: true, ready: true});
  assert.match(limited, /私聊.*未配置.*死信/);
  const saved = channels.groupWebhookFields({mode: "app", cleanup_failed: true});
  assert.match(saved, /已保存.*旧凭据.*无需重新提交/);
  assert.doesNotMatch(saved, /保存失败/);
  for (const code of ["feishu_monthly_quota_exceeded", "feishu_webhook_unverified"]) {
    const issue = channels.renderChannelDeliveryIssues("channel", [delivery(code, "dead_letter", {last_error_code: code})]);
    assert.match(issue, /手动重放/);
  }
});

test("group webhook wake requires an explicit observed bot and escapes names", async () => {
  const legacy = channels.groupWebhookFields({mode: "auto", verified: true});
  assert.match(legacy, /data-hook-wake\s+disabled/);
  assert.match(legacy, /旧记录.*同一条消息.*重新点选.*刷新状态/);
  const hook = {mode: "auto", verified: true, wake_available: true, wake_bot_id: "ou_b",
    wake_bots: ["ou_a", "ou_b"].map(id => ({id, name: "@@<same>"}))};
  const html = channels.groupWebhookFields(hook);
  assert.match(html, /data-hook-wake checked/);
  assert.match(html, /value="ou_b" selected>@@&lt;same&gt; · ou_b/);
  assert.doesNotMatch(html, /<same>|value="ou_a" selected/);
  const moduleURL = new URL("../build/channels.js", import.meta.url);
  const source = await readFile(moduleURL, "utf8");
  const {applyLocale} = await import(new URL(source.match(/from "(\.\/i18n\.js[^"]*)"/)[1], moduleURL));
  applyLocale("en-US");
  try {
    assert.match(channels.groupWebhookFields(hook), /Also wake the primary bot/);
    assert.match(channels.groupWebhookFields({...hook, wake_available: false}), /previous binding is inactive/);
  } finally {
    applyLocale("zh-CN");
  }
});
