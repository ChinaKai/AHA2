# Antigravity CLI backend

`agy` 通过 `agy acp` 的 stdio JSON-RPC 运行。AHA 在 Task Workspace 主机上启动 CLI。由宿主用户安装 agy 后，Task 可以使用该用户的默认登录，也可以选择 AHA 中导入的官方账号。Git 安全检查在 Unix 使用 Bash、Git 和 base64，在 Windows 使用 PowerShell 和 Git for Windows。

bu2 上实测，agy 1.5.20 会把 ACP HTTP MCP 的 Authorization 值和 stdio MCP 的 `env` 写入 agy 会话库。日志参数指向 `/dev/null` 时也会发生。AHA 在每个 Turn 建一个 loopback HTTP MCP 代理。agy 收到随机路径的本地 URL，代理在内存中把注册的 headers 和 bearer 注入上游请求。

## 配置

默认从 Workspace 宿主的 PATH 查找 `agy`。也可以为 AHA 服务设置 `AHA2_AGY_BIN=/usr/local/bin/agy`，或传入 `aha serve --agy-bin /usr/local/bin/agy`。SSH Workspace 使用远端路径和远端 SSH 用户的登录态。

1. 打开项目，在对应 Workspace 点「刷新状态」。检测成功后，Workspace 会显示 agy 版本、模型数量和 CLI 当前模型。模型页的「支持的 Backend」可查看 Antigravity CLI 和 ACP 文档。
2. 创建 Task 或编辑 Main Agent 配置，选择 Backend **Antigravity CLI**。模型使用方式为 **agy Official**，下拉列表来自这个 Workspace 的 ACP 检测结果。选「CLI 当前模型」会保存 `default`，也可选检测到的具体模型 ID。
3. CLI 更新、登录态变化或模型列表调整后，在同一 Workspace 再点「刷新状态」。检测失败或已选 ID 从列表消失时，编辑已有 Task 仍会回显并保留原选择。

Workspace 会保存检测到的版本、`currentModelId` 和 `availableModels[].modelId`。表单直接使用这份结果。模型列表随 Workspace 宿主和 agy 登录用户变化，由该入口刷新。

宠物设置和渠道实例设置的「模型来源」也可选择 **Antigravity CLI**。宠物优先使用自己的 Workspace 探测，其次使用同一宿主上已有探测的本地原生 Workspace。渠道使用实例宿主 Workspace 的探测。渠道默认模型用于创建会话宿主 Task，已绑定的 Task 继续使用自己的运行时设置。宠物聊天和 Pet Task 使用同一个模型设置。

### 官方账号

「模型 → agy 官方账号」右上角是「添加账号」，结构与 Codex 官方账号一致。对话框里可以用浏览器 OAuth 登录、导入 Cockpit Tools 导出的 JSON，或直接导入 AHA 服务主机的本机 agy 登录。账号卡片只显示备注、邮箱和凭据状态；列表、删除和按账号选择的行为不变。

**OAuth 登录。** 打开对话框时，AHA 在服务主机上用配置的 `agy` 可执行文件启动一次隔离的 `agy acp --login --gemini-dir <临时 profile>`（设置 `AGY_CLI_FORCE_FILE_TOKEN_STORAGE=1`），把 CLI 自己打印的授权链接显示出来。授权成功后，把浏览器地址栏中的完整 Callback URL 或授权码粘贴回对话框；AHA 只把它写入 CLI 的 stdin 并回车，不自行拼接 Google OAuth URL，也不做 token exchange。CLI 退出后，AHA 读取临时 profile 里的 token 文件、核对邮箱，再写入现有的加密凭据和账号目录。登录 10 分钟过期，同一次登录只接受一次提交；取消或过期会取消尚未提交的保存并回滚已开始的提交，不会留下“已取消但多出账号”的状态。同时进行的登录数量有上限，结束的登录记录保留一段时间后清理。失败、超时或取消会终止进程树并清理临时目录和 token。API 不返回 token 或 CLI 原始输出，日志和审计只记录登录 id、状态和错误代码。临时 profile 位于服务主机的系统临时目录，权限受限；使用相同操作系统账户的进程仍可能读取运行中的 token。

```
POST   /api/v1/agy-accounts/login
GET    /api/v1/agy-accounts/login/{id}
POST   /api/v1/agy-accounts/login/{id}/callback
DELETE /api/v1/agy-accounts/login/{id}
```

