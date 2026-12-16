// Per-profile directory locks for the AHA2 browser host.
//
// Two layers matter here:
//   1. acquire/release are serialized per profile inside this process;
//   2. the lock file carries a random owner token, and reclaiming a stale lock
//      goes through a separate `.reclaim` file so two host processes cannot
//      both unlink a live lock. Release only removes a file whose token still
//      matches, so a slow owner cannot delete a newer lock.

import {promises as fs} from "node:fs";
import {join, resolve, dirname, win32} from "node:path";
import {randomBytes} from "node:crypto";
import {execFile} from "node:child_process";
import {promisify} from "node:util";
import {uptime} from "node:os";

const LOCK_NAME = ".aha2-host.lock";
const INSTANCE_NAME = ".aha2-host.instance";

export function safeProfileID(value) {
  if (typeof value !== "string" || value === "." || value === "..") return false;
  return /^[A-Za-z0-9_.:-]{1,160}$/.test(value);
}

// The host, not AHA, owns the real user-data directory. AHA only sends the
// logical profile ID; this validates it and keeps the resolved directory a
// direct child of the configured root.
export function profileDir(root, profileID) {
  if (!safeProfileID(profileID)) return "";
  const base = resolve(root);
  const target = resolve(base, profileID);
  if (dirname(target) !== base) return "";
  return target;
}

function lockedError() {
  return Object.assign(new Error("profile directory is locked by another browser process"),
    {code: "browser_profile_locked"});
}

// A PID survives in a lock across reboots and can even be reused in one boot.
// Compare the kernel's creation stamp, never a process name or an estimated
// start time computed from the wall clock and process.uptime().
async function inspectProcess(pid, legacy) {
  if (process.platform === "linux" && !legacy) {
    const boot = (await fs.readFile("/proc/sys/kernel/random/boot_id", "utf8")).trim();
    const stat = await fs.readFile(`/proc/${pid}/stat`, "utf8");
    // Field 2 (comm) can itself contain spaces and parentheses. Field 22
    // counts ticks since boot, so it is meaningful only with the boot ID.
    const ticks = stat.slice(stat.lastIndexOf(")") + 2).split(" ")[19];
    return {id: `linux:${boot}:${ticks}`};
  }
  if (process.platform !== "win32") return {};

  const shell = win32.join(process.env.SystemRoot || "C:\\Windows", "System32/WindowsPowerShell/v1.0/powershell.exe");
  // Only a validated integer goes into this local query. Keep FILETIME as
  // decimal text: rounding to a JS number would lose low bits.
  const script = `
    $ErrorActionPreference = 'Stop'
    $created = ${legacy
      ? `(Get-CimInstance -ClassName Win32_Process -Filter 'ProcessId=${pid}' -Property CreationDate).CreationDate`
      : `[Diagnostics.Process]::GetProcessById(${pid}).StartTime`}
    [Console]::WriteLine($created.ToFileTimeUtc())
  `;
  // Legacy locks have no process stamp. Read the boot event in record order,
  // including any clock changes since then. A missing/truncated log or a
  // clock that went back before boot cannot establish a safe lower bound.
  const history = `
    $events = Get-WinEvent -FilterHashtable @{LogName='System'; ProviderName='Microsoft-Windows-Kernel-General'; Id=1,12} -MaxEvents 256
    $earliest = [long]::MaxValue
    foreach ($entry in $events) {
      if ($entry.Id -eq 12) {
        $boot = $entry.TimeCreated.ToFileTimeUtc()
        if ($boot -le $earliest) { [Console]::WriteLine($boot) }
        break
      }
      $times = @(([xml]$entry.ToXml()).Event.EventData.Data | Where-Object { $_.Name -in 'OldTime','NewTime' })
      if ($times.Count -ne 2) { break }
      foreach ($time in $times) {
        $stamp = [Xml.XmlConvert]::ToDateTimeOffset($time.InnerText).ToFileTime()
        $earliest = [Math]::Min($earliest, $stamp)
      }
    }
  `;
  const {stdout} = await run(shell, ["-NoProfile", "-NonInteractive", "-Command", script + (legacy ? history : "")],
    {windowsHide: true, timeout: 4000});
  const [created, boot] = stdout.trim().split(/\r?\n/);
  return {id: `win32:${created}`, boot: fileTimeMs(boot)};
}

const run = promisify(execFile);
const windowsStamp = /^win32:([1-9]\d{17})$/;
const linuxStamp = /^linux:[a-f0-9]{8}-(?:[a-f0-9]{4}-){3}[a-f0-9]{12}:[1-9]\d*$/;
function fileTimeMs(value) {
  return /^[1-9]\d{17}$/.test(value) ? Number(BigInt(value) / 10000n) - 11644473600000 : NaN;
}

let ownStamp;
const system = {
  platform: process.platform,
  check: pid => process.kill(pid, 0),
  uptime,
  async inspect(pid, legacy) {
    if (pid !== process.pid || legacy) return inspectProcess(pid, legacy);
    // One PowerShell startup per host, outside the wx -> JSON write window.
    return ownStamp ??= inspectProcess(pid, false);
  },
};

async function predatesBoot(path, lock, current, probe) {
  const started = Date.parse(lock.started_at);
  const created = fileTimeMs(windowsStamp.exec(current.id)?.[1]);
  const now = Date.now();
  const bootEstimate = now - probe.uptime() * 1000;
  const margin = 120_000;
  if (!Number.isFinite(started) || new Date(started).toISOString() !== lock.started_at ||
      !Number.isFinite(current.boot) || !Number.isFinite(created) ||
      !(Math.abs(bootEstimate - current.boot) <= margin) ||
      created < current.boot - margin || created > now || current.boot > now) return false;
  const {mtimeMs} = await fs.stat(path);
  return Math.abs(started - mtimeMs) <= 2000 &&
    Math.max(started, mtimeMs) + margin < Math.min(bootEstimate, current.boot, created);
}

