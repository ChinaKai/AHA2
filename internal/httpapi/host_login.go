package httpapi

import (
	"context"
	"errors"
	"net/http"
	"os"
	"os/user"
	"runtime"
	"strconv"
	"sync"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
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

// A confirmation is valid for one provider, one owner session, and one
// snapshot of the service identity and catalog row. Never bind it to A.
type hostSwitchTarget struct {
	session, host, user, platform string
	id, email, scope, ref         string
	created                       time.Time
}

type hostSwitchState struct {
	mu           sync.Mutex
	active       bool
	target       hostSwitchTarget
	confirmation string
	expires      time.Time
}

// An explicit preview supersedes earlier dialogs for this provider. Claim a
// confirmation before invoking the CLI, including on errors or cancellation.
func (s *hostSwitchState) claim(target hostSwitchTarget, preview bool, proof string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active {
		return "", workspace.ErrHostLoginBusy
	}
	if preview {
		s.confirmation = domain.NewID("switch")
		s.target = target
		s.expires = time.Now().Add(2 * time.Minute)
		return s.confirmation, nil
	}
	if proof == "" || proof != s.confirmation || target != s.target || !time.Now().Before(s.expires) {
		return "", workspace.ErrHostLoginTarget
	}
	s.confirmation, s.target, s.active = "", hostSwitchTarget{}, true
	return "", nil
}

func (s *hostSwitchState) finish() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.active = false
}

func serviceUser() string {
	if uid := os.Geteuid(); uid >= 0 {
		// A container may run under a numeric UID with no passwd entry.
		id := strconv.Itoa(uid)
		if u, err := user.LookupId(id); err == nil && u.Username != "" {
			return u.Username
		}
		return "UID " + id
	}
	if u, err := user.Current(); err == nil {
		return u.Username
	}
	return ""
}

func (s *Server) switchTarget(ctx context.Context, provider, id string) (hostSwitchTarget, bool) {
	session, ok := sessionFromContext(ctx)
	host, err := os.Hostname()
	target := hostSwitchTarget{session: session.ID, host: host, user: serviceUser(), platform: runtime.GOOS, id: id}
	if err != nil || !ok || session.ID == "" || target.user == "" || s.store == nil {
		return target, false
	}
	if provider == "codex" {
		a, err := s.store.CodexAccount(ctx, id)
		if err != nil || a.AccountID == "" {
			return target, false
		}
		target.email, target.scope, target.created, target.ref = a.Email, a.AccountID, a.CreatedAt, a.CredentialRef
	} else {
		a, err := s.store.ClaudeAccount(ctx, id)
		if err != nil || a.DeletionPending || a.Status == domain.ClaudeAccountDeleted || !a.CredentialConfigured {
			return target, false
		}
		target.email, target.scope, target.created, target.ref = a.Email, a.OrgName, a.CreatedAt, a.CredentialRef
	}
	return target, true
}

// Keep the native login tied to the owner request. Browser abort, disconnect
// and deadline all reach the process tree; no detached sessions or URL relay.
func (s *Server) hostLogin(w http.ResponseWriter, r *http.Request, provider string, check func(context.Context, string, string, string, bool) error) {
	w.Header().Set("Cache-Control", "no-store")
	var input struct {
		Host         string `json:"host"`
		Email        string `json:"email"`
		Scope        string `json:"scope"`
		Action       string `json:"action"`
		Confirmed    bool   `json:"confirmed"`
		Confirmation string `json:"confirmation"`
	}
	host, err := os.Hostname()
	if decodeJSONLimit(r, &input, 4096) != nil || err != nil || host == "" || input.Host != host || input.Email == "" ||
		(input.Action != "preview" && input.Action != "verify" && input.Action != "authorize") ||
		input.Confirmed != (input.Action == "authorize") || (!input.Confirmed && input.Confirmation != "") {
		writeError(w, http.StatusBadRequest, "host_login_confirmation_invalid")
		return
	}
	if input.Confirmed {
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
	var target hostSwitchTarget
	if input.Action != "verify" {
		var ok bool
		target, ok = s.switchTarget(r.Context(), provider, id)
		if !ok || target.host != input.Host || target.email != input.Email || target.scope != input.Scope {
			writeError(w, http.StatusConflict, "host_login_target_changed")
			return
		}
		state := &s.codexSwitch
		if provider == "claude" {
			state = &s.claudeSwitch
		}
		nonce, err := state.claim(target, input.Action == "preview", input.Confirmation)
		if errors.Is(err, workspace.ErrHostLoginBusy) {
			writeError(w, http.StatusConflict, "host_login_busy")
			return
		}
		if err != nil {
			writeError(w, http.StatusBadRequest, "host_login_confirmation_invalid")
			return
		}
		if input.Action == "preview" {
			writeJSON(w, http.StatusOK, map[string]any{
				"host": target.host, "service_user": target.user, "platform": target.platform,
				"account_id": id, "confirmation": nonce,
			})
			return
		}
		defer state.finish()
	}
	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Minute)
	defer cancel()
	err = check(ctx, id, input.Email, input.Scope, input.Confirmed)
	if err == nil && input.Confirmed {
		if current, ok := s.switchTarget(ctx, provider, id); !ok || current != target {
			err = workspace.ErrHostLoginTarget
		}
	}
	code := ""
	switch {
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
