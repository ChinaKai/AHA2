# 普通 Turn 成功后怎样补回最终答复

task-1137 在 v0.5.679（`6c233f6857a62fa0f5fd55fd4cc5f477274b40d9`）上复现。给同一个模拟输入返回 `synthetic reply`，只用 SQLite 触发器阻止测试 Task 插入 assistant 消息。两组都只执行一次，Turn 为 `succeeded`，结果正文仍在，Task 回到 `waiting_user`。

| 重启后按原 turn_id 计数 | 基线 assistant / turn_result | 候选 assistant / turn_result |
| --- | --- | --- |
| 正常 | 1 / 1 | 1 / 1 |
| 拒写，停服务，撤销触发器，再重启 | 0 / 0 | 1 / 1 |

后续 [P0-6](channel-projection-recovery.md) 为首次在线提交的普通答复保留渠道投递意图。本文的 v202 标记仍只负责补写对话。

## 事务边界和恢复责任

把终态和答复放进单个事务可以省掉待写表。但只要答复表拒写，成功结果、Session 和用量也会回滚。服务重启时，原本已执行的输入可能随未结束 Turn 重新排队。这里保留两个事务，给第一个事务增加可恢复的写入意图。

1. `runTurn` 只为成功且走单次写入路径的 Turn 请求留存意图。Store 的 `FinishTurnWithReply` 在终态、Session、用量的同一个事务里写入 `pending_turn_replies`。主键是原 Turn ID，正文、归属、时间和尝试次数仍由 Turn 提供。事务内按当时的待处理输入和子 Agent 状态确定 chat 或 update，并保存 web_only。恢复时不根据后来的任务状态重新分类。
2. 首写、在线重试和 `ResumePending` 都调用 `FinalizePendingTurnReply`。SQLite 写事务内重读标记，复用 `finalizeTurnReplyTx` 按 Task 和 Turn 去重，写 assistant 和 turn_result，移除流式占位，最后删除标记。任一步报错都回滚，保留标记。重复调用找不到标记就结束。Claude 逐条写入继续由 `SaveClaudeReply` 负责，单次写入的去重逻辑不会合并多条 Claude 答复。
3. 当前进程首次写入成功后沿用发布流程，web_only 只保留 Web 事件。失败后依次等待 250 毫秒、1 秒、4 秒，最多重试三次。首次写入有 5 秒超时，每轮恢复共用 5 秒超时。服务启动时先查待写表，跳过本进程仍在收尾的 Turn，再处理原有 Round 和待执行输入。补写只改本地会话记录，不调用执行器或重新发布事件。

持续失败时，日志可按 Turn ID 查找 `finish turn reply` 和 `restore turn reply`，重试用尽会出现 `turn reply retries exhausted`。标记留到下次 `ResumePending`。若读取待写列表本身失败，日志为 `load pending turn replies`，下次恢复再读。

## 代价、限制和回退

- schema v202 只建空表，归入任务保留类，删除 Turn 时级联移除标记。每个普通成功 Turn 多一次标记插入、一次关联读取和一次删除。分类查询移入写事务，仅读取子 Agent 的归属、状态和结束时间。未测生产写锁等待。
- 单次补写沿用原完成时间，新插入的会话项使用补写时分配的序号。渠道入队前仍有独立的中断窗口，重启或延迟补写不保证外部送达。没有补发协议，也没有为历史缺失记录推测发布范围。
- 仅补写两条会话记录，不重跑整段 Turn 收尾。若终态事务本身提交失败，沿用原有失败处理。测试使用临时 SQLite、假执行器和模拟 Claude 流。没有用真实库、真实后端或外部渠道，没有验证浏览器实时刷新。
- 可单独撤销本提交。保留 v202 表和版本行，旧代码不消费标记，重新启用候选代码后可以继续处理。回退期间旧版本新产生的缺口没有标记，不会自动补回。

## 验证

在 bu2 上使用 Go 1.27.4，`GOMAXPROCS=8`，CPU 限在 0–7。TMPDIR 和 GOTMPDIR 指向同一个本轮专用目录。以下命令中的 `$sc` 为本轮 scratch。临时 overlay 不随提交保留。

