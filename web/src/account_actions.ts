import {api} from "./api.js";
import {icon} from "./icons.js";
import {t} from "./i18n.js";
import type {LocalLoginStatus} from "./types.js";

type Provider = "Codex" | "Claude" | "agy";
type Account = {
  id: string;
  label?: string;
  email?: string;
  host?: string;
  host_os?: string;
  host_user?: string;
  local_login?: boolean;
  account_id?: string;
  org_name?: string;
  credential_configured?: boolean;
  status?: string;
};

type SwitchSnapshot = {
  host: string;
  hostOS: string;
  hostUser: string;
  localLogin?: LocalLoginStatus;
  switchToken: string;
  expiresAtMs?: number;
  targetEmail: string;
  targetScope: string;
  targetMissing: boolean;
  alreadyLocal: boolean;
};

function escape(value: string): string {
  return value.replaceAll("&", "&amp;").replaceAll("<", "&lt;").replaceAll(">", "&gt;").replaceAll('"', "&quot;");
}

function formatHostOS(os: string): string {
  switch (os.toLowerCase()) {
    case "darwin": return "macOS";
    case "windows": return "Windows";
    case "linux": return "Linux";
    default: return os || "—";
  }
}

function formatLocalState(localLogin?: LocalLoginStatus): string {
  if (!localLogin) return t("accounts.switchStateUnknown");
  const account = [localLogin.email, localLogin.scope].filter(Boolean).join(" · ") || localLogin.account_id || "";
  switch (localLogin.state) {
    case "none": return t("accounts.switchStateNone");
    case "matched": return t("accounts.switchStateMatched", {account: account || t("agyAccounts.localLogin")});
    case "unmanaged": return t("accounts.switchStateUnmanaged", {account: account || t("agyAccounts.localUnimported")});
    case "unsupported": return t("accounts.switchStateUnsupported", {store: localLogin.store || "unknown"});
    default: return t("accounts.switchStateUnknown");
  }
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

const switchedPendingRefresh = new Set<string>();

function clearSwitchedPendingRefresh(provider: Provider): void {
  const prefix = `${provider}:`;
  for (const key of switchedPendingRefresh) {
    if (key.startsWith(prefix)) switchedPendingRefresh.delete(key);
  }
}

export function localBadge(account: Account): string {
  return account.local_login ? `<span class="status good" data-local-account="${escape(account.id)}">${t("agyAccounts.localLogin")}</span>` : "";
}

export function loginGuide(provider: Provider, account: Account, disabled = false): string {
  const key = `${provider}:${account.id}`;
  if (account.local_login) {
    switchedPendingRefresh.delete(key);
    return "";
  }
  const scope = account.account_id || account.org_name || "";
  const unavailable = provider !== "agy" && (account.credential_configured === false || (provider === "Claude" && account.status !== undefined && account.status !== "ready"));
  return accountAction(
    `data-login-guide="${provider}" data-id="${escape(account.id)}" data-host="${escape(account.host || "")}" data-host-os="${escape(account.host_os || "")}" data-host-user="${escape(account.host_user || "")}" data-email="${escape(account.email || "")}" data-scope="${escape(scope)}" data-label="${escape(account.label || "")}"`,
    t(provider === "agy" ? "accounts.guide" : "accounts.switch", {provider}),
    "swap",
    false,
    disabled || unavailable || switchedPendingRefresh.has(key),
  );
}

function switchErrorKey(code: string): string {
  switch (code) {
    case "local_switch_busy":
    case "host_login_busy": return "accounts.busyLogin";
    case "local_switch_expired": return "accounts.switchExpired";
    case "local_login_changed":
    case "local_switch_target_changed":
    case "local_switch_confirmation_invalid":
    case "host_login_target_changed":
    case "host_login_confirmation_invalid": return "accounts.changed";
    case "local_switch_incomplete_credential": return "accounts.switchIncomplete";
    case "local_switch_corrupt_config": return "accounts.switchCorruptConfig";
    case "local_switch_unsupported": return "accounts.switchUnsupported";
    case "local_switch_write_failed": return "accounts.switchWriteFailed";
    case "local_switch_verify_failed": return "accounts.switchVerifyFailed";
    case "local_switch_rollback_failed": return "accounts.switchRollbackFailed";
    case "local_switch_cancelled":
    case "host_login_interrupted": return "accounts.interrupted";
    default: return "accounts.switchFailed";
  }
}

export function bindLoginGuide(
  provider: Provider,
  changed: (operation?: "switch-local") => Promise<void>,
  notify?: (kind: "notice" | "error", message: string) => void,
): void {
  for (const button of document.querySelectorAll<HTMLButtonElement>(`[data-login-guide="${provider}"]`)) {
    button.addEventListener("click", () => {
      const {host = "", hostOs = "", hostUser = "", email = "", scope = "", id = "", label = ""} = button.dataset;
      if (!id || button.disabled || document.querySelector("#account-login-guide")) return;
      const manual = provider === "agy";
      const target = [email || label, scope].filter(Boolean).join(" · ") || id;
      const dialog = document.createElement("dialog");
      dialog.id = "account-login-guide";
      dialog.setAttribute("aria-labelledby", "login-guide-title");

      if (manual) {
        dialog.innerHTML = `<div class="dialog-head"><h2 id="login-guide-title">${escape(t("accounts.guide", {provider}))}</h2></div>
          <div class="dialog-body"><p>${escape(t("accounts.impact", {host: host || t("accounts.host"), target, provider}))}</p>
          <p role="status"></p><div data-fallback><code>agy login</code><p>${t("accounts.manual")}</p></div>
          <div class="dialog-actions"><button type="button" autofocus>${t("common.cancel")}</button>
          <button type="button" data-verify>${t("accounts.verify")}</button></div></div>`;
        const close = dialog.querySelector<HTMLButtonElement>("button")!;
        const verify = dialog.querySelector<HTMLButtonElement>("[data-verify]")!;
        const status = dialog.querySelector<HTMLElement>('[role="status"]')!;
        let active: AbortController | undefined;
        let reload = false;
        const stop = () => { active?.abort(); active = undefined; };
        const busy = (pending: boolean) => {
          verify.disabled = pending;
          dialog.setAttribute("aria-busy", String(pending));
          close.textContent = t(pending ? "common.cancel" : "accounts.close");
        };
        close.onclick = () => {
          if (!active) return dialog.close();
          stop();
          busy(false);
          status.textContent = t("accounts.interrupted");
        };
        dialog.oncancel = () => stop();
        dialog.onclose = () => {
          stop();
          dialog.remove();
          if (reload) void changed().catch(() => undefined);
        };
        verify.onclick = async () => {
          if (active || !dialog.open) return;
          const request = active = new AbortController();
          reload = true;
          busy(true);
          status.textContent = t("accounts.busy");
          try {
            const result = await api.agyAccounts();
            const current = result.local_login?.account_id === id && result.local_login.email === email &&
              result.accounts.some(account => account.id === id && (account.host || "") === host && account.email === email);
            if (active !== request || !dialog.open) return;
            status.textContent = t(current ? "accounts.verified" : "accounts.unverified", {target});
          } catch (error) {
            if (active !== request || !dialog.open) return;
            const code = (error as {code?: string})?.code || "";
            status.textContent = t(switchErrorKey(code));
          } finally {
            if (active === request) {
              active = undefined;
              busy(false);
            }
          }
        };
        document.body.append(dialog);
        dialog.showModal();
        return;
      }

      dialog.innerHTML = `<div class="dialog-head"><h2 id="login-guide-title">${escape(t("accounts.switch", {provider}))}</h2></div>
        <div class="dialog-body">
          <dl class="switch-summary" data-switch-summary>
            <div><dt>${escape(t("accounts.switchHostLabel"))}</dt><dd data-switch-host>${escape(host || t("accounts.host"))}</dd></div>
            <div><dt>${escape(t("accounts.switchOSLabel"))}</dt><dd data-switch-os>${escape(formatHostOS(hostOs))}</dd></div>
            <div><dt>${escape(t("accounts.switchUserLabel"))}</dt><dd data-switch-user>${escape(hostUser || "—")}</dd></div>
            <div><dt>${escape(t("accounts.switchTargetLabel"))}</dt><dd data-switch-target>${escape(target)}</dd></div>
            <div><dt>${escape(t("accounts.switchCurrentLabel"))}</dt><dd data-switch-current>${escape(t("accounts.switchLoading"))}</dd></div>
          </dl>
          <p>${escape(t("accounts.approval", {provider}))}</p>
          ${provider === "Claude" ? `<p class="field-help">${escape(t("accounts.claudeRefreshRisk"))}</p>` : ""}
          <p role="status"></p>
          <div class="dialog-actions">
            <button type="button" data-close-dialog autofocus>${t("common.cancel")}</button>
            <button type="button" data-verify>${t("accounts.switchRefreshStatus")}</button>
            <button type="button" class="primary" data-authorize disabled>${t("accounts.authorize")}</button>
          </div>
        </div>`;

      const close = dialog.querySelector<HTMLButtonElement>("[data-close-dialog]")!;
      const verify = dialog.querySelector<HTMLButtonElement>("[data-verify]")!;
      const authorize = dialog.querySelector<HTMLButtonElement>("[data-authorize]")!;
      const status = dialog.querySelector<HTMLElement>('[role="status"]')!;
      const hostNode = dialog.querySelector<HTMLElement>("[data-switch-host]")!;
      const osNode = dialog.querySelector<HTMLElement>("[data-switch-os]")!;
      const userNode = dialog.querySelector<HTMLElement>("[data-switch-user]")!;
      const targetNode = dialog.querySelector<HTMLElement>("[data-switch-target]")!;
      const currentNode = dialog.querySelector<HTMLElement>("[data-switch-current]")!;

      let snapshot: SwitchSnapshot | undefined;
      let active: AbortController | undefined;
      let reloadOnClose = false;
      let expiryTimer: ReturnType<typeof setTimeout> | undefined;

      const clearExpiry = () => {
        if (expiryTimer !== undefined) {
          clearTimeout(expiryTimer);
          expiryTimer = undefined;
        }
      };
      const stop = () => {
        clearExpiry();
        active?.abort();
        active = undefined;
      };
      const isExpired = (snap?: SwitchSnapshot): boolean =>
        Boolean(snap?.expiresAtMs && Date.now() >= snap.expiresAtMs);

      const syncButtons = (pending: boolean) => {
        dialog.setAttribute("aria-busy", String(pending));
        verify.disabled = pending;
        const canConfirm = !pending && Boolean(
          snapshot &&
          !snapshot.targetMissing &&
          !snapshot.alreadyLocal &&
          snapshot.host &&
          snapshot.hostOS &&
          snapshot.hostUser &&
          snapshot.switchToken &&
          snapshot.localLogin?.switchable !== false &&
          !isExpired(snapshot) &&
          (provider !== "Codex" || (snapshot.targetEmail && snapshot.targetScope)),
        );
        authorize.disabled = !canConfirm;
        authorize.setAttribute("aria-busy", String(pending));
        close.textContent = t(pending ? "common.cancel" : "accounts.close");
      };

      const loadSnapshot = async () => {
        if (active || !dialog.open) return;
        clearExpiry();
        const request = active = new AbortController();
        syncButtons(true);
        status.textContent = t("accounts.switchLoading");
        try {
          const response = provider === "Codex" ? await api.codexAccounts() : await api.claudeAccounts(true);
          if (active !== request || !dialog.open) return;
          const liveAccount = response.accounts.find(item => item.id === id);
          const liveEmail = liveAccount?.email || email;
          const liveScope = provider === "Codex"
            ? (liveAccount && "account_id" in liveAccount ? liveAccount.account_id || "" : scope)
            : (liveAccount && "org_name" in liveAccount ? liveAccount.org_name || "" : scope);
          const liveTarget = [liveEmail || liveAccount?.label || label, liveScope].filter(Boolean).join(" · ") || id;
          const expiresAtMs = response.switch_token_expires_at ? Date.parse(response.switch_token_expires_at) : undefined;
          snapshot = {
            host: response.host || host,
            hostOS: response.host_os || hostOs,
            hostUser: response.host_user || hostUser,
            localLogin: response.local_login,
            switchToken: response.switch_token || "",
            expiresAtMs: expiresAtMs && Number.isFinite(expiresAtMs) ? expiresAtMs : undefined,
            targetEmail: liveEmail,
            targetScope: liveScope,
            targetMissing: !liveAccount || !liveAccount.credential_configured || (provider === "Claude" && liveAccount.status !== "ready"),
            alreadyLocal: Boolean(liveAccount?.local_login),
          };
          hostNode.textContent = snapshot.host || t("accounts.host");
          osNode.textContent = formatHostOS(snapshot.hostOS);
          userNode.textContent = snapshot.hostUser || "—";
          targetNode.textContent = liveTarget;
          currentNode.textContent = formatLocalState(snapshot.localLogin);

          if (snapshot.targetMissing) {
            status.textContent = t("accounts.changed");
          } else if (snapshot.alreadyLocal) {
            status.textContent = t("accounts.switchAlreadyLocal", {provider, target: liveTarget});
          } else if (snapshot.localLogin?.switchable === false) {
            status.textContent = t(
              snapshot.localLogin.reason === "claude_local_config_corrupt"
                ? "accounts.switchCorruptConfig"
                : "accounts.switchUnsupported",
            );
          } else if (isExpired(snapshot)) {
            status.textContent = t("accounts.switchExpired");
          } else {
            status.textContent = "";
            if (snapshot.expiresAtMs) {
              const remaining = Math.max(0, snapshot.expiresAtMs - Date.now());
              expiryTimer = setTimeout(() => {
                if (!dialog.open || active) return;
                status.textContent = t("accounts.switchExpired");
                syncButtons(false);
              }, remaining);
            }
          }
        } catch (error) {
          if (active !== request || !dialog.open) return;
          const code = (error as {code?: string})?.code || "";
          status.textContent = t(switchErrorKey(code));
          snapshot = undefined;
        } finally {
          if (active === request) {
            active = undefined;
            syncButtons(false);
          }
        }
      };

      const submitSwitch = async () => {
        if (active || !dialog.open || !snapshot) return;
        if (isExpired(snapshot)) {
          status.textContent = t("accounts.switchExpired");
          syncButtons(false);
          return;
        }
        clearExpiry();
        const request = active = new AbortController();
        reloadOnClose = true;
        syncButtons(true);
        status.textContent = t("accounts.pending");
        const snap = snapshot;
        const liveTarget = targetNode.textContent || target;
        try {
          const result = await api.switchLocalAccount(provider, id, {
            host: snap.host,
            host_os: snap.hostOS,
            host_user: snap.hostUser,
            email: snap.targetEmail,
            scope: snap.targetScope,
            local_state: snap.localLogin?.state || "",
            switch_token: snap.switchToken,
            confirmed: true,
          }, request.signal);
          if (active !== request || !dialog.open) return;
          if (result.account_id !== id) {
            status.textContent = t("accounts.unverified");
            snapshot = undefined;
            return;
          }
          reloadOnClose = false;
          try {
            await changed("switch-local");
          } catch {
            if (active !== request) return;
            snapshot = undefined;
            switchedPendingRefresh.add(`${provider}:${id}`);
            button.disabled = true;
            const refreshFailed = t("accounts.switchRefreshFailed", {provider, target: liveTarget});
            notify?.("error", refreshFailed);
            for (const live of document.querySelectorAll<HTMLButtonElement>(`[data-login-guide="${provider}"]`)) {
              if (live.dataset.id === id) live.disabled = true;
            }
            if (dialog.open) {
              status.textContent = refreshFailed;
              authorize.hidden = true;
            }
            return;
          }
          if (active !== request) return;
          clearSwitchedPendingRefresh(provider);
          notify?.("notice", t(result.switched ? "accounts.switched" : "accounts.switchAlreadyLocal", {provider, target: liveTarget}));
          dialog.close();
        } catch (error) {
          if (active !== request || !dialog.open) return;
          const code = (error as {code?: string})?.code || "";
          status.textContent = t(switchErrorKey(code));
          if (["local_switch_expired", "local_login_changed", "local_switch_target_changed", "local_switch_confirmation_invalid"].includes(code)) {
            // Require a fresh status snapshot before another confirmation attempt.
            snapshot = undefined;
          }
        } finally {
          if (active === request) {
            active = undefined;
            syncButtons(false);
          }
        }
      };

      close.onclick = () => {
        if (!active) return dialog.close();
        stop();
        syncButtons(false);
        status.textContent = t("accounts.interrupted");
      };
      dialog.oncancel = () => stop();
      dialog.onclose = () => {
        stop();
        dialog.remove();
        if (reloadOnClose) void changed().catch(() => undefined);
      };
      verify.onclick = () => void loadSnapshot();
      authorize.onclick = () => void submitSwitch();
      document.body.append(dialog);
      dialog.showModal();
      void loadSnapshot();
    });
  }
}
