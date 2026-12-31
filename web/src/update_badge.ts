import {api} from "./api.js";
import {t} from "./i18n.js";

// The settings icon doubles as the update indicator. This module owns the
// "an update is available" bit so the always-running startup check and the
// lazily loaded update panel write to one source of truth.

type UpdateAvailabilityView = {has_update?: unknown};

const checkEndpoint = "/api/v1/system/update/check";
const checkTimeoutMs = 20_000;
// The server caches a non-forced check for five minutes. Re-checking every
// half hour catches releases found by a tab that stays open all day without
// turning the badge into a poller.
const recheckIntervalMs = 30 * 60_000;
// Visibility changes can fire in bursts (tab switching). Keep them at least
// five minutes apart; the backend cache makes anything faster pointless.
const visibilityMinIntervalMs = 5 * 60_000;

let available = false;
let started = false;
// Incremented on every start/stop. A response that arrives after logout (or
// after a new session started) belongs to an older generation and is dropped.
let generation = 0;
let inFlight: Promise<boolean | undefined> | null = null;
let lastAttemptAt = 0;
let timer: ReturnType<typeof setInterval> | undefined;

export function updateBadgeMarkup(visible: boolean = available): string {
  return visible ? `<span class="update-badge" aria-hidden="true">1</span>` : "";
}

export function updateBadgeButtonClass(visible: boolean = available): string {
  return visible ? " has-update" : "";
}

export function settingsButtonTitle(visible: boolean = available): string {
  const base = t("owner.advanced");
  return visible ? `${base} · ${t("owner.updateAvailable")}` : base;
}

export function updateAvailableFromView(view: unknown): boolean {
  return Boolean(view && typeof view === "object" && (view as UpdateAvailabilityView).has_update === true);
}

export function updateBadgeVisible(): boolean {
  return available;
}

// Re-sync the already rendered icon button without a full app render. shell()
// also includes the badge in its markup, so the two paths agree no matter
// which render cycle created the button.
export function syncUpdateBadge(): void {
  if (typeof document === "undefined") return;
  const indicator = document.getElementById("settings-update");
  if (indicator) indicator.hidden = !available;
  const button = document.getElementById("advanced-settings");
  if (!button) return;
  let badge = button.querySelector<HTMLElement>(".update-badge");
  if (available && !badge) {
    button.insertAdjacentHTML("beforeend", updateBadgeMarkup());
    badge = button.querySelector<HTMLElement>(".update-badge");
  }
  if (!available && badge) badge.remove();
  button.classList.toggle("has-update", available);
  const title = settingsButtonTitle();
  button.setAttribute("title", title);
  button.setAttribute("aria-label", title);
}

export function setUpdateAvailable(next: boolean): void {
  const value = next === true;
  // Polling during an upgrade re-accepts the same status on every tick.
  if (value === available) return;
  available = value;
  syncUpdateBadge();
}

// The update panel calls this after every status response (including a
// successful upgrade), so the badge follows the panel instead of drifting.
export function applyUpdateView(view: unknown): boolean {
  const next = updateAvailableFromView(view);
  setUpdateAvailable(next);
  return next;
}

async function checkOnce(): Promise<boolean | undefined> {
  const requestGeneration = generation;
  lastAttemptAt = Date.now();
  try {
    const view = await api.request<UpdateAvailabilityView>(checkEndpoint, {
      method: "POST",
      body: JSON.stringify({force: false}),
      signal: AbortSignal.timeout(checkTimeoutMs),
    });
    // A late response must not revive the badge after stopUpdateBadge().
    if (requestGeneration !== generation) return undefined;
    setUpdateAvailable(updateAvailableFromView(view));
    return available;
  } catch {
    // No data is not "no update": keep the last known answer. On a first
    // failed check the badge simply stays hidden.
    return undefined;
  }
}

// Non-forced update check shared by startup, visibility and interval paths.
// Concurrent callers reuse the same promise instead of sending another request.
export function checkUpdateBadge(): Promise<boolean | undefined> {
  if (inFlight) return inFlight;
  const run = checkOnce();
  inFlight = run;
  void run.finally(() => {
    if (inFlight === run) inFlight = null;
  });
  return run;
}

function onVisibilityChange(): void {
  if (!started || typeof document === "undefined" || document.visibilityState !== "visible") return;
  if (Date.now() - lastAttemptAt < visibilityMinIntervalMs) return;
  void checkUpdateBadge();
}

export function startUpdateBadge(): void {
  if (started) return;
  started = true;
  generation++;
  void checkUpdateBadge();
  if (typeof document !== "undefined") document.addEventListener("visibilitychange", onVisibilityChange);
  if (typeof window !== "undefined") {
    timer = window.setInterval(() => {
      if (typeof document !== "undefined" && document.visibilityState !== "visible") return;
      void checkUpdateBadge();
    }, recheckIntervalMs);
  }
}

export function stopUpdateBadge(): void {
  started = false;
  generation++;
  // Let a later start issue a fresh check; the stale promise is dropped by the
  // generation check even though it cannot be cancelled.
  inFlight = null;
  if (timer !== undefined) {
    clearInterval(timer);
    timer = undefined;
  }
  if (typeof document !== "undefined") document.removeEventListener("visibilitychange", onVisibilityChange);
  setUpdateAvailable(false);
}
