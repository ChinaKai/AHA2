# Task Agent 模型源配置

Task Agent 的运行时模型由「模型源 + 模型」共同决定。Owner 通过 Task 详情页或
`PATCH /api/v1/tasks/{id}/agents/{agent}` 修改，宠物（pet）通过 MCP 工具
`aha_task_config` 的 `update_agent` 动作修改。自动协作 Task 的 Main 也可以用
`aha2_collab.collab_agent_config` 修改自己 Task 内已有子 Agent 的模型，或在
`collab_batch_submit` 派发时用同一组模型字段为子 Agent 选择模型和托管账号（可选项用
`collab_runtime_options` 查询）。这些入口共用服务端校验、持久化和配置事件逻辑。

模型源切换必须真实生效：请求被拒绝、被忽略或没有产生变化时，API 不会再返回
看似成功的 200 空操作。

## 模型源

| `model_source` | 含义 | 选择方式 |
| --- | --- | --- |
| `provider`（别名 `env`） | Env Provider 模型，使用 Provider 的凭据与 Env Group | 必须提供 `model_id` |
| `official`（别名 `codex_official`） | Codex Official | 工作区登录可使用 CLI 默认模型。托管模式提供 `codex_account_id` + `wire_model` |
| `claude_native` | Claude Official | 使用工作区登录，可提供 `wire_model` 或目录中的 Claude 官方模型 `model_id` |
| `agy_native` | agy Official | 工作区登录可使用 CLI 当前模型。托管模式提供 `agy_account_id` |

`model_source` 省略时按以下顺序推断：

1. 提供了 `model_id`：使用该目录模型自身的模型源；
2. 未提供 `model_id`：沿用当前 Agent 运行时的模型源（仅适用于不切换模型的编辑）。

因此 `{"model_id": "<official 目录模型>"}` 会切换到 official，而不是继续停留在
provider。反过来，`model_source=provider` 搭配 official/claude_native 目录模型会返回
`model_source_mismatch`，不会静默忽略 `model_id`。

新建 Task、Owner 的运行时编辑，以及宠物编辑 Main 或子 Agent 时均可指定 `account_mode`。

- `workspace` 使用该 Workspace 主机的 CLI 登录。多个 Task 和手动 CLI 共用登录、额度和会话。AHA 不展示这份额度。工作区登录不可用时，本轮失败并标明 Workspace，账号选择保持原样。
- `managed` 需要对应的托管账号 ID。Codex 所选模型必须在该账号的 `available_models` 里。Claude 当前只支持工作区登录，Provider 沿用 Env Group。

旧请求可以省略 `account_mode`。升级时，已有 Codex 和 agy 托管快照保留账号 ID，agy 默认登录和 Claude 原生登录回填为 `workspace`。Provider 快照保留 Env Group。

## Owner HTTP API

```text
PATCH /api/v1/tasks/{task}/agents/{agent}
```

托管 Codex 的请求体示例：

```json
{
  "model_source": "official",
  "account_mode": "managed",
  "wire_model": "gpt-5.1-codex",
  "codex_account_id": "account_example",
  "backend": "codex",
  "reasoning_effort": "high",
  "filesystem": "workspace-write",
  "approval": "never",
  "fast_mode": false
}
```

成功响应：

```json
{
  "ok": true,
  "status": "updated",
  "changed": true,
  "agent": { "task_id": "task_example", "agent_id": "main", "...": "..." }
}
```

- `status=updated`、`changed=true` 表示新配置已保存，下一个 Turn 使用。运行期间也可以保存。当前 Turn 继续用启动时的快照和会话，切换账号后的下一轮会新建 Backend Session。
- `status=unchanged`、`changed=false`：请求与当前运行时完全一致，没有写库，也不会
  生成重复的运行时快照。调用方应把这种情况视为“已经是目标状态”，而不是切换失败。
  子 Agent 提交 `inherit_main=false` 属于关联状态变化：即使快照内容相同也会返回
  `updated` 并落库，之后 Main 的更新不再覆盖它。

示例：Official → Provider

```bash
curl -sS -X PATCH \
  -H "Authorization: Bearer $AHA_TOKEN" \
  -H 'Content-Type: application/json; charset=utf-8' \
  -d '{"model_source":"provider","model_id":"model_example"}' \
  http://127.0.0.1:<port>/api/v1/tasks/<task>/agents/main
```

示例：Provider → Official（必须使用该账号实际提供的 wire model）

```bash
curl -sS -X PATCH \
  -H "Authorization: Bearer $AHA_TOKEN" \
  -H 'Content-Type: application/json; charset=utf-8' \
  -d '{"model_source":"official","codex_account_id":"account_example","wire_model":"gpt-5.1-codex"}' \
  http://127.0.0.1:<port>/api/v1/tasks/<task>/agents/main
```

`$AHA_TOKEN` 是 Owner 会话凭据，只应通过环境变量或凭据管理器传入，不要写进脚本、
日志或提交记录。Agent API 的 Turn Token 不能调用该 Owner 接口。

## 宠物 MCP

