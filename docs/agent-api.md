# Agent API

Agent API 让本地、WSL 和 SSH Workspace 中的 Agent 通过 HTTP 使用 AHA2 控制面能力，
不要求远程环境安装 AHA CLI。

## 配置与认证

Agent API 地址由 AHA 自动选择，普通 Workspace UI 不提供模式、地址或“测试连接”控件。
`aha2 serve --agent-api-url <url>`（或 `AHA2_AGENT_API_URL`）只配置可选的控制面基址：
地址必须是 `https://`，或 loopback 的 `http://127.0.0.1` / `http://[::1]` / `http://localhost`。
非 loopback 明文 HTTP 无法配置、也不会被自动探测选中；`--allow-insecure-agent-api`
和 `AHA2_ALLOW_INSECURE_AGENT_API` 已被移除，仅为旧服务定义保留为无效果的兼容参数。

未配置基址时，AHA2 从监听端口生成 loopback URL。自动选择顺序为：

1. Native Workspace：本机 loopback 直连；
2. SSH Workspace：复用已有 SSH 连接建立反向隧道，把 AHA 的 loopback 地址送到工作区；
3. WSL Workspace：WSL2 的 localhost 转发到 Windows 宿主；宿主网关地址只在基址为 HTTPS 时使用；
4. 隐藏的手动 HTTPS 覆盖：仅在高级设置中配置，作为前三者都失败时的排障出口。

旧版本保存的局域网明文地址在升级时会被禁用，并在 Workspace/高级设置中留下迁移说明；
仍被允许的旧地址（HTTPS 或 loopback）保留为隐藏覆盖。迁移不会阻止已有任务启动。

启动参数只提供初始默认值。Owner 可在“高级设置 → 其他设置 → Agent API 高级覆盖”中
持久化一个排障用基址；普通 Workspace 只显示自动选择结果（直连 / SSH 反向隧道 /
不可用及原因）。手工覆盖不会取代自动路径，只有自动探测全部失败时才使用。

每个 Turn 获得独立的 `AHA2_AGENT_API_TOKEN`。它是仅内存保存的 Bearer capability，
绑定 Task、Agent 和 Turn，Turn 结束立即撤销，且不进入 Prompt、Context、数据库或日志。

```text
Authorization: Bearer <AHA2_AGENT_API_TOKEN>
```

JSON 请求必须使用 UTF-8，并发送 `Content-Type: application/json; charset=utf-8`。
Windows PowerShell 5.1 不应直接把含中文的字符串作为 `-Body`，应显式发送 UTF-8 字节，
否则中文可能在请求发出前被永久替换成问号：

```powershell
$json = $payload | ConvertTo-Json -Depth 6
$body = [Text.Encoding]::UTF8.GetBytes($json)
Invoke-RestMethod -ContentType 'application/json; charset=utf-8' -Body $body
```

## Turn 状态

```text
GET   /api/v1/agent/capabilities
PATCH /api/v1/agent/turn/memory
POST  /api/v1/agent/turn/attachments
POST  /api/v1/agent/turn/attachments/materialize
POST  /api/v1/agent/turn/messages
POST  /api/v1/agent/collaboration/batches
GET   /api/v1/agent/project/workspaces
GET   /api/v1/agent/project/runtimes
POST  /api/v1/agent/tasks
GET   /api/v1/agent/tasks/{task}
```

PATCH 请求直接提交要更新的字段。`status`、`next_steps` 和 `open_questions` 按字段整体替换；`add_constraints` 追加约束，`remove_constraints` 按原文移除。目标真实变化时提交 `current_goal` 和 `goal_reason`。`goal_change_type` 可填 `set`、`revise`、`pause`、`resume`、`complete` 或 `reopen`，默认 `revise`。服务端会把变更记为目标事件并更新 Task 的权威目标。普通进度沿用原目标。

`lines` 记录并行分线。下面的请求新增 `device-test`，并关闭已有的 `docs`：

```json
{"lines":[{"id":"device-test","title":"在设备上验证","owner":"other","who":"实验室同事","state":"waiting","step":"安装包已发","blocker":"等设备空闲","plan":"请实验室同事确认下一个可用时段"},{"id":"docs","state":"closed"}]}
```

