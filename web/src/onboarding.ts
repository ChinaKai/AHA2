import {api} from "./api.js";
import {SUPPORTED_BACKENDS} from "./backends.js";
import {currentLocale, t as translate} from "./i18n.js";
import {createModelHealthState, forgetModelHealth, runModelHealthCheck} from "./model_health.js";
import type {OnboardingSource, OnboardingView, Task, Workspace} from "./types.js";

// The setup guide is a lazily loaded chunk: its copy, markup and styles
// (onboarding.css) never count toward the first-screen budget.
const copy: Record<string, Record<string, string>> = {
  "zh-CN": {
    "title": "首装引导",
    "subtitle": "四步把 AHA2 用起来：接通模型、唤醒宠物、跑第一个只读任务。",
    "later": "稍后再说",
    "close": "关闭首装引导",
    "dismissFailed": "收起引导失败，请重试。",
    "progress": "引导进度",
    "step1": "环境与大脑",
    "step2": "唤醒宠物",
    "step3": "首个任务",
    "step4": "准备就绪",
    "stepOf": "第 {n} 步，共 4 步",
    "back": "上一步",
    "next": "下一步",
    "skip": "跳过，先看下一步",
    "recheck": "重新检测",
    "rechecking": "正在重新检测…",
    "loading": "正在读取引导状态…",
    "proxy": "网络代理",
    "proxyOff": "未开启，直接连接",
    "proxyOn": "已开启 · {address}",
    "proxyManaged": "托管代理已开启",
    "proxyEdit": "配置代理",
    "proxyManage": "在代理页管理",
    "proxyUse": "通过代理访问模型服务",
    "proxyAddress": "代理地址",
    "proxySave": "保存代理",
    "proxySaved": "代理已保存，已重新检测。",
    "proxyFailed": "代理保存失败：{message}",
    "proxyAddressRequired": "开启代理时要填写代理地址。",
    "network": "网络",
    "networkChecking": "正在检测能否直连海外模型服务…",
    "networkOK": "网络正常，可跳过代理。",
    "networkDown": "连不上海外模型服务（api.openai.com、api.anthropic.com）。",
    "networkProxyOn": "已开启代理，检测结果：{result}",
    "networkReachable": "能连上海外模型服务",
    "networkUnreachable": "连不上海外模型服务",
    "networkDomestic": "如果只使用国内第三方 Provider，可不配代理直接继续。",
    "networkRecheck": "重新测网",
    "backends": "Backend CLI 与可用模型来源",
    "cliInstalled": "CLI 已安装",
    "cliMissing": "CLI 未安装",
    "install": "安装方法",
    "installHint": "在运行 AHA2 的服务端执行，装好后点「重新检测」，不用重启 AHA2。",
    "installDocs": "按官方文档在 AHA2 服务端安装，装好后点「重新检测」，不用重启 AHA2。",
    "installAlt": "也可以用 npm：",
    "docs": "官方文档",
    "copy": "复制",
    "copied": "已复制",
    "loginReady": "本机已登录",
    "loginMissing": "本机未登录",
    "loginUnknown": "本机登录未检测",
    "managedCount": "{n} 个托管账号",
    "providerCount": "{n} 个 Provider 模型",
    "noSource": "暂无可用来源",
    "workspace_login": "本机登录",
    "managed_account": "托管账号",
    "provider": "Provider",
    "brain": "选用的模型",
    "noReady": "还没有可用组合：至少需要一个已安装的 CLI，加上本机登录、托管账号或 Provider 模型之一。",
    "remoteReady": "本机还没有就绪的组合，但已有 WSL/SSH 工作区可以运行 CLI。可以继续，在第 3 步选这个工作区。",
    "petRemoteReady": "本机还没有就绪的组合，但宠物所在的工作区可以运行 CLI。可以继续，在第 2 步唤醒宠物。",
    "readyHint": "已就绪，可以继续。",
    "openModels": "登录官方账号 / 添加 Provider",
    "test": "测试连通性（可选）",
    "testing": "正在测试，可能需要几十秒。",
    "testOK": "连通性测试通过。",
    "testFailed": "测试未通过，可以先继续，稍后在模型页排查。",
    "petIntro": "宠物是你的分身：替你盯任务进度、整理要你决定的事，也能陪你聊天。",
    "petModel": "宠物使用的模型",
    "petName": "名字（可选）",
    "petNameHint": "留空就让宠物自己起名",
    "petPersonality": "性格偏好（可选）",
    "petPersonalityHint": "例如：话少、靠谱",
    "petWake": "保存并唤醒宠物",
    "petBusy": "正在唤醒宠物…",
    "petReady": "宠物已就绪{name}",
    "petWaking": "宠物已唤醒，正在做自我介绍。",
    "petFailed": "宠物唤醒失败：{message}",
    "petCurrent": "当前模型：{label}",
    "petNoSource": "还没有宠物能用的模型。",
    "petNeedsCodexAccount": "宠物用 Codex 官方模型时需要托管账号，本机 Codex 登录只能跑普通任务。请到模型页导入 Codex 账号，或改选其他已就绪来源。",
    "workspaceTitle": "选一个工作区",
    "workspaceExisting": "使用已有工作区",
    "workspaceStarter": "新手练习目录（AHA2 自动创建的安全沙盒）",
    "workspacePath": "本机已有目录",
    "workspaceRemote": "连接 WSL / SSH 远程工作区",
    "workspaceRemoteHint": "远端工作区会在目标主机上运行 CLI，需要那台主机装好 CLI。",
    "workspaceRemoteGo": "去项目页添加",
    "directory": "服务端目录（绝对路径）",
    "hostPath": "目录位于运行 AHA2 的服务端，用手机或远程浏览器时也一样。",
    "taskModel": "任务使用的模型",
    "taskTitle": "任务标题",
    "taskRequest": "任务内容",
    "templateTitle": "了解这个工作区",
    "templateRequest": "梳理这个目录的结构、主要模块与近期改动；如果有 README，先概括它讲了什么。",
    "readOnly": "只读任务：不会修改你的项目文件，只可能写入 .aha2-context/ 和 .git/info/exclude。",
    "createTask": "创建并开始只读任务",
    "taskBusy": "正在创建任务并核对只读权限…",
    "taskCreated": "首个任务已创建：{title}",
    "openTask": "打开首个任务",
    "taskFailed": "任务创建失败：{message}",
    "cliMissingFor": "服务端找不到 {backend} CLI，请先安装，再点「重新检测」。",
    "modelFailed": "所选模型暂不可用，请回到第 1 步换一个。",
    "workspaceMissing": "先选择或创建一个工作区。",
    "permissionsFailed": "读回的任务权限和只读模板不一致，请在任务设置里检查权限。",
    "agyNeedsGit": "agy 只能在 Git 仓库里运行只读任务，而这个目录不是 Git 仓库（或还没有提交）。请换一个 Git 目录，或改用其他来源。",
    "noTaskSource": "这个工作区还没有可用的模型来源：本机工作区看本机 CLI，WSL/SSH 工作区看那台主机上探测到的 CLI 和登录。",
    "dirRelative": "请填写服务端上的绝对路径。",
    "dirMissing": "服务端上找不到这个目录。",
    "dirNotDirectory": "这个路径是文件，不是目录。",
    "dirPermission": "AHA2 服务账号没有权限读取这个目录。",
    "dirFailed": "目录不可用，请核对路径。",
    "summary": "已经配好的",
    "summaryModel": "模型",
    "summaryPet": "宠物",
    "summaryTask": "首个任务",
    "summaryNone": "未设置",
    "sayHello": "和宠物打招呼",
    "workbench": "进入工作台",
    "finish": "完成",
    "explore": "接下来可以探索",
    "channels": "飞书等外部渠道",
    "browser": "内置浏览器",
    "hardware": "硬件串口 / ADB",
    "mail": "邮箱",
    "knowledge": "知识库与 Skill",
    "sync": "多设备同步",
  },
  "en-US": {
    "title": "Getting started",
    "subtitle": "Four steps to put AHA2 to work: connect a model, wake your pet, run a first read-only task.",
    "later": "Not now",
    "close": "Close setup guide",
    "dismissFailed": "Couldn't hide the guide. Try again.",
    "progress": "Setup progress",
    "step1": "Environment",
    "step2": "Wake your pet",
    "step3": "First task",
    "step4": "Ready",
    "stepOf": "Step {n} of 4",
    "back": "Back",
    "next": "Next",
    "skip": "Skip for now",
    "recheck": "Recheck",
    "rechecking": "Rechecking…",
    "loading": "Loading setup status…",
    "proxy": "Network proxy",
    "proxyOff": "Off, connecting directly",
    "proxyOn": "On · {address}",
    "proxyManaged": "Managed proxy is on",
    "proxyEdit": "Configure proxy",
    "proxyManage": "Manage on the proxy page",
    "proxyUse": "Reach model services through a proxy",
    "proxyAddress": "Proxy address",
    "proxySave": "Save proxy",
    "proxySaved": "Proxy saved and status rechecked.",
    "proxyFailed": "Couldn't save the proxy: {message}",
    "proxyAddressRequired": "Enter a proxy address to turn the proxy on.",
    "network": "Network",
    "networkChecking": "Checking whether overseas model services are reachable…",
    "networkOK": "The network works. You can skip the proxy.",
    "networkDown": "Overseas model services (api.openai.com, api.anthropic.com) are unreachable.",
    "networkProxyOn": "The proxy is on. Check result: {result}",
    "networkReachable": "overseas model services are reachable",
    "networkUnreachable": "overseas model services are unreachable",
    "networkDomestic": "If you only use providers in mainland China, you can continue without a proxy.",
    "networkRecheck": "Check network again",
    "backends": "Backend CLIs and model sources",
    "cliInstalled": "CLI installed",
    "cliMissing": "CLI not installed",
    "install": "How to install",
    "installHint": "Run this on the machine running AHA2, then choose Recheck. No restart needed.",
    "installDocs": "Install it on the AHA2 server following the official docs, then choose Recheck. No restart needed.",
    "installAlt": "Or with npm:",
    "docs": "Official docs",
    "copy": "Copy",
    "copied": "Copied",
    "loginReady": "Signed in on this host",
    "loginMissing": "Not signed in on this host",
    "loginUnknown": "Host sign-in not checked",
    "managedCount": "{n} managed account(s)",
    "providerCount": "{n} provider model(s)",
    "noSource": "No source yet",
    "workspace_login": "Host sign-in",
    "managed_account": "Managed account",
    "provider": "Provider",
    "brain": "Model to use",
    "noReady": "Nothing is ready yet: you need one installed CLI plus a host sign-in, a managed account or a provider model.",
    "remoteReady": "Nothing is ready on this computer yet, but a WSL/SSH workspace can run a CLI. Continue and pick that workspace in step 3.",
    "petRemoteReady": "Nothing is ready on this computer yet, but the pet's workspace can run a CLI. Continue and wake the pet in step 2.",
    "readyHint": "Ready. You can continue.",
    "openModels": "Sign in an account / add a provider",
    "test": "Test connection (optional)",
    "testing": "Testing. This can take up to about half a minute.",
    "testOK": "Connection test passed.",
    "testFailed": "The test did not pass. You can continue and check it later on the Models page.",
    "petIntro": "Your pet is your stand-in: it watches task progress, collects what needs your decision, and chats with you.",
    "petModel": "Model for your pet",
    "petName": "Name (optional)",
    "petNameHint": "Leave empty to let your pet pick one",
    "petPersonality": "Personality (optional)",
    "petPersonalityHint": "For example: quiet, dependable",
    "petWake": "Save and wake pet",
    "petBusy": "Waking your pet…",
    "petReady": "Your pet is ready{name}",
    "petWaking": "Your pet is awake and introducing itself.",
    "petFailed": "Couldn't wake your pet: {message}",
    "petCurrent": "Current model: {label}",
    "petNoSource": "No model your pet can use yet.",
    "petNeedsCodexAccount": "Your pet needs a managed account for official Codex models; a Codex sign-in on this host only runs ordinary tasks. Import a Codex account on the Models page or pick another ready source.",
    "workspaceTitle": "Choose a workspace",
    "workspaceExisting": "Use an existing workspace",
    "workspaceStarter": "Starter folder (a safe sandbox AHA2 creates)",
    "workspacePath": "An existing folder on this server",
    "workspaceRemote": "Connect a WSL / SSH workspace",
    "workspaceRemoteHint": "A remote workspace runs the CLI on that host, so the CLI must be installed there.",
    "workspaceRemoteGo": "Add it on the Projects page",
    "directory": "Server folder (absolute path)",
    "hostPath": "The folder is on the machine running AHA2, also when you use a phone or remote browser.",
    "taskModel": "Model for the task",
    "taskTitle": "Task title",
    "taskRequest": "Task request",
    "templateTitle": "Explore this workspace",
    "templateRequest": "Outline this folder's structure, main modules and recent changes. If there is a README, summarize it first.",
    "readOnly": "Read-only task: it won't modify your project files. AHA2 may write to .aha2-context/ and .git/info/exclude.",
    "createTask": "Create and start read-only task",
    "taskBusy": "Creating the task and verifying its read-only permissions…",
    "taskCreated": "First task created: {title}",
    "openTask": "Open first task",
    "taskFailed": "Couldn't create the task: {message}",
    "cliMissingFor": "The server can't find the {backend} CLI. Install it, then choose Recheck.",
    "modelFailed": "The selected model isn't available. Go back to step 1 and pick another.",
    "workspaceMissing": "Choose or create a workspace first.",
    "permissionsFailed": "The saved task permissions differ from the read-only template. Check the task's permissions.",
    "agyNeedsGit": "agy runs read-only tasks only in a Git repository with a commit, and this folder isn't one. Choose a Git folder or another source.",
    "noTaskSource": "No model source works in this workspace yet: a local workspace needs the CLI on this server, a WSL/SSH workspace the CLI and sign-in detected on that host.",
    "dirRelative": "Enter an absolute path on the server.",
    "dirMissing": "The server has no folder at this path.",
    "dirNotDirectory": "This path is a file, not a folder.",
    "dirPermission": "The AHA2 service account can't read this folder.",
    "dirFailed": "The folder is unavailable. Check the path.",
    "summary": "What's set up",
    "summaryModel": "Model",
    "summaryPet": "Pet",
    "summaryTask": "First task",
    "summaryNone": "Not set",
    "sayHello": "Say hello to your pet",
    "workbench": "Go to the workbench",
    "finish": "Done",
    "explore": "Explore next",
    "channels": "Feishu and other channels",
    "browser": "Built-in browser",
    "hardware": "Serial / ADB hardware",
    "mail": "Mail",
    "knowledge": "Knowledge and Skills",
    "sync": "Multi-device sync",
  },
};

