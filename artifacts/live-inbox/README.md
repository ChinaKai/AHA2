# Live Inbox 验收

截图来自任务详情的「上下文」页，使用浏览器测试数据，不包含生产消息：[摘要](summary.png)、[展开](expanded.png)、[空态](empty.png)。

## 复跑命令

```sh
go test ./internal/{store,app,httpapi,backend,channel} -run 'LiveInbox|LiveNotification|LiveDelivered|LiveSteer|PetWake|PetWorkWake|TaskContext|ClaimInboxAndCreateTurn|TurnInbox|FeishuTopic|FeishuLive|WaitAgentInbox|ChannelReceipt|ApprovalResult|PetTaskWatch'
go vet ./internal/{store,app,httpapi,backend,channel,domain}
npm ci --prefix web
npm --prefix web run build
npm --prefix web test
node web/tests/live_inbox.browser.mjs
```

浏览器测试需要 Playwright 和 Chromium。可以用 `AHA_PLAYWRIGHT_MODULE`、`AHA_BROWSER_EXECUTABLE` 指向本机安装；设置 `AHA_LIVE_INBOX_SCREENSHOTS` 后会输出三张截图。中文截图需要系统有 CJK 字体。

本地验证覆盖 SQLite 领取与回队、回执归属、话题边界、预览接口鉴权，以及页面中英文、窄屏和 SSE 刷新。没有连接真实飞书租户或生产后端做端到端验证。
