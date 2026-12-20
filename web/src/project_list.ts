import {api} from "./api.js";
import {currentLocale, t} from "./i18n.js";
import {icon} from "./icons.js";
import {renderWorkspaceDetection} from "./ui_helpers.js";
import type {Project, Task, Workspace} from "./types.js";

interface WorkspaceEntry {
  escapeHTML: (value: string) => string;
  workspaceEntryHTML: (className: string, options: {
    workspace?: string; project: string; reason: string; label?: string; content?: string; detailsID?: string;
  }) => string;
}

const copy = {
  "zh-CN": {
    choose: "选择工作区",
    noWorkspaces: "此项目还没有工作区。",
    archived: "该工作区已随渠道归档。",
    readOnly: "只读",
    readOnlyReason: "该工作区是其他设备的只读副本。",
    remote: "远程",
    "health.ready": "正常",
    "health.degraded": "部分可用",
    "health.error": "异常",
    "health.unknown": "状态未知",
    healthErrorReason: "工作区检测失败，请在项目详情刷新状态。",
    activeTasks: "{count} 个活动任务",
    taskCountUnavailable: "活动任务数暂不可用",
    lastUsed: "上次打开",
  },
  "en-US": {
    choose: "Choose a workspace",
    noWorkspaces: "This project has no workspaces yet.",
    archived: "This workspace was archived with its channel.",
    readOnly: "Read-only",
    readOnlyReason: "This workspace is a read-only copy from another device.",
    remote: "Remote",
    "health.ready": "Ready",
    "health.degraded": "Degraded",
    "health.error": "Error",
    "health.unknown": "Unknown health",
    healthErrorReason: "The workspace check failed. Refresh its status in the project details.",
    activeTasks: "Active tasks: {count}",
    taskCountUnavailable: "Active task count unavailable",
    lastUsed: "Last opened",
  },
};

function label(key: keyof typeof copy["en-US"], values: Record<string, number | string> = {}): string {
  return copy[currentLocale()][key].replace(/\{(\w+)\}/g, (_, name) => String(values[name] ?? ""));
}

function projectWorkspaceReason(workspace: Workspace): string {
  if (workspace.channel_retired) return label("archived");
  if (workspace.read_only) return label("readOnlyReason");
  if (workspace.health === "error") return label("healthErrorReason");
  if (!workspace.root_path) return t("workspaceViewer.workspaceUnavailable");
  return "";
}

function projectWorkspaceStatus(workspace: Workspace): string {
  return [workspace.locality === "remote" ? label("remote") : "",
    workspace.read_only || workspace.channel_retired ? label("readOnly") : ""].filter(Boolean).join(" · ");
}

function projectWorkspaceAction(project: Project, workspaces: Workspace[], {escapeHTML, workspaceEntryHTML}: WorkspaceEntry): string {
  const open = t("workspaceViewer.open");
  if (workspaces.length > 1) {
    return `<button type="button" class="icon-button" data-open-project-workspaces="${escapeHTML(project.id)}" aria-haspopup="dialog" title="${open}" aria-label="${open}">${icon("folder")}</button>`;
  }
  const workspace = workspaces[0];
  const reason = project.channel_retired ? label("archived")
    : workspace ? projectWorkspaceReason(workspace) : label("noWorkspaces");
  return workspaceEntryHTML("icon-button project-workspace-entry", {
    workspace: workspace?.id, project: project.id, reason,
  });
}

