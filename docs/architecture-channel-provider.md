# 渠道提供方适配与投递边界治理（P1-3）

> 独立治理记录。保留 [历史基线](architecture-baseline.md) 与 [P0-5 云文档治理](architecture-channel-documents.md) 不动；本轮不重做飞书云文档读写隔离。

## 背景

- **目标**：沿「发送响应 → 错误分类 → 通用重试/备用投递 → 回执保存」核查渠道链路中散落的供应商判断；在隔离环境从正式装配入口接入第二个同语义测试提供方（`acme`），锁定改前行为后，选一处确有重复/跨提供方泄露的供应商判断收回适配层，验证能否在不增加中央大分支、不越界改公共模块的前提下降低下一次接入成本。
- **基线与工作区**：基线为本地 `main` `7f1eafcfbdf24c196d2b7d4b2f6cc83e06b5fd3a`，工作分支 `aha/task_1152_7c89e2`，环境为 Go 1.27.4、`linux/amd64`，独立 worktree（`AHA2-BUILDER-SERVER`）。所有验证只用临时 SQLite、临时插件目录和本地假 HTTP 传输，不接触真实账号或外部服务。
- **同语义对比边界**：本轮评价的是「接入同协议（`channel-runtime/v1` + `assistant_dm` / `group_digital_human` + 群文本备用通道）的第二种渠道提供方」，不等价于引入新协议版本、全新账号体系或新存储模型。
- **必须保持的行为与硬边界**：
  - 保留飞书全部现有行为：正常投递、暂时/永久失败、月限 `99991403`（允许备用的群转备用、禁止转群的私聊直入死信）、未知结果（含月限码配 `unknown`）不置月限也不转备用、历史存在未知尝试禁止转备用、原回执与去重、权限校验与错误码语义。
  - 改动严格限定在 `internal/channel`、对应适配层及其专属测试与本文档；**不改** `internal/app`、`internal/store`、`internal/domain`、`internal/httpapi`、`cmd/aha`（公共装配入口）、`web/`、`internal/architecture`、数据库迁移、权限或 Prompt。

## 从入口到结果

下表按当前源码核对「出站投递与备用切换」路径（静态源码核对 + 测试实测）：

