import assert from "node:assert/strict";
import {readFile} from "node:fs/promises";
import {createServer} from "node:http";
import {resolve} from "node:path";
import {setTimeout as delay} from "node:timers/promises";
import {pathToFileURL} from "node:url";

// The setup guide (task-1099): a centered four-step dialog. A fake server
// stands in for the onboarding API so the test can install a CLI, sign in and
// create the first task between two reads.
const root = resolve(import.meta.dirname, "../..");
const {chromium} = await import(pathToFileURL(process.env.AHA_PLAYWRIGHT_MODULE || resolve(root, ".tools/web-validation/node_modules/playwright/index.mjs")));

const storedProxy = {mode: "external", http_proxy: "http://127.0.0.1:7890", https_proxy: "http://user:secret-pass@10.0.0.2:8443", no_proxy: "localhost,127.0.0.1", managed_refresh_interval_minutes: 1440};
const mock = {
  dismissedAt: null, scale: "", hostOS: "linux", cli: {claude: false, codex: false, agy: false, dsh: false}, codexLogin: false, codexAccount: false,
  proxy: {...storedProxy}, proxyWrites: [], network: {reachable: true, delays: []}, networkChecks: 0,
  pet: {enabled: false, activated: false, name: ""}, petRequests: [], starterGit: false, remoteReady: false, petOnSSH: false,
  workspace: false, task: false, taskRequests: [], refreshReads: 0, slowPlainRead: false, plainInFlight: 0,
};
const workspace = {id: "workspace_starter_test", project_id: "project_starter", name: "Starter Workspace", root_path: "/aha/data/starter-workspaces/workspace_starter_test", transport: "native", locality: "local"};
const remote = {id: "workspace_remote_test", project_id: "project_remote", name: "Build box", root_path: "/home/owner/repo", transport: "ssh", locality: "remote"};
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
  const workspaces = mock.workspace ? [workspace, remote] : [remote];
  return {
    show_automatically: !mock.dismissedAt && !mock.task, onboarding_dismissed_at: mock.dismissedAt, host_os: mock.hostOS,
    backend_cli: mock.cli, models: [], backends, recommended: codexReady ? workspaceCodex : ready[0],
    recommended_pet: ready.find(item => item.pet_supported),
    proxy: proxySummary(),
    pet: {enabled: mock.pet.enabled, model_configured: mock.pet.enabled, model_available: mock.pet.enabled, activated: mock.pet.activated, name: mock.pet.name, task_id: mock.pet.enabled ? "task_pet" : undefined, model_label: mock.pet.enabled ? "Codex Work" : undefined},
    workspaces,
    // The remote host has its own DSH; the AHA host does not.
    workspace_sources: {[remote.id]: mock.remoteReady ? ["provider:model-dsh"] : [], [workspace.id]: ready.map(item => item.key)},
    workspace_git: {[remote.id]: true, [workspace.id]: mock.starterGit},
    starter_git: mock.starterGit,
    task_id: mock.task ? task.id : undefined, task_workspace_id: mock.task ? workspace.id : undefined, task_status: mock.task ? "active" : undefined,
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
  if (pathname === "/api/v1/settings/general") return json({general: {language: "en-US"}});
  if (pathname === "/api/v1/system") return json({system: {}});
  if (pathname === "/api/v1/assistant") return json({assistant: {character: "none", pet_enabled: false}, models: []});
  if (pathname === "/api/v1/projects") return json({projects: [{id: remote.project_id, name: remote.name, project_type: "git"}, ...(mock.workspace ? [{id: workspace.project_id, name: workspace.name, project_type: "folder"}] : [])]});
  if (pathname === "/api/v1/workspaces") return json({workspaces: mock.workspace ? [workspace, remote] : [remote]});
  if (pathname === "/api/v1/tasks") return json({tasks: mock.task ? [task] : []});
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

  // 7. Step two offers only sources the pet runtime accepts. A Codex host
  // login runs tasks but not the pet, and the guide says what to do.
  await dialog.locator("#onboarding-next").click();
  assert.equal(await dialog.locator('[aria-current="step"]').getAttribute("data-onboarding-step"), "1");
  assert.deepEqual(await dialog.locator("#onboarding-pet-source option").allTextContents(), ["Antigravity (agy) · Host sign-in"]);
  await dialog.locator("#onboarding-pet-codex-hint").getByText(/needs a managed account for official Codex/).waitFor();
  // Importing a Codex account on the Models page parks the guide behind a return bar.
  await dialog.locator("#onboarding-pet-codex-hint button").click();
  await page.waitForFunction(() => !document.querySelector("dialog.onboarding-dialog")?.open);
  await page.locator(".models-page").waitFor();
  const returnBar = page.locator(".onboarding-return-bar");
  await returnBar.waitFor();
  mock.codexAccount = true;
  refreshes = mock.refreshReads;
  await returnBar.getByRole("button", {name: "Return to setup"}).click();
  await dialog.waitFor();
  await page.waitForFunction(() => !document.querySelector(".onboarding-return-bar"));
  assert.ok(mock.refreshReads > refreshes, "returning to the guide rechecks the environment");
  assert.equal(await dialog.locator('[aria-current="step"]').getAttribute("data-onboarding-step"), "1");
  await dialog.locator('#onboarding-pet-source option[value="codex_account:acc1"]').waitFor({state: "attached"});
  assert.equal(await dialog.locator("#onboarding-pet-codex-hint").count(), 0);
  await dialog.locator("#onboarding-pet-source").selectOption("codex_account:acc1");
  await dialog.locator("#onboarding-pet-name").fill("Mochi");
  await dialog.locator("#onboarding-pet-personality").fill("quiet");
  await dialog.locator("#onboarding-pet-wake").click();
  await dialog.locator("#onboarding-pet-ready").getByText("Your pet is ready · Mochi").waitFor();
  assert.deepEqual(mock.petRequests.map(item => [item.model_source, item.account_mode, item.codex_account_id, item.wire_model, item.name, item.personality]),
    [["official", "managed", "acc1", "gpt-5", "Mochi", "quiet"]]);
  assert.equal(await dialog.locator(".onboarding-progress li").nth(1).evaluate(element => element.classList.contains("done")), true);

  // A second tab follows the guide over BroadcastChannel.
  const second = await context.newPage();
  await second.goto(url);
  await second.locator("dialog.onboarding-dialog[open]").waitFor();

  // 8. Step three. A WSL/SSH workspace offers what its own host has (DSH
  // here), even though the AHA host lacks that CLI.
  await dialog.locator("#onboarding-next").click();
  await dialog.locator("#onboarding-mode-existing").check();
  await dialog.locator("#onboarding-workspace-choice").selectOption(remote.id);
  assert.deepEqual(await dialog.locator("#onboarding-task-source option").allTextContents(), ["DSH · Provider · Gateway / dsh-chat"]);
  assert.equal(await dialog.locator("#onboarding-create-task").isEnabled(), true);
  await dialog.locator("#onboarding-mode-path").check();
  await dialog.locator("#onboarding-folder").fill("/missing");
  await dialog.locator("#onboarding-create-task").click();
  await dialog.getByText("The server has no folder at this path.").waitFor();
  assert.equal(await dialog.locator("#onboarding-folder").inputValue(), "/missing");
  await dialog.locator("#onboarding-mode-remote").check();
  await dialog.getByText(/remote workspace runs the CLI on that host/).waitFor();
  await dialog.locator("#onboarding-mode-starter").check();
  // agy needs a Git repository; without git on the host the starter folder is
  // a plain folder, so the guide refuses before creating anything.
  await dialog.locator("#onboarding-task-source").selectOption("workspace:agy");
  await dialog.locator("#onboarding-agy-git").getByText(/agy runs read-only tasks only in a Git repository/).waitFor();
  assert.equal(await dialog.locator("#onboarding-create-task").isDisabled(), true);
  await dialog.locator("#onboarding-task-source").selectOption("workspace:codex");
  assert.equal(await dialog.locator("#onboarding-agy-git").count(), 0);
  assert.match(await dialog.locator(".onboarding-readonly").innerText(), /\.aha2-context\/.*\.git\/info\/exclude/s);
  assert.equal(await dialog.locator("#onboarding-task-request").inputValue(), "Outline this folder's structure, main modules and recent changes. If there is a README, summarize it first.");
  await dialog.locator("#onboarding-create-task").evaluate(button => {
    button.click();
    button.click();
  });
  await dialog.getByText(/verifying its read-only permissions/).waitFor();
  await dialog.locator("#onboarding-open-task").waitFor();
  assert.equal(mock.taskRequests.length, 1);
  assert.deepEqual([mock.taskRequests[0].model_source, mock.taskRequests[0].account_mode, mock.taskRequests[0].start_mode, mock.taskRequests[0].workspace_id],
    ["official", "workspace", "auto", workspace.id]);
  await dialog.getByText("First task created: Explore this workspace").waitFor();

  // 9. Step four summarizes and offers the advanced entry points.
  await dialog.locator("#onboarding-next").click();
  assert.equal(await dialog.locator('[aria-current="step"]').getAttribute("data-onboarding-step"), "3");
  assert.match(await dialog.locator(".onboarding-summary").innerText(), /Codex · Host sign-in[\s\S]*Mochi[\s\S]*Explore this workspace/);
  assert.equal(await dialog.locator(".onboarding-cards button").count(), 6);
  await dialog.getByRole("button", {name: "Say hello to your pet"}).waitFor();
  assert.doesNotMatch(await dialog.innerText(), /\p{Script=Han}/u);
  // The second tab's own polling would also see the dismissal; cut it off so
  // only the BroadcastChannel message can close its dialog.
  // The second tab opened on its own; creating the first task turns
  // show_automatically off, but a guide in progress must stay until finished.
  await second.waitForFunction(() => document.querySelectorAll(".onboarding-progress li")[2]?.classList.contains("done"), null, {timeout: 10000});
  assert.equal(await second.evaluate(() => document.querySelector("dialog.onboarding-dialog")?.open), true, "an auto-opened guide survives the first task");
  const blockSecondGuideReads = route => route.abort();
  await second.route(/\/api\/v1\/onboarding(\?|$)/, blockSecondGuideReads);
  await dialog.locator("#onboarding-finish").click();
  await page.waitForFunction(() => !document.querySelector("dialog.onboarding-dialog")?.open);
  await second.waitForFunction(() => !document.querySelector("dialog.onboarding-dialog")?.open);
  await second.unroute(/\/api\/v1\/onboarding(\?|$)/, blockSecondGuideReads);
  assert.ok(mock.dismissedAt, "finishing persists the dismissal");

  // 10. A dismissed guide stays closed after a reload, without downloading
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
  await second.locator("dialog.onboarding-dialog[open] #onboarding-dismiss").click();
  await second.waitForFunction(() => !document.querySelector("dialog.onboarding-dialog")?.open);
  assert.deepEqual(pageErrors, []);
  await context.close();

  // 11. Interface scale 150%: still centered and inside the viewport. The
  // server runs on Windows here, so install commands switch to PowerShell.
  mock.scale = "150";
  mock.hostOS = "windows";
  mock.cli.claude = mock.cli.agy = false;
  mock.dismissedAt = null;
  mock.task = false;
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

  // 12. A phone gets a full-screen dialog.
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

  // 13. The pet runs on an SSH host that has agy while the AHA host has no
  // CLI at all: the source is not ready for local tasks but pet_supported,
  // so the guide opens on step 2, offers it and wakes the pet with it.
  Object.assign(mock, {dismissedAt: null, task: false, remoteReady: false, codexAccount: false, petOnSSH: true, petRequests: []});
  mock.cli = {claude: false, codex: false, agy: false, dsh: false};
  mock.pet = {enabled: false, activated: false, name: ""};
  const sshPet = await browser.newContext({locale: "en-US", viewport: {width: 1280, height: 860}});
  await sshPet.addCookies([{name: "onboarding-test", value: "1", url}]);
  const sshPage = await sshPet.newPage();
  await sshPage.goto(url);
  const sshDialog = sshPage.locator("dialog.onboarding-dialog[open]");
  await sshDialog.locator("#onboarding-pet-source").waitFor();
  assert.equal(await sshDialog.locator('[aria-current="step"]').getAttribute("data-onboarding-step"), "1");
  assert.deepEqual(await sshDialog.locator("#onboarding-pet-source option").allTextContents(), ["Antigravity (agy) · Host sign-in"]);
  await sshDialog.locator('[data-onboarding-step="0"]').click();
  await sshDialog.locator("#onboarding-pet-remote-ready").getByText(/the pet's workspace can run a CLI/).waitFor();
  assert.equal(await sshDialog.locator('.onboarding-backend[data-backend="agy"]').evaluate(element => element.classList.contains("ready")), false);
  await sshDialog.locator("#onboarding-next").click();
  await sshDialog.locator("#onboarding-pet-wake").click();
  await sshDialog.locator("#onboarding-pet-ready").waitFor();
  assert.deepEqual(mock.petRequests.map(item => [item.model_source, item.wire_model, item.agy_account_id || ""]), [["agy_native", "default", ""]]);
  await sshPet.close();
  console.log("Onboarding dialog flow passed (centered, ui-scale 1.5, phone, network check fold/unfold and ordering, proxy kept/changed/cleared, 4 install commands on Linux and Windows, refused clipboard, remote-only sources unlock the steps, pet on an SSH host with agy only there, stale read vs Recheck, pet-supported sources, remote workspace sources, agy needs Git, auto-started read-only task, return bar, dismissal without onboarding.css, palette reopen, two tabs)");
} finally {
  await browser.close();
  await new Promise(done => server.close(done));
}
