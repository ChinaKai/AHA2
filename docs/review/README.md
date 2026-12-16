# 历史评审材料

[返回文档导航](../README.md)

按任务号查评审时使用的原件。复查时先读包内的基线、候选提交和验证范围，再看增量、截图或测试结果。历史包里的工作目录、命令和提交号沿用当时的写法。有关当前版本的操作，请看[使用与维护](../README.md#使用与维护)。

## 按任务查找

| 任务 | 主题 | 材料 |
| --- | --- | --- |
| 724 | 思考过程筛选与 Agent 更新 | [首轮](task-724-review-packet.md) · [第二轮](task-724-review-packet-r2.md) |
| 726 | ADB 连接方式 | [评审包](task-726-review-packet.md) · [第三轮](task-726-review-packet-r3.md) · [核心](task-726-review-packet-diff-1-go-core.md) · [API](task-726-review-packet-diff-2-go-api.md) · [Web](task-726-review-packet-diff-3-web.md) · [Go 测试](task-726-review-packet-diff-4-go-tests.md) · [浏览器测试](task-726-review-packet-diff-5-browser-tests.md) |
| 728 | 宠物模型设置 | [首轮](task-728-review-packet.md) · [第二轮](task-728-review-packet-r2.md) · [第三轮](task-728-review-packet-r3.md) · [第四轮](task-728-review-packet-r4.md) · [第五轮](task-728-review-packet-r5.md) · [Go 差异](task-728-review-packet-diff-1-go.md) · [Web 差异](task-728-review-packet-diff-2-web.md) |
| 732 | 协议与服务端命令限制 | [评审包](task-732-review-packet.md) |
| 736 | 渠道权限申请与任务栏 | [评审包](task-736-review-packet.md) · [截图](task-736-screenshots/) |
| 737 | 共享浏览器的 Owner 操作 | [评审包](task-737-review-packet.md) |
| 738、742 | ADB 转发和跨任务绑定 | [738](task-738-review-packet.md) · [742](task-742-review-packet.md) |
| 743 | 技能选择器超时 | [评审包](task-743-review-packet.md) |
| 747 | 渠道页与任务栏布局 | [评审包](task-747-review-packet.md) |
| 751 | Codex 长历史恢复与 RPC 大帧读取 | [评审包](task-751-review/review-packet.md) · [增量复审](task-751-review/review-packet-increment.md) |
| 753 | 授权修复 | [评审包](task-753-review/review-packet.md) · [验证记录](task-753-review/validation-results.txt) |
| 755 | 短屏侧栏与渠道图标 | [评审包](task-755-review/review-packet.md) · [截图与测试结果](task-755-review/) · [校验清单](task-755-review/SHA256SUMS) |
| 757 | 0.5.558 前端发布检查 | [评审包](task-757-review/review-packet.md) |
| 879 | Agent 附件上传 | [评审包](task-879/review-packet.md) |
| 880 | 飞书云文档媒体 | [评审包](task-880/review-packet.md) |
| 895 | Windows 发布包换行符 | [评审包](task-895/review-packet.md) |
| 933 | 上下文用量汇总 | [评审包](task-933-review-packet.md) |

## 从旧路径定位原件

- 在 `af73cc3e` 中，751 的两个评审包位于仓根，现同放在 [task-751-review](task-751-review/)。753、755、757 的目录整体移入本目录，文件名和包内相对位置不变。757 首段所列的旧仓根路径记录了当时的交付位置。
- 755 的校验清单使用包内相对文件名。在仓根执行 `(cd docs/review/task-755-review && sha256sum -c SHA256SUMS)` 可核对原件。
- 以后需要入库的评审材料放在 `docs/review/` 下，按任务号分目录。保留评审所需的原件与校验关系，临时运行目录不随评审包入库。

## 仓根临时目录的历史

仓根 `tmp/` 的历史快照可按 `af73cc3e:tmp` 查找。两份附件测试样本来自 `8b5c9c21`，其余 657 条来自 `9e30c0aa`，包括历史运行记录、一次性实验、参考素材和环境残留。这里只停止跟踪，没有重写提交历史。旧日志和素材仍在历史中，查阅时注意原有访问范围。

- **原工作树**　停止跟踪时保留磁盘上的文件。根级忽略规则仅影响 Git。只要旧目录仍在，Go 仍可能枚举其中的包。
- **其他检出**　更新到移出提交时，Git 可能移除原先跟踪且未修改的副本。有本地工作需要保留时，先在仓库外单独备份。全新检出不再包含这批文件。
- **取回原件**　用 `git ls-tree af73cc3e -- tmp` 确认目录。需要副本时，在仓根运行 `git archive --format=tar af73cc3e -- tmp`，把标准输出重定向到仓库外的新归档文件。在独立空目录查看，保留四条符号链接，不跟随它们。若只需在原工作树恢复旧索引，先确认没有同路径的暂存改动，再用 `git restore --source=af73cc3e --staged -- tmp`。此命令不恢复磁盘文件。

干净检出的根模块少枚举七个无测试的本地诊断包，分别是 `tmp/db-inspect`、`tmp/diag-modeldetect`、`tmp/probe-direct`、`tmp/provider-probe`、`tmp/session-debug`、`tmp/sync-diag` 和 `tmp/winprobe`。历史手工命令若用到这些路径，需要先查对应提交。