export function showProjectWorkspaces(project: Project, workspaces: Workspace[],
  {escapeHTML, workspaceEntryHTML}: WorkspaceEntry, bindWorkspaceEntries: (root: ParentNode) => void,
): void {
  const dialog = document.querySelector<HTMLDialogElement>("#project-workspace-dialog");
  if (!dialog) return;
  const choices = dialog.querySelector<HTMLElement>("[data-project-workspace-choices]")!;
  let last = "";
  try { last = localStorage.getItem(`aha2.projectWorkspace.${project.id}`) || ""; } catch {}
  choices.innerHTML = workspaces.filter(item => item.project_id === project.id).map(workspace => {
    const recent = last === workspace.id;
    const health = workspace.health === "ready" || workspace.health === "degraded" || workspace.health === "error"
      ? workspace.health : "unknown";
    const status = [label(`health.${health}`), projectWorkspaceStatus(workspace)].filter(Boolean).join(" · ");
    const reason = project.channel_retired ? label("archived") : projectWorkspaceReason(workspace);
    const detailsID = `project-workspace-details-${encodeURIComponent(workspace.id)}`;
    return workspaceEntryHTML(`project-workspace-option${recent ? " recent" : ""}`, {
      workspace: workspace.id, project: project.id, reason, label: workspace.name, detailsID,
      content: `<strong>${escapeHTML(workspace.name)}</strong>
        <span id="${detailsID}">${escapeHTML(status)} · <span data-project-workspace-count="${escapeHTML(workspace.id)}">${t("common.loading")}</span>${recent ? ` · ${label("lastUsed")}` : ""}</span>
        <small data-workspace-entry-reason ${reason ? "" : "hidden"}>${escapeHTML(reason)}</small>`,
    });
  }).join("");
  dialog.showModal();
  bindWorkspaceEntries(choices);
  const counts = [...choices.querySelectorAll<HTMLElement>("[data-project-workspace-count]")];
  // The main Task list is paged. Fetch summaries for this project so the
  // count also includes active Tasks outside the currently loaded page.
  void api.tasks(project.id, {summary: true}).then(({tasks}) => {
    const active = new Map<string, number>();
    for (const task of tasks) {
      if (task.status === "active") active.set(task.workspace_id, (active.get(task.workspace_id) || 0) + 1);
    }
    for (const count of counts) count.textContent = label("activeTasks", {count: active.get(count.dataset.projectWorkspaceCount!) || 0});
  }).catch(() => {
    for (const count of counts) count.textContent = label("taskCountUnavailable");
  });
}

function projectTimestampMs(value?: string): number {
  if (!value || value.startsWith("0001-01-01")) return 0;
  const ms = Date.parse(value);
  return Number.isFinite(ms) ? ms : 0;
}

export function sortProjectsByActivity(projects: readonly Project[]): Project[] {
  return [...projects].sort((left, right) => {
    const leftArchived = left.channel_retired === true ? 1 : 0;
    const rightArchived = right.channel_retired === true ? 1 : 0;
    if (leftArchived !== rightArchived) return leftArchived - rightArchived;
    const leftActive = left.active_task_count || 0;
    const rightActive = right.active_task_count || 0;
    const leftHasActive = leftActive > 0 ? 1 : 0;
    const rightHasActive = rightActive > 0 ? 1 : 0;
    if (leftHasActive !== rightHasActive) return rightHasActive - leftHasActive;
    const leftTaskAt = projectTimestampMs(left.last_task_active_at);
    const rightTaskAt = projectTimestampMs(right.last_task_active_at);
    if (leftTaskAt !== rightTaskAt) return rightTaskAt - leftTaskAt;
    if (leftActive !== rightActive) return rightActive - leftActive;
    const leftTasks = left.task_count || 0;
    const rightTasks = right.task_count || 0;
    if (leftTasks !== rightTasks) return rightTasks - leftTasks;
    const leftUpdated = projectTimestampMs(left.updated_at);
    const rightUpdated = projectTimestampMs(right.updated_at);
    if (leftUpdated !== rightUpdated) return rightUpdated - leftUpdated;
    return left.name.localeCompare(right.name) || left.id.localeCompare(right.id);
  });
}

export function partitionAndSortProjects(
  projects: readonly Project[],
  isSystemProject: (project: Project) => boolean,
): {business: Project[]; system: Project[]} {
  const business: Project[] = [];
  const system: Project[] = [];
  for (const project of projects) {
    if (isSystemProject(project) || project.channel_retired === true) system.push(project);
    else business.push(project);
  }
  return {
    business: sortProjectsByActivity(business),
    system: sortProjectsByActivity(system),
  };
}