- `id` 在任务内唯一，匹配 `^[a-z0-9][a-z0-9_-]{0,31}$`。新分线还需 `title`、`owner` 和 `state`，初始状态可用 `open`、`waiting` 或 `blocked`。
- `owner` 可填 `self`（任务自己）、`owner` 或 `other`。`other` 要用 `who` 写清负责的人或团队。服务端会清空其他负责方的 `who`。
- 按 `id` 合并，没提交的线和字段保留原值。`step`、`blocker`、`plan` 可用空字符串清空。显式写 `state: closed` 关闭，写 `state: open` 可用原 ID 重开。
- 未闭环最多 8 条。`title`、`who`、`step`、`blocker`、`plan` 每项最多 200 个字符。服务端填写 `opened_at`、`updated_at`、`closed_at`，状态卡保留最近闭环的 8 条，事件历史保留所有开线、更新、闭环和重开记录。重复提交相同内容只记一次。
- PATCH 返回 `memory`，有分线时可在 `memory.lines` 读取。GET `/api/v1/agent/tasks/{task}` 也返回状态卡。

Task Memory 的旧 decisions/facts/progress/verification/next_actions 数组只为兼容和迁移保留。Task Memory 页面和 Agent 状态显示当前目标及最近 20 次目标变更。进度消息会立即写入 Conversation 并通过 Event Hub 推送。
只有 Main Agent 可以修改 Memory 和提交协作批次；协作请求提交后立即由 AHA 编排。
最终回复只包含自然语言，不再携带 Turn checkpoint。

### 读取本 Task 的附件

优先用 `aha2_core.attachment_materialize`；没有这个 MCP 工具时，用 `POST /api/v1/agent/turn/attachments/materialize`。两者只收 `{"attachment_id":"<附件 ID>"}`，成功时返回 `path`（执行主机上的绝对路径）、`size`（字节数）、`sha256` 和 `media_type`。不返回文件内容，也不解包。附件 ID 可从当前 Task 的附件索引取得；不接受 Task ID、文件名、目标路径或 URL。

使用当前活跃 Turn 的 Agent capability，不需要 Owner 会话。宠物和普通 Task 都只能取自己的 Task 附件，子 Agent 也只能写到自己的 scratch。服务端从受控文件存储流式复制，校验字节数和 SHA-256，在已存在的 scratch 中用随机文件名发布，不覆盖已有文件。复制失败或超限时不保留半成品；进程被强杀或主机断电时，遗留文件随 Task scratch 清理。每次成功调用都会生成一份副本，读完可自行删除；如果响应丢失，重试可能生成第二份完整副本。审计记录附件 ID、大小和结果，不记内容或路径。

每份附件默认上限为 64 MiB，可用 `aha2 serve --attachment-materialize-max-mib <1-200>` 调整，不改变上传或上下文内联上限。超限返回 HTTP `413` / `attachment_too_large`，缺失或属于其他 Task 的附件统一返回 `404` / `attachment_not_found`。MCP 以工具错误返回同样的错误码。内容和记录不符时返回 `attachment_integrity_failed`；scratch 不存在、不安全或无法写入时返回 `attachment_scratch_unavailable`。

Native 使用本机文件系统；POSIX SSH 和 WSL 用执行主机上的 `python3` 写入 scratch。Windows SSH 暂不支持，不会回退到控制面主机写文件。任何附件内容都应按不可信输入处理。

### 发附件给另一个 Task

- 普通 Main 使用 `aha2_core.task_message`，传 `target_task_id`、可选的 `content` 和 `attachment_ids`。目标必须是同一 Project 下另一个可写的普通 Task。附件 ID 必须属于发送方 Task。
- 宠物使用现有的 `aha_send_task_message`（`POST /api/v1/pet/mcp`），传 `task_id`、可选的 `content` 和 `attachment_ids`。需要当前可写 Main Turn 的 capability 和 owner 开启的 `message_tasks`。目标沿用宠物发消息的范围，包括可写的跨 Project 目标，启动草稿仍需要原有权限。宠物也可以绑定已在目标 Task 下的未发送附件。

