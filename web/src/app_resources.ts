import {api} from "./api.js";
import {currentLocale} from "./i18n.js";
import {icon} from "./icons.js";
import {openAppViewer, revealAppViewer, startForViewer} from "./app_viewer.js";

export const local = (zh: string, en: string) => currentLocale() === "en-US" ? en : zh;

type Instance = {
  id: string;
  name: string;
  template: "editor" | "wechat";
  state: "running" | "stopped" | "busy" | "checking" | "error" | "deleting" | "archived" | "purging" | "sleeping";
  problem?: string;
  location?: string;
  shared_count?: number;
};
export type Inventory = {partial?: boolean; instances: Instance[]; location: "linux" | "wsl" | "darwin"};

function escape(value: string): string {
  return value.replaceAll("&", "&amp;").replaceAll("<", "&lt;").replaceAll(">", "&gt;")
    .replaceAll('"', "&quot;").replaceAll("'", "&#039;");
}

function problem(code?: string): string {
  const messages: Record<string, string> = {
    app_legacy: local("旧实例尚未绑定。请选原环境核对专属数据卷。缺少归属证据时请先找回原卷。", "Select the original environment to verify this older instance. Restore its original volume if ownership cannot be verified."),
    app_environment: local("引擎已变化或选择过期，请检查原环境并重新检测。", "The engine changed or the selection expired. Check the original environment and scan again."),
    app_timeout: local("状态检查超时，应用可能仍在运行。请稍后刷新，或检查 Docker 和 WSL 是否响应。", "Status check timed out. The app may still be running. Refresh later or check Docker and WSL."),
    app_wsl: local("请检查 SystemRoot、所选 WSL 发行版、/usr/bin/docker 和本机 Docker 服务权限。", "Check SystemRoot, the selected WSL distribution, /usr/bin/docker and local Docker access."),
    app_integrity: local("腾讯安装包校验失败，已中止安装。请核对官网版本，等待更新模板。", "WeChat package checksum mismatch. Installation stopped. Verify the official release and update the template."),
    app_volume_in_use: local("专属数据卷仍被其他容器引用，未清除。请确认相关容器已解除引用，再点「重试清除」。", "The data volume is still referenced by a container and was not erased. Once the reference is removed, select Retry purge."),
    app_purge_failed: local("未能确认专属数据卷是否已清除。请检查原环境和数据卷，再点「重试清除」。", "Could not confirm whether the data volume was erased. Check the original environment and volume, then select Retry purge."),
    app_docker: local("无法连接本机 Docker。请检查服务和访问权限。Windows 请检查 Docker Desktop 或所选 WSL 发行版。", "Check the local Docker service and permissions. On Windows, check Docker Desktop or the selected WSL distribution."),
    app_arch: local("需要 Linux 容器。编辑器支持 amd64 和 arm64，微信仅支持 amd64。", "Use Linux containers. The editor supports amd64 and arm64. WeChat requires amd64."),
    app_busy: local("实例正忙，请稍后重试。", "The instance is busy. Try again shortly."),
    app_build: local("镜像构建失败。请检查 Docker 构建工具、网络、磁盘空间和安装包版本。", "Build failed. Check Docker build tools, connectivity, disk space and package version."),
    app_ownership: local("无法确认容器或数据卷归属。请检查原来的 Docker 环境和数据卷。", "Container or volume ownership could not be verified. Check the original Docker environment and volume."),
    app_cleanup: local("启动失败，未能确认容器已停止。请刷新状态并重试停止。", "Launch failed and cleanup was not confirmed. Refresh and retry Stop."),
    app_launch: local("没有检测到应用窗口。请检查容器资源和依赖，停止后重试。", "No application window detected. Check resources and dependencies, then stop and retry."),
    app_storage: local("无法读写应用配置，请检查 AHA 数据目录。", "Cannot access app settings. Check the AHA data directory."),
  };
  return messages[code || ""] || local("操作失败，请刷新后重试。", "Could not complete this action. Refresh and retry.");
}

function templateName(template: string): string {
  return template === "wechat" ? local("微信", "WeChat") : local("文本编辑器", "Text editor");
}

