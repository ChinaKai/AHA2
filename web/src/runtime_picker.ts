import type {AgyAccount, ClaudeAccount, ClaudeModelOption, CodexAccount, CodexModelOption, Model, WorkspaceProbe} from "./types.js";
import {t} from "./i18n.js";
import {supportedBackendName} from "./backends.js";

export type RuntimeSelection = {
  backend?: string;
  model_source?: string;
  model_id?: string;
  codex_account_id?: string;
  agy_account_id?: string;
  claude_account_id?: string;
  account_mode?: string;
  wire_model?: string;
  stream_idle_timeout_ms?: number;
  stream_max_retries?: number;
  fast_mode?: boolean;
  filesystem?: string;
  approval?: string;
  proxy_enabled?: boolean;
};

// backendLabel uses the same full display names as the Models page catalog.
export function backendLabel(backend: string): string {
  return supportedBackendName(backend);
}

export type ClaudeOfficialAvailability = "ready" | "not_logged_in" | "unknown" | "unavailable";

export type ClaudeOfficialCatalog = {
  availability: ClaudeOfficialAvailability;
  models: ClaudeModelOption[];
  message?: string;
};

const CLAUDE_OFFICIAL_LABELS: Record<ClaudeOfficialAvailability, string> = {
  ready: "Official",
  not_logged_in: "Official（暂不可用）",
  unknown: "Official（待检测）",
  unavailable: "Official（暂不可用）",
};

type CodexWorkspaceCatalog = {
  ready: boolean;
  models: CodexModelOption[];
};

const claudeOfficialCatalogs = new Map<string, ClaudeOfficialCatalog>();
const codexWorkspaceCatalogs = new WeakMap<HTMLSelectElement, CodexWorkspaceCatalog>();

function escapeHTML(value: unknown): string {
  return String(value ?? "")
    .replaceAll("&", "&amp;")
    .replaceAll("<", "&lt;")
    .replaceAll(">", "&gt;")
    .replaceAll('"', "&quot;")
    .replaceAll("'", "&#039;");
}

function accountName(account: CodexAccount): string {
  const name = account.label || account.email || account.account_id || account.id;
  const codex = (account.usage?.rate_limits || []).find(limit => limit.id === "codex");
  const weekly = [codex?.primary_window, codex?.secondary_window].find(window => {
    const days = Number(window?.limit_window_seconds || 0) / (24 * 60 * 60);
    return days >= 6 && days <= 8;
  });
  return weekly ? `${name} · 周额度已用 ${Number(weekly.used_percent || 0)}%` : name;
}

const accountSources = ["official", "claude_native", "agy_native"];
const workspaceAccount = "workspace";
const managedAccountPrefix = "managed:";
// The saved unavailable option stays enabled so FormData carries this value.
const unavailableAccount = "unavailable";

function savedAccountChoice(source: string, selection: RuntimeSelection): string {
  const accountID = source === "official" ? selection.codex_account_id : source === "agy_native" ? selection.agy_account_id : selection.claude_account_id;
  return accountID && selection.account_mode !== workspaceAccount ? managedAccountPrefix + accountID : workspaceAccount;
}

function runtimeAccountOptions(source: string, accounts: CodexAccount[], agyAccounts: AgyAccount[], claudeAccounts: ClaudeAccount[], selection: RuntimeSelection): {html: string; unavailable: boolean} {
  const selected = savedAccountChoice(source, selection);
  const choices = source === "official" ? accounts
    .map(account => ({
      id: account.id,
      label: accountName(account),
      available: Boolean(account.credential_configured && (!account.status || account.status === "ready")),
    }))
    : (source === "agy_native" ? agyAccounts : claudeAccounts.filter(account => account.status !== "deleted")).map(account => ({
      id: account.id,
      label: account.email && account.label !== account.email ? `${account.label} · ${account.email}` : account.label || account.id,
      available: account.credential_configured && (!("status" in account) || account.status === "ready"),
    }));
  const saved = choices.find(({id}) => selected === managedAccountPrefix + id);
  const unavailable = selected !== workspaceAccount && !saved?.available;
  const options = choices.map(({id, label, available}) => {
    const value = managedAccountPrefix + id;
    const isSelected = selected === value;
    if (available) return option(value, label, isSelected);
    return option(isSelected ? unavailableAccount : value, `${label} · ${t("task.account.unavailableOption")}`, isSelected, !isSelected);
  });
  if (unavailable && !saved) {
    options.push(option(unavailableAccount, t("task.account.unavailableOption"), true));
  }
  return {html: option(workspaceAccount, t("task.account.workspace"), selected === workspaceAccount) + options.join(""), unavailable};
}

function runtimeAccountHelp(unavailable: boolean): string {
  return t(unavailable ? "task.account.unavailable" : "task.account.help");
}

export function runtimeWorkspaceLoginSource(prefix: string): string | undefined {
  const account = document.querySelector<HTMLSelectElement>(`#${prefix}-account`);
  if (account && !account.disabled && account.value === workspaceAccount) return account.dataset.source;
}

export function runtimeAccountPayload(source: string, choice: unknown): {account_mode?: string; codex_account_id?: string; agy_account_id?: string; claude_account_id?: string} {
  if (!accountSources.includes(source)) return {};
  if (choice === unavailableAccount) throw new Error(runtimeAccountHelp(true));
  if (choice === workspaceAccount) return {account_mode: workspaceAccount};
  const value = typeof choice === "string" && choice.startsWith(managedAccountPrefix) ? choice.slice(managedAccountPrefix.length) : "";
  if (value && source === "official") return {account_mode: "managed", codex_account_id: value};
  if (value && source === "agy_native") return {account_mode: "managed", agy_account_id: value};
  if (value && source === "claude_native") return {account_mode: "managed", claude_account_id: value};
  throw new Error(t("task.account.required"));
}