async function ownerAlive(path, probe) {
  let raw;
  try {
    raw = await fs.readFile(path, "utf8");
  } catch {
    // Even ENOENT is not permission to unlink a subsequent wx winner.
    return true;
  }
  let lock;
  try {
    lock = JSON.parse(raw);
  } catch {
    // A lock file is created (wx) before its JSON is written. Treat a just
    // created, still-empty file as live so another process cannot unlink it in
    // that window. Leave unreadable non-empty records alone.
    if (raw.length) return true;
    try {
      const info = await fs.stat(path);
      return Date.now() - info.mtimeMs < 60_000;
    } catch {
      return true;
    }
  }
  const pid = lock?.pid;
  if (!Number.isInteger(pid) || pid <= 0 || pid > 2147483647) return true;
  try {
    probe.check(pid);
  } catch (error) {
    if (error?.code === "ESRCH") return false;
    // Windows may deny the signal probe for a service. That proves nothing
    // about ownership; a separate read-only query must still succeed.
    if (probe.platform !== "win32" || error?.code !== "EPERM") return true;
  }
  try {
    const legacy = !Object.hasOwn(lock, "process_start");
    const current = await probe.inspect(pid, legacy);
    if (legacy) {
      if (!await predatesBoot(path, lock, current, probe)) return true;
    } else {
      const recorded = lock.process_start;
      if (typeof recorded !== "string" || typeof current.id !== "string" || recorded === current.id) return true;
      if (!(windowsStamp.test(recorded) && windowsStamp.test(current.id)) &&
          !(linuxStamp.test(recorded) && linuxStamp.test(current.id))) return true;
    }
    // An OS query can be slow. Its result only applies to the record we read.
    return await fs.readFile(path, "utf8") !== raw;
  } catch {
    // No process metadata, no permission, or a failed OS query: keep the lock.
  }
  return true;
}

async function createOwned(path, token, kind, probe) {
  let stamp;
  try {
    stamp = (await probe.inspect(process.pid, false)).id;
  } catch {
    // Explicit null distinguishes a failed query from the old lock format.
  }
  const handle = await fs.open(path, "wx", 0o600);
  try {
    await handle.writeFile(JSON.stringify({
      pid: process.pid,
      process_start: stamp ?? null,
      token,
      kind,
      started_at: new Date().toISOString(),
    }));
  } catch (error) {
    await handle.close().catch(() => {});
    await fs.unlink(path).catch(() => {});
    throw error;
  }
  await handle.close();
}

async function releaseOwned(path, token) {
  try {
    const raw = await fs.readFile(path, "utf8");
    if (JSON.parse(raw).token === token) await fs.unlink(path);
  } catch {
    // Already released or replaced by a newer owner; never delete a lock whose
    // token does not match.
  }
}

// claimExclusive builds a lock at path. A stale file is reclaimed through
// path.reclaim, so only one process can remove it; every other process fails
// closed without ever unlinking a lock it did not observe as stale.
async function claimExclusive(path, token, kind, conflictError, probe, depth = 0) {
  try {
    await createOwned(path, token, kind, probe);
    return;
  } catch (error) {
    if (!error || error.code !== "EEXIST") throw error;
  }
  if (depth >= 3 || await ownerAlive(path, probe)) throw conflictError();
  const reclaimPath = `${path}.reclaim`;
  const reclaimToken = randomBytes(16).toString("hex");
  // A stale reclaim file needs the same arbitration. Blind unlink here
  // allows two contenders to remove each other's newly acquired guard.
  await claimExclusive(reclaimPath, reclaimToken, "reclaim", conflictError, probe, depth + 1);
  try {
    // Re-check after winning the reclaim slot: a new owner may have replaced
    // the stale file while this process was waiting.
    if (await ownerAlive(path, probe)) throw conflictError();
    try {
      await fs.unlink(path);
      await createOwned(path, token, kind, probe);
    } catch {
      throw conflictError();
    }
  } finally {
    await releaseOwned(reclaimPath, reclaimToken);
  }
}

export function createProfileLocks(root, probe = system) {
  const queues = new Map();
  const serial = (key, fn) => {
    const previous = queues.get(key) || Promise.resolve();
    const result = previous.then(fn, fn);
    const tail = result.catch(() => {});
    queues.set(key, tail);
    void tail.finally(() => {
      if (queues.get(key) === tail) queues.delete(key);
    });
    return result;
  };

  const acquire = profileID => serial(profileID, async () => {
    const directory = profileDir(root, profileID);
    if (!directory) {
      throw Object.assign(new Error("invalid profile id"), {code: "browser_profile_invalid"});
    }
    await fs.mkdir(directory, {recursive: true, mode: 0o700});
    const lockPath = join(directory, LOCK_NAME);
    const token = randomBytes(16).toString("hex");
    await claimExclusive(lockPath, token, "profile", lockedError, probe);
    return {profileID, lockPath, token};
  });

  const release = lock => {
    if (!lock) return Promise.resolve();
    return serial(lock.profileID, () => releaseOwned(lock.lockPath, lock.token));
  };

  return {acquire, release};
}

// One host per profile root. This is the startup layer that prevents two host
// processes from racing on the same user-data directories even before a
// profile lock exists.
export async function createInstanceLock(root, probe = system) {
  const path = join(resolve(root), INSTANCE_NAME);
  const token = randomBytes(16).toString("hex");
  await claimExclusive(path, token, "instance", () => Object.assign(
    new Error("another AHA2 browser host is already using this profile root"),
    {code: "browser_host_already_running"}), probe);
  return {path, token, release: () => releaseOwned(path, token)};
}
