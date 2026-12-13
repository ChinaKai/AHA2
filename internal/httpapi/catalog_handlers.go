package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
	workspacepkg "github.com/ChinaKai/AHA2/internal/workspace"
)

func (s *Server) listProjects(writer http.ResponseWriter, request *http.Request) {
	options, err := parseListOptions(request)
	if err != nil {
		writeJSON(writer, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid_list_options", "message": err.Error()})
		return
	}
	if s.app != nil {
		if err := s.app.EnsurePetProject(request.Context()); err != nil {
			writeError(writer, http.StatusInternalServerError, "ensure_pet_project_failed")
			return
		}
	}
	var page listPage[domain.Project]
	if options.Paged {
		cursorAt, cursorID, cursorErr := listCursorPosition(options, "projects")
		if cursorErr != nil {
			writeJSON(writer, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid_cursor", "message": cursorErr.Error()})
			return
		}
		items, hasMore, listErr := s.store.ListProjectsPage(request.Context(), cursorAt, cursorID, options.Limit)
		if listErr != nil {
			writeError(writer, http.StatusInternalServerError, "list_projects_failed")
			return
		}
		page = storeListPage(items, hasMore, "projects", func(item domain.Project) (time.Time, string) { return item.CreatedAt, item.ID })
	} else {
		items, listErr := s.store.ListProjects(request.Context())
		if listErr != nil {
			writeError(writer, http.StatusInternalServerError, "list_projects_failed")
			return
		}
		visible := items[:0]
		for _, item := range items {
			if item.ProjectType != "knowledge" {
				visible = append(visible, item)
			}
		}
		page = listPage[domain.Project]{Items: visible}
	}
	counts, err := s.store.TaskFacetCounts(request.Context())
	if err != nil {
		writeError(writer, http.StatusInternalServerError, "list_project_task_counts_failed")
		return
	}
	s.decorateChannelProjects(request.Context(), page.Items)
	response := map[string]any{"ok": true, "active_task_count": counts.Status[string(domain.TaskActive)]}
	if options.Summary {
		response["projects"] = summarizeProjects(page.Items, counts)
	} else {
		items := make([]projectListItem, 0, len(page.Items))
		for _, item := range page.Items {
			items = append(items, projectListItem{Project: item, projectTaskCounts: countsForProject(counts, item.ID)})
		}
		response["projects"] = items
	}
	if options.Paged {
		response["has_more"] = page.HasMore
		response["next_cursor"] = page.NextCursor
	}
	writeJSON(writer, http.StatusOK, response)
}

func (s *Server) createProject(writer http.ResponseWriter, request *http.Request) {
	var payload struct {
		Name                  string `json:"name"`
		Description           string `json:"description"`
		ProjectType           string `json:"project_type"`
		RepositoryIdentity    string `json:"repository_identity"`
		DefaultBranch         string `json:"default_branch"`
		KnowledgePolicy       string `json:"knowledge_policy"`
		OnboardingOperationID string `json:"onboarding_operation_id"`
	}
	if err := decodeJSON(request, &payload); err != nil {
		writeError(writer, http.StatusBadRequest, "invalid_json")
		return
	}
	payload.Name = strings.TrimSpace(payload.Name)
	if payload.Name == "" {
		writeError(writer, http.StatusBadRequest, "project_name_required")
		return
	}
	projectType := strings.TrimSpace(payload.ProjectType)
	if projectType == "" {
		projectType = "folder"
	}
	if projectType != "folder" && projectType != "git" {
		writeError(writer, http.StatusBadRequest, "invalid_project_type")
		return
	}
	now := time.Now().UTC()
	item := domain.Project{
		ID: domain.NewID("project"), Name: payload.Name, Description: strings.TrimSpace(payload.Description),
		ProjectType:        projectType,
		RepositoryIdentity: strings.TrimSpace(payload.RepositoryIdentity), DefaultBranch: strings.TrimSpace(payload.DefaultBranch),
		KnowledgePolicy: normalizeProjectKnowledgePolicy(payload.KnowledgePolicy),
		CreatedAt:       now, UpdatedAt: now,
	}
	op, answered := s.beginOnboardingCreate(writer, request, strings.TrimSpace(payload.OnboardingOperationID), "project", "",
		onboardingFingerprint("project", "", item.Name, item.Description, item.ProjectType, item.RepositoryIdentity, item.DefaultBranch, item.KnowledgePolicy),
		func(objectID string) bool {
			existing, err := s.store.Project(request.Context(), objectID)
			if onboardingObjectGone(err) {
				return false
			}
			if err != nil {
				writeOnboardingUnsettled(writer, "project", objectID)
				return true
			}
			writeJSON(writer, http.StatusOK, map[string]any{"ok": true, "project": existing, "replayed": true})
			return true
		})
	if answered {
		return
	}
	defer op.done()
	ctx := op.context(request.Context())
	var createErr error
	if s.app != nil {
		item, createErr = s.app.CreateProject(ctx, item)
	} else {
		createErr = s.store.CreateProject(ctx, item)
	}
	if createErr != nil {
		objectID, landed, known := op.failed(request.Context())
		var spaceErr *app.KnowledgeSpaceError
		if errors.As(createErr, &spaceErr) {
			status := http.StatusInternalServerError
			if app.IsKnowledgeSpaceConflictError(createErr) {
				status = http.StatusConflict
			}
			writeJSON(writer, status, map[string]any{
				"ok": false, "error": spaceErr.Code, "message": spaceErr.Message,
				"project": item,
			})
			return
		}
		if landed || !known {
			writeOnboardingUnsettled(writer, "project", objectID)
			return
		}
		writeError(writer, http.StatusInternalServerError, "create_project_failed")
		return
	}
	s.audit(request, "project.create", "project", item.ID, map[string]any{"name": item.Name, "project_type": item.ProjectType})
	writeJSON(writer, http.StatusCreated, map[string]any{"ok": true, "project": item})
}

// retryProjectKnowledgeSpace re-runs space initialization after an error
// state. It never creates a legacy knowledge root.
func (s *Server) retryProjectKnowledgeSpace(writer http.ResponseWriter, request *http.Request) {
	if s.app == nil {
		writeError(writer, http.StatusServiceUnavailable, "knowledge_vault_unavailable")
		return
	}
	project, err := s.app.RetryProjectKnowledgeSpace(request.Context(), request.PathValue("id"))
	if err != nil {
		var spaceErr *app.KnowledgeSpaceError
		if errors.As(err, &spaceErr) {
			status := http.StatusInternalServerError
			if app.IsKnowledgeSpaceConflictError(err) {
				status = http.StatusConflict
			}
			writeJSON(writer, status, map[string]any{
				"ok": false, "error": spaceErr.Code, "message": spaceErr.Message, "project": project,
			})
			return
		}
		writeError(writer, http.StatusNotFound, "project_not_found")
		return
	}
	s.audit(request, "project.knowledge_space.retry", "project", project.ID, nil)
	writeJSON(writer, http.StatusOK, map[string]any{"ok": true, "project": project})
}

func (s *Server) updateProject(writer http.ResponseWriter, request *http.Request) {
	id := request.PathValue("id")
	if s.rejectRetiredChannelProjectWrite(writer, request, id) {
		return
	}
	existing, err := s.store.Project(request.Context(), id)
	if err != nil {
		writeError(writer, http.StatusNotFound, "project_not_found")
		return
	}
	if domain.IsSystemManagedProject(existing) {
		writeJSON(writer, http.StatusForbidden, map[string]any{
			"ok": false, "error": "system_project_read_only",
			"message": "系统托管的项目只读，请在对应的宠物或渠道页面管理",
		})
		return
	}
	var payload struct {
		Name               string `json:"name"`
		Description        string `json:"description"`
		ProjectType        string `json:"project_type"`
		RepositoryIdentity string `json:"repository_identity"`
		DefaultBranch      string `json:"default_branch"`
		KnowledgePolicy    string `json:"knowledge_policy"`
	}
	if err := decodeJSON(request, &payload); err != nil {
		writeError(writer, http.StatusBadRequest, "invalid_json")
		return
	}
	name := strings.TrimSpace(payload.Name)
	if name == "" {
		writeError(writer, http.StatusBadRequest, "project_name_required")
		return
	}
	projectType := strings.TrimSpace(payload.ProjectType)
	if projectType == "" {
		projectType = "folder"
	}
	if projectType != "folder" && projectType != "git" {
		writeError(writer, http.StatusBadRequest, "invalid_project_type")
		return
	}
	existing.Name = name
	existing.Description = strings.TrimSpace(payload.Description)
	existing.ProjectType = projectType
	existing.RepositoryIdentity = strings.TrimSpace(payload.RepositoryIdentity)
	existing.DefaultBranch = strings.TrimSpace(payload.DefaultBranch)
	existing.KnowledgePolicy = normalizeProjectKnowledgePolicy(payload.KnowledgePolicy)
	existing.UpdatedAt = time.Now().UTC()
	updateErr := error(nil)
	if s.app != nil {
		updateErr = s.app.UpdateProject(request.Context(), existing)
	} else {
		updateErr = s.store.UpdateProject(request.Context(), existing)
	}
	if updateErr != nil {
		writeError(writer, http.StatusInternalServerError, "update_project_failed")
		return
	}
	s.audit(request, "project.update", "project", id, map[string]any{"project_type": existing.ProjectType})
	writeJSON(writer, http.StatusOK, map[string]any{"ok": true, "project": existing})
}

func normalizeProjectKnowledgePolicy(value string) string {
	if strings.TrimSpace(value) == "disabled" {
		return "disabled"
	}
	return "enabled"
}

func (s *Server) listWorkspaces(writer http.ResponseWriter, request *http.Request) {
	projectID := request.URL.Query().Get("project_id")
	if s.app != nil && (projectID == "" || projectID == "project_pet") {
		if err := s.app.EnsurePetProject(request.Context()); err != nil {
			writeError(writer, http.StatusInternalServerError, "ensure_pet_project_failed")
			return
		}
	}
	items, err := s.store.ListWorkspaces(request.Context(), projectID)
	if err != nil {
		writeError(writer, http.StatusInternalServerError, "list_workspaces_failed")
		return
	}
	s.decorateChannelWorkspaces(request.Context(), items)
	writeJSON(writer, http.StatusOK, map[string]any{"ok": true, "workspaces": items})
}

func (s *Server) createWorkspace(writer http.ResponseWriter, request *http.Request) {
	var payload struct {
		ProjectID             string `json:"project_id"`
		Name                  string `json:"name"`
		Locality              string `json:"locality"`
		Transport             string `json:"transport"`
		RootPath              string `json:"root_path"`
		SSHHost               string `json:"ssh_host"`
		SSHUser               string `json:"ssh_user"`
		SSHPort               int    `json:"ssh_port"`
		SSHAuth               string `json:"ssh_auth"`
		SSHPassword           string `json:"ssh_password"`
		ClearSSHPassword      bool   `json:"clear_ssh_password"`
		Distro                string `json:"distro"`
		AgentAPIMode          string `json:"agent_api_mode"`
		AgentAPIURL           string `json:"agent_api_url"`
		OnboardingOperationID string `json:"onboarding_operation_id"`
	}
	if err := decodeJSON(request, &payload); err != nil {
		writeError(writer, http.StatusBadRequest, "invalid_json")
		return
	}
	if _, err := s.store.Project(request.Context(), payload.ProjectID); err != nil {
		writeError(writer, http.StatusBadRequest, "project_not_found")
		return
	}
	if s.rejectRetiredChannelProjectWrite(writer, request, payload.ProjectID) {
		return
	}
	if payload.SSHPort == 0 {
		payload.SSHPort = 22
	}
	if payload.Locality == "" {
		payload.Locality = "local"
	}
	if payload.Transport == "" {
		payload.Transport = "native"
	}
	if strings.TrimSpace(payload.Name) == "" || strings.TrimSpace(payload.RootPath) == "" {
		writeError(writer, http.StatusBadRequest, "workspace_name_and_path_required")
		return
	}
	now := time.Now().UTC()
	item := domain.Workspace{
		ID: domain.NewID("workspace"), ProjectID: payload.ProjectID, Name: strings.TrimSpace(payload.Name),
		Locality: payload.Locality, Transport: payload.Transport, RootPath: strings.TrimSpace(payload.RootPath),
		SSHHost: strings.TrimSpace(payload.SSHHost), SSHUser: strings.TrimSpace(payload.SSHUser), SSHPort: payload.SSHPort,
		Distro: strings.TrimSpace(payload.Distro),
		Health: "unknown", CreatedAt: now, UpdatedAt: now,
	}
	agentAPIMode, agentAPIURL, err := s.app.ValidateWorkspaceAgentAPI(request.Context(), payload.AgentAPIMode, payload.AgentAPIURL)
	if err != nil {
		writeJSON(writer, http.StatusBadRequest, map[string]any{"ok": false, "error": "workspace_agent_api_invalid", "message": err.Error()})
		return
	}
	item.AgentAPIMode, item.AgentAPIURL = agentAPIMode, agentAPIURL
	if item.Transport == "ssh" {
		item.SSHAuth = normalizeWorkspaceSSHAuth(payload.SSHAuth)
		if payload.SSHPassword != "" {
			if s.secrets == nil {
				writeError(writer, http.StatusInternalServerError, "secret_store_unavailable")
				return
			}
			item.SSHCredentialRef = workspaceSSHCredentialRef(item.ID)
			item.SSHPasswordConfigured = true
		}
		if err := validateWorkspaceSSH(item); err != nil {
			writeJSON(writer, http.StatusBadRequest, map[string]any{
				"ok": false, "error": "workspace_ssh_invalid", "message": err.Error(),
			})
			return
		}
	}
	// The password itself (and anything derived from it) stays out of the
	// fingerprint; whether one was sent is part of it.
	op, answered := s.beginOnboardingCreate(writer, request, strings.TrimSpace(payload.OnboardingOperationID), "workspace", item.ProjectID,
		onboardingFingerprint("workspace", item.ProjectID, item.Name, item.Locality, item.Transport, item.RootPath, item.SSHHost, item.SSHUser,
			item.SSHPort, item.SSHAuth, payload.SSHPassword != "", item.Distro, item.AgentAPIMode, item.AgentAPIURL),
		func(objectID string) bool {
			existing, err := s.store.Workspace(request.Context(), objectID)
			if onboardingObjectGone(err) {
				return false
			}
			if err != nil {
				writeOnboardingUnsettled(writer, "workspace", objectID)
				return true
			}
			body := map[string]any{"ok": true, "workspace": existing, "replayed": true}
			if payload.SSHPassword != "" {
				// A replay never writes the credential, and with no copy of
				// the saved password kept to compare, a password sent again
				// is not known to be the one saved: say it was not saved.
				body["ssh_password_saved"] = false
				body["notice"] = onboardingPasswordNotSaved
			}
			writeJSON(writer, http.StatusOK, body)
			return true
		})
	if answered {
		return
	}
	defer op.done()
	if payload.SSHPassword != "" && item.SSHCredentialRef != "" {
		if err := s.secrets.PutMany(map[string]string{item.SSHCredentialRef: payload.SSHPassword}); err != nil {
			op.failed(request.Context())
			writeError(writer, http.StatusInternalServerError, "store_secrets_failed")
			return
		}
	}
	if err := s.store.CreateWorkspace(op.context(request.Context()), item); err != nil {
		objectID, landed, known := op.failed(request.Context())
		if landed || !known {
			// The insert may have committed: keep the password it refers to.
			writeOnboardingUnsettled(writer, "workspace", objectID)
			return
		}
		if item.SSHCredentialRef != "" && s.secrets != nil {
			_ = s.secrets.DeleteMany([]string{item.SSHCredentialRef})
		}
		writeError(writer, http.StatusInternalServerError, "create_workspace_failed")
		return
	}
	s.audit(request, "workspace.create", "workspace", item.ID, map[string]any{"transport": item.Transport})
	writeJSON(writer, http.StatusCreated, map[string]any{"ok": true, "workspace": item})
}

func (s *Server) updateWorkspace(writer http.ResponseWriter, request *http.Request) {
	id := request.PathValue("id")
	if s.rejectRetiredChannelWorkspaceWrite(writer, request, id) {
		return
	}
	existing, err := s.store.Workspace(request.Context(), id)
	if err != nil {
		writeError(writer, http.StatusNotFound, "workspace_not_found")
		return
	}
	if existing.ReadOnly {
		writeJSON(writer, http.StatusForbidden, map[string]any{"ok": false, "error": "workspace_read_only", "message": "该 Workspace 属于其他设备，只能查看"})
		return
	}
	builtIn, _, err := s.store.WorkspaceRuntimeProtection(request.Context(), id)
	if err != nil {
		writeError(writer, http.StatusInternalServerError, "workspace_protection_failed")
		return
	}
	if builtIn {
		writeJSON(writer, http.StatusForbidden, map[string]any{"ok": false, "error": "system_workspace_read_only", "message": store.ErrBuiltInWorkspace.Error()})
		return
	}
	var payload struct {
		Name             string `json:"name"`
		Locality         string `json:"locality"`
		Transport        string `json:"transport"`
		RootPath         string `json:"root_path"`
		SSHHost          string `json:"ssh_host"`
		SSHUser          string `json:"ssh_user"`
		SSHPort          int    `json:"ssh_port"`
		SSHAuth          string `json:"ssh_auth"`
		SSHPassword      string `json:"ssh_password"`
		ClearSSHPassword bool   `json:"clear_ssh_password"`
		Distro           string `json:"distro"`
		AgentAPIMode     string `json:"agent_api_mode"`
		AgentAPIURL      string `json:"agent_api_url"`
	}
	if err := decodeJSON(request, &payload); err != nil {
		writeError(writer, http.StatusBadRequest, "invalid_json")
		return
	}
	name := strings.TrimSpace(payload.Name)
	rootPath := strings.TrimSpace(payload.RootPath)
	if name == "" || rootPath == "" {
		writeError(writer, http.StatusBadRequest, "workspace_name_and_path_required")
		return
	}
	if payload.Transport == "" {
		payload.Transport = "native"
	}
	if payload.Locality == "" {
		payload.Locality = "local"
	}
	if payload.SSHPort == 0 {
		payload.SSHPort = 22
	}
	existing.Name = name
	existing.Locality = payload.Locality
	existing.Transport = payload.Transport
	existing.RootPath = rootPath
	existing.SSHHost = strings.TrimSpace(payload.SSHHost)
	existing.SSHUser = strings.TrimSpace(payload.SSHUser)
	existing.SSHPort = payload.SSHPort
	existing.Distro = strings.TrimSpace(payload.Distro)
	// The normal Workspace dialog no longer carries these fields, so an update
	// that omits them must not erase a hidden override a migration or an older
	// client left in place. A caller that sends a value still goes through the
	// same boundary check as creation.
	if strings.TrimSpace(payload.AgentAPIMode) != "" || strings.TrimSpace(payload.AgentAPIURL) != "" {
		existing.AgentAPIMode, existing.AgentAPIURL, err = s.app.ValidateWorkspaceAgentAPI(request.Context(), payload.AgentAPIMode, payload.AgentAPIURL)
		if err != nil {
			writeJSON(writer, http.StatusBadRequest, map[string]any{"ok": false, "error": "workspace_agent_api_invalid", "message": err.Error()})
			return
		}
	}
	oldCredentialRef := existing.SSHCredentialRef
	oldPassword, hadOldPassword := "", false
	if oldCredentialRef != "" && s.secrets != nil {
		oldPassword, hadOldPassword = s.secrets.Get(oldCredentialRef)
	}
	wroteCredential := false
	if existing.Transport == "ssh" {
		existing.SSHAuth = normalizeWorkspaceSSHAuth(payload.SSHAuth)
		if payload.ClearSSHPassword {
			existing.SSHCredentialRef = ""
			existing.SSHPasswordConfigured = false
		} else if payload.SSHPassword != "" {
			if s.secrets == nil {
				writeError(writer, http.StatusInternalServerError, "secret_store_unavailable")
				return
			}
			existing.SSHCredentialRef = workspaceSSHCredentialRef(existing.ID)
			existing.SSHPasswordConfigured = true
		}
		if err := validateWorkspaceSSH(existing); err != nil {
			writeJSON(writer, http.StatusBadRequest, map[string]any{
				"ok": false, "error": "workspace_ssh_invalid", "message": err.Error(),
			})
			return
		}
		if payload.SSHPassword != "" && !payload.ClearSSHPassword {
			if err := s.secrets.PutMany(map[string]string{existing.SSHCredentialRef: payload.SSHPassword}); err != nil {
				writeError(writer, http.StatusInternalServerError, "store_secrets_failed")
				return
			}
			wroteCredential = true
		}
	} else {
		existing.SSHAuth = ""
		existing.SSHCredentialRef = ""
		existing.SSHPasswordConfigured = false
	}
	existing.UpdatedAt = time.Now().UTC()
	if err := s.store.UpdateWorkspaceConfig(request.Context(), existing); err != nil {
		if wroteCredential && s.secrets != nil {
			if oldCredentialRef == existing.SSHCredentialRef && hadOldPassword {
				_ = s.secrets.PutMany(map[string]string{oldCredentialRef: oldPassword})
			} else {
				_ = s.secrets.DeleteMany([]string{existing.SSHCredentialRef})
			}
		}
		if errors.Is(err, store.ErrWorkspaceHasActiveTurn) {
			writeJSON(writer, http.StatusConflict, map[string]any{
				"ok": false, "error": "active_turn_exists", "message": "Workspace 中有执行中的 Turn，请等本轮结束后再修改连接或路径",
			})
			return
		}
		writeError(writer, http.StatusInternalServerError, "update_workspace_failed")
		return
	}
	if oldCredentialRef != "" && oldCredentialRef != existing.SSHCredentialRef && s.secrets != nil {
		_ = s.secrets.DeleteMany([]string{oldCredentialRef})
	}
	s.audit(request, "workspace.update", "workspace", id, map[string]any{"transport": existing.Transport})
	writeJSON(writer, http.StatusOK, map[string]any{"ok": true, "workspace": existing})
}

func (s *Server) detectWorkspaceHandler(writer http.ResponseWriter, request *http.Request) {
	if s.rejectRetiredChannelWorkspaceWrite(writer, request, request.PathValue("id")) {
		return
	}
	if s.detectWorkspace == nil {
		writeError(writer, http.StatusNotImplemented, "workspace_detection_unavailable")
		return
	}
	item, err := s.store.Workspace(request.Context(), request.PathValue("id"))
	if err != nil {
		writeError(writer, http.StatusNotFound, "workspace_not_found")
		return
	}
	if item.ReadOnly {
		writeJSON(writer, http.StatusForbidden, map[string]any{"ok": false, "error": "workspace_read_only", "message": "该 Workspace 属于其他设备，不能在本机检测"})
		return
	}
	if item.SSHCredentialRef != "" && s.secrets != nil {
		item.SSHPassword, _ = s.secrets.Get(item.SSHCredentialRef)
	}
	detected, err := s.detectWorkspace(request.Context(), item)
	if err != nil {
		if detected.ID == "" {
			detected = item
			detected.Platform = ""
			detected.Health = "error"
			detected.Capabilities = map[string]any{"workspace": map[string]any{"status": "unavailable", "error": err.Error()}}
			detected.Repository = map[string]any{}
			detected.LastDetectedAt, detected.UpdatedAt = time.Now().UTC(), time.Now().UTC()
		}
		detected.AgentAPIResolvedURL = ""
		detected.AgentAPIStatus = "unknown"
		detected.AgentAPIError = ""
		detected.AgentAPILastCheckedAt = time.Time{}
		if storeErr := s.store.UpdateWorkspaceDetection(request.Context(), detected); storeErr != nil {
			writeError(writer, http.StatusInternalServerError, "workspace_detection_store_failed")
			return
		}
		code := workspacepkg.DetectionErrorCode(err)
		status := http.StatusBadGateway
		if item.Transport == "ssh" && workspacepkg.IsUnknownSSHHostKey(err) {
			code = "ssh_host_key_unknown"
			status = http.StatusConflict
		}
		writeJSON(writer, status, map[string]any{"ok": false, "error": code, "message": err.Error(), "workspace": detected})
		return
	}
	if err := s.store.UpdateWorkspaceDetection(request.Context(), detected); err != nil {
		writeError(writer, http.StatusInternalServerError, "workspace_detection_store_failed")
		return
	}
	if s.app != nil {
		detected = s.app.DetectWorkspaceAgentAPI(request.Context(), detected)
		if err := s.store.UpdateWorkspaceDetection(request.Context(), detected); err != nil {
			writeError(writer, http.StatusInternalServerError, "workspace_agent_api_detection_store_failed")
			return
		}
	}
	writeJSON(writer, http.StatusOK, map[string]any{"ok": true, "workspace": detected})
}

func (s *Server) workspaceSSHTarget(writer http.ResponseWriter, request *http.Request) (domain.Workspace, string, bool) {
	if s.rejectRetiredChannelWorkspaceWrite(writer, request, request.PathValue("id")) {
		return domain.Workspace{}, "", false
	}
	item, err := s.store.Workspace(request.Context(), request.PathValue("id"))
	if err != nil {
		writeError(writer, http.StatusNotFound, "workspace_not_found")
		return domain.Workspace{}, "", false
	}
	if item.ReadOnly {
		writeJSON(writer, http.StatusForbidden, map[string]any{"ok": false, "error": "workspace_read_only", "message": "只读 Workspace 不能在本机修改 SSH 主机信任"})
		return domain.Workspace{}, "", false
	}
	if item.Transport != "ssh" || strings.TrimSpace(item.SSHHost) == "" {
		writeJSON(writer, http.StatusBadRequest, map[string]any{"ok": false, "error": "ssh_host_key_unavailable", "message": "当前 Workspace 不是 SSH 连接"})
		return domain.Workspace{}, "", false
	}
	port := item.SSHPort
	if port == 0 {
		port = 22
	}
	return item, net.JoinHostPort(item.SSHHost, strconv.Itoa(port)), true
}

func (s *Server) workspaceSSHHostKey(writer http.ResponseWriter, request *http.Request) {
	_, endpoint, ok := s.workspaceSSHTarget(writer, request)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(request.Context(), 10*time.Second)
	defer cancel()
	info, err := s.probeSSHHostKey(ctx, endpoint)
	if err != nil {
		writeJSON(writer, http.StatusBadGateway, map[string]any{"ok": false, "error": "ssh_host_key_probe_failed", "message": err.Error()})
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"ok": true, "host_key": info})
}

func (s *Server) trustWorkspaceSSHHostKey(writer http.ResponseWriter, request *http.Request) {
	item, endpoint, ok := s.workspaceSSHTarget(writer, request)
	if !ok {
		return
	}
	var payload struct {
		Fingerprint string `json:"fingerprint"`
	}
	if err := decodeJSON(request, &payload); err != nil || strings.TrimSpace(payload.Fingerprint) == "" {
		writeError(writer, http.StatusBadRequest, "invalid_json")
		return
	}
	ctx, cancel := context.WithTimeout(request.Context(), 10*time.Second)
	defer cancel()
	info, err := s.trustSSHHostKey(ctx, endpoint, strings.TrimSpace(payload.Fingerprint))
	if err != nil {
		writeJSON(writer, http.StatusConflict, map[string]any{"ok": false, "error": "ssh_host_key_trust_failed", "message": err.Error()})
		return
	}
	s.audit(request, "workspace.ssh_host_key_trust", "workspace", item.ID, map[string]any{"endpoint": info.Endpoint, "algorithm": info.Algorithm, "fingerprint": info.Fingerprint})
	writeJSON(writer, http.StatusOK, map[string]any{"ok": true, "host_key": info})
}

func workspaceSSHCredentialRef(workspaceID string) string {
	return "workspace/" + workspaceID + "/ssh/credential"
}

func normalizeWorkspaceSSHAuth(value string) string {
	switch strings.TrimSpace(value) {
	case "password":
		return "password"
	case "key":
		return "key"
	default:
		return "auto"
	}
}

func validateWorkspaceSSH(item domain.Workspace) error {
	if item.SSHHost == "" {
		return fmt.Errorf("SSH Host 不能为空")
	}
	if item.SSHUser == "" {
		return fmt.Errorf("SSH User 不能为空")
	}
	if item.SSHPort < 1 || item.SSHPort > 65535 {
		return fmt.Errorf("SSH Port 必须在 1 到 65535 之间")
	}
	if item.SSHAuth == "password" && !item.SSHPasswordConfigured {
		return fmt.Errorf("密码认证需要配置 SSH 密码")
	}
	return nil
}

func (s *Server) listModels(writer http.ResponseWriter, request *http.Request) {
	items, err := s.store.ListModels(request.Context())
	if err != nil {
		writeError(writer, http.StatusInternalServerError, "list_models_failed")
		return
	}
	visible := make([]domain.Model, 0, len(items))
	for _, item := range items {
		if item.Source != domain.ModelSourceOfficial && item.Source != domain.ModelSourceClaudeNative && item.Source != domain.ModelSourceAgyNative {
			visible = append(visible, item)
		}
	}
	writeJSON(writer, http.StatusOK, map[string]any{"ok": true, "models": visible})
}

func (s *Server) createModel(writer http.ResponseWriter, request *http.Request) {
	var payload struct {
		DisplayName       string `json:"display_name"`
		ProviderID        string `json:"provider_id"`
		Backend           string `json:"backend"`
		WireModel         string `json:"wire_model"`
		WireAPI           string `json:"wire_api"`
		ContextWindow     int64  `json:"context_window"`
		MaxOutputTokens   int64  `json:"max_output_tokens"`
		AutoCompactWindow int64  `json:"auto_compact_window"`
		DefaultEffort     string `json:"default_reasoning_effort"`
		DefaultEnvGroupID string `json:"default_env_group_id"`
	}
	if err := decodeJSON(request, &payload); err != nil {
		writeError(writer, http.StatusBadRequest, "invalid_json")
		return
	}
	payload.DisplayName = strings.TrimSpace(payload.DisplayName)
	payload.ProviderID = strings.TrimSpace(payload.ProviderID)
	payload.Backend = strings.TrimSpace(payload.Backend)
	payload.WireModel = strings.TrimSpace(payload.WireModel)
	if payload.DisplayName == "" || payload.ProviderID == "" || payload.Backend == "" || payload.WireModel == "" {
		writeError(writer, http.StatusBadRequest, "model_fields_required")
		return
	}
	now := time.Now().UTC()
	maxOutputTokens := domain.DefaultMaxOutputTokens(payload.ContextWindow, payload.MaxOutputTokens)
	autoCompactWindow := payload.AutoCompactWindow
	if autoCompactWindow <= 0 {
		autoCompactWindow = domain.DefaultAutoCompactWindow(payload.ContextWindow, maxOutputTokens)
	}
	item := domain.Model{
		ID: domain.NewID("model"), DisplayName: payload.DisplayName, ProviderID: payload.ProviderID,
		Backend: payload.Backend, WireModel: payload.WireModel, WireAPI: strings.TrimSpace(payload.WireAPI),
		ContextWindow: payload.ContextWindow, MaxOutputTokens: maxOutputTokens,
		AutoCompactWindow: autoCompactWindow,
		DefaultEffort:     strings.TrimSpace(payload.DefaultEffort), DefaultEnvGroupID: strings.TrimSpace(payload.DefaultEnvGroupID),
		Capabilities: map[string]any{}, CreatedAt: now, UpdatedAt: now,
	}
	if item.DefaultEnvGroupID != "" {
		group, err := s.store.EnvGroup(request.Context(), item.DefaultEnvGroupID)
		if err != nil {
			writeJSON(writer, http.StatusBadRequest, map[string]any{"ok": false, "error": "env_group_not_found"})
			return
		}
		if group.Backend != "" && group.Backend != item.Backend {
			writeJSON(writer, http.StatusBadRequest, map[string]any{"ok": false, "error": "env_group_backend_mismatch"})
			return
		}
	}
	if err := s.store.UpsertModel(request.Context(), item); err != nil {
		writeError(writer, http.StatusInternalServerError, "create_model_failed")
		return
	}
	s.audit(request, "model.create", "model", item.ID, map[string]any{"backend": item.Backend, "provider_id": item.ProviderID})
	writeJSON(writer, http.StatusCreated, map[string]any{"ok": true, "model": item})
}

func (s *Server) listEnvGroups(writer http.ResponseWriter, request *http.Request) {
	items, err := s.store.ListEnvGroups(request.Context())
	if err != nil {
		writeError(writer, http.StatusInternalServerError, "list_env_groups_failed")
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"ok": true, "env_groups": items})
}

