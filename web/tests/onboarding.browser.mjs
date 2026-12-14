import assert from "node:assert/strict";
import {readFile} from "node:fs/promises";
import {createServer} from "node:http";
import {resolve} from "node:path";
import {setTimeout as delay} from "node:timers/promises";
import {pathToFileURL} from "node:url";

// The setup guide (task-1099, reworked in task-1102 and task-1106): a
// centered four-step dialog that hides behind a context bar at the top of the
// page instead of closing for good, sends the owner to the real pet settings,
// Projects and Tasks pages (the spotlight walks there are covered in depth by
// onboarding_walk.browser.mjs), tours the first Task and asks before finishing. A fake server
// stands in for the onboarding API so the test can install a CLI, sign in,
// add a workspace and create the first task between two reads.
const root = resolve(import.meta.dirname, "../..");
const {chromium} = await import(pathToFileURL(process.env.AHA_PLAYWRIGHT_MODULE || resolve(root, ".tools/web-validation/node_modules/playwright/index.mjs")));

const storedProxy = {mode: "external", http_proxy: "http://127.0.0.1:7890", https_proxy: "http://user:secret-pass@10.0.0.2:8443", no_proxy: "localhost,127.0.0.1", managed_refresh_interval_minutes: 1440};
const mock = {
  dismissedAt: null, scale: "", hostOS: "linux", cli: {claude: false, codex: false, agy: false, dsh: false}, codexLogin: false, codexAccount: false,
  proxy: {...storedProxy}, proxyWrites: [], network: {reachable: true, delays: []}, networkChecks: 0,
  pet: {enabled: false, activated: false, name: ""}, petRequests: [], starterGit: false, remoteReady: false, petOnSSH: false,
  workspace: false, task: false, taskRequests: [], refreshReads: 0, slowPlainRead: false, plainInFlight: 0,
  noWorkspace: false, firstTask: false, guideMissesFirstTask: false, language: "en-US", projectsFail: false, projectReads: 0,
};
const workspace = {id: "workspace_starter_test", project_id: "project_starter", name: "Starter Workspace", root_path: "/aha/data/starter-workspaces/workspace_starter_test", transport: "native", locality: "local"};
const remote = {id: "workspace_remote_test", project_id: "project_remote", name: "Build box", root_path: "/home/owner/repo", transport: "ssh", locality: "remote"};
// The first Task as the Tasks page creates it (task-1102): an ordinary Task.
const firstTask = {id: "task_first_test", code: "task-001", project_id: remote.project_id, workspace_id: remote.id, title: "Read the README", status: "waiting_user",
  collaboration_mode: "single", max_agents: 1, original_request: "Summarize README.md", current_goal: "Summarize README.md", task_branch: "",
  runtime_config_snapshot_id: "runtime-1", total_tokens: 0, created_at: new Date().toISOString(), updated_at: new Date().toISOString()};
const task = {id: "task_starter_test", project_id: workspace.project_id, workspace_id: workspace.id, title: "Explore this workspace", status: "active", isolation: "inplace", collaboration_mode: "single", max_agents: 1};

function proxySummary() {
  const value = mock.proxy.https_proxy || mock.proxy.http_proxy;
  let address = "";
  try { const parsed = new URL(value); address = `${parsed.protocol}//${parsed.host}`; } catch {}
  return {mode: mock.proxy.mode, enabled: mock.proxy.mode !== "off", address: mock.proxy.mode === "external" ? address : ""};
}

function onboardingView() {
  const codexReady = mock.cli.codex && mock.codexLogin;
  const workspaceCodex = {key: "workspace:codex", kind: "workspace_login", backend: "codex", model_source: "official", account_mode: "workspace", wire_model: "default", label: "workspace_login",
    ready: codexReady, reason: mock.cli.codex ? (codexReady ? undefined : "login_unknown") : "cli_missing", pet_supported: false, pet_reason: "pet_needs_codex_account"};
  const codexAccount = {key: "codex_account:acc1", kind: "managed_account", backend: "codex", model_source: "official", account_mode: "managed", codex_account_id: "acc1", wire_model: "gpt-5", label: "Work",
    ready: mock.cli.codex, pet_supported: mock.cli.codex};
  const workspaceAgy = {key: "workspace:agy", kind: "workspace_login", backend: "agy", model_source: "agy_native", wire_model: "default", label: "workspace_login", ready: mock.cli.agy, pet_supported: mock.cli.agy || mock.petOnSSH};
  const dshProvider = {key: "provider:model-dsh", kind: "provider", backend: "dsh", model_source: "provider", model_id: "model-dsh", label: "Gateway / dsh-chat", ready: mock.cli.dsh, reason: mock.cli.dsh ? undefined : "cli_missing", pet_supported: mock.cli.dsh};
  const codexSources = mock.codexAccount ? [workspaceCodex, codexAccount] : [workspaceCodex];
  const backends = [
    {id: "claude", name: "Claude Code", cli_installed: mock.cli.claude, workspace_login: "unknown", ready: false,
      sources: [{key: "workspace:claude", kind: "workspace_login", backend: "claude", model_source: "claude_native", wire_model: "default", label: "workspace_login", ready: false, reason: "cli_missing"}]},
    {id: "codex", name: "Codex", cli_installed: mock.cli.codex, cli_version: mock.cli.codex ? "codex-cli 1.2.3" : "", cli_path: mock.cli.codex ? "~/.local/bin/codex" : "",
      workspace_login: mock.codexLogin ? "logged_in" : "unknown", ready: codexSources.some(item => item.ready), sources: codexSources},
    {id: "agy", name: "Antigravity (agy)", cli_installed: mock.cli.agy, workspace_login: mock.cli.agy ? "logged_in" : "unknown", ready: mock.cli.agy, sources: [workspaceAgy]},
    {id: "dsh", name: "DSH", cli_installed: mock.cli.dsh, workspace_login: "unsupported", ready: mock.cli.dsh, sources: [dshProvider]},
  ];
  const sources = backends.flatMap(item => item.sources);
  const ready = sources.filter(item => item.ready);
  const workspaces = mock.noWorkspace ? [] : mock.workspace ? [workspace, remote] : [remote];
  return {
    show_automatically: !mock.dismissedAt && !mock.task && !mock.firstTask, onboarding_dismissed_at: mock.dismissedAt, host_os: mock.hostOS,
    backend_cli: mock.cli, models: [], backends, recommended: codexReady ? workspaceCodex : ready[0],
    recommended_pet: ready.find(item => item.pet_supported),
    proxy: proxySummary(),
    pet: {enabled: mock.pet.enabled, model_configured: mock.pet.enabled, model_available: mock.pet.enabled, activated: mock.pet.activated, name: mock.pet.name, task_id: mock.pet.enabled ? "task_pet" : undefined, model_label: mock.pet.enabled ? "Codex Work" : undefined},
    workspaces,
    projects: [...new Set(workspaces.map(item => item.project_id))].map(id => ({id, name: id === remote.project_id ? remote.name : workspace.name, project_type: "git", workspace_count: 1})),
    // The remote host has its own DSH; the AHA host does not.
    workspace_sources: {[remote.id]: mock.remoteReady ? ["provider:model-dsh"] : [], [workspace.id]: ready.map(item => item.key)},
    workspace_git: {[remote.id]: true, [workspace.id]: mock.starterGit},
    starter_git: mock.starterGit,
    task_id: mock.task ? task.id : undefined, task_workspace_id: mock.task ? workspace.id : undefined, task_status: mock.task ? "active" : undefined,
    first_task_id: mock.task ? task.id : mock.firstTask && !mock.guideMissesFirstTask ? firstTask.id : undefined,
    first_task_title: mock.task ? task.title : mock.firstTask ? firstTask.title : undefined,
    first_task_status: mock.task ? task.status : mock.firstTask ? firstTask.status : undefined,
  };
}

