package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

const schemaV31 = `
ALTER TABLE knowledge_entries ADD COLUMN parent_id TEXT NOT NULL DEFAULT '';
ALTER TABLE knowledge_entries ADD COLUMN slug TEXT NOT NULL DEFAULT '';
ALTER TABLE knowledge_entries ADD COLUMN sort_order INTEGER NOT NULL DEFAULT 0;
ALTER TABLE knowledge_entries ADD COLUMN is_index INTEGER NOT NULL DEFAULT 0;
CREATE UNIQUE INDEX idx_knowledge_one_root ON knowledge_entries(scope,project_id) WHERE is_index=1;
CREATE UNIQUE INDEX idx_knowledge_sibling_slug ON knowledge_entries(scope,project_id,parent_id,slug) WHERE slug<>'';
CREATE INDEX idx_knowledge_parent_order ON knowledge_entries(scope,project_id,parent_id,sort_order,slug);
`

const schemaV32 = `
CREATE TABLE IF NOT EXISTS attachments (
    id TEXT PRIMARY KEY,
    task_id TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    message_id TEXT NOT NULL DEFAULT '',
    name TEXT NOT NULL,
    media_type TEXT NOT NULL DEFAULT 'application/octet-stream',
    size_bytes INTEGER NOT NULL,
    sha256 TEXT NOT NULL,
    created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_attachments_task_message ON attachments(task_id,message_id,created_at);
CREATE INDEX IF NOT EXISTS idx_attachments_sha256 ON attachments(sha256);
`

const schemaV34 = `
CREATE TABLE IF NOT EXISTS knowledge_proposals (
    id TEXT PRIMARY KEY,
    entry_id TEXT NOT NULL,
    base_revision INTEGER NOT NULL DEFAULT 0,
    proposed_json TEXT NOT NULL,
    source_task_id TEXT NOT NULL DEFAULT '',
    source_turn_id TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'pending' CHECK(status IN ('pending','approved','rejected')),
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    decided_at TEXT NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_knowledge_proposals_one_pending
ON knowledge_proposals(entry_id) WHERE status='pending';
CREATE INDEX IF NOT EXISTS idx_knowledge_proposals_status_created
ON knowledge_proposals(status,created_at DESC);
`

const schemaV35 = `
ALTER TABLE sync_state ADD COLUMN replay_required INTEGER NOT NULL DEFAULT 0;
DELETE FROM sync_applied
WHERE idempotency_key LIKE 'center:%' OR idempotency_key LIKE 'center-object:%';
UPDATE sync_state
SET cursor='',last_pull_at='',last_error='',replay_required=1,
    updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now')
WHERE cursor<>'';
`

const schemaV36 = `
DELETE FROM sync_remote_task_objects
WHERE owner_device_id=COALESCE((SELECT device_id FROM sync_settings WHERE scope='default'),'');
DELETE FROM workspaces
WHERE read_only=1
  AND owner_device_id=COALESCE((SELECT device_id FROM sync_settings WHERE scope='default'),'');
`

const schemaV37 = `
CREATE TABLE IF NOT EXISTS sync_tombstones (
    object_type TEXT NOT NULL,
    object_id TEXT NOT NULL,
    version TEXT NOT NULL,
    sync_key TEXT NOT NULL UNIQUE,
    deleted_at TEXT NOT NULL,
    PRIMARY KEY(object_type,object_id)
);
CREATE INDEX IF NOT EXISTS idx_sync_tombstones_deleted
ON sync_tombstones(deleted_at,object_type,object_id);
`

const schemaV38 = `
CREATE TABLE IF NOT EXISTS knowledge_libraries (
    id TEXT PRIMARY KEY,
    container_project_id TEXT NOT NULL UNIQUE REFERENCES projects(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    source_identity TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS project_knowledge_bindings (
    library_id TEXT PRIMARY KEY REFERENCES knowledge_libraries(id) ON DELETE CASCADE,
    project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    CHECK(project_id <> '')
);
CREATE INDEX IF NOT EXISTS idx_project_knowledge_bindings_project
ON project_knowledge_bindings(project_id,library_id);

UPDATE projects
SET project_type='knowledge'
WHERE project_type<>'knowledge' AND (
    description LIKE 'Imported AHA1 knowledge archive for legacy project %'
    OR description='Isolated AHA1 personal knowledge, captures, and pending notes.'
);

INSERT OR IGNORE INTO knowledge_libraries(id,container_project_id,name,description,source_identity,created_at,updated_at)
SELECT 'library_' || id,id,name,description,repository_identity,created_at,updated_at
FROM projects
WHERE project_type='knowledge';
`

const schemaV40 = `
CREATE TABLE IF NOT EXISTS security_settings (
    id INTEGER PRIMARY KEY CHECK(id=1),
    validate_origin INTEGER NOT NULL DEFAULT 1,
    updated_at TEXT NOT NULL
);
INSERT OR IGNORE INTO security_settings(id,validate_origin,updated_at)
VALUES(1,1,strftime('%Y-%m-%dT%H:%M:%fZ','now'));
`

const schemaV41 = `
CREATE TABLE IF NOT EXISTS retired_workspace_mirrors (
    owner_device_id TEXT NOT NULL,
    local_workspace_id TEXT NOT NULL,
    source_workspace_id TEXT NOT NULL DEFAULT '',
    retired_at TEXT NOT NULL,
    PRIMARY KEY(owner_device_id,local_workspace_id)
);
CREATE INDEX IF NOT EXISTS idx_retired_workspace_mirrors_source
ON retired_workspace_mirrors(owner_device_id,source_workspace_id);
`

const schemaV44 = `
CREATE TABLE IF NOT EXISTS agent_api_settings (
    id INTEGER PRIMARY KEY CHECK(id=1),
    url TEXT NOT NULL DEFAULT '',
    allow_insecure INTEGER NOT NULL DEFAULT 0,
    updated_at TEXT NOT NULL
);
INSERT OR IGNORE INTO agent_api_settings(id,url,allow_insecure,updated_at)
VALUES(1,'',0,strftime('%Y-%m-%dT%H:%M:%fZ','now'));
ALTER TABLE workspaces ADD COLUMN agent_api_mode TEXT NOT NULL DEFAULT 'auto' CHECK(agent_api_mode IN ('auto','global','manual'));
ALTER TABLE workspaces ADD COLUMN agent_api_url TEXT NOT NULL DEFAULT '';
ALTER TABLE workspaces ADD COLUMN agent_api_resolved_url TEXT NOT NULL DEFAULT '';
ALTER TABLE workspaces ADD COLUMN agent_api_status TEXT NOT NULL DEFAULT 'unknown';
ALTER TABLE workspaces ADD COLUMN agent_api_error TEXT NOT NULL DEFAULT '';
ALTER TABLE workspaces ADD COLUMN agent_api_last_checked_at TEXT NOT NULL DEFAULT '';
`

const schemaV45 = `
CREATE TABLE IF NOT EXISTS knowledge_review_settings (
    id INTEGER PRIMARY KEY CHECK(id=1),
    auto_approve INTEGER NOT NULL DEFAULT 0,
    updated_at TEXT NOT NULL
);
INSERT OR IGNORE INTO knowledge_review_settings(id,auto_approve,updated_at)
VALUES(1,0,strftime('%Y-%m-%dT%H:%M:%fZ','now'));
`

const schemaV46 = `
CREATE TABLE IF NOT EXISTS channel_plugins (
    id TEXT PRIMARY KEY,
    provider_key TEXT NOT NULL UNIQUE,
    display_name TEXT NOT NULL,
    manifest_version INTEGER NOT NULL CHECK(manifest_version >= 1),
    package_version TEXT NOT NULL,
    protocol_min INTEGER NOT NULL CHECK(protocol_min >= 1),
    protocol_max INTEGER NOT NULL CHECK(protocol_max >= protocol_min),
    executable_path TEXT NOT NULL,
    executable_sha256 TEXT NOT NULL,
    manifest_json TEXT NOT NULL DEFAULT '{}',
    install_state TEXT NOT NULL CHECK(install_state IN ('installed','missing','invalid','incompatible')),
    enabled INTEGER NOT NULL DEFAULT 1 CHECK(enabled IN (0,1)),
    revision INTEGER NOT NULL DEFAULT 1 CHECK(revision >= 1),
    last_error TEXT NOT NULL DEFAULT '',
    discovered_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS channel_instances (
    id TEXT PRIMARY KEY,
    plugin_id TEXT NOT NULL REFERENCES channel_plugins(id) ON DELETE RESTRICT,
    owner_id TEXT NOT NULL REFERENCES owners(id) ON DELETE RESTRICT,
    runtime_device_id TEXT NOT NULL,
    name TEXT NOT NULL,
    status TEXT NOT NULL CHECK(status IN ('draft','onboarding','ready','degraded','disabled','error')),
    revision INTEGER NOT NULL DEFAULT 1 CHECK(revision >= 1),
    app_id TEXT NOT NULL DEFAULT '',
    provider_tenant_id TEXT NOT NULL DEFAULT '',
    credential_ref TEXT NOT NULL DEFAULT '',
    credential_configured INTEGER NOT NULL DEFAULT 0 CHECK(credential_configured IN (0,1)),
    host_project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE RESTRICT,
    host_workspace_id TEXT NOT NULL REFERENCES workspaces(id) ON DELETE RESTRICT,
    config_json TEXT NOT NULL DEFAULT '{}',
    last_seen_at TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    UNIQUE(owner_id,plugin_id,name)
);
CREATE INDEX IF NOT EXISTS idx_channel_instances_owner ON channel_instances(owner_id,updated_at DESC);
CREATE INDEX IF NOT EXISTS idx_channel_instances_plugin ON channel_instances(plugin_id,status);

CREATE TABLE IF NOT EXISTS channel_endpoints (
    id TEXT PRIMARY KEY,
    instance_id TEXT NOT NULL REFERENCES channel_instances(id) ON DELETE CASCADE,
    kind TEXT NOT NULL CHECK(kind IN ('assistant_dm','group_digital_human')),
    enabled INTEGER NOT NULL DEFAULT 1 CHECK(enabled IN (0,1)),
    config_json TEXT NOT NULL DEFAULT '{}',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    UNIQUE(instance_id,kind)
);

CREATE TABLE IF NOT EXISTS channel_identity_links (
    id TEXT PRIMARY KEY,
    instance_id TEXT NOT NULL REFERENCES channel_instances(id) ON DELETE CASCADE,
    owner_id TEXT REFERENCES owners(id) ON DELETE RESTRICT,
    provider_tenant_id TEXT NOT NULL DEFAULT '',
    external_user_id TEXT NOT NULL,
    union_id TEXT NOT NULL DEFAULT '',
    role TEXT NOT NULL CHECK(role IN ('owner','participant')),
    display_name TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL CHECK(status IN ('active','revoked')),
    linked_at TEXT NOT NULL,
    revoked_at TEXT NOT NULL DEFAULT '',
    CHECK((role='owner' AND owner_id IS NOT NULL) OR (role='participant' AND owner_id IS NULL)),
    UNIQUE(instance_id,external_user_id)
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_channel_identity_one_owner
ON channel_identity_links(instance_id) WHERE role='owner' AND status='active';

CREATE TABLE IF NOT EXISTS channel_conversations (
    id TEXT PRIMARY KEY,
    instance_id TEXT NOT NULL REFERENCES channel_instances(id) ON DELETE CASCADE,
    endpoint_id TEXT NOT NULL REFERENCES channel_endpoints(id) ON DELETE RESTRICT,
    scope_key_version INTEGER NOT NULL DEFAULT 1 CHECK(scope_key_version >= 1),
    scope_key TEXT NOT NULL,
    external_chat_id TEXT NOT NULL DEFAULT '',
    external_sender_id TEXT NOT NULL DEFAULT '',
    owner_identity_link_id TEXT REFERENCES channel_identity_links(id) ON DELETE RESTRICT,
    host_task_id TEXT NOT NULL UNIQUE REFERENCES tasks(id) ON DELETE RESTRICT,
    status TEXT NOT NULL CHECK(status IN ('active','closed')),
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    UNIQUE(endpoint_id,scope_key_version,scope_key)
);
CREATE INDEX IF NOT EXISTS idx_channel_conversations_instance ON channel_conversations(instance_id,status);

CREATE TABLE IF NOT EXISTS channel_sessions (
    id TEXT PRIMARY KEY,
    conversation_id TEXT NOT NULL REFERENCES channel_conversations(id) ON DELETE CASCADE,
    generation INTEGER NOT NULL CHECK(generation >= 1),
    mode TEXT NOT NULL CHECK(mode IN ('assistant','group_qa','task_route')),
    status TEXT NOT NULL CHECK(status IN ('active','closed')),
    inbound_cursor INTEGER NOT NULL DEFAULT 0,
    outbound_cursor INTEGER NOT NULL DEFAULT 0,
    started_at TEXT NOT NULL,
    closed_at TEXT NOT NULL DEFAULT '',
    UNIQUE(conversation_id,generation)
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_channel_sessions_one_active
ON channel_sessions(conversation_id) WHERE status='active';

CREATE TABLE IF NOT EXISTS channel_pending_actions (
    id TEXT PRIMARY KEY,
    instance_id TEXT NOT NULL REFERENCES channel_instances(id) ON DELETE CASCADE,
    conversation_id TEXT NOT NULL REFERENCES channel_conversations(id) ON DELETE CASCADE,
    actor_identity_link_id TEXT NOT NULL REFERENCES channel_identity_links(id) ON DELETE RESTRICT,
    operation TEXT NOT NULL,
    target_type TEXT NOT NULL,
    target_id TEXT NOT NULL DEFAULT '',
    intent_json TEXT NOT NULL DEFAULT '{}',
    preview_json TEXT NOT NULL DEFAULT '{}',
    precondition_json TEXT NOT NULL DEFAULT '{}',
    precondition_hash TEXT NOT NULL,
    status TEXT NOT NULL CHECK(status IN ('pending','executing','succeeded','failed','cancelled','expired','superseded')),
    provider_message_id TEXT NOT NULL DEFAULT '',
    expires_at TEXT NOT NULL,
    consumed_at TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_channel_pending_actions_active
ON channel_pending_actions(conversation_id,status,expires_at);

CREATE TABLE IF NOT EXISTS channel_task_routes (
    id TEXT PRIMARY KEY,
    instance_id TEXT NOT NULL REFERENCES channel_instances(id) ON DELETE CASCADE,
    conversation_id TEXT NOT NULL REFERENCES channel_conversations(id) ON DELETE CASCADE,
    target_task_id TEXT NOT NULL REFERENCES tasks(id) ON DELETE RESTRICT,
    state TEXT NOT NULL CHECK(state IN ('pending','active','exited','superseded','revoked')),
    revision INTEGER NOT NULL DEFAULT 1 CHECK(revision >= 1),
    pending_action_id TEXT REFERENCES channel_pending_actions(id) ON DELETE RESTRICT,
    activated_at TEXT NOT NULL DEFAULT '',
    exited_at TEXT NOT NULL DEFAULT '',
    exit_reason TEXT NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_channel_task_routes_one_active
ON channel_task_routes(conversation_id) WHERE state='active';
CREATE INDEX IF NOT EXISTS idx_channel_task_routes_target ON channel_task_routes(target_task_id,state);

CREATE TABLE IF NOT EXISTS channel_subscriptions (
    id TEXT PRIMARY KEY,
    instance_id TEXT NOT NULL REFERENCES channel_instances(id) ON DELETE CASCADE,
    conversation_id TEXT NOT NULL REFERENCES channel_conversations(id) ON DELETE CASCADE,
    route_id TEXT REFERENCES channel_task_routes(id) ON DELETE CASCADE,
    source_task_id TEXT REFERENCES tasks(id) ON DELETE RESTRICT,
	kind TEXT NOT NULL CHECK(kind IN ('task_route','owner_global','conversation_host')),
    filter_version INTEGER NOT NULL DEFAULT 1 CHECK(filter_version >= 1),
    filter_json TEXT NOT NULL DEFAULT '{}',
    source_cursor INTEGER NOT NULL DEFAULT 0,
    state TEXT NOT NULL CHECK(state IN ('active','closed','revoked')),
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
	CHECK((kind='task_route' AND route_id IS NOT NULL AND source_task_id IS NOT NULL) OR
	      (kind='owner_global' AND route_id IS NULL AND source_task_id IS NULL) OR
	      (kind='conversation_host' AND route_id IS NULL AND source_task_id IS NOT NULL))
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_channel_subscriptions_active_route
ON channel_subscriptions(route_id) WHERE kind='task_route' AND state='active';
CREATE UNIQUE INDEX IF NOT EXISTS idx_channel_subscriptions_owner_global
ON channel_subscriptions(instance_id) WHERE kind='owner_global' AND state='active';
CREATE UNIQUE INDEX IF NOT EXISTS idx_channel_subscriptions_conversation_host
ON channel_subscriptions(conversation_id) WHERE kind='conversation_host' AND state='active';

CREATE TABLE IF NOT EXISTS channel_knowledge_policies (
    id TEXT PRIMARY KEY,
    instance_id TEXT NOT NULL REFERENCES channel_instances(id) ON DELETE CASCADE,
    endpoint_id TEXT NOT NULL UNIQUE REFERENCES channel_endpoints(id) ON DELETE CASCADE,
    fixed_index_entry_id TEXT NOT NULL REFERENCES knowledge_entries(id) ON DELETE RESTRICT,
    default_visibility TEXT NOT NULL CHECK(default_visibility IN ('conversation_only','instance_shared')),
    revision INTEGER NOT NULL DEFAULT 1 CHECK(revision >= 1),
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS channel_knowledge_grants (
    id TEXT PRIMARY KEY,
    policy_id TEXT NOT NULL REFERENCES channel_knowledge_policies(id) ON DELETE CASCADE,
    knowledge_entry_id TEXT NOT NULL REFERENCES knowledge_entries(id) ON DELETE RESTRICT,
    grant_scope TEXT NOT NULL CHECK(grant_scope IN ('node','subtree')),
    granted_by_owner_id TEXT NOT NULL REFERENCES owners(id) ON DELETE RESTRICT,
    created_at TEXT NOT NULL,
    revoked_at TEXT NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_channel_knowledge_grants_active
ON channel_knowledge_grants(policy_id,knowledge_entry_id,grant_scope) WHERE revoked_at='';

CREATE TABLE IF NOT EXISTS channel_knowledge_records (
    id TEXT PRIMARY KEY,
    instance_id TEXT NOT NULL REFERENCES channel_instances(id) ON DELETE CASCADE,
    conversation_id TEXT NOT NULL REFERENCES channel_conversations(id) ON DELETE CASCADE,
    knowledge_entry_id TEXT NOT NULL UNIQUE REFERENCES knowledge_entries(id) ON DELETE RESTRICT,
    requester_identity_link_id TEXT NOT NULL REFERENCES channel_identity_links(id) ON DELETE RESTRICT,
    question TEXT NOT NULL,
    answer TEXT NOT NULL,
    source_json TEXT NOT NULL DEFAULT '{}',
    visibility TEXT NOT NULL CHECK(visibility IN ('conversation_only','instance_shared')),
    authority_status TEXT NOT NULL DEFAULT 'observed' CHECK(authority_status IN ('observed','reviewed','verified','rejected')),
    occurred_at TEXT NOT NULL,
    created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS channel_inbox_dedup (
    id TEXT PRIMARY KEY,
    instance_id TEXT NOT NULL REFERENCES channel_instances(id) ON DELETE CASCADE,
    external_event_id TEXT NOT NULL,
    event_type TEXT NOT NULL,
    payload_digest TEXT NOT NULL,
    normalized_payload_json TEXT NOT NULL DEFAULT '{}',
    state TEXT NOT NULL CHECK(state IN ('received','processing','processed','rejected','failed')),
    lease_id TEXT NOT NULL DEFAULT '',
    lease_until TEXT NOT NULL DEFAULT '',
    conversation_id TEXT REFERENCES channel_conversations(id) ON DELETE RESTRICT,
    aha_message_id TEXT NOT NULL DEFAULT '',
    outcome TEXT NOT NULL DEFAULT '',
    occurred_at TEXT NOT NULL,
    received_at TEXT NOT NULL,
    processed_at TEXT NOT NULL DEFAULT '',
    UNIQUE(instance_id,external_event_id)
);
CREATE INDEX IF NOT EXISTS idx_channel_inbox_claim
ON channel_inbox_dedup(instance_id,state,lease_until,received_at);

CREATE TABLE IF NOT EXISTS channel_source_events (
    sequence INTEGER PRIMARY KEY AUTOINCREMENT,
    id TEXT NOT NULL UNIQUE,
    source_key TEXT NOT NULL,
    source_revision INTEGER NOT NULL CHECK(source_revision >= 1),
    task_id TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    round_id TEXT NOT NULL DEFAULT '',
    turn_id TEXT NOT NULL DEFAULT '',
    conversation_item_id TEXT NOT NULL DEFAULT '',
    event_class TEXT NOT NULL,
    event_type TEXT NOT NULL,
    semantic_payload_json TEXT NOT NULL DEFAULT '{}',
    occurred_at TEXT NOT NULL,
    UNIQUE(source_key,source_revision)
);
CREATE INDEX IF NOT EXISTS idx_channel_source_events_task ON channel_source_events(task_id,sequence);

CREATE TABLE IF NOT EXISTS channel_delivery_outbox (
    id TEXT PRIMARY KEY,
    instance_id TEXT NOT NULL REFERENCES channel_instances(id) ON DELETE CASCADE,
    conversation_id TEXT NOT NULL REFERENCES channel_conversations(id) ON DELETE CASCADE,
    subscription_id TEXT REFERENCES channel_subscriptions(id) ON DELETE SET NULL,
    source_event_sequence INTEGER NOT NULL REFERENCES channel_source_events(sequence) ON DELETE CASCADE,
    stream_sequence INTEGER NOT NULL CHECK(stream_sequence >= 1),
    replay_generation INTEGER NOT NULL DEFAULT 0 CHECK(replay_generation >= 0),
    replay_of_id TEXT REFERENCES channel_delivery_outbox(id) ON DELETE RESTRICT,
    idempotency_key TEXT NOT NULL UNIQUE,
    coalesce_key TEXT NOT NULL DEFAULT '',
    payload_version INTEGER NOT NULL DEFAULT 1 CHECK(payload_version >= 1),
    semantic_payload_json TEXT NOT NULL DEFAULT '{}',
    state TEXT NOT NULL CHECK(state IN ('pending','leased','delivered','dead_letter','replayed','skipped')),
    attempts INTEGER NOT NULL DEFAULT 0,
    first_attempt_at TEXT NOT NULL DEFAULT '',
    available_at TEXT NOT NULL,
    lease_id TEXT NOT NULL DEFAULT '',
    lease_until TEXT NOT NULL DEFAULT '',
    provider_message_id TEXT NOT NULL DEFAULT '',
    last_error_code TEXT NOT NULL DEFAULT '',
    outcome_certainty TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    delivered_at TEXT NOT NULL DEFAULT '',
    UNIQUE(conversation_id,stream_sequence,replay_generation)
);
CREATE INDEX IF NOT EXISTS idx_channel_delivery_claim
ON channel_delivery_outbox(instance_id,state,available_at,conversation_id,stream_sequence,replay_generation);

CREATE TABLE IF NOT EXISTS channel_delivery_attempts (
    id TEXT PRIMARY KEY,
    delivery_id TEXT NOT NULL REFERENCES channel_delivery_outbox(id) ON DELETE CASCADE,
    attempt_no INTEGER NOT NULL CHECK(attempt_no >= 1),
    lease_id TEXT NOT NULL,
    outcome TEXT NOT NULL,
    error_code TEXT NOT NULL DEFAULT '',
    retry_after_ms INTEGER NOT NULL DEFAULT 0,
    provider_request_id TEXT NOT NULL DEFAULT '',
    started_at TEXT NOT NULL,
    finished_at TEXT NOT NULL DEFAULT '',
    UNIQUE(delivery_id,attempt_no)
);

CREATE TABLE IF NOT EXISTS channel_handoffs (
    id TEXT PRIMARY KEY,
    instance_id TEXT NOT NULL REFERENCES channel_instances(id) ON DELETE CASCADE,
    origin_conversation_id TEXT NOT NULL REFERENCES channel_conversations(id) ON DELETE RESTRICT,
    origin_inbox_id TEXT NOT NULL UNIQUE REFERENCES channel_inbox_dedup(id) ON DELETE RESTRICT,
    requester_identity_link_id TEXT NOT NULL REFERENCES channel_identity_links(id) ON DELETE RESTRICT,
    owner_conversation_id TEXT REFERENCES channel_conversations(id) ON DELETE RESTRICT,
    summary TEXT NOT NULL,
    details TEXT NOT NULL DEFAULT '',
    source_json TEXT NOT NULL DEFAULT '{}',
    state TEXT NOT NULL CHECK(state IN ('pending_owner','accepted_todo','accepted_task','task_created','dismissed','expired')),
    decision TEXT NOT NULL DEFAULT '',
    accepted_action_id TEXT REFERENCES channel_pending_actions(id) ON DELETE RESTRICT,
    created_task_id TEXT REFERENCES tasks(id) ON DELETE RESTRICT,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    resolved_at TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_channel_handoffs_owner ON channel_handoffs(instance_id,state,created_at DESC);

CREATE TABLE IF NOT EXISTS channel_service_capabilities (
    id TEXT PRIMARY KEY,
    plugin_id TEXT NOT NULL REFERENCES channel_plugins(id) ON DELETE CASCADE,
    instance_id TEXT NOT NULL REFERENCES channel_instances(id) ON DELETE CASCADE,
    token_hash TEXT NOT NULL UNIQUE,
    token_secret_ref TEXT NOT NULL,
    scopes_json TEXT NOT NULL DEFAULT '[]',
    status TEXT NOT NULL CHECK(status IN ('active','revoked','expired')),
    issued_at TEXT NOT NULL,
    expires_at TEXT NOT NULL,
    last_used_at TEXT NOT NULL DEFAULT '',
    revoked_at TEXT NOT NULL DEFAULT '',
    rotated_from_id TEXT REFERENCES channel_service_capabilities(id) ON DELETE SET NULL
);
CREATE INDEX IF NOT EXISTS idx_channel_capabilities_instance ON channel_service_capabilities(instance_id,status,expires_at);

CREATE TABLE IF NOT EXISTS channel_onboarding_sessions (
    id TEXT PRIMARY KEY,
    instance_id TEXT NOT NULL REFERENCES channel_instances(id) ON DELETE CASCADE,
    owner_session_id TEXT REFERENCES sessions(id) ON DELETE SET NULL,
    mode TEXT NOT NULL CHECK(mode IN ('register_app','existing_app')),
    registration_command_id TEXT NOT NULL DEFAULT '',
    verification_url_secret_ref TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL CHECK(status IN ('pending','qr_ready','completing','succeeded','failed','cancelled','expired')),
    step TEXT NOT NULL DEFAULT '',
    secret_stage_ref TEXT NOT NULL DEFAULT '',
    scanner_external_user_id TEXT NOT NULL DEFAULT '',
    expires_at TEXT NOT NULL,
    consumed_at TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_channel_onboarding_owner ON channel_onboarding_sessions(instance_id,status,expires_at);

CREATE TABLE IF NOT EXISTS channel_plugin_commands (
    id TEXT PRIMARY KEY,
    instance_id TEXT NOT NULL REFERENCES channel_instances(id) ON DELETE CASCADE,
    kind TEXT NOT NULL,
    idempotency_key TEXT NOT NULL,
    payload_json TEXT NOT NULL DEFAULT '{}',
    progress_json TEXT NOT NULL DEFAULT '{}',
    state TEXT NOT NULL CHECK(state IN ('pending','leased','completed','failed','cancelled','dead_letter')),
    attempts INTEGER NOT NULL DEFAULT 0,
    available_at TEXT NOT NULL,
    lease_id TEXT NOT NULL DEFAULT '',
    lease_until TEXT NOT NULL DEFAULT '',
    result_json TEXT NOT NULL DEFAULT '{}',
    last_error_code TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    completed_at TEXT NOT NULL DEFAULT '',
    UNIQUE(instance_id,idempotency_key)
);
CREATE INDEX IF NOT EXISTS idx_channel_commands_claim ON channel_plugin_commands(instance_id,state,available_at,created_at);
`

