import {api, setAPIWriteHook} from "./api.js";
import {SUPPORTED_BACKENDS} from "./backends.js";
import {currentLocale, t as translate} from "./i18n.js";
import {createModelHealthState, forgetModelHealth, runModelHealthCheck} from "./model_health.js";
import {Spotlight, type SpotAction, type SpotStep} from "./onboarding_spotlight.js";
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
    "petGoIntro": "接下来打开真实的宠物设置页，按高亮依次选形象、起名（可选）、选模型，由你亲自启用并唤醒。唤醒后它会做一次自我介绍。这一步可以跳过。",
    "petGo": "前往宠物设置",
    "petAwake": "宠物已唤醒",
    "petNameLabel": "名字",
    "petModelLabel": "模型",
    "petStatusLabel": "状态",
    "petUnnamed": "还没起名",
    "petOn": "已启用，在后台工作",
    "petOff": "已停用",
    "petModelNone": "未配置",
    "petSettings": "打开宠物设置",
    "petReady": "宠物已就绪{name}",
    "petNoSource": "还没有宠物能用的模型。",
    "petNeedsCodexAccount": "宠物用 Codex 官方模型时需要托管账号，本机 Codex 登录只能跑普通任务。请到模型页导入 Codex 账号，或改选其他已就绪来源。",
    "step3Intro": "第一个任务要在某个项目的工作区里运行。引导按实际进度只带你做缺的那一步：先在项目页准备项目和工作区，再到任务页创建任务。",
    "needProject": "还没有项目。先到项目页新建一个项目，再为它添加工作区。",
    "needWorkspace": "项目「{project}」还没有工作区。到项目页为它添加本机、WSL 或 SSH 目录。",
    "needUsable": "现有工作区还不能运行已就绪的模型来源（例如远程主机没装对应 CLI）。到项目页检查，或另加一个工作区。",
    "goNewProject": "前往项目页，新建项目",
    "goAddWorkspace": "前往项目页，添加工作区",
    "needCheck": "工作区「{workspace}」还没有检测确认能用：{why}。到项目页点它的「刷新状态」检测；检测不通过时按提示修好再检测，或另加一个工作区。",
    "checkUnprobed": "保存后还没有检测过，不知道那台机器上有没有 CLI",
    "checkFailed": "上次检测没有通过，或没找到可用的 CLI",
    "goCheckWorkspace": "前往项目页，检测工作区",
    "taskDisabledReason": "要先有项目和可用的工作区，才能创建首个任务。",
    "readyLine": "已就绪：项目「{project}」· 工作区「{workspace}」",
    "goTasks": "前往任务页创建首个任务",
    "taskHint": "在任务页按高亮点「创建任务」，确认项目、工作区、模型和运行方式，填好内容后由你确认创建。",
    "taskCreated": "首个任务已创建：{title}",
    "openTask": "打开首个任务",
    "nextReady": "下一步：准备就绪",
    "summary": "已经配好的",
    "summaryModel": "模型",
    "summaryPet": "宠物",
    "summaryProject": "项目和工作区",
    "summaryTask": "首个任务",
    "summaryNone": "未设置",
    "summaryPetNone": "未唤醒",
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
    "barTaskSeen": "这是你的首个任务。点「返回首装引导」进入最后一步。",
    "barResume": "继续引导",
    "barTaken": "首装引导已在另一个标签页继续，这里由引导打开的表单已关闭，没有提交。",
    "barTakenPending": "首装引导已在另一个标签页继续。这里刚才的保存已经发出，正在等服务器的结果，那边会等它确认后再继续。",
    "barTakenSaved": "这里刚才的保存已成功，首装引导在另一个标签页继续。",
    "barTakenFailed": "这里刚才的保存没有成功，没有创建任何内容；首装引导在另一个标签页继续，可以在那边重试。",
    "barTakenKept": "这里刚才的修改没有保存：原来那次保存已经建好了。首装引导在另一个标签页继续，那边再次保存仍沿用同一次操作，不会再建一个。",
    "barTakenUnknown": "这里刚才的保存没有得到明确结果（没有答复，或服务器、代理出错），不确定是否已保存；请在另一个标签页的引导里重新读取核对。",
    "spForeignTitle": "另一个标签页正在保存",
    "spForeign": "另一个标签页的引导刚才发出了保存，还没有结果。有结果后，这里会按实际情况继续，不会再让你重复创建。现在可以暂时收起。",
    "spForeignUnknownTitle": "另一个标签页的保存结果未知",
    "spForeignUnknown": "那个标签页已关闭或没有收到服务器的答复，不确定刚才是否已保存。点「重新读取」，按服务器上的实际情况继续。",
    "spForeignRead": "重新读取",
    "spSaveUnknownTitle": "刚才的保存结果未知",
    "spSaveUnknown": "没有收到服务器的明确答复（页面刷新、连接中断或中间代理出错），不确定是否已保存。点「重新读取」按服务器上的实际情况继续；如果还没有，再次保存会沿用同一次操作，不会重复创建。",
    "formRetry": "上一次保存还没有确认结果。这次保存会沿用同一次操作：服务器只会创建一个，不会重复。",
    "formKept": "原来那次保存已经建好了，这次的修改没有保存。再次保存仍沿用同一次操作：改回原来填写的内容（包括项目和工作区）会找回已经建好的那个，不会再建一个。",
    "formFresh": "原来那次保存建的已经不在了，这次也没有保存任何内容。再次保存会作为一次新的创建。",
    "startDone": "首个任务已创建并启动。",
    "startDraft": "首个任务的草稿已创建，可先完成配置再启动。",
    "startPreparing": "首个任务已创建，工作区还在准备，首轮还没开始。",
    "startFailed": "首个任务已创建，但首轮没有启动。",
    "startUnknown": "首个任务已创建，首轮是否已启动还不确定。",
    "startCheck": "重新核实首轮",
    "startChecking": "核实中…",
    "startCheckFailed": "这次没能核实，稍后再试。",
    "startOpen": "打开任务",
    "barOffer": "上次的首装引导还没走完，停在「{where}」。点「继续引导」直接回到那一步。",
    "offerPet": "宠物设置",
    "offerProject": "准备项目和工作区",
    "offerTask": "创建首个任务",
    "offerTour": "首个任务导览",
    "barPaused": "引导已暂时收起，页面可以自由使用。",
    "barPetFlow": "宠物设置引导中：按高亮依次完成形象、名字、模型、启用和唤醒。",
    "barPetAway": "宠物设置引导还没做完。",
    "barGoPet": "回到宠物设置",
    "barPetDone": "宠物已唤醒。以后点页面右下角的宠物和它聊天，或从侧栏「宠物」打开工作台。",
    "barPetReturn": "返回首装引导，创建首个任务",
    "barProjectFlow": "项目引导中：按高亮准备项目和工作区。",
    "barProjectAway": "项目和工作区还没准备好。",
    "barGoProjects": "回到项目页",
    "barProjectDone": "项目「{project}」和工作区「{workspace}」已就绪。回到首装引导创建首个任务。",
    "barTaskFlow": "任务引导中：按高亮创建你的第一个任务。",
    "barTaskAway": "首个任务还没创建。",
    "barGoTaskPage": "回到任务页",
    "barTourFlow": "首个任务导览中，随时可以跳过。",
    "barTourDone": "导览结束。点击「返回首装引导」进入最后一步。",
    "barTourReplay": "正在重新体验首个任务导览，随时可以跳过。",
    "barTourReplayDone": "导览结束。需要时可以点击「返回首装引导」再次体验。",
    "spotHide": "暂时收起",
    "spotNext": "下一步",
    "spotProgress": "第 {n} / {total} 步",
    "spotRegion": "首装引导提示",
    "spPetLookTitle": "选一个形象",
    "spPetLook": "点一个喜欢的形象，它会出现在页面右下角。只改外观、不影响能力；不选就用当前这个。",
    "spPetIdTitle": "名字和性格（可选）",
    "spPetId": "可以给它起个名字、写几句性格偏好；都留空也行，它会在第一次自我介绍时自己起名。",
    "spPetModelTitle": "选宠物用的模型",
    "spPetModel": "宠物聊天和自主工作都用这个模型。第一步选的来源宠物能用时已带入，已有的可用选择会保留。Codex 官方模型需要托管账号。",
    "spPetEnableTitle": "由你亲自启用",
    "spPetEnable": "打开「启用宠物」开关。启用后它会在后台按巡检间隔自主查看任务、整理要你决定的事，每次工作都会调用模型、消耗额度；能做什么以页面上的「权限」开关为准，引导不会替你改。",
    "spPetWakeTitle": "保存并第一次唤醒",
    "spPetWake": "点「保存并唤醒」：先保存这页的设置，再让宠物用选好的模型做一次自我介绍。",
    "spPetWakeFailed": "没有唤醒成功。按页面上的提示改好后，可以再点一次。",
    "spPetMissing": "宠物设置还在加载，或这一步的内容暂时不在页面上。",
    "spProjNewTitle": "新建项目",
    "spProjNew": "点「新建项目」。项目把同一件事的工作区和任务归在一起。",
    "spProjNameTitle": "给项目取名",
    "spProjName": "填一个好认的名字，例如仓库名或要做的事；描述可以不填。",
    "spProjTypeTitle": "选项目类型",
    "spProjType": "普通文件夹适合任意目录；Git 仓库会记录默认分支，任务可以用独立 worktree 隔离改动。",
    "spProjCreateTitle": "创建项目",
    "spProjCreate": "确认后点「创建项目」。失败时对话框里会提示原因，改好再点即可。",
    "spProjEnterTitle": "进入项目",
    "spProjEnter": "点开项目「{project}」，在里面为它添加工作区。",
    "spWsAddTitle": "添加工作区",
    "spWsAdd": "点「添加 Workspace」。工作区是 Agent 实际读写文件的目录。",
    "spWsWhereTitle": "选在哪台机器上运行",
    "spWsWhere": "本地 + native：AHA 所在电脑上的目录；本地 + WSL：Windows 上的 Linux 子系统；远程 + SSH：另一台服务器，要填主机和用户。Agent 的 CLI 要装在那台机器上。",
    "spWsPathTitle": "填写目录",
    "spWsPath": "Root Path 填那台机器上已有目录的绝对路径，例如 /home/me/project 或 E:\\project；名称随意。",
    "spWsSaveTitle": "保存工作区",
    "spWsSave": "点「添加 Workspace」。AHA 会检测目录和 CLI，失败时对话框里会提示，改好再保存。",
    "spProjMissing": "回到项目页继续这一步。",
    "spTaskNewTitle": "创建任务",
    "spTaskNew": "点「创建任务」打开表单。",
    "spTaskWhereTitle": "选项目和工作区",
    "spTaskWhere": "已经预选了刚配好的工作区，也可以换成别的。",
    "spTaskRuntimeTitle": "确认模型和运行方式",
    "spTaskRuntime": "这里选 Agent 用的 Backend、模型和推理强度；沙箱决定能不能写文件，审批决定执行前要不要问你。第一次保持默认即可。",
    "spTaskContentTitle": "写下要做的事",
    "spTaskContent": "填标题和目标。不知道写什么，可以点「填入示例」，用一个只读的入门任务。",
    "spTaskExample": "填入示例",
    "spTaskCreateTitle": "由你确认创建",
    "spTaskCreate": "检查无误后点「创建任务」立即开始，或「创建，稍后启动」。失败时表单里会提示，改好再点。",
    "spTaskNotReady": "还没有可用的项目和工作区。先回首装引导准备好再来。",
    "spTaskMissing": "回到任务列表页继续这一步。",
    "spWsDetectTitle": "检测这个工作区",
    "spWsDetect": "点「刷新状态」检测目录和那台机器上的 CLI。检测通过就能用来创建首个任务；不通过时页面会提示原因，按提示修好再检测。",
    "spWsEditTitle": "修改这个工作区",
    "spWsEdit": "按检测提示修改目录或连接信息，改完点保存；保存后回到「刷新状态」再检测一次。",
    "spSaveCheckFailedTitle": "没能确认刚才的保存",
    "spSaveCheckFailed": "刚才已经提交，但读取结果失败了。点「重试」重新读取，不会再保存一次；也可以先暂时收起。",
    "spSavingTitle": "正在确认刚才的保存",
    "spSaving": "正在向服务器核对刚保存的结果，确认后自动进入下一步。",
    "exampleTitle": "认识这个工作区",
    "exampleRequest": "只读查看这个工作区，介绍目录结构，并告诉我你能帮我做什么。请勿修改文件。",
    "spTourChatTitle": "主对话",
    "spTourChat": "这里实时显示 Agent 的思考、工具调用和最终回复。",
    "spTourComposerTitle": "追问和纠偏",
    "spTourComposer": "任务运行中也能在这里补充要求、追问或纠正方向，消息会送到正在工作的 Agent。",
    "spTourStatusTitle": "任务状态与控制",
    "spTourStatus": "标题旁是任务状态；运行时对话下方的进度卡会显示进展，可以在那里中断或停止。",
    "spTourPanelTitle": "目标、工作区与改动",
    "spTourPanel": "这一排按钮打开右侧面板：Task Memory 看目标和进展，Context 看上下文，文件夹按钮查看工作区和代码改动。",
    "spTourExtendTitle": "扩展能力",
    "spTourExtend": "渠道、硬件调试、邮件和共享浏览器都从这里按需接入。",
    "spTourSkip": "跳过介绍",
    "spTourDone": "完成导览",
    "spTourMissing": "这块区域在当前窗口里没有显示，可以先看下一项。",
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
    "petGoIntro": "Next, the real pet settings page opens. Follow the highlights to pick a look, a name (optional) and a model, then enable and wake your pet yourself. It introduces itself once awake. You can skip this step.",
    "petGo": "Open pet settings",
    "petAwake": "Your pet is awake",
    "petNameLabel": "Name",
    "petModelLabel": "Model",
    "petStatusLabel": "Status",
    "petUnnamed": "No name yet",
    "petOn": "Enabled, working in the background",
    "petOff": "Disabled",
    "petModelNone": "Not set",
    "petSettings": "Open pet settings",
    "petReady": "Your pet is ready{name}",
    "petNoSource": "No model your pet can use yet.",
    "petNeedsCodexAccount": "Your pet needs a managed account for official Codex models; a Codex sign-in on this host only runs ordinary tasks. Import a Codex account on the Models page or pick another ready source.",
    "step3Intro": "Your first task runs in a workspace of a project. The guide follows where you actually are and only takes you through what's missing: a project and workspace on the Projects page, then the task on the Tasks page.",
    "needProject": "No project yet. Create one on the Projects page, then add a workspace to it.",
    "needWorkspace": "Project “{project}” has no workspace yet. Add a local, WSL or SSH folder to it on the Projects page.",
    "needUsable": "Your workspaces can't run any ready model source yet (for example, the remote host lacks the CLI). Check them on the Projects page or add another workspace.",
    "goNewProject": "Create a project on the Projects page",
    "goAddWorkspace": "Add a workspace on the Projects page",
    "needCheck": "Workspace “{workspace}” isn't confirmed usable yet: {why}. On the Projects page, choose its Refresh status to check it; if the check fails, fix what it says and check again, or add another workspace.",
    "checkUnprobed": "it hasn't been checked since it was saved, so nothing is known about its CLIs",
    "checkFailed": "the last check failed or found no usable CLI",
    "goCheckWorkspace": "Check the workspace on the Projects page",
    "taskDisabledReason": "You need a project and a usable workspace before creating the first task.",
    "readyLine": "Ready: project “{project}” · workspace “{workspace}”",
    "goTasks": "Create the first task on the Tasks page",
    "taskHint": "On the Tasks page, follow the highlights: choose Create Task, check the project, workspace, model and run settings, fill in what to do, and create it yourself.",
    "taskCreated": "First task created: {title}",
    "openTask": "Open first task",
    "nextReady": "Next: Ready",
    "summary": "What's set up",
    "summaryModel": "Model",
    "summaryPet": "Pet",
    "summaryProject": "Project and workspace",
    "summaryTask": "First task",
    "summaryNone": "Not set",
    "summaryPetNone": "Not awake",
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
    "barTaskSeen": "This is your first task. Choose Return to setup for the last step.",
    "barResume": "Resume guide",
    "barTaken": "The setup guide went on in another tab, so the form it opened here was closed without saving.",
    "barTakenPending": "The setup guide went on in another tab. The save sent from here is waiting for the server's answer; the other tab waits for it before going on.",
    "barTakenSaved": "The save sent from here went through; the setup guide goes on in another tab.",
    "barTakenFailed": "The save sent from here failed and nothing was created; the setup guide goes on in another tab, where you can try again.",
    "barTakenKept": "The change sent from here was not saved: the earlier save was made. The setup guide goes on in another tab, where saving again still uses the same operation and makes nothing twice.",
    "barTakenUnknown": "The save sent from here got no clear answer (none at all, or a server or proxy error), so it may or may not have saved; read again in the other tab's guide to check.",
    "spForeignTitle": "Another tab is saving",
    "spForeign": "The guide in another tab just sent a save that has no answer yet. Once it has one, the guide goes on from what was actually saved, without asking you to create it again. You can hide the guide for now.",
    "spForeignUnknownTitle": "Another tab's save has no known result",
    "spForeignUnknown": "That tab closed or got no answer from the server, so it is not known whether it saved. Choose Read again to go on from what the server has.",
    "spForeignRead": "Read again",
    "spSaveUnknownTitle": "The last save has no known result",
    "spSaveUnknown": "No clear answer came from the server (a reload, a dropped connection or a proxy error), so it is not known whether it saved. Choose Read again to go on from what the server has; if it is not there yet, saving again reuses the same operation and creates nothing twice.",
    "formRetry": "The last save has no confirmed result yet. This save goes out under the same operation: the server creates one, never two.",
    "formKept": "The earlier save was made; this change was not saved. Saving again still goes out under the same operation: with what was first filled in (project and workspace too) it finds the one already made, and never makes a second.",
    "formFresh": "What the earlier save made is gone, and nothing was saved now. Saving again goes out as a new create.",
    "startDone": "The first task is created and started.",
    "startDraft": "The first task's draft is created; finish setting it up, then start it.",
    "startPreparing": "The first task is created; its workspace is still being prepared and its first turn has not begun.",
    "startFailed": "The first task is created, but its first turn did not start.",
    "startUnknown": "The first task is created; whether its first turn started is not known yet.",
    "startCheck": "Check the first turn again",
    "startChecking": "Checking…",
    "startCheckFailed": "That check did not get through; try again shortly.",
    "startOpen": "Open the task",
    "barOffer": "Your setup guide isn't finished; it stopped at “{where}”. Choose Resume guide to go straight back there.",
    "offerPet": "Pet settings",
    "offerProject": "Project and workspace",
    "offerTask": "Create the first task",
    "offerTour": "First task tour",
    "barPaused": "The guide is hidden for now; use the page freely.",
    "barPetFlow": "Pet setup in progress: follow the highlights through look, name, model, enabling and waking.",
    "barPetAway": "Pet setup isn't finished yet.",
    "barGoPet": "Back to pet settings",
    "barPetDone": "Your pet is awake. To find it later, choose the pet at the bottom right to chat, or open its workbench from Pet in the sidebar.",
    "barPetReturn": "Return to setup and create the first task",
    "barProjectFlow": "Project setup in progress: follow the highlights to prepare a project and workspace.",
    "barProjectAway": "The project and workspace aren't ready yet.",
    "barGoProjects": "Back to Projects",
    "barProjectDone": "Project “{project}” and workspace “{workspace}” are ready. Return to setup to create the first task.",
    "barTaskFlow": "Task setup in progress: follow the highlights to create your first task.",
    "barTaskAway": "The first task hasn't been created yet.",
    "barGoTaskPage": "Back to Tasks",
    "barTourFlow": "Touring your first task. Skip any time.",
    "barTourDone": "Tour finished. Choose Return to setup for the last step.",
    "barTourReplay": "Replaying the first task tour. Skip any time.",
    "barTourReplayDone": "Tour finished. Choose Return to setup to take it again any time.",
    "spotHide": "Hide for now",
    "spotNext": "Next",
    "spotProgress": "Step {n} of {total}",
    "spotRegion": "Setup guide tip",
    "spPetLookTitle": "Pick a look",
    "spPetLook": "Choose a look you like; your pet shows up at the bottom right. It only changes appearance, not abilities. Skip it to keep the current one.",
    "spPetIdTitle": "Name and personality (optional)",
    "spPetId": "Give it a name and a few words about its personality, or leave both empty and it names itself in its first introduction.",
    "spPetModelTitle": "Choose your pet's model",
    "spPetModel": "Your pet chats and works with this model. The source from step 1 is filled in when the pet can use it; a working choice you already have is kept. Official Codex models need a managed account.",
    "spPetEnableTitle": "Enable it yourself",
    "spPetEnable": "Turn on Enable pet. Once enabled it checks on tasks in the background on its own schedule and collects what needs your decision; every run calls the model and uses your quota. What it may do follows the Permissions switches on this page; the guide never changes them.",
    "spPetWakeTitle": "Save and wake it for the first time",
    "spPetWake": "Choose Save and wake: this page's settings are saved, then your pet introduces itself with the model you chose.",
    "spPetWakeFailed": "Your pet didn't wake. Fix what the page says and try again.",
    "spPetMissing": "Pet settings are still loading, or this part isn't on the page right now.",
    "spProjNewTitle": "Create a project",
    "spProjNew": "Choose New project. A project groups the workspaces and tasks for one piece of work.",
    "spProjNameTitle": "Name the project",
    "spProjName": "Pick a name you'll recognize, such as the repository or the job; the description is optional.",
    "spProjTypeTitle": "Choose the project type",
    "spProjType": "A plain folder fits any directory; a Git repository records the default branch so tasks can isolate changes in their own worktree.",
    "spProjCreateTitle": "Create the project",
    "spProjCreate": "When it looks right, choose Create project. If it fails, the dialog says why; fix it and try again.",
    "spProjEnterTitle": "Open the project",
    "spProjEnter": "Open project “{project}” to add a workspace to it.",
    "spWsAddTitle": "Add a workspace",
    "spWsAdd": "Choose Add Workspace. A workspace is the folder the agent actually reads and writes.",
    "spWsWhereTitle": "Choose where it runs",
    "spWsWhere": "Local + native: a folder on the computer running AHA. Local + WSL: the Linux subsystem on Windows. Remote + SSH: another server; enter its host and user. The agent's CLI must be installed on that machine.",
    "spWsPathTitle": "Enter the folder",
    "spWsPath": "Root Path is the absolute path of an existing folder on that machine, such as /home/me/project or E:\\project. Any name will do.",
    "spWsSaveTitle": "Save the workspace",
    "spWsSave": "Choose Add Workspace. AHA checks the folder and CLI; if it fails, the dialog says why. Fix it and save again.",
    "spProjMissing": "Go back to the Projects page to continue this step.",
    "spTaskNewTitle": "Create a task",
    "spTaskNew": "Choose Create Task to open the form.",
    "spTaskWhereTitle": "Choose the project and workspace",
    "spTaskWhere": "The workspace you just set up is preselected; pick another if you like.",
    "spTaskRuntimeTitle": "Check the model and run settings",
    "spTaskRuntime": "Pick the agent's backend, model and reasoning effort. The sandbox decides whether it may write files; approval decides whether it asks before running commands. Defaults are fine for a first task.",
    "spTaskContentTitle": "Say what to do",
    "spTaskContent": "Fill in a title and goal. Not sure what to write? Choose Fill in an example for a read-only first task.",
    "spTaskExample": "Fill in an example",
    "spTaskCreateTitle": "Create it yourself",
    "spTaskCreate": "When it looks right, choose Create Task to start now, or Create, start later. If it fails, the form says why; fix it and try again.",
    "spTaskNotReady": "There's no usable project and workspace yet. Return to setup to prepare them first.",
    "spTaskMissing": "Go back to the task list to continue this step.",
    "spWsDetectTitle": "Check this workspace",
    "spWsDetect": "Choose Refresh status to check the folder and the CLIs on that machine. Once it passes, it can run your first task; if not, the page says why. Fix it and check again.",
    "spWsEditTitle": "Fix this workspace",
    "spWsEdit": "Change the folder or the connection as the check said, then Save. After saving, check it again with Refresh status.",
    "spSaveCheckFailedTitle": "Couldn't confirm the save",
    "spSaveCheckFailed": "What you saved was sent, but reading it back failed. Retry reads it again without saving twice; you can also hide the guide for now.",
    "spSavingTitle": "Checking what you saved",
    "spSaving": "Checking the save with the server; the next step follows once it is confirmed.",
    "exampleTitle": "Get to know this workspace",
    "exampleRequest": "Look through this workspace read-only, describe its folder structure, and tell me what you can help me with. Do not modify any files.",
    "spTourChatTitle": "Conversation",
    "spTourChat": "The agent's reasoning, tool calls and final reply show up here live.",
    "spTourComposerTitle": "Follow up and correct course",
    "spTourComposer": "Even while the task runs, add to the request, ask a follow-up or correct course here; the message goes to the working agent.",
    "spTourStatusTitle": "Task status and controls",
    "spTourStatus": "The task status sits next to the title. While it runs, the progress card under the conversation shows what's happening and lets you interrupt or stop it.",
    "spTourPanelTitle": "Goal, workspace and changes",
    "spTourPanel": "These buttons open the side panel: Task Memory for the goal and progress, Context for what the agent sees, and the folder button for the workspace and code changes.",
    "spTourExtendTitle": "Extensions",
    "spTourExtend": "Channels, hardware debugging, mail and the shared browser are added from here when you need them.",
    "spTourSkip": "Skip the tour",
    "spTourDone": "Finish tour",
    "spTourMissing": "This area isn't shown in the current window; go on to the next one.",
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

