package codexaccount

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/mail"
	"strings"
	"sync"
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
	Index   int    `json:"index"`
	Email   string `json:"email,omitempty"`
	ID      string `json:"id,omitempty"`
	Status  string `json:"status"`
	Reason  string `json:"reason,omitempty"`
	Warning string `json:"warning,omitempty"`
}

var errInvalidCodexExport = errors.New("invalid_codex_export")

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

// importCandidate is a parsed entry that has not been written yet. Validation
// runs over all candidates first, then each one is applied under the import lock.
type importCandidate struct {
	entry    ImportExportEntry
	metadata *parsedAuth
	legacy   []byte
}

func (m *Manager) ImportExport(ctx context.Context, data []byte, label string) (ImportExportResult, error) {
	if bytes.HasPrefix(bytes.TrimSpace(data), []byte("{")) {
		metadata, err := parseAuth(data)
		if err != nil {
			return ImportExportResult{}, errInvalidCodexExport
		}
		candidate := importCandidate{
			entry:    ImportExportEntry{Index: 1, Status: "failed", Email: exportEmail(metadata.Email)},
			metadata: &metadata,
			legacy:   data,
		}
		validations := m.validateImportCandidates(ctx, []importCandidate{candidate})
		var result ImportExportResult
		result.add(m.applyImportCandidate(ctx, candidate, validations[0], label))
		return result, nil
	}
	var rows []json.RawMessage
	if err := json.Unmarshal(data, &rows); err != nil || len(rows) == 0 {
		return ImportExportResult{}, errInvalidCodexExport
	}
	if len(rows) > MaxImportAccounts {
		return ImportExportResult{}, errors.New("too_many_codex_accounts")
	}
	candidates := make([]importCandidate, len(rows))
	for i, raw := range rows {
		candidates[i] = parseImportCandidate(i+1, raw)
	}
	validations := m.validateImportCandidates(ctx, candidates)
	result := ImportExportResult{Results: make([]ImportExportEntry, 0, len(rows))}
	for i := range candidates {
		result.add(m.applyImportCandidate(ctx, candidates[i], validations[i], label))
	}
	return result, nil
}

func (r *ImportExportResult) add(entry ImportExportEntry) {
	switch entry.Status {
	case "imported":
		r.Imported++
	case "updated":
		r.Updated++
	case "failed":
		r.Failed++
	}
	r.Results = append(r.Results, entry)
}

// validateImportCandidates probes every parsed entry with bounded concurrency
// and a fixed overall budget. Entries that never got a turn because the import
// budget ran out are reported as unverified rather than silently succeeding.
func (m *Manager) validateImportCandidates(ctx context.Context, candidates []importCandidate) []*credentialValidation {
	results := make([]*credentialValidation, len(candidates))
	ctx, cancel := context.WithTimeout(ctx, importValidationTotalTimeout)
	defer cancel()
	var wait sync.WaitGroup
	semaphore := make(chan struct{}, importValidationConcurrency)
	for i := range candidates {
		if candidates[i].metadata == nil {
			continue
		}
		credentials, err := parseAccountCredentials(mustJSON(candidates[i].metadata.Raw))
		if err != nil {
			results[i] = &credentialValidation{Outcome: validationUnverified, Reason: "unverified"}
			continue
		}
		wait.Add(1)
		go func(index int, credentials accountCredentials) {
			defer wait.Done()
			select {
			case semaphore <- struct{}{}:
				defer func() { <-semaphore }()
			case <-ctx.Done():
				results[index] = &credentialValidation{Outcome: validationUnverified, Reason: "unverified"}
				return
			}
			itemCtx, itemCancel := context.WithTimeout(ctx, importValidationTimeout)
			defer itemCancel()
			validation := m.validateImportedCredentials(itemCtx, credentials)
			results[index] = &validation
		}(i, credentials)
	}
	wait.Wait()
	for i := range results {
		if results[i] == nil {
			results[i] = &credentialValidation{Outcome: validationUnverified, Reason: "unverified"}
		}
	}
	return results
}

func parseImportCandidate(index int, raw json.RawMessage) importCandidate {
	entry := ImportExportEntry{Index: index, Status: "failed"}
	var exported *exportedAccount
	if err := json.Unmarshal(raw, &exported); err != nil || exported == nil {
		entry.Reason = "invalid_entry"
		return importCandidate{entry: entry}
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
		return importCandidate{entry: entry}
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
		return importCandidate{entry: entry}
	}
	if email := exportEmail(metadata.Email); email != "" {
		entry.Email = email
	}
	metadata.Email = entry.Email
	metadata.AccountID = strings.TrimSpace(exported.AccountID)
	if len(exported.Expired) > 0 && !bytes.Equal(exported.Expired, []byte("null")) {
		var value string
		err := json.Unmarshal(exported.Expired, &value)
		if _, parseErr := time.Parse(time.RFC3339, value); err != nil || parseErr != nil {
			entry.Warning = "invalid_expired"
		}
	}
	return importCandidate{entry: entry, metadata: &metadata}
}

func (m *Manager) applyImportCandidate(ctx context.Context, candidate importCandidate, validation *credentialValidation, label string) ImportExportEntry {
	entry := candidate.entry
	if candidate.metadata == nil {
		return entry
	}
	if validation == nil {
		validation = &credentialValidation{Outcome: validationUnverified, Reason: "unverified"}
	}
	if validation.Outcome == validationFailed {
		entry.Status, entry.Reason, entry.Warning = "failed", validation.Reason, ""
		return entry
	}
	var rawOverride map[string]any
	if validation.Outcome == validationValid && validation.Raw != nil {
		rawOverride = validation.Raw
	}
	outcome, err := m.saveImportedAccount(ctx, *candidate.metadata, rawOverride, candidate.legacy, label, nil, validation)
	if err != nil {
		entry.Status, entry.Reason, entry.Warning = "failed", "save_failed", ""
		return entry
	}
	entry.ID = outcome.Account.ID
	entry.Status = outcome.Status
	entry.Reason = outcome.Reason
	if outcome.Warning != "" {
		entry.Warning = outcome.Warning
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
