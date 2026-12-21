# Low Latency Shared Desktop

Owner Inbox 235 asks to fix stale-frame rejection and improve WAN operation
towards real time with adaptive resolution. No automatic deployment, persistent
preview, external infrastructure, VM, permission or firewall changes.

## Native (sub-001)

Keep existing Provider/ForegroundProvider behavior and protection. Add
`PreviewProvider.ObservePreview(ctx, window, FrameOptions)` using types.go.
FrameOptions max_width/max_height/quality are server validated. Produce JPEG,
resize BEFORE image encoding, preserve aspect ratio, never upscale. Default
1280x720 quality 65; bounds width 320..1920, height 180..1080, quality 35..85.
Observation `width,height,surface` remain ORIGINAL input coordinates/identity.
`preview_width,preview_height,mime` describe the actual JPEG bitmap. `image`
remains base64 on the local helper pipe/legacy JSON path; Web transport strips it
and sends binary JPEG. Legacy direct ObserveForeground may retain full PNG for
compatibility/native fixtures.

Replace per-call PowerShell/Add-Type with resident helper(s), compiling fixed
source once and exchanging bounded length-delimited or line JSON requests with
request IDs. Separate capture and action workers so image work cannot starve
Stop/input. Preserve Job containment, sanitized environment, bounded outputs,
timeouts, no speculative action retry, canceled-batch key release and foreground/
desktop/owner-chain safeguards. Parent must kill/reap a failed worker and discard
its pending reply, not replay an uncertain action on a restarted worker.
Provide `Close() error` for cleanup; idle reaping (e.g. 30s) and parent death must
also stop workers. No setup token or AHA capability passed to helpers.

Native tests: repeated warm capture latency and JPEG size at multiple scales,
aspect/logical-coordinate invariance, resident reuse, restart/cancel and input
not queued behind capture. Only owned Windows fixtures; no user window controls.
Return actual cold/warm measurements, not a real-time claim from compilation.

## Manager / HTTP (Main)

Bounded recent snapshots replace single latest-per-actor storage. Frames are not
invalidated by a newer observation; keep at most 64 foreground metadata snapshots
per view, 4 background, TTL 30s, max 8 owner views per session. Never retain image
bytes or value/name text just for action validation. Legacy request without
action_id consumes its referenced snapshot once; new requests with action_id
may reuse a still-valid displayed frame but each action ID executes at most once.
Bound replay records and fail closed when full; don't evict a live action ID
and permit it to replay. Control transfer/stop clears frames and revokes operations.

Web requests carry random per-mount `view_id` (1..64 ASCII alnum/_/-). Owner actor
namespace derives from authenticated user request, not arbitrary client actor.
Agent requests reject view_id and retain turn-bound actor. Each view sees only
its frame IDs. Inputs always recheck task/session/revision/controller, native
surface/geometry and desktop identity. Action ID is optional 1..64 ASCII token.

Foreground capture and input use independent cancellation/serialization lanes.
Input must not wait for a slow frame capture or frame download. Discard captures
crossing an action epoch rather than publishing a pre-action result afterwards.
Background mode remains conservative. No automatic retry of uncertain actions.

Capture scheduling covers snapshots, live previews, and window/target enumeration.
Use one bounded native capture lane: interactive reads precede the next waiting
stream frame, with at most three consecutive priority dispatches when a preview
is waiting. Preserve FIFO within each class. Queue at most 64 requests globally
and 16 observations per session; include queue time in the operation deadline
and grant expiry. Ordinary preview contention waits inside the same request,
not an Agent-side busy/retry loop. Legacy Agent reads still return full captures,
never a cached/downscaled viewer frame.

Queued reads are canceled on stop, transfer, switch, expiry and manager close.
Recheck session identity/revision, actor/controller, stream lease and cancellation
after admission, before native work. Stream disconnection or transient task-read
failure closes that request without revoking a valid grant; confirmed task removal
or terminal state still revokes sharing.

## WebSocket Protocol (Main / sub-002)

GET `/api/v1/tasks/{id}/desktop/stream?session_id=...` uses existing session auth.
No tokens in URL. Always enforce same-origin for this sensitive socket.
First TEXT message (within 5 seconds) must be:

    {"type":"start","csrf_token":"...","view_id":"...",
     "max_width":1280,"max_height":720,"quality":65,"interval_ms":100}

sub-002 may add `api.csrfToken()` read-only getter for this handshake. Never log
the handshake/token. Server validates CSRF and active, non-terminal shared
foreground session BEFORE any capture, then sends:

    {"type":"ready","protocol":1,"status":{...}}

Frames are single BINARY WebSocket messages:

    4-byte unsigned big-endian JSON length
    UTF-8 JSON metadata
    raw JPEG/PNG bytes (no base64)

Metadata:

    {"type":"frame","observation":{...,"image":"","mime":"image/jpeg",
      "preview_width":1280,"preview_height":720,"width":2560,"height":1440},
     "capture_ms":40,"interval_ms":100}

JSON limit 64KB, image limit 8MB; reject malformed packets/unsupported mime.
Client decodes and displays, then sends TEXT ack:

    {"type":"ack","frame_id":"...",
     "max_width":1280,"max_height":720,"quality":65,"interval_ms":100}

Server allows at most TWO unacknowledged frames (bounded backpressure). It does
not capture/queue a frame per timer when the client is slow. Drop stale captures,
never build an unbounded backlog. Timeout stalled readers. TEXT messages may also
be `{"type":"status","status":...}` or `{"type":"error","error":"desktop_..."}`.
No input messages on the video socket: existing HTTP actions/control/stop remain
separate so a slow frame write cannot block control handling.

Recheck owner authentication lifetime and task/session/controller revision while
streaming; stale socket must not outlive logout, stop or expiry. Disconnect drops
snapshots produced by that connection but preserves newer HTTP fallback frames
for the same view. It does not revoke another view's grant or close apps.

## Web UX (sub-002)

Use streaming for foreground when `status.stream_supported` is true; keep
background/compatibility polling, with lower-cost query options for foreground
fallback. The default mode is auto: adapt scale/quality/interval using measured
frame cycle, payload size and decode time with hysteresis. Provide restrained
auto/quality/low-bandwidth selector and resolution/FPS/latency indicators.
Logical input mapping MUST use observation.width/height, not JPEG naturalWidth.
HTTP actions include view_id and crypto-random action_id; preserve displayed
frame while a pointer gesture is active, dropping/acking newer frames safely.
No delayed input replay after takeover/disconnect; HTTP input stays serialized.
Printable text may continue through the reliable existing editor.

Do not reconnect into unauthorized/expired session or hide transfer/partial
action errors. Close socket/revoke Blob URLs/clear timers on unmount, task change,
hidden page, logout and stop; reconnect boundedly on visible transient failures.
If WebSocket is blocked, fall back honestly to adaptive HTTP observations, not
the old 3.6MB/2.5-second path. Keep native select popup DOM stable across frames.

## Verification

Manager: delayed delivery of older valid frame, simultaneous views, consume/replay,
revocation, TTL/count caps, capture-vs-input cancellation/priority.
Continuous multi-view preview must not starve one Agent screenshot request; bounded
priority must also allow previews to progress. Verify queued cancellation, stream
lease replacement, enumeration serialization and input independence.
HTTP/WS: CSRF, origin, task/owner isolation, logout/expiry/stop, malformed/oversized
messages, two-frame credit bound and slow reader; input unaffected by pending
capture/write. Agent legacy compatibility and a single successful Agent HTTP
read while a live socket is capturing. Canceled/transient task lookups preserve
sharing; confirmed missing or terminal tasks do not.
Web: delayed/throttled mock transport, adaptive downgrade/recovery, input coordinate
mapping at different resolutions, dropdown/gestures/drafts and reconnect cleanup.
Native: actual owned fixture warm performance + compressed sizes, input regression.
Report simulated WAN separately from real public-network measurement.

## 共享桌面和窗口的自动预览与输入（task-1281）

Web 自动档从 1440×810、JPEG 76、100 ms 开始。连续 8 个轻量且解码快的活动帧可以升到 1920×1080、82、80 ms。连续两次过慢就降档。如果刚升档就回退，再次尝试前需要的快帧数翻倍，最多 64 帧。单帧体积大不会单独触发降档。手动清晰、手动省流和未指定参数的旧客户端仍用原来的设置。HTTP 回退最多同时取一帧，常规轮询间隔至少 120 ms。连续操作时的更新方式见下文。

协议版本仍为 1。服务端用 `ready.changes=true` 声明支持变化检测。仅在收到该声明且已显示自动档帧后，Web 才在 ACK 里发 `changes=true`。丢弃帧的 ACK 释放额度并请求恢复完整预览。较早帧的迟到 ACK 只能释放额度。最多两帧未确认，超过 10 秒未确认会断开。输入继续走 HTTP。

- 每个连接单独记录画面摘要。Windows 读取原尺寸位图并完成遮挡和空白检查后，在缩放前对全部像素做比对。相同目标、相同配置和操作序号下，静止探测可跳过缩放与编码。采集后的身份和控制检查照常执行。无法计算原始摘要时，仍可对编码结果和元数据做比对。等尺寸时直接编码，保留现有 GDI+ JPEG 编码器和上限，未改变色度采样方式。
- 自动档质量至少为 75 时，须连续两次以上采到相同的有效画面，且最后一次比原帧晚至少 500 ms，下一次采集才补一帧，最高 1920×1080、85。拥塞造成的时间间隔本身不算静止。保持宽高比，不放大小窗口。静止时约每 3 秒刷新一次帧凭据。跳过的探测不占 64 帧历史。下一帧的 `idle=true` 表示期间省略过相同帧，客户端不拿这段间隔判断网络拥塞。低带宽档不强行补大图。
- 操作结束会唤醒串流检查。交互档按上次发出帧的采集起点计算，最快约 67 ms 后再次采集。跨越输入的采集仍作废。两帧可同时解码，按到达序号防止旧帧覆盖，换连接时释放解码器和 Blob URL。
- 从按下到释放固定显示帧，释放时立即发送一次完整点击。两次释放各一对按下和抬起，双击由 Windows 按实际到达间隔和系统设置识别。网络延迟过大可能分成两次单击。不会追加第三次，也不会重发结果不确定的请求。
- 指针操作串行，等待回执时视频继续更新。最多暂存 4 个尚未发送的指针操作，每个最多等 400 ms。同一帧、同一坐标、同方向的相邻滚轮可在原有 2400 限制内合并。只在上一个请求明确成功后发送下一项，用原始帧 ID 和独立动作 ID。失焦、切换、断开、过期、权限或原生表面变化会丢弃待发项。文字草稿和快捷键不进入该队列。坐标取原始宽高和当前图像边界，和 JPEG 尺寸无关。

### 复验入口

在隔离目录准备对应提交的源码、Go、Node、锁文件指定的 Web 依赖和 Playwright。运行 Web 夹具前执行 `npm --prefix web run build`。`AHA2_WEB_VALIDATION_DIR` 指向含 `node_modules/playwright` 的目录，`AHA_BROWSER_EXECUTABLE` 指向 Chromium 可执行文件。默认使用本次构建的 `web/build`，也可用 `AHA_DESKTOP_BUILD` 指定绝对路径。使用临时浏览器上下文，禁止使用日常 Profile 和真实账号。

**无桌面输入的回环测量**可在 Linux 运行。它启动临时内存数据库、自建测试账号和只监听回环的 Go 服务，使用真实会话校验、HTTP、WS 和 Chromium。画面由 Go 生成，输入只改变内存计数器。

```sh
AHA_DESKTOP_FEEDBACK=synthetic go test -count=1 -p 8 -parallel 8 -v ./internal/httpapi -run '^TestDesktopFeedbackLoopback$'
node --test --test-concurrency=8 web/tests/*desktop*.test.mjs
node --test --test-concurrency=8 web/tests/desktop*.browser.mjs
```

后两条命令中，浏览器套件从仓库相对位置 `.tools/web-validation` 加载 Playwright。设置 `AHA_BROWSER_SCREENSHOT_DIR` 到本轮临时目录。只测输入顺序、慢回执和解码乱序时，运行 `web/tests/desktop_panel.test.mjs` 即可。Go 测试 `TestFramesDelayedDeliveryViewsAndReplay`、`TestSharedInputRemainsSingleFlightAndOwnerStopCancels`、`TestDesktopBatchExecutionAndFailFast` 使用模拟提供方，不注入系统输入。

