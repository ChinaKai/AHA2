import {accountAction, bindLoginGuide, localBadge, loginGuide} from "./account_actions.js";
import {api} from "./api.js";
import {formatDateTime} from "./date_time.js";
import {icon} from "./icons.js";
import {currentLocale, t} from "./i18n.js";
import type {ClaudeAccount, ClaudeUsageWindow} from "./types.js";

const base = "/api/v1/claude-accounts";
const maxImportFileBytes = 256 * 1024;
const escapeHTML = (value: string) => value.replace(/[&<>"']/g, char => ({
  "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;",
})[char]!);

type Login = {
  id: string;
  status: "starting" | "awaiting_callback" | "verifying" | "succeeded" | "failed" | "cancelled" | "expired";
  authorization_url?: string;
  error_code?: string;
  account?: ClaudeAccount;
};

const pendingActions = new Map<string, string>();
// Wait for a stale start response so its session can be cancelled before starting another login.
let loginRequests = Promise.resolve();
const restartHelp = "请关闭弹窗后重新添加账号。";

function accountError(error: unknown): string {
  switch ((error as {code?: string})?.code) {
    case "claude_native_cli_required": return "托管 Claude 账号需要原生 claude CLI，不能使用 claude-share。";
    case "claude_local_login_unavailable": return "AHA 主机上的 Claude Code 没有可导入的本机登录。";
    case "claude_account_in_use": return t("accounts.inUse");
    case "claude_account_deletion_pending": return "该 Claude 账号正在删除，请在删除完成后重试。";
    case "claude_account_unavailable": return "该 Claude 账号已不可用。";
    case "claude_login_limit": return "已有太多登录正在进行。";
    case "claude_login_not_accepting_callback": return "当前登录已无法接收授权码。";
    default: return "操作失败，请检查账号凭据或重试。";
  }
}

function quotaError(message: string): string {
  if (/^额度查询过于频繁，请稍后重试(（\d+ 秒后）)?$/.test(message)) {
    return currentLocale() === "zh-CN" ? message : t("accounts.limited");
  }
  if (/已过期|拒绝了当前|重新登录/.test(message)) return t("accounts.invalid");
  if (message.includes("无法连接")) return t("accounts.network");
  if (message.includes("user:profile")) return t("accounts.scope");
  return t("accounts.claudeFailed");
}

function accountReady(account: ClaudeAccount): boolean {
  return account.credential_configured && account.status === "ready";
}

function usageRow(label: string, window?: ClaudeUsageWindow): string {
  if (!window || !Number.isFinite(window.remaining_percent)) return "";
  const remaining = Math.max(0, Math.min(100, window.remaining_percent));
  const percent = Number(remaining.toFixed(2));
  const tone = remaining <= 10 ? "bad" : remaining <= 30 ? "warn" : "good";
  const reset = formatDateTime(window.resets_at, "minute").slice(5);
  const safeLabel = escapeHTML(label);
  return `<div class="codex-limit-row ${tone}">
    <span>${safeLabel}</span><progress max="100" value="${remaining}" aria-label="${t("accounts.bar", {label: safeLabel, percent})}"></progress>
    <strong>${t("accounts.remaining", {percent})}</strong>${reset ? `<small>${t("accounts.reset", {time: escapeHTML(reset)})}</small>` : ""}
  </div>`;
}