function runtimeAccountHTML(prefix: string, source: string, accounts: CodexAccount[], agyAccounts: AgyAccount[], claudeAccounts: ClaudeAccount[], selection: RuntimeSelection): string {
  const catalogs = accountSources.map(key => ({key, ...runtimeAccountOptions(key, accounts, agyAccounts, claudeAccounts, selection)}));
  const current = catalogs.find(({key}) => key === source);
  const options = catalogs.map(({key, html}) => `<template id="${prefix}-account-options-${key}">${html}</template>`).join("");
  return `<div id="${prefix}-account-field" class="runtime-picker" ${current ? "" : "hidden"}>
    <label>${t("task.account.label")}<select name="account_choice" id="${prefix}-account" data-source="${current?.key || ""}" ${current ? "required" : "disabled"} aria-describedby="${prefix}-account-help">${current?.html || ""}</select></label>
    <div class="field-help" id="${prefix}-account-help">${runtimeAccountHelp(Boolean(current?.unavailable))}</div>
    <div class="field-help" id="${prefix}-workspace-detection" role="status" hidden></div>
    ${options}
  </div>`;
}

function codexModelOptions(
  accounts: CodexAccount[], choice: string, savedWorkspaceModel: string, catalog?: CodexWorkspaceCatalog,
): CodexModelOption[] {
  if (choice === workspaceAccount) {
    if (!catalog?.ready) return [];
    const models = [{wire_model: "default", display_name: t("task.account.codexModel")}, ...catalog.models];
    if (savedWorkspaceModel && !models.some(model => model.wire_model === savedWorkspaceModel)) {
      models.push({wire_model: savedWorkspaceModel, display_name: t("task.workspaceDetection.codexSavedModel", {model: savedWorkspaceModel})});
    }
    return models;
  }
  if (!choice.startsWith(managedAccountPrefix)) return [];
  const accountID = choice.slice(managedAccountPrefix.length);
  return accounts.find(account => account.id === accountID)?.available_models || [];
}

function option(value: string, label: string, selected: boolean, disabled = false): string {
  return `<option value="${escapeHTML(value)}" ${selected ? "selected" : ""}${disabled ? " disabled" : ""}>${escapeHTML(label)}</option>`;
}

// Backend proxy is a two-value setting, so it renders as an ordinary select like
// every neighbouring field rather than a lone checkbox. The value is submitted
// as "enabled"/"disabled"; read it back with proxyEnabledFrom.
export function proxyEnabledFrom(value: unknown): boolean {
  return String(value || "") === "enabled";
}

export function proxyOptionsHTML(enabled: boolean): string {
  return `<option value="disabled" ${enabled ? "" : "selected"}>关闭</option><option value="enabled" ${enabled ? "selected" : ""}>开启</option>`;
}

// Fallback tiers when the selected model does not declare its own list.
export const DEFAULT_EFFORT_LEVELS = ["low", "medium", "high", "xhigh"];
export const CLAUDE_DEFAULT_EFFORT_LEVELS = ["low", "medium", "high", "xhigh", "max"];

// One short lowercase word, the same shape the server accepts.
const EFFORT_TOKEN = /^[a-z][a-z0-9_-]{0,31}$/;

export function isEffortToken(value: unknown): value is string {
  return typeof value === "string" && EFFORT_TOKEN.test(value);
}

// Trims and lowercases catalog entries, drops anything that is not a tier word
// (blank, spaces, punctuation, non-strings) and de-duplicates in catalog order.
export function cleanEffortLevels(values: unknown): string[] {
  if (!Array.isArray(values)) return [];
  const result: string[] = [];
  for (const value of values) {
    const level = typeof value === "string" ? value.trim().toLowerCase() : "";
    if (isEffortToken(level) && !result.includes(level)) result.push(level);
  }
  return result;
}

// Default-effort choices in the model edit dialog: the model's declared tiers
// when it has them (so a model declaring only high/persistent cannot default to
// low), else the generic list; a stored default of valid shape stays listed.
export function modelEditEffortOptions(fallback: string[], declared: unknown, stored: string): string[] {
  const levels = cleanEffortLevels(declared);
  const base = levels.length ? levels : cleanEffortLevels(fallback);
  return isEffortToken(stored) && !base.includes(stored) ? [...base, stored] : base;
}

export type EffortModelSelection = {
  backend: string;
  source?: string;
  codexModel?: CodexModelOption;
  claudeModel?: ClaudeModelOption;
  model?: Model;
};

// The one place that decides which reasoning tiers a Backend + source + model
// offers. The picker, the Agent config form and its validation all call it, so
// a model that declares max/ultra/persistent is offered and accepted everywhere.
// agy has no effort control and gets an empty list.
export function reasoningEffortLevels(selection: EffortModelSelection): string[] {
  const {backend} = selection;
  if (backend === "agy") return [];
  const fallback = backend === "claude" ? CLAUDE_DEFAULT_EFFORT_LEVELS : DEFAULT_EFFORT_LEVELS;
  let declared: string[] = [];
  if (backend === "codex" && selection.source === "official") {
    declared = cleanEffortLevels(selection.codexModel?.reasoning_efforts);
  } else if (backend === "claude" && selection.source === "claude_native") {
    declared = cleanEffortLevels(selection.claudeModel?.supported_effort_levels);
  } else {
    declared = cleanEffortLevels(selection.model?.capabilities?.reasoning_efforts);
  }
  return declared.length ? declared : [...fallback];
}

