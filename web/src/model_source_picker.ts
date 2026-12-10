import {currentLocale, tr} from "./i18n.js";
import type {AgyAccount, ClaudeAccount, ClaudeModelOption, CodexAccount, Model, Workspace, WorkspaceProbe} from "./types.js";

// This module is lazy-loaded on the pet/channel surfaces. The Chinese copy
// stays here so the first-screen catalog does not grow for two secondary pages;
// tr() supplies the English pairing from i18n.ts, so there is one catalog
// rather than a second hardcoded translation table in this module.
const modelSourceCopy = {
  label: "模型来源", model: "模型 / 账号",
  provider: "Provider 模型", official: "Codex 官方账号", claudeNative: "Claude native", agyNative: "Antigravity CLI",
  unavailable: "暂不可用", auto: "自动选择可用模型",
  noProvider: "没有可用的 Provider 模型", noAccount: "未配置 Codex 官方账号",
  noCredential: "尚未登录（未配置凭据）", accountStatus: "账号状态：{status}",
  accountMissing: "所选 Codex 账号已不存在", noAccountModels: "账号暂无可用模型，请先刷新账号",
  modelNotInCatalog: "当前配置已不在可选列表中", savedUnavailable: "当前配置不可用：{reason}",
  noCLI: "当前 Workspace 未检测到 Claude Code CLI",
  notLoggedIn: "尚未登录 Claude Code，请先执行 claude auth login",
  authUnknown: "尚未完成 Claude Code 登录状态检测",
  authUnknownWithReason: "登录状态检测失败（{reason}）", noModels: "未能获取官方模型列表",
  modelsReady: "已检测到 {count} 个官方模型", modelsErrorWithReason: "未能获取官方模型列表（{reason}）",
  helpProvider: "使用 Provider 的凭据与 Env Group。",
  helpOfficial: "使用所选 Codex 官方账号的额度；账号与模型必须同时可用。",
  helpClaudeNative: "使用当前 Workspace 的 Claude Code 登录，不读取也不保存凭据。",
  helpClaudeManaged: "使用所选 Claude 官方账号的额度；凭据由 AHA 保管，只在运行时写入 Workspace。",
  claudeWorkspaceLogin: "Workspace 登录", claudeAccountMissing: "所选 Claude 账号已不存在",
  claudeDefaultModel: "Claude 默认模型", noClaudeAccount: "也没有可用的 Claude 官方账号",
  noSelectable: "没有可选的模型或账号",
  claudeAccountsUnloaded: "暂时读不到 Claude 账号列表，保存会保留当前账号；刷新后可重新选择",
} as const;

// agy copy is only used in these lazy-loaded settings.
const agyCopy = {
  notDetected: ["当前 Workspace 未检测到 agy，请先刷新 Workspace 状态", "agy has not been detected. Refresh the Workspace status."],
  notInstalled: ["当前 Workspace 主机未安装 agy，或检测找不到该命令", "agy is not installed or could not be found on this Workspace host."],
  noModels: ["当前 Workspace 未检测到 agy 模型列表，请刷新 Workspace 状态", "No agy model list was detected. Refresh the Workspace status."],
  current: ["CLI 当前模型", "Current CLI model"],
  help: ["使用当前 Workspace 主机上的 Antigravity CLI 登录。", "Uses the Antigravity CLI login on this Workspace host."],
  helpManaged: ["使用所选 Antigravity 账号的登录；凭据由 AHA 保管。", "Uses the selected Antigravity account login; AHA stores the credential."],
  accountMissing: ["所选 Antigravity 账号已不存在", "The selected Antigravity account no longer exists"],
  accountsUnloaded: ["暂时读不到 Antigravity 账号列表，保存会保留当前账号；刷新后可重新选择", "The Antigravity account list could not be loaded. Saving keeps the current account; refresh to choose again."],
} as const;

function agyText(key: keyof typeof agyCopy): string {
  return agyCopy[key][currentLocale() === "en-US" ? 1 : 0];
}

type CopyKey = keyof typeof modelSourceCopy;