| 步骤与代码位置 | 谁决定 | 谁写入 | 哪些写入必须一起成功 | 谁恢复或取消 |
| --- | --- | --- | --- | --- |
| 领取与租约（`internal/channel/service.go:ClaimDeliveries`、`internal/channel/delivery_provider.go`、`internal/store/channel_runtime.go:ClaimChannelDeliveries`） | `Service` 先校验 `channel.delivery.claim` scope，再在**领取前**解析权威提供方（有 `claims.PluginID` 时直查 `ChannelPlugin`，仅含 `InstanceID` 时查 `ChannelInstance` 并对空 `ProviderKey` 补查 `ChannelPlugin`）；识别成功后再由 Store 按会话顺序领取，若命中已注册 `DeliveryProvider` 则由适配器决定是否先走备用 | Store 写 `channel_delivery_outbox(state='leased', attempts+1)` 与 `channel_delivery_attempts(outcome='leased')` | 租约过期回收、失效路由跳过、领取状态更新和尝试行插入同事务提交 | 领取前提供方识别失败直接报错，不占 `leased`、不增 `attempts`；领取后租约到期由下次 `ClaimChannelDeliveries` 回收，已打 `transport='feishu_webhook'` 围栏的过期租约由 `expireHookLeases` 转 `dead_letter + unknown` |
| 原生发送与错误分类（`plugins/feishu/main.go:deliver`、`plugins/feishu/delivery_failure.go`） | 插件调用外部 API，将 HTTP 状态码、业务码与传输异常映射为 `(error_code, certainty, permanent)` | 无本地持久状态，通过 `/ack` 或 `/nack` 回报核心 | 单次发送结果由插件在租约内回报 | 插件崩溃时依赖核心租约超时回收；不确定传输失败受 55 分钟窗口限制，其余受 12 次尝试上限限制 |
| 通用 NACK 与备用分流（`internal/channel/service.go:NackDelivery`、`internal/channel/delivery_provider.go`、`internal/channel/feishu_webhook.go`） | `Service` 先校验 `channel.delivery.ack` scope 与 `certainty`，再解析权威提供方（读取失败或空 `ProviderKey` 明确报错，不与合法无适配器混为一谈），最后按 `ProviderKey` 分派给 `DeliveryProvider.HandleDeliveryNack` | 飞书适配器经 `PrepareFeishuHook` 打发前围栏、写配额表并由 `FinishFeishuHook` 写终态；未走备用时由 `NackChannelDelivery` 写 `pending` 或 `dead_letter` | `PrepareFeishuHook` 在发 HTTP 前同事务写 `transport='feishu_webhook'` 与月限标记；`FinishFeishuHook` 同事务更新 outbox、attempt 与 webhook 状态 | 提供方识别失败时原租约保留，可安全重试；备用发送无幂等键，网络异常/崩溃后统一落 `dead_letter + unknown`，由 Owner 手动 replay/skip |
| 回执保存（`internal/channel/service.go:AckDelivery`、`internal/store/channel_runtime.go:AckChannelDelivery`） | 核心校验 `channel.delivery.ack` scope 与当前租约 | Store 写 `delivered`、`provider_message_id`、`outcome_certainty='provider_accepted'` 及尝试终态 | outbox 状态、确认卡片 `provider_message_id` 绑定、attempt 终态与话题参与记录同事务提交 | 同 `lease_id` + 同 `provider_message_id` 重复 ACK 幂等返回成功；冲突租约返回 `store.ErrChannelRevision` |

## 历史证据与供应商判断清点

### 历史窗口与对照提交

在基线 `7f1eafcfbdf24c196d2b7d4b2f6cc83e06b5fd3a` 上运行变更历史脚本：

```sh
python3 -B <skill>/scripts/change_history.py . --ref 7f1eafcfbdf24c196d2b7d4b2f6cc83e06b5fd3a --scan 200 --limit 200 --depth 2 --max-files 30
```

- **窗口与过滤**：非浅克隆，扫描最近 200 个提交（2026-12-12 至 2026-12-15），按 `--max-files 30` 排除 6 个大提交，有效样本 194 个。
- **高频协同对**：`internal/channel` 共出现 32 次，与 `internal/store` 共变 20 次（lift 1.895，样本含 `af2a39ad`、`23e4ddd4`、`03ec6475`），与 `internal/httpapi` 共变 18 次（lift 1.984，样本含 `73272dc0`、`03ec6475`、`c3a90549`）。`internal/channel/service.go` 单个文件被修改 25 次，位列全仓并列第一。
- **回看两个指定历史提交（源码核对）**：
  - `23e4ddd4`（17 文件）：修复飞书重启后身份查询失败。机器人身份校验与复用同时落在插件 `plugins/feishu/bot_identity.go`、进程启动 `internal/channel/process.go:195`（`plugin.ProviderKey == "feishu"` + `feishuOpenID`）和 `internal/store/feishu_bot_identity.go`。
  - `03ec6475`（11 文件）：处理飞书明确月限 `99991403` 并保护重试预算。修改同时横跨插件 `plugins/feishu/delivery_failure.go`（把 `99991403` 归为 `feishu_monthly_quota_exceeded` + `confirmed_failure` + `permanent=true`）、核心 `internal/channel/feishu_webhook.go`、`internal/store/feishu_webhook.go`、`internal/httpapi` 和 Web。

### 当前散落点清点（区分已收回、未动与跨界）

