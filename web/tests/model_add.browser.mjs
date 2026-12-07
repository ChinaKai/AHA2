import assert from "node:assert/strict";
import {createServer} from "node:http";
import {readFile} from "node:fs/promises";
import {resolve, extname} from "node:path";
import {pathToFileURL} from "node:url";

const root = resolve(import.meta.dirname, "../..");
const tools = process.env.AHA2_WEB_VALIDATION_DIR || resolve(root, ".tools/web-validation");
const {chromium} = await import(pathToFileURL(resolve(tools, "node_modules/playwright/index.mjs")));
const types = {".html": "text/html", ".js": "text/javascript", ".css": "text/css", ".svg": "image/svg+xml"};
const server = createServer(async (request, response) => {
  const path = new URL(request.url, "http://localhost").pathname;
  try {
    const asset = path === "/" ? "/index.html" : path;
    const bytes = await readFile(resolve(root, "web/dist", "." + asset));
    response.setHeader("Content-Type", types[extname(asset)] || "application/octet-stream");
    response.end(bytes);
  } catch {
    response.writeHead(404).end();
  }
});
await new Promise(resolve => server.listen(0, "127.0.0.1", resolve));

function fixture(language) {
  const providers = [
    {id: "alpha", name: "Alpha", base_url: "https://a.test/v1", credential_configured: true},
    {id: "beta", name: "Beta", base_url: "https://beta.example/v1", credential_configured: false},
    {id: "gamma", name: "Gamma Long Provider Name", base_url: "https://gamma-long-provider.example.test/openai/compatible/v1", credential_configured: true},
  ];
  const differentID = "stored-alpha-model-with-a-long-provider-wire-id-and-a-1m-marker[1m]";
  const models = [
    {id: "original", display_name: "Stored Alpha", wire_model: differentID, provider_id: "alpha",
      provider_name: "Alpha", backend: "claude", wire_api: "anthropic_messages", default_reasoning_effort: "legacy-effort"},
    {id: "other", display_name: "Stored Beta", wire_model: "Stored Beta", provider_id: "beta",
      provider_name: "Beta", backend: "dsh", wire_api: "chat"},
  ];
  const observed = {catalogs: [], probes: [], adds: [], edits: [], saves: [], aborted: [], holdBeta: true};
  window.fixture = observed;
  const json = (value, status = 200) => new Response(JSON.stringify(value), {status});
  window.EventSource = class { close() {} addEventListener() {} };
  window.fetch = async (input, init = {}) => {
    const path = new URL(typeof input === "string" ? input : input.url, location.origin).pathname;
    const body = init.body ? JSON.parse(init.body) : {};
    if (path === "/api/v1/auth/status") return json({authenticated: true, csrf_token: "test", owner: {id: "owner", username: "owner"}});
    if (path === "/api/v1/settings/general") return json({general: {language}});
    if (path === "/api/v1/assistant") return json({assistant: {character: "none", enabled: false}, messages: []});
    if (path === "/api/v1/tasks") return json({tasks: [], counts: {status: {}, project: {}, device: {}}});
    if (path === "/api/v1/models") return json({models});
    if (path === "/api/v1/agy-accounts") return json({accounts: [], local_login: null});
    if (path === "/api/v1/claude-accounts") return json({accounts: [
      {id: "claude-max", label: "claude@example.test", email: "claude@example.test", subscription_type: "max",
        status: "ready", credential_configured: true},
    ]});
    if (path === "/api/v1/providers" && init.method === "POST") {
      observed.saves.push(body.name);
      if (observed.saves.length === 1) return json({message: "Provider write rejected"}, 400);
      const provider = {id: "created", name: body.name, base_url: body.base_url, credential_configured: Boolean(body.api_key)};
      providers.unshift(provider);
      return json({provider}, 201);
    }
    if (path === "/api/v1/providers") return json({providers});
    if (path === "/api/v1/providers/detect-models") {
      const id = body.provider_id;
      observed.catalogs.push(id);
      if (id === "beta" && observed.holdBeta) {
        init.signal.addEventListener("abort", () => observed.aborted.push("beta"), {once: true});
        // Intentionally resolve even after abort to exercise the stale-response guard.
        await new Promise(resolve => { observed.finishBeta = resolve; });
        return json({models: [{id: "stale-beta"}]});
      }
      if (id === "beta") return json({message: "Catalog is disabled on this gateway"}, 502);
      const ids = id === "alpha" ? ["joint", "additional", "broken", "slow-probe"] : [id + "-catalog"];
      return json({auth_style: "bearer", models: ids.map(id => ({id, max_input_tokens: 128000}))});
    }
    if (path.endsWith("/model-probes")) {
      observed.probes.push(body.model_id);
      if (body.model_id === "broken") return json({message: "Probe gateway failed"}, 502);
      if (body.model_id === "slow-probe") {
        init.signal.addEventListener("abort", () => observed.aborted.push("slow-probe"), {once: true});
        await new Promise(resolve => { observed.finishProbe = resolve; });
      }
      return json({model: {id: body.model_id, capabilities: {
        responses: "unsupported", chat_completions: "supported", anthropic_messages: "supported",
      }}});
    }
    if (path === "/api/v1/providers/add-models") {
      observed.adds.push(body);
      if (observed.failAdd) {
        observed.failAdd = false;
        return json({message: "Model write rejected"}, 400);
      }
      const created = body.models.map(item => ({
        id: item.id + "-" + item.backend, display_name: item.id, wire_model: item.id,
        wire_api: item.wire_api === "chat_completions" ? "chat" : item.wire_api,
        backend: item.backend, provider_id: body.provider_id,
      }));
      models.push(...created);
      return json({models: created}, 201);
    }
    if (path === "/api/v1/models/original" && init.method === "PUT") {
      observed.edits.push(body);
      if (observed.edits.length === 1) return json({message: "Model edit rejected"}, 400);
      Object.assign(models[0], body);
      return json({model: models[0]});
    }
    return json({});
  };
}