新文件先用 multipart 上传到发送方的 `POST /api/v1/agent/turn/attachments`。发送时只传附件 ID。发送方的已绑定附件、未绑定附件以及以前 Turn 上传的附件都可用。每条消息最多 8 份附件，转存的单份文件上限为 200 MiB。附件缺失或归属不符时返回 `attachment_not_found`，单份超限返回 `attachment_too_large`。目标端读取时仍按上文的 materialize 上限执行。

服务端在同一个事务内创建目标附件记录、绑定消息并写入 `attachment.transfer` 审计。两个 Task 的附件记录各自独立，文件内容复用持久存储里的同一份数据。结果的 `message_id` 是已经写入的消息，`attachment_ids` 按请求顺序返回目标 ID。已经属于目标 Task 的未绑定附件保留原 ID。目标正在运行时，消息仍可入队，此时 Turn ID 可能为空。收到 `schedule_failed` 表示消息和附件已保存、Turn 调度失败，重复调用会再写一条消息。

### 协作批次重复 assignment

同一个 Main Turn 内，同一个子 Agent 只能有一条 `assignment`；同一批次的 `actions`
里也不能重复出现同一个 `agent_id`。重复派发不会静默丢弃：

- 全部 action 被拒时返回 `409`，`ok=false`，`error` 固定为
  `collaboration_assignment_duplicate`，`rejected_agents` 中给出被拒绝的
  `agent_id`、`code`、`reason` 与 `message`。
  `reason` 为 `duplicate_in_turn`（该 Turn 已派发过该 Agent）或
  `duplicate_in_batch`（同一批次内重复）。同批判重按请求里的 `agent_id` 独立判断，
  即使前一个同名 action 因配置错误没有入队，后一个也会被拒绝。
- 部分 action 成功时仍返回 `409` 和同样的失败结构，但额外携带 `batch_id`、
  `created_agents` 与 `accepted_agents`；已接受的 Agent 已经入队，可以继续等待该批次，
  被拒的 Agent 需要在新的 Main Turn 重新派发。
- 正常批次仍返回 `202`。新的 Main Turn 对同一子 Agent 的 assignment 不受影响。

Main 用 `aha2_collab.collab_batch_wait` 读取子 Agent 结果。当前 Main 仍在运行时，结果写入协作批次和对话。若批次记录失败，结果才直接转进实时 Inbox。Main 结束后还在等子结果时，批次进入 `fallback`，未读结果可通过兜底消息唤醒 Main。

启动恢复会为 `pending`、`complete` 和仍等结果的 `fallback` 批次补写缺失结果。通过兜底消息唤醒的 Main Turn 会继续原批次的交付。只要 Round 仍开放，重启前未处理完的兜底消息会重新交给 Main，批次会保持开放直到交付完成。

若 Round 已关闭，或在没有待交付兜底消息的情况下父 Main 已中断、后续独立 Main Turn 已接手，恢复只收尾成员和批次状态。旧结果留在已有历史里，未记录的旧结果不会补写或唤醒 Main。

### 派发时选择子 Agent 的模型和托管账号

Main 先调用 `aha2_collab.collab_runtime_options` 查可选项。它只读，返回三部分：

- `agents`：当前 Task 每个 Agent 正在用的 Backend、模型源、模型和托管账号 ID。
- `models`：可选模型。已入库的模型带 `model_id`；还没用过的 Claude、Agy 原生模型只有 `model_source` 和 `wire_model`，选它时传这两个字段。可传 `backend` 只看某个 Backend 的模型。
- `codex_accounts`、`agy_accounts`、`claude_accounts`：三类托管账号的 ID、显示名、状态、是否可用和额度摘要。

账号信息不含 token、密码、密钥、cookie、凭据引用、环境变量值或代理地址，也不含完整邮箱。显示名只是一个邮箱时返回打码形式（如 `al***ng@example.com`）；有独立显示名的账号另带打码的 `email_hint`。

然后在 `collab_batch_submit` 的 action 里写模型字段：`backend`、`model_source`、`model_id`、`wire_model`、`codex_account_id`、`agy_account_id`、`claude_account_id`、`account_mode`、`reasoning_effort`、`fast_mode` 和 `inherit_main`。都不写时，新子 Agent 沿用 Main 的配置。