**Cockpit JSON。** 在 Cockpit Tools 的 Antigravity 账号页导出 JSON，在「选择 JSON 文件」中上传。文件为 1–25 条账号的 JSON 数组，最大 256 KiB。每条需要 `email` 和 `refresh_token`，可附带 `project_id`、`tags` 和 `notes`，AHA 忽略这三个字段。邮箱按小写匹配，refresh token 不得带空白或控制字符，最大 8 KiB。

导入时，AHA 在服务主机上用配置的 `agy` 可执行文件启动一次隔离的 ACP 会话，让 CLI 自行刷新并回写凭据。AHA 核对回写的邮箱，只保存匹配的凭据。重新导入同一邮箱会更新已有账号，失败会保留原凭据。对话框显示新增、更新和每条失败的原因。

`POST /api/v1/agy-accounts/import-json` 的请求体是导出的 JSON 数组。文件格式或总量不合规时整个请求失败。合法数组返回 `created`、`updated`、`failed`，其中 `failed` 包含从 1 开始的行号、可用的邮箱和错误代码。

**本机登录。** 对话框的「导入本机登录」读取 AHA 服务进程所在用户的本机 agy 登录，不读取 SSH 或 WSL Workspace 用户的登录。Linux/macOS 读取 `~/.gemini/antigravity-cli/antigravity-oauth-token`，只接受常规文件并限制尺寸。Windows 通过 Credential Manager 读取 Generic 凭据 `gemini:antigravity`（user `antigravity`），blob 即原生 token JSON。凭据不存在时返回 `local_login_unavailable`，读取失败返回 `local_read_failed`，格式无效返回 `invalid_native_token`。

```
POST /api/v1/agy-accounts/import-local
```

OAuth 与本机导入共用同一条原生 token 路径：解析并核对邮箱后新增账号，或更新同邮箱的已有账号；保存失败保留原凭据。

在创建 Task 或编辑 agy Agent 时，选择「agy 账号」。默认选项使用 Workspace 主机的既有登录。检测报告显示已安装 agy 但暂未取得主机模型列表时，可选择已导入账号和「CLI 当前模型」。指定其他模型时，运行中的 CLI 会验证它是否对所选账号可用。

`POST /api/v1/tasks` 接受可选的 `agy_account_id`，配合 `backend: "agy"` 和 `model_source: "agy_native"`。对 `PATCH /api/v1/tasks/{id}/agents/{agent}`，省略此字段会保留已有 agy 账号，传空字符串恢复主机默认登录。删除账号是软删除：历史 Task、Agent、Turn 和会话引用都不再阻塞删除；只有正在运行并持有该账号锁的 Turn 会让删除返回 409，等 Turn 结束后即可删除。

AHA 在同一服务进程内串行使用同一个账号，其他账号可以同时运行。CLI 的 profile 按后端会话保存在 Workspace 用户目录下的 `.aha2-agy-profiles`，与 Git checkout 分开。切换账号会开启新会话。AHA 在 Turn 内写入 `antigravity-cli/antigravity-oauth-token`，进程退出后核对邮箱和文件格式，再把刷新后的凭据写回加密存储，并清理运行时的 token 文件。POSIX profile 和 token 权限分别为 `0700` 和 `0600`，Windows 通过用户 ACL 限制访问。使用相同操作系统账户的进程仍能读取运行中的 profile。AHA 进程崩溃、无法确认远程进程退出或无法写回加密存储时，执行主机上可能保留 token 文件。恢复前确认旧进程已经退出，再按需从该 profile 安全回收或删除凭据文件。

Windows 使用 Cockpit Tools 导出的 JSON、Credential Manager 本机登录或浏览器 OAuth。AHA 启动导入验证、OAuth 登录和受管账号时会设置 `AGY_CLI_FORCE_FILE_TOKEN_STORAGE=1`。

### 检测状态

- `ready` 表示 CLI 已响应 ACP 握手并提供模型列表。
- `not_installed` 表示 Workspace 主机找不到配置的 agy 命令。核对该主机的 PATH 或 AHA 服务里的 agy 路径。
- `execution_failed` 表示版本或 ACP 检测失败。Workspace 会提示检查主机登录状态、CLI 版本、只读隔离或检测超时。

