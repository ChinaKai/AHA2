//go:build !windows

package agyaccount

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

const localCredentialWriteSupported = false

func writeLocalToken([]byte) error { return ErrLocalSwitchUnsupported }

// readLocalToken reads the login agy stores for the AHA server user on
// Linux and macOS. Windows uses Credential Manager instead.
func readLocalToken() ([]byte, error) {
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return nil, ErrLocalUnavailable
	}
	path := filepath.Join(home, ".gemini", "antigravity-cli", "antigravity-oauth-token")
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrLocalUnavailable
	}
	if err != nil || !info.Mode().IsRegular() || info.Size() > int64(MaxTokenBytes) {
		return nil, ErrLocalRead
	}
	return readTokenFile(path)
}