- 新子 Agent 直接按所选模型和账号创建。已有的空闲子 Agent 按 `collab_agent_config` 的规则改配置后再派发。
- 权限不能通过这些字段改。action 不接受 `filesystem`、`approval`、`proxy_enabled` 等字段；子 Agent 的文件权限、审批策略和代理设置始终取 Main 的当前值。
- 选择被拒绝时，只拒绝这一条 action：返回 `collaboration_model_config_rejected`，`rejected_agents` 里每项带 `agent_id`、`code` 和原因码 `reason`（如 `model_not_found`、`model_selection_invalid`），不会创建这个子 Agent，也不占名额。同一批里其他 action 照常派发。
- 同一批里两条 action 落到同一个子 Agent（包括留空的 `agent_id` 解析到另一条点名的槽位）时，后一条按 `duplicate_in_batch` 拒绝，不校验也不应用它的模型字段，先被接受的那条的模型、账号和标题不受影响。

`GET /api/v1/agent/capabilities` 的 `collab_mcp` 表示本 Turn 能否调用 `aha2_collab`，和工具是否注入用同一条规则。

### 修改已有子 Agent 的模型

当前 Task 的 Main 可以用 `aha2_collab.collab_agent_config` 修改已有子 Agent 后续 Turn 的模型。仅自动协作模式可用，宠物 Task 和宠物 Project 不能调用；`aha2_collab` 只看 Task 的协作模式，渠道消息触发的 Turn 同样可用。

传入目标子 Agent 的 `agent_id`。可编辑的字段是 `backend`、`model_source`、`model_id`、`wire_model`、`codex_account_id`、`agy_account_id`、`claude_account_id`、`account_mode`、`reasoning_effort`、`fast_mode` 和 `inherit_main`。工具只查当前 Task，传入 `task_id`、`filesystem`、`approval` 或 `proxy_enabled` 会被拒绝。

子 Agent 有活动 Turn 时，调用返回 HTTP `409` 和 `agent_turn_active`。等该 Turn 结束后再改。当前 Task 查不到目标时返回 `agent_not_found`，目标是 Main 或其他非子角色时返回 `agent_role_invalid`。成功时返回 Agent ID、Backend、模型源、模型 ID、wire model、推理强度和 Fast Mode。

宠物可通过 `aha_task_config` 的 `update_agent` 动作修改可管理 Task 中的空闲子 Agent，旧工具名 `aha_update_task_agent` 继续可用。省略 `agent_id` 仍编辑 Main。Main 可显式指定 `account_mode`，`inherit_main` 仅适用于子 Agent。权限、模型选择和审计见 [Task Agent 模型源配置](task-agent-model-source.md)。

项目 Workspace 列表和 Task 创建能力仅对 Main 开放，并强制限定到当前 Project。
`workspace_read`、`task_create`、`clone_hardware` 三项能力对 Main 默认可用，不再要求在
Task 上显式开启持久化授权；`GET /api/v1/agent/capabilities` 仍返回这三个字段以兼容旧客户端。
创建 Task 只在请求显式携带 `clone_hardware:true` 时，由服务端复制当前 Task 的硬件组和
Secret，Secret 使用新 Task 专属引用且不会进入响应。新 Task 固定使用单 Agent 模式，并继承
当前 Main 的运行时与权限上限，避免为调用 Agent API 意外关闭网络能力。

`GET /api/v1/agent/project/runtimes` 只返回已配置 Runtime 的非敏感选择字段，不返回环境变量或凭据。
`POST /api/v1/agent/tasks` 省略 Runtime 字段时继承当前 Main；需要覆盖时，先读取 Runtime 列表，
再原样提交 `backend`、`model_source`、`model_id`、`wire_model`、`codex_account_id` 和可选的
`reasoning_effort`。也可以显式提交 Official 的 `model_source` 和 `account_mode`。托管模式需要
对应的 `codex_account_id` 或 `agy_account_id`。服务端校验模型和账号，并继承当前 Main 的文件系统和审批权限。