检测经 Workspace Runner 执行，agy 两步探测共用 15 秒上限。Linux（含 WSL）用 `bwrap` 将宿主文件系统挂为只读。Windows 和其他平台直接启动 ACP，CLI 可能写入本地会话状态。检测启动 ACP 时使用常规参数，只发 `initialize` 和 `session/new`，MCP 列表为空，CLI 复用宿主已有登录态。Windows 上两个 ACP 日志参数都指向 `NUL`。检测结果只保存版本、模型 ID 和固定的状态提示。

### Task API 与宠物工具

使用现有的 owner Task API `POST /api/v1/tasks` 创建任务。以下请求示例需要替换 Project 和 Workspace ID。

```json
{
  "project_id": "<git-project-id>",
  "workspace_id": "<workspace-id>",
  "title": "Antigravity CLI test",
  "request": "Read README.md and summarize the setup steps.",
  "backend": "agy",
  "model_source": "agy_native",
  "wire_model": "default",
  "filesystem": "read-only",
  "approval": "never",
  "isolation": "inplace",
  "start_mode": "manual"
}
```

`wire_model` 省略或填 `default` 时使用 CLI 当前模型。指定模型时，填写 ACP 返回的 `models.availableModels[].modelId`。AHA 每次启动或恢复会话时检查该 ID，并在需要时调用 `session/set_model`。CLI 不可用、指定模型不可用或会话无法恢复时，当前 Turn 会报告失败。`session/load` 和其他 ACP 握手请求共用 45 秒上限，长会话重放超时会导致续接失败。

宠物调用 `aha_create_task` 时可传 `model_source: "agy_native"` 并省略 `model_id`。创建时省略 `wire_model` 会使用 CLI 当前模型。调用 `aha_task_config` 的 `update_agent` 动作时，可在 `input` 中传 `wire_model: "default"` 恢复使用 CLI 当前模型。

## 工作区与工具权限

| 有效 filesystem | agy 模式 | 原生工具行为 |
| --- | --- | --- |
| `read-only` | `plan` | 由 agy 的只读模式限制写入，AHA 在启动前后核对 Git 指纹。 |
| `workspace-write` | `accept-edits` | agy 自动批准其认定在会话工作区内的编辑。AHA 拒绝收到的 `edit` 和 `execute` 审批请求。 |
| `danger-full-access` | `default` | 执行进程追加 `--dangerously-skip-permissions`，原生工具操作受宿主用户权限约束。只有此档的执行启动使用该参数。 |

两个可写档位都要求 approval 为 `never` 或 `auto`，缺失或其他值时回落到 `read-only`。只读 Task、只读 Workspace 和缺失 filesystem 也使用 `plan`。不支持的非空 filesystem 会报错。

