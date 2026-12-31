export interface AuthStatus {
  ok: boolean;
  authenticated: boolean;
  registration_open: boolean;
  owner_id?: string;
  username?: string;
  csrf_token?: string;
}
export interface SecuritySettings {
  workspace_terminal_lan?: boolean;
  workspace_terminal_external_origin?: string;
  validate_origin: boolean;
  // "local" answers only this machine; "lan" also answers private network
  // addresses. The server binds every interface, so this is what narrows it.
  access_scope: string;
  startup_override?: boolean;
  updated_at?: string;
}
export interface NetworkSettings {
  // Persisted override; empty means the address the service was installed with.
  listen_address: string;
  startup_listen_address: string;
  restart_required: boolean;
}
export interface AgentAPISettings {
  // Hidden troubleshooting override; empty means AHA selects the path itself.
  url: string;
  startup_url?: string;
  effective_url: string;
  migration_note?: string;
  updated_at?: string;
}
export interface BackendSettings {
  idle_timeout_seconds: number;
  turn_timeout_seconds: number;
  updated_at?: string;
}
export interface GeneralSettings {
  language: string;
  ui_scale?: string;
  font_scale?: string;
  updated_at?: string;
}
export interface SystemInfo {
  data_dir?: string;
  os: string;
  arch: string;
  wsl_available: boolean;
  wsl_distros: string[];
  version?: string;
  web_version?: string;
  started_at?: string;
}

export interface DataCategory {
  id: string;
  label: string;
  bytes: number;
  safe_cleanup: boolean;
  note?: string;
}

export interface DataInventory {
  data_dir: string;
  total_bytes: number;
  backup_count: number;
  categories: DataCategory[];
}

export interface DataCleanupResult {
  freed_bytes: number;
  removed: number;
  skipped: number;
  inventory: DataInventory;
}

export interface HardwareIORetentionSettings {
  retention_days: number;
  max_delete_rows: number;
  updated_at?: string;
}

// rows is MAX(rowid)-MIN(rowid)+1 unless rows_exact; estimated_bytes is the
// sampled average payload times rows and excludes index/page overhead.
export interface DatabaseTableStat {
  name: string;
  rows: number;
  rows_exact: boolean;
  sample_rows: number;
  avg_row_bytes: number;
  estimated_bytes: number;
  deletable: boolean;
}

export type DatabaseSafety = "keep" | "read_only" | "preview_purge" | "retire";

// id is the catalog letter A-K, or "other" for uncategorized tables.
export interface DatabaseCategory {
  id: string;
  key: string;
  safety: DatabaseSafety;
  cleanup?: "hardware_io" | "conversation";
  rows: number;
  rows_exact: boolean;
  estimated_bytes: number;
  tables: DatabaseTableStat[];
}

// Terminal IO files under <data-dir>/hardware-io (task-711). New hardware
// terminal output is stored here instead of SQLite.
export interface HardwareIOFileStats {
  directory: string;
  streams: number;
  segments: number;
  records: number;
  bytes: number;
  max_bytes: number;
  last_sequence: number;
  corrupt_lines?: number;
  // Write-path failures of the file store (rotation, compression, removal,
  // append) and segments/files still waiting for a retry.
  failures?: number;
  last_error?: string;
  last_error_at?: string;
  plain_segments?: number;
  stale_files?: number;
  oldest_at?: string;
  newest_at?: string;
}

export interface DatabaseStats {
  file_bytes: number;
  wal_bytes: number;
  shm_bytes: number;
  page_size: number;
  page_count: number;
  freelist_count: number;
  used_bytes: number;
  free_bytes: number;
  table_count: number;
  categories: DatabaseCategory[];
  cached: boolean;
  hardware_io: {min_sequence: number; max_sequence: number; estimated_rows: number; oldest_at?: string; newest_at?: string};
  hardware_io_files?: HardwareIOFileStats;
  retention: HardwareIORetentionSettings;
  conversation_retention: ConversationRetentionSettings;
  collected_at: string;
  duration_ms: number;
}

export interface ConversationRetentionSettings {
  retention_days: number;
  purge_tool: boolean;
  purge_update: boolean;
  updated_at?: string;
}

export interface ConversationPurgePlan {
  retention_days: number;
  purge_tool: boolean;
  purge_update: boolean;
  categories: string[];
  cutoff: string;
  eligible_rows: number;
  run_rows: number;
  tasks_affected: number;
  avg_row_bytes: number;
  run_bytes_estimate: number;
  skip_reason?: string;
}

export interface ConversationPurgeResult {
  plan: ConversationPurgePlan;
  backup_path?: string;
  deleted_rows: number;
  batches: number;
  batch_size: number;
  partial: boolean;
  skip_reason?: string;
  duration_ms: number;
}

export interface OfflineCompactionFile {
  name: string;
  path: string;
  bytes: number;
  sha256: string;
}

export interface OfflineCompactionResult {
  status: "ok" | "refused" | "failed";
  reason?: string;
  data_dir: string;
  database_path: string;
  backup_path?: string;
  backup_files?: OfflineCompactionFile[];
  backup_kept: boolean;
  keep_backup: boolean;
  before_bytes: number;
  wal_before_bytes: number;
  shm_before_bytes: number;
  after_bytes: number;
  wal_after_bytes: number;
  shm_after_bytes: number;
  before_total_bytes: number;
  after_total_bytes: number;
  freed_bytes: number;
  required_bytes: number;
  disk_free_bytes: number;
  integrity_check?: string;
  integrity_ok: boolean;
  before_row_counts?: Record<string, number>;
  after_row_counts?: Record<string, number>;
  row_counts_ok: boolean;
  error?: string;
  started_at: string;
  finished_at: string;
  duration_ms: number;
}

export interface OfflineCompactionInfo {
  data_dir: string;
  database_path: string;
  backup_dir: string;
  command: string;
  file_bytes: number;
  wal_bytes: number;
  shm_bytes: number;
  required_bytes: number;
  disk_free_bytes: number;
  database_exists: boolean;
  latest_result?: OfflineCompactionResult;
}

export interface DataBackupPreview {
  keep: number;
  retained?: {name: string; bytes: number; mod_time: string};
  candidates: {name: string; bytes: number; mod_time: string}[];
  freed_bytes: number;
  can_clean: boolean;
}

export interface HardwareIOPurgePlan {
  retention_days: number;
  max_delete_rows: number;
  cutoff: string;
  min_sequence: number;
  max_sequence: number;
  cutoff_sequence: number;
  eligible_rows_estimate: number;
  run_start_sequence: number;
  run_end_sequence: number;
  run_rows: number;
  avg_row_bytes: number;
  run_bytes_estimate: number;
  eligible_bytes_estimate: number;
  remaining_eligible_estimate: number;
  skip_reason?: string;
}

export interface HardwareIOPurgeResult {
  plan: HardwareIOPurgePlan;
  backup_path?: string;
  deleted_rows: number;
  batches: number;
  batch_size: number;
  partial: boolean;
  skip_reason?: string;
  duration_ms: number;
}

// Mirrors domain.DatabasePurgeProgress: the live phase and counters of a
// manual B/C cleanup while the purge request is still running.
export interface DatabasePurgeProgress {
  kind: "hardware_io" | "conversation" | string;
  running: boolean;
  phase: "idle" | "preparing" | "backup" | "deleting" | "done" | "skipped" | "failed" | string;
  planned_rows: number;
  deleted_rows: number;
  batches: number;
  started_at: string;
  updated_at: string;
  duration_ms: number;
  skip_reason?: string;
  error?: string;
}

export interface ProxySettings {
  mode: "off" | "external" | "managed_hysteria2";
  http_proxy: string;
  https_proxy: string;
  no_proxy: string;
  managed_profile_id?: string;
  managed_node_id?: string;
  managed_refresh_interval_minutes: number;
  managed_subscription_at?: string;
  updated_at?: string;
}

export interface ManagedProxyView {
  configured: boolean;
  active_profile_id?: string;
  profiles: ManagedProxyProfile[];
  url_configured: boolean;
  nodes: Array<{id: string; name: string; protocol: "hysteria2" | "vless"}>;
  unsupported_count: number;
  unsupported_types: string[];
  status: string;
  last_error?: string;
}

export interface ManagedProxyProfile {
  id: string;
  name: string;
  active: boolean;
  url_configured: boolean;
  nodes: Array<{id: string; name: string; protocol: "hysteria2" | "vless"}>;
  selected_node_id: string;
  active_node_id?: string;
  needs_selection: boolean;
  unsupported_count: number;
  unsupported_types: string[];
  refresh_interval_minutes: number;
  subscription_at?: string;
}

export interface SyncSettings {
  scope: string;
  enabled: boolean;
  endpoint: string;
  device_id: string;
  device_name?: string;
  interval_seconds: number;
  token_configured: boolean;
  passphrase_configured: boolean;
  updated_at?: string;
}

export interface SyncState {
  scope: string;
  cursor: string;
  last_push_at?: string;
  last_pull_at?: string;
  last_error: string;
  updated_at?: string;
}

export interface SyncPreview {
  upserts: number;
  deletes: number;
	remote_upserts: number;
	remote_deletes: number;
	remote_truncated?: boolean;
  pending: number;
  conflicts: number;
}

export interface SyncRunProgress {
	running: boolean;
	phase: string;
	detail?: string;
	completed: number;
	total: number;
	error?: string;
	summary?: SyncPreview;
	started_at?: string;
	updated_at?: string;
	finished_at?: string;
}

export interface SyncConflict {
  id: string;
  object_type: string;
  object_id: string;
  local_version: string;
  remote_version: string;
  status: string;
  created_at: string;
}

export interface Project {
  task_count?: number;
  active_task_count?: number;
  last_task_active_at?: string;
  id: string;
  name: string;
  description: string;
  project_type?: string;
  channel_instance_id?: string;
  channel_retired?: boolean;
  read_only_reason?: string;
  repository_identity?: string;
  default_branch?: string;
  knowledge_policy: "enabled" | "disabled" | string;
  knowledge_revision: number;
  updated_at: string;
}

export interface ProductLine {
  id: string;
  project_id: string;
  name: string;
  branch_pattern: string;
  default: boolean;
  created_at: string;
  updated_at: string;
}

