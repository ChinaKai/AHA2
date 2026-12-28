package sync

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

const (
	TypeKnowledge         = "knowledge"
	TypeKnowledgeProposal = "knowledge_proposal"
	TypeKnowledgeBinding  = "knowledge_binding"
	TypeSkill             = "skill"
	TypeProvider          = "provider"
	TypeModel             = "model"
	TypeEnvGroup          = "env_group"
	TypeCodexAccount      = "codex_account"
	TypePromptOverride    = "prompt_override"
	TypeProject           = "project"
	TypeProductLine       = "product_line"
	TypeWorkspace         = "workspace"
	TypeTask              = "task"
	TypeTaskAgent         = "task_agent"
	TypeRound             = "round"
	TypeTurn              = "turn"
	TypeConversation      = "conversation"
	TypeTaskMemory        = "task_memory"
	TypeHardware          = "hardware"
	legacyChannelBotType  = "channel_bot_identity"
)

// modelPayload keeps the runtime-only default env association portable without
// exposing it through the browser-facing domain.Model JSON representation.
type modelPayload struct {
	domain.Model
	DefaultEnvGroupID string `json:"default_env_group_id,omitempty"`
}

func portableModel(value domain.Model) modelPayload {
	return modelPayload{Model: value, DefaultEnvGroupID: value.DefaultEnvGroupID}
}

func (value modelPayload) model() domain.Model {
	result := value.Model
	result.DefaultEnvGroupID = value.DefaultEnvGroupID
	return result
}

func payloadIdempotencyKey(kind, id, format string, payload json.RawMessage) string {
	hash := sha256.Sum256(payload)
	return fmt.Sprintf("%s:%s:%s:%x", kind, format, id, hash[:12])
}

// appliedLookup answers which export identities are already recorded as
// applied. It is nil for callers that need the full portable snapshot.
type appliedLookup func(context.Context, []string) (map[string]struct{}, error)

// ExportBusinessObjects exports only portable configuration. Credential references,
// secret values, project/task/workspace identities, and local account bindings are removed.
func ExportBusinessObjects(ctx context.Context, database *store.Store) ([]domain.SyncObject, error) {
	return ExportBusinessObjectsForDevice(ctx, database, "")
}

func ExportBusinessObjectsForDevice(ctx context.Context, database *store.Store, ownerDeviceID string) ([]domain.SyncObject, error) {
	return exportBusinessObjectsForDevice(ctx, database, ownerDeviceID, nil)
}

// ExportPendingBusinessObjectsForDevice returns only objects whose current
// export identity has not been applied yet. Scheduled sync runs use it so an
// unchanged history does not re-materialize every object, and so conversation
// rows are filtered before their summary text is read.
func ExportPendingBusinessObjectsForDevice(ctx context.Context, database *store.Store, ownerDeviceID string) ([]domain.SyncObject, error) {
	return exportBusinessObjectsForDevice(ctx, database, ownerDeviceID, database.SyncAppliedKeys)
}

func exportBusinessObjectsForDevice(ctx context.Context, database *store.Store, ownerDeviceID string, applied appliedLookup) ([]domain.SyncObject, error) {
	var pendingConversations map[string][]domain.ConversationItem
	if applied != nil && ownerDeviceID != "" {
		// Conversation rows dominate large histories. The task index tells us
		// which identities exist for exportable tasks and the applied-key range
		// tells us which were already exported, so an unchanged history never
		// reads the wide row pages that hold summaries and payloads.
		taskIDs, taskErr := exportableTaskIDs(ctx, database)
		if taskErr != nil {
			return nil, taskErr
		}
		pending, pendingErr := pendingConversationItems(ctx, database, ownerDeviceID, taskIDs)
		if pendingErr != nil {
			return nil, pendingErr
		}
		pendingConversations = pending
	}
	var result []domain.SyncObject
	if err := walkBusinessObjects(ctx, database, ownerDeviceID, applied != nil, pendingConversations, nil, func(object domain.SyncObject) error {
		result = append(result, object)
		return nil
	}); err != nil {
		return nil, err
	}
	if applied == nil || len(result) == 0 {
		return result, nil
	}
	keys := make([]string, len(result))
	for index := range result {
		keys[index] = result[index].IdempotencyKey
	}
	alreadyApplied, err := applied(ctx, keys)
	if err != nil {
		return nil, err
	}
	pending := result[:0]
	for _, object := range result {
		if _, ok := alreadyApplied[object.IdempotencyKey]; ok {
			continue
		}
		pending = append(pending, object)
	}
	return pending, nil
}

