package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/channel"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

func (s *Server) listTasks(writer http.ResponseWriter, request *http.Request) {
	options, err := parseListOptions(request)
	if err != nil {
		writeJSON(writer, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid_list_options", "message": err.Error()})
		return
	}
	order, err := parseTaskListOrder(request)
	if err != nil {
		writeJSON(writer, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid_list_options", "message": err.Error()})
		return
	}
	projectID := request.URL.Query().Get("project_id")
	query := strings.ToLower(strings.TrimSpace(request.URL.Query().Get("q")))
	listStart := time.Now()
	mirrors, _ := s.store.RemoteTaskMirrors(request.Context(), projectID)
	var page listPage[domain.Task]
	params := request.URL.Query()
	var scope *taskSearchScope
	if query != "" || params.Has("scope") || params.Has("search_project") || params.Has("search_workspace") || params.Has("search_status") || params.Has("search_device") {
		scope = &taskSearchScope{Status: map[string]int{}}
		items, searchErr := s.searchTasks(request.Context(), projectID, query, params, mirrors, scope)
		if searchErr != nil {
			writeError(writer, http.StatusInternalServerError, "list_tasks_failed")
			return
		}
		var pageErr error
		if order == taskOrderAttention {
			page, pageErr = paginateTasksByAttention(items, options)
		} else {
			page, pageErr = paginateByUpdated(items, "tasks", options, func(item domain.Task) (time.Time, string) { return item.CreatedAt, item.ID })
		}
		if pageErr != nil {
			writeJSON(writer, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid_cursor", "message": pageErr.Error()})
			return
		}
		// A concurrent delete can remove an indexed ID before hydration.
		// Keep the original continuation and omit the missing row.
		var hydrateErr error
		page.Items, hydrateErr = s.store.FillTaskSearchPage(request.Context(), page.Items)
		if hydrateErr != nil {
			writeError(writer, http.StatusInternalServerError, "list_tasks_failed")
			return
		}
	} else if order == taskOrderAttention && options.Paged && len(mirrors) == 0 {
		cursorRank, cursorAt, cursorID, cursorErr := taskAttentionCursorPosition(options)
		if cursorErr != nil {
			writeJSON(writer, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid_cursor", "message": cursorErr.Error()})
			return
		}
		items, hasMore, listErr := s.store.ListTasksAttentionPage(request.Context(), projectID, cursorRank, cursorAt, cursorID, options.Limit)
		if listErr != nil {
			writeError(writer, http.StatusInternalServerError, "list_tasks_failed")
			return
		}
		page = taskAttentionPage(items, hasMore)
	} else if order == taskOrderAttention {
		items, listErr := s.store.ListTasks(request.Context(), projectID)
		if listErr != nil {
			writeError(writer, http.StatusInternalServerError, "list_tasks_failed")
			return
		}
		for _, mirror := range mirrors {
			items = append(items, mirror.Task)
		}
		var pageErr error
		page, pageErr = paginateTasksByAttention(items, options)
		if pageErr != nil {
			writeJSON(writer, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid_cursor", "message": pageErr.Error()})
			return
		}
	} else if options.Paged && len(mirrors) == 0 {
		cursorAt, cursorID, cursorErr := listCursorPosition(options, "tasks")
		if cursorErr != nil {
			writeJSON(writer, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid_cursor", "message": cursorErr.Error()})
			return
		}
		items, hasMore, listErr := s.store.ListTasksPage(request.Context(), projectID, cursorAt, cursorID, options.Limit)
		if listErr != nil {
			writeError(writer, http.StatusInternalServerError, "list_tasks_failed")
			return
		}
		page = storeListPage(items, hasMore, "tasks", func(item domain.Task) (time.Time, string) { return item.CreatedAt, item.ID })
	} else {
		items, listErr := s.store.ListTasks(request.Context(), projectID)
		if listErr != nil {
			writeError(writer, http.StatusInternalServerError, "list_tasks_failed")
			return
		}
		for _, mirror := range mirrors {
			items = append(items, mirror.Task)
		}
		var pageErr error
		page, pageErr = paginateByUpdated(items, "tasks", options, func(item domain.Task) (time.Time, string) { return item.CreatedAt, item.ID })
		if pageErr != nil {
			writeJSON(writer, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid_cursor", "message": pageErr.Error()})
			return
		}
	}
	if !options.Summary {
		var ids []string
		for i := range page.Items {
			task := &page.Items[i]
			task.NeedsDecision = false
			if !task.ReadOnly && task.Status == domain.TaskWaitingUser {
				ids = append(ids, task.ID)
			}
		}
		if len(ids) > 0 {
			if links, err := s.store.PetCodeReviewLinksBySource(request.Context(), ids); err == nil {
				if cards, err := s.store.CurrentTaskStateCards(request.Context(), ids, links); err == nil {
					for i := range page.Items {
						task := &page.Items[i]
						if !task.ReadOnly {
							task.NeedsDecision = cards[task.ID].NeedsDecision()
						}
					}
				}
			}
		}
	}
	store.RecordReadTime(request.Context(), "list_page", listStart)
	s.applyTaskTokenTotals(request.Context(), page.Items)
	s.decorateChannelTasks(request.Context(), page.Items)
	response := map[string]any{"ok": true}
	if scope != nil {
		response["scope"] = scope
	}
	if options.Summary {
		response["tasks"] = summarizeTasks(page.Items)
	} else {
		response["tasks"] = page.Items
	}
	if options.Paged {
		response["has_more"] = page.HasMore
		response["next_cursor"] = page.NextCursor
	}
	// The list is paged but the filter popovers count the whole set, so the
	// totals come from their own aggregate instead of the loaded page.
	if counts, countsErr := s.store.TaskFacetCounts(request.Context()); countsErr == nil {
		response["counts"] = map[string]any{"status": counts.Status, "project": counts.Project, "device": counts.Device}
	}
	defer store.RecordReadTime(request.Context(), "response", time.Now())
	writeJSON(writer, http.StatusOK, response)
}

type hiddenTaskHit struct {
	ReadOnly      bool              `json:"read_only,omitempty"`
	OwnerDeviceID string            `json:"owner_device_id,omitempty"`
	ID            string            `json:"id"`
	Code          string            `json:"code"`
	Status        domain.TaskStatus `json:"status"`
}
type taskSearchScope struct {
	Status  map[string]int  `json:"status"`
	Matched int             `json:"matched"`
	Hidden  []hiddenTaskHit `json:"hidden,omitempty"`
}

// Scope counts and exact-code hints are based on the same visible catalog as
// the page, after project, workspace, device and text restrictions, before status.
func (s *Server) searchTasks(ctx context.Context, projectID, query string, filters url.Values, mirrors []store.RemoteTaskMirror, scope *taskSearchScope) ([]domain.Task, error) {
	tasks, err := s.store.TaskSearchIndex(ctx, projectID)
	if err != nil {
		return nil, err
	}
	names := map[string]string{}
	if query != "" {
		projects, err := s.store.ListProjects(ctx)
		if err != nil {
			return nil, err
		}
		for _, project := range projects {
			names[project.ID] = project.Name
		}
	}
	for _, mirror := range mirrors {
		tasks = append(tasks, mirror.Task)
	}
	match := store.TaskTextMatcher(query)
	workspaceID := filters.Get("search_workspace")
	selectedProjects, statuses, devices := filters["search_project"], filters["search_status"], filters["search_device"]
	return slices.DeleteFunc(tasks, func(task domain.Task) bool {
		if len(selectedProjects) > 0 && !slices.Contains(selectedProjects, task.ProjectID) ||
			workspaceID != "" && task.WorkspaceID != workspaceID ||
			len(devices) > 0 && !slices.Contains(devices, store.TaskDeviceFilterKey(task.ReadOnly, task.OwnerDeviceID)) {
			return true
		}
		matches, exact := match(task, names[task.ProjectID])
		if !matches {
			return true
		}
		scope.Status[string(task.Status)]++
		if len(statuses) > 0 && !slices.Contains(statuses, string(task.Status)) {
			if exact {
				scope.Hidden = append(scope.Hidden, hiddenTaskHit{ID: task.ID, Code: task.Code, Status: task.Status, ReadOnly: task.ReadOnly, OwnerDeviceID: task.OwnerDeviceID})
			}
			return true
		}
		scope.Matched++
		return false
	}), nil
}

func (s *Server) listTaskCloneSources(writer http.ResponseWriter, request *http.Request) {
	tasks, err := s.store.ListTaskCloneSources(request.Context())
	if err != nil {
		writeError(writer, http.StatusInternalServerError, "list_task_clone_sources_failed")
		return
	}
	// The channels each source could hand off, so the create panel can show
	// them by instance and group name and require an explicit pick. The
	// same Owner rule as the Task's channel detail applies: a source with a
	// route on another Owner's instance, or one whose channel is managed by
	// the system, lists no channel at all.
	session, _ := sessionFromContext(request.Context())
	routes, err := s.store.OwnerActiveChannelRouteTargetsByTask(request.Context(), session.OwnerID)
	if err != nil {
		writeError(writer, http.StatusInternalServerError, "list_task_clone_sources_failed")
		return
	}
	channelRoutes := map[string][]store.ChannelRouteTarget{}
	for _, task := range tasks {
		if targets := routes[task.ID]; len(targets) > 0 && !task.ReadOnly && !s.store.IsManagedChannelTask(request.Context(), task.ID) {
			channelRoutes[task.ID] = targets
		}
	}
	writeJSON(writer, http.StatusOK, map[string]any{"ok": true, "tasks": tasks, "channel_routes": channelRoutes})
}

func (s *Server) applyTaskTokenTotals(ctx context.Context, tasks []domain.Task) {
	ids := make([]string, 0, len(tasks))
	for _, task := range tasks {
		if task.OwnerDeviceID == "" {
			ids = append(ids, task.ID)
		}
	}
	totals, err := s.store.TaskListTokenTotals(ctx, ids)
	if err != nil {
		return
	}
	for index := range tasks {
		if tasks[index].OwnerDeviceID == "" {
			tasks[index].TotalTokens = int64(totals[tasks[index].ID])
		}
	}
}

func taskTotalTokens(
	turns []domain.Turn,
	sessions []domain.BackendSession,
	backendBySnapshot map[string]string,
) float64 {
	turnsBySession := map[string][]domain.Turn{}
	withoutSession := make([]domain.Turn, 0)
	for _, turn := range turns {
		if len(turn.Usage) == 0 {
			continue
		}
		if turn.BackendSessionID == "" {
			withoutSession = append(withoutSession, turn)
			continue
		}
		turnsBySession[turn.BackendSessionID] = append(turnsBySession[turn.BackendSessionID], turn)
	}
	total := float64(0)
	for _, session := range sessions {
		var usage map[string]any
		_ = json.Unmarshal([]byte(session.ContextUsageJSON), &usage)
		usage = backendSessionTotalUsage(session.Backend, turnsBySession[session.ID], usage)
		delete(turnsBySession, session.ID)
		total += usageTotalTokens(usage, session.Backend)
	}
	for _, sessionTurns := range turnsBySession {
		latest := latestUsageTurn(sessionTurns)
		backend := backendBySnapshot[latest.RuntimeConfigSnapshotID]
		total += usageTotalTokens(backendSessionTotalUsage(backend, sessionTurns, nil), backend)
	}
	for _, turn := range withoutSession {
		total += usageTotalTokens(turn.Usage, backendBySnapshot[turn.RuntimeConfigSnapshotID])
	}
	return total
}

func backendSessionUsage(backend string, turns []domain.Turn, fallback map[string]any) map[string]any {
	if len(turns) == 0 {
		return fallback
	}
	if !domain.SessionSumsTurns(backend) {
		if len(fallback) > 0 {
			return fallback
		}
		return latestUsageTurn(turns).Usage
	}
	result := map[string]any{}
	for _, key := range []string{
		"input_tokens", "cached_input_tokens", "cache_read_input_tokens",
		"cache_creation_input_tokens", "output_tokens", "reasoning_output_tokens",
	} {
		total := float64(0)
		present := false
		for _, turn := range turns {
			if _, ok := turn.Usage[key]; ok {
				present = true
			}
			total += usageNumber(turn.Usage, key)
		}
		if present {
			result[key] = total
		}
	}
	return result
}

func backendSessionTotalUsage(backend string, turns []domain.Turn, fallback map[string]any) map[string]any {
	if backend != "dsh" {
		usage := backendSessionUsage(backend, turns, fallback)
		if domain.SessionSumsTurns(backend) && usageTotalTokens(usage, backend) == 0 && len(fallback) > 0 {
			return fallback
		}
		return usage
	}
	result := map[string]any{}
	for _, turn := range turns {
		for key, value := range turn.Usage {
			result[key] = usageNumber(result, key) + usageNumber(map[string]any{key: value}, key)
		}
	}
	return result
}

func latestUsageTurn(turns []domain.Turn) domain.Turn {
	var latest domain.Turn
	for _, turn := range turns {
		if latest.ID == "" || turn.Sequence > latest.Sequence {
			latest = turn
		}
	}
	return latest
}

func (s *Server) createTask(writer http.ResponseWriter, request *http.Request) {
	var payload struct {
		ProjectID       string `json:"project_id"`
		WorkspaceID     string `json:"workspace_id"`
		Title           string `json:"title"`
		Request         string `json:"request"`
		TargetBranch    string `json:"target_branch"`
		BaseCommit      string `json:"base_commit"`
		TaskBranch      string `json:"task_branch"`
		Isolation       string `json:"isolation"`
		WorktreeDir     string `json:"worktree_dir"`
		Backend         string `json:"backend"`
		ModelSource     string `json:"model_source"`
		ModelID         string `json:"model_id"`
		WireModel       string `json:"wire_model"`
		CodexAccountID  string `json:"codex_account_id"`
		AgyAccountID    string `json:"agy_account_id"`
		ClaudeAccountID string `json:"claude_account_id"`
		AccountMode     string `json:"account_mode"`
		ReasoningEffort string `json:"reasoning_effort"`
		FastMode        bool   `json:"fast_mode"`
		// StreamInput is accepted from older clients but ignored: live inbox
		// delivery is always enabled when the runner can stream stdin.
		StreamInput         bool             `json:"stream_input"`
		StreamIdleTimeoutMS *int             `json:"stream_idle_timeout_ms"`
		StreamMaxRetries    *int             `json:"stream_max_retries"`
		Filesystem          string           `json:"filesystem"`
		Approval            string           `json:"approval"`
		ProxyEnabled        bool             `json:"proxy_enabled"`
		CollaborationMode   string           `json:"collaboration_mode"`
		MaxAgents           int              `json:"max_agents"`
		KnowledgePolicy     string           `json:"knowledge_policy"`
		SkillIDs            []string         `json:"skill_ids"`
		ApplyAutoSkills     *bool            `json:"apply_auto_skills"`
		MCPServerIDs        []string         `json:"mcp_server_ids"`
		AgentCapabilities   *map[string]bool `json:"agent_capabilities"`
		StartMode           string           `json:"start_mode"`
		SourceTaskID        string           `json:"source_task_id"`
		CloneHardware       bool             `json:"clone_hardware"`
		CloneChannel        bool             `json:"clone_channel"`
		// OnboardingOperationID marks the setup guide's first Task: retries
		// of the operation get this Task back and start it at most once.
		OnboardingOperationID string `json:"onboarding_operation_id"`
		// CloneChannelConversationIDs selects which of the source Task's
		// conversations move to the new Task. A source with several routes
		// needs an explicit selection.
		CloneChannelConversationIDs []string `json:"clone_channel_conversation_ids"`
		// CloneChannelRouteIDs pairs each selected conversation with the
		// route the Owner picked (optional for older clients). A group bound
		// again since then refuses the handoff.
		CloneChannelRouteIDs []string `json:"clone_channel_route_ids"`
	}
	if err := decodeJSON(request, &payload); err != nil {
		writeError(writer, http.StatusBadRequest, "invalid_json")
		return
	}
	workspace, workspaceErr := s.store.Workspace(request.Context(), payload.WorkspaceID)
	if workspaceErr == nil && workspace.ReadOnly {
		writeJSON(writer, http.StatusForbidden, map[string]any{"ok": false, "error": "workspace_read_only", "message": "该 Workspace 属于其他设备，只能查看同步历史"})
		return
	}
	if s.rejectRetiredChannelWorkspaceWrite(writer, request, payload.WorkspaceID) {
		return
	}
	project, projectErr := s.store.Project(request.Context(), payload.ProjectID)
	if projectErr != nil {
		writeError(writer, http.StatusBadRequest, "project_not_found")
		return
	}
	if domain.IsSystemManagedProject(project) {
		writeJSON(writer, http.StatusForbidden, map[string]any{
			"ok": false, "error": "system_project_read_only",
			"message": "系统托管的项目只读，不能创建普通任务",
		})
		return
	}
	sourceTaskID := strings.TrimSpace(payload.SourceTaskID)
	var handoffConversationIDs, handoffRouteIDs []string
	if (payload.CloneHardware || payload.CloneChannel) && sourceTaskID == "" {
		writeError(writer, http.StatusBadRequest, "clone_source_required")
		return
	}
	// The group and route lists are read once, by the rules every later step
	// uses (channel.NormalizeHandoffSelection): the guide operation's key,
	// the check before the Task exists, the handoff and a replay all see the
	// same picks. A guide create whose lists do not pair up is refused here,
	// before its operation is taken or replayed, the same way whether the
	// operation is new, done or cut off; this looks only at the request, and
	// whether the picks still match the source is checked after the
	// operation is taken. An ordinary create gets the same answer from that
	// check.
	var selection channel.HandoffSelection
	if payload.CloneChannel {
		normalized, err := channel.NormalizeHandoffSelection(payload.CloneChannelConversationIDs, payload.CloneChannelRouteIDs)
		switch {
		case err == nil:
			selection = normalized
			payload.CloneChannelConversationIDs, payload.CloneChannelRouteIDs = normalized.ConversationIDs, normalized.RouteIDs
		case strings.TrimSpace(payload.OnboardingOperationID) != "":
			writeChannelRouteError(writer, "clone_channel", err)
			return
		}
	}
	// checkCloneSource runs after the guide operation is taken: a retry of an
	// operation that already made its Task is answered from that Task, since
	// a completed handoff left the source without the groups it moved.
	checkCloneSource := func() bool {
		if sourceTaskID == "" {
			return true
		}
		sourceTask, sourceErr := s.store.Task(request.Context(), sourceTaskID)
		if sourceErr != nil {
			writeError(writer, http.StatusBadRequest, "clone_source_not_found")
			return false
		}
		sourceWorkspace, sourceWorkspaceErr := s.store.Workspace(request.Context(), sourceTask.WorkspaceID)
		if sourceWorkspaceErr != nil || sourceWorkspace.Locality != "local" || sourceWorkspace.ReadOnly {
			writeError(writer, http.StatusBadRequest, "clone_source_not_local")
			return false
		}
		if payload.CloneHardware && (workspaceErr != nil || workspace.Locality != "local" || workspace.ReadOnly) {
			writeError(writer, http.StatusBadRequest, "clone_target_not_local")
			return false
		}
		if payload.CloneChannel && s.store.IsManagedChannelTask(request.Context(), sourceTaskID) {
			writeError(writer, http.StatusBadRequest, "clone_source_channel_unavailable")
			return false
		}
		// The group choice is checked before the Task exists: a missing or
		// stale selection is refused here, so a retry never leaves a Task
		// behind that the client did not mean to create.
		if payload.CloneChannel && strings.TrimSpace(payload.StartMode) == "manual" {
			// A draft cannot hold a channel route, so the handoff would only
			// fail after the Task exists.
			writeJSON(writer, http.StatusBadRequest, map[string]any{"ok": false, "error": "clone_channel_needs_start", "message": "接续渠道需要创建后立即启动；稍后启动的草稿不能接续渠道"})
			return false
		}
		if payload.CloneChannel && s.channels != nil {
			session, _ := sessionFromContext(request.Context())
			picks, err := s.channels.ValidateTaskChannelHandoff(request.Context(), session.OwnerID, sourceTaskID, payload.CloneChannelConversationIDs, payload.CloneChannelRouteIDs)
			// The handoff after creation moves exactly the routes checked here.
			handoffConversationIDs, handoffRouteIDs = []string{}, []string{}
			for _, pick := range picks {
				handoffConversationIDs = append(handoffConversationIDs, pick.ConversationID)
				handoffRouteIDs = append(handoffRouteIDs, pick.RouteID)
			}
			if err != nil {
				if !writeChannelRouteError(writer, "clone_channel", err) {
					writeJSON(writer, http.StatusBadRequest, map[string]any{"ok": false, "error": "clone_channel_unavailable", "message": err.Error()})
				}
				return false
			}
		}
		return true
	}
	filesystem := strings.TrimSpace(payload.Filesystem)
	if filesystem == "" {
		filesystem = "workspace-write"
	}
	switch filesystem {
	case "read-only", "workspace-write", "danger-full-access":
	default:
		writeError(writer, http.StatusBadRequest, "invalid_filesystem")
		return
	}
	approval := strings.TrimSpace(payload.Approval)
	if approval == "" {
		approval = "never"
	}
	switch approval {
	case "never", "auto":
	default:
		writeError(writer, http.StatusBadRequest, "invalid_approval")
		return
	}
	// The create panel offers the same project-level grants as the Agent config
	// dialog. They are frozen into the Task here so an "immediately started"
	// Task already holds them for its first Turn.
	capabilities := map[string]bool{}
	if payload.AgentCapabilities != nil {
		capabilities = normalizeTaskAgentCapabilities(*payload.AgentCapabilities)
	}
	startMode := strings.TrimSpace(payload.StartMode)
	if startMode == "" {
		startMode = "immediate"
	}
	scope := payload.ProjectID + "/" + payload.WorkspaceID
	fingerprint := onboardingFingerprint("task", scope, payload.Title, payload.Request, payload.TargetBranch, payload.BaseCommit, payload.TaskBranch,
		payload.Isolation, payload.WorktreeDir, payload.Backend, payload.ModelSource, payload.ModelID, payload.WireModel,
		payload.CodexAccountID, payload.AgyAccountID, payload.ClaudeAccountID, payload.AccountMode, payload.ReasoningEffort,
		payload.FastMode, payload.StreamIdleTimeoutMS, payload.StreamMaxRetries, filesystem, approval, payload.ProxyEnabled,
		payload.CollaborationMode, payload.MaxAgents, payload.KnowledgePolicy, payload.SkillIDs, payload.ApplyAutoSkills,
		payload.MCPServerIDs, capabilities, startMode, sourceTaskID, payload.CloneHardware, payload.CloneChannel)
	if picks := selection.Key(); len(picks) > 0 {
		// Only an explicit group choice joins the fingerprint, so every other
		// create keeps the fingerprint it had before. A default choice (the
		// source's only route) is a different request from any explicit one.
		fingerprint = onboardingFingerprint("task", scope, fingerprint, picks)
	}
	op, answered := s.beginOnboardingCreate(writer, request, strings.TrimSpace(payload.OnboardingOperationID), "task", scope, fingerprint,
		func(objectID string) bool {
			return s.replayOnboardingTask(writer, request, objectID, payload.CloneChannel, payload.CloneChannelConversationIDs)
		})
	if answered {
		return
	}
	defer op.done()
	if !checkCloneSource() {
		op.failed(request.Context())
		return
	}
	item, err := s.app.CreateTask(op.context(request.Context()), app.CreateTaskInput{
		ProjectID: payload.ProjectID, WorkspaceID: payload.WorkspaceID, Title: payload.Title, Request: payload.Request,
		TargetBranch: payload.TargetBranch, BaseCommit: payload.BaseCommit, TaskBranch: payload.TaskBranch,
		Isolation: payload.Isolation, WorktreeDir: payload.WorktreeDir, Backend: payload.Backend,
		ModelSource: payload.ModelSource, ModelID: payload.ModelID, WireModel: payload.WireModel,
		CodexAccountID: payload.CodexAccountID, AgyAccountID: payload.AgyAccountID, ClaudeAccountID: payload.ClaudeAccountID, AccountMode: payload.AccountMode, ReasoningEffort: payload.ReasoningEffort,
		FastMode:            payload.FastMode,
		StreamIdleTimeoutMS: payload.StreamIdleTimeoutMS, StreamMaxRetries: payload.StreamMaxRetries,
		Filesystem: filesystem, Approval: approval, CollaborationMode: payload.CollaborationMode,
		MaxAgents: payload.MaxAgents, ProxyEnabled: payload.ProxyEnabled, KnowledgePolicy: payload.KnowledgePolicy,
		SkillIDs: payload.SkillIDs, ApplyAutoSkills: payload.ApplyAutoSkills, MCPServerIDs: payload.MCPServerIDs,
		AgentCapabilities: capabilities, StartMode: payload.StartMode,
	})
	if err != nil {
		if objectID, landed, known := op.failed(request.Context()); landed || !known {
			writeOnboardingUnsettled(writer, "task", objectID)
			return
		}
		writeJSON(writer, http.StatusBadRequest, map[string]any{"ok": false, "error": "create_task_failed", "message": err.Error()})
		return
	}
	if op != nil {
		s.onboardingCreates.at("created", op.claim)
	}
	cloneWarnings := []string{}
	if payload.CloneHardware {
		if err := s.app.CloneTaskHardware(request.Context(), sourceTaskID, item.ID); err != nil {
			cloneWarnings = append(cloneWarnings, "硬件配置复制失败："+err.Error())
		}
	}
	if payload.CloneChannel {
		if s.channels == nil {
			cloneWarnings = append(cloneWarnings, "渠道配置复制失败：渠道服务不可用")
		} else {
			session, _ := sessionFromContext(request.Context())
			if len(handoffConversationIDs) > 0 {
				if _, err := s.channels.HandoffTaskChannelRoute(request.Context(), session.OwnerID, sourceTaskID, item.ID, handoffConversationIDs, handoffRouteIDs); err != nil {
					cloneWarnings = append(cloneWarnings, "渠道配置复制失败："+err.Error())
				}
			}
		}
	}
	s.audit(request, "task.create", "task", item.ID, map[string]any{
		"project_id": item.ProjectID, "start_mode": startMode, "source_task_id": sourceTaskID,
		"clone_hardware": payload.CloneHardware, "clone_channel": payload.CloneChannel,
	})
	body := map[string]any{"ok": true, "task": item, "clone_warnings": cloneWarnings}
	switch {
	case startMode == "manual":
		setTaskStart(body, taskStartDraft, domain.Turn{}, nil)
	case op != nil:
		// The guide's first message belongs to the operation: a retry finds
		// it and resumes it rather than sending it again.
		s.startGuideTask(request.Context(), body, item)
	default:
		if turn, startErr := s.app.SubmitMessage(request.Context(), item.ID, item.OriginalRequest); startErr != nil {
			setTaskStart(body, taskStartFailed, domain.Turn{}, startErr)
		} else {
			setTaskStart(body, taskStarted, turn, nil)
		}
	}
	writeJSON(writer, http.StatusCreated, body)
}

// replayOnboardingTask answers a retry of the guide's first Task with the
// Task the operation made. An immediate Task's first message is part of the
// operation: it is sent only once the Task's workspace is prepared (by the
// stored status, waiting a bounded time while another attempt prepares it),
// only when no attempt has sent it (looked up by its key in the database),
// and a message an earlier attempt queued without starting a Turn is resumed.
func (s *Server) replayOnboardingTask(writer http.ResponseWriter, request *http.Request, taskID string, cloneChannel bool, conversationIDs []string) bool {
	item, err := s.store.Task(request.Context(), taskID)
	if onboardingObjectGone(err) {
		return false
	}
	if err != nil {
		writeOnboardingUnsettled(writer, "task", taskID)
		return true
	}
	body := map[string]any{"ok": true, "task": item, "replayed": true, "clone_warnings": []string{}}
	if cloneChannel {
		// The handoff is never repeated or completed here: report which
		// groups the Task holds now, so an unfinished first handoff is not
		// shown as done and no group the source holds now is taken.
		held, heldErr := s.store.ActiveChannelRouteTargetsForTask(request.Context(), taskID)
		if heldErr != nil {
			writeOnboardingUnsettled(writer, "task", taskID)
			return true
		}
		holds := map[string]bool{}
		heldIDs := []string{}
		for _, target := range held {
			holds[target.ConversationID] = true
			heldIDs = append(heldIDs, target.ConversationID)
		}
		// conversationIDs are the normalized picks createTask read.
		picked := conversationIDs
		missing := []string{}
		for _, id := range picked {
			if !holds[id] {
				missing = append(missing, id)
			}
		}
		report := map[string]any{"held_conversation_ids": heldIDs, "missing_conversation_ids": missing, "selection": "explicit"}
		switch {
		case len(picked) > 0 && len(missing) > 0:
			body["clone_warnings"] = []string{"渠道交接没有完成：所选的部分渠道不在这个任务上，重试不会再次转移"}
		case len(picked) == 0:
			// A default choice was never pinned to a group, so the group it
			// meant is not known now; say what the Task holds.
			report["selection"] = "default"
			if len(heldIDs) == 0 {
				body["clone_warnings"] = []string{"这个任务现在没有任何渠道绑定：如果来源任务当时绑定了渠道，交接没有完成；重试不会再次转移"}
			}
		}
		body["channel_handoff"] = report
	}
	// A manual Task stays a draft until the owner starts it; once started
	// (by hand or not), a replay resumes or reports the one first message
	// under the key the Start action shares.
	status := s.startGuideTask(request.Context(), body, item)
	writeJSON(writer, status, body)
	return true
}

// startOnboardingTask is the way back for a guide Task whose first Turn is
// not known to have started: by the operation that made it (the owner's,
// for a Task, naming this Task), it starts or resumes the one first message
// once the workspace is prepared, and answers the start state. It never
// creates a Task or sends a second first message.
func (s *Server) startOnboardingTask(writer http.ResponseWriter, request *http.Request) {
	taskID := request.PathValue("id")
	var payload struct {
		OperationID string `json:"onboarding_operation_id"`
	}
	if err := decodeJSON(request, &payload); err != nil {
		writeError(writer, http.StatusBadRequest, "invalid_json")
		return
	}
	session, ok := sessionFromContext(request.Context())
	operationID := strings.TrimSpace(payload.OperationID)
	if !ok || session.OwnerID == "" || !onboardingOperationPattern.MatchString(operationID) {
		writeError(writer, http.StatusBadRequest, "invalid_onboarding_operation")
		return
	}
	record, err := s.store.OnboardingCreate(request.Context(), session.OwnerID, operationID)
	if onboardingObjectGone(err) || (err == nil && (record.Kind != "task" || record.ObjectID != taskID)) {
		writeError(writer, http.StatusNotFound, "onboarding_operation_not_found")
		return
	}
	if err != nil {
		writeOnboardingUnsettled(writer, "task", "")
		return
	}
	item, err := s.store.Task(request.Context(), taskID)
	if onboardingObjectGone(err) {
		writeError(writer, http.StatusNotFound, "task_not_found")
		return
	}
	if err != nil {
		writeOnboardingUnsettled(writer, "task", taskID)
		return
	}
	body := map[string]any{"ok": true, "task": item}
	writeJSON(writer, s.startGuideTask(request.Context(), body, item), body)
}

func (s *Server) startTask(writer http.ResponseWriter, request *http.Request) {
	taskID := request.PathValue("id")
	if s.rejectRetiredChannelTaskWrite(writer, request, taskID) {
		return
	}
	current, err := s.store.Task(request.Context(), taskID)
	if err != nil {
		writeError(writer, http.StatusNotFound, "task_not_found")
		return
	}
	if current.ReadOnly {
		writeJSON(writer, http.StatusForbidden, map[string]any{"ok": false, "error": "task_read_only", "message": "该 Task 只读，不能启动"})
		return
	}
	item, err := s.app.StartTask(request.Context(), taskID)
	if err != nil {
		status := http.StatusBadRequest
		if current.Status != domain.TaskDraft {
			status = http.StatusConflict
		}
		writeJSON(writer, status, map[string]any{"ok": false, "error": "start_task_failed", "message": err.Error()})
		return
	}
	s.audit(request, "task.start", "task", item.ID, map[string]any{"project_id": item.ProjectID})
	// The first message goes under the Task's one first-message key, the
	// same one a guide create and its recovery use, so starting by hand and
	// by the guide (in either order, at once, or on another process) sends
	// it once. Later owner messages are not keyed by it.
	start, startErr := s.app.StartTaskFirstMessage(request.Context(), item.ID, item.OriginalRequest)
	if startErr != nil {
		writeJSON(writer, http.StatusOK, map[string]any{"ok": true, "task": item, "started": true, "start_error": startErr.Error()})
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"ok": true, "task": item, "turn": start.Turn, "started": true})
}

// taskDetailPanicRecorder records a panic recovered from one parallel detail
// query. It is a parameter so tests can observe the task and query names
// without capturing log output.
type taskDetailPanicRecorder func(taskID, query string, recovered any)

// runTaskDetailQuery runs one parallel detail query and traps a panic so a
// single failing section cannot terminate the process. The caller's result
// variables keep their zero values and the remaining sections still complete.
func runTaskDetailQuery(taskID, query string, record taskDetailPanicRecorder, run func()) {
	defer func() {
		if recovered := recover(); recovered != nil && record != nil {
			record(taskID, query, recovered)
		}
	}()
	run()
}

func (s *Server) recordTaskDetailPanic(taskID, query string, recovered any) {
	logger := s.logger
	if logger == nil {
		logger = slog.Default()
	}
	// The panic is recovered on a fan-out goroutine, so net/http can no longer
	// report it: the stack is the only way to locate the failure afterwards.
	// Only the panic value and stack frames are recorded, no request payload.
	logger.Error("task detail query panicked", "task_id", taskID, "query", query, "panic", recovered, "stack", string(debug.Stack()))
}

func (s *Server) taskDetail(writer http.ResponseWriter, request *http.Request) {
	started := time.Now()
	taskID := request.PathValue("id")
	// Capture the replay boundary before any snapshot reads. An event committed
	// during assembly may be replayed, but cannot be hidden by an older Turn.
	eventCursor := s.store.MaxEventSequence(request.Context(), taskID)
	task, err := s.store.Task(request.Context(), taskID)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			writeError(writer, http.StatusServiceUnavailable, "task_unavailable")
			return
		}
		mirror, mirrorErr := s.store.RemoteTaskDetailMirror(request.Context(), taskID)
		if mirrorErr != nil {
			if !errors.Is(mirrorErr, sql.ErrNoRows) {
				writeError(writer, http.StatusServiceUnavailable, "task_unavailable")
				return
			}
			writeError(writer, http.StatusNotFound, "task_not_found")
			return
		}
		var latest domain.TaskRound
		for _, round := range mirror.Rounds {
			if latest.ID == "" || round.Sequence > latest.Sequence {
				latest = round
			}
		}
		turns := make([]domain.Turn, 0)
		for _, turn := range mirror.Turns {
			if latest.ID == "" || turn.RoundID == latest.ID {
				turns = append(turns, turn)
			}
		}
		var mirrorActivity *domain.TaskActivity
		if s.app != nil {
			mirrorActivity = s.app.TaskActivity(latest, turns)
		}
		writeJSON(writer, http.StatusOK, map[string]any{"ok": true, "task": mirror.Task, "latest_round": latest, "turns": turns, "activity": mirrorActivity, "agents": mirror.Agents, "memory": mirrorTaskMemory(mirror.Task, mirror.Memory, mirror.Turns), "hardware": mirror.Hardware, "event_cursor": 0, "server_time_ms": time.Now().UTC().UnixMilli()})
		return
	}
	ctx := request.Context()
	// Read the latest round before its turns. Independent sections overlap
	// on WAL readers and can include optional transcript I/O.
	round, err := s.store.LatestRound(ctx, taskID)
	var turns []domain.Turn
	if err == nil && round.ID != "" {
		turns, err = s.store.TurnsForRound(ctx, round.ID)
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		writeError(writer, http.StatusServiceUnavailable, "task_unavailable")
		return
	}
	store.RecordReadTime(ctx, "snapshot", started)
	var (
		agents             []domain.TaskAgent
		memory             domain.TaskMemory
		hardwareGroups     []domain.HardwareGroup
		hardwareResources  []domain.HardwareResource
		permissionRequests []domain.TaskPermissionRequest
	)
	var pending sync.WaitGroup
	pending.Add(8)
	// Each goroutine gets its own recovery: net/http only traps panics on the
	// handler goroutine, so without this a panic here would take down the whole
	// process instead of failing one section of one response.
	query := func(name string, run func()) {
		go func() {
			defer pending.Done()
			defer store.RecordReadTime(ctx, name, time.Now())
			runTaskDetailQuery(taskID, name, s.recordTaskDetailPanic, run)
		}()
	}
	var summary *domain.TaskUsageSummary
	query("TaskUsage", func() {
		result, err := s.store.TaskUsage(ctx, taskID)
		if err != nil {
			if ctx.Err() == nil {
				slog.Warn("read task usage", "task_id", taskID, "error", err)
			}
			return
		}
		summary = &result
	})
	memoryTask := task
	query("decorateChannelTask", func() { s.decorateChannelTask(ctx, &task) })
	query("TaskAgents", func() { agents, _ = s.app.TaskAgents(ctx, taskID) })
	query("TaskMemory", func() { memory, _ = app.TaskMemoryForRead(ctx, s.store, memoryTask, nil) })
	query("HardwareGroups", func() { hardwareGroups, _ = s.store.HardwareGroups(ctx, taskID) })
	query("HardwareResources", func() { hardwareResources, _ = s.store.HardwareResources(ctx) })
	query("TaskPermissionRequests", func() { permissionRequests, _ = s.app.TaskPermissionRequests(ctx, taskID, 50) })
	query("applyTurnContextUsage", func() {
		s.applyStoredTurnContextUsage(ctx, turns)
		s.enrichDetailContext(ctx, turns, s.applyCodexRuntimeContext)
	})
	pending.Wait()
	if ctx.Err() != nil {
		return
	}
	now := time.Now().UTC()
	applyRoundTiming(&round, now)
	applyTurnTimings(turns, now)
	var activity *domain.TaskActivity
	if s.app != nil {
		activity = s.app.TaskActivity(round, turns)
	}
	if summary != nil {
		task.TotalTokens = int64(summary.Total)
		s.applyLiveThroughput(summary, turns, activity, now)
	}
	defer store.RecordReadTime(ctx, "response", time.Now())
	writeJSON(writer, http.StatusOK, map[string]any{
		"ok": true, "task": task, "latest_round": round, "turns": turns, "activity": activity, "agents": agents, "memory": compactTaskMemory(memory),
		"usage_summary":       summary,
		"hardware":            hardwareGroups,
		"hardware_resources":  hardwareResources,
		"permission_requests": permissionRequests,
		"event_cursor":        eventCursor,
		"server_time_ms":      now.UnixMilli(),
	})
}

func (s *Server) resolveTaskPermissionRequest(writer http.ResponseWriter, request *http.Request) {
	taskID := strings.TrimSpace(request.PathValue("id"))
	requestID := strings.TrimSpace(request.PathValue("request"))
	var input struct {
		Decision string `json:"decision"`
		Reason   string `json:"reason"`
	}
	if err := decodeJSON(request, &input); err != nil {
		writeError(writer, http.StatusBadRequest, "invalid_json")
		return
	}
	existing, err := s.store.TaskPermissionRequest(request.Context(), requestID)
	if err != nil || existing.TaskID != taskID {
		writeError(writer, http.StatusNotFound, "permission_request_not_found")
		return
	}
	session, _ := sessionFromContext(request.Context())
	decider := session.OwnerID
	if strings.TrimSpace(decider) == "" {
		decider = "Owner"
	}
	resolved, changed, err := s.app.ResolveTaskPermissionRequest(
		request.Context(), requestID, input.Decision, "", decider, input.Reason,
	)
	if err != nil {
		writeJSON(writer, http.StatusBadRequest, map[string]any{"ok": false, "error": "permission_decision_failed", "message": err.Error()})
		return
	}
	if !changed {
		writeJSON(writer, http.StatusConflict, map[string]any{"ok": false, "error": "permission_already_decided", "request": resolved})
		return
	}
	if s.channels != nil {
		_ = s.channels.FinishTaskPermissionCardFromWeb(request.Context(), resolved.ID, resolved.Status)
	}
	result := map[string]any{"ok": true, "request": resolved}
	if resolved.Status == "approved" {
		task, taskErr := s.store.Task(request.Context(), resolved.TaskID)
		canWake := taskErr == nil && app.TaskAcceptsApprovalResultWake(task.Status)
		hasRoute := taskPermissionHasChannelRoute(resolved)
		if hasRoute && canWake {
			// The approval Turn is already the result message. Enrich it with
			// the owner, time and reason instead of submitting a second message
			// that would wake the Task twice.
			content := permissionApprovalContinuationContent(resolved, decider, input.Reason, time.Now().UTC())
			if _, submitErr := s.app.SubmitTaskPermissionApprovalContinuation(request.Context(), resolved, content); submitErr != nil {
				result["continuation_error"] = submitErr.Error()
			}
		} else {
			// No channel continuation exists (or the Task is terminal), so the
			// result message itself carries the continue instruction. The
			// helper records history instead of waking a terminal Task.
			instruction := "请继续执行已授权动作，不要扩大范围，完成后汇报结果。"
			if hasRoute {
				instruction = fmt.Sprintf("申请人：%s。请继续执行已授权的动作：%s。不要扩大范围，完成后向渠道汇报结果。", resolved.ApplicantName, resolved.Action)
			}
			if notifyErr := s.app.NotifyTaskApprovalResult(request.Context(), app.TaskApprovalResultInput{
				TaskID: resolved.TaskID, Kind: app.TaskApprovalKindChannelPermission,
				Subject: resolved.Action, ReferenceID: resolved.ID, Decision: "approved",
				Decider: decider, Reason: input.Reason, Instruction: instruction, At: time.Now().UTC(),
			}); notifyErr != nil {
				result["notification_error"] = notifyErr.Error()
			}
		}
	} else if resolved.Status == "rejected" {
		// A rejection has no continuation to carry the result, so deliver one
		// explicit result message. Terminal Tasks only record it.
		if notifyErr := s.app.NotifyTaskApprovalResult(request.Context(), app.TaskApprovalResultInput{
			TaskID: resolved.TaskID, Kind: app.TaskApprovalKindChannelPermission,
			Subject: resolved.Action, ReferenceID: resolved.ID, Decision: "rejected",
			Decider: decider, Reason: input.Reason, At: time.Now().UTC(),
		}); notifyErr != nil {
			result["notification_error"] = notifyErr.Error()
		}
	}
	s.audit(request, "task.permission.resolve", "task", taskID, map[string]any{"request_id": resolved.ID, "decision": resolved.Status})
	writeJSON(writer, http.StatusOK, result)
}

func taskPermissionHasChannelRoute(request domain.TaskPermissionRequest) bool {
	return strings.TrimSpace(request.ChannelInstanceID) != "" &&
		strings.TrimSpace(request.ChannelConversationID) != "" &&
		strings.TrimSpace(request.InboundReceiptID) != "" &&
		strings.TrimSpace(request.ApplicantIdentityLinkID) != ""
}

func permissionApprovalContinuationContent(request domain.TaskPermissionRequest, decider, reason string, at time.Time) string {
	result := app.TaskApprovalResultContent(app.TaskApprovalResultInput{
		TaskID: request.TaskID, Kind: app.TaskApprovalKindChannelPermission,
		Subject: request.Action, ReferenceID: request.ID, Decision: "approved",
		Decider: decider, Reason: reason, At: at,
	})
	if taskPermissionHasChannelRoute(request) {
		return fmt.Sprintf(
			"%s 申请人：%s。请继续执行已授权的动作：%s。不要扩大范围，完成后向渠道汇报结果。",
			result, request.ApplicantName, request.Action,
		)
	}
	return fmt.Sprintf("%s 请继续执行已授权动作，不要扩大范围，完成后汇报结果。", result)
}

func (s *Server) taskConversation(writer http.ResponseWriter, request *http.Request) {
	s.conversationForAgent(writer, request, "main")
}

func (s *Server) agentConversation(writer http.ResponseWriter, request *http.Request) {
	s.conversationForAgent(writer, request, request.PathValue("agent"))
}

// conversationCategoriesQuery normalizes the conversation "categories" query
// value. Names are trimmed and lower-cased; duplicates collapse. A missing or
// blank value (including bare commas) returns no categories, which means the
// endpoint default: every category for a local Task, the readable set for a
// read-only mirror. Unknown names next to at least one known name are ignored,
// so a newer client's extra name narrows nothing it did not ask for. A value
// naming only unknown categories is rejected (ok=false) instead of widening to
// every category, tool rows included.
func conversationCategoriesQuery(raw string) ([]string, bool) {
	categories := []string{}
	seen := map[string]bool{}
	named := false
	for _, value := range strings.Split(raw, ",") {
		value = strings.ToLower(strings.TrimSpace(value))
		if value == "" {
			continue
		}
		named = true
		switch value {
		case "chat", "update", "thinking", "tool", "error", "mail":
			if !seen[value] {
				seen[value] = true
				categories = append(categories, value)
			}
		}
	}
	if named && len(categories) == 0 {
		return nil, false
	}
	return categories, true
}

func (s *Server) conversationForAgent(writer http.ResponseWriter, request *http.Request, agentID string) {
	taskID := request.PathValue("id")
	categories, ok := conversationCategoriesQuery(request.URL.Query().Get("categories"))
	if !ok {
		writeError(writer, http.StatusBadRequest, "invalid_categories")
		return
	}
	if _, err := s.store.Task(request.Context(), taskID); err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			writeError(writer, http.StatusServiceUnavailable, "task_unavailable")
			return
		}
		if len(categories) == 0 {
			// "update" no longer includes reasoning rows; keep the historical
			// no-filter default by naming thinking explicitly.
			categories = []string{"chat", "update", "thinking", "error", "mail"}
		}
		page, pageErr := s.store.RemoteConversationPageForAgent(
			request.Context(),
			taskID,
			agentID,
			queryInt(request, "before", 0),
			queryInt(request, "after", 0),
			int(queryInt(request, "limit", 50)),
			categories,
		)
		if pageErr != nil {
			if !errors.Is(pageErr, sql.ErrNoRows) {
				writeError(writer, http.StatusServiceUnavailable, "conversation_unavailable")
				return
			}
			writeError(writer, http.StatusNotFound, "task_not_found")
			return
		}
		writeJSON(writer, http.StatusOK, map[string]any{"ok": true, "conversation": page})
		return
	}
	latest, lastRead, err := s.store.ConversationReadPosition(request.Context(), taskID, agentID)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			writeError(writer, http.StatusServiceUnavailable, "conversation_unavailable")
			return
		}
		writeError(writer, http.StatusNotFound, "agent_not_found")
		return
	}
	// The opening page can precede even the first read in taskDetail. Give
	// the client both replay boundaries without adding work to incremental reads.
	before, after := queryInt(request, "before", 0), queryInt(request, "after", 0)
	result := map[string]any{"ok": true}
	if before == 0 && after == 0 {
		result["event_cursor"] = s.store.MaxEventSequence(request.Context(), taskID)
	}
	page, err := s.store.OwnerConversationPageForAgent(
		request.Context(),
		taskID,
		agentID,
		before,
		after,
		int(queryInt(request, "limit", 50)),
		categories,
	)
	if err != nil {
		writeError(writer, http.StatusInternalServerError, "conversation_failed")
		return
	}
	if request.Context().Err() != nil {
		return
	}
	// Include items that arrived between reading the stream head and paging,
	// excluding the separate owner-only inspection stream.
	for _, item := range page.Items {
		if item.StreamAgentID == agentID {
			latest = max(latest, item.Sequence)
		}
	}
	if latest > lastRead {
		s.store.QueueConversationRead(taskID, agentID, latest)
	}
	result["conversation"] = page
	defer store.RecordReadTime(request.Context(), "response", time.Now())
	writeJSON(writer, http.StatusOK, result)
}

