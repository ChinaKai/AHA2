import {api} from "./api.js";
import {SUPPORTED_BACKENDS} from "./backends.js";
import {currentLocale, t as translate} from "./i18n.js";
import {createModelHealthState, forgetModelHealth, runModelHealthCheck} from "./model_health.js";
import type {OnboardingSource, OnboardingView} from "./types.js";

// The setup guide is a lazily loaded chunk: its copy, markup and styles
// (onboarding.css) never count toward the first-screen budget.
const copy: Record<string, Record<string, string>> = {
  "zh-CN": {
    "title": "首装引导",
    "subtitle": "四步把 AHA2 用起来：接通模型、唤醒宠物、建项目并跑通第一个任务。",
    "park": "暂时收起",
    "parkTitle": "暂时收起首装引导，可从页面顶部的引导条回来继续",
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
    "remoteReady": "本机还没有就绪的组合，但已有 WSL/SSH 工作区可以运行 CLI。可以继续，在第 3 步用这个工作区创建任务。",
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
    "flowIntro": "这一步按 AHA2 的真实流程走一遍：先在项目页建项目和工作区，再到任务页创建任务。引导会先收起，页面顶部的引导条会提示下一步。",
    "flowWorkspace": "准备项目与工作区",
    "flowWorkspaceEmpty": "还没有可用的工作区。在项目页点「新建项目」，再为它配置本机目录或 WSL/SSH 远程目录作为工作区。",
    "flowWorkspaceReady": "已就绪：{n} 个工作区（{names}）。",
    "goProjectsCreate": "前往项目页创建项目与工作区",
    "goProjects": "前往项目页",
    "flowTask": "创建首个任务",
    "flowTaskHint": "在任务页点右上角「创建任务」，选择项目、工作区和模型，发出第一个任务。",
    "goTasks": "前往任务页创建首个任务",
    "taskCreated": "首个任务已创建：{title}",
    "openTask": "打开首个任务",
    "nextReady": "下一步：准备就绪",
    "summary": "已经配好的",
    "summaryModel": "模型",
    "summaryPet": "宠物",
    "summaryTask": "首个任务",
    "summaryNone": "未设置",
    "sayHello": "和宠物打招呼",
    "open": "打开",
    "finish": "完成引导",
    "confirmTitle": "完成首装引导？",
    "confirmBody": "完成后首装引导会关闭，不再自动弹出。以后想再看，随时可以点左下角设置 ⚙ →「打开首装引导」，或按 {key} 搜索「首装引导」重新打开。",
    "confirmYes": "确认完成",
    "confirmNo": "再看看",
    "explore": "接下来可以探索",
    "channels": "飞书等外部渠道",
    "browser": "内置浏览器",
    "hardware": "硬件串口 / ADB",
    "mail": "邮箱",
    "knowledge": "知识库与 Skill",
    "sync": "多设备同步",
    "bar": "首装引导",
    "barParked": "首装引导已暂时收起 · 第 {n} 步：{step}。随时可以回来继续。",
    "barModels": "在这里接入模型：在官方账号区登录或导入托管账号；或点「添加 Provider」，填好 API Base URL 和 API Key 后点「保存并添加模型」探测可用模型。完成后点右侧「返回首装引导」继续。",
    "barProjects": "先点「新建项目」，再为它配置本机或远程（WSL/SSH）工作区目录。配好后可以去「任务」页创建首个任务，或点右侧「返回首装引导」。",
    "barGoTasks": "去任务页",
    "barTasks": "点右上角「创建任务」，选择刚建好的项目、工作区和模型，发出你的第一个任务。",
    "barTask": "这是你的首个任务。看完下方速览后，点「返回首装引导」进入最后一步。",
    "barTaskSeen": "这是你的首个任务。点「返回首装引导」进入最后一步。",
    "tourTitle": "首个任务速览",
    "tourChatLabel": "主对话区",
    "tourChat": "实时查看 Agent 的思考过程、工具调用和最终回复；底部输入框随时追问或纠偏。",
    "tourPanelLabel": "右侧面板",
    "tourPanel": "查看当前任务的目标、模型、权限、工作区状态和代码改动。",
    "tourExtendLabel": "扩展能力",
    "tourExtend": "按需在顶部或右侧接入知识库、内置浏览器、硬件调试或邮箱。",
    "tourDismiss": "知道了",
  },
  "en-US": {
    "title": "Getting started",
    "subtitle": "Four steps to put AHA2 to work: connect a model, wake your pet, create a project and run a first task.",
    "park": "Hide for now",
    "parkTitle": "Hide the setup guide for now; come back from the bar at the top of the page",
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
    "remoteReady": "Nothing is ready on this computer yet, but a WSL/SSH workspace can run a CLI. Continue and use that workspace for the first task in step 3.",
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
    "flowIntro": "This step walks the real AHA2 flow: create a project and workspace on the Projects page, then a task on the Tasks page. The guide hides meanwhile; the bar at the top of the page says what to do next.",
    "flowWorkspace": "Set up a project and workspace",
    "flowWorkspaceEmpty": "No workspace yet. On the Projects page choose New project, then give it a local folder or a WSL/SSH folder as its workspace.",
    "flowWorkspaceReady": "Ready: {n} workspace(s) ({names}).",
    "goProjectsCreate": "Create a project and workspace on the Projects page",
    "goProjects": "Open the Projects page",
    "flowTask": "Create your first task",
    "flowTaskHint": "On the Tasks page choose Create Task at the top right, pick the project, workspace and model, and send your first task.",
    "goTasks": "Create the first task on the Tasks page",
    "taskCreated": "First task created: {title}",
    "openTask": "Open first task",
    "nextReady": "Next: Ready",
    "summary": "What's set up",
    "summaryModel": "Model",
    "summaryPet": "Pet",
    "summaryTask": "First task",
    "summaryNone": "Not set",
    "sayHello": "Say hello to your pet",
    "open": "Open",
    "finish": "Finish setup",
    "confirmTitle": "Finish the setup guide?",
    "confirmBody": "The guide closes and won't open by itself again. To see it later, choose Settings ⚙ at the bottom left → Open setup checklist, or press {key} and search for “setup”.",
    "confirmYes": "Finish",
    "confirmNo": "Not yet",
    "explore": "Explore next",
    "channels": "Feishu and other channels",
    "browser": "Built-in browser",
    "hardware": "Serial / ADB hardware",
    "mail": "Mail",
    "knowledge": "Knowledge and Skills",
    "sync": "Multi-device sync",
    "bar": "Setup guide",
    "barParked": "Setup guide hidden · step {n}: {step}. Come back any time.",
    "barModels": "Connect a model here: sign in or import a managed account under the official accounts, or choose Add provider, enter the API Base URL and API Key, then Save and add models to probe what's available. When done, choose Return to setup on the right.",
    "barProjects": "Choose New project first, then give it a local or WSL/SSH workspace folder. Once it's ready, go to Tasks to create your first task, or choose Return to setup on the right.",
    "barGoTasks": "Go to Tasks",
    "barTasks": "Choose Create Task at the top right, pick the project, workspace and model you just set up, and send your first task.",
    "barTask": "This is your first task. After the quick tour below, choose Return to setup for the last step.",
    "barTaskSeen": "This is your first task. Choose Return to setup for the last step.",
    "tourTitle": "Your first task at a glance",
    "tourChatLabel": "Conversation",
    "tourChat": "Follow the agent's reasoning, tool calls and final reply live; ask a follow-up or correct course from the box at the bottom.",
    "tourPanelLabel": "Side panel",
    "tourPanel": "See the task's goal, model, permissions, workspace status and code changes.",
    "tourExtendLabel": "Extensions",
    "tourExtend": "Add the knowledge base, built-in browser, hardware debugging or mail from the top or side when you need them.",
    "tourDismiss": "Got it",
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

type Operation = "dismiss" | "proxy" | "pet" | "recheck";
type NetworkState = "idle" | "checking" | "ok" | "down";
export type OnboardingDestination = "models" | "projects" | "proxy" | "channels" | "browser" | "hardware" | "mail" | "knowledge" | "sync" | "tasks";
// What the top bar explains: the page the owner is on, plus "task-first" for
// the first Task's detail page.
type BarPage = "models" | "projects" | "tasks" | "task-first" | "other";

// "Hide for now" survives a reload of this tab: "open:<n>" while the guide is
// unfinished, "done:<n>" when the owner reopened a finished guide, both with
// the step to come back to. Older values ("1", "step:<n>", "done") still read.
// The quick tour stays away once the owner chose "Got it".
const PARKED_KEY = "aha2.onboarding.parked";
const TOUR_KEY = "aha2.onboarding.tour-seen";

function savedParking(): {parked: boolean; done: boolean; step: number} {
  const value = readStorage(() => sessionStorage, PARKED_KEY);
  const match = /^(open|done|step):([0-3])$/.exec(value);
  return {parked: value !== "", done: value === "done" || match?.[1] === "done", step: match ? Number(match[2]) : -1};
}

function readStorage(storage: () => Storage, key: string): string {
  try { return storage().getItem(key) || ""; } catch { return ""; }
}

function writeStorage(storage: () => Storage, key: string, value: string): void {
  try {
    if (value) storage().setItem(key, value);
    else storage().removeItem(key);
  } catch {
    // Private mode or a full quota: the state then lasts for this page only.
  }
}

interface OnboardingNavigation {
  loadStyles(): Promise<void>;
  open(destination: OnboardingDestination): void;
  openTask(id: string): void;
  updateCatalog(): Promise<void>;
  returnChanged(): void;
  /** A Task status as the task list words it, in the page's language. */
  statusLabel(status: string): string;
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
  private parked = savedParking().parked;
  // Parked after the guide was already finished (reopened from Settings):
  // a finish seen on the next read must not take that bar away.
  private parkedDone = savedParking().done;
  // The dialog was opened from a bar no read had confirmed yet (shown because
  // the read failed): if a read then finds the guide finished elsewhere, it
  // closes again.
  private returnUnverified = false;
  // Set once the guide is finished here or in another tab: the quick tour
  // and the return bar are for a guide still in progress.
  private dismissed = false;
  private confirming = false;
  private step = savedParking().step;
  private sourceKey = "";
  private petSourceKey = "";
  private petName = "";
  private petPersonality = "";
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
  // The page the top bar was last rendered for, and its markup, so a guide
  // read that changes what the bar says can ask the shell to re-render.
  private barPage: BarPage = "other";
  private barView = "";
  private barTaskID = "";
  private barMarkup = "";
  private checkedTaskID = "";
  private channel = typeof BroadcastChannel === "function" ? new BroadcastChannel("aha2.onboarding") : null;

  constructor(private navigation: OnboardingNavigation) {
    if (this.channel) this.channel.onmessage = ({data}) => {
      if (!this.view && !this.host && !this.manual && !this.parked) return;
      if (data === "dismiss") {
        this.suppressed = this.dismissed = true;
        this.manual = this.confirming = false;
        this.setParked(false);
        this.render();
      }
      void this.refresh();
    };
    // The bar and the tour live in the page shell, outside the dialog.
    document.addEventListener("click", event => {
      const button = (event.target as Element | null)?.closest?.<HTMLElement>("[data-onboarding-bar]");
      if (!button) return;
      if (button.dataset.onboardingBar === "tour-done") {
        writeStorage(() => localStorage, TOUR_KEY, "1");
        button.closest(".onboarding-tour")?.remove();
        this.navigation.returnChanged();
      } else if (button.dataset.onboardingBar === "tasks") {
        this.navigation.open("tasks");
      }
    });
  }

  /** True while the owner left the guide for another page and can come back. */
  get showReturn(): boolean {
    return this.parked;
  }

  mount(host: HTMLElement | null): void {
    this.host = host;
    this.render();
  }

  /**
   * Opens the guide. fromBar is set when the owner chose Return on the bar,
   * the only way to act on a parking no read has confirmed yet; opening from
   * the palette or Settings is explicit and stays open whatever the read says.
   */
  open(fromBar = false): void {
    this.manual = true;
    const returning = this.parked;
    this.returnUnverified = fromBar && returning && !this.parkedDone && !this.view;
    // Back from the first Task's page: the last step is next.
    if (returning && this.barPage === "task-first" && this.stepAllowed(3)) this.step = 3;
    // Show the dialog first: a failing page re-render behind it must not keep
    // the owner from getting back into the guide.
    this.parked = this.parkedDone = false;
    writeStorage(() => sessionStorage, PARKED_KEY, "");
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
    this.loadFailed = this.manual = this.suppressed = this.dismissed = this.confirming = false;
    this.proxyOpen = null;
    this.network = "idle";
    this.networkSeq++;
    this.loadSeq++;
    this.setParked(false);
    this.parkedDone = false;
    this.step = -1;
    this.sourceKey = this.petSourceKey = this.petName = this.petPersonality = "";
    this.feedback = this.notice = this.copied = this.barMarkup = this.barView = this.barTaskID = this.checkedTaskID = "";
    this.pending = this.proxyEnabled = this.proxyURL = null;
    this.barPage = "other";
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
      // Finished in a way this tab did not hear about (also before its first
      // read, e.g. a reload after the other tab's message): drop the return
      // bar of a guide parked unfinished.
      if (view.onboarding_dismissed_at && ((this.view && !this.view.onboarding_dismissed_at) || (this.parked && !this.parkedDone) || this.returnUnverified)) {
        this.dismissed = true;
        if (this.returnUnverified) this.manual = this.confirming = false;
        if (!this.manual) this.setParked(false);
      }
      this.view = view;
      this.loadFailed = this.returnUnverified = false;
      if (view.onboarding_dismissed_at) this.suppressed = true;
      const ready = this.readySources();
      this.sourceKey = (ready.some(item => item.key === this.sourceKey) ? this.sourceKey : "") || view.recommended?.key || ready[0]?.key || "";
      this.petSourceKey = this.petSources().some(item => item.key === this.petSourceKey) ? this.petSourceKey : "";
      if (this.step < 0) this.step = this.firstOpenStep();
      if (!this.stepAllowed(this.step)) this.step = 0;
    }).catch(() => {
      if (generation === this.generation && seq === this.loadSeq) this.loadFailed = true;
    }).finally(() => {
      if (generation === this.generation && this.load === load) {
        this.load = null;
        this.render();
        this.barChanged();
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

  // The owner's first Task: the guide's own template Task from older
  // versions, or the first one made on the Tasks page.
  private firstTask(): {id: string; title: string; status: string} | null {
    const view = this.view;
    const id = view?.task_id || view?.first_task_id || "";
    return id ? {id, title: view?.first_task_title || id, status: view?.first_task_status || view?.task_status || ""} : null;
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
    if (!this.firstTask()) return 2;
    return 3;
  }

  private stepAllowed(step: number): boolean {
    return step === 0 || Boolean(this.source(this.sourceKey)) || this.workspaceReady() || this.petSources().length > 0 || (step === 3 && Boolean(this.firstTask()));
  }

  private setParked(value: boolean): void {
    const changed = this.parked !== value;
    this.parked = value;
    if (value) this.parkedDone = Boolean(this.dismissed || this.view?.onboarding_dismissed_at);
    writeStorage(() => sessionStorage, PARKED_KEY, value ? `${this.parkedDone ? "done" : "open"}:${Math.max(0, this.step)}` : "");
    if (changed) this.navigation.returnChanged();
  }

  // "Hide for now", Escape and every trip to another page close the dialog
  // and leave the return bar behind. Only "Finish setup", after its
  // confirmation, closes the guide for good.
  private park(destination?: OnboardingDestination): void {
    this.manual = this.confirming = false;
    this.suppressed = true;
    this.dialog?.close();
    this.setParked(true);
    if (destination) this.navigation.open(destination);
  }

  private ensureStyles(): boolean {
    if (this.styles === "none") {
      // Fetch onboarding.css on first use; a failed load still shows the
      // guide rather than hiding it.
      this.styles = "loading";
      const settle = () => { this.styles = "ready"; this.render(); };
      this.navigation.loadStyles().then(settle, settle);
    }
    return this.styles === "ready";
  }

  /**
   * The bar at the top of the page while the guide is hidden, with what to do
   * on the page the owner is on, and the quick tour on the first Task's page.
   * The shell calls it on every render.
   */
  bar(view: string, taskID?: string): string {
    const first = this.firstTask();
    this.barView = view;
    this.barTaskID = taskID || "";
    this.barPage = this.pageFor(view, this.barTaskID);
    // A Task opened while the guide is in progress may be the first one, made
    // on the Tasks page since the last read: read again once per Task (after
    // any read already under way, which may predate the Task).
    if (taskID && !first && this.view && !this.load && !this.dismissed && taskID !== this.checkedTaskID) {
      this.checkedTaskID = taskID;
      void this.refresh();
    }
    this.barMarkup = this.barHTML();
    if (this.barMarkup) this.ensureStyles();
    return this.barMarkup;
  }

  private pageFor(view: string, taskID: string): BarPage {
    if (taskID) return taskID === this.firstTask()?.id ? "task-first" : "other";
    return view === "models" || view === "projects" || view === "tasks" ? view : "other";
  }

  // After a read: the open Task may only now be known as the first one.
  private barChanged(): void {
    this.barPage = this.pageFor(this.barView, this.barTaskID);
    if (this.barHTML() !== this.barMarkup) this.navigation.returnChanged();
  }

  private barHTML(): string {
    const page = this.barPage;
    const tour = page === "task-first" && this.view && !this.dismissed && !this.view.onboarding_dismissed_at && readStorage(() => localStorage, TOUR_KEY) !== "1";
    if (!this.parked && !tour) return "";
    const step = Math.max(0, this.step);
    // The Projects and Tasks pages get their how-to once the guide reached
    // step 3; before that the bar just says where the guide stands.
    const kind = page === "models" || page === "task-first" || (step >= 2 && page !== "other") ? page : "parked";
    const hint = {models: t("barModels"), projects: t("barProjects"), tasks: t("barTasks"), "task-first": t(tour ? "barTask" : "barTaskSeen")}[kind as string]
      ?? t("barParked", {n: step + 1, step: t("step" + (step + 1))});
    // A bar parked in an unfinished guide waits for the first read (or its
    // failure): another tab may have finished the guide in the meantime.
    const confirmed = this.parkedDone || this.loadFailed || Boolean(this.view && !this.view.onboarding_dismissed_at);
    const bar = this.parked && confirmed ? `<div class="onboarding-return-bar" role="region" aria-label="${t("bar")}" data-onboarding-page="${kind}">
      <p class="onboarding-bar-hint">${escapeHTML(hint)}</p>
      <span class="onboarding-bar-actions">${kind === "projects" ? `<button type="button" data-onboarding-bar="tasks">${t("barGoTasks")}</button>` : ""}<button type="button" class="primary" data-onboarding-return>${t("onboarding.return")}</button></span>
    </div>` : "";
    const point = (key: string) => `<li><strong>${t(key + "Label")}</strong>${escapeHTML(t(key))}</li>`;
    const card = tour ? `<section class="onboarding-tour" aria-labelledby="onboarding-tour-title">
      <div class="onboarding-tour-head"><h2 id="onboarding-tour-title">${t("tourTitle")}</h2><button type="button" data-onboarding-bar="tour-done">${t("tourDismiss")}</button></div>
      <ol>${point("tourChat")}${point("tourPanel")}${point("tourExtend")}</ol>
    </section>` : "";
    return bar + card;
  }

  private createDialog(): HTMLDialogElement {
    const dialog = document.createElement("dialog");
    dialog.className = "onboarding-dialog";
    dialog.setAttribute("aria-labelledby", "onboarding-title");
    dialog.innerHTML = `<header class="onboarding-head">
      <div><h2 id="onboarding-title" tabindex="-1"></h2><p class="onboarding-subtitle"></p></div>
      <button type="button" id="onboarding-park" data-onboarding-action="park"></button>
    </header>
    <nav class="onboarding-progress-nav"><ol class="onboarding-progress"></ol></nav>
    <div class="onboarding-body"></div>
    <p class="onboarding-feedback" role="status" aria-live="polite" aria-atomic="true"></p>
    <footer class="onboarding-foot"></footer>`;
    dialog.addEventListener("cancel", event => {
      // Escape never ends the guide: it backs out of the finish confirmation,
      // otherwise it hides the guide behind the return bar.
      event.preventDefault();
      if (this.pending) return;
      if (this.confirming) this.cancelFinish();
      else this.park();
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
      if (field.name === "pet_name") this.petName = field.value;
      if (field.name === "pet_personality") this.petPersonality = field.value;
      if (field.name === "proxy_url") this.proxyURL = field.value;
    });
    dialog.addEventListener("change", event => {
      const field = event.target as HTMLInputElement;
      if (field.name === "source") this.sourceKey = field.value;
      else if (field.name === "pet_source") this.petSourceKey = field.value;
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
      this.park(button.dataset.onboardingGo as OnboardingDestination);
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
      case "park":
        if (!this.pending) this.park();
        break;
      case "finish":
        this.confirming = true;
        this.render();
        this.dialog?.querySelector<HTMLElement>("#onboarding-finish-confirm")?.focus();
        break;
      case "finish-cancel":
        this.cancelFinish();
        break;
      case "finish-confirm":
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
      case "open-task": {
        // The guide is not finished yet: keep the return bar so the owner
        // can come back for the last step.
        const first = this.firstTask();
        if (first) {
          this.park("tasks");
          this.navigation.openTask(first.id);
        }
        break;
      }
      case "say-hello":
        if (view?.pet?.task_id) {
          this.park("tasks");
          this.navigation.openTask(view.pet.task_id);
        }
        break;
    }
  }

  private cancelFinish(): void {
    this.confirming = false;
    this.render();
    this.dialog?.querySelector<HTMLElement>("#onboarding-finish")?.focus();
  }

  private goTo(step: number): void {
    this.step = step;
    this.feedback = this.notice = "";
    this.confirming = false;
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

  // The selection as the server's OnboardingPetInput (and OnboardingTaskInput)
  // declares it. Those handlers refuse unknown fields, so a field added here
  // must be added on the Go side as well.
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
        this.manual = this.confirming = false;
        this.suppressed = this.dismissed = true;
        this.setParked(false);
      } else if (operation === "pet") {
        void this.navigation.updateCatalog().catch(() => {});
      }
      after?.();
      if (operation !== "recheck") this.channel?.postMessage(operation);
      if (operation === "pet") {
        // A focus refresh may have read the state before this write committed.
        await this.load;
        if (generation === this.generation) await this.refresh();
      }
    } catch (error) {
      if (generation !== this.generation) return;
      this.feedback = this.failure(operation, error as Error & {code?: string});
    } finally {
      if (generation === this.generation) {
        this.pending = null;
        this.render();
      }
    }
  }

  private failure(operation: Operation, error: Error & {code?: string}): string {
    if (error instanceof TypeError) return t("onboarding.loadFailed");
    const message = error.message || "";
    if (operation === "dismiss") return t("dismissFailed");
    if (operation === "proxy") return error.code === "proxy_address_required" ? t("proxyAddressRequired") : t("proxyFailed", {message});
    if (operation === "pet") return t("petFailed", {message});
    return t("onboarding.loadFailed");
  }

  private render(): void {
    const view = this.view;
    const visible = !this.parked && (this.manual || (Boolean(this.host) && !this.suppressed && Boolean(view?.show_automatically)));
    if (!visible) {
      if (this.dialog?.open) this.dialog.close();
      return;
    }
    // Open the dialog once onboarding.css is in place.
    if (!this.ensureStyles()) return;
    const dialog = this.dialog ??= this.createDialog();
    if (view && this.step === 0 && this.network === "idle") queueMicrotask(() => { if (this.network === "idle") void this.checkNetwork(); });
    const focused = dialog.contains(document.activeElement) ? (document.activeElement as HTMLElement).id : "";
    if (!dialog.open) {
      // Once shown, the guide stays until the owner hides or finishes it:
      // the server stops showing it automatically as soon as the first task
      // exists, which happens in step 3, before the step 4 summary.
      this.manual = true;
      dialog.showModal();
      requestAnimationFrame(() => this.focus());
    }
    dialog.querySelector("#onboarding-title")!.textContent = t("title");
    dialog.querySelector(".onboarding-subtitle")!.textContent = t("subtitle");
    const park = dialog.querySelector<HTMLButtonElement>("#onboarding-park")!;
    park.textContent = t("park");
    park.title = t("parkTitle");
    park.disabled = Boolean(this.pending);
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
    const status = this.feedback || (this.pending === "pet" ? t("petBusy") : this.pending === "recheck" ? t("rechecking") : this.notice);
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
    return [Boolean(this.source(this.sourceKey)), Boolean(view.pet?.activated), Boolean(this.firstTask()), false][step];
  }

  private body(view: OnboardingView): string {
    return [() => this.environment(view), () => this.pet(view), () => this.task(view), () => this.done(view)][this.step]?.() || "";
  }

  private footer(view: OnboardingView): string {
    const disabled = this.pending ? "disabled" : "";
    const back = this.step > 0 ? `<button type="button" data-onboarding-action="back" ${disabled}>${t("back")}</button>` : "";
    if (this.step === 3 && this.confirming) {
      const key = /Mac|iPhone|iPad/.test(navigator.platform || "") ? "⌘K" : "Ctrl+K";
      return `<div class="onboarding-confirm" role="group" aria-labelledby="onboarding-confirm-title" aria-describedby="onboarding-confirm-body">
          <strong id="onboarding-confirm-title">${t("confirmTitle")}</strong>
          <p id="onboarding-confirm-body">${escapeHTML(t("confirmBody", {key}))}</p>
        </div>
        <span class="onboarding-foot-spacer"></span>
        <button type="button" id="onboarding-finish-cancel" data-onboarding-action="finish-cancel" ${disabled}>${t("confirmNo")}</button>
        <button type="button" class="primary" id="onboarding-finish-confirm" data-onboarding-action="finish-confirm" ${disabled}>${t("confirmYes")}</button>`;
    }
    if (this.step === 3) return `${back}<span class="onboarding-foot-spacer"></span><button type="button" class="primary" id="onboarding-finish" data-onboarding-action="finish" ${disabled}>${t("finish")}</button>`;
    const recheck = this.step === 0 ? `<button type="button" id="onboarding-recheck" data-onboarding-action="recheck" ${disabled}>${t("recheck")}</button>` : "";
    const done = this.step === 1 ? view.pet?.activated : Boolean(this.firstTask());
    const skip = this.step > 0 && !done
      ? `<button type="button" id="onboarding-skip" data-onboarding-action="next" ${disabled}>${t("skip")}</button>` : "";
    const next = this.step === 0 || done
      ? `<button type="button" class="primary" id="onboarding-next" data-onboarding-action="next" ${this.stepAllowed(this.step + 1) ? disabled : "disabled"}>${t(this.step === 2 ? "nextReady" : "next")}</button>` : "";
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

  // Step 3 walks the real flow: the Projects page for a project and its
  // workspace, then the Tasks page for the first Task. The guide only shows
  // where things stand and parks itself behind the return bar on the way.
  private task(view: OnboardingView): string {
    const workspaces = view.workspaces || [];
    const first = this.firstTask();
    const names = workspaces.slice(0, 3).map(item => item.name || item.root_path).join(currentLocale() === "zh-CN" ? "、" : ", ") + (workspaces.length > 3 ? "…" : "");
    const workspaceStep = workspaces.length
      ? `<p class="field-help good" id="onboarding-workspace-ready">${escapeHTML(t("flowWorkspaceReady", {n: workspaces.length, names}))}</p>
        <div class="onboarding-actions"><button type="button" id="onboarding-projects" data-onboarding-go="projects">${t("goProjects")}</button></div>`
      : `<p class="field-help" id="onboarding-workspace-empty">${t("flowWorkspaceEmpty")}</p>
        <div class="onboarding-actions"><button type="button" class="primary" id="onboarding-projects" data-onboarding-go="projects">${t("goProjectsCreate")}</button></div>`;
    const taskStep = first
      ? `<p class="onboarding-done" id="onboarding-task-created">${escapeHTML(t("taskCreated", {title: first.title}))}</p>
        <div class="onboarding-actions"><button type="button" class="primary" id="onboarding-open-task" data-onboarding-action="open-task">${t("openTask")}</button></div>`
      : `<p class="field-help">${t("flowTaskHint")}</p>
        <div class="onboarding-actions"><button type="button" id="onboarding-tasks" class="${workspaces.length ? "primary" : ""}" data-onboarding-go="tasks">${t("goTasks")}</button></div>`;
    return `<h3 tabindex="-1">${t("step3")}</h3>
      <p>${t("flowIntro")}</p>
      <ol class="onboarding-flow">
        <li class="${workspaces.length ? "done" : ""}" data-flow="workspace"><h4>${t("flowWorkspace")}</h4>${workspaceStep}</li>
        <li class="${first ? "done" : ""}" data-flow="task"><h4>${t("flowTask")}</h4>${taskStep}</li>
      </ol>`;
  }

  private done(view: OnboardingView): string {
    const source = this.source(this.sourceKey);
    const pet = view.pet;
    const first = this.firstTask();
    const link = (id: string, action: string, label: string) => ` <button type="button" class="link-button" id="${id}" data-onboarding-action="${action}">${label}</button>`;
    const rows = [
      [t("summaryModel"), escapeHTML(source ? this.sourceLabel(source) : t("summaryNone"))],
      [t("summaryPet"), pet?.activated ? escapeHTML(pet.name || t("petReady", {name: ""})) + (pet.task_id ? link("onboarding-say-hello", "say-hello", t("sayHello")) : "") : t("summaryNone")],
      [t("summaryTask"), first ? escapeHTML([first.title, this.navigation.statusLabel(first.status)].filter(Boolean).join(" · ")) + link("onboarding-summary-task", "open-task", t("open")) : t("summaryNone")],
    ];
    const cards: [OnboardingDestination, string][] = [["channels", "channels"], ["browser", "browser"], ["hardware", "hardware"], ["mail", "mail"], ["knowledge", "knowledge"], ["sync", "sync"]];
    return `<h3 tabindex="-1">${t("step4")}</h3>
      <dl class="onboarding-summary" aria-label="${t("summary")}">${rows.map(([label, value]) => `<div><dt>${label}</dt><dd>${value}</dd></div>`).join("")}</dl>
      <h4>${t("explore")}</h4>
      <ul class="onboarding-cards">${cards.map(([destination, key]) => `<li><button type="button" data-onboarding-go="${destination}">${t(key)}</button></li>`).join("")}</ul>`;
  }
}
