# 测试与快速验证

AHA2 的 Go 测试有全量和 `-short` 快速档。发布前用下面的全量入口，代码评审和定向验证可用快速档。

## 发布前全量

在 Linux 上用 Python 3.8 或更新版本运行：

```bash
scripts/test-release-go.py
```

这个入口覆盖根模块 `go test ./...` 枚举的包。`internal/knowledgevault` 默认 8 片，`internal/app`、`internal/httpapi`、`internal/store` 默认各 4 片。其余包由 `go test` 正常并行，与分片同时运行。长包各编译一次，从各自的包目录启动分片，每片独占一个临时目录。脚本用 Go 列出的顶层名称校验分片并集，再核对每个分片实际启动和结束的用例。子测试由父测试正常运行，示例和 fuzz seed 也纳入分片。Vault 的 `TestExportHandlesAcceptanceScale` 单独占一片。

```bash
scripts/test-release-go.py --package ./internal/knowledgevault --shards 8 --timeout 20m
```

`--package` 只运行指定包，默认 8 片。省略 `--package` 时跑根模块全量，传入 `--shards` 可给各长包统一指定分片数。每个包或分片都用 `-count=1`，默认超时为 `20m`。入口清空 `GOFLAGS`，使用 Go 默认测试范围。可用 `GO_BIN` 指定 Go 可执行文件，用 `TMPDIR` 指定有足够空间的临时目录。每片的 `TMPDIR` 和 `GOTMPDIR` 都指向自己的子目录。各分片分摊包内的 `t.Parallel` 并发额度。

任一支路失败时，入口返回非零，并打印日志目录。目录内有测试清单、各片 `.log` 和 `.exit`，以及其余包的日志和退出码。测试二进制和临时数据会清理。需要保留成功轮的记录时，用 `--log-dir` 指定一个已存在的目录。

## 发布前一键检查

发布前要过的本地检查可以用一条命令跑完，各项相互独立，同时启动：

```bash
python3 -B scripts/test-release.py --version 0.5.672
```

它跑的就是发布时手工跑的那几条命令，没有删减：

| 项 | 命令 |
| --- | --- |
| go | `scripts/test-release-go.py`（上一节的全仓 Go 全量，不用缓存结果，分片对账） |
| vet | `go vet ./...` |
| web | `node scripts/build-web.mjs`，然后在 `web/` 下跑 `node --test tests/*.test.mjs`（完整单测，即 `npm test` 的命令） |
| notes | `scripts/build-release-notes.py v<版本>` 输出非空，然后 `scripts/test_build_release_notes.py` |
| package | `scripts/build-windows-package.sh --version <版本>`（包内 Web 构建测试、飞书插件测试和 vet），然后 `scripts/verify-windows-package.mjs` 按 manifest 逐个核对包内文件 |

继承来的环境变量不能筛减用例。`GOFLAGS`（包括用 `go env -w` 存下的默认值）里的 `-run` 和 `NODE_OPTIONS` 里的 `--test-name-pattern`、`--test-skip-pattern` 都会让测试少跑却照样返回 0。所以 go、vet 和打包里的 Go 命令都用 `GOFLAGS=" "`（一个空格能盖过 `go env -w` 的值，不改机器设置），Web 单测和包内 Web 构建测试去掉 `NODE_OPTIONS`、`NODE_TEST_CONTEXT` 后直接用 node 跑，不经 npm，npmrc 里的 `node-options` 也带不进来。入口先核对 `web/package.json` 的 `test` 脚本仍是 `node --test tests/*.test.mjs`，不一致就失败，提示同步入口。打包里的飞书插件测试先用 `go test -list` 列出每个有测试的包的用例，再按 `go test -json` 的事件逐个对账：列出的每个用例都要真的跑过，少跑、多跑、重复、零用例、失败都会让打包失败，不只看 `ok` 或退出码。

前提：检出必须干净（没有未提交或未跟踪的文件），`web/node_modules` 已装好。入口启动时记下 HEAD，结束时再查一次；HEAD 变了或工作区变脏，整轮不算通过。这个检查只比对开头和结尾两个时刻：运行中改了文件、结束前又改回原样，或者先提交再退回原来的 HEAD，入口都发现不了，运行期间不要动这个检出。Web 版本号由同一次运行固定日期后算出，验包时要求包里的 `web_version` 与它一致，带 `.dirty` 的包验不过。

