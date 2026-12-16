# 任务调度与状态归属：收信和轮次交接（P1-4）

task-1154 在 `7f1eafcfbdf24c196d2b7d4b2f6cc83e06b5fd3a` 上核对了一件事：同一个 Task 的上一轮正在结束时，新消息进来，谁决定启动下一个 Turn，哪个 Turn 拥有哪条收信，哪一轮可以改 Task 状态。只看普通的本地 owner 消息、单个 Main Agent。

结论分两部分。

- 在所有试过的先后顺序、并发和重启下，这四条都成立：每条消息只执行一次；每条收信只归一个 Turn；同一时刻只有一个 Main Turn 在跑；旧一轮只在自己仍是最新一轮时才改 Task 状态。
- 另外复现了四处偏差（D1–D4），目前四处均已修复。D2 会让 owner 的新消息一直排队不启动，已在提交 `3df4690b` 修掉，只改了 `scheduleAgent`。复审在这个修复里发现一处误报（M1），已在 `b9087982` 修掉。D1 会让旧一轮迟到的回调把 Main 的状态显示改错，已在 `384bac8e` 修掉（task-1167），改的是 store 里的一条写入和 app 里调用它的两处。D4 会让有排队输入时点“完成”被接受、把消息留在已完成的 Task 上，已在 `f4566df8` 和复审修复 `132c3310` 修掉（task-1167），在受守卫完成的同一条 UPDATE 里补上“未关闭 Round 无待执行输入”条件并映射 HTTP 409。D3 经实证并非纯记账，协作兜底唤醒的 Main Turn 终态崩溃会导致协作批次永久停在 fallback、Round 停在 running、Task 停在 active，已在 `67b47331` 修掉（task-1167），在 `RecoverInterrupted` 中精准补齐已终态 Turn 绑定的 `claimed` 行。

本文分七个阶段写成。第一阶段（`8cb40206`、`c3c49914`）只加测试和文档。第二阶段（`3df4690b`）修 D2。第三阶段（`b9087982`）修复审指出的 M1。第四阶段（`384bac8e`，基线 `561db7a3`）修 D1。第五阶段（`f4566df8`、`132c3310`、`3b795ddd`，基线 `4e1ff167`）修 D4。第六阶段（`67b47331`、`897b7f3d`，基线 `6bc99f5c`）修 D3。第七阶段（`c8b1a750`，基线 `39ee44a8`）补齐调度回调瞬态错误有界重试兜底。凡是各阶段结果不同的地方，都分开写“改前”和“当前”。

没有做重构试点，原因见“重复判断和试点结论”。

测试在 `internal/app/task_scheduling_handoff_test.go`，当前共 11 个测试、24 个子用例；调度回调瞬态错误重试另有 4 个测试在 `internal/app/schedule_retry_test.go`。D1 的条件写入另有 3 个 store 测试（18 个子用例），在 `internal/store/task_agent_status_test.go`；D4 的完成守卫另有 4 个 store 测试（23 个子用例）在 `internal/store/task_complete_pending_test.go`，以及 1 个 HTTP 409 用例在 `internal/httpapi/task_handlers_test.go`；D3 的恢复补账另有 2 个 store 测试（4 个终态子用例含重试批次与跨 Round 隔离 + 查询计划）在 `internal/store/recovery_terminal_claimed_test.go`，以及协作崩溃回归用例 `TestResumePendingSettlesFallbackAfterTerminalWakeCrash` 在 `internal/app/recovery_collaboration_test.go`。只用临时 SQLite 和假执行器，没有碰真实库、真实后端和外部渠道。

## 一轮结束和新消息各走哪几步

上一个 Turn（下称 T1）结束时依次发生这些事，每一步是单独的写入。

1. `runTurn` 调 `store.FinishTurnWithReply`（成功），或 `failTurn`、`interruptTurn` 调 `store.UpdateTurn`。T1 的终态落库。从这一刻起库里没有活跃 Turn。
2. 写答复和事件。
3. `afterTurnTerminal`（`app/agents.go:2101`）：把 T1 的收信批次标成已处理，把未确认的实时领取退回排队，写 Agent 状态（只在 T1 仍是这个 Agent 最新的 Turn 时写得进去，见 D1），调一次 `scheduleAgent`，再调 `settleRound`。
4. `settleRound → closeRoundLocked` 持 `settleMu`，由 `store.SettleRound` 一条带条件的 UPDATE 关掉 Round，同时留下“还欠一次 Task 状态写入”的回执 `pending_task_status`。
5. `finishRoundStatus → store.FinishRoundStatusWithChannel` 在一个事务里改 Task 状态、清回执。
6. `runTurn` 退出，移除 T1 的取消句柄。

新消息走另一条线。

1. `submitMessageWithSourceResult` 先读 Task 做预检。
2. `admitRoundInput` 持 `settleMu`，先补关已知关失败的旧 Round，再入队。
3. `store.enqueueUserMessage` 一个事务：激活 Task，沿用仍开着的 Round 或新建一轮，写消息、对话项和 pending 收信。
4. `scheduleAgent` 持 `scheduleMu`：读 pending 快照，看有没有活跃 Turn，看队首所在的 Round 是否已关。已关就取消那一轮的遗留项，然后重新读队列，把这几步再走一遍（改前是取消后直接返回）。没关就由 `store.ClaimInboxAndCreateTurn` 一个事务复核 Task 状态和活跃 Turn、领取仍是 pending 的项、插入 queued Turn。最后 `startTurn` 起协程。

## 新消息落在不同时刻的结果（实测）

第二条消息分别在 T1 结束过程的五个时刻提交，T1 成功和失败各跑一遍，共 10 个子用例（`TestSchedulingHandoffInputOrder`）。每个时刻都核对了中间状态和最终状态，下表只列差异。

| 第二条消息到达时 | 提交时是否立刻起 Turn | 第二个 Turn 属于 | T1 所在 Round 的结局 | 用例名 |
| --- | --- | --- | --- | --- |
| T1 还在跑 | 否，排队，T1 的回调启动它 | 同一轮 | 看最新的 Main Turn：T1 失败、T2 成功时记为 completed | running |
| T1 终态已落库，回调还没开始 | 是 | 同一轮 | 同上 | terminal-commit |
| 回调正在关 Round（持锁） | 等关完再入队，然后起 Turn | 新一轮 | 按 T1：completed 或 failed | closing |
| Round 已关，Task 状态还没写 | 是 | 新一轮 | 同上，旧轮随后的写入不改 Task | closed |
| 全部收尾完 | 是 | 新一轮 | 同上 | settled |

十种情况的共同结果：两条消息各执行一次；`first input` 归 T1，`second input` 归 T2，结束后都是 processed；T2 运行期间 Task 一直是 active；最后 Task 回到 waiting_user，没有遗留的 `pending_task_status`。T1 失败的情况里，Task 没有被旧轮改成 failed。D1 修复后，这十种情况还核对了 T1 的回调跑完、T2 仍在执行时 Main 的状态是 running。

另外七组实验。

- **并发**（`TestSchedulingHandoffConcurrentSubmits`）。8 个提交和 4 个裸的 `scheduleAgent` 同时打向一个空闲 Task。假执行器统计同一 Task 同时在执行的 Turn 数，峰值为 1。每条消息在所有 Prompt 里恰好出现一次，8 条收信都由领取它的 Turn 处理完。
- **停止**（`TestSchedulingHandoffInputAfterStop`，4 个子用例）。停止本轮会取消这一轮里排队的输入，包括被停的 Turn 通过实时收信领取、还没确认的那条。之后发的新消息开新一轮，恰好执行一次，被取消的那条不会被执行。新消息发在被停的 Turn 写入终态之前还是之后、带不带实时领取，四种组合结果相同。发在之前时，由被停的 Turn 收尾回调启动它；发在之后时，提交当场启动。改前，“带实时领取、发在之前”这一种会卡住，见 D2。
- **连续旧轮**（`TestSchedulingHandoffConsecutiveClosedRounds`）。两个已完成的 Round 各有一条收信被改回 pending，排在第三条消息前面。第三条消息的这一次提交就返回了已启动的 Turn：两条遗留按顺序被取消，各自的输入没有重跑。
- **取消失败**（`TestSchedulingHandoffLeftoverCancelFailure`，2 个子用例）。用数据库触发器让“取消遗留项”报错，或者不报错但没有生效。两种情况下调度都返回错误，不启动 Turn，两条收信保持原样；再调一次结果相同，不会空转。不报错但没生效的那种，每次调度恰好尝试取消两次（触发器记数），不会有第三次。群消息的调度入口 `ScheduleChannelGroupInbox` 拿到同样的错误。去掉触发器后，6 个调度同时进来（一半走群入口），只启动一个 Turn，新消息执行一次。全部结束后再调度一次，状态不变。
- **调度读完队列后，消息才被实时领取**（`TestSchedulingHandoffLiveClaimReturnsBetweenCancels`）。一次调度先读到排队的消息，这时它那一轮的 Turn 还在跑。调度去查活跃 Turn 之前，Turn 实时领取了这条消息，owner 停止本轮，Turn 写入终态，owner 又发了新消息。调度第一次取消时这条消息还挂在被停的 Turn 名下，取消没有改到任何行；随后回调把它退回排队，调度第二次读到它仍在队首。第二次取消把它取消掉，同一次调度接着启动新消息。新消息执行一次，旧消息不执行。改前这次调度会误报错误，见 D2 一节的 M1。
- **重启**（`TestSchedulingHandoffRestartAtTerminalCommit`、`TestResumePendingSettlesFallbackAfterTerminalWakeCrash`）。在 T1 终态刚落库、回调还没跑时复制数据库，当作进程在这里崩溃。用副本连续启动两次：T1 绑定的收信批次由 `RecoverInterrupted` 补成 `processed`，T1 的输入没有重跑，排在后面的消息恰好执行一次，第二次启动什么都不变；协作兜底唤醒的 Main Turn 同样能正常收口（`batch=consumed`、`round` 终态、`task` 终态）。改前协作兜底唤醒会永久卡死，见 D3。
- **完成、拒绝、重开**（`TestSchedulingHandoffCompleteAndReopen`、`TestSchedulingHandoffCompleteRefusesUnconfirmedLiveClaim`、`TestSchedulingHandoffCompleteAndSubmitRace`）。Turn 运行中点完成被拒（`ErrActiveTurn`）；终态落库到回调之间有未关闭 Round 的排队输入或未确认实时领取时点完成也被拒（`ErrPendingInbox`，宠物审核完成路径同样被拒且不写审核声明），排队输入原样保留并由后续 Turn 执行完，之后完成才成功。并发“完成”与“提交消息”严格二选一。已完成和草稿 Task 拒收新消息，库里不留任何行。重开后可以再收消息。改前终态窗口会接受完成，见 D4。

