package workspace

import (
	"os"
	"path/filepath"
	"strings"
)

// HostCLIHome protects the implicit and explicit user defaults, including a
// directory that is selected after a managed run started.
func HostCLIHome(dir, provider string) bool {
	var key string
	switch provider {
	case "codex":
		key = "CODEX_HOME"
	case "claude":
		key = "CLAUDE_CONFIG_DIR"
	default:
		return true
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" || !filepath.IsAbs(dir) {
		return true
	}
	info, err := os.Lstat(dir)
	if err == nil && !info.IsDir() {
		return true
	}
	if err != nil && !os.IsNotExist(err) {
		return true
	}
	for _, candidate := range []string{filepath.Join(home, "."+provider), os.Getenv(key)} {
		if candidate == "" {
			continue
		}
		abs, err := filepath.Abs(candidate)
		if err != nil || strings.EqualFold(filepath.Clean(dir), abs) {
			return true
		}
		if other, err := os.Stat(abs); err == nil && info != nil && os.SameFile(info, other) {
			return true
		}
	}
	return false
}
