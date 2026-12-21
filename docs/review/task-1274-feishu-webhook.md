# 飞书备用群发送增量评审材料

首轮 L2 的代码范围为 `759263a6942c551bcf31a4ede906e6e90f140337..9b1bb0aceee3b8d5313c1a81c5b3b46989a26d48`。起点是开工时的本地 main，终点含实现、测试和[用户说明](../feishu-group-webhook.md)。首轮评审 task-1276 对 `d45e113e` 提出 REQUEST_CHANGES。

## task-1276 增量复审

起点为 `d45e113e3f33ede08796c420066f90a47097ec50`，终点为本次修复提交。正文被主应用明确月限拒绝，再经 Webhook 返回 503。若此时提前恢复原应用或跨月，旧逻辑会先选原应用，跳过备用路径里的正文检查。

现在 `ClaimChannelDeliveries` 在交出附件租约前，按实例、会话、订阅、来源事件和先后顺序定位正文，检查最新重放代次。只有 `delivered/provider_accepted` 能放行。缺少确认时，在同一事务内以 `feishu_webhook_body_unconfirmed` 结束附件租约，保留正文原结果。没有正文的独立图片、私聊和其他提供方沿用原路径。

| 正文 Webhook 结果 | 提前恢复、北京时间跨月、改为仅原应用，各测一次 | 修复后 |
| --- | --- | --- |
| HTTP 503 或 HTTP 400 | 基线六例都发出孤立图片 | 六例均无图片任务、上传或发信，正文只尝试一次备用发送 |
| 接口接受 | 基线三例各发一张图片 | 三例各发一张图片，回执均为 `provider_accepted` |

仓内测试覆盖领取和回执。另用临时 Go overlay 把 `rejectNativeBody`、`acceptNativeImage` 接到飞书插件 `runtimeClient.deliver`，通过本地 HTTP 回调核心，用模拟 SDK HTTP 核对图片上传、消息类型和次数。当前插件跑了修复前后两版，旧插件用 `759263a6` 的 main.go 和 media.go 跑了修复版，遇到仅上传任务没有发送请求。未连接真实飞书。

**已有差异**　主应用正常领取时会核对群成员身份，未重新核对任务联系人授权。合成的主动发送在入队后撤权，基线和修复版的原应用目标里都仍有该联系人。此次未改主应用提及策略。备用路径因撤权拒绝正文后，切换到原应用也不能发出其附件。

### 复跑增量

使用下文的 8 线程和临时目录设置。先将两份基线生产源码映射到当前测试，预期六项失败、三项通过。第二条测试命令验证修复版，另含撤权、独立图片、跨作用域、顺序和重放测试。

```bash
python3 - <<'PY'
from pathlib import Path
import json, os, subprocess
tmp = Path(os.environ["AHA2_SCRATCH_DIR"])
files = {}
for name in ["channel_runtime.go", "feishu_webhook_delivery.go"]:
    path = "internal/store/" + name
    (tmp / name).write_bytes(subprocess.check_output(["git", "show", "d45e113e:" + path]))
    files[str(Path.cwd() / path)] = str(tmp / name)
(tmp / "before.json").write_text(json.dumps({"Replace": files}))
PY
go test -p 8 -parallel 8 -count=1 -overlay="$AHA2_SCRATCH_DIR/before.json" -run '^TestFeishuAttachmentAfterRecovery$' -v ./internal/channel
go test -p 8 -parallel 8 -count=1 -run '^TestFeishuAttachment' -v ./internal/channel ./internal/store
```

## 首轮优先核对的行为

