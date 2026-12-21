# 共享浏览器 POC（milestone 1）

日期：2026-11-17
范围：AHA2 浏览器 profile 资源、会话生命周期、Task 授权、Browser host、Web 入口。

## 1. 设计落点（v2）

| 对象 | 实现 |
| --- | --- |
| Profile | `browser_profiles`；只存逻辑 ID、名称、`browser_kind`（edge/chrome/chromium）、`host_id`、状态、`last_used_at`。真实用户数据目录由 host 解析，AHA 不保存、不返回。 |
| Session | `browser_sessions`；属于 profile，不归 Task。`starting/ready/auth_required/busy/closed/error`。 |
| Task 授权 | `browser_task_grants` 的 `shared_window` 在 v203 默认为 0。一个 Profile 可由一个任务独占，也可分给多个显式授权的任务各自使用独立窗口。 |
| Tab | `browser_tabs`；属于 session，记录当前持有者和 `host_tab_id` 用于枚举/画面/审计；分窗时额外校验 Task 和授权归属。 |
| Host | 独立 Node 进程 `browser-host/host.mjs`，Playwright persistent context + 用户选择的宿主浏览器；仅 loopback + Bearer token。AHA 启动时自动发现并拉起，随机端口 + 每次启动重新生成的短期 token；崩溃自动重启，AHA 停止时先请求 host 关闭会话再清理子进程。 |

同一 profile 单实例有三层约束：

1. host 的用户数据目录 `.aha2-host.lock`：锁文件带随机 owner token，只有 token
   匹配才允许删除；host 内按 profile 串行化 acquire/release；stale 锁的回收通过
   `.reclaim` 文件仲裁，只有回收者能删除，避免两个 host 进程互相删掉活锁；profile
   root 另有单实例锁，第二个 host 直接拒绝启动；
2. host 内存注册表（复用同一个持久上下文）；
3. SQLite 部分唯一索引 `browser_sessions(profile_id) WHERE state <> 'closed'`。

数据库不是唯一依据：host 窗口被 owner 关闭后，AHA 在下次状态读取/操作前通过
`GET /v1/profiles/{id}/session` 对齐，标记 `closed` 并撤销该会话的所有授权。

## 2. API（Owner 会话）

资源页：

- `GET/POST /api/v1/browser/profiles`
- `GET/PATCH/DELETE /api/v1/browser/profiles/{id}`
- `POST /api/v1/browser/profiles/{id}/login-window`：启动/复用所选浏览器；无头时返回短时 Owner 登录控制标识
- `GET/DELETE /api/v1/browser/profiles/{id}/session`
- `POST /api/v1/browser-sessions/{id}/close`
- `GET /api/v1/browser/host`：host 健康状态

### Owner 选择分窗共享

在每个任务的「共享」面板中，直接点「共享浏览器」，选好 Profile 后点「共享浏览器」授权。支持分窗的宿主默认使用分窗，旧宿主仍用独占。更换 Profile 时可先选好新配置，再关闭当前共享，最后明确开启新共享。切换面板标签不会改变授权。已有独占授权时先释放，再为各任务开分窗。分窗全部结束后才能切回独占或转交控制。

分窗使用同一宿主、同一持久浏览器上下文和一份用户数据目录。**各窗口共用网站登录状态。** 退出账号、切换账号、修改站点数据可能影响所有窗口。AHA 按窗口限制能列出和操作的页面，网站自身的跨窗口通信、服务端账号权限和桌面上的人工操作仍受浏览器和网站控制。需要账号隔离时请用不同的 Profile。请在独占登录流程中先完成登录。