1. **本轮收回适配层的散落点（`internal/channel` 内）**：
   - `internal/channel/service.go:1979-1987`（改前）：`ClaimDeliveries` 直接检查 `item.CheckFeishuWebhook` 并调用 `s.deliverFeishuHook`。
   - `internal/channel/service.go:2007-2013`（改前）：`NackDelivery` 直接判断 `errorCode == store.FeishuMonthLimit && certainty == "confirmed_failure"`，**未校验当前实例的 `ProviderKey`**，调用 `s.deliverFeishuHook` 后无条件设置 `permanent = true`。
     - **改前实测反证（跨提供方判断泄露）**：在可达基线提交 `62c57860` 的独立隔离 worktree 上通过临时 overlay 注入 `TestProbePreChangeCrossProviderLeak` 实测（退出 0，0.536s），非飞书提供方 `acme` 提交 `NackDelivery(..., errorCode="feishu_monthly_quota_exceeded", certainty="confirmed_failure", permanent=false)` 时，原代码将其静默改为 `state=dead_letter`。同时，若 `acme` 提交自己的月限码 `acme_monthly_quota_exceeded`，改前无法在不改 `Service.ClaimDeliveries`/`Service.NackDelivery` 的情况下接入其备用通道或强制死信策略。
   - `internal/channel/feishu_webhook.go:271-302`（改前）：飞书自定义机器人的 HTTP/业务码响应解释（3xx/429/408/5xx/非2xx/64KiB/JSON/`11232`/`code`/`StatusCode`）直接内联在 `Service.postFeishuHook` 中。

2. **本轮有意保持不动、留作后续治理的 `internal/channel` 散落点（静态核对）**：
   - `internal/channel/process.go:195,233`：按 `plugin.ProviderKey == "feishu"` 读取 `FeishuBotOpenID`，并无条件读取 `FeishuGroupMessageAllowlist`。
   - `internal/channel/service.go:373,895,2140,2262,2517`：话题列表、菜单重置、入站群全量接收/话题唤醒、入站未下载文件提示硬编码 `ProviderKey == "feishu"`。
   - `internal/channel/onboarding.go:166`：Secret ref 路径硬编码 `"/feishu/"`（而 `service.go:1688` 已使用 `item.ProviderKey`）。
   - `internal/channel/onboarding_options.go:104,129` 与 `internal/channel/feishu_groups.go:34`：飞书权限目录与群列表刷新。

