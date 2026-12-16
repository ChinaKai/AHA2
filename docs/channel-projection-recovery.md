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
5. `cmd/aha` 启动先做 `RecoverInterrupted`，成功 Turn 不重新排队。`ResumePending` 按提交顺序先消费 v204，再走 v202 和 Round 恢复。只读标记，不扫描历史 events、Turn 或已投递记录。首投失败复用原有退避，250 毫秒、1 秒、4 秒，各轮共用 5 秒超时。持续拒写状态源 6 秒时触发器累计命中 4 次，剩 1 条标记，关服务、撤故障再重启后收到 1 次。日志出现 `channel projection retries exhausted` 后，这次发布不再启动定时器。后续相关通知的在线重试和下次 `ResumePending` 仍能处理标记。加载列表失败时等下次恢复。
6. 显式回复走 `SendAgentChannelReplyOnce → EnqueueAgentChannelReplyFrom`，按运行中 Turn、原回执、绑定和请求键校验并事务入队。普通 task_route 不转发最终正文或进度。入队后由插件领取，Store 回收过期租约、处理 ACK/NACK、退避和死信。ACK 仅表明提供方接受。未重试任何现有死信，无法保证外部恰好送达一次。

## 在线重试用尽后，同一会话又来了新通知

在 `9fff489b9439ac80157af3af00204c91d038b877` 上，用临时 SQLite 拒写私聊进度 `p1`。首次写入和三次重试均失败后撤销触发器，不重启，再给同一会话发 `p2`。两条通知的源键不同，不参与合并。另一私聊在故障期间和撤销后各发一条作为对照。

| 重启前 | 原实现 | 修复后 |
| --- | --- | --- |
| 同一会话的待投影标记、源事件、出站行 | 2、0、0 | 0、2、2 |
| 同一会话的模拟接收 | 领不到 | 依次确认 p1、p2，各一次 |
| 另一会话的模拟接收 | 2 次 | 2 次 |

原来 `p2` 的重试只检查自己，每次都被 `p1` 挡住。现在原有顺序查询直接返回同一源键或会话中最早阻塞的标记 ID。首投仍只尝试当前项。只有在线延迟重试进入 `RetryPendingChannel`，遇到顺序阻塞时才转去处理前项，成功后重新检查当前项。每次都通过 `ProjectPendingChannel` 的独立事务，重读原受众并校验现有绑定。不重新发布 Web 事件，不重跑执行器。

- 每轮沿用 5 秒截止时间，最多调用 17 次单条投影，足够处理 8 个直接前项和当前项。写入失败或达到上限就结束本轮。后续只用原来三次退避中剩余的次数，不给前项另起定时器。间接阻塞共用上限。持续故障时每个新的受阻通知仍可能带来有限次尝试。长积压可能需要后续相关发布或重启才能处理完，没有新触发时不保证自行恢复。
- 常规路径没有新增 SQL。实测 SQLite 顺序查询使用 `SEARCH p USING INTEGER PRIMARY KEY (rowid<?)`，无临时排序。匹配仍可能检查多条较早标记的目标列表。未测生产积压、锁等待或外部渠道。
- 保持拒写到 `p2` 的重试也耗尽，计数为 7（原 4 次加后续 3 次），标记为 2，解除故障重启后按序确认。另用 10 条同会话通知和一条更早的独立通知，验证首轮只推进前 8 条。两次重试与单条恢复并发后，原会话恰有 10 条有序出站记录，独立标记仍在。
- 此次增量可单独回退，不涉及迁移。回退后旧标记仍可由启动恢复处理。下方原 P0-6 的成本和联验记录对应当时版本。

### 在线恢复复核命令

`TestChannelProjectionAfterRetryExhaustion` 使用真实退避定时器和假接收端，重启前核对两条 ACK，随后重开两次确认没有重发。`TestChannelProjectionRetryBounded` 覆盖持续拒写、步数上限和并发。bu2 使用 Go 1.27.4、CPU 0–7、`GOMAXPROCS=8`，`TMPDIR` 和 `GOTMPDIR` 同为 `/srv/build/users/kaikai/tmp-for-build/task-1145-recovery.wXMgyZkQ`。架构 3 项、三包定向 36 项、竞态 17 项、vet 和差异检查均退出 0。