func walkBusinessObjects(ctx context.Context, database *store.Store, ownerDeviceID string, pendingOnly bool, pendingConversations map[string][]domain.ConversationItem, window *graphExportWindow, emit func(domain.SyncObject) error) error {
	excludedProjects, err := database.ManagedChannelProjectIDs(ctx)
	if err != nil {
		return err
	}
	allProjects, err := database.ListProjects(ctx)
	if err != nil {
		return err
	}
	for _, project := range allProjects {
		if localOnlyProject(project) {
			excludedProjects[project.ID] = true
		}
	}
	add := func(kind, id, version string, value any, key func(json.RawMessage) string) error {
		raw, err := json.Marshal(value)
		if err != nil {
			return err
		}
		object := domain.SyncObject{Type: kind, ID: id, Operation: "upsert", Payload: raw, RemoteVersion: version, IdempotencyKey: kind + ":" + id + ":" + version}
		if key != nil {
			object.IdempotencyKey = key(raw)
		}
		return emit(object)
	}
	if ownerDeviceID != "" {
		if err := walkTaskGraph(ctx, database, ownerDeviceID, allProjects, excludedProjects, pendingConversations, pendingOnly, window != nil, nil, emit); err != nil {
			return err
		}
		for _, project := range allProjects {
			if excludedProjects[project.ID] {
				continue
			}
			lines, err := database.ListProductLines(ctx, project.ID)
			if err != nil {
				return err
			}
			for _, line := range lines {
				if err := add(TypeProductLine, line.ID, timeVersion(line.UpdatedAt), line, func(raw json.RawMessage) string {
					return payloadIdempotencyKey(TypeProductLine, line.ID, "v1", raw)
				}); err != nil {
					return err
				}
			}
		}
	}
	tombstones, err := database.PortableSyncTombstones(ctx)
	if err != nil {
		return err
	}
	for _, tombstone := range tombstones {
		if err := emit(domain.SyncObject{
			Type: tombstone.ObjectType, ID: tombstone.ObjectID, Operation: "delete",
			RemoteVersion: tombstone.Version, IdempotencyKey: tombstone.SyncKey,
		}); err != nil {
			return err
		}
	}
	providers, err := database.ListProviders(ctx)
	if err != nil {
		return err
	}
	for _, v := range providers {
		v.CredentialRef = ""
		v.CredentialConfigured = false
		if err := add(TypeProvider, v.ID, timeVersion(v.UpdatedAt), v, nil); err != nil {
			return err
		}
	}
	models, err := database.ListModels(ctx)
	if err != nil {
		return err
	}
	for _, v := range models {
		v.CodexAccountID = ""
		v.ProviderName = ""
		if err := add(TypeModel, v.ID, timeVersion(v.UpdatedAt), portableModel(v), nil); err != nil {
			return err
		}
	}
	groups, err := database.ListEnvGroups(ctx)
	if err != nil {
		return err
	}
	for _, v := range groups {
		v.SecretNames = nil
		v.SecretRefs = nil
		v.SecretConfigured = false
		if err := add(TypeEnvGroup, v.ID, strconv.Itoa(v.Revision), v, nil); err != nil {
			return err
		}
	}
	prompts, err := database.PromptTemplateOverrides(ctx)
	if err != nil {
		return err
	}
	for _, v := range prompts {
		if err := add(TypePromptOverride, v.ID, strconv.Itoa(v.Version), v, nil); err != nil {
			return err
		}
	}
	// Keep current configuration and task metadata ahead of a potentially
	// multi-run history backlog. Parent objects are enqueued before history.
	if window != nil && ownerDeviceID != "" {
		if err := window.flush(); err != nil {
			return err
		}
		if err := window.walkChanges(ctx, database, ownerDeviceID, excludedProjects, emit); err != nil {
			return err
		}
		return walkTaskGraph(ctx, database, ownerDeviceID, allProjects, excludedProjects, nil, true, false, window, emit)
	}
	return nil
}

// exportableTaskIDs mirrors the task filter used by exportTaskGraph. It is
// used to keep conversation identity scans limited to tasks that can actually
// produce sync objects.
func exportableTaskIDs(ctx context.Context, database *store.Store) ([]string, error) {
	excludedProjects, err := database.ManagedChannelProjectIDs(ctx)
	if err != nil {
		return nil, err
	}
	projects, err := database.ListProjects(ctx)
	if err != nil {
		return nil, err
	}
	var result []string
	for _, project := range projects {
		if excludedProjects[project.ID] || localOnlyProject(project) {
			continue
		}
		tasks, err := database.ListSyncGraphTasks(ctx, project.ID)
		if err != nil {
			return nil, err
		}
		for _, task := range tasks {
			if task.ReadOnly {
				continue
			}
			result = append(result, task.ID)
		}
	}
	return result, nil
}

