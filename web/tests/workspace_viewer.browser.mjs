// Real Chromium, built modules and the production CSP. The API fixture lets
// the test drive task navigation without a production workspace or account.
import assert from "node:assert/strict";
import {readFile} from "node:fs/promises";
import {createServer} from "node:http";
import {resolve} from "node:path";
import {pathToFileURL} from "node:url";

const root = resolve(import.meta.dirname, "../..");
const tools = resolve(root, ".tools/web-validation");
const playwright = process.env.AHA_PLAYWRIGHT_MODULE || resolve(tools, "node_modules/playwright/index.mjs");
const {chromium} = await import(pathToFileURL(playwright));
const executablePath = process.env.AHA_BROWSER_EXECUTABLE;
const launch = executablePath ? {executablePath, args: ["--no-sandbox"]} : await (async () => {
  const {default: binary} = await import(pathToFileURL(resolve(tools, "node_modules/@sparticuz/chromium/build/index.js")));
  return {executablePath: await binary.executablePath(), args: binary.args};
})();
const csp = (await readFile(resolve(root, "internal/httpapi/server.go"), "utf8")).match(/Set\("Content-Security-Policy", "([^"]+)"\)/)[1];
const mime = {".html": "text/html", ".js": "text/javascript", ".css": "text/css", ".svg": "image/svg+xml"};
const server = createServer(async (request, response) => {
  const pathname = new URL(request.url, "http://localhost").pathname;
  const name = ["/", "/workspace-viewer"].includes(pathname) ? "index.html" : pathname.slice(1);
  if (!/^[a-z0-9_/-]+\.[a-z]+$/.test(name)) return response.writeHead(404).end();
  try {
    const body = await readFile(resolve(root, "web/build", name));
    response.writeHead(200, {"Content-Security-Policy": csp, "Content-Type": mime[name.slice(name.lastIndexOf("."))] || "application/octet-stream"});
    response.end(body);
  } catch {
    response.writeHead(404).end();
  }
});
await new Promise(resolve => server.listen(0, "127.0.0.1", resolve));
const origin = `http://127.0.0.1:${server.address().port}`;
const task = {id: "viewer-task", code: "task-42", title: "Review the changes", status: "active", isolation: "worktree",
  project_id: "p", workspace_id: "w", task_workspace_path: "/resolved/worktree"};
const projectWorkspaces = [
  {id: "empty-workspace", project_id: "single", name: "Empty checkout", health: "ready"},
  {id: "local-checkout", project_id: "multi", name: "Local checkout", health: "ready"},
  {id: "builder", project_id: "multi", name: "Remote builder", health: "degraded", locality: "remote", transport: "ssh"},
  {id: "remote-copy", project_id: "multi", name: "Synced copy", health: "ready", read_only: true, locality: "remote"},
  {id: "failed-checkout", project_id: "multi", name: "Failed checkout", health: "error"},
  {id: "unreachable", project_id: "multi", name: "Unreachable checkout", health: "unknown"},
].map(workspace => ({root_path: "/project/" + workspace.id, ...workspace}));
const headerTask = {
  code: "task-276",
  title: "远程工作区查看器在手机窄屏上的布局调整与分支、基线和工作区切换的可用性验证",
  workspace: "hl_project-bu2_bulbcam",
};
const head = "a".repeat(40);
const older = "b".repeat(40);
const longBranch = "task/" + "long-branch-".repeat(17) + "end";
const longBase = "release/" + "long-baseline-".repeat(16) + "end";
const localRef = "refs/heads/release";
const remoteRef = "refs/remotes/origin/release";
const orphanRef = "refs/heads/unrelated";
const localHead = "d".repeat(40);
const remoteHead = "e".repeat(40);
const orphanHead = "f".repeat(40);
const author = "A & B";
const date = Date.UTC(2026, 0, 15, 12) / 1000;
const longSubject = "Earlier commit " + "x".repeat(4080) + "…";
const longAuthor = "界".repeat(1023) + "…";
const childRepository = "modules/application";
const mainOnlyRepository = "modules/cellfdk";
const childPath = "README.md";
const longPath = "nested/" + "long-file-name-".repeat(24) + ".md";
const gitlinkCommit = "c".repeat(40);
const mainWorktree = {id: "1".repeat(64), name: "AHA2", main: true, branch: "main", head: localHead.slice(0, 7)};
const taskWorktree = {id: "2".repeat(64), name: "task-819", task: true, default: true, branch: "aha/task-819", head: head.slice(0, 7)};
const missingWorktree = {id: "3".repeat(64), name: "retired-worktree", unavailable: "missing", branch: "review"};
const gitlink = {path: childRepository, added: 1, deleted: 1, gitlink: {old: older, new: head}};
const history = Array.from({length: 42}, (_, index) => ({
  id: index.toString(16).padStart(40, "0"), short: index.toString(16).padStart(7, "0"), subject: "Fixture " + (index + 1), files: [],
}));
const repositories = [
  {id: "", path: "", name: "AHA2", readable: true},
  {id: childRepository, path: childRepository, name: "application", readable: true, dirty: true},
  {id: "modules/missing", path: "modules/missing", name: "missing", readable: false},
];
const changes = [{path: "README.md", added: 2, deleted: 1}];
const patch = "diff --git a/README.md b/README.md\n--- a/README.md\n+++ b/README.md\n@@ -1,2 +1,2 @@\n-old\n+new\n@@ -20 +20 @@\n-before\n+after\n";