func (s *Server) createEnvGroup(writer http.ResponseWriter, request *http.Request) {
	var payload struct {
		Name        string            `json:"name"`
		ProviderID  string            `json:"provider_id"`
		Backend     string            `json:"backend"`
		Environment map[string]string `json:"environment"`
	}
	if err := decodeJSON(request, &payload); err != nil {
		writeError(writer, http.StatusBadRequest, "invalid_json")
		return
	}
	payload.Name = strings.TrimSpace(payload.Name)
	payload.ProviderID = strings.TrimSpace(payload.ProviderID)
	payload.Backend = strings.TrimSpace(payload.Backend)
	if payload.Name == "" || payload.ProviderID == "" || payload.Backend == "" {
		writeError(writer, http.StatusBadRequest, "env_group_fields_required")
		return
	}
	now := time.Now().UTC()
	item := domain.EnvGroup{
		ID: domain.NewID("env"), Name: payload.Name, ProviderID: payload.ProviderID, Backend: payload.Backend,
		Revision: 1, Environment: payload.Environment, SecretRefs: map[string]string{}, CreatedAt: now, UpdatedAt: now,
	}
	if err := s.store.UpsertEnvGroup(request.Context(), item); err != nil {
		writeError(writer, http.StatusInternalServerError, "create_env_group_failed")
		return
	}
	s.audit(request, "env_group.create", "env_group", item.ID, map[string]any{"backend": item.Backend})
	writeJSON(writer, http.StatusCreated, map[string]any{"ok": true, "env_group": item})
}

func (s *Server) audit(request *http.Request, action, resourceType, resourceID string, data map[string]any) {
	actor := ""
	if session, ok := sessionFromContext(request.Context()); ok {
		actor = session.OwnerID
	} else if claims, ok := agentClaimsFromContext(request.Context()); ok {
		actor = "agent:" + claims.AgentID
	}
	_ = s.store.AppendAudit(request.Context(), actor, action, resourceType, resourceID, data, time.Now().UTC().Format(time.RFC3339Nano))
}

func queryInt(request *http.Request, key string, fallback int64) int64 {
	value, err := strconv.ParseInt(request.URL.Query().Get(key), 10, 64)
	if err != nil {
		return fallback
	}
	return value
}