export interface Workspace {
  system_builtin?: boolean;
  active_runtime?: boolean;
  id: string;
  created_at?: string;
  project_id: string;
  name: string;
  locality: "local" | "remote";
  transport: "native" | "ssh" | "wsl" | string;
  root_path: string;
  ssh_host?: string;
  ssh_user?: string;
  ssh_port?: number;
  ssh_auth?: "auto" | "password" | "key";
  ssh_password_configured: boolean;
  distro?: string;
  platform?: string;
  health: string;
  capabilities?: Record<string, unknown> & {
    workspace?: WorkspaceProbe;
    platform?: WorkspaceProbe;
    codex?: WorkspaceProbe<CodexModelOption>;
    claude?: WorkspaceProbe<ClaudeModelOption>;
    dsh?: WorkspaceProbe;
    agy?: WorkspaceProbe;
    agent_api?: WorkspaceProbe & {url?: string};
    git?: boolean;
  };
  repository?: {
    status?: "ready" | "not_repository" | "execution_failed" | string;
    is_git?: boolean;
    root?: string;
    branch?: string;
    message?: string;
    error?: string;
  };
  owner_device_id?: string;
  read_only?: boolean;
  read_only_reason?: string;
  channel_instance_id?: string;
  channel_retired?: boolean;
}

export interface Model {
  id: string;
  display_name: string;
  provider_id: string;
  provider_name?: string;
  source: "provider" | "official" | "claude_native" | string;
  codex_account_id?: string;
  backend: string;
  wire_model: string;
  wire_api?: string;
  context_window?: number;
  max_output_tokens?: number;
  auto_compact_window?: number;
  default_reasoning_effort?: string;
  /** Model capability metadata; supports_image_input defaults to enabled. */
  capabilities?: Record<string, unknown>;
}

export interface OnboardingSource {
  key: string;
  kind: "workspace_login" | "managed_account" | "provider";
  backend: string;
  model_source: string;
  model_id?: string;
  wire_model?: string;
  account_mode?: string;
  codex_account_id?: string;
  claude_account_id?: string;
  agy_account_id?: string;
  label: string;
  ready: boolean;
  reason?: string;
  pet_supported?: boolean;
  pet_reason?: string;
  updated_at?: string;
}

export interface OnboardingBackend {
  id: string;
  name: string;
  cli_installed: boolean;
  cli_path?: string;
  cli_version?: string;
  workspace_login: "logged_in" | "not_logged_in" | "unknown" | "unsupported" | string;
  sources: OnboardingSource[];
  ready: boolean;
}

export interface OnboardingView {
  onboarding_dismissed_at: string | null;
  show_automatically: boolean;
  backend_cli: Record<string, boolean>;
  models: {id: string; name: string; backend: string; updated_at: string}[];
  backends?: OnboardingBackend[];
  recommended?: OnboardingSource;
  recommended_pet?: OnboardingSource;
  host_os?: string;
  workspace_sources?: Record<string, string[]>;
  /** WSL/SSH workspaces not confirmed usable yet: "unprobed" or "failed". */
  workspace_checks?: Record<string, "unprobed" | "failed">;
  workspace_git?: Record<string, boolean>;
  starter_git?: boolean;
  proxy?: {mode: string; enabled: boolean; address?: string};
  pet?: OnboardingPet;
  projects?: {id: string; name: string; project_type: string; workspace_count: number; created_at?: string}[];
  workspaces: Workspace[];
  task_id?: string;
  task_workspace_id?: string;
  task_status?: string;
  task_error?: string;
  first_task_id?: string;
  first_task_title?: string;
  first_task_status?: string;
  first_task_workspace_id?: string;
}

/** The pet part of the setup guide; intro_* describe the first self-introduction. */
export interface OnboardingPet {
  enabled: boolean; model_configured: boolean; model_available: boolean; model_label?: string; reason?: string;
  activated: boolean; name?: string; task_id?: string;
  intro_status?: "" | "pending" | "done" | "failed"; intro?: string; intro_error?: string; intro_turn_id?: string;
  /** Set on an activation that found the pet already awake: nothing was saved. */
  already_awake?: boolean;
}

/** Account usability of a configured model, measured by one real call. */
export type ModelHealthStatus = "ok" | "rate_limited" | "unauthorized" | "quota_exhausted" | "model_not_found" | "rejected" | "unavailable" | "inconclusive";

export interface ModelHealth {
  status: ModelHealthStatus;
  http_status?: number;
  endpoint?: string;
  retry_after_seconds?: number;
  detail?: string;
  checked_at?: string;
}

export interface WorkspaceProbe<ModelOption = unknown> {
  status?: "ready" | "unavailable" | "not_installed" | "execution_failed" | string;
  version?: string;
  error?: string;
  auth_status?: "logged_in" | "not_logged_in" | "unknown" | string;
  auth_error?: string;
  auth_method?: string;
  api_provider?: string;
  models?: ModelOption[];
  models_error?: string;
  models_updated_at?: string;
  model_ids?: string[];
  current_model_id?: string;
}

export interface ClaudeModelOption {
  wire_model: string;
  resolved_model?: string;
  display_name: string;
  description?: string;
  supports_effort?: boolean;
  supported_effort_levels?: string[];
  supports_adaptive_thinking?: boolean;
  supports_fast_mode?: boolean;
  supports_auto_mode?: boolean;
}

export interface LocalLoginStatus {
  state: "none" | "matched" | "unmanaged" | "unknown" | "unsupported";
  account_id?: string;
  email?: string;
  scope?: string;
  store: string;
  switchable: boolean;
  reason?: string;
  fingerprint?: string;
}

export interface LocalSwitchHostContext {
  host?: string;
  host_os?: string;
  host_user?: string;
  local_account_id?: string;
  local_login?: LocalLoginStatus;
  switch_token?: string;
  switch_token_expires_at?: string;
}

export interface ClaudeAccount {
  host?: string;
  host_os?: string;
  host_user?: string;
  local_login?: boolean;
  id: string;
  label: string;
  email?: string;
  org_name?: string;
  subscription_type?: string;
  status: "ready" | "invalid" | "unavailable" | "deleted";
  credential_configured: boolean;
  last_used_at?: string;
  usage?: ClaudeAccountUsage;
  usage_updated_at?: string;
  usage_error?: string;
}

export interface ClaudeAccountUsage {
  five_hour?: ClaudeUsageWindow;
  seven_day?: ClaudeUsageWindow;
  seven_day_opus?: ClaudeUsageWindow;
  seven_day_sonnet?: ClaudeUsageWindow;
  extra_usage?: ClaudeUsageWindow;
  model_limits?: ClaudeScopedUsageWindow[];
}

export interface ClaudeUsageWindow {
  utilization: number;
  remaining_percent: number;
  resets_at?: string;
}

export interface ClaudeScopedUsageWindow extends ClaudeUsageWindow {
  display_name: string;
}

export interface AgyAccount {
  usage?: AgyUsage;
  host?: string;
  switch_supported?: boolean;
  id: string;
  label: string;
  email: string;
  credential_configured: boolean;
  last_used_at?: string;
  created_at: string;
  updated_at: string;
}

export interface AgyLocalLogin {
  email: string;
  account_id?: string;
  import_hint?: "import_local_login";
}

export interface AgyUsageWindow {
  remaining_fraction?: number;
  reset_time?: string;
  disabled: boolean;
}

export interface AgyUsage {
  groups: {name: string; weekly?: AgyUsageWindow; "5h"?: AgyUsageWindow}[];
  checked_at: string;
}

export interface AgyLocalUsage {
  email: string;
  usage: AgyUsage;
}

export interface AgyImportResult {
  created: AgyAccount[];
  updated: AgyAccount[];
  failed: {index: number; email?: string; reason: string; detail?: string}[];
}

export interface AgyLogin {
  id: string;
  status: "awaiting_input" | "submitting" | "succeeded" | "failed" | "expired" | "cancelled";
  auth_url?: string;
  account?: AgyAccount;
  error?: string;
  started_at: string;
  updated_at: string;
}

export interface CodexAccount {
  host?: string;
  host_os?: string;
  host_user?: string;
  local_login?: boolean;
  id: string;
  label: string;
  email?: string;
  account_id?: string;
  plan_type?: string;
  status: string;
  proxy_enabled: boolean;
  credential_configured: boolean;
  owner_bound: boolean;
  usage?: CodexUsage;
  usage_updated_at?: string;
  usage_error?: string;
  available_models?: CodexModelOption[];
  models_updated_at?: string;
  models_error?: string;
  created_at: string;
  updated_at: string;
  last_used_at?: string;
}

export interface CodexUsage {
  rate_limits: CodexRateLimit[];
  credits: {
    has_credits: boolean;
    unlimited: boolean;
    overage_limit_reached: boolean;
    balance?: string;
  };
  reset_credits_available?: number;
}

export interface CodexRateLimit {
  id: string;
  name: string;
  allowed: boolean;
  limit_reached: boolean;
  primary_window?: CodexUsageWindow;
  secondary_window?: CodexUsageWindow;
}

export interface CodexUsageWindow {
  used_percent: number;
  limit_window_seconds: number;
  reset_at?: number;
}

export interface CodexModelOption {
  wire_model: string;
  display_name: string;
  description?: string;
  context_window?: number;
  max_context_window?: number;
  default_reasoning_effort?: string;
  reasoning_efforts?: string[];
  /** Extra service tiers, e.g. Fast (id "priority"). null/absent = not reported. */
  service_tiers?: CodexServiceTier[] | null;
}

export interface CodexServiceTier {
  id: string;
  name?: string;
  description?: string;
}

export interface CodexImportResult {
  imported: number;
  updated: number;
  failed: number;
  results: {
    index: number;
    email?: string;
    id?: string;
    status: "imported" | "updated" | "failed";
    reason?: string;
    warning?: string;
  }[];
}

export interface CodexLogin {
  id: string;
  status: string;
  auth_url: string;
  account?: CodexAccount;
  error?: string;
  login_status?: string;
  login_error?: string;
  record_error?: string;
  started_at: string;
  updated_at: string;
}

export interface DetectedModel {
  id: string;
  max_input_tokens?: number;
  max_output_tokens?: number;
  capabilities?: Record<string, string>;
}

export interface Provider {
  id: string;
  name: string;
  base_url: string;
  anthropic_base_url?: string;
  auth_style?: string;
  credential_configured: boolean;
}

export interface EnvGroup {
  id: string;
  name: string;
  provider_id: string;
  backend: string;
  revision: number;
  environment: Record<string, string>;
  secret_names: string[];
  secret_configured: boolean;
}

