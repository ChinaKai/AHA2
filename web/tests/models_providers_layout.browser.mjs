import assert from "node:assert/strict";
import {createServer} from "node:http";
import {readFile} from "node:fs/promises";
import {extname, resolve} from "node:path";
import {pathToFileURL} from "node:url";

const root = resolve(import.meta.dirname, "../..");
const types = {".html": "text/html", ".js": "text/javascript", ".css": "text/css", ".svg": "image/svg+xml"};

function fixture({language, accounts, noLogin}) {
  const now = new Date().toISOString();
  const reset = "2026-12-11T22:00:00Z";
  const windowUsage = utilization => ({utilization, remaining_percent: 100 - utilization, resets_at: reset});
  const codex = Array.from({length: 3}, (_, index) => ({
    id: "codex-" + index, account_id: "team-" + index, label: "Codex " + index, email: "codex" + index + "@example.test",
    plan_type: "pro", status: "ready", credential_configured: true, usage_updated_at: now, models_updated_at: now,
    usage: {reset_credits_available: index === 0 ? 1 : 0, rate_limits: [{
      id: "codex", primary_window: {used_percent: 90, limit_window_seconds: 18000, reset_at: Date.parse(reset) / 1000},
      secondary_window: {used_percent: 54, limit_window_seconds: 604800, reset_at: Date.parse(reset) / 1000},
    }]},
  }));
  const claude = Array.from({length: 3}, (_, index) => ({
    id: "claude-" + index, label: "Claude " + index, email: "claude" + index + "@example.test",
    subscription_type: "max", status: "ready", credential_configured: true, last_used_at: now, usage_updated_at: now,
    usage: {five_hour: windowUsage(12), seven_day: windowUsage(59), model_limits: [{display_name: "Fable", ...windowUsage(77.3)}]},
  }));
  const agy = accounts?.[0] ?? {id: "agy-0", label: "Antigravity", email: "agy@example.test", credential_configured: true, last_used_at: now};
  const local = noLogin ? null : {email: agy.email, account_id: agy.id};
  const usage = {checked_at: now, groups: ["Gemini Models", "Claude and GPT models"].map(name => ({
    name, weekly: {remaining_fraction: 0.71, reset_time: reset}, "5h": {remaining_fraction: 0.45, reset_time: reset},
  }))};
  const requests = window.fixtureRequests = [];
  window.finishUsage = {};
  const localIDs = noLogin ? {} : {Codex: "codex-0", Claude: "claude-0"};
  let tokenSeq = 0;
  window.localChecks = [];
  window.EventSource = class { close() {} addEventListener() {} };
  window.fetch = async (input, init = {}) => {
    const path = new URL(input instanceof Request ? input.url : input, location.origin).pathname;
    requests.push([path, init.method || "GET"]);
    if (path.endsWith("/refresh")) window.localChecks.push([path, new Headers(init.headers).get("X-AHA-Local-Login")]);
    if (path.endsWith("/switch-local")) {
      const provider = path.includes("codex-accounts") ? "Codex" : "Claude";
      const item = (provider === "Codex" ? codex : claude)[0];
      const body = JSON.parse(init.body);
      if (init.method !== "POST" || body.host !== "fixture-host" || body.host_os !== "linux" ||
          body.host_user !== "fixture-user" || body.email !== item.email ||
          body.scope !== (item.account_id || "") || body.confirmed !== true || !body.switch_token) {
        throw new Error("wrong target or missing confirmation");
      }
      if (window.deferLogin) {
        await new Promise(resolve => { window.finishLogin = resolve; });
        return Response.json({ok: true, account_id: item.id, switched: true, switched_at: now, local_account_id: item.id, local_state: "matched", store: "file"});
      }
      if (window.loginFailure) {
        return Response.json({error: window.loginFailure, message: "private-marker"}, {status: 409});
      }
      localIDs[provider] = item.id;
      if (window.failListAfterSwitch === provider) {
        window.listRefresh503 = provider;
      }
      return Response.json({ok: true, account_id: item.id, switched: true, switched_at: now, local_account_id: item.id, local_state: "matched", store: "file"});
    }
    if ((path === "/api/v1/codex-accounts" && window.listRefresh503 === "Codex") ||
        (path === "/api/v1/claude-accounts" && window.listRefresh503 === "Claude")) {
      return Response.json({error: "service_unavailable"}, {status: 503});
    }
    const account = (accounts && path.endsWith("/local-usage")) ? agy : accounts?.find(item => path === `/api/v1/agy-accounts/${item.id}/usage`);
    if (account) {
      const remaining_fraction = account === agy ? 0.71 : 0.32;
      await new Promise(resolve => { window.finishUsage[account.id] = resolve; });
      return Response.json({account_id: account.id, usage: {...usage,
        groups: usage.groups.map(group => ({...group, weekly: {...group.weekly, remaining_fraction}}))}});
    }
    const localState = (provider, list) => {
      const id = localIDs[provider];
      const matched = id ? list.find(item => item.id === id) : undefined;
      return {
        state: matched ? "matched" : "none",
        account_id: matched?.id || "",
        email: matched?.email || "",
        scope: matched?.account_id || "",
        store: "file",
        switchable: true,
        fingerprint: "fp-" + (id || "none"),
      };
    };
    const tokenExpiry = new Date(Date.now() + 300000).toISOString();
    const responses = {
      "/api/v1/auth/status": {authenticated: true, csrf_token: "test", owner: {id: "owner", username: "owner"}},
      "/api/v1/settings/general": {general: {language}},
      "/api/v1/assistant": {assistant: {character: "none", enabled: false}, messages: []},
      "/api/v1/tasks": {tasks: [], counts: {status: {}, project: {}, device: {}}},
      "/api/v1/providers": {providers: []},
      "/api/v1/models": {models: []},
      "/api/v1/codex-accounts": {
        accounts: codex, host: "fixture-host", host_os: "linux", host_user: "fixture-user",
        local_account_id: localIDs.Codex || "", local_login: localState("Codex", codex),
        switch_token: "tok-codex-" + (++tokenSeq), switch_token_expires_at: tokenExpiry,
      },
      "/api/v1/codex-accounts/codex-0/refresh": {account: codex[0]},
      "/api/v1/claude-accounts": {
        accounts: claude, host: "fixture-host", host_os: "linux", host_user: "fixture-user",
        local_account_id: localIDs.Claude || "", local_login: localState("Claude", claude),
        switch_token: "tok-claude-" + (++tokenSeq), switch_token_expires_at: tokenExpiry,
      },
      "/api/v1/claude-accounts/claude-0/refresh": {account: claude[0]},
      "/api/v1/agy-accounts": {accounts: accounts ?? [agy], host: "fixture-host", switch_supported: true, local_login: local, local_usage: accounts ? null : {email: agy.email, usage}},
      "/api/v1/agy-accounts/local-usage": {usage},
      "/api/v1/agy-accounts/agy-0/usage": {account_id: agy.id, usage},
    };
    return Response.json(responses[path] || {});
  };
}

