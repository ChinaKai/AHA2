# Web 0.5.701 验收记录

基线 `8fb8ac70`。编号按报告页面。所有场景使用临时数据库、临时 Git 仓库或浏览器模拟接口。表中“待”表示尚未验证。浏览器脚本省略 `web/tests/` 和 `.browser.mjs`，命令与结果见文末。

|编号|验收动作|实现与验证、剩余缺口|
|---|---|---|
|01|创建短表单、名称焦点|保留短表单，名称聚焦，创建按钮说明下一步。task_panels|
|02|创建后直达项目、零工作区|创建后进入项目并选中新增项目，零工作区显示添加入口。task_panels|
|03|普通目录不显示分支，空态可操作|普通目录隐藏默认分支，空态打开工作区表单。task_panels|
|04|选择本机目录、连接说明随方式变化|相同本机根目录只列一次。重开目录选择器回到根列表，保留已填路径，关闭前的旧响应不再生效。首个工作区没有候选时可粘贴路径。task_panels|
|05|连接检测与同步绑定分别呈现|同步单列，明确检测按钮及进行中反馈，沿用检测与信任确认。task_panels、DetectWorkspace|
|06|就绪工作区带入项目和工作区，任务数跳转|普通项目的就绪工作区带入项目和工作区。系统托管、渠道宿主、归档和只读镜像不提供无效入口。task_panels、pet_model_source|
|07|空项目无全局隐藏提示，可创建首项|按项目、设备、文本统计状态，使用对应项目预选。TaskSearchBeyondFirstPage|
|08|加载更多只取当前条件，显示匹配总数|服务端筛选后分页并显示匹配总数，超过 200 条的刷新分次续读。静默刷新保留翻页文字，主动翻页才显示加载状态。TaskSearchBeyondFirstPage、task_list_live_refresh|
|09|区分启动与草稿，保留关键配置|标题回车和无参数 requestSubmit 默认创建并启动。仅显式保存才建草稿。渠道接续保留立即启动校验。task_panels、onboarding_task_create_targets、task_channel_handoff|
|10|草稿只有启动前摘要，能编辑启动|草稿摘要显示目标、工作区、模型、权限，提供编辑配置和启动。task_panels|
|11|返回列表无过期提示，标明侧栏范围|等项目内容和计数就绪，再用连续帧核对当前便签宽度。保留搜索、筛选和任务带的固定范围说明。task_panels、completed_task、task_detail_band|
|12|一次成功与等待输入含义分明|本轮结论与等待输入分开，带有效决策时列表、详情与任务带同步，延迟返回的快照不覆盖详情。task_memory、task_card_mobile、task_detail_band、task_readonly_filter|
|13|保留命令，详情直接完成|等待输入时提供标记完成按钮，确认后复用 /complete。completed_task|
|14|完成态只提示一次，能读历史|合并为一处只读提示与重开入口。completed_task|
|15|确认重开，不启动新轮|确认框明确发送才启动，取消无写入。completed_task|
|16|旧目标与待办不复活|按生命周期边界保留历史，所有入口统一等待输入。MemoryBoundary、task_memory|
|17|精确编号能定位状态隐藏项|精确编号含 task-1 短写，隐藏项显示来源及只读标识。completed_task、TaskSearchBeyondFirstPage、task_list_live_refresh|
|18|返回保留搜索、筛选，手动显示全部状态|返回后保留筛选，卡片只显示一次完成状态。completed_task、task_card_mobile|
|19|完成后重进六面板、筛选与工作区|独立绑定工具栏，重建输入区不重绑工具。completed_task、task_readonly_filter|
|20|刷新或直开也能读，评审有证据|仅同项目评审事实提供跳转，结论附版本，未证实或版本不符均提示。task_review_decision、completed_task|
|21|空目录提示与路径、刷新|普通目录仅显示文件入口，空目录提示带刷新。workspace_viewer|
|22|有文件的工作区，首次终端动作明确|区分新建与展开，可切回源码。workspace_viewer|
|23|渠道无默认选择，接管明确来源|选择为空，按钮禁用。选已有绑定才显示接管来源及后续收信影响。task_channel_multi_group、task_channel_panel|
|24|区分私聊、群聊、主动发送与错误|区分可收信、凭来信回复与群聊主动发信。已绑定私聊不报未绑定。按原有飞书月限记录提示额度，未承诺备用投递成功。MultiGroup、FeishuWebhook、task_channel_permissions|
|25|设备输入目标与聊天区分|硬件发送改为发到设备，旁列目标和协议，切换清除旧设备输入。hardware_adb_panel、hardware_panel_layout|
|26|区分邮箱未配置与未绑定|未配置与未绑定分别提示，未绑定时须主动选账号。只读镜像不能新建、绑定或解绑，普通任务仍逐封审批。mail_resources、view_links|
|27|浏览器候选、共享范围、登录复用|完整配置名、候选和共享状态、登录与 Cookie 复用说明。browser_task_panel|
|28|短轮询、长等、窗口用量与最长等待|MCP 与 HTTP 默认 1 秒。普通示例按限定审批改为 1 秒，协作示例仍 20 秒。活动及累计用量展开显示最长工具等待。AgentAPIReference、InboxWait、GenerationCounts、TaskUsage、task_round_activity|
|29|核对记忆来源和时间|保留字段写入时间与来源，用同一投影筛选工作台当前项。MemoryHandoff、task_memory|
|30|生命周期重复目标折叠且时间可查|生命周期事件保留来源、原因和时间，同一目标正文折叠。task_memory_lines|
|31|知识库长路径和长标题不横溢|搜索优先显示项目名，标题和路径可换行。knowledge_vault 长中文及长路径测至 390px|
|32|工作台与记忆只将明确有效的决策列入等你|工作台与单任务同用 TaskMemory.Project，按 400 条批量读取，去重并保留各来源完整映射，空时间戳逐条处理。PetDeskIgnoresOldOwnerLineAfterPartialWrite、CurrentTaskStateCardsEmptyLegacyGoalTime、PetCodeReviewLinksBySourceGroupsOldestFirst、pet_desk|
|33|从任务数或工作区名进入对应位置|活动任务入口显示仅执行中，单独统计 active，不纳入草稿或等待输入，空结果可清除。项目名称在窄屏占一整行，工作区名称仍可定位对应行。task_panels、task_band_drafts|
|34|硬件切换保留位置、焦点并支持搜索|按名称或协议筛选，重绘恢复滚动和原搜索选区，主动切设备或移走焦点后不抢回。忽略旧轮询。hardware_adb_panel、hardware_panel_layout|
|35|USB ADB、SSH、串口、断开历史|切换菜单提示协议及最近状态，USB ADB 独立标记，断开且有输出标明历史。hardware_adb_panel、hardware_copy|
|36|区分子模块指针与源码，分支尾部可见|独立统计指针与文件，保留分支后缀。WorkspaceViewerGitlinkChanges、workspace_viewer|
|37|保留指针差异，跳转子仓比较提交|保留指针差异。子仓状态和提交比较首读都失败时仍能重试，切仓后丢弃旧结果。workspace_viewer、WorkspaceViewerGitlinkChanges|
|38|快速找文件、跳行、高亮、预览和产物筛选|快速打开支持 Ctrl+P、跳行与词法着色，预览去远程图，只有产物时说明如何恢复。workspace_viewer|
|39|仅新终端选择根或子仓|新终端区分根和子仓，启动路径 LTR，长路径显示尾部。WorkspaceTerminalNativeChild、WorkspaceTerminalSSHChildBoundary、workspace_viewer|
|40|长路径、当前输入分屏、历史范围|分屏标记输入目标，方向与路径末尾独立处理。workspace_viewer|
|41|差异序号和恢复视区|放大提供名称和按下状态，Ctrl+P 先恢复，焦点在正文时 Esc 可恢复。workspace_viewer|
|42|区分历史和基线比较|历史提交与当前比较有独立标识，基线含 & 和单引号只转义一次。workspace_viewer|
|43|各仓独立基线，未比较有提示|各仓分别保留基线，未与分支比较时提示。workspace_viewer|
|44|恢复仓库标签及滚动，失效可重试|普通切仓恢复标签与滚动。比较失败时不自动打开无关旧标签，重试按当前仓库生效。workspace_viewer|