export interface Task {
  needs_decision?: boolean;
  review_decision?: "required" | "skipped";
  review_reason?: string;
  review_task_id?: string;
  review_decided_at?: string;
  review_decided_by?: "main" | "pet";
  id: string;
  code?: string;
  project_id: string;
  workspace_id: string;
  title: string;
  original_request: string;
  current_goal: string;
  status: string;
  target_branch?: string;
  task_branch?: string;
  isolation: "worktree" | "inplace";
  worktree_dir?: string;
  task_workspace_path?: string;
  collaboration_mode: "single" | "auto";
  max_agents: number;
  // Task knowledge switch. "inherit" is a retired legacy value that the
  // backend runs as "enabled"; new writes only use enabled/disabled.
  knowledge_policy: "inherit" | "enabled" | "disabled" | string;
  skill_ids: string[];
  agent_capabilities: Record<string, boolean>;
  mcp_server_ids?: string[];
  total_tokens: number;
  created_at: string;
  updated_at: string;
  owner_device_id?: string;
  read_only?: boolean;
  read_only_reason?: string;
  channel_instance_id?: string;
  channel_retired?: boolean;
  agent_api_mode: "auto" | "manual" | string;
  agent_api_url?: string;
  agent_api_resolved_url?: string;
  agent_api_status: "unknown" | "ready" | "error" | string;
  agent_api_error?: string;
  agent_api_migration_note?: string;
  agent_api_last_checked_at?: string;
}

export interface TurnUsage extends Record<string, unknown> {
  context_tokens?: number;
  duration_api_ms?: number;
  model_active_ms?: number;
  tool_wait_ms?: number;
  model_usage?: Record<string, Record<string, number>>;
}

export interface Throughput {
  longest_tool?: string;
  longest_tool_ms?: number;
  startup_ms: number;
  model_active_ms: number;
  tool_wait_ms: number;
  effective_ms: number;
  model_tps: number;
  effective_tps: number;
  basis?: "model" | "effective";
  estimated?: boolean;
}

export interface UsageTotals {
  total_tokens: number;
  uncached_input_tokens: number;
  cache_read_tokens: number;
  cache_write_tokens: number;
  output_tokens: number;
  reasoning_output_tokens: number;
}

export interface UsageGroup extends UsageTotals {
  turn_count: number;
  share: number;
}

export interface TaskUsageSummary extends UsageTotals, Throughput {
  cache_hit_ratio: number;
  by_model: Array<UsageGroup & {backend: string; model_id: string; model_name: string; wire_model: string}>;
  by_agent: Array<UsageGroup & {agent_id: string}>;
  current?: Throughput;
}

export interface Turn {
  throughput?: Throughput;
  id: string;
  task_id: string;
  round_id: string;
  agent_id: string;
  sequence: number;
  parent_turn_id?: string;
  attempt: number;
  generation: number;
  required: boolean;
  title?: string;
  status: string;
  waiting_reason?: string;
  backend_session_id?: string;
  context_window?: number;
  prompt_chars?: number;
  usage?: TurnUsage;
  queued_at: string;
  queued_at_ms: number;
  prepared_at?: string;
  prepared_at_ms?: number;
  context_ready_at?: string;
  context_ready_at_ms?: number;
  session_ready_at?: string;
  session_ready_at_ms?: number;
  started_at?: string;
  started_at_ms?: number;
  first_event_at?: string;
  first_event_at_ms?: number;
  last_activity_at?: string;
  last_activity_at_ms?: number;
  stalled_at?: string;
  stalled_at_ms?: number;
  backend_finished_at?: string;
  backend_finished_at_ms?: number;
  finished_at?: string;
  finished_at_ms?: number;
  elapsed_ms: number;
  queue_duration_ms: number;
  prepare_duration_ms: number;
  run_duration_ms: number;
  context_prepare_duration_ms: number;
  session_wake_duration_ms: number;
  backend_start_duration_ms: number;
  active_duration_ms: number;
  finalize_duration_ms: number;
  result?: string;
  error?: string;
}

export interface TaskRound {
  id: string;
  task_id: string;
  sequence: number;
  input_message_id: string;
  status: string;
  created_at: string;
  created_at_ms: number;
  started_at?: string;
  started_at_ms?: number;
  finished_at?: string;
  finished_at_ms?: number;
  elapsed_ms: number;
}

export type ActivityPhase =
  | "queued"
  | "preparing"
  | "session_wake"
  | "thinking"
  | "tool"
  | "waiting_backend"
  | "retrying"
  | "finalizing"
  | "done"
  | "failed";

export interface TaskActivity {
  phase: ActivityPhase;
  tool_name?: string;
  since?: string;
  since_ms?: number;
  elapsed_ms?: number;
  attempt: number;
  round_id: string;
  turn_id: string;
  agent_id: string;
}

// "thinking" is a filter-only category: reasoning rows are stored and returned
// as category "update" with kind "agent_reasoning_update", and the server splits
// them out of "update" when the filter asks for it.
export type ConversationCategory = "chat" | "update" | "thinking" | "tool" | "error";

export interface Attachment {
  id: string;
  task_id: string;
  message_id?: string;
  name: string;
  media_type: string;
  size: number;
  sha256: string;
  created_at: string;
}

export interface ConversationItem {
  sequence: number;
  id: string;
  task_id: string;
  round_id?: string;
  turn_id?: string;
  agent_id?: string;
  stream_agent_id?: string;
  from_agent_id?: string;
  to_agent_id?: string;
  route_kind?: string;
  category: ConversationCategory;
  kind: string;
  summary: string;
  payload?: Record<string, unknown>;
  created_at: string;
}

// Whole-set totals for the task list filter popovers, keyed by raw task status,
// project id and device filter key.
export interface TaskFacetCounts {
  status: Record<string, number>;
  project: Record<string, number>;
  device: Record<string, number>;
}

export interface TaskAgent {
  task_id: string;
  agent_id: string;
  role: "main" | "sub";
  status: string;
  title: string;
  runtime_config_snapshot_id: string;
  inherit_main: boolean;
  backend?: string;
  model_source?: "env" | "official" | "claude_native" | string;
  model_id?: string;
  model_name?: string;
  wire_model?: string;
  codex_account_id?: string;
  agy_account_id?: string;
  agy_account_name?: string;
  claude_account_id?: string;
  claude_account_name?: string;
  account_mode?: "workspace" | "managed";
  reasoning_effort?: string;
  stream_idle_timeout_ms?: number;
  stream_max_retries?: number;
  filesystem?: string;
  approval?: string;
  proxy_enabled: boolean;
  fast_mode: boolean;
  runtime_config_valid: boolean;
  runtime_config_error?: string;
  unread_count: number;
  // Main Agent of a pet or channel-host Task: 0 primary, 1..3 fallback, -1 hand-picked.
  model_slot?: {slot: number; primary_name?: string; primary_cooling_until?: string; can_return_to_primary: boolean};
  created_at: string;
  updated_at: string;
}

export interface ConversationPage {
  items: ConversationItem[];
  has_more: boolean;
  next_before?: number;
  latest_sequence?: number;
  updated_silent_inspection?: ConversationItem;
}

export type MemoryState = "current" | "review" | "unknown" | "history" | "missing";

export interface MemoryWrite {
  turn_id?: string;
  sequence?: number;
  at: string;
}

export interface MemoryView {
  task_status: string;
  task_at?: string;
  review_decision?: "skipped" | "required";
  review_decided_at?: string;
  review_task_id?: string;
  last_main?: Pick<Turn, "id" | "sequence" | "status" | "finished_at">;
  current_main?: Pick<Turn, "id" | "sequence" | "status">;
  stale?: boolean;
  pet_goal?: boolean;
  status: MemoryState;
  next_steps: MemoryState;
  open_questions: MemoryState;
  lines?: Record<string, MemoryState>;
  review?: {task_id: string; code: string; status: string; verdict?: string; head?: string; at?: string};
  merge?: {strategy: string; source_head: string; target_head: string; commits: number; at: string};
}

// The Task state card: what the Owner reads here and the next Turn reads in its
// prompt. status, next_steps and open_questions describe "now" and are replaced
// as a whole; constraints are the Owner's standing decisions.
export interface TaskMemory {
  view?: MemoryView;
  writes?: Partial<Record<"status" | "next_steps" | "open_questions" | "last", MemoryWrite>>;
  task_id: string;
  current_goal: string;
  status?: string;
  status_turn_id?: string;
  status_updated_at?: string;
  next_steps?: string[];
  constraints?: TaskMemoryNote[];
  open_questions?: string[];
  lines?: TaskLine[];
  goal_history?: TaskGoalChange[];
  updated_at?: string;
}

export interface TaskLine {
  turn_sequence?: number;
  id: string;
  title: string;
  owner: "self" | "owner" | "other";
  who?: string;
  state: "open" | "waiting" | "blocked" | "closed";
  step?: string;
  blocker?: string;
  plan?: string;
  opened_at: string;
  updated_at: string;
  closed_at?: string;
}

export interface TaskMemoryNote {
  text: string;
  turn_id?: string;
  created_at?: string;
}

export interface TaskGoalChange {
  sequence: number;
  id: string;
  task_id: string;
  round_id?: string;
  turn_id?: string;
  source_message_id?: string;
  goal_before?: string;
  goal_after: string;
  change_type: "set" | "revise" | "pause" | "resume" | "complete" | "reopen";
  reason: string;
  created_at: string;
}

export interface HardwareSerialConfig {
  device: string;
  baudrate: number;
}

export interface HardwareNetworkConfig {
  host: string;
  port: number;
  protocol: "telnet" | "raw" | "ssh" | "adb";
  ssh_auth: "auto" | "password" | "key";
  /** ADB only: wireless debugging (host + connection port, pairing code), tcp network direct (host:port, no pairing) or USB direct (serial). Missing means wireless. */
  adb_connection?: "wireless" | "tcp" | "usb";
  /** ADB USB direct only: device serial on the AHA host. */
  adb_serial?: string;
}

export interface ADBUSBDevice {
  serial: string;
  state: string;
  model?: string;
  product?: string;
  device?: string;
  usb?: string;
  selectable: boolean;
}

export interface HardwareGroup {
  task_id: string;
  id: string;
  resource_id?: string;
  position: number;
  description: string;
  mode: "off" | "serial" | "network" | "both";
  serial: HardwareSerialConfig;
  network: HardwareNetworkConfig;
  username?: string;
  password_configured: boolean;
  adb_paired_at?: string;
  access: "read_only" | "read_write";
  created_at: string;
  updated_at: string;
}