// taskContext serves Main unless ?agent_id= selects another Agent.
func (s *Server) taskContext(writer http.ResponseWriter, request *http.Request) {
	agentID := strings.TrimSpace(request.URL.Query().Get("agent_id"))
	if agentID == "" {
		agentID = "main"
	}
	s.contextForAgent(writer, request, agentID)
}

func (s *Server) agentContext(writer http.ResponseWriter, request *http.Request) {
	s.contextForAgent(writer, request, request.PathValue("agent"))
}

func (s *Server) contextForAgent(writer http.ResponseWriter, request *http.Request, agentID string) {
	timeout := s.agentContextTimeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	ctx, cancel := context.WithTimeout(request.Context(), timeout)
	defer cancel()
	key := agentContextKey{task: request.PathValue("id"), agent: agentID}
	started := time.Now()
	data, err := s.agentContextReads.read(ctx, key, timeout, s.loadAgentContext)
	store.RecordReadTime(ctx, "context_wait", started)
	defer store.RecordReadTime(ctx, "response", time.Now())
	switch {
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		writeError(writer, http.StatusGatewayTimeout, "context_timeout")
	case store.IsDatabaseUnavailable(err):
		writeError(writer, http.StatusServiceUnavailable, "context_unavailable")
	case errors.Is(err, sql.ErrNoRows):
		writeError(writer, http.StatusNotFound, "task_not_found")
	case err != nil:
		writeError(writer, http.StatusInternalServerError, "context_failed")
	default:
		writeJSON(writer, http.StatusOK, data)
	}
}

