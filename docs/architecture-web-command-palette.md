# Web 命令面板架构治理试点记录（P1-5）

本文记录 AHA2 Web 全局搜索命令面板（`web/src/main.ts` 与 `web/src/command_palette.ts`）的最小试点改造，按同一输入给出改前与改后对照。文中每项结论标清实测、源码判断或未测。

## 背景

- **用户入口与可见结果**：已登录用户通过 `Ctrl+K`/`Cmd+K`、侧栏搜索按钮或移动端浮动按钮（`[data-command-palette-open]`）打开居中模态命令面板 `#command-palette`，搜索任务、项目、Workspace、页面与动作；通过上下键或鼠标选择后执行一次导航或动作；按 `Escape`、关闭按钮、点击遮罩或再次 `Ctrl+K` 关闭并恢复焦点。
- **基线与候选提交**：
  - 基线：`7f1eafcfbdf24c196d2b7d4b2f6cc83e06b5fd3a`（独立 worktree `/srv/build/users/kaikai/kk-workspace/.aha2-worktrees/task_1153_8d4f36`，分支 `aha/task_1153_8d4f36`）。
  - 行为锁提交：`3dfe2437`（仅新增生产入口浏览器回归 `web/tests/command_palette.browser.mjs`，在基线 `7f1eafcf` 上实测通过）。
  - 结构试点提交：`4ff9a7f0`（收拢交互状态与控制器至 `web/src/command_palette.ts`，更新 `web/src/main.ts` 与 `web/tests/command_palette.test.mjs`）。
  - 初审文档提交：`95196bd8`。
  - 1160 L2 复审修复提交：`b395432f`（修复 M1 跨会话执行锁与 N1 旧会话晚到 `catch`/`finally` 抢焦点/漏报错，替换 S1 真实 `attach()` 反例，补三版本浏览器对照）、`343f16f8`（文档更新）。
  - 1160 增量复审 M2 修复提交：`50016e33`（拆分 `execID` 执行有效性与 `focusID` 焦点会话，新增打开期间 `deferredError` 暂存，仅在新命令或 `destroy()` 时使旧执行失效；同步清理 `execute()` 冗余包装与 `createDebouncer` 定时器封装，使首屏 gzip 回到 `304,381 B`）。
- **同类参考与隔离样例**：已有参考操作为 `action:open-onboarding`（打开首装引导并聚焦引导面板）、`page:pet-approval-history`（打开宠物工作台审批记录）及从任务输入框内经面板切换任务；隔离扩展样例为新增一条带自定义导航后聚焦的同类动作命令 `action:open-models-focus`，并附带一条未注册动作 `action:unknown-demo` 验证拒绝/无副作用。
- **不改边界与排除项**：不改 UI 外观、DOM 结构/ARIA 属性、文案、快捷键、存储键与格式（`aha2.command-palette.recent-tasks`）、模型/渠道/任务调度逻辑、`scripts/build-web.mjs`、`web/package.json` 依赖和 `FIRST_SCREEN_GZIP_BUDGET = 304384`。不访问真实业务数据、不覆盖主树构建产物。

## 从入口到结果

