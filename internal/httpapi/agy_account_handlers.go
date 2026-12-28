package httpapi

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"net/http"
	"os"

	"github.com/ChinaKai/AHA2/internal/agyaccount"
	"github.com/ChinaKai/AHA2/internal/store"
)

func (s *Server) listAgyAccounts(w http.ResponseWriter, r *http.Request) {
	if s.agyAccounts == nil {
		writeError(w, http.StatusServiceUnavailable, "agy_account_runtime_unavailable")
		return
	}
	items, err := s.agyAccounts.List(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "list_agy_accounts_failed")
		return
	}
	login := s.agyAccounts.LocalLogin(items)
	usage, err := s.agyAccounts.LocalUsage(r.Context(), login)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "agy_usage_store_failed")
		return
	}
	host, _ := os.Hostname()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "accounts": items, "host": host, "switch_supported": s.agyAccounts.CanSwitchLocal(), "local_login": login, "local_usage": usage,
	})
}

func (s *Server) checkLocalAgyUsage(w http.ResponseWriter, r *http.Request) {
	if s.agyAccounts == nil {
		writeErrorDetail(w, http.StatusServiceUnavailable, "agy_account_runtime_unavailable", "The agy account service is unavailable.")
		return
	}
	var payload struct {
		Email string `json:"email"`
	}
	if err := decodeJSONLimit(r, &payload, 4096); err != nil || payload.Email == "" || len(payload.Email) > 254 {
		writeErrorDetail(w, http.StatusBadRequest, "invalid_json", "Provide the local login email shown on the models page.")
		return
	}
	usage, err := s.agyAccounts.CheckLocalUsage(r.Context(), payload.Email)
	if err != nil {
		writeAgyUsageError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "usage": usage})
}

func (s *Server) checkManagedAgyUsage(w http.ResponseWriter, r *http.Request) {
	if s.agyAccounts == nil {
		writeError(w, http.StatusServiceUnavailable, "agy_account_runtime_unavailable")
		return
	}
	var payload struct {
		Email string `json:"email"`
	}
	if err := decodeJSONLimit(r, &payload, 4096); err != nil || payload.Email == "" || len(payload.Email) > 254 {
		writeError(w, http.StatusBadRequest, "invalid_json")
		return
	}
	id := r.PathValue("id")
	usage, err := s.agyAccounts.CheckManagedUsage(r.Context(), id, payload.Email)
	if err != nil {
		writeAgyUsageError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "account_id": id, "usage": usage})
}

func writeAgyUsageError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, agyaccount.ErrAccountUnavailable):
		writeErrorDetail(w, http.StatusNotFound, "agy_account_unavailable", "The managed account is unavailable.")
	case errors.Is(err, agyaccount.ErrProfileIdentityMismatch):
		writeErrorDetail(w, http.StatusConflict, "agy_usage_identity", "The quota identity could not be verified.")
	case errors.Is(err, agyaccount.ErrLocalUnavailable):
		writeErrorDetail(w, http.StatusConflict, "local_login_unavailable", "The AHA server user has no local agy login.")
	case errors.Is(err, agyaccount.ErrLocalRead), errors.Is(err, agyaccount.ErrInvalidToken):
		writeErrorDetail(w, http.StatusConflict, "local_read_failed", "The AHA server's local agy login could not be read.")
	case errors.Is(err, agyaccount.ErrLocalLoginChanged):
		writeErrorDetail(w, http.StatusConflict, "agy_local_login_changed", agyaccount.ErrLocalLoginChanged.Error())
	case errors.Is(err, agyaccount.ErrUsageBusy):
		writeErrorDetail(w, http.StatusTooManyRequests, "agy_usage_busy", agyaccount.ErrUsageBusy.Error())
	case errors.Is(err, agyaccount.ErrUsageUnavailable):
		writeErrorDetail(w, http.StatusServiceUnavailable, "agy_usage_unavailable", agyaccount.ErrUsageUnavailable.Error())
	case errors.Is(err, context.DeadlineExceeded):
		writeErrorDetail(w, http.StatusGatewayTimeout, "agy_usage_timeout", "The agy quota check timed out.")
	case errors.Is(err, context.Canceled):
		writeErrorDetail(w, http.StatusRequestTimeout, "agy_usage_cancelled", "The agy quota check was cancelled.")
	case errors.Is(err, agyaccount.ErrUsageOutput):
		writeErrorDetail(w, http.StatusBadGateway, "agy_usage_invalid_output", agyaccount.ErrUsageOutput.Error())
	case errors.Is(err, agyaccount.ErrAccountStore):
		writeErrorDetail(w, http.StatusInternalServerError, "agy_usage_store_failed", "The agy quota result could not be saved.")
	default:
		writeErrorDetail(w, http.StatusBadGateway, "agy_usage_failed", agyaccount.ErrUsageFailed.Error())
	}
}

