import {accountAction, bindLoginGuide, loginGuide, updateAction} from "./account_actions.js";
import {api} from "./api.js";
import {formatDateTime} from "./date_time.js";
import {icon} from "./icons.js";
import {t} from "./i18n.js";
import type {AgyAccount, AgyLocalLogin, AgyLocalUsage, AgyLogin, AgyUsage, AgyUsageWindow} from "./types.js";

const maxTokenBytes = 256 * 1024;

type AgyUsageCheck = {email: string; created?: string; pending: boolean; usage?: AgyUsage; error?: string};
let usageCheck: AgyUsageCheck | undefined;
const managedChecks = new Map<string, AgyUsageCheck>();

function validUsage(usage?: AgyUsage): usage is AgyUsage {
  return Boolean(usage && Number.isFinite(Date.parse(usage.checked_at)) && Array.isArray(usage.groups)
    && usage.groups.some(group => ["Gemini Models", "Claude and GPT models"].includes(group?.name)
      && [group.weekly, group["5h"]].some(w => w?.disabled === true
        || (typeof w?.remaining_fraction === "number" && w.remaining_fraction >= 0 && w.remaining_fraction <= 1))));
}

// A list request can finish after a newer check. Go emits UTC RFC3339Nano,
// while Date.parse alone drops fractional precision below one millisecond.
function newer(usage: AgyUsage, previous?: AgyUsage): boolean {
  const key = (value: string) => value.replace(/(?:\.(\d+))?Z$/, (_, digits = "") => "." + digits.padEnd(9, "0"));
  return !previous || key(usage.checked_at) > key(previous.checked_at);
}

export async function loadAgyAccounts(current = () => true): Promise<{accounts: AgyAccount[]; local_login: AgyLocalLogin | null; local_usage: AgyLocalUsage | null}> {
  const response = await api.agyAccounts();
  if (!current()) return response;
  const local = response.local_login;
  const result = response.local_usage;
  if (usageCheck && usageCheck.email !== local?.email) usageCheck = undefined;
  if (local && result?.email === local.email && validUsage(result.usage)) {
    const usage = result.usage;
    usageCheck ??= {email: local.email, pending: false};
    if (newer(usage, usageCheck.usage)) {
      usageCheck.usage = usage;
      usageCheck.error = undefined;
    }
  }
  return response;
}

function escapeHTML(value: string): string {
  return value.replaceAll("&", "&amp;").replaceAll("<", "&lt;").replaceAll(">", "&gt;").replaceAll('"', "&quot;").replaceAll("'", "&#039;");
}

function errorCode(error: unknown): string {
  const body = (error as {body?: {login?: AgyLogin}} | null)?.body;
  return body?.login?.error || (error as {code?: string} | null)?.code || "";
}

function errorMessage(code: string): string {
  switch (code) {
    case "local_login_unavailable": return t("agyAccounts.localUnavailable");
    case "local_read_failed": return t("agyAccounts.localReadFailed");
    case "invalid_native_token": return t("agyAccounts.invalidNativeToken");
    case "login_expired":
    case "agy_login_expired": return t("agyAccounts.loginExpired");
    case "login_cancelled":
    case "agy_login_cancelled": return t("agyAccounts.loginCancelled");
    case "agy_login_timeout": return t("agyAccounts.loginTimeout");
    case "agy_login_invalid_input": return t("agyAccounts.loginInvalidInput");
    case "agy_login_not_ready": return t("agyAccounts.loginNotReady");
    case "agy_login_start_failed": return t("agyAccounts.loginStartFailed");
    case "agy_login_busy": return t("agyAccounts.loginBusy");
    case "account_busy":
    case "agy_account_in_use": return t("agyAccounts.accountBusy");
    case "invalid_token": return t("agyAccounts.invalidNativeToken");
    case "storage_failed":
    case "agy_account_store_failed": return t("agyAccounts.storageFailed");
    default: return t("agyAccounts.failed");
  }
}