3. **跨界散落点与最小接口需求（只读实证，本轮不改）**：
   在测试中实现第二个提供方 `acmeDeliveryProvider` 并结合故障注入复审（S1/S2），不修改 `internal/store` 与 `internal/domain` 暴露出五处精确的跨界最小接口需求：
   - **`store.ChannelInstance` 吞 `ChannelPlugin` 错误**：`internal/store/channels.go:218` 读插件行失败时不返回错误，导致 `ProviderKey` 静默为空。本轮在 `internal/channel/delivery_provider.go` 通过优先查 `ChannelPlugin(claims.PluginID)` 及对空 `ProviderKey` 补查 `ChannelPlugin(instance.PluginID)` 兜底消除影响；长期应在 `store` 层区分 `sql.ErrNoRows` 与底层读取错误，或直接由 `ChannelCapabilityByHash` JOIN `provider_key` 填充进 `RuntimeClaims`，届时 `ClaimDeliveries` 空轮询可同时回到 0 次额外查询。
   - **每条尝试的确定性未暴露**：`channel_delivery_attempts` 表已有 `certainty` 列（`internal/store/feishu_webhook.go:38`），`PrepareFeishuHook` 直接用 SQL 过滤 `certainty='confirmed_failure'`，但 `domain.ChannelDeliveryAttempt` 未包含 `Certainty` 字段。外部适配器只能读取 `ChannelDelivery.OutcomeCertainty`（最后一次结果）和 `FinishedAt`，若出现「第 1 次 `unknown` → 第 2 次非月限 `confirmed_failure` → 第 3 次月限」序列，无法仅靠公开 domain 结构体追溯第 1 次的不确定记录。**最小需求**：在 `domain.ChannelDeliveryAttempt` 增加 `Certainty string` 并在 `Store.ChannelDeliveryAttempts` 中一并读取。
   - **发前围栏与崩溃租约回收绑定飞书表**：`internal/store/channel_runtime.go:282,291,322,353` 与 `feishu_webhook_delivery.go` 把 `channel_feishu_webhooks`、`CheckFeishuWebhook`、`transport='feishu_webhook'` 发前围栏及 `expireHookLeases` 写死在飞书命名下。未跨界前，`acme` 测试适配器只能在 HTTP 返回后调 `AckChannelDelivery`/`NackChannelDelivery`，若进程在 HTTP POST 发出后、提交前崩溃，租约超时会回到 `pending` 而非 `dead_letter + unknown`。**最小需求**：在 `store` 抽象出与供应商无关的发前围栏原语（`ReserveDeliveryFallback(ctx, instanceID, deliveryID, leaseID, transport)` / `FinishDeliveryFallback(...)`）和通用 `transport != ''` 过期转 `dead_letter + unknown` 规则。
   - **配额与限速持久化**：`channel_feishu_quota` 与 `channel_feishu_hook_rate` 仅支持飞书。**最小需求**：若第二个提供方需要跨重启共享配额窗口与发送节流，应按 `(provider_key, scope)` 泛化配额/限速存储接口，而非再建第二套表。
   - **插件侧与核心侧边界**：`internal/architecture/dependencies_test.go` 禁止 `internal/*` 导入 `plugins/*`，飞书原生发送的响应解释继续留在独立模块 `plugins/feishu/delivery_failure.go`，备用 Webhook 响应解释留在 `internal/channel/feishu_webhook.go` 的 `feishuDeliveryProvider` 内，两端通过 `channel-runtime/v1` 稳定错误码和 `outcome_certainty` 契约衔接，不反向引入编译依赖。

## 改造方案与增量修复（含 S1/S2/S3）

- **初版适配层（`a124358f`）**：
  - 新增 `internal/channel/delivery_provider.go`：定义 `DeliveryProvider`（`ProviderKey()`、`TryClaimFallback(...)`、`HandleDeliveryNack(...)`）与 `DeliveryFallbackResult{Handled, ForcePermanent}`；提供 `DefaultDeliveryProviders()` 与按 `ProviderKey` 建索引的 `indexDeliveryProviders`。
  - 修改 `internal/channel/service.go`：`Config` 增加可选字段 `DeliveryProviders []DeliveryProvider`（默认 `nil` 自动装配 `DefaultDeliveryProviders()`，**`cmd/aha/main.go` 零改动**；传非 `nil` 空切片可关闭默认适配器用于漏装对照）。`ClaimDeliveries` 与 `NackDelivery` 删去飞书硬编码判断。
  - 修改 `internal/channel/feishu_webhook.go`：新增 `feishuDeliveryProvider` 封装 `CheckFeishuWebhook` 判断与 `isFeishuQuotaExhausted(errorCode, certainty)`；将 `postFeishuHook` 内联的响应解释抽为纯函数 `classifyFeishuWebhookResponse(resp, err)`。