const server = createServer(async (request, response) => {
  const url = new URL(request.url, "http://localhost");
  const {pathname} = url;
  const json = (body, status = 200) => {
    response.writeHead(status, {"Content-Type": "application/json"});
    response.end(JSON.stringify(body));
  };
  const body = async () => {
    let content = "";
    for await (const chunk of request) content += chunk;
    return JSON.parse(content || "{}");
  };
  if (pathname === "/api/v1/auth/status") {
    const authenticated = request.headers.cookie?.includes("onboarding-test=1") || false;
    return json({authenticated, registration_open: !authenticated, username: "owner", csrf_token: authenticated ? "csrf" : ""});
  }
  if (pathname === "/api/v1/auth/register") {
    response.setHeader("Set-Cookie", "onboarding-test=1; Path=/; HttpOnly; SameSite=Lax");
    return json({username: "owner", csrf_token: "csrf"}, 201);
  }
  if (pathname === "/api/v1/settings/general") return json({general: {language: mock.language}});
  if (pathname === "/api/v1/system") return json({system: {}});
  if (pathname === "/api/v1/assistant") return json({assistant: {character: "none", pet_enabled: false}, models: []});
  if (pathname === "/api/v1/projects" && (mock.projectReads++, mock.projectsFail)) return json({ok: false, error: "unavailable"}, 503);
  if (pathname === "/api/v1/projects") return json({projects: [{id: remote.project_id, name: remote.name, project_type: "git"}, ...(mock.workspace ? [{id: workspace.project_id, name: workspace.name, project_type: "folder"}] : [])]});
  if (pathname === "/api/v1/workspaces") return json({workspaces: mock.workspace ? [workspace, remote] : [remote]});
  if (pathname === "/api/v1/tasks") return json({tasks: mock.task ? [task] : mock.firstTask ? [firstTask] : []});
  if (pathname === `/api/v1/tasks/${firstTask.id}` && request.method === "GET") {
    return json({task: firstTask, turns: [], agents: [{agent_id: "main", status: "idle", title: "Main", runtime_config_valid: true, unread_count: 0}], latest_round: null, hardware: [], memory: {current_goal: firstTask.current_goal}});
  }
  if (pathname.startsWith(`/api/v1/tasks/${firstTask.id}/`)) {
    // Just enough of a Task detail page to render it.
    if (pathname.endsWith("/conversation")) return json({conversation: {items: [], has_more: false, next_before: 0, latest_sequence: 0}});
    if (pathname.endsWith("/channel-routes")) return json({ok: true, destinations: [], route: null, contacts: [], members: []});
    if (pathname.endsWith("/agents")) return json({agents: [{agent_id: "main", status: "idle", title: "Main", runtime_config_valid: true, unread_count: 0}]});
    if (pathname.endsWith("/context")) return json({context: {}});
    if (pathname.endsWith("/events")) return json({events: [], cursor: 0});
  }
  if (pathname === "/api/v1/agy-accounts") return json({accounts: [], local_login: null, local_usage: null});
  if (pathname === "/api/v1/settings/proxy") return json({ok: true, proxy: mock.proxy});
  if (pathname === "/api/v1/onboarding/proxy") {
    // Mirrors the server: stored addresses stay unless url is sent.
    assert.equal(request.method, "PUT");
    assert.equal(request.headers["x-csrf-token"], "csrf");
    const payload = await body();
    mock.proxyWrites.push(payload);
    const next = {...mock.proxy, mode: payload.enabled ? "external" : "off"};
    if ("url" in payload) next.http_proxy = next.https_proxy = payload.url;
    if (next.mode === "external" && !next.http_proxy && !next.https_proxy) return json({ok: false, error: "proxy_address_required"}, 400);
    mock.proxy = next;
    return json({ok: true, proxy: proxySummary()});
  }
  if (pathname === "/api/v1/onboarding/network-check") {
    assert.equal(request.headers["x-csrf-token"], "csrf");
    mock.networkChecks++;
    const reachable = mock.network.reachable;
    await delay(mock.network.delays.shift() || 0);
    return json({ok: true, reachable, proxy_enabled: mock.proxy.mode !== "off"});
  }
  if (pathname === "/api/v1/onboarding") {
    if (url.searchParams.get("refresh") === "1") mock.refreshReads++;
    // A slow plain read answers with the state from when it started.
    const view = onboardingView();
    if (mock.slowPlainRead && url.searchParams.get("refresh") !== "1") {
      mock.plainInFlight++;
      await delay(1500);
      mock.plainInFlight--;
    }
    return json(view);
  }
  if (pathname === "/api/v1/onboarding/dismiss") {
    assert.equal(request.headers["x-csrf-token"], "csrf");
    mock.dismissedAt ||= new Date().toISOString();
    return json({ok: true});
  }
  if (pathname === "/api/v1/onboarding/pet" && request.method === "GET") return json({ok: true, pet: onboardingView().pet});
  if (pathname === "/api/v1/onboarding/pet") {
    const payload = await body();
    mock.petRequests.push(payload);
    mock.pet = {enabled: true, activated: true, name: payload.name};
    return json({ok: true, pet: onboardingView().pet});
  }
  if (pathname === "/api/v1/onboarding/workspace") {
    assert.equal(request.headers["x-csrf-token"], "csrf");
    const payload = await body();
    if (payload.root_path) return json({ok: false, error: "onboarding_directory_unavailable", reason: "missing"}, 400);
    mock.workspace = true;
    return json({workspace});
  }
  if (pathname === "/api/v1/onboarding/task") {
    const payload = await body();
    mock.taskRequests.push(payload);
    await delay(300);
    mock.task = true;
    return json({task});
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
    response.end();
  }
});
await new Promise(done => server.listen(0, "127.0.0.1", done));
const url = `http://127.0.0.1:${server.address().port}`;
const browser = await chromium.launch({executablePath: process.env.AHA_BROWSER_EXECUTABLE, args: ["--no-sandbox"]});

// Opening the guide on purpose: Ctrl+K, "open setup".
async function openFromPalette(page) {
  await page.keyboard.press("Control+k");
  await page.locator("#command-palette-input").fill("open setup");
  await page.locator("#command-palette-input").press("Enter");
  await page.locator("dialog.onboarding-dialog[open]").waitFor();
}

async function geometry(page) {
  return page.locator("dialog.onboarding-dialog").evaluate(dialog => {
    const rect = dialog.getBoundingClientRect();
    const zoom = Number(getComputedStyle(document.documentElement).zoom) || 1;
    return {left: rect.left, right: rect.right, top: rect.top, bottom: rect.bottom, width: rect.width,
      viewportWidth: document.documentElement.clientWidth, viewportHeight: document.documentElement.clientHeight,
      zoom, scale: getComputedStyle(document.documentElement).getPropertyValue("--ui-scale").trim(),
      overflow: dialog.scrollWidth > dialog.clientWidth + 1};
  });
}

function assertCentered(box, label) {
  assert.ok(box.left >= 0 && box.top >= 0 && box.right <= box.viewportWidth + 1 && box.bottom <= box.viewportHeight + 1, `${label}: dialog leaves the viewport ${JSON.stringify(box)}`);
  assert.ok(Math.abs(box.left - (box.viewportWidth - box.right)) <= 2, `${label}: dialog is not horizontally centered ${JSON.stringify(box)}`);
  assert.ok(Math.abs(box.top - (box.viewportHeight - box.bottom)) <= 2, `${label}: dialog is not vertically centered ${JSON.stringify(box)}`);
  assert.equal(box.overflow, false, `${label}: dialog content overflows horizontally`);
}