function measureAgyRows(rows) {
  const box = element => element.getBoundingClientRect();
  const overlaps = (a, b) => a.left < b.right && b.left < a.right && a.top < b.bottom && b.top < a.bottom;
  const textRects = element => {
    const range = document.createRange();
    range.selectNodeContents(element);
    return [...range.getClientRects()];
  };
  return rows.map(row => {
    const detail = row.querySelector(".agy-account-detail");
    const actions = row.querySelector(".agy-account-actions");
    const small = detail.querySelector("small");
    const subtitle = textRects(small);
    const controls = [...actions.children];
    const badges = [...detail.querySelectorAll(".status")];
    const name = detail.querySelector("strong");
    const label = textRects(name);
    // The outer row can fit even when text or the local badge escapes the detail cell.
    const parts = [...label, ...subtitle, ...badges.map(box), ...controls.map(box)];
    const outside = (inner, outer) => inner.left < outer.left - 1 || inner.right > outer.right + 1;
    return {
      width: detail.clientWidth,
      overflow: detail.scrollWidth - detail.clientWidth,
      visible: [name, small, ...badges, ...controls].every(el => el.checkVisibility({opacityProperty: true, visibilityProperty: true})),
      hit: controls.filter(el => el.matches("button")).every(button => {
        const {left, top, width, height} = box(button);
        return button.contains(document.elementFromPoint(left + width / 2, top + height / 2));
      }),
      lines: new Set(subtitle.map(rect => rect.top)).size,
      stacked: box(actions).top >= box(detail).bottom,
      overlap: parts.some((rect, i) => parts.slice(i + 1).some(other => overlaps(rect, other))),
      spill: [row, detail, actions, ...controls, ...badges, ...row.querySelectorAll(".agy-usage-result")]
        .some(el => el.scrollWidth > el.clientWidth + 1 || el.scrollHeight > el.clientHeight + 1)
        || [...label, ...subtitle, ...badges.map(box)].some(rect => outside(rect, box(detail)))
        || controls.some(el => outside(box(el), box(actions)) || textRects(el).some(rect => outside(rect, box(el)))),
    };
  });
}