每项在自己的进程组里运行，日志单独存放。某项失败时其余项继续跑完，最后打印每项的退出码、墙钟和失败项日志的最后 40 行；Go 失败时另列失败的分片、对账不符的行、失败用例名及其所在日志路径。所有项都退出 0、所有子进程都已结束、检出没变，才打印 `release checks: PASS` 并返回 0。

本轮启动的每个进程都继承环境变量 `AHA2_RELEASE_CHECK_RUN=<本轮随机值>`。Go 分片和部分测试会另开进程组，项的进程组管不到它们。结束时，入口按这个值在 `/proc` 里找本轮留下的进程并 SIGKILL，5 秒内反复复查。日志里只写 PID 和进程名，不写命令行，因为命令行里可能带敏感参数。只认带本轮随机值的进程，不碰其他任务或其他用户的进程，也不清理共享目录。结果分两种：
- 找到过残留、复查时都已结束：只打 `WARNING`，不影响结果。`internal/workspace` 的测试单独 `go test` 也会留下 `sleep`（如 `TestKillMarkedProcessesEndsTheWholeMarkedTree` 的 `sleep 300`），那是测试自身的问题，不是检查没过。
- 5 秒后仍有本轮进程，或本轮工作目录删不干净：打 `ERROR`，列出进程或删不掉的路径，保留日志，结果是 `FAIL (cleanup failed)`，返回 1。原来就失败的项照样逐项列出，不会被清理结果盖掉。

入口自身的清理和取消有一组独立测试，用小 bash 脚本代替真实检查，几秒跑完：`python3 -B scripts/test_test_release.py`。它覆盖：通过、残留被清掉只告警、残留一直不退出（用替换 kill 函数模拟，不制造真正杀不掉的进程）、工作目录删不掉、项失败加清理问题、SIGTERM、SIGINT 加清理失败，以及等待时第二次信号。`remove_tree` 另有三例：用 Python 3.12 之前（只有 `onerror`）和 3.12 起（有 `onexc`）两种签名的假 `rmtree` 各测一次报错路径和真实异常，不管用哪个解释器跑，两种形态都覆盖到；`rmtree` 自己抛的 `TypeError` 要原样抛出。Builder 上用 `python3.10` 和 `python3` 各跑一遍。

取消：收到 SIGINT 或 SIGTERM 后不再启动新项，给每个还在跑的项的进程组发 SIGTERM，让它自己收尾（Go 入口停掉分片并删临时目录，打包脚本删掉临时构建副本），最多等 30 秒；超时或在等待时再收到一次信号，就直接 SIGKILL 剩下的进程组。之后按上面的随机值清掉本轮残留，删掉入口自己的临时目录，保留日志并打印目录，最后打印 `release checks: CANCELLED (SIGTERM)` 之类，以 128 + 第一个信号的编号退出（SIGINT 130，SIGTERM 143）。取消时如果清理失败，同样打 `ERROR` 诊断，结果写成 `CANCELLED (SIGINT); cleanup failed`，退出码不变。

- `--log-dir DIR`：在已存在的目录下保留每项的 `.log`、`.exit` 和 Go 分片日志。不传时，通过就删日志，失败或取消时保留并打印目录。
- `--package-dir DIR`：把 Windows 包留在这个空目录里。不传时包建在临时目录，跑完删除。
- `GO_BIN`、`AHA2_NODE_RUNTIME_CACHE` 照常传给各项。`TMPDIR` 决定本轮工作目录放在哪；每项的 `TMPDIR` 和 `GOTMPDIR` 指向工作目录下自己的子目录，项留下的临时文件（被结束的 go 命令的 `go-build*`、不自己清理的测试文件）随工作目录一起删掉，不留在共享的 `TMPDIR` 里。

这个入口不推送、不打标签、不上传，也不跑 `test-windows-installer.ps1`；后者需要 PowerShell，仍由 Release 工作流在 Windows 上执行。

## 快速档