- **增量修复（`09917059`、`75a2fe0e`）**：
  - **M1（`09917059`）**：使用 `gofmt` 对齐 `service.go` 的 `Config` 与 `provider_baseline_test.go` 的 `providerTestEnv`，所有改动 Go 文件 `gofmt -l` 无输出。
  - **S1 修复（`75a2fe0e`）**：在 `deliveryProvider(ctx, claims)` 中严格区分「提供方识别失败」与「合法无适配器提供方」——`claims.PluginID != ""` 时直接调用 `s.store.ChannelPlugin(ctx, claims.PluginID)`；仅含 `InstanceID` 时调用 `s.store.ChannelInstance(ctx, claims.InstanceID)`，若 `ProviderKey == ""` 则显式补查 `s.store.ChannelPlugin(ctx, instance.PluginID)` 暴露底层错误或空 `ProviderKey` 错误。表故障时 `NackDelivery` 明确返回错误、保留原租约，绝不静默落成普通 NACK。
  - **S2 修复（`75a2fe0e`）**：将 `s.deliveryProvider(ctx, claims)` 前置到 `s.store.ClaimChannelDeliveries(...)` **之前**（仍位于 `claims.Scopes["channel.delivery.claim"]` 权限校验之后），且带 `claims.PluginID` 的真实调用路径复用 `ChannelPlugin` 不再冗余读取 `channel_instances`。任何提供方识别失败都在领取前返回，绝不先占 `leased`、不增 `attempts`、不留未结束 attempt。
  - **S3 回归与变异验证（`75a2fe0e`）**：在 `internal/channel/provider_fault_test.go` 补充飞书群「`FeishuMonthLimit + unknown` 不置月限、不转备用、原通道可重试成功」对照测试，并通过 overlay 去掉 `&& certainty == "confirmed_failure"` 验证断言能直接拦下变异。
- **备选方案与取舍**：
  - 备选一：保留现状、只在 `NackDelivery` 加 `if instance.ProviderKey == "feishu"`。代价小，但接入第二个提供方时仍需在 `ClaimDeliveries` 和 `NackDelivery` 增加中央分支。
  - 备选二：把 `ProviderKey` 缓存在 `Service` 内存 map 里省掉空轮询查询。虽然可省掉空轮询单次主键点查，但运行中插件表故障或禁用变更会被旧缓存掩盖，违反 S1 的严格错误暴露要求，因此不采用内存缓存。
  - 备选三：把整套 `store` 备用表与 `httpapi` 路由一并泛化。越界改动调度/存储/网关线，不符合本轮边界且迁移风险高。

## 验收与实测结果

### 实测命令与结果（`GOMAXPROCS=2`，`-p 2 -parallel 2`）

运行环境：`TMPDIR` 与 `GOTMPDIR` 均指向本轮独享目录 `/srv/build/users/kaikai/tmp-for-build/task-1152.6vBXcUF4`。代码提交链：`7f1eafcf`（基线）→ `62c57860`（改前基线锁定测试）→ `a124358f`（适配层初版试点）→ `154319e5`（初版文档）→ `09917059`（M1 格式修正）→ `75a2fe0e`（S1/S2 修复与 S1/S2/S3 回归测试）。