func RegisterBusinessHandlers(engine *Engine, database *store.Store) {
	registerBusinessHandlers(engine, database, "")
}

func RegisterBusinessHandlersForDevice(engine *Engine, database *store.Store, localDeviceID string) {
	registerBusinessHandlers(engine, database, localDeviceID)
}

func registerBusinessHandlers(engine *Engine, database *store.Store, localDeviceID string) {
	// Older centers may still retain channel_bot_identity objects. Consume them
	// as inert legacy records so upgrading does not block all Profile Sync pulls.
	engine.Register(legacyChannelBotType, func(context.Context, domain.SyncObject) error {
		return nil
	})
	for _, kind := range []string{TypeProject, TypeProductLine, TypeWorkspace, TypeTask, TypeTaskAgent, TypeRound, TypeTurn, TypeConversation, TypeTaskMemory, TypeHardware, TypeProvider, TypeModel, TypeEnvGroup, TypePromptOverride} {
		objectType := kind
		engine.Register(objectType, func(ctx context.Context, obj domain.SyncObject) error {
			// Pet data is device-local. Older peers may still push its graph;
			// ignore those objects so a migrated device cannot recreate mirrors.
			if skipSystemManagedSyncObject(ctx, database, objectType, obj) {
				return nil
			}
			if localDeviceID != "" && objectType != TypeProject && isTaskGraphType(objectType) {
				if obj.Operation == "delete" && (objectType == TypeTask || objectType == TypeWorkspace) {
					ownerDeviceID, _, _ := strings.Cut(obj.ID, ":")
					if ownerDeviceID == localDeviceID {
						return nil
					}
					return applyBusinessObject(ctx, database, obj)
				}
				var envelope graphEnvelope
				if err := decodePayload(obj, &envelope); err != nil {
					return err
				}
				if envelope.OwnerDeviceID == localDeviceID {
					return nil
				}
			}
			return applyBusinessObject(ctx, database, obj)
		})
	}
}

func isTaskGraphType(kind string) bool {
	switch kind {
	case TypeProject, TypeWorkspace, TypeTask, TypeTaskAgent, TypeRound, TypeTurn, TypeConversation, TypeTaskMemory, TypeHardware:
		return true
	default:
		return false
	}
}

// Pet IDs are fixed system identifiers. A device-local pet project/workspace/
// task must never be created, updated, or deleted by Profile Sync, including
// when an older peer still exports those objects.
func isPetSyncObjectID(id string) bool {
	for _, petID := range []string{"project_pet", "workspace_pet", "task_pet"} {
		if id == petID || strings.HasSuffix(id, ":"+petID) || strings.Contains(id, ":"+petID+":") {
			return true
		}
	}
	return false
}

func localOnlyProject(project domain.Project) bool {
	return domain.IsSystemManagedProject(project) || project.ProjectType == "knowledge"
}

func skipSystemManagedSyncObject(ctx context.Context, database *store.Store, kind string, obj domain.SyncObject) bool {
	if isPetSyncObjectID(obj.ID) {
		return true
	}
	switch kind {
	case TypeProject:
		if obj.Operation == "delete" {
			project, err := database.Project(ctx, obj.ID)
			return err == nil && localOnlyProject(project)
		}
		var envelope graphEnvelope
		if decodePayload(obj, &envelope) == nil && len(envelope.Value) > 0 {
			var project domain.Project
			if json.Unmarshal(envelope.Value, &project) == nil {
				return localOnlyProject(project)
			}
		}
		var project domain.Project
		if decodePayload(obj, &project) != nil {
			return false
		}
		return localOnlyProject(project)
	case TypeWorkspace, TypeTask, TypeTaskAgent, TypeRound, TypeTurn, TypeConversation, TypeTaskMemory, TypeHardware:
		var envelope graphEnvelope
		if decodePayload(obj, &envelope) != nil || envelope.ProjectID == "" {
			return false
		}
		project, err := database.Project(ctx, envelope.ProjectID)
		return err == nil && localOnlyProject(project)
	default:
		return false
	}
}

// Older peers also published library containers as ordinary project envelopes.
// Keep task knowledge policies and skill selections on the task graph.
func retiredObject(obj domain.SyncObject) bool {
	switch obj.Type {
	case TypeKnowledge, TypeKnowledgeProposal, TypeKnowledgeBinding, TypeSkill, "knowledge_library":
		return true
	case TypeProject:
		var project struct {
			Type  string `json:"project_type"`
			Value struct {
				Type string `json:"project_type"`
			} `json:"value"`
		}
		return json.Unmarshal(obj.Payload, &project) == nil && (project.Type == "knowledge" || project.Value.Type == "knowledge")
	}
	return false
}

