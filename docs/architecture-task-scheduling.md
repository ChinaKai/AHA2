# 任务调度与状态归属：收信和轮次交接（P1-4）

task-1154 在 `7f1eafcfbdf24c196d2b7d4b2f6cc83e06b5fd3a` 上核对了一件事：同一个 Task 的上一轮正在结束时，新消息进来，谁决定启动下一个 Turn，哪个 Turn 拥有哪条收信，哪一轮可以改 Task 状态。只看普通的本地 owner 消息、单个 Main Agent。

结论分两部分。

- 在所有试过的先后顺序、并发和重启下，这四条都成立：每条消息只执行一次；每条收信只归一个 Turn；同一时刻只有一个 Main Turn 在跑；旧一轮只在自己仍是最新一轮时才改 Task 状态。
- 另外复现了四处偏差（D1–D4）。其中 D2 会让 owner 的新消息一直排队不启动。本阶段没有改生产代码，偏差按现状写进测试并标注，修复范围和联验清单见下文。

没有做重构试点，原因见“重复判断和试点结论”。

测试在 `internal/app/task_scheduling_handoff_test.go`，共 6 个测试、14 个子用例。只用临时 SQLite 和假执行器，没有碰真实库、真实后端和外部渠道。

## 一轮结束和新消息各走哪几步

上一个 Turn（下称 T1）结束时依次发生这些事，每一步是单独的写入。

1. `runTurn` 调 `store.FinishTurnWithReply`（成功），或 `failTurn`、`interruptTurn` 调 `store.UpdateTurn`。T1 的终态落库。从这一刻起库里没有活跃 Turn。
2. 写答复和事件。
3. `afterTurnTerminal`（`app/agents.go:2059`）：把 T1 的收信批次标成已处理，把未确认的实时领取退回排队，写 Agent 状态，调一次 `scheduleAgent`，再调 `settleRound`。
4. `settleRound → closeRoundLocked` 持 `settleMu`，由 `store.SettleRound` 一条带条件的 UPDATE 关掉 Round，同时留下“还欠一次 Task 状态写入”的回执 `pending_task_status`。
5. `finishRoundStatus → store.FinishRoundStatusWithChannel` 在一个事务里改 Task 状态、清回执。
6. `runTurn` 退出，移除 T1 的取消句柄。

新消息走另一条线。

1. `submitMessageWithSourceResult` 先读 Task 做预检。
2. `admitRoundInput` 持 `settleMu`，先补关已知关失败的旧 Round，再入队。
3. `store.enqueueUserMessage` 一个事务：激活 Task，沿用仍开着的 Round 或新建一轮，写消息、对话项和 pending 收信。
4. `scheduleAgent` 持 `scheduleMu`：读 pending 快照，看有没有活跃 Turn，看 Round 是否已关，再由 `store.ClaimInboxAndCreateTurn` 一个事务复核 Task 状态和活跃 Turn、领取仍是 pending 的项、插入 queued Turn。最后 `startTurn` 起协程。

## 新消息落在不同时刻的结果（实测）

第二条消息分别在 T1 结束过程的五个时刻提交，T1 成功和失败各跑一遍，共 10 个子用例（`TestSchedulingHandoffInputOrder`）。每个时刻都核对了中间状态和最终状态，下表只列差异。

| 第二条消息到达时 | 提交时是否立刻起 Turn | 第二个 Turn 属于 | T1 所在 Round 的结局 | 用例名 |
| --- | --- | --- | --- | --- |
| T1 还在跑 | 否，排队，T1 的回调启动它 | 同一轮 | 看最新的 Main Turn：T1 失败、T2 成功时记为 completed | running |
| T1 终态已落库，回调还没开始 | 是 | 同一轮 | 同上 | terminal-commit |
| 回调正在关 Round（持锁） | 等关完再入队，然后起 Turn | 新一轮 | 按 T1：completed 或 failed | closing |
| Round 已关，Task 状态还没写 | 是 | 新一轮 | 同上，旧轮随后的写入不改 Task | closed |
| 全部收尾完 | 是 | 新一轮 | 同上 | settled |

十种情况的共同结果：两条消息各执行一次；`first input` 归 T1，`second input` 归 T2，结束后都是 processed；T2 运行期间 Task 一直是 active；最后 Task 回到 waiting_user，没有遗留的 `pending_task_status`。T1 失败的情况里，Task 没有被旧轮改成 failed。

另外四组实验。