export function renderClaudeAccounts(accounts: ClaudeAccount[]): string {
  const rows = accounts.filter(account => account.status !== "deleted").map(account => {
    const pending = pendingActions.get(account.id);
    const disabled = pending ? " disabled" : "";
    const ready = accountReady(account);
    const title = account.label.trim() || account.email || account.id;
    const email = account.email !== title ? account.email : "";
    const lastUsed = formatDateTime(account.last_used_at, "minute");
    const subtitle = escapeHTML([email, lastUsed && t("accounts.used", {time: lastUsed})].filter(Boolean).join(" · "));
    const lastRefresh = formatDateTime(account.usage_updated_at, "minute");
    const refreshLabel = t("accounts.claude");
    const refreshTitle = `${refreshLabel} · ${lastRefresh ? t("accounts.last", {time: lastRefresh}) : t("accounts.never")}`;
    const usage = account.usage;
    const seen = new Set<string>();
    const modelLimits = (usage?.model_limits ?? []).map(limit => {
      const key = limit.display_name.toLowerCase();
      if (seen.has(key)) return "";
      const row = usageRow(limit.display_name, limit);
      if (row) seen.add(key);
      return row;
    }).join("");
    const limits = usageRow(t("accounts.five"), usage?.five_hour) + usageRow(t("accounts.weekly"), usage?.seven_day)
      + modelLimits
      + (seen.has("opus") ? "" : usageRow("Opus", usage?.seven_day_opus))
      + (seen.has("sonnet") ? "" : usageRow("Sonnet", usage?.seven_day_sonnet))
      + usageRow(t("accounts.extra"), usage?.extra_usage);
    return `<article class="codex-account-card" data-claude-id="${escapeHTML(account.id)}">
      <div class="codex-account-head">
        <div class="item-title">${icon("model")}<div><strong>${escapeHTML(title)}</strong>
          ${subtitle ? `<small title="${subtitle}">${subtitle}</small>` : ""}
        </div></div>
        <div class="codex-account-meta">
          ${localBadge(account)}
          <span class="status ${ready ? "good" : "warn"}">${ready ? escapeHTML(account.subscription_type || t("accounts.available")) : t("accounts.missing")}</span>
          <span class="row-actions">
            ${accountAction(`data-claude="refresh" data-refresh-title="${escapeHTML(refreshTitle)}"${!account.credential_configured ? " data-unavailable" : ""}`,
              refreshLabel, "refresh", pending === "refresh", Boolean(pending) || !account.credential_configured, refreshTitle)}
            ${loginGuide("Claude", account, Boolean(pending))}
            <button type="button" class="icon-button" data-claude="rename" data-label="${escapeHTML(account.label)}" title="${t("accounts.rename")}" aria-label="${t("accounts.rename")}"${disabled}>${icon("edit")}</button>
            <button type="button" class="icon-button" data-claude="delete" title="${t("accounts.delete")}" aria-label="${t("accounts.delete")}"${disabled}>${icon("close")}</button>
          </span>
        </div>
      </div>
      ${limits || `<div class="codex-limit-row empty"><span>${t("accounts.limit")}</span><small>${t("accounts.never")}</small></div>`}
      ${usage && lastRefresh ? `<small class="quota-checked">${escapeHTML(t("accounts.last", {time: lastRefresh}))}</small>` : ""}
      ${usage ? `<small data-claude-cache>${account.usage_error ? t("codexRefresh.cached") : ""}</small>` : ""}
      ${account.usage_error ? `<div class="codex-account-error" role="status">${quotaError(account.usage_error)}</div>` : ""}
    </article>`;
  }).join("");
  return `<section class="panel codex-account-panel" id="claude-accounts">
    <div class="panel-head"><strong>${t("accounts.claudeTitle")}</strong><button type="button" id="add-claude-account">${icon("plus")}添加账号</button></div>
    ${rows || '<div class="empty">添加 Claude Code 账号后，可在 Task 与 Agent 配置中选择独立账号。</div>'}
    <p class="field-help detect-status" data-claude-feedback role="status" hidden></p>
  </section>`;
}

function showFeedback(element: HTMLElement, message: string, bad = false): void {
  element.textContent = message;
  element.hidden = !message;
  element.classList.toggle("bad", bad);
}

function panelFeedback(message: string, bad = false): void {
  const element = document.querySelector<HTMLElement>("#claude-accounts [data-claude-feedback]");
  if (element) showFeedback(element, message, bad);
}

function post<T>(path: string, value: unknown, method = "POST"): Promise<T> {
  return api.request<T>(path, {method, body: JSON.stringify(value)});
}

function httpsAuthorizationURL(value = ""): string {
  if (!/^https:\/\/[^/]/i.test(value) || /[\s\\]/.test(value)) return "";
  try {
    const url = new URL(value);
    return url.protocol === "https:" && url.hostname && !url.username && !url.password ? url.href : "";
  } catch {
    return "";
  }
}