func (s *Server) importAgyAccount(w http.ResponseWriter, r *http.Request) {
	if s.agyAccounts == nil {
		writeError(w, http.StatusServiceUnavailable, "agy_account_runtime_unavailable")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, agyaccount.MaxCockpitBytes)
	defer r.Body.Close()
	body, err := io.ReadAll(r.Body)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, "agy_import_body_too_large")
		} else {
			writeError(w, http.StatusBadRequest, "agy_import_invalid")
		}
		return
	}
	result, err := s.agyAccounts.Import(r.Context(), body)
	if err != nil {
		writeError(w, http.StatusBadRequest, "agy_import_invalid")
		return
	}
	for _, item := range result.Created {
		s.audit(r, "agy_account.import_json", "agy_account", item.ID, nil)
	}
	for _, item := range result.Updated {
		s.audit(r, "agy_account.update_credential", "agy_account", item.ID, nil)
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) importLocalAgyAccount(w http.ResponseWriter, r *http.Request) {
	if s.agyAccounts == nil {
		writeError(w, http.StatusServiceUnavailable, "agy_account_runtime_unavailable")
		return
	}
	account, _, err := s.agyAccounts.ImportLocal(r.Context())
	if err != nil {
		status, code := agyLocalImportError(err)
		writeError(w, status, code)
		return
	}
	s.audit(r, "agy_account.import_local", "agy_account", account.ID, nil)
	writeJSON(w, http.StatusCreated, map[string]any{"ok": true, "account": account})
}

func agyLocalImportError(err error) (int, string) {
	switch {
	case errors.Is(err, agyaccount.ErrLocalUnavailable):
		return http.StatusConflict, "local_login_unavailable"
	case errors.Is(err, agyaccount.ErrLocalRead):
		return http.StatusBadRequest, "local_read_failed"
	case errors.Is(err, agyaccount.ErrInvalidToken):
		return http.StatusBadRequest, "invalid_native_token"
	case errors.Is(err, store.ErrAgyAccountInUse):
		return http.StatusConflict, "agy_account_in_use"
	case errors.Is(err, agyaccount.ErrAccountStore):
		return http.StatusInternalServerError, "agy_account_store_failed"
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return http.StatusRequestTimeout, "import_cancelled"
	default:
		return http.StatusBadRequest, "import_failed"
	}
}

func (s *Server) startAgyAccountLogin(w http.ResponseWriter, r *http.Request) {
	if s.agyAccounts == nil {
		writeError(w, http.StatusServiceUnavailable, "agy_account_runtime_unavailable")
		return
	}
	login, err := s.agyAccounts.StartLogin()
	if err != nil {
		if errors.Is(err, agyaccount.ErrLoginBusy) {
			writeError(w, http.StatusTooManyRequests, "agy_login_busy")
			return
		}
		writeError(w, http.StatusServiceUnavailable, "agy_login_start_failed")
		return
	}
	s.audit(r, "agy_account.login_start", "agy_login", login.ID, nil)
	writeJSON(w, http.StatusAccepted, map[string]any{"ok": true, "login": login})
}