适用场景：

- 独立评审 Task 的快审和定向验证；
- 本地改动后的快速回归，不想等整包跑完。

不适用：合并前终验、发布门禁、需要全量覆盖的回归。合并前仍应跑默认命令（`go test ./...`），并按平台给足 `-timeout`。

用法：

```bash
scripts/test-review-fast.sh
# 等价于
go test -short ./internal/app ./internal/httpapi ./internal/store -count=1 -timeout 300s
```

脚本会打印实际命令和耗时。`GO_BIN` 可替换 Go 可执行文件，`TEST_TIMEOUT` 可调整超时，额外参数原样传给 `go test`，例如只跑 Pet 相关用例：

```bash
scripts/test-review-fast.sh -run 'Pet'
```

## `-short` 跳过清单

只有下面这些用例会因为 `-short` 跳过。判断标准是串行实测里固定等待占大头：换更快的机器也省不下来，只能靠 `-short` 裁掉。它们都靠真实计时器或真实传输等待推进；其余用例在两种模式下完全一致。

| 包 | 用例 | 串行实测 | 跳过原因 |
| --- | --- | --- | --- |
| internal/app | TestMultiAgentFallbackCoalescesResultsWithinWakeWindow | 3.28s | 等 3s 的多 Agent 唤醒窗口 |
| internal/httpapi | TestDesktopStreamStalledAckTimesOut | 10.33s | 等真实 ACK 超时（12s） |
| internal/httpapi | TestDesktopStreamRevokedOnLogoutStopAndControlChange | 3.64s | 4 次真实 WebSocket 撤销往返 |
| internal/httpapi | TestDesktopStreamAuthExpiryClosesIdleConnection | 2.52s | 等真实 2s 认证 TTL |

默认模式（不加 `-short`）不会跳过任何用例。`-short` 只影响运行期跳过，不改变测试清单，可以用下面的命令核对：

```bash
go test -list '.*' ./internal/app ./internal/httpapi ./internal/store
```

## 关键覆盖

评审最依赖的场景在快速档里仍然真实执行，都不在跳过清单里：

- Pet 工作状态/注意力：`TestPetWorkStateShowsApprovalsAndPriorWork`、`TestPetOpenTaskAttentionReasonSeparatesWaitingKinds`（internal/app）
- Review 关联：`TestPetCodeReviewLinksMigrationAndPersistence`（internal/store）、`TestPetCompletionUsesLatestReview`、`TestPetCodeReviewRejectsSpoofedAndMismatchedLinks`（internal/app）
- Agent 继承幂等：`TestTaskAgentAPIIsolationAndConfigInheritance`（internal/httpapi）
- MCP 身份边界：`TestPetMCPPermissionsEnforcedAtCallTime`（internal/app）、`TestAgentChannelMCPRequiresCapabilityAndExposesOnlyTwoTools`（internal/httpapi）
- 只读兼容：`TestPetRequestCodeReviewCreatesReadOnlyHighTask`（internal/app）、`TestRemoteTaskMirrorIsListedAndReadOnly`、`TestSystemManagedResourcesAreReadOnly`（internal/httpapi）

定向验证都带 `-short`，看到 `--- PASS` 才说明用例真的执行了：

```bash
go test -short ./internal/app -count=1 -v \
  -run 'TestPetWorkStateShowsApprovalsAndPriorWork|TestPetOpenTaskAttentionReasonSeparatesWaitingKinds'
go test -short ./internal/store -count=1 -v -run 'TestPetCodeReviewLinksMigrationAndPersistence'
go test -short ./internal/app -count=1 -v \
  -run 'TestPetCompletionUsesLatestReview|TestPetCodeReviewRejectsSpoofedAndMismatchedLinks'
go test -short ./internal/httpapi -count=1 -v -run 'TestTaskAgentAPIIsolationAndConfigInheritance'
go test -short ./internal/app -count=1 -v -run 'TestPetMCPPermissionsEnforcedAtCallTime'
go test -short ./internal/httpapi -count=1 -v -run 'TestAgentChannelMCPRequiresCapabilityAndExposesOnlyTwoTools'
go test -short ./internal/app -count=1 -v -run 'TestPetRequestCodeReviewCreatesReadOnlyHighTask'
go test -short ./internal/httpapi -count=1 -v \
  -run 'TestRemoteTaskMirrorIsListedAndReadOnly|TestSystemManagedResourcesAreReadOnly'
```

