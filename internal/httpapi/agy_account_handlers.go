package httpapi

import (
	"database/sql"
	"errors"
	"io"
	"net/http"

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
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "accounts": items})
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
