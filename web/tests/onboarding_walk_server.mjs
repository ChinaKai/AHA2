import assert from "node:assert/strict";
import {readFile} from "node:fs/promises";
import {createServer} from "node:http";
import {resolve} from "node:path";
import {setTimeout as delay} from "node:timers/promises";
import {pathToFileURL} from "node:url";

// The fake AHA server and spotlight helpers for the setup guide's walk tests
// (onboarding_walk.browser.mjs, onboarding_resume.browser.mjs). The server
// keeps the state, so a test can wake a pet, make a project and workspace
// and create the first task through the pages' own requests.
export const root = resolve(import.meta.dirname, "../..");
export const {chromium} = await import(pathToFileURL(process.env.AHA_PLAYWRIGHT_MODULE || resolve(root, ".tools/web-validation/node_modules/playwright/index.mjs")));

export const now = () => new Date().toISOString();
export const providerModel = {id: "model-dsh", display_name: "dsh-chat", provider_name: "Gateway", provider_id: "provider-gw", source: "provider", backend: "codex",
  wire_model: "dsh-chat", wire_api: "chat", codex_account_id: "", created_at: now(), updated_at: now()};
const localPetWorkspace = {id: "workspace_pet", project_id: "project_pet", name: "pet-workspace", root_path: "/aha/pet", transport: "native", locality: "local", health: "ready", created_at: now()};
/** The pet's runtime on an SSH host whose only CLI is agy. */
export const sshPetWorkspace = {id: "workspace_pet_ssh", project_id: "project_pet", name: "pet-ssh", root_path: "/home/owner/pet", transport: "ssh", locality: "remote", health: "ready",
  capabilities: {agy: {status: "ready", auth_status: "logged_in", model_ids: ["default"], current_model_id: "default"}, codex: {status: "not_installed"}, claude: {status: "not_installed"}}, created_at: now()};
/** A managed Codex account offering gpt-5. */
export const codexAccount = {id: "acc1", label: "Work", status: "ready", credential_configured: true, available_models: [{wire_model: "gpt-5", display_name: "GPT-5"}], created_at: now(), updated_at: now()};
const petWorkspace = () => mock.petOnSSH ? sshPetWorkspace : localPetWorkspace;

export let mock;
// Guide create operations: op -> {kind, fingerprint, object, busy}.
const operations = new Map();
export function reset(overrides = {}) {
  operations.clear();
  mock = {
    dismissedAt: null, language: "en-US",
    pet: {enabled: false, activated: false, name: "", model: false, intro: "", introStatus: "", introTurn: ""},
    // petSettings: what the last successful wake saved; cancelledWakes counts
    // pending wakes a PUT enabled:false cancelled, as the real server does.
    petPuts: [], petPosts: [], wakeFailures: 0, wakeDelay: 0, petSettings: null, cancelledWakes: 0, introRetries: 0,
    codexAccounts: [], petOnSSH: false,
    projects: [], workspaces: [], tasks: [], petTask: false,
    projectPosts: [], workspacePosts: [], taskPosts: [],
    // taskStart: the start state a create answers ("started" by default);
    // unstarted: Tasks created without their first Turn; startChecks: the
    // onboarding-start requests; startCheckFailures: statuses those answer
    // first, one each, before they go through. holdStarts: hold every
    // onboarding-start in startsHeld ({tab: its x-test-tab header, answer})
    // until answer(kind) lets it go with "started" (goes through), a
    // "start_failed", a 202 "preparing" or a "502": answers called in one
    // go leave the server together, on their own connections. startReplies:
    // kinds the next onboarding-starts answer with, one each (the same kinds,
    // and answers no server gives: "html200", "204", "nostate" (200 JSON
    // without start_state), "oddstate" (a start_state not in the protocol,
    // started: true)).
    taskStart: "started", unstarted: [], startChecks: [], startCheckFailures: [], holdStarts: false, startsHeld: [], startReplies: [],
    onboardingReads: 0,
    ...overrides,
  };
}
reset();