function openAddAccount(changed: () => Promise<void>): void {
  const modal = document.createElement("dialog");
  modal.id = "claude-account-dialog";
  modal.className = "wide";
  modal.setAttribute("aria-labelledby", "claude-account-title");
  modal.innerHTML = `<div class="dialog-head"><h2 id="claude-account-title">添加 Claude 账号</h2><button type="button" data-claude-close class="icon-button" aria-label="${escapeHTML(t("common.closeDialog"))}">${icon("close")}</button></div>
    <form class="dialog-body">
      <label>账号备注<input id="claude-account-label" maxlength="120" autocomplete="off" placeholder="可选，例如 工作账号"></label>
      <label for="claude-auth-url">授权链接</label>
      <div class="codex-auth-link"><textarea id="claude-auth-url" readonly rows="4" placeholder="正在生成..."></textarea><button type="button" id="copy-claude-auth-url" class="icon-button" title="复制授权链接" aria-label="复制授权链接" disabled>${icon("copy")}</button></div>
      <div class="field-help">复制链接到浏览器完成授权，账号会自动更新。也可粘贴回调 URL 或授权码手动完成。</div>
      <label class="proxy-toggle"><input id="claude-login-proxy" type="checkbox" checked>OAuth 登录使用共享代理</label>
      <label>Callback URL / 授权码<textarea id="claude-callback" rows="4" autocomplete="off" spellcheck="false"></textarea></label>
      <div id="claude-login-status" class="detect-status" role="status"></div>
      <div id="claude-import-status" class="detect-status" role="status" hidden></div>
      <input type="file" id="claude-account-json" accept=".json,application/json" hidden>
      <div class="dialog-actions"><button type="button" data-claude-close>${escapeHTML(t("common.cancel"))}</button><button type="button" id="import-local-claude-account">导入本机登录</button><button type="button" id="import-claude-json">选择 JSON 文件</button><button type="submit" id="submit-claude-callback" class="primary" disabled>添加账号</button></div>
    </form>`;
  const label = modal.querySelector<HTMLInputElement>("#claude-account-label")!;
  const authURL = modal.querySelector<HTMLTextAreaElement>("#claude-auth-url")!;
  const copy = modal.querySelector<HTMLButtonElement>("#copy-claude-auth-url")!;
  const proxy = modal.querySelector<HTMLInputElement>("#claude-login-proxy")!;
  const callback = modal.querySelector<HTMLTextAreaElement>("#claude-callback")!;
  const loginStatus = modal.querySelector<HTMLElement>("#claude-login-status")!;
  const importStatus = modal.querySelector<HTMLElement>("#claude-import-status")!;
  const fileInput = modal.querySelector<HTMLInputElement>("#claude-account-json")!;
  const localImport = modal.querySelector<HTMLButtonElement>("#import-local-claude-account")!;
  const jsonImport = modal.querySelector<HTMLButtonElement>("#import-claude-json")!;
  const submit = modal.querySelector<HTMLButtonElement>("#submit-claude-callback")!;

  let generation = 0;
  let path = "";
  let phase: Login["status"] | undefined;
  let timer: ReturnType<typeof setTimeout> | undefined;
  const current = (id: number) => modal.open && id === generation;
  const cancelLogin = (route: string) => api.request(route, {method: "DELETE"}).then(() => {}, () => {});

  const resetLogin = (): number => {
    clearTimeout(timer);
    const oldPath = path;
    path = "";
    phase = undefined;
    authURL.value = "";
    copy.disabled = submit.disabled = true;
    copy.classList.remove("copied");
    if (oldPath) loginRequests = loginRequests.then(() => cancelLogin(oldPath));
    return ++generation;
  };
  const close = (): void => {
    resetLogin();
    callback.value = "";
    modal.close();
  };

  const finish = async (account: ClaudeAccount | undefined, note: string, message: string): Promise<void> => {
    if (modal.open) close();
    let bad = false;
    // The local import has no label field and the OAuth start predates edits in the dialog.
    if (note && account && note !== account.label) {
      try { await post(`${base}/${encodeURIComponent(account.id)}`, {label: note}, "PATCH"); }
      catch { message = `${message} 备注保存失败，可在列表中改名。`; bad = true; }
    }
    try { await changed(); }
    catch { message = `${message} 账号列表刷新失败。`; bad = true; }
    panelFeedback(message, bad);
  };

  const schedulePoll = (id: number, delay = 800): void => {
    const route = path;
    timer = setTimeout(async () => {
      if (!current(id)) return;
      try {
        const {login} = await api.request<{login: Login}>(route);
        if (current(id)) updateLogin(login, id);
      } catch (error) {
        if (!current(id)) return;
        if ((error as {code?: string})?.code === "claude_login_not_found") {
          updateLogin({id: "", status: "expired"}, id);
          return;
        }
        phase = undefined;
        showFeedback(loginStatus, accountError(error), true);
        schedulePoll(id, 2000);
      }
    }, delay);
  };

  const updateLogin = (login: Login, id: number): void => {
    const statusChanged = phase !== login.status;
    phase = login.status;
    if (phase === "succeeded") {
      path = "";
      void finish(login.account, label.value.trim(), "Claude 账号已添加。");
      return;
    }

    const authorization = phase === "awaiting_callback" ? httpsAuthorizationURL(login.authorization_url) : "";
    const authorizationChanged = authURL.value !== authorization;
    if (authorizationChanged) {
      authURL.value = authorization;
      copy.classList.remove("copied");
    }
    submit.disabled = copy.disabled = !authorization;

    switch (phase) {
      case "starting":
        if (statusChanged) showFeedback(loginStatus, "正在生成一次性授权链接…");
        break;
      case "awaiting_callback":
        if (statusChanged || authorizationChanged) {
          showFeedback(loginStatus, authorization ? "授权链接已生成。" : `授权链接无效。${restartHelp}`, !authorization);
        }
        break;
      case "verifying":
        if (statusChanged) showFeedback(loginStatus, "正在校验授权并添加账号…");
        break;
      default:
        path = "";
        const failure = phase === "failed" && login.error_code ? accountError({code: login.error_code})
          : phase === "expired" ? "登录已过期。" : "登录未完成。";
        showFeedback(loginStatus, `${failure}${restartHelp}`, true);
        return;
    }
    schedulePoll(id);
  };

  const startLogin = (): void => {
    const id = resetLogin();
    callback.value = "";
    showFeedback(loginStatus, "正在生成一次性授权链接…");
    loginRequests = loginRequests.then(async () => {
      if (!current(id)) return;
      try {
        const {login} = await post<{login: Login}>(`${base}/login`, {label: label.value.trim(), proxy_enabled: proxy.checked});
        const route = `${base}/login/${encodeURIComponent(login.id)}`;
        if (!current(id)) {
          if (login.status === "starting" || login.status === "awaiting_callback" || login.status === "verifying") await cancelLogin(route);
          return;
        }
        path = route;
        updateLogin(login, id);
      } catch (error) {
        if (current(id)) showFeedback(loginStatus, accountError(error), true);
      }
    });
  };

  const importAccount = async (route: string, note: string, credentials?: object): Promise<void> => {
    const id = resetLogin();
    localImport.disabled = jsonImport.disabled = proxy.disabled = label.disabled = callback.disabled = true;
    showFeedback(loginStatus, "");
    showFeedback(importStatus, "正在导入 Claude 账号…");
    await loginRequests;
    if (!current(id)) return;
    try {
      const {account} = await post<{account: ClaudeAccount}>(`${base}/${route}`, {label: note, credentials});
      await finish(account, note, "Claude 账号已导入。");
    } catch (error) {
      if (!current(id)) return;
      localImport.disabled = jsonImport.disabled = proxy.disabled = label.disabled = callback.disabled = false;
      showFeedback(importStatus, accountError(error), true);
      startLogin();
    }
  };

  modal.querySelectorAll("[data-claude-close]").forEach(button => button.addEventListener("click", close));
  modal.addEventListener("cancel", event => {
    event.preventDefault();
    close();
  });
  // Keep the dialog mounted until the document's deferred-render listener receives the close event.
  modal.addEventListener("close", () => {
    if (path) resetLogin();
    modal.remove();
  }, {once: true});
  proxy.addEventListener("change", startLogin);

  copy.addEventListener("click", async () => {
    const id = generation;
    const url = authURL.value;
    if (!url) return;
    try {
      await navigator.clipboard.writeText(url);
      if (!current(id) || authURL.value !== url) return;
      copy.classList.add("copied");
      showFeedback(loginStatus, "授权链接已复制。");
    } catch {
      if (current(id) && authURL.value === url) showFeedback(loginStatus, "复制失败，请手动选择链接复制。", true);
    }
  });

  modal.querySelector("form")!.addEventListener("submit", async event => {
    event.preventDefault();
    if (!path || submit.disabled) return;
    const value = callback.value.trim();
    if (!value) {
      showFeedback(loginStatus, "请填写回调 URL 或授权码。", true);
      return;
    }
    const id = ++generation;
    clearTimeout(timer);
    submit.disabled = true;
    showFeedback(loginStatus, "正在校验授权并添加账号…");
    try {
      const {login} = await post<{login: Login}>(`${path}/callback`, {callback: value});
      if (!current(id)) return;
      callback.value = "";
      updateLogin(login, id);
    } catch (error) {
      if (!current(id)) return;
      submit.disabled = false;
      showFeedback(loginStatus, accountError(error), true);
      schedulePoll(id);
    }
  });

  localImport.addEventListener("click", () => void importAccount("import-local", label.value.trim()));
  jsonImport.addEventListener("click", () => fileInput.click());
  fileInput.addEventListener("change", async () => {
    const file = fileInput.files?.[0];
    fileInput.value = "";
    if (!file || jsonImport.disabled) return;
    if (file.size > maxImportFileBytes) {
      showFeedback(importStatus, "Claude 凭据 JSON 文件不能超过 256 KiB。", true);
      return;
    }
    const note = label.value.trim();
    let credentials: unknown;
    try {
      credentials = JSON.parse(await file.text());
    } catch {
      if (modal.open && !jsonImport.disabled) showFeedback(importStatus, "无法读取有效的 JSON，请选择 Claude 凭据文件。", true);
      return;
    }
    if (!modal.open || jsonImport.disabled) return;
    if (!credentials || typeof credentials !== "object" || Array.isArray(credentials)) {
      showFeedback(importStatus, "请选择包含 Claude 凭据对象的 JSON 文件。", true);
      return;
    }
    await importAccount("import-json", note, credentials);
  });

  document.body.append(modal);
  modal.showModal();
  startLogin();
}