async function verifyAgyRows(browser, url, language) {
  const accounts = ["primary", "backup"].map((name, i) => ({
    id: "agy-account_0123456789ab" + (i ? "b2345678" : "a1234567"),
    label: i ? "Backup" : "Primary", email: name + ".antigravity+team-workspace@example.test",
    credential_configured: true, last_used_at: "2026-12-11T12:34:56Z",
  }));
  const zh = language === "zh-CN";
  const page = await browser.newPage({locale: language, timezoneId: "UTC"});
  const errors = [];
  page.on("pageerror", error => errors.push(error.message));
  try {
    page.setDefaultTimeout(6000);
    await page.addInitScript(fixture, {language, accounts});
    await page.goto(url);
    const panel = page.locator(".agy-account-panel");
    const rows = panel.locator(".agy-account-row");
    await rows.nth(1).waitFor();
    await page.evaluate(() => document.fonts.ready);
    assert.equal(await rows.count(), 2);
    assert.equal(await rows.locator(".agy-account-name .status").innerText(), zh ? "本机登录" : "Local login");
    assert.deepEqual(await rows.locator(".agy-account-actions .status").allInnerTexts(), Array(2).fill(zh ? "已配置" : "Configured"));
    const refresh = rows.locator('[data-account-action="refresh"]');
    const check = zh ? "刷新额度" : "Refresh quota";
    assert.equal(await rows.getByRole("button", {name: check, exact: true}).count(), 2);
    assert.equal(await rows.first().locator("#check-local-agy-usage").count(), 1);
    assert.equal(await rows.first().locator("[data-managed-usage], [data-account-action=swap]").count(), 0);
    assert.equal(await rows.last().locator("[data-managed-usage]").count(), 1);
    assert.equal(await rows.last().locator("[data-switch-local-agy-account]").getAttribute("title"), zh ? "切到本机" : "Switch local login");
    assert.equal(await rows.locator(".agy-usage-result").count(), 2);
    assert.equal(await rows.getByRole("button", {name: zh ? "删除 agy 账号" : "Delete agy account"}).count(), 2);
    for (const [i, account] of accounts.entries()) {
      assert.equal(await rows.nth(i).locator(".agy-account-detail small").innerText(),
        `${account.email} · ${zh ? "上次使用" : "Last used"} 2026-12-11 12:34:56 · ID …${account.id.slice(-8)}`);
    }
    const resize = width => page.setViewportSize({width, height: 1100});
    const measure = () => rows.evaluateAll(measureAgyRows);
    const center = () => panel.evaluate(el => el.scrollIntoView({block: "center", behavior: "instant"}));
    const verify = async width => {
      await center();
      const metrics = await measure();
      console.log(language, width, JSON.stringify(metrics));
      for (const m of metrics) {
        // At the default 14px size, even the narrowest side-by-side detail gets 10em.
        assert.ok(m.width >= 140 && m.lines > 0 && m.lines <= 5 && m.visible && m.hit && !m.overlap && !m.spill,
          `${language} ${width}: ${JSON.stringify(m)}`);
      }
      return metrics;
    };

    for (const width of [390, 350, 387, 388, 400, 412, 430, 760, 761, 1040, 1041, 1440, 1920]) {
      await resize(width);
      if (width === 390 && zh && process.env.AHA_BROWSER_SCREENSHOT_DIR) {
        await center();
        await panel.screenshot({path: resolve(process.env.AHA_BROWSER_SCREENSHOT_DIR, "agy-390.png")});
      }
      const metrics = await verify(width);
      if (width <= 430) assert.ok(metrics.every(m => m.stacked));
      if (width === 1920 || (zh && width === 1440)) assert.ok(metrics.every(m => !m.stacked));
    }

    // Find each row's actual wrap point. Locale, font metrics and the switch button affect it.
    const checkWrap = async (i, low, high) => {
      while (high - low > 1) {
        const mid = Math.floor((low + high) / 2);
        await resize(mid);
        if ((await measure())[i].stacked) low = mid;
        else high = mid;
      }
      await resize(low);
      assert.ok((await verify(low))[i].stacked);
      await resize(high);
      assert.ok(!(await verify(high))[i].stacked);
    };
    for (const i of [0, 1]) {
      await checkWrap(i, 430, 760);
      await checkWrap(i, 1041, 1920);
    }

    await resize(390);
    await center();
    const confirmations = [];
    page.on("dialog", dialog => {
      confirmations.push(dialog.type());
      void dialog.dismiss();
    });
    for (const button of await rows.locator("[data-switch-local-agy-account], [data-delete-agy-account]").all()) {
      await button.click();
    }
    assert.deepEqual(confirmations, ["confirm", "confirm", "confirm"]);
    for (const button of await refresh.all()) await button.click();
    assert.equal(await rows.locator('[data-account-action="refresh"]:disabled[aria-busy=true] svg.spin').count(), 2);
    await verify("390 pending");
    for (const i of [1, 0]) {
      await page.evaluate(id => window.finishUsage[id](), accounts[i].id);
      const result = rows.nth(i).locator(".agy-usage-result progress").first();
      await result.waitFor();
      assert.equal(await result.getAttribute("value"), i ? "32" : "71");
      assert.equal(await refresh.nth(i).getAttribute("title"), check);
      assert.ok(await refresh.nth(i).isEnabled());
      if (i) assert.ok(await refresh.first().isDisabled());
      await verify(`390 result ${i}`);
    }
    if (process.env.AHA_BROWSER_SCREENSHOT_DIR) {
      await panel.screenshot({quality: 82, path: resolve(process.env.AHA_BROWSER_SCREENSHOT_DIR, `usage-${language}-390.jpg`)});
    }
    assert.deepEqual(await page.evaluate(() => window.fixtureRequests.filter(([path]) => path.startsWith("/api/v1/agy-accounts/"))),
      [["/api/v1/agy-accounts/local-usage", "POST"], [`/api/v1/agy-accounts/${accounts[1].id}/usage`, "POST"]]);
    assert.deepEqual(errors, []);
  } finally {
    await page.close();
  }
}