// Holds the next save of a kind (project, workspace, task) at a phase:
// "before" it is processed (in flight, nothing created yet) or "after" it
// was created and before the 201 goes out. reached resolves when the
// request gets there; release lets it go on.
export function holdWrite(kind, phase) {
  let release, arrived;
  const reached = new Promise(resolve => { arrived = resolve; });
  const gate = {phase, released: new Promise(resolve => { release = resolve; }), reached, arrived};
  gate.release = release;
  (mock.gates ||= {})[kind] = gate;
  return gate;
}
async function gateWrite(kind, phase) {
  const gate = mock.gates?.[kind];
  if (!gate || gate.phase !== phase) return;
  delete mock.gates[kind];
  gate.arrived();
  await gate.released;
}
// A save of that kind fails once with this status, creating nothing.
function failing(kind) {
  const status = mock.failWrites?.[kind];
  if (status) delete mock.failWrites[kind];
  return status;
}
// A save of that kind goes through once, but a proxy in between answers the
// browser with this status (502) instead of the server's 201.
function masked(kind) {
  const status = mock.maskWrites?.[kind];
  if (status) delete mock.maskWrites[kind];
  return status;
}

// The guide's creates carry onboarding_operation_id, like the real server:
// one object per (kind, operation); a retry with the same content gets it
// back (200, replayed), other content is refused (409). Retries of one
// operation wait for the attempt in progress. Creates without it are
// ordinary and always make a new object.
const startMessages = {draft: "任务草稿已创建，可先完成配置", started: "任务已创建并启动", preparing: "任务已创建，工作区还在准备，首轮还没开始；稍后可重新核实",
  start_failed: "任务已创建，但首轮未能启动", start_unknown: "任务已创建，首轮是否已启动暂时无法确认"};
// As the server: what happened to a created Task's first Turn.
function taskStartAnswer(task, payload) {
  const state = payload.start_mode === "manual" ? "draft" : mock.unstarted.includes(task.id) ? mock.taskStart : "started";
  // As the server: the message in Chinese, with the error's own words.
  const error = state.startsWith("start_") ? "injected: turns unreadable" : undefined;
  return {start_state: state, started: state === "started", start_message: startMessages[state] + (error ? `：${error}` : ""), start_error: error};
}

async function guideCreate(kind, payload, json, create) {
  const op = payload.onboarding_operation_id;
  if (!op) return create();
  const {onboarding_operation_id: _op, ssh_password: password, ...content} = payload;
  const fingerprint = JSON.stringify({kind, ...content, password: Boolean(password)});
  // As the server: an operation's target (a task's project and workspace,
  // a workspace's project).
  const scope = kind === "task" ? `${payload.project_id}/${payload.workspace_id}` : kind === "workspace" ? String(payload.project_id || "") : "";
  const previous = operations.get(op)?.busy || Promise.resolve();
  let done;
  const busy = new Promise(resolve => { done = resolve; });
  const record = operations.get(op) || {};
  operations.set(op, {...record, busy});
  await previous;
  try {
    const current = operations.get(op);
    if (current.object) {
      // As the server: another kind or target is refused, naming the
      // operation's original kind and object (which may be gone since).
      if (current.kind !== kind || current.scope !== scope) {
        return json({ok: false, error: "onboarding_operation_conflict", message: "这次引导操作属于原来的目标，不能改到别的项目或工作区；新填写的内容没有保存", kind: current.kind, object_id: current.object.id}, 409);
      }
      const gone = !{project: mock.projects, workspace: mock.workspaces, task: mock.tasks}[kind].some(item => item.id === current.object.id);
      if (!gone && current.fingerprint === fingerprint && kind === "task") return json({ok: true, task: current.object, replayed: true, ...taskStartAnswer(current.object, payload)});
      if (!gone && current.fingerprint === fingerprint) {
        // As the server: a replay stores no password and says so.
        const unsaved = kind === "workspace" && password ? {ssh_password_saved: false, notice: "已创建工作区，本次输入的密码未保存，如需更改请在工作区编辑"} : {};
        return json({ok: true, [kind]: current.object, replayed: true, ...unsaved});
      }
      // Other content while the object is there: refused. Gone (deleted
      // since): the operation creates again, with this content.
      if (!gone) return json({ok: false, error: "onboarding_operation_conflict", message: "这次引导创建已经保存过，新填写的内容没有保存", kind: current.kind, object_id: current.object.id}, 409);
    }
    const response = await create(object => Object.assign(operations.get(op), {kind, fingerprint, scope, object}));
    return response;
  } finally {
    done();
  }
}

