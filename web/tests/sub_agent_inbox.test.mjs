// Messages to a sub-agent name their target, and its live inbox labels Main's
// mid-Turn messages apart from the Owner's.
import test from "node:test";
import assert from "node:assert/strict";
import {resolve} from "node:path";
import {pathToFileURL} from "node:url";

const build = name => pathToFileURL(resolve(import.meta.dirname, "..", "build", `${name}.js`)).href;
const {renderConversationList} = await import(build("conversation_ui"));
const {renderLiveInbox} = await import(build("task_agents"));

const item = (id, kind, from, to, routeKind = "") => ({
  id, task_id: "task", agent_id: from, stream_agent_id: to, from_agent_id: from, to_agent_id: to, route_kind: routeKind,
  category: kind === "user_message" ? "chat" : "update", kind, summary: `text ${id}`, created_at: "2026-12-24T00:00:00Z",
});
const article = (html, id) => html.match(new RegExp(`<article[^>]*data-message-id="${id}"[\\s\\S]*?</article>`))?.[0] || "";

test("owner and mid-turn messages to a sub-agent name the target", () => {
  const html = renderConversationList([
    item("to-main", "user_message", "owner", "main", "owner_message"),
    item("to-sub", "user_message", "owner", "sub-001", "owner_message"),
    item("steer", "agent_main_steering", "main", "sub-001", "main_steering"),
    item("assign", "agent_assignment", "main", "sub-001", "assignment"),
  ], null, false);
  const target = /<span class="message-target" data-i18n-ignore>→ sub-001<\/span>/;
  assert.doesNotMatch(article(html, "to-main"), /message-target/);
  assert.match(article(html, "to-sub"), target);
  assert.match(article(html, "steer"), target);
  assert.match(article(html, "steer"), /agent-routed-message/);
  assert.match(article(html, "steer"), /<span>中途消息<\/span>/);
  assert.doesNotMatch(article(html, "assign"), /message-target|中途消息/);
});

test("the live inbox labels Main's message and a queued assignment", () => {
  const row = sourceKind => ({source_kind: sourceKind, preview: sourceKind, created_at: "2026-12-24T00:00:00Z", status: "pending"});
  const html = renderLiveInbox({turn_status: "running", count: 2, oldest_at: "2026-12-24T00:00:00Z", items: [row("main_steering"), row("assignment")]});
  assert.match(html, /<strong>Main 中途消息<\/strong>/);
  assert.match(html, /<strong>任务分配<\/strong>/);
});
