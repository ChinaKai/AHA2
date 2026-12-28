package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

type databaseCategoryDef struct {
	id, key, safety, cleanup string
	tables                   []string
}

// databaseCatalog groups every table into the A-K categories of the data
// management page (pet-lab/database-catalog.md, 2026-11-07). Each table is
// listed once: channel_source_events belongs to channels, pet_events to the
// pet and mail_attachments to mail, so category totals never double count.
// Tables missing here are reported under "other" as read-only.
var databaseCatalog = []databaseCategoryDef{
	{"A", "tasks", domain.DatabaseSafetyKeep, "", []string{
		"tasks", "task_agents", "task_rounds", "turns", "pending_turn_replies", "task_goal_events", "task_line_events", "task_memory",
		"task_permission_requests", "task_delete_jobs", "collaboration_batches", "collaboration_events",
		"collaboration_members", "agent_session_handoffs", "runtime_config_snapshots", "backend_sessions", "backend_session_usage", "task_usage_versions",
	}},
	{"B", "conversation", domain.DatabaseSafetyPreviewPurge, domain.DatabaseCleanupConversation, []string{
		"conversation_items", "messages", "events", "audit_events", "agent_inbox",
	}},
	{"C", "hardware", domain.DatabaseSafetyPreviewPurge, domain.DatabaseCleanupHardwareIO, []string{
		"hardware_io", "hardware_resources", "hardware_groups", "task_hardware_bindings",
	}},
	{"D", "sync", domain.DatabaseSafetyRetire, "", []string{
		"sync_remote_task_objects", "sync_applied", "sync_tombstones", "sync_conflicts",
		"sync_outbox", "sync_history_changes", "sync_native_aliases", "sync_agy_recovery", "sync_agy_candidates", "sync_settings", "sync_state", "retired_workspace_mirrors",
	}},
	{"E", "channels", domain.DatabaseSafetyReadOnly, "", []string{
		"channel_instances", "channel_conversations", "channel_conversation_members", "channel_endpoints",
		"channel_identity_links", "channel_inbox_dedup", "channel_delivery_outbox", "channel_delivery_attempts",
		"channel_source_events", "pending_channel_projections", "channel_plugins", "channel_plugin_commands", "channel_service_capabilities",
		"channel_sessions", "channel_subscriptions", "channel_task_contacts", "channel_task_routes",
		"channel_onboarding_sessions", "channel_pending_actions", "channel_knowledge_grants",
		"channel_knowledge_policies", "channel_handoffs",
		"channel_group_listening", "channel_group_receipts", "channel_topic_turns", "channel_feishu_groups",
		"channel_feishu_webhooks", "channel_feishu_quota", "channel_feishu_hook_rate",
		"channel_feishu_topics", "channel_feishu_topic_revocations", "channel_group_access",
	}},
	{"F", "mail", domain.DatabaseSafetyKeep, "", []string{
		"mail_accounts", "mail_account_aliases", "mail_templates", "mail_template_versions", "mail_bindings",
		"mail_messages", "mail_attachments", "mail_deliveries", "mail_delivery_attempts",
	}},
	{"G", "knowledge", domain.DatabaseSafetyKeep, "", []string{
		"knowledge_entries", "knowledge_libraries", "knowledge_proposals", "knowledge_review_settings",
		"knowledge_vault_helped_counts", "knowledge_vault_helped_keys",
		"project_knowledge_bindings", "knowledge_bindings", "knowledge_global_bindings", "skills", "prompt_template_overrides",
	}},
	{"H", "settings", domain.DatabaseSafetyKeep, "", []string{
		"models", "providers", "env_groups", "codex_accounts", "agy_accounts", "claude_accounts", "agy_local_usage", "backend_settings", "agent_api_settings",
		"general_settings", "security_settings", "network_settings", "proxy_settings", "mcp_servers",
		"data_retention_settings", "knowledge_vault_settings", "vault_skill_preferences", "model_cooldowns",
	}},
	{"I", "pet", domain.DatabaseSafetyKeep, "", []string{
		"owner_assistants", "pet_states", "pet_approvals", "pet_events", "pet_task_watches", "pet_navigation_actions",
		"pet_code_reviews", "pet_work_items", "pet_work_events", "pet_work_wakes", "pet_work_rechecks", "pet_task_handbacks",
	}},
	{"J", "attachments", domain.DatabaseSafetyReadOnly, "", []string{
		"attachments", "build_artifacts",
	}},
	{"K", "metadata", domain.DatabaseSafetyKeep, "", []string{
		"projects", "workspaces", "product_lines", "owners", "sessions", "schema_migrations",
		"sqlite_sequence", "assistant_messages", "assistant_hint_dismissals",
		"browser_profiles", "browser_sessions", "browser_task_grants", "browser_tabs", "browser_task_auto_open",
		"onboarding_creates",
	}},
}

// exactCountLimit is the largest rowid span for which DatabaseStats runs an
// exact COUNT(*); larger tables report the span. COUNT(*) reads every leaf
// page, so the limit keeps tables with large rows (conversation_items, events)
// off the page load path. hardware_io is never counted: on the production
// database a full COUNT(*) over its ~12M rows takes minutes.
const exactCountLimit = 50_000

// databaseStatsTTL is how long collected table estimates are reused. The
// page's refresh button and a cleanup both force a new collection.
const databaseStatsTTL = 5 * time.Minute

type databaseStatsCache struct {
	mu    sync.Mutex
	stats *domain.DatabaseStats
}

// statSampleRows is how many rows are read to estimate the average row size.
const statSampleRows = 500

// hardwareIOPurgeMu keeps manual cleanups from overlapping. A second request
// is reported as skipped instead of queueing behind the first.
// hardware_io purge lock. Conversation cleanup uses its own lock so a long
// conversation run does not block a hardware terminal purge.
var hardwareIOPurgeMu sync.Mutex