- **并发**（`TestSchedulingHandoffConcurrentSubmits`）。8 个提交和 4 个裸的 `scheduleAgent` 同时打向一个空闲 Task。假执行器统计同一 Task 同时在执行的 Turn 数，峰值为 1。每条消息在所有 Prompt 里恰好出现一次，8 条收信都由领取它的 Turn 处理完。
- **停止**（`TestSchedulingHandoffInputAfterStop`）。停止本轮会取消这一轮里排队的输入。在被停的 Turn 写入终态前再发新消息，新消息开新一轮，被停的 Turn 收尾后启动它。带实时领取时出现偏差 D2。
- **重启**（`TestSchedulingHandoffRestartAtTerminalCommit`）。在 T1 终态刚落库、回调还没跑时复制数据库，当作进程在这里崩溃。用副本连续启动两次：T1 的输入没有重跑，排在后面的消息恰好执行一次，第二次启动什么都不变。收信记账见偏差 D3。
- **完成、拒绝、重开**（`TestSchedulingHandoffCompleteAndReopen`）。Turn 运行中点完成被拒。已完成和草稿 Task 拒收新消息，库里不留任何行。重开后可以再收消息。完成的时机见偏差 D4。

## 谁决定、谁原子写入、谁恢复、谁通知

| 环节 | 谁决定 | 哪些写入一起成功 | 重启后谁接手 | 谁产生通知 |
| --- | --- | --- | --- | --- |
| 收下输入 | app 预检，`store.activateMessageTaskTx` 在入队事务里复核 | `enqueueUserMessage` 一个事务：Task 激活、消息、Round、对话项、pending 收信 | pending 收信留在库里，`ResumePending → AllPendingAgents → scheduleAgent` | 提交后 `emit` 发 `round_started`、`agent_message_queued` |
| 启动 Turn | 只有 `scheduleAgent`，持进程内唯一的 `scheduleMu`。app 里 14 处调用都只是触发，不各自判断 | `ClaimInboxAndCreateTurn` 一个事务：复核 Task 和活跃 Turn、领取收信、插入 Turn、关联消息、Agent 状态 queued | `RecoverInterrupted` 把未结束的 Turn 记为中断，把它领取的批次退回 pending，`ResumePending` 再调度 | `turn_queued` |
| Turn 终态 | 运行它的协程 | 成功时 `FinishTurnWithReply` 一个事务写 Turn、Session、用量和待写答复标记。失败和中断是一条按旧状态比较的 UPDATE | 已是终态的 Turn 不重跑。待写答复由 `resumeTurnReplies` 补 | `turn_succeeded`、`turn_failed`、`turn_interrupted`、`agent_reply` |
| 收尾回调 | `afterTurnTerminal`，只存在于内存 | 五六条各自独立的写入，不在一个事务里 | 回调本身不重放。Round 由启动扫描关掉，pending 输入照常调度，批次标记没人补（D3） | 无 |
| 关 Round | `closeRoundLocked` 持 `settleMu` 按 Turn 快照决定，`store.SettleRound` 复核 | 一条 UPDATE 同时写 Round 结局和回执。条件是状态没变、最后一个 Turn 没变、Task 没有 pending 收信、没有未消费的协作批次 | 启动时 `RoundsReadyToClose`。恢复扫描完成前入队走 `TaskRoundReadyToClose`。在线失败由 5 秒定时器重试 | 无 |
| 改 Task 状态 | `store.finishRoundStatus`：只有最新一轮、且 Task 仍是 active 才改 | 一个事务：Task 状态、关注事件、回执、渠道投影 | `PendingRoundStatuses → resumeRoundStatuses` | 提交后调状态监听器（宠物通知），发 `round_<结局>` 事件 |
| 停止本轮 | `interruptRound`：先关 Round，再取消排队输入和 Turn | `store.InterruptRound` 一条按旧状态比较的 UPDATE，带回执 `interrupt` | 回执重放，`RecoverInterrupted` | 同上一行 |
| 完成和重开 | `completeTask`、`reopenTask` | 一条 UPDATE，按旧状态比较，且要求没有活跃 Turn | 不需要 | `task_completed`、`task_reopened` |

两把进程内的锁分工不同。`settleMu` 让“入队”和“关 Round”互斥，子用例 closing 直接核对了关 Round 期间这把锁被持有。`scheduleMu` 让所有 Task 的调度排成一队，持锁期间包含读库、取模板和领取事务。它对吞吐的影响没有测。

`TaskCancelled` 这个状态在 app 和 store 里只有判断，没有任何写入点（源码检索），所以“取消 Task”没有可测的入口。