const schemaV47 = `
CREATE TABLE IF NOT EXISTS backend_settings (
    id INTEGER PRIMARY KEY CHECK(id=1),
    idle_timeout_seconds INTEGER NOT NULL DEFAULT 600 CHECK(idle_timeout_seconds BETWEEN 60 AND 86400),
    turn_timeout_seconds INTEGER NOT NULL DEFAULT 36000 CHECK(turn_timeout_seconds BETWEEN 60 AND 604800),
    updated_at TEXT NOT NULL
);
INSERT OR IGNORE INTO backend_settings(id,idle_timeout_seconds,turn_timeout_seconds,updated_at)
VALUES(1,600,36000,strftime('%Y-%m-%dT%H:%M:%fZ','now'));
`

const schemaV48 = `
ALTER TABLE channel_knowledge_policies ADD COLUMN scope_mode TEXT NOT NULL DEFAULT 'selected' CHECK(scope_mode IN ('all','selected'));
`

const schemaV49 = `
ALTER TABLE backend_sessions ADD COLUMN identity_context TEXT NOT NULL DEFAULT '';
`

const schemaV50 = `
ALTER TABLE project_knowledge_bindings ADD COLUMN binding_mode TEXT NOT NULL DEFAULT 'external' CHECK(binding_mode IN ('project','external'));
`

const schemaV51 = `
ALTER TABLE channel_instances ADD COLUMN retired_at TEXT NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS idx_channel_instances_retired ON channel_instances(retired_at,updated_at);
`

const schemaV52 = `
CREATE INDEX IF NOT EXISTS idx_projects_updated_cursor ON projects(updated_at DESC,id DESC);
CREATE INDEX IF NOT EXISTS idx_workspaces_project_updated_cursor ON workspaces(project_id,updated_at DESC,id DESC);
CREATE INDEX IF NOT EXISTS idx_tasks_project_updated_cursor ON tasks(project_id,updated_at DESC,id DESC);
CREATE INDEX IF NOT EXISTS idx_tasks_updated_cursor ON tasks(updated_at DESC,id DESC);
CREATE INDEX IF NOT EXISTS idx_knowledge_updated_cursor ON knowledge_entries(updated_at DESC,id DESC);
CREATE INDEX IF NOT EXISTS idx_knowledge_scope_project_updated_cursor ON knowledge_entries(scope,project_id,updated_at DESC,id DESC);
`

const schemaV53 = `
ALTER TABLE proxy_settings ADD COLUMN mode TEXT NOT NULL DEFAULT 'external' CHECK(mode IN ('off','external','managed_hysteria2'));
ALTER TABLE proxy_settings ADD COLUMN managed_node_id TEXT NOT NULL DEFAULT '';
ALTER TABLE proxy_settings ADD COLUMN managed_refresh_interval_minutes INTEGER NOT NULL DEFAULT 1440 CHECK(managed_refresh_interval_minutes BETWEEN 15 AND 10080);
ALTER TABLE proxy_settings ADD COLUMN managed_subscription_at TEXT NOT NULL DEFAULT '';
`

const schemaV54 = `
ALTER TABLE proxy_settings ADD COLUMN managed_profile_id TEXT NOT NULL DEFAULT '';
`

const schemaV55 = `
ALTER TABLE channel_conversations ADD COLUMN display_name TEXT NOT NULL DEFAULT '';
UPDATE channel_task_routes
SET state='superseded',
    exited_at=strftime('%Y-%m-%dT%H:%M:%fZ','now'),
    exit_reason='superseded by single primary channel migration'
WHERE state='active'
  AND id NOT IN (
    SELECT MAX(id)
    FROM channel_task_routes
    WHERE state='active'
    GROUP BY target_task_id
  );
UPDATE channel_subscriptions
SET state='closed',updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now')
WHERE kind='task_route'
  AND route_id IN (SELECT id FROM channel_task_routes WHERE state<>'active');
CREATE UNIQUE INDEX IF NOT EXISTS idx_channel_task_routes_one_active_task
ON channel_task_routes(target_task_id) WHERE state='active';
`

const schemaV56 = `
CREATE TABLE IF NOT EXISTS channel_conversation_members (
    conversation_id TEXT NOT NULL REFERENCES channel_conversations(id) ON DELETE CASCADE,
    identity_link_id TEXT NOT NULL REFERENCES channel_identity_links(id) ON DELETE CASCADE,
    is_bot INTEGER NOT NULL DEFAULT 0 CHECK(is_bot IN (0,1)),
    observed_at TEXT NOT NULL DEFAULT '',
    provider_seen_at TEXT NOT NULL DEFAULT '',
    updated_at TEXT NOT NULL,
    PRIMARY KEY(conversation_id,identity_link_id)
);
CREATE INDEX IF NOT EXISTS idx_channel_conversation_members_identity
ON channel_conversation_members(identity_link_id,conversation_id);

CREATE TABLE IF NOT EXISTS channel_task_contacts (
    task_id TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    conversation_id TEXT NOT NULL REFERENCES channel_conversations(id) ON DELETE CASCADE,
    identity_link_id TEXT NOT NULL REFERENCES channel_identity_links(id) ON DELETE CASCADE,
    collaboration_role TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    PRIMARY KEY(task_id,conversation_id,identity_link_id)
);
CREATE INDEX IF NOT EXISTS idx_channel_task_contacts_conversation
ON channel_task_contacts(conversation_id,task_id);

INSERT OR IGNORE INTO channel_conversation_members(
    conversation_id,identity_link_id,is_bot,observed_at,provider_seen_at,updated_at
)
SELECT json_extract(ci.payload_json,'$.channel_context.conversation_id'),
       json_extract(ci.payload_json,'$.channel_context.actor.identity_link_id'),
       0,ci.created_at,'',ci.created_at
FROM conversation_items ci
WHERE json_extract(ci.payload_json,'$.channel_context.conversation_id')<>''
  AND json_extract(ci.payload_json,'$.channel_context.actor.identity_link_id')<>'';

INSERT OR IGNORE INTO channel_conversation_members(
    conversation_id,identity_link_id,is_bot,observed_at,provider_seen_at,updated_at
)
SELECT json_extract(ci.payload_json,'$.channel_context.conversation_id'),
       json_extract(mention.value,'$.identity_link_id'),
       0,ci.created_at,'',ci.created_at
FROM conversation_items ci, json_each(ci.payload_json,'$.channel_context.mentions') mention
WHERE json_extract(ci.payload_json,'$.channel_context.conversation_id')<>''
  AND json_extract(mention.value,'$.identity_link_id')<>'';

INSERT OR IGNORE INTO channel_task_contacts(
    task_id,conversation_id,identity_link_id,collaboration_role,created_at,updated_at
)
SELECT route.target_task_id,route.conversation_id,member.identity_link_id,'',
       route.activated_at,route.activated_at
FROM channel_task_routes route
JOIN channel_conversation_members member ON member.conversation_id=route.conversation_id
WHERE route.state='active';
`

const schemaV57 = `
ALTER TABLE channel_conversations ADD COLUMN members_synced_at TEXT NOT NULL DEFAULT '';
ALTER TABLE channel_conversation_members ADD COLUMN provider_active INTEGER NOT NULL DEFAULT 0 CHECK(provider_active IN (0,1));
UPDATE channel_conversation_members
SET provider_active=1
WHERE provider_seen_at<>'';
`

const schemaV58 = `
ALTER TABLE channel_conversation_members ADD COLUMN source TEXT NOT NULL DEFAULT 'observed'
  CHECK(source IN ('provider','observed','configured_bot'));
UPDATE channel_conversation_members
SET source=CASE WHEN provider_seen_at<>'' THEN 'provider' ELSE 'observed' END
WHERE source='observed';
`

const schemaV59 = `
CREATE TABLE IF NOT EXISTS sync_channel_bot_directory (
    object_id TEXT PRIMARY KEY,
    source_device_id TEXT NOT NULL,
    source_instance_id TEXT NOT NULL,
    provider_key TEXT NOT NULL,
    bot_open_id TEXT NOT NULL,
    display_name TEXT NOT NULL DEFAULT '',
    active INTEGER NOT NULL DEFAULT 0 CHECK(active IN (0,1)),
    updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_sync_channel_bot_directory_provider
ON sync_channel_bot_directory(provider_key,active,updated_at);
`

const schemaV60 = `
DELETE FROM channel_task_contacts
WHERE identity_link_id IN (
    SELECT identity_link_id
    FROM channel_conversation_members
    WHERE source='configured_bot'
);
DELETE FROM channel_conversation_members
WHERE source='configured_bot';
DROP TABLE IF EXISTS sync_channel_bot_directory;
`

const schemaV61 = `
UPDATE channel_conversation_members
SET is_bot=1,
    provider_active=0,
    source='observed',
    observed_at=CASE
        WHEN observed_at<>'' THEN observed_at
        ELSE COALESCE((
            SELECT MAX(ci.created_at)
            FROM conversation_items ci, json_each(ci.payload_json,'$.channel_context.mentions') mention
            WHERE json_extract(ci.payload_json,'$.channel_context.conversation_id')=channel_conversation_members.conversation_id
              AND json_extract(mention.value,'$.identity_link_id')=channel_conversation_members.identity_link_id
              AND json_extract(mention.value,'$.is_bot')=1
        ),'')
    END
WHERE EXISTS (
    SELECT 1
    FROM conversation_items ci, json_each(ci.payload_json,'$.channel_context.mentions') mention
    WHERE json_extract(ci.payload_json,'$.channel_context.conversation_id')=channel_conversation_members.conversation_id
      AND json_extract(mention.value,'$.identity_link_id')=channel_conversation_members.identity_link_id
      AND json_extract(mention.value,'$.is_bot')=1
);
`

const schemaV62 = `
ALTER TABLE turns ADD COLUMN channel_reply_decision TEXT NOT NULL DEFAULT ''
  CHECK(channel_reply_decision IN ('','continue','end'));
`

const schemaV63 = `
UPDATE channel_instances
SET config_json=json_remove(
    json_set(
        config_json,
        '$.runtime_bot_display_name_override',
        COALESCE(
            NULLIF(TRIM(json_extract(config_json,'$.runtime_bot_display_name_override')),''),
            NULLIF(TRIM(json_extract(config_json,'$.runtime_bot_display_name')),''),
            ''
        ),
        '$.runtime_bot_provider_display_name',
        COALESCE(
            NULLIF(TRIM(json_extract(config_json,'$.runtime_bot_provider_display_name')),''),
            NULLIF(TRIM(json_extract(config_json,'$.runtime_bot_display_name')),''),
            ''
        )
    ),
    '$.runtime_bot_display_name'
)
WHERE json_type(config_json,'$.runtime_bot_display_name') IS NOT NULL
   OR json_type(config_json,'$.runtime_bot_display_name_override') IS NOT NULL;
`

const schemaV64 = `
ALTER TABLE agent_inbox ADD COLUMN recovery_attempts INTEGER NOT NULL DEFAULT 0
  CHECK(recovery_attempts>=0);
`

const schemaV65 = `
ALTER TABLE runtime_config_snapshots ADD COLUMN stream_idle_timeout_ms INTEGER NOT NULL DEFAULT 0
  CHECK(stream_idle_timeout_ms=0 OR stream_idle_timeout_ms BETWEEN 30000 AND 1800000);
ALTER TABLE runtime_config_snapshots ADD COLUMN stream_max_retries INTEGER NOT NULL DEFAULT 0
  CHECK(stream_max_retries BETWEEN 0 AND 10);
`

// schemaV66 removes the channel question/answer capture pipeline. Every channel
// answer was recorded as a knowledge entry plus a row here, only so an operator
// could later curate it by hand; that review step is gone, and nothing else read
// these rows once the conversation-scoped read was removed with it.
//
// The knowledge entries themselves (type='channel_qa') are deliberately left in
// place: they are ordinary knowledge rows, and deleting user-visible content is
// not something a schema migration should decide. They stop being reachable from
// a channel because the capture that scoped them to a conversation is gone.
const schemaV66 = `
DROP TABLE IF EXISTS channel_knowledge_records;
`

// schemaV67 removes the knowledge entries that v66 left behind. They were
// auto-captured channel answers, and once the capture pipeline is gone nothing
// references them: they are the only 'observed' entries in the database, they
// carry no inbound grant, and they hang off the channel host project, so they
// read as real knowledge to anyone who opens that project.
//
// A migration may not be edited once any machine has applied it — the guard is
// per-version, so an edited v66 would run on a fresh machine and never on one
// that already applied it, leaving the two schemas permanently different. That
// is why this is a new version rather than a change to v66.
//
// Only 'observed' entries are removed. The removed feature let an operator
// curate an answer into real knowledge, which flips the entry to 'verified';
// those are hand-written content and are kept.
//
// The removal is whole-subtree rather than row-by-row, which matters for two
// reasons. A kept descendant must not be stranded under a deleted parent, so
// every ancestor of a kept entry is kept as well. And a kept parent must not
// lose a deleted child, so an entry is only removed when it is not the ancestor
// of anything kept. Both directions are what the recursive walk below computes.
const schemaV67 = `
WITH RECURSIVE kept(id) AS (
    SELECT id FROM knowledge_entries WHERE type='channel_qa' AND status<>'observed'
  UNION
    SELECT parent.id FROM knowledge_entries parent
      JOIN knowledge_entries child ON child.parent_id=parent.id
      JOIN kept ON kept.id=child.id
)
DELETE FROM knowledge_entries
 WHERE type='channel_qa' AND status='observed'
   AND id NOT IN (SELECT id FROM kept);
`

// schemaV68 adds the network access scope. The default is 'lan' rather than
// 'local' on purpose: AHA2 binds 0.0.0.0 by default and the Agent API supports
// non-loopback access, so an existing install may already be reached from the
// LAN. Defaulting to 'local' would silently cut those clients off on upgrade.
const schemaV68 = `
ALTER TABLE security_settings ADD COLUMN access_scope TEXT NOT NULL DEFAULT 'lan'
  CHECK(access_scope IN ('local','lan'));
CREATE TABLE IF NOT EXISTS network_settings (
    id INTEGER PRIMARY KEY CHECK(id=1),
    listen_address TEXT NOT NULL DEFAULT '',
    updated_at TEXT NOT NULL
);
INSERT OR IGNORE INTO network_settings(id,listen_address,updated_at)
VALUES(1,'',strftime('%Y-%m-%dT%H:%M:%fZ','now'));
`

// schemaV69 folds the removed "global" Agent API mode into "auto".
//
// Both modes resolve to the same effective URL, so the stored value changes but
// the behaviour does not. The column keeps its original CHECK clause: dropping it
// would require rebuilding the table in SQLite, and "global" merely being
// permitted-but-unused is harmless, whereas a rebuild risks every existing
// workspace row for no functional gain. Readers fold it to "auto" anyway, so this
// migration exists to stop stale rows from carrying a value nothing selects.
const schemaV69 = `
UPDATE workspaces SET agent_api_mode='auto' WHERE agent_api_mode='global';
`

const schemaV27 = `
CREATE TABLE IF NOT EXISTS sync_settings (
    scope TEXT PRIMARY KEY,
    enabled INTEGER NOT NULL DEFAULT 0,
    endpoint TEXT NOT NULL DEFAULT '',
    device_id TEXT NOT NULL DEFAULT '',
    interval_seconds INTEGER NOT NULL DEFAULT 300,
    updated_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS sync_state (
    scope TEXT PRIMARY KEY,
    cursor TEXT NOT NULL DEFAULT '',
    last_push_at TEXT NOT NULL DEFAULT '',
    last_pull_at TEXT NOT NULL DEFAULT '',
    last_error TEXT NOT NULL DEFAULT '',
    updated_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS sync_outbox (
    id TEXT PRIMARY KEY,
    scope TEXT NOT NULL,
    object_type TEXT NOT NULL,
    object_id TEXT NOT NULL,
    operation TEXT NOT NULL,
    payload_json TEXT NOT NULL DEFAULT '{}',
    base_version TEXT NOT NULL DEFAULT '',
    idempotency_key TEXT NOT NULL UNIQUE,
    status TEXT NOT NULL DEFAULT 'pending',
    attempts INTEGER NOT NULL DEFAULT 0,
    next_attempt_at TEXT NOT NULL DEFAULT '',
    last_error TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_sync_outbox_pending ON sync_outbox(scope,status,next_attempt_at,created_at);
CREATE TABLE IF NOT EXISTS sync_conflicts (
    id TEXT PRIMARY KEY,
    scope TEXT NOT NULL,
    object_type TEXT NOT NULL,
    object_id TEXT NOT NULL,
    local_payload_json TEXT NOT NULL DEFAULT '{}',
    remote_payload_json TEXT NOT NULL DEFAULT '{}',
    local_version TEXT NOT NULL DEFAULT '',
    remote_version TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'open',
    created_at TEXT NOT NULL,
    resolved_at TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_sync_conflicts_open ON sync_conflicts(scope,status,created_at);
CREATE TABLE IF NOT EXISTS sync_applied (
    idempotency_key TEXT PRIMARY KEY,
    scope TEXT NOT NULL,
    object_type TEXT NOT NULL,
    object_id TEXT NOT NULL,
    remote_version TEXT NOT NULL DEFAULT '',
    applied_at TEXT NOT NULL
);
`

const schemaV29 = `
ALTER TABLE workspaces ADD COLUMN owner_device_id TEXT NOT NULL DEFAULT '';
ALTER TABLE workspaces ADD COLUMN read_only INTEGER NOT NULL DEFAULT 0;
CREATE INDEX IF NOT EXISTS idx_workspaces_owner_device ON workspaces(owner_device_id,read_only);
CREATE TABLE IF NOT EXISTS sync_remote_task_objects (
    owner_device_id TEXT NOT NULL,
    object_type TEXT NOT NULL,
    object_id TEXT NOT NULL,
    task_id TEXT NOT NULL DEFAULT '',
    project_id TEXT NOT NULL DEFAULT '',
    payload_json TEXT NOT NULL,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    PRIMARY KEY(owner_device_id,object_type,object_id)
);
CREATE INDEX IF NOT EXISTS idx_sync_remote_task_objects_task ON sync_remote_task_objects(owner_device_id,task_id,object_type);
`

const schemaV28 = `
ALTER TABLE sync_settings ADD COLUMN secret_selection_json TEXT NOT NULL DEFAULT '{}';
`

const schemaV30 = `
ALTER TABLE sync_settings ADD COLUMN device_name TEXT NOT NULL DEFAULT '';
UPDATE sync_settings SET device_name=device_id WHERE device_name='';
`

const schemaV1 = `
PRAGMA foreign_keys = ON;
PRAGMA journal_mode = WAL;
PRAGMA busy_timeout = 5000;

CREATE TABLE IF NOT EXISTS schema_migrations (
    version INTEGER PRIMARY KEY,
    applied_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS owners (
    id TEXT PRIMARY KEY,
    username TEXT NOT NULL UNIQUE,
    password_hash TEXT NOT NULL,
    created_at TEXT NOT NULL,
    last_login_at TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS sessions (
    id TEXT PRIMARY KEY,
    owner_id TEXT NOT NULL REFERENCES owners(id) ON DELETE CASCADE,
    token_hash TEXT NOT NULL UNIQUE,
    csrf_token TEXT NOT NULL,
    created_at TEXT NOT NULL,
    last_seen_at TEXT NOT NULL,
    expires_at TEXT NOT NULL,
    revoked_at TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_sessions_token ON sessions(token_hash);

CREATE TABLE IF NOT EXISTS projects (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    repository_identity TEXT NOT NULL DEFAULT '',
    default_workspace_id TEXT NOT NULL DEFAULT '',
    default_branch TEXT NOT NULL DEFAULT '',
    knowledge_state TEXT NOT NULL DEFAULT 'uninitialized'
        CHECK(knowledge_state IN ('uninitialized','initializing','ready','error')),
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS workspaces (
    id TEXT PRIMARY KEY,
    project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    locality TEXT NOT NULL,
    transport TEXT NOT NULL,
    root_path TEXT NOT NULL,
    ssh_host TEXT NOT NULL DEFAULT '',
    ssh_user TEXT NOT NULL DEFAULT '',
    ssh_port INTEGER NOT NULL DEFAULT 22,
    platform TEXT NOT NULL DEFAULT '',
    health TEXT NOT NULL DEFAULT 'unknown',
    capabilities_json TEXT NOT NULL DEFAULT '{}',
    repository_json TEXT NOT NULL DEFAULT '{}',
    last_detected_at TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_workspaces_project ON workspaces(project_id);

CREATE TABLE IF NOT EXISTS models (
    id TEXT PRIMARY KEY,
    display_name TEXT NOT NULL,
    provider_id TEXT NOT NULL,
    backend TEXT NOT NULL,
    wire_model TEXT NOT NULL,
    wire_api TEXT NOT NULL DEFAULT '',
    context_window INTEGER NOT NULL DEFAULT 0,
    max_output_tokens INTEGER NOT NULL DEFAULT 0,
    auto_compact_window INTEGER NOT NULL DEFAULT 0,
    default_effort TEXT NOT NULL DEFAULT '',
    capabilities_json TEXT NOT NULL DEFAULT '{}',
    default_env_group_id TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS env_groups (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    provider_id TEXT NOT NULL,
    backend TEXT NOT NULL,
    revision INTEGER NOT NULL,
    environment_json TEXT NOT NULL DEFAULT '{}',
    secret_names_json TEXT NOT NULL DEFAULT '[]',
    secret_configured INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS runtime_config_snapshots (
    id TEXT PRIMARY KEY,
    workspace_id TEXT NOT NULL REFERENCES workspaces(id),
    backend TEXT NOT NULL,
    backend_version TEXT NOT NULL DEFAULT '',
    model_id TEXT NOT NULL REFERENCES models(id),
    wire_model TEXT NOT NULL,
    env_group_id TEXT NOT NULL REFERENCES env_groups(id),
    env_group_revision INTEGER NOT NULL,
    reasoning_effort TEXT NOT NULL DEFAULT '',
    permissions_json TEXT NOT NULL DEFAULT '{}',
    created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS tasks (
    id TEXT PRIMARY KEY,
    project_id TEXT NOT NULL REFERENCES projects(id),
    workspace_id TEXT NOT NULL REFERENCES workspaces(id),
    title TEXT NOT NULL,
    original_request TEXT NOT NULL,
    current_goal TEXT NOT NULL,
    status TEXT NOT NULL,
    target_branch TEXT NOT NULL DEFAULT '',
    base_commit TEXT NOT NULL DEFAULT '',
    task_branch TEXT NOT NULL DEFAULT '',
    task_workspace_path TEXT NOT NULL DEFAULT '',
    runtime_config_snapshot_id TEXT NOT NULL REFERENCES runtime_config_snapshots(id),
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    completed_at TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_tasks_project ON tasks(project_id);
CREATE INDEX IF NOT EXISTS idx_tasks_status ON tasks(status);

CREATE TABLE IF NOT EXISTS messages (
    id TEXT PRIMARY KEY,
    task_id TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    turn_id TEXT NOT NULL DEFAULT '',
    role TEXT NOT NULL,
    sender TEXT NOT NULL,
    content TEXT NOT NULL,
    created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_messages_task ON messages(task_id, created_at);

CREATE TABLE IF NOT EXISTS turns (
    id TEXT PRIMARY KEY,
    task_id TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    agent_id TEXT NOT NULL,
    sequence INTEGER NOT NULL,
    input_message_id TEXT NOT NULL REFERENCES messages(id),
    status TEXT NOT NULL,
    waiting_reason TEXT NOT NULL DEFAULT '',
    backend_session_id TEXT NOT NULL DEFAULT '',
    runtime_config_snapshot_id TEXT NOT NULL REFERENCES runtime_config_snapshots(id),
    queued_at TEXT NOT NULL,
    prepared_at TEXT NOT NULL DEFAULT '',
    started_at TEXT NOT NULL DEFAULT '',
    finished_at TEXT NOT NULL DEFAULT '',
    exit_code INTEGER,
    result TEXT NOT NULL DEFAULT '',
    error TEXT NOT NULL DEFAULT '',
    UNIQUE(task_id, sequence)
);
CREATE INDEX IF NOT EXISTS idx_turns_task ON turns(task_id, sequence);

CREATE TABLE IF NOT EXISTS backend_sessions (
    id TEXT PRIMARY KEY,
    task_id TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    agent_id TEXT NOT NULL,
    workspace_id TEXT NOT NULL REFERENCES workspaces(id),
    backend TEXT NOT NULL,
    model_id TEXT NOT NULL REFERENCES models(id),
    env_group_revision INTEGER NOT NULL,
    provider_session_id TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL,
    context_usage_json TEXT NOT NULL DEFAULT '{}',
    created_at TEXT NOT NULL,
    last_used_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_backend_sessions_identity
ON backend_sessions(task_id, agent_id, workspace_id, backend, model_id, env_group_revision);

CREATE TABLE IF NOT EXISTS task_memory (
    task_id TEXT PRIMARY KEY REFERENCES tasks(id) ON DELETE CASCADE,
    current_goal TEXT NOT NULL DEFAULT '',
    decisions_json TEXT NOT NULL DEFAULT '[]',
    facts_json TEXT NOT NULL DEFAULT '[]',
    excluded_json TEXT NOT NULL DEFAULT '[]',
    progress_json TEXT NOT NULL DEFAULT '[]',
    verification_json TEXT NOT NULL DEFAULT '[]',
    next_actions_json TEXT NOT NULL DEFAULT '[]',
    extra_json TEXT NOT NULL DEFAULT '{}',
    updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS knowledge_entries (
    id TEXT PRIMARY KEY,
    scope TEXT NOT NULL,
    project_id TEXT NOT NULL DEFAULT '',
    type TEXT NOT NULL,
    title TEXT NOT NULL,
    body TEXT NOT NULL,
    status TEXT NOT NULL,
    branch_scope TEXT NOT NULL DEFAULT '',
    evidence_json TEXT NOT NULL DEFAULT '{}',
    confidence REAL NOT NULL DEFAULT 0,
    source_task_id TEXT NOT NULL DEFAULT '',
    source_turn_id TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    last_verified_at TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_knowledge_scope ON knowledge_entries(scope, project_id, status);

CREATE TABLE IF NOT EXISTS events (
    sequence INTEGER PRIMARY KEY AUTOINCREMENT,
    id TEXT NOT NULL UNIQUE,
    aggregate_type TEXT NOT NULL,
    aggregate_id TEXT NOT NULL,
    type TEXT NOT NULL,
    data_json TEXT NOT NULL,
    occurred_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_events_aggregate ON events(aggregate_type, aggregate_id, sequence);

CREATE TABLE IF NOT EXISTS audit_events (
    sequence INTEGER PRIMARY KEY AUTOINCREMENT,
    id TEXT NOT NULL UNIQUE,
    owner_id TEXT NOT NULL DEFAULT '',
    action TEXT NOT NULL,
    resource_type TEXT NOT NULL,
    resource_id TEXT NOT NULL DEFAULT '',
    data_json TEXT NOT NULL,
    occurred_at TEXT NOT NULL
);
`