- Owner 向 `POST /api/v1/tasks/{id}/browser-grants` 或别名 `/browser-sessions` 传 `shared_window: true`。未传或为 `false` 沿用独占。Task 仍只能持有一个 Profile。模式冲突返回 `browser_profile_in_use`。只有服务返回 `supports_windows` 时，面板才请求分窗。Owner 的 Profile 视图提供 `shared_windows` 计数，Agent 看不到其他持有者。
- 需要支持创建独立窗口、读取窗口及目标 ID 的 Chromium 系浏览器，以及配套新宿主。完整 Edge 的 Linux 新无头模式可用，传统 headless shell、缺失相关能力的浏览器或旧宿主不能保证分窗。无法验证时返回 `browser_window_unsupported`，不会改发独占授权或退化为普通标签。要在桌面看见这些窗口还需要宿主具备图形会话。
- 分窗初始页由 AHA 在宿主内提供。只有宿主为此授权创建的页面，以及能核对来源且仍在本窗口的弹出页可被操作。Owner 页面、无来源的原生新标签、移出窗口的标签和另起窗口的弹出页不会自动分给任务。标签列表、当前页、快照、画面、操作、文件收发只面向该授权。分窗不开放全局收藏夹或 Cookie 导入导出。
- 释放会关闭这个任务仍可核实归属的页面并清理其下载，保留其他窗口。最后一个受管页面关闭、到期、任务完成、失败或取消后停止授权。服务在状态刷新及后台每 15 秒核对宿主记录。断线时操作失败，待宿主可达后再核对。控制面重启可复用仍匹配的宿主会话和授权。宿主会话消失或换代时旧授权失效，须由 Owner 重新授权，不接管浏览器恢复出的页面。Owner 从资源页关闭整个会话会结束该 Profile 的所有窗口。

### 默认独占模式

- `POST/GET /api/v1/tasks/{id}/browser-grants`（别名 `/browser-sessions`）。一个
  Profile 同时只允许一个 active lease，一个 Task 也同时只持有一个 Profile lease。
  获取在 SQLite 事务内完成：同一 Task 对同一 Profile 的重复获取幂等复用原 lease
  （只刷新 capabilities/TTL），不会撤销重建；同一 Task 已持有另一个 Profile 时
  返回 409 `browser_task_profile_limit`，旧 lease 保留，必须先显式释放；其他 Task
  的未过期 lease 返回 409 `browser_profile_in_use`，不会静默抢占。schema v151 把唯一索引从
  `(task_id,profile_id)` 改为 `browser_task_grants(profile_id) WHERE revoked_at=''`，
  v203 把此索引限定为独占授权，增加分窗任务唯一索引与混用保护。
- `DELETE /api/v1/browser-grants/{id}`：释放控制。只撤销 lease，不关闭可见页面；
  其他 Task 之后可以获取。释放前必须先安装 released fence；host 不可达/超时时
  返回原错误码且 lease 保持 active，避免在 host 仍可能执行旧操作时虚报释放成功。
  只有 host 明确返回 `browser_session_not_found`（没有执行端）才允许仅撤销 DB。
- `POST /api/v1/browser/profiles/{id}/transfer`（Owner 会话）：显式把控制权转移给
  `{"task_id":"..."}`。Task Agent 没有这个端点，不能自行抢占。
- `GET /api/v1/tasks/{id}/browser`：Task 详情合并视图；持有 lease 时同步返回该
  Profile 当前全部 http(s) tab；Profile 列表会带占用 Task 的 id/title，供 Owner
  面板显示等待/转移入口。

租约 fencing：每次获取/转移/释放都会通过 host `POST /v1/profiles/{id}/fence`
用 CAS 安装新的 fence（旧值匹配才写入），持久 fence 身份就是 lease ID；所有
open/activate/navigate/close 都带 `<leaseID>|<operationDeadlineMs>`。host 为每个 session 维护读写门：
页面操作拿读槽并持有到副作用完成，fence 切换先立即失效旧 token，再拿写槽等待
在途操作；超时（默认 5s）返回 409 `browser_fence_timeout` 并恢复旧 fence，不能宣称
切换成功。mutation 开始前 host 先确认 token 在调用时仍然有效，并建立仅覆盖本次
`page.close()`/`goto()`/`bringToFront()` 的 operation hold：已获准操作不会在
Playwright 调用中途因原 expiry 到期而失败，也不需要事后重开页面或回滚 URL。
host 的持久 fence 身份固定为 lease ID；每次 mutation 另带
`<leaseID>|<operationDeadline>`，临时 deadline 不参与 fence 身份比较，因此同一
lease 的并发请求不会互相误报 `browser_fence_stale`。deadline 必须是非空 lease ID
后的有限正整数，且不超过 host 当前时间 + 5 分钟 + 30 秒时钟偏差；裸 lease ID、
`NaN`/`Infinity`、多个分隔符、负值、零、溢出或超上限都返回 4xx 且不会调用
Playwright。host 只把该值当作有上限的操作提示，不把它视为无限授权；旧
`<leaseID>@<expiry>` 兼容格式也执行同样的严格校验。
service 用带独立 `hold_id` 的 CAS 把 DB lease expiry 临时延长到当前操作预算：
同一 lease 的并发操作共享同一 hold；结束后只恢复该 `hold_id` 写入的 expiry。
owner 合法续租会清空 hold 身份并获胜，旧 hold 恢复不能覆盖新 TTL。续租失败在调用
Playwright 前返回 409 `browser_lease_hold_failed`；恢复 SQL 失败会记录审计并返回
500 `browser_lease_hold_release_failed`，hold deadline 固定、不会滚动，过期后可被
新的 owner 获取。hold 只保护已经开始的调用；切换后的暂停旧调用仍返回
`browser_fence_stale`，release/transfer 通过写槽等待且不会被无限阻塞。读操作仍
每步重新鉴权。