function modelSourceText(key: CopyKey, values: Record<string, string> = {}): string {
  return tr(modelSourceCopy[key])
    .replace(/\{(\w+)\}/g, (_, name: string) => String(values[name] ?? `{${name}}`));
}

// One source-first picker for channel settings and pet settings. Both surfaces
// must agree on what is selectable, why an entry is disabled, and what the
// persisted selection means, so the catalog/selection logic lives here only.
export type ModelSource = "provider" | "official" | "claude_native" | "agy_native";

export type ClaudeOfficialAvailability = "ready" | "loading" | "not_logged_in" | "unknown" | "unavailable";

export type ClaudeOfficialCatalog = {
  availability: ClaudeOfficialAvailability;
  models: ClaudeModelOption[];
  message?: string;
};

export type SourceModelLike = Pick<Model, "id" | "display_name" | "provider_name" | "source" | "wire_model" | "codex_account_id" | "backend">;

export type ModelSourceSelection = {
  source?: string;
  modelID?: string;
  wireModel?: string;
  accountID?: string;
};

export type SourceModelEntry = {
  // provider: catalog model ID; official/native: wire model.
  value: string;
  label: string;
  accountID: string;
  disabled: boolean;
  reason: string;
  // Optional <optgroup> label; consecutive entries with the same group share one.
  group?: string;
  // The saved selection is kept as-is because it could not be checked (the
  // Claude account list failed to load), not because it is unavailable.
  kept?: boolean;
};

export type SourceModelOption = {
  source: ModelSource;
  label: string;
  disabled: boolean;
  reason: string;
  entries: SourceModelEntry[];
};

export function normalizeModelSource(value: unknown): ModelSource {
  const text = String(value ?? "").trim().toLowerCase();
  if (text === "official" || text === "codex_official") return "official";
  if (text === "claude_native" || text === "agy_native") return text;
  return "provider";
}

function escapeHTML(value: unknown): string {
  return String(value ?? "")
    .replaceAll("&", "&amp;")
    .replaceAll("<", "&lt;")
    .replaceAll(">", "&gt;")
    .replaceAll('"', "&quot;")
    .replaceAll("'", "&#039;");
}

function option(value: string, label: string, selected: boolean, disabled = false, dataset: Record<string, string> = {}): string {
  const attrs = Object.entries(dataset)
    .filter(([, item]) => item !== "")
    .map(([key, item]) => ` data-${key}="${escapeHTML(item)}"`)
    .join("");
  return `<option value="${escapeHTML(value)}"${attrs} ${selected ? "selected" : ""} ${disabled ? "disabled" : ""}>${escapeHTML(label)}</option>`;
}

export function claudeCatalogFromWorkspace(workspace?: Workspace): ClaudeOfficialCatalog {
  const probe = (workspace?.capabilities || {}).claude as {
    status?: string;
    auth_status?: string;
    models?: ClaudeModelOption[];
    models_error?: string;
    auth_error?: string;
  } | undefined;
  if (!probe || probe.status !== "ready") {
    return {availability: "unavailable", models: [], message: modelSourceText("noCLI")};
  }
  if (probe.auth_status === "not_logged_in") {
    return {availability: "not_logged_in", models: [], message: modelSourceText("notLoggedIn")};
  }
  if (probe.auth_status !== "logged_in") {
    const reason = typeof probe.auth_error === "string" ? probe.auth_error.trim() : "";
    return {
      availability: "unknown",
      models: [],
      message: reason ? modelSourceText("authUnknownWithReason", {reason}) : modelSourceText("authUnknown"),
    };
  }
  const models = Array.isArray(probe.models) ? probe.models : [];
  if (models.length > 0) {
    return {availability: "ready", models, message: modelSourceText("modelsReady", {count: String(models.length)})};
  }
  return {
    availability: "unavailable",
    models: [],
    message: probe.models_error ? modelSourceText("modelsErrorWithReason", {reason: probe.models_error}) : modelSourceText("noModels"),
  };
}

function providerModels(models: SourceModelLike[]): SourceModelLike[] {
  return models.filter(model => {
    const source = String(model.source || "provider");
    return source === "provider";
  });
}

