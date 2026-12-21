# 共享浏览器远程操作与隔离验收

## 数据流

Owner 在任务中选择一个标签，面板用同源 WebSocket 连接 `/api/v1/browser-grants/{id}/tabs/{tab}/stream`。必须有 Owner 会话、明确的同源 Origin 和首条 start 消息中的 CSRF。只读预览需要 snapshot，输入另查 interact，控制模式仍由 Owner 手动打开。Go 固定授权、会话代次、宿主窗口和标签，发帧前、输入时及空闲时重新查权限。输入沿用操作租约、fence、输入串行队列与脱敏审计。Agent 的操作集合和快照接口不变。

宿主只对当前页面建立 CDP 会话。活动画面采用 Chromium 原生 JPEG 85，限制在 2560×1600 以内，约每 75 ms 最多发一张。连续 220 ms 没有新的画面后补 PNG。通常由 Playwright 按设备像素截图，超过 900 万设备像素时走 CDP 截图。单帧最多 4 MiB，过大的 PNG 会跳过。截图本身可能触发一次相同的原生画面，宿主确认这次回调，但不会重置补帧定时器。静止时只做会话、窗口归属和可见性检查，不定时截图。动画、光标闪烁等仍会触发更新。

宿主到 Go 用已鉴权的回环 HTTP 长响应，头部为大端 uint32 图片长度、两个 uint16 CSS 视口宽高，随后是图片。Go 发给面板时把长度换成序号。Web 解码并更新图片，在动画帧回调确认序号，Go 收到确认前只留一张最新待发帧。5 秒没有图片确认或约 12 秒没有心跳回应时断开。连接和解码结果都绑定当前选择。页面隐藏、面板暂停、换页和释放会清理旧连接、图片 URL 及待发操作。同一标签已有直播连接、宿主较旧或升级握手失败时，面板回退到原 HTTP 接口并退避重连。

鼠标左键按下就发，后续移动和释放按序执行。第二次按下使用点击次数 2。HTTP 和触控路径在抬起时立即发单击，第二击只补一次。拖动时只合并相邻的待发移动。键盘使用完整按键或组合键，输入法提交文本。Web 保留至多 4 个未确认输入，待发上限 64，溢出会取消连接并提示。失焦或断开时清空未发送输入，宿主负责结束已按下的鼠标。遇到提示应先核对页面，已到达宿主的操作可能已执行，重连不会自动重发。

## 复测方法

在两个独立检出目录运行同一组输入。基线可用 `693d7873`，其生产代码与 `b131e8cd979c2200abf9f04fe536778762b201b8` 相同，只增加测试入口。候选使用本分支。测试只在回环监听，临时数据库、合成 Owner、独立 Profile 和合成文字页由夹具创建。使用完整 Edge、Playwright 1.49.0、Go 和支持项目 Web 构建的 Node，提前准备好 Web 依赖。请在专用测试虚机或独立测试桌面运行，勿使用真实账号、Profile 或用户交互桌面。

以下 PowerShell 命令在仓库根目录执行。先在两边测独占窗口，均保持相同显示模式和系统缩放。预装的 Edge 和 Playwright 路径按测试机修改。

```powershell
$work = Join-Path ([IO.Path]::GetTempPath()) ("task1280-" + [guid]::NewGuid())
New-Item -ItemType Directory -Path $work | Out-Null
$env:TEMP = $env:TMP = $env:TMPDIR = $env:GOTMPDIR = $work
$env:GOMAXPROCS = "8"
$env:AHA2_CHROMIUM_EXECUTABLE = "${env:ProgramFiles(x86)}\Microsoft\Edge\Application\msedge.exe"
$pw = (Resolve-Path .\browser-host\node_modules\playwright\index.mjs).Path
$env:AHA2_PLAYWRIGHT_MODULE = $pw
$env:AHA2_CHROMIUM_HEADED = "1"
$env:AHA2_BROWSER_VIEW_TEST = "1"
$env:AHA2_CAPTURE_PROBE = "1"
$env:AHA2_VIEW_CHECKS = $env:AHA2_VIEW_WINDOW = $env:AHA2_VIEW_DPR = "0"
npm.cmd --prefix web run build
go test -p 8 -parallel 8 ./internal/httpapi -run '^TestBrowserViewReal$' -count=1 -v
```

接下来只在候选目录运行。分窗检查包括按下后失焦、HTTP 回退、重新连流、DPR 2、调整视口、85% 面板缩放、触控、中文合成事件、旧帧迟到和撤销。宿主回归另查三方窗口归属、上传、下载和末窗回收。最后一条测试使用 file URL 以兼容 Windows 的 Node 动态导入。

```powershell
$env:AHA2_CAPTURE_PROBE = "0"
$env:AHA2_VIEW_WINDOW = "1"
$env:AHA2_VIEW_CHECKS = "1"
go test -p 8 -parallel 8 ./internal/httpapi -run '^TestBrowserViewReal$' -count=1 -v
$env:AHA2_VIEW_DPR = "2"
$env:AHA2_VIEW_CHECKS = "only"
go test -p 8 -parallel 8 ./internal/httpapi -run '^TestBrowserViewReal$' -count=1 -v
$env:AHA2_PLAYWRIGHT_MODULE = ([uri]$pw).AbsoluteUri
node --test --test-concurrency=8 browser-host/real-chromium.test.mjs
```

