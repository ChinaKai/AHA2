# AHA2 的依赖与状态基线

> 本文保留历史快照。飞书文档依赖和三条例外的后续变化见 [P0-5 改造记录](architecture-channel-documents.md)。渠道入队前的故障验证和恢复见 [P0-6 改造记录](channel-projection-recovery.md)。

基线为 v0.5.679（`6c233f6857a62fa0f5fd55fd4cc5f477274b40d9`）。[核心设计](core-design.md) 第 2、3、9、10 节给出设计意图。下文按源码核对，包名省略 `internal/`。最先要补的是答复恢复。隔离实验中，**Turn 已成功，Task 已等待用户，重启后对话仍少了最终答复记录**。

## 谁依赖谁

现状图只画部分生产包的直接 import。左边的包直接导入右边各包。Web 通过 HTTP 调用服务，渠道插件还通过独立进程通信，这两种调用都没算作 Go import。

```text
cmd/aha      → httpapi, channel, app, execution, backend, hardware, knowledgevault, store
httpapi      → auth, agentapi, app, channel, hardware, knowledgevault, store, workspace, domain
channel      → agentapi, app, backend, workspace, store, domain
execution    → app, backend, workspace, domain
app          → agentapi, domain, prompt, backend, workspace, store, knowledgevault,
               hardwareconfig, codexaccount, claudeaccount, agyaccount, plugins/feishu/cloudread
prompt       → domain, workspace
backend      → workspace
workspace    → agentproxy, domain
hardware     → domain
knowledgevault → store, domain
store        → domain, hardwareio, instancelock
domain       → 仅标准库
```

- **装配和调用方向不同。** `cmd/aha/main.go:542–632` 把 `execution.Executor` 传给 `app.NewService`，把 channel、硬件管理器接回 app。运行时 `app.runTurn` 调用执行器，编译时 execution 引用 app 的请求、结果和事件类型。`execution/workspace.go` 准备工作区，`workspace/detect.go:RunnerFor` 选本地、WSL 或 SSH。`httpapi/agent_hardware_mcp.go` 另走设备管理器，`store/hardware_io.go` 接 hardwareio 文件存储。
- **控制面有多条入口。** Web 的 `web/src/api.ts:1032` 经 `httpapi/task_handlers.go:1584` 提交输入。Agent HTTP 和 MCP 在 `agent_state_handlers.go`、`agent_core_mcp.go` 汇入 `app.WaitAgentInbox`，`AgentCallContext` 核对 Task、Agent、Turn。渠道由 `channel/service.go:processInbound` 消费带租约的回执。宠物委派带独立来源。审批经 `httpapi/pet_workbench_handlers.go` 到 `app/pet_delegate.go:resolvePetApproval`，只有批准才走执行分支。
- **模型和协议的兼容性有多处判断。** Web 目录、HTTP 建模和 app 新建默认环境组都涉及协议选择。复用已有组时跳过这次协议校验，见路径二。渠道另在 `channel/model_fallback.go` 筛选可用候选。
- **知识范围取决于路由。** 以下是对 `app/service.go:1725–1774,2583` 的静态核对。
  - 只有 `channelContext` 非空且 `route.mode` 不等于 `task_route` 时，才强制启用知识并调用 `channelAllowedKnowledge`。助手私聊可读全局和符合条件的项目，群聊按渠道绑定或授权选取，见 `app/channel_knowledge.go:105,231`。
  - `task_route` 和没有渠道上下文的输入都遵循 `knowledgeEnabled(project, task)`。关闭时不加载知识块，启用时按 `app/vault_knowledge.go:504,548` 分别选项目和全局读源。读取报错时对应块留空。
- **例外可以精确定位。** [渠道设计](channel-plugin-v1-design.md) 把插件进程放在外侧。文档工具仍从 app 直连飞书子模块，`channel_document.go` 构造 Reader，`channel_document_media.go` 解析媒体和块 ID，`channel_document_write.go` 还把写入参数和返回类型带进接口。`domain/feishu_groups.go` 也有平台概念，单查 import 看不见。

目标仍是模块化单体。入口 → 应用用例 → 领域规则，执行、插件适配器 → 用例所需的接口，`cmd/aha` 负责装配。先守住领域依赖方向、插件边界和执行底层的方向。保留能保证一致性的 SQLite 事务，沿实际变更逐个收回分散的判断。

## 路径一：新输入怎样走到通知

