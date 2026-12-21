# 共享浏览器远程操作与隔离验收

## 数据流

Owner 在任务中选择一个标签，面板用同源 WebSocket 连接 `/api/v1/browser-grants/{id}/tabs/{tab}/stream`。必须有 Owner 会话、明确的同源 Origin 和首条 start 消息中的 CSRF。只读预览需要 snapshot，输入另查 interact，控制模式仍由 Owner 手动打开。Go 固定授权、会话代次、宿主窗口和标签，发帧前、输入时及空闲时重新查权限。输入沿用操作租约、fence、输入串行队列与脱敏审计。Agent 的操作集合和快照接口不变。

宿主只对当前页面建立 CDP 会话。活动画面采用 Chromium 原生 JPEG 85，限制在 2560×1600 以内，约每 75 ms 最多发一张。连续 220 ms 没有新的画面后补 PNG。原生窗口用不带裁剪的 CDP 读取。模拟视口由 Playwright 按设备像素截图，超过 900 万设备像素时走 CDP 截图。单帧最多 4 MiB，过大的 PNG 会跳过。截图本身可能触发一次相同的原生画面，宿主确认这次回调，但不会重置补帧定时器。静止时检查会话、窗口归属、可见性和粘贴目标是否变化，目标稳定时不定时截图。动画、光标闪烁等仍会触发更新。

宿主到 Go 用已鉴权的回环 HTTP 长响应，头部为大端 uint32 图片长度、两个 uint16 CSS 视口宽高。旧的 image、epoch32 和 editor32 格式分别使用 8、12 和 16 字节头。新面板在 start 中请求 `bindDocument`、`bindEditor` 和 `bindPaste`。协商 `X-AHA2-View-Format: paste32` 后依次追加文档代次、父框文字输入编号及粘贴目标编号，均为大端 uint32，图片从偏移 20 开始。HTTP 预览另用 `X-AHA2-Paste-Target` 返回粘贴目标编号。0 表示无法确认粘贴目标。新客户端遇到不支持此格式的宿主回退 HTTP。Go 发给面板时把长度换成序号。Web 解码并更新图片，在动画帧回调确认序号，Go 收到确认前只留一张最新待发帧。5 秒没有图片确认或约 12 秒没有心跳回应时断开。连接和解码结果都绑定当前选择。页面隐藏、面板暂停、换页和释放会清理旧连接、图片 URL 及待发操作。同一标签已有直播连接、宿主较旧或升级握手失败时，面板回退到原 HTTP 接口并退避重连。

鼠标左键按下时面板记住起点、视口和本地指针，松开时立即通过当前通道发送一次点击或拖动。拖动由宿主在同一输入槽内按起止坐标分 8 步执行，最终松开鼠标。失焦、断连、切页或取消时，尚未松开的手势直接丢弃。远端不会留下半次拖动，代价是按住时没有远端按下反馈或实时拖动预览，也无法还原自由绘制轨迹及长按时长。已松手并发出的操作可能已经执行，重连不自动重发。

新宿主通过 HTTP 画面头 `X-AHA2-Second-Click: 1` 声明支持第二击。WS 和支持该能力的 HTTP 在松开时立即发单击，第二击只补一次。旧宿主缺少该能力时，HTTP 鼠标单击等待 300 ms，触控等待 360 ms，以便在第二击到达时改发一次完整双击。键盘使用完整按键或组合键，输入法提交文本。

Web 保留至多 4 个未确认 WS 输入，HTTP 串行写入，待发上限 64。过载时先清空未发送的操作、手势和定时器并提示。旧 HTTP 写仍占住唯一写入位置，直到请求结束。旧回执只能释放这个位置，不能更新新目标的状态。重连期间沿用 HTTP，首张有效 WS 帧解码后切换，后续输入等待在途 HTTP 操作完成。

## 从 d8bcd7d9 开始的遮挡与首笔粘贴复验

宿主在采集画面和实际写入前检查粘贴位置。嵌入页的坐标沿实际渲染路径换算。元素分配到插槽时，先沿 `assignedSlot` 进入开放影子树，再检查包住插槽的变换。旋转、透视等无法可靠换算时取消粘贴并提示。顶层和子页现在都检查允许点击穿透的图层，六格自动跳转也逐格检查。

宿主比较 Chromium 常规命中与计入 `pointer-events:none` 后的命中。结果不同时才检查编辑点沿途各文档中的穿透层。只有能确认编辑点在简单透明空盒的边线以内，且没有其他可疑覆盖时才放行。判定依据是控件中心和页面布局，测试另从面板实际显示的图像核实像素。复杂内容、滤镜、变换边框等无法确认的情况会保守拒绝。额外检查每个文档最多遍历 4096 个元素，超过预算也拒绝。普通命中一致时不做这次遍历。

### Linux Edge 回环对照

使用合成页面和临时 Profile。Edge 158 无头和 Ozone 离屏有头分别跑 WS 和纯 HTTP。原版 d8bcd7d9 的下列四项每项四组均退出 1。产品修订 80cfe026，回归用例 eb7c4fac。

| 用例 | 原版实收或现象 | 修订后 |
| --- | --- | --- |
| `layer-slot` | 插槽外旋转 180° 后，编辑中心从 (180,200) 变为 (460,320)。面板该点显示洋红色，顶层命中遮罩，子页仍聚焦并误收 6 字节 | 目标编号为 0，提示拒绝，误收 0 |
| `layer-number` | 顶层数字框被不透明穿透层盖住，值从 123 变为 123456 | 遮挡期间保留 123，解除后一次新粘贴变为 1237 |
| `layer-text` | 顶层 textarea 同样误收 14 字节 | 误收 0，遮挡解除后没有补写 |
| `layer-border` | 子页输入框仍为蓝色，指针命中和焦点不变，只有远处边线却丢失目标编号 | 新粘贴一次，编号有效。再在边线层下加不透明遮罩时仍拒绝 |

每组核对实际显示像素、焦点和内外层命中、发送次数、回执、字段值和编辑次数。无遮盖和局部遮盖只要不挡住编辑点都可用。另测 `layer-queued`，先暂扣宿主输入槽与面板替换图，再盖住顶层字段。旧请求返回过期，隐藏写入 0。首次开发夹具没有复原侧边遮罩的 left，四次退出 1，当时输入点仍可见。改为先核实遮罩矩形、颜色和焦点再放行，四次退出 0。

`cells` 分别记录颜色到达时的目标编号、已显示画面的确认、首笔发出时的编号、六格编辑次数、换页后空值以及新键 w 的发送和实收。等待颜色和确认共用原 5 秒。`cells-early` 在蓝色已显示但聚焦画面尚未解码时尝试输入，四组均提示、发送 0、编辑 0。放行后新输入 ABCDEF 恰好六次编辑，换页无后缀，新 w 一次。`cells-covered` 在第一格写完后立即盖住第二格，四组只写入 A，解除后新粘贴 UVWXYZ 完整。

排队切回和同名替换均实际观察到首段带原目标编号发出，换焦后旧字符为 0。单层和嵌套开放影子根均完整收到 4096、4097、8221 字节。内层换焦时 A/B 长度为 4096/0，下一次粘贴后为 4096/3。父框连续输入在子页刷新 23 次期间，停手时无头 HTTP 收到 39/40，其余三组 40/40，排空后均为 40/40。

### 复验命令和 Windows 判读

先按下文“复测方法”配置临时目录、可执行文件和 Playwright。Go 定向、race、vet、Web 构建、Web 29 项及两个面板脚本沿用“从 0c823297 开始的粘贴目标复验”中的命令，均退出 0。宿主 108 项通过，跳过 Windows 原生进程锁 1 项，两种模式的宿主定向各 2 项通过。以下为按场景合并的复跑命令，修正上述夹具后按模式和场景分别计数。

```sh
unset DISPLAY WAYLAND_DISPLAY AHA2_VIEW_LEGACY_HOST
export AHA2_CHROMIUM_OZONE=1 AHA2_BROWSER_VIEW_TEST=1 AHA2_VIEW_WINDOW=1
export AHA2_VIEW_DPR=0 AHA2_VIEW_WHEEL_DELAY_MS=0
view_test() {
  go test "$@" -p 8 -parallel 8 ./internal/httpapi -run '^TestBrowserViewReal$' -count=1 -v
}
for h in 0 1; do
  export AHA2_CHROMIUM_HEADED=$h
  node --test --test-concurrency=8 --test-name-pattern="reject partial mouse gestures|shared windows isolate" browser-host/real-chromium.test.mjs
  for name in layer-slot layer-text layer-number layer-border layer-queued cells cells-early cells-covered \
    queued-clone queued-roundtrip queued-next queued-paste queued-short delayed-paste queued-bound queued-child \
    shadow-paste shadow-nested shadow-focus paste paste-long paste-focus paste-unknown multiline \
    occlusion occlusion-parts occlusion-sandbox occlusion-nested occlusion-middle occlusion-transparent occlusion-queued \
    number number-queued same-pixels same-pixels-queued parent refocus replace parent-click document queued-key late-frame; do
    for mode in "$name" "$name-http"; do
      AHA2_VIEW_CHECKS=$mode view_test
      echo "$h $mode exit=$?"
    done
  done
  AHA2_VIEW_CHECKS=still-timeout view_test
  for mode in paste-targets paste-targets-http drag-targets; do AHA2_VIEW_WINDOW=0 AHA2_VIEW_CHECKS=$mode view_test; done
  for mode in only resize-overlap; do AHA2_VIEW_DPR=2 AHA2_VIEW_CHECKS=$mode view_test; done
done
export AHA2_CHROMIUM_HEADED=0
for mode in layer-slot layer-number-http layer-border layer-queued-http cells-early cells-http; do AHA2_VIEW_CHECKS=$mode view_test -race; done
for spec in 0-0 1-70 0-300; do
  AHA2_CHROMIUM_HEADED=${spec%-*} AHA2_VIEW_WHEEL_DELAY_MS=${spec#*-} AHA2_VIEW_CHECKS=1 view_test
done
```

Linux 离屏有头、无头各 85 项分窗检查，合计 170 项退出 0。另有独占 6 项、真实链路 race 6 项和 DPR 2 改窗 4 项退出 0。改窗后 450 ms 四组都保持 1940×1220 且流在，触点 (485,305)。完整组无头 0 ms、有头 70 ms 停手一秒均到 4800 px，退出 0。无头 300 ms 负例一秒 4272 px，最终 4800 px，保留原断言退出 1。三组 socket、PNG 和输入均通过。滚轮倍率未改。

Windows 复测使用下文“Windows 复验入口”。在两种模式下分别保留首轮和串行复跑的退出码。若颜色到了但未确认目标，记录 `paste frame`、提示以及发送次数。排队测试要核对首个请求和队列，再判换焦或替换结果。六格测试分别记录首次编辑、目标页旧后缀、新 w，不将未执行的步骤计为通过。

1284 回报的 Windows Edge 160 数据属于旧版 6c65645e。共 174 次命令，143 次通过、31 次失败，包含复跑和压力负例。功能首轮有头 66/68、无头 54/68。有头两个首败复过，无头仍有 11 项串行失败。5 项未建立粘贴排队前提，3 项影子根首段未写，六格首轮漏新键、复跑首笔为空，paste 导航超时，still-timeout 未触发预定截图异常。无头 70/300 ms 完整组首轮都在点击阶段超时，串行复跑才获得有效滚动数据。旧版失败时没有直接记录粘贴目标编号，不能据此认定同一根因。新候选的 Windows 私有桌面、真实设备和局域网仍待验证。

## 从 6c65645e 开始的粘贴复验

粘贴到 iframe 时，宿主从实际编辑控件中心逐层向上换算坐标，核对各层焦点、可见性和该位置命中的元素。还会比较 Chromium 在计入和忽略 `pointer-events:none` 层时的命中结果。截图前后和写入前都要核实目标，分段粘贴和自动跳格也要逐次检查。只遮住 iframe 中心而未遮住编辑位置，输入仍然有效。遮住编辑位置、坐标映射变化或无法确认时，面板会提示并取消旧操作。恢复后需要重新粘贴。这个检查按控件中心取样，不能判断每个字的可读性。对旋转、透视等无法可靠换算的嵌入页会保守拒绝。

两张图的像素相同，焦点也可能已经变了。WS 复用原有的每秒检查，在空闲时比对当前目标编号与已发送帧的编号，发生变化才重新取图。若截图期间才出现可确认的焦点，宿主会舍弃这张图再采集。面板只有在显示对应画面后才使用新编号。可编辑的数字框支持粘贴，沿用浏览器的数字输入规则，不享受父框跨子页刷新的普通文字输入例外。

