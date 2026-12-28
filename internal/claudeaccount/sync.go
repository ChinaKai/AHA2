package claudeaccount

import (
	"context"
	"encoding/json"
	"net/mail"
	"time"
)

// PortableCredential uses the same OAuth shape as a verified import. Never
// serialize the rest of a CLI profile. Refresh values stay inside the backend.
func PortableCredential(raw, email, label string) (string, time.Time, string, error) {
	oauth, err := parseCredential(raw)
	if err != nil || !validLabel(label) || !validLabel(email) || oauth.containsToken(email) || oauth.containsToken(label) {
		return "", time.Time{}, "", ErrInvalidCredential
	}
	if email != "" {
		addr, err := mail.ParseAddress(email)
		if err != nil || addr.Address != email {
			return "", time.Time{}, "", ErrInvalidCredential
		}
	}
	data, err := json.Marshal(struct {
		OAuth oauthCredential `json:"claudeAiOauth"`
	}{oauth})
	return string(data), time.UnixMilli(oauth.ExpiresAt).UTC(), oauth.RefreshToken, err
}

func (m *Manager) LockSync(ctx context.Context, id string) (func(), error) {
	select {
	case m.importGate <- struct{}{}:
	default:
		return nil, ErrInUse
	}
	unlock, err := m.lockAccount(ctx, id, false)
	if err != nil {
		<-m.importGate
		return nil, err
	}
	return func() { unlock(); <-m.importGate }, nil
}
