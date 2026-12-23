import {renderMarkdown} from "./markdown.js";
import {formatDateTime} from "./date_time.js";
import {layoutPixels, layoutRect} from "./ui_helpers.js";
import {api, workspaceViewerEndpoints} from "./api.js";
import {currentLocale, t} from "./i18n.js";
import {icon} from "./icons.js";
import {terminalLabel, workspaceTerminals} from "./workspace_terminal.js";

type Scope = "pair" | "file" | "uncommitted" | "base" | "commit";
type Mode = "files" | "changes";

const commitPageSize = 20;

interface Change {
  path: string;
  status?: string;
  added: number;
  deleted: number;
  binary?: boolean;
  masked?: boolean;
  gitlink?: {old?: string; new?: string; index?: string};
  submodule?: string;
}

interface Commit {
  id: string;
  short: string;
  subject: string;
  author: string;
  date: number;
  files: Change[];
  truncated: boolean;
}

interface Branch {
  ref: string;
  name: string;
}

interface ViewerState {
  name: string;
  taskTitle: string;
  taskCode: string;
  isGit: boolean;
  version?: string;
  branch?: string;
  checkedOutBranch?: string;
  branchOptions?: Branch[];
  localBranchesTruncated?: boolean;
  remoteBranchesTruncated?: boolean;
  head?: string;
  base?: string;
  baseFallback?: boolean;
  baseAtHead?: boolean;
  baselineAvailable: boolean;
  worktrees?: Worktree[];
  mergeBase?: string;
  noCommonAncestor?: boolean;
  ahead: number;
  behind: number;
  branches: string[];
  uncommitted: Change[];
  baseChanges: Change[];
  commits: Commit[];
  truncated: boolean;
  repositories?: Repository[];
  repositoriesTruncated?: boolean;
  repositoryDeadlineReached?: boolean;
  repositorySizeReached?: boolean;
  repositoryUnavailable?: boolean;
}

interface Repository {
  id: string;
  name: string;
  path: string;
  readable: boolean;
  dirty?: boolean;
}

interface Worktree {
  id: string;
  name: string;
  path?: string;
  branch?: string;
  head?: string;
  main: boolean;
  default: boolean;
  task: boolean;
  outsideRoot?: boolean;
  taskSlug?: string;
  unavailable?: "missing" | "unreadable";
}

interface Entry {
  path: string;
  kind: "directory" | "file" | "symlink" | "other";
  size: number;
  mtime: string;
  masked?: boolean;
}

interface Tree {
  entries: Entry[];
  truncated: boolean;
}

interface Content {
  text: string;
  placeholder?: string;
  truncated?: boolean;
}

interface Tab {
  repo: string;
  branch: string;
  base: string;
  path: string;
  scope: Scope;
  commit: string;
  content?: Content;
  error?: string;
  top?: number;
  left?: number;
  preview?: boolean;
}

const copy: Record<string, Record<string, string>> = {
  "zh-CN": {
    title: "工作区查看器",
    artifactsOnly: "已隐藏此目录中的构建产物，取消勾选即可查看。", quick: "快速打开文件或路径", hide: "隐藏构建产物", jump: "跳到行", source: "源码", md: "预览 Markdown",
    wide: "放大代码区", restoreView: "恢复布局", historyLabel: "历史提交差异", relative: "相对 {base}",
    noBase: "未与分支比较，可在顶部选择基线。", historyCount: "已加载历史",
    compare: "比较这两个提交", into: "进入子仓", splitCount: "{files} 个文件 · {links} 个子模块指针",
    checked: "当前检出", findMore: "仅显示部分结果，请输入完整路径", pickFile: "从左侧选择文件，或按 Ctrl+P 快速打开",
    retryRead: "重新加载", atRoot: "根目录",
    navigation: "工作区导航",
    fileSidebar: "工作区文件栏",
    collapseSidebar: "收起文件栏",
    expandSidebar: "展开文件栏",
    resizeSidebar: "调整文件栏宽度",
    resetSidebar: "恢复文件栏默认宽度",
    preview: "内容预览",
    baseline: "基线",
    branch: "分支",
    currentBranch: "当前分支",
    localBranches: "本地分支",
    remoteBranches: "远程分支",
    localBranchesTruncated: "本地分支列表已截断。",
    remoteBranchesTruncated: "远程分支列表达到读取上限，可能不完整。",
    invalidBranch: "所选分支不存在或已不可用。",
    repository: "仓库",
    repositoryUnavailableLabel: "{name}（不可用）",
    repositoryUnavailable: "这个仓库尚未初始化，或无法读取 Git 数据。请从顶部切换仓库或 worktree。",
    dirtyRepository: "{name} · 有未提交变更",
    dirtySubmodule: "子模块有未提交变更",
    gitlinkDiff: "{path} · 子模块指针变更",
    invalidRepository: "找不到所选仓库，或该仓库已不在工作区仓库列表中。",
    repositoryRecovered: "所选仓库已不可用，已切回工作区根仓库。",
    repositoriesTruncated: "子模块列表可能不完整。",
    repositoryDeadlineReached: "读取子模块登记超时。",
    repositorySizeReached: "仓库列表达到数据大小上限。",
    repositoryScanIncomplete: "子模块登记未读取完整，暂时无法确认所选仓库。",
    gitlinkChange: "子模块更新 {old} → {new}",
    gitlinkMissing: "无",
    baselineFallback: "仓库中没有基线 {requested}，当前使用 {actual}。",
    detached: "分离 HEAD · {head}",
    automatic: "自动",
    automaticBase: "自动 · {base}",
    comparison: "领先 {ahead} 个提交，落后 {behind} 个提交",
    nonGit: "非 Git 工作区",
    changes: "变更",
    files: "文件",
    worktreeFiles: "工作区文件",
    worktree: "工作区",
    switchWorktree: "切换 worktree",
    taskWorktree: "任务 worktree",
    mainWorktree: "主 worktree",
    outsideWorktree: "Workspace 根外",
    missingWorktree: "目录已不存在",
    unreadableWorktree: "目录或 Git 信息不可读",
    invalidWorktree: "所选 worktree 已不在可查看的列表中。",
    unavailableWorktree: "所选 worktree 已不存在或无法读取。",
    worktreeSwitchFailed: "切换 worktree 失败。{reason}",
    uncommitted: "未提交变更",
    commits: "当前分支的提交",
    baselineOnly: "只看基线之后",
    baselineOnlyUnavailable: "当前没有可用基线，显示当前分支的提交。",
    noCommitsAfterBase: "相对基线暂无新提交，取消勾选可查看完整历史。",
    commitFileCount: "{count} 个文件",
    baseChanges: "与基线的差异",
    noCommonAncestor: "该分支与基线无共同祖先，无法计算基线差异。",
    noChanges: "没有文件变更",
    noCommits: "暂无提交",
    loadMoreCommits: "加载更多",
    noSubject: "无提交说明",
    commitInfo: "{subject}\n完整哈希 {hash}\n作者 {author}\n提交时间 {date}",
    copyCommit: "复制完整提交哈希",
    copiedCommit: "已复制完整提交哈希。",
    copyCommitFailed: "无法复制完整提交哈希。",
    tabs: "已打开的文件",
    closeTab: "关闭 {file}",
    closeAll: "关闭全部",
    empty: "从左侧选择文件或变更查看内容。",
    emptyFolder: "这个目录是空的。",
    emptyFile: "这个文件是空的。",
    noDiff: "当前选项下没有差异。",
    ignoreWhitespace: "忽略空白",
    wrap: "自动换行",
    previous: "上一处差异",
    next: "下一处差异",
    maskedLabel: "已遮蔽",
    binaryLabel: "二进制",
    masked: "这个文件的内容已遮蔽。",
    binary: "二进制文件无法预览。",
    tooLarge: "文件超过 1 MiB，无法预览。",
    truncatedList: "列表已截断。",
    truncatedDiff: "差异过大，已截断。",
    bytes: "{size} 字节",
    notFound: "找不到该任务。",
    gitFailed: "读取工作区的 Git 信息失败。",
    missing: "找不到该文件或目录。",
    invalidPath: "无法读取这个路径。符号链接和工作区之外的路径不可查看。",
    invalidRevision: "所选基线或提交已不可用。",
    failed: "读取工作区失败，请刷新重试。",
  },
  "en-US": {
    title: "Workspace viewer",
    artifactsOnly: "Only hidden build artifacts here. Uncheck the filter to see them.", quick: "Quick open by file or path", hide: "Hide build artifacts", jump: "Go to line", source: "Source", md: "Markdown preview",
    wide: "Enlarge code", restoreView: "Restore layout", historyLabel: "Historical commit diff", relative: "Against {base}",
    noBase: "Choose a base above to compare branches.", historyCount: "Loaded history",
    compare: "Compare these commits", into: "Open repository", splitCount: "{files} files · {links} submodule pointers",
    checked: "Checked out", findMore: "Partial results. Enter a full path.", pickFile: "Choose a file or press Ctrl+P to open a path",
    retryRead: "Reload", atRoot: "Root",
    navigation: "Workspace navigation",
    fileSidebar: "Workspace file sidebar",
    collapseSidebar: "Collapse file sidebar",
    expandSidebar: "Expand file sidebar",
    resizeSidebar: "Resize file sidebar",
    resetSidebar: "Reset file sidebar width",
    preview: "Content preview",
    baseline: "Base",
    branch: "Branch",
    currentBranch: "Current branch",
    localBranches: "Local branches",
    remoteBranches: "Remote branches",
    localBranchesTruncated: "Local branch list truncated.",
    remoteBranchesTruncated: "The remote branch list reached its scan limit and may be incomplete.",
    invalidBranch: "The selected branch is missing or unavailable.",
    repository: "Repository",
    repositoryUnavailableLabel: "{name} (unavailable)",
    repositoryUnavailable: "This repository has not been initialized or its Git data could not be read. Choose another repository or worktree above.",
    dirtyRepository: "{name} · uncommitted changes",
    dirtySubmodule: "Submodule has uncommitted changes",
    gitlinkDiff: "{path} · Submodule pointer changes",
    invalidRepository: "The selected repository is missing or is no longer in the workspace repository list.",
    repositoryRecovered: "The selected repository is unavailable. Showing the workspace root.",
    repositoriesTruncated: "The submodule list may be incomplete.",
    repositoryDeadlineReached: "Reading registered submodules timed out.",
    repositorySizeReached: "The repository list reached its size limit.",
    repositoryScanIncomplete: "The registered submodule list is incomplete. The selected repository could not be verified.",
    gitlinkChange: "Submodule update {old} → {new}",
    gitlinkMissing: "None",
    baselineFallback: "Base {requested} is unavailable in this repository. Using {actual}.",
    detached: "Detached HEAD · {head}",
    automatic: "Automatic",
    automaticBase: "Automatic · {base}",
    comparison: "{ahead} commits ahead, {behind} behind",
    nonGit: "Non-Git workspace",
    changes: "Changes",
    files: "Files",
    worktreeFiles: "Working tree files",
    worktree: "Working tree",
    switchWorktree: "Switch worktree",
    taskWorktree: "Task worktree",
    mainWorktree: "Main worktree",
    outsideWorktree: "Outside workspace root",
    missingWorktree: "Directory no longer exists",
    unreadableWorktree: "Cannot read directory or Git data",
    invalidWorktree: "The selected worktree is no longer in the available list.",
    unavailableWorktree: "The selected worktree is missing or unreadable.",
    worktreeSwitchFailed: "Unable to switch worktrees. {reason}",
    uncommitted: "Uncommitted changes",
    commits: "Current branch commits",
    baselineOnly: "Only commits after base",
    baselineOnlyUnavailable: "No usable base. Showing commits on the current branch.",
    noCommitsAfterBase: "No commits after the base. Clear the checkbox to see the full history.",
    commitFileCount: "{count} files",
    baseChanges: "Diff against base",
    noCommonAncestor: "This branch and the base have no common ancestor. The diff against base is unavailable.",
    noChanges: "No changed files",
    noCommits: "No commits",
    loadMoreCommits: "Load more",
    noSubject: "No commit message",
    commitInfo: "{subject}\nFull hash {hash}\nAuthor {author}\nCommitted {date}",
    copyCommit: "Copy full commit hash",
    copiedCommit: "Full commit hash copied.",
    copyCommitFailed: "Unable to copy the full commit hash.",
    tabs: "Open files",
    closeTab: "Close {file}",
    closeAll: "Close all",
    empty: "Select a file or a change to preview it.",
    emptyFolder: "This folder is empty.",
    emptyFile: "This file is empty.",
    noDiff: "No differences with the current options.",
    ignoreWhitespace: "Ignore whitespace",
    wrap: "Wrap lines",
    previous: "Previous hunk",
    next: "Next hunk",
    maskedLabel: "Hidden",
    binaryLabel: "Binary",
    masked: "This file’s contents are hidden.",
    binary: "Binary file preview is unavailable.",
    tooLarge: "This file exceeds the 1 MiB preview limit.",
    truncatedList: "This list is truncated.",
    truncatedDiff: "This diff exceeds the display limit and was truncated.",
    bytes: "{size} bytes",
    notFound: "Task not found.",
    gitFailed: "Unable to read Git information for this workspace.",
    missing: "File or folder not found.",
    invalidPath: "This path cannot be read. Symlinks and paths outside the workspace are unavailable.",
    invalidRevision: "The selected base or commit is unavailable.",
    failed: "Unable to read the workspace. Refresh to try again.",
  },
};