### 真实页面对照

Linux Edge 158，回环合成页面和临时 Profile。无头和 Ozone 离屏有头分别测试 WS 和纯 HTTP。旧版用独立副本，产品 842891d9 和测试 37383627 在原工作树验证。

| 场景 | 旧版 6c65645e | 修订后 |
| --- | --- | --- |
| 已显示整片遮挡，子文档仍聚焦、仍命中输入框 | 四组均返回成功，隐藏框实收 14 字节，测试退出 1 | 四组均提示未发送，实收 0。未遮挡和仅挡住 iframe 中心时两次输入均有效，移除遮挡后新粘贴仅一次 |
| 首笔已排队才遮挡，或首段后遮挡 | 本轮未作旧版计数 | WS 返回过期，HTTP 返回 409。已写的 4096 字节保留，隐藏后缀为 0，恢复不补发 |
| A 到 B 换焦，前后 PNG 完全相同 | WS 两次等 5 秒仍为编号 1，B 为空，退出 1。HTTP 正常更新，退出 0 | 四组及排队对照在 148–216 ms 内从编号 1 变为 2。旧输入为 0，B 仅收到一次新输入 |
| 数字框 | 0c823297 无头两通道可写入 `123`，6c65645e 四组均未发送，退出 1 | 可编辑时 `123` 一次，只读和禁用时均为 0。排队换焦后 A、B 均未收到旧数字，新输入 `456` 仅到 B 一次 |

分开核查画面采样点、最深焦点、父层命中、目标编号、请求与回执，以及实际值和 input 次数。检查包括嵌套子页、中间层遮挡、允许点击穿透的遮挡层和沙箱子页。旧版 Windows 6c65645e 的首启 45 秒授权 502、未建立排队条件、未触发 PNG 超时注入、返回原页等图失败均单列。未触发受控换焦时，两个框都为空也不能算通过。排队与影子根测试现在在原 5 秒内同时等画面标记和目标编号，原有输入、时限及实收断言保留。新版 Windows、物理显示器和真实局域网待验。

### 命令与结果

按下文“复测方法”准备隔离环境。Go 定向、race、vet、Web 构建、29 项 Web 测试、两个面板脚本沿用下一节命令，均退出 0。宿主 108 项通过，跳过 Windows 原生进程锁 1 项，另两种模式的宿主定向各 2 项通过。开发时新增观测器一度在初始化前读取检查名，导致两模式共 28 次退出 1，改正后这 28 次均退出 0。另修正了计数采样顺序，避免把恢复后的新请求计入旧请求。

```sh
unset DISPLAY WAYLAND_DISPLAY AHA2_VIEW_LEGACY_HOST
export AHA2_CHROMIUM_OZONE=1 AHA2_BROWSER_VIEW_TEST=1 AHA2_VIEW_WINDOW=1
export AHA2_VIEW_DPR=0 AHA2_VIEW_WHEEL_DELAY_MS=0
view_test() {
  go test "$@" -p 8 -parallel 8 ./internal/httpapi -run '^TestBrowserViewReal$' -count=1 -v
}
for h in 0 1; do
  export AHA2_CHROMIUM_HEADED=$h
  node --test --test-concurrency=8 --test-name-pattern="reject partial mouse gestures|shared windows isolate" browser-host/real-chromium.test.mjs
  for name in occlusion occlusion-nested occlusion-middle occlusion-transparent occlusion-queued occlusion-parts occlusion-sandbox same-pixels same-pixels-queued number number-queued shadow-paste shadow-nested shadow-focus queued-paste queued-bound queued-clone queued-roundtrip queued-short queued-next queued-child delayed-paste parent cells; do
    for mode in "$name" "$name-http"; do
      AHA2_VIEW_CHECKS=$mode view_test
      echo "$h $mode exit=$?"
    done
  done
  for mode in only resize-overlap; do AHA2_VIEW_DPR=2 AHA2_VIEW_CHECKS=$mode view_test; done
done
export AHA2_CHROMIUM_HEADED=0
for mode in occlusion-queued occlusion-middle-http same-pixels number-queued-http; do AHA2_VIEW_CHECKS=$mode view_test -race; done
for mode in paste-targets paste-targets-http drag-targets; do AHA2_VIEW_WINDOW=0 AHA2_VIEW_CHECKS=$mode view_test; done
for spec in 0-0 1-70 0-300; do
  AHA2_CHROMIUM_HEADED=${spec%-*} AHA2_VIEW_WHEEL_DELAY_MS=${spec#*-} AHA2_VIEW_CHECKS=1 view_test
done
```

最终分窗矩阵每种模式 48 项，共 96 次均退出 0。两通道、两模式的父框在子框刷新 23 次期间均实收 40/40，六格均为 ABCDEF。单层和嵌套开放影子根内 4096、4097 和 8221 字节均完整。另有四项真实链路 race 和三项独占检查退出 0。

DPR 2 的四次改窗检查均退出 0，450 ms 时图像保持 1940×1220，流仍在，触控落点为 (485,305)。DPR 1 完整组无头 0 ms 和有头 70 ms 停手一秒均达 4800 px，退出 0。无头 300 ms 压力负例一秒 4416 px，最终 4800 px，原断言退出 1。三组 socket、PNG、输入均通过，静止四秒新增画面字节均为 0。未修改滚轮倍率。

## 从 0c823297 开始的粘贴目标复验

粘贴只能发往面板已显示并确认的输入目标。宿主在截图前取得当前聚焦控件的引用，逐层进入开放的 Shadow DOM 和可验证的 iframe。截图后再检查一次。面板只在图像确实提交后使用目标编号，粘贴入队时把编号固定到每一段。宿主等到实际写入位置，再核对同一节点、表单、所属根、连续焦点、文档代次、标签和视口。中途失焦再切回来也会使原引用失效。不能确定目标时提示取消，不尝试重发。旧回执只能释放写入位置，不能取消新目标上的下一次粘贴。

普通文本输入在无关子页刷新时的例外不适用于粘贴。单段、分段、六格自动跳转均从同一个已确认目标开始。只有在第一格通过校验且页面自行依次聚焦预先确认的同组控件后，短码才能继续写。封闭影子根、自绘输入框、不可见或无法识别的控件不保证能粘贴。旧版 Web、Go 或宿主不提供完整绑定时不能安全混用粘贴功能。请配套更新。剪贴板仅处理纯文本，不写日志和审计。

### 旧版与修订版实收

Builder Linux Edge 158、Playwright 1.49、临时 Profile、隔离回环。Owner 无头，宿主实际无头 1280×800 或 Ozone 离屏有头 1272×769。模式名追加 -http 强制纯 HTTP。下列失败对照都在 0c823297 临时副本运行。原树直到 1282 正式复审结束才开始修订。

| 场景 | 0c823297 | 本轮修订 |
| --- | --- | --- |
| queued-paste、queued-bound | 显示 A，扣住首段所在的宿主输入槽，再让 B 聚焦。B 误收 4102 字节。即使画面已有普通文字输入框编号，粘贴也没有带它 | 只发首段，写入前拒绝，A/B 均为 0。显示 B 后新中文粘贴一次 |
| delayed-paste | 首段还没到宿主就切焦，B 同样收到 4102 字节 | A/B 均为 0，后续新请求一次 |
| queued-short、queued-child | 单段 5 字节也会误投。切进 iframe 时子页收到全部 4102 字节 | 旧字符均为 0，新目标正常 |
| queued-roundtrip、queued-clone | 切走再回来，或原位换同名控件，旧输入仍写入 4102 字节 | 旧字符均为 0。新目标绑定后可粘贴 |
| shadow-focus | 外层宿主可编辑，两个内部表单切焦。外层 activeElement 不变，实际 A/B 为 4096/6 | A/B 为 4096/0，新粘贴只写 B 一次 |
| shadow-paste、shadow-nested | 单层开放影子根中，4096 字节成功，4097 字节为 0。失败后短粘贴可恢复 | 单层及嵌套开放根分别验证 4096、4097、8221 字节，内容完全一致，内部换焦不泄露后缀 |

另测 queued-next 和 paste-unknown。前者在旧请求还没回执时显示 B 并发起新粘贴，B 只能收到新内容。后者在封闭影子根内拒绝粘贴并检查提示，切到可验证控件后只收到新内容。原有 paste-focus 仍验证首段已写完再换焦。正常粘贴测试先确认真实输入框已经显示，避免夹具刚换完 DOM 就发送操作。所有内容、队列、超时和撤销断言保留。

### 测试记录

源码修订 52df9cd2。基线两模式各跑六个新增场景及其 HTTP 变体，12 项均按防误投或内容断言退出 1。另跑两模式的 shadow-focus 和无头的 queued-bound、queued-child，两通道均复现。两种模式的旧有对照各 10 项通过。开发中首次 HTTP 六格正常跳转通过，但重建控件后等导航 30 秒超时。补充了截图前后目标变化时丢弃该帧的处理。另一次试改在旧粘贴被拒后把 B 的新操作也清掉，现按代次隔离回执。两项均保留回归入口。

确认父框画面后，两模式两通道均在停手和收尾时收到 40/40。原 churn 不等首帧，无头 WS/HTTP 实收 38/36，离屏有头为 40/38，拒绝的按键未重放。模拟 DPR 2 的两模式 only、resize-overlap 及离屏有头 resize-native-overlap 均通过。沿用现有滚轮换算，未全局乘以 DPR。额外的模拟 DPR 2 完整滚动基线 2400→2400 单列，当前这轮未把它重算为 4800。

| DPR 1 回环，20 次点击 | P50/P95 ms | FPS | 静止 4 秒 / 活动 5 秒 B | 停手 1 秒 / 最终 px | 退出码 |
| --- | ---: | ---: | ---: | ---: | ---: |
| 无头 0 ms | 48/99 | 11.6 | 0 / 8,810,102 | 4800 / 4800 | 0 |
| 离屏有头 70 ms | 49/69 | 10.8 | 0 / 8,388,578 | 4800 / 4800 | 0 |
| 无头 300 ms | 49/82 | 3.0 | 0 / 3,910,381 | 4368 / 4800 | 1 |

三组 socket、PNG 和 input 都通过，300 ms 负例仅 1 秒滚动门槛失败。与其他隔离验证共用 8 核，不代表 Windows 或局域网实测。

1284 的 Windows 证据对应旧版 0c823297。两模式首次冷启在 45 秒超时、授权 502，未进页。无头 still-timeout 首次未观察到 PNG 超时注入，尚未执行后续断言，不能判为断流。串行复跑观察到注入后原连接恢复活动帧和 PNG。无头 document 首次在 click 检查后等待红色基准画面 30 秒超时，同时有截图 5 秒超时，未进入拖放及未显示旧图的松手检查，串行复跑通过。有头 restore-http 首次读取返回页画面失败，复跑旧代次 3→4、旧点击 0，随后等蓝色标记超时，新点击未验证。确认父框后四组最终都收齐，停手时有头 WS/HTTP 为 39/27，无头为 39/8。未确认首帧的四组均为 0/40。该版首段写完后移焦至普通 B 或六格均已保护，不能据此判定首段排队期间安全。有头模拟 DPR 2 的 only 四轮保持 1940×1220，原生 DPR 1 改窗及交错通过。模拟 DPR 2 的额外完整组仍为面板原始累计 2400，实际位移 2400，4800 断言退出 1。

### 本轮复跑命令和覆盖

按下方「复测方法」配置 Edge、Playwright、独立临时目录与回环环境。Windows 复验请使用「Windows 复验入口」循环，保留首次冷启动和复跑。请分别核实宿主名义焦点、最深编辑控件、已显示标记、第一段排队时的目标编号、实际写入前的焦点、两个控件内容及下一次合法操作。只记录合成页面的计数。

Builder 的主矩阵在两种模式各跑 58 项分窗检查，合计 116 次，均退出 0。另有两组各三项独占检查通过。加入旧回执对照后另跑 queued-next 和 queued-next-http，两种模式均过。收尾再测两通道的入队换焦、嵌套影子根、后续操作及六格。Go 定向、race、vet、Web 构建与 29 项单测、两个浏览器面板脚本均退出 0。宿主 107 项通过，跳过 Windows 原生进程锁 1 项。验收命令如下，除已说明的 300 ms 压力负例外均退出 0。

