// Browser regression for the knowledge vault. Drives the real bundle
// against a fixture API and covers: the two top tabs plus the fixed activity
// entry, one real directory tree rooted at global/projects, tree links, editor
// URIs, search scopes/deep links, activity recent/inbox/skills, mobile
// two-level navigation, overflow, axe, and the switch-off blocked landing
// (the main knowledge route never falls back to the legacy workspace).
import assert from "node:assert/strict";
import {createServer} from "node:http";
import {readFile, mkdir} from "node:fs/promises";
import {resolve, extname} from "node:path";
import {pathToFileURL} from "node:url";

const root = resolve(import.meta.dirname, "../..");
const tools = process.env.AHA_WEB_VALIDATION || resolve(root, ".tools/web-validation");
const playwrightModule = process.env.AHA_PLAYWRIGHT_MODULE || resolve(tools, "node_modules/playwright/index.mjs");
const axeSource = await readFile(process.env.AHA_AXE_SOURCE || resolve(tools, "node_modules/axe-core/axe.min.js"), "utf8");
const {chromium} = await import(pathToFileURL(playwrightModule));
const executablePath = process.env.AHA_BROWSER_EXECUTABLE;
const launchOptions = executablePath
  ? {executablePath, args: ["--no-sandbox"]}
  : await (async () => {
      const {default: binary} = await import(pathToFileURL(resolve(tools, "node_modules/@sparticuz/chromium/build/index.js")));
      return {executablePath: await binary.executablePath(), args: binary.args};
    })();
const screenshots = process.env.AHA_BROWSER_SCREENSHOT_DIR || resolve(tools, "screenshots");
await mkdir(screenshots, {recursive: true});

const now = "2026-11-14T10:00:00Z";
const GUIDE = {
  id: "knowledge-base-guide", title: "知识库使用指南", built_in: true,
  body: "## 内置 MCP 工具\n\n优先使用 aha2_knowledge。\n",
  outline: [{level: 2, text: "内置 MCP 工具", slug: "内置-mcp-工具"}],
  backlinks: [],
};
const DOC = {
  id: "doc-1", title: "构建指南", path: "projects/p1/guides/build.md",
  relative_path: "projects/p1/guides/build.md",
  absolute_path: "/srv/vault/项目 知识/projects/p1/guides/build.md",
  scope: "project", project_id: "p1", library_id: "project:p1", library_name: "Demo",
  type: "practice", status: "verified", helped_count: 7,
  body: "# 构建\n\n## 步骤\n\n运行 `make build`。\n\n参见 [[部署]]。\n",
  tags: ["build", "ops"], modified_at: now, is_index: false, system: false,
  outline: [{level: 1, text: "构建", slug: "build"}, {level: 2, text: "步骤", slug: "steps"}],
  backlinks: [{id: "doc-2", title: "发布检查", path: "projects/p1/guides/release.md"}],
  obsidian_ready: true, obsidian_file: "projects/p1/guides/build",
  obsidian_vault: "AHA2 Knowledge",
};
const INBOX_DOC = {...DOC, helped_count: 0, id: "inbox-1", title: "新想法", path: "projects/p1/inbox/idea.md", relative_path: "projects/p1/inbox/idea.md", absolute_path: "/srv/vault/项目 知识/projects/p1/inbox/idea.md", type: "practice", status: "unverified", tags: []};
// The outline deliberately omits `额外标题` (an older-index simulation), so
// index-based slug assignment would attach the real heading's id to the extra
// heading. `# 注释` is inside a fence and must never appear in the outline.
const FENCE_DOC = {
  ...DOC, id: "doc-fence", title: "围栏文档", path: "global/guides/fence.md",
  relative_path: "global/guides/fence.md", absolute_path: "/srv/vault/项目 知识/global/guides/fence.md",
  scope: "global", project_id: "", library_id: "global", library_name: "全局知识",
  body: "# 文档\n\n### 额外标题\n\n```bash\n# 注释\n```\n\n## 真标题\n\n正文。\n",
  outline: [{level: 1, text: "文档", slug: "kv-doc"}, {level: 2, text: "真标题", slug: "kv-real-title"}],
  backlinks: [], tags: [],
};
const DEEP_DOC = {
  ...DOC, id: "g-deep", title: "深入指南", path: "global/guides/advanced/deep.md",
  relative_path: "global/guides/advanced/deep.md", absolute_path: "/srv/vault/项目 知识/global/guides/advanced/deep.md",
  scope: "global", project_id: "", library_id: "global", library_name: "全局知识",
  obsidian_file: "global/guides/advanced/deep", backlinks: [], tags: [],
};
const G_OTHER_DOC = {
  ...DOC, id: "g-other", title: "参考资料", path: "global/reference/index.md",
  relative_path: "global/reference/index.md", absolute_path: "/srv/vault/项目 知识/global/reference/index.md",
  scope: "global", project_id: "", library_id: "global", library_name: "全局知识",
  obsidian_file: "global/reference/index", backlinks: [], tags: [],
};
// A directory page exactly as the rebuild writes it: hand-written intro plus the
// generated navigation block with vault-relative wikilinks.
const GENERATED_INDEX_DOC = {
  ...DOC, id: "g-gen-folder", title: "自动目录", path: "global/zz-generated/index.md",
  relative_path: "global/zz-generated/index.md", absolute_path: "/srv/vault/项目 知识/global/zz-generated/index.md",
  scope: "global", project_id: "", library_id: "global", library_name: "全局知识",
  type: "navigation", is_index: true, system: true,
  body: "# 自动目录\n\n手写导语。\n\n<!-- aha-vault:index:start -->\n## 文档\n\n- [[global/zz-generated/doc|生成文档]] — 自动补建的目录页。\n- [[global/guides/index|通用知识]] — 子目录。\n<!-- aha-vault:index:end -->\n",
  outline: [{level: 1, text: "自动目录", slug: "kv-doc"}, {level: 2, text: "文档", slug: "docs"}],
  backlinks: [], tags: [],
};
const GENERATED_DOC = {
  ...DOC, id: "g-gen-doc", title: "生成文档", path: "global/zz-generated/doc.md",
  relative_path: "global/zz-generated/doc.md", absolute_path: "/srv/vault/项目 知识/global/zz-generated/doc.md",
  scope: "global", project_id: "", library_id: "global", library_name: "全局知识",
  body: "# 生成文档\n\n这是自动目录里的目标文档。\n",
  outline: [{level: 1, text: "生成文档", slug: "生成文档"}],
  backlinks: [], tags: [],
};
const LONG_DOC = {
  ...DOC, id: "long-doc",
  title: "一个很长的知识库文档标题用来验证文档头按钮不会挤压标题并且标题能够独占整行自然换行",
  path: "global/guides/long-title.md", relative_path: "global/guides/long-title.md",
  absolute_path: "/srv/vault/项目 知识/global/guides/long-title.md",
  scope: "global", project_id: "", library_id: "global", library_name: "全局知识",
  obsidian_file: "global/guides/long-title", backlinks: [], tags: [],
};
const allTree = [{
  id: "g-index", title: "全局知识首页", path: "global/index.md", type: "navigation", status: "verified", scope: "global", is_index: true, system: true, children: [{
    id: "g-folder", title: "通用知识", path: "global/guides/index.md", type: "navigation", status: "verified", scope: "global", is_index: true, system: true,
    children: [
      {id: "g-doc", title: "全局指南", path: "global/guides/guide.md", type: "practice", status: "verified", scope: "global", is_index: false, system: false, children: []},
      {id: "g-sub", title: "进阶", path: "global/guides/advanced/index.md", type: "navigation", status: "verified", scope: "global", is_index: true, system: true,
        children: [
          {id: "g-deep", title: "深入指南", path: "global/guides/advanced/deep.md", type: "practice", status: "verified", scope: "global", is_index: false, system: false, children: []},
          {id: "g-level3", title: "深层目录", path: "global/guides/advanced/level3/index.md", type: "navigation", status: "verified", scope: "global", is_index: true, system: true, children: []},
        ]},
    ],
  }, {
    id: "g-other", title: "参考资料", path: "global/reference/index.md", type: "navigation", status: "verified", scope: "global", is_index: true, system: true,
    children: [{id: "g-other-doc", title: "参考手册", path: "global/reference/manual.md", type: "reference", status: "verified", scope: "global", is_index: false, system: false, children: []}],
  }, {
    id: "g-gen-folder", title: "自动目录", path: "global/zz-generated/index.md", type: "navigation", status: "verified", scope: "global", is_index: true, system: true,
    children: [{id: "g-gen-doc", title: "生成文档", path: "global/zz-generated/doc.md", type: "practice", status: "verified", scope: "global", is_index: false, system: false, children: []}],
  }, {
    // The API tree still carries inbox paths; the browser must filter them.
    id: "g-inbox", title: "收件箱", path: "global/inbox/index.md", type: "navigation", status: "unverified", scope: "global", is_index: true, system: true,
    children: [{id: "g-inbox-doc", title: "全局想法", path: "global/inbox/idea.md", type: "practice", status: "unverified", scope: "global", is_index: false, system: false, children: []}],
  }],
}, {
  id: "p-index", title: "Demo 索引", path: "projects/p1/index.md", type: "navigation", status: "verified", scope: "project", project_id: "p1", is_index: true, system: true, children: [{
    id: "p-guides", title: "指南", path: "projects/p1/guides/index.md", type: "navigation", status: "verified", scope: "project", project_id: "p1", is_index: true, system: true,
    children: Array.from({length: 28}, (_, index) => ({
      id: index === 0 ? "doc-1" : `doc-${index + 1}`,
      title: index === 0 ? "构建指南" : `项目文档 ${index + 1}`,
      path: index === 0 ? "projects/p1/guides/build.md" : `projects/p1/guides/doc-${index + 1}.md`,
      type: "practice", status: "verified", scope: "project", project_id: "p1", is_index: false, system: false, children: [],
    })),
  }, {
    id: "p-inbox", title: "收件箱", path: "projects/p1/inbox/index.md", type: "navigation", status: "unverified", scope: "project", project_id: "p1", is_index: true, system: true,
    children: [{id: "inbox-1", title: "新想法", path: "projects/p1/inbox/idea.md", type: "practice", status: "unverified", scope: "project", project_id: "p1", is_index: false, system: false, children: []}],
  }],
}];
const RECENT = [
  {id: "doc-1", title: "构建指南", path: "projects/p1/guides/build.md", type: "practice", status: "verified", scope: "project", project_id: "p1", library_id: "project:p1", library: "Demo", modified_at: now},
  {id: "inbox-1", title: "新想法", path: "projects/p1/inbox/idea.md", type: "practice", status: "unverified", scope: "project", project_id: "p1", library_id: "project:p1", library: "Demo", modified_at: "2026-11-13T08:00:00Z"},
];
const GLOBAL_RECENT = [
  {id: "g-doc", title: "全局指南", path: "global/guides/guide.md", type: "practice", status: "verified", scope: "global", library_id: "global", library: "全局知识", modified_at: now},
];
// Unknown content state stays visible by default and is labelled, while the
// timestamp-only row only appears after the explicit reveal switch.
const UNKNOWN_RECENT = [
  {id: "unknown-1", title: "状态未知", path: "global/guides/unknown.md", type: "practice", status: "verified", scope: "global", library_id: "global", library: "全局知识", modified_at: "2026-11-12T08:00:00Z", content_changed: true, change_kind: "unknown"},
];
const UNCHANGED_RECENT = [
  {id: "unchanged-1", title: "仅时间更新条目", path: "global/guides/unchanged.md", type: "practice", status: "verified", scope: "global", library_id: "global", library: "全局知识", modified_at: now, changed_at: "2026-11-10T08:00:00Z", content_changed: false, change_kind: "none"},
];
// The fixture diff is deliberately small but covers every rendered row kind:
// hunk header, context, remove and add with both line-number columns.
const DOC_DIFF = {
  available: true, baseline: "uncommitted", truncated: false, added: 1, removed: 1,
  lines: [
    {kind: "hunk", text: "@@ -1,5 +1,6 @@", old_no: 0, new_no: 0, old_start: 1, old_lines: 5, new_start: 1, new_lines: 6},
    {kind: "context", text: "# 构建", old_no: 1, new_no: 1},
    {kind: "context", text: "", old_no: 2, new_no: 2},
    {kind: "remove", text: "运行 make build。", old_no: 3, new_no: 0},
    {kind: "add", text: "运行 make build，然后执行 make test。", old_no: 0, new_no: 3},
    {kind: "context", text: "", old_no: 4, new_no: 4},
    {kind: "context", text: "参见 [[部署]]。", old_no: 5, new_no: 5},
  ],
};
const EMPTY_DIFF = {available: true, baseline: "uncommitted", truncated: false, added: 0, removed: 0, lines: []};
const UNAVAILABLE_DIFF = {available: false, reason: "知识库不是 git 仓库", truncated: false, added: 0, removed: 0, lines: []};
const GLOBAL_INBOX = {id: "g-inbox", title: "全局想法", path: "global/inbox/idea.md", type: "practice", status: "unverified", scope: "global", library_id: "global", library: "全局知识", modified_at: now};
const SEARCH = [
  {id: "doc-1", title: "构建指南", path: "projects/p1/guides/build.md", type: "practice", scope: "project", project_id: "p1", status: "verified", tags: ["build"], snippet: "运行 make build 构建项目", updated: now},
];
const LIBS = {ok: true, enabled: true, vault_ready: true, index_ready: true, vault_name: "AHA2 Knowledge", obsidian_vault: "AHA2 Knowledge", obsidian_ready: true, vault_path: "/srv/vault", rebuilt_at: now,
  libraries: [{id: "global", kind: "global", name: "全局知识", count: 1}, {id: "project:p1", kind: "project", name: "Demo", project_id: "p1", count: 28}],
  projects: [{id: "project:p1", kind: "project", name: "Demo", project_id: "p1", count: 28}], archives: [], orphans: 0};
const LONG_VAULT_PATH = "/srv/build/users/owner/knowledge-vault/项目知识库/一个很长的目录名称/用来验证桌面设置中的路径能够自然换行";
const SETTINGS = {ok: true, settings: {
  enabled: true, source: "database", vault_ready: true, vault_initialized: true, index_ready: true,
  vault_name: "AHA2 Knowledge", vault_path: LONG_VAULT_PATH, index_path: "/srv/build/users/owner/aha2/knowledge-vault-index.db",
  entry_count: 5, rebuilt_at: now,
}};
const GIT_STATUS = {
  available: true, initialized: false, branch: "main", current_branch: "main",
  remote: "", remote_full: "", remote_set: false, clean: true, changed: 0, tracking: false,
  ahead: 0, behind: 0, has_commits: false,
};