**Windows 离屏编码**只需 `desktop.test.exe`、Windows PowerShell 5.1、.NET Framework 桌面程序集和临时测试环境。可在 Linux 交叉生成。不要对测试二进制省略运行过滤器。

```sh
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go test -p 8 -parallel 8 -c -o "$TMPDIR/desktop.test.exe" ./internal/desktop
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go test -p 8 -parallel 8 -c -o "$TMPDIR/httpapi.test.exe" ./internal/httpapi
```

```powershell
$env:AHA_DESKTOP_FEEDBACK = 'offscreen'
.\desktop.test.exe -test.v -test.run '^TestNativePreviewOffscreen$'
```

该入口只编译助手代码并绘制 1920×1080 内存位图，检查右下角单像素变化、三档缩放和 JPEG 解码标记，输出各 20 次热编码的字节数与耗时。它不创建业务窗口、不枚举窗口、不读屏、不调用输入。不能据此推断真实抓图、显示 FPS 或系统双击。现有真实抓图用例经过 Windows 输入桌面检查，没有验证过可在非交互桌面运行的真实读屏入口。

**以下命令只允许在一次性、独立登录的 Windows 交互虚拟机中运行**。不要在日常桌面运行。先准备隔离的临时用户、Profile 和测试目录，退出其他应用。按 100%、150% 和 200% DPI 记录屏幕尺寸、实际窗口尺寸、网络及运行模式。先跑基线，再在同一环境跑候选，分别保留测试输出和退出码。每条命令单独执行，失败时先检查测试环境和窗口身份。

```powershell
$env:AHA_NATIVE_STREAM_TEST = '1'
go test -count=1 -p 8 -parallel 8 -v ./internal/desktop -run '^TestNativeResidentPreviewPerformance$'
$env:AHA_FOREGROUND_FIXTURE_TEST = '1'
go test -count=1 -p 8 -parallel 8 -v ./internal/desktop -run '^TestForegroundNativeOwnedWindow$'
$env:AHA_FOREGROUND_DESKTOP_TEST = '1'
go test -count=1 -p 8 -parallel 8 -v ./internal/desktop -run '^TestForegroundNativeOwnNewDesktop$'
$env:AHA_DESKTOP_FEEDBACK = 'isolated-windows'
go test -count=1 -p 8 -parallel 8 -v ./internal/httpapi -run '^TestDesktopFeedbackOwnedWindow$'
```

第一项只抓自建非激活窗口。第二项为两次独立点击和显式 `double_click` 各读一次起始计数，分别断言双击计数增加 1。它也检查拖动、滚轮、中文、焦点、过期几何和取消后按键释放。第三项会创建、切换和清理测试虚拟桌面，检查显示器坐标和实际输入。第四项通过同一个 Web 测量脚本操作自建 WinForms 文字窗口，测真实单窗采集和输入到 Chromium 首次可见标记的回环耗时。它需要构建好的 Web、Playwright 和 Chromium。使用交叉编译的 `httpapi.test.exe` 时，在源码树的 `internal/httpapi` 目录用 `-test.v -test.run '^TestDesktopFeedbackOwnedWindow$'` 运行，保留相邻的 `internal/desktop/*.cs`、`foreground_native_fixture.ps1`、`web/tests/desktop_feedback.mjs` 和 `web/build`。这些入口都不提供跨机局域网测量。

### 2026-12-21 同机对照

基线产品代码为 `b131e8cd979c2200abf9f04fe536778762b201b8`，候选代码为 `72e81387cf13d7a32bd5ee3965eba6d7218d7371`。复现时在两个独立目录分别解包 `git archive 5cc56d9d` 和候选。前者只在基线上加入了测量夹具。将候选的 `web/tests/desktop_feedback.mjs` 同样放入基线目录，Windows 实测还要同步 `internal/desktop/foreground_native_fixture.ps1` 以保持文字窗口尺寸和绘制一致。分别构建 Web，按上述命令先后测量，不能共用一个 `web/build`。

本轮使用 AHA2-BUILDER-SERVER、Linux amd64、Go 1.27.4、Node 24.21.0、Chromium 159.0.8154.6 无头临时上下文。视口 1440×900 CSS px，DPR 1.5，源为 1920×1080 合成字形页，无物理显示器 DPI。网络为 127.0.0.1，无额外带宽限制。单击从 pointerup 计时，滚轮从 wheel 计时，到首次在 requestAnimationFrame 中从可见图像读到变化的红蓝标记。该时刻不包含显示器扫描输出。独立输入交替执行，每次都等标记变化。分位数用近邻秩，单位 ms。

| 指标 | 基线 | 候选 |
| --- | ---: | ---: |
| 单击 20 次 P50 / P95 | 395.4 / 412.5 | 62.6 / 63.5 |
| 滚轮 20 次 P50 / P95 | 72.8 / 74.0 | 57.6 / 58.0 |
| 40 次输入到发起 HTTP P50 / P95 | 2.1 / 301.2 | 1.0 / 1.2 |
| 服务端合成和编码 n，P50 / P95 | 266，18 / 20 | 138，26 / 29 |
| 面板解码 n，P50 / P95 | 180，6.9 / 7.9 | 138，10 / 11.4 |
| 静止分辨率 | 1280×720 | 1920×1080 |
| 静止字形 RGB 平均绝对误差（0–255，越低越好） | 20.72 | 2.14 |
| 静止 4 秒的 WS 二进制负载 MB/s | 2.709 | 0.146 |

字形误差按浏览器把静止 JPEG 恢复到源尺寸后，顶部 1920×360 区域与已知字形逐通道比较。它反映这个测试页的细节保留，不能推断 Windows 字体渲染或 GDI+ 色度采样。采集和解码分位数覆盖整轮已发送帧和实际进入解码的帧，包含静止及连续滚动。合成提供方每次都编码，不测原生提前跳过编码的收益。没有单独测网络传输耗时。

每段活动连续发 50 次滚轮，每次调用返回后等 80 ms。第二段人为推迟浏览器处理 HTTP 回执 110 ms，视频不加延迟。显示 FPS 按每个绘制周期可见的新图像计数，同时统计不同标记的出现频率。流量按十进制 MB 计，含帧元数据，不含 HTTP、ACK 或传输层开销。写请求数是该时间窗口内启动的请求，滚轮可合并，不等于执行成功的物理事件数。

| 回执 | 版本 | 实测秒数 | 显示 FPS | 标记变化/秒 | MB/s | 写请求 |
| --- | --- | ---: | ---: | ---: | ---: | ---: |
| 正常 | 基线 | 5.00 | 9.80 | 9.80 | 2.781 | 50 |
| 正常 | 候选 | 5.04 | 9.93 | 9.93 | 3.986 | 50 |
| +110 ms | 基线 | 5.03 | 4.97 | 4.77 | 2.758 | 25 |
| +110 ms | 候选 | 5.05 | 8.72 | 8.72 | 3.508 | 45 |

另测过相同序列的 1600×900、80、80 ms 起步档，单次滚轮 P50 / P95 为 91.8 / 92.6 ms，活动 4.84 MB/s。只把检查周期放到 100 ms 后为 58.5 / 76.3 ms，活动 4.83 MB/s。最终采用 1440×810、76、100 ms，减少连续操作时的大帧开销，静止再补 1080p。正常活动流量仍比基线高约 43%，静止低约 95%。正常滚动接近 10 FPS，延迟回执下未达 10 FPS。未验证实际局域网 ≤150 ms、Windows 原生性能或真实输入。

Linux 验证在任务专属目录 `/srv/build/users/kaikai/tmp-for-build/task-1281.uVZzTh7r` 中放置构建副本和临时文件，TMPDIR 与 GOTMPDIR 均指向该处。运行前设置 GOMAXPROCS=8。以下命令及上面的合成回环、Web 构建、74 项相关单测、3 套 Chromium 回归、两个 Windows 测试程序交叉编译均退出 0。常规 HTTP 测试中的可选回环测试另行显式开启。未运行完整仓库测试、Windows 二进制或部署流程。

```sh
go test -count=1 -p 8 -parallel 8 ./internal/desktop
go test -count=1 -p 8 -parallel 8 ./internal/httpapi -run Desktop
go test -count=1 -race -p 8 -parallel 8 ./internal/desktop
go test -count=1 -race -p 8 -parallel 8 ./internal/httpapi -run Desktop
go vet -p 8 ./internal/desktop ./internal/httpapi
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go vet -p 8 ./internal/desktop ./internal/httpapi
```

### 1283 复审增量与 1284 离屏复验

增量以 `310ea7a40da4c490439b6eec04fdb597fbec6b2d` 为起点。HTTP 与 WS 配对测量使用 `b4469f8e`，随后 `4fadd083` 单独修改 Windows 嵌入的原生预览源码和离屏测试。Linux 合成提供方不调用这段 C#。

**上一版 HTTP 连续输入（21658b97）。** 收到成功回执后，如果还有待发操作、画面已到更新周期且没有正在进行的取帧，会先给预览一次采集机会。当时下一次写最多为此等 75 ms，后续修订见下方慢采集对照。慢下载可与后续滚轮或移动重叠，仍只保留一次取帧和一次写。手势按下仍中止取帧。发下一项前再次核对当前权限、表面、几何及过期时间，使用事件原有的帧 ID。取帧不会把已排队的输入改投到新帧。

复验使用同一份 `web/tests/desktop_feedback.mjs` 和 `internal/httpapi/desktop_feedback_test.go`。用候选的这两个文件覆盖临时基线副本的同名测试文件，分别构建各自 Web。服务对真实 WS Upgrade 返回 503，确认显示 HTTP 后，聚焦图像并发 32 个滚轮事件，调用后各等 75 ms，回执加 110 ms。浏览器从实际显示的图像读取变色标记。第 32 次事件及之后的变化不计入操作中反馈。另等 600 ms 只核对滚动总距离。DPR 1.5 下，页面实际收到的 CSS 增量合计为 2560。

```sh
AHA_DESKTOP_FEEDBACK=http-fallback go test -p 8 -parallel 8 -count=3 -v ./internal/httpapi -run '^TestDesktopFeedbackLoopback$'
go test -p 8 -parallel 8 -count=1 ./internal/desktop -run 'TestStream(Refinement|Changes)'
```

| 版本 | 操作中取帧 | 写请求 | 引用不同帧数 | 停手前标记变化 | 最终发出滚动总量 |
| --- | ---: | ---: | ---: | ---: | ---: |
| main 基线 | 14 | 5 | 5 | 5，仅前十次事件期间 | 400 |
| 310ea7a4 | 0 | 28 | 1 | 0 | 2560 |
| 修复后，连续三轮 | 19–20 | 19–20 | 18–19 | 每轮 18 | 每轮 2560 |

两版旧代码均未通过新断言，退出 1。修复后三轮退出 0，同时在途写请求峰值为 1。单测另覆盖不支持 WS、慢下载、表面替换、失焦、手势冻结、拒绝和撤销。静止判定测试用虚拟时钟每隔 600 ms 给一张不同的图，旧版后四张均误升档，修复后五张均为 1440×810、76。重复采样后才补高清，恢复变化后回到活动档。

**同机 WS 重测。** 环境、输入序列和分位数口径同上。测量脚本在同一个绘制周期确认可见图像已就绪且来源一致，读取该帧自然宽高，并同步复制字形区域到独立画布，不再等待持续换源的图像解码。临时注入测试在对活动图像调用 decode 时更换来源，旧脚本出现 EncodingError，修复后通过。下表为两边使用相同脚本的常规运行，不含故障注入。

| 指标 | main 基线 | 修复候选 |
| --- | ---: | ---: |
| 20 次单击 P50 / P95（ms） | 394.2 / 396.1 | 61.8 / 68.3 |
| 20 次滚轮 P50 / P95（ms） | 73.4 / 90.5 | 57.7 / 64.2 |
| 40 次发起请求等待 P50 / P95（ms） | 1.6 / 301.5 | 1.2 / 1.6 |
| 合成和编码 n，P50 / P95（ms） | 265，19 / 25 | 138，26 / 32 |
| 面板解码 n，P50 / P95（ms） | 180，7.5 / 9.2 | 138，9.9 / 11.5 |
| 静止分辨率，字形平均绝对误差 | 1280×720，20.72 | 1920×1080，2.14 |
| 静止 MB/s | 2.708 | 0.146 |
| 正常滚动显示 FPS，MB/s | 9.71，2.700 | 9.73，3.904 |
| 回执加 110 ms 显示 FPS，MB/s | 4.73，2.678 | 8.75，3.519 |

