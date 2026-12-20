package httpapi

import (
	"net/http"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/channel"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

// taskChannelRouteView is one bound conversation in the task channel panel.
// Counts let the list show topics and contacts without loading every group.
type taskChannelRouteView struct {
	QuotaLimited bool `json:"quota_limited,omitempty"`
	domain.ChannelTaskRoute
	InstanceName string `json:"instance_name"`
	ProviderKey  string `json:"provider_key"`
	EndpointKind string `json:"endpoint_kind"`
	DisplayName  string `json:"display_name"`
	Status       string `json:"status"`
	ContactCount int    `json:"contact_count"`
	TopicCount   int    `json:"topic_count"`
}

// writeChannelRouteError maps typed binding and targeting refusals. Binding
// conflicts need an Owner confirmation (409); a missing or stale target is a
// bad request (400). Both carry the bound groups so a client can offer them.
func writeChannelRouteError(writer http.ResponseWriter, fallback string, err error) bool {
	routeErr, ok := store.IsChannelRouteError(err)
	if !ok {
		return false
	}
	status := http.StatusConflict
	if routeErr.Code == store.ChannelRouteErrorTargetRequired || routeErr.Code == store.ChannelRouteErrorTargetInvalid ||
		routeErr.Code == store.ChannelRouteErrorReceiptRequired {
		status = http.StatusBadRequest
	}
	targets := routeErr.Targets
	if targets == nil {
		targets = []store.ChannelRouteTarget{}
	}
	body := map[string]any{"ok": false, "error": routeErr.Code, "message": routeErr.Message, "targets": targets, "operation": fallback}
	if routeErr.OccupantTaskID != "" {
		body["occupant_task_id"] = routeErr.OccupantTaskID
	}
	if routeErr.Code == store.ChannelRouteErrorSharedContext {
		body["notice"] = store.ChannelSharedContextNotice
	}
	writeJSON(writer, status, body)
	return true
}

func (s *Server) taskChannelRoutes(writer http.ResponseWriter, request *http.Request) {
	if s.channels == nil {
		writeError(writer, http.StatusServiceUnavailable, "channels_unavailable")
		return
	}
	session, _ := sessionFromContext(request.Context())
	taskID := request.PathValue("id")
	destinations, routes, err := s.channels.TaskChannelRoutes(request.Context(), session.OwnerID, taskID)
	if err != nil {
		writeJSON(writer, http.StatusBadRequest, map[string]any{"ok": false, "error": "task_channel_routes_unavailable", "message": err.Error()})
		return
	}
	byConversation := make(map[string]domain.ChannelDestination, len(destinations))
	for _, destination := range destinations {
		byConversation[destination.ConversationID] = destination
	}
	limited := map[string]bool{}
	views := make([]taskChannelRouteView, 0, len(routes))
	for _, route := range routes {
		destination := byConversation[route.ConversationID]
		view := taskChannelRouteView{
			ChannelTaskRoute: route, InstanceName: destination.InstanceName, ProviderKey: destination.ProviderKey,
			EndpointKind: destination.EndpointKind, DisplayName: destination.DisplayName, Status: destination.Status,
		}
		if destination.ConversationID == "" {
			// The conversation left the selectable list (instance disabled or
			// group archived) but the route is still active.
			view.Status = "unavailable"
		} else if destination.EndpointKind == domain.ChannelEndpointGroupDigitalHuman {
			if contacts, contactErr := s.store.TaskChannelContacts(request.Context(), taskID, route.InstanceID, route.ConversationID); contactErr == nil {
				view.ContactCount = len(contacts)
			}
			if topics, topicErr := s.channels.OwnerTaskChannelTopics(request.Context(), session.OwnerID, route); topicErr == nil {
				view.TopicCount = len(topics)
			}
		}
		if destination.ProviderKey == "feishu" && destination.ConversationID != "" {
			if _, ok := limited[route.InstanceID]; !ok {
				limited[route.InstanceID], _ = s.store.OwnerFeishuLimited(request.Context(), session.OwnerID, route.InstanceID, time.Now())
			}
			view.QuotaLimited = limited[route.InstanceID]
		}
		views = append(views, view)
	}
	// Details (contacts, members, topics) belong to one selected group. The
	// client names it; otherwise the first usable route in binding order is
	// shown, so a disabled instance or archived group never hides the rest.
	selected := strings.TrimSpace(request.URL.Query().Get("conversation_id"))
	selectedIndex := -1
	for index, route := range routes {
		if route.ConversationID == selected {
			selectedIndex = index
		}
	}
	for index := range views {
		if selectedIndex < 0 && views[index].Status != "unavailable" {
			selectedIndex = index
		}
	}
	if selectedIndex < 0 && len(routes) > 0 {
		selectedIndex = 0
	}
	var activeRoute any
	if len(routes) == 1 {
		// Older clients read a single "route"; a Task with several groups has
		// no single route, so they see none instead of an arbitrary one.
		activeRoute = routes[0]
	}
	contacts := []domain.ChannelContact{}
	members := []domain.ChannelGroupMember{}
	topics := []domain.TaskChannelTopic{}
	selectedConversationID, detailsUnavailable := "", ""
	if selectedIndex >= 0 {
		selectedRoute := routes[selectedIndex]
		selectedConversationID = selectedRoute.ConversationID
		if views[selectedIndex].Status == "unavailable" {
			detailsUnavailable = "channel unavailable"
		} else if detailsUnavailable = s.taskChannelDetails(request, session.OwnerID, taskID, selectedRoute, &contacts, &members, &topics); detailsUnavailable != "" {
			contacts, members, topics = []domain.ChannelContact{}, []domain.ChannelGroupMember{}, []domain.TaskChannelTopic{}
		}
	}
	writeJSON(writer, http.StatusOK, map[string]any{
		"ok": true, "destinations": destinations, "route": activeRoute, "routes": views,
		"selected_conversation_id": selectedConversationID,
		// details_unavailable is set when the selected group's contacts,
		// members or topics cannot be read; the list itself stays usable.
		"details_unavailable": detailsUnavailable,
		"contacts":            contacts, "members": members, "topics": topics,
		"shared_context_notice": store.ChannelSharedContextNotice,
	})
}

// taskChannelDetails reads one group's contacts, members and topics. It
// returns the first error message instead of failing the whole panel.
func (s *Server) taskChannelDetails(request *http.Request, ownerID, taskID string, route domain.ChannelTaskRoute, contacts *[]domain.ChannelContact, members *[]domain.ChannelGroupMember, topics *[]domain.TaskChannelTopic) string {
	var err error
	if *contacts, err = s.channels.OwnerTaskChannelContacts(request.Context(), ownerID, taskID, route.ConversationID); err != nil {
		return err.Error()
	}
	if *members, err = s.channels.OwnerTaskChannelMembers(request.Context(), ownerID, taskID, route.ConversationID); err != nil {
		return err.Error()
	}
	if *topics, err = s.channels.OwnerTaskChannelTopics(request.Context(), ownerID, route); err != nil {
		return err.Error()
	}
	return ""
}

func (s *Server) bindTaskChannelRoute(writer http.ResponseWriter, request *http.Request) {
	if s.channels == nil {
		writeError(writer, http.StatusServiceUnavailable, "channels_unavailable")
		return
	}
	var payload struct {
		ConversationID string `json:"conversation_id"`
		// TakeoverFromTaskID is the Task the client showed as the current
		// holder ("" for a free group). Absent keeps the legacy request.
		TakeoverFromTaskID *string `json:"takeover_from_task_id"`
		ReplaceExisting    bool    `json:"replace_existing"`
		// ReplaceRouteIDs names the routes the confirmation listed; only
		// those may be released.
		ReplaceRouteIDs           *[]string `json:"replace_route_ids"`
		SharedContextAcknowledged bool      `json:"shared_context_acknowledged"`
	}
	if err := decodeJSON(request, &payload); err != nil || strings.TrimSpace(payload.ConversationID) == "" {
		writeError(writer, http.StatusBadRequest, "invalid_task_channel_route")
		return
	}
	session, _ := sessionFromContext(request.Context())
	result, err := s.channels.BindTaskChannelRoute(request.Context(), session.OwnerID, request.PathValue("id"), payload.ConversationID, channel.BindTaskChannelOptions{
		ExpectedOccupantTaskID:    payload.TakeoverFromTaskID,
		ReplaceExclusive:          payload.ReplaceExisting,
		ReplaceRouteIDs:           payload.ReplaceRouteIDs,
		SharedContextAcknowledged: payload.SharedContextAcknowledged,
	})
	if err != nil {
		if writeChannelRouteError(writer, "bind", err) {
			return
		}
		writeJSON(writer, http.StatusBadRequest, map[string]any{"ok": false, "error": "task_channel_route_failed", "message": err.Error()})
		return
	}
	route := result.Route
	if !result.Unchanged {
		released := make([]string, 0, len(result.Released))
		for _, item := range result.Released {
			released = append(released, item.ID)
		}
		s.audit(request, "task.channel.bind", "task", route.TargetTaskID, map[string]any{
			"route_id": route.ID, "instance_id": route.InstanceID, "conversation_id": route.ConversationID,
			"previous_task_id": result.PreviousTaskID, "released_route_ids": released,
		})
	}
	writeJSON(writer, http.StatusCreated, map[string]any{
		"ok": true, "route": route, "previous_task_id": result.PreviousTaskID,
		"released": result.Released, "unchanged": result.Unchanged,
	})
}

func (s *Server) unbindTaskChannelRoute(writer http.ResponseWriter, request *http.Request) {
	if s.channels == nil {
		writeError(writer, http.StatusServiceUnavailable, "channels_unavailable")
		return
	}
	session, _ := sessionFromContext(request.Context())
	taskID, routeID := request.PathValue("id"), request.PathValue("route")
	if err := s.channels.UnbindTaskChannelRoute(request.Context(), session.OwnerID, taskID, routeID); err != nil {
		writeJSON(writer, http.StatusBadRequest, map[string]any{"ok": false, "error": "task_channel_unbind_failed", "message": err.Error()})
		return
	}
	s.audit(request, "task.channel.unbind", "task", taskID, map[string]any{"route_id": routeID})
	writeJSON(writer, http.StatusOK, map[string]any{"ok": true, "route": domain.ChannelTaskRoute{ID: routeID, TargetTaskID: taskID, State: "exited"}})
}

func (s *Server) refreshTaskChannelMembers(writer http.ResponseWriter, request *http.Request) {
	if s.channels == nil {
		writeError(writer, http.StatusServiceUnavailable, "channels_unavailable")
		return
	}
	session, _ := sessionFromContext(request.Context())
	conversationID := strings.TrimSpace(request.URL.Query().Get("conversation_id"))
	command, err := s.channels.RefreshOwnerTaskChannelMembers(request.Context(), session.OwnerID, request.PathValue("id"), conversationID)
	if err != nil {
		if writeChannelRouteError(writer, "refresh_members", err) {
			return
		}
		writeJSON(writer, http.StatusBadRequest, map[string]any{"ok": false, "error": "task_channel_member_refresh_failed", "message": err.Error()})
		return
	}
	s.audit(request, "task.channel.members.refresh", "task", request.PathValue("id"), map[string]any{"command_id": command.ID})
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		current, lookupErr := s.store.ChannelCommand(request.Context(), command.InstanceID, command.ID)
		if lookupErr == nil && current.State == "completed" {
			members, membersErr := s.channels.OwnerTaskChannelMembers(request.Context(), session.OwnerID, request.PathValue("id"), conversationID)
			if membersErr != nil {
				writeJSON(writer, http.StatusBadRequest, map[string]any{"ok": false, "error": "task_channel_members_unavailable", "message": membersErr.Error()})
				return
			}
			writeJSON(writer, http.StatusOK, map[string]any{
				"ok": true, "completed": true,
				"command": map[string]any{"id": current.ID, "state": current.State},
				"members": members,
			})
			return
		}
		if lookupErr == nil && (current.State == "failed" || current.State == "dead_letter" || current.State == "cancelled") {
			writeJSON(writer, http.StatusBadRequest, map[string]any{"ok": false, "error": "task_channel_member_refresh_failed", "message": current.LastErrorCode})
			return
		}
		select {
		case <-request.Context().Done():
			return
		case <-time.After(150 * time.Millisecond):
		}
	}
	writeJSON(writer, http.StatusAccepted, map[string]any{
		"ok": true, "completed": false,
		"command": map[string]any{"id": command.ID, "state": command.State},
	})
}