## 实跑记录

构建临时目录 `/srv/build/users/kaikai/tmp-for-build/task-1255.ELEcqmO1`，复用主仓 agent-cache。每阶段执行以下命令，PATTERN 和 NAME 取该阶段记录中的值。除单列的复现和失败外，退出码均为 0。

```bash
go vet -p 8 ./internal/app ./internal/store ./internal/httpapi
go test -p 8 -parallel 8 ./internal/app ./internal/store ./internal/httpapi -run "$PATTERN"
npm run build --prefix web
(cd web && node --test --test-concurrency=8 tests/*.test.mjs)
node "web/tests/$NAME.browser.mjs"
```

### 1 任务查看、列表与收件箱

- PATTERN 为 `LiveInbox|InboxWait|LiveCollaboration|AgentCore|ListPagination|TaskSearch|TaskFacet|TaskAttention|TaskCompleted|CompletedTask|TaskList|ListTasks`。
- 浏览器覆盖 completed_task、task_list_live_refresh、task_detail_band、task_conversation_thinking_filter、task_readonly_filter。
- 基线新增用例分别在 memory 未打开和筛选总数缺失处退出 1。首轮浏览器夹具缺 channel-routes、测试中途重建资源和导航没指定列表导致失败，补齐响应和导航，串行构建再验证。保留所有原断言。
- MCP 与 HTTP 都进入 WaitAgentInbox。Codex 和 Claude 流式注入另有 claim/ack，Agy 等轮询后端走同一默认值。未修改流式通道、回放游标或 Turn 结束回收。空轮询实测 1.001 秒，非现场模型耗时。显式传入 20 秒仍会长等。

