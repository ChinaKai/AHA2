# 渠道文档只读

- `aha2_channel.channel_doc_read` 在普通 Task 的 Main Turn 可用，要求 Task 有生效的私聊或群聊渠道路由。渠道参与者通过消息提出请求，由 Agent 调用工具。独立的群问答宿主没有这个入口。
- 内置 `mcp_pet`（运行时名 `aha2-pet`）也提供 `channel_doc_read`。它要求宠物自己的活跃 Main Turn，以及 owner 开启查看任务或管理渠道权限。

传入 `url`，或同时传入 `kind`（`wiki` / `docx`）和 `token`。两个入口均可传 `channel_instance_id`。工具依次使用显式实例、Task 当前绑定的实例、所属 owner 下该提供方唯一可用的 `ready` 实例。多个候选时返回实例 ID，调用方须明确选择。显式实例和绑定实例不可用时会返回错误，保留原实例选择。跨渠道读取时可以显式指定实例。

飞书链接允许 `feishu.cn`、`larksuite.com`、`larkoffice.com` 及其子域，路径为 `/wiki/{token}` 或 `/docx/{token}`，可带查询参数。工具用所选实例的应用凭据访问固定的飞书开放平台 API。知识库链接先解析节点，再读取新版文档正文。返回 `doc_type`、`title`、`text`、`char_count` 和 `truncated`。上游读取链路共用 10 秒时限，正文上限为 30,000 个 Unicode 字符。审计记录 Task ID、渠道实例、提供方和结果码。

| 结果码 | 含义 |
| --- | --- |
| `channel_doc_unsupported_link` | 链接、路径或文档标识格式不支持。 |
| `channel_doc_unsupported_type` | 知识库节点指向表格、多维表格、旧版文档等暂不支持的类型。 |
| `channel_doc_unsupported_provider` | 所选渠道暂未实现文档读取。 |
| `channel_doc_instance_unavailable` | 所选实例或凭据不可用，或找不到可用实例。 |
| `channel_doc_instance_ambiguous` | 有多个可用实例，错误消息列出候选 ID。 |
| `channel_doc_scope_denied` | 飞书应用缺少所需 API scope。 |
| `channel_doc_resource_denied` | 应用缺少资源权限，或飞书以普通 404 隐藏该资源。 |
| `channel_doc_not_found` | 飞书明确返回文档或知识库节点不存在。 |
| `channel_doc_timeout` / `channel_doc_upstream_error` | 上游超时或返回其他异常。 |

部署包含本改动的版本后，owner 在对应飞书渠道开启 `cloud_docs_read` 并重新扫码授权 `wiki:node:read` 和 `docx:document:readonly`。同时把对应机器人添加为目标文档协作者，或把应用加入知识库成员。群聊参与者可以让机器人读取机器人有权访问的文档，读取边界由所选机器人获得的文档和知识库资源授权决定。