function t(key: string, values: Record<string, string | number> = {}): string {
  const message = copy[currentLocale()]?.[key] ?? copy["en-US"][key];
  return message ? message.replace(/\{(\w+)\}/g, (match, name) => String(values[name] ?? match)) : translate(key);
}

function escapeHTML(value: string): string {
  return value.replaceAll("&", "&amp;").replaceAll("<", "&lt;").replaceAll(">", "&gt;")
    .replaceAll('"', "&quot;").replaceAll("'", "&#39;");
}

const backendNames: Record<string, string> = {claude: "Claude Code", codex: "Codex", agy: "Antigravity (agy)", dsh: "DSH"};
// The vendors' published install commands for the AHA2 host's OS (host_os),
// plus an npm alternative where the vendor offers one.
function installCommand(backend: string, hostOS: string): {command: string; alternative?: string} | null {
  const windows = hostOS === "windows";
  switch (backend) {
    case "claude":
      return windows
        ? {command: "irm https://claude.ai/install.ps1 | iex", alternative: "npm install -g @anthropic-ai/claude-code"}
        : {command: "curl -fsSL https://claude.ai/install.sh | bash", alternative: "npm install -g @anthropic-ai/claude-code"};
    case "codex":
      return {command: "npm install -g @openai/codex"};
    case "agy":
      return {command: windows ? "irm https://antigravity.google/cli/install.ps1 | iex" : "curl -fsSL https://antigravity.google/cli/install.sh | bash"};
    case "dsh":
      return {command: "npm install -g @deepseek-ai/dsh"};
  }
  return null;
}

