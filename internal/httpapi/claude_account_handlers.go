package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/ChinaKai/AHA2/internal/claudeaccount"
	"github.com/ChinaKai/AHA2/internal/workspace"
)

func (s *Server) withClaudeAccounts(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if s.claudeAccounts == nil {
			writeError(w, http.StatusServiceUnavailable, "claude_account_runtime_unavailable")
			return
		}
		next(w, r)
	})
}

func writeClaudeAccountError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, workspace.ErrNativeClaudeRequired):
		writeErrorDetail(w, http.StatusServiceUnavailable, "claude_native_cli_required", workspace.ErrNativeClaudeRequired.Error())
	case errors.Is(err, claudeaccount.ErrLoginLimit):
		writeError(w, http.StatusTooManyRequests, "claude_login_limit")
	case errors.Is(err, claudeaccount.ErrLoginNotFound):
		writeError(w, http.StatusNotFound, "claude_login_not_found")
	case errors.Is(err, claudeaccount.ErrUnavailable), errors.Is(err, sql.ErrNoRows):
		writeError(w, http.StatusNotFound, "claude_account_unavailable")
	case errors.Is(err, claudeaccount.ErrDeletionPending):
		writeErrorDetail(w, http.StatusConflict, claudeaccount.CodeAccountDeletionPending, claudeaccount.ErrDeletionPending.Error())
	case errors.Is(err, claudeaccount.ErrInUse):
		writeError(w, http.StatusConflict, claudeaccount.CodeAccountInUse)
	case errors.Is(err, claudeaccount.ErrLoginState):
		writeError(w, http.StatusConflict, "claude_login_not_accepting_callback")
	case errors.Is(err, claudeaccount.ErrLocalUnavailable):
		writeError(w, http.StatusConflict, "claude_local_login_unavailable")
	case errors.Is(err, context.DeadlineExceeded):
		writeError(w, http.StatusGatewayTimeout, "claude_account_timeout")
	case errors.Is(err, context.Canceled):
		writeErrorDetail(w, http.StatusRequestTimeout, "claude_account_cancelled", "Claude account request was cancelled.")
	case errors.Is(err, claudeaccount.ErrStorage), errors.Is(err, claudeaccount.ErrCleanup):
		writeError(w, http.StatusInternalServerError, "claude_account_storage_failed")
	default:
		writeError(w, http.StatusBadRequest, "claude_account_request_invalid")
	}
}

func (s *Server) listClaudeAccounts(w http.ResponseWriter, r *http.Request) {
	items, err := s.claudeAccounts.List(r.Context())
	if err != nil {
		writeClaudeAccountError(w, err)
		return
	}
	if r.Header.Get("X-AHA-Check-Local") == "1" {
		status, info, switchToken, expiresAt := s.claudeAccounts.IssueSwitchConfirmation(r.Context(), items, true)
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":                      true,
			"accounts":                items,
			"host":                    info.Host,
			"host_os":                 info.OS,
			"host_user":               info.User,
			"local_account_id":        status.AccountID,
			"local_login":             status,
			"switch_token":            switchToken,
			"switch_token_expires_at": expiresAt,
		})
		return
	}
	info := workspace.CurrentHostRuntimeInfo()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":               true,
		"accounts":         items,
		"host":             info.Host,
		"host_os":          info.OS,
		"host_user":        info.User,
		"local_account_id": "",
	})
}

func (s *Server) startClaudeLogin(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Label        string `json:"label"`
		ProxyEnabled bool   `json:"proxy_enabled"`
	}
	if err := decodeJSONLimit(r, &input, 4096); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json")
		return
	}
	login, err := s.claudeAccounts.StartLogin(input.Label, input.ProxyEnabled)
	if err != nil {
		writeClaudeAccountError(w, err)
		return
	}
	s.audit(r, "claude_account.login_start", "claude_login", login.ID, map[string]any{"proxy_enabled": input.ProxyEnabled})
	writeJSON(w, http.StatusAccepted, map[string]any{"ok": true, "login": login})
}

func (s *Server) getClaudeLogin(w http.ResponseWriter, r *http.Request) {
	login, err := s.claudeAccounts.Login(r.PathValue("id"))
	if err != nil {
		writeClaudeAccountError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "login": login})
}

func (s *Server) submitClaudeCallback(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Callback    string `json:"callback"`
		CallbackURL string `json:"callback_url"`
		Code        string `json:"code"`
	}
	if err := decodeJSONLimit(r, &input, 8192); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json")
		return
	}
	if input.Callback == "" {
		input.Callback = input.CallbackURL
	}
	if input.Callback == "" {
		input.Callback = input.Code
	}
	login, err := s.claudeAccounts.SubmitCallback(r.PathValue("id"), input.Callback)
	if err != nil {
		writeClaudeAccountError(w, err)
		return
	}
	s.audit(r, "claude_account.login_callback", "claude_login", login.ID, nil)
	writeJSON(w, http.StatusAccepted, map[string]any{"ok": true, "login": login})
}

func (s *Server) cancelClaudeLogin(w http.ResponseWriter, r *http.Request) {
	login, err := s.claudeAccounts.CancelLogin(r.Context(), r.PathValue("id"))
	if err != nil {
		writeClaudeAccountError(w, err)
		return
	}
	s.audit(r, "claude_account.login_cancel", "claude_login", login.ID, nil)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "login": login})
}

func (s *Server) importLocalClaudeAccount(w http.ResponseWriter, r *http.Request) {
	item, err := s.claudeAccounts.ImportLocal(r.Context())
	if err != nil {
		writeClaudeAccountError(w, err)
		return
	}
	s.audit(r, "claude_account.import_local", "claude_account", item.ID, nil)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "account": item})
}

func (s *Server) importJSONClaudeAccount(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Label      string          `json:"label"`
		Credential json.RawMessage `json:"credentials"`
		OAuth      json.RawMessage `json:"claudeAiOauth"`
	}
	if err := decodeJSONLimit(r, &input, claudeaccount.MaxCredentialBytes+4096); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json")
		return
	}
	raw := input.Credential
	if len(raw) == 0 && len(input.OAuth) != 0 {
		raw, _ = json.Marshal(map[string]json.RawMessage{"claudeAiOauth": input.OAuth})
	}
	item, err := s.claudeAccounts.ImportJSON(r.Context(), string(raw), input.Label)
	if err != nil {
		writeClaudeAccountError(w, err)
		return
	}
	s.audit(r, "claude_account.import_json", "claude_account", item.ID, nil)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "account": item})
}

func (s *Server) renameClaudeAccount(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Label string `json:"label"`
	}
	if err := decodeJSONLimit(r, &input, 4096); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json")
		return
	}
	item, err := s.claudeAccounts.Rename(r.Context(), r.PathValue("id"), input.Label)
	if err != nil {
		writeClaudeAccountError(w, err)
		return
	}
	s.audit(r, "claude_account.rename", "claude_account", item.ID, nil)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "account": item})
}

func (s *Server) refreshClaudeAccount(w http.ResponseWriter, r *http.Request) {
	item, err := s.claudeAccounts.Refresh(r.Context(), r.PathValue("id"))
	if err != nil {
		writeClaudeAccountError(w, err)
		return
	}
	s.audit(r, "claude_account.refresh", "claude_account", item.ID, map[string]any{"status": item.Status})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "account": item})
}

func (s *Server) deleteClaudeAccount(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.claudeAccounts.Delete(r.Context(), id); err != nil {
		writeClaudeAccountError(w, err)
		return
	}
	s.audit(r, "claude_account.delete", "claude_account", id, nil)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