const errorLabels: Record<string, string> = {
  task_not_found: "notFound",
  workspace_viewer_unavailable: "unavailable",
  workspace_viewer_transport_unsupported: "transport",
  workspace_viewer_git_failed: "gitFailed",
  workspace_viewer_path_not_found: "missing",
  workspace_viewer_invalid_path: "invalidPath",
  workspace_viewer_invalid_revision: "invalidRevision",
  workspace_viewer_invalid_branch: "invalidBranch",
  workspace_viewer_invalid_worktree: "invalidWorktree",
  workspace_viewer_worktree_unavailable: "unavailableWorktree",
  workspace_viewer_invalid_repository: "invalidRepository",
  workspace_viewer_repository_unavailable: "repositoryUnavailable",
  workspace_viewer_repository_discovery_incomplete: "repositoryScanIncomplete",
  workspace_viewer_not_git: "nonGit",
};

function label(key: string, values?: Record<string, string | number>): string {
  const text = copy[currentLocale()][key];
  return text ? text.replace(/\{(\w+)\}/g, (match, name) => String(values?.[name] ?? match))
    : t(`workspaceViewer.${key}`, values);
}

function errorText(reason: unknown): string {
  return label(errorLabels[(reason as {code?: string})?.code || ""] || "failed");
}

function html(value: unknown): string {
  return String(value ?? "").replaceAll("&", "&amp;").replaceAll("<", "&lt;")
    .replaceAll(">", "&gt;").replaceAll('"', "&quot;").replaceAll("'", "&#39;");
}

function fileName(path: string): string {
  return path.slice(path.lastIndexOf("/") + 1);
}

