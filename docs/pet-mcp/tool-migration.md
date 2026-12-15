# Pet MCP tool names and actions

The pet Task discovers the current declarations from `aha2-pet/tools/list`.
For a grouped tool, set `action` to one listed value and put the operation's
original fields inside `input`. Omit `input` for actions without arguments.
The response and approval records use the original operation's shape.

For example, `aha_task_lifecycle` with
`{"action":"watch","input":{"task_id":"task-123"}}` follows a Task.
`aha_capabilities` returns live permissions and the currently allowed actions.
Discovery itself remains stable when permissions change.

Old names still work via `tools/call` with their original flat arguments.
They are omitted from discovery when the operation has a new entry point.
A client that can invoke only discovered names should use the new tool and action.
The Web chat transport still accepts its existing pet action names.
The runtime does not change the pet's workspace files for this migration.

For model deletion, `aha_model` action `request_delete` accepts one to 100
`model_ids` and produces the batch approval. Use `request_delete_one` with
`model_id` to retain the single-model approval kind. Both use the existing
model deletion service after approval. The old single and batch names retain their
respective approval behavior.

`aha_mail_binding` exposes separate `create` and `update` operations.
`upsert_task` explicitly selects the existing Task binding operation, which
finds by binding ID or account and then creates or updates within that Task.

For an active vault document, `aha_knowledge_write` action `move` takes
`knowledge_id`, a same-library topic index `parent_id`, and optional `slug`
and `reason`. Action `archive` takes `knowledge_id` and `reason` and keeps the
original text under `archive/`. Both return the new vault-relative `path` and
require live `manage_knowledge` permission and a writable pet Main Turn.

`aha_task_lifecycle` separates three things about a Task: who created it,
whether the pet is notified about it (`watch`/`unwatch`), and whether the pet
follows it up. `hand_back` with `task_id` stops the autonomous inspection from
nudging a Task that moves on its own, such as a resident Task that receives
group messages itself; the Task, its watch, channels and hardware are not
touched, and it stays in `open_tasks` with `followup: "handed_back"`.
`reclaim` undoes it and has the next inspection look at the Task once more.
Without `view_tasks` the pet may only hand back, reclaim or recheck Tasks it
created. `recheck` with `item` and `minutes` (10 to 10080) only works inside
an inspection wake Turn and only for an item a wake that Turn received
listed, at the version it listed. Received means the Turn's starting batch,
or a wake injected while it ran once the backend confirmed the injection; a
wake only claimed for injection, or rolled back, was not received. An item
no received wake listed (a key known from `work_items` in
`aha_pet_work_state`, or one past the 40-item limit) and an item that
changed after it was listed are refused, and the newer version wakes the
pet by the usual rules. The recheck is bound to that Turn, to the wake that
delivered the item and to its version, and when the Turn succeeds with
nothing but server wakes as input and that wake still counts as delivered,
the listed version counts as handled until the time asked for. A failed, interrupted or
mixed Turn drops it. A change still wakes the pet earlier. The Owner has no
workbench switch for this: the follow list only labels a handed-back Task.
The Owner uses `PATCH /api/v1/pet/watches/{task}` with
`{"handed_back": true|false}` or `{"ignored": true|false}`, one switch per
request, or asks the pet to `hand_back` or `reclaim`.

Ordinary project Tasks use `aha2_knowledge.knowledge_submit` or
`POST /api/v1/agent/knowledge/entries` with `mode: "move"` or
`mode: "archive"` and an `entry_id`. A move also takes a topic index
`parent_id` and an optional `slug`. Both require a writable Main Turn. Move
starts in the current project's inbox, and archive accepts active documents
from that project.