export const CODEX_FAST_SERVICE_TIER = "priority";

// Whether a Codex Official model offers the Fast (priority) tier. A model whose
// catalog did not report service tiers (older cached data, the CLI default
// entry) keeps the switch, as before; one that reports a list without priority
// does not.
export function codexFastTier(model?: CodexModelOption): {supported: boolean; description: string} {
  const tiers = model?.service_tiers;
  if (!Array.isArray(tiers)) return {supported: true, description: ""};
  const tier = tiers.find(item => item?.id === CODEX_FAST_SERVICE_TIER);
  return {supported: Boolean(tier), description: String(tier?.description || "").trim()};
}

// Tiers for a stored selection before the picker has synced, used for the
// first render of the Agent config form.
export function runtimeSelectionEffortLevels(prefix: string, models: Model[], accounts: CodexAccount[], selection: RuntimeSelection): string[] {
  const backend = String(selection.backend || "");
  const source = String(selection.model_source || "env");
  const codexModel = backend === "codex" && source === "official"
    ? codexModelOptions(accounts, savedAccountChoice("official", selection), "").find(model => model.wire_model === selection.wire_model)
    : undefined;
  const claudeModel = backend === "claude" && source === "claude_native"
    ? claudeOfficialCatalogs.get(prefix)?.models.find(model => model.wire_model === selection.wire_model)
    : undefined;
  const model = source === "env" ? models.find(item => item.id === selection.model_id) : undefined;
  return reasoningEffortLevels({backend, source, codexModel, claudeModel, model});
}

// The tiers the effort select currently allows: the model's list plus a stored
// tier the model does not declare, which is kept visible rather than dropped.
export function runtimeEffortChoices(prefix: string): string[] | undefined {
  const effort = document.querySelector<HTMLSelectElement>(`#${prefix}-effort`);
  if (!effort?.dataset.effortLevels) return undefined;
  let levels: string[] = [];
  try {
    levels = cleanEffortLevels(JSON.parse(effort.dataset.effortLevels));
  } catch {
    return undefined;
  }
  const saved = effort.dataset.savedEffort || "";
  return saved && !levels.includes(saved) ? [...levels, saved] : levels;
}

export function effortOptionsHTML(levels: string[], saved: string, selected: string): string {
  const extra = saved && !levels.includes(saved) ? saved : "";
  return levels.map(level => option(level, level, level === selected)).join("") +
    (extra ? option(extra, t("task.effort.undeclared", {effort: extra}), extra === selected) : "");
}

export function resolveReasoningEffort(
  effortLevels: string[],
  savedEffort: string,
  modelDefault: string,
  preferModelDefault: boolean,
): string {
  if (preferModelDefault && effortLevels.includes(modelDefault)) return modelDefault;
  if (effortLevels.includes(savedEffort)) return savedEffort;
  if (effortLevels.includes(modelDefault)) return modelDefault;
  return effortLevels.includes("medium") ? "medium" : (effortLevels[0] || "");
}

function envModelOptions(models: Model[], selectedID: string): string {
  const grouped = new Map<string, Model[]>();
  for (const model of models) {
    const provider = model.provider_name || model.provider_id || "未分组";
    grouped.set(provider, [...(grouped.get(provider) || []), model]);
  }
  return [...grouped.entries()].map(([provider, items]) =>
    `<optgroup label="${escapeHTML(provider)}">${items.map(model => option(model.id, model.display_name, model.id === selectedID)).join("")}</optgroup>`
  ).join("");
}

function officialModelOptions(catalog: ClaudeOfficialCatalog | undefined, selected: string): string {
  const models = catalog?.models || [];
  if (models.length === 0) {
    const label = catalog?.message || "暂不可用";
    const selectedOption = selected ? option(selected, `${selected}（暂不可用）`, true) : "";
    return `${selectedOption}${option("", label, !selectedOption)}`;
  }
  return models.map(model => option(
    model.wire_model,
    model.display_name || model.wire_model,
    model.wire_model === selected,
  )).join("");
}

export function agyOfficialModelOptions(probe: WorkspaceProbe | undefined, saved: string, selected = ""): string {
  const ready = probe?.status === "ready";
  if (!ready) return saved ? option(saved, saved === "default" ? t("agyAccounts.cliModel") : saved, true) : "";
  const ids = (probe.model_ids || []).filter(id => id !== "default");
  const current = probe.current_model_id ? ` · ${probe.current_model_id}` : "";
  const available = ["default", ...ids];
  if (saved && !available.includes(saved)) available.push(saved);
  const value = available.includes(selected) ? selected : "default";
  return available.map(id => option(id,
    id === "default" ? `${t("agyAccounts.cliModel")}${current}` : ids.includes(id) ? id : `${id}（当前未检测到）`,
    value === id,
  )).join("");
}

export function setAgyOfficialCatalog(prefix: string, probe?: WorkspaceProbe): void {
  const select = document.querySelector<HTMLSelectElement>(`#${prefix}-agy-native-model`);
  const status = document.querySelector<HTMLElement>(`#${prefix}-agy-native-status`);
  if (!select || !status) return;
  const saved = select.dataset.savedModel || "";
  select.innerHTML = agyOfficialModelOptions(probe, saved, select.value);
  select.dataset.ready = String(probe?.status === "ready");
  status.dataset.hostMessage = probe?.status === "ready"
    ? t("task.workspaceDetection.agyModels", {count: probe.model_ids?.length || 0})
    : probe?.error || t(probe?.status === "not_installed" ? "task.workspaceDetection.agyMissing" : "task.workspaceDetection.agyUnknown");
}

