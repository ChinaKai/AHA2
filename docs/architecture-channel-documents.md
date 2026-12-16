# 飞书文档依赖治理（P0-5）

## 改前记录

2026-12-16，基线 `878154ba8bc796d31d80c7cfd78eed6bfd9177c7`，Go 1.27.4，Linux/amd64。开工时任务分支和本地 main 指向同一提交，工作树干净。[历史基线](architecture-baseline.md) 记录的是 v0.5.679。

`internal/app/channel_document.go`、`channel_document_media.go`、`channel_document_write.go` 分别直接导入 `plugins/feishu/cloudread`，对应三条逐文件、逐路径的例外。读取使用包级可写表，三路共用读取文件中的 `newFeishuDocumentReader`。生产服务由 `cmd/aha/main.go` 的 `runControlPlane` 创建，普通 Task 与宠物共用。HTTP 测试另建服务。

- 先查身份、回执和路由，再处理参数。选定实例时先查归属和提供方，未绑定时先验证链接再挑唯一可用的飞书实例。多实例按 ID 排序提示。只读正文上限为 30,000 个 Unicode 码点。
- 媒体先验证块 ID、去重并限制为 5 个。列举不要求 Task 写权限，下载要求可写。按请求顺序下载本次列出的块，每件至多 20 MiB，合计 40 MiB，整批 30 秒。失败逐项返回，成功保存为未发送的 Task 附件。
- 写工具含 6 个动作。普通 Task 的 list_blocks 不执行写权限检查，宠物调用整把写工具都需要管理渠道和写权限。实际变更另查审批。文本和 Markdown 上限 32 KiB，上传文件限 1 字节至 20 MiB。审计记录动作、实例、返回码及适用的审批 ID。

改前 `go test -p 8 -parallel 8 -count=1 -json` 跑架构和 cloudread 共 15 项，退出 0，用时 2.336 秒。五包定向测试 29 项，退出 0，用时 15.956 秒，包含实例选择、运行时注入、普通和宠物 MCP、群消息回执、话题、Web 与卡片审批、附件上传及媒体批次。飞书是嵌套模块，根目录测试要传完整导入路径。首次传 `./plugins/feishu/cloudread` 时包定位失败，退出 1，用时 0.193 秒。
