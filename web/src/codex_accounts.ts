import {accountAction, bindLoginGuide, localBadge, loginGuide, updateAction} from "./account_actions.js";
import {formatDateTime} from "./date_time.js";
import {api} from "./api.js";
import {icon} from "./icons.js";
import {t} from "./i18n.js";
import type {CodexAccount, CodexImportResult, CodexUsageWindow} from "./types.js";
const refreshingAccounts = new Set<string>();
const maxImportFileBytes = 2 * 1024 * 1024;
const importReasons = new Set([
  "invalid_entry", "invalid_type", "missing_id_token", "missing_access_token",
  "missing_refresh_token", "missing_account_id", "save_failed",
  "invalid_refresh_token", "refresh_failed", "unverified",
  "already_present", "identity_mismatch", "duplicate",
]);
const importWarningKeys: Record<string, string> = {
  invalid_expired: "codexImport.invalid_expired",
  unverified: "codexImport.unverifiedWarning",
};

function importWarningText(warning: string | undefined): string {
  const key = warning ? importWarningKeys[warning] : undefined;
  return t(key ?? "codexImport.warningGeneric");
}

export function formatCodexImportSummary(result: CodexImportResult): string {
  const failures = result.results.filter(entry => entry.status === "failed").slice(0, 3);
  const warnings = result.results.filter(entry => entry.warning).slice(0, 3);
  return [
    t("codexImport.summary", {imported: result.imported, updated: result.updated, failed: result.failed}),
    ...failures.map(({index, reason}) => t("codexImport.row", {
      index, reason: t(importReasons.has(reason ?? "") ? `codexImport.${reason}` : "codexImport.failed"),
    })),
    ...warnings.map(({index, warning}) => t("codexImport.row", {
      index, reason: importWarningText(warning),
    })),
  ].join(" ");
}

function codexImportError(error: unknown): string {
  const code = (error as {code?: string} | null)?.code;
  switch (code) {
    case "invalid_json":
    case "invalid_codex_export": return t("codexImport.invalidFile");
    case "too_many_codex_accounts": return t("codexImport.tooMany");
    case "codex_import_body_too_large": return t("codexImport.tooLarge");
    default: return t("codexImport.failed");
  }
}

function escapeHTML(value: unknown): string {
  return String(value ?? "")
    .replaceAll("&", "&amp;")
    .replaceAll("<", "&lt;")
    .replaceAll(">", "&gt;")
    .replaceAll('"', "&quot;")
    .replaceAll("'", "&#039;");
}

function accountIdentity(account: CodexAccount): string {
  return account.label || account.email || account.account_id || account.id;
}

function resetLabel(timestamp?: number): string {
  if (!timestamp) return "";
  return formatDateTime(timestamp * 1000, "minute");
}

function quotaWindows(account: CodexAccount): CodexUsageWindow[] {
  const codex = (account.usage?.rate_limits || []).find(limit => limit.id === "codex");
  if (!codex) return [];
  return [codex.primary_window, codex.secondary_window]
    .filter((window): window is CodexUsageWindow => Boolean(window))
    .sort((left, right) => right.limit_window_seconds - left.limit_window_seconds);
}

function quotaLabel(seconds: number): string {
  const days = seconds / (24 * 60 * 60);
  if (days >= 6 && days <= 8) return t("accounts.weekly");
  if (days >= 28 && days <= 31) return t("accounts.monthly");
  if (seconds >= 24 * 60 * 60 && Number.isInteger(days)) return t("accounts.days", {n: days});
  return t("accounts.hours", {n: Math.round(seconds / (60 * 60))});
}

function usageRow(quota: CodexUsageWindow): string {
  const label = quotaLabel(quota.limit_window_seconds);
  const remaining = Math.max(0, Math.min(100, 100 - Number(quota.used_percent || 0)));
  const tone = remaining <= 10 ? "bad" : remaining <= 30 ? "warn" : "good";
  const reset = resetLabel(quota.reset_at);
  return `<div class="codex-limit-row ${tone}">
    <span>${label}</span><progress max="100" value="${remaining}" title="${t("accounts.bar", {label, percent: remaining})}" aria-label="${t("accounts.bar", {label, percent: remaining})}"></progress>
    <strong>${t("accounts.remaining", {percent: remaining})}</strong>${reset ? `<small>${t("accounts.reset", {time: escapeHTML(reset)})}</small>` : ""}
  </div>`;
}

