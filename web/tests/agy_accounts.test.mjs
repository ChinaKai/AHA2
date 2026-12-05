import test from "node:test";
import assert from "node:assert/strict";
import {readFile} from "node:fs/promises";
import {bindAgyAccounts, renderAgyAccounts} from "../build/agy_accounts.js";

const moduleURL = new URL("../build/agy_accounts.js", import.meta.url);
const source = await readFile(moduleURL, "utf8");
const {applyLocale} = await import(new URL(source.match(/from "(\.\/i18n\.js[^"]*)"/)[1], moduleURL));

test("agy importer only offers Cockpit JSON and shows file errors in red", async t => {
  applyLocale("en-US");
  const body = "[{";
  const changeHandlers = new Map();
  const fileInput = {
    value: "fixture.json",
    files: [{size: body.length, text: async () => body}],
    addEventListener: (event, callback) => changeHandlers.set(event, callback),
  };
  t.mock.method(globalThis, "fetch", async (path, options) => {
    assert.equal(path, "/api/v1/agy-accounts/import-json");
    assert.equal(options.body, body);
    return new Response(JSON.stringify({error: "agy_import_invalid"}), {status: 400});
  });
  const oldDocument = globalThis.document;
  globalThis.document = {
    querySelector: selector => selector === "#agy-account-file" ? fileInput : null,
    querySelectorAll: () => [],
  };
  t.after(() => {
    globalThis.document = oldDocument;
    applyLocale("zh-CN");
  });

  const page = renderAgyAccounts([]);
  assert.match(page, /accept="\.json,application\/json"/);
  assert.match(page, /Export JSON from the Antigravity accounts page in Cockpit Tools/);
  assert.doesNotMatch(page, /import-local|Import local login|generated token file/);
  const feedback = [];
  bindAgyAccounts({
    changed: () => assert.fail("failed JSON must not reload the account list"),
    setImportFeedback: result => feedback.push(result),
    setMessage: () => assert.fail("expected importer feedback"),
  });
  await changeHandlers.get("change")();
  assert.deepEqual(feedback.map(entry => entry.kind), ["pending", "error"]);
  assert.match(renderAgyAccounts([], feedback[1]), /class="banner error" role="alert">\s*Could not read the Cockpit Tools export/);
});

test("agy importer renders the full partial result and escapes account details", () => {
  const html = renderAgyAccounts([], {
    kind: "error",
    message: "Created 1, updated 0, failed 1.",
    details: ["Row 2 (<fixture@example.test>) · Invalid record."],
  });
  assert.match(html, /class="banner error" role="alert"/);
  assert.match(html, /Created 1, updated 0, failed 1/);
  assert.match(html, /Row 2 \(&lt;fixture@example\.test&gt;\)/);
});
