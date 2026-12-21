// Browser paths belong to the service account. Only brand names and display
// modes are returned by the HTTP API.
import {accessSync, constants, statSync} from "node:fs";
import {homedir, userInfo} from "node:os";
import {posix, win32} from "node:path";
import {execFile} from "node:child_process";
import {promisify} from "node:util";

export const browserKinds = ["edge", "chrome", "chromium"];
const run = promisify(execFile);
const linuxCommands = {
  edge: ["microsoft-edge-stable", "microsoft-edge"],
  chrome: ["google-chrome-stable", "google-chrome"],
  chromium: ["chromium", "chromium-browser"],
};
const macNames = {edge: "Microsoft Edge", chrome: "Google Chrome", chromium: "Chromium"};

function executable(file) {
  try {
    accessSync(file, constants.X_OK);
    return statSync(file).isFile();
  } catch {
    return false;
  }
}

export function browserExecutable(kind, {platform = process.platform, env = process.env,
  home = homedir(), usable = executable} = {}) {
  if (!browserKinds.includes(kind)) return "";
  const path = platform === "win32" ? win32 : posix;
  const override = env[`AHA2_${kind.toUpperCase()}_PATH`]?.trim();
  if (override) return path.isAbsolute(override) && usable(override) ? override : "";
  let candidates = [];
  let names = [];
  if (platform === "win32") {
    const pf = env.ProgramFiles || "C:\\Program Files";
    const x86 = env["ProgramFiles(x86)"] || "C:\\Program Files (x86)";
    const roots = kind === "edge" ? [x86, pf] : [pf, x86];
    roots.push(env.LOCALAPPDATA);
    const suffix = {edge: "Microsoft/Edge/Application/msedge.exe",
      chrome: "Google/Chrome/Application/chrome.exe", chromium: "Chromium/Application/chrome.exe"}[kind];
    candidates = roots.filter(Boolean).map(root => path.join(root, suffix));
    names = [{edge: "msedge.exe", chrome: "chrome.exe", chromium: "chromium.exe"}[kind]];
  } else if (platform === "darwin") {
    const name = macNames[kind];
    candidates = ["/Applications", path.join(home, "Applications")]
      .map(root => path.join(root, name + ".app", "Contents/MacOS", name));
    names = [name];
  } else if (platform === "linux") {
    names = linuxCommands[kind];
    candidates = names.map(name => "/usr/bin/" + name);
    candidates.push({edge: "/opt/microsoft/msedge/msedge", chrome: "/opt/google/chrome/chrome",
      chromium: "/snap/bin/chromium"}[kind]);
  }
  for (const dir of (env.PATH || "").split(path.delimiter).filter(dir => path.isAbsolute(dir))) {
    // Portable Chromium builds also use chrome.exe. An arbitrary PATH entry
    // with that filename cannot establish that Google Chrome is installed.
    if (platform === "win32" && kind === "chrome" &&
        !path.normalize(dir).toLowerCase().replace(/\\$/, "").endsWith("\\google\\chrome\\application")) continue;
    for (const name of names) candidates.push(path.join(dir, name));
  }
  return candidates.find(usable) || "";
}

function hasWaylandDisplay() {
  if (process.env.WAYLAND_DISPLAY) return true;
  const runtime = process.env.XDG_RUNTIME_DIR;
  if (!runtime || !posix.isAbsolute(runtime)) return false;
  try {
    return statSync(posix.join(runtime, "wayland-0")).isSocket();
  } catch {
    return false;
  }
}

export async function displayAvailable() {
  try {
    if (process.platform === "linux") return Boolean(process.env.DISPLAY || hasWaylandDisplay());
    if (process.platform === "darwin") {
      if (statSync("/dev/console").uid !== userInfo().uid) return false;
      const {stdout} = await run("/bin/launchctl", ["managername"], {timeout: 3000});
      return stdout.trim() === "Aqua";
    }
    if (process.platform === "win32") {
      const shell = win32.join(process.env.SystemRoot || "C:\\Windows", "System32/WindowsPowerShell/v1.0/powershell.exe");
      const {stdout} = await run(shell, ["-NoProfile", "-NonInteractive", "-Command",
        "[Environment]::UserInteractive -and ((Get-Process -Id $PID).SessionId -ne 0)"], {windowsHide: true, timeout: 5000});
      return stdout.trim().toLowerCase() === "true";
    }
  } catch { /* No usable interactive service session. */ }
  return false;
}

export async function launchBrowser(chromium, directory, {autoOpen, ...options}, headed, platform = process.platform) {
  // Both attempts share a deadline inside the Go host client's 60 s timeout.
  // Otherwise a late browser can outlive a request the Owner already saw fail.
  const deadline = performance.now() + 45_000;
  function launch(headless) {
    const timeout = Math.max(1, Math.ceil(deadline - performance.now()));
    const launchOptions = {...options, timeout, headless, args: [...options.args], viewport: null};
    if (platform === "linux") launchOptions.chromiumSandbox = true;
    if (headless) {
      launchOptions.viewport = {width: 1280, height: 800};
      if (platform === "linux") {
        // ANGLE on some full Chromium versions still tries XCB when a stale
        // DISPLAY survives in a headless process after a failed window launch.
        launchOptions.env = {...process.env};
        delete launchOptions.env.DISPLAY;
        delete launchOptions.env.WAYLAND_DISPLAY;
      }
      // Playwright 1.49 supplies the old spelling. Select unified headless
      // explicitly on full browsers which still have both implementations.
      launchOptions.ignoreDefaultArgs = ["--headless"];
      launchOptions.args.push("--headless=new");
    } else if (platform === "linux" && !process.env.DISPLAY && hasWaylandDisplay()) {
      launchOptions.args.push("--ozone-platform=wayland");
    }
    if (autoOpen) {
      // Playwright 1.49 appends about:blank *and waits for a page* on a
      // persistent launch. Filtering that argument alone hangs startup.
      // Use its pipe transport and the same Profile, without a startup tab.
      // Keep automation, popup, credential-store and sandbox behavior explicit.
      launchOptions.ignoreDefaultArgs = true;
      launchOptions.args.push(
        "--no-startup-window", "--no-first-run", "--no-default-browser-check",
        "--enable-automation", "--disable-extensions", "--disable-default-apps",
        "--disable-background-networking", "--disable-component-update",
        "--disable-popup-blocking", "--disable-background-timer-throttling",
        "--disable-renderer-backgrounding", "--disable-backgrounding-occluded-windows",
        "--disable-dev-shm-usage", "--password-store=basic", "--use-mock-keychain",
        "--user-data-dir=" + directory, "--remote-debugging-pipe",
      );
      if (headless) launchOptions.args.push("--hide-scrollbars", "--mute-audio");
    }
    return chromium.launchPersistentContext(directory, launchOptions);
  }
  if (headed) {
    try {
      return {context: await launch(false), displayMode: "headed"};
    } catch (error) {
      // A display variable can survive logout or point to a server which
      // rejects our credentials. Retry only an actual display failure.
      if (!/Missing X server|cannot open display|unable to open X display|failed to connect to (?:the )?Wayland display|cannot connect to X server/i.test(String(error))) throw error;
    }
  }
  return {context: await launch(true), displayMode: "headless"};
}