// conversationPurgeMu keeps manual conversation cleanups from overlapping.
var conversationPurgeMu sync.Mutex

// databaseMaintenanceGate lets a future exclusive maintenance operation exclude
// the B/C cleanups. Purges take a read lock so they may run together; a writer
// takes the write lock (offline compaction itself runs with the service
// stopped, so it does not use this gate).
var databaseMaintenanceGate sync.RWMutex

// purgeProgressTracker holds the last/happening cleanup snapshot per kind. The
// purge methods stay synchronous; this only mirrors their phase and counters
// for the Web's progress poll. The zero value is ready to use.
type purgeProgressTracker struct {
	mu     sync.Mutex
	states map[string]domain.DatabasePurgeProgress
}

// beginPurgeProgress marks a cleanup as running. It is called only after the
// purge lock is held, so a rejected overlapping request never overwrites the
// progress of the run that is actually deleting rows.
func (s *Store) beginPurgeProgress(kind string) {
	now := time.Now().UTC()
	s.purgeProgress.mu.Lock()
	defer s.purgeProgress.mu.Unlock()
	if s.purgeProgress.states == nil {
		s.purgeProgress.states = make(map[string]domain.DatabasePurgeProgress)
	}
	s.purgeProgress.states[kind] = domain.DatabasePurgeProgress{
		Kind: kind, Running: true, Phase: domain.DatabasePurgePhasePreparing,
		StartedAt: now, UpdatedAt: now,
	}
}

func (s *Store) updatePurgeProgress(kind string, update func(*domain.DatabasePurgeProgress)) {
	s.purgeProgress.mu.Lock()
	defer s.purgeProgress.mu.Unlock()
	state, ok := s.purgeProgress.states[kind]
	if !ok {
		return
	}
	update(&state)
	state.UpdatedAt = time.Now().UTC()
	s.purgeProgress.states[kind] = state
}

// finishPurgeProgress records the terminal state. DurationMS is measured from
// the run start so the Web can show the total even after the HTTP response is
// lost.
func (s *Store) finishPurgeProgress(kind, phase, skipReason, errorMessage string, plannedRows, deletedRows int64, batches int) {
	s.purgeProgress.mu.Lock()
	defer s.purgeProgress.mu.Unlock()
	state := s.purgeProgress.states[kind]
	now := time.Now().UTC()
	state.Kind = kind
	state.Running = false
	state.Phase = phase
	state.PlannedRows = plannedRows
	state.DeletedRows = deletedRows
	state.Batches = batches
	state.SkipReason = skipReason
	state.Error = errorMessage
	state.UpdatedAt = now
	if !state.StartedAt.IsZero() {
		state.DurationMS = now.Sub(state.StartedAt).Milliseconds()
	}
	if s.purgeProgress.states == nil {
		s.purgeProgress.states = make(map[string]domain.DatabasePurgeProgress)
	}
	s.purgeProgress.states[kind] = state
}

// PurgeProgress returns the current snapshot. A running run reports the elapsed
// time up to now instead of the last batch update.
func (s *Store) PurgeProgress(kind string) domain.DatabasePurgeProgress {
	s.purgeProgress.mu.Lock()
	defer s.purgeProgress.mu.Unlock()
	state, ok := s.purgeProgress.states[kind]
	if !ok {
		return domain.DatabasePurgeProgress{Kind: kind, Phase: domain.DatabasePurgePhaseIdle}
	}
	if state.Running && !state.StartedAt.IsZero() {
		state.DurationMS = time.Since(state.StartedAt).Milliseconds()
	}
	return state
}

// databasePurgeBackup snapshots a file-backed database before a B/C cleanup
// deletes rows. If the backup fails the cleanup aborts without deleting
// anything. Only the newest safety snapshot per category is kept so repeated
// cleanups cannot fill the disk with full copies. Tests override the function
// to exercise the abort path.
var databasePurgeBackup = func(ctx context.Context, s *Store, category string) (string, error) {
	prefix := "database-cleanup-" + category
	path, err := s.backupDatabaseTo(ctx, prefix)
	if err != nil {
		return "", err
	}
	s.pruneOldCleanupBackups(prefix, path)
	return path, nil
}

func (s *Store) HardwareIORetentionSettings(ctx context.Context) (domain.HardwareIORetentionSettings, error) {
	item := domain.DefaultHardwareIORetentionSettings()
	var updatedAt string
	err := s.db.QueryRowContext(ctx, `
		SELECT hardware_io_retention_days,hardware_io_max_delete_rows,updated_at
		FROM data_retention_settings WHERE id=1`).
		Scan(&item.RetentionDays, &item.MaxDeleteRows, &updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.DefaultHardwareIORetentionSettings(), nil
	}
	if err != nil {
		return domain.HardwareIORetentionSettings{}, err
	}
	item.UpdatedAt = parseTime(updatedAt)
	return item, nil
}