function switchErrorMessage(code: string): string {
  switch (code) {
    case "local_login_unavailable": return t("agyAccounts.switchNoLogin");
    case "agy_local_login_changed": return t("agyAccounts.usageLoginChanged");
    case "agy_account_in_use": return t("agyAccounts.switchSourceBusy");
    case "agy_local_switch_unsupported": return t("agyAccounts.switchUnsupported");
    case "agy_local_switch_busy": return t("agyAccounts.switchBusy");
    case "agy_local_switch_target_unavailable": return t("agyAccounts.switchTargetUnavailable");
    case "agy_local_switch_source_invalid": return t("agyAccounts.switchSourceInvalid");
    case "agy_local_switch_diverged": return t("agyAccounts.switchDiverged");
    case "agy_local_switch_ambiguous": return t("agyAccounts.switchAmbiguous");
    case "agy_local_switch_write_failed": return t("agyAccounts.switchWriteFailed");
    case "agy_local_switch_verify_failed": return t("agyAccounts.switchVerifyFailed");
    case "agy_local_switch_rollback_failed": return t("agyAccounts.switchRollbackFailed");
    case "agy_local_switch_cancelled": return t("agyAccounts.switchCancelled");
    default: return errorMessage(code);
  }
}

function renderUsageWindow(group: string, label: string, window: AgyUsageWindow | undefined): string {
  const fraction = window?.remaining_fraction;
  const value = typeof fraction === "number" && Number.isFinite(fraction)
    ? Math.max(0, Math.min(100, fraction * 100)) : undefined;
  const tone = window?.disabled || value === undefined ? "muted" : value <= 10 ? "bad" : value <= 30 ? "warn" : "good";
  const status = window?.disabled ? t("agyAccounts.usageDisabled") : "";
  const percent = value === undefined ? "" : new Intl.NumberFormat(undefined, {style: "percent", maximumFractionDigits: 1}).format(value / 100);
  const remaining = percent ? t("agyAccounts.usageRemaining", {percent}) : "";
  const description = [remaining, status].filter(Boolean).join(" · ") || t("agyAccounts.usageUnknown");
  const accessibleLabel = value === undefined ? 'aria-hidden="true"' : `aria-label="${escapeHTML(`${group} ${label} · ${description}`)}"`;
  const reset = formatDateTime(window?.reset_time, "minute");
  return `<div class="codex-limit-row agy-usage-window ${tone}">
    <span>${escapeHTML(label)}</span><progress max="100" value="${value ?? 0}" ${accessibleLabel}></progress>
    <strong>${escapeHTML(description)}</strong>${reset ? `<small>${escapeHTML(t("agyAccounts.usageReset", {time: reset}))}</small>` : ""}
  </div>`;
}

function renderUsageResult(check: AgyUsageCheck | undefined): string {
  const usage = check?.usage;
  const error = check?.error ? `<div class="detect-status bad">${escapeHTML(t(check.error))}</div>` : "";
  if (!usage) return `<small>${t("accounts.never")}</small>` + error;
  const groups = ["Gemini Models", "Claude and GPT models"].map(name => {
    const group = usage.groups.find(group => group.name === name);
    return `<div>
      <strong>${name}</strong>
      ${renderUsageWindow(name, t("agyAccounts.usageWeekly"), group?.weekly)}
      ${renderUsageWindow(name, t("agyAccounts.usageFiveHours"), group?.["5h"])}
    </div>`;
  }).join("");
  return `${error}<div class="agy-usage-groups">${groups}</div>
    <small>${escapeHTML(t("agyAccounts.usageChecked", {time: formatDateTime(usage.checked_at)}))}</small>`;
}

function usageErrorKey(code: string): string {
  switch (code) {
    case "local_login_unavailable": return "agyAccounts.usageNoLogin";
    case "local_read_failed": return "agyAccounts.localReadFailed";
    case "agy_local_login_changed": return "agyAccounts.usageLoginChanged";
    case "agy_usage_identity": return "agyAccounts.usageIdentity";
    case "agy_account_unavailable": return "agyAccounts.missing";
    case "agy_usage_busy": return "agyAccounts.usageBusy";
    case "agy_usage_unavailable": return "agyAccounts.usageUnavailable";
    case "agy_usage_timeout": return "agyAccounts.usageTimeout";
    case "agy_usage_cancelled": return "agyAccounts.usageCancelled";
    case "agy_usage_invalid_output": return "agyAccounts.usageInvalidOutput";
    case "agy_usage_store_failed": return "agyAccounts.usageStoreFailed";
    default: return "agyAccounts.usageFailed";
  }
}