async function verifyGuides(browser, url, language) {
  const accounts = ["first", "second"].map(id => ({id, email: id + "@example.test", label: id, credential_configured: true}));
  const page = await browser.newPage({locale: language, timezoneId: "UTC"});
  page.setDefaultTimeout(6000);
  const zh = language === "zh-CN";
  try {
    await page.addInitScript(fixture, {language, accounts, noLogin: true});
    await page.goto(url);
    const sidebar = page.locator(".provider-sidebar");
    await sidebar.locator("[data-claude-id]").last().waitFor();
    await page.evaluate(() => document.fonts.ready);
    const rows = sidebar.locator("article");
    assert.equal(await rows.count(), 8);
    assert.equal(await sidebar.locator("[data-local-account]").count(), 0);
    for (const width of [350, 390, 400, 412, 1440]) {
      await page.setViewportSize({width, height: 1000});
      for (const row of await rows.all()) {
        const actions = row.locator("[data-account-action]");
        assert.deepEqual(await actions.evaluateAll(nodes => nodes.map(n => n.dataset.accountAction)), ["refresh", "swap"]);
        await row.evaluate(el => el.scrollIntoView({block: "center", behavior: "instant"}));
        assert.ok(await row.evaluate(el => el.scrollWidth <= el.clientWidth + 1 && [...el.querySelectorAll("button")].every(b => {
          const r = b.getBoundingClientRect();
          return b.title && b.getAttribute("aria-label") && b.querySelector("svg") && !b.innerText &&
            r.width >= 28 && r.height >= 28 && b.contains(document.elementFromPoint(r.x + r.width / 2, r.y + r.height / 2));
        })), language + " " + width + " action hit");
      }
      if ([390, 1440].includes(width) && process.env.AHA_BROWSER_SCREENSHOT_DIR) {
        await sidebar.screenshot({quality: 55, path: resolve(process.env.AHA_BROWSER_SCREENSHOT_DIR, `accounts-${language}-${width}.jpg`)});
      }
    }
    await page.setViewportSize({width: 390, height: 900});
    for (const provider of ["Codex", "Claude", "agy"]) {
      const guide = sidebar.locator(`[data-login-guide="${provider}"]`).first();
      await guide.press("Enter");
      const modal = page.locator("#account-login-guide");
      await modal.waitFor();
      if (provider !== "agy") {
        await page.waitForFunction(() => {
          const btn = document.querySelector("#account-login-guide [data-authorize]");
          return Boolean(btn && !btn.disabled);
        });
      }
      const modalText = await modal.innerText();
      assert.match(modalText, /fixture-host/);
      assert.match(modalText, /@example.test/);
      if (provider !== "agy") {
        assert.match(modalText, /Linux/);
        assert.match(modalText, /fixture-user/);
        assert.match(modalText, zh ? /本机未登录/ : /Not signed in locally/);
        if (provider === "Claude") assert.match(modalText, /OAuth/);
      }
      assert.equal(await modal.locator("code").isVisible(), provider === "agy");
      const switches = () => page.evaluate(() => window.fixtureRequests.filter(([path]) => path.endsWith("/switch-local")).length);
      const before = await switches();
      if (provider !== "agy" && process.env.AHA_BROWSER_SCREENSHOT_DIR) {
        await modal.screenshot({path: resolve(process.env.AHA_BROWSER_SCREENSHOT_DIR, `guide-${provider}-${language}.png`)});
      }
      await page.keyboard.press("Escape");
      await modal.waitFor({state: "detached"});
      assert.equal(await switches(), before, "opening and cancelling must not switch login");
      await guide.click();
      if (provider === "agy") {
        await modal.locator("[data-verify]").click();
        await modal.getByText(zh ? /未能确认/ : /Could not verify/).waitFor();
        const previous = await guide.elementHandle();
        await page.keyboard.press("Escape");
        await modal.waitFor({state: "detached"});
        await page.waitForFunction(node => !node.isConnected, previous);
        continue;
      }
      const consent = modal.locator("[data-authorize]");
      await page.waitForFunction(() => {
        const btn = document.querySelector("#account-login-guide [data-authorize]");
        return Boolean(btn && !btn.disabled);
      });
      // Test in-flight double-submit prevention and cancel.
      await page.evaluate(() => { window.deferLogin = true; });
      await consent.press("Enter");
      await page.waitForFunction(() => Boolean(window.finishLogin));
      assert.ok(await consent.isDisabled());
      assert.ok(await modal.locator("[data-verify]").isDisabled());
      await modal.getByRole("button", {name: zh ? "取消" : "Cancel"}).click();
      await page.evaluate(() => { window.deferLogin = false; window.finishLogin(); delete window.finishLogin; });
      await modal.getByText(zh ? /已停止等待/ : /Stopped waiting/).waitFor();
      // Test expired confirmation requires refreshing status before re-confirming.
      await page.evaluate(() => { window.loginFailure = "local_switch_expired"; });
      await consent.click();
      await modal.getByText(zh ? /确认已过期/ : /confirmation has expired/).waitFor();
      assert.ok(await consent.isDisabled());
      assert.doesNotMatch(await modal.innerText(), /private-marker/);
      await modal.locator("[data-verify]").click();
      await page.waitForFunction(() => {
        const btn = document.querySelector("#account-login-guide [data-authorize]");
        return Boolean(btn && !btn.disabled);
      });
      // Test incomplete credential error is cleanly displayed without leaking raw message.
      await page.evaluate(() => { window.loginFailure = "local_switch_incomplete_credential"; });
      await consent.click();
      await modal.getByText(zh ? /完整 OAuth 刷新凭据/ : /complete OAuth refresh credential/).waitFor();
      assert.doesNotMatch(await modal.innerText(), /private-marker/);
      // Test confirmed switch succeeds, closes modal, and immediately updates local badge.
      await page.evaluate(() => { window.loginFailure = ""; });
      await consent.click();
      await modal.waitFor({state: "detached"});
      assert.equal(await switches(), before + 4);
      const row = sidebar.locator(`[data-local-account="${provider.toLowerCase()}-0"]`).locator("xpath=ancestor::article");
      await row.waitFor();
      assert.equal(await row.locator("[data-account-action=swap]").count(), 0);
      assert.equal(await row.locator("[data-account-action=refresh]").count(), 1);
    }
    assert.equal(await page.evaluate(() => window.fixtureRequests.filter(([path, method]) =>
      method === "POST" && path.includes("-accounts/") && !path.endsWith("/switch-local")).length), 0);
    const managed = sidebar.locator("[data-managed-usage]");
    for (const button of await managed.all()) await button.click();
    for (const i of [1, 0]) {
      await page.evaluate(id => window.finishUsage[id](), accounts[i].id);
      const result = sidebar.locator("[data-managed-result]").nth(i).locator("progress").first();
      await result.waitFor();
      assert.equal(await result.getAttribute("value"), i ? "32" : "71");
      if (i) assert.ok(await managed.first().isDisabled());
    }
  } finally {
    await page.close();
  }
}

