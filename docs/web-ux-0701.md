# Web 0.5.701 验收记录

基线 `8fb8ac70`。编号按报告页面。所有场景使用临时数据库、临时 Git 仓库或浏览器模拟接口。表中“待”表示尚未验证。浏览器脚本省略 `web/tests/` 和 `.browser.mjs`，命令与结果见文末。

|编号|验收动作|实现与验证、剩余缺口|
|---|---|---|
|01|创建短表单、名称焦点|待 4|
|02|创建后直达项目、零工作区|待 4|
|03|普通目录不显示分支，空态可操作|待 4|
|04|选择本机目录、连接说明随方式变化|待 4|
|05|连接检测与同步绑定分别呈现|待 4|
|06|就绪工作区带入项目和工作区，任务数跳转|待 4|
|07|空项目无全局隐藏提示，可创建首项|按项目、设备、文本统计状态，使用对应项目预选。TaskSearchBeyondFirstPage|
|08|加载更多只取当前条件，显示匹配总数|先筛选再排序分页，刷新超过 200 条续读游标。TaskSearchBeyondFirstPage、task_list_live_refresh|
|09|区分启动与草稿，保留关键配置|待 4|
|10|草稿只有启动前摘要，能编辑启动|待 4|
|11|返回列表无过期提示，标明侧栏范围|筛选和刷新使旧提示失效。task_list_live_refresh。侧栏待 4|
|12|一次成功与等待输入含义分明|待 3|
|13|保留命令，详情直接完成|待 4|
|14|完成态只提示一次，能读历史|完成态查看已验证。提示待 4|
|15|确认重开，不启动新轮|completed_task。文案待 3|
|16|旧目标与待办不复活|待 3|
|17|精确编号能定位状态隐藏项|只返回范围内精确命中的编号、状态与 ID。支持键盘直达。completed_task、TaskSearchBeyondFirstPage|
|18|返回保留搜索、筛选，手动显示全部状态|completed_task。重复徽标待 4|
|19|完成后重进六面板、筛选与工作区|独立绑定工具栏，重建输入区不重绑工具。completed_task、task_readonly_filter|
|20|刷新或直开也能读，评审有证据|宽窄窗口直开完成态可切换面板。completed_task。评审待 3|
|21|空目录提示与路径、刷新|入口回归见 19。内容待 2|
|22|有文件的工作区，首次终端动作明确|待 2|
|23|渠道无默认选择，接管明确来源|待 5|
|24|区分私聊、群聊、主动发送与错误|待 5|
|25|设备输入目标与聊天区分|待 5|
|26|区分邮箱未配置与未绑定|待 5|
|27|浏览器候选、共享范围、登录复用|待 5|
|28|短轮询、长等、窗口用量与最长等待|统一服务默认 1 秒，超时前补查，显式 1–30 秒保留。InboxWaitDefaultAndBoundary、LiveInbox、LiveCollaboration。模板显式示例待审批，界面待 5|
|29|核对记忆来源和时间|待 3|
|30|生命周期重复目标折叠且时间可查|待 3|
|31|知识库长路径和长标题不横溢|待 5|
|32|工作台与记忆只将明确有效的决策列入等你|待 3|
|33|从任务数或工作区名进入对应位置|待 4|
|34|硬件切换保留位置、焦点并支持搜索|待 5|
|35|USB ADB、SSH、串口、断开历史|待 5|
|36|区分子模块指针与源码，分支尾部可见|待 2|
|37|保留指针差异，跳转子仓比较提交|待 2|
|38|快速找文件、跳行、高亮、预览和产物筛选|待 2|
|39|仅新终端选择根或子仓|待 2|
|40|长路径、当前输入分屏、历史范围|待 2|
|41|差异序号和恢复视区|待 2|
|42|区分历史和基线比较|待 2|
|43|各仓独立基线，未比较有提示|待 2|
|44|恢复仓库标签及滚动，失效可重试|待 2|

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
