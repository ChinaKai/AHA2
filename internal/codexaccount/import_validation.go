package codexaccount

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"
)

// Import validation is deliberately bounded: a bulk import must never pin an
// HTTP handler while it probes every entry against the upstream service.
const (
	importValidationConcurrency  = 6
	importValidationTimeout      = 10 * time.Second
	importValidationTotalTimeout = 75 * time.Second
)

type validationOutcome int

const (
	// validationValid means the credentials answered the usage endpoint or a
	// refresh succeeded, so overwriting an existing account is safe.
	validationValid validationOutcome = iota
	// validationUnverified means we could not reach the service. The credentials
	// may or may not work; callers must not silently treat this as success.
	validationUnverified
	// validationFailed means the service definitively rejected the credentials.
	validationFailed
)

type credentialValidation struct {
	Outcome validationOutcome
	Reason  string
	// Credentials holds the credentials that should be persisted. A refresh
	// rotates the refresh token, so the rotated copy must be used, not the
	// snapshot from the import file.
	Credentials accountCredentials
	Raw         map[string]any
}

// validateImportedCredentials makes a bounded attempt to prove that the
// imported credentials are usable. It never writes to the secret store.
func (m *Manager) validateImportedCredentials(ctx context.Context, credentials accountCredentials) credentialValidation {
	if strings.TrimSpace(credentials.AccessToken) == "" {
		return credentialValidation{Outcome: validationUnverified, Reason: "unverified"}
	}
	if accessTokenExpired(credentials.AccessToken, time.Now()) {
		return m.validateByRefresh(ctx, credentials)
	}
	if _, _, err := m.fetchUsage(ctx, m.httpClient, credentials); err == nil {
		return credentialValidation{Outcome: validationValid, Credentials: credentials, Raw: credentials.Raw}
	} else if statusCode(err) == http.StatusUnauthorized {
		// The access token is stale; the refresh token is the deciding factor.
		return m.validateByRefresh(ctx, credentials)
	}
	return credentialValidation{Outcome: validationUnverified, Reason: "unverified"}
}

func (m *Manager) validateByRefresh(ctx context.Context, credentials accountCredentials) credentialValidation {
	refreshed, err := m.requestRefresh(ctx, m.httpClient, credentials)
	if err == nil {
		return credentialValidation{Outcome: validationValid, Credentials: refreshed, Raw: refreshed.Raw}
	}
	switch statusCode(err) {
	case http.StatusUnauthorized, http.StatusBadRequest:
		reason := "refresh_failed"
		if isInvalidRefreshTokenError(err) {
			reason = "invalid_refresh_token"
		}
		return credentialValidation{Outcome: validationFailed, Reason: reason}
	default:
		return credentialValidation{Outcome: validationUnverified, Reason: "unverified"}
	}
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
	var httpErr *accountHTTPError
	if !errors.As(err, &httpErr) {
		return false
	}
	message := strings.ToLower(httpErr.message)
	return strings.Contains(message, "invalid_refresh_token") || strings.Contains(message, "invalid_grant")
}