```sh
# 只加回归的基线退出 1，修复后退出 0
go test -p 8 -parallel 8 -count=1 -v -run '^TestChannelProjectionAfterRetryExhaustion$' ./internal/app
# 一次性 overlay，before 恢复基线实现，退出 1。persistent 延长拒写，退出 0
go test -p 8 -parallel 8 -count=1 -v -overlay "$S/$mode.json" -run '^TestChannelProjectionAfterRetryExhaustion$' ./internal/app
# SQLite 查询计划检查退出 0
go test -p 8 -parallel 8 -count=1 -v -overlay "$S/plan.json" -run '^TestTask1145PendingPlan$' ./internal/store
go test -p 8 -parallel 8 -count=1 -v ./internal/architecture
go test -p 8 -parallel 8 -count=1 -v -run '^Test(ChannelProjection.*|OrdinaryTurnReply.*|PendingTurnReply.*|ChannelSemanticEvent.*|NoReplyAfterChannelCloseout|ClaudeResultHistoryAndInbox|Channel(Delivery.*|RouteCard.*|Subscription.*|Topic.*|RoundRecovery.*|StatusOutcome)|AgentChannelReply.*|MediaDeliveriesAreOrderedScopedAndDurable|FeishuGroupHostBotDialogue.*|InboundOwnerAndGroupScopes.*|UnboundFeishuTopicMention.*|DatabaseCatalogCoversSchemaOnce)$' ./internal/app ./internal/store ./internal/channel
go test -p 8 -parallel 8 -count=1 -race -v -run '^Test(ChannelProjection(AfterRetryExhaustion|RetryBounded|OrderAndRollback|AfterCommit|OnlineRetry|Recovery|GroupScope)|OrdinaryTurnReplyRecovery|ChannelSemanticEvent.*|NoReplyAfterChannelCloseout|Channel(DeliveryRetry.*|Subscription.*|RoundRecovery.*)|AgentChannelReplyIsReceiptBoundAndIdempotent|MediaDeliveriesAreOrderedScopedAndDurable|UnboundFeishuTopicMention.*)$' ./internal/app ./internal/store ./internal/channel
go vet -p 8 ./internal/app ./internal/store ./internal/channel ./internal/architecture
# 从本次暂存树干净导出后，另在导出目录执行
go vet -p 8 ./...
# 回到原工作树
git diff --check
git diff --check 9fff489b HEAD
```

## 受众、成本和回退

把投影直接塞进业务事务会让渠道拒写回滚已完成的业务写入。仅凭旧 Web 事件重算订阅又会让后来者收到历史。v204 在 `pending_channel_projections` 保存源 ID、语义正文、当时的附件元数据、合并键和已通过筛选的目标，归渠道只读类。新订阅没有旧资格。实例最初须 ready 或 degraded，之后临时离线仍可入队。恢复只取原目标和现有有效绑定的交集，检查地址、应用、Owner、群回执、话题和机器人决定。任务终态自动释放保留最后的路由通知，明确解绑、撤销或换绑会排除原路由。owner_global 只收开启的状态，排除宿主和同实例已接管的任务。

- 每个允许的事件多写、读、删一条标记。匹配目标时多一次校验。较早标记会阻挡同会话后项，多目标同一事务失败会一同等待。持续故障可能积压，现有出站统计不含待投影表。
- bu2 合成 `agent_progress`，同一写入循环每轮 300 条、三轮取每条平均耗时的中位数。无目标时基线 194 µs，候选 429 µs。一个宿主私聊目标时从 419 µs 增至 847 µs。核对总出站行数分别为 0 和 900。包括 Web 事件和渠道投影，两边都是热库，测试钩子关闭了 fsync。只可比较此夹具的本地开销。
- 标记事务本身失败会回滚该次写入，沿用原调用方恢复策略。仅 v202 补写、普通更新提交 Web 事件之前、Claude 多步结果已有局部写入但未发布等阶段没有新渠道标记。无标记不猜测投递目标。显式发送和普通订阅之间不另设全局顺序。未测真实插件、提供方、生产写锁或客户端可见性。
- 回退本次通知修复时保留 main 的 v203 和已有的 v204 表、版本行。旧版不消费标记。回到新版时仍按原订阅校验。回退期间旧版产生的事件不补发。不要只删版本行或把标记手工复制到队列。