## 四处偏差

四处都按现状固定在测试里，注释和失败信息以 `known gap D<n>` 开头。修复时把对应期望改掉，测试就变成回归用例。

### D2 停止后发的新消息一直不启动（影响最大）

三个条件同时出现时触发：T1 运行中通过实时收信领取了一条消息，还没确认；owner 停止本轮；T1 把中断状态写进库之前，owner 又发了一条新消息。

结果（实测）：新消息留在新一轮里，状态 pending，没有 Turn；Task 是 active；没有任何协程或定时器会再来调度它。重启后它恰好执行一次（实测）。同一 Task 再来一条消息时，两条会一起进同一个 Turn（源码判断，未测）。

原因在 `app/agents.go:1066–1069`。T1 的回调把未确认的领取退回排队，这一项属于已关闭的 Round，排在新消息前面。`scheduleAgent` 看到队首属于已关闭的 Round，就取消这一轮的遗留项然后直接返回，不再看后面的项。这是回调里最后一次调度，之后没有别的触发。不带实时领取时，队首就是新消息，回调正常启动它，对照子用例 no-live-claim 通过。

最小修复范围：只动 `scheduleAgent`。取消成功后重新读取 pending 继续调度，取消失败时把错误返回。不改 store，不改状态转移规则，锁和事务不变。被取消的项不会再出现在下一次读取里，所以不会死循环。

候选修复的对照（一次性 overlay，未提交）：

| 同一输入 | 现状 | 候选修复 |
| --- | --- | --- |
| 被停 Turn 收尾后，新消息的状态 | pending，没有 Turn | 已被 T2 领取，T2 在准备 |
| 是否需要重启或再发一条 | 需要 | 不需要 |
| 本文件其余子用例 | 通过 | 通过，只有 D2 这条现状断言失败 |
| 把 D2 期望翻成“与不带实时领取时相同”后 | — | 全部通过，重复 5 次 |
| 相邻已有的 33 个测试 | 通过 | 通过 |

联验清单：本文件全部用例（D2 期望已翻转）；`interrupt_round_test.go` 全部，重点是 `TestInterruptRoundDoesNotScheduleFromPendingInbox`、`TestInterruptRoundDoesNotReviveClaimedInTurn`、`TestInterruptRoundLiveSubLeavesNoStaleMainInbox`、`TestScheduleMainAfterAgentResultCancelsTerminalRoundInbox`；`TestPetRound.*` 和宠物计费暂停相关用例（`dropBillingPausedWakes` 在同一函数里）；`recovery_collaboration_test.go`；群消息调度入口 `ScheduleChannelGroupInbox` 的用例；以上再带 `-race` 跑一遍。候选修复只跑了本文件和下文“相邻已有用例”那一组，其余没跑。

### D1 新 Turn 在跑，Main 状态却显示空闲（只影响显示）

T1 的回调在 T2 已经跑起来之后才写 `task_agents.status`，把它写成 idle（T1 失败或中断时是 failed、interrupted）。T2 运行期间没有别的写入，这个值一直错到 T2 结束（`TestSchedulingHandoffKnownGapAgentStatus`）。

需要 T1 的回调比 T2 的整个准备阶段还慢才会出现，正常情况下窗口很窄。这一列只有 Web 的 Agent 选择器在读（`web/src/task_agents.ts:317`、`task_composer.ts:58`），Go 代码里没有据此做决定的地方（源码检索）。

两种修法。只动 app：回调写之前先看有没有活跃 Turn，有就不写。候选实现验证过，只翻转 D1 这一条断言，但“先查再写”之间仍有空隙。动 store：把这条 UPDATE 改成带“没有活跃 Turn”条件的单条语句，没有空隙，但超出本阶段范围。建议用第二种，需要栗子决定。

### D3 崩溃恢复后，已完成 Turn 的收信行停在 claimed（只是记账）

把收信批次标成已处理的只有回调。进程在终态落库和回调之间退出时，这一步没人补。实测只影响这一列：输入没有重跑，Round 和 Task 都正常收口。

读 `claimed` 的地方只有停止本轮时的取消，和协作兜底唤醒的查询（`store/collaboration.go:400`）。普通 owner 消息不受影响。协作唤醒行遇到同样的崩溃会怎样，没有测。若要修，在 `RecoverInterrupted` 里把终态 Turn 的批次补成已处理，属于 store 改动，优先级低。