| 步骤与代码位置 | 谁决定 | 谁写入 | 哪些写入必须一起成功 | 谁恢复或取消 |
| --- | --- | --- | --- | --- |
| 接收打开/关闭（`command_palette.ts:attach`、dialog `click`/`cancel`/`keydown`） | `canOpen()`（`state.auth?.authenticated`）、`isPaletteShortcut`、`paletteKeyAction` | 控制器私有状态（`root`、`openedFrom`、`composing`、`compositionEndedAt`、`debouncer`） | 首次打开时挂载单例 `#command-palette`、记录 `openedFrom`、重置瞬态（取消防抖/清 IME 状态）、重建索引并调用 `showModal()` + `input.focus()` | 再次 `Ctrl+K`、`Escape`、关闭按钮、遮罩点击、`destroy()`；IME 组合期间忽略 `cancel`/`Enter`/方向键，组合结束后 50ms 内吞掉 WebKit 上屏 `Enter` |
| 搜索与列表刷新（`applyQuery`、`rebuildIfOpen`、`main.ts:performListRefresh`） | `buildCommandSections`、`resolveRecentCommandItems` | `allItems`、`recentItems`、`visible`、`activeIndex`、`#command-palette-listbox`、`#command-palette-count`、`aria-activedescendant` | 100ms 防抖到期或按 `Enter` 时 `debouncer.flush()` 先把当前输入刷进 `visible`，再读 `visible[activeIndex]`；SSE 触发 `performListRefresh` 时若面板打开则立即取消防抖并重建索引 | `close()` 或 `rebuildIfOpen()` 取消未到期防抖；存储读写异常或损坏 JSON 被 `readRecentTaskIDs`/`rememberRecentTaskID` 吞掉并退回空列表 |
| 选择执行与焦点恢复（`command_palette.ts:execute`、`main.ts:navigateCommandPaletteItem`） | `root?.open` 同会话守卫 + `execID` 执行代际 + `focusID` 焦点会话代际、条目自带 `item.run` 或 `select(item)`、`item.focusAfter` / `afterFocus` | `localStorage["aha2.command-palette.recent-tasks"]`（任务条目及 `main.ts:openTask`）、`main.ts` 视图/任务状态、`deferredError`、焦点 | `execute()` 同步按 `close(false) -> focusTrigger() -> rememberTask -> navigate()` 顺序执行，同步关闭对话框以阻止同次打开内的重复回车/点击，并在异步 `openTask` 开始前移出 `#message-form textarea` 焦点；仅重开面板时只递增 `focusID`（不递增 `execID`），新命令执行或 `destroy()` 时同时递增 `execID`/`focusID` 并清空 `deferredError`，既不阻塞新会话也保留 `openTask` 原有 `taskOpenVersion` 覆盖机制 | 若执行失败且 `id === execID`：面板关闭时直接调用 `onError`（`setMessage("error") + render()`，清掉 `.task-detail-loading`）；面板仍打开时写入 `deferredError` 不抢焦点，若随后按 `Esc`/关闭按钮/遮罩/再次 `Ctrl+K` 退出（未另选新命令）则在 `close(true)` 中补发 `onError` 并恢复焦点，若另选新命令或 `destroy()` 则丢弃 `deferredError` 不把旧报错带给新目标。`finally` 仅在 `fid === focusID && !root?.open` 时落焦（`item.focusAfter -> afterFocus -> focusTrigger`）；共享 `onError` 的 `open-onboarding` 路径同理受保护 |

## 证据和选择

### 历史取证（源码与 Git 实测）

在基线 `7f1eafcf` 上运行：

```sh
python3 -B <architecture-governance>/scripts/change_history.py "$PWD" \
  --ref 7f1eafcfbdf24c196d2b7d4b2f6cc83e06b5fd3a --include 'web/*' \
  --scan 500 --limit 200 --max-files 30 --depth 2
```

- 扫描窗口：最近 500 条非 merge 提交（跳过 1 条超 30 文件的大提交，命中 `web/*` 共 177 条，覆盖 `2026-11-26` 至 `2026-12-15`，非浅克隆）。
- 分母与热点：`web/src/main.ts` 改动 67 次（`web/src` 第一高频），`web/src` 与 `web/tests` 同改 161/177 次。
- 回看 `web/src/command_palette.ts` 全历史共 7 条提交（`51df2c44` 初始落地、`1268e201` 焦点延迟守卫与 WebKit 上屏回车修复、`966c0b1e` 审批页收敛、`73ef09ee` `Alt+P`、`776dca6c` 缩放、`8d4df2f7` 知识分诊、`7265b9a1` 居中去锚定）。其中 4 条只改了 `main.ts` + `command_palette.test.mjs` 的正则断言，原因是交互状态机全散在 `main.ts`，无法在 Node 里直接实例化验证。

### 改前分散与重复的判断（源码判断 + 隔离实测）