export interface HardwareResource {
  id: string;
  description: string;
  notes?: string;
  mode: "off" | "serial" | "network" | "both";
  serial: HardwareSerialConfig;
  network: HardwareNetworkConfig;
  username?: string;
  password_configured: boolean;
  adb_paired_at?: string;
  access: "read_only" | "read_write";
  binding_count: number;
  active_task_count?: number;
  created_at: string;
  updated_at: string;
}

export type BrowserProfileState = "idle" | "starting" | "ready" | "auth_required" | "busy" | "error";
export type BrowserSessionState = "starting" | "ready" | "auth_required" | "busy" | "closed" | "error";
export type BrowserGrantStatus = "active" | "expired" | "revoked";

export interface BrowserSession {
  display_mode?: "headed" | "headless";
  login_id?: string;
  id: string;
  profile_id: string;
  host_id: string;
  state: BrowserSessionState;
  error?: string;
  started_at: string;
  last_used_at?: string;
  closed_at?: string;
  created_at: string;
  updated_at: string;
  host_reachable?: boolean;
}

export interface BrowserProfile {
  shared_windows?: number;
  id: string;
  name: string;
  browser_kind: "edge" | "chrome" | "chromium";
  host_id: string;
  state: BrowserProfileState;
  last_used_at?: string;
  created_at: string;
  updated_at: string;
  host_available: boolean;
  session?: BrowserSession | null;
  lease_task_id?: string;
  lease_task_title?: string;
}

export interface BrowserTab {
  id: string;
  session_id: string;
  grant_id: string;
  task_id: string;
  url: string;
  title: string;
  origin?: "agent" | "owner";
  // Visible in its own browser window. Several windows can each have one
  // active page, so this alone cannot identify the page the Owner is viewing.
  active?: boolean;
  // The page's window is the foreground one. Only one page should carry it;
  // the preview follows this before falling back to `active`.
  focused?: boolean;
  created_at: string;
  updated_at: string;
}

export interface BrowserBookmark {
  title: string;
  url: string;
  folder?: string;
}

// One preview image plus the CSS page viewport it was captured from. The panel
// maps a displayed click by the image/viewport ratio, so a device scale factor
// and object-fit letterboxing cancel out.
export interface BrowserFrame {
  documentEpoch?: number;
  pasteTarget?: number;
  editorId?: number;
  supportsSecondClick?: boolean;
  blob: Blob;
  viewportWidth: number;
  viewportHeight: number;
}

// Owner Web page input. The browser-host accepts this closed set; the Agent
// action set is narrower (no context_click/text/paste/drag).
export type BrowserPageActionKind =
  "click" | "second_click" | "double_click" | "context_click" | "hover" |
  "type" | "text" | "paste" | "paste_chunk" | "key" | "scroll" | "drag";

export interface BrowserPageAction {
  pasteId?: number;
  part?: number;
  parts?: number;
  pasteTarget?: number;
  editorId?: number;
  kind: BrowserPageActionKind;
  ref?: string;
  x?: number;
  y?: number;
  to_x?: number;
  to_y?: number;
  text?: string;
  keys?: string[];
  delta_x?: number;
  delta_y?: number;
}

export interface BrowserTaskGrant {
  shared_window?: boolean;
  id: string;
  task_id: string;
  profile_id: string;
  session_id: string;
  capabilities: string[];
  expires_at: string;
  revoked_at?: string;
  created_at: string;
  updated_at: string;
  status: BrowserGrantStatus;
  session?: BrowserSession | null;
  tabs?: BrowserTab[];
}

export interface BrowserHostView {
  available: boolean;
  host_id: string;
  version?: string;
  platform?: string;
  browsers?: BrowserProfile["browser_kind"][];
  session_modes?: Record<string, "headed" | "headless">;
  edge_available: boolean;
  error?: string;
  code?: string;
}

export interface BrowserTaskAutoOpen {
  enabled: boolean;
  profile_id: string;
  profile_name?: string;
  updated_at?: string;
}

export interface TaskBrowserState {
  supports_windows?: boolean;
  task_id: string;
  auto_open?: BrowserTaskAutoOpen;
  profiles: BrowserProfile[];
  grants: BrowserTaskGrant[];
  tabs: BrowserTab[];
  tabs_error?: string;
  session?: BrowserSession | null;
  host_available: boolean;
  host: BrowserHostView;
}

export interface HardwareTerminalStatus {
  record_error?: string;
  task_id: string;
  hardware_id: string;
  transport: "serial" | "network";
  endpoint: string;
  status: string;
  connected: boolean;
  read_only: boolean;
  error?: string;
  started_at?: string;
  updated_at?: string;
}

export interface HardwareIOEvent {
  sequence: number;
  id: string;
  task_id: string;
  hardware_id: string;
  transport: "serial" | "network";
  direction: "rx" | "tx" | "system";
  data: string;
  encoding: string;
  source?: string;
  created_at: string;
}

export interface HardwareIOPage {
  items: HardwareIOEvent[];
  latest_sequence: number;
  has_more: boolean;
}

export interface SerialPort {
  device: string;
  description: string;
  hardware_id?: string;
}

export interface Knowledge {
  id: string;
  scope: "global" | "project";
  project_id?: string;
  bound_project_id?: string;
  binding_mode?: "project" | "external";
  can_propose_revision?: boolean;
  parent_id?: string;
  slug?: string;
  sort_order: number;
  is_index: boolean;
  type: string;
  title: string;
  body: string;
  status: string;
  confidence: number;
  branch_scope?: string;
  product_line_id?: string;
  revision: number;
  content_hash?: string;
  verified_commit?: string;
  helped_count: number;
  stale_count: number;
  feedback_state?: string;
  source_task_id?: string;
  source_turn_id?: string;
  created_at: string;
  updated_at: string;
  last_verified_at?: string;
}

export interface SSHHostKeyInfo {
	endpoint: string;
	algorithm: string;
	fingerprint: string;
}

export interface KnowledgeProposal {
  id: string;
  entry_id: string;
  base_revision: number;
  scope?: "global" | "project";
  project_id?: string;
  type?: string;
  title?: string;
  body?: string;
  status: string;
  review_mode?: "auto" | "manual" | string;
  reason?: string;
  decision_reason?: string;
  source_task_id?: string;
  source_turn_id?: string;
  created_at: string;
  updated_at?: string;
  decided_at?: string;
  base_title?: string;
  base_body?: string;
  previous_title?: string;
  previous_body?: string;
  current_title?: string;
  current_body?: string;
  base_entry?: Pick<Knowledge, "title" | "body" | "revision">;
  proposed?: Knowledge;
}

export interface KnowledgeReviewSettings {
  auto_approve: boolean;
  updated_at?: string;
}

export interface Skill {
  id: string;
  package_slug: string;
  scope: "global" | "project";
  project_id?: string;
  project_name?: string;
  bound_project_id?: string;
  binding_mode?: "project" | "external";
  can_update?: boolean;
  name: string;
  description: string;
  instructions: string;
  version: number;
  status: string;
  enabled: boolean;
  // The Pet Task catalog keeps the server's own reason so the picker can show
  // why an entry is disabled instead of silently hiding it.
  unavailable_reason?: string;
  auto_attach?: boolean;
  // The task picker merges legacy database skills and vault packages. The
  // source lets the UI label them clearly so the Owner does not think both
  // systems are silently running the same package.
  source?: "legacy" | "vault";
  source_path?: string;
  files?: string[];
  created_at: string;
  updated_at: string;
}

export interface KnowledgeLibrary {
  id: string;
  container_project_id: string;
  name: string;
  description: string;
  source_identity?: string;
  bound_project_id?: string;
  binding_mode?: "project" | "external";
  knowledge_count: number;
  skill_count: number;
  created_at: string;
  updated_at: string;
}

export interface TaskPermissionRequest {
  id: string;
  task_id: string;
  turn_id?: string;
  applicant_identity_link_id?: string;
  applicant_name?: string;
  applicant_is_bot?: boolean;
  action: string;
  scope?: string;
  reason?: string;
  risk?: string;
  status: "pending" | "approved" | "rejected" | "expired" | string;
  decider_name?: string;
  decision_reason?: string;
  created_at: string;
  decided_at?: string;
  expires_at: string;
}

export interface TaskDetail {
  usage_summary?: TaskUsageSummary;
  task: Task;
  latest_round?: TaskRound;
  turns: Turn[];
  activity?: TaskActivity | null;
  agents: TaskAgent[];
  memory?: TaskMemory;
  hardware?: HardwareGroup[];
  hardware_resources?: HardwareResource[];
  permission_requests?: TaskPermissionRequest[];
  event_cursor: number;
  server_time_ms: number;
}

export interface TaskLiveInbox {
  turn_status: string;
  count: number;
  oldest_at?: string;
  items: {
    source_kind: string;
    wake_kind?: string;
    preview: string;
    created_at: string;
    claimed_at?: string;
    delivered_at?: string;
    steered_at?: string;
    status: "pending" | "claimed_in_turn";
    defer_reason?: string;
  }[];
}

export interface TaskContextDetail {
  task: Task;
  latest_round?: TaskRound;
  turns: Turn[];
  memory: TaskMemory;
  context: {
    turn_id?: string;
    agent_id?: string;
    prompt?: string;
    prompt_chars?: number;
    context_window?: number;
    usage?: TurnUsage;
    context_percent?: number;
    live_inbox?: TaskLiveInbox;
    metrics?: {
      total_tokens?: number;
      history_tokens?: number;
      current_total_tokens?: number;
      input_tokens?: number;
      uncached_input_tokens?: number;
      cached_input_tokens?: number;
      cache_read_tokens?: number;
      cache_write_tokens?: number;
      output_tokens?: number;
      reasoning_output_tokens?: number;
      aha_prompt_chars?: number;
      aha_prompt_tokens?: number;
      context_tokens?: number;
      context_window?: number;
      context_percent?: number;
      context_collected?: boolean;
      session_size_bytes?: number;
      session_exists?: boolean;
      session_active?: boolean;
      session_id?: string;
      session_status?: string;
      session_count?: number;
    };
  };
}

export interface PromptTemplate {
  id: string;
  name: string;
  layer: "core" | "role" | "identity" | "channel" | "policy" | "protocol" | string;
  description: string;
  content: string;
  source: "builtin" | "override" | string;
  editable: boolean;
  required: boolean;
  version: number;
  updated_at?: string;
}

