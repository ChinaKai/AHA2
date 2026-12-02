# Antigravity CLI backend

`agy` 通过 `agy acp` 的 stdio JSON-RPC 运行。AHA 在 Task Workspace 宿主上启动 CLI，使用该用户已有的 agy 登录态和会话存储。CLI 需要由宿主用户提前安装并登录。Git 安全检查在 Unix 使用 Bash、Git 和 `stat`，在 Windows 使用 PowerShell 和 Git for Windows。

bu2 上实测，agy 1.5.20 会把 ACP HTTP MCP 的 Authorization 值和 stdio MCP 的 `env` 写入 agy 会话库。日志参数指向 `/dev/null` 时也会发生。AHA 在每个 Turn 建一个 loopback HTTP MCP 代理。agy 收到随机路径的本地 URL，代理在内存中把注册的 headers 和 bearer 注入上游请求。

## 配置

默认从 Workspace 宿主的 PATH 查找 `agy`。也可以为 AHA 服务设置 `AHA2_AGY_BIN=/usr/local/bin/agy`，或传入 `aha serve --agy-bin /usr/local/bin/agy`。SSH Workspace 使用远端路径和远端 SSH 用户的登录态。

1. 打开项目，在对应 Workspace 点「刷新状态」。检测成功后，Workspace 会显示 agy 版本、模型数量和 CLI 当前模型。模型页的「支持的 Backend」可查看 Antigravity CLI 和 ACP 文档。
2. 创建 Task 或编辑 Main Agent 配置，选择 Backend **Antigravity CLI**。模型使用方式为 **agy Official**，下拉列表来自这个 Workspace 的 ACP 检测结果。选「CLI 当前模型」会保存 `default`，也可选检测到的具体模型 ID。
3. CLI 更新、登录态变化或模型列表调整后，在同一 Workspace 再点「刷新状态」。检测失败或已选 ID 从列表消失时，编辑已有 Task 仍会回显并保留原选择。

Workspace 会保存检测到的版本、`currentModelId` 和 `availableModels[].modelId`。表单直接使用这份结果。模型列表随 Workspace 宿主和 agy 登录用户变化，由该入口刷新。

宠物设置和渠道实例设置的「模型来源」也可选择 **Antigravity CLI**。宠物优先使用自己的 Workspace 探测，其次使用同一宿主上已有探测的本地原生 Workspace。渠道使用实例宿主 Workspace 的探测。渠道默认模型用于创建会话宿主 Task，已绑定的 Task 继续使用自己的运行时设置。宠物聊天和 Pet Task 使用同一个模型设置。

### 检测状态

- `ready` 表示 CLI 已响应 ACP 握手并提供模型列表。
- `not_installed` 表示 Workspace 主机找不到配置的 agy 命令。核对该主机的 PATH 或 AHA 服务里的 agy 路径。
- `execution_failed` 表示版本或 ACP 检测失败。Workspace 会提示检查主机登录状态、CLI 版本、只读隔离或检测超时。

检测经 Workspace Runner 执行，agy 两步探测共用 15 秒上限。Linux（含 WSL）用 `bwrap` 将宿主文件系统挂为只读。Windows 和其他平台直接启动 ACP，CLI 可能写入本地会话状态。检测仅发 `initialize` 和 `session/new`，MCP 列表为空，CLI 复用宿主已有登录态。Windows 上两个 ACP 日志参数都指向 `NUL`。检测结果只保存版本、模型 ID 和固定的状态提示。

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

宠物调用 `aha_create_task` 时可传 `model_source: "agy_native"` 并省略 `model_id`。创建时省略 `wire_model` 会使用 CLI 当前模型。调用 `aha_update_task_agent` 切换模型时，可用 `wire_model: "default"` 恢复使用 CLI 当前模型。

## 工作区与工具权限