### D4 终态落库到回调之间点“完成”会被接受，排队消息被留下

Turn 运行中点完成会被拒，这是对的。但在 T1 终态已落库、回调还没调度时，库里没有活跃 Turn，完成被接受。此时如果有消息排在 T1 后面，它既不执行也不取消：Task 是 completed，Round 还是 running，收信还是 pending。重开后它仍然没有 Turn，要等下一条消息才一起送达（实测）。每次重启会为它打一条 `resume pending agent inbox` 日志（源码判断）。

窗口是毫秒级的。怎么改属于状态规则：有排队输入时拒绝完成，或者完成时取消排队输入。这需要 owner 或栗子定，本阶段只留证据。

## 重复判断和试点结论

同一个业务判断出现在多处的有五组。前两组用单层变异和组合变异确认过。

| 判断 | 出现的位置 | 证据 |
| --- | --- | --- |
| 这个 Agent 已有活跃 Turn，不再启动 | app 预检 `agents.go:1048`；store 事务内复核 `store/agents.go:1244`；同一 Round 内的部分唯一索引 `idx_turns_one_active_agent` | 只去掉 app 预检或只去掉 store 复核，本文件都全过。两层都去掉，由唯一索引报错拦下。索引只管同一轮，跨轮（停止后的新一轮）只靠前两层 |
| Task 已结束，拒收输入 | app 预检 `service.go:1229`；store 入队事务 `store/agents.go:523`；领取事务 `store/agents.go:1233` | 去掉 app 预检全过，错误文案相同。两处对 blocked 的例外写法不一样：app 对 Web owner 放行任何 blocked，store 只放行准备中断的 blocked |
| 已关闭 Round 的遗留输入要取消 | `scheduleAgent`（`agents.go:1066`）、`scheduleMainAfterAgentResult`（`agents.go:1696`）、`interruptRound` 两处（`service.go:1423`、`1447`） | 四处各管一个时机。`scheduleAgent` 这处取消后不继续，是 D2 的原因 |
| 这一轮能不能关 | `closeRoundLocked`（所有 Turn 已结束）；`settleRoundSQL`；`readyToCloseSQL` | 源码判断。后两条 SQL 的注释要求启动恢复和入队保持一致 |
| Turn 结局对应的 Agent 状态 | `afterTurnTerminal`、`failTurn` 的故障转移失败分支 | 源码判断，两处各两三行 |

任务允许的试点是“只在 app 内、纯调度判断重复、原语义下收拢”。这五组都不满足。

- 前两组是 app 预检加 store 复核。store 的复核按要求必须保留。app 的预检去掉后测试虽然全过，但它不只是提前返回：没有它，`scheduleAgent` 会在 Turn 运行期间就去取消已关闭 Round 的遗留项、丢弃计费暂停的唤醒；提交入口会在输入被拒之前先取消 Main 的结果合并定时器（源码判断）。去掉它会改变副作用的时机，不算原语义。
- 第三组可以收拢成“调度器统一清掉已关闭 Round 的遗留项再继续”，但这正是 D2 的修复，属于行为变化。
- 第四组跨 app 和 store。第五组只有几行，抽出来只增加一层转发。

所以保留现状。建议把 D2 的修复作为这条线的第一个收拢点：修完之后，“遗留项取消后是否还要调度”只在 `scheduleAgent` 一处回答。

## 断言能抓住什么：变异反例

每个变异是一次性 overlay，替换一处生产代码后跑本文件全部用例。“抓住”指对应用例因状态或返回值断言失败，没有靠超时。

| 变异 | 结果 | 由哪里发现 |
| --- | --- | --- |
| 只去掉 app 的活跃 Turn 预检 | 全过 | 没抓住。store 复核兜住，见上表 |
| 只去掉 store 的活跃 Turn 复核 | 全过 | 没抓住。`scheduleMu` 下 app 预检在单进程内已经够用 |
| 两层都去掉 | 6 个测试里 5 个失败 | 排队提交返回唯一索引错误 |
| `SettleRound` 不再看有没有 pending 收信 | 失败 | 完成用例里 Round 被提前关掉。目前只有 D4 的现状断言覆盖这个条件 |
| 旧轮写 Task 状态时不再看自己是否最新 | 失败 | closed 两个子用例：T2 运行期间 Task 不是 active |
| 关 Round 时不再持入队锁 | 失败 | closing 两个子用例的持锁断言 |
| Turn 结束后不标记收信批次 | 失败 | 几乎所有用例的收信状态 |
| 已完成的 Task 仍可领取收信建 Turn | 失败 | 完成用例里多出一个 Turn |
| 只去掉 app 的终态预检 | 全过 | 没抓住。store 入队事务兜住 |
| 启动恢复把已成功 Turn 的批次也退回排队 | 失败 | 重启两个子用例：输入被重跑 |
| 停止本轮时不取消排队输入 | 失败 | 停止两个子用例的收信状态 |