## 谁决定、谁原子写入、谁恢复、谁通知

| 环节 | 谁决定 | 哪些写入一起成功 | 重启后谁接手 | 谁产生通知 |
| --- | --- | --- | --- | --- |
| 收下输入 | app 预检，`store.activateMessageTaskTx` 在入队事务里复核 | `enqueueUserMessage` 一个事务：Task 激活、消息、Round、对话项、pending 收信 | pending 收信留在库里，`ResumePending → AllPendingAgents → scheduleAgent` | 提交后 `emit` 发 `round_started`、`agent_message_queued` |
| 启动 Turn | 只有 `scheduleAgent`，持进程内唯一的 `scheduleMu`。app 里 14 处调用都只是触发，不各自判断。队首属于已关 Round 时，同一次调用里先取消该轮遗留项再重读队列 | `ClaimInboxAndCreateTurn` 一个事务：复核 Task 和活跃 Turn、领取收信、插入 Turn、关联消息、Agent 状态 queued。取消遗留项是事务之外单独的一条 UPDATE | `RecoverInterrupted` 把未结束的 Turn 记为中断，把它领取的批次退回 pending，`ResumePending` 再调度 | `turn_queued` |
| Turn 终态 | 运行它的协程 | 成功时 `FinishTurnWithReply` 一个事务写 Turn、Session、用量和待写答复标记。失败和中断是一条按旧状态比较的 UPDATE | 已是终态的 Turn 不重跑。待写答复由 `resumeTurnReplies` 补 | `turn_succeeded`、`turn_failed`、`turn_interrupted`、`agent_reply` |
| 收尾回调 | `afterTurnTerminal`，只存在于内存 | 五六条各自独立的写入，不在一个事务里；调 `scheduleAgent` 遇到瞬态错误时挂起按 `(taskID, agentID)` 去重的有界退避重试（`c8b1a750`） | 回调本身不重放。Round 由启动扫描关掉，pending 输入照常调度，已终态 Turn 绑定的 `claimed` 批次由 `RecoverInterrupted` 补成 `processed`（D3） | 无 |
| Turn 结束后的 Agent 状态 | `store.UpdateTaskAgentStatusFromTurn`：这个 Turn 仍是该 Agent 在这个 Task 里最新的 Turn 才写 | 一条带条件的 UPDATE，判断和写入是同一条语句 | `RecoverInterrupted` 把停在活跃状态的 Agent 统一改成 idle（未改） | 无 |
| 关 Round | `closeRoundLocked` 持 `settleMu` 按 Turn 快照决定，`store.SettleRound` 复核 | 一条 UPDATE 同时写 Round 结局和回执。条件是状态没变、最后一个 Turn 没变、Task 没有 pending 收信、没有未消费的协作批次 | 启动时 `RoundsReadyToClose`。恢复扫描完成前入队走 `TaskRoundReadyToClose`。在线失败由 5 秒定时器重试 | 无 |
| 改 Task 状态 | `store.finishRoundStatus`：只有最新一轮、且 Task 仍是 active 才改 | 一个事务：Task 状态、关注事件、回执、渠道投影 | `PendingRoundStatuses → resumeRoundStatuses` | 提交后调状态监听器（宠物通知），发 `round_<结局>` 事件 |
| 停止本轮 | `interruptRound`：先关 Round，再取消排队输入和 Turn | `store.InterruptRound` 一条按旧状态比较的 UPDATE，带回执 `interrupt` | 回执重放，`RecoverInterrupted` | 同上一行 |
| 完成和重开 | `completeTask`、`reopenTask` | 一条 UPDATE，按旧状态比较，要求没有活跃 Turn；受守卫完成（`CompleteTask*`）在同一条语句里同时要求未关闭 Round 没有待执行输入（`pending` 或会被回调退回的未确认实时领取/未消费子 Agent 结果） | 不需要 | `task_completed`、`task_reopened` |

两把进程内的锁分工不同。`settleMu` 让“入队”和“关 Round”互斥，子用例 closing 直接核对了关 Round 期间这把锁被持有。`scheduleMu` 让所有 Task 的调度排成一队，持锁期间包含读库、取模板和领取事务。它对吞吐的影响没有测。

`TaskCancelled` 这个状态在 app 和 store 里只有判断，没有任何写入点（源码检索），所以“取消 Task”没有可测的入口。

## 四处偏差：D1–D4 均已修复

此前按现状固定在测试里、以 `known gap D<n>` 标注的四处偏差（D2、D1、D4、D3）现已全部改为回归断言。

### D2 停止后发的新消息一直不启动（已修复，`3df4690b`）

三个条件同时出现时触发：T1 运行中通过实时收信领取了一条消息，还没确认；owner 停止本轮；T1 把中断状态写进库之前，owner 又发了一条新消息。

同一组输入，改前和当前的结果（实测，子用例 `live-claim/before-settle`）：

| 被停的 Turn 收尾回调结束时 | 改前（`c3c49914`） | 当前（`3df4690b`） |
| --- | --- | --- |
| 新消息 | pending，没有 Turn | 已被第二个 Turn 领取，Turn 在跑 |
| 被领取未确认的那条旧消息 | cancelled，没有执行 | cancelled，没有执行 |
| 让新消息跑起来还需要什么 | 重启（实测），或者再发第三条消息（源码判断） | 不需要 |
| 新消息最终执行次数 | 重启后 1 次 | 1 次 |
| Task | active，但没有任何协程或定时器会再来调度 | active，第二个 Turn 结束后回到 waiting_user |

改前的原因：T1 的回调把未确认的领取退回排队，这一项属于已关闭的 Round，排在新消息前面。`scheduleAgent` 看到队首属于已关闭的 Round，就取消这一轮的遗留项然后直接返回，不再看后面的项。这是回调里最后一次调度，之后没有别的触发。不带实时领取时队首就是新消息，所以不出问题。

改了什么（只有 `app/agents.go` 的 `scheduleAgent`）：

- 原来的函数体原样搬进 `scheduleAgentOnce`，多返回一个值：这一遍如果因为队首属于已关 Round 而只做了取消，就返回队首那条收信的 ID。
- `scheduleAgent` 持 `scheduleMu` 循环调用它。拿到这个 ID 就再来一遍，否则原样返回。锁在循环外只取一次，没有递归，也没有重入。
- 取消报错时把错误返回给调用方。改前是丢掉错误、当作成功返回。
- 同一条收信允许被取消两次。第三次读到它仍在队首，才在取消之前返回错误、结束循环。为什么是两次，见下面的 M1。
- 每一遍都重新做完整的检查：对账协作派发、看活跃 Turn、读 Agent、丢弃计费暂停的唤醒、选批次、读 Round。领取事务 `ClaimInboxAndCreateTurn` 没有改，store 没有改，状态规则没有改。

调用方能看到的变化：

- 以前拿到“没启动、没错误”的调用，现在可能直接拿到新一轮的 Turn。14 处调用里对结果有判断的几处（提交、首条消息、本地收信、计费恢复）拿到的是更准确的结果。
- 取消失败现在是一个返回的错误。提交入口会把它连同已落库的消息 ID 一起返回；群消息维护循环每秒记一条告警并重试；启动恢复记日志后继续。`afterTurnTerminal` 在第二阶段仍忽略调度的返回值（见第七阶段 `c8b1a750`，已补齐有界在线重试兜底）。

改前反例（一次性 overlay，把 `agents.go` 换回 `c3c49914` 的版本跑当前的测试文件，退出码 1）：

| 用例 | 改前代码下失败在哪 |
| --- | --- |
| `InputAfterStop/live-claim/before-settle` | 回调结束后的状态里没有第二个 Turn，新消息仍是 pending |
| `ConsecutiveClosedRounds` | 第三条消息的提交没有返回 Turn |
| `LeftoverCancelFailure/abort`、`/ignore` | 取消失败时调度返回的错误是 nil |

其余 5 个测试和 15 个子用例在改前代码下通过，整次运行 4.3 秒。三处都失败在状态或返回值断言上，没有靠等待超时。

### M1 第二次取消其实成功了，却被报成“没有进展”（复审发现，已修复，`b9087982`）

`3df4690b` 的规则是：取消之后队首还是同一条，就报错。复审（task-1162）指出有一种合法的先后顺序会被它误伤，实测复现如下。

1. 调度在 `scheduleMu` 下第一遍读队列，读到消息 X。X 所在的 Round 还开着，T1 在跑。
2. 调度去查活跃 Turn 之前：T1 实时领取了 X；owner 停止本轮，Round 关闭；T1 写入终态；owner 发了新消息 N。
3. 调度查不到活跃 Turn，看到队首 X 所在的 Round 已关，执行第一次取消。X 这时是 `claimed_in_turn`，取消改到 0 行。
4. T1 的回调把 X 退回 pending。
5. 调度第二遍读队列，队首仍是 X。

同一组输入，三个版本的结果（实测）：

| 第 5 步之后 | `93465299`（M1 修复前） | 当前（`b9087982`） |
| --- | --- | --- |
| 第二次取消 | 执行，X 被取消 | 执行，X 被取消 |
| 这次调度的返回 | 错误 `still pending after its cancel`，没有启动 Turn | N 的 Turn，已启动 |
| 新消息 N | 留给排在后面的调度去启动 | 由这次调度启动，执行一次 |
| 旧消息 X | cancelled，没有执行 | cancelled，没有执行 |

修复前的返回是假的：X 已经被取消了，调用方却收到“仍然 pending”的错误。复现里这次调度是直接调用的；如果它来自提交入口，提交会带着这个错误返回（源码判断）。