func (s *Server) loadAgentContext(ctx context.Context, key agentContextKey) (map[string]any, error) {
	// All callers measure context_wait. Only the initiating request owns
	// the stages of this shared load.
	defer store.RecordReadTime(ctx, "context_load", time.Now())
	taskID, agentID := key.task, key.agent
	task, err := s.store.Task(ctx, taskID)
	if errors.Is(err, sql.ErrNoRows) {
		mirror, mirrorErr := s.store.RemoteTaskDetailMirror(ctx, taskID)
		if mirrorErr != nil {
			return nil, mirrorErr
		}
		return map[string]any{"ok": true, "task": mirror.Task, "turns": mirror.Turns, "memory": mirrorTaskMemory(mirror.Task, mirror.Memory, mirror.Turns), "context": map[string]any{"agent_id": agentID, "usage": map[string]any{}, "metrics": map[string]any{}}}, nil
	}
	if err != nil {
		return nil, err
	}
	started := time.Now()
	memory, err := app.TaskMemoryForRead(ctx, s.store, task, nil)
	store.RecordReadTime(ctx, "memory", started)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	started = time.Now()
	round, err := s.store.LatestRound(ctx, taskID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	turns, err := s.store.TurnsForRound(ctx, round.ID)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	applyRoundTiming(&round, now)
	applyTurnTimings(turns, now)
	store.RecordReadTime(ctx, "round_read", started)
	started = time.Now()
	s.applyTurnContextUsage(ctx, turns)
	latest, err := s.store.LatestTurnForAgent(ctx, taskID, agentID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if latest.ID != "" {
		latestTurns := []domain.Turn{latest}
		s.applyTurnContextUsage(ctx, latestTurns)
		latest = latestTurns[0]
	}
	store.RecordReadTime(ctx, "turn_context", started)
	started = time.Now()
	sessions, err := s.store.ListSessionUsageForAgent(ctx, taskID, agentID)
	store.RecordReadTime(ctx, "session_usage", started)
	if err != nil {
		return nil, err
	}
	started = time.Now()
	workspace, err := s.runtimeWorkspace(ctx, task.WorkspaceID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	// The recorded window is authoritative. Claude Turns record the window
	// their run was launched with (the CLI reports none); Turns from before
	// that fall back to a value resolved for display only -- it is never
	// written back, and a Turn's window never reaches execution.
	//
	// This resolves before the metrics because the percentage is computed against
	// it: resolving afterwards left the page showing a window with no share of it
	// used, which reads as "unknown" for a Task that has a perfectly good window.
	if latest.ContextWindow <= 0 {
		latest.ContextWindow = s.displayContextWindow(ctx, latest, workspace)
	}
	active := activeContextSession(sessions)
	metrics := contextMetrics(latest, sessions, active)
	if active.ID != "" {
		var size int64
		var exists bool
		dir := taskRuntimeWorkDir(task, workspace)
		if usesSSH(workspace) {
			value := s.readSSHTranscript(ctx, workspace, dir, active.BackendSession, latest)
			size, exists = value.size, value.exists
		} else {
			size, exists = backendSessionArtifactSize(ctx, active.BackendSession, workspace, dir)
		}
		metrics["session_size_bytes"] = size
		metrics["session_exists"] = exists
	}
	store.RecordReadTime(ctx, "session_metrics", started)
	contextUsage := latest.Usage
	contextPercent := turnContextPercent(latest)
	if active, _ := metrics["session_active"].(bool); !active && latest.Status.Terminal() {
		contextUsage = cloneUsage(latest.Usage)
		contextUsage["context_tokens"] = float64(0)
		contextPercent = 0
	}
	contextData := map[string]any{
		"turn_id": latest.ID, "agent_id": latest.AgentID, "prompt": latest.PromptSnapshot,
		"prompt_chars": latest.PromptChars, "context_window": latest.ContextWindow,
		"usage": contextUsage, "context_percent": contextPercent, "metrics": metrics,
	}
	// Every Agent of the Task has its own live inbox; an unknown ID has none.
	known := agentID == "main"
	if !known {
		if _, err := s.store.TaskAgent(ctx, taskID, agentID); err == nil {
			known = true
		} else if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
	}
	if known {
		started = time.Now()
		liveInbox, err := s.store.AgentLiveInboxSnapshot(ctx, taskID, agentID)
		store.RecordReadTime(ctx, "live_inbox", started)
		if err != nil {
			return nil, err
		}
		contextData["live_inbox"] = liveInbox
	}
	return map[string]any{
		"ok": true, "task": task, "latest_round": round, "turns": turns,
		"memory": compactTaskMemory(memory), "context": contextData,
	}, nil
}

// displayContextWindow resolves the context window a Claude turn actually ran
// with, for display only.
//
// Execution turns a model's window into CLAUDE_CODE_MAX_CONTEXT_TOKENS, so a
// guess must never be written onto the model: it would silently change when
// Claude compacts. Resolving it here keeps the guess out of the run and still
// lets the context page show a percentage.
//
// It answers "what the run used", not "what the model can do": a run routed
// through a custom endpoint is budgeted at the fallback window unless the model
// name carries the 1M marker, and reporting the model's capable window there
// would show context the run cannot reach. A model with no known window returns
// 0, which the page renders as "window unknown".
//
// Turns started since the run-time "[1m]" marker record their window at
// execution, so this path only serves older Turns. It resolves them with the
// same app.ResolveClaudeRun execution uses, from what the Turn's snapshot
// froze: its wire model and the window the Turn recorded (none, here). The
// model's current name and ContextWindow are deliberately not read: editing a
// model afterwards must not rewrite how a finished Turn is shown.
func (s *Server) displayContextWindow(ctx context.Context, turn domain.Turn, workspace domain.Workspace) int64 {
	if turn.RuntimeConfigSnapshotID == "" {
		return 0
	}
	snapshot, err := s.store.RuntimeSnapshot(ctx, turn.RuntimeConfigSnapshotID)
	if err != nil || snapshot.Backend != "claude" {
		return 0
	}
	resolved := ""
	model := domain.Model{ID: snapshot.ModelID, WireModel: snapshot.WireModel, ContextWindow: turn.ContextWindow}
	if stored, modelErr := s.store.Model(ctx, snapshot.ModelID); modelErr == nil {
		// Only the model's identity (provider, source) comes from the store.
		model.ProviderID, model.Source = stored.ProviderID, stored.Source
		if value, ok := stored.Capabilities["resolved_model"].(string); ok {
			resolved = value
		}
	}
	run := app.ResolveClaudeRun(snapshot, model, workspace, s.claudeRunEnvironment(ctx, snapshot))
	return app.ClaudeRunContextWindow(run, snapshot.WireModel, resolved)
}

// claudeRunEnvironment returns the env group values (secrets included) a Claude
// run starts from, as execution receives them. app.ResolveClaudeRun applies the
// rest exactly as execution does: one spelling per ANTHROPIC_* variable, the
// native source's blanks, and what a local run inherits from AHA's process.
func (s *Server) claudeRunEnvironment(ctx context.Context, snapshot domain.RuntimeConfigSnapshot) map[string]string {
	environment := map[string]string{}
	if snapshot.EnvGroupID == "" || snapshot.EnvGroupID == domain.ClaudeNativeEnvGroupID {
		return environment
	}
	group, err := s.store.EnvGroup(ctx, snapshot.EnvGroupID)
	if err != nil {
		return environment
	}
	for key, value := range group.Environment {
		environment[key] = value
	}
	for name, ref := range group.SecretRefs {
		if s.secrets == nil {
			continue
		}
		if value, ok := s.secrets.Get(ref); ok {
			environment[name] = value
		}
	}
	return environment
}

func activeContextSession(sessions []store.SessionUsage) store.SessionUsage {
	for i := len(sessions) - 1; i >= 0; i-- {
		if sessions[i].Status == "active" {
			return sessions[i]
		}
	}
	return store.SessionUsage{}
}

func contextMetrics(turn domain.Turn, sessions []store.SessionUsage, active store.SessionUsage) map[string]any {
	var inputTokens, uncachedInputTokens, cachedTokens, cacheReadTokens, cacheWriteTokens, outputTokens, reasoningTokens, currentTotal, historyTotal float64
	turnSessionFound := false
	for _, session := range sessions {
		counters, total := session.Counters, session.Total
		isTurnSession := session.ID == turn.BackendSessionID
		turnSessionFound = turnSessionFound || isTurnSession
		if isTurnSession && !turn.Status.Terminal() && (!session.SourceTurnSequence.Valid || int64(turn.Sequence) > session.SourceTurnSequence.Int64) && len(turn.Usage) > 0 {
			// The latest running turn has provisional usage. Overlay it in
			// the response only, and keep the committed summary authoritative
			// if this turn settled between the two reads.
			live := domain.ReadTokenUsage(turn.Usage)
			if domain.SessionSumsTurns(session.Backend) {
				if !session.SourceTurnSequence.Valid {
					counters = domain.TokenUsage{}
				}
				counters.Add(live)
				total = counters.Total(session.Backend)
			} else {
				var snapshot map[string]any
				_ = json.Unmarshal([]byte(session.ContextUsageJSON), &snapshot)
				if len(snapshot) == 0 {
					counters, total = live, live.Total(session.Backend)
				}
			}
		}
		if session.ID == active.ID {
			currentTotal = total
		} else {
			historyTotal += total
		}
		inputTokens += counters.Input
		uncachedInputTokens += counters.UncachedInput(session.Backend)
		cacheReadTokens += counters.CacheReadTokens()
		cacheWriteTokens += counters.CacheWrite
		cachedTokens += counters.CacheReadTokens() + counters.CacheWrite
		outputTokens += counters.Output
		reasoningTokens += counters.Reasoning
	}
	// The most recent turn can report usage before a provider session exists.
	// Keep the existing last-turn display in this case.
	if !turnSessionFound && len(turn.Usage) > 0 && (active.ID != "" || len(sessions) == 0) {
		counters := domain.ReadTokenUsage(turn.Usage)
		currentTotal += counters.Total(active.Backend)
		inputTokens += counters.Input
		uncachedInputTokens += counters.UncachedInput(active.Backend)
		cacheReadTokens += counters.CacheReadTokens()
		cacheWriteTokens += counters.CacheWrite
		cachedTokens += counters.CacheReadTokens() + counters.CacheWrite
		outputTokens += counters.Output
		reasoningTokens += counters.Reasoning
	}
	contextTokens := usageNumber(turn.Usage, "context_tokens")
	contextPercent := turnContextPercent(turn)
	if active.ID == "" && turn.Status.Terminal() {
		contextTokens = 0
		contextPercent = 0
	}
	contextCollected := contextTokens > 0 && usageNumber(turn.Usage, "context_inconsistent") == 0
	sessionStatus := active.Status
	if sessionStatus == "" && len(sessions) > 0 {
		sessionStatus = sessions[len(sessions)-1].Status
	}
	return map[string]any{
		"total_tokens":            historyTotal + currentTotal,
		"history_tokens":          historyTotal,
		"current_total_tokens":    currentTotal,
		"input_tokens":            inputTokens,
		"uncached_input_tokens":   uncachedInputTokens,
		"cached_input_tokens":     cachedTokens,
		"cache_read_tokens":       cacheReadTokens,
		"cache_write_tokens":      cacheWriteTokens,
		"output_tokens":           outputTokens,
		"reasoning_output_tokens": reasoningTokens,
		"aha_prompt_chars":        turn.PromptChars,
		"aha_prompt_tokens":       (turn.PromptChars + 3) / 4,
		"context_tokens":          contextTokens,
		"context_window":          turn.ContextWindow,
		"context_percent":         contextPercent,
		"context_collected":       contextCollected,
		"session_size_bytes":      int64(0),
		"session_exists":          false,
		"session_active":          active.ID != "",
		"session_id":              active.ProviderSession,
		"session_status":          sessionStatus,
		"session_count":           len(sessions),
	}
}

func cloneUsage(usage map[string]any) map[string]any {
	result := make(map[string]any, len(usage)+1)
	for key, value := range usage {
		result[key] = value
	}
	return result
}

func usageTotalTokens(usage map[string]any, backend string) float64 {
	return domain.ReadTokenUsage(usage).Total(backend)
}

func applyRoundTiming(round *domain.TaskRound, now time.Time) {
	start := round.StartedAt
	if start.IsZero() {
		start = round.CreatedAt
	}
	round.ElapsedMS = elapsedMilliseconds(start, round.FinishedAt, now)
}

func (s *Server) applyLiveThroughput(summary *domain.TaskUsageSummary, turns []domain.Turn, activity *domain.TaskActivity, now time.Time) {
	if s.app == nil {
		return
	}
	for i := range turns {
		turn := &turns[i]
		if turn.Status != domain.TurnRunning && turn.Status != domain.TurnWaiting {
			continue
		}
		active, wait, estimate := s.app.TurnGeneration(*turn, now)
		output := usageNumber(turn.Usage, "output_tokens")
		if output <= 0 {
			output = estimate
		}
		live := domain.LiveThroughput(active, wait, output)
		live.StartupMS = turn.BackendStartDurationMS
		live.LongestTool, live.LongestToolMS = s.app.LongestToolWait(turn.ID, now)
		turn.Throughput = &live
		if summary.Current == nil || activity != nil && activity.TurnID == turn.ID {
			summary.Current = &live
		}
	}
}

func applyTurnTimings(turns []domain.Turn, now time.Time) {
	for index := range turns {
		turn := &turns[index]
		terminal := turn.Status.Terminal()
		if terminal {
			timing := turn.FinalThroughput()
			turn.Throughput = &timing
		}
		turn.ElapsedMS = elapsedMilliseconds(turn.QueuedAt, turn.FinishedAt, now)
		if !turn.PreparedAt.IsZero() {
			turn.QueueDurationMS = elapsedMilliseconds(turn.QueuedAt, turn.PreparedAt, now)
			turn.PrepareDurationMS = elapsedMilliseconds(turn.PreparedAt, turn.StartedAt, now)
		} else if turn.Status == domain.TurnQueued {
			turn.QueueDurationMS = elapsedMilliseconds(turn.QueuedAt, time.Time{}, now)
		}
		turn.ContextPrepareDurationMS = stageElapsedMilliseconds(turn.PreparedAt, turn.ContextReadyAt, terminal, now)
		turn.SessionWakeDurationMS = stageElapsedMilliseconds(turn.ContextReadyAt, turn.SessionReadyAt, terminal, now)
		if !turn.StartedAt.IsZero() {
			turn.RunDurationMS = elapsedMilliseconds(turn.StartedAt, turn.FinishedAt, now)
			backendStartEnd := turn.FirstEventAt
			if backendStartEnd.IsZero() {
				backendStartEnd = turn.BackendFinishedAt
			}
			turn.BackendStartDurationMS = stageElapsedMilliseconds(turn.StartedAt, backendStartEnd, terminal, now)
		}
		turn.ActiveDurationMS = stageElapsedMilliseconds(turn.FirstEventAt, turn.BackendFinishedAt, terminal, now)
		turn.FinalizeDurationMS = stageElapsedMilliseconds(turn.BackendFinishedAt, turn.FinishedAt, terminal, now)
	}
}

func stageElapsedMilliseconds(start, end time.Time, terminal bool, now time.Time) int64 {
	if start.IsZero() || end.IsZero() && terminal {
		return 0
	}
	return elapsedMilliseconds(start, end, now)
}

func elapsedMilliseconds(start, end, now time.Time) int64 {
	if start.IsZero() {
		return 0
	}
	if end.IsZero() {
		end = now
	}
	if end.Before(start) {
		return 0
	}
	return end.Sub(start).Milliseconds()
}

func turnContextPercent(turn domain.Turn) float64 {
	if turn.ContextWindow <= 0 || usageNumber(turn.Usage, "context_inconsistent") > 0 {
		return 0
	}
	input := usageNumber(turn.Usage, "context_tokens")
	if input <= 0 {
		return 0
	}
	percent := input / float64(turn.ContextWindow) * 100
	if percent > 100 {
		percent = 100
	}
	return float64(int(percent*10+0.5)) / 10
}

func (s *Server) applyTurnContextUsage(ctx context.Context, turns []domain.Turn) {
	s.applyStoredTurnContextUsage(ctx, turns)
	s.applyCodexRuntimeContext(ctx, turns)
}

// A detail has usable recorded usage even when a transcript is offline.
// Network filesystem calls (including Windows UNC glob/stat) may ignore
// cancellation. Bound both the wait and the number of outstanding probes.
// Only an on-time result may change the response.
func (s *Server) enrichDetailContext(ctx context.Context, turns []domain.Turn, load func(context.Context, []domain.Turn)) {
	if len(turns) == 0 || ctx.Err() != nil {
		return
	}
	s.detailTranscriptOnce.Do(func() { s.detailTranscriptSlots = make(chan struct{}, 4) })
	ctx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	select {
	case s.detailTranscriptSlots <- struct{}{}:
	case <-ctx.Done():
		return
	}
	working := slices.Clone(turns)
	for i := range working {
		working[i].Usage = cloneUsage(working[i].Usage)
	}
	finished := make(chan struct{})
	go func() {
		defer func() { <-s.detailTranscriptSlots; close(finished) }()
		runTaskDetailQuery(working[0].TaskID, "transcript", s.recordTaskDetailPanic, func() { load(ctx, working) })
	}()
	select {
	case <-finished:
		if ctx.Err() == nil {
			copy(turns, working)
		}
	case <-ctx.Done():
	}
}

func (s *Server) applyStoredTurnContextUsage(ctx context.Context, turns []domain.Turn) {
	backends := map[string]string{}
	for index := range turns {
		turn := &turns[index]
		if turn.Usage == nil {
			turn.Usage = map[string]any{}
		}
		rawInput := usageNumber(turn.Usage, "input_tokens")
		var backend string
		if rawInput > 0 || turn.Usage["total_tokens"] != nil {
			var ok bool
			backend, ok = backends[turn.RuntimeConfigSnapshotID]
			if !ok {
				snapshot, err := s.store.RuntimeSnapshot(ctx, turn.RuntimeConfigSnapshotID)
				if err == nil {
					backend = snapshot.Backend
				}
				backends[turn.RuntimeConfigSnapshotID] = backend
			}

			// Old Codex turns stored a cumulative total alongside per-turn inputs.
			if backend == "codex" && turn.Usage["total_tokens"] != nil {
				turn.Usage["total_tokens"] = rawInput + usageNumber(turn.Usage, "output_tokens")
			}
		}
		if turn.ContextWindow > 0 && turn.Usage["context_used_tokens"] != nil {
			// ACP reports context occupancy independently of its per-prompt
			// token totals.
			turn.Usage["context_tokens"] = usageNumber(turn.Usage, "context_used_tokens")
			if rawInput > 0 {
				turn.Usage["total_input_tokens"] = rawInput
			}
			continue
		}
		if rawInput <= 0 {
			if !turn.Status.Terminal() && turn.PromptChars > 0 {
				turn.Usage["context_tokens"] = float64(turn.PromptChars) / 4
			}
			continue
		}
		contextTokens := contextTokensForUsage(backend, turn.Usage)
		turn.Usage["total_input_tokens"] = rawInput
		if turn.ContextWindow > 0 && contextTokens > float64(turn.ContextWindow) {
			delete(turn.Usage, "context_tokens")
			turn.Usage["context_inconsistent"] = float64(1)
			continue
		}
		turn.Usage["context_tokens"] = contextTokens
		delete(turn.Usage, "context_inconsistent")
	}
}

func (s *Server) applyCodexRuntimeContext(ctx context.Context, turns []domain.Turn) {
	if len(turns) == 0 {
		return
	}
	task, err := s.store.Task(ctx, turns[0].TaskID)
	if err != nil {
		return
	}
	sessions, err := s.store.ActiveBackendSessionsForTask(ctx, task.ID)
	if err != nil || len(sessions) == 0 {
		return
	}
	workspace, err := s.runtimeWorkspace(ctx, task.WorkspaceID)
	if err != nil {
		return
	}
	byID := map[string]domain.BackendSession{}
	byAgent := map[string]domain.BackendSession{}
	for _, session := range sessions {
		byID[session.ID] = session
		byAgent[session.AgentID] = session
	}
	latest := map[string]int{}
	for index := range turns {
		current, ok := latest[turns[index].AgentID]
		if !ok || turns[index].Sequence > turns[current].Sequence {
			latest[turns[index].AgentID] = index
		}
	}
	defer store.RecordReadTime(ctx, "transcript", time.Now())
	samples := map[string]runtimeContextSample{}
	missing := map[string]bool{}
	for _, index := range latest {
		if ctx.Err() != nil {
			return
		}
		turn := &turns[index]
		session, ok := byID[turn.BackendSessionID]
		if !ok {
			session, ok = byAgent[turn.AgentID]
		}
		if !ok {
			continue
		}
		// DSH reports per-step usage in its JSON projection, which AHA already
		// stores on the Turn. Its private JSONL session format is not one of the
		// Codex/Claude transcripts read below, so keep the recorded occupancy.
		if session.Backend == "dsh" {
			continue
		}
		sample, cached := samples[session.ID]
		if !cached && !missing[session.ID] {
			var found bool
			if usesSSH(workspace) {
				sample = s.readSSHTranscript(ctx, workspace, taskRuntimeWorkDir(task, workspace), session, *turn).sample
				found = sample.InputTokens > 0
			} else if session.Backend == "claude" {
				sample, found = claudeRuntimeContext(
					ctx, session, workspace, taskRuntimeWorkDir(task, workspace), &s.runtimeContextCache,
				)
			} else {
				sample, found = codexRuntimeContext(
					ctx, session, workspace, taskRuntimeWorkDir(task, workspace), &s.runtimeContextCache,
				)
			}
			if found {
				samples[session.ID] = sample
			} else {
				missing[session.ID] = true
			}
		}
		// Only the occupancy is required. A Codex transcript reports the model's
		// window alongside it and that value replaces the Turn's; a Claude one
		// records usage per message and no window at all, so requiring one here
		// would discard every Claude sample and leave the page reading the Turn's
		// session cumulative -- which exceeds the window and blanks the row.
		if sample.InputTokens <= 0 {
			continue
		}
		if sample.ContextWindow > 0 {
			turn.ContextWindow = sample.ContextWindow
		}
		if turn.Usage == nil {
			turn.Usage = map[string]any{}
		}
		// The window to judge the occupancy against: the transcript's when it
		// carries one, otherwise the Turn's own recorded window. Claude records
		// none in the transcript, so judging against the sample alone would make
		// every measured occupancy look like it overflows.
		window := sample.ContextWindow
		if window <= 0 {
			window = turn.ContextWindow
		}
		if window > 0 && sample.InputTokens > float64(window) {
			delete(turn.Usage, "context_tokens")
			turn.Usage["context_inconsistent"] = float64(1)
			continue
		}
		turn.Usage["context_tokens"] = sample.InputTokens
		delete(turn.Usage, "context_inconsistent")
	}
}

func (s *Server) runtimeWorkspace(ctx context.Context, workspaceID string) (domain.Workspace, error) {
	item, err := s.store.Workspace(ctx, workspaceID)
	if err != nil {
		return domain.Workspace{}, err
	}
	if item.SSHCredentialRef != "" && s.secrets != nil {
		item.SSHPassword, _ = s.secrets.Get(item.SSHCredentialRef)
	}
	return item, nil
}

func taskRuntimeWorkDir(task domain.Task, workspace domain.Workspace) string {
	if task.TaskWorkspacePath != "" {
		return task.TaskWorkspacePath
	}
	return workspace.RootPath
}

func contextTokensForUsage(backend string, current map[string]any) float64 {
	currentInput := usageNumber(current, "input_tokens")
	if domain.SessionSumsTurns(backend) || backend == "dsh" {
		cacheRead := usageNumber(current, "cached_input_tokens")
		if cacheRead <= 0 {
			cacheRead = usageNumber(current, "cache_read_input_tokens")
		}
		return currentInput + cacheRead +
			usageNumber(current, "cache_creation_input_tokens")
	}
	return currentInput
}

func usageNumber(usage map[string]any, key string) float64 {
	return domain.UsageNumber(usage, key)
}

func (s *Server) submitMessage(writer http.ResponseWriter, request *http.Request) {
	s.submitMessageForAgent(writer, request, "main")
}

func (s *Server) submitAgentMessage(writer http.ResponseWriter, request *http.Request) {
	s.submitMessageForAgent(writer, request, request.PathValue("agent"))
}

func (s *Server) submitMessageForAgent(writer http.ResponseWriter, request *http.Request, agentID string) {
	if s.rejectRetiredChannelTaskWrite(writer, request, request.PathValue("id")) {
		return
	}
	var payload struct {
		Content       string   `json:"content"`
		AttachmentIDs []string `json:"attachment_ids"`
	}
	if err := decodeJSON(request, &payload); err != nil {
		writeError(writer, http.StatusBadRequest, "invalid_json")
		return
	}
	started := time.Now()
	turn, err := s.app.SubmitOwnerWebMessageWithAttachments(request.Context(), request.PathValue("id"), agentID, payload.Content, payload.AttachmentIDs)
	store.RecordReadTime(request.Context(), "submit", started)
	defer store.RecordReadTime(request.Context(), "response", time.Now())
	if err != nil {
		status := http.StatusBadRequest
		code := "submit_message_failed"
		if errors.Is(err, store.ErrActiveTurn) {
			status = http.StatusConflict
			code = "active_turn_exists"
		}
		writeJSON(writer, status, map[string]any{"ok": false, "error": code, "message": err.Error()})
		return
	}
	result := map[string]any{"ok": true, "queued": true}
	if turn.ID != "" {
		result["turn"] = turn
		result["started"] = true
	} else {
		result["started"] = false
	}
	writeJSON(writer, http.StatusAccepted, result)
}

func (s *Server) taskAgents(writer http.ResponseWriter, request *http.Request) {
	taskID := request.PathValue("id")
	if _, err := s.store.Task(request.Context(), taskID); err != nil {
		writeError(writer, http.StatusNotFound, "task_not_found")
		return
	}
	agents, err := s.app.TaskAgents(request.Context(), taskID)
	if err != nil {
		writeError(writer, http.StatusInternalServerError, "list_task_agents_failed")
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"ok": true, "agents": agents})
}

func (s *Server) updateTaskCollaboration(writer http.ResponseWriter, request *http.Request) {
	if s.rejectRetiredChannelTaskWrite(writer, request, request.PathValue("id")) {
		return
	}
	if s.rejectCompletedTaskWrite(writer, request, request.PathValue("id")) {
		return
	}
	var payload struct {
		CollaborationMode string `json:"collaboration_mode"`
		MaxAgents         int    `json:"max_agents"`
	}
	if err := decodeJSON(request, &payload); err != nil {
		writeError(writer, http.StatusBadRequest, "invalid_json")
		return
	}
	task, err := s.app.UpdateTaskCollaboration(
		request.Context(), request.PathValue("id"), payload.CollaborationMode, payload.MaxAgents,
	)
	if err != nil {
		writeJSON(writer, http.StatusBadRequest, map[string]any{
			"ok": false, "error": "update_collaboration_failed", "message": err.Error(),
		})
		return
	}
	s.audit(request, "task.update_collaboration", "task", task.ID, map[string]any{
		"collaboration_mode": task.CollaborationMode, "max_agents": task.MaxAgents,
	})
	writeJSON(writer, http.StatusOK, map[string]any{"ok": true, "task": task})
}

func (s *Server) updateAgentConfig(writer http.ResponseWriter, request *http.Request) {
	if s.rejectRetiredChannelTaskWrite(writer, request, request.PathValue("id")) {
		return
	}
	if s.rejectCompletedTaskWrite(writer, request, request.PathValue("id")) {
		return
	}
	var payload struct {
		Backend             string  `json:"backend"`
		ModelSource         string  `json:"model_source"`
		ModelID             string  `json:"model_id"`
		WireModel           string  `json:"wire_model"`
		CodexAccountID      string  `json:"codex_account_id"`
		AgyAccountID        *string `json:"agy_account_id"`
		ClaudeAccountID     *string `json:"claude_account_id"`
		AccountMode         string  `json:"account_mode"`
		ReasoningEffort     string  `json:"reasoning_effort"`
		StreamIdleTimeoutMS *int    `json:"stream_idle_timeout_ms"`
		StreamMaxRetries    *int    `json:"stream_max_retries"`
		Filesystem          string  `json:"filesystem"`
		Approval            string  `json:"approval"`
		ProxyEnabled        *bool   `json:"proxy_enabled"`
		FastMode            *bool   `json:"fast_mode"`
		// StreamInput is accepted from older clients and ignored. It is not part
		// of UpdateAgentConfigInput anymore, so it cannot enable or disable live
		// inbox delivery.
		StreamInput *bool `json:"stream_input"`
		InheritMain *bool `json:"inherit_main"`
	}
	if err := decodeJSON(request, &payload); err != nil {
		writeError(writer, http.StatusBadRequest, "invalid_json")
		return
	}
	result, err := s.app.ApplyAgentConfig(
		request.Context(), request.PathValue("id"), request.PathValue("agent"),
		app.UpdateAgentConfigInput{
			Backend: payload.Backend, ModelSource: payload.ModelSource, ModelID: payload.ModelID,
			WireModel: payload.WireModel, CodexAccountID: payload.CodexAccountID, AgyAccountID: payload.AgyAccountID, ClaudeAccountID: payload.ClaudeAccountID, AccountMode: payload.AccountMode, ReasoningEffort: payload.ReasoningEffort,
			StreamIdleTimeoutMS: payload.StreamIdleTimeoutMS, StreamMaxRetries: payload.StreamMaxRetries,
			Filesystem: payload.Filesystem, Approval: payload.Approval, ProxyEnabled: payload.ProxyEnabled,
			FastMode: payload.FastMode, InheritMain: payload.InheritMain,
		},
	)
	if err != nil {
		status, code, message := http.StatusBadRequest, "update_agent_failed", err.Error()
		if coded, ok := app.AsCodedError(err); ok {
			status, code, message = coded.Status, coded.Code, coded.Message
			if status == 0 {
				status = http.StatusBadRequest
			}
		}
		writeJSON(writer, status, map[string]any{"ok": false, "error": code, "message": message})
		return
	}
	auditData := map[string]any{
		"task_id": result.Agent.TaskID, "agent_id": result.Agent.AgentID,
		"changed": result.Changed, "status": result.Status,
		"previous_model_source": result.Previous.ModelSource, "previous_model_id": result.Previous.ModelID,
		"previous_account_mode": result.Previous.AccountMode,
		"previous_wire_model":   result.Previous.WireModel, "previous_codex_account_id": result.Previous.CodexAccountID, "previous_agy_account_id": result.Previous.AgyAccountID, "previous_claude_account_id": result.Previous.ClaudeAccountID,
		"model_source": result.Current.ModelSource, "model_id": result.Current.ModelID,
		"account_mode": result.Current.AccountMode,
		"wire_model":   result.Current.WireModel, "codex_account_id": result.Current.CodexAccountID, "agy_account_id": result.Current.AgyAccountID, "claude_account_id": result.Current.ClaudeAccountID,
	}
	s.audit(request, "agent.update_config", "task_agent", result.Agent.TaskID+":"+result.Agent.AgentID, auditData)
	writeJSON(writer, http.StatusOK, map[string]any{
		"ok": true, "status": result.Status, "changed": result.Changed, "agent": result.Agent,
	})
}

func (s *Server) compactAgentSession(writer http.ResponseWriter, request *http.Request) {
	s.rotateAgentSession(writer, request, true)
}

func (s *Server) resetAgentSession(writer http.ResponseWriter, request *http.Request) {
	s.rotateAgentSession(writer, request, false)
}

func (s *Server) rotateAgentSession(writer http.ResponseWriter, request *http.Request, compact bool) {
	taskID, agentID := request.PathValue("id"), request.PathValue("agent")
	if s.rejectRetiredChannelTaskWrite(writer, request, taskID) {
		return
	}
	if s.rejectCompletedTaskWrite(writer, request, taskID) {
		return
	}
	var session domain.BackendSession
	var err error
	action := "reset"
	if compact {
		action = "compact"
		session, err = s.app.CompactAgentSession(request.Context(), taskID, agentID)
	} else {
		session, err = s.app.ResetAgentSession(request.Context(), taskID, agentID)
	}
	if err != nil {
		status := http.StatusBadRequest
		code := "session_" + action + "_failed"
		if errors.Is(err, store.ErrActiveTurn) {
			status = http.StatusConflict
			code = "active_turn_exists"
		}
		writeJSON(writer, status, map[string]any{"ok": false, "error": code, "message": err.Error()})
		return
	}
	s.audit(request, "agent.session_"+action, "task_agent", taskID+":"+agentID, map[string]any{
		"old_backend_session_id": session.ID,
	})
	writeJSON(writer, http.StatusOK, map[string]any{
		"ok": true, "agent_id": agentID, "old_backend_session_id": session.ID, "status": session.Status,
	})
}

// rejectCompletedTaskWrite freezes a Task that already reached "completed".
// Its configuration, Agent runtime and attachments stay readable but can no
// longer be changed; the only way forward is POST /api/v1/tasks/{id}/reopen,
// which the Web UI asks the Owner to confirm first.
func (s *Server) rejectCompletedTaskWrite(writer http.ResponseWriter, request *http.Request, taskID string) bool {
	// A missing Task is not this guard's concern: remote mirrors and genuinely
	// unknown IDs keep whatever response their own handler already produced.
	task, err := s.store.Task(request.Context(), taskID)
	if err != nil || task.Status != domain.TaskCompleted {
		return false
	}
	writeJSON(writer, http.StatusConflict, map[string]any{
		"ok": false, "error": "task_completed_read_only", "message": "任务已完成，禁止编辑；请先重新打开任务",
	})
	return true
}

func (s *Server) updateTaskTitle(writer http.ResponseWriter, request *http.Request) {
	id := request.PathValue("id")
	if s.rejectRetiredChannelTaskWrite(writer, request, id) {
		return
	}
	if s.rejectCompletedTaskWrite(writer, request, id) {
		return
	}
	var payload struct {
		Title             *string          `json:"title"`
		CollaborationMode *string          `json:"collaboration_mode"`
		MaxAgents         *int             `json:"max_agents"`
		KnowledgePolicy   *string          `json:"knowledge_policy"`
		SkillIDs          *[]string        `json:"skill_ids"`
		MCPServerIDs      *[]string        `json:"mcp_server_ids"`
		AgentCapabilities *map[string]bool `json:"agent_capabilities"`
	}
	if err := decodeJSON(request, &payload); err != nil {
		writeError(writer, http.StatusBadRequest, "invalid_json")
		return
	}
	if payload.Title == nil && payload.CollaborationMode == nil && payload.MaxAgents == nil && payload.KnowledgePolicy == nil && payload.SkillIDs == nil && payload.MCPServerIDs == nil && payload.AgentCapabilities == nil {
		writeError(writer, http.StatusBadRequest, "task_update_required")
		return
	}
	task, err := s.store.Task(request.Context(), id)
	if err != nil {
		writeError(writer, http.StatusNotFound, "task_not_found")
		return
	}
	if payload.Title != nil {
		title := strings.TrimSpace(*payload.Title)
		if title == "" {
			writeError(writer, http.StatusBadRequest, "task_title_required")
			return
		}
		if err := s.store.UpdateTaskTitle(request.Context(), id, title, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
			writeError(writer, http.StatusInternalServerError, "update_task_title_failed")
			return
		}
	}
	if payload.CollaborationMode != nil || payload.MaxAgents != nil {
		mode := task.CollaborationMode
		maxAgents := task.MaxAgents
		if payload.CollaborationMode != nil {
			mode = *payload.CollaborationMode
		}
		if payload.MaxAgents != nil {
			maxAgents = *payload.MaxAgents
		}
		if _, err := s.app.UpdateTaskCollaboration(request.Context(), id, mode, maxAgents); err != nil {
			writeJSON(writer, http.StatusBadRequest, map[string]any{
				"ok": false, "error": "update_collaboration_failed", "message": err.Error(),
			})
			return
		}
	}
	if payload.KnowledgePolicy != nil {
		policy := strings.TrimSpace(*payload.KnowledgePolicy)
		// "inherit" is retired. Accepting it keeps an older Web tab working and
		// normalizes it to the enabled switch without a data migration.
		switch policy {
		case "inherit":
			policy = "enabled"
		case "enabled", "disabled":
		default:
			writeError(writer, http.StatusBadRequest, "invalid_knowledge_policy")
			return
		}
		if err := s.store.UpdateTaskKnowledgePolicy(request.Context(), id, policy, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
			writeError(writer, http.StatusInternalServerError, "update_knowledge_policy_failed")
			return
		}
	}
	if payload.SkillIDs != nil {
		if _, err := s.app.UpdateTaskSkills(request.Context(), id, *payload.SkillIDs); err != nil {
			writeJSON(writer, http.StatusBadRequest, map[string]any{"ok": false, "error": "update_task_skills_failed", "message": err.Error()})
			return
		}
	}
	if payload.MCPServerIDs != nil {
		if _, err := s.app.SetTaskMCPServers(request.Context(), id, *payload.MCPServerIDs); err != nil {
			writeJSON(writer, http.StatusBadRequest, map[string]any{"ok": false, "error": "update_task_mcp_failed", "message": err.Error()})
			return
		}
	}
	if payload.AgentCapabilities != nil {
		capabilities := normalizeTaskAgentCapabilities(*payload.AgentCapabilities)
		if err := s.store.UpdateTaskAgentCapabilities(request.Context(), id, capabilities, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
			writeError(writer, http.StatusInternalServerError, "update_agent_capabilities_failed")
			return
		}
	}
	task, err = s.store.Task(request.Context(), id)
	if err != nil {
		writeError(writer, http.StatusNotFound, "task_not_found")
		return
	}
	s.audit(request, "task.update", "task", id, nil)
	writeJSON(writer, http.StatusOK, map[string]any{"ok": true, "task": task})
}

func normalizeTaskAgentCapabilities(input map[string]bool) map[string]bool {
	result := map[string]bool{}
	for _, name := range []string{"workspace_read", "task_create", "clone_hardware"} {
		if input[name] {
			result[name] = true
		}
	}
	if result["clone_hardware"] {
		result["task_create"] = true
	}
	if result["task_create"] {
		result["workspace_read"] = true
	}
	return result
}

func (s *Server) completeTask(writer http.ResponseWriter, request *http.Request) {
	taskID := request.PathValue("id")
	if s.rejectRetiredChannelTaskWrite(writer, request, taskID) {
		return
	}
	if err := s.app.CompleteTask(request.Context(), taskID); err != nil {
		status := http.StatusBadRequest
		code := "complete_task_failed"
		switch {
		case errors.Is(err, store.ErrActiveTurn):
			status = http.StatusConflict
			code = "active_turn_exists"
		case errors.Is(err, store.ErrPendingInbox):
			status = http.StatusConflict
			code = "pending_inbox_exists"
		}
		writeJSON(writer, status, map[string]any{"ok": false, "error": code, "message": err.Error()})
		return
	}
	s.audit(request, "task.complete", "task", taskID, nil)
	writeJSON(writer, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) reopenTask(writer http.ResponseWriter, request *http.Request) {
	taskID := request.PathValue("id")
	if s.rejectRetiredChannelTaskWrite(writer, request, taskID) {
		return
	}
	if err := s.app.ReopenTask(request.Context(), taskID); err != nil {
		status := http.StatusBadRequest
		code := "reopen_task_failed"
		if errors.Is(err, store.ErrActiveTurn) {
			status = http.StatusConflict
			code = "active_turn_exists"
		}
		writeJSON(writer, status, map[string]any{"ok": false, "error": code, "message": err.Error()})
		return
	}
	s.audit(request, "task.reopen", "task", taskID, nil)
	writeJSON(writer, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) interruptTurn(writer http.ResponseWriter, request *http.Request) {
	turnID := request.PathValue("id")
	if err := s.app.InterruptTurn(request.Context(), turnID); err != nil {
		writeJSON(writer, http.StatusBadRequest, map[string]any{"ok": false, "error": "interrupt_turn_failed", "message": err.Error()})
		return
	}
	s.audit(request, "turn.interrupt", "turn", turnID, nil)
	writeJSON(writer, http.StatusAccepted, map[string]any{"ok": true})
}

func (s *Server) interruptRound(writer http.ResponseWriter, request *http.Request) {
	roundID := request.PathValue("id")
	if err := s.app.InterruptRound(request.Context(), roundID); err != nil {
		writeJSON(writer, http.StatusBadRequest, map[string]any{"ok": false, "error": "interrupt_round_failed", "message": err.Error()})
		return
	}
	s.audit(request, "round.interrupt", "round", roundID, nil)
	writeJSON(writer, http.StatusAccepted, map[string]any{"ok": true})
}

func (s *Server) allEvents(writer http.ResponseWriter, request *http.Request) {
	flusher, ok := writer.(http.Flusher)
	if !ok {
		writeError(writer, http.StatusInternalServerError, "streaming_unsupported")
		return
	}
	writer.Header().Set("Content-Type", "text/event-stream")
	writer.Header().Set("Cache-Control", "no-cache")
	writer.Header().Set("Connection", "keep-alive")
	writer.Header().Set("X-Accel-Buffering", "no")
	writer.WriteHeader(http.StatusOK)
	channel, unsubscribe := s.app.Hub().SubscribeAll()
	defer unsubscribe()
	heartbeat := time.NewTicker(20 * time.Second)
	defer heartbeat.Stop()
	for {
		select {
		case <-request.Context().Done():
			return
		case event := <-channel:
			writeSSE(writer, event)
			flusher.Flush()
		case <-heartbeat.C:
			_, _ = fmt.Fprint(writer, "event: heartbeat\ndata: {}\n\n")
			flusher.Flush()
		}
	}
}

func (s *Server) taskEvents(writer http.ResponseWriter, request *http.Request) {
	taskID := request.PathValue("id")
	if _, err := s.store.Task(request.Context(), taskID); err != nil {
		writeError(writer, http.StatusNotFound, "task_not_found")
		return
	}
	flusher, ok := writer.(http.Flusher)
	if !ok {
		writeError(writer, http.StatusInternalServerError, "streaming_unsupported")
		return
	}
	writer.Header().Set("Content-Type", "text/event-stream")
	writer.Header().Set("Cache-Control", "no-cache")
	writer.Header().Set("Connection", "keep-alive")
	writer.Header().Set("X-Accel-Buffering", "no")
	writer.WriteHeader(http.StatusOK)
	channel, unsubscribe := s.app.Hub().Subscribe(taskID)
	defer unsubscribe()
	after := queryInt(request, "after", 0)
	if lastID := strings.TrimSpace(request.Header.Get("Last-Event-ID")); lastID != "" {
		if value, err := strconv.ParseInt(lastID, 10, 64); err == nil && value > after {
			after = value
		}
	}
	cursor := after
	for {
		history, _ := s.store.EventsAfter(request.Context(), "task", taskID, cursor, 500)
		for _, event := range history {
			writeSSE(writer, event)
			cursor = event.Sequence
		}
		if len(history) < 500 {
			break
		}
	}
	flusher.Flush()
	heartbeat := time.NewTicker(time.Second)
	defer heartbeat.Stop()
	for {
		select {
		case <-request.Context().Done():
			return
		case event := <-channel:
			// Live only. Do not assign an SSE id, advance the replay cursor or
			// let a long-lived subscription outlast its owner login for this hint.
			if event.Sequence == 0 && event.Type == "app_opened" && event.AggregateID == taskID {
				login, _ := sessionFromContext(request.Context())
				if !s.appLoginValid(request.Context(), login) {
					return
				}
				data, _ := json.Marshal(event.Data)
				_, _ = fmt.Fprintf(writer, "event: app_opened\ndata: %s\n\n", data)
				flusher.Flush()
				continue
			}
			if event.Sequence <= cursor {
				continue
			}
			writeSSE(writer, event)
			cursor = event.Sequence
			flusher.Flush()
		case <-heartbeat.C:
			_, _ = fmt.Fprint(writer, "event: heartbeat\ndata: {}\n\n")
			flusher.Flush()
		}
	}
}

func writeSSE(writer http.ResponseWriter, event any) {
	data, _ := json.Marshal(event)
	if item, ok := event.(domain.Event); ok && item.Sequence > 0 {
		_, _ = fmt.Fprintf(writer, "id: %d\nevent: update\ndata: %s\n\n", item.Sequence, data)
		return
	}
	_, _ = fmt.Fprintf(writer, "event: update\ndata: %s\n\n", data)
}

// returnTaskToPrimaryModel moves a pet or channel-host Task that runs on a
// fallback (or a hand-picked model) back to its primary model 0 from the next
// Turn. It is refused while the primary is still cooling down.
func (s *Server) returnTaskToPrimaryModel(writer http.ResponseWriter, request *http.Request) {
	taskID := request.PathValue("id")
	if s.rejectRetiredChannelTaskWrite(writer, request, taskID) {
		return
	}
	if s.rejectCompletedTaskWrite(writer, request, taskID) {
		return
	}
	agents, err := s.app.ReturnTaskToPrimaryModel(request.Context(), taskID)
	if err != nil {
		status, code, message := http.StatusBadRequest, "return_primary_failed", err.Error()
		if errors.Is(err, sql.ErrNoRows) {
			status, code = http.StatusNotFound, "task_not_found"
		}
		if coded, ok := app.AsCodedError(err); ok {
			status, code, message = coded.Status, coded.Code, coded.Message
			if status == 0 {
				status = http.StatusBadRequest
			}
		}
		writeJSON(writer, status, map[string]any{"ok": false, "error": code, "message": message})
		return
	}
	s.audit(request, "agent.return_primary_model", "task_agent", taskID+":main", nil)
	writeJSON(writer, http.StatusOK, map[string]any{"ok": true, "agents": agents})
}
