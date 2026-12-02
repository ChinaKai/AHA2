# 渠道文档只读

飞书私聊和群聊里的 wiki、docx 链接随消息原样进入对话。需要标题或正文时，由 Agent 调用工具读取。

- 普通 Task 的 Main Turn 可以使用 `aha2_channel.channel_doc_read`，也可以在没有渠道绑定时读取文档。渠道参与者通过消息提出请求，由 Agent 调用工具。收到渠道消息但没有匹配路由的 Turn 会被拒绝，独立的群问答宿主也没有这个入口。
- 内置 `mcp_pet`（运行时名 `aha2-pet`）也提供 `channel_doc_read`。它要求宠物自己的活跃 Main Turn，以及 owner 开启查看任务或管理渠道权限。

MCP 设置页的「渠道（内置）」列出文档工具。运行时的 `tools/list` 按当前 Turn 的权限决定是否展示，实际读取需要可用的飞书实例。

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

## 列举和下载文档内的附件

普通 Task 的 Main Turn 可以调用 `aha2_channel.channel_doc_media`。链接格式、渠道实例选择和渠道来源检查与 `channel_doc_read` 相同。只读 Task 可以列举。下载会向当前 Task 写入附件，需要 Turn 具备写权限。

1. 传入 `url`，或同时传入 `kind` 和 `token`。工具解析 wiki 节点指向的 docx，读取最新版文档的各页块，返回文件和图片的 `block_id`、类型、文件名，以及已知的图片尺寸。图片块没有原始文件名，工具以块 ID 生成名称，下载时按识别到的图片格式补扩展名。多个同名文件仍各自有块 ID。文档块读取共用 10 秒时限，单页最多 500 块，超过 100 页会报错。素材大小和 MIME 在下载后确定。
2. 用同一个文档标识和实例传入 `block_ids`，每次最多 5 个。工具重新读取文档的块，只下载这次读取中选中的媒体。每项返回附件 ID、文件名、MIME 和字节数，或单独的错误码。其他项目失败时，已成功保存的附件仍可使用。单个素材最多 20 MiB，单次最多保存 40 MiB，按选择顺序处理。
3. 用核心工具 `attachment_bind` 将成功返回、尚无 `message_id` 的附件 ID 绑定到当前 Task 的消息，owner 可从消息下载。同一 Turn 重试相同来源块时会复用附件。素材变更导致内容冲突时，该项报告存储失败，可在新 Turn 重新读取。文件存放在已有的 Task 附件存储，由内容哈希定位。

一次下载调用从访问飞书起，文档解析、块列举、下载和保存共用 30 秒。每项素材下载最多 10 秒，也受本次调用的剩余时间限制。遇到批次剩余容量不足时，可以把未成功的块拆到新的调用中重试。每批仍适用单件 20 MiB 上限。

### 最小权限和重新授权

| 操作 | 飞书应用身份权限 |
| --- | --- |
| 读取 docx 正文、列举文档块 | `docx:document:readonly`。参见[新版文档接口](https://open.feishu.cn/document/ukTMukTMukTM/uUDN04SN0QjL1QDN/docs)。 |
| 解析 wiki 链接 | `wiki:node:read`。参见[知识库节点接口](https://open.feishu.cn/document/ukTMukTMukTM/uUDN04SN0QjL1QDN/wiki-v2/space/get_node.md)。 |
| 下载文档内素材 | `docs:document.media:download`，对应 `GET /open-apis/drive/v1/medias/:file_token/download`。参见[飞书下载素材接口](https://open.feishu.cn/document/server-docs/docs/drive-v1/media/download.md)。 |

已授权正文读取的应用可以直接列举。缺少下载 scope 时，owner 在飞书渠道授权页勾选「云文档图片与附件下载」并扫码增量授权。还未授权正文读取的实例同时勾选「云文档只读」。飞书标记为需审核的权限，在应用版本发布并获管理员批准后生效。已具备所需 scope 和文档资源权限的应用可以直接调用。参见[飞书申请 API 权限](https://open.feishu.cn/document/ukTMukTMukTM/uQjN3QjL0YzN04CN2cDN?lang=zh-CN)。

飞书返回缺少接口 scope 时，工具报告 `channel_doc_scope_denied`。文档块读取被拒绝时，整次调用失败，工具不会请求素材。仅素材下载被资源权限或文档下载限制拒绝时，该项返回 `channel_doc_resource_denied`，其余项目继续处理。素材已删除、选错块或文件超限时，分别返回 `channel_doc_media_not_found` 或 `channel_doc_media_too_large`。审计记录实例、提供方和结果码，下载批次部分失败时记录 `channel_doc_media_partial_failure`。
