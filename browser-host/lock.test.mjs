import test from "node:test";
import assert from "node:assert/strict";
import {mkdtemp, mkdir, readFile, writeFile, access, utimes} from "node:fs/promises";
import {tmpdir} from "node:os";
import {join, resolve} from "node:path";
import {createInstanceLock, createProfileLocks, profileDir, safeProfileID} from "./lock.mjs";

const root = () => mkdtemp(join(tmpdir(), "aha2-browser-lock-"));

test("profile ids cannot escape the host-owned root", () => {
  assert.equal(safeProfileID("browser_profile_1"), true);
  assert.equal(safeProfileID("."), false);
  assert.equal(safeProfileID(".."), false);
  assert.equal(safeProfileID("../escape"), false);
  assert.equal(safeProfileID("a/b"), false);
  assert.equal(profileDir("/srv/profiles", ".."), "");
  assert.equal(profileDir("/srv/profiles", "../escape"), "");
  assert.equal(profileDir("/srv/profiles", "browser_profile_1"), resolve("/srv/profiles", "browser_profile_1"));
});

test("concurrent opens of one profile produce one lock, not a stolen lock", async () => {
  const base = await root();
  const locks = createProfileLocks(base);
  const results = await Promise.allSettled([
    locks.acquire("browser_profile_1"),
    locks.acquire("browser_profile_1"),
  ]);
  const fulfilled = results.filter(result => result.status === "fulfilled");
  const rejected = results.filter(result => result.status === "rejected");
  assert.equal(fulfilled.length, 1);
  assert.equal(rejected.length, 1);
  assert.equal(rejected[0].reason.code, "browser_profile_locked");
  const lock = fulfilled[0].value;
  assert.equal(await readFile(lock.lockPath, "utf8").then(raw => JSON.parse(raw).token), lock.token);
  await locks.release(lock);
  await assert.rejects(access(lock.lockPath));
});

test("a stale lock from a dead pid is reclaimed", async () => {
  const base = await root();
  const dir = join(base, "browser_profile_1");
  await mkdir(dir, {recursive: true});
  await writeFile(join(dir, ".aha2-host.lock"),
    JSON.stringify({pid: 2147483647, token: "stale", started_at: new Date(0).toISOString()}));
  const locks = createProfileLocks(base);
  const lock = await locks.acquire("browser_profile_1");
  assert.notEqual(lock.token, "stale");
  await locks.release(lock);
  await assert.rejects(access(lock.lockPath));
});

test("release never deletes a lock owned by a newer token", async () => {
  const base = await root();
  const locks = createProfileLocks(base);
  const lock = await locks.acquire("browser_profile_1");
  await locks.release({...lock, token: "someone-else"});
  const current = JSON.parse(await readFile(lock.lockPath, "utf8"));
  assert.equal(current.token, lock.token);
  await locks.release(lock);
  await assert.rejects(access(lock.lockPath));
});

test("only one host process may own a profile root", async () => {
  const base = await root();
  const first = await createInstanceLock(base);
  await assert.rejects(createInstanceLock(base), error => error.code === "browser_host_already_running");
  await first.release();
  const second = await createInstanceLock(base);
  await second.release();
});

const day = 86_400_000;
const boot = Date.now() - day;
const old = boot - day;
const windowsID = ms => `win32:${(BigInt(ms) + 11644473600000n) * 10000n}`;
const current = {id: windowsID(boot + 1000), boot};
const probe = {
  platform: "win32",
  check: pid => process.kill(pid, 0),
  uptime: () => (Date.now() - boot) / 1000,
  inspect: async () => current,
};
const legacy = {pid: process.pid, token: "old", kind: "profile", started_at: new Date(old).toISOString()};

async function seed(path, record, time = old) {
  await writeFile(path, JSON.stringify(record));
  await utimes(path, new Date(time), new Date(time));
}

async function fixture(record, time, system = probe) {
  const base = await root();
  await mkdir(join(base, "p"));
  const path = join(base, "p", ".aha2-host.lock");
  await seed(path, record, time);
  return {base, path, locks: createProfileLocks(base, system)};
}

test("a legacy Windows lock and reclaim slot predate this boot despite a live PID", async () => {
  const {path, locks} = await fixture(legacy);
  await seed(`${path}.reclaim`, {...legacy, kind: "reclaim"});
  const lock = await locks.acquire("p");
  const record = JSON.parse(await readFile(path, "utf8"));
  assert.equal(record.process_start, current.id);
  assert.equal(record.token, lock.token);
  await assert.rejects(access(`${path}.reclaim`), {code: "ENOENT"});
  await assert.rejects(locks.acquire("p"), {code: "browser_profile_locked"});
  await locks.release(lock);
});

