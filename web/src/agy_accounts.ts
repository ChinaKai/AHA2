import {api} from "./api.js";
import {formatDateTime} from "./date_time.js";
import {icon} from "./icons.js";
import {t} from "./i18n.js";
import type {AgyAccount} from "./types.js";

const maxTokenBytes = 256 * 1024;

function escapeHTML(value: string): string {
  return value.replaceAll("&", "&amp;").replaceAll("<", "&lt;").replaceAll(">", "&gt;").replaceAll('"', "&quot;").replaceAll("'", "&#039;");
}

export type AgyImportFeedback = {
  kind: "pending" | "error" | "success";
  message: string;
  details?: string[];
};

export function renderAgyAccounts(accounts: AgyAccount[], feedback: AgyImportFeedback | null): string {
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
  const disabled = feedback?.kind === "pending" ? "disabled" : "";
  const result = feedback ? `<div class="banner ${feedback.kind === "pending" ? "" : feedback.kind}" role="${feedback.kind === "error" ? "alert" : "status"}">
    ${escapeHTML(feedback.message)}
    ${feedback.details?.length ? `<ul>${feedback.details.map(detail => `<li>${escapeHTML(detail)}</li>`).join("")}</ul>` : ""}
  </div>` : "";
  return `<section class="panel agy-account-panel">
    <div class="panel-head"><strong>${t("agyAccounts.title")}</strong><div class="row-actions agy-account-actions">
      <button type="button" id="import-agy-file" ${disabled}>${icon("plus")}${t("agyAccounts.importFile")}</button>
      <input type="file" id="agy-account-file" accept=".json,application/json" hidden ${disabled}>
    </div></div>
    ${rows || `<div class="empty">${t("agyAccounts.empty")}</div>`}
    <p class="agy-account-help field-help">${t("agyAccounts.cockpitHelp")}</p>
    ${result}
  </section>`;
}

export function bindAgyAccounts(options: {
  changed: () => Promise<void>;
  setMessage: (kind: "notice" | "error", message: string) => void;
  setImportFeedback: (feedback: AgyImportFeedback) => void;
}): void {
  const fileInput = document.querySelector<HTMLInputElement>("#agy-account-file");
  const fileButton = document.querySelector<HTMLButtonElement>("#import-agy-file");
  fileButton?.addEventListener("click", () => fileInput?.click());
  fileInput?.addEventListener("change", async () => {
    const file = fileInput.files?.[0];
    fileInput.value = "";
    if (!file) return;
    if (file.size > maxTokenBytes) {
      options.setImportFeedback({kind: "error", message: t("agyAccounts.tooLarge")});
      return;
    }

    options.setImportFeedback({kind: "pending", message: t("agyAccounts.importing")});
    try {
      const result = await api.importAgyAccount(await file.text());
      const counts = {created: result.created.length, updated: result.updated.length, failed: result.failed.length};
      options.setImportFeedback({
        kind: counts.failed ? "error" : "success",
        message: t("agyAccounts.importSummary", counts),
        details: result.failed.map(failure => t("agyAccounts.importRow", {
          index: failure.index,
          account: failure.email || t("agyAccounts.unknownEmail"),
          reason: importFailureMessage(failure.reason, failure.detail),
        })),
      });
      if (counts.created || counts.updated) await options.changed();
    } catch (error) {
      const code = (error as {code?: string} | null)?.code;
      const key = code === "agy_import_body_too_large" ? "agyAccounts.tooLarge" :
        code === "agy_import_invalid" ? "agyAccounts.invalidCockpit" : "agyAccounts.failed";
      options.setImportFeedback({kind: "error", message: t(key)});
    }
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
