import test from "node:test";
import assert from "node:assert/strict";
import {readFile} from "node:fs/promises";

const agents = new URL("../build/task_agents.js", import.meta.url);
const {renderTaskUsage, turnTokenUsage} = await import(agents);
const source = await readFile(agents, "utf8");
const {applyLocale} = await import(new URL(source.match(/from "(\.\/i18n\.js[^"]*)"/)[1], agents));

const summary = {
  total_tokens: 891570, uncached_input_tokens: 77587, cache_read_tokens: 800080, cache_write_tokens: 0,
  output_tokens: 13903, cache_hit_ratio: 0.9116, startup_ms: 523, model_active_ms: 220000,
  tool_wait_ms: 23000, effective_ms: 243000, basis: "model", model_tps: 63.2, effective_tps: 57.2,
  by_model: [{model_name: "<alpha>", backend: "agy", model_id: 'a"b', turn_count: 3, share: 1,
    total_tokens: 891570, uncached_input_tokens: 77587, cache_read_tokens: 800080, cache_write_tokens: 0, output_tokens: 13903}],
  by_agent: [{agent_id: "main", share: 0.8}, {agent_id: "<sub>", share: 0.2}],
};

test("task usage reports settled tokens and escapes model and agent details", () => {
  assert.equal(renderTaskUsage(undefined), "");
  const html = renderTaskUsage(summary);
  assert.match(html, /任务总用量.*891,570.*缓存命中率.*91.2%.*平均模型速度.*63.2 TPS/s);
  assert.match(html, /&lt;alpha&gt; · agy.*100.0%.*<progress.*3 轮.*非缓存输入 77,587.*缓存读 800,080.*输出 13,903/s);
  assert.match(html, /main.*80.0%.*&lt;sub&gt;.*20.0%.*启动.*523ms.*工具等待.*23s/s);
  assert.doesNotMatch(html, /<alpha>|<sub>|a"b|实时估算/);
  assert.equal(turnTokenUsage({input_tokens: 8909, cached_input_tokens: 169416}, "agy").input, 8909);
});

test("live rate replaces the average, then settles or falls back to effective speed", () => {
  const current = {estimated: true, basis: "model", model_tps: 18.25, model_active_ms: 1000, tool_wait_ms: 0};
  const live = renderTaskUsage({...summary, current});
  assert.match(live, /实时估算.*18.3 TPS.*本轮耗时/s);
  assert.doesNotMatch(live, /63.2 TPS|NaN/);
  assert.match(renderTaskUsage({...summary, current: {estimated: true}}), /实时估算.*— TPS/s);
  const fallback = {...summary, basis: "effective", model_active_ms: 0, tool_wait_ms: 0};
  assert.match(renderTaskUsage(fallback), /平均有效速度.*57.2 TPS.*工具等待.*—/s);
  applyLocale("en-US");
  try {
    assert.match(renderTaskUsage({...summary, current}), /Live estimate.*18.3 TPS.*By model.*By agent.*Tool wait/s);
    assert.match(renderTaskUsage(summary), /Avg. model.*63.2 TPS/s);
  } finally {
    applyLocale("zh-CN");
  }
});

test("missing or null breakdowns keep the usage bar and timing visible", () => {
  for (const empty of [null, undefined]) {
    const html = renderTaskUsage({...summary, by_model: empty, by_agent: empty});
    assert.match(html, /891,570.*63.2 TPS.*累计耗时/s);
    assert.doesNotMatch(html, /按模型|按 Agent|NaN/);
    assert.match(renderTaskUsage({...summary, by_agent: empty}), /按模型/);
    assert.match(renderTaskUsage({...summary, by_model: empty}), /按 Agent/);
  }
});

test("tool wait maximum uses the selected timing window, never a made-up item", () => {
  applyLocale("en-US");
  const settled = {...summary, longest_tool: "inbox_wait<probe>", longest_tool_ms: 20000};
  assert.match(renderTaskUsage(settled), /Longest tool wait.*inbox_wait&lt;probe&gt;.*20/);
  assert.doesNotMatch(renderTaskUsage({...settled,current:{estimated:true}}),/Longest tool wait/);
  applyLocale("zh-CN");
});
