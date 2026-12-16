# 飞书文档依赖治理（P0-5）

## 改前记录

2026-12-16，基线 `878154ba8bc796d31d80c7cfd78eed6bfd9177c7`，Go 1.27.4，Linux/amd64。开工时任务分支和本地 main 指向同一提交，工作树干净。[历史基线](architecture-baseline.md) 记录的是 v0.5.679。

`internal/app/channel_document.go`、`channel_document_media.go`、`channel_document_write.go` 分别直接导入 `plugins/feishu/cloudread`，对应三条逐文件、逐路径的例外。读取使用包级可写表，三路共用读取文件中的 `newFeishuDocumentReader`。生产服务由 `cmd/aha/main.go` 的 `runControlPlane` 创建，普通 Task 与宠物共用。HTTP 测试另建服务。

- 应用按身份、回执和路由确定权限。选定实例时先查归属和提供方，未绑定时先验证链接再挑唯一可用的飞书实例。多实例按 ID 排序提示。只读正文上限为 30,000 个 Unicode 码点。
- 媒体最多选择 5 个块，拒绝无效或重复的块 ID。列举不要求 Task 写权限，下载要求可写。按请求顺序下载本次列出的块，每件至多 20 MiB，合计 40 MiB，整批 30 秒。失败逐项返回，成功保存为未发送的 Task 附件。
- 写工具含 6 个动作。普通 Task 可在只读时执行 `list_blocks`。宠物使用写工具的任何动作都需要管理渠道和写权限。实际变更还要检查审批范围。文本和 Markdown 上限 32 KiB，上传文件限 1 字节至 20 MiB。审计记录动作、实例、返回码及适用的审批 ID。

改前 `go test -p 8 -parallel 8 -count=1 -json` 跑架构和 cloudread 共 15 项，退出 0，用时 2.336 秒。五包定向测试 29 项，退出 0，用时 15.956 秒，包含实例选择、运行时注入、普通和宠物 MCP、群消息回执、话题、Web 与卡片审批、附件上传及媒体批次。飞书是嵌套模块，根目录测试要传完整导入路径。首次传 `./plugins/feishu/cloudread` 时包定位失败，退出 1，用时 0.193 秒。

## 改后结论

| 路径 | 应用层保留的职责 | 适配器接管的职责 | 剩余直接导入 / 例外 |
| --- | --- | --- | --- |
| 读（`fd10a68c`） | 工具定义、回执、权限、选实例、取凭据、审计 | 解析链接，按实例品牌构造 Reader，转换正文和安全错误 | 2 / 2 |
| 媒体（`b1aadbd5`） | 选择数量、去重、只读限制、顺序、大小预算、附件幂等键与失败汇总 | 校验块 ID，持有本次列举的文档和素材标识，按块下载 | 1 / 1 |
| 写（本次收尾提交） | 动作白名单、写入和审批判断、文件来源、大小限制、公开字段 | 校验编辑参数，转换请求、块摘要、分页、容器 ID 与修订号 | 0 / 0 |

`serve` 和 Windows 服务都进入 `cmd/aha/main.go` 的 `runControlPlane`。它用 `cmd/aha/assembly.NewService` 创建应用服务，每个服务启动时注入一个无状态适配器。原工厂在前两步暂留写入文件，最后删除。没有进程级注册表、额外网络往返或新模块依赖。代价是维护显式字段映射，媒体和块列表多一次线性转换。工具字段有变动时要同时核对映射测试。

可以复用这里的两步做法。先用 `DocumentProvider` 做无凭据、无 I/O 的参数校验并解析出 `DocumentTarget`，保留原来报错和选实例的先后顺序。等应用授权、选定实例并取到它的凭据，再执行目标操作。下载通过 `DocumentMedia` 复用同一文档和身份。单独使用 `app.NewService` 不装配提供方，工具发现条件不变，有效调用在访问凭据前返回 `channel_doc_instance_unavailable` 并审计。