三个没抓住的都是单层变异，对应上一节的双层判断，是预期结果。

## 命令和结果

bu2，Go 1.27.4，`GOMAXPROCS=2`。`TMPDIR` 和 `GOTMPDIR` 都指向本轮独享的 `/srv/build/users/kaikai/tmp-for-build/task-1154.9GoqJkI1`。在仓库根执行，全部退出 0。

```sh
# 本线 6 个测试、14 个子用例，3.8 秒
go test -p 2 -parallel 2 -count=1 -v -run '^TestSchedulingHandoff' ./internal/app
# 重复 20 次，70 秒
go test -p 2 -parallel 2 -count=20 -run '^TestSchedulingHandoff' ./internal/app
# 竞态检测重复 5 次，148 秒
go test -p 2 -parallel 2 -count=5 -race -timeout 20m -run '^TestSchedulingHandoff' ./internal/app
# 相邻已有用例，33 个顶层测试，13 秒
go test -p 2 -parallel 2 -count=1 -timeout 20m -run '^Test(MessagesQueueWhileAgentIsBusy|InterruptRound.*|InterruptTurn.*|UserInterruptStillSettlesAndConsumesQueuedOwnerMessage|ShutdownCancelWindowLeavesQueuedOwnerMessageRecoverable|CompleteTask.*|PetRoundAdmission|PetRoundNewInputAfterFailedClose|PetRoundLateFailureDoesNotSettleNextTurn|SubmitMessage(AcceptsLiveInboxDeliveryOfSnapshotItem|StillRejectsNonLiveInboxConflict)|LiveInboxScheduleAgentRendersOnlyClaimedSnapshotItems|ClaudeTurnLiveInbox.*|ScheduleMainAfterAgentResult.*|RetryTurnRejectsRoundClosedBeforeInsert)$' ./internal/app
go vet ./internal/app
git diff --check
```

变异和候选修复用下面的形式逐个跑，`$S` 是本轮 scratch，overlay 不随提交保留。退出码见上面两张表：现状断言失败和变异被抓住时为 1，其余为 0。

```sh
go test -p 2 -parallel 2 -count=1 -overlay "$S/mut/<名称>/overlay.json" -run '^TestSchedulingHandoff' ./internal/app
```

没有跑 app 整包、store、httpapi 和全仓测试。

## 代价、没测的和回退

- 这次只加了一个测试文件和本文档。app 包的测试时间多约 4 秒，带竞态检测时每遍约 30 秒。
- 测试没有给生产代码加探针。停点靠“哪个方法在读服务时钟”来识别，依赖 `afterTurnTerminal`、`closeRoundLocked`、`interruptTurn` 这三个方法名，以及它们在当前位置读时钟。方法改名或挪走读时钟的位置后，用例会在 10 秒后报 `was not reached`，需要跟着改停点。这类失败是等待超时，不说明行为变了。
- 状态对照里 Main Agent 状态只在明确写出的检查点比较。T1 的回调和 T2 的状态迁移谁先写不固定，其余检查点不比这一列。
- 没测：多 Agent 协作和结果合并；渠道消息和租约；宠物唤醒和通知；Claude 逐条答复；自动重试和模型切换；真实后端；两个进程开同一个库；生产数据量下的锁等待。D2 里“再发一条会一起带走”、D4 里的启动日志是源码判断。
- 回退：撤销这两个提交即可，不涉及数据和结构。

## 可以带到别处的做法

- 把“谁拥有什么”渲染成一段固定格式的文本，改前改后比较同一段文本。差异一眼能看出是哪条收信、哪个 Turn、哪一轮变了。
- 先做单层变异，再做组合变异。单层存活、组合被抓，说明这是有意的双层判断，不是测试漏了。
- 已复现但本阶段不修的问题，用现状断言固定下来，并写明修好后期望该怎么改。候选修复只让这一条断言失败，本身就是修复范围的证据。
- 不适用的情况：靠时钟读取点做停点，只在目标位置恰好直接读时钟时可用。位置上没有这样的读取，或者读取藏在公共辅助函数里，就得另找同步点。