const schemaV2 = `
CREATE UNIQUE INDEX IF NOT EXISTS idx_turns_one_active
ON turns(task_id)
WHERE status IN ('queued', 'preparing', 'starting', 'running', 'waiting');
`

const schemaV3 = `
ALTER TABLE projects ADD COLUMN project_type TEXT NOT NULL DEFAULT 'folder';
`

const schemaV4 = `
CREATE TABLE IF NOT EXISTS providers (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    base_url TEXT NOT NULL DEFAULT '',
    auth_style TEXT NOT NULL DEFAULT 'auto',
    credential_ref TEXT NOT NULL DEFAULT '',
    credential_configured INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
`

const schemaV5 = `
ALTER TABLE providers ADD COLUMN anthropic_base_url TEXT NOT NULL DEFAULT '';
`

const schemaV6 = `
ALTER TABLE workspaces ADD COLUMN distro TEXT NOT NULL DEFAULT '';
`

const schemaV7 = `
ALTER TABLE workspaces ADD COLUMN isolation TEXT NOT NULL DEFAULT '';
ALTER TABLE workspaces ADD COLUMN worktree_dir TEXT NOT NULL DEFAULT '';
ALTER TABLE tasks ADD COLUMN code TEXT NOT NULL DEFAULT '';
`

const schemaV8 = `
DROP INDEX IF EXISTS idx_turns_one_active;

CREATE TABLE IF NOT EXISTS task_rounds (
    id TEXT PRIMARY KEY,
    task_id TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    sequence INTEGER NOT NULL,
    input_message_id TEXT NOT NULL REFERENCES messages(id),
    status TEXT NOT NULL,
    created_at TEXT NOT NULL,
    started_at TEXT NOT NULL DEFAULT '',
    finished_at TEXT NOT NULL DEFAULT '',
    UNIQUE(task_id, sequence)
);
CREATE INDEX IF NOT EXISTS idx_rounds_task ON task_rounds(task_id, sequence);
CREATE UNIQUE INDEX IF NOT EXISTS idx_rounds_one_active
ON task_rounds(task_id)
WHERE status IN ('running', 'waiting');

ALTER TABLE turns ADD COLUMN round_id TEXT NOT NULL DEFAULT '';
ALTER TABLE turns ADD COLUMN parent_turn_id TEXT NOT NULL DEFAULT '';
ALTER TABLE turns ADD COLUMN attempt INTEGER NOT NULL DEFAULT 1;
ALTER TABLE turns ADD COLUMN generation INTEGER NOT NULL DEFAULT 0;
ALTER TABLE turns ADD COLUMN required INTEGER NOT NULL DEFAULT 1;
ALTER TABLE turns ADD COLUMN title TEXT NOT NULL DEFAULT '';
ALTER TABLE turns ADD COLUMN instruction TEXT NOT NULL DEFAULT '';
ALTER TABLE turns ADD COLUMN context_window INTEGER NOT NULL DEFAULT 0;
ALTER TABLE turns ADD COLUMN prompt_chars INTEGER NOT NULL DEFAULT 0;
ALTER TABLE turns ADD COLUMN prompt_snapshot TEXT NOT NULL DEFAULT '';
ALTER TABLE turns ADD COLUMN usage_json TEXT NOT NULL DEFAULT '{}';

INSERT OR IGNORE INTO task_rounds(id,task_id,sequence,input_message_id,status,created_at,started_at,finished_at)
SELECT
    'round-' || id,
    task_id,
    sequence,
    input_message_id,
    CASE
        WHEN status='succeeded' THEN 'completed'
        WHEN status='failed' OR status='blocked' THEN 'failed'
        WHEN status='interrupted' THEN 'interrupted'
        ELSE 'running'
    END,
    queued_at,
    started_at,
    finished_at
FROM turns;

UPDATE turns SET round_id='round-' || id WHERE round_id='';

CREATE INDEX IF NOT EXISTS idx_turns_round ON turns(round_id, sequence);
CREATE INDEX IF NOT EXISTS idx_turns_agent ON turns(task_id, agent_id, sequence);
CREATE UNIQUE INDEX IF NOT EXISTS idx_turns_one_active_agent
ON turns(round_id, agent_id)
WHERE status IN ('queued', 'preparing', 'starting', 'running', 'waiting');

CREATE TABLE IF NOT EXISTS conversation_items (
    sequence INTEGER PRIMARY KEY AUTOINCREMENT,
    id TEXT NOT NULL UNIQUE,
    task_id TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    round_id TEXT NOT NULL DEFAULT '',
    turn_id TEXT NOT NULL DEFAULT '',
    agent_id TEXT NOT NULL DEFAULT '',
    category TEXT NOT NULL,
    kind TEXT NOT NULL,
    summary TEXT NOT NULL,
    payload_json TEXT NOT NULL DEFAULT '{}',
    created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_conversation_task
ON conversation_items(task_id, sequence DESC);
CREATE INDEX IF NOT EXISTS idx_conversation_category
ON conversation_items(task_id, category, sequence DESC);
CREATE INDEX IF NOT EXISTS idx_conversation_turn
ON conversation_items(turn_id, sequence);

INSERT OR IGNORE INTO conversation_items(
    id,task_id,round_id,turn_id,agent_id,category,kind,summary,payload_json,created_at
)
SELECT
    'conversation-' || messages.id,
    messages.task_id,
    COALESCE(turns.round_id, ''),
    messages.turn_id,
    messages.sender,
    'chat',
    CASE WHEN messages.role='user' THEN 'user_message' ELSE 'agent_message' END,
    messages.content,
    '{}',
    messages.created_at
FROM messages
LEFT JOIN turns ON turns.id=messages.turn_id
ORDER BY messages.created_at,messages.id;
`

const schemaV9 = `
ALTER TABLE tasks ADD COLUMN collaboration_mode TEXT NOT NULL DEFAULT 'auto';
ALTER TABLE tasks ADD COLUMN max_agents INTEGER NOT NULL DEFAULT 3;
ALTER TABLE turns ADD COLUMN inbox_batch_id TEXT NOT NULL DEFAULT '';

ALTER TABLE conversation_items ADD COLUMN stream_agent_id TEXT NOT NULL DEFAULT '';
ALTER TABLE conversation_items ADD COLUMN from_agent_id TEXT NOT NULL DEFAULT '';
ALTER TABLE conversation_items ADD COLUMN to_agent_id TEXT NOT NULL DEFAULT '';
ALTER TABLE conversation_items ADD COLUMN route_kind TEXT NOT NULL DEFAULT '';

UPDATE conversation_items
SET stream_agent_id=CASE WHEN agent_id='' OR agent_id='owner' THEN 'main' ELSE agent_id END
WHERE stream_agent_id='';
UPDATE conversation_items
SET from_agent_id=agent_id
WHERE from_agent_id='';
UPDATE conversation_items
SET to_agent_id=CASE WHEN agent_id='owner' THEN 'main' ELSE agent_id END
WHERE to_agent_id='';

CREATE INDEX IF NOT EXISTS idx_conversation_stream
ON conversation_items(task_id, stream_agent_id, sequence DESC);

CREATE TABLE IF NOT EXISTS task_agents (
    task_id TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    agent_id TEXT NOT NULL,
    role TEXT NOT NULL,
    status TEXT NOT NULL DEFAULT 'idle',
    title TEXT NOT NULL DEFAULT '',
    runtime_config_snapshot_id TEXT NOT NULL REFERENCES runtime_config_snapshots(id),
    inherit_main INTEGER NOT NULL DEFAULT 0,
    last_read_sequence INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    PRIMARY KEY(task_id, agent_id)
);
CREATE INDEX IF NOT EXISTS idx_task_agents_task
ON task_agents(task_id, created_at);

INSERT OR IGNORE INTO task_agents(
    task_id,agent_id,role,status,title,runtime_config_snapshot_id,inherit_main,last_read_sequence,created_at,updated_at
)
SELECT
    id,'main','main','idle','Main agent',runtime_config_snapshot_id,0,0,created_at,updated_at
FROM tasks;

CREATE TABLE IF NOT EXISTS agent_inbox (
    sequence INTEGER PRIMARY KEY AUTOINCREMENT,
    id TEXT NOT NULL UNIQUE,
    task_id TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    round_id TEXT NOT NULL REFERENCES task_rounds(id) ON DELETE CASCADE,
    target_agent_id TEXT NOT NULL,
    source_agent_id TEXT NOT NULL,
    source_kind TEXT NOT NULL,
    source_turn_id TEXT NOT NULL DEFAULT '',
    message_id TEXT NOT NULL DEFAULT '',
    content TEXT NOT NULL,
    payload_json TEXT NOT NULL DEFAULT '{}',
    status TEXT NOT NULL DEFAULT 'pending',
    batch_id TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    claimed_at TEXT NOT NULL DEFAULT '',
    processed_at TEXT NOT NULL DEFAULT '',
    FOREIGN KEY(task_id,target_agent_id) REFERENCES task_agents(task_id,agent_id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_agent_inbox_pending
ON agent_inbox(task_id,target_agent_id,status,sequence);
CREATE UNIQUE INDEX IF NOT EXISTS idx_agent_inbox_routed_turn
ON agent_inbox(task_id,target_agent_id,source_turn_id,source_kind)
WHERE source_turn_id<>'';
`

const schemaV10 = `
CREATE TABLE IF NOT EXISTS agent_session_handoffs (
    id TEXT PRIMARY KEY,
    task_id TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    agent_id TEXT NOT NULL,
    source_backend_session_id TEXT NOT NULL REFERENCES backend_sessions(id) ON DELETE CASCADE,
    mode TEXT NOT NULL,
    summary TEXT NOT NULL,
    status TEXT NOT NULL DEFAULT 'pending',
    created_at TEXT NOT NULL,
    consumed_at TEXT NOT NULL DEFAULT '',
    FOREIGN KEY(task_id,agent_id) REFERENCES task_agents(task_id,agent_id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_agent_session_handoffs_pending
ON agent_session_handoffs(task_id,agent_id,status,created_at);
`

const schemaV11 = `
CREATE TABLE IF NOT EXISTS prompt_template_overrides (
    id TEXT PRIMARY KEY,
    content TEXT NOT NULL,
    version INTEGER NOT NULL DEFAULT 1,
    updated_at TEXT NOT NULL
);
`

const schemaV12 = `
DROP TABLE IF EXISTS prompt_route_overrides;
`

const schemaV13 = `
CREATE TABLE IF NOT EXISTS hardware_groups (
    task_id TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    id TEXT NOT NULL,
    position INTEGER NOT NULL DEFAULT 0,
    description TEXT NOT NULL DEFAULT '',
    mode TEXT NOT NULL DEFAULT 'off',
    serial_device TEXT NOT NULL DEFAULT '',
    serial_baudrate INTEGER NOT NULL DEFAULT 115200,
    network_host TEXT NOT NULL DEFAULT '',
    network_port INTEGER NOT NULL DEFAULT 23,
    network_protocol TEXT NOT NULL DEFAULT 'telnet',
    username TEXT NOT NULL DEFAULT '',
    credential_ref TEXT NOT NULL DEFAULT '',
    password_configured INTEGER NOT NULL DEFAULT 0,
    access TEXT NOT NULL DEFAULT 'read_write',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    PRIMARY KEY(task_id,id)
);
CREATE INDEX IF NOT EXISTS idx_hardware_groups_task
ON hardware_groups(task_id,position);

CREATE TABLE IF NOT EXISTS hardware_io (
    sequence INTEGER PRIMARY KEY AUTOINCREMENT,
    id TEXT NOT NULL UNIQUE,
    task_id TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    hardware_id TEXT NOT NULL,
    transport TEXT NOT NULL,
    direction TEXT NOT NULL,
    data TEXT NOT NULL,
    encoding TEXT NOT NULL DEFAULT 'text',
    source TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_hardware_io_stream
ON hardware_io(task_id,hardware_id,transport,sequence);
`

const schemaV14 = `
ALTER TABLE hardware_groups ADD COLUMN ssh_auth TEXT NOT NULL DEFAULT 'auto';
`

const schemaV73 = `
CREATE TABLE IF NOT EXISTS hardware_resources (
    id TEXT PRIMARY KEY,
    description TEXT NOT NULL DEFAULT '',
    mode TEXT NOT NULL DEFAULT 'off',
    serial_device TEXT NOT NULL DEFAULT '',
    serial_baudrate INTEGER NOT NULL DEFAULT 115200,
    network_host TEXT NOT NULL DEFAULT '',
    network_port INTEGER NOT NULL DEFAULT 23,
    network_protocol TEXT NOT NULL DEFAULT 'telnet',
    ssh_auth TEXT NOT NULL DEFAULT 'auto',
    username TEXT NOT NULL DEFAULT '',
    credential_ref TEXT NOT NULL DEFAULT '',
    password_configured INTEGER NOT NULL DEFAULT 0,
    access TEXT NOT NULL DEFAULT 'read_write',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_hardware_resources_updated
ON hardware_resources(updated_at,id);

CREATE TABLE IF NOT EXISTS task_hardware_bindings (
    task_id TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    id TEXT NOT NULL,
    resource_id TEXT NOT NULL REFERENCES hardware_resources(id) ON DELETE CASCADE,
    position INTEGER NOT NULL DEFAULT 0,
    access TEXT NOT NULL DEFAULT 'read_only',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    PRIMARY KEY(task_id,id),
    UNIQUE(task_id,resource_id)
);
CREATE INDEX IF NOT EXISTS idx_task_hardware_bindings_task
ON task_hardware_bindings(task_id,position,id);
CREATE INDEX IF NOT EXISTS idx_task_hardware_bindings_resource
ON task_hardware_bindings(resource_id,task_id);
`

const schemaV15 = `
ALTER TABLE tasks ADD COLUMN isolation TEXT NOT NULL DEFAULT '';
ALTER TABLE tasks ADD COLUMN worktree_dir TEXT NOT NULL DEFAULT '';

UPDATE tasks
SET isolation = CASE
        WHEN (SELECT isolation FROM workspaces WHERE workspaces.id=tasks.workspace_id) IN ('worktree','inplace')
            THEN (SELECT isolation FROM workspaces WHERE workspaces.id=tasks.workspace_id)
        WHEN (SELECT project_type FROM projects WHERE projects.id=tasks.project_id)='git' THEN 'worktree'
        ELSE 'inplace'
    END,
    worktree_dir = CASE
        WHEN (SELECT isolation FROM workspaces WHERE workspaces.id=tasks.workspace_id)='worktree'
            THEN COALESCE((SELECT worktree_dir FROM workspaces WHERE workspaces.id=tasks.workspace_id),'')
        ELSE ''
    END
WHERE isolation='';

UPDATE workspaces SET isolation='', worktree_dir='';
`

const schemaV16 = `
ALTER TABLE workspaces ADD COLUMN ssh_auth TEXT NOT NULL DEFAULT 'auto';
ALTER TABLE workspaces ADD COLUMN ssh_credential_ref TEXT NOT NULL DEFAULT '';
ALTER TABLE workspaces ADD COLUMN ssh_password_configured INTEGER NOT NULL DEFAULT 0;
`

const schemaV17 = `
CREATE TABLE codex_accounts (
    id TEXT PRIMARY KEY,
    label TEXT NOT NULL,
    email TEXT NOT NULL DEFAULT '',
    account_id TEXT NOT NULL DEFAULT '',
    plan_type TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'ready',
    credential_ref TEXT NOT NULL,
    credential_configured INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    last_used_at TEXT NOT NULL DEFAULT ''
);
CREATE INDEX idx_codex_accounts_email ON codex_accounts(email);

ALTER TABLE models ADD COLUMN source TEXT NOT NULL DEFAULT 'provider';
ALTER TABLE models ADD COLUMN codex_account_id TEXT NOT NULL DEFAULT '';
ALTER TABLE runtime_config_snapshots ADD COLUMN codex_account_id TEXT NOT NULL DEFAULT '';
ALTER TABLE backend_sessions ADD COLUMN codex_account_id TEXT NOT NULL DEFAULT '';
`

const schemaV18 = `
CREATE TABLE proxy_settings (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    http_proxy TEXT NOT NULL DEFAULT '',
    https_proxy TEXT NOT NULL DEFAULT '',
    no_proxy TEXT NOT NULL DEFAULT '',
    updated_at TEXT NOT NULL DEFAULT ''
);
INSERT INTO proxy_settings(id,http_proxy,https_proxy,no_proxy,updated_at)
VALUES(1,'http://127.0.0.1:7897','http://127.0.0.1:7897','localhost,127.0.0.1,::1',strftime('%Y-%m-%dT%H:%M:%fZ','now'));

ALTER TABLE runtime_config_snapshots ADD COLUMN proxy_enabled INTEGER NOT NULL DEFAULT 0;
ALTER TABLE codex_accounts ADD COLUMN proxy_enabled INTEGER NOT NULL DEFAULT 0;
`

const schemaV19 = `
ALTER TABLE codex_accounts ADD COLUMN usage_json TEXT NOT NULL DEFAULT '{}';
ALTER TABLE codex_accounts ADD COLUMN usage_updated_at TEXT NOT NULL DEFAULT '';
ALTER TABLE codex_accounts ADD COLUMN usage_error TEXT NOT NULL DEFAULT '';
ALTER TABLE codex_accounts ADD COLUMN models_json TEXT NOT NULL DEFAULT '[]';
ALTER TABLE codex_accounts ADD COLUMN models_updated_at TEXT NOT NULL DEFAULT '';
ALTER TABLE codex_accounts ADD COLUMN models_error TEXT NOT NULL DEFAULT '';
`

const schemaV20 = `
DELETE FROM runtime_config_snapshots
WHERE model_id IN (SELECT id FROM models WHERE source='official' AND codex_account_id<>'')
  AND NOT EXISTS(SELECT 1 FROM tasks WHERE runtime_config_snapshot_id=runtime_config_snapshots.id)
  AND NOT EXISTS(SELECT 1 FROM task_agents WHERE runtime_config_snapshot_id=runtime_config_snapshots.id)
  AND NOT EXISTS(SELECT 1 FROM turns WHERE runtime_config_snapshot_id=runtime_config_snapshots.id);

DELETE FROM models
WHERE source='official' AND codex_account_id<>''
  AND NOT EXISTS(SELECT 1 FROM runtime_config_snapshots WHERE model_id=models.id)
  AND NOT EXISTS(SELECT 1 FROM backend_sessions WHERE model_id=models.id);

DELETE FROM providers WHERE id='official-codex';
`

const schemaV21 = `
ALTER TABLE models ADD COLUMN deleted_at TEXT NOT NULL DEFAULT '';
CREATE INDEX idx_models_visible ON models(deleted_at,provider_id,display_name);
`

const schemaV22 = `
ALTER TABLE projects ADD COLUMN knowledge_policy TEXT NOT NULL DEFAULT 'enabled';
ALTER TABLE projects ADD COLUMN knowledge_revision INTEGER NOT NULL DEFAULT 0;
ALTER TABLE tasks ADD COLUMN knowledge_policy TEXT NOT NULL DEFAULT 'inherit';

ALTER TABLE knowledge_entries ADD COLUMN product_line_id TEXT NOT NULL DEFAULT '';
ALTER TABLE knowledge_entries ADD COLUMN revision INTEGER NOT NULL DEFAULT 1;
ALTER TABLE knowledge_entries ADD COLUMN content_hash TEXT NOT NULL DEFAULT '';
ALTER TABLE knowledge_entries ADD COLUMN verified_commit TEXT NOT NULL DEFAULT '';
ALTER TABLE knowledge_entries ADD COLUMN helped_count INTEGER NOT NULL DEFAULT 0;
ALTER TABLE knowledge_entries ADD COLUMN stale_count INTEGER NOT NULL DEFAULT 0;
ALTER TABLE knowledge_entries ADD COLUMN feedback_state TEXT NOT NULL DEFAULT '';

CREATE TABLE product_lines (
    id TEXT PRIMARY KEY,
    project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    branch_pattern TEXT NOT NULL DEFAULT '',
    is_default INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
CREATE INDEX idx_product_lines_project ON product_lines(project_id,is_default,name);

CREATE TABLE skills (
    id TEXT PRIMARY KEY,
    scope TEXT NOT NULL,
    project_id TEXT NOT NULL DEFAULT '',
    name TEXT NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    instructions TEXT NOT NULL,
    version INTEGER NOT NULL DEFAULT 1,
    status TEXT NOT NULL DEFAULT 'active',
    enabled INTEGER NOT NULL DEFAULT 1,
    source_path TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
CREATE INDEX idx_skills_scope ON skills(scope,project_id,status,enabled,name);
`

const schemaV23 = `
ALTER TABLE tasks ADD COLUMN skill_ids_json TEXT NOT NULL DEFAULT '[]';
`

const schemaV24 = `
ALTER TABLE skills ADD COLUMN package_slug TEXT NOT NULL DEFAULT '';
UPDATE skills SET package_slug=id WHERE package_slug='';
CREATE UNIQUE INDEX idx_skills_package_slug ON skills(package_slug);
`

const schemaV25 = `
ALTER TABLE tasks ADD COLUMN agent_capabilities_json TEXT NOT NULL DEFAULT '{}';
`

const schemaV26 = `
ALTER TABLE turns ADD COLUMN context_ready_at TEXT NOT NULL DEFAULT '';
ALTER TABLE turns ADD COLUMN session_ready_at TEXT NOT NULL DEFAULT '';
ALTER TABLE turns ADD COLUMN first_event_at TEXT NOT NULL DEFAULT '';
ALTER TABLE turns ADD COLUMN last_activity_at TEXT NOT NULL DEFAULT '';
ALTER TABLE turns ADD COLUMN stalled_at TEXT NOT NULL DEFAULT '';
ALTER TABLE turns ADD COLUMN backend_finished_at TEXT NOT NULL DEFAULT '';
`