const origin = "http://127.0.0.1:" + server.address().port;
const executablePath = process.env.AHA_BROWSER_EXECUTABLE;
let browser;
try {
  browser = await chromium.launch(executablePath ? {executablePath, args: ["--no-sandbox"]} : {});
  for (const viewport of [{width: 1440, height: 900}, {width: 390, height: 720}]) {
    const page = await browser.newPage({viewport, locale: "zh-CN"});
    page.setDefaultTimeout(6000);
    const pageErrors = [];
    page.on("pageerror", error => pageErrors.push(error.message));
    await page.addInitScript(fixture, "zh-CN");
    await page.goto(origin + "/#models");
    const alpha = page.locator('[data-provider-row="alpha"]');
    const original = page.locator('[data-model-card="original"]');
    const modelDialog = page.locator("#model-dialog");
    const row = id => page.locator('.detected-item[data-model="' + id + '"]');
    const target = id => page.locator('[data-add-backend="' + id + '"]');
    const wire = id => page.locator('[data-add-wire="' + id + '"]');
    const confirm = page.locator("#confirm-model-add");
    const choose = id => row(id).locator("input").check();
    const close = id => page.locator('#' + id + ' .dialog-actions [data-close]').click();
    const evaluate = fn => page.evaluate(() => window.fixture).then(fn);
    const waitText = (selector, text) => page.locator(selector).filter({hasText: text}).waitFor();
    const assertFits = async locator => assert.ok(await locator.evaluate(el => el.scrollWidth <= el.clientWidth + 1));

    await original.waitFor();
    assert.match(await original.locator(".model-row-meta").innerText(), /claude\s*Messages/);
    assert.match(await original.locator(".model-wire-id").innerText(), /\[1m\]/);
    assert.equal(await page.locator('[data-model-card="other"] .model-wire-id').count(), 0);
    await assertFits(page.locator("html"));
    await assertFits(page.locator(".model-panel .table-wrap"));

    const accountsColumn = page.locator(".provider-layout > .provider-sidebar");
    const modelsColumn = page.locator(".provider-layout > .provider-main");
    const claudeAccount = accountsColumn.locator('[data-claude-id="claude-max"]');
    await claudeAccount.waitFor();
    assert.equal(await claudeAccount.locator(".item-title strong").innerText(), "claude@example.test");
    assert.deepEqual(await claudeAccount.locator(".item-title small").allTextContents(), ["max"]);
    assert.deepEqual(await accountsColumn.locator(":scope > .panel > .panel-head strong").allTextContents(),
      ["Codex 官方账号", "agy 官方账号", "Claude 官方账号"]);
    assert.deepEqual(await modelsColumn.locator(":scope > .panel").evaluateAll(panels => panels.map(panel => panel.className)),
      ["panel provider-panel", "panel model-panel"]);
    const [accountsBox, providersBox, modelsBox] = await Promise.all([
      accountsColumn.boundingBox(),
      modelsColumn.locator(".provider-panel").boundingBox(),
      modelsColumn.locator(".model-panel").boundingBox(),
    ]);
    assert.equal(providersBox.x, modelsBox.x);
    assert.equal(providersBox.width, modelsBox.width);
    assert.equal(modelsBox.y - providersBox.y - providersBox.height, 16);
    if (viewport.width > 1040) {
      assert.equal(accountsBox.y, providersBox.y);
      assert.ok(providersBox.x > accountsBox.x + accountsBox.width);
      assert.ok(Math.abs(providersBox.width - 1.5 * accountsBox.width) <= 1);
      await page.setViewportSize({...viewport, width: 1040});
      await page.waitForFunction(() => {
        const sidebar = document.querySelector(".provider-sidebar");
        const main = document.querySelector(".provider-main");
        return sidebar && main && main.getBoundingClientRect().top > sidebar.getBoundingClientRect().bottom;
      });
      await page.setViewportSize(viewport);
    } else {
      assert.equal(providersBox.x, accountsBox.x);
      assert.equal(providersBox.width, accountsBox.width);
      assert.ok(providersBox.y > accountsBox.y + accountsBox.height);
    }

    const modelHeader = page.locator(".model-panel .panel-head");
    assert.equal(await modelHeader.locator('[data-dialog="model"]').count(), 0);
    const search = modelHeader.locator("#model-search");
    await search.waitFor();
    await assertFits(modelHeader);

    const shortTitle = alpha.locator(".provider-filter");
    const longTitle = page.locator('[data-provider-row="gamma"] .provider-filter');
    for (const child of [".icon", "strong"]) {
      const x = locator => locator.evaluate(element => element.getBoundingClientRect().x);
      const [shortX, longX] = await Promise.all([x(shortTitle.locator(child)), x(longTitle.locator(child))]);
      assert.ok(Math.abs(shortX - longX) <= 1, `${child} alignment at ${viewport.width}×${viewport.height}: ${shortX} vs ${longX}`);
    }

    // Provider filter combines with search and toggles off. Row actions stay independent.
    await shortTitle.click();
    assert.equal(await shortTitle.getAttribute("aria-pressed"), "true");
    assert.equal(await page.locator(".model-row").count(), 1);
    await search.focus();
    await search.pressSequentially("stored beta");
    await waitText("#model-results", "没有匹配的模型");
    await shortTitle.click();
    assert.equal(await shortTitle.getAttribute("aria-pressed"), "false");
    await page.locator('[data-model-card="other"]').waitFor();
    await search.focus();
    await search.press("Control+a");
    await search.press("Backspace");
    await original.waitFor();

    await alpha.locator("[data-add-provider-models]").click();
    await row("joint").waitFor();
    assert.equal(await page.inputValue("#model-provider"), "alpha");
    assert.equal(await shortTitle.getAttribute("aria-pressed"), "false");
    assert.equal(await page.locator("[data-add-backend]:checked").count(), 0);
    await assertFits(modelDialog);
    await choose("joint");
    await row("slow-probe").locator("button").click();
    await page.waitForFunction(() => window.fixture.probes.includes("slow-probe"));
    await page.selectOption("#model-provider", "beta");
    await page.waitForFunction(() => window.fixture.catalogs.includes("beta"));
    assert.equal(await row("joint").count(), 0);
    assert.equal(await page.locator(".detected-model:checked").count(), 0);
    await page.locator("#model-provider-key-note").waitFor();
    await page.selectOption("#model-provider", "alpha");
    await row("joint").waitFor();
    await page.waitForFunction(() => window.fixture.aborted.length === 2);
    await page.evaluate(() => {
      window.fixture.finishBeta();
      window.fixture.finishProbe();
      window.fixture.holdBeta = false;
    });
    assert.equal(await row("stale-beta").count(), 0);
    assert.equal(await page.locator(".detected-model:checked").count(), 0);

    const dialogIdentity = await modelDialog.elementHandle();
    await choose("joint");
    await target("codex").check();
    await target("claude").check();
    assert.deepEqual(await wire("codex").locator("option").evaluateAll(options => options.map(option => option.value)), ["auto", "responses", "chat_completions"]);
    assert.equal(await wire("claude").inputValue(), "anthropic_messages");
    assert.equal(await wire("claude").isDisabled(), true);
    await confirm.click();
    await waitText("#model-add-status", "已添加 2 项");
    assert.equal(await dialogIdentity.evaluate(node => node === document.querySelector("#model-dialog") && node.open), true);
    assert.equal(await row("joint").locator(".model-added-backends .model-backend-badge").count(), 2);
    assert.equal(await page.locator(".detected-model:checked").count(), 0);
    assert.equal(await page.locator("[data-add-backend]:checked").count(), 0);
    assert.match(await row("joint").innerText(), /Chat/);
    assert.deepEqual(await evaluate(({adds}) => adds[0].models.map(model => [model.backend, model.wire_api, model.max_input_tokens])),
      [["claude", "anthropic_messages", 128000], ["codex", "chat_completions", 128000]]);

    // Add the same wire ID to a third backend, reusing the probe and catalog.
    await choose("joint");
    await target("dsh").check();
    assert.deepEqual(await wire("dsh").locator("option").evaluateAll(options => options.map(option => option.value)),
      ["auto", "responses", "chat_completions", "anthropic_messages"]);
    await wire("dsh").selectOption("anthropic_messages");
    await confirm.click();
    await waitText("#model-add-status", "已添加 1 项");
    assert.equal(await row("joint").locator(".model-added-backends .model-backend-badge").count(), 3);
    assert.equal(await evaluate(({probes}) => probes.filter(id => id === "joint").length), 1);
    assert.equal(await evaluate(({catalogs}) => catalogs.filter(id => id === "alpha").length), 2);
    const inheritedHealth = page.locator('[data-model-card="joint-codex"] .model-health .status');
    assert.equal(await inheritedHealth.textContent(), "可用");
    assert.match(await inheritedHealth.getAttribute("title"), /添加前的协议探测已通过/);
    assert.match(await page.locator('[data-model-card="joint-codex"] .model-row-meta').innerText(), /codex\s*Chat/);

    // Failed probes remain visible and require a deliberate choice to proceed.
    await target("codex").check();
    await choose("additional");
    await choose("broken");
    await confirm.click();
    await waitText("#model-add-status", "再次点击");
    assert.match(await row("broken").innerText(), /Probe gateway failed/);
    assert.equal(await evaluate(({adds}) => adds.length), 2);
    await confirm.click();
    await waitText("#model-add-status", "跳过 1 项");
    assert.deepEqual(await evaluate(({adds}) => adds[2].models.map(model => model.id)), ["additional"]);
    await choose("broken");
    await target("codex").check();
    await confirm.click();
    await page.locator("#model-add-review").waitFor();
    await page.locator("#model-add-unverified").check();
    await confirm.click();
    await waitText("#model-add-status", "已添加 1 项");
    assert.equal(await row("broken").locator('[data-backend="codex"]').count(), 1);

    // Failed catalog and write attempts leave the manual form intact.
    await page.selectOption("#model-provider", "beta");
    await waitText("#model-catalog-error", "Catalog is disabled");
    await page.locator("#model-add-manual summary").click();
    await page.fill("#model-add-manual-id", "qwen4-max-preview[1m]");
    await target("claude").check();
    await target("codex").check();
    await page.evaluate(() => { window.fixture.failAdd = true; });
    const probeCount = await evaluate(({probes}) => probes.length);
    await confirm.click();
    await waitText("#model-add-error", "Model write rejected");
    assert.equal(await dialogIdentity.evaluate(node => node.open && node.isConnected), true);
    assert.equal(await page.inputValue("#model-add-manual-id"), "qwen4-max-preview[1m]");
    assert.equal(await target("claude").isChecked(), true);
    await confirm.click();
    await waitText("#model-add-status", "已添加 2 项");
    assert.equal(await evaluate(({probes}) => probes.length), probeCount);
    assert.deepEqual(await evaluate(({adds}) => adds.at(-1).models.map(model => model.id)), ["qwen4-max-preview[1m]", "qwen4-max-preview[1m]"]);
    await assertFits(modelDialog);
    await close("model-dialog");
    await assertFits(page.locator("html"));

    // Edit validates empty names, keeps custom effort values, and constrains protocols.
    await original.locator("[data-edit-model]").click();
    const edit = page.locator("#model-edit-dialog");
    const editIdentity = await edit.elementHandle();
    const effort = page.locator("#model-edit-effort");
    assert.equal(await effort.inputValue(), "legacy-effort");
    assert.deepEqual(await effort.locator("option").evaluateAll(options => options.map(option => option.value)),
      ["", "low", "medium", "high", "xhigh", "max", "legacy-effort"]);
    const editWire = page.locator("#model-edit-wire");
    assert.equal(await editWire.inputValue(), "anthropic_messages");
    await page.selectOption("#model-edit-backend", "codex");
    assert.deepEqual(await editWire.locator("option").evaluateAll(options => options.map(option => option.value)), ["responses", "chat"]);
    await editWire.selectOption("chat");
    await page.selectOption("#model-edit-backend", "dsh");
    assert.equal(await editWire.inputValue(), "chat");
    await page.selectOption("#model-edit-backend", "claude");
    assert.equal(await editWire.inputValue(), "anthropic_messages");
    const wireID = await page.inputValue("#model-edit-wire-model");
    await page.fill("#model-edit-name", " ");
    await page.fill("#model-edit-wire-model", "");
    await page.click("#save-model-edit");
    await page.locator("#model-edit-name-error").waitFor();
    await page.locator("#model-edit-wire-model-error").waitFor();
    assert.equal(await evaluate(({edits}) => edits.length), 0);
    await page.fill("#model-edit-name", "Edited Alpha");
    await page.fill("#model-edit-wire-model", wireID);
    await effort.selectOption("");
    await page.click("#save-model-edit");
    await waitText("#model-edit-error", "Model edit rejected");
    assert.equal(await editIdentity.evaluate(node => node.open && node.isConnected), true);
    assert.equal(await page.inputValue("#model-edit-name"), "Edited Alpha");
    assert.equal(await effort.inputValue(), "");
    await assertFits(edit);
    await page.click("#save-model-edit");
    await edit.waitFor({state: "hidden"});
    assert.equal(await evaluate(({edits}) => edits.at(-1).default_reasoning_effort), "");
    await original.getByText("Edited Alpha").waitFor();

    // Create Provider and transition directly, even after the first save fails.
    await page.locator('[data-dialog="provider"]').click();
    const providerIdentity = await page.locator("#provider-dialog").elementHandle();
    await page.fill("#provider-name", "New Provider");
    await page.fill("#provider-base-url", "https://new.example/v1");
    await page.fill("#provider-api-key", "fixture-key");
    await page.click("#save-provider-and-add");
    await waitText("#provider-form-error", "Provider write rejected");
    assert.equal(await providerIdentity.evaluate(node => node.open && node.isConnected), true);
    assert.equal(await page.inputValue("#provider-name"), "New Provider");
    assert.equal(await page.inputValue("#provider-api-key"), "fixture-key");
    await page.click("#save-provider-and-add");
    await row("created-catalog").waitFor();
    assert.equal(await page.inputValue("#model-provider"), "created");
    await assertFits(modelDialog);
    assert.equal(await page.locator("#model-add-dialog").count(), 0);
    assert.deepEqual(pageErrors, []);
    await page.close();
  }

  const english = await browser.newPage({locale: "en-US"});
  await english.addInitScript(fixture, "en-US");
  await english.goto(origin + "/#models");
  await english.locator(".models-page").getByRole("heading", {name: "Models", exact: true}).waitFor();
  await english.locator(".provider-main .provider-panel").getByText("Providers", {exact: true}).waitFor();
  await english.close();
} finally {
  await browser?.close();
  await new Promise(resolve => server.close(resolve));
}
console.log("Model and Provider layout and interactions passed at 1440×900 and 390×720, with English headings checked");