function backendDocs(backend: string): string {
  return SUPPORTED_BACKENDS.find(item => item.id === backend)?.docURL || "";
}

type Operation = "dismiss" | "proxy" | "pet" | "task" | "recheck";
type NetworkState = "idle" | "checking" | "ok" | "down";
export type OnboardingDestination = "models" | "projects" | "proxy" | "channels" | "browser" | "hardware" | "mail" | "knowledge" | "sync" | "tasks";

interface OnboardingNavigation {
  loadStyles(): Promise<void>;
  open(destination: OnboardingDestination): void;
  openTask(id: string): void;
  updateCatalog(): Promise<void>;
  returnChanged(): void;
}

export class OnboardingChecklist {
  private view: OnboardingView | null = null;
  private host: HTMLElement | null = null;
  private dialog: HTMLDialogElement | null = null;
  private load: Promise<void> | null = null;
  private loadRefresh = false;
  private generation = 0;
  private loadFailed = false;
  private manual = false;
  private suppressed = false;
  private parked = false;
  private step = -1;
  private sourceKey = "";
  private petSourceKey = "";
  private taskSourceKey = "";
  private petName = "";
  private petPersonality = "";
  private workspaceMode = "";
  private workspaceID = "";
  private path = "";
  private title: string | null = null;
  private request: string | null = null;
  // null follows the network check: open when the proxy is on or the network
  // is down, closed when direct access works. A click makes it explicit.
  private proxyOpen: boolean | null = null;
  private proxyEnabled: boolean | null = null;
  private network: NetworkState = "idle";
  private networkSeq = 0;
  private loadSeq = 0;
  private styles: "none" | "loading" | "ready" = "none";
  private proxyURL: string | null = null;
  private pending: Operation | null = null;
  private feedback = "";
  private notice = "";
  private copied = "";
  private expanded = new Set<string>();
  private health = createModelHealthState();
  private channel = typeof BroadcastChannel === "function" ? new BroadcastChannel("aha2.onboarding") : null;

  constructor(private navigation: OnboardingNavigation) {
    if (this.channel) this.channel.onmessage = ({data}) => {
      if (!this.view && !this.host && !this.manual) return;
      if (data === "dismiss") {
        this.suppressed = true;
        this.manual = false;
        this.setParked(false);
        this.render();
      }
      void this.refresh();
    };
  }

  /** True while the owner left the guide for another page and can come back. */
  get showReturn(): boolean {
    return this.parked;
  }

  get showModelReturn(): boolean {
    return this.parked;
  }

  mount(host: HTMLElement | null): void {
    this.host = host;
    this.render();
  }

  open(): void {
    this.manual = true;
    const returning = this.parked;
    // Show the dialog first: a failing page re-render behind it must not keep
    // the owner from getting back into the guide.
    this.parked = false;
    this.render();
    if (returning) this.navigation.returnChanged();
    // Coming back from the models or projects page usually means something
    // was installed or signed in: re-detect instead of only re-reading.
    void this.refresh(returning);
  }

  focus(): void {
    this.dialog?.querySelector<HTMLElement>("#onboarding-title")?.focus();
  }

  reset(): void {
    this.generation++;
    this.load = null;
    this.view = null;
    this.host = null;
    this.dialog?.close();
    this.dialog?.remove();
    this.dialog = null;
    this.loadFailed = this.manual = this.suppressed = false;
    this.proxyOpen = null;
    this.network = "idle";
    this.networkSeq++;
    this.loadSeq++;
    this.setParked(false);
    this.step = -1;
    this.sourceKey = this.petSourceKey = this.taskSourceKey = this.petName = this.petPersonality = "";
    this.workspaceMode = this.workspaceID = this.path = this.feedback = this.notice = this.copied = "";
    this.title = this.request = this.pending = this.proxyEnabled = this.proxyURL = null;
    this.health = createModelHealthState();
  }

  refresh(recheck = false): Promise<void> {
    if (this.load && (!recheck || this.loadRefresh)) return this.load;
    const generation = this.generation;
    // Only the newest read may update the view: a slower plain read that
    // started before a Recheck must not put a just-detected CLI back to missing.
    const seq = ++this.loadSeq;
    this.loadRefresh = recheck;
    const load = api.request<OnboardingView>(recheck ? "/api/v1/onboarding?refresh=1" : "/api/v1/onboarding").then(view => {
      if (generation !== this.generation || seq !== this.loadSeq || typeof view.show_automatically !== "boolean") return;
      for (const source of this.sources()) {
        const next = (view.backends || []).flatMap(item => item.sources).find(item => item.key === source.key);
        if (source.model_id && next?.updated_at !== source.updated_at) forgetModelHealth(this.health, source.model_id);
      }
      this.view = view;
      this.loadFailed = false;
      if (view.onboarding_dismissed_at) this.suppressed = true;
      const ready = this.readySources();
      const keep = (key: string) => ready.some(item => item.key === key) ? key : "";
      this.sourceKey = keep(this.sourceKey) || view.recommended?.key || ready[0]?.key || "";
      this.petSourceKey = this.petSources().some(item => item.key === this.petSourceKey) ? this.petSourceKey : "";
      this.taskSourceKey = keep(this.taskSourceKey);
      if (this.workspaceID && !view.workspaces.some(item => item.id === this.workspaceID)) this.workspaceID = "";
      if (!this.workspaceID) this.workspaceID = view.task_workspace_id || view.workspaces[0]?.id || "";
      if (!this.workspaceMode || (this.workspaceMode === "existing" && !view.workspaces.length)) {
        this.workspaceMode = view.workspaces.length ? "existing" : "starter";
      }
      if (this.step < 0) this.step = this.firstOpenStep();
      if (!this.stepAllowed(this.step)) this.step = 0;
    }).catch(() => {
      if (generation === this.generation && seq === this.loadSeq) this.loadFailed = true;
    }).finally(() => {
      if (generation === this.generation && this.load === load) {
        this.load = null;
        this.render();
      }
    });
    this.load = load;
    return load;
  }