export function renderProjectList({projects, workspaces, activeTaskCount, knowledgeCount, isSystemProject, projectTypeLabel, header, form, pagination, ...entry}: WorkspaceEntry & {
  projects: Project[];
  workspaces: Workspace[];
  activeTaskCount: number | undefined;
  knowledgeCount: number | undefined;
  isSystemProject: (project: Project) => boolean;
  projectTypeLabel: (type?: string) => string;
  header: string;
  form: string;
  pagination: string;
}): string {
  const {escapeHTML} = entry;
  const renderRows = (list: Project[]) => list.map(project => {
    const projectWorkspaces = workspaces.filter(item => item.project_id === project.id);
    const archived = project.channel_retired === true;
    const system = isSystemProject(project);
    return `<article class="list-row project-row" data-project="${escapeHTML(project.id)}">
      <div class="item-title"><span class="square-icon">${icon("projects")}</span><div><strong>${escapeHTML(project.name)}</strong><small>${projectTypeLabel(project.project_type)}${archived ? " · 渠道归档" : ""}</small></div><span class="row-actions">${projectWorkspaceAction(project, projectWorkspaces, entry)}${system ? `<span class="status warn">系统托管</span>` : ""}${archived ? `<span class="status warn">已归档</span><button type="button" data-delete-project="${escapeHTML(project.id)}" class="icon-button danger project-del" title="永久删除归档">${icon("close")}</button>` : system ? "" : `<button type="button" data-edit-project="${escapeHTML(project.id)}" class="icon-button" title="编辑项目">${icon("edit")}</button><button type="button" data-delete-project="${escapeHTML(project.id)}" class="icon-button project-del" title="删除项目">${icon("close")}</button>`}</span></div>
      <div class="chips">${projectWorkspaces.map(item => `<button type="button" class="link-button" data-workspace-focus="${escapeHTML(item.id)}">${item.locality === "remote" ? icon("server") : icon("monitor")}${escapeHTML([item.name, projectWorkspaceStatus(item), item.health === "error" ? label("health.error") : ""].filter(Boolean).join(" · "))}</button>`).join("") || (archived || system ? "<span>暂无 Workspace</span>" : `<button type="button" data-first-workspace>${t("flow.first")}</button>`)}</div>
      <button type="button" class="project-task-count" data-project-tasks="${escapeHTML(project.id)}" aria-haspopup="dialog" title="${t("flow.link")}"><strong>${project.task_count ?? 0}${icon("chevron-right")}</strong><small>${t("projects.taskLabel")} · ${label("activeTasks", {count: project.active_task_count ?? 0})}</small></button>
      ${projectWorkspaces.length ? `<div><strong>${projectWorkspaces.filter(item => item.health === "ready").length}/${projectWorkspaces.length}</strong><small>Workspace Ready</small></div>` : ""}
    </article>`;
  }).join("");
  const {business, system} = partitionAndSortProjects(projects, isSystemProject);
  const businessRows = renderRows(business);
  const systemSection = system.length
    ? `<section class="panel system-projects-panel" data-system-projects-panel><div class="panel-head"><strong>${t("projects.systemTitle")}</strong><span>${t("projects.systemSubtitle", {count: system.length})}</span></div>${renderRows(system)}</section>`
    : "";
  return `<section class="page">
    ${header}
    <div data-onboarding-host></div>
    <div class="metrics"><div><small>项目</small><strong>${projects.length}</strong></div><div><small>Workspace</small><strong>${workspaces.length}</strong></div><div><small>活动任务</small><strong>${activeTaskCount ?? "—"}</strong></div><div title="${escapeHTML(t("projects.knowledgeCountHint"))}"><small>知识</small><strong data-project-knowledge-count>${knowledgeCount ?? "—"}</strong></div></div>
    <div class="panel" data-business-projects-panel><div class="panel-head"><strong>${t("projects.businessTitle")}</strong><button id="refresh">${icon("refresh")}刷新</button></div>${businessRows || `<div class="empty">创建第一个项目，随后点开配置 Workspace。</div>`}${pagination}</div>
    ${systemSection}
    ${form}
    <dialog id="project-workspace-dialog" aria-labelledby="project-workspace-title">
      <div class="dialog-head"><h2 id="project-workspace-title">${label("choose")}</h2><button type="button" class="icon-button" data-close autofocus aria-label="${t("common.closeDialog")}">${icon("close")}</button></div>
      <div class="dialog-body project-workspace-choices" data-project-workspace-choices></div>
    </dialog>
  </section>`;
}


