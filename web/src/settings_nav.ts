import {icon} from "./icons.js";
import {t} from "./i18n.js";
import {updateBadgeVisible} from "./update_badge.js";

// Retain the old hashes, including #other from locked workspace terminals.
export const settingsSections = [
  ["advanced", "settings.general", "settings"],
  ["other", "settings.network", "shield"],
  ["runtime", "settings.runtime", "bot"],
  ["prompts", "advanced.prompts.title", "file"],
  ["sync", "advanced.sync.title", "sync"],
  ["proxy", "advanced.proxy.title", "proxy"],
  ["mcp", "advanced.mcp.title", "link"],
  ["data", "advanced.data.title", "server"],
  ["vault", "settings.vault", "knowledge"],
] as const;

export type SettingsView = typeof settingsSections[number][0];

export function isSettingsView(value: unknown): value is SettingsView {
  return settingsSections.some(([view]) => view === value);
}

interface SettingsStatus {
  originOff: boolean;
  syncError: boolean;
  conflicts: number;
  proxyEnabled: boolean;
}

export function settingsLayout(view: string, content: string, status: SettingsStatus): string {
  const badges: Partial<Record<SettingsView, string>> = {
    advanced: `<small id="settings-update" ${updateBadgeVisible() ? "" : "hidden"}>${t("owner.updateAvailable")}</small>`,
    other: status.originOff ? `<small class="warning">${t("settings.originOff")}</small>` : "",
    sync: status.syncError ? `<small class="warning">${t("settings.syncError")}</small>`
      : status.conflicts ? `<small class="warning">${t("settings.conflicts", {count: status.conflicts})}</small>` : "",
    proxy: status.proxyEnabled ? `<small>${t("settings.enabled")}</small>` : "",
  };
  const tabs = settingsSections.map(([id, label, glyph]) =>
    `<button type="button" data-view="${id}"${id === view ? ' aria-current="page"' : ""}>${icon(glyph)}<span>${t(label)}</span>${badges[id] || ""}</button>`
  ).join("");
  const wide = ["prompts", "mcp", "data"].includes(view);
  return `<div class="settings-layout${wide ? " settings-wide" : ""}">
    <nav class="settings-nav" aria-label="${t("advanced.title")}">${tabs}</nav>
    <div class="settings-content">${content}</div>
  </div>`;
}

// Use the server's path syntax even when the browser runs on another OS.
export function recoveryFile(dataDir: string): string {
  if (!dataDir) return "setup-token";
  const separator = dataDir.includes("\\") ? "\\" : "/";
  return dataDir.replace(/[\\/]+$/, "") + separator + "setup-token";
}