### 标签页操作

Owner 与 Agent 经过同一服务层。分窗时须同时匹配会话、任务和授权。

- `POST /api/v1/browser-grants/{id}/tabs`：打开新 tab
- `POST /api/v1/browser-grants/{id}/tabs/current`：返回当前活动页（并同步 tab 列表）
- `POST /api/v1/browser-grants/{id}/tabs/{tab}/activate`：切换/激活 tab
- `POST /api/v1/browser-grants/{id}/tabs/{tab}/navigate`
- `GET /api/v1/browser-grants/{id}/tabs/{tab}/snapshot`
- `GET /api/v1/browser-grants/{id}/tabs/{tab}/frame`：只读 JPEG 预览（2–5 fps，
  页面不变时自动降帧）。帧不落盘、不写审计正文，关闭面板即停止拉取。响应头
  `X-AHA2-Viewport-Width/Height` 给出与这张图同一时刻的 CSS 页面 viewport。
- `POST /api/v1/browser-grants/{id}/tabs/{tab}/actions`：Owner Web 页面输入。
  与会话/CSRF 登录态绑定，复用同一 grant、`interact` 能力、对应模式的授权、
  fence、host `inputSlot` 串行和审计通道；动作集比 Agent 多
  `context_click`（右键）、`text`（在当前焦点连续输入，不重新点击）和 `drag`。
- `DELETE /api/v1/browser-grants/{id}/tabs/{tab}`：关闭任意 tab（包括 Owner 手动
  打开的页面），origin 仅作展示标签。
- `GET /api/v1/browser-grants/{id}/bookmarks`：读取该 Profile 的浏览器收藏夹，
  只返回 title/url/folder，不返回文件路径。

`GET /api/v1/browser-grants/{id}/tabs` 和 Task 视图会调用 host
`GET /v1/profiles/{id}/tabs?session_id=`，完整枚举窗口当前的 http(s) 页面
（不再截断到固定条数，页面元数据有界并发读取），再同步进
`browser_tabs`：独占时新发现的页面标记 `origin=owner`，分窗内核实归属的页面标记 `agent`，已有 AHA 页面保留 `agent`。
`devtools://`、`edge://`、`chrome://`、`about:` 会被过滤。宿主每次读取标签列表时
也会检查浏览器上下文，内部页面导航到 http(s) 后即可显示。标签列表读取失败时，
面板保留同一授权下已显示的标签，等下次同步确认页面是否存在。
获取独占控制后，若读到的列表没有任何 http(s) 页面，面板会自动打开一次
`https://aha2.invalid/browser-newtab`。点击“＋”也会打开它。宿主在 Chromium 内
提供这个静态搜索页，无需 DNS、回环服务或 Owner Web 地址。原先的
`/browser-newtab` Web 路由仍可直接访问。
schema v150 的 `browser_tabs(session_id, host_tab_id) WHERE host_tab_id <> ''`
唯一索引保留，迁移会去重旧行；它只防止同一 host 页面出现重复记录，不阻止当前
独占 Task 操作 Owner 手动打开的页面。

独占模式下 host 收藏夹读取 `<profile>/Default/Bookmarks`，只解析
`bookmark_bar/other/synced` 下的 title/url/folder，最多 500 条、深度 8；文件不存在
时返回空列表。读取前用 lstat/realpath 校验 profile 根、Default 目录和 Bookmarks
本体：symlink、junction/reparse point、目录链接或 `..` 越界一律失败关闭，不返回
任何收藏内容。打开前记录文件 dev/ino/size/mtime，打开后用已打开句柄 fstat、
父目录再次 lstat 和二次 realpath 对比实际对象身份；检查后替换父目录的 TOCTOU
也会失败关闭。响应和日志都不含 profile 目录。

