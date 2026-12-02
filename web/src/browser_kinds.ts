import type {BrowserHostView, BrowserProfile} from "./types.js";

export const browserNames = {edge: "Microsoft Edge", chrome: "Google Chrome", chromium: "Chromium"};

export function installedBrowsers(host?: BrowserHostView | null): BrowserProfile["browser_kind"][] {
  return host?.browsers ?? (host?.edge_available ? ["edge"] : []);
}

export function displayLabel(host: BrowserHostView | null | undefined, profileID: string): string {
  const mode = host?.session_modes?.[profileID];
  return mode === "headless" ? "无头运行" : mode === "headed" ? "宿主窗口" : "";
}
