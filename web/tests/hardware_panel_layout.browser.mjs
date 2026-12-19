import assert from "node:assert/strict";
import {createServer} from "node:http";
import {readFile} from "node:fs/promises";
import {extname, resolve} from "node:path";
import {pathToFileURL} from "node:url";

const root = resolve(import.meta.dirname, "../..");
const assets = resolve(root, "web/dist");
const {chromium} = await import(pathToFileURL(process.env.AHA_PLAYWRIGHT_MODULE ||
  resolve(root, ".tools/web-validation/node_modules/playwright/index.mjs")));
const csp = (await readFile(resolve(root, "internal/httpapi/server.go"), "utf8")).match(/Set\("Content-Security-Policy", "([^"]+)"\)/)[1];
const mime = {".html": "text/html", ".js": "text/javascript", ".css": "text/css", ".png": "image/png", ".svg": "image/svg+xml"};

const server = createServer(async (request, response) => {
  const path = new URL(request.url, "http://localhost").pathname;
  const file = path.startsWith("/vendor/")
    ? resolve(root, "web", "." + path)
    : resolve(assets, path === "/" ? "index.html" : "." + path);
  try {
    assert.ok(file.startsWith(assets + "/") || file.startsWith(resolve(root, "web/vendor") + "/"));
    response.setHeader("Content-Security-Policy", csp);
    response.setHeader("Content-Type", mime[extname(file)] || "application/octet-stream");
    response.end(await readFile(file));
  } catch {
    response.writeHead(404).end();
  }
});
await new Promise(done => server.listen(0, "127.0.0.1", done));
const origin = "http://127.0.0.1:" + server.address().port;

const at = "2026-12-19T03:00:00Z";
const task = {
  id: "hw-layout-fixture",
  code: "task-1223",
  title: "Hardware layout verification",
  status: "waiting_user",
  project_id: "project_hw",
  workspace_id: "workspace_hw",
  collaboration_mode: "single",
  max_agents: 1,
  created_at: at,
  updated_at: at,
};
const agent = {
  agent_id: "main",
  role: "main",
  status: "idle",
  runtime_config_valid: true,
  backend: "agy",
  model_source: "agy_native",
  wire_model: "default",
  filesystem: "workspace-write",
  approval: "never",
};
const devices = [
  {id: "hw-1", resource_id: "hw-1", position: 0, mode: "serial", description: "主控板 COM3", access: "read_write", serial: {device: "/dev/ttyUSB0", baudrate: 115200}, network: {}},
  {id: "hw-2", resource_id: "hw-2", position: 1, mode: "network", description: "编译服务器", access: "read_write", serial: {}, network: {host: "10.0.0.2", port: 22, protocol: "ssh", ssh_auth: "auto"}},
  {id: "hw-3", resource_id: "hw-3", position: 2, mode: "network", description: "T32P-5166", access: "read_write", serial: {}, network: {host: "10.0.0.3", port: 23, protocol: "telnet", ssh_auth: "auto"}},
];

function apiFixture(boundDevices, allResources = boundDevices, language = "zh-CN") {
  const detail = {
    task,
    agents: [agent],
    turns: [],
    latest_round: null,
    hardware: boundDevices,
    hardware_resources: allResources,
    memory: {current_goal: "Verify hardware panel layout"},
  };
  const workspace = {
    id: "workspace_hw",
    project_id: task.project_id,
    name: "Hardware workspace",
    root_path: "/fixture",
    transport: "native",
    health: "ready",
    capabilities: {agy: {status: "ready"}},
  };
  return async route => {
    const url = new URL(route.request().url());
    const path = url.pathname;
    const pathInTask = path.slice(("/api/v1/tasks/" + task.id).length);
    let json = {};
    switch (path) {
      case "/api/v1/auth/status":
        json = {authenticated: true, csrf_token: "fixture", owner: {username: "owner"}};
        break;
      case "/api/v1/settings/general":
        json = {general: {language}};
        break;
      case "/api/v1/assistant":
        json = {assistant: {character: "none", enabled: false}, messages: []};
        break;
      case "/api/v1/projects":
        json = {projects: [{id: task.project_id, name: "AHA2", project_type: "git"}]};
        break;
      case "/api/v1/workspaces":
        json = {workspaces: [workspace]};
        break;
      case "/api/v1/tasks":
        json = {tasks: [task]};
        break;
      default:
        if (!path.startsWith("/api/v1/tasks/" + task.id)) break;
        if (pathInTask === "") json = detail;
        else if (pathInTask === "/channel-routes") json = {destinations: [], route: null, contacts: [], members: []};
        else if (pathInTask.includes("/conversation")) json = {conversation: {items: [], latest_sequence: 0}};
        else if (pathInTask.includes("/hardware/") && pathInTask.endsWith("/terminal")) {
          const isNet = pathInTask.includes("/network/");
          json = {
            status: {connected: false, read_only: false, endpoint: isNet ? "10.0.0.3:23" : "/dev/ttyUSB0"},
            stream: {items: [], latest_sequence: 0},
          };
        }
        break;
    }
    await route.fulfill({status: 200, contentType: "application/json", body: JSON.stringify(json)});
  };
}