function onboardingPet() {
  const pet = mock.pet;
  return {enabled: pet.enabled, model_configured: pet.model, model_available: pet.model, model_label: pet.model ? "Provider · Gateway / dsh-chat" : undefined,
    activated: pet.activated && pet.enabled, name: pet.name, task_id: pet.activated ? "task_pet" : undefined,
    intro_status: pet.introStatus, intro: pet.intro, intro_error: pet.introError, intro_turn_id: pet.introTurn};
}

function onboardingView() {
  const source = {key: "provider:model-dsh", kind: "provider", backend: "codex", model_source: "provider", model_id: providerModel.id, label: "Gateway / dsh-chat", ready: true, pet_supported: true};
  const first = mock.tasks[0];
  return {
    show_automatically: !mock.dismissedAt && !first, onboarding_dismissed_at: mock.dismissedAt, host_os: "linux",
    backend_cli: {claude: false, codex: true, agy: false, dsh: false}, models: [],
    backends: [{id: "codex", name: "Codex", cli_installed: true, workspace_login: "unknown", ready: true, sources: [source]}],
    recommended: source, recommended_pet: source,
    proxy: {mode: "off", enabled: false, address: ""},
    pet: onboardingPet(),
    // The server leaves the pet's project and workspace out (Go tests cover it).
    projects: mock.projects.map(project => ({id: project.id, name: project.name, project_type: project.project_type, created_at: project.created_at,
      workspace_count: mock.workspaces.filter(item => item.project_id === project.id).length})).reverse(),
    workspaces: mock.workspaces,
    // A workspace marked check (never detected, or a failed detection) runs nothing yet.
    workspace_sources: Object.fromEntries(mock.workspaces.map(item => [item.id, item.check ? [] : [source.key]])),
    workspace_checks: Object.fromEntries(mock.workspaces.filter(item => item.check).map(item => [item.id, item.check])),
    workspace_git: {}, starter_git: false,
    // The pet's own task never counts as the first task.
    first_task_id: first?.id, first_task_title: first?.title, first_task_status: first?.status, first_task_workspace_id: first?.workspace_id,
  };
}

function assistantView() {
  const pet = mock.pet;
  return {
    assistant: {id: "assistant-1", name: pet.name || "Pet", model_id: pet.model ? providerModel.id : "", character: "gugugaga", pet_enabled: pet.enabled,
      brain_model_id: pet.model ? providerModel.id : "", pet_actions: ["walk"], pet_identity: "", pet_principles: "", pet_idle_minutes: 10,
      pet_quiet_enabled: false, pet_quiet_start: 23, pet_quiet_end: 8, pet_hourly_limit: 6, pet_free_daily_turns: 3, pet_free_used: 0,
      pet_task_id: pet.activated ? "task_pet" : "", pet_allow_view_tasks: true, created_at: now(), updated_at: now()},
    messages: [], models: [providerModel], model_name: pet.model ? providerModel.display_name : "",
    pet_model_id: pet.model ? providerModel.id : "", pet_model_source: pet.model ? "provider" : "", pet_wire_model: pet.model ? providerModel.wire_model : "",
    pet_model_label: pet.model ? "Provider · Gateway / dsh-chat" : "", pet_model_available: pet.model, pet_model_unavailable_reason: "",
    pet_workspace_id: petWorkspace().id, tools: [],
  };
}

function taskDetail(task) {
  return {task, turns: [], agents: [{agent_id: "main", status: "idle", title: "Main", runtime_config_valid: true, unread_count: 0}], latest_round: null, hardware: [], memory: {current_goal: task.current_goal}};
}