以已有 Task 的普通 Main 单次答复为主。Task 管生命周期，Round 汇总这一轮工作，一个 Agent 可在同一 Round 有多次 Turn。Inbox 记录输入由谁领取。`domain/states.go` 定义合法迁移，是否可以写入还要看数据库中的当前状态。实时收信另看 `store/live_inbox.go:claimLiveInbox`。等待接口直接写 delivered_in_turn，执行器注入先写 claimed_in_turn，再由 `AckLiveInboxForTurn` 确认或退回。

| 断点 | 谁决定、谁提交 | 失败后谁接手 | 已有测试（省略 Test 前缀）或缺口 |
| --- | --- | --- | --- |
| 输入遇到上轮未收口 | `app.submitMessageWithSourceResult → admitRoundInput`。`store/agents.go:enqueueUserMessage` 同事务激活 Task、存消息、复用或建 Round、写对话和 pending Inbox。渠道新回执由 `store/channel_inbound.go:enqueueChannelMessage` 连同租约校验和 processed 一起提交 | 关不掉上轮时返回 `ErrRoundClosePending`，本次不入队。`channel/service.go:2213` 保留租约，到期再领。已入队后的调度失败可由 `ResumePending` 扫描 | PetRoundNewInputAfterFailedClose、ChannelRoundRecoveryKeepsReceipt |
| 调度与运行中收信竞争 | `app/agents.go:scheduleAgent` 选批。`store.ClaimInboxAndCreateTurn` 重新核对 Task、实际领取项和 Agent 快照，同事务写 claimed 批次和 queued Turn。已实时送达的项从快照剔除 | `afterTurnTerminal` 处理批次，退回未确认的实时领取。启动时 `store.RecoverInterrupted` 中断未终态 Turn，按本次中断批次重排 claimed，实时项另有确认和取消规则 | ClaimInboxAndCreateTurnRejectsTerminalTask、ClaimInboxAndCreateTurnSkipsLiveDeliveredSnapshot、ClaimAckLiveInbox、RequeueUnacknowledgedLiveInboxAtTurnEnd、RecoverInterruptedRequeuesClaimedInbox |
| 执行与结束 | `app/service.go:runTurn` 读快照、账户、知识和 Session，组装 Prompt。普通返回码为 0 且答复非空才成功。`store/tasks.go:FinishTurn` 校验旧状态，同事务写 Turn、Session、用量 | `failTurn` 先区分中断和受限的模型切换。常规 Main 的 `retryTurn` 只在空闲超时、上下文超限且未达次数上限时重试。`FinishTurn` 写失败时记录并返回，在线补写缺少本实验覆盖 | TaskTransitions、TurnTransitions 只验证状态规则 |
| Turn 已提交，答复尚未提交 | `app/service.go:2434–2469` 另调 `store/conversation.go:FinalizeTurnReply` 写 assistant 消息和 `turn_result`。写错时关掉发布，仍走终态回调 | [故障实验](architecture-reply-probe.md) 中重启没有补回两条记录。Claude 已逐条提交的分支不在实验内 | FinalizeTurnReplyIsIdempotentAndPreservesProgressAndRoutes 验证重复调用，写错后缺少重放 |
| 收口与宠物通知 | `closeRoundLocked` 看所有 Turn 和最新 Main。`store/round_settlement.go:SettleRound` 按末次序号、无 pending 输入、无未消费协作批次条件写 Round 和 `pending_task_status`。`FinishRoundStatus` 只让仍有效的最新轮改 active Task，通常转 waiting_user，失败转 failed。受关注的事件和 `notify:序号` 同事务写 | `app/round_status.go` 重试，启动走 `ResumePending`。监听器 `pet_task_watch.go:handlePetTaskStatusChange` 在提交后触发。通知入宠物 Inbox 时 `enqueueUserMessage` 同事务消费凭据。旧轮不得改新 Task，补通知不重跑原执行器 | PetRoundFirstCloseFault、PetRoundStatusWriteRecovery、PetRoundAutomaticRetryAfterRestart、PetRoundOwnerReopenedBeforeRetry、PetRoundNotificationRollback |
| Web 和渠道分流 | `app.emit` 先写事件，再尝试 `AppendChannelSourceAndProject`，最后经 hub 唤醒 Web。`store/channel_events.go:61` 跳过 task_route 的普通 agent_reply。明确回复由 `channel.SendAgentChannelReplyOnce → store.EnqueueAgentChannelReplyFrom` 绑定回执 | `store/channel_runtime.go` 对已入 outbox 的行按租约、Ack、Nack、退避和死信处理。`emit` 忽略投影写错，入队前的窗口不受租约保护，尚未注入验证 | AgentChannelReplyIsReceiptBoundAndIdempotent、ChannelDeliveryRetryBackoffAndLeaseRecovery |
| 后台审批执行时重启 | `claimPetApprovalExecution` 先占用，`store/pet_approvals.go` 持久化审批状态。同步审批另走先执行再记录分支 | `store/recovery.go:273` 把 executing 退回 pending。外部动作是否已生效需单独核对 | RecoverInterruptedRestoresExecutingPetApprovals |

