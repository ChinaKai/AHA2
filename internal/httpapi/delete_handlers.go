package httpapi

import (
	"context"
	"database/sql"
	"errors"
	"net/http"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
	syncer "github.com/ChinaKai/AHA2/internal/sync"
)

func (s *Server) deleteTask(writer http.ResponseWriter, request *http.Request) {
	id := request.PathValue("id")
	if s.store.IsManagedChannelTask(request.Context(), id) {
		writeJSON(writer, http.StatusConflict, map[string]any{"ok": false, "error": "managed_channel_resource", "message": "渠道宿主 Task 只能在渠道管理流程中删除"})
		return
	}
	task, err := s.store.Task(request.Context(), id)
	if err != nil {
		writeError(writer, http.StatusNotFound, "task_not_found")
		return
	}
	if err := s.store.DeleteTaskWithSyncTombstone(request.Context(), id); err != nil {
		if errors.Is(err, store.ErrActiveTurn) {
			writeJSON(writer, http.StatusConflict, map[string]any{
				"ok": false, "error": "active_turn_exists", "message": "任务有执行中的 Turn，请先中断或等待完成后再删除",
			})
			return
		}
		writeError(writer, http.StatusInternalServerError, "delete_task_failed")
		return
	}
	s.cleanupTaskScratch(request.Context(), task)
	if task.RuntimeConfigSnapshotID != "" {
		_ = s.store.DeleteRuntimeSnapshot(request.Context(), task.RuntimeConfigSnapshotID)
	}
	s.audit(request, "task.delete", "task", id, nil)
	writeJSON(writer, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) retireRemoteTaskMirror(writer http.ResponseWriter, request *http.Request) {
	id := request.PathValue("id")
	mirror, err := s.store.RetireRemoteTaskMirror(request.Context(), id)
	if err != nil {
		writeError(writer, http.StatusNotFound, "remote_task_not_found")
		return
	}
	if s.secrets != nil {
		refs := make([]string, 0, len(mirror.Hardware))
		for _, group := range mirror.Hardware {
			if group.PasswordConfigured {
				refs = append(refs, syncer.MirrorHardwareSecretRef(mirror.Task.OwnerDeviceID, mirror.SourceTaskID, group.ID))
			}
		}
		if len(refs) > 0 {
			_ = s.secrets.DeleteMany(refs)
		}
	}
	s.audit(request, "task.remote_mirror.retire", "task", id, map[string]any{
		"source_task_id": mirror.SourceTaskID, "owner_device_id": mirror.Task.OwnerDeviceID,
	})
	writeJSON(writer, http.StatusOK, map[string]any{
		"ok": true, "source_task_id": mirror.SourceTaskID, "owner_device_id": mirror.Task.OwnerDeviceID,
	})
}

func (s *Server) retireRemoteWorkspaceMirror(writer http.ResponseWriter, request *http.Request) {
	id := request.PathValue("id")
	workspace, synchronized, err := s.store.RetireRemoteWorkspaceMirror(request.Context(), id)
	if err != nil {
		switch {
		case errors.Is(err, sql.ErrNoRows):
			writeError(writer, http.StatusNotFound, "remote_workspace_not_found")
		case errors.Is(err, store.ErrWorkspaceMirrorHasTasks):
			writeJSON(writer, http.StatusConflict, map[string]any{"ok": false, "error": "workspace_mirror_has_tasks", "message": "该 Workspace 仍有只读任务，请先移除对应的孤立任务"})
		case errors.Is(err, store.ErrReadOnlySyncMirror):
			writeJSON(writer, http.StatusConflict, map[string]any{"ok": false, "error": "workspace_not_remote", "message": "只能移除其他设备的只读 Workspace 镜像"})
		default:
			writeError(writer, http.StatusInternalServerError, "retire_remote_workspace_failed")
		}
		return
	}
	if s.secrets != nil {
		_ = s.secrets.DeleteMany([]string{syncer.MirrorWorkspaceSecretRef(workspace.ID)})
	}
	s.audit(request, "workspace.remote_mirror.retire", "workspace", id, map[string]any{
		"owner_device_id": workspace.OwnerDeviceID, "synchronized": synchronized,
	})
	writeJSON(writer, http.StatusOK, map[string]any{
		"ok": true, "owner_device_id": workspace.OwnerDeviceID, "synchronized": synchronized,
	})
}

func (s *Server) deleteWorkspace(writer http.ResponseWriter, request *http.Request) {
	id := request.PathValue("id")
	if s.rejectRetiredChannelWorkspaceWrite(writer, request, id) {
		return
	}
	item, err := s.store.Workspace(request.Context(), id)
	if err != nil {
		writeError(writer, http.StatusNotFound, "workspace_not_found")
		return
	}
	if item.ReadOnly {
		writeJSON(writer, http.StatusForbidden, map[string]any{"ok": false, "error": "workspace_read_only", "message": "该 Workspace 属于其他设备，不能在本机删除"})
		return
	}
	// Snapshot the Tasks before the transaction so scratch
	// directories can be cleaned after their rows are gone. The store deletes the
	// Tasks, their sync tombstones and the Workspace in one transaction, so a
	// refusal leaves both sides intact.
	tasks, _ := s.store.ListTasks(request.Context(), "")
	if err := s.store.DeleteWorkspaceWithSyncTombstone(request.Context(), id); err != nil {
		switch {
		case errors.Is(err, store.ErrBuiltInWorkspace):
			code := "system_workspace_read_only"
			if s.store.IsManagedChannelWorkspace(request.Context(), id) {
				code = "managed_channel_resource"
			}
			writeJSON(writer, http.StatusConflict, map[string]any{"ok": false, "error": code, "message": err.Error()})
		case errors.Is(err, store.ErrActiveRuntimeWorkspace):
			writeJSON(writer, http.StatusConflict, map[string]any{"ok": false, "error": "active_runtime_workspace", "message": err.Error()})
		case errors.Is(err, store.ErrWorkspaceHasActiveTurn):
			writeJSON(writer, http.StatusConflict, map[string]any{
				"ok": false, "error": "active_turn_exists", "message": "Workspace 下有执行中的任务，请先中断或等待完成后再删除",
			})
		case errors.Is(err, store.ErrWorkspaceInUse):
			writeJSON(writer, http.StatusConflict, map[string]any{"ok": false, "error": "workspace_in_use", "message": "Workspace 仍被其他 Workspace 的任务或运行记录引用"})
		default:
			writeError(writer, http.StatusInternalServerError, "delete_workspace_failed")
		}
		return
	}
	for _, task := range tasks {
		if task.WorkspaceID != id {
			continue
		}
		s.cleanupTaskScratchIn(request.Context(), item, task)
	}
	s.cleanupWorkspaceSecret(item)
	s.audit(request, "workspace.delete", "workspace", id, nil)
	writeJSON(writer, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) deleteProject(writer http.ResponseWriter, request *http.Request) {
	id := request.PathValue("id")
	if s.store.IsManagedChannelProject(request.Context(), id) {
		writeJSON(writer, http.StatusConflict, map[string]any{"ok": false, "error": "managed_channel_resource", "message": "渠道宿主 Project 只能在渠道管理流程中删除"})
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
	tasks, err := s.store.ListTasks(request.Context(), id)
	if err != nil {
		writeError(writer, http.StatusInternalServerError, "delete_project_failed")
		return
	}
	workspaces, err := s.store.ListWorkspaces(request.Context(), "")
	if err != nil {
		writeError(writer, http.StatusInternalServerError, "delete_project_failed")
		return
	}
	// Use the same atomic graph deletion as the pet approval flow. Keep the
	// original workspace details for post-commit scratch and secret cleanup.
	if err := s.store.DeleteProjectWithSyncTombstone(request.Context(), id); err != nil {
		switch {
		case errors.Is(err, store.ErrProjectHasActiveTurn):
			writeJSON(writer, http.StatusConflict, map[string]any{"ok": false, "error": "active_turn_exists", "message": "项目下有执行中的任务，请先中断或等待完成后再删除"})
		case errors.Is(err, store.ErrWorkspaceInUse), errors.Is(err, store.ErrActiveRuntimeWorkspace), errors.Is(err, store.ErrBuiltInWorkspace):
			writeJSON(writer, http.StatusConflict, map[string]any{"ok": false, "error": "workspace_in_use", "message": "项目的 Workspace 仍被其他任务或运行记录引用"})
		default:
			writeError(writer, http.StatusInternalServerError, "delete_project_failed")
		}
		return
	}
	if s.app != nil {
		s.app.CleanupDeletedTaskScratch(request.Context(), workspaces, tasks)
	}
	for _, workspace := range workspaces {
		if workspace.ProjectID == id {
			s.cleanupWorkspaceSecret(workspace)
		}
	}
	s.audit(request, "project.delete", "project", id, nil)
	writeJSON(writer, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) cleanupWorkspaceSecret(workspace domain.Workspace) {
	if s.secrets != nil && workspace.SSHCredentialRef != "" {
		_ = s.secrets.DeleteMany([]string{workspace.SSHCredentialRef})
	}
}

func (s *Server) cleanupTaskScratch(ctx context.Context, task domain.Task) {
	if s.app == nil {
		return
	}
	if err := s.app.CleanupTaskScratch(ctx, task); err != nil && s.logger != nil {
		s.logger.Warn("cleanup task scratch failed", "task", task.ID, "error", err)
	}
}

func (s *Server) cleanupTaskScratchIn(ctx context.Context, workspace domain.Workspace, task domain.Task) {
	if s.app == nil {
		return
	}
	if err := s.app.CleanupTaskScratchIn(ctx, workspace, task); err != nil && s.logger != nil {
		s.logger.Warn("cleanup task scratch failed", "task", task.ID, "error", err)
	}
}

func (s *Server) releaseTaskResources(ctx context.Context, taskID string, deletedGrants []domain.BrowserTaskGrant) {
	s.desktop.Revoke(taskID)
	if s.hardware != nil {
		s.hardware.DisconnectTask(taskID)
	}
	if s.browser != nil {
		if err := s.browser.RevokeTaskGrants(ctx, taskID, deletedGrants); err != nil {
			s.logger.Warn("release task browser grants failed", "task", taskID, "error", err)
		}
	}
}

func (s *Server) taskHasActiveTurn(ctx context.Context, taskID string) (bool, error) {
	_, err := s.store.ActiveTurn(ctx, taskID)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return false, err
}

func (s *Server) previewTaskDeletion(w http.ResponseWriter, r *http.Request) {
	var scope store.TaskDeleteScope
	if err := decodeJSON(r, &scope); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_task_delete_scope")
		return
	}
	items, err := s.store.PreviewTaskDeletion(r.Context(), scope)
	if err != nil {
		if errors.Is(err, store.ErrTaskDeleteSelection) {
			writeError(w, http.StatusBadRequest, "invalid_task_delete_scope")
			return
		}
		s.logTaskDeleteError("preview", scope.ProjectID, err)
		writeError(w, http.StatusInternalServerError, "task_delete_preview_failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "tasks": items, "limit": store.MaxTaskDeleteBatch})
}

// deleteTasks only accepts the batch. The deletion itself runs in the service,
// so closing or reloading the page does not cancel it.
func (s *Server) deleteTasks(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Scope   store.TaskDeleteScope    `json:"scope"`
		Targets []store.TaskDeleteTarget `json:"targets"`
	}
	if err := decodeJSON(r, &input); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_task_delete_selection")
		return
	}
	if input.Scope.ProjectID == "" {
		writeError(w, http.StatusBadRequest, "invalid_task_delete_scope")
		return
	}
	session, _ := sessionFromContext(r.Context())
	job, err := s.app.StartTaskDeleteJob(r.Context(), session.OwnerID, input.Scope, input.Targets)
	if err != nil {
		switch {
		case errors.Is(err, store.ErrTaskDeleteSelection):
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid_task_delete_selection", "message": "请选择同一项目内的任务，不能重复或超过批量上限。"})
		case errors.Is(err, store.ErrTaskDeleteConflict):
			writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "error": "task_delete_conflict", "message": "任务已变化、超出范围或受保护，本次未删除任何任务。请重新选择。"})
		case errors.Is(err, store.ErrTaskDeleteJobRunning):
			writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "error": "task_delete_job_running", "message": "已有一批任务正在删除，请等它结束后再试。"})
		default:
			s.logTaskDeleteError("start", input.Scope.ProjectID, err)
			writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "delete_tasks_failed", "message": "批量删除没有启动，请刷新任务列表后重试。"})
		}
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"ok": true, "job": job})
}