  private sources(): OnboardingSource[] {
    return (this.view?.backends || []).flatMap(item => item.sources);
  }

  private readySources(): OnboardingSource[] {
    return this.sources().filter(item => item.ready);
  }

  private source(key: string): OnboardingSource | undefined {
    return this.readySources().find(item => item.key === key);
  }

  // Sources the pet runtime accepts. pet_supported comes from the server and
  // follows the pet's own workspace, which may be an SSH host with a CLI the
  // AHA host lacks, so local readiness is not required.
  private petSources(): OnboardingSource[] {
    return this.sources().filter(item => item.pet_supported);
  }

  private petSource(): OnboardingSource | undefined {
    const sources = this.petSources();
    const preferred = [this.petSourceKey, this.sourceKey, this.view?.recommended_pet?.key || ""];
    for (const key of preferred) {
      const match = sources.find(item => item.key === key);
      if (match) return match;
    }
    return sources[0];
  }

  // Sources usable for the first task in the chosen workspace. An existing
  // workspace uses the server's per-workspace list (WSL/SSH probes count, the
  // local CLI does not); a new local folder uses the local readiness.
  private taskSources(): OnboardingSource[] {
    const view = this.view;
    if (view && this.workspaceMode === "existing" && this.workspaceID && view.workspace_sources) {
      const keys = new Set(view.workspace_sources[this.workspaceID] || []);
      return this.sources().filter(item => keys.has(item.key));
    }
    return this.readySources();
  }

  private taskSource(): OnboardingSource | undefined {
    const sources = this.taskSources();
    return sources.find(item => item.key === this.taskSourceKey) || sources.find(item => item.key === this.sourceKey) || sources[0];
  }

  // agy's read-only check needs a Git checkout with a commit. Known up front
  // for existing workspaces and the starter folder; a typed folder is checked
  // by the server.
  private agyBlocked(source: OnboardingSource | undefined): boolean {
    if (source?.backend !== "agy" || !this.view) return false;
    if (this.workspaceMode === "existing") return this.view.workspace_git?.[this.workspaceID] === false;
    if (this.workspaceMode === "starter") return this.view.starter_git === false;
    return false;
  }

  // A WSL/SSH workspace runs the CLI on its own host, so a source ready
  // there is enough to continue even when the AHA host has none.
  private workspaceReady(): boolean {
    return Object.values(this.view?.workspace_sources || {}).some(keys => keys.length > 0);
  }

  private firstOpenStep(): number {
    const view = this.view!;
    if (!this.readySources().length && !this.workspaceReady() && !this.petSources().length) return 0;
    if (!view.pet?.activated) return 1;
    if (!view.task_id) return 2;
    return 3;
  }

  private stepAllowed(step: number): boolean {
    return step === 0 || Boolean(this.source(this.sourceKey)) || this.workspaceReady() || this.petSources().length > 0 || (step === 3 && Boolean(this.view?.task_id));
  }

  private setParked(value: boolean): void {
    if (this.parked === value) return;
    this.parked = value;
    this.navigation.returnChanged();
  }

  // Leaving to set something up elsewhere closes the dialog and leaves a return
  // bar behind. Leaving for good (a step 4 card, opening the first task) hides
  // the guide like "Not now", so it does not pop up again.
  private leave(destination: OnboardingDestination, keepReturn = true): void {
    this.manual = false;
    this.suppressed = true;
    this.dialog?.close();
    this.setParked(keepReturn);
    if (!keepReturn) {
      void api.dismissOnboarding().then(() => this.channel?.postMessage("dismiss"), () => {});
    }
    this.navigation.open(destination);
  }

  private createDialog(): HTMLDialogElement {
    const dialog = document.createElement("dialog");
    dialog.className = "onboarding-dialog";
    dialog.setAttribute("aria-labelledby", "onboarding-title");
    dialog.innerHTML = `<header class="onboarding-head">
      <div><h2 id="onboarding-title" tabindex="-1"></h2><p class="onboarding-subtitle"></p></div>
      <button type="button" id="onboarding-dismiss" data-onboarding-action="dismiss"></button>
    </header>
    <nav class="onboarding-progress-nav"><ol class="onboarding-progress"></ol></nav>
    <div class="onboarding-body"></div>
    <p class="onboarding-feedback" role="status" aria-live="polite" aria-atomic="true"></p>
    <footer class="onboarding-foot"></footer>`;
    dialog.addEventListener("cancel", event => {
      // Escape behaves like "Not now" so the guide never reopens by itself.
      event.preventDefault();
      if (!this.pending) void this.run("dismiss", () => api.dismissOnboarding());
    });
    dialog.addEventListener("click", event => this.onClick(event));
    // toggle does not bubble; keep install details open across re-renders.
    dialog.addEventListener("toggle", event => {
      const details = event.target as HTMLDetailsElement;
      const id = details.dataset?.onboardingInstall;
      if (!id) return;
      if (details.open) this.expanded.add(id);
      else this.expanded.delete(id);
    }, true);
    dialog.addEventListener("input", event => {
      const field = event.target as HTMLInputElement;
      if (field.name === "root_path") this.path = field.value;
      if (field.name === "title") this.title = field.value;
      if (field.name === "request") this.request = field.value;
      if (field.name === "pet_name") this.petName = field.value;
      if (field.name === "pet_personality") this.petPersonality = field.value;
      if (field.name === "proxy_url") this.proxyURL = field.value;
    });
    dialog.addEventListener("change", event => {
      const field = event.target as HTMLInputElement;
      if (field.name === "source") this.sourceKey = field.value;
      else if (field.name === "pet_source") this.petSourceKey = field.value;
      else if (field.name === "task_source") this.taskSourceKey = field.value;
      else if (field.name === "workspace_mode") this.workspaceMode = field.value;
      else if (field.name === "workspace_id") this.workspaceID = field.value;
      else if (field.name === "proxy_enabled") this.proxyEnabled = field.checked;
      else return;
      this.feedback = "";
      this.render();
    });
    dialog.addEventListener("submit", event => {
      event.preventDefault();
      const form = event.target as HTMLFormElement;
      if (form.id === "onboarding-proxy-form") void this.saveProxy();
      if (form.id === "onboarding-pet-form") void this.wakePet();
      if (form.id === "onboarding-task-form") void this.createTask();
    });
    document.body.append(dialog);
    return dialog;
  }