function providerEntries(models: SourceModelLike[], saved: ModelSourceSelection): SourceModelEntry[] {
  const entries = providerModels(models).map(model => ({
    value: model.id,
    label: [model.provider_name, model.display_name].filter(Boolean).join(" · ") || model.id,
    accountID: "",
    disabled: false,
    reason: "",
  })).sort((left, right) => left.label.localeCompare(right.label));
  // Only a saved Provider selection names a catalog model here. Other sources
  // also carry a model ID (the derived official/native row), which must not
  // turn into a disabled ghost entry in the Provider list.
  const savedID = normalizeModelSource(saved.source) === "provider" ? String(saved.modelID || "") : "";
  if (savedID !== "" && !entries.some(entry => entry.value === savedID)) {
    entries.unshift({
      value: savedID, label: savedID, accountID: "",
      disabled: true, reason: modelSourceText("modelNotInCatalog"),
    });
  }
  return entries;
}

function officialEntries(accounts: CodexAccount[], saved: ModelSourceSelection): {entries: SourceModelEntry[]; reason: string} {
  if (accounts.length === 0) {
    return {entries: [], reason: modelSourceText("noAccount")};
  }
  const entries: SourceModelEntry[] = [];
  for (const account of accounts) {
    let reason = "";
    if (!account.credential_configured) {
      reason = modelSourceText("noCredential");
    } else if (account.status !== "ready") {
      reason = modelSourceText("accountStatus", {status: account.status || "unknown"});
    }
    const options = account.available_models || [];
    if (options.length === 0) {
      entries.push({
        value: "", label: account.label || account.id, accountID: account.id,
        disabled: true,
        reason: reason || modelSourceText("noAccountModels"),
      });
      continue;
    }
    for (const model of options) {
      entries.push({
        value: model.wire_model,
        label: `${account.label || account.id} · ${model.display_name || model.wire_model}`,
        accountID: account.id,
        disabled: Boolean(reason),
        reason,
      });
    }
  }
  // Only a saved official selection is kept as a disabled "current" entry.
  // Another source's wire model or account (Claude native, agy) is not a Codex
  // selection and must not appear here.
  const savedOfficial = normalizeModelSource(saved.source) === "official";
  const savedWire = savedOfficial ? String(saved.wireModel || "") : "";
  const savedAccount = savedOfficial ? String(saved.accountID || "") : "";
  const hasSaved = savedWire !== "" && entries.some(entry => entry.value === savedWire && (!savedAccount || entry.accountID === savedAccount));
  if ((savedWire !== "" || savedAccount !== "") && !hasSaved) {
    const account = accounts.find(item => item.id === savedAccount);
    const reason = !account
      ? modelSourceText("accountMissing")
      : !account.credential_configured
        ? modelSourceText("noCredential")
        : account.status !== "ready"
          ? modelSourceText("accountStatus", {status: account.status || "unknown"})
          : modelSourceText("modelNotInCatalog");
    entries.unshift({
      value: savedWire, label: `${account?.label || savedAccount || modelSourceText("official")} · ${savedWire}`,
      accountID: savedAccount, disabled: true, reason,
    });
  }
  return {entries, reason: ""};
}

// Claude Code aliases offered for a managed account when the Workspace probe has
// no model list of its own (the same fallback the Task Agent runtime picker uses).
const managedClaudeAliases = ["default", "sonnet", "opus", "haiku"];

function claudeAccountName(account: ClaudeAccount): string {
  return account.email && account.label !== account.email ? `${account.label} · ${account.email}` : account.label || account.id;
}

function claudeAccountReason(account: ClaudeAccount): string {
  if (account.status === "deleted") return modelSourceText("claudeAccountMissing");
  if (!account.credential_configured) return modelSourceText("noCredential");
  if (account.status !== "ready") return modelSourceText("accountStatus", {status: account.status || "unknown"});
  return "";
}