// Scenario preview renders a complete demo Prompt Snapshot through the real
// builder. It is read-only and never accepts an editor draft.
export interface PromptScenarioContextFile {
  id: string;
  path: string;
  chars: number;
}

export interface PromptScenarioPreview {
  scenario: string;
  scenario_name: string;
  prompt: string;
  prompt_chars: number;
  demo: boolean;
  test_message: string;
  message_source: string;
  message_source_name?: string;
  context_files: PromptScenarioContextFile[];
}

// Phase 3 read-only entry view. The legacy PromptTemplate above stays the
// editable list; these types only describe the two-entry preview.
export interface PromptEntryAnchor {
  entry_id: string;
  key: string;
  legacy_id: string;
  name: string;
  description: string;
  layer: string;
  kind: "resident" | "fragment" | "generated" | "resource" | string;
  required: boolean;
  editable: boolean;
  protected: boolean;
  dynamic: boolean;
  frozen_version: number;
  version: number;
  source: string;
  order: number;
  heading: boolean;
  condition?: string;
}

export interface PromptEntry {
  id: string;
  name: string;
  description: string;
  anchors: PromptEntryAnchor[];
}

export interface PromptAnchorPreview {
  entry_id: string;
  key: string;
  legacy_id: string;
  name: string;
  description: string;
  layer: string;
  kind: string;
  required: boolean;
  editable: boolean;
  protected: boolean;
  dynamic: boolean;
  frozen_version: number;
  version: number;
  source: string;
  content: string;
  rendered?: string;
  render_error?: string;
  legacy_override: boolean;
  legacy_content?: string;
  legacy_override_version?: number;
}

export interface PromptLegacyMapping {
  legacy_id: string;
  entry_id: string;
  anchor_key: string;
  kind: string;
  dynamic: boolean;
  editable: boolean;
  required: boolean;
  frozen_version: number;
  builtin_version: number;
}

export interface PromptMergedOverride {
  entry_id: string;
  anchor_key: string;
  legacy_ids: string[];
  version: number;
  updated_at?: string;
  content_hash: string;
  content: string;
}

export interface PromptOrphanOverride {
  legacy_id: string;
  version: number;
  updated_at?: string;
}

export interface PromptOverrideConflict {
  legacy_id: string;
  entry_id: string;
  anchor_key: string;
  code: string;
  message: string;
  version: number;
}

export interface PromptIgnoredOverride {
  legacy_id: string;
  entry_id: string;
  anchor_key: string;
  code: string;
  message: string;
  version: number;
}

export interface PromptMigrationPreview {
  mappings: PromptLegacyMapping[];
  merged: PromptMergedOverride[];
  orphans: PromptOrphanOverride[];
  conflicts: PromptOverrideConflict[];
  ignored: PromptIgnoredOverride[];
}

export interface ChannelPlugin {
  id: string;
  provider_key: string;
  display_name: string;
  manifest_version: number;
  package_version: string;
  protocol_min: number;
  protocol_max: number;
  executable_sha256?: string;
  install_state: "installed" | "missing" | "invalid" | "incompatible" | string;
  enabled: boolean;
  revision: number;
  last_error?: string;
  available: boolean;
  updated_at: string;
}

export interface ChannelInstance {
  id: string;
  plugin_id: string;
  provider_key?: string;
  owner_id: string;
  runtime_device_id: string;
  name: string;
  status: "draft" | "onboarding" | "ready" | "degraded" | "disabled" | "error" | "retired" | string;
  effective_availability: "available" | "unavailable" | string;
  revision: number;
  app_id?: string;
  provider_tenant_id?: string;
  credential_configured: boolean;
	owner_bound: boolean;
  host_project_id: string;
  host_workspace_id: string;
  runtime_workspace_id?: string;
  config?: Record<string, unknown>;
  last_seen_at?: string;
  retired_at?: string;
  retired: boolean;
  created_at: string;
  updated_at: string;
}

export interface ChannelPurgePreview {
  name: string;
  tasks: number;
  conversations: number;
  messages: number;
  attachments: number;
}

export interface ChannelEndpoint {
  id: string;
  instance_id: string;
  kind: "assistant_dm" | "group_digital_human";
  enabled: boolean;
  config?: Record<string, unknown>;
  created_at: string;
  updated_at: string;
}

export interface ChannelTaskRoute {
  id: string;
  instance_id: string;
  conversation_id: string;
  target_task_id: string;
  state: string;
  revision: number;
  activated_at?: string;
}

// One bound conversation in the task channel panel. A Task can hold several
// group chats; the Owner private chat is exclusive.
export interface TaskChannelRouteView extends ChannelTaskRoute {
  quota_limited?: boolean;
  instance_name: string;
  provider_key: string;
  endpoint_kind: "assistant_dm" | "group_digital_human" | "";
  display_name: string;
  status: string;
  contact_count: number;
  topic_count: number;
}

export interface TaskChannelRouteTarget {
  route_id: string;
  conversation_id: string;
  instance_name: string;
  endpoint_kind: string;
  display_name: string;
}

export interface ChannelDestination {
  conversation_id: string;
  instance_id: string;
  instance_name: string;
  provider_key: string;
  endpoint_kind: "assistant_dm" | "group_digital_human";
  display_name: string;
  status: string;
  route_id?: string;
  route_revision?: number;
  target_task_id?: string;
  target_task_code?: string;
  target_task_name?: string;
  updated_at: string;
}

export interface ChannelConversationSummary {
  id: string;
  endpoint_kind: "assistant_dm" | "group_digital_human";
  display_name: string;
  status: string;
  bound_task_id?: string;
  bound_task_code?: string;
  bound_task_title?: string;
  inbound_count: number;
  outbound_count: number;
  last_inbound_at?: string;
  last_inbound_state?: string;
  last_inbound_outcome?: string;
  last_mention_inbound?: ChannelInboundSummary;
  last_non_mention_inbound?: ChannelInboundSummary;
  group?: FeishuGroup;
  group_access?: ChannelGroupAccess;
  not_in_bot_group_list?: boolean;
  last_outbound_at?: string;
  last_outbound_state?: string;
  last_outbound_error?: string;
}

// One group's read-only business Workspace and project-knowledge switch.
export interface ChannelGroupAccess {
  chat_id: string;
  workspace_id: string;
  workspace_name?: string;
  project_id?: string;
  project_name?: string;
  transport?: string;
  knowledge_enabled: boolean;
  workspace_available: boolean;
  managed_by_task?: boolean;
  updated_at?: string;
}

export interface ChannelGroupWorkspaceOption {
  id: string;
  name: string;
  project_id: string;
  project_name: string;
  transport: string;
  locality?: string;
}

interface ChannelInboundSummary {
  at: string;
  state: string;
  outcome?: string;
}

export interface FeishuGroup {
  chat_id: string;
  receive_all_messages: boolean;
  wake_on_owner_mention: boolean;
  topic_wake_mode: "full" | "mention";
  updated_at?: string;
  updated_by?: string;
}

export interface ChannelContact {
  identity_link_id: string;
  display_name: string;
  role: "participant";
  collaboration_role?: string;
  is_bot: boolean;
  last_seen_at: string;
}

export interface TaskChannelTopic {
  thread_id: string;
  sender_name?: string;
  summary?: string;
  last_activity_at: string;
  inbound_count: number;
  outbound_count: number;
}

export interface ChannelGroupMember {
  identity_link_id: string;
  display_name: string;
  is_bot: boolean;
  source: "provider" | "observed";
  is_self?: boolean;
  last_seen_at?: string;
}

export interface ChannelOnboardingSession {
  id: string;
  instance_id: string;
  mode: "register_app" | "existing_app";
  registration_command_id: string;
  verification_url?: string;
  status: "pending" | "qr_ready" | "completing" | "succeeded" | "failed" | "cancelled" | "expired" | string;
  step: string;
  expires_at: string;
  consumed_at?: string;
  created_at: string;
  updated_at: string;
}

export interface ChannelOnboardingPermission {
  sensitive?: boolean;
  id: string;
  name: string;
  description: string;
  required: boolean;
  enabled: boolean;
}

export interface ChannelOnboardingOptions {
  mode: "register_app" | "existing_app";
  permission_catalog_version: number;
  permissions: ChannelOnboardingPermission[];
}

export interface ChannelHandoff {
  id: string;
  instance_id: string;
  summary: string;
  details?: string;
  state: string;
  decision?: string;
  created_task_id?: string;
  created_at: string;
  updated_at: string;
}

export interface DeadLetterRef {
  id: string;
  version: string;
  unknown: boolean;
}

export interface DeadLetter extends DeadLetterRef {
  conversation_id: string;
  created_at: string;
  updated_at: string;
  attempts: number;
  last_error_code?: string;
}

export interface DeadLetterPage {
  items: DeadLetter[];
  total: number;
  unknown: number;
  next_cursor?: string;
}

export interface ChannelDelivery {
  id: string;
  instance_id: string;
  stream_sequence: number;
  replay_generation: number;
  replay_of_id?: string;
  semantic_payload: Record<string, unknown>;
  state: string;
  attempts: number;
  last_error_code?: string;
  outcome_certainty?: string;
  created_at: string;
  delivered_at?: string;
}

export interface ChannelDeliveryAttempt {
  transport?: string;
  app_error?: string;
  id: string;
  delivery_id: string;
  attempt_no: number;
  outcome: string;
  error_code?: string;
  retry_after_ms?: number;
  provider_request_id?: string;
  started_at: string;
  finished_at?: string;
}

export interface FallbackModel {
  model_source: string;
  model_id?: string;
  wire_model?: string;
  codex_account_id?: string;
  claude_account_id?: string;
  agy_account_id?: string;
  reasoning_effort?: string;
}

export interface OwnerAssistant {
  id: string;
  name: string;
  model_id: string;
  character: string;
  pet_enabled: boolean;
  brain_model_id: string;
  pet_actions: string[];
  pet_identity: string;
  pet_principles: string;
  pet_idle_minutes: number;
  pet_wake_mode: "auto" | "scheduled";
  pet_quiet_enabled: boolean;
  pet_quiet_start: number;
  pet_quiet_end: number;
  pet_hourly_limit: number;
  pet_free_daily_turns?: number;
  pet_free_day?: string;
  pet_free_used?: number;
  pet_task_id?: string;
  pet_allow_view_tasks: boolean;
  pet_allow_create_tasks: boolean;
  pet_allow_create_workspaces: boolean;
  pet_allow_message_tasks: boolean;
  pet_allow_delegate_answers?: boolean;
  pet_allow_manage_models: boolean;
  pet_allow_manage_knowledge: boolean;
  pet_allow_manage_channels: boolean;
  pet_allow_manage_system: boolean;
  pet_fallback_models?: FallbackModel[];
  created_at: string;
  updated_at: string;
}