```sh
npm --prefix web run build
node --test --test-concurrency=8 web/tests/browser*.test.mjs
node --test --test-concurrency=8 browser-host/*.test.mjs
node web/tests/browser_task_panel.browser.mjs
AHA_BROWSER_EXECUTABLE="$AHA2_CHROMIUM_EXECUTABLE" node web/tests/browser_targets_split.browser.mjs
go vet -p 8 ./internal/browser/... ./internal/httpapi
checks='BrowserStream|BrowserView|BrowserTabFrame|HTTPHostFrame|OwnerActions|TabFrame|BrowserWindow|BrowserShared|OwnerBrowser|PageAction'
go test -p 8 -parallel 8 ./internal/browser ./internal/httpapi -run "$checks" -count=1
go test -race -p 8 -parallel 8 ./internal/browser ./internal/httpapi -run "$checks" -count=1
unset DISPLAY WAYLAND_DISPLAY AHA2_VIEW_LEGACY_HOST
export AHA2_CHROMIUM_OZONE=1 AHA2_BROWSER_VIEW_TEST=1 AHA2_VIEW_WINDOW=1
export AHA2_VIEW_DPR=0 AHA2_VIEW_WHEEL_DELAY_MS=0
view_test() {
  go test "$@" -p 8 -parallel 8 ./internal/httpapi -run '^TestBrowserViewReal$' -count=1 -v
}
for h in 0 1; do
  export AHA2_CHROMIUM_HEADED=$h
  for mode in queued-bound queued-bound-http queued-child queued-child-http queued-paste queued-paste-http delayed-paste delayed-paste-http queued-short queued-short-http queued-roundtrip queued-roundtrip-http queued-clone queued-clone-http shadow-paste shadow-paste-http shadow-focus shadow-focus-http shadow-focus shadow-focus-http shadow-nested shadow-nested-http paste-unknown paste-unknown-http queued-bound queued-bound-http queued-child queued-child-http cells cells-http paste-focus paste-focus-http multiline multiline-http paste paste-http paste-long paste-long-http parent parent-http refocus refocus-http replace replace-http parent-click parent-click-http churn churn-http queued-key queued-key-http iframe iframe-http stale-key stale-key-http handoff handoff-late resume-first cancel restore-http still-timeout late-frame late-frame-http document document-http queued-next queued-next-http; do
    AHA2_VIEW_CHECKS=$mode view_test
    echo "$h $mode exit=$?"
  done
  for mode in paste-targets paste-targets-http drag-targets; do
    AHA2_VIEW_WINDOW=0 AHA2_VIEW_CHECKS=$mode view_test
  done
  for mode in only resize-overlap; do
    AHA2_VIEW_DPR=2 AHA2_VIEW_CHECKS=$mode view_test
  done
done
AHA2_VIEW_DPR=2 AHA2_VIEW_CHECKS=resize-native-overlap view_test
export AHA2_CHROMIUM_HEADED=0
for mode in queued-bound shadow-focus-http; do AHA2_VIEW_CHECKS=$mode view_test -race; done
for spec in 0-0 1-70 0-300; do
  AHA2_CHROMIUM_HEADED=${spec%-*} AHA2_VIEW_WHEEL_DELAY_MS=${spec#*-} AHA2_VIEW_CHECKS=1 view_test
done
```

## 从 e0dadeaf 开始的输入归属与尺寸复验

### 父页输入

同一页包含 iframe 时，宿主在采集前检查顶层文档的焦点。如果目标是可见、可写的普通文字框或多行框，宿主保留这个节点在原文档里的引用。首次确认要重新采图。截图后和实际写入时再核对文档、节点、焦点、位置、大小、类型和中心点命中。焦点离开后，旧引用永久失效。页面账号、文本、选择区和控件内容都不进入画面头。

配套 Web 通过 start 请求 bindDocument 和 bindEditor。Go 与宿主协商 editor32 后，在原来 12 字节头后增加一个大端 uint32 输入框编号，0 表示未绑定。HTTP 用 X-AHA2-Editor。面板在图片确认后才使用编号。控制权、授权、会话代次、标签、分窗及尺寸仍逐项核验。

仅允许同一输入框的普通文字在无关子页变化时继续写入。宿主在原文档中同步核验并执行插入，失败即取消，不向新焦点重试。该路径触发文本编辑，不保证逐键 keydown 事件。密码框、自绘编辑器、子页、快捷键、粘贴、点击和拖动没有这项例外。组合画面变化仍会取消旧指针手势。

| 分窗场景 | 断言 |
| --- | --- |
| parent、parent-http | 面板先显示父框和蓝色标记，再每 100 ms 刷新旁边的 iframe。每 50 ms 一键，分别记录停手和队列清空时的实收。必须完整、顺序一致，无重复，停更后 z 只执行一次 |
| refocus、refocus-http | 保留旧图，将焦点移入子页。q 在两侧均为零，新图显示后 w 只进子页 |
| replace、replace-http | 保留旧图，在同一位置用同名新节点替换父框。旧 q 为零，新 w 一次 |
| parent-click、parent-click-http | 父框持续聚焦，按住子页并重载。换图前父子均无点击，换图后下一击父子累计 0/1 |
| churn、churn-http | 原入口不等新图片，页面创建输入框约 100 ms 后开始打字。保留未送达提示和恢复检查，单列部分送达的次数，不能把退出 0 计为收齐 |

### 原生窗口和模拟视口

原生窗口使用不带 clip 的 CDP 截图，避免改变窗口的实际显示尺寸。模拟视口仍需通过 Playwright 读取设备像素，单独 CDP 会话可能只返回未模拟的外窗表面。模拟高 DPI 下，交互时保留原生快速帧。停止输入后以原生回调为变化信号，按设备像素重新采图，避免在 PNG 之后用低分辨率 JPEG 遮盖文字。

Playwright 主动设置模拟尺寸和裁剪截图时，会临时使用同一组显示参数。夹具主动执行 setViewportSize 时也走宿主的 withEmulatedSurface，先等该页正在进行的裁剪截图结束。等待计入原 5 秒时限。宿主不会重设用户视口。绕过此互斥直接调用 Playwright 修改模拟视口仍可能回退。原生窗口测试直接修改隔离测试窗的外框尺寸，不经模拟视口互斥。

- only 保留双击、拖动、键盘、中文、缩放触控和后续断线、切页、撤销断言。
- resize-overlap 在 PNG 开始 15 ms 后请求变更模拟尺寸。resize-native 与 resize-native-overlap 只用于隔离的有头测试窗，后者同样要求交错。DPR 2 的目标是 970×610 CSS 像素、1940×1220 图片、450 ms 后仍有流、85% 缩放后触控中心 485±2、305±2。
- browser-host/view.test.mjs 在 950 ms 发送帧，970 ms 又有新帧，1000 ms 尺寸核验清空待发项，1025 ms 触发旧定时器。旧版访问空帧后关流，修订版忽略失效定时器并继续发送新尺寸。这个对照不能证明历史上每次断流都源于同一原因。

### 同一文档内的分段粘贴

多段剪贴板输入使用 Owner 专属的 paste_chunk，同一笔携带相同编号、总段数和连续序号。每段仍不超过 4096 字节，整笔最多 16 KiB。UTF-8 字符不能拆开，因此最多可能有五段。首段绑定原文档和原控件，后续每段在该执行上下文里重新核对连续焦点和可写性。中途换焦、另一项操作、换页、撤销或超时会使后续写入失效。宿主仅保存一笔的目标引用、段号及字节数，最长 20 秒，不保存前缀。单独粘贴短码仍可自动跳格。请配套更新 Web、Go 和宿主。

用 paste-focus 和 paste-focus-http 验证。A 收到 4096 个字符后页面把焦点移向 B 的六格。e0dadeaf 的 WS 和 HTTP 都把 ABCDEF 送进了 B，两个对照退出 1。修订后两种模式、两种通道均为 A 收到 4096，B 六格为空，随后新粘贴 ABCDEF 各进一格。另核对 8217 字节 Unicode、含空行和尾部换行的文本、显式 Enter、跨文档导航、切页和撤销。

### Builder 实测与 Windows 对照

以 e0dadeaf 为基线，代码修订为 1baab733 和 67928217。Linux Edge 158、Playwright 1.49，临时 Profile 和合成回环页。Owner 端无头。真实宿主无头 1280×800，Ozone 离屏有头默认 1272×769。以下比较不代表 Windows 或局域网实测。

- 父框确认后，每 100 ms 刷新旁边 iframe，40 次输入。旧版无头 WS 和 HTTP 均收 0。修订版两种模式与两条通道共四组，停手和收尾均是 40，逐字一致。无头旧版换焦或替换节点后，WS 和 HTTP 都误收 q。修订版两种模式都未误投。四组按住子页的点击测试均为换图前 0/0，换图后 0/1。
- 原 churn 不等输入框画面。基线无头 WS 和 HTTP 都为 0/40。试改后无头、有头 WS 实收 32、38。HTTP 曾出现整轮截图均未取得有效画面、0/40。增加一次丢弃旧截图后的即时取图，再测无头 38、38、36，有头 38、38、38。未确认的早到输入会提示并取消，停更后新 z 均只出现一次。不能据此承诺未显示的页面可以输入。
- 模拟 DPR 2 的 only，基线此次无头四轮均通过。不要用这四轮抹去上一轮失败记录。修订后无头和离屏有头各四轮通过，达到 1940 后再等 450 ms，八轮图像均保持 1940×1220、流存在、触控中心 485、305。另跑无头模拟交错、有头模拟交错、有头原生改窗、有头原生交错，四次都读到改窗后的 1940×1220 PNG，缩放触控通过。
- 同步骤在 PNG 开始 15 ms 后请求变更。旧版离屏有头原生和模拟两项均超时，修订版均通过。独立小样本分别改变截图和改窗间隔，原生窗口在 7、15、25 ms，模拟视口在 7、15、25、40 ms 复现旧尺寸。不裁剪的 CDP 读取在这两组各八个时点都未出现回退，但模拟视口仍可能只得到 962 像素，因此两条读取路径分开。两项独立时钟测试在基线均退出 1，修订后通过。
- 试改时，直接用每次回调触发设备像素截图，模拟高 DPI 下点击 P50 增至 197 ms。只用原生帧又出现 450 ms 时画面回落至 970 像素。最终在交互期间保留快速原生帧，静止后按设备像素补图。原生 HTTP 迟到帧也有独立恢复读取，避免被旧截图堵住。

以下每组 20 次点击、4 秒静止及 5 秒滚动。8 核范围内另有并发验证。300 ms 是故意保留的压力负例。

| 模式及延迟 | 点击 P50/P95 ms | 活动 FPS | 静止 / 活动图片字节 | 停手 1 秒 / 最终 px | 末次滚动距停手 | 退出码 |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| 无头 0 ms | 49/51 | 11.4 | 0 / 8,807,027 | 4800 / 4800 | 27 ms | 0 |
| 离屏有头 70 ms | 50/65 | 11.6 | 0 / 8,803,991 | 4800 / 4800 | 357 ms | 0 |
| 无头 300 ms | 49/81 | 2.8 | 0 / 3,514,637 | 4128 / 4800 | 1345 ms | 1 |

以上三组 PNG、socket 和 input 均通过。300 ms 组只有 1 秒滚动断言失败。

1284 在 **旧候选 e0dadeaf** 上用 Windows Edge 160.0.4443.27 私有桌面跑 91 次，80 次通过，11 次失败，含两次 300 ms 滚动负例。两模式首次启动均在授权前超过 45 秒、502。restore-http 两边首次读取 A 代次失败，复跑 3→4，旧点击 0、新点击 1。cancel 无头复跑通过，有头首轮未捕获顶层指针，复跑在 iframe 等旧流释放超时。原 churn 四组 0/40。无头 0 ms 首轮尺寸不变，复跑通过。DPR 2 原断言 7/8 通过，无头首轮流丢失，有头后三轮虽通过但 450 ms 后已降到 962×605。13 次进入触控的结果都在容差内。修订版 cancel 在按下前还要看到对应按钮的画面颜色，保留指针捕获、旧流释放、零误点及下一次正常点击断言。

补充同机对照（均为隔离副本或原树回环）：

