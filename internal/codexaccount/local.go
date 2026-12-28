package codexaccount

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/ChinaKai/AHA2/internal/domain"
)

var ErrLocalChanged = errors.New("local Codex login unavailable or changed")

// Only the file-backed ChatGPT login is identifiable here. Never select
// by a display name, rotate the host's refresh token or write its profile.
func localCredentials() (accountCredentials, string) {
	dir := os.Getenv("CODEX_HOME")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return accountCredentials{}, ""
		}
		dir = filepath.Join(home, ".codex")
	}
	return profileCredentials(dir)
}

func profileCredentials(dir string) (accountCredentials, string) {
	path := filepath.Join(dir, "auth.json")
	const limit = 1 << 20
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > limit {
		return accountCredentials{}, ""
	}
	f, err := os.Open(path)
	if err != nil {
		return accountCredentials{}, ""
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || len(data) > limit {
		return accountCredentials{}, ""
	}
	c, err := parseAccountCredentials(data)
	if err != nil || c.AccountID == "" {
		return accountCredentials{}, ""
	}
	if mode := stringClaim(c.Raw, "auth_mode"); (mode != "" && mode != "chatgpt") || stringClaim(c.Raw, "OPENAI_API_KEY") != "" {
		return accountCredentials{}, ""
	}
	meta, err := parseAuthObject(c.Raw)
	if err != nil || meta.AccountID != c.AccountID {
		return accountCredentials{}, ""
	}
	claims := jwtClaims(c.AccessToken)
	auth, _ := claims["https://api.openai.com/auth"].(map[string]any)
	if id := stringClaim(auth, "chatgpt_account_id", "account_id"); id != "" && id != c.AccountID {
		return accountCredentials{}, ""
	}
	if email := stringClaim(claims, "email"); email != "" && !strings.EqualFold(email, meta.Email) {
		return accountCredentials{}, ""
	}
	c.RefreshToken = ""
	return c, meta.Email
}

func matchesLocal(a domain.CodexAccount, c accountCredentials, email string) bool {
	return a.AccountID != "" && a.AccountID == c.AccountID && email != "" && strings.EqualFold(a.Email, email)
}

func LocalAccountID(items []domain.CodexAccount) string {
	if len(items) == 0 {
		return ""
	}
	c, email := localCredentials()
	var id string
	for _, item := range items {
		if matchesLocal(item, c, email) {
			if id != "" {
				return ""
			}
			id = item.ID
		}
	}
	return id
}