`POST /api/v1/pet/mcp` 只接受 loopback 请求，并且每个请求都必须携带宠物 Task 自己的
Turn capability（`AHA2_AGENT_API_TOKEN`）；loopback 地址本身不是身份，匿名、其他
Task 的 capability 以及带转发头的请求都会被拒绝。工具
`aha_task_config` 的 `update_agent` 动作接收与 Owner API 一致的模型字段。
旧名 `aha_update_task_agent` 仍接受原来的平铺参数。省略 `agent_id` 或传入 `main` 时编辑 Main，显式传入的 `account_mode` 会参与模型源校验。Main 请求若包含 `inherit_main`，返回 `agent_config_field_forbidden`。
要改另一个可管理 Task 下的已有子 Agent，在 `input` 里传入它的 `agent_id`，例如
`"agent_id": "sub-001"`。子 Agent 只接受模型、账号选择（包括 `account_mode`）、推理强度、
Fast Mode 和 `inherit_main`。请省略 `filesystem`、`approval` 和其他运行时字段。

两个 MCP 入口都要求子 Agent 没有活动 Turn。若子 Agent 仍在运行，等它结束后再调用。
设置 `inherit_main=true` 会恢复继承 Main 运行时。若继承会连带修改子 Agent 的权限、代理、
工作区或流设置，调用会被拒绝。子 Agent 的运行权限始终受 Main 上限约束。

```json
{
  "jsonrpc": "2.0",
  "id": 1,
  "method": "tools/call",
  "params": {
    "name": "aha_task_config",
    "arguments": {
      "action": "update_agent",
      "input": {
        "task_id": "task_example",
        "model_source": "provider",
        "model_id": "model_example"
      }
    }
  }
}
```

工具结果直接包含 Agent 与该次操作的状态：

```json
{
  "task_id": "task_example",
  "agent_id": "main",
  "model_source": "provider",
  "model_id": "model_example",
  "ok": true,
  "status": "updated",
  "changed": true
}
```

调用方必须携带宠物 Task 自己的 Turn capability（`Authorization: Bearer <AHA2_AGENT_API_TOKEN>`）。
loopback 入口本身不识别调用者，`create_tasks` 又是宠物全局权限，所以该写工具还会校验
Token 身份必须为 `task_pet`：无 Token、其他 Task 的合法 Token 都会在读写任何 Task 状态前
返回 `pet_identity_required`；无效或过期 Token 在入口直接返回 401
`agent_capability_invalid`，不会执行 JSON-RPC 工具。

调用仍受宠物权限约束：需要 Owner 开启 `create_tasks`（与 `aha_update_task`、
`aha_start_task` 等写操作相同）。权限不足、Task 不存在、Task 已完成/只读等都会返回
MCP `isError: true`，并在文本中给出稳定错误码，不会返回成功。

## 错误码

Owner HTTP 接口的配置错误返回 4xx。MCP 通常在工具错误文本中给出同样的稳定错误码。Main
协作配置工具对活动子 Agent 返回 HTTP 409。HTTP 错误响应示例：

```json
{"ok": false, "error": "model_source_mismatch", "message": "模型 \"...\" 属于模型源 official，不能通过 model_source=provider 选择"}
```

| `error` | HTTP | 含义 |
| --- | --- | --- |
| `model_source_invalid` | 400 | `model_source` 超出上表的取值范围 |
| `model_source_mismatch` | 400 | 显式模型源与 `model_id` 所属模型源冲突 |
| `model_not_found` | 400 | `model_id` 不存在或已删除 |
| `model_required` | 400 | provider 模型源没有 `model_id`，且无法沿用当前 provider 模型 |
| `wire_model_required` | 400 | official/claude_native 缺少 `wire_model` 和可用目录模型 |
| `model_selection_invalid` | 400 | Backend、模型源、模型或账号选择不匹配 |
| `runtime_config_changed` | 409 | 有另一次运行时编辑先保存成功，刷新后可重试 |
| `codex_account_unavailable` | 409 | 没有已配置的 Codex 账号提供该 official 模型 |
| `agent_not_found` | 404 | Task 下不存在该 Agent |
| `agent_role_invalid` | 400 | 目标不是子 Agent（仅 MCP 子 Agent 配置） |
| `agent_turn_active` | 409 | 子 Agent 有活动 Turn，结束后可重试 |
| `agent_config_field_forbidden` | 400 | 子 Agent 模型编辑涉及该入口禁止修改的字段 |
| `agent_runtime_exceeds_main` | 403 | 子 Agent 的运行权限超出 Main 上限 |
| `task_not_found` | 404 | Task 不存在 |
| `task_read_only` | 403 | Task 为只读（如跨机镜像） |
| `task_not_editable` | 409 | Task 已完成或已取消 |
| `pet_permission_denied` | 403 | 宠物未获得对应写权限（仅 MCP） |
| `pet_identity_required` | 403 | MCP 写操作未携带宠物 Task 的 Turn capability（仅 MCP） |

错误码是稳定契约；`message` 用于展示，可能措辞微调。调用方应按 `error` 分支处理。

## 审计

配置变更会写入一条会话审计卡和一条 `agent_config_updated` 事件。Owner HTTP 接口写
`agent.update_config` 审计，宠物写 `task_agent_config_updated` 审计。Main 通过协作 MCP
修改时，`agent.collab_mcp.call` 记录调用者 `agent:main`、目标 Agent ID 和变更前后的模型设置。

记录字段包括 `task_id`、`agent_id`、`status`、`changed`，以及变更前后的
`model_source`、`model_id`、`wire_model`、`codex_account_id`。Owner 的 HTTP 审计同时记录 `account_mode` 和 `agy_account_id`。审计只记录模型身份，
不记录任何凭据、token、环境变量值或 Secret 引用内容。