export function setCodexWorkspaceCatalog(prefix: string, probe?: WorkspaceProbe<CodexModelOption>): void {
  const select = document.querySelector<HTMLSelectElement>(`#${prefix}-wire-model`);
  const ready = probe?.status === "ready" && probe.auth_status === "logged_in";
  if (select) {
    codexWorkspaceCatalogs.set(select, {
      ready,
      models: ready && Array.isArray(probe.models)
        ? probe.models.filter(model => model.wire_model && model.wire_model !== "default")
        : [],
    });
    select.dataset.workspaceReady = String(ready);
  }
  const status = document.querySelector<HTMLElement>(`#${prefix}-codex-workspace-status`);
  if (!status) return;
  if (ready) {
    const version = (probe.version || "").trim().replace(/^codex-cli\s+/i, "");
    const readyText = t("task.workspaceDetection.codexReady", {version}).trim();
    status.textContent = probe.models_error
      ? `${readyText} · ${t("task.workspaceDetection.codexModelsError", {reason: probe.models_error})}`
      : readyText;
  } else if (probe?.status === "not_installed") {
    status.textContent = t("task.workspaceDetection.codexMissing");
  } else if (probe?.error || probe?.status === "execution_failed" || probe?.status === "unavailable") {
    status.textContent = probe.error
      ? t("task.workspaceDetection.failedReason", {reason: probe.error})
      : t("task.workspaceDetection.failed");
  } else if (probe?.auth_status === "not_logged_in") {
    status.textContent = t("task.workspaceDetection.codexNotLoggedIn");
  } else {
    const reason = typeof probe?.auth_error === "string" ? probe.auth_error.trim() : "";
    status.textContent = reason
      ? t("task.workspaceDetection.codexAuthUnknownReason", {reason})
      : t("task.workspaceDetection.codexUnknown");
  }
}

export function setRuntimeWorkspaceDetection(prefix: string, message: string): void {
  const status = document.querySelector<HTMLElement>(`#${prefix}-workspace-detection`);
  if (!status) return;
  status.textContent = message;
  status.hidden = !message;
  status.closest("form")?.querySelectorAll<HTMLElement>("[data-workspace-detection-result]").forEach(result => {
    result.hidden = Boolean(message);
  });
}

// The Backend list is derived from the stored selection first, then every
// configured Env model, then a Codex account. The shared Agent config form uses
// the same resolver so its fold summaries agree with the picker.
export function runtimeBackendChoices(
  models: Model[],
  accounts: CodexAccount[],
  selection: RuntimeSelection = {},
  agyReady = false,
): string[] {
  return [...new Set([
    ...(selection.backend ? [selection.backend] : []),
    ...models.filter(model => model.source !== "official" && model.source !== "claude_native" && model.backend !== "agy").map(model => model.backend),
    ...(accounts.length ? ["codex"] : []),
    ...(agyReady ? ["agy"] : []),
  ])];
}

// Codex's catalog describes the tier per model (for example "2x speed,
// increased usage"); this is the text when it does not.
const FAST_MODE_SCOPE = "仅对 Codex 生效";
const FAST_MODE_HELP = `更快，但按更高费率计费。${FAST_MODE_SCOPE}。`;

// Fast is a Codex-only tier. The row is rendered on its own so the shared Agent
// config form can place it in the collapsed advanced section while keeping the
// id that syncRuntimeFields toggles.
export function fastModeFieldHTML(prefix: string, checked: boolean, backend: string, className = ""): string {
  const runtimeClass = className ? ` ${className}` : "";
  return `<label id="${prefix}-fast-mode-row" class="security-setting-toggle runtime-picker${runtimeClass}" ${backend === "codex" ? "" : "hidden"}><input name="fast_mode" type="checkbox" ${checked ? "checked" : ""}><span><strong>Fast 模式</strong><small data-fast-mode-help>${FAST_MODE_HELP}</small></span></label>`;
}

