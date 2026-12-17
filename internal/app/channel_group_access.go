package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

// ErrChannelGroupWorkspaceInvalid reports a Workspace a group may not read: it
// is gone, belongs to a channel/system/knowledge Project, or is another
// device's read-only mirror.
var ErrChannelGroupWorkspaceInvalid = errors.New("channel_group_workspace_invalid")

// ChannelGroupWorkspace resolves a Workspace a group digital human may read,
// together with its Project. Any other Workspace is ErrChannelGroupWorkspaceInvalid.
func (s *Service) ChannelGroupWorkspace(ctx context.Context, workspaceID string) (domain.Workspace, domain.Project, error) {
	workspaceID = strings.TrimSpace(workspaceID)
	if workspaceID == "" {
		return domain.Workspace{}, domain.Project{}, ErrChannelGroupWorkspaceInvalid
	}
	workspace, err := s.store.Workspace(ctx, workspaceID)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Workspace{}, domain.Project{}, ErrChannelGroupWorkspaceInvalid
	}
	if err != nil {
		return domain.Workspace{}, domain.Project{}, err
	}
	project, err := s.store.Project(ctx, workspace.ProjectID)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Workspace{}, domain.Project{}, ErrChannelGroupWorkspaceInvalid
	}
	if err != nil {
		return domain.Workspace{}, domain.Project{}, err
	}
	if !domain.ChannelGroupWorkspaceSelectable(project, workspace) {
		return domain.Workspace{}, domain.Project{}, ErrChannelGroupWorkspaceInvalid
	}
	return workspace, project, nil
}

// ChannelGroupWorkspaceOptions lists every Workspace a group may select,
// ordered as "project / workspace".
func (s *Service) ChannelGroupWorkspaceOptions(ctx context.Context) ([]domain.ChannelGroupWorkspaceOption, error) {
	projects, err := s.store.ListProjects(ctx)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]domain.Project, len(projects))
	for _, project := range projects {
		byID[project.ID] = project
	}
	workspaces, err := s.store.ListWorkspaces(ctx, "")
	if err != nil {
		return nil, err
	}
	result := []domain.ChannelGroupWorkspaceOption{}
	for _, workspace := range workspaces {
		project, ok := byID[workspace.ProjectID]
		if !ok || !domain.ChannelGroupWorkspaceSelectable(project, workspace) {
			continue
		}
		result = append(result, domain.ChannelGroupWorkspaceOption{
			ID: workspace.ID, Name: workspace.Name, ProjectID: project.ID, ProjectName: project.Name,
			Transport: workspace.Transport, Locality: workspace.Locality,
		})
	}
	sort.SliceStable(result, func(i, j int) bool {
		if result[i].ProjectName != result[j].ProjectName {
			return result[i].ProjectName < result[j].ProjectName
		}
		if result[i].Name != result[j].Name {
			return result[i].Name < result[j].Name
		}
		return result[i].ID < result[j].ID
	})
	return result, nil
}

// validateChannelGroupTaskInput is the CreateTask gate for a channel group host
// Task that reads another Project's Workspace. The Task stays in its channel
// Project, so the channel's hosting rules (TaskChannelHosted, closed knowledge,
// workspace and collaboration MCP domains) keep applying; only the execution
// directory moves, and only read-only.
func (s *Service) validateChannelGroupTaskInput(ctx context.Context, project domain.Project, workspace domain.Workspace, input CreateTaskInput) error {
	if project.ProjectType != "channel" || !input.AllowSystemProject {
		return fmt.Errorf("workspace does not belong to project")
	}
	if strings.TrimSpace(input.Filesystem) != "read-only" || strings.TrimSpace(input.Approval) != "never" ||
		strings.TrimSpace(input.CollaborationMode) != "single" || input.MaxAgents > 1 {
		return fmt.Errorf("群聊只读工作区只能以只读、免审批、单 Agent 方式运行")
	}
	if _, _, err := s.ChannelGroupWorkspace(ctx, workspace.ID); err != nil {
		return fmt.Errorf("群聊只读工作区不可用：%w", err)
	}
	return nil
}

// channelGroupTarget is where a channel group host Task runs from its next
// Turn: the group's business Workspace, or the channel's execution Workspace
// when the group has none or the saved one is no longer valid.
type channelGroupTarget struct {
	Host        store.ChannelGroupHost
	WorkspaceID string
	Label       string
}