// Old servers and previously cached rows can still send arbitrary text.
// Only a known reason can select a translation. Never echo the input.
function refreshReason(raw?: string): string {
  if (!raw) return "";
  if (/^(timeout|network|auth|forbidden|rate_limit|cancelled|failed)$/.test(raw)) return raw;
  if (/timeout|timed out|deadline exceeded|did not properly respond after a period of time/i.test(raw)) return "timeout";
  if (/^HTTP 401\b/i.test(raw)) return "auth";
  if (/^HTTP 403\b/i.test(raw)) return "forbidden";
  if (/^HTTP 429\b/i.test(raw)) return "rate_limit";
  if (/dial tcp|connectex|no such host|failed to fetch/i.test(raw)) return "network";
  return "failed";
}

function refreshFailure(error: unknown): string {
  if ((error as {code?: string})?.code === "codex_local_login_changed") return t("accounts.changed");
  const status = (error as {status?: number} | null)?.status;
  const reason = status === 429 ? "rate_limit" : status === 408 || status === 504 ? "timeout"
    : error instanceof Error && error.name === "AbortError" ? "cancelled"
    : error instanceof Error ? refreshReason(error.message) || "failed" : "failed";
  return t(`codexRefresh.${reason}`, {target: t("codexRefresh.both")});
}

function refreshMessage(account: CodexAccount, warnings?: string[]): string {
  const usage = refreshReason(account.usage_error);
  const models = refreshReason(account.models_error);
  const message = (reason: string, scope: string) => t(`codexRefresh.${reason}`, {target: t(`codexRefresh.${scope}`)});
  if (!usage && !models) return warnings?.length ? message("failed", "both") : "";
  if (usage === models) return message(usage, "both");
  return [usage && message(usage, "usage"), models && message(models, "models")].filter(Boolean).join(" ");
}

function usageHTML(account: CodexAccount): string {
  const rows = quotaWindows(account).map(usageRow).join("");
  const hasRows = rows.length > 0;
  const message = refreshMessage(account);
  const checked = formatDateTime(account.usage_updated_at);
  const last = hasRows && checked
    ? `<small class="quota-checked">${escapeHTML(t("accounts.last", {time: checked}))}</small>` : "";
  const cached = hasRows
    ? `<small data-codex-cache="${escapeHTML(account.id)}">${account.usage_error ? t("codexRefresh.cached") : ""}</small>` : "";
  const error = message ? `<div class="codex-account-error" role="status">${escapeHTML(message)}</div>` : "";
  return (rows || `<div class="codex-limit-row empty"><span>${t("accounts.limit")}</span><small>${t(checked ? "accounts.empty" : "accounts.never")}</small></div>`) + last + cached + error;
}

