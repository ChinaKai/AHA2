# 渠道通知入队前的恢复（P0-6）

task-1145 在 `73272dc01c94eb3a9dee417087d155220108e6ec` 复现了两种漏发。宿主私聊可以收到进度却收不到最终答复。普通任务已经回到等待用户，开启状态通知的 Owner 私聊却没有收到提醒。这里只验证了隔离库中的故障路径，无法据此统计线上漏发。

## 断点对照

同一条 Web 输入 `synthetic request`，假执行器返回 `synthetic reply`。分别建立有宿主订阅的私聊、订阅普通任务状态的 Owner 私聊。每次都实际领取出站行，核对实例、会话、接收地址、Task、Round、正文或状态，再用租约 ACK。统计接收函数的调用次数，不按 ID 去重。下表每格依次为目标源事件数、出站行数、接收次数，排除另发的一条宿主进度。

| 断点 | 基线重启两次 | 候选重启两次 | 谁负责 |
| --- | --- | --- | --- |
| 正常，入队后停机，首次重启才领取 | 1 / 1 / 1 | 1 / 1 / 1 | 已有出站队列 |
| 拒写 `channel_source_events` | 0 / 0 / 0 | 1 / 1 / 1 | 待投影标记 |
| 拒写 `channel_delivery_outbox`，源事件随事务回滚 | 0 / 0 / 0 | 1 / 1 / 1 | 待投影标记 |
| 业务提交后跳过发布 | 0 / 0 / 0 | 1 / 1 / 1 | 随业务提交的标记 |
| 单独拒写这两个业务通知的 Web 事件 | 未测 | 1 / 1 / 1 | 渠道独立消费标记，Web 事件不补写 |
| 对话尚未提交，只有 v202 的待写答复 | 仅补对话 | 仅补对话 | 1137 原路径，答复源事件为 0 |

前五行分别核对 `agent_reply` 和 `waiting_user`。执行器各调用一次，Turn 为 `succeeded`，Round 为 `completed`，Task 为 `waiting_user`。拒写用临时 SQLite 触发器，事务外计数器证明命中。首次投影失败后先关服务再撤故障，排除在线重试。提交后跳过发布用 overlay 在发布入口直接返回，每个输入都记录了 agent_reply 和 round_completed 两个 CUT。另有常驻测试 `TestChannelProjectionAfterCommit`，在答复或状态事务返回后直接关库，不经过发布和错误处理。测试没有模拟断电。

## 从业务提交到渠道接收