| 检查项 | 命令（均在 `GOMAXPROCS=2` 下运行） | 退出码 | 用时 | 结论 |
| --- | --- | ---: | ---: | --- |
| 改前基线三组（可达提交 `62c57860`，隔离 worktree 实测） | `go test -p 2 -parallel 2 -count=1 -v -run '^Test(ChannelProviderDiscoveryAndRejection\|FeishuDeliveryBaselineMatrix\|SecondProviderGenericBaseline)$' ./internal/channel` | 0 | 1.132s | 实测：改前飞书矩阵、发现/拒绝、`acme` 通用路径全部锁定 |
| 改前跨提供方泄露探针（可达提交 `62c57860`，overlay 实测） | `go test -overlay <scratch>/probe_62c57860_overlay.json -p 2 -parallel 2 -count=1 -v -run '^TestProbePreChangeCrossProviderLeak$' ./internal/channel` | 0 | 0.536s | 实测：改前 `acme` 传 `feishu_monthly_quota_exceeded` + `permanent=false` 被误转为 `dead_letter` |
| S1/S2 故障复现（在 `154319e5` 上运行 `provider_fault_test.go`） | `go test -p 2 -parallel 2 -count=1 -v -run '^Test(DeliveryProviderFaultS1PluginTableUnavailable\|DeliveryProviderFaultS2ClaimDoesNotLeaseOnLookupFailure\|FeishuMonthlyCodeWithUnknownCertaintyDoesNotTriggerFallbackOrQuota)$' ./internal/channel` | 1 | 1.663s | 实测复现：S1 静默返回 nil 不报错、S2 留下 `state=leased, attempts=1` 与未结束 attempt |
| 格式检查 `gofmt -l`（`75a2fe0e`） | `gofmt -l internal/channel/{delivery_provider,feishu_webhook,service,provider_baseline_test,provider_pilot_test,provider_fault_test}.go` | 0（无输出） | <1s | 静态验证：零格式问题 |
| 架构与 `internal/channel` 全量（`75a2fe0e`） | `go test -p 2 -parallel 2 -count=1 ./internal/architecture ./internal/channel` | 0 | 0.027s / 35.959s | 实测：全部通过，架构依赖边界零违规 |
| `internal/channel` 定向竞态验证（`75a2fe0e`） | `go test -p 2 -parallel 2 -count=1 -race -run '^Test(ChannelProviderDiscoveryAndRejection\|FeishuDeliveryBaselineMatrix\|SecondProviderGenericBaseline\|SecondProviderAdapterFullLifecycle\|CrossProviderIsolationAndNoLeak\|MissingAdapterWiringControl\|ClassifyFeishuWebhookResponse\|DeliveryProviderFaultS1PluginTableUnavailable\|DeliveryProviderFaultS2ClaimDoesNotLeaseOnLookupFailure\|FeishuMonthlyCodeWithUnknownCertaintyDoesNotTriggerFallbackOrQuota\|FeishuWebhook\|MediaDelivery\|InboundOwnerAndGroupScopesAreServerEnforcedAndIdempotent)$' ./internal/channel` | 0 | 49.221s | 实测：含 S1/S2/S3 全部通过，无数据竞争 |
| `internal/httpapi` 竞态回归（`75a2fe0e`） | `go test -p 2 -parallel 2 -count=1 -race -run '^Test(FeishuWebhook\|ChannelRuntime)' ./internal/httpapi` | 0 | 53.236s | 实测：多源群/私聊备用与运行时协议回归通过 |
| 飞书插件独立模块竞态（`75a2fe0e`） | `(cd plugins/feishu && go test -p 2 -parallel 2 -count=1 -race ./...)` | 0 | 2.036s + 3.544s | 实测：`plugins/feishu` 与 `plugins/feishu/cloudread` 全量通过 |
| 静态检查 `go vet`（`75a2fe0e`） | `go vet -p 2 ./internal/architecture ./internal/channel ./internal/httpapi` 及 `(cd plugins/feishu && go vet -p 2 ./...)` | 0 | <2s | 静态验证：无告警 |
| 漏装默认适配器反例（`75a2fe0e`，overlay 编译 + 断言） | 仅将 `DefaultDeliveryProviders()` 改为 `return nil`，先 `-run '^$'` 后 `-run '^Test(FeishuDeliveryBaselineMatrix\|MissingAdapterWiringControl)$'` | 0 / 1 | 0.009s / 1.088s | 实测：可编译，目标断言失败（`default wiring should deliver via feishu adapter: state=pending posts=0` 与 `prior unknown must block fallback`），证明默认正式装配接线确实被检查 |
| S3 `certainty` 变异检查（`75a2fe0e`，overlay 编译 + 断言） | 仅将 `isFeishuQuotaExhausted` 改为 `return errorCode == store.FeishuMonthLimit`，先 `-run '^$'` 后 `-run '^TestFeishuMonthlyCodeWithUnknownCertaintyDoesNotTriggerFallbackOrQuota$'` | 0 / 1 | 0.008s / 0.734s | 实测：可编译，目标断言失败（`monthly+unknown` 被错误转为 `state=delivered` 走备用），证明 `certainty == "confirmed_failure"` 守卫确实被检查 |
| 依赖方向与差异检查（`75a2fe0e`） | `go list -p 2 -deps ./internal/channel \| grep 'plugins/'` 及 `git diff --check 7f1eafcfbdf24c196d2b7d4b2f6cc83e06b5fd3a HEAD` | 1（无匹配） / 0 | <1s | 静态验证：`internal/channel` 零插件依赖，无尾随空格或格式问题 |

