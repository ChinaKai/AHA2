// Optional browser verification; dependencies and browser files stay in .tools.
// Drives the real built Web bundle against a stubbed AHA API to confirm the task
// panel work: grouped status filters with server counts, the create panel's
// proxy select, and the collapsed optional modules.
import assert from "node:assert/strict";
import {createServer} from "node:http";
import {readFile, mkdir} from "node:fs/promises";
import {resolve} from "node:path";
import {pathToFileURL} from "node:url";

const root = resolve(import.meta.dirname, "../..");
const tools = resolve(root, ".tools/web-validation");
const production = process.env.AHA_BROWSER_PRODUCTION === "1";
const assets = resolve(root, production ? "web/dist" : "web/build");
const playwrightModule = process.env.AHA_PLAYWRIGHT_MODULE || resolve(tools, "node_modules/playwright/index.mjs");
const {chromium} = await import(pathToFileURL(playwrightModule));
const launchOptions = process.env.AHA_BROWSER_EXECUTABLE
  ? {executablePath: process.env.AHA_BROWSER_EXECUTABLE, args: ["--no-sandbox"]}
  : await (async () => {
      const {default: binary} = await import(pathToFileURL(resolve(tools, "node_modules/@sparticuz/chromium/build/index.js")));
      return {executablePath: await binary.executablePath(), args: binary.args};
    })();
const output = process.env.AHA_BROWSER_SCREENSHOT_DIR || resolve(tools, "screenshots");
await mkdir(output, {recursive: true});
const csp = (await readFile(resolve(root, "internal/httpapi/server.go"), "utf8")).match(/Set\("Content-Security-Policy", "([^"]+)"\)/)[1];

// One task per status so every bucket has a countable member, plus a second
// project and a remote mirror so the popovers have more than one option.
const TASKS = [
  {id: "t-active", code: "task-001", title: "Running work", status: "active", project_id: "project-1", workspace_id: "workspace-1"},
  {id: "t-waiting", code: "task-002", title: "Waiting work", status: "waiting_user", project_id: "project-1", workspace_id: "workspace-1"},
  {id: "t-draft", code: "task-003", title: "Draft work", status: "draft", project_id: "project-1", workspace_id: "workspace-1"},
  {id: "t-done", code: "task-004", title: "Finished work", status: "completed", project_id: "project-1", workspace_id: "workspace-1"},
  {id: "t-blocked", code: "task-005", title: "Blocked work", status: "blocked", project_id: "project-2", workspace_id: "workspace-1"},
  {id: "t-failed", code: "task-006", title: "Failed work", status: "failed", project_id: "project-2", workspace_id: "workspace-1"},
  {id: "t-remote", code: "task-007", title: "Remote work", status: "active", project_id: "project-1", workspace_id: "workspace-1", owner_device_id: "device-b", read_only: true},
];
const COUNTS = {
  status: {active: 2, waiting_user: 1, draft: 1, completed: 1, blocked: 1, failed: 1},
  project: {"project-1": 5, "project-2": 2},
  device: {local: 6, "remote:device-b": 1},
};

// A single ready workspace per row keeps the four columns directly comparable.
const layoutProjects = [
  {id: "project-1", project_type: "git", name: "Atlas", task_count: 884, active_task_count: 0},
  {id: "project-2", project_type: "folder", name: "Notes", task_count: 0, active_task_count: 0},
  {id: "system", project_type: "system", name: "Assistant", task_count: 0, active_task_count: 0},
  {id: "channel", project_type: "channel", name: "Channel · Design", task_count: 127, active_task_count: 3},
];

