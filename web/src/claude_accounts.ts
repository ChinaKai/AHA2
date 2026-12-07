import {api} from "./api.js";
import {formatDateTime} from "./date_time.js";
import type {ClaudeAccount} from "./types.js";

const base = "/api/v1/claude-accounts";
const escapeHTML = (value: string) => value.replace(/[&<>"']/g, char => ({
  "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;",
})[char]!);

type Login = {
  id: string;
  status: string;
  authorization_url?: string;
  error?: string;
};

function accountError(error: unknown): string {
  switch ((error as {code?: string})?.code) {
    case "claude_native_cli_required": return "托管 Claude 账号需要原生 claude CLI，不能使用 claude-share。";
    case "claude_local_login_unavailable": return "AHA 主机上的 Claude Code 没有可导入的本机登录。";
    case "claude_account_in_use": return "仍有 Task、Agent 或会话引用该账号。";
    case "claude_login_limit": return "已有太多登录正在进行。";
    case "claude_login_not_accepting_callback": return "当前登录已无法接收授权码。";
    default: return "操作失败，请检查账号凭据或重试。";
  }
}

export function renderClaudeAccounts(accounts: ClaudeAccount[]): string {
  return `<section class="panel" id="claude-accounts">
    <div class="panel-head"><strong>Claude Official</strong><button type="button" data-claude="login">OAuth 登录</button></div>
    <div class="list-row row-actions"><button type="button" data-claude="import-local">导入本机登录</button><button type="button" data-claude="import-json">导入 JSON</button></div>
    <p class="field-help" data-claude-feedback role="status" hidden></p>
    ${accounts.map(account => `<article class="list-row" data-claude-id="${escapeHTML(account.id)}">
      <span class="item-title"><span><strong>${escapeHTML(account.label)}</strong><small>${escapeHTML([account.email, account.subscription_type].filter(Boolean).join(" · "))}</small>
      ${account.last_used_at ? `<small>最近使用 ${escapeHTML(formatDateTime(account.last_used_at, "minute"))}</small>` : ""}</span></span>
      <span class="status ${account.status === "ready" ? "good" : "warn"}">${account.status === "ready" ? "可用" : "凭据不可用"}</span>
      <span class="row-actions"><button type="button" data-claude="rename" data-label="${escapeHTML(account.label)}">改名</button><button type="button" data-claude="refresh">校验</button><button type="button" data-claude="delete">删除</button></span>
    </article>`).join("") || '<div class="empty">暂无托管账号</div>'}
  </section>`;
}

function dialog(content: string): HTMLDialogElement {
  const element = document.createElement("dialog");
  element.className = "wide";
  element.innerHTML = content;
  element.addEventListener("close", () => element.remove(), {once: true});
  document.body.append(element);
  element.showModal();
  element.querySelector("[data-cancel]")?.addEventListener("click", () => element.close());
  return element;
}

function showFeedback(element: HTMLElement, text: string): void {
  element.textContent = text;
  element.hidden = !text;
}

function post<T>(path: string, value: unknown, method = "POST"): Promise<T> {
  return api.request<T>(path, {method, body: JSON.stringify(value)});
}

function openImport(changed: () => Promise<void>): void {
  const modal = dialog(`<form><div class="dialog-head"><h2>导入 Claude 凭据</h2></div>
    <label>备注名<input name="label" maxlength="120" autocomplete="off"></label>
    <label>.credentials.json<textarea name="credentials" rows="7" required spellcheck="false" autocomplete="off"></textarea></label>
    <p role="status" hidden></p><div class="dialog-actions"><button type="button" data-cancel>取消</button><button class="primary" type="submit">导入</button></div></form>`);
  modal.querySelector("form")!.addEventListener("submit", async event => {
    event.preventDefault();
    const form = event.currentTarget as HTMLFormElement;
    const data = new FormData(form);
    const submit = form.querySelector<HTMLButtonElement>('[type="submit"]')!;
    const feedback = form.querySelector("p")!;
    submit.disabled = true;
    try {
      let credentials: object;
      try { credentials = JSON.parse(String(data.get("credentials"))); }
      catch { showFeedback(feedback, "请粘贴有效的 JSON。"); return; }
      await post(`${base}/import-json`, {credentials, label: data.get("label")});
      form.reset();
      modal.close();
      await changed();
    } catch (error) {
      showFeedback(feedback, accountError(error));
    } finally { submit.disabled = false; }
  });
}