现在的规则：记住上一遍取消的队首，以及它是否已经连续出现过两次。同一条第二次出现时照常取消；连续第三次读到它，就不再取消，直接返回错误。依据是 X 只可能这样回来一次：第二次取消时它不可能又被领走，所以要么被取消，要么就是取消本身不起作用。取消报错仍然立即上返。静默不生效的取消仍然会结束循环，只是从报错前取消一次变成取消两次。

复现用到三个同步点，都不是新加的生产探针：调度里已有的测试钩子 `scheduleSnapshotHook`（卡在第 1、2 步之间），T1 回调读时钟的位置（卡住第 4 步），store 已有的语句观察器 `SetSQLQueryObserverForTest`（把第二遍读队列卡在第 3 步之后）。每个停点都核对了状态，第 3 步之后 X 确实仍是 `claimed_in_turn`。

联验范围和结果见“命令和结果”。

### D1 旧一轮迟到的回调改写 Main 状态（只影响显示，已修复，`384bac8e`）

T1 的回调无条件写 `task_agents.status`：T1 成功写 idle，失败写 failed，中断写 interrupted。只要回调比同一个 Agent 的下一个 Turn（T2）启动得晚，它就盖掉 T2 的状态。第一阶段只复现了 T2 还在跑的情况，这次补上了 T2 已经结束的情况。

- T2 还在跑：running 被改成 idle、failed 或 interrupted。T2 运行期间没有别的写入，一直错到 T2 结束。
- T2 已经结束：T2 的结局被 T1 的结局盖掉，一直错到这个 Agent 再起下一个 Turn。

需要 T1 的回调比 T2 的整个准备阶段还慢才会出现，正常情况下窗口很窄。这一列只有 Web 的 Agent 选择器在读（`web/src/task_agents.ts:317`、`task_composer.ts:58`），Go 代码里没有据此做决定的地方（源码检索，本阶段在 `561db7a3` 上重查过）。

同一组输入，改前和当前的结果（实测，`TestSchedulingHandoffLateCallbackKeepsAgentStatus`，6 个子用例）。T1 的终态已经落库，回调被卡在第一条语句之前；这时提交第二条消息，T2 启动。T1 成功或失败时 T2 和 T1 在同一轮，T1 被停止时 T2 在新一轮。

| T1 的结局 | 放行 T1 的回调时，T2 | 回调跑完后的 Main 状态：改前（`561db7a3`） | 当前 |
| --- | --- | --- | --- |
| succeeded | 在跑 | idle | running |
| succeeded | 已结束，failed | idle | failed |
| failed | 在跑 | failed | running |
| failed | 已结束，succeeded | failed | idle |
| interrupted | 在跑 | interrupted | running |
| interrupted | 已结束，succeeded | interrupted | idle |

六种情况里，Task、Round、Turn、两条收信的归属和状态改前改后完全相同，两条消息各执行一次。改前失败的只有 `main=` 这一行。

改了什么：

- store 新增 `UpdateTaskAgentStatusFromTurn`（`store/agents.go`）。一条 UPDATE，条件写在同一条语句里：传入的 Turn 是这个 Task 这个 Agent 自己的 Turn，并且这个 Agent 在这个 Task 里没有序号更大的 Turn。条件不成立时改到 0 行，返回 false。没有新表、新列、新索引。
- `afterTurnTerminal`，以及 `failTurn` 里故障转移建不出替补 Turn 的那个分支，改用它。写入的值没有变。
- 原来的 `UpdateTaskAgentStatus` 没动，还剩三处在用，见“代价、没测的和回退”。

条件为什么是“没有更新的 Turn”，不是“没有活跃 Turn”：T2 已经结束时库里没有活跃 Turn，按后一种写法 T1 仍然写得进去。上表第 2、4、6 行就是这种情况，变异也确认了（见“断言能抓住什么”第四张表）。这一点第一阶段只是推断，现在是实测。

判断和写入之间为什么没有空隙：两者是同一条语句。调度新建 Turn 走 `ClaimInboxAndCreateTurn`，同一个事务里插入 Turn、把 Agent 状态写成 queued。所以先后只有两种：T1 的写入先提交，随后被 T2 的 queued 盖掉；或者 T2 的事务先提交，T1 的写入改到 0 行。store 用例 `TestUpdateTaskAgentStatusFromTurnDecidesAfterAConcurrentTurnInsert` 把下一个 Turn 的插入停在一个还没提交的写事务里，这时发起 T1 的写入。它等到事务提交之后才执行，结果是没有写入，状态保持 queued。换成“先查一次、再无条件写”的两条语句，这个用例失败。

隔离（`TestUpdateTaskAgentStatusFromTurnIgnoresOtherAgentsAndTasks`）：别的 Agent 序号更大的 Turn、别的 Task 序号更大的 Turn，都不挡这次写入；写入不动别的 Agent 和别的 Task 的行；拿别的 Agent 的 Turn、别的 Task 的 Turn、不存在的 Turn 来写，都写不进去。

当前轮照常落状态：没有更新的 Turn 时，三个值都写得进去（`TestUpdateTaskAgentStatusFromTurnBelongsToLatestTurn`）。`InputOrder` 的 settled 子用例核对了 T1 成功后是 idle、失败后是 failed，`InputAfterStop` 的 after-settle 子用例核对了停止后是 interrupted。

### D3 崩溃恢复后，已完成 Turn 的收信行停在 claimed（已修复，`67b47331`）

第一阶段只测了普通 owner 消息，误以为停在 `claimed` 只是记账问题。第六阶段全仓清点了全部 13 处 `agent_inbox.status = 'claimed'` 读取点并实测后，确认它有真实行为影响：

- **协作兜底唤醒永久卡死（实测）**：`collaboration_fallback` 唤醒的 Main Turn 写入终态（`succeeded` 或 `failed`）后，若在 `afterTurnTerminal` 调 `MarkInboxBatchProcessed` 前崩溃重启，`wake` 收信行留在 `claimed`。`store/collaboration.go:400` 的 `outstandingFallbackWake` 将 `wake.status IN ('pending','claimed')` 视作仍待执行，导致 `ReconcileInterruptedCollaboration` 无法把 `collaboration_batches` 改为 `consumed`；`RoundsReadyToClose` 看到未消费批次也无法关闭 Round，Task 永久停在 `active`，连续重启也无法恢复。`store/collaboration.go:415` 的 `outstandingCollaborationResult` 存在同类问题。
- **停止取消误改已完成输入（源码核实）**：`InterruptRound` 调 `CancelPendingInboxForRound`（`store/agents.go:1476`），会把同 Round 内 `status IN ('pending','claimed','pending_collaboration')` 改为 `cancelled`，若该 Round 有已终态 Turn 遗留的 `claimed` 行会被误改写。

同一组输入，改前和当前的结果（实测，`TestResumePendingSettlesFallbackAfterTerminalWakeCrash` 与 `TestSchedulingHandoffRestartAtTerminalCommit`）：

| 终态落库后、回调前崩溃重启 | 改前（`6bc99f5c`） | 当前（`67b47331`） |
| --- | --- | --- |
| 协作兜底唤醒 Main Turn（`succeeded` / `failed`） | `wake_inbox=claimed`，`batch=fallback`，`round=running`，`task=active`（重复重启仍卡死） | `wake_inbox=processed`，`batch=consumed`，`round=completed/failed`，`task=waiting_user/failed`，不新建多余 Turn |
| 普通 owner 消息 Turn（`queued=false/true`） | `first input` 停在 `claimed` | `first input` 补成 `processed`，不重跑，排队消息执行 1 次 |

改了什么（只改 `store/recovery.go`）：

- 在 `RecoverInterrupted` 中，紧跟在“将本次被中断活跃 Turn 的 `claimed` 行退回 `pending`”之后，执行一条带严格绑定条件的 `recoverTerminalClaimedInboxSQL`：仅当 `status='claimed' AND batch_id>''`，且在同一 `(round_id, task_id, agent_id, inbox_batch_id)` 上存在已终态 Turn（`succeeded`/`failed`/`interrupted`/`blocked`）且不存在同批次活跃 Turn 时，补齐 `status='processed', processed_at=finishedAt`。其中 `NOT EXISTS (active)` 在 `RecoverInterrupted` 内属于防御性守卫（前序语句已中断所有活跃 Turn 并将本次中断的批次退回 `pending`）。
- 绝不无条件批量修改历史或孤儿 `claimed` 行：`batch_id=''`、无对应 Turn 的孤儿 `batch_id`、跨 Task/跨 Agent/跨 Round 碰撞的 `claimed` 行均保持原状；同一批次存在前次 `failed` 尝试加在跑重试 Turn 时仍中断并退回 `pending`（`TestRecoverInterruptedMarksTerminalTurnClaimedInboxProcessed`、`897b7f3d` 实测）。
- 不新增表、列或索引，复用 `idx_agent_inbox_batch`、`idx_turns_agent` 与 `idx_turns_one_active_agent`（查询计划见“命令和结果”）。

### D4 终态落库到回调之间点“完成”会被接受，排队消息被留下（已修复，`f4566df8`、`132c3310`）

Turn 运行中点完成会被拒，这是对的。改前，在 T1 终态已落库、回调还没调度时，库里没有活跃 Turn，完成被接受。此时如果有消息排在 T1 后面（或 T1 刚实时领取、尚未确认的消息即将被回调退回排队），它既不执行也不取消：Task 变成 completed，Round 还是 running，收信还是 pending。重开后它仍然没有 Turn，要等下一条消息才一起送达（实测）。每次重启会为它打一条 `resume pending agent inbox` 日志（源码判断）。

同一组输入，改前和当前的结果（实测，`TestSchedulingHandoffCompleteAndReopen`、`TestSchedulingHandoffCompleteRefusesUnconfirmedLiveClaim`）：

| T1 终态已落库、回调被卡住时点完成 | 改前（`4e1ff167`） | 当前（`f4566df8`） |
| --- | --- | --- |
| 普通排队消息在未关闭 Round | 返回 nil，Task 变 completed，消息停在 pending | 返回 `store.ErrPendingInbox`（HTTP 409 `pending_inbox_exists`），Task 仍 active，消息保持 pending |
| 未确认实时领取（`claimed_in_turn`）在未关闭 Round | 返回 nil，回调后退回 pending 滞留 | 返回 `store.ErrPendingInbox`，回调退回 pending 后由 T2 执行 1 次 |
| 宠物审核完成入口（`PetCompleteTaskWithDecision`） | 返回 nil，写入 `review_decision_json` | 返回 `store.ErrPendingInbox`，状态和 `review_decision_json` 均不变 |
| 放行回调、T2 执行完后再点完成 | N/A | 成功，Task 变 completed，两条消息各执行 1 次 |