- 离屏有头 DPR 1、0 ms，基线点击 P50/P95 为 49/50 ms、12.0 FPS，修订版 49/58 ms、11.4 FPS。都静止 0 字节，1 秒与最终均 4800，退出 0。
- 额外把完整模式 1 用在模拟 DPR 2，基线 66/116 ms、9.8 FPS、静止 4 秒 4,185,910 字节，修订版 49/64 ms、9.8 FPS、静止 0 字节。两边均退出 1。Playwright 同样注入 100 次 48，面板原始累计为 2400，宿主分发 2400，目标页 wheel 事件累计 1200、实际滚动 2400。保留 4800 断言，未修改滚轮倍率。两边 PNG、socket、input 通过。DPR 2 的 only 与交错测试不覆盖该滚动断言。

### 当前复跑命令

按下方「复测方法」准备隔离环境及绝对路径。Windows 用「Windows 复验入口」中的 PowerShell 循环，分开记录首轮与复跑。以下是 Builder 运行命令。Go 定向、race、vet、构建、Web 单测 29 项、两个页面脚本和宿主命令均退出 0。宿主 107 项通过，跳过 Windows 原生锁 1 项。显式开启真实链路后，两种模式各 41 项分窗、各 3 项独占通过。最终增量另跑定向单测及真实输入回归。前述压力负例和额外 DPR 2 完整模式退出 1。

```sh
npm --prefix web run build
node --test --test-concurrency=8 web/tests/browser*.test.mjs
node web/tests/browser_task_panel.browser.mjs
AHA_BROWSER_EXECUTABLE="$AHA2_CHROMIUM_EXECUTABLE" node web/tests/browser_targets_split.browser.mjs
node --test --test-concurrency=8 browser-host/*.test.mjs
go vet -p 8 ./internal/browser/... ./internal/httpapi
checks='BrowserStream|BrowserView|BrowserTabFrame|HTTPHostFrame|OwnerActions|TabFrame|BrowserWindow|BrowserShared|OwnerBrowser|PageAction'
go test -p 8 -parallel 8 ./internal/browser ./internal/httpapi -run "$checks" -count=1
go test -race -p 8 -parallel 8 ./internal/browser ./internal/httpapi -run "$checks" -count=1
unset DISPLAY WAYLAND_DISPLAY AHA2_VIEW_LEGACY_HOST
export AHA2_CHROMIUM_OZONE=1 AHA2_BROWSER_VIEW_TEST=1 AHA2_VIEW_WINDOW=1
export AHA2_VIEW_DPR=0 AHA2_VIEW_WHEEL_DELAY_MS=0
view_test() {
  go test "$@" -p 8 -parallel 8 ./internal/httpapi -run '^TestBrowserViewReal$' -count=1 -v
}
for h in 0 1; do
  export AHA2_CHROMIUM_HEADED=$h
  for mode in paste-focus paste-focus-http multiline multiline-http paste-long paste-long-http cells cells-http parent parent-http refocus refocus-http replace replace-http parent-click parent-click-http churn churn-http cancel restore-http iframe iframe-http queued-key queued-key-http stale-key stale-key-http document document-http still-timeout late-frame late-frame-http resume-first resume-paused resume-paused-http resume-switch host-switch handoff handoff-late paste paste-http resize-http; do
    AHA2_VIEW_CHECKS=$mode view_test
    echo "$h $mode exit=$?"
  done
  for mode in paste-targets paste-targets-http drag-targets; do
    AHA2_VIEW_WINDOW=0 AHA2_VIEW_CHECKS=$mode view_test
  done
  for i in 1 2 3 4; do AHA2_VIEW_DPR=2 AHA2_VIEW_CHECKS=only view_test; done
  AHA2_VIEW_DPR=2 AHA2_VIEW_CHECKS=resize-overlap view_test
done
for mode in resize-native resize-native-overlap; do
  AHA2_VIEW_DPR=2 AHA2_VIEW_CHECKS=$mode view_test
done
export AHA2_CHROMIUM_HEADED=0
for mode in paste-focus parent-http; do AHA2_VIEW_CHECKS=$mode view_test -race; done
for mode in http-overflow wheel regions; do AHA2_VIEW_CHECKS=$mode view_test; done
for spec in 0-0 1-0 1-70 0-300; do
  AHA2_CHROMIUM_HEADED=${spec%-*} AHA2_VIEW_WHEEL_DELAY_MS=${spec#*-} AHA2_VIEW_CHECKS=1 view_test
done
AHA2_VIEW_DPR=2 AHA2_VIEW_CHECKS=1 view_test
```

## 从 e7753197 开始的首帧前收起复验

首次打开后台目标时，面板可在取图返回 409 或 502 后尝试激活一次。面板收起、网页隐藏或首次显示成功后，同一授权下的该标签不再享有这次自动激活机会。恢复时如果宿主已经选中 B，面板跟随 B。用户明确点选 A 或点击手动恢复按钮仍可切回。

在下方 Windows 复验循环中分别运行以下场景。按宿主实际模式分组，保留授权失败、进入页面后的首次结果及复跑结果。检查首帧前的已显示帧数、取图错误码、自动激活 A 的请求数、宿主活动页和实际点击计数。

| 场景 | 宿主切到 B 的时点 | 收起前显示 A 的帧数 |
| --- | --- | ---: |
| resume-first | 恢复后 A 的首帧仍在解码 | 0 |
| resume-paused | 面板已收起，恢复前 | 0 |
| resume-paused-http | 同上，全程 HTTP | 0 |
| resume-switch | 恢复后 A 的首帧仍在解码 | 至少 1 |

四组均要求自动激活 A 零次，宿主选中 B。看到 B 的绿色标记后点击，A/B 收到 0/1 次。明确点选 A，恰好激活一次，看到 A 的红色标记后再点击，累计 1/1。另用 host-switch 验证跨页松手不会触发点击。该场景同时检查图片尺寸和实际标记，避免在图片已有尺寸但画面还没显示时发出测试点击。

在 Linux Edge 158 临时副本上，无头和 Ozone 离屏有头的旧版 resume-first 均在 A 取图返回 409 后自动激活 A 一次，宿主回到 A，实收点击 1/0。已有画面的 resume-switch 同样遇到 409，自动激活零次，实收 0/1。无头旧版 resume-paused 和 resume-paused-http 也复现了抢回。旧版离屏有头 resume-paused 直接跟随 B，纯 HTTP 对照在等宿主选页时超时，未能核实最终点击。

旧版 Windows 复测由 1284 在私有桌面执行。有头 host-switch 首次在授权时超过 45 秒，返回 502，未进页面。有头 document 首次点击、拖动的旧事件均为零，随后均收到一次 pointerdown 和一次 click。第二项后等待恢复红色标记 30 秒超时，同时有截图 5 秒超时，未执行 unpainted。新 Profile 复跑三项通过。上述启动、等图与恢复选页分别记录。

副本试改期间，一次离屏有头 host-switch 在明确切回 A 后等点击 3 秒超时。六次加观测的同条件检查均通过。另在临时副本刻意延后画面确认，观察到图片宽度已可读，但显示代次仍为 0，操作被拒绝。该对照证明仅凭尺寸无法判定可以点击，不能据此确定首败原因。正式夹具保留原点击、超时和尺寸断言，另核验标记颜色。

### 多行粘贴、短码与页面切换

配套版本为 Owner 增加 `paste` 操作。仍校验授权、控制权、视口和画面代次。Agent 不能使用此操作。Web 先检查整笔 16 KiB 的上限、无效字符和队列余量，再按 UTF-8 边界分段，每段最多 4096 字节。换行作为文本写入，CRLF 和 CR 归一为 LF，按键 Enter 仍单独转发。队列仍为 64 个待发槽，粘贴每段等上一段的回执，后续按键不插队。已写入的前缀不会回滚。导航、切换标签、撤销或断连会取消剩余部分，不会自动重发。

Web、Go、宿主要配套使用。旧宿主没有文档代次时，Web 在写入前提示无法确认粘贴目标。已经有代次但不认识 paste 的中间版本也不应混用，操作失败后不再按键重放。

自动跳格兼容限于顶层文档、同一表单归属、依次排列的空白单字符输入框和 2–12 位 ASCII 字母数字。宿主先取得原文档里的控件引用，每次只对页面已经聚焦的预期控件执行一次浏览器插入命令。不会主动移动焦点。控件重建、跳转到其他位置或文档销毁时停止。自绘键盘、跨 iframe 跳格、依赖逐键事件的控件尚未验证。

| 场景 | 对照与实际结果 |
| --- | --- |
| multiline、multiline-http | e7753197 把 40 行 239 字节拆为 79 项。无头 WS 写入 0 字节，HTTP 仅写首行 5 字节。修订后两条通道均完整写入，并核对紧随其后的 z。8217 字节 Unicode、空行、末尾换行及单独的换行均通过。粘贴引起的 Enter 次数为零，单独按 Enter 恰好一次 |
| cells、cells-http | 旧 Web 配 b131e8cd 宿主通过 HTTP 填满 ABCDEF。e7753197 的 WS 和 HTTP 只填 A。修订后六格各写一次。首格触发导航时，目标页未收到后缀，新输入 w 一次 |
| paste-targets、paste-targets-http | 用独占临时 Profile 保留撤销后的页面供检查。扣住首段的真实回执，后段和按键 q 均等待。已有 63 项时整笔拒绝需要两个槽的新粘贴。切页或撤销后放行回执，只留下已执行的首段 4096 字节 |
| late-frame-http、late-frame | 在旧图截图已经开始时导航。宿主停止等待旧图，Playwright 的串行截图还没结束时，HTTP 可用一个临时 CDP 会话采集当前画面。先显示新页，再放行迟到截图，旧图不得回跳 |
| churn、churn-http | 相邻 iframe 每 100 ms 同址重载，父输入框持续聚焦，每 50 ms 一键。两种模式、两条通道本轮均为 **0/40**。面板提示输入暂停、未送达或旧操作已取消。停更且新画面确认后，z 恰好一次。测试通过只表示有提示、无重放且可以恢复。这个频率下暂时无法正常连续输入 |

### 测试结果和仍需复验的边界

候选代码 `c6050ce6` 和 `25310b94`。Builder Linux Edge 158、Playwright 1.49.0、合成页面和临时 Profile，Owner 无头，宿主无头 1280×800 或 Ozone 离屏有头 1272×769，默认 DPR 1。同机有并行检查。初次试改时 cells-http 在首格导航后等新图 5 秒超时。副本观测到旧截图在导航前 44 ms 启动，新页已加载，旧截图仍等满 5 秒。加入旧截图失效处理后，两种模式的 cells-http 和刻意扣住旧图的 late-frame-http 都通过。

| 模式与滚轮附加延迟 | 20 次点击 P50/P95 ms | FPS | 静止 4 秒 / 活动 5 秒 B | 停手 1 秒 / 最终 px | 末次滚动距停手 | 退出码 |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| 无头 0 ms | 49/50 | 12.0 | 0 / 9,236,669 | 4800 / 4800 | 25 ms | 0 |
| 离屏有头 70 ms | 49/94 | 10.2 | 0 / 8,389,312 | 4800 / 4800 | 488 ms | 0 |
| 无头 300 ms | 49/62 | 3.0 | 0 / 3,766,377 | 4272 / 4800 | 1397 ms | 1 |

三组均通过 socket、PNG 和 input。300 ms 负例仅原 1 秒门槛失败。主矩阵 29 项 × 2 种模式全部通过。最后增加了无代次拒绝和 63 槽断言，另跑无头 10 项、两种模式的 4 次独占粘贴切页撤销、旧宿主拒绝及双击，均退出 0。开发过程中，WS 夹具曾把拦截器装在面板处理回执之后，另一次在 HTTP 过渡画面时就等待第二个 WS 回执。这两次退出 1，后改为连接创建时按序号拦截，并等新连接确认首帧。

**e0dadeaf 的 DPR 2 未通过稳定性验收。** 无头 only 四次退出码为 1、0、1、1。首次远端先读到 970×610，5 秒后回到 1280×800。后两次达到 1940 像素后 450 ms 时流已断开。另在副本添加只读时序观测，四次通过。刻意让 setViewportSize 落在 PNG 开始后 15 和 30 ms，两次都复现远端尺寸回退。独立合成页对照中，Playwright 截图开始 7、15、25、40 ms 后调尺寸，均先到 970 再回旧宽。再次设置相同的 970 也没恢复。另建 CDP 会话直接截图未复现回退，但实得 962 像素，达不到 1940。保留原图像和断言，未改写用户窗口尺寸。该对照未确定 450 ms 断流原因。