let switchingAccountID: string | undefined;

function renderAgyAccountRow(account: AgyAccount | undefined, local?: AgyLocalLogin, source?: string): string {
  const label = escapeHTML(account?.label || account?.email || local?.email || "");
  const email = account?.label && account.label !== account.email ? account.email : "";
  const used = account?.last_used_at ? t("agyAccounts.lastUsed", {time: formatDateTime(account.last_used_at)}) : "";
  // Match the sync notice without putting a label or email in run progress.
  const syncID = account && /^agy-account_[0-9a-f]{20}$/.test(account.id) ? `ID …${account.id.slice(-8)}` : "";
  const subtitle = escapeHTML([email, used, syncID].filter(Boolean).join(" · "));
  const catalogStatus = account ? `<span class="status ${account.credential_configured ? "good" : "warn"}">${t(account.credential_configured ? "agyAccounts.ready" : "agyAccounts.missing")}</span>` : "";
  const remove = account ? `<button type="button" class="icon-button" data-delete-agy-account="${escapeHTML(account.id)}" title="${t("agyAccounts.delete")}" aria-label="${t("agyAccounts.delete")}">${icon("close")}</button>` : "";
  const badge = local ? `<span class="status ${account ? "good" : "warn"}">${t(account ? "agyAccounts.localLogin" : "agyAccounts.localUnimported")}</span>` : "";
  const hint = local?.import_hint === "import_local_login" ? `<small>${t("agyAccounts.localImportHint")}</small>` : "";
  const managed = account && managedChecks.get(account.id);
  const check = local ? usageCheck : managed;
  const refresh = accountAction(local
    ? `id="check-local-agy-usage" data-email="${escapeHTML(local.email)}"`
    : account?.credential_configured ? `data-managed-usage="${escapeHTML(account.id)}" data-email="${escapeHTML(account.email)}" data-created="${escapeHTML(account.created_at || "")}"` : "",
    t("accounts.quota"), "refresh", check?.pending, !local && !account?.credential_configured);
  const switchButton = !account || local ? "" : account.switch_supported === false || !source
    ? loginGuide("agy", account)
    : accountAction(`data-switch-local-agy-account="${escapeHTML(account.id)}" data-email="${escapeHTML(account.email)}" data-source="${escapeHTML(source)}" data-host="${escapeHTML(account.host || "")}"${!account.credential_configured ? " data-unavailable" : ""}`,
      t("agyAccounts.switchLocal"), "swap", switchingAccountID === account.id, Boolean(switchingAccountID) || !account.credential_configured);
  return `<article class="agy-account-row"${local && account ? ` data-local-account="${escapeHTML(account.id)}"` : ""}>
    <div class="agy-account-detail"><div class="agy-account-name"><strong>${label}</strong>${badge}</div>${subtitle ? `<small>${subtitle}</small>` : ""}${hint}</div>
    <div class="agy-account-actions">${catalogStatus}${refresh}${switchButton}${remove}</div>
    <div class="agy-usage-result" ${local ? 'id="local-agy-usage-result"' : "data-managed-result"} role="status">${renderUsage(check)}</div>
  </article>`;
}

function renderUsage(check?: AgyUsageCheck): string {
  const cached = check?.usage && (check.error || check.pending);
  return (cached ? `<small>${t("codexRefresh.cached")}</small>` : "") + renderUsageResult(check);
}

