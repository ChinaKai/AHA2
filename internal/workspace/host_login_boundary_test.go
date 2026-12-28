package workspace

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestServiceHostProfileScope(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("USERPROFILE", root)
	for _, p := range []struct{ provider, key string }{{"codex", "CODEX_HOME"}, {"claude", "CLAUDE_CONFIG_DIR"}} {
		t.Run(p.provider, func(t *testing.T) {
			one, two := filepath.Join(root, "one"), filepath.Join(root, "two")
			for _, dir := range []string{one, two} {
				if err := os.MkdirAll(dir, 0700); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv(p.key, "")
			if !HostCLIHome(filepath.Join(root, "."+p.provider), p.provider) || HostCLIHome(one, p.provider) {
				t.Fatal("implicit home check")
			}
			for _, selected := range []string{one, two, one} {
				t.Setenv(p.key, selected)
				if HostCLIHome(one, p.provider) != (selected == one) || HostCLIHome(two, p.provider) != (selected == two) {
					t.Fatal("wrong protected home")
				}
			}
			if !HostCLIHome("relative", p.provider) || !HostCLIHome(one, "unsupported") {
				t.Fatal("unknown scope was accepted")
			}
			t.Setenv("HOME", "")
			t.Setenv("USERPROFILE", "")
			if !HostCLIHome(two, p.provider) {
				t.Fatal("missing service home accepted")
			}
		})
	}
}

func TestInteractiveHostUsesServiceEnvironment(t *testing.T) {
	switch runtime.GOOS {
	case "darwin":
		t.Setenv("SSH_CONNECTION", "synthetic")
		if InteractiveHost() {
			t.Fatal("remote shell treated as local desktop")
		}
		t.Setenv("SSH_CONNECTION", "")
		if !InteractiveHost() {
			t.Fatal("missing local desktop hint")
		}
	case "linux":
		// WSL and container hints are synthetic. They must not select a parent
		// OS, borrow a browser's desktop or redirect a profile to a remote task.
		for _, hint := range []string{"WSL_DISTRO_NAME", "container"} {
			t.Run(hint, func(t *testing.T) {
				t.Setenv(hint, "fixture")
				t.Setenv("DISPLAY", "")
				t.Setenv("WAYLAND_DISPLAY", "")
				if InteractiveHost() {
					t.Fatal("desktop inferred from environment type")
				}
				t.Setenv("WAYLAND_DISPLAY", "synthetic")
				if !InteractiveHost() {
					t.Fatal("service display ignored")
				}
			})
		}
	default:
		t.Skip("no real desktop probe in an isolated test")
	}
}