1284 对 **旧版 e7753197** 的 Windows 私有桌面测试共 56 次，50 次退出 0、6 次退出 1。22 项定向两种模式均取得通过，首次失败见上文。无头 70 和 300 ms 首次在 5 秒时远端、面板和末帧都仍为 1280×800。70 ms 复跑通过，300 ms 复跑达到 970×610，450 ms 时视图已丢失，触控映射正确，后续失焦检查未执行。所有滚动最终均到 4800，三次 300 ms 未过 1 秒门槛。此结果不能代替新候选的 Windows 实测。

### 本轮命令

按下方「复测方法」配置工具、全新临时目录和回环测试环境。下方 Windows 复验循环已加入新增场景。Builder 命令如下，除前述 DPR 2 和 300 ms 负例外，列出的修订版检查均退出 0。宿主测试 104 项通过，跳过 Windows 原生进程锁 1 项。Web 单测 29 项通过。常规 Go 定向不启用真实夹具，真实链路单独跑。

```sh
npm --prefix web run build
node --test --test-concurrency=8 web/tests/browser*.test.mjs
node web/tests/browser_task_panel.browser.mjs
AHA_BROWSER_EXECUTABLE="$AHA2_CHROMIUM_EXECUTABLE" node web/tests/browser_targets_split.browser.mjs
node --test --test-concurrency=8 browser-host/*.test.mjs
go vet -p 8 ./internal/browser/... ./internal/httpapi
checks='BrowserStream|BrowserView|BrowserTabFrame|HTTPHostFrame|OwnerActions|TabFrame|BrowserWindow|BrowserShared|OwnerBrowser|PageAction'
go test -p 8 -parallel 8 ./internal/browser ./internal/httpapi -run "$checks" -count=1
go test -race -p 8 -parallel 8 ./internal/browser ./internal/httpapi -run "$checks" -count=1
unset DISPLAY WAYLAND_DISPLAY AHA2_VIEW_LEGACY_HOST
export AHA2_CHROMIUM_OZONE=1 AHA2_BROWSER_VIEW_TEST=1 AHA2_VIEW_WINDOW=1 AHA2_VIEW_DPR=0
view_test() {
  go test "$@" -p 8 -parallel 8 ./internal/httpapi -run '^TestBrowserViewReal$' -count=1 -v
}
for h in 0 1; do
  export AHA2_CHROMIUM_HEADED=$h
  node --test --test-concurrency=8 --test-name-pattern='reject partial|shared windows isolate' browser-host/real-chromium.test.mjs
  for mode in late-frame-http cells-http cells multiline multiline-http iframe iframe-http resume-first resume-paused resume-paused-http resume-switch host-switch churn churn-http paste paste-http paste-long paste-long-http document document-http queued-key queued-key-http stale-key stale-key-http late-frame restore-http handoff handoff-late cancel; do
    AHA2_VIEW_CHECKS=$mode view_test
    echo "$h $mode exit=$?"
  done
  for mode in paste-targets paste-targets-http; do AHA2_VIEW_WINDOW=0 AHA2_VIEW_CHECKS=$mode view_test; done
done
export AHA2_CHROMIUM_HEADED=0
for mode in resume-first multiline-http cells queued-key; do AHA2_VIEW_CHECKS=$mode view_test -race; done
for mode in http-overflow wheel regions; do AHA2_VIEW_CHECKS=$mode view_test; done
AHA2_VIEW_DPR=2 AHA2_VIEW_CHECKS=only view_test
for spec in 0-0 1-70 0-300; do
  AHA2_CHROMIUM_HEADED=${spec%-*} AHA2_VIEW_WHEEL_DELAY_MS=${spec#*-} AHA2_VIEW_CHECKS=1 view_test
done
```

## 从 ca50ae2b 开始的画面归属复验

面板分别记住最近收到的文档代次和已经显示的代次。第一张图还没显示、两者不一致或画面已经失效时，面板暂停发送输入。遇到新代次，清除尚未发送的操作、按住的手势及合成状态。WS 中断后转 HTTP 时保留原图的代次，不能把它换成新文档的代次。宿主在输入排到队首和执行前分别核对。过期操作不会重发，过期回执也不能清掉新文档的输入。

iframe 导航和移除会更新整个合成画面的代次。在配套版本上，宿主丢弃旧待发帧，先重新采集一张，再继续原来的 WS。频繁导航的嵌入页可能短暂中断同一画面中其他控件的操作。关闭当前标签自动回到前页也要更新代次。面板恢复时跟随宿主选择，仍可手动点选旧页。

Owner 多字符文本每段用一次浏览器编辑提交，不再逐个字符产生键盘事件。仍按 UTF-8 的 4096 字节上限分段，此旧版本把换行转成 Enter。当前版本的剪贴板粘贴已改用字面换行。尚未执行的分段同样要核对文档。单字符按键、快捷键及 Agent 的 type 路径不变。依靠逐字 keydown 处理粘贴的控件可能表现不同。

### 临时副本与修订版对照

下表是 Builder 上合成页面的实测。旧版为 `ca50ae2b`，修订代码为 `8b07cf66`。每个新场景在 Linux Edge 158、Playwright 1.49、回环分窗中分别跑无头和 Ozone 离屏有头。Owner 端均为无头。对照失败均退出 1，修订版退出 0。

| AHA2_VIEW_CHECKS | 旧版观察 | 修订版断言与结果 |
| --- | --- | --- |
| stale-key、stale-key-http | 顶层同址重载，WS 中断，旧图已隐藏，新图未解码，HTTP 发出代次 0 的 q，新页收到 q、w。纯 HTTP 保留代次 3，宿主拒绝 q | 暂扣新图解码时仍看得到旧蓝色标记，未发送 q。绿色新图显示后只收到 w |
| iframe、iframe-http | 单独重载 iframe，WS 和 HTTP 下新按钮各误收一次，下一击累计两次 | 旧手势零提交，下一击一次 |
| queued-key、queued-key-http | WS 的 q 已排队，iframe 替换后仍写入新页 | 在宿主串行写入处阻塞，确认输入抵达，再重载。两条通道均仅收到新 w |
| paste、paste-http | 160 个合成字符触发首次 input 导航。A 首次记录 1，B 收到 158，两种通道相同 | A 一次收到 160，B 收到 0。给 B 正常粘贴 160 个中文字符，再合成“中文”，逐字核对一致 |
| paste-long、paste-long-http | 补充分段边界 | 粘贴 8192 个 ASCII 字符，A 收到首段 4096，B 收到 0 |
| resume-switch | 面板恢复时扣住首帧，宿主切到 B，面板仍请求激活 A 一次 | 自动激活 A 零次，A/B 点击 0/1。明确点选 A 发一次激活 |
| restore-http | A 的点击延后到 B 关闭时送达，A 代次 3→3，误收一次 | 代次 3→4，旧点击 0，新画面后一击 1 |
| late-frame | 暂扣已采集的 HTTP JPEG，5 秒等不到新文档画面 | WS 重试独立于 HTTP 返回，新页先显示，迟到截图不能覆盖它，新按键一次 |
| still-timeout | 注入一次可选 PNG 超时 | 已有画面的健康连接继续发送活动帧和下一张 PNG |

### Windows 结果如何判读

1284 在旧版 `ca50ae2b` 上用 Windows 私有桌面、Edge 160.0.4443.27、Node 22.23.5、Playwright 1.49、DPR 1 跑了 26 次，16 次退出 0，10 次退出 1，含两次 300 ms 预期负例。请保留每次首测结果，并按下面的阶段分开计。

- 有头首次 host-switch 在授权阶段就遇到 launchPersistentContext 超过 45 秒、HTTP 502，未进页面。新 Profile 复跑通过。宿主两种模式各 2/2 通过。
- 无头 document 通过。有头两次在旧版第 1105 行等新图蓝色标记 5 秒超时，同时出现 page.screenshot 5 秒超时。第一次尚未松开 click，第二次 click 旧事件为零且下一击一次，随后卡在 drag 松手前。两次都没进入 unpainted，也没完成整组断言。late-frame 验证了一种会阻塞重连的机制，尚不能确定它解释了 Windows 上的全部超时。
- 完整模式 10 轮的 socket 和 PNG 全过，input 通过 5 轮。两种模式 70 ms 首次都在旧版第 290 行等宽度 970 超时，复跑通过。有头 0 ms 首轮和无头 0 ms 复跑宽度已达 970，但 450 ms 后第 296 行 tab.view 为空。无头 0 ms 首轮在第 308 行触控中心断言失败，未保留偏移量。有头 0 ms 复跑和两边 300 ms 输入通过。
- 新夹具分别打印 resize 即时视口、超时或 450 ms 检查时的视口与图像尺寸、流状态、最近 WS 帧的序号和代次、85% 缩放触控坐标。中心仍要求 485±2、305±2。不要用 Linux 的成功替代这些 Windows 复验。

### Linux 回环结果

每组 20 次点击。滚动 100 次，每次 48 px，间隔目标 50 ms。图片字节含 WS 二进制消息头，不含 TCP/TLS 开销。DPR 1，宿主无头 1280×800，离屏有头 1272×769。同机同时运行其他定向回归，数据仅用于检查回归。

| 模式及额外滚轮延迟 | 点击 P50/P95 ms | FPS | 静止 4 秒 / 活动 5 秒 B | +1 秒 / 最终 px | 末次滚动相对停手 | 退出码 |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| 无头 0 ms | 49/50 | 11.8 | 0 / 9,236,390 | 4800 / 4800 | +28 ms | 0 |
| 无头 70 ms | 48/49 | 11.2 | 0 / 8,937,242 | 4800 / 4800 | +377 ms | 0 |
| 无头 300 ms | 49/80 | 2.8 | 0 / 3,623,104 | 4416 / 4800 | +1606 ms | 1 |
| 离屏有头 0 ms | 48/63 | 12.0 | 0 / 8,956,430 | 4800 / 4800 | +22 ms | 0 |
| 离屏有头 70 ms | 49/66 | 11.2 | 0 / 8,663,705 | 4800 / 4800 | +373 ms | 0 |
| 离屏有头 300 ms | 49/63 | 3.0 | 0 / 3,650,593 | 4320 / 4800 | +1458 ms | 1 |

六组 socket、PNG、input 均通过，触控实收 485、305。两次退出 1 均仅因 300 ms 负例未在 1 秒达标。Windows 请使用下方更新后的复验循环。

Builder 复跑时先按下文命令构建 Web、指定完整 Edge 及 Playwright 路径，使用本轮新建临时目录。Go 定向、race、vet、Web 29 项及两个面板脚本退出 0，宿主 103 项通过，跳过 Windows 原生进程锁 1 项。真实回环另跑以下场景。独占 drag-targets、分窗 DPR 2 的 only、旧宿主 b131e8cd 双击分别单测通过。

```sh
unset DISPLAY WAYLAND_DISPLAY AHA2_VIEW_LEGACY_HOST
export AHA2_CHROMIUM_OZONE=1 AHA2_BROWSER_VIEW_TEST=1 AHA2_VIEW_WINDOW=1 AHA2_VIEW_DPR=0
view_test() {
  go test "$@" -p 8 -parallel 8 ./internal/httpapi -run '^TestBrowserViewReal$' -count=1 -v
}
for h in 0 1; do
  export AHA2_CHROMIUM_HEADED=$h
  for mode in paste paste-http paste-long paste-long-http stale-key stale-key-http iframe iframe-http queued-key queued-key-http resume-switch restore-http late-frame still-timeout document document-http host-switch cancel resize-http handoff handoff-late only; do
    AHA2_VIEW_CHECKS=$mode view_test
    echo "$h $mode exit=$?"
  done
  for d in 0 70 300; do
    AHA2_VIEW_CHECKS=1 AHA2_VIEW_WHEEL_DELAY_MS=$d view_test
    echo "$h delay=$d exit=$?"
  done
done
export AHA2_CHROMIUM_HEADED=0
for mode in queued-key paste-http; do AHA2_VIEW_CHECKS=$mode view_test -race; done
for mode in wheel regions http-overflow drag drag-disconnect; do AHA2_VIEW_CHECKS=$mode view_test; done
AHA2_VIEW_WINDOW=0 AHA2_VIEW_CHECKS=drag-targets view_test
AHA2_VIEW_DPR=2 AHA2_VIEW_CHECKS=only view_test
```

## 从 0bf64c64 开始的同窗切页和跨文档输入复验

宿主在同一原生窗口切换活动页时关闭旧流，旧连接和旧页 HTTP 输入均不能继续控制。任务分窗仍逐次核对页面和原生窗口 ID。独占 Profile 的多个原生窗口分开处理。同窗多个标签都报告 visible 时按宿主记录的选择判断。只有唯一可见页且原页明确隐藏时，才据此跟随窗口内的手动切换。面板发现已显示的标签转入后台，会清掉旧画面和待发输入并同步标签，不再自动把旧页切回前台。