test("the root instance lock uses the same boot proof and preserves a newer owner on late release", async () => {
  const base = await root();
  const path = join(base, ".aha2-host.instance");
  await seed(path, {...legacy, kind: "instance"});
  const first = await createInstanceLock(base, probe);
  await assert.rejects(createInstanceLock(base, probe), {code: "browser_host_already_running"});
  await first.release();
  const second = await createInstanceLock(base, probe);
  await first.release();
  assert.equal(JSON.parse(await readFile(path, "utf8")).token, second.token);
  await second.release();
});

test("different creation stamps prove PID reuse even in one boot; dates alone do not override a match", async () => {
  for (const [before, after] of [
    [windowsID(boot + 500), current.id],
    ["linux:00112233-4455-6677-8899-aabbccddeeff:123", "linux:00112233-4455-6677-8899-aabbccddeeff:124"],
    ["linux:00112233-4455-6677-8899-aabbccddeeff:123", "linux:11112233-4455-6677-8899-aabbccddeeff:123"],
  ]) {
    const system = {...probe, inspect: async () => ({id: after, boot})};
    const {path, locks} = await fixture({...legacy, process_start: before}, old, system);
    const lock = await locks.acquire("p");
    await locks.release({profileID: "p", lockPath: path, token: legacy.token});
    const record = JSON.parse(await readFile(path, "utf8"));
    assert.equal(record.token, lock.token);
    await seed(path, {...record, started_at: legacy.started_at});
    await assert.rejects(locks.acquire("p"), {code: "browser_profile_locked"});
    await locks.release(lock);
  }
});

test("uncertain ownership, inconsistent clocks, and legacy same-boot locks stay locked", async () => {
  const denied = () => { throw Object.assign(new Error("denied"), {code: "EPERM"}); };
  for (const [reason, fields, time, overrides] of [
    ["clock skew", {}, old, {uptime: () => 60}],
    ["sleep or incomplete boot history", {}, old, {inspect: async () => ({id: current.id})}],
    ["PID predates boot", {}, old, {inspect: async () => ({...current, id: windowsID(old)})}],
    ["PID in future", {}, old, {inspect: async () => ({...current, id: windowsID(Date.now() + day)})}],
    ["recent mtime", {}, Date.now()],
    ["near boot", {started_at: new Date(boot - 1000).toISOString()}, boot - 1000],
    ["same boot", {started_at: new Date(boot + 500).toISOString()}, boot + 500],
    ["missing time", {started_at: undefined}],
    ["unparseable time", {started_at: "yesterday"}],
    ["PID unavailable", {pid: null}],
    ["unknown process error", {}, old, {check() { throw new Error("unknown"); }}],
    ["access denied", {}, old, {check: denied, inspect: denied}],
    ["creation query failed", {}, old, {inspect: denied}],
    ["unknown startup", {process_start: null}, old, {inspect: async () => ({id: current.id})}],
    ["invalid process stamp", {process_start: "win32:0"}],
    ["different platforms", {process_start: "linux:00112233-4455-6677-8899-aabbccddeeff:123"}],
  ]) {
    const record = {...legacy, ...fields};
    const {path, locks} = await fixture(record, time, {...probe, ...overrides});
    await assert.rejects(locks.acquire("p"), {code: "browser_profile_locked"}, reason);
    assert.equal(await readFile(path, "utf8"), JSON.stringify(record), reason);
  }
});

test("an unavailable process stamp still permits exclusive creation and safe release", async () => {
  const locks = createProfileLocks(await root(), {...probe, inspect: async () => { throw new Error("unavailable"); }});
  const lock = await locks.acquire("p");
  assert.equal(JSON.parse(await readFile(lock.lockPath, "utf8")).process_start, undefined);
  await assert.rejects(locks.acquire("p"), {code: "browser_profile_locked"});
  await locks.release(lock);
});