try {
  const context = await browser.newContext({locale: "en-US", viewport: {width: 1280, height: 860}});
  await context.grantPermissions(["clipboard-read", "clipboard-write"], {origin: url});
  const page = await context.newPage();
  const pageErrors = [];
  page.on("pageerror", error => pageErrors.push(error.message));
  await page.goto(url);
  await page.locator("#auth-form").waitFor();
  assert.equal(await page.locator("dialog.onboarding-dialog[open]").count(), 0);
  await page.locator('[name="setup_token"]').fill("test-setup-token");
  await page.locator('[name="password"]').fill("test-owner-password");
  await page.locator('[name="password"]').press("Enter");

  // 1. A fresh install opens the centered dialog by itself.
  const dialog = page.locator("dialog.onboarding-dialog[open]");
  await dialog.waitFor();
  await dialog.locator(".onboarding-backend").first().waitFor();
  let box = await geometry(page);
  assertCentered(box, "desktop");
  assert.ok(box.width >= 700 && box.width <= 722, `desktop dialog width ${box.width}`);
  assert.equal(await dialog.evaluate(element => element.matches(":modal")), true);
  assert.equal(await dialog.locator(".onboarding-progress li").count(), 4);
  assert.equal(await dialog.locator('[aria-current="step"]').getAttribute("data-onboarding-step"), "0");
  assert.deepEqual(await dialog.locator(".onboarding-backend strong").allTextContents(), ["Claude Code", "Codex", "Antigravity (agy)", "DSH"]);
  await dialog.getByText(/Nothing is ready yet/).waitFor();
  assert.equal(await dialog.locator("#onboarding-next").isDisabled(), true);
  assert.doesNotMatch(await dialog.innerText(), /\p{Script=Han}/u);
  // Only the SSH box has a CLI (DSH there): the guide may still continue.
  mock.remoteReady = true;
  await dialog.locator("#onboarding-recheck").click();
  await dialog.locator("#onboarding-remote-ready").getByText(/a WSL\/SSH workspace can run a CLI/).waitFor();
  assert.equal(await dialog.locator("#onboarding-next").isEnabled(), true, "a remote-only source unlocks Next");
  assert.equal(await dialog.locator('[data-onboarding-step="2"]').isEnabled(), true);
  assert.equal(await dialog.getByText(/Nothing is ready yet/).count(), 0);

  // 2. The network check runs on its own. With the proxy on, the proxy area
  // is open and says a domestic provider needs no proxy.
  const networkStatus = dialog.locator("#onboarding-network-status");
  await networkStatus.getByText("The proxy is on. Check result: overseas model services are reachable").waitFor();
  assert.ok(mock.networkChecks >= 1);
  await dialog.locator("#onboarding-proxy-form").waitFor();
  await dialog.locator("#onboarding-network-domestic").getByText(/providers in mainland China/).waitFor();
  assert.equal(await dialog.locator("#onboarding-proxy-url").inputValue(), "http://10.0.0.2:8443");
  assert.doesNotMatch(await dialog.innerHTML(), /secret-pass/);

  // 3. Saving without touching the address keeps both stored proxies (they
  // differ, one has credentials); only the switch changes.
  let checks = mock.networkChecks;
  let refreshes = mock.refreshReads;
  await dialog.locator("#onboarding-proxy-enabled").uncheck();
  await dialog.locator("#onboarding-proxy-save").click();
  await dialog.locator("#onboarding-proxy-status").getByText("Off, connecting directly").waitFor();
  assert.deepEqual(mock.proxyWrites.at(-1), {enabled: false});
  assert.deepEqual([mock.proxy.mode, mock.proxy.http_proxy, mock.proxy.https_proxy, mock.proxy.no_proxy], ["off", storedProxy.http_proxy, storedProxy.https_proxy, storedProxy.no_proxy]);
  assert.ok(mock.refreshReads > refreshes, "saving the proxy rechecks the environment");
  // Direct access works and the proxy is off: the proxy area folds away.
  await networkStatus.getByText("The network works. You can skip the proxy.").waitFor();
  assert.ok(mock.networkChecks > checks, "saving the proxy re-runs the network check");
  await dialog.locator("#onboarding-proxy-form").waitFor({state: "detached"});
  assert.equal(await dialog.locator("#onboarding-network-domestic").count(), 0);
  await dialog.locator("#onboarding-proxy-toggle").click();
  await dialog.locator("#onboarding-proxy-enabled").check();
  await dialog.locator("#onboarding-proxy-save").click();
  await dialog.locator("#onboarding-proxy-status").getByText("On · http://10.0.0.2:8443").waitFor();
  assert.deepEqual(mock.proxyWrites.at(-1), {enabled: true});
  assert.deepEqual([mock.proxy.mode, mock.proxy.http_proxy, mock.proxy.https_proxy], ["external", storedProxy.http_proxy, storedProxy.https_proxy]);
  // An address the owner types replaces both.
  await dialog.locator("#onboarding-proxy-url").fill("http://127.0.0.1:7897");
  await dialog.locator("#onboarding-proxy-save").click();
  await dialog.locator("#onboarding-proxy-status").getByText("On · http://127.0.0.1:7897").waitFor();
  assert.deepEqual(mock.proxyWrites.at(-1), {enabled: true, url: "http://127.0.0.1:7897"});
  assert.deepEqual([mock.proxy.http_proxy, mock.proxy.https_proxy, mock.proxy.no_proxy], ["http://127.0.0.1:7897", "http://127.0.0.1:7897", storedProxy.no_proxy]);
  await dialog.getByText("Proxy saved and status rechecked.").waitFor();
  // Clearing it is explicit too: on, the server asks for an address; off, it clears.
  await dialog.locator("#onboarding-proxy-url").fill("");
  await dialog.locator("#onboarding-proxy-save").click();
  await dialog.getByText("Enter a proxy address to turn the proxy on.").waitFor();
  assert.deepEqual(mock.proxyWrites.at(-1), {enabled: true, url: ""});
  await dialog.locator("#onboarding-proxy-enabled").uncheck();
  await dialog.locator("#onboarding-proxy-save").click();
  await dialog.locator("#onboarding-proxy-status").getByText("Off, connecting directly").waitFor();
  assert.deepEqual(mock.proxyWrites.at(-1), {enabled: false, url: ""});
  assert.deepEqual([mock.proxy.mode, mock.proxy.http_proxy, mock.proxy.https_proxy], ["off", "", ""]);

  // 4. Network checks answer out of order: only the newest counts. A slow
  // check that saw the network down must not override a newer good one.
  await networkStatus.getByText("The network works. You can skip the proxy.").waitFor();
  mock.network = {reachable: false, delays: [1500]};
  await dialog.locator("#onboarding-network-recheck").click();
  await networkStatus.getByText(/Checking whether/).waitFor();
  while (mock.network.delays.length) await delay(20);
  mock.network = {reachable: true, delays: []};
  await dialog.locator("#onboarding-proxy-toggle").click();
  await dialog.locator("#onboarding-proxy-save").click();
  await networkStatus.getByText("The network works. You can skip the proxy.").waitFor();
  await delay(1700);
  assert.equal(await networkStatus.textContent(), "The network works. You can skip the proxy.");
  // Down with the proxy off: the proxy area opens with the domestic hint.
  mock.network = {reachable: false, delays: []};
  await dialog.locator("#onboarding-network-recheck").click();
  await networkStatus.getByText(/are unreachable/).waitFor();
  await dialog.locator("#onboarding-proxy-form").waitFor();
  await dialog.locator("#onboarding-network-domestic").waitFor();
  mock.network = {reachable: true, delays: []};

  // 5. Every backend has a copyable install command for the server's OS.
  const expectedInstall = {
    claude: ["curl -fsSL https://claude.ai/install.sh | bash", "npm install -g @anthropic-ai/claude-code"],
    codex: ["npm install -g @openai/codex"],
    agy: ["curl -fsSL https://antigravity.google/cli/install.sh | bash"],
    dsh: ["npm install -g @deepseek-ai/dsh"],
  };
  // A refused clipboard must not claim "Copied", and clears an earlier one.
  const codexInstall = dialog.locator('.onboarding-backend[data-backend="codex"]');
  await codexInstall.locator("summary").click();
  await codexInstall.locator('[data-onboarding-copy="codex"]').click();
  await codexInstall.locator('[data-onboarding-copy="codex"]').getByText("Copied").waitFor();
  await page.evaluate(() => navigator.clipboard.writeText("untouched"));
  // The refusal arrives late (a permission prompt): no "Copied" meanwhile.
  await page.evaluate(() => { navigator.clipboard.writeText = () => new Promise((_, reject) => setTimeout(() => reject(new DOMException("denied", "NotAllowedError")), 800)); });
  await codexInstall.locator('[data-onboarding-copy="codex"]').click();
  for (const wait of [150, 400, 600]) {
    await delay(wait);
    assert.equal(await codexInstall.locator('[data-onboarding-copy="codex"]').textContent(), "Copy", `after ${wait} ms`);
  }
  assert.equal(await page.evaluate(() => navigator.clipboard.readText()), "untouched");
  await page.evaluate(() => { delete navigator.clipboard.writeText; });
  await codexInstall.locator("summary").click();
  for (const [backend, commands] of Object.entries(expectedInstall)) {
    const row = dialog.locator(`.onboarding-backend[data-backend="${backend}"]`);
    await row.locator("summary").click();
    assert.deepEqual(await row.locator("code").allTextContents(), commands, backend);
    for (const [index, command] of commands.entries()) {
      const key = index ? `${backend}:alt` : backend;
      await row.locator(`[data-onboarding-copy="${key}"]`).click();
      await row.locator(`[data-onboarding-copy="${key}"]`).getByText("Copied").waitFor();
      assert.equal(await page.evaluate(() => navigator.clipboard.readText()), command, `${backend} command ${index}`);
    }
    assert.match(await row.locator("a").getAttribute("href"), /^https:\/\//, `${backend} keeps its docs link`);
  }

  // 6. A CLI installed (and signed in) while AHA2 runs shows up on Recheck,
  // even if an older plain read answers after it.
  const codexRow = dialog.locator('.onboarding-backend[data-backend="codex"]');
  mock.slowPlainRead = true;
  await page.evaluate(() => document.dispatchEvent(new Event("visibilitychange")));
  while (!mock.plainInFlight) await delay(20);
  mock.cli.codex = mock.codexLogin = mock.cli.agy = true;
  refreshes = mock.refreshReads;
  await dialog.locator("#onboarding-recheck").click();
  await codexRow.getByText("CLI installed · codex-cli 1.2.3").waitFor();
  assert.ok(mock.refreshReads > refreshes, "Recheck asks the server to re-detect");
  while (mock.plainInFlight) await delay(20);
  await delay(200);
  mock.slowPlainRead = false;
  assert.equal(await codexRow.getByText("CLI installed · codex-cli 1.2.3").count(), 1, "a stale read put the CLI back to missing");
  assert.equal(await dialog.locator("#onboarding-source option:checked").textContent(), "Codex · Host sign-in");
  assert.equal(await dialog.locator("#onboarding-next").isEnabled(), true);
  assert.equal(await codexRow.evaluate(element => element.classList.contains("ready")), true);

  // 7. Step two only explains and leads to the real pet settings (the walk
  // there is onboarding_walk.browser.mjs). A Codex host login runs tasks but
  // not the pet, and the guide says what to do.
  await dialog.locator("#onboarding-next").click();
  assert.equal(await dialog.locator('[aria-current="step"]').getAttribute("data-onboarding-step"), "1");
  await dialog.locator("#onboarding-pet-go").waitFor();
  assert.equal(await dialog.locator("#onboarding-pet-source, #onboarding-pet-wake").count(), 0, "the pet form lives on the settings page now");
  await dialog.locator("#onboarding-pet-codex-hint").getByText(/needs a managed account for official Codex/).waitFor();
  // Importing a Codex account on the Models page parks the guide behind a return bar.
  await dialog.locator("#onboarding-pet-codex-hint button").click();
  await page.waitForFunction(() => !document.querySelector("dialog.onboarding-dialog")?.open);
  await page.locator(".models-page").waitFor();
  const returnBar = page.locator(".onboarding-return-bar");
  await returnBar.waitFor();
  // The bar says how to add a model on this page.
  assert.equal(await returnBar.getAttribute("data-onboarding-page"), "models");
  await returnBar.getByText(/Connect a model here: .*Add provider.*API Base URL and API Key/).waitFor();
  assert.equal(mock.dismissedAt, null, "leaving for the Models page never ends the guide");
  mock.codexAccount = true;
  refreshes = mock.refreshReads;
  await returnBar.getByRole("button", {name: "Return to setup"}).click();
  await dialog.waitFor();
  await page.waitForFunction(() => !document.querySelector(".onboarding-return-bar"));
  assert.ok(mock.refreshReads > refreshes, "returning to the guide rechecks the environment");
  assert.equal(await dialog.locator('[aria-current="step"]').getAttribute("data-onboarding-step"), "1");
  await dialog.locator("#onboarding-pet-go").waitFor();
  await dialog.locator("#onboarding-pet-codex-hint").waitFor({state: "detached"});
  // Woken on the settings page (here: elsewhere); the guide's next read shows
  // it, with no second wake button. Step three starts without any workspace.
  mock.noWorkspace = true;
  mock.pet = {enabled: true, activated: true, name: "Mochi"};
  await dialog.locator('[data-onboarding-step="0"]').click();
  refreshes = mock.refreshReads;
  await dialog.locator("#onboarding-recheck").click();
  while (mock.refreshReads === refreshes) await delay(20);
  await dialog.locator('[data-onboarding-step="1"]').click();
  await dialog.locator("#onboarding-pet-summary").getByText("Mochi").waitFor();
  assert.equal(await dialog.locator("#onboarding-pet-go, #onboarding-pet-wake").count(), 0);
  assert.equal(await dialog.locator(".onboarding-progress li").nth(1).evaluate(element => element.classList.contains("done")), true);

  // A second tab next to one with the guide open is an ordinary visit: no
  // dialog of its own, the page takes clicks. Opened there on purpose, it
  // follows the guide over BroadcastChannel.
  const second = await context.newPage();
  await second.goto(url);
  await second.locator(".command-palette-trigger").waitFor();
  await delay(900);
  assert.equal(await second.locator("dialog.onboarding-dialog[open], .ob-spot").count(), 0, "a second tab opened the guide by itself");
  await openFromPalette(second);

  // 8. Step three shows only the next thing to do. No project or workspace:
  // creating the first task is disabled, with the reason.
  await dialog.locator("#onboarding-next").click();
  assert.equal(await dialog.locator('[aria-current="step"]').getAttribute("data-onboarding-step"), "2");
  await dialog.locator("#onboarding-workspace-empty").getByText(/No project yet/).waitFor();
  assert.equal(await dialog.locator("#onboarding-task-form, #onboarding-create-task, #onboarding-mode-starter").count(), 0, "the black-box task form is gone");
  const projectsButton = dialog.locator("#onboarding-projects");
  assert.equal(await projectsButton.textContent(), "Create a project on the Projects page");
  assert.equal(await projectsButton.evaluate(element => element.classList.contains("primary")), true);
  assert.equal(await dialog.locator("#onboarding-tasks").isDisabled(), true);
  assert.equal(await dialog.locator('[data-onboarding-step="3"]').isDisabled(), true, "step 4 before the first task");
  assert.equal(await dialog.locator("#onboarding-next, #onboarding-skip").count(), 0, "the first task cannot be skipped");
  await projectsButton.click();
  await page.waitForFunction(() => !document.querySelector("dialog.onboarding-dialog")?.open);
  await page.locator('.onboarding-return-bar[data-onboarding-page="project-active"]').waitFor();
  await page.locator(".ob-spot-bubble #ob-spot-title").getByText("Create a project").waitFor();
  assert.equal(mock.dismissedAt, null);
  // The owner adds a workspace there (onboarding_walk covers the walk), then returns.
  mock.noWorkspace = false;
  await returnBar.getByRole("button", {name: "Return to setup"}).click();
  await dialog.waitFor();
  await dialog.locator("#onboarding-workspace-ready").getByText("Ready: project “Build box” · workspace “Build box”").waitFor();
  assert.equal(await page.locator(".ob-spot").count(), 0, "no spotlight over the guide");
  assert.equal(await dialog.locator('[aria-current="step"]').getAttribute("data-onboarding-step"), "2");
  assert.equal(await dialog.locator("#onboarding-projects").count(), 0, "Go to Projects is gone once ready");
  assert.equal(await dialog.locator("#onboarding-tasks").evaluate(element => element.classList.contains("primary")), true);
  await dialog.locator("#onboarding-tasks").click();
  await page.waitForFunction(() => !document.querySelector("dialog.onboarding-dialog")?.open);
  await page.locator('.onboarding-return-bar[data-onboarding-page="task-active"]').waitFor();
  await page.locator(".ob-spot-bubble #ob-spot-title").getByText("Create a task").waitFor();
  // The first task is made on the Tasks page, not through the guide's API.
  mock.firstTask = true;
  await returnBar.getByRole("button", {name: "Return to setup"}).click();
  await dialog.locator("#onboarding-task-created").getByText("First task created: Read the README").waitFor();
  assert.equal(await dialog.locator(".onboarding-progress li").nth(2).evaluate(element => element.classList.contains("done")), true);
  assert.equal(await dialog.locator("#onboarding-next").textContent(), "Next: Ready");
  assert.equal(mock.taskRequests.length, 0, "step 3 no longer creates tasks itself");

  // 9. Opening the first task keeps the guide and tours it area by area.
  await dialog.locator("#onboarding-open-task").click();
  await page.waitForFunction(() => !document.querySelector("dialog.onboarding-dialog")?.open);
  const taskBar = page.locator('.onboarding-return-bar[data-onboarding-page="tour-active"]');
  await taskBar.waitFor();
  const spotTitle = page.locator(".ob-spot-bubble #ob-spot-title");
  await spotTitle.getByText("Conversation").waitFor();
  assert.equal(await page.locator(".ob-spot-progress").textContent(), "Step 1 of 5");
  assert.equal(mock.dismissedAt, null, "opening the first task must not end the guide");
  // The Task shares the screen with the bar: its composer stays in view.
  const composerFits = target => target.evaluate(() => {
    const composer = document.querySelector("#message-form").getBoundingClientRect();
    const nav = document.querySelector(".bottom-nav");
    const limit = nav && getComputedStyle(nav).display !== "none" ? nav.getBoundingClientRect().top : innerHeight;
    return composer.bottom <= limit + 1 ? true : {composer: composer.bottom, limit};
  });
  assert.equal(await composerFits(page), true, "desktop composer pushed off screen");
  await page.locator(".ob-spot-bubble").getByRole("button", {name: "Skip the tour"}).click();
  await page.locator(".ob-spot").waitFor({state: "detached"});
  assert.equal(await page.evaluate(() => localStorage.getItem("aha2.onboarding.tour-seen")), "1");
  // Back from the first task the guide goes on with the last step.
  await page.locator(".onboarding-return-bar").getByRole("button", {name: "Return to setup"}).click();
  await dialog.waitFor();
  await dialog.locator(".onboarding-summary").waitFor();
  assert.equal(await dialog.locator('[aria-current="step"]').getAttribute("data-onboarding-step"), "3");

  // 10. Step four: one primary button, no duplicate "Open first task".
  assert.match(await dialog.locator(".onboarding-summary").innerText(), /Codex · Host sign-in[\s\S]*Mochi[\s\S]*Read the README · Waiting for input/);
  assert.equal(await dialog.locator("#onboarding-open-task, #onboarding-workbench").count(), 0);
  await dialog.locator("#onboarding-summary-task").waitFor();
  await dialog.locator("#onboarding-say-hello").waitFor();
  assert.deepEqual(await dialog.locator(".onboarding-body button.primary, .onboarding-foot button.primary").allTextContents(), ["Finish setup"]);
  assert.equal(await dialog.locator(".onboarding-cards button").count(), 6);
  assert.doesNotMatch(await dialog.innerText(), /\p{Script=Han}/u);
  // An explore card leaves the guide behind the bar, not dismissed.
  await dialog.locator('.onboarding-cards [data-onboarding-go="mail"]').click();
  await page.waitForFunction(() => !document.querySelector("dialog.onboarding-dialog")?.open);
  await page.locator(".onboarding-return-bar").getByText("Setup guide hidden · step 4: Ready. Come back any time.").waitFor();
  assert.equal(mock.dismissedAt, null, "an explore card must not end the guide");
  await returnBar.getByRole("button", {name: "Return to setup"}).click();
  await dialog.waitFor();
  // Escape hides the guide too, and "Hide for now" survives a reload.
  await dialog.locator("#onboarding-park").waitFor();
  await page.keyboard.press("Escape");
  await page.waitForFunction(() => !document.querySelector("dialog.onboarding-dialog")?.open);
  await returnBar.waitFor();
  assert.equal(mock.dismissedAt, null, "Escape must not end the guide");
  await returnBar.getByRole("button", {name: "Return to setup"}).click();
  await dialog.waitFor();
  assert.equal(await dialog.locator("#onboarding-park").textContent(), "Hide for now");
  await dialog.locator("#onboarding-park").click();
  await page.waitForFunction(() => !document.querySelector("dialog.onboarding-dialog")?.open);
  await page.reload();
  await page.locator(".onboarding-return-bar").waitFor();
  await delay(400);
  assert.equal(await page.locator("dialog.onboarding-dialog[open]").count(), 0, "a hidden guide does not pop up again on reload");
  assert.equal(mock.dismissedAt, null);
  await returnBar.getByRole("button", {name: "Return to setup"}).click();
  await dialog.waitFor();
  await dialog.locator('[data-onboarding-step="3"]').click();
  // Finishing asks first and says how to reopen the guide.
  await dialog.locator("#onboarding-finish").click();
  const confirmBody = dialog.locator("#onboarding-confirm-body");
  await confirmBody.waitFor();
  assert.match(await confirmBody.textContent(), /Settings ⚙ at the bottom left → Open setup checklist, or press Ctrl\+K and search for “setup”/);
  assert.equal(await page.evaluate(() => document.activeElement?.id), "onboarding-finish-confirm");
  assert.equal(mock.dismissedAt, null, "the confirmation has not dismissed anything yet");
  await page.keyboard.press("Escape");
  await confirmBody.waitFor({state: "detached"});
  assert.equal(await dialog.isVisible(), true, "Escape backs out of the confirmation only");
  await dialog.locator("#onboarding-finish").click();
  // The first task turns show_automatically off, but the second tab's guide
  // in progress must stay until finished.
  assert.equal(await second.evaluate(() => document.querySelector("dialog.onboarding-dialog")?.open), true, "an open guide survives the first task");
  // The second tab's own polling would also see the dismissal; cut it off so
  // only the BroadcastChannel message can close its dialog.
  const blockSecondGuideReads = route => route.abort();
  await second.route(/\/api\/v1\/onboarding(\?|$)/, blockSecondGuideReads);
  await dialog.locator("#onboarding-finish-confirm").click();
  await page.waitForFunction(() => !document.querySelector("dialog.onboarding-dialog")?.open);
  await second.waitForFunction(() => !document.querySelector("dialog.onboarding-dialog")?.open);
  await second.unroute(/\/api\/v1\/onboarding(\?|$)/, blockSecondGuideReads);
  assert.ok(mock.dismissedAt, "finishing persists the dismissal");
  assert.equal(await page.locator(".onboarding-return-bar").count(), 0, "a finished guide leaves no return bar");

  // 11. A dismissed guide stays closed after a reload, without downloading
  // its stylesheet, and reopens from the palette.
  const guideStyles = [];
  second.on("request", request => { if (new URL(request.url()).pathname === "/onboarding.css") guideStyles.push(request.url()); });
  await second.reload();
  await second.locator(".command-palette-trigger").waitFor();
  await delay(600);
  assert.equal(await second.locator("dialog.onboarding-dialog[open]").count(), 0);
  assert.deepEqual(guideStyles, [], "a finished guide must not load onboarding.css");
  await second.keyboard.press("Control+k");
  await second.locator("#command-palette-input").fill("open setup");
  await second.locator("#command-palette-input").press("Enter");
  await second.locator("dialog.onboarding-dialog[open]").waitFor();
  assert.equal(guideStyles.length, 1, "reopening loads the guide stylesheet");
  // A reopened guide hides behind the bar like any other. That bar belongs
  // to a finished guide: a reload keeps it, and its step (task-1104 review).
  const reopened = second.locator("dialog.onboarding-dialog[open]");
  await reopened.locator('[data-onboarding-step="2"]').click();
  await reopened.locator("#onboarding-task-created").waitFor();
  assert.equal(await reopened.locator("#onboarding-projects, #onboarding-tasks").count(), 0, "an existing first task needs no second one");
  await reopened.locator("#onboarding-park").click();
  await second.waitForFunction(() => !document.querySelector("dialog.onboarding-dialog")?.open);
  await second.locator('.onboarding-return-bar[data-onboarding-page="projects"]').getByText(/Choose New project first/).waitFor();
  await second.reload();
  await second.locator('.onboarding-return-bar[data-onboarding-page="projects"]').getByText(/Choose New project first/).waitFor();
  await second.locator(".onboarding-return-bar").getByRole("button", {name: "Return to setup"}).click();
  await reopened.waitFor();
  assert.equal(await reopened.locator('[aria-current="step"]').getAttribute("data-onboarding-step"), "2", "back to step 3 of the reopened guide");
  await reopened.locator("#onboarding-park").click();
  await second.waitForFunction(() => !document.querySelector("dialog.onboarding-dialog")?.open);
  assert.deepEqual(pageErrors, []);
  await context.close();

  // 12. Interface scale 150%: still centered and inside the viewport. The
  // server runs on Windows here, so install commands switch to PowerShell.
  mock.scale = "150";
  mock.hostOS = "windows";
  mock.cli.claude = mock.cli.agy = false;
  mock.dismissedAt = null;
  mock.task = mock.firstTask = false;
  const scaled = await browser.newContext({locale: "en-US", viewport: {width: 1600, height: 1000}});
  await scaled.addCookies([{name: "onboarding-test", value: "1", url}]);
  const scaledPage = await scaled.newPage();
  await scaledPage.goto(url);
  await scaledPage.locator("dialog.onboarding-dialog[open] .onboarding-body h3").waitFor();
  box = await geometry(scaledPage);
  assert.equal(box.scale, "1.5");
  assertCentered(box, "ui-scale 1.5");
  const scaledDialog = scaledPage.locator("dialog.onboarding-dialog[open]");
  await scaledDialog.locator('[data-onboarding-step="0"]').click();
  for (const [backend, command] of [["claude", "irm https://claude.ai/install.ps1 | iex"], ["agy", "irm https://antigravity.google/cli/install.ps1 | iex"]]) {
    const row = scaledDialog.locator(`.onboarding-backend[data-backend="${backend}"]`);
    await row.locator("summary").click();
    assert.equal(await row.locator("code").first().textContent(), command);
  }
  await scaled.close();

  // 13. A phone gets a full-screen dialog.
  mock.scale = "";
  const phone = await browser.newContext({locale: "en-US", viewport: {width: 390, height: 800}});
  await phone.addCookies([{name: "onboarding-test", value: "1", url}]);
  const phonePage = await phone.newPage();
  await phonePage.goto(url);
  await phonePage.locator("dialog.onboarding-dialog[open] .onboarding-body h3").waitFor();
  box = await geometry(phonePage);
  assert.ok(box.left <= 1 && box.top <= 1 && box.width >= box.viewportWidth - 1, `phone dialog is not full screen: ${JSON.stringify(box)}`);
  assert.equal(box.overflow, false);
  await phone.close();

  // 14. The pet runs on an SSH host that has agy while the AHA host has no
  // CLI at all: the source is not ready for local tasks but pet_supported,
  // so the guide opens on step 2 and hands that source to the pet settings.
  Object.assign(mock, {dismissedAt: null, task: false, firstTask: false, remoteReady: false, codexAccount: false, petOnSSH: true, petRequests: []});
  mock.cli = {claude: false, codex: false, agy: false, dsh: false};
  mock.pet = {enabled: false, activated: false, name: ""};
  const sshPet = await browser.newContext({locale: "en-US", viewport: {width: 1280, height: 860}});
  await sshPet.addCookies([{name: "onboarding-test", value: "1", url}]);
  const sshPage = await sshPet.newPage();
  await sshPage.goto(url);
  const sshDialog = sshPage.locator("dialog.onboarding-dialog[open]");
  await sshDialog.locator("#onboarding-pet-go").waitFor();
  assert.equal(await sshDialog.locator('[aria-current="step"]').getAttribute("data-onboarding-step"), "1");
  await sshDialog.locator('[data-onboarding-step="0"]').click();
  await sshDialog.locator("#onboarding-pet-remote-ready").getByText(/the pet's workspace can run a CLI/).waitFor();
  assert.equal(await sshDialog.locator('.onboarding-backend[data-backend="agy"]').evaluate(element => element.classList.contains("ready")), false);
  await sshDialog.locator("#onboarding-next").click();
  await sshDialog.locator("#onboarding-pet-go").click();
  await sshPage.waitForFunction(() => !document.querySelector("dialog.onboarding-dialog")?.open);
  assert.deepEqual(await sshPage.evaluate(() => JSON.parse(sessionStorage.getItem("aha2.onboarding.pet-source"))),
    {model_source: "agy_native", model_id: "", wire_model: "default", codex_account_id: "", claude_account_id: "", agy_account_id: ""});
  assert.equal(mock.petRequests.length, 0, "the guide never wakes the pet itself");
  await sshPet.close();
  // 15. On a phone, the first task opened straight from the Tasks page,
  // created after the guide's last read: opening it re-reads the guide once,
  // and the bar and the quick tour follow.
  // The Chinese copy this time.
  // The remote host can run DSH again, so its workspace is usable.
  Object.assign(mock, {dismissedAt: null, task: false, firstTask: false, petRequests: [], language: "zh-CN", remoteReady: true});
  mock.pet = {enabled: true, activated: true, name: "Mochi"};
  const fromList = await browser.newContext({locale: "zh-CN", viewport: {width: 390, height: 800}});
  await fromList.addCookies([{name: "onboarding-test", value: "1", url}]);
  const listPage = await fromList.newPage();
  const listErrors = [];
  listPage.on("pageerror", error => listErrors.push(error.message));
  await listPage.goto(url);
  const listDialog = listPage.locator("dialog.onboarding-dialog[open]");
  await listDialog.locator("#onboarding-tasks").waitFor();
  assert.equal(await listDialog.locator('[aria-current="step"]').getAttribute("data-onboarding-step"), "2");
  assert.equal(await listDialog.locator("#onboarding-park").textContent(), "暂时收起");
  await listDialog.locator("#onboarding-tasks").click();
  await listPage.locator('.onboarding-return-bar[data-onboarding-page="task-active"]').getByText(/按高亮创建/).waitFor();
  const listBubble = listPage.locator(".ob-spot-bubble");
  await listBubble.locator("#ob-spot-title").getByText("创建任务").waitFor();
  // The task exists, but the guide has not seen it yet.
  Object.assign(mock, {firstTask: true, guideMissesFirstTask: true});
  await listPage.reload();
  await listBubble.locator("#ob-spot-title").getByText("创建任务").waitFor();
  mock.guideMissesFirstTask = false;
  // Hidden for free use: the task list takes clicks again.
  await listBubble.getByRole("button", {name: "暂时收起"}).click();
  await listPage.locator(".ob-spot").waitFor({state: "detached"});
  await listPage.locator('.onboarding-return-bar[data-onboarding-page="task-paused"]').getByRole("button", {name: "继续引导"}).waitFor();
  // The re-read answers well after the Task page is drawn: its answer alone
  // has to turn this into the first task, with its tour.
  mock.slowPlainRead = true;
  await listPage.locator(`.task-card[data-task="${firstTask.id}"]`).click();
  await listPage.locator("#message-form").waitFor();
  assert.equal(await listPage.locator(".ob-spot").count(), 0, "the guide has not seen the first task yet");
  await listPage.locator('.onboarding-return-bar[data-onboarding-page="tour-active"]').getByText(/首个任务导览中/).waitFor({timeout: 5000});
  mock.slowPlainRead = false;
  await listBubble.locator("#ob-spot-title").getByText("主对话").waitFor();
  assert.equal(await listBubble.getByRole("button", {name: "跳过介绍"}).count(), 1);
  assert.equal(await composerFits(listPage), true, "phone composer hidden behind the bottom navigation");
  // Area by area on a phone: the bubble stays on screen and off the area.
  const titles = [];
  for (let index = 0; index < 5; index++) {
    const title = await listBubble.locator("#ob-spot-title").textContent();
    titles.push(title);
    const layout = await listPage.evaluate(() => {
      const bubble = document.querySelector(".ob-spot-bubble").getBoundingClientRect();
      const ring = document.querySelector(".ob-spot-ring").getBoundingClientRect();
      const missing = document.querySelector(".ob-spot").classList.contains("ob-spot-missing");
      const overlap = !missing && bubble.left < ring.right - 1 && ring.left < bubble.right - 1 && bubble.top < ring.bottom - 1 && ring.top < bubble.bottom - 1;
      const inside = bubble.left >= 0 && bubble.top >= 0 && bubble.right <= innerWidth + 1 && bubble.bottom <= innerHeight + 1;
      return {ok: inside && (!overlap || ring.height > innerHeight * 0.6), inside, overlap, missing, bubble: [bubble.top, bubble.bottom].map(Math.round), ring: [ring.top, ring.bottom].map(Math.round)};
    });
    assert.equal(layout.ok, true, `phone tour ${title}: ${JSON.stringify(layout)}`);
    if (index === 1) {
      // The follow-up step leaves the composer usable.
      const hit = await listPage.evaluate(() => {
        const input = document.querySelector("#message-form textarea").getBoundingClientRect();
        const x = input.left + input.width / 2, y = input.top + Math.min(input.height / 2, 12);
        return {ok: document.elementFromPoint(x, y) === document.querySelector("#message-form textarea"), x, y};
      });
      assert.equal(hit.ok, true, `composer covered during its tour step ${JSON.stringify(hit)}`);
    }
    const last = index === 4;
    await listBubble.getByRole("button", {name: last ? "完成导览" : "下一步", exact: true}).click();
    if (!last) await listPage.waitForFunction(previous => document.querySelector("#ob-spot-title")?.textContent !== previous, title);
  }
  assert.deepEqual(titles, ["主对话", "追问和纠偏", "任务状态与控制", "目标、工作区与改动", "扩展能力"]);
  await listPage.locator(".ob-spot").waitFor({state: "detached"});
  assert.doesNotMatch(await listPage.locator(".onboarding-return-bar").innerText(), /导览中/, "the bar still points at a tour that is gone");
  assert.equal(mock.dismissedAt, null);
  assert.deepEqual(listErrors, []);
  await fromList.close();

  // 16. A reload keeps the parked step (task-1104 review): the pet skipped,
  // the guide leaves step 3 for the Projects page, and after a reload the bar
  // still explains that page and leads back to step 3. A second tab parked in
  // the same unfinished guide misses the first tab's finish; its next load
  // reads the finish and shows no bar.
  Object.assign(mock, {dismissedAt: null, task: false, firstTask: false, petOnSSH: false, codexAccount: true, codexLogin: true, noWorkspace: true, petRequests: [], language: "en-US"});
  mock.cli = {claude: false, codex: true, agy: false, dsh: false};
  mock.pet = {enabled: false, activated: false, name: ""};
  const parkedContext = await browser.newContext({locale: "en-US", viewport: {width: 1280, height: 860}});
  await parkedContext.addCookies([{name: "onboarding-test", value: "1", url}]);
  const parkTo = async target => {
    await target.goto(url);
    const guide = target.locator("dialog.onboarding-dialog[open]");
    // A tab opened after the one that owned the walk went away is offered
    // that walk on the bar instead (task-1106): parked already. Next to a
    // live tab with the guide in hand it shows nothing and is opened on
    // purpose.
    const offer = target.locator('.onboarding-return-bar[data-onboarding-page$="-offer"]');
    await target.locator(".command-palette-trigger").waitFor();
    await guide.locator("#onboarding-pet-go").or(offer).waitFor({timeout: 1500}).catch(() => {});
    if (await offer.count()) return guide;
    if (!await guide.count()) await openFromPalette(target);
    await guide.locator("#onboarding-pet-go").waitFor();
    await guide.locator("#onboarding-skip").click();
    await guide.locator("#onboarding-projects").click();
    await target.locator('.onboarding-return-bar[data-onboarding-page="project-active"]').waitFor();
    return guide;
  };
  const parkedPage = await parkedContext.newPage();
  const parkedDialog = await parkTo(parkedPage);
  await parkedPage.reload();
  await parkedPage.locator('.onboarding-return-bar[data-onboarding-page="project-active"]').waitFor();
  await parkedPage.locator(".ob-spot-bubble #ob-spot-title").getByText("Create a project").waitFor();
  // Two more tabs park the same guide and miss the finish.
  const missing = await parkedContext.newPage();
  await parkTo(missing);
  await missing.goto("about:blank");
  const failing = await parkedContext.newPage();
  await parkTo(failing);
  await failing.goto("about:blank");
  const explicit = await parkedContext.newPage();
  await parkTo(explicit);
  await explicit.goto("about:blank");
  await parkedPage.locator(".onboarding-return-bar").getByRole("button", {name: "Return to setup"}).click();
  await parkedDialog.waitFor();
  assert.equal(await parkedDialog.locator('[aria-current="step"]').getAttribute("data-onboarding-step"), "2", "back to step 3 after the reload");
  // Only a first task opens the last step; then the guide can finish.
  assert.equal(await parkedDialog.locator('[data-onboarding-step="3"]').isDisabled(), true);
  Object.assign(mock, {noWorkspace: false, firstTask: true});
  await parkedDialog.locator('[data-onboarding-step="0"]').click();
  await parkedDialog.locator("#onboarding-recheck").click();
  await parkedDialog.locator('[data-onboarding-step="3"]:not([disabled])').click();
  await parkedDialog.locator("#onboarding-finish").click();
  await parkedDialog.locator("#onboarding-finish-confirm").click();
  await parkedPage.waitForFunction(() => !document.querySelector("dialog.onboarding-dialog")?.open);
  assert.ok(mock.dismissedAt);
  // Holds a tab's plain guide read (GET /api/v1/onboarding) once the tab has
  // really sent it, so the test acts while it is under way and then lets it
  // go, whenever the guide's code happens to load.
  const holdGuideRead = async target => {
    let arrived;
    const sent = new Promise(resolve => { arrived = resolve; });
    const held = [];
    let released = false;
    const hold = route => {
      if (released) return route.continue();
      held.push(route);
      arrived();
    };
    await target.route(/\/api\/v1\/onboarding$/, hold);
    return {
      sent,
      // Answers the held reads (later ones pass straight through), then
      // removes the hold once they are answered.
      release: async () => {
        released = true;
        const answered = Promise.all(held.map(route => target.waitForResponse(response => response.request() === route.request())));
        for (const route of held) await route.continue();
        await answered;
        await target.unroute(/\/api\/v1\/onboarding$/, hold);
      },
    };
  };
  // Its first read is held: the stale bar must not show (and invite a click
  // that reopens a finished guide) while it is under way.
  const missingRead = await holdGuideRead(missing);
  await missing.goto(url);
  await missingRead.sent;
  await missing.locator(".command-palette-trigger").waitFor();
  assert.equal(await missing.locator(".onboarding-return-bar").count(), 0, "a stale bar showed before the first read");
  await missingRead.release();
  // The read reports the guide finished: the stale parking goes, no bar comes.
  await missing.waitForFunction(() => !sessionStorage.getItem("aha2.onboarding.parked"), null, {timeout: 5000});
  assert.equal(await missing.locator(".onboarding-return-bar, dialog.onboarding-dialog[open]").count(), 0, "a guide finished in another tab came back");
  // A first read that fails shows the bar after all; returning through it
  // re-reads, finds the guide finished and closes the dialog again.
  // (Plain reads fail; Return re-detects with ?refresh=1, which goes through.)
  const failPlainReads = route => route.abort();
  await failing.route(/\/api\/v1\/onboarding$/, failPlainReads);
  await failing.goto(url);
  await failing.locator(".onboarding-return-bar").getByRole("button", {name: "Return to setup"}).click();
  await failing.waitForFunction(() => !document.querySelector("dialog.onboarding-dialog")?.open && !document.querySelector(".onboarding-return-bar"), null, {timeout: 5000});
  await failing.unroute(/\/api\/v1\/onboarding$/, failPlainReads);
  // Opening the guide on purpose (palette) while the first read is still
  // under way is not acting on the stale bar: it stays open. The order is
  // fixed: the first read is held, the palette opens the guide, its re-detect
  // (?refresh=1) answers "finished", then the held read answers the same.
  const explicitRead = await holdGuideRead(explicit);
  await explicit.goto(url);
  await explicitRead.sent;
  const recheck = explicit.waitForResponse(response => response.url().endsWith("/api/v1/onboarding?refresh=1"));
  await explicit.keyboard.press("Control+k");
  await explicit.locator("#command-palette-input").fill("open setup");
  await explicit.locator("#command-palette-input").press("Enter");
  await explicit.locator("dialog.onboarding-dialog[open]").waitFor();
  await recheck;
  await explicitRead.release();
  // Both answers are in; the dialog shows the read guide and does not close.
  await explicit.locator("dialog.onboarding-dialog[open] .onboarding-body h3").waitFor();
  const closed = await explicit.waitForFunction(() => !document.querySelector("dialog.onboarding-dialog")?.open, null, {timeout: 1500}).then(() => true, () => false);
  assert.equal(closed, false, "a guide opened from the palette closed by itself");
  await parkedContext.close();

  // 17. Narrow phones in English (task-1104 review): with the return bar and
  // the tour on the first task, the composer stays above the bottom
  // navigation and takes a tap on its tour step.
  for (const [width, height] of [[320, 568], [360, 640], [667, 375], [761, 375]]) {
    // Short screens also get a failed load notice (Projects answers 503): it
    // must keep its own row, with Retry in reach, beside the guide's column.
    const failing503 = height <= 480;
    Object.assign(mock, {dismissedAt: null, task: false, firstTask: true, guideMissesFirstTask: false, slowPlainRead: false, noWorkspace: false, language: "en-US", projectsFail: failing503});
    mock.pet = {enabled: true, activated: true, name: "Mochi"};
    const narrow = await browser.newContext({locale: "en-US", viewport: {width, height}});
    await narrow.addCookies([{name: "onboarding-test", value: "1", url}]);
    // The guide's task walk hidden on the Tasks page (only that walk tours
    // the first task by itself).
    await narrow.addInitScript(() => {
      if (sessionStorage.getItem("aha2.onboarding.parked")) return;
      sessionStorage.setItem("aha2.onboarding.parked", "step:2");
      sessionStorage.setItem("aha2.onboarding.flow", JSON.stringify({flow: "task", paused: true, offer: false, seen: ["task-new"]}));
    });
    const narrowPage = await narrow.newPage();
    await narrowPage.goto(`${url}/#tasks`);
    await narrowPage.locator(`.task-card[data-task="${firstTask.id}"]`).click();
    await narrowPage.locator('.onboarding-return-bar[data-onboarding-page="tour-active"]').waitFor();
    const narrowBubble = narrowPage.locator(".ob-spot-bubble");
    await narrowBubble.locator("#ob-spot-title").getByText("Conversation").waitFor();
    await delay(300);
    if (failing503) {
      const retry = await narrowPage.locator("#retry-view-data").evaluate(button => {
        const rect = button.getBoundingClientRect();
        const x = rect.left + rect.width / 2, y = rect.top + rect.height / 2;
        return {ok: rect.width > 0 && rect.bottom <= innerHeight && document.elementFromPoint(x, y) === button, x, y, hit: document.elementFromPoint(x, y)?.className};
      });
      assert.equal(retry.ok, true, `${width}x${height}: Retry covered ${JSON.stringify(retry)}`);
      mock.projectsFail = false;
      const reads = mock.projectReads;
      await narrowPage.mouse.click(retry.x, retry.y);
      await narrowPage.locator(".resource-error").waitFor({state: "detached"});
      assert.ok(mock.projectReads > reads, "Retry read the projects again");
      await delay(200);
    }
    // The follow-up step: the composer stays above the bottom navigation,
    // takes a tap through the spotlight, and the bubble keeps off it.
    await narrowBubble.getByRole("button", {name: "Next", exact: true}).click();
    await narrowBubble.locator("#ob-spot-title").getByText("Follow up and correct course").waitFor();
    await delay(300);
    const reach = await narrowPage.evaluate(() => {
      const input = document.querySelector("#message-form textarea");
      const rect = input.getBoundingClientRect();
      const nav = document.querySelector(".bottom-nav");
      const limit = nav && getComputedStyle(nav).display !== "none" ? nav.getBoundingClientRect().top : innerHeight;
      const x = rect.left + rect.width / 2, y = rect.top + Math.min(rect.height / 2, 12);
      const hit = document.elementFromPoint(x, y);
      const box = selector => { const r = document.querySelector(selector)?.getBoundingClientRect(); return r ? [Math.round(r.top), Math.round(r.bottom)] : null; };
      // The bar's way back stays in sight without scrolling the bar.
      const back = document.querySelector(".onboarding-return-bar [data-onboarding-return]").getBoundingClientRect();
      const bar = document.querySelector(".onboarding-return-bar").getBoundingClientRect();
      const backVisible = back.top >= bar.top - 1 && back.bottom <= bar.bottom + 1;
      const bubble = document.querySelector(".ob-spot-bubble").getBoundingClientRect();
      const form = document.querySelector("#message-form").getBoundingClientRect();
      const bubbleClear = bubble.bottom <= form.top + 1 || bubble.top >= form.bottom - 1;
      const bubbleInside = bubble.top >= 0 && bubble.bottom <= innerHeight + 1 && bubble.left >= 0 && bubble.right <= innerWidth + 1;
      return {ok: rect.top >= 0 && rect.bottom <= limit + 1 && input === hit && backVisible && bubbleClear && bubbleInside, backVisible, bubbleClear, bubbleInside, x, y,
        input: [Math.round(rect.top), Math.round(rect.bottom)], limit: Math.round(limit), bar: box(".onboarding-return-bar"), bubble: box(".ob-spot-bubble"), screen: box(".task-screen"), hit: hit?.className || hit?.tagName};
    });
    assert.equal(reach.ok, true, `${width}x${height}: composer out of reach ${JSON.stringify(reach)}`);
    await narrowPage.mouse.click(reach.x, reach.y);
    assert.equal(await narrowPage.evaluate(() => document.activeElement === document.querySelector("#message-form textarea")), true, `${width}x${height}: tapping the composer did not focus it`);
    // The tour can be skipped from its bubble.
    await narrowBubble.getByRole("button", {name: "Skip the tour"}).click();
    await narrowPage.locator(".ob-spot").waitFor({state: "detached"});
    // Step four words the task status as the task list does, in English too.
    const [status, label] = ({320: ["preparing", "Preparing"], 360: ["blocked", "Blocked"], 667: ["queued", "Queued"]})[width] || ["interrupted", "Interrupted"];
    firstTask.status = status;
    await narrowPage.locator(".onboarding-return-bar").getByRole("button", {name: "Return to setup"}).click();
    await narrowPage.locator("dialog.onboarding-dialog[open] .onboarding-summary").getByText(`Read the README · ${label}`).waitFor();
    firstTask.status = "waiting_user";
    await narrow.close();
  }
  console.log("Onboarding dialog flow passed (hide-for-now bar with page hints for models/projects/tasks/first task, step 2 leads to pet settings with the step-1 source, step 3 disabled until a usable workspace and no step-4 bypass, project/task walks start under the spotlight, first-task tour and return to step 4, finish confirmation with reopen hints, centered, ui-scale 1.5, phone, network check fold/unfold and ordering, proxy kept/changed/cleared, 4 install commands on Linux and Windows, refused clipboard, remote-only sources unlock the steps, pet on an SSH host with agy only there, stale read vs Recheck, first task opened from the Tasks list with a late guide read after hiding the walk, phone tour area by area, return bar, dismissal without onboarding.css, palette reopen, two tabs, parked step kept over a reload (also of a reopened guide), finish missed by a parked tab with a slow or failed first read, palette open during that read, 320x568/360x640/667x375/761x375 composer reachable on its tour step with the bubble clear, failed-load Retry reachable under the spotlight, shared status words)");
} finally {
  await browser.close();
  await new Promise(done => server.close(done));
}
