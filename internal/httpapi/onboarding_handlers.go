package httpapi

import (
	"errors"
	"net/http"
	"time"

	"github.com/ChinaKai/AHA2/internal/app"
)

// onboarding reads the guide state. ?refresh=1 (the guide's "Recheck") also
// re-detects the AHA host's own workspaces whose saved probe is stale, so a CLI
// installed or logged in while AHA runs is usable without a restart.
func (s *Server) onboarding(writer http.ResponseWriter, request *http.Request) {
	refresh := request.URL.Query().Get("refresh") == "1"
	view, err := s.app.Onboarding(request.Context(), refresh)
	if err != nil {
		writeError(writer, http.StatusInternalServerError, "onboarding_load_failed")
		return
	}
	writeJSON(writer, http.StatusOK, view)
}

func (s *Server) dismissOnboarding(writer http.ResponseWriter, request *http.Request) {
	if err := s.store.DismissOnboarding(request.Context(), time.Now().UTC()); err != nil {
		writeError(writer, http.StatusInternalServerError, "onboarding_dismiss_failed")
		return
	}
	writeJSON(writer, http.StatusOK, map[string]bool{"ok": true})
}

func writeOnboardingDirectoryError(writer http.ResponseWriter, err error) bool {
	if !errors.Is(err, app.ErrOnboardingDirectory) {
		return false
	}
	body := map[string]any{"ok": false, "error": app.ErrOnboardingDirectory.Error()}
	var detail *app.OnboardingDirectoryError
	if errors.As(err, &detail) {
		body["reason"] = detail.Reason
	}
	writeJSON(writer, http.StatusBadRequest, body)
	return true
}

func (s *Server) createOnboardingWorkspace(writer http.ResponseWriter, request *http.Request) {
	var payload struct {
		Name     string  `json:"name"`
		RootPath *string `json:"root_path"`
	}
	if err := decodeJSON(request, &payload); err != nil {
		writeError(writer, http.StatusBadRequest, "invalid_json")
		return
	}
	workspace, err := s.app.CreateOnboardingWorkspace(request.Context(), payload.Name, payload.RootPath)
	if err != nil {
		if !writeOnboardingDirectoryError(writer, err) {
			writeError(writer, http.StatusInternalServerError, "onboarding_workspace_create_failed")
		}
		return
	}
	project, _ := s.store.Project(request.Context(), workspace.ProjectID)
	s.audit(request, "workspace.onboarding", "workspace", workspace.ID, map[string]any{"project_id": workspace.ProjectID})
	writeJSON(writer, http.StatusOK, map[string]any{"workspace": workspace, "is_git": project.ProjectType == "git"})
}

func (s *Server) createOnboardingTask(writer http.ResponseWriter, request *http.Request) {
	var payload app.OnboardingTaskInput
	if err := decodeJSON(request, &payload); err != nil {
		writeError(writer, http.StatusBadRequest, "invalid_json")
		return
	}
	task, err := s.app.CreateOnboardingTask(request.Context(), payload)
	if err != nil {
		if writeOnboardingDirectoryError(writer, err) {
			return
		}
		for _, reason := range []error{app.ErrOnboardingWorkspace, app.ErrOnboardingModel, app.ErrOnboardingCLI, app.ErrOnboardingPermissions} {
			if errors.Is(err, reason) {
				writeError(writer, http.StatusConflict, reason.Error())
				return
			}
		}
		writeJSON(writer, http.StatusBadRequest, map[string]any{"ok": false, "error": "onboarding_task_create_failed", "message": err.Error()})
		return
	}
	s.audit(request, "task.onboarding", "task", task.ID, map[string]any{"project_id": task.ProjectID, "status": task.Status})
	writeJSON(writer, http.StatusOK, map[string]any{"task": task})
}

// activateOnboardingPet saves the pet model (keeping every other pet setting)
// and lets the existing pet start send its self-introduction.
func (s *Server) activateOnboardingPet(writer http.ResponseWriter, request *http.Request) {
	var payload app.OnboardingPetInput
	if err := decodeJSON(request, &payload); err != nil {
		writeError(writer, http.StatusBadRequest, "invalid_json")
		return
	}
	pet, err := s.app.ActivateOnboardingPet(request.Context(), payload)
	if err != nil {
		code := "onboarding_pet_unavailable"
		if errors.Is(err, app.ErrOnboardingModel) {
			code = app.ErrOnboardingModel.Error()
		}
		writeJSON(writer, http.StatusConflict, map[string]any{"ok": false, "error": code, "message": err.Error()})
		return
	}
	s.audit(request, "pet.onboarding", "assistant", "owner_pet", map[string]any{"model_source": payload.ModelSource, "activated": pet.Activated})
	writeJSON(writer, http.StatusOK, map[string]any{"ok": true, "pet": pet})
}