type Operation = "dismiss" | "proxy" | "recheck";
type NetworkState = "idle" | "checking" | "ok" | "down";
export type OnboardingDestination = "models" | "projects" | "proxy" | "channels" | "browser" | "hardware" | "mail" | "knowledge" | "sync" | "tasks" | "pet-settings";
// What the top bar explains: the page the owner is on, plus "task-first" for
// the first Task's detail page.
type BarPage = "models" | "projects" | "tasks" | "task-first" | "pet-settings" | "other";
// A walk through a real page under the spotlight (task-1106): pet settings,
// the Projects page, the Tasks page, and the first Task's detail page.
type Flow = "pet" | "project" | "task" | "tour";
interface FlowState {
  flow: Flow;
  /** Brought over from a closed tab: offered on the bar, not yet resumed here. */
  offer?: boolean;
  /** "Hide for now" in the bubble: no spotlight until Resume. */
  paused: boolean;
  /** Information steps the owner moved past with Next. */
  seen: string[];
  /** The first-task tour opened again from the guide after it was seen:
   * it runs past the seen mark until its own Finish or Skip. */
  replay?: boolean;
}

// "Hide for now" survives a reload of this tab: "open:<n>" while the guide is
// unfinished, "done:<n>" when the owner reopened a finished guide, both with
// the step to come back to. Older values ("1", "step:<n>", "done") still read.
// The first-task tour stays away once the owner finished or skipped it.
const PARKED_KEY = "aha2.onboarding.parked";
const TOUR_KEY = "aha2.onboarding.tour-seen";
// The walk in progress, per tab: another tab (or a plain visit) never gets a
// spotlight it did not ask for.
const FLOW_KEY = "aha2.onboarding.flow";
// What a closed tab leaves for the next one, per browser (localStorage): the
// walk, the information steps already seen, the guide step and the tab that
// owns it. Nothing typed, no credentials, no conversation. A new tab offers to
// resume it on the bar; it never resumes on its own.
const RESUME_KEY = "aha2.onboarding.resume";
// This tab's id (sessionStorage, so a reload keeps it).
const TAB_KEY = "aha2.onboarding.tab";
// How long a new tab waits for a live tab that owns the walk to answer.
const OWNER_WAIT_MS = 400;
// The app's dialogs a walk leads through, and the prefix of their steps.
const DIALOG_PREFIX: Record<string, string> = {"project-dialog": "proj-", "workspace-dialog": "ws-", "task-dialog": "task-"};
const WALK_DIALOGS: Record<string, string[]> = {project: ["project-dialog", "workspace-dialog"], task: ["task-dialog"]};
// A save a walk's form sent and has no answer for yet, shared by the tabs:
// a tab that takes the walk over meanwhile waits for its outcome (written
// here once known) instead of offering to create the same thing again.
// Only which tab, which form and the save's operation id, never what was
// typed. A create the walk sends carries that id (OPERATION_FIELD); the
// server makes one object per id, so until the outcome is known for sure
// (saved, or refused and nothing made) every new attempt at that form,
// here, after a reload or in the tab that took over, sends the same id.
// retry: read again found nothing yet; the next attempt reuses the id.
// kept: the server refused this attempt's content as a conflict with the
// operation's earlier save, whose object is there (or not known to be
// gone): that save went through, and the next attempt from the form still
// up reuses the id, so the first content finds it again. No hold: nothing
// is unknown; once that form closes it settles like any known outcome.
const SAVE_KEY = "aha2.onboarding.saving";
// A guide Task that was created but whose first Turn is not known to have
// started (start_state preparing, start_failed or start_unknown): its id,
// the operation that made it and the server's state and words. The bar
// offers to check again by that operation (which starts or resumes the one
// first message, never a new Task) until the server says it started.
const START_KEY = "aha2.onboarding.task-start";
// at: when it was written (a mark from before had none, or seen).
interface StartMark { task: string; op: string; state: string; message: string; at?: number; seen?: number }
// Each check of the way back, from any tab, keeps a record of its own under
// START_CHECK_PREFIX + its id, written only by the tab that sent it: out
// (just sent, at the time it went), then its answer's state and words (and
// done, when it came back), a start (final) or failed (no answer, a proxy
// error). No tab ever reads a
// record to write it back, so two tabs whose answers come back at the same
// moment cannot overwrite each other from what they read before the other's
// write reached them (localStorage has no cross-tab transaction; Web Locks
// need a secure context, which a LAN address over http is not, and do not
// promise another tab's write is visible when the lock is granted). Every
// tab merges the mark and the records the same way (startView), so once
// the writes have reached each other all tabs show the same.
const START_CHECK_PREFIX = "aha2.onboarding.task-start.check.";
interface StartCheck { task: string; op: string; at: number; state?: string; message?: string; done?: number; final?: boolean; failed?: boolean }
// Where builds before kept a failed check's id (cleared with the records).
const START_FAILED_KEY = "aha2.onboarding.task-start-failed";
const START_STATES = ["preparing", "start_failed", "start_unknown"];
// The states that end a way back (the server's start_state protocol): it
// started, or it is a draft to start by hand. Only these clear it; an answer
// with no start state or one not known here counts as a check that did not
// get through.
const START_FINAL = ["started", "draft"];
// What a state tells about the first turn: a failure (with its words) most,
// then preparing, then not known. Weighs two answers whose checks went out
// in the same millisecond, where which is newer cannot be told.
const START_WEIGHT: Record<string, number> = {start_unknown: 0, preparing: 1, start_failed: 2};