export interface AssistantMessage {
  id: string;
  assistant_id: string;
  role: "user" | "assistant" | string;
  content: string;
  created_at: string;
}

export interface AssistantToolEvent {
  name: string;
  status: "ok" | "error" | "warning" | string;
  message: string;
  arguments?: string;
}

export interface PetToolInfo {
  name: string;
  description: string;
}

export interface AssistantModelOption {
  id: string;
  display_name: string;
  provider_name?: string;
  wire_api: string;
}

export interface PetPrompts {
  chat: string;
  brain: string;
}

export interface PetEvent {
  id: string;
  at: string;
  device_id: string;
  actor: string;
  kind: string;
  page: string;
  detail: string;
  status: string;
}

export interface PetResetResult {
  tasks: number;
  workspaces: number;
  approvals: number;
  events: number;
  watches: number;
  messages: number;
  hints: number;
  warnings?: string[];
}

export interface PetBrainAction {
  type: "play" | "move_to" | "walk_path" | "open_task" | string;
  name?: string;
  zone?: string;
  task?: string;
  x?: number;
  y?: number;
  radius?: number;
  turns?: number;
  points?: Array<{x: number; y: number} | [number, number]>;
  duration_ms?: number;
  active?: boolean;
  navigation_id?: string;
}

export interface PetNavigationAction {
  id: string;
  task_id: string;
  status?: string;
  created_at?: string;
  expires_at?: string;
  consumed_at?: string;
  consumed_by?: string;
}

export interface PetLayoutRect {
  x: number;
  y: number;
  w: number;
  h: number;
}

export interface PetLayoutElement extends PetLayoutRect {
  name: string;
}

export interface PetLayout {
  viewport_width: number;
  viewport_height: number;
  scroll_y: number;
  pet: PetLayoutRect;
  panel?: PetLayoutRect;
  elements?: PetLayoutElement[];
}

export interface PetBrainResult {
  ok: boolean;
  say: string;
  actions: PetBrainAction[];
  silent_skipped?: boolean;
  message?: string;
}

export interface PetState {
  id: string;
  character: string;
  mood: string;
  action: string;
  zone: string;
  x: number;
  y: number;
  facing: number;
  sleeping: boolean;
  quiet: boolean;
  version: number;
  updated_at: string;
}

export interface PetStatePatch {
  mood?: string;
  action?: string;
  zone?: string;
  x?: number;
  y?: number;
  facing?: number;
  sleeping?: boolean;
  quiet?: boolean;
  version?: number;
}

export interface AssistantHint {
  kind: string;
  target_type: "task" | "channel" | string;
  target_id: string;
  title: string;
  body: string;
  priority: number;
}

export interface OwnerAssistantView {
  assistant: OwnerAssistant;
  messages: AssistantMessage[];
  models: AssistantModelOption[];
  model_name?: string;
  brain_model_name?: string;
  pet_model_id?: string;
  pet_model_source?: string;
  pet_wire_model?: string;
  pet_codex_account_id?: string;
  /** Managed Claude account of a claude_native pet runtime; empty = Workspace login. */
  pet_claude_account_id?: string;
  /** Managed Antigravity account of an agy_native pet runtime; empty = Workspace login. */
  pet_agy_account_id?: string;
  pet_model_name?: string;
  pet_account_name?: string;
  /** Readable "source · model/account" description for the read-only chat field. */
  pet_model_label?: string;
  pet_model_available?: boolean;
  pet_model_unavailable_reason?: string;
  pet_workspace_id?: string;
  tools?: PetToolInfo[];
  pet_last_brain_at?: string;
  pet_next_brain_at?: string;
  pet_brain_runs?: number;
}

export interface MCPTool {
  name: string;
  description?: string;
  input_schema?: Record<string, unknown>;
}

export interface MCPServer {
  id: string;
  name: string;
  description: string;
  transport: "http" | "stdio" | string;
  url?: string;
  command?: string;
  args?: string[];
  env?: Record<string, string>;
  headers?: Record<string, string>;
  tools?: MCPTool[];
  disabled_tools?: string[];
  enabled: boolean;
  builtin: boolean;
  auto_inject?: boolean;
  health?: string;
  last_error?: string;
  last_checked_at?: string;
  created_at: string;
  updated_at: string;
}

export interface PetMarkdownEntry {
  date: string;
  content: string;
}

export interface PetLedgerSource {
  hash: string;
  lines: number[];
}

export interface PetWorkspaceDocument {
  name: string;
  content: string;
  ledger?: PetLedgerSource;
}

export interface PetApproval {
  id: string;
  task_id: string;
  kind: string;
  title: string;
  summary: string;
  reason?: string;
  risk: string;
  payload?: string;
  status: "pending" | "executing" | "approved" | "rejected" | "cancelled" | string;
  resolution?: string;
  decision_reason?: string;
  created_at: string;
  resolved_at?: string;
}

export type PetWatchState = "followed" | "unfollowed" | "ignored";

export interface PetTaskWatch {
  task_id: string;
  code: string;
  title: string;
  status: string;
  watched: boolean;
  reason: string;
  ignored: boolean;
  state?: PetWatchState;
  ignored_at?: string;
  /** The pet handed the follow-up back to the Task; notifications are separate. */
  handed_back?: boolean;
  created_at: string;
  updated_at: string;
}

export interface PetChannelHealth {
  id: string;
  name: string;
  status: string;
  effective_availability?: string;
  pending: number;
  stuck_pending: number;
  queued_pending: number;
  attempted_pending: number;
  expired_leases: number;
  oldest_pending_minutes: number;
  oldest_unattempted_minutes: number;
  oldest_queued_minutes: number;
  oldest_attempted_minutes: number;
  expired_lease_minutes: number;
  dead_letter: number;
  last_error_code?: string;
  degraded: boolean;
  note?: string;
}

export interface PetInspection {
  checked_at: string;
  version?: string;
  web_version?: string;
  started_at?: string;
  uptime_minutes?: number;
  health: string;
  tasks_total: number;
  active: number;
  waiting_user: number;
  failed: number;
  blocked: number;
  completed: number;
  pending_approvals: number;
  degraded_channels?: string[];
  degraded_channel_count: number;
  channels?: PetChannelHealth[];
  channels_total?: number;
  open_tasks: number;
  attention_tasks: number;
  note?: string;
}

export interface PetApprovalCount {
  kind: string;
  status: string;
  count: number;
}

export interface PetWorkbench {
  core: PetWorkspaceDocument[];
  worklog: PetMarkdownEntry[];
  worklog_total?: number;
  desk_approval_recommendations?: Record<string, string>;
  approvals: PetApproval[];
  approval_total?: number;
  approval_counts?: PetApprovalCount[];
  watches: PetTaskWatch[];
  task?: Task;
  channels: PetChannelHealth[];
  channel_total?: number;
  channel_note?: string;
  inspection?: PetInspection;
  /**
   * The overview grouped by who has to move (internal/app/pet_desk.go).
   * Absent on older servers or when the desk read failed; the overview then
   * falls back to the pre-desk layout.
   */
  desk?: PetDesk;
  updated_at: string;
}

export type TaskStuckOn = "self" | "owner" | "other" | "none" | "unknown";

export interface PetDeskLine {
  id: string;
  title: string;
  state: TaskLine["state"];
  step?: string;
  blocker?: string;
  who?: string;
}

export interface PetChannelMentionPreview {
  count: number;
  names?: string[];
}

/** Something waiting on the Owner (`needs_owner`) or parked for later (`later`). */
export interface PetDeskNeed {
  /** approval | question | blocked | failed | stopped; later: idea | next_step. */
  kind: string;
  approval_id?: string;
  approval_kind?: string;
  mentions?: PetChannelMentionPreview;
  risk?: string;
  task_id?: string;
  task_code?: string;
  title: string;
  questions?: string[];
  stuck_on?: TaskStuckOn;
  lines?: PetDeskLine[];
  detail?: string;
  /** RFC 3339; the Go zero time when unknown. */
  since: string;
}

/** Something moving without the Owner. */
export interface PetDeskWait {
  /** review | executing | channel | loop | line. */
  kind: string;
  task_id?: string;
  task_code?: string;
  title: string;
  /** Review task code, approval kind, channel id, ledger file (loop), or people (line). */
  on?: string;
  lines?: PetDeskLine[];
  count?: number;
  /** The next step of a loop wait. */
  detail?: string;
  /** Zero time for loop waits: the ledger files carry no time. */
  since: string;
}

export interface PetDeskRun {
  task_id: string;
  task_code?: string;
  title: string;
  status: string;
  turn_status?: string;
  detail?: string;
  hardware?: string[];
  since: string;
}

export interface PetDeskCorrection {
  at: string;
  approval_id?: string;
  kind?: string;
  title: string;
  owner_note: string;
}

export interface PetDeskStalled {
  task_id: string;
  task_code: string;
  title: string;
  line_id?: string;
  line_title?: string;
  detail?: string;
  since: string;
}

export interface PetDeskRecent {
  task_id: string;
  task_code: string;
  title: string;
  status: string;
  watched: boolean;
  ignored?: boolean;
  state?: PetWatchState;
  last_active: string;
}

export type PetDeskProgressState = "needs_owner" | "stalled" | "blocked" | "failed" | "stopped" | "waiting_others" | "running" | "idle";

export interface PetDeskProgress {
  task_id: string;
  task_code: string;
  title: string;
  project: string;
  state: PetDeskProgressState;
  who?: string;
  since: string;
  last_active: string;
  now?: string;
  next?: string;
  questions?: string[];
  error?: string;
  lines?: Omit<TaskLine, "opened_at" | "closed_at">[];
  lines_recorded: boolean;
  approval?: {id: string; kind: string; title: string; risk?: string; mentions?: PetChannelMentionPreview};
  pet_last_message?: {at: string; text: string};
  watched: boolean;
}

export interface PetDeskProgressCounts {
  needs_owner: number;
  stalled: number;
  trouble: number;
  waiting_others: number;
  running: number;
  idle: number;
}