// nativeEntries lists Claude native choices. Without managed accounts (channel
// settings) it is the Workspace login's model list only. With managed accounts
// (pet settings) the Workspace login and every account are separate groups, so
// an unavailable Workspace login still shows its reason while ready accounts
// stay selectable.
function nativeEntries(
  catalog: ClaudeOfficialCatalog | undefined, saved: ModelSourceSelection, claudeAccounts?: ClaudeAccount[],
): {entries: SourceModelEntry[]; reason: string} {
  const source = catalog || {availability: "unavailable" as const, models: []};
  const workspaceReady = source.availability === "ready" && source.models.length > 0;
  const workspaceReason = workspaceReady ? "" : (source.message || modelSourceText("noModels"));
  const managed = Array.isArray(claudeAccounts);
  const workspaceGroup = managed ? modelSourceText("claudeWorkspaceLogin") : undefined;
  const entries: SourceModelEntry[] = workspaceReady
    ? source.models.map(model => ({
      value: model.wire_model,
      label: workspaceGroup ? `${workspaceGroup} · ${model.display_name || model.wire_model}` : model.display_name || model.wire_model,
      accountID: "", disabled: false, reason: "", group: workspaceGroup,
    }))
    : [];
  if (managed && !workspaceReady) {
    entries.push({
      value: "", label: modelSourceText("claudeWorkspaceLogin"), accountID: "",
      disabled: true, reason: workspaceReason, group: workspaceGroup,
    });
  }
  const managedModels: ClaudeModelOption[] = workspaceReady
    ? source.models
    : managedClaudeAliases.map(alias => ({wire_model: alias, display_name: alias === "default" ? modelSourceText("claudeDefaultModel") : alias}));
  for (const account of claudeAccounts || []) {
    if (account.status === "deleted") continue;
    const name = claudeAccountName(account);
    const reason = claudeAccountReason(account);
    if (reason) {
      entries.push({value: "", label: name, accountID: account.id, disabled: true, reason, group: name});
      continue;
    }
    for (const model of managedModels) {
      entries.push({
        value: model.wire_model, label: `${name} · ${model.display_name || model.wire_model}`,
        accountID: account.id, disabled: false, reason: "", group: name,
      });
    }
  }
  // A saved Claude native selection that is no longer offered stays visible
  // (and selected) with its reason. Nothing else becomes an entry: another
  // source's wire model must never create a ghost Claude option.
  //
  // The saved account is kept even without an account list. A failed account
  // request is not "the account is gone" and not "switch to the Workspace
  // login": the entry stays selected with the same (wire, account), so saving
  // unrelated settings sends the stored account back unchanged.
  const savedWire = normalizeModelSource(saved.source) === "claude_native" ? String(saved.wireModel || "") : "";
  const savedAccount = savedWire !== "" ? String(saved.accountID || "") : "";
  if (savedWire !== "" && !entries.some(entry => entry.value === savedWire && entry.accountID === savedAccount)) {
    const account = (claudeAccounts || []).find(item => item.id === savedAccount);
    const unloaded = savedAccount !== "" && !managed;
    const reason = savedAccount === ""
      ? workspaceReason || modelSourceText("modelNotInCatalog")
      : unloaded ? modelSourceText("claudeAccountsUnloaded")
        : !account ? modelSourceText("claudeAccountMissing") : claudeAccountReason(account) || modelSourceText("modelNotInCatalog");
    const owner = savedAccount === "" ? workspaceGroup : account ? claudeAccountName(account) : savedAccount;
    entries.unshift({
      value: savedWire, label: owner ? `${owner} · ${savedWire}` : savedWire, accountID: savedAccount,
      disabled: true, reason, group: undefined, kept: unloaded,
    });
  }
  let reason = "";
  if (!entries.some(entry => !entry.disabled)) {
    reason = workspaceReason || modelSourceText("noSelectable");
    if (managed && workspaceReason) reason = `${workspaceReason}；${modelSourceText("noClaudeAccount")}`;
  }
  return {entries, reason};
}

function agyAccountName(account: AgyAccount): string {
  return account.email && account.label !== account.email ? `${account.label} · ${account.email}` : account.label || account.email || account.id;
}

function agyModelLabel(value: string, current: string | undefined, owner?: string): string {
  const model = value === "default" ? [agyText("current"), current].filter(Boolean).join(" · ") : value;
  return owner ? `${owner} · ${model}` : model;
}