- 只读 Turn 要求 Git 工作区根目录，启动时强制切到 `plan`。AHA 在进程启动前和退出后核对 HEAD、索引、tracked 内容变化及 Git 可见的 untracked 文件。检测到变化会使 Turn 失败，变更留在原地供检查。每次采样上限为 30 秒。非 Git Workspace 中的只读 Turn（包括 inplace Task）、Git 列为未跟踪目录的嵌套仓库，以及采样超时的大仓库，都会因无法完成 fingerprint 而失败。
- 写 Turn 使用 `default` 模式。worktree Task 以准备好的 Task worktree 为工作目录，inplace Task 以配置的 Workspace 根为工作目录。若 inplace Task 已保存的工作目录非空，且路径清理后与 Workspace 根不一致，agy 会拒绝启动。
- `workspace-write` 只允许通过路径检查的原生写入，授权根是配置的 Workspace 根。AHA 在 agy 宿主核验物理 Workspace 根和已准备的 worktree。相对目标以 Task 工作目录解析。如果 worktree 在 Workspace 根外，worktree 内的文件也在授权范围外。其他 Task 的 worktree 若位于 Workspace 根内，其中满足检查的文件可被写入。
- Windows 的只读和 `workspace-write` Turn 都可以从默认的根旁 worktree 启动，并执行各自的 Git 检查。原生写入仍以配置的 Workspace 根为边界。写入检查要求根路径的大小写与磁盘上的实际路径一致，遇到重解析点也会拒绝。如果把 worktree 放在根内的 `.aha2-worktrees/` 下，建议将 `.aha2-worktrees/` 加到主检出的 `.git/info/exclude`，防止只读指纹将这些 worktree 当成未跟踪内容。
- `danger-full-access` 下，AHA 对原生 `write_file` 的授权不检查目标路径，并允许 `run_command` 等 ACP `execute` 工具。实际执行受 agy 工具和宿主用户权限约束。
- agy 本身可以访问宿主用户可访问的文件。只读 Turn 的 Git 检查只覆盖工作区内 Git 可见的变更，范围外的路径、Git 忽略文件和在两次检查间恢复的变更无法通过该检查发现。审批时的路径检查覆盖请求当时的文件系统状态。检查和工具实际打开文件分两步，宿主需要负责阻止并发进程替换路径。
- MCP 使用 AHA 已有的 Turn 注册和工具许可名单。HTTP 代理只转发本 Turn 注册的 MCP 端点。带认证的上游必须使用 HTTPS 或本机 loopback HTTP。普通 Turn 默认注入带 bearer 的 Core MCP，因此控制面的 Agent API `EffectiveURL` 必须满足同一要求。代理拒绝上游重定向，并保留 `Mcp-Session-Id` 等 MCP 传输头。agy 探测 `server/discover` 收到标准 `-32601` 后会继续发送 `initialize`。
- SSH Workspace 通过现有 Agent API stdio 隧道访问远端 loopback。代理启动失败时 Turn 会报错。原生 Workspace 直连本机代理。带 HTTP MCP 的 WSL Workspace 需要有可用的 loopback 隧道。
- 随机 URL 在本 Turn 内具备访问对应 MCP 端点的能力。内置工具仍按 Turn capability 和各自的读写策略校验。Turn 结束或取消后代理关闭，agy 会话库中的旧 URL 随即失效。恢复会话时会重新注册本 Turn 的 URL。
- HTTP MCP 的凭据只留在 AHA 代理侧。agy 进程不带 AHA Agent API bearer，需用已注册的 MCP 工具访问 AHA。只有 Agent Control HTTP API 提供的能力在 agy 中不可用，例如附件字节上传。带 `env` 的 stdio MCP 注册会在启动 CLI 前报错。
- AHA 可为匹配本 Turn 许可名单的 MCP 工具和获准的原生工具返回 `allow_once`。两个可写档位都要求 approval 为 `never` 或 `auto`，缺失或其他值时按只读运行。只读 Task、只读 Workspace 或缺失、无效的 filesystem 均不给原生写权限。仅 `workspace-write` 要求 `rawInput.Path` 与其他已提供路径字段一致，并在 agy 宿主检查路径，拒绝越界、父级穿越、符号链接、硬链接、非普通文件和 `.git` 路径。只有有效的 `danger-full-access` 授权原生命令。
- agy 会把 MCP 工具名扁平化。服务名把 `-` 归一成 `_` 后，若两个命名空间相同，或其中一个加 `_` 后是另一个的前缀，agy Turn 会在注册时失败。普通 Main Turn 默认注入的 `aha2_collab`、`aha2_core`、`aha2_knowledge`、`aha2_workspace` 互不冲突。协作方式、知识开关和工作区绑定会影响实际列表。
- `plan` 和 `default` 都按 AHA 提供的工具许可名单放行 MCP，端点继续独立检查权限。默认绑定工作区的可写 Main Turn 可使用 `workspace_process_start` 和 `workspace_process_stop`。只读 Task、只读权限快照和只读工作区没有这两项工作区写工具。托管进程启动会检查 cwd，进程本身继承宿主权限。原生 `write_file` 的路径限制只覆盖 ACP 文件审批。已授权的 MCP 工具可在自己的服务能力范围内执行命令或产生副作用。
- AHA 在取消或超时时先向活跃会话发送 `session/cancel`，随后关掉 stdin，需要时终止进程树。ACP 原始流和 stderr 不进入 AHA 日志。CLI 的 ACP 日志参数指向 `/dev/null`。CLI 自身仍会写运行日志和会话数据。
- agy 1.5.20 在工具权限被拒绝后可能以 `end_turn` 结束，却不发送任何 `agent_message_chunk`。AHA 只在“本轮至少有一个工具最终状态为 `completed`”时，才把这种无文本的 `end_turn` 判为成功，并用工具名和最终状态生成一条简短摘要作为 Turn 结果，例如 `write_file 1 次（完成 1）、run_command 1 次（失败 1）`。如果所有工具都是 `failed`、`pending` 或 `in_progress`、没有任何工具完成，Turn 仍以 ExitCode 1 失败，但同样的摘要会放进 backend result 并写进失败原因，供查看。既没有文本、也没有任何工具调用的 `end_turn` 也仍会失败；`cancelled`、`max_tokens`、`max_turn_requests`、`refusal` 等停止原因的语义不变。