### 验收矩阵覆盖核对

- **覆盖场景（飞书 + 第二个同语义提供方 `acme` 均实测）**：正常成功（含同 lease 重复 ACK 去重）、暂时失败（退避重试后成功，不触备用）、永久失败（`dead_letter` 且不阻塞后续投递）、额度耗尽（允许备用的群走备用并落回执、月限窗口内后续群消息在 `ClaimDeliveries` 直接走备用、禁止转群的私聊直入 `dead_letter` 且群备用 0 请求）、未知结果（不触备用、月限码配 `unknown` 不置月限也不转备用、历史未知阻断后续跨通道备用）、备用成功/未知/拒绝结果分类。
- **故障注入与恢复（实测）**：`channel_plugins` 改表名故障下飞书月限 NACK 明确报错、保留原租约且不置月限，表恢复后同租约一次投递成功且重放去重不重复发；`channel_instances` 与 `channel_plugins` 改表名故障下无适配器 `acme` 在 `ClaimDeliveries` 领取前即失败，outbox 保持 `pending`、`attempts=0`、0 条 attempt，恢复后单次领出并正常确认；带 `claims.PluginID` 的真实路径复用 `ChannelPlugin` 查询，不受 `channel_instances` 冗余读取影响。
- **权限、回执与去重（实测）**：重复入站返回原回执 ID、同 ID 不同 digest 返回 `store.ErrChannelInboxDigest`、非 Owner 私聊拒收（`owner_required`）、非 `@` 群聊拒收（`mention_required`）、缺少 scope 返回 `ErrCapabilityScope`（故障期间仍优先于 DB 读取）、非法 `certainty` 返回 `invalid_envelope`（故障期间仍优先于 DB 读取）、冲突 lease ACK 返回 `store.ErrChannelRevision`。
- **漏装、未知提供方与跨提供方隔离（实测）**：空插件目录或未知 `pluginID` 被 `CreateInstance` 拒绝（`not found`）；坏 SHA-256、不兼容协议版本、缺端点被标为不可用并拒绝（`unavailable`）；`DeliveryProviders: []DeliveryProvider{}` 与 overlay 摘除 `DefaultDeliveryProviders` 均被断言检出；`acme` 传 `feishu_monthly_quota_exceeded`、飞书传 `acme_monthly_quota_exceeded`、无适配器提供方 `plain` 传任意月限码均互不串扰。

## 验收后的判断