1. **13 个交互状态全局变量散在 `main.ts:2362-2374`**：`commandPaletteDebouncer`、`commandPaletteRoot`/`Input`/`Listbox`/`Count`、`commandPaletteItems`/`Recent`/`Sections`/`Visible`、`commandPaletteActiveIndex`、`commandPaletteComposing`、`commandPaletteCompositionEndedAt`、`commandPaletteOpenedFrom`。
2. **瞬态重置与索引重建重复 3 处**：`openCommandPalette`、`closeCommandPalette`、`rebuildOpenCommandPaletteIndex` 各自手写 `debouncer.cancel()`、IME 标志清零或 `items`/`recent` 重算。
3. **命令定义、分发、导航后聚焦拆成 3 处字符串匹配**：在基线 `main.ts` 中新增一条带自定义聚焦的同类动作命令，必须同时改 `commandPaletteActions()`（定义 `target` 字符串）、`runCommandPaletteAction()`（按 `target` 做 `if/else if` 分发，相距 318 行）和 `executeCommandPaletteItem()` 的 `finally`（按 `item.target === "onboarding"` 硬编码聚焦，相距 374 行）；普通页面与特殊页面（`pet-workbench`、`pet-approval-history`）也拆在 `commandPalettePages()` 和 `navigateCommandPaletteItem()` 两处。漏写分派分支能通过编译且执行时静默无反应。
4. **生命周期绑定与执行防重缺收口**：触发器在每次 `render()` 后的 `bindEvents()` 里逐按钮绑定（`main.ts:8153`），全局 `Ctrl+K` 挂在 `main.ts` 顶层匿名监听器且无卸载句柄；快速重复触发选择时没有显式 `executing` 防重锁。

### 必须保留在 `main.ts` 的协同部分

- 应用数据组装：`state.tasks`、`state.projects`、`state.workspaces`、`statusLabel` 与 i18n 文案。
- 应用导航与错误提示：`openTask`、`openCommandPaletteProject`、`switchView`、`openTaskCreateDialog`、`openOnboardingChecklist`、`openPetWorkbenchFor`、`focusPetWorkbenchTarget`、`setMessage + render`。
- 应用生命周期挂接：启动时 `commandPalette.attach()`、`performListRefresh()` 中 `commandPalette.rebuildIfOpen()`、`openTask()` 中 `commandPalette.rememberTask(taskID)`。

### 备选方案与选择理由

- **方案 1（保留现状）**：继续把 13 个状态全局变量留在 1.1 万行的 `main.ts`，新增同类动作仍需跨 3 处同步魔法字符串，交互回归只能靠源码正则或整页浏览器。
- **方案 2（动态 `import("./command_palette.js")` 懒加载控制器）**：实测可再省约 288 B 首屏 gzip，但会破坏 `Ctrl+K` 同步打开契约——现有 `web/tests/pet_desk.browser.mjs:2249` 按完 `Control+k` 后立即 `keyboard.type(...)` 不等待异步 chunk 加载，因此否决。
- **方案 3（本次选用：静态收拢控制器 + 事件委托 + 自描述命令 + 执行/焦点双代际防重）**：在 `web/src/command_palette.ts` 新增无外部依赖的 `createCommandPaletteController`、`createCommandItem`、`resolveRecentCommandItems`、`paletteShortcutLabel`、`safeLocalStorage`；用单例挂载与 `attach()` 统一事件委托覆盖 `Ctrl+K` 与所有 `[data-command-palette-open]`（去除 `bindEvents()` 每次重绘逐按钮绑定）；在 `execute()` 用 `if (!item || !root?.open) return` 把防重限制在同次打开/已关闭残留事件，并把执行有效性（`execID` + `deferredError`，仅新命令或 `destroy()` 失效）与焦点会话（`focusID`，`open()` 亦递增）解耦，使“重开再按 Esc 关闭不吞当前错误、打开期间失败不抢焦点、另选新命令不泄露旧横幅”同时成立；静态页面特例与动作条目通过 `run`/`focusAfter` 自描述。零新增导入、不动 `scripts/build-web.mjs` 和首屏预算阈值。

## 改前与改后同口径对照

### 隔离扩展样例实测（新增 `action:open-models-focus` + 拒绝 `action:unknown-demo`）

在 `$TMPDIR/iso-ext` 中分别导出基线 `7f1eafcf`（`before`）与候选（`after`），只加一处目录条目并用同一无头浏览器脚本驱动 `Ctrl+K -> 输入 "models-focus" -> Enter`：