顶层导航会使旧画面、待用截图和 WS 连接失效，即使标签、地址、尺寸都不变。HTTP 使用 `X-AHA2-Document` 携带宿主分配的页面代次，后续输入随同原代次发送，宿主在操作执行前检查。面板在首次看到不同代次或不同视口时取消未完成的手势。WS 重新接通时保留 HTTP 写入顺序，不把按住的旧手势换到另一个文档提交。旧宿主没有页面代次，不能提供同样的 HTTP 保护，复测请使用配套的 Web、Go 和宿主。顶层导航通知可能包含站内历史记录变更，此时也会保守停流并重新连接。

### Windows 复验入口（含 d8bcd7d9 后的修订）

原生窗口专项只在独立私有测试桌面运行。下面的原生窗口循环假定测试显示器为 DPR 1，实际为 DPR 2 时在该循环开始前把 AHA2_VIEW_DPR 设为 2。原生模式按测试窗边框换算目标外框尺寸，不会更改系统缩放。

先按下文「复测方法」准备专用环境、临时目录和浏览器路径，重新构建候选，分别在私有测试桌面上设 `AHA2_CHROMIUM_HEADED` 为 0 和 1。不要设置 Linux 专用的 Ozone 选项。每轮保留首次启动结果、宿主实际模式、视口、DPR、测试名和退出码。交叉编译的测试程序可用下文「既有场景与代理配置」中带引号的 `-test.run` 方式运行。

```powershell
$env:AHA2_PLAYWRIGHT_MODULE = $pw
$env:AHA2_VIEW_LEGACY_HOST = $null
$env:AHA2_CAPTURE_PROBE = "0"
$env:AHA2_BROWSER_VIEW_TEST = "1"
$env:AHA2_VIEW_DPR = "0"
$env:AHA2_VIEW_WHEEL_DELAY_MS = "0"
$cases = @(
    "layer-slot", "layer-slot-http", "layer-number", "layer-number-http",
    "layer-text", "layer-text-http", "layer-border", "layer-border-http",
    "layer-queued", "layer-queued-http", "cells-early", "cells-early-http",
    "cells-covered", "cells-covered-http",
    "occlusion", "occlusion-http", "occlusion-nested", "occlusion-nested-http",
    "occlusion-middle", "occlusion-middle-http", "occlusion-transparent", "occlusion-transparent-http",
    "occlusion-queued", "occlusion-queued-http", "occlusion-parts", "occlusion-parts-http",
    "occlusion-sandbox", "occlusion-sandbox-http",
    "same-pixels", "same-pixels-http", "same-pixels-queued", "same-pixels-queued-http",
    "number", "number-http", "number-queued", "number-queued-http",
    "host-switch", "document", "document-http", "resize-http", "cancel", "drag-targets",
    "stale-key", "stale-key-http", "iframe", "iframe-http", "queued-key", "queued-key-http",
    "paste", "paste-http", "paste-long", "paste-long-http", "restore-http",
    "multiline", "multiline-http", "cells", "cells-http", "paste-targets", "paste-targets-http",
    "paste-focus", "paste-focus-http",
    "queued-paste", "queued-paste-http", "delayed-paste", "delayed-paste-http",
    "queued-short", "queued-short-http", "queued-next", "queued-next-http",
    "queued-roundtrip", "queued-roundtrip-http", "queued-clone", "queued-clone-http",
    "queued-bound", "queued-bound-http", "queued-child", "queued-child-http",
    "shadow-paste", "shadow-paste-http", "shadow-nested", "shadow-nested-http",
    "shadow-focus", "shadow-focus-http", "paste-unknown", "paste-unknown-http",
    "parent", "parent-http", "refocus", "refocus-http", "replace", "replace-http",
    "parent-click", "parent-click-http", "churn", "churn-http", "late-frame-http",
    "resume-first", "resume-paused", "resume-paused-http", "resume-switch",
    "late-frame", "still-timeout", "handoff", "handoff-late"
)
foreach ($check in $cases) {
    $env:AHA2_VIEW_WINDOW = if ($check -in @("drag-targets", "paste-targets", "paste-targets-http")) { "0" } else { "1" }
    $env:AHA2_VIEW_CHECKS = $check
    go test -p 8 -parallel 8 ./internal/httpapi -run '^TestBrowserViewReal$' -count=1 -v
    Write-Output "check=$check exit=$LASTEXITCODE"
}
$env:AHA2_VIEW_WINDOW = "1"
$env:AHA2_VIEW_CHECKS = "1"
foreach ($delay in @("0", "70", "300")) {
    $env:AHA2_VIEW_WHEEL_DELAY_MS = $delay
    go test -p 8 -parallel 8 ./internal/httpapi -run '^TestBrowserViewReal$' -count=1 -v
    Write-Output "delay=$delay exit=$LASTEXITCODE"
}
$env:AHA2_VIEW_WHEEL_DELAY_MS = "0"
if ($env:AHA2_CHROMIUM_HEADED -eq "1") {
    foreach ($case in @("resize-native", "resize-native-overlap")) {
        $env:AHA2_VIEW_CHECKS = $case
        go test -p 8 -parallel 8 ./internal/httpapi -run '^TestBrowserViewReal$' -count=1 -v
        Write-Output "native=$case exit=$LASTEXITCODE"
    }
}
$env:AHA2_VIEW_DPR = "2"
$env:AHA2_VIEW_CHECKS = "resize-overlap"
go test -p 8 -parallel 8 ./internal/httpapi -run '^TestBrowserViewReal$' -count=1 -v
Write-Output "DPR2 overlap exit=$LASTEXITCODE"
$env:AHA2_VIEW_CHECKS = "only"
foreach ($round in 1..4) {
    go test -p 8 -parallel 8 ./internal/httpapi -run '^TestBrowserViewReal$' -count=1 -v
    Write-Output "DPR2 round=$round exit=$LASTEXITCODE"
}
$env:AHA2_VIEW_DPR = "0"
$env:AHA2_PLAYWRIGHT_MODULE = ([uri]$pw).AbsoluteUri
node --test --test-concurrency=8 --test-name-pattern="reject partial mouse gestures|shared windows isolate" browser-host/real-chromium.test.mjs
```

- `host-switch` 在面板按住时从宿主侧打开新标签，要求旧流退出、面板自动跟随且没有发请求重新激活旧页。松手两页均无点击。再实际点击新页、从面板切回并点击旧页，各执行一次。宿主两项测试另核同窗切页后 5 秒内旧流清除、旧流和旧页输入拒绝、新页及另一授权窗口仍能实际操作。
- `document` 和 `document-http` 分别测 WS 和纯 HTTP。相同 URL 原地重载，分别测试点击、拖放和暂扣新画面的松手。三次旧手势均不得触发新文档事件，之后真实点击各产生一次按下和一次点击。
- `resize-http` 纯 HTTP 按住，先等面板显示 970×610，再恢复原尺寸，松手后下层按钮计数必须为零，下一击为一。与完整模式 `1` 中的 WS 尺寸更新时限分开记录。
- `cancel` 核对 iframe 和顶层两轮均回到原业务页。`drag-targets` 核对面板主动切页及撤销。不要用其中一项代替宿主直接切页测试。

### 旧版对照及限制

在原树保持不动期间，从 main `b131e8cd`、上一候选 `81bcd8d9`、本轮基线 `0bf64c64` 分别导出临时副本，使用相同合成回环页和同址重载探针。三版均可把松手变成新文档点击。main 和本轮基线还触发了原生 drop，上一候选这次未触发 drop。main 只有 HTTP 预览，不能用于比较 WS 回收。本轮基线还复现了 HTTP 尺寸先变后恢复时的误点。

Linux 上首次离屏探针没有指定窗口尺寸，未正常取得首帧或元素引用。固定 Ozone 窗口 1280×900 后，实际 headed 视口 1272×769。两个旧候选在同窗三个标签均 visible 时都未通过 5 秒停流断言，无头通过。本轮基线的面板主动切换通过。另一次有头分窗 cancel 中，移除 iframe 后开始页报告 focused，宿主却仍选中业务页，下一条连接错误地连到了开始页。

1284 在 `0bf64c64` 上报告 Windows 首次有头冷启动 45 秒超时、授权 502，尚未进入页面。另有有头 300 ms 和无头 70 ms 对照中，远端已变为 970×610，面板 5 秒内没有更新。两个异常均保留原时限，原因未定。Linux 离屏结果不能替代 Windows 复测，HTTP 手势失效检查通过也不能证明 WS 尺寸异常已经消失。

### Builder 修订版实测

生产代码 `75dbcdb4` 和回归入口 `e7dd282c`。Linux Edge 158.0.4370.45、Playwright 1.49.0、临时 Profile、127.0.0.1。Owner 端无头。宿主实测 headless 1280×800 和 Ozone 离屏 headed 1272×769，DPR 1。上面六项定向检查在两种模式下共 12 次均通过，宿主同窗切页与跨窗隔离两种模式均通过。旧手势没有在新文档产生 pointerdown、click、dragstart 或 drop。新的一击均只产生一次按下和点击。

| 模式及额外滚轮延迟 | 点击 P50/P95 ms，20 次 | FPS | 静止 4 秒 / 活动 5 秒图片 B | +1 秒 / 最终 px | 末次滚动相对停手 | 退出码 |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| 无头，0 ms | 48/50 | 12.0 | 0 / 9,235,651 | 4800 / 4800 | +31 ms | 0 |
| 无头，70 ms | 49/50 | 11.6 | 0 / 9,080,486 | 4800 / 4800 | +395 ms | 0 |
| 离屏有头，300 ms | 48/50 | 3.0 | 0 / 3,650,473 | 4272 / 4800 | +1358 ms | 1 |

三组 socket、PNG 和 input 均通过，包括 970×610 的尺寸更新。300 ms 组只有原来的 1 秒滚动门槛失败。以下命令在配置好上述环境的仓库根目录执行，除该反例外均退出 0。Web 相关单测 29 项通过。宿主 103 项通过，跳过 Windows 专属进程锁 1 项。真实面板夹具单独启用。

```sh
npm --prefix web run build
node --test --test-concurrency=8 web/tests/browser*.test.mjs
AHA_BROWSER_EXECUTABLE="$AHA2_CHROMIUM_EXECUTABLE" node web/tests/browser_targets_split.browser.mjs
node web/tests/browser_task_panel.browser.mjs
node --test --test-concurrency=8 browser-host/*.test.mjs
go vet -p 8 ./internal/browser/... ./internal/httpapi
checks='BrowserStream|BrowserView|BrowserTabFrame|HTTPHostFrame|OwnerActions|TabFrame|BrowserWindow|BrowserShared|OwnerBrowser|PageAction'
go test -p 8 -parallel 8 ./internal/browser ./internal/httpapi -run "$checks"
go test -race -p 8 -parallel 8 ./internal/browser ./internal/httpapi -run "$checks"
unset DISPLAY WAYLAND_DISPLAY
export AHA2_CHROMIUM_OZONE=1 AHA2_BROWSER_VIEW_TEST=1
for h in 0 1; do
  export AHA2_CHROMIUM_HEADED=$h
  node --test --test-concurrency=8 --test-name-pattern='reject partial|shared windows isolate' browser-host/real-chromium.test.mjs
  for mode in document document-http resize-http host-switch cancel drag-targets; do
    window=1
    if [ "$mode" = drag-targets ]; then window=0; fi
    AHA2_VIEW_WINDOW=$window AHA2_VIEW_CHECKS=$mode go test -p 8 -parallel 8 ./internal/httpapi -run '^TestBrowserViewReal$' -count=1 -v
  done
done
export AHA2_VIEW_WINDOW=1
for mode in document-http host-switch; do
  AHA2_VIEW_CHECKS=$mode go test -race -p 8 -parallel 8 ./internal/httpapi -run '^TestBrowserViewReal$' -count=1 -v
done
for spec in 0-0 0-70 1-300; do
  AHA2_CHROMIUM_HEADED=${spec%-*} AHA2_VIEW_WHEEL_DELAY_MS=${spec#*-} AHA2_VIEW_CHECKS=1 go test -p 8 -parallel 8 ./internal/httpapi -run '^TestBrowserViewReal$' -count=1 -v
done
```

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

## 既有场景与代理配置