// The records of the checks of a way back (same Task and operation).
function startChecks(mark: StartMark): StartCheck[] {
  const checks: StartCheck[] = [];
  try {
    for (let index = 0; index < localStorage.length; index++) {
      const key = localStorage.key(index);
      if (!key?.startsWith(START_CHECK_PREFIX)) continue;
      const check = JSON.parse(localStorage.getItem(key) || "null") as StartCheck | null;
      if (check?.task === mark.task && check.op === mark.op && typeof check.at === "number") checks.push(check);
    }
  } catch {
    // Storage unreadable: the mark alone.
  }
  return checks;
}

// Drops the records of checks that belong to no way back kept (all of them
// when none is), and what builds before kept. A way back one of whose
// checks started it (the tab that got the start closed before clearing
// it) goes too.
function pruneStartChecks(): void {
  let mark = savedStart();
  if (mark && startChecks(mark).some(check => check.final)) {
    writeStorage(() => localStorage, START_KEY, "");
    mark = null;
  }
  try {
    for (let index = localStorage.length; index--;) {
      const key = localStorage.key(index);
      if (!key?.startsWith(START_CHECK_PREFIX)) continue;
      const check = JSON.parse(localStorage.getItem(key) || "null") as StartCheck | null;
      if (!mark || check?.task !== mark.task || check.op !== mark.op) localStorage.removeItem(key);
    }
    if (!mark) localStorage.removeItem(START_FAILED_KEY);
  } catch {
    // Left for the next page to drop.
  }
}

// The way back as every tab shows it, merged from the mark and its checks'
// records, whatever order they were written or reached this tab in:
// - a start in any check ends it;
// - else the state and words of the answer to the check sent last (the
//   mark's own at when none is newer); for checks sent in the same
//   millisecond the one that tells more, then the words, so it never
//   depends on which came first;
// - failed: the check sent last did not get through, none other sent at
//   that time was answered or is still out, and no answer came back after
//   it went (so never over an answer written since, from any check).
function startView(): (StartMark & {failed: boolean}) | null {
  const mark = savedStart();
  if (!mark) return null;
  const checks = startChecks(mark);
  if (checks.some(check => check.final)) return null;
  const base = mark.at ?? mark.seen ?? 0;
  let best = {state: mark.state, message: mark.message, at: base};
  for (const check of checks) {
    if (!check.state || !START_STATES.includes(check.state)) continue;
    const more = check.at - best.at || (START_WEIGHT[check.state] ?? 0) - (START_WEIGHT[best.state] ?? 0)
      || ((check.message || "") > best.message ? 1 : 0);
    if (more > 0) best = {state: check.state, message: check.message || "", at: check.at};
  }
  const latest = Math.max(base, ...checks.map(check => check.at));
  const failed = latest > base && checks.some(check => check.failed && check.at === latest)
    && !checks.some(check => !check.failed && (check.at === latest || (Boolean(check.state) && (check.done ?? check.at) >= latest)));
  return {task: mark.task, op: mark.op, state: best.state, message: best.message, failed};
}
const OPERATION_FIELD = "onboarding_operation_id";
type SaveOutcome = "ok" | "failed" | "unknown" | "kept";
// How often a tab waiting for another tab's save checks that tab is there.
const FOREIGN_ASK_MS = 2000;
interface SaveMark { tab: string; dialog: string; op: string; outcome?: SaveOutcome | "retry" }
// The notes a walk form shows about its operation (noteForm).
const FORM_NOTES = {formRetry: "data-onboarding-retry", formKept: "data-onboarding-kept", formFresh: "data-onboarding-fresh"} as const;
const FORM_NOTE_SELECTOR = Object.values(FORM_NOTES).map(name => `[${name}]`).join(",");
interface WalkSave {
  dialog: string;
  tab: string;
  op: string;
  // The opening of the dialog that sent it, and its form.
  token: number;
  form: HTMLFormElement;
  // taken: the walk went to another tab meanwhile. orphan: that opening
  // closed first; the late answer then goes nowhere near the form.
  taken: boolean;
  orphan: boolean;
}
// The pet source the first step chose; the pet settings page starts from it.
const PET_SOURCE_KEY = "aha2.onboarding.pet-source";
// The workspace the project walk finished with; the task walk preselects it.
const FLOWS: readonly Flow[] = ["pet", "project", "task", "tour"];

function savedParking(): {parked: boolean; done: boolean; step: number} {
  const value = readStorage(() => sessionStorage, PARKED_KEY);
  const match = /^(open|done|step):([0-3])$/.exec(value);
  return {parked: value !== "", done: value === "done" || match?.[1] === "done", step: match ? Number(match[2]) : -1};
}

function seenKeys(value: unknown): string[] {
  return Array.isArray(value) ? value.filter((item): item is string => typeof item === "string" && item.length <= 40).slice(0, 40) : [];
}

function savedFlow(): FlowState | null {
  try {
    const value = JSON.parse(readStorage(() => sessionStorage, FLOW_KEY) || "null");
    if (!value || !FLOWS.includes(value.flow)) return null;
    return {flow: value.flow, paused: Boolean(value.paused), offer: Boolean(value.offer), seen: seenKeys(value.seen), ...(value.flow === "tour" && value.replay === true ? {replay: true} : {})};
  } catch {
    return null;
  }
}

interface ResumeMark {
  flow: Flow | "";
  seen: string[];
  step: number;
  tab: string;
  replay?: boolean;
}

function savedSave(): SaveMark | null {
  try {
    const value = JSON.parse(readStorage(() => localStorage, SAVE_KEY) || "null");
    if (!value || typeof value.tab !== "string" || typeof value.dialog !== "string") return null;
    const op = typeof value.op === "string" && /^[\w-]{8,128}$/.test(value.op) ? value.op : "";
    return {tab: value.tab, dialog: value.dialog, op, outcome: ["ok", "failed", "unknown", "retry", "kept"].includes(value.outcome) ? value.outcome : undefined};
  } catch {
    return null;
  }
}

// An explicit refusal: the server answered and made nothing. That includes
// a guide operation's conflict (onboarding_operation_conflict: the operation
// belongs to its original save, this content was not saved); whether that
// original save's object is still there decides what the next attempt
// sends (settleSave). A timeout, another conflict, a busy answer (also
// onboarding_operation_in_progress), a 5xx (also from a proxy in between) or
// no answer at all leaves it open whether the save went through.
function saveOutcome(status: number, code = ""): SaveOutcome {
  if (code === "onboarding_operation_conflict") return "failed";
  return status >= 200 && status < 300 ? "ok" : status >= 400 && status < 500 && ![408, 409, 425, 429].includes(status) ? "failed" : "unknown";
}

// Said in the walk's form, in place of what it said before: the save
// before had no known result and this one goes out under the same
// operation (formRetry); the change was refused and the operation still
// stands for its earlier save (formKept); or the next save is a new
// create (formFresh).
function noteForm(form: HTMLFormElement, key: keyof typeof FORM_NOTES): void {
  const current = form.querySelector(FORM_NOTE_SELECTOR);
  if (current?.hasAttribute(FORM_NOTES[key])) return;
  current?.remove();
  const note = document.createElement("p");
  note.className = "onboarding-taken-note";
  note.setAttribute(FORM_NOTES[key], "");
  note.setAttribute("role", "status");
  note.textContent = t(key);
  form.querySelector(".dialog-actions")?.before(note);
}

// Whether the object a guide operation's conflict names is still there: a
// lookup that finds it, or that cannot tell, says yes; only one that finds
// it missing (or no object at all) says no.
async function conflictKept(kind = "", id = ""): Promise<boolean> {
  if (!id) return false;
  try {
    if (kind === "task") {
      await api.request(`/api/v1/tasks/${encodeURIComponent(id)}`);
      return true;
    }
    const list = kind === "project" ? "projects" : kind === "workspace" ? "workspaces" : "";
    if (!list) return true;
    const answer = await api.request<Record<string, unknown>>(`/api/v1/${list}`);
    const items = answer?.[list];
    if (!Array.isArray(items)) return true;
    return items.some(item => (item as {id?: string} | null)?.id === id) || Boolean(answer.has_more);
  } catch (error) {
    return Number((error as {status?: number} | null)?.status) !== 404;
  }
}

function newOperation(): string {
  try {
    return `guide_${[...crypto.getRandomValues(new Uint8Array(16))].map(byte => byte.toString(16).padStart(2, "0")).join("")}`;
  } catch {
    return `guide_${Date.now().toString(36)}${Math.random().toString(36).slice(2, 14)}`;
  }
}

// The walk dialog a write saves (Create or Save in that form), or "".
function saveDialog(method: string, path: string): string {
  const [, kind, id] = path.match(/^\/api\/v1\/(projects|workspaces|tasks)(\/[^/]+)?$/) || [];
  if (!kind || (method !== (id ? "PUT" : "POST")) || (kind === "tasks" && id)) return "";
  return `${kind.slice(0, -1)}-dialog`;
}

function savedStart(): StartMark | null {
  try {
    const value = JSON.parse(readStorage(() => localStorage, START_KEY) || "null");
    return value && typeof value.task === "string" && typeof value.op === "string" && START_STATES.includes(value.state) ? value : null;
  } catch {
    return null;
  }
}

// Keeps or clears the mark from a guide Task answer (a create, a replay or a
// check): only a Task created under an operation and not started keeps one.
// The server says the start state in Chinese; the answer the page goes on to
// show says it in the page's language, keeping the error's own words. The
// mark keeps only those words: the bar says the state itself.
function noteStart(answer: unknown, op: string): void {
  const value = answer as {task?: {id?: string}; start_state?: string; start_message?: string; start_error?: string} | null;
  const task = value?.task?.id;
  if (!task || !value?.start_state) return;
  const detail = value.start_error || "";
  value.start_message = `${t({started: "startDone", draft: "startDraft", preparing: "startPreparing", start_failed: "startFailed"}[value.start_state] || "startUnknown")}${detail ? ` ${detail}` : ""}`;
  if (op && START_STATES.includes(value.start_state)) {
    writeStorage(() => localStorage, START_KEY, JSON.stringify({task, op, state: value.start_state, message: detail, at: Date.now()}));
    pruneStartChecks();
  } else if (START_FINAL.includes(value.start_state) && savedStart()?.task === task) {
    writeStorage(() => localStorage, START_KEY, "");
    pruneStartChecks();
  }
}

function savedResume(): ResumeMark | null {
  try {
    const value = JSON.parse(readStorage(() => localStorage, RESUME_KEY) || "null");
    if (!value || typeof value.tab !== "string") return null;
    const step = Number(value.step);
    return {flow: FLOWS.includes(value.flow) ? value.flow : "", seen: seenKeys(value.seen), step: step >= 0 && step <= 3 ? step : 0, tab: value.tab,
      ...(value.flow === "tour" && value.replay === true ? {replay: true} : {})};
  } catch {
    return null;
  }
}

// existed: the id came with the tab's sessionStorage, from a reload of this
// tab or copied into a duplicate (window.open, "Duplicate tab").
// reload: the page was reloaded in place, so it is this tab whatever else
// is open (a copy never starts as a reload).
function currentTab(): {id: string; existed: boolean; reload: boolean} {
  const saved = readStorage(() => sessionStorage, TAB_KEY);
  if (saved) return {id: saved, existed: true, reload: navigationType() === "reload"};
  return {id: newTab(), existed: false, reload: false};
}

function navigationType(): string {
  try {
    return (performance.getEntriesByType("navigation")[0] as PerformanceNavigationTiming | undefined)?.type || "";
  } catch {
    return "";
  }
}

