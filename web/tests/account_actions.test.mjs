import test from "node:test";
import assert from "node:assert/strict";
import {applyLocale} from "../build/i18n.js";
import {bindLoginGuide} from "../build/account_actions.js";

function makeNode(tag = "div") {
  const listeners = new Map();
  const attrs = new Map();
  return {
    tagName: tag.toUpperCase(),
    id: "",
    open: false,
    disabled: false,
    hidden: false,
    textContent: "",
    innerHTML: "",
    dataset: {},
    onclick: null,
    oncancel: null,
    onclose: null,
    setAttribute(k, v) { attrs.set(k, String(v)); },
    getAttribute(k) { return attrs.get(k) ?? null; },
    addEventListener(type, fn) {
      const list = listeners.get(type) ?? [];
      list.push(fn);
      listeners.set(type, list);
    },
    dispatch(type) {
      for (const fn of listeners.get(type) ?? []) fn();
    },
    showModal() { this.open = true; },
    close() {
      this.open = false;
      this.onclose?.();
    },
    remove() {},
  };
}

test("local switch success followed by list refresh failure reports refresh error without reopening submit", async t => {
  const originalDocument = globalThis.document;
  t.after(() => {
    globalThis.document = originalDocument;
    applyLocale("zh-CN");
  });

  const nodes = {
    "[data-close-dialog]": makeNode("button"),
    "[data-verify]": makeNode("button"),
    "[data-authorize]": makeNode("button"),
    '[role="status"]': makeNode("p"),
    "[data-switch-host]": makeNode("dd"),
    "[data-switch-os]": makeNode("dd"),
    "[data-switch-user]": makeNode("dd"),
    "[data-switch-target]": makeNode("dd"),
    "[data-switch-current]": makeNode("dd"),
  };
  const dialog = makeNode("dialog");
  dialog.querySelector = selector => nodes[selector] ?? null;
  let appendedDialog = null;
  const trigger = makeNode("button");
  trigger.dataset = {
    loginGuide: "Codex",
    id: "codex-b",
    host: "host-1",
    hostOs: "linux",
    hostUser: "svc",
    email: "b@example.test",
    scope: "team-b",
    label: "B",
  };
  globalThis.document = {
    createElement: tag => (tag === "dialog" ? dialog : makeNode(tag)),
    querySelector: selector => (selector === "#account-login-guide" ? appendedDialog : null),
    querySelectorAll: selector => (selector === '[data-login-guide="Codex"]' ? [trigger] : []),
    body: {
      append(node) { appendedDialog = node; },
    },
  };

  let switchPosts = 0;
  t.mock.method(globalThis, "fetch", async (input, init = {}) => {
    const path = new URL(input instanceof Request ? input.url : input, "http://localhost").pathname;
    if (path === "/api/v1/codex-accounts") {
      return Response.json({
        ok: true,
        host: "host-1",
        host_os: "linux",
        host_user: "svc",
        local_account_id: "",
        local_login: {state: "none", store: "file", switchable: true, fingerprint: "fp-none"},
        switch_token: "tok-1",
        switch_token_expires_at: new Date(Date.now() + 60_000).toISOString(),
        accounts: [{id: "codex-b", email: "b@example.test", account_id: "team-b", credential_configured: true, status: "ready"}],
      });
    }
    if (path === "/api/v1/codex-accounts/codex-b/switch-local" && init.method === "POST") {
      switchPosts++;
      return Response.json({ok: true, account_id: "codex-b", switched: true, switched_at: new Date().toISOString()});
    }
    throw new Error("unexpected request: " + path);
  });

  const notices = [];
  const operations = [];
  bindLoginGuide(
    "Codex",
    async operation => {
      operations.push(operation);
      throw new Error("refresh network error");
    },
    (kind, message) => notices.push([kind, message]),
  );

  // Open dialog and wait for snapshot load.
  trigger.dispatch("click");
  await new Promise(resolve => setTimeout(resolve, 20));
  assert.equal(nodes["[data-authorize]"].disabled, false);

  // Confirm switch -> POST succeeds, changed() rejects.
  nodes["[data-authorize]"].onclick();
  await new Promise(resolve => setTimeout(resolve, 20));

  assert.equal(switchPosts, 1);
  assert.deepEqual(operations, ["switch-local"]);
  assert.equal(notices.length, 1);
  assert.equal(notices[0][0], "error");
  assert.match(notices[0][1], /已切换为.*刷新列表失败/);
  assert.doesNotMatch(notices[0][1], /切换本机登录失败/);
  assert.equal(nodes['[role="status"]'].textContent, notices[0][1]);
  assert.equal(nodes["[data-authorize]"].hidden, true);
  assert.equal(nodes["[data-authorize]"].disabled, true);
  assert.equal(trigger.disabled, true);

  // Clicking confirm again must NOT send a duplicate switch POST.
  nodes["[data-authorize]"].onclick();
  await new Promise(resolve => setTimeout(resolve, 10));
  assert.equal(switchPosts, 1);
});