// agyEntries lists the Workspace login and, when the account list is loaded,
// every managed Antigravity account. The model catalog still comes from the
// target Workspace probe: every account offers the same detected models.
function agyEntries(probe: WorkspaceProbe | undefined, saved: ModelSourceSelection, accounts?: AgyAccount[]): {entries: SourceModelEntry[]; reason: string} {
  const modelIDs = probe?.status === "ready" && Array.isArray(probe.model_ids) ? probe.model_ids.filter(Boolean) : [];
  let reason = "";
  if (!probe?.status) reason = agyText("notDetected");
  else if (probe.status === "not_installed") reason = agyText("notInstalled");
  else if (modelIDs.length === 0) reason = probe.error || agyText("noModels");
  const current = probe?.current_model_id;
  const values = modelIDs.length === 0 ? [] : [...new Set(["default", ...modelIDs])];
  const managed = Array.isArray(accounts);
  const workspaceGroup = managed ? modelSourceText("claudeWorkspaceLogin") : undefined;
  const entries: SourceModelEntry[] = [];
  if (values.length > 0) {
    for (const value of values) {
      entries.push({
        value, label: agyModelLabel(value, current, workspaceGroup), accountID: "",
        disabled: false, reason: "", group: workspaceGroup,
      });
    }
  } else if (managed) {
    // Keep the Workspace login visible with its reason; account rows still
    // need a detected model catalog before they can offer a choice.
    entries.push({
      value: "", label: workspaceGroup!, accountID: "",
      disabled: true, reason: reason || agyText("noModels"), group: workspaceGroup,
    });
  }
  if (values.length > 0 && managed) {
    for (const account of accounts!) {
      const name = agyAccountName(account);
      if (!account.credential_configured) {
        entries.push({
          value: "", label: name, accountID: account.id,
          disabled: true, reason: modelSourceText("noCredential"), group: name,
        });
        continue;
      }
      for (const value of values) {
        entries.push({
          value, label: agyModelLabel(value, current, name), accountID: account.id,
          disabled: false, reason: "", group: name,
        });
      }
    }
  }
  // A saved selection that is no longer offered stays visible (and selected)
  // with its reason. An unloaded account list is not "the account is gone":
  // the entry keeps the stored account so saving unrelated settings preserves
  // it.
  const savedWire = saved.source === "agy_native" ? String(saved.wireModel || "default") : "";
  const savedAccount = savedWire !== "" ? String(saved.accountID || "") : "";
  if (savedWire !== "" && !entries.some(entry => entry.value === savedWire && entry.accountID === savedAccount)) {
    const account = (accounts || []).find(item => item.id === savedAccount);
    const unloaded = savedAccount !== "" && !managed;
    const savedReason = savedAccount === ""
      ? reason || modelSourceText("modelNotInCatalog")
      : unloaded ? agyText("accountsUnloaded")
        : !account ? agyText("accountMissing")
          : !account.credential_configured ? modelSourceText("noCredential")
            : modelSourceText("modelNotInCatalog");
    const owner = savedAccount === "" ? workspaceGroup : account ? agyAccountName(account) : savedAccount;
    entries.unshift({
      value: savedWire, label: agyModelLabel(savedWire, current, owner), accountID: savedAccount,
      disabled: true, reason: savedReason, group: undefined, kept: unloaded,
    });
  }
  let sourceReason = "";
  if (!entries.some(entry => !entry.disabled)) {
    sourceReason = reason || modelSourceText("noSelectable");
  }
  return {entries, reason: sourceReason};
}

export function petAgyProbe(workspaces: Workspace[], selected?: Workspace): WorkspaceProbe | undefined {
  const localNative = (item: Workspace) => !item.read_only && !item.channel_retired &&
    item.transport === "native" && (!item.locality || item.locality === "local");
  if (!selected || !localNative(selected) || selected.capabilities?.agy) {
    return selected?.capabilities?.agy;
  }
  return workspaces.find(item => localNative(item) && item.capabilities?.agy)?.capabilities?.agy;
}