function newTab(): string {
  const id = Math.random().toString(36).slice(2, 12);
  writeStorage(() => sessionStorage, TAB_KEY, id);
  return id;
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

function query<T extends Element = HTMLElement>(selector: string): T | null {
  return document.querySelector<T>(selector);
}

function all(...selectors: string[]): Element[] {
  return selectors.flatMap(selector => [...document.querySelectorAll(selector)]);
}

// The open Task's conversation list scrolled to its newest message.
function conversationAtEnd(): boolean {
  const list = query("#conversation-list");
  return Boolean(list && list.scrollHeight - list.scrollTop - list.clientHeight <= 2);
}

// Back at the newest message, now and once the page has laid out again.
function keepConversationAtEnd(): void {
  const list = query("#conversation-list");
  if (!list) return;
  const pin = () => { if (list.isConnected) list.scrollTop = list.scrollHeight; };
  pin();
  requestAnimationFrame(() => { pin(); requestAnimationFrame(pin); });
}

interface WalkStep {
  id: string;
  title: string;
  body?: string;
  variant?: string;
  missing: string;
  targets: () => Element[];
  allow?: () => Element[];
  actions?: SpotAction[];
  /** An action step: passed once its real result is there. */
  done?: () => boolean;
  /** Not part of this walk as things stand. */
  skip?: () => boolean;
  status?: () => string;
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
  // Set once the guide is finished here or in another tab: the walks and
  // the return bar are for a guide still in progress.
  private dismissed = false;
  private confirming = false;
  private step = savedParking().step;
  private sourceKey = "";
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
  // The Task whose first Turn this page is checking now (not stored).
  private startChecking = "";
  private barPlace = "";
  private checkedTaskID = "";
  // The Task's conversation sat at its newest message when the guide's
  // dialog opened over it (which takes the bar above the Task away).
  // The Task whose conversation was at its newest message when the guide
  // opened over it ("" when none).
  private listPinned = "";
  private flow: FlowState | null = savedFlow();
  private spot: Spotlight | null = null;
  private observer: MutationObserver | null = null;
  private syncFrame = 0;
  // The modal dialogs open at the last sync: one that closes may have just
  // saved a project, workspace or task, so the guide reads again.
  private openDialogs = new Set<string>();
  // The app's project, workspace and task dialogs the walk's own step
  // opened (the owner clicked the step's New project, Add workspace, Edit
  // or Create Task), each with the token of that opening: when another tab
  // takes the walk over they are ended here, not left behind as a second
  // filled-in form that can still save. A close ends the opening; the
  // dialog's next ordinary use is the page's own.
  private walkDialogs = new Map<string, number>();
  private walkOpenings = 0;
  // The dialog the step's opener just asked for, until it opens; any other
  // click forgets it.
  private opening = "";
  // What became of a walk's form here after another tab took the walk over,
  // for the bar: closed unsent, or a save sent before the takeover still on
  // its way, then saved, failed or of unknown result.
  private takenNote: "" | "closed" | "pending" | SaveOutcome = "";
  // Another tab took the walk from this one: nothing here starts a walk by
  // itself (the first task's tour after a late save) until the guide is
  // taken up here again.
  private released = false;
  // The save a walk's form here sent and its state: sent and waiting, then
  // its outcome. taken: the walk went to another tab meanwhile.
  private walkSave: WalkSave | null = null;
  // A save another tab's walk sent before this tab took the walk over: the
  // walk here holds until its outcome is known and read back. waiting: the
  // tab answered it is still on it; gone: no answer (closed); unknown: it
  // ended without a response; checking: reading again on the owner's word.
  private foreign: {tab: string; state: "asking" | "waiting" | "gone" | "unknown" | "checking"} | null = null;
  private channel = typeof BroadcastChannel === "function" ? new BroadcastChannel("aha2.onboarding") : null;
  private tab = "";
  // Checking whether this tab's id is still live in another tab: then this is
  // a duplicate that copied its sessionStorage, not a reload. Nothing of the
  // copied walk or bar shows meanwhile. tabNonce stays valid after the wait,
  // so a late answer from a busy original still takes the copy's walk away.
  private tabCheck = false;
  private tabNonce = "";
  // A fresh tab found a closed tab's progress and is asking whether a live
  // tab still owns it; the guide stays out of sight meanwhile.
  private offerPending = false;
  // The closed tab's progress taken up on the bar here, not yet acted on:
  // a late answer from a live tab that owns it takes it back.
  private offered = false;
  // Another live tab has the guide in hand (open, walking or hidden for now):
  // this tab is an ordinary visit and never opens the guide by itself. The
  // owner can still open it here (palette, Settings), which takes it over.
  private elsewhere = false;
  // The owner opened the guide in this tab (palette, Settings, the bar).
  private asked = false;
  // This tab's id came along with copied sessionStorage and no live tab has
  // claimed it (a copy whose original is busy, or this tab after a plain
  // navigation). Taking the guide up here first moves it to an id of its own,
  // as a new tab would: a late answer for the old id then changes nothing.
  private borrowed = false;
  // The walk's dialog that just closed, until a read made after it closed
  // confirms what it saved: the step held meanwhile, so a slow read can't
  // bring back "New project" and invite a second save.
  private saving = "";
  // The read confirming that save failed: the hold stays, with Read again.
  private savingFailed = false;
  // Back from the pet walk with the wake not yet in a read: the read that
  // shows it moves the guide on to the first task.
  private petReturn = false;
  // A workspace detection the owner started during the project walk: once
  // its button is usable again the guide reads what it found.
  private detecting = "";

  constructor(private navigation: OnboardingNavigation) {
    pruneStartChecks();
    const tab = currentTab();
    this.tab = tab.id;
    if (this.channel) this.channel.onmessage = ({data}) => {
      if (data && typeof data === "object") {
        this.ownerMessage(data as {type?: string; tab?: string; nonce?: string; outcome?: string});
        return;
      }
      if (data === "dismiss") {
        // Finished in another tab: also before this tab's first read, while
        // it still asks who owns the guide or has taken a closed tab's
        // progress up. Reads under way predate the finish and are dropped;
        // nothing pending may bring the guide or its bar back.
        this.suppressed = this.dismissed = true;
        this.manual = this.confirming = false;
        this.offerPending = this.offered = this.tabCheck = false;
        this.generation++;
        this.load = null;
        this.clearResume();
        this.setFlow(null);
        this.setParked(false);
        this.render();
        if (!this.view && !this.host) return;
      } else if (!this.view && !this.host && !this.manual && !this.parked) return;
      void this.refresh();
    };
    // The bar lives in the page shell, outside the dialog.
    document.addEventListener("click", event => {
      const detect = (event.target as Element | null)?.closest?.<HTMLButtonElement>("[data-detect]");
      if (detect && this.flow?.flow === "project") this.detecting = detect.dataset.detect || "";
      const button = (event.target as Element | null)?.closest?.<HTMLElement>("[data-onboarding-bar]");
      if (!button) return;
      const action = button.dataset.onboardingBar;
      const start = savedStart();
      if (action === "start-open" && start) this.navigation.openTask(start.task);
      else if (action === "start-check" && start) void this.checkStart(start);
      else if (action === "tasks") this.navigation.open("tasks");
      else if (action === "continue" && this.flow) void this.continueOffer();
      else if (action === "resume" && this.flow) {
        this.flow.paused = false;
        this.saveFlow(true);
        this.navigation.returnChanged();
        this.scheduleSync();
      } else if (action === "goto" && this.flow) {
        const first = this.firstTask();
        if (this.flow.flow === "tour" && first) this.navigation.openTask(first.id);
        else this.navigation.open(({pet: "pet-settings", project: "projects", task: "tasks", tour: "tasks"} as const)[this.flow.flow]);
      }
    });
    // Another tab took the walk over: one spotlight at a time. Or the tab
    // whose save this walk waits for has an outcome.
    window.addEventListener("storage", event => {
      if (event.key === START_KEY || event.key?.startsWith(START_CHECK_PREFIX)) this.navigation.returnChanged();
      else if (event.key === RESUME_KEY) this.dropTakenWalk();
      else if (event.key === SAVE_KEY) this.checkForeignSave();
    });
    setAPIWriteHook((method, path, send) => this.followWrite(method, path, send));
    // Leaving with a save still out: its answer will never arrive here, so
    // whoever goes on with the walk (this tab after a reload too) learns its
    // result is unknown, and retries it under the same operation.
    window.addEventListener("pagehide", () => {
      const save = this.walkSave;
      if (!save) return;
      if (this.ownsMark(save)) writeStorage(() => localStorage, SAVE_KEY, JSON.stringify({tab: save.tab, dialog: save.dialog, op: save.op, outcome: "unknown"}));
      this.channel?.postMessage({type: "saved", tab: save.tab, outcome: "unknown"});
    });
    // The walk's step opens a form only through its own target: a click on
    // it arms that dialog; any other click (the walk away, nothing masked)
    // is the page's ordinary use.
    document.addEventListener("click", event => {
      const target = event.target as Element | null;
      this.opening = "";
      if (!target?.closest || !this.walkActive() || !this.spot?.hits(target)) return;
      const opener = target.closest<HTMLElement>("[data-dialog],[data-edit-workspace]");
      const id = !opener ? "" : opener.dataset.dialog ? `${opener.dataset.dialog}-dialog` : "workspace-dialog";
      if (WALK_DIALOGS[this.flow!.flow]?.includes(id)) this.opening = id;
    }, true);
    // And before a walk's submit goes out, check that this tab still holds
    // the walk; a takeover whose storage event has not arrived yet stops it
    // (and ends the form, so a second click or Enter has nothing to send).
    // Also a form the walk opened that is still up after the walk was hidden.
    // Any other form is the page's own: it goes out as it is, without an
    // operation id, also when this check is what lets the walk go.
    document.addEventListener("submit", event => {
      const form = event.target instanceof HTMLFormElement ? event.target : null;
      const walked = form ? [...this.walkDialogs.keys()].find(id => form.closest(`dialog#${CSS.escape(id)}`)) || "" : "";
      if (form) this.markOperation(form, walked);
      if (!walked) {
        if (this.walkActive()) this.dropTakenWalk();
        return;
      }
      if (this.dropTakenWalk()) {
        event.preventDefault();
        event.stopImmediatePropagation();
      } else if (this.foreign && this.foreign.state !== "unknown" && this.foreign.state !== "gone") {
        // Another tab's save is still out (the walk hidden here, its form
        // up): nothing goes out twice. The walk comes back and says so.
        // With its result unknown, a retry goes out under its operation.
        event.preventDefault();
        event.stopImmediatePropagation();
        if (this.flow?.paused) {
          this.flow.paused = false;
          this.saveFlow();
          this.navigation.returnChanged();
        }
        this.scheduleSync();
      }
    }, true);
    if (tab.existed && !tab.reload && this.channel) this.checkTab();
    if (this.flow) this.watch();
    else if (!this.parked) this.adoptClosedTab();
  }

  // The walk now belongs to another tab (the resume mark names it): let go,
  // and end the forms it opened here; forms opened afterwards are the
  // page's own again.
  private dropTakenWalk(): boolean {
    if (!this.flow || this.flow.offer) return false;
    const mark = savedResume();
    if (!mark || mark.tab === this.tab) return false;
    this.flow = null;
    this.released = true;
    writeStorage(() => sessionStorage, FLOW_KEY, "");
    const save = this.walkSave;
    if (save) {
      // A save already out: its answer decides what the bar says
      // (settleSave). The other tab's walk waits for it meanwhile.
      save.taken = true;
      this.takenNote = "pending";
    }
    for (const [id, token] of this.walkDialogs) {
      const dialog = document.getElementById(id);
      if (!(dialog instanceof HTMLDialogElement) || !dialog.open) continue;
      if (save && !save.orphan && save.dialog === id && save.token === token) {
        // The form that sent it stays busy until the answer.
        // Said in the form itself: the page behind it waits to re-render.
        const note = document.createElement("p");
        note.className = "onboarding-taken-note";
        note.dataset.onboardingTaken = "";
        note.setAttribute("role", "status");
        note.textContent = t("barTakenPending");
        dialog.querySelector("form .dialog-actions")?.before(note);
      } else {
        dialog.close();
        this.takenNote = "closed";
      }
    }
    this.unwatch();
    this.navigation.returnChanged();
    return true;
  }

  // Taking the guide up here (Resume guide, Return to setup, the palette,
  // or using a dialog that opened by itself): a borrowed id becomes this
  // tab's own first.
  private claimTab(): void {
    this.takenNote = "";
    this.released = false;
    if (!this.borrowed) return;
    this.borrowed = false;
    this.tabNonce = "";
    this.tab = newTab();
  }

  // The owner used the dialog that opened here by itself (changed step,
  // typed, chose a walk): it is now in hand here, as if opened on purpose.
  // A late "the guide is mine" no longer closes it, and with an id of its
  // own a late "this id is mine" no longer resets a copy.
  private takeUp(): void {
    if (!this.dialog?.open || this.dismissed) return;
    const auto = !this.asked || this.borrowed;
    this.claimTab();
    this.asked = this.manual = true;
    this.elsewhere = false;
    if (auto) this.saveResume();
  }

  // A write goes out. A save of a form the walk's step opened here is
  // followed until its answer: in flight it is shared (SAVE_KEY) so a tab
  // taking the walk over waits for it; the answer then says what happened.
  // A late answer never takes the walk back, and never closes a later use
  // of the form (the page re-renders its dialogs once one closes, so its
  // own handling of a late answer only meets the old, detached form).
  private followWrite<T>(method: string, path: string, send: () => Promise<T>): Promise<T> {
    const dialog = saveDialog(method, path);
    const token = this.walkDialogs.get(dialog);
    const form = token ? query<HTMLFormElement>(`#${dialog} form[data-submitting="true"]`) : null;
    if (!form || !token || !this.flow || this.flow.offer) return send();
    const op = form.querySelector<HTMLInputElement>(`input[name="${OPERATION_FIELD}"]`)?.value || "";
    const save: WalkSave = {dialog, tab: this.tab, op, token, form, taken: false, orphan: false};
    this.walkSave = save;
    writeStorage(() => localStorage, SAVE_KEY, JSON.stringify({tab: this.tab, dialog, op}));
    return send().then(value => {
      if (dialog === "task-dialog") noteStart(value, op);
      this.settleSave(save, 200);
      return value;
    }, async (error: unknown) => {
      const failure = error as {status?: number; code?: string; body?: {kind?: string; object_id?: string}} | null;
      // Made by this save, but what came after did not finish (500
      // onboarding_create_incomplete naming the Task): whether its first
      // Turn started is unknown, so it keeps the way back by this operation.
      // A conflict names the operation's original object, which may be long
      // gone: nothing was made, nothing is kept.
      if (dialog === "task-dialog" && failure?.code === "onboarding_create_incomplete" && failure.body?.kind === "task") {
        noteStart({task: {id: failure.body.object_id}, start_state: "start_unknown"}, op);
      }
      // A conflict: this content was refused. Whether the operation's
      // earlier save went through decides the next attempt: its object
      // still there (or not known to be gone) keeps the operation, so the
      // first content finds it again; gone (or never made) frees the form
      // for a new create.
      const kept = failure?.code === "onboarding_operation_conflict" && await conflictKept(failure.body?.kind, failure.body?.object_id);
      this.settleSave(save, Number(failure?.status) || 0, failure?.code, kept);
      throw error;
    });
  }

  // The SAVE_KEY mark is this save's (not yet replaced by another tab's).
  private ownsMark(save: WalkSave): boolean {
    const mark = savedSave();
    return Boolean(mark && mark.tab === save.tab && mark.dialog === save.dialog && mark.op === save.op);
  }

  private settleSave(save: WalkSave, status: number, code = "", kept = false): void {
    // Taken over without this tab hearing of it yet: let go now, keeping
    // the busy form for its answer like a takeover heard in time.
    if (!save.taken && this.walkSave === save) this.dropTakenWalk();
    if (this.walkSave === save) this.walkSave = null;
    const conflict = code === "onboarding_operation_conflict";
    const outcome: SaveOutcome = conflict && kept && save.op ? "kept" : saveOutcome(status, code);
    const ours = this.ownsMark(save);
    // The opening that sent it is still up (its close marks it orphan).
    const same = !save.orphan;
    if (!save.taken) {
      if (outcome === "kept") {
        // Said in the form as it is: this change was refused, the earlier
        // save stands, and the next save still goes out under its operation.
        if (ours || !savedSave()) writeStorage(() => localStorage, SAVE_KEY, JSON.stringify({tab: save.tab, dialog: save.dialog, op: save.op, outcome}));
        if (same) noteForm(save.form, "formKept");
        return;
      }
      if (outcome !== "unknown") {
        if (ours) writeStorage(() => localStorage, SAVE_KEY, "");
        // A conflict whose earlier object is gone: the next save is new.
        if (conflict && same) noteForm(save.form, "formFresh");
        else if (same) save.form.querySelector(FORM_NOTE_SELECTOR)?.remove();
        return;
      }
      // Not known whether it saved: kept, so the next attempt at this form
      // reuses its operation, and the walk holds until a fresh read.
      if (ours || !savedSave()) writeStorage(() => localStorage, SAVE_KEY, JSON.stringify({tab: save.tab, dialog: save.dialog, op: save.op, outcome}));
      // The form still up says so, and sending it again reuses the
      // operation; once it closes the walk holds on "Read again".
      if (same && save.op) noteForm(save.form, "formRetry");
      else if (this.flow) {
        this.checkForeignSave();
        this.confirmSave(save.dialog);
      }
      return;
    }
    // The walk went on in another tab, which waits for this outcome.
    if (ours) writeStorage(() => localStorage, SAVE_KEY, JSON.stringify({tab: save.tab, dialog: save.dialog, op: save.op, outcome}));
    this.channel?.postMessage({type: "saved", tab: save.tab, outcome});
    document.querySelectorAll("[data-onboarding-taken]").forEach(note => note.remove());
    // A form that did not save is not left to be sent again from here.
    if (outcome !== "ok" && same) document.querySelector<HTMLDialogElement>(`#${save.dialog}[open]`)?.close();
    this.takenNote = outcome;
    this.navigation.returnChanged();
  }

  // The operation id a walk form's create sends: the one of a save of that
  // form whose outcome is not known for sure, else a new one. Ordinary
  // forms and edits send none.
  private markOperation(form: HTMLFormElement, dialog: string): void {
    let input = form.querySelector<HTMLInputElement>(`input[name="${OPERATION_FIELD}"]`);
    const editing = [...form.querySelectorAll<HTMLInputElement>('input[name$="edit_id"]')].some(field => field.value);
    if (!dialog || editing) {
      input?.remove();
      return;
    }
    if (!input) {
      input = document.createElement("input");
      input.type = "hidden";
      input.name = OPERATION_FIELD;
      form.prepend(input);
    }
    input.value = this.pendingOperation(dialog) || newOperation();
  }

  private pendingOperation(dialog: string): string {
    const save = this.walkSave;
    if (save?.dialog === dialog && save.op) return save.op;
    const mark = savedSave();
    return mark?.dialog === dialog && mark.op && mark.outcome !== "ok" && mark.outcome !== "failed" ? mark.op : "";
  }

  // The walk taken up here meets a save another tab sent and has no answer
  // for (or the outcome it wrote): hold until it is known and read back.
  // A mark of this tab's own that no save here follows was left by this
  // tab before a reload: the page that waited for it is gone.
  private checkForeignSave(): void {
    const mark = savedSave();
    const save = this.walkSave;
    const live = Boolean(mark && save && mark.tab === save.tab && mark.op === save.op && mark.dialog === save.dialog);
    if (!mark || mark.outcome === "retry" || live || !this.flow || this.flow.offer) {
      if (this.foreign && this.foreign.state !== "checking" && (!mark || mark.tab !== this.foreign.tab || mark.outcome === "retry")) {
        // Cleared without an outcome reaching here: read what is there.
        this.foreign = null;
        if (this.flow) this.confirmSave("foreign");
      }
      return;
    }
    // This tab's own unknown save with its form still up here: the form
    // says so (noteForm) and may be sent again under the same operation.
    if (mark.tab === this.tab && this.walkDialogs.has(mark.dialog)) return;
    const outcome = mark.outcome || (mark.tab === this.tab ? "unknown" : undefined);
    if (outcome) {
      this.settleForeign(mark.tab, outcome);
      return;
    }
    if (this.foreign?.tab === mark.tab) return;
    this.foreign = {tab: mark.tab, state: "asking"};
    this.askForeign();
  }

  // Asks whether the tab that sent the save is still waiting for it, and
  // again every few seconds while it says so: a tab that went away without
  // a word (closed, crashed) then counts as gone, and its save as unknown.
  // This only tells whether the tab is still there, never what was saved.
  private askForeign(): void {
    const foreign = this.foreign;
    if (!foreign) return;
    foreign.state = "asking";
    this.channel?.postMessage({type: "save?", tab: foreign.tab});
    window.setTimeout(() => {
      if (this.foreign !== foreign || foreign.state !== "asking") return;
      foreign.state = "gone";
      this.scheduleSync();
    }, OWNER_WAIT_MS);
    this.scheduleSync();
  }

  private settleForeign(tab: string, outcome: SaveOutcome): void {
    if (this.foreign && this.foreign.tab !== tab) return;
    if (outcome === "unknown") {
      this.foreign = {tab, state: "unknown"};
      this.scheduleSync();
      return;
    }
    // Saved or refused for sure: a fresh read says where the walk stands.
    this.foreign = null;
    this.forgetSave(tab);
    if (this.flow) this.confirmSave("foreign");
  }

  private forgetSave(tab: string): void {
    if (savedSave()?.tab === tab) writeStorage(() => localStorage, SAVE_KEY, "");
  }

  // Read again found nothing (yet): the walk goes on, and the next attempt
  // at that form reuses the operation, so a save still on its way and the
  // new one make one object between them.
  private retrySave(tab: string): void {
    const mark = savedSave();
    if (!mark || mark.tab !== tab) return;
    writeStorage(() => localStorage, SAVE_KEY, mark.op ? JSON.stringify({tab: this.tab, dialog: mark.dialog, op: mark.op, outcome: "retry"}) : "");
  }

  // "Read again" on a save whose result is unknown: read what the server
  // has, and ask once more whether its tab still waits. With no tab on it
  // any more, the walk follows what is there.
  private recheckForeign(): void {
    const foreign = this.foreign;
    if (!foreign) return;
    foreign.state = "checking";
    this.channel?.postMessage({type: "save?", tab: foreign.tab});
    const wait = new Promise(resolve => window.setTimeout(resolve, OWNER_WAIT_MS));
    void Promise.all([this.refresh(false, true).catch(() => undefined), wait]).then(() => {
      if (this.foreign !== foreign || foreign.state !== "checking") return;
      if (this.loadFailed) {
        foreign.state = "unknown";
      } else {
        this.foreign = null;
        this.retrySave(foreign.tab);
      }
      this.scheduleSync();
    });
    this.scheduleSync();
  }

  // Asks whether a live tab has this tab's id (a reload in place never
  // asks). No answer within the wait does not prove this tab owns the walk
  // (the original may just be busy): the walk comes back as an offer on the
  // bar, like a closed tab's, and nothing runs, dims or submits until the
  // owner resumes it. A late answer still makes this tab a copy.
  private checkTab(): void {
    this.tabNonce = Math.random().toString(36).slice(2, 12);
    // Nothing shows on its own meanwhile, the guide dialog included: a copy
    // of a tab that has it open must not open a second one.
    this.tabCheck = true;
    this.borrowed = true;
    this.channel!.postMessage({type: "tab?", tab: this.tab, nonce: this.tabNonce});
    window.setTimeout(() => {
      if (!this.tabCheck) return;
      this.tabCheck = false;
      if (this.flow && !this.flow.offer) {
        this.flow.offer = this.flow.paused = true;
        // No dialog came along: its steps start over, as for a closed tab.
        this.flow.seen = this.flow.seen.filter(key => !/^(proj|ws|task)-/.test(key) || key === "task-new");
        writeStorage(() => sessionStorage, FLOW_KEY, JSON.stringify(this.flow));
      }
      if (this.flow || this.parked) this.offered = true;
      this.saveResume();
      this.navigation.returnChanged();
      this.render();
      this.scheduleSync();
    }, OWNER_WAIT_MS);
  }

  // The original answered: this tab is a copy. It becomes a new tab of its
  // own, with no spotlight, bar or parking from the original, which keeps
  // its walk. Also when the answer comes late and the copy already shows it.
  // Then it asks, like any new tab, whether a live tab owns the guide: the
  // original usually does, and the copy stays an ordinary visit with no
  // guide of its own. A guide the owner opened here meanwhile stays open
  // and now belongs to this tab.
  private becomeCopy(): void {
    this.tabNonce = "";
    this.borrowed = false;
    this.tabCheck = false;
    this.tab = newTab();
    this.flow = null;
    writeStorage(() => sessionStorage, FLOW_KEY, "");
    this.unwatch();
    this.parked = this.parkedDone = false;
    writeStorage(() => sessionStorage, PARKED_KEY, "");
    this.offered = false;
    const kept = this.asked && Boolean(this.dialog?.open);
    if (!kept) this.manual = this.confirming = false;
    // Ask before the shell re-renders (returnChanged mounts and renders the
    // guide): the wait must already hold the dialog back.
    if (kept) this.saveResume();
    else this.adoptClosedTab();
    this.navigation.returnChanged();
    this.render();
  }

  // A fresh tab (nothing of its own in this tab) first asks whether a live
  // tab has the guide in hand: then it stays an ordinary visit (elsewhere).
  // Otherwise progress a closed tab left behind is offered on the bar, and
  // with none the guide shows as the server says.
  private adoptClosedTab(): void {
    const saved = savedResume();
    const mark = saved && saved.tab !== this.tab ? saved : null;
    if (!mark && !this.channel) return;
    const take = () => {
      if (!this.offerPending) return;
      this.offerPending = false;
      // The mark as it is now: a finish in another tab (or a tab that took
      // the guide over) changed or cleared it during the wait.
      const now = savedResume();
      if (!mark || this.dismissed || !now || now.tab !== mark.tab) {
        this.render();
        return;
      }
      this.offered = true;
      this.parked = true;
      this.parkedDone = false;
      this.step = mark.step;
      writeStorage(() => sessionStorage, PARKED_KEY, `open:${mark.step}`);
      if (mark.flow) {
        // No dialog survives a closed tab: the steps inside one start over,
        // as when it closes (trackDialogs).
        const seen = mark.seen.filter(key => !/^(proj|ws|task)-/.test(key) || key === "task-new");
        this.flow = {flow: mark.flow, paused: true, offer: true, seen, ...(mark.replay ? {replay: true} : {})};
        writeStorage(() => sessionStorage, FLOW_KEY, JSON.stringify(this.flow));
        this.watch();
      }
      this.navigation.returnChanged();
      this.render();
    };
    this.offerPending = true;
    if (!this.channel) {
      take();
      return;
    }
    this.channel.postMessage({type: "owner?", tab: this.tab});
    window.setTimeout(take, OWNER_WAIT_MS);
  }

  private ownerMessage(data: {type?: string; tab?: string; nonce?: string; outcome?: string}): void {
    if (data.type === "save?") {
      if (this.walkSave && this.walkSave.tab === data.tab) this.channel?.postMessage({type: "save!", tab: data.tab});
    } else if (data.type === "save!") {
      const foreign = this.foreign;
      if (foreign && foreign.tab === data.tab && (foreign.state === "asking" || foreign.state === "gone" || foreign.state === "checking")) {
        foreign.state = "waiting";
        window.setTimeout(() => { if (this.foreign === foreign && foreign.state === "waiting") this.askForeign(); }, FOREIGN_ASK_MS);
        this.scheduleSync();
      }
    } else if (data.type === "saved") {
      const outcome = data.outcome as SaveOutcome;
      if (data.tab && this.foreign?.tab === data.tab && ["ok", "failed", "unknown"].includes(outcome)) this.settleForeign(data.tab, outcome);
    } else if (data.type === "tab?") {
      // A tab opened as a copy of this one asks: this one is live.
      if (data.tab === this.tab && data.nonce !== this.tabNonce) this.channel?.postMessage({type: "tab!", tab: data.tab, nonce: data.nonce});
    } else if (data.type === "tab!") {
      if (data.nonce && data.nonce === this.tabNonce && data.tab === this.tab) this.becomeCopy();
    } else if (data.type === "owner?") {
      // The guide open, walking or hidden for now here: say so, the new tab
      // stays an ordinary visit. A closed tab's progress only offered on the
      // bar here is not in hand: the new tab gets the same offer.
      if (!this.dismissed && !this.offered && (this.parked || this.flow || this.dialog?.open)) {
        this.channel?.postMessage({type: "owner", tab: data.tab});
      }
    } else if (data.type === "owner" && data.tab === this.tab && (this.offerPending || this.offered || this.autoShown())) {
      // A live tab owns the guide: nothing of it here, not even the dialog
      // the server would show a fresh visitor. Also when the answer comes
      // late and this tab already put the closed tab's progress on its bar.
      this.elsewhere = true;
      // The dialog the server shows a fresh visitor, opened here after the
      // wait and not used since: it goes, the live tab has the guide.
      if (this.autoShown()) this.manual = this.confirming = false;
      if (this.offered) {
        this.offered = false;
        this.flow = null;
        writeStorage(() => sessionStorage, FLOW_KEY, "");
        this.unwatch();
        this.parked = this.parkedDone = false;
        writeStorage(() => sessionStorage, PARKED_KEY, "");
        this.navigation.returnChanged();
      }
      this.offerPending = false;
      this.render();
    }
  }

  // The guide dialog shows by itself here, untouched: not opened on purpose,
  // no walk started or hidden from it.
  private autoShown(): boolean {
    return Boolean(this.dialog?.open) && !this.asked && !this.flow && !this.parked;
  }

  // Resume guide on the bar of a tab that took over a closed tab's progress:
  // check the server first, then go straight to the walk's page, or to the
  // guide step that comes next when that walk is already done.
  private async continueOffer(): Promise<void> {
    const flow = this.flow;
    if (!flow) return;
    this.claimTab();
    this.offered = false;
    flow.offer = false;
    flow.paused = false;
    this.saveFlow(true);
    await this.refresh();
    if (this.flow !== flow || this.dismissed) return;
    const first = this.firstTask();
    if (this.flowDone(flow.flow) || (flow.flow === "tour" && !first)) {
      this.open(true);
      return;
    }
    if (flow.flow === "tour" && first) this.navigation.openTask(first.id);
    else this.navigation.open(({pet: "pet-settings", project: "projects", task: "tasks", tour: "tasks"} as const)[flow.flow]);
    this.navigation.returnChanged();
    this.scheduleSync();
  }

  // Keeps what a new tab needs to resume, while this tab has an unfinished
  // guide in hand. An offer not yet taken up leaves the closed tab's mark.
  private saveResume(): void {
    if (this.tabCheck || this.dismissed || this.parkedDone || this.view?.onboarding_dismissed_at || this.flow?.offer || this.offerPending) return;
    if (!this.parked && !this.flow && !this.dialog?.open && !this.manual) return;
    writeStorage(() => localStorage, RESUME_KEY, JSON.stringify({flow: this.flow?.flow || "", seen: this.flow?.seen || [], step: Math.max(0, this.step), tab: this.tab,
      ...(this.flow?.replay ? {replay: true} : {})}));
  }

  private clearResume(): void {
    writeStorage(() => localStorage, RESUME_KEY, "");
  }

  /** True while the owner left the guide for another page and can come back. */
  get showReturn(): boolean {
    return this.parked || Boolean(startView());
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
    // Before the bar goes, or before it first comes (the conversation grows
    // or shrinks when the dialog closes): whether the reader was at the
    // newest message, and of which Task.
    this.listPinned = this.barTaskID && conversationAtEnd() ? this.barTaskID : "";
    this.claimTab();
    this.manual = this.asked = true;
    this.offered = false;
    const returning = this.parked;
    this.returnUnverified = fromBar && returning && !this.parkedDone && !this.view;
    if (returning) {
      // Back from a walk: the step that walk belongs to, or the next one
      // once it is done.
      const flow = this.flow?.flow;
      // The pet walk's own result (the wake on the settings page, or the
      // read) decides, as it decides the bar's "create the first task".
      this.petReturn = flow === "pet";
      const next = flow === "pet" ? (this.flowDone("pet") ? 2 : 1)
        : flow === "project" ? 2
        : flow === "task" ? 2
        : flow === "tour" || this.barPage === "task-first" ? 3 : -1;
      if (next >= 0) this.step = this.stepAllowed(next) ? next : this.stepAllowed(2) ? 2 : this.step;
    }
    this.setFlow(null);
    // Show the dialog first: a failing page re-render behind it must not keep
    // the owner from getting back into the guide.
    this.parked = this.parkedDone = false;
    writeStorage(() => sessionStorage, PARKED_KEY, "");
    this.render();
    this.saveResume();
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
    this.clearResume();
    this.offerPending = this.offered = this.elsewhere = this.asked = this.released = false;
    this.takenNote = "";
    this.loadFailed = this.manual = this.suppressed = this.dismissed = this.confirming = false;
    this.proxyOpen = null;
    this.network = "idle";
    this.networkSeq++;
    this.loadSeq++;
    this.setFlow(null);
    this.setParked(false);
    this.parkedDone = false;
    this.step = -1;
    this.sourceKey = "";
    this.feedback = this.notice = this.copied = this.barMarkup = this.barView = this.barTaskID = this.checkedTaskID = this.barPlace = "";
    this.pending = this.proxyEnabled = this.proxyURL = null;
    this.barPage = "other";
    this.health = createModelHealthState();
  }

  /** fresh starts a new read even while one is under way (which may predate a save). */
  refresh(recheck = false, fresh = false): Promise<void> {
    if (this.load && !fresh && (!recheck || this.loadRefresh)) return this.load;
    if (fresh) recheck ||= Boolean(this.load && this.loadRefresh);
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
      // A finished guide leaves nothing for a new tab to resume.
      if (view.onboarding_dismissed_at && !this.parkedDone) this.clearResume();
      if (view.onboarding_dismissed_at && ((this.view && !this.view.onboarding_dismissed_at) || (this.parked && !this.parkedDone) || this.returnUnverified)) {
        this.dismissed = true;
        if (this.returnUnverified) this.manual = this.confirming = false;
        if (!this.manual) {
          this.setFlow(null);
          this.setParked(false);
        }
      }
      this.view = view;
      this.loadFailed = this.returnUnverified = false;
      // Any read that answers after a failed confirmation was made after
      // the save: it confirms it.
      if (this.savingFailed) {
        this.saving = "";
        this.savingFailed = false;
      }
      if (view.onboarding_dismissed_at) this.suppressed = true;
      const ready = this.readySources();
      this.sourceKey = (ready.some(item => item.key === this.sourceKey) ? this.sourceKey : "") || view.recommended?.key || ready[0]?.key || "";
      if (this.step < 0) this.step = this.firstOpenStep();
      if (!this.stepAllowed(this.step)) this.step = this.firstOpenStep();
      if (this.petReturn && view.pet?.activated) {
        this.petReturn = false;
        if (this.step === 1 && this.stepAllowed(2)) this.step = 2;
      }
    }).catch(() => {
      if (generation === this.generation && seq === this.loadSeq) this.loadFailed = true;
    }).finally(() => {
      if (generation === this.generation && this.load === load) {
        this.load = null;
        this.render();
        this.barChanged();
        this.scheduleSync();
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

  // The step-one choice when the pet can use it, else the server's pick.
  private petSource(): OnboardingSource | undefined {
    const sources = this.petSources();
    for (const key of [this.sourceKey, this.view?.recommended_pet?.key || ""]) {
      const match = sources.find(item => item.key === key);
      if (match) return match;
    }
    return sources[0];
  }

  // The owner's first Task: the guide's own template Task from older
  // versions, or the first one made on the Tasks page. The server never
  // counts the pet's Task, system or channel Tasks.
  private firstTask(): {id: string; title: string; status: string; workspaceID: string} | null {
    const view = this.view;
    const id = view?.task_id || view?.first_task_id || "";
    return id ? {id, title: view?.first_task_title || id, status: view?.first_task_status || view?.task_status || "",
      workspaceID: view?.first_task_workspace_id || view?.task_workspace_id || ""} : null;
  }

  // A WSL/SSH workspace runs the CLI on its own host, so a source ready
  // there is enough to continue even when the AHA host has none.
  private workspaceReady(): boolean {
    return Object.values(this.view?.workspace_sources || {}).some(keys => keys.length > 0);
  }

  /** Workspaces of the owner's projects where a ready source can run. */
  private usableWorkspaces(): OnboardingView["workspaces"] {
    const sources = this.view?.workspace_sources || {};
    return (this.view?.workspaces || []).filter(item => (sources[item.id] || []).length > 0);
  }

  // The workspace to preselect: the newest usable one, which is the one the
  // project walk just set up.
  private preferredWorkspace(): OnboardingView["workspaces"][number] | undefined {
    return [...this.usableWorkspaces()].sort((a, b) => String(b.created_at || "").localeCompare(String(a.created_at || "")))[0];
  }

  // A WSL/SSH workspace the owner set up that no source runs in yet only
  // because it was never detected or its detection failed: the guide sends
  // them to detect or fix that one rather than to add another.
  private workspaceToCheck(): (OnboardingView["workspaces"][number] & {check: "unprobed" | "failed"}) | undefined {
    if (this.usableWorkspaces().length) return undefined;
    const checks = this.view?.workspace_checks || {};
    const found = [...(this.view?.workspaces || [])].sort((a, b) => String(b.created_at || "").localeCompare(String(a.created_at || "")))
      .find(item => checks[item.id]);
    return found ? {...found, check: checks[found.id]!} : undefined;
  }

  private projectName(id: string): string {
    return this.view?.projects?.find(item => item.id === id)?.name || id;
  }

  private firstOpenStep(): number {
    const view = this.view!;
    if (!this.readySources().length && !this.workspaceReady() && !this.petSources().length) return 0;
    if (!view.pet?.activated) return 1;
    if (!this.firstTask()) return 2;
    return 3;
  }

  // Step four needs the first ordinary Task: no way around it, from the
  // progress bar, Next, a restored parking or a return from a walk.
  private stepAllowed(step: number): boolean {
    if (step === 3) return Boolean(this.firstTask());
    return step === 0 || Boolean(this.source(this.sourceKey)) || this.workspaceReady() || this.petSources().length > 0;
  }

  private setParked(value: boolean): void {
    const changed = this.parked !== value;
    this.parked = value;
    if (value) this.parkedDone = Boolean(this.dismissed || this.view?.onboarding_dismissed_at);
    writeStorage(() => sessionStorage, PARKED_KEY, value ? `${this.parkedDone ? "done" : "open"}:${Math.max(0, this.step)}` : "");
    if (value) this.saveResume();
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
    // The bar is (back) above the Task and the conversation lost height: one
    // that was at its newest message stays there, on the same Task only (a
    // destination opens a page of its own). A reader further up keeps the
    // position as it is.
    if (!destination && this.listPinned && this.listPinned === this.barTaskID) keepConversationAtEnd();
    this.listPinned = "";
    if (destination) this.navigation.open(destination);
  }

  private ensureStyles(): boolean {
    if (this.styles === "none") {
      // Fetch onboarding.css on first use; a failed load still shows the
      // guide rather than hiding it.
      this.styles = "loading";
      const settle = () => { this.styles = "ready"; this.render(); this.scheduleSync(); };
      this.navigation.loadStyles().then(settle, settle);
    }
    return this.styles === "ready";
  }

  /* Walks under the spotlight -------------------------------------------- */

  private setFlow(flow: Flow | null, replay = false): void {
    if (flow) this.claimTab();
    this.flow = flow ? {flow, paused: false, seen: [], ...(replay ? {replay: true} : {})} : null;
    // Starting a walk is taking the guide up here.
    this.saveFlow(Boolean(flow));
    if (flow) this.watch();
    else this.unwatch();
  }

  // claim: the owner took the walk up here on purpose (started it, resumed
  // it). Otherwise a walk another tab has taken over meanwhile (the resume
  // mark names that tab) is not written back over it: this tab lets go.
  private saveFlow(claim = false): void {
    if (!claim && this.dropTakenWalk()) return;
    writeStorage(() => sessionStorage, FLOW_KEY, this.flow ? JSON.stringify(this.flow) : "");
    this.saveResume();
  }

  // One observer and one set of listeners for the whole page, connected
  // only while a walk is under way.
  private watch(): void {
    if (!this.observer) {
      this.observer = new MutationObserver(records => {
        if (records.every(record => (record.target as Element).closest?.("[data-ob-spot]"))) return;
        this.scheduleSync();
      });
      const schedule = () => { if (this.flow) this.scheduleSync(); };
      document.addEventListener("input", schedule, true);
      document.addEventListener("change", schedule, true);
      window.addEventListener("hashchange", schedule);
    }
    this.observer.disconnect();
    this.observer.observe(document.body, {subtree: true, childList: true, attributes: true, attributeFilter: ["open", "hidden", "class", "data-state", "disabled"]});
    this.scheduleSync();
  }

  private unwatch(): void {
    this.observer?.disconnect();
    this.spot?.hide();
    cancelAnimationFrame(this.syncFrame);
    this.syncFrame = 0;
    this.openDialogs.clear();
    this.walkDialogs.clear();
    this.opening = "";
  }

  private scheduleSync(): void {
    if (this.syncFrame || !this.flow) return;
    this.syncFrame = requestAnimationFrame(() => {
      this.syncFrame = 0;
      this.sync();
    });
  }

  private spotlight(): Spotlight {
    return this.spot ??= new Spotlight({
      hide: t("spotHide"), region: t("spotRegion"),
      progress: (n, total) => t("spotProgress", {n, total}),
    }, action => this.spotAction(action));
  }

  // Works out where the walk stands from the page and the real state, then
  // shows that step, or nothing.
  private sync(): void {
    const flow = this.flow;
    if (!flow) return;
    this.trackDialogs();
    if (!this.foreign && this.walkActive()) this.checkForeignSave();
    if (this.detecting && !query<HTMLButtonElement>(`[data-detect="${CSS.escape(this.detecting)}"]`)?.disabled) {
      // Finished (the page re-rendered it enabled, or left it): read again,
      // holding the step meanwhile like a closed save dialog.
      this.detecting = "";
      this.confirmSave("detect");
    }
    const guideOpen = Boolean(this.dialog?.open);
    const step = !this.parked || flow.paused || guideOpen || this.tabCheck || this.dismissed && !this.parkedDone ? null : this.flowStep(flow);
    if (!step) {
      this.spot?.hide();
    } else if (this.ensureStyles()) {
      this.spotlight().show(step);
    }
    // A walk that just finished changes what the bar says.
    const place = this.flowPlace();
    if (place !== this.barPlace) {
      this.barPlace = place;
      this.navigation.returnChanged();
      // Done by the page's own result (the pet woke, a workspace was
      // saved): confirm it with a fresh read.
      if (place.endsWith(":done")) {
        void this.refresh();
        // Finished from what is really there: an unsettled create of this
        // walk has nothing left to retry.
        const mark = savedSave();
        if (mark && (mark.outcome === "retry" || mark.outcome === "unknown") && !this.walkSave) writeStorage(() => localStorage, SAVE_KEY, "");
      }
    }
  }

  // A modal dialog that closed may have saved something: read again, and
  // forget the information steps seen inside it.
  private trackDialogs(): void {
    const open = new Set([...document.querySelectorAll<HTMLDialogElement>("dialog[open]")].map(dialog => dialog.id).filter(Boolean));
    let closed = "";
    for (const id of this.openDialogs) {
      if (!open.has(id)) {
        closed ||= id;
        const prefix = DIALOG_PREFIX[id];
        if (prefix && this.flow) this.flow.seen = this.flow.seen.filter(key => !key.startsWith(prefix) || key === "task-new");
      }
    }
    for (const id of open) {
      if (!this.openDialogs.has(id) && id === this.opening) this.recordWalkDialog(id);
      // Only the walk under way preselects: once hidden (or not yet taken
      // up in a new tab) the form keeps its own default and the owner's pick.
      if (!this.openDialogs.has(id) && id === "task-dialog" && this.flow?.flow === "task" && this.walkActive()) this.preselectWorkspace();
    }
    this.openDialogs = open;
    if (closed) {
      this.saveFlow();
      const walked = this.walkActive() && WALK_DIALOGS[this.flow!.flow]?.includes(closed);
      if (!walked) {
        void this.refresh();
        return;
      }
      // Hold the step until a read made after the dialog closed says what
      // it saved; an older read still under way could predate the save.
      this.confirmSave(closed);
    }
  }

  // This opening of the dialog belongs to the walk until the dialog closes.
  private recordWalkDialog(id: string): void {
    const dialog = document.getElementById(id);
    if (!dialog) return;
    this.opening = "";
    const token = ++this.walkOpenings;
    this.walkDialogs.set(id, token);
    const form = dialog.querySelector("form");
    form?.querySelector(FORM_NOTE_SELECTOR)?.remove();
    if (form && this.pendingOperation(id) && ![...form.querySelectorAll<HTMLInputElement>('input[name$="edit_id"]')].some(field => field.value)) {
      noteForm(form, savedSave()?.outcome === "kept" && savedSave()?.dialog === id && !this.walkSave ? "formKept" : "formRetry");
    }
    dialog.addEventListener("close", () => {
      if (this.walkDialogs.get(id) === token) this.walkDialogs.delete(id);
      form?.querySelector(FORM_NOTE_SELECTOR)?.remove();
      const save = this.walkSave;
      // That opening ended before its save's answer: the answer no longer
      // closes or annotates the dialog.
      if (save && save.token === token) save.orphan = true;
    }, {once: true});
  }

  // Holds the walk on "Checking what you saved" until a read made now
  // answers. A failed read keeps the hold and offers to read again: the
  // save happened, so the step before it (New project, Add workspace) must
  // not come back and invite a second one.
  private confirmSave(kind: string): void {
    this.saving = kind;
    this.savingFailed = false;
    const settle = () => {
      if (this.saving !== kind) return;
      if (this.loadFailed) this.savingFailed = true;
      else this.saving = "";
      this.scheduleSync();
    };
    void this.refresh(false, true).then(settle, settle);
  }

  /** The walk is on screen: taken up, not hidden, the guide itself closed. */
  private walkActive(): boolean {
    const flow = this.flow;
    return Boolean(flow && !flow.paused && !flow.offer && this.parked && !this.tabCheck && !this.dialog?.open && !(this.dismissed && !this.parkedDone));
  }

  private spotAction(action: string): void {
    const flow = this.flow;
    if (!flow) return;
    const key = this.spot?.key.split(":")[0] || "";
    switch (action) {
      case "hide":
        // Off at once: no shade, no focus rules; the bar offers Resume.
        flow.paused = true;
        this.spot?.hide();
        this.saveFlow();
        this.navigation.returnChanged();
        return;
      case "next":
        if (key && !flow.seen.includes(key)) flow.seen.push(key);
        break;
      case "example":
        this.fillExample();
        break;
      case "tour-skip":
      case "tour-done":
        writeStorage(() => localStorage, TOUR_KEY, "1");
        flow.seen.push("tour-end");
        break;
      case "return":
        this.open(true);
        return;
      case "foreign-read":
        if (this.foreign?.state !== "checking") this.recheckForeign();
        return;
      case "recheck-save":
        // Only the read again: nothing is saved a second time.
        if (this.saving) this.confirmSave(this.saving);
        this.sync();
        return;
    }
    this.saveFlow();
    this.sync();
  }

  // The owner asked for it from the bubble: an example only fills fields,
  // it never submits the form.
  private fillExample(): void {
    const title = query<HTMLInputElement>('#task-form input[name="title"]');
    const request = query<HTMLTextAreaElement>('#task-form textarea[name="request"]');
    if (title && !title.value.trim()) {
      title.value = t("exampleTitle");
      title.dispatchEvent(new Event("input", {bubbles: true}));
    }
    if (request) {
      request.value = t("exampleRequest");
      request.dispatchEvent(new Event("input", {bubbles: true}));
      request.focus();
    }
  }

  // Preselects the workspace the project walk set up (or the newest usable
  // one) once, when Create Task opens; the owner can change it.
  private preselectWorkspace(): void {
    const workspace = this.preferredWorkspace();
    const project = query<HTMLSelectElement>("#task-project");
    if (!workspace || !project || ![...project.options].some(option => option.value === workspace.project_id)) return;
    if (project.value !== workspace.project_id) {
      project.value = workspace.project_id;
      project.dispatchEvent(new Event("change", {bubbles: true}));
    }
    const select = query<HTMLSelectElement>("#task-workspace");
    if (select && [...select.options].some(option => option.value === workspace.id) && select.value !== workspace.id) {
      select.value = workspace.id;
      select.dispatchEvent(new Event("change", {bubbles: true}));
    }
  }

  /** Whether the walk is "done", under way on its page, or waiting "away" from it. */
  private flowPlace(): string {
    const flow = this.flow;
    if (!flow) return "";
    if (this.flowDone(flow.flow)) return `${flow.flow}:done`;
    if (flow.offer) return `${flow.flow}:offer`;
    const page = {pet: "pet-settings", project: "projects", task: "tasks", tour: "task-first"}[flow.flow];
    return `${flow.flow}:${this.barPage === page ? (flow.paused ? "paused" : "active") : "away"}`;
  }

  private flowDone(flow: Flow): boolean {
    switch (flow) {
      case "pet": {
        const state = query("#pet-first-wake")?.dataset.state;
        return Boolean(this.view?.pet?.activated) || state === "done" || state === "awake";
      }
      case "project": return this.usableWorkspaces().length > 0;
      case "task": return Boolean(this.firstTask());
      // A replay ends only with its own Finish or Skip.
      case "tour": return Boolean(this.flow?.seen.includes("tour-end")) || (!this.flow?.replay && readStorage(() => localStorage, TOUR_KEY) === "1");
    }
  }

  private flowStep(flow: FlowState): SpotStep | null {
    if (this.saving) {
      // Nothing to use meanwhile: the whole page stays dimmed.
      if (this.savingFailed) {
        return {key: "saving:failed", index: 1, total: 1, title: t("spSaveCheckFailedTitle"), body: t("spSaveCheckFailed"), missing: t("spSaveCheckFailed"), targets: () => [], block: true,
          actions: [{id: "recheck-save", label: t("common.retry"), primary: true}]};
      }
      return {key: "saving", index: 1, total: 1, title: t("spSavingTitle"), body: t("spSaving"), missing: t("spSaving"), targets: () => [], block: true};
    }
    if (this.flowDone(flow.flow)) return null;
    const foreign = this.foreign;
    if (foreign) {
      // Another tab's save is out: nothing to create meanwhile. Unknown,
      // only reading again (and hiding the walk for now) is offered.
      const open = foreign.state === "asking" || foreign.state === "waiting";
      const checking = foreign.state === "checking";
      return {key: `foreign:${open ? "waiting" : foreign.state}`, index: 1, total: 1, block: true, targets: () => [],
        title: t(open ? "spForeignTitle" : foreign.tab === this.tab ? "spSaveUnknownTitle" : "spForeignUnknownTitle"),
        body: t(open ? "spForeign" : checking ? "spSaving" : foreign.tab === this.tab ? "spSaveUnknown" : "spForeignUnknown"), missing: t("spForeign"),
        actions: open || checking ? [] : [{id: "foreign-read", label: t("spForeignRead"), primary: true}]};
    }
    switch (flow.flow) {
      case "pet": return this.barPage === "pet-settings" ? this.petStep(flow) : null;
      case "project": return this.barPage === "projects" ? this.projectStep(flow) : null;
      case "task": return this.barPage === "tasks" ? this.taskStep(flow) : null;
      case "tour": return this.barPage === "task-first" ? this.tourStep(flow) : null;
    }
  }

  // Walks a list of steps in order: the first information step not yet
  // seen, or the first action step whose result is not there yet.
  private pick(flow: FlowState, steps: WalkStep[]): SpotStep | null {
    const total = steps.length;
    for (const [index, step] of steps.entries()) {
      if (step.done ? step.done() : flow.seen.includes(step.id)) continue;
      if (step.skip?.()) continue;
      const next: SpotAction[] = step.done ? [] : [{id: "next", label: t("spotNext"), primary: true}];
      return {
        key: `${step.id}:${step.variant || ""}`, index: index + 1, total, title: t(step.title), body: step.body ?? t(step.title.replace(/Title$/, "")),
        targets: step.targets, allow: step.allow, missing: step.missing, status: step.status?.(),
        actions: [...(step.actions || []), ...next],
      };
    }
    return null;
  }

  private petStep(flow: FlowState): SpotStep | null {
    const section = () => query("#pet-first-wake");
    const missing = t("spPetMissing");
    return this.pick(flow, [
      {id: "pet-look", title: "spPetLookTitle", missing, targets: () => all("#pet-settings-host #pet-character-options").map(item => item.closest("section") || item)},
      {id: "pet-id", title: "spPetIdTitle", missing, targets: () => all("#pet-first-identity:not([hidden])")},
      {id: "pet-model", title: "spPetModelTitle", missing, targets: () => all("#pet-settings-host #pet-model-source-host")},
      {id: "pet-enable", title: "spPetEnableTitle", missing, targets: () => all("#pet-settings-host #pet-enabled").map(item => item.closest("label") || item),
        done: () => Boolean(query<HTMLInputElement>("#pet-settings-host #pet-enabled")?.checked) || section()?.dataset.state === "busy"},
      {id: "pet-wake", title: "spPetWakeTitle", missing, targets: () => all("#pet-first-wake-button:not([hidden])", "#pet-first-wake-status"),
        done: () => this.flowDone("pet"), status: () => section()?.dataset.state === "failed" ? t("spPetWakeFailed") : "",
        variant: section()?.dataset.state === "failed" ? "failed" : ""},
    ]);
  }

  private projectStep(flow: FlowState): SpotStep | null {
    const check = this.workspaceToCheck();
    if (check) {
      // A workspace is there but unconfirmed: into its project, then its
      // Refresh status. The read after the detection decides.
      const detail = Boolean(query(`[data-detect="${CSS.escape(check.id)}"]`));
      const editing = Boolean(query("#workspace-dialog[open]"));
      const missing = t("spProjMissing");
      return this.pick(flow, [
        {id: "proj-enter", title: "spProjEnterTitle", body: t("spProjEnter", {project: this.projectName(check.project_id)}), variant: check.project_id, missing,
          targets: () => all(`.project-row[data-project="${CSS.escape(check.project_id)}"]`), done: () => detail || editing},
        // Edit, chosen from the check step: the whole form takes input until
        // it is saved or closed; the read after it brings the check back.
        {id: "ws-edit", title: "spWsEditTitle", missing, targets: () => all("#workspace-dialog[open] #workspace-form"), done: () => !editing},
        {id: "ws-detect", title: "spWsDetectTitle", variant: `${check.id}:${check.check}`, missing,
          // Refresh status, and Edit to fix what a failed check reported.
          targets: () => all(`[data-detect="${CSS.escape(check.id)}"]`, `[data-edit-workspace="${CSS.escape(check.id)}"]`),
          done: () => this.flowDone("project")},
      ]);
    }
    const projects = this.view?.projects || [];
    const pending = projects.find(item => item.workspace_count === 0) || projects[0];
    const projectDialog = Boolean(query("#project-dialog[open]"));
    const workspaceDialog = Boolean(query("#workspace-dialog[open]"));
    const detail = Boolean(query("#back-projects"));
    const missing = t("spProjMissing");
    const noProject = () => projects.length === 0;
    return this.pick(flow, [
      {id: "proj-new", title: "spProjNewTitle", missing, targets: () => all('[data-dialog="project"]'), done: () => !noProject() || projectDialog},
      {id: "proj-name", title: "spProjNameTitle", missing, targets: () => all("#project-dialog[open] #project-name").map(item => item.closest("label") || item), skip: () => !noProject()},
      {id: "proj-type", title: "spProjTypeTitle", missing, targets: () => all("#project-dialog[open] #project-type").map(item => item.closest("label") || item), skip: () => !noProject()},
      {id: "proj-create", title: "spProjCreateTitle", missing, targets: () => all("#project-dialog[open] .dialog-actions .primary"), done: () => !noProject()},
      {id: "proj-enter", title: "spProjEnterTitle", body: t("spProjEnter", {project: pending?.name || ""}), variant: pending?.id, missing,
        targets: () => pending ? all(`.project-row[data-project="${CSS.escape(pending.id)}"]`) : [], done: () => detail || workspaceDialog},
      {id: "ws-add", title: "spWsAddTitle", body: this.view?.workspaces?.length ? `${t("spWsAdd")} ${t("needUsable")}` : t("spWsAdd"), missing,
        targets: () => all('[data-dialog="workspace"]'), done: () => workspaceDialog},
      {id: "ws-where", title: "spWsWhereTitle", missing, targets: () => all("#workspace-dialog[open] #ws-locality").map(item => item.closest(".two") || item)},
      {id: "ws-path", title: "spWsPathTitle", missing,
        targets: () => [...all("#workspace-dialog[open] #ws-root-path").map(item => item.closest("label") || item), ...all("#workspace-dialog[open] .wsl-fields", "#workspace-dialog[open] .ssh-fields")]},
      {id: "ws-save", title: "spWsSaveTitle", missing, targets: () => all("#workspace-dialog[open] .dialog-actions .primary"), done: () => this.flowDone("project")},
    ]);
  }

  private taskStep(flow: FlowState): SpotStep | null {
    if (!this.usableWorkspaces().length) {
      return {key: "task-not-ready", index: 1, total: 1, title: t("step3"), body: t("spTaskNotReady"), missing: t("spTaskNotReady"),
        targets: () => [], actions: [{id: "return", label: t("onboarding.return"), primary: true}]};
    }
    const dialog = Boolean(query("#task-dialog[open]"));
    const missing = t("spTaskMissing");
    return this.pick(flow, [
      {id: "task-new", title: "spTaskNewTitle", missing, targets: () => all('[data-dialog="task"]'), done: () => dialog},
      {id: "task-where", title: "spTaskWhereTitle", missing, targets: () => all("#task-dialog[open] #task-project").map(item => item.closest(".two") || item)},
      {id: "task-runtime", title: "spTaskRuntimeTitle", missing, targets: () => all("#task-dialog[open] .agent-config-execution")},
      {id: "task-content", title: "spTaskContentTitle", missing, actions: [{id: "example", label: t("spTaskExample")}],
        targets: () => all('#task-dialog[open] input[name="title"]', '#task-dialog[open] textarea[name="request"]').map(item => item.closest("label") || item)},
      // The create buttons, and what the page puts up beside them on the
      // way: the channel handoff panel (pick a group, an unknown result,
      // open the original Task) and a create error. Each is a hole while it
      // is there and visible (the spotlight drops hidden ones); the rest of
      // the form stays covered.
      {id: "task-create", title: "spTaskCreateTitle", missing, targets: () => all("#task-dialog[open] .dialog-actions", "#task-dialog[open] #task-channel-handoff", "#task-dialog[open] [data-form-error]"), done: () => this.flowDone("task")},
    ]);
  }

  private tourStep(flow: FlowState): SpotStep | null {
    const missing = t("spTourMissing");
    const skip: SpotAction = {id: "tour-skip", label: t("spTourSkip")};
    const step = this.pick(flow, [
      {id: "tour-chat", title: "spTourChatTitle", missing, targets: () => all(".task-screen .conversation-stream"), actions: [skip]},
      {id: "tour-composer", title: "spTourComposerTitle", missing, targets: () => all(".task-screen #message-form"), actions: [skip]},
      {id: "tour-status", title: "spTourStatusTitle", missing, targets: () => all(".task-screen .task-title-block"), actions: [skip]},
      // The last two areas are the buttons in the Task's title bar, never
      // the side panel they open: that panel stays in the page while closed,
      // moved off to the right inside the Task grid, and lighting it would
      // scroll the grid sideways over the conversation (task-1119). An open
      // panel is the owner's own choice and stays as it is.
      {id: "tour-panel", title: "spTourPanelTitle", missing, actions: [skip],
        targets: () => all(".task-screen .task-tool-actions .workspace-viewer-entry", '.task-screen .task-tool-actions [data-task-tool="context"]', '.task-screen .task-tool-actions [data-task-tool="memory"]')},
      {id: "tour-extend", title: "spTourExtendTitle", missing, actions: [skip],
        targets: () => all(...["channel", "hardware", "mail", "browser"].map(tool => `.task-screen .task-tool-actions [data-task-tool="${tool}"]`))},
    ]);
    if (!step) {
      // Past the last area: Next there finishes the tour.
      writeStorage(() => localStorage, TOUR_KEY, "1");
      if (!flow.seen.includes("tour-end")) {
        flow.seen.push("tour-end");
        this.saveFlow();
      }
      return null;
    }
    if (step.index === step.total) step.actions = [{id: "tour-done", label: t("spTourDone"), primary: true}];
    return step;
  }

  /**
   * The bar at the top of the page while the guide is hidden, with what to do
   * on the page the owner is on. The shell calls it on every render.
   */
  bar(view: string, taskID?: string): string {
    const first = this.firstTask();
    const moved = view !== this.barView || (taskID || "") !== this.barTaskID;
    this.barView = view;
    this.barTaskID = taskID || "";
    this.barPage = this.pageFor(view, this.barTaskID);
    // A Task opened while the guide is in progress may be the first one, made
    // on the Tasks page since the last read: read again once per Task (after
    // any read already under way, which may predate the Task).
    if (taskID && !first && this.view && !this.load && !this.dismissed && taskID !== this.checkedTaskID) {
      this.checkedTaskID = taskID;
      void this.refresh();
    } else if (moved && this.flow && this.view && !this.load) {
      // A walk checks the real state again on every page it reaches.
      void this.refresh();
    }
    // The first Task reached on this tab's unfinished guide's task walk (it
    // made it) gets its tour. Any other way there (the Tasks list with the
    // guide only hidden, a finished guide) tours it from the guide's Open.
    if (this.barPage === "task-first" && this.parked && !this.parkedDone && !this.dismissed && !this.released && this.flow?.flow === "task"
      && readStorage(() => localStorage, TOUR_KEY) !== "1") this.setFlow("tour");
    this.barMarkup = this.barHTML();
    if (this.barMarkup) this.ensureStyles();
    if (this.flow) this.scheduleSync();
    return this.barMarkup;
  }

  private pageFor(view: string, taskID: string): BarPage {
    if (taskID) return taskID === this.firstTask()?.id ? "task-first" : "other";
    return view === "models" || view === "projects" || view === "tasks" || view === "pet-settings" ? view : "other";
  }

  // After a read: the open Task may only now be known as the first one.
  private barChanged(): void {
    const page = this.pageFor(this.barView, this.barTaskID);
    if (page !== this.barPage) {
      this.barPage = page;
      if (page === "task-first" && this.parked && !this.parkedDone && !this.dismissed && !this.released && this.flow?.flow === "task"
        && readStorage(() => localStorage, TOUR_KEY) !== "1") this.setFlow("tour");
    }
    if (this.barHTML() !== this.barMarkup) this.navigation.returnChanged();
  }

  // The way back for a guide Task not known to have started: its words and
  // actions lead the bar, on the Tasks pages whatever the guide's own state,
  // until the server says it started.
  private startParts(): [string, string] | null {
    const start = startView();
    if (!start) return null;
    const checking = this.startChecking === start.task;
    const hint = checking ? t("startChecking") : start.failed ? t("startCheckFailed")
      : t({preparing: "startPreparing", start_failed: "startFailed"}[start.state] || "startUnknown");
    const open = this.barTaskID === start.task ? "" : `<button type="button" data-onboarding-bar="start-open">${escapeHTML(t("startOpen"))}</button>`;
    return [`<span data-onboarding-start="${escapeHTML(start.state)}">${escapeHTML(hint)}${start.message ? ` ${escapeHTML(start.message)}` : ""}</span>`,
      `${open}<button type="button" class="primary" data-onboarding-bar="start-check"${checking ? " disabled" : ""}>${escapeHTML(t("startCheck"))}</button>`];
  }

  // Asks the server by the Task's operation: it starts or resumes the one
  // first message once the workspace is ready, and answers the state.
  // "Checking" is this page's alone: a page closed before its answer
  // leaves the way back ready to check again (its record, still out, only
  // keeps older failures from showing).
  //
  // Tabs may check the same way back at once (also in the same instant),
  // and answers come back in any order, also at the same moment. Each
  // check writes only its own record (START_CHECK_PREFIX + its id): out
  // when sent, then its answer, a start or a failure; startView merges
  // them, so no tab overwrites another's answer from what it read before.
  // A start also clears the mark (for this way back only: never a newer
  // one); a record written after that belongs to no way back, so a failure
  // answered at that moment never brings it back. Only a final state the
  // protocol names (START_FINAL) ends it. 404: the operation or the Task is
  // gone, nothing is left to start.
  private async checkStart(start: StartMark): Promise<void> {
    const done = () => {
      this.startChecking = "";
      this.navigation.returnChanged();
    };
    const current = () => {
      const mark = savedStart();
      return mark?.task === start.task && mark.op === start.op ? mark : null;
    };
    if (!current()) {
      this.navigation.returnChanged();
      return;
    }
    const key = START_CHECK_PREFIX + newOperation();
    const at = Date.now();
    const note = (fields: Partial<StartCheck>) => writeStorage(() => localStorage, key, JSON.stringify({task: start.task, op: start.op, at, ...fields}));
    note({});
    this.startChecking = start.task;
    this.navigation.returnChanged();
    try {
      const answer = await api.request<{start_state?: string; start_error?: string}>(`/api/v1/tasks/${encodeURIComponent(start.task)}/onboarding-start`, {
        method: "POST", body: JSON.stringify({[OPERATION_FIELD]: start.op}),
      });
      const state = typeof answer?.start_state === "string" ? answer.start_state : "";
      if (START_STATES.includes(state)) {
        note({state, message: answer.start_error || "", done: Date.now()});
        done();
        return;
      }
      // A 200 page, a 204, JSON without start_state: nothing says it
      // started, so it keeps the way back, as a check that did not get through.
      if (!START_FINAL.includes(state)) {
        note({failed: true});
        done();
        return;
      }
      note({final: true});
      const mine = Boolean(current());
      if (mine) writeStorage(() => localStorage, START_KEY, "");
      pruneStartChecks();
      done();
      if (mine) this.navigation.openTask(start.task);
    } catch (error) {
      if (Number((error as {status?: number} | null)?.status) !== 404) note({failed: true});
      else if (current()) {
        writeStorage(() => localStorage, START_KEY, "");
        pruneStartChecks();
      }
      done();
    }
  }

  private barHTML(): string {
    const start = this.startParts();
    const startBar = () => start ? `<div class="onboarding-return-bar" role="region" aria-label="${t("bar")}" data-onboarding-page="start">
      <p class="onboarding-bar-hint">${start[0]}</p><span class="onboarding-bar-actions">${start[1]}</span></div>` : "";
    if (!this.parked || this.tabCheck) return startBar();
    // A bar parked in an unfinished guide waits for the first read (or its
    // failure): another tab may have finished the guide in the meantime.
    const confirmed = this.parkedDone || this.loadFailed || Boolean(this.view && !this.view.onboarding_dismissed_at);
    if (!confirmed) return startBar();
    const page = this.barPage;
    const step = Math.max(0, this.step);
    const button = (action: string, label: string) => `<button type="button" data-onboarding-bar="${action}">${escapeHTML(label)}</button>`;
    let kind: string = page;
    let hint = "";
    let actions = "";
    let back = t("onboarding.return");
    const place = this.flowPlace();
    if (this.takenNote && !this.flow) {
      kind = "taken";
      hint = t({closed: "barTaken", pending: "barTakenPending", ok: "barTakenSaved", failed: "barTakenFailed", unknown: "barTakenUnknown", kept: "barTakenKept"}[this.takenNote]);
    } else if (this.flow && place) {
      const [flow, where] = place.split(":") as [Flow, string];
      kind = `${flow}-${where}`;
      const workspace = this.preferredWorkspace();
      if (where === "done") {
        hint = flow === "pet" ? t("barPetDone") : flow === "project" ? t("barProjectDone", {project: this.projectName(workspace?.project_id || ""), workspace: workspace?.name || ""})
          : flow === "task" ? t("barTaskSeen") : t(this.parkedDone ? "barTourReplayDone" : "barTourDone");
        if (flow === "pet") back = t("barPetReturn");
      } else if (where === "offer") {
        hint = t("barOffer", {where: t({pet: "offerPet", project: "offerProject", task: "offerTask", tour: "offerTour"}[flow])});
        actions = `<button type="button" class="primary" data-onboarding-bar="continue">${escapeHTML(t("barResume"))}</button>`;
      } else if (where === "away") {
        hint = t({pet: "barPetAway", project: "barProjectAway", task: "barTaskAway", tour: this.flow.replay ? "barTourReplay" : "barTourFlow"}[flow]);
        actions = button("goto", t({pet: "barGoPet", project: "barGoProjects", task: "barGoTaskPage", tour: "openTask"}[flow]));
      } else {
        hint = `${t({pet: "barPetFlow", project: "barProjectFlow", task: "barTaskFlow", tour: this.flow.replay ? "barTourReplay" : "barTourFlow"}[flow])}${where === "paused" ? ` ${t("barPaused")}` : ""}`;
        if (where === "paused") actions = button("resume", t("barResume"));
      }
    } else {
      // The Projects and Tasks pages get their how-to once the guide reached
      // step 3; before that the bar just says where the guide stands.
      kind = page === "models" || page === "task-first" || (step >= 2 && (page === "projects" || page === "tasks")) ? page : "parked";
      hint = {models: t("barModels"), projects: t("barProjects"), tasks: t("barTasks"), "task-first": t("barTaskSeen")}[kind as string]
        ?? t("barParked", {n: step + 1, step: t("step" + (step + 1))});
      if (kind === "projects") actions = button("tasks", t("barGoTasks"));
    }
    return `<div class="onboarding-return-bar" role="region" aria-label="${t("bar")}" data-onboarding-page="${kind}">
      <p class="onboarding-bar-hint">${start ? `${start[0]} ` : ""}${escapeHTML(hint)}</p>
      <span class="onboarding-bar-actions">${start?.[1] || ""}${actions}<button type="button" class="${kind.endsWith("-offer") || start ? "" : "primary"}" data-onboarding-return>${escapeHTML(back)}</button></span>
    </div>`;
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
    // Using the dialog in any way takes it up here, before the click acts.
    dialog.addEventListener("click", event => {
      if ((event.target as Element).closest("button,a[href],input,select,textarea,summary,label")) this.takeUp();
    }, true);
    dialog.addEventListener("input", () => this.takeUp(), true);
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
      if (field.name === "proxy_url") this.proxyURL = field.value;
    });
    dialog.addEventListener("change", event => {
      const field = event.target as HTMLInputElement;
      if (field.name === "source") this.sourceKey = field.value;
      else if (field.name === "proxy_enabled") this.proxyEnabled = field.checked;
      else return;
      this.feedback = "";
      this.render();
    });
    dialog.addEventListener("submit", event => {
      event.preventDefault();
      const form = event.target as HTMLFormElement;
      if (form.id === "onboarding-proxy-form") void this.saveProxy();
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
      const flow = button.dataset.onboardingFlow as Flow | undefined;
      if (flow) {
        if (flow === "pet") this.rememberPetSource();
        this.setFlow(flow);
      }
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
        // Opening the first Task from the guide (step 3 or the summary)
        // always takes its tour from the first area: also with the guide
        // finished, the tour seen or skipped, or that Task already open here
        // (it is then not opened again). A tour already seen runs as a
        // replay, past the seen mark. The guide keeps its return bar; the
        // mark, the guide's state and the Task are left alone.
        const first = this.firstTask();
        if (first) {
          this.setFlow("tour", readStorage(() => localStorage, TOUR_KEY) === "1");
          const here = this.barPage === "task-first" && this.barTaskID === first.id;
          this.park(here ? undefined : "tasks");
          if (!here) this.navigation.openTask(first.id);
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
    // The step the owner is on now is the one to come back to; a tab that
    // lost the guide to another does not write over that tab's.
    const mark = savedResume();
    if (!mark || mark.tab === this.tab) this.saveResume();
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

  // The pet settings page starts from the step-one source when the pet can
  // use it (and keeps a working choice it already has).
  private rememberPetSource(): void {
    const source = this.petSource();
    writeStorage(() => sessionStorage, PET_SOURCE_KEY, source ? JSON.stringify({
      model_source: source.model_source, model_id: source.model_id || "", wire_model: source.wire_model || "",
      codex_account_id: source.codex_account_id || "", claude_account_id: source.claude_account_id || "",
      agy_account_id: source.agy_account_id || "",
    }) : "");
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
        this.clearResume();
        this.manual = this.confirming = false;
        this.suppressed = this.dismissed = true;
        this.setParked(false);
      }
      after?.();
      if (operation !== "recheck") this.channel?.postMessage(operation);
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
    return t("onboarding.loadFailed");
  }

  private render(): void {
    const view = this.view;
    const visible = !this.parked && !this.offerPending && !this.tabCheck && (this.manual || (Boolean(this.host) && !this.suppressed && !this.elsewhere && Boolean(view?.show_automatically)));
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
    const status = this.feedback || (this.pending === "recheck" ? t("rechecking") : this.notice);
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
    // The pet is optional; the first ordinary Task is not.
    const skip = this.step === 1 && !done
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

  // Step two only points at the real pet settings page, where the owner
  // picks, enables and wakes the pet under the spotlight. An awake pet is
  // summed up here instead, with no second wake button.
  private pet(view: OnboardingView): string {
    const pet = view.pet || {enabled: false, model_configured: false, model_available: false, activated: false};
    const disabled = this.pending ? "disabled" : "";
    // A Codex host login is ready for tasks, but the pet needs a managed
    // Codex account: say so instead of offering a choice that must fail.
    const codexOnly = this.readySources().some(item => item.pet_reason === "pet_needs_codex_account") &&
      !this.petSources().some(item => item.backend === "codex");
    const hints = `${this.petSources().length ? "" : `<p class="onboarding-empty" id="onboarding-pet-empty">${t("petNoSource")}</p>`}
      ${codexOnly ? `<p class="field-help" id="onboarding-pet-codex-hint">${t("petNeedsCodexAccount")} <button type="button" data-onboarding-go="models">${t("openModels")}</button></p>` : ""}`;
    if (pet.activated) {
      const rows = [
        [t("petNameLabel"), escapeHTML(pet.name || t("petUnnamed"))],
        [t("petModelLabel"), escapeHTML(pet.model_label || t("petModelNone"))],
        [t("petStatusLabel"), t(pet.enabled ? "petOn" : "petOff")],
      ];
      return `<h3 tabindex="-1">${t("step2")}</h3>
        <p class="onboarding-done" id="onboarding-pet-ready">${t("petAwake")}</p>
        <dl class="onboarding-summary" id="onboarding-pet-summary">${rows.map(([label, value]) => `<div><dt>${label}</dt><dd>${value}</dd></div>`).join("")}</dl>
        <div class="onboarding-actions"><button type="button" id="onboarding-pet-settings" data-onboarding-go="pet-settings" ${disabled}>${t("petSettings")}</button></div>`;
    }
    return `<h3 tabindex="-1">${t("step2")}</h3>
      <p>${t("petIntro")}</p>
      <p class="field-help">${t("petGoIntro")}</p>
      ${hints}
      <div class="onboarding-actions"><button type="button" class="primary" id="onboarding-pet-go" data-onboarding-go="pet-settings" data-onboarding-flow="pet" ${disabled}>${t("petGo")}</button></div>`;
  }

  // Step three shows where things really stand and offers the one thing to
  // do next. Creating the first Task stays disabled, with the reason, until
  // a project has a usable workspace.
  private task(view: OnboardingView): string {
    const first = this.firstTask();
    const projects = view.projects || [];
    const usable = this.preferredWorkspace();
    const disabled = this.pending ? "disabled" : "";
    let body: string;
    if (first) {
      body = `<p class="onboarding-done" id="onboarding-task-created">${escapeHTML(t("taskCreated", {title: first.title}))}</p>
        <div class="onboarding-actions"><button type="button" class="primary" id="onboarding-open-task" data-onboarding-action="open-task" ${disabled}>${t("openTask")}</button></div>`;
    } else if (usable) {
      body = `<p class="field-help good" id="onboarding-workspace-ready">${escapeHTML(t("readyLine", {project: this.projectName(usable.project_id), workspace: usable.name || usable.root_path}))}</p>
        <p class="field-help">${t("taskHint")}</p>
        <div class="onboarding-actions"><button type="button" class="primary" id="onboarding-tasks" data-onboarding-go="tasks" data-onboarding-flow="task" ${disabled}>${t("goTasks")}</button></div>`;
    } else {
      const pending = projects.find(item => item.workspace_count === 0) || projects[0];
      const check = this.workspaceToCheck();
      const reason = check ? t("needCheck", {workspace: check.name || check.root_path, why: t(check.check === "unprobed" ? "checkUnprobed" : "checkFailed")})
        : !projects.length ? t("needProject") : view.workspaces?.length ? t("needUsable") : t("needWorkspace", {project: pending?.name || ""});
      body = `<p class="field-help" id="onboarding-workspace-empty"${check ? ` data-workspace-check="${escapeHTML(check.check)}"` : ""}>${escapeHTML(reason)}</p>
        <div class="onboarding-actions"><button type="button" class="primary" id="onboarding-projects" data-onboarding-go="projects" data-onboarding-flow="project" ${disabled}>${t(check ? "goCheckWorkspace" : projects.length ? "goAddWorkspace" : "goNewProject")}</button>
          <button type="button" id="onboarding-tasks" disabled aria-describedby="onboarding-tasks-reason">${t("goTasks")}</button></div>
        <p class="field-help" id="onboarding-tasks-reason">${t("taskDisabledReason")}</p>`;
    }
    return `<h3 tabindex="-1">${t("step3")}</h3>
      <p>${t("step3Intro")}</p>
      ${body}`;
  }

  private done(view: OnboardingView): string {
    const source = this.source(this.sourceKey);
    const pet = view.pet;
    const first = this.firstTask();
    const workspace = view.workspaces.find(item => item.id === first?.workspaceID);
    const link = (id: string, action: string, label: string) => ` <button type="button" class="link-button" id="${id}" data-onboarding-action="${action}">${label}</button>`;
    const petLine = pet?.activated ? [pet.name || t("petReady", {name: ""}), pet.model_label || "", t(pet.enabled ? "petOn" : "petOff")].filter(Boolean).join(" · ") : "";
    const rows = [
      [t("summaryModel"), escapeHTML(source ? this.sourceLabel(source) : t("summaryNone"))],
      [t("summaryPet"), pet?.activated ? escapeHTML(petLine) + (pet.task_id ? link("onboarding-say-hello", "say-hello", t("sayHello")) : "") : t("summaryPetNone")],
      [t("summaryProject"), workspace ? escapeHTML(`${this.projectName(workspace.project_id)} · ${workspace.name || workspace.root_path}`) : t("summaryNone")],
      [t("summaryTask"), first ? escapeHTML([first.title, this.navigation.statusLabel(first.status)].filter(Boolean).join(" · ")) + link("onboarding-summary-task", "open-task", t("open")) : t("summaryNone")],
    ];
    const cards: [OnboardingDestination, string][] = [["channels", "channels"], ["browser", "browser"], ["hardware", "hardware"], ["mail", "mail"], ["knowledge", "knowledge"], ["sync", "sync"]];
    return `<h3 tabindex="-1">${t("step4")}</h3>
      <dl class="onboarding-summary" aria-label="${t("summary")}">${rows.map(([label, value]) => `<div><dt>${label}</dt><dd>${value}</dd></div>`).join("")}</dl>
      <h4>${t("explore")}</h4>
      <ul class="onboarding-cards">${cards.map(([destination, key]) => `<li><button type="button" data-onboarding-go="${destination}">${t(key)}</button></li>`).join("")}</ul>`;
  }
}