const server = createServer(async (request, response) => {
  const url = new URL(request.url, "http://localhost");
  const {pathname} = url;
  const method = request.method;
  const json = (body, status = 200) => {
    response.writeHead(status, {"Content-Type": "application/json"});
    response.end(JSON.stringify(body));
  };
  const body = async () => {
    let content = "";
    for await (const chunk of request) content += chunk;
    return JSON.parse(content || "{}");
  };
  if (pathname === "/api/v1/auth/status") return json({authenticated: true, username: "owner", csrf_token: "csrf"});
  if (pathname === "/api/v1/settings/general") return json({general: {language: mock.language}});
  if (pathname === "/api/v1/system") return json({system: {}});
  if (pathname === "/api/v1/onboarding") {
    mock.onboardingReads++;
    return json(onboardingView());
  }
  if (pathname === "/api/v1/onboarding/dismiss") {
    mock.dismissedAt ||= now();
    return json({ok: true});
  }
  if (pathname === "/api/v1/onboarding/pet" && method === "GET") return json({ok: true, pet: onboardingPet()});
  if (pathname === "/api/v1/onboarding/pet" && method === "POST") {
    const payload = await body();
    mock.petPosts.push(payload);
    await delay(mock.wakeDelay);
    if (payload.retry_intro) {
      // Only the failed introduction it names is asked for again.
      if (mock.pet.enabled && mock.pet.introStatus === "failed" && payload.intro_turn_id === mock.pet.introTurn) {
        mock.introRetries++;
        Object.assign(mock.pet, {introStatus: "pending", intro: "", introError: "", introTurn: ""});
      }
      return json({ok: true, pet: onboardingPet()});
    }
    if (mock.wakeFailures > 0) {
      mock.wakeFailures--;
      return json({ok: false, error: "pet_model_unavailable", message: "The pet model is not reachable"}, 409);
    }
    // Already awake: the server saves nothing and returns that wake.
    if (mock.pet.enabled && mock.pet.activated) return json({ok: true, pet: {...onboardingPet(), already_awake: true}});
    mock.petSettings = payload.settings || null;
    Object.assign(mock.pet, {enabled: true, activated: true, model: true, name: payload.name || "Pip", introStatus: "pending", introTurn: "turn_intro_1"});
    return json({ok: true, pet: onboardingPet()});
  }
  if (pathname === "/api/v1/assistant" && method === "GET") return json(assistantView());
  if (pathname === "/api/v1/pet/settings" && method === "PUT") {
    const payload = await body();
    mock.petPuts.push(payload);
    // Switching off cancels a wake still waiting to run, like the real store.
    if (!payload.enabled && mock.pet.enabled && mock.pet.introStatus === "pending") mock.cancelledWakes++;
    mock.pet.enabled = Boolean(payload.enabled);
    if (payload.pet_model_source) mock.pet.model = true;
    return json({ok: true, ...assistantView()});
  }
  if (pathname === "/api/v1/assistant/hints") return json({hints: []});
  if (pathname === "/api/v1/pet" && method === "GET") return json({state: {id: "pet", mood: "neutral", action: "idle", zone: "desk", character: "gugugaga"}});
  if (pathname === "/api/v1/pet/activity") return json({events: []});
  if (pathname === "/api/v1/pet/approvals/pending-count") return json({ok: true, pending: 0});
  if (pathname === "/api/v1/models") return json({models: [providerModel, ...(mock.extraModels || [])]});
  if (pathname === "/api/v1/codex-accounts") return json({accounts: mock.codexAccounts});
  if (pathname === "/api/v1/agy-accounts") return json({accounts: [], local_login: null, local_usage: null});
  if (pathname === "/api/v1/projects" && method === "POST") {
    const payload = await body();
    mock.projectPosts.push(payload);
    await gateWrite("project", "before");
    return guideCreate("project", payload, json, async bind => {
      const failed = failing("project");
      if (failed) return json({ok: false, error: "rejected", message: "Could not create the project"}, failed);
      const project = {id: `project_${mock.projects.length + 1}`, name: payload.name, project_type: payload.project_type, description: "", created_at: now(), updated_at: now()};
      mock.projects.push(project);
      bind?.(project);
      await gateWrite("project", "after");
      const proxy = masked("project");
      if (proxy) {
        response.writeHead(proxy, {"Content-Type": "text/html"});
        return response.end("<html>Bad Gateway</html>");
      }
      return json({project}, 201);
    });
  }
  if (pathname === "/api/v1/projects") return json({projects: [...mock.projects].reverse(), has_more: false});
  if (pathname === "/api/v1/workspaces" && method === "POST") {
    const payload = await body();
    mock.workspacePosts.push(payload);
    await gateWrite("workspace", "before");
    return guideCreate("workspace", payload, json, async bind => {
      const failed = failing("workspace");
      if (failed) return json({ok: false, error: "rejected", message: "Could not add the workspace"}, failed);
      const workspace = {id: `workspace_${mock.workspaces.length + 1}`, project_id: payload.project_id, name: payload.name || "Main", root_path: payload.root_path,
        transport: "native", locality: payload.locality || "local", health: "ready", capabilities: {codex: {status: "ready", version: "codex-cli 1.2.3"}}, created_at: now(), updated_at: now()};
      mock.workspaces.push(workspace);
      bind?.(workspace);
      await gateWrite("workspace", "after");
      const proxy = masked("workspace");
      if (proxy) {
        response.writeHead(proxy, {"Content-Type": "text/html"});
        return response.end("<html>Bad Gateway</html>");
      }
      return json({workspace}, 201);
    });
  }
  const edit = pathname.match(/^\/api\/v1\/workspaces\/([^/]+)$/);
  if (edit && method === "PUT") {
    // An edit keeps the workspace unconfirmed until it is detected again.
    const workspace = mock.workspaces.find(item => item.id === edit[1]);
    if (!workspace) return json({ok: false, error: "not_found"}, 404);
    const payload = await body();
    (mock.workspacePuts ||= []).push(payload);
    Object.assign(workspace, {name: payload.name || workspace.name, root_path: payload.root_path || workspace.root_path, health: "unknown", check: "unprobed", updated_at: now()});
    return json({workspace});
  }
  const detect = pathname.match(/^\/api\/v1\/workspaces\/([^/]+)\/detect$/);
  if (detect && method === "POST") {
    // A detection that reaches the host and finds codex ready.
    const workspace = mock.workspaces.find(item => item.id === detect[1]);
    if (!workspace) return json({ok: false, error: "not_found"}, 404);
    await delay(mock.detectDelay || 0);
    mock.detections = (mock.detections || 0) + 1;
    delete workspace.check;
    Object.assign(workspace, {health: "ready", capabilities: {codex: {status: "ready", version: "codex-cli 1.2.3"}}});
    return json({workspace});
  }
  if (pathname === "/api/v1/workspaces") {
    const project = url.searchParams.get("project_id");
    return json({workspaces: [...mock.workspaces, petWorkspace()].filter(item => !project || item.project_id === project)});
  }
  if (pathname === "/api/v1/tasks" && method === "POST") {
    const payload = await body();
    mock.taskPosts.push(payload);
    await gateWrite("task", "before");
    return guideCreate("task", payload, json, async bind => {
      const failed = failing("task");
      if (failed) return json({ok: false, error: "rejected", message: "Could not create the task"}, failed);
      // As the server when this operation already belongs to another save
      // (another target, or other content) whose Task is gone: 409 naming
      // that old Task, nothing made now.
      if (mock.conflictWrites?.task) {
        const gone = mock.conflictWrites.task;
        delete mock.conflictWrites.task;
        return json({ok: false, error: "onboarding_operation_conflict", message: "这次引导操作属于原来的目标，不能改到别的项目或工作区；新填写的内容没有保存", kind: "task", object_id: gone}, 409);
      }
      const task = {id: `task_${mock.tasks.length + 1}`, code: `task-00${mock.tasks.length + 1}`, project_id: payload.project_id, workspace_id: payload.workspace_id,
        title: payload.title, status: "waiting_user", collaboration_mode: "single", max_agents: 1, original_request: payload.request, current_goal: payload.request,
        runtime_config_snapshot_id: "runtime-1", total_tokens: 0, created_at: now(), updated_at: now()};
      mock.tasks.push(task);
      // Each Task made here is started once (the real server starts it,
      // and a replay never starts it again).
      if (payload.start_mode !== "manual" && mock.taskStart === "started") mock.taskStarts = (mock.taskStarts || 0) + 1;
      else if (payload.start_mode !== "manual") mock.unstarted.push(task.id);
      bind?.(task);
      await gateWrite("task", "after");
      // As the server when a step after the save failed: 500 naming it.
      if (mock.incompleteWrites?.task) {
        delete mock.incompleteWrites.task;
        return json({ok: false, error: "onboarding_create_incomplete", message: "已经创建，但后续步骤没有完成，请重新读取", kind: "task", object_id: task.id}, 500);
      }
      const proxy = masked("task");
      if (proxy) {
        response.writeHead(proxy, {"Content-Type": "text/html"});
        return response.end("<html>Bad Gateway</html>");
      }
      return json({task, ...taskStartAnswer(task, payload)}, 201);
    });
  }
  if (pathname === "/api/v1/tasks") {
    const petTask = mock.petTask ? [{id: "task_pet", code: "task-pet", project_id: "project_pet", workspace_id: petWorkspace().id, title: "Pet", status: "waiting_user", created_at: now(), updated_at: now()}] : [];
    return json({tasks: [...mock.tasks, ...petTask], has_more: false});
  }
  const taskMatch = pathname.match(/^\/api\/v1\/tasks\/([^/]+)(\/.*)?$/);
  const task = taskMatch && mock.tasks.find(item => item.id === taskMatch[1]);
  if (task && !taskMatch[2] && method === "GET") return json(taskDetail(task));
  if (taskMatch && !task && !taskMatch[2] && method === "GET") return json({ok: false, error: "task_not_found"}, 404);
  if (task && taskMatch[2] === "/onboarding-start" && method === "POST") {
    // As the server: by the operation that made this Task, start or resume
    // its one first message; never a new Task.
    const {onboarding_operation_id: op} = await body();
    mock.startChecks.push(op);
    if (operations.get(op)?.object?.id !== task.id) return json({ok: false, error: "onboarding_operation_not_found"}, 404);
    const kind = mock.holdStarts ? await new Promise(resolve => mock.startsHeld.push({tab: String(request.headers["x-test-tab"] || ""), answer: resolve}))
      : mock.startReplies.shift();
    if (kind === "502" || kind === "html200") {
      response.writeHead(kind === "502" ? 502 : 200, {"Content-Type": "text/html"});
      return response.end(kind === "502" ? "<html>Bad Gateway</html>" : "<html>OK</html>");
    }
    if (kind === "204") {
      response.writeHead(204);
      return response.end();
    }
    if (kind === "nostate") return json({ok: true, task});
    if (kind === "oddstate") return json({ok: true, task, start_state: "resumed", started: true});
    if (kind === "start_failed") return json({ok: true, task, start_state: "start_failed", started: false, start_message: "首轮没有启动：工作区准备失败", start_error: "工作区准备失败"});
    if (kind === "preparing") return json({ok: true, task, start_state: "preparing", started: false, start_message: startMessages.preparing}, 202);
    const failure = mock.startCheckFailures.shift();
    if (failure) return json({ok: false, error: "injected"}, failure);
    if (mock.unstarted.includes(task.id)) {
      mock.unstarted = mock.unstarted.filter(id => id !== task.id);
      mock.taskStarts = (mock.taskStarts || 0) + 1;
    }
    return json({ok: true, task, start_state: "started", started: true, start_message: startMessages.started});
  }
  if (task && taskMatch[2]) {
    const rest = taskMatch[2];
    if (rest.endsWith("/conversation")) return json({conversation: {items: [], has_more: false, next_before: 0, latest_sequence: 0}});
    if (rest === "/channel-routes") return json({ok: true, destinations: [], route: null, contacts: [], members: []});
    if (rest === "/agents") return json({agents: taskDetail(task).agents});
    if (rest === "/context") return json({context: {}});
    if (rest === "/events") return json({events: [], cursor: 0});
  }
  if (pathname.startsWith("/api/v1/events")) {
    response.writeHead(204);
    return response.end();
  }
  if (pathname.startsWith("/api/v1/")) return json({});
  try {
    const file = pathname === "/" ? "index.html" : pathname.slice(1);
    const type = file.endsWith(".js") ? "text/javascript" : file.endsWith(".css") ? "text/css" : file.endsWith(".svg") ? "image/svg+xml" : "text/html";
    let content = await readFile(resolve(root, "web/build", file));
    // The real server writes the saved interface scale onto <html>.
    if (file === "index.html" && mock.scale) content = Buffer.from(String(content).replace("<html ", `<html data-ui-scale-preference="${mock.scale}" `));
    response.writeHead(200, {"Content-Type": type});
    response.end(content);
  } catch {
    response.writeHead(404);
    response.end();
  }
});

