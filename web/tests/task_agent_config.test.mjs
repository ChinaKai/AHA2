import test from "node:test";
import assert from "node:assert/strict";
import {readFile} from "node:fs/promises";
import {resolve} from "node:path";
import {pathToFileURL} from "node:url";

const root = resolve(import.meta.dirname, "..");
const {agyOfficialModelOptions, runtimeAccountPayload, runtimeBackendChoices} = await import(pathToFileURL(resolve(root, "build", "runtime_picker.js")).href);
const {
  agentConfigChanged,
  agentConfigSnapshot,
  agentSkillPatch,
  agentConfigSummary,
  defaultAgentEffort,
  effortLevelsForBackend,
  renderAgentConfigDialog,
  renderAgentConfigForm,
  validateAgentConfigInput,
} = await import(pathToFileURL(resolve(root, "build", "task_agents.js")).href);

const model = {id: "model-1", backend: "codex", source: "env", display_name: "Model 1", provider_name: "Env", default_reasoning_effort: "low"};
const skill = {
  id: "skill-1", package_slug: "review", scope: "global", name: "Review", description: "Review changes",
  instructions: "Review", version: 1, status: "active", enabled: true, auto_attach: false, created_at: "", updated_at: "",
};
const mcp = {
  id: "mcp-1", name: "Tools", description: "Tool set", transport: "http", enabled: true, builtin: false,
  auto_inject: false, created_at: "", updated_at: "",
};
const task = {
  id: "task-1", project_id: "project-1", workspace_id: "workspace-1", title: "Task", original_request: "",
  current_goal: "", status: "active", isolation: "inplace", collaboration_mode: "auto", max_agents: 3,
  knowledge_policy: "inherit", skill_ids: ["skill-1"], mcp_server_ids: ["mcp-1"], total_tokens: 0,
  created_at: "", updated_at: "",
};
const agent = {
  task_id: "task-1", agent_id: "main", role: "main", status: "idle", title: "Main", runtime_config_snapshot_id: "",
  inherit_main: false, backend: "codex", model_source: "env", model_id: "model-1", reasoning_effort: "high",
  filesystem: "workspace-write", approval: "never", proxy_enabled: false, fast_mode: false,
  runtime_config_valid: true, unread_count: 0, created_at: "", updated_at: "",
};

function createForm(overrides = {}) {
  return renderAgentConfigForm({
    prefix: "task",
    models: [model],
    accounts: [],
    skills: [skill],
    mcpServers: [mcp],
    projectID: "project-1",
    effort: "high",
    skillIDs: [],
    mcpIDs: [],
    fastMode: false,
    skillsBody: "skills-body",
    mcpBody: "mcp-body",
    mcpTotal: 1,
    ...overrides,
  });
}

function assertFieldOrder(html) {
  const markers = ["执行配置", "推理强度", "技能", "MCP 工具", "Fast 模式"];
  const positions = markers.map(marker => html.indexOf(marker));
  for (const [index, position] of positions.entries()) {
    assert.notEqual(position, -1, `missing ${markers[index]} in the shared Agent config`);
  }
  assert.deepEqual([...positions].sort((a, b) => a - b), positions, `field order drifted: ${markers.join(" -> ")}`);
}

