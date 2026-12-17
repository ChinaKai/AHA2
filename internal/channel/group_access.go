package channel

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

var (
	// ErrGroupKnowledgeNeedsWorkspace refuses project knowledge without a
	// business Workspace: the Workspace is what names the Project.
	ErrGroupKnowledgeNeedsWorkspace = errors.New("channel_group_knowledge_requires_workspace")
	// ErrGroupManagedByTask refuses group access on a group an ordinary Task is
	// bound to; that Task owns the group's Workspace and knowledge.
	ErrGroupManagedByTask = errors.New("channel_group_managed_by_task")
	// ErrGroupChatInvalid is a malformed chat ID.
	ErrGroupChatInvalid = errors.New("channel_group_chat_invalid")
)

// GroupRuntimeIncompatibleError reports that the channel's model cannot run in
// the selected Workspace. The save is refused so the owner learns it now
// instead of from a failed Turn in the group.
type GroupRuntimeIncompatibleError struct{ Detail string }

func (e GroupRuntimeIncompatibleError) Error() string { return e.Detail }

// GroupAccessResult is a saved group access as the owner sees it.
type GroupAccessResult struct {
	Access  domain.ChannelGroupAccess `json:"group_access"`
	Changed bool                      `json:"changed"`
}

// SetGroupAccess saves one group's read-only business Workspace and its
// project knowledge switch. Both take effect from the group's next Turn: a
// running Turn is never interrupted, the next one moves the group host Task
// and reads knowledge with the new setting. The group may not have talked yet;
// the first message then creates the host Task with this access.
func (s *Service) SetGroupAccess(ctx context.Context, ownerID, instanceID, chatID, workspaceID string, knowledgeEnabled bool) (GroupAccessResult, error) {
	chatID, workspaceID = strings.TrimSpace(chatID), strings.TrimSpace(workspaceID)
	instance, err := s.store.ChannelInstance(ctx, instanceID)
	if err != nil || instance.OwnerID != ownerID || instance.Retired {
		return GroupAccessResult{}, sql.ErrNoRows
	}
	if chatID == "" || len(chatID) > 256 || (instance.ProviderKey == "feishu" && !validFeishuGroupID(chatID)) {
		return GroupAccessResult{}, ErrGroupChatInvalid
	}
	if knowledgeEnabled && workspaceID == "" {
		return GroupAccessResult{}, ErrGroupKnowledgeNeedsWorkspace
	}
	if known, err := s.store.ChannelGroupKnown(ctx, instance.ID, chatID); err != nil {
		return GroupAccessResult{}, err
	} else if !known {
		return GroupAccessResult{}, store.ErrChannelGroupUnknown
	}
	managed, err := s.groupManagedByTask(ctx, instance, chatID)
	if err != nil {
		return GroupAccessResult{}, err
	}
	if managed {
		return GroupAccessResult{}, ErrGroupManagedByTask
	}
	previous, err := s.store.ChannelGroupAccess(ctx, instance.ID, chatID)
	if err != nil {
		return GroupAccessResult{}, err
	}
	if workspaceID != "" {
		if s.application == nil {
			return GroupAccessResult{}, fmt.Errorf("channel application is unavailable")
		}
		if _, _, err := s.application.ChannelGroupWorkspace(ctx, workspaceID); err != nil {
			return GroupAccessResult{}, err
		}
		if workspaceID != previous.WorkspaceID {
			if err := s.checkGroupWorkspaceRuntime(ctx, instance, chatID, workspaceID); err != nil {
				return GroupAccessResult{}, err
			}
		}
	}
	saved, err := s.store.SetChannelGroupAccess(ctx, instance.ID, ownerID, chatID, workspaceID, knowledgeEnabled, s.now().UTC())
	if err != nil {
		return GroupAccessResult{}, err
	}
	view, err := s.groupAccessView(ctx, saved, false)
	if err != nil {
		return GroupAccessResult{}, err
	}
	return GroupAccessResult{
		Access:  view,
		Changed: previous.WorkspaceID != saved.WorkspaceID || previous.KnowledgeEnabled != saved.KnowledgeEnabled,
	}, nil
}