改了什么：

- `store/errors.go` 新增 `ErrPendingInbox`。
- `store/tasks.go` 新增 `runnablePendingInboxSQL`，把“未关闭 Round 的待执行输入”直接拼进受守卫完成（`guardNoActiveTurn && to == domain.TaskCompleted`）的那条 `UPDATE tasks` 语句里：
  - 未关闭 Round（`round.status NOT IN ('completed','failed','interrupted')`）中 `status='pending'` 的收信；
  - 未关闭 Round 中 `target_agent_id='main'` 且 `status='pending_collaboration'` 的子 Agent 协作结果（`132c3310` 补齐，对应 1169 复审 S1：子 Agent 终态写入结果后、在 `armCollaborationWake` 的 350 毫秒合并等待窗口内无活跃 Turn 也尚未生成 `pending` 的 `collaboration_fallback` 行，不拦截会导致 `CompleteTask` 先放行随后滞留唤醒）；
  - 未关闭 Round 中 `delivered_turn_id<>''` 且会被 `RequeueClaimedInboxForTurn` 退回排队的行：`status='claimed_in_turn'`（排除 `source_kind='pet_wake'` 且 `cancel_on_rollback=1` 的已取消回滚行；`132c3310` 修复 1169 复审 M1，将原 `NOT (source_kind='pet_wake' AND json_extract(...)=1)` 改为 `source_kind<>'pet_wake' OR CASE WHEN json_valid(payload_json) THEN json_extract(payload_json,'$.cancel_on_rollback') END IS NOT 1`，消除缺失该键时的 SQL 三值逻辑 `NULL` 放行漏洞，并防御空串或非 JSON `payload_json` 报错）或 `status='delivered_in_turn' AND source_kind IN ('agent_result','agent_error')`。
  - 语句改到 0 行时，先查是否有活跃 Turn（有则返回 `ErrActiveTurn`），再查是否仍有上述待执行输入（有则返回 `ErrPendingInbox`），否则返回并发状态变化错误。
  - 无守卫的底层 `UpdateTaskStatus`（`guardNoActiveTurn=false`，生产代码中无任何置 `completed` 的调用）保持原行为，让 `TestClaimInboxAndCreateTurnRejectsTerminalTask` 和 `TestClaimInboxAndCreateTurnRacesTerminalTransition` 继续独立验证 `ClaimInboxAndCreateTurn` 的兜底防线。
- `httpapi/task_handlers.go` 的 `completeTask` 将 `store.ErrPendingInbox` 映射为 HTTP `409 Conflict` + `pending_inbox_exists`。
- 所有生产完成入口（Web HTTP、Channel `status_change`、Pet `PetCompleteTask*`、store `CompleteTask*`）都汇流到 `CompleteTaskWithChannel`，不改 schema、不新增索引、不静默取消或删除任何用户输入。

哪些情况仍然允许完成（`TestCompleteTaskAllowsRetiredAndClosedRoundInbox`、12 个子用例实测）：

- 正常 `waiting_user` / `failed` 关单（无收信或仅有 `processed` 收信）；
- 仅有 `cancelled` 收信、`claimed` 收信（含 D3 崩溃恢复后已完成 Turn 滞留的 `claimed` 行）、已确认投递的普通 `delivered_in_turn` 收信、已标记取消回滚（`cancel_on_rollback=1`）的 `pet_wake` `claimed_in_turn`；
- 已关闭 Round（`completed`、`failed`、`interrupted`）里的 `pending`、`pending_collaboration` 或 `claimed_in_turn` 遗留项；
- 其他 Task 有 pending 收信不影响本 Task 完成。

为什么不会出现“先查再写”竞态：检查和 `UPDATE tasks` 在同一条语句内执行，与 `enqueueUserMessage` 的写事务严格串行化。`TestCompleteTaskDecidesAfterAConcurrentPendingInboxInsert` 在未提交的写事务中向 `active` Task 的未关闭 Round 插入 `pending` 收信，并发调用完成会等到提交后才判定并返回 `ErrPendingInbox`；`TestSchedulingHandoffCompleteAndSubmitRace` 并发提交与完成 12 轮严格二选一。

## 重复判断和试点结论

同一个业务判断出现在多处的有五组。前两组用单层变异和组合变异确认过。

| 判断 | 出现的位置 | 证据 |
| --- | --- | --- |
| 这个 Agent 已有活跃 Turn，不再启动 | app 预检 `agents.go:1082`；store 事务内复核 `store/agents.go:1244`；同一 Round 内的部分唯一索引 `idx_turns_one_active_agent` | 只去掉 app 预检或只去掉 store 复核，本文件都全过。两层都去掉，由唯一索引报错拦下。索引只管同一轮，跨轮（停止后的新一轮）只靠前两层 |
| Task 已结束，拒收输入 | app 预检 `service.go:1229`；store 入队事务 `store/agents.go:523`；领取事务 `store/agents.go:1233` | 去掉 app 预检全过，错误文案相同。两处对 blocked 的例外写法不一样：app 对 Web owner 放行任何 blocked，store 只放行准备中断的 blocked |
| 已关闭 Round 的遗留输入要取消 | `scheduleAgent`（`agents.go:1100`）、`scheduleMainAfterAgentResult`（`agents.go:1735`）、`interruptRound` 两处（`service.go:1423`、`1447`） | 四处各管一个时机。`scheduleAgent` 这处改前取消后不继续，是 D2 的原因；当前取消后接着调度 |
| 这一轮能不能关 | `closeRoundLocked`（所有 Turn 已结束）；`settleRoundSQL`；`readyToCloseSQL` | 源码判断。后两条 SQL 的注释要求启动恢复和入队保持一致 |
| Turn 结局对应的 Agent 状态 | `afterTurnTerminal`、`failTurn` 的故障转移失败分支 | 源码判断，两处各两三行。D1 修复后两处都走 `store.UpdateTaskAgentStatusFromTurn`，各自决定写哪个值 |

任务允许的试点是“只在 app 内、纯调度判断重复、原语义下收拢”。这五组都不满足。

- 前两组是 app 预检加 store 复核。store 的复核按要求必须保留。app 的预检去掉后测试虽然全过，但它不只是提前返回：没有它，`scheduleAgent` 会在 Turn 运行期间就去取消已关闭 Round 的遗留项、丢弃计费暂停的唤醒；提交入口会在输入被拒之前先取消 Main 的结果合并定时器（源码判断）。去掉它会改变副作用的时机，不算原语义。
- 第三组可以收拢成“调度器统一清掉已关闭 Round 的遗留项再继续”，但这正是 D2 的修复，属于行为变化，不算试点。它已经作为修复单独提交。
- 第四组跨 app 和 store。第五组只有几行，抽出来只增加一层转发。

所以这五组的写法都保留现状。D2 修完之后，“遗留项取消后是否还要调度”只在 `scheduleAgent` 一处回答。另外三处取消（`scheduleMainAfterAgentResult`、`interruptRound` 两处）没有动。

## 断言能抓住什么：变异反例

每个变异是一次性 overlay，替换一处生产代码后跑本文件全部用例。“抓住”指对应用例因状态或返回值断言失败，没有靠超时。

第一张表是第一阶段在 `8cb40206` 上做的，当时测试文件是 6 个测试，修复后没有重跑。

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

第二张表针对 D2 的修复本身，在 `3df4690b` 上做，每个变异退出码都是 1。M1 修复后这张表由第三张表取代。

| 对修复后 `scheduleAgent` 的变异 | 由哪里发现 |
| --- | --- |
| 取消后不再继续（换回改前的函数） | 见 D2 一节的改前反例，3 个用例失败 |
| 只多看一遍，清掉一轮遗留后遇到第二轮就停 | `ConsecutiveClosedRounds`：提交没有返回 Turn；`LeftoverCancelFailure/ignore`：错误是 nil |
| 取消报错时不上返，直接结束 | `LeftoverCancelFailure/abort`：错误是 nil |
| 取消报错时不上返，当作已清掉继续 | `LeftoverCancelFailure/abort`：返回的是“没有进展”的错误，不是取消本身的错误 |
| 去掉“没有进展就报错” | `LeftoverCancelFailure/ignore`：循环一直转到回调的 5 秒期限用完才停，随后关 Round 的回执没写完，状态断言失败。这一条是靠期限到了才显形的，用例多花约 5 秒 |

第三张表在 `b9087982` 上做，针对“同一队首允许取消两次”的写法。每个变异退出码都是 1，都编译通过。

| 对 `b9087982` 的 `scheduleAgent` 的变异 | 由哪里发现 |
| --- | --- |
| 换回 `93465299` 的函数（第一次重复就报错，报在取消之后） | `LiveClaimReturnsBetweenCancels`：调度返回了错误。只有这 1 个用例失败 |
| 第一次重复就拒绝（报在取消之前） | `LiveClaimReturnsBetweenCancels`：调度返回了错误；`LeftoverCancelFailure/ignore`：每次调度只取消了 1 次 |
| 第三次取消之后才报错 | `LeftoverCancelFailure/ignore`：一次调度取消了 3 次 |
| 永不拒绝 | `LeftoverCancelFailure/ignore`：循环转到回调的 5 秒期限用完才停，随后状态断言失败。靠期限显形，用例多花约 5 秒 |
| 只多看一遍，清掉一轮遗留后就停 | `ConsecutiveClosedRounds`、`LeftoverCancelFailure/ignore`、`LiveClaimReturnsBetweenCancels` 三处 |
| 取消报错时不上返，直接结束 | `LeftoverCancelFailure/abort`：错误是 nil |
| 取消报错时不上返，当作已清掉继续 | `LeftoverCancelFailure/abort`：返回的是“两次取消后仍在”的错误，不是取消本身的错误 |