function renderCodexAccountsBase(accounts: CodexAccount[], footer = ""): string {
  const rows = accounts.map(account => {
    const resetCredits = Number(account.usage?.reset_credits_available || 0);
    const displayName = account.email || accountIdentity(account);
    const subtitle = account.label && account.label !== displayName
      ? `<small>${escapeHTML(account.label)}</small>` : "";
    const hasQuota = quotaWindows(account).length > 0;
    const updated = hasQuota && !account.usage_error && account.usage_updated_at && !account.usage_updated_at.startsWith("0001-")
      ? ` · ${t("accounts.updated", {time: formatDateTime(account.usage_updated_at)})}` : "";
    const unavailable = !account.credential_configured && !account.local_login;
    const refreshTitle = t("accounts.codex") + updated;
    const refresh = accountAction(`data-refresh-codex-account="${escapeHTML(account.id)}" data-refresh-title="${escapeHTML(refreshTitle)}"${unavailable ? " data-unavailable" : ""}`,
      t("accounts.codex"), "refresh", refreshingAccounts.has(account.id), unavailable, refreshTitle);
    const credentialStatus = account.credential_configured
      ? account.plan_type || "Ready" : t("codexImport.credentialMissing");
    return `<article class="codex-account-card">
      <div class="codex-account-head">
        <div class="item-title">${icon("model")}<div><strong>${escapeHTML(displayName)}</strong>${subtitle}</div></div>
        <div class="codex-account-meta">
          ${localBadge(account)}
          <span class="status ${account.credential_configured ? "good" : "warn"}">${escapeHTML(credentialStatus)}</span>
          ${resetCredits > 0 ? `<span class="codex-reset-credit">${t("accounts.credits", {n: resetCredits})}</span>` : ""}
          <span class="row-actions">${refresh}${loginGuide("Codex", account)}<button type="button" data-delete-codex-account="${escapeHTML(account.id)}" class="icon-button" title="${t("accounts.delete")}" aria-label="${t("accounts.delete")}">${icon("close")}</button></span>
        </div>
      </div>
      ${usageHTML(account)}
    </article>`;
  }).join("");
  return `<section class="panel codex-account-panel">
    <div class="panel-head"><strong>Codex 官方账号</strong><button type="button" id="add-codex-account">${icon("plus")}添加账号</button></div>
    ${rows || `<div class="empty">添加 OpenAI Codex 账号后，可为每个模型选择独立账号。</div>`}
    ${footer}
  </section>
  <dialog id="codex-account-dialog" class="wide"><div class="dialog-head"><h2>添加 Codex 账号</h2><button type="button" data-close class="icon-button" aria-label="${t("common.closeDialog")}">${icon("close")}</button></div><div class="dialog-body">
    <label>账号备注<input id="codex-account-label" placeholder="可选，例如 工作账号"></label>
    <label>授权链接<div class="codex-auth-link"><textarea id="codex-auth-url" readonly rows="4" placeholder="正在生成..."></textarea><button type="button" id="copy-codex-auth-url" class="icon-button" title="复制授权链接">${icon("copy")}</button></div></label>
    <div class="field-help">复制链接到浏览器完成登录。跳转失败页面出现后，复制浏览器地址栏中的完整 Callback URL。</div>
    <label>Callback URL<textarea id="codex-callback-url" rows="4" placeholder="http://localhost:1455/auth/callback?code=...&state=..."></textarea></label>
    <div id="codex-login-status" class="detect-status"></div>
    <div id="codex-import-status" class="detect-status" role="status"></div>
    <input type="file" id="codex-account-json" accept=".json,application/json" hidden>
    <div class="field-help">${t("codexImport.snapshotNote")}</div>
    <div class="dialog-actions"><button type="button" data-close>取消</button><button type="button" id="import-local-codex-account">导入本机登录</button><button type="button" id="import-codex-json">${t("codexImport.chooseFile")}</button><button type="button" id="submit-codex-callback" class="primary">添加账号</button></div>
  </div></dialog>`;
}

export function renderCodexAccounts(accounts: CodexAccount[], footer = ""): string {
  return renderCodexAccountsBase(accounts, footer).replace(
    "<label>Callback URL",
    '<label class="proxy-toggle"><input id="codex-login-proxy" type="checkbox" checked>OAuth Token 交换使用共享代理</label><label>Callback URL',
  );
}