正常活动流量增加约 45%，静止流量降低约 95%。慢回执下仍未达到 10 FPS。本轮临时目录为 `/srv/build/users/kaikai/tmp-for-build/task-1281-r2.ta1wgUly`，TMPDIR 与 GOTMPDIR 指向同一目录。复跑上列 Go 测试、race、vet、Windows amd64 交叉构建与 vet、Web 构建、75 项相关单测和 3 套 Chromium 回归。未在 Linux 执行 Windows 原生代码。

**只复验改动的 Windows 缩放路径。** 1284 回传的旧版离屏数据为 1920×1080 内存字形图、每档 20 次。1280×720、65 总耗时 P50 / P95 为 137 / 150 ms，1440×810、76 为 159 / 171 ms，原尺寸、85 为 52 / 62 ms。原尺寸绕过重采样，三组的目标像素数与 JPEG 质量也不同，不能直接相减当成缩放成本。旧活动档单项已超过 100 ms 检查周期。

1284 随后在独立 Win32 桌面用 Go overlay 给 `310ea7a4` 的离屏测试副本分段计时，保留原插值和解码断言。每档预热一次后取 20 次，退出 0。下表为旧代码的另一轮实测，各列独立计算 P50 / P95（ms），不能相加。

| 旧版档位 | 总耗时 | 缩放含分配 | JPEG Save |
| --- | ---: | ---: | ---: |
| 1280×720、65 | 132.06 / 148.25 | 116.15 / 122.43 | 13.06 / 29.20 |
| 1440×810、76 | 154.02 / 163.90 | 133.35 / 136.12 | 17.96 / 29.89 |
| 1920×1080、85 | 53.59 / 60.62 | 无缩放 | 49.54 / 57.98 |

1440×810 时，HighQualityBilinear 的 DrawImage 单项为 131.24 / 133.96 ms，Base64 为 1.10 / 1.19 ms，JPEG 为 226837 字节。缩放是这个离屏场景的主要耗时。未读屏，未测试实际窗口或输入。

新路径仅在质量低于 80 且两轴各保留至少三分之二像素时改用双线性插值。更大幅度缩小和高清档继续预滤波。等尺寸直接编码，原始身份检查、输出上限、分辨率和 JPEG 质量均不变。较少预滤波可能让细线锯齿增多或 JPEG 变大。

在独立 Windows 测试环境中，仅需新编译的 `desktop.test.exe` 和上文离屏环境。以下命令不读屏、不操作窗口或键鼠，也不重复未改的 1920×1080 原尺寸档。

```powershell
$env:AHA_DESKTOP_FEEDBACK = 'offscreen'
.\desktop.test.exe -test.v -test.run '^TestNativePreviewScaleComparison$'
```

同一张内存图分别在 1280×720、65 和 1440×810、76 比较两种滤波，交替先后顺序，各预热一次再计 20 次。每行给出缩放含分配、JPEG 保存、Base64 与资源释放、总耗时的 P50 / P95（ms），另给出 JPEG 字节数和字形误差。误差为还原到原尺寸后左上角 240×96 区域的 RGB 平均绝对误差，只在这组 Windows 图内比较。脚本比对分段编码和生产函数输出，检查尺寸、标记和滤波选择。总耗时不含抓图、哈希、管道、网络或浏览器绘制。新路径的 Windows 耗时、字形和流量取舍需看该项实测。

### HTTP 回退的慢采集与慢响应对照（1283 再复审）

本轮只改 Web 调度和隔离测量夹具。基线为 `21658b975de4812938bf9cac7ae37551bc4b0dfa`，新夹具为 `5f06192e`，调度修复为 `2cd5946a`。对照时使用同一份新夹具和两份各自构建的 Web。工作目录外的本轮临时目录为 `/srv/build/users/kaikai/tmp-for-build/task-1281-r3.Hxdjd7o6`，TMPDIR 与 GOTMPDIR 均指向它。

**76f44d60 的调度。** 服务端继续丢弃跨越动作的采集。HTTP 预览最初给取帧 75 ms 的优先时间，收到 `desktop_frame_superseded` 才增加。取旧值的 1.5 倍和本次失败取帧实际耗时的 1.25 倍中较大的值，最多 200 ms。成功取帧耗时低于当前值一半时，下调四分之一，最低回到 75 ms。单纯下载较慢不会触发增加。恢复阶段，即使滚轮或移动回执抵达时队列恰好为空，也给到期的采集留出机会。

取帧提前结束时立即释放写操作。队首事件还要留出 50 ms，不能延长原有 400 ms 有效期。优先时间用完后写操作可继续，网络读仍最多一个，挂起超过 10 秒会取消。停止不等优先时间结束。测试覆盖了取帧停滞期间继续写、停止立即取消、迟到的回执及帧不能重新启用画面。

**测量。** Linux、Chromium 159.0.8154.6、临时上下文和合成 JPEG，视口 1440×900，DPR 1.5。保留前述 WS 握手 503、动作回执延迟 110 ms、32 次滚轮和 75 ms 事件间隔。慢采集只在 `ObservePreview` 内合成之前加 100 ms。慢响应只在采集已完成、成功 HTTP 响应即将写出时加 100 ms。

夹具将实际执行的动作编号画成八格二进制图案，第二行逐位取反。浏览器在同一绘制周期从就绪的可见图像逐格读取中心像素，检查反码、红蓝奇偶和序号单调性。相同序号不重复计数。至少两次更新，其中一次必须在第 17 至 31 个输入事件之间。只统计操作窗口中启动的取帧，另等 600 ms 确认这些请求最终是 200 还是 409，并核对净位移。第 32 次事件及以后的显示不计入反馈。末次反馈时间从第一次滚轮事件算起，不是单次输入延迟。

| 场景 | 版本 | 取帧 200 / 409 | 写请求 / 不同帧 ID | 停手前显示的动作序号 | 末次反馈（第几次输入后，ms） |
| --- | --- | ---: | ---: | --- | --- |
| 常规 | 旧版 | 20 / 0 | 21 / 20 | 1 至 20 | 31，3136 |
| 常规 | 修复后三轮 | 20 / 0 | 20–21 / 19–20 | 1 至 19 | 31，3079–3087 |
| 慢采集 | 旧版 | 0 / 17 | 17 / 1 | 无 | 无 |
| 慢采集 | 修复后三轮 | 12 / 1 | 13 / 11 | 2 至 12 | 30，2973–3006 |
| 慢响应 | 旧版 | 11 / 0 | 21 / 11 | 1、3、5、7、9、11、13、15、17、19 | 30，2988 |
| 慢响应 | 修复后三轮 | 11 / 0 | 21 / 11 | 1、3、5、7、9、11、13、15、17、19 | 30，2970–2971 |

各场景每轮输入和发送净位移都是 2560，写并发峰值都是 1。慢响应中旧奇偶标记只变化一次，新夹具辨认出 10 次有效更新。慢采集仍有第一次冲突，后续会合并更多滚轮输入。持续超过优先时间上限的采集仍可能失效，不保证任意慢速下都能连续出图。

旧版慢采集与旧奇偶断言下的慢响应均复现失败，退出 1。换成序号夹具后旧版慢响应通过、慢采集仍失败。新调度三轮共九组均退出 0。原 WS 合成回环单击和滚轮各 20 次，P50 / P95 分别为 62.7 / 63.6 ms 和 57.0 / 57.5 ms。常规显示 9.93 FPS、3.984 MB/s，回执加 110 ms 显示 8.67 FPS、3.561 MB/s。静止画面 1920×1080，字形平均绝对误差 2.14，0.146 MB/s。本轮没有读屏、运行 Windows 输入或测局域网。

```sh
npm --prefix web run build
node --test --test-concurrency=8 web/tests/*desktop*.test.mjs
node --test --test-concurrency=8 web/tests/desktop*.browser.mjs
AHA_DESKTOP_FEEDBACK=http-fallback go test -p 8 -parallel 8 -count=3 -v ./internal/httpapi -run '^TestDesktopFeedbackLoopback$'
AHA_DESKTOP_FEEDBACK=synthetic go test -p 8 -parallel 8 -count=1 -v ./internal/httpapi -run '^TestDesktopFeedbackLoopback$'
go test -count=1 -p 8 -parallel 8 ./internal/desktop
go test -count=1 -p 8 -parallel 8 ./internal/httpapi -run Desktop
go test -count=1 -race -p 8 -parallel 8 ./internal/desktop
go test -count=1 -race -p 8 -parallel 8 ./internal/httpapi -run Desktop
go vet -p 8 ./internal/desktop ./internal/httpapi
```

上述命令均退出 0，Web 为 76 项单测和 3 套 Chromium 回归。另在基线构建上运行新增的 `HTTP capture learns` 单测，旧调度因未给下一次慢采集留出足够时间而退出 1。Windows 离屏滤波未改动，本轮未重跑。

### 回执后的按键与更慢的采集（1283 复审）

以 `76f44d604bedd22d1fd4d8e930430a9e6a509f0f` 为旧版，`a3699a72` 为修订代码。两边用相同的 `internal/httpapi/desktop_feedback_test.go` 和 `web/tests/desktop_feedback.mjs`，分别构建对应 Web。仍是 Linux 上的 Chromium 159 临时上下文、本机回环、自建账号、合成 JPEG，没有读屏或发送系统键鼠。

**按键。** 写请求得到明确回复就释放写状态。预览单独控制滚轮和移动的等待。当前没有在途写、没有排队的指针输入时，合法按键可以立即中止该次预览并发送。按键不能越过真实在途写或更早的输入，不会进入重试队列。过期、断开、失焦、切换和停止仍会阻止旧输入投递。

`recovery-key` 在 WS 握手返回 503 后聚焦共享图像，给采集增加 100 ms，给写回执增加 110 ms。先发两个独立滚轮，确认一次跨动作的 409、两次写均 200、在途写为零、恢复 GET 已开始且未完成，再向同一焦点按 ArrowLeft。判断按键是否实际执行使用模拟提供方的操作顺序和可见图像中的序号。单测另覆盖真实写尚未完成、迟到 GET、挂起取帧与立即停止、重连不重放不确定按键。

**滚动。** 常规优先时间仍为 75 ms，发生跨动作冲突后根据失败读耗时调节。只有失败读本身超过 200 ms，且处于连续滚动或移动时，才允许一次优先时间延长至最多 300 ms。较慢的下载成功返回不会触发延长。画面年龄不足 800 ms 时，长采集还要等到画面达到对应的更新间隔，并给队首输入留出 100 ms 余量。按估计成本无法在余量前完成取帧时先发输入。超过 800 ms 仍未更新时给预览一次有上限的机会，仍为最早的待发输入留出 50 ms。未改变 400 ms 输入有效期、4 个待发项上限或服务端跨动作丢帧检查。更慢的采集仍可能反复失效。

每个滚动场景注入 32 次，使用上节的间隔、回执延迟和同帧序号解码。表中“旧”是复现轮，1 至 3 是新代码的三次独立运行。采集和响应的数字分别表示在合成前或成功响应写出前加的毫秒数。取帧结果按操作窗口内启动的 GET 统计，末次反馈列为可见序号最后改变时已收到的输入次数，排除第 32 次及之后的更新。

- 每行均核对浏览器页面和面板分别收到 32 次、净增量各 2560。停手列按写请求数、已发净增量、尚未收到回执的写请求数排列。另等 600 ms 后，表中每行最终发送和提供方执行的净位移各为 2560，过期或丢弃的净增量为 0，在途写为 0，写峰值为 1。执行列为最终合并后的请求及执行次数。
- 同向滚动使用累计位移逐个匹配事件与承载它的写请求。等待列为事件到发出该请求的 P50、P95 和最大值，单位 ms。不能据此推断原生执行或画面绘制耗时。面板实收不足、仍在途、最终未发和服务端未执行分别记录，任一原有断言不满足都会失败。