## 合入正式 v203 后的联验

2026-12-16 在任务分支做普通合并。合并提交 `42ea0e7aa6d804e64881d93c87623cf6b1f0e6fc` 的第一父提交为原候选 `5e0b374418d2b8bddcd427b9d9baef75a0f26011`，第二父提交为固定 main `ecc9f7221f2722ad1c39b212a6bada4cf6b49ff4`。原四个提交保留。

- `migrations.go` 先调用 `migrateBrowserWindows`，再调用 `migrateChannelProjections`。两者各查自己的版本行。即使最高版本已经是 204，缺少 203 时仍会增加分窗列。保留 main 对 v151 旧去重逻辑的保护。
- `TestPetWorkbenchIndexesMigration` 在 main 的 `4d9a50f6` 基础上再删除待投影表及其索引。夹具同时撤销两个浏览器触发器、分窗索引和分窗列，恢复原独占索引，删除 190 至 204 的版本行。原有最高版本必须等于 189 的检查和查询计划断言均保留。

### 可直接重跑的组合测试

`034e269a` 增加 `internal/store/channel_browser_migration_test.go`。表中三个起点均在独立临时库按缺少的结构和版本行还原。测试用本分支的实际 `Open` 升级和重开，无需 overlay。没有启动浏览器或渠道插件。

| 起点 | 升级前额外保留的数据 | 应执行的迁移 |
| --- | --- | --- |
| v202 | 独占授权、未标记的历史事件 | 203、204 |
| 只有 v203 | 再保留同一 Profile 的两个分窗授权 | 204 |
| 只有 v204 | 再保留一条待投影通知及后来新增的另一个私聊订阅 | 203 |

首次升级后补齐样本，每组都有一条独占授权、两条分窗授权、一条有效标记和两个私聊订阅。核对原 Task、授权能力、版本行、列、索引、触发器和外键，重开时源表和队列仍为空。重复消费原标记两次，中间关闭再打开数据库。最终只有一条源、一条出站行，按原实例领取并核对原私聊地址和 Task。未标记的历史没有补发。

### 旧代码回退实测

另用三个真实历史版本的 Store 读写合成库。每轮执行 `go test -p 8 -parallel 8 -count=1 -v -overlay "$S/$v.json" -run '^TestTask1145Cross$' ./internal/store`，共 12 次，退出码均为 0。历史版按固定提交还原 `internal/store` 和 `internal/domain` 的差异文件。合并版只通过 overlay 添加临时测试入口，未替换生产代码。每次开库后关闭连接，再只读核对行值、索引与触发器定义、外键及完整性。

1. 用 `73272dc0` 建三份 v202 库。第一份直接升级。第二份先用 `ecc9f722` 加分窗、写两个窗口授权，第三份先用 `5e0b3744` 写真实可消费的通知标记。第二、三份分别用 `73272dc0` 回退重开。
2. 三份库都由合并版补齐缺项，写入缺少的样本，重复开库。再分别用 `ecc9f722`、`5e0b3744`、`73272dc0` 依次打开，模拟回退通知、回退分窗和同时回退。独占授权、分窗授权、待投影行及历史事件保持原值。主动消费标记前，源和队列均为 0。
3. 回到合并版消费标记，模拟接收端按原实例、会话、地址、Task 和状态核对后 ACK。再打开并消费同一 ID，三份库各自累计一条已确认出站记录，尝试一次，再次领取为 0。

回退实测只覆盖 Store 打开和数据保留。缺少 v203 的旧程序不理解分窗授权，未用旧程序接管活跃分窗。未接触真实 Profile、渠道或线上库。

### 合并版命令