export function renderAppResources(): string {
  return `<section class="hardware-resources-view app-resources">
    <div class="resource-panel-toolbar">
      <div><strong>${local("应用", "Apps")}</strong><p>${local("每个应用有自己的桌面和文件。关闭视图后继续运行，停止前请保存文件。", "Each app has its own desktop and files. Closing the view leaves it running. Save before stopping.")}</p></div>
      <div class="browser-resource-toolbar-actions">
        <button type="button" class="icon-button" data-app-refresh aria-label="${local("刷新状态","Refresh")}">${icon("refresh")}</button>
        <button type="button" class="primary" data-app-create>${icon("plus")}${local("新建应用","New app")}</button>
      </div>
    </div>
    <div data-app-partial class="app-warning" hidden></div>
    <div data-app-alert role="alert"></div>
    <div data-app-loading role="status" hidden></div>
    <div class="hardware-resource-list" data-app-list>${local("正在读取应用…","Loading apps…")}</div>
  </section>`;
}

function rows(data: Inventory, recovering = false): string {
  const location = data.location === "wsl" ? local("本机 WSL", "Local WSL") : local("本机 Linux","Local Linux");
  const states = {
    sleeping: local("WSL 未运行","WSL not running"),
    archived: local("已删除 · 数据保留", "Deleted · Data kept"), deleting: local("删除未完成", "Deletion incomplete"), purging: local("清除未完成", "Purge incomplete"),
    running: local("运行中", "Running"), stopped: local("已停止", "Stopped"),
    checking: local("正在确认", "Checking"), busy: local("处理中", "Working"), error: local("不可用", "Unavailable"),
  };
  return data.instances.map(item => `
    <article class="hardware-resource-row" data-app-id="${escape(item.id)}">
      <div class="hardware-resource-identity"><span class="hardware-resource-glyph">${icon("monitor")}</span>
        <div><strong>${escape(item.name)}</strong><small>${templateName(item.template)} · ${escape(item.location || location)} · Docker${item.shared_count ? " · " + local("共享给 "+item.shared_count+" 个 Task","Shared with "+item.shared_count+" Task(s)") : ""}</small></div>
      </div>
      <div class="hardware-resource-meta"><span class="browser-state ${item.state === "running" ? "ready" : item.state}">${item.problem === "app_timeout" ? local("状态未确认", "Unknown") : states[item.state]}</span></div>
      <div class="hardware-resource-actions">
        ${item.state === "deleting" ? `<button data-act="delete">${local("重试删除","Retry deletion")}</button>` :
          item.state === "purging" ? `<button data-act="purge">${local("重试清除","Retry purge")}</button>` :
          item.state === "archived" ? `<button data-act="bind">${local("核对环境","Verify environment")}</button><button data-act="restore">${local("恢复","Restore")}</button>
          <button data-act="purge">${local("彻底清除数据","Erase data permanently")}</button>` : `
        ${item.problem ? `<button type="button" data-act="bind">${local("核对环境","Verify environment")}</button>` : ""}
        <button type="button" data-act="start" ${item.state === "busy" || item.state === "running" ? "disabled" : ""}>${local("启动","Start")}</button>
        <button type="button" class="primary" data-act="open" ${item.state === "busy" ? "disabled" : ""}>${local("打开","Open")}</button>
        <button type="button" data-act="stop" ${item.state !== "running" && item.problem !== "app_launch" ? "disabled" : ""}>${local("停止","Stop")}</button>
        <details class="app-menu"><summary>${local("更多","More")}</summary>
          ${item.problem ? "" : `<button data-act="bind">${local("核对环境","Verify environment")}</button>`}
          <button data-act="rename">${local("改名","Rename")}</button>
          <button data-act="rebuild">${local("保留数据重建","Rebuild and keep data")}</button>
          <button data-act="delete">${local("删除","Delete")}</button>
        </details>`}
      </div>
      ${item.problem ? `<div class="app-warning">${recovering && item.problem === "app_timeout"
        ? local("暂时无法确认状态，将自动再检查一次。", "Status not confirmed. Checking again automatically.")
        : problem(item.problem)}</div>` : ""}
    </article>`).join("") || `<div class="empty-state hardware-resource-empty">${icon("monitor")}<strong>${local("还没有应用","No apps yet")}</strong>
      <span>${local("新建一个文本编辑器或微信实例。首次启动会下载依赖。","Create a text editor or WeChat instance. Dependencies download on first start.")}</span></div>`;
}

function changeApp(id: string, action: string, data: Record<string, string> = {}) {
  return api.request(`/api/v1/apps/${id}/${action}`, {method: "POST", body: JSON.stringify(data)});
}

