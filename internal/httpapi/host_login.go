package httpapi

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/ChinaKai/AHA2/internal/claudeaccount"
	"github.com/ChinaKai/AHA2/internal/codexaccount"
	"github.com/ChinaKai/AHA2/internal/workspace"
)

func (s *Server) switchLocalClaudeAccount(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var confirmed workspace.LocalSwitchConfirmation
	if !decodeLocalSwitchConfirmation(w, r, &confirmed) {
		return
	}
	id := r.PathValue("id")
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	result, err := s.claudeAccounts.SwitchLocal(ctx, id, confirmed)
	if err != nil {
		if errors.Is(err, claudeaccount.ErrLocalRollback) {
			s.audit(r.WithContext(context.WithoutCancel(r.Context())), "claude_account.switch_local_rollback_failed", "claude_account", id, nil)
		}
		status, code, message := localSwitchHTTPError(err)
		writeErrorDetail(w, status, code, message)
		return
	}
	s.audit(r.WithContext(context.WithoutCancel(r.Context())), "claude_account.switch_local", "claude_account", id, map[string]any{"switched": result.SwitchedAt != nil})
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":               true,
		"account_id":       result.AccountID,
		"switched":         result.SwitchedAt != nil,
		"switched_at":      result.SwitchedAt,
		"local_account_id": result.LocalLogin.AccountID,
		"local_state":      result.LocalLogin.State,
		"store":            result.LocalLogin.Store,
	})
}

func (s *Server) switchLocalCodexAccount(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.codexAccounts == nil {
		writeError(w, http.StatusServiceUnavailable, "codex_account_runtime_unavailable")
		return
	}
	var confirmed workspace.LocalSwitchConfirmation
	if !decodeLocalSwitchConfirmation(w, r, &confirmed) {
		return
	}
	id := r.PathValue("id")
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	result, err := s.codexAccounts.SwitchLocal(ctx, id, confirmed)
	if err != nil {
		if errors.Is(err, codexaccount.ErrLocalRollback) {
			s.audit(r.WithContext(context.WithoutCancel(r.Context())), "codex_account.switch_local_rollback_failed", "codex_account", id, nil)
		}
		status, code, message := localSwitchHTTPError(err)
		writeErrorDetail(w, status, code, message)
		return
	}
	s.audit(r.WithContext(context.WithoutCancel(r.Context())), "codex_account.switch_local", "codex_account", id, map[string]any{"switched": result.SwitchedAt != nil})
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":               true,
		"account_id":       result.AccountID,
		"switched":         result.SwitchedAt != nil,
		"switched_at":      result.SwitchedAt,
		"local_account_id": result.LocalLogin.AccountID,
		"local_state":      result.LocalLogin.State,
		"store":            result.LocalLogin.Store,
	})
}

func decodeLocalSwitchConfirmation(w http.ResponseWriter, r *http.Request, confirmed *workspace.LocalSwitchConfirmation) bool {
	if decodeJSONLimit(r, confirmed, 4096) != nil || !confirmed.Confirmed ||
		confirmed.Host == "" || confirmed.HostOS == "" || confirmed.HostUser == "" || confirmed.SwitchToken == "" {
		writeErrorDetail(w, http.StatusBadRequest, "local_switch_confirmation_invalid", workspace.ErrSwitchConfirmationInvalid.Error())
		return false
	}
	return true
}

func localSwitchHTTPError(err error) (int, string, string) {
	switch {
	case errors.Is(err, workspace.ErrSwitchConfirmationInvalid):
		return http.StatusBadRequest, "local_switch_confirmation_invalid", workspace.ErrSwitchConfirmationInvalid.Error()
	case errors.Is(err, workspace.ErrSwitchConfirmationExpired):
		return http.StatusConflict, "local_switch_expired", workspace.ErrSwitchConfirmationExpired.Error()
	case errors.Is(err, workspace.ErrSwitchConfirmationCapacity):
		return http.StatusTooManyRequests, "local_switch_busy", workspace.ErrSwitchConfirmationCapacity.Error()
	case errors.Is(err, workspace.ErrSwitchLocalStateChanged):
		return http.StatusConflict, "local_login_changed", workspace.ErrSwitchLocalStateChanged.Error()
	case errors.Is(err, claudeaccount.ErrLocalConfigCorrupt):
		return http.StatusConflict, "local_switch_corrupt_config", claudeaccount.ErrLocalConfigCorrupt.Error()
	case errors.Is(err, codexaccount.ErrLocalSwitchBusy):
		return http.StatusConflict, "local_switch_busy", codexaccount.ErrLocalSwitchBusy.Error()
	case errors.Is(err, claudeaccount.ErrLocalSwitchBusy):
		return http.StatusConflict, "local_switch_busy", claudeaccount.ErrLocalSwitchBusy.Error()
	case errors.Is(err, codexaccount.ErrLocalSwitchTarget):
		return http.StatusConflict, "local_switch_target_changed", codexaccount.ErrLocalSwitchTarget.Error()
	case errors.Is(err, claudeaccount.ErrLocalSwitchTarget):
		return http.StatusConflict, "local_switch_target_changed", claudeaccount.ErrLocalSwitchTarget.Error()
	case errors.Is(err, codexaccount.ErrLocalSwitchIncompleteCredential):
		return http.StatusConflict, "local_switch_incomplete_credential", codexaccount.ErrLocalSwitchIncompleteCredential.Error()
	case errors.Is(err, claudeaccount.ErrLocalSwitchIncompleteCredential):
		return http.StatusConflict, "local_switch_incomplete_credential", claudeaccount.ErrLocalSwitchIncompleteCredential.Error()
	case errors.Is(err, codexaccount.ErrLocalStoreUnsupported):
		return http.StatusNotImplemented, "local_switch_unsupported", codexaccount.ErrLocalStoreUnsupported.Error()
	case errors.Is(err, codexaccount.ErrLocalWrite):
		return http.StatusInternalServerError, "local_switch_write_failed", codexaccount.ErrLocalWrite.Error()
	case errors.Is(err, claudeaccount.ErrLocalWrite):
		return http.StatusInternalServerError, "local_switch_write_failed", claudeaccount.ErrLocalWrite.Error()
	case errors.Is(err, codexaccount.ErrLocalVerify):
		return http.StatusInternalServerError, "local_switch_verify_failed", codexaccount.ErrLocalVerify.Error()
	case errors.Is(err, claudeaccount.ErrLocalVerify):
		return http.StatusInternalServerError, "local_switch_verify_failed", claudeaccount.ErrLocalVerify.Error()
	case errors.Is(err, codexaccount.ErrLocalRollback):
		return http.StatusInternalServerError, "local_switch_rollback_failed", codexaccount.ErrLocalRollback.Error()
	case errors.Is(err, claudeaccount.ErrLocalRollback):
		return http.StatusInternalServerError, "local_switch_rollback_failed", claudeaccount.ErrLocalRollback.Error()
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return http.StatusRequestTimeout, "local_switch_cancelled", "The local login switch was cancelled."
	default:
		return http.StatusInternalServerError, "local_switch_failed", "Could not switch the local login."
	}
}