  private onClick(event: Event): void {
    const target = event.target as Element;
    const button = target.closest<HTMLElement>("[data-onboarding-action],[data-onboarding-step],[data-onboarding-go],[data-onboarding-copy]");
    if (target.closest("a[href]")) return;
    if (!button || (button as HTMLButtonElement).disabled) return;
    if (button.dataset.onboardingStep !== undefined) {
      const step = Number(button.dataset.onboardingStep);
      if (this.stepAllowed(step)) this.goTo(step);
      return;
    }
    if (button.dataset.onboardingGo) {
      this.leave(button.dataset.onboardingGo as OnboardingDestination, button.dataset.onboardingKeep !== "false");
      return;
    }
    if (button.dataset.onboardingCopy) {
      const [backend, variant] = button.dataset.onboardingCopy.split(":");
      const install = installCommand(backend, this.view?.host_os || "");
      const command = (variant === "alt" ? install?.alternative : install?.command) || "";
      const key = button.dataset.onboardingCopy;
      // Show "Copied" only once the clipboard took it; a refused or missing
      // clipboard leaves the button as it was.
      const copy = navigator.clipboard?.writeText(command) ?? Promise.reject(new Error("no clipboard"));
      if (this.copied) { this.copied = ""; this.render(); }
      copy.then(() => { this.copied = key; this.render(); }, () => {
        if (this.copied === key) { this.copied = ""; this.render(); }
      });
      return;
    }
    const view = this.view;
    switch (button.dataset.onboardingAction) {
      case "dismiss":
        void this.run("dismiss", () => api.dismissOnboarding());
        break;
      case "finish":
        void this.run("dismiss", () => api.dismissOnboarding(), () => this.navigation.open("tasks"));
        break;
      case "recheck":
        this.notice = "";
        void this.run("recheck", () => this.refresh(true));
        break;
      case "retry":
        void this.refresh();
        break;
      case "next":
        if (this.stepAllowed(this.step + 1)) this.goTo(this.step + 1);
        break;
      case "back":
        this.goTo(Math.max(0, this.step - 1));
        break;
      case "proxy-toggle":
        this.proxyOpen = !this.proxyIsOpen();
        this.render();
        break;
      case "network-recheck":
        void this.checkNetwork();
        break;
      case "test": {
        const id = this.source(this.sourceKey)?.model_id;
        if (id) void runModelHealthCheck(this.health, id, async model => (await api.checkModelHealth(model)).health, () => this.render());
        break;
      }
      case "open-task":
        if (view?.task_id) {
          this.leave("tasks", false);
          this.navigation.openTask(view.task_id);
        }
        break;
      case "say-hello":
        if (view?.pet?.task_id) {
          this.leave("tasks", false);
          this.navigation.openTask(view.pet.task_id);
        }
        break;
    }
  }

  private goTo(step: number): void {
    this.step = step;
    this.feedback = this.notice = "";
    this.render();
    this.dialog?.querySelector<HTMLElement>(".onboarding-body h3")?.focus();
  }

  private async saveProxy(): Promise<void> {
    const enabled = this.proxyEnabled ?? Boolean(this.view?.proxy?.enabled);
    // The field starts from a credential-free summary. Only an address the
    // owner actually typed (or cleared) is sent; otherwise the server keeps
    // the stored HTTP/HTTPS proxies, credentials included, as they are.
    const payload: {enabled: boolean; url?: string} = {enabled};
    if (this.proxyURL !== null) payload.url = this.proxyURL.trim();
    await this.run("proxy", async () => {
      await api.request("/api/v1/onboarding/proxy", {method: "PUT", body: JSON.stringify(payload)});
      this.proxyOpen = null;
      this.proxyEnabled = this.proxyURL = null;
      void this.checkNetwork();
      await this.refresh(true);
    }, () => { this.notice = t("proxySaved"); });
  }

  // checkNetwork asks the server whether the overseas model APIs answer
  // through the proxy in effect. It never blocks the dialog, and only the
  // newest answer counts.
  private async checkNetwork(): Promise<void> {
    const seq = ++this.networkSeq;
    const generation = this.generation;
    this.network = "checking";
    this.render();
    let state: NetworkState = "down";
    try {
      const result = await api.request<{reachable: boolean}>("/api/v1/onboarding/network-check", {method: "POST", body: "{}"});
      state = result.reachable ? "ok" : "down";
    } catch {
      state = "down";
    }
    if (seq !== this.networkSeq || generation !== this.generation) return;
    this.network = state;
    this.render();
  }

  private proxyIsOpen(): boolean {
    if (this.proxyOpen !== null) return this.proxyOpen;
    const proxy = this.view?.proxy;
    if (proxy?.mode === "managed_hysteria2") return false;
    return Boolean(proxy?.enabled) || this.network === "down";
  }

  private selectionPayload(source: OnboardingSource): Record<string, string> {
    return {
      model_source: source.model_source, model_id: source.model_id || "", wire_model: source.wire_model || "",
      codex_account_id: source.codex_account_id || "", claude_account_id: source.claude_account_id || "",
      agy_account_id: source.agy_account_id || "", account_mode: source.account_mode || "", backend: source.backend,
    };
  }

  private async wakePet(): Promise<void> {
    const source = this.petSource();
    if (!source) return;
    await this.run("pet", () => api.request("/api/v1/onboarding/pet", {method: "POST", body: JSON.stringify({
      ...this.selectionPayload(source), name: this.petName.trim(), personality: this.petPersonality.trim(),
    })}), () => { this.notice = t("petWaking"); });
  }

  private async createTask(): Promise<void> {
    const source = this.taskSource();
    if (!source || this.agyBlocked(source)) return;
    await this.run("task", async () => {
      let workspaceID = this.workspaceMode === "existing" ? this.workspaceID : "";
      if (this.workspaceMode === "starter" || this.workspaceMode === "path") {
        const name = this.workspaceMode === "starter" ? "Starter Workspace" : (this.path.trim().split(/[\\/]/).filter(Boolean).pop() || "Workspace");
        const result = await api.request<{workspace: Workspace}>("/api/v1/onboarding/workspace", {method: "POST", body: JSON.stringify({
          name, root_path: this.workspaceMode === "path" ? this.path.trim() : undefined,
        })});
        workspaceID = this.workspaceID = result.workspace.id;
        this.workspaceMode = "existing";
      }
      await api.request<{task: Task}>("/api/v1/onboarding/task", {method: "POST", body: JSON.stringify({
        ...this.selectionPayload(source), workspace_id: workspaceID, start_mode: "auto",
        title: (this.title ?? t("templateTitle")).trim(), request: (this.request ?? t("templateRequest")).trim(),
      })});
    });
  }

  private async run(operation: Operation, submit: () => Promise<unknown>, after?: () => void): Promise<void> {
    if (this.pending) return;
    const generation = this.generation;
    this.pending = operation;
    this.feedback = "";
    this.render();
    try {
      await submit();
      if (generation !== this.generation) return;
      if (operation === "dismiss") {
        this.manual = false;
        this.suppressed = true;
        this.setParked(false);
      } else if (operation === "task" || operation === "pet") {
        void this.navigation.updateCatalog().catch(() => {});
      }
      after?.();
      if (operation !== "recheck") this.channel?.postMessage(operation);
      if (operation === "task" || operation === "pet") {
        // A focus refresh may have read the state before this write committed.
        await this.load;
        if (generation === this.generation) await this.refresh();
      }
    } catch (error) {
      if (generation !== this.generation) return;
      this.feedback = this.failure(operation, error as Error & {code?: string; body?: Record<string, unknown>});
    } finally {
      if (generation === this.generation) {
        this.pending = null;
        this.render();
        if (!this.feedback && operation === "task") this.dialog?.querySelector<HTMLElement>("#onboarding-open-task")?.focus();
      }
    }
  }