Task Agent 运行时的模型源切换（Owner `PATCH /api/v1/tasks/{id}/agents/{agent}` 与宠物 MCP
`aha_task_config` 的 `update_agent` 动作）的字段、校验规则、稳定错误码和审计格式见
[Task Agent 模型源配置](task-agent-model-source.md)。跨模型源切换必须显式指定
`model_source` 或目录中的 `model_id`；被拒绝或未产生变化的请求会返回明确状态，不会静默成功。

## Task 渠道主动联系

一个普通 Task 可以同时绑定多个已登记的群聊（同一渠道实例或不同实例），按实例和会话识别，
不按群名；同一群同一时间仍只接一个 Task，Owner 私聊与群聊互斥。这些群共享同一个 Task 的
工作上下文，服务端不会在群之间自动转述、广播或镜像。回复群消息（`channel_reply`）按回执
回到原群、原话题，不需要选群；回执固定在收到时的绑定上，群被解绑重绑或接管后，用旧回执
回复（包括重试）会以 `channel_route_changed` 拒绝。

主动发送和联系人查询必须明确目标群：Task 只绑定一个群时可以省略 `conversation_id`
（兼容旧调用）；绑定多个群时必须传 Owner 指定的 `conversation_id`，缺省返回
`channel_target_required`，传入未绑定或已解绑的群返回 `channel_target_invalid`，两者都附带
`targets` 列表，服务端不会猜第一个或最近活跃的群。@ 的联系人和话题锚点回执都必须属于目标群。
发送入队时固定目标群；同一 `request_id` 重试只返回第一次的投递，换群必须用新的 `request_id`。

Owner 在 AHA Web 发起本轮，并明确要求将消息或附件发到当前 Task 的某个群时，Main 使用
`aha2_channel.channel_outreach`。目标群必须处于活动状态，宠物 Task 和渠道来源的 Turn
没有该工具。Web Turn 中途收到渠道消息后，主动外发工具也会收起，仍可用 `channel_reply`
和收到的 `inbound_receipt_id` 回复原消息。

`channel_outreach` 接收 1–1000 字的 `message`、同一发送重试时复用的 `request_id`（最长
120 字符，不含空白、斜杠或反斜杠），以及可选的 `attachment_ids` 和 `mention_identity_link_ids`。
附件限本轮 Main 上传的草稿 ID，最多 8 个。只有确实需要 @ 某人时才用 `channel_contacts` 查 ID。
Owner 在本轮 Web 明确要求回复已有话题时，传入 `thread_anchor_receipt_id`，使用当前群里该话题的一条已处理入站回执。回执必须带 `thread_id`，只有 `root_id` 的普通引用回复不能用作话题锚点。
手头没有回执时不要编造。省略此参数会在群里发一条新消息。话题目标失效时，投递会失败。
工具返回投递 ID，表示消息已经入队。服务端记录 `purpose=owner_request`，调用者无需传入该字段。
同一轮重用同一个 `request_id` 会返回第一次投递的 ID，即使正文或锚点已经改过。发送新消息或更换锚点时使用新的 `request_id`。
`channel_outreach_mcp` 能力标志表示该 MCP 当前可用，`channel_outreach` 能力标志仍对应下面的 HTTP 接口。

普通 Task 已连接群聊后，活动 Main Turn 可读取 Owner 在 Task 渠道右栏为某个群选定的联调人
（`GET .../contacts?conversation_id=<群>`，多群时必填），
包括显示名、联调身份和是否机器人，并发送一条持久化的主动协调消息：

```text
GET  /api/v1/agent/channel/contacts
POST /api/v1/agent/channel/messages
POST /api/v1/agent/channel/reply-decision
```

发送体包含稳定的重试键、正文，以及可选的内部联系人 ID 和当前 Task 草稿附件 ID。

```json
{
  "request_id": "firmware-api-blocker-1",
  "purpose": "blocker",
  "message": "接口返回字段与约定不一致，请确认最终契约和可联调时间。",
  "conversation_id": "channel_conversation_example",
  "mention_identity_link_ids": ["channel_identity_example"],
  "attachment_ids": ["attachment_example"]
}
```