func (s *Store) UpdateHardwareIORetentionSettings(ctx context.Context, item domain.HardwareIORetentionSettings) (domain.HardwareIORetentionSettings, error) {
	if err := item.Validate(); err != nil {
		return domain.HardwareIORetentionSettings{}, err
	}
	if item.UpdatedAt.IsZero() {
		item.UpdatedAt = time.Now().UTC()
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO data_retention_settings(id,hardware_io_retention_days,hardware_io_max_delete_rows,updated_at)
		VALUES(1,?,?,?)
		ON CONFLICT(id) DO UPDATE SET
			hardware_io_retention_days=excluded.hardware_io_retention_days,
			hardware_io_max_delete_rows=excluded.hardware_io_max_delete_rows,
			updated_at=excluded.updated_at`,
		item.RetentionDays, item.MaxDeleteRows, timeString(item.UpdatedAt),
	)
	return item, err
}

// ConversationRetentionSettings reads the B-category cleanup settings. The
// row is shared with the hardware_io settings; a missing row reads as defaults.
func (s *Store) ConversationRetentionSettings(ctx context.Context) (domain.ConversationRetentionSettings, error) {
	item := domain.DefaultConversationRetentionSettings()
	var updatedAt string
	var purgeTool, purgeUpdate int
	err := s.db.QueryRowContext(ctx, `
		SELECT conversation_retention_days,conversation_purge_tool,conversation_purge_update,updated_at
		FROM data_retention_settings WHERE id=1`).
		Scan(&item.RetentionDays, &purgeTool, &purgeUpdate, &updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.DefaultConversationRetentionSettings(), nil
	}
	if err != nil {
		return domain.ConversationRetentionSettings{}, err
	}
	item.PurgeTool, item.PurgeUpdate = purgeTool != 0, purgeUpdate != 0
	item.UpdatedAt = parseTime(updatedAt)
	return item, nil
}

func (s *Store) UpdateConversationRetentionSettings(ctx context.Context, item domain.ConversationRetentionSettings) (domain.ConversationRetentionSettings, error) {
	if err := item.Validate(); err != nil {
		return domain.ConversationRetentionSettings{}, err
	}
	if item.UpdatedAt.IsZero() {
		item.UpdatedAt = time.Now().UTC()
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO data_retention_settings(
			id,hardware_io_retention_days,hardware_io_max_delete_rows,
			conversation_retention_days,conversation_purge_tool,conversation_purge_update,updated_at
		) VALUES(1,?,?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET
			conversation_retention_days=excluded.conversation_retention_days,
			conversation_purge_tool=excluded.conversation_purge_tool,
			conversation_purge_update=excluded.conversation_purge_update,
			updated_at=excluded.updated_at`,
		domain.HardwareIORetentionDefaultDays, domain.HardwareIOPurgeDefaultRows,
		item.RetentionDays, boolInt(item.PurgeTool), boolInt(item.PurgeUpdate), timeString(item.UpdatedAt),
	)
	return item, err
}

// conversationPurgeCategories maps the settings to the conversation_item
// categories in scope. It also defines the update-kind allowlist: only agent
// progress updates are eligible, never channel cards, orchestration routes,
// collaboration results or a sub-agent's result (agent_result).
func conversationPurgeCategories(settings domain.ConversationRetentionSettings) []string {
	categories := make([]string, 0, 2)
	if settings.PurgeTool {
		categories = append(categories, "tool")
	}
	if settings.PurgeUpdate {
		categories = append(categories, "update")
	}
	return categories
}

// conversationPurgeUpdateKinds are the update kinds that are pure agent
// progress. Channel status cards, mail cards, orchestration dispatches,
// collaboration routes and agent_result are deliberately excluded because the
// first version only opens "agent update" history, not routing state.
var conversationPurgeUpdateKinds = []string{
	"agent_progress", "agent_reasoning_update", "agent_message_update",
	"agent_stalled", "agent_stalled_heartbeat", "agent_resumed",
	"agent_retry", "turn_duration",
}

// conversationPurgeScope is the shared WHERE clause of the plan count, the
// batch selection and the batch delete. Every protection lives here so the
// preview and the deletion cannot drift:
//   - only terminal tasks (completed, failed, cancelled) and terminal turns;
//   - never a task with a pending permission request;
//   - never an item an attachment points at;
//   - never category chat (the final replies), error or mail items;
//   - only the explicit agent-progress update kinds when update is enabled.
func conversationPurgeScope(settings domain.ConversationRetentionSettings, cutoffKey string) (string, []any) {
	categories := conversationPurgeCategories(settings)
	placeholders := strings.TrimRight(strings.Repeat("?,", len(categories)), ",")
	updateKinds := strings.TrimRight(strings.Repeat("?,", len(conversationPurgeUpdateKinds)), ",")
	args := make([]any, 0, len(categories)+1+len(conversationPurgeUpdateKinds))
	for _, category := range categories {
		args = append(args, category)
	}
	// The category IN list uses idx_conversation_items_cleanup. When updates
	// are in scope, only the agent-progress kinds are accepted; tool items are
	// always accepted.
	scope := `c.category IN (` + placeholders + `)`
	if settings.PurgeUpdate {
		scope += ` AND (c.category='tool' OR c.kind IN (` + updateKinds + `))`
		for _, kind := range conversationPurgeUpdateKinds {
			args = append(args, kind)
		}
	}
	args = append(args, cutoffKey)
	scope += `
		AND substr(c.created_at,1,19)<?
		AND t.status IN ('completed','failed','cancelled')
		AND (c.turn_id='' OR tn.id IS NULL OR tn.status IN ('succeeded','failed','interrupted','blocked'))
		AND NOT EXISTS (SELECT 1 FROM task_permission_requests r WHERE r.task_id=c.task_id AND r.status='pending')
		AND NOT EXISTS (
			SELECT 1 FROM pet_approvals pa
			WHERE pa.status IN ('pending','executing')
				AND (
					pa.task_id=c.task_id
					OR json_extract(CASE WHEN json_valid(pa.payload_json) THEN pa.payload_json ELSE '{}' END,'$.task_id')=c.task_id
				)
		)
		AND NOT EXISTS (SELECT 1 FROM attachments a WHERE a.task_id=c.task_id AND a.message_id=c.id)`
	return scope, args
}