func (s *Server) updateTaskChannelContacts(writer http.ResponseWriter, request *http.Request) {
	if s.channels == nil {
		writeError(writer, http.StatusServiceUnavailable, "channels_unavailable")
		return
	}
	var payload struct {
		// ConversationID names the group whose contacts are replaced. It is
		// required when the Task is bound to several groups.
		ConversationID string `json:"conversation_id"`
		// RouteID is the binding the form was drawn for (optional).
		RouteID  string `json:"route_id"`
		Contacts []struct {
			IdentityLinkID    string `json:"identity_link_id"`
			CollaborationRole string `json:"collaboration_role"`
		} `json:"contacts"`
	}
	if err := decodeJSON(request, &payload); err != nil {
		writeError(writer, http.StatusBadRequest, "invalid_task_channel_contacts")
		return
	}
	contacts := make([]store.TaskChannelContactInput, 0, len(payload.Contacts))
	for _, item := range payload.Contacts {
		contacts = append(contacts, store.TaskChannelContactInput{
			IdentityLinkID:    strings.TrimSpace(item.IdentityLinkID),
			CollaborationRole: strings.TrimSpace(item.CollaborationRole),
		})
	}
	session, _ := sessionFromContext(request.Context())
	updated, err := s.channels.SetOwnerTaskChannelContacts(request.Context(), session.OwnerID, request.PathValue("id"), strings.TrimSpace(payload.ConversationID), strings.TrimSpace(payload.RouteID), contacts)
	if err != nil {
		if writeChannelRouteError(writer, "update_contacts", err) {
			return
		}
		writeJSON(writer, http.StatusBadRequest, map[string]any{"ok": false, "error": "task_channel_contacts_update_failed", "message": err.Error()})
		return
	}
	s.audit(request, "task.channel.contacts.update", "task", request.PathValue("id"), map[string]any{"contacts": len(updated), "conversation_id": strings.TrimSpace(payload.ConversationID)})
	writeJSON(writer, http.StatusOK, map[string]any{"ok": true, "contacts": updated})
}
