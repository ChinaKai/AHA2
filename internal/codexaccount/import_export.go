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

	"github.com/ChinaKai/AHA2/internal/domain"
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

// errImportAccountChanged means the account match observed during validation is
// no longer the match seen under the save lock (an account appeared, vanished, or
// was replaced). The save must not proceed on stale assumptions.
var errImportAccountChanged = errors.New("导入期间该账号已发生变化，请重试")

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

// importCandidate is a parsed entry that has not been written yet. resolve
// attaches the matched existing account (if any) and marks duplicates before
// validation runs.
type importCandidate struct {
	entry     ImportExportEntry
	metadata  *parsedAuth
	legacy    []byte
	existing  *domain.CodexAccount
	duplicate bool
}

// expectedExistingID pins the account match validation actually probed for the
// save phase. A nil pointer disables the check (OAuth logins are authoritative
// by construction); the empty string pins "a new account is expected".
func (c importCandidate) expectedExistingID() *string {
	id := ""
	if c.existing != nil {
		id = c.existing.ID
	}
	return &id
}

// pinnedExistingID builds the match expectation passed to saveImportedAccount.
func pinnedExistingID(id string) *string {
	return &id
}

func (m *Manager) ImportExport(ctx context.Context, data []byte, label string) (ImportExportResult, error) {
	if bytes.HasPrefix(bytes.TrimSpace(data), []byte("{")) {
		metadata, err := parseAuth(data)
		if err != nil {
			return ImportExportResult{}, errInvalidCodexExport
		}
		candidates := []importCandidate{{
			entry:    ImportExportEntry{Index: 1, Status: "failed", Email: exportEmail(metadata.Email)},
			metadata: &metadata,
			legacy:   data,
		}}
		if err := m.resolveImportCandidates(ctx, candidates); err != nil {
			return ImportExportResult{}, err
		}
		decisions := m.validateImportCandidates(ctx, candidates)
		var result ImportExportResult
		result.add(m.applyImportCandidate(ctx, candidates[0], decisions[0], label))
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
	if err := m.resolveImportCandidates(ctx, candidates); err != nil {
		return ImportExportResult{}, err
	}
	decisions := m.validateImportCandidates(ctx, candidates)
	result := ImportExportResult{Results: make([]ImportExportEntry, 0, len(rows))}
	for i := range candidates {
		result.add(m.applyImportCandidate(ctx, candidates[i], decisions[i], label))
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

// resolveImportCandidates matches existing accounts and removes duplicate
// account_id / refresh_token rows before any probe runs, so a repeated row can
// never race another row's refresh and consume the same token twice.
func (m *Manager) resolveImportCandidates(ctx context.Context, candidates []importCandidate) error {
	items, err := m.store.ListCodexAccounts(ctx)
	if err != nil {
		return err
	}
	seenAccounts := make(map[string]bool)
	seenRefreshTokens := make(map[string]bool)
	seenExisting := make(map[string]bool)
	for i := range candidates {
		candidate := &candidates[i]
		if candidate.metadata == nil {
			continue
		}
		accountID := strings.TrimSpace(candidate.metadata.AccountID)
		refreshToken := metadataRefreshToken(*candidate.metadata)
		candidate.existing = matchExistingAccount(items, *candidate.metadata)
		duplicate := accountID != "" && seenAccounts[accountID] ||
			refreshToken != "" && seenRefreshTokens[refreshToken] ||
			candidate.existing != nil && seenExisting[candidate.existing.ID]
		if duplicate {
			candidate.entry.Status, candidate.entry.Reason = "failed", "duplicate"
			candidate.duplicate = true
			continue
		}
		if accountID != "" {
			seenAccounts[accountID] = true
		}
		if refreshToken != "" {
			seenRefreshTokens[refreshToken] = true
		}
		if candidate.existing != nil {
			seenExisting[candidate.existing.ID] = true
		}
	}
	return nil
}

func matchExistingAccount(items []domain.CodexAccount, metadata parsedAuth) *domain.CodexAccount {
	for i := range items {
		if metadata.AccountID != "" && items[i].AccountID == metadata.AccountID {
			return &items[i]
		}
	}
	for i := range items {
		if items[i].AccountID == "" && metadata.Email != "" && strings.EqualFold(items[i].Email, metadata.Email) {
			return &items[i]
		}
	}
	return nil
}

func metadataRefreshToken(metadata parsedAuth) string {
	tokens, _ := metadata.Raw["tokens"].(map[string]any)
	return stringClaim(tokens, "refresh_token")
}

// validateImportCandidates probes every parsed entry with bounded concurrency
// and a fixed overall budget. Entries that never got a turn because the import
// budget ran out are reported as unverified rather than silently succeeding.
func (m *Manager) validateImportCandidates(ctx context.Context, candidates []importCandidate) []importDecision {
	results := make([]importDecision, len(candidates))
	for i := range results {
		results[i] = importDecision{kind: importDecisionUnverified, reason: "unverified"}
	}
	ctx, cancel := context.WithTimeout(ctx, m.importValidationTotalTimeout)
	defer cancel()
	var wait sync.WaitGroup
	semaphore := make(chan struct{}, m.importValidationConcurrency)
	for i := range candidates {
		if candidates[i].metadata == nil || candidates[i].duplicate {
			continue
		}
		credentials, err := parseAccountCredentials(mustJSON(candidates[i].metadata.Raw))
		if err != nil {
			continue
		}
		wait.Add(1)
		go func(index int, candidate importCandidate, credentials accountCredentials) {
			defer wait.Done()
			select {
			case semaphore <- struct{}{}:
				defer func() { <-semaphore }()
			case <-ctx.Done():
				results[index] = importDecision{kind: importDecisionUnverified, reason: "unverified"}
				return
			}
			itemCtx, itemCancel := context.WithTimeout(ctx, m.importValidationTimeout)
			defer itemCancel()
			results[index] = m.evaluateImport(itemCtx, candidate, credentials)
		}(i, candidates[i], credentials)
	}
	wait.Wait()
	return results
}

func (m *Manager) evaluateImport(ctx context.Context, candidate importCandidate, credentials accountCredentials) importDecision {
	if candidate.existing != nil {
		return m.evaluateExistingImport(ctx, *candidate.existing, *candidate.metadata, credentials)
	}
	return m.evaluateNewImport(ctx, credentials)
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

func (m *Manager) applyImportCandidate(ctx context.Context, candidate importCandidate, decision importDecision, label string) ImportExportEntry {
	entry := candidate.entry
	if candidate.metadata == nil || candidate.duplicate {
		return entry
	}
	switch decision.kind {
	case importDecisionFailed:
		entry.Status, entry.Reason, entry.Warning = "failed", decision.reason, ""
		return entry
	case importDecisionAlreadyPresent:
		if candidate.existing == nil {
			entry.Status, entry.Reason, entry.Warning = "failed", "unverified", ""
			return entry
		}
		entry.ID = candidate.existing.ID
		entry.Status, entry.Reason, entry.Warning = "failed", "already_present", ""
		return entry
	case importDecisionUnverified:
		if candidate.existing != nil {
			entry.Status, entry.Reason, entry.Warning = "failed", "unverified", ""
			return entry
		}
		return m.saveImportedCandidate(ctx, candidate, nil, "unverified", label)
	case importDecisionValid:
		return m.saveImportedCandidate(ctx, candidate, decision.rawOverride, "", label)
	default:
		entry.Status, entry.Reason, entry.Warning = "failed", "unverified", ""
		return entry
	}
}

func (m *Manager) saveImportedCandidate(ctx context.Context, candidate importCandidate, rawOverride map[string]any, warning, label string) ImportExportEntry {
	entry := candidate.entry
	// A successful validation may already have rotated the refresh token. The
	// save must finish even if the caller's request was cancelled, otherwise the
	// rotated token is lost and so is the account.
	account, updated, err := m.saveImportedAccount(
		context.WithoutCancel(ctx), *candidate.metadata, rawOverride, candidate.legacy, label, nil,
		candidate.expectedExistingID(), nil,
	)
	if err != nil {
		if errors.Is(err, errImportAccountChanged) {
			entry.Status, entry.Reason, entry.Warning = "failed", "unverified", ""
			return entry
		}
		entry.Status, entry.Reason, entry.Warning = "failed", "save_failed", ""
		return entry
	}
	entry.ID = account.ID
	entry.Status = "imported"
	if updated {
		entry.Status = "updated"
	}
	if warning != "" {
		entry.Warning = warning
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