// ConversationPurgePlan computes what one manual cleanup would delete. The
// count is exact for the whole eligible set; the plan reports every eligible
// row as one run because execution batches internally.
func (s *Store) ConversationPurgePlan(ctx context.Context, settings domain.ConversationRetentionSettings, now time.Time) (domain.ConversationPurgePlan, error) {
	if err := settings.Validate(); err != nil {
		return domain.ConversationPurgePlan{}, err
	}
	plan := domain.ConversationPurgePlan{
		RetentionDays: settings.RetentionDays,
		PurgeTool:     settings.PurgeTool,
		PurgeUpdate:   settings.PurgeUpdate,
		Categories:    conversationPurgeCategories(settings),
		Cutoff:        now.UTC().Add(-time.Duration(settings.RetentionDays) * 24 * time.Hour).Truncate(time.Second),
	}
	scope, args := conversationPurgeScope(settings, retentionCutoffKey(plan.Cutoff))
	var hasRows int
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM conversation_items LIMIT 1)`).
		Scan(&hasRows); err != nil {
		return plan, fmt.Errorf("probe conversation_items: %w", err)
	}
	if hasRows == 0 {
		plan.SkipReason = domain.ConversationPurgeSkipEmpty
		return plan, nil
	}
	base := ` FROM conversation_items c
		JOIN tasks t ON t.id=c.task_id
		LEFT JOIN turns tn ON tn.id=c.turn_id AND c.turn_id<>''
		WHERE ` + scope
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*),COUNT(DISTINCT c.task_id)`+base, args...).
		Scan(&plan.EligibleRows, &plan.TasksAffected); err != nil {
		return plan, fmt.Errorf("count eligible conversation items: %w", err)
	}
	if plan.EligibleRows == 0 {
		plan.SkipReason = domain.ConversationPurgeSkipNothingEligible
		return plan, nil
	}
	plan.RunRows = plan.EligibleRows
	columns, err := s.tableColumns(ctx, "conversation_items")
	if err != nil {
		return plan, err
	}
	if len(columns) > 0 {
		sampleArgs := append(append([]any{}, args...), statSampleRows*4)
		if err := s.db.QueryRowContext(ctx, `SELECT IFNULL(CAST(AVG(row_bytes) AS INTEGER),0) FROM (
			SELECT `+rowBytesExpressionFor("c", columns)+` AS row_bytes`+base+`
			ORDER BY c.sequence LIMIT ?)`, sampleArgs...).Scan(&plan.AvgRowBytes); err != nil {
			return plan, fmt.Errorf("sample conversation items: %w", err)
		}
	}
	plan.RunBytesEstimate = plan.AvgRowBytes * plan.RunRows
	return plan, nil
}

// PurgeConversationItems deletes eligible conversation_items in sequence
// batches of domain.ConversationPurgeBatchRows. Each batch is a short
// statement so the write lock is released between batches. Only
// conversation_items is touched; messages, events, audit_events, agent_inbox,
// attachments, knowledge and channel tables are never written. A canceled
// context stops after the current batch and reports a partial result.
func (s *Store) PurgeConversationItems(ctx context.Context, settings domain.ConversationRetentionSettings, now time.Time) (result domain.ConversationPurgeResult, err error) {
	started := time.Now()
	result = domain.ConversationPurgeResult{BatchSize: domain.ConversationPurgeBatchRows}
	if err = settings.Validate(); err != nil {
		return result, err
	}
	if !conversationPurgeMu.TryLock() {
		result.SkipReason = domain.ConversationPurgeSkipAlreadyRunning
		return result, nil
	}
	defer conversationPurgeMu.Unlock()
	if !databaseMaintenanceGate.TryRLock() {
		result.SkipReason = domain.ConversationPurgeSkipAlreadyRunning
		result.DurationMS = time.Since(started).Milliseconds()
		return result, nil
	}
	defer databaseMaintenanceGate.RUnlock()
	s.beginPurgeProgress(domain.DatabasePurgeKindConversation)
	defer func() {
		phase := domain.DatabasePurgePhaseDone
		errorMessage := ""
		switch {
		case err != nil:
			phase = domain.DatabasePurgePhaseFailed
			errorMessage = err.Error()
		case result.SkipReason != "" && result.DeletedRows == 0:
			phase = domain.DatabasePurgePhaseSkipped
		}
		s.finishPurgeProgress(domain.DatabasePurgeKindConversation, phase, result.SkipReason, errorMessage,
			result.Plan.RunRows, result.DeletedRows, result.Batches)
	}()
	plan, err := s.ConversationPurgePlan(ctx, settings, now)
	result.Plan = plan
	if err != nil {
		return result, err
	}
	if plan.SkipReason != "" {
		result.SkipReason = plan.SkipReason
		result.DurationMS = time.Since(started).Milliseconds()
		return result, nil
	}
	s.updatePurgeProgress(domain.DatabasePurgeKindConversation, func(progress *domain.DatabasePurgeProgress) {
		progress.Phase = domain.DatabasePurgePhaseBackup
		progress.PlannedRows = plan.RunRows
	})
	backupPath, err := databasePurgeBackup(ctx, s, "conversation")
	if err != nil {
		result.DurationMS = time.Since(started).Milliseconds()
		return result, fmt.Errorf("backup before conversation cleanup: %w", err)
	}
	result.BackupPath = backupPath
	s.updatePurgeProgress(domain.DatabasePurgeKindConversation, func(progress *domain.DatabasePurgeProgress) {
		progress.Phase = domain.DatabasePurgePhaseDeleting
		progress.PlannedRows = plan.RunRows
	})
	scope, args := conversationPurgeScope(settings, retentionCutoffKey(plan.Cutoff))
	batchArgs := append(append([]any{}, args...), domain.ConversationPurgeBatchRows)
	deleteQuery := `DELETE FROM conversation_items WHERE sequence IN (
		SELECT c.sequence FROM conversation_items c
		JOIN tasks t ON t.id=c.task_id
		LEFT JOIN turns tn ON tn.id=c.turn_id AND c.turn_id<>''
		WHERE ` + scope + `
		ORDER BY c.sequence LIMIT ?)`
	for {
		if ctx.Err() != nil {
			result.Partial = true
			result.SkipReason = domain.ConversationPurgeSkipCanceled
			break
		}
		deleted, execErr := s.db.ExecContext(ctx, deleteQuery, batchArgs...)
		if execErr != nil {
			if ctx.Err() != nil {
				result.Partial = true
				result.SkipReason = domain.ConversationPurgeSkipCanceled
				break
			}
			result.Partial = true
			result.DurationMS = time.Since(started).Milliseconds()
			return result, fmt.Errorf("delete conversation_items batch: %w", execErr)
		}
		count, _ := deleted.RowsAffected()
		result.DeletedRows += count
		result.Batches++
		s.updatePurgeProgress(domain.DatabasePurgeKindConversation, func(progress *domain.DatabasePurgeProgress) {
			progress.DeletedRows = result.DeletedRows
			progress.Batches = result.Batches
		})
		if count < int64(domain.ConversationPurgeBatchRows) {
			break
		}
	}
	result.DurationMS = time.Since(started).Milliseconds()
	return result, nil
}