Task Agent HTTP API（Bearer capability 绑定当前 Task/Turn；每个 grant 路由先校验
`grant.TaskID == claims.TaskID`，跨 Task 返回 `browser_grant_forbidden`）：

- `GET /api/v1/agent/browser`
- `GET|POST /api/v1/agent/browser/grants/{grant}/tabs`
- `POST /api/v1/agent/browser/grants/{grant}/tabs/current`
- `POST /api/v1/agent/browser/grants/{grant}/tabs/{tab}/activate`
- `POST /api/v1/agent/browser/grants/{grant}/tabs/{tab}/navigate`
- `GET /api/v1/agent/browser/grants/{grant}/tabs/{tab}/snapshot`：文本 + 结构化元素
- `GET /api/v1/agent/browser/grants/{grant}/tabs/{tab}/frame`
- `POST /api/v1/agent/browser/grants/{grant}/tabs/{tab}/actions`：click/type/key/scroll
- `POST /api/v1/agent/browser/grants/{grant}/tabs/{tab}/files`：按内容上传文件
- `POST /api/v1/agent/browser/grants/{grant}/tabs/{tab}/upload-file`：从工作区或 scratch 按路径上传文件
- `GET /api/v1/agent/browser/grants/{grant}/downloads`
- `GET /api/v1/agent/browser/grants/{grant}/downloads/{download}`
- `GET|POST /api/v1/agent/browser/grants/{grant}/cookies`
- `DELETE /api/v1/agent/browser/grants/{grant}/tabs/{tab}`
- `GET /api/v1/agent/browser/grants/{grant}/bookmarks`
- `DELETE /api/v1/agent/browser/grants/{grant}`：Task 主动释放自己的 lease

能力集合为 `open_tab | navigate | snapshot | interact | files | cookies`；未知能力在
创建授权时拒绝。未显式传能力时只授予旧的 `open_tab | navigate | snapshot`，因此
旧客户端/旧 lease 不会静默获得新权限；要用新能力必须由 Owner 显式重新授权。
lease 撤销、过期、转移或不属于本 Task 时所有操作失败关闭。

结构化快照：`snapshot.elements` 最多 200 项，每项只有 `ref/role/name/bounds/actions`，
不含输入值、HTML、cookie 或 CDP 句柄。ref 带快照代际，只对最近一次快照有效
（约 2 分钟），新快照或导航后旧 ref 返回 `browser_element_stale`。动作目标优先
ref，其次 viewport 坐标；text ≤4096 字节、keys ≤4、滚动每轴 ≤4000 像素。审计
不记录 text/keys 内容，只记录动作类型、目标与结果。

