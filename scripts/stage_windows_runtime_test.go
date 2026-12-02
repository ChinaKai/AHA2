//go:build !windows

package scripts

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestStageWindowsRuntimeManifestLineEndings(t *testing.T) {
	bash := requireZipExtractorTools(t)
	stager := filepath.Join(repoRoot(t), "scripts", "stage-windows-runtime.sh")
	dir := t.TempDir()
	bin := makeZipToolBase(t, dir)
	// Use real file operations and ZIP extraction. Keep network access and
	// machine-specific signature tools out of this fixture's PATH.
	for _, name := range []string{"awk", "bash", "cp", "cut", "dirname", "du", "head", "mkdir", "mv", "sha256sum", "unzip"} {
		tool, err := exec.LookPath(name)
		if err != nil {
			t.Skipf("%s is not available: %v", name, err)
		}
		if err := os.Symlink(tool, filepath.Join(bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	writeExecutableScript(t, filepath.Join(bin, "curl"), `#!/bin/sh
[ "$1" = -fsSL ] && [ "$4" = -o ] || exit 1
cat "$FIXTURE_SUMS" > "$5"
`)
	writeExecutableScript(t, filepath.Join(bin, "npm"), `#!/bin/sh
[ "$1" = install ] || exit 1
mkdir -p node_modules/playwright
printf '{}\n' > node_modules/playwright/package.json
`)

	// A non-pinned fixture version lets the real stager check the ZIP hash
	// against our local checksum file and extract both required members.
	const prefix = "node-v1.2.3-win-x64"
	var archive bytes.Buffer
	zw := zip.NewWriter(&archive)
	for name, content := range map[string]string{"node.exe": "MZ test executable", "LICENSE": "test license"} {
		entry, err := zw.Create(prefix + "/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := entry.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	archiveName := prefix + ".zip"
	writeFile := func(t *testing.T, path string, content []byte) {
		t.Helper()
		if err := os.WriteFile(path, content, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(t, filepath.Join(dir, archiveName), archive.Bytes())
	sums := filepath.Join(dir, "fixture-sums")
	writeFile(t, sums, fmt.Appendf(nil, "%x  %s\n", sha256.Sum256(archive.Bytes()), archiveName))

	for _, tc := range []struct {
		name    string
		newline string
		missing bool
	}{
		{name: "LF", newline: "\n"},
		{name: "CRLF", newline: "\r\n"},
		{name: "CRLF missing source", newline: "\r\n", missing: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := t.TempDir()
			src := filepath.Join(repo, "browser-host")
			if err := os.Mkdir(src, 0o755); err != nil {
				t.Fatal(err)
			}
			files := map[string]string{"host.mjs": "export {}\n", "README with spaces.md": "browser host\n"}
			writeFile(t, filepath.Join(src, "runtime-files.txt"), []byte("host.mjs"+tc.newline+"README with spaces.md"+tc.newline))
			for name, content := range files {
				if name == "host.mjs" || !tc.missing {
					writeFile(t, filepath.Join(src, name), []byte(content))
				}
			}
			output := filepath.Join(repo, "package")
			cmd := exec.Command(bash, stager, "--repo-dir", repo, "--output-dir", output)
			cmd.Env = append(zipExtractorEnv(dir, bin),
				"AHA2_NODE_RUNTIME_VERSION=1.2.3",
				"AHA2_NODE_RUNTIME_CACHE="+dir,
				"FIXTURE_SUMS="+sums,
			)
			log, err := cmd.CombinedOutput()
			if tc.missing {
				sourceDir, pathErr := filepath.EvalSymlinks(src)
				if pathErr != nil {
					t.Fatal(pathErr)
				}
				want := "Browser host source is missing: " + filepath.Join(sourceDir, "README with spaces.md") + "\n"
				if err == nil || !strings.Contains(string(log), want) {
					t.Fatalf("expected failure for the missing source, got %v:\n%s", err, log)
				}
				return
			}
			if err != nil {
				t.Fatalf("staging failed: %v\n%s", err, log)
			}
			for name, want := range files {
				got, err := os.ReadFile(filepath.Join(output, "browser-host", name))
				if err != nil || string(got) != want {
					t.Errorf("staged %s = %q, %v, want %q", name, got, err, want)
				}
			}
		})
	}
}