| 场景 | 轮次 | 帧 200/409 | 停手前可见序号 | 末次反馈 | 停手时写/位移/在途 | 执行 | 等待 P50/P95/最大 |
| --- | --- | ---: | --- | ---: | ---: | ---: | ---: |
| 常规 | 旧 | 20/0 | 1–19 | 31 | 21/2560/1 | 21 | 65/167/173 |
| 常规 | 1 | 20/0 | 1–19 | 30 | 21/2560/1 | 21 | 71/152/155 |
| 常规 | 2 | 20/0 | 1–20 | 31 | 21/2480/1 | 22 | 70/136/151 |
| 常规 | 3 | 20/0 | 1–20 | 31 | 21/2480/1 | 22 | 74/129/155 |
| 响应 100 | 旧 | 11/0 | 1、3、5、7、9、11、13、15、17、19 | 30 | 21/2480/0 | 22 | 39/141/203 |
| 响应 100 | 1 | 11/0 | 1、3、5、7、9、11、13、15、17、19 | 30 | 21/2480/0 | 22 | 39/200/205 |
| 响应 100 | 2 | 11/0 | 1、3、5、7、9、11、13、15、17、19 | 30 | 21/2480/0 | 22 | 94/201/204 |
| 响应 100 | 3 | 11/0 | 1、3、5、7、9、11、13、15、17、19 | 30 | 21/2480/0 | 22 | 33/197/202 |
| 采集 100 | 旧 | 12/1 | 2–12 | 31 | 13/2400/0 | 14 | 121/244/252 |
| 采集 100 | 1 | 10/1 | 2、3、4、5、6、7、9、11、13 | 28 | 16/2560/1 | 16 | 98/242/256 |
| 采集 100 | 2 | 10/1 | 2、3、4、5、6、8、10、12、14 | 29 | 16/2400/0 | 17 | 98/245/254 |
| 采集 100 | 3 | 12/1 | 2–12 | 31 | 13/2400/0 | 14 | 128/253/254 |
| 采集 175 | 旧 | 6/1 | 3、4、6、8、11、14 | 29 | 17/2480/1 | 18 | 88/270/288 |
| 采集 175 | 1 | 6/1 | 3、6、9、12、15 | 29 | 18/2480/0 | 19 | 85/285/296 |
| 采集 175 | 2 | 5/1 | 3、6、9、12、16 | 30 | 19/2560/1 | 19 | 87/271/290 |
| 采集 175 | 3 | 5/1 | 3、6、9、12、16 | 30 | 19/2560/1 | 19 | 82/264/289 |
| 采集 195 | 旧 | 0/10 | 无 | 无 | 12/2560/1 | 12 | 126/288/304 |
| 采集 195 | 1 | 4/1 | 3、7、12、18 | 31 | 20/2560/1 | 20 | 82/246/252 |
| 采集 195 | 2 | 4/1 | 3、8、12、18 | 31 | 20/2560/1 | 20 | 87/251/259 |
| 采集 195 | 3 | 4/1 | 3、8、12、18 | 31 | 20/2560/1 | 20 | 86/251/258 |
| 采集 220 | 旧 | 0/10 | 无 | 无 | 12/2560/1 | 12 | 125/288/303 |
| 采集 220 | 1 | 4/1 | 3、7、10、15 | 28 | 19/2560/1 | 19 | 91/272/274 |
| 采集 220 | 2 | 5/1 | 3、7、10、14 | 27 | 18/2480/0 | 19 | 96/279/279 |
| 采集 220 | 3 | 4/1 | 3、6、10、14 | 27 | 19/2560/1 | 19 | 89/275/279 |

旧版在第二笔回执后 25.9 ms 收到可信的 ArrowLeft，面板有焦点，在途写为零，恢复 GET 未完成，但服务端只执行两次滚动。新版三轮在同样条件下于回执后 26.7、26.0、26.0 ms 收到按键，分别用 1.8、1.7、1.4 ms 发出。每轮实收两次滚轮，接收、发送、执行的滚轮增量均为 160。提供方逐次确认 `scroll → scroll → key:LEFT`，三笔均 200，写峰值 1，最终可见序号 3。没有重放。

195 和 220 ms 两档在旧版约 3.21 秒内完全无更新。新版两档每轮都显示了四次变化，仍有一次采集跨动作而失效。220 ms 档最长等待由 303 ms 降到 274–279 ms。175 ms 档旧版显示六次，新版每轮五次，最长等待由 288 ms 变为 289–296 ms。响应单独增加 100 ms 时，每轮仍有十次可见变化、零次 409，但发送等待的 P95 高于旧版这次采样。以上仅为该输入节奏下的观察，不保证其他设备上每次都能取得相同结果。

**复验命令。** 临时目录为 `/srv/build/users/kaikai/tmp-for-build/task-1281-r4.RZnLlKPY`，TMPDIR 和 GOTMPDIR 均指向该目录，GOMAXPROCS=8。使用上文的隔离 Web 环境。旧版 HTTP 用同一夹具跑一次，`recovery-key`、`capture-195`、`capture-220` 失败，退出 1。旧版新增的按键单测也复现失败。以下候选命令均退出 0。

```sh
npm --prefix web run build
node --test --test-concurrency=8 web/tests/*desktop*.test.mjs
node --test --test-concurrency=8 web/tests/desktop*.browser.mjs
AHA_DESKTOP_FEEDBACK=http-fallback go test -p 8 -parallel 8 -count=3 -v ./internal/httpapi -run '^TestDesktopFeedbackLoopback$'
AHA_DESKTOP_FEEDBACK=synthetic go test -p 8 -parallel 8 -count=1 -v ./internal/httpapi -run '^TestDesktopFeedbackLoopback$'
go test -count=1 -p 8 -parallel 8 ./internal/desktop
go test -count=1 -p 8 -parallel 8 ./internal/httpapi -run Desktop
go test -count=1 -race -p 8 -parallel 8 ./internal/desktop
go test -count=1 -race -p 8 -parallel 8 ./internal/httpapi -run Desktop
go vet -p 8 ./internal/desktop ./internal/httpapi
```

Web 单测 78 项、浏览器回归 3 套，HTTP 七个场景各三轮。WS 合成回环单击和滚轮各 20 次，P50/P95 分别为 62.3/63.4 ms、57.5/58.4 ms，正常 9.99 FPS，回执延迟 110 ms 时 8.75 FPS。Windows 复验可用对应版本的临时 Profile 和本地浏览器，设置 `$env:AHA_DESKTOP_FEEDBACK='http-fallback'` 后运行上面的 HTTP 测试。该模式只用合成提供方。没有连接真实桌面，未测实际局域网或系统输入。

### Windows 反例复查与持续反馈（基线 e3193185）

1283 已审完 `e319318565300b9078ac203a88f3b97a90ce811b`。本次在该提交的独立副本中先做对照。修订代码为 `b15660b346764e1a16bebf4918a75853793f5376`，包含 `f57063d4` 的 HTTP 改动。下列复验均为合成回环。

**Windows 首败单列。** 1284 在 Edge 160 上首次单跑采集加 100 ms，页面收到 32 次、合计 2560，图像收到 28 次、合计 2240。没有发出或执行任何写，取帧为 9 次成功、0 次冲突。2240 是实收与已发的差额，不能据此断言输入曾经入队并过期。随后四次该场景通过。七场景三轮通过 16/21。加 195 ms 的成功帧/409 为 2/5、0/8、0/8，加 220 ms 为 0/9、0/10、0/10。五次冻结中，输入和执行均为 2560。

**焦点。** 图像上的事件计数发生在业务处理之前。诊断场景 `retry-focus` 只聚焦一次，等待下一次 WS 重试被拒后滚动。旧版在 Linux 稳定复现相同类型的故障。一次诊断中，聚焦后 829 ms 图像因升级失败被隐藏而失焦。三次未命中图像的事件分散在两次重试附近。图像隐藏时边界为零。重新显示后，落点 (720,466) 位于图像 (44,86,1353,761) 内，权限、坐标与指针资格均通过，但焦点未回到图像，默认滚动没有被阻止。页面收到 32 次、图像 29 次，写入 0。Windows 首败缺少当时的逐事件记录，仍不能断言两者同因。

修订后，尚未建立视频流的连接失败时保留仍符合控制条件的 HTTP 图像和原始有效期，不主动抢回焦点。握手返回明确拒绝、授权过期、目标变化、已建立视频流断开时仍清理相应凭据。用户主动失焦仍不能发送滚轮。

**长采集。** 旧版从 HTTP 回执到达才开始争取采集时间。合成加 320 ms 时，某次完整采集耗时 343 ms，客户端开始时队首剩余 370 ms，等待预算为 300 ms。以服务端进入合成函数为零点，第 299 ms 已执行下一次滚轮，采集跨动作而被废弃。修订后，在已确认跨动作冲突、等待已到 300 ms 上限、画面至少 300 ms 未更新时，滚轮或移动可在发出写请求约 16 ms 后提前取一次 HTTP 预览。仍只有一读一写。另一次诊断以服务端第 4 次动作生效为零点，第 17 ms 开始采集，第 110 ms 客户端记录队首剩余 338 ms、预算 288 ms，第 361 ms 采集完成，第 378 ms 执行下一次动作。利用了回执在途时间，没有延长 400 ms 输入有效期。

提前返回的图像须同时符合原有权限、会话、修订、窗口与几何校验。仅 Owner 分视图 HTTP 预览有 `after_action_id`，空串表示支持但无对应动作。Manager 只填写同一视图、同一输入代次中已成功完成的动作 ID。客户端要求该值和引发提前读取的动作、当前最新动作完全匹配。旧服务端缺少此字段时沿用普通读取。这个字段不授权输入。仍以实际写回执决定是否发下一项，不确定的写不重试。

**Linux 对照。** Chromium 159.0.8154.6、1440×900、DPR 1.5、临时 Profile，32 次滚轮、回执加 110 ms。每列按旧版一次和修订版三轮的顺序排列。成功/409 按操作期间启动的 GET 统计。可见更新仅计第 32 次滚轮前从图像解出的前进序号，末次为其对应的输入序数。最长等待从面板收到滚轮算到承载该位移的写发出，单位 ms。

| 场景 | 取帧成功/409 | 可见更新数 | 末次反馈 | 最长输入等待 |
| --- | --- | --- | --- | --- |
| normal | 20/0，19/0，19/0，19/0 | 19，19，19，19 | 31，31，31，31 | 169，175，171，168 |
| slow-capture | 10/1，12/1，12/1，12/1 | 10，11，11，11 | 31，30，31，30 | 246，253，255，250 |
| slow-response | 11/0，11/0，11/0，11/0 | 10，10，10，10 | 30，30，30，30 | 204，202，203，203 |
| capture-175 | 6/1，6/2，6/1，5/1 | 5，5，6，5 | 29，28，29，30 | 293，250，289，292 |
| capture-195 | 4/1，4/1，5/1，4/1 | 4，3，4，4 | 30，23，27，31 | 255，251，284，253 |
| capture-220 | 4/1，5/1，5/1，5/1 | 4，5，5，5 | 29，31，31，31 | 275，235，288，291 |
| retry-focus | 12/0，13/0，13/0，13/1 | 0，12，12，12 | 无，31，31，31 | 无，223，226，240 |
| capture-250 | 4/2，5/1，5/1，5/1 | 4，4，4，4 | 30，26，26，26 | 304，302，302，302 |
| capture-270 | 3/3，4/2，4/2，4/2 | 2，4，4，4 | 23，31，30，30 | 317，304，302，303 |
| capture-320 | 0/8，4/1，4/2，3/3 | 0，4，3，3 | 无，30，27，31 | 352，341，306，307 |

每个修订版滚动样本页面和图像各收到 32 次、净增量各 2560，最终发送和模拟提供方执行的净位移均为 2560，未发差额和收尾在途均为 0，写并发峰值为 1。恢复 GET 在途时单独按左方向键，仍须由提供方断言 `scroll → scroll → key:LEFT`，三次 200、写峰值 1、画面序号 3。旧版加 270 ms 的独立对照仅见两次更新，另一次开启诊断后为 0 成功、9 次 409。不能把某一次的结果当成固定阈值。

另一次单独开启时序诊断时，合成提供方的完整耗时如下。包含人工延迟、绘图和编码，不含 HTTP 回程。相同几何下也会随自动档调整而变化。400 ms 档只在两边各自的临时副本增加该压力点，保留所有原断言。

