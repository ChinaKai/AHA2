# AHA2 文档导航

第一次使用，从[安装与初始化](../README.md#安装)开始。维护现有实例，先看[部署说明](deployment.md)和[测试与快速验证](testing.md)。查某次变更时，请核对文档中的版本、日期和提交。

[使用与维护](#使用与维护) · [当前设计与接口](#当前设计与接口) · [版本发布](#版本发布) · [决策与历史方案](#决策与历史方案) · [评审材料](#评审材料)

## 使用与维护

| 要做的事 | 从这里开始 |
| --- | --- |
| 安装、升级或卸载 | [部署说明](deployment.md) · [同步中心部署](sync-center.md) |
| 配置模型或排查不可用 | [Task Agent 模型源](task-agent-model-source.md) · [协议检测](model-detection.md) · [已添加模型的健康检查](model-health-check.md) · [探测请求与 400 错误](model-probe-request-bodies.md) |
| 管理知识与数据 | [文件知识库](knowledge-vault.md) · [从 AHA1 导入知识](aha1-knowledge-import.md) · [离线数据库压缩](offline-database-compaction.md) |
| 使用飞书渠道 | [读取渠道文档](channel-document-read.md) · [群聊备用发送](feishu-group-webhook.md) |
| 排查重启后的缺失记录 | [对话里的最终答复](turn-reply-recovery.md) · [渠道通知入队](channel-projection-recovery.md) |
| 验证改动 | [测试与快速验证](testing.md) · [发布前全量检查](testing.md#发布前全量) |

## 当前设计与接口

先按模块查接口和实现约定。早期草案、阶段测量和当时的验证结果单列在[历史区](#决策与历史方案)。

- **Agent 与运行环境**　[Agent API](agent-api.md) · [SSH 标准输入输出代理](agent-api-ssh-stdio-304.md) · [Antigravity CLI](agy-backend.md) · [提示词模板](prompt-templates.md) · [本地 Owner 消息接入](local-owner-message-ingest.md)
- **渠道与宠物**　[渠道插件与飞书一期设计](channel-plugin-v1-design.md) · [宠物 MCP 工具名与操作](pet-mcp/tool-migration.md) · [覆盖范围和生成账本](pet-mcp/README.md)
- **硬件与浏览器**　[硬件调试](hardware-debug.md) · [终端 IO 文件存储](hardware-io-file-storage.md) · [共享浏览器与分窗授权](shared-browser-poc.md) · [独立应用与验收](hosted-apps.md)
- **共享桌面**　[共享窗口控制](shared-control-contract.md) · [前台控制](foreground-control-contract.md) · [桌面流](desktop-stream-contract.md) · [目标切换](desktop-target-switch-contract.md)
- **Web 界面**　[设计变量](web-design-tokens.md) · [会话虚拟列表与测量](web-conversation-virtual-list.md)

## 版本发布

按版本查看[发布说明目录](releases/)。文件名为 `v<版本号>.md`。[发布工作流](../.github/workflows/release.yml) 调用[说明生成脚本](../scripts/build-release-notes.py)读取对应文件。目录只列出已入库的版本，发布前检查步骤见[测试指南](testing.md#发布前一键检查)。

## 决策与历史方案

以下材料保留当时的目标、方案和证据。文中的发布状态、命令、行号和部署环境对应原始版本。了解现有行为时，请对照当前代码、接口说明和相应版本的测试。

| 主题 | 记录 |
| --- | --- |
| 第一版规划 | [核心设计草案](core-design.md) · [技术选型](technology.md) · [第一版实现计划](implementation-v1.md) |
| 架构治理 | [依赖与状态基线](architecture-baseline.md) · [Backend 接入演练](architecture-backend.md) · [答复恢复原始实验](architecture-reply-probe.md) · [飞书文档依赖治理](architecture-channel-documents.md) |
| 产品与交互 | [产品优化集成报告](integration-product-2-5-20261119.md) · [宠物工作台方案](pet-workbench-desk-design.md) · [邮件资源草案](email-resource-v1-design.md) |
| 提示词与群聊 | [提示词四块结构方案](prompt-four-block-structure.md) · [群聊与联调意图](group-request-intent.md) |
| 桌面控制探索 | [独立输入可行性](desktop-input-feasibility.md) · [捕获与跨桌面窗口](desktop-access-fix-280.md) · [协同控制](shared-cooperative-control-288.md) · [跨桌面后台操作](background-cross-desktop-305.md) · [Edge 后台适配](background-browser-adapter.md) |
| Web 决策 | [列表虚拟化取舍](web-phase4-milestone2b-decision.md) · [阶段五审计](web-phase5-audit.md) · [早期界面演示](../design/web-demo/README.md) |

## 评审材料

[按任务号找评审包、截图和验证记录](review/README.md)。[宠物 MCP 专项评审](pet-mcp/review/)与生成账本保留在同一模块下。[运行中收件箱截图](../artifacts/live-inbox/README.md)另有独立说明。
