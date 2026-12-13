import assert from "node:assert/strict";
import {readFile} from "node:fs/promises";
import {createServer} from "node:http";
import {resolve} from "node:path";
import {setTimeout as delay} from "node:timers/promises";
import {pathToFileURL} from "node:url";

// The setup guide's walks on the real pages (task-1106). A spotlight dims
// everything but the one area to use next and explains it in a bubble; the
// owner does the work on the real pet settings, Projects and Tasks pages,
// and the guide follows the real results. A fake server keeps the state, so
// the test can wake a pet, make a project and workspace and create the first
// task through the pages' own requests.
const root = resolve(import.meta.dirname, "../..");
const {chromium} = await import(pathToFileURL(process.env.AHA_PLAYWRIGHT_MODULE || resolve(root, ".tools/web-validation/node_modules/playwright/index.mjs")));

const now = () => new Date().toISOString();
const providerModel = {id: "model-dsh", display_name: "dsh-chat", provider_name: "Gateway", provider_id: "provider-gw", source: "provider", backend: "codex",
  wire_model: "dsh-chat", wire_api: "chat", codex_account_id: "", created_at: now(), updated_at: now()};
const petWorkspace = {id: "workspace_pet", project_id: "project_pet", name: "pet-workspace", root_path: "/aha/pet", transport: "native", locality: "local", health: "ready", created_at: now()};

let mock;
function reset(overrides = {}) {
  mock = {
    dismissedAt: null, language: "en-US",
    pet: {enabled: false, activated: false, name: "", model: false, intro: "", introStatus: "", introTurn: ""},
    petPuts: [], petPosts: [], wakeFailures: 0, wakeDelay: 0,
    projects: [], workspaces: [], tasks: [], petTask: false,
    projectPosts: [], workspacePosts: [], taskPosts: [],
    onboardingReads: 0,
    ...overrides,
  };
}
reset();