export function runtimeWorkspaceOptionsHTML(workspaces: Workspace[], projectID: string, selectedID: string): string {
  const eligible = workspaces.filter(item => item.project_id === projectID && !item.read_only && !item.channel_retired);
  if (!eligible.some(item => item.id === selectedID) && selectedID) {
    return option(selectedID, tr("当前工作区"), true) +
      eligible.map(item => option(item.id, `${item.name} · ${item.transport}`, false)).join("");
  }
  return eligible.map(item => option(item.id, `${item.name} · ${item.transport}`, item.id === selectedID)).join("");
}

function workspaceBackendReason(workspace: Workspace | undefined, backend: string): string {
  const probe = workspace?.capabilities?.[backend] as WorkspaceProbe | undefined;
  return ["not_installed", "execution_failed", "unavailable"].includes(probe?.status || "")
    ? `${backend} · ${tr("当前 Workspace 的 CLI 不可用")}`
    : "";
}

// buildModelSourceOptions always returns all sources. Availability is
// data, not a filter: an unavailable saved source stays visible (and selected)
// with a written reason instead of silently becoming Provider.
export function buildModelSourceOptions(
  models: SourceModelLike[],
  accounts: CodexAccount[],
  claudeCatalog: ClaudeOfficialCatalog | undefined,
  selection: ModelSourceSelection = {},
  options: {allowAuto?: boolean; agyProbe?: WorkspaceProbe; workspace?: Workspace; claudeAccounts?: ClaudeAccount[]; agyAccounts?: AgyAccount[]} = {},
): SourceModelOption[] {
  const savedSource = normalizeModelSource(selection.source);
  const providers = providerEntries(models, selection);
  for (const entry of providers) {
    const model = models.find(item => item.id === entry.value);
    const reason = model ? workspaceBackendReason(options.workspace, model.backend) : "";
    if (reason) {
      entry.disabled = true;
      entry.reason = reason;
    }
  }
  if (options.allowAuto && providers.length > 0) {
    providers.unshift({value: "", label: modelSourceText("auto"), accountID: "", disabled: false, reason: ""});
  }
  const official = officialEntries(accounts || [], selection);
  const codexReason = workspaceBackendReason(options.workspace, "codex");
  if (codexReason) {
    official.reason = codexReason;
    for (const entry of official.entries) {
      entry.disabled = true;
      entry.reason = codexReason;
    }
  }
  const native = nativeEntries(claudeCatalog, selection, options.claudeAccounts);
  const claudeReason = workspaceBackendReason(options.workspace, "claude");
  if (claudeReason) {
    // Managed accounts still run the Workspace's claude CLI, so a missing CLI
    // greys out every Claude native entry, not only the Workspace login.
    native.reason = claudeCatalog?.message || claudeReason;
    for (const entry of native.entries) {
      entry.disabled = true;
      entry.reason = native.reason;
    }
  }
  const officialSelectable = official.entries.some(entry => !entry.disabled);
  const agy = agyEntries(options.agyProbe, {...selection, source: savedSource}, options.agyAccounts);
  return [
    {
      source: "provider",
      label: modelSourceText("provider"),
      disabled: providers.length === 0,
      reason: providers.length === 0 ? modelSourceText("noProvider") : "",
      entries: providers,
    },
    {
      source: "official",
      label: modelSourceText("official"),
      // A source with nothing selectable is greyed out with its reason; a saved
      // but unavailable selection keeps the source visible and selected.
      disabled: !officialSelectable,
      reason: official.reason || (officialSelectable ? "" : official.entries.find(entry => entry.reason)?.reason || modelSourceText("noSelectable")),
      entries: official.entries,
    },
    {
      source: "claude_native",
      label: modelSourceText("claudeNative"),
      disabled: !native.entries.some(entry => !entry.disabled),
      reason: native.reason,
      entries: native.entries,
    },
    {
      source: "agy_native",
      label: modelSourceText("agyNative"),
      disabled: agy.reason !== "",
      reason: agy.reason,
      entries: agy.entries,
    },
  ];
}