func applyBusinessObject(ctx context.Context, database *store.Store, obj domain.SyncObject) error {
	if retiredObject(obj) {
		return nil
	}
	if obj.Type == TypeProject {
		portable, err := database.PortableSyncProject(ctx, obj.ID)
		if err != nil || !portable {
			return err
		}
	}
	if obj.Operation == "delete" && (obj.Type == TypeTask || obj.Type == TypeWorkspace) {
		return applyTaskGraphObject(ctx, database, obj)
	}
	if tombstone, err := database.SyncTombstone(ctx, obj.Type, obj.ID); err == nil {
		if obj.Operation == "delete" {
			return nil
		}
		if !sharedVersionNewer(obj.Type, obj.SourceVersion, tombstone.Version) {
			return nil
		}
		if err := database.DeleteSyncTombstone(ctx, obj.Type, obj.ID); err != nil {
			return err
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	localPayload, localVersion, exists, err := currentBusinessObject(ctx, database, obj.Type, obj.ID)
	if err != nil {
		return err
	}
	if obj.Operation == "delete" {
		// Known gap, keep it in the release notes: a peer whose local version
		// is already above the delete's source version keeps its copy and
		// records a conflict instead. Only the deleting device is guaranteed
		// to stay deleted; the tombstone never resurrects it there.
		if exists && obj.SourceVersion != "" && sharedVersionNewer(obj.Type, localVersion, obj.SourceVersion) {
			return &ConflictError{LocalPayload: localPayload, LocalVersion: localVersion, Cause: fmt.Errorf("%w: older delete for %s %s", ErrConflict, obj.Type, obj.ID)}
		}
		return deleteBusinessObject(ctx, database, obj)
	}
	if obj.BaseVersion != "" && (!exists || obj.BaseVersion != localVersion) {
		return &ConflictError{LocalPayload: localPayload, LocalVersion: localVersion, Cause: fmt.Errorf("%w: %s %s version %q does not match %q", ErrConflict, obj.Type, obj.ID, obj.BaseVersion, localVersion)}
	}
	if obj.Operation != "upsert" {
		return fmt.Errorf("unsupported operation %q", obj.Operation)
	}
	return upsertBusinessObject(ctx, database, obj, exists)
}

func currentBusinessObject(ctx context.Context, database *store.Store, kind, id string) (json.RawMessage, string, bool, error) {
	var value any
	var version string
	var err error
	switch kind {
	case TypeProject:
		var v domain.Project
		v, err = database.Project(ctx, id)
		value = v
		version = timeVersion(v.UpdatedAt)
	case TypeProductLine:
		var v domain.ProductLine
		v, err = database.ProductLine(ctx, id)
		value = v
		version = timeVersion(v.UpdatedAt)
	case TypeWorkspace:
		return nil, "", false, nil
	case TypeTask, TypeTaskAgent, TypeRound, TypeTurn, TypeConversation, TypeTaskMemory, TypeHardware:
		return nil, "", false, nil
	case TypeProvider:
		var v domain.Provider
		v, err = database.Provider(ctx, id)
		v.CredentialRef = ""
		v.CredentialConfigured = false
		value = v
		version = timeVersion(v.UpdatedAt)
	case TypeModel:
		var v domain.Model
		v, err = database.Model(ctx, id)
		v.CodexAccountID = ""
		v.ProviderName = ""
		value = portableModel(v)
		version = timeVersion(v.UpdatedAt)
	case TypeEnvGroup:
		var v domain.EnvGroup
		v, err = database.EnvGroup(ctx, id)
		v.SecretNames = nil
		v.SecretRefs = nil
		v.SecretConfigured = false
		value = v
		version = strconv.Itoa(v.Revision)
	case TypePromptOverride:
		var v domain.PromptTemplate
		v, err = database.PromptTemplateOverride(ctx, id)
		value = v
		version = strconv.Itoa(v.Version)
	default:
		return nil, "", false, fmt.Errorf("unsupported business sync type %q", kind)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", false, nil
	}
	if err != nil {
		return nil, "", false, err
	}
	raw, err := json.Marshal(value)
	return raw, version, true, err
}

func upsertBusinessObject(ctx context.Context, database *store.Store, obj domain.SyncObject, exists bool) error {
	now := time.Now().UTC()
	switch obj.Type {
	case TypeProject, TypeWorkspace, TypeTask, TypeTaskAgent, TypeRound, TypeTurn, TypeConversation, TypeTaskMemory, TypeHardware:
		return applyTaskGraphObject(ctx, database, obj)
	case TypeProductLine:
		var v domain.ProductLine
		if err := decodePayload(obj, &v); err != nil {
			return err
		}
		v.ID = obj.ID
		if strings.TrimSpace(v.ProjectID) == "" {
			return errors.New("product line project dependency is required")
		}
		if _, err := database.Project(ctx, v.ProjectID); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				if _, tombstoneErr := database.SyncTombstone(ctx, TypeProject, v.ProjectID); tombstoneErr == nil {
					return nil
				} else if !errors.Is(tombstoneErr, sql.ErrNoRows) {
					return tombstoneErr
				}
				return waitForDependency(fmt.Errorf("product line project dependency %s: %w", v.ProjectID, err))
			}
			return fmt.Errorf("product line project dependency %s: %w", v.ProjectID, err)
		}
		if exists {
			return database.UpdateProductLine(ctx, v)
		}
		return database.CreateProductLine(ctx, v)
	case TypeProvider:
		var v domain.Provider
		if err := decodePayload(obj, &v); err != nil {
			return err
		}
		v.ID = obj.ID
		if exists {
			local, err := database.Provider(ctx, obj.ID)
			if err != nil {
				return err
			}
			v.CredentialRef = local.CredentialRef
			v.CredentialConfigured = local.CredentialConfigured
		}
		return database.UpsertProvider(ctx, v)
	case TypeModel:
		var payload modelPayload
		if err := decodePayload(obj, &payload); err != nil {
			return err
		}
		v := payload.model()
		v.ID = obj.ID
		if exists {
			local, err := database.Model(ctx, obj.ID)
			if err != nil {
				return err
			}
			v.CodexAccountID = local.CodexAccountID
			// Payloads emitted before default_env_group_id became portable must
			// not erase an already valid local association.
			if v.DefaultEnvGroupID == "" {
				v.DefaultEnvGroupID = local.DefaultEnvGroupID
			}
		}
		return database.UpsertModel(ctx, v)
	case TypeEnvGroup:
		var v domain.EnvGroup
		if err := decodePayload(obj, &v); err != nil {
			return err
		}
		v.ID = obj.ID
		if exists {
			local, err := database.EnvGroup(ctx, obj.ID)
			if err != nil {
				return err
			}
			v.SecretRefs = local.SecretRefs
			v.SecretConfigured = local.SecretConfigured
		}
		return database.UpsertEnvGroup(ctx, v)
	case TypePromptOverride:
		var v domain.PromptTemplate
		if err := decodePayload(obj, &v); err != nil {
			return err
		}
		return database.ImportPromptTemplateOverride(ctx, obj.ID, v.Content, v.Version, now)
	default:
		return fmt.Errorf("unsupported business sync type %q", obj.Type)
	}
}

