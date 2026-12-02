# task-891 方案 B 评审与验证

基线 `c8bb8a0`。实现位于 `aha/task_4ff770c0e79f3dd397bc`。本次验收使用 Linux builder 和 [官方 agy 1.5.21](https://github.com/google-antigravity/antigravity-cli/releases/tag/1.5.21)。Windows 验收待部署后进行。

## 评审重点

- `internal/app/pet_mcp_groups.go` 定义 31 个聚合入口、94 个动作。剩余 24 个工具继续单独公布。新入口只拆出动作和原参数对象，再进入原有处理函数。旧名直接走原处理函数，输出和错误沿用原合同。
- Schema 拼接以旧参数定义为源。新入口公开 `action` 枚举和 `input` 字段，必填提示按动作生成。新增测试逐分支检查名字、动作、字段形状和原始 JSON 参数的传递，并覆盖权限关闭、审批原因、凭据入参和 HTTP 调用者身份。
- 单模型与批量删除分别保留原来的 `delete_model` 和 `delete_models` 审批 kind。批量动作接受一个 ID。邮件绑定保持独立的 `create`、`update`，原 Task 级创建或更新行为通过显式 `upsert_task` 动作选择。
- 旧名不占 `tools/list`，原始调用仍可送达。Claude 的自动批准名单同时接受新旧名。Web 宠物聊天仍使用原工具名和参数格式，Web 审批展示仍收到原审批 kind。
- 中英文身份 Prompt 指向 `aha_capabilities` 的实时权限与动作目录。模板升级覆盖此前未改过的内置模板。宠物工作区文件没有参与迁移。
- [完整旧名对照](../tool-migration.md) 包括 119 个原始入口。原来的资源注入和实时权限规则仍由各自 server 执行。

## 工具预算

按 `encoding/json.Marshal` 序列化 `name`、`description` 和 `parameters` 后累加 UTF-8 字节。估算负载在 schema 字节上加每项 285 B，作为 agy `toolSummary` 模板的近似成本。全量目录是 10 个 server 的静态并集。宠物 7 server 组合包含 Feishu 话题撤销唤醒项。

| 清单 | 改前工具数 | 改后工具数 | 改前 schema | 改后 schema | 改前估算负载 | 改后估算负载 |
|---|---:|---:|---:|---:|---:|---:|
| 常规 5 server | 143 | 79 | 66,348 B | 47,087 B | 107,103 B | 69,602 B |
| 满血 7 server | 166 | 102 | 78,173 B | 56,362 B | 125,483 B | 85,432 B |
| 全 10 server | 185 | 121 | 89,674 B | 64,968 B | 142,399 B | 99,453 B |

| Server | 改前项数 / B | 改后项数 / B |
|---|---:|---:|
| aha2-pet | 119 / 51,931 | 55 / 35,770 |
| aha2_core | 10 / 5,251 | 10 / 4,235 |
| aha2_channel | 7 / 5,606 | 7 / 4,182 |
| aha2_desktop | 5 / 2,884 | 5 / 2,549 |
| aha2_hardware | 7 / 4,571 | 7 / 3,458 |
| aha2_browser | 16 / 6,912 | 16 / 6,064 |
| aha2_mail | 6 / 4,275 | 6 / 2,685 |
| aha2_knowledge | 7 / 3,835 | 7 / 2,879 |
| aha2_workspace | 6 / 2,554 | 6 / 1,911 |
| aha2_collab | 2 / 1,855 | 2 / 1,235 |

最大工具 `aha_takeover_remote_task` 为 **1,582 B**。两组总门禁的上限分别是 **84 项 / 49,000 B / 72,000 B** 和 **106 项 / 58,000 B / 87,000 B**。满血组相对历史 139 项、61,057 B 的估算线余 **15,240 B**。ACP 实际按 token 计预算，外挂工具仍需纳入实际出站核对。独立比对确认原有工具和动作的参数结构保持一致，比较时略去说明文字。

## Linux agy 回环证据

官方 Linux x64 归档 SHA-256 为
`45c992ac7a08475fe895a4fc7cbb865f62d8454027f2f5174a5902c4621b426b`。
Go 夹具使用真实 AHA HTTP 路由、独立 SQLite、内存签发的合成宠物 Turn capability，以及隔离的资源绑定。模型端点在回环上返回合成 SSE，整个夹具在独立网络命名空间运行。传给 ACP 的 MCP 配置不携带 capability。

ACP 执行 `initialize`、`authenticate`、`session/new`、`session/set_model`（`gemini-4-neon-high`）和 `session/prompt`。逐次核对主 `streamGenerateContent` 请求的 `functionDeclarations[].name` 与真实 HTTP `tools/list`。实际函数调用带 agy 要求的 `toolSummary` 并经生产 MCP handler 执行。

| 场景 | 工具发现 | 每次出站 MCP 声明 | 主请求次数 | 丢弃 / 多出 |
|---|---:|---:|---:|---:|
| 常规 | 79 | 79（加 17 项原生声明共 96） | 6 | 0 / 0 |
| 满血 | 102 | 102（加 17 项原生声明共 119） | 6 | 0 / 0 |
| 满载但无渠道路由，附 Workspace 和 Knowledge | 105 | 105（加 17 项原生声明共 122） | 6 | 0 / 0 |
| 旧客户端目录夹具 | 1 | 1 | 2 | 0 / 0 |

常规和满血均完成 `aha_project/list`、`aha_channels/get`（带嵌套 `input`）、`aha_create_task`、`aha_request_code_review` 和 `memory_update`。无渠道组以 `aha_remote_task/list` 的嵌套参数调用代替渠道详情。夹具分别核对了草稿 Task、独立评审关联和状态卡落库。在两套正常清单上直接发旧名 `aha_list_projects` 都成功，该名字未出现在正常清单里。另用同名 `aha2-pet` 的单工具旧目录夹具，让真实 agy 发出旧名，转发到本次实现的同一个生产分派并成功返回。

回环告警和结果仅保留脱敏的名称、计数和状态。此测试覆盖 Linux 新会话的 MCP 发现与调用。Windows、线上模型、既有会话续聊的缓存刷新以及外接 MCP 的任意组合仍需各自实测。

## 实际命令

全包命令使用当前 Task scratch 作为 `TMPDIR`、`GOTMPDIR`。一次性夹具和统计源码通过 Go `-overlay` 从 scratch 加入测试，工作树只保存正式源码、回归和本证据说明。

全包回归发现两项基线失败。用 `git archive c8bb8a0 -- go.mod go.sum internal third_party plugins/feishu` 在 scratch 复原源码后原样复现。`TestProviderAvailabilityMatchesChatRuntime` 的测试预期凭据缺失，但共用夹具已存入测试密钥。`TestOwnerAssistantRollsFailedPetStartBackToDraft` 删除 Provider 后仍保留旧需求。两项测试与执行代码沿用基线。未排除项的完整运行还碰到过 `TestStallListsUseLatestGoalEvent` 的 SQLite 锁冲突，同用例在基线重复运行也有相同失败。最终仅排除上述两个固定失败用例的 app 全包回归通过，其余受影响包全量通过。

| 命令 | 退出码 |
|---|---:|
| `go test -json ./internal/app -count=1` | 1 |
| `go test ./internal/app -run '^(TestProviderAvailabilityMatchesChatRuntime\|TestOwnerAssistantRollsFailedPetStartBackToDraft)$' -count=1 -v`（在基线副本） | 1，两项固定失败 |
| `go test -json ./internal/app -skip '^(TestProviderAvailabilityMatchesChatRuntime\|TestOwnerAssistantRollsFailedPetStartBackToDraft)$' -count=1` | 0 |
| `go test -json ./internal/httpapi ./internal/prompt ./internal/petcoverage ./cmd/aha-pet-coverage ./internal/backend -count=1` | 0 |
| `go vet ./internal/app ./internal/httpapi ./internal/prompt ./internal/petcoverage ./cmd/aha-pet-coverage ./internal/backend` | 0 |
| `go test -overlay "$AHA2_SCRATCH_DIR/overlay.json" -run '^(TestTask891DumpCatalog\|TestBuiltinMCPToolSizeBudget\|TestPetAgyMCPScenarioBudgets\|TestPetMCPGroupedAndLegacyCallsUseSameHTTPGates\|TestPetCoverageLedgersMatchRegistrationsAndEvidence)$' -count=1 -v ./internal/httpapi` | 0 |
| `go test -overlay "$AHA2_SCRATCH_DIR/overlay.json" -c -o "$AHA2_SCRATCH_DIR/httpapi-fixture.test" ./internal/httpapi` | 0 |
| `bwrap --die-with-parent --unshare-net --ro-bind / / --bind "$AHA2_SCRATCH_DIR" "$AHA2_SCRATCH_DIR" --proc /proc --dev /dev --clearenv --setenv PATH /usr/bin:/bin --setenv AHA2_SCRATCH_DIR "$AHA2_SCRATCH_DIR" /usr/bin/python3 "$AHA2_SCRATCH_DIR/agy_loopback.py"` | 0 |
| `go test ./internal/app -run '^TestStallListsUseLatestGoalEvent$' -count=8 -v`（在基线副本） | 1，复现 SQLite 锁冲突 |
| 同一回环命令追加 `full_owner` | 0 |
| `git diff --check`、`git diff --cached --check` | 0 |

## 运行时工具清单

下列清单来自满血回环的真实 AHA HTTP `tools/list`，包括 102 项。常规组取前五个 server，并少一项 `channel_revoke_topic_wake`。

### aha2-pet（55）

```text
aha_capabilities
aha_channel_admin
aha_channels
aha_complete_task
aha_create_task
aha_env_group
aha_finalize_task_worktree
aha_hardware_resource
aha_knowledge_read
aha_knowledge_sync
aha_knowledge_write
aha_mail_account
aha_mail_binding
aha_mail_catalog
aha_mail_template
aha_mcp_discovery
aha_mcp_server
aha_model
aha_overview
aha_pet_work_state
aha_project
aha_prompt_template
aha_provider
aha_remote_task
aha_remote_workspace
aha_request_code_review
aha_request_permission_change
aha_restore_previous_credential
aha_send_channel_message
aha_send_task_message
aha_skill_read
aha_skill_write
aha_system
aha_takeover_remote_task
aha_task_attachment
aha_task_channel
aha_task_config
aha_task_conversation
aha_task_detail
aha_task_hardware_config
aha_task_lifecycle
aha_task_mcp
aha_task_session
aha_task_turns
aha_workspace
channel_doc_read
pet_list_approvals
pet_open_task
pet_presence
pet_request_approval
pet_say
pet_submit_idea
pet_update_core
pet_walk_path
pet_write_worklog
```

### aha2_core（8）

```text
attachment_bind
attachment_materialize
capabilities
inbox_wait
memory_update
progress
task_get
task_list
```

### aha2_channel（5）

```text
channel_contacts
channel_reply
channel_reply_decision
channel_request_permission
channel_revoke_topic_wake
```

### aha2_desktop（5）

```text
desktop_action
desktop_control
desktop_observe
desktop_status
desktop_stop
```

### aha2_hardware（7）

```text
hardware_adb_exec
hardware_connect
hardware_disconnect
hardware_list
hardware_login
hardware_send
hardware_terminal_read
```

### aha2_browser（16）

```text
browser_action
browser_bookmarks_list
browser_cookie_metadata
browser_download_get
browser_downloads_list
browser_frame
browser_navigate
browser_release
browser_snapshot
browser_status
browser_tab_activate
browser_tab_bind_current
browser_tab_close
browser_tab_open
browser_tabs_list
browser_upload
```

### aha2_mail（6）

```text
mail_get_status
mail_list_accounts
mail_list_templates
mail_preview
mail_send
mail_template_detail
```

### 无渠道满载额外公布的工具

无渠道满载组用以下 8 项替代上表的 5 项渠道工具。

- `aha2_workspace`（6） `workspace_list`、`workspace_process_get`、`workspace_process_list`、`workspace_process_start`、`workspace_process_stop`、`workspace_runtime_list`

- `aha2_knowledge`（2） `knowledge_feedback`、`knowledge_guide`
