package codexaccount

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// Import validation is deliberately bounded: a bulk import must never pin an
// HTTP handler while it probes every entry against the upstream service. The
// defaults are fixed; tests can inject smaller values through the Manager.
const (
	defaultImportValidationConcurrency  = 6
	defaultImportValidationTimeout      = 10 * time.Second
	defaultImportValidationTotalTimeout = 75 * time.Second
)

type importDecisionKind int

const (
	// importDecisionValid means the credentials are proven usable and may be
	// written (a new account, or a verified overwrite of a broken account).
	importDecisionValid importDecisionKind = iota
	// importDecisionUnverified means the service could not be reached. The
	// credentials may or may not work; callers must not silently treat this as
	// success or overwrite an existing account.
	importDecisionUnverified
	// importDecisionFailed means the service definitively rejected the
	// credentials. Nothing is written.
	importDecisionFailed
	// importDecisionAlreadyPresent means the matched existing account still has
	// working local credentials, so the import must not overwrite it.
	importDecisionAlreadyPresent
)

type importDecision struct {
	kind        importDecisionKind
	reason      string
	rawOverride map[string]any
	accountID   string
}

// evaluateNewImport keeps the existing new-account behavior: an unexpired
// access token that answers usage is enough; otherwise a refresh must succeed.
func (m *Manager) evaluateNewImport(ctx context.Context, credentials accountCredentials) importDecision {
	if strings.TrimSpace(credentials.AccessToken) == "" {
		return importDecision{kind: importDecisionUnverified, reason: "unverified"}
	}
	if !accessTokenExpired(credentials.AccessToken, time.Now()) {
		if _, _, err := m.fetchUsage(ctx, m.httpClient, credentials); err == nil {
			return importDecision{kind: importDecisionValid, rawOverride: credentials.Raw, accountID: credentials.AccountID}
		} else if statusCode(err) != http.StatusUnauthorized {
			return importDecision{kind: importDecisionUnverified, reason: "unverified"}
		}
	}
	decision := m.decisionFromRefresh(ctx, m.httpClient, credentials)
	if decision.kind != importDecisionValid {
		return decision
	}
	// The refresh response is authoritative. If it names a different account
	// than the file declared, this row is not the new account it claims to be;
	// creating it would duplicate (and later shadow) the real account. Refuse
	// instead of writing under a stale identity.
	if declared := strings.TrimSpace(credentials.AccountID); declared != "" && decision.accountID != "" && decision.accountID != declared {
		return importDecision{kind: importDecisionFailed, reason: "identity_mismatch"}
	}
	return decision
}

// evaluateExistingImport refuses to touch a working account. It first checks the
// account's own stored credentials through the account's configured client
// (proxy included). Only when those are missing, unreadable or definitively dead
// may the imported credential replace them, and then only after a successful
// refresh proves it usable.
func (m *Manager) evaluateExistingImport(
	ctx context.Context,
	existing domain.CodexAccount,
	metadata parsedAuth,
	imported accountCredentials,
) importDecision {
	// The local probe may rotate the stored refresh token, so it must own the
	// same per-account lock the background usage poller uses. Otherwise both
	// sides can present the same refresh token upstream and invalidate the
	// whole token family.
	client, decision, localDead := m.evaluateLocalCredential(ctx, existing)
	if !localDead {
		return decision
	}
	if strings.TrimSpace(imported.RefreshToken) == "" {
		return importDecision{kind: importDecisionFailed, reason: "refresh_failed"}
	}
	decision = m.decisionFromRefresh(ctx, client, imported)
	if decision.kind != importDecisionValid {
		return decision
	}
	// A refresh returns the authoritative identity. Refuse to rewrite account A
	// into account B; an empty file account_id is a legacy record we may fill in.
	if metadata.AccountID != "" && decision.accountID != "" && decision.accountID != metadata.AccountID {
		return importDecision{kind: importDecisionFailed, reason: "identity_mismatch"}
	}
	return decision
}

// evaluateLocalCredential holds the account lock for the whole local check,
// refresh and persist cycle. The returned client stays usable after the lock is
// released. localDead reports that the stored credential is definitively dead,
// so the caller may probe the imported credential instead.
func (m *Manager) evaluateLocalCredential(
	ctx context.Context,
	existing domain.CodexAccount,
) (client *http.Client, decision importDecision, localDead bool) {
	unlock := m.LockAccount(existing.ID)
	defer unlock()

	client, err := m.clientForAccount(ctx, existing)
	if err != nil {
		return nil, importDecision{kind: importDecisionUnverified, reason: "unverified"}, false
	}
	version := m.secrets.Revision(existing.CredentialRef)
	local, ok := m.localCredentials(existing)
	if !ok {
		return client, importDecision{}, true
	}
	switch _, _, usageErr := m.fetchUsage(ctx, client, local); {
	case usageErr == nil:
		return client, importDecision{kind: importDecisionAlreadyPresent}, false
	case statusCode(usageErr) == http.StatusUnauthorized:
		rotated, refreshErr := m.requestRefresh(ctx, client, local)
		if refreshErr == nil {
			normalized, _ := json.Marshal(rotated.Raw)
			if err := m.secrets.ReplaceIfVersion(existing.CredentialRef, version, string(normalized)); err != nil {
				return client, importDecision{kind: importDecisionFailed, reason: "save_failed"}, false
			}
			return client, importDecision{kind: importDecisionAlreadyPresent}, false
		}
		if !isDefinitiveRefreshFailure(refreshErr) {
			return client, importDecision{kind: importDecisionUnverified, reason: "unverified"}, false
		}
		// The local refresh token is definitively dead; the account is broken.
		return client, importDecision{}, true
	default:
		return client, importDecision{kind: importDecisionUnverified, reason: "unverified"}, false
	}
}

func (m *Manager) decisionFromRefresh(ctx context.Context, client *http.Client, credentials accountCredentials) importDecision {
	rotated, err := m.requestRefresh(ctx, client, credentials)
	if err == nil {
		return importDecision{kind: importDecisionValid, rawOverride: rotated.Raw, accountID: rotated.AccountID}
	}
	switch {
	case isInvalidRefreshTokenError(err):
		return importDecision{kind: importDecisionFailed, reason: "invalid_refresh_token"}
	case isDefinitiveRefreshFailure(err):
		return importDecision{kind: importDecisionFailed, reason: "refresh_failed"}
	default:
		return importDecision{kind: importDecisionUnverified, reason: "unverified"}
	}
}

func (m *Manager) localCredentials(account domain.CodexAccount) (accountCredentials, bool) {
	value, ok := m.secrets.Get(account.CredentialRef)
	if !ok || strings.TrimSpace(value) == "" {
		return accountCredentials{}, false
	}
	credentials, err := parseAccountCredentials([]byte(value))
	if err != nil {
		return accountCredentials{}, false
	}
	return credentials, true
}

func isDefinitiveRefreshFailure(err error) bool {
	code := statusCode(err)
	return code == http.StatusUnauthorized || code == http.StatusBadRequest
}

func accessTokenExpired(token string, now time.Time) bool {
	claims := jwtClaims(token)
	if len(claims) == 0 {
		return false
	}
	exp, ok := claims["exp"].(float64)
	if !ok || exp <= 0 {
		return false
	}
	return now.Unix() >= int64(exp)
}

func isInvalidRefreshTokenError(err error) bool {
	httpErr, ok := err.(*accountHTTPError)
	if !ok {
		return false
	}
	message := strings.ToLower(httpErr.message)
	return strings.Contains(message, "invalid_refresh_token") || strings.Contains(message, "invalid_grant")
}
