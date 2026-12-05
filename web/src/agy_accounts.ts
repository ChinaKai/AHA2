import {api} from "./api.js";
import {formatDateTime} from "./date_time.js";
import {icon} from "./icons.js";
import {t} from "./i18n.js";
import type {AgyAccount, AgyLogin} from "./types.js";

const maxTokenBytes = 256 * 1024;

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

export function renderAgyAccounts(accounts: AgyAccount[]): string {
  const rows = accounts.map(account => {
    const id = escapeHTML(account.id);
    const label = escapeHTML(account.label || account.email);
    const email = account.label && account.label !== account.email ? escapeHTML(account.email) : "";
    const used = account.last_used_at ? t("agyAccounts.lastUsed", {time: formatDateTime(account.last_used_at)}) : "";
    return `<article class="agy-account-row">
      <div class="agy-account-detail"><strong>${label}</strong>${email ? `<small>${email}</small>` : ""}${used ? `<small>${escapeHTML(used)}</small>` : ""}</div>
      <span class="status ${account.credential_configured ? "good" : "warn"}">${t(account.credential_configured ? "agyAccounts.ready" : "agyAccounts.missing")}</span>
      <button type="button" class="icon-button" data-delete-agy-account="${id}" title="${t("agyAccounts.delete")}" aria-label="${t("agyAccounts.delete")}">${icon("close")}</button>
    </article>`;
  }).join("");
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
  changed: () => Promise<void>;
  setMessage: (kind: "notice" | "error", message: string) => void;
}): void {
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