原实验仅用 `git show 689ac3fa1190a47dbed83f1582d3769efa2c964a:docs/architecture-reply-probe.md` 读取，按文档把 Go 代码块映射为 `internal/app/architecture_gap_test.go`。第一条在基线退出 1，报 `probe denied assistant insert` 和 `persisted reply missing after restart`，修复后退出 0。第二条是新增测试在修改生产代码前的对照，正常组通过，重启组因缺两条记录退出 1。修复后由下方 App 定向测试覆盖。

```sh
go test -p 8 -parallel 8 -count=1 -v -overlay "$sc/overlay.json" -run '^TestArchitectureReplyWindow$' ./internal/app
go test -p 8 -parallel 8 -count=1 -v -run '^TestOrdinaryTurnReplyRecovery$/(normal|restart)$' ./internal/app
```

额外用临时 overlay 做了两项验证。

- 在 persistent 用例保留拒写 6.5 秒。首次写入和三次延迟重试均失败，出现一次重试用尽日志，仍有一条标记。带故障重启后仍能收口，解除故障重启后恢复为 1 / 1，累计执行一次。命令退出 0。
- 从基线提交只读提取有变动的 Store 文件，用 overlay 在基线和候选实现间切换。基线创建 v201 临时库并留下历史成功 Turn，候选升级并提交新的待写答复，基线重新打开 v202 库，候选再次打开并成功补写。四次退出码均为 0。只测了 Store 层的回退兼容性。

```sh
go test -p 8 -parallel 8 -count=1 -v -overlay "$sc/retry.json" -run '^TestOrdinaryTurnReplyRecovery$/^persistent$' ./internal/app
# old / new / old / new
go test -p 8 -parallel 8 -count=1 -v -overlay "$sc/$overlay.json" -run '^TestReplyCompat' ./internal/store
```

候选代码的 App 定向 17 例、Store 定向、Store 整包复跑和 vet 均退出 0。Store 整包首次退出 1，`TestDatabaseCatalogCoversSchemaOnce` 指出新表未分类。将其登记到任务保留类后整包通过。没有跑 App 全包或全仓测试。

```sh
go test -p 8 -parallel 8 -count=1 -v -run '^Test(OrdinaryTurnReply.*|NoReplyAfterChannelCloseout|ClaudeResultHistoryAndInbox|ClaudeCompletion.*|MultiAgent.*|ChannelSemanticEvent.*|MessagesQueueWhileAgentIsBusy|InterruptTurnConcurrentWithCompletionKeepsOneTerminalState|ToolIdleTimeoutKeepsOneReplyCopyAndDoesNotRetryMain)$' ./internal/app
go test -p 8 -parallel 8 -count=1 -run '^Test(PendingTurnReply.*|PetWorkbenchIndexesMigration|DatabaseCatalogCoversSchemaOnce|TurnCloseoutIndexesUpgradeAndQueryPlans|BackendSessionUsageTerminalWrites|FinalizeTurnReply.*|RecoverInterrupted.*|AgentChannelReplyIsReceiptBoundAndIdempotent|ChannelSubscriptionAllowsUpdatesOnlyForPrivateConversations|ChannelRouteCardFollowsLiveDeliveryAndReplayChain)$' ./internal/store
go test -p 8 -parallel 8 -count=1 -timeout 15m ./internal/store
go vet -p 8 ./internal/app ./internal/store
```

`TestOrdinaryTurnReplyAfterTerminalCommit` 在真实的终态事务返回后直接关库重开，没有调用首次写入和故障处理，覆盖普通答复与 web_only。`TestOrdinaryTurnReplyRecoveryKeepsAgentStreams` 拒写中间结果和两个子 Agent 的会话项，等最终汇总完成再恢复，检查各自的正文、分流、进度和渠道事件数。`TestPendingTurnReplyTransactions` 分别阻止写标记、写会话项和删除标记，再让两个调用竞争同一条记录，核验回滚范围和唯一的成功返回。

以下竞态检测和差异检查均退出 0。

```sh
go test -p 8 -parallel 8 -count=1 -race -run '^Test(OrdinaryTurnReply.*|PendingTurnReply.*|NoReplyAfterChannelCloseout|ClaudeResultHistoryAndInbox)$' ./internal/app ./internal/store
git diff --check
git diff --cached --check
```