第四张表在 `384bac8e` 上做，针对 D1 的条件写入和调用点。每个变异都是一次性 overlay，退出码均为 1。

| 对 `384bac8e` 的变异 | 由哪里发现 |
| --- | --- |
| `app/agents.go`、`app/service.go` 换回基线 `561db7a3`（回调无条件写） | `TestSchedulingHandoffLateCallbackKeepsAgentStatus` 全部 6 个子用例均失败在 `main=` 状态行，其余 8 个交接测试通过 |
| 条件从“没有更新的 Turn”改为“没有活跃的更新 Turn”（`s2-active-newer-only`） | `TestSchedulingHandoffLateCallbackKeepsAgentStatus` 的 3 个 `newer-finished` 子用例与 `TestUpdateTaskAgentStatusFromTurnBelongsToLatestTurn` 的 9 个终态新 Turn 子用例全部失败 |
| 拆成“先查是否最新、再无条件写”两条语句（`s7-check-then-write`） | `TestUpdateTaskAgentStatusFromTurnDecidesAfterAConcurrentTurnInsert` 失败：在未提交的新 Turn 事务之前查到自己仍是最新，随后把 `queued` 覆写成 `idle` |

第五张表在 `f4566df8` 上做，针对 D4 的原子完成守卫和边界过滤。每个变异都是一次性 overlay，均编译通过、退出码为 1。

| 对 `f4566df8` 的变异 | 由哪里发现 |
| --- | --- |
| `store/tasks.go`、`httpapi/task_handlers.go` 换回基线 `4e1ff167`（去掉完成时的待执行输入检查与 409 映射） | `TestSchedulingHandoffCompleteAndReopen`、`TestSchedulingHandoffCompleteRefusesUnconfirmedLiveClaim` 失败（返回 nil 而非 `ErrPendingInbox`）；`TestCompleteTaskEndpointReturnsConflictOnPendingInbox` 失败（返回 200 而非 409）；其余 9 个交接测试通过 |
| 只做 `app/service.go` 预检（`PendingInboxCount`），去掉 `store/tasks.go` 的事务内守卫（`mut4clean`） | `TestCompleteTaskRefusesPendingAndLiveClaimInOpenRound` 4 个子用例与 `TestCompleteTaskDecidesAfterAConcurrentPendingInboxInsert` 失败；`TestSchedulingHandoffCompleteAndReopen` 在运行中误报 `ErrPendingInbox` 而非 `ErrActiveTurn`；`TestSchedulingHandoffCompleteRefusesUnconfirmedLiveClaim` 失败；HTTP 测试在 Round 关闭后仍返回 409 |
| 在 `store/tasks.go` 拆成“先查 `hasRunnablePendingInbox`，再无条件 UPDATE”（`mut1`） | `TestCompleteTaskDecidesAfterAConcurrentPendingInboxInsert` 失败：在未提交的入队事务提交前查到无 pending，随后仍把 Task 写成 completed |
| 去掉 `round.status NOT IN ('completed','failed','interrupted')` 过滤（`mut2`） | `TestCompleteTaskAllowsRetiredAndClosedRoundInbox` 的 3 个已关闭 Round 遗留项子用例（`completed`/`failed`/`interrupted`）全部失败 |
| 去掉未确认实时领取分支，只查 `status='pending'`（`mut3`） | `TestSchedulingHandoffCompleteRefusesUnconfirmedLiveClaim` 失败（返回 nil 而非 `ErrPendingInbox`） |

第六张表在 `67b47331` 上做，针对 D3 在 `RecoverInterrupted` 中的精准补账逻辑。每个变异都是一次性 overlay，均编译通过、退出码为 1。

| 对 `67b47331` 的变异 | 由哪里发现 |
| --- | --- |
| `store/recovery.go` 换回基线 `6bc99f5c`（去掉终态 `claimed` 补账） | `TestResumePendingSettlesFallbackAfterTerminalWakeCrash`（`succeeded`/`failed`）失败在 `batch=fallback`；`TestSchedulingHandoffRestartAtTerminalCommit` 失败在 `first input=claimed`；其余 10 个交接测试通过 |
| 改为无条件批量 `UPDATE agent_inbox SET status='processed' WHERE status='claimed'`（`mut1`） | `TestRecoverInterruptedMarksTerminalTurnClaimedInboxProcessed` 全部 4 个子用例失败：空 `batch_id`、孤儿 `batch_id`、跨 Agent、跨 Task 的 `claimed` 行均被误改 |
| 把 `recoverTerminalClaimedInboxSQL` 挪到“重排本次被中断活跃 Turn 的 `claimed` 行”之前（`mut2`） | `TestRecoverInterruptedMarksTerminalTurnClaimedInboxProcessed` 全部 4 个子用例失败：被中断 Turn 的输入被误标为 `processed`（`RequeuedInboxItems=0` 而非 `1`） |

## 命令和结果

bu2，Go 1.27.4，`GOMAXPROCS=2`，在仓库根执行。`TMPDIR` 和 `GOTMPDIR` 指向每轮独享的临时目录，收尾时核对后删除。

### 第一阶段（`8cb40206`，改前）

全部退出 0。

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

变异和候选修复用下面的形式逐个跑，`$S` 是当轮 scratch，overlay 不随提交保留。

```sh
go test -p 2 -parallel 2 -count=1 -overlay "$S/mut/<名称>/overlay.json" -run '^TestSchedulingHandoff' ./internal/app
```

### 第二阶段（D2 修复，`3df4690b` 的内容）

五组用例的 `-run` 模式：

```sh
LINE='^TestSchedulingHandoff'
INT='^Test(InterruptRound.*|InterruptTurn.*|ScheduleMainAfterAgentResult.*|RetryTurnRejectsRoundClosedBeforeInsert|ShutdownCancelWindowLeavesQueuedOwnerMessageRecoverable|UserInterruptStillSettlesAndConsumesQueuedOwnerMessage)$'
PET='^Test(PetRound.*|ClaudeBillingPausesAutomaticWakesUntilExplicitRecovery)$'
REC='^Test(ResumePending.*|StartupSettlesFallbackWithMissingFailedChildResult)$'
NEAR='^Test(LiveInboxScheduleAgentRendersOnlyClaimedSnapshotItems|SubmitMessage(AcceptsLiveInboxDeliveryOfSnapshotItem|StillRejectsNonLiveInboxConflict)|OnboardingTaskStartLocksPermissionsUntilFirstTurn|PetAutoResumesCommittedWakeWithoutTakingAnotherSlot|CompleteTask.*|NoReplyAfterChannelCloseout|MessagesQueueWhileAgentIsBusy|ClaudeTurnLiveInbox.*|SelectInboxBatchSplitsGroupSources)$'
GROUP='^Test(FeishuGroup.*|FeishuMentionRepairsMetadataOnlyGroup)$'
```

每条命令都带 `go test -p 2 -parallel 2 -v`，串行执行。通过数是顶层测试数，按 `-v` 输出逐个核对过测试名：`INT` 与 `interrupt_round_test.go`、`interrupt_turn_test.go` 两个文件的全部 21 个测试一致，`REC` 与 `recovery_collaboration_test.go` 的全部 13 个一致，`PET` 是全部 31 个 `TestPetRound*` 加 1 个计费暂停用例。

| 命令 | 退出码 | 通过 / 失败 | 用时 |
| --- | --- | --- | --- |
| `-count=1 -run "$LINE" ./internal/app` | 0 | 8 / 0（子用例 18） | 4.9 秒 |
| `-count=20 -run "$LINE" ./internal/app` | 0 | 160 / 0 | 97 秒 |
| `-count=1 -run "$INT" ./internal/app` | 0 | 21 / 0 | 2.7 秒 |
| `-count=1 -timeout 20m -run "$PET" ./internal/app` | 0 | 32 / 0 | 81 秒 |
| `-count=1 -run "$REC" ./internal/app` | 0 | 13 / 0 | 1.0 秒 |
| `-count=1 -run "$NEAR" ./internal/app` | 0 | 13 / 0 | 3.2 秒 |
| `-count=1 -timeout 20m -run "$GROUP" ./internal/channel` | 0 | 8 / 0 | 2.0 秒 |
| `-race -count=5 -timeout 20m -run "$LINE" ./internal/app` | 0 | 40 / 0 | 202 秒 |
| `-race -count=1 -timeout 20m -run "$INT" ./internal/app` | 0 | 21 / 0 | 28 秒 |
| `-race -count=1 -timeout 20m -run` `$REC` 与 `$NEAR` 合并 `./internal/app` | 0 | 26 / 0 | 49 秒 |
| `-race -count=1 -timeout 30m -run "$PET" ./internal/app` | 0 | 32 / 0 | 249 秒 |
| `-race -count=1 -timeout 20m -run "$GROUP" ./internal/channel` | 0 | 8 / 0 | 24 秒 |
| `go vet ./internal/app` | 0 | | |
| `gofmt -l internal/app`（输出为空） | 0 | | |
| `git diff --check HEAD` | 0 | | |
| 提交后在 `3df4690b` 上重跑第一条 | 0 | 8 / 0（子用例 18） | |

带竞态检测的各组没有报告数据竞争。超时参数只是给慢的竞态构建留的整体上限，没有改任何用例内部的等待时间。

下面的命中探针也是在 `3df4690b` 上量的，M1 修复后没有重量。

**这些用例里哪些真的走到了改动的分支。** 用一次性探针（overlay 在“清掉遗留后再来一遍”和群调度入口各打一行日志，`-parallel 1` 按测试名归属）量过：

| 用例组 | 走到“清遗留后继续”的次数 | 走到 `ScheduleChannelGroupInbox` 的次数 |
| --- | --- | --- |
| 本线 | 10（停止带实时领取的两个子用例各 1，连续旧轮 2，取消失败两个子用例 1 和 5） | 8（都在取消失败用例里） |
| interrupt | 2（`TestInterruptRoundDoesNotReviveClaimedInTurn`、`TestInterruptRoundFastPathCancelsPendingInbox`） | 0 |
| 宠物轮次和计费暂停 | 0 | 0 |
| 协作恢复 | 0 | 0 |
| 相邻用例 | 0 | 0 |
| channel 群消息 | 0 | 0 |

