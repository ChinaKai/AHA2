package httpapi

import (
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/ChinaKai/AHA2/internal/agyaccount"
	"github.com/ChinaKai/AHA2/internal/domain"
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
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "accounts": items, "local_import_supported": agyaccount.LocalImportSupported(),
	})
}

func (s *Server) importAgyAccount(w http.ResponseWriter, r *http.Request) {
	if s.agyAccounts == nil {
		writeError(w, http.StatusServiceUnavailable, "agy_account_runtime_unavailable")
		return
	}
	// The credential is a JSON string within the request. Allow for escaping
	// by the caller, then enforce the smaller limit on the decoded token.
	r.Body = http.MaxBytesReader(w, r.Body, 6*agyaccount.MaxTokenBytes+4096)
	defer r.Body.Close()
	body, err := io.ReadAll(r.Body)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, "agy_import_body_too_large")
		} else {
			writeError(w, http.StatusBadRequest, "invalid_json")
		}
		return
	}
	var payload struct {
		JSON  string `json:"json"`
		Label string `json:"label"`
	}
	if json.Unmarshal(body, &payload) != nil || len(payload.Label) > 256 {
		writeError(w, http.StatusBadRequest, "invalid_json")
		return
	}
	item, err := s.agyAccounts.Import(r.Context(), []byte(payload.JSON), payload.Label)
	s.finishAgyImport(w, r, item, err, "agy_account.import_json")
}

func (s *Server) importLocalAgyAccount(w http.ResponseWriter, r *http.Request) {
	if s.agyAccounts == nil {
		writeError(w, http.StatusServiceUnavailable, "agy_account_runtime_unavailable")
		return
	}
	item, err := s.agyAccounts.ImportLocal(r.Context())
	s.finishAgyImport(w, r, item, err, "agy_account.import_local")
}

func (s *Server) finishAgyImport(w http.ResponseWriter, r *http.Request, item domain.AgyAccount, err error, action string) {
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, agyaccount.ErrAccountStore) {
			status = http.StatusInternalServerError
		}
		// Manager errors contain field names or fixed descriptions only.
		writeJSON(w, status, map[string]any{"ok": false, "error": "agy_import_failed", "message": err.Error()})
		return
	}
	s.audit(r, action, "agy_account", item.ID, nil)
	writeJSON(w, http.StatusCreated, map[string]any{"ok": true, "account": item})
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