let browser;
const errors = [];
try {
  browser = await chromium.launch({...launch, headless: true});
  async function context(width, language, terminalFixture = false, headerFixture = false, projectFixture = false, worktreeFixture = false) {
    const ctx = await browser.newContext({
      viewport: {width, height: 800},
      isMobile: headerFixture && width <= 430,
      hasTouch: headerFixture && width <= 768,
    });
    ctx.on("page", page => page.on("pageerror", error => errors.push(error.message)));
    await ctx.addInitScript(() => {
      window.EventSource = class { addEventListener() {} close() {} };
    });
    const queries = [];
    let comparisonMode = "";
    let retryGate;
    let childDiscovered = true;
    let remoteBranchError = "";
    let mainUnavailable = false;
    const terminalRequests = [];
    const terminalMessages = [];
    const terminalFaults = new Map();
    const sessions = new Map();
    const sockets = new Map();
    let allowTerminalLAN = false;
    let externalTerminalOrigin = "";
    let nextTerminal = 1;
    if (terminalFixture) await ctx.routeWebSocket(/\/workspace-terminal\/[^/]+\/ws/, ws => {
      const url = new URL(ws.url());
      const id = url.pathname.split("/").at(-2);
      if (!allowTerminalLAN || !sockets.has(id)) {
        void ws.close({code: 1008});
        return;
      }
      sockets.get(id).add(ws);
      ws.onClose(() => sockets.get(id)?.delete(ws));
      ws.send(Buffer.from("PTY fixture for " + id + "\r\n"));
      ws.onMessage(data => {
        terminalMessages.push({id, data});
        if (Buffer.isBuffer(data)) ws.send(Buffer.from("echo=" + data.toString() + "\r\n"));
      });
    });
    await ctx.route("**/api/v1/**", async route => {
      const url = new URL(route.request().url());
      const path = url.pathname;
      const answer = (json, status = 200) => route.fulfill({json, status});
      if (path === "/api/v1/auth/status") return answer({authenticated: true, csrf_token: "fixture", username: "Owner"});
      if (path === "/api/v1/settings/general") return answer({general: {language}});
      if (terminalFixture && (path === "/api/v1/settings/security" || path === "/api/v1/settings/security/workspace-terminal")) {
        if (path.endsWith("/workspace-terminal")) {
          const fault = terminalFaults.get(route.request().method());
          if (fault) return answer({error: fault.error}, fault.status);
          const payload = route.request().postDataJSON();
          allowTerminalLAN = payload.workspace_terminal_lan ?? allowTerminalLAN;
          externalTerminalOrigin = payload.workspace_terminal_external_origin ?? externalTerminalOrigin;
          if (!allowTerminalLAN) for (const list of sockets.values()) {
            for (const ws of list) void ws.close({code: 1008});
          }
        }
        return answer({security: {access_scope: "lan", validate_origin: true, workspace_terminal_lan: allowTerminalLAN,
          workspace_terminal_external_origin: externalTerminalOrigin}});
      }
      if (path.endsWith("/workspace-targets")) return answer({workspaces: terminalFixture || headerFixture
        ? [{id: "", name: "Local checkout"}, {id: "ssh-workspace", name: headerFixture ? headerTask.workspace : "Builder"}] : []});
      if (path.includes("/workspace-terminal")) {
        if (!terminalFixture || !allowTerminalLAN) return answer({locked: true});
        const direct = path.match(/^\/api\/v1\/workspaces\/([^/]+)\/workspace-terminal/);
        const workspace = direct?.[1] || url.searchParams.get("workspace") || "";
        const method = route.request().method();
        const list = sessions.get(workspace) || [];
        terminalRequests.push({method, workspace, path});
        const fault = terminalFaults.get(method);
        if (fault) {
          if (fault.error === "workspace_terminal_lan_locked") allowTerminalLAN = false;
          return answer({error: fault.error}, fault.status);
        }
        if (method === "GET") return answer({sessions: list,
          cwd: direct ? "/project/" + workspace : workspace ? "/srv/workspace" : "/resolved/worktree", ssh: direct ? workspace === "builder" : Boolean(workspace)});
        if (method === "POST") {
          assert.deepEqual(Object.keys(route.request().postDataJSON()).sort(), ["cols", "initial", "rows"]);
          const info = {id: "pty-" + nextTerminal++, number: list.length + 1};
          sockets.set(info.id, new Set());
          list.push(info);
          sessions.set(workspace, list);
          return answer(info, 201);
        }
        const id = path.split("/").at(-1);
        for (const ws of sockets.get(id) || []) void ws.close({code: 1000, reason: "terminal ended"});
        sockets.delete(id);
        sessions.set(workspace, list.filter(item => item.id !== id));
        return answer({ok: true});
      }
      if (path === "/api/v1/projects") return answer({projects: projectFixture ? [
        {id: "single", name: "Single workspace project"}, {id: "multi", name: "Multiple workspaces"}, {id: "none", name: "No workspaces"},
      ] : [{id: "p", name: "Project", project_type: "folder"}]});
      if (path === "/api/v1/workspaces") return answer({workspaces: projectFixture ? projectWorkspaces : [{id: "w", project_id: "p", name: "Viewer fixture", root_path: "/project"}]});
      if (path === "/api/v1/tasks") {
        if (projectFixture && url.searchParams.get("project_id") === "multi" && url.searchParams.has("summary") && !url.searchParams.has("limit")) {
          return answer({tasks: [
            {id: "active-builder", workspace_id: "builder", status: "active"},
            {id: "completed-local", workspace_id: "local-checkout", status: "completed"},
          ]});
        }
        return answer({tasks: projectFixture ? [] : [task], counts: {status: {active: 1}, project: {p: 1}, device: {local: 1}}});
      }
      if (path === "/api/v1/tasks/viewer-task") return answer({task, turns: [], agents: [{agent_id: "main", title: "Main", role: "main", backend: "stub", status: "idle", wire_model: "stub"}], hardware: []});
      if (path.endsWith("/channel-routes")) return answer({destinations: [], routes: [], contacts: [], members: []});
      if (path.endsWith("/conversation")) return answer({conversation: {items: []}});
      if (path === "/api/v1/assistant") return answer({assistant: {enabled: false}});
      const direct = path.match(/^\/api\/v1\/workspaces\/([^/]+)\/viewer\/([^/]+)$/);
      if (direct) {
        const workspace = projectWorkspaces.find(item => item.id === direct[1]);
        if (!workspace || workspace.id === "unreachable") return answer({error: "workspace_viewer_unavailable"}, 404);
        if (url.searchParams.has("availability")) return answer({available: true});
        if (direct[2] === "tree") return answer({entries: [{path: "workspace.txt", kind: "file"}]});
        if (direct[2] === "file") return answer({text: workspace.name + " file contents"});
        return answer({name: workspace.name, isGit: false});
      }
      const match = path.match(/^\/api\/v1\/tasks\/([^/]+)\/(?:workspace|workspace-target\/ssh-workspace)\/([^/]+)$/);
      if (!match) return answer({});
      const [, id, view] = match;
      queries.push({view, query: url.searchParams, method: route.request().method()});
      if (id === "missing") return answer({error: "workspace_viewer_unavailable"}, 404);
      const isGit = id !== "plain";
      const repo = url.searchParams.get("repo");
      const unavailable = repo === "modules/missing";
      const branch = url.searchParams.get("branch");
      const checkout = url.searchParams.get("worktree");
      const viewingMain = checkout === mainWorktree.id;
      const child = repo === childRepository || repo === mainOnlyRepository;
      if (child && view === "state" && comparisonMode === "bothFail") return answer({error:"workspace_viewer_git_failed"}, 503);
      if (child && view === "state" && comparisonMode === "pairFirst") await new Promise(done => setTimeout(done, 300));
      const activeRepositories = repositories.filter(item => childDiscovered || item.id !== childRepository);
      if (viewingMain) activeRepositories.push({id: mainOnlyRepository, path: mainOnlyRepository, name: "cellfdk", readable: true});
      const filter = url.searchParams.get("baseline_commits") === "1";
      const remote = branch === remoteRef;
      const orphan = branch === orphanRef;
      const branchHead = orphan ? orphanHead : remote ? remoteHead : localHead;
      const branchName = orphan ? "unrelated" : remote ? "origin/release" : "release";
      const version = branch ? "v1-" + branch : "v1";
      if (view === "state" && url.searchParams.has("availability")) return answer({available: true});
      if (viewingMain && mainUnavailable) return answer({error: "workspace_viewer_worktree_unavailable"}, 404);
      if (view === "state" && repo === "modules/pending") {
        return answer({error: "workspace_viewer_repository_discovery_incomplete"}, 503);
      }
      if (repo && !activeRepositories.some(item => item.id === repo)) {
        return answer({error: "workspace_viewer_invalid_repository"}, 400);
      }
      if (remote && remoteBranchError) {
        return answer({error: remoteBranchError}, remoteBranchError === "workspace_viewer_invalid_branch" ? 400 : 503);
      }
      if (view === "state" && url.searchParams.has("summary")) return answer({isGit: isGit && !unavailable, version});
      if (view === "state") return answer({
        isGit: isGit && !unavailable, name: isGit ? (worktreeFixture ? "AHA2-BUILDER-SERVER" : headerFixture ? headerTask.workspace : "Viewer fixture") : "Plain folder",
        taskTitle: headerFixture ? headerTask.title : task.title, taskCode: headerFixture ? headerTask.code : task.code,
        worktrees: worktreeFixture || headerFixture ? [mainWorktree, taskWorktree, missingWorktree] : undefined,
        repositories: isGit ? activeRepositories : undefined,
        repositoryUnavailable: unavailable, repositoriesTruncated: isGit && !child && !worktreeFixture, repositoryDeadlineReached: isGit && !child && !worktreeFixture,
        version, branch: branch ? branchName : child ? "feature" : longBranch, head: branch ? branchHead : head,
        checkedOutBranch: child ? "feature" : viewingMain ? "main" : worktreeFixture ? taskWorktree.branch : longBranch,
        branchOptions: child ? [{ref: "refs/heads/feature", name: "feature"}] : [
          {ref: "refs/heads/" + longBranch, name: longBranch}, {ref: localRef, name: "release"},
          {ref: orphanRef, name: "unrelated"}, {ref: remoteRef, name: "origin/release"},
        ],
        localBranchesTruncated: isGit && !child && !remote && !worktreeFixture, remoteBranchesTruncated: isGit && !child && !!branch,
        base: viewingMain ? "" : child ? "HEAD" : url.searchParams.get("base") || (worktreeFixture ? "main" : longBase),
        mergeBase: child || orphan || viewingMain ? "" : older,
        noCommonAncestor: orphan, baselineAvailable: !viewingMain && !child && !orphan,
        baseAtHead: child, baseFallback: child && url.searchParams.has("base"),
        ahead: child || orphan ? 0 : 1, behind: 0, branches: child ? ["feature"] : ["main", "release", longBase, longBranch], baseChanges: orphan ? [] : changes,
        uncommitted: branch ? [] : [{...changes[0], path: child ? childPath : changes[0].path, status: ".M"},
          ...(!child && childDiscovered ? [{...gitlink, submodule: childRepository}] : [])],
        commits: unavailable ? [] : viewingMain && !child ? [{id: localHead, short: mainWorktree.head, subject: "Main checkout commit", author, date, files: changes}]
          : branch ? [{id: branchHead, short: branchHead.slice(0, 7), subject: branchName + " commit", author, date, files: changes}]
          : child ? [{id: head, short: "aaaaaaa", subject: "Child commit", files: [{...changes[0], path: childPath}]}]
          : worktreeFixture && filter ? []
          : [{id: head, short: "aaaaaaa", subject: "Latest commit", author, date, files: changes},
          {id: older, short: "bbbbbbb", subject: longSubject, author: longAuthor, date, files: [{path: longPath, added: 1, deleted: 0}]},
          {id: gitlinkCommit, short: "ccccccc", subject: "Update application pointer", files: [gitlink]}, ...(filter ? [] : history)],
      });
      if (view === "tree") {
        const directory = url.searchParams.get("path");
        const entry = (path, kind, masked = false) => ({path, kind, masked, size: 12, mtime: "2026-01-01T00:00:00Z"});
        return answer({entries: viewingMain ? [entry("main-checkout.txt", "file")] : child ? [entry(childPath, "file")] : directory === "docs" ? [entry("docs/notes.md", "file")]
          : [entry("docs", "directory"), entry("bundle.js.map", "file"), entry("README.md", "file"), entry(".env", "file", true)]});
      }
      if (view === "diff") {
        if (url.searchParams.get("scope") === "pair") {
          if (comparisonMode === "bothFail") return answer({error:"workspace_viewer_invalid_revision"}, 400);
          if (retryGate) {
            const gate = retryGate;
            retryGate = undefined;
            gate.started.resolve();
            await gate.release.promise;
            await answer({error:"workspace_viewer_invalid_revision"}, 400);
            gate.finished.resolve();
            return;
          }
          if (comparisonMode) {
            if (comparisonMode !== "pairFirst") await new Promise(done => setTimeout(done, 400));
            return answer({error:"workspace_viewer_invalid_revision"}, 400);
          }
          assert.equal(url.searchParams.get("repo"), childRepository);
          assert.equal(url.searchParams.get("commit"), head);
          assert.equal(url.searchParams.get("base"), older);
          return answer(url.searchParams.has("path") ? {text: patch.replace("+new", "+pair change")} : {files: [{path: "example.ts", added: 1, deleted: 1}]});
        }
        if (url.searchParams.get("path") === childRepository) {
          return answer({text: "@@ -1 +1 @@\n-Subproject commit " + older + "\n+Subproject commit " + head + "\n"});
        }
        if (branch) return answer({text: patch.replace("+new", "+" + branchName + " change")});
        return answer({text: url.searchParams.has("ignore_whitespace") ? "" : child ? patch.replace("+new", "+child change") : patch});
      }
      const file = url.searchParams.get("path");
      return answer(file === ".env" ? {text: "", placeholder: "masked"}
        : {text: child && file === childPath ? "Child source" : file === "README.md" ? "<script>literal only</script>\n" + "long".repeat(300) : "Working notes"});
    });
    return {ctx, queries, terminalRequests, terminalMessages,
      holdNextPair() {
        retryGate = {started: Promise.withResolvers(), release: Promise.withResolvers(), finished: Promise.withResolvers()};
        return retryGate;
      },
      setPairMode: value => {comparisonMode = value;}, forgetChild: () => { childDiscovered = false; }, restoreChild: () => { childDiscovered = true; },
      failRemoteBranch: error => { remoteBranchError = error; }, failMainWorktree: unavailable => { mainUnavailable = unavailable; },
      allowTerminal: () => { allowTerminalLAN = true; },
      failTerminal: (method, error, status) => terminalFaults.set(method, {error, status}), clearTerminalFault: method => terminalFaults.delete(method)};
  }

  for (const locale of ["zh-CN", "en-US"]) {
    const {ctx} = await context(1470, locale);
    const page = await ctx.newPage();
    page.setDefaultTimeout(8000);
    for (const id of [task.id, "plain"]) {
      await page.goto(origin + "/workspace-viewer?task=" + id + "&tab=files");
      await page.locator('[data-wv-mode="files"]').click();
      const artifact = page.locator('[data-wv-path="bundle.js.map"]');
      await artifact.waitFor();
      assert.equal(await page.locator('[data-wv-mode="changes"]').count(), id === "plain" ? 0 : 1);
      const label = page.locator(".wv-find label");
      const checkbox = page.getByRole("checkbox", {name: locale === "zh-CN" ? "隐藏构建产物" : "Hide build artifacts"});
      for (const width of [1470, 2100, 721, 390]) {
        await page.setViewportSize({width, height: 850});
        await page.evaluate(() => document.fonts.ready);
        const result = await label.evaluate(el => {
          const box = el.control.getBoundingClientRect();
          const range = document.createRange();
          range.selectNodeContents(el.lastChild);
          const text = range.getBoundingClientRect();
          const quick = el.parentElement.querySelector("[data-wv-quick]").getBoundingClientRect();
          const nav = el.closest(".wv-side").querySelector(".wv-navigator").getBoundingClientRect();
          const style = getComputedStyle(el);
          return {
            compact: box.width >= 13 && box.width <= 20 && box.width === box.height && style.marginBottom === "0px",
            aligned: Math.abs(box.left - quick.left) < 1 && text.left - box.right >= 4 && text.left - box.right <= 10 &&
              Math.abs(box.top + box.height / 2 - text.top - text.height / 2) < 2 && range.getClientRects().length === 1,
            fits: quick.width > 180 && quick.right <= innerWidth && text.right <= quick.right &&
              quick.bottom <= box.top && text.bottom <= nav.top && nav.height > 0 && nav.top - quick.bottom <= 40,
            size: [box.width, box.height],
          };
        });
        assert.ok(result.compact && result.aligned && result.fits, JSON.stringify({locale, id, width, result}));
        // Click the caption, outside the native checkbox.
        await label.click({position: {x: 32, y: 10}});
        assert.ok(await checkbox.isChecked());
        await artifact.waitFor({state: "hidden"});
        await checkbox.press("Space");
        await artifact.waitFor();
      }
      await page.keyboard.press("Control+p");
      const quick = page.locator("[data-wv-quick]");
      assert.ok(await quick.evaluate(el => document.activeElement === el));
      await quick.fill("README");
      await quick.press("Enter");
      await page.getByText("<script>literal only</script>", {exact: false}).waitFor();
    }
    await ctx.close();
  }

  const screenshotDir = process.env.AHA_BROWSER_SCREENSHOT_DIR;
  const headerFailures = [];
  for (const [width, locale] of [[360, "zh-CN"], [390, "zh-CN"], [430, "zh-CN"], [768, "zh-CN"],
    [1024, "zh-CN"], [1280, "zh-CN"], [390, "en-US"]]) {
    const {ctx} = await context(width, locale, false, true);
    const page = await ctx.newPage();
    await page.goto(origin + `/workspace-viewer?task=${task.id}&workspace=ssh-workspace&base=${encodeURIComponent(longBase)}`);
    const header = page.locator(".wv-header");
    await header.getByRole("heading", {name: headerTask.workspace, exact: true}).waitFor();
    const names = locale === "zh-CN"
      ? ["切换 worktree", "仓库", "分支", "基线", "切换工作区", "刷新"]
      : ["Switch worktree", "Repository", "Branch", "Base", "Switch workspace", "Refresh"];
    const controls = names.slice(0, -1).map(name => header.getByRole("combobox", {name, exact: true}));
    controls.push(header.getByRole("button", {name: names.at(-1), exact: true}));
    for (const control of controls) await control.waitFor();
    const counts = header.getByText("↑1 ↓0", {exact: true});
    await counts.waitFor();
    assert.equal(await header.locator(".wv-heading p").textContent(), `${headerTask.code} · ${headerTask.title}`);
    assert.equal(await header.locator("[data-wv-workspace]").inputValue(), "ssh-workspace");
    await page.evaluate(() => document.fonts.ready);
    if (screenshotDir && locale === "zh-CN") await page.screenshot({path: resolve(screenshotDir, `workspace-viewer-${width}.png`)});
    if (width < 1024) {
      const issues = await header.evaluate(el => {
        const issues = [];
        const {documentElement: documentRoot} = document;
        if (documentRoot.scrollWidth > documentRoot.clientWidth || el.scrollWidth > el.clientWidth) {
          issues.push("page or header overflows horizontally");
        }
        for (const title of el.querySelectorAll(".wv-heading :is(h1, p)")) {
          if (title.scrollWidth > title.clientWidth || title.scrollHeight > title.clientHeight) {
            issues.push(`${title.tagName} is clipped`);
          }
        }
        const bounds = el.getBoundingClientRect();
        const controls = [...el.querySelectorAll(".wv-meta :is(select, button, label > span, .wv-counts)")].map(node => ({
          name: node.getAttribute("aria-label") || node.textContent,
          box: node.getBoundingClientRect(),
          interactive: node.matches("select, button"),
        }));
        for (const [i, {name, box, interactive}] of controls.entries()) {
          if (box.width <= 0 || box.height <= 0 || box.left < bounds.left || box.right > bounds.right ||
              box.top < bounds.top || box.bottom > bounds.bottom) issues.push(`${name} is outside the header`);
          if (interactive && (box.width < 32 || box.height < 32)) issues.push(`${name} is smaller than 32px`);
          for (const other of controls.slice(i + 1)) {
            if (box.left < other.box.right && box.right > other.box.left &&
                box.top < other.box.bottom && box.bottom > other.box.top) issues.push(`${name} overlaps ${other.name}`);
          }
        }
        const canvas = document.createElement("canvas").getContext("2d");
        for (const select of el.querySelectorAll(".wv-meta select")) {
          const style = getComputedStyle(select);
          const inset = ["paddingLeft", "paddingRight", "borderLeftWidth", "borderRightWidth"]
            .reduce((sum, key) => sum + parseFloat(style[key]), 0);
          const value = select.selectedOptions[0].text;
          const minText = select.matches("[data-wv-workspace]") ? value : value.slice(0, 14);
          canvas.font = `${style.fontWeight} ${style.fontSize} ${style.fontFamily}`;
          const available = select.getBoundingClientRect().width - inset;
          if (available < canvas.measureText(minText).width) {
            issues.push(`${select.getAttribute("aria-label")} has only ${Math.round(available)}px for its value`);
          }
        }
        return issues;
      });
      if (issues.length) headerFailures.push({width, locale, issues});
      if (!issues.length) {
        const comparison = locale === "zh-CN" ? "领先 1 个提交，落后 0 个提交" : "1 commits ahead, 0 behind";
        assert.equal(await header.getByRole("img", {name: comparison, exact: true}).textContent(), "↑1 ↓0");
        for (const control of controls) await control.tap({trial: true});
      }
    }
    await ctx.close();
  }
  assert.deepEqual(headerFailures, [], "workspace viewer responsive header");

  const checkoutFixture = await context(1440, "zh-CN", false, false, false, true);
  const checkoutPage = await checkoutFixture.ctx.newPage();
  await checkoutPage.goto(origin + "/workspace-viewer?task=" + task.id);
  const worktreePicker = checkoutPage.getByRole("combobox", {name: "切换 worktree"});
  const checkoutRepoPicker = checkoutPage.getByRole("combobox", {name: "仓库"});
  const historyGroup = checkoutPage.locator('[data-wv-action="commits"]');
  const filter = checkoutPage.getByRole("checkbox", {name: "只看基线之后"});
  const count = historyGroup.locator(".wv-count");
  const more = checkoutPage.getByRole("button", {name: "加载更多"});
  await worktreePicker.waitFor();
  assert.equal(await worktreePicker.inputValue(), taskWorktree.id);
  assert.match(await worktreePicker.locator("option:checked").textContent(), /task-819.*aha\/task-819.*aaaaaaa/);
  const missingOption = worktreePicker.locator(`option[value="${missingWorktree.id}"]`);
  assert.equal(await missingOption.getAttribute("disabled"), "");
  assert.match(await missingOption.textContent(), /目录已不存在/);
  assert.equal(await historyGroup.getAttribute("aria-expanded"), "true");
  assert.equal(await filter.isChecked(), true);
  assert.equal(await count.textContent(), "0");
  await checkoutPage.getByText(/相对基线暂无新提交/).waitFor();
  await filter.uncheck();
  await checkoutPage.waitForFunction(() => document.querySelector('[data-wv-action="commits"] .wv-count')?.textContent === "45");
  assert.equal(await count.textContent(), "45");
  await more.click();
  assert.equal(await checkoutPage.locator(".wv-commit").count(), 40);
  await filter.check();
  await checkoutPage.getByText(/相对基线暂无新提交/).waitFor();
  assert.equal(await filter.isChecked(), true);
  assert.equal(await more.count(), 0);
  if (screenshotDir) await checkoutPage.screenshot({path: resolve(screenshotDir, "workspace-viewer-after-base.png")});
  await filter.uncheck();
  await checkoutPage.waitForFunction(() => document.querySelector('[data-wv-action="commits"] .wv-count')?.textContent === "45");
  assert.equal(await checkoutPage.locator(".wv-commit").count(), 20);
  await checkoutPage.waitForResponse(response => new URL(response.url()).searchParams.get("summary") === "1");
  assert.equal(await filter.isChecked(), false);

  checkoutFixture.failMainWorktree(true);
  await worktreePicker.selectOption(mainWorktree.id);
  await checkoutPage.locator(".wv-notice").getByText(/切换 worktree 失败/).waitFor();
  assert.equal(await worktreePicker.inputValue(), taskWorktree.id);
  assert.equal(await count.textContent(), "45");
  checkoutFixture.failMainWorktree(false);
  await worktreePicker.selectOption(mainWorktree.id);
  await checkoutPage.getByRole("button", {name: /Main checkout commit/}).waitFor();
  assert.equal(await worktreePicker.inputValue(), mainWorktree.id);
  assert.equal(await filter.isDisabled(), true);
  await checkoutPage.getByText("当前没有可用基线，显示当前分支的提交。").waitFor();
  assert.equal(await checkoutPage.getByLabel("基线", {exact: true}).inputValue(), "");
  assert.equal(await checkoutPage.getByLabel("分支", {exact: true}).locator("option:checked").textContent(), "main");
  const switchedRequest = checkoutFixture.queries.findLast(({view}) => view === "state");
  assert.equal(switchedRequest.query.get("worktree"), mainWorktree.id);
  assert.equal(switchedRequest.query.has("base"), false);
  if (screenshotDir) await checkoutPage.screenshot({path: resolve(screenshotDir, "workspace-viewer-switched-worktree.png")});
  assert.equal(await checkoutRepoPicker.locator(`option[value="${mainOnlyRepository}"]`).isEnabled(), true);
  await checkoutPage.getByRole("button", {name: /子模块指针变更/}).click();
  await checkoutPage.getByText("+Subproject commit " + head, {exact: true}).waitFor();
  await checkoutPage.locator(`[data-wv-open-repo="${childRepository}"]`).click();
  await checkoutPage.getByRole("button", {name: /Child commit/}).waitFor();
  assert.equal(await checkoutPage.locator(".wv-tab").count(), 0);
  assert.equal(await worktreePicker.inputValue(), mainWorktree.id);
  assert.equal(await checkoutRepoPicker.inputValue(), childRepository);
  await worktreePicker.selectOption(taskWorktree.id);
  await checkoutPage.getByRole("button", {name: /Child commit/}).waitFor();
  await checkoutPage.waitForFunction(id => document.querySelector("[data-wv-worktree]")?.value === id, taskWorktree.id);
  assert.equal(await checkoutRepoPicker.inputValue(), childRepository);
  await worktreePicker.selectOption(mainWorktree.id);
  await checkoutPage.waitForFunction(id => document.querySelector("[data-wv-worktree]")?.value === id, mainWorktree.id);
  await checkoutRepoPicker.selectOption(mainOnlyRepository);
  await checkoutPage.getByRole("button", {name: /Child commit/}).waitFor();
  await checkoutPage.locator('[data-wv-path="README.md"][data-wv-scope="uncommitted"]').click();
  await checkoutPage.locator(".wv-code").waitFor();
  await worktreePicker.selectOption(taskWorktree.id);
  await checkoutPage.getByText(/所选仓库已不可用，已切回工作区根仓库/).waitFor();
  assert.equal(await worktreePicker.inputValue(), taskWorktree.id);
  assert.equal(await checkoutRepoPicker.inputValue(), "");
  assert.equal(await filter.isChecked(), false);
  assert.equal(await checkoutPage.locator(".wv-tab").count(), 0);
  await worktreePicker.selectOption(mainWorktree.id);
  await checkoutPage.getByRole("button", {name: /Main checkout commit/}).waitFor();
  await checkoutPage.getByRole("button", {name: "文件", exact: true}).click();
  await checkoutPage.getByRole("button", {name: /main-checkout\.txt/}).click();
  await checkoutPage.getByText("Working notes", {exact: true}).waitFor();
  assert.ok(checkoutFixture.queries.some(({view, query}) => view === "file" && query.get("worktree") === mainWorktree.id));
  assert.equal(new URL(checkoutPage.url()).searchParams.has("worktree"), false);
  await checkoutPage.reload();
  await checkoutPage.getByText(/相对基线暂无新提交/).waitFor();
  assert.equal(await worktreePicker.inputValue(), taskWorktree.id);
  assert.equal(await filter.isChecked(), true);
  await checkoutPage.goto(origin + "/workspace-viewer?" + new URLSearchParams({task: task.id, repo: "modules/missing"}));
  await checkoutPage.locator(".wv-empty").getByText(/请从顶部切换仓库或 worktree/).waitFor();
  assert.equal(await checkoutRepoPicker.inputValue(), "modules/missing");
  assert.equal(await checkoutRepoPicker.locator("option:checked").isDisabled(), true);
  assert.equal(await worktreePicker.inputValue(), taskWorktree.id);
  await worktreePicker.selectOption(mainWorktree.id);
  await checkoutPage.getByText(/所选仓库已不可用，已切回工作区根仓库/).waitFor();
  assert.equal(await checkoutRepoPicker.inputValue(), "");
  await checkoutFixture.ctx.close();

  const projects = await context(390, "en-US", true, false, true);
  projects.allowTerminal();
  const projectPage = await projects.ctx.newPage();
  await projectPage.goto(origin + "/#projects");
  const single = projectPage.locator('[data-project="single"]').getByRole("link", {name: "Open Workspace"});
  let opening = projectPage.waitForEvent("popup");
  await single.click();
  const singleViewer = await opening;
  await singleViewer.getByRole("heading", {name: "Empty checkout"}).waitFor();
  assert.equal(new URL(singleViewer.url()).pathname, "/workspace-viewer");
  assert.equal(new URL(singleViewer.url()).searchParams.get("workspace"), "empty-workspace");
  assert.equal(new URL(singleViewer.url()).searchParams.has("task"), false);
  await singleViewer.getByRole("button", {name: "workspace.txt"}).click();
  await singleViewer.getByText("Empty checkout file contents", {exact: true}).waitFor();
  await singleViewer.getByRole("button", {name: "New terminal on this workspace host"}).click();
  await singleViewer.getByText("PTY fixture for pty-1", {exact: true}).waitFor();
  assert.ok(projects.terminalRequests.some(({method, path}) => method === "POST" && path === "/api/v1/workspaces/empty-workspace/workspace-terminal"));
  await singleViewer.close();
  assert.equal(await projectPage.locator('[data-project="none"]').getByRole("link", {name: /no workspaces yet/}).isDisabled(), true);

  const multi = projectPage.locator('[data-project="multi"]').getByRole("button", {name: "Open Workspace"});
  await multi.click();
  const picker = projectPage.getByRole("dialog", {name: "Choose a workspace"});
  await picker.waitFor();
  assert.equal(projects.ctx.pages().length, 1);
  assert.equal(await picker.getByText("Last opened").count(), 0);
  await picker.getByText("Active tasks: 0", {exact: true}).first().waitFor();
  const builder = picker.getByRole("link", {name: "Remote builder", exact: true});
  await builder.getByText("Active tasks: 1", {exact: true}).waitFor();
  assert.match(await builder.textContent(), /Degraded · Remote/);
  for (const [name, reason] of [["Synced copy", /read-only copy/], ["Failed checkout", /check failed/], ["Unreachable checkout", /unavailable/]]) {
    const choice = picker.getByRole("link", {name: new RegExp(name)});
    if (name === "Unreachable checkout") await choice.click();
    await choice.getByText(reason).waitFor();
    assert.equal(await choice.isDisabled(), true);
    assert.equal(await choice.getAttribute("href"), null);
  }
  opening = projectPage.waitForEvent("popup");
  await builder.click();
  const builderViewer = await opening;
  await builderViewer.getByRole("heading", {name: "Remote builder"}).waitFor();
  assert.equal(new URL(builderViewer.url()).searchParams.get("workspace"), "builder");
  await picker.waitFor({state: "hidden"});
  await projectPage.reload();
  await multi.click();
  await picker.waitFor();
  await builder.getByText(/Last opened/).waitFor();
  assert.equal(projects.ctx.pages().length, 2);
  await projects.ctx.close();

  const desktop = await context(1280, "en-US");
  const page = await desktop.ctx.newPage();
  await page.goto(origin + "/#tasks");
  await page.locator(".task-card [data-task-open]").click();
  const link = page.getByRole("link", {name: "Open Workspace"});
  await link.waitFor();
  assert.equal(await link.textContent(), "Files");
  assert.equal(await link.locator(".task-tool-label").isVisible(), true);
  assert.equal(await link.getAttribute("title"), "Open Workspace");
  assert.equal(await link.getAttribute("aria-label"), "Open Workspace");
  assert.deepEqual(await link.evaluate(anchor => {
    const {width, height} = anchor.getBoundingClientRect();
    const neighbor = anchor.parentElement.querySelector("[data-task-tool]").getBoundingClientRect();
    return [Math.round(width) === anchor.scrollWidth && width > 36, height, neighbor.width > 36 && anchor.getBoundingClientRect().right <= neighbor.left, neighbor.height];
  }), [true, 28, true, 28]);
  await link.focus();
  await page.keyboard.press("Shift+Tab");
  await page.keyboard.press("Tab");
  assert.equal(await link.evaluate(anchor => document.activeElement === anchor &&
    anchor.matches(":focus-visible") && getComputedStyle(anchor).outlineStyle === "solid"), true);
  const popup = page.waitForEvent("popup");
  await page.keyboard.press("Enter");
  const viewer = await popup;
  await viewer.getByRole("heading", {name: "Viewer fixture"}).waitFor();
  assert.equal(new URL(viewer.url()).pathname, "/workspace-viewer");
  assert.equal(new URL(viewer.url()).searchParams.get("task"), task.id);
  async function checkHeader(page, width) {
    await page.setViewportSize({width, height: 800});
    const layout = await page.locator(".wv-meta").evaluate(meta => {
      const controls = [...meta.children];
      const boxes = controls.map(control => control.getBoundingClientRect());
      const center = ({y, height}) => y + height / 2;
      const baseSelect = meta.querySelector("[data-wv-base]");
      const label = baseSelect.previousElementSibling;
      const branch = meta.querySelector("[data-wv-branch]");
      const branchNotices = document.getElementById(branch.getAttribute("aria-describedby"));
      const notices = branchNotices?.getBoundingClientRect();
      return {
        sameRow: boxes.every(box => Math.abs(center(box) - center(boxes[0])) < 1),
        noOverlap: boxes.every((box, i) => box.right <= innerWidth && (i === 0 || box.left >= boxes[i - 1].right)) &&
          label.getBoundingClientRect().right <= baseSelect.getBoundingClientRect().left,
        noWrap: getComputedStyle(label).whiteSpace === "nowrap",
        baseEllipsis: getComputedStyle(baseSelect).textOverflow === "ellipsis",
        branchEllipsis: getComputedStyle(branch).textOverflow === "ellipsis",
        noticesNearby: notices && notices.top >= branch.getBoundingClientRect().bottom && notices.right <= innerWidth,
      };
    });
    assert.deepEqual(layout, {sameRow: true, noOverlap: true, noWrap: true, baseEllipsis: true, branchEllipsis: true, noticesNearby: true}, `viewer header at ${width}px`);
    assert.equal(await page.locator("[data-wv-branch]").getAttribute("title"), longBranch);
  }
  const branchSelect = viewer.getByRole("combobox", {name: "Branch"});
  const branchNotices = viewer.locator("header .wv-branch-notices");
  await branchNotices.getByText("Local branch list truncated.", {exact: true}).waitFor();
  assert.equal(await branchNotices.getByText("The remote branch list reached its scan limit and may be incomplete.", {exact: true}).count(), 0);
  assert.equal(await viewer.locator(".wv-navigator").getByText("This list is truncated.", {exact: true}).count(), 0);
  assert.equal(await branchSelect.inputValue(), "");
  assert.equal(await branchSelect.locator("option:checked").textContent(), longBranch);
  assert.equal(await branchSelect.locator('optgroup[label="Local branches"]').locator(`option[value="${localRef}"]`).count(), 1);
  assert.equal(await branchSelect.locator('optgroup[label="Remote branches"]').locator(`option[value="${remoteRef}"]`).textContent(), "origin/release");
  const repositorySelect = viewer.getByRole("combobox", {name: "Repository"});
  assert.equal(await repositorySelect.locator('option[value=""]').textContent(), "AHA2");
  assert.match(await repositorySelect.locator(`option[value="${childRepository}"]`).textContent(), /application · uncommitted changes/);
  assert.equal(await repositorySelect.locator('option[value="modules/missing"]').isDisabled(), true);
  await viewer.getByText(/The submodule list may be incomplete/).waitFor();
  await viewer.getByText(/Reading registered submodules timed out/).waitFor();
  await checkHeader(viewer, 1280);
  await viewer.locator("[data-wv-base]").selectOption(longBase);
  await viewer.locator(`[data-wv-base][title="${longBase}"]`).waitFor();
  await checkHeader(viewer, 1024);
  const commitGroup = viewer.locator('[data-wv-action="commits"]');
  const commitRows = viewer.locator(".wv-commit");
  const loadMore = viewer.getByRole("button", {name: "Load more", exact: true});
  await viewer.getByRole("checkbox", {name: "Only commits after base"}).uncheck();
  await loadMore.waitFor();
  assert.equal(await commitGroup.getAttribute("aria-expanded"), "true");
  assert.equal(await commitRows.count(), 20);
  await loadMore.click();
  assert.equal(await commitRows.count(), 40);
  await loadMore.click();
  assert.equal(await commitRows.count(), 45);
  assert.equal(await loadMore.count(), 0);
  await commitGroup.click();
  assert.equal(await commitRows.count(), 0);
  await commitGroup.click();
  assert.equal(await viewer.getByRole("button", {name: /Latest commit/}).getAttribute("aria-expanded"), "true");
  const latestRow = viewer.locator(`[data-wv-toggle-commit="${head}"]`);
  await latestRow.hover();
  assert.equal(await latestRow.locator("code").textContent(), "aaaaaaa");
  const commitInfo = await latestRow.getAttribute("title");
  assert.match(commitInfo, new RegExp(`Latest commit\\nFull hash ${head}\\nAuthor A & B\\nCommitted .*2026`));
  assert.equal(await latestRow.getAttribute("aria-label"), commitInfo);
  const copy = viewer.locator(`[data-wv-copy-commit="${head}"]`);
  await copy.focus();
  await viewer.keyboard.press("Shift+Tab");
  assert.equal(await latestRow.evaluate(row => row.matches(":focus-visible")), true);
  assert.equal(await commitRows.first().locator(".wv-commit-info").innerText(), commitInfo);
  const longRow = viewer.locator(`[data-wv-toggle-commit="${older}"]`);
  assert.ok((await longRow.getAttribute("title")).startsWith(longSubject));
  assert.ok((await longRow.getAttribute("title")).includes(`\nAuthor ${longAuthor}\n`));
  assert.equal(await longRow.locator(".wv-row-name > span:last-child").evaluate(el => el.scrollWidth > el.clientWidth), true);
  await desktop.ctx.grantPermissions(["clipboard-read", "clipboard-write"], {origin});
  await copy.click();
  assert.equal(await viewer.evaluate(() => navigator.clipboard.readText()), head);
  await viewer.locator('[data-wv-scope="commit"][data-wv-commit="' + head + '"]').click();
  await viewer.locator(".wv-hunk").first().waitFor();
  assert.equal(await viewer.locator(".wv-hunk").count(), 2);
  async function checkToolbar(page, width, names, constrained = false) {
    await page.setViewportSize({width, height: 800});
    const toolbar = page.locator(".wv-toolbar");
    await page.locator(".wv-hunk").first().waitFor();
    if (constrained) await toolbar.evaluate(el => el.style.maxWidth = "280px");
    const layout = await toolbar.evaluate(el => {
      const boxes = [...el.children].map(control => control.getBoundingClientRect());
      const center = ({top, height}) => top + height / 2;
      return {
        sameRow: boxes.length === 4 && boxes.every(box => Math.abs(center(box) - center(boxes[0])) < 1),
        noOverlap: boxes.every((box, index) => !index || boxes[index - 1].right <= box.left),
        scrollable: getComputedStyle(el).overflowX === "auto" && el.scrollWidth > el.clientWidth,
        pageFits: document.documentElement.scrollWidth <= innerWidth,
      };
    });
    assert.ok(layout.sameRow && layout.noOverlap && layout.pageFits, JSON.stringify({width, layout}));
    if (constrained) assert.equal(layout.scrollable, true);
    const controls = toolbar.locator("[aria-label]");
    assert.deepEqual(await controls.evaluateAll(nodes => nodes.map(node => node.getAttribute("aria-label"))), names);
    assert.deepEqual(await controls.evaluateAll(nodes => nodes.map(node => node.title)), names);
    await controls.nth(2).focus();
    await page.keyboard.press("Tab");
    const focus = await controls.nth(3).evaluate(button => ({
      active: document.activeElement?.getAttribute("aria-label"),
      visible: button.matches(":focus-visible"),
      outline: getComputedStyle(button).outlineStyle,
      fullyVisible: button.getBoundingClientRect().right <= button.closest(".wv-toolbar").getBoundingClientRect().right + 1,
    }));
    assert.deepEqual(focus, {active: names[3], visible: true, outline: "solid", fullyVisible: true}, `toolbar focus at ${width}px`);
    if (constrained) await toolbar.evaluate(el => el.style.removeProperty("max-width"));
  }
  const enToolbar = ["Ignore whitespace", "Wrap lines", "Previous hunk", "Next hunk"];
  for (const width of [1280, 1024, 390]) await checkToolbar(viewer, width, enToolbar);
  await checkToolbar(viewer, 390, enToolbar, true);
  async function checkContentHead(page, width, expectClipped) {
    await page.setViewportSize({width, height: 800});
    const layout = await page.locator(".wv-content-head").evaluate(head => {
      const filename = head.querySelector("strong");
      const name = filename.getBoundingClientRect();
      const badge = head.querySelector(".wv-badge").getBoundingClientRect();
      const toolbar = head.nextElementSibling.querySelector("input").getBoundingClientRect();
      return {
        leftAligned: Math.abs(name.left - toolbar.left) < 1,
        rightAligned: Math.abs(head.getBoundingClientRect().right - parseFloat(getComputedStyle(head).paddingRight) - badge.right) < 1,
        noOverlap: name.right <= badge.left && badge.right <= innerWidth,
        clipped: filename.scrollWidth > filename.clientWidth && getComputedStyle(filename).textOverflow === "ellipsis",
      };
    });
    assert.deepEqual(layout, {leftAligned: true, rightAligned: true, noOverlap: true, clipped: expectClipped}, width + "px content header");
  }
  await checkContentHead(viewer, 1024, false);
  await viewer.getByRole("button", {name: /Next hunk/}).click();
  await viewer.getByRole("button", {name: /Next hunk/}).click();
  assert.match(await viewer.locator(".wv-current-hunk").textContent(), /-20/);
  await viewer.getByRole("button", {name: /Previous hunk/}).click();
  assert.match(await viewer.locator(".wv-current-hunk").textContent(), /-1,2/);
  await viewer.getByLabel("Wrap lines").check();
  assert.equal(await viewer.locator(".wv-wrap").count(), 1);
  await viewer.getByLabel("Ignore whitespace").check();
  await viewer.getByText("No differences with the current options.").waitFor();
  await viewer.getByLabel("Ignore whitespace").uncheck();
  await viewer.locator(".wv-hunk").first().waitFor();
  await viewer.locator("[data-wv-base]").selectOption("release");
  await viewer.waitForURL(url => url.searchParams.get("base") === "release");
  await viewer.getByRole("button", {name: /Earlier commit/}).click();
  await viewer.locator('[data-wv-scope="commit"][data-wv-commit="' + older + '"]').click();
  await viewer.locator(".wv-hunk").first().waitFor();
  for (const width of [1280, 1024, 390]) await checkContentHead(viewer, width, true);
  await viewer.setViewportSize({width: 1024, height: 800});
  await viewer.getByRole("button", {name: /Update application pointer/}).click();
  await viewer.locator('[data-wv-scope="commit"]').getByText("Submodule update bbbbbbbb → aaaaaaaa").click();
  await viewer.getByText("-Subproject commit " + older, {exact: true}).waitFor();
  await viewer.getByText("+Subproject commit " + head, {exact: true}).waitFor();
  await viewer.getByRole("button", {name: "Close application"}).click();
  await viewer.getByRole("button", {name: /Close long-file-name/}).click();
  await viewer.locator('[data-wv-scope="uncommitted"][data-wv-path="README.md"]').click();
  await viewer.locator(".wv-content-head .wv-badge").getByText("Uncommitted changes").waitFor();
  assert.equal(await viewer.locator(".wv-tab").count(), 1, "different scope reuses the tab for this path");

  await viewer.getByRole("button", {name: "Files", exact: true}).click();
  await viewer.getByRole("button", {name: "docs", exact: true}).click();
  await viewer.getByRole("button", {name: "notes.md", exact: true}).click();
  await viewer.getByText("Working notes").waitFor();
  assert.equal(await viewer.locator(".wv-tab").count(), 2);
  await viewer.getByRole("button", {name: "Close notes.md"}).click();
  await viewer.locator(".wv-content-head").getByText("README.md").waitFor();
  await viewer.locator('[data-wv-scope="file"][data-wv-path="README.md"]').click();
  await viewer.getByText("<script>literal only</script>", {exact: false}).waitFor();
  await viewer.getByRole("button", {name: "notes.md", exact: true}).click();
  await viewer.locator('[data-wv-select="1"]').click({button: "middle"});
  await viewer.locator(".wv-content-head").getByText("README.md").waitFor();
  assert.equal(await viewer.locator(".wv-tab").count(), 1);
  await viewer.locator('[data-wv-scope="file"][data-wv-path=".env"]').click();
  await viewer.getByText("This file’s contents are hidden.").waitFor();
  assert.equal(await viewer.locator(".wv-tab").count(), 2);
  await viewer.reload();
  await viewer.getByText("This file’s contents are hidden.").waitFor();
  assert.equal(await viewer.locator(".wv-tab").count(), 1, "reload restores just the active file");
  await viewer.waitForResponse(response => new URL(response.url()).searchParams.get("summary") === "1");
  assert.ok(desktop.queries.every(({query, method}) => !query.has("root") && method === "GET"));
  await viewer.getByRole("button", {name: "Close all"}).click();
  await viewer.getByText("Select a file or a change to preview it.").waitFor();
  assert.equal(new URL(viewer.url()).searchParams.has("file"), false);
  await viewer.keyboard.press("Control+p");
  await viewer.locator("[data-wv-quick]").fill("README");
  await viewer.locator("[data-wv-quick]").press("Enter");
  await viewer.getByText("<script>literal only</script>", {exact: false}).waitFor();
  await viewer.locator("[data-wv-line]").fill("2");
  await viewer.locator("[data-wv-line]").press("Enter");
  assert.equal(await viewer.locator(".wv-current-line").getAttribute("data-line"), "2");
  await viewer.locator('[data-wv-action="md"]').click();
  await viewer.locator(".wv-md").waitFor();
  assert.equal(await viewer.locator(".wv-md script, .wv-md img").count(), 0);
  await viewer.locator('[data-wv-action="md"]').click();
  await viewer.locator('[data-wv-action="wide"]').click();
  await viewer.locator(".wv-wide").waitFor();
  assert.equal(await viewer.locator('[data-wv-action="wide"]').getAttribute("aria-pressed"),"true");
  await viewer.keyboard.press("Control+p");
  assert.equal(await viewer.locator(".wv-wide").count(),0);
  assert.equal(await viewer.locator("[data-wv-quick]:focus").count(),1);
  await viewer.locator('[data-wv-action="wide"]').click();
  await viewer.evaluate(() => document.activeElement.blur());
  await viewer.keyboard.press("Escape");
  assert.equal(await viewer.locator(".wv-wide").count(), 0);
  await viewer.locator("[data-wv-quick]").fill("");
  await viewer.locator('[data-wv-path="README.md"]').click();
  await viewer.getByText("<script>literal only</script>", {exact: false}).waitFor();
  const beforeSwitch = desktop.queries.length;
  const rootSource = viewer.getByText("<script>literal only</script>", {exact: false});
  const childSource = viewer.getByText("Child source", {exact: true});
  const previewTab = viewer.locator(".wv-tab").getByRole("button", {name: childPath, exact: true});
  const fileRow = viewer.locator('[data-wv-scope="file"][data-wv-path="' + childPath + '"]');
  await repositorySelect.selectOption(childRepository);
  await fileRow.waitFor();
  assert.equal(await rootSource.count(), 0);
  assert.equal(await viewer.locator(".wv-tab").count(), 0);
  assert.equal(new URL(viewer.url()).searchParams.has("file"), false);
  assert.equal(new URL(viewer.url()).searchParams.get("repo"), childRepository);
  assert.equal(await viewer.locator("[data-wv-base]").getAttribute("title"), "Base release is unavailable in this repository. Using HEAD.");
  assert.equal(await viewer.locator(".wv-counts").count(), 0);
  assert.ok(!desktop.queries.slice(beforeSwitch).some(({view}) => view === "file" || view === "diff"), "switching repositories does not refresh the previous preview");
  await fileRow.click();
  await childSource.waitFor();
  assert.equal(await viewer.locator(".wv-tab").count(), 1);
  await repositorySelect.selectOption("");
  await fileRow.waitFor();
  assert.equal(await childSource.count(), 0);
  await rootSource.waitFor();
  await previewTab.click();
  await rootSource.waitFor();
  await repositorySelect.selectOption(childRepository);
  await fileRow.waitFor();
  await previewTab.click();
  await childSource.waitFor();
  await viewer.reload();
  await childSource.waitFor();
  assert.equal(await repositorySelect.inputValue(), childRepository, "URL restores the selected repo and its active file");
  assert.equal(await viewer.locator(".wv-tab").count(), 1);
  const afterReload = desktop.queries.length;
  await fileRow.click();
  await childSource.waitFor();
  assert.ok(desktop.queries.slice(afterReload).some(({view, query}) => view === "file" && query.get("repo") === childRepository));

  await viewer.getByRole("button", {name: "Changes", exact: true}).click();
  await viewer.getByRole("button", {name: /Current branch commits/}).waitFor();
  assert.equal(await commitGroup.getAttribute("aria-expanded"), "true");
  await viewer.locator('[data-wv-scope="commit"][data-wv-path="README.md"]').click();
  const childDiff = viewer.getByText("+child change", {exact: true});
  await childDiff.waitFor();

  const invalid = viewer.locator(".wv-notice").filter({hasText: /The selected repository is missing or is no longer/});
  desktop.forgetChild();
  await viewer.waitForResponse(response => response.status() === 400 && new URL(response.url()).searchParams.get("summary") === "1");
  const fallback = viewer.locator(".wv-notice").filter({hasText: /Showing the workspace root/});
  await invalid.or(fallback).waitFor();
  assert.equal(await repositorySelect.inputValue(), childRepository, "an invalid repository on a later poll keeps the selected repository");
  assert.equal(await viewer.locator(".wv-tab").count(), 1);
  assert.equal(new URL(viewer.url()).searchParams.get("repo"), childRepository);
  assert.equal(await invalid.isVisible(), true);
  await childDiff.waitFor();
  desktop.restoreChild();
  await viewer.locator('[data-wv-action="refresh"]').click();
  await invalid.waitFor({state: "hidden"});

  assert.equal(await viewer.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true);

  const beforeInvalidLink = desktop.queries.length;
  const staleLink = new URLSearchParams({task: task.id, repo: "modules/deleted", base: "child-base", branch: "refs/heads/old",
    file: childPath, scope: "commit", commit: head});
  await viewer.goto(origin + "/workspace-viewer?" + staleLink);
  const recovered = viewer.getByText("The selected repository is unavailable. Showing the workspace root.");
  await recovered.waitFor();
  assert.equal(await repositorySelect.inputValue(), "");
  await viewer.getByRole("button", {name: /Latest commit/}).waitFor();
  const recoveredURL = new URL(viewer.url());
  assert.ok(["repo", "branch", "file", "scope", "commit"].every(key => !recoveredURL.searchParams.has(key)));
  assert.equal(await viewer.locator(".wv-tab").count(), 0);
  const recoveryQueries = desktop.queries.slice(beforeInvalidLink);
  assert.equal(recoveryQueries.filter(({query}) => query.get("repo") === "modules/deleted").length, 1);
  assert.ok(recoveryQueries.some(({view, query}) => view === "state" && !query.has("repo") && !query.has("base")));
  assert.ok(!recoveryQueries.some(({view}) => view === "file" || view === "diff"));
  await viewer.locator('[data-wv-action="refresh"]').click();
  await recovered.waitFor({state: "hidden"});
  await viewer.goto(origin + "/workspace-viewer?" + new URLSearchParams({task: task.id, repo: "modules/pending"}));
  await viewer.getByText(/The selected repository could not be verified/).waitFor();
  assert.equal(new URL(viewer.url()).searchParams.get("repo"), "modules/pending");

  await viewer.goto(origin + "/workspace-viewer?task=" + task.id);
  await branchSelect.selectOption(localRef);
  await viewer.waitForURL(url => url.searchParams.get("branch") === localRef);
  await viewer.locator(`[data-wv-toggle-commit="${localHead}"]`).waitFor();
  await branchNotices.getByText("Local branch list truncated.", {exact: true}).waitFor();
  await branchNotices.getByText("The remote branch list reached its scan limit and may be incomplete.", {exact: true}).waitFor();
  await viewer.locator('[data-wv-action="baseChanges"]').click();
  await viewer.locator('[data-wv-scope="base"]').click();
  await viewer.getByText("+release change", {exact: true}).waitFor();
  await viewer.getByRole("combobox", {name: "Branch"}).selectOption(remoteRef);
  await viewer.locator(`[data-wv-toggle-commit="${remoteHead}"]`).waitFor();
  assert.equal(await branchNotices.getByText("Local branch list truncated.", {exact: true}).count(), 0);
  await branchNotices.getByText("The remote branch list reached its scan limit and may be incomplete.", {exact: true}).waitFor();
  assert.equal(await viewer.locator(`[data-wv-toggle-commit="${localHead}"]`).count(), 0);
  assert.equal(await viewer.locator('[data-wv-action="uncommitted"]').count(), 0);
  assert.equal(await viewer.locator(".wv-tab").count(), 0);
  await viewer.locator(`[data-wv-scope="commit"][data-wv-commit="${remoteHead}"]`).click();
  const remoteDiff = viewer.getByText("+origin/release change", {exact: true});
  await remoteDiff.waitFor();
  await viewer.reload();
  await remoteDiff.waitFor();
  assert.equal(await branchSelect.inputValue(), remoteRef);
  assert.equal(new URL(viewer.url()).searchParams.get("commit"), remoteHead);
  assert.ok(desktop.queries.some(({view, query}) => view === "diff" && query.get("branch") === localRef && query.get("scope") === "base"));
  assert.ok(desktop.queries.some(({view, query}) => view === "diff" && query.get("branch") === remoteRef && query.get("commit") === remoteHead));

  const refresh = viewer.locator('[data-wv-action="refresh"]');
  desktop.failRemoteBranch("workspace_viewer_git_failed");
  await refresh.click();
  await viewer.locator(".wv-notice").getByText("Unable to read Git information for this workspace.").waitFor();
  assert.equal(await remoteDiff.count(), 0);
  assert.equal(await branchSelect.inputValue(), remoteRef);
  desktop.failRemoteBranch("");
  await refresh.click();
  await remoteDiff.waitFor();
  desktop.failRemoteBranch("workspace_viewer_invalid_branch");
  await viewer.waitForResponse(response => response.status() === 400 && new URL(response.url()).searchParams.get("summary") === "1");
  const missingBranch = viewer.locator(".wv-notice").getByText("The selected branch is missing or unavailable.");
  await missingBranch.waitFor();
  assert.equal(await remoteDiff.count(), 0);
  assert.equal(await branchSelect.inputValue(), remoteRef);
  await viewer.reload();
  await missingBranch.waitFor();
  assert.equal(new URL(viewer.url()).searchParams.get("branch"), remoteRef);
  await branchSelect.selectOption("");
  await viewer.locator('[data-wv-action="uncommitted"]').waitFor();
  assert.equal(new URL(viewer.url()).searchParams.has("branch"), false);

  await branchSelect.selectOption(orphanRef);
  await viewer.locator(".wv-navigator").getByText("This branch and the base have no common ancestor. The diff against base is unavailable.").waitFor();
  assert.match(await commitGroup.textContent(), /Current branch commits/);
  assert.equal(await viewer.locator(".wv-counts, [data-wv-action=baseChanges]").count(), 0);
  await viewer.locator(`[data-wv-toggle-commit="${orphanHead}"]`).waitFor();
  await viewer.getByRole("button", {name: "Working tree files", exact: true}).click();
  await viewer.locator('[data-wv-scope="file"][data-wv-path="README.md"]').click();
  await viewer.locator(".wv-code").getByText("<script>literal only</script>", {exact: false}).waitFor();
  await viewer.locator(".wv-tab .wv-badge").getByText("Working tree", {exact: true}).waitFor();
  await viewer.locator(".wv-content-head .wv-badge").getByText("Working tree", {exact: true}).waitFor();
  const fileQuery = desktop.queries.findLast(({view, query}) => view === "file" && query.get("path") === "README.md");
  assert.ok(fileQuery && !fileQuery.query.has("branch"));
  assert.equal(await branchSelect.inputValue(), orphanRef);
  assert.ok(desktop.queries.every(({method}) => method === "GET"));
  await viewer.goto(origin + "/workspace-viewer?task=" + task.id);
  await repositorySelect.selectOption(childRepository);
  await viewer.locator('[data-wv-scope="commit"]').first().click();
  await viewer.locator(".wv-code").waitFor();
  // The two first reads can both fail, leaving no state to render the normal tree.
  const retry = viewer.locator("[data-wv-retry-pair]");
  const failBoth = async () => {
    await repositorySelect.selectOption("");
    desktop.setPairMode("bothFail");
    const failure = (view, status) => viewer.waitForResponse(response => {
      const url = new URL(response.url());
      return url.pathname.endsWith("/" + view) && url.searchParams.get("repo") === childRepository && response.status() === status;
    });
    const stateFailed = failure("state", 503), comparisonFailed = failure("diff", 400);
    await viewer.locator("[data-wv-pair]").first().click();
    await Promise.all([stateFailed, comparisonFailed]);
    await viewer.locator(".wv-notice").getByText(/base or commit is unavailable/).waitFor();
    await retry.waitFor({timeout: 4000});
    assert.equal(await viewer.locator(".wv-code").count(), 0);
    desktop.setPairMode("");
  };
  await failBoth();
  await retry.press("Enter");
  await viewer.locator('[data-wv-scope="pair"]').click({timeout: 5000});
  await viewer.getByText("+pair change", {exact:true}).waitFor();
  assert.doesNotMatch(await viewer.locator(".wv-notice").textContent(), /base or commit is unavailable|Unable to read Git/);

  // Hold the retry until navigation has already returned to the parent.
  await failBoth();
  const held = desktop.holdNextPair();
  await retry.click();
  await held.started.promise;
  await repositorySelect.selectOption("");
  await viewer.locator("[data-wv-pair]").first().waitFor();
  held.release.resolve();
  await held.finished.promise;
  assert.equal(await repositorySelect.inputValue(), "");
  assert.equal(await retry.count(), 0);
  assert.doesNotMatch(await viewer.locator(".wv-notice").textContent(), /base or commit is unavailable/);
  for (const order of ["stateFirst","pairFirst"]) {
    await repositorySelect.selectOption("");
    desktop.setPairMode(order);
    const stateDone = viewer.waitForResponse(res => res.url().includes("/state?") && new URL(res.url()).searchParams.get("repo") === childRepository);
    const failed = viewer.waitForResponse(res => res.url().includes("scope=pair") && res.status() === 400);
    await viewer.locator("[data-wv-pair]").first().click();
    await Promise.all([stateDone,failed]);
    await viewer.locator('[data-wv-toggle-commit]').first().waitFor();
    await viewer.locator(".wv-notice").getByText(/base or commit is unavailable/).waitFor({timeout:2500});
    assert.equal(await viewer.locator(".wv-code").count(),0, "an old tab replaced a comparison");
    assert.equal(await viewer.locator("[data-wv-select][aria-pressed=true]").count(),0);
  }
  await repositorySelect.selectOption("");
  const pending = viewer.waitForRequest(req => req.url().includes("scope=pair"));
  desktop.setPairMode("stateFirst");
  await viewer.locator("[data-wv-pair]").first().click();
  await pending;
  await repositorySelect.selectOption("");
  await viewer.locator("[data-wv-pair]").first().waitFor();
  await viewer.waitForTimeout(500);
  assert.doesNotMatch(await viewer.locator(".wv-notice").textContent(),/base or commit is unavailable/);
  await viewer.locator("[data-wv-pair]").first().click();
  await viewer.locator("[data-wv-retry-pair]").waitFor();
  desktop.setPairMode("");
  await viewer.locator("[data-wv-retry-pair]").click();
  await viewer.locator('[data-wv-scope="pair"]').click();
  await viewer.getByText("+pair change", {exact: true}).waitFor();
  assert.equal(await repositorySelect.inputValue(), childRepository);
  assert.equal(await viewer.locator("[data-wv-index]").innerText(), "0/2");
  await viewer.locator('[data-wv-action="next"]').click();
  assert.equal(await viewer.locator("[data-wv-index]").innerText(), "1/2");
  await desktop.ctx.close();

  const mobile = await context(390, "zh-CN");
  const narrow = await mobile.ctx.newPage();
  await narrow.goto(origin + "/#tasks");
  await narrow.locator(".task-card [data-task-open]").click();
  const mobileLink = narrow.getByRole("link", {name: "打开工作区"});
  await mobileLink.waitFor();
  assert.equal(await mobileLink.textContent(), "工作区");
  assert.equal(await mobileLink.locator(".task-tool-label").isVisible(), false);
  assert.equal(await mobileLink.locator(".task-tool-icon").isVisible(), true);
  assert.equal(await narrow.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true);
  await narrow.goto(origin + "/workspace-viewer?task=plain&tab=changes&file=README.md&scope=commit");
  await narrow.getByText("非 Git 工作区").waitFor();
  assert.equal(await narrow.getByRole("combobox", {name: "仓库"}).count(), 0);
  await narrow.getByText("<script>literal only</script>", {exact: false}).waitFor();
  assert.equal(await narrow.getByRole("button", {name: "变更", exact: true}).count(), 0);
  assert.equal(await narrow.getByLabel("忽略空白").count(), 0);
  assert.equal(await narrow.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true);
  assert.ok(mobile.queries.every(({view}) => view !== "diff"));
  await narrow.goto(origin + `/workspace-viewer?task=${task.id}&base=${encodeURIComponent(longBase)}`);
  await narrow.getByLabel("基线", {exact: true}).waitFor();
  await narrow.getByText(/读取子模块登记超时/).waitFor();
  await checkHeader(narrow, 1024);
  await narrow.setViewportSize({width: 390, height: 800});
  const narrowBranch = narrow.getByRole("combobox", {name: "分支"});
  const narrowNotices = narrow.locator("header .wv-branch-notices");
  await narrowNotices.getByText("本地分支列表已截断。", {exact: true}).waitFor();
  assert.equal(await narrowBranch.locator("option:checked").textContent(), longBranch);
  await narrowBranch.selectOption(remoteRef);
  await narrowNotices.getByText("远程分支列表达到读取上限，可能不完整。", {exact: true}).waitFor();
  await narrow.locator(`[data-wv-scope="commit"][data-wv-commit="${remoteHead}"]`).click();
  await checkToolbar(narrow, 390, ["忽略空白", "自动换行", "上一处差异", "下一处差异"]);
  const narrowCommit = narrow.locator(`[data-wv-toggle-commit="${remoteHead}"]`);
  assert.equal(await narrowCommit.locator("code").textContent(), "eeeeeee");
  assert.match(await narrowCommit.getAttribute("title"), new RegExp(`完整哈希 ${remoteHead}\\n作者 A & B\\n提交时间 .*2026`));
  await narrowBranch.selectOption(orphanRef);
  await narrow.locator(".wv-navigator").getByText("该分支与基线无共同祖先，无法计算基线差异。").waitFor();
  assert.equal(await narrow.locator(".wv-counts, [data-wv-action=baseChanges]").count(), 0);
  await narrow.getByRole("button", {name: "工作区文件", exact: true}).click();
  await narrow.locator('[data-wv-scope="file"][data-wv-path="README.md"]').click();
  await narrow.locator(".wv-content-head .wv-badge").getByText("工作区", {exact: true}).waitFor();
  await narrow.locator(".wv-tab .wv-badge").getByText("工作区", {exact: true}).waitFor();
  assert.equal(await narrow.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true);
  await narrow.goto(origin + "/workspace-viewer?task=missing");
  await narrow.getByText("该任务的工作区或工作树不可用。").waitFor();
  await narrow.goto(origin + "/workspace-viewer?task=" + task.id + "&base=" + encodeURIComponent("feature/a&b'c"));
  await narrow.locator('[data-wv-action="baseChanges"]').click();
  await narrow.locator('[data-wv-scope="base"]').first().click();
  assert.match(await narrow.locator(".wv-content-head .wv-badge").textContent(), /feature\/a&b'c/);
  await narrow.locator('[data-wv-action="wide"]').click();
  await narrow.keyboard.press("Control+p");
  assert.equal(await narrow.locator("[data-wv-quick]:focus").count(), 1);
  await mobile.ctx.close();
  const terminalLocales = {
    "en-US": {
      title: "Workspace terminal", lock: /LAN terminal locked/, allow: /Allow workspace terminals over LAN/,
      externalOrigin: "External terminal address",
      externalOriginHelp: /Saving requires the AHA2 computer or a direct address/,
      requiresDirectOrigin: "Terminal settings can only be changed on the AHA2 computer or via a direct address. Open http://localhost:8766 on that computer, or use the LAN direct address, then save.",
      save: "Save terminal setting", saved: "Workspace terminal setting saved.", refresh: "Refresh",
      new: "New terminal on this workspace host", split: "Split terminal side by side", input: "Terminal input",
      maximize: "Maximize terminal", restore: "Restore terminal height", expand: "Expand terminal",
      switcher: "Switch workspace", ssh: /Terminal 1 SSH/, close: "Close Terminal 2", first: "Terminal 1", second: "Terminal 2",
    },
    "zh-CN": {
      title: "工作区终端", lock: /局域网终端已锁定/, allow: /允许通过局域网访问终端/,
      externalOrigin: "终端外部访问地址",
      externalOriginHelp: /。保存需在本机或直连地址下进行/,
      requiresDirectOrigin: "终端设置只能在本机或通过直连地址修改：请在运行 AHA2 的电脑上打开 http://localhost:8766，或使用局域网直连地址后再保存。",
      save: "保存终端设置", saved: "工作区终端设置已保存。", refresh: "刷新",
      new: "在当前工作区主机新建终端", split: "分屏（左右两栏）", input: "终端输入",
      maximize: "最大化终端", restore: "恢复终端高度", expand: "展开终端",
      switcher: "切换工作区", ssh: /终端 1 SSH/, close: "关闭 终端 2", first: "终端 1", second: "终端 2",
    },
  };
  for (const [width, locale] of [[1280, "en-US"], [1024, "en-US"], [390, "en-US"], [1024, "zh-CN"]]) {
    const labels = terminalLocales[locale];
    const terminal = await context(width, locale, true);
    const page = await terminal.ctx.newPage();
    await page.goto(origin + "/workspace-viewer?task=" + task.id);
    const lock = page.getByRole("link", {name: labels.lock});
    await lock.waitFor();
    const drawer = page.locator(".wv-terminal:visible");
    assert.equal(Math.round((await drawer.boundingBox()).height), 37);
    assert.equal(await drawer.getByRole("tab").count(), 0);
    assert.equal(terminal.terminalRequests.length, 0);
    const openingSettings = page.waitForEvent("popup");
    await lock.click();
    const settings = await openingSettings;
    await settings.waitForURL("**/#other");
    const title = settings.locator("section:has(> #workspace-terminal-settings-form) > .panel-head");
    await title.getByText(labels.title, {exact: true}).waitFor();
    const toggle = settings.getByRole("checkbox", {name: labels.allow});
    assert.equal(await toggle.isChecked(), false);
    await toggle.check();
    await settings.getByRole("button", {name: labels.save}).click();
    await settings.getByText(labels.saved).waitFor();
    await settings.reload();
    await settings.locator('[name="workspace_terminal_lan"]:checked').waitFor();
    const externalOrigin = settings.getByRole("textbox", {name: labels.externalOrigin});
    await settings.getByText(labels.externalOriginHelp).waitFor();
    assert.equal(await externalOrigin.inputValue(), "");
    terminal.failTerminal("PUT", "origin_rejected", 403);
    await externalOrigin.fill("https://proxy.example");
    await settings.getByRole("button", {name: labels.save}).click();
    await settings.getByText(labels.requiresDirectOrigin, {exact: true}).waitFor();
    assert.equal(await settings.getByText("origin_rejected").count(), 0);
    terminal.clearTerminalFault("PUT");

    await externalOrigin.fill("https://proxy.example");
    const addressSave = settings.waitForRequest(request =>
      request.method() === "PUT" && request.url().endsWith("/settings/security/workspace-terminal"));
    await settings.getByRole("button", {name: labels.save}).click();
    const saveRequest = await addressSave;
    assert.deepEqual(saveRequest.postDataJSON(), {workspace_terminal_external_origin: "https://proxy.example"});
    assert.equal(await saveRequest.headerValue("x-csrf-token"), "fixture");
    await settings.getByText(labels.saved).waitFor();
    await settings.reload();
    await externalOrigin.waitFor();
    // The settings shell mounts before the asynchronous security read.
    await settings.locator('#workspace-terminal-settings-form [name="workspace_terminal_lan"]:checked').waitFor();
    assert.equal(await externalOrigin.inputValue(), "https://proxy.example");
    assert.equal(await toggle.isChecked(), true);
    await page.bringToFront();
    await page.getByRole("button", {name: labels.refresh, exact: true}).click();
    const left = drawer.locator('[data-pane="0"]');
    const right = drawer.locator('[data-pane="1"]');
    const terminalToggle = drawer.locator(".wv-term-toggle");
    await drawer.getByRole("button", {name: locale === "zh-CN" ? "新建并展开终端" : "Create and expand terminal", exact: true}).waitFor();
    assert.equal(await terminalToggle.getAttribute("aria-expanded"), "false");
    assert.equal(terminal.terminalRequests.filter(({method}) => method === "POST").length, 0);
    const assertAligned = async () => {
      const editor = await page.locator(".wv-editor").boundingBox();
      const rect = await drawer.boundingBox();
      assert.equal(rect.x, editor.x);
      assert.equal(rect.width, editor.width);
    };
    await assertAligned();
    if (width === 1280) {
      const side = page.locator(".wv-side");
      const sideToggle = page.locator(".wv-side-toggle");
      const splitter = page.getByRole("separator", {name: "Resize file sidebar"});
      const originalWidth = (await side.boundingBox()).width;
      const splitRect = await splitter.boundingBox();
      await page.mouse.move(splitRect.x + splitRect.width / 2, splitRect.y + 100);
      await page.mouse.down();
      await page.mouse.move(splitRect.x + splitRect.width / 2 + 74, splitRect.y + 100, {steps: 4});
      await page.mouse.up();
      const resized = (await side.boundingBox()).width;
      assert.ok(resized >= originalWidth + 70);
      assert.equal(Number(await splitter.getAttribute("aria-valuenow")), resized);
      await assertAligned();
      await sideToggle.focus();
      await page.keyboard.press("Enter");
      assert.equal(await sideToggle.getAttribute("aria-expanded"), "false");
      await page.locator("#wv-side-content").waitFor({state: "hidden"});
      await assertAligned();
      await page.reload();
      await page.locator(".wv-side-toggle[aria-expanded=false]").waitFor();
      await sideToggle.click();
      assert.equal((await side.boundingBox()).width, resized);
      await splitter.focus();
      await page.keyboard.press("ArrowLeft");
      assert.equal((await side.boundingBox()).width, resized - 8);
      await splitter.dblclick();
      assert.equal((await side.boundingBox()).width, originalWidth);
      await splitter.press("ArrowRight");
      await page.getByRole("button", {name: "Reset file sidebar width"}).click();
      assert.equal((await side.boundingBox()).width, originalWidth);
    }
    await drawer.getByRole("button", {name: locale === "zh-CN" ? "新建并展开终端" : "Create and expand terminal", exact: true}).waitFor();
    for (const tag of ["input", "textarea", "div"]) {
      const allowed = await page.evaluate(tag => {
        const input = document.createElement(tag);
        if (tag === "div") input.contentEditable = "true";
        document.querySelector(".workspace-viewer").append(input);
        const allowed = input.dispatchEvent(new KeyboardEvent("keydown", {code: "Backquote", ctrlKey: true, bubbles: true, cancelable: true}));
        input.remove();
        return allowed;
      }, tag);
      assert.equal(allowed, true, `shortcut should leave ${tag} alone`);
    }
    assert.equal(await terminalToggle.getAttribute("aria-expanded"), "false");
    assert.equal(terminal.terminalRequests.filter(({method}) => method === "POST").length, 0);
    await page.keyboard.press("Control+Backquote");
    await left.getByText(/PTY fixture for pty-1/).waitFor();
    assert.equal(await left.locator(".wv-term-cwd").textContent(), "/resolved/worktree");
    assert.equal(await left.locator(".wv-term-cwd").evaluate(el => getComputedStyle(el).direction), "ltr");
    await drawer.getByRole("button", {name: labels.new}).click();
    await left.getByText(/PTY fixture for pty-2/).waitFor();
    assert.equal(await drawer.getByRole("tab").count(), 2);
    await drawer.getByRole("button", {name: labels.split}).click();
    await right.getByText(/PTY fixture for pty-1/).waitFor();
    assert.equal(await drawer.locator(".wv-term-tab.in-other").count(), 1);
    const [leftRect, rightRect] = await Promise.all([left.boundingBox(), right.boundingBox()]);
    assert.ok(Math.abs(leftRect.width - rightRect.width) <= 2 && leftRect.x + leftRect.width <= rightRect.x + 1);
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true);
    await left.getByRole("textbox", {name: labels.input}).focus();
    await page.keyboard.press("X");
    await left.getByText("echo=X", {exact: true}).waitFor();
    assert.ok(terminal.terminalMessages.some(({data}) => typeof data === "string" && JSON.parse(data).cols > 1));

    const resizer = drawer.locator(".wv-term-resizer");
    const initialHeight = (await drawer.boundingBox()).height;
    const drag = await resizer.boundingBox();
    await page.mouse.move(drag.x + drag.width / 2, drag.y + 4);
    await page.mouse.down();
    await page.mouse.move(drag.x + drag.width / 2, drag.y + 74, {steps: 4});
    await page.mouse.up();
    assert.ok((await drawer.boundingBox()).height < initialHeight - 50);
    await resizer.dblclick();
    assert.equal((await drawer.boundingBox()).height, initialHeight);
    await drawer.getByRole("button", {name: labels.maximize}).click();
    const maxHeight = await page.locator(".wv-editor").evaluate(editor =>
      editor.clientHeight - Math.max(18, editor.querySelector(".wv-tabs").clientHeight));
    assert.equal((await drawer.boundingBox()).height, maxHeight);
    await drawer.getByRole("button", {name: labels.restore}).click();
    assert.equal((await drawer.boundingBox()).height, initialHeight);

    await left.getByRole("textbox", {name: labels.input}).focus();
    await page.keyboard.press("Control+Backquote");
    await left.waitFor({state: "hidden"});
    assert.equal(Math.round((await drawer.boundingBox()).height), 37);
    assert.equal(await drawer.getByRole("tab").count(), 2);
    await drawer.getByRole("button", {name: labels.expand}).click();
    await left.getByText("echo=X", {exact: true}).waitFor();

    const switcher = page.getByRole("combobox", {name: labels.switcher});
    await switcher.selectOption("ssh-workspace");
    await drawer.getByRole("button", {name: locale === "zh-CN" ? "新建并展开终端" : "Create and expand terminal", exact: true}).waitFor();
    assert.equal(terminal.terminalRequests.filter(({method}) => method === "POST").length, 2);
    await drawer.getByRole("button", {name: locale === "zh-CN" ? "新建并展开终端" : "Create and expand terminal", exact: true}).click();
    await drawer.getByRole("tab", {name: labels.ssh}).waitFor();
    assert.equal(await drawer.getByRole("tab").count(), 1);
    await left.getByText(/PTY fixture for pty-3/).waitFor();
    assert.equal(await left.locator(".wv-term-cwd").textContent(), "/srv/workspace");
    assert.ok(terminal.terminalRequests.some(({method, workspace}) => method === "POST" && workspace === "ssh-workspace"));
    await switcher.selectOption("");
    await right.getByText(/PTY fixture for pty-1/).waitFor();
    await left.getByText("echo=X", {exact: true}).waitFor();
    assert.equal(terminal.terminalRequests.filter(({method}) => method === "POST").length, 3);

    await drawer.getByRole("button", {name: labels.close}).click();
    await drawer.getByRole("tab", {name: labels.second, exact: true}).waitFor({state: "hidden"});
    assert.ok(terminal.terminalRequests.some(({method, path}) => method === "DELETE" && path.endsWith("/pty-2")));
    await terminalToggle.click();
    await page.reload();
    await drawer.getByRole("tab", {name: labels.first, exact: true}).waitFor();
    assert.equal(await terminalToggle.getAttribute("aria-expanded"), "false");
    await page.keyboard.press("Control+Backquote");
    await left.getByText(/PTY fixture for pty-1/).waitFor();
    assert.equal(terminal.terminalRequests.filter(({method}) => method === "POST").length, 3);

    await drawer.locator("[data-close]").click();
    await drawer.getByRole("tab").waitFor({state: "hidden"});
    await page.reload();
    await drawer.locator(".wv-term-toggle[aria-expanded=true]").waitFor();
    assert.equal(terminal.terminalRequests.filter(({method}) => method === "POST").length, 3);

    await toggle.uncheck();
    const revoke = settings.waitForResponse(response =>
      response.request().method() === "PUT" && response.url().endsWith("/settings/security/workspace-terminal"));
    await settings.getByRole("button", {name: labels.save}).click();
    assert.ok((await revoke).ok());
    await page.getByRole("button", {name: labels.refresh, exact: true}).click();
    await lock.waitFor();
    await terminal.ctx.close();
    console.log(`Workspace terminal and LAN settings verified at ${width}px (${locale})`);
  }

  const failures = await context(1024, "en-US", true);
  failures.allowTerminal();
  failures.failTerminal("POST", "workspace_terminal_check_failed", 503);
  const errorsPage = await failures.ctx.newPage();
  await errorsPage.goto(origin + "/workspace-viewer?task=" + task.id);
  await errorsPage.getByRole("button", {name: "Create and expand terminal", exact: true}).click();
  const feedback = errorsPage.locator(".wv-term-feedback");
  await errorsPage.getByText("Terminal access could not be verified. Try again.", {exact: true}).waitFor();
  await errorsPage.getByRole("button", {name: "Refresh", exact: true}).click();
  await feedback.waitFor({state: "hidden"});
  assert.equal(failures.terminalRequests.filter(({method}) => method === "POST").length, 1);
  const newTerminal = errorsPage.getByRole("button", {name: "New terminal on this workspace host"});
  for (const [code, status, message] of [
    ["workspace_terminal_unsupported", 422, "This workspace does not support terminals."],
    ["workspace_terminal_unavailable", 404, "Terminal unavailable for this workspace."],
    ["workspace_terminal_limit", 409, "This workspace can have up to 6 terminals."],
    ["workspace_terminal_start_failed", 503, "The workspace host could not start the terminal. Check the server logs."],
    ["workspace_terminal_access_revoked", 403, "Terminal access was revoked. Check your login and LAN terminal settings."],
    ["origin_rejected", 403, "Terminal origin check failed. Check the external terminal address and reverse proxy settings."],
    ["workspace_terminal_invalid_size", 400, "Terminal dimensions are out of range. Resize the window and try again."],
    ["workspace_terminal_invalid_target", 400, "The terminal request specifies an invalid workspace. Select the workspace again."],
    ["task_not_found", 404, "Task not found. Check the task list."],
  ]) {
    failures.failTerminal("POST", code, status);
    await newTerminal.click();
    await errorsPage.getByText(message, {exact: true}).waitFor();
  }
  failures.failTerminal("POST", "workspace_terminal_lan_locked", 403);
  await newTerminal.click();
  await errorsPage.getByRole("link", {name: /LAN terminal locked/}).waitFor();
  await feedback.waitFor({state: "hidden"});
  await failures.ctx.close();
  assert.deepEqual(errors, []);
  console.log("Workspace viewer verified at 360px, 390px, 430px, 768px, 1024px and 1280px in real Chromium");
} finally {
  await browser?.close();
  await new Promise(resolve => server.close(resolve));
}