export interface PetDesk {
  progress?: PetDeskProgress[];
  progress_total?: number;
  progress_counts?: PetDeskProgressCounts;
  needs_owner: PetDeskNeed[];
  needs_owner_total: number;
  stalled?: PetDeskStalled[];
  stalled_total?: number;
  /** Absent on older servers. */
  recent?: PetDeskRecent[] | null;
  recent_total?: number;
  later: PetDeskNeed[];
  later_total: number;
  waiting_others: PetDeskWait[];
  waiting_others_total: number;
  running: PetDeskRun[];
  running_total: number;
  corrections: PetDeskCorrection[];
  open_loops: string[];
  open_loops_total: number;
  ledger_waits_total?: number;
  open_loop_source?: PetLedgerSource;
  agenda_source?: PetLedgerSource;
  agenda: string[];
  agenda_total: number;
  /** The pet's latest finished reply; absent when it has none. */
  last_reply?: PetDeskLastReply;
}

export interface TaskLifecycleEvent {
  at: string;
  kind: string;
  title?: string;
  detail?: string;
  ref_id?: string;
  /** line_* events: the line as it stood after the change. */
  line?: {owner: string; who?: string; state: string; step?: string; blocker?: string; plan?: string};
}

export interface TaskLifecycle {
  task: {
    id: string;
    code: string;
    title: string;
    status: string;
    project: string;
    created_at: string;
    updated_at: string;
    current_goal: string;
  };
  now: {
    status: string;
    next_steps?: string[] | null;
    open_questions?: string[] | null;
    updated_at: string;
    stuck_on?: TaskStuckOn | "";
    stuck_who?: string[] | null;
    idle_since: string;
    lines_recorded: boolean;
  };
  lines?: TaskLine[] | null;
  parallel: {
    subs?: Array<{agent_id: string; title: string; status: string; started_at: string; finished_at: string}> | null;
    reviews?: Array<{task_id: string; code: string; status: string; decision: string; reason: string; decided_at: string}> | null;
  };
  timeline?: TaskLifecycleEvent[] | null;
  timeline_truncated?: boolean;
  turns?: Array<{
    id: string;
    sequence: number;
    status: string;
    started_at: string;
    finished_at: string;
    duration_seconds: number;
    summary: string;
    error: string;
  }> | null;
  turns_truncated?: boolean;
  stats: {turns: number; duration_seconds: number; tokens: number};
}

export interface PetDeskLastReply {
  /** At most 400 characters. */
  text: string;
  /** Present when the overview needs the full text beyond the short preview. */
  full_text?: string;
  finished_at: string;
  /** The tracked wake succeeded with no recorded action (a legacy reply starting with NOOP counts). */
  noop: boolean;
  /** The Turn answered a server wake; false means "the latest reply". */
  from_wake: boolean;
}

/** GET /api/v1/pet/workbench/insights: the pet's last seven days. */
export interface PetInsights {
  from: string;
  to: string;
  actions: number;
  approvals: {
    total: number;
    approved: number;
    rejected: number;
    cancelled: number;
    /** Includes approvals still being carried out. */
    pending: number;
    ideas: number;
  };
  corrections: number;
  wakes: {
    turns: number;
    noop: number;
    silent_skipped: number;
    tokens: number;
    /** "window" or "cumulative" (the pet Task's whole history). */
    token_scope: string;
  };
  /** Only with ?records=1; [] when there are none. */
  correction_history?: PetCorrectionRecord[];
  corrections_error?: string;
  /** Only with ?records=1: status counts of loops.md and agenda.md. */
  ledgers?: PetLedgerCounts[];
}

export interface PetCorrectionRecord {
  at: string;
  approval_id?: string;
  kind?: string;
  title: string;
  owner_note: string;
  /** open (not absorbed yet, within 7 days) | absorbed | expired. */
  state: string;
}

export interface PetLedgerCounts {
  name: string;
  counts: Record<string, number>;
  total: number;
}

// --- Mail resources -------------------------------------------------------

export interface MailAccountAlias {
  address: string;
  display_name?: string;
  position?: number;
}

export interface MailAccount {
  id: string;
  name: string;
  address: string;
  display_name: string;
  provider: string;
  smtp_host: string;
  smtp_port: number;
  smtp_security: string;
  smtp_username: string;
  credential_configured: boolean;
  status: "unverified" | "ok" | "error" | "disabled" | string;
  last_test_at?: string;
  last_test_error_code?: string;
  aliases?: MailAccountAlias[];
  created_at: string;
  updated_at: string;
}

export interface MailTemplate {
  id: string;
  scope: "global" | "project";
  project_id?: string;
  name: string;
  description?: string;
  mode?: "guide" | "render" | string;
  subject_template: string;
  body_text_template: string;
  body_html_template: string;
  default_to: string[];
  default_cc: string[];
  required_variables: string[];
  current_version: number;
  status: "active" | "archived" | string;
  created_at: string;
  updated_at: string;
}

export interface MailTemplateVersion {
  template_id: string;
  version: number;
  mode?: "guide" | "render" | string;
  subject_template: string;
  body_text_template: string;
  body_html_template: string;
  required_variables: string[];
  created_at: string;
}

export interface MailBinding {
  id: string;
  scope_type: "project" | "workspace" | "task";
  scope_id: string;
  account_id: string;
  default_template_id?: string;
  approval_mode: string;
  allowed_recipients: string[];
  auto_send_enabled: boolean;
  enabled: boolean;
  created_at: string;
  updated_at: string;
}

export interface MailMessage {
  id: string;
  task_id: string;
  project_id?: string;
  workspace_id?: string;
  turn_id?: string;
  agent_id?: string;
  account_id: string;
  binding_id?: string;
  template_id?: string;
  template_version: number;
  source: "agent" | "owner";
  idempotency_key: string;
  from_address: string;
  from_name?: string;
  to: string[];
  cc?: string[];
  bcc?: string[];
  reply_to?: string;
  subject: string;
  body_text?: string;
  body_html?: string;
  content_revision: number;
  approval_digest?: string;
  status: "draft" | "pending_approval" | "queued" | "sending" | "sent" | "failed" | "dead_letter" | "rejected" | "cancelled" | string;
  approved_by?: string;
  approved_at?: string;
  rejected_reason?: string;
  submitted_at?: string;
  created_at: string;
  updated_at: string;
}

export interface MailAttachment {
  id: string;
  message_id: string;
  position: number;
  source_type: "task_attachment" | "build_artifact";
  source_id: string;
  file_name: string;
  media_type: string;
  size_bytes: number;
  sha256: string;
  delivery_mode: "direct" | "link";
  disposition: "attachment" | "inline";
  link_expires_at?: string;
  link_max_downloads?: number;
  link_download_count?: number;
  link_revoked_at?: string;
  created_at: string;
}

export interface MailDelivery {
  id: string;
  message_id: string;
  generation: number;
  account_id: string;
  state: "queued" | "sending" | "sent" | "failed" | "dead_letter" | "cancelled" | string;
  attempts: number;
  available_at: string;
  smtp_phase?: string;
  message_id_header?: string;
  last_error_code?: string;
  outcome_certainty?: string;
  sent_at?: string;
  created_at: string;
  updated_at: string;
}

export interface MailDeliveryAttempt {
  id: string;
  delivery_id: string;
  attempt_no: number;
  outcome: string;
  error_code?: string;
  smtp_code?: number;
  smtp_phase?: string;
  backoff_ms?: number;
  started_at: string;
  finished_at?: string;
}

export interface BuildArtifact {
  id: string;
  task_id: string;
  label: string;
  package_name?: string;
  version?: string;
  size_bytes: number;
  sha256: string;
  storage_type: string;
  attachment_id?: string;
  registered_by?: string;
  created_at: string;
}

export interface TaskMailAccount {
  account_id: string;
  binding_id: string;
  binding_scope: "task" | "workspace" | "project" | string;
  from_address: string;
  display_name: string;
  aliases: string[];
  credential_configured: boolean;
  status: string;
  default_template_id?: string;
  approval_mode?: string;
  allowed_recipients?: string[];
}

export interface MailMessageCard {
  message: MailMessage;
  attachments: MailAttachment[];
  deliveries: MailDelivery[];
}

export interface TaskMailOptions {
  ok: boolean;
  task_id: string;
  accounts: TaskMailAccount[];
  templates: MailTemplate[];
  attachments: Attachment[];
  build_artifacts: BuildArtifact[];
  messages: MailMessageCard[];
}

export interface KnowledgeVaultLibrary {
  id: string;
  kind: "global" | "project" | "archive" | "orphan" | string;
  name: string;
  project_id?: string;
  // The vault index entry ID of this library's index document. Channel grants
  // must store this value; `id` is only the picker key.
  root_id?: string;
  count: number;
}

export interface KnowledgeVaultLibraries {
  ok: boolean;
  enabled: boolean;
  vault_ready: boolean;
  index_ready: boolean;
  vault_name?: string;
  obsidian_vault?: string;
  obsidian_ready: boolean;
  vault_path?: string;
  libraries: KnowledgeVaultLibrary[];
  projects: KnowledgeVaultLibrary[];
  archives?: KnowledgeVaultLibrary[];
  orphans?: number;
  rebuilt_at?: string;
  warning?: string;
}

// Phase 3 runtime switch and status. "configured" is server-side only; the Web
// UI distinguishes the source (database vs startup env/flags).
export type KnowledgeVaultReadinessStatus = "ready" | "degraded" | "needs_migration" | "needs_rebuild" | "error";

export interface KnowledgeVaultReadinessCheck {
  id: string;
  status: "ok" | "warn" | "fail";
  message?: string;
}

export interface KnowledgeVaultReadiness {
  status: KnowledgeVaultReadinessStatus;
  can_enable: boolean;
  default_enabled: boolean;
  switch_visible: boolean;
  // False once the instance has committed to the vault: the switch is lock-on
  // and the backend rejects a direct API rollback to legacy knowledge.
  rollback_allowed: boolean;
  message?: string;
  missing?: string[];
  checks: KnowledgeVaultReadinessCheck[];
  unbound_projects?: string[];
}

export interface KnowledgeVaultLegacyInventory {
  entries: number;
  skills: number;
  skill_packages: number;
}

