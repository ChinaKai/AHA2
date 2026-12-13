package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

// PetTaskChannelRoutes is the pet view of a Task's channel bindings. The
// embedded route is the Task's only route, kept for callers that predate
// multi-group binding; Routes lists every binding with its group name.
type PetTaskChannelRoutes struct {
	domain.ChannelTaskRoute
	Routes []PetTaskChannelRouteView `json:"routes"`
}

type PetTaskChannelRouteView struct {
	domain.ChannelTaskRoute
	InstanceName string `json:"instance_name"`
	EndpointKind string `json:"endpoint_kind"`
	DisplayName  string `json:"display_name"`
}

func (s *Service) PetTaskChannelRoute(ctx context.Context, taskID string) (PetTaskChannelRoutes, error) {
	task, err := s.petViewableTask(ctx, taskID)
	if err != nil {
		return PetTaskChannelRoutes{}, err
	}
	routes, err := s.store.ActiveChannelTaskRoutesForTask(ctx, task.ID)
	if err != nil {
		return PetTaskChannelRoutes{}, err
	}
	targets, err := s.store.ActiveChannelRouteTargetsForTask(ctx, task.ID)
	if err != nil {
		return PetTaskChannelRoutes{}, err
	}
	view := PetTaskChannelRoutes{Routes: make([]PetTaskChannelRouteView, 0, len(routes))}
	for index, route := range routes {
		item := PetTaskChannelRouteView{ChannelTaskRoute: route}
		if index < len(targets) && targets[index].RouteID == route.ID {
			item.InstanceName, item.EndpointKind, item.DisplayName = targets[index].InstanceName, targets[index].EndpointKind, targets[index].DisplayName
		}
		view.Routes = append(view.Routes, item)
	}
	if len(routes) == 1 {
		view.ChannelTaskRoute = routes[0]
	}
	return view, nil
}

type PetBindTaskChannelInput struct {
	TaskID         string `json:"task_id"`
	InstanceID     string `json:"instance_id"`
	ConversationID string `json:"conversation_id"`
	// TakeoverFromTaskID confirms moving a group that is bound to another
	// Task; it must name that Task.
	TakeoverFromTaskID *string `json:"takeover_from_task_id,omitempty"`
	// SharedContextAcknowledged confirms store.ChannelSharedContextNotice when
	// the Task already has another conversation (group or private chat).
	SharedContextAcknowledged bool `json:"shared_context_acknowledged,omitempty"`
}

// PetBindTaskChannel adds one conversation to a Task. Like the Web panel it
// keeps the Task's other conversations, needs an explicit takeover target for
// a conversation bound elsewhere and the shared-context acknowledgement when
// the Task already has another one. Unlike the Web panel it never releases the
// Task's current private chat to bind another one.
func (s *Service) PetBindTaskChannel(ctx context.Context, input PetBindTaskChannelInput) (domain.ChannelTaskRoute, error) {
	task, _, err := s.petManageableTask(ctx, input.TaskID)
	if err != nil {
		return domain.ChannelTaskRoute{}, err
	}
	instanceID := strings.TrimSpace(input.InstanceID)
	conversationID := strings.TrimSpace(input.ConversationID)
	if instanceID == "" || conversationID == "" {
		return domain.ChannelTaskRoute{}, fmt.Errorf("instance_id 和 conversation_id 不能为空")
	}
	ownerID, err := s.store.PrimaryOwnerID(ctx)
	if err != nil {
		return domain.ChannelTaskRoute{}, fmt.Errorf("本机还没有 Owner 账号")
	}
	conversation, err := s.store.ChannelConversation(ctx, conversationID)
	if err != nil || conversation.InstanceID != instanceID {
		return domain.ChannelTaskRoute{}, fmt.Errorf("渠道会话不存在或不属于该渠道实例")
	}
	expected := input.TakeoverFromTaskID
	if expected == nil {
		// The pet has no confirmation dialog: binding a group that another
		// Task holds needs the occupant named explicitly.
		current, routeErr := s.store.ActiveChannelTaskRoute(ctx, conversationID)
		if routeErr == nil && current.TargetTaskID != task.ID {
			return domain.ChannelTaskRoute{}, fmt.Errorf("该群聊已绑定到 Task %s；确需接管时传 takeover_from_task_id=%q，只会转移这个群", current.TargetTaskID, current.TargetTaskID)
		}
		if routeErr != nil && !errors.Is(routeErr, sql.ErrNoRows) {
			return domain.ChannelTaskRoute{}, routeErr
		}
		free := ""
		if routeErr == nil {
			free = current.TargetTaskID
		}
		expected = &free
	}
	result, err := s.store.BindOwnerChannelTaskRoute(ctx, store.ChannelRouteBindInput{
		OwnerID: ownerID, TaskID: task.ID, ConversationID: conversationID,
		ExpectedOccupantTaskID:    expected,
		SharedContextAcknowledged: input.SharedContextAcknowledged, RequireSharedContextAck: true,
		CopyContacts: true,
	}, s.now().UTC())
	if routeErr, ok := store.IsChannelRouteError(err); ok && routeErr.Code == store.ChannelRouteErrorPrivateExclusive {
		// The pet never releases other bindings as a side effect: the Owner
		// unbinds the current private chat first, or switches in the Web panel.
		return domain.ChannelTaskRoute{}, fmt.Errorf("%w；未做任何改动。确需更换私聊，请先用 unbind 解除当前私聊，或在 Web 任务详情里更换", err)
	}
	if err != nil {
		return domain.ChannelTaskRoute{}, err
	}
	if !result.Unchanged {
		s.PublishChannelRoutesChanged(ctx, task.ID, result.PreviousTaskID)
	}
	_ = s.store.AppendPetEvent(ctx, domain.PetEvent{
		ID: domain.NewID("pet_event"), At: s.now().UTC(), Actor: "pet", Kind: "task_channel_bound",
		Detail: task.ID, Status: result.Route.ID,
	})
	return result.Route, nil
}

func (s *Service) PetUnbindTaskChannel(ctx context.Context, taskID, routeID string) error {
	task, _, err := s.petManageableTask(ctx, taskID)
	if err != nil {
		return err
	}
	routeID = strings.TrimSpace(routeID)
	if routeID == "" {
		return fmt.Errorf("route_id 不能为空")
	}
	if err := s.store.ExitOwnerChannelTaskRoute(ctx, routeID, task.ID, s.now().UTC()); err != nil {
		return err
	}
	s.PublishChannelRoutesChanged(ctx, task.ID)
	_ = s.store.AppendPetEvent(ctx, domain.PetEvent{
		ID: domain.NewID("pet_event"), At: s.now().UTC(), Actor: "pet", Kind: "task_channel_unbound",
		Detail: task.ID, Status: routeID,
	})
	return nil
}