const bootstrap = `
window.__created = null;
window.__creates = [];
const layoutProjects = new URLSearchParams(location.search).has("layout") ? ${JSON.stringify(layoutProjects)} : null;
const flowFixture = new URLSearchParams(location.search).has("flow");
const drawerFixture = new URLSearchParams(location.search).has("drawer");
window.__taskSearches = [];
const sampleTitles = location.search.includes("en-US")
  ? ["Check project filters on mobile", "Review the layout for very long workspace and repository names in the file viewer", "Test keyboard focus after closing the drawer",
    "Align project statistics", "Check the quick open shortcut", "Test workspace switching", "Verify the empty project view", "Review the task status labels", "Check remote workspace links"]
  : ["检查手机端项目筛选", "确认文件树能完整展示跨设备工作区和多仓项目中的长名称", "验证关闭抽屉后的键盘焦点",
    "对齐项目统计列", "检查快速打开快捷键", "测试工作区切换", "核对空项目提示", "复核任务状态文案", "核对远程工作区链接"];
const demoTasks = Array.from({length: drawerFixture ? 884 : 0}, (_, i) => ({
  id: "demo-" + i, code: "task-" + (1000 + i), title: sampleTitles[i] || (i === 15 ? "LongTitle".repeat(10) : "Review layout " + (i + 1)),
  project_id: "atlas", workspace_id: i % 2 ? "local-id" : "remote-id", status: i < 3 ? "active" : "completed",
  ...(i % 2 ? {} : {read_only: true, owner_device_id: "peer"}),
}));
const previousTasks = Array.from({length: drawerFixture ? 60 : 0}, (_, i) => ({
  id: "lens-" + i, code: "task-" + (2000 + i), title: "Lens " + i, status: "active",
  project_id: "lens", workspace_id: "lens-ws",
}));
const demoCounts = {project:{atlas:884,lens:60}, device:{local:502,"remote:peer":442}, status:{active:63,completed:881}};
const demoProjects = [
  {id: "lens", name: "Lens", project_type: "folder", task_count: 60, active_task_count: 60},
  {id: "atlas", name: "Atlas · Interface research", project_type: "git", task_count: 884, active_task_count: 3},
  ...Array.from({length: 10}, (_, i) => ({id: "p-" + i, name: "Design " + i, project_type: "folder", task_count: 0})),
  {id: "managed", name: "Design · " + "Channel".repeat(12), project_type: "channel", task_count: 0},
];
const demoWorkspaces = [
  {id: "local-id", name: "Studio", project_id: "atlas"},
  {id: "remote-id", name: "Studio", project_id: "atlas", read_only: true, owner_device_id: "peer"},
  {id: "lens-ws", name: "Lens", project_id: "lens"},
].map(w => ({...w, root_path: "/demo/" + w.id, transport: "native", health: "ready"}));
const json = (value, status = 200) => new Response(JSON.stringify(value), {status, headers: {"Content-Type": "application/json"}});
const TASKS = ${JSON.stringify(TASKS)};
const COUNTS = ${JSON.stringify(COUNTS)};
// The task picker reads vault packages only. This legacy catalog stays in the
// stub so the test can prove those rows are not merged into the picker.
const SKILLS = [
  {id: "skill-a", name: "Alpha skill", scope: "global", description: "first", enabled: true, status: "active"},
  {id: "skill-b", name: "Beta skill", scope: "project", project_id: "project-1", description: "second", enabled: true, status: "active"},
  {id: "skill-c", name: "Gamma skill", scope: "project", project_id: "project-2", description: "third", enabled: true, status: "active"},
];
window.fetch = async (input, init = {}) => {
  const url = new URL(typeof input === "string" ? input : input.url, location.origin);
  const path = url.pathname;
  const method = (init.method || "GET").toUpperCase();
  if (path === "/api/v1/auth/status") return json({authenticated: true, csrf_token: "csrf", owner: {id: "owner-1", username: "owner"}});
  if (path === "/api/v1/settings/general") return json({ok: true, general: {language: location.search.includes("en-US") ? "en-US" : "zh-CN"}});
  if (path === "/api/v1/knowledge-vault/libraries") {
    if (window.__holdCount) await new Promise(resolve => {window.__releaseCount = resolve;});
    return json({enabled:true, index_ready:true, libraries:[{kind:"project", count:window.__expectedCount || 1}]});
  }
  if (path === "/api/v1/assistant") return json({assistant: {character: "gugugaga", name: "AHA", nickname: "AHA", enabled: true}, messages: [], models: [], tools: []});
  if (drawerFixture) {
    if (path === "/api/v1/projects") {
      window.__lists = (window.__lists || 0) + 1;
      return json({projects: demoProjects, active_task_count:63});
    }
    if (path === "/api/v1/workspaces") return json({workspaces: demoWorkspaces});
    if (path === "/api/v1/tasks") {
      const query = url.searchParams;
      if (!query.has("scope")) return json({tasks: previousTasks.slice(0, 50), counts: demoCounts});
      if (!query.has("summary")) window.__taskSearches.push(url.search);
      const projects = query.getAll("search_project"), devices = query.getAll("search_device");
      const statuses = query.getAll("search_status"), workspace = query.get("search_workspace");
      const scoped = demoTasks.concat(previousTasks).filter(t =>
        (!projects.length || projects.includes(t.project_id)) && (!workspace || t.workspace_id === workspace) &&
        (!devices.length || devices.includes(t.read_only ? "remote:peer" : "local")) &&
        (!query.get("q") || t.title.includes(query.get("q"))));
      const hits = scoped.filter(t => !statuses.length || statuses.includes(t.status));
      const status = {};
      for (const item of scoped) status[item.status] = (status[item.status] || 0) + 1;
      const start = Number(query.get("cursor")), end = start + Number(query.get("limit"));
      if (window.__failOnce) {
        window.__failOnce = false;
        return json({error:"fixture_failed"}, 500);
      }
      if (window.__holdOnce) {
        window.__holdOnce = false;
        await new Promise(resolve => {window.__releaseSlow = resolve;});
      }
      return json({tasks: hits.slice(start, end), has_more: end < hits.length, next_cursor: String(end),
        scope: {status, matched: hits.length}, counts: demoCounts});
    }
    const detail = demoTasks.find(t => path === "/api/v1/tasks/" + t.id);
    if (detail) return json({task: detail, agents: [{agent_id:"main", role:"main", status:"idle", runtime_config_valid:true}], turns:[], memory:{}});
  }
  if (path === "/api/v1/tasks" && method === "GET") {
    if (flowFixture && url.searchParams.has("scope")) {
      const statuses = url.searchParams.getAll("search_status");
      const projects = url.searchParams.getAll("search_project");
      window.__statuses = statuses;
      const devices = url.searchParams.getAll("search_device");
      const scoped = TASKS.filter(task => (!projects.length || projects.includes(task.project_id)) &&
        (!devices.length || devices.includes(task.read_only ? "remote:" + task.owner_device_id : "local")));
      const tasks = scoped.filter(task => !statuses.length || statuses.includes(task.status));
      const status = {};
      for (const task of scoped) status[task.status] = (status[task.status] || 0) + 1;
      return json({tasks, counts:COUNTS, scope:{status, matched:tasks.length}});
    }
    return json({tasks: TASKS, has_more: false, counts: COUNTS});
  }
  if (path === "/api/v1/tasks" && method === "POST") {
    window.__created = JSON.parse(init.body || "{}");
    window.__creates.push(window.__created);
    if (window.__holdCreate) await new Promise(resolve => {window.__releaseCreate = resolve;});
    const started = window.__created.start_mode !== "manual";
    return json({task: {...TASKS[0], id: "t-new", status:started ? "active" : "draft"}, started});
  }
  if (path.endsWith("/viewer/tree")) {
    if (url.searchParams.get("path")) {
      await new Promise(resolve => {window.__releaseTree = resolve;});
      return json({entries:[{kind:"directory",path:"sub/stale"}]});
    }
    return json({entries:[{kind:"directory",path:"sub"},{kind:"directory",path:"hidden",masked:true}]});
  }
  if (path === "/api/v1/projects" && method === "POST") {
    window.__project = {id:"p-new", ...JSON.parse(init.body), default_branch:"main"};
    return json({project: window.__project});
  }
  if (path === "/api/v1/workspaces" && method === "POST") {
    window.__workspace = {id:"ws-new", ...JSON.parse(init.body), health:"unknown"};
    return json({workspace: window.__workspace});
  }
  if (path === "/api/v1/workspaces/ws-new/detect") {
    window.__workspace.health = "ready";
    return json({workspace:window.__workspace});
  }
  if (path === "/api/v1/tasks/t-draft") return json({task:{...TASKS[2],current_goal:"Fixture delivery"},agents:[{agent_id:"main",role:"main",model_name:"Stub model",filesystem:"read-only",approval:"auto",runtime_config_valid:true}],turns:[],memory:{}});
  if (path.endsWith("/channel-routes") && !path.includes("t-active")) return json({destinations:[],routes:[]});
  if (layoutProjects && path === "/api/v1/projects") return json({projects: layoutProjects});
  if (layoutProjects && path === "/api/v1/workspaces") return json({workspaces: layoutProjects.map(project => ({
    id: project.id + "-ws", project_id: project.id, name: project.name + " workspace",
    root_path: "/demo/" + project.id, transport: "native", health: "ready",
  }))});
  if (path === "/api/v1/projects") return json({projects: [
    ...(window.__project ? [window.__project] : []),
    ...(flowFixture ? [{id:"system",name:"Managed project",project_type:"system"}, {id:"channel",name:"Managed channel",project_type:"channel"}] : []),
    {id: "project-1", name: "Project One", task_count:5, active_task_count:2, project_type: "folder", channel_retired: false, knowledge_policy: "enabled"},
    {id: "project-2", name: "Project Two", task_count:2, active_task_count:0, project_type: "folder", channel_retired: false, knowledge_policy: "enabled"},
  ], has_more: false});
  if (path === "/api/v1/workspaces") return json({workspaces: [
    ...(window.__workspace ? [window.__workspace] : []),
    ...(flowFixture ? [
      {id:"locked", project_id:"project-1", name:"Mirror", root_path:"/locked", transport:"native", health:"ready", read_only:true},
      {id:"system-ws", project_id:"system", name:"Managed", root_path:"/tmp/ws", transport:"native", health:"ready"},
      {id:"channel-ws", project_id:"channel", name:"Managed", root_path:"/tmp/ws/", transport:"native", health:"ready"},
      {id:"not-ready", project_id:"project-1", name:"Unavailable", root_path:"/error", transport:"native", health:"error"},
    ] : []),
    {id: "workspace-1", project_id: "project-1", name: "WS One", root_path: "/tmp/ws", transport: "native", health: "ready", read_only: false, capabilities: {codex: {status: "ready"}}}]});
  if (path === "/api/v1/skills" || path === "/api/v1/knowledge-vault/skills") (window.skillRequests ??= []).push(path);
  if (path === "/api/v1/skills") return json({skills: SKILLS});
  if (path === "/api/v1/knowledge-vault/skills") return json({ok: true, enabled: true, index_ready: true, runtime_read: true, bound_project_ids: ["project-1"], skills: [
    {key: "vault-skill:global:alpha", id: "vs-alpha", slug: "alpha", name: "Alpha skill", scope: "global", library: "全局", description: "first", file_count: 1, files: ["SKILL.md"], relative_path: "skills/alpha", absolute_path: "/vault/skills/alpha", open_path: "/vault/skills/alpha", source: "vault", auto_attach: false, auto_attach_effective: false, auto_attach_confirmed: false, can_update: true, project_bound: true},
    {key: "vault-skill:project:project-1:beta", id: "vs-beta", slug: "beta", name: "Beta skill", scope: "project", project_id: "project-1", library: "Project One", description: "second", file_count: 1, files: ["SKILL.md"], relative_path: "projects/project-1/skills/beta", absolute_path: "/vault/projects/project-1/skills/beta", open_path: "/vault/projects/project-1/skills/beta", source: "vault", auto_attach: false, auto_attach_effective: false, auto_attach_confirmed: false, can_update: true, project_bound: true},
    {key: "vault-skill:project:project-1:vault-review", id: "vs-1", slug: "vault-review", name: "Vault review", scope: "project", project_id: "project-1", library: "Project One", description: "from the vault", file_count: 2, files: ["SKILL.md"], relative_path: "projects/project-1/skills/vault-review", absolute_path: "/vault/projects/project-1/skills/vault-review", open_path: "/vault/projects/project-1/skills/vault-review", source: "vault", auto_attach: true, auto_attach_effective: true, auto_attach_confirmed: false, can_update: true, project_bound: true},
    {key: "vault-skill:archive:project-1:old-review", id: "vs-old", slug: "old-review", name: "Archived vault review", scope: "archive", project_id: "project-1", library: "Project One", description: "read only", file_count: 1, files: ["SKILL.md"], relative_path: "archive/project-1/skills/old-review", absolute_path: "/vault/archive/project-1/skills/old-review", open_path: "/vault/archive/project-1/skills/old-review", source: "vault", auto_attach: true, auto_attach_effective: false, auto_attach_confirmed: false, can_update: false, project_bound: true, unavailable_reason: "archive_read_only"},
  ]});
  if (path === "/api/v1/models") return json({models: [{id: "model-1", display_name: "Stub model", provider_id: "provider-1", source: "provider", backend: "codex", wire_model: "stub", default_env_group_id: "env-1", created_at: new Date().toISOString(), updated_at: new Date().toISOString()}]});
  if (path === "/api/v1/providers") return json({providers: [{id: "provider-1", name: "Provider", auth_style: "none"}]});
  if (path === "/api/v1/env-groups") return json({env_groups: [{id: "env-1", name: "Env", provider_id: "provider-1", backend: "stub", revision: 1, environment: {}, secret_refs: {}}]});
  if (path === "/api/v1/codex/accounts") return json({accounts: []});
  if (path.includes("/conversation")) return json({conversation: {items: [], has_more: false, next_before: 0, latest_sequence: 0}});
  if (path === "/api/v1/tasks/t-active" && method === "GET") return json({
    task: {...TASKS[0], collaboration_mode: "single", max_agents: 2, knowledge_policy: "disabled", skill_ids: ["skill-b"]},
    turns: [],
    agents: [{
      task_id: "t-active", agent_id: "main", role: "main", status: "idle", title: "Main",
      backend: "codex", model_source: "provider", model_id: "model-1", model_name: "Stub model",
      wire_model: "stub", reasoning_effort: "high", stream_idle_timeout_ms: 180000,
      stream_max_retries: 3, filesystem: "read-only", approval: "auto", proxy_enabled: true,
      fast_mode: true, runtime_config_valid: true, inherit_main: false, unread_count: 0,
    }],
    latest_round: null,
    hardware: [{id: "board", task_id: "t-active", position: 0, description: "Board", mode: "off", serial: {}, network: {}}],
    memory: {},
  });
  if (path === "/api/v1/tasks/t-active/channel-routes" && method === "GET") return json({
    destinations: [], route: {id: "route-1", instance_id: "instance-1", conversation_id: "conversation-1", target_task_id: "t-active", state: "active", revision: 1}, contacts: [], members: [],
  });
  if (path === "/api/v1/tasks/t-new" && method === "GET") return json({task: {...TASKS[0], id: "t-new"}, turns: [], agents: [{agent_id: "main", status: "idle", title: "Main", runtime_config_valid: true, unread_count: 0}], latest_round: null, hardware: [], memory: {}});
  if (path.startsWith("/api/v1/")) return json({});
  return json({});
};
window.EventSource = class extends EventTarget {
  constructor(url) { super(); if (url === "/api/v1/events") window.__events = this; }
  close() {}
};
sessionStorage.setItem("aha2.navigation", JSON.stringify({view: "tasks"}));
localStorage.setItem("aha2.sidebar-memo", JSON.stringify([
  {id: "memo-1", text: "Fix the flaky installer\\nIt fails on a clean machine.", done: false},
  {id: "memo-2", text: "Already handled", done: true},
  {id: "memo-3", text: "", done: false},
]));
`;