function bootstrap(off) {
  return `
const OFF = ${off};
const LIBS = ${JSON.stringify(LIBS)};
const REMOTE = location.search.includes("remote=1");
if (location.search.includes("obsidian=off")) LIBS.obsidian_ready = false;
const TREES = ${JSON.stringify({all: allTree})};
const DOC = ${JSON.stringify(DOC)};
const GUIDE = ${JSON.stringify(GUIDE)};
const INBOX_DOC = ${JSON.stringify(INBOX_DOC)};
const FENCE_DOC = ${JSON.stringify(FENCE_DOC)};
const DEEP_DOC = ${JSON.stringify(DEEP_DOC)};
const G_OTHER_DOC = ${JSON.stringify(G_OTHER_DOC)};
const GENERATED_INDEX_DOC = ${JSON.stringify(GENERATED_INDEX_DOC)};
const GENERATED_DOC = ${JSON.stringify(GENERATED_DOC)};
const LONG_DOC = ${JSON.stringify(LONG_DOC)};
const RECENT = ${JSON.stringify(RECENT)};
const GLOBAL_RECENT = ${JSON.stringify(GLOBAL_RECENT)};
const UNKNOWN_RECENT = ${JSON.stringify(UNKNOWN_RECENT)};
const UNCHANGED_RECENT = ${JSON.stringify(UNCHANGED_RECENT)};
const GLOBAL_INBOX = ${JSON.stringify(GLOBAL_INBOX)};
const SEARCH = ${JSON.stringify(SEARCH)};
const DOC_DIFF = ${JSON.stringify(DOC_DIFF)};
const EMPTY_DIFF = ${JSON.stringify(EMPTY_DIFF)};
const UNAVAILABLE_DIFF = ${JSON.stringify(UNAVAILABLE_DIFF)};
const OLD_KNOWLEDGE = [{id: "global-root", scope: "global", parent_id: "", is_index: true, type: "navigation", title: "Global index", slug: "index", body: "Global home.", status: "verified", confidence: .9, revision: 1, sort_order: 0, helped_count: 0, stale_count: 0, created_at: "${now}", updated_at: "${now}"}];
const SKILLS = [
  {key: "vault-skill:global:demo", id: "s1", slug: "demo", name: "Demo Skill", scope: "global", library: "全局知识", description: "构建技能", file_count: 3, relative_path: "skills/demo", absolute_path: "/srv/vault/skills/demo", open_path: "/srv/vault/skills/demo/SKILL.md", source: "vault", auto_attach: false, auto_attach_effective: false, auto_attach_confirmed: false, can_update: true, project_bound: true},
  {key: "vault-skill:project:p1:long-skill", id: "s2", slug: "long-skill", name: "一个名字非常长的技能包用来验证底部图标不会挤压标题和描述文字", scope: "project", project_id: "p1", library: "Demo", description: "这个技能描述也很长，用来确认三个图标位于卡片底部右侧时不会占用标题或描述的水平空间，并且卡片内部不会出现横向溢出。", file_count: 5, relative_path: "projects/p1/skills/long-skill", absolute_path: "/srv/vault/projects/p1/skills/long-skill", open_path: "/srv/vault/projects/p1/skills/long-skill/SKILL.md", source: "vault", auto_attach: false, auto_attach_effective: false, auto_attach_confirmed: false, can_update: true, project_bound: true},
];
window.__vaultSkillAutoCalls = [];
window.__vaultRequests = [];
window.__vaultTreeRequests = [];
window.__vaultRecentRequests = [];
window.__vaultInboxRequests = [];
window.__vaultHealthRequests = [];
window.__vaultDelays = {};
window.__vaultSettings = ${JSON.stringify(SETTINGS)};
if (OFF) {
  window.__vaultSettings.settings = {
    ...window.__vaultSettings.settings,
    enabled: false, configured: false, vault_initialized: false, vault_ready: false, index_ready: false, entry_count: 0,
    readiness: {
      status: "needs_migration", can_enable: false, default_enabled: false,
      switch_visible: true, rollback_allowed: true,
      message: "升级后需要先迁移旧知识库，或导入已有知识库，才能启用文件知识库。",
      missing: ["migration"],
      checks: [{id: "migration", status: "fail", message: "检测到旧知识库（3 条知识）"}],
    },
    legacy: {entries: 3, skills: 0, skill_packages: 0},
  };
}
window.__vaultGit = ${JSON.stringify(GIT_STATUS)};
window.__vaultRebuildCount = 0;
window.__vaultRebuildFail = false;
window.__vaultGitRemotePayload = null;
window.__vaultGitFailPush = false;
const failureParams = new URLSearchParams(location.search);
const triageFixture = failureParams.has("triage");
const triageGlobalInbox = [GLOBAL_INBOX];
if (triageFixture) {
  for (let number = 1; number <= 31; number++) {
    triageGlobalInbox.push({...GLOBAL_INBOX, id: "extra-inbox-" + number, path: "global/inbox/extra-" + number + ".md"});
  }
}
window.__triageCalls = [];
window.__draftWrites = [];
const removed = new Set();
const verified = new Set();
window.__vaultRecentFail = failureParams.get("failRecent") === "1";
window.__vaultInboxFail = failureParams.get("failInbox") === "1";
window.__vaultHealthFail = failureParams.get("failHealth") === "1";
window.__vaultDiffMode = failureParams.get("diff") || "";
const delay = async (kind, key) => {
  const milliseconds = Number(window.__vaultDelays?.[kind]?.[key] || 0);
  if (milliseconds > 0) await new Promise(resolve => setTimeout(resolve, milliseconds));
};
const json = (value, status = 200) => new Response(JSON.stringify(value), {status, headers: {"Content-Type": "application/json"}});
window.fetch = async (input, init = {}) => {
  const url = new URL(typeof input === "string" ? input : input.url, location.origin);
  const path = url.pathname;
  window.__vaultRequests.push(path + url.search);
  if (path === "/api/v1/auth/status") return json({authenticated: true, csrf_token: "csrf", owner: {id: "owner-1", username: "owner"}});
  if (path === "/api/v1/settings/general") return json({ok: true, general: {language: failureParams.get("language") || "zh-CN"}});
  if (path === "/api/v1/system") return json({system: {web_version: "v0.0.0.test", version: "v0.0.0.test", started_at: "${now}"}});
  if (path === "/api/v1/assistant") return json({assistant: {character: "gugugaga", name: "AHA", nickname: "AHA", enabled: false, pet_task_id: triageFixture ? "task_pet" : undefined}, messages: [], models: [], tools: []});
  if (init.method === "POST" && (path === "/api/v1/tasks" || (path.startsWith("/api/v1/tasks/task_pet/") && path.endsWith("/messages")))) window.__draftWrites.push(path);
  if (path === "/api/v1/tasks") return json({tasks: [], has_more: false, counts: {status: {}, project: {}, device: {}}});
  if (path === "/api/v1/tasks/task_pet") return json({task: {id: "task_pet", code: "pet", title: "小A", status: "waiting_user", project_id: "project_pet", workspace_id: "workspace_pet", created_at: "${now}", updated_at: "${now}"}, turns: [], agents: [{agent_id: "main", role: "main", title: "Main", status: "idle", runtime_config_valid: true}], event_cursor: 0});
  if (path === "/api/v1/tasks/task_pet/agents/main/conversation") return json({conversation: {items: [], has_more: false, latest_sequence: 0}});
  if (path === "/api/v1/projects") return json({projects: [{id: "p1", name: "Demo", project_type: "folder"}], has_more: false});
  if (path === "/api/v1/workspaces") return json({workspaces: []});
  if (path === "/api/v1/events") return json({events: [], cursor: 0});
  if (path === "/api/v1/knowledge-vault/libraries") return OFF && !window.__vaultSettings.settings.enabled ? json({ok: false, error: "knowledge_vault_disabled"}, 404) : json(LIBS);
  if (path === "/api/v1/knowledge-vault/open-info") return json({ok: true, open_available: !REMOTE, vault_path: LIBS.vault_path});
  if (path === "/api/v1/knowledge-vault/tree") {
    const library = url.searchParams.get("library") || "all";
    window.__vaultTreeRequests.push(library);
    await delay("tree", library);
    return json({ok: true, enabled: true, index_ready: true, library, count: (TREES[library] || []).length, nodes: TREES[library] || []});
  }
  const docPrefix = "/api/v1/knowledge-vault/doc/";
  if (path.startsWith(docPrefix) && init.method === "POST") {
    const [id, action] = path.slice(docPrefix.length).split("/");
    const {path: source} = JSON.parse(init.body);
    window.__triageCalls.push({id, action, source, csrf: new Headers(init.headers).get("X-CSRF-Token")});
    if (window.__holdTriage) await new Promise(resolve => { window.__releaseTriage = resolve; });
    if (window.__failTriage) return json({ok: false, error: "triage_failed", message: "写入失败"}, 500);
    if (action === "verify") verified.add(id);
    if (action === "archive") removed.add(id);
    return json({ok: true, path: action === "archive" ? "archive/" + source : source});
  }
  if (path.startsWith(docPrefix) && path.endsWith("/diff")) {
    if (window.__vaultDiffMode === "empty") return json({ok: true, enabled: true, diff: EMPTY_DIFF});
    if (window.__vaultDiffMode === "unavailable") return json({ok: true, enabled: true, diff: UNAVAILABLE_DIFF});
    if (window.__vaultDiffMode === "error") return json({ok: false, error: "knowledge_vault_document_diff_failed"}, 500);
    return json({ok: true, enabled: true, diff: DOC_DIFF});
  }
  if (path.startsWith("/api/v1/knowledge-vault/doc/")) {
    const id = decodeURIComponent(path.slice("/api/v1/knowledge-vault/doc/".length));
    if (id === GUIDE.id) return json({ok: true, doc: GUIDE});
    if (id === "doc-fence") return json({ok: true, doc: FENCE_DOC});
    if (id === "g-deep") return json({ok: true, doc: DEEP_DOC});
if (id === "g-other") return json({ok: true, doc: G_OTHER_DOC});
    if (id === "g-gen-folder") return json({ok: true, doc: GENERATED_INDEX_DOC});
    if (id === "g-gen-doc") return json({ok: true, doc: GENERATED_DOC});
    if (id === "long-doc") return json({ok: true, doc: LONG_DOC});
    if (triageFixture && id === "g-doc") return json({ok: true, doc: {...DEEP_DOC, id, title: "错误的全局指南", status: "wrong"}});
    if (triageFixture && id === "doc-1") return json({ok: true, doc: {...DOC, status: verified.has(id) ? "verified" : "stale"}});
    if (id === "doc-1" || id === "doc-2" || id.startsWith("doc-") || id === "g-doc" || id === "g-index" || id === "g-folder" || id === "g-sub" || id === "g-other" || id === "p-index" || id === "p-guides") return json({ok: true, doc: DOC});
    if (id === "inbox-1") return json({ok: true, doc: INBOX_DOC});
    return json({ok: false, error: "knowledge_vault_document_not_found"}, 404);
  }
  if (path === "/api/v1/knowledge-vault/search") {
    const results = url.searchParams.get("q") === "aha2_knowledge" ? [{id: GUIDE.id, title: GUIDE.title, built_in: true}] : SEARCH;
    return json({ok: true, enabled: true, index_ready: true, results});
  }
  if (path === "/api/v1/knowledge-vault/health") {
    window.__vaultHealthRequests.push("all");
    if (window.__vaultHealthFail) return json({ok: false, error: "health_unavailable"}, 500);
    const pending_items = failureParams.has("emptyHealth") ? [] : failureParams.has("legacyHealth") ? [
      {id: "legacy-1", title: "旧库部署说明", scope: "project", project_id: "p1", space: "Demo", status: "wrong", helped_count: 4, source: "legacy"},
    ] : [
      {id: "g-doc", title: "错误的全局指南", scope: "global", space: "global", status: "wrong", helped_count: 0},
      {id: "doc-1", title: "构建指南", scope: "project", project_id: "p1", space: "Demo", status: "stale", helped_count: 7},
    ];
    const pending = pending_items.filter(item => !verified.has(item.id) && !removed.has(item.id));
    return json({ok: true, entries: 42, pending: pending.length, helped: 7, inbox: 1 + triageGlobalInbox.length - removed.size, helped_partial: false, failed: 0, pending_items: pending,
      spaces: [{scope: "project", project_id: "p1", name: "Demo"}]});
  }
  if (path === "/api/v1/knowledge-vault/recent") {
    const project = url.searchParams.get("project") || "";
    const includeUnchanged = url.searchParams.get("include_unchanged") === "true";
    window.__vaultRecentRequests.push(includeUnchanged ? "all+unchanged" : (project || "all"));
    if (failureParams.has("holdRecent") || window.__holdTriageRecent) await new Promise(resolve => { window.__releaseVaultRecent = resolve; });
    await delay("recent", project || "all");
    if (window.__vaultRecentFail) return json({ok: false, error: "recent_unavailable", message: "最近更新加载失败"}, 500);
    const items = project ? RECENT : [...RECENT, ...GLOBAL_RECENT, ...UNKNOWN_RECENT, ...(includeUnchanged ? UNCHANGED_RECENT : [])];
    return json({ok: true, enabled: true, index_ready: true, items});
  }
  if (path === "/api/v1/knowledge-vault/inbox") {
    const project = url.searchParams.get("project") || "";
    window.__vaultInboxRequests.push(project || "all");
    await delay("inbox", project || "all");
    if (window.__vaultInboxFail) return json({ok: false, error: "inbox_unavailable", message: "待整理加载失败"}, 500);
    return project
      ? json({ok: true, enabled: true, index_ready: true, count: 1, counts: [{library_id: "project:p1", library: "Demo", project_id: "p1", count: 1}], items: [RECENT[1]]})
      : json({ok: true, enabled: true, index_ready: true, count: 1 + triageGlobalInbox.length - removed.size, counts: [{library_id: "global", library: "全局知识", count: triageGlobalInbox.length}, {library_id: "project:p1", library: "Demo", project_id: "p1", count: removed.has("inbox-1") ? 0 : 1}], items: [RECENT[1], ...triageGlobalInbox].filter(item => !removed.has(item.id))});
  }
  if (path === "/api/v1/knowledge-vault/skills/auto-attach" && String(init.method || "GET").toUpperCase() === "PUT") {
    const body = JSON.parse(init.body || "{}");
    window.__vaultSkillAutoCalls.push(body);
    if (body.auto_attach && String(body.key).includes(":global:") && !body.confirm_global) {
      return json({ok: false, error: "global_confirmation_required"}, 409);
    }
    const target = SKILLS.find(item => item.key === body.key);
    if (!target) return json({ok: false, error: "vault_skill_not_found"}, 404);
    target.auto_attach = Boolean(body.auto_attach);
    target.auto_attach_confirmed = Boolean(body.confirm_global);
    target.auto_attach_effective = target.auto_attach;
    return json({ok: true, skill: target});
  }
  if (path.endsWith("/manifest")) {
    return decodeURIComponent(path).includes("vault-skill:global:demo")
      ? json({content: "---\\nname: Demo Skill\\n---\\n# Raw SKILL.md"})
      : json({error: "vault_skill_not_found"}, 404);
  }
  if (path === "/api/v1/knowledge-vault/skills") return json({ok: true, enabled: true, index_ready: true, runtime_read: true, bound_project_ids: ["p1"], skills: SKILLS.map(item => ({...item}))});
  if (path === "/api/v1/knowledge") return json({knowledge: OLD_KNOWLEDGE, proposals: [], review_settings: {auto_approve: false}, has_more: false});
  if (path === "/api/v1/knowledge/legacy-1") return json({knowledge: {id: "legacy-1", title: "旧库部署说明", scope: "project", project_id: "p1",
    type: "practice", status: "stale", feedback_state: "wrong", helped_count: 4, body: "旧库正文", updated_at: "${now}"}});
  if (path === "/api/v1/knowledge/libraries") return json({libraries: []});
  if (path === "/api/v1/knowledge/indexes") return json({indexes: []});
  if (path === "/api/v1/knowledge/proposals") return json({proposals: [], total: 0, page: 1, pages: 0, has_more: false});
  if (path === "/api/v1/settings/knowledge-vault") {
    if (String(init.method || "GET").toUpperCase() === "PUT") {
      const body = JSON.parse(init.body || "{}");
      window.__vaultSettings.settings.enabled = Boolean(body.enabled);
    }
    return json(window.__vaultSettings);
  }
  if (path === "/api/v1/settings/knowledge-vault/import" || path === "/api/v1/settings/knowledge-vault/migrate") {
    const importing = path.endsWith("/import");
    if (importing) window.__importInput = JSON.parse(init.body);
    window.__vaultSettings = ${JSON.stringify(SETTINGS)};
    return json({...window.__vaultSettings, import: {indexed_entries: 5, project_count: 1},
      migration: {verified_entries: 3, verified_skills: 0, backup_path: "/srv/backup"}});
  }
  if (path === "/api/v1/settings/knowledge-vault/init") {
    window.__vaultSettings = ${JSON.stringify(SETTINGS)};
    return json({ok: true, settings: window.__vaultSettings.settings, created: [], skipped: [], samples: 0, rebuild: {entries: 5, rebuilt_at: "${now}"}});
  }
  if (path === "/api/v1/settings/knowledge-vault/rebuild") {
    window.__vaultRebuildCount += 1;
    if (window.__vaultRebuildFail) return json({ok: false, error: "rebuild_failed", message: "磁盘只读"}, 500);
    window.__vaultSettings.settings.entry_count = 7;
    window.__vaultSettings.settings.rebuilt_at = "2026-11-14T13:38:42Z";
    return json({ok: true, settings: window.__vaultSettings.settings, rebuild: {entries: 7, rebuilt_at: "2026-11-14T13:38:42Z"}});
  }
  if (path === "/api/v1/knowledge-vault/git/status") return json({ok: true, git: window.__vaultGit});
  if (path === "/api/v1/knowledge-vault/git/init") {
    Object.assign(window.__vaultGit, {
      initialized: true, has_commits: true, clean: true, changed: 0,
      last_commit: "1a2b3c4", last_commit_message: "Initialize AHA2 knowledge vault", last_commit_at: "${now}",
    });
    return json({ok: true, git: window.__vaultGit, message: "Git 仓库已初始化并完成首次提交", created: true});
  }
  if (path === "/api/v1/knowledge-vault/git/remote") {
    const body = JSON.parse(init.body || "{}");
    window.__vaultGitRemotePayload = body;
    if (String(body.remote || "").includes(";")) {
      return json({ok: false, error: "invalid_git_remote", message: "SSH remote 格式无效：请使用 git@host:path 或 ssh://user@host/path"}, 400);
    }
    if (body.remote) {
      window.__vaultGit.remote = "git@example.com:…";
      window.__vaultGit.remote_full = body.remote;
      window.__vaultGit.remote_set = true;
    }
    if (body.branch) window.__vaultGit.branch = body.branch;
    return json({ok: true, git: window.__vaultGit, message: "SSH remote 与分支已保存"});
  }
  if (path === "/api/v1/knowledge-vault/git/commit") {
    const body = JSON.parse(init.body || "{}");
    Object.assign(window.__vaultGit, {
      clean: true, changed: 0, has_commits: true, ahead: (window.__vaultGit.ahead || 0) + 1,
      last_commit: "5e6f7a8", last_commit_message: body.message || "Update knowledge vault from AHA2 Web", last_commit_at: "${now}",
    });
    return json({ok: true, git: window.__vaultGit, message: "已提交 5e6f7a8"});
  }
  if (path === "/api/v1/knowledge-vault/git/pull") {
    if (!window.__vaultGit.clean) return json({ok: false, error: "git_worktree_dirty", message: "git worktree has uncommitted changes"}, 409);
    window.__vaultGit.behind = 0;
    return json({ok: true, git: window.__vaultGit, message: "已拉取远程更新"});
  }
  if (path === "/api/v1/knowledge-vault/git/push") {
    if (window.__vaultGitFailPush) return json({ok: false, error: "git_push_rejected", message: "git push 失败：remote rejected"}, 409);
    Object.assign(window.__vaultGit, {ahead: 0, tracking: true});
    return json({ok: true, git: window.__vaultGit, message: "已推送到远程"});
  }
  if (path === "/api/v1/knowledge-vault/git/sync") {
    if (!window.__vaultGit.clean) return json({ok: false, error: "git_worktree_dirty", message: "git worktree has uncommitted changes"}, 409);
    Object.assign(window.__vaultGit, {ahead: 0, behind: 0, tracking: true, last_sync_at: "2026-11-14T14:00:00Z"});
    return json({ok: true, git: window.__vaultGit, message: "已同步"});
  }
  if (path.startsWith("/api/v1/")) return json({});
  return json({});
};
window.EventSource = class { constructor() {} close() {} addEventListener() {} };
window.confirm = () => true;
`;
}

const pageHTML = fixture => `<!doctype html><html lang="zh-CN"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>AHA2</title><link rel="stylesheet" href="/styles.css"></head><body><div id="app"></div><div id="app-status" class="visually-hidden" role="status" aria-live="polite" aria-atomic="true"></div><script src="${fixture}"></script><script type="module" src="/app.js"></script></body></html>`;
const mime = {".js": "text/javascript", ".css": "text/css", ".html": "text/html", ".svg": "image/svg+xml", ".png": "image/png", ".ico": "image/x-icon"};
const server = createServer(async (request, response) => {
  const pathname = new URL(request.url, "http://localhost").pathname;
  try {
    if (pathname === "/" || pathname === "/index.html") return response.end(pageHTML("/fixture.js"));
    if (pathname === "/off" || pathname === "/off/") return response.end(pageHTML("/off/fixture.js"));
    if (pathname === "/fixture.js" || pathname === "/off/fixture.js") {
      response.setHeader("Content-Type", "text/javascript");
      return response.end(bootstrap(pathname.startsWith("/off")));
    }
    const data = await readFile(resolve(root, "web", "build", pathname.slice(1)));
    response.setHeader("Content-Type", mime[extname(pathname)] || "application/octet-stream");
    response.end(data);
  } catch {
    response.writeHead(404).end();
  }
});
await new Promise(resolve => server.listen(0, "127.0.0.1", resolve));
const url = `http://127.0.0.1:${server.address().port}`;

async function axe(page, label) {
  await page.addScriptTag({content: axeSource});
  const result = await page.evaluate(async () => {
    const root = document.querySelector(".knowledge-vault") || document.querySelector("#app");
    return await window.axe.run(root, {resultTypes: ["violations"]});
  });
  const bad = result.violations.filter(item => item.impact === "critical" || item.impact === "serious");
  assert.deepEqual(bad.map(item => ({id: item.id, impact: item.impact, nodes: item.nodes.length})), [], `${label}: axe critical/serious violations`);
  assert.equal(result.violations.find(item => item.id === "button-name")?.nodes.length || 0, 0, `${label}: button-name`);
  assert.equal(result.violations.find(item => item.id === "aria-required-children")?.nodes.length || 0, 0, `${label}: aria-required-children`);
  console.log(`axe ${label}: ${result.violations.length} violation types, 0 critical/serious, 0 button-name, 0 aria-required-children`);
}

async function assertHealthSummaryAlignment(page, label, rowCount) {
  const items = await page.locator(".kv-health-summary > li").evaluateAll(nodes => nodes.map(item => {
    const range = document.createRange();
    range.selectNodeContents(item.querySelector("button") || item);
    const {top, height} = range.getBoundingClientRect();
    return {left: item.getBoundingClientRect().left, center: top + height / 2, height};
  }));
  assert.equal(items.length, 4, `${label}: all four stats are present`);
  assert.ok(items.every(item => item.height > 0), `${label}: all four stats are visible`);
  // The horizontal position resets on wrap, independently of vertical alignment.
  const rows = [[]];
  for (const [index, item] of items.entries()) {
    if (index > 0 && item.left <= items[index - 1].left) rows.push([]);
    rows.at(-1).push(item.center);
  }
  const centers = rows.map(row => row.map(center => center.toFixed(2)).join(", ")).join(" | ");
  const spread = Math.max(...rows.map(row => Math.max(...row) - Math.min(...row)));
  assert.equal(rows.length, rowCount, `${label}: text centers by row (px): ${centers}`);
  assert.ok(spread <= 2, `${label}: text centers (px): ${centers}, max row spread ${spread.toFixed(2)}px`);
  console.log(`health summary ${label}: text centers (px): ${centers}, max row spread ${spread.toFixed(2)}px`);
}

async function checkHealthSummaryStates(page, label, rowCount) {
  const pending = page.locator('[data-kv-activity-stat="pending"]');
  const inbox = page.locator('[data-kv-activity-stat="inbox"]');
  await assertHealthSummaryAlignment(page, label, rowCount);
  await pending.hover();
  assert.equal(await pending.evaluate(button => button.matches(":hover")), true);
  await assertHealthSummaryAlignment(page, `${label} hover`, rowCount);
  await page.mouse.move(0, 0);
  await pending.focus();
  await page.keyboard.press("Tab");
  assert.equal(await inbox.evaluate(button => button.matches(":focus-visible") && parseFloat(getComputedStyle(button).outlineWidth) > 0), true);
  await assertHealthSummaryAlignment(page, `${label} focus-visible`, rowCount);
}

async function expandGlobalTree(page) {
  await page.locator('[data-kv-toggle="g-index"]').click();
  await page.waitForSelector('[data-kv-toggle="g-folder"]');
  await page.locator('[data-kv-toggle="g-folder"]').click();
  await page.waitForSelector('a[data-kv-doc="g-doc"]');
}

async function expandProjectTree(page) {
  await page.locator('[data-kv-toggle="vault-dir:projects"]').click();
  await page.waitForSelector('[data-kv-toggle="p-index"]');
  await page.locator('[data-kv-toggle="p-index"]').click();
  await page.waitForSelector('[data-kv-toggle="p-guides"]');
  await page.locator('[data-kv-toggle="p-guides"]').click();
  await page.waitForSelector('a[data-kv-doc="doc-1"]');
}

