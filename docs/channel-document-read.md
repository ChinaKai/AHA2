# 渠道文档只读

飞书私聊和群聊里的 wiki、docx 链接随消息原样进入对话。需要标题或正文时，由 Agent 调用工具读取。

- 普通 Task 的 Main Turn 可以使用 `aha2_channel.channel_doc_read`，也可以在没有渠道绑定时读取文档。渠道参与者通过消息提出请求，由 Agent 调用工具。收到渠道消息但没有匹配路由的 Turn 会被拒绝，独立的群问答宿主也没有这个入口。
- 内置 `mcp_pet`（运行时名 `aha2-pet`）也提供 `channel_doc_read`。它要求宠物自己的活跃 Main Turn，以及 owner 开启查看任务或管理渠道权限。

MCP 设置页的「渠道（内置）」列出该工具。运行时的 `tools/list` 按当前 Turn 的权限决定是否展示，实际读取需要可用的飞书实例。

传入 `url`，或同时传入 `kind`（`wiki` / `docx`）和 `token`。两个入口均可传 `channel_instance_id`。工具依次使用显式实例、Task 当前绑定的实例、所属 owner 下唯一可用的 `ready` 飞书实例。无绑定时，多个候选返回 `channel_doc_instance_ambiguous` 并列出候选 ID，零个返回 `channel_doc_instance_unavailable`。显式实例和绑定实例不可用时会返回错误，保留原实例选择。只有服务端确认全部输入都来自 owner 的 Web Turn，才可显式选择同一 owner 下的其他实例。宠物委派或自动唤醒的 Turn 可按绑定实例或唯一 ready 实例读取。收到渠道消息的 Turn 只能使用该消息对应的已绑定实例，运行中收到的消息也适用。

飞书链接允许 `feishu.cn`、`larksuite.com`、`larkoffice.com` 及其子域，路径为 `/wiki/{token}` 或 `/docx/{token}`，可带查询参数。工具用所选实例的应用凭据访问固定的飞书开放平台 API。知识库链接先解析节点，再读取新版文档正文。返回 `doc_type`、`title`、`text`、`char_count` 和 `truncated`。上游读取链路共用 10 秒时限，正文上限为 30,000 个 Unicode 字符。审计记录 Task ID、渠道实例、提供方和结果码。

| 结果码 | 含义 |
| --- | --- |
| `channel_doc_unsupported_link` | 链接、路径或文档标识格式不支持。 |
| `channel_doc_unsupported_type` | 知识库节点指向表格、多维表格、旧版文档等暂不支持的类型。 |
| `channel_doc_unsupported_provider` | 所选渠道暂未实现文档读取。 |
| `channel_doc_instance_unavailable` | 所选实例或凭据不可用，或找不到可用实例。 |
| `channel_doc_instance_forbidden` | 显式选择其他实例需要 owner 从 Web 发起的 Turn。 |
| `channel_doc_instance_ambiguous` | 有多个可用实例，错误消息列出候选 ID。 |
| `channel_doc_scope_denied` | 飞书应用缺少所需 API scope。 |
| `channel_doc_resource_denied` | 应用缺少资源权限，或飞书以普通 404 隐藏该资源。 |
| `channel_doc_not_found` | 飞书明确返回文档已删除，或文档、知识库节点不存在。 |
| `channel_doc_timeout` / `channel_doc_upstream_error` | 上游超时或返回其他异常。 |

部署包含本改动的版本后，owner 在对应飞书渠道开启 `cloud_docs_read` 并重新扫码授权 `wiki:node:read` 和 `docx:document:readonly`。此选项用于向飞书申请 scope。已有授权由飞书侧管理。把对应机器人添加为目标文档协作者，或把应用加入知识库成员。群聊参与者可以让机器人读取机器人有权访问的文档，读取边界由所选机器人获得的文档和知识库资源授权决定。
