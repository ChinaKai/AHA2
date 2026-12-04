package codexaccount

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/mail"
	"strings"
	"time"
)

const MaxImportAccounts = 100

type ImportExportResult struct {
	Imported int                 `json:"imported"`
	Updated  int                 `json:"updated"`
	Failed   int                 `json:"failed"`
	Results  []ImportExportEntry `json:"results"`
}

type ImportExportEntry struct {
	Index     int    `json:"index"`
	Email     string `json:"email,omitempty"`
	AccountID string `json:"account_id,omitempty"`
	Status    string `json:"status"`
	Reason    string `json:"reason,omitempty"`
	Warning   string `json:"warning,omitempty"`
}

type exportedAccount struct {
	Type         string          `json:"type"`
	IDToken      string          `json:"id_token"`
	AccessToken  string          `json:"access_token"`
	RefreshToken string          `json:"refresh_token"`
	AccountID    string          `json:"account_id"`
	Email        string          `json:"email"`
	LastRefresh  string          `json:"last_refresh"`
	Expired      json.RawMessage `json:"expired"`
}

func (m *Manager) ImportExport(ctx context.Context, data []byte, label string) (ImportExportResult, error) {
	var rows []json.RawMessage
	if err := json.Unmarshal(data, &rows); err != nil || len(rows) == 0 {
		return ImportExportResult{}, errors.New("invalid_codex_export")
	}
	if len(rows) > MaxImportAccounts {
		return ImportExportResult{}, errors.New("too_many_codex_accounts")
	}
	result := ImportExportResult{Results: make([]ImportExportEntry, 0, len(rows))}
	for i, raw := range rows {
		entry := m.importExportEntry(ctx, i+1, raw, label)
		switch entry.Status {
		case "imported":
			result.Imported++
		case "updated":
			result.Updated++
		case "failed":
			result.Failed++
		}
		result.Results = append(result.Results, entry)
	}
	return result, nil
}

func (m *Manager) importExportEntry(ctx context.Context, index int, raw json.RawMessage, label string) ImportExportEntry {
	entry := ImportExportEntry{Index: index, Status: "failed"}
	var exported *exportedAccount
	if err := json.Unmarshal(raw, &exported); err != nil || exported == nil {
		entry.Reason = "invalid_entry"
		return entry
	}
	entry.Email = exportEmail(exported.Email)
	switch {
	case strings.TrimSpace(exported.Type) != "codex":
		entry.Reason = "invalid_type"
	case strings.TrimSpace(exported.IDToken) == "":
		entry.Reason = "missing_id_token"
	case strings.TrimSpace(exported.AccessToken) == "":
		entry.Reason = "missing_access_token"
	case strings.TrimSpace(exported.RefreshToken) == "":
		entry.Reason = "missing_refresh_token"
	case strings.TrimSpace(exported.AccountID) == "":
		entry.Reason = "missing_account_id"
	}
	if entry.Reason != "" {
		return entry
	}
	auth := map[string]any{
		"auth_mode": "chatgpt", "OPENAI_API_KEY": nil,
		"tokens": map[string]any{
			"id_token":      strings.TrimSpace(exported.IDToken),
			"access_token":  strings.TrimSpace(exported.AccessToken),
			"refresh_token": strings.TrimSpace(exported.RefreshToken),
			"account_id":    strings.TrimSpace(exported.AccountID),
		},
		"last_refresh": strings.TrimSpace(exported.LastRefresh),
	}
	metadata, err := parseAuthObject(auth)
	if err != nil {
		entry.Reason = "invalid_entry"
		return entry
	}
	if email := exportEmail(metadata.Email); email != "" {
		entry.Email = email
	}
	metadata.Email = entry.Email
	account, updated, err := m.saveImportedAccount(ctx, metadata, nil, label, nil)
	if err != nil {
		entry.Reason = "save_failed"
		return entry
	}
	entry.AccountID = account.ID
	entry.Status = "imported"
	if updated {
		entry.Status = "updated"
	}
	if len(exported.Expired) > 0 && !bytes.Equal(exported.Expired, []byte("null")) {
		var value string
		err := json.Unmarshal(exported.Expired, &value)
		if _, parseErr := time.Parse(time.RFC3339, value); err != nil || parseErr != nil {
			entry.Warning = "invalid_expired"
		}
	}
	return entry
}

func exportEmail(value string) string {
	value = strings.TrimSpace(value)
	address, err := mail.ParseAddress(value)
	if err != nil || address.Address != value {
		return ""
	}
	return value
}
