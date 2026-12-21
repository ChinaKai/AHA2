# 飞书备用群发送增量评审材料

本次 L2 的代码范围固定为 `759263a6942c551bcf31a4ede906e6e90f140337..9b1bb0aceee3b8d5313c1a81c5b3b46989a26d48`。起点是开工时的本地 main，终点含实现、测试和[用户说明](../feishu-group-webhook.md)。后续只新增这份说明。尚未进行独立评审。

## 优先核对的行为

| 检查项 | 入口与预期 |
| --- | --- |
| 两次群回复和一次主动发送 | `internal/channel/feishu_webhook_delivery_test.go` 的 `TestFeishuWebhookObservedBotQueue`。先观察机器人，再同步只包含真人在内的成员清单。机器人仍有本群任务授权。主通道首次明确月限、下次直接走备用，两条回复各有原发送者和指定机器人的两个 `at`。主动发送只有机器人。三条都检查模拟 HTTP 数据和投递记录。 |
| 撤权和防循环 | `channelMentionMember` 与 `resolveMentions` 核对实例、成员有效性、自身身份和任务联系人。原提问人例外仅来自已核验的回复回执。检查 `TestFeishuWebhookSendGuards`、`TestFeishuWebhookRechecksContactAfterReservation` 和 `TestFeishuWebhookTopicOutreachOnlyChosenContacts`。话题主动联系只保留引用，不能顺带提醒原提问人。既有机器人对话终止判断在入队前执行。 |
| 图片与文件 | 对照 `internal/store/channel_events.go` 的分条规则和 `plugins/feishu/media.go` 的原生发送。主动图文复用该条记录的图片资源。缺少资源时，插件拿到的上传任务没有发送目标和正文。上传结果经原租约返回，核心重新校验授权。回复图片单独发，不重复 @。普通文件单独失败，不转外链。 |
| 重复与部分投递 | `prepareFeishuHook` 在 HTTP 前记录发送方式。上传中断视为未发，发信阶段崩溃视为结果未知。两者均不自动重投。检查 `TestFeishuWebhookUploadLeaseCannotAcknowledgeOrResend`、`TestFeishuWebhookImageLeaseAndMixedFile` 和 `TestFeishuWebhookReplyImageAndUncertainResult`。任务卡汇总正文和附件状态，正文已接受时不能因附件失败而重新排队。 |
| 隔离和模式 | `internal/httpapi/feishu_webhook_test.go` 检查多群、私聊、同时回调和未验证群。`internal/store/feishu_webhook_test.go` 检查话题开关、配置变化、未知尝试与崩溃恢复。菜单、审批、操作结果和转单不转发到群 Webhook。 |

## 隔离复查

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

本轮上述检查通过，Web 共 110 项。飞书插件与核心需配套使用。尚未实测飞书是否提醒机器人、应用上传在额度耗尽时能否成功、群机器人能否使用图片资源，以及群关键词对独立图片的影响。请求被接受只说明接口返回成功。