func deleteBusinessObject(ctx context.Context, database *store.Store, obj domain.SyncObject) error {
	_, err := database.ApplySyncTombstone(ctx, obj.Type, obj.ID, obj.IdempotencyKey, obj.SourceVersion, time.Now().UTC())
	return err
}

func sharedVersionNewer(objectType, candidate, deleted string) bool {
	if candidate == "" || deleted == "" || deleted == "unknown" {
		return false
	}
	switch objectType {
	case TypeEnvGroup, TypePromptOverride:
		candidateNumber, candidateErr := strconv.ParseInt(candidate, 10, 64)
		deletedNumber, deletedErr := strconv.ParseInt(deleted, 10, 64)
		return candidateErr == nil && deletedErr == nil && candidateNumber > deletedNumber
	default:
		candidateTime, candidateErr := time.Parse(time.RFC3339Nano, candidate)
		deletedTime, deletedErr := time.Parse(time.RFC3339Nano, deleted)
		return candidateErr == nil && deletedErr == nil && candidateTime.After(deletedTime)
	}
}

func decodePayload(obj domain.SyncObject, value any) error {
	if len(obj.Payload) == 0 {
		return fmt.Errorf("%s %s has empty payload", obj.Type, obj.ID)
	}
	if err := json.Unmarshal(obj.Payload, value); err != nil {
		return fmt.Errorf("decode %s payload: %w", obj.Type, err)
	}
	return nil
}
func timeVersion(value time.Time) string {
	if value.IsZero() {
		return ""
	}
	return value.UTC().Format(time.RFC3339Nano)
}