function openLogin(changed: () => Promise<void>): void {
  const modal = dialog(`<form data-start><div class="dialog-head"><h2>Claude OAuth 登录</h2></div>
    <label>备注名<input name="label" maxlength="120" autocomplete="off"></label>
    <label class="security-setting-toggle"><input name="proxy" type="checkbox"><span>使用 AHA 系统代理</span></label>
    <button class="primary" type="submit">启动 claude auth login --claudeai</button></form>
    <div data-link hidden><a target="_blank" rel="noopener noreferrer">打开授权链接</a> <button type="button" data-copy>复制链接</button></div>
    <form data-callback hidden><label>回调 URL 或授权码<input name="callback" required autocomplete="off" spellcheck="false"></label>
    <button type="submit">提交授权</button></form>
    <p class="field-help" role="status" hidden></p><div class="dialog-actions"><button type="button" data-cancel>取消</button></div>`);
  const start = modal.querySelector<HTMLFormElement>("[data-start]")!;
  const callback = modal.querySelector<HTMLFormElement>("[data-callback]")!;
  const feedback = modal.querySelector<HTMLElement>('[role="status"]')!;
  const link = modal.querySelector<HTMLAnchorElement>("a")!;
  const linkRow = link.parentElement!;
  let id = "";
  let closed = false;
  let finished = false;
  let timer: ReturnType<typeof setTimeout> | undefined;
  const route = () => `${base}/login/${encodeURIComponent(id)}`;
  const cancel = () => api.request(route(), {method: "DELETE"}).catch(() => undefined);
  modal.addEventListener("close", () => {
    closed = true;
    clearTimeout(timer);
    if (id && !finished) void cancel();
    callback.reset();
  }, {once: true});

  const status = async (login: Login): Promise<void> => {
    if (closed) return;
    if (login.status === "succeeded") {
      finished = true;
      modal.close();
      await changed();
      return;
    }
    if (!["starting", "awaiting_callback", "verifying"].includes(login.status)) {
      finished = true;
      start.hidden = false;
      linkRow.hidden = callback.hidden = true;
      showFeedback(feedback, login.error || "登录已结束。");
      return;
    }
    const authorization = login.authorization_url;
    if (authorization?.startsWith("https://") && login.status === "awaiting_callback") {
      link.href = authorization;
      linkRow.hidden = callback.hidden = false;
      showFeedback(feedback, "完成浏览器授权后，窗口会自动更新。也可以在此粘贴回调 URL 或授权码。");
    } else {
      linkRow.hidden = callback.hidden = true;
      showFeedback(feedback, login.status === "verifying" ? "正在核验登录…" : "正在启动登录…");
    }
    timer = setTimeout(() => void poll(), 800);
  };
  const poll = async () => {
    if (closed) return;
    try { await status((await api.request<{login: Login}>(route())).login); }
    catch (error) {
      if (closed) return;
      showFeedback(feedback, accountError(error));
      timer = setTimeout(() => void poll(), 2000);
    }
  };
  start.addEventListener("submit", async event => {
    event.preventDefault();
    const data = new FormData(start);
    const submit = start.querySelector("button")!;
    submit.disabled = true;
    showFeedback(feedback, "正在启动登录…");
    try {
      const {login} = await post<{login: Login}>(`${base}/login`, {label: data.get("label"), proxy_enabled: data.get("proxy") === "on"});
      id = login.id;
      finished = false;
      if (closed) { void cancel(); return; }
      start.hidden = true;
      await status(login);
    } catch (error) {
      showFeedback(feedback, accountError(error));
    } finally { submit.disabled = false; }
  });
  callback.addEventListener("submit", async event => {
    event.preventDefault();
    const submit = callback.querySelector("button")!;
    submit.disabled = true;
    try {
      await post(`${route()}/callback`, {callback: new FormData(callback).get("callback")});
      callback.reset();
      callback.hidden = true;
    } catch (error) {
      showFeedback(feedback, accountError(error));
    } finally { submit.disabled = false; }
  });
  modal.querySelector("[data-copy]")!.addEventListener("click", async () => {
    try {
      await navigator.clipboard.writeText(link.href);
      showFeedback(feedback, "已复制授权链接。");
    } catch { showFeedback(feedback, "复制失败，可以打开授权链接。"); }
  });
}

export function bindClaudeAccounts(changed: () => Promise<void>): void {
  const panel = document.querySelector<HTMLElement>("#claude-accounts");
  if (!panel) return;
  const feedback = panel.querySelector<HTMLElement>("[data-claude-feedback]")!;
  panel.addEventListener("click", async event => {
    const button = (event.target as HTMLElement).closest<HTMLButtonElement>("button[data-claude]");
    if (!button) return;
    const action = button.dataset.claude;
    if (action === "login") { openLogin(changed); return; }
    if (action === "import-json") { openImport(changed); return; }
    const id = button.closest<HTMLElement>("[data-claude-id]")?.dataset.claudeId || "";
    const path = `${base}/${encodeURIComponent(id)}`;
    button.disabled = true;
    try {
      switch (action) {
        case "import-local": await post(`${base}/import-local`, {}); break;
        case "rename": {
          const label = window.prompt("Claude 账号备注名", button.dataset.label)?.trim();
          if (!label) return;
          await post(path, {label}, "PATCH");
          break;
        }
        case "refresh": await post(`${path}/refresh`, {}); break;
        case "delete":
          if (!window.confirm("删除这个托管 Claude 账号？")) return;
          await api.request(path, {method: "DELETE"});
          break;
      }
      await changed();
    } catch (error) {
      showFeedback(feedback, accountError(error));
    } finally { button.disabled = false; }
  });
}