直连 WebSocket 按实际 TLS、Host 和端口核对 Origin。代理在前端终止 TLS 时，请保留对外 Host 和非默认端口，启动 AHA 前设置 `AHA2_BROWSER_EXTERNAL_ORIGIN=https://proxy.example:9443`，替换为唯一实际对外来源。设置后仅该 HTTPS 来源能开流。后端 HTTP 监听应限制为可信代理可访问。转发头和终端的外部来源设置不参与浏览器鉴权。未配置的 TLS 终止代理会回退到 HTTP 接口。

先执行上文的 PowerShell 环境准备和 Web 构建。在独立 Windows 测试桌面，分别用 `AHA2_CHROMIUM_HEADED=0` 和 `1` 跑下面这组。Owner 面板本身始终无头。实际模式、尺寸、DPR 以宿主输出为准，每次保留各模式的退出码和结果。若使用预编译的 Windows 测试程序，从仓库的 `internal/httpapi` 目录执行 `& $exe '-test.v' '-test.run' '^TestBrowserViewReal$' '-test.count=1' '-test.parallel=8'`。

```powershell
$env:AHA2_BROWSER_VIEW_TEST = "1"
$env:AHA2_CAPTURE_PROBE = "0"
$env:AHA2_PLAYWRIGHT_MODULE = $pw
$env:AHA2_VIEW_LEGACY_HOST = $null
$env:AHA2_VIEW_DPR = "0"
$env:AHA2_VIEW_WHEEL_DELAY_MS = "0"
$env:AHA2_VIEW_WINDOW = "1"
foreach ($check in @("cancel", "regions", "handoff", "handoff-late", "wheel", "1")) {
    $env:AHA2_VIEW_CHECKS = $check
    go test -p 8 -parallel 8 ./internal/httpapi -run '^TestBrowserViewReal$' -count=1 -v
    Write-Output "check=$check exit=$LASTEXITCODE"
}
$env:AHA2_VIEW_CHECKS = "only"
$env:AHA2_VIEW_DPR = "2"
go test -p 8 -parallel 8 ./internal/httpapi -run '^TestBrowserViewReal$' -count=1 -v
```

- `1` 测 20 次点击与滚动，单列 scroll、socket、PNG、input 结果。停手后 1 秒只取一次 scrollY，同时用于日志和 4800 px 断言。之后最多观察到停手后 15 秒，要求距离达标、队列清空且最后一次 scroll 已过去至少 500 ms。即使最终到达，错过 1 秒目标仍然失败。静止 PNG 只数连续滚动之前收到的帧。滚动断言失败也会执行输入检查。独占对照只需把 `AHA2_VIEW_WINDOW` 改为 `0`。
- `cancel` 对 iframe 和顶层捕获指针的按钮分别按下并让面板失焦。在本地抬起前核对远端没有收到按下、释放或点击，捕获与 :active 均为空。下一次正常点击时，普通 onclick 和预注册的 window 捕获阶段点击处理应各一次。
- `regions` 从两个独立区域各 4000 px 开始，连续向左区发 6 × +1000，紧接着向右区发 3 × −800。分别核对目标、方向、增量、顺序和终点，再测 4 个在途、64 个待发及溢出后清空。
- `handoff` 延迟 WS 首条握手消息，让 HTTP 的 b 在首帧后才返回。只截住发送 z 的那个连接上对应序号的确认。核对页面已出现 ab中文cz、待发为零且仅 z 未确认，然后断线。重连时立即按 d，HTTP 和 WS 均可投递。最终文本和页面 input 事件拼接结果应同为 ab中文czd。
- `handoff-late` 另将 c 的确认扣到 z 发出并执行后才交给面板。检查 beforeRelease 中有两个未确认输入，交回 c 后 cut 中只有一个。日志 synthetic handoff 中 WS 项依次为测试连接编号、输入序号、合成文本，HTTP 单独标识。sent 和 confirmed 记录发送和放行的确认，held 记录暂扣项，executed 记录目标页实际输入。
- `wheel` 暂扣四个真实输入回执，正向、反向、再正向滚动，随后切换标签再放出旧回执，检查旧滚动和按键不串页。`only` 只做原有输入、缩放与恢复检查，不能代替滚动和静止 PNG 检查。
- 复测旧宿主时，在独立临时目录用 `git archive --format=tar -o "$work/old.tar" b131e8cd979c2200abf9f04fe536778762b201b8 browser-host` 和 `tar -xf "$work/old.tar" -C $work` 提取旧代码。设置 `$env:AHA2_VIEW_LEGACY_HOST = Join-Path $work "browser-host/server.mjs"`，独占、默认 DPR 运行同一 Go 测试。夹具断言只发一个 double_click，页面收到两个 click 和一个 dblclick。复测后清空该变量。

### 滚动数据怎么看

`raw` 为面板收到的滚轮输入，`sent` 为实际交给 WS 或 HTTP 的增量，`ack` 为回执对应的增量，`host` 为宿主完成的 mouse.wheel，`received` 为目标页面收到的 wheel，`y` 为实际 scrollY。每段分别记录正向与反向像素，净位移等于 positive 减 negative。`queued` 是接收但尚未发出的绝对像素数，`outstanding` 是已发出但未确认的绝对像素数，Max 后缀为峰值。`merged` 统计本序列中超过单次 48 px 的分发次数。各段采样跨进程，读数可能相差一次分发，最终按像素总量核对。时间分别相对于 5 秒循环结束和 Owner 最后一次滚轮事件，负值表示循环结束前已经停止滚动。

分窗曾为每次归属检查新建 CDP 连接。修订后沿用当前页的推流连接，每次仍重查目标 ID 和原生窗口 ID。面板只合并同一位置、视口不变、分量不反向且不超过单次上限的相邻待发增量，保留按键和释放顺序。测试输入仍为 100 × 48 px，每 50 ms 一次。

## 从 81bcd8d9 开始的取消与过载复验

本轮选用松手时提交完整手势。远端只会收到操作完成的意图。Go 和宿主拒绝单独的 `down`、`down2`、`move`、`up`。旧面板仍发送这些动作时应刷新到配套的 Web 版本。Agent 的操作集合不变。

### Windows 定向步骤

在上方准备的独立测试桌面和临时目录中执行。分别设 `AHA2_CHROMIUM_HEADED` 为 0 和 1，记录实际模式、分辨率、DPR、每项首次结果及退出码。保留 45 秒启动超时。由于要在撤销后核对两个原页面，只有 `drag-targets` 使用独占窗口。完成正常组后再测每次额外延迟 70 ms 和 300 ms 的滚轮对照。

```powershell
$env:AHA2_BROWSER_VIEW_TEST = "1"
$env:AHA2_PLAYWRIGHT_MODULE = $pw
$env:AHA2_CAPTURE_PROBE = "0"
$env:AHA2_VIEW_LEGACY_HOST = $null
$env:AHA2_VIEW_WHEEL_DELAY_MS = "0"
foreach ($check in @("drag", "drag-disconnect", "cancel", "drag-targets", "http-overflow", "regions", "wheel", "handoff", "handoff-late", "only", "1")) {
    $env:AHA2_VIEW_WINDOW = if ($check -eq "drag-targets") { "0" } else { "1" }
    $env:AHA2_VIEW_DPR = if ($check -eq "only") { "2" } else { "0" }
    $env:AHA2_VIEW_CHECKS = $check
    go test -p 8 -parallel 8 ./internal/httpapi -run '^TestBrowserViewReal$' -count=1 -v
    Write-Output "check=$check exit=$LASTEXITCODE"
}
foreach ($delay in @("70", "300")) {
    $env:AHA2_VIEW_WHEEL_DELAY_MS = $delay
    go test -p 8 -parallel 8 ./internal/httpapi -run '^TestBrowserViewReal$' -count=1 -v
    Write-Output "wheel delay=$delay exit=$LASTEXITCODE"
}
$env:AHA2_VIEW_WHEEL_DELAY_MS = "0"
$env:AHA2_PLAYWRIGHT_MODULE = ([uri]$pw).AbsoluteUri
node --test --test-concurrency=8 --test-name-pattern="reject partial mouse gestures|shared windows isolate" browser-host/real-chromium.test.mjs
```

- `drag` 和 `drag-disconnect` 分别触发面板失焦与宿主断流。本地按住时经过可放置区域，等新连接绘制后才松手。三种页面分别依赖文档级 pointerup、显式捕获与可信 pointerup、原生 HTML 拖放。核对无残留按压、零 click/drop、悬停只进入 hover、下一击执行一次。随后放行完整拖动，原生 dragstart、drop、dragend 应各一次。
- `drag-targets` 在本地按住时切换页面或撤销独占授权，松手后检查源页和目标页的实际事件记录。
- `http-overflow` 先强制纯 HTTP，在首笔已执行后扣住回复，用交替坐标填满 64 个待发槽。再发一笔，待发应立刻归零，保留唯一的在途请求并显示提示。放行后核对 1 次请求和 48 px，新输入到 96 px。再次压满并切页，模拟旧回执迟到报错，核对请求数、滚动位置与控制模式。最后恢复 WS，确认没有额外 HTTP 重放。
- `regions` 仍需按区核对 10000 / 1600。`1` 仍要求 1 秒读数和最终稳定值均为 4800 px。300 ms 是压力反例，须分别报告滚动、PNG、输入的结果。

### Builder 本轮验证

生产代码 `6697f3f8`，端到端夹具 `bb0ff665`。Linux、Edge 158.0.4370.45、Playwright 1.49.0、临时 Profile 和回环，实际 headless。旧版 `81bcd8d9` 先跑新增断言，`drag`、`drag-disconnect`、`http-overflow` 均退出 1。两类文档拖动取消后仍处于按下状态，重连悬停继续增加移动次数。原生拖放记录到一次 dragstart、零次 dragend，下一击未触发 click。HTTP 放行后执行了 65 次请求，位置从预期的 48 px 变成 3120 px。

修订后失焦和断流测试中，未完成的手势均未在目标页产生按下、click 或 drop，实际悬停不再延续拖动。下一次点击执行一次，完整拖放的 dragstart、drop、dragend 各一次。HTTP 过载后的实测为 1 次请求、48 px，下一笔恢复到 96 px。第二次过载后切页并放行旧失败回执，旧页共 3 笔到 144 px，新页 1 笔到 48 px，写入峰值 1。WS 恢复后新页到 96 px，没有新增 HTTP 写。慢回执反向用例净位移 1248 px。两区各自收到 +6000、−2400，终点分别为 10000、1600。

下表为分窗默认 DPR 1、1280×800，20 次快速点击，100 次滚轮每次 48 px、目标间隔 50 ms。计时仍从面板按下开始，长按会增加相应的持有时间。所有组的 socket、静止 PNG 和输入检查均通过。

| 额外滚轮延迟 | 点击 P50/P95 ms | FPS | 静止 4 秒 / 活动 5 秒图片 B | +1 秒 / 最终 px | 最后滚动相对循环结束 | 退出码 |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| 0 | 48/50 | 12.2 | 0 / 9,235,830 | 4800 / 4800 | +28 ms | 0 |
| 70 ms | 48/50 | 11.6 | 0 / 9,079,328 | 4800 / 4800 | +359 ms | 0 |
| 300 ms | 48/50 | 3.0 | 0 / 3,765,907 | 4272 / 4800 | +1362 ms | 1 |

### 本轮验证命令

以下使用项目根目录和前述环境。除上表的 300 ms 压力反例外，修订版各命令退出 0。Web 单测 29 项通过。宿主 103 项通过，Linux 跳过 Windows 专属原生进程锁测试 1 项。常规 Go 测试默认跳过真实夹具，已另行启用执行。Windows 有头、无头和局域网需要独立复验。