// databaseStatsTTL and refresh is false. The retention settings are always
// read fresh so a saved change shows immediately.
func (s *Store) DatabaseStats(ctx context.Context, refresh bool) (domain.DatabaseStats, error) {
	cache := &s.databaseStats
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if !refresh && cache.stats != nil && time.Since(cache.stats.CollectedAt) < databaseStatsTTL {
		stats := *cache.stats
		retention, err := s.HardwareIORetentionSettings(ctx)
		if err != nil {
			return domain.DatabaseStats{}, err
		}
		conversation, err := s.ConversationRetentionSettings(ctx)
		if err != nil {
			return domain.DatabaseStats{}, err
		}
		stats.Retention = retention
		stats.Conversation = conversation
		stats.Cached = true
		stats.HardwareIOFiles = s.hardwareIOFileStatsOrNil()
		return stats, nil
	}
	stats, err := s.collectDatabaseStats(ctx)
	if err != nil {
		return domain.DatabaseStats{}, err
	}
	cache.stats = &stats
	stats.HardwareIOFiles = s.hardwareIOFileStatsOrNil()
	return stats, nil
}

// hardwareIOFileStatsOrNil reads the in-memory file index on every call so
// the page always shows the current files; a failure only hides the line.
func (s *Store) hardwareIOFileStatsOrNil() *domain.HardwareIOFileStats {
	stats, err := s.HardwareIOFileStats()
	if err != nil {
		return nil
	}
	return &stats
}

// invalidateDatabaseStats drops cached table estimates after a bulk change.
func (s *Store) invalidateDatabaseStats() {
	s.databaseStats.mu.Lock()
	s.databaseStats.stats = nil
	s.databaseStats.mu.Unlock()
}

// collectDatabaseStats reports database file and table usage using only
// bounded queries: PRAGMA page counters, MIN/MAX(rowid) seeks, a sample of the
// newest rows, and exact COUNT(*) only for small tables other than hardware_io.
func (s *Store) collectDatabaseStats(ctx context.Context) (domain.DatabaseStats, error) {
	started := time.Now()
	stats := domain.DatabaseStats{CollectedAt: started.UTC()}
	if s.path != "" && !isMemoryDatabase(s.path) {
		stats.FileBytes = fileSize(s.path)
		stats.WALBytes = fileSize(s.path + "-wal")
		stats.SHMBytes = fileSize(s.path + "-shm")
	}
	for _, pragma := range []struct {
		name   string
		target *int64
	}{
		{"page_size", &stats.PageSize},
		{"page_count", &stats.PageCount},
		{"freelist_count", &stats.FreelistCount},
	} {
		if err := s.db.QueryRowContext(ctx, `PRAGMA `+pragma.name).Scan(pragma.target); err != nil {
			return domain.DatabaseStats{}, fmt.Errorf("read %s: %w", pragma.name, err)
		}
	}
	stats.FreeBytes = stats.FreelistCount * stats.PageSize
	stats.UsedBytes = (stats.PageCount - stats.FreelistCount) * stats.PageSize
	categories, tableCount, err := s.databaseCategories(ctx)
	if err != nil {
		return domain.DatabaseStats{}, err
	}
	stats.Categories, stats.TableCount = categories, tableCount
	hardwareRange, err := s.hardwareIORange(ctx)
	if err != nil {
		return domain.DatabaseStats{}, err
	}
	stats.HardwareIO = hardwareRange
	retention, err := s.HardwareIORetentionSettings(ctx)
	if err != nil {
		return domain.DatabaseStats{}, err
	}
	stats.Retention = retention
	conversation, err := s.ConversationRetentionSettings(ctx)
	if err != nil {
		return domain.DatabaseStats{}, err
	}
	stats.Conversation = conversation
	stats.DurationMS = time.Since(started).Milliseconds()
	return stats, nil
}

func fileSize(path string) int64 {
	info, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return info.Size()
}