export function runtimeFieldsHTML(
  prefix: string,
  models: Model[],
  accounts: CodexAccount[],
  selection: RuntimeSelection = {},
  className = "",
  options: {fastMode?: "inline" | "external"; agyAccounts?: AgyAccount[]; claudeAccounts?: ClaudeAccount[]} = {},
): string {
  const source = selection.model_source === "official"
    ? "official"
    : selection.model_source === "claude_native" ? "claude_native" : "env";
  const backends = runtimeBackendChoices(models, accounts, selection);
  const backend = selection.backend || backends[0] || "";
  const claudeCatalog = claudeOfficialCatalogs.get(prefix);
  const runtimeClass = className ? ` ${className}` : "";
  const envModels = models.filter(model => model.source !== "official" && model.source !== "claude_native" && model.backend === backend);
  const official = backend === "codex" && source === "official";
  const native = backend === "claude" && source === "claude_native";
  const agy = backend === "agy";
  const accountSource = agy ? "agy_native" : official || native ? source : "";
  const codexChoice = savedAccountChoice("official", selection);
  const savedCodexModel = official && codexChoice === workspaceAccount ? selection.wire_model || "" : "";
  const wireModels = codexModelOptions(accounts, codexChoice, savedCodexModel);
  const savedAgyModel = selection.backend === "agy" ? selection.wire_model || "default" : "";
  const existingSelection = Object.keys(selection).length > 0;
  const streamIdleTimeoutMS = Number(selection.stream_idle_timeout_ms || 0) ||
    (existingSelection ? 300000 : 120000);
  const configuredStreamMaxRetries = Number(selection.stream_max_retries || 0);
  const streamMaxRetries = configuredStreamMaxRetries > 0
    ? configuredStreamMaxRetries
    : (existingSelection ? 5 : 2);
  return `<div class="two runtime-picker${runtimeClass}">
    <label>Backend<select name="backend" id="${prefix}-backend" required aria-describedby="${prefix}-backend-error">${backends.map(item => option(item, backendLabel(item), item === backend)).join("")}</select></label>
    <label id="${prefix}-model-source-field">模型使用方式<select name="model_source" id="${prefix}-model-source" ${existingSelection && source === "claude_native" ? 'data-initial-official="true"' : ""} required>${backend === "claude"
      ? `${option("env", "Provider", source === "env")}${option("claude_native", "Official", source === "claude_native")}`
      : backend === "codex"
        ? `${option("env", "Provider", source === "env")}${option("official", "Official", source === "official")}`
        : agy ? option("agy_native", "agy Official", true) : option("env", "Provider", true)}</select></label>
  </div>
  <div class="field-help field-error" id="${prefix}-backend-error" role="alert" hidden></div>
  ${runtimeAccountHTML(prefix, accountSource, accounts, options.agyAccounts || [], options.claudeAccounts || [], selection)}
  <label id="${prefix}-env-model-field" class="runtime-picker${runtimeClass}" ${official || native || agy ? "hidden" : ""}>Provider 模型<select name="model_id" id="${prefix}-model" ${official || native || agy ? "disabled" : "required"}>${envModelOptions(envModels, selection.model_id || "")}</select></label>
  <div id="${prefix}-official-fields" class="two runtime-picker${runtimeClass}" ${official ? "" : "hidden"}>
    <label>官方模型<select name="wire_model" id="${prefix}-wire-model" data-workspace-model="${escapeHTML(savedCodexModel)}" data-workspace-ready="false" ${official && codexChoice !== workspaceAccount ? "required" : "disabled"}>${wireModels.map(model => option(model.wire_model, model.display_name || model.wire_model, model.wire_model === selection.wire_model)).join("")}</select></label>
    <div class="field-help" id="${prefix}-codex-workspace-help" ${codexChoice === workspaceAccount ? "" : "hidden"}><span id="${prefix}-codex-workspace-status" data-workspace-detection-result>${t("task.workspaceDetection.codexUnknown")}</span></div>
  </div>
  <div id="${prefix}-claude-native-fields" class="two runtime-picker${runtimeClass}" ${native ? "" : "hidden"}>
    <label>官方模型<select name="wire_model" id="${prefix}-claude-native-model" ${native && claudeCatalog?.availability === "ready" ? "required" : "disabled"}>${officialModelOptions(claudeCatalog, selection.wire_model || "default")}</select></label>
    <div class="field-help" id="${prefix}-claude-native-help"><span id="${prefix}-claude-native-status" data-workspace-detection-result>${escapeHTML(claudeCatalog?.message || "")}</span> <span>${t("task.workspaceDetection.help")}</span></div>
  </div>
  <div id="${prefix}-agy-native-fields" class="two runtime-picker${runtimeClass}" ${agy ? "" : "hidden"}>
    <label>官方模型<select name="wire_model" id="${prefix}-agy-native-model" data-saved-model="${escapeHTML(savedAgyModel)}" ${savedAgyModel ? "required" : "disabled"}>${agyOfficialModelOptions(undefined, savedAgyModel)}</select></label>
    <div class="field-help" id="${prefix}-agy-native-help"><span id="${prefix}-agy-native-status" data-workspace-detection-result></span> <span id="${prefix}-agy-native-hint">${t("task.workspaceDetection.help")}</span></div>
  </div>
  <div id="${prefix}-codex-stream-settings" class="two runtime-picker${runtimeClass}" ${backend === "codex" ? "" : "hidden"}>
    <label>SSE 无数据超时（秒）<input name="stream_idle_timeout_seconds" type="number" min="30" max="1800" step="1" value="${Math.round(streamIdleTimeoutMS / 1000)}" required></label>
    <label>流中断重试次数<input name="stream_max_retries" type="number" min="1" max="10" step="1" value="${streamMaxRetries}" required></label>
    <div class="field-help" id="${prefix}-codex-stream-official-help" hidden>Codex 官方账号使用 CLI 默认的流超时与重试参数；两项设置仅适用于自定义 Provider。</div>
  </div>
  ${options.fastMode === "external" ? "" : fastModeFieldHTML(prefix, Boolean(selection.fast_mode), backend, className)}`;
}

export function setRuntimeBackends(prefix: string, backends: string[], preserveSelection = false): void {
  const select = document.querySelector<HTMLSelectElement>(`#${prefix}-backend`);
  if (!select) return;
  const previous = select.value;
  const unavailable = preserveSelection && previous && !backends.includes(previous);
  if (unavailable) backends = [...backends, previous];
  select.dataset.unavailableBackend = unavailable ? previous : "";
  select.innerHTML = backends.length
    ? backends.map(item => option(item, backendLabel(item), item === previous)).join("")
    : '<option value="">该 Workspace 无可用的 Backend（请先检测）</option>';
  select.value = backends.includes(previous) ? previous : (backends[0] || "");
  syncRuntimeBackendError(select);
}