let browser;
try {
  browser = await chromium.launch({executablePath, args: ["--no-sandbox"], headless: true});
  const page = await browser.newPage({viewport: {width: 1280, height: 900}, locale: "zh-CN"});
  await page.context().grantPermissions(["clipboard-read", "clipboard-write"]);
  const errors = [];
  page.on("pageerror", error => errors.push(error.message));
  await page.goto(url, {waitUntil: "networkidle"});
  const libraryReads = () => page.evaluate(() => window.__vaultRequests.filter(path => path === "/api/v1/knowledge-vault/libraries").length);
  const beforeKnowledge = await libraryReads();
  await page.evaluate(() => document.querySelector("[data-view=knowledge]")?.click());
  await page.waitForSelector(".knowledge-vault .kv-tab", {timeout: 15000});

  assert.equal(await libraryReads() - beforeKnowledge, 1, "the route and page must not both fetch libraries");

  // Only knowledge and skills remain at the top level; recent and the inbox
  // moved into the activity page.
  const tabs = await page.locator(".kv-tabs .kv-tab").allTextContents();
  assert.deepEqual(tabs.map(text => text.trim()), ["知识", "技能"]);
  assert.equal(await page.locator(".kv-tabs .kv-tab").count(), 2);
  assert.equal(await page.locator('[data-kv-tab-button="recent"], [data-kv-tab-button="inbox"]').count(), 0, "recent/inbox tabs are gone");
  assert.equal(await page.locator("[data-knowledge-scope]").count(), 0, "old knowledge tabs are gone");
  assert.equal(await page.locator("text=待审提案").count(), 0);

  // Entering the knowledge base selects the fixed activity entry and shows a
  // real page, not the old blank "select a document" pane.
  await page.waitForSelector(".kv-activity");
  assert.equal((await page.locator("#kv-activity-title").textContent()).trim(), "动态与更新");
  assert.equal(await page.locator("[data-kv-activity]").getAttribute("aria-current"), "page");
  assert.equal(await page.locator("[data-kv-activity]").evaluate(element => element.classList.contains("selected")), true);
  assert.equal(await page.locator("text=从左侧选择文档").count(), 0, "the default page is not the empty reader");
  await page.waitForSelector(".kv-health-summary");
  assert.deepEqual(await page.locator(".kv-health-summary li").allTextContents(), ["总条目 42 条", "待修订 2 条", "有帮助 7 次", "待整理 2 条"]);
  await checkHealthSummaryStates(page, "1280px", 1);
  assert.deepEqual(await page.locator(".kv-activity-tabs [role=tab]").allTextContents(), ["待修订 2", "待整理 2", "最近更新"]);
  assert.equal(await page.locator("[data-kv-activity] .kv-count").textContent(), "4");
  assert.match(await page.locator("[data-kv-activity]").getAttribute("title"), /待修订 2 条 · 待整理 2 条/);
  const pending = page.locator('section[aria-labelledby="kv-activity-tab-pending"]');
  assert.match(await pending.innerText(), /错误的全局指南[\s\S]*全局知识[\s\S]*错误[\s\S]*构建指南[\s\S]*Demo[\s\S]*过时/);
  await page.locator('[data-kv-activity-tab="recent"]').click();
  await page.waitForSelector(".kv-feed-day");
  assert.match(await page.locator(".kv-feed").innerText(), /构建指南[\s\S]*Demo[\s\S]*全局指南[\s\S]*全局知识/);

  // Directory header: one direction-arrow collapse control on the left, a
  // clearly labeled files-mode pill on the right, and three local open
  // actions plus copy on their own row. Remote sessions are checked below.
  await page.waitForFunction(() => document.querySelectorAll(".kv-panel-tools .kv-open").length === 3);
  const panelHead = page.locator(".kv-panel-head");
  assert.equal(await panelHead.locator("[data-kv-sidebar-toggle]").count(), 1, "only the arrow collapses the sidebar");
  assert.equal(await panelHead.locator("[data-kv-files-toggle]").getAttribute("aria-pressed"), "false");
  assert.equal((await panelHead.locator("[data-kv-files-toggle]").innerText()).trim(), "文件模式");
  assert.equal(await page.locator(".kv-files-mode.kv-sidebar-toggle").count(), 0, "the files switch is not styled as a second collapse button");
  const headGeometry = await page.evaluate(() => {
    const box = selector => document.querySelector(selector).getBoundingClientRect();
    const collapse = box(".kv-panel-head [data-kv-sidebar-toggle]");
    const files = box(".kv-panel-head [data-kv-files-toggle]");
    const tools = box(".kv-panel-tools");
    const head = box(".kv-panel-head");
    const panel = box(".kv-tree-panel");
    return {
      collapse, files, tools, head, panel,
      toolsCount: document.querySelectorAll(".kv-panel-tools .kv-open").length,
      overflow: document.documentElement.scrollWidth - window.innerWidth,
    };
  });
  assert.ok(headGeometry.collapse.right <= headGeometry.files.left + 1, "the arrow and the files pill sit on opposite ends");
  assert.ok(headGeometry.files.width > headGeometry.collapse.width + 15, "the files switch is a labeled pill, not a square icon");
  assert.ok(headGeometry.tools.top >= headGeometry.head.bottom - 1, "directory open actions have their own row");
  assert.ok(headGeometry.tools.right <= headGeometry.panel.right + 1, "directory actions stay inside the sidebar");
  assert.ok(headGeometry.overflow <= 1, "the directory header does not overflow the page");
  const directoryTools = await page.locator(".kv-panel-tools .kv-open").evaluateAll(nodes => nodes.map(node => ({
    tag: node.tagName,
    label: node.getAttribute("aria-label"),
    href: node.getAttribute("href"),
    reveal: node.getAttribute("data-kv-reveal"),
    copy: node.getAttribute("data-kv-copy"),
  })));
  assert.deepEqual(directoryTools.map(item => item.label), ["在本地 VSCode 打开", "在 Obsidian 打开", "复制目录路径"]);
  assert.equal(await page.locator(".kv-panel-tools [data-kv-reveal]").count(), 0, "the directory header has no file-manager entry");
  assert.ok(directoryTools.every(item => item.reveal === null));
  assert.equal(directoryTools[0].href, "vscode://file/srv/vault", "VSCode opens the vault folder");
  assert.equal(directoryTools[1].href, "obsidian://open?vault=AHA2%20Knowledge&file=", "Obsidian opens the vault root");
  assert.equal(directoryTools[2].copy, "/srv/vault");
  await axe(page, "knowledge directory header");

  // The pill switches the panel to the real file directory and back without
  // touching the collapse state.
  await page.locator("[data-kv-files-toggle]").click();
  await page.waitForSelector(".kv-files-path");
  assert.equal(await page.locator("[data-kv-files-toggle]").getAttribute("aria-pressed"), "true");
  assert.equal(await page.locator(".knowledge-vault").getAttribute("data-kv-sidebar-collapsed"), "false", "files mode never collapses the sidebar");
  assert.match(await page.locator(".kv-files-path").innerText(), /vault 根目录/);
  await page.locator("[data-kv-files-toggle]").click();
  await page.waitForSelector(".kv-tree-list");
  assert.equal(await page.locator("[data-kv-files-toggle]").getAttribute("aria-pressed"), "false");

  // Timestamp-only rows are hidden until the owner asks for them, and an
  // unknown content state stays visible with an explicit label.
  const recentToggle = page.locator("[data-kv-recent-unchanged]");
  assert.equal(await recentToggle.getAttribute("aria-pressed"), "false");
  assert.equal((await recentToggle.innerText()).trim(), "显示仅时间更新");
  assert.ok((await recentToggle.boundingBox()).height < 36, "the timestamp toggle takes less space than a standard button");
  assert.equal(await page.locator('.kv-feed [data-kv-preview="unchanged-1"]').count(), 0, "timestamp-only rows are hidden by default");
  assert.match(await page.locator('.kv-feed [data-kv-preview="unknown-1"] .kv-feed-main').innerText(), /变更未知/);
  await recentToggle.click();
  await page.waitForSelector('.kv-feed [data-kv-preview="unchanged-1"]');
  assert.equal(await page.locator("[data-kv-recent-unchanged]").getAttribute("aria-pressed"), "true");
  assert.equal((await page.locator("[data-kv-recent-unchanged]").innerText()).trim(), "隐藏仅时间更新");
  assert.match(await page.locator('.kv-feed [data-kv-preview="unchanged-1"] .kv-feed-main').innerText(), /仅时间更新/);
  assert.ok(await page.evaluate(() => window.__vaultRecentRequests.includes("all+unchanged")), "the switch requests include_unchanged");
  await page.locator("[data-kv-recent-unchanged]").click();
  await page.waitForFunction(() => !document.querySelector('.kv-feed [data-kv-preview="unchanged-1"]'));
  assert.equal(await page.locator("[data-kv-recent-unchanged]").getAttribute("aria-pressed"), "false", "the switch returns to the content-only feed");
  await page.locator('[data-kv-activity-stat="inbox"]').click();
  await page.waitForSelector(".kv-inbox-group");
  assert.match(await page.locator(".kv-inbox").innerText(), /2 条待整理[\s\S]*全局知识[\s\S]*1 条[\s\S]*global\/inbox\/idea\.md[\s\S]*Demo[\s\S]*1 条[\s\S]*projects\/p1\/inbox\/idea\.md/);

  await page.locator('[data-kv-activity-tab="recent"]').click();
  // Recent rows keep the diff preview and use 打开正本 to enter the reader.
  const routeBeforePreview = await page.evaluate(() => location.hash);
  await page.locator('.kv-feed [data-kv-preview="doc-1"]').click();
  await page.waitForSelector(".kv-preview-panel .kv-diff .kv-diff-hunk", {timeout: 5000});
  assert.equal(await page.evaluate(() => location.hash), routeBeforePreview, "opening the preview does not change the route");
  assert.equal((await page.locator("#kv-preview-title").textContent()).trim(), "构建指南");
  assert.match(await page.locator(".kv-preview-meta").innerText(), /projects\/p1\/guides\/build\.md/);
  assert.match(await page.locator(".kv-preview-meta").innerText(), /2026/);
  // The default view is the latest change, not the current body.
  assert.equal(await page.locator('[data-kv-preview-tab="diff"]').getAttribute("aria-pressed"), "true");
  assert.equal(await page.locator('[data-kv-preview-tab="full"]').getAttribute("aria-pressed"), "false");
  assert.match(await page.locator(".kv-diff-meta").innerText(), /未提交改动/);
  assert.match(await page.locator(".kv-diff-meta").innerText(), /\+1 −1/);
  assert.match(await page.locator(".kv-diff-hunk").innerText(), /@@ -1,5 \+1,6 @@/);
  assert.match(await page.locator(".kv-diff-remove").innerText(), /运行 make build。/);
  assert.match(await page.locator(".kv-diff-add").innerText(), /运行 make build，然后执行 make test。/);
  assert.equal(await page.locator(".kv-preview-body.markdown-body").count(), 0, "the change view hides the full text");
  // 全文 switches back to the existing markdown body, and 变化 returns.
  await page.locator('[data-kv-preview-tab="full"]').click();
  await page.waitForSelector(".kv-preview-panel .kv-preview-body.markdown-body");
  assert.match(await page.locator(".kv-preview-body.markdown-body").innerText(), /步骤[\s\S]*make build/);
  assert.equal(await page.locator(".kv-preview-panel .kv-diff").count(), 0);
  assert.equal(await page.locator('[data-kv-preview-tab="full"]').getAttribute("aria-pressed"), "true");
  await page.locator('[data-kv-preview-tab="diff"]').click();
  await page.waitForSelector(".kv-preview-panel .kv-diff");
  assert.equal(await page.locator('[data-kv-preview-tab="diff"]').getAttribute("aria-pressed"), "true");
  const previewOpenLink = page.locator(".kv-preview-open");
  assert.equal(await previewOpenLink.getAttribute("data-kv-doc"), "doc-1");
  assert.equal((await previewOpenLink.innerText()).trim(), "打开正本");
  await page.keyboard.press("Escape");
  await page.waitForTimeout(80);
  assert.equal(await page.locator(".kv-preview-panel").count(), 0, "Escape closes the preview");
  assert.equal(await page.evaluate(() => location.hash), routeBeforePreview, "closing the preview keeps the route");
  await page.locator('.kv-feed [data-kv-preview="doc-1"]').click();
  await page.waitForSelector(".kv-preview-panel");
  await page.locator(".kv-preview-open").click();
  await page.waitForSelector(".kv-doc-body");
  assert.equal((await page.locator(".kv-doc-head h1").textContent()).trim(), "构建指南");
  assert.match(await page.evaluate(() => location.hash), /doc=doc-1/, "打开正本 navigates to the reader");
  await page.locator("[data-kv-back]").click();
  await page.waitForSelector(".kv-activity");
  assert.equal(await page.locator("[data-kv-activity]").getAttribute("aria-current"), "page");
  await page.locator('[data-kv-activity-tab="inbox"]').click();
  const routeBeforeInbox = await page.evaluate(() => location.hash);
  await page.locator('.kv-inbox-group [data-kv-preview="inbox-1"]').click();
  await page.waitForSelector(".kv-preview-panel .markdown-body");
  assert.equal(await page.evaluate(() => location.hash), routeBeforeInbox);
  assert.equal(await page.locator(".kv-preview-panel [data-kv-triage=verify]").count(), 0);
  await page.locator(".kv-preview-open").click();
  await page.waitForSelector(".kv-doc-body");
  assert.equal((await page.locator(".kv-doc-head h1").textContent()).trim(), "新想法");
  await page.locator("[data-kv-back]").click();
  await page.waitForSelector(".kv-activity");
  await page.waitForSelector('[data-kv-toggle="g-index"]');

  // The topbar keeps heading + tabs on one line and centers the controls with
  // them. Mid widths keep search and settings on that same row for as long as
  // they fit; only a row too narrow for them moves the whole controls group
  // below the tabs, and the tabs never break into a second line.
  const topbarLayout = page => page.evaluate(() => {
    const box = element => {
      const rect = element.getBoundingClientRect();
      return {top: rect.top, bottom: rect.bottom, left: rect.left, right: rect.right, width: rect.width, height: rect.height, centerY: rect.top + rect.height / 2};
    };
    const tabElements = [...document.querySelectorAll(".kv-tabs .kv-tab")];
    const tabs = tabElements.map(box);
    const controls = box(document.querySelector(".kv-controls"));
    const search = box(document.querySelector(".kv-search-trigger"));
    const settings = box(document.querySelector(".kv-settings-trigger"));
    const main = box(document.querySelector(".kv-topbar-main"));
    return {
      overflow: document.documentElement.scrollWidth - window.innerWidth,
      tabCount: tabElements.length,
      tabTop: Math.min(...tabs.map(item => item.top)),
      tabBottom: Math.max(...tabs.map(item => item.bottom)),
      tabTopSpread: Math.max(...tabs.map(item => item.top)) - Math.min(...tabs.map(item => item.top)),
      tabCenterY: tabs.reduce((sum, item) => sum + item.centerY, 0) / tabs.length,
      tabHeight: Math.min(...tabs.map(item => item.height)),
      tabLeft: Math.min(...tabs.map(item => item.left)),
      tabRight: Math.max(...tabs.map(item => item.right)),
      controls,
      search,
      settings,
      searchHeight: search.bottom - search.top,
      settingsHeight: settings.bottom - settings.top,
      searchWidth: search.right - search.left,
      settingsWidth: settings.right - settings.left,
      main,
      topbarRight: document.querySelector(".kv-topbar").getBoundingClientRect().right,
      tabsOverflowX: getComputedStyle(document.querySelector(".kv-tabs")).overflowX,
      skillsVisible: Boolean(document.querySelector(".kv-tab-skills")?.offsetParent),
      settingsVisible: Boolean(document.querySelector(".kv-settings-trigger")?.offsetParent),
      moreCount: document.querySelectorAll("[data-kv-more], .kv-more-menu").length,
    };
  });

  let layout = await topbarLayout(page);
  assert.ok(layout.overflow <= 1, "1280px has no horizontal overflow");
  assert.equal(layout.tabCount, 2);
  assert.ok(layout.tabTopSpread < 1, "1280px keeps both tabs on one row");
  assert.ok(layout.controls.top < layout.tabBottom, "1280px keeps the controls on the tab row");
  assert.ok(Math.abs(layout.main.centerY - layout.controls.centerY) < 8, "1280px centers controls with the tabs");
  assert.ok(Math.abs(layout.controls.right - layout.topbarRight) < 3, "1280px right-aligns the controls");

  for (const width of [1040, 900]) {
    await page.setViewportSize({width, height: 900});
    await page.waitForTimeout(60);
    layout = await topbarLayout(page);
    assert.ok(layout.overflow <= 1, `${width}px has no horizontal overflow`);
    assert.ok(layout.tabTopSpread < 1, `${width}px keeps both tabs on one row`);
    assert.ok(layout.controls.top < layout.tabBottom, `${width}px keeps the controls on the tab row while they fit`);
    assert.ok(Math.abs(layout.main.centerY - layout.controls.centerY) < 8, `${width}px centers controls with the tabs`);
    assert.ok(layout.controls.left >= layout.tabRight - 1, `${width}px keeps the controls clear of the tabs`);
    assert.ok(Math.abs(layout.controls.right - layout.topbarRight) < 3, `${width}px keeps the controls right-aligned`);
  }
  // Squeeze the row itself to stand in for copy that is too long for it: the
  // controls then drop below the tabs as one right-aligned group.
  // The two tabs plus the controls can fit in 300px with compact fonts.
  const squeezed = Math.floor(layout.tabRight - layout.tabLeft + layout.controls.width - 1);
  await page.evaluate(width => { document.querySelector(".kv-topbar-main").style.maxWidth = width + "px"; }, squeezed);
  layout = await topbarLayout(page);
  assert.ok(layout.tabTopSpread < 1, "a row too narrow for the controls keeps both tabs on one row");
  assert.ok(layout.controls.top >= layout.tabBottom - 1, "a row too narrow for the controls wraps them below the tabs as a group");
  assert.ok(Math.abs(layout.search.centerY - layout.settings.centerY) < 2, "the wrapped controls stay together on one line");
  assert.ok(Math.abs(layout.controls.right - layout.main.right) < 3, "the wrapped controls stay right-aligned");
  await page.evaluate(() => { document.querySelector(".kv-topbar-main").style.maxWidth = ""; });
  await page.setViewportSize({width: 1280, height: 900});
  await page.waitForTimeout(60);

  // Reload so the directory checks start from the default state: the activity
  // page selected and every folder collapsed. Opening a document above expands
  // its ancestor path and that expansion is deliberately kept when returning.
  await page.goto(url, {waitUntil: "networkidle"});
  await page.waitForSelector(".kv-activity");

  // The topbar has no library/project scope dropdowns any more: the tree itself
  // navigates the real vault directories, rooted at global/ and projects/.
  assert.equal(await page.locator("#kv-library").count(), 0);
  assert.equal(await page.locator("#kv-project").count(), 0);
  assert.equal(await page.locator("nav.kv-tree-panel").count(), 1);
  assert.equal(await page.locator('nav.kv-tree-panel [role="tree"]').count(), 0);
  let treeText = await page.locator("nav.kv-tree-panel").innerText();
  assert.doesNotMatch(treeText, /系统索引/);
  assert.doesNotMatch(treeText, /全局知识首页/);
  assert.match(treeText, /global/);
  assert.match(treeText, /projects/);
  // Inbox paths may still arrive in the API tree, but the browse tree hides
  // them; they belong to the activity page's 待整理 block only.
  assert.equal(await page.locator('.kv-tree-title', {hasText: "inbox"}).count(), 0, "the tree has no inbox folder");
  assert.equal(await page.locator('.kv-tree-title', {hasText: "收件箱"}).count(), 0, "the tree hides inbox folder titles");
  assert.equal(await page.locator('[data-kv-toggle="g-inbox"]').count(), 0);
  assert.equal(await page.locator('[data-kv-toggle="p-inbox"]').count(), 0);
  // Inbox documents live on the activity page now, so these checks are scoped
  // to the tree rather than the whole document.
  assert.equal(await page.locator('nav.kv-tree-panel a[data-kv-doc="inbox-1"]').count(), 0);
  assert.equal(await page.locator('nav.kv-tree-panel a[data-kv-doc="g-inbox-doc"]').count(), 0);
  assert.doesNotMatch(treeText, /全局想法|新想法/, "inbox documents never appear in the tree");
  assert.equal(await page.locator('[data-kv-open-index]').count(), 0, "directory pages open from the title, not a separate button");
  assert.equal(await page.locator('[data-kv-title-open="g-index"]').count(), 1, "the global root title opens its index");
  assert.equal(await page.locator('li.kv-tree-folder').filter({has: page.locator('[data-kv-toggle="g-index"]')}).locator('.kv-badge').count(), 0, "directory rows carry no badges");

  // Every directory starts collapsed like `tree` output: children are not in
  // the DOM until the folder is expanded, and nested folders stay closed.
  assert.equal(await page.locator('[data-kv-toggle="g-index"]').getAttribute("aria-expanded"), "false");
  assert.equal(await page.locator('[data-kv-toggle="vault-dir:projects"]').getAttribute("aria-expanded"), "false");
  assert.equal(await page.locator('[data-kv-toggle="g-folder"]').count(), 0, "collapsed global children are not rendered");
  assert.equal(await page.locator('[data-kv-toggle="p-index"]').count(), 0, "collapsed project children are not rendered");
  await page.locator('[data-kv-toggle="g-index"]').click();
  assert.equal(await page.locator('[data-kv-toggle="g-inbox"]').count(), 0, "expanded global still has no inbox folder");
  assert.equal(await page.locator('nav.kv-tree-panel a[data-kv-doc="g-inbox-doc"]').count(), 0);
  assert.equal(await page.locator('[data-kv-toggle="g-index"]').getAttribute("aria-expanded"), "true");
  assert.equal(await page.locator('[data-kv-toggle="g-folder"]').getAttribute("aria-expanded"), "false");
  assert.equal(await page.locator('[data-kv-toggle="g-other"]').getAttribute("aria-expanded"), "false");
  assert.equal(await page.locator('nav.kv-tree-panel a[data-kv-doc="g-doc"]').count(), 0, "collapsed folder children are not rendered");
  assert.equal(await page.locator('nav.kv-tree-panel a[data-kv-doc="g-deep"]').count(), 0);
  await page.locator('[data-kv-toggle="g-folder"]').click();
  assert.equal(await page.locator('[data-kv-toggle="g-folder"]').getAttribute("aria-expanded"), "true");
  assert.ok(await page.locator('a.kv-tree-link[href="#knowledge?doc=g-doc&scope=global"]').count() >= 1);
  assert.equal(await page.locator('[data-kv-toggle="g-sub"]').getAttribute("aria-expanded"), "false");
  assert.equal(await page.locator('nav.kv-tree-panel a[data-kv-doc="g-deep"]').count(), 0, "nested folders start collapsed too");
  // The toggle keeps keyboard operation: Enter collapses and expands.
  await page.locator('[data-kv-toggle="g-folder"]').focus();
  await page.keyboard.press("Enter");
  assert.equal(await page.locator('[data-kv-toggle="g-folder"]').getAttribute("aria-expanded"), "false");
  assert.equal(await page.locator('nav.kv-tree-panel a[data-kv-doc="g-doc"]').count(), 0);
  await page.keyboard.press("Enter");
  assert.equal(await page.locator('[data-kv-toggle="g-folder"]').getAttribute("aria-expanded"), "true");
  assert.equal(await page.locator('nav.kv-tree-panel a[data-kv-doc="g-doc"]').count(), 1);

  // Directory rows lead with a chevron that only toggles, followed by a folder
// icon and a title that opens the index. Document rows use a document icon.
  const togglePaths = await page.locator('.kv-tree-toggle svg path').evaluateAll(nodes => nodes.map(node => node.getAttribute("d")));
  assert.ok(togglePaths.length > 0);
  assert.ok(togglePaths.every(d => d === "m6 9 6 6 6-6" || d === "m9 18 6-6-6-6"), "every toggle uses an expand/collapse chevron");
  assert.equal(await page.locator('.kv-tree-toggle .kv-tree-folder-icon').count(), 0, "the toggle is a chevron, not a folder icon");
  assert.ok(await page.locator('.kv-tree-row > .kv-tree-folder-icon').count() > 0, "directory rows keep a separate folder icon");
  assert.ok(await page.locator('a[data-kv-doc] .kv-tree-doc-icon').count() > 0, "document rows use a document icon");
  await page.locator('[data-kv-toggle="g-index"]').focus();
  await page.keyboard.press("Tab");
  await page.keyboard.press("Tab");
  assert.equal(await page.evaluate(() => document.activeElement?.dataset.kvToggle), "g-folder", "Tab reaches the next folder chevron");
  const hashBeforeIconToggle = await page.evaluate(() => location.hash);
  await page.locator('[data-kv-toggle="g-other"]').click();
  assert.equal(await page.locator('[data-kv-toggle="g-other"]').getAttribute("aria-expanded"), "true");
  assert.equal(await page.evaluate(() => location.hash), hashBeforeIconToggle, "chevron toggle does not open a document");
  assert.equal(await page.locator(".kv-doc-head h1").count(), 0, "chevron toggle leaves the reading pane untouched");

  // The chevron also toggles from the keyboard.
  await page.locator('[data-kv-toggle="g-other"]').click();
  assert.equal(await page.locator('[data-kv-toggle="g-other"]').getAttribute("aria-expanded"), "false", "chevron click collapses the folder");
  await page.locator('[data-kv-toggle="g-other"]').focus();
  await page.keyboard.press("Space");
  assert.equal(await page.locator('[data-kv-toggle="g-other"]').getAttribute("aria-expanded"), "true", "Space expands from the keyboard");
  await page.keyboard.press("Space");
  assert.equal(await page.locator('[data-kv-toggle="g-other"]').getAttribute("aria-expanded"), "false");

  // First title click opens that directory's index and expands it. The title
  // carries the selected pill but stays clickable.
  await page.locator('[data-kv-folder-title="g-other"]').click();
  await page.waitForSelector(".kv-doc-body");
  assert.equal((await page.locator(".kv-doc-head h1").textContent()).trim(), "参考资料");
  assert.equal(await page.locator('[data-kv-toggle="g-other"]').getAttribute("aria-expanded"), "true", "title click expands the folder");
  assert.match(await page.evaluate(() => location.hash), /doc=g-other/, "title click opens the directory index");
  const otherTitle = page.locator('[data-kv-folder-title="g-other"]');
  assert.equal(await otherTitle.evaluate(element => element.classList.contains("selected")), true, "the selected pill sits on the title");
  assert.equal(await otherTitle.getAttribute("aria-current"), "page");

  // Second click on the same title collapses it without leaving the page.
  await otherTitle.click();
  await page.waitForTimeout(80);
  assert.equal(await page.locator('[data-kv-toggle="g-other"]').getAttribute("aria-expanded"), "false", "second title click collapses the folder");
  assert.match(await page.evaluate(() => location.hash), /doc=g-other/, "collapsing via the title stays on the index");
  assert.equal((await page.locator(".kv-doc-head h1").textContent()).trim(), "参考资料");
  assert.equal(await page.locator('[data-kv-folder-title="g-other"]').getAttribute("aria-current"), "page", "the selected title remains selected while collapsed");

  // The chevron on the same selected row only toggles; it never navigates.
  const hashBeforeSelectedChevron = await page.evaluate(() => location.hash);
  await page.locator('[data-kv-toggle="g-other"]').click();
  assert.equal(await page.locator('[data-kv-toggle="g-other"]').getAttribute("aria-expanded"), "true");
  assert.equal(await page.evaluate(() => location.hash), hashBeforeSelectedChevron, "chevron toggle does not navigate");
  await page.locator('[data-kv-toggle="g-other"]').click();
  assert.equal(await page.locator('[data-kv-toggle="g-other"]').getAttribute("aria-expanded"), "false");

  // The title stays keyboard-operable and keeps both actions.
  await page.locator('[data-kv-folder-title="g-other"]').focus();
  await page.keyboard.press("Enter");
  assert.equal(await page.locator('[data-kv-toggle="g-other"]').getAttribute("aria-expanded"), "true", "Enter on the title expands");
  await page.keyboard.press("Enter");
  assert.equal(await page.locator('[data-kv-toggle="g-other"]').getAttribute("aria-expanded"), "false", "Enter on the title collapses again");

  // Same-depth folder names and document titles share one computed left edge;
  // the indentation step is exactly 12px per level.
  await page.locator('[data-kv-toggle="g-sub"]').click();
  await page.waitForSelector('nav.kv-tree-panel a[data-kv-doc="g-deep"]');
  const titleLeft = async selector => page.locator(`${selector} .kv-tree-title`).first().evaluate(element => element.getBoundingClientRect().left);
  const depth2Folder = await titleLeft('[data-kv-folder-title="g-sub"]');
  const depth2Doc = await titleLeft('nav.kv-tree-panel a[data-kv-doc="g-doc"]');
  const depth3Folder = await titleLeft('[data-kv-folder-title="g-level3"]');
  const depth3Doc = await titleLeft('nav.kv-tree-panel a[data-kv-doc="g-deep"]');
  assert.ok(Math.abs(depth2Folder - depth2Doc) <= 1, `depth 2 titles align: ${depth2Folder} vs ${depth2Doc}`);
  assert.ok(Math.abs(depth3Folder - depth3Doc) <= 1, `depth 3 titles align: ${depth3Folder} vs ${depth3Doc}`);
  assert.ok(Math.abs((depth3Doc - depth2Doc) - 12) <= 1, `one level adds 12px: ${depth2Doc} vs ${depth3Doc}`);
  assert.equal(await page.locator('nav.kv-tree-panel a[data-kv-doc="g-doc"]').evaluate(element => element.closest("li").getAttribute("style")), "--kv-depth:2");
  assert.equal(await page.locator('nav.kv-tree-panel a[data-kv-doc="g-deep"]').evaluate(element => element.closest("li").getAttribute("style")), "--kv-depth:3");

  // Sidebar geometry: 270px by default, drag bounds, keyboard, double-click
  // reset, refresh persistence, and a collapsible rail that also persists.
  const treeWidth = () => page.locator(".kv-tree-panel").evaluate(element => element.getBoundingClientRect().width);
  // The resizer is only rendered while expanded, so the collapsed grid must not
  // keep a track for it: otherwise the reader is laid into the (0px) resizer
  // column and collapses into a one-character vertical strip.
  const workspaceLayout = () => page.evaluate(() => {
    const box = selector => document.querySelector(selector).getBoundingClientRect();
    const workspace = document.querySelector(".kv-workspace");
    const context = document.querySelector(".kv-context-panel");
    return {
      tracks: getComputedStyle(workspace).gridTemplateColumns.split(/\s+/).filter(Boolean).length,
      docWidth: box(".kv-doc-panel").width,
      docRight: box(".kv-doc-panel").right,
      contextVisible: Boolean(context.offsetParent),
      contextLeft: box(".kv-context-panel").left,
      overflow: document.documentElement.scrollWidth - window.innerWidth,
    };
  });
  const dragResizerTo = async x => {
    const box = await page.locator(".kv-tree-resizer").boundingBox();
    const y = box.y + Math.min(80, box.height / 2);
    await page.mouse.move(box.x + box.width / 2, y);
    await page.mouse.down();
    await page.mouse.move(x, y, {steps: 6});
    await page.mouse.up();
  };
  assert.ok(Math.abs((await treeWidth()) - 270) < 1, "default sidebar is 270px");
  // The resize guide line is visible by default and only deepens on hover/focus.
  const guideLine = () => page.locator(".kv-tree-resizer").evaluate(element => {
    const style = getComputedStyle(element, "::after");
    return {opacity: style.opacity, color: style.backgroundColor};
  });
  const restingGuide = await guideLine();
  assert.equal(restingGuide.opacity, "1", "the resize guide line is always visible");
  await page.locator(".kv-tree-resizer").hover();
  await page.waitForTimeout(180);
  const hoveredGuide = await guideLine();
  assert.notEqual(hoveredGuide.color, restingGuide.color, "hover deepens the guide line color");
  await dragResizerTo(1100);
  assert.ok(Math.abs((await treeWidth()) - 460) < 1, "drag clamps at 460px");
  await dragResizerTo(0);
  assert.ok(Math.abs((await treeWidth()) - 220) < 1, "drag clamps at 220px");
  await page.locator(".kv-tree-resizer").dblclick();
  assert.ok(Math.abs((await treeWidth()) - 270) < 1, "double-click resets to 270px");
  await page.locator(".kv-tree-resizer").focus();
  await page.keyboard.press("End");
  assert.ok(Math.abs((await treeWidth()) - 460) < 1, "End jumps to the maximum");
  await page.keyboard.press("ArrowLeft");
  assert.ok(Math.abs((await treeWidth()) - 448) < 1, "ArrowLeft adjusts by 12px");
  assert.equal(await page.locator(".kv-tree-resizer").getAttribute("aria-valuenow"), "448");
  assert.equal(await page.evaluate(() => localStorage.getItem("aha2.knowledgeVault.sidebarWidth")), "448");

  // The width survives a full refresh.
  await page.goto(`${url}/?sidebar=persist#knowledge?doc=doc-1&scope=project&project=p1`, {waitUntil: "networkidle"});
  await page.waitForSelector(".kv-tree-resizer");
  assert.ok(Math.abs((await treeWidth()) - 448) < 1, "refresh restores the saved width");
  await page.locator(".kv-tree-resizer").dblclick();
  assert.ok(Math.abs((await treeWidth()) - 270) < 1);

  // Hand-edited or legacy storage values are clamped instead of squeezing the
  // reader: too small becomes the minimum, non-numeric falls back to default.
  await page.evaluate(() => localStorage.setItem("aha2.knowledgeVault.sidebarWidth", "12"));
  await page.reload({waitUntil: "networkidle"});
  await page.waitForSelector(".kv-tree-resizer");
  assert.ok(Math.abs((await treeWidth()) - 220) < 1, "stored widths below the minimum clamp to 220px");
  await page.evaluate(() => localStorage.setItem("aha2.knowledgeVault.sidebarWidth", "not-a-number"));
  await page.reload({waitUntil: "networkidle"});
  await page.waitForSelector(".kv-tree-resizer");
  assert.ok(Math.abs((await treeWidth()) - 270) < 1, "a non-numeric stored width falls back to 270px");

  // At 900px the 40vw cap is the binding upper bound.
  await page.setViewportSize({width: 900, height: 900});
  await page.waitForTimeout(80);
  await dragResizerTo(1000);
  assert.ok(Math.abs((await treeWidth()) - 360) < 1, "sidebar never exceeds 40% of the viewport");
  assert.equal(await page.locator(".kv-tree-resizer").getAttribute("aria-valuemax"), "360");
  await page.setViewportSize({width: 1280, height: 900});
  await page.waitForTimeout(80);
  await page.locator(".kv-tree-resizer").dblclick();
  assert.ok(Math.abs((await treeWidth()) - 270) < 1);

  // Collapse to a directory rail, then restore; both states survive reloads.
  // The reader width is asserted at both the wide and the mid breakpoint: the
  // collapsed grid must hand the removed resizer track back to the document.
  await page.setViewportSize({width: 1440, height: 900});
  await page.waitForTimeout(80);
  const expandedLayout = await workspaceLayout();
  assert.equal(expandedLayout.tracks, 4, "the wide expanded grid has tree, resizer, reader and context tracks");
  assert.ok(expandedLayout.docWidth > 400, `expanded reader keeps a usable width: ${expandedLayout.docWidth}`);
  assert.ok(expandedLayout.overflow <= 1, "1440px expanded has no horizontal overflow");
  assert.equal(expandedLayout.contextVisible, true);
  assert.equal(await page.locator("[data-kv-sidebar-toggle]").getAttribute("aria-expanded"), "true");
  assert.equal(await page.locator("[data-kv-sidebar-toggle]").getAttribute("aria-label"), "收起目录栏");
  assert.equal(await page.locator("[data-kv-sidebar-toggle] svg path").getAttribute("d"), "m15 18-6-6 6-6", "the expanded sidebar uses a chevron-left");
  await page.locator("[data-kv-sidebar-toggle]").focus();
  await page.keyboard.press("Enter");
  assert.equal(await page.locator(".knowledge-vault").getAttribute("data-kv-sidebar-collapsed"), "true");
  assert.equal(await page.locator(".kv-tree-panel").evaluate(element => element.classList.contains("collapsed")), true);
  assert.equal(await page.locator("[data-kv-sidebar-toggle]").getAttribute("aria-expanded"), "false");
  assert.equal(await page.locator("[data-kv-sidebar-toggle]").getAttribute("aria-label"), "展开目录栏");
  assert.equal(await page.locator("[data-kv-sidebar-toggle] svg path").getAttribute("d"), "m9 18 6-6-6-6", "the collapsed rail uses a chevron-right");
  assert.ok(Math.abs((await treeWidth()) - 48) < 1, "collapsed rail is 48px");
  assert.equal(await page.locator(".kv-tree-resizer").count(), 0, "collapsed panel has no drag handle");
  assert.equal(await page.locator(".kv-tree-body").isVisible(), false);
  // The rail keeps exactly one control: the expand arrow. Neither the files
  // pill nor the directory actions may masquerade as a second collapse icon.
  assert.equal(await page.locator("[data-kv-files-toggle]").isVisible(), false, "the collapsed rail hides the files-mode pill");
  assert.equal(await page.locator(".kv-panel-tools").isVisible(), false, "the collapsed rail hides directory actions");
  const railControls = await page.evaluate(() => [...document.querySelectorAll(".kv-panel-head button")].filter(node => node.offsetParent).map(node => node.getAttribute("data-kv-sidebar-toggle") !== null));
  assert.deepEqual(railControls, [true], "only the expand arrow remains reachable in the rail");
  let collapsedLayout = await workspaceLayout();
  assert.equal(collapsedLayout.tracks, 3, "collapsed drops the resizer track instead of shifting the reader into it");
  assert.ok(collapsedLayout.docWidth >= expandedLayout.docWidth + 100, `collapsed reader reclaims the rail: ${collapsedLayout.docWidth} vs ${expandedLayout.docWidth}`);
  assert.ok(collapsedLayout.docWidth > 500, `collapsed reader is not a narrow strip: ${collapsedLayout.docWidth}`);
  assert.ok(collapsedLayout.docWidth > (await treeWidth()), "collapsed reader is wider than the rail");
  assert.ok(collapsedLayout.docRight <= collapsedLayout.contextLeft + 1, "collapsed reader ends before the context column");
  assert.ok(collapsedLayout.overflow <= 1, "1440px collapsed has no horizontal overflow");
  await page.screenshot({path: resolve(screenshots, "knowledge-vault-collapsed-1440.png"), fullPage: false});
  assert.equal(await page.evaluate(() => localStorage.getItem("aha2.knowledgeVault.sidebarCollapsed")), "1");

  // Mid width hides the context panel, leaving two tracks while collapsed.
  await page.setViewportSize({width: 1000, height: 900});
  await page.waitForTimeout(80);
  collapsedLayout = await workspaceLayout();
  assert.equal(collapsedLayout.tracks, 2, "1000px collapsed has tree and reader tracks only");
  assert.ok(collapsedLayout.docWidth > 350, `1000px collapsed reader is usable: ${collapsedLayout.docWidth}`);
  assert.ok(collapsedLayout.overflow <= 1, "1000px collapsed has no horizontal overflow");

  await page.setViewportSize({width: 1440, height: 900});
  await page.waitForTimeout(80);
  await page.reload({waitUntil: "networkidle"});
  await page.waitForSelector(".knowledge-vault");
  assert.equal(await page.locator(".knowledge-vault").getAttribute("data-kv-sidebar-collapsed"), "true", "collapsed state survives refresh");
  assert.ok(Math.abs((await treeWidth()) - 48) < 1);
  collapsedLayout = await workspaceLayout();
  assert.equal(collapsedLayout.tracks, 3, "refreshed collapsed grid still has three tracks");
  assert.ok(collapsedLayout.docWidth > 500, `refreshed collapsed reader keeps its width: ${collapsedLayout.docWidth}`);
  assert.ok(collapsedLayout.overflow <= 1, "refreshed collapsed page has no horizontal overflow");
  await page.locator("[data-kv-sidebar-toggle]").focus();
  await page.keyboard.press("Space");
  assert.equal(await page.locator(".knowledge-vault").getAttribute("data-kv-sidebar-collapsed"), "false");
  assert.equal(await page.locator("[data-kv-sidebar-toggle]").getAttribute("aria-expanded"), "true");
  assert.equal(await page.locator("[data-kv-sidebar-toggle]").getAttribute("aria-label"), "收起目录栏");
  assert.equal(await page.locator(".kv-tree-body").isVisible(), true);
  assert.equal(await page.locator("[data-kv-files-toggle]").isVisible(), true, "expanding restores the files-mode pill");
  assert.equal(await page.locator(".kv-panel-tools").isVisible(), true, "expanding restores the directory actions");
  assert.ok(Math.abs((await treeWidth()) - 270) < 1, "expanding restores the saved width");
  const restoredLayout = await workspaceLayout();
  assert.equal(restoredLayout.tracks, 4, "expanding restores the resizer track");
  assert.ok(Math.abs(restoredLayout.docWidth - expandedLayout.docWidth) < 2, `expanding restores the reader width: ${restoredLayout.docWidth} vs ${expandedLayout.docWidth}`);
  assert.equal(await page.evaluate(() => localStorage.getItem("aha2.knowledgeVault.sidebarCollapsed")), "0");
  await page.setViewportSize({width: 1280, height: 900});
  await page.waitForTimeout(80);

  // Return to a clean knowledge view for the project-tree checks below.
  await page.goto(url, {waitUntil: "networkidle"});
  await page.evaluate(() => document.querySelector("[data-view=knowledge]")?.click());
  await page.waitForSelector(".kv-tree-link", {timeout: 15000});
  await expandGlobalTree(page);

  // Enter a project from the tree: projects -> p1 -> guides, each level
  // expanded explicitly. The single tree request already covers all libraries.
  await page.locator('[data-kv-toggle="vault-dir:projects"]').click();
  await page.waitForSelector('[data-kv-toggle="p-index"]');
  assert.equal(await page.locator('[data-kv-toggle="p-index"]').getAttribute("aria-expanded"), "false");
  assert.equal(await page.locator('[data-kv-open-index]').count(), 0, "no separate directory-page buttons remain");
  await page.locator('[data-kv-toggle="p-index"]').click();
  await page.waitForSelector('[data-kv-toggle="p-guides"]');
  assert.equal(await page.locator('[data-kv-toggle="p-inbox"]').count(), 0, "an expanded project still has no inbox folder");
  assert.equal(await page.locator('nav.kv-tree-panel a[data-kv-doc="inbox-1"]').count(), 0, "project inbox documents never appear in the tree");
  assert.equal(await page.locator('[data-kv-toggle="p-guides"]').getAttribute("aria-expanded"), "false");
  await page.locator('[data-kv-toggle="p-guides"]').click();
  await page.waitForSelector('nav.kv-tree-panel a[data-kv-doc="doc-1"]');
  assert.match(await page.locator(".kv-tree-panel").innerText(), /项目文档 2/);
  assert.equal(await page.locator('nav.kv-tree-panel a[data-kv-doc="g-doc"]').count(), 1, "the global scope stays browsable in the same tree");
  const treeRequests = await page.evaluate(() => window.__vaultTreeRequests);
  assert.deepEqual([...new Set(treeRequests)], ["all"], "one all-library tree request powers both scopes");

  // A generated directory page lists its documents as real links: the body
  // must not show raw [[...]] syntax, and both a document and a subdirectory
  // entry must open the target page.
  await page.locator('button[data-kv-folder-title="g-gen-folder"]').click();
  await page.waitForFunction(() => document.querySelector(".kv-doc-head h1")?.textContent?.trim() === "自动目录");
  const directoryBody = page.locator("[data-kv-doc-body]");
  const directoryText = await directoryBody.innerText();
  assert.match(directoryText, /手写导语。/);
  assert.match(directoryText, /文档[\s\S]*生成文档[\s\S]*自动补建的目录页。[\s\S]*通用知识/);
  assert.doesNotMatch(directoryText, /\[\[|\]\]/, "the generated list never renders raw wikilink syntax");
  const generatedLink = directoryBody.locator('a[data-kv-doc="g-gen-doc"]');
  assert.equal(await generatedLink.count(), 1);
  assert.equal((await generatedLink.innerText()).trim(), "生成文档");
  assert.doesNotMatch(await generatedLink.getAttribute("href") || "", /vault-wikilink/, "placeholder links are resolved");
  assert.equal(await generatedLink.getAttribute("target"), null, "internal document links stay in the reader");
  await generatedLink.click();
  await page.waitForFunction(() => document.querySelector(".kv-doc-head h1")?.textContent?.trim() === "生成文档");
  assert.match(await page.locator("[data-kv-doc-body]").innerText(), /自动目录里的目标文档/);

  await page.locator('button[data-kv-folder-title="g-gen-folder"]').click();
  await page.waitForFunction(() => document.querySelector(".kv-doc-head h1")?.textContent?.trim() === "自动目录");
  await page.locator('[data-kv-doc-body] a[data-kv-doc="g-folder"]').click();
  await page.waitForFunction(() => document.querySelector(".kv-doc-head h1")?.textContent?.trim() === "构建指南");

  // Document page: three icon-only open actions on the breadcrumb row. The
  // remote VSCode entry is gone and the title has its own line.
  await page.locator('a[data-kv-doc="g-doc"]').click();
  await page.waitForSelector(".kv-doc-body");
  assert.equal((await page.locator(".kv-doc-head h1").textContent()).trim(), "构建指南");
  const actions = page.locator(".kv-doc-toolbar .kv-open");
  assert.equal(await actions.count(), 3);
  assert.equal(await page.locator('a.kv-open[href^="vscode://vscode-remote"]').count(), 0);
  assert.equal(await page.locator(".kv-doc-toolbar").getByText("VSCode 远程").count(), 0);
  const actionNames = await actions.evaluateAll(nodes => nodes.map(node => node.getAttribute("aria-label")));
  assert.deepEqual(actionNames, ["在本地 VSCode 打开", "在 Obsidian 打开", "复制文档路径"]);
  assert.equal(await actions.locator("span").count(), 0, "open actions are icon-only");
  const local = page.locator('.kv-doc-toolbar a.kv-open[href^="vscode://file/"]');
  const obsidian = page.locator('.kv-doc-toolbar a.kv-open[href^="obsidian://open"]');
  assert.equal(await local.count(), 1);
  assert.equal(await obsidian.count(), 1);
  assert.match(await local.getAttribute("href"), /%E9%A1%B9%E7%9B%AE%20%E7%9F%A5%E8%AF%86/);
  assert.equal(await local.getAttribute("target"), "_blank");
  assert.equal(await obsidian.getAttribute("href"), "obsidian://open?vault=AHA2%20Knowledge&file=projects%2Fp1%2Fguides%2Fbuild");
  assert.equal(await page.locator("[data-kv-copy]").count() >= 1, true);

  const docGeometry = () => page.evaluate(() => {
    const rect = selector => document.querySelector(selector).getBoundingClientRect();
    const toolbar = rect(".kv-doc-toolbar");
    const breadcrumb = rect(".kv-breadcrumb");
    const actionRow = rect(".kv-doc-toolbar .kv-open-actions");
    const title = rect(".kv-doc-head h1");
    const head = rect(".kv-doc-head");
    const panel = rect(".kv-doc-panel");
    return {
      toolbar, breadcrumb, actions: actionRow, title, head, panel,
      overflow: document.documentElement.scrollWidth - window.innerWidth,
    };
  });
  let doc = await docGeometry();
  assert.ok(doc.actions.top >= doc.toolbar.top - 1 && doc.actions.bottom <= doc.toolbar.bottom + 1, "actions stay on the breadcrumb row");
  assert.ok(doc.breadcrumb.top >= doc.toolbar.top - 1 && doc.breadcrumb.bottom <= doc.toolbar.bottom + 1, "breadcrumb defines that row");
  assert.ok(Math.abs(doc.actions.right - doc.panel.right) < 8, "actions end at the document panel's right edge");
  assert.ok(doc.title.top >= doc.toolbar.bottom - 1, "title starts below the breadcrumb row");
  assert.ok(Math.abs(doc.title.width - doc.head.width) < 1, "title spans the full content width");
  assert.ok(doc.overflow <= 1, "document header has no horizontal overflow");

  // Copy path keeps keyboard focus on the same button across the transient
  // banner appearing and disappearing. The feedback must not re-render the page.
  const docCopy = page.locator(".kv-doc-toolbar [data-kv-copy]");
  const docCopyPath = await docCopy.getAttribute("data-kv-copy");
  await docCopy.focus();
  assert.equal(await page.evaluate(() => document.activeElement?.getAttribute("aria-label")), "复制文档路径");
  await page.keyboard.press("Enter");
  await page.waitForSelector(".banner.success", {timeout: 5000});
  assert.match(await page.locator(".banner.success").textContent(), /已复制绝对路径/);
  assert.equal(await page.evaluate(() => document.activeElement?.getAttribute("data-kv-copy")), docCopyPath, "copy keeps focus on the document copy button");
  // The visible banner is no longer the live region: the persistent app status
  // region carries the same notice, and it survives the banner re-render.
  assert.equal(await page.locator(".banner-stack").getAttribute("role"), null);
  assert.equal(await page.locator("#app-status").getAttribute("role"), "status");
  await page.waitForFunction(() => document.querySelector("#app-status")?.textContent.includes("已复制绝对路径"));
  await page.waitForSelector(".banner.success", {state: "detached", timeout: 7000});
  assert.match(await page.locator("#app-status").textContent(), /已复制绝对路径/, "the notice outlives the visual banner");
  assert.equal(await page.evaluate(() => document.activeElement?.getAttribute("data-kv-copy")), docCopyPath, "banner expiry keeps focus on the document copy button");

  assert.equal(await page.locator(".kv-doc-body").innerHTML().then(html => /<script/i.test(html)), false);
  assert.match(await page.locator(".kv-context-panel").innerText(), /大纲[\s\S]*构建[\s\S]*标签[\s\S]*build[\s\S]*反链[\s\S]*发布检查/);

  // Read-only: no edit/delete/review/move controls anywhere.
  const controls = await page.locator(".knowledge-vault").innerText();
  assert.doesNotMatch(controls, /新建|编辑|删除|移动|待审提案/);

  // The global palette owns Ctrl+K. Vault search uses / outside text inputs.
  await page.keyboard.press("Control+k");
  await page.locator("#command-palette[open]").waitFor();
  assert.equal(await page.locator("#kv-search").isVisible(), false);
  await page.keyboard.press("Escape");
  await page.keyboard.press("/");
  await page.waitForSelector("#kv-search", {state: "visible"});
  await page.keyboard.type("/");
  assert.equal(await page.inputValue("#kv-search"), "/");
  await page.fill("#kv-search", "构建");
  await page.waitForSelector(".kv-search-result");
  assert.equal(await page.locator(".kv-search-result mark").count() >= 1, true);
  await axe(page, "search-open");
  await page.keyboard.press("Escape");
  await page.waitForSelector("#kv-search", {state: "hidden"});
  await page.keyboard.press("/");
  await page.waitForSelector("#kv-search", {state: "visible"});
  await page.waitForSelector(".kv-search-result");
  await page.selectOption("#kv-search-type", "practice");
  await page.waitForTimeout(250);
  const searchRequest = await page.evaluate(() => window.__vaultRequests.filter(item => item.startsWith("/api/v1/knowledge-vault/search")).at(-1));
  assert.match(searchRequest, /q=%E6%9E%84%E5%BB%BA/);
  assert.match(searchRequest, /type=practice/);
  // Search scope lives in the search panel, not in the topbar. It defaults to
  // all and can be narrowed to the current project or directory; results keep
  // scope/project/path context.
  assert.equal(await page.locator("#kv-search-scope").inputValue(), "all");
  await page.setViewportSize({width:390,height:800});
  const overflowWithLongPath = await page.locator(".kv-search-result-main").evaluate(node => {
    const original = node.innerHTML;
    node.querySelector("strong").textContent = "压测中文标题".repeat(40);
    node.querySelector("small").textContent = "Demo · docs/" + "longsegment".repeat(30) + "/build.md";
    const panel = node.closest(".kv-search-results");
    const overflow = panel.scrollWidth - panel.clientWidth;
    node.innerHTML = original;
    return overflow;
  });
  assert.ok(overflowWithLongPath <= 1);
  await page.setViewportSize({width:1280,height:900});
  assert.match(await page.locator(".kv-search-result").innerText(), /project · Demo · projects\/p1\/guides\/build\.md/);
  await page.selectOption("#kv-search-scope", "project");
  await page.waitForFunction(() => window.__vaultRequests.filter(item => item.startsWith("/api/v1/knowledge-vault/search")).at(-1)?.includes("library=project%3Ap1"));
  const projectSearch = await page.evaluate(() => window.__vaultRequests.filter(item => item.startsWith("/api/v1/knowledge-vault/search")).at(-1));
  assert.match(projectSearch, /project=p1/);
  const beforeDirectorySearch = await page.evaluate(() => window.__vaultRequests.filter(item => item.startsWith("/api/v1/knowledge-vault/search")).length);
  await page.selectOption("#kv-search-scope", "directory");
  await page.waitForFunction(count => window.__vaultRequests.filter(item => item.startsWith("/api/v1/knowledge-vault/search")).length > count, beforeDirectorySearch);
  await page.waitForSelector(".kv-search-result");
  await page.locator('.kv-search-result a[data-kv-doc="doc-1"]').click();
  await page.waitForSelector(".kv-doc-body");
  assert.equal(await page.locator(".kv-search-panel").isVisible(), false);

  // Opening a project document from search expands only its ancestor folders in
  // the single all-library tree. The closed search panel keeps its result links
  // in the DOM, so this wait must be scoped to the tree: an unscoped selector
  // resolves to the hidden search link first and times out waiting for it to
  // become visible.
  assert.equal(await page.locator('.kv-search-panel a[data-kv-doc="doc-1"]').count(), 1, "the hidden search panel keeps its result link in the DOM");
  assert.equal(await page.locator('.kv-search-panel a[data-kv-doc="doc-1"]').isVisible(), false, "the closed search panel link must stay hidden");
  await page.waitForSelector('.kv-tree-panel a[data-kv-doc="doc-1"]');
  assert.equal(await page.locator('[data-kv-toggle="vault-dir:projects"]').getAttribute("aria-expanded"), "true");
  assert.equal(await page.locator('[data-kv-toggle="p-index"]').getAttribute("aria-expanded"), "true");
  assert.equal(await page.locator('[data-kv-toggle="p-guides"]').getAttribute("aria-expanded"), "true");
  assert.equal(await page.locator('[data-kv-toggle="g-other"]').getAttribute("aria-expanded"), "false", "sibling directories stay collapsed");
  // The activity entry returns from a document and refreshes both all-library
  // feeds; every row keeps its project/path context. The inbox is read-only.
  await page.locator("[data-kv-activity]").click();
  await page.waitForSelector(".kv-activity");
  assert.equal(await page.locator("[data-kv-activity]").getAttribute("aria-current"), "page");
  await page.locator('[data-kv-activity-tab="recent"]').click();
  await page.waitForSelector(".kv-feed-day");
  assert.match(await page.locator(".kv-feed").innerText(), /构建指南[\s\S]*Demo[\s\S]*全局指南[\s\S]*全局知识/);
  await page.locator('[data-kv-activity-tab="inbox"]').click();
  await page.waitForSelector(".kv-inbox");
  assert.match(await page.locator(".kv-inbox").innerText(), /2 条待整理[\s\S]*全局知识[\s\S]*1 条[\s\S]*global\/inbox\/idea\.md[\s\S]*Demo[\s\S]*1 条[\s\S]*projects\/p1\/inbox\/idea\.md/);
  assert.equal(await page.locator(".kv-inbox [data-kv-move], .kv-inbox [data-kv-edit]").count(), 0);
  assert.equal(await page.locator(".kv-context-panel").count(), 0, "the activity page has no empty context column");
  await page.locator('.kv-tabs [data-kv-tab-button="skills"]').click();
  await page.waitForSelector(".kv-skill-card");
  assert.match(await page.locator(".kv-skill-card").first().innerText(), /Demo Skill[\s\S]*构建技能[\s\S]*3 个文件/);
  assert.equal(await page.locator(".kv-skill-card").count(), 2);
  const demoCard = page.locator(".kv-skill-card", {hasText: "Demo Skill"});
  const skillActions = demoCard.locator(".kv-skill-actions .kv-open");
  assert.equal(await skillActions.count(), 3);
  const skillNames = await skillActions.evaluateAll(nodes => nodes.map(node => node.getAttribute("aria-label")));
  assert.deepEqual(skillNames, ["在本地 VSCode 打开「Demo Skill」", "在 Obsidian 打开「Demo Skill」", "复制技能路径「Demo Skill」"]);
  assert.equal(await page.locator('.kv-skill-card a.kv-open[href^="vscode://vscode-remote"]').count(), 0);
  assert.equal(await page.locator(".kv-skill-card .kv-open span").count(), 0, "skill actions are icon-only");
  // Source and scope are always spelled out next to the auto-enable switch.
  assert.match(await demoCard.innerText(), /vault 技能[\s\S]*全局[\s\S]*任务自动启用/);
  assert.match(await page.locator(".kv-skill-card", {hasText: "一个名字非常长"}).innerText(), /vault 技能[\s\S]*项目 · Demo/);
  const globalSwitch = demoCard.locator("[data-kv-skill-auto]");
  assert.equal(await globalSwitch.getAttribute("role"), "switch");
  assert.equal(await globalSwitch.isChecked(), false);
  await page.evaluate(() => {
    window.__vaultConfirmCalls = [];
    window.confirm = message => {
      window.__vaultConfirmCalls.push(message);
      return true;
    };
  });
  await demoCard.locator(".kv-skill-auto").click();
  await page.waitForFunction(() => document.querySelector('[data-kv-skill-auto="vault-skill:global:demo"]')?.checked === true);
  assert.match(await page.evaluate(() => window.__vaultConfirmCalls[0] || ""), /所有已绑定知识库的项目/);
  assert.deepEqual(await page.evaluate(() => window.__vaultSkillAutoCalls.map(call => ({key: call.key, auto: call.auto_attach, confirm: call.confirm_global}))), [
    {key: "vault-skill:global:demo", auto: true, confirm: true},
  ]);
  const projectCard = page.locator(".kv-skill-card", {hasText: "一个名字非常长"});
  await projectCard.locator(".kv-skill-auto").click();
  await page.waitForFunction(() => document.querySelector('[data-kv-skill-auto="vault-skill:project:p1:long-skill"]')?.checked === true);
  assert.deepEqual(await page.evaluate(() => window.__vaultSkillAutoCalls.map(call => ({key: call.key, auto: call.auto_attach, confirm: call.confirm_global}))), [
    {key: "vault-skill:global:demo", auto: true, confirm: true},
    {key: "vault-skill:project:p1:long-skill", auto: true, confirm: false},
  ]);

  await demoCard.locator("[data-kv-skill-view]").click();
  const manifest = page.locator(".kv-skill-manifest");
  await manifest.locator("pre:visible").waitFor();
  assert.match(await manifest.locator("pre").innerText(), /name: Demo Skill[\s\S]*# Raw SKILL.md/);
  await page.keyboard.press("Escape");
  await projectCard.locator("[data-kv-skill-view]").click();
  await manifest.getByText("找不到 SKILL.md。").waitFor();
  await page.keyboard.press("Escape");
  await manifest.waitFor({state: "hidden"});
  assert.equal(await page.locator(".kv-skill-card").getByText(/开启后/).count(), 0);

  // The skill card copy button also keeps focus while its notice appears and
  // expires; its live region is the same global banner.
  const skillCopy = demoCard.locator("[data-kv-copy]");
  const skillCopyPath = await skillCopy.getAttribute("data-kv-copy");
  await skillCopy.focus();
  assert.equal(await page.evaluate(() => document.activeElement?.getAttribute("aria-label")), "复制技能路径「Demo Skill」");
  await page.keyboard.press("Enter");
  // The auto-enable notice from the switch above may still be on screen, so
  // wait for the copy notice itself rather than any success banner.
  await page.waitForFunction(() => document.querySelector(".banner.success")?.textContent.includes("已复制绝对路径"), null, {timeout: 5000});
  assert.match(await page.locator(".banner.success").textContent(), /已复制绝对路径/);
  assert.equal(await page.evaluate(() => document.activeElement?.getAttribute("data-kv-copy")), skillCopyPath, "copy keeps focus on the skill copy button");
  assert.equal(await page.locator(".banner-stack").getAttribute("role"), null);
  assert.equal(await page.locator("#app-status").getAttribute("role"), "status");
  await page.waitForFunction(() => document.querySelector("#app-status")?.textContent.includes("已复制绝对路径"));
  await page.waitForSelector(".banner.success", {state: "detached", timeout: 7000});
  assert.match(await page.locator("#app-status").textContent(), /已复制绝对路径/, "the notice outlives the visual banner");
  assert.equal(await page.evaluate(() => document.activeElement?.getAttribute("data-kv-copy")), skillCopyPath, "banner expiry keeps focus on the skill copy button");
  const skillLayout = await page.evaluate(() => {
    const card = [...document.querySelectorAll(".kv-skill-card")].find(node => node.textContent.includes("一个名字非常长的技能包"));
    const footer = card.querySelector(".kv-skill-actions");
    const actions = footer.querySelector(".kv-open-actions").getBoundingClientRect();
    const title = card.querySelector("header strong").getBoundingClientRect();
    const description = card.querySelector("p").getBoundingClientRect();
    const cardRect = card.getBoundingClientRect();
    return {
      footerIsLast: card.lastElementChild?.classList.contains("kv-skill-status"),
      rightGap: cardRect.right - actions.right,
      actionsTop: actions.top,
      descriptionBottom: description.bottom,
      footerTop: footer.getBoundingClientRect().top,
      cardTop: cardRect.top,
      titleWidth: title.width,
      cardOverflow: card.scrollWidth - card.clientWidth,
      overflow: document.documentElement.scrollWidth - window.innerWidth,
    };
  });
  assert.equal(skillLayout.footerIsLast, false, "active skill cards have no repeated auto-attach explanation");
  assert.ok(skillLayout.footerTop > skillLayout.cardTop, "skill actions sit below the file count");
  assert.ok(skillLayout.actionsTop >= skillLayout.descriptionBottom - 1, "skill actions never squeeze the long title or description");
  assert.ok(skillLayout.rightGap >= 0 && skillLayout.rightGap <= 24, "skill actions are right-aligned inside the card padding");
  assert.ok(skillLayout.titleWidth > 80, "a long skill name keeps a usable title width");
  assert.ok(skillLayout.cardOverflow <= 1, "long skill cards do not overflow internally");
  assert.ok(skillLayout.overflow <= 1, "skills tab has no horizontal overflow");
  // The skills tab is a card grid, not a reading column: it spans the page and
  // gains columns on wider screens instead of stopping at a fixed width.
  const skillGrid = () => page.evaluate(() => {
    const grid = document.querySelector(".kv-skill-grid");
    const bar = document.querySelector(".kv-topbar").getBoundingClientRect();
    const rect = grid.getBoundingClientRect();
    return {
      columns: getComputedStyle(grid).gridTemplateColumns.split(" ").length,
      leftGap: Math.abs(rect.left - bar.left),
      rightGap: Math.abs(bar.right - rect.right),
      cardWidth: grid.querySelector(".kv-skill-card").getBoundingClientRect().width,
      overflow: document.documentElement.scrollWidth - window.innerWidth,
    };
  });
  let grid = await skillGrid();
  assert.ok(grid.leftGap < 2 && grid.rightGap < 2, "1280px skills grid spans the page width");
  assert.equal(grid.columns, 3, "1280px skills grid has three columns");
  await page.setViewportSize({width: 1920, height: 1080});
  await page.waitForTimeout(60);
  grid = await skillGrid();
  assert.ok(grid.leftGap < 2 && grid.rightGap < 2, "1920px skills grid spans the page width");
  assert.equal(grid.columns, 5, "1920px skills grid has five columns");
  assert.ok(grid.cardWidth >= 280 && grid.cardWidth <= 360, "1920px skill cards keep a readable width");
  assert.ok(grid.overflow <= 1, "1920px skills tab has no horizontal overflow");
  await page.setViewportSize({width: 1280, height: 900});
  await page.waitForTimeout(60);
  await page.screenshot({path: resolve(screenshots, "knowledge-vault-skills.png"), fullPage: false});

  await axe(page, "desktop");
  assert.deepEqual(errors, []);

  // Deep link bypasses navigation state and fetches the document.
  await page.goto(`${url}/?deep=1#knowledge?doc=doc-1&scope=project&project=p1`, {waitUntil: "networkidle"});
  await page.waitForSelector(".kv-doc-body");
  assert.equal((await page.locator(".kv-doc-head h1").textContent()).trim(), "构建指南");

  // A deep-linked document reopens only its ancestor folders, so its row is
  // visible while every sibling directory stays collapsed.
  await page.goto(`${url}/?deep=nested#knowledge?doc=g-deep&scope=global`, {waitUntil: "networkidle"});
  await page.waitForSelector(".kv-doc-body");
  assert.equal((await page.locator(".kv-doc-head h1").textContent()).trim(), "深入指南");
  await page.waitForSelector('a[data-kv-doc="g-deep"]');
  assert.equal(await page.locator('[data-kv-toggle="g-index"]').getAttribute("aria-expanded"), "true");
  assert.equal(await page.locator('[data-kv-toggle="g-folder"]').getAttribute("aria-expanded"), "true");
  assert.equal(await page.locator('[data-kv-toggle="g-sub"]').getAttribute("aria-expanded"), "true");
  assert.equal(await page.locator('[data-kv-toggle="g-other"]').getAttribute("aria-expanded"), "false");
  assert.equal(await page.locator('[data-kv-toggle="vault-dir:projects"]').getAttribute("aria-expanded"), "false", "the project branch stays collapsed for a global deep link");
  assert.equal(await page.locator('a[data-kv-doc="g-other-doc"]').count(), 0, "sibling folders stay collapsed");
  assert.equal(await page.locator('a[data-kv-doc="g-deep"]').getAttribute("aria-current"), "page");

  // Fenced `#` lines never become outline entries, and outline links attach by
  // text/level even when the index omits a heading that the file renders.
  await page.goto(`${url}/?fence=1#knowledge?doc=doc-fence&scope=global`, {waitUntil: "networkidle"});
  await page.waitForSelector(".kv-doc-body");
  const outlineText = await page.locator(".kv-outline").innerText();
  assert.match(outlineText, /真标题/);
  assert.doesNotMatch(outlineText, /注释/);
  assert.equal(await page.locator('a[data-kv-outline="kv-real-title"]').count(), 1);
  assert.equal(await page.locator("h3#kv-real-title").count(), 0, "the extra heading must not steal the outline id");
  await page.locator('a[data-kv-outline="kv-real-title"]').click();
  await page.waitForTimeout(80);
  assert.deepEqual(await page.evaluate(() => ({
    id: document.activeElement?.id,
    tag: document.activeElement?.tagName,
    text: document.activeElement?.textContent,
  })), {id: "kv-real-title", tag: "H2", text: "真标题"});

  // A deep link to a document deleted on disk clears the stale selection,
  // returns to the activity list, refreshes the tree and explains why.
  await page.goto(`${url}/?deep=2#knowledge?doc=missing&scope=global`, {waitUntil: "networkidle"});
  await page.waitForSelector(".kv-activity");
  assert.equal(await page.locator(".kv-state-error").count(), 0, "a deleted document must not leave a dead error card");
  assert.equal(await page.evaluate(() => location.hash), "#knowledge", "the stale document hash is cleared");
  await page.waitForSelector(".banner.success");
  assert.match(await page.locator(".banner.success").innerText(), /文件已不存在/);
  assert.ok(await page.evaluate(() => window.__vaultTreeRequests.length) >= 1, "the directory tree is refreshed");

  // A long title wraps naturally on its own line instead of being squeezed by
  // the action buttons, and the three icons stay at the breadcrumb's right end.
  await page.goto(`${url}/?long=1#knowledge?doc=long-doc&scope=global`, {waitUntil: "networkidle"});
  await page.waitForSelector(".kv-doc-body");
  assert.match(await page.locator(".kv-doc-head h1").textContent(), /一个很长的知识库文档标题/);
  doc = await docGeometry();
  assert.ok(Math.abs(doc.title.width - doc.head.width) < 1, "long title spans the full content width");
  assert.ok(doc.title.top >= doc.toolbar.bottom - 1, "long title stays below the action row");
  assert.ok(doc.actions.top >= doc.toolbar.top - 1 && doc.actions.bottom <= doc.toolbar.bottom + 1);
  assert.ok(doc.overflow <= 1, "long title does not overflow horizontally");
  assert.equal(await page.locator(".kv-doc-toolbar .kv-open").count(), 3);

  // An unregistered Obsidian vault greys out only that icon and explains why.
  await page.goto(`${url}/?obsidian=off#knowledge?doc=doc-1&scope=project&project=p1`, {waitUntil: "networkidle"});
  await page.waitForSelector(".kv-doc-body");
  const disabledObsidian = page.locator(".kv-doc-toolbar button.kv-open[disabled]");
  assert.equal(await disabledObsidian.count(), 1);
  assert.match(await disabledObsidian.getAttribute("title"), /先在 Obsidian 打开该文件夹/);
  assert.match(await disabledObsidian.getAttribute("aria-label"), /在 Obsidian 打开[\s\S]*先在 Obsidian 打开该文件夹/);
  assert.equal(await page.locator('.kv-doc-toolbar a.kv-open[href^="obsidian://"]').count(), 0);
  assert.equal(await page.locator('.kv-doc-toolbar a.kv-open[href^="vscode://file/"]').count(), 1);
  assert.equal(await page.locator(".kv-doc-toolbar .kv-open").count(), 3);

  // Remote access: the server reports open_available=false, so the document
  // toolbar and the directory header keep only the copy action. No editor
  // links, disabled placeholders, or local paths in titles may remain.
  await page.goto(`${url}/?remote=1#knowledge?doc=doc-1&scope=project&project=p1`, {waitUntil: "networkidle"});
  await page.waitForSelector(".kv-doc-body");
  await page.waitForFunction(() => document.querySelectorAll(".kv-panel-tools .kv-open").length === 1);
  assert.equal(await page.locator(".kv-doc-toolbar .kv-open").count(), 1, "remote document header keeps only copy");
  assert.equal(await page.locator(".kv-doc-toolbar .kv-open[data-kv-copy]").count(), 1);
  assert.equal(await page.locator('.kv-doc-toolbar a.kv-open[href^="vscode://"], .kv-doc-toolbar a.kv-open[href^="obsidian://"]').count(), 0);
  assert.equal(await page.locator(".kv-panel-tools .kv-open").count(), 1, "remote directory header keeps only copy");
  assert.equal(await page.locator(".kv-panel-tools [data-kv-reveal]").count(), 0);
  assert.equal(await page.locator('.kv-panel-tools a.kv-open[href^="vscode://"], .kv-panel-tools a.kv-open[href^="obsidian://"]').count(), 0);
  assert.equal(await page.locator(".kv-panel-tools .kv-open[disabled]").count(), 0, "no disabled editor placeholders");
  const remoteTitles = await page.locator(".kv-doc-toolbar .kv-open, .kv-panel-tools .kv-open").evaluateAll(nodes => nodes.map(node => [node.getAttribute("title"), node.getAttribute("aria-label")].join("|")));
  assert.ok(remoteTitles.every(text => !text.includes("/srv/")), `remote controls never expose local paths: ${remoteTitles.join(", ")}`);
  await axe(page, "knowledge remote header");

  // Address bar: opening a document updates the hash in place (no reload, no
  // history growth); every top-level view switch drops the knowledge hash so a
  // refresh restores the view the user is actually on.
  await page.goto(url, {waitUntil: "networkidle"});
  await page.evaluate(() => document.querySelector("[data-view=knowledge]")?.click());
  await page.waitForSelector(".kv-tree-link", {timeout: 15000});
  await expandProjectTree(page);
  const deepLinkHistory = await page.evaluate(() => history.length);
  await page.evaluate(() => { window.__deepLinkMarker = "alive"; });
  await page.locator('nav.kv-tree-panel a[data-kv-doc="doc-1"]').click();
  await page.waitForSelector(".kv-doc-body");
  await page.waitForFunction(() => location.hash.startsWith("#knowledge?doc=doc-1"));
  assert.equal(await page.evaluate(() => window.__deepLinkMarker), "alive", "opening a document is an in-page update, not a reload");
  assert.equal(await page.evaluate(() => history.length), deepLinkHistory, "opening a document replaces the hash instead of stacking history");

  await page.evaluate(() => document.querySelector("[data-view=tasks]")?.click());
  await page.waitForSelector(".task-list", {timeout: 15000});
  assert.equal(await page.evaluate(() => location.hash), "", "leaving knowledge drops its deep-link hash");
  await page.reload({waitUntil: "networkidle"});
  await page.waitForSelector(".task-list", {timeout: 15000});
  assert.equal(await page.locator(".knowledge-vault").count(), 0, "refresh stays on the tasks view");

  await page.evaluate(() => document.querySelector("[data-view=knowledge]")?.click());
  await page.waitForSelector(".kv-tree-link", {timeout: 15000});
  await expandProjectTree(page);
  await page.locator('nav.kv-tree-panel a[data-kv-doc="doc-1"]').click();
  await page.waitForSelector(".kv-doc-body");
  await page.waitForFunction(() => location.hash.startsWith("#knowledge?doc=doc-1"));
  await page.evaluate(() => document.querySelector("[data-view=advanced]")?.click());
  await page.waitForSelector("#language-setting", {timeout: 15000});
  assert.equal(await page.evaluate(() => location.hash), "", "settings navigation drops the knowledge hash");
  await page.reload({waitUntil: "networkidle"});
  await page.waitForSelector("#language-setting", {timeout: 15000});
  assert.equal(await page.locator(".knowledge-vault").count(), 0, "refresh stays on the settings view");

  // A direct deep link still opens the referenced document.
  await page.goto(`${url}/#knowledge?doc=doc-1&scope=project&project=p1`, {waitUntil: "networkidle"});
  await page.waitForSelector(".kv-doc-body");
  assert.match(await page.evaluate(() => location.hash), /^#knowledge\?doc=doc-1/);
  assert.equal((await page.locator(".kv-doc-head h1").textContent()).trim(), "构建指南");

  // Settings integration: the gear dialog reports health and owns Git. Index
  // maintenance is automatic now, so the removed rebuild button must stay
  // gone; the long vault path proves the freshly loaded settings reached the
  // dialog.
  await page.locator(".kv-settings-trigger").click();
  await page.waitForSelector("#kv-settings-dialog", {state: "visible"});
  await page.waitForSelector(".kv-settings-section.kv-git", {timeout: 5000});
  await page.waitForFunction(() => document.querySelector("#kv-settings-dialog")?.innerText.includes("一个很长的目录名称"));
  const settingsText = await page.locator("#kv-settings-dialog").innerText();
  assert.doesNotMatch(settingsText, /索引操作/);
  const indexRow = page.locator("#kv-settings-dialog dt").filter({hasText: /^索引$/});
  assert.equal(await indexRow.count(), 1);
  assert.equal(await indexRow.locator("..").locator("dd").innerText(), "已就绪");
  assert.equal(await page.locator("#kv-settings-dialog .knowledge-vault-import").count(), 0);
  assert.equal(await page.locator("#kv-settings-rebuild").count(), 0, "index maintenance is automatic; no rebuild button");
  assert.equal(await page.locator("#knowledge-vault-rebuild").count(), 0, "advanced settings duplicate rebuild is out of this page");
  assert.doesNotMatch(settingsText, /远程主机|Remote host/);
  assert.equal(await page.locator("#kv-settings-dialog").getByText("远程主机").count(), 0);
  assert.equal(await page.locator("#kv-settings-dialog [href*='vscode-remote']").count(), 0);

  // Git starts uninitialized, then init/remote/commit/push/sync all run from
  // the same panel. The authenticated status now carries the full SSH remote
  // (user/host/path) so the owner can read and copy it.
  const gitSection = page.locator(".kv-settings-section.kv-git");
  assert.match(await gitSection.innerText(), /未初始化/);
  await page.locator("#kv-git-init").click();
  await page.waitForSelector("#kv-git-remote-input", {timeout: 5000});
  assert.match(await gitSection.innerText(), /已初始化/);
  await page.fill("#kv-git-remote-input", "git@example.com:org/repo.git");
  await page.fill("#kv-git-branch-input", "main");
  await page.locator("#kv-git-remote-save").click();
  await page.waitForFunction(() => document.querySelector(".kv-git .kv-settings-notice.success")?.textContent.includes("SSH remote 与分支已保存"));
  assert.deepEqual(await page.evaluate(() => window.__vaultGitRemotePayload), {remote: "git@example.com:org/repo.git", branch: "main"});
  assert.match(await gitSection.innerText(), /git@example\.com:org\/repo\.git/);
  assert.doesNotMatch(await gitSection.innerText(), /git@example\.com:…/);

  // Both the library path and the full remote offer copy buttons wired to the
  // shared data-kv-copy handler, with accessible labels.
  const vaultCopy = page.locator('#kv-settings-dialog .kv-settings-copy button[aria-label="复制库路径"]');
  assert.equal(await vaultCopy.count(), 1);
  assert.equal(await vaultCopy.getAttribute("data-kv-copy"), LONG_VAULT_PATH);
  assert.equal(await vaultCopy.getAttribute("title"), "复制库路径");
  await vaultCopy.click();
  await page.waitForFunction(path => navigator.clipboard.readText().then(text => text === path), LONG_VAULT_PATH);
  const remoteCopy = page.locator('#kv-settings-dialog .kv-settings-copy button[aria-label="复制远程地址"]');
  assert.equal(await remoteCopy.count(), 1);
  assert.equal(await remoteCopy.getAttribute("data-kv-copy"), "git@example.com:org/repo.git");
  assert.equal(await remoteCopy.getAttribute("title"), "复制远程地址");
  await remoteCopy.click();
  await page.waitForFunction(() => navigator.clipboard.readText().then(text => text === "git@example.com:org/repo.git"));

  const gitFormGeometry = () => page.evaluate(() => {
    const dialog = document.querySelector("#kv-settings-dialog");
    const box = selector => document.querySelector(selector).getBoundingClientRect();
    return {
      remote: box("#kv-git-remote-input"),
      branch: box("#kv-git-branch-input"),
      save: box("#kv-git-remote-save"),
      message: box("#kv-git-commit-message"),
      commit: box("#kv-git-commit"),
      overflow: dialog.scrollWidth - dialog.clientWidth,
    };
  });
  // The two form rows share one column set: the commit message spans remote +
  // branch, and the commit button's right edge lines up with 保存设置.
  const desktopForm = await gitFormGeometry();
  assert.ok(Math.abs(desktopForm.message.left - desktopForm.remote.left) <= 1, "commit row starts with the remote input");
  assert.ok(Math.abs(desktopForm.message.right - desktopForm.branch.right) <= 1, "commit message spans remote and branch");
  assert.ok(Math.abs(desktopForm.commit.right - desktopForm.save.right) <= 1, "commit and save buttons share a right edge");
  assert.ok(Math.abs(desktopForm.commit.bottom - desktopForm.message.bottom) <= 1, "commit button shares the message row baseline");
  assert.ok(desktopForm.commit.left >= desktopForm.message.right - 1, "commit button stays right of the message input");
  assert.ok(desktopForm.message.top >= desktopForm.remote.bottom - 1, "form rows do not overlap");
  assert.ok(desktopForm.overflow <= 1, "Git form has no horizontal overflow");

  // 800px is still above the stacking breakpoint and keeps the same alignment.
  await page.setViewportSize({width: 800, height: 900});
  await page.waitForTimeout(80);
  const narrowForm = await gitFormGeometry();
  assert.ok(Math.abs(narrowForm.message.right - narrowForm.branch.right) <= 1, "narrow commit message still spans both inputs");
  assert.ok(Math.abs(narrowForm.commit.right - narrowForm.save.right) <= 1, "narrow commit and save buttons share a right edge");
  assert.ok(Math.abs(narrowForm.commit.bottom - narrowForm.message.bottom) <= 1, "narrow commit button shares the message row baseline");
  assert.ok(narrowForm.message.top >= narrowForm.remote.bottom - 1, "narrow rows do not overlap");
  assert.ok(narrowForm.overflow <= 1, "narrow Git form has no horizontal overflow");
  await page.setViewportSize({width: 1280, height: 900});
  await page.waitForTimeout(80);

  // Invalid remote is rejected inline, keeps the typed value for correction,
  // and leaves the previously saved full remote untouched.
  await page.fill("#kv-git-remote-input", "git@example.com:repo;touch /tmp/pwned");
  await page.locator("#kv-git-remote-save").click();
  await page.waitForSelector(".kv-git .kv-settings-notice.error[role='alert']", {timeout: 5000});
  assert.match(await page.locator(".kv-git .kv-settings-notice.error[role='alert']").innerText(), /SSH remote 格式无效/);
  assert.equal(await page.inputValue("#kv-git-remote-input"), "git@example.com:repo;touch /tmp/pwned");
  assert.match(await gitSection.innerText(), /git@example\.com:org\/repo\.git/);

  // Dirty worktree enables commit but disables pull/sync. Reopening the gear
  // refreshes the Git status from the API.
  await page.evaluate(() => { window.__vaultGit.clean = false; window.__vaultGit.changed = 2; });
  await page.locator("#kv-settings-dialog [data-kv-settings-close]").first().click();
  await page.locator(".kv-settings-trigger").click();
  await page.waitForSelector("#kv-git-commit:not([disabled])", {timeout: 5000});
  assert.match(await page.locator(".kv-settings-section.kv-git").innerText(), /有 2 个未提交修改/);
  assert.match(await page.locator("#kv-git-pull").getAttribute("disabled"), /.*/, "pull is disabled while dirty");
  assert.match(await page.locator("#kv-git-sync").getAttribute("disabled"), /.*/, "sync is disabled while dirty");
  await page.fill("#kv-git-commit-message", "浏览器提交");
  await page.locator("#kv-git-commit").click();
  await page.waitForFunction(() => document.querySelector(".kv-git .kv-settings-notice.success")?.textContent.includes("已提交"));
  assert.match(await page.locator(".kv-settings-section.kv-git").innerText(), /干净/);
  await page.waitForSelector("#kv-git-push:not([disabled])", {timeout: 5000});
  await page.locator("#kv-git-push").click();
  await page.waitForFunction(() => document.querySelector(".kv-git .kv-settings-notice.success")?.textContent.includes("已推送到远程"));
  await page.waitForSelector("#kv-git-sync:not([disabled])", {timeout: 5000});
  await page.locator("#kv-git-sync").click();
  await page.waitForFunction(() => document.querySelector(".kv-git .kv-settings-notice.success")?.textContent.includes("已同步"));
  assert.match(await page.locator(".kv-settings-section.kv-git").innerText(), /已同步/);

  // Desktop alignment: every dt/dd row starts on the same top edge and every
  // value column shares one left edge, including the long vault path and the
  // Git rows.
  const settingsLayout = await page.evaluate(() => {
    const dialog = document.querySelector("#kv-settings-dialog");
    const rows = [...dialog.querySelectorAll("dl > div")].map(row => {
      const dtElement = row.querySelector("dt");
      const dt = dtElement.getBoundingClientRect();
      const dd = row.querySelector("dd").getBoundingClientRect();
      return {label: dtElement.textContent.trim(), dtTop: dt.top, ddTop: dd.top, ddLeft: dd.left};
    });
    return {
      rows,
      dialogOverflow: dialog.scrollWidth - dialog.clientWidth,
      pageOverflow: document.documentElement.scrollWidth - window.innerWidth,
      remoteHostRows: [...dialog.querySelectorAll("dt")].filter(node => node.textContent.includes("远程主机")).length,
    };
  });
  assert.ok(settingsLayout.rows.length >= 10, "main and Git rows are both measured");
  for (const row of settingsLayout.rows) {
    assert.ok(Math.abs(row.dtTop - row.ddTop) <= 2, `${row.label}: dt/dd top edges differ by ${Math.abs(row.dtTop - row.ddTop)}px`);
  }
  const valueLefts = [...new Set(settingsLayout.rows.map(row => Math.round(row.ddLeft)))];
  assert.equal(valueLefts.length, 1, `value columns share one left edge: ${JSON.stringify(valueLefts)}`);
  assert.ok(settingsLayout.dialogOverflow <= 1, "long paths wrap without horizontal overflow");
  assert.ok(settingsLayout.pageOverflow <= 1, "settings dialog does not overflow the page");
  assert.equal(settingsLayout.remoteHostRows, 0);
  await page.screenshot({path: resolve(screenshots, "knowledge-vault-settings-git.png"), fullPage: false});

  // Native ESC dismissal is sticky: it must clear the dialog's open intent so
  // the next page render cannot reopen it behind the Owner's back. The close
  // button keeps the same contract.
  await page.keyboard.press("Escape");
  await page.waitForFunction(() => document.querySelector("#kv-settings-dialog")?.open === false);
  await page.locator("[data-kv-activity]").click();
  await page.waitForSelector('.knowledge-vault[data-kv-tab="knowledge"] .kv-activity');
  assert.equal(await page.locator("#kv-settings-dialog").evaluate(dialog => dialog.open), false, "ESC close survives the next render");
  await page.locator(".kv-settings-trigger").click();
  await page.waitForSelector("#kv-settings-dialog[open]");
  await page.locator("#kv-settings-dialog [data-kv-settings-close]").first().click();
  await page.waitForFunction(() => document.querySelector("#kv-settings-dialog")?.open === false);
  await page.locator('.kv-tabs [data-kv-tab-button="knowledge"]').click();
  await page.waitForSelector('.knowledge-vault[data-kv-tab="knowledge"]');
  assert.equal(await page.locator("#kv-settings-dialog").evaluate(dialog => dialog.open), false, "close button dismissal survives the next render");

  // Mobile: one column, list -> doc -> back keeps scroll, copy path only.
  await page.setViewportSize({width: 390, height: 844});
  await page.goto(url, {waitUntil: "networkidle"});
  await page.evaluate(() => document.querySelector("[data-view=knowledge]")?.click());
  await page.waitForSelector(".kv-tree-link");
  assert.equal(await page.locator(".kv-tree-panel").isVisible(), true);
  assert.equal(await page.locator(".kv-tree-resizer").isVisible(), false, "phones have no drag handle");
  assert.equal(await page.locator("[data-kv-sidebar-toggle]").isVisible(), false, "phones hide the collapse control");
  assert.equal(await page.locator("[data-kv-files-toggle]").isVisible(), true, "phones keep the file/tree mode toggle");
  await page.waitForFunction(() => document.querySelectorAll(".kv-panel-tools .kv-open").length === 3);
  const mobileHeader = await page.evaluate(() => {
    const box = selector => document.querySelector(selector).getBoundingClientRect();
    const head = box(".kv-panel-head");
    const files = box(".kv-panel-head [data-kv-files-toggle]");
    const tools = box(".kv-panel-tools");
    const panel = box(".kv-tree-panel");
    return {head, files, tools, panel, overflow: document.documentElement.scrollWidth - window.innerWidth};
  });
  assert.ok(mobileHeader.files.right <= mobileHeader.panel.right + 1, "390px keeps the files pill inside the panel");
  assert.ok(mobileHeader.tools.right <= mobileHeader.panel.right + 1, "390px keeps directory actions inside the panel");
  assert.ok(mobileHeader.overflow <= 1, "390px directory header does not overflow");
  // The files-mode pill still switches the phone panel to the real directory.
  await page.locator("[data-kv-files-toggle]").click();
  await page.waitForSelector(".kv-files-path");
  assert.equal(await page.locator("[data-kv-files-toggle]").getAttribute("aria-pressed"), "true");
  assert.equal((await page.locator("[data-kv-files-toggle]").innerText()).trim(), "文件模式");
  assert.match(await page.locator(".kv-files-path").innerText(), /vault 根目录/);
  await page.locator("[data-kv-files-toggle]").click();
  await page.waitForSelector(".kv-tree-list");
  assert.equal(await page.locator("[data-kv-files-toggle]").getAttribute("aria-pressed"), "false");
  await page.screenshot({path: resolve(screenshots, "knowledge-vault-mobile-list.png"), fullPage: false});
  assert.equal(await page.locator(".kv-doc-panel").isVisible(), false);
  layout = await topbarLayout(page);
  assert.ok(layout.overflow <= 1, "390px has no horizontal overflow");
  assert.ok(layout.tabTopSpread < 1, "390px keeps both tabs on one row");
  assert.equal(layout.skillsVisible, true, "390px shows the skills tab directly");
  assert.equal(layout.settingsVisible, true, "390px shows the settings gear directly");
  assert.equal(layout.moreCount, 0, "390px has no more trigger or menu");
  assert.equal(layout.tabsOverflowX, "auto", "the mobile tab strip scrolls horizontally when needed");
  // Tabs, search and settings share the row under the title, all at least 40px.
  assert.ok(layout.controls.top < layout.tabBottom, "390px keeps tabs and controls on one row");
  assert.ok(Math.abs(layout.controls.centerY - layout.tabCenterY) < 2, "390px centers the controls with the tabs");
  assert.ok(layout.search.left > layout.tabRight, "390px places search and settings after the tabs");
  assert.ok(layout.settings.right <= 390 + 1, "390px keeps the gear inside the viewport");
  assert.ok(layout.tabHeight >= 40 && layout.searchHeight >= 40 && layout.settingsHeight >= 40, `390px touch targets are at least 40px: ${JSON.stringify({tab: layout.tabHeight, search: layout.searchHeight, settings: layout.settingsHeight})}`);
  assert.ok(layout.searchWidth >= 40 && layout.settingsWidth >= 40, "390px search and settings are at least 40px wide");

  // The skills tab is keyboard reachable and activates with Enter.
  await page.locator('.kv-tabs [data-kv-tab-button="skills"]').focus();
  assert.equal(await page.evaluate(() => document.activeElement?.dataset.kvTabButton), "skills");
  await page.keyboard.press("Enter");
  await page.waitForSelector(".kv-skill-card");
  assert.equal(await page.locator('.kv-tabs [data-kv-tab-button="skills"]').getAttribute("aria-current"), "page");
  const mobileSkillActions = page.locator(".kv-skill-card").first().locator(".kv-skill-actions .kv-open");
  assert.equal(await mobileSkillActions.count(), 3);
  assert.equal(await mobileSkillActions.first().isVisible(), true);
  assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth + 1), "390px skill cards keep three icons without overflowing");
  const mobileSkillToggle = page.locator(".kv-skill-card").first().locator(".kv-skill-auto");
  assert.equal(await mobileSkillToggle.isVisible(), true);
  assert.ok((await mobileSkillToggle.boundingBox()).height >= 40, "390px auto-enable switch is a 40px touch target");
  await page.locator('.kv-tabs [data-kv-tab-button="knowledge"]').click();
  await page.waitForSelector(".kv-tree-link");

  // The activity entry works as a two-level page on a phone too: selecting it
  // shows the activity page, and its back button returns to the directory.
  await page.locator("[data-kv-activity]").click();
  await page.waitForSelector(".kv-activity");
  assert.equal(await page.locator(".kv-tree-panel").isVisible(), false);
  assert.equal(await page.locator(".kv-doc-panel").isVisible(), true);
  assert.equal(await page.locator("[data-kv-activity]").getAttribute("aria-current"), "page");
  await page.setViewportSize({width: 320, height: 800});
  // Constrain the reader so the short fixture labels wrap even on hosts with fallback fonts.
  const mobileActivity = page.locator(".kv-activity");
  await mobileActivity.evaluate(activity => { activity.style.maxWidth = "170px"; });
  await checkHealthSummaryStates(page, "320px viewport, 170px reader", 2);
  await mobileActivity.evaluate(activity => { activity.style.maxWidth = ""; });
  await page.setViewportSize({width: 390, height: 844});
  // The reveal switch stays reachable without widening the activity page.
  await page.locator('[data-kv-activity-tab="recent"]').click();
  await page.waitForSelector(".kv-feed-day");
  assert.equal(await page.locator("[data-kv-recent-unchanged]").isVisible(), true, "390px keeps the reveal switch reachable");
  assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth + 1), "390px activity page has no horizontal overflow with the switch");
  // The preview is a full-width sheet that stops above the bottom navigation
  // and never rewrites the route; its own close button dismisses it.
  const mobileRouteBeforePreview = await page.evaluate(() => location.hash);
  await page.locator('.kv-feed [data-kv-preview="doc-1"]').click();
  await page.waitForSelector(".kv-preview-panel .kv-diff", {timeout: 5000});
  const mobilePreview = await page.evaluate(() => {
    const panel = document.querySelector(".kv-preview-panel").getBoundingClientRect();
    const nav = document.querySelector(".bottom-nav").getBoundingClientRect();
    const body = document.querySelector(".kv-preview-body.kv-diff-body");
    const code = document.querySelector(".kv-diff-row code");
    return {
      width: panel.width,
      left: panel.left,
      bottom: panel.bottom,
      navTop: nav.top,
      bodyOverflowY: getComputedStyle(body).overflowY,
      codeWhiteSpace: getComputedStyle(code).whiteSpace,
      codeRight: code.getBoundingClientRect().right,
      panelRight: panel.right,
      overflow: document.documentElement.scrollWidth - window.innerWidth,
      hash: location.hash,
    };
  });
  assert.ok(Math.abs(mobilePreview.width - 390) <= 1, `390px preview is full width: ${mobilePreview.width}`);
  assert.ok(mobilePreview.bottom <= mobilePreview.navTop + 1, "390px preview does not cover the bottom navigation");
  assert.equal(mobilePreview.bodyOverflowY, "auto", "the preview body scrolls inside the sheet");
  assert.equal(mobilePreview.codeWhiteSpace, "pre-wrap", "390px diff rows wrap long lines instead of panning");
  assert.ok(mobilePreview.codeRight <= mobilePreview.panelRight + 1, "390px diff text stays inside the sheet");
  assert.equal(mobilePreview.hash, mobileRouteBeforePreview, "the mobile preview keeps the route");
  assert.ok(mobilePreview.overflow <= 1, "390px preview has no horizontal overflow");
  await page.locator("[data-kv-preview-close]").click();
  await page.waitForTimeout(80);
  assert.equal(await page.locator(".kv-preview-panel").count(), 0, "the mobile preview closes");
  await page.locator("[data-kv-back-tree]").click();
  await page.waitForTimeout(80);
  assert.equal(await page.locator(".kv-tree-panel").isVisible(), true);
  assert.equal(await page.locator(".kv-activity").isVisible(), false);

  // The gear opens the settings dialog without a menu detour. On a phone the
  // Git form stacks into one column and nothing overflows horizontally.
  await page.locator(".kv-settings-trigger").click();
  await page.waitForSelector("#kv-settings-dialog", {state: "visible"});
  assert.equal(await page.locator("#kv-settings-dialog").evaluate(dialog => dialog.open), true);
  await page.waitForSelector("#kv-git-init", {timeout: 5000});
  await page.locator("#kv-git-init").click();
  await page.waitForSelector("#kv-git-remote-input", {timeout: 5000});
  const mobileSettingsLayout = await page.evaluate(() => {
    const dialog = document.querySelector("#kv-settings-dialog");
    const remote = document.querySelector("#kv-git-remote-input").getBoundingClientRect();
    const branch = document.querySelector("#kv-git-branch-input").getBoundingClientRect();
    const message = document.querySelector("#kv-git-commit-message").getBoundingClientRect();
    const commit = document.querySelector("#kv-git-commit").getBoundingClientRect();
    const save = document.querySelector("#kv-git-remote-save").getBoundingClientRect();
    return {
      dialogOverflow: dialog.scrollWidth - dialog.clientWidth,
      pageOverflow: document.documentElement.scrollWidth - window.innerWidth,
      stacked: branch.top >= remote.bottom - 1,
      commitStacked: commit.top >= message.bottom - 1,
      messageAligned: Math.abs(message.left - remote.left) <= 1,
      saveBeforeCommit: save.bottom <= message.top + 1,
      remoteHost: dialog.innerText.includes("远程主机"),
    };
  });
  assert.equal(mobileSettingsLayout.stacked, true, "mobile Git inputs stack vertically");
  assert.equal(mobileSettingsLayout.commitStacked, true, "mobile commit button stacks below its message");
  assert.equal(mobileSettingsLayout.messageAligned, true, "mobile commit message shares the input left edge");
  assert.equal(mobileSettingsLayout.saveBeforeCommit, true, "mobile rows do not overlap");
  assert.ok(mobileSettingsLayout.dialogOverflow <= 1, "390px settings dialog has no horizontal overflow");
  assert.ok(mobileSettingsLayout.pageOverflow <= 1, "390px settings dialog does not overflow the page");
  assert.equal(mobileSettingsLayout.remoteHost, false);
  await page.screenshot({path: resolve(screenshots, "knowledge-vault-mobile-settings.png"), fullPage: false});
  await page.locator("#kv-settings-dialog [data-kv-settings-close]").first().click();
  assert.equal(await page.locator("#kv-settings-dialog").evaluate(dialog => dialog.open), false);

  // The mobile tree also starts collapsed at the two scope roots; expand one
  // directory path to pick a document row.
  assert.equal(await page.locator('[data-kv-toggle="g-index"]').getAttribute("aria-expanded"), "false");
  assert.equal(await page.locator('nav.kv-tree-panel a[data-kv-doc="g-doc"]').count(), 0);
  await expandGlobalTree(page);

  await page.evaluate(() => window.scrollTo(0, 360));
  await page.waitForTimeout(80);
  const before = await page.evaluate(() => window.scrollY);
  await page.locator('nav.kv-tree-panel a[data-kv-doc="g-doc"]').click();
  await page.waitForSelector(".kv-doc-body");
  assert.equal(await page.locator(".kv-tree-panel").isVisible(), false);
  assert.equal(await page.locator(".kv-doc-panel").isVisible(), true);
  const mobileActions = page.locator(".kv-doc-toolbar .kv-open");
  assert.equal(await mobileActions.count(), 3);
  assert.equal(await mobileActions.nth(0).isVisible(), true, "mobile keeps local VSCode");
  assert.equal(await mobileActions.nth(1).isVisible(), true, "mobile keeps Obsidian");
  assert.equal(await mobileActions.nth(2).isVisible(), true, "mobile keeps copy path");
  const mobileSizes = await mobileActions.evaluateAll(nodes => nodes.map(node => {
    const rect = node.getBoundingClientRect();
    return {width: rect.width, height: rect.height};
  }));
  assert.ok(mobileSizes.every(size => size.width >= 26 && size.width <= 30 && size.width === size.height), `mobile action icons shrink to 28px squares: ${JSON.stringify(mobileSizes)}`);
  doc = await docGeometry();
  assert.ok(doc.actions.top >= doc.toolbar.top - 1 && doc.actions.bottom <= doc.toolbar.bottom + 1, "mobile actions share the breadcrumb row");
  assert.ok(doc.title.top >= doc.toolbar.bottom - 1, "mobile title stays on its own line");
  assert.ok(Math.abs(doc.title.width - doc.head.width) < 1, "mobile title spans the full content width");
  assert.ok((await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth + 1)), "390px document view has no horizontal overflow");
  await page.screenshot({path: resolve(screenshots, "knowledge-vault-mobile-doc.png"), fullPage: false});
  await page.locator("[data-kv-context-toggle]").first().click();
  assert.equal(await page.locator(".knowledge-vault").evaluate(element => element.classList.contains("context-open")), true);
  assert.equal(await page.locator(".kv-context-panel").isVisible(), true);
  await page.keyboard.press("Escape");
  assert.equal(await page.locator(".knowledge-vault").evaluate(element => element.classList.contains("context-open")), false);
  await page.locator("[data-kv-back]").click();
  await page.waitForTimeout(120);
  assert.equal(await page.locator(".kv-tree-panel").isVisible(), true);
  assert.ok(Math.abs((await page.evaluate(() => window.scrollY)) - before) < 80, "list scroll is restored");
  assert.ok((await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth + 1)), "390px has no horizontal overflow");
  const knowledgeFab = await page.evaluate(() => {
    const fab = document.querySelector(".app-shell > .command-palette-fab");
    const box = fab.getBoundingClientRect();
    return {
      taskView: document.body.classList.contains("task-view-active"),
      display: getComputedStyle(fab).display,
      width: box.width,
      height: box.height,
    };
  });
  assert.equal(knowledgeFab.taskView, false, "390px knowledge route is not Task view");
  assert.notEqual(knowledgeFab.display, "none", "390px knowledge route keeps the global search FAB");
  assert.ok(knowledgeFab.width >= 40 && knowledgeFab.height >= 40, "390px knowledge search FAB is a 40px target");
  await page.locator(".app-shell > .command-palette-fab").click();
  await page.waitForSelector("#command-palette", {state: "visible", timeout: 5000});
  await page.keyboard.press("Escape");
  await page.waitForFunction(() => {
    const palette = document.querySelector("#command-palette");
    return !palette || palette.open === false || getComputedStyle(palette).display === "none";
  });
  await axe(page, "mobile-390");

  await page.setViewportSize({width: 360, height: 800});
  await page.evaluate(() => window.scrollTo(0, 0));
  await page.waitForTimeout(60);
  await page.waitForTimeout(80);
  assert.ok((await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth + 1)), "360px has no horizontal overflow");
  layout = await topbarLayout(page);
  assert.ok(layout.tabTopSpread < 1, "360px keeps both tabs on one row");
  assert.equal(layout.skillsVisible, true, "360px shows the skills tab directly");
  assert.equal(layout.settingsVisible, true, "360px shows the settings gear directly");
  assert.equal(layout.moreCount, 0, "360px has no more trigger or menu");
  assert.ok(layout.overflow <= 1, "360px header has no horizontal overflow");
  assert.ok(layout.controls.top < layout.tabBottom, "360px keeps tabs and controls on one row");
  assert.ok(Math.abs(layout.controls.centerY - layout.tabCenterY) < 2, "360px centers the controls with the tabs");
  assert.ok(layout.search.left > layout.tabRight, "360px places search and settings after the tabs");
  assert.ok(layout.settings.right <= 360 + 1, "360px keeps the gear inside the viewport");
  assert.ok(layout.tabHeight >= 40 && layout.searchHeight >= 40 && layout.settingsHeight >= 40, `360px touch targets are at least 40px: ${JSON.stringify({tab: layout.tabHeight, search: layout.searchHeight, settings: layout.settingsHeight})}`);
  assert.ok(layout.searchWidth >= 40 && layout.settingsWidth >= 40, "360px search and settings are at least 40px wide");

  // A long title at the narrowest width wraps inside the content column while
  // the three icons keep their row; nothing spills sideways.
  const phone = await browser.newPage({viewport: {width: 360, height: 800}, locale: "zh-CN"});
  await phone.goto(`${url}/?long=360#knowledge?doc=long-doc&scope=global`, {waitUntil: "networkidle"});
  await phone.waitForSelector(".kv-doc-body");
  const phoneLayout = await phone.evaluate(() => {
    const rect = selector => document.querySelector(selector).getBoundingClientRect();
    const toolbar = rect(".kv-doc-toolbar");
    const title = rect(".kv-doc-head h1");
    const head = rect(".kv-doc-head");
    const icons = [...document.querySelectorAll(".kv-doc-toolbar .kv-open")];
    return {
      iconCount: icons.length,
      iconSizes: icons.map(node => {
        const box = node.getBoundingClientRect();
        return {width: box.width, height: box.height, visible: Boolean(node.offsetParent)};
      }),
      titleWidth: title.width,
      headWidth: head.width,
      titleTop: title.top,
      toolbarBottom: toolbar.bottom,
      overflow: document.documentElement.scrollWidth - window.innerWidth,
    };
  });
  assert.equal(phoneLayout.iconCount, 3);
  assert.ok(phoneLayout.iconSizes.every(size => size.visible && size.width === size.height && size.width <= 30), "360px keeps three square icons");
  assert.ok(Math.abs(phoneLayout.titleWidth - phoneLayout.headWidth) < 1, "long title spans the narrow content column");
  assert.ok(phoneLayout.titleTop >= phoneLayout.toolbarBottom - 1, "long title wraps below the icon row");
  assert.ok(phoneLayout.overflow <= 1, "360px long title does not overflow");
  await phone.close();

  await page.setViewportSize({width: 760, height: 780});
  await page.evaluate(() => window.scrollTo(0, 0));
  await page.waitForTimeout(60);
  await page.waitForTimeout(80);
  layout = await topbarLayout(page);
  assert.ok(layout.overflow <= 1, "760px has no horizontal overflow");
  assert.ok(layout.tabTopSpread < 1, "760px keeps both tabs on one row");
  assert.equal(layout.skillsVisible, true, "760px shows the skills tab directly");
  assert.equal(layout.settingsVisible, true, "760px shows the settings gear directly");
  assert.equal(layout.moreCount, 0, "760px has no more trigger or menu");
  assert.ok(layout.controls.top < layout.tabBottom, "760px keeps tabs and controls on one row");
  assert.ok(Math.abs(layout.controls.centerY - layout.tabCenterY) < 2, "760px centers the controls with the tabs");
  assert.ok(layout.tabHeight >= 40 && layout.searchHeight >= 40 && layout.settingsHeight >= 40, "760px touch targets are at least 40px");

  await page.setViewportSize({width: 1280, height: 900});
  await page.waitForTimeout(80);
  assert.ok((await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth + 1)), "1280px has no horizontal overflow");
  await page.screenshot({path: resolve(screenshots, "knowledge-vault-desktop.png"), fullPage: false});

  // One all-library tree request is shared by every scope. Switching tabs while
  // it is still in flight must not start a second request or render stale data.
  const single = await browser.newPage({viewport: {width: 1280, height: 900}, locale: "zh-CN"});
  const singleErrors = [];
  single.on("pageerror", error => singleErrors.push(error.message));
  await single.goto(`${url}/?single=1`, {waitUntil: "networkidle"});
  await single.evaluate(() => {
    window.__vaultDelays = {tree: {all: 500}};
  });
  await single.evaluate(() => document.querySelector("[data-view=knowledge]")?.click());
  await single.waitForSelector(".kv-tree-panel", {timeout: 15000});
  await single.locator('[data-kv-tab-button="skills"]').click();
  await single.locator('[data-kv-tab-button="knowledge"]').click();
  await single.waitForSelector('[data-kv-toggle="g-index"]', {timeout: 15000});
  assert.deepEqual((await single.evaluate(() => window.__vaultTreeRequests)), ["all"]);
  assert.match(await single.locator(".kv-tree-panel").innerText(), /global[\s\S]*projects/);
  assert.deepEqual(singleErrors, []);
  await single.close();

  // A failing feed must settle in its error state. Rendering re-enters the tab
  // loaders on every pass, so an automatic retry here used to hammer the
  // endpoint in an error -> render -> request loop and disable the retry button.
  const failingInbox = await browser.newPage({viewport: {width: 1280, height: 900}, locale: "zh-CN"});
  const failingInboxErrors = [];
  failingInbox.on("pageerror", error => failingInboxErrors.push(error.message));
  await failingInbox.goto(`${url}/?failInbox=1`, {waitUntil: "networkidle"});
  await failingInbox.evaluate(() => document.querySelector("[data-view=knowledge]")?.click());
  const inboxBlock = 'section[aria-labelledby="kv-activity-tab-inbox"]';
  await failingInbox.locator('[data-kv-activity-tab="inbox"]').click();
  await failingInbox.waitForSelector(`${inboxBlock} .kv-state-error`, {timeout: 15000});
  const requestCount = (target, key) => target.evaluate(name => window[name].length, `__vault${key}Requests`);
  const failedInboxStart = await requestCount(failingInbox, "Inbox");
  const healthyRecentStart = await requestCount(failingInbox, "Recent");
  assert.equal(failedInboxStart, 1, "the failing inbox is requested once on load");
  assert.ok(healthyRecentStart >= 1);
  await failingInbox.locator('[data-kv-activity-tab="recent"]').click();
  await failingInbox.locator(".kv-feed [data-kv-preview]").first().waitFor();
  await failingInbox.locator('[data-kv-activity-tab="inbox"]').click();
  await failingInbox.waitForTimeout(700);
  assert.equal(await requestCount(failingInbox, "Inbox"), failedInboxStart, "an errored feed is not retried by rendering");
  assert.equal(await requestCount(failingInbox, "Recent"), healthyRecentStart, "the healthy feed is not refetched");
  assert.match(await failingInbox.locator(inboxBlock).innerText(), /待整理加载失败/);
  assert.equal(await failingInbox.locator(`${inboxBlock} .kv-state-loading`).count(), 0, "the error state stops flickering");
  await axe(failingInbox, "activity inbox error");
  await failingInbox.locator(`${inboxBlock} [data-kv-retry]`).click();
  await failingInbox.waitForTimeout(400);
  assert.equal(await requestCount(failingInbox, "Inbox"), failedInboxStart + 1, "the retry button makes exactly one forced request");
  assert.equal(await requestCount(failingInbox, "Recent"), healthyRecentStart, "retrying the inbox leaves the healthy feed alone");
  await failingInbox.waitForTimeout(700);
  assert.equal(await requestCount(failingInbox, "Inbox"), failedInboxStart + 1, "a failed retry settles instead of looping");
  assert.match(await failingInbox.locator(inboxBlock).innerText(), /待整理加载失败/);
  assert.deepEqual(failingInboxErrors, []);
  await failingInbox.close();

  const healthPage = await browser.newPage({viewport: {width: 1280, height: 900}, locale: "en-US"});
  await healthPage.goto(`${url}/?failHealth=1&holdRecent=1&language=en-US#knowledge`);
  const healthBlock = healthPage.locator('section[aria-labelledby="kv-activity-tab-pending"]');
  await healthBlock.locator(".kv-state-error").waitFor();
  await healthPage.waitForFunction(() => !!window.__releaseVaultRecent);
  assert.equal(await requestCount(healthPage, "Health"), 1);
  await healthPage.evaluate(() => { window.__vaultHealthFail = false; });
  await healthBlock.locator("[data-kv-health-retry]").click();
  await healthPage.locator(".kv-health-summary").waitFor();
  assert.equal(await requestCount(healthPage, "Health"), 2);
  assert.equal(await requestCount(healthPage, "Recent"), 1);
  assert.equal(await requestCount(healthPage, "Inbox"), 1);
  await healthPage.locator('[data-kv-activity-tab="recent"]').click();
  assert.equal(await healthPage.locator('[aria-labelledby="kv-activity-tab-recent"] .kv-state-loading').count(), 1);
  await healthPage.evaluate(() => window.__releaseVaultRecent());
  await healthPage.locator('[data-kv-activity-tab="pending"]').click();
  await healthBlock.locator('[data-kv-preview="doc-1"]').click();
  await healthPage.locator(".kv-preview-open").click();
  await healthPage.locator(".kv-doc-meta").getByText("Helped 7 times", {exact: true}).waitFor();
  assert.equal(new URL(healthPage.url()).hash, "#knowledge?doc=doc-1&scope=project&project=p1");
  await healthPage.goto(`${url}/?language=en-US#knowledge?doc=inbox-1&scope=project&project=p1`);
  await healthPage.locator(".kv-doc-meta").waitFor();
  assert.doesNotMatch(await healthPage.locator(".kv-doc-meta").innerText(), /Helped/);
  await healthPage.goto(`${url}/?emptyHealth=1&language=en-US#knowledge`);
  await healthPage.locator('[data-kv-activity-tab="inbox"][aria-selected="true"]').waitFor();
  await healthPage.locator('[data-kv-activity-tab="pending"]').click();
  await healthBlock.getByText("No entries need revision.").waitFor();
  await healthPage.goto(`${url}/?legacyHealth=1&language=en-US#knowledge`);
  await healthBlock.locator('[data-kv-preview="legacy-1"]').click();
  await healthPage.locator(".kv-preview-panel .markdown-body").waitFor();
  assert.equal(await healthPage.locator("[data-kv-triage]").count(), 0);
  await healthPage.locator(".kv-preview-open").click();
  await healthPage.locator(".kv-doc-meta").getByText("Helped 4 times", {exact: true}).waitFor();
  assert.match(new URL(healthPage.url()).hash, /&source=legacy$/);
  assert.equal(await healthPage.locator(".kv-doc-toolbar").count(), 0);
  await healthPage.close();

  const failingBoth = await browser.newPage({viewport: {width: 1280, height: 900}, locale: "zh-CN"});
  await failingBoth.goto(`${url}/?failRecent=1&failInbox=1`, {waitUntil: "networkidle"});
  await failingBoth.evaluate(() => document.querySelector("[data-view=knowledge]")?.click());
  await failingBoth.locator('[data-kv-activity-tab="recent"]').click();
  await failingBoth.locator(".kv-activity .kv-state-error").waitFor();
  await failingBoth.locator('[data-kv-activity-tab="inbox"]').click();
  await failingBoth.locator(".kv-activity .kv-state-error").waitFor();
  const bothStart = {
    recent: await requestCount(failingBoth, "Recent"),
    inbox: await requestCount(failingBoth, "Inbox"),
  };
  await failingBoth.waitForTimeout(700);
  assert.deepEqual({
    recent: await requestCount(failingBoth, "Recent"),
    inbox: await requestCount(failingBoth, "Inbox"),
  }, bothStart, "two errored feeds stay bounded");
  assert.equal(await failingBoth.locator(".kv-activity .kv-state-error").count(), 1, "only the selected feed renders");
  await failingBoth.locator('section[aria-labelledby="kv-activity-tab-inbox"] [data-kv-retry]').click();
  await failingBoth.waitForTimeout(400);
  assert.equal(await requestCount(failingBoth, "Recent"), bothStart.recent);
  assert.equal(await requestCount(failingBoth, "Inbox"), bothStart.inbox + 1);
  await failingBoth.locator('[data-kv-activity-tab="recent"]').click();
  await failingBoth.locator('section[aria-labelledby="kv-activity-tab-recent"] [data-kv-retry]').click();
  await failingBoth.waitForTimeout(700);
  assert.deepEqual({
    recent: await requestCount(failingBoth, "Recent"),
    inbox: await requestCount(failingBoth, "Inbox"),
  }, {recent: bothStart.recent + 1, inbox: bothStart.inbox + 1}, "forced retries fail once each without starting another loop");
  await failingBoth.close();

  const triagePage = await browser.newPage({viewport: {width: 1280, height: 900}, locale: "zh-CN"});
  await triagePage.goto(`${url}/?triage=1#knowledge`);
  const activityTab = name => triagePage.locator(`[data-kv-activity-tab="${name}"]`);
  const drawer = triagePage.locator(".kv-preview-panel");
  const openPending = id => triagePage.locator(`[data-kv-preview-source="pending"][data-kv-preview="${id}"]`).click();
  const returnToKnowledge = () => triagePage.locator('[data-view="knowledge"]').first().click();
  await activityTab("pending").press("ArrowRight");
  assert.equal(await activityTab("inbox").getAttribute("aria-selected"), "true");
  await triagePage.locator('[data-kv-activity-stat="pending"]').click();
  await openPending("doc-1");
  await drawer.locator(".markdown-body").waitFor();
  assert.match(await drawer.locator(".kv-preview-meta").innerText(), /项目: Demo[\s\S]*状态: 过时[\s\S]*projects\/p1\/guides\/build.md/);
  assert.equal(await drawer.locator('a[href^="vscode:"]').count(), 1);
  assert.equal(await drawer.locator('a[href^="obsidian:"]').count(), 1);
  assert.equal(await drawer.locator(".kv-diff").count(), 0);
  assert.equal(new URL(triagePage.url()).hash, "#knowledge");
  await axe(triagePage, "pending revision preview");

  const projectDraft = async (label, path, title) => {
    await triagePage.getByRole("button", {name: label, exact: true}).click();
    const dialog = triagePage.locator("#task-dialog[open]");
    await dialog.waitFor();
    assert.equal(await dialog.locator("#task-project").inputValue(), "p1");
    assert.match(await dialog.locator('[name="title"]').inputValue(), title);
    const request = await dialog.locator('[name="request"]').inputValue();
    assert.ok(request.includes(path) && request.includes("aha2_knowledge"));
    assert.deepEqual(await triagePage.evaluate(() => window.__draftWrites), []);
    await triagePage.keyboard.press("Escape");
    await returnToKnowledge();
    return request;
  };
  const revisionDraft = await projectDraft("开修订任务", "projects/p1/guides/build.md", /核查.*构建指南/);
  assert.match(revisionDraft, /doc-1.*过时 \(stale\)/);
  assert.match(revisionDraft, /knowledge_submit.*revise.*archive/);

  await triagePage.evaluate(() => { window.__holdTriage = true; });
  await drawer.getByRole("button", {name: "仍有效"}).click();
  assert.equal(await drawer.getByRole("button", {name: "归档"}).isDisabled(), true);
  await triagePage.evaluate(() => window.__releaseTriage());
  await drawer.waitFor({state: "hidden"});
  await triagePage.waitForFunction(() => !document.querySelector('[data-kv-preview-source="pending"][data-kv-preview="doc-1"]'));
  assert.deepEqual(await triagePage.evaluate(() => window.__triageCalls), [{id: "doc-1", action: "verify", source: "projects/p1/guides/build.md", csrf: "csrf"}]);
  assert.equal(await activityTab("pending").getAttribute("aria-selected"), "true");
  assert.equal(await triagePage.locator("[data-kv-activity] .kv-count").textContent(), "34");

  const petDraft = async (label, content) => {
    await triagePage.getByRole("button", {name: label, exact: true}).click();
    const composer = triagePage.locator("#message-form textarea");
    await composer.waitFor();
    // A previous pet draft can be visible while openTask is still resolving.
    await triagePage.waitForFunction(pattern =>
      new RegExp(pattern).test(document.querySelector("#message-form textarea")?.value || ""), content.source);
    const draft = await composer.inputValue();
    assert.match(draft, content);
    assert.deepEqual(await triagePage.evaluate(() => window.__draftWrites), []);
    await returnToKnowledge();
    return draft;
  };
  await openPending("g-doc");
  await petDraft("交给宠物核查", /错误的全局指南.*g-doc.*global\/guides\/advanced\/deep.md.*wrong/);
  await drawer.locator("[data-kv-preview-close]").click();
  await activityTab("inbox").click();
  const filingDraft = await projectDraft("开整理任务", "projects/p1/inbox/idea.md", /整理.*Demo/);
  assert.match(filingDraft, /新想法.*inbox-1/);
  assert.match(filingDraft, /knowledge_submit.*move.*archive/);
  const globalDraft = await petDraft("交给宠物整理", /全局想法.*g-inbox.*global\/inbox\/idea.md/);
  assert.match(globalDraft, /aha_knowledge_read.*aha_knowledge_write.*move.*archive/);
  assert.match(globalDraft, /共 32 条，下面列出前 30 条。其余请查看 global\/inbox\//);
  assert.equal(globalDraft.split("\n").filter(line => line.startsWith("- ") && line.includes("global/inbox/")).length, 30);
  assert.doesNotMatch(globalDraft, /extra-inbox-(30|31)/);

  const inboxRow = triagePage.locator('[data-kv-preview-source="inbox"][data-kv-preview="inbox-1"]');
  await inboxRow.click();
  const archive = drawer.getByRole("button", {name: "归档"});
  await triagePage.evaluate(() => {
    window.confirm = message => {
      window.__archiveConfirmation = message;
      return false;
    };
  });
  await archive.click();
  assert.equal(await triagePage.evaluate(() => window.__triageCalls.length), 1);
  assert.match(await triagePage.evaluate(() => window.__archiveConfirmation), /新想法.*archive\//);
  const treeBeforeArchive = await requestCount(triagePage, "Tree");
  await triagePage.evaluate(() => {
    window.confirm = () => true;
    window.__holdTriage = false;
    window.__failTriage = true;
  });
  await archive.click();
  await drawer.getByRole("alert").getByText(/写入失败/).waitFor();
  assert.equal(await inboxRow.count(), 1);
  assert.equal(await archive.isEnabled(), true);
  await triagePage.evaluate(() => {
    window.__failTriage = false;
    window.__vaultRecentFail = true;
    window.__holdTriageRecent = true;
  });
  await archive.click();
  await drawer.waitFor({state: "hidden"});
  await inboxRow.waitFor({state: "hidden"});
  assert.equal(await activityTab("inbox").getAttribute("aria-selected"), "true");
  assert.ok(await requestCount(triagePage, "Tree") > treeBeforeArchive);
  assert.equal(await triagePage.locator("[data-kv-activity] .kv-count").textContent(), "33");
  await triagePage.waitForFunction(() => typeof window.__releaseVaultRecent === "function");
  await activityTab("pending").click();
  await openPending("g-doc");
  assert.equal(await drawer.getByRole("button", {name: "仍有效"}).isEnabled(), true);
  await drawer.locator("[data-kv-preview-close]").click();
  await triagePage.evaluate(() => {
    window.__holdTriageRecent = false;
    window.__releaseVaultRecent();
  });
  await activityTab("recent").click();
  await triagePage.locator(".kv-activity .kv-state-error").getByText(/最近更新加载失败/).waitFor();
  await activityTab("pending").click();
  await openPending("g-doc");
  assert.equal(await drawer.getByRole("button", {name: "仍有效"}).isEnabled(), true);
  await triagePage.close();

  // An empty diff still renders a readable state instead of an empty panel.
  const emptyPreview = await browser.newPage({viewport: {width: 390, height: 844}, locale: "zh-CN"});
  await emptyPreview.goto(`${url}/?diff=empty#knowledge`);
  await emptyPreview.locator("[data-kv-activity]").click();
  await emptyPreview.locator('[data-kv-activity-tab="recent"]').click();
  await emptyPreview.waitForSelector(".kv-feed [data-kv-preview]", {state: "visible"});
  await emptyPreview.locator('.kv-feed [data-kv-preview="doc-1"]').click();
  await emptyPreview.waitForFunction(() => document.querySelector(".kv-preview-panel")?.textContent.includes("与基线相同"), null, {timeout: 5000});
  assert.equal(await emptyPreview.locator(".kv-preview-panel .kv-diff").count(), 0, "an empty diff renders no rows");
  assert.equal(await emptyPreview.locator('[data-kv-preview-tab="diff"]').getAttribute("aria-pressed"), "true", "the change tab stays selected for an empty diff");
  assert.equal(await emptyPreview.evaluate(() => document.documentElement.scrollWidth - window.innerWidth <= 1), true);
  await emptyPreview.screenshot({path: resolve(screenshots, "knowledge-vault-diff-empty-390.png"), fullPage: false});
  await emptyPreview.close();

  // No git history: the preview explains why and opens the full text by
  // itself. Switching back to 变化 keeps the explanation and the body.
  const unavailablePreview = await browser.newPage({viewport: {width: 390, height: 844}, locale: "zh-CN"});
  await unavailablePreview.goto(`${url}/?diff=unavailable#knowledge`);
  await unavailablePreview.locator("[data-kv-activity]").click();
  await unavailablePreview.locator('[data-kv-activity-tab="recent"]').click();
  await unavailablePreview.waitForSelector(".kv-feed [data-kv-preview]", {state: "visible"});
  await unavailablePreview.locator('.kv-feed [data-kv-preview="doc-1"]').click();
  await unavailablePreview.waitForSelector(".kv-preview-panel .kv-preview-notice", {timeout: 5000});
  assert.match(await unavailablePreview.locator(".kv-preview-panel .kv-preview-notice").innerText(), /无法显示变更：知识库不是 git 仓库/);
  assert.equal(await unavailablePreview.locator('[data-kv-preview-tab="full"]').getAttribute("aria-pressed"), "true", "unavailable diff falls back to full text");
  assert.equal(await unavailablePreview.locator(".kv-preview-panel .markdown-body").count(), 1, "the full body stays visible after the fallback");
  assert.equal(await unavailablePreview.locator(".kv-preview-panel .kv-diff").count(), 0);
  await unavailablePreview.locator('[data-kv-preview-tab="diff"]').click();
  await unavailablePreview.waitForSelector(".kv-preview-panel .kv-preview-notice");
  assert.match(await unavailablePreview.locator(".kv-preview-panel .kv-preview-notice").innerText(), /无法显示变更/);
  assert.equal(await unavailablePreview.locator(".kv-preview-panel .markdown-body").count(), 1, "the change tab also keeps the full body when no diff exists");
  assert.equal(await unavailablePreview.evaluate(() => document.documentElement.scrollWidth - window.innerWidth <= 1), true);
  await unavailablePreview.screenshot({path: resolve(screenshots, "knowledge-vault-diff-unavailable-390.png"), fullPage: false});
  await unavailablePreview.close();

  const guidePage = await browser.newPage({viewport: {width: 1280, height: 900}, locale: "zh-CN"});
  await guidePage.goto(`${url}/#knowledge`, {waitUntil: "networkidle"});
  await guidePage.locator("[data-kv-files-toggle]").click();
  const guideEntry = guidePage.locator('.kv-tree-body [data-kv-doc="knowledge-base-guide"]');
  assert.equal(await guideEntry.count(), 1);
  await guideEntry.click();
  await guidePage.getByRole("heading", {name: GUIDE.title, exact: true}).waitFor();
  assert.equal(await guidePage.locator("[data-kv-files-toggle]").getAttribute("aria-pressed"), "true");
  assert.match(await guidePage.locator(".kv-doc-head").innerText(), /AHA 内置 · 只读/);
  assert.equal(await guidePage.locator(".kv-context-panel [data-kv-outline]").innerText(), "内置 MCP 工具");
  assert.equal(await guidePage.locator('.kv-workspace').locator('[data-kv-copy], a[href^="vscode:"], a[href^="obsidian:"], [data-kv-preview-tab]').count(), 0);
  await guidePage.locator("[data-kv-search-open]").click();
  await guidePage.locator("#kv-search").fill("aha2_knowledge");
  const guideResult = guidePage.locator('.kv-search-results [data-kv-doc="knowledge-base-guide"]');
  await guideResult.waitFor();
  assert.equal(await guideResult.count(), 1);
  await guideResult.click();
  await guidePage.locator(".kv-search-panel").waitFor({state: "hidden"});
  assert.match(await guidePage.locator(".kv-doc-body").innerText(), /aha2_knowledge/);
  await guidePage.close();

  // Switch off: there is no dual page. The knowledge route still renders the
  // vault chunk, now as a blocked landing that explains the migration and
  // links into the settings panel; the legacy workspace structure is gone.
  const off = await browser.newPage({viewport: {width: 1280, height: 900}, locale: "zh-CN"});
  await off.goto(`${url}/off`, {waitUntil: "networkidle"});
  await off.evaluate(() => document.querySelector("[data-view=knowledge]")?.click());
  await off.waitForSelector("[data-kv-blocked=needs_migration]", {timeout: 15000});
  assert.equal(await off.locator(".knowledge-vault").count(), 1, "the vault route stays mounted when the switch is off");
  assert.equal(await off.locator("[data-knowledge-scope=global]").count(), 0, "the legacy workspace structure is not rendered");
  assert.match(await off.locator("[data-kv-blocked]").innerText(), /待迁移/);
  assert.ok(await off.evaluate(() => window.__vaultRequests.some(item => item === "/api/v1/knowledge-vault/libraries")));
  const offStatus = await off.evaluate(async () => (await fetch("/api/v1/knowledge-vault/libraries")).status);
  assert.equal(offStatus, 404);
  await off.locator('[data-kv-doc="knowledge-base-guide"]').click();
  await off.getByRole("heading", {name: GUIDE.title, exact: true}).waitFor();
  await off.getByRole("button", {name: "返回知识库"}).click();
  await off.waitForSelector("[data-kv-blocked=needs_migration]");
  // Stay on the blocked knowledge page while opening its own settings dialog.
  await off.locator("[data-kv-open-vault-settings]").click();
  const dialog = off.locator("#kv-settings-dialog[open]");
  await dialog.locator("#knowledge-vault-migrate").waitFor();
  assert.equal(await off.locator(".knowledge-vault-blocked").count(), 1);
  assert.equal(await off.locator(".settings-nav").count(), 0);
  assert.equal(await dialog.locator("#knowledge-vault-init").count(), 0);
  assert.ok(await dialog.evaluate(node => node.contains(document.activeElement)));
  await dialog.locator("summary").click();
  assert.ok(await dialog.locator(".kv-import-modes input").evaluateAll(inputs =>
    inputs.length === 2 && inputs.every(input => input.offsetWidth === 16 && input.offsetHeight === 16)));
  await dialog.locator("#knowledge-vault-import-path").fill("/srv/existing");
  await dialog.locator('input[value="git"]').check();
  assert.equal(await dialog.locator("#knowledge-vault-import-path").isVisible(), false);
  await dialog.locator("#knowledge-vault-import-remote").fill("git@example.com:owner/vault.git");
  await dialog.locator("#knowledge-vault-import-branch").fill("docs");
  await off.screenshot({path: resolve(screenshots, "knowledge-vault-switch-off.png"), fullPage: false});
  await dialog.locator("#knowledge-vault-import").click();
  await off.locator(".knowledge-vault .kv-tab").first().waitFor();
  assert.deepEqual(await off.evaluate(() => window.__importInput), {kind: "git", remote: "git@example.com:owner/vault.git", branch: "docs"});
  assert.equal(await off.locator(".knowledge-vault-blocked").count(), 0);
  assert.equal(await dialog.count(), 0);

  // Old bookmarks and old navigation snapshots both open the gear directly.
  const legacy = await browser.newPage({viewport: {width: 390, height: 820}, locale: "en-US"});
  legacy.on("pageerror", error => errors.push(error.message));
  await legacy.goto(`${url}/off?language=en-US#vault`);
  const storage = legacy.locator("#kv-settings-dialog[open]");
  await storage.locator("#knowledge-vault-migrate").waitFor();
  assert.equal(await legacy.evaluate(() => location.hash), "#knowledge");
  assert.match(await storage.innerText(), /Migrate and verify legacy knowledge/);
  await storage.locator("summary").click();
  await storage.locator("#knowledge-vault-import-path").fill("/srv/incoming");
  assert.ok(await storage.evaluate(node => node.scrollWidth <= node.clientWidth + 1));
  await storage.locator("#knowledge-vault-migrate").click();
  await legacy.locator(".knowledge-vault .kv-tab").first().waitFor();
  await legacy.evaluate(() => sessionStorage.setItem("aha2.navigation", JSON.stringify({view: "vault"})));
  await legacy.goto(`${url}/?legacy-snapshot=1`);
  await storage.getByText("/srv/build/users/owner/aha2/knowledge-vault-index.db", {exact: true}).waitFor();
  assert.equal(await storage.locator(".knowledge-vault-import").count(), 0);
  assert.equal(await storage.locator("#knowledge-vault-enabled, #knowledge-vault-migrate, #knowledge-vault-init, #knowledge-vault-import").count(), 0);
  await legacy.keyboard.press("Escape");
  await storage.waitFor({state: "detached"});
  await legacy.evaluate(() => {
    const settings = window.__vaultSettings.settings;
    settings.vault_initialized = false;
    settings.entry_count = 0;
    settings.readiness = {status: "needs_rebuild", checks: []};
  });
  await legacy.locator(".kv-settings-trigger").click();
  await storage.locator("#knowledge-vault-init").click();
  await storage.waitFor({state: "detached"});
  await legacy.locator(".kv-settings-trigger").click();
  await storage.getByText("/srv/build/users/owner/aha2/knowledge-vault-index.db", {exact: true}).waitFor();
  assert.equal(await storage.locator(".knowledge-vault-import").count(), 0);
  assert.equal(await storage.locator("#knowledge-vault-init").count(), 0);
  assert.deepEqual(errors, []);
  console.log("knowledge vault browser checks passed");
} finally {
  await browser?.close();
  server.close();
}