function savedEntryIndex(source: SourceModelOption, selection: ModelSourceSelection, sourceChanged: boolean): number {
  if (sourceChanged) return source.entries.findIndex(entry => !entry.disabled);
  const selectionSource = normalizeModelSource(selection.source);
  if (source.source !== selectionSource) return source.entries.findIndex(entry => !entry.disabled);
  if (source.source === "provider") {
    return source.entries.findIndex(entry => entry.value === String(selection.modelID || ""));
  }
  if (source.source === "claude_native") {
    return source.entries.findIndex(entry => entry.value === String(selection.wireModel || "") &&
      entry.accountID === String(selection.accountID || ""));
  }
  if (source.source === "agy_native") {
    return source.entries.findIndex(entry => entry.value === String(selection.wireModel || "default") &&
      entry.accountID === String(selection.accountID || ""));
  }
  return source.entries.findIndex(entry =>
    entry.value === String(selection.wireModel || "") &&
    (!selection.accountID || entry.accountID === String(selection.accountID)));
}

function modelOptionsHTML(source: SourceModelOption, selection: ModelSourceSelection, sourceChanged: boolean): string {
  const selectedIndex = savedEntryIndex(source, selection, sourceChanged);
  const fallback = selectedIndex >= 0 ? selectedIndex : source.entries.findIndex(entry => !entry.disabled);
  const reason = source.reason || modelSourceText("unavailable");
  if (source.entries.length === 0) {
    return `<option value="" disabled selected>${escapeHTML(reason)}</option>`;
  }
  // A select whose options are all disabled and none selected renders blank.
  // Lead with the reason instead so the field always says why.
  const placeholder = fallback < 0 ? `<option value="" disabled selected>${escapeHTML(reason)}</option>` : "";
  let html = placeholder;
  let group: string | undefined;
  source.entries.forEach((entry, index) => {
    if (entry.group !== group) {
      if (group !== undefined) html += "</optgroup>";
      group = entry.group;
      if (group !== undefined) html += `<optgroup label="${escapeHTML(group)}">`;
    }
    html += option(
      entry.value,
      entry.disabled && entry.reason ? `${entry.label} · ${entry.reason}` : entry.label,
      index === fallback,
      entry.disabled,
      {"account-id": entry.accountID},
    );
  });
  if (group !== undefined) html += "</optgroup>";
  return html;
}

function helpText(source: SourceModelOption, selection: ModelSourceSelection, sourceChanged: boolean): string {
  const selectedIndex = savedEntryIndex(source, selection, sourceChanged);
  const fallback = selectedIndex >= 0 ? selectedIndex : source.entries.findIndex(entry => !entry.disabled);
  return entryHelpText(source, fallback >= 0 ? source.entries[fallback] : undefined);
}

function entryHelpText(source: SourceModelOption, selected: SourceModelEntry | undefined): string {
  if (selected?.kept && selected.reason) return selected.reason;
  if (selected?.disabled && selected.reason) return modelSourceText("savedUnavailable", {reason: selected.reason});
  if (source.disabled && source.reason) return source.reason;
  if (!selected && source.reason) return source.reason;
  if (source.source === "provider") return modelSourceText("helpProvider");
  if (source.source === "official") return modelSourceText("helpOfficial");
  if (source.source === "agy_native") return selected?.accountID ? agyText("helpManaged") : agyText("help");
  return selected?.accountID ? modelSourceText("helpClaudeManaged") : modelSourceText("helpClaudeNative");
}

export function modelSourceFieldsHTML(prefix: string, options: SourceModelOption[], selection: ModelSourceSelection = {}): string {
  const source = options.find(item => item.source === normalizeModelSource(selection.source)) || options[0];
  const sourceOptions = options.map(item => {
    const label = item.disabled && item.reason ? `${item.label} · ${item.reason}` : item.label;
    return option(item.source, label, item.source === source?.source, item.disabled);
  }).join("");
  return `<div class="model-source-picker">
    <label>${escapeHTML(modelSourceText("label"))}<select id="${prefix}-source" name="model_source">${sourceOptions}</select></label>
    <label>${escapeHTML(modelSourceText("model"))}<select id="${prefix}-model" name="model_id"${source?.source === "agy_native" && source.disabled ? " disabled" : ""}>${source ? modelOptionsHTML(source, selection, false) : ""}</select></label>
    <small id="${prefix}-help" class="field-help">${escapeHTML(source ? helpText(source, selection, false) : "")}</small>
  </div>`;
}

