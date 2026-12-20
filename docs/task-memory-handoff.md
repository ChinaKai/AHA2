# 任务记忆交接验证

任务详情的「记忆」和普通 Task Agent 的下一轮都从 `app.TaskMemoryForRead` 取数。`domain.TaskMemory.Project` 用任务状态、目标、Main Turn 和本任务的证据给各项标明效力。原始字段仍可读，调用方要结合 `memory.view` 判断。Web 把旧内容放入历史或待复核区域。`internal/prompt/task_memory.go` 只装配现有字段，复用原模板。宠物和渠道助手仍走各自的上下文路径。

## 复现

在项目根目录运行下列命令。浏览器脚本需要项目测试用的 Playwright 和 Chromium。

```sh
go test -p 8 -parallel 8 -count=1 -v ./internal/httpapi -run '^TestMemoryHandoffExamples$'
go test -p 8 -parallel 8 ./internal/app -run 'TestTaskMemoryCarriesPersistedLinesIntoNextTurnPrompt|TestMemoryPartialUpdatesSeparateFreshnessAndClear|TestMemoryExecutorAcrossReopenAndPartialWrite'
npm --prefix web run build
node web/tests/task_memory.browser.mjs
```

第一条命令用合成库分别读取 HTTP 详情和下一轮的 Turn 历史，对比当前视图，再从实际生成的 `EffectivePrompt` 取出「任务状态卡」。浏览器脚本重新运行同一用例，直接把响应里的记忆交给 Web 的 `renderTaskToolContent`，检查中文 360 px、英文 360 和 1280 px 下的可见文本、折叠区和溢出。第二条命令还用模拟执行器检查真实调度。三轮用例在运行中调写入 API，完成后重开，只更新下一步，再检查第三轮持久化的 Prompt 快照。完成状态下不会调度新一轮，A 只验证此时装配出的数据。E 在重开后读卡。

## 样例对照

以下是渲染和交接的关键文字。编号沿用场景名，测试库会分配自己的 Task 编号。哈希、阈值、设备名均为测试值。

| 场景 | Web 读到的内容 | 下一轮读到的内容 |
| --- | --- | --- |
| A · 1244 等 1247 | 系统已完成，关联评审通过，合入审计显示 `fast_forward`、2 个提交。展开可见评审 ID `review-1247` 及完整提交号。旧的派审和问题收在历史里。 | 有 `completed`、`APPROVE` 和同一源提交的合入审计。没有再次派单、等待复审或上线结论。 |
| B · 1182 | 「等你决定」显示「发布哪个组件和版本？」。Turn 1 的「等待抓包」和「没有新需求」放在「待复核」，Turn 2 的问题仍有效。 | 旧动作只出现在带时间的待复核笔记里。「等 owner 决定」保留发布对象问题，没有当前下一步或未闭环分线。 |
| C · 1122 | 「禁止连接设备」和「例外仅限模拟器 S1 的只读检查」并列显示。 | 两条限制原文都保留。例外不能延伸到其他设备或写操作。 |
| D · 874 | 负责方 QA，等 25°C 环境，阈值 75°C。 | 分线仍写明「连续 10 分钟低于阈值通过，失败改用模拟负载」。 |
| E · 重开 | 旧进展、旧待办和旧方案留在历史里。限制没有日期，显示「记录时间不明」。 | 有「曾关闭 · 原待办已归档」和「限制保留」，没有旧方案。 |

## 判断边界

- 同目标的相邻 Agent 完成和系统完成只在 Web 时间线合并展示。两条原因、时间和底层事件都保留，重开会分隔两次完成。
- v210 记录分项写入的 Turn 和时间。省略字段保留原值，空字符串或空列表表示明确清空。旧卡的整卡时间不能证明某一项刚写过。最近一次已结束 Main 需要终态和有效结束时间。失败、中断或阻塞轮写过的内容仍需复核。
- 系统完成和重开事件的序号划分前后两次工作。即使事件已在最近 20 条之外，重开前的动作仍然归档。新一轮按项恢复。重开时只改分线名称或负责人不会恢复旧计划。分线的历史快照保存在 `task_line_events`。
- 约束由 Agent 记录，按原范围沿用。用 `remove_constraints` 指定原文，同时用 `add_constraints` 添加替代项。系统不判断自然语言是否冲突、是否授予新权限。宠物任务只迁移已知的系统旧目标，自定义版本目标需人工核对。
- 只读镜像不查本机同名评审或审计。评审只读同项目最新关联任务、成功 Main 的正式 Verdict 和对应输入版本。合入只认该任务有效的 `pet.worktree.finalize` 审计。版本不同时分别展示。没有目标版本的部署记录，无法证明上线。未关联的聊天、手工 Git 操作、产品当前版本均不能替代任务证据。
- 待复核只说明有更新的记录、来源不足或轮次异常。Agent 仍要判断旧计划是否适用、冲突的范围以及是否需要向 owner 确认。宠物批量巡检保留原调度和去重逻辑，单任务查询会过滤已归档动作。