// databaseCategories reads the table list from sqlite_master once and fills
// the catalog categories with the tables that exist. Catalog tables missing
// from this database are left out; tables the catalog does not list go to a
// trailing read-only "other" category.
func (s *Store) databaseCategories(ctx context.Context) ([]domain.DatabaseCategory, int, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT name,IFNULL(sql,'') FROM sqlite_master WHERE type='table' ORDER BY name`)
	if err != nil {
		return nil, 0, fmt.Errorf("list tables: %w", err)
	}
	existing := map[string]string{}
	var names []string
	for rows.Next() {
		var name, definition string
		if err := rows.Scan(&name, &definition); err != nil {
			rows.Close()
			return nil, 0, err
		}
		existing[name] = definition
		names = append(names, name)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	listed := map[string]bool{}
	categories := make([]domain.DatabaseCategory, 0, len(databaseCatalog)+1)
	for _, def := range databaseCatalog {
		category := domain.DatabaseCategory{ID: def.id, Key: def.key, Safety: def.safety, Cleanup: def.cleanup, RowsExact: true}
		for _, table := range def.tables {
			listed[table] = true
			definition, ok := existing[table]
			if !ok {
				continue
			}
			if err := s.addTableStat(ctx, &category, table, definition); err != nil {
				return nil, 0, err
			}
		}
		categories = append(categories, category)
	}
	other := domain.DatabaseCategory{ID: "other", Key: "other", Safety: domain.DatabaseSafetyReadOnly, RowsExact: true}
	for _, name := range names {
		if listed[name] {
			continue
		}
		if err := s.addTableStat(ctx, &other, name, existing[name]); err != nil {
			return nil, 0, err
		}
	}
	if len(other.Tables) > 0 {
		categories = append(categories, other)
	}
	return categories, len(names), nil
}

func (s *Store) addTableStat(ctx context.Context, category *domain.DatabaseCategory, table, definition string) error {
	item, err := s.tableStat(ctx, table, definition)
	if err != nil {
		return err
	}
	category.Tables = append(category.Tables, item)
	category.Rows += item.Rows
	category.EstimatedBytes += item.EstimatedBytes
	category.RowsExact = category.RowsExact && item.RowsExact
	return nil
}

func (s *Store) tableStat(ctx context.Context, table, definition string) (domain.DatabaseTableStat, error) {
	item := domain.DatabaseTableStat{Name: table, Deletable: table == "hardware_io" || table == "conversation_items"}
	// Virtual and WITHOUT ROWID tables have no rowid to seek, and counting
	// them could scan. None exist in the AHA schema; report them without
	// estimates rather than risk a slow query.
	upper := strings.ToUpper(definition)
	if strings.HasPrefix(upper, "CREATE VIRTUAL") || strings.Contains(upper, "WITHOUT ROWID") {
		return item, nil
	}
	columns, err := s.tableColumns(ctx, table)
	if err != nil {
		return item, err
	}
	queries := boundedTableStatQueries(table, columns)
	var minimum, maximum sql.NullInt64
	if err := s.db.QueryRowContext(ctx, queries.minRowID).Scan(&minimum); err != nil {
		return item, fmt.Errorf("%s min rowid: %w", table, err)
	}
	if err := s.db.QueryRowContext(ctx, queries.maxRowID).Scan(&maximum); err != nil {
		return item, fmt.Errorf("%s max rowid: %w", table, err)
	}
	if !minimum.Valid || !maximum.Valid {
		item.RowsExact = true
		return item, nil
	}
	item.Rows = maximum.Int64 - minimum.Int64 + 1
	if table != "hardware_io" && item.Rows <= exactCountLimit {
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+quoteIdentifier(table)).Scan(&item.Rows); err != nil {
			return item, fmt.Errorf("%s count: %w", table, err)
		}
		item.RowsExact = true
	}
	if queries.sampleNewest != "" {
		// The window is wider than the sample so a few deleted gaps near the end
		// still leave statSampleRows rows to average.
		if err := s.db.QueryRowContext(ctx, queries.sampleNewest, maximum.Int64-statSampleRows*4).
			Scan(&item.AvgRowBytes, &item.SampleRows); err != nil {
			return item, fmt.Errorf("%s sample: %w", table, err)
		}
	}
	item.EstimatedBytes = item.AvgRowBytes * item.Rows
	return item, nil
}

func (s *Store) tableColumns(ctx context.Context, table string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT name FROM pragma_table_info(?)`, table)
	if err != nil {
		return nil, fmt.Errorf("%s columns: %w", table, err)
	}
	defer rows.Close()
	var columns []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		columns = append(columns, name)
	}
	return columns, rows.Err()
}

type tableStatQueries struct {
	minRowID     string
	maxRowID     string
	sampleNewest string
}

// boundedTableStatQueries builds the per-table statistics queries. Every one is
// a rowid seek or a rowid range: MIN and MAX are separate statements because
// SQLite only turns a lone MIN/MAX of the rowid into a single seek (combined it
// scans the table), and the sample is bounded by a rowid lower bound instead of
// relying on LIMIT to stop a scan. TestDatabaseStatsHardwareIOQueriesAvoidScans
// checks the hardware_io plans.
func boundedTableStatQueries(table string, columns []string) tableStatQueries {
	quoted := quoteIdentifier(table)
	queries := tableStatQueries{
		minRowID: `SELECT MIN(rowid) FROM ` + quoted,
		maxRowID: `SELECT MAX(rowid) FROM ` + quoted,
	}
	if len(columns) > 0 {
		queries.sampleNewest = `SELECT IFNULL(CAST(AVG(row_bytes) AS INTEGER),0),COUNT(*) FROM (
			SELECT ` + rowBytesExpression(columns) + ` AS row_bytes FROM ` + quoted + `
			WHERE rowid>=? ORDER BY rowid DESC LIMIT ` + fmt.Sprint(statSampleRows) + `)`
	}
	return queries
}

// rowBytesExpression sums the stored byte length of every column. It measures
// payload only; record headers, B-tree pages and indexes are not included.
func rowBytesExpression(columns []string) string {
	terms := make([]string, 0, len(columns))
	for _, name := range columns {
		terms = append(terms, `IFNULL(length(CAST(`+quoteIdentifier(name)+` AS BLOB)),0)`)
	}
	return strings.Join(terms, "+")
}

// rowBytesExpression qualifies every column with the table alias so a join
// cannot make a bare column name ambiguous.
func rowBytesExpressionFor(alias string, columns []string) string {
	prefix := ""
	if alias != "" {
		prefix = quoteIdentifier(alias) + "."
	}
	terms := make([]string, 0, len(columns))
	for _, name := range columns {
		terms = append(terms, `IFNULL(length(CAST(`+prefix+quoteIdentifier(name)+` AS BLOB)),0)`)
	}
	return strings.Join(terms, "+")
}