| 采集内附加延迟 | 旧版采集耗时 ms | 修订版采集耗时 ms | 修订版最长输入等待 ms | 修订版可见序号 |
| --- | --- | --- | ---: | --- |
| 250 ms | 254–272 | 254–274 | 302 | 4、8、12、15 |
| 270 ms | 292–305 | 274–293 | 304 | 4、8、13、17 |
| 320 ms | 341–345 | 324–344 | 329 | 4、8、12、16 |
| 400 ms | 423–427 | 423–427 | 353 | 无 |

400 ms 档新旧均为 0 成功、6 次 409，退出 1。修订版仍完整执行 2560，但采集跨过下一次输入，不能报告为偶尔丢帧。此处保留输入时限和旧帧保护。

**WS 实际绘制。** 1284 在 Windows Edge 160 上测得旧版正常回执首轮 0.50 FPS，原样补跑为 3.52 FPS，额外 110 ms 回执两轮为 3.94 和 3.54 FPS。增补观测的四段分别接收 21、21、18、23 帧，各段接收、解码、加载、绘制、ACK 相等。实际文字变化与新图数一致，红蓝同色会漏计，但收帧间隔仍曾达到 1213 ms。首轮极值未重现，不能断言其原因，也不能推断慢回执会提升帧率。

Linux 额外诊断中，WS 合成采集加 100 ms 后，旧版两个滚动段分别有 34 次采集完整落在测量窗口内，耗时 110–114 ms，每次都跨了动作。两段 0 FPS，旧脚本仍退出 0。新版在连续两次滚轮或移动回执仍对应同一张已显示至少 200 ms 的图像时，给 WS 一次最多 300 ms 的机会。收到新帧立即释放，仍受队首剩余有效期约束。键盘不排队，失焦、断开或停止会清空待发项。

标准 `synthetic` 保留原有 JPEG 画面，并检查实际像素在最后一次输入前及后半段仍更新。新设 `ws-slow` 在合成采集加 100 ms，使用序号和反码识别同色变化，核对写并发、事件数、最长等待和服务端位移。两种模式的图像内容有差异，不直接横比带宽。

| Linux WS 合成场景 | 常规回执 FPS | 回执加 110 ms FPS | 停手前更新次数 |
| --- | ---: | ---: | --- |
| 旧版标准 | 9.83 | 8.72 | 49 / 43 |
| 修订版标准 | 9.89 | 8.70 | 49 / 43 |
| 旧版慢采集 | 0 | 0 | 两段均无更新，带序号的新断言首段即失败 |
| 修订版慢采集 | 2.17 | 3.39 | 11 / 17，末次均在第 47 次事件后 |

修订版慢 WS 两段各收 50 个事件、执行位移各 4000，写峰值 1，最长等待分别 158、190 ms。点击与滚轮各 20 次，P50/P95 为 244.3/260.2、223.6/223.9 ms。标准 WS 为 61.9/69.5、57.6/66.4 ms。慢档恢复了反馈，仍达不到 10 FPS 和 150 ms 目标。Windows 新版数据及真实系统输入、局域网性能均待实测。

**复验。** Linux 在 `/srv/build/users/kaikai/tmp-for-build/task-1281.pcixws` 的独立副本构建 Web，TMPDIR 和 GOTMPDIR 同指此目录，GOMAXPROCS=8。基线按相同命令运行一次。要在旧产品上复现新增场景，给其独立副本仅同步候选的 `desktop_feedback_test.go` 和 `desktop_feedback.mjs`，仍用旧版 Web 和 Manager。失败样本和额外压力探测单列，以下最终候选命令均退出 0。

```sh
npm --prefix web run build
node --test --test-concurrency=8 web/tests/*desktop*.test.mjs
node --test --test-concurrency=8 web/tests/desktop*.browser.mjs
go test -count=1 -p 8 -parallel 8 ./internal/desktop
go test -count=1 -p 8 -parallel 8 ./internal/httpapi -run Desktop
go test -count=1 -race -p 8 -parallel 8 ./internal/desktop
go test -count=1 -race -p 8 -parallel 8 ./internal/httpapi -run Desktop
go vet -p 8 ./internal/desktop ./internal/httpapi
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go vet -p 8 ./internal/desktop ./internal/httpapi
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go test -p 8 -parallel 8 -c -o "$TMPDIR/desktop.test.exe" ./internal/desktop
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go test -p 8 -parallel 8 -c -o "$TMPDIR/httpapi.test.exe" ./internal/httpapi
AHA_DESKTOP_FEEDBACK=http-fallback go test -p 8 -parallel 8 -count=3 -v ./internal/httpapi -run '^TestDesktopFeedbackLoopback$'
AHA_DESKTOP_FEEDBACK=http-boundary go test -p 8 -parallel 8 -count=3 -v ./internal/httpapi -run '^TestDesktopFeedbackLoopback$'
AHA_DESKTOP_FEEDBACK=synthetic go test -p 8 -parallel 8 -count=1 -v ./internal/httpapi -run '^TestDesktopFeedbackLoopback$'
AHA_DESKTOP_FEEDBACK=ws-slow go test -p 8 -parallel 8 -count=1 -v ./internal/httpapi -run '^TestDesktopFeedbackLoopback$'
```

1284 在隔离 Windows 复验时，请同时更新 Web、测试脚本和 Go 测试程序，在 `internal/httpapi` 下依次切换上述四个模式。先不加诊断运行。定位首败时，仅对合成回环临时开启以下记录。追踪会给测试页面装入只读探针，输出相对事件顺序、时刻、坐标和边界、图像命中和焦点、输入资格、默认行为、连接状态、等待预算与剩余时间，以及模拟端动作序号和采集起止。不要打印浏览器请求头、正文、图像或凭据。诊断运行可能影响时序，应与原样运行分报。

```powershell
$env:AHA_DESKTOP_TRACE = '1'
$env:AHA_DESKTOP_FEEDBACK = 'http-fallback'
.\httpapi.test.exe -test.v -test.run '^TestDesktopFeedbackLoopback$/^slow-capture$' -test.count=1 -test.parallel=8
$env:AHA_DESKTOP_FEEDBACK = 'http-boundary'
.\httpapi.test.exe -test.v -test.run '^TestDesktopFeedbackLoopback$/^(retry-focus|capture-320)$' -test.count=1 -test.parallel=8
Remove-Item Env:AHA_DESKTOP_TRACE
```

### 第二次握手 503 与 HTTP 输入交错（基线 8f198a79）

复验使用 `8f198a79c2a21fde25be3705bc165c1962bf5ee1` 和 `95eab0b150743a19305e2193b9d0b67698b4c011` 各自的 Web 构建，共用修订版的 `internal/httpapi/desktop_feedback_test.go` 和 `web/tests/desktop_feedback.mjs`。Linux 隔离 Chromium、1440×900、DPR 1.5、回环合成画面。首次 503 建立 HTTP 回退，服务端收到第二次真实 Upgrade 后暂缓返回。夹具在指定输入阶段放行 503。滚轮和方向键的在途场景先确认首笔写已返回 200，再让浏览器暂缓交给面板，原有 110 ms 回执延迟仍保留。每轮只聚焦图像一次。

| 场景 | 旧版 | 候选每轮的服务端执行结果 |
| --- | --- | --- |
| 按下后、抬起前返回 503 | 图像仍有焦点，点击 0 次 | 点击 1 次，按下与抬起边界相同 |
| 点击回执后返回 503 | 点击 1 次 | 点击 1 次 |
| 两次滚轮已到达，第一笔写仍在途时返回 503 | 仅执行 80/160 | 两次滚轮，合计 160/160 |
| 两笔滚轮回执后返回 503 | 合计 160/160 | 两次滚轮，合计 160/160 |
| 左方向键回执前返回 503，再滚动 | 图像隐藏并失焦，仅执行按键 | 左方向键一次，随后滚动 80 一次 |
| 左方向键回执后返回 503，再滚动 | 按键及滚动均执行 | 左方向键一次，随后滚动 80 一次 |
| 左方向键在途时主动移焦到文字框，再返回 503 | 文字框也丢焦点 | 只执行按键，文字框保持焦点，滚动 0 |

旧版 4 项失败，退出 1。候选七项各三轮通过，写并发峰值均为 1。模拟端检查动作顺序和净位移，浏览器检查焦点、可见性、控件状态、原帧凭据和最终画面序号。按键在途时图像保持可见，输入控件仍禁用，回执后才恢复。

失败的升级原本会清除 HTTP 手势及待发输入。仅修正这处清理后，滚轮恢复，点击仍失败。临时追踪确认错误提示把图像高度从 761 改为 721 CSS px，触发了真实的布局保护。现有 HTTP 画面仍有效时改用传输状态显示重试失败，避免改变画面布局。判断能否保留画面时，单独考虑动作正在等待回执的情况。保留画面不会取得额外操作权限。实际尺寸或目标变化、失焦、到期、撤销、已建立视频流断开仍清理对应输入。未确认的写不会重发。

用原有的隔离测试环境和本次构建的 Web、脚本、Go 测试程序复验。新模式只在测试回环服务中增加同步握手的入口。

```sh
AHA_DESKTOP_FEEDBACK=http-upgrade go test -p 8 -parallel 8 -count=3 -v ./internal/httpapi -run '^TestDesktopFeedbackLoopback$'
AHA_DESKTOP_FEEDBACK=http-upgrade go test -race -p 8 -parallel 8 -count=1 ./internal/httpapi -run '^TestDesktopFeedbackLoopback$'
```

Windows 合成回环在 `internal/httpapi` 目录运行，不需要系统输入或真实窗口。

```powershell
$env:AHA_DESKTOP_FEEDBACK = 'http-upgrade'
.\httpapi.test.exe -test.v -test.run '^TestDesktopFeedbackLoopback$' -test.count=3 -test.parallel=8
```

本轮的 TMPDIR 和 GOTMPDIR 均为 `/srv/build/users/kaikai/tmp-for-build/task-1281.1u6xru`。Web 构建、83 项单测及 3 套 Chromium 回归通过。沿用原 `http-fallback` 和 `http-boundary` 各三轮，全部通过，恢复按键仍为两次滚动加一次左方向键。标准 WS 正常和慢回执显示 9.99 / 8.70 FPS。合成采集加 100 ms 的 WS 为 2.38 / 3.38 FPS，停手前 12 / 17 次可见更新，仍低于流畅目标。未改动采集与调度，未复测原有 400 ms 压力点。Windows 新版合成回环、真实桌面及局域网效果尚未验证。

### 按住期间图像等尺寸平移与慢采集诊断（基线 67167b65）

Linux 隔离 Chromium 159.0.8154.6，1440×900，DPR 1.5，合成 1920×1080。用同一版回环夹具分别加载三个提交的 Web 构建。沿用上节的 `http-upgrade`，第二次 503 在抬起前返回，或暂缓到操作完成后。按下与抬起均在 (720.5, 466.5)。扩大视口到 1600×900 时，图像从 (44.0625, 86) 移到 (124.0625, 86)，宽高仍为 1352.875×761 CSS px。原指针位置映射到的远端横坐标从 960 变成 846.46。

| 场景 | 8f198a79 | 67167b65 | 9652a3d0 修订后 |
| --- | --- | --- | --- |
| 平移，抬起前收到 503 | 取消原按压 | 误发 drag | 取消原按压 |
| 平移，抬起时第二次握手仍未返回 | 误发 drag | 误发 drag | 取消原按压 |
| 改为 1440×760，实际尺寸改变 | 取消原按压 | 取消原按压 | 取消原按压 |
| 稳定布局，按住期间收到 503 | 漏点、漏拖 | 点击或拖动各一次 | 点击或拖动各一次 |

早期版本会在 503 时清除手势，掩盖了平移问题。其缩高且同时收到 503 的对照还发生了提示条布局变化，随后中心点击的纵坐标为 574.78，未通过坐标断言。修订后，单指和鼠标按压、双指轻触右键在抬起时都检查图像矩形的四个值。即使没收到 resize 通知，也会取消映射变化的手势。下一次中心点击必须单独执行一次，模拟提供方核对 (960, 540)，有意拖动终点为 (1440, 540)，容差为一个远端像素。原帧、授权、失焦、撤销、400 ms 输入有效期和写串行规则保持不变。