- **改前（`7f1eafcf`，只改 `commandPaletteActions` 1 处）**：能编译、搜索可见，但回车后停留在 `"任务"` 页，焦点落回 `"搜索Ctrl K"` 按钮（`{"heading":"任务","activeTag":"BUTTON","activeText":"搜索Ctrl K"}`），必须再补改 `runCommandPaletteAction` 与 `executeCommandPaletteItem` 共 **3 处**。
- **改后（`4ff9a7f0`，只改 `commandPaletteAllItems` 1 处）**：回车后直接切到 `"模型"` 页且焦点落到标题 `H1`（`{"heading":"模型","activeTag":"H1","activeText":"模型"}`）；同页再搜未注册动作 `"unknown-demo"` 回车，面板关闭、视图保持 `"模型"`、零 `pageerror`。

### 慢导航重开、Esc 取消与晚到失败的多版本生产入口实测（1160 L2 + 增量复审对照）

在独享临时目录 `$TMPDIR` 中分别构建各版本生产产物 `web/dist`，用同一生产入口浏览器脚本 `web/tests/command_palette.browser.mjs` 实测：

- **基线 `7f1eafcf`**：慢 A 重开选 B 通过（无跨会话锁），但慢 A 500 失败后报错横幅泄露到新选任务 C（断言在旧版 `:518` 失败，`.banner.error` 数量 `1 !== 0`）。
- **旧跨会话锁 `95196bd8`**：慢 A 挂起时重开选 B 回车被全局 `executing` 吞掉，面板不关（断言在 `:480` 按预期变红，等待 `#command-palette` 隐藏 2000ms 超时）。
- **单令牌版 `343f16f8`（M2 复现）**：`open()` 递增 `runID` 导致“选 A 挂起 → 重开面板 → 不选其他项按 `Esc` → A 返回 500”吞掉 `onError`，`.task-detail-loading` 持续停留且无报错横幅；同一浏览器用例在 `command_palette.browser.mjs:515` 按预期变红（等待 `.banner.error` 可见 2000ms 超时，退出码 1）。
- **修复版本 `50016e33`**：全部通过（零 `pageerror`），覆盖：慢 A 重开选 B 立即执行且 A 晚到成功不覆盖 B；`Esc` 先于 A 失败显示当前错误并清 loading；A 失败先于 `Esc` 时打开期间不抢焦点/不弹横幅、按 `Esc` 后补发错误并清 loading；A 失败后另选 C 丢弃旧错误不泄露横幅；A 挂起期间另选 B 且 B 加载后再遇 A 晚到 500 不泄露横幅；慢 A 在面板打开期间成功不抢焦点；同会话键盘+鼠标执行恰好一次。
- **共享 `onError` 的 onboarding 路径检查**：核对 `web/src/main.ts:845-873,2411,2505-2510`，`action:open-onboarding` 复用 `commandPalette` 的 `onError`（`loadOnboarding()` 异步 chunk 失败时走同一 `catch`）与 `focusAfter`（`onboarding?.focus()`）；已在 `command_palette.test.mjs` M2 用例 Case 5 中实测验证，未扩改 `onboarding.ts` 或其他无关模块。

### 同口径指标表