  private failure(operation: Operation, error: Error & {code?: string; body?: Record<string, unknown>}): string {
    if (error instanceof TypeError) return t("onboarding.loadFailed");
    const message = error.message || "";
    if (operation === "dismiss") return t("dismissFailed");
    if (operation === "proxy") return error.code === "proxy_address_required" ? t("proxyAddressRequired") : t("proxyFailed", {message});
    if (operation === "pet") return t("petFailed", {message});
    if (operation === "recheck") return t("onboarding.loadFailed");
    const source = this.taskSource();
    switch (error.code) {
      case "onboarding_agy_needs_git": return t("agyNeedsGit");
      case "onboarding_cli_missing": return t("cliMissingFor", {backend: backendNames[source?.backend || ""] || source?.backend || ""});
      case "onboarding_model_unavailable": return t("modelFailed");
      case "onboarding_workspace_unavailable": return t("workspaceMissing");
      case "onboarding_permissions_mismatch": return t("permissionsFailed");
      case "onboarding_directory_unavailable": {
        const reason = String(error.body?.reason || "");
        return t({relative: "dirRelative", missing: "dirMissing", not_directory: "dirNotDirectory", permission: "dirPermission"}[reason] || "dirFailed");
      }
    }
    return t("taskFailed", {message});
  }

  private render(): void {
    const view = this.view;
    const visible = !this.parked && (this.manual || (Boolean(this.host) && !this.suppressed && Boolean(view?.show_automatically)));
    if (!visible) {
      if (this.dialog?.open) this.dialog.close();
      return;
    }
    if (this.styles !== "ready") {
      // Fetch onboarding.css on first show and open the dialog once it is in
      // place; a failed load still opens it rather than hiding the guide.
      if (this.styles === "none") {
        this.styles = "loading";
        const settle = () => { this.styles = "ready"; this.render(); };
        this.navigation.loadStyles().then(settle, settle);
      }
      return;
    }
    const dialog = this.dialog ??= this.createDialog();
    if (view && this.step === 0 && this.network === "idle") queueMicrotask(() => { if (this.network === "idle") void this.checkNetwork(); });
    const focused = dialog.contains(document.activeElement) ? (document.activeElement as HTMLElement).id : "";
    if (!dialog.open) {
      // Once shown, the guide stays until the owner closes or finishes it:
      // the server stops showing it automatically as soon as the first task
      // exists, which happens in step 3, before the step 4 summary.
      this.manual = true;
      dialog.showModal();
      requestAnimationFrame(() => this.focus());
    }
    dialog.querySelector("#onboarding-title")!.textContent = t("title");
    dialog.querySelector(".onboarding-subtitle")!.textContent = t("subtitle");
    const dismiss = dialog.querySelector<HTMLButtonElement>("#onboarding-dismiss")!;
    dismiss.textContent = t("later");
    dismiss.title = t("close");
    dismiss.disabled = Boolean(this.pending);
    const sections: [string, string, string] = view ? [this.progress(), this.body(view), this.footer(view)]
      : this.loadFailed ? ["", `<p>${t("onboarding.loadFailed")}</p>`, `<button type="button" data-onboarding-action="retry">${t("common.retry")}</button>`]
      : ["", `<p role="status">${t("loading")}</p>`, ""];
    const parts = [".onboarding-progress", ".onboarding-body", ".onboarding-foot"];
    sections.forEach((html, index) => {
      const element = dialog.querySelector<HTMLElement>(parts[index])!;
      if (element.dataset.rendered !== html) {
        element.dataset.rendered = html;
        element.innerHTML = html;
      }
    });
    if (focused && !dialog.contains(document.activeElement)) document.getElementById(focused)?.focus();
    const status = this.feedback || (this.pending === "task" ? t("taskBusy") : this.pending === "pet" ? t("petBusy")
      : this.pending === "recheck" ? t("rechecking") : this.notice);
    const feedback = dialog.querySelector<HTMLElement>(".onboarding-feedback")!;
    if (feedback.textContent !== status) feedback.textContent = status;
    feedback.classList.toggle("error", Boolean(this.feedback));
  }

  private progress(): string {
    return [1, 2, 3, 4].map((n, index) => {
      const done = this.stepDone(index);
      return `<li class="${index === this.step ? "current" : ""}${done ? " done" : ""}"><button type="button" data-onboarding-step="${index}" ${index === this.step ? `aria-current="step"` : ""} ${this.stepAllowed(index) ? "" : "disabled"} aria-label="${escapeHTML(t("stepOf", {n}) + " · " + t("step" + n))}"><span class="onboarding-step-index" aria-hidden="true">${done ? "✓" : n}</span><span class="onboarding-step-label">${t("step" + n)}</span></button></li>`;
    }).join("");
  }

  private stepDone(step: number): boolean {
    const view = this.view!;
    return [Boolean(this.source(this.sourceKey)), Boolean(view.pet?.activated), Boolean(view.task_id), false][step];
  }

  private body(view: OnboardingView): string {
    return [() => this.environment(view), () => this.pet(view), () => this.task(view), () => this.done(view)][this.step]?.() || "";
  }

  private footer(view: OnboardingView): string {
    const disabled = this.pending ? "disabled" : "";
    const back = this.step > 0 ? `<button type="button" data-onboarding-action="back" ${disabled}>${t("back")}</button>` : "";
    if (this.step === 3) return `${back}<span class="onboarding-foot-spacer"></span><button type="button" class="primary" id="onboarding-finish" data-onboarding-action="finish" ${disabled}>${t("finish")}</button>`;
    const recheck = this.step === 0 ? `<button type="button" id="onboarding-recheck" data-onboarding-action="recheck" ${disabled}>${t("recheck")}</button>` : "";
    const skip = this.step > 0 && !(this.step === 1 ? view.pet?.activated : view.task_id)
      ? `<button type="button" id="onboarding-skip" data-onboarding-action="next" ${disabled}>${t("skip")}</button>` : "";
    const next = this.step === 0 || (this.step === 1 ? view.pet?.activated : view.task_id)
      ? `<button type="button" class="primary" id="onboarding-next" data-onboarding-action="next" ${this.stepAllowed(this.step + 1) ? disabled : "disabled"}>${t("next")}</button>` : "";
    return `${back}${recheck}<span class="onboarding-foot-spacer"></span>${skip}${next}`;
  }

  private sourceLabel(source: OnboardingSource): string {
    const name = backendNames[source.backend] || source.backend;
    const detail = source.kind === "workspace_login" ? "" : ` · ${source.label}`;
    return `${name} · ${t(source.kind)}${detail}`;
  }

  private sourceSelect(id: string, name: string, selected: string, label: string, sources = this.readySources()): string {
    return `<label for="${id}">${label}</label><select id="${id}" name="${name}" ${this.pending ? "disabled" : ""}>${sources.map(item =>
      `<option value="${escapeHTML(item.key)}" ${item.key === selected ? "selected" : ""}>${escapeHTML(this.sourceLabel(item))}</option>`).join("")}</select>`;
  }

