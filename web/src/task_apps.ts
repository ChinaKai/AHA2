import {api} from "./api.js";
import {icon} from "./icons.js";
import {currentLocale} from "./i18n.js";
import {appPanel, openAppViewer, revealAppViewer, startForViewer} from "./app_viewer.js";

const local = (zh: string, en: string) => currentLocale() === "en-US" ? en : zh;
export const taskAppLabel = () => local("应用", "Apps");
type Item = {id: string; name: string; template: string; grant?: string; location?: string};
type Response = {instances: Item[]; server_time_us: number};

// A change may finish after the panel closes. On return, fetch a fresh
// snapshot after that write settles, without applying its old response.
const changes = new Map<string, Promise<Response>>();

export function mountTaskApps(root: HTMLElement, taskID: string, taskCode: string | undefined, changed: (shared: boolean) => void) {
  root.innerHTML = `<div class="task-app-controls">
    <select aria-label="${local("选择应用实例","Select app instance")}"></select>
    <button type="button" data-share></button>
    <button type="button" data-refresh>${local("刷新","Refresh")}</button>
  </div>
  <div class="task-app-hint" role="status"></div>
  <div class="task-app-view">
    <div class="task-app-stage"></div>
    <div class="desktop-empty-stage is-empty-target">
      <span class="desktop-empty-icon" aria-hidden="true">${icon("monitor")}</span>
      <strong class="desktop-capture-notice"></strong>
      <button type="button" class="desktop-empty-target primary" data-task-app-action="open">${local("打开","Open")}</button>
    </div>
  </div>`;
  const select = root.querySelector("select")!;
  const open = root.querySelector<HTMLButtonElement>("[data-task-app-action]")!;
  const share = root.querySelector<HTMLButtonElement>("[data-share]")!;
  const refresh = root.querySelector<HTMLButtonElement>("[data-refresh]")!;
  const caption = root.querySelector<HTMLElement>(".desktop-capture-notice")!;
  const status = root.querySelector<HTMLElement>('[role="status"]')!;
  const stage = root.querySelector<HTMLElement>(".task-app-stage")!;
  const path = `/api/v1/tasks/${encodeURIComponent(taskID)}/apps`;
  let items: Item[] = [];
  let request: AbortController | undefined;
  let refreshPending = false;
  const selected = () => items.find(item => item.id === select.value);
  const current = () => root.isConnected && root.closest<HTMLElement>("#desktop-tool")?.dataset.taskId === taskID;
  const render = () => {
    const item = selected();
    const busy = Boolean(request);
    refresh.disabled = busy;
    select.disabled = busy || !items.length;
    open.disabled = busy || !item;
    open.hidden = !item;
    caption.textContent = item?.name || (busy ? "" : local("暂无应用","No apps yet"));
    share.disabled = busy || !item;
    share.dataset.taskAppAction = item?.grant ? "revoke" : "share";
    share.textContent = item?.grant ? local("解除共享","Revoke") : local("共享","Share");
    if (busy) return;
    status.textContent = !item ? local("请先在资源 → 应用中新建应用。","Create an app in Resources → Apps first.")
      : item.grant ? local("已共享 · 解除共享会断开 Task，应用继续运行。","Shared · Revoking disconnects the Task and keeps the app running.")
      : local("未共享 · 共享后 Task 可启动和操作此实例，访问其中的文件。","Not shared · Sharing lets this Task start the app and access its files.");
  };
  // Use the server clock from the list, not the owner's wall clock. The
  // request start gives a conservative lower bound for the local open time.
  let clockOffset = NaN;
  let since = performance.now();
  let visit = new AbortController();
  const resetVisit = () => {
    since = performance.now();
    visit.abort();
    visit = new AbortController();
  };
  document.addEventListener("visibilitychange", resetVisit);
  const panel = appPanel(taskID, taskCode, stage, id => current() && !root.hidden && select.value === id, render, () => {
    since = performance.now();
  });
  const run = async (action: "open" | "share" | "revoke" | "list") => {
    if (request || !current() || root.hidden) return;
    const item = selected();
    if (action !== "list" && !item) return;
    if (action === "open" && revealAppViewer(item!.id)) return;
    if (action !== "list") resetVisit();
    const controller = request = new AbortController();
    const {signal} = controller;
    const valid = () => !signal.aborted && current() && !root.hidden;
    render();
    status.textContent = action === "open" ? local("正在打开，首次启动可能需要几分钟…","Opening. The first build can take several minutes…") : local("处理中…","Working…");
    let failed = false;
    try {
      if (action === "open") {
        await startForViewer(item!.id);
        if (valid()) openAppViewer(item!, taskID);
        return;
      }
      let result: Response;
      if (action === "list") await changes.get(taskID)?.catch(() => {});
      if (!valid()) return;
      const started = performance.now();
      if (action === "list") {
        result = await api.request<Response>(path, {signal});
      } else {
        const change = api.request<Response>(path, {
          method:"POST", body:JSON.stringify({id:item!.id, action, grant:item!.grant || ""}),
        });
        changes.set(taskID, change);
        try { result = await change; }
        finally { if (changes.get(taskID) === change) changes.delete(taskID); }
      }
      if (!valid() || refreshPending) return;
      clockOffset = result.server_time_us / 1000 - started;
      items = result.instances;
      select.replaceChildren(...items.map(app => new Option(
        [app.name, app.location, app.id.slice(0,8), app.grant ? local("已共享","Shared") : ""].filter(Boolean).join(" · "), app.id,
      )));
      if (item && items.some(entry => entry.id === item.id)) select.value = item.id;
      if (item?.id !== select.value || item?.grant !== selected()?.grant) resetVisit();
      if (item && item.id !== select.value) panel.closeInline();
      panel.update();
      changed(items.some(app => Boolean(app.grant)));
    } catch {
      failed = true;
    } finally {
      if (request === controller) request = undefined;
      // Closing the panel does not cancel a write. Invalidate instead of
      // applying a detached response over a newer grant or a different Task.
      if ((action === "share" || action === "revoke") && !valid()) {
        window.dispatchEvent(new CustomEvent("aha:task-apps-invalidated", {detail: taskID}));
      }
      if (valid()) {
        if (refreshPending) {
          refreshPending = false;
          void run("list");
          return;
        }
        render();
        if (failed) status.textContent = local("操作未完成，请刷新确认。启动失败时请在资源 → 应用中检查环境。","Refresh to verify the result. If startup failed, check the environment in Resources → Apps.");
      }
    }
  };
  select.onchange = () => {
    resetVisit();
    panel.closeInline();
    panel.update();
    render();
  };
  open.onclick = () => void run("open");
  refresh.onclick = () => void run("list");
  share.onclick = () => void run(selected()?.grant ? "revoke" : "share");
  const pause = () => {
    resetVisit();
    refreshPending = false;
    request?.abort();
    request = undefined;
    panel.pause();
  };
  return {
    pause,
    follow(id: string, openedAt: number, onTask: () => boolean) {
      const item = selected();
      const at = openedAt / 1000 - clockOffset;
      if (!item?.grant || item.id !== id || changes.has(taskID) || !Number.isFinite(at) || at <= since) return;
      const visible = () => onTask() && current() && performance.now() - at < 10000
        && !document.hidden && !root.hidden && stage.getClientRects().length > 0
        && !stage.childElementCount && !document.querySelector("dialog[open]");
      if (visible() && panel.follow(item, openedAt, visit.signal, visible)) {
        status.textContent = local("正在连接…","Connecting…");
      }
    },
    refresh() {
      // This path handles stream reconnection and grant invalidation. A
      // late hint from before either must not start a new connection.
      since = performance.now();
      if (request) refreshPending = true;
      else void run("list");
    },
    resume() {
      // Returning to the same selected value is still a new visit.
      resetVisit();
      panel.update();
      void run("list");
    },
    dispose() {
      document.removeEventListener("visibilitychange", resetVisit);
      pause();
      panel.dispose();
    },
  };
}