## 路径二：增加一个兼容 Backend

以显式选择 Provider 模型、沿用 responses 协议为例。`web/src/backends.ts` 给出可选项，`httpapi/provider_handlers.go:resolveModelBackend` 校验后经 Store 保存环境组和模型。创建 Task 时，`app.resolveRuntimeSelection` 核对来源和模型，再按 `app/runtime_selection.go:100–114,251–300` 选择环境组。

| 模型的 DefaultEnvGroupID | 服务如何选择 | 依据 |
| --- | --- | --- |
| 非空 | 按 ID 读取。若所指组不存在，直接返回读取错误，不进入空引用修补 | 已有组由 TestPaperTask 实测，引用失效分支为静态核对 |
| 为空，能唯一选定 | 只考虑同 Provider、同 Backend 的组。优先选唯一精确匹配，精确匹配为零且通用组仅一个时才选通用组。把选中的 ID 写回模型 | TestPaperDefaultEnvGroup 的 exact、generic 均重新读库确认 |
| 为空，无法唯一选定 | 转 `createDefaultEnvGroup`，读到 Provider 后才调 `defaultModelWireAPI`。多个精确匹配也走新建，不退到通用组 | no_reusable 实测 paper 被拒且引用仍空，候选冲突为静态核对 |

选择成功后，`CreateTaskWithSnapshot` 保存任务和快照，`runTurn` 准备会话、权限和环境，`execution/executor.go:Execute` 选适配器，`backend.Adapter.Execute` 返回事件和结果。探测由 `workspace.Detector` 独立完成。未知执行目标返回错误，执行后的写入和恢复见路径一。[兼容 Backend 演练](architecture-backend.md) 分别验证直接校验、服务选组和执行分派。

## 先改哪三处

按已复现的用户影响、独立决策点和暴露的具体类型排序，不推断线上发生率。

1. **补回成功 Turn 的答复。** 优先在终态事务中存待完成的答复意图，保留发布范围，用 Turn 身份幂等补写。直接合并两次写入也可行，但要评估事务长度和多次答复路径。退出条件是写错、重启、重复恢复后普通答复恰好一份，执行一次，进度和中间结果不误发。事件投影另测。
2. **统一兼容性判断。** 先让 HTTP 建模与 app 新建默认环境组共用协议规则，保留各自输入归一化。备选是只加一致性测试，代价小，仍需双写。退出条件是两个校验点对相同的规范化输入给出一致结果，原有按 ID 读取、选组顺序与回填保持不变，特殊账户和会话测试仍过。
3. **移出飞书文档实现。** 分读、媒体、写三步收回上述依赖，app 保留回执、授权和审计，外层映射参数和错误。直接走插件 RPC 可加强隔离，会增加版本和失败处理成本。退出时三条导入及例外清零，假提供方可测，原有拒绝、审计和大小限制不变。

## 哪些增量会让测试失败

`internal/architecture/dependencies_test.go` 随常规 `go test ./...` 运行。用 Go 语法树读取 `internal/` 下的直接导入，按路径分段匹配。

| 范围（含子包） | 拒绝的新增依赖 | 为什么 |
| --- | --- | --- |
| domain | 自身以外首段带点的模块路径，以及 `database/sql`、`net/http`、`os`、`path/filepath`、`syscall` 和它们的子包 | 当前只用标准库。`domain/hardware.go` 的 `net.ParseIP` 是纯解析，仍允许 |
| internal 全部生产包 | 本模块 `plugins/` 下的具体实现 | 只认上面三个文件各自到 `plugins/feishu/cloudread` 的精确路径。换文件、换依赖或原导入消失都报错，理由和删除条件在 `exceptions` |
| backend、workspace | 本模块的 app、execution、httpapi、channel、store | 上层通过请求和回调驱动底层。比如 backend 直接写 Store 可能编译通过，却绕开了执行结果的统一处理 |

所有平台后缀和构建标签都扫描，包括当前不编译的文件。跳过测试文件、隐藏或下划线开头的文件和目录、testdata、vendor。`fixtures_test.go` 在内存中覆盖别名、转义、注释和字符串等情况。代价是只用于特殊构建的源码也受约束。查不到间接依赖、同文件已有导入下新增的调用、进程通信、前端和重复的业务判断。模块改名需同步常量，域名首段规则也不识别无点的外部模块。