type Environment = {id?: string; name: string; platform?: string; problem?: string};

function createDialog(reload: () => void, existing?: Instance): void {
  const dialog = document.createElement("dialog");
  dialog.className = "browser-profile-dialog";
  dialog.innerHTML = `<form>
    <div class="dialog-head"><h2>${existing ? local("核对原环境","Verify original environment") : local("新建应用","New app")}</h2></div>
    <label>${local("名称","Name")}<input name="name" required maxlength="64" autocomplete="off" placeholder="${local("例如，工作笔记","e.g. Work notes")}"></label>
    <label>${local("模板","Template")}<select name="template"><option value="editor">${templateName("editor")}</option><option value="wechat">${templateName("wechat")}</option></select></label>
    <p class="field-help"></p>
    <label>${local("运行环境","Environment")}<select name="environment" required></select></label>
    <div data-scan role="status" class="field-help"></div>
    <button type="button" data-retry>${local("重新检测","Scan again")}</button><div class="app-warning" role="alert"></div>
    <div class="dialog-actions"><button type="button">${local("取消","Cancel")}</button><button type="submit" class="primary">${local("创建","Create")}</button></div>
  </form>`;
  const form = dialog.querySelector("form")!;
  const select = form.querySelector("select")!;
  const target = form.querySelector<HTMLSelectElement>('[name="environment"]')!;
  const retry = form.querySelector<HTMLButtonElement>("[data-retry]")!;
  const status = form.querySelector<HTMLElement>("[data-scan]")!;
  const submit = form.querySelector<HTMLButtonElement>('[type="submit"]')!;
  let choices: Environment[] = [];
  let previous = "";
  try { previous = localStorage.getItem("aha.app.environment") || ""; } catch {}
  if (existing) {
    const name = form.querySelector("input")!;
    name.value = existing.name;
    name.disabled = select.disabled = true;
    select.value = existing.template;
    submit.textContent = local("核对并绑定", "Verify and bind");
  }
  const explain = () => {
    const preferred = target.value || previous;
    const available = choices.filter(e => e.id && (select.value === "editor" || e.platform === "linux/amd64"));
    target.replaceChildren(...available.map(e => new Option(e.name + " · " + e.platform, e.id)));
    if (available.some(e => e.id === preferred)) target.value = preferred;
    target.disabled = submit.disabled = !available.length;
    const notices = choices.filter(e => e.problem).map(e => e.name + " — " + problem(e.problem));
    if (!available.length) notices.unshift(choices.some(e => e.id) ? problem("app_arch") : local("未检测到可用的 Docker。","No compatible Docker detected."));
    status.textContent = notices.join(" ");
    if (existing) {
      form.querySelector("p")!.textContent = local("选择原来的 Docker 环境。仅核对归属，不会创建或移动数据。", "Select the original Docker environment. Verification never creates or moves data.");
      return;
    }
    form.querySelector("p")!.textContent = select.value === "wechat"
      ? local("首次启动从腾讯官网下载 Linux 微信，运行时允许联网。请自行确认使用条款，重启后可能需要重新扫码。", "First start downloads WeChat for Linux from Tencent. It needs network access. Check its terms. You may need to scan again after restart.")
      : local("Mousepad 在断网容器中运行。文件请保存到主目录。", "Mousepad runs offline. Save files in the home directory.");
  };
  const controller = new AbortController();
  async function scan() {
    retry.disabled = target.disabled = submit.disabled = select.disabled = true;
    status.textContent = local("正在检测服务主机上的 Docker，可能会启动 WSL 发行版…","Checking Docker on the server. WSL distributions may start…");
    try {
      choices = (await api.request<{environments: Environment[]}>("/api/v1/apps/environments", {method:"POST", body:"{}", signal:controller.signal})).environments;
      explain();
    } catch (error) {
      target.replaceChildren();
      choices = [];
      status.textContent = problem((error as {code?: string}).code);
    } finally {
      retry.disabled = false;
      select.disabled = !!existing;
    }
  }
  select.onchange = explain;
  retry.onclick = scan;
  void scan();
  form.querySelector<HTMLButtonElement>(".dialog-actions button")!.onclick = () => dialog.close();
  form.onsubmit = async event => {
    event.preventDefault();
    if (submit.disabled || !target.value) return;
    submit.disabled = retry.disabled = true;
    const environment = target.value;
    try {
      if (existing) await changeApp(existing.id, "bind", {environment});
      else await api.request("/api/v1/apps", {method: "POST", body: JSON.stringify(Object.fromEntries(new FormData(form)))});
      if (!existing) try { localStorage.setItem("aha.app.environment",environment); } catch {}
      dialog.close();
      reload();
    } catch (error) {
      form.querySelector('[role="alert"]')!.textContent = problem((error as {code?: string}).code);
      submit.disabled = retry.disabled = false;
    }
  };
  document.body.append(dialog);
  dialog.onclose = () => { controller.abort(); dialog.remove(); };
  dialog.showModal();
}