| 同口径指标 | 改前（`7f1eafcf`） | 改后（`50016e33`） | 变化原因与依据 |
| --- | --- | --- | --- |
| 新增带自定义聚焦的同类动作命令需改的业务判断位置 | 3 处（目录定义 + `runCommandPaletteAction` + `executeCommandPaletteItem`） | 1 处（`commandPaletteAllItems` 单条自描述定义） | 实测：由隔离扩展样例验证；普通数据类（task/project/workspace）仍走 `navigateCommandPaletteItem` |
| `main.ts` 顶层命令面板可变全局变量数 | 13 个 | 0 个（1 个 `commandPalette` 控制器实例） | 源码核对：`web/src/main.ts` 命令面板段净减 250+ 行 |
| `main.ts` 必须协作的入口点 | 5 处（初始化、`keydown`、`bindEvents` 逐按钮绑、SSE 刷新、`openTask` 记录） | 3 处（`attach()`、SSE `rebuildIfOpen()`、`openTask` `rememberTask()`） | 源码核对：触发器点击改为 `attach()` 统一事件委托 |
| `web/dist/app.<hash>.js` 原文体积 | `449,656 B`（`app.6f385223f837.js`） | `448,224 B`（`app.6e7cbe02e5ac.js`，`-1,432 B`） | 实测：`node scripts/build-web.mjs` |
| 首屏 gzip（`FIRST_SCREEN_GZIP_BUDGET = 304,384 B`） | `304,322 B` | `304,381 B`（`+59 B`，距上限余量 `3 B`，阈值未动） | 实测：`build.test.mjs`；通过消除 `execute()` 对同文件 3 行 `runPaletteSelection` 的额外包装对象及 `createDebouncer` 的双闭包，在不改变交互语义的前提下覆盖了双代际与 `deferredError` 的体积增量 |
| `node scripts/build-web.mjs` 耗时 | `real 0.62s` | `0.68s`（`676ms`） | 实测：单次构建基本持平 |
| `command_palette.test.mjs` 用例数与耗时 | 14 项，`0.09s`（含 2 项源码正则） | 19 项，`0.07s`（含控制器行为、M1/M2/N1/onboarding/`destroy`、真实 `attach()` 监听计数与双挂载检查） | 实测：`node --test --test-concurrency=2` |
| 全量 Web 单测（`web/tests/*.test.mjs`） | 830 项 | 835 项全部通过，`4.61s` | 实测：`node --test --test-concurrency=2 web/tests/*.test.mjs` |
| `command_palette.browser.mjs` 实测结果 | 基础套件通过（晚到失败横幅断言失败见上） | 通过（zh-CN + en-US，含 M1/M2/N1 全部子场景） | 实测：同一输入覆盖全流程 |
| `app_shell.browser.mjs` 实测结果 | 通过 | 通过（与 `command_palette.browser.mjs` 串联共 `23s`） | 实测：居中几何、快捷键回焦与整壳导航无回归 |

## 交给评审的验收单与真实命令

以下命令均在 `GOMAXPROCS=2`、Web 并发 2、`TMPDIR`/`GOTMPDIR` 指向独享临时目录、清除 `NODE_OPTIONS`/`NODE_TEST_CONTEXT` 下实跑：

```sh
node scripts/build-web.mjs
node --test --test-concurrency=2 web/tests/command_palette.test.mjs
node --test --test-concurrency=2 web/tests/*.test.mjs
node web/tests/command_palette.browser.mjs
node web/tests/app_shell.browser.mjs
```

| 验收项 | 操作与预期 | 实现证据（实测） | 独立复核 |
| --- | --- | --- | --- |
| 打开关闭 / 单例挂载 / 防重绑定 | 按钮、Ctrl+K、Esc、关闭按钮、遮罩反复开关及切页重绘后始终只有 1 个 `#command-palette` 且单次 Ctrl+K 不互抵 | `command_palette.test.mjs` 控制器单测 + `command_palette.browser.mjs` + `app_shell.browser.mjs` 全部通过 | 待审 |
| 搜索、空结果、100ms 防抖与回车刷新 | 空输入只显页面/动作/最近 5 条；无匹配清空 `aria-activedescendant` 且回车无操作；输入后未满 100ms 立即回车刷出最新结果 | `command_palette.test.mjs` + `command_palette.browser.mjs` 通过 | 待审 |
| 选择与执行恰好一次 & 慢导航重开/Esc 取消不吞错 | 同次打开内连按回车与鼠标点击仅发一次 `GET /api/v1/tasks/<id>`，关闭后残留事件不执行；慢 A 挂起时重开选 B 立即执行一次并关闭；仅重开再 `Esc` 不吞当前 A 失败、清掉 loading；A 失败先于 `Esc` 时打开期间不抢焦点并在 `Esc` 后补显错误，若改选 C 则丢弃旧错误不泄露横幅 | `command_palette.test.mjs` M1/M2/onboarding/`destroy` 单测 + `command_palette.browser.mjs` 多版本生产入口实测（`95196bd8` 在 `:480` 变红，`343f16f8` 在 `:515` 变红，`50016e33` 全通过） | 待审 |
| 键盘导航、IME 组合与 WebKit 50ms 守卫 | 上下键循环包裹；组合期间吞掉 Enter/Arrow/cancel；`compositionend` 后 50ms 内吞 Enter，过期后正常选中 | `command_palette.test.mjs`（注入时钟）+ `command_palette.browser.mjs` 通过 | 待审 |
| 焦点恢复与任务输入框防延迟守卫 | 普通关闭回焦原元素/触发器；焦点在 `#message-form textarea` 时切任务在接口返回前即移出焦点并立即渲染 `.task-detail-loading` | `command_palette.test.mjs` + `command_palette.browser.mjs`（挂起 `task-b` 响应验证）通过 | 待审 |
| 最近任务与存储异常 | 去重、最新在前、上限 5、过滤已删任务；损坏 JSON 与 `localStorage` 抛错不阻断打开面板或切任务 | `command_palette.test.mjs` + `command_palette.browser.mjs` 通过 | 待审 |
| 语言与可访问性 | zh-CN / en-US 文案与 `combobox`/`listbox`/`option`/`status`/`aria-activedescendant`/`aria-selected` 保持不变 | `command_palette.browser.mjs`（zh-CN + en-US 双上下文）通过 | 待审 |
| 漏接与重复绑定反例（真实 `attach()`） | 隔离副本删掉 `commandPalette.attach()`、去掉 `attach()` 幂等守卫后双调 `attach()`、或在 `main.ts` 重复实例化并 `attach()`，均能通过构建并由目标断言拦下 | `command_palette.test.mjs` 真实 `attach()` 监听计数与双挂载断言通过；隔离生产副本实测：漏接在 `command_palette.browser.mjs:281` 失败，去幂等双调在 `command_palette.test.mjs` 失败，双控制器 `attach()` 在 `command_palette.browser.mjs:281` 报 2 个 dialog 失败 | 待审 |
| 隔离扩展与未注册拒绝 | 只在 `commandPaletteAllItems` 加 1 条动作命令完成导航+自定义聚焦；未注册动作无副作用 | `$TMPDIR/iso-ext` 改前/改后浏览器对照通过 | 待审 |
| 回退及原数据可用性 | `git revert 50016e33 b395432f 4ff9a7f0` 可无损回退至基线；未改 `aha2.command-palette.recent-tasks` 键名与 JSON 数组格式 | 源码核对，未变更存储结构 | 待审 |