func quoteIdentifier(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

func (s *Store) hardwareIORange(ctx context.Context) (domain.HardwareIORange, error) {
	var result domain.HardwareIORange
	minimum, maximum, err := s.hardwareIOBounds(ctx)
	if err != nil || minimum == 0 {
		return result, err
	}
	result.MinSequence, result.MaxSequence = minimum, maximum
	result.EstimatedRows = maximum - minimum + 1
	for _, bound := range []struct {
		sequence int64
		target   **time.Time
	}{{minimum, &result.OldestAt}, {maximum, &result.NewestAt}} {
		var createdAt string
		if err := s.db.QueryRowContext(ctx, `SELECT created_at FROM hardware_io WHERE sequence=?`, bound.sequence).Scan(&createdAt); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			return result, err
		}
		if parsed := parseTime(createdAt); !parsed.IsZero() {
			*bound.target = &parsed
		}
	}
	return result, nil
}

// hardwareIOBounds returns the first and last sequence, or zeros when empty.
func (s *Store) hardwareIOBounds(ctx context.Context) (int64, int64, error) {
	var minimum, maximum sql.NullInt64
	if err := s.db.QueryRowContext(ctx, `SELECT MIN(sequence) FROM hardware_io`).Scan(&minimum); err != nil {
		return 0, 0, err
	}
	if err := s.db.QueryRowContext(ctx, `SELECT MAX(sequence) FROM hardware_io`).Scan(&maximum); err != nil {
		return 0, 0, err
	}
	if !minimum.Valid || !maximum.Valid {
		return 0, 0, nil
	}
	return minimum.Int64, maximum.Int64, nil
}