```sh
npm --prefix web run build
node --test --test-concurrency=8 web/tests/browser*.test.mjs
AHA_BROWSER_EXECUTABLE="$AHA2_CHROMIUM_EXECUTABLE" node web/tests/browser_targets_split.browser.mjs
node web/tests/browser_task_panel.browser.mjs
node --test --test-concurrency=8 browser-host/*.test.mjs
go vet -p 8 ./internal/browser/... ./internal/httpapi
checks='BrowserStream|BrowserView|BrowserTabFrame|HTTPHostFrame|OwnerActions|TabFrame|BrowserWindow|BrowserShared|OwnerBrowser|PageAction'
go test -p 8 -parallel 8 ./internal/browser ./internal/httpapi -run "$checks"
go test -race -p 8 -parallel 8 ./internal/browser ./internal/httpapi -run "$checks"
export AHA2_BROWSER_VIEW_TEST=1 AHA2_VIEW_WINDOW=1
for check in drag drag-disconnect cancel regions wheel handoff handoff-late http-overflow; do
  AHA2_VIEW_CHECKS=$check go test -p 8 -parallel 8 ./internal/httpapi -run '^TestBrowserViewReal$' -count=1 -v
done
AHA2_VIEW_CHECKS=only AHA2_VIEW_DPR=2 go test -p 8 -parallel 8 ./internal/httpapi -run '^TestBrowserViewReal$' -count=1 -v
AHA2_VIEW_CHECKS=drag-targets AHA2_VIEW_WINDOW=0 go test -p 8 -parallel 8 ./internal/httpapi -run '^TestBrowserViewReal$' -count=1 -v
for check in http-overflow drag-disconnect; do
  AHA2_VIEW_CHECKS=$check go test -race -p 8 -parallel 8 ./internal/httpapi -run '^TestBrowserViewReal$' -count=1 -v
done
for delay in 0 70 300; do
  AHA2_VIEW_CHECKS=1 AHA2_VIEW_WHEEL_DELAY_MS=$delay go test -p 8 -parallel 8 ./internal/httpapi -run '^TestBrowserViewReal$' -count=1 -v
done
```

## 历史回环数据（11ac4fcc）

生产代码 `11ac4fcc`，Builder Linux、Edge 158、Playwright 1.49.0，实际 headless，DPR 1，1280×800，同机回环。下表每组 20 次点击，流量只计图片。三组的 scroll、socket、PNG、input 均通过，滚动前分别收到 20 张无损帧。

| 模式 | P50/P95 ms | FPS | 静止 4 秒 B | 活动 5 秒 B | +1 秒 / 最终 px | 末次滚动相对循环结束 |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| 分窗 | 49/50 | 12.2 | 0 | 8,950,689 | 4800 / 4800 | +45 ms |
| 独占 | 49/49 | 11.6 | 0 | 9,235,801 | 4800 / 4800 | +28 ms |
| 分窗，每次宿主滚轮额外延迟 70 ms | 49/50 | 11.4 | 0 | 9,079,341 | 4800 / 4800 | +380 ms |

模拟延迟用 `AHA2_VIEW_WHEEL_DELAY_MS=70`，其余同分窗 `1`。优化前的同机探针在 +1 秒时已发 3120 px，待发 1680 px，在途 192 px，页面到 2928 px，+4574 ms 才到 4800 px。优化后 100 次滚轮合并成 64 次分发，+1 秒时各段均为 4800 px，待发和在途均为零。独立慢回执测试的 50 次输入合成 7 次分发，各段正向 1824 px、反向 576 px，实际滚动 1248 px。以上模拟时间不能外推为 Windows 实测。

额外延迟 300 ms 的负例在 +1 秒只到 4272 px，另有 528 px 在途。+1379 ms 到 4800 px，因超过 1 秒目标而退出 1。socket、PNG、input 均另报通过。这个负例验证夹具仍会报错，也说明合并滚动不能消除所有延迟。

### 修订版验证命令

以下命令退出 0。Web 相关单测 29 项通过，宿主 102 项通过，Linux 跳过 Windows 专属进程锁测试。宿主与真实面板用 Edge 158，Web 入口切换夹具用完整 Edge，面板夹具用缓存的 Chromium headless shell。Go 常规测试跳过需要显式启用的真实浏览器测试，已另行启用执行。以下假定已配置 Playwright 路径、浏览器路径和本轮临时目录，且已清空旧宿主和模拟延迟开关。

```sh
npm --prefix web run build
node --test --test-concurrency=8 web/tests/browser*.test.mjs
node web/tests/browser_targets_split.browser.mjs
node web/tests/browser_task_panel.browser.mjs
node --test --test-concurrency=8 browser-host/*.test.mjs
go vet -p 8 ./internal/browser/... ./internal/httpapi ./cmd/aha
go test -p 8 -parallel 8 ./internal/browser ./internal/httpapi ./cmd/aha -run 'Browser|^TestHTTPHost|^TestHostManager|Action|Interact|TabFrame|Window'
go test -race -p 8 -parallel 8 ./internal/browser ./internal/httpapi ./cmd/aha -run 'Browser|^TestHTTPHost|^TestHostManager|Action|Interact|TabFrame|Window'
export AHA2_BROWSER_VIEW_TEST=1 AHA2_VIEW_WINDOW=1 AHA2_VIEW_DPR=0
for check in 1 handoff cancel wheel; do
  AHA2_VIEW_CHECKS=$check go test -p 8 -parallel 8 ./internal/httpapi -run '^TestBrowserViewReal$' -v -count=1
done
AHA2_VIEW_CHECKS=wheel go test -race -p 8 -parallel 8 ./internal/httpapi -run '^TestBrowserViewReal$' -v -count=1
AHA2_VIEW_CHECKS=only AHA2_VIEW_DPR=2 go test -p 8 -parallel 8 ./internal/httpapi -run '^TestBrowserViewReal$' -v -count=1
AHA2_VIEW_CHECKS=1 AHA2_VIEW_WINDOW=0 go test -p 8 -parallel 8 ./internal/httpapi -run '^TestBrowserViewReal$' -v -count=1
AHA2_VIEW_CHECKS=1 AHA2_VIEW_WHEEL_DELAY_MS=70 go test -p 8 -parallel 8 ./internal/httpapi -run '^TestBrowserViewReal$' -v -count=1
git archive b131e8cd979c2200abf9f04fe536778762b201b8 browser-host | tar -xf - -C "$TMPDIR"
AHA2_VIEW_LEGACY_HOST="$TMPDIR/browser-host/server.mjs" AHA2_VIEW_WINDOW=0 go test -p 8 -parallel 8 ./internal/httpapi -run '^TestBrowserViewReal$' -v -count=1
```

以上为历史候选记录。当前取消按下的实现和验收见上方从 81bcd8d9 开始的复验。

## 历史复验（f44bfe2c 至 81bcd8d9）

旧版在取消时才安装点击拦截，页面预先注册的 window 捕获监听已经先执行了一次。81bcd8d9 在 Chromium 上通过 CDP 在最后位置和视口外各报告一次无按键移动，让浏览器清除鼠标捕获和按压状态，不生成会导致 click 的原生 mouseReleased。随后只向原来捕获鼠标的控件补发 pointerup 和 mouseup。没有替换页面 API、拦截点击或保留定时过滤器。补发事件的 isTrusted 为 false。只接受可信事件的控件、封闭 Shadow DOM、渲染器无响应或文档被替换时，无法保证网页自身的拖动状态也会清除。已经由 pointerdown 触发的业务行为无法撤销。

旧版换区时只把左区前 4000 px 放入队列，剩余 2000 px 被记到右区。面板现在把整像素按原坐标和顺序立即分段入队，每轴每段最多 4000 px。只有相邻、位置与视口相同、方向一致的待发段才能合并。换区和反向时不转移前段的小数余量。

Windows 请先执行上方环境准备及复验循环，分别使用隔离桌面的 headed 和 headless，记录实际模式、视口、DPR 和每次退出码。保留首次结果。用下面的额外延迟对照检查原来的 1 秒门槛。

```powershell
$env:AHA2_VIEW_WINDOW = "1"
$env:AHA2_VIEW_DPR = "0"
$env:AHA2_VIEW_CHECKS = "1"
$env:AHA2_PLAYWRIGHT_MODULE = $pw
foreach ($delay in @("70", "300")) {
    $env:AHA2_VIEW_WHEEL_DELAY_MS = $delay
    go test -p 8 -parallel 8 ./internal/httpapi -run '^TestBrowserViewReal$' -count=1 -v
    Write-Output "wheel delay=$delay exit=$LASTEXITCODE"
}
$env:AHA2_VIEW_WHEEL_DELAY_MS = "0"
$env:AHA2_PLAYWRIGHT_MODULE = ([uri]$pw).AbsoluteUri
node --test --test-concurrency=8 --test-name-pattern="reject partial mouse gestures" browser-host/real-chromium.test.mjs
```

1284 在旧版 Windows Edge 160 私有桌面上复现过先截住 c 的确认，提前断开时 z 还没有执行。旧版另有一次冷启动 launchPersistentContext 超过 45 秒，授权返回 502，尚未进入页面。请把启动失败单列，保留原超时。本次 Builder 未复现冷启动问题，不能据此确定其成因。

### 本轮 Builder 结果

Linux Edge 158.0.4370.45，Playwright 1.49.0，独立临时 Profile，回环，实际 headless 分窗 1280×800 DPR 1。旧生产代码 `f44bfe2c` 上先加断言，`cancel` 和 `regions` 各退出 1。取消时两个文档内的普通点击计数为 0，预注册委托计数都为 1，后续正常点击时委托累计 2。左右区原终点为 8000 和 3600，右区收到了错误的 +1200。修订后两项均退出 0，取消后两类计数均为 0，下一次各 1。左右区各自只收到 +6000 和 −2400，终点 10000、1600。第 69 条不可合并输入触发过载保护，未突破 64 待发和 4 在途，断开后队列清空。

`handoff`、`handoff-late` 均记录连接 1 的中文、c、z 分别为序号 1、2、3。迟到对照先扣住 2、3，放行 2 后再断开。两次断开前均为 0 待发、0 在途 HTTP、1 个未确认 WS 输入。两次目标页均执行 a、b、中、文、c、z、d 各一次，d 分别走 HTTP 和第二个 WS。测试没有观察到重放或漏投。不能据此推断未经记录的那次 Windows 失败拦到了哪条回执。

| 额外滚轮延迟 | 停手 1 秒 / 最终 px | 最后滚动相对循环结束 | 点击 P50/P95 ms，20 次 | FPS | 静止 4 秒 / 活动 5 秒图片 B | 退出码 |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| 0 | 4800 / 4800 | +28 ms | 49 / 50 | 12.2 | 0 / 9,235,252 | 0 |
| 70 ms | 4800 / 4800 | +379 ms | 49 / 50 | 11.6 | 0 / 9,079,208 | 0 |
| 300 ms | 4272 / 4800 | +1361 ms | 49 / 65 | 3.0 | 0 / 3,765,907 | 1 |

300 ms 是刻意保留的反例，1 秒仍有 528 px 在途。三组均收到 20 张滚动前无损帧，socket、PNG、input 检查均通过。慢回执反向用例 50 次输入合成 7 次分发，正向 1824、反向 576，终点 1248，切页未串入旧输入。

以下命令在仓库根目录执行，先按前文准备浏览器和依赖。除上表的 300 ms 反例外均退出 0。Web 单测 29 项通过。宿主 103 项通过，跳过 Windows 专属原生进程锁测试 1 项。

```sh
npm --prefix web run build
node --test --test-concurrency=8 web/tests/browser*.test.mjs
node web/tests/browser_task_panel.browser.mjs
AHA_BROWSER_EXECUTABLE="$AHA2_CHROMIUM_EXECUTABLE" node web/tests/browser_targets_split.browser.mjs
node --test --test-concurrency=8 browser-host/*.test.mjs
go vet -p 8 ./internal/browser/... ./internal/httpapi
checks='BrowserStream|BrowserTabFrame|HTTPHostFrame|OwnerActions|TabFrame|BrowserWindow|BrowserShared|OwnerBrowser'
go test -p 8 -parallel 8 ./internal/browser ./internal/httpapi -run "$checks"
go test -race -p 8 -parallel 8 ./internal/browser ./internal/httpapi -run "$checks"
export AHA2_BROWSER_VIEW_TEST=1 AHA2_VIEW_WINDOW=1
for check in cancel regions handoff handoff-late wheel; do
  AHA2_VIEW_CHECKS=$check go test -p 8 -parallel 8 ./internal/httpapi -run '^TestBrowserViewReal$' -count=1 -v
done
AHA2_VIEW_CHECKS=only AHA2_VIEW_DPR=2 go test -p 8 -parallel 8 ./internal/httpapi -run '^TestBrowserViewReal$' -count=1 -v
AHA2_VIEW_CHECKS=handoff-late go test -race -p 8 -parallel 8 ./internal/httpapi -run '^TestBrowserViewReal$' -count=1 -v
for delay in 0 70 300; do
  AHA2_VIEW_CHECKS=1 AHA2_VIEW_WHEEL_DELAY_MS=$delay go test -p 8 -parallel 8 ./internal/httpapi -run '^TestBrowserViewReal$' -count=1 -v
done
```

## 首轮 Builder 实测记录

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

## 首轮验证命令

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
