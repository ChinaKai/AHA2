package httpapi

import (
	"context"
	"errors"
	"net/http"
	"os"
	"runtime"
	"time"

	"github.com/ChinaKai/AHA2/internal/workspace"
)

func (s *Server) switchLocalClaudeAccount(w http.ResponseWriter, r *http.Request) {
	s.hostLogin(w, r, "claude", s.claudeAccounts.CheckHostLogin)
}

func (s *Server) switchLocalCodexAccount(w http.ResponseWriter, r *http.Request) {
	if s.codexAccounts == nil {
		writeError(w, http.StatusServiceUnavailable, "codex_account_runtime_unavailable")
		return
	}
	s.hostLogin(w, r, "codex", s.codexAccounts.CheckHostLogin)
}

// Keep the native login tied to the owner request. Browser abort, disconnect
// and deadline all reach the process tree; no detached sessions or URL relay.
func (s *Server) hostLogin(w http.ResponseWriter, r *http.Request, provider string, check func(context.Context, string, string, string, bool) error) {
	w.Header().Set("Cache-Control", "no-store")
	var input workspace.ProfileRequest
	host, err := os.Hostname()
	if decodeJSONLimit(r, &input, 4096) != nil || err != nil || host == "" || input.Host != host || input.Email == "" ||
		!validProfileRequest(input) {
		writeError(w, http.StatusBadRequest, "host_login_confirmation_invalid")
		return
	}
	if input.Action == "authorize" || input.Action == "enroll" {
		interactive := s.hostInteractive
		if interactive == nil {
			interactive = workspace.InteractiveHost
		}
		if !interactive() {
			writeError(w, http.StatusConflict, "host_login_no_desktop")
			return
		}
	}
	id := r.PathValue("id")
	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Minute)
	defer cancel()
	input.ID = id
	session, _ := sessionFromContext(r.Context())
	input.Session = session.ID
	var preview workspace.ProfilePreview
	legacy := runtime.GOOS != "windows" && s.openProfileSelection == nil
	switch {
	case input.Action == "verify" || (input.Action == "authorize" && legacy):
		err = check(ctx, id, input.Email, input.Scope, input.Confirmed)
	case legacy && input.Action == "preview":
		preview.Mode = "authorize"
	case input.Action == "authorize":
		err = workspace.ErrHostLoginTarget
	default:
		open := s.openProfileSelection
		if open == nil {
			open = workspace.OpenProfileSelection
		}
		var selection workspace.ProfileSelection
		selection, err = open(provider)
		if err == nil {
			defer selection.Close()
			if provider == "codex" {
				preview, err = s.codexAccounts.SwitchHostProfile(ctx, input, selection)
			} else {
				preview, err = s.claudeAccounts.SwitchHostProfile(ctx, input, selection)
			}
		}
	}
	if err == nil && input.Action == "preview" && ctx.Err() == nil {
		writeJSON(w, http.StatusOK, preview)
		return
	}
	code := ""
	switch {
	case errors.Is(err, workspace.ErrProfileRecovery):
		code = "host_login_recovery_unknown"
	case errors.Is(err, workspace.ErrProfileRestored):
		code = "host_login_restored"
	case errors.Is(err, workspace.ErrProfileUnsupported):
		code = "host_login_unsupported"
	case ctx.Err() != nil:
		code = "host_login_interrupted"
	case errors.Is(err, workspace.ErrHostLoginBusy):
		code = "host_login_busy"
	case errors.Is(err, workspace.ErrHostLoginUnavailable):
		code = "host_login_unavailable"
	case errors.Is(err, workspace.ErrHostLoginTarget):
		code = "host_login_target_changed"
	case errors.Is(err, workspace.ErrHostLoginMismatch):
		code = "host_login_mismatch"
	case errors.Is(err, workspace.ErrHostLoginUnknown):
		code = "host_login_unknown"
	case err != nil:
		code = "host_login_failed"
	}
	if input.Confirmed {
		s.audit(r.WithContext(context.WithoutCancel(r.Context())), provider+"_account.switch_local", provider+"_account", id, map[string]any{"verified": code == ""})
	}
	if code != "" {
		writeError(w, http.StatusConflict, code)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"verified": true, "account_id": id})
}

func validProfileRequest(r workspace.ProfileRequest) bool {
	switch r.Action {
	case "verify", "preview":
		return !r.Confirmed && r.Confirmation == ""
	case "authorize":
		return r.Confirmed && r.Confirmation == ""
	case "switch", "enroll":
		return r.Confirmed && r.Confirmation != ""
	}
	return false
}
