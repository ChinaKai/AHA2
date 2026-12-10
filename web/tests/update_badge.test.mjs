import assert from "node:assert/strict";
import test from "node:test";
import {resolve} from "node:path";
import {pathToFileURL} from "node:url";

const badge = await import(pathToFileURL(resolve(import.meta.dirname, "..", "build", "update_badge.js")).href);
const realFetch = globalThis.fetch;

test.afterEach(() => {
  globalThis.fetch = realFetch;
  badge.setUpdateAvailable(false);
});

test("badge markup renders a red 1 only for an available update", () => {
  assert.equal(badge.updateBadgeMarkup(false), "");
  assert.equal(badge.updateBadgeButtonClass(false), "");
  const markup = badge.updateBadgeMarkup(true);
  assert.match(markup, /class="update-badge"/);
  assert.match(markup, />1</);
  assert.equal(badge.updateBadgeButtonClass(true), " has-update");
});

test("update availability only accepts a literal has_update true", () => {
  assert.equal(badge.updateAvailableFromView({has_update: true}), true);
  assert.equal(badge.updateAvailableFromView({has_update: false}), false);
  assert.equal(badge.updateAvailableFromView({has_update: "true"}), false);
  assert.equal(badge.updateAvailableFromView({}), false);
  assert.equal(badge.updateAvailableFromView(null), false);
  assert.equal(badge.updateAvailableFromView(undefined), false);
});

test("the update panel and the startup check share one badge state", () => {
  badge.setUpdateAvailable(false);
  assert.equal(badge.updateBadgeMarkup(), "");

  // system_update.ts calls applyUpdateView for every status response.
  assert.equal(badge.applyUpdateView({has_update: true, status: {}}), true);
  assert.equal(badge.updateBadgeVisible(), true);
  assert.match(badge.updateBadgeMarkup(), />1</);

  // A later panel check or a finished upgrade clears the same state.
  assert.equal(badge.applyUpdateView({has_update: false, status: {}}), false);
  assert.equal(badge.updateBadgeVisible(), false);
  assert.equal(badge.updateBadgeMarkup(), "");
});

test("a failed check leaves the badge hidden without touching the network twice", async () => {
  badge.setUpdateAvailable(false);
  let calls = 0;
  globalThis.fetch = async () => {
    calls++;
    throw new Error("offline");
  };
  const result = await badge.checkUpdateBadge();
  assert.equal(result, undefined);
  assert.equal(calls, 1);
  assert.equal(badge.updateBadgeVisible(), false);
  assert.equal(badge.updateBadgeMarkup(), "");
});

test("a successful non-forced check shows the badge", async () => {
  badge.setUpdateAvailable(false);
  const calls = [];
  globalThis.fetch = async (path, options) => {
    calls.push({path, options});
    return {ok: true, status: 200, json: async () => ({has_update: true})};
  };
  const result = await badge.checkUpdateBadge();
  assert.equal(result, true);
  assert.equal(calls.length, 1);
  assert.equal(calls[0].path, "/api/v1/system/update/check");
  assert.equal(calls[0].options.method, "POST");
  assert.deepEqual(JSON.parse(calls[0].options.body), {force: false});
  assert.equal(badge.updateBadgeVisible(), true);
  assert.match(badge.updateBadgeMarkup(), />1</);
});

test("concurrent callers share one in-flight check", async () => {
  badge.setUpdateAvailable(false);
  let calls = 0;
  let release;
  globalThis.fetch = () => {
    calls++;
    return new Promise(resolve => {
      release = () => resolve({ok: true, status: 200, json: async () => ({has_update: false})});
    });
  };
  const first = badge.checkUpdateBadge();
  const second = badge.checkUpdateBadge();
  assert.equal(first, second);
  release();
  await Promise.all([first, second]);
  assert.equal(calls, 1);
  assert.equal(badge.updateBadgeVisible(), false);
});

test("a response arriving after stop does not revive the badge", async () => {
  badge.setUpdateAvailable(false);
  let release;
  globalThis.fetch = () => new Promise(resolve => {
    release = () => resolve({ok: true, status: 200, json: async () => ({has_update: true})});
  });
  const pending = badge.checkUpdateBadge();
  // Logout while the request is in flight.
  badge.stopUpdateBadge();
  release();
  assert.equal(await pending, undefined);
  assert.equal(badge.updateBadgeVisible(), false);
  assert.equal(badge.updateBadgeMarkup(), "");
});