  private proxyBar(view: OnboardingView): string {
    const proxy = view.proxy || {mode: "off", enabled: false};
    const status = proxy.mode === "managed_hysteria2" ? t("proxyManaged") : proxy.enabled ? t("proxyOn", {address: proxy.address || ""}) : t("proxyOff");
    const open = this.proxyIsOpen();
    const action = proxy.mode === "managed_hysteria2"
      ? `<button type="button" data-onboarding-go="proxy">${t("proxyManage")}</button>`
      : `<button type="button" id="onboarding-proxy-toggle" data-onboarding-action="proxy-toggle" aria-expanded="${open}" aria-controls="onboarding-proxy-form">${t("proxyEdit")}</button>`;
    const enabled = this.proxyEnabled ?? proxy.enabled;
    const disabled = this.pending ? "disabled" : "";
    const network = this.network === "checking" || this.network === "idle" ? t("networkChecking")
      : proxy.enabled ? t("networkProxyOn", {result: t(this.network === "ok" ? "networkReachable" : "networkUnreachable")})
      : t(this.network === "ok" ? "networkOK" : "networkDown");
    const domestic = this.network === "down" || (proxy.enabled && this.network !== "checking") ? `<p class="field-help" id="onboarding-network-domestic">${t("networkDomestic")}</p>` : "";
    const form = open && proxy.mode !== "managed_hysteria2" ? `<form id="onboarding-proxy-form" class="onboarding-proxy-form">
      <label class="onboarding-check"><input type="checkbox" id="onboarding-proxy-enabled" name="proxy_enabled" ${enabled ? "checked" : ""} ${disabled}><span>${t("proxyUse")}</span></label>
      <label for="onboarding-proxy-url">${t("proxyAddress")}</label>
      <input id="onboarding-proxy-url" name="proxy_url" type="url" inputmode="url" spellcheck="false" autocomplete="off" placeholder="http://127.0.0.1:7897" value="${escapeHTML(this.proxyURL ?? proxy.address ?? "")}" ${disabled}>
      <div class="onboarding-actions"><button type="submit" id="onboarding-proxy-save" ${disabled}>${t("proxySave")}</button></div>
    </form>` : "";
    return `<section class="onboarding-proxy" aria-label="${t("proxy")}" data-network="${this.network}">
      <div class="onboarding-proxy-row"><span><strong>${t("proxy")}</strong> <span id="onboarding-proxy-status">${escapeHTML(status)}</span></span>${action}</div>
      <div class="onboarding-proxy-row onboarding-network"><span id="onboarding-network-status" role="status">${escapeHTML(network)}</span>
        <button type="button" id="onboarding-network-recheck" data-onboarding-action="network-recheck" ${this.network === "checking" ? "disabled" : ""}>${t("networkRecheck")}</button></div>
      ${domestic}${form}</section>`;
  }

  private installHTML(backend: string, hostOS: string): string {
    const install = installCommand(backend, hostOS);
    const docs = backendDocs(backend);
    const copyButton = (key: string) => `<button type="button" data-onboarding-copy="${key}">${this.copied === key ? t("copied") : t("copy")}</button>`;
    const commands = install ? `<div class="onboarding-command"><code>${escapeHTML(install.command)}</code>${copyButton(backend)}</div>
      ${install.alternative ? `<p class="field-help">${t("installAlt")}</p><div class="onboarding-command"><code>${escapeHTML(install.alternative)}</code>${copyButton(backend + ":alt")}</div>` : ""}
      <p class="field-help">${t("installHint")}</p>` : `<p class="field-help">${t("installDocs")}</p>`;
    return `<details class="onboarding-install" data-onboarding-install="${backend}" ${this.expanded.has(backend) ? "open" : ""}><summary>${t("install")}</summary>
      ${commands}${docs ? `<p class="field-help"><a href="${escapeHTML(docs)}" target="_blank" rel="noopener noreferrer">${t("docs")}</a></p>` : ""}
    </details>`;
  }

  private environment(view: OnboardingView): string {
    const rows = (view.backends || []).map(backend => {
      const managed = backend.sources.filter(item => item.kind === "managed_account").length;
      const providers = backend.sources.filter(item => item.kind === "provider").length;
      const login = backend.workspace_login === "logged_in" ? t("loginReady") : backend.workspace_login === "not_logged_in" ? t("loginMissing")
        : backend.workspace_login === "unsupported" ? "" : t("loginUnknown");
      const parts = [login, managed ? t("managedCount", {n: managed}) : "", providers ? t("providerCount", {n: providers}) : ""].filter(Boolean);
      const install = backend.cli_installed ? "" : this.installHTML(backend.id, view.host_os || "");
      return `<li class="onboarding-backend${backend.ready ? " ready" : ""}" data-backend="${backend.id}">
        <div class="onboarding-backend-row"><strong>${escapeHTML(backend.name || backendNames[backend.id] || backend.id)}</strong>
          <span class="status ${backend.cli_installed ? "good" : "warn"}" data-cli-status>${t(backend.cli_installed ? "cliInstalled" : "cliMissing")}${backend.cli_version ? ` · ${escapeHTML(backend.cli_version)}` : ""}</span></div>
        <small>${escapeHTML(parts.join(" · ") || t("noSource"))}${backend.cli_path ? ` · <span class="onboarding-path">${escapeHTML(backend.cli_path)}</span>` : ""}</small>
        ${install}
      </li>`;
    }).join("");
    const selected = this.source(this.sourceKey);
    const health = selected?.model_id ? this.health.modelHealth[selected.model_id]?.status : undefined;
    const healthText = health ? t(health === "ok" ? "testOK" : health === "checking" ? "testing" : "testFailed") : "";
    return `<h3 tabindex="-1">${t("step1")}</h3>
      ${this.proxyBar(view)}
      <h4>${t("backends")}</h4>
      <ul class="onboarding-backends">${rows}</ul>
      ${selected ? `<div class="onboarding-ready">${this.sourceSelect("onboarding-source", "source", this.sourceKey, t("brain"))}
          <p class="field-help good">${t("readyHint")}</p></div>` : this.workspaceReady() ? `<p class="field-help good" id="onboarding-remote-ready">${t("remoteReady")}</p>` : this.petSources().length ? `<p class="field-help good" id="onboarding-pet-remote-ready">${t("petRemoteReady")}</p>` : `<p class="onboarding-empty">${t("noReady")}</p>`}
      <div class="onboarding-actions">
        <button type="button" id="onboarding-models" data-onboarding-go="models">${t("openModels")}</button>
        ${selected?.kind === "provider" ? `<button type="button" id="onboarding-test" data-onboarding-action="test" aria-disabled="${health === "checking"}">${t("test")}</button>` : ""}
      </div>
      <p class="field-help" role="status" aria-live="polite">${healthText}</p>`;
  }