联系人必须来自目标群，并且已经被 Owner 在渠道界面为这个群明确绑定；不要求
联系人此前发言。服务端只向 Agent 暴露内部 identity link 和显示名，飞书原始用户 ID 仅在
渠道投递边界内解析。HTTP 端点最多接收 8 个当前 Task 的草稿附件；正文和原生
图片/文件按顺序投递。`purpose` 只接受 `blocker`；相同 Turn 使用相同 `request_id` 重试不会
重复创建消息、附件投递或 Web 路由卡片。
该接口仅用于阻塞性联调协调，不替代 `POST /api/v1/agent/turn/messages` 的常规 Web 进度更新。

对于发送者已由渠道确认是机器人的群聊 Turn，显式、receipt-bound 的
`POST /api/v1/agent/channel/replies` 本身表示 `continue`：

```text
POST /api/v1/agent/channel/replies
{"request_id":"stable-token","inbound_receipt_id":"channel_inbox_...","message":"..."}
```

若明确判断某条 task-routed 消息不需要渠道回复，则先调用：

```text
POST /api/v1/agent/channel/reply-decision
{"decision":"end","inbound_receipt_id":"channel_inbox_...","reason":"这是玩笑或确认消息，无需回复"}
```

`reason` 必须为 1 到 300 字，只在该回执对应的 AHA Web 状态卡展示，不发送到渠道。
`end` 阻止之后回复该回执；机器人对话还会按 Turn 决策停止继续外发。
`reply-decision=continue` 仍可显式设置，但普通回复不再要求额外调用。服务端始终
执行渠道配置的机器人连续对话最大轮数。
每个 task-routed 回执都必须在最终回答前显式闭环：需要回答时调用 receipt-bound
回复，不需要回答时调用 `reply-decision` 并给出针对该消息的具体理由。只返回 Web
最终回答而没有上述任一调用属于未完成渠道处理，不能在 Web 状态卡中伪装成模型主动
选择“无需回复”。
每个 task-routed 渠道回执都会在 Web 中形成一张按 receipt 去重的状态卡片，
并随处理结果更新为回复已排队、等待回复、选择不回复及模型给出的具体原因、
整轮无回复、失败或中断。真人发送者与机器人发送者均可对已投递回执作此决策。

群机器人候选不通过 Profile Sync 推导。当前渠道实例的自身机器人由运行时确认；其他机器人
只有在当前群聊消息的 mention 等渠道事件中被实际观察到后，才可作为该群的联系人。渠道
无法确认的机器人身份不得生成可 @ 候选，避免跨应用或跨租户 ID 被发送成普通文本。
飞书应用仅有群聊 @ 消息读取权限时，观察目标机器人需要用户在同一条消息中同时 @ 当前
渠道机器人和目标机器人；仅 @ 目标机器人不会向当前渠道实例投递消息事件。

## Knowledge 与 Skill

```text
GET  /api/v1/agent/knowledge
GET  /api/v1/agent/knowledge/{id}
GET  /api/v1/agent/knowledge/guide
POST /api/v1/agent/knowledge/entries
POST /api/v1/agent/knowledge/feedback
GET  /api/v1/agent/skills
POST /api/v1/agent/skills
GET  /api/v1/agent/skills/{id}
PUT  /api/v1/agent/skills/{id}
```

Prefer the built-in `aha2_knowledge` MCP tools for ordinary Tasks with knowledge enabled.
Use the matching HTTP route only when its MCP tool is unavailable.
`GET /api/v1/agent/knowledge/guide` returns the AHA-maintained guide with a stable
`id`, `title`, full `content` and the slim `prompt` injected into Task Prompts.
`path` is the historic document name for API compatibility. The guide works
without an enabled, initialized or indexed vault, subject to the existing
Agent route authorization.

Agent 模板只教 `entries` 与 `feedback` 两个写入端点。旧 candidates 与按 ID feedback
路径仅为读取旧表项目的兼容层保留，新流程和文档不再推荐，也不会把 vault 生效项目的
反馈写回旧库。

`GET /api/v1/agent/knowledge` marks bound project entries with `binding_mode` and
`can_propose_revision`. A `project` binding allows the current Project's Main
Agent to submit a manual review proposal back to the source library; an
`external` binding is read-only and returns `knowledge_entry_read_only` for
revision attempts. `knowledge_publish` is the Task-level capability, while
`knowledge_contribute_bound` reports whether the Project has at least one
project-collaboration binding.