async function openHardwarePanel(browser, viewport, {boundDevices = devices, allResources = devices, toolWidth = 65, language = "zh-CN"} = {}) {
  const context = await browser.newContext({viewport, locale: language});
  const page = await context.newPage();
  const errors = [];
  page.on("pageerror", error => errors.push(error.message));
  page.setDefaultTimeout(10000);
  await page.route("**/api/v1/**", apiFixture(boundDevices, allResources, language));
  await page.addInitScript(({taskObj, width}) => {
    window.EventSource = class extends EventTarget {
      constructor() {
        super();
        queueMicrotask(() => this.dispatchEvent(new Event("open")));
        this.timer = setInterval(() => this.dispatchEvent(new Event("heartbeat")), 2000);
      }
      close() { clearInterval(this.timer); }
    };
    localStorage.setItem("aha2.task-tool-layout", JSON.stringify({width, pinnedTool: ""}));
    sessionStorage.setItem("aha2.navigation", JSON.stringify({view: "tasks", taskID: taskObj.id, task: taskObj, agentID: "main"}));
  }, {taskObj: task, width: toolWidth});
  await page.goto(origin);
  await page.locator("#message-form textarea:enabled").waitFor();
  await page.locator('[data-task-tool="hardware"]').click();
  await page.locator("#hardware-tool").waitFor();
  return {context, page, errors};
}

function assertClose(actual, expected, tolerance, label) {
  assert.ok(Math.abs(actual - expected) <= tolerance, `${label}: expected ${actual} to be within ${tolerance}px of ${expected}`);
}

const browser = await chromium.launch({
  executablePath: process.env.AHA_BROWSER_EXECUTABLE,
  args: ["--no-sandbox"],
  headless: true,
});

