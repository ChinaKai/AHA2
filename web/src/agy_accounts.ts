import {api} from "./api.js";
import {formatDateTime} from "./date_time.js";
import {icon} from "./icons.js";
import {t} from "./i18n.js";
import type {AgyAccount} from "./types.js";

const maxTokenBytes = 128 * 1024;

function escapeHTML(value: string): string {
  return value.replaceAll("&", "&amp;").replaceAll("<", "&lt;").replaceAll(">", "&gt;").replaceAll('"', "&quot;").replaceAll("'", "&#039;");
}

export function renderAgyAccounts(accounts: AgyAccount[], localImport: boolean | null): string {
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
    <div class="panel-head"><strong>${t("agyAccounts.title")}</strong><div class="row-actions agy-account-actions">
      ${localImport ? `<button type="button" id="import-local-agy-account">${t("agyAccounts.importLocal")}</button>` : ""}
      <button type="button" id="import-agy-file">${icon("plus")}${t("agyAccounts.importFile")}</button>
      <input type="file" id="agy-account-file" hidden>
    </div></div>
    ${rows || `<div class="empty">${t("agyAccounts.empty")}</div>`}
    ${localImport === false ? `<p class="agy-account-help field-help">${t("agyAccounts.windows")}</p>` : ""}
  </section>`;
}

export function bindAgyAccounts(options: {
  changed: () => Promise<void>;
  setMessage: (kind: "notice" | "error", message: string) => void;
}): void {
  const fileInput = document.querySelector<HTMLInputElement>("#agy-account-file");
  const fileButton = document.querySelector<HTMLButtonElement>("#import-agy-file");
  const localButton = document.querySelector<HTMLButtonElement>("#import-local-agy-account");
  const buttons = [...document.querySelectorAll<HTMLButtonElement>(".agy-account-panel button")];
  async function perform(action: () => Promise<unknown>, success: string): Promise<void> {
    buttons.forEach(button => { button.disabled = true; });
    try {
      await action();
      options.setMessage("notice", t(success));
      await options.changed();
    } catch (error) {
      const code = (error as {code?: string} | null)?.code;
      const message = error instanceof Error ? error.message : "";
      const key = code === "agy_account_in_use" ? "agyAccounts.inUse" :
        code === "agy_import_body_too_large" ? "agyAccounts.tooLarge" :
        code === "agy_import_failed" && message.startsWith("invalid agy token JSON") ? "agyAccounts.invalidToken" :
        code === "agy_import_failed" && message.includes("local agy token file") ? "agyAccounts.localRead" :
        "agyAccounts.failed";
      options.setMessage("error", t(key, {detail: message}));
    } finally {
      buttons.forEach(button => { button.disabled = false; });
    }
  }
  fileButton?.addEventListener("click", () => fileInput?.click());
  fileInput?.addEventListener("change", () => {
    const file = fileInput.files?.[0];
    fileInput.value = "";
    if (!file) return;
    if (file.size > maxTokenBytes) {
      options.setMessage("error", t("agyAccounts.tooLarge"));
      return;
    }
    void perform(async () => api.importAgyAccount(await file.text()), "agyAccounts.imported");
  });
  localButton?.addEventListener("click", () => void perform(() => api.importLocalAgyAccount(), "agyAccounts.imported"));
  for (const button of buttons) {
    const id = button.dataset.deleteAgyAccount;
    if (!id) continue;
    button.addEventListener("click", () => {
      if (window.confirm(t("agyAccounts.confirmDelete"))) {
        void perform(() => api.deleteAgyAccount(id), "agyAccounts.deleted");
      }
    });
  }
}
