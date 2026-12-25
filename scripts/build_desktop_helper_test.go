//go:build linux && amd64

package scripts

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Never consult the developer's real cache or run a compiler in these tests.
func TestDesktopHelperCrossBuildSelection(t *testing.T) {
	root := repoRoot(t)
	for _, tc := range []struct {
		name, config, want   string
		cache, corrupt, fail bool
	}{
		{name: "no toolchain", want: "on-demand desktop compilation"},
		{name: "empty cache", cache: true, want: "Missing desktop helper archive", fail: true},
		{name: "bad digest", cache: true, corrupt: true, want: "FAILED", fail: true},
		{name: "explicit overrides cache", cache: true, config: "AHA2_ROSLYN_CSC=/missing", want: "Set both", fail: true},
		{name: "empty explicit value", config: "AHA2_NET48_REFS=", want: "Set both", fail: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			desktop := filepath.Join(dir, "internal", "desktop")
			if err := os.MkdirAll(desktop, 0o700); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"native.cs", "foreground_native.cs", "native_targets.cs", "native_preview.cs", "native_worker.cs"} {
				if err := os.Symlink(filepath.Join(root, "internal", "desktop", name), filepath.Join(desktop, name)); err != nil {
					t.Fatal(err)
				}
			}
			cache := filepath.Join(dir, ".cache", "aha2-desktop-helper")
			if tc.cache {
				if err := os.MkdirAll(cache, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if tc.corrupt {
				if err := os.WriteFile(filepath.Join(cache, "dotnet-sdk-8.0.408-linux-x64.tar.gz"), []byte("invalid"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			cmd := exec.Command("bash", filepath.Join(root, "scripts", "build-desktop-helper.sh"), "--if-available")
			cmd.Dir = dir
			cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "TMPDIR=" + os.TempDir(), "LC_ALL=C"}
			if tc.config != "" {
				cmd.Env = append(cmd.Env, tc.config)
			}
			out, err := cmd.CombinedOutput()
			if (err != nil) != tc.fail || !strings.Contains(string(out), tc.want) {
				t.Fatalf("expected %q, fail=%v, got %v: %s", tc.want, tc.fail, err, out)
			}
			if _, err := os.Lstat(filepath.Join(desktop, "native_readonly.dll")); !os.IsNotExist(err) {
				t.Fatalf("unexpected desktop assembly or stat error: %v", err)
			}
		})
	}
}