export function bindCodexAccounts(options: {
  accounts: CodexAccount[];
  onChanged: (operation?: "switch-local") => Promise<void>;
  setMessage: (kind: "error" | "notice", message: string) => void;
}): void {
  bindLoginGuide("Codex", options.onChanged, options.setMessage);
  let loginID = "";
  const status = (message: string, bad = false): void => {
    const node = document.querySelector<HTMLElement>("#codex-login-status");
    if (node) {
      node.textContent = message;
      node.classList.toggle("bad", bad);
    }
  };
  const busy = async (
    button: HTMLElement | null,
    label: string,
    action: () => Promise<void>,
    onError?: (message: string) => void,
    iconOnly = false,
  ): Promise<void> => {
    if (!button) return;
    const original = button.innerHTML;
    const originalTitle = button.getAttribute("title");
    button.setAttribute("disabled", "true");
    if (iconOnly) {
      button.innerHTML = icon("spinner", true);
      button.setAttribute("title", label);
      button.setAttribute("aria-busy", "true");
    } else {
      button.textContent = label;
    }
    try {
      await action();
    } catch (error) {
      const message = iconOnly ? refreshFailure(error)
        : error instanceof Error ? error.message : String(error);
      options.setMessage("error", message);
      onError?.(message);
    } finally {
      if (iconOnly) button.setAttribute("aria-busy", "false");
      button.removeAttribute("disabled");
      button.innerHTML = original;
      if (originalTitle === null) button.removeAttribute("title");
      else button.setAttribute("title", originalTitle);
    }
  };

  // True only when this call's refresh POST succeeded. An account another
  // refresh already holds is skipped (false), so the auto batch cannot count
  // it as refreshed; a failed POST throws.
  const refreshAccount = async (id: string, notify: boolean): Promise<boolean> => {
    if (!id || refreshingAccounts.has(id)) return false;
    refreshingAccounts.add(id);
    if (notify) staleRefresher.recordAttempt(id);
    try {
      const account = options.accounts.find(item => item.id === id);
      const result = await api.refreshCodexAccount(id, Boolean(account?.local_login && !account.credential_configured));
      if (result.account?.id !== id) throw new Error("failed");
      if (notify) {
        const message = refreshMessage(result.account, result.warnings);
        options.setMessage(message ? "error" : "notice", message || t("codexRefresh.success"));
      }
      return true;
    } catch (error) {
      // A rejected POST leaves no persisted warning to show on the card.
      for (const label of document.querySelectorAll<HTMLElement>("[data-codex-cache]")) {
        if (label.dataset.codexCache === id) label.textContent = t("codexRefresh.cached");
      }
      throw error;
    } finally {
      refreshingAccounts.delete(id);
      // A different row can trigger a list render before this POST settles.
      for (const live of document.querySelectorAll<HTMLButtonElement>("[data-refresh-codex-account]")) {
        if (live.dataset.refreshCodexAccount === id && live.getAttribute("aria-busy") === "true") {
          updateAction(live, "refresh", live.dataset.refreshTitle || t("accounts.codex"), false, live.dataset.unavailable !== undefined);
        }
      }
    }
  };

  document.querySelector<HTMLElement>("#add-codex-account")?.addEventListener("click", () => {
    const dialog = document.querySelector<HTMLDialogElement>("#codex-account-dialog");
    const authURL = document.querySelector<HTMLTextAreaElement>("#codex-auth-url");
    const callback = document.querySelector<HTMLTextAreaElement>("#codex-callback-url");
    loginID = "";
    if (authURL) authURL.value = "";
    if (callback) callback.value = "";
    status("正在生成一次性授权链接...");
    dialog?.showModal();
    const proxyEnabled = Boolean(document.querySelector<HTMLInputElement>("#codex-login-proxy")?.checked);
    void api.startCodexLogin(proxyEnabled).then(response => {
      loginID = response.login.id;
      if (authURL) authURL.value = response.login.auth_url;
      status("授权链接已生成");
    }).catch(error => status(error instanceof Error ? error.message : String(error), true));
  });
  document.querySelector<HTMLElement>("#copy-codex-auth-url")?.addEventListener("click", () => {
    const button = document.querySelector<HTMLElement>("#copy-codex-auth-url");
    const value = document.querySelector<HTMLTextAreaElement>("#codex-auth-url")?.value || "";
    if (!value) return;
    void navigator.clipboard.writeText(value).then(() => {
      if (button) button.classList.add("copied");
      status("授权链接已复制");
    }).catch(() => status("复制失败，请手动选择链接复制", true));
  });
  const importButton = document.querySelector<HTMLButtonElement>("#import-codex-json");
  const importFile = document.querySelector<HTMLInputElement>("#codex-account-json");
  const importStatus = document.querySelector<HTMLElement>("#codex-import-status");
  const importDialog = document.querySelector<HTMLDialogElement>("#codex-account-dialog");
  importButton?.addEventListener("click", () => importFile?.click());
  importDialog?.addEventListener("close", () => {
    if (importStatus) importStatus.textContent = "";
  });
  importFile?.addEventListener("change", async () => {
    const file = importFile.files?.[0];
    importFile.value = "";
    if (!file || !importButton || !importStatus || importButton.disabled) return;
    if (file.size > maxImportFileBytes) {
      importStatus.textContent = t("codexImport.tooLarge");
      return;
    }
    const label = document.querySelector<HTMLInputElement>("#codex-account-label")?.value.trim() || "";
    importButton.disabled = true;
    importStatus.textContent = t("codexImport.inProgress");
    try {
      const result = await api.importCodexAccountsJSON(await file.text(), label);
      const summary = formatCodexImportSummary(result);
      if (result.imported + result.updated === 0) {
        importStatus.textContent = summary;
        return;
      }
      importDialog?.close();
      try {
        await options.onChanged();
        options.setMessage(result.failed ? "error" : "notice", summary);
      } catch {
        options.setMessage("error", `${summary} ${t("codexImport.refreshFailed")}`);
      }
    } catch (error) {
      importStatus.textContent = codexImportError(error);
    } finally {
      importButton.disabled = false;
    }
  });
  document.querySelector<HTMLElement>("#import-local-codex-account")?.addEventListener("click", () => {
    const button = document.querySelector<HTMLElement>("#import-local-codex-account");
    status("正在读取本机 Codex 登录并刷新模型...");
    void busy(button, "导入中", async () => {
      const imported = await api.importLocalCodexAccount();
      let refreshError = "";
      try {
        const result = await api.refreshCodexAccount(imported.account.id);
        refreshError = refreshMessage(result.account, result.warnings);
      } catch (error) {
        refreshError = refreshFailure(error);
      }
      document.querySelector<HTMLDialogElement>("#codex-account-dialog")?.close();
      options.setMessage(refreshError ? "error" : "notice", refreshError
        ? t("codexRefresh.imported", {message: refreshError})
        : "本机 Codex 登录已导入");
      await options.onChanged();
    }, message => status(message, true));
  });
  document.querySelector<HTMLElement>("#submit-codex-callback")?.addEventListener("click", () => {
    const button = document.querySelector<HTMLElement>("#submit-codex-callback");
    const callbackURL = document.querySelector<HTMLTextAreaElement>("#codex-callback-url")?.value.trim() || "";
    const label = document.querySelector<HTMLInputElement>("#codex-account-label")?.value.trim() || "";
    if (!loginID || !callbackURL) {
      status("请先生成授权链接并填写完整 Callback URL", true);
      return;
    }
    status("正在校验 Callback 并添加账号...");
    void busy(button, "添加中", async () => {
      await api.submitCodexCallback(loginID, callbackURL, label);
      document.querySelector<HTMLDialogElement>("#codex-account-dialog")?.close();
      options.setMessage("notice", "Codex 账号已添加");
      await options.onChanged();
    }, message => status(message, true));
  });
  document.querySelectorAll<HTMLElement>("[data-delete-codex-account]").forEach(button => button.addEventListener("click", () => {
    const id = button.dataset.deleteCodexAccount || "";
    if (!id || !window.confirm("删除该 Codex 账号及其凭据？使用该账号的任务会暂停输入，进入任务后可重新选择模型。")) return;
    void busy(button, "删除中", async () => {
      await api.deleteCodexAccount(id);
      options.setMessage("notice", "Codex 账号已删除");
      await options.onChanged();
    });
  }));
  document.querySelectorAll<HTMLElement>("[data-refresh-codex-account]").forEach(button => button.addEventListener("click", () => {
    const id = button.dataset.refreshCodexAccount || "";
    void busy(button, t("accounts.busy"), async () => {
      await refreshAccount(id, true);
      await options.onChanged();
    }, undefined, true);
  }));
  staleRefresher.run(options.accounts, {
    refresh: id => refreshAccount(id, false),
    onChanged: options.onChanged,
  })?.catch(error => options.setMessage("error", refreshFailure(error)));
}