export function renderAgyAccounts(accounts: AgyAccount[], local?: AgyLocalLogin | null): string {
  if (usageCheck && usageCheck.email !== local?.email) usageCheck = undefined;
  for (const [id, check] of managedChecks) {
    if (!accounts.some(item => item.id === id && item.email === check.email && item.created_at === check.created)) {
      managedChecks.delete(id);
    }
  }
  for (const item of accounts) {
    if (!validUsage(item.usage)) continue;
    const check = managedChecks.get(item.id) ?? {email: item.email, created: item.created_at, pending: false};
    if (newer(item.usage, check.usage)) {
      check.usage = item.usage;
      check.error = undefined;
      managedChecks.set(item.id, check);
    }
  }
  const matched = local?.account_id ? accounts.find(account => account.id === local.account_id && account.email.toLowerCase() === local.email.toLowerCase()) : undefined;
  const localRow = local ? renderAgyAccountRow(matched, local) : "";
  const rows = localRow + accounts.filter(account => account !== matched).map(account => renderAgyAccountRow(account, undefined, local?.email)).join("");
  return `<section class="panel agy-account-panel">
    <div class="panel-head"><strong>${t("agyAccounts.title")}</strong><button type="button" id="add-agy-account">${icon("plus")}${t("agyAccounts.add")}</button></div>
    ${rows || `<div class="empty">${t("agyAccounts.empty")}</div>`}
  </section>
  <dialog id="agy-account-dialog" class="wide"><div class="dialog-head"><h2>${t("agyAccounts.addTitle")}</h2><button type="button" data-close class="icon-button" aria-label="${t("common.closeDialog")}">${icon("close")}</button></div><div class="dialog-body">
    <label>${t("agyAccounts.label")}<input id="agy-account-label" placeholder="${t("agyAccounts.labelPlaceholder")}"></label>
    <label>${t("agyAccounts.authUrl")}<div class="codex-auth-link"><textarea id="agy-auth-url" readonly rows="4" placeholder="${t("agyAccounts.generating")}"></textarea><button type="button" id="copy-agy-auth-url" class="icon-button" title="${t("agyAccounts.copyAuth")}">${icon("copy")}</button></div></label>
    <div class="field-help">${t("agyAccounts.authHelp")}</div>
    <label>${t("agyAccounts.callback")}<textarea id="agy-callback-url" rows="4" placeholder="${t("agyAccounts.callbackPlaceholder")}"></textarea></label>
    <div id="agy-login-status" class="detect-status"></div>
    <div id="agy-import-status" class="detect-status" role="status"></div>
    <input type="file" id="agy-account-json" accept=".json,application/json" hidden>
    <div class="dialog-actions"><button type="button" data-close>${t("common.cancel")}</button><button type="button" id="import-local-agy-account">${t("agyAccounts.importLocal")}</button><button type="button" id="import-agy-json">${t("agyAccounts.chooseJson")}</button><button type="button" id="submit-agy-callback" class="primary">${t("agyAccounts.submit")}</button></div>
  </div></dialog>`;
}

