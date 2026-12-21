export interface SharedControlProbe {
  appShared?: boolean;
  desktop?: {session?: {id?: string; expires_at?: string} | null} | null;
  browser?: {
    grants?: Array<{status?: string; expires_at?: string; session?: {state?: string} | null}>;
    session?: {state?: string} | null;
  } | null;
}

function isActiveBrowserSessionState(state?: string): boolean {
  return Boolean(state && state !== "closed" && state !== "error");
}

function isExpiredSharedControlTime(expiresAt: string | undefined, now: number): boolean {
  if (!expiresAt) return false;
  const parsed = Date.parse(expiresAt);
  if (!Number.isFinite(parsed)) return false;
  // Go zero time.Time (e.g. "0001-01-01T00:00:00Z", or year <= 1 with tz offset) means no expiry.
  if (new Date(parsed).getUTCFullYear() <= 1) return false;
  return parsed <= now;
}

export function hasActiveDesktopTarget(
  desktop?: SharedControlProbe["desktop"] | null,
  now = Date.now(),
): boolean {
  const session = desktop?.session;
  return Boolean(session?.id && !isExpiredSharedControlTime(session.expires_at, now));
}

export function hasActiveBrowserTarget(
  browser?: SharedControlProbe["browser"] | null,
  now = Date.now(),
): boolean {
  if (isActiveBrowserSessionState(browser?.session?.state)) return true;
  return (browser?.grants || []).some(grant => {
    if (grant.status !== "active") return false;
    if (isExpiredSharedControlTime(grant.expires_at, now)) return false;
    return !grant.session || isActiveBrowserSessionState(grant.session.state);
  });
}

export function hasActiveSharedControlTarget(probe?: SharedControlProbe | null, now = Date.now()): boolean {
  return probe?.appShared === true || hasActiveDesktopTarget(probe?.desktop, now) || hasActiveBrowserTarget(probe?.browser, now);
}

export function resolveInitialSharedControlMode(
  probe?: SharedControlProbe | null,
  now = Date.now(),
): "display" | "browser" {
  return !hasActiveDesktopTarget(probe?.desktop, now) && hasActiveBrowserTarget(probe?.browser, now)
    ? "browser"
    : "display";
}

// Live SSE delivers browser_* / desktop_* events directly to probeTaskSharedControl.
// Fallback polling runs every 2s, so throttle shared-control probes to >=10s to
// avoid amplifying /desktop and /browser (host.Health) traffic.
export const SHARED_CONTROL_FALLBACK_PROBE_MS = 10_000;

export function shouldRefreshSharedControlOnFallback(options: {
  realtimeState: "connecting" | "live" | "fallback";
  lastProbeAt: number;
  now?: number;
  throttleMS?: number;
}): boolean {
  if (options.realtimeState !== "fallback") return false;
  const now = options.now ?? Date.now();
  const throttleMS = options.throttleMS ?? SHARED_CONTROL_FALLBACK_PROBE_MS;
  return options.lastProbeAt <= 0 || now - options.lastProbeAt >= throttleMS;
}