// checkGroupWorkspaceRuntime refuses a Workspace the channel's model cannot run
// in. agy keeps its read-only baseline in the channel's own Workspace, so it
// never runs in a business Workspace; any other choice must resolve for the
// target machine exactly as a new host Task would. The group's current host
// Task is checked too, because its next Turn moves with its current model.
func (s *Service) checkGroupWorkspaceRuntime(ctx context.Context, instance domain.ChannelInstance, chatID, workspaceID string) error {
	choice, err := s.resolveChannelRuntimeForWorkspace(ctx, instance, workspaceID)
	if err != nil {
		return GroupRuntimeIncompatibleError{Detail: "渠道模型无法在所选工作区运行：" + err.Error()}
	}
	if choice.ModelSource == domain.ModelSourceAgyNative || choice.Model.Backend == "agy" {
		return GroupRuntimeIncompatibleError{Detail: "agy 模型不能在群聊只读业务工作区里运行，请先在渠道设置换用其他模型"}
	}
	hostTaskID, err := s.groupHostTaskID(ctx, instance, chatID)
	if err != nil || hostTaskID == "" {
		return err
	}
	agent, err := s.store.TaskAgent(ctx, hostTaskID, "main")
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	snapshot, err := s.store.RuntimeSnapshot(ctx, agent.RuntimeConfigSnapshotID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if snapshot.Backend == "agy" {
		return GroupRuntimeIncompatibleError{Detail: "该群当前任务使用 agy 模型，不能切到只读业务工作区，请先在渠道设置换用其他模型"}
	}
	if snapshot.ModelSource() == domain.ModelSourceClaudeNative || snapshot.EnvGroupID == domain.ClaudeNativeEnvGroupID {
		var cache channelClaudeNativeAuthCache
		if available, detail := s.cachedChannelClaudeNativeAvailable(ctx, workspaceID, &cache); !available {
			return GroupRuntimeIncompatibleError{Detail: "该群当前任务使用 Claude Code 原生登录，所选工作区不可用：" + channelClaudeNativeUnavailableError(detail).Error()}
		}
	}
	return nil
}

// checkGroupsAllowRuntime refuses a channel model change that would put an
// agy primary on a group whose read-only business Workspace is selected. It is
// the settings-side half of the rule SetGroupAccess enforces when a Workspace
// is chosen: agy never runs in a business Workspace, whichever of the two is
// changed second. Groups bound to an ordinary Task and saved Workspaces that
// are no longer valid do not count; those groups run in the channel Workspace.
func (s *Service) checkGroupsAllowRuntime(ctx context.Context, instance domain.ChannelInstance) error {
	if s.application == nil {
		return nil
	}
	rows, err := s.store.ChannelGroupAccessByChat(ctx, instance.ID)
	if err != nil {
		return err
	}
	// An explicit agy primary is agy on every machine, whether or not this
	// Workspace could even resolve it; an inherited model depends on the
	// Workspace and is resolved there.
	runtimeConfig, _ := mapField(instance.Config, "runtime_default")
	source, _ := domain.NormalizeModelSource(stringField(runtimeConfig, "model_source"))
	explicitAgy := runtimeConfig != nil && !boolField(runtimeConfig, "inherit") && source == domain.ModelSourceAgyNative
	blocked := 0
	for chatID, access := range rows {
		if access.WorkspaceID == "" {
			continue
		}
		if _, _, err := s.application.ChannelGroupWorkspace(ctx, access.WorkspaceID); errors.Is(err, app.ErrChannelGroupWorkspaceInvalid) {
			continue
		} else if err != nil {
			return err
		}
		if managed, err := s.groupManagedByTask(ctx, instance, chatID); err != nil {
			return err
		} else if managed {
			continue
		}
		if explicitAgy {
			blocked++
			continue
		}
		choice, err := s.resolveChannelRuntimeForWorkspace(ctx, instance, access.WorkspaceID)
		if err != nil {
			// Other incompatibilities surface when the group next runs; this
			// check is only about agy.
			continue
		}
		if choice.ModelSource == domain.ModelSourceAgyNative || choice.Model.Backend == "agy" {
			blocked++
		}
	}
	if blocked > 0 {
		return GroupRuntimeIncompatibleError{Detail: fmt.Sprintf("已有 %d 个群聊选择了只读业务工作区，agy 模型不能在其中运行；请换用其他主模型，或先把这些群的只读工作区改为「无」", blocked)}
	}
	return nil
}

// groupHostTaskID is the channel-owned Task now answering the group, if any.
func (s *Service) groupHostTaskID(ctx context.Context, instance domain.ChannelInstance, chatID string) (string, error) {
	conversation, err := s.groupConversation(ctx, instance, chatID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if route, routeErr := s.store.ActiveChannelTaskRoute(ctx, conversation.ID); routeErr == nil {
		return route.TargetTaskID, nil
	} else if !errors.Is(routeErr, sql.ErrNoRows) {
		return "", routeErr
	}
	return conversation.HostTaskID, nil
}

func (s *Service) groupConversation(ctx context.Context, instance domain.ChannelInstance, chatID string) (domain.ChannelConversation, error) {
	endpoint, err := s.store.ChannelEndpoint(ctx, instance.ID, domain.ChannelEndpointGroupDigitalHuman)
	if err != nil {
		return domain.ChannelConversation{}, err
	}
	return s.store.PreferredChannelGroupConversation(ctx, endpoint.ID, chatID)
}

// groupManagedByTask reports whether an ordinary Task (outside the channel's
// host Project) is bound to the group.
func (s *Service) groupManagedByTask(ctx context.Context, instance domain.ChannelInstance, chatID string) (bool, error) {
	conversation, err := s.groupConversation(ctx, instance, chatID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	route, err := s.store.ActiveChannelTaskRoute(ctx, conversation.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	task, err := s.store.Task(ctx, route.TargetTaskID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return task.ProjectID != instance.HostProjectID, nil
}

// groupAccessView renders one stored row for the owner, naming the Workspace
// and its Project and flagging a Workspace that is no longer selectable.
func (s *Service) groupAccessView(ctx context.Context, access store.ChannelGroupAccess, managed bool) (domain.ChannelGroupAccess, error) {
	view := domain.ChannelGroupAccess{
		ChatID: access.ChatID, WorkspaceID: access.WorkspaceID, KnowledgeEnabled: access.KnowledgeEnabled,
		ManagedByTask: managed,
	}
	if !access.UpdatedAt.IsZero() {
		view.UpdatedAt = access.UpdatedAt.UTC().Format("2006-01-02T15:04:05.000Z")
	}
	if access.WorkspaceID == "" || s.application == nil {
		return view, nil
	}
	workspace, project, err := s.application.ChannelGroupWorkspace(ctx, access.WorkspaceID)
	if errors.Is(err, app.ErrChannelGroupWorkspaceInvalid) {
		return view, nil
	}
	if err != nil {
		return domain.ChannelGroupAccess{}, err
	}
	view.WorkspaceAvailable = true
	view.WorkspaceName, view.ProjectID, view.ProjectName, view.Transport = workspace.Name, project.ID, project.Name, workspace.Transport
	return view, nil
}

// decorateGroupAccess fills GroupAccess on every group summary.
func (s *Service) decorateGroupAccess(ctx context.Context, instance domain.ChannelInstance, items []domain.ChannelConversationSummary) error {
	rows, err := s.store.ChannelGroupAccessByChat(ctx, instance.ID)
	if err != nil {
		return err
	}
	for index := range items {
		item := &items[index]
		if item.EndpointKind != domain.ChannelEndpointGroupDigitalHuman {
			continue
		}
		chatID := ""
		if item.Group != nil {
			chatID = item.Group.ChatID
		} else if conversation, convErr := s.store.ChannelConversation(ctx, item.ID); convErr == nil {
			chatID = conversation.ExternalChatID
		}
		if strings.TrimSpace(chatID) == "" {
			continue
		}
		access, ok := rows[chatID]
		if !ok {
			access = store.ChannelGroupAccess{InstanceID: instance.ID, ChatID: chatID}
		}
		managed := false
		if item.BoundTaskID != "" {
			if task, taskErr := s.store.Task(ctx, item.BoundTaskID); taskErr == nil {
				managed = task.ProjectID != instance.HostProjectID
			} else if !errors.Is(taskErr, sql.ErrNoRows) {
				return taskErr
			}
		}
		view, err := s.groupAccessView(ctx, access, managed)
		if err != nil {
			return err
		}
		item.GroupAccess = &view
	}
	return nil
}

// GroupWorkspaceOptions lists the Workspaces a group may select.
func (s *Service) GroupWorkspaceOptions(ctx context.Context, ownerID, instanceID string) ([]domain.ChannelGroupWorkspaceOption, error) {
	instance, err := s.store.ChannelInstance(ctx, instanceID)
	if err != nil || instance.OwnerID != ownerID {
		return nil, sql.ErrNoRows
	}
	if s.application == nil {
		return []domain.ChannelGroupWorkspaceOption{}, nil
	}
	return s.application.ChannelGroupWorkspaceOptions(ctx)
}

// groupExecutionWorkspace is where a channel-owned Task answering chatID runs:
// the group's business Workspace when it is still valid, otherwise the
// channel's execution Workspace. foreign reports the business case.
func (s *Service) groupExecutionWorkspace(ctx context.Context, instance domain.ChannelInstance, chatID string) (string, bool, error) {
	access, err := s.store.ChannelGroupAccess(ctx, instance.ID, chatID)
	if err != nil {
		return "", false, err
	}
	if access.WorkspaceID == "" || s.application == nil {
		return instance.ExecutionWorkspaceID(), false, nil
	}
	workspace, _, err := s.application.ChannelGroupWorkspace(ctx, access.WorkspaceID)
	if errors.Is(err, app.ErrChannelGroupWorkspaceInvalid) {
		s.logger.Warn("channel group workspace is no longer valid; using the channel workspace", "instance", instance.ID, "workspace", access.WorkspaceID)
		return instance.ExecutionWorkspaceID(), false, nil
	}
	if err != nil {
		return "", false, err
	}
	return workspace.ID, true, nil
}