每条命令检查退出码。日志必须显示 `headed` 和实际宽高、DPR。若降级为无头模式，夹具会失败。对照无头时另开终端从头执行，将 `AHA2_CHROMIUM_HEADED` 改为 `0`。每轮核实测试进程退出后，仅清理这次创建的临时目录。检测中文输入法候选窗、真实局域网延迟时还需隔离的 Windows 主机和独立的 Owner 端，以上夹具始终只测本机回环。

## Builder 实测记录

2026-12-21，Ubuntu 26.04.1，Edge 158.0.4370.45，Playwright 1.49.0，Node 24.21.0，Go 1.27.4。进程限定 CPU 0–7。两端都是无头 Edge，宿主 `session.displayMode` 断言为 `headless`，远端视口 1280×800 CSS 像素，Owner 视口 1280×900，双方 DPR 1，独占授权，127.0.0.1 回环。基线和候选都经过实际面板、Owner 会话、Go HTTP API 和宿主。对照候选生产代码为 `1590d1f0`。

| 指标 | main 基线 | 候选 |
| --- | ---: | ---: |
| 点击 20 次，P50 / P95 | 365 / 366 ms | 49 / 50 ms |
| 连续滚动，颜色变化帧率 | 7.6 FPS | 12.0 FPS |
| 滚动约 5 秒的图片载荷 | 5,295,826 B | 9,236,212 B |
| 静止 4 秒的图片载荷 | 251,607 B | 0 B |
| 最终滚动距离 | 4800 px | 4800 px |

在文字列表上点 20 次，每次远端 click 切换固定色块，面板识别变色后等 400 ms 再点。计时从 Owner 的 pointerdown 开始，到动画帧回调首次从当前已解码的可见图片读出新颜色结束。这个指标近似首次绘制，不含物理屏幕扫描时间。用排序后第 10 和 19 个样本算分位数。随后等待 1.5 秒，统计 4 秒空闲，再按每 50 ms 一次、每次 48 px 发 100 次滚轮事件。色块随实际滚动位置改变，FPS 只数面板读到的不同颜色。统计 HTTP 图片正文或 WebSocket 二进制帧，包含候选每帧 8 字节的头，不含协议、输入、状态同步或心跳开销。

同页单独改变色块 20 次，JPEG 85 原生推流从发起变更到宿主收到帧的 P50/P95 为 15/18 ms，设备像素截图为 49/51 ms。这里的宿主数据是独立探针，不能直接从端到端分位数相减得到网络耗时。

候选在主测序列共收到 21 张 PNG。每 5 秒滚动的载荷增加约 74%，折合约 14.8 Mbit/s。夹具 Node 进程在活动和静止区间分别消耗 924 ms 和 27 ms CPU 时间，包含 Playwright 和测试驱动，不含 Edge 子进程或 Go 服务。没有测整机 CPU、长期内存或真实局域网。低带宽环境会受单帧大小和确认往返耗时限制。

另一次分窗测试使用 DPR 2、970×610 CSS 视口，确认 PNG 宽 1940 像素。面板 CSS 缩放 85% 后，模拟触控中心落在远端 (485, 305)。真实宿主测试核对三个窗口 ID、跨窗请求拒绝、撤销后其余窗口、延迟读上传、下载以及最后一窗回收。Windows 有界面、物理触屏、系统输入法和局域网仍需复验。

## 本次验证命令

以下命令均退出 0。真实浏览器测试按上文配置环境，Web 面板夹具另用缓存中的 Playwright 和 Chromium headless shell，切换入口回归使用完整 Edge。宿主套件 102 项通过，Windows 专属进程锁测试在 Linux 跳过。常规 Go 测试默认跳过真实浏览器夹具，已另行显式启用。最后调整截图尺寸后，重跑了宿主分窗用例和端到端、Web 回归。

```sh
npm --prefix web run build
node --test --test-concurrency=8 web/tests/browser*.test.mjs
node web/tests/browser_task_panel.browser.mjs
node web/tests/browser_targets_split.browser.mjs
node --test --test-concurrency=8 browser-host/*.test.mjs
node --test --test-concurrency=8 --test-name-pattern='shared windows isolate' browser-host/real-chromium.test.mjs
go test -p 8 -parallel 8 ./internal/browser
go test -p 8 -parallel 8 ./internal/browser/... ./internal/httpapi -run 'Browser|^TestHTTPHost|^TestHostManager'
go vet -p 8 ./internal/browser/... ./internal/httpapi
go test -race -p 8 -parallel 8 ./internal/browser ./internal/httpapi -run 'Browser|^TestHTTPHost|^TestHostManager'
go test -race -p 8 -parallel 8 ./internal/browser -run 'Action|Interact|TabFrame|Window'
AHA2_BROWSER_VIEW_TEST=1 AHA2_VIEW_DPR=2 AHA2_VIEW_CHECKS=only AHA2_VIEW_WINDOW=1 go test -race -p 8 -parallel 8 ./internal/httpapi -run '^TestBrowserViewReal$' -v -count=1
AHA2_BROWSER_VIEW_TEST=1 AHA2_VIEW_CHECKS=1 go test -p 8 -parallel 8 ./internal/httpapi -run '^TestBrowserViewReal$' -v -count=1
AHA2_BROWSER_VIEW_TEST=1 AHA2_VIEW_DPR=2 AHA2_VIEW_CHECKS=only AHA2_VIEW_WINDOW=1 go test -p 8 -parallel 8 ./internal/httpapi -run '^TestBrowserViewReal$' -v -count=1
```