## 验证

### Windows 本地验收

在 Windows PowerShell 中运行下面的测试。测试使用模拟 ACP 和临时 Git 仓库，无需登录 agy 或连接渠道。

```powershell
go test ./internal/backend ./internal/workspace ./internal/execution -run 'TestAgyWindowsAdapter|TestAgyWorkspaceChecks|TestAgyInplaceWriteTurnReachesACP|TestDetectAgyDirectACP|TestDetectUsesSSHRunnerTargetPlatform|TestWindowsSSHBootstrapPreservesRawStdin' -count=1 -v
```

使用预编译的测试二进制时，在三个文件所在的目录执行：

```powershell
.\backend.windows.test.exe -test.run 'TestAgyWindowsAdapter|TestAgyWorkspaceChecks' -test.count=1 -test.v
.\workspace.windows.test.exe -test.run 'TestDetectAgyDirectACP|TestDetectUsesSSHRunnerTargetPlatform|TestWindowsSSHBootstrapPreservesRawStdin' -test.count=1 -test.v
.\execution.windows.test.exe -test.run '^TestAgyInplaceWriteTurnReachesACP$' -test.count=1 -test.v
```

1. 用运行 AHA 的同一个 Windows 用户执行 `Get-Command agy` 和 `agy --version`。把一个有初始提交的临时 Git 仓库加为本地原生 Workspace，刷新状态，核对 agy 版本、模型列表和 CLI 当前模型。
2. 选 `Antigravity CLI`，用默认的根旁 linked worktree 分别启动只读和 `workspace-write` Task，确认两者都能回复。用 `workspace-write` 验证根旁 worktree 内的相对和绝对写入都被拒绝，再用根内 worktree 验证可以写入普通文件。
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

同一测试验证 `workspace-write` 的 Workspace 内写入、根外拒绝、`danger-full-access` 的根外写入，以及有工具完成时静默 `end_turn` 的摘要结果；越界写被拒且没有任何工具完成时静默 `end_turn` 仍然失败。

```bash
AHA2_TEST_AGY=1 go test ./internal/execution -run '^TestAgyRealACP$/^(worktree_workspace_root_write|outside_write_rejected|full_access_outside_workspace|inplace_write|tool_only_end)$' -count=1 -v
```

设置 `AHA2_TEST_AGY_SSH=1` 可在同一台宿主上用临时 OpenSSH daemon 和测试密钥验证真实 agy 经 SSH runner 在两种 Task 隔离模式下执行原生写入。worktree 用例还覆盖 Node stdio MCP 隧道。测试需要 `sshd`、`ssh-keygen`、Node 和可启动测试 daemon 的用户权限。

```bash
AHA2_TEST_AGY=1 AHA2_TEST_AGY_SSH=1 go test ./internal/execution -run '^TestAgyRealACP$/^ssh_(worktree_full_access|inplace_write)$' -count=1 -v
```