// Business reports whether the target is a business Workspace rather than the
// channel's own execution Workspace.
func (target channelGroupTarget) Business() bool {
	return target.WorkspaceID != "" && target.WorkspaceID != target.Host.HostWorkspaceID
}

// channelGroupHostTarget resolves the target of a channel group host Task. ok
// is false for every other Task.
func (s *Service) channelGroupHostTarget(ctx context.Context, taskID string) (channelGroupTarget, bool, error) {
	host, err := s.store.ChannelGroupHostForTask(ctx, taskID)
	if errors.Is(err, sql.ErrNoRows) {
		return channelGroupTarget{}, false, nil
	}
	if err != nil {
		return channelGroupTarget{}, false, err
	}
	access, err := s.store.ChannelGroupAccess(ctx, host.InstanceID, host.ChatID)
	if err != nil {
		return channelGroupTarget{}, false, err
	}
	target := channelGroupTarget{Host: host, WorkspaceID: host.HostWorkspaceID, Label: "渠道默认工作区"}
	if access.WorkspaceID != "" {
		workspace, project, wsErr := s.ChannelGroupWorkspace(ctx, access.WorkspaceID)
		switch {
		case wsErr == nil:
			target.WorkspaceID = workspace.ID
			target.Label = project.Name + " / " + workspace.Name
		case errors.Is(wsErr, ErrChannelGroupWorkspaceInvalid):
			log.Printf("channel group %s: selected workspace %s is no longer valid; task %s stays in the channel workspace", host.ConversationID, access.WorkspaceID, taskID)
		default:
			return channelGroupTarget{}, false, wsErr
		}
	}
	return target, true, nil
}

// errChannelGroupAgy refuses an agy model for a group host whose next Turn
// runs in a business read-only Workspace: agy cannot run read-only there.
var errChannelGroupAgy = errors.New("agy 模型不能在群聊只读业务工作区里运行")

// runtimeIsAgy reports whether a runtime runs on the agy backend.
func runtimeIsAgy(snapshot domain.RuntimeConfigSnapshot) bool {
	return snapshot.Backend == "agy" || snapshot.ModelSource() == domain.ModelSourceAgyNative
}

// channelGroupRefusesAgy reports whether the Task is a channel group host
// whose next Turn runs in a business read-only Workspace, where an agy model
// must never become its runtime. label names that Workspace. A read failure
// refuses agy (fail closed): the Task then simply stays off agy.
func (s *Service) channelGroupRefusesAgy(ctx context.Context, task domain.Task) (string, bool) {
	if task.ID == petTaskID {
		return "", false
	}
	target, ok, err := s.channelGroupHostTarget(ctx, task.ID)
	if err != nil {
		log.Printf("task %s: read channel group workspace for the agy check: %v", task.ID, err)
		return "", true
	}
	if !ok || !target.Business() {
		return "", false
	}
	return target.Label, true
}

// prepareChannelGroupHostTurn applies the group's current access to a channel
// group host Task at the start of each of its Turns. The Task moves to the
// group's business Workspace, or back to the channel's execution Workspace
// when the group has none or the saved one is no longer valid (fail closed: no
// business code is readable then). The move also pins read-only, never and a
// single Agent, and retires the old backend session when the directory
// changes. A Turn already running is never touched: the move happens here,
// while this Turn is still preparing.
//
// Tasks that are not a channel group host return without change.
func (s *Service) prepareChannelGroupHostTurn(ctx context.Context, task *domain.Task, turn *domain.Turn) error {
	resolved, ok, err := s.channelGroupHostTarget(ctx, task.ID)
	if err != nil {
		return fmt.Errorf("读取群聊只读工作区失败：%w", err)
	}
	if !ok {
		return nil
	}
	target, label := resolved.WorkspaceID, resolved.Label
	if strings.TrimSpace(target) == "" {
		return nil
	}
	if resolved.Business() {
		snapshot, snapshotErr := s.store.RuntimeSnapshot(ctx, turn.RuntimeConfigSnapshotID)
		if snapshotErr != nil {
			return snapshotErr
		}
		if runtimeIsAgy(snapshot) {
			return fmt.Errorf("agy 模型不能在群聊只读业务工作区「%s」里运行，请在渠道设置换用其他模型，或把该群的只读工作区改为「无」", label)
		}
	}
	previousWorkspace := task.WorkspaceID
	changed, err := s.store.MoveChannelGroupHostWorkspace(ctx, task.ID, turn.ID, target, s.now().UTC())
	if errors.Is(err, store.ErrActiveTurn) {
		return fmt.Errorf("该群聊任务还有其他运行中的 Turn，暂时无法切换只读工作区")
	}
	if err != nil {
		return fmt.Errorf("切换群聊只读工作区失败：%w", err)
	}
	if !changed {
		return nil
	}
	updatedTask, err := s.store.Task(ctx, task.ID)
	if err != nil {
		return err
	}
	updatedTurn, err := s.store.Turn(ctx, turn.ID)
	if err != nil {
		return err
	}
	*task, *turn = updatedTask, updatedTurn
	if previousWorkspace != target {
		s.noteTaskRuntimeChange(ctx, task.ID, "channel_group_workspace_changed",
			fmt.Sprintf("群聊只读工作区已切换为「%s」，本轮起生效，已重置旧会话", label),
			map[string]any{"from_workspace_id": previousWorkspace, "to_workspace_id": target, "trigger": "channel_group_access"})
	}
	return nil
}

