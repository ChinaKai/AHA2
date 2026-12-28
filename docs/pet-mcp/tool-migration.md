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

`aha_task_lifecycle` action `cancel_draft` takes `task_id` and an optional
`reason` (at most 500 characters). It closes a Task that is still `draft`,
has no Turn and no workspace binding: the Task moves through the normal
`draft` → `cancelled` transition (the same statement re-checks Turns and the
binding), keeps its row and can be reopened. It needs `create_tasks`, like
`start`. The pet's and the Owner's follow of that Task is removed, but an
Owner ignore is kept, as on every other path that ends a follow: reopening
the Task does not let the pet `watch` it again. The pet work history records
`task_cancelled`, and the Web list shows it as cancelled. Anything else is
refused with `task_not_cancellable_draft` and the reason: a non-draft
status, an existing Turn, a workspace binding, the pet Task, a channel host
Task or a system-managed project. Remote mirrors are read-only copies the
lifecycle never resolves, so their IDs return `task_not_found`; a local Task
marked read-only is refused with `task_read_only`. Deleting a Task still
uses `request_delete` and owner approval.

`reopen` on a cancelled draft returns it to `waiting_user`, not `draft`:
nothing runs and the original request is not sent again. `start` is then
refused (only drafts start) and so is a second `cancel_draft`. To run the
Task, send it a message (`aha_send_task_message`, needs `message_tasks`); that
queues its first Turn.

`aha_knowledge_read` action `list` accepts `query` (case-insensitive match
on title, slug or vault path) and `offset` next to `scope`, `project_id` and
`limit`. The response adds `total` (matches), `offset`, `has_more` and,
only when another page exists, `next_offset`; vault entries also carry their
vault-relative `path`. Action `get` still reads by `knowledge_id`. Without
it, `slug` resolves an entry inside `scope`/`project_id` (same defaults as
`list`): a slug, a file name with or without `.md`, or a relative Markdown
link such as `../topic/name.md#anchor`. Leading `./` and `../` are dropped
and the remaining directories must match the end of the entry path. The
value is only compared with entries that library already lists, never opened
as a file; absolute paths, URLs and `..` after a directory are refused.
Several matches return `knowledge_ambiguous` with up to ten candidate IDs
and paths; none returns `knowledge_not_found`.

`aha_pet_work_state` marks every `open_tasks` row with `watch_source`:
`owner` for a follow the Owner chose in the workbench, `pet` for one the pet
created (create, start, message, takeover, review or `watch`), `none` when
the pet created the Task but nothing follows it. `watched_tasks` lists every
current follow of a Task that is not completed or cancelled, newest first,
with `id`, `code`, `title`, `project`, `status`, `created_by_pet`,
`watch_source`, `followup` and `watched_at`, on both the default and the
`include_turn_results` path. A follow can outlive its Task; those are only
counted in `watched_finished_tasks` (task-1203: 303 of 304 rows, 85 KB, were
completed Tasks), and the workbench watch list still shows them. Without `view_tasks`, rows for
Tasks the pet did not create keep only identity and source. Ignored Tasks
stay in `ignored_tasks`. When the default 16 KB briefing overflows, the
first thing trimmed is the `watched_tasks` rows of still-open Tasks, before
any history or notification: they repeat `open_tasks`, so they shrink to
`id`, `created_by_pet` and `watch_source` (`watched_tasks_truncated: true`)
and, if that is not enough, are left out with
`watched_open_tasks_omitted: true`; those Tasks remain in `open_tasks` with
their `watch_source`. After history and notification trims, the follows
`open_tasks` does not list shrink to `id`, `code`, `status`,
`created_by_pet`, `watch_source` and `followup`, also under
`watched_tasks_truncated`, and are never dropped.
`open_task_details_truncated` only reports trimmed `open_tasks` rows.
`history_limit` above 8 returns the full list. The pet's own `watch` is stored with reason
`pet_watch`, and a later pet action never replaces an Owner follow's
`manual` reason. Follows the pet made with `watch` before this change were
stored as `manual` and still read as `owner`.

`aha_task_detail` returns `agents`: every local Agent, `main` first, with
`agent_id`, `role`, `title`, `status`, `inherit_main`,
`runtime_config_snapshot_id`, `backend`, `model_source`, `model_id`,
`model_name`, `wire_model`, `reasoning_effort`, `account_mode`, the opaque
`codex_account_id`/`claude_account_id`/`agy_account_id`, `filesystem`,
`approval`, `proxy_enabled`, `fast_mode`, `runtime_config_valid` and
`runtime_config_error`. The list is built field by field; env group IDs and
values, provider keys, account e-mail or labels and paths are never included.
Remote mirrors have no local Agents and omit it.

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


## Channel dead letters

Use `aha_channel_dead_letters` from an active pet Main Turn with
`manage_channels`. Both write actions require a writable Turn.

1. Call `list` with `instance_id` and optionally `conversation_id`, `limit`
   (1–100) and `cursor`. Follow `next_cursor` in the same scope. Results contain
   IDs, timestamps, attempt counts, safe error codes, versions and uncertainty,
   with the current total and unknown count. No message body is returned.
2. Call `request_skip` with `instance_id`, `conversation_id`, 1–200 distinct
   `delivery_ids` from that conversation, and a `reason` of at least eight
   characters. Keep message content and credentials out of the reason.
   Review the fixed IDs and unknown outcomes in the owner's Web approval dialog.
3. After approval, call `execute_skip` with only `instance_id` and
   `approval_id`. The server loads the exact manifest bound to that ID.
   Approval expires 24 hours after the request. A changed or ineligible row
   is refused, a skipped row is counted separately, and new rows stay untouched.
   Keep the returned batch ID for the per-delivery audit trail.

The dedicated kind is `channel_dead_letter_skip`. A general decision, a note,
or an older unbound approval cannot authorize this action. A signed-in owner
can also [select and confirm the exact set in Channels](../channel-plugin-v1-design.md).