// taskDeleteJob reports the running or not yet dismissed job; job is null when
// there is none.
func (s *Server) taskDeleteJob(w http.ResponseWriter, r *http.Request) {
	session, _ := sessionFromContext(r.Context())
	job, err := s.app.TaskDeleteJob(r.Context(), session.OwnerID)
	if errors.Is(err, sql.ErrNoRows) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "job": nil})
		return
	}
	if err != nil {
		s.logTaskDeleteError("status", "", err)
		writeError(w, http.StatusInternalServerError, "task_delete_job_failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "job": job})
}

func (s *Server) dismissTaskDeleteJob(w http.ResponseWriter, r *http.Request) {
	session, _ := sessionFromContext(r.Context())
	err := s.app.DismissTaskDeleteJob(r.Context(), session.OwnerID, r.PathValue("job"))
	if errors.Is(err, store.ErrTaskDeleteJobRunning) {
		writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "error": "task_delete_job_running", "message": "删除仍在进行中，结束后才能关闭提示。"})
		return
	}
	if err != nil {
		s.logTaskDeleteError("dismiss", "", err)
		writeError(w, http.StatusInternalServerError, "task_delete_job_failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// The response carries only a generic code, so the cause goes to the log.
func (s *Server) logTaskDeleteError(step, projectID string, err error) {
	s.logger.Error("batch task delete failed", "step", step, "project", projectID, "error", err)
}
