import {api} from "./api.js";
import {currentLocale} from "./i18n.js";
import {openAppViewer} from "./app_viewer.js";

const local = (zh: string, en: string) => currentLocale() === "en-US" ? en : zh;
export const taskAppLabel = () => local("应用", "Apps");
type Item = {id: string; name: string; template: string; grant?: string; location?: string};
type Response = {instances: Item[]};

export function openTaskApps(taskID: string) {
  const dialog = document.createElement("dialog");
  dialog.className = "browser-profile-dialog task-apps";
  dialog.innerHTML = `<form method="dialog">
    <div class="dialog-head"><h2>${local("共享应用","Share apps")}</h2></div>
    <p class="field-help">${local("共享会启动应用。你和当前 Task 都能看画面、操作应用及其中的文件。解除共享会断开 Task，应用和数据保留。",
      "Sharing starts the app. You and this Task can both see and operate it, including its files. Revoking disconnects the Task and keeps the app and data.")}</p>
    <section data-shared-list></section>
    <div role="status"></div>
    <div class="dialog-actions"><button type="button" data-refresh>${local("刷新","Refresh")}</button><button>${local("关闭","Close")}</button></div>
  </form>`;
  const list = dialog.querySelector<HTMLElement>("[data-shared-list]")!;
  const status = dialog.querySelector<HTMLElement>('[role="status"]')!;
  const refresh = dialog.querySelector<HTMLButtonElement>("[data-refresh]")!;
  const isCurrent = () => dialog.open && document.querySelector<HTMLElement>("#desktop-tool")?.dataset.taskId === taskID;
  const observer = new MutationObserver(() => { if (dialog.open && !isCurrent()) dialog.close(); });
  observer.observe(document.body, {childList:true, subtree:true});
  const path = `/api/v1/tasks/${encodeURIComponent(taskID)}/apps`;
  const run = async (action = "", item?: Item) => {
    if (refresh.disabled || !isCurrent()) return;
    refresh.disabled = true;
    list.querySelectorAll("button").forEach(button => button.disabled = true);
    status.textContent = local("处理中…","Working…");
    try {
      if (item && (action === "open" || action === "share")) {
        const operation = "start";
        await api.request(`/api/v1/apps/${item.id}/${operation}`, {method:"POST",body:"{}"});
        if (!isCurrent()) return;
        if (action === "open") {
          dialog.close();
          openAppViewer(item, () => {});
          return;
        }
      }
      const result = item ? await api.request<Response>(path, {
        method:"POST", body:JSON.stringify({id:item.id, action, grant:item.grant || ""}),
      }) : await api.request<Response>(path);
      if (!isCurrent()) return;
      list.replaceChildren();
      status.textContent = result.instances.length ? "" : local("请先在资源 → 应用中新建应用。","Create an app in Resources → Apps first.");
      for (const app of result.instances) {
        const row = document.createElement("div");
        row.className = "task-app-row";
        const label = document.createElement("span");
        const name = document.createElement("strong");
        name.textContent = app.name;
        const info = document.createElement("small");
        info.textContent = [app.location, app.id.slice(0,8)].filter(Boolean).join(" · ");
        label.append(name, info);
        if (app.grant) {
          const state = document.createElement("small");
          state.className = "browser-state ready";
          state.textContent = local("已共享","Shared");
          label.append(state);
        }
        row.append(label);
        const button = (kind: string, text: string) => {
          const el = document.createElement("button");
          el.type = "button";
          el.dataset.taskAppAction = kind;
          el.textContent = text;
          el.onclick = () => void run(kind,app);
          row.append(el);
        };
        button("open", local("打开","Open"));
        if (app.grant) button("revoke", local("解除共享","Revoke"));
        else button("share", local("共享","Share"));
        list.append(row);
      }
    } catch {
      status.textContent = local("操作未完成，请刷新确认。启动失败时请在资源 → 应用中检查环境。","Refresh to verify the result. If startup failed, check the environment in Resources → Apps.");
    } finally {
      refresh.disabled = false;
      list.querySelectorAll("button").forEach(button => button.disabled = false);
    }
  };
  refresh.onclick = () => void run();
  document.body.append(dialog);
  dialog.onclose = () => { observer.disconnect(); dialog.remove(); };
  dialog.showModal();
  void run();
}
