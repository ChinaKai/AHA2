package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/proxyconfig"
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
		for _, reason := range []error{app.ErrOnboardingWorkspace, app.ErrOnboardingModel, app.ErrOnboardingCLI, app.ErrOnboardingPermissions, app.ErrOnboardingAgyGit} {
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
// onboardingPet is the pet part of the guide without its CLI probes; the pet
// settings page polls it while the first self-introduction is written.
func (s *Server) onboardingPet(writer http.ResponseWriter, request *http.Request) {
	writeJSON(writer, http.StatusOK, map[string]any{"ok": true, "pet": s.app.OnboardingPetStatus(request.Context())})
}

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

// updateOnboardingProxy is the guide's inline proxy switch. The guide only
// ever sees a credential-free summary, so the merge happens here: the stored
// HTTP and HTTPS proxies (and any credentials in them) stay exactly as they
// are unless the owner typed a new address (url set) or cleared it (url "").
func (s *Server) updateOnboardingProxy(writer http.ResponseWriter, request *http.Request) {
	var payload struct {
		Enabled bool    `json:"enabled"`
		URL     *string `json:"url"`
	}
	if err := decodeJSON(request, &payload); err != nil {
		writeError(writer, http.StatusBadRequest, "invalid_json")
		return
	}
	current, err := s.store.ProxySettings(request.Context())
	if err != nil {
		writeError(writer, http.StatusInternalServerError, "proxy_settings_failed")
		return
	}
	next := current
	switch {
	case !payload.Enabled:
		next.Mode = "off"
	case current.Mode != "managed_hysteria2":
		next.Mode = "external"
	}
	if payload.URL != nil {
		address := strings.TrimSpace(*payload.URL)
		next.HTTPProxy, next.HTTPSProxy = address, address
	}
	if next.Mode == "external" && strings.TrimSpace(next.HTTPProxy) == "" && strings.TrimSpace(next.HTTPSProxy) == "" {
		writeJSON(writer, http.StatusBadRequest, map[string]any{"ok": false, "error": "proxy_address_required"})
		return
	}
	saved, ok := s.saveProxySettings(writer, request, next)
	if !ok {
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"ok": true, "proxy": app.SummarizeOnboardingProxy(saved)})
}

// onboardingNetworkTargets are overseas model APIs; reaching any of them means
// the official backends can work without further proxy setup.
var onboardingNetworkTargets = []string{"https://api.openai.com/", "https://api.anthropic.com/"}

// onboardingNetworkCheck probes the targets in parallel through the proxy in
// effect, with a HEAD request (no body) and a 3 second budget. Any HTTP
// answer counts as reachable. Nothing about the proxy is echoed back.
func (s *Server) onboardingNetworkCheck(writer http.ResponseWriter, request *http.Request) {
	settings, err := s.store.ProxySettings(request.Context())
	if err != nil {
		writeError(writer, http.StatusInternalServerError, "proxy_settings_failed")
		return
	}
	ctx, cancel := context.WithTimeout(request.Context(), 3*time.Second)
	defer cancel()
	var client *http.Client
	if s.outboundProxy != nil {
		client, err = s.outboundProxy.ClientFor(ctx, nil, settings)
	} else {
		client, err = proxyconfig.Client(nil, settings)
	}
	proxyEnabled := !proxyconfig.Off(settings)
	if err != nil {
		writeJSON(writer, http.StatusOK, map[string]any{"ok": true, "reachable": false, "proxy_enabled": proxyEnabled, "error": "proxy_invalid"})
		return
	}
	client.Timeout = 3 * time.Second
	probe := s.onboardingNetworkProbe
	if probe == nil {
		probe = headProbe
	}
	type result struct {
		Host      string `json:"host"`
		Reachable bool   `json:"reachable"`
		ElapsedMS int64  `json:"elapsed_ms"`
	}
	results := make([]result, len(onboardingNetworkTargets))
	var wait sync.WaitGroup
	for index, target := range onboardingNetworkTargets {
		wait.Add(1)
		go func(index int, target string) {
			defer wait.Done()
			started := time.Now()
			err := probe(ctx, client, target)
			host := target
			if parsed, parseErr := url.Parse(target); parseErr == nil {
				host = parsed.Host
			}
			results[index] = result{Host: host, Reachable: err == nil, ElapsedMS: time.Since(started).Milliseconds()}
		}(index, target)
	}
	wait.Wait()
	reachable := false
	for _, item := range results {
		reachable = reachable || item.Reachable
	}
	writeJSON(writer, http.StatusOK, map[string]any{"ok": true, "reachable": reachable, "proxy_enabled": proxyEnabled, "results": results})
}

func headProbe(ctx context.Context, client *http.Client, target string) error {
	probe, err := http.NewRequestWithContext(ctx, http.MethodHead, target, nil)
	if err != nil {
		return err
	}
	response, err := client.Do(probe)
	if err != nil {
		return err
	}
	return response.Body.Close()
}