export function renderProjectWorkspaceRows(
  workspaces: Workspace[], archived: boolean, escapeHTML: (value: string) => string, allowTaskCreation: boolean,
): string {
  const rows = workspaces.map(item => `<article data-workspace-row="${escapeHTML(item.id)}" tabindex="-1" class="list-row ws-row ${item.read_only ? "read-only" : ""}">
    <div class="item-title">${item.locality === "remote" ? icon("server") : icon("monitor")}<div><strong>${escapeHTML(item.name)}</strong><small>${escapeHTML(item.root_path)}</small></div>
      <button type="button" class="workspace-task-link" data-workspace-tasks="${escapeHTML(item.id)}" aria-haspopup="dialog">${t("projects.viewTasks")}${icon("chevron-right")}</button></div>
    <div class="ws-meta"><small>${escapeHTML(item.transport)}${item.distro ? ` · ${escapeHTML(item.distro)}` : ""}</small><strong>${item.channel_retired ? "渠道归档只读" : item.read_only ? `只读 · ${escapeHTML(item.owner_device_id || "其他设备")}` : `本机 · ${escapeHTML(item.owner_device_id || t("flow.sync"))}`}</strong></div>
    ${archived ? "" : renderWorkspaceDetection(item)}
    ${archived ? `<span class="status warn">归档只读</span>` : item.read_only ? `<span class="row-actions workspace-remote-actions"><button type="button" data-takeover-workspace="${item.id}">${icon("copy")}接管到本机</button><button type="button" data-retire-remote-workspace="${item.id}" class="icon-button danger" title="移除孤立 Workspace">${icon("close")}</button></span><span class="status warn">远端只读</span>` : `<button data-detect="${item.id}">${icon("refresh")}${t("flow.detect")}</button><span class="row-actions">${allowTaskCreation && item.health === "ready" && !item.channel_retired && !item.system_builtin ? `<button type="button" data-new-task-workspace="${escapeHTML(item.id)}">${t("flow.new")}</button>` : ""}${item.active_runtime ? '<span class="status">运行工作区</span>' : ""}${item.system_builtin ? '<span class="status warn">系统内置</span>' : `<button type="button" data-edit-workspace="${item.id}" class="icon-button" title="编辑 Workspace">${icon("edit")}</button>${item.active_runtime ? "" : `<button type="button" data-delete-workspace="${item.id}" class="icon-button" title="删除 Workspace">${icon("close")}</button>`}`}</span>`}
  </article>`).join("");
  return rows;
}

export interface ProjectTaskSource {
  project: Project;
  workspace?: Workspace;
  title: string;
}