候选 `d269b658` 的 `http-upgrade` 共 12 项，各三轮均通过。原 `http-fallback` 7/7，`http-boundary` 4/4。未开启诊断时，额外采集 250、270、320 ms 的停手前序号分别为 4/8/13/16、4/8/12/16、4/10，最长输入等待为 302、320、356 ms。标准 WS 在回执额外 0/110 ms 两段显示 9.58/8.69 FPS，慢 WS 为 2.25/3.39 FPS。慢档各 50 个事件、执行 4000、写峰值 1，停手前有 12/17 次序号变化。慢档未达到 10–15 FPS。

#### 识别成功响应晚到与采集跨写

旧诊断脚本在 `waitForPreview` 内访问另一个函数的局部变量 `remaining`，可能中断输入。新脚本用当前队首的原截止时刻计算剩余时间，同时检查插入位置及页面异常。只在隔离的合成回环中开启，先跑原样，再单独跑追踪。

```sh
AHA_DESKTOP_TRACE=1 AHA_DESKTOP_FEEDBACK=http-boundary go test -p 8 -parallel 8 -v -count=1 ./internal/httpapi -run '^TestDesktopFeedbackLoopback$/^capture-(250|270|320)$'
```

Windows 在上节同版程序、Web 和测试脚本所在的隔离环境执行。

```powershell
$env:AHA_DESKTOP_FEEDBACK = 'http-boundary'
$env:AHA_DESKTOP_TRACE = '1'
try {
  .\httpapi.test.exe -test.v -test.run '^TestDesktopFeedbackLoopback$/^capture-(250|270|320)$' -test.count=1 -test.parallel=8
} finally {
  Remove-Item Env:AHA_DESKTOP_TRACE
}
```

- 按 `read` 的取帧编号对照 `headers`、`body` 和 `accepted`。提前读取时，`body` 行末依次表示读仍有效、服务端动作凭据匹配、客户端最新动作仍匹配。`budget` 依次记录时刻、等待预算、队首剩余时间及是否提前取帧。没有队首时显示完整有效期。
- `load` 记录图像加载事件，`paint` 记录浏览器动画帧回调实际读到的像素序号和输入次数。HTTP 预览由浏览器自行解码，无法从这两个事件分离出解码耗时。Linux 追踪中 270 ms 档一次提前读取从发起到正文到达并接受为 299 ms，310 ms 时读到序号 4，311 ms 时收到 load。三档实际执行均 2560，写峰值 1。
- 临时 Go overlay 给合成提供方的采集额外增加 60 ms，仅对 270 ms 档用已有 delayedPreviewWriter 延后成功响应 100 ms。两档原可见性断言均失败，退出 1。270 档 3 次成功、3 次 409。一次采集 364 ms 内动作代次保持 4，下一笔写在采集结束 13 ms 后发出，正文在结束 108 ms 后到达。提前读的三项检查为 true、true、false，三个晚到的成功响应均未被接受，因而没有进入图像解码。320 档 6 次全 409，其中一次采集 418 ms，代次从 13 变到 14，服务端直接拒绝。两档均完整执行 2560，最长输入等待均为 354 ms，停手前零更新。此压力对照没有改变产品调度或放宽断言。
- 1284 的 Windows Edge 160.0.4443.27 合成数据另计。8f198a79 的 270 ms 三轮均有成功响应但无可见更新，320 ms 三轮全冲突。67167b65 在原 7 个升级场景三轮 21/21、回退 7/7、边界 3/4，270 ms 本轮通过，320 ms 仍为 0 成功、6 次 409。其标准与慢 WS 绘制率分别为 3.48/3.94、2.02/2.39 FPS。Linux 压力对照只能说明可能的失败路径，Windows 仍需用修订后的脚本确认。未在日用桌面运行真实读屏或系统输入。

本轮在 `/srv/build/users/kaikai/tmp-for-build/task-1281.RmnVOp` 内的副本执行。以下候选命令均退出 0。普通 Go 组默认跳过需显式开启的合成回环，五个模式另跑。对照旧版时用 `AHA_DESKTOP_BUILD` 指向各自构建，筛选 `^TestDesktopFeedbackLoopback$/^(click-|drag-)`，8f198a79 和 67167b65 分别失败 4/7 和 2/7，均退出 1。测量限合成回环。

```sh
npm --prefix web run build
node --test --test-concurrency=8 web/tests/*desktop*.test.mjs
node --test --test-concurrency=8 web/tests/desktop*.browser.mjs
go test -p 8 -parallel 8 -count=1 -v ./internal/desktop
go test -p 8 -parallel 8 -count=1 -v ./internal/httpapi -run Desktop
go test -race -p 8 -parallel 8 -count=1 -v ./internal/desktop
go test -race -p 8 -parallel 8 -count=1 -v ./internal/httpapi -run Desktop
go vet -p 8 ./internal/desktop ./internal/httpapi
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go test -c -p 8 -parallel 8 -o "$TMPDIR/httpapi.test.exe" ./internal/httpapi
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go vet -p 8 ./internal/httpapi ./internal/desktop
AHA_DESKTOP_FEEDBACK=http-upgrade go test -p 8 -parallel 8 -race -v -count=1 ./internal/httpapi -run '^TestDesktopFeedbackLoopback$/^(click-shift-|drag-)'
AHA_DESKTOP_FEEDBACK=http-upgrade go test -p 8 -parallel 8 -count=3 -v ./internal/httpapi -run '^TestDesktopFeedbackLoopback$'
for mode in http-fallback http-boundary synthetic ws-slow; do
  AHA_DESKTOP_FEEDBACK=$mode go test -p 8 -parallel 8 -count=1 -v ./internal/httpapi -run '^TestDesktopFeedbackLoopback$'
done
```

### 第一指落下后改变图像尺寸（基线 b336bb49）

在 Linux Chromium 159 的合成页面中按住 (696.5, 466.5)，视口从 1440×900 缩到 1440×760，等图像矩形变为 (168.5, 86, 1104, 621)，再按下 (744.5, 466.5)，两指在原处抬起。第二次 WS 握手分别在抬起前、抬起后返回 503。对照组只通过 CSS 得到同一矩形，没有窗口 resize 事件。

| 顺序 | b336bb49 | 2d018a12 |
| --- | --- | --- |
| 第一指 → 真实 resize → 第二指 | 两种时序各误发一次右键 (960, 661.74) | 两种时序均零写 |
| 第一指 → CSS 改框 → 第二指 | 零写 | 零写 |
| 两指都已落下 → 真实 resize | 零写 | 零写 |
| 图像稳定，两指轻触 | 一次中心右键 | 一次中心右键 |
| 图像稳定，单指拖动跨 503 | 一次拖动 | 一次拖动 |

旧版在 resize 时清掉单指手势，却保留了第一指坐标。第二指落下时又按新矩形解释旧触点。现在第一指落下就记录图像边界，尺寸变化会取消待识别手势和定时器，保留已按下的触点编号直到全部抬起。没有 resize 通知时，在第二指落下、识别手势和发送右键前核对实际矩形。单测也覆盖第三指加入、旧手势延迟识别和恢复。已识别的本地双指缩放仍可连续调整。

使用同版测试脚本与 Go 测试程序。设置 `AHA_DESKTOP_BUILD` 指向基线的 web/build 只切换被测 Web。旧版触控组 7/9，退出 1。候选完整升级组 21 项各两轮，共 42/42，写峰值 1。每个失效组都另做一次新双指轻触，验证只收到一次中心右键，最终画面序号为 1。原有鼠标、滚轮、按键和主动移焦断言、等待上限都保留。页面异常检查移至所有正常返回共用的出口。在临时测试副本的 click-during 注入一次异步异常，旧检查在诊断模式误通过，修订后追踪开关为 0 和 1 均因页面异常退出 1。正式脚本不含故障注入。

```sh
AHA_DESKTOP_FEEDBACK=http-upgrade go test -p 8 -parallel 8 -count=2 -v ./internal/httpapi -run '^TestDesktopFeedbackLoopback$'
AHA_DESKTOP_FEEDBACK=http-upgrade go test -p 8 -parallel 8 -race -v -count=1 ./internal/httpapi -run '^TestDesktopFeedbackLoopback$/^touch-resize-'
AHA_DESKTOP_TRACE=1 AHA_DESKTOP_FEEDBACK=http-upgrade go test -p 8 -parallel 8 -count=1 -v ./internal/httpapi -run '^TestDesktopFeedbackLoopback$/^(touch-resize-|click-during)'
```

Windows 复验使用同版 Web、测试脚本和 httpapi.test.exe，在隔离环境的 internal/httpapi 目录执行。先不设追踪变量。

```powershell
$env:AHA_DESKTOP_FEEDBACK = 'http-upgrade'
.\httpapi.test.exe -test.v -test.run '^TestDesktopFeedbackLoopback$/^touch-' -test.count=2 -test.parallel=8
```

上节的额外压力对照仍未通过。在合成采集再加 60 ms，270 档另加 100 ms 成功响应延迟，6 个 200 都在新写发出后才到达，另有 1 个 409。320 档无额外回程延迟，7 个请求全部 409。两档停手前均无可见更新，最长等待分别为 353、352 ms。每档 32 次滚动，最终发送和执行位移均为 2560，写峰值 1。本次未修改 400 ms 输入有效期、调度或旧帧校验。

本轮独立目录为 `/srv/build/users/kaikai/tmp-for-build/task-1281.aXNaEA`。上述三条 Linux 命令均退出 0，定向 race 2/2、追踪组 3/3。临时 Go overlay 对收到的右键做精确坐标检查，8 个场景各收到一次 (960, 540)。复用上节的构建、单测、浏览器、Go、race、vet、Windows amd64 交叉编译和其余四种回环命令，均退出 0。Web 单测 85/85、浏览器 3/3、HTTP 回退 7/7、边界 4/4。普通 Go 和 race 组默认跳过的合成回环已单独运行。标准 WS 在回执额外 0/110 ms 时绘制 9.40/8.69 FPS，慢 WS 为 2.19/3.38 FPS，仍低于目标。未运行 Windows 二进制、真实桌面或系统输入。

### 慢 HTTP 预览与下一次滚动（46952602 → 678da3cf）

#### Windows 原始数据与另开的追踪

1284 在隔离 Windows Edge 160 上复验的是 `46952602`，使用合成画面。原样升级 42/42、回退 7/7。边界 2/4，250 ms 通过，270 ms 得到 3 个 200 和 2 个 409，320 ms 得到 7 个 409，两档停手前均无新序号，32 个事件各执行 2560 px，最长等待 367/355 ms。原样 WS 的标准和慢采集分别为 3.36/3.94、2.03/2.38 FPS，顺序为正常及额外 110 ms 回执。另测的 8 个双指场景各一次精确中心右键，鼠标和单指拖动都从 (960, 540) 到 (1440, 540)。

开启追踪的独立轮次在 250、270 ms 通过，在 320 ms 失败。下列时刻相对首个滚轮事件，单位为毫秒。

- 270 ms 第 3 次读在 428–815 采集，代次保持 4。819 收到响应头，821 发出第 5 写，833 正文解析完成时已落后。第 7 次读也晚了 1 ms。这两次均未通过最新动作校验，未进入图像加载。第 4、6 次读分别在 1391、2519 显示序号 6、11。第 8 次在 3903 接受、3920 绘出，已到第 32 个事件。原样失败轮没有逐帧时间线，不能据此推断三个 200 都因同一原因被拒。
- 320 ms 第 3 次读在 420–857 采集，836 第 5 写已生效，859 返回 409。第 3–8 次读均跨写。第 9 次读停手后才绘出序号 15。三档均未发现接受后一直没绘出的帧。

#### 调度与安全边界

只在 HTTP 预览实际跨写、耗时超过 350 ms 且支持同视图动作凭据时启用滚动调度。没有可用的提前读时，单个待发滚动最多等 100 ms，遇到下一次合并或不兼容的输入就放行。合并后紧跟写请求启动取帧，争取把采集和回执重叠。提前定时器从 16 ms 缩至 4 ms，回执更快时直接在确认后读。原生动作尚忙或采集恢复正常时回到原来的时序。

交付等待从最旧未发输入计算，最多用到截止前 32 ms。后续合并不续期，有第二批不兼容输入就让写先走。发送前仍检查原始 400 ms 截止、目标和控制状态。新写已经发出时，旧动作的提前读仍然拒收。WS、手动画质、自动档规则、原生采集和服务端权限未改。