也就是说：宠物、协作恢复、相邻和群消息这四组证明的是改动没有碰坏它们各自的流程，它们本身不经过新分支。已有的群消息用例没有一个调用到 `ScheduleChannelGroupInbox`，这个入口在清遗留场景下只由本线新增的用例覆盖。

没有跑 app 整包、channel 整包、store、httpapi 和全仓测试。

### 第三阶段（M1 修复，`b9087982` 的内容）

按复审后的安排只跑本线、interrupt 和相邻用例，没有重跑宠物、协作恢复和 channel 群消息三组，也没有在前移后的 main 上试合。模式同第二阶段，每条都带 `go test -p 2 -parallel 2 -v`，串行执行。

| 命令 | 退出码 | 通过 / 失败 | 用时 |
| --- | --- | --- | --- |
| `-count=1 -run "$LINE" ./internal/app` | 0 | 9 / 0（子用例 18） | 5.4 秒 |
| `-count=20 -run "$LINE" ./internal/app` | 0 | 180 / 0 | 99 秒 |
| `-count=1 -run "$INT" ./internal/app` | 0 | 21 / 0 | 2.3 秒 |
| `-count=1 -run "$NEAR" ./internal/app` | 0 | 13 / 0 | 3.3 秒 |
| `-race -count=5 -timeout 20m -run "$LINE" ./internal/app` | 0 | 45 / 0 | 201 秒 |
| `-race -count=1 -timeout 20m -run "$INT" ./internal/app` | 0 | 21 / 0 | 27 秒 |
| `go vet ./internal/app` | 0 | | |
| `gofmt -l internal/app`（输出为空） | 0 | | |
| `git diff --check HEAD` | 0 | | |
| 提交后在 `b9087982` 上重跑第一条 | 0 | 9 / 0（子用例 18） | |
| 把 `agents.go` 换回 `93465299` 的版本跑第一条（旧版反例） | 1 | 8 / 1 | 5.5 秒 |

旧版反例里唯一失败的是 `TestSchedulingHandoffLiveClaimReturnsBetweenCancels`，失败在调度返回值的断言上：`err=inbox item … of a closed round is still pending after its cancel`。`INT` 的 21 个测试名与两个 interrupt 文件逐个对过。带竞态检测的两组没有报告数据竞争。

### 第四阶段（D1 修复，`384bac8e` 的内容）

bu2，`GOMAXPROCS=4`，每条命令都带 `go test -p 4 -parallel 4 -count=1 -v`，串行执行。`TMPDIR` 和 `GOTMPDIR` 指向本轮独享临时目录，收尾核对后删除。

新增两组 `-run` 模式：

```sh
STORE='^Test(UpdateTaskAgentStatusFromTurn.*|ClaimInboxAndCreateTurn.*|CreateAgentTurn.*|RecoverInterrupted.*|.*TaskAgent.*|InterruptRound.*|SettleRound.*|FinishRound.*)$'
# FB 为 internal/app 中 35 个 failover 与冷却用例
```

| 命令 | 退出码 | 通过 / 失败 | 用时 |
| --- | --- | --- | --- |
| 改前反例：overlay 把 `app/agents.go`、`app/service.go` 换回 `561db7a3` 跑 `-run "$LINE" ./internal/app` | 1 | 8 / 1（`LateCallbackKeepsAgentStatus` 6 个子用例全败在 `main=`） | 6 秒 |
| `-run "$LINE" ./internal/app` | 0 | 9 / 0（含 24 个子用例，共 33 项 PASS） | 7 秒 |
| `-run "$INT" ./internal/app` | 0 | 21 / 0 | 5 秒 |
| `-run "$REC" ./internal/app` | 0 | 13 / 0 | 1 秒 |
| `-run "$NEAR" ./internal/app` | 0 | 13 / 0 | 4 秒 |
| `-timeout 20m -run "$FB" ./internal/app` | 0 | 35 / 0 | 16 秒 |
| `-timeout 20m -run "$PET" ./internal/app` | 0 | 32 / 0 | 77 秒 |
| `-timeout 20m -run "$STORE" ./internal/store` | 0 | 18 / 0（含新加 3 个测试、18 个子用例） | 7 秒 |
| `-race -timeout 20m -run "$LINE" ./internal/app` | 0 | 9 / 0（0 数据竞争） | 59 秒 |
| `-race -timeout 20m -run '^TestUpdateTaskAgentStatusFromTurn' ./internal/store` | 0 | 3 / 0（0 数据竞争） | 21 秒 |
| `-race -timeout 20m -run "$INT" ./internal/app` | 0 | 21 / 0（0 数据竞争） | 29 秒 |
| `-race -timeout 20m -run "$REC" ./internal/app` | 0 | 13 / 0（0 数据竞争） | 18 秒 |
| `-race -timeout 20m -run "$NEAR" ./internal/app` | 0 | 13 / 0（0 数据竞争） | 48 秒 |
| `go vet ./internal/store ./internal/app` | 0 | | |
| `gofmt -l internal/store/agents.go internal/store/task_agent_status_test.go internal/app/agents.go internal/app/service.go internal/app/task_scheduling_handoff_test.go`（输出为空） | 0 | | |
| `git diff --check` | 0 | | |

查询计划实测（一次性 overlay 跑 `EXPLAIN QUERY PLAN`）：

```text
SEARCH task_agents USING INDEX sqlite_autoindex_task_agents_1 (task_id=? AND agent_id=?)
CORRELATED SCALAR SUBQUERY 2
  SEARCH own USING INDEX sqlite_autoindex_turns_1 (id=?)
  CORRELATED SCALAR SUBQUERY 1
    SEARCH newer USING COVERING INDEX idx_turns_agent (task_id=? AND agent_id=? AND sequence>?)
```

未跑整仓测试、组合测试、`./internal/channel`、前端测试及真实后端测试。

### 第五阶段（D4 修复，`f4566df8` 的内容）

bu2，`GOMAXPROCS=4`，每条命令都带 `go test -p 4 -parallel 4 -count=1 -v`，串行执行。`TMPDIR` 和 `GOTMPDIR` 指向本轮独享临时目录（`/srv/build/users/kaikai/tmp-for-build/t1167c`），收尾核对后删除。

| 命令 | 退出码 | 通过 / 失败 | 用时 |
| --- | --- | --- | --- |
| 改前反例：overlay 把 `store/tasks.go`、`httpapi/task_handlers.go` 换回 `4e1ff167` 跑 `-run '^TestSchedulingHandoff' ./internal/app` | 1 | 9 / 2（`CompleteAndReopen`、`CompleteRefusesUnconfirmedLiveClaim` 均返回 nil 而非 `ErrPendingInbox`） | 6 秒 |
| 改前反例：同上 overlay 跑 `-run '^TestCompleteTaskEndpointReturnsConflictOnPendingInbox$' ./internal/httpapi` | 1 | 0 / 1（返回 200 而非 409） | 1 秒 |
| `-run '^TestSchedulingHandoff' ./internal/app` | 0 | 11 / 0（含 24 个子用例，共 35 项 PASS） | 8 秒 |
| `-timeout 20m -run "$COMPLETE" ./internal/app`（含 `CompleteTask*`、Pet 审核完成门禁、`MessagesQueueWhileAgentIsBusy`） | 0 | 12 / 0（共 24 项 PASS） | 6 秒 |
| `-run "$INT" ./internal/app` | 0 | 21 / 0 | 4 秒 |
| `-run "$REC" ./internal/app` | 0 | 13 / 0 | 2 秒 |
| `-run "$NEAR" ./internal/app` | 0 | 13 / 0 | 4 秒 |
| `-timeout 20m -run "$STORE" ./internal/store`（含 `CompleteTask*`、`TaskReviewDecision*`、`ClaimInboxAndCreateTurn*`、`UpdateTaskAgentStatusFromTurn*`、`RecoverInterrupted*`、`ChannelProjection*` 等） | 0 | 31 / 0（共 85 项 PASS） | 24 秒 |
| `-timeout 20m -run "$HTTPAPI" ./internal/httpapi`（含 `CompleteTaskEndpoint`、`CompletedTaskRejectsEdits`、`TaskLifecycle`、`PetMCPTaskStatus`、`ChannelMultiSourceFinished`） | 0 | 5 / 0 | 15 秒 |
| `-race -timeout 20m -run '^TestSchedulingHandoff' ./internal/app` | 0 | 11 / 0（0 数据竞争） | 94 秒 |
| `-race -timeout 20m -run '^TestCompleteTask' ./internal/app` | 0 | 2 / 0（0 数据竞争） | 18 秒 |
| `-race -timeout 20m -run '^TestCompleteTask' ./internal/store` | 0 | 4 / 0（0 数据竞争） | 33 秒 |
| `-race -timeout 20m -run "$INT" ./internal/app` | 0 | 21 / 0（0 数据竞争） | 31 秒 |
| `-race -timeout 20m -run "$REC" ./internal/app` | 0 | 13 / 0（0 数据竞争） | 18 秒 |
| `-race -timeout 20m -run '^TestCompleteTaskEndpointReturnsConflictOnPendingInbox$' ./internal/httpapi` | 0 | 1 / 0（0 数据竞争） | 30 秒 |
| `go vet ./internal/store ./internal/app ./internal/httpapi` | 0 | | |
| `gofmt -l`（本阶段全部 9 个改动 Go 文件，输出为空） | 0 | | |
| `git diff --check 4e1ff167..HEAD` | 0 | | |

查询计划实测（固化在 `TestCompleteTaskPendingGuardQueryPlanUsesIndexes`，`132c3310` 更新后无全表 `SCAN`）：

```text
SEARCH tasks USING INDEX sqlite_autoindex_tasks_1 (id=?)
SCALAR SUBQUERY 1
  SEARCH turns USING INDEX idx_turns_agent (task_id=?)
SCALAR SUBQUERY 2
  SEARCH inbox USING INDEX idx_agent_inbox_pending_task (task_id=?)
  SEARCH round USING INDEX sqlite_autoindex_task_rounds_1 (id=?)
SCALAR SUBQUERY 3
  SEARCH inbox USING INDEX idx_agent_inbox_pending (task_id=? AND target_agent_id=? AND status=?)
  SEARCH round USING INDEX sqlite_autoindex_task_rounds_1 (id=?)
SCALAR SUBQUERY 4
  SEARCH round USING INDEX idx_rounds_task (task_id=?)
  SEARCH turn USING INDEX idx_turns_round (round_id=?)
  SEARCH inbox USING INDEX idx_agent_inbox_injected (delivered_turn_id=?)
```