function syncRuntimeBackendError(select: HTMLSelectElement): void {
  const unavailable = select.value && select.value === select.dataset.unavailableBackend;
  const message = unavailable
    ? t(select.options.length === 1 ? "task.backend.noAlternative" : "task.backend.unavailable")
    : "";
  select.setCustomValidity(message);
  if (message) select.setAttribute("aria-invalid", "true");
  else select.removeAttribute("aria-invalid");
  const error = document.getElementById(`${select.id}-error`);
  if (error) {
    error.textContent = message;
    error.hidden = !message;
  }
}

export function syncRuntimeFields(prefix: string, models: Model[], accounts: CodexAccount[], preferModelDefault = true): void {
  const backend = document.querySelector<HTMLSelectElement>(`#${prefix}-backend`)?.value || "";
  const sourceField = document.querySelector<HTMLElement>(`#${prefix}-model-source-field`);
  const sourceSelect = document.querySelector<HTMLSelectElement>(`#${prefix}-model-source`);
  const envField = document.querySelector<HTMLElement>(`#${prefix}-env-model-field`);
  const modelSelect = document.querySelector<HTMLSelectElement>(`#${prefix}-model`);
  const officialFields = document.querySelector<HTMLElement>(`#${prefix}-official-fields`);
  const accountSelect = document.querySelector<HTMLSelectElement>(`#${prefix}-account`);
  const wireSelect = document.querySelector<HTMLSelectElement>(`#${prefix}-wire-model`);
  const nativeFields = document.querySelector<HTMLElement>(`#${prefix}-claude-native-fields`);
  const nativeSelect = document.querySelector<HTMLSelectElement>(`#${prefix}-claude-native-model`);
  const agyFields = document.querySelector<HTMLElement>(`#${prefix}-agy-native-fields`);
  const agySelect = document.querySelector<HTMLSelectElement>(`#${prefix}-agy-native-model`);
  const streamSettings = document.querySelector<HTMLElement>(`#${prefix}-codex-stream-settings`);
  const streamOfficialHelp = document.querySelector<HTMLElement>(`#${prefix}-codex-stream-official-help`);
  const fastModeRow = document.querySelector<HTMLElement>(`#${prefix}-fast-mode-row`);
  const fastModeFold = document.querySelector<HTMLElement>(`#${prefix}-fast-fold`);
  if (!sourceField || !sourceSelect || !envField || !modelSelect || !officialFields || !accountSelect || !wireSelect || !nativeFields || !nativeSelect) return;

  const supportsOfficial = backend === "codex";
  const supportsNative = backend === "claude";
  const agy = backend === "agy";
  const expectedSourceValues = supportsOfficial ? "env,official" : supportsNative ? "env,claude_native" : agy ? "agy_native" : "env";
  const currentSourceValues = [...sourceSelect.options].map(item => item.value).join(",");
  const desiredOptions = supportsOfficial
    ? `${option("env", "Provider", sourceSelect.value === "env")}${option("official", "Official", sourceSelect.value === "official")}`
    : supportsNative
      ? `${option("env", "Provider", sourceSelect.value === "env")}${option("claude_native", "Official", sourceSelect.value === "claude_native")}`
      : agy ? option("agy_native", "agy Official", true) : option("env", "Provider", true);
  if (currentSourceValues !== expectedSourceValues) {
    const current = sourceSelect.value;
    sourceSelect.innerHTML = desiredOptions;
    if (!agy) restoreSourceValue(sourceSelect, current, supportsOfficial, supportsNative);
  }
  sourceField.hidden = !supportsOfficial && !supportsNative && !agy;
  sourceSelect.disabled = sourceField.hidden;
  if (!supportsOfficial && sourceSelect.value === "official") sourceSelect.value = "env";
  if (!supportsNative && sourceSelect.value === "claude_native") sourceSelect.value = "env";
  const nativeOption = sourceSelect.querySelector<HTMLOptionElement>('option[value="claude_native"]');
  if (nativeOption) {
    const availability = claudeOfficialCatalogs.get(prefix)?.availability || "unknown";
    nativeOption.textContent = CLAUDE_OFFICIAL_LABELS[availability];
  }
  const official = supportsOfficial && sourceSelect.value === "official";
  const native = supportsNative && sourceSelect.value === "claude_native";

  if (streamSettings) {
    streamSettings.hidden = !supportsOfficial;
    streamSettings.querySelectorAll<HTMLInputElement>("input").forEach(input => { input.disabled = !supportsOfficial || official; });
    if (streamOfficialHelp) streamOfficialHelp.hidden = !official;
  }
  // Fast follows the Backend the same way. It stays enabled while hidden rather
  // than disabled: a disabled checkbox drops out of the form, so saving an edit
  // made while another Backend is selected would clear a stored tier.
  envField.hidden = official || native || agy;
  modelSelect.disabled = envField.hidden;
  modelSelect.required = !envField.hidden;
  const accountSource = agy ? "agy_native" : official || native ? sourceSelect.value : "";
  const accountField = document.querySelector<HTMLElement>(`#${prefix}-account-field`)!;
  if (accountSelect.dataset.source !== accountSource) {
    const previous = document.querySelector<HTMLTemplateElement>(`#${prefix}-account-options-${accountSelect.dataset.source}`);
    if (previous) previous.dataset.choice = accountSelect.value;
    const catalog = document.querySelector<HTMLTemplateElement>(`#${prefix}-account-options-${accountSource}`);
    accountSelect.innerHTML = catalog?.innerHTML || "";
    if (catalog?.dataset.choice) accountSelect.value = catalog.dataset.choice;
    accountSelect.dataset.source = accountSource;
  }
  accountField.hidden = !accountSource;
  accountSelect.disabled = !accountSource;
  accountSelect.required = !accountSelect.disabled;
  const accountUnavailable = accountSelect.value === unavailableAccount;
  const accountHelp = document.querySelector<HTMLElement>(`#${prefix}-account-help`);
  if (accountHelp) accountHelp.textContent = runtimeAccountHelp(accountUnavailable);
  const codexCatalog = codexWorkspaceCatalogs.get(wireSelect);
  const codexWorkspaceUnready = official && !accountUnavailable && accountSelect.value === workspaceAccount && !codexCatalog?.ready;
  officialFields.hidden = !official || accountUnavailable;
  wireSelect.disabled = officialFields.hidden || codexWorkspaceUnready;
  wireSelect.required = !wireSelect.disabled;
  wireSelect.dataset.workspaceReady = String(Boolean(codexCatalog?.ready));
  const codexWorkspaceHelp = document.querySelector<HTMLElement>(`#${prefix}-codex-workspace-help`);
  if (codexWorkspaceHelp) codexWorkspaceHelp.hidden = accountSelect.value !== workspaceAccount;
  nativeFields.hidden = !native || accountUnavailable;
  syncClaudeOfficialFields(prefix);
  const claudeCatalog = claudeOfficialCatalogs.get(prefix);
  if (agyFields && agySelect) {
    agyFields.hidden = !agy || accountUnavailable;
    const status = document.querySelector<HTMLElement>(`#${prefix}-agy-native-status`);
    const hint = document.querySelector<HTMLElement>(`#${prefix}-agy-native-hint`);
    const managed = accountSelect.value.startsWith(managedAccountPrefix);
    const ready = agySelect.dataset.ready === "true";
    const saved = agySelect.dataset.savedModel || "";
    if (!ready && managed) {
      const selected = agySelect.value || saved || "default";
      agySelect.innerHTML = option("default", t("agyAccounts.cliModel"), selected === "default") +
        (saved && saved !== "default" ? option(saved, saved, selected === saved) : "");
    } else if (!ready) {
      agySelect.innerHTML = agyOfficialModelOptions(undefined, saved);
    }
    if (status) status.textContent = !ready && managed ? t("agyAccounts.managedModel") : status.dataset.hostMessage || "";
    if (hint) hint.hidden = managed;
    agySelect.disabled = agyFields.hidden || !(ready || agySelect.dataset.savedModel || managed);
    agySelect.required = !agySelect.disabled;
  }

  let selectedCodexModel: CodexModelOption | undefined;
  if (official && !accountUnavailable) {
    const savedWorkspaceModel = wireSelect.dataset.workspaceModel || "";
    const previousWire = wireSelect.value || (accountSelect.value === workspaceAccount ? savedWorkspaceModel : "");
    const available = codexModelOptions(accounts, accountSelect.value, savedWorkspaceModel, codexCatalog);
    wireSelect.innerHTML = available.length
      ? available.map(model => option(model.wire_model, model.display_name || model.wire_model, model.wire_model === previousWire)).join("")
      : accountSelect.value === workspaceAccount
        ? ""
        : '<option value="">该账号暂无可用模型，请先刷新账号</option>';
    if (!available.some(model => model.wire_model === previousWire)) wireSelect.value = available[0]?.wire_model || "";
    selectedCodexModel = available.find(model => model.wire_model === wireSelect.value);
  } else if (!native && !official && !agy) {
    const previousModel = modelSelect.value;
    const available = models.filter(model => model.source !== "official" && model.source !== "claude_native" && model.backend === backend);
    modelSelect.innerHTML = available.length
      ? envModelOptions(available, previousModel)
      : `<option value="">${backend ? "该 Backend 下暂无 Provider 模型" : "请先选择 Backend"}</option>`;
    if (!available.some(model => model.id === previousModel)) modelSelect.value = available[0]?.id || "";
  }

  // Fast is a per-model Codex tier: hide and disable it for an Official model
  // whose catalog lists service tiers without priority. Disabled keeps the
  // checked state for a later model that has it, but submits no fast_mode.
  const fast = codexFastTier(official && !accountUnavailable ? selectedCodexModel : undefined);
  const fastVisible = supportsOfficial && fast.supported;
  if (fastModeRow) {
    fastModeRow.hidden = !fastVisible;
    const fastInput = fastModeRow.querySelector<HTMLInputElement>('input[name="fast_mode"]');
    if (fastInput) fastInput.disabled = supportsOfficial && !fast.supported;
    const fastHelp = fastModeRow.querySelector<HTMLElement>("[data-fast-mode-help]");
    if (fastHelp) fastHelp.textContent = fast.description ? `${fast.description}（${FAST_MODE_SCOPE}）` : FAST_MODE_HELP;
  }
  if (fastModeFold) fastModeFold.hidden = !fastVisible;

  const effort = document.querySelector<HTMLSelectElement>(`#${prefix}-effort`);
  if (!effort) return;
  const effortField = effort.closest("label");
  if (effortField) effortField.hidden = agy;
  effort.disabled = agy;
  effort.required = !agy;
  if (agy) return;
  const previousEffort = effort.value;
  const selectedClaudeModel = native ? claudeCatalog?.models.find(model => model.wire_model === nativeSelect.value) : undefined;
  const selectedModel = official || native ? undefined : models.find(model => model.id === modelSelect.value);
  const effortLevels = reasoningEffortLevels({
    backend, source: sourceSelect.value, codexModel: selectedCodexModel, claudeModel: selectedClaudeModel, model: selectedModel,
  });
  const savedEffort = effort.dataset.savedEffort || "";
  effort.dataset.effortLevels = JSON.stringify(effortLevels);
  effort.innerHTML = effortOptionsHTML(effortLevels, savedEffort, previousEffort);
  const choices = savedEffort && !effortLevels.includes(savedEffort) ? [...effortLevels, savedEffort] : effortLevels;
  const modelDefault = official ? selectedCodexModel?.default_reasoning_effort : selectedModel?.default_reasoning_effort;
  // Once someone picks an effort explicitly, changing the model must not
  // silently replace that choice with the model default.
  const preferDefault = preferModelDefault && effort.dataset.userChosen !== "true";
  effort.value = resolveReasoningEffort(choices, previousEffort, modelDefault || "", preferDefault);
}