| 检查项 | 入口与预期 |
| --- | --- |
| 两次群回复和一次主动发送 | `internal/channel/feishu_webhook_delivery_test.go` 的 `TestFeishuWebhookObservedBotQueue`。先观察机器人，再同步只包含真人在内的成员清单。机器人仍有本群任务授权。主通道首次明确月限、下次直接走备用，两条回复各有原发送者和指定机器人的两个 `at`。主动发送只有机器人。三条都检查模拟 HTTP 数据和投递记录。 |
| 撤权和防循环 | `channelMentionMember` 与 `resolveMentions` 核对实例、成员有效性、自身身份和任务联系人。原提问人例外仅来自已核验的回复回执。检查 `TestFeishuWebhookSendGuards`、`TestFeishuWebhookRechecksContactAfterReservation` 和 `TestFeishuWebhookTopicOutreachOnlyChosenContacts`。话题主动联系只保留引用，不能顺带提醒原提问人。既有机器人对话终止判断在入队前执行。 |
| 图片与文件 | 对照 `internal/store/channel_events.go` 的分条规则和 `plugins/feishu/media.go` 的原生发送。主动图文复用该条记录的图片资源。缺少资源时，插件拿到的上传任务没有发送目标和正文。上传结果经原租约返回，核心重新校验授权。回复图片单独发，不重复 @。普通文件单独失败，不转外链。 |
| 重复与部分投递 | `prepareFeishuHook` 在 HTTP 前记录发送方式。上传中断视为未发，发信阶段崩溃视为结果未知。两者均不自动重投。检查 `TestFeishuWebhookUploadLeaseCannotAcknowledgeOrResend`、`TestFeishuWebhookImageLeaseAndMixedFile` 和 `TestFeishuWebhookReplyImageAndUncertainResult`。任务卡汇总正文和附件状态，正文已接受时不能因附件失败而重新排队。 |
| 隔离和模式 | `internal/httpapi/feishu_webhook_test.go` 检查多群、私聊、同时回调和未验证群。`internal/store/feishu_webhook_test.go` 检查话题开关、配置变化、未知尝试与崩溃恢复。菜单、审批、操作结果和转单不转发到群 Webhook。 |

## 首轮隔离复查

在任务独立工作树执行。测试使用临时 SQLite、模拟飞书和本地测试 HTTP 服务，不需要真实渠道。以下命令在构建机使用 8 线程。Web 在 scratch 副本中构建，测试会读取同级 internal 源码。

```bash
set -eu
base=759263a6942c551bcf31a4ede906e6e90f140337
tip=9b1bb0aceee3b8d5313c1a81c5b3b46989a26d48
git diff --check "$base..$tip"
git diff --stat "$base..$tip"
export GOMAXPROCS=8
tmp=$(mktemp -d /srv/build/users/kaikai/tmp-for-build/task1274.XXXXXXXX)
ui=$(mktemp -d "$AHA2_SCRATCH_DIR/review.XXXXXXXX")
trap 'rm -rf -- "$ui" "$tmp"' EXIT
export TMPDIR="$tmp" GOTMPDIR="$tmp"
go test -p 8 -parallel 8 ./internal/store
go test -p 8 -parallel 8 ./internal/channel
go test -p 8 -parallel 8 ./internal/httpapi ./internal/architecture -run 'FeishuWebhook|TaskChannelRoute|ChannelRuntimeCapability|DependencyBoundaries'
go vet -p 8 ./internal/store ./internal/channel ./internal/httpapi
(cd plugins/feishu && go test -p 8 -parallel 8 ./... && go vet -p 8 ./...)
cp -r scripts assets web "$ui/"
ln -s "$PWD/internal" "$ui/internal"
(cd "$ui/web" && npm ci --offline --no-audit --no-fund --logs-dir="$ui" && node ../scripts/build-web.mjs && node --test tests/channel_deliveries.test.mjs tests/build.test.mjs)
```

首轮上述检查通过，Web 共 110 项。此次增量没有改动 Web。飞书插件与核心需配套使用。尚未实测飞书是否提醒机器人、应用上传在额度耗尽时能否成功、群机器人能否使用图片资源，以及群关键词对独立图片的影响。请求被接受只说明接口返回成功。