/** Starts the fake server on a free port. */
export async function startServer() {
  await new Promise(done => server.listen(0, "127.0.0.1", done));
  return {url: `http://127.0.0.1:${server.address().port}`, close: () => new Promise(done => server.close(done))};
}

export function launchBrowser() {
  return chromium.launch({executablePath: process.env.AHA_BROWSER_EXECUTABLE, args: ["--no-sandbox"]});
}

export const bubble = page => page.locator(".ob-spot-bubble");
export const spotKey = page => page.locator(".ob-spot-progress").textContent({timeout: 8000});
export async function waitStep(page, title, label) {
  try {
    await page.locator(".ob-spot-bubble #ob-spot-title", {hasText: title}).waitFor({timeout: 8000});
  } catch (error) {
    const state = await page.evaluate(() => ({title: document.querySelector("#ob-spot-title")?.textContent, flow: sessionStorage.getItem("aha2.onboarding.flow"),
      bar: document.querySelector(".onboarding-return-bar")?.innerText, hash: location.hash}));
    throw new Error(`${label || title}: ${error.message} ${JSON.stringify(state)}`);
  }
}
export async function next(page, label = "Next") {
  await bubble(page).getByRole("button", {name: label, exact: true}).click();
}

// What the spotlight looks like now: the hole (ring) around the target, the
// bubble inside the screen and not over the hole, and what a click at a
// point outside the hole and the bubble would hit.
export function spotGeometry(page, selector) {
  return page.evaluate(selector => {
    const ring = document.querySelector(".ob-spot-ring")?.getBoundingClientRect();
    const box = document.querySelector(".ob-spot-bubble").getBoundingClientRect();
    const target = selector ? document.querySelector(selector)?.getBoundingClientRect() : null;
    const overlap = (a, b) => a && b && a.left < b.right - 1 && b.left < a.right - 1 && a.top < b.bottom - 1 && b.top < a.bottom - 1;
    const width = innerWidth, height = innerHeight;
    const insideScreen = box.left >= 0 && box.top >= 0 && box.right <= width + 1 && box.bottom <= height + 1;
    const covers = target && ring && ring.left <= target.left + 1 && ring.top <= target.top + 1 && ring.right >= target.right - 1 && ring.bottom >= target.bottom - 1;
    // A probe point away from the hole, the bubble and the return bar.
    const bar = document.querySelector(".onboarding-return-bar")?.getBoundingClientRect();
    let blocked = null;
    for (const [x, y] of [[width - 8, height - 8], [8, height - 8], [width / 2, height - 8], [width - 8, height / 2]]) {
      const point = {left: x, right: x + 1, top: y, bottom: y + 1};
      if (overlap(point, ring) || overlap(point, box) || overlap(point, bar)) continue;
      const hit = document.elementFromPoint(x, y);
      blocked = Boolean(hit?.closest(".ob-spot-shade"));
      break;
    }
    return {insideScreen, overBubble: Boolean(overlap(box, target)), covers, blocked,
      ring: ring && [ring.left, ring.top, ring.right, ring.bottom].map(Math.round), bubble: [box.left, box.top, box.right, box.bottom].map(Math.round), target: target && [target.left, target.top, target.right, target.bottom].map(Math.round)};
  }, selector);
}
// The page may still be laying out (settings load in parts); the spotlight
// follows within a frame or two, so look again for a moment.
export async function assertSpot(page, selector, label) {
  let shape;
  for (let i = 0; i < 20; i++) {
    shape = await spotGeometry(page, selector);
    if (shape.insideScreen && !shape.overBubble && shape.covers && shape.blocked !== false) return;
    await delay(100);
  }
  assert.fail(`${label}: ${JSON.stringify(shape)}`);
}