async function verifySwitchRefreshFailure(browser, url, language) {
  const zh = language === "zh-CN";
  for (const provider of ["Codex", "Claude"]) {
    const page = await browser.newPage({viewport: {width: 1440, height: 900}, locale: language, timezoneId: "UTC"});
    page.setDefaultTimeout(6000);
    const errors = [];
    page.on("pageerror", error => errors.push(error.message));
    try {
      await page.addInitScript(fixture, {language, noLogin: true});
      await page.goto(url);
      const sidebar = page.locator(".provider-sidebar");
      await sidebar.locator("[data-claude-id]").last().waitFor();
      const targetID = `${provider.toLowerCase()}-0`;
      const trigger = sidebar.locator(`[data-login-guide="${provider}"][data-id="${targetID}"]`);
      await trigger.waitFor();
      await trigger.click();
      const modal = page.locator("#account-login-guide");
      await modal.waitFor();
      const consent = modal.locator("[data-authorize]");
      await page.waitForFunction(() => {
        const btn = document.querySelector("#account-login-guide [data-authorize]");
        return Boolean(btn && !btn.disabled);
      });
      await page.evaluate(p => { window.failListAfterSwitch = p; }, provider);
      await consent.click();
      const refreshPattern = zh ? /已切换为.*刷新列表失败/ : /switched to.*refreshing the account list failed/i;
      const failedPattern = zh ? /切换本机登录失败/ : /Could not switch the local login/i;
      await modal.getByText(refreshPattern).waitFor();
      assert.doesNotMatch(await modal.innerText(), failedPattern);
      assert.ok(await consent.isHidden() || await consent.isDisabled());
      const postsAfter = await page.evaluate(() => window.fixtureRequests.filter(([path, method]) =>
        method === "POST" && path.endsWith("/switch-local")).length);
      assert.equal(postsAfter, 1);
      await modal.locator("[data-close-dialog]").click();
      await modal.waitFor({state: "detached"});
      assert.ok(await trigger.isDisabled(), `${provider} (${language}) stale swap trigger must stay disabled after 503 refresh failure`);
      assert.deepEqual(errors, []);
    } finally {
      await page.close();
    }
  }
}