## 额外代价、未测事项与适用边界

- **额外代价**：
  - 首屏 gzip 从 `304,322 B` 升至 `304,381 B`（`+59 B`，距 `FIRST_SCREEN_GZIP_BUDGET = 304,384 B` 仅余 `3 B`；原文体积反而减少 `1,432 B`）。本轮未调阈值，也未以牺牲交互语义换取字节，但首屏预算已极贴近上限；后续若继续在静态首屏包内给命令面板加功能，需另行评估拆分首屏其他冷代码或把命令面板改造成预热/异步加载（同时更新 `pet_desk.browser.mjs` 的同步键入假设）。
  - 事件委托将 `[data-command-palette-open]` 点击挂在 `document` 上；如果未来有某个触发按钮所在容器主动调用 `event.stopPropagation()`，需留意不要截断冒泡。
- **未测事项与既有无关失败**：
  - **类型检查（未测 `tsc`）**：本仓 `web/package.json` 仅依赖 `esbuild`，无 `typescript` 依赖与 `tsconfig.json`，未运行 `tsc --noEmit`；TypeScript 语法剥离与模块打包已由 `node scripts/build-web.mjs`（Node `stripTypeScriptTypes` + `esbuild`）实测通过。
  - **既有无关浏览器说明**：1160 复核已确认 `task_detail_i18n.browser.mjs` 在基线与候选上存在相同的 `任务带` 英文文案缺口、`onboarding_resume.browser.mjs` 两边均通过，本轮按范围不扩修这两项；未跑全仓 40+ 个无关 `*.browser.mjs` 与 Go 全量套件。
- **可迁移经验与不适用反例**：
  - **可迁移经验**：前端巨石入口文件（如 `main.ts`）里的独立浮层/交互组件，只要把“瞬态状态机 + 单例挂载 + 委托事件 + 执行防重”收拢为无外部模块依赖的控制器，把“目录元数据与动作/聚焦回调”同处声明，就能在 Node 侧直接跑行为单测与漏接/重复绑定反例，减少源码正则耦合，且不引入 `scripts/build-web.mjs` 的单例版本重写负担。
  - **不适用反例**：与 `main.ts` 整页 `render()` 强耦合、深度读写多个共享视图状态且首屏必须同步参与局部 DOM 补丁的区块（例如任务列表行内编辑或对话虚拟滚动），强行抽成无依赖控制器会引入大量双向状态同步回调，既增加首屏 gzip 体积，也不会减少判断点，不适用本模式。
