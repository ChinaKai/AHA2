package claudeaccount

import (
	"os"
	"path/filepath"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// Claude subscription tokens are opaque. A label or an old .claude.json
// email cannot establish whose credential is currently in the CLI file.
func (m *Manager) localCredential() (oauthCredential, error) {
	dir := os.Getenv("CLAUDE_CONFIG_DIR")
	if dir == "" {
		home, err := m.home()
		if err != nil {
			return oauthCredential{}, ErrLocalUnavailable
		}
		dir = filepath.Join(home, ".claude")
	}
	raw, err := readCredential(filepath.Join(dir, credentialName))
	if err != nil {
		return oauthCredential{}, ErrLocalUnavailable
	}
	return parseCredential(raw)
}

func (m *Manager) LocalAccountID(items []domain.ClaudeAccount) string {
	if len(items) == 0 {
		return ""
	}
	local, err := m.localCredential()
	if err != nil {
		return ""
	}
	var id string
	for _, item := range items {
		if !item.CredentialConfigured {
			continue
		}
		raw, ok := m.secrets.ClaudeCredential(item.CredentialRef)
		if !ok {
			continue
		}
		saved, err := parseCredential(raw)
		if err == nil && saved.AccessToken == local.AccessToken {
			if id != "" {
				return ""
			}
			id = item.ID
		}
	}
	return id
}