## 重跑和验证

在仓库根执行，`go list` 只展示当前平台。定向集使用临时库和替身。进入文档中的独立实验前，按各自说明设置临时目录。

```sh
go list -f '{{.ImportPath}} {{join .Imports " "}}' ./cmd/... ./internal/...
pkgs='./internal/store ./internal/app ./internal/channel ./internal/execution ./internal/httpapi ./internal/backend ./internal/workspace ./internal/domain'
go test -p 8 -parallel 8 -count=1 -json ./internal/architecture ./internal/domain
tests=$(printf '%s\n' \
  ClaimInboxAndCreateTurnRejectsTerminalTask ClaimInboxAndCreateTurnSkipsLiveDeliveredSnapshot \
  ClaimAckLiveInbox RequeueUnacknowledgedLiveInboxAtTurnEnd \
  RecoverInterruptedRequeuesClaimedInbox RecoverInterruptedRestoresExecutingPetApprovals \
  AgentChannelReplyIsReceiptBoundAndIdempotent ChannelDeliveryRetryBackoffAndLeaseRecovery \
  PetRoundStatusWriteRecovery PetRoundAutomaticRetryAfterRestart \
  PetRoundNewInputAfterFailedClose ChannelRoundRecoveryKeepsReceipt \
  DSHTurnHasNoLiveInbox DSHSessionRotationUsesProviderSecurityDomain \
  BackendRequestCarriesLiveInbox BackendRequestCarriesTheAgentAPIForwardForEveryBackend \
  FinalizeTurnReplyIsIdempotentAndPreservesProgressAndRoutes PetRoundNotificationRollback \
  PetRoundFirstCloseFault PetRoundOwnerReopenedBeforeRetry \
  ResolveModelBackend EnvModelRepairCreatesDedicatedGroupInsteadOfUsingDifferentModel \
  DetectDistinguishesRepositoryAndBackendResults DSHStreamBuffersCommentaryAndDropsFinalDuplicate \
  TaskTransitions TurnTransitions | paste -sd '|' -)
go test -p 8 -parallel 8 -count=1 -json -run "^Test($tests)$" $pkgs
extra='^Test(ConfiguredAdaptersUsePersistedTimeouts|ConfiguredAdaptersUseTenMinuteAndTenHourDefaults|PetTurnFailoverToNextModelOnAuthError|PetTurnDoesNotFailoverOnOrdinaryError|ChannelOwnerManualModelSwitchNeverFallback)$'
go test -p 8 -parallel 8 -count=1 -json -run "$extra" ./internal/app ./internal/execution
go vet -p 8 ./internal/architecture $pkgs
git diff --check 6c233f6857a62fa0f5fd55fd4cc5f477274b40d9 HEAD
```

在 Linux/amd64、Go 1.27.4、测试提交 `244351f9` 上，按 JSON 的 pass 事件核对顶层用例。两包全测 18 个（0.195 秒），矩阵 26 个（11.028 秒），补测 5 个（1.522 秒），去重后共 47 个。九包 vet 用时 0.345 秒，差异检查 0.006 秒，以上均退出 0。未跑仓库全量。

另在临时模块复制检查器，用三个旧文件导入空的 cloudread 包。每次先用 `go test -p 8 -parallel 8 -count=1 -run '^$' ./...` 确认能编译，再跑 `go test -p 8 -parallel 8 -count=1 -run '^TestDependencyBoundaries$' ./internal/architecture`。以下五个反例均由该测试报告违规或失效例外。

| 独立样例 | 退出码 | 用时（秒） |
| --- | ---: | ---: |
| 只保留三条例外，注释和字符串提及禁用路径 | 0 | 0.148 |
| domain 导入 database/sql | 1 | 0.144 |
| backend 导入 store | 1 | 0.144 |
| app 新文件沿用 cloudread | 1 | 0.143 |
| Windows 文件带 `windows && demo` 标签导入 net/http | 1 | 0.151 |
| 删除媒体文件中的原导入但保留例外 | 1 | 0.154 |

Windows 样例另经 `GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -p 8 -tags=demo ./internal/domain` 编译通过（4.263 秒）。要在原仓快速复核同类判定，运行 `go test -p 8 -parallel 8 -count=1 -v -run '^TestDependencyFixtures$' ./internal/architecture`，13 个子用例对诊断结果做断言，预期整体通过。