export function bindAgyAccounts(options: {
  changed: (operation?: "switch-local") => Promise<void>;
  setMessage: (kind: "notice" | "error", message: string) => void;
}): void {
  bindLoginGuide("agy", () => options.changed("switch-local"));
  const switchSelector = "[data-switch-local-agy-account]";
  const updateSwitchButtons = (): void => {
    for (const button of document.querySelectorAll<HTMLButtonElement>(switchSelector)) {
      updateAction(button, "swap", t("agyAccounts.switchLocal"), switchingAccountID === button.dataset.switchLocalAgyAccount,
        Boolean(switchingAccountID) || button.dataset.unavailable !== undefined);
    }
  };
  for (const button of document.querySelectorAll<HTMLButtonElement>(switchSelector)) {
    button.addEventListener("click", async () => {
      const id = button.dataset.switchLocalAgyAccount;
      const email = button.dataset.email;
      const source = button.dataset.source;
      if (!id || !email || !source || button.disabled || switchingAccountID) return;
      if (!window.confirm(t("agyAccounts.confirmSwitch", {email, host: button.dataset.host || t("accounts.host")}))) return;
      switchingAccountID = id;
      updateSwitchButtons();
      try {
        const result = await api.switchLocalAgyAccount(id, source, email);
        if (result.local_login?.account_id !== id || result.local_login.email !== email) {
          options.setMessage("error", t("accounts.unverified"));
          return;
        }
        try {
          await options.changed("switch-local");
        } catch {
          options.setMessage("error", t("agyAccounts.switchRefreshFailed"));
          return;
        }
        options.setMessage("notice", t(result.switched_at ? "agyAccounts.switched" : "agyAccounts.switchAlreadyLocal", {email: result.local_login.email}));
      } catch (error) {
        options.setMessage("error", switchErrorMessage(errorCode(error)));
      } finally {
        switchingAccountID = undefined;
        updateSwitchButtons();
      }
    });
  }

  const managedSelector = "[data-managed-usage]";
  for (const button of document.querySelectorAll<HTMLButtonElement>(managedSelector)) {
    button.addEventListener("click", async () => {
      const {managedUsage: id, email} = button.dataset;
      if (!id || !email || button.disabled) return;
      const previous = managedChecks.get(id);
      if (previous?.pending) return;
      const check: AgyUsageCheck = {email, created: button.dataset.created || undefined, pending: true, usage: previous?.email === email ? previous.usage : undefined};
      managedChecks.set(id, check);
      const update = (): void => {
        if (managedChecks.get(id) !== check) return;
        // A list reload can replace the entire row while the CLI is running.
        const current = Array.from(document.querySelectorAll<HTMLButtonElement>(managedSelector))
          .find(item => item.dataset.managedUsage === id && item.dataset.email === email);
        const result = current?.closest("article")?.querySelector<HTMLElement>("[data-managed-result]");
        if (!current || !result) return;
        updateAction(current, "refresh", t("accounts.quota"), check.pending);
        result.innerHTML = renderUsage(check);
      };
      update();
      try {
        const response = await api.checkManagedAgyUsage(id, email);
        if (response.account_id !== id) {
          check.error = "agyAccounts.usageIdentity";
        } else if (!validUsage(response.usage)) {
          check.error = "agyAccounts.usageInvalidOutput";
        } else if (newer(response.usage, check.usage)) {
          check.usage = response.usage;
        }
      } catch (error) {
        const code = errorCode(error);
        check.error = code === "agy_usage_busy" ? "agyAccounts.managedBusy" : usageErrorKey(code);
        if (check.error === "agyAccounts.usageFailed") check.error = "agyAccounts.managedFailed";
      } finally {
        check.pending = false;
        update();
      }
    });
  }

  const checkButton = document.querySelector<HTMLButtonElement>("#check-local-agy-usage");
  checkButton?.addEventListener("click", async () => {
    const email = checkButton.dataset.email;
    if (!email || usageCheck?.pending) return;
    const check: AgyUsageCheck = {email, pending: true, usage: usageCheck?.email === email ? usageCheck.usage : undefined};
    usageCheck = check;
    const update = (): void => {
      const button = document.querySelector<HTMLButtonElement>("#check-local-agy-usage");
      const result = document.querySelector<HTMLElement>("#local-agy-usage-result");
      if (usageCheck !== check || button?.dataset.email !== email || !result) return;
      updateAction(button, "refresh", t("accounts.quota"), check.pending);
      result.innerHTML = renderUsage(check);
    };
    update();
    try {
      const {usage} = await api.checkLocalAgyUsage(email);
      if (!validUsage(usage)) {
        check.error = "agyAccounts.usageInvalidOutput";
      } else if (newer(usage, check.usage)) {
        check.usage = usage;
      }
    } catch (error) {
      const code = errorCode(error);
      if (code === "agy_local_login_changed" || code === "local_login_unavailable") check.usage = undefined;
      check.error = usageErrorKey(code);
    } finally {
      check.pending = false;
      update();
    }
  });

  let loginID = "";
  let loginTerminal = false;
  let loginGeneration = 0;
  const dialog = document.querySelector<HTMLDialogElement>("#agy-account-dialog");
  const authURL = document.querySelector<HTMLTextAreaElement>("#agy-auth-url");
  const callback = document.querySelector<HTMLTextAreaElement>("#agy-callback-url");
  const labelInput = document.querySelector<HTMLInputElement>("#agy-account-label");
  const loginStatus = document.querySelector<HTMLElement>("#agy-login-status");
  const importStatus = document.querySelector<HTMLElement>("#agy-import-status");

  const status = (message: string, bad = false): void => {
    if (!loginStatus) return;
    loginStatus.textContent = message;
    loginStatus.classList.toggle("bad", bad);
  };
  const importStatusText = (message: string, bad = false): void => {
    if (!importStatus) return;
    importStatus.textContent = message;
    importStatus.classList.toggle("bad", bad);
  };
  const reset = (): void => {
    loginID = "";
    loginTerminal = false;
    loginGeneration++;
    if (authURL) authURL.value = "";
    if (callback) callback.value = "";
    if (labelInput) labelInput.value = "";
    status("");
    importStatusText("");
  };
  const cancelPendingLogin = (): void => {
    if (!loginID) return;
    const id = loginID;
    loginID = "";
    void api.cancelAgyLogin(id).catch(() => undefined);
  };

  document.querySelector<HTMLElement>("#add-agy-account")?.addEventListener("click", () => {
    reset();
    const generation = loginGeneration;
    status(t("agyAccounts.generating"));
    dialog?.showModal();
    void api.startAgyLogin().then(response => {
      if (generation !== loginGeneration || document.querySelector("#agy-account-dialog") !== dialog) {
        // The dialog closed or re-rendered before the link arrived; do not
        // leave an unowned login process behind.
        void api.cancelAgyLogin(response.login.id).catch(() => undefined);
        return;
      }
      loginID = response.login.id;
      if (authURL) authURL.value = response.login.auth_url || "";
      status(t("agyAccounts.authReady"));
    }).catch(error => status(errorMessage(errorCode(error)), true));
  });

  document.querySelector<HTMLElement>("#copy-agy-auth-url")?.addEventListener("click", () => {
    const button = document.querySelector<HTMLElement>("#copy-agy-auth-url");
    const value = authURL?.value || "";
    if (!value) return;
    void navigator.clipboard.writeText(value).then(() => {
      if (button) button.classList.add("copied");
      status(t("agyAccounts.authCopied"));
    }).catch(() => status(t("agyAccounts.copyFailed"), true));
  });

  dialog?.addEventListener("close", () => {
    if (loginID && !loginTerminal) void api.cancelAgyLogin(loginID).catch(() => undefined);
    reset();
  });

  const importButton = document.querySelector<HTMLButtonElement>("#import-agy-json");
  const importFile = document.querySelector<HTMLInputElement>("#agy-account-json");
  importButton?.addEventListener("click", () => importFile?.click());
  importFile?.addEventListener("change", async () => {
    const file = importFile.files?.[0];
    importFile.value = "";
    if (!file || !importButton || importButton.disabled) return;
    if (file.size > maxTokenBytes) {
      importStatusText(t("agyAccounts.tooLarge"), true);
      return;
    }
    importButton.disabled = true;
    importStatusText(t("agyAccounts.importing"));
    try {
      const result = await api.importAgyAccount(await file.text());
      const counts = {created: result.created.length, updated: result.updated.length, failed: result.failed.length};
      const summary = t("agyAccounts.importSummary", counts);
      const details = result.failed.map(failure => t("agyAccounts.importRow", {
        index: failure.index,
        account: failure.email || t("agyAccounts.unknownEmail"),
        reason: importFailureMessage(failure.reason, failure.detail),
      }));
      const message = [summary, ...details].join(" ");
      importStatusText(message, counts.failed > 0);
      const wrote = counts.created + counts.updated > 0;
      if (wrote) {
        // The list refresh replaces the dialog, so stop the OAuth login only
        // after the JSON import actually wrote accounts. A failed import
        // leaves an in-progress login usable.
        cancelPendingLogin();
        await options.changed();
      }
      if (!counts.failed) {
        cancelPendingLogin();
        loginTerminal = true;
        dialog?.close();
        options.setMessage("notice", summary);
      } else if (wrote) {
        // The list refresh re-renders the page and closes the dialog, so the
        // per-row reasons also go to the persistent banner. An import that
        // wrote nothing stays in the dialog and keeps the OAuth login alive.
        options.setMessage("error", message);
      }
    } catch (error) {
      const code = (error as {code?: string} | null)?.code;
      const key = code === "agy_import_body_too_large" ? "agyAccounts.tooLarge" :
        code === "agy_import_invalid" ? "agyAccounts.invalidCockpit" : "agyAccounts.failed";
      importStatusText(t(key), true);
    } finally {
      importButton.disabled = false;
    }
  });

  document.querySelector<HTMLElement>("#import-local-agy-account")?.addEventListener("click", () => {
    const button = document.querySelector<HTMLElement>("#import-local-agy-account");
    status(t("agyAccounts.readingLocal"));
    if (button) button.setAttribute("disabled", "true");
    void api.importLocalAgyAccount().then(async () => {
      cancelPendingLogin();
      loginTerminal = true;
      dialog?.close();
      options.setMessage("notice", t("agyAccounts.localImported"));
      await options.changed();
    }).catch(error => {
      loginTerminal = false;
      status(errorMessage(errorCode(error)), true);
    }).finally(() => {
      if (button) button.removeAttribute("disabled");
    });
  });

  document.querySelector<HTMLElement>("#submit-agy-callback")?.addEventListener("click", () => {
    const button = document.querySelector<HTMLButtonElement>("#submit-agy-callback");
    const value = callback?.value.trim() || "";
    const label = labelInput?.value.trim() || "";
    if (!loginID || !value) {
      status(t("agyAccounts.needAuth"), true);
      return;
    }
    status(t("agyAccounts.submitting"));
    if (button) button.setAttribute("disabled", "true");
    void api.submitAgyCallback(loginID, value, label).then(async () => {
      loginTerminal = true;
      dialog?.close();
      options.setMessage("notice", t("agyAccounts.added"));
      await options.changed();
    }).catch(error => {
      const code = errorCode(error);
      if (code === "login_expired" || code === "login_cancelled") loginTerminal = true;
      status(errorMessage(code), true);
    }).finally(() => {
      if (button) button.removeAttribute("disabled");
    });
  });

  for (const button of document.querySelectorAll<HTMLButtonElement>("[data-delete-agy-account]")) {
    const id = button.dataset.deleteAgyAccount;
    if (!id) continue;
    button.addEventListener("click", async () => {
      if (!window.confirm(t("agyAccounts.confirmDelete"))) return;
      button.disabled = true;
      try {
        await api.deleteAgyAccount(id);
        options.setMessage("notice", t("agyAccounts.deleted"));
        await options.changed();
      } catch (error) {
        const code = (error as {code?: string} | null)?.code;
        options.setMessage("error", t(code === "agy_account_in_use" ? "agyAccounts.inUse" : "agyAccounts.failed"));
      } finally {
        button.disabled = false;
      }
    });
  }
}

function importFailureMessage(reason: string, detail?: string): string {
  switch (reason) {
    case "invalid":
      switch (detail) {
        case "duplicate_email": return t("agyAccounts.duplicateEmail");
        case "invalid_email": return t("agyAccounts.invalidEmail");
        case "invalid_refresh_token": return t("agyAccounts.invalidRefreshToken");
        default: return t("agyAccounts.invalidRow");
      }
    case "identity_mismatch": return t("agyAccounts.identityMismatch");
    case "identity_unverified": return t("agyAccounts.identityUnverified");
    case "agy_unavailable": return t("agyAccounts.agyUnavailable");
    case "refresh_failed": return t("agyAccounts.refreshFailed");
    case "account_busy": return t("agyAccounts.accountBusy");
    case "import_cancelled": return t("agyAccounts.importCancelled");
    default: return t("agyAccounts.failed");
  }
}