export function bindClaudeAccounts(changed: (operation?: "switch-local") => Promise<void>): void {
  bindLoginGuide("Claude", changed, (kind, message) => panelFeedback(message, kind === "error"));
  const panel = document.querySelector<HTMLElement>("#claude-accounts");
  if (!panel) return;
  panel.querySelector("#add-claude-account")?.addEventListener("click", () => openAddAccount(changed));
  panel.addEventListener("click", async event => {
    const button = (event.target as Element).closest<HTMLButtonElement>("button[data-claude]");
    const row = button?.closest<HTMLElement>("[data-claude-id]");
    const id = row?.dataset.claudeId;
    const action = button?.dataset.claude;
    if (!button || !row || !id || !action || pendingActions.has(id)) return;

    const path = `${base}/${encodeURIComponent(id)}`;
    const note = action === "rename" ? window.prompt("Claude 账号备注名", button.dataset.label)?.trim() : "";
    if (action === "rename" && !note) return;
    if (action === "delete" && !window.confirm("删除这个托管 Claude 账号？")) return;

    const buttons = row.querySelectorAll<HTMLButtonElement>("button");
    pendingActions.set(id, action);
    buttons.forEach(button => { button.disabled = true; });
    if (action === "refresh") {
      button.innerHTML = icon("spinner", true);
      button.title = t("accounts.busy");
      button.setAttribute("aria-busy", "true");
    }
    panelFeedback("");
    let message = "";
    let bad = false;
    try {
      switch (action) {
        case "rename":
          await post(path, {label: note}, "PATCH");
          message = "Claude 账号备注已更新。";
          break;
        case "refresh": {
          const {account} = await post<{account: ClaudeAccount}>(`${path}/refresh`, {});
          if (account.id !== id) throw new Error("invalid account");
          message = account.usage_error ? "" : t("accounts.claudeOK");
          break;
        }
        case "delete":
          await api.request(path, {method: "DELETE"});
          message = "Claude 账号已删除。";
          break;
      }
      try { await changed(); }
      catch { message = `${message} 账号列表刷新失败。`.trim(); bad = true; }
    } catch (error) {
      if (action === "refresh") {
        const cache = row.querySelector<HTMLElement>("[data-claude-cache]");
        if (cache) cache.textContent = t("codexRefresh.cached");
      }
      message = action === "refresh" && (error as {code?: string})?.code === "claude_local_login_unavailable"
        ? t("accounts.changed") : accountError(error);
      bad = true;
    } finally {
      pendingActions.delete(id);
      // A page render may have replaced the original row while the request was pending.
      const liveRow = document.querySelector(`#claude-accounts [data-claude-id="${CSS.escape(id)}"]`);
      liveRow?.querySelectorAll<HTMLButtonElement>("button").forEach(button => { button.disabled = button.hasAttribute("data-unavailable"); });
      const refresh = liveRow?.querySelector<HTMLButtonElement>('[data-claude="refresh"]');
      if (refresh && action === "refresh") {
        refresh.innerHTML = icon("refresh");
        refresh.title = refresh.dataset.refreshTitle || t("accounts.claude");
        refresh.setAttribute("aria-busy", "false");
      }
    }
    panelFeedback(message, bad);
  });
}