test("create and detail render the same Agent config component in the same order", async () => {
  const create = createForm();
  const detail = renderAgentConfigDialog({task, agents: [agent], turns: [], memory: {task_id: "task-1", current_goal: ""}}, "main", [model], [], [skill], [mcp]);
  assertFieldOrder(create);
  assertFieldOrder(detail);
  const app = await readFile(resolve(root, "build", "app.js"), "utf8");
  assert.match(app, /renderAgentConfigForm\(\{/, "Create Task does not reuse the shared Agent config form");
  assert.match(app, /基本信息/);
  assert.match(app, /任务设置/);
  assert.match(create, /高级配置/);
  assert.match(detail, /高级配置/);
});

test("agy Official uses the Workspace catalog and preserves a saved model", () => {
  const managedModel = {...model, backend: "agy", source: "agy_native"};
  assert.deepEqual(runtimeBackendChoices([managedModel], []), []);
  assert.deepEqual(runtimeBackendChoices([managedModel], [], {}, true), ["agy"]);
  const selection = {backend: "agy", model_source: "agy_native", wire_model: "saved-id"};
  assert.deepEqual(runtimeBackendChoices([], [], selection), ["agy"]);
  const html = createForm({selection});
  assert.match(html, /<option value="agy_native" selected>agy Official<\/option>/);
  assert.match(html, /data-saved-model="saved-id" required><option value="saved-id" selected>/);
  assert.match(html, /id="task-env-model-field"[^>]* hidden/);
  assert.match(html, /class="agent-effort-field" hidden>.*id="task-effort" disabled/);
  assert.deepEqual(validateAgentConfigInput({backend: "agy", modelSource: "agy_native", modelID: "gemini-4-neon-high"}), []);

  const probe = {status: "ready", model_ids: ["current-id", "next-id"], current_model_id: "current-id"};
  const options = agyOfficialModelOptions(probe, "");
  assert.match(options, /^<option value="default" selected>CLI 当前模型 · current-id/);
  assert.match(options, /<option value="next-id" >next-id<\/option>/);
  assert.match(agyOfficialModelOptions(probe, "saved-id", "saved-id"), /value="saved-id" selected>saved-id（当前未检测到）/);
  assert.equal(agyOfficialModelOptions({status: "execution_failed"}, "saved-id", "next-id"),
    '<option value="saved-id" selected>saved-id</option>');
});

test("Official account modes use the same field and form payload", () => {
  const codex = {id: "codex-1", label: "Managed Codex", status: "ready", credential_configured: true};
  const agy = {id: "agy-1", label: "Managed agy", email: "user@example.test", credential_configured: true};
  const claude = {id: "claude-1", label: "Managed Claude", email: "user@example.test", status: "ready", credential_configured: true};
  for (const [backend, source, choices] of [
    ["codex", "official", ["workspace", "managed:codex-1"]],
    ["agy", "agy_native", ["workspace", "managed:agy-1"]],
    ["claude", "claude_native", ["workspace", "managed:claude-1"]],
  ]) {
    const selection = {...agent, backend, model_source: source};
    const create = createForm({selection, accounts: [codex], agyAccounts: [agy], claudeAccounts: [claude]});
    const detail = renderAgentConfigDialog({task, agents: [selection], turns: []}, "main", [model], [codex], [], [], [agy], [claude]);
    for (const html of [create, detail]) {
      const select = html.match(/<select name="account_choice"[^>]*>([\s\S]*?)<\/select>/)?.[1];
      assert.ok(select);
      assert.deepEqual([...select.matchAll(/<option value="([^"]+)/g)].map(match => match[1]), choices);
      assert.match(html, /使用该 Workspace 主机的 CLI 登录，不隔离/);
      assert.doesNotMatch(html, /管理账号/);
    }
    assert.deepEqual(runtimeAccountPayload(source, "workspace"), {account_mode: "workspace"});
  }
  assert.match(createForm(), /id="task-account-field"[^>]* hidden/);
  assert.deepEqual(runtimeAccountPayload("env", null), {});
  assert.deepEqual(runtimeAccountPayload("official", "managed:codex-1"), {account_mode: "managed", codex_account_id: "codex-1"});
  assert.deepEqual(runtimeAccountPayload("agy_native", "managed:agy-1"), {account_mode: "managed", agy_account_id: "agy-1"});
  assert.deepEqual(runtimeAccountPayload("claude_native", "managed:claude-1"), {account_mode: "managed", claude_account_id: "claude-1"});
  assert.throws(() => runtimeAccountPayload("official", ""));
});

test("detail keeps a deleted Official account visible and asks for a replacement", () => {
  for (const [backend, source, account] of [
    ["codex", "official", {codex_account_id: "deleted-codex"}],
    ["agy", "agy_native", {agy_account_id: "deleted-agy"}],
    ["claude", "claude_native", {claude_account_id: "deleted-claude"}],
  ]) {
    const saved = {...agent, backend, model_source: source, account_mode: "managed", ...account};
    const html = renderAgentConfigDialog({task, agents: [saved], turns: []}, "main", [model], [], [], []);
    const select = html.match(/<select name="account_choice"[^>]*>([\s\S]*?)<\/select>/)?.[1];
    assert.ok(select);
    const selected = select.match(/<option value="([^"]+)" selected>账号不可用<\/option>/)?.[1];
    assert.ok(selected, "the unavailable account is selected and can be submitted");
    const message = "当前账号不可用，请改选其他账号或使用工作区默认登录。";
    assert.ok(html.includes(message));
    assert.throws(() => runtimeAccountPayload(source, selected), {message});
  }
});

test("model and reasoning are visible, advanced folds start collapsed, and effort defaults to high", () => {
  const html = createForm();
  assert.match(html, /<option value="high" selected>/);
  assert.doesNotMatch(html, /<details[^>]*\bopen\b/, "a fold opened by default");
  assert.match(html, /data-advanced-summary>技能 0 · MCP 0 · Fast 关</);
  assert.match(html, /id="task-skills-fold"[\s\S]*未选择/);
  assert.match(html, /id="task-mcp-fold"[\s\S]*已选 0|id="task-mcp-fold"[\s\S]*未选择/);
  assert.match(html, /id="task-fast-fold"[\s\S]*Fast 模式/);
  assert.equal(defaultAgentEffort("codex"), "high");
  assert.equal(defaultAgentEffort("claude"), "high");
  assert.deepEqual(effortLevelsForBackend("claude"), ["low", "medium", "high", "xhigh", "max"]);
});

