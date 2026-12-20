import assert from "node:assert/strict";
import {readFile} from "node:fs/promises";
import {resolve} from "node:path";
import {pathToFileURL} from "node:url";
import test from "node:test";

const build = resolve(import.meta.dirname, "../build");
const {renderTaskMemory} = await import(pathToFileURL(resolve(build, "task_agents.js")));
const memory = {task_id: "task-1", current_goal: "Verify the release"};

test("state card omits the workstream section when no lines are recorded", () => {
  for (const card of [undefined, memory, {...memory, lines: []}]) {
    assert.doesNotMatch(renderTaskMemory(card), /memory-lines/);
  }
});

test("state card shows open lines first, escapes server text and folds closed lines", async () => {
  const moduleText = await readFile(resolve(build, "task_agents.js"), "utf8");
  const i18nImport = moduleText.match(/from "\.\/(i18n\.js\?v=[^"]+)"/)?.[1];
  assert.ok(i18nImport, "task_agents must use the versioned i18n singleton");
  const {applyLocale} = await import(new URL(i18nImport, pathToFileURL(resolve(build, "task_agents.js"))));
  const stamp = "2026-11-26T09:20:00Z";
  const card = {...memory, lines: [
    {id: "docs", title: "Finish docs", owner: "self", state: "closed", updated_at: stamp},
    {id: "device", title: "Validate <b>", owner: "other", who: 'Lab & "QA"', state: "blocked",
      step: "Build <sent>", blocker: "<img src=x>", plan: "Ask <QA> to reserve a bench", updated_at: stamp},
  ]};
  try {
    applyLocale("zh-CN");
    const zh = renderTaskMemory(card);
    assert.match(zh, /<strong>分线<\/strong>/);
    assert.match(zh, /<details><summary>已闭环 1 条<\/summary>/);
    assert.match(zh, /负责方.+Lab &amp; &quot;QA&quot;/);
    assert.match(zh, /<time datetime="2026-11-26T09:20:00Z">[^<]+<\/time>/);
    const activeAt = zh.indexOf("Validate &lt;b&gt;");
    const summaryAt = zh.indexOf("<summary>已闭环 1 条");
    const closedAt = zh.indexOf("Finish docs");
    for (const index of [activeAt, summaryAt, closedAt]) assert.ok(index >= 0, "workstream markup is missing");
    assert.ok(activeAt < summaryAt && summaryAt < closedAt, "closed work must be inside the fold after active work");
    assert.match(zh, /进展.+Build &lt;sent&gt;/);
    assert.match(zh, /卡点.+&lt;img src=x&gt;/);
    assert.match(zh, /怎么解.+Ask &lt;QA&gt; to reserve a bench/);
    assert.doesNotMatch(zh, /<img src=x>|Validate <b>|Build <sent>|<QA>/);

    applyLocale("en-US");
    const en = renderTaskMemory(card);
    for (const word of ["Workstreams", "Blocked", "Responsible", "Progress", "Blocker", "How to unblock", "Closed workstreams (1)", "The Task"]) {
      assert.ok(en.includes(word), `missing English label: ${word}`);
    }
    assert.doesNotMatch(en, /\p{Script=Han}/u);
  } finally {
    applyLocale("zh-CN");
  }
});

test("legacy card checks terminal Main status and distinguishes current writes from old notes", () => {
  const stamp = "2026-01-02T03:04:05Z";
  const main = {id: "prior", sequence: 2, status: "succeeded", agent_id: "main", finished_at: stamp};
  const card = {...memory, status_turn_id: "prior", next_steps: ["old step"]};
  for (const status of ["queued", "preparing", "running", "waiting"]) {
    const busy = {...main, id: "now", status, sequence: 3};
    const zero = {...main, id: "invalid", finished_at: "0001-01-01T00:00:00Z", sequence: 4};
    const sub = {...main, id: "sub", agent_id: "sub-001", sequence: 5};
    assert.doesNotMatch(renderTaskMemory(card, [main, busy, zero, sub]), /memory-stale/);
    assert.doesNotMatch(renderTaskMemory({...card, status_turn_id: "now"}, [main, busy]), /memory-stale/);
  }
  for (const status of ["failed", "interrupted", "blocked"]) {
    const last = {...main, status, id: "failed", sequence: 6};
    const html = renderTaskMemory(card, [main, last], {status: "active"});
    assert.match(html, /memory-stale/);
    assert.match(html, /该轮未成功结束/);
  }
  const closed = renderTaskMemory(card, [], {status: "completed", current_goal: "authoritative"});
  assert.match(closed, /authoritative/);
  assert.doesNotMatch(closed, /Verify the release/);
  assert.ok(closed.indexOf("memory-archive") >= 0 && closed.indexOf("old step") > closed.indexOf("memory-archive"));
});

test("completion pairs keep both sources and never span a reopen or different goal", () => {
  const agent = {task_id: "t", change_type: "complete", turn_id: "turn", goal_after: "G", reason: "agent reason", created_at: "2026-01-01T10:00:00Z"};
  const system = {...agent, turn_id: "", reason: "system reason", created_at: "2026-01-02T11:00:00Z"};
  const timeline = events => renderTaskMemory({...memory, goal_history: events}).split("memory-goal-timeline")[1];
  const count = events => timeline(events).match(/class="memory-goal-event"/g)?.length;
  assert.equal(count([agent, system]), 1);
  for (const value of ["agent reason","system reason","2026-01-01","2026-01-02"]) assert.ok(timeline([agent, system]).includes(value));
  assert.equal(count([agent, {...system, change_type: "reopen"}, system]), 3);
  assert.equal(count([agent, {...system, goal_after: "H"}]), 2);
  assert.equal(count([agent, {...system, task_id: "other"}]), 2);
  assert.equal(count([agent, agent]), 2);
});

test("verified facts escape data, scope approval to its version and mark a persistent pet goal", () => {
  const view = {task_status: "active", pet_goal: true, review: {task_id: "review", status: "completed", verdict: "APPROVE", head: "a".repeat(40)},
    merge: {source_head: "b".repeat(40), target_head: "c".repeat(40), strategy: "<unsafe>", commits: 3}};
  const html = renderTaskMemory({...memory, view});
  assert.match(html, /评审与合入的源提交不同/);
  assert.match(html, /常驻目标/);
  assert.doesNotMatch(html, /<unsafe>|已上线/);
  const noProof = renderTaskMemory({...memory, view: {task_status: "completed", review_decision: "required"}});
  assert.match(noProof, /需要评审/);
  assert.doesNotMatch(noProof, /通过|合入审计|已上线/);
});