export async function verifyModelsProvidersLayout(browser) {
  const server = createServer(async (request, response) => {
    try {
      const path = new URL(request.url, "http://localhost").pathname;
      const asset = path === "/" ? "/index.html" : path;
      const bytes = await readFile(resolve(root, "web/dist", "." + asset));
      response.setHeader("Content-Type", types[extname(asset)] || "application/octet-stream");
      response.end(bytes);
    } catch { response.writeHead(404).end(); }
  });
  await new Promise(resolve => server.listen(0, "127.0.0.1", resolve));
  try {
    for (const {width, height, language} of [
      {width: 1440, height: 900, language: "zh-CN"},
      {width: 1920, height: 1080, language: "zh-CN"},
      {width: 350, height: 720, language: "en"},
    ]) {
      const desktop = width >= 1440;
      const page = await browser.newPage({viewport: {width, height}, locale: language, timezoneId: "UTC"});
      try {
        page.setDefaultTimeout(6000);
        const errors = [];
        page.on("pageerror", error => errors.push(error.message));
        await page.addInitScript(fixture, {language});
        await page.goto(`http://127.0.0.1:${server.address().port}/#models`);

        const sidebar = page.locator(".provider-sidebar");
        const codex = sidebar.locator(".codex-account-card:not([data-claude-id])");
        const claude = sidebar.locator("[data-claude-id]");
        const agy = sidebar.locator(".agy-account-row");
        await claude.last().getByRole("progressbar", {name: /Fable/}).waitFor();
        await agy.getByRole("progressbar", {name: /Gemini Models/}).first().waitFor();
        await page.evaluate(() => document.fonts.ready);
        assert.deepEqual(await sidebar.locator(":scope > .panel").evaluateAll(panels => panels.map(panel => panel.id || panel.classList[1])),
          ["codex-account-panel", "agy-account-panel", "claude-accounts"]);
        assert.deepEqual([await codex.count(), await claude.count(), await agy.count()], [3, 3, 1]);
        for (const card of await codex.all()) {
          assert.deepEqual(await card.locator(".codex-limit-row > span").allTextContents(), desktop ? ["周额度", "5 小时额度"] : ["Weekly", "5 hours"]);
        }
        for (const card of await claude.all()) {
          assert.deepEqual(await card.locator(".codex-limit-row > span").allTextContents(), desktop ? ["5小时", "周额度", "Fable"] : ["5 hours", "Weekly", "Fable"]);
          assert.match(await card.locator(".item-title small").innerText(), desktop ? /^claude\d@example\.test · 最近使用 / : /^claude\d@example\.test · Last used /);
        }
        assert.equal(await agy.getByRole("progressbar").count(), 4);
        assert.match(await agy.locator(".agy-account-detail > small").innerText(), /^agy@example\.test · /);

        const measurements = await sidebar.evaluate(sidebar => {
          const rect = element => element.getBoundingClientRect();
          const spill = [...sidebar.querySelectorAll(".panel, article, .codex-account-head, .agy-account-actions, .codex-limit-row, .codex-limit-row > *")]
            .filter(element => element.scrollWidth > element.clientWidth + 1)
            .map(element => element.textContent.trim());
          const rows = [...sidebar.querySelectorAll(".codex-account-card .codex-limit-row")].map(row => {
            const [label, bar, percent, reset] = [...row.children].map(rect);
            return {
              barLeft: bar.left,
              sameLine: reset.top < percent.bottom && reset.bottom > percent.top,
              overlaps: label.right > bar.left + 1 || bar.right > percent.left + 1
                || (reset.top < percent.bottom && percent.right > reset.left + 1),
            };
          });
          const pageMain = sidebar.nextElementSibling.getBoundingClientRect();
          const box = rect(sidebar);
          const heights = selector => [...sidebar.querySelectorAll(selector)].map(card => rect(card).height);
          return {
            sidebar: box.height, top: box.top, bottom: box.bottom, mainTop: pageMain.top, width: box.width,
            codex: heights(".codex-account-card:not([data-claude-id])"),
            claude: heights("[data-claude-id]"), agy: heights(".agy-account-row"),
            rows, spill, pageOverflow: document.documentElement.scrollWidth > innerWidth,
          };
        });
        const {rows, spill, pageOverflow, ...boxes} = measurements;
        console.log(`${width}×${height} ${JSON.stringify(boxes)}`);
        assert.deepEqual(spill, [], "account content overflows horizontally");
        assert.equal(pageOverflow, false, "page overflows horizontally");
        assert.ok(rows.every(row => !row.overlaps && row.sameLine === desktop), "quota rows must fit without overlap");
        if (desktop) {
          assert.equal(new Set(rows.map(row => row.barLeft)).size, 1, "quota bars share a start column");
          assert.equal(measurements.top, measurements.mainTop);
          assert.ok(measurements.sidebar <= 850, `sidebar height is ${measurements.sidebar}px`);
          await sidebar.evaluate(element => element.scrollIntoView({block: "start", behavior: "instant"}));
          const visible = await sidebar.boundingBox();
          assert.ok(visible.y >= -1 && visible.y + visible.height <= height + 1,
            "all seven accounts must fit together when viewing the accounts section");
          const refresh = codex.first().locator("[data-refresh-codex-account]");
          assert.match(await refresh.getAttribute("title"), /刷新额度和模型.*额度更新于/);
          const claudeRefresh = claude.first().getByRole("button", {name: "刷新额度与校验"});
          assert.match(await claudeRefresh.getAttribute("title"), /上次更新/);
          assert.equal(Math.round((await claudeRefresh.boundingBox()).height), 28);
          const check = agy.locator("#check-local-agy-usage");
          const requests = () => page.evaluate(() => window.fixtureRequests);
          assert.ok((await requests()).every(([path, method]) => method === "GET" || (path === "/api/v1/system/update/check" && method === "POST")), "initial render keeps quota reads on demand");
          await refresh.click();
          await page.waitForFunction(() => window.fixtureRequests.some(([path, method]) =>
            path === "/api/v1/codex-accounts/codex-0/refresh" && method === "POST"));
          await check.click();
          await page.waitForFunction(() => window.fixtureRequests.some(([path, method]) =>
            path === "/api/v1/agy-accounts/local-usage" && method === "POST"));
          await agy.getByRole("progressbar", {name: /Gemini Models/}).first().waitFor();
          assert.equal(await agy.locator("[data-managed-usage], [data-managed-result]").count(), 0);
          assert.equal(await agy.locator("#local-agy-usage-result progress").count(), 4);
          assert.equal((await requests()).filter(([path, method]) =>
            path === "/api/v1/agy-accounts/agy-0/usage" && method === "POST").length, 0);
          await claudeRefresh.press("Enter");
          await page.waitForFunction(() => window.localChecks.length === 2);
          assert.deepEqual(await page.evaluate(() => window.localChecks), [
            ["/api/v1/codex-accounts/codex-0/refresh", null], ["/api/v1/claude-accounts/claude-0/refresh", null],
          ]);
        } else {
          assert.ok(measurements.mainTop > measurements.bottom);
          assert.equal(Math.round((await claude.first().getByRole("button", {name: "Rename"}).boundingBox()).height), 36);
        }
        assert.deepEqual(errors, []);
      } finally {
        await page.close();
      }
    }
    for (const language of ["zh-CN", "en-US"]) {
      await verifyGuides(browser, `http://127.0.0.1:${server.address().port}/#models`, language);
      await verifySwitchRefreshFailure(browser, `http://127.0.0.1:${server.address().port}/#models`, language);
      await verifyAgyRows(browser, `http://127.0.0.1:${server.address().port}/#models`, language);
    }
  } finally {
    server.close();
  }
}

if (import.meta.main) {
  const tools = process.env.AHA2_WEB_VALIDATION_DIR || resolve(root, ".tools/web-validation");
  const {chromium} = await import(pathToFileURL(resolve(tools, "node_modules/playwright/index.mjs")));
  const executablePath = process.env.AHA_BROWSER_EXECUTABLE || undefined;
  const browser = await chromium.launch({headless: true, executablePath});
  try {
    await verifyModelsProvidersLayout(browser);
    console.log("Verified desktop and mobile accounts layout in Chromium");
  } finally {
    await browser.close();
  }
}