`132c3310` 复审增量验证（`TMPDIR`/`GOTMPDIR` 指向 `/srv/build/users/kaikai/tmp-for-build/t1167d`，`GOMAXPROCS=4`，`go test -p 4 -parallel 4 -count=1`）：

- 改前反例（overlay 把 `store/tasks.go` 换回 `e30e9d05` 跑 `TestCompleteTaskRefusesPendingAndLiveClaimInOpenRound`）：退出码 `1`，5 个子用例失败（`pending-collaboration-in-running-round`、`claimed-in-turn-pet-wake-empty-object`、`claimed-in-turn-pet-wake-task-status` 返回 `nil`；`claimed-in-turn-pet-wake-empty-string-payload`、`claimed-in-turn-pet-wake-invalid-json-payload` 报 `SQL logic error: malformed JSON (1)`）。
- 改后通过：`./internal/store` `^TestCompleteTask` 普通（4/0，23 子用例）与 `-race`（4/0，0 数据竞争）、`./internal/app` `^TestSchedulingHandoff`（11/0）、`^TestCompleteTask`（2/0）、`ResumePending`/`MultiAgentFallback`、`./internal/httpapi` `^TestCompleteTaskEndpointReturnsConflictOnPendingInbox$`（1/0），以及 `go vet ./internal/store ./internal/app ./internal/httpapi`、`gofmt -l` 与 `git diff --check e30e9d05..HEAD`。

未跑整仓测试、组合测试、`./internal/channel`、前端测试及真实后端测试。

### 第六阶段（D3 修复，`67b47331` 的内容）

bu2，`GOMAXPROCS=4`，每条命令都带 `go test -p 4 -parallel 4 -count=1 -v`，串行执行。`TMPDIR` 和 `GOTMPDIR` 指向本轮独享临时目录（`/srv/build/users/kaikai/tmp-for-build/t1167e`），收尾核对后删除。

| 命令 | 退出码 | 通过 / 失败 | 用时 |
| --- | --- | --- | --- |
| 改前反例：overlay 把 `store/recovery.go` 换回 `6bc99f5c` 跑 `TestResumePendingSettlesFallbackAfterTerminalWakeCrash` (`./internal/app`) | 1 | 0 / 1（`succeeded`、`failed` 均卡在 `batch=fallback`） | 1 秒 |
| 改前反例：同上 overlay 跑 `^TestSchedulingHandoff` (`./internal/app`) | 1 | 10 / 1（仅 `RestartAtTerminalCommit` 失败在 `first input=claimed`） | 6 秒 |
| `-run '^TestSchedulingHandoff' ./internal/app` | 0 | 11 / 0（共 35 项 PASS） | 7 秒 |
| `-timeout 20m -run '^Test(ResumePending.*|StartupSettlesFallbackWithMissingFailedChildResult|MultiAgentFallback.*)$' ./internal/app` | 0 | 17 / 0（共 33 项 PASS） | 4 秒 |
| `-run "$INT" ./internal/app` | 0 | 21 / 0 | 4 秒 |
| `-run "$NEAR" ./internal/app` | 0 | 13 / 0 | 4 秒 |
| `-timeout 20m -run '^Test(Recover.*|CompleteTask.*|ClaimInboxAndCreateTurn.*|UpdateTaskAgentStatusFromTurn.*|.*Collaboration.*|InterruptRound.*|SettleRound.*|FinishRound.*)$' ./internal/store` | 0 | 31 / 0（共 90 项 PASS） | 13 秒 |
| `-race -timeout 20m -run '^TestSchedulingHandoff' ./internal/app` | 0 | 11 / 0（0 数据竞争） | 76 秒 |
| `-race -timeout 20m -run '^Test(ResumePending.*|StartupSettlesFallbackWithMissingFailedChildResult|MultiAgentFallback.*)$' ./internal/app` | 0 | 17 / 0（0 数据竞争） | 35 秒 |
| `-race -timeout 20m -run '^TestRecover' ./internal/store` | 0 | 8 / 0（0 数据竞争） | 98 秒 |
| `go vet ./internal/store ./internal/app` | 0 | | |
| `gofmt -l`（本阶段全部 4 个改动 Go 文件，输出为空） | 0 | | |
| `git diff --check 6bc99f5c..HEAD` | 0 | | |

查询计划实测（固化在 `TestRecoverTerminalClaimedInboxQueryPlanUsesIndexes`，无全表 `SCAN`）：

```text
SEARCH agent_inbox USING INDEX idx_agent_inbox_batch (batch_id>?)
CORRELATED SCALAR SUBQUERY 1
  SEARCH finished USING INDEX idx_turns_agent (task_id=? AND agent_id=?)
CORRELATED SCALAR SUBQUERY 2
  SEARCH active USING INDEX idx_turns_one_active_agent (round_id=? AND agent_id=?)
```

未跑整仓测试、组合测试、`./internal/channel`、`./internal/httpapi`、前端测试及真实后端测试。

### 第七阶段（调度回调瞬态错误兜底，`c8b1a750` 的内容）

`afterTurnTerminal` 和 `scheduleMainAfterAgentResult` 过去忽略 `scheduleAgent` 的报错，一旦回调期发生瞬态数据库或取消 UPDATE 失败，排队新消息只能等下一次外部触发或重启。`c8b1a750` 在 `internal/app/schedule_retry.go` 补齐有界、去重、可取消、无泄漏的在线重试兜底：

- 仅当 `afterTurnTerminal` 或 `scheduleMainAfterAgentResult` 调 `scheduleAgent` 返回瞬态错误时触发；确定性错误（`ErrTaskNotRunnable`、`sql.ErrNoRows`、`context.Canceled`）不重试。
- 退避与预算：默认基准 1 秒，指数退避（1s、2s、4s、8s、16s），最多重试 5 次（总退避预算 31 秒），测试可通过 `scheduleRetryDelay` 调整基准延迟。
- 去重与防重入：按 `(taskID, agentID)` 在 `Service.mu` 下维护 `scheduleRetries`，同一 key 同一时刻最多一个挂起定时器或一个在途重试，不堆积定时器、不并发重入。
- 立即停止与关服清理：每次触发先查 `closing`/`runContext`、Task 终态/不可运行、队列已空、已有活跃 Turn 接手；任意后续成功的 `scheduleAgent` 调用也会清除该 key 的挂起重试；在途重试纳入 `runWG` 并绑定可取消的 `retryCtx`（15 秒超时），`Shutdown` 立即停止全部定时器、取消在途上下文并等待 `runWG` 退出。
- 预算耗尽后打印明确日志并清理退出，保留重启恢复兜底，不改表结构与权限。

bu2，`GOMAXPROCS=4`，每条命令带 `go test -p 4 -parallel 4 -count=1 -v`，`TMPDIR`/`GOTMPDIR` 指向本轮独享临时目录（`/srv/build/users/kaikai/tmp-for-build/t1167f`），收尾核对后删除：

| 命令 | 退出码 | 通过 / 失败 | 用时 |
| --- | --- | --- | --- |
| 改前反例：overlay 把 `app/agents.go` 换回 `897b7f3d` 跑 `TestSchedulingHandoffCallbackTransientErrorRecoversWithoutNewInput` (`./internal/app`) | 1 | 0 / 1（撤除故障后无新消息、不重启，排队消息一直不启动） | 3.5 秒 |
| `-run '^TestSchedulingHandoff' ./internal/app`（含 2 个回调重试交接用例） | 0 | 13 / 0（共 37 项 PASS） | 14 秒 |
| `-run '^TestScheduleCallbackRetry' ./internal/app`（并发去重 + 关服/终态取消） | 0 | 2 / 0（共 4 项 PASS） | 2 秒 |
| `-run "$INT" ./internal/app` | 0 | 21 / 0 | 5 秒 |
| `-run "$REC" ./internal/app` | 0 | 17 / 0 | 5 秒 |
| `-run "$NEAR" ./internal/app` | 0 | 13 / 0 | 4 秒 |
| `-run '^Test(Recover.*\|CompleteTask.*)$' ./internal/store`（含 D3 S1 护栏与 D4 单快照修复） | 0 | 12 / 0（共 43 项 PASS） | 9 秒 |
| `-race -timeout 20m -run '^TestSchedulingHandoff' ./internal/app` | 0 | 13 / 0（0 数据竞争） | 82 秒 |
| `-race -timeout 20m -run '^TestScheduleCallbackRetry' ./internal/app` | 0 | 2 / 0（0 数据竞争） | 17 秒 |
| `-race -timeout 20m -run '^TestCompleteTaskAndScheduleAgentRace$' ./internal/app` | 0 | 1 / 0（0 数据竞争） | 15 秒 |
| `-race -timeout 20m -run '^Test(Recover.*\|CompleteTask.*)$' ./internal/store` | 0 | 12 / 0（0 数据竞争） | 109 秒 |
| `go vet ./internal/store ./internal/app` | 0 | | |
| `gofmt -l`（本阶段改动 Go 文件输出为空） | 0 | | |
| `git diff --check 39ee44a8..HEAD` | 0 | | |

未跑整仓测试、组合测试、`./internal/channel`、`./internal/httpapi`、前端测试及真实后端测试。

## 代价、没测的和回退