bu2，Go 1.27.4，CPU 0–7，`GOMAXPROCS=8`，`TMPDIR` 与 `GOTMPDIR` 同为 `/srv/build/users/kaikai/tmp-for-build/task-1145-merge.zsJvRX49`。四项 Store 门禁和架构 3 项通过。五包定向 102 项用时 94 秒，竞态 36 项用时 322 秒。新增组合测试单独跑普通版和竞态版，三个子用例都通过。下列五包命令在新增测试后重跑也会包含它。全仓 vet 用时 3 秒。以下检查均退出 0。

```sh
go test -p 8 -parallel 8 -count=1 -v -run '^Test(PetWorkbenchIndexesMigration|BrowserWindowMigrationPreservesExclusiveRowsAndSharedSiblings|DatabaseCatalogCoversSchemaOnce|ChannelProjectionMigration)$' ./internal/store
go test -p 8 -parallel 8 -count=1 -v ./internal/architecture
go test -p 8 -parallel 8 -count=1 -v -run '^Test(ChannelProjection.*|OrdinaryTurnReply.*|PendingTurnReply.*|ChannelSemanticEvent.*|NoReplyAfterChannelCloseout|ClaudeResultHistoryAndInbox|ClaudeCompletion.*|MultiAgent.*|PetRound.*|InterruptRound.*|TaskCompletionAndReopen.*|MessagesQueueWhileAgentIsBusy|RecoverInterrupted.*|FinalizeTurnReply.*|DatabaseCatalogCoversSchemaOnce|PetWorkbenchIndexesMigration|Channel(Delivery.*|RouteCard.*|Subscription.*|Topic.*|RoundRecovery.*|StatusOutcome)|AgentChannelReply.*|MediaDeliveriesAreOrderedScopedAndDurable|FeishuGroupHostBotDialogue.*|InboundOwnerAndGroupScopes.*|UnboundFeishuTopicMention.*|MultiGroupBind.*|BrowserWindow.*|BrowserSharedWindows.*|BrowserProfileExclusiveMigrationDeduplicatesGrants|BrowserGrant.*|UpsertBrowserTabReassignsLeaseAndKeepsID|ExclusiveTaskControlsOwnerOpenedTabs.*|AgentBrowserAPIControlsItsOwnGrantAndFailsClosed)$' ./internal/app ./internal/store ./internal/channel ./internal/browser ./internal/httpapi
go test -p 8 -parallel 8 -count=1 -race -v -run '^Test(ChannelProjection.*|OrdinaryTurnReply.*|PendingTurnReply.*|ChannelSemanticEvent.*|NoReplyAfterChannelCloseout|ClaudeResultHistoryAndInbox|PetRound(StatusWriteRecovery|NotificationRollback|IngressAtRestart)|TaskCompletionAndReopen.*|Channel(DeliveryRetry.*|RouteCard.*|Subscription.*|Topic.*|RoundRecovery.*)|AgentChannelReply.*|MediaDeliveriesAreOrderedScopedAndDurable|InboundOwnerAndGroupScopes.*|UnboundFeishuTopicMention.*|BrowserWindow.*|BrowserSharedWindows.*|PetWorkbenchIndexesMigration|DatabaseCatalogCoversSchemaOnce)$' ./internal/app ./internal/store ./internal/channel ./internal/browser ./internal/httpapi
go vet -p 8 ./...
go test -p 8 -parallel 8 -count=1 -v -run '^TestChannelProjectionBrowserMigration$' ./internal/store
go test -p 8 -parallel 8 -count=1 -race -v -run '^TestChannelProjectionBrowserMigration$' ./internal/store
git diff --check
git diff --cached --check
git diff --check ecc9f7221f2722ad1c39b212a6bada4cf6b49ff4 HEAD
```

## 合并前的临时预验

以下是 `5e0b3744` 时的历史记录。当时用临时 overlay 组合 1142 的早期提交 `6393f48d99fc61e578b0249872116c643555df2e` 和通知迁移，三种升级顺序及通知单独回退通过。原 `TestPetWorkbenchIndexesMigration` 留下 203 行，最高版本断言实测为 203，退出 1。临时补入 v203 回退 SQL 后退出 0。上面的合并版已使用正式夹具，直接运行通过。

### 合并前复核命令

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