func (s *Store) tableHasColumn(ctx context.Context, table, column string) bool {
	var exists bool
	_ = s.db.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM pragma_table_info(?) WHERE name=?)`, table, column).Scan(&exists)
	return exists
}

func (s *Store) migrate(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, schemaV1); err != nil {
		return fmt.Errorf("apply schema v1: %w", err)
	}
	if _, err := s.db.ExecContext(
		ctx,
		`INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(1, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`,
	); err != nil {
		return fmt.Errorf("record schema v1: %w", err)
	}
	var hasV2 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=2)`).Scan(&hasV2)
	if !hasV2 {
		if _, err := s.db.ExecContext(ctx, schemaV2); err != nil {
			return fmt.Errorf("apply schema v2: %w", err)
		}
	}
	if _, err := s.db.ExecContext(
		ctx,
		`INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(2, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`,
	); err != nil {
		return fmt.Errorf("record schema v2: %w", err)
	}
	var hasV3 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=3)`).Scan(&hasV3)
	if !hasV3 {
		if _, err := s.db.ExecContext(ctx, schemaV3); err != nil {
			return fmt.Errorf("apply schema v3: %w", err)
		}
	}
	if _, err := s.db.ExecContext(
		ctx,
		`INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(3, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`,
	); err != nil {
		return fmt.Errorf("record schema v3: %w", err)
	}
	var hasV4 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=4)`).Scan(&hasV4)
	if !hasV4 {
		if _, err := s.db.ExecContext(ctx, schemaV4); err != nil {
			return fmt.Errorf("apply schema v4: %w", err)
		}
	}
	if _, err := s.db.ExecContext(
		ctx,
		`INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(4, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`,
	); err != nil {
		return fmt.Errorf("record schema v4: %w", err)
	}
	var hasV5 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=5)`).Scan(&hasV5)
	if !hasV5 {
		if _, err := s.db.ExecContext(ctx, schemaV5); err != nil {
			return fmt.Errorf("apply schema v5: %w", err)
		}
	}
	if _, err := s.db.ExecContext(
		ctx,
		`INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(5, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`,
	); err != nil {
		return fmt.Errorf("record schema v5: %w", err)
	}
	var hasV6 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=6)`).Scan(&hasV6)
	if !hasV6 {
		if _, err := s.db.ExecContext(ctx, schemaV6); err != nil {
			return fmt.Errorf("apply schema v6: %w", err)
		}
	}
	if _, err := s.db.ExecContext(
		ctx,
		`INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(6, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`,
	); err != nil {
		return fmt.Errorf("record schema v6: %w", err)
	}
	var hasV7 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=7)`).Scan(&hasV7)
	if !hasV7 {
		if _, err := s.db.ExecContext(ctx, schemaV7); err != nil {
			return fmt.Errorf("apply schema v7: %w", err)
		}
	}
	if _, err := s.db.ExecContext(
		ctx,
		`INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(7, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`,
	); err != nil {
		return fmt.Errorf("record schema v7: %w", err)
	}
	var hasV8 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=8)`).Scan(&hasV8)
	if !hasV8 {
		if _, err := s.db.ExecContext(ctx, schemaV8); err != nil {
			return fmt.Errorf("apply schema v8: %w", err)
		}
	}
	if _, err := s.db.ExecContext(
		ctx,
		`INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(8, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`,
	); err != nil {
		return fmt.Errorf("record schema v8: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, `DROP INDEX IF EXISTS idx_turns_one_active`); err != nil {
		return fmt.Errorf("remove legacy single-turn index: %w", err)
	}
	var hasV9 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=9)`).Scan(&hasV9)
	if !hasV9 {
		if _, err := s.db.ExecContext(ctx, schemaV9); err != nil {
			return fmt.Errorf("apply schema v9: %w", err)
		}
	}
	if _, err := s.db.ExecContext(
		ctx,
		`INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(9, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`,
	); err != nil {
		return fmt.Errorf("record schema v9: %w", err)
	}
	var hasV10 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=10)`).Scan(&hasV10)
	if !hasV10 {
		if _, err := s.db.ExecContext(ctx, schemaV10); err != nil {
			return fmt.Errorf("apply schema v10: %w", err)
		}
	}
	if _, err := s.db.ExecContext(
		ctx,
		`INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(10, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`,
	); err != nil {
		return fmt.Errorf("record schema v10: %w", err)
	}
	var hasV11 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=11)`).Scan(&hasV11)
	if !hasV11 {
		if _, err := s.db.ExecContext(ctx, schemaV11); err != nil {
			return fmt.Errorf("apply schema v11: %w", err)
		}
	}
	if _, err := s.db.ExecContext(
		ctx,
		`INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(11, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`,
	); err != nil {
		return fmt.Errorf("record schema v11: %w", err)
	}
	var hasV12 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=12)`).Scan(&hasV12)
	if !hasV12 {
		if _, err := s.db.ExecContext(ctx, schemaV12); err != nil {
			return fmt.Errorf("apply schema v12: %w", err)
		}
	}
	if _, err := s.db.ExecContext(
		ctx,
		`INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(12, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`,
	); err != nil {
		return fmt.Errorf("record schema v12: %w", err)
	}
	var hasV13 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=13)`).Scan(&hasV13)
	if !hasV13 {
		if _, err := s.db.ExecContext(ctx, schemaV13); err != nil {
			return fmt.Errorf("apply schema v13: %w", err)
		}
	}
	if _, err := s.db.ExecContext(
		ctx,
		`INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(13, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`,
	); err != nil {
		return fmt.Errorf("record schema v13: %w", err)
	}
	var hasV14 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=14)`).Scan(&hasV14)
	if !hasV14 {
		if _, err := s.db.ExecContext(ctx, schemaV14); err != nil {
			return fmt.Errorf("apply schema v14: %w", err)
		}
	}
	if _, err := s.db.ExecContext(
		ctx,
		`INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(14, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`,
	); err != nil {
		return fmt.Errorf("record schema v14: %w", err)
	}
	var hasV15 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=15)`).Scan(&hasV15)
	if !hasV15 {
		if _, err := s.db.ExecContext(ctx, schemaV15); err != nil {
			return fmt.Errorf("apply schema v15: %w", err)
		}
	}
	if _, err := s.db.ExecContext(
		ctx,
		`INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(15, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`,
	); err != nil {
		return fmt.Errorf("record schema v15: %w", err)
	}
	var hasV16 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=16)`).Scan(&hasV16)
	if !hasV16 {
		if _, err := s.db.ExecContext(ctx, schemaV16); err != nil {
			return fmt.Errorf("apply schema v16: %w", err)
		}
	}
	if _, err := s.db.ExecContext(
		ctx,
		`INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(16, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`,
	); err != nil {
		return fmt.Errorf("record schema v16: %w", err)
	}
	var hasV17 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=17)`).Scan(&hasV17)
	if !hasV17 {
		if _, err := s.db.ExecContext(ctx, schemaV17); err != nil {
			return fmt.Errorf("apply schema v17: %w", err)
		}
	}
	if _, err := s.db.ExecContext(
		ctx,
		`INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(17, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`,
	); err != nil {
		return fmt.Errorf("record schema v17: %w", err)
	}
	var hasV18 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=18)`).Scan(&hasV18)
	if !hasV18 {
		if _, err := s.db.ExecContext(ctx, schemaV18); err != nil {
			return fmt.Errorf("apply schema v18: %w", err)
		}
	}
	if _, err := s.db.ExecContext(
		ctx,
		`INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(18, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`,
	); err != nil {
		return fmt.Errorf("record schema v18: %w", err)
	}
	var hasV19 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=19)`).Scan(&hasV19)
	if !hasV19 {
		if _, err := s.db.ExecContext(ctx, schemaV19); err != nil {
			return fmt.Errorf("apply schema v19: %w", err)
		}
	}
	if _, err := s.db.ExecContext(
		ctx,
		`INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(19, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`,
	); err != nil {
		return fmt.Errorf("record schema v19: %w", err)
	}
	var hasV20 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=20)`).Scan(&hasV20)
	if !hasV20 {
		if _, err := s.db.ExecContext(ctx, schemaV20); err != nil {
			return fmt.Errorf("apply schema v20: %w", err)
		}
	}
	if _, err := s.db.ExecContext(
		ctx,
		`INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(20, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`,
	); err != nil {
		return fmt.Errorf("record schema v20: %w", err)
	}
	var hasV21 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=21)`).Scan(&hasV21)
	if !hasV21 {
		if _, err := s.db.ExecContext(ctx, schemaV21); err != nil {
			return fmt.Errorf("apply schema v21: %w", err)
		}
	}
	if _, err := s.db.ExecContext(
		ctx,
		`INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(21, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`,
	); err != nil {
		return fmt.Errorf("record schema v21: %w", err)
	}
	var hasV22 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=22)`).Scan(&hasV22)
	if !hasV22 {
		if _, err := s.db.ExecContext(ctx, schemaV22); err != nil {
			return fmt.Errorf("apply schema v22: %w", err)
		}
	}
	if _, err := s.db.ExecContext(
		ctx,
		`INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(22, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`,
	); err != nil {
		return fmt.Errorf("record schema v22: %w", err)
	}
	var hasV23 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=23)`).Scan(&hasV23)
	if !hasV23 {
		if _, err := s.db.ExecContext(ctx, schemaV23); err != nil {
			return fmt.Errorf("apply schema v23: %w", err)
		}
	}
	if _, err := s.db.ExecContext(
		ctx,
		`INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(23, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`,
	); err != nil {
		return fmt.Errorf("record schema v23: %w", err)
	}
	var hasV24 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=24)`).Scan(&hasV24)
	if !hasV24 {
		if _, err := s.db.ExecContext(ctx, schemaV24); err != nil {
			return fmt.Errorf("apply schema v24: %w", err)
		}
	}
	if _, err := s.db.ExecContext(
		ctx,
		`INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(24, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`,
	); err != nil {
		return fmt.Errorf("record schema v24: %w", err)
	}
	var hasV25 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=25)`).Scan(&hasV25)
	if !hasV25 {
		if _, err := s.db.ExecContext(ctx, schemaV25); err != nil {
			return fmt.Errorf("apply schema v25: %w", err)
		}
	}
	if _, err := s.db.ExecContext(
		ctx,
		`INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(25, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`,
	); err != nil {
		return fmt.Errorf("record schema v25: %w", err)
	}
	var hasV26 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=26)`).Scan(&hasV26)
	if !hasV26 {
		if _, err := s.db.ExecContext(ctx, schemaV26); err != nil {
			return fmt.Errorf("apply schema v26: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(26, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v26: %w", err)
	}
	var hasV27 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=27)`).Scan(&hasV27)
	if !hasV27 {
		if _, err := s.db.ExecContext(ctx, schemaV27); err != nil {
			return fmt.Errorf("apply schema v27: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(27, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v27: %w", err)
	}
	var hasV28 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=28)`).Scan(&hasV28)
	if !hasV28 {
		if _, err := s.db.ExecContext(ctx, schemaV28); err != nil {
			return fmt.Errorf("apply schema v28: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(28, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v28: %w", err)
	}
	var hasV29 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=29)`).Scan(&hasV29)
	if !hasV29 {
		if _, err := s.db.ExecContext(ctx, schemaV29); err != nil {
			return fmt.Errorf("apply schema v29: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(29, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v29: %w", err)
	}
	var hasV30 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=30)`).Scan(&hasV30)
	if !hasV30 {
		if _, err := s.db.ExecContext(ctx, schemaV30); err != nil {
			return fmt.Errorf("apply schema v30: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(30, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v30: %w", err)
	}
	var hasV31 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=31)`).Scan(&hasV31)
	if !hasV31 {
		if _, err := s.db.ExecContext(ctx, schemaV31); err != nil {
			return fmt.Errorf("apply schema v31: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(31, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v31: %w", err)
	}
	var hasV32 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=32)`).Scan(&hasV32)
	if !hasV32 {
		if _, err := s.db.ExecContext(ctx, schemaV32); err != nil {
			return fmt.Errorf("apply schema v32: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(32, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v32: %w", err)
	}
	var hasV33 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=33)`).Scan(&hasV33)
	if !hasV33 {
		if err := s.EnsureKnowledgeRoots(ctx); err != nil {
			return fmt.Errorf("apply schema v33: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(33, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v33: %w", err)
	}
	var hasV34 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=34)`).Scan(&hasV34)
	if !hasV34 {
		if _, err := s.db.ExecContext(ctx, schemaV34); err != nil {
			return fmt.Errorf("apply schema v34: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(34, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v34: %w", err)
	}
	var hasV35 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=35)`).Scan(&hasV35)
	if !hasV35 {
		if _, err := s.db.ExecContext(ctx, schemaV35); err != nil {
			return fmt.Errorf("apply schema v35: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(35, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v35: %w", err)
	}
	var hasV36 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=36)`).Scan(&hasV36)
	if !hasV36 {
		if _, err := s.db.ExecContext(ctx, schemaV36); err != nil {
			return fmt.Errorf("apply schema v36: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(36, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v36: %w", err)
	}
	var hasV37 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=37)`).Scan(&hasV37)
	if !hasV37 {
		if _, err := s.db.ExecContext(ctx, schemaV37); err != nil {
			return fmt.Errorf("apply schema v37: %w", err)
		}
		if _, err := s.db.ExecContext(ctx, `ALTER TABLE sync_outbox ADD COLUMN source_version TEXT NOT NULL DEFAULT ''`); err != nil && !strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
			return fmt.Errorf("apply schema v37 outbox source version: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(37, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v37: %w", err)
	}
	var hasV38 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=38)`).Scan(&hasV38)
	if !hasV38 {
		if _, err := s.db.ExecContext(ctx, schemaV38); err != nil {
			return fmt.Errorf("apply schema v38: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(38, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v38: %w", err)
	}
	var hasV39 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=39)`).Scan(&hasV39)
	if !hasV39 {
		if _, err := s.PruneImportedAHA1Worklogs(ctx); err != nil {
			return fmt.Errorf("apply schema v39 AHA1 worklog cleanup: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(39, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v39: %w", err)
	}
	var hasV40 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=40)`).Scan(&hasV40)
	if !hasV40 {
		if _, err := s.db.ExecContext(ctx, schemaV40); err != nil {
			return fmt.Errorf("apply schema v40: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(40, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v40: %w", err)
	}
	var hasV41 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=41)`).Scan(&hasV41)
	if !hasV41 {
		if _, err := s.db.ExecContext(ctx, `ALTER TABLE workspaces ADD COLUMN source_workspace_id TEXT NOT NULL DEFAULT ''`); err != nil && !strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
			return fmt.Errorf("apply schema v41 workspace source: %w", err)
		}
		if _, err := s.db.ExecContext(ctx, schemaV41); err != nil {
			return fmt.Errorf("apply schema v41: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(41, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v41: %w", err)
	}
	var hasV42 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=42)`).Scan(&hasV42)
	if !hasV42 {
		if err := s.EnsureGlobalKnowledgeCategories(ctx); err != nil {
			return fmt.Errorf("apply schema v42 global knowledge categories: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(42, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v42: %w", err)
	}
	var hasV43 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=43)`).Scan(&hasV43)
	if !hasV43 {
		if err := s.EnsureGlobalKnowledgeCategories(ctx); err != nil {
			return fmt.Errorf("apply schema v43 global knowledge category repair: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(43, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v43: %w", err)
	}
	var hasV44 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=44)`).Scan(&hasV44)
	if !hasV44 {
		if _, err := s.db.ExecContext(ctx, schemaV44); err != nil {
			return fmt.Errorf("apply schema v44: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(44, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v44: %w", err)
	}
	var hasV45 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=45)`).Scan(&hasV45)
	if !hasV45 {
		if _, err := s.db.ExecContext(ctx, schemaV45); err != nil {
			return fmt.Errorf("apply schema v45: %w", err)
		}
		if _, err := s.db.ExecContext(ctx, `ALTER TABLE knowledge_proposals ADD COLUMN review_mode TEXT NOT NULL DEFAULT 'manual' CHECK(review_mode IN ('manual','auto'))`); err != nil && !strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
			return fmt.Errorf("apply schema v45 proposal review mode: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(45, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v45: %w", err)
	}
	var hasV46 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=46)`).Scan(&hasV46)
	if !hasV46 {
		if _, err := s.db.ExecContext(ctx, schemaV46); err != nil {
			return fmt.Errorf("apply schema v46: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(46, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v46: %w", err)
	}
	var hasV47 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=47)`).Scan(&hasV47)
	if !hasV47 {
		if _, err := s.db.ExecContext(ctx, schemaV47); err != nil {
			return fmt.Errorf("apply schema v47: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(47, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v47: %w", err)
	}
	var hasV48 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=48)`).Scan(&hasV48)
	if !hasV48 {
		if _, err := s.db.ExecContext(ctx, schemaV48); err != nil && !strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
			return fmt.Errorf("apply schema v48: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(48, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v48: %w", err)
	}
	var hasV49 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=49)`).Scan(&hasV49)
	if !hasV49 {
		if _, err := s.db.ExecContext(ctx, schemaV49); err != nil && !strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
			return fmt.Errorf("apply schema v49: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS idx_backend_sessions_reuse_identity ON backend_sessions(task_id,agent_id,workspace_id,backend,model_id,env_group_revision,codex_account_id,identity_context,status,last_used_at)`); err != nil {
		return fmt.Errorf("apply schema v49 identity index: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(49, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v49: %w", err)
	}
	var hasV50 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=50)`).Scan(&hasV50)
	if !hasV50 {
		if _, err := s.db.ExecContext(ctx, schemaV50); err != nil && !strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
			return fmt.Errorf("apply schema v50: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(50, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v50: %w", err)
	}
	var hasV51 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=51)`).Scan(&hasV51)
	if !hasV51 {
		if _, err := s.db.ExecContext(ctx, schemaV51); err != nil && !strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
			return fmt.Errorf("apply schema v51: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS idx_channel_instances_retired ON channel_instances(retired_at,updated_at)`); err != nil {
		return fmt.Errorf("apply schema v51 retired index: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(51, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v51: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, schemaV52); err != nil {
		return fmt.Errorf("apply schema v52: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(52, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v52: %w", err)
	}
	var hasV53 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=53)`).Scan(&hasV53)
	if !hasV53 {
		for _, statement := range strings.Split(schemaV53, ";") {
			statement = strings.TrimSpace(statement)
			if statement == "" {
				continue
			}
			if _, err := s.db.ExecContext(ctx, statement); err != nil && !strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
				return fmt.Errorf("apply schema v53: %w", err)
			}
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(53, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v53: %w", err)
	}
	var hasV54 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=54)`).Scan(&hasV54)
	if !hasV54 {
		if _, err := s.db.ExecContext(ctx, schemaV54); err != nil && !strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
			return fmt.Errorf("apply schema v54: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(54, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v54: %w", err)
	}
	var hasV55 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=55)`).Scan(&hasV55)
	if !hasV55 {
		if _, err := s.db.ExecContext(ctx, schemaV55); err != nil && !strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
			return fmt.Errorf("apply schema v55: %w", err)
		}
	}
	// v55 used to recreate the one-route-per-Task index on every start. v194
	// drops it so a Task can hold several group routes; recreating it here
	// would undo that on the next restart.
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(55, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v55: %w", err)
	}
	var hasV56 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=56)`).Scan(&hasV56)
	if !hasV56 {
		if _, err := s.db.ExecContext(ctx, schemaV56); err != nil {
			return fmt.Errorf("apply schema v56: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(56, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v56: %w", err)
	}
	var hasV57 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=57)`).Scan(&hasV57)
	if !hasV57 {
		if _, err := s.db.ExecContext(ctx, schemaV57); err != nil {
			return fmt.Errorf("apply schema v57: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(57, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v57: %w", err)
	}
	var hasV58 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=58)`).Scan(&hasV58)
	if !hasV58 {
		if _, err := s.db.ExecContext(ctx, schemaV58); err != nil {
			return fmt.Errorf("apply schema v58: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(58, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v58: %w", err)
	}
	var hasV59 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=59)`).Scan(&hasV59)
	if !hasV59 {
		if _, err := s.db.ExecContext(ctx, schemaV59); err != nil {
			return fmt.Errorf("apply schema v59: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(59, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v59: %w", err)
	}
	var hasV60 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=60)`).Scan(&hasV60)
	if !hasV60 {
		if _, err := s.db.ExecContext(ctx, schemaV60); err != nil {
			return fmt.Errorf("apply schema v60: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(60, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v60: %w", err)
	}
	var hasV61 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=61)`).Scan(&hasV61)
	if !hasV61 {
		if _, err := s.db.ExecContext(ctx, schemaV61); err != nil {
			return fmt.Errorf("apply schema v61: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(61, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v61: %w", err)
	}
	var hasV62 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=62)`).Scan(&hasV62)
	if !hasV62 {
		if _, err := s.db.ExecContext(ctx, schemaV62); err != nil && !strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
			return fmt.Errorf("apply schema v62: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(62, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v62: %w", err)
	}
	var hasV63 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=63)`).Scan(&hasV63)
	if !hasV63 {
		if _, err := s.db.ExecContext(ctx, schemaV63); err != nil {
			return fmt.Errorf("apply schema v63: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(63, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v63: %w", err)
	}
	var hasV64 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=64)`).Scan(&hasV64)
	if !hasV64 {
		if _, err := s.db.ExecContext(ctx, schemaV64); err != nil && !strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
			return fmt.Errorf("apply schema v64: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(64, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v64: %w", err)
	}
	var hasV65 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=65)`).Scan(&hasV65)
	if !hasV65 {
		for _, statement := range strings.Split(schemaV65, ";") {
			statement = strings.TrimSpace(statement)
			if statement == "" {
				continue
			}
			if _, err := s.db.ExecContext(ctx, statement); err != nil && !strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
				return fmt.Errorf("apply schema v65: %w", err)
			}
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(65, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v65: %w", err)
	}
	var hasV66 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=66)`).Scan(&hasV66)
	if !hasV66 {
		if _, err := s.db.ExecContext(ctx, schemaV66); err != nil {
			return fmt.Errorf("apply schema v66: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(66, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v66: %w", err)
	}
	var hasV67 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=67)`).Scan(&hasV67)
	if !hasV67 {
		if _, err := s.db.ExecContext(ctx, schemaV67); err != nil {
			return fmt.Errorf("apply schema v67: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(67, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v67: %w", err)
	}
	var hasV68 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=68)`).Scan(&hasV68)
	if !hasV68 {
		if _, err := s.db.ExecContext(ctx, schemaV68); err != nil && !strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
			return fmt.Errorf("apply schema v68: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(68, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v68: %w", err)
	}
	var hasV69 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=69)`).Scan(&hasV69)
	if !hasV69 {
		if _, err := s.db.ExecContext(ctx, schemaV69); err != nil {
			return fmt.Errorf("apply schema v69: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(69, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v69: %w", err)
	}
	var hasV70 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=70)`).Scan(&hasV70)
	if !hasV70 {
		// Defaults to off: the accelerated tier is billed at a higher rate, so it
		// must be a deliberate choice rather than something an upgrade switches on.
		if _, err := s.db.ExecContext(ctx, `ALTER TABLE runtime_config_snapshots ADD COLUMN fast_mode INTEGER NOT NULL DEFAULT 0`); err != nil && !strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
			return fmt.Errorf("apply schema v70 fast mode: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(70, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v70: %w", err)
	}
	var hasV71 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=71)`).Scan(&hasV71)
	if !hasV71 {
		for _, statement := range []string{
			`ALTER TABLE providers ADD COLUMN deleted_at TEXT NOT NULL DEFAULT ''`,
			`CREATE INDEX IF NOT EXISTS idx_providers_visible ON providers(deleted_at,name)`,
		} {
			if _, err := s.db.ExecContext(ctx, statement); err != nil && !strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
				return fmt.Errorf("apply schema v71: %w", err)
			}
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(71, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v71: %w", err)
	}
	var hasV72 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=72)`).Scan(&hasV72)
	if !hasV72 {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("begin schema v72: %w", err)
		}
		defer tx.Rollback()
		for _, statement := range []string{
			`UPDATE sync_state
			 SET cursor='',last_pull_at='',last_error='',replay_required=1,
			     updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now')
			 WHERE EXISTS(
				SELECT 1 FROM sync_conflicts
				WHERE object_type='codex_account' AND status='open'
			 )`,
			`DELETE FROM sync_applied
			 WHERE object_type='codex_account'
			   AND (idempotency_key LIKE 'center:%' OR idempotency_key LIKE 'center-object:%')
			   AND EXISTS(
				SELECT 1 FROM sync_conflicts
				WHERE object_type='codex_account' AND status='open'
			   )`,
			`DELETE FROM sync_conflicts WHERE object_type='codex_account' AND status='open'`,
			`INSERT OR IGNORE INTO schema_migrations(version, applied_at)
			 VALUES(72, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`,
		} {
			if _, err := tx.ExecContext(ctx, statement); err != nil {
				return fmt.Errorf("apply schema v72: %w", err)
			}
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit schema v72: %w", err)
		}
	}
	var hasV73 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=73)`).Scan(&hasV73)
	if !hasV73 {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("begin schema v73: %w", err)
		}
		defer tx.Rollback()
		if _, err := tx.ExecContext(ctx, schemaV73); err != nil {
			return fmt.Errorf("apply schema v73: %w", err)
		}
		type legacyHardware struct {
			taskID, id, description, mode, serialDevice, networkHost, networkProtocol, sshAuth string
			position, networkPort, serialBaudrate                                              int
			username, credentialRef, access, createdAt, updatedAt                              string
			passwordConfigured                                                                 int
		}
		rows, err := tx.QueryContext(ctx, `
			SELECT task_id,id,position,description,mode,serial_device,serial_baudrate,
			       network_host,network_port,network_protocol,ssh_auth,username,
			       credential_ref,password_configured,access,created_at,updated_at
			FROM hardware_groups ORDER BY task_id,position,id`)
		if err != nil {
			return fmt.Errorf("load legacy hardware: %w", err)
		}
		var legacy []legacyHardware
		for rows.Next() {
			var item legacyHardware
			if err := rows.Scan(
				&item.taskID, &item.id, &item.position, &item.description, &item.mode, &item.serialDevice,
				&item.serialBaudrate, &item.networkHost, &item.networkPort, &item.networkProtocol,
				&item.sshAuth, &item.username, &item.credentialRef, &item.passwordConfigured,
				&item.access, &item.createdAt, &item.updatedAt,
			); err != nil {
				rows.Close()
				return fmt.Errorf("scan legacy hardware: %w", err)
			}
			legacy = append(legacy, item)
		}
		if err := rows.Close(); err != nil {
			return fmt.Errorf("close legacy hardware: %w", err)
		}
		for _, item := range legacy {
			resourceID := domain.NewID("hardware_resource")
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO hardware_resources(
					id,description,mode,serial_device,serial_baudrate,network_host,network_port,
					network_protocol,ssh_auth,username,credential_ref,password_configured,access,
					created_at,updated_at
				) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
				resourceID, item.description, item.mode, item.serialDevice, item.serialBaudrate,
				item.networkHost, item.networkPort, item.networkProtocol, item.sshAuth,
				item.username, item.credentialRef, item.passwordConfigured, item.access,
				item.createdAt, item.updatedAt,
			); err != nil {
				return fmt.Errorf("migrate hardware resource: %w", err)
			}
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO task_hardware_bindings(
					task_id,id,resource_id,position,access,created_at,updated_at
				) VALUES(?,?,?,?,?,?,?)`,
				item.taskID, item.id, resourceID, item.position, item.access, item.createdAt, item.updatedAt,
			); err != nil {
				return fmt.Errorf("migrate hardware binding: %w", err)
			}
		}
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at)
			VALUES(73, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
			return fmt.Errorf("record schema v73: %w", err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit schema v73: %w", err)
		}
	}
	var hasV74 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=74)`).Scan(&hasV74)
	if !hasV74 {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("begin schema v74: %w", err)
		}
		defer tx.Rollback()
		var bindingsBeforeMigration int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM task_hardware_bindings`).Scan(&bindingsBeforeMigration); err != nil {
			return fmt.Errorf("count hardware bindings before v74: %w", err)
		}
		type dualResource struct {
			id, description, serialDevice, networkHost, networkProtocol, sshAuth string
			serialBaudrate, networkPort                                          int
			username, credentialRef, access, createdAt, updatedAt                string
			passwordConfigured                                                   int
		}
		rows, err := tx.QueryContext(ctx, `
			SELECT id,description,serial_device,serial_baudrate,network_host,network_port,
			       network_protocol,ssh_auth,username,credential_ref,password_configured,
			       access,created_at,updated_at
			FROM hardware_resources WHERE mode='both' ORDER BY id`)
		if err != nil {
			return fmt.Errorf("load dual-transport resources: %w", err)
		}
		var dual []dualResource
		for rows.Next() {
			var item dualResource
			if err := rows.Scan(
				&item.id, &item.description, &item.serialDevice, &item.serialBaudrate,
				&item.networkHost, &item.networkPort, &item.networkProtocol, &item.sshAuth,
				&item.username, &item.credentialRef, &item.passwordConfigured,
				&item.access, &item.createdAt, &item.updatedAt,
			); err != nil {
				rows.Close()
				return fmt.Errorf("scan dual-transport resource: %w", err)
			}
			dual = append(dual, item)
		}
		if err := rows.Close(); err != nil {
			return fmt.Errorf("close dual-transport resources: %w", err)
		}
		for _, item := range dual {
			hasSerial := strings.TrimSpace(item.serialDevice) != ""
			hasNetwork := strings.TrimSpace(item.networkHost) != ""
			switch {
			case hasSerial && hasNetwork:
				networkID := domain.NewID("hardware_resource")
				var originalBindingCount int
				if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM task_hardware_bindings WHERE resource_id=?`, item.id).Scan(&originalBindingCount); err != nil {
					return fmt.Errorf("count original hardware bindings: %w", err)
				}
				if _, err := tx.ExecContext(ctx, `
					INSERT INTO hardware_resources(
						id,description,mode,serial_device,serial_baudrate,network_host,network_port,
						network_protocol,ssh_auth,username,credential_ref,password_configured,access,
						created_at,updated_at
					) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
					networkID, item.description+" · 网络", "network", "", item.serialBaudrate,
					item.networkHost, item.networkPort, item.networkProtocol, item.sshAuth,
					item.username, item.credentialRef, item.passwordConfigured, item.access,
					item.createdAt, item.updatedAt,
				); err != nil {
					return fmt.Errorf("split network hardware resource: %w", err)
				}
				type originalBinding struct {
					taskID, id, createdAt, updatedAt string
					position                         int
				}
				bindingRows, err := tx.QueryContext(ctx, `
					SELECT task_id,id,position,created_at,updated_at
					FROM task_hardware_bindings WHERE resource_id=?`, item.id)
				if err != nil {
					return fmt.Errorf("load original hardware bindings: %w", err)
				}
				var originalBindings []originalBinding
				for bindingRows.Next() {
					var binding originalBinding
					if err := bindingRows.Scan(&binding.taskID, &binding.id, &binding.position, &binding.createdAt, &binding.updatedAt); err != nil {
						bindingRows.Close()
						return fmt.Errorf("scan original hardware binding: %w", err)
					}
					originalBindings = append(originalBindings, binding)
				}
				if err := bindingRows.Close(); err != nil {
					return fmt.Errorf("close original hardware bindings: %w", err)
				}
				for _, binding := range originalBindings {
					if _, err := tx.ExecContext(ctx, `
						INSERT INTO task_hardware_bindings(
							task_id,id,resource_id,position,access,created_at,updated_at
						) VALUES(?,?,?,?,?,?,?)`,
						binding.taskID, networkID, networkID, binding.position+1,
						item.access, binding.createdAt, binding.updatedAt,
					); err != nil {
						return fmt.Errorf("split network hardware binding: %w", err)
					}
				}
				var splitBindingCount int
				if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM task_hardware_bindings WHERE resource_id IN (?,?)`, item.id, networkID).Scan(&splitBindingCount); err != nil {
					return fmt.Errorf("count split hardware bindings: %w", err)
				}
				if splitBindingCount != originalBindingCount*2 {
					return fmt.Errorf("hardware resource split lost bindings: before=%d after=%d", originalBindingCount, splitBindingCount)
				}
				if _, err := tx.ExecContext(ctx, `
					UPDATE hardware_resources
					SET mode='serial',network_host='',network_port=23,
					    network_protocol='telnet',ssh_auth='auto',
					    description=CASE WHEN description='' THEN '串口' ELSE description || ' · 串口' END
					WHERE id=?`, item.id); err != nil {
					return fmt.Errorf("split serial hardware resource: %w", err)
				}
			case hasNetwork:
				if _, err := tx.ExecContext(ctx, `UPDATE hardware_resources SET mode='network' WHERE id=?`, item.id); err != nil {
					return fmt.Errorf("normalize network hardware resource: %w", err)
				}
			default:
				if _, err := tx.ExecContext(ctx, `UPDATE hardware_resources SET mode='serial' WHERE id=?`, item.id); err != nil {
					return fmt.Errorf("normalize serial hardware resource: %w", err)
				}
			}
		}
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at)
			VALUES(74, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
			return fmt.Errorf("record schema v74: %w", err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit schema v74: %w", err)
		}
		var bindingsAfterMigration int
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM task_hardware_bindings`).Scan(&bindingsAfterMigration); err != nil {
			return fmt.Errorf("count hardware bindings after v74: %w", err)
		}
		if bindingsAfterMigration < bindingsBeforeMigration {
			return fmt.Errorf("hardware binding count regressed during v74: before=%d after=%d", bindingsBeforeMigration, bindingsAfterMigration)
		}
	}
	var hasV75 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=75)`).Scan(&hasV75)
	if !hasV75 {
		if _, err := s.db.ExecContext(ctx, `ALTER TABLE hardware_resources ADD COLUMN adb_pair_port INTEGER NOT NULL DEFAULT 0`); err != nil && !strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
			return fmt.Errorf("apply schema v75: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(75, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v75: %w", err)
	}
	var hasV76 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=76)`).Scan(&hasV76)
	if !hasV76 {
		if _, err := s.db.ExecContext(ctx, `ALTER TABLE hardware_resources ADD COLUMN adb_paired_at TEXT NOT NULL DEFAULT ''`); err != nil && !strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
			return fmt.Errorf("apply schema v76 paired state: %w", err)
		}
		if _, err := s.db.ExecContext(ctx, `UPDATE hardware_resources SET adb_pair_port=0 WHERE adb_pair_port<>0`); err != nil {
			return fmt.Errorf("clear legacy ADB pair ports: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(76, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v76: %w", err)
	}
	var hasV77 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=77)`).Scan(&hasV77)
	if !hasV77 {
		for _, statement := range []string{
			`CREATE TABLE IF NOT EXISTS collaboration_batches (
				id TEXT PRIMARY KEY,
				task_id TEXT NOT NULL,
				round_id TEXT NOT NULL,
				parent_turn_id TEXT NOT NULL,
				integration_instructions TEXT NOT NULL DEFAULT '',
				status TEXT NOT NULL DEFAULT 'pending',
				delivered_cursor INTEGER NOT NULL DEFAULT 0,
				created_at TEXT NOT NULL,
				updated_at TEXT NOT NULL,
				consumed_at TEXT NOT NULL DEFAULT ''
			)`,
			`CREATE TABLE IF NOT EXISTS collaboration_members (
				batch_id TEXT NOT NULL REFERENCES collaboration_batches(id) ON DELETE CASCADE,
				agent_id TEXT NOT NULL,
				required INTEGER NOT NULL DEFAULT 1,
				child_turn_id TEXT NOT NULL DEFAULT '',
				status TEXT NOT NULL DEFAULT 'queued',
				created_at TEXT NOT NULL,
				updated_at TEXT NOT NULL,
				PRIMARY KEY(batch_id,agent_id)
			)`,
			`CREATE UNIQUE INDEX IF NOT EXISTS idx_collaboration_members_child_turn
			 ON collaboration_members(child_turn_id) WHERE child_turn_id<>''`,
			`CREATE TABLE IF NOT EXISTS collaboration_events (
				sequence INTEGER PRIMARY KEY AUTOINCREMENT,
				id TEXT NOT NULL UNIQUE,
				batch_id TEXT NOT NULL REFERENCES collaboration_batches(id) ON DELETE CASCADE,
				child_turn_id TEXT NOT NULL,
				agent_id TEXT NOT NULL,
				status TEXT NOT NULL,
				content TEXT NOT NULL,
				created_at TEXT NOT NULL
			)`,
			`CREATE INDEX IF NOT EXISTS idx_collaboration_events_batch
			 ON collaboration_events(batch_id,sequence)`,
		} {
			if _, err := s.db.ExecContext(ctx, statement); err != nil {
				return fmt.Errorf("apply schema v77: %w", err)
			}
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(77, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v77: %w", err)
	}
	var hasV78 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=78)`).Scan(&hasV78)
	if !hasV78 {
		for _, statement := range []string{
			`DROP INDEX IF EXISTS idx_agent_inbox_routed_turn`,
			`CREATE UNIQUE INDEX idx_agent_inbox_routed_turn
			 ON agent_inbox(task_id,target_agent_id,source_turn_id,source_kind)
			 WHERE source_turn_id<>'' AND source_kind<>'collaboration_fallback'`,
		} {
			if _, err := s.db.ExecContext(ctx, statement); err != nil {
				return fmt.Errorf("apply schema v78: %w", err)
			}
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(78, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v78: %w", err)
	}
	var hasV79 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=79)`).Scan(&hasV79)
	if !hasV79 {
		for _, statement := range []string{
			`ALTER TABLE agent_inbox ADD COLUMN delivered_turn_id TEXT NOT NULL DEFAULT ''`,
			`ALTER TABLE agent_inbox ADD COLUMN delivered_at TEXT NOT NULL DEFAULT ''`,
			`CREATE INDEX IF NOT EXISTS idx_agent_inbox_live_delivery
			 ON agent_inbox(delivered_turn_id,status) WHERE delivered_turn_id<>''`,
		} {
			if _, err := s.db.ExecContext(ctx, statement); err != nil &&
				!strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
				return fmt.Errorf("apply schema v79: %w", err)
			}
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(79, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v79: %w", err)
	}
	var hasV80 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=80)`).Scan(&hasV80)
	if !hasV80 {
		for _, statement := range []string{
			`CREATE TABLE IF NOT EXISTS task_goal_events (
				sequence INTEGER PRIMARY KEY AUTOINCREMENT,
				id TEXT NOT NULL UNIQUE,
				task_id TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
				round_id TEXT NOT NULL DEFAULT '',
				turn_id TEXT NOT NULL DEFAULT '',
				source_message_id TEXT NOT NULL DEFAULT '',
				goal_before TEXT NOT NULL DEFAULT '',
				goal_after TEXT NOT NULL,
				change_type TEXT NOT NULL CHECK(change_type IN ('set','revise','pause','resume','complete','reopen')),
				reason TEXT NOT NULL,
				created_at TEXT NOT NULL
			)`,
			`CREATE INDEX IF NOT EXISTS idx_task_goal_events_task_sequence
			 ON task_goal_events(task_id,sequence DESC)`,
			`INSERT OR IGNORE INTO task_goal_events(
				id,task_id,round_id,turn_id,source_message_id,goal_before,goal_after,change_type,reason,created_at
			)
			SELECT 'goal_migrated_' || id,id,'','','','',current_goal,'set','Migrated existing task goal',updated_at
			FROM tasks WHERE current_goal<>''`,
		} {
			if _, err := s.db.ExecContext(ctx, statement); err != nil {
				return fmt.Errorf("apply schema v80: %w", err)
			}
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(80, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v80: %w", err)
	}
	var hasV81 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=81)`).Scan(&hasV81)
	if !hasV81 {
		for _, statement := range []string{
			`ALTER TABLE agent_inbox ADD COLUMN steered_at TEXT NOT NULL DEFAULT ''`,
			`CREATE INDEX IF NOT EXISTS idx_agent_inbox_injected
			 ON agent_inbox(delivered_turn_id,status) WHERE delivered_turn_id<>''`,
		} {
			if _, err := s.db.ExecContext(ctx, statement); err != nil &&
				!strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
				return fmt.Errorf("apply schema v81: %w", err)
			}
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(81, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v81: %w", err)
	}
	var hasV82 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=82)`).Scan(&hasV82)
	if !hasV82 {
		if _, err := s.db.ExecContext(ctx, `ALTER TABLE channel_service_capabilities ADD COLUMN ttl_seconds INTEGER NOT NULL DEFAULT 1200`); err != nil &&
			!strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
			return fmt.Errorf("apply schema v82: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(82, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v82: %w", err)
	}
	var hasV83 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=83)`).Scan(&hasV83)
	if !hasV83 {
		for _, statement := range []string{
			`CREATE TABLE IF NOT EXISTS owner_assistants (
				id TEXT PRIMARY KEY,
				name TEXT NOT NULL,
				model_id TEXT NOT NULL DEFAULT '',
				created_at TEXT NOT NULL,
				updated_at TEXT NOT NULL
			)`,
			`CREATE TABLE IF NOT EXISTS assistant_messages (
				id TEXT PRIMARY KEY,
				assistant_id TEXT NOT NULL REFERENCES owner_assistants(id) ON DELETE CASCADE,
				role TEXT NOT NULL CHECK(role IN ('user','assistant')),
				content TEXT NOT NULL,
				created_at TEXT NOT NULL
			)`,
			`CREATE INDEX IF NOT EXISTS idx_assistant_messages_assistant
			 ON assistant_messages(assistant_id,created_at)`,
			`CREATE TABLE IF NOT EXISTS assistant_hint_dismissals (
				assistant_id TEXT NOT NULL,
				kind TEXT NOT NULL,
				target_id TEXT NOT NULL,
				dismissed_until TEXT NOT NULL,
				PRIMARY KEY(assistant_id,kind,target_id)
			)`,
		} {
			if _, err := s.db.ExecContext(ctx, statement); err != nil {
				return fmt.Errorf("apply schema v83: %w", err)
			}
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(83, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v83: %w", err)
	}
	var hasV84 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=84)`).Scan(&hasV84)
	if !hasV84 {
		if _, err := s.db.ExecContext(ctx, `ALTER TABLE owner_assistants ADD COLUMN character TEXT NOT NULL DEFAULT 'xiaoa'`); err != nil &&
			!strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
			return fmt.Errorf("apply schema v84: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(84, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v84: %w", err)
	}
	var hasV85 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=85)`).Scan(&hasV85)
	if !hasV85 {
		if _, err := s.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS pet_states (
			id TEXT PRIMARY KEY,
			mood TEXT NOT NULL DEFAULT 'neutral',
			action TEXT NOT NULL DEFAULT 'idle',
			zone TEXT NOT NULL DEFAULT 'dock',
			x REAL NOT NULL DEFAULT 0.82,
			y REAL NOT NULL DEFAULT 0.78,
			facing INTEGER NOT NULL DEFAULT 1,
			sleeping INTEGER NOT NULL DEFAULT 0,
			quiet INTEGER NOT NULL DEFAULT 0,
			version INTEGER NOT NULL DEFAULT 1,
			updated_at TEXT NOT NULL
		)`); err != nil {
			return fmt.Errorf("apply schema v85: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(85, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v85: %w", err)
	}
	var hasV86 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=86)`).Scan(&hasV86)
	if !hasV86 {
		for _, statement := range []string{
			`ALTER TABLE owner_assistants ADD COLUMN pet_enabled INTEGER NOT NULL DEFAULT 1`,
			`ALTER TABLE owner_assistants ADD COLUMN pet_brain_model_id TEXT NOT NULL DEFAULT ''`,
			`ALTER TABLE owner_assistants ADD COLUMN pet_actions TEXT NOT NULL DEFAULT 'walk,jump,happy,angry'`,
		} {
			if _, err := s.db.ExecContext(ctx, statement); err != nil &&
				!strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
				return fmt.Errorf("apply schema v86: %w", err)
			}
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(86, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v86: %w", err)
	}
	var hasV87 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=87)`).Scan(&hasV87)
	if !hasV87 {
		for _, statement := range []string{
			`ALTER TABLE owner_assistants ADD COLUMN pet_identity TEXT NOT NULL DEFAULT ''`,
			`ALTER TABLE owner_assistants ADD COLUMN pet_principles TEXT NOT NULL DEFAULT ''`,
			`CREATE TABLE IF NOT EXISTS pet_events (
				id TEXT PRIMARY KEY,
				at TEXT NOT NULL,
				device_id TEXT NOT NULL DEFAULT '',
				actor TEXT NOT NULL DEFAULT 'model',
				kind TEXT NOT NULL DEFAULT '',
				page TEXT NOT NULL DEFAULT '',
				detail TEXT NOT NULL DEFAULT '',
				status TEXT NOT NULL DEFAULT ''
			)`,
			`CREATE INDEX IF NOT EXISTS idx_pet_events_at ON pet_events(at)`,
		} {
			if _, err := s.db.ExecContext(ctx, statement); err != nil &&
				!strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
				return fmt.Errorf("apply schema v87: %w", err)
			}
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(87, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v87: %w", err)
	}
	var hasV88 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=88)`).Scan(&hasV88)
	if !hasV88 {
		for _, statement := range []string{
			`ALTER TABLE owner_assistants ADD COLUMN pet_idle_minutes INTEGER NOT NULL DEFAULT 5`,
			`ALTER TABLE owner_assistants ADD COLUMN pet_quiet_start INTEGER NOT NULL DEFAULT 23`,
			`ALTER TABLE owner_assistants ADD COLUMN pet_quiet_end INTEGER NOT NULL DEFAULT 8`,
			`ALTER TABLE owner_assistants ADD COLUMN pet_hourly_limit INTEGER NOT NULL DEFAULT 6`,
		} {
			if _, err := s.db.ExecContext(ctx, statement); err != nil &&
				!strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
				return fmt.Errorf("apply schema v88: %w", err)
			}
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(88, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v88: %w", err)
	}
	var hasV89 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=89)`).Scan(&hasV89)
	if !hasV89 {
		if _, err := s.db.ExecContext(ctx, `ALTER TABLE owner_assistants ADD COLUMN pet_task_id TEXT NOT NULL DEFAULT ''`); err != nil &&
			!strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
			return fmt.Errorf("apply schema v89: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(89, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v89: %w", err)
	}
	var hasV90 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=90)`).Scan(&hasV90)
	if !hasV90 {
		for _, statement := range []string{
			`CREATE TABLE IF NOT EXISTS mcp_servers(id TEXT PRIMARY KEY,name TEXT NOT NULL,description TEXT NOT NULL DEFAULT '',transport TEXT NOT NULL DEFAULT 'http',url TEXT NOT NULL DEFAULT '',headers_json TEXT NOT NULL DEFAULT '{}',enabled INTEGER NOT NULL DEFAULT 1,builtin INTEGER NOT NULL DEFAULT 0,created_at TEXT NOT NULL,updated_at TEXT NOT NULL)`,
			`ALTER TABLE tasks ADD COLUMN mcp_server_ids_json TEXT NOT NULL DEFAULT '[]'`,
		} {
			if _, err := s.db.ExecContext(ctx, statement); err != nil &&
				!strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
				return fmt.Errorf("apply schema v90: %w", err)
			}
		}
		now := timeString(time.Now().UTC())
		_, _ = s.db.ExecContext(ctx, `INSERT OR IGNORE INTO mcp_servers(id,name,description,transport,url,headers_json,enabled,builtin,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?)`,
			"mcp_pet", "宠物（内置）", "AHA2 内置宠物工具", "builtin", "", "{}", 1, 1, now, now)
		_, _ = s.db.ExecContext(ctx, `UPDATE tasks SET mcp_server_ids_json='["mcp_pet"]' WHERE id='task_pet'`)
		_, _ = s.db.ExecContext(ctx, `UPDATE mcp_servers SET health='ok' WHERE id='mcp_pet'`)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(90, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v90: %w", err)
	}
	var hasV91 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=91)`).Scan(&hasV91)
	if !hasV91 {
		if _, err := s.db.ExecContext(ctx, `ALTER TABLE mcp_servers ADD COLUMN tools_json TEXT NOT NULL DEFAULT '[]'`); err != nil &&
			!strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
			return fmt.Errorf("apply schema v91: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(91, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v91: %w", err)
	}
	var hasV92 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=92)`).Scan(&hasV92)
	if !hasV92 {
		for _, statement := range []string{
			`ALTER TABLE mcp_servers ADD COLUMN health TEXT NOT NULL DEFAULT 'unknown'`,
			`ALTER TABLE mcp_servers ADD COLUMN last_error TEXT NOT NULL DEFAULT ''`,
			`ALTER TABLE mcp_servers ADD COLUMN last_checked_at TEXT NOT NULL DEFAULT ''`,
		} {
			if _, err := s.db.ExecContext(ctx, statement); err != nil && !strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
				return fmt.Errorf("apply schema v92: %w", err)
			}
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(92, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v92: %w", err)
	}
	var hasV93 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=93)`).Scan(&hasV93)
	if !hasV93 {
		for _, statement := range []string{
			`ALTER TABLE mcp_servers ADD COLUMN command TEXT NOT NULL DEFAULT ''`,
			`ALTER TABLE mcp_servers ADD COLUMN args_json TEXT NOT NULL DEFAULT '[]'`,
			`ALTER TABLE mcp_servers ADD COLUMN env_json TEXT NOT NULL DEFAULT '{}'`,
		} {
			if _, err := s.db.ExecContext(ctx, statement); err != nil && !strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
				return fmt.Errorf("apply schema v93: %w", err)
			}
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(93, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v93: %w", err)
	}
	var hasV94 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=94)`).Scan(&hasV94)
	if !hasV94 {
		if _, err := s.db.ExecContext(ctx, `ALTER TABLE mcp_servers ADD COLUMN disabled_tools_json TEXT NOT NULL DEFAULT '[]'`); err != nil && !strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
			return fmt.Errorf("apply schema v94: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(94, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v94: %w", err)
	}
	var hasV95 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=95)`).Scan(&hasV95)
	if !hasV95 {
		if _, err := s.db.ExecContext(ctx, `ALTER TABLE owner_assistants ADD COLUMN pet_quiet_enabled INTEGER NOT NULL DEFAULT 1`); err != nil && !strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
			return fmt.Errorf("apply schema v95: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(95, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v95: %w", err)
	}
	var hasV96 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=96)`).Scan(&hasV96)
	if !hasV96 {
		if _, err := s.db.ExecContext(ctx, `ALTER TABLE models ADD COLUMN auto_compact_window INTEGER NOT NULL DEFAULT 0`); err != nil && !strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
			return fmt.Errorf("apply schema v96: %w", err)
		}
		// Existing models had no compaction setting; seed the same 80%-with-
		// output-headroom default that new models receive. The CLI still treats
		// this as an upper bound and caps it to the model's own window.
		if _, err := s.db.ExecContext(ctx, `
			UPDATE models SET auto_compact_window = CASE
				WHEN context_window <= 0 THEN 0
				WHEN max_output_tokens > 0
					AND context_window - max_output_tokens - 16000 > 0
					AND context_window - max_output_tokens - 16000 < context_window * 80 / 100
				THEN context_window - max_output_tokens - 16000
				ELSE context_window * 80 / 100
			END
			WHERE auto_compact_window = 0`); err != nil {
			return fmt.Errorf("seed auto compact window: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(96, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v96: %w", err)
	}
	var hasV97 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=97)`).Scan(&hasV97)
	if !hasV97 {
		// Some catalogs report the context window as the output budget. That
		// leaves no room for the completion and inflates the model metadata;
		// clamp those rows to the standard 128K default and recompute the
		// auto-compact window from the corrected budget.
		if _, err := s.db.ExecContext(ctx, `
			UPDATE models SET
				max_output_tokens = MIN(128000, context_window),
				auto_compact_window = CASE
					WHEN context_window - MIN(128000, context_window) - 16000 > 0
						AND context_window - MIN(128000, context_window) - 16000 < context_window * 80 / 100
					THEN context_window - MIN(128000, context_window) - 16000
					ELSE context_window * 80 / 100
				END
			WHERE context_window > 0 AND max_output_tokens >= context_window`); err != nil {
			return fmt.Errorf("apply schema v97: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(97, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v97: %w", err)
	}
	var hasV98 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=98)`).Scan(&hasV98)
	if !hasV98 {
		for _, statement := range []string{
			`ALTER TABLE owner_assistants ADD COLUMN pet_allow_view_tasks INTEGER NOT NULL DEFAULT 1`,
			`ALTER TABLE owner_assistants ADD COLUMN pet_allow_create_tasks INTEGER NOT NULL DEFAULT 0`,
			`ALTER TABLE owner_assistants ADD COLUMN pet_allow_create_workspaces INTEGER NOT NULL DEFAULT 0`,
			`ALTER TABLE owner_assistants ADD COLUMN pet_allow_message_tasks INTEGER NOT NULL DEFAULT 0`,
			`CREATE TABLE IF NOT EXISTS pet_approvals (
				id TEXT PRIMARY KEY,
				task_id TEXT NOT NULL DEFAULT 'task_pet',
				kind TEXT NOT NULL,
				title TEXT NOT NULL,
				summary TEXT NOT NULL,
				risk TEXT NOT NULL DEFAULT 'medium',
				payload_json TEXT NOT NULL DEFAULT '{}',
				status TEXT NOT NULL DEFAULT 'pending',
				resolution TEXT NOT NULL DEFAULT '',
				created_at TEXT NOT NULL,
				resolved_at TEXT NOT NULL DEFAULT ''
			)`,
			`CREATE INDEX IF NOT EXISTS idx_pet_approvals_status ON pet_approvals(status,created_at DESC)`,
		} {
			if _, err := s.db.ExecContext(ctx, statement); err != nil &&
				!strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
				return fmt.Errorf("apply schema v98: %w", err)
			}
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(98, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v98: %w", err)
	}
	var hasV99 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=99)`).Scan(&hasV99)
	if !hasV99 {
		if _, err := s.db.ExecContext(ctx, `ALTER TABLE owner_assistants ADD COLUMN pet_allow_manage_models INTEGER NOT NULL DEFAULT 0`); err != nil &&
			!strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
			return fmt.Errorf("apply schema v99: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(99, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v99: %w", err)
	}
	var hasV100 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=100)`).Scan(&hasV100)
	if !hasV100 {
		if _, err := s.db.ExecContext(ctx, `ALTER TABLE owner_assistants ADD COLUMN pet_allow_manage_knowledge INTEGER NOT NULL DEFAULT 0`); err != nil &&
			!strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
			return fmt.Errorf("apply schema v100: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(100, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v100: %w", err)
	}
	var hasV101 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=101)`).Scan(&hasV101)
	if !hasV101 {
		if _, err := s.db.ExecContext(ctx, `ALTER TABLE owner_assistants ADD COLUMN pet_allow_manage_channels INTEGER NOT NULL DEFAULT 0`); err != nil &&
			!strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
			return fmt.Errorf("apply schema v101: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(101, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v101: %w", err)
	}
	var hasV102 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=102)`).Scan(&hasV102)
	if !hasV102 {
		if _, err := s.db.ExecContext(ctx, `ALTER TABLE owner_assistants ADD COLUMN pet_allow_manage_system INTEGER NOT NULL DEFAULT 0`); err != nil &&
			!strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
			return fmt.Errorf("apply schema v102: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(102, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v102: %w", err)
	}
	var hasV103 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=103)`).Scan(&hasV103)
	if !hasV103 {
		for _, statement := range []string{
			`CREATE TABLE IF NOT EXISTS pet_task_watches(
				task_id TEXT PRIMARY KEY,
				reason TEXT NOT NULL DEFAULT '',
				created_at TEXT NOT NULL,
				updated_at TEXT NOT NULL,
				last_status TEXT NOT NULL DEFAULT '',
				last_turn_id TEXT NOT NULL DEFAULT '',
				last_notified_status TEXT NOT NULL DEFAULT '',
				last_notified_turn_id TEXT NOT NULL DEFAULT ''
			)`,
			`CREATE INDEX IF NOT EXISTS idx_pet_task_watches_updated ON pet_task_watches(updated_at DESC)`,
		} {
			if _, err := s.db.ExecContext(ctx, statement); err != nil {
				return fmt.Errorf("apply schema v103: %w", err)
			}
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(103, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v103: %w", err)
	}
	var hasV104 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=104)`).Scan(&hasV104)
	if !hasV104 {
		for _, statement := range []string{
			`CREATE TABLE IF NOT EXISTS general_settings(
				id INTEGER PRIMARY KEY,
				language TEXT NOT NULL DEFAULT 'auto',
				updated_at TEXT NOT NULL
			)`,
			`INSERT OR IGNORE INTO general_settings(id,language,updated_at)
			 VALUES(1,'auto',strftime('%Y-%m-%dT%H:%M:%fZ','now'))`,
		} {
			if _, err := s.db.ExecContext(ctx, statement); err != nil {
				return fmt.Errorf("apply schema v104: %w", err)
			}
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(104, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v104: %w", err)
	}
	var hasV105 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=105)`).Scan(&hasV105)
	if !hasV105 {
		for _, statement := range []string{
			`ALTER TABLE pet_approvals ADD COLUMN reason TEXT NOT NULL DEFAULT ''`,
			`ALTER TABLE pet_approvals ADD COLUMN decision_reason TEXT NOT NULL DEFAULT ''`,
			`ALTER TABLE knowledge_proposals ADD COLUMN reason TEXT NOT NULL DEFAULT ''`,
			`ALTER TABLE knowledge_proposals ADD COLUMN decision_reason TEXT NOT NULL DEFAULT ''`,
		} {
			if _, err := s.db.ExecContext(ctx, statement); err != nil &&
				!strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
				return fmt.Errorf("apply schema v105: %w", err)
			}
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(105, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v105: %w", err)
	}
	var hasV106 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=106)`).Scan(&hasV106)
	if !hasV106 {
		if _, err := s.db.ExecContext(ctx, `ALTER TABLE env_groups ADD COLUMN deleted_at TEXT NOT NULL DEFAULT ''`); err != nil &&
			!strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
			return fmt.Errorf("apply schema v106: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(106, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v106: %w", err)
	}
	// Pet data is device-local. Newer live databases may already be at v110,
	// so the local mirror cleanup starts at v111 rather than reusing v107.
	var hasV111 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=111)`).Scan(&hasV111)
	if !hasV111 {
		for _, statement := range []string{
			`DELETE FROM sync_remote_task_objects
			 WHERE project_id='project_pet'
			    OR task_id='task_pet'
			    OR object_id='task_pet'
			    OR json_extract(payload_json,'$.workspace_id') IN (
			         SELECT id FROM workspaces WHERE project_id='project_pet' AND read_only=1
			       )`,
			`DELETE FROM runtime_config_snapshots
			 WHERE workspace_id IN (SELECT id FROM workspaces WHERE project_id='project_pet' AND read_only=1)
			   AND NOT EXISTS(SELECT 1 FROM tasks WHERE tasks.runtime_config_snapshot_id=runtime_config_snapshots.id)
			   AND NOT EXISTS(SELECT 1 FROM task_agents WHERE task_agents.runtime_config_snapshot_id=runtime_config_snapshots.id)
			   AND NOT EXISTS(SELECT 1 FROM turns WHERE turns.runtime_config_snapshot_id=runtime_config_snapshots.id)`,
			`DELETE FROM workspaces
			 WHERE project_id='project_pet' AND read_only=1
			   AND NOT EXISTS(SELECT 1 FROM tasks WHERE tasks.workspace_id=workspaces.id)
			   AND NOT EXISTS(SELECT 1 FROM backend_sessions WHERE backend_sessions.workspace_id=workspaces.id)
			   AND NOT EXISTS(SELECT 1 FROM runtime_config_snapshots WHERE runtime_config_snapshots.workspace_id=workspaces.id)`,
		} {
			if _, err := s.db.ExecContext(ctx, statement); err != nil {
				return fmt.Errorf("apply schema v111: %w", err)
			}
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(111, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v111: %w", err)
	}
	var hasV112 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=112)`).Scan(&hasV112)
	if !hasV112 {
		if _, err := s.db.ExecContext(ctx, `ALTER TABLE pet_task_watches ADD COLUMN ignored_at TEXT NOT NULL DEFAULT ''`); err != nil &&
			!strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
			return fmt.Errorf("apply schema v112: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(112, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v112: %w", err)
	}
	var hasV113 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=113)`).Scan(&hasV113)
	if !hasV113 {
		for _, statement := range []string{
			`CREATE TABLE IF NOT EXISTS task_permission_requests(
				id TEXT PRIMARY KEY,
				task_id TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
				turn_id TEXT NOT NULL DEFAULT '',
				inbound_receipt_id TEXT NOT NULL DEFAULT '',
				channel_instance_id TEXT NOT NULL DEFAULT '',
				channel_conversation_id TEXT NOT NULL DEFAULT '',
				channel_action_id TEXT NOT NULL DEFAULT '',
				applicant_identity_link_id TEXT NOT NULL DEFAULT '',
				applicant_name TEXT NOT NULL DEFAULT '',
				applicant_is_bot INTEGER NOT NULL DEFAULT 0,
				action TEXT NOT NULL,
				scope TEXT NOT NULL DEFAULT '',
				reason TEXT NOT NULL DEFAULT '',
				risk TEXT NOT NULL DEFAULT '',
				status TEXT NOT NULL DEFAULT 'pending',
				decider_identity_link_id TEXT NOT NULL DEFAULT '',
				decider_name TEXT NOT NULL DEFAULT '',
				decision_reason TEXT NOT NULL DEFAULT '',
				created_at TEXT NOT NULL,
				updated_at TEXT NOT NULL,
				decided_at TEXT NOT NULL DEFAULT '',
				expires_at TEXT NOT NULL
			)`,
			`CREATE INDEX IF NOT EXISTS idx_task_permission_requests_task ON task_permission_requests(task_id, status, created_at DESC)`,
			`CREATE INDEX IF NOT EXISTS idx_task_permission_requests_pending ON task_permission_requests(status, expires_at)`,
		} {
			if _, err := s.db.ExecContext(ctx, statement); err != nil {
				return fmt.Errorf("apply schema v113: %w", err)
			}
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(113, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v113: %w", err)
	}
	var hasV114 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=114)`).Scan(&hasV114)
	if !hasV114 {
		if _, err := s.db.ExecContext(ctx, `ALTER TABLE skills ADD COLUMN auto_attach INTEGER NOT NULL DEFAULT 0`); err != nil &&
			!strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
			return fmt.Errorf("apply schema v114: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(114, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v114: %w", err)
	}
	var hasV115 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=115)`).Scan(&hasV115)
	if !hasV115 {
		// "confirmed" was a misleading name for provider acceptance: it never
		// meant the recipient's client displayed the message. Normalize old rows
		// so existing deliveries report the same certainty as new ones.
		if _, err := s.db.ExecContext(ctx, `UPDATE channel_delivery_outbox SET outcome_certainty='provider_accepted' WHERE state='delivered' AND outcome_certainty='confirmed'`); err != nil {
			return fmt.Errorf("apply schema v115: %w", err)
		}
		if _, err := s.db.ExecContext(ctx, `UPDATE channel_delivery_attempts SET outcome='provider_accepted' WHERE outcome='delivered'`); err != nil {
			return fmt.Errorf("apply schema v115: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(115, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v115: %w", err)
	}
	var hasV116 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=116)`).Scan(&hasV116)
	if !hasV116 {
		// Pet inspection summarizes pending/dead-letter rows per channel
		// instance and reads the most recent error code; this index keeps that
		// aggregate bounded instead of scanning the whole outbox.
		if _, err := s.db.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS idx_channel_delivery_health ON channel_delivery_outbox(instance_id,state,updated_at)`); err != nil {
			return fmt.Errorf("apply schema v116: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(116, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v116: %w", err)
	}
	var hasV117 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=117)`).Scan(&hasV117)
	if !hasV117 {
		// v116's (instance_id,state,updated_at) index could not satisfy the
		// health aggregate because the state IN predicate was not part of the
		// index. Partial indexes whose predicate matches the query let SQLite
		// SEARCH only in-flight/dead rows instead of scanning the whole outbox.
		for _, statement := range []string{
			`DROP INDEX IF EXISTS idx_channel_delivery_health`,
			`CREATE INDEX IF NOT EXISTS idx_channel_delivery_health
			 ON channel_delivery_outbox(instance_id,state,created_at)
			 WHERE state IN ('pending','leased','dead_letter')`,
			`CREATE INDEX IF NOT EXISTS idx_channel_delivery_health_error
			 ON channel_delivery_outbox(instance_id,state,updated_at)
			 WHERE state IN ('pending','leased','dead_letter')`,
		} {
			if _, err := s.db.ExecContext(ctx, statement); err != nil {
				return fmt.Errorf("apply schema v117: %w", err)
			}
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(117, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v117: %w", err)
	}
	var hasV118 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=118)`).Scan(&hasV118)
	if !hasV118 {
		// Health classification checks whether an attempts=0 pending row is
		// queued behind an earlier pending/leased row in the same conversation.
		// This partial index keeps that per-row EXISTS a SEARCH.
		if _, err := s.db.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS idx_channel_delivery_blocking
			ON channel_delivery_outbox(conversation_id,stream_sequence,replay_generation)
			WHERE state IN ('pending','leased')`); err != nil {
			return fmt.Errorf("apply schema v118: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(118, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v118: %w", err)
	}
	var hasV119 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=119)`).Scan(&hasV119)
	if !hasV119 {
		// Task mirrors are a tiny slice of this table (50 of ~133k rows on the
		// production database, the rest conversation items). Without a partial
		// index the list query scanned the whole table and sorted it in a
		// temporary B-tree (~160-200ms). Both indexes carry the exact ORDER BY
		// of RemoteTaskMirrors so SQLite can return rows in index order, and the
		// project variant turns the project filter into an index SEARCH instead
		// of a post-filter. TaskFacetCounts pins the order-by index with
		// INDEXED BY so its GROUP BY also reads only task rows.
		for _, statement := range []string{
			`CREATE INDEX IF NOT EXISTS idx_sync_remote_task_objects_task_updated
			 ON sync_remote_task_objects(updated_at DESC,owner_device_id DESC,task_id DESC)
			 WHERE object_type='task'`,
			`CREATE INDEX IF NOT EXISTS idx_sync_remote_task_objects_task_project_updated
			 ON sync_remote_task_objects(project_id,updated_at DESC,owner_device_id DESC,task_id DESC)
			 WHERE object_type='task'`,
		} {
			if _, err := s.db.ExecContext(ctx, statement); err != nil {
				return fmt.Errorf("apply schema v119: %w", err)
			}
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(119, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v119: %w", err)
	}
	if err := s.applyMailSchemaV120(ctx); err != nil {
		return err
	}
	if err := s.applyMailSchemaV121(ctx); err != nil {
		return err
	}
	if err := s.applyMailSchemaV122(ctx); err != nil {
		return err
	}
	if err := s.applyMailSchemaV123(ctx); err != nil {
		return err
	}
	var hasV124 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=124)`).Scan(&hasV124)
	if !hasV124 {
		// Manual hardware_io retention on the data management page. One row;
		// a missing row reads as the defaults.
		if _, err := s.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS data_retention_settings(
			id INTEGER PRIMARY KEY,
			hardware_io_retention_days INTEGER NOT NULL DEFAULT 30,
			hardware_io_max_delete_rows INTEGER NOT NULL DEFAULT 200000,
			updated_at TEXT NOT NULL
		)`); err != nil {
			return fmt.Errorf("apply schema v124: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(124, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v124: %w", err)
	}
	var hasV125 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=125)`).Scan(&hasV125)
	if !hasV125 {
		// Historical per-Task opt-in for live inbox input. Live inbox delivery is
		// now always enabled when the runner can stream stdin, so the column is
		// kept only so existing rows keep loading; the runtime ignores it.
		if _, err := s.db.ExecContext(ctx, `ALTER TABLE runtime_config_snapshots ADD COLUMN stream_input INTEGER NOT NULL DEFAULT 0`); err != nil && !strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
			return fmt.Errorf("apply schema v125 stream input: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(125, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v125: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS pet_code_reviews (
		review_task_id TEXT PRIMARY KEY REFERENCES tasks(id) ON DELETE CASCADE,
		source_task_id TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
		CHECK(review_task_id<>source_task_id)
	)`); err != nil {
		return fmt.Errorf("apply schema v126 code review links: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(126, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v126: %w", err)
	}
	if err := s.migrateTaskReviewDecision(ctx); err != nil {
		return err
	}
	var hasV128 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=128)`).Scan(&hasV128)
	if !hasV128 {
		// Profile sync needs the (id, created_at) identity of every conversation
		// item for exportable tasks on each run. created_at participates because
		// it is the version in the sync idempotency key. Without this covering
		// index SQLite reads the wide row pages just to recover id, which makes
		// an unchanged history indistinguishable from a changed one in cost.
		if _, err := s.db.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS idx_conversation_sync_meta ON conversation_items(task_id,id,created_at)`); err != nil {
			return fmt.Errorf("apply schema v128 conversation sync index: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(128, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v128: %w", err)
	}
	var hasV129 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=129)`).Scan(&hasV129)
	if !hasV129 {
		for _, statement := range []string{
			`ALTER TABLE messages ADD COLUMN source TEXT NOT NULL DEFAULT ''`,
			`ALTER TABLE messages ADD COLUMN client_request_id TEXT NOT NULL DEFAULT ''`,
			`CREATE UNIQUE INDEX IF NOT EXISTS idx_messages_client_request_id
			 ON messages(client_request_id) WHERE client_request_id<>''`,
		} {
			if _, err := s.db.ExecContext(ctx, statement); err != nil && !strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
				return fmt.Errorf("apply schema v129: %w", err)
			}
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(129, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v129: %w", err)
	}
	var hasV130 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=130)`).Scan(&hasV130)
	if !hasV130 {
		// Queued pet navigation from a background Turn. Timestamps are integer
		// milliseconds so expiry comparisons stay correct without depending on
		// variable-width RFC3339 strings.
		for _, statement := range []string{
			`CREATE TABLE IF NOT EXISTS pet_navigation_actions (
				id TEXT PRIMARY KEY,
				task_id TEXT NOT NULL,
				status TEXT NOT NULL,
				created_at_ms INTEGER NOT NULL,
				expires_at_ms INTEGER NOT NULL,
				consumed_at_ms INTEGER NOT NULL DEFAULT 0,
				consumed_by TEXT NOT NULL DEFAULT ''
			)`,
			`CREATE INDEX IF NOT EXISTS idx_pet_navigation_queued ON pet_navigation_actions(status,expires_at_ms)`,
		} {
			if _, err := s.db.ExecContext(ctx, statement); err != nil {
				return fmt.Errorf("apply schema v130: %w", err)
			}
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(130, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v130: %w", err)
	}
	var hasV131 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=131)`).Scan(&hasV131)
	if !hasV131 {
		// Agent API addresses are https:// or loopback http:// only. Two columns
		// carry the one-time migration outcome so an operator can see why a value
		// they had configured stopped being used, instead of discovering it when a
		// Turn's API calls fail.
		for _, statement := range []string{
			`ALTER TABLE agent_api_settings ADD COLUMN migration_note TEXT NOT NULL DEFAULT ''`,
			`ALTER TABLE workspaces ADD COLUMN agent_api_migration_note TEXT NOT NULL DEFAULT ''`,
		} {
			if _, err := s.db.ExecContext(ctx, statement); err != nil && !strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
				return fmt.Errorf("apply schema v131: %w", err)
			}
		}
		if err := s.migrateAgentAPISecurityConvergence(ctx); err != nil {
			return fmt.Errorf("apply schema v131 convergence: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(131, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v131: %w", err)
	}
	var hasV132 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=132)`).Scan(&hasV132)
	if !hasV132 {
		// A Task delete detaches the channel conversation it hosts instead of
		// deleting it, so the host reference must be nullable.
		if err := s.migrateChannelConversationNullableHost(ctx); err != nil {
			return fmt.Errorf("apply schema v132: %w", err)
		}
	}
	var hasV133 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=133)`).Scan(&hasV133)
	if !hasV133 {
		// Agent API over SSH stdio is opt-in. Existing workspaces keep the
		// reverse-tunnel-then-LAN behaviour until an operator turns it on.
		if _, err := s.db.ExecContext(ctx,
			`ALTER TABLE agent_api_settings ADD COLUMN stdio_proxy INTEGER NOT NULL DEFAULT 0`); err != nil &&
			!strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
			return fmt.Errorf("apply schema v133: %w", err)
		}
		if _, err := s.db.ExecContext(ctx,
			`INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(133, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
			return fmt.Errorf("record schema v133: %w", err)
		}
	}
	var hasV134 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=134)`).Scan(&hasV134)
	if !hasV134 {
		// The Task list totals tokens from Turns without loading prompt_snapshot
		// or result, but a plain SELECT still visits each Turn's row page and the
		// wide text shares that storage. This covering index matches
		// ListTurnTokenUsageForTasks (filter and ORDER BY first, then exactly the
		// projected columns) so the per-Task range walk reads only the index.
		if _, err := s.db.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS idx_turns_token_usage
			ON turns(task_id,sequence,id,backend_session_id,runtime_config_snapshot_id,usage_json)`); err != nil {
			return fmt.Errorf("apply schema v134 turn token usage index: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(134, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v134: %w", err)
	}
	var hasV135 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=135)`).Scan(&hasV135)
	if !hasV135 {
		// A batch delete request dedupes on a stable key so concurrent owner or
		// pet submissions collapse into one pending approval. The index is
		// partial: once the row leaves pending, a later request may create a new
		// approval (the models are usually gone by then, so validation rejects it).
		if _, err := s.db.ExecContext(ctx,
			`ALTER TABLE pet_approvals ADD COLUMN dedupe_key TEXT NOT NULL DEFAULT ''`); err != nil &&
			!strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
			return fmt.Errorf("apply schema v135: %w", err)
		}
		if _, err := s.db.ExecContext(ctx, `CREATE UNIQUE INDEX IF NOT EXISTS idx_pet_approvals_pending_dedupe
			ON pet_approvals(dedupe_key) WHERE status='pending' AND dedupe_key<>''`); err != nil {
			return fmt.Errorf("apply schema v135 dedupe index: %w", err)
		}
		if _, err := s.db.ExecContext(ctx,
			`INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(135, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
			return fmt.Errorf("record schema v135: %w", err)
		}
	}
	var hasV136 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=136)`).Scan(&hasV136)
	if !hasV136 {
		// Phase 3 keeps the file vault switch in its own table. The old
		// knowledge tables are intentionally untouched, and configured=0 means
		// "no Web decision yet" so startup env/flags still decide the default.
		if _, err := s.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS knowledge_vault_settings(
			id INTEGER PRIMARY KEY,
			enabled INTEGER NOT NULL DEFAULT 0 CHECK(enabled IN (0,1)),
			configured INTEGER NOT NULL DEFAULT 0 CHECK(configured IN (0,1)),
			updated_at TEXT NOT NULL
		)`); err != nil {
			return fmt.Errorf("apply schema v136 knowledge vault settings: %w", err)
		}
		if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO knowledge_vault_settings(id,enabled,configured,updated_at)
			VALUES(1,0,0,strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
			return fmt.Errorf("seed schema v136 knowledge vault settings: %w", err)
		}
		if _, err := s.db.ExecContext(ctx,
			`INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(136, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
			return fmt.Errorf("record schema v136: %w", err)
		}
	}
	var hasV137 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=137)`).Scan(&hasV137)
	if !hasV137 {
		// The single-switch model records how the vault was populated. The old
		// knowledge and skill data stays where it is; these columns only decide
		// whether the owner has explicitly verified a migration/import.
		for _, statement := range []string{
			`ALTER TABLE knowledge_vault_settings ADD COLUMN import_source TEXT NOT NULL DEFAULT ''`,
			`ALTER TABLE knowledge_vault_settings ADD COLUMN migration_verified_at TEXT NOT NULL DEFAULT ''`,
			`ALTER TABLE knowledge_vault_settings ADD COLUMN import_verified_at TEXT NOT NULL DEFAULT ''`,
			`ALTER TABLE knowledge_vault_settings ADD COLUMN last_backup_path TEXT NOT NULL DEFAULT ''`,
		} {
			if _, err := s.db.ExecContext(ctx, statement); err != nil &&
				!strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
				return fmt.Errorf("apply schema v137 knowledge vault import metadata: %w", err)
			}
		}
		if _, err := s.db.ExecContext(ctx,
			`INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(137, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
			return fmt.Errorf("record schema v137: %w", err)
		}
	}
	var hasV138 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=138)`).Scan(&hasV138)
	if !hasV138 {
		// Vault skills live in files, but their auto-attach choice is an owner
		// preference and must survive restarts. The row is keyed by the stable
		// vault skill key and never writes to the vault itself.
		if _, err := s.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS vault_skill_preferences(
			skill_id TEXT PRIMARY KEY,
			scope TEXT NOT NULL DEFAULT '' CHECK(scope IN ('','global','project','archive')),
			project_id TEXT NOT NULL DEFAULT '',
			auto_attach INTEGER NOT NULL DEFAULT 0 CHECK(auto_attach IN (0,1)),
			global_attach_confirmed_at TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL
		)`); err != nil {
			return fmt.Errorf("apply schema v138 vault skill preferences: %w", err)
		}
		if _, err := s.db.ExecContext(ctx,
			`INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(138, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
			return fmt.Errorf("record schema v138: %w", err)
		}
	}
	var hasV139 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=139)`).Scan(&hasV139)
	var hasTargetSource bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pragma_table_info('knowledge_proposals') WHERE name='target_source')`).Scan(&hasTargetSource)
	if !hasV139 || !hasTargetSource {
		// Vault-targeted proposals keep the review workflow but publish into the
		// file vault instead of knowledge_entries. Existing rows stay legacy.
		// The column check makes the migration reentrant when a test or an older
		// repair recreated the table while the version row survived.
		if !hasTargetSource {
			if _, err := s.db.ExecContext(ctx,
				`ALTER TABLE knowledge_proposals ADD COLUMN target_source TEXT NOT NULL DEFAULT 'legacy' CHECK(target_source IN ('legacy','vault'))`); err != nil &&
				!strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
				return fmt.Errorf("apply schema v139 knowledge proposal target source: %w", err)
			}
		}
		if _, err := s.db.ExecContext(ctx,
			`INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(139, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
			return fmt.Errorf("record schema v139: %w", err)
		}
	}
	var hasV140 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=140)`).Scan(&hasV140)
	var grantEntryReferences int
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_foreign_key_list('channel_knowledge_grants') WHERE "table"='knowledge_entries'`).Scan(&grantEntryReferences)
	if !hasV140 || grantEntryReferences > 0 {
		// Vault knowledge IDs are not rows in knowledge_entries. Drop that one
		// foreign key so a vault root can be granted without writing a shadow
		// legacy row; the policy/owner references stay enforced.
		if err := s.migrateChannelKnowledgeGrantVaultIDs(ctx); err != nil {
			return fmt.Errorf("apply schema v140 channel knowledge vault grants: %w", err)
		}
	}
	var hasV141 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=141)`).Scan(&hasV141)
	var policyEntryReferences int
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_foreign_key_list('channel_knowledge_policies') WHERE "table"='knowledge_entries'`).Scan(&policyEntryReferences)
	if !hasV141 || policyEntryReferences > 0 {
		// A vault-routed channel host project has no legacy knowledge root. The
		// policy's fixed index stays optional (empty) so an explicit vault-root
		// selection can create the policy without seeding legacy rows.
		if err := s.migrateChannelKnowledgePolicyVaultIndex(ctx); err != nil {
			return fmt.Errorf("apply schema v141 channel knowledge vault policy index: %w", err)
		}
	}
	var hasV142 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=142)`).Scan(&hasV142)
	var hasKnowledgeState bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pragma_table_info('projects') WHERE name='knowledge_state')`).Scan(&hasKnowledgeState)
	if !hasV142 || !hasKnowledgeState {
		if err := s.migrateKnowledgeModelA(ctx, hasKnowledgeState); err != nil {
			return fmt.Errorf("apply schema v142 knowledge model A: %w", err)
		}
	}
	var hasV144 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=144)`).Scan(&hasV144)
	if !hasV144 {
		// The owner-created dedicated channel library
		// project_2d75fd0e267704c87d20 was a normal folder project before model
		// A. It is an exact ID, not a prefix match: other projects that happen
		// to start with project_2d75 must keep their real type. The cutover
		// still owns this library's space creation and legacy export.
		if _, err := s.db.ExecContext(ctx, `UPDATE projects SET project_type='knowledge',updated_at=?
			WHERE id='project_2d75fd0e267704c87d20' AND project_type='folder'`, timeString(time.Now().UTC())); err != nil {
			return fmt.Errorf("apply schema v144 knowledge project classification: %w", err)
		}
		if _, err := s.db.ExecContext(ctx,
			`INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(144, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
			return fmt.Errorf("record schema v144: %w", err)
		}
	}
	var hasV145 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=145)`).Scan(&hasV145)
	// Manual conversation cleanup on the data management page keeps its
	// settings in the same single row as hardware_io retention. main used
	// v142-v144 for knowledge model A, so this migration is v145.
	conversationColumns := []struct {
		name       string
		definition string
	}{
		{"conversation_retention_days", "INTEGER NOT NULL DEFAULT 30"},
		{"conversation_purge_tool", "INTEGER NOT NULL DEFAULT 1"},
		{"conversation_purge_update", "INTEGER NOT NULL DEFAULT 0"},
	}
	needsV145 := !hasV145
	for _, column := range conversationColumns {
		if !s.tableHasColumn(ctx, "data_retention_settings", column.name) {
			needsV145 = true
		}
	}
	if needsV145 {
		for _, column := range conversationColumns {
			if s.tableHasColumn(ctx, "data_retention_settings", column.name) {
				continue
			}
			if _, err := s.db.ExecContext(ctx,
				`ALTER TABLE data_retention_settings ADD COLUMN `+column.name+` `+column.definition); err != nil &&
				!strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
				return fmt.Errorf("apply schema v145 conversation retention: %w", err)
			}
		}
		// Conversation cleanup filters by category and a second-precision
		// created_at prefix, so the expression index keeps the preview and the
		// batched DELETE off a full table scan.
		if _, err := s.db.ExecContext(ctx,
			`CREATE INDEX IF NOT EXISTS idx_conversation_items_cleanup ON conversation_items(category, substr(created_at,1,19))`); err != nil {
			return fmt.Errorf("apply schema v145 conversation cleanup index: %w", err)
		}
		if _, err := s.db.ExecContext(ctx,
			`INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(145, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
			return fmt.Errorf("record schema v145: %w", err)
		}
	}
	var hasV146 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=146)`).Scan(&hasV146)
	var hasGlobalBindings bool
	_ = s.db.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='knowledge_global_bindings')`).Scan(&hasGlobalBindings)
	if !hasV146 || !hasGlobalBindings {
		// Global has no projects row, so it cannot be expressed as a
		// knowledge_bindings.space_project_id without breaking that foreign key.
		// This companion table keeps the same consumer keys and lets an endpoint
		// row override the instance default, including an explicit "off".
		if _, err := s.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS knowledge_global_bindings(
			consumer_type TEXT NOT NULL CHECK(consumer_type IN ('channel_instance','channel_endpoint')),
			consumer_id TEXT NOT NULL,
			enabled INTEGER NOT NULL DEFAULT 0 CHECK(enabled IN (0,1)),
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			PRIMARY KEY(consumer_type,consumer_id)
		)`); err != nil {
			return fmt.Errorf("apply schema v146 knowledge global bindings: %w", err)
		}
		if _, err := s.db.ExecContext(ctx,
			`INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(146, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
			return fmt.Errorf("record schema v146: %w", err)
		}
	}
	var hasV147 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=147)`).Scan(&hasV147)
	if !hasV147 || !s.tableHasColumn(ctx, "knowledge_vault_settings", "auto_sync") {
		// Auto-sync defaults to on for both fresh installs and upgrades; the
		// owner switch is stored next to the knowledge source switch and read
		// by the background syncer.
		if _, err := s.db.ExecContext(ctx,
			`ALTER TABLE knowledge_vault_settings ADD COLUMN auto_sync INTEGER NOT NULL DEFAULT 1 CHECK(auto_sync IN (0,1))`); err != nil &&
			!strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
			return fmt.Errorf("apply schema v147 knowledge vault auto-sync: %w", err)
		}
		if _, err := s.db.ExecContext(ctx,
			`INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(147, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
			return fmt.Errorf("record schema v147: %w", err)
		}
	}

	var hasV148 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=148)`).Scan(&hasV148)
	var hasBrowserProfiles bool
	_ = s.db.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='browser_profiles')`).Scan(&hasBrowserProfiles)
	if !hasV148 || !hasBrowserProfiles {
		// Shared-browser POC. AHA stores only logical identifiers; the host owns
		// the real user-data directories. The partial unique index is the database
		// backstop for "one active session per profile" — the host's directory
		// lock and process state remain authoritative at runtime.
		if _, err := s.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS browser_profiles(
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			browser_kind TEXT NOT NULL CHECK(browser_kind IN ('edge','chrome','chromium')),
			host_id TEXT NOT NULL,
			state TEXT NOT NULL DEFAULT 'idle' CHECK(state IN ('idle','starting','ready','auth_required','busy','error')),
			last_used_at TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)`); err != nil {
			return fmt.Errorf("apply schema v148 browser profiles: %w", err)
		}
		if _, err := s.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS browser_sessions(
			id TEXT PRIMARY KEY,
			profile_id TEXT NOT NULL REFERENCES browser_profiles(id) ON DELETE CASCADE,
			host_id TEXT NOT NULL,
			host_session_id TEXT NOT NULL DEFAULT '',
			state TEXT NOT NULL CHECK(state IN ('starting','ready','auth_required','busy','closed','error')),
			error TEXT NOT NULL DEFAULT '',
			started_at TEXT NOT NULL,
			last_used_at TEXT NOT NULL DEFAULT '',
			closed_at TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)`); err != nil {
			return fmt.Errorf("apply schema v148 browser sessions: %w", err)
		}
		if _, err := s.db.ExecContext(ctx,
			`CREATE UNIQUE INDEX IF NOT EXISTS idx_browser_sessions_one_active
			 ON browser_sessions(profile_id) WHERE state <> 'closed'`); err != nil {
			return fmt.Errorf("apply schema v148 browser session uniqueness: %w", err)
		}
		if _, err := s.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS browser_task_grants(
			id TEXT PRIMARY KEY,
			task_id TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
			profile_id TEXT NOT NULL REFERENCES browser_profiles(id) ON DELETE CASCADE,
			session_id TEXT NOT NULL REFERENCES browser_sessions(id) ON DELETE CASCADE,
			capabilities_json TEXT NOT NULL DEFAULT '[]',
			expires_at TEXT NOT NULL,
			revoked_at TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)`); err != nil {
			return fmt.Errorf("apply schema v148 browser task grants: %w", err)
		}
		if _, err := s.db.ExecContext(ctx,
			`CREATE INDEX IF NOT EXISTS idx_browser_task_grants_task ON browser_task_grants(task_id,profile_id)`); err != nil {
			return fmt.Errorf("apply schema v148 browser grant index: %w", err)
		}
		if _, err := s.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS browser_tabs(
			id TEXT PRIMARY KEY,
			session_id TEXT NOT NULL REFERENCES browser_sessions(id) ON DELETE CASCADE,
			grant_id TEXT NOT NULL REFERENCES browser_task_grants(id) ON DELETE CASCADE,
			task_id TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
			host_tab_id TEXT NOT NULL DEFAULT '',
			url TEXT NOT NULL DEFAULT '',
			title TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)`); err != nil {
			return fmt.Errorf("apply schema v148 browser tabs: %w", err)
		}
		if _, err := s.db.ExecContext(ctx,
			`CREATE INDEX IF NOT EXISTS idx_browser_tabs_grant ON browser_tabs(grant_id)`); err != nil {
			return fmt.Errorf("apply schema v148 browser tab index: %w", err)
		}
		// Database-level backstop for the one-active-grant-per-Task/Profile
		// invariant. Older rows may already contain duplicates from the first
		// POC commit, so revoke all but the newest before creating the index.
		// Dedupe in Go: RFC3339Nano text is not lexically ordered (trailing zeros
		// are trimmed) and SQLite's date functions lose sub-millisecond precision.
		type grantRow struct {
			id, taskID, profileID, createdAt string
		}
		rows, err := s.db.QueryContext(ctx,
			`SELECT id,task_id,profile_id,created_at FROM browser_task_grants WHERE revoked_at=''`)
		if err != nil {
			return fmt.Errorf("apply schema v148 browser grant dedupe: %w", err)
		}
		groups := map[string][]grantRow{}
		for rows.Next() {
			var row grantRow
			if err := rows.Scan(&row.id, &row.taskID, &row.profileID, &row.createdAt); err != nil {
				rows.Close()
				return fmt.Errorf("apply schema v148 browser grant dedupe scan: %w", err)
			}
			key := row.taskID + "\x00" + row.profileID
			groups[key] = append(groups[key], row)
		}
		if err := rows.Close(); err != nil {
			return fmt.Errorf("apply schema v148 browser grant dedupe close: %w", err)
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("apply schema v148 browser grant dedupe rows: %w", err)
		}
		nowText := timeString(time.Now().UTC())
		for _, group := range groups {
			if len(group) < 2 {
				continue
			}
			keep := group[0]
			for _, candidate := range group[1:] {
				keepTime, candidateTime := parseTime(keep.createdAt), parseTime(candidate.createdAt)
				if candidateTime.After(keepTime) || (candidateTime.Equal(keepTime) && candidate.id > keep.id) {
					keep = candidate
				}
			}
			for _, obsolete := range group {
				if obsolete.id == keep.id {
					continue
				}
				if _, err := s.db.ExecContext(ctx,
					`UPDATE browser_task_grants SET revoked_at=?,updated_at=? WHERE id=? AND revoked_at=''`,
					nowText, nowText, obsolete.id); err != nil {
					return fmt.Errorf("apply schema v148 browser grant dedupe update: %w", err)
				}
			}
		}
		// Tabs of revoked/duplicate grants can no longer be authorized. The
		// migration cannot call the browser host, so it removes the AHA records;
		// the host may keep the visible page until the session is closed.
		if _, err := s.db.ExecContext(ctx,
			`DELETE FROM browser_tabs WHERE grant_id IN (SELECT id FROM browser_task_grants WHERE revoked_at<>'')`); err != nil {
			return fmt.Errorf("apply schema v148 browser tab cleanup: %w", err)
		}
		// The per-Task index is deliberately not created here: schema v151 replaces
		// it with the profile-exclusive lease index. v148's dedupe/cleanup still
		// runs for old data, then v151 installs the current index.
		if _, err := s.db.ExecContext(ctx,
			`INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(148, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
			return fmt.Errorf("record schema v148: %w", err)
		}
	}
	var hasV149 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=149)`).Scan(&hasV149)
	if !hasV149 || !s.tableHasColumn(ctx, "browser_tabs", "origin") {
		// Owner-bound pages must survive grant supersede/revoke: closing the
		// visible page the Owner is looking at would recreate the blank-panel
		// failure. Existing rows are AHA-opened tabs, hence the default.
		if _, err := s.db.ExecContext(ctx,
			`ALTER TABLE browser_tabs ADD COLUMN origin TEXT NOT NULL DEFAULT 'agent'
			 CHECK(origin IN ('agent','owner'))`); err != nil &&
			!strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
			return fmt.Errorf("apply schema v149 browser tab origin: %w", err)
		}
		if _, err := s.db.ExecContext(ctx,
			`INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(149, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
			return fmt.Errorf("record schema v149: %w", err)
		}
	}
	var hasV150 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=150)`).Scan(&hasV150)
	var hasBrowserTabHostUnique bool
	_ = s.db.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='index' AND name='idx_browser_tabs_session_host')`).
		Scan(&hasBrowserTabHostUnique)
	if !hasV150 || !hasBrowserTabHostUnique {
		// One host page belongs to at most one Task grant in a session. Before
		// adding the index, collapse duplicates left by the first POC: keep the
		// oldest row deterministically. The service also filters occupied pages,
		// but this index is the cross-process backstop.
		if _, err := s.db.ExecContext(ctx, `
			DELETE FROM browser_tabs
			WHERE host_tab_id <> '' AND rowid NOT IN (
				SELECT MIN(rowid) FROM browser_tabs
				WHERE host_tab_id <> ''
				GROUP BY session_id, host_tab_id
			)`); err != nil {
			return fmt.Errorf("apply schema v150 browser tab dedupe: %w", err)
		}
		if _, err := s.db.ExecContext(ctx, `
			CREATE UNIQUE INDEX IF NOT EXISTS idx_browser_tabs_session_host
			ON browser_tabs(session_id, host_tab_id) WHERE host_tab_id <> ''`); err != nil {
			return fmt.Errorf("apply schema v150 browser tab host uniqueness: %w", err)
		}
		if _, err := s.db.ExecContext(ctx,
			`INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(150, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
			return fmt.Errorf("record schema v150: %w", err)
		}
	}
	var hasV151 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=151)`).Scan(&hasV151)
	var hasBrowserProfileUnique bool
	_ = s.db.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='index' AND name='idx_browser_task_grants_profile_active')`).
		Scan(&hasBrowserProfileUnique)
	var hasBrowserPerTaskUnique bool
	_ = s.db.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='index' AND name='idx_browser_task_grants_one_active')`).
		Scan(&hasBrowserPerTaskUnique)
		// v203 permits sibling task windows. Never replay the old profile-wide
	// deduplication on those rows when repairing a missing index.
	if !hasV151 || ((!hasBrowserProfileUnique || hasBrowserPerTaskUnique) && !s.tableHasColumn(ctx, "browser_task_grants", "shared_window")) {
		// profile_exclusive: one active Task grant owns the whole visible
		// browser. An older database can have several active grants on the same
		// Profile (one per Task); keep the newest and revoke the rest before the
		// uniqueness index is created. parseTime is used because RFC3339Nano
		// strings are not lexically ordered.
		type grantRow struct {
			id, profileID, createdAt string
		}
		rows, err := s.db.QueryContext(ctx,
			`SELECT id,profile_id,created_at FROM browser_task_grants WHERE revoked_at=''`)
		if err != nil {
			return fmt.Errorf("apply schema v151 browser grant dedupe: %w", err)
		}
		groups := map[string][]grantRow{}
		for rows.Next() {
			var row grantRow
			if err := rows.Scan(&row.id, &row.profileID, &row.createdAt); err != nil {
				rows.Close()
				return fmt.Errorf("apply schema v151 browser grant dedupe scan: %w", err)
			}
			groups[row.profileID] = append(groups[row.profileID], row)
		}
		if err := rows.Close(); err != nil {
			return fmt.Errorf("apply schema v151 browser grant dedupe close: %w", err)
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("apply schema v151 browser grant dedupe rows: %w", err)
		}
		nowText := timeString(time.Now().UTC())
		for _, group := range groups {
			keep := group[0]
			for _, candidate := range group[1:] {
				keepTime, candidateTime := parseTime(keep.createdAt), parseTime(candidate.createdAt)
				if candidateTime.After(keepTime) || (candidateTime.Equal(keepTime) && candidate.id > keep.id) {
					keep = candidate
				}
			}
			for _, obsolete := range group {
				if obsolete.id == keep.id {
					continue
				}
				if _, err := s.db.ExecContext(ctx,
					`UPDATE browser_task_grants SET revoked_at=?,updated_at=? WHERE id=? AND revoked_at=''`,
					nowText, nowText, obsolete.id); err != nil {
					return fmt.Errorf("apply schema v151 browser grant dedupe update: %w", err)
				}
			}
		}
		// A Task also holds only one Profile lease. The Profile pass above may
		// have left several Profiles active for one Task; keep the newest.
		type taskGrantRow struct {
			id, taskID, createdAt string
		}
		taskRows, err := s.db.QueryContext(ctx,
			`SELECT id,task_id,created_at FROM browser_task_grants WHERE revoked_at=''`)
		if err != nil {
			return fmt.Errorf("apply schema v151 task grant dedupe: %w", err)
		}
		taskGroups := map[string][]taskGrantRow{}
		for taskRows.Next() {
			var row taskGrantRow
			if err := taskRows.Scan(&row.id, &row.taskID, &row.createdAt); err != nil {
				taskRows.Close()
				return fmt.Errorf("apply schema v151 task grant dedupe scan: %w", err)
			}
			taskGroups[row.taskID] = append(taskGroups[row.taskID], row)
		}
		if err := taskRows.Close(); err != nil {
			return fmt.Errorf("apply schema v151 task grant dedupe close: %w", err)
		}
		if err := taskRows.Err(); err != nil {
			return fmt.Errorf("apply schema v151 task grant dedupe rows: %w", err)
		}
		for _, group := range taskGroups {
			keep := group[0]
			for _, candidate := range group[1:] {
				keepTime, candidateTime := parseTime(keep.createdAt), parseTime(candidate.createdAt)
				if candidateTime.After(keepTime) || (candidateTime.Equal(keepTime) && candidate.id > keep.id) {
					keep = candidate
				}
			}
			for _, obsolete := range group {
				if obsolete.id == keep.id {
					continue
				}
				if _, err := s.db.ExecContext(ctx,
					`UPDATE browser_task_grants SET revoked_at=?,updated_at=? WHERE id=? AND revoked_at=''`,
					nowText, nowText, obsolete.id); err != nil {
					return fmt.Errorf("apply schema v151 task grant dedupe update: %w", err)
				}
			}
		}
		if _, err := s.db.ExecContext(ctx, `DROP INDEX IF EXISTS idx_browser_task_grants_one_active`); err != nil {
			return fmt.Errorf("apply schema v151 drop per-task grant index: %w", err)
		}
		if _, err := s.db.ExecContext(ctx, `
			CREATE UNIQUE INDEX IF NOT EXISTS idx_browser_task_grants_profile_active
			ON browser_task_grants(profile_id) WHERE revoked_at=''`); err != nil {
			return fmt.Errorf("apply schema v151 profile grant uniqueness: %w", err)
		}
		if _, err := s.db.ExecContext(ctx,
			`INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(151, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
			return fmt.Errorf("record schema v151: %w", err)
		}
	}
	var hasV152 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=152)`).Scan(&hasV152)
	if !hasV152 ||
		!s.tableHasColumn(ctx, "browser_task_grants", "hold_id") ||
		!s.tableHasColumn(ctx, "browser_task_grants", "hold_original_expires_at") ||
		!s.tableHasColumn(ctx, "browser_task_grants", "hold_expires_at") {
		for _, column := range []struct{ name, ddl string }{
			{"hold_id", `ALTER TABLE browser_task_grants ADD COLUMN hold_id TEXT NOT NULL DEFAULT ''`},
			{"hold_original_expires_at", `ALTER TABLE browser_task_grants ADD COLUMN hold_original_expires_at TEXT NOT NULL DEFAULT ''`},
			{"hold_expires_at", `ALTER TABLE browser_task_grants ADD COLUMN hold_expires_at TEXT NOT NULL DEFAULT ''`},
		} {
			if s.tableHasColumn(ctx, "browser_task_grants", column.name) {
				continue
			}
			if _, err := s.db.ExecContext(ctx, column.ddl); err != nil &&
				!strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
				return fmt.Errorf("apply schema v152 %s: %w", column.name, err)
			}
		}
		if _, err := s.db.ExecContext(ctx,
			`INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(152, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
			return fmt.Errorf("record schema v152: %w", err)
		}
	}
	var hasV153 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=153)`).Scan(&hasV153)
	if !hasV153 {
		// The work-state briefing joins review links by source Task. Without
		// this index SQLite scans the whole link table before the in-memory
		// newest-review selection can run.
		if _, err := s.db.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS idx_pet_code_reviews_source ON pet_code_reviews(source_task_id)`); err != nil {
			return fmt.Errorf("apply schema v153 code review source index: %w", err)
		}
		if _, err := s.db.ExecContext(ctx,
			`INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(153, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
			return fmt.Errorf("record schema v153: %w", err)
		}
	}
	// v154 turns Task Memory into the state card: a status paragraph, next
	// steps, standing constraints and open questions. The earlier array columns
	// (decisions, facts, ...) were written by Agents but shown to nobody and
	// never fed back into a prompt; they stay in the table, unread, so an older
	// binary can still open the database.
	memoryColumns := []struct{ name, ddl string }{
		{"status", `ALTER TABLE task_memory ADD COLUMN status TEXT NOT NULL DEFAULT ''`},
		{"status_turn_id", `ALTER TABLE task_memory ADD COLUMN status_turn_id TEXT NOT NULL DEFAULT ''`},
		{"status_updated_at", `ALTER TABLE task_memory ADD COLUMN status_updated_at TEXT NOT NULL DEFAULT ''`},
		{"next_steps_json", `ALTER TABLE task_memory ADD COLUMN next_steps_json TEXT NOT NULL DEFAULT '[]'`},
		{"constraints_json", `ALTER TABLE task_memory ADD COLUMN constraints_json TEXT NOT NULL DEFAULT '[]'`},
		{"open_questions_json", `ALTER TABLE task_memory ADD COLUMN open_questions_json TEXT NOT NULL DEFAULT '[]'`},
	}
	var hasV154 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=154)`).Scan(&hasV154)
	memoryColumnsReady := hasV154
	for _, column := range memoryColumns {
		if !s.tableHasColumn(ctx, "task_memory", column.name) {
			memoryColumnsReady = false
		}
	}
	if !memoryColumnsReady {
		for _, column := range memoryColumns {
			if s.tableHasColumn(ctx, "task_memory", column.name) {
				continue
			}
			if _, err := s.db.ExecContext(ctx, column.ddl); err != nil &&
				!strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
				return fmt.Errorf("apply schema v154 %s: %w", column.name, err)
			}
		}
		if _, err := s.db.ExecContext(ctx,
			`INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(154, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
			return fmt.Errorf("record schema v154: %w", err)
		}
	}
	// v155 gives the pet a daily free-time allowance, counted in Turns. Without
	// it every background wake is a work wake, so the pet's own interests never
	// get a Turn however idle the system is.
	freeColumns := []struct{ name, ddl string }{
		{"pet_free_daily_turns", `ALTER TABLE owner_assistants ADD COLUMN pet_free_daily_turns INTEGER NOT NULL DEFAULT 3`},
		{"pet_free_day", `ALTER TABLE owner_assistants ADD COLUMN pet_free_day TEXT NOT NULL DEFAULT ''`},
		{"pet_free_used", `ALTER TABLE owner_assistants ADD COLUMN pet_free_used INTEGER NOT NULL DEFAULT 0`},
	}
	var hasV155 bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=155)`).Scan(&hasV155)
	freeColumnsReady := hasV155
	for _, column := range freeColumns {
		if !s.tableHasColumn(ctx, "owner_assistants", column.name) {
			freeColumnsReady = false
		}
	}
	if !freeColumnsReady {
		for _, column := range freeColumns {
			if s.tableHasColumn(ctx, "owner_assistants", column.name) {
				continue
			}
			if _, err := s.db.ExecContext(ctx, column.ddl); err != nil &&
				!strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
				return fmt.Errorf("apply schema v155 %s: %w", column.name, err)
			}
		}
		if _, err := s.db.ExecContext(ctx,
			`INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(155, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
			return fmt.Errorf("record schema v155: %w", err)
		}
	}
	// v156 splits ADB into wireless debugging and USB direct. Additive only:
	// existing rows keep adb_connection='' which reads as wireless, so a phone
	// that is already paired keeps its host, port and pairing state.
	adbColumns := []struct{ name, ddl string }{
		{"adb_connection", `ALTER TABLE hardware_resources ADD COLUMN adb_connection TEXT NOT NULL DEFAULT ''`},
		{"adb_serial", `ALTER TABLE hardware_resources ADD COLUMN adb_serial TEXT NOT NULL DEFAULT ''`},
	}
	for _, column := range adbColumns {
		if s.tableHasColumn(ctx, "hardware_resources", column.name) {
			continue
		}
		if _, err := s.db.ExecContext(ctx, column.ddl); err != nil &&
			!strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
			return fmt.Errorf("apply schema v156 %s: %w", column.name, err)
		}
	}
	if _, err := s.db.ExecContext(ctx,
		`INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(156, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v156: %w", err)
	}
	if err := s.migrateProxyDefaultOff(ctx); err != nil {
		return err
	}
	if !s.tableHasColumn(ctx, "knowledge_vault_settings", "bootstrap_fingerprint") {
		if _, err := s.db.ExecContext(ctx, `ALTER TABLE knowledge_vault_settings ADD COLUMN bootstrap_fingerprint TEXT NOT NULL DEFAULT ''`); err != nil &&
			!strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
			return fmt.Errorf("apply schema v158 knowledge vault bootstrap: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx,
		`INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(158, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v158: %w", err)
	}
	if err := s.migrateOnboarding(ctx); err != nil {
		return fmt.Errorf("apply schema v159 onboarding: %w", err)
	}
	if err := s.migrateLegacyPetOptIn(ctx); err != nil {
		return fmt.Errorf("apply schema v160 pet opt-in: %w", err)
	}
	if !s.tableHasColumn(ctx, "security_settings", "workspace_terminal_lan") {
		if _, err := s.db.ExecContext(ctx, `ALTER TABLE security_settings ADD COLUMN workspace_terminal_lan INTEGER NOT NULL DEFAULT 0 CHECK(workspace_terminal_lan IN (0,1))`); err != nil &&
			!strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
			return fmt.Errorf("apply schema v161 workspace terminal LAN: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx,
		`INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(161, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v161: %w", err)
	}
	var hasV162 bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=162)`).Scan(&hasV162); err != nil {
		return fmt.Errorf("read schema v162 state: %w", err)
	}
	if !hasV162 {
		// Earlier builds superseded all pending cards in a conversation when a
		// new card was created. Restore only the card linked to a still-pending
		// permission request.
		if _, err := s.db.ExecContext(ctx, `
			UPDATE channel_pending_actions SET status='pending'
			WHERE operation='task_permission' AND status='superseded'
			  AND EXISTS (
				SELECT 1 FROM task_permission_requests r
				WHERE r.id=channel_pending_actions.target_id AND r.status='pending'
				  AND r.channel_instance_id=channel_pending_actions.instance_id
				  AND r.channel_conversation_id=channel_pending_actions.conversation_id
				  AND r.channel_action_id=channel_pending_actions.id
			  )`); err != nil {
			return fmt.Errorf("apply schema v162 permission cards: %w", err)
		}
		if _, err := s.db.ExecContext(ctx,
			`INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(162, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
			return fmt.Errorf("record schema v162: %w", err)
		}
	}
	if !s.tableHasColumn(ctx, "security_settings", "workspace_terminal_external_origin") {
		if _, err := s.db.ExecContext(ctx, `ALTER TABLE security_settings ADD COLUMN workspace_terminal_external_origin TEXT NOT NULL DEFAULT ''`); err != nil &&
			!strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
			return fmt.Errorf("apply schema v163 workspace terminal external origin: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx,
		`INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(163, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v163: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, schemaChannelTopics); err != nil {
		return fmt.Errorf("apply schema v164 channel group topics: %w", err)
	}
	if err := s.migrateFeishuGroups(ctx); err != nil {
		return fmt.Errorf("apply schema v165 Feishu groups: %w", err)
	}
	if err := s.migrateFeishuTopicWake(ctx); err != nil {
		return fmt.Errorf("apply schema v166 Feishu topic wake: %w", err)
	}
	if err := s.migrateTaskLines(ctx); err != nil {
		return fmt.Errorf("apply schema v167 task lines: %w", err)
	}
	if err := s.migratePetDelegateAnswers(ctx); err != nil {
		return fmt.Errorf("apply schema v168 pet delegate answers: %w", err)
	}
	if !s.tableHasColumn(ctx, "hardware_resources", "notes") {
		if _, err := s.db.ExecContext(ctx, `ALTER TABLE hardware_resources ADD COLUMN notes TEXT NOT NULL DEFAULT ''`); err != nil &&
			!strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
			return fmt.Errorf("apply schema v169 hardware resource notes: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx,
		`INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(169, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v169: %w", err)
	}
	if err := s.migratePetWakeMode(ctx); err != nil {
		return err
	}
	if err := s.migrateSystemRuntimeWorkspaces(ctx); err != nil {
		return fmt.Errorf("apply schema v171 system runtime workspaces: %w", err)
	}
	if err := s.migratePetWorkFingerprint(ctx); err != nil {
		return err
	}
	if err := s.migrateSyncHistoryChanges(ctx); err != nil {
		return err
	}
	if err := s.migrateBackendSessionUsage(ctx); err != nil {
		return fmt.Errorf("apply schema v174 backend session usage: %w", err)
	}
	if err := s.migrateAgyAccounts(ctx); err != nil {
		return fmt.Errorf("apply schema v175 agy accounts: %w", err)
	}
	if err := s.migrateAgyLocalUsage(ctx); err != nil {
		return fmt.Errorf("apply schema v176 local agy quota: %w", err)
	}
	if err := s.migrateRuntimeAccountMode(ctx); err != nil {
		return fmt.Errorf("apply schema v177 runtime account mode: %w", err)
	}
	if err := s.migratePetInsightsIndexes(ctx); err != nil {
		return fmt.Errorf("apply schema v178 pet insights indexes: %w", err)
	}
	if err := s.migrateVaultHelped(ctx); err != nil {
		return fmt.Errorf("apply schema v179 vault helped counts: %w", err)
	}
	if err := s.migrateClaudeAccounts(ctx); err != nil {
		return fmt.Errorf("apply schema v180 Claude accounts: %w", err)
	}
	if err := s.migrateClaudeAccountUsage(ctx); err != nil {
		return fmt.Errorf("apply schema v181 Claude account usage: %w", err)
	}
	if err := s.migratePetCodeReviewSourceHead(ctx); err != nil {
		return fmt.Errorf("apply schema v182 code review source HEAD: %w", err)
	}
	if err := s.migrateInboxLookupIndexes(ctx); err != nil {
		return fmt.Errorf("apply schema v183 inbox lookup indexes: %w", err)
	}
	if err := s.migratePetClaudeAccount(ctx); err != nil {
		return fmt.Errorf("apply schema v184 pet Claude account: %w", err)
	}
	if err := s.migrateLiveCollaborationResults(ctx); err != nil {
		return fmt.Errorf("apply schema v185 live collaboration results: %w", err)
	}
	if err := s.migratePetFallbackModels(ctx); err != nil {
		return fmt.Errorf("apply schema v186 pet fallback models: %w", err)
	}
	if err := s.migrateRuntimeSnapshotFallback(ctx); err != nil {
		return fmt.Errorf("apply schema v187 runtime snapshot fallback marker: %w", err)
	}
	if err := s.migratePetAgyAccount(ctx); err != nil {
		return fmt.Errorf("apply schema v188 pet Antigravity account: %w", err)
	}
	if err := s.migrateAgyAccountSoftDelete(ctx); err != nil {
		return fmt.Errorf("apply schema v189 agy account soft delete: %w", err)
	}
	if err := s.migratePetWorkbenchIndexes(ctx); err != nil {
		return fmt.Errorf("apply schema v190 pet workbench indexes: %w", err)
	}
	if err := s.migrateGeneralSettingsScales(ctx); err != nil {
		return fmt.Errorf("apply schema v191 general settings scales: %w", err)
	}
	if err := s.migrateRemoteStreamPlaceholders(ctx); err != nil {
		return fmt.Errorf("apply schema v192 remote stream placeholders: %w", err)
	}
	if err := s.migrateTurnCloseoutIndexes(ctx); err != nil {
		return fmt.Errorf("apply schema v193 turn closeout indexes: %w", err)
	}
	if err := s.migrateMultiGroupTaskRoutes(ctx); err != nil {
		return fmt.Errorf("apply schema v194 multi-group task routes: %w", err)
	}
	if err := s.migrateOnboardingCreates(ctx); err != nil {
		return fmt.Errorf("apply schema v195 onboarding creates: %w", err)
	}
	// Each version checks its own marker, so a database that already has
	// v197 (Feishu webhooks, released first) still gets v196, and one that
	// ran a v196 candidate still gets v197.
	if err := s.migratePetWorkItems(ctx); err != nil {
		return fmt.Errorf("apply schema v196 pet work items: %w", err)
	}
	if err := s.migrateFeishuWebhooks(ctx); err != nil {
		return fmt.Errorf("apply schema v197 Feishu group webhooks: %w", err)
	}
	if err := s.migratePetWorkEvents(ctx); err != nil {
		return fmt.Errorf("apply schema v198 watched task events: %w", err)
	}
	if err := s.migratePendingRoundStatus(ctx); err != nil {
		return fmt.Errorf("apply schema v199 pending round status: %w", err)
	}
	if err := s.migrateInterruptedPreparation(ctx); err != nil {
		return fmt.Errorf("apply schema v200 interrupted first preparation: %w", err)
	}
	if err := s.migrateFailedPreparation(ctx); err != nil {
		return fmt.Errorf("apply schema v201 failed first preparation: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS pending_turn_replies (
			turn_id TEXT PRIMARY KEY NOT NULL REFERENCES turns(id) ON DELETE CASCADE,
			category TEXT NOT NULL CHECK(category IN ('chat','update')),
			web_only INTEGER NOT NULL CHECK(web_only IN (0,1))
		);
		INSERT OR IGNORE INTO schema_migrations(version,applied_at)
		VALUES(202,strftime('%Y-%m-%dT%H:%M:%fZ','now'));`); err != nil {
		return fmt.Errorf("apply schema v202 pending turn replies: %w", err)
	}
	if err := s.migrateBrowserWindows(ctx); err != nil {
		return fmt.Errorf("apply schema v203 browser task windows: %w", err)
	}
	if err := s.migrateChannelProjections(ctx); err != nil {
		return fmt.Errorf("apply schema v204 pending channel projections: %w", err)
	}
	if err := s.migrateModelCooldowns(ctx); err != nil {
		return fmt.Errorf("apply schema v205 model cooldowns: %w", err)
	}
	if err := s.migrateChannelGroupAccess(ctx); err != nil {
		return fmt.Errorf("apply schema v206 channel group access: %w", err)
	}
	if err := s.migrateTurnHistoryIndexes(ctx); err != nil {
		return fmt.Errorf("apply schema v207 turn history indexes: %w", err)
	}
	if err := s.migrateBrowserTaskAutoOpen(ctx); err != nil {
		return fmt.Errorf("apply schema v208 browser task auto open: %w", err)
	}
	if err := s.migrateAgySessionUsage(ctx); err != nil {
		return fmt.Errorf("apply schema v209 agy session usage: %w", err)
	}
	if err := s.migrateMemoryWrites(ctx); err != nil {
		return fmt.Errorf("apply schema v210 task memory writes: %w", err)
	}
	if err := s.migrateFeishuWebhookWake(ctx); err != nil {
		return fmt.Errorf("apply schema v211 Feishu webhook wake: %w", err)
	}
	if err := s.migrateFeishuWakeProof(ctx); err != nil {
		return fmt.Errorf("apply schema v212 Feishu wake identity and binding: %w", err)
	}
	if err := s.migrateTaskEvents(ctx); err != nil {
		return fmt.Errorf("apply schema v213 task event lifetime and audited deletions: %w", err)
	}
	if err := s.migrateTaskDeleteJobs(ctx); err != nil {
		return fmt.Errorf("apply schema v214 task delete jobs and cascade indexes: %w", err)
	}
	if err := s.migrateTaskUsageVersions(ctx); err != nil {
		return fmt.Errorf("apply schema v215 task usage versions: %w", err)
	}
	if err := s.migrateNativeAccountSync(ctx); err != nil {
		return fmt.Errorf("apply schema v216 native account sync: %w", err)
	}
	if err := s.migrateAgyRecovery(ctx); err != nil {
		return fmt.Errorf("apply schema v217 AGY recovery: %w", err)
	}
	if err := s.migrateAgyUsageByAccount(ctx); err != nil {
		return fmt.Errorf("apply schema v218 AGY quota history: %w", err)
	}
	if err := s.migrateChannelReplyIndexes(ctx); err != nil {
		return fmt.Errorf("apply schema v219 channel reply indexes: %w", err)
	}
	if err := s.migrateFeishuOwnerWake(ctx); err != nil {
		return fmt.Errorf("apply schema v220 Feishu owner mention: %w", err)
	}
	return nil
}

// migrateRuntimeSnapshotFallback marks snapshots created by the auth/rate-limit
// failover path. Channel Tasks use the marker to return to the configured
// primary on the next owner message without overriding a manual model choice.
func (s *Store) migrateRuntimeSnapshotFallback(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var applied bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=187)`).Scan(&applied); err != nil || applied {
		return err
	}
	columns, err := tableColumnsTx(ctx, tx, "runtime_config_snapshots")
	if err != nil {
		return err
	}
	if !columns["fallback"] {
		if _, err := tx.ExecContext(ctx, `ALTER TABLE runtime_config_snapshots ADD COLUMN fallback INTEGER NOT NULL DEFAULT 0`); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations(version,applied_at) VALUES(187,strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) migrateLiveCollaborationResults(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var applied bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=185)`).Scan(&applied); err != nil || applied {
		return err
	}
	// Assignment reuse is gated under the write lock. Outcome uniqueness
	// remains a database invariant, shared by success and error routes.
	for _, statement := range []string{
		`ALTER TABLE collaboration_batches ADD COLUMN live_result_delivery INTEGER NOT NULL DEFAULT 0`,
		`DROP INDEX idx_agent_inbox_routed_turn`,
		`CREATE UNIQUE INDEX idx_agent_inbox_routed_turn
		 ON agent_inbox(task_id,target_agent_id,source_turn_id,source_kind)
		 WHERE source_turn_id<>'' AND source_kind NOT IN ('assignment','collaboration_fallback','agent_result','agent_error')`,
		`CREATE INDEX idx_agent_inbox_assignment_turn
		 ON agent_inbox(task_id,target_agent_id,source_turn_id,sequence)
		 WHERE source_kind='assignment'`,
		// Older indexes allowed success and error rows for the same child.
		// Prefer the route to Main from that child and the persisted terminal
		// status, then the earliest row as a stable tie-breaker.
		`WITH ranked_outcomes AS (
			SELECT inbox.sequence, ROW_NUMBER() OVER (
				PARTITION BY inbox.source_turn_id
				ORDER BY (inbox.target_agent_id='main' AND inbox.task_id=child.task_id
				          AND inbox.source_agent_id=child.agent_id) IS TRUE DESC,
				         CASE child.status
				           WHEN 'succeeded' THEN inbox.source_kind='agent_result'
				           WHEN 'failed' THEN inbox.source_kind='agent_error'
				           WHEN 'interrupted' THEN inbox.source_kind='agent_error'
				           WHEN 'blocked' THEN inbox.source_kind='agent_error'
				           ELSE 0
				         END DESC,
				         inbox.sequence
			) AS rank
			FROM agent_inbox inbox LEFT JOIN turns child ON child.id=inbox.source_turn_id
			WHERE inbox.source_turn_id<>'' AND inbox.source_kind IN ('agent_result','agent_error')
		)
		DELETE FROM agent_inbox WHERE sequence IN (SELECT sequence FROM ranked_outcomes WHERE rank>1)`,
		`CREATE UNIQUE INDEX idx_agent_inbox_outcome_turn
		 ON agent_inbox(source_turn_id)
		 WHERE source_turn_id<>'' AND source_kind IN ('agent_result','agent_error')`,
		`INSERT INTO schema_migrations(version,applied_at) VALUES(185,strftime('%Y-%m-%dT%H:%M:%fZ','now'))`,
	} {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) migrateRuntimeAccountMode(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var applied bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=177)`).Scan(&applied); err != nil || applied {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		ALTER TABLE runtime_config_snapshots ADD COLUMN account_mode TEXT NOT NULL DEFAULT ''
			CHECK(account_mode IN ('','workspace','managed'));
		UPDATE runtime_config_snapshots SET account_mode=CASE
			WHEN codex_account_id<>'' OR (env_group_id='env_agy_native' AND agy_account_id<>'') THEN 'managed'
			WHEN env_group_id IN ('env_claude_native','env_agy_native') THEN 'workspace'
			ELSE '' END;
		INSERT INTO schema_migrations(version, applied_at) VALUES(177, strftime('%Y-%m-%dT%H:%M:%fZ','now'));
	`); err != nil {
		return err
	}
	return tx.Commit()
}

// migrateLegacyPetOptIn runs even when v159 is already recorded. Older
// versions initialized pet_enabled to 1 before a Pet Task existed.
func (s *Store) migrateLegacyPetOptIn(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var applied bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=160)`).Scan(&applied); err != nil || applied {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE owner_assistants SET pet_enabled=0
		WHERE pet_enabled=1 AND NOT EXISTS(SELECT 1 FROM tasks WHERE id='task_pet')`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations(version, applied_at)
		VALUES(160,strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return err
	}
	return tx.Commit()
}