function restoreSourceValue(
  select: HTMLSelectElement,
  previous: string,
  supportsOfficial: boolean,
  supportsNative: boolean,
): void {
  if (previous === "official" && supportsOfficial) {
    select.value = "official";
  } else if (previous === "claude_native" && supportsNative) {
    select.value = "claude_native";
  } else {
    select.value = "env";
  }
}

export function setClaudeOfficialCatalog(prefix: string, catalog: ClaudeOfficialCatalog): void {
  claudeOfficialCatalogs.set(prefix, catalog);
  syncClaudeOfficialFields(prefix);
}

function syncClaudeOfficialFields(prefix: string): void {
  const sourceSelect = document.querySelector<HTMLSelectElement>(`#${prefix}-model-source`);
  const catalog = claudeOfficialCatalogs.get(prefix);
  if (!sourceSelect) return;
  const account = document.querySelector<HTMLSelectElement>(`#${prefix}-account`);
  const managed = account?.dataset.source === "claude_native" && account.value.startsWith(managedAccountPrefix);
  const ready = managed || catalog?.availability === "ready";
  const officialOption = sourceSelect.querySelector<HTMLOptionElement>('option[value="claude_native"]');
  const status = document.querySelector<HTMLElement>(`#${prefix}-claude-native-status`);
  const modelSelect = document.querySelector<HTMLSelectElement>(`#${prefix}-claude-native-model`);
  if (officialOption) {
    const managedOption = document.querySelector<HTMLTemplateElement>(`#${prefix}-account-options-claude_native`)?.content.querySelector('option[value^="managed:"]:not(:disabled)');
    officialOption.textContent = CLAUDE_OFFICIAL_LABELS[managedOption ? "ready" : catalog?.availability || "unknown"];
  }
  if (status) status.textContent = managed ? "" : catalog?.message || "";
  const help = status?.nextElementSibling as HTMLElement | null;
  if (help) help.hidden = Boolean(managed);
  if (modelSelect) {
    const previous = modelSelect.value || "default";
    const preserveUnavailable = sourceSelect.dataset.initialOfficial === "true" && !ready;
    modelSelect.innerHTML = managed && catalog?.availability !== "ready"
      ? [...new Set(["default", "sonnet", "opus", "haiku", previous])]
          .map(value => option(value, value === "default" ? "Claude 默认模型" : value, value === previous)).join("")
      : officialModelOptions(catalog, previous);
    modelSelect.disabled = sourceSelect.value !== "claude_native" || account?.value === unavailableAccount || (!ready && !preserveUnavailable);
    modelSelect.required = !modelSelect.disabled && Boolean(ready);
    modelSelect.dataset.ready = String(Boolean(ready));
  }
}