function selectedSource(options: SourceModelOption[], prefix: string): SourceModelOption | undefined {
  const value = document.querySelector<HTMLSelectElement>(`#${prefix}-source`)?.value;
  return options.find(item => item.source === value) || options[0];
}

export function syncModelSourceFields(prefix: string, options: SourceModelOption[], selection: SourceModelSelection = {}, sourceChanged = false): void {
  const sourceSelect = document.querySelector<HTMLSelectElement>(`#${prefix}-source`);
  const modelSelect = document.querySelector<HTMLSelectElement>(`#${prefix}-model`);
  const help = document.querySelector<HTMLElement>(`#${prefix}-help`);
  if (!sourceSelect || !modelSelect) return;
  const source = selectedSource(options, prefix);
  if (!source) return;
  modelSelect.innerHTML = modelOptionsHTML(source, selection, sourceChanged);
  modelSelect.disabled = source.disabled || source.entries.every(entry => entry.disabled);
  if (help) help.textContent = helpText(source, selection, sourceChanged);
}

function syncModelSourceHelp(prefix: string, options: SourceModelOption[]): void {
  const help = document.querySelector<HTMLElement>(`#${prefix}-help`);
  const source = selectedSource(options, prefix);
  if (!help || !source) return;
  const selected = document.querySelector<HTMLSelectElement>(`#${prefix}-model`)?.selectedOptions?.[0];
  const accountID = selected?.dataset?.accountId || "";
  const entry = source.entries.find(item => item.value === (selected?.value ?? "") && item.accountID === accountID);
  help.textContent = entryHelpText(source, entry);
}

export function bindModelSourceFields(prefix: string, options: SourceModelOption[], onChange?: () => void): void {
  const sourceSelect = document.querySelector<HTMLSelectElement>(`#${prefix}-source`);
  sourceSelect?.addEventListener("change", () => {
    syncModelSourceFields(prefix, options, {}, true);
    onChange?.();
  });
  document.querySelector<HTMLSelectElement>(`#${prefix}-model`)?.addEventListener("change", () => {
    syncModelSourceHelp(prefix, options);
    onChange?.();
  });
}

export type ModelSourcePick = {
  model_source: ModelSource;
  model_id: string;
  wire_model: string;
  codex_account_id: string;
  agy_account_id: string;
};

// readModelSourceClaudeAccount returns the managed Claude account behind the
// selected Claude native entry ("" = the Workspace login, or another source).
// It is separate from readModelSourceSelection so the channel payload, which has
// no Claude account field, keeps its exact shape.
export function readModelSourceClaudeAccount(prefix: string): string {
  const source = normalizeModelSource(document.querySelector<HTMLSelectElement>(`#${prefix}-source`)?.value);
  if (source !== "claude_native") return "";
  return document.querySelector<HTMLSelectElement>(`#${prefix}-model`)?.selectedOptions?.[0]?.dataset.accountId || "";
}

export function readModelSourceSelection(prefix: string): ModelSourcePick {
  const source = normalizeModelSource(document.querySelector<HTMLSelectElement>(`#${prefix}-source`)?.value);
  const model = document.querySelector<HTMLSelectElement>(`#${prefix}-model`);
  const selected = model?.selectedOptions?.[0];
  const value = selected?.value || "";
  if (source === "official") {
    return {model_source: "official", model_id: "", wire_model: value, codex_account_id: selected?.dataset.accountId || "", agy_account_id: ""};
  }
  if (source === "agy_native") {
    return {model_source: source, model_id: "", wire_model: value, codex_account_id: "", agy_account_id: selected?.dataset.accountId || ""};
  }
  if (source === "claude_native") {
    return {model_source: source, model_id: "", wire_model: value, codex_account_id: "", agy_account_id: ""};
  }
  return {model_source: "provider", model_id: value, wire_model: "", codex_account_id: "", agy_account_id: ""};
}