// proxyDefaultOffVersion is the append-only migration that makes direct
// connection the effective default. It deliberately only rewrites a row that
// provably still holds the schema v18 seed.
const proxyDefaultOffVersion = 157

const (
	legacyProxyAddress = "http://127.0.0.1:7897"
	legacyProxyNoProxy = "localhost,127.0.0.1,::1"
)

// proxySeedTimestampPattern is the exact milliseconds shape written by
// schema v18's SQLite strftime('%Y-%m-%dT%H:%M:%fZ','now'). Go settings writes
// use time.RFC3339Nano, which normally keeps more than three fractional
// digits. The shape alone is not a complete proof (Go trims trailing zeros),
// but it lets a same-instant Go write be preserved instead of being mistaken
// for the seed.
const proxySeedTimestampPattern = `^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{3}Z$`

var proxySeedTimestamp = regexp.MustCompile(proxySeedTimestampPattern)

// proxySeedCandidate captures every column of the row that was classified as
// the schema v18 seed. The conditional update re-checks all of them, so a
// concurrent settings save makes the update match zero rows instead of
// overwriting the newer choice.
type proxySeedCandidate struct {
	mode                       string
	httpProxy                  string
	httpsProxy                 string
	noProxy                    string
	managedProfileID           string
	managedNodeID              string
	managedRefreshIntervalMins int
	managedSubscriptionAt      string
	updatedAt                  string
}