  private pet(view: OnboardingView): string {
    const pet = view.pet || {enabled: false, model_configured: false, model_available: false, activated: false};
    const disabled = this.pending ? "disabled" : "";
    const petSource = this.petSource();
    // A Codex host login is ready for tasks, but the pet needs a managed
    // Codex account: say so instead of offering a choice that must fail.
    const codexOnly = this.readySources().some(item => item.pet_reason === "pet_needs_codex_account") &&
      !this.petSources().some(item => item.backend === "codex");
    const ready = pet.activated ? `<p class="onboarding-done" id="onboarding-pet-ready">${t("petReady", {name: pet.name ? ` · ${escapeHTML(pet.name)}` : ""})}</p>
      ${pet.model_label ? `<p class="field-help">${escapeHTML(t("petCurrent", {label: pet.model_label}))}</p>` : ""}` : "";
    return `<h3 tabindex="-1">${t("step2")}</h3>
      <p>${t("petIntro")}</p>
      ${ready}
      <form id="onboarding-pet-form" class="onboarding-form">
        ${petSource ? this.sourceSelect("onboarding-pet-source", "pet_source", petSource.key, t("petModel"), this.petSources()) : `<p class="onboarding-empty" id="onboarding-pet-empty">${t("petNoSource")}</p>`}
        ${codexOnly ? `<p class="field-help" id="onboarding-pet-codex-hint">${t("petNeedsCodexAccount")} <button type="button" data-onboarding-go="models">${t("openModels")}</button></p>` : ""}
        <div class="onboarding-grid">
          <span><label for="onboarding-pet-name">${t("petName")}</label><input id="onboarding-pet-name" name="pet_name" maxlength="40" autocomplete="off" placeholder="${t("petNameHint")}" value="${escapeHTML(this.petName || pet.name || "")}" ${disabled}></span>
          <span><label for="onboarding-pet-personality">${t("petPersonality")}</label><input id="onboarding-pet-personality" name="pet_personality" maxlength="200" autocomplete="off" placeholder="${t("petPersonalityHint")}" value="${escapeHTML(this.petPersonality)}" ${disabled}></span>
        </div>
        <div class="onboarding-actions"><button type="submit" id="onboarding-pet-wake" class="${pet.activated ? "" : "primary"}" ${petSource ? disabled : "disabled"}>${t("petWake")}</button></div>
      </form>`;
  }

  private task(view: OnboardingView): string {
    const disabled = this.pending ? "disabled" : "";
    if (view.task_id) {
      const task = view.task_id;
      return `<h3 tabindex="-1">${t("step3")}</h3>
        <p class="onboarding-done">${t("taskCreated", {title: escapeHTML(this.title ?? t("templateTitle"))})}</p>
        <p class="field-help">${t("readOnly")}</p>
        <div class="onboarding-actions"><button type="button" id="onboarding-open-task" class="primary" data-onboarding-action="open-task" data-task="${escapeHTML(task)}">${t("openTask")}</button></div>`;
    }
    const mode = this.workspaceMode;
    const radio = (value: string, label: string) => `<label class="onboarding-check"><input type="radio" name="workspace_mode" value="${value}" id="onboarding-mode-${value}" ${mode === value ? "checked" : ""} ${disabled}><span>${label}</span></label>`;
    const workspaces = view.workspaces;
    const taskSources = this.taskSources();
    const taskSource = this.taskSource();
    const agyBlocked = this.agyBlocked(taskSource);
    const transport = (item: Workspace) => item.transport === "ssh" ? "SSH" : item.transport === "wsl" ? "WSL" : "";
    return `<h3 tabindex="-1">${t("step3")}</h3>
      <form id="onboarding-task-form" class="onboarding-form">
        <fieldset class="onboarding-modes"><legend>${t("workspaceTitle")}</legend>
          ${workspaces.length ? radio("existing", t("workspaceExisting")) : ""}
          ${workspaces.length && mode === "existing" ? `<select id="onboarding-workspace-choice" name="workspace_id" aria-label="${t("workspaceExisting")}" ${disabled}>${workspaces.map(item => `<option value="${escapeHTML(item.id)}" ${item.id === this.workspaceID ? "selected" : ""}>${escapeHTML([transport(item), item.name, item.root_path].filter(Boolean).join(" · "))}</option>`).join("")}</select>` : ""}
          ${radio("starter", t("workspaceStarter"))}
          ${radio("path", t("workspacePath"))}
          ${mode === "path" ? `<label for="onboarding-folder">${t("directory")}</label>
            <input id="onboarding-folder" name="root_path" value="${escapeHTML(this.path)}" required spellcheck="false" autocapitalize="off" aria-describedby="onboarding-host-path" ${disabled}>
            <p id="onboarding-host-path" class="field-help">${t("hostPath")}</p>` : ""}
          ${radio("remote", t("workspaceRemote"))}
          ${mode === "remote" ? `<p class="field-help">${t("workspaceRemoteHint")}</p><button type="button" id="onboarding-remote" data-onboarding-go="projects">${t("workspaceRemoteGo")}</button>` : ""}
        </fieldset>
        ${mode === "remote" ? "" : `${taskSource ? this.sourceSelect("onboarding-task-source", "task_source", taskSource.key, t("taskModel"), taskSources) : `<p class="onboarding-empty" id="onboarding-task-empty">${t("noTaskSource")}</p>`}
        ${agyBlocked ? `<p class="field-help error" id="onboarding-agy-git">${t("agyNeedsGit")}</p>` : ""}
        <label for="onboarding-task-title">${t("taskTitle")}</label>
        <input id="onboarding-task-title" name="title" required maxlength="200" value="${escapeHTML(this.title ?? t("templateTitle"))}" ${disabled}>
        <label for="onboarding-task-request">${t("taskRequest")}</label>
        <textarea id="onboarding-task-request" name="request" required rows="3" ${disabled}>${escapeHTML(this.request ?? t("templateRequest"))}</textarea>
        <p class="field-help onboarding-readonly">${t("readOnly")}</p>
        <div class="onboarding-actions"><button id="onboarding-create-task" class="primary" type="submit" ${(mode === "existing" && !this.workspaceID) || !taskSource || agyBlocked ? "disabled" : disabled}>${t("createTask")}</button></div>`}
      </form>`;
  }

  private done(view: OnboardingView): string {
    const source = this.source(this.sourceKey);
    const pet = view.pet;
    const rows = [
      [t("summaryModel"), source ? this.sourceLabel(source) : t("summaryNone")],
      [t("summaryPet"), pet?.activated ? (pet.name || t("petReady", {name: ""})) : t("summaryNone")],
      [t("summaryTask"), view.task_id ? (this.title ?? t("templateTitle")) : t("summaryNone")],
    ];
    const cards: [OnboardingDestination, string][] = [["channels", "channels"], ["browser", "browser"], ["hardware", "hardware"], ["mail", "mail"], ["knowledge", "knowledge"], ["sync", "sync"]];
    return `<h3 tabindex="-1">${t("step4")}</h3>
      <dl class="onboarding-summary" aria-label="${t("summary")}">${rows.map(([label, value]) => `<div><dt>${label}</dt><dd>${escapeHTML(value)}</dd></div>`).join("")}</dl>
      <div class="onboarding-actions">
        ${view.task_id ? `<button type="button" class="primary" id="onboarding-open-task" data-onboarding-action="open-task">${t("openTask")}</button>` : ""}
        ${pet?.task_id ? `<button type="button" id="onboarding-say-hello" data-onboarding-action="say-hello">${t("sayHello")}</button>` : ""}
        <button type="button" id="onboarding-workbench" data-onboarding-go="tasks" data-onboarding-keep="false">${t("workbench")}</button>
      </div>
      <h4>${t("explore")}</h4>
      <ul class="onboarding-cards">${cards.map(([destination, key]) => `<li><button type="button" data-onboarding-go="${destination}" data-onboarding-keep="false">${t(key)}</button></li>`).join("")}</ul>`;
  }
}