[渠道设计 §9.5–9.6](channel-plugin-v1-design.md#95-出站去重顺序与重试) 要求把允许推送的语义事件可靠投影到本地队列。EventHub 只唤醒 Web。用量、工具、内部协作、`turn_succeeded`、未标中间结果的原始输出不产生渠道事件。

1. `scheduleAgent → startTurn → runTurn` 执行已领取的输入。成功单答复的 `FinishTurnWithReply` 提交 Turn、Session、用量和 v202 标记。只有在线首次写 chat 的 `FinalizeLiveTurnReply` 同时保存渠道意图。子 Agent、update 和 web_only 不产生最终答复投递。[1137 的补写](turn-reply-recovery.md) 仍只写对话。
2. `afterTurnTerminal` 处理 Inbox、重试或协作，再由 `settleRound → SettleRound` 留下 v199 状态回执。只有 `FinishRoundStatusWithChannel` 实际消费原回执时才一并留存状态通知，宠物通知重试不再产生一份。完成 Task 时 `CompleteTaskWithChannel` 同事务记录终态通知。
3. 基线在这些事务返回后才调用 `emit → AppendEvent → channelSemanticEvent → AppendChannelSourceAndProject`。最后一个事务包含源、路由卡、队列和游标。失败时 Web 事件仍可能存在，启动时没有按游标回放的消费者。新实现先复用语义白名单。上述业务提交后，Web 写入和渠道投影分别执行。其余允许推送的进度、中间更新、错误、Claude 收尾和非零退出带正文的路径从 `AppendEventWithChannel` 提交时开始保护。
4. `ProjectPendingChannel` 在 SQLite 写事务内重读标记，复用 `projectChannelTx` 完成投影和删除标记。任一步报错都回滚，重复调用找不到标记就结束。先前同一源或会话仍在等待时，后项暂缓。只有同一订阅、会话和合并键的 pending 行可更新，已领取的行不变。附件沿用独立幂等键。
5. `cmd/aha` 启动先做 `RecoverInterrupted`，成功 Turn 不重新排队。`ResumePending` 按提交顺序先消费 v204，再走 v202 和 Round 恢复。只读标记，不扫描历史 events、Turn 或已投递记录。首投失败复用原有退避，250 毫秒、1 秒、4 秒，各轮共用 5 秒超时。持续拒写状态源 6 秒时触发器累计命中 4 次，剩 1 条标记，关服务、撤故障再重启后收到 1 次。用尽后日志有 `channel projection retries exhausted`，等下次恢复。加载列表失败也等下次恢复。
6. 显式回复走 `SendAgentChannelReplyOnce → EnqueueAgentChannelReplyFrom`，按运行中 Turn、原回执、绑定和请求键校验并事务入队。普通 task_route 不转发最终正文或进度。入队后由插件领取，Store 回收过期租约、处理 ACK/NACK、退避和死信。ACK 仅表明提供方接受。未重试任何现有死信，无法保证外部恰好送达一次。

## 受众、成本和回退

把投影直接塞进业务事务会让渠道拒写回滚已完成的业务写入。仅凭旧 Web 事件重算订阅又会让后来者收到历史。v204 在 `pending_channel_projections` 保存源 ID、语义正文、当时的附件元数据、合并键和已通过筛选的目标，归渠道只读类。新订阅没有旧资格。实例最初须 ready 或 degraded，之后临时离线仍可入队。恢复只取原目标和现有有效绑定的交集，检查地址、应用、Owner、群回执、话题和机器人决定。任务终态自动释放保留最后的路由通知，明确解绑、撤销或换绑会排除原路由。owner_global 只收开启的状态，排除宿主和同实例已接管的任务。

- 每个允许的事件多写、读、删一条标记。匹配目标时多一次校验。较早标记会阻挡同会话后项，多目标同一事务失败会一同等待。持续故障可能积压，现有出站统计不含待投影表。
- bu2 合成 `agent_progress`，同一写入循环每轮 300 条、三轮取每条平均耗时的中位数。无目标时基线 194 µs，候选 429 µs。一个宿主私聊目标时从 419 µs 增至 847 µs。核对总出站行数分别为 0 和 900。包括 Web 事件和渠道投影，两边都是热库，测试钩子关闭了 fsync。只可比较此夹具的本地开销。
- 标记事务本身失败会回滚该次写入，沿用原调用方恢复策略。仅 v202 补写、普通更新提交 Web 事件之前、Claude 多步结果已有局部写入但未发布等阶段没有新渠道标记。无标记不猜测投递目标。显式发送和普通订阅之间不另设全局顺序。未测真实插件、提供方、生产写锁或客户端可见性。
- 回退可撤销本分支提交，保留 v204 表和版本行。旧版不消费标记。回到新版时仍按原订阅校验。回退期间旧版产生的事件不补发。不要只删版本行或把标记手工复制到队列。

## 迁移联验

沿用 v202 的独立基线，通知迁移只查 `version=204`，未占用 203。只读提取 1142 的 `6393f48d99fc61e578b0249872116c643555df2e`，该提交的 `migrateBrowserWindows` 独立判断 `version=203`。临时 overlay 分别编译基线、1142、本分支和二者合用四个 Store 版本，无需启动浏览器。

- 从基线建四份临时库。v202 直接升两项、先 203 再 204、先 204 再补 203 均通过，再开一次仍有各一条版本记录。检查 `shared_window`、两个浏览器唯一索引和两个触发器、通知表与 `idx_pending_channel_task`。既有独占授权、两个共享窗口行、历史事件和合成待投影行均保留，外键检查为空。第四份单独验证 202 → 204 → 旧程序打开 → 204 重开。
- 组合代码直接跑 `TestPetWorkbenchIndexesMigration` 首次退出 1。该用例模拟退到 v189，1142 的 203 行仍在，最高版本为 203。隔离夹具加入 1142 自测中的 v203 回退 SQL，同时撤销 204，原断言和两个组合门禁通过。最后合入方需按届时 main 的夹具同时处理两项，复跑联验。这里的独立夹具只增加 204 的清理。

## 复核命令

Go 1.27.4，Linux/amd64，CPU 0–7，`GOMAXPROCS=8`。`TMPDIR` 和 `GOTMPDIR` 同为 `/srv/build/users/kaikai/tmp-for-build/task-1145.mDOVVARN`。`$S` 是本任务的 scratch。一次性 overlay 仅用于对照，已纳入仓库的测试可直接重跑。

```sh
# 6b2f51bb 只加回归，正常组通过，四个拒写组失败，退出 1。修复后退出 0。
go test -p 8 -parallel 8 -count=1 -v -run '^TestChannelProjectionRecovery$' ./internal/app
# $m = before / after，跳过发布的对照分别退出 1 / 0
go test -p 8 -parallel 8 -count=1 -v -overlay "$S/$m.json" -run '^TestChannelProjectionRecovery$/.*/^normal$' ./internal/app
# $v = base / browser / own / both，分阶段复用临时库，均退出 0
go test -p 8 -parallel 8 -count=1 -overlay "$S/$v-compat.json" -v -run '^TestJointMigration$' ./internal/store
# 组合夹具修正前退出 1，修正后退出 0
go test -p 8 -parallel 8 -count=1 -overlay "$S/both-compat.json" -run '^TestPetWorkbenchIndexesMigration$' ./internal/store
go test -p 8 -parallel 8 -count=1 -overlay "$S/joint-fixture.json" -run '^Test(PetWorkbenchIndexesMigration|BrowserWindowMigrationPreservesExclusiveRowsAndSharedSiblings|DatabaseCatalogCoversSchemaOnce)$' ./internal/store
```

以下命令均退出 0。Store 整包 192.140 秒，执行时已包含本次生产代码，之后新增的用例都在定向测试内。架构测试 1 秒。App、Store、Channel 定向分别通过 59、26、5 个顶层测试，共 96 秒。竞态分别通过 14、12、4 个，共 262 秒。全仓 vet 5 秒。没有跑全仓 go test。

```sh
go test -p 8 -parallel 8 -count=1 -timeout 15m ./internal/store
go test -p 8 -parallel 8 -count=1 ./internal/architecture
go test -p 8 -parallel 8 -count=1 -v -run '^Test(ChannelProjection.*|OrdinaryTurnReply.*|PendingTurnReply.*|ChannelSemanticEvent.*|NoReplyAfterChannelCloseout|ClaudeResultHistoryAndInbox|ClaudeCompletion.*|MultiAgent.*|PetRound.*|InterruptRound.*|TaskCompletionAndReopen.*|MessagesQueueWhileAgentIsBusy|RecoverInterrupted.*|FinalizeTurnReply.*|DatabaseCatalogCoversSchemaOnce|PetWorkbenchIndexesMigration|Channel(Delivery.*|RouteCard.*|Subscription.*|Topic.*|RoundRecovery.*|StatusOutcome)|AgentChannelReply.*|MediaDeliveriesAreOrderedScopedAndDurable|FeishuGroupHostBotDialogue.*|InboundOwnerAndGroupScopes.*|UnboundFeishuTopicMention.*|MultiGroupBind.*)$' ./internal/app ./internal/store ./internal/channel
go test -p 8 -parallel 8 -count=1 -race -v -run '^Test(ChannelProjection.*|OrdinaryTurnReply.*|PendingTurnReply.*|ChannelSemanticEvent.*|NoReplyAfterChannelCloseout|ClaudeResultHistoryAndInbox|PetRound(StatusWriteRecovery|NotificationRollback|IngressAtRestart)|TaskCompletionAndReopen.*|Channel(DeliveryRetry.*|RouteCard.*|Subscription.*|Topic.*|RoundRecovery.*)|AgentChannelReply.*|MediaDeliveriesAreOrderedScopedAndDurable|InboundOwnerAndGroupScopes.*|UnboundFeishuTopicMention.*)$' ./internal/app ./internal/store ./internal/channel
go vet -p 8 ./...
# 持续拒写，及 $m = base / own 两组开销测量
go test -p 8 -parallel 8 -count=1 -v -overlay "$S/persistent.json" -run '^TestChannelProjectionOnlineRetry$' ./internal/app
go test -p 8 -parallel 8 -count=1 -v -overlay "$S/$m-perf.json" -run '^TestProjectionCost$' ./internal/store
git diff --check
git diff --cached --check
git diff --check 73272dc0 HEAD
```