- D2/M1 阶段：生产代码只改了 `scheduleAgent` 一个函数（两次修复合计，`agents.go` 相对改前增 55 行、减 16 行）。测试文件当前 11 个测试，app 包的测试时间多约 8 秒，带竞态检测时每遍约 90 秒。
- `scheduleMu` 是所有 Task 共用的。现在遇到已关 Round 的遗留项时，同一次调用会多读几遍库：每清掉一轮遗留多一遍。每条队首最多取消两次，所以遍数不超过队列里排在前面的已关 Round 数的两倍，正常情况是 0 或 1。持锁时间对吞吐的影响没有测。
- 测试用的 `scheduleSnapshotHook` 现在每一遍都会被调用一次。现有 5 个用到它的测试都在“相邻用例”那一组里，全部通过。
- D2/M1 阶段（历史备注）：当时回调里的取消失败仍会让新消息等下一次触发，`afterTurnTerminal` 不看调度的返回值；这一处已在第七阶段 `c8b1a750` 补齐有界在线重试兜底。
- M1 的复现用例借用了 store 的语句观察器。它是进程级的开关，只对安装期间打开的库生效；用例在建好夹具后立刻摘掉，并且不并行运行。另外它按 SQL 文本和调用栈里的 `scheduleAgentOnce` 认出“调度在读队列”，这条查询的写法或函数名变了，用例会在 10 秒后报 `was not reached`。
- M1 的判断依赖一条没有单独测试的前提：第二次取消时，队首那条收信不会再被实时领走。源码核对了三点：实时领取只取 Turn 自己那一轮的收信（`store/live_inbox.go:379`）；调度只在查不到这个 Agent 的活跃 Turn 之后才取消；已关闭的 Round 不会再建 Turn（`TestRetryTurnRejectsRoundClosedBeforeInsert`）。如果以后出现打破它的路径，同一条收信可能合法地出现第三次，结果是一次调度返回错误、新消息等下一次触发，不会空转。
- 测试没有给生产代码加探针。停点靠“哪个方法在读服务时钟”来识别，依赖 `afterTurnTerminal`、`closeRoundLocked`、`interruptTurn` 这三个方法名，以及它们在当前位置读时钟。方法改名或挪走读时钟的位置后，用例会在 10 秒后报 `was not reached`，需要跟着改停点。这类失败是等待超时，不说明行为变了。
- 状态对照里 Main Agent 状态只在明确写出的检查点比较。D1 修复前，T1 的回调和 T2 的状态迁移谁先写不固定，T2 运行期间不比这一列。修复后这个先后不再影响结果，`InputOrder` 的十个子用例在 T2 运行时都核对 `main=running`。其余没写出来的检查点仍然不比。
- “连续旧轮”用例里的遗留项是直接改库造出来的（把已处理的收信改回 pending）。真实流程里怎样才会同时留下两轮遗留，没有找到入口，这个用例验证的是循环本身。
- 没测：多 Agent 协作和结果合并；渠道消息和租约；宠物唤醒和通知；Claude 逐条答复；自动重试和模型切换；真实后端；两个进程开同一个库；生产数据量下的锁等待。D2 改前“再发一条会一起带走”、D4 里的启动日志是源码判断。
- 回退：撤销 `b9087982` 回到“第一次重复就报错”的规则；再撤销 `3df4690b` 回到改前行为，测试里的 D2 期望也一起回到现状断言。不涉及数据和结构。

D1 修复（`384bac8e`）另外有这些。

- 生产代码：`store/agents.go` 新增一个函数（30 行），`app/agents.go` 和 `app/service.go` 各换一处调用。每个 Turn 结束时的这条 UPDATE 多了两次索引查找（查询计划见“命令和结果”），耗时没有单独量。
- 被挡掉的写入连 `task_agents.updated_at` 也不更新。
- 只管之后的写入。库里已经被旧回调写错的状态不回填，等这个 Agent 的下一个 Turn 覆盖。
- 还在用无条件写入 `UpdateTaskAgentStatus` 的三处没有改，也没有为它们写交错用例。
  - `transitionTurn`：Turn 自己往前走时写 preparing、running 等。它先按旧状态比较更新 Turn 行，成功了才写 Agent 状态；已经是终态的 Turn 更新不了，而新 Turn 只在旧 Turn 到终态之后才建得出来，所以旧 Turn 走不到这次写入（源码判断）。剩下的空隙是：这两条语句之间，另一个协程把这个 Turn 中断，新 Turn 又建了出来。
  - `retryTurn`：自动重试的新 Turn 建好之后写 queued，写的是新 Turn 的状态。重试建成时回调提前返回，不写结束状态。
  - `failoverTurn`：失败的 Turn 落库之后、建替补 Turn 之前写 queued。这几条语句之间如果恰好有新消息建出了 T2，这个 queued 会盖掉 T2 的状态；随后替补 Turn 建不出来（同一轮同一 Agent 只能有一个活跃 Turn），走到 `failTurn` 的分支，那里的 failed 现在写不进去，状态停在 queued，改前停在 failed（源码判断，两种都不对）。只有宠物 Task 和渠道 Task、失败原因是鉴权或限速时才走这条路。要补上是把这处 queued 也换成条件写入，再加一个带故障转移的交错夹具，本次没做。
- `failTurn` 分支换成条件写入后，没有专门的交错用例，已跑的本线和故障转移用例也没有覆盖到这个分支。
- store 里另外两处直接写 `task_agents.status` 的语句没动：启动恢复把活跃状态改成 idle（`recovery.go`），取消宠物排队唤醒时把 queued 改成 interrupted（`pet_workspace_wake.go`）。
- 六个新子用例用的停点是 `afterTurnTerminal` 的第一次读时钟，和原有用例相同，上面关于方法改名的说明同样适用。
- store 的并发用例在提交前等 200 毫秒，让 T1 的写入先到库前。对当前实现，早到晚到结果都一样，不会误报；对“先查再写”的变异（`s7-check-then-write`），实测抓住了竞态并失败。
- 没测：子 Agent 的迟到回调在 app 层的交错（规则和隔离只在 store 层测了）；两个进程开同一个库；真实后端。
- 回退：撤销 `384bac8e`，D1 的测试期望一起回到现状断言。不涉及数据和结构。

D4 修复（`f4566df8`、`132c3310`）另外有这些。

- 生产代码：`store/errors.go` 新增 `ErrPendingInbox`、`store/tasks.go` 在受守卫完成的单条 UPDATE 里追加 `runnablePendingInboxSQL`（覆盖未关闭 Round 的 `pending`、Main 的 `pending_collaboration`、未确认实时领取及未消费子 Agent 结果，二值 `IS NOT 1` + `json_valid` 防御空串/非法 JSON）并在 0 行受影响时在单条 SQLite 读快照（`3b795ddd`）中区分 `ErrActiveTurn` 与 `ErrPendingInbox`、`httpapi/task_handlers.go` 增加 409 `pending_inbox_exists` 映射。不改表结构与索引，多出的子查询均命中现有索引（查询计划见“命令和结果”）。
- 既有并发测试 `TestCompleteTaskAndScheduleAgentRace` 原本允许 `CompleteTask` 越过已入队消息并由测试手工取消该 Round；D4 修复后收紧为：`CompleteTask` 必须返回 `ErrPendingInbox` 或 `ErrActiveTurn`，排队消息必须由 `scheduleAgent` 正常启动并跑完。
- 被拒绝的完成不写 `review_decision_json`、不发 `task_completed` 事件、不清理 task scratch，也不取消或删除任何用户输入。
- 没测：渠道侧 `status_change(complete)` 在有 pending 收信时的端到端重试表现；前端 Web UI 展示 `pending_inbox_exists` 文案；多 Agent 协作派发给子 Agent 的 pending `assignment` 及 350ms 合并窗口内 `pending_collaboration` 在 app 层的完成交错（store 规则覆盖相关行并已单测）；两个进程开同一个库；真实后端。
- 回退：撤销 `132c3310` 和 `f4566df8`，D4 的测试期望同步回到现状断言。不涉及数据和结构。

D3 修复（`67b47331`）另外有这些。

- 生产代码：只在 `store/recovery.go` 的 `RecoverInterrupted` 里增加一条受严格绑定条件约束的 `UPDATE`（`recoverTerminalClaimedInboxSQL`），仅补齐已终态 Turn 绑定且无同批次活跃 Turn 的 `claimed` 行。不改 schema、不新增索引、不碰无终态关联的历史 `claimed` 行。
- 该语句排在“重排本次被中断活跃 Turn 的 `claimed` 行”之后，避免吞掉重启后需要重跑的输入（`mut2` 变异已验证）。
- 没测：子 Agent `agent_result` 经 `claimed` 后崩溃（非 `collaboration_fallback` 唤醒路径）的端到端 app 恢复、宠物工作区切换取消排队唤醒（`pet_workspace_wake.go:47`）与崩溃残留 `claimed` 的组合、多进程同库及真实后端。
- 回退：撤销 `67b47331`（及护栏测试 `897b7f3d`），`TestSchedulingHandoffRestartAtTerminalCommit` 的 D3 期望同步回到现状断言。不涉及数据和结构。

第七阶段调度回调瞬态错误兜底（`c8b1a750`）另外有这些。

- 生产代码：新增 `app/schedule_retry.go`，在 `app/service.go` 接入 `scheduleRetries` 与 `Shutdown` 清理，在 `app/agents.go` 接入 `afterTurnTerminal`、`scheduleMainAfterAgentResult` 失败入队与 `scheduleAgent` 成功清理。不改表结构、不改权限。
- 若持续故障超过 5 次退避预算（总计约 31 秒），在线重试会记录日志后退出，由后续外部输入或进程重启 `ResumePending` 兜底。
- 没测：`scheduleMainAfterAgentResult` 路径上的子 Agent 扇入瞬态失败恢复（代码与 `afterTurnTerminal` 复用同一 `scheduleCallbackRetry` 机制，但故障注入用例只测了 `afterTurnTerminal`）；真实 SQLite 磁盘满/I/O 错误；多进程同库及真实后端。
- 回退：撤销 `c8b1a750` 即可回到无回调在线重试状态；若需连同本阶段其他小提交一起回退，按逆序撤销至 `39ee44a8`（不涉及表结构或数据迁移）。

## 可以带到别处的做法

- 把“谁拥有什么”渲染成一段固定格式的文本，改前改后比较同一段文本。差异一眼能看出是哪条收信、哪个 Turn、哪一轮变了。
- 先做单层变异，再做组合变异。单层存活、组合被抓，说明这是有意的双层判断，不是测试漏了。
- 已复现但本阶段不修的问题，用现状断言固定下来，并写明修好后期望该怎么改。候选修复只让这一条断言失败，本身就是修复范围的证据。
- 不适用的情况：靠时钟读取点做停点，只在目标位置恰好直接读时钟时可用。位置上没有这样的读取，或者读取藏在公共辅助函数里，就得另找同步点。
