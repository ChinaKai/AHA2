package sync

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

type graphEnvelope struct {
	OwnerDeviceID string          `json:"owner_device_id"`
	ProjectID     string          `json:"project_id"`
	TaskID        string          `json:"task_id,omitempty"`
	Value         json.RawMessage `json:"value"`
}
type workspaceMetadata struct {
	ID            string    `json:"id"`
	ProjectID     string    `json:"project_id"`
	Name          string    `json:"name"`
	Transport     string    `json:"transport"`
	SSHHost       string    `json:"ssh_host,omitempty"`
	SSHUser       string    `json:"ssh_user,omitempty"`
	SSHPort       int       `json:"ssh_port,omitempty"`
	SSHAuth       string    `json:"ssh_auth,omitempty"`
	SSHConfigured bool      `json:"ssh_password_configured,omitempty"`
	Distro        string    `json:"distro,omitempty"`
	OwnerDeviceID string    `json:"owner_device_id"`
	ReadOnly      bool      `json:"read_only"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

func conversationObjectKey(deviceID string, item domain.ConversationItem) string {
	return TypeConversation + ":" + deviceID + ":" + item.ID + ":" + timeVersion(item.CreatedAt)
}

func emitGraphObject(emit func(domain.SyncObject) error, deviceID, kind, id, projectID, taskID string, value any, version string) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	envelopeRaw, err := json.Marshal(graphEnvelope{OwnerDeviceID: deviceID, ProjectID: projectID, TaskID: taskID, Value: raw})
	if err != nil {
		return err
	}
	return emit(domain.SyncObject{Type: kind, ID: id, Operation: "upsert", Payload: envelopeRaw, RemoteVersion: version, IdempotencyKey: kind + ":" + id + ":" + version})
}

type taskHistoryExporter struct {
	device, project, task string
	emit                  func(domain.SyncObject) error
}

func (e taskHistoryExporter) add(kind, id string, item any, version time.Time) error {
	return emitGraphObject(e.emit, e.device, kind, e.device+":"+id, e.project, e.task, item, timeVersion(version))
}

func (e taskHistoryExporter) round(item domain.TaskRound) error {
	return e.add(TypeRound, item.ID, item, item.FinishedAt)
}

func (e taskHistoryExporter) turn(item domain.Turn) error {
	item.BackendSessionID = ""
	item.RuntimeConfigSnapshotID = ""
	item.Instruction = ""
	item.PromptSnapshot = ""
	item.InboxBatchID = ""
	return e.add(TypeTurn, item.ID, item, item.FinishedAt)
}

// backendStreamRoute marks a Turn's transient stream placeholder. The source
// replaces or deletes it within the Turn and conversation rows have no
// delete propagation, so it stays a local live display and never syncs.
const backendStreamRoute = "backend_stream"

// isBackendStreamObject reports whether a queued sync object carries a
// backend_stream placeholder. An outbox filled before task-1098 can still hold
// some; they are dropped instead of pushed.
func isBackendStreamObject(obj domain.SyncObject) bool {
	if obj.Type != TypeConversation || obj.Operation == "delete" {
		return false
	}
	var envelope graphEnvelope
	if json.Unmarshal(obj.Payload, &envelope) != nil {
		return false
	}
	var item struct {
		RouteKind string `json:"route_kind"`
	}
	return json.Unmarshal(envelope.Value, &item) == nil && item.RouteKind == backendStreamRoute
}

func (e taskHistoryExporter) conversation(item domain.ConversationItem) error {
	if item.RouteKind == backendStreamRoute {
		return nil
	}
	item.Sequence = 0
	item.Payload = nil
	return e.add(TypeConversation, item.ID, item, item.CreatedAt)
}

func walkTaskGraph(ctx context.Context, database *store.Store, deviceID string, projects []domain.Project, excludedProjects map[string]bool, pendingConversations map[string][]domain.ConversationItem, pendingOnly, metadataOnly bool, window *graphExportWindow, emit func(domain.SyncObject) error) error {
	add := func(kind, id, projectID, taskID string, value any, version string) error {
		return emitGraphObject(emit, deviceID, kind, id, projectID, taskID, value, version)
	}
	if window != nil {
		projects = slices.Clone(projects)
		slices.SortFunc(projects, func(a, b domain.Project) int { return strings.Compare(a.ID, b.ID) })
	}
	for _, project := range projects {
		if excludedProjects[project.ID] || (window != nil && project.ID < window.cursor.project) {
			continue
		}
		if window == nil {
			project.DefaultWorkspaceID = ""
			project.KnowledgeRevision = 0
			if err := add(TypeProject, project.ID, project.ID, "", project, timeVersion(project.UpdatedAt)); err != nil {
				return err
			}
			workspaces, err := database.ListWorkspaces(ctx, project.ID)
			if err != nil {
				return err
			}
			for _, workspace := range workspaces {
				if workspace.ReadOnly || (workspace.OwnerDeviceID != "" && workspace.OwnerDeviceID != deviceID) {
					continue
				}
				meta := workspaceMetadata{
					ID: workspace.ID, ProjectID: workspace.ProjectID, Name: workspace.Name, Transport: workspace.Transport,
					SSHHost: workspace.SSHHost, SSHUser: workspace.SSHUser, SSHPort: workspace.SSHPort,
					SSHAuth: workspace.SSHAuth, SSHConfigured: workspace.SSHPasswordConfigured, Distro: workspace.Distro,
					OwnerDeviceID: deviceID, ReadOnly: true, CreatedAt: workspace.CreatedAt, UpdatedAt: workspace.UpdatedAt,
				}
				if err := add(TypeWorkspace, deviceID+":"+workspace.ID, project.ID, "", meta, timeVersion(workspace.UpdatedAt)); err != nil {
					return err
				}
			}
		}
		tasks, err := database.ListSyncGraphTasks(ctx, project.ID)
		if err != nil {
			return err
		}
		if window != nil {
			slices.SortFunc(tasks, func(a, b domain.Task) int { return strings.Compare(a.ID, b.ID) })
		}
		for _, task := range tasks {
			if task.ReadOnly || (window != nil && project.ID == window.cursor.project && task.ID < window.cursor.task) {
				continue
			}
			prefix := deviceID + ":"
			if window == nil {
				task.Code = ""
				task.RuntimeConfigSnapshotID = ""
				task.WorktreeDir = ""
				task.TaskWorkspacePath = ""
				task.OwnerDeviceID = deviceID
				task.ReadOnly = true
				if err := add(TypeTask, prefix+task.ID, project.ID, task.ID, task, timeVersion(task.UpdatedAt)); err != nil {
					return err
				}
				agents, err := database.ListTaskAgents(ctx, task.ID)
				if err != nil {
					return err
				}
				for _, agent := range agents {
					agent.RuntimeConfigSnapshotID = ""
					agent.Backend = ""
					agent.ModelSource = ""
					agent.ModelID = ""
					agent.ModelName = ""
					agent.WireModel = ""
					agent.CodexAccountID = ""
					agent.ReasoningEffort = ""
					agent.StreamIdleTimeoutMS = 0
					agent.StreamMaxRetries = 0
					agent.Filesystem = ""
					agent.Approval = ""
					agent.RuntimeConfigValid = false
					agent.RuntimeConfigError = ""
					agent.UnreadCount = 0
					if err := add(TypeTaskAgent, prefix+task.ID+":"+agent.AgentID, project.ID, task.ID, agent, timeVersion(agent.UpdatedAt)); err != nil {
						return err
					}
				}
			}
			history := taskHistoryExporter{device: deviceID, project: project.ID, task: task.ID, emit: emit}
			if window != nil {
				if err := window.walkHistory(ctx, database, history); err != nil {
					return err
				}
				continue
			}
			if !metadataOnly {
				rounds, err := database.SyncRounds(ctx, task.ID)
				if err != nil {
					return err
				}
				for _, round := range rounds {
					if err := history.round(round); err != nil {
						return err
					}
				}
				turns, err := database.SyncTurns(ctx, task.ID)
				if err != nil {
					return err
				}
				for _, turn := range turns {
					if err := history.turn(turn); err != nil {
						return err
					}
				}
				conversation := pendingConversations[task.ID]
				if !pendingOnly {
					conversation, err = database.SyncConversation(ctx, task.ID)
					if err != nil {
						return err
					}
				}
				for _, item := range conversation {
					if err := history.conversation(item); err != nil {
						return err
					}
				}
			}
			memory, err := database.TaskMemory(ctx, task.ID)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			if err == nil {
				memory.Extra = nil
				if err := add(TypeTaskMemory, prefix+task.ID, project.ID, task.ID, memory, timeVersion(memory.UpdatedAt)); err != nil {
					return err
				}
			}
			hardwareGroups, err := database.HardwareGroups(ctx, task.ID)
			if err != nil {
				return err
			}
			for _, group := range hardwareGroups {
				group.CredentialRef = ""
				group.Access = domain.HardwareAccessReadOnly
				if err := add(TypeHardware, prefix+task.ID+":"+group.ID, project.ID, task.ID, group, timeVersion(group.UpdatedAt)); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// conversationFullScanThreshold bounds the random row lookups used to load a
// small set of new conversation items. A large first-sync backlog is cheaper
// to read with one sequential table scan. It is a variable so tests can cover
// both paths with a small history.
var conversationFullScanThreshold = 2000

// pendingConversationItems returns the conversation rows that still need an
// export envelope, grouped by task. A large history is mostly immutable for
// sync purposes: its idempotency key includes the creation time, not the
// mutable payload. The covering task index provides the full (id, created_at)
// identity list without touching row pages, and the applied-key range removes
// exactly the identities already exported, so summaries are loaded only for
// genuinely new rows.
func pendingConversationItems(ctx context.Context, database *store.Store, deviceID string, taskIDs []string) (map[string][]domain.ConversationItem, error) {
	prefix := TypeConversation + ":" + deviceID + ":"
	// The idempotency key carries the row's created_at version, so the filter
	// compares the full identity. A row can keep its id while its version
	// changes: FinalizeTurnReply rewrites created_at when it replaces a
	// placeholder with the durable reply.
	appliedKeys := map[string]struct{}{}
	if err := database.ForEachSyncAppliedKeyRange(ctx, prefix, func(key string) error {
		appliedKeys[key] = struct{}{}
		return nil
	}); err != nil {
		return nil, err
	}
	var unappliedIDs []string
	if err := database.ForEachConversationSyncIdentityForTasks(ctx, taskIDs, func(id string, createdAt time.Time) error {
		identity := conversationObjectKey(deviceID, domain.ConversationItem{ID: id, CreatedAt: createdAt})
		if _, ok := appliedKeys[identity]; !ok {
			unappliedIDs = append(unappliedIDs, id)
		}
		return nil
	}); err != nil {
		return nil, err
	}
	if len(unappliedIDs) == 0 {
		return nil, nil
	}
	var items []domain.ConversationItem
	if len(unappliedIDs) <= conversationFullScanThreshold {
		loaded, err := database.ConversationItemsByID(ctx, unappliedIDs)
		if err != nil {
			return nil, err
		}
		items = loaded
	} else {
		pendingIDs := make(map[string]struct{}, len(unappliedIDs))
		for _, id := range unappliedIDs {
			pendingIDs[id] = struct{}{}
		}
		if err := database.ForEachConversationMetadata(ctx, func(item domain.ConversationItem) error {
			if _, ok := pendingIDs[item.ID]; ok {
				items = append(items, item)
			}
			return nil
		}); err != nil {
			return nil, err
		}
		ids := make([]string, len(items))
		for index := range items {
			ids[index] = items[index].ID
		}
		summaries, err := database.SyncConversationSummaries(ctx, ids)
		if err != nil {
			return nil, err
		}
		for index := range items {
			items[index].Summary = summaries[items[index].ID]
		}
	}
	result := make(map[string][]domain.ConversationItem)
	for _, item := range items {
		result[item.TaskID] = append(result[item.TaskID], item)
	}
	if len(result) == 0 {
		return nil, nil
	}
	return result, nil
}

func applyTaskGraphObject(ctx context.Context, database *store.Store, obj domain.SyncObject) error {
	if obj.Operation == "delete" {
		ownerDeviceID, sourceID, ok := strings.Cut(obj.ID, ":")
		if !ok || strings.TrimSpace(ownerDeviceID) == "" || strings.TrimSpace(sourceID) == "" || (obj.Type != TypeTask && obj.Type != TypeWorkspace) {
			return errors.New("invalid owned task graph tombstone")
		}
		syncKey := obj.IdempotencyKey
		if syncKey == "" {
			syncKey = obj.EventID
		}
		localWorkspaceID := ""
		if obj.Type == TypeWorkspace {
			localWorkspaceID = syncedWorkspaceID(ownerDeviceID, sourceID)
		}
		return database.ApplyRemoteGraphDelete(ctx, obj.Type, ownerDeviceID, sourceID, localWorkspaceID, syncKey, obj.SourceVersion, time.Now().UTC())
	}
	var envelope graphEnvelope
	if err := json.Unmarshal(obj.Payload, &envelope); err != nil {
		return fmt.Errorf("decode %s graph envelope: %w", obj.Type, err)
	}
	if envelope.ProjectID == "" || len(envelope.Value) == 0 {
		return errors.New("invalid task graph dependency metadata")
	}
	if obj.Type == TypeProject {
		var project domain.Project
		if err := json.Unmarshal(envelope.Value, &project); err != nil {
			return err
		}
		project.ID = envelope.ProjectID
		project.DefaultWorkspaceID = ""
		local, lookupErr := database.Project(ctx, project.ID)
		switch {
		case errors.Is(lookupErr, sql.ErrNoRows):
			// knowledge_state describes this device's vault space, not the
			// synced project. A replayed project must be provisioned locally;
			// trusting the exporter's ready state would let an archived ID
			// bypass that check and leave a live/archive mapping collision.
			project.KnowledgeState = domain.KnowledgeStateUninitialized
			return database.CreateProject(ctx, project)
		case lookupErr != nil:
			return lookupErr
		default:
			// Updates keep the local lifecycle: the remote snapshot cannot
			// mark a local space ready or reset a healthy one.
			project.KnowledgeState = local.KnowledgeState
			return database.UpdateProject(ctx, project)
		}
	}
	if envelope.OwnerDeviceID == "" {
		return errors.New("remote task graph object has no owner_device_id")
	}
	if _, err := database.Project(ctx, envelope.ProjectID); err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: project dependency %s: %w", store.ErrDatabaseUnavailable, envelope.ProjectID, err)
		}
		if _, tombstoneErr := database.SyncTombstone(ctx, TypeProject, envelope.ProjectID); tombstoneErr == nil {
			return nil
		} else if !errors.Is(tombstoneErr, sql.ErrNoRows) {
			return fmt.Errorf("%w: project tombstone %s: %w", store.ErrDatabaseUnavailable, envelope.ProjectID, tombstoneErr)
		}
		return waitForDependency(fmt.Errorf("project dependency %s: %w", envelope.ProjectID, err))
	}
	if obj.Type == TypeWorkspace {
		var meta workspaceMetadata
		if err := json.Unmarshal(envelope.Value, &meta); err != nil {
			return err
		}
		if meta.OwnerDeviceID != envelope.OwnerDeviceID {
			return errors.New("workspace owner_device_id mismatch")
		}
		if obj.ID != ownedGraphWireID(envelope.OwnerDeviceID, meta.ID) {
			return errors.New("workspace wire ownership mismatch")
		}
		return database.UpsertSyncedWorkspaceFromSource(ctx, domain.Workspace{
			ID: syncedWorkspaceID(envelope.OwnerDeviceID, meta.ID), ProjectID: envelope.ProjectID, Name: meta.Name,
			Locality: "remote", Transport: meta.Transport, SSHHost: meta.SSHHost, SSHUser: meta.SSHUser,
			SSHPort: meta.SSHPort, SSHAuth: meta.SSHAuth, SSHPasswordConfigured: meta.SSHConfigured,
			Distro: meta.Distro, OwnerDeviceID: envelope.OwnerDeviceID, ReadOnly: true,
			CreatedAt: meta.CreatedAt, UpdatedAt: meta.UpdatedAt,
		}, meta.ID)
	}
	if envelope.TaskID == "" {
		return errors.New("remote task graph object has no task_id")
	}
	if obj.Type != TypeTask {
		exists, err := database.RemoteTaskObjectExists(ctx, envelope.OwnerDeviceID, TypeTask, envelope.TaskID)
		if err != nil {
			return fmt.Errorf("%w: task dependency %s: %w", store.ErrDatabaseUnavailable, envelope.TaskID, err)
		}
		if !exists {
			deleted, tombstoneErr := database.RemoteGraphTombstoned(ctx, TypeTask, ownedGraphWireID(envelope.OwnerDeviceID, envelope.TaskID))
			if tombstoneErr != nil {
				return fmt.Errorf("%w: task tombstone %s: %w", store.ErrDatabaseUnavailable, envelope.TaskID, tombstoneErr)
			}
			if deleted {
				return nil
			}
			return waitForDependency(fmt.Errorf("task dependency %s is missing", envelope.TaskID))
		}
	} else if obj.ID != ownedGraphWireID(envelope.OwnerDeviceID, envelope.TaskID) {
		return errors.New("task wire ownership mismatch")
	}
	value := append(json.RawMessage(nil), envelope.Value...)
	switch obj.Type {
	case TypeTask:
		var task domain.Task
		if err := json.Unmarshal(value, &task); err != nil {
			return err
		}
		task.OwnerDeviceID = envelope.OwnerDeviceID
		task.ReadOnly = true
		task.WorkspaceID = syncedWorkspaceID(envelope.OwnerDeviceID, task.WorkspaceID)
		task.RuntimeConfigSnapshotID = ""
		task.WorktreeDir = ""
		task.TaskWorkspacePath = ""
		value, _ = json.Marshal(task)
	case TypeTaskAgent:
		var agent domain.TaskAgent
		if err := json.Unmarshal(value, &agent); err != nil {
			return err
		}
		agent.RuntimeConfigSnapshotID = ""
		agent.Backend = ""
		agent.ModelSource = ""
		agent.ModelID = ""
		agent.ModelName = ""
		agent.WireModel = ""
		agent.CodexAccountID = ""
		agent.ReasoningEffort = ""
		agent.StreamIdleTimeoutMS = 0
		agent.StreamMaxRetries = 0
		agent.Filesystem = ""
		agent.Approval = ""
		agent.RuntimeConfigValid = false
		agent.RuntimeConfigError = ""
		agent.UnreadCount = 0
		value, _ = json.Marshal(agent)
	case TypeTurn:
		var turn domain.Turn
		if err := json.Unmarshal(value, &turn); err != nil {
			return err
		}
		turn.BackendSessionID = ""
		turn.RuntimeConfigSnapshotID = ""
		turn.Instruction = ""
		turn.PromptSnapshot = ""
		turn.InboxBatchID = ""
		value, _ = json.Marshal(turn)
	case TypeConversation:
		var item domain.ConversationItem
		if err := json.Unmarshal(value, &item); err != nil {
			return err
		}
		// A sender from before task-1098 can still export a placeholder;
		// it would never be removed here.
		if item.RouteKind == backendStreamRoute {
			return nil
		}
		item.Sequence = 0
		item.Payload = nil
		value, _ = json.Marshal(item)
	case TypeTaskMemory:
		var memory domain.TaskMemory
		if err := json.Unmarshal(value, &memory); err != nil {
			return err
		}
		memory.Extra = nil
		value, _ = json.Marshal(memory)
	case TypeHardware:
		var group domain.HardwareGroup
		if err := json.Unmarshal(value, &group); err != nil {
			return err
		}
		if obj.ID != ownedGraphWireID(envelope.OwnerDeviceID, envelope.TaskID)+":"+group.ID {
			return errors.New("hardware wire ownership mismatch")
		}
		group.TaskID = envelope.TaskID
		group.ResourceID = ""
		group.CredentialRef = ""
		group.Access = domain.HardwareAccessReadOnly
		value, _ = json.Marshal(group)
	}
	return database.UpsertRemoteTaskObject(ctx, store.RemoteTaskObject{OwnerDeviceID: envelope.OwnerDeviceID, ObjectType: obj.Type, ObjectID: sourceGraphObjectID(obj.Type, obj.ID, envelope.TaskID), TaskID: envelope.TaskID, ProjectID: envelope.ProjectID, Payload: value, UpdatedAt: time.Now().UTC()})
}

func syncedWorkspaceID(deviceID, sourceID string) string {
	sum := sha256.Sum256([]byte(deviceID + "\x00" + sourceID))
	return "syncws_" + hex.EncodeToString(sum[:10])
}
func sourceGraphObjectID(kind, wireID, taskID string) string {
	if kind == TypeTask {
		return taskID
	}
	return wireID
}

func ownedGraphWireID(ownerDeviceID, sourceID string) string {
	return ownerDeviceID + ":" + sourceID
}