try {
  // 1. Wide-screen split (1700x960, hardware panel >= 760px)
  {
    const {context, page, errors} = await openHardwarePanel(browser, {width: 1700, height: 960}, {toolWidth: 65});
    try {
      const collapsedMetrics = await page.evaluate(() => {
        const body = document.querySelector("#task-tool-panel-body").getBoundingClientRect();
        const consoleEl = document.querySelector(".hardware-console");
        const consoleRect = consoleEl.getBoundingClientRect();
        const configEl = document.querySelector(".hardware-config");
        const toggleRect = document.querySelector("#hardware-config-toggle").getBoundingClientRect();
        const triggerRect = document.querySelector("#hardware-title-group-trigger").getBoundingClientRect();
        return {
          body: {top: body.top, left: body.left, width: body.width, height: body.height},
          consoleRect: {top: consoleRect.top, left: consoleRect.left, width: consoleRect.width, height: consoleRect.height},
          consoleVisibility: getComputedStyle(consoleEl).visibility,
          configDisplay: getComputedStyle(configEl).display,
          toggleLeft: toggleRect.left,
          triggerLeft: triggerRect.left,
          ariaExpanded: document.querySelector("#hardware-config-toggle").getAttribute("aria-expanded"),
        };
      });
      assert.ok(collapsedMetrics.body.width >= 760, `wide hardware panel must be >= 760px, got ${collapsedMetrics.body.width}`);
      assert.equal(collapsedMetrics.configDisplay, "none", "collapsed wide config must be display:none (no 42px left rail)");
      assert.equal(collapsedMetrics.consoleVisibility, "visible");
      assertClose(collapsedMetrics.consoleRect.top, collapsedMetrics.body.top, 2, "wide collapsed console top");
      assertClose(collapsedMetrics.consoleRect.left, collapsedMetrics.body.left, 2, "wide collapsed console left");
      assertClose(collapsedMetrics.consoleRect.width, collapsedMetrics.body.width, 2, "wide collapsed console width");
      assertClose(collapsedMetrics.consoleRect.height, collapsedMetrics.body.height, 2, "wide collapsed console height");
      assert.ok(collapsedMetrics.toggleLeft < collapsedMetrics.triggerLeft, "config toggle must sit left of group dropdown");
      assert.equal(collapsedMetrics.ariaExpanded, "false");

      // Expand via toolbar button
      await page.locator("#hardware-config-toggle").click();
      await page.locator("#hardware-tool:not(.config-collapsed) .hardware-config[open]").waitFor();
      const expandedMetrics = await page.evaluate(() => {
        const body = document.querySelector("#task-tool-panel-body").getBoundingClientRect();
        const configEl = document.querySelector(".hardware-config");
        const configRect = configEl.getBoundingClientRect();
        const consoleEl = document.querySelector(".hardware-console");
        const consoleRect = consoleEl.getBoundingClientRect();
        const summary = document.querySelector(".hardware-config > summary");
        const collapseBtn = document.querySelector("#hardware-config-collapse");
        const toggleBtn = document.querySelector("#hardware-config-toggle");
        return {
          body: {top: body.top, left: body.left, width: body.width, height: body.height},
          configRect: {top: configRect.top, left: configRect.left, right: configRect.right, width: configRect.width, height: configRect.height},
          consoleRect: {top: consoleRect.top, left: consoleRect.left, right: consoleRect.right, width: consoleRect.width, height: consoleRect.height},
          consoleVisibility: getComputedStyle(consoleEl).visibility,
          summaryDisplay: getComputedStyle(summary).display,
          collapseDisplay: getComputedStyle(collapseBtn).display,
          toggleActive: toggleBtn.classList.contains("active"),
          toggleExpanded: toggleBtn.getAttribute("aria-expanded"),
        };
      });
      assertClose(expandedMetrics.configRect.width, 310, 4, "wide expanded config width");
      assert.equal(expandedMetrics.consoleVisibility, "visible", "wide expanded console must stay visible");
      assertClose(expandedMetrics.configRect.top, expandedMetrics.body.top, 2, "wide expanded config top");
      assertClose(expandedMetrics.consoleRect.top, expandedMetrics.configRect.top, 2, "wide expanded console top aligned with config");
      assert.ok(expandedMetrics.consoleRect.left >= expandedMetrics.configRect.right - 2, "wide expanded console must sit right of config");
      assertClose(expandedMetrics.consoleRect.height, expandedMetrics.body.height, 2, "wide expanded console height");
      assert.equal(expandedMetrics.summaryDisplay, "none", "wide expanded config hides mobile summary bar");
      assert.notEqual(expandedMetrics.collapseDisplay, "none", "wide expanded config shows collapse icon button");
      assert.equal(expandedMetrics.toggleActive, true);
      assert.equal(expandedMetrics.toggleExpanded, "true");

      // Collapse via toolbar toggle button -> restores full width
      await page.locator("#hardware-config-toggle").click();
      await page.locator("#hardware-tool.config-collapsed").waitFor();
      const restoredMetrics = await page.evaluate(() => {
        const body = document.querySelector("#task-tool-panel-body").getBoundingClientRect();
        const consoleRect = document.querySelector(".hardware-console").getBoundingClientRect();
        return {
          bodyWidth: body.width,
          bodyLeft: body.left,
          consoleWidth: consoleRect.width,
          consoleLeft: consoleRect.left,
          configDisplay: getComputedStyle(document.querySelector(".hardware-config")).display,
          ariaExpanded: document.querySelector("#hardware-config-toggle").getAttribute("aria-expanded"),
        };
      });
      assert.equal(restoredMetrics.configDisplay, "none");
      assertClose(restoredMetrics.consoleLeft, restoredMetrics.bodyLeft, 2, "restored console left");
      assertClose(restoredMetrics.consoleWidth, restoredMetrics.bodyWidth, 2, "restored console full width");
      assert.equal(restoredMetrics.ariaExpanded, "false");

      // Expand again, then collapse via #hardware-config-collapse -> stays in sync
      await page.locator("#hardware-config-toggle").click();
      await page.locator("#hardware-tool:not(.config-collapsed) .hardware-config[open]").waitFor();
      await page.locator("#hardware-config-collapse").click();
      await page.locator("#hardware-tool.config-collapsed").waitFor();
      assert.equal(await page.locator("#hardware-config-toggle").getAttribute("aria-expanded"), "false");

      assert.deepEqual(errors, []);
      console.log("Wide-screen hardware layout geometry verified (1700x960, panel width=" + Math.round(collapsedMetrics.body.width) + "px)");
    } finally {
      await context.close();
    }
  }

  // 2. Mobile narrow screen (390x844)
  {
    const {context, page, errors} = await openHardwarePanel(browser, {width: 390, height: 844});
    try {
      const mobileCollapsed = await page.evaluate(() => {
        const bodyEl = document.querySelector("#task-tool-panel-body");
        const body = bodyEl.getBoundingClientRect();
        const consoleRect = document.querySelector(".hardware-console").getBoundingClientRect();
        const configEl = document.querySelector(".hardware-config");
        const toggleRect = document.querySelector("#hardware-config-toggle").getBoundingClientRect();
        const triggerRect = document.querySelector("#hardware-title-group-trigger").getBoundingClientRect();
        const statusRect = document.querySelector("#hardware-status").getBoundingClientRect();
        return {
          body: {top: body.top, left: body.left, width: body.width, height: body.height, scrollWidth: bodyEl.scrollWidth, clientWidth: bodyEl.clientWidth},
          consoleRect: {top: consoleRect.top, left: consoleRect.left, width: consoleRect.width, height: consoleRect.height},
          configDisplay: getComputedStyle(configEl).display,
          toggleTop: toggleRect.top,
          toggleLeft: toggleRect.left,
          triggerLeft: triggerRect.left,
          statusTop: statusRect.top,
          transportText: document.querySelector(".hardware-transport-label")?.textContent?.trim(),
          hasActions: Boolean(
            document.querySelector("#hardware-connect")
            && document.querySelector("#hardware-disconnect")
            && document.querySelector("#hardware-auto-copy")
            && document.querySelector("#hardware-copy-output")
            && document.querySelector("#hardware-clear-output")
            && document.querySelector(".hardware-terminal-keys")
            && document.querySelector("#hardware-send-form")
          ),
        };
      });
      assert.ok(mobileCollapsed.body.width < 760, `mobile panel width should be < 760px, got ${mobileCollapsed.body.width}`);
      assert.ok(mobileCollapsed.body.scrollWidth <= mobileCollapsed.body.clientWidth + 1, "mobile hardware panel must not overflow horizontally");
      assert.equal(mobileCollapsed.configDisplay, "none", "mobile collapsed state must not show top config bar");
      assertClose(mobileCollapsed.consoleRect.top, mobileCollapsed.body.top, 2, "mobile collapsed console flush top");
      assertClose(mobileCollapsed.consoleRect.height, mobileCollapsed.body.height, 2, "mobile collapsed console full height");
      assert.ok(mobileCollapsed.toggleLeft < mobileCollapsed.triggerLeft, "mobile config toggle sits left of device picker");
      assertClose(mobileCollapsed.toggleTop, mobileCollapsed.statusTop, 8, "mobile row 1 keeps toggle, switcher, transport and status on one row");
      assert.equal(mobileCollapsed.transportText, "串口");
      assert.equal(mobileCollapsed.hasActions, true);

      // Device dropdown portal opens cleanly above xterm and switches device (serial -> network)
      await page.locator("#hardware-title-group-trigger").click();
      const menu = page.locator("body > #hardware-title-group-menu.hardware-title-group-menu-portal");
      await menu.waitFor({state: "visible"});
      const lastItem = menu.locator('[data-hardware-title-group="hw-3"]');
      const lastBox = await lastItem.boundingBox();
      assert.ok(lastBox && lastBox.width > 0 && lastBox.height > 0, "dropdown option must have positive box");
      const hitIsMenu = await page.evaluate(({x, y}) => {
        const el = document.elementFromPoint(x, y);
        return Boolean(el && el.closest("#hardware-title-group-menu"));
      }, {x: lastBox.x + lastBox.width / 2, y: lastBox.y + lastBox.height / 2});
      assert.equal(hitIsMenu, true, "dropdown menu option must not be occluded by terminal layer");
      await lastItem.click();
      await page.waitForFunction(() => document.querySelector("#hardware-title-group-trigger span")?.textContent === "T32P-5166");
      assert.equal(await page.locator(".hardware-transport-label").innerText(), "网络");

      // Expand config via toolbar button -> covers panel, hides console, xterm does not bleed through
      await page.locator("#hardware-config-toggle").click();
      await page.locator("#hardware-tool:not(.config-collapsed) .hardware-config[open]").waitFor();
      const mobileExpanded = await page.evaluate(() => {
        const body = document.querySelector("#task-tool-panel-body").getBoundingClientRect();
        const configEl = document.querySelector(".hardware-config");
        const configRect = configEl.getBoundingClientRect();
        const consoleEl = document.querySelector(".hardware-console");
        const summary = document.querySelector(".hardware-config > summary");
        const centerHit = document.elementFromPoint(body.left + body.width / 2, body.top + body.height / 2);
        return {
          body: {top: body.top, left: body.left, width: body.width, height: body.height},
          configRect: {top: configRect.top, left: configRect.left, width: configRect.width, height: configRect.height},
          consoleVisibility: getComputedStyle(consoleEl).visibility,
          summaryText: summary.textContent.trim(),
          hitInsideConfig: Boolean(centerHit && centerHit.closest(".hardware-config")),
        };
      });
      assertClose(mobileExpanded.configRect.top, mobileExpanded.body.top, 2, "mobile expanded config top");
      assertClose(mobileExpanded.configRect.height, mobileExpanded.body.height, 2, "mobile expanded config height");
      assert.equal(mobileExpanded.consoleVisibility, "hidden", "mobile expanded hides underlying console");
      assert.equal(mobileExpanded.summaryText, "返回终端");
      assert.equal(mobileExpanded.hitInsideConfig, true, "xterm must not bleed through mobile config overlay");

      // Click summary "返回终端" -> returns to terminal and syncs toolbar toggle
      await page.locator(".hardware-config > summary").click();
      await page.locator("#hardware-tool.config-collapsed").waitFor();
      assert.equal(await page.locator("#hardware-config-toggle").getAttribute("aria-expanded"), "false");
      assert.equal(await page.locator(".hardware-console").evaluate(el => getComputedStyle(el).visibility), "visible");

      assert.deepEqual(errors, []);
      console.log("Mobile narrow hardware layout geometry verified (390x844)");
    } finally {
      await context.close();
    }
  }

  // 3. Empty state (no hardware bound): opens config by default on both wide and mobile
  for (const viewport of [{width: 1700, height: 960}, {width: 390, height: 844}]) {
    const {context, page, errors} = await openHardwarePanel(browser, viewport, {boundDevices: [], allResources: [], toolWidth: 65});
    try {
      await page.locator("#hardware-tool:not(.config-collapsed) .hardware-config[open]").waitFor();
      assert.match(await page.locator(".hardware-empty").innerText(), /系统还没有硬件资源/);
      assert.equal(await page.locator("#hardware-config-toggle").getAttribute("aria-expanded"), "true");
      assert.deepEqual(errors, []);
      console.log(`Empty hardware state verified at ${viewport.width}x${viewport.height}`);
    } finally {
      await context.close();
    }
  }

  // 4. English locale translations for toolbar toggle and mobile back-to-terminal bar
  {
    const {context, page, errors} = await openHardwarePanel(browser, {width: 390, height: 844}, {language: "en-US"});
    try {
      const toggle = page.locator("#hardware-config-toggle");
      assert.equal(await toggle.getAttribute("title"), "Connection configuration");
      assert.equal(await toggle.getAttribute("aria-label"), "Connection configuration");
      await toggle.click();
      await page.locator("#hardware-tool:not(.config-collapsed) .hardware-config[open]").waitFor();
      assert.equal((await page.locator(".hardware-config > summary").innerText()).trim(), "Back to terminal");
      assert.deepEqual(errors, []);
      console.log("English hardware config toggle & back-to-terminal copy verified (en-US)");
    } finally {
      await context.close();
    }
  }
} finally {
  await browser.close();
  await new Promise(done => server.close(done));
}