## 验证与复查

本轮 `GOMAXPROCS=8`，`TMPDIR` 和 `GOTMPDIR` 同为 `/srv/build/users/kaikai/tmp-for-build/task-1141.TQzSV7vY`，临时库和模拟 HTTP 服务与真实数据隔离。下表按 Go JSON 的顶层通过事件计数，耗时为命令墙钟秒数，全部退出 0。

| 阶段 | 架构、cloudread 和装配包 | 五包定向 |
| --- | ---: | ---: |
| 读 | 16 项 / 2.340 | 32 项 / 8.952 |
| 媒体 | 16 项 / 2.219 | 33 项 / 11.545 |
| 写 | 20 项 / 2.216 | 35 项 / 5.025 |

以下命令在仓库根运行。改前第一行测试不含装配包，第二行少选 `TaskPermissionApprovalContinuationKeepsChannelRoute`。反例复查、vet 和两次差异检查分别为 0.141、0.343、0.006 和 0.008 秒。

```sh
go test -p 8 -parallel 8 -count=1 -json ./internal/architecture github.com/ChinaKai/AHA2/plugins/feishu/cloudread ./cmd/aha/assembly
go test -p 8 -parallel 8 -count=1 -json -run '^Test(ChannelDocument|PetChannelDocument|Document|ChannelMCPIsListedAsAutoInjectedBuiltin|BuiltinMCPToolSizeBudget|TaskPermissionApprovalContinuationKeepsChannelRoute|ResolveTaskPermissionFromWebKeepsChannelReplyRoute|TaskPermissionCardApprovalAuthorizesDocumentContinuation|OneTurnAnswersPrivateChatAndSeveralGroupsSeparately|ToolsOfAWebOrPrivateChatTurnThatAGroupTopicJoins|ResolveFeishuCloudDocument|ParseCommandRoutesServeAndWindowsService)' ./internal/app ./internal/httpapi ./internal/store ./internal/channel ./cmd/aha
go test -p 8 -parallel 8 -count=1 -v -run '^Test(DependencyFixtures|RetiredDocumentImports)$' ./internal/architecture
go vet -p 8 ./internal/architecture ./internal/app ./internal/httpapi ./internal/store ./internal/channel ./cmd/aha ./cmd/aha/assembly github.com/ChinaKai/AHA2/plugins/feishu/cloudread
git diff --check
git diff --check 878154ba8bc796d31d80c7cfd78eed6bfd9177c7
```

- `go list -p 8 -deps ./internal/app` 改前包含 cloudread，改后不含任何具体插件。`go list -p 8 -deps ./cmd/aha` 仍包含 assembly 和 cloudread。原有 13 个架构样例保留，包括失效例外、反向依赖、跨平台文件。新增 3 个样例，逐个把旧导入放回原文件，均收到违规诊断。
- 对比基线和候选的三把工具，各自序列化原始定义和加回执参数的版本。六份 JSON 的长度和 SHA-256 逐一相同。MCP 测试走生产构造函数，只替换上游 HTTP 服务。另用相同可用实例验证未装配路径。临时 overlay 仅删除 `SetChannelDocuments` 调用时，读、媒体、写三例能编译且全部断言失败，退出 1，5.863 秒。
- 两个实例使用不同的模拟凭据，列举和下载都核对身份。测试还覆盖只读拒写、普通和宠物工具发现、多来源审批、错误文本和审计、32 KiB 文本、上传上下界、单件和批次下载上限。取消测试最初给了空应用 ID，SDK 提前拒绝，未触发模拟传输。改用非空测试值后，已验证请求中途取消和超时。
- 本轮没有启动整个控制面、连接真实租户、跑全仓或验证 Windows 实机。架构测试只检查直接导入，间接依赖要另查。需要回退时，按写、媒体、读逆序逐提交 revert，保持每段代码和对应的例外一起回退。无需迁移数据。