const html = production
  ? (await readFile(resolve(assets, "index.html"), "utf8")).replace('<script type="module"', '<script type="module" src="/fixture.js"></script><script type="module"')
  : `<!doctype html><html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="stylesheet" href="/styles.css"></head><body><main id="app"></main><script type="module" src="/fixture.js"></script><script type="module" src="/app.js"></script></body></html>`;
const server = createServer(async (request, response) => {
  const name = new URL(request.url, "http://localhost").pathname;
  try {
    response.setHeader("Content-Security-Policy", csp);
    if (name === "/" || name === "/index.html") {
      response.setHeader("Content-Type", "text/html");
      response.end(html);
    } else if (name === "/assets/aha-logo.svg" || /^\/assets\/assistant\/[a-z0-9-]+\.png$/.test(name)) {
      response.setHeader("Content-Type", name.endsWith(".svg") ? "image/svg+xml" : "image/png");
      response.end(await readFile(resolve(assets, name.slice(1))));
    } else if (name === "/fixture.js") {
      response.setHeader("Content-Type", "text/javascript");
      response.end(bootstrap);
    } else {
      if (!/^\/(?:assets\/assistant\/ui-scale|[a-zA-Z0-9_]+(?:\.[A-Za-z0-9]+)?)\.(?:js|css)$/.test(name)) { response.writeHead(404).end(); return; }
      response.setHeader("Content-Type", name.endsWith(".css") ? "text/css" : "text/javascript");
      response.end(await readFile(resolve(assets, name.slice(1))));
    }
  } catch { response.writeHead(404).end(); }
});
await new Promise(resolve => server.listen(0, "127.0.0.1", resolve));
const url = `http://127.0.0.1:${server.address().port}`;
let browser;
const visibleCodes = page => page.locator(".task-card .task-code").allInnerTexts();
// Toggling a filter re-renders the whole list, so the checkbox node is replaced
// mid-click. Set the value and dispatch the change the handler listens for.
const toggleFilter = (page, filter, value, checked) => page.evaluate(([filter, value, checked]) => {
  const input = document.querySelector(`[data-task-filter="${filter}"] input[value="${value}"]`);
  input.checked = checked;
  input.dispatchEvent(new Event("change", {bubbles: true}));
}, [filter, value, checked]);
// Measure the built page, including the sidebar at the first desktop width.
async function checkProjectLayout(page, lang) {
  const projects = url + "?flow&layout&lang=" + lang + "#projects";
  const widths = [2100, 1470, 1040, 761, 390];
  const resize = async width => {
    await page.setViewportSize({width, height: 900});
    await page.evaluate(async () => {
      await document.fonts.ready;
      await new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)));
    });
  };
  const openList = async () => {
    await page.goto(projects, {waitUntil: "networkidle"});
    await page.locator('[data-project="channel"] [data-workspace-entry][href]').waitFor();
  };
  const checkFocus = async locator => assert.ok(await locator.evaluate(el =>
    el.matches(":focus-visible") && parseFloat(getComputedStyle(el).outlineWidth) > 0));
  await openList();
  const issues = [];
  for (const width of widths) {
    await resize(width);
    const failures = await page.evaluate(expected => {
      const errors = [];
      const rows = [...document.querySelectorAll(".project-row")];
      if (rows.length !== expected.length) return ["missing project rows"];
      const desktop = innerWidth >= 1040;
      const columns = getComputedStyle(rows[0]).gridTemplateColumns;
      for (const row of rows) {
        const id = row.dataset.project;
        const project = expected.find(p => p.id === id);
        const fail = message => errors.push(id + ": " + message);
        const [title, chips, count, ready] = row.children;
        const bounds = row.getBoundingClientRect();
        const tracks = getComputedStyle(row).gridTemplateColumns;
        if (tracks !== columns || tracks.split(" ").length !== (desktop ? 4 : 2)) fail("columns " + tracks);
        const cells = [...row.children].filter(el => el.offsetWidth);
        if (cells.length !== (desktop ? 4 : 3)) fail("missing cells");
        for (const el of [...cells, ...row.querySelectorAll(".item-title strong, .item-title small, .row-actions > *, .chips button, .project-task-count > *")]) {
          const r = el.getBoundingClientRect();
          if (!r.width || !r.height || r.left < bounds.left || r.right > Math.min(bounds.right, innerWidth) ||
              el.scrollWidth > el.clientWidth + 1 || el.scrollHeight > el.clientHeight + 1) fail("clipped " + el.outerHTML.slice(0, 60));
        }
        const [t, w, c, r] = cells.map(el => el.getBoundingClientRect());
        if (w.right > c.left || (desktop
          ? !r || t.right > w.left || c.right > r.left || c.bottom <= w.top || c.top >= w.bottom
          : t.bottom > Math.min(w.top, c.top))) fail("misplaced cells");
        const link = title.querySelector("[data-workspace-entry]");
        if (link.getAttribute("href") !== "/workspace-viewer?workspace=" + id + "-ws" ||
            !chips.querySelector("[data-workspace-focus]")) fail("workspace entry");
        const number = count.querySelector("strong"), caption = count.querySelector("small");
        if (number.textContent !== String(project.task_count) || number.getBoundingClientRect().bottom > caption.getBoundingClientRect().top ||
            getComputedStyle(count).borderTopWidth !== "0px" || getComputedStyle(count).backgroundColor !== "rgba(0, 0, 0, 0)") fail("task count");
        if (desktop) {
          for (const tag of ["strong", "small"]) {
            const a = count.querySelector(tag), b = ready.querySelector(tag);
            const style = el => {
              const s = getComputedStyle(el);
              return [s.color, s.fontSize, s.fontWeight, s.lineHeight].join();
            };
            if (style(a) !== style(b) || Math.abs(a.getBoundingClientRect().top - b.getBoundingClientRect().top) > 2) fail("unaligned " + tag);
          }
        }
      }
      return errors;
    }, layoutProjects);
    issues.push(...failures.map(issue => width + " " + issue));
  }

  const row = page.locator('.project-row[data-project="project-1"]');
  await row.locator(".chips button").press("Tab");
  await checkFocus(row.locator(".project-task-count"));
  await page.keyboard.press("Enter");
  await page.locator("[data-drawer-all]").click();
  await page.waitForFunction(() => document.querySelector(".task-search-status")?.textContent === "");
  assert.deepEqual(await visibleCodes(page), ["task-001", "task-002", "task-003", "task-004", "task-007"]);
  await page.locator("[data-project-return]").click();
  await page.locator("[data-drawer-close]").click();
  await row.locator(".item-title strong").click();
  await page.locator("#back-projects").waitFor();
  for (const width of widths) {
    await resize(width);
    const cards = await page.locator(".page > .metrics > *").evaluateAll(nodes => nodes.map(card => {
      const rect = card.getBoundingClientRect();
      const measure = selector => {
        const el = card.querySelector(selector), s = getComputedStyle(el), r = el.getBoundingClientRect();
        return [r.left - rect.left, r.top - rect.top, r.height, s.fontSize, s.fontWeight, s.color];
      };
      return {label: measure("small"), number: measure("strong"), border: getComputedStyle(card).borderTopWidth,
        clipped: card.scrollWidth > card.clientWidth || rect.right > innerWidth,
        nestedBorder: [...card.querySelectorAll("button")].some(el => getComputedStyle(el).borderTopWidth !== "0px")};
    }));
    assert.equal(cards.length, 4);
    const [reference] = cards;
    if (reference.label[1] + reference.label[2] > reference.number[1] || cards.some(card =>
      card.clipped || card.nestedBorder || JSON.stringify(card) !== JSON.stringify(reference))) issues.push(width + " misaligned metrics");
  }
  assert.deepEqual(issues, [], lang);
  const total = page.locator(".metrics [data-project-tasks]:not([data-active-only])");
  const active = page.locator(".metrics [data-active-only]");
  assert.equal(await total.locator("strong").innerText(), "884");
  assert.equal(await active.locator("strong").innerText(), "0");
  for (const button of [total, active]) {
    const color = () => button.evaluate(el => getComputedStyle(el).backgroundColor);
    const rest = await color();
    await button.hover();
    assert.notEqual(await color(), rest);
  }
  await active.press("Shift+Tab");
  await checkFocus(total);
  await page.keyboard.press("Tab");
  await checkFocus(active);
  await total.click();
  await page.locator("[data-drawer-all]").click();
  await page.waitForFunction(() => document.querySelector(".task-search-status")?.textContent === "");
  assert.deepEqual(await visibleCodes(page), ["task-001", "task-002", "task-003", "task-004", "task-007"]);
}