test("a recent empty file or live reclaim guard cannot be taken", async () => {
  const {base, path, locks} = await fixture(legacy);
  const guard = `${path}.reclaim`;
  await writeFile(guard, "");
  await assert.rejects(locks.acquire("p"), {code: "browser_profile_locked"});
  await seed(guard, {...legacy, kind: "reclaim", process_start: current.id});
  await assert.rejects(locks.acquire("p"), {code: "browser_profile_locked"});
  assert.equal(await readFile(path, "utf8"), JSON.stringify(legacy));
  await writeFile(path, "");
  const other = createProfileLocks(base);
  await assert.rejects(other.acquire("p"), {code: "browser_profile_locked"});
  assert.equal(await readFile(path, "utf8"), "");
});

test("a live replacement during reclaim arbitration survives the second check", async () => {
  const replacement = {...legacy, token: "new", process_start: current.id};
  let reads = 0;
  const {path, locks} = await fixture(legacy, old, {...probe, async inspect(pid, isLegacy) {
    if (isLegacy && ++reads === 2) await seed(path, replacement);
    return current;
  }});
  await assert.rejects(locks.acquire("p"), {code: "browser_profile_locked"});
  assert.equal(await readFile(path, "utf8"), JSON.stringify(replacement));
  await assert.rejects(access(`${path}.reclaim`), {code: "ENOENT"});
});

test("a denied signal probe alone cannot establish reuse of a Windows service PID", async () => {
  const check = () => { throw Object.assign(new Error("denied"), {code: "EPERM"}); };
  const {locks} = await fixture(legacy, old, {...probe, check});
  // A separate, successful read-only query supplies both boot and creation evidence.
  const lock = await locks.acquire("p");
  await assert.rejects(locks.acquire("p"), {code: "browser_profile_locked"});
  await locks.release(lock);
});

test("Windows reads native process and boot evidence for a pre-boot legacy fixture", {
  skip: process.platform !== "win32",
}, async () => {
  const base = await root();
  const time = Date.UTC(2001, 0, 1);
  await seed(join(base, ".aha2-host.instance"), {
    ...legacy, kind: "instance", started_at: new Date(time).toISOString(),
  }, time);
  const lock = await createInstanceLock(base);
  await assert.rejects(createInstanceLock(base), {code: "browser_host_already_running"});
  await lock.release();
});

test("Windows service PID reuse needs a readable stamp beyond CIM rounding uncertainty", async () => {
  const check = () => { throw Object.assign(new Error("denied"), {code: "EPERM"}); };
  const ticks = BigInt(current.id.split(":")[1]);
  for (const diff of [0n, 1n, -1n, 9n, -10n]) {
    const record = {...legacy, process_start: "win32:" + (ticks + diff)};
    const {locks} = await fixture(record, old, {...probe, check});
    await assert.rejects(locks.acquire("p"), {code: "browser_profile_locked"});
  }
  const stale = {...legacy, process_start: windowsID(boot)};
  const {locks, path} = await fixture(stale, old, {...probe, check});
  await seed(path + ".reclaim", {...stale, kind: "reclaim"});
  const lock = await locks.acquire("p");
  await locks.release(lock);
  for (const inspect of [check, async () => ({}), async () => ({id: "win32:bad"})]) {
    const failed = await fixture(stale, old, {...probe, check, inspect});
    await assert.rejects(failed.locks.acquire("p"), {code: "browser_profile_locked"});
  }
});

test("own stamp retries failures, shares a concurrent query and caches only valid results", async () => {
  for (const fail of [async () => { throw new Error("timeout"); }, async () => ({id: "win32:NaN"})]) {
    const base = await root();
    let calls = 0;
    const system = {...probe, inspect: async () => ++calls === 1 ? fail() : current};
    const first = await createInstanceLock(base, system);
    assert.equal(JSON.parse(await readFile(first.path, "utf8")).process_start, undefined);
    const locks = createProfileLocks(base, system);
    const acquired = await Promise.all(["a", "b", "c"].map(id => locks.acquire(id)));
    for (const lock of acquired) {
      assert.equal(JSON.parse(await readFile(lock.lockPath, "utf8")).process_start, current.id);
      await locks.release(lock);
    }
    assert.equal(calls, 2);
    await first.release();
  }
});

test("null stamp needs the same pre-boot proof as legacy records, including root locks", async () => {
  const base = await root();
  const path = join(base, ".aha2-host.instance");
  const unknown = {...legacy, kind: "instance", process_start: null};
  await seed(path, {...unknown, started_at: new Date(boot + 500).toISOString()}, boot + 500);
  await assert.rejects(createInstanceLock(base, probe), {code: "browser_host_already_running"});
  await seed(path, unknown);
  const lock = await createInstanceLock(base, probe);
  await lock.release();
});