func (s *Server) agyAccountLoginStatus(w http.ResponseWriter, r *http.Request) {
	if s.agyAccounts == nil {
		writeError(w, http.StatusServiceUnavailable, "agy_account_runtime_unavailable")
		return
	}
	login, err := s.agyAccounts.Login(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusNotFound, "agy_login_not_found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "login": login})
}

func (s *Server) submitAgyAccountCallback(w http.ResponseWriter, r *http.Request) {
	if s.agyAccounts == nil {
		writeError(w, http.StatusServiceUnavailable, "agy_account_runtime_unavailable")
		return
	}
	var payload struct {
		CallbackURL string `json:"callback_url"`
		Label       string `json:"label"`
	}
	if err := decodeJSON(r, &payload); err != nil || len(payload.Label) > 256 {
		writeError(w, http.StatusBadRequest, "invalid_json")
		return
	}
	login, err := s.agyAccounts.SubmitCallback(r.Context(), r.PathValue("id"), payload.CallbackURL, payload.Label)
	if err != nil {
		status, code := agyLoginError(err, login)
		body := map[string]any{"ok": false, "error": code}
		if login.ID != "" {
			body["login"] = login
		}
		writeJSON(w, status, body)
		data := map[string]any{"status": login.Status}
		if login.Error != "" {
			data["code"] = login.Error
		}
		s.audit(r, "agy_account.login_failed", "agy_login", r.PathValue("id"), data)
		return
	}
	accountID := ""
	if login.Account != nil {
		accountID = login.Account.ID
	}
	s.audit(r, "agy_account.login_complete", "agy_account", accountID, map[string]any{"login_id": login.ID})
	writeJSON(w, http.StatusCreated, map[string]any{"ok": true, "login": login, "account": login.Account})
}

func agyLoginError(err error, login agyaccount.Login) (int, string) {
	switch {
	case errors.Is(err, agyaccount.ErrLoginNotFound):
		return http.StatusNotFound, "agy_login_not_found"
	case errors.Is(err, agyaccount.ErrLoginNotSubmittable):
		return http.StatusConflict, "agy_login_not_ready"
	case errors.Is(err, agyaccount.ErrLoginExpired), login.Status == agyaccount.LoginExpired:
		return http.StatusGone, "agy_login_expired"
	case errors.Is(err, agyaccount.ErrLoginInvalidInput):
		return http.StatusBadRequest, "agy_login_invalid_input"
	case login.Error == "account_busy":
		return http.StatusConflict, "agy_account_in_use"
	case errors.Is(err, context.Canceled):
		return http.StatusRequestTimeout, "agy_login_cancelled"
	case errors.Is(err, context.DeadlineExceeded):
		return http.StatusGatewayTimeout, "agy_login_timeout"
	default:
		return http.StatusBadRequest, "agy_login_failed"
	}
}

func (s *Server) cancelAgyAccountLogin(w http.ResponseWriter, r *http.Request) {
	if s.agyAccounts == nil {
		writeError(w, http.StatusServiceUnavailable, "agy_account_runtime_unavailable")
		return
	}
	login, err := s.agyAccounts.CancelLogin(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusNotFound, "agy_login_not_found")
		return
	}
	s.audit(r, "agy_account.login_cancel", "agy_login", login.ID, map[string]any{"status": login.Status})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "login": login})
}

func (s *Server) deleteAgyAccount(w http.ResponseWriter, r *http.Request) {
	if s.agyAccounts == nil {
		writeError(w, http.StatusServiceUnavailable, "agy_account_runtime_unavailable")
		return
	}
	id := r.PathValue("id")
	switch err := s.agyAccounts.Delete(r.Context(), id); {
	case errors.Is(err, sql.ErrNoRows):
		writeError(w, http.StatusNotFound, "agy_account_not_found")
	case errors.Is(err, store.ErrAgyAccountInUse):
		writeError(w, http.StatusConflict, "agy_account_in_use")
	case err != nil:
		writeError(w, http.StatusInternalServerError, "delete_agy_account_failed")
	default:
		s.audit(r, "agy_account.delete", "agy_account", id, nil)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	}
}