// migrateProxyDefaultOff turns the historical external preset into an opt-in
// setting. Schema v18 inserted proxy_settings and recorded its applied_at in
// the same migration run. Every later write, including a save of values equal
// to the old default, goes through UpdateProxySettings and advances updated_at,
// normally with nanosecond precision. A row that still has the v18 seed shape
// and is not after v18's applied_at therefore looks like the untouched seed.
//
// The migration is conservative by design. A missing migration marker, an
// unreadable timestamp, a Go-format timestamp, a later timestamp, or values
// that differ from the seed all mean "cannot prove it was never configured",
// so the row is preserved. Because the version row is written even when the
// row is preserved, reopening the database never re-evaluates (and never
// overwrites) a later user choice.
func (s *Store) migrateProxyDefaultOff(ctx context.Context) error {
	var recorded int
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM schema_migrations WHERE version=?`, proxyDefaultOffVersion).Scan(&recorded); err != nil {
		return fmt.Errorf("read proxy default migration state: %w", err)
	}
	if recorded > 0 {
		return nil
	}
	candidate, isSeed, err := s.proxyDefaultOffCandidate(ctx)
	if err != nil {
		return err
	}
	if isSeed {
		// A zero-row conditional update means the row changed after the read;
		// the newer row (normally an explicit save) wins. The version is still
		// recorded below so a later open does not try again.
		if _, err := s.applyProxyDefaultOffCandidate(ctx, candidate); err != nil {
			return err
		}
	}
	if _, err := s.db.ExecContext(ctx,
		`INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(?, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`,
		proxyDefaultOffVersion,
	); err != nil {
		return fmt.Errorf("record schema v%d: %w", proxyDefaultOffVersion, err)
	}
	return nil
}

// proxyDefaultOffCandidate reads the proxy row and decides whether it still
// provably holds the schema v18 seed. The read is intentionally separate from
// the rewrite: the rewrite is conditioned on the values returned here, which
// is what makes a concurrent explicit save safe.
func (s *Store) proxyDefaultOffCandidate(ctx context.Context) (proxySeedCandidate, bool, error) {
	var candidate proxySeedCandidate
	err := s.db.QueryRowContext(ctx, `
		SELECT mode,http_proxy,https_proxy,no_proxy,managed_profile_id,managed_node_id,
		       managed_refresh_interval_minutes,managed_subscription_at,updated_at
		FROM proxy_settings WHERE id=1`).Scan(
		&candidate.mode, &candidate.httpProxy, &candidate.httpsProxy, &candidate.noProxy,
		&candidate.managedProfileID, &candidate.managedNodeID,
		&candidate.managedRefreshIntervalMins, &candidate.managedSubscriptionAt, &candidate.updatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return candidate, false, nil
	}
	if err != nil {
		return candidate, false, fmt.Errorf("read proxy settings for default migration: %w", err)
	}
	var appliedAt string
	err = s.db.QueryRowContext(ctx,
		`SELECT applied_at FROM schema_migrations WHERE version=18`).Scan(&appliedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return candidate, false, nil
	}
	if err != nil {
		return candidate, false, fmt.Errorf("read proxy seed migration time: %w", err)
	}
	if !proxyRowIsMigrationSeed(candidate, appliedAt) {
		return candidate, false, nil
	}
	return candidate, true, nil
}

// applyProxyDefaultOffCandidate flips the row to off only when it still equals
// the candidate that was classified as the seed. Including updated_at in the
// predicate is what makes an explicit save win the race: even a save that
// stores the same legacy addresses changes the timestamp, so the update matches
// zero rows. updated_at itself is not rewritten, so a retry after a failed
// version insert still sees the same seed state and stays idempotent.
func (s *Store) applyProxyDefaultOffCandidate(ctx context.Context, candidate proxySeedCandidate) (bool, error) {
	result, err := s.db.ExecContext(ctx, `
		UPDATE proxy_settings SET mode='off'
		WHERE id=1 AND mode=? AND http_proxy=? AND https_proxy=? AND no_proxy=?
		  AND managed_profile_id=? AND managed_node_id=?
		  AND managed_refresh_interval_minutes=? AND managed_subscription_at=?
		  AND updated_at=?`,
		candidate.mode, candidate.httpProxy, candidate.httpsProxy, candidate.noProxy,
		candidate.managedProfileID, candidate.managedNodeID, candidate.managedRefreshIntervalMins,
		candidate.managedSubscriptionAt, candidate.updatedAt,
	)
	if err != nil {
		return false, fmt.Errorf("default proxy to off: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("count default proxy rewrite: %w", err)
	}
	return affected > 0, nil
}

func proxyRowIsMigrationSeed(candidate proxySeedCandidate, appliedAt string) bool {
	if candidate.mode != "external" ||
		candidate.httpProxy != legacyProxyAddress || candidate.httpsProxy != legacyProxyAddress ||
		candidate.noProxy != legacyProxyNoProxy ||
		candidate.managedProfileID != "" || candidate.managedNodeID != "" ||
		candidate.managedSubscriptionAt != "" || candidate.managedRefreshIntervalMins != 1440 {
		return false
	}
	if !proxySeedTimestamp.MatchString(candidate.updatedAt) {
		// Go settings writes use RFC3339Nano. A non-seed shape therefore came
		// from UpdateProxySettings, even if a clock rollback makes its parsed
		// time earlier than applied_at. Preserve it.
		return false
	}
	updated, err := time.Parse(time.RFC3339Nano, candidate.updatedAt)
	if err != nil {
		return false
	}
	applied, err := time.Parse(time.RFC3339Nano, appliedAt)
	if err != nil {
		return false
	}
	// v18 writes the seed row before it records applied_at. For a real seed
	// the two SQLite strftime values are usually equal and never more than a
	// few milliseconds apart. A row that is later than applied_at has a
	// settings write; a row far before it has had its provenance rewritten.
	if updated.After(applied) {
		return false
	}
	return applied.Sub(updated) <= time.Minute
}

// migrateKnowledgeModelA adds the project knowledge-space state and the
// channel-to-space bindings that replace per-entry channel grants. The column
// check keeps the migration reentrant when a test or repair recreated the
// projects table while the version row survived.
func (s *Store) migrateKnowledgeModelA(ctx context.Context, hasKnowledgeState bool) error {
	if !hasKnowledgeState {
		if _, err := s.db.ExecContext(ctx,
			`ALTER TABLE projects ADD COLUMN knowledge_state TEXT NOT NULL DEFAULT 'uninitialized'
			 CHECK(knowledge_state IN ('uninitialized','initializing','ready','error'))`); err != nil &&
			!strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
			return fmt.Errorf("add projects.knowledge_state: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS knowledge_bindings(
		consumer_type TEXT NOT NULL CHECK(consumer_type IN ('channel_instance','channel_endpoint')),
		consumer_id TEXT NOT NULL,
		space_project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
		access_mode TEXT NOT NULL DEFAULT 'read' CHECK(access_mode IN ('read','read_write')),
		scope_mode TEXT NOT NULL DEFAULT 'all' CHECK(scope_mode IN ('all','selected')),
		created_at TEXT NOT NULL,
		updated_at TEXT NOT NULL,
		UNIQUE(consumer_type,consumer_id,space_project_id)
	)`); err != nil {
		return fmt.Errorf("create knowledge_bindings: %w", err)
	}
	if _, err := s.db.ExecContext(ctx,
		`CREATE INDEX IF NOT EXISTS idx_knowledge_bindings_consumer
		 ON knowledge_bindings(consumer_type,consumer_id)`); err != nil {
		return fmt.Errorf("index knowledge_bindings: %w", err)
	}
	if _, err := s.db.ExecContext(ctx,
		`INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(142, strftime('%Y-%m-%dT%H:%M:%fZ','now'))`); err != nil {
		return fmt.Errorf("record schema v142: %w", err)
	}
	return nil
}
