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

const mock = {
  dismissedAt: null, scale: "", cli: {claude: false, codex: false, agy: false, dsh: false}, codexLogin: false,
  proxy: {mode: "off", http_proxy: "", https_proxy: "", no_proxy: "localhost,127.0.0.1", managed_refresh_interval_minutes: 1440},
  proxyWrites: [], pet: {enabled: false, activated: false, name: ""}, petRequests: [],
  workspace: false, task: false, taskRequests: [], refreshReads: 0,
};
const workspace = {id: "workspace_starter_test", project_id: "project_starter", name: "Starter Workspace", root_path: "/aha/data/starter-workspaces/workspace_starter_test", transport: "native", locality: "local"};
const task = {id: "task_starter_test", project_id: workspace.project_id, workspace_id: workspace.id, title: "Explore this workspace", status: "active", isolation: "inplace", collaboration_mode: "single", max_agents: 1};

function onboardingView() {
  const codexReady = mock.cli.codex && mock.codexLogin;
  const workspaceCodex = {key: "workspace:codex", kind: "workspace_login", backend: "codex", model_source: "official", account_mode: "workspace", wire_model: "default", label: "workspace_login", ready: codexReady, reason: mock.cli.codex ? "login_unknown" : "cli_missing"};
  const backends = [
    {id: "claude", name: "Claude Code", cli_installed: mock.cli.claude, workspace_login: "unknown", ready: false,
      sources: [{key: "workspace:claude", kind: "workspace_login", backend: "claude", model_source: "claude_native", wire_model: "default", label: "workspace_login", ready: false, reason: "cli_missing"}]},
    {id: "codex", name: "Codex", cli_installed: mock.cli.codex, cli_version: mock.cli.codex ? "codex-cli 1.2.3" : "", cli_path: mock.cli.codex ? "~/.local/bin/codex" : "",
      workspace_login: mock.codexLogin ? "logged_in" : "unknown", ready: codexReady, sources: [workspaceCodex]},
    {id: "agy", name: "Antigravity (agy)", cli_installed: mock.cli.agy, workspace_login: "unknown", ready: false, sources: []},
    {id: "dsh", name: "DSH", cli_installed: mock.cli.dsh, workspace_login: "unsupported", ready: false, sources: []},
  ];
  return {
    show_automatically: !mock.dismissedAt && !mock.task, onboarding_dismissed_at: mock.dismissedAt,
    backend_cli: mock.cli, models: [], backends, recommended: codexReady ? workspaceCodex : undefined,
    proxy: {mode: mock.proxy.mode, enabled: mock.proxy.mode !== "off", address: mock.proxy.mode === "external" ? mock.proxy.https_proxy : ""},
    pet: {enabled: mock.pet.enabled, model_configured: mock.pet.enabled, model_available: mock.pet.enabled, activated: mock.pet.activated, name: mock.pet.name, task_id: mock.pet.enabled ? "task_pet" : undefined, model_label: mock.pet.enabled ? "Codex CLI default" : undefined},
    workspaces: mock.workspace ? [workspace] : [],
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
  if (pathname === "/api/v1/projects") return json({projects: mock.workspace ? [{id: workspace.project_id, name: workspace.name, project_type: "folder"}] : []});
  if (pathname === "/api/v1/workspaces") return json({workspaces: mock.workspace ? [workspace] : []});
  if (pathname === "/api/v1/tasks") return json({tasks: mock.task ? [task] : []});
  if (pathname === "/api/v1/agy-accounts") return json({accounts: [], local_login: null, local_usage: null});
  if (pathname === "/api/v1/settings/proxy" && request.method === "GET") return json({ok: true, proxy: mock.proxy});
  if (pathname === "/api/v1/settings/proxy" && request.method === "PUT") {
    assert.equal(request.headers["x-csrf-token"], "csrf");
    const payload = await body();
    mock.proxyWrites.push(payload);
    mock.proxy = payload;
    return json({ok: true, proxy: payload});
  }
  if (pathname === "/api/v1/onboarding") {
    if (url.searchParams.get("refresh") === "1") mock.refreshReads++;
    return json(onboardingView());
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
  const codexRow = dialog.locator('.onboarding-backend[data-backend="codex"]');
  await codexRow.locator("summary").click();
  assert.equal(await codexRow.locator("code").textContent(), "npm install -g @openai/codex");
  await codexRow.getByRole("button", {name: "Copy"}).click();
  await codexRow.getByRole("button", {name: "Copied"}).waitFor();
  assert.equal(await page.evaluate(() => navigator.clipboard.readText()), "npm install -g @openai/codex");
  assert.match(await dialog.locator('.onboarding-backend[data-backend="dsh"]').textContent(), /official docs/);

  // 2. The proxy is configured inline and keeps the fields it does not edit.
  await dialog.locator("#onboarding-proxy-toggle").click();
  await dialog.locator("#onboarding-proxy-enabled").check();
  await dialog.locator("#onboarding-proxy-url").fill("http://127.0.0.1:7897");
  let refreshes = mock.refreshReads;
  await dialog.locator("#onboarding-proxy-save").click();
  await dialog.locator("#onboarding-proxy-status").getByText("On · http://127.0.0.1:7897").waitFor();
  assert.equal(mock.proxyWrites.length, 1);
  assert.deepEqual({mode: mock.proxyWrites[0].mode, https: mock.proxyWrites[0].https_proxy, http: mock.proxyWrites[0].http_proxy, no: mock.proxyWrites[0].no_proxy},
    {mode: "external", https: "http://127.0.0.1:7897", http: "http://127.0.0.1:7897", no: "localhost,127.0.0.1"});
  assert.ok(mock.refreshReads > refreshes, "saving the proxy rechecks the environment");
  await dialog.getByText("Proxy saved and status rechecked.").waitFor();

  // 3. A CLI installed (and signed in) while AHA2 runs shows up on Recheck.
  mock.cli.codex = true;
  mock.codexLogin = true;
  refreshes = mock.refreshReads;
  await dialog.locator("#onboarding-recheck").click();
  await codexRow.getByText("CLI installed · codex-cli 1.2.3").waitFor();
  assert.ok(mock.refreshReads > refreshes, "Recheck asks the server to re-detect");
  assert.equal(await dialog.locator("#onboarding-source option:checked").textContent(), "Codex · Host sign-in");
  assert.equal(await dialog.locator("#onboarding-next").isEnabled(), true);
  assert.equal(await codexRow.evaluate(element => element.classList.contains("ready")), true);

  // 4. Leaving for the Models page parks the guide behind a return bar.
  await dialog.locator("#onboarding-models").click();
  await page.locator("dialog.onboarding-dialog[open]").waitFor({state: "detached"}).catch(() => {});
  await page.waitForFunction(() => !document.querySelector("dialog.onboarding-dialog")?.open);
  await page.locator(".models-page").waitFor();
  const returnBar = page.locator(".onboarding-return-bar");
  await returnBar.waitFor();
  refreshes = mock.refreshReads;
  await returnBar.getByRole("button", {name: "Return to setup"}).click();
  await dialog.waitFor();
  await page.waitForFunction(() => !document.querySelector(".onboarding-return-bar"));
  assert.ok(mock.refreshReads > refreshes, "returning to the guide rechecks the environment");
  assert.equal(await dialog.locator('[aria-current="step"]').getAttribute("data-onboarding-step"), "0");

  // 5. Step two wakes the pet with the selected (non-Provider) source.
  await dialog.locator("#onboarding-next").click();
  assert.equal(await dialog.locator('[aria-current="step"]').getAttribute("data-onboarding-step"), "1");
  assert.equal(await dialog.locator("#onboarding-pet-source option:checked").textContent(), "Codex · Host sign-in");
  await dialog.locator("#onboarding-pet-name").fill("Mochi");
  await dialog.locator("#onboarding-pet-personality").fill("quiet");
  await dialog.locator("#onboarding-pet-wake").click();
  await dialog.locator("#onboarding-pet-ready").getByText("Your pet is ready · Mochi").waitFor();
  assert.deepEqual(mock.petRequests.map(item => [item.model_source, item.account_mode, item.wire_model, item.name, item.personality]),
    [["official", "workspace", "default", "Mochi", "quiet"]]);
  assert.equal(await dialog.locator(".onboarding-progress li").nth(1).evaluate(element => element.classList.contains("done")), true);

  // A second tab follows the guide over BroadcastChannel.
  const second = await context.newPage();
  await second.goto(url);
  await second.locator("dialog.onboarding-dialog[open]").waitFor();

  // 6. Step three: a starter folder plus a read-only task that starts at once.
  await dialog.locator("#onboarding-next").click();
  await dialog.locator("#onboarding-mode-path").check();
  await dialog.locator("#onboarding-folder").fill("/missing");
  await dialog.locator("#onboarding-create-task").click();
  await dialog.getByText("The server has no folder at this path.").waitFor();
  assert.equal(await dialog.locator("#onboarding-folder").inputValue(), "/missing");
  await dialog.locator("#onboarding-mode-remote").check();
  await dialog.getByText(/remote workspace runs the CLI on that host/).waitFor();
  await dialog.locator("#onboarding-mode-starter").check();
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

  // 7. Step four summarizes and offers the advanced entry points.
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

  // 8. A dismissed guide stays closed after a reload and reopens from the palette.
  await second.reload();
  await second.locator(".command-palette-trigger").waitFor();
  await delay(400);
  assert.equal(await second.locator("dialog.onboarding-dialog[open]").count(), 0);
  await second.keyboard.press("Control+k");
  await second.locator("#command-palette-input").fill("open setup");
  await second.locator("#command-palette-input").press("Enter");
  await second.locator("dialog.onboarding-dialog[open]").waitFor();
  await second.locator("dialog.onboarding-dialog[open] #onboarding-dismiss").click();
  await second.waitForFunction(() => !document.querySelector("dialog.onboarding-dialog")?.open);
  assert.deepEqual(pageErrors, []);
  await context.close();

  // 9. Interface scale 150%: still centered and inside the viewport.
  mock.scale = "150";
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
  await scaled.close();

  // 10. A phone gets a full-screen dialog.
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
  console.log("Onboarding dialog flow passed (centered, ui-scale 1.5, phone, live CLI recheck, inline proxy, pet wake, auto-started read-only task, return bar, dismissal, palette reopen, two tabs)");
} finally {
  await browser.close();
  await new Promise(done => server.close(done));
}
