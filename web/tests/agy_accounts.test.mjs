import test from "node:test";
import assert from "node:assert/strict";
import {readFile} from "node:fs/promises";
import {bindAgyAccounts, loadAgyAccounts, renderAgyAccounts} from "../build/agy_accounts.js";

const moduleURL = new URL("../build/agy_accounts.js", import.meta.url);
const source = await readFile(moduleURL, "utf8");
const {applyLocale} = await import(new URL(source.match(/from "(\.\/i18n\.js[^"]*)"/)[1], moduleURL));

function element(extra = {}) {
  const listeners = new Map();
  const classes = new Set();
  return {
    value: "", textContent: "", innerHTML: "", files: null, disabled: false, hidden: false, opened: false,
    classList: {
      toggle: (name, on) => { if (on) classes.add(name); else classes.delete(name); },
      add: name => classes.add(name),
      delete: name => classes.delete(name),
      contains: name => classes.has(name),
    },
    addEventListener: (event, callback) => listeners.set(event, callback),
    dispatch: async event => listeners.get(event)?.(),
    setAttribute(name, value) { this.attributes = {...(this.attributes || {}), [name]: String(value)}; },
    removeAttribute(name) { if (this.attributes) delete this.attributes[name]; },
    getAttribute(name) { return this.attributes?.[name] ?? null; },
    showModal() { this.opened = true; },
    close() { this.opened = false; listeners.get("close")?.(); },
    click() { return listeners.get("click")?.(); },
    ...extra,
  };
}

function installDocument(entries) {
  const elements = new Map(Object.entries(entries));
  const old = globalThis.document;
  globalThis.document = {
    querySelector: selector => elements.get(selector) || null,
    querySelectorAll: selector => elements.get(selector) || [],
  };
  return {elements, restore: () => { globalThis.document = old; }};
}

const authURL = "https://accounts.google.com/o/oauth2/v2/auth?client_id=fixture&scope=openid";
const account = {id: "agy-1", label: "owner@example.test", email: "owner@example.test", credential_configured: true};

test("the local login comes first and an unimported login stays out of the catalog", () => {
  applyLocale("zh-CN");
  const other = {...account, id: "agy-2", label: "other@example.test", email: "other@example.test"};
  const matched = renderAgyAccounts([other, account], {email: account.email, account_id: account.id});
  assert.match(matched, /owner@example\.test[\s\S]*本机登录[\s\S]*刷新额度[\s\S]*other@example\.test/);
  assert.equal(matched.match(/data-account-action="refresh"/g)?.length, 2);
  assert.equal(matched.match(/class="agy-usage-result"/g)?.length, 2);
  assert.equal(matched.match(/data-managed-usage=/g)?.length, 1);
  assert.equal(matched.match(/id="check-local-agy-usage"/g)?.length, 1);
  assert.equal(matched.match(/data-delete-agy-account=/g)?.length, 2);

  const unimported = renderAgyAccounts([other], {email: account.email, import_hint: "import_local_login"});
  assert.match(unimported, /owner@example\.test[\s\S]*本机登录未导入[\s\S]*导入本机登录[\s\S]*刷新额度[\s\S]*other@example\.test/);
  assert.equal(unimported.match(/data-delete-agy-account=/g)?.length, 1);
  assert.doesNotMatch(renderAgyAccounts([other]), /id="check-local-agy-usage"/);
});

test("the initial quota from GET renders four progress bars only for the current login", async t => {
  applyLocale("zh-CN");
  t.after(() => renderAgyAccounts([]));
  const local = {email: account.email, account_id: account.id};
  const saved = {email: local.email, usage: {
    checked_at: "2026-12-06T12:30:00Z",
    groups: [{name: "Gemini Models", weekly: {remaining_fraction: 0.25, reset_time: "2026-12-07T00:00:00Z"}, "5h": {disabled: true}}],
  }};
  const calls = [];
  let login = local;
  t.mock.method(globalThis, "fetch", async (path, options) => {
    calls.push([path, options?.method || "GET"]);
    return Response.json({accounts: [account], local_login: login, local_usage: saved});
  });
  const result = await loadAgyAccounts();
  const html = renderAgyAccounts(result.accounts, result.local_login);
  assert.deepEqual(calls, [["/api/v1/agy-accounts", "GET"]]);
  assert.equal(html.match(/<progress /g)?.length, 4);
  assert.match(html, /Gemini Models[\s\S]*agy-usage-window warn[\s\S]*value="25"[\s\S]*剩余 25%[\s\S]*重置[\s\S]*未启用/);
  assert.match(html, /Claude and GPT models[\s\S]*无额度数据[\s\S]*上次检测/);

  login = {email: "different@example.test"};
  const other = await loadAgyAccounts();
  assert.doesNotMatch(renderAgyAccounts(other.accounts, other.local_login), /<progress |上次检测/);
});

test("quota runs only on click and shows the last result and a retry error", async t => {
  applyLocale("zh-CN");
  const button = element({dataset: {email: account.email}});
  const result = element();
  const dom = installDocument({"#check-local-agy-usage": button, "#local-agy-usage-result": result});
  t.after(() => { dom.restore(); renderAgyAccounts([]); });
  let calls = 0;
  let respond;
  let respondToRead;
  t.mock.method(globalThis, "fetch", (path, options) => {
    if (path === "/api/v1/agy-accounts") return new Promise(resolve => { respondToRead = resolve; });
    assert.equal(path, "/api/v1/agy-accounts/local-usage");
    assert.equal(options.method, "POST");
    assert.deepEqual(JSON.parse(options.body), {email: account.email});
    calls++;
    return new Promise(resolve => { respond = resolve; });
  });

  const local = {email: account.email, account_id: account.id};
  renderAgyAccounts([account], local);
  bindAgyAccounts({changed: async () => assert.fail("quota check must not refresh the models page"), setMessage: () => assert.fail("quota status stays on the card")});
  assert.equal(calls, 0);
  const earlierRead = loadAgyAccounts();
  const first = button.click();
  assert.equal(button.disabled, true);
  await button.click();
  assert.equal(calls, 1);
  respond(new Response(JSON.stringify({usage: {
    checked_at: "2026-12-05T00:00:00Z",
    groups: [
      {name: "Gemini Models", weekly: {remaining_fraction: 0.75, reset_time: "2026-12-07T00:00:00Z"}, "5h": {disabled: true}},
      {name: "Claude and GPT models", weekly: {remaining_fraction: 0}},
    ],
  }}), {status: 200}));
  await first;
  assert.equal(button.disabled, false);
  assert.match(result.innerHTML, /Gemini Models[\s\S]*剩余 75%[\s\S]*重置[\s\S]*未启用/);
  assert.match(result.innerHTML, /Claude and GPT models[\s\S]*剩余 0%[\s\S]*无额度数据/);
  assert.match(result.innerHTML, /上次检测/);
  respondToRead(Response.json({accounts: [account], local_login: local, local_usage: null}));
  await earlierRead;
  assert.match(renderAgyAccounts([account], local), /上次检测/);

  const retry = button.click();
  respond(new Response(JSON.stringify({error: "agy_usage_timeout", message: "raw error"}), {status: 504}));
  await retry;
  assert.equal(calls, 2);
  assert.match(result.innerHTML, /额度检测超时/);
  assert.match(result.innerHTML, /上次检测/);
  assert.doesNotMatch(result.innerHTML, /raw error/);
  assert.doesNotMatch(renderAgyAccounts([account], {email: "different@example.test"}), /上次检测|额度检测超时/);
});

test("agy accounts card offers add-account dialog and no Cockpit Tools instructions", () => {
  applyLocale("zh-CN");
  try {
    const page = renderAgyAccounts([]);
    assert.match(page, /id="add-agy-account"[\s\S]*?添加账号/);
    assert.doesNotMatch(page, /Cockpit Tools/);
    assert.match(page, /id="agy-account-dialog"/);
    assert.match(page, /复制浏览器地址栏中的完整 Callback URL 或授权码/);
    assert.match(page, /id="import-local-agy-account">导入本机登录/);
    assert.match(page, /id="import-agy-json">选择 JSON 文件/);
    assert.match(page, /id="submit-agy-callback" class="primary">添加账号/);
    assert.match(page, /id="agy-account-json" accept="\.json,application\/json" hidden/);
    assert.match(page, /添加账号后，即可在 Task 的执行配置中选择/);
    applyLocale("en-US");
    const english = renderAgyAccounts([]);
    assert.match(english, /id="add-agy-account"[\s\S]*?Add account/);
    assert.doesNotMatch(english, /Cockpit Tools/);
    assert.match(english, /Import local login/);
    assert.match(english, /Choose JSON file/);
  } finally {
    applyLocale("zh-CN");
  }
});

test("starting a login shows the CLI authorization URL and submitting the code adds the account", async t => {
  applyLocale("zh-CN");
  const dialog = element();
  const auth = element();
  const callback = element();
  const label = element();
  const loginStatus = element();
  const importStatus = element();
  const add = element();
  const copy = element();
  const local = element();
  const choose = element();
  const submit = element();
  const file = element();
  const dom = installDocument({
    "#agy-account-dialog": dialog, "#agy-auth-url": auth, "#agy-callback-url": callback,
    "#agy-account-label": label, "#agy-login-status": loginStatus, "#agy-import-status": importStatus,
    "#add-agy-account": add, "#copy-agy-auth-url": copy, "#import-local-agy-account": local,
    "#import-agy-json": choose, "#submit-agy-callback": submit, "#agy-account-json": file,
  });
  const calls = [];
  const messages = [];
  let changed = 0;
  t.mock.method(globalThis, "fetch", async (path, options) => {
    calls.push({path: String(path), method: options?.method || "GET", body: options?.body});
    if (path === "/api/v1/agy-accounts/login") {
      return new Response(JSON.stringify({ok: true, login: {id: "login-1", status: "awaiting_input", auth_url: authURL}}), {status: 202});
    }
    if (path === "/api/v1/agy-accounts/login/login-1/callback") {
      return new Response(JSON.stringify({ok: true, login: {id: "login-1", status: "succeeded"}, account}), {status: 201});
    }
    throw new Error(`unexpected fetch ${path}`);
  });
  t.after(() => { dom.restore(); applyLocale("zh-CN"); });

  bindAgyAccounts({changed: async () => { changed++; }, setMessage: (kind, message) => messages.push({kind, message})});
  await add.dispatch("click");
  await new Promise(resolve => setTimeout(resolve, 0));
  assert.equal(dialog.opened, true);
  assert.equal(auth.value, authURL);
  assert.match(loginStatus.textContent, /授权链接已生成/);

  callback.value = "https://antigravity.google/oauth-callback?code=fixture-code";
  label.value = "工作账号";
  await submit.dispatch("click");
  await new Promise(resolve => setTimeout(resolve, 0));

  const callbackCall = calls.find(call => call.path.endsWith("/callback"));
  assert.equal(callbackCall.method, "POST");
  assert.deepEqual(JSON.parse(callbackCall.body), {
    callback_url: "https://antigravity.google/oauth-callback?code=fixture-code", label: "工作账号",
  });
  assert.equal(changed, 1);
  assert.deepEqual(messages, [{kind: "notice", message: "agy 账号已添加。"}]);
  assert.equal(dialog.opened, false);
});

test("a failed OAuth start and failed local import stay readable and red", async t => {
  applyLocale("zh-CN");
  const loginStatus = element();
  const add = element();
  const local = element();
  const dialog = element();
  const dom = installDocument({
    "#agy-account-dialog": dialog, "#agy-auth-url": element(), "#agy-callback-url": element(),
    "#agy-account-label": element(), "#agy-login-status": loginStatus, "#agy-import-status": element(),
    "#add-agy-account": add, "#copy-agy-auth-url": element(), "#import-local-agy-account": local,
    "#import-agy-json": element(), "#submit-agy-callback": element(), "#agy-account-json": element(),
  });
  t.mock.method(globalThis, "fetch", async path => {
    if (path === "/api/v1/agy-accounts/login") {
      return new Response(JSON.stringify({error: "agy_login_start_failed"}), {status: 503});
    }
    if (path === "/api/v1/agy-accounts/import-local") {
      return new Response(JSON.stringify({error: "local_login_unavailable"}), {status: 409});
    }
    throw new Error(`unexpected fetch ${path}`);
  });
  t.after(() => { dom.restore(); applyLocale("zh-CN"); });

  bindAgyAccounts({changed: async () => assert.fail("failed operations must not reload"), setMessage: () => assert.fail("errors stay in the dialog")});
  await add.dispatch("click");
  await new Promise(resolve => setTimeout(resolve, 0));
  assert.match(loginStatus.textContent, /无法在 AHA 服务主机上启动 agy 登录/);
  assert.equal(loginStatus.classList.contains("bad"), true);

  await local.dispatch("click");
  await new Promise(resolve => setTimeout(resolve, 0));
  assert.match(loginStatus.textContent, /找不到可导入的 agy 登录/);
  assert.equal(loginStatus.classList.contains("bad"), true);
});

test("closing the dialog cancels an active login and a late start response", async t => {
  applyLocale("zh-CN");
  const dialog = element();
  const auth = element();
  const add = element();
  const dom = installDocument({
    "#agy-account-dialog": dialog, "#agy-auth-url": auth, "#agy-callback-url": element(),
    "#agy-account-label": element(), "#agy-login-status": element(), "#agy-import-status": element(),
    "#add-agy-account": add, "#copy-agy-auth-url": element(), "#import-local-agy-account": element(),
    "#import-agy-json": element(), "#submit-agy-callback": element(), "#agy-account-json": element(),
  });
  const calls = [];
  let resolveStart;
  let deferNextStart = false;
  t.mock.method(globalThis, "fetch", async (path, options) => {
    calls.push({path: String(path), method: options?.method || "GET"});
    if (path === "/api/v1/agy-accounts/login") {
      if (deferNextStart) {
        deferNextStart = false;
        return new Promise(resolve => { resolveStart = resolve; });
      }
      return new Response(JSON.stringify({ok: true, login: {id: "login-open", status: "awaiting_input", auth_url: authURL}}), {status: 202});
    }
    if (String(path).startsWith("/api/v1/agy-accounts/login/")) {
      return new Response(JSON.stringify({ok: true, login: {id: "closed", status: "cancelled"}}), {status: 200});
    }
    throw new Error(`unexpected fetch ${path}`);
  });
  t.after(() => { dom.restore(); applyLocale("zh-CN"); });
  bindAgyAccounts({changed: async () => undefined, setMessage: () => undefined});

  await add.dispatch("click");
  await new Promise(resolve => setTimeout(resolve, 0));
  assert.equal(auth.value, authURL);
  dialog.close();
  await new Promise(resolve => setTimeout(resolve, 0));
  assert.ok(calls.some(call => call.method === "DELETE" && call.path === "/api/v1/agy-accounts/login/login-open"));

  // A start response that arrives after the window closed must cancel itself.
  const cancelBefore = calls.filter(call => call.method === "DELETE").length;
  deferNextStart = true;
  await add.dispatch("click");
  dialog.close();
  resolveStart?.(new Response(JSON.stringify({ok: true, login: {id: "login-late", status: "awaiting_input", auth_url: authURL}}), {status: 202}));
  await new Promise(resolve => setTimeout(resolve, 0));
  assert.ok(calls.some(call => call.method === "DELETE" && call.path === "/api/v1/agy-accounts/login/login-late"));
  assert.equal(calls.filter(call => call.method === "DELETE").length, cancelBefore + 1);
});

test("a failed JSON import leaves the running OAuth login alone", async t => {
  applyLocale("zh-CN");
  const dialog = element();
  const add = element();
  const fileInput = element({files: [{size: 10, text: async () => "[]"}]});
  const dom = installDocument({
    "#agy-account-dialog": dialog, "#agy-auth-url": element(), "#agy-callback-url": element(),
    "#agy-account-label": element(), "#agy-login-status": element(), "#agy-import-status": element(),
    "#add-agy-account": add, "#copy-agy-auth-url": element(), "#import-local-agy-account": element(),
    "#import-agy-json": element(), "#submit-agy-callback": element(), "#agy-account-json": fileInput,
  });
  const calls = [];
  t.mock.method(globalThis, "fetch", async (path, options) => {
    calls.push({path: String(path), method: options?.method || "GET"});
    if (path === "/api/v1/agy-accounts/login") {
      return new Response(JSON.stringify({ok: true, login: {id: "login-keep", status: "awaiting_input", auth_url: authURL}}), {status: 202});
    }
    if (path === "/api/v1/agy-accounts/import-json") {
      return new Response(JSON.stringify({error: "agy_import_invalid"}), {status: 400});
    }
    if (String(path).startsWith("/api/v1/agy-accounts/login/")) {
      return new Response(JSON.stringify({ok: true}), {status: 200});
    }
    throw new Error(`unexpected fetch ${path}`);
  });
  t.after(() => { dom.restore(); applyLocale("zh-CN"); });
  bindAgyAccounts({changed: async () => assert.fail("failed import must not reload"), setMessage: () => assert.fail("failure stays in the dialog")});

  await add.dispatch("click");
  await new Promise(resolve => setTimeout(resolve, 0));
  await fileInput.dispatch("change");
  await new Promise(resolve => setTimeout(resolve, 0));
  assert.equal(calls.some(call => call.method === "DELETE"), false);

  dialog.close();
  await new Promise(resolve => setTimeout(resolve, 0));
  assert.ok(calls.some(call => call.method === "DELETE" && call.path === "/api/v1/agy-accounts/login/login-keep"));
});

test("OAuth account-busy and invalid-token failures use readable messages", async t => {
  applyLocale("zh-CN");
  const loginStatus = element();
  const dom = installDocument({
    "#agy-account-dialog": element(), "#agy-auth-url": element(), "#agy-callback-url": element(),
    "#agy-account-label": element(), "#agy-login-status": loginStatus, "#agy-import-status": element(),
    "#add-agy-account": element(), "#copy-agy-auth-url": element(), "#import-local-agy-account": element(),
    "#import-agy-json": element(), "#submit-agy-callback": element(), "#agy-account-json": element(),
  });
  let error = {error: "account_busy"};
  t.mock.method(globalThis, "fetch", async path => {
    if (path === "/api/v1/agy-accounts/login") {
      return new Response(JSON.stringify({ok: true, login: {id: "login-1", status: "awaiting_input", auth_url: authURL}}), {status: 202});
    }
    if (path === "/api/v1/agy-accounts/import-local") {
      return new Response(JSON.stringify(error), {status: 400});
    }
    throw new Error(`unexpected fetch ${path}`);
  });
  t.after(() => { dom.restore(); applyLocale("zh-CN"); });
  bindAgyAccounts({changed: async () => assert.fail("failed imports must not reload"), setMessage: () => assert.fail("failure stays in the dialog")});
  await dom.elements.get("#add-agy-account").dispatch("click");
  await new Promise(resolve => setTimeout(resolve, 0));
  await dom.elements.get("#import-local-agy-account").dispatch("click");
  await new Promise(resolve => setTimeout(resolve, 0));
  assert.match(loginStatus.textContent, /账号正在运行 Turn/);

  error = {error: "invalid_token"};
  await dom.elements.get("#import-local-agy-account").dispatch("click");
  await new Promise(resolve => setTimeout(resolve, 0));
  assert.match(loginStatus.textContent, /凭据格式无效/);
});

test("an all-failed JSON result keeps the dialog and OAuth login alive", async t => {
  applyLocale("zh-CN");
  const dialog = element();
  const add = element();
  const importStatus = element();
  const fileInput = element({files: [{size: 10, text: async () => "[]"}]});
  const dom = installDocument({
    "#agy-account-dialog": dialog, "#agy-auth-url": element(), "#agy-callback-url": element(),
    "#agy-account-label": element(), "#agy-login-status": element(), "#agy-import-status": importStatus,
    "#add-agy-account": add, "#copy-agy-auth-url": element(), "#import-local-agy-account": element(),
    "#import-agy-json": element(), "#submit-agy-callback": element(), "#agy-account-json": fileInput,
  });
  const calls = [];
  t.mock.method(globalThis, "fetch", async (path, options) => {
    calls.push({path: String(path), method: options?.method || "GET"});
    if (path === "/api/v1/agy-accounts/login") {
      return new Response(JSON.stringify({ok: true, login: {id: "login-keep", status: "awaiting_input", auth_url: authURL}}), {status: 202});
    }
    if (path === "/api/v1/agy-accounts/import-json") {
      return new Response(JSON.stringify({
        created: [], updated: [],
        failed: [{index: 1, email: "bad@example.test", reason: "invalid", detail: "invalid_email"}],
      }), {status: 200});
    }
    throw new Error(`unexpected fetch ${path}`);
  });
  t.after(() => { dom.restore(); applyLocale("zh-CN"); });
  bindAgyAccounts({changed: async () => assert.fail("an all-failed import must not reload"), setMessage: () => assert.fail("all-failed stays in the dialog")});

  await add.dispatch("click");
  await new Promise(resolve => setTimeout(resolve, 0));
  await fileInput.dispatch("change");
  await new Promise(resolve => setTimeout(resolve, 0));
  assert.match(importStatus.textContent, /失败 1 个/);
  assert.equal(calls.some(call => call.method === "DELETE"), false);
  assert.equal(dialog.opened, true);
});

test("a start response arriving after a page re-render cancels itself", async t => {
  applyLocale("zh-CN");
  const dialog = element();
  const add = element();
  const dom = installDocument({
    "#agy-account-dialog": dialog, "#agy-auth-url": element(), "#agy-callback-url": element(),
    "#agy-account-label": element(), "#agy-login-status": element(), "#agy-import-status": element(),
    "#add-agy-account": add, "#copy-agy-auth-url": element(), "#import-local-agy-account": element(),
    "#import-agy-json": element(), "#submit-agy-callback": element(), "#agy-account-json": element(),
  });
  const calls = [];
  let resolveStart;
  t.mock.method(globalThis, "fetch", async (path, options) => {
    calls.push({path: String(path), method: options?.method || "GET"});
    if (path === "/api/v1/agy-accounts/login") {
      return new Promise(resolve => { resolveStart = resolve; });
    }
    if (String(path).startsWith("/api/v1/agy-accounts/login/")) {
      return new Response(JSON.stringify({ok: true}), {status: 200});
    }
    throw new Error(`unexpected fetch ${path}`);
  });
  t.after(() => { dom.restore(); applyLocale("zh-CN"); });
  bindAgyAccounts({changed: async () => undefined, setMessage: () => undefined});

  await add.dispatch("click");
  // The next render replaces the dialog element without firing a close event.
  dom.elements.set("#agy-account-dialog", element());
  resolveStart?.(new Response(JSON.stringify({ok: true, login: {id: "login-rerender", status: "awaiting_input", auth_url: authURL}}), {status: 202}));
  await new Promise(resolve => setTimeout(resolve, 0));
  assert.ok(calls.some(call => call.method === "DELETE" && call.path === "/api/v1/agy-accounts/login/login-rerender"));
});

test("JSON import reports created, updated and per-row failures inside the dialog", async t => {
  applyLocale("zh-CN");
  const importStatus = element();
  const choose = element();
  const fileInput = element({files: [{size: 10, text: async () => "[]"}]});
  const dom = installDocument({
    "#agy-account-dialog": element(), "#agy-auth-url": element(), "#agy-callback-url": element(),
    "#agy-account-label": element(), "#agy-login-status": element(), "#agy-import-status": importStatus,
    "#add-agy-account": element(), "#copy-agy-auth-url": element(), "#import-local-agy-account": element(),
    "#import-agy-json": choose, "#submit-agy-callback": element(), "#agy-account-json": fileInput,
  });
  let changed = 0;
  const messages = [];
  t.mock.method(globalThis, "fetch", async path => {
    assert.equal(path, "/api/v1/agy-accounts/import-json");
    return new Response(JSON.stringify({
      created: [account], updated: [],
      failed: [{index: 2, email: "dup@example.test", reason: "invalid", detail: "duplicate_email"}],
    }), {status: 200});
  });
  t.after(() => { dom.restore(); applyLocale("zh-CN"); });

  bindAgyAccounts({
    changed: async () => { changed++; },
    setMessage: (kind, message) => messages.push({kind, message}),
  });
  await fileInput.dispatch("change");
  await new Promise(resolve => setTimeout(resolve, 0));
  assert.match(importStatus.textContent, /新增 1 个，更新 0 个，失败 1 个/);
  assert.match(importStatus.textContent, /第 2 条（dup@example\.test） · 邮箱在文件内重复/);
  assert.equal(importStatus.classList.contains("bad"), true);
  assert.equal(changed, 1);
  assert.deepEqual(messages.map(entry => entry.kind), ["error"]);
  assert.match(messages[0].message, /第 2 条（dup@example\.test） · 邮箱在文件内重复/);
});

test("switch local login confirms the target, prevents duplicates and refreshes the local card", async t => {
  applyLocale("zh-CN");
  const other = {...account, id: "agy/2", label: "target@example.test", email: "target@example.test"};
  const button = element({dataset: {switchLocalAgyAccount: other.id, email: other.email, source: account.email, host: "host-1"}});
  const another = element({dataset: {switchLocalAgyAccount: "agy-3", source: account.email, email: "another@example.test"}});
  const unavailable = element({disabled: true, dataset: {switchLocalAgyAccount: "agy-4", email: "missing@example.test", unavailable: ""}});
  const dom = installDocument({"[data-switch-local-agy-account]": [button, another, unavailable]});
  const matched = renderAgyAccounts([other, account], {email: account.email, account_id: account.id});
  assert.match(matched, /data-switch-local-agy-account="agy\/2"[^>]*aria-label="切到本机"[^>]*><svg/);
  assert.doesNotMatch(matched, /data-switch-local-agy-account="agy-1"/);
  assert.match(renderAgyAccounts([{...other, credential_configured: false}], {email: account.email}), /data-switch-local-agy-account="agy\/2"[^>]* disabled/);
  const oldWindow = globalThis.window;
  t.after(() => { dom.restore(); globalThis.window = oldWindow; });
  const confirms = [];
  let confirmed = false;
  globalThis.window = {confirm: message => { confirms.push(message); return confirmed; }};
  const messages = [];
  let calls = 0;
  let respond;
  let page = "";
  t.mock.method(globalThis, "fetch", (path, options) => {
    assert.equal(path, "/api/v1/agy-accounts/agy%2F2/switch-local");
    assert.deepEqual(JSON.parse(options.body), {source: account.email, target: other.email});
    assert.equal(options.method, "POST");
    calls++;
    return new Promise(resolve => { respond = resolve; });
  });

  bindAgyAccounts({
    changed: async operation => {
      assert.equal(operation, "switch-local");
      assert.equal(button.disabled, true);
      page = renderAgyAccounts([account, other], {email: other.email, account_id: other.id});
    },
    setMessage: (kind, message) => messages.push({kind, message}),
  });
  await unavailable.click();
  assert.equal(confirms.length, 0);
  await button.click();
  assert.equal(calls, 0);
  assert.match(confirms[0], /host-1.*默认登录切换为 target@example\.test[\s\S]*先关闭[\s\S]*同步回 AHA[\s\S]*Task 仍使用各自的账号[\s\S]*仍跟随主机/);

  confirmed = true;
  const first = button.click();
  assert.equal(button.disabled, true);
  assert.equal(button.getAttribute("title"), "正在切换…");
  assert.match(button.innerHTML, /icon spin/);
  assert.equal(another.disabled, true);
  assert.match(renderAgyAccounts([other], {email: account.email}), /data-switch-local-agy-account="agy\/2"[^>]* disabled/);
  await button.click();
  await another.click();
  assert.equal(calls, 1);
  respond(new Response(JSON.stringify({
    ok: true, local_login: {email: other.email, account_id: other.id}, switched_at: "2026-12-06T04:00:00Z",
  }), {status: 200}));
  await first;
  assert.match(page, /target@example\.test[\s\S]*本机登录[\s\S]*owner@example\.test/);
  assert.doesNotMatch(page, /data-switch-local-agy-account="agy\/2"/);
  assert.equal(button.disabled, false);
  assert.equal(another.disabled, false);
  assert.equal(unavailable.disabled, true);
  assert.deepEqual(messages, [{kind: "notice", message: "本机 agy 已切换为 target@example.test。"}]);
});

test("switch local login failures use readable feedback and allow a retry", async t => {
  applyLocale("zh-CN");
  const button = element({dataset: {switchLocalAgyAccount: account.id, email: account.email, source: "before@example.test"}});
  const dom = installDocument({"[data-switch-local-agy-account]": [button]});
  const oldWindow = globalThis.window;
  globalThis.window = {confirm: () => true};
  t.after(() => { dom.restore(); globalThis.window = oldWindow; });
  const messages = [];
  t.mock.method(globalThis, "fetch", async () => new Response(JSON.stringify({
    error: "agy_local_switch_rollback_failed", message: "fixture-private-detail",
  }), {status: 500}));
  bindAgyAccounts({
    changed: async () => assert.fail("failed switches must not reload"),
    setMessage: (kind, message) => messages.push({kind, message}),
  });

  await button.click();
  assert.equal(button.disabled, false);
  assert.equal(button.getAttribute("title"), "切到本机");
  assert.match(button.innerHTML, /<svg/);
  assert.equal(messages[0].kind, "error");
  assert.match(messages[0].message, /严重错误[\s\S]*重新登录原账号/);
  assert.doesNotMatch(messages[0].message, /fixture-private-detail/);
});

test("managed checks stay on the requested row through concurrent replies, failures and replacement", async t => {
  applyLocale("zh-CN");
  const other = {...account, id: "b/id", email: "other@example.test", label: "B"};
  const missing = {...account, id: "missing", credential_configured: false};
  const html = renderAgyAccounts([account, other, missing], null);
  assert.equal(html.match(/data-managed-usage=/g)?.length, 2);
  assert.match(html, /data-login-guide="agy" data-id="b\/id"/);
  assert.doesNotMatch(html, /data-managed-usage="missing"|check-local-agy-usage/);
  const row = item => {
    const result = element();
    return element({dataset: {managedUsage: item.id, email: item.email}, result,
      closest: () => ({querySelector: () => result})});
  };
  const a = row(account), b = row(other);
  const dom = installDocument({"[data-managed-usage]": [a, b]});
  t.after(() => { dom.restore(); renderAgyAccounts([]); });
  const calls = [];
  t.mock.method(globalThis, "fetch", (path, options) => new Promise(resolve => {
    calls.push({path, method: options.method, email: JSON.parse(options.body).email, resolve});
  }));
  const respond = (index, id, remaining, day = 2) => calls[index].resolve(Response.json({
    account_id: id, usage: {checked_at: `2026-12-0${day}T00:00:00Z`, groups: [
      {name: "Gemini Models", weekly: {remaining_fraction: remaining}},
    ]},
  }));
  bindAgyAccounts({changed: () => assert.fail("unexpected reload"), setMessage: () => assert.fail("unexpected toast")});
  assert.equal(calls.length, 0);
  const first = a.click(), second = b.click();
  await a.click();
  assert.equal(calls.length, 2);
  assert.equal(calls[1].path, "/api/v1/agy-accounts/b%2Fid/usage");
  assert.equal(calls[1].method, "POST");
  assert.equal(calls[1].email, other.email);
  respond(1, other.id, .72);
  await second;
  assert.match(b.result.innerHTML, /剩余 72%/);
  assert.ok(a.disabled && !b.disabled);
  respond(0, account.id, .13);
  await first;
  assert.match(a.result.innerHTML, /剩余 13%/);
  const retry = b.click();
  calls[2].resolve(Response.json({error: "agy_usage_cancelled", message: "private-marker"}, {status: 408}));
  await retry;
  assert.match(b.result.innerHTML, /缓存[\s\S]*已取消[\s\S]*剩余 72%/);
  assert.doesNotMatch(b.result.innerHTML, /private-marker|13%/);
  const wrong = b.click();
  respond(3, account.id, .19);
  await wrong;
  assert.match(b.result.innerHTML, /无法确认[\s\S]*剩余 72%/);
  const old = b.click();
  respond(4, other.id, .01, 1);
  await old;
  assert.match(b.result.innerHTML, /剩余 72%/);
  const late = a.click();
  renderAgyAccounts([other], {email: account.email});
  respond(5, account.id, .99);
  await late;
  const restored = renderAgyAccounts([account, other], {email: account.email, account_id: account.id});
  assert.doesNotMatch(restored, /剩余 (99|13)%/);
  assert.match(restored, /剩余 72%/);
});

test("managed list snapshots respect generation, login source and sub-millisecond ordering", t => {
  applyLocale("zh-CN");
  t.after(() => renderAgyAccounts([]));
  const row = {...account, created_at: "2026-12-01T00:00:00Z"};
  const saved = (fraction, nanos) => ({...row, usage: {
    checked_at: `2026-12-06T00:00:00.${nanos}Z`,
    groups: [{name: "Gemini Models", weekly: {remaining_fraction: fraction}}],
  }});
  assert.match(renderAgyAccounts([saved(.41, "123456789")]), /剩余 41%/);
  assert.match(renderAgyAccounts([saved(.52, "123456788")]), /剩余 41%/);
  assert.match(renderAgyAccounts([saved(null, "124")]), /剩余 41%/);
  assert.doesNotMatch(renderAgyAccounts([row], {email: row.email, account_id: row.id}), /剩余 41%/);
  assert.match(renderAgyAccounts([row]), /剩余 41%/);
  assert.match(renderAgyAccounts([saved(0, "125")]), /剩余 0%/);
  assert.doesNotMatch(renderAgyAccounts([{...row, created_at: "2026-12-07T00:00:00Z"}]), /上次检测/);
});