按内容上传只接受请求体中的 base64/multipart 字节，拒绝宿主路径；单个 ≤10 MiB、
最多 5 个、总计 ≤20 MiB，host 用内存 payload 交给 file input 或文件选择框，不落
临时文件。按路径上传时，AHA 校验并流式发送 1 至 5 个文件，host 每批最多接收
200 MiB，仍受 AHA 附件限额约束。网页可在工具返回后读取暂存副本，详见
[路径上传与回收](../browser-host/README.md#路径上传与回收)。工具成功仅说明已交给网页。

下载写入 `<profile-root>/.downloads/<profile>/<session>/`，文件名只作
元数据、磁盘文件使用不透明 ID；单文件 ≤10 MiB、最多 20 个、累计 ≤50 MiB、
TTL 30 分钟。host 把 Chromium `downloadsPath` 指向受控会话目录，并在下载进行中
轮询原始 artifact 大小：单文件或累计预算超限立即 cancel/清理，不等下载结束。
受控副本限额在流式写入时执行，在途数量同步预留，预算按实际获得额度的 chunk
记账。clear/release 推进 generation，先 cancel 并等待旧 capture 退出（有整体期限）再重置；
来不及退出的旧 capture 因代际不匹配也不能发布或释放新预算。prune 与 raw 扫描同样
按代际/条目身份校验：旧快照不能删除新条目、重复扣账或取消新下载；发布前确认
条目仍在 map 且仍为 saving。超限/取消/clear 会删除
Playwright 原始 artifact。释放租约或关闭会话即清理，跨会话/跨 Task 的 ID 一律 404。

Cookie 导入/导出只经当前 Task grant：导出必须带 `url` 或 `domain` 限定范围，最多
300 条；导入校验 name/value/domain/path/sameSite/expiry，`SameSite=None` 必须
`Secure`。cookie 值只出现在授权 Task 的响应里，不写审计/日志/错误文本，也不暴露
profile 路径、CDP 或密码管理器。

运行时前置：安装包携带 `browser-host/`（含 `playwright` Node 依赖，约 12 MB）和
`node/node.exe`（官方 Node.js LTS，默认 22.23.5，约 84 MB；安装包压缩后约增加
25–30 MB），安装到 `{app}\browser-host` 与 `{app}\node`。AHA 优先使用内置
`node.exe`，干净的 Windows 机器不需要系统 Node/npm；`AHA2_NODE_PATH` 仍是覆盖项。
构建时官方归档按 SHASUMS256.txt 校验 SHA-256；`AHA2_NODE_EXE` 缓存入口必须匹配
从该版本官方归档推导的固定 node.exe SHA-256；有 osslsigncode/signtool 时执行
真实 Authenticode 验签，没有验签工具时显式标记未验证（可用
`AHA2_NODE_SIGNATURE_POLICY=require` 改为失败）。内置运行时缺失/损坏时资源页
返回 `browser_host_node_missing` 并失败关闭，不会退回公开端口或 CDP。

### 2.1 Owner Web 页面控制（task-737）

面板默认仍是**只读浏览**：画面、标签页、地址栏和收藏栏与以前一致，指针事件不会
发到页面。Owner 显式点「控制页面」后才进入控制模式；再次点击或按 Shift+Esc 退出。

授权与执行链：

- Web 路由 `POST /api/v1/browser-grants/{id}/tabs/{tab}/actions` 使用 Session +
  CSRF 认证，不接受 Agent Bearer capability。服务层调用 `ActOwner`：
  - 先按 `interact` 能力、grant 状态、session 状态、对应模式的授权 和
    tab 归属逐项鉴权；与 Agent 的 `Act` 完全同一条 `authorize` 路径；
  - 通过 `withOperationHold` 临时续期 lease，再调用 host
    `POST /v1/profiles/{profile}/tabs/{tab}/actions`，带
    `<leaseID>|<operationDeadline>` fence；
  - host 端仍在 session gate 的读槽 + `inputSlot` 中串行执行；等待期间 fence
    变化会重新检查并返回明确错误码。Owner 与 Agent 共用同一个 `inputSlot`，
    两个来源的输入不会交错成半个手势；
  - 审计行 actor 是 Owner 会话 id，`data.source="owner"`，并记录
    `task_id/grant_id/tab_id/kind/target/result`；`text` 与 `keys` 永不入审计。
    Agent 动作的 `source="agent"`，仍只允许原来的动作集（不含
    `context_click/text/drag`）。

动作集：

| 动作 | 语义 |
| --- | --- |
| `click` / `double_click` | 左键单击 / 双击（viewport 坐标向页面内部换算） |
| `context_click` | 右键；页面自定义菜单可用，Chromium 也可能弹出自己的原生菜单 |
| `hover` | 指针移动，尽力而为；有明确操作排队时自动跳过 |
| `scroll` | 以指针位置为锚点的滚轮滚动，单次每轴 ≤4000 像素 |
| `text` | 在页面当前焦点键入文本（Owner 先点击输入框，后续键入不重复点击） |
| `key` | 组合键/特殊键（`Control+c`、`ArrowLeft`、`Enter`、F1–F12 等） |
| `drag` | 左键从起点拖到终点 |

坐标换算：

- frame 是页面 viewport 的截图；host 用 `scale:"css"` 截图，并在同一次截图时
  读取 `window.innerWidth/innerHeight`，通过响应头返回 CSS viewport。读取有
  1.5s 上限，卡死的页面不会把整个 frame 请求拖住。
- 面板里的 `<img>` 使用 `object-fit: contain`，会留白。每次事件都用图片的
  `getBoundingClientRect()`、`naturalWidth/naturalHeight` 和 frame 的 CSS
  viewport 计算内容区，再把 client 坐标按比例映射到页面坐标，
  因此窗口缩放、CSS 缩放、devicePixelRatio、移动端都不需要单独猜。
- **没有有效 viewport 就失败关闭**：响应头缺失、为 0 或越界时，面板不接受
  click/drag/scroll/hover（键盘 text/key 仍可用），并提示“画面尺寸未知，
  坐标输入已暂停；请等待下一帧画面”。不用截图图片像素兜底，避免 DPR≠1 时
  静默点偏。下一帧带回有效 viewport 后自动恢复。
- 点在留白区或图片之外时不会发送动作；窗口刚变化、画面还没更新时，host 的
  viewport 校验会返回 `browser_action_invalid`，面板提示刷新后重试，不会静默
  把点击落到错误位置。

输入生命周期与错误：

- 切换标签页、切换模式、lease 变化、host 不可用或页面进入后台时，清空待发
  输入、未决的单击判别和滚动累积；已在途的请求结果按 generation 丢弃。
- 同一时刻只发送一个动作；点击经过 300ms 判别以区分单击和双击，双击只发一次。
  除 hover 外的任何显式动作（text/key/scroll/drag/右键）入队前先 flush 未决的
  单击，让 click 排在后面输入之前；flush 会清掉 300ms 计时器，所以不会稍后
  再补发一次 click。双击路径在入队前先清掉未决单击，仍只发一个 `double_click`。
  hover 只是指针移动提示（host 只执行 `mouse.move`，不带按键），它不 flush，
  并且在单击判别期间会被跳过，不会携带点击语义。
- 不做自动重试：HTTP 超时后动作可能已经执行，重放会造成重复输入。可证明未执行
  的 `browser_operation_busy` 会提示稍后重试；授权撤销/过期/转移、会话换代、
  tab 关闭、host 不可用直接退出控制模式并提示。
- 键盘输入通过一个透明 textarea 承接：支持中文 IME（composition）、粘贴和
  虚拟键盘的 input 事件；text 按 UTF-8 字节切成 ≤4096 字节的动作，换行转为
  Enter；一次粘贴 ≤16 KB，超出给出可读错误。Meta/Win 组合键和
  Ctrl+Alt+Delete 不转发（前者是宿主 OS 级快捷键，后者无法也不应模拟）。
- Tab、Escape 等页面需要的按键会转发，因此控制模式下键盘焦点留在页面输入
  通道；Shift+Esc 或「退出控制」按钮退出。地址栏获得焦点时按键只进地址栏，
  不会被页面抢走。

已知限制（需要实机验收）：右键可能打开 Edge 原生菜单；Ctrl/Cmd+滚轮是缩放
AHA 面板而不是页面；触屏不支持双指缩放，单指拖动滚动、长按为右键；hover 是
尽力而为；画面有帧间隔，点击作用于截图时刻附近的位置；新开的弹窗要等下一次
标签同步才会出现在面板里。

## 3. 失败关闭
- host 未配置/不可达：`browser_host_unavailable`（HTTP 503）；释放时同样失败并保留 lease；
- 所选品牌缺失：`browser_edge_unavailable`、`browser_chrome_unavailable` 或 `browser_chromium_unavailable`（503）。
- profile 目录被其他进程占用：`browser_profile_locked`（409）；
- 授权过期/撤销：`browser_grant_expired` / `browser_grant_revoked`（403）；
- 会话已关闭或已换代：`browser_session_closed` / `browser_session_changed`（409）；
- 同一 Profile 已被其他 Task 独占控制：`browser_profile_in_use`（409）；
- 同一 Task 已持有另一个 Profile lease：`browser_task_profile_limit`（409）；
- 控制权在操作开始前已转移/释放：`browser_fence_stale`（409）；
- mutation 的 lease/deadline 格式非法或超过 host 允许上限：`browser_fence_invalid`（400）；
- lease 过期后的新操作：`browser_fence_expired`（409）；
- 无法建立 lease hold/续租：`browser_lease_hold_failed`（409），操作在 Playwright 调用前失败；
- hold 恢复失败：`browser_lease_hold_release_failed`（500），操作已完成但临时期限未能恢复；deadline 固定有界；
- fence 切换等待在途操作超时：`browser_fence_timeout`（409），旧 lease/fence 保留；
- 跨 Profile 的 tab：`browser_tab_forbidden`（403）；
- 授权缺少能力：`browser_capability_denied`（403）；
- 快照 ref 不存在/已过期：`browser_element_not_found`（404）/`browser_element_stale`（409）；
- 动作/上传参数非法或超限：`browser_action_invalid`/`browser_upload_invalid`（400）；
- 下载 ID 不存在、过期或跨会话：`browser_download_not_found`（404/400）；
- Cookie 校验失败：`browser_cookie_invalid`（400）；
- 非 http/https 网址：`browser_url_invalid`（400）；
- 没有可见 http/https 页面：`browser_no_current_page`（404），面板显示空状态；
- Agent capability 指向其他 Task 的 grant：`browser_grant_forbidden`（403）；
- host 业务操作超过 60s：`browser_host_timeout`（504），与连接失败
  `browser_host_unavailable` 区分。host 的页面导航是 30s，AHA 业务客户端超时
  60s，避免 AHA 先失败而 host 仍在提交导航；启动就绪探针单独使用 5s 客户端
  （每次探测上下文 2s），只约束启动期。
- 崩溃/重启预算跨单次重启保留，只有新 host 稳定运行 60s 后才重置；达到上限
  （默认 5 次）返回 `browser_host_start_failed`，不会无限重启。

host 返回的原始 Playwright 诊断只留在 host 本地日志（替换 profile 根目录和 Edge
路径）；AHA 对 host 错误只使用稳定文案和错误码，不持久化、不返回任意 host 文本。
导航失败时 host 关闭刚创建的 page，避免出现 AHA 无记录但 owner 能看到的孤立页面。

任何失败都不会回退到其他 profile、其他浏览器或静默新建会话。

## 4. 删除语义

资源页沿用现有 owner 确认式删除：Web 先 `window.confirm`，服务端要求
`DELETE ...?confirm=1`，否则返回 `browser_profile_delete_confirmation_required`。
有活跃会话或有效 Task 授权时返回 `browser_profile_in_use`，必须先关闭会话/撤销授权。
删除只移除 AHA 逻辑 Profile，host 用户数据目录不被 AHA 删除，避免误删登录态。

## 5. 审计

`audit_events` 记录 profile 创建/重命名/删除、会话启动/关闭、授权创建/撤销，以及
标签页 open/activate/close/navigate/snapshot、页面动作、文件上传、下载列表/取回、
Cookie 导入/导出、收藏夹读取、lease 获取/释放/转移。审计记录 profile/session、
task、动作、tab id、URL、目标 ref/坐标、文件数量/大小/文件名和结果；Agent actor
形如 `agent:<agent>@<turn>`，因此能追溯到 turn。Owner Web 页面动作的 actor 是
Owner 会话 id，`source="owner"`，并额外记录 grant id，因此同一 `browser_tab.action`
事件能区分 Owner 与 Agent、定位到具体 grant/tab。审计不写页面正文、输入 text、
按键名、cookie 值、文件内容、storage 或 profile 路径。

## 6. 威胁边界与未覆盖风险

边界：

- host 只监听 `127.0.0.1`，所有请求校验 Bearer token；AHA 不向 Web/Task 返回
  host token、CDP 地址或 profile 目录。
- Task 只能操作自己授权内的 profile/session 和 `task_id + grant_id + session_id`
  全部匹配的标签页。
- 登录可在宿主窗口或资源页的 Owner 独占无头登录视图完成；AHA 不保存网站账号密码，不实现自动登录；
  页面输入与 2FA 通过动作端点完成，不读取 Edge 已保存密码。
- snapshot 只返回渲染文本与脱敏元素列表，不返回 HTML、输入值、cookie 或 storage。
- 文件上传只接受请求体字节，不接受宿主路径；下载只落到受控目录并以 ID 取回。
- cookie 只经 Task grant 的 `cookies` 能力导入/导出，审计与日志不含 cookie 值。

未覆盖/残留风险：

- `snapshot` 文本可能包含已授权页面的账号数据；这是业务授权结果，不是
  cookie/storage 导出，但需要技能侧约束。
- URL 校验只限制 `http/https`，不限制目标网段；拿到授权的 Task 可以让宿主访问
  内网地址。POC 默认 Task 与 owner 属于同一信任域，后续需要按技能收紧域名策略。
- POC 使用一个静态 loopback token，不是每 Task 短期 token；token 泄漏可控制整个
  host。后续需要 token 轮换/按 session 发放。
- AHA 与 host 若以同一操作系统用户运行，Task 仍可通过其他本地手段读取 profile
  目录；隐藏 CDP 不等价于 OS 级隔离。
- 登录过期检测、`auth_required` 自动流程、Task 完成自动关闭标签页、远程 host
  注册仍为后续里程碑。
- profile 删除后 host 目录保留，目前没有受控清理命令。

## 7. 手工验收

各品牌按宿主的实际安装情况验证，fake host 覆盖授权和会话契约；Windows
手工步骤见 `browser-host/README.md` 的「手工验收」。