// Keep the list and its continuation local to this instance. A detail visit
// detaches the dialog without destroying its rows, scroll position or focus.
export function openProjectTasks(source: ProjectTaskSource, active: boolean, {
  escapeHTML, status, close, visit,
}: Pick<WorkspaceEntry, "escapeHTML"> & {
  status: (task: Task) => string;
  close: () => void;
  visit: (active: boolean, resume: () => void, task?: Task) => void;
}): void {
  const {project, workspace} = source;
  const dialog = document.createElement("dialog");
  dialog.className = "project-task-drawer";
  dialog.setAttribute("aria-labelledby", "project-task-heading");
  dialog.dataset.i18nIgnore = "";
  dialog.innerHTML = `<header>
    <div><small>${escapeHTML(workspace ? project.name + " · " + t("projects.workspaceTasks") : t("flow.link"))}</small>
      <h2 id="project-task-heading">${escapeHTML(source.title)}</h2></div>
    <button type="button" class="icon-button" data-drawer-close aria-label="${t("common.closeDialog")}">${icon("close")}</button>
    </header>
    <div class="project-task-tabs">
      <button type="button" data-drawer-filter="all">${t("projects.all")} <span>—</span></button>
      <button type="button" data-drawer-filter="active">${t("projects.active")} <span>—</span></button>
    </div>
    <div class="project-task-results"><div data-drawer-rows></div><div role="status"></div></div>
    <footer><button type="button" data-drawer-all>${t("projects.openAll")}${icon("chevron-right")}</button></footer>`;
  const results = dialog.querySelector<HTMLElement>(".project-task-results")!;
  const rows = dialog.querySelector<HTMLElement>("[data-drawer-rows]")!;
  const hint = dialog.querySelector<HTMLElement>('[role="status"]')!;
  const tabs = [...dialog.querySelectorAll<HTMLButtonElement>("[data-drawer-filter]")];
  const items = new Map<string, Task>();
  let cursor = "";
  let version = 0;
  let loading = false;
  let selected: HTMLElement | undefined;

  async function load(append = false): Promise<void> {
    if (append && loading) return;
    const request = ++version;
    const fromKeyboard = hint.querySelector("button:focus-visible") !== null;
    const firstNew = append ? rows.childElementCount : 0;
    loading = true;
    if (!append) {
      cursor = "";
      selected = undefined;
      items.clear();
      rows.replaceChildren();
      results.scrollTop = 0;
    }
    for (const tab of tabs) tab.setAttribute("aria-pressed", String((tab.dataset.drawerFilter === "active") === active));
    if (fromKeyboard) {
      hint.tabIndex = -1;
      hint.focus({preventScroll: true});
    }
    hint.textContent = t("common.loading");
    try {
      const page = await api.tasks(project.id, {
        search: "", searchProjects: [project.id], searchWorkspace: workspace?.id,
        searchStatuses: active ? ["active"] : [], limit: 50, order: "attention", summary: true, cursor,
      });
      if (request !== version) return;
      const counts = page.scope?.status;
      if (!counts || page.tasks.some(item => item.project_id !== project.id ||
          (workspace && item.workspace_id !== workspace.id) || (active && item.status !== "active"))) {
        throw new Error("Unexpected task scope");
      }
      tabs[0].querySelector("span")!.textContent = String(Object.values(counts).reduce((a, b) => a + b, 0));
      tabs[1].querySelector("span")!.textContent = String(counts.active || 0);
      const next = page.has_more ? page.next_cursor : "";
      cursor = next && next !== cursor ? next : "";
      const chunk = page.tasks.map(task => {
        if (items.has(task.id)) return "";
        items.set(task.id, task);
        return `<button type="button" data-drawer-task="${escapeHTML(task.id)}">
          <span><small>${escapeHTML(task.code || task.id)}${task.read_only ? " · " + t("common.readOnly") : ""}</small>
          <strong>${escapeHTML(task.title)}</strong></span>${status(task)}</button>`;
      }).join("");
      rows.insertAdjacentHTML("beforeend", chunk);
      hint.innerHTML = cursor ? `<button type="button" data-drawer-more>${t("projects.more")}</button>`
        : items.size ? "" : t(active ? "projects.noActive" : "projects.emptyTasks");
    } catch (error) {
      if (request !== version) return;
      if ((error as {code?: string}).code === "invalid_cursor") cursor = "";
      hint.innerHTML = `${t("projects.failed")} <button type="button" data-drawer-retry>${t("common.retry")}</button>`;
    } finally {
      if (request === version) {
        loading = false;
        if (fromKeyboard && document.activeElement === hint) {
          const target = rows.children[firstNew] as HTMLElement | undefined;
          (target || hint.querySelector("button") || tabs[active ? 1 : 0]).focus();
        }
      }
    }
  }

  function show(target?: HTMLElement, scroll = 0): void {
    document.getElementById("app")!.append(dialog);
    dialog.showModal();
    (target || tabs[active ? 1 : 0]).focus({preventScroll: true});
    results.scrollTop = scroll;
  }
  function detach(): void {
    dialog.close();
    dialog.remove();
  }
  function dismiss(): void {
    version++;
    detach();
    close();
  }
  dialog.oncancel = event => { event.preventDefault(); dismiss(); };
  dialog.onclick = event => {
    if (!(event.target instanceof Element)) return;
    if (event.target === dialog) {
      if (event.clientX < dialog.getBoundingClientRect().left) dismiss();
      return;
    }
    const button = event.target.closest("button");
    if (!button) return;
    if (button.hasAttribute("data-drawer-close")) return dismiss();
    if (button.dataset.drawerFilter) {
      const next = button.dataset.drawerFilter === "active";
      if (next !== active) {
        active = next;
        void load();
      }
      return;
    }
    if (button.matches("[data-drawer-more], [data-drawer-retry]")) {
      void load(Boolean(cursor));
      return;
    }
    const task = items.get(button.dataset.drawerTask || "");
    if (!task && !button.hasAttribute("data-drawer-all")) return;
    if (task) {
      selected?.removeAttribute("aria-current");
      selected = button;
      selected.setAttribute("aria-current", "true");
    }
    const scroll = results.scrollTop;
    detach();
    visit(active, () => show(button, scroll), task);
  };
  show();
  void load();
}
