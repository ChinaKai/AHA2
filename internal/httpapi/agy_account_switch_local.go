package httpapi

import (
	"context"
	"errors"
	"net/http"

	"github.com/ChinaKai/AHA2/internal/agyaccount"
	"github.com/ChinaKai/AHA2/internal/store"
)

func (s *Server) switchLocalAgyAccount(w http.ResponseWriter, r *http.Request) {
	if s.agyAccounts == nil {
		writeError(w, http.StatusServiceUnavailable, "agy_account_runtime_unavailable")
		return
	}
	id := r.PathValue("id")
	var confirmed agyaccount.SwitchConfirmation
	if decodeJSONLimit(r, &confirmed, 4096) != nil || confirmed.Source == "" || confirmed.Target == "" {
		writeError(w, http.StatusBadRequest, "invalid_json")
		return
	}
	result, err := s.agyAccounts.SwitchLocal(r.Context(), id, confirmed)
	if err != nil {
		if errors.Is(err, agyaccount.ErrLocalRollback) {
			s.audit(r.WithContext(context.WithoutCancel(r.Context())), "agy_account.switch_local_rollback_failed", "agy_account", id, nil)
		}
		status, code, message := agyLocalSwitchError(err)
		writeErrorDetail(w, status, code, message)
		return
	}
	if result.SwitchedAt != nil {
		s.audit(r.WithContext(context.WithoutCancel(r.Context())), "agy_account.switch_local", "agy_account", id, nil)
	}
	writeJSON(w, http.StatusOK, struct {
		OK bool `json:"ok"`
		agyaccount.LocalSwitch
	}{OK: true, LocalSwitch: result})
}

func agyLocalSwitchError(err error) (int, string, string) {
	switch {
	case errors.Is(err, agyaccount.ErrLocalSwitchUnsupported):
		return http.StatusNotImplemented, "agy_local_switch_unsupported", agyaccount.ErrLocalSwitchUnsupported.Error()
	case errors.Is(err, agyaccount.ErrLocalLoginChanged):
		return http.StatusConflict, "agy_local_login_changed", agyaccount.ErrLocalLoginChanged.Error()
	case errors.Is(err, agyaccount.ErrLocalUnavailable):
		return http.StatusConflict, "local_login_unavailable", agyaccount.ErrLocalUnavailable.Error()
	case errors.Is(err, agyaccount.ErrLocalRead):
		return http.StatusConflict, "local_read_failed", agyaccount.ErrLocalRead.Error()
	case errors.Is(err, agyaccount.ErrLocalSwitchTarget):
		return http.StatusConflict, "agy_local_switch_target_unavailable", agyaccount.ErrLocalSwitchTarget.Error()
	case errors.Is(err, agyaccount.ErrLocalSwitchSource):
		return http.StatusConflict, "agy_local_switch_source_invalid", agyaccount.ErrLocalSwitchSource.Error()
	case errors.Is(err, store.ErrAgyAccountInUse):
		return http.StatusConflict, "agy_account_in_use", "An account is in use by a Task or quota check. Try again later."
	case errors.Is(err, agyaccount.ErrLocalSwitchBusy):
		return http.StatusConflict, "agy_local_switch_busy", agyaccount.ErrLocalSwitchBusy.Error()
	case errors.Is(err, agyaccount.ErrLocalTokenDiverged):
		return http.StatusConflict, "agy_local_switch_diverged", agyaccount.ErrLocalTokenDiverged.Error()
	case errors.Is(err, agyaccount.ErrLocalTokenAmbiguous):
		return http.StatusConflict, "agy_local_switch_ambiguous", agyaccount.ErrLocalTokenAmbiguous.Error()
	case errors.Is(err, agyaccount.ErrLocalWrite):
		return http.StatusInternalServerError, "agy_local_switch_write_failed", agyaccount.ErrLocalWrite.Error()
	case errors.Is(err, agyaccount.ErrLocalVerify):
		return http.StatusInternalServerError, "agy_local_switch_verify_failed", agyaccount.ErrLocalVerify.Error()
	case errors.Is(err, agyaccount.ErrLocalRollback):
		return http.StatusInternalServerError, "agy_local_switch_rollback_failed", agyaccount.ErrLocalRollback.Error()
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return http.StatusRequestTimeout, "agy_local_switch_cancelled", "The local agy login switch was cancelled."
	default:
		return http.StatusInternalServerError, "agy_account_store_failed", agyaccount.ErrAccountStore.Error()
	}
}