| 同口径指标 | 改前（`7f1eafcf` / `62c57860`） | 改后（`75a2fe0e`） | 变化原因 |
| --- | --- | --- | --- |
| 新增同语义提供方在 `Service` 通用投递控制面（`ClaimDeliveries` / `NackDelivery`）需修改的业务判断位置 | 3 处：`Service.ClaimDeliveries`、`Service.NackDelivery`、以及在 `Service` 上新增独立备用/响应解释方法 | **0 处修改 `Service` 通用投递判断**（注意：此处“零修改”仅指 `Service` 通用分派与判断逻辑；新增真实提供方仍须编写 `DeliveryProvider` 实现、在装配列表注册、交付 `channel-runtime/v1` 插件与 manifest，若需持久化发前围栏/配额还须扩展 `store`/`domain`） | 将按 `ProviderKey` 的分派、额度耗尽判断与备用响应解释收回 `DeliveryProvider` 适配层 |
| 跨提供方错误码隔离与读取故障保护 | 不隔离：非飞书传 `feishu_monthly_quota_exceeded` 被误改 `permanent=true`；初版 `a124358f` 存在插件表读取错被吞（S1）与领取后查实例失败先占租约（S2） | 严格按权威 `ProviderKey` 分派，未知或他方提供方不串扰；插件/实例读取失败在领取前或 NACK 前明确报错，不与合法无适配器混为一谈 | `deliveryProvider` 前置至领取前，优先查 `ChannelPlugin(claims.PluginID)` 并对空 `ProviderKey` 补查显式报错 |
| 实际涉及与必须协作的模块 | 仅 `internal/channel` 即可验证通用投递与适配分发；跨重启发前围栏/配额仍需协作 `internal/store` + `internal/domain` | 同左；本轮零改动 `app`/`store`/`domain`/`httpapi`/`cmd/aha`/Web | 严格遵守隔离边界，并已通过 `acme` 试点与 S1/S2 复现实证出精确的跨界最小接口需求 |
| 额外代价与空轮询开销 | 无抽象层；空轮询 0 次提供方查询 | 新增 1 个 90 行接口文件，无外部依赖；**空轮询额外开销**：每次 `ClaimDeliveries`（含空批次）与 `NackDelivery` 前多 1 次权威提供方查询——真实路径（`claims.PluginID != ""`）为 1 次 `channel_plugins` 主键点查（单表，不查 `channel_instances`），仅含 `InstanceID` 路径为 1 次 `ChannelInstance` 查询（异常空 `ProviderKey` 时补 1 次 `ChannelPlugin`）。在插件 500ms 空轮询下每实例约每秒 2 次 SQLite 主键点查 | 用领取前 1 次主键点查换取彻底杜绝领取后查询失败导致先占租约（S2）与吞错静默降级（S1），且无需引入脏缓存；后续跨界把 `provider_key` 并入 `ChannelCapabilityByHash` 后可将空轮询额外开销降回 0 |

- **结论与适用范围**：本次最小试点及 S1/S2/S3 增量修复在 `internal/channel` 边界内收益明确——消除了通用出站投递链中的飞书硬编码判断、跨提供方错误码泄露、插件表故障静默降级与领取后查实例先占租约问题。**“零修改”仅限 `Service` 通用投递控制判断本身**：接入一个真实的新渠道，仍需完成适配器实现与注册、进程外 `channel-runtime/v1` 插件及 manifest；若要获得与飞书同等的跨崩溃发前围栏与持久化月配额，则需按上文跨界最小接口需求在独立任务中扩展 `internal/store` 与 `internal/domain`。
- **未测事项与下一次复核条件**：
  - 未启动完整 `aha2 serve` 进程、未拉起真实插件子进程、未连真实飞书租户、未跑全仓测试和前端浏览器测试、未测 Windows 实机。
  - 下一次复核条件：并行分支合并进 `main` 联验，或准备在 `internal/store`/`internal/domain` 落「`ChannelCapabilityByHash` 携带 `provider_key`、通用备用发前围栏、`ChannelDeliveryAttempt.Certainty`」时复核。
- **回退方案**：按提交链逆序 `git revert` 即可恢复原状；无数据库迁移、无配置格式变更，旧数据 100% 兼容。
- **可迁移经验与不适用反例**：
  - **可迁移经验**：用 `go test -overlay` 分别做「改前行为探针」「仅摘除默认装配行的可编译反例」「去掉单个守卫条件的变异检查」，并配合独立 SQLite 改表名故障注入验证读取失败时的租约与错误边界，能在不改业务代码或跨界模块的前提下验证接线与容错真实生效。
  - **不适用反例**：如果某个提供方需要全新的 SQLite 表结构、跨事务原子发前围栏或不同的入站权限模型（例如非 DM/群双端点协议），仅靠内存级 `DeliveryProvider` 适配层不足以覆盖，必须在存储层和领域契约层先定义稳定原语，不能强行塞进适配层回调里拼凑跨事务一致性。