例如候选追踪中，以第 10 写发出为 0，6 ms 发起读，7–445 ms 采集。下一批首个事件在 98 ms 到达，114 ms 收到回执时还剩 384 ms，扣除 32 ms 后可等 352 ms。461 ms 接受正文，465 ms 发出第 11 写，473 ms 读到画面序号 10，时值第 17 个事件。约 50 ms 一次输入时，下一事件到期只距上一写约 450 ms，437 ms 采集加请求和回程可能已来不及。

#### Linux 同机合成回环

隔离 Chromium 159.0.8154.6，1440×900，DPR 1.5。新增 `http-delivery` 单独测两档。保留合成绘图和 JPEG，采集内先加 270/320 ms，再把包含绘图编码在内的耗时补足到至少 387/437 ms。仅成功响应另延后 12 ms 写出，动作回执仍加 110 ms。这是按实测耗时构造的可重复对照，无法还原 Windows 当次调度。两版用相同测试程序和脚本，基线只切换 Web 构建。原来的停手前和后半程像素断言、有效期及净量断言都不变。

| 采集下限 | 实收平均间隔 | 基线停手前更新 | 候选停手前更新 | 候选后半程更新 | 最长等待，基线 → 候选 ms |
| --- | ---: | --- | --- | --- | --- |
| 387 ms | 100 ms | 0/0/0 | 4/4/4 | 2/3/3 | 352–353 → 316–317 |
| 437 ms | 100 ms | 0/0/0 | 2/2/2 | 2/2/2 | 352–353 → 366–367 |
| 387 ms | 133 ms | 0/0/0 | 5/5/4 | 3/3/2 | 296–299 → 370–371 |
| 437 ms | 133 ms | 0/0/0 | 5/5/5 | 3/3/3 | 285–288 → 335–350 |

前两行为正式夹具各三轮，基线退出 1，候选退出 0。后两行为临时副本，将同一序列中每次 wheel 后的间隔从 75 改为 100 ms，候选额外记录追踪。四组每轮页面和图像各收 32 次，写峰值 1，执行 2560 px。100 ms 间隔时，387 档每轮 4 个 200、1 个 409，最后反馈在第 30–31 次输入，437 档每轮 3 个 200、2 个 409，最后反馈在第 25 次输入。只提前读取和扩大等待预算的试验仍在 100 ms 间隔的 437 档全程无更新。

锁定清晰档，确认滚动时仍按 1920 宽采集，基线两档均无反馈，候选分别更新 4/3 次，最长等待 331/376 ms。取消测试额外的回执延迟后，候选分别更新 4/3 次。另把 437 档 wheel 后的间隔缩至 25 ms，实际约 50–51 ms，两版均 3 个 409、零更新，均退出 1，位移仍为 2560。超出时间预算时不保证连续反馈。

普通 HTTP 单击用回退 normal 页面、无附加回执延迟，逐次点击中心，待图像序号递增且写完成后再点。每轮 20 次，候选、基线、基线、候选顺序重复三组，各 120 次。输入到首次读到新像素的 P50/P95 从 80.2/101.6 变为 80.6/103.6 ms。普通滚动另做四轮交替对照，两版每轮均有 19–20 次更新，后半程 9–10 次。标准 WS 单独串行测量各 20 次，单击 61.8/76.8 → 62.8/63.6 ms，滚轮 57.5/58.8 → 57.1/57.9 ms，正常及慢回执绘制率 9.61/8.73 → 9.77/8.41 FPS，两版停手前像素变化均为 49/43。候选慢采集 WS 仍只有 2.30/3.39 FPS。

#### 复验命令

在本轮 `/srv/build/users/kaikai/tmp-for-build/task-1281.zbyDYq` 的隔离副本执行。先分别构建基线和候选。用候选夹具运行以下命令，基线设置 `AHA_DESKTOP_BUILD` 为旧版 web/build 的绝对路径，候选取消该变量。额外追踪独立运行。

```sh
AHA_DESKTOP_FEEDBACK=http-delivery go test -p 8 -parallel 8 -v -count=3 ./internal/httpapi -run '^TestDesktopFeedbackLoopback$'
AHA_DESKTOP_TRACE=1 AHA_DESKTOP_FEEDBACK=http-delivery go test -p 8 -parallel 8 -v -count=1 ./internal/httpapi -run '^TestDesktopFeedbackLoopback$'
```

候选两条均退出 0。新增模拟时钟单测在基线退出 1，候选通过。沿用前文的 Web 构建、86 项单测、3 套浏览器、Go 定向、race、vet、Windows amd64 HTTP 测试程序交叉编译及 vet，均退出 0。普通 Go 和 race 默认跳过的合成回环另测。原有 http-upgrade 21/21、http-fallback 7/7、http-boundary 4/4、synthetic 与 ws-slow 各一轮均退出 0。

Windows 请用同版 Web、脚本、httpapi.test.exe，先按原样跑 `http-boundary` 各三轮，之后单开追踪看正文代次和像素序号。再用 `http-delivery` 核交付余量。两种模式要分报，后者不能代替前者。没有运行候选 Windows 二进制、读取日常桌面或发送系统输入。

### 停手后最后一笔滚动应自动显示（3b511e93 → 8ee10ca7）

在独立 Linux Chromium 合成页面上，首次取帧后让第二次 GET 跨过第一笔滚动。服务端已执行并返回 200，夹具暂缓把回执交给面板。等跨写 GET 返回 409，且随后安排的轮询在写仍在途时返回，再滚一次并放行回执。这里由事件控制回执时机，不再叠加连续滚动测试的 110 ms。两次输入各 80 px。两组都确认进入 100 ms 合并等待，仅迟到组用真实页面长任务阻塞回调约 490 ms。最后一次输入后不刷新、不再操作，按画面内的动作序号计时。

| Web 版本与回调 | 执行 | 从停手到最终已执行序号首次可见，三轮 ms |
| --- | --- | --- |
| 3b511e93 准时 | 2 笔，160 px | 528、525、528 |
| 3b511e93 迟到 | 1 笔，80 px | 三轮均在回调后再等 2400 ms 仍为 0，只收到初始 200 和跨写 409 |
| 8ee10ca7 准时 | 2 笔，160 px | 525、527、527 |
| 8ee10ca7 迟到 | 1 笔，80 px | 1040、1042、1041 |

迟到组的第二笔在回调时已等待 494–496 ms，两版都没有发送，写峰值均为 1。原来的合并等待没有启动 GET，队首过期后也没有新写负责刷新。现在仅当这一等待结束且未发出后继写，当前共享仍有效、面板仍在桌面且没有读取或视频连接时，才通过原调度器恢复一次轮询。保留 400 ms 有效期和所有帧校验。模拟时钟回归同时覆盖已有 GET、移焦、控制权撤销及关闭面板。

两版共用新夹具。基线设置 `AHA_DESKTOP_BUILD` 指向 3b511e93 的 web/build，候选使用同版默认构建。

```sh
AHA_DESKTOP_FEEDBACK=http-expiry go test -p 8 -parallel 8 -count=3 -v ./internal/httpapi -run '^TestDesktopFeedbackLoopback$'
AHA_DESKTOP_FEEDBACK=http-expiry go test -race -p 8 -parallel 8 -count=1 -v ./internal/httpapi -run '^TestDesktopFeedbackLoopback$'
AHA_DESKTOP_TRACE=1 AHA_DESKTOP_FEEDBACK=http-expiry go test -p 8 -parallel 8 -count=1 -v ./internal/httpapi -run '^TestDesktopFeedbackLoopback$'
```

首条基线退出 1，候选三条均退出 0。Windows 隔离环境在 internal/httpapi 下用同版 Web、脚本和测试程序执行。

```powershell
$env:AHA_DESKTOP_FEEDBACK = 'http-expiry'
.\httpapi.test.exe -test.v -test.run '^TestDesktopFeedbackLoopback$' -test.count=3 -test.parallel=8
```

本轮独立目录为 `/srv/build/users/kaikai/tmp-for-build/task-1281.dYmZRF`。沿用上文命令，Linux 的 http-delivery 两版各 6/6，387 ms 档每轮停手前均 4 次更新，437 ms 档基线 2/3/3 次，候选 2/2/3 次。各轮后半段均有更新，位移均为 2560 px，写峰值 1。两版 http-fallback 各 7/7，普通滚动均更新 19 次。按上节方式另测 HTTP 点击各 40 次，P50/P95 为 80.8/98.4 → 79.4/95.5 ms。标准 WS 点击、滚轮各 20 次，分别为 62.2/78.9 → 62.4/77.7、58.8/75.7 → 57.6/58.7 ms。候选 http-boundary 4/4、http-upgrade 21/21。Web 构建、86 项单测、3 套浏览器、Go 定向及 race、vet、Windows amd64 测试交叉编译与 vet 均通过。普通 Go 组的可选合成回环另跑。

1284 的 Windows Edge 160 数据来自 3b511e93。原样 http-boundary 11/12，第二轮 320 ms 收到 4 个 200 和 2 个 409，最后可见更新不晚于第 14 次输入，最长输入等待 382 ms。独立追踪的 320 ms 有一个正文在下一写发出 2 ms 后才收到，另五次跨写。原样 http-delivery 的 387 ms 通过 2/3，437 ms 通过 0/3。两档都完整执行了 2560 px。这些是连续操作期间的反馈缺口。本次只修复过期输入丢弃后失去后继轮询的路径。新版 Windows、实际桌面和局域网均未实测。

### 自动轮询与已排队滚轮交错（899fb053 → eb90955e）

**Windows 证据。** 1284 在 Windows Edge 160 私有桌面测试的是 899fb053 的合成页面。原样 capture-270 额外注入 270 ms，6 个 409，停手前无更新，最长事件到发起写为 152 ms。没有这一轮逐请求的采集总耗时、队首剩余时间和预算记录。另开追踪的同档为 4 个 200、2 个 409，显示序号 4、6、8、13，后半程两次。不能据此认定原样失败轮没有进入恢复调度或反复重置了预算。

另测 delivery-437，437 ms 是采集总耗时下限。原样一轮 1 个 200、5 个 409，未见更新。独立追踪里，第 3、5、7 次读跨写冲突。第 4 次读在 1315–1760 ms 采集，代次 7 不变，第 8 写在 1786 发出，正文在 1794 到达。第 6 次读在 2485–2931 ms 采集，代次 12 不变，第 13 写在 2968 发出，正文在 2971 到达。实际采集为 445、446 ms。两次成功正文都通过了服务端动作匹配，但分别落后客户端下一笔写 8 和 3 ms，未通过最新动作校验，未进入绘制。不能把这两笔逐一对应到无追踪轮。

**独立复现的缺口。** 旧 GET 与首笔写相交后返回 409，安排下一次常规轮询。首笔回执到达时第二笔已排队，面板等最多 100 ms 合并滚轮。若轮询恰好在这段时间触发，它先发出没有新动作凭据的 GET。第二笔发出时已有读在途，无法提前取对应新写的帧。慢采集再次跨写。修订只在这个窗口跳过自动图像读取。状态检查、WS 重试、显式刷新与动作反馈仍执行，保留原始队首期限和凭据检查。

新 `http-batch` 使用两次各 80 px 的真实 Chromium 滚轮事件。等待第二次 GET 返回 409 并安排轮询，使首笔回执在轮询到期前约 55 ms 交给面板。验证轮询实际落在合并等待内，下一次 GET 在第二笔写后才开始，最终执行 160 px、写峰值 1、画面序号 2。两版用相同的测试程序和脚本，只换 Web。

| Linux 三轮 | 轮询相对合并开始 ms | 第 3 次 GET | 第二笔输入到画面 2 首次可见 ms |
| --- | --- | --- | --- |
| 899fb053 | 53、53、53 | 三次均提前发出，均 409 | 1022、1006、1023 |
| eb90955e | 50、54、52 | 三次均在写后发出，均 200 | 557、540、541 |

候选另开追踪，以首笔写发出为 0。第 2 次读从 −41 到 358 ms 采集，代次从 0 变成 1。首笔回执在 429 ms 到达，队首剩 368 ms，已进入慢采集恢复，选择 100 ms 合并等待。轮询在等待开始 52 ms 后触发，未启动抢先 GET。第二笔在 532 ms 发出，536 ms 确认，538 ms 开始带凭据的第 3 次读。此时队列空，初始等待预算 368 ms。采集在 540–939 ms 完成，943 ms 接受，955 ms 画出。计时起点和表中的第二笔输入不同。