### 2 多仓查看器与终端

- Go 命令追加 `./internal/workspace ./internal/workspaceterminal`，PATTERN 为 `WorkspaceViewer|WorkspaceTerminal|TestTerminal|TestManager`。浏览器为 workspace_viewer。
- 旧浏览器脚本预期无文字的 36px 图标，与基线现有带标签工具条冲突。按桌面和手机现有标签、实际相邻按钮及高度重测。等待异步设置读取后校验原值。补齐 channel-routes 夹具。修正前脚本退出 1，最终六种宽度通过。
- 路径查找按现有树接口最多扫描 80 个目录，最多展示 100 条，仍可输入完整路径。语法着色只覆盖常见语言词法。子仓比较要求两个提交均可从子仓 HEAD 到达。终端记录的是启动目录，用户后续 cd 不跟踪。Linux 使用真实本机 PTY，SSH 使用隔离服务与启动命令测试，未连现场。Windows SSH 保留根目录入口。

### 3 记忆、评审和等待状态

- Go 包与第二阶段相同，PATTERN 为 `PetDesk|PetStuck|PetWorkState|TaskStall|TaskMemory|MemoryBoundary|PetReadsTask|PetPendingWork|TaskLifecycle|MemoryProjection|TaskStateCards|PetOpenTask|PetCodeReview|HandedBack|MemoryHandoff|TaskList|TaskSearch`。浏览器为 task_memory、completed_task、task_list_live_refresh、task_card_mobile、pet_desk。
- 合成任务仅写入新一轮状态后，原工作台仍把旧问题当决策，回归先红后绿。旧测试中断轮要求继续催办，与新要求冲突，改为同时断言中断可见、原文保留在待复核区、重新确认后恢复决策。正例补齐主轮来源。批量查询次数断言保留。
- 调整旧状态渲染函数断言和工作台过期的英文计数文案。浏览器实测周报与任务挤占空间，调整短屏高度。调试期间曾退出 1。旧脚本选中隐藏页签，改用当前可见列表定位，逐一检查 4 个任务页签、6 个记录分组和 7 张设置卡。阶段 3 构建隔离复跑完整 pet_desk 退出 0。

### 阶段 1 返修