## 测量记录

2026-12-13 在同一台 Linux builder（32 核，go1.27.4，Go 编译缓存是热的）按 v0.5.672 的发布清单计时。共享主机上同时有其他 Task 的定向测试，1 分钟负载在 2 到 22 之间：

| 提交 | 方式 | 退出码 | 墙钟 | Go 全量 |
| --- | --- | --- | --- | --- |
| `bc325755`（v0.5.672） | 逐项串行 | 0 / 0 / 0 | 135.6s / 132.6s / 133.4s | 121.7s / 118.6s / 119.4s |
| `bc325755` 加本入口 | 一键并行 | 0 | 134.8s | 134.3s |
| 夹具改用迁移模板后 | 逐项串行 | 0 | 92.0s | 77.5s |
| 夹具改用迁移模板后 | 一键并行 | 0 / 1 / 0 / 0 | 78.4s / 78.8s / 78.8s / 79.6s | 78.2s / 78.4s / 78.7s / 79.5s |
| 入口隔离过滤参数、修好取消之后（`2f320db0`） | 一键并行 | 0 / 0 | 78.8s / 74.2s | 78.7s / 74.1s |
| 同上，继承 `GOFLAGS=-run=^$`（环境变量和 `go env -w` 各一份）与 `NODE_OPTIONS=--test-skip-pattern=.` | 一键并行 | 0 | 79.6s | 79.5s |
| 同上，负例：飞书插件目录里的 `go test` 被换成零用例 | 一键并行 | 1 | 78.8s | 78.7s |
| 清理失败判非零之后（`5be08436`） | 一键并行 | 1 / 1 / 1 | 79.0s / 78.8s / 76.0s | 78.9s / 78.7s / 75.9s |
| 同上，继承过滤参数 / 负例 | 一键并行 | 0 / 1 | 79.0s / 78.8s | 79.0s / 78.7s |
| 加上三个偶发失败的测试修复（`8522fe8f`） | 一键并行 | 1 / 0 | 80.2s / 75.4s | 80.1s / 75.3s |

除 Go 以外的各项串行时都很短：vet 0.4–2.0s，Web 构建 0.5s，825 项单测 2.5–2.8s，发布说明两项 1.2s，Windows 打包 8.4–10.4s，验包 0.3s。打包里测试约 4s（包内 Web 103 项 0.5s，飞书插件测试 3.1s、vet 0.3s），其余是复制、staging、npm ci、Web 构建和三个 Windows 二进制的编译。整轮的关键路径始终是 Go 全量。

Go 全量里，原来最慢的是 httpapi 分支（约 120s，其中 shard-03 约 107s 花在顺序执行的用例上）。CPU profile 显示这一片 72% 的时间在 `store.migrate`：每个夹具都在新库上重放全部迁移。httpapi 和 app 里常用的夹具改成从 `internal/testsqlite` 模板复制已迁移的库，再用 `store.Open` 打开之后，httpapi 分支降到约 72s，app 分支从约 84s 降到约 62s。现在的关键路径是普通包那一支（约 77s，其中 `internal/workspace` 约 76s），httpapi 紧随其后。用例数没有变：每轮四个长包都启动并结束 2,073 个顶层用例，分片对账无漏无重，普通包仍是 50 个。

`2f320db0` 的三行（两轮正常、一轮继承过滤参数、一轮负例）在同一个干净提交上背靠背连跑，开跑时的 1 分钟负载 2.7–21.8，主要是上一轮自己留下的。三轮正常和带过滤的运行结果一样：Go 54 个包（四个长包 2,073 个顶层用例对账无漏无重），飞书插件 81/81 和 13/13，Web 825 项，验包 461 个文件。负例里打包按用例对账失败，列出两个包没跑的 81 个和 13 个用例，其余各项照常通过，总入口返回 1。每轮结束时入口都结束了 `internal/workspace` 测试留下的三个 `sleep` 并告警。在这之前的 `c7c0a723` 上，同样四轮所有项都过了，只因这些残留被判失败（78.8s / 79.2s / 78.8s / 78.8s），所以改成只告警。