const STALE_ACCOUNT_MS = 5 * 60 * 1000;

export function staleCodexAccounts(accounts: CodexAccount[], now: number): CodexAccount[] {
  return accounts.filter(account => {
    if (!account.credential_configured) return false;
    const checked = [account.usage_updated_at, account.models_updated_at]
      .map(value => Date.parse(value || ""));
    return checked.some(value => !Number.isFinite(value) || now - value > STALE_ACCOUNT_MS);
  });
}

// The Models page re-binds on every render, and a refresh that fails early
// (bad credentials) leaves the account's timestamps old, so it would look stale
// again on the very next render. The refresher runs one batch at a time and
// tries each account at most once per retryMs, success or not. A failing
// account does not hold back the others: the lists reload when any refresh
// really succeeded. refresh() resolving false means it was skipped (a manual
// refresh of that account is still running) and does not count.
export function createStaleCodexRefresher(retryMs = STALE_ACCOUNT_MS, now: () => number = Date.now) {
  const attempts = new Map<string, number>();
  let batch: Promise<void> | null = null;
  return {
    recordAttempt(id: string) { attempts.set(id, now()); },
    run(accounts: CodexAccount[], deps: {refresh: (id: string) => Promise<boolean>; onChanged: () => Promise<void>}): Promise<void> | null {
      if (batch) return null;
      const at = now();
      const due = staleCodexAccounts(accounts, at).filter(account => {
        const last = attempts.get(account.id);
        return last === undefined || at - last >= retryMs;
      });
      if (!due.length) return null;
      for (const account of due) attempts.set(account.id, at);
      batch = (async () => {
        let failure: unknown;
        let refreshed = 0;
        for (const account of due) {
          try {
            if (await deps.refresh(account.id)) refreshed++;
          } catch (error) {
            failure ??= error;
          }
        }
        if (refreshed) await deps.onChanged();
        if (failure) throw failure;
      })().finally(() => { batch = null; });
      return batch;
    },
  };
}

const staleRefresher = createStaleCodexRefresher();
