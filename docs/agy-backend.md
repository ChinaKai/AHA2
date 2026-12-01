# Antigravity CLI backend

`agy` 通过 `agy acp` 的 stdio JSON-RPC 运行。AHA 在 Task Workspace 宿主上启动 CLI，使用该用户已有的 agy 登录态和会话存储。验证环境为 bu2 上的 agy 1.5.20。CLI 需要由宿主用户提前安装并登录。此实现依赖 Bash 和 Git。

**验收暂停。** bu2 上的 agy 1.5.20 会把 ACP HTTP MCP 的 Authorization 值写入本机 agy 会话库，即使把 ACP 日志指向 `/dev/null`。只用合成标记复现了这个行为。当前实现会在启动 CLI 前拒绝带 bearer、headers 或 stdio env 的 MCP 注册。AHA 的默认 Turn 会注入需要 capability 的 Core MCP，因此这类 Turn 会明确报错。

## 配置

默认从 Workspace 宿主的 PATH 查找 `agy`。也可以为 AHA 服务设置 `AHA2_AGY_BIN=/usr/local/bin/agy`，或传入 `aha serve --agy-bin /usr/local/bin/agy`。SSH Workspace 使用远端路径和远端 SSH 用户的登录态。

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

`wire_model` 省略或填 `default` 时使用 CLI 当前模型。指定模型时，填写 ACP 返回的 `models.availableModels[].modelId`。AHA 每次启动或恢复会话时检查该 ID，并在需要时调用 `session/set_model`。CLI 不可用、指定模型不可用或会话无法恢复时，当前 Turn 会报告失败。v1 通过 Task API 选择该 backend。

## 工作区与工具权限

- 只读 Turn 要求 Git 工作区根目录，启动时强制切到 `plan`。AHA 在进程启动前和退出后核对 HEAD、索引、tracked 内容变化及 Git 可见的 untracked 文件。检测到变化会使 Turn 失败，变更留在原地供检查。
- 写 Turn 使用 `default` 模式。Task 需要配置 `isolation: "worktree"`，AHA 会在宿主上确认工作目录是独立的 Git worktree。
- agy 本身可以访问宿主用户可访问的文件。以上检查只覆盖工作区内 Git 可见的变更，范围外的路径、Git 忽略文件和在两次检查间恢复的变更无法通过该检查发现。该 backend 的边界是 Git worktree 和进程用户权限。
- MCP 使用 AHA 已有的 Turn 注册和工具许可名单。不含凭据的注册经 ACP stdin 传递。AHA 仅选择明确匹配本 Turn 注册和许可名单的 MCP 工具的 `allow_once`。其余请求被拒绝，包含需要额外授权的原生命令。内置 AHA MCP 仍以 Turn capability 和各自的读写策略校验调用。agy 探测 `server/discover` 收到标准 `-32601` 后会继续发送 `initialize`。
- AHA 在取消或超时时先向活跃会话发送 `session/cancel`，随后关掉 stdin，需要时终止进程树。ACP 原始流和 stderr 不进入 AHA 日志。CLI 的 ACP 日志参数指向 `/dev/null`。CLI 自身仍会写运行日志和会话数据。

## 验证

```bash
go test ./internal/backend ./internal/execution ./internal/app ./internal/httpapi ./internal/workspace
go vet ./...
go build ./...
```

在已有 agy 登录态的 Linux 宿主上运行真实集成测试。测试在临时 Git worktree 里读写测试文件，验证本地无认证 MCP HTTP 握手和工具调用、跨进程续聊、plan 模式与取消。未设置开关时 CI 会跳过该测试。bu2 在发现凭据持久化后暂停了真实验收。原始实测已收到 MCP 工具结果、读取了测试文件，写文件、续聊及取消仍待验收。

```bash
AHA2_TEST_AGY=1 go test ./internal/execution -run '^TestAgyRealACP$' -count=1 -v
```