`POST /api/v1/agent/skills` accepts `name`, `description`, and `instructions`. Main Agent creates an active, enabled Skill scoped to the current Project, and AHA2 automatically selects it for the current Task. It is available through the Agent API immediately and is materialized into context on the next Turn.

`POST /api/v1/agent/knowledge/entries` 是统一写入入口：`mode=create|revise`，
服务端从 Task token 解析 Project，忽略客户端传入的路径；`scope` 只接受 `project` 或
`global`（全局写入仍需 Main Agent 与 task-route 权限）。create 校验六种规范 type、
title、summary、body、tags、禁止内容以及 `search_query`/`duplicate_ack`；高相似度返回
409 与 `duplicate_candidates`。revise 需要 `entry_id` + `base_revision`，冲突返回 409。
响应中的 `source` 说明本次写入落在 `vault` 还是 `legacy`。

Agent 读写跟随 owner 可见的单一「文件知识库」总开关：开启且就绪时读写 vault，
关闭、索引未 ready、项目未绑定或读取失败时立即使用旧表，不阻塞 Turn。回退时响应中的
`warning` 说明原因，`source` 仍为 `legacy`。`--knowledge-vault-runtime-read` /
`--knowledge-vault-runtime-write` 及 `AHA2_KNOWLEDGE_VAULT_READ_PROJECTS` 只保留为支持
人员的紧急诊断覆盖，不在普通 UI 展示，也不会打开总开关。写入来源跟随实际读取来源：
项目读 vault 但 runtime write 被显式关闭时返回 409 `knowledge_vault_write_disabled`，
**不会**静默回退旧表；项目本身读旧表时该接口继续复用 proposal 流程，旧表和旧 skills 保留。

`POST /api/v1/agent/knowledge/feedback` 接受 `entry_id` 和 `kind=helped|stale|wrong`。
stale/wrong 只更新状态并进入待修订队列，不修改正文；helped 只记录正向反馈。反馈按条目
ID 解析 scope 后跟随读取源：global 条目不依赖项目绑定，只要全局知识读 vault 就写 vault；
project 条目跟随所属 Project 的读取源。vault 可读但写入关闭时返回 409，绝不回退旧表。
反馈写入后立即可被同一 Turn 的 `GET /api/v1/agent/knowledge` 读到。

Knowledge 只返回当前 Project/Product Line 可用的已发布条目；更新已有条目必须携带
`base_revision`。Agent 提交的新知识或修订统一先创建 proposal；手动评审模式保持 pending，
Owner 开启自动评审后立即尝试批准。`review_mode` 记录自动或手动来源，只有 proposal 为
approved 且 Knowledge 为 verified 才能作为当前事实。修订现有知识时，旧版本暂时标记为 stale。Owner 通过
`POST /api/v1/knowledge/proposals/{id}/approve` 或 `/reject` 审批，批准时校验基础 revision
并原子发布下一版本。`GET /api/v1/knowledge` 同时返回 `knowledge` 与 `proposals`。

Skill 只允许更新当前 Task 已选择的包，并要求 `base_version`；提交的是
完整文本文件集合，服务端校验相对路径、大小、UTF-8 文本和 `SKILL.md` frontmatter，
随后原子替换托管包。下一 Turn 会从新版本重新物化。

## 托管进程

```text
GET  /api/v1/agent/processes
POST /api/v1/agent/processes
GET  /api/v1/agent/processes/{name}
POST /api/v1/agent/processes/{name}/stop
```

启动请求：

```json
{"name":"dev-server","executable":"node","args":["server.js"],"cwd":".","env":{}}
```

进程由 AHA2 服务而非 Agent Turn 子进程持有，因此 Turn 结束后继续运行。进程名在
Task 内唯一，每个 Task 最多 16 个活动进程；cwd 必须位于 Task Workspace 内，输出只
保留最新 256 KiB。AHA2 服务关闭时会停止全部托管进程。当前版本不跨 AHA2 重启恢复。

## 硬件

