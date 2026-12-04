package sync

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"sort"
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

var errSyncedKnowledgeProjectDeleted = errors.New("synced knowledge project was deleted")

type skillPayload struct {
	Skill domain.Skill       `json:"skill"`
	Files []domain.SkillFile `json:"files"`
	// Resurrect carries the generation token of a deliberate local rebuild.
	// Only such an event may clear a skill tombstone on the receiving peer;
	// ordinary upserts stay blocked whether or not their version is higher.
	Resurrect string `json:"resurrect,omitempty"`
}

// skillPayloadIncludesAutoAttach reports whether the exported skill object
// carries an explicit auto_attach value. Payloads produced before auto_attach
// became portable (and payloads whose envelope cannot be inspected) omit the
// field; their zero value must not be treated as an intentional disable on the
// receiving peer.
func skillPayloadIncludesAutoAttach(payload json.RawMessage) bool {
	var envelope struct {
		Skill json.RawMessage `json:"skill"`
	}
	if err := json.Unmarshal(payload, &envelope); err != nil || len(envelope.Skill) == 0 {
		return false
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(envelope.Skill, &fields); err != nil {
		return false
	}
	_, present := fields["auto_attach"]
	return present
}

// skillResurrectVersion reports the version of an explicit rebuild event. The
// resurrect token is what separates a deliberate local re-create from an
// ordinary upsert, which must stay blocked by the tombstone no matter how high
// its version climbed.
func skillResurrectVersion(obj domain.SyncObject) (string, bool) {
	if obj.Operation != "upsert" {
		return "", false
	}
	var payload skillPayload
	if err := decodePayload(obj, &payload); err != nil || strings.TrimSpace(payload.Resurrect) == "" {
		return "", false
	}
	version := skillPayloadVersion(obj, payload.Skill.Version)
	if version < 1 {
		return "", false
	}
	return strconv.Itoa(version), true
}

// skillPayloadVersion is the version the sending device had when it exported
// the payload. Payloads produced before the version became part of the object
// carry the same value in the wire source version.
func skillPayloadVersion(obj domain.SyncObject, payloadVersion int) int {
	if payloadVersion > 0 {
		return payloadVersion
	}
	value, err := strconv.Atoi(strings.TrimSpace(obj.SourceVersion))
	if err != nil || value < 0 {
		return 0
	}
	return value
}

// skillPayloadMatches reports whether applying the payload would change
// anything it carries. Repeated deliveries of the same content must be a
// no-op: bumping the version on every delivery makes the next export identity
// differ and fuels an endless upload/pull loop.
func skillPayloadMatches(current domain.Skill, incoming domain.Skill, files []domain.SkillFile) bool {
	if current.Name != incoming.Name || current.Description != incoming.Description ||
		current.Instructions != incoming.Instructions || current.Scope != incoming.Scope ||
		current.ProjectID != incoming.ProjectID || current.Status != incoming.Status ||
		current.Enabled != incoming.Enabled || current.AutoAttach != incoming.AutoAttach {
		return false
	}
	return skillFilesMatch(current.PackageFiles, files)
}

func skillFilesMatch(current, incoming []domain.SkillFile) bool {
	if len(current) != len(incoming) {
		return false
	}
	byPath := make(map[string]string, len(current))
	for _, file := range current {
		name := path.Clean(strings.TrimSpace(file.Path))
		if _, duplicate := byPath[name]; duplicate {
			return false
		}
		byPath[name] = file.Content
	}
	seen := make(map[string]bool, len(incoming))
	for _, file := range incoming {
		name := path.Clean(strings.TrimSpace(file.Path))
		if seen[name] {
			return false
		}
		seen[name] = true
		content, ok := byPath[name]
		if !ok || content != file.Content {
			return false
		}
	}
	return true
}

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

func knowledgeIdempotencyKey(item domain.KnowledgeEntry) string {
	state := fmt.Sprintf("%d\x00%s\x00%s\x00%s\x00%d\x00%d\x00%s", item.Revision, item.Scope, item.ProjectID, item.Status, item.HelpedCount, item.StaleCount, item.FeedbackState)
	hash := sha256.Sum256([]byte(state))
	return fmt.Sprintf("knowledge:v4:%s:%x", item.ID, hash[:12])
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
		if domain.IsSystemManagedProject(project) {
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
	tombstones, err := database.ListSyncTombstones(ctx)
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
	bindings, err := database.ListKnowledgeLibraryBindings(ctx)
	if err != nil {
		return err
	}
	for _, binding := range bindings {
		if excludedProjects[binding.ProjectID] {
			continue
		}
		if err := add(TypeKnowledgeBinding, binding.LibraryID, timeVersion(binding.UpdatedAt), binding, nil); err != nil {
			return err
		}
	}
	proposals, err := database.ListKnowledgeProposals(ctx, "", "")
	if err != nil {
		return err
	}
	addProposal := func(v domain.KnowledgeProposal) error {
		if excludedProjects[v.Proposed.ProjectID] {
			return nil
		}
		v.SourceTaskID, v.SourceTurnID = "", ""
		v.Proposed.SourceTaskID, v.Proposed.SourceTurnID = "", ""
		if v.BaseEntry != nil {
			base := *v.BaseEntry
			base.SourceTaskID, base.SourceTurnID = "", ""
			v.BaseEntry = &base
		}
		version := timeVersion(v.UpdatedAt)
		if version == "" {
			version = timeVersion(v.CreatedAt)
		}
		return add(TypeKnowledgeProposal, v.ID, version, v, func(raw json.RawMessage) string {
			return payloadIdempotencyKey(TypeKnowledgeProposal, v.ID, "v1", raw)
		})
	}
	for _, v := range proposals {
		if v.Status != domain.KnowledgeProposalPending {
			if err := addProposal(v); err != nil {
				return err
			}
		}
	}
	knowledge, err := database.ListKnowledge(ctx, "", "", nil)
	if err != nil {
		return err
	}
	for _, v := range sortKnowledgeEntriesForSync(knowledge) {
		if excludedProjects[v.ProjectID] {
			continue
		}
		v.SourceTaskID = ""
		v.SourceTurnID = ""
		if err := add(TypeKnowledge, v.ID, strconv.Itoa(v.Revision), v, func(json.RawMessage) string { return knowledgeIdempotencyKey(v) }); err != nil {
			return err
		}
	}
	for _, v := range proposals {
		if v.Status == domain.KnowledgeProposalPending {
			if err := addProposal(v); err != nil {
				return err
			}
		}
	}
	skills, err := database.ListSkills(ctx, "", "", false)
	if err != nil {
		return err
	}
	for _, v := range skills {
		if excludedProjects[v.ProjectID] {
			continue
		}
		if v.ProjectID != "" {
			if _, projectErr := database.Project(ctx, v.ProjectID); projectErr != nil {
				v.Scope = "global"
				v.ProjectID = ""
			}
		}
		v.SourcePath = ""
		v.Files = nil
		if err := add(TypeSkill, v.ID, strconv.Itoa(v.Version), skillPayload{Skill: v, Files: v.PackageFiles}, nil); err != nil {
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
		if excludedProjects[project.ID] || domain.IsSystemManagedProject(project) {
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

func sortKnowledgeEntriesForSync(values []domain.KnowledgeEntry) []domain.KnowledgeEntry {
	result := append([]domain.KnowledgeEntry{}, values...)
	byID := map[string]domain.KnowledgeEntry{}
	for _, entry := range result {
		byID[entry.ID] = entry
	}
	depth := func(entry domain.KnowledgeEntry) int {
		seen := map[string]bool{entry.ID: true}
		value := 0
		for entry.ParentID != "" {
			parent, ok := byID[entry.ParentID]
			if !ok || seen[parent.ID] {
				break
			}
			seen[parent.ID] = true
			entry = parent
			value++
		}
		return value
	}
	sort.SliceStable(result, func(i, j int) bool {
		left, right := depth(result[i]), depth(result[j])
		if left != right {
			return left < right
		}
		if result[i].Scope != result[j].Scope {
			return result[i].Scope < result[j].Scope
		}
		if result[i].ProjectID != result[j].ProjectID {
			return result[i].ProjectID < result[j].ProjectID
		}
		return result[i].ID < result[j].ID
	})
	return result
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
	for _, kind := range []string{TypeProject, TypeProductLine, TypeWorkspace, TypeTask, TypeTaskAgent, TypeRound, TypeTurn, TypeConversation, TypeTaskMemory, TypeHardware, TypeKnowledgeBinding, TypeKnowledgeProposal, TypeKnowledge, TypeSkill, TypeProvider, TypeModel, TypeEnvGroup, TypePromptOverride} {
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

func skipSystemManagedSyncObject(ctx context.Context, database *store.Store, kind string, obj domain.SyncObject) bool {
	if isPetSyncObjectID(obj.ID) {
		return true
	}
	switch kind {
	case TypeProject:
		if obj.Operation == "delete" {
			project, err := database.Project(ctx, obj.ID)
			return err == nil && domain.IsSystemManagedProject(project)
		}
		var envelope graphEnvelope
		if decodePayload(obj, &envelope) == nil && len(envelope.Value) > 0 {
			var project domain.Project
			if json.Unmarshal(envelope.Value, &project) == nil {
				return domain.IsSystemManagedProject(project)
			}
		}
		var project domain.Project
		if decodePayload(obj, &project) != nil {
			return false
		}
		return domain.IsSystemManagedProject(project)
	case TypeWorkspace, TypeTask, TypeTaskAgent, TypeRound, TypeTurn, TypeConversation, TypeTaskMemory, TypeHardware:
		var envelope graphEnvelope
		if decodePayload(obj, &envelope) != nil || envelope.ProjectID == "" {
			return false
		}
		project, err := database.Project(ctx, envelope.ProjectID)
		return err == nil && domain.IsSystemManagedProject(project)
	default:
		return false
	}
}

func applyBusinessObject(ctx context.Context, database *store.Store, obj domain.SyncObject) error {
	if obj.Operation == "delete" && (obj.Type == TypeTask || obj.Type == TypeWorkspace) {
		return applyTaskGraphObject(ctx, database, obj)
	}
	// resurrectTombstone is the skill tombstone version this event is allowed
	// to supersede. The tombstone is not removed here: the create that follows
	// does it in the same transaction as the row and the package.
	resurrectTombstone := ""
	if tombstone, err := database.SyncTombstone(ctx, obj.Type, obj.ID); err == nil {
		if obj.Operation == "delete" {
			return nil
		}
		if obj.Type == TypeSkill {
			// A Skill this device deleted is only recreated by an explicit
			// resurrect event: a deliberate local rebuild carries a unique
			// token and a version above the tombstone. Ordinary replays --
			// including the higher-versioned churn that resurrected skills in
			// the field -- never clear the tombstone. The tombstone itself is
			// exported with every snapshot, so peers keep blocking the same
			// object until they see the resurrect.
			version, resurrects := skillResurrectVersion(obj)
			if !resurrects || !sharedVersionNewer(TypeSkill, version, tombstone.Version) {
				return nil
			}
			resurrectTombstone = tombstone.Version
		} else {
			if !sharedVersionNewer(obj.Type, obj.SourceVersion, tombstone.Version) {
				return nil
			}
			if err := database.DeleteSyncTombstone(ctx, obj.Type, obj.ID); err != nil {
				return err
			}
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
	return upsertBusinessObject(ctx, database, obj, exists, resurrectTombstone)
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
	case TypeKnowledge:
		var v domain.KnowledgeEntry
		v, err = database.Knowledge(ctx, id)
		value = v
		version = strconv.Itoa(v.Revision)
	case TypeKnowledgeProposal:
		var v domain.KnowledgeProposal
		v, err = database.KnowledgeProposal(ctx, id)
		value = v
		version = timeVersion(v.UpdatedAt)
		if version == "" {
			version = timeVersion(v.CreatedAt)
		}
	case TypeKnowledgeBinding:
		var v domain.KnowledgeLibraryBinding
		v, err = database.KnowledgeLibraryBinding(ctx, id)
		value = v
		version = timeVersion(v.UpdatedAt)
	case TypeSkill:
		var v domain.Skill
		v, err = database.Skill(ctx, id)
		v.SourcePath = ""
		v.Files = nil
		value = skillPayload{Skill: v, Files: v.PackageFiles}
		version = strconv.Itoa(v.Version)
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

func upsertBusinessObject(ctx context.Context, database *store.Store, obj domain.SyncObject, exists bool, resurrectTombstone string) error {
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
	case TypeKnowledgeBinding:
		var v domain.KnowledgeLibraryBinding
		if err := decodePayload(obj, &v); err != nil {
			return err
		}
		v.LibraryID = obj.ID
		if _, err := database.KnowledgeLibrary(ctx, v.LibraryID); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return waitForDependency(fmt.Errorf("knowledge library dependency %s: %w", v.LibraryID, err))
			}
			return fmt.Errorf("knowledge library dependency %s: %w", v.LibraryID, err)
		}
		if _, err := database.Project(ctx, v.ProjectID); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return waitForDependency(fmt.Errorf("knowledge binding project dependency %s: %w", v.ProjectID, err))
			}
			return fmt.Errorf("knowledge binding project dependency %s: %w", v.ProjectID, err)
		}
		_, err := database.BindKnowledgeLibrary(ctx, v.LibraryID, v.ProjectID, v.BindingMode, v.UpdatedAt)
		return err
	case TypeKnowledge:
		var v domain.KnowledgeEntry
		if err := decodePayload(obj, &v); err != nil {
			return err
		}
		v.ID = obj.ID
		if store.IsManagedGlobalKnowledgeCategory(v.ID) {
			return nil
		}
		if err := normalizeSyncedKnowledgeScope(ctx, database, &v); errors.Is(err, errSyncedKnowledgeProjectDeleted) {
			return nil
		} else if err != nil {
			return knowledgeSyncDependency(err)
		}
		if v.Scope == "global" && !v.IsIndex && v.ID != store.GlobalKnowledgeRootID && (v.ParentID == "" || v.ParentID == store.GlobalKnowledgeRootID) {
			if exists {
				if current, err := database.Knowledge(ctx, v.ID); err == nil && store.IsManagedGlobalKnowledgeCategory(current.ParentID) {
					v.ParentID = current.ParentID
				}
			}
			if v.ParentID == "" || v.ParentID == store.GlobalKnowledgeRootID {
				v.ParentID = store.GlobalGeneralKnowledgeID
				if v.Type == "diagnostic" {
					v.ParentID = store.GlobalTechnicalLessonsKnowledgeID
				}
			}
		}
		v.SourceTaskID = ""
		v.SourceTurnID = ""
		if exists {
			return knowledgeSyncDependency(database.UpdateKnowledge(ctx, v))
		}
		return knowledgeSyncDependency(database.CreateKnowledge(ctx, v))
	case TypeKnowledgeProposal:
		var v domain.KnowledgeProposal
		if err := decodePayload(obj, &v); err != nil {
			return err
		}
		v.ID = obj.ID
		v.Proposed.ID = v.EntryID
		v.SourceTaskID, v.SourceTurnID = "", ""
		v.Proposed.SourceTaskID, v.Proposed.SourceTurnID = "", ""
		if err := normalizeSyncedKnowledgeScope(ctx, database, &v.Proposed); errors.Is(err, errSyncedKnowledgeProjectDeleted) {
			return nil
		} else if err != nil {
			return knowledgeSyncDependency(err)
		}
		if v.Proposed.Scope == "global" && (v.Proposed.ParentID == "" || v.Proposed.ParentID == store.GlobalKnowledgeRootID) {
			v.Proposed.ParentID = store.GlobalBehaviorLessonsKnowledgeID
			if v.Proposed.Type == "diagnostic" {
				v.Proposed.ParentID = store.GlobalTechnicalLessonsKnowledgeID
			}
		}
		if v.BaseEntry != nil {
			base := *v.BaseEntry
			base.SourceTaskID, base.SourceTurnID = "", ""
			if err := normalizeSyncedKnowledgeScope(ctx, database, &base); errors.Is(err, errSyncedKnowledgeProjectDeleted) {
				return nil
			} else if err != nil {
				return knowledgeSyncDependency(err)
			}
			v.BaseEntry = &base
		}
		return knowledgeSyncDependency(database.ImportKnowledgeProposal(ctx, v))
	case TypeSkill:
		var p skillPayload
		if err := decodePayload(obj, &p); err != nil {
			return err
		}
		p.Skill.ID = obj.ID
		if p.Skill.Scope != "project" || strings.TrimSpace(p.Skill.ProjectID) == "" {
			p.Skill.Scope = "global"
			p.Skill.ProjectID = ""
		} else if _, projectErr := database.Project(ctx, p.Skill.ProjectID); projectErr != nil {
			p.Skill.Scope = "global"
			p.Skill.ProjectID = ""
		}
		p.Skill.SourcePath = ""
		if exists {
			current, err := database.Skill(ctx, obj.ID)
			if err != nil {
				return err
			}
			// A peer predating portable auto_attach omits the field. Preserve
			// the local value in that case instead of importing the zero value
			// as an explicit disable.
			if !skillPayloadIncludesAutoAttach(obj.Payload) {
				p.Skill.AutoAttach = current.AutoAttach
			}
			remote := skillPayloadVersion(obj, p.Skill.Version)
			// Applying an object that changes nothing must not rewrite the
			// package: every re-delivery used to bump the version, and since
			// the export identity embeds that version, each bump queued
			// another upload and another pull — an unbounded version churn.
			// The version still advances to what the sender has seen, because
			// it is the watermark that keeps a later, lower-versioned event
			// from overwriting the content this device already received.
			if skillPayloadMatches(current, p.Skill, p.Files) {
				return database.AdvanceSkillVersion(ctx, obj.ID, current.Version, remote)
			}
			// An event produced before a newer local edit must not overwrite
			// it. The payload's version is what the sending device exported;
			// older peers omit it, so fall back to the wire source version.
			// With no version at all the event cannot be judged stale and the
			// content comparison above is the only defence.
			if remote > 0 && remote < current.Version {
				return nil
			}
			p.Skill.Version = current.Version
			p.Skill.PackageSlug = current.PackageSlug
			updated, err := database.UpdateSkillPackage(ctx, p.Skill, current.Version, p.Files)
			if err != nil {
				return err
			}
			// Keep the watermark at the highest version seen, even when the
			// applied content came from a much newer event than local + 1.
			return database.AdvanceSkillVersion(ctx, obj.ID, updated.Version, remote)
		}
		desired := p.Skill.Version
		if desired < 1 {
			desired = 1
		}
		if resurrectTombstone != "" {
			// A tombstoned object that still has a row is inconsistent state;
			// keep the tombstone blocking rather than guessing.
			if exists {
				return nil
			}
			p.Skill.Version = desired
			_, err := database.ResurrectSkillPackage(ctx, p.Skill, p.Files, resurrectTombstone)
			return err
		}
		p.Skill.Version = desired
		_, err := database.CreateSkillPackage(ctx, p.Skill, p.Files)
		return err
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
	if obj.Type == TypeKnowledge && store.IsManagedGlobalKnowledgeCategory(obj.ID) {
		return nil
	}
	_, err := database.ApplySyncTombstone(ctx, obj.Type, obj.ID, obj.IdempotencyKey, obj.SourceVersion, time.Now().UTC())
	return err
}

func sharedVersionNewer(objectType, candidate, deleted string) bool {
	if candidate == "" || deleted == "" || deleted == "unknown" {
		return false
	}
	switch objectType {
	case TypeKnowledge, TypeSkill, TypeEnvGroup, TypePromptOverride:
		candidateNumber, candidateErr := strconv.ParseInt(candidate, 10, 64)
		deletedNumber, deletedErr := strconv.ParseInt(deleted, 10, 64)
		return candidateErr == nil && deletedErr == nil && candidateNumber > deletedNumber
	default:
		candidateTime, candidateErr := time.Parse(time.RFC3339Nano, candidate)
		deletedTime, deletedErr := time.Parse(time.RFC3339Nano, deleted)
		return candidateErr == nil && deletedErr == nil && candidateTime.After(deletedTime)
	}
}

func normalizeSyncedKnowledgeScope(ctx context.Context, database *store.Store, v *domain.KnowledgeEntry) error {
	v.Scope = strings.TrimSpace(v.Scope)
	v.ProjectID = strings.TrimSpace(v.ProjectID)
	if v.ProjectID != "" {
		if _, err := database.Project(ctx, v.ProjectID); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				if _, tombstoneErr := database.SyncTombstone(ctx, TypeProject, v.ProjectID); tombstoneErr == nil {
					return fmt.Errorf("%w: %s", errSyncedKnowledgeProjectDeleted, v.ProjectID)
				} else if !errors.Is(tombstoneErr, sql.ErrNoRows) {
					return tombstoneErr
				}
			}
			return fmt.Errorf("knowledge project dependency %s: %w", v.ProjectID, err)
		}
		v.Scope = "project"
		return nil
	}
	switch v.Scope {
	case "global":
		return nil
	case "", "project":
		// Legacy profile-sync payloads removed ProjectID without changing Scope.
		// They were historically intended to be portable global fallbacks.
		v.Scope = "global"
		v.ParentID = ""
		v.ProductLineID = ""
		v.BranchScope = ""
		return nil
	default:
		return fmt.Errorf("%w: synced knowledge scope %q", store.ErrKnowledgeInvalidScope, v.Scope)
	}
}

func knowledgeSyncDependency(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, sql.ErrNoRows) || errors.Is(err, store.ErrKnowledgeParent) {
		return waitForDependency(err)
	}
	return err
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
