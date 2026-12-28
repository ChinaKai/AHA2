import {api} from "./api.js";
import {icon} from "./icons.js";
import {t} from "./i18n.js";

type Provider = "Codex" | "Claude" | "agy";
type Account = {id: string; email?: string; host?: string; local_login?: boolean; account_id?: string; org_name?: string};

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

export function loginGuide(provider: Provider, account: Account, disabled = false): string {
  if (account.local_login) return "";
  const scope = account.account_id || account.org_name || "";
  return accountAction(`data-login-guide="${provider}" data-id="${escape(account.id)}" data-host="${escape(account.host || "")}" data-email="${escape(account.email || "")}" data-scope="${escape(scope)}"`,
    t(provider === "agy" ? "accounts.guide" : "accounts.switch", {provider}), "swap", false, disabled);
}

function hostError(code: string): string {
  switch (code) {
    case "host_login_recovery_unknown": return "accounts.recovery";
    case "host_login_restored": return "accounts.restored";
    case "host_login_unsupported": return "accounts.unsupported";
    case "host_login_busy": return "accounts.busyLogin";
    case "host_login_mismatch": return "accounts.mismatch";
    case "host_login_no_desktop": return "accounts.noDesktop";
    case "host_login_unavailable": return "accounts.noCLI";
    case "host_login_interrupted": return "accounts.interrupted";
    case "host_login_failed": return "accounts.failed";
    case "host_login_target_changed":
    case "host_login_confirmation_invalid": return "accounts.changed";
    default: return "accounts.unverified";
  }
}

export function bindLoginGuide(provider: Provider, changed: () => Promise<void>): void {
  for (const button of document.querySelectorAll<HTMLButtonElement>(`[data-login-guide="${provider}"]`)) {
    button.addEventListener("click", () => {
      const {host = "", email = "", scope = "", id = ""} = button.dataset;
      if (!id || button.disabled || document.querySelector("#account-login-guide")) return;
      const manual = provider === "agy";
      const target = [email, scope].filter(Boolean).join(" · ") || id;
      const command = provider === "Claude" ? "claude auth login" : provider === "Codex" ? "codex login" : "agy login";
      const dialog = document.createElement("dialog");
      dialog.id = "account-login-guide";
      dialog.setAttribute("aria-labelledby", "login-guide-title");
      dialog.innerHTML = `<div class="dialog-head"><h2 id="login-guide-title">${escape(t(manual ? "accounts.guide" : "accounts.switch", {provider}))}</h2></div>
        <div class="dialog-body"><p>${escape(t("accounts.impact", {host: host || t("accounts.host"), target, provider}))}</p>
        ${manual ? "" : `<p data-impact></p><p data-current></p>`}
        <p role="status"></p><div data-fallback hidden><code>${command}</code><p>${t("accounts.manual")}</p></div>
        <div class="dialog-actions"><button type="button" autofocus>${t("common.cancel")}</button>
        <button type="button" data-verify>${t("accounts.verify")}</button>
        ${manual ? "" : `<button type="button" class="primary" hidden data-authorize>${t("accounts.authorize")}</button>`}</div></div>`;
      const close = dialog.querySelector<HTMLButtonElement>("button")!;
      const verify = dialog.querySelector<HTMLButtonElement>("[data-verify]")!;
      const authorize = dialog.querySelector<HTMLButtonElement>("[data-authorize]");
      const status = dialog.querySelector<HTMLElement>('[role="status"]')!;
      const fallback = dialog.querySelector<HTMLElement>("[data-fallback]")!;
      fallback.hidden = !manual;
      const incomplete = !manual && (!host || !email || (provider === "Codex" && !scope));
      if (incomplete) {
        status.textContent = t("accounts.unverified");
        verify.disabled = true;
        if (authorize) authorize.disabled = true;
      }
      let mode: "switch" | "enroll" | "authorize" | undefined;
      let confirmation: string | undefined;
      let active: AbortController | undefined;
      let reload = false;
      const stop = () => {
        active?.abort();
        active = undefined;
      };
      const busy = (pending: boolean) => {
        verify.disabled = pending;
        if (authorize) authorize.disabled = pending;
        dialog.setAttribute("aria-busy", String(pending));
        close.textContent = t(pending ? "common.cancel" : "accounts.close");
      };
      close.onclick = () => {
        if (!active) return dialog.close();
        stop();
        busy(false);
        status.textContent = t(mode === "switch" || mode === "enroll" ? "accounts.recovery" : "accounts.interrupted");
      };
      dialog.oncancel = event => {
        if (active && (mode === "switch" || mode === "enroll")) {
          event.preventDefault();
          close.click();
        } else stop();
      };
      dialog.onclose = () => {
        stop();
        dialog.remove();
        if (reload) void changed().catch(() => undefined);
      };
      const run = async (action: "preview" | "switch" | "enroll" | "authorize" | "verify") => {
        const start = action !== "preview" && action !== "verify";
        if (active || incomplete || !dialog.open || (start && (!authorize || authorize.hidden))) return;
        const request = active = new AbortController();
        if (action !== "preview") reload = true;
        if (start && mode !== "authorize" && authorize) authorize.hidden = true;
        busy(true);
        status.textContent = t(action === "switch" ? "agyAccounts.switching" : start ? "accounts.pending" : "accounts.checking");
        try {
          let current = false;
          if (provider === "agy") {
            const result = await api.agyAccounts();
            current = result.local_login?.account_id === id && result.local_login.email === email &&
              result.accounts.some(account => account.id === id && (account.host || "") === host && account.email === email);
          } else {
            const result = await api.hostLogin(provider, id, host, email, scope, action, request.signal, start ? confirmation : undefined);
            if (active !== request || !dialog.open) return;
            if (action === "preview" && authorize) {
              mode = result.mode;
              confirmation = result.confirmation;
              if (mode !== "authorize" && (!confirmation || (mode !== "switch" && mode !== "enroll"))) throw new Error();
              const legacy = mode === "authorize";
              dialog.querySelector<HTMLElement>("[data-impact]")!.textContent = t(legacy ? "accounts.approval" : "accounts.profileImpact", {provider});
              dialog.querySelector<HTMLElement>("[data-current]")!.textContent = legacy ? "" : result.current ? t("accounts.current", {current: result.current}) : t("accounts.signedOut");
              status.textContent = mode === "switch" ? "" : t(legacy ? "accounts.legacy" : "accounts.enroll");
              authorize.textContent = t(mode === "switch" ? "accounts.confirmSwitch" : "accounts.authorize");
              authorize.hidden = false;
              return;
            }
            current = result.verified === true && result.account_id === id;
          }
          if (active !== request || !dialog.open) return;
          status.textContent = t(current ? "accounts.verified" : "accounts.unverified", {target});
          if (current && authorize) authorize.hidden = true;
        } catch (error) {
          if (active !== request || !dialog.open) return;
          const code = (error as {code?: string})?.code || "";
          const uncertain = start && mode !== "authorize" && (!code || code === "host_login_interrupted");
          status.textContent = t(uncertain ? "accounts.recovery" : hostError(code));
          if (["host_login_no_desktop", "host_login_unavailable", "host_login_unsupported"].includes(code)) {
            fallback.hidden = false;
            if (authorize) authorize.hidden = true;
          }
        } finally {
          if (active === request) {
            active = undefined;
            busy(false);
          }
        }
      };
      verify.onclick = () => void run("verify");
      if (authorize) authorize.onclick = () => { if (mode) void run(mode); };
      document.body.append(dialog);
      dialog.showModal();
      if (!manual && !incomplete) void run("preview");
    });
  }
}
