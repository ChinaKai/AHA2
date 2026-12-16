import test from "node:test";
import assert from "node:assert/strict";
import {mkdtemp, mkdir, writeFile, readFile, access} from "node:fs/promises";
import {tmpdir} from "node:os";
import {join} from "node:path";
import {fork} from "node:child_process";
import {once} from "node:events";
import {createProfileLocks} from "./lock.mjs";

const worker = new URL("./lock-worker.mjs", import.meta.url);

async function race(root, path) {
  const workers = [1, 2].map(() => fork(worker, [root, "browser_profile_1"]));
  const exits = workers.map(child => once(child, "exit"));
  try {
    const results = await Promise.all(workers.map((child, i) => Promise.race([
      once(child, "message").then(([message]) => message),
      exits[i].then(() => { throw new Error("worker exited before reporting its result"); }),
    ])));
    assert.deepEqual([...results].sort(), ["ACQUIRED", "browser_profile_locked"]);
    const winner = workers[results.indexOf("ACQUIRED")];
    assert.equal(JSON.parse(await readFile(path, "utf8")).pid, winner.pid);
    await assert.rejects(createProfileLocks(root).acquire("browser_profile_1"), {code: "browser_profile_locked"});
  } finally {
    for (const child of workers) if (child.connected) child.disconnect();
    for (const [code] of await Promise.all(exits)) assert.equal(code, 0);
  }
  await assert.rejects(access(path), {code: "ENOENT"});
  await assert.rejects(access(`${path}.reclaim`), {code: "ENOENT"});
  await assert.rejects(access(`${path}.reclaim.reclaim`), {code: "ENOENT"});
}

test("two real node processes reclaiming a stale lock and stale guard have one winner", async () => {
  for (let round = 0; round < 12; round++) {
    const root = await mkdtemp(join(tmpdir(), "aha2-browser-xproc-"));
    const dir = join(root, "browser_profile_1");
    await mkdir(dir, {recursive: true});
    const path = join(dir, ".aha2-host.lock");
    const stale = {pid: 2147483647, token: "stale", started_at: new Date(0).toISOString()};
    await writeFile(path, JSON.stringify(stale));
    if (round % 2) await writeFile(`${path}.reclaim`, JSON.stringify({...stale, kind: "reclaim"}));
    await race(root, path);
  }
});

test("workers distinguish the parent's real process stamp from a reused PID", {
  skip: !["linux", "win32"].includes(process.platform),
}, async () => {
  const root = await mkdtemp(join(tmpdir(), "aha2-browser-xproc-"));
  const locks = createProfileLocks(root);
  const original = await locks.acquire("browser_profile_1");
  const path = original.lockPath;
  const stale = JSON.parse(await readFile(path, "utf8"));
  assert.match(stale.process_start, process.platform === "win32" ? /^win32:\d{18}$/ : /^linux:[a-f0-9-]{36}:\d+$/);
  // Keep a live PID but substitute a different process instance.
  const last = stale.process_start.lastIndexOf(":") + 1;
  stale.process_start = stale.process_start.slice(0, last) + (BigInt(stale.process_start.slice(last)) + 10000n);
  await writeFile(path, JSON.stringify(stale));
  await writeFile(`${path}.reclaim`, JSON.stringify({...stale, kind: "reclaim"}));
  await race(root, path);
});
