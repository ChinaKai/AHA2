package agyaccount

import (
	"context"
	"encoding/json"
	"strings"
	"time"
)

// PortableCredential keeps only the fields used for native authentication.
// The refresh value is for in-memory collision checks only.
func PortableCredential(raw, email, label string) (string, time.Time, string, error) {
	identity, err := parseToken([]byte(raw))
	if err != nil || identity.email != normalizeEmail(email) {
		return "", time.Time{}, "", ErrInvalidToken
	}
	var value struct {
		Method string `json:"auth_method"`
		Email  string `json:"id_token_email"`
		Token  struct {
			Access  string `json:"access_token"`
			Refresh string `json:"refresh_token"`
			Type    string `json:"token_type"`
			Expiry  string `json:"expiry"`
		} `json:"token"`
	}
	if json.Unmarshal([]byte(raw), &value) != nil {
		return "", time.Time{}, "", ErrInvalidToken
	}
	for _, secret := range []string{value.Token.Access, value.Token.Refresh} {
		if secret == "" || strings.ContainsAny(secret, " \t\r\n\x00") || strings.Contains(label, secret) || strings.Contains(email, secret) {
			return "", time.Time{}, "", ErrInvalidToken
		}
	}
	value.Email = identity.email
	data, err := json.Marshal(value)
	return string(data), identity.expiry, value.Token.Refresh, err
}

// LockSync serializes a remote mutation with imports and running Turns.
// A busy account can be retried without delaying unrelated sync objects.
func (m *Manager) LockSync(ctx context.Context, id, email string) (func(), error) {
	release, err := m.lockAccount(ctx, "import:"+normalizeEmail(email), false)
	if err != nil {
		return nil, err
	}
	unlock, err := m.lockAccount(ctx, id, false)
	if err != nil {
		release()
		return nil, err
	}
	return func() { unlock(); release() }, nil
}