export interface KnowledgeVaultAutoSyncStatus {
  enabled: boolean;
  running: boolean;
  paused: boolean;
  pause_reason?: string;
  conflict: boolean;
  conflict_detail?: string;
  last_sync_at?: string;
  last_commit_at?: string;
  last_commit?: string;
  last_error?: string;
  warning?: string;
  pending: number;
  pending_known?: boolean;
  preflight_stage?: "worktree" | "pending_changes" | "line_endings" | string;
  blocked: number;
  blocked_files?: {path: string; reason: string}[];
  failures?: number;
  next_retry_at?: string;
  preflight_done: boolean;
}

export interface KnowledgeVaultSettings {
  enabled: boolean;
  source: "database" | "startup";
  vault_ready: boolean;
  vault_initialized: boolean;
  can_import_over_bootstrap?: boolean;
  vault_writable?: boolean;
  index_ready: boolean;
  index_writable?: boolean;
  index_stale?: boolean;
  index_error?: string;
  index_warnings?: number;
  vault_name?: string;
  vault_path: string;
  index_path: string;
  entry_count: number;
  rebuilt_at?: string;
  warning?: string;
  project_bindings?: Record<string, string>;
  readiness: KnowledgeVaultReadiness;
  legacy: KnowledgeVaultLegacyInventory;
  configured: boolean;
  auto_sync?: KnowledgeVaultAutoSyncStatus;
  import_source?: string;
  migration_verified_at?: string;
  import_verified_at?: string;
  last_backup_path?: string;
  settings_updated_at?: string;
}

export interface KnowledgeVaultMigrationReport {
  source: string;
  vault_path: string;
  database_path: string;
  backup_path: string;
  source_entries: number;
  exported_entries: number;
  indexed_entries: number;
  verified_entries: number;
  titles_verified: number;
  hashes_verified: number;
  sampled_entries?: string[];
  source_skills: number;
  exported_skills: number;
  verified_skills: number;
  warnings?: string[];
  verified_at: string;
}

export interface KnowledgeVaultImportReport {
  source: string;
  kind: "local" | "git";
  source_path?: string;
  remote?: string;
  branch?: string;
  vault_path: string;
  imported_files: number;
  project_count: number;
  unbound_projects?: string[];
  indexed_entries: number;
  warnings?: string[];
  verified_at: string;
}

export interface KnowledgeVaultSettingsResponse {
  ok: boolean;
  settings: KnowledgeVaultSettings;
}

export interface KnowledgeVaultMigrationResponse extends KnowledgeVaultSettingsResponse {
  migration: KnowledgeVaultMigrationReport;
}

export interface KnowledgeVaultImportResponse extends KnowledgeVaultSettingsResponse {
  import: KnowledgeVaultImportReport;
}

export interface KnowledgeVaultRebuildReport {
  vault_path: string;
  index_path: string;
  entries: number;
  global: number;
  projects: number;
  archives: number;
  orphans: number;
  tags: number;
  links: number;
  warnings?: string[];
  skipped: number;
  rebuilt_at: string;
}

export interface KnowledgeVaultInitResponse extends KnowledgeVaultSettingsResponse {
  created: string[];
  skipped?: string[];
  samples: number;
  rebuild: KnowledgeVaultRebuildReport;
}

export interface KnowledgeVaultRebuildResponse extends KnowledgeVaultSettingsResponse {
  rebuild: KnowledgeVaultRebuildReport;
}

export interface KnowledgeVaultGitStatus {
  available: boolean;
  initialized: boolean;
  branch: string;
  current_branch?: string;
  remote?: string;
  /** Full SSH remote (user/host/path only) for the authenticated settings page. */
  remote_full?: string;
  remote_set: boolean;
  clean: boolean;
  changed: number;
  tracking: boolean;
  ahead: number;
  behind: number;
  has_commits: boolean;
  last_commit?: string;
  last_commit_message?: string;
  last_commit_at?: string;
  last_sync_at?: string;
}

export interface KnowledgeVaultGitResponse {
  ok: boolean;
  git: KnowledgeVaultGitStatus;
  message?: string;
  created?: boolean;
}

export interface KnowledgeVaultTreeNode {
  id: string;
  title: string;
  path: string;
  type: string;
  status: string;
  scope: string;
  project_id?: string;
  updated?: string;
  is_index: boolean;
  system: boolean;
  // Set by the Web tree builder for directory rows: the folder has its own
  // index.md document and clicking the row opens it. Never sent by the API.
  has_index?: boolean;
  children?: KnowledgeVaultTreeNode[];
}

export interface KnowledgeVaultTree {
  ok: boolean;
  enabled: boolean;
  index_ready: boolean;
  library: string;
  project_id?: string;
  count: number;
  nodes: KnowledgeVaultTreeNode[];
  warning?: string;
}

export interface KnowledgeVaultFileEntry {
  name: string;
  path: string;
  absolute_path: string;
  is_dir: boolean;
  size: number;
  modified?: string;
  kind: string;
}

export interface KnowledgeVaultFileList {
  ok: boolean;
  path: string;
  count: number;
  entries: KnowledgeVaultFileEntry[];
}

export interface KnowledgeVaultFile {
  path: string;
  absolute_path: string;
  name: string;
  title?: string;
  kind: string;
  content: string;
  size: number;
  modified_at?: string;
}

export interface KnowledgeVaultFileResponse {
  ok: boolean;
  file: KnowledgeVaultFile;
}

export interface KnowledgeVaultOpenInfo {
  ok: boolean;
  open_available: boolean;
  vault_path: string;
}

export interface KnowledgeVaultOutlineItem {
  level: number;
  text: string;
  slug: string;
}

export interface KnowledgeVaultBacklink {
  id: string;
  title: string;
  path: string;
}

export interface KnowledgeVaultSpaceHealth {
  scope: string;
  project_id?: string;
  name: string;
  source: string;
  entries: number;
  pending: number;
  helped: number;
  helped_known: boolean;
  error?: string;
}

export interface KnowledgeVaultPending {
  id: string;
  title: string;
  scope: string;
  project_id?: string;
  space: string;
  /** stale | wrong. */
  status: "stale" | "wrong";
  helped_count: number;
  source: "legacy" | "vault";
}

export interface KnowledgeVaultHealth {
  ok: boolean;
  entries: number;
  pending: number;
  helped: number;
  /** Some space could not report helped feedback; helped covers the rest. */
  helped_partial: boolean;
  spaces: KnowledgeVaultSpaceHealth[];
  pending_items: KnowledgeVaultPending[];
  inbox: number;
  failed: number;
  projects: number;
  elapsed_ms: number;
}

export interface KnowledgeVaultDoc {
  id: string;
  built_in?: boolean;
  helped_count: number;
  title: string;
  path: string;
  relative_path: string;
  absolute_path: string;
  scope: string;
  project_id?: string;
  library_id: string;
  library_name: string;
  type: string;
  legacy_type?: string;
  status: string;
  body: string;
  tags?: string[];
  updated?: string;
  created?: string;
  modified_at?: string;
  is_index: boolean;
  system: boolean;
  warning?: string;
  outline: KnowledgeVaultOutlineItem[];
  backlinks: KnowledgeVaultBacklink[];
  obsidian_vault?: string;
  obsidian_ready: boolean;
  obsidian_file?: string;
  vault_path?: string;
}

export interface KnowledgeVaultDiffLine {
  kind: "hunk" | "context" | "add" | "remove";
  text: string;
  old_no: number;
  new_no: number;
  old_start?: number;
  old_lines?: number;
  new_start?: number;
  new_lines?: number;
}

export interface KnowledgeVaultDocDiff {
  available: boolean;
  reason?: string;
  baseline?: string;
  commit?: string;
  committed_at?: string;
  truncated: boolean;
  added: number;
  removed: number;
  lines: KnowledgeVaultDiffLine[];
}

export interface KnowledgeVaultDiffResponse {
  ok: boolean;
  enabled: boolean;
  diff: KnowledgeVaultDocDiff;
}

export interface KnowledgeVaultSearchResult {
  id: string;
  built_in?: boolean;
  title: string;
  path: string;
  type: string;
  scope: string;
  project_id?: string;
  status: string;
  tags?: string[];
  snippet?: string;
  updated?: string;
  archive?: boolean;
}

export interface KnowledgeVaultSearch {
  ok: boolean;
  enabled: boolean;
  index_ready: boolean;
  results: KnowledgeVaultSearchResult[];
  warning?: string;
}

export interface KnowledgeVaultRecentItem {
  id: string;
  title: string;
  path: string;
  type: string;
  status: string;
  scope: string;
  project_id?: string;
  library_id: string;
  library: string;
  updated?: string;
  modified_at: string;
  changed_at?: string;
  content_changed?: boolean;
  change_kind?: "uncommitted" | "committed" | "none" | "unknown";
  last_commit_at?: string;
}

export interface KnowledgeVaultRecent {
  ok: boolean;
  enabled: boolean;
  index_ready: boolean;
  items: KnowledgeVaultRecentItem[];
}

export interface KnowledgeVaultInboxCount {
  library_id: string;
  library: string;
  project_id?: string;
  count: number;
}

export interface KnowledgeVaultInbox {
  ok: boolean;
  enabled: boolean;
  index_ready: boolean;
  count: number;
  counts: KnowledgeVaultInboxCount[];
  items: KnowledgeVaultRecentItem[];
}

export interface KnowledgeVaultSkill {
  // Stable preference identity. It is scope+slug based and does not change when
  // the project's vault library is renamed.
  key: string;
  id: string;
  slug: string;
  name: string;
  scope: string;
  project_id?: string;
  library: string;
  // Authoritative AHA2 project name for project/archive skills. Global skills
  // leave it empty and keep the plain "全局" scope label.
  project_name?: string;
  description?: string;
  version: number;
  status: string;
  enabled: boolean;
  file_count: number;
  files?: string[];
  relative_path: string;
  absolute_path: string;
  open_path: string;
  source: "vault";
  auto_attach: boolean;
  // Effective means the preference would actually pre-select the skill for new
  // tasks: runtime read on, index ready, project bound, and global confirmation
  // recorded.
  auto_attach_effective: boolean;
  auto_attach_confirmed: boolean;
  can_update: boolean;
  project_bound: boolean;
  unavailable_reason?: "" | "runtime_read_off" | "index_not_ready" | "project_not_bound" | "archive_read_only";
}

export interface KnowledgeVaultSkills {
  ok: boolean;
  enabled: boolean;
  index_ready: boolean;
  runtime_read: boolean;
  bound_project_ids: string[];
  skills: KnowledgeVaultSkill[];
}