// Preserve intent across ordinary shell rerenders, but never across visits.
// In particular an old start may finish after a trip to another tab.
type AppVisit = {
  panel: HTMLElement;
  locale: string;
  reload: () => void;
  timer: number;
  controller: AbortController;
  openRequest?: symbol;
};
let visit: AppVisit | undefined;

export function leaveAppResources(): void {
  window.clearTimeout(visit?.timer);
  visit?.controller.abort();
  visit = undefined;
}

function refreshCurrentApps(): void { visit?.reload(); }

export function bindAppResources(): void {
  const panel = document.querySelector<HTMLElement>(".app-resources");
  if (!panel) return;
  // A shell rerender is still the same visit. Keep its timer, request
  // and controls instead of restarting a cold WSL read.
  if (visit?.locale === currentLocale()) {
    if (visit.panel !== panel) panel.replaceWith(visit.panel);
    return;
  }
  leaveAppResources();
  const list = panel.querySelector<HTMLElement>("[data-app-list]")!;
  const alert = panel.querySelector<HTMLElement>("[data-app-alert]")!;
  const loading = panel.querySelector<HTMLElement>("[data-app-loading]")!;
  const currentVisit: AppVisit = {panel, locale: currentLocale(), reload: () => {}, timer: 0, controller: new AbortController()};
  visit = currentVisit;
  let inventory: Inventory | undefined;
  let generation = 0;
  const reload = async (mode?: "summary" | string[]) => {
    if (!panel.isConnected || visit !== currentVisit || visit.reload !== reload) return;
    window.clearTimeout(visit.timer);
    const current = ++generation;
    if (inventory?.instances.length === 0) list.textContent = local("正在读取应用…","Loading apps…");
    const active = () => panel.isConnected && current === generation && visit === currentVisit && currentVisit.reload === reload;
    visit.timer = window.setTimeout(() => {
      if (!active()) return;
      if (!inventory?.instances.length) list.textContent = "";
      loading.textContent = local("正在检查应用状态。Windows 上首次启动 WSL 可能需要几秒钟。", "Checking apps. Starting WSL on Windows can take a few seconds.");
      loading.hidden = false;
    }, 1500);
    try {
      let result = await api.hostedApps(currentVisit.controller.signal, mode);
      if (!active()) return;
      window.clearTimeout(currentVisit.timer);
      loading.hidden = true;
      if (Array.isArray(mode) && inventory) {
        // Never replace unaffected rows with the partial retry response.
        const updated = new Map(result.instances.map(item => [item.id, item]));
        const requested = new Set(mode);
        const instances = inventory.instances.flatMap(item =>
          requested.has(item.id) ? updated.get(item.id) ?? [] : item);
        result = {...result, instances, partial: result.partial || inventory.partial};
      }
      const warning = panel.querySelector<HTMLElement>("[data-app-partial]")!;
      warning.hidden = !result.partial;
      warning.textContent = local("有应用配置损坏或无法读取，已跳过。请检查 AHA 数据目录。","Some app settings could not be read and were skipped. Check the AHA data directory.");
      inventory = result;
      const busy = result.instances.filter(item => item.state === "busy").map(item => item.id);
      const timedOut = !Array.isArray(mode) && result.location === "wsl"
        ? result.instances.filter(item => item.problem === "app_timeout").map(item => item.id) : [];
      list.innerHTML = rows(result, timedOut.length > 0);
      if (mode === "summary" && result.instances.some(item => item.state === "checking")) {
        // A brief visit that immediately switches tabs need not wake WSL.
        currentVisit.timer = window.setTimeout(() => reload(), 350);
      } else if (timedOut.length) {
        currentVisit.timer = window.setTimeout(() => reload([...timedOut, ...busy]), 2000);
      } else if (busy.length) {
        currentVisit.timer = window.setTimeout(() => reload(busy), 3000);
      }
    } catch (error) {
      if (!active()) return;
      window.clearTimeout(currentVisit.timer);
      loading.hidden = true;
      const failure = error as {name?: string; code?: string};
      const code = failure.name === "TimeoutError" || failure.name === "AbortError" ? "app_timeout" : failure.code;
      if (!inventory?.instances.length) list.textContent = "";
      else {
        // A failed read cannot leave a "Checking" label or the promise
        // of a retry on screen after the request has ended.
        const affected = Array.isArray(mode) ? new Set(mode) : undefined;
        inventory.instances = inventory.instances.map(item =>
          affected && !affected.has(item.id) ? item : {...item, state: "error", problem: code});
        list.innerHTML = rows(inventory);
      }
      alert.textContent = problem(code);
    }
  };
  currentVisit.reload = reload;
  panel.querySelector<HTMLButtonElement>("[data-app-refresh]")!.onclick = () => { alert.textContent = ""; void reload(); };
  panel.querySelector<HTMLButtonElement>("[data-app-create]")!.onclick = () => createDialog(refreshCurrentApps);
  list.onclick = async event => {
    const button = (event.target as Element).closest<HTMLButtonElement>("[data-act]");
    const row = button?.closest<HTMLElement>("[data-app-id]");
    const item = inventory?.instances.find(app => app.id === row?.dataset.appId);
    if (!button || !item || !row) return;
    const action = button.dataset.act;
    if (action === "bind") return createDialog(refreshCurrentApps, item);
    if (!action || item.state === "busy") return;
    if (action === "open" && revealAppViewer(item.id)) return;
    const identity = [item.name, item.location?.trim() || inventory?.location?.trim(), item.id].filter(Boolean).join(" · ");
    const warning = local("未保存的内容会丢失，所有共享视图将断开。","Unsaved changes will be lost and all shared views will disconnect.");
    const body: Record<string,string> = {};
    if (action === "rename") {
      const name = prompt(local("新名称","New name"), item.name)?.trim();
      if (!name || name === item.name) return;
      body.value = name;
    }
    if (action === "stop" && !confirm(identity + "\n" + warning + local("确认停止？", " Stop this app?"))) return;
    if (action === "rebuild" && !confirm(identity + "\n" + warning + local("用当前模板重建并启动？已保存的主目录文件会保留。", " Rebuild and start with the current template? Files saved in the home directory will remain."))) return;
    if (action === "delete" && !confirm(identity + "\n" + warning + local("删除实例并解除共享？保留专属数据，稍后可在此恢复或彻底清除。", " Delete the instance and revoke shares? Its data will stay here for recovery or permanent removal."))) return;
    if (action === "purge") {
      if (!confirm(identity + "\n" + local("彻底清除这个实例的专属文件？此操作无法撤销。", "Permanently erase this instance’s files? This cannot be undone."))) return;
      if (prompt(local("请输入应用名称确认清除","Enter the app name to confirm") + " · " + item.name) !== item.name) return;
      body.value = item.id;
    }
    // A pending list may still describe the app before this operation.
    // Its response must not re-enable controls until the write settles.
    generation++;
    window.clearTimeout(currentVisit.timer);
    loading.hidden = true;
    const request = Symbol();
    if (action === "open") currentVisit.openRequest = request;
    row.querySelectorAll("button").forEach(el => el.disabled = true);
    alert.textContent = "";
    row.querySelector(".browser-state")!.textContent = action === "stop" ? local("正在停止…","Stopping…") : local("处理中…","Working…");
    if (action === "rebuild" || (["start","open"].includes(action) && item.state !== "running")) {
      const progress = document.createElement("small");
      progress.className = "app-progress";
      progress.textContent = local("首次启动会构建镜像，可能需要几分钟。", "The first build can take several minutes.");
      row.append(progress);
    }
    try {
      if (action === "open") await startForViewer(item.id);
      else await changeApp(item.id, action, body);
      if (action === "open" && currentVisit === visit && currentVisit.openRequest === request && !document.querySelector("dialog[open]")) {
        openAppViewer(item, undefined, refreshCurrentApps);
      }
    } catch (error) {
      alert.textContent = problem((error as {code?: string}).code);
    } finally {
      refreshCurrentApps();
    }
  };
  void reload("summary");
}