// channelGroupKnowledge is the group digital human's knowledge: the project
// knowledge of the Project that owns the group's read-only Workspace, and only
// when the group switched it on. Global knowledge, other Projects and bound
// libraries are never included. A missing or no longer valid Workspace, an
// unready vault space, and any unknown conversation read as empty; a read
// failure is returned so the caller leaves the knowledge block empty.
func (s *Service) channelGroupKnowledge(ctx context.Context, instanceID, conversationID string) ([]domain.KnowledgeEntry, error) {
	conversation, err := s.store.ChannelConversation(ctx, strings.TrimSpace(conversationID))
	if errors.Is(err, sql.ErrNoRows) {
		return []domain.KnowledgeEntry{}, nil
	}
	if err != nil {
		return nil, err
	}
	if conversation.InstanceID != strings.TrimSpace(instanceID) || strings.TrimSpace(conversation.ExternalChatID) == "" {
		return []domain.KnowledgeEntry{}, nil
	}
	access, err := s.store.ChannelGroupAccess(ctx, conversation.InstanceID, conversation.ExternalChatID)
	if err != nil {
		return nil, err
	}
	if !access.KnowledgeEnabled || access.WorkspaceID == "" {
		return []domain.KnowledgeEntry{}, nil
	}
	_, project, err := s.ChannelGroupWorkspace(ctx, access.WorkspaceID)
	if errors.Is(err, ErrChannelGroupWorkspaceInvalid) {
		log.Printf("channel group %s: knowledge workspace %s is no longer valid; knowledge left empty", conversation.ID, access.WorkspaceID)
		return []domain.KnowledgeEntry{}, nil
	}
	if err != nil {
		return nil, err
	}
	if s.readSourceIsVault("project", project.ID) && project.KnowledgeState != domain.KnowledgeStateReady {
		return []domain.KnowledgeEntry{}, nil
	}
	entries, err := s.channelScopeEntries(ctx, "project", project.ID)
	if err != nil {
		return nil, err
	}
	result := make([]domain.KnowledgeEntry, 0, len(entries))
	seen := map[string]bool{}
	for _, entry := range entries {
		if entry.Scope != "project" || entry.ProjectID != project.ID {
			continue
		}
		appendUniqueKnowledgeEntries(&result, seen, []domain.KnowledgeEntry{entry})
	}
	return result, nil
}

// channelKnowledgeScoped reports whether a Turn's knowledge comes from the
// channel rules instead of the Task's Project. That is every channel-hosted
// route, and also a group route to a channel-owned Task (a continuation of the
// group host lives in the channel Project and is bound as a Task route): it
// still answers the group, so the group's access applies, not the channel
// Project plus global knowledge. A group bound to an ordinary Task keeps that
// Task's own knowledge.
func (s *Service) channelKnowledgeScoped(ctx context.Context, task domain.Task, channelContext map[string]any) bool {
	if len(channelContext) == 0 {
		return false
	}
	if channelRouteMode(channelContext) != "task_route" {
		return true
	}
	if strings.TrimSpace(fmt.Sprint(channelContext["endpoint"])) != domain.ChannelEndpointGroupDigitalHuman {
		return false
	}
	project, err := s.store.Project(ctx, task.ProjectID)
	// A read error fails closed onto the narrower channel scope.
	return err != nil || project.ProjectType == "channel"
}
