import {api} from "./api.js";
import {icon} from "./icons.js";
import {t} from "./i18n.js";

type Provider = "Codex" | "Claude" | "agy";
type Account = {id: string; email?: string; host?: string; local_login?: boolean; account_id?: string};

function escape(value: string): string {
  return value.replaceAll("&", "&amp;").replaceAll("<", "&lt;").replaceAll(">", "&gt;").replaceAll('"', "&quot;");
}

export function accountAction(attributes: string, label: string, name: "refresh" | "swap", busy = false, disabled = false, title = label): string {
  return `<button type="button" class="icon-button" ${attributes} data-account-action="${name}" title="${escape(busy ? t(name === "swap" ? "agyAccounts.switching" : "accounts.busy") : title)}" aria-label="${escape(label)}" aria-busy="${busy}"${busy || disabled ? " disabled" : ""}>${icon(busy ? "spinner" : name, busy)}</button>`;
}

export function updateAction(button: HTMLButtonElement, name: "refresh" | "swap", label: string, busy: boolean, disabled = false): void {
  button.disabled = busy || disabled;
  button.setAttribute("aria-busy", String(busy));
  button.setAttribute("title", busy ? t(name === "swap" ? "agyAccounts.switching" : "accounts.busy") : label);
  button.innerHTML = icon(busy ? "spinner" : name, busy);
}

export function localBadge(account: Account): string {
  return account.local_login ? `<span class="status good" data-local-account="${escape(account.id)}">${t("agyAccounts.localLogin")}</span>` : "";
}

// Only expose a guide for CLIs without a reversible account switch. The
// owner signs in on the host. Checking the result only reloads account data.
function loginTarget(account: Account): string {
  return [account.email, account.account_id].filter(Boolean).join(" · ") || account.id;
}

export function loginGuide(provider: Provider, account: Account, disabled = false): string {
  if (account.local_login) return "";
  const target = loginTarget(account);
  return accountAction(`data-login-guide="${provider}" data-id="${escape(account.id)}" data-host="${escape(account.host || "")}" data-target="${escape(target)}"`,
    t("accounts.guide", {provider}), "swap", false, disabled);
}

export function bindLoginGuide(provider: Provider, changed: () => Promise<void>): void {
  for (const button of document.querySelectorAll<HTMLButtonElement>(`[data-login-guide="${provider}"]`)) {
    button.addEventListener("click", () => {
      const {host, target, id} = button.dataset;
      if (!id || !target || button.disabled || document.querySelector("#account-login-guide")) return;
      const command = provider === "Claude" ? "claude auth login" : provider === "Codex" ? "codex login" : "agy login";
      const dialog = document.createElement("dialog");
      dialog.id = "account-login-guide";
      dialog.setAttribute("aria-labelledby", "login-guide-title");
      dialog.innerHTML = `<div class="dialog-head"><h2 id="login-guide-title">${t("accounts.guide", {provider})}</h2></div>
        <div class="dialog-body"><p>${escape(t("accounts.impact", {host: host || t("accounts.host"), target, provider}))}</p>
        <code>${command}</code><p>${t("accounts.manual")}</p>
        <p role="status"></p><div class="dialog-actions"><button type="button" autofocus>${t("common.cancel")}</button>
        <button type="button" class="primary">${t("accounts.verify")}</button></div></div>`;
      const verify = dialog.querySelector<HTMLButtonElement>(".primary")!;
      const status = dialog.querySelector<HTMLElement>('[role="status"]')!;
      dialog.querySelector("button")!.onclick = () => dialog.close();
      let checked = false;
      dialog.onclose = () => {
        dialog.remove();
        if (checked) void changed().catch(() => undefined);
      };
      verify.onclick = async () => {
        if (verify.disabled) return;
        verify.disabled = true;
        status.textContent = t("accounts.busy");
        try {
          // Rendering is suspended while a modal is open. Check fresh
          // owner API data, then let the page re-render on close.
          const matches = (account: Account) => account.id === id && (account.host || "") === host && loginTarget(account) === target;
          let current: boolean;
          if (provider === "agy") {
            const result = await api.agyAccounts();
            current = result.local_login?.account_id === id && result.local_login.email === target && result.accounts.some(matches);
          } else {
            const result = await (provider === "Codex" ? api.codexAccounts() : api.claudeAccounts());
            current = result.accounts.some(account => account.local_login && matches(account));
          }
          checked = true;
          status.textContent = t(current ? "accounts.verified" : "accounts.unverified", {target});
        } catch {
          status.textContent = t("accounts.unverified");
        } finally {
          verify.disabled = false;
        }
      };
      document.body.append(dialog);
      dialog.showModal();
    });
  }
}