- M1、M2 在无 scope 的旧响应中复测 1 个活动任务与 99 个已完成任务。追加后按可见 ID 判断有无新增，全局计数仅在口径一致时用于隐藏提示，加载中、清除、失败都走翻译。S1 静默刷新保留空态。S2 显示镜像设备和只读标识。N1 归一短编号且保留普通搜索。N2 剔除索引读取后删除的行，沿用原游标，统计到下一次更新才完全一致。
- 仅更新普通 inbox/wait 示例及短等说明。通过引擎构建的共享手册核对两个示例及游标说明。其余模板无改动。
- Go 在第一阶段包后加 `./internal/prompt`，PATTERN 为 `LiveInbox|InboxWait|LiveCollaboration|AgentCore|ListPagination|TaskSearch|TaskFacet|TaskAttention|TaskList|ListTasks|AgentAPIReference|SharedSnapshot`。另跑 `go test -p 8 -parallel 8 ./internal/prompt -run TestAgentAPIReference -count=1`。浏览器为 task_list_live_refresh 中英文、completed_task、task_detail_band。旧版缺提示先退出 1，修正后全部通过，Web 单测 887 项。

### 4 项目、工作区和任务创建

- Go 包与阶段 2 相同，PATTERN 为 `CreateTask|CreateProject|CreateWorkspace|TaskDraft|ReopenTask|CompleteTask|DetectWorkspace`。浏览器为 task_panels、completed_task、onboarding_task_create_targets、task_detail_band、task_card_mobile。基线创建后找不到项目返回按钮，退出 1。复测通过，Web 单测 887 项。
- 检测由用户点击发起，不会自动信任主机。目录选择复用已配置工作区的读取范围。草稿编辑入口打开原 Agent 配置。task_channel_handoff 曾与重建并行超时，改用隔离副本复验。

### 阶段 2 返修

- Go 命令与阶段 2 相同。workspace_viewer 用旧活动标签和延迟的状态、比较响应验证两种完成顺序。重试、切走、含特殊字符基线、正文焦点 Esc 和窄屏 Ctrl+P 均通过。六种宽度，中文和英文，Web 单测 887 项。
- 阶段 4 的 task_channel_handoff 在独立构建副本下跑完 1280px、390px 和英文场景，退出 0。

### 5 硬件、渠道、邮箱、共享、耗时和知识库

- Go 在阶段 1 包后加 `./internal/domain ./internal/channel`，PATTERN 为 `GenerationCounts|TurnGeneration|TaskUsage|MultiGroup|FeishuWebhook|ChannelOutreach|TaskChannel|HardwarePanel|MailBinding|BrowserGrant|Activity`。浏览器脚本为 hardware_adb_panel、hardware_panel_layout、task_channel_multi_group、task_channel_permissions、browser_task_panel、mail_resources、task_round_activity、knowledge_vault、hardware_copy。Web 单测 890 项。
- 先复现未选渠道时默认占用目标和硬件无搜索框。首轮退出 1，后续按当前 Turn 标识、单滚动区与新协议名称校准断言，保留原有布局、目标与审批验证。模拟请求仅在隔离夹具内处理。
- 最长等待来自工具开始、结束事件的单次时长，累计等待仍取并集。旧数据缺少单次时间时不推断，不记录工具参数。月限提示只依据本月已确认的额度信号，后续投递结果看渠道记录。未验证真实设备、真实发信或现场登录。

### 独立增量验证

- 阶段 5 后修正任务带决策标志和静默刷新。先在 3f3dd5fe 复现任务带仍显示等待输入、后台刷新改写翻页按钮，两套浏览器用例退出 1。改后 task_detail_band、task_list_live_refresh、task_card_mobile、completed_task、task_readonly_filter 均通过，含只读镜像、同状态问题变化和延迟返回。
- Go 包同阶段 2，PATTERN 为 `PetCodeReview|PetWorkState|TaskStateCards|MemoryBoundary|TaskMemory|PetDesk|TaskSearch|ListTasks|ListPagination|LiveInbox|TaskLifecycle|PetStuck`。跨批测试包含重复 ID，旧数据测试混用空时间和正常时间。Web build 和 890 项单测均通过。

### 第四轮返修 · 创建、项目筛选和工作区重试

本轮从 `c5d705f83b5f2237edd5e19569d4afc8bdf29f7e` 追加提交。构建临时目录为 `/srv/build/users/kaikai/tmp-for-build/task-1255.ZV0Z688Y`，TMPDIR 和 GOTMPDIR 均指向它。下列命令在任务 scratch 下的干净归档副本运行，使用主仓 agent-cache，限制 8 线程。独立副本之间核对了 web/build 内容，运行期间没有重建该副本。