| Old tool | Current tool | Action or result field |
|---|---|---|
| `aha_ack_knowledge_sync_notification` | `aha_knowledge_sync` | `acknowledge` |
| `aha_archive_channel` | `aha_channel_admin` | `request_archive` |
| `aha_bind_task_channel` | `aha_task_channel` | `bind` |
| `aha_capabilities` | `aha_capabilities` | Same arguments |
| `aha_channel_contacts` | `aha_channels` | `contacts` |
| `aha_channel_detail` | `aha_channels` | `get` |
| `aha_compact_task_session` | `aha_task_session` | `compact` |
| `aha_complete_task` | `aha_complete_task` | Same arguments |
| `aha_copy_task_attachment` | `aha_task_attachment` | `copy` |
| `aha_create_env_group` | `aha_env_group` | `create` |
| `aha_create_hardware_resource` | `aha_hardware_resource` | `create` |
| `aha_create_mail_account` | `aha_mail_account` | `create` |
| `aha_create_mail_binding` | `aha_mail_binding` | `create` |
| `aha_create_mail_template` | `aha_mail_template` | `create` |
| `aha_create_model` | `aha_model` | `create` |
| `aha_create_project` | `aha_project` | `create` |
| `aha_create_provider` | `aha_provider` | `create` |
| `aha_create_skill` | `aha_skill_write` | `create` |
| `aha_create_task` | `aha_create_task` | Same arguments |
| `aha_create_workspace` | `aha_workspace` | `create` |
| `aha_delete_env_group` | `aha_env_group` | `request_delete` |
| `aha_delete_hardware_resource` | `aha_hardware_resource` | `request_delete` |
| `aha_delete_knowledge` | `aha_knowledge_write` | `request_delete` |
| `aha_delete_mail_resource` | `aha_mail_catalog` | `request_delete` |
| `aha_delete_model` | `aha_model` | `request_delete_one` |
| `aha_delete_models` | `aha_model` | `request_delete` |
| `aha_delete_project` | `aha_project` | `request_delete` |
| `aha_delete_provider` | `aha_provider` | `request_delete` |
| `aha_delete_skill` | `aha_skill_write` | `request_delete` |
| `aha_delete_task` | `aha_task_lifecycle` | `request_delete` |
| `aha_delete_task_attachment` | `aha_task_attachment` | `delete` |
| `aha_delete_workspace` | `aha_workspace` | `request_delete` |
| `aha_detect_models` | `aha_provider` | `detect_models` |
| `aha_detect_workspace` | `aha_workspace` | `detect` |
| `aha_finalize_task_worktree` | `aha_finalize_task_worktree` | Same arguments |
| `aha_hardware_resources` | `aha_hardware_resource` | `list` |
| `aha_interrupt_task` | `aha_task_lifecycle` | `interrupt` |
| `aha_knowledge_detail` | `aha_knowledge_read` | `get` |
| `aha_list_channel_destinations` | `aha_channels` | `destinations` |
| `aha_list_channels` | `aha_channels` | `list` |
| `aha_list_knowledge` | `aha_knowledge_read` | `list` |
| `aha_list_mcp_servers` | `aha_mcp_discovery` | `list` |
| `aha_list_projects` | `aha_project` | `list` |
| `aha_list_prompt_templates` | `aha_prompt_template` | `list` |
| `aha_list_remote_tasks` | `aha_remote_task` | `list` |
| `aha_list_skills` | `aha_skill_read` | `list` |
| `aha_list_task_attachments` | `aha_task_attachment` | `list` |
| `aha_list_task_mcp_servers` | `aha_task_mcp` | `list` |
| `aha_mail_resources` | `aha_mail_catalog` | `list` |
| `aha_model_catalog` | `aha_model` | `catalog` |
| `aha_overview` | `aha_overview` | Same arguments |
| `aha_pet_permissions` | `aha_capabilities` | `permissions (result)` |
| `aha_pet_work_state` | `aha_pet_work_state` | Same arguments |
| `aha_prompt_template_detail` | `aha_prompt_template` | `get` |
| `aha_purge_channel` | `aha_channel_admin` | `request_purge` |
| `aha_recover_knowledge_sync` | `aha_knowledge_sync` | `recover` |
| `aha_reopen_task` | `aha_task_lifecycle` | `reopen` |
| `aha_request_code_review` | `aha_request_code_review` | Same arguments |
| `aha_request_mcp_server_create` | `aha_mcp_server` | `request_create` |
| `aha_request_mcp_server_delete` | `aha_mcp_server` | `request_delete` |
| `aha_request_mcp_server_update` | `aha_mcp_server` | `request_update` |
| `aha_request_permission_change` | `aha_request_permission_change` | Same arguments |
| `aha_reset_channel_binding` | `aha_channel_admin` | `request_reset` |
| `aha_reset_task_session` | `aha_task_session` | `reset` |
| `aha_restore_previous_credential` | `aha_restore_previous_credential` | Same arguments |
| `aha_retire_remote_task_mirror` | `aha_remote_task` | `retire` |
| `aha_retire_remote_workspace_mirror` | `aha_remote_workspace` | `retire` |
| `aha_send_channel_message` | `aha_send_channel_message` | Same arguments |
| `aha_send_task_message` | `aha_send_task_message` | Same arguments |
| `aha_set_channel_enabled` | `aha_channel_admin` | `set_enabled` |
| `aha_set_task_mcp_servers` | `aha_task_mcp` | `set` |
| `aha_skill_detail` | `aha_skill_read` | `get` |
| `aha_start_task` | `aha_task_lifecycle` | `start` |
| `aha_submit_knowledge` | `aha_knowledge_write` | `submit` |
| `aha_system_settings` | `aha_system` | `get` |
| `aha_takeover_remote_task` | `aha_takeover_remote_task` | Same arguments |
| `aha_takeover_remote_workspace` | `aha_remote_workspace` | `takeover` |
| `aha_task_channel_route` | `aha_task_channel` | `get` |
| `aha_task_conversation` | `aha_task_conversation` | Same arguments |
| `aha_task_detail` | `aha_task_detail` | Same arguments |
| `aha_task_hardware` | `aha_task_hardware_config` | `get` |
| `aha_task_mail` | `aha_mail_catalog` | `task` |
| `aha_task_turns` | `aha_task_turns` | Same arguments |
| `aha_test_mcp_server` | `aha_mcp_discovery` | `test` |
| `aha_unbind_task_channel` | `aha_task_channel` | `unbind` |
| `aha_update_env_group` | `aha_env_group` | `update` |
| `aha_update_hardware_resource` | `aha_hardware_resource` | `update` |
| `aha_update_mail_account` | `aha_mail_account` | `update` |
| `aha_update_mail_binding` | `aha_mail_binding` | `update` |
| `aha_update_mail_template` | `aha_mail_template` | `update` |
| `aha_update_model` | `aha_model` | `update` |
| `aha_update_project` | `aha_project` | `update` |
| `aha_update_prompt_template` | `aha_prompt_template` | `request_update` |
| `aha_update_provider` | `aha_provider` | `update` |
| `aha_update_security_settings` | `aha_system` | `request_security_update` |
| `aha_update_skill` | `aha_skill_write` | `update` |
| `aha_update_task` | `aha_task_config` | `update_task` |
| `aha_update_task_agent` | `aha_task_config` | `update_agent` |
| `aha_update_task_hardware` | `aha_task_hardware_config` | `replace` |
| `aha_update_task_mail` | `aha_mail_binding` | `upsert_task` |
| `aha_update_workspace` | `aha_workspace` | `update` |
| `aha_upload_task_attachment` | `aha_task_attachment` | `upload` |
| `channel_doc_read` | `channel_doc_read` | Same arguments |
| `pet_hand_back_task` | `aha_task_lifecycle` | `hand_back` |
| `pet_list_approvals` | `pet_list_approvals` | Same arguments |
| `pet_mood` | `pet_presence` | `mood` |
| `pet_move_to` | `pet_presence` | `move_to` |
| `pet_open_task` | `pet_open_task` | Same arguments |
| `pet_play` | `pet_presence` | `play` |
| `pet_recheck_work` | `aha_task_lifecycle` | `recheck` |
| `pet_reclaim_task` | `aha_task_lifecycle` | `reclaim` |
| `pet_request_approval` | `pet_request_approval` | Same arguments |
| `pet_say` | `pet_say` | Same arguments |
| `pet_sleep` | `pet_presence` | `sleep` |
| `pet_submit_idea` | `pet_submit_idea` | Same arguments |
| `pet_thinking` | `pet_presence` | `thinking` |
| `pet_unwatch_task` | `aha_task_lifecycle` | `unwatch` |
| `pet_update_core` | `pet_update_core` | Same arguments |
| `pet_wake` | `pet_presence` | `wake` |
| `pet_walk_path` | `pet_walk_path` | Same arguments |
| `pet_watch_task` | `aha_task_lifecycle` | `watch` |
| `pet_write_worklog` | `pet_write_worklog` | Same arguments |