function onboardingPet() {
  const pet = mock.pet;
  return {enabled: pet.enabled, model_configured: pet.model, model_available: pet.model, model_label: pet.model ? "Provider · Gateway / dsh-chat" : undefined,
    activated: pet.activated, name: pet.name, task_id: pet.activated ? "task_pet" : undefined,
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
    workspace_sources: Object.fromEntries(mock.workspaces.map(item => [item.id, [source.key]])),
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
    pet_workspace_id: petWorkspace.id, tools: [],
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
    if (mock.wakeFailures > 0) {
      mock.wakeFailures--;
      return json({ok: false, error: "pet_model_unavailable", message: "The pet model is not reachable"}, 409);
    }
    Object.assign(mock.pet, {enabled: true, activated: true, model: true, name: payload.name || "Pip", introStatus: "pending", introTurn: "turn_intro_1"});
    return json({ok: true, pet: onboardingPet()});
  }
  if (pathname === "/api/v1/assistant" && method === "GET") return json(assistantView());
  if (pathname === "/api/v1/pet/settings" && method === "PUT") {
    const payload = await body();
    mock.petPuts.push(payload);
    mock.pet.enabled = Boolean(payload.enabled);
    if (payload.pet_model_source) mock.pet.model = true;
    return json({ok: true, ...assistantView()});
  }
  if (pathname === "/api/v1/assistant/hints") return json({hints: []});
  if (pathname === "/api/v1/pet" && method === "GET") return json({state: {id: "pet", mood: "neutral", action: "idle", zone: "desk", character: "gugugaga"}});
  if (pathname === "/api/v1/pet/activity") return json({events: []});
  if (pathname === "/api/v1/pet/approvals/pending-count") return json({ok: true, pending: 0});
  if (pathname === "/api/v1/models") return json({models: [providerModel]});
  if (pathname === "/api/v1/codex-accounts") return json({accounts: []});
  if (pathname === "/api/v1/agy-accounts") return json({accounts: [], local_login: null, local_usage: null});
  if (pathname === "/api/v1/projects" && method === "POST") {
    const payload = await body();
    mock.projectPosts.push(payload);
    const project = {id: `project_${mock.projects.length + 1}`, name: payload.name, project_type: payload.project_type, description: "", created_at: now(), updated_at: now()};
    mock.projects.push(project);
    return json({project}, 201);
  }
  if (pathname === "/api/v1/projects") return json({projects: [...mock.projects].reverse(), has_more: false});
  if (pathname === "/api/v1/workspaces" && method === "POST") {
    const payload = await body();
    mock.workspacePosts.push(payload);
    const workspace = {id: `workspace_${mock.workspaces.length + 1}`, project_id: payload.project_id, name: payload.name || "Main", root_path: payload.root_path,
      transport: "native", locality: payload.locality || "local", health: "ready", capabilities: {codex: {status: "ready", version: "codex-cli 1.2.3"}}, created_at: now(), updated_at: now()};
    mock.workspaces.push(workspace);
    return json({workspace}, 201);
  }
  if (pathname === "/api/v1/workspaces") {
    const project = url.searchParams.get("project_id");
    return json({workspaces: [...mock.workspaces, petWorkspace].filter(item => !project || item.project_id === project)});
  }
  if (pathname === "/api/v1/tasks" && method === "POST") {
    const payload = await body();
    mock.taskPosts.push(payload);
    const task = {id: `task_${mock.tasks.length + 1}`, code: `task-00${mock.tasks.length + 1}`, project_id: payload.project_id, workspace_id: payload.workspace_id,
      title: payload.title, status: "waiting_user", collaboration_mode: "single", max_agents: 1, original_request: payload.request, current_goal: payload.request,
      runtime_config_snapshot_id: "runtime-1", total_tokens: 0, created_at: now(), updated_at: now()};
    mock.tasks.push(task);
    return json({task, started: false}, 201);
  }
  if (pathname === "/api/v1/tasks") {
    const petTask = mock.petTask ? [{id: "task_pet", code: "task-pet", project_id: "project_pet", workspace_id: petWorkspace.id, title: "Pet", status: "waiting_user", created_at: now(), updated_at: now()}] : [];
    return json({tasks: [...mock.tasks, ...petTask], has_more: false});
  }
  const taskMatch = pathname.match(/^\/api\/v1\/tasks\/([^/]+)(\/.*)?$/);
  const task = taskMatch && mock.tasks.find(item => item.id === taskMatch[1]);
  if (task && !taskMatch[2] && method === "GET") return json(taskDetail(task));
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
await new Promise(done => server.listen(0, "127.0.0.1", done));
const url = `http://127.0.0.1:${server.address().port}`;
const browser = await chromium.launch({executablePath: process.env.AHA_BROWSER_EXECUTABLE, args: ["--no-sandbox"]});

const bubble = page => page.locator(".ob-spot-bubble");
const spotKey = page => page.locator(".ob-spot-progress").textContent({timeout: 8000});
async function waitStep(page, title, label) {
  try {
    await page.locator(".ob-spot-bubble #ob-spot-title", {hasText: title}).waitFor({timeout: 8000});
  } catch (error) {
    const state = await page.evaluate(() => ({title: document.querySelector("#ob-spot-title")?.textContent, flow: sessionStorage.getItem("aha2.onboarding.flow"),
      bar: document.querySelector(".onboarding-return-bar")?.innerText, hash: location.hash}));
    throw new Error(`${label || title}: ${error.message} ${JSON.stringify(state)}`);
  }
}
async function next(page, label = "Next") {
  await bubble(page).getByRole("button", {name: label, exact: true}).click();
}

// What the spotlight looks like now: the hole (ring) around the target, the
// bubble inside the screen and not over the hole, and what a click at a
// point outside the hole and the bubble would hit.
function spotGeometry(page, selector) {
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
async function assertSpot(page, selector, label) {
  let shape;
  for (let i = 0; i < 20; i++) {
    shape = await spotGeometry(page, selector);
    if (shape.insideScreen && !shape.overBubble && shape.covers && shape.blocked !== false) return;
    await delay(100);
  }
  assert.fail(`${label}: ${JSON.stringify(shape)}`);
}

try {
  // 1. A brand-new owner: the guide opens, step 1 is ready, step 2 only
  // explains and sends to the real pet settings.
  const context = await browser.newContext({locale: "en-US", viewport: {width: 1280, height: 860}});
  const page = await context.newPage();
  const errors = [];
  page.on("pageerror", error => errors.push(error.message));
  await page.goto(url);
  const dialog = page.locator("dialog.onboarding-dialog[open]");
  // A model is ready, so the guide opens on step 2.
  await dialog.locator("#onboarding-pet-go").waitFor();
  assert.equal(await dialog.locator('[aria-current="step"]').getAttribute("data-onboarding-step"), "1");
  assert.equal(await dialog.locator("#onboarding-pet-source, #onboarding-pet-wake, #onboarding-pet-name").count(), 0, "the pet form moved to the settings page");
  assert.equal(await dialog.locator("#onboarding-pet-go").evaluate(button => button.classList.contains("primary")), true);
  // Step 4 cannot be reached before the first task.
  assert.equal(await dialog.locator('[data-onboarding-step="3"]').isDisabled(), true, "step 4 reachable without a first task");
  await dialog.locator("#onboarding-pet-go").click();
  await page.waitForFunction(() => !document.querySelector("dialog.onboarding-dialog")?.open);
  await page.locator("#pet-settings-host #pet-enabled").waitFor();

  // 2. The pet walk: look → name and personality → model → enable → wake.
  await waitStep(page, "look", "pet look");
  assert.equal(await spotKey(page), "Step 1 of 5");
  await assertSpot(page, "#pet-character-options", "pet look");
  // Focus starts on the bubble title; Tab stays between the area and the bubble.
  assert.equal(await page.evaluate(() => document.activeElement?.id), "ob-spot-title");
  for (let i = 0; i < 6; i++) {
    await page.keyboard.press("Tab");
    await delay(30);
    const inside = await page.evaluate(() => {
      const active = document.activeElement;
      const ring = document.querySelector(".ob-spot-ring").getBoundingClientRect();
      if (active?.closest(".ob-spot-bubble")) return true;
      const rect = active?.getBoundingClientRect();
      return Boolean(rect && rect.left >= ring.left - 1 && rect.right <= ring.right + 1 && rect.top >= ring.top - 1 && rect.bottom <= ring.bottom + 1) || active?.closest(".onboarding-return-bar") !== null ? true : active?.outerHTML.slice(0, 80);
    });
    assert.equal(inside, true, `Tab left the spotlight: ${inside}`);
  }
  // Text never animates; the edge breathes unless motion is reduced.
  assert.notEqual(await page.locator(".ob-spot-ring").evaluate(ring => getComputedStyle(ring).animationName), "none");
  await next(page);
  await waitStep(page, "Name", "pet identity");
  await assertSpot(page, "#pet-first-identity", "pet identity");
  await page.locator("#pet-first-name").fill("Mochi");
  await page.locator("#pet-first-personality").fill("quiet");
  await next(page);
  await waitStep(page, "model", "pet model");
  await assertSpot(page, "#pet-model-source-host", "pet model");
  // The model the guide's first step chose is brought in.
  assert.equal(await page.locator("#pet-model-source").inputValue(), "provider");
  assert.equal(await page.locator("#pet-model-model").inputValue(), providerModel.id);
  await next(page);
  await waitStep(page, "Enable it yourself", "pet enable");
  assert.equal(await bubble(page).getByRole("button", {name: "Next", exact: true}).count(), 0, "the owner turns the pet on, not Next");
  assert.match(await bubble(page).innerText(), /permission/i);
  assert.match(await bubble(page).innerText(), /background/i);
  assert.match(await bubble(page).innerText(), /quota|usage|cost/i);
  assert.equal(await page.locator("#pet-enabled").isChecked(), false, "the guide must not turn the pet on");
  await page.locator("#pet-enabled").check();
  await waitStep(page, "wake", "pet wake");
  await assertSpot(page, "#pet-first-wake-button", "pet wake");
  // A failed wake stays here, says why and can be tried again.
  mock.wakeFailures = 1;
  await page.locator("#pet-first-wake-button").click();
  await page.locator('#pet-first-wake[data-state="failed"]').waitFor();
  await page.locator(".ob-spot-status").waitFor();
  assert.match(await page.locator("#pet-first-wake-status").textContent(), /not reachable/);
  assert.equal(mock.pet.activated, false);
  // Slow the retry down: one click while it runs sends one request.
  mock.wakeDelay = 600;
  await page.locator("#pet-first-wake-button").click();
  await page.locator("#pet-first-wake-button").click({force: true}).catch(() => {});
  await page.locator('#pet-first-wake[data-state="done"]').waitFor();
  mock.wakeDelay = 0;
  assert.equal(mock.petPosts.length, 2, "one request per wake attempt");
  // The wake saves the settings first (still off), then wakes with exactly
  // the fields the server's decoder accepts.
  assert.equal(mock.petPuts.at(-1).enabled, false);
  assert.equal(mock.petPuts.at(-1).pet_model_source, "provider");
  assert.deepEqual(Object.keys(mock.petPosts.at(-1)).sort(),
    ["account_mode", "agy_account_id", "backend", "claude_account_id", "codex_account_id", "model_id", "model_source", "name", "personality", "wire_model"]);
  assert.deepEqual([mock.petPosts.at(-1).name, mock.petPosts.at(-1).personality, mock.petPosts.at(-1).model_id], ["Mochi", "quiet", providerModel.id]);
  // Awake: no mask, still on the settings page, the intro is reported as
  // being written (no made-up text), and the bar leads back to step 3.
  await page.locator(".ob-spot").waitFor({state: "detached"});
  assert.equal(await page.locator(".pet-settings-page #pet-first-intro").isVisible(), true, "left the pet settings page");
  const intro = page.locator("#pet-first-intro .pet-first-intro-bubble");
  assert.equal(await intro.getAttribute("data-intro-state"), "pending");
  assert.match(await intro.innerText(), /Writing its introduction/);
  await page.locator("#pet-first-intro .pet-first-where").getByText(/bottom right/).waitFor();
  assert.equal(await page.locator("#pet-first-wake-button").isVisible(), false, "no second wake button");
  assert.equal(await page.locator("#pet-settings-save").count(), 1, "daily save stays");
  Object.assign(mock.pet, {introStatus: "done", intro: "Hi, I'm Mochi. I keep an eye on your tasks."});
  await page.locator('#pet-first-intro [data-intro-state="done"]').getByText("Hi, I'm Mochi. I keep an eye on your tasks.").waitFor({timeout: 6000});
  const bar = page.locator(".onboarding-return-bar");
  await bar.getByRole("button", {name: "Return to setup and create the first task"}).waitFor();
  await delay(300);
  assert.equal(await page.locator("dialog.onboarding-dialog[open]").count(), 0, "the guide does not jump to step 3 by itself");

  // 3. Step 3 without a project: the task entry is disabled with a reason.
  await bar.getByRole("button", {name: "Return to setup and create the first task"}).click();
  await dialog.waitFor();
  assert.equal(await dialog.locator('[aria-current="step"]').getAttribute("data-onboarding-step"), "2");
  assert.equal(await dialog.locator(".onboarding-progress li").nth(1).evaluate(item => item.classList.contains("done")), true);
  assert.equal(await dialog.locator("#onboarding-tasks").isDisabled(), true);
  assert.equal(await dialog.locator("#onboarding-tasks").getAttribute("aria-describedby"), "onboarding-tasks-reason");
  await dialog.locator("#onboarding-tasks-reason").getByText(/project and a usable workspace/).waitFor();
  assert.equal(await dialog.locator('[data-onboarding-step="3"]').isDisabled(), true, "step 4 reachable without a first task");
  // Forcing the click changes nothing either.
  await dialog.locator('[data-onboarding-step="3"]').evaluate(button => { button.disabled = false; button.click(); button.disabled = true; });
  assert.equal(await dialog.locator('[aria-current="step"]').getAttribute("data-onboarding-step"), "2", "step 4 reached without a first task");
  await dialog.locator("#onboarding-projects").click();
  await page.waitForFunction(() => !document.querySelector("dialog.onboarding-dialog")?.open);

  // 4. The project walk, one area at a time.
  await waitStep(page, "Create a project", "project new");
  await assertSpot(page, '[data-dialog="project"]', "project new");
  await page.locator('[data-dialog="project"]').first().click();
  await waitStep(page, "Name the project", "project name");
  // Inside the modal dialog the spotlight lives in the dialog.
  assert.equal(await page.locator("#project-dialog .ob-spot").count(), 1);
  await page.locator("#project-name").fill("Docs site");
  await next(page);
  await waitStep(page, "type", "project type");
  await next(page);
  await waitStep(page, "Create the project", "project create");
  await page.locator("#project-dialog .dialog-actions .primary").click();
  await waitStep(page, "Open the project", "project enter");
  assert.equal(mock.projectPosts.length, 1);
  assert.equal(mock.projectPosts[0].name, "Docs site");
  await page.locator('.project-row[data-project="project_1"]').click();
  await waitStep(page, "Add a workspace", "workspace add");
  await page.locator('[data-dialog="workspace"]').first().click();
  await waitStep(page, "Choose where it runs", "workspace where");
  assert.match(await bubble(page).innerText(), /WSL/);
  assert.match(await bubble(page).innerText(), /SSH/);
  await next(page);
  await waitStep(page, "Enter the folder", "workspace path");
  await page.locator("#ws-root-path").fill("/home/owner/docs");
  await next(page);
  await waitStep(page, "Save the workspace", "workspace save");
  await page.locator("#workspace-dialog .dialog-actions .primary").click();
  await page.locator(".ob-spot").waitFor({state: "detached"});
  assert.equal(mock.workspacePosts.length, 1);
  await bar.getByText(/Docs site/).waitFor();

  // 5. Back in step 3: ready, only the Tasks page is offered.
  await bar.getByRole("button", {name: "Return to setup"}).click();
  await dialog.waitFor();
  await dialog.locator("#onboarding-workspace-ready").getByText(/Docs site/).waitFor();
  assert.equal(await dialog.locator("#onboarding-projects").count(), 0, "Go to Projects is gone once ready");
  assert.equal(await dialog.locator("#onboarding-tasks").isEnabled(), true);
  assert.deepEqual(await dialog.locator(".onboarding-body button.primary").allTextContents(), [await dialog.locator("#onboarding-tasks").textContent()]);
  await dialog.locator("#onboarding-tasks").click();
  await page.waitForFunction(() => !document.querySelector("dialog.onboarding-dialog")?.open);

  // 6. The task walk: Create Task → where (preselected) → runtime → content → create.
  await waitStep(page, "Create a task", "task new");
  await page.locator('[data-dialog="task"]').first().click();
  await waitStep(page, "Choose the project and workspace", "task where");
  assert.equal(await page.locator("#task-project").inputValue(), "project_1");
  assert.equal(await page.locator("#task-workspace").inputValue(), "workspace_1");
  await next(page);
  await waitStep(page, "Check the model", "task runtime");
  await next(page);
  await waitStep(page, "Say what to do", "task content");
  await bubble(page).getByRole("button", {name: "Fill in an example"}).click();
  assert.match(await page.locator('#task-form textarea[name="request"]').inputValue(), /Do not modify any files/);
  assert.equal(mock.taskPosts.length, 0, "the example never submits");
  await next(page);
  await waitStep(page, "Create it yourself", "task create");
  await page.locator("#task-dialog .dialog-actions .primary").click();

  // 7. The first task's tour, area by area, then back to step 4.
  await page.locator("#message-form").waitFor();
  await waitStep(page, "Conversation", "tour chat");
  assert.equal(mock.taskPosts.length, 1);
  assert.equal(mock.taskPosts[0].workspace_id, "workspace_1");
  const tourTitles = [];
  for (let i = 0; i < 4; i++) {
    tourTitles.push(await page.locator("#ob-spot-title").textContent());
    await next(page);
    await page.waitForFunction(previous => document.querySelector("#ob-spot-title")?.textContent !== previous, tourTitles.at(-1));
  }
  tourTitles.push(await page.locator("#ob-spot-title").textContent());
  assert.equal(new Set(tourTitles).size, 5, `five areas: ${tourTitles}`);
  await bubble(page).getByRole("button", {name: "Finish tour"}).click();
  await page.locator(".ob-spot").waitFor({state: "detached"});
  await bar.getByRole("button", {name: "Return to setup"}).click();
  await dialog.locator(".onboarding-summary").waitFor();
  assert.equal(await dialog.locator('[aria-current="step"]').getAttribute("data-onboarding-step"), "3");
  const summary = await dialog.locator(".onboarding-summary").innerText();
  assert.match(summary, /Mochi/);
  assert.match(summary, /Docs site · \S/);
  assert.match(summary, /Get to know this workspace/);
  assert.deepEqual(await dialog.locator(".onboarding-body button.primary, .onboarding-foot button.primary").allTextContents(), ["Finish setup"]);
  await dialog.locator("#onboarding-finish").click();
  assert.equal(mock.dismissedAt, null, "finishing asks first");
  await dialog.locator("#onboarding-finish-confirm").click();
  await page.waitForFunction(() => !document.querySelector("dialog.onboarding-dialog")?.open);
  assert.ok(mock.dismissedAt);
  assert.deepEqual(errors, []);
  await context.close();

  // 8. Hide and resume, reload, and visits that are not the guide's.
  // A project already exists without a workspace: the walk starts at it.
  reset();
  Object.assign(mock.pet, {enabled: true, activated: true, model: true, name: "Mochi", introStatus: "done", intro: "Hello", introTurn: "turn_old"});
  mock.projects.push({id: "project_old", name: "Old project", project_type: "folder", created_at: now(), updated_at: now()});
  mock.petTask = true;
  const resumeContext = await browser.newContext({locale: "en-US", viewport: {width: 1280, height: 860}});
  const resume = await resumeContext.newPage();
  const resumeErrors = [];
  resume.on("pageerror", error => resumeErrors.push(error.message));
  await resume.goto(url);
  const resumeDialog = resume.locator("dialog.onboarding-dialog[open]");
  // Already woken: step 2 shows the pet, no wake button; the pet's task does
  // not count, so the guide is on step 3.
  assert.equal(await resumeDialog.locator('[aria-current="step"]').getAttribute("data-onboarding-step"), "2");
  await resumeDialog.locator('[data-onboarding-step="1"]').click();
  await resumeDialog.locator("#onboarding-pet-summary").getByText("Mochi").waitFor();
  assert.equal(await resumeDialog.locator("#onboarding-pet-go").count(), 0);
  await resumeDialog.locator('[data-onboarding-step="2"]').click();
  await resumeDialog.locator("#onboarding-projects").click();
  await waitStep(resume, "Open the project", "existing project");
  assert.match(await resume.locator(".ob-spot-progress").textContent(), /Step 5 of 9/);
  // Hide: the mask and focus rules go at once, the page takes clicks.
  await bubble(resume).getByRole("button", {name: "Hide for now"}).click();
  await resume.locator(".ob-spot").waitFor({state: "detached"});
  const resumeBar = resume.locator(".onboarding-return-bar");
  await resumeBar.getByRole("button", {name: "Resume guide"}).waitFor();
  await resume.locator('[data-dialog="project"]').first().click();
  await resume.locator("#project-dialog[open]").waitFor();
  await delay(200);
  assert.equal(await resume.locator(".ob-spot").count(), 0, "a hidden walk came back by itself");
  await resume.keyboard.press("Escape");
  await resume.locator("#project-dialog[open]").waitFor({state: "detached"});
  // Hidden stays hidden over a reload; Resume brings it back.
  await resume.reload();
  await resumeBar.getByRole("button", {name: "Resume guide"}).waitFor();
  await delay(300);
  assert.equal(await resume.locator(".ob-spot").count(), 0);
  await resumeBar.getByRole("button", {name: "Resume guide"}).click();
  await waitStep(resume, "Open the project", "resumed");
  // Escape in the bubble hides it as well.
  await bubble(resume).getByRole("button", {name: "Hide for now"}).focus();
  await resume.keyboard.press("Escape");
  await resume.locator(".ob-spot").waitFor({state: "detached"});
  await resumeBar.getByRole("button", {name: "Resume guide"}).click();
  await waitStep(resume, "Open the project", "resumed again");
  // A walk under way survives a reload, re-reading the real state.
  const reads = mock.onboardingReads;
  await resume.reload();
  await waitStep(resume, "Open the project", "after reload");
  assert.ok(mock.onboardingReads > reads);
  // Leaving the page takes the mask away; the bar leads back.
  await resume.evaluate(() => { location.hash = "#models"; });
  await resume.locator(".ob-spot").waitFor({state: "detached"});
  await resumeBar.getByRole("button", {name: "Back to Projects"}).click();
  await waitStep(resume, "Open the project", "back on projects");
  // A second tab is an ordinary visit: no spotlight there.
  const other = await resumeContext.newPage();
  await other.goto(`${url}/#projects`);
  await other.locator('[data-dialog="project"]').first().waitFor();
  await delay(500);
  assert.equal(await other.locator(".ob-spot").count(), 0, "another tab was taken over");
  await other.close();
  // A missing target: the bubble says so in the middle, nothing is dimmed.
  await resume.locator('.project-row[data-project="project_old"]').evaluate(row => row.remove());
  await resume.locator(".ob-spot.ob-spot-missing").waitFor();
  assert.equal(await resume.locator(".ob-spot-shade").evaluate(shade => getComputedStyle(shade).display), "none");
  assert.deepEqual(resumeErrors, []);
  await resumeContext.close();

  // 9. A phone with reduced motion: the bubble fits the screen, keeps clear
  // of the area, and nothing breathes.
  reset();
  Object.assign(mock.pet, {enabled: true, activated: true, model: true, name: "Mochi"});
  const phoneContext = await browser.newContext({locale: "en-US", viewport: {width: 390, height: 780}, reducedMotion: "reduce"});
  const phone = await phoneContext.newPage();
  await phone.goto(url);
  const phoneDialog = phone.locator("dialog.onboarding-dialog[open]");
  await phoneDialog.locator("#onboarding-projects").click();
  await waitStep(phone, "Create a project", "phone project new");
  await assertSpot(phone, '[data-dialog="project"]', "phone project new");
  assert.equal(await phone.locator(".ob-spot-ring").evaluate(ring => getComputedStyle(ring).animationName), "none");
  await phone.locator('[data-dialog="project"]').first().click();
  await waitStep(phone, "Name the project", "phone project name");
  const fits = await spotGeometry(phone, "#project-name");
  assert.ok(fits.insideScreen && !fits.overBubble, `phone dialog bubble ${JSON.stringify(fits)}`);
  await phoneContext.close();

  // 9b. Interface scale 150% (CSS zoom): the hole still sits on the area.
  reset({scale: "150"});
  Object.assign(mock.pet, {enabled: true, activated: true, model: true, name: "Mochi"});
  const zoomContext = await browser.newContext({locale: "en-US", viewport: {width: 1600, height: 1000}});
  const zoom = await zoomContext.newPage();
  await zoom.goto(url);
  await zoom.locator("dialog.onboarding-dialog[open] #onboarding-projects").click();
  await waitStep(zoom, "Create a project", "zoomed project new");
  assert.equal(await zoom.evaluate(() => getComputedStyle(document.documentElement).getPropertyValue("--ui-scale").trim()), "1.5");
  await assertSpot(zoom, '[data-dialog="project"]', "zoomed project new");
  await zoom.locator('[data-dialog="project"]').first().click();
  await waitStep(zoom, "Name the project", "zoomed project name");
  await assertSpot(zoom, "#project-name", "zoomed project name");
  await zoomContext.close();

  // 10. Everything already done: an existing task means no second creation.
  reset();
  Object.assign(mock.pet, {enabled: true, activated: true, model: true, name: "Mochi"});
  mock.projects.push({id: "project_a", name: "Alpha", project_type: "git", created_at: now(), updated_at: now()});
  mock.workspaces.push({id: "workspace_a", project_id: "project_a", name: "Main", root_path: "/srv/a", transport: "native", locality: "local", health: "ready", created_at: now()});
  mock.tasks.push({id: "task_a", code: "task-001", project_id: "project_a", workspace_id: "workspace_a", title: "Look around", status: "waiting_user", created_at: now(), updated_at: now()});
  const doneContext = await browser.newContext({locale: "zh-CN", viewport: {width: 1280, height: 860}});
  mock.language = "zh-CN";
  const donePage = await doneContext.newPage();
  await donePage.goto(url);
  await donePage.locator(".command-palette-trigger").waitFor();
  await donePage.keyboard.press("Control+k");
  await donePage.locator("#command-palette-input").fill("setup");
  await donePage.locator("#command-palette-input").press("Enter");
  const doneDialog = donePage.locator("dialog.onboarding-dialog[open]");
  await doneDialog.locator(".onboarding-summary").waitFor();
  assert.equal(await doneDialog.locator('[aria-current="step"]').getAttribute("data-onboarding-step"), "3");
  await doneDialog.locator('[data-onboarding-step="2"]').click();
  await doneDialog.locator("#onboarding-task-created").waitFor();
  assert.equal(await doneDialog.locator("#onboarding-projects").count(), 0);
  await doneContext.close();

  // 11. A phone in Chinese: the pet walk keeps the bubble off each area,
  // and an introduction that fails is said as it is, with no made-up text.
  reset({language: "zh-CN"});
  const zhContext = await browser.newContext({locale: "zh-CN", viewport: {width: 390, height: 780}});
  const zh = await zhContext.newPage();
  const zhErrors = [];
  zh.on("pageerror", error => zhErrors.push(error.message));
  await zh.goto(url);
  await zh.locator("dialog.onboarding-dialog[open] #onboarding-pet-go").click();
  await waitStep(zh, "形象", "zh pet look");
  await assertSpot(zh, "#pet-character-options", "zh pet look");
  await next(zh, "下一步");
  await waitStep(zh, "名字", "zh pet identity");
  await assertSpot(zh, "#pet-first-identity", "zh pet identity");
  await next(zh, "下一步");
  await waitStep(zh, "模型", "zh pet model");
  await assertSpot(zh, "#pet-model-source-host", "zh pet model");
  await next(zh, "下一步");
  await waitStep(zh, "启用", "zh pet enable");
  await zh.locator("#pet-enabled").check();
  await waitStep(zh, "唤醒", "zh pet wake");
  await assertSpot(zh, "#pet-first-wake-button", "zh pet wake");
  await zh.locator("#pet-first-wake-button").click();
  await zh.locator('#pet-first-wake[data-state="done"]').waitFor();
  // The name was left empty: the pet names itself.
  assert.equal(mock.petPosts.at(-1).name, "");
  Object.assign(mock.pet, {introStatus: "failed", introError: "model quota exhausted"});
  const failed = zh.locator('#pet-first-intro [data-intro-state="failed"]');
  await failed.waitFor({timeout: 6000});
  assert.match(await failed.innerText(), /这次自我介绍没有生成成功：model quota exhausted/);
  await zh.locator(".onboarding-return-bar").getByRole("button", {name: "返回首装引导，创建首个任务"}).waitFor();
  assert.deepEqual(zhErrors, []);
  await zhContext.close();

  console.log("Onboarding walks passed (pet settings spotlight with wake failure/retry/single request, real intro bubble, return to step 3, disabled task entry and no step-4 bypass, project→workspace walk inside modal dialogs, task walk with preselect and example, five-area tour, step 4 summary and confirm, existing project jumps to the missing part, hide/Escape/resume/reload, page leave and return, second tab untouched, missing target, phone + reduced motion, 150% interface scale, already-complete guide, Chinese phone pet walk with an empty name and a failed introduction)");
} finally {
  await browser.close();
  await new Promise(done => server.close(done));
}