test("the detail dialog keeps the shared copy and reports selected Skills and MCP tools", () => {
  const html = renderAgentConfigDialog({task, agents: [agent], turns: [], memory: {task_id: "task-1", current_goal: ""}}, "main", [model], [], [skill], [mcp]);
  assert.match(html, /id="agent-config-skills-fold"[\s\S]*>技能<[\s\S]*已选 1</);
  assert.match(html, /id="agent-config-mcp-fold"[\s\S]*>MCP 工具<[\s\S]*已选 1</);
  assert.match(html, /name="mcp_server_ids" value="mcp-1" checked/);
  assert.doesNotMatch(html, /task_mcp_ids/, "detail still uses a second MCP field name");
  assert.match(html, /data-advanced-summary>技能 1 · MCP 1 · Fast 关</);
  assert.match(html, /<button type="button" data-close>取消<\/button>/);
  assert.match(html, /<button class="primary" value="default">保存 Agent 配置<\/button>/);
});

test("unchanged Agent settings omit skill_ids even with empty or partial controls", () => {
  assert.deepEqual(agentSkillPatch(["beta"], [], []), {});
  assert.deepEqual(agentSkillPatch(["hidden", "beta"], ["alpha", "beta"], ["beta"]), {});
  assert.deepEqual(agentSkillPatch(["beta", "alpha"], ["alpha", "beta"], ["alpha", "beta"]), {});
});

test("skill edits preserve uneditable bindings and distinguish an intentional clear", () => {
  assert.deepEqual(agentSkillPatch(["beta"], ["alpha", "beta"], []), {skill_ids: []});
  assert.deepEqual(agentSkillPatch(["hidden", "beta"], ["alpha", "beta"], []), {skill_ids: ["hidden"]});
  assert.deepEqual(agentSkillPatch(["hidden", "beta"], ["alpha", "beta"], ["alpha"]), {skill_ids: ["hidden", "alpha"]});
});

test("summary, snapshot and dirty comparison are stable and ignore identity fields", () => {
  assert.equal(agentConfigSummary(2, 3, true), "技能 2 · MCP 3 · Fast 开");
  assert.equal(agentConfigSummary(0, 0, false), "技能 0 · MCP 0 · Fast 关");
  assert.equal(agentConfigSnapshot({b: "2", a: ["y", "x"]}), "a=x,y&b=2");
  assert.equal(agentConfigSnapshot({agent_id: "main", start_mode: "immediate", b: "1"}), "b=1");
  assert.equal(agentConfigChanged("", "b=1"), false, "an unopened dialog has no baseline");
  assert.equal(agentConfigChanged("b=1", "b=1"), false);
  assert.equal(agentConfigChanged("b=1", "b=2"), true);
});

test("validation explains missing models, invalid effort and unavailable selections", () => {
  assert.deepEqual(
    validateAgentConfigInput({backend: "codex", modelSource: "env", modelID: "", reasoningEffort: "high", availableSkillIDs: [], availableMCPIDs: []}),
    ["请选择模型"],
  );
  const errors = validateAgentConfigInput({
    backend: "codex", modelSource: "env", modelID: "model-1", reasoningEffort: "ultra",
    skillIDs: ["missing-skill"], availableSkillIDs: ["skill-1"],
    mcpIDs: ["missing-mcp"], availableMCPIDs: ["mcp-1"],
  });
  assert.match(errors.join("\n"), /推理强度无效，可选值：low \/ medium \/ high \/ xhigh/);
  assert.match(errors.join("\n"), /所选技能不可用，请重新选择：missing-skill/);
  assert.match(errors.join("\n"), /所选 MCP 工具不可用，请重新选择：missing-mcp/);
  assert.deepEqual(
    validateAgentConfigInput({backend: "claude", modelSource: "claude_native", modelID: "claude-x", reasoningEffort: "max"}),
    [],
  );
});

test("the standalone Fast fold badge translates its on and off states", async () => {
  const i18n = await import(pathToFileURL(resolve(root, "build", "i18n.js")));
  try {
    i18n.applyLocale("en-US");
    assert.equal(i18n.tr("开"), "On");
    assert.equal(i18n.tr("关"), "Off");
  } finally {
    i18n.applyLocale("zh-CN");
  }
});