async function checkDrawer(browser, width, lang) {
  const mobile = width === 390;
  const page = await browser.newPage({viewport:{width, height:820}, hasTouch:mobile, isMobile:mobile, reducedMotion:"reduce"});
  const errors = [];
  page.on("pageerror", e => errors.push(e.message));
  page.setDefaultTimeout(6000);
  const click = el => mobile ? el.tap() : el.click();
  const drawer = page.locator(".project-task-drawer[open]");
  const atlas = page.locator('[data-project-tasks="atlas"]:not([data-active-only])');
  const results = drawer.locator(".project-task-results");
  const items = drawer.locator("[data-drawer-task]");
  const count = n => page.waitForFunction(n => document.querySelectorAll("[data-drawer-task]").length === n, n);
  const nav = view => page.locator('[data-view="' + view + '"]:visible').first();
  const stable = () => page.waitForFunction(() => document.querySelector(".task-search-status")?.textContent === "");
  const checkFocus = async el => assert.ok(await el.evaluate(el => document.activeElement === el));
  const shot = async name => {
    if (!process.env.AHA_BROWSER_SCREENSHOT_DIR) return;
    if (mobile) await page.waitForTimeout(250); // Allow Chromium's tap highlight to fade before capture.
    await page.screenshot({path:resolve(output, name+"-"+width+"-"+lang+".png"), animations:"disabled"});
  };
  await page.goto(url + "?drawer&lang=" + lang + "#tasks", {waitUntil:"networkidle"});
  await toggleFilter(page, "project", "lens", true);
  await page.locator("#task-list-search").fill("Lens");
  await stable();
  await page.evaluate(() => window.scrollTo(0, 530));
  const previous = await page.evaluate(() => window.scrollY);
  assert.ok(previous > 0);
  const original = async () => {
    await stable();
    assert.equal(await page.inputValue("#task-list-search"), "Lens");
    for (const [kind, value] of [["project", "lens"], ["device", "local"], ["status", "open"]]) {
      assert.ok(await page.isChecked('[data-task-filter="'+kind+'"] input[value="'+value+'"]'));
    }
    assert.equal((await visibleCodes(page))[0], "task-2000");
    assert.equal(await page.evaluate(() => window.scrollY), previous);
  };
  await click(nav("projects"));
  const managed = page.locator('[data-project-tasks="managed"]');
  await managed.scrollIntoViewIfNeeded();
  const sourceTop = await managed.evaluate(el => el.getBoundingClientRect().top);
  await click(managed);
  await drawer.getByText(lang === "en-US" ? "No tasks here yet." : "这里还没有任务。").waitFor();
  assert.equal(await drawer.locator('[data-drawer-filter="all"] span').innerText(), "0");
  await page.keyboard.press("Escape");
  await checkFocus(managed);
  assert.ok(Math.abs((await managed.evaluate(el => el.getBoundingClientRect().top)) - sourceTop) < 2);
  await page.evaluate(() => {window.__holdOnce = true;});
  await click(atlas);
  await page.waitForFunction(() => !!window.__releaseSlow);
  await click(drawer.locator('[data-drawer-filter="active"]'));
  await count(3);
  await page.evaluate(async () => {
    window.__releaseSlow();
    await new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)));
  });
  assert.equal(await items.count(), 3);
  assert.equal(await drawer.locator('[data-drawer-filter="all"] span').innerText(), "884");
  assert.equal(await drawer.locator('[data-drawer-filter="active"] span').innerText(), "3");
  assert.ok(await drawer.evaluate((el) => {
    const r = el.getBoundingClientRect();
    return Math.abs(r.right - innerWidth) < 1 && (innerWidth === 390 ? r.left === 0 : r.width === 480) &&
      el.scrollWidth === el.clientWidth && el.scrollHeight === el.clientHeight &&
      getComputedStyle(document.documentElement).overflowY === "hidden" &&
      [...el.querySelectorAll("button, strong")].every(b => b.scrollWidth <= b.clientWidth + 1);
  }));
  await page.keyboard.press("Control+k");
  assert.equal(await page.locator("dialog[open]").count(), 1);
  await shot("active");
  if (!mobile) {
    await page.mouse.click(50, 200);
    await checkFocus(atlas);
    await atlas.press("Enter");
  } else await click(drawer.locator('[data-drawer-filter="all"]'));
  await count(50);
  await shot("all");
  assert.ok(await items.nth(15).evaluate(el => el.scrollWidth <= el.clientWidth));
  const local = drawer.locator('[data-drawer-task="demo-1"]');
  await local.press("Enter");
  await page.locator(".task-title-text").waitFor();
  await page.locator(".task-detail-loading").waitFor({state:"detached"});
  await page.locator("#message-form textarea").waitFor();
  assert.equal(await page.locator("#message-form textarea:focus").count(), 0);
  await page.keyboard.press("Escape");
  await count(50);
  await checkFocus(local);
  await page.evaluate(() => {window.__failOnce = true;});
  await click(drawer.locator("[data-drawer-more]"));
  await click(drawer.locator("[data-drawer-retry]"));
  await count(100);
  const target = drawer.locator('[data-drawer-task="demo-62"]');
  await target.scrollIntoViewIfNeeded();
  const offset = await results.evaluate(el => el.scrollTop);
  assert.ok(offset > 0);
  for (const back of ["control", "browser"]) {
    await click(target);
    await page.locator(".remote-readonly").waitFor();
    assert.equal(await drawer.count(), 0);
    assert.equal(await page.locator("#message-form textarea:enabled").count(), 0);
    if (back === "control") await click(page.locator("#back-tasks"));
    else await page.goBack();
    await count(100);
    await checkFocus(target);
    assert.equal(await target.getAttribute("aria-current"), "true");
    assert.equal(await results.evaluate(el => el.scrollTop), offset);
  }
  const old = await page.evaluate(() => {
    window.__events.dispatchEvent(new MessageEvent("update", {data: JSON.stringify({type:"task_changed"})}));
    return window.__lists;
  });
  await page.waitForFunction(old => window.__lists > old, old);
  assert.equal(await results.evaluate(el => el.scrollTop), offset);
  if (width === 1470) {
    for (let loaded = 100; loaded < 884; loaded += 50) {
      await drawer.locator("[data-drawer-more]").click();
      await count(Math.min(loaded + 50, 884));
    }
    assert.equal(await drawer.locator("[data-drawer-more]").count(), 0);
    assert.equal(await items.count(), 884);
    assert.equal(await items.last().getAttribute("data-drawer-task"), "demo-883");
  }
  await click(drawer.locator("[data-drawer-close]"));
  await checkFocus(atlas);
  await click(nav("tasks"));
  await original();
  await click(nav("projects"));
  await click(page.locator('[data-project="atlas"] .item-title strong').first());
  const remote = page.locator('[data-workspace-tasks="remote-id"]');
  await remote.waitFor();
  assert.ok(await remote.evaluate(el => el.getBoundingClientRect().right <= innerWidth));
  await shot("metrics");
  await click(remote);
  await count(50);
  assert.equal(await drawer.locator('[data-drawer-filter="all"] span').innerText(), "442");
  assert.equal(await drawer.locator('[data-drawer-filter="active"] span').innerText(), "2");
  assert.ok(await items.evaluateAll(nodes => nodes.every(el => Number(el.dataset.drawerTask.slice(5)) % 2 === 0)));
  await click(drawer.locator('[data-drawer-filter="active"]'));
  await count(2);
  assert.match(await drawer.locator("h2").innerText(), /Studio.*peer/);
  await shot("workspace");
  const first = items.first();
  await click(first);
  await page.locator(".remote-readonly").waitFor();
  await page.goBack();
  await count(2);
  await checkFocus(first);
  assert.equal(await drawer.locator('[data-drawer-filter="active"]').getAttribute("aria-pressed"), "true");
  await click(drawer.locator("[data-drawer-all]"));
  await stable();
  assert.deepEqual(await visibleCodes(page), ["task-1000","task-1002"]);
  assert.match(await page.locator(".project-task-return").innerText(), /Studio.*peer/);
  await shot("temporary");
  // Inspect the actual list URL, separately from the drawer's summary calls.
  const banner = page.locator(".project-task-return span");
  const projectFilter = page.locator('[data-task-filter="project"]');
  assert.match(await banner.innerText(), /当前仅限此工作区|This workspace only/);
  const expectScope = async (workspace, projects, matched, loaded = Math.min(50, matched), cursor = null) => {
    await stable();
    const query = new URLSearchParams(await page.evaluate(() => window.__taskSearches.at(-1)));
    assert.equal(query.get("search_workspace"), workspace, query.toString());
    assert.deepEqual(query.getAll("search_project").sort(), projects, query.toString());
    assert.deepEqual(await projectFilter.locator("input:checked").evaluateAll(nodes => nodes.map(n => n.value).sort()), projects);
    assert.equal(query.get("cursor"), cursor);
    assert.equal((await visibleCodes(page)).length, loaded);
    const title = await page.locator(".task-count").getAttribute("title");
    assert.equal(title, lang === "en-US" ? matched + " matches / " + loaded + " loaded" : "匹配 " + matched + " / 已加载 " + loaded);
    return query;
  };
  const more = page.locator('[data-load-more="tasks"]');
  const remoteScope = "remote-id";
  assert.deepEqual((await expectScope(remoteScope, ["atlas"], 2)).getAll("search_status"), ["active"]);
  await click(page.locator(".task-filters [data-task-show-all]"));
  await expectScope(remoteScope, ["atlas"], 442);
  const search = page.locator("#task-list-search");
  await search.fill("Review layout 101");
  assert.equal((await expectScope(remoteScope, ["atlas"], 1)).get("q"), "Review layout 101");
  assert.deepEqual(await visibleCodes(page), ["task-1100"]);
  await search.fill("");
  await expectScope(remoteScope, ["atlas"], 442);
  await click(more);
  await expectScope(remoteScope, ["atlas"], 442, 100, "50");
  assert.equal((await visibleCodes(page)).at(-1), "task-1198");
  await click(page.locator('[data-task="demo-100"] [data-task-open]'));
  await page.locator(".remote-readonly").waitFor();
  await click(page.locator("#back-tasks"));
  await expectScope(remoteScope, ["atlas"], 442, 100);
  const previousReads = await page.evaluate(() => {
    const reads = window.__taskSearches.length;
    window.__events.dispatchEvent(new MessageEvent("update", {data: JSON.stringify({type:"task_changed"})}));
    return reads;
  });
  await page.waitForFunction(n => window.__taskSearches.length > n, previousReads);
  await expectScope(remoteScope, ["atlas"], 442, 100);

  // Hold a page from the old workspace until Lens is already on screen.
  await page.evaluate(() => { window.__releaseSlow = null; window.__holdOnce = true; });
  await click(more);
  await page.waitForFunction(() => !!window.__releaseSlow);
  const pending = new URLSearchParams(await page.evaluate(() => window.__taskSearches.at(-1)));
  assert.equal(pending.get("search_workspace"), remoteScope);
  assert.equal(pending.get("cursor"), "100");
  await click(projectFilter.locator("summary"));
  await click(projectFilter.locator("[data-task-filter-clear]"));
  await expectScope(null, [], 944);
  assert.equal((await visibleCodes(page))[1], "task-1001");
  assert.match(await banner.innerText(), /全部项目.*不限工作区|All projects.*All workspaces/);
  await click(projectFilter.locator('input[value="lens"]'));
  await expectScope(null, ["lens"], 60);
  assert.equal((await visibleCodes(page))[0], "task-2000");
  await page.evaluate(async () => {
    window.__releaseSlow();
    await new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)));
  });
  await expectScope(null, ["lens"], 60);
  assert.match(await banner.innerText(), /Atlas.*Studio.*peer/);
  assert.match(await banner.innerText(), /Lens.*(不限工作区|All workspaces)/);
  await page.keyboard.press("Escape");
  await shot("changed-project");
  await click(more);
  await expectScope(null, ["lens"], 60, 60, "50");
  assert.equal((await visibleCodes(page)).at(-1), "task-2059");
  assert.equal(await more.count(), 0);
  await toggleFilter(page, "project", "atlas", true);
  await toggleFilter(page, "project", "lens", false);
  await expectScope(null, ["atlas"], 884);
  assert.equal((await visibleCodes(page))[1], "task-1001");
  await page.keyboard.press("Escape");
  await click(page.locator("[data-project-return]"));
  await count(2);
  await page.keyboard.press("Escape");
  await checkFocus(remote);
  await click(page.locator('[data-workspace-tasks="local-id"]'));
  await count(50);
  assert.equal(await drawer.locator('[data-drawer-filter="active"] span').innerText(), "1");
  await click(drawer.locator("[data-drawer-more]"));
  await count(100);
  const localScroll = await results.evaluate(el => el.scrollTop);
  assert.ok(localScroll > 0);
  await click(drawer.locator("[data-drawer-all]"));
  await expectScope("local-id", ["atlas"], 442);
  assert.equal((await visibleCodes(page))[0], "task-1001");
  await toggleFilter(page, "project", "lens", true);
  await expectScope(null, ["atlas", "lens"], 944);
  assert.match(await banner.innerText(), /已选 2 个项目.*不限工作区|2 selected projects.*All workspaces/);
  assert.equal((await visibleCodes(page))[0], "task-1000");
  await toggleFilter(page, "project", "atlas", false);
  await expectScope(null, ["lens"], 60);
  await page.keyboard.press("Escape");
  await click(page.locator("[data-project-return]"));
  await count(100);
  assert.equal(await results.evaluate(el => el.scrollTop), localScroll);
  assert.equal(await items.first().getAttribute("data-drawer-task"), "demo-1");
  await click(drawer.locator("[data-drawer-all]"));
  await expectScope("local-id", ["atlas"], 442);
  await toggleFilter(page, "project", "atlas", false);
  await expectScope(null, [], 944);
  await page.keyboard.press("Escape");
  await click(page.locator("[data-project-restore]"));
  await page.locator("[data-project-restore]").waitFor({state:"detached"});
  await original();
  assert.deepEqual(errors, []);
  await page.close();
}