```text
GET  /api/v1/agent/hardware
GET  /api/v1/agent/hardware/{hardware}/terminal?transport=serial|network
POST /api/v1/agent/hardware/{hardware}/connect?transport=serial|network
POST /api/v1/agent/hardware/{hardware}/disconnect?transport=serial|network
POST /api/v1/agent/hardware/{hardware}/send?transport=serial|network
POST /api/v1/agent/hardware/{hardware}/login?transport=serial|network
POST /api/v1/agent/hardware/{hardware}/adb/exec
POST /api/v1/agent/hardware/{hardware}/exec?transport=serial|network
POST /api/v1/agent/hardware/{hardware}/materialize?transport=network
```

发送体与 Web API 相同：`{"data":"...","encoding":"text|hex"}`。Agent API 复用
Hardware Manager 的只读、Task 终态、传输类型和 64 KiB 限制，且不提供配置写接口。

硬件列表按传输返回 `protocol`、`adb_connection`（仅 ADB）、`connected`、
`login_configured`、`login_state`、`authenticated` 和 `exec_tool`，不返回主机、
端口、串口设备路径、ADB 序列号、用户名或任何凭据。

connect 与 login 返回 `next_after`（当前最新一行的游标）；send 返回 `before_after`
与 `next_after`。send 可带 `wait_ms`（0–15000）与 `expect`（子串，`expect_regex:true`
时为 RE2），等待后返回新输出 `output`、`matched`、`timed_out`。

exec 接受 `{"command":"...","timeout_seconds":30}`（1–120 秒，只限读写硬件）。SSH 走
独立 exec 通道返回 `exit_code`、`stdout`、`stderr`；Telnet、串口和 raw 终端在已登录
shell 上用回显标记包住命令，收到结束标记才返回 `exit_code`。超时返回
`timed_out:true` 与已收到的部分输出，不会伪报成功。ADB 设备改用 adb/exec。

adb/exec 新增 `encoding`：`base64`（HTTP 默认，兼容旧脚本）、`auto`（UTF-8 文本
放 `stdout`/`stderr`，二进制仍为 base64）、`text`（强制 UTF-8，非法字节替换并标记
`stdout_invalid_utf8`）；`stdout_encoding`/`stderr_encoding` 说明实际形式。MCP 工具
默认 `auto`。

materialize 把设备文件或 ADB 输出流式写入调用方 Agent 在 Task Workspace 的
`scratch/<agent>/hardware-files/<hardware>_<随机>/`（native、WSL、SSH 均支持，与浏览器
下载共用同一套 scratch 流式落盘），只返回 `path`、`filename`、`size`、`sha256`、
`media_type`，不内联内容。`source` 为 `adb_pull`（`remote_path`）、`ssh_pull`
（`remote_path`，用已保存的 SSH 凭据走独立 exec 通道，路径单引号转义）或 `adb_exec`
（`args`，权限与 adb/exec 相同）；可选 `filename`（纯文件名）和 `timeout_seconds`
（1–600，默认 120）。两种 pull 先确认是可读普通文件并检查大小，只读硬件也可用。默认
上限 64 MiB；每次调用用新目录，不会覆盖已有文件，超限或失败不留文件。

MCP `hardware_terminal_read` 的 text 模式默认合并相邻同方向同来源的行（`coalesce`）
并去掉 ANSI 控制序列（`strip_ansi`），合并行带 `first_sequence`；还可用 `direction`
（all/rx/tx）、`grep`（子串或 `grep_regex:true` 的 RE2，≤256 字节）和 `tail_lines`
（≤2000）按行查看，返回 `total_items`、`matched_lines`。即使过滤后为空，`next_after`
也会推进到本次扫描过的最新一行。base64/hex 保持逐行原始字节。会话密码与用户名相同时，
只有已认证、非登录窗口内设备回显的 `user@host` 提示符放行用户名，登录窗口、发送方向、
错误信息和单独出现的密码仍然打码。

显式 login API 使用服务端保存的凭据，支持用户名/密码/成功/失败提示集合、
`cr|lf|crlf`、连接后唤醒、3–300 秒超时和最多 3 次密码重试。Terminal status 返回
`login_status` 与脱敏的 `login_error`。