|复核项|复现和修正|实测|
|---|---|---|
|M1 · 09、11|基线 task_panels 串行 3 次均在 restingWidth 大于 0 的断言失败，退出 1。诊断捕获同一时刻旧节点已断开，宽 0，当前节点宽 116px。项目模块和计数响应各自可能重建侧栏。改为先等项目行和最终计数，再按相邻动画帧确认节点仍连接、身份和宽度稳定。|基线诊断时项目就绪后悬停前后均为 116px。修后在新归档中普通和门控延迟加载交替串行 10 次，10 次均为 116px → 116px，退出 0。保留非零、悬停、已完成和空便签等断言。|
|S1 · 09|基线标题 Enter 和无参数 requestSubmit 均提交 manual。现在把创建并启动放在第一个提交按钮的位置，沿用原生输入和校验、提交防重及接续确认。|两种默认入口均提交 immediate。显式保存提交 manual。覆盖换行、合成输入法事件、空目标、在途再提交与接续渠道。|
|S2 · 06、33|项目的活动任务只按 active 查询和过滤。摘要和弹层选中项显示“仅执行中”，计数排除草稿与等待输入。|中英文各测活动 2、切到本机 1、改普通未完成 3，及活动 0 后清除恢复 2 条。|
|N1 · 04|同根目录去重，重新打开目录选择器复位浏览位置，阻止上次浏览的旧响应覆盖候选。|手填路径保留，选中路径后可重开；镜像、不可用目录和屏蔽项不可选。|
|N2 · 06|新建入口和点击处理共用项目可创建判断。|系统和渠道项目即使有普通就绪工作区也不显示入口。新增 390px 英文测试还检出项目名称宽度为 0，调整窄屏排列后可点击标题。|
|阶段 2 N1 · 37、44|基线在子仓状态读取和比较同时失败时找不到重试按钮，退出 1。现在错误面板独立于状态渲染，重试同时重读缺失状态，沿用切仓取消和结果归属检查。|模拟状态 503、比较 400。键盘重试后能读比较差异；切回父仓再释放延迟错误，不出现旧结果。|

```bash
npm run build --prefix web
(cd web && node --test --test-concurrency=8 tests/*.test.mjs)
for n in {1..10}; do
  AHA_TEST_DELAY_PROJECTS=$((n%2)) node web/tests/task_panels.browser.mjs || exit 1
done
```

前两项最终退出 0，单测 891 项通过。初次单测有两条断言仍要求内联的项目过滤表达式，退出 1。现同时检查共用判断、项目过滤、入口渲染和点击守卫，另有实际渲染与交互回归。按上文 node 命令执行 workspace_viewer、completed_task、onboarding_task_create_targets、task_list_live_refresh、task_card_mobile 及独立执行的 task_channel_handoff，最终各退出 0。含初次单测失败的组合脚本保留退出 1，修正后在相同构建内容的独立副本单测退出 0。只用模拟接口；输入法测试覆盖浏览器合成事件，未接入系统输入法。

### 第四轮追加 · 只读邮件和硬件搜索

基于 `36aa40c9` 的独立归档，沿用第四轮临时目录。先在旧代码上运行新增浏览器断言，两个脚本均退出 1。

- 26 邮件。只读镜像加载有效的模拟账号后，按钮仍可点击并打开写信窗口。修复后等待账号行实际显示，确认按钮禁用，普通点击和派发点击事件都打不开窗口，模拟写请求为 0。普通任务仍能打开写信窗口并提交到模拟审批队列，预览审批流程正常。
- 34 硬件。后台刷新前反向选择第 2 至 6 位，刷新后原先会变成 0 至 0。修复后正向、反向选区和中间光标均保持，主动选另一台设备或把焦点移到面板外不会被拉回。

再次执行 `npm run build --prefix web`、`(cd web && node --test --test-concurrency=8 tests/*.test.mjs)` 及上文 node 浏览器命令，全部退出 0。单测 891 项全过，首屏 gzip 325,658 字节，预算 409,600 字节。浏览器覆盖 mail_resources、hardware_adb_panel、hardware_panel_layout、hardware_copy、completed_task 和开启受控延迟的 task_panels。未连接真实设备或发送邮件。