// HardwareIOPurgePlan computes what a manual cleanup would delete without
// deleting anything. hardware_io has no created_at index, but sequence is the
// rowid and grows with time, so the first row at or after the cutoff is found
// by a binary search of rowid seeks (about log2(rows) single-row reads). The run
// is the oldest MaxDeleteRows sequence span before that point; its row count is
// an exact COUNT over that rowid range.
func (s *Store) HardwareIOPurgePlan(ctx context.Context, settings domain.HardwareIORetentionSettings, now time.Time) (domain.HardwareIOPurgePlan, error) {
	if err := settings.Validate(); err != nil {
		return domain.HardwareIOPurgePlan{}, err
	}
	plan := domain.HardwareIOPurgePlan{
		RetentionDays: settings.RetentionDays,
		MaxDeleteRows: settings.MaxDeleteRows,
		Cutoff:        now.UTC().Add(-time.Duration(settings.RetentionDays) * 24 * time.Hour).Truncate(time.Second),
	}
	minimum, maximum, err := s.hardwareIOBounds(ctx)
	if err != nil {
		return plan, err
	}
	if minimum == 0 {
		plan.SkipReason = domain.HardwareIOPurgeSkipEmpty
		return plan, nil
	}
	plan.MinSequence, plan.MaxSequence = minimum, maximum
	cutoffSequence, err := s.hardwareIOCutoffSequence(ctx, minimum, maximum, plan.Cutoff)
	if err != nil {
		return plan, err
	}
	plan.CutoffSequence = cutoffSequence
	plan.EligibleRowsEstimate = cutoffSequence - minimum
	if plan.EligibleRowsEstimate <= 0 {
		plan.EligibleRowsEstimate = 0
		plan.SkipReason = domain.HardwareIOPurgeSkipNothingEligible
		return plan, nil
	}
	plan.RunStartSequence = minimum
	plan.RunEndSequence = min(cutoffSequence, minimum+int64(settings.MaxDeleteRows))
	if err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM hardware_io
		WHERE sequence>=? AND sequence<? AND substr(created_at,1,19)<?`,
		plan.RunStartSequence, plan.RunEndSequence, retentionCutoffKey(plan.Cutoff),
	).Scan(&plan.RunRows); err != nil {
		return plan, fmt.Errorf("count hardware_io run: %w", err)
	}
	if plan.RunRows == 0 {
		plan.SkipReason = domain.HardwareIOPurgeSkipNothingEligible
	}
	average, _, err := s.hardwareIORangeAverageBytes(ctx, plan.RunStartSequence, plan.RunEndSequence)
	if err != nil {
		return plan, err
	}
	plan.AvgRowBytes = average
	plan.RunBytesEstimate = average * plan.RunRows
	plan.EligibleBytesEstimate = average * plan.EligibleRowsEstimate
	plan.RemainingEligibleEstimate = max(0, cutoffSequence-plan.RunEndSequence)
	return plan, nil
}

// PurgeHardwareIO deletes the rows of a fresh plan in sequence-range batches of
// domain.HardwareIOPurgeBatchRows. Each batch is its own short statement so the
// write lock is released between batches and terminal recording can continue.
// Only hardware_io is touched. A canceled context stops after the current batch
// and reports a partial result.
func (s *Store) PurgeHardwareIO(ctx context.Context, settings domain.HardwareIORetentionSettings, now time.Time) (result domain.HardwareIOPurgeResult, err error) {
	started := time.Now()
	result = domain.HardwareIOPurgeResult{BatchSize: domain.HardwareIOPurgeBatchRows}
	if err = settings.Validate(); err != nil {
		return result, err
	}
	if !hardwareIOPurgeMu.TryLock() {
		result.SkipReason = domain.HardwareIOPurgeSkipAlreadyRunning
		return result, nil
	}
	defer hardwareIOPurgeMu.Unlock()
	if !databaseMaintenanceGate.TryRLock() {
		result.SkipReason = domain.HardwareIOPurgeSkipAlreadyRunning
		result.DurationMS = time.Since(started).Milliseconds()
		return result, nil
	}
	defer databaseMaintenanceGate.RUnlock()
	s.beginPurgeProgress(domain.DatabasePurgeKindHardwareIO)
	defer func() {
		phase := domain.DatabasePurgePhaseDone
		errorMessage := ""
		switch {
		case err != nil:
			phase = domain.DatabasePurgePhaseFailed
			errorMessage = err.Error()
		case result.SkipReason != "" && result.DeletedRows == 0:
			phase = domain.DatabasePurgePhaseSkipped
		}
		s.finishPurgeProgress(domain.DatabasePurgeKindHardwareIO, phase, result.SkipReason, errorMessage,
			result.Plan.RunRows, result.DeletedRows, result.Batches)
	}()
	plan, err := s.HardwareIOPurgePlan(ctx, settings, now)
	result.Plan = plan
	if err != nil {
		return result, err
	}
	if plan.SkipReason != "" {
		result.SkipReason = plan.SkipReason
		result.DurationMS = time.Since(started).Milliseconds()
		return result, nil
	}
	s.updatePurgeProgress(domain.DatabasePurgeKindHardwareIO, func(progress *domain.DatabasePurgeProgress) {
		progress.Phase = domain.DatabasePurgePhaseBackup
		progress.PlannedRows = plan.RunRows
	})
	backupPath, err := databasePurgeBackup(ctx, s, "hardware-io")
	if err != nil {
		result.DurationMS = time.Since(started).Milliseconds()
		return result, fmt.Errorf("backup before hardware_io cleanup: %w", err)
	}
	result.BackupPath = backupPath
	s.updatePurgeProgress(domain.DatabasePurgeKindHardwareIO, func(progress *domain.DatabasePurgeProgress) {
		progress.Phase = domain.DatabasePurgePhaseDeleting
		progress.PlannedRows = plan.RunRows
	})
	cutoffKey := retentionCutoffKey(plan.Cutoff)
	for start := plan.RunStartSequence; start < plan.RunEndSequence; start += domain.HardwareIOPurgeBatchRows {
		if ctx.Err() != nil {
			result.Partial = true
			result.SkipReason = domain.HardwareIOPurgeSkipCanceled
			break
		}
		end := min(start+domain.HardwareIOPurgeBatchRows, plan.RunEndSequence)
		// The created_at check is a guard on top of the sequence range: a row
		// written with a clock that jumped backwards is never deleted early.
		deleted, execErr := s.db.ExecContext(ctx, `
			DELETE FROM hardware_io
			WHERE sequence>=? AND sequence<? AND substr(created_at,1,19)<?`,
			start, end, cutoffKey,
		)
		if execErr != nil {
			if ctx.Err() != nil {
				result.Partial = true
				result.SkipReason = domain.HardwareIOPurgeSkipCanceled
				break
			}
			result.Partial = true
			result.DurationMS = time.Since(started).Milliseconds()
			return result, fmt.Errorf("delete hardware_io batch %d-%d: %w", start, end, execErr)
		}
		count, _ := deleted.RowsAffected()
		result.DeletedRows += count
		result.Batches++
		s.updatePurgeProgress(domain.DatabasePurgeKindHardwareIO, func(progress *domain.DatabasePurgeProgress) {
			progress.DeletedRows = result.DeletedRows
			progress.Batches = result.Batches
		})
	}
	result.DurationMS = time.Since(started).Milliseconds()
	return result, nil
}

// retentionCutoffKey is the second-precision UTC prefix compared against
// substr(created_at,1,19). Stored values are RFC3339Nano in UTC with a variable
// fraction, so whole-string comparison would misorder rows within one second.
func retentionCutoffKey(cutoff time.Time) string {
	return cutoff.UTC().Format("2006-01-02T15:04:05")
}

// hardwareIOCutoffSequence returns the smallest sequence such that every row
// below it was created before cutoff, assuming created_at grows with sequence.
// It returns maximum+1 when every row is older and minimum when none is.
func (s *Store) hardwareIOCutoffSequence(ctx context.Context, minimum, maximum int64, cutoff time.Time) (int64, error) {
	low, high := minimum, maximum+1
	for low < high {
		middle := low + (high-low)/2
		var sequence int64
		var createdAt string
		err := s.db.QueryRowContext(ctx, `
			SELECT sequence,created_at FROM hardware_io
			WHERE sequence>=? ORDER BY sequence LIMIT 1`, middle,
		).Scan(&sequence, &createdAt)
		if errors.Is(err, sql.ErrNoRows) {
			high = middle
			continue
		}
		if err != nil {
			return 0, fmt.Errorf("probe hardware_io sequence %d: %w", middle, err)
		}
		created := parseTime(createdAt)
		// An unparseable timestamp counts as new so the search stops before it.
		if !created.IsZero() && created.Before(cutoff) {
			low = sequence + 1
		} else {
			high = middle
		}
	}
	return low, nil
}

// hardwareIORangeAverageBytes samples the oldest rows of [start,end) to
// estimate the payload size per row.
func (s *Store) hardwareIORangeAverageBytes(ctx context.Context, start, end int64) (int64, int, error) {
	columns, err := s.tableColumns(ctx, "hardware_io")
	if err != nil || len(columns) == 0 {
		return 0, 0, err
	}
	var average int64
	var sampled int
	err = s.db.QueryRowContext(ctx, `SELECT IFNULL(CAST(AVG(row_bytes) AS INTEGER),0),COUNT(*) FROM (
		SELECT `+rowBytesExpression(columns)+` AS row_bytes FROM hardware_io
		WHERE sequence>=? AND sequence<? ORDER BY sequence LIMIT `+fmt.Sprint(statSampleRows)+`)`,
		start, min(end, start+statSampleRows*4),
	).Scan(&average, &sampled)
	if err != nil {
		return 0, 0, fmt.Errorf("sample hardware_io: %w", err)
	}
	return average, sampled, nil
}