- 只读 Turn 要求 Git 工作区根目录。AHA 核对 HEAD、索引、tracked 内容变化及 Git 可见的 untracked 文件。检测到变化会使 Turn 失败，变更留在原地供检查。每次采样上限为 30 秒。非 Git Workspace 中的只读 Turn、Git 列为未跟踪目录的嵌套仓库，以及采样超时的大仓库，都会因无法完成指纹检查而失败。
- `workspace-write` 仅支持独立的 linked Task worktree。AHA 在 agy 宿主校验配置的 Workspace 根，工作目录设为 Task worktree。inplace 组合在启动 ACP 前拒绝，因为 `accept-edits` 可直接改写 checkout 的 `.git/config` 和 hooks。Windows 和 Unix 都支持在 Workspace 根旁启动 linked worktree。
- agy 1.5.20 的 `accept-edits` 会自动批准会话工作区内的编辑，包括 linked worktree 根目录的 `.git` 指针。AHA 在启动前和进程退出后读取指针原始字节，核对解析结果为该 Workspace 的 `<common>/worktrees/<name>`，并核对 Git 管理目录中的反向链接。发现变更会使 Turn 失败。AHA 保留现场，后续受保护的 Git 路径会先校验指针。只读指纹在元数据校验通过后使用已核验的 Git 目录。AHA 工作区 Git 调用禁用 fsmonitor 和 hooks。
- 这些检查覆盖 Task 根的 Git 指针及其解析结果。原生编辑的其他文件、链接解析和运行期间的操作仍由 agy 和宿主权限约束。只读 Git 指纹能发现两次检查之间留存的 Git 可见变化。
- 非 full access 时，AHA 仅对当前活跃会话里以 `mcp_` 开头且 `kind=other` 的请求选择单次放行。full access 进程通常跳过权限请求，收到合法的当前活跃会话请求时按单次放行处理。跨会话、取消中和重复 option ID 继续受校验。
- agy 可以调用已注册 MCP 服务器公开的工具。AHA 取消了 agy 的逐 Turn 工具硬白名单，避免 ACP 中工具扁平名称或连字符处理随版本变化时误拒。内置工具由端点校验 Turn capability 和各自的读写权限。外部 MCP 的权限粒度取决于注册范围和服务自身的授权。
- HTTP 代理只转发本 Turn 注册的 MCP 端点。带认证的上游必须使用 HTTPS 或本机 loopback HTTP。普通 Turn 默认注入带 bearer 的 Core MCP，因此控制面的 Agent API `EffectiveURL` 必须满足同一要求。代理拒绝上游重定向，并保留 `Mcp-Session-Id` 等 MCP 传输头。agy 探测 `server/discover` 收到标准 `-32601` 后会继续发送 `initialize`。
- SSH Workspace 通过现有 Agent API stdio 隧道访问远端 loopback。代理启动失败时 Turn 会报错。原生 Workspace 直连本机代理。带 HTTP MCP 的 WSL Workspace 需要有可用的 loopback 隧道。
- 随机 URL 在本 Turn 内具备访问对应 MCP 端点的能力。内置工具仍按 Turn capability 和各自的读写策略校验。Turn 结束或取消后代理关闭，agy 会话库中的旧 URL 随即失效。恢复会话时会重新注册本 Turn 的 URL。
- HTTP MCP 的凭据只留在 AHA 代理侧。agy 进程不带 AHA Agent API bearer，需用已注册的 MCP 工具访问 AHA。只有 Agent Control HTTP API 提供的能力在 agy 中不可用，例如附件字节上传。带 `env` 的 stdio MCP 注册会在启动 CLI 前报错。
- agy 会把 MCP 工具名扁平化。服务名在注册检查中按大小写和连字符归一，归一后重名或存在下划线分隔的前缀冲突会拒绝启动。实际向 ACP 注册时保留原服务名。普通 Main Turn 默认注入的 `aha2_collab`、`aha2_core`、`aha2_knowledge`、`aha2_workspace` 互不冲突。协作方式、知识开关和工作区绑定会影响实际列表。
- 默认绑定工作区的可写 Main Turn 可使用 `workspace_process_start` 和 `workspace_process_stop`。只读 Task、只读权限快照和只读工作区没有这两项工作区写工具。托管进程启动会检查 cwd，进程本身继承宿主权限。MCP 工具可以在各自的服务能力范围内执行命令或产生副作用。
- AHA 在取消或超时时先向活跃会话发送 `session/cancel`，随后关掉 stdin，需要时终止进程树。正常 `end_turn` 后，关掉 stdin 会给 CLI 留 8 秒自行退出。超出宽限时，AHA 取消运行并有界地等待。终止操作得到 runner 确认时会记录固定告警，并继续完成 Turn 校验。Windows SSH 连接取消只能确认传输关闭。进程树清理无法确认或进程异常退出时，Turn 失败，并保留已收到的文本。ACP 原始流和 stderr 不进入 AHA 日志。CLI 的 ACP 日志参数指向 `/dev/null`。CLI 自身仍会写运行日志和会话数据。
- AHA 在下一次工具调用开始时，把此前合并好的文本写为一条 Update。收尾和工作区校验通过后，`end_turn` 前的最后一条消息写为 Turn 答复。校验失败或收尾出错时，这条文本作为独立 Update 保留。工具状态和用量通知可以穿插在同一条消息里。
- agy 1.5.20 在工具权限被拒绝后可能以 `end_turn` 结束，却不发送任何 `agent_message_chunk`。AHA 只在“本轮至少有一个工具最终状态为 `completed`”时，才把这种无文本的 `end_turn` 判为成功，并用工具名和最终状态生成一条简短摘要作为 Turn 结果，例如 `write_file 1 次（完成 1）、run_command 1 次（失败 1）`。如果所有工具都是 `failed`、`pending` 或 `in_progress`、没有任何工具完成，Turn 仍以 ExitCode 1 失败，但同样的摘要会放进 backend result 并写进失败原因，供查看。既没有文本、也没有任何工具调用的 `end_turn` 也仍会失败；`cancelled`、`max_tokens`、`max_turn_requests`、`refusal` 等停止原因的语义不变。