export function bindRuntimeFields(
  prefix: string,
  models: Model[],
  accounts: CodexAccount[],
  onBackendChange?: () => void,
  preserveInitialEffort = false,
): void {
  // A dialog that owns its effort value (Create Task starts at high, an Agent
  // starts from its stored tier) must not let a new model default replace it.
  const preferModelDefaultOnChange = !preserveInitialEffort;
  // A stored tier the model does not declare is offered only for the stored
  // runtime. Once the owner picks another Backend, source, account or model,
  // the effort follows the new model's list.
  const forgetSavedEffort = () => {
    const effort = document.querySelector<HTMLSelectElement>(`#${prefix}-effort`);
    if (effort) delete effort.dataset.savedEffort;
  };
  const backend = document.querySelector<HTMLSelectElement>(`#${prefix}-backend`);
  backend?.addEventListener("change", () => {
    forgetSavedEffort();
    syncRuntimeBackendError(backend);
    syncRuntimeFields(prefix, models, accounts, preferModelDefaultOnChange);
    onBackendChange?.();
  });
  const source = document.querySelector<HTMLSelectElement>(`#${prefix}-model-source`);
  source?.addEventListener("change", () => {
    delete source.dataset.initialOfficial;
    forgetSavedEffort();
    syncRuntimeFields(prefix, models, accounts, preferModelDefaultOnChange);
  });
  for (const suffix of ["model", "account", "wire-model", "claude-native-model"]) {
    document.querySelector(`#${prefix}-${suffix}`)?.addEventListener("change", () => {
      forgetSavedEffort();
      syncRuntimeFields(prefix, models, accounts, preferModelDefaultOnChange);
    });
  }
  document.querySelector(`#${prefix}-effort`)?.addEventListener("change", event => {
    (event.currentTarget as HTMLSelectElement).dataset.userChosen = "true";
  });
  syncRuntimeFields(prefix, models, accounts, !preserveInitialEffort);
}