function fileHTML(text: string, path: string): string {
  const syntax = /\.(?:[cm]?[jt]sx?|json|py|go|rs|cpp|c|h|java|sh|css|sql|yaml|toml)$/i.test(path);
  const tokens = /\/\/.*|#.*|"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|\b(?:func|def|type|struct|interface|class|return|import|package|export|const|let|var|async|await|if|else|for|while|break|switch|case|true|false|null|nil|void|int|string|new|fn|pub|use|from|\d+)\b/g;
  return text.split("\n").map((line, index) => {
    let out = "", offset = 0;
    if (syntax && line.length < 4096) for (const match of line.matchAll(tokens)) {
      const value = match[0];
      const kind = /^[#/]/.test(value) ? "comment" : /^['"]/.test(value) ? "string" : "keyword";
      out += html(line.slice(offset, match.index)) + `<span class="wv-${kind}">${html(value)}</span>`;
      offset = match.index! + value.length;
    }
    return `<span data-line="${index + 1}">${out}${html(line.slice(offset))}</span>`;
  }).join("\n");
}

function markdownPreview(text: string): string {
  // Parse in an inert template. Workspace files must not load remote images.
  const fragment = document.createElement("template");
  fragment.innerHTML = renderMarkdown(text);
  fragment.content.querySelectorAll("img").forEach(image => image.replaceWith(image.alt));
  return fragment.innerHTML;
}

function diffHTML(text: string): string {
  const groups: string[] = [];
  let start = 0;
  let groupStart = 0;
  let kind = "";
  let inHunk = false;
  const flush = (end: number) => {
    if (end > groupStart) groups.push(`<span class="wv-line ${kind}">${html(text.slice(groupStart, end))}</span>`);
    groupStart = end;
  };
  while (start < text.length) {
    const end = text.indexOf("\n", start);
    const next = end === -1 ? text.length : end + 1;
    let nextKind = "";
    if (text.startsWith("@@", start)) {
      nextKind = "wv-hunk";
      inHunk = true;
    } else if (!inHunk) nextKind = "wv-diff-header";
    else if (text[start] === "+") nextKind = "wv-added";
    else if (text[start] === "-") nextKind = "wv-deleted";
    if (nextKind !== kind || kind === "wv-hunk") {
      flush(start);
      kind = nextKind;
    }
    start = next;
  }
  flush(text.length);
  return groups.join("");
}

function bindFileSidebar(layout: HTMLElement): void {
  const key = "aha2.workspace-viewer.sidebar-layout";
  const minWidth = 220;
  const side = layout.querySelector<HTMLElement>(".wv-side")!;
  const content = layout.querySelector<HTMLElement>("#wv-side-content")!;
  const toggle = layout.querySelector<HTMLButtonElement>(".wv-side-toggle")!;
  const reset = layout.querySelector<HTMLButtonElement>(".wv-side-reset")!;
  const resizer = layout.querySelector<HTMLElement>(".wv-side-resizer")!;
  let width = 0;
  let collapsed = false;
  try {
    const saved = JSON.parse(localStorage.getItem(key) || "{}");
    if (Number.isFinite(saved.width) && saved.width > 0) width = saved.width;
    collapsed = saved.collapsed === true;
  } catch {}

  function save(): void {
    try { localStorage.setItem(key, JSON.stringify({width, collapsed})); } catch {}
  }

  function maxWidth(): number {
    return Math.max(minWidth, Math.min(640, Math.floor(layout.clientWidth * 0.55)));
  }

  function clampWidth(value: number): number {
    return Math.max(minWidth, Math.min(maxWidth(), Math.round(value)));
  }

  function applyWidth(): void {
    if (width) layout.style.setProperty("--wv-side-width", clampWidth(width) + "px");
    else layout.style.removeProperty("--wv-side-width");
    resizer.setAttribute("aria-valuemin", String(minWidth));
    resizer.setAttribute("aria-valuemax", String(maxWidth()));
    resizer.setAttribute("aria-valuenow", String(clampWidth(layoutRect(side).width)));
  }

  function render(): void {
    layout.classList.toggle("side-collapsed", collapsed);
    content.hidden = collapsed;
    resizer.hidden = collapsed;
    reset.hidden = collapsed;
    toggle.setAttribute("aria-expanded", String(!collapsed));
    toggle.title = label(collapsed ? "expandSidebar" : "collapseSidebar");
    toggle.setAttribute("aria-label", toggle.title);
    toggle.innerHTML = icon(collapsed ? "chevron-right" : "chevron-left");
    applyWidth();
  }

  function resetWidth(): void {
    width = 0;
    applyWidth();
    save();
  }

  toggle.addEventListener("click", () => {
    collapsed = !collapsed;
    render();
    save();
  });
  reset.addEventListener("click", resetWidth);
  resizer.addEventListener("dblclick", resetWidth);
  resizer.addEventListener("keydown", event => {
    if (event.key === "Enter") {
      event.preventDefault();
      resetWidth();
      return;
    }
    const step = event.key === "ArrowRight" ? 8 : event.key === "ArrowLeft" ? -8 : 0;
    if (event.key !== "Home" && event.key !== "End" && !step) return;
    event.preventDefault();
    const current = layoutRect(side).width;
    width = clampWidth(event.key === "Home" ? minWidth : event.key === "End" ? maxWidth() : current + step);
    applyWidth();
    save();
  });
  let drag: {id: number; x: number; width: number} | undefined;
  resizer.addEventListener("pointerdown", event => {
    if (event.button !== 0) return;
    event.preventDefault();
    resizer.focus({preventScroll: true});
    drag = {id: event.pointerId, x: event.clientX, width: layoutRect(side).width};
    resizer.setPointerCapture(event.pointerId);
  });
  resizer.addEventListener("pointermove", event => {
    if (drag?.id !== event.pointerId) return;
    width = clampWidth(drag.width + layoutPixels(event.clientX - drag.x));
    applyWidth();
  });
  resizer.addEventListener("lostpointercapture", () => {
    drag = undefined;
    save();
  });
  new ResizeObserver(applyWidth).observe(layout);
  render();
}

export function mountWorkspaceViewer(host: HTMLElement, copyText: (value: string) => Promise<void>): void {
  host.innerHTML = `<section class="workspace-viewer" data-i18n-ignore>
    <header class="wv-header"></header>
    <div class="wv-notice" role="status" hidden></div>
    <span class="visually-hidden" role="status" data-wv-copy-status></span>
    <div class="wv-layout">
      <aside class="wv-side" aria-label="${label("fileSidebar")}">
        <div class="wv-side-actions">
          <button class="wv-side-toggle" type="button" aria-controls="wv-side-content"></button>
          <button class="wv-side-reset" type="button" aria-label="${label("resetSidebar")}" title="${label("resetSidebar")}">${icon("refresh")}</button>
        </div>
        <div id="wv-side-content" class="wv-side-content">
          <nav class="wv-modes" aria-label="${label("navigation")}"></nav>
          <div class="wv-find" hidden>
            <input type="search" data-wv-quick placeholder="${label("quick")}" aria-label="${label("quick")}">
            <label><input type="checkbox" data-wv-hide> ${label("hide")}</label>
          </div><div class="wv-navigator"></div>
        </div>
        <div class="wv-side-resizer" role="separator" aria-label="${label("resizeSidebar")}" aria-orientation="vertical" aria-controls="wv-side-content" tabindex="0" title="${label("resetSidebar")}"></div>
      </aside>
      <section class="wv-editor" aria-label="${label("preview")}">
        <div class="wv-tabs"></div>
        <div class="wv-content"></div>
        <div class="wv-drawers"></div>
      </section>
    </div>
  </section>`;
  const root = host.querySelector<HTMLElement>(".workspace-viewer")!;
  bindFileSidebar(root.querySelector<HTMLElement>(".wv-layout")!);
  const header = root.querySelector<HTMLElement>(".wv-header")!;
  const notice = root.querySelector<HTMLElement>(".wv-notice")!;
  const copyStatus = root.querySelector<HTMLElement>("[data-wv-copy-status]")!;
  const modes = root.querySelector<HTMLElement>(".wv-modes")!;
  const navigation = root.querySelector<HTMLElement>(".wv-navigator")!;
  const tabBar = root.querySelector<HTMLElement>(".wv-tabs")!;
  const content = root.querySelector<HTMLElement>(".wv-content")!;
  const url = new URL(window.location.href);
  const task = url.searchParams.get("task") || "";
  let workspaceID = url.searchParams.get("workspace") || "";
  let workspaces: {id: string; name: string}[] = [];
  const terminal = workspaceTerminals(root.querySelector<HTMLElement>(".wv-drawers")!, id => workspaceViewerEndpoints(task, id).terminal);
  if (task || workspaceID) terminal.show(workspaceID);
  let initialFile = url.searchParams.get("file");
  const initialScope = url.searchParams.get("scope");
  const initialFileRepo = url.searchParams.get("fileRepo");
  const initialFileBase = url.searchParams.get("fileBase");
  const initialFileBranch = url.searchParams.get("fileBranch");
  let loaded = false;
  let mode: Mode = url.searchParams.get("tab") === "files" ? "files" : "changes";
  let base = url.searchParams.get("base") || "";
  let repo = url.searchParams.get("repo") || "";
  let branch = url.searchParams.get("branch") || "";
  let worktree = "";
  let baselineOnly = false;
  let preferBaselineOnly = true;
  const quick = root.querySelector<HTMLInputElement>("[data-wv-quick]")!;
  const hide = root.querySelector<HTMLInputElement>("[data-wv-hide]")!;
  const savedTabs = new Map<string, Tab>();
  const savedNavigation = new Map<string, {scroll: number; mode: Mode; folders: string[]}>();
  type Comparison = {repo: string; base: string; commit: string; files?: Change[]; truncated?: boolean; error?: string};
  let pair: Comparison | undefined;
  let repositoryNotice = "";
  const repositoryBases = new Map<string, string>();
  const repositoryBranches = new Map<string, string>();
  if (initialFileRepo !== null && initialFileBranch !== null) repositoryBranches.set(initialFileRepo, initialFileBranch);
  let branchMenu: {options: Branch[]; current: string; title: string; checkedOutRef: string; notices: string[]} | undefined;
  let repositories: Repository[] = [];
  let worktrees: Worktree[] = [];
  let state: ViewerState | undefined;
  let wrap = false;
  let ignoreWhitespace = false;
  let selected: Tab | undefined;
  let statusRequest: AbortController | undefined;
  let contentRequest: AbortController | undefined;
  let treeSession = new AbortController();
  let currentHunk = -1;
  const tabs: Tab[] = [];
  const expandedFolders = new Set([""]);
  const expandedCommits = new Set<string>();
  const tree = new Map<string, Tree>();
  const treeErrors = new Map<string, string>();
  const treeRequests = new Map<string, Promise<void>>();
  let groupOpen = true;
  let commitsOpen = true;
  let visibleCommitCount = commitPageSize;
  let baseOpen = false;

  function read<T>(view: string, params: Record<string, string>, signal: AbortSignal, repository = repo, checkout = worktree): Promise<T> {
    const query = new URLSearchParams(params);
    if (repository) query.set("repo", repository);
    if (checkout) query.set("worktree", checkout);
    const target = workspaceViewerEndpoints(task, workspaceID);
    return api.request<T>(`${target.view}/${view}?${query}`, {signal});
  }

  function showNotice(message = repositoryNotice): void {
    repositoryNotice = message;
    notice.textContent = [pair?.error, message].filter(Boolean).join(" ");
    notice.hidden = !notice.textContent;
  }

  function saveLocation(): void {
    if (worktree) return;
    const next = new URL(window.location.href);
    next.search = new URLSearchParams(task ? {task, tab: mode} : {tab: mode}).toString();
    if (workspaceID) next.searchParams.set("workspace", workspaceID);
    const savedBase = base || (!repo ? state?.base : "");
    if (savedBase) next.searchParams.set("base", savedBase);
    if (repo) next.searchParams.set("repo", repo);
    if (branch) next.searchParams.set("branch", branch);
    if (selected) {
      next.searchParams.set("file", selected.path);
      next.searchParams.set("scope", selected.scope);
      if (selected.commit) next.searchParams.set("commit", selected.commit);
      if (selected.scope === "pair") next.searchParams.set("fileBase", selected.base);
      if (selected.scope !== "file" && selected.branch !== (selected.repo === repo ? branch : "")) {
        next.searchParams.set("fileBranch", selected.branch);
      }
      if (selected.repo !== repo) {
        next.searchParams.set("fileRepo", selected.repo);
        if (selected.scope === "base" && selected.base) next.searchParams.set("fileBase", selected.base);
      }
    }
    history.replaceState(null, "", next);
  }

  function renderHeader(): void {
    const focused = document.activeElement?.closest("select, button");
    const focusAttr = focused && header.contains(focused) ? [...focused.attributes].find(attr => attr.name.startsWith("data-wv-"))?.name : undefined;
    const current = branchMenu?.current || label("currentBranch");
    const options = branchMenu?.options || [];
    const selectedBranch = options.find(option => option.ref === branch);
    const branchTitle = selectedBranch?.name || branch || branchMenu?.title || current;
    const branchNotices = branchMenu?.notices || [];
    const branchOptions = (prefix: string) => options.filter(option =>
      option.ref.startsWith(prefix) && (option.ref !== branchMenu?.checkedOutRef || option.ref === branch))
      .map(({ref, name}) => `<option value="${html(ref)}" ${ref === branch ? "selected" : ""}>${html(name)}</option>`).join("");
    const local = branchOptions("refs/heads/");
    const remote = branchOptions("refs/remotes/");
    const baseline = state?.base || "";
    const shortBase = /^[a-f0-9]{40,64}$/.test(baseline) ? baseline.slice(0, 8) : baseline;
    const choices = new Set(state?.branches || []);
    const visibleBase = state?.baseFallback ? "" : base;
    if (visibleBase) choices.add(visibleBase);
    const automatic = shortBase ? label("automaticBase", {base: shortBase}) : label("automatic");
    const baseTitle = state?.baseFallback ? label("baselineFallback", {requested: base, actual: baseline || label("noCommits")})
      : visibleBase || (baseline ? label("automaticBase", {base: baseline}) : automatic);
    const repositoryLabel = (item: Repository) => {
      const name = item.path || item.name || state?.name || label("title");
      if (!item.readable) return label("repositoryUnavailableLabel", {name});
      return item.dirty ? label("dirtyRepository", {name}) : name;
    };
    const currentRepository = repositories.find(item => item.id === repo);
    terminal.repository(!worktree && state && repo && currentRepository?.readable ? repo : "");
    const currentWorktree = worktrees.find(item => worktree ? item.id === worktree : item.default);
    const worktreeLabel = (item: Worktree) => [
      item.name, item.branch || (item.head ? label("detached", {head: item.head}) : ""),
      item.branch ? item.head : "", item.task ? label("taskWorktree") : "", item.main ? label("mainWorktree") : "",
      item.outsideRoot ? label("outsideWorktree") : "",
      item.taskSlug && item.taskSlug !== item.name ? item.taskSlug : "",
      item.unavailable === "missing" ? label("missingWorktree") : item.unavailable ? label("unreadableWorktree") : "",
    ].filter(Boolean).join(" · ");
    const comparison = state ? html(label("comparison", {ahead: state.ahead, behind: state.behind})) : "";
    header.innerHTML = `<div class="wv-heading">
        <span class="wv-heading-icon">${icon("folder")}</span>
        <div><h1>${html(state?.name || repositories[0]?.name || label("title"))}</h1>
        ${task && state ? `<p>${html([state.taskCode, state.taskTitle].filter(Boolean).join(" · "))}</p>` : ""}</div>
      </div>
      <div class="wv-meta">
        ${currentWorktree ? `<label class="wv-worktree-picker"><span>worktree</span>
          <select data-wv-worktree aria-label="${label("switchWorktree")}" title="${html(worktreeLabel(currentWorktree))}">
            ${worktrees.map(item => `<option value="${html(item.id)}" title="${html(item.path || "")}" ${item === currentWorktree ? "selected" : ""} ${item.unavailable ? "disabled" : ""}>${html(worktreeLabel(item))}</option>`).join("")}
          </select></label>` : ""}
        ${repositories.length > 0 ? `<select data-wv-repo aria-label="${label("repository")}" title="${html(currentRepository ? repositoryLabel(currentRepository) : label("repository"))}">
          ${repositories.map(item => `<option value="${html(item.id)}" ${item.id === repo ? "selected" : ""} ${item.readable ? "" : "disabled"}>${html(repositoryLabel(item))}</option>`).join("")}
        </select>` : ""}
        ${branchMenu || branch ? `<span class="wv-branch">${icon("branch")}
          <select data-wv-branch aria-label="${label("branch")}" title="${html(branchTitle)}" ${branchNotices.length ? 'aria-describedby="wv-branch-notices"' : ""}>
            <option value="">${html(current)}</option>
            ${local ? `<optgroup label="${label("localBranches")}">${local}</optgroup>` : ""}
            ${remote ? `<optgroup label="${label("remoteBranches")}">${remote}</optgroup>` : ""}
            ${branch && !selectedBranch ? `<option value="${html(branch)}" selected>${html(branch)}</option>` : ""}
          </select></span>` : ""}
        ${state?.isGit ? `<label><span>${label("baseline")}</span><select data-wv-base aria-label="${label("baseline")}" title="${html(baseTitle)}">
            <option value="">${html(automatic)}</option>
            ${[...choices].map(value => `<option value="${html(value)}" ${value === visibleBase ? "selected" : ""}>${html(value === baseline ? shortBase : value)}</option>`).join("")}
          </select></label>
          ${baseline && !state.baseAtHead && !state.noCommonAncestor ? `<span class="wv-counts" role="img" aria-label="${comparison}" title="${comparison}">↑${state.ahead} ↓${state.behind}</span>` : ""}`
        : state && !state.repositoryUnavailable ? `<span class="wv-badge">${label("nonGit")}</span>` : ""}
        <button type="button" data-wv-action="refresh" title="${t("common.refresh")}" aria-label="${t("common.refresh")}">${icon("refresh")}</button>
        ${workspaces.length > 1 ? `<select data-wv-workspace aria-label="${terminalLabel("workspace")}">
          ${workspaces.map(item => `<option value="${html(item.id)}" ${item.id === workspaceID ? "selected" : ""}>${html(item.name)}</option>`).join("")}
        </select>` : ""}
      </div>
      ${branchNotices.length ? `<div class="wv-branch-notices" id="wv-branch-notices" role="status">
        ${branchNotices.map(notice => `<span>${html(notice)}</span>`).join("")}
      </div>` : ""}`;
    if (focusAttr) header.querySelector<HTMLElement>(`[${focusAttr}]`)?.focus({preventScroll: true});
  }

  function changeCount(changes: Change[]): string {
    const links = changes.filter(change => change.gitlink).length;
    const files = changes.filter(change => !change.gitlink && !change.submodule).length;
    return links ? label("splitCount", {links, files}) : String(changes.length);
  }

  function changeStat(change: Change): string {
    if (change.masked) return label("maskedLabel");
    if (change.gitlink) {
      const {old, index, new: next} = change.gitlink;
      const short = (id?: string) => id?.slice(0, 8) || label("gitlinkMissing");
      const transition = index ? `${short(index)} → ${short(next)}` : short(next);
      return html(label("gitlinkChange", {old: short(old), new: transition}));
    }
    if (change.status) return html(change.status.replaceAll(".", "·"));
    if (change.binary) return label("binaryLabel");
    return `<span class="wv-plus">+${change.added}</span> <span class="wv-minus">−${change.deleted}</span>`;
  }

  function changeList(changes: Change[], scope: Scope, commit = ""): string {
    if (!changes.length) return `<p class="wv-hint">${label("noChanges")}</p>`;
    return `<ul class="wv-list">${changes.map(change => {
      const target = change.gitlink && repositories.find(item => item.readable && item.path === (repo ? repo + "/" : "") + change.path);
      const submodule = change.submodule || target?.id;
      const {old, new: next} = change.gitlink || {};
      const compare = target && old && next && old !== next ? `<button type="button" class="wv-row" data-wv-pair="${html(target.id)}" data-old="${html(old)}" data-next="${html(next)}">${label("compare")} · ${html(old.slice(0, 7))} → ${html(next.slice(0, 7))}</button>` : "";
      const openSubmodule = submodule ? `<button type="button" class="wv-row" data-wv-open-repo="${html(submodule)}" title="${html(change.path)}">
        <span class="wv-row-name">${icon("folder")}<span>${html(change.path)}</span></span>
        <span class="wv-stat wv-submodule-stat">${label(change.submodule ? "dirtySubmodule" : "into")}</span>
      </button>` : "";
      const diff = !submodule || change.gitlink ? `<button type="button" class="wv-row" data-wv-path="${encodeURIComponent(change.path)}" data-wv-scope="${scope}" data-wv-commit="${commit}" title="${html(change.path)}">
        <span class="wv-row-name">${icon(change.masked ? "shield" : "file")}<span>${html(submodule ? label("gitlinkDiff", {path: change.path}) : change.path)}</span></span>
        <span class="wv-stat${change.gitlink ? " wv-gitlink-stat" : ""}">${changeStat(change)}</span>
      </button>` : "";
      return `<li>${openSubmodule}${compare}${diff}</li>`;
    }).join("")}</ul>`;
  }

  function comparisonPanel(): string {
    if (!pair || pair.repo !== repo) return "";
    const result = pair.files ? changeList(pair.files, "pair", pair.commit)
      : pair.error ? `<button type="button" data-wv-retry-pair>${label("retryRead")}</button>`
      : `<p role="status">${t("common.loading")}</p>`;
    return `<section class="wv-group"><strong class="wv-hint">${html(pair.base.slice(0, 8))} → ${html(pair.commit.slice(0, 8))}</strong>${result}${pair.truncated ? label("truncatedList") : ""}</section>`;
  }

  function renderChanges(): string {
    const commits = state!.commits;
    const history = commitsOpen ? commits.slice(0, visibleCommitCount).map(commit => {
      const opened = expandedCommits.has(commit.id);
      const subject = commit.subject || label("noSubject");
      const details = html(label("commitInfo", {
        subject, hash: commit.id, author: commit.author, date: formatDateTime(commit.date * 1000),
      }));
      return `<section class="wv-commit">
        <div class="wv-commit-heading">
          <button type="button" class="wv-row wv-commit-title" data-wv-toggle-commit="${html(commit.id)}" aria-expanded="${opened}" title="${details}" aria-label="${details}">
            <span class="wv-row-name"><span class="wv-disclosure" aria-hidden="true">${opened ? "▾" : "▸"}</span><span>${html(subject)}</span></span>
            <small class="wv-commit-count">${label("commitFileCount", {count: `${changeCount(commit.files)}${commit.truncated ? "+" : ""}`})}</small>
            <code>${html(commit.short)}</code>
          </button>
          <button type="button" class="wv-copy-commit" data-wv-copy-commit="${html(commit.id)}" title="${label("copyCommit")}" aria-label="${label("copyCommit")}">${icon("copy")}</button>
          <div class="wv-commit-info" aria-hidden="true">${details}</div>
        </div>
        ${opened ? `<div class="wv-commit-files">${changeList(commit.files, "commit", commit.id)}${commit.truncated ? `<p class="wv-hint">${label("truncatedList")}</p>` : ""}</div>` : ""}
      </section>`;
    }).join("") : "";
    return `${comparisonPanel()}
    ${branch ? `<p class="wv-hint">${label("checked")} · ${html(state?.checkedOutBranch || "HEAD")}</p>` : ""}
    ${branch ? "" : `<section class="wv-group">
      <button type="button" class="wv-group-title" data-wv-action="uncommitted" aria-expanded="${groupOpen}">
        <span aria-hidden="true">${groupOpen ? "▾" : "▸"}</span> ${label("uncommitted")} <span class="wv-count">${changeCount(state!.uncommitted)}</span>
      </button>
      ${groupOpen ? changeList(state!.uncommitted, "uncommitted") : ""}
    </section>`}
    ${state!.noCommonAncestor ? `<p class="wv-hint" role="status">${label("noCommonAncestor")}</p>` : ""}
    <section class="wv-group">
      <div class="wv-commit-group-heading">
        <button type="button" class="wv-group-title" data-wv-action="commits" aria-expanded="${commitsOpen}">
          <span aria-hidden="true">${commitsOpen ? "▾" : "▸"}</span> ${label("commits")}${baselineOnly ? "" : " · " + label("historyCount")} <span class="wv-count">${commits.length}</span>
        </button>
        <label class="wv-baseline-filter">
          <input type="checkbox" data-wv-baseline-only ${baselineOnly ? "checked" : ""} ${state!.baselineAvailable ? "" : 'disabled aria-describedby="wv-baseline-filter-hint"'}>
          ${label("baselineOnly")}
        </label>
      </div>
      ${state!.baselineAvailable ? "" : `<p class="wv-hint" id="wv-baseline-filter-hint">${label("baselineOnlyUnavailable")} ${label("noBase")}</p>`}
      ${commitsOpen ? history || `<p class="wv-hint">${label(baselineOnly ? "noCommitsAfterBase" : "noCommits")}</p>` : ""}
      ${commitsOpen && visibleCommitCount < commits.length ? `<button type="button" class="wv-row" data-wv-action="loadMoreCommits">${label("loadMoreCommits")}</button>` : ""}
    </section>
    ${state!.mergeBase ? `<section class="wv-group">
      <button type="button" class="wv-group-title" data-wv-action="baseChanges" aria-expanded="${baseOpen}">
        <span aria-hidden="true">${baseOpen ? "▾" : "▸"}</span> ${label("baseChanges")} <span class="wv-count">${changeCount(state!.baseChanges)}</span>
      </button>
      ${baseOpen ? changeList(state!.baseChanges, "base") : ""}
    </section>` : ""}
    ${state!.truncated ? `<p class="wv-hint">${label("truncatedList")}</p>` : ""}`;
  }

  let searchVersion = 0;
  let limited = false;
  const visibleEntry = (item: Entry) => !hide.checked || !/(?:^|\/)(?:node_modules|dist|build|target|__pycache__)(?:\/|$)|\.(?:o|obj|a|so|pyc|class|dll|exe|map)$/i.test(item.path);
  function searchResults(): string | undefined {
    const query = quick.value.trim().toLowerCase();
    if (!query) return;
    const hits = [...tree.values()].flatMap(group => group.entries).filter(entry => entry.kind === "file" && !entry.masked &&
      visibleEntry(entry) && entry.path.toLowerCase().includes(query));
    return hits.slice(0, 100).map(({path}) => `<button type="button" class="wv-row" data-wv-path="${encodeURIComponent(path)}" title="${html(path)}">${html(fileName(path))} <small>${html(path)}</small></button>`).join("")
      + (limited || hits.length > 100 ? `<p class="wv-hint">${label("findMore")}</p>` : "");
  }
  async function scanFiles(version: number): Promise<void> {
    const queue = [""];
    const seen = new Set<string>();
    limited = false;
    while (queue.length && seen.size < 80) {
      if (version !== searchVersion) return;
      const path = queue.shift()!;
      if (seen.has(path)) continue;
      seen.add(path);
      if (!tree.has(path)) await readTree(path);
      if (version !== searchVersion) return;
      const listing = tree.get(path);
      if (!listing || listing.truncated) limited = true;
      for (const entry of listing?.entries || []) {
        if (!entry.masked && visibleEntry(entry) && entry.kind === "directory" && !seen.has(entry.path)) queue.push(entry.path);
      }
      if (seen.size % 8 === 0) renderNavigation();
    }
    limited ||= !!queue.length;
    renderNavigation();
  }
  function searchFiles(): void {
    const version = ++searchVersion;
    renderNavigation();
    if (quick.value.trim()) setTimeout(() => { if (version === searchVersion) void scanFiles(version); }, 180);
  }
  quick.oninput = hide.onchange = searchFiles;
  quick.onkeydown = event => {
    if (event.key === "Enter" && quick.value.trim()) {
      const first = navigation.querySelector<HTMLElement>("[data-wv-path]");
      if (!first) open(quick.value.trim(), "file");
      else first.click();
    }
    if (event.key === "Escape") {quick.value = ""; searchFiles();}
  };
  window.addEventListener("keydown", event => {
    if (root.isConnected && event.key === "Escape" && root.classList.contains("wv-wide")) {
      toggleWide();
      content.querySelector<HTMLButtonElement>('[data-wv-action="wide"]')?.focus();
      return;
    }
    if (!root.isConnected || !state || (event.target as HTMLElement)?.closest(".wv-terminal")) return;
    if ((event.ctrlKey || event.metaKey) && event.key.toLowerCase() === "p") {
      event.preventDefault();
      if (root.classList.contains("wv-wide")) toggleWide();
      mode = "files";
      if (root.querySelector(".side-collapsed")) root.querySelector<HTMLButtonElement>(".wv-side-toggle")?.click();
      renderNavigation();
      void readTree("");
      quick.focus();
    }
  });
  function renderTree(path = ""): string {
    if (treeErrors.has(path)) return `<p class="wv-hint">${html(treeErrors.get(path))}</p>`;
    const listing = tree.get(path);
    if (!listing) return `<p class="wv-hint">${t("common.loading")}</p>`;
    if (!listing.entries.length) return !path && !state?.isGit ? "" : `<p class="wv-hint">${label("emptyFolder")}</p>`;
    const visible = listing.entries.filter(visibleEntry);
    if (!visible.length) return `<p role="status" class="wv-hint">${label("artifactsOnly")}</p>`;
    const entries = visible.map(entry => {
      const directory = entry.kind === "directory" && !entry.masked;
      const opened = expandedFolders.has(entry.path);
      const disabled = entry.kind !== "file" && !directory && !entry.masked;
      const name = html(fileName(entry.path));
      const tooltip = directory || disabled || entry.masked ? entry.path
        : `${entry.path} · ${label("bytes", {size: entry.size})} · ${formatDateTime(entry.mtime)}`;
      const action = directory ? `data-wv-folder="${encodeURIComponent(entry.path)}" aria-expanded="${opened}"`
        : `data-wv-path="${encodeURIComponent(entry.path)}" data-wv-scope="file" ${disabled ? "disabled" : ""}`;
      return `<li><button type="button" class="wv-row" ${action} title="${html(tooltip)}">
        <span class="wv-row-name">${directory ? `<span class="wv-disclosure" aria-hidden="true">${opened ? "▾" : "▸"}</span>` : ""}
        ${icon(entry.masked ? "shield" : directory ? "folder" : entry.kind === "symlink" ? "link" : "file")}<span>${name}</span></span>
        ${entry.masked ? `<small>${label("maskedLabel")}</small>` : ""}
      </button>${directory && opened ? renderTree(entry.path) : ""}</li>`;
    }).join("");
    return `<ul class="wv-list wv-tree">${entries}</ul>${listing.truncated ? `<p class="wv-hint">${label("truncatedList")}</p>` : ""}`;
  }

  function renderNavigation(): void {
    const scroll = navigation.scrollTop;
    const focused = navigation.contains(document.activeElement) ? document.activeElement as HTMLElement : undefined;
    const focusKey = focused && Object.entries(focused.dataset).filter(([key]) => key.startsWith("wv"));
    const ready = state && !state.repositoryUnavailable;
    modes.innerHTML = `${state?.isGit ? `<button type="button" data-wv-mode="changes" aria-pressed="${mode === "changes"}">${icon("branch")}${label("changes")}</button>` : ""}
      ${ready ? `<button type="button" data-wv-mode="files" aria-pressed="${mode === "files"}">${icon("folder")}${label(branch ? "worktreeFiles" : "files")}</button>` : ""}`;
    quick.parentElement!.hidden = !ready || mode !== "files";
    // State and comparison load independently. A failed state read cannot
    // remove the comparison's only retry control.
    navigation.innerHTML = ready ? (mode === "changes" ? renderChanges() : searchResults() ?? renderTree())
      : !state && pair?.error ? comparisonPanel() : "";
    navigation.scrollTop = scroll;
    if (focusKey?.length) {
      [...navigation.querySelectorAll<HTMLElement>("button, input")].find(button =>
        focusKey.every(([key, value]) => button.dataset[key] === value))?.focus({preventScroll: true});
    }
  }

  function renderTabs(): void {
    const scroll = tabBar.querySelector(".wv-tab-list")?.scrollLeft || 0;
    const visible = (tab: Tab) => tab.repo === repo || tab === selected;
    tabBar.hidden = !!state?.repositoryUnavailable || !tabs.some(visible);
    tabBar.innerHTML = `<div class="wv-tab-list" aria-label="${label("tabs")}">${tabs.map((tab, index) => {
      if (!visible(tab)) return "";
      const name = fileName(tab.path);
      const repository = tab.repo || repositories[0]?.name || state?.name;
      const duplicate = tabs.some(other => visible(other) && other.repo !== tab.repo && fileName(other.path) === name);
      const caption = duplicate && repository ? `${name} · ${repository}` : name;
      const closeLabel = html(label("closeTab", {file: caption}));
      return `<div class="wv-tab" data-wv-tab="${index}">
        <button type="button" data-wv-select="${index}" aria-pressed="${tab === selected}" title="${html(repository ? `${repository} · ${tab.path}` : tab.path)}">${icon("file")}<span>${html(caption)}</span>
          ${branch && tab.scope === "file" ? `<span class="wv-badge">${label("worktree")}</span>` : ""}</button>
        <button type="button" data-wv-close="${index}" title="${closeLabel}" aria-label="${closeLabel}">${icon("close")}</button>
      </div>`;
    }).join("")}</div>
      <button type="button" class="wv-close-all" data-wv-action="closeAll">${label("closeAll")}</button>`;
    const list = tabBar.querySelector<HTMLElement>(".wv-tab-list")!;
    list.scrollLeft = scroll;
    const active = list.querySelector<HTMLElement>('[aria-pressed="true"]')?.parentElement;
    if (active) {
      const outer = list.getBoundingClientRect();
      const inner = active.getBoundingClientRect();
      if (inner.left < outer.left) list.scrollLeft -= outer.left - inner.left;
      if (inner.right > outer.right) list.scrollLeft += inner.right - outer.right;
    }
  }

  function renderContent(keepScroll = false): void {
    const top = keepScroll ? content.querySelector(".wv-code")?.scrollTop || 0 : 0;
    const left = keepScroll ? content.querySelector(".wv-code")?.scrollLeft || 0 : 0;
    const toolbar = keepScroll ? content.querySelector<HTMLElement>(".wv-toolbar") : null;
    const toolbarScroll = toolbar?.scrollLeft || 0;
    const focusedControl = toolbar?.querySelector(":focus");
    const focusAttr = focusedControl?.getAttributeNames().find(name => name.startsWith("data-wv-"));
    const focusValue = focusAttr ? focusedControl?.getAttribute(focusAttr) : null;
    currentHunk = -1;
    if (!selected) root.classList.remove("wv-wide");
    if (state?.repositoryUnavailable || !selected) {
      content.innerHTML = `<div class="wv-empty">${icon("file")}<p>${state?.isGit || state?.repositoryUnavailable ? label(state.repositoryUnavailable ? "repositoryUnavailable" : "empty") :
        label(tree.get("")?.entries.length === 0 ? "emptyFolder" : "pickFile")}${state && !state.isGit ? `<br>${html(state.name)} / <button type="button" data-wv-action="reload">${t("common.refresh")}</button>` : ""}</p></div>`;
      return;
    }
    const tab = selected;
    const info = tab.content;
    const diff = tab.scope !== "file";
    const placeholder = info?.placeholder;
    let body = "";
    if (!info && !tab.error) body = `<p class="wv-hint" role="status">${t("common.loading")}</p>`;
    else if (placeholder) body = `<p class="wv-hint">${label(placeholder === "too_large" ? "tooLarge" : placeholder)}</p>`;
    else if (info && !info.text) body = `<p class="wv-hint">${label(diff ? "noDiff" : "emptyFile")}</p>`;
    else if (info && tab.preview && !diff) body = `<article class="wv-code markdown-body wv-md" tabindex="0">${markdownPreview(info.text)}</article>`;
    else if (info) body = `<pre class="wv-code ${wrap ? "wv-wrap" : ""}" tabindex="0"><code>${diff ? diffHTML(info.text) : fileHTML(info.text, tab.path)}</code></pre>`;
    const source = tab.scope === "file" ? label("worktree") : tab.scope === "uncommitted" ? label("uncommitted")
      : tab.scope === "base" ? label("relative", {base: tab.base || state?.base || ""})
      : tab.scope === "pair" ? tab.base.slice(0,7) + " → " + tab.commit.slice(0,7)
      : label("historyLabel") + " · " + tab.commit.slice(0, 7);
    content.innerHTML = `<div class="wv-content-head"><strong dir="rtl" title="${html(tab.path)}"><bdi dir="ltr">${html(tab.path)}</bdi></strong>
      ${diff ? '<small data-wv-index role="status"></small>' : ""}
      <button type="button" data-wv-action="wide" aria-pressed="${root.classList.contains("wv-wide")}" aria-label="${label(root.classList.contains("wv-wide") ? "restoreView" : "wide")}" title="${label(root.classList.contains("wv-wide") ? "restoreView" : "wide")}">⛶</button>
      ${source ? `<span class="wv-badge">${html(source)}</span>` : ""}
    </div>
    <div class="wv-toolbar">
      ${!diff && !placeholder && info?.text && /\.md(?:own|x)?$|\.markdown$/i.test(tab.path) ? `<button type="button" data-wv-action="md">${label(tab.preview ? "source" : "md")}</button>` : ""}
      ${!diff && !tab.preview && !placeholder ? `<label>${label("jump")} <input data-wv-line type="number" min="1" value="1"></label><button type="button" data-wv-action="line" aria-label="${label("jump")}">↵</button>` : ""}
      ${diff ? `<label title="${label("ignoreWhitespace")}"><input type="checkbox" data-wv-ignore aria-label="${label("ignoreWhitespace")}" title="${label("ignoreWhitespace")}" ${ignoreWhitespace ? "checked" : ""}> ${label("ignoreWhitespace")}</label>` : ""}
      <label title="${label("wrap")}"><input type="checkbox" data-wv-wrap aria-label="${label("wrap")}" title="${label("wrap")}" ${wrap ? "checked" : ""}> ${label("wrap")}</label>
      ${diff ? `<button type="button" data-wv-action="previous" ${info && /^@@/m.test(info.text) ? "" : "disabled"} aria-label="${label("previous")}" title="${label("previous")}">↑ <span>${label("previous")}</span></button>
      <button type="button" data-wv-action="next" ${info && /^@@/m.test(info.text) ? "" : "disabled"} aria-label="${label("next")}" title="${label("next")}">↓ <span>${label("next")}</span></button>` : ""}
    </div>
    ${tab.error ? `<p class="wv-hint" role="alert">${html(tab.error)} <button type="button" data-wv-action="reload">${label("retryRead")}</button></p>` : ""}
    ${info?.truncated ? `<p class="wv-truncated" role="status">${label("truncatedDiff")}</p>` : ""}
    ${body}`;
    const scroll = content.querySelector(".wv-code");
    if (scroll) {
      scroll.scrollTop = top || tab.top || 0;
      scroll.scrollLeft = left || tab.left || 0;
      scroll.addEventListener("scroll", () => {
        tab.top = scroll.scrollTop;
        tab.left = scroll.scrollLeft;
      });
      const index = content.querySelector<HTMLElement>("[data-wv-index]");
      if (index) index.textContent = "0/" + scroll.querySelectorAll(".wv-hunk").length;
    }
    const nextToolbar = content.querySelector<HTMLElement>(".wv-toolbar")!;
    nextToolbar.scrollLeft = toolbarScroll;
    if (focusAttr) {
      [...nextToolbar.querySelectorAll<HTMLElement>(`[${focusAttr}]`)]
        .find(element => element.getAttribute(focusAttr) === focusValue)?.focus({preventScroll: true});
    }
  }

  async function readTab(tab: Tab, background = false): Promise<void> {
    contentRequest?.abort();
    const controller = new AbortController();
    contentRequest = controller;
    const params: Record<string, string> = {path: tab.path};
    if (tab.scope !== "file") {
      params.scope = tab.scope;
      if (tab.branch) params.branch = tab.branch;
      if (tab.scope === "pair") Object.assign(params, {commit: tab.commit, base: tab.base});
      if (tab.scope === "commit") params.commit = tab.commit;
      if (tab.scope === "base" && tab.base) params.base = tab.base;
      if (ignoreWhitespace) params.ignore_whitespace = "1";
    }
    try {
      const value = await read<Content>(tab.scope === "file" ? "file" : "diff", params, controller.signal, tab.repo);
      if (controller.signal.aborted || selected !== tab) return;
      const old = tab.content;
      const changed = tab.error || !old || old.text !== value.text || old.placeholder !== value.placeholder || old.truncated !== value.truncated;
      tab.content = value;
      delete tab.error;
      if (changed) renderContent(background);
    } catch (reason) {
      if (controller.signal.aborted || selected !== tab) return;
      const message = errorText(reason);
      if (tab.error !== message) {
        delete tab.content;
        tab.error = message;
        renderContent(background);
      }
    } finally {
      if (contentRequest === controller) contentRequest = undefined;
    }
  }

  function select(tab: Tab | undefined): void {
    contentRequest?.abort();
    selected = tab;
    renderTabs();
    renderContent();
    saveLocation();
    if (tab) void readTab(tab);
  }

  function open(path: string, scope: Scope, commit = "", repository = repo, comparison = base || (!repo ? state?.base || "" : ""), revision = branch): void {
    const tabBase = scope === "pair" ? pair?.base || comparison : scope === "base" ? comparison : "";
    const tabBranch = scope === "file" || scope === "pair" ? "" : revision;
    let tab = tabs.find(item => item.repo === repository && item.path === path);
    if (!tab) {
      tab = {repo: repository, branch: tabBranch, base: tabBase, path, scope, commit};
      tabs.push(tab);
    } else if (tab.scope !== scope || tab.commit !== commit || tab.base !== tabBase || tab.branch !== tabBranch) {
      Object.assign(tab, {scope, commit, base: tabBase, branch: tabBranch, top: 0, left: 0, preview: false, content: undefined, error: undefined});
    }
    select(tab);
  }

  function close(index: number): void {
    const [removed] = tabs.splice(index, 1);
    if (removed === selected) select(tabs.slice(index).find(tab => tab.repo === repo) || tabs.slice(0, index).reverse().find(tab => tab.repo === repo));
    else renderTabs();
    tabBar.querySelector<HTMLElement>('[aria-pressed="true"]')?.focus();
  }

  function readTree(path: string): Promise<void> {
    const pending = treeRequests.get(path);
    if (pending) return pending;
    const signal = treeSession.signal;
    const promise = (async () => {
      try {
        const value = await read<Tree>("tree", {path}, signal);
        if (signal.aborted) return;
        const hadError = treeErrors.delete(path);
        if (!hadError && JSON.stringify(tree.get(path)) === JSON.stringify(value)) return;
        tree.set(path, value);
      } catch (reason) {
        if (signal.aborted) return;
        const message = errorText(reason);
        if (treeErrors.get(path) === message) return;
        treeErrors.set(path, message);
      } finally {
        if (!signal.aborted) treeRequests.delete(path);
      }
      if (mode === "files" && expandedFolders.has(path)) renderNavigation();
      if (!path && !selected) renderContent();
    })();
    treeRequests.set(path, promise);
    return promise;
  }

  function resetNavigation(): void {
    searchVersion++;
    quick.value = "";
    pair = undefined;
    treeSession.abort();
    treeSession = new AbortController();
    treeRequests.clear();
    treeErrors.clear();
    tree.clear();
    expandedFolders.clear();
    expandedFolders.add("");
    expandedCommits.clear();
    groupOpen = true;
    commitsOpen = true;
    visibleCommitCount = commitPageSize;
    baseOpen = false;
  }

  function clearTabs(): void {
    contentRequest?.abort();
    contentRequest = undefined;
    savedTabs.clear();
    savedNavigation.clear();
    tabs.length = 0;
    selected = undefined;
    renderTabs();
    renderContent();
  }

  async function compareChild(target: Comparison): Promise<void> {
    const signal = treeSession.signal;
    const {repo: child, base, commit} = target;
    // A retry and a later switch must both invalidate the older response.
    const pending: Comparison = {repo: child, base, commit};
    pair = pending;
    showNotice();
    renderNavigation();
    try {
      const result = await read<{files: Change[]; truncated: boolean}>("diff", {scope: "pair", base, commit}, signal, child);
      if (signal.aborted || pair !== pending) return;
      pending.files = result.files;
      pending.truncated = result.truncated;
    } catch (reason) {
      if (signal.aborted || pair !== pending) return;
      pending.error = errorText(reason);
    }
    showNotice();
    renderNavigation();
    navigation.scrollTop = 0;
  }

  function switchRepository(nextRepo: string, recoveryNotice = "", comparison?: Comparison): void {
    if (selected?.repo === repo) savedTabs.set(repo, selected);
    else if (!pair) savedTabs.delete(repo);
    savedNavigation.set(repo, {scroll: navigation.scrollTop, mode, folders: [...expandedFolders]});
    repositoryBases.set(repo, base);
    repositoryBranches.set(repo, branch);
    repo = nextRepo;
    base = repositoryBases.get(repo) ?? (repo ? repositoryBases.get("") || "" : "");
    branch = repositoryBranches.get(repo) || "";
    branchMenu = undefined;
    initialFile = null;
    state = undefined;
    resetNavigation();
    const prior = savedNavigation.get(repo);
    if (comparison) mode = "changes";
    else if (prior) {
      mode = prior.mode;
      prior.folders.forEach(path => expandedFolders.add(path));
    }
    select(undefined);
    renderHeader();
    renderNavigation();
    showNotice(t("common.loading"));
    const session = treeSession;
    if (comparison) void compareChild(comparison);
    void refresh({recoveryNotice}).then(async () => {
      if (session !== treeSession || comparison || !state || state.repositoryUnavailable) return;
      const last = savedTabs.get(repo);
      if (!selected && last && tabs.includes(last)) select(last);
      if (mode === "files") await Promise.all([...treeRequests.values()]);
      if (session === treeSession) navigation.scrollTop = pair?.repo === repo ? 0 : prior?.scroll || 0;
    });
  }

  function switchBranch(nextBranch: string): void {
    branch = nextBranch;
    pair = undefined;
    mode = "changes";
    initialFile = null;
    state = undefined;
    expandedCommits.clear();
    visibleCommitCount = commitPageSize;
    for (let index = tabs.length - 1; index >= 0; index--) {
      if (tabs[index].repo === repo && tabs[index].scope !== "file") tabs.splice(index, 1);
    }
    if (selected && !tabs.includes(selected)) select(undefined);
    else renderTabs();
    saveLocation();
    renderHeader();
    renderNavigation();
    showNotice(t("common.loading"));
    void refresh();
  }

  async function refresh({poll = false, recoveryNotice = "", nextWorktree, nextBaselineOnly}: {
    poll?: boolean; recoveryNotice?: string; nextWorktree?: string; nextBaselineOnly?: boolean;
  } = {}): Promise<void> {
    if (!task && !workspaceID) return;
    if (poll && (document.hidden || statusRequest)) return;
    statusRequest?.abort();
    const controller = new AbortController();
    statusRequest = controller;
    const switchingWorktree = nextWorktree !== undefined;
    const filter = nextBaselineOnly ?? preferBaselineOnly;
    try {
      const branchParam: Record<string, string> = branch && !switchingWorktree ? {branch} : {};
      let fetchFull = !poll || !state;
      if (!fetchFull) {
        const summary = await read<Pick<ViewerState, "version" | "isGit">>("state", {...branchParam, summary: "1"}, controller.signal);
        fetchFull = summary.isGit !== state?.isGit || summary.version !== state?.version;
      }
      if (controller.signal.aborted) return;
      if (fetchFull) {
        const params = {...branchParam};
        if (base && !switchingWorktree) params.base = base;
        if (filter) params.baseline_commits = "1";
        let nextRepo = repo;
        let next: ViewerState;
        try {
          next = await read<ViewerState>("state", params, controller.signal, nextRepo, nextWorktree);
        } catch (reason) {
          if (controller.signal.aborted) return;
          const code = (reason as {code?: string})?.code;
          if (switchingWorktree && nextRepo &&
              (code === "workspace_viewer_invalid_repository" || code === "workspace_viewer_repository_discovery_incomplete" ||
               code === "workspace_viewer_repository_unavailable")) {
            nextRepo = "";
            recoveryNotice = label("repositoryRecovered");
            next = await read<ViewerState>("state", params, controller.signal, nextRepo, nextWorktree);
          } else if (params.base && code === "workspace_viewer_invalid_revision") {
            delete params.base;
            next = await read<ViewerState>("state", params, controller.signal, nextRepo, nextWorktree);
            if (controller.signal.aborted) return;
            base = "";
            resetBaseTabs();
            recoveryNotice = label("invalidRevision");
          } else {
            throw reason;
          }
        }
        if (!controller.signal.aborted && switchingWorktree && next.repositoryUnavailable) {
          nextRepo = "";
          recoveryNotice = label("repositoryRecovered");
          next = await read<ViewerState>("state", params, controller.signal, nextRepo, nextWorktree);
        }
        if (controller.signal.aborted) return;
        if (switchingWorktree && (!next.isGit || next.repositoryUnavailable)) throw new Error(label("unavailableWorktree"));
        if (switchingWorktree) {
          worktree = nextWorktree;
          repo = nextRepo;
          base = branch = "";
          repositoryBases.clear();
          repositoryBranches.clear();
          resetNavigation();
          clearTabs();
        }
        const onlyAfterBase = filter && !!next.baselineAvailable;
        if (baselineOnly !== onlyAfterBase) visibleCommitCount = commitPageSize;
        baselineOnly = onlyAfterBase;
        preferBaselineOnly = filter;
        const first = !loaded;
        loaded = true;
        const latest = next.commits?.[0]?.id;
        if (latest && (switchingWorktree || latest !== state?.commits?.[0]?.id)) expandedCommits.add(latest);
        const lostGit = state?.isGit && !next.isGit && !next.repositoryUnavailable;
        state = next;
        const checkedOut = next.checkedOutBranch || (!branch ? next.branch : "");
        branchMenu = next.isGit ? {
          options: next.branchOptions || [],
          current: checkedOut || (!branch && next.head ? label("detached", {head: next.head.slice(0, 8)}) : label("currentBranch")),
          title: checkedOut || (!branch && next.head ? label("detached", {head: next.head}) : label("currentBranch")),
          checkedOutRef: checkedOut ? `refs/heads/${checkedOut}` : "",
          notices: [
            next.localBranchesTruncated ? label("localBranchesTruncated") : "",
            next.remoteBranchesTruncated ? label("remoteBranchesTruncated") : "",
          ].filter(Boolean),
        } : undefined;
        repositories = next.repositories || [];
        worktrees = next.worktrees || [];
        document.title = `${next.name} · AHA2`;
        if (!next.isGit && !next.repositoryUnavailable) {
          mode = "files";
          base = "";
        }
        if (lostGit) {
          for (const tab of tabs) {
            if (tab.repo === repo && tab.scope !== "file") Object.assign(tab, {scope: "file", commit: "", base: "", branch: "", content: undefined, error: undefined});
          }
          select(selected);
        }
        renderHeader();
        renderNavigation();
        if (first && initialFile && !next.repositoryUnavailable) {
          const fileRepo = initialFileRepo ?? repo;
          const fileIsGit = fileRepo === repo ? next.isGit : repositories.some(item => item.id === fileRepo);
          const scope = fileIsGit && (initialScope === "uncommitted" || initialScope === "commit" || initialScope === "base" || initialScope === "pair")
            ? initialScope : "file";
          if (mode === "files" && fileRepo === repo) {
            for (let parent = initialFile.lastIndexOf("/"); parent > 0; parent = initialFile.lastIndexOf("/", parent - 1)) {
              expandedFolders.add(initialFile.slice(0, parent));
            }
          }
          open(initialFile, scope, url.searchParams.get("commit") || "", fileRepo,
            fileRepo === repo && scope !== "pair" ? undefined : initialFileBase || "", initialFileBranch ?? (fileRepo === repo ? branch : ""));
        }
        if (next.repositoryUnavailable && selected) select(undefined);
        initialFile = null;
        renderTabs();
        if (!selected) renderContent();
        saveLocation();
      }
      const notices = [recoveryNotice];
      if (state?.repositoriesTruncated) {
        notices.push(label("repositoriesTruncated"));
        if (state.repositoryDeadlineReached) notices.push(label("repositoryDeadlineReached"));
        if (state.repositorySizeReached) notices.push(label("repositorySizeReached"));
      }
      showNotice(notices.filter(Boolean).join(" "));
      if (state?.repositoryUnavailable) return;
      if (mode === "files") {
        const activePath = selected?.repo === repo ? selected.path : "";
        const selectedFolder = activePath.slice(0, Math.max(0, activePath.lastIndexOf("/")));
        const folders = poll ? [...new Set(["", selectedFolder])].filter(path => expandedFolders.has(path)) : [...expandedFolders];
        void Promise.all(folders.map(readTree));
      }
      if (selected?.repo === repo && !contentRequest) void readTab(selected, true);
    } catch (reason) {
      if (controller.signal.aborted) return;
      if (switchingWorktree) {
        renderHeader();
        showNotice(label("worktreeSwitchFailed", {reason: errorText(reason)}));
      } else if (nextBaselineOnly !== undefined) {
        renderNavigation();
        showNotice(errorText(reason));
      } else if (!loaded && repo && (reason as {code?: string})?.code === "workspace_viewer_invalid_repository") {
        switchRepository("", label("repositoryRecovered"));
      } else {
        const message = errorText(reason);
        if (branch && state) {
          state = undefined;
          renderHeader();
          renderNavigation();
          if (selected?.repo === repo && selected.branch === branch) {
            contentRequest?.abort();
            contentRequest = undefined;
            delete selected.content;
            selected.error = message;
            renderContent();
          }
        }
        showNotice(message);
      }
    } finally {
      if (statusRequest === controller) statusRequest = undefined;
    }
  }

  navigation.addEventListener("click", event => {
    const button = (event.target as Element).closest<HTMLButtonElement>("button");
    if (!button) return;
    if (button.hasAttribute("data-wv-retry-pair") && pair?.repo === repo && pair.error) {
      if (!state) {
        showNotice(t("common.loading"));
        void refresh();
      }
      void compareChild(pair);
      return;
    }
    if (!state) return;
    const {wvFolder, wvPath, wvScope, wvCommit, wvToggleCommit, wvCopyCommit, wvAction, wvOpenRepo} = button.dataset;
    if (button.dataset.wvPair) {
      const {wvPair: child, old, next} = button.dataset;
      if (!old || !next) return;
      switchRepository(child, "", {repo: child, base: old, commit: next});
      return;
    }
    if (wvOpenRepo) {
      switchRepository(wvOpenRepo);
      return;
    }
    if (wvCopyCommit) {
      copyStatus.textContent = "";
      void copyText(wvCopyCommit).then(
        () => { copyStatus.textContent = label("copiedCommit"); },
        () => { copyStatus.textContent = label("copyCommitFailed"); },
      );
      return;
    }
    if (wvPath !== undefined) {
      open(decodeURIComponent(wvPath), (wvScope || "file") as Scope, wvCommit);
      return;
    }
    if (wvFolder !== undefined) {
      const path = decodeURIComponent(wvFolder);
      if (expandedFolders.delete(path)) {
        for (const sub of expandedFolders) if (sub.startsWith(path + "/")) expandedFolders.delete(sub);
      } else {
        expandedFolders.add(path);
        void readTree(path);
      }
    } else if (wvToggleCommit) {
      if (!expandedCommits.delete(wvToggleCommit)) expandedCommits.add(wvToggleCommit);
    } else if (wvAction === "uncommitted") {
      groupOpen = !groupOpen;
    } else if (wvAction === "commits") {
      commitsOpen = !commitsOpen;
    } else if (wvAction === "loadMoreCommits") {
      visibleCommitCount += commitPageSize;
    } else if (wvAction === "baseChanges") {
      baseOpen = !baseOpen;
    }
    renderNavigation();
  });
  navigation.addEventListener("change", event => {
    const input = event.target as HTMLInputElement;
    if (input.hasAttribute("data-wv-baseline-only")) void refresh({nextBaselineOnly: input.checked});
  });

  modes.addEventListener("click", event => {
    const button = (event.target as Element).closest<HTMLElement>("[data-wv-mode]");
    if (!button) return;
    mode = button.dataset.wvMode as Mode;
    renderNavigation();
    saveLocation();
    if (mode === "files") void readTree("");
    modes.querySelector<HTMLElement>('[aria-pressed="true"]')?.focus();
  });

  tabBar.addEventListener("click", event => {
    const {wvClose, wvSelect, wvAction} = (event.target as Element).closest("button")?.dataset || {};
    if (wvClose !== undefined) close(Number(wvClose));
    if (wvSelect !== undefined) {
      select(tabs[Number(wvSelect)]);
      tabBar.querySelector<HTMLElement>('[aria-pressed="true"]')?.focus();
    }
    if (wvAction === "closeAll") {
      for (let index = tabs.length - 1; index >= 0; index--) {
        if (tabs[index].repo === repo || tabs[index] === selected) tabs.splice(index, 1);
      }
      select(undefined);
    }
  });
  tabBar.addEventListener("auxclick", event => {
    const tab = (event.target as Element).closest<HTMLElement>("[data-wv-tab]");
    if (event.button === 1 && tab) {
      event.preventDefault();
      close(Number(tab.dataset.wvTab));
    }
  });
  header.addEventListener("click", event => {
    if ((event.target as Element).closest('[data-wv-action="refresh"]')) {
      terminal.show(workspaceID);
      void refresh();
    }
  });
  function resetBaseTabs(): void {
    for (const tab of tabs) {
      if (tab.repo !== repo || tab.branch !== branch || tab.scope !== "base") continue;
      tab.base = base;
      delete tab.content;
      delete tab.error;
      if (tab === selected) {
        contentRequest?.abort();
        contentRequest = undefined;
        renderContent();
      }
    }
  }

  header.addEventListener("change", event => {
    const input = event.target as HTMLSelectElement;
    if (input.hasAttribute("data-wv-workspace")) {
      workspaceID = input.value;
      base = branch = repo = worktree = "";
      baselineOnly = false;
      loaded = false;
      mode = "changes";
      repositories = [];
      worktrees = [];
      repositoryBases.clear();
      repositoryBranches.clear();
      clearTabs();
      terminal.show(workspaceID);
      switchRepository("");
      return;
    }
    if (input.hasAttribute("data-wv-worktree")) {
      const item = worktrees.find(item => item.id === input.value);
      if (!item || item.unavailable) return;
      renderHeader();
      void refresh({nextWorktree: item.default ? "" : item.id});
      return;
    }
    if (input.hasAttribute("data-wv-repo")) {
      if (repositories.some(item => item.id === input.value && item.readable)) switchRepository(input.value);
      return;
    }
    if (input.hasAttribute("data-wv-branch")) {
      switchBranch(input.value);
      return;
    }
    if (!input.hasAttribute("data-wv-base")) return;
    base = input.value;
    visibleCommitCount = commitPageSize;
    resetBaseTabs();
    void refresh();
  });
  content.addEventListener("change", event => {
    const input = event.target as HTMLInputElement;
    if (input.hasAttribute("data-wv-wrap")) {
      wrap = input.checked;
      content.querySelector(".wv-code")?.classList.toggle("wv-wrap", wrap);
    }
    if (input.hasAttribute("data-wv-ignore")) {
      ignoreWhitespace = input.checked;
      if (selected) void readTab(selected, true);
    }
  });
  content.addEventListener("focusin", event => {
    (event.target as HTMLElement).closest(".wv-toolbar :focus-visible")
      ?.scrollIntoView({block: "nearest", inline: "nearest"});
  });
  function toggleWide(): void {
    const enlarged = root.classList.toggle("wv-wide");
    const button = content.querySelector<HTMLButtonElement>('[data-wv-action="wide"]');
    if (button) {
      button.title = label(enlarged ? "restoreView" : "wide");
      button.setAttribute("aria-label", button.title);
      button.setAttribute("aria-pressed", String(enlarged));
    }
  }
  function goToLine(): void {
    const number = content.querySelector<HTMLInputElement>("[data-wv-line]")?.valueAsNumber;
    const row = content.querySelector<HTMLElement>(`[data-line="${number}"]`);
    content.querySelector(".wv-current-line")?.classList.remove("wv-current-line");
    row?.classList.add("wv-current-line");
    row?.scrollIntoView({block: "center"});
  }
  content.addEventListener("keydown", e => {
    if (e.key === "Enter" && (e.target as Element).matches("[data-wv-line]")) goToLine();
  });
  content.addEventListener("click", event => {
    const action = (event.target as Element).closest<HTMLElement>("[data-wv-action]")?.dataset.wvAction;
    if (action === "line") goToLine();
    if (action === "wide") toggleWide();
    if (action === "reload") {
      if (selected) {
        delete selected.error;
        renderContent();
        void readTab(selected);
      } else void readTree("");
    }
    if (action === "md" && selected) {selected.preview = !selected.preview; renderContent();}
    if (action !== "previous" && action !== "next") return;
    const code = content.querySelector<HTMLElement>(".wv-code");
    const hunks = content.querySelectorAll<HTMLElement>(".wv-hunk");
    if (!code || !hunks.length) return;
    currentHunk = currentHunk === -1 && action === "previous" ? hunks.length - 1
      : (currentHunk + (action === "next" ? 1 : -1) + hunks.length) % hunks.length;
    content.querySelector(".wv-current-hunk")?.classList.remove("wv-current-hunk");
    const hunk = hunks[currentHunk];
    hunk.classList.add("wv-current-hunk");
    content.querySelector("[data-wv-index]")!.textContent = `${currentHunk + 1}/${hunks.length}`;
    code.scrollTop += layoutRect(hunk).top - layoutRect(code).top;
  });
  renderHeader();
  renderTabs();
  renderContent();
  showNotice(task || workspaceID ? t("common.loading") : label("notFound"));
  void refresh();
  if (task) void api.request<{workspaces: typeof workspaces}>(`/api/v1/tasks/${encodeURIComponent(task)}/workspace-targets`).then(
    data => { workspaces = data.workspaces || []; renderHeader(); },
    () => {},
  );
  const timer = window.setInterval(() => {
    if (!root.isConnected) stop();
    else void refresh({poll: true});
  }, 10_000);
  function stop(event?: PageTransitionEvent): void {
    if (event?.persisted) return;
    window.clearInterval(timer);
    window.removeEventListener("pagehide", stop);
    statusRequest?.abort();
    contentRequest?.abort();
    treeSession.abort();
  }
  window.addEventListener("pagehide", stop);
}