try {
  browser = await chromium.launch({...launchOptions, headless: true});
  for (const [width, lang] of [[1470,"zh-CN"], [390,"zh-CN"], [390,"en-US"], [761,"en-US"], [2100,"en-US"]]) {
    await checkDrawer(browser, width, lang);
  }
  for (const lang of ["zh-CN", "en-US"]) {
    const layout = await browser.newPage({reducedMotion: "reduce"});
    layout.setDefaultTimeout(8000);
    await checkProjectLayout(layout, lang);
    await layout.close();
  }
  const page = await browser.newPage({viewport: {width: 1440, height: 1400}});
  const errors = [];
  page.on("pageerror", error => errors.push(error.message));
  await page.goto(url, {waitUntil: "networkidle"});
  await page.waitForSelector(".task-filters", {timeout: 15000}).catch(async () => {
    console.log("BOOT FAILED, pageerrors:", JSON.stringify(errors));
    console.log("APP TEXT:", (await page.locator("#app").innerText()).slice(0, 300));
    throw new Error("task list never rendered");
  });
  assert.deepEqual(errors, [], "the task list threw while rendering");

  const journey = await browser.newPage({viewport:{width:1150,height:780}});
  journey.setDefaultTimeout(5500);
  journey.on("pageerror", error => errors.push(error.message));
  await journey.goto(url + "?flow#projects", {waitUntil:"networkidle"});
  await journey.click('[data-dialog="project"]');
  assert.equal(await journey.locator("#project-name").evaluate(el => el === document.activeElement),true);
  await journey.fill("#project-name","Synthetic folder");
  await journey.click("#project-form .primary");
  await journey.locator("#back-projects").waitFor();
  assert.doesNotMatch(await journey.locator(".page-head").innerText(), /默认分支/);
  await journey.locator('.empty [data-dialog="workspace"]').click();
  assert.equal(await journey.inputValue("#ws-project"), "p-new");
  assert.equal(await journey.locator(".workspace-agent-api-status-block .field-help").isVisible(), false);
  const folders = journey.locator("#ws-folders details");
  const toggleFolders = folders.locator("summary");
  const roots = folders.locator("[data-folder-options] button");
  await journey.fill("#ws-root-path", "/fixture");
  await toggleFolders.click();
  await roots.first().waitFor();
  assert.deepEqual(await roots.allTextContents(), ["/tmp/ws"]);
  await roots.first().click();
  await folders.getByRole("button", {name: "sub", exact: true}).click();
  await journey.waitForFunction(() => !!window.__releaseTree);
  await toggleFolders.click();
  await toggleFolders.click();
  await folders.getByRole("button", {name: "/tmp/ws", exact:true}).waitFor();
  await journey.evaluate(() => window.__releaseTree());
  assert.equal(await journey.inputValue("#ws-root-path"), "/fixture");
  assert.deepEqual(await roots.allTextContents(), ["/tmp/ws"]);
  await roots.first().click();
  await folders.getByRole("button", {name:"选择此目录"}).click();
  assert.equal(await journey.inputValue("#ws-root-path"), "/tmp/ws");
  await toggleFolders.click();
  await folders.getByRole("button", {name:"/tmp/ws",exact:true}).waitFor();
  assert.equal(await journey.inputValue("#ws-root-path"), "/tmp/ws");
  await journey.fill("#ws-root-path", "/fixture");
  await journey.click("#workspace-form .primary");
  await journey.click('[data-detect="ws-new"]');
  await journey.locator('[data-new-task-workspace="ws-new"]').press("Enter");
  await journey.locator("#task-dialog[open]").waitFor();
  assert.equal(await journey.inputValue("#task-project"), "p-new");
  assert.equal(await journey.inputValue("#task-workspace"), "ws-new");
  assert.equal(await journey.locator('#task-form button[value="manual"]').innerText(),"保存草稿");
  await journey.keyboard.press("Escape");
  await journey.locator('[data-task="t-draft"] [data-task-open]').click();
  await journey.locator(".task-draft-summary").getByText("Fixture delivery").waitFor();
  assert.equal(await journey.locator(".conversation-filter-trigger:visible, #message-form textarea:visible").count(),0);
  assert.match(await journey.locator(".task-draft-summary").innerText(), /Stub model/);
  await journey.close();
  // Only ordinary, writable, ready workspaces may create a task.
  for (const [width, lang] of [[1280, "zh-CN"], [390, "en-US"]]) {
    const flow = await browser.newPage({viewport:{width, height:850}});
    flow.setDefaultTimeout(8000);
    flow.on("pageerror", error => errors.push(error.message));
    const projects = url + "?flow&lang=" + lang + "#projects";
    const openProject = async id => {
      await flow.goto(projects, {waitUntil:"networkidle"});
      await flow.locator(`[data-project="${id}"] .item-title strong`).first().click();
      await flow.locator("#back-projects").waitFor();
    };
    for (const id of ["system","channel"]) {
      await openProject(id);
      await flow.locator(`[data-workspace-row="${id}-ws"]`).waitFor();
      assert.equal(await flow.locator("[data-new-task-workspace]").count(), 0, id);
      await flow.click("#back-projects");
    }
    await openProject("project-1");
    assert.deepEqual(await flow.locator("[data-new-task-workspace]").evaluateAll(nodes =>
      nodes.map(el => el.dataset.newTaskWorkspace)), ["workspace-1"]);
    const activeOnly = lang === "en-US" ? "Running only" : "仅执行中";
    const status = flow.locator('[data-task-filter="status"]');
    const waitForResults = () => flow.waitForFunction(() => document.querySelector(".task-search-status")?.textContent === "");
    await flow.locator("[data-active-only]").press("Enter");
    await flow.locator('[data-drawer-filter="active"][aria-pressed="true"]').waitFor();
    await flow.locator("[data-drawer-all]").press("Enter");
    await waitForResults();
    assert.equal(await status.locator("summary strong").innerText(), activeOnly);
    assert.ok((await status.locator("summary").getAttribute("title")).includes(activeOnly));
    assert.deepEqual(await flow.evaluate(() => window.__statuses), ["active"]);
    assert.deepEqual(await visibleCodes(flow), ["task-001", "task-007"]);
    assert.equal(await status.locator('[value="open"]').isChecked(), false);
    assert.equal(await status.locator('[value="active"]').isChecked(), true);
    assert.equal(await status.locator('[value="active"] + span small').textContent(), "2");
    assert.match(await flow.locator("[data-task-hidden-status]").innerText(), /2 个其他未完成|2 other open/);
    await toggleFilter(flow, "device", "local", true);
    await waitForResults();
    assert.deepEqual(await visibleCodes(flow), ["task-001"]);
    assert.equal(await status.locator("summary strong").innerText(), activeOnly);
    await toggleFilter(flow, "status", "open", true);
    await waitForResults();
    assert.equal(await status.locator('[value="active"]').count(), 0);
    assert.deepEqual(await visibleCodes(flow), ["task-001", "task-002", "task-003"]);
    assert.ok((await flow.evaluate(() => window.__statuses)).includes("draft"));
    await flow.locator("[data-project-return]").click();
    await flow.locator("[data-drawer-close]").click();
    await flow.click("#back-projects");
    await openProject("project-2");
    await flow.locator("[data-active-only]").click();
    await flow.locator('[data-drawer-filter="active"][aria-pressed="true"]').waitFor();
    await flow.locator("[data-drawer-all]").click();
    await waitForResults();
    assert.equal(await status.locator("summary strong").innerText(), activeOnly);
    assert.deepEqual(await visibleCodes(flow), []);
    assert.equal(await status.locator('[value="active"] + span small').textContent(), "0");
    assert.ok(await flow.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
    await flow.locator(".task-filters [data-task-show-all]").press("Enter");
    await waitForResults();
    assert.deepEqual(await visibleCodes(flow), ["task-005", "task-006"]);
    assert.equal(await status.locator('[value="active"]').count(), 0);
    await flow.close();
  }

  // Native submission must preserve validation, composition and textarea editing.
  for (const [action, width] of [["Enter",1280], ["requestSubmit",390], ["manual",390]]) {
    const entry = await browser.newPage({viewport:{width, height:850}});
    entry.setDefaultTimeout(8000);
    entry.on("pageerror", error => errors.push(error.message));
    await entry.goto(url + (width === 390 ? "?lang=en-US" : ""), {waitUntil:"networkidle"});
    await entry.click('[data-dialog="task"]');
    const form = entry.locator("#task-form");
    const title = form.locator('[name="title"]');
    const request = form.locator('[name="request"]');
    await title.fill("Test title");
    await title.press("Enter");
    assert.ok(await request.evaluate(el => el.validity.valueMissing));
    await request.fill("First line");
    await request.press("Enter");
    await entry.keyboard.insertText("Second line");
    assert.equal(await request.inputValue(), "First line\nSecond line");
    await title.focus();
    await title.evaluate(el => {
      el.dispatchEvent(new CompositionEvent("compositionstart", {bubbles:true}));
      el.dispatchEvent(new KeyboardEvent("keydown", {key:"Enter", isComposing:true, bubbles:true, cancelable:true}));
      el.dispatchEvent(new CompositionEvent("compositionend", {bubbles:true}));
    });
    assert.equal(await entry.evaluate(() => window.__creates.length), 0);
    await entry.evaluate(() => {window.__holdCreate = true;});
    if (action === "Enter") await title.press("Enter");
    else if (action === "manual") await form.locator('[value="manual"]').click();
    else await form.evaluate(node => node.requestSubmit());
    await entry.waitForFunction(() => !!window.__releaseCreate);
    await form.evaluate(node => node.requestSubmit());
    assert.deepEqual(await entry.evaluate(() => window.__creates.map(item => item.start_mode)),
      [action === "manual" ? "manual" : "immediate"], action);
    await entry.evaluate(() => window.__releaseCreate());
    await entry.locator("#back-tasks").waitFor();
    assert.equal(await entry.evaluate(() => window.__creates.length), 1);
    await entry.close();
  }

  // 1. Status filtering is three buckets, counted from the server totals.
  const statusFilter = page.locator('[data-task-filter="status"]');
  assert.equal(await statusFilter.locator("summary strong").innerText(), "未完成、异常", "status filter does not open on 未完成 + 异常");
  await statusFilter.locator("summary").click();
  const statusRows = await statusFilter.locator(".task-filter-option strong").allInnerTexts();
  assert.deepEqual(statusRows, ["未完成", "已完成", "异常"], "status options are not the three groups");
  const statusCounts = await statusFilter.locator(".task-filter-option small").allInnerTexts();
  // 未完成 = active 2 + waiting_user 1 + draft 1; 已完成 = 1; 异常 = blocked + failed = 2.
  assert.deepEqual(statusCounts, ["4", "1", "2"], "status counts do not match the server totals");
  // The remote mirror counts on its device but is excluded from the open bucket
  // only by its own status, so the default view hides completed work.
  const shown = await visibleCodes(page);
  assert.ok(shown.includes("task-001") && shown.includes("task-005") && shown.includes("task-006"), `open+error filter hid live work: ${shown}`);
  assert.ok(!shown.includes("task-004"), "completed work leaked into the default filter");

  // Ticking 已完成 shows the finished task and hides the open ones.
  await toggleFilter(page, "status", "done", true);
  await toggleFilter(page, "status", "open", false);
  await toggleFilter(page, "status", "error", false);
  await page.waitForFunction(() => document.querySelectorAll(".task-card").length === 1);
  assert.deepEqual(await visibleCodes(page), ["task-004"], "已完成 filter did not isolate completed work");
  await page.screenshot({path: resolve(output, "task-filters-grouped.png")});

  // 2. Project and device popovers are counted from the whole set too.
  await page.locator('[data-task-filter="project"] summary').click();
  const projectCounts = await page.locator('[data-task-filter="project"] .task-filter-option small').allInnerTexts();
  assert.deepEqual(projectCounts, ["5", "2"], "project counts are not the server totals");
  await page.locator('[data-task-filter="device"] summary').click();
  const deviceLabels = await page.locator('[data-task-filter="device"] .task-filter-option strong').allInnerTexts();
  const deviceCounts = await page.locator('[data-task-filter="device"] .task-filter-option small').allInnerTexts();
  assert.deepEqual(deviceLabels, ["本机", "device-b"], `device options lost the whole set: ${deviceLabels}`);
  assert.deepEqual(deviceCounts, ["6", "1"], "device counts are not the server totals");

  // 3. The create panel: proxy is a select and the optional Skills module starts collapsed.
  await page.click('[data-dialog="task"]');
  await page.waitForSelector("#task-dialog[open]", {timeout: 5000});
  // The project select drives which skills are offered, so it must hold a value
  // as soon as the dialog opens.
  assert.notEqual(await page.locator("#task-project").inputValue(), "", "the create panel opened with no project selected");

  const proxy = page.locator('#task-form select[name="proxy_enabled"]');
  assert.equal(await proxy.count(), 1, "proxy is not a select in the create panel");
  assert.equal(await proxy.inputValue(), "disabled", "proxy does not default to 关闭");
  assert.equal(await page.locator('#task-form [name="proxy_enabled"][type=checkbox]').count(), 0, "the proxy checkbox is still present");
  assert.equal(await page.locator("#task-capabilities-fold").count(), 0, "the project-level authorization module is still rendered");
  assert.equal(await page.locator("#task-skills-fold").evaluate(node => node.open), false, "task-skills-fold should start collapsed");
  // The project's vault skill is auto-enabled, so it is already inherited even
  // while the fold is collapsed; the count reflects that without opening it.
  assert.match(await page.locator("#task-skills-fold [data-fold-count]").innerText(), /已选 1/);
  await page.screenshot({path: resolve(output, "task-panel-collapsed.png")});

  // A collapsed Skills module must not grow the dialog with the skill count.
  const skillsHeight = () => page.locator("#task-skills-fold").evaluate(node => node.getBoundingClientRect().height);
  const collapsedSkillsHeight = await skillsHeight();
  await page.locator("#task-skills-fold summary").click();
  assert.deepEqual(await page.evaluate(() => window.skillRequests), ["/api/v1/knowledge-vault/skills"], "one catalog is sufficient for the task picker");
  // The vault skill is auto-enabled for this project, so the create panel
  // inherits it without the Owner opening the fold; it stays removable.
  const vaultSkill = page.locator('#task-skills-fold input[value="vault-skill:project:project-1:vault-review"]');
  assert.equal(await vaultSkill.count(), 1, "the vault skill is missing from the create panel");
  assert.equal(await vaultSkill.isChecked(), true, "the auto-enabled vault skill was not inherited");
  assert.match(await page.locator('#task-skills-fold input[value="vault-skill:project:project-1:vault-review"]').locator("xpath=..").innerText(), /vault 技能/);
  // Archived vault packages are read-only: the catalog may auto-mark them, but
  // they must never become a selectable option the server would reject.
  assert.equal(await page.locator('#task-skills-fold input[value="vault-skill:archive:project-1:old-review"]').count(), 0, "an archive vault skill leaked into the task selector");
  assert.doesNotMatch(await page.locator("#task-skills-fold").innerText(), /Archived vault review/);
  await page.locator('#task-skills-fold input[value="vault-skill:global:alpha"]').setChecked(true);
  await page.locator('#task-skills-fold input[value="vault-skill:project:project-1:beta"]').setChecked(true);
  assert.match(await page.locator("#task-skills-fold [data-fold-count]").innerText(), /已选 3/);
  const offered = await page.locator('#task-skills-fold input[name="skill_ids"]').evaluateAll(nodes => nodes.map(node => node.value));
  assert.deepEqual(offered.sort(), ["vault-skill:global:alpha", "vault-skill:project:project-1:beta", "vault-skill:project:project-1:vault-review"], `unexpected skill offer: ${offered}`);
  // The picker is vault-only: on the same fixture the legacy /api/v1/skills
  // rows must never be merged in, even though they are global/project scoped.
  assert.ok(!offered.includes("skill-a") && !offered.includes("skill-b"), `legacy skills leaked into the vault-only picker: ${offered}`);
  // Manual removal is allowed and must survive the submit.
  await vaultSkill.setChecked(false);
  assert.match(await page.locator("#task-skills-fold [data-fold-count]").innerText(), /已选 2/);
  await page.screenshot({path: resolve(output, "task-panel-expanded.png")});
  await page.locator("#task-skills-fold summary").click();
  assert.ok(await skillsHeight() <= collapsedSkillsHeight + 1, "collapsed skills module grew with the skill count");

  // 4. Creating passes the skills and proxy choice through and no longer sends
  // capability grants. The dialog is rebuilt by every list re-render, so it is
  // opened here rather than reused from the filter checks above.
  await page.locator("#task-dialog").evaluate(dialog => dialog.close());
  await page.waitForFunction(() => document.querySelector("#task-model")?.options.length > 0, null, {timeout: 10000});
  await page.click('[data-dialog="task"]');
  await page.waitForSelector("#task-dialog[open]", {timeout: 5000});
  await page.locator("#task-skills-fold summary").click();
  await page.locator('#task-skills-fold input[value="vault-skill:global:alpha"]').setChecked(true);
  await page.locator('#task-skills-fold input[value="vault-skill:project:project-1:beta"]').setChecked(true);
  // The inherited vault skill is removed by hand here so the submitted list
  // proves a manual removal survives, not just that the default was offered.
  await page.locator('#task-skills-fold input[value="vault-skill:project:project-1:vault-review"]').setChecked(false);
  await page.locator("#task-skills-fold summary").click();
  await page.locator('#task-form select[name="filesystem"]').selectOption("read-only");
  assert.equal(await page.locator('#task-form select[name="collaboration_mode"]').isVisible(), false);
  await page.locator("#task-form .agent-config-task details > summary").first().click();
  await page.locator('#task-form select[name="collaboration_mode"]').selectOption("single");
  await page.screenshot({path: resolve(output, "task-panel-create.png")});
  await proxy.selectOption("enabled");
  // The accelerated tier is a checkbox, so it is the one runtime field that
  // submits the string "on" and has to reach the request as a boolean. It lives
  // inside the collapsed advanced section, so open that fold first.
  await page.locator("#task-fast-fold summary").click();
  const fastTier = page.locator('#task-form input[name="fast_mode"]');
  assert.equal(await fastTier.count(), 1, "the create panel has no Codex fast switch");
  assert.equal(await fastTier.isVisible(), true, "the fast switch is hidden for a Codex workspace");
  await fastTier.setChecked(true);
  await page.fill('#task-form input[name="title"]', "New task");
  await page.fill('#task-form textarea[name="request"]', "Do something");
  await page.click('#task-form button[value="immediate"]');
  await page.waitForFunction(() => window.__created !== null, null, {timeout: 8000});
  const created = await page.evaluate(() => window.__created);
  assert.equal(created.start_mode, "immediate");
  assert.equal(created.proxy_enabled, true, "proxy select was not submitted");
  assert.equal(created.fast_mode, true, "the fast switch was not submitted as a boolean");
  assert.equal("agent_capabilities" in created, false, "the create payload still carries capability grants");
  assert.deepEqual(created.skill_ids.sort(), ["vault-skill:global:alpha", "vault-skill:project:project-1:beta"], "selected skills were not submitted");
  assert.deepEqual(errors, [], "the task panel threw while being driven");

  // 5. A memo can seed the create panel. The button only shows on a row that
  // has text and is not done; empty and finished rows keep it hidden.
  // Wait for creation to finish navigating, not just for the POST to begin.
  await page.locator("#message-form textarea:enabled").waitFor({timeout: 10000});
  const memoRow = id => page.locator(`[data-sidebar-memo-item="${id}"]`);
  // Start from another view: the panel only exists in the tasks view, so this
  // proves the button navigates there rather than assuming it is already open.
  const delayed = process.env.AHA_TEST_DELAY_PROJECTS === "1";
  const chunk = Promise.withResolvers();
  const projectModule = /\/project_list(?:\.[A-Za-z0-9]+)?\.js(?:\?|$)/;
  if (delayed) await page.route(projectModule, async route => {
    await chunk.promise;
    await route.continue();
  }, {times:1});
  await page.evaluate(hold => { window.__holdCount = hold; window.__expectedCount = 37; }, delayed);
  const requested = delayed && page.waitForRequest(projectModule, {timeout:10000});
  await page.locator('.sidebar [data-view="projects"]').click();
  await page.waitForSelector(".sidebar-memo-item", {timeout: 10000});
  const projectRow = page.locator('[data-project="project-1"]');
  if (delayed) {
    await requested;
    assert.equal(await projectRow.count(), 0, "project module must still be pending");
    chunk.resolve();
    await projectRow.waitFor();
    await page.waitForFunction(() => !!window.__releaseCount);
    await page.evaluate(() => {window.__holdCount = false; window.__releaseCount();});
  }
  await projectRow.waitFor();
  await page.waitForFunction(() => document.querySelector("[data-project-knowledge-count]")?.textContent === "37", null, {timeout: 10000});
  assert.equal(await page.locator("#task-dialog").count(), 0, "another view unexpectedly rendered the create panel");
  assert.equal(await memoRow("memo-1").locator("[data-sidebar-memo-task]").count(), 1, "a creatable memo has no create button");
  const taskButtonVisible = id => memoRow(id).locator("[data-sidebar-memo-task]").evaluate(node => getComputedStyle(node).display !== "none");
  assert.equal(await taskButtonVisible("memo-1"), false, "the create button shows before the row is hovered");
  // The sidebar can mount before the project chunk and then be replaced by
  // the project data render. Sample only the current node across two frames.
  const previewWidth = async () => {
    const sample = await page.waitForFunction(async () => {
      const selector = '[data-sidebar-memo-item="memo-1"] .sidebar-memo-preview-text';
      const node = document.querySelector(selector);
      if (!node?.isConnected) return false;
      const width = node.getBoundingClientRect().width;
      await new Promise(requestAnimationFrame);
      if (!node.isConnected || document.querySelector(selector) !== node || node.getBoundingClientRect().width !== width) return false;
      return {width};
    }, null, {polling:"raf", timeout:10000});
    const {width} = await sample.jsonValue();
    await sample.dispose();
    return width;
  };
  await page.evaluate(() => document.fonts.ready);
  await memoRow("memo-1").locator(".sidebar-memo-preview-text").waitFor({state: "visible"});
  const restingWidth = await previewWidth();
  assert.ok(restingWidth > 0);
  await memoRow("memo-1").hover();
  const hoveredWidth = await previewWidth();
  console.log("memo width", {delayed, restingWidth, hoveredWidth});
  assert.ok(Math.abs(hoveredWidth - restingWidth) < 1, "revealing the create button shrank the memo text");
  assert.equal(await taskButtonVisible("memo-1"), true, "hovering the row did not reveal the create button");
  assert.equal(await taskButtonVisible("memo-2"), false, "a finished memo offers to create a task");
  assert.equal(await taskButtonVisible("memo-3"), false, "an empty memo offers to create a task");

  // Clicking it lands on the tasks view with the panel prefilled: first line as
  // the title, the whole memo as the request.
  await memoRow("memo-1").locator("[data-sidebar-memo-task]").click();
  await page.waitForSelector("#task-dialog[open]", {timeout: 10000});
  assert.equal(await page.locator('#task-form input[name="title"]').inputValue(), "Fix the flaky installer");
  assert.equal(await page.locator('#task-form textarea[name="request"]').inputValue(), "Fix the flaky installer\nIt fails on a clean machine.");
  // The panel must be usable straight away, not left with unset selects.
  assert.equal(await page.locator("#task-form").evaluate(f => f.checkValidity()), true, "the prefilled panel is not submittable");
  assert.equal(await page.locator("#task-project").inputValue(), "project-1", "the prefilled panel has no project selected");
  // The memo is left untouched.
  assert.equal(await page.evaluate(() => JSON.parse(localStorage.getItem("aha2.sidebar-memo")).find(item => item.id === "memo-1").text), "Fix the flaky installer\nIt fails on a clean machine.");
  assert.equal(await page.evaluate(() => JSON.parse(localStorage.getItem("aha2.sidebar-memo")).find(item => item.id === "memo-1").done), false, "creating a task marked the memo done");
  assert.deepEqual(errors, [], "creating a task from a memo threw");
  // Regression guard: the compose page used to drop the memo list, so rows
  // silently reverted to the empty placeholder after leaving and returning.
  await page.locator("#task-dialog").evaluate(dialog => dialog.close());
  await page.locator('.sidebar [data-view="projects"]').click();
  await page.waitForSelector(".sidebar-memo-item", {timeout: 10000});
  assert.match(await memoRow("memo-1").innerText(), /Fix the flaky installer/, "the memo text vanished after navigating");
  // Opening the created Task must not leave an error banner behind.
  await page.waitForFunction(() => !document.querySelector(".banner.error"), null, {timeout: 10000});
  await page.screenshot({path: resolve(output, "memo-create-task.png")});

  await page.setViewportSize({width: 390, height: 844});
  await page.locator('.bottom-nav [data-view="tasks"]').click();
  await page.waitForSelector(".task-filters", {timeout: 10000});
  await page.click('[data-dialog="task"]');
  await page.waitForSelector("#task-dialog[open]", {timeout: 5000});
  assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth), true, "the create panel overflows the mobile viewport");
  await page.screenshot({path: resolve(output, "task-panel-mobile.png")});
  console.log("task panels verified in the built Web bundle");
} finally {
  await browser?.close();
  server.close();
}