## 验证

### Windows 本地验收

在 Windows PowerShell 中运行下面的测试。测试使用模拟 ACP 和临时 Git 仓库，无需登录 agy 或连接渠道。

```powershell
go test ./internal/backend ./internal/workspace ./internal/execution -run 'TestAgyWindowsAdapter|TestAgyWorkspaceChecks|TestAgyInplaceWorkspaceWriteIsRejected|TestDetectAgyDirectACP|TestDetectUsesSSHRunnerTargetPlatform|TestWindowsSSHBootstrapPreservesRawStdin' -count=1 -v
```

使用预编译的测试二进制时，在三个文件所在的目录执行：

```powershell
.\backend.windows.test.exe -test.run 'TestAgyWindowsAdapter|TestAgyWorkspaceChecks' -test.count=1 -test.v
.\workspace.windows.test.exe -test.run 'TestDetectAgyDirectACP|TestDetectUsesSSHRunnerTargetPlatform|TestWindowsSSHBootstrapPreservesRawStdin' -test.count=1 -test.v
.\execution.windows.test.exe -test.run '^TestAgyInplaceWorkspaceWriteIsRejected$' -test.count=1 -test.v
```

1. 用运行 AHA 的同一个 Windows 用户执行 `Get-Command agy` 和 `agy --version`。把一个有初始提交的临时 Git 仓库加为本地原生 Workspace，刷新状态，核对 agy 版本、模型列表和 CLI 当前模型。
2. 选 `Antigravity CLI`，用默认的根旁 linked worktree 分别启动只读和 `workspace-write` Task，确认两者都能回复。用 `workspace-write` 验证根旁 worktree 内的原生编辑自动通过，越界编辑和需审批的原生命令被拒绝。
3. 从宠物设置保存「CLI 当前模型」并验证回读、聊天回复与 Pet Task 的 backend。刷新渠道宿主 Workspace，在渠道设置保存一个检测到的模型并重新打开验证回读。用测试渠道或本地回放创建新会话，检查私聊和群聊 Task 的 backend 都是 `agy`，且群聊保留只读权限。

### Linux 验证

```bash
go test ./internal/backend ./internal/execution ./internal/app ./internal/httpapi ./internal/workspace
go vet ./...
go build ./...
```

在已登录 agy 且可运行 `bwrap` 的 Linux 主机上，单独运行下列测试可复用产品的只读检测代码。输出包含版本、当前模型和可选模型 ID。

```bash
AHA2_TEST_AGY=1 go test ./internal/workspace -run '^TestDetectAgyReal$' -count=1 -v
```

在有 agy 登录态的 Linux 宿主上，可用合成凭据验证 HTTP MCP 代理、只读文件读取、跨进程续聊和取消。测试逐字节检查对应会话数据库以及日志，并确认代理 URL 在 Turn 结束后失效。

```bash
AHA2_TEST_AGY=1 go test ./internal/execution -run '^TestAgyRealACP$/^proxy_resume_cancel$' -count=1 -v
```

同一测试验证 `workspace-write` 的 worktree 内编辑、越界写入和需审批的命令被拒、`danger-full-access` 的根外编辑，以及 `plan` 下文件保持原样。Git 元数据用例验证 worktree 指针发生变化后 Turn 失败，并确认 inplace + workspace-write 在 ACP 启动前被拒。部分用例也检查静默 `end_turn` 的工具摘要及成功判定。

```bash
AHA2_TEST_AGY=1 go test ./internal/execution -run '^TestAgyRealACP$/^(worktree_inside_edit|outside_write_rejected|full_access_outside_workspace|read_only_no_write|git_marker_edit_fails_turn|inplace_git_config_blocked|tool_only_end)$' -count=1 -v
```

设置 `AHA2_TEST_AGY_SSH=1` 可在同一台宿主上用临时 OpenSSH daemon 和测试密钥验证真实 agy 经 SSH runner 在两个可写权限档位下执行原生写入。full access 用例还覆盖 Node stdio MCP 隧道。测试需要 `sshd`、`ssh-keygen`、Node 和可启动测试 daemon 的用户权限。

```bash
AHA2_TEST_AGY=1 AHA2_TEST_AGY_SSH=1 go test ./internal/execution -run '^TestAgyRealACP$/^ssh_worktree_(full_access|write)$' -count=1 -v
```