`5be08436` 的三轮正常运行各有一个既有的偶发失败，失败的用例在本分支都没改过，入口按用例列出了失败和日志路径：
- httpapi 的 `TestOpaqueMCPResourceNamesCannotSkipLiveAuthorization` 和 `TestWorkspaceProcessMCPForPetIsScopedAndPermissionGated`：托管进程刚启动时状态还是 `starting`，测试却立刻要求 `running`。
- app 的 `TestOnboardingPetReportsItsFirstIntroduction`：裸数据库连接没设 busy_timeout，报 SQLITE_BUSY。

这些问题以纯测试提交修复（`619b51b7`、`ba04e9f8`），一起修复的还有一批用例结束前没停 Turn 的夹具（`8522fe8f`）。`8522fe8f` 第一轮失败在 `internal/gateway` 的两个探测用例上：`http: CloseIdleConnections called`，也是既有偶发。原因是响应没有正文时，连接在交给等待中的调用方之前就回到了默认 transport 的空闲池，这时并行用例的 `httptest.Server.Close` 会把它关掉。用 httptrace 的 `PutIdleConn` 钩子在这个窗口里关闭一个无关服务器，可以逐字复现两条报错；经默认 transport 发真实请求的用例改为不并行之后（`d88b0fc9`），整包运行中再没有发生“关闭空闲连接时有请求在途”的情况。另外，`5be08436` 的第四轮跑到一半时 AHA 服务重启，入口收到 SIGTERM 后按取消流程退出（143），没有残留进程和工作目录。

取消在同一台机器上实测：运行中收到 SIGTERM 或 SIGINT，以及等待收尾时再收到一次信号，入口都在 0.6 秒内以 143 或 130 退出。退出后没有带本轮标记的进程，共享 `TMPDIR` 里没有新增条目，日志都保留。

第一组里那轮退出码 1 的失败是 app 的 `TestPetStuckTaskReadsAreBatched`（`FROM turns t read 2 times … want 1`）。这个用例用全局 SQL 观察器计数，task-1054 在旧代码上单跑 100 次也复现过一次。同机上在旧代码和新代码上各做了三组复测：它所在的 shard-02 整片跑 4 次，这个用例单跑 100 次，连同排在它前面的 6 个用例跑 30 轮，都没有再出现。

2026-11-18 在 Linux builder（32 核，go1.27.4）实测，三个包各自单独执行默认模式：

| 包 | 命令 | 退出码 | 墙钟 |
| --- | --- | --- | --- |
| internal/app | `go test ./internal/app -count=1 -timeout 1800s` | 0 | 114s |
| internal/httpapi | `go test ./internal/httpapi -count=1 -timeout 1800s` | 0 | 96s |
| internal/store | `go test ./internal/store -count=1 -timeout 1800s` | 0 | 78s |

快速档 `go test -short ./internal/app ./internal/httpapi ./internal/store -count=1 -timeout 300s` 同一环境实测退出码 0，墙钟 120s（三包并行：app 119.5s、httpapi 85.4s、store 87.3s）。

`go test -json` 里 `t.Parallel` 用例的 Elapsed 含排队时间：默认并行跑时 store 有 29 个用例显示 ≥10s，但用 `-parallel 1` 复测后最长只有 0.54s。因此跳过清单以串行实测为准：对默认并行跑中最慢的候选（app/store 取 ≥5s、httpapi 取 ≥2s）逐个串行复测，最长为 app 3.28s、httpapi 10.33s、store 0.54s；候选里除上表的 4 个用例外，其余都低于 0.7s。

整包耗时主要来自每个测试新建 SQLite 并重放迁移的固定成本，而不是少数慢用例。Windows 上这项成本明显更高（历史实测 internal/app 约 624s）。`-short` 只能去掉真实计时器等待，消不掉这部分成本；在更慢的机器上跑默认套件或快速档时，可能需要通过 `TEST_TIMEOUT`（脚本）或 `-timeout`（直接调用）加大超时。
