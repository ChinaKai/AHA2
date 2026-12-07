package httpapi

import (
	"context"
	"errors"
	"net/http"

	"github.com/ChinaKai/AHA2/internal/selfupdate"
)

type systemUpdater interface {
	Snapshot(context.Context) (selfupdate.View, error)
	ReleaseChanges(context.Context) (selfupdate.Changes, error)
	Check(context.Context, bool) (selfupdate.View, error)
	Apply(context.Context, string, bool) (selfupdate.View, error)
}

func (s *Server) systemUpdate(writer http.ResponseWriter, request *http.Request) {
	if s.systemUpdater == nil {
		writeError(writer, http.StatusServiceUnavailable, "system_update_unavailable")
		return
	}
	view, err := s.systemUpdater.Snapshot(request.Context())
	if err != nil {
		s.logger.Error("read system update", "error", err)
		writeError(writer, http.StatusInternalServerError, "system_update_status_failed")
		return
	}
	writeJSON(writer, http.StatusOK, view)
}

func (s *Server) checkSystemUpdate(writer http.ResponseWriter, request *http.Request) {
	if s.systemUpdater == nil {
		writeError(writer, http.StatusServiceUnavailable, "system_update_unavailable")
		return
	}
	var input struct {
		Force bool `json:"force"`
	}
	if err := decodeJSONLimit(request, &input, 4096); err != nil {
		writeErrorDetail(writer, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	view, err := s.systemUpdater.Check(request.Context(), input.Force)
	if err != nil {
		writeErrorDetail(writer, http.StatusBadGateway, "system_update_check_failed", err.Error())
		return
	}
	writeJSON(writer, http.StatusOK, view)
}

func (s *Server) applySystemUpdate(writer http.ResponseWriter, request *http.Request) {
	if s.systemUpdater == nil {
		writeError(writer, http.StatusServiceUnavailable, "system_update_unavailable")
		return
	}
	var input struct {
		TargetVersion string `json:"target_version"`
		Confirm       bool   `json:"confirm_interrupt_active_tasks"`
	}
	if err := decodeJSONLimit(request, &input, 4096); err != nil {
		writeErrorDetail(writer, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	view, err := s.systemUpdater.Apply(request.Context(), input.TargetVersion, input.Confirm)
	var active *selfupdate.ActiveTasksError
	var unavailable *selfupdate.UnavailableError
	switch {
	case err == nil:
		writeJSON(writer, http.StatusAccepted, view)
	case errors.As(err, &active):
		writeJSON(writer, http.StatusConflict, map[string]any{
			"error": "system_update_active_tasks", "message": active.Error(), "active_task_count": active.Count,
		})
	case errors.Is(err, selfupdate.ErrBusy):
		writeErrorDetail(writer, http.StatusConflict, "system_update_busy", err.Error())
	case errors.Is(err, selfupdate.ErrTarget):
		writeErrorDetail(writer, http.StatusConflict, "system_update_target_changed", err.Error())
	case errors.As(err, &unavailable):
		writeErrorDetail(writer, http.StatusConflict, "system_update_not_supported", err.Error())
	default:
		s.logger.Error("start system update", "error", err)
		writeError(writer, http.StatusInternalServerError, "system_update_apply_failed")
	}
}

func (s *Server) systemUpdateChanges(writer http.ResponseWriter, request *http.Request) {
	if s.systemUpdater == nil {
		writeError(writer, http.StatusServiceUnavailable, "system_update_unavailable")
		return
	}
	changes, err := s.systemUpdater.ReleaseChanges(request.Context())
	if err != nil {
		writeErrorDetail(writer, http.StatusBadGateway, "system_update_changes_failed", err.Error())
		return
	}
	writeJSON(writer, http.StatusOK, changes)
}