**连续输入的代价和边界。** 另在临时副本里以 270 ms 注入为起点，把包含绘图编码的采集时间补到下表下限，成功响应延后 28 ms，写回执延后 125 ms。滚轮后等 90 ms，实收平均间隔 117 ms。两版各两轮独立追踪，每轮 32 次滚动，执行 2560 px，写峰值 1。表中“抢先 GET”只计合并等待开始到写发出之间启动的读取。

| 采集下限 ms | 基线抢先 GET 次数 | 候选抢先 GET 次数 | 基线停手前更新 | 候选停手前更新 | 候选后半程更新 |
| --- | --- | --- | --- | --- | --- |
| 375 | 4、2 | 0、0 | 1、3 | 4、4 | 2、2 |
| 387 | 3、2 | 0、0 | 1、2 | 2、2 | 1、1 |
| 400 | 2、2 | 0、0 | 2、2 | 2、2 | 1、1 |
| 445 | 5、5 | 0、0 | 0、0 | 3、3 | 1、2 |

旧版这 25 次抢先 GET 全部冲突。445 ms 下限组的其中一轮，旧版第 10 写回执到达时剩 346 ms，选择 100 ms 合并等待；49 ms 后自动 GET 启动，15 ms 后第 11 写发出。采集期间代次 10→14，返回 409。此时慢采集标志一直为真。候选同档一次提前读取的回执到达时队首还剩 387 ms，分给交付 355 ms，正文在回执后 356 ms 到达并通过校验，比下一次发起写早 5 ms。不能依赖计时器迟到来保证更新。

这一组的改善伴随更长的等待。445 ms 下限的两轮滚轮等待 P50 从 30、27 ms 增至 118、118 ms，最长从 370、370 ms 增至 377、374 ms。387 ms 下限关闭追踪后，两版各三轮均为两次更新、后半程一次。基线每轮冲突 4/5/5，候选 3/3/4。不能推断每次减少冲突都能多显示一帧。没有复现 Windows 首败的完整时序，尤其不能把本机最长约 370 ms 的样本当作 152 ms 那一轮。

**复验。** 在独立副本用同版夹具，基线设置 `AHA_DESKTOP_BUILD` 指向旧版 web/build，候选取消该变量。两版均使用自建合成图。下列第一条基线退出 1，候选退出 0。后两条候选均退出 0。

```sh
AHA_DESKTOP_FEEDBACK=http-batch go test -p 8 -parallel 8 -v -count=3 ./internal/httpapi -run '^TestDesktopFeedbackLoopback$'
AHA_DESKTOP_FEEDBACK=http-batch go test -race -p 8 -parallel 8 -v -count=1 ./internal/httpapi -run '^TestDesktopFeedbackLoopback$'
AHA_DESKTOP_TRACE=1 AHA_DESKTOP_FEEDBACK=http-batch go test -p 8 -parallel 8 -v -count=1 ./internal/httpapi -run '^TestDesktopFeedbackLoopback$'
```

Windows 使用同版脚本、Web 和 httpapi.test.exe。先在 internal/httpapi 运行原样 http-batch、http-boundary、http-delivery 和 http-expiry，再单开追踪复核。保留原样首败。新增的 `preview-test ack` 依次记录时刻、写序号、队列长度、队首剩余毫秒（空队列为 400）、是否有读、是否已有提前读、提前读定时器是否待执行、是否处于慢恢复及已学到的采集预算。`budget` 的末列给出本次等待类型。用写入和读取的时刻确认是否有自动 GET 穿插，不能只看预算是否升到 300。

```powershell
$env:AHA_DESKTOP_FEEDBACK = 'http-batch'
.\httpapi.test.exe -test.v -test.run '^TestDesktopFeedbackLoopback$' -test.count=3 -test.parallel=8
```

本轮在 `/srv/build/users/kaikai/tmp-for-build/task-1281.OeNGYn` 使用独立副本。沿用前文的 Web 构建、86 项单测、3 套 Chromium、Go 定向与 race、vet、Windows amd64 HTTP 测试程序交叉编译及 vet，均退出 0。新模拟时钟回归在基线退出 1，修订版通过。普通 Go 组默认跳过的合成回环单独执行。两版 http-delivery 各 6/6、http-fallback 各 7/7，普通滚动停手前各更新 19 次。候选 http-expiry 6/6，迟到第二笔零发送，首笔在停手后 1046/1041/1041 ms 自动显示。候选 http-upgrade 21/21、http-boundary 4/4。标准 WS 单击、滚动各 20 次，P50/P95 分别为 61.3/63.0 → 62.0/63.3 ms、58.0/74.6 → 57.4/58.1 ms。另测普通 HTTP 点击各 40 次，78.3/81.5 → 78.6/84.2 ms。候选慢 WS 为 2.14/3.59 FPS。尚未在 Windows 运行本次修订，也未做真实采集、物理输入或局域网验收。

### 滚轮从接收到发起 POST 的 400 ms 时限（bd134b6d → 9f71bf9d）

**保留 Windows 首败。** 1284 在 Windows Edge 160 私有桌面的合成 capture-250 原样首轮，实收平均间隔 157 ms，等待 P50/P95/最大 109/351/459 ms。页面和图像各收到 32 次，20 笔写执行 2560 px，峰值 1。停手前可见序号 5、10、14、18。即使位移和反馈完整，459 ms 仍违反了原时限断言。另开追踪的最长等待为 338 ms，关闭追踪复跑为 316 ms，后者间隔 113 ms。首败没有逐事件记录，无法确定时间耗在入队前、出队后还是测试包装函数内。以下用例分别验证这几处时间差。

#### 逐笔核对

在 http-boundary 等连续滚动组单独设置 `AHA_DESKTOP_TRACE=1`，或者使用新增的合成 `http-deadline` 组。测试页面用对象身份跟踪合并前后的事件编号，不向实际动作体增加字段。新增时间线全部使用页面 `performance.now()` 毫秒，不能直接与原有服务端 Unix 毫秒相减。

- `received` 是图像捕获监听器实际收到事件的时刻。`timeline` 中 input、queue、check、dispatch 分别记录构造动作、入队或合并、出队检查前、开始准备请求。合并后的 ids 第一项是最旧事件。候选的 until 是单调时钟截止值，仍受原有墙钟和画面有效期限制。旧版只存墙钟，按采样时两种时钟的差值换算，存在约 1 ms 取整误差。
- `groups` 记录实际进入 fetch 的每笔写对应的事件序号。`fetchEntry` 在测试包装器入口记录，`fetchMS` 是原断言使用的、即将调用浏览器原生 fetch 的时刻。paired 按事件编号配对，waits 沿用累积位移配对。相同方向的滚轮逐项比较两者。刻意丢弃的事件没有 POST，输出为 null，另断言模拟端笔数与净量，不能记作零延迟。
- 两版在 Linux Chromium 159 各追踪三轮 capture-250，各 96 个事件全部配对一致。实收间隔 100–101 ms，最长等待旧版 302/297/301 ms，候选 302/301/300 ms。包装器入口到原生 fetch 的最大时间差为 2.3/2.0 ms。临时副本把每次 wheel 后的间隔从 75 改成 130 ms，实收间隔 151–153 ms，两版各两轮、各 64 个事件也逐项一致，最长分别为 293/301 ms。仅改变输入间隔没有复现 459 ms。

#### 独立长任务对照

真实 Chromium 页面暂扣第一笔已成功的回执，每次注入的滚轮净量为 80 px。无停顿、出队后停顿和发送钩子停顿三组都将第二、三次事件合并，按最老的第二次计时。入队前停顿组只有两个事件。各组都从图像实际收到第二次事件起计时。模拟端检查执行顺序、位移、写入峰值及最终画面。旧版三轮 3/12，退出 1。候选三轮 12/12，退出 0。

| 场景 | 基线出队检查时的最老事件年龄 | 基线实际发起 POST | 候选 |
| --- | ---: | ---: | --- |
| 正常合并 | 349.8–352.9 ms | 351.3–354.3 ms | 352.2–355.2 ms 发出合并写，总计 240 px |
| 入队前阻塞 160 ms | 496.3–498.0 ms | 497.5–499.8 ms | 过期第二笔零发，仅执行首笔 80 px |
| 通过出队检查后阻塞 | 350.3–353.1 ms | 460 ms | 整笔过期合并写零发，仅执行首笔 |
| 请求写入钩子内阻塞 | 350.0–353.1 ms | 460 ms | 整笔过期合并写零发，仅执行首笔 |

旧版入队前阻塞时，直到约 160 ms 才开始算 400 ms，截止点落在约 560 ms。另两组在约 350 ms 通过检查，主线程停顿后仍然发出了请求。修订从图像滚轮处理入口计时，合并不续期。出队、准备动作请求和最终发起写前均保留原截止值。公用 `api.ts` 只在 POST 到 `/desktop/actions` 时，在写入钩子和请求头准备后执行桌面校验。校验函数不交给 fetch。失焦等取消事件使尚未发出的输入失效。发出后不以超时推断执行结果，也不重发。模拟时钟覆盖 399 ms 放行、400 ms 拒绝、墙钟回拨、直接发送及失焦。浏览器最后一次同步检查与网络发送之间没有原子性保证，不能把这些样本解释为网络传输或远端执行的绝对上限。

#### 复验

用候选的测试程序、脚本和各自整套 Web 构建。基线将 `AHA_DESKTOP_BUILD` 指向 bd134b6d 的 web/build，候选取消变量。只使用隔离合成回环。

```sh
AHA_DESKTOP_FEEDBACK=http-deadline go test -p 8 -parallel 8 -v -count=3 ./internal/httpapi -run '^TestDesktopFeedbackLoopback$'
AHA_DESKTOP_FEEDBACK=http-deadline go test -race -p 8 -parallel 8 -v -count=1 ./internal/httpapi -run '^TestDesktopFeedbackLoopback$'
AHA_DESKTOP_TRACE=1 AHA_DESKTOP_FEEDBACK=http-boundary go test -p 8 -parallel 8 -v -count=3 ./internal/httpapi -run '^TestDesktopFeedbackLoopback$/^capture-250$'
node --test --test-concurrency=8 web/tests/*.test.mjs
```

Windows 在 internal/httpapi 下先原样测量，再单独开启追踪。保存失败轮，不用追踪轮覆盖。

```powershell
$env:AHA_DESKTOP_FEEDBACK = 'http-deadline'
.\httpapi.test.exe -test.v -test.run '^TestDesktopFeedbackLoopback$' -test.count=3 -test.parallel=8
$env:AHA_DESKTOP_FEEDBACK = 'http-boundary'
.\httpapi.test.exe -test.v -test.run '^TestDesktopFeedbackLoopback$/^capture-250$' -test.count=3 -test.parallel=8
$env:AHA_DESKTOP_TRACE = '1'
try {
  .\httpapi.test.exe -test.v -test.run '^TestDesktopFeedbackLoopback$/^capture-250$' -test.count=3 -test.parallel=8
} finally {
  Remove-Item Env:AHA_DESKTOP_TRACE
}
```

独立副本目录 `/srv/build/users/kaikai/tmp-for-build/task-1281.zFt5DV`。候选上述 Linux 命令均退出 0。新增模拟时钟单测在旧版退出 1。全量 Web 单测 913/913，浏览器 3/3。沿用前文 Go 定向、race、vet、Windows amd64 测试交叉编译和 vet，均通过。普通 Go 和 race 默认跳过的合成回环单独运行。候选 http-expiry 6/6，迟到三轮第二笔均零发，首笔在 1040/1041/1041 ms 自动显示。http-batch 3/3、http-delivery 6/6、边界 4/4、回退 7/7、升级 21/21。普通 HTTP 点击各 40 次 P50/P95 为 78.7/96.7 → 78.2/97.4 ms，普通滚动两版均更新 20 次，后半程 10 次。标准 WS 点击和滚轮各 20 次，分别为 62.0/79.0 → 62.3/63.2 和 57.8/75.4 → 57.5/58.6 ms。候选慢 WS 为 2.18/3.38 FPS。未执行候选 Windows 程序、真实读屏或系统输入。
