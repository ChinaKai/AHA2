package scripts

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// These tests pin the contract between the three pieces that make a Windows
// package deployable: scripts/build-windows-package.sh writes the manifest,
// scripts/build-windows-installer.ps1 installs exactly the files the manifest
// names, and the Release workflow publishes the official PackageDir layout.
// They are static checks so they run on Linux CI, where Inno Setup and the
// Windows toolchain are unavailable.

func readRepoFile(t *testing.T, root, relative string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(relative)))
	if err != nil {
		t.Fatalf("read %s: %v", relative, err)
	}
	return string(data)
}

func TestInstallerInstallsPackageManifest(t *testing.T) {
	root := repoRoot(t)
	iss := readRepoFile(t, root, "installer/windows/AHA2.iss")

	// The manifest must be an explicit, overridable source so the Release job
	// can point at the package it just built.
	if !strings.Contains(iss, `#ifndef SourceManifest`) ||
		!strings.Contains(iss, `#define SourceManifest "..\..\dist\release-manifest.json"`) {
		t.Error("AHA2.iss must define an overridable SourceManifest defaulting to dist\\release-manifest.json")
	}
	manifestLine := regexp.MustCompile(`Source:\s*"\{#SourceManifest\}"\s*;\s*DestDir:\s*"\{app\}"\s*;\s*DestName:\s*"release-manifest\.json"`)
	if !manifestLine.MatchString(iss) {
		t.Error("AHA2.iss must install the package manifest byte-for-byte as {app}\\release-manifest.json")
	}
	if regexp.MustCompile(`SourceManifest[^\n]*Flags:[^\n]*(deleteafterinstall|replacesameversion)`).MatchString(iss) {
		t.Error("the installed release manifest must not be rewritten by installer flags")
	}

	// Fixed mapping the deploy script verifies: each manifest path must land
	// on the documented install path with its basename unchanged.
	for _, want := range []string{
		`Source: "{#SourceExe}"; DestDir: "{app}"; DestName: "aha2.exe"`,
		`Source: "{#SourceTrayExe}"; DestDir: "{app}"; DestName: "aha2-tray.exe"`,
		`Source: "{#SourceBrowserHost}\*"; DestDir: "{app}\browser-host"`,
		`Source: "{#SourceNodeExe}"; DestDir: "{app}\node"; DestName: "node.exe"`,
		`Source: "{#SourceNodeLicense}"; DestDir: "{app}\node"; DestName: "LICENSE"`,
		`Source: "{#SourceFeishuPlugin}"; DestDir: "{code:SelectedDataDir}\plugins\channels\feishu"; DestName: "aha2-channel-feishu.exe"`,
		`Source: "{#SourceFeishuManifest}"; DestDir: "{code:SelectedDataDir}\plugins\channels\feishu"; DestName: "plugin.json"`,
	} {
		if !strings.Contains(iss, want) {
			t.Errorf("installer mapping is missing: %s", want)
		}
	}
}

func TestInstallerBuilderValidatesPackageManifest(t *testing.T) {
	root := repoRoot(t)
	builder := readRepoFile(t, root, "scripts/build-windows-installer.ps1")

	if !strings.Contains(builder, `[string]$InputManifest = ""`) {
		t.Error("build-windows-installer.ps1 must accept -InputManifest")
	}
	if !strings.Contains(builder, `Join-Path $repo "dist\release-manifest.json"`) {
		t.Error("build-windows-installer.ps1 must default -InputManifest to dist\\release-manifest.json")
	}
	for _, contract := range []string{
		"Release manifest not found",
		`"/DSourceManifest=$manifestInputPath"`,
		"verify-windows-package.mjs",
		"--expected-commit",
		"--browser-host",
		"Expected commit is required",
		"Node.js is required",
		"Windows package verification failed",
	} {
		if !strings.Contains(builder, contract) {
			t.Errorf("build-windows-installer.ps1 does not enforce: %s", contract)
		}
	}
	// The manifest's own commit must never be the source of the expected
	// commit; the builder derives it from the checkout or requires it.
	if !strings.Contains(builder, "rev-parse HEAD") {
		t.Error("build-windows-installer.ps1 must derive the expected commit from the checkout")
	}
	// Both installers must receive the same manifest path in the workflow; the
	// builder itself must never regenerate or edit it.
	if strings.Contains(builder, "Set-Content") || strings.Contains(builder, "Out-File") {
		t.Error("build-windows-installer.ps1 must not rewrite the release manifest")
	}
}

func TestReleaseWorkflowPublishesPackageLayout(t *testing.T) {
	root := repoRoot(t)
	workflow := readRepoFile(t, root, ".github/workflows/release.yml")

	packageProbe := strings.Index(workflow, "build-windows-package.sh")
	installerProbe := strings.Index(workflow, "build-windows-installer.ps1")
	if packageProbe < 0 || installerProbe < 0 || packageProbe > installerProbe {
		t.Fatal("Release workflow must build the Windows package before the installers")
	}
	if !strings.Contains(workflow, `--output-dir dist/package`) {
		t.Error("Release workflow must build the package into dist/package")
	}
	for _, flag := range []string{"-InputManifest", "-ExpectedCommit"} {
		if got := strings.Count(workflow, flag); got < 1 {
			t.Errorf("Release workflow must pass %s to the installer build, got %d", flag, got)
		}
	}
	for _, contract := range []string{
		"assemble-windows-package.py",
		"--package-dir",
		"--installer-dir",
		"AHA2-Windows-Package-x64.zip",
		"release-assets/*",
		`test "$(find dist -maxdepth 1 -type f | wc -l)" -eq 10`,
		"verify-windows-package-archive.py",
		`--commit "$GITHUB_SHA"`,
	} {
		if !strings.Contains(workflow, contract) {
			t.Errorf("Release workflow is missing the package layout contract: %s", contract)
		}
	}
	// The machine-level installer was retired; the workflow must neither build
	// it nor publish it.
	if strings.Contains(workflow, "AHA2-Setup-x64.exe") {
		t.Error("Release workflow still references the retired machine-level installer")
	}
	// The layout itself lives in the shared assembler: it must place the
	// per-user installer under installer/ and the whole package under dist/.
	assembler := readRepoFile(t, root, "scripts/assemble-windows-package.py")
	for _, contract := range []string{
		`"AHA2-Setup-User-x64.exe"`,
		`"release-manifest.json"`,
		`add_tree(archive, package_dir, "dist")`,
		`f"installer/{name}"`,
	} {
		if !strings.Contains(assembler, contract) {
			t.Errorf("assemble-windows-package.py is missing the package layout contract: %s", contract)
		}
	}
	if strings.Contains(assembler, `"AHA2-Setup-x64.exe"`) {
		t.Error("assemble-windows-package.py still requires the retired machine-level installer")
	}
	// The archive carries the same installer that is also released on its own;
	// both the staging copy and the publish manifest must name it explicitly.
	// A bare count is not enough on its own, so pin the two lines as well.
	for _, line := range []string{
		`Copy-Item -Path "dist\installer\AHA2-Setup-User-x64.exe" -Destination "release-assets" -Force`,
		`AHA2-Setup-User-x64.exe \`,
	} {
		if !strings.Contains(workflow, line) {
			t.Errorf("Release workflow is missing the standalone user installer line: %s", line)
		}
	}
	if got := strings.Count(workflow, "AHA2-Setup-User-x64.exe"); got < 3 {
		t.Errorf("Release workflow must name the user installer in the archive comment, the staging copy and the publish manifest, got %d", got)
	}
	if !strings.Contains(workflow, `-OutputDir (Join-Path $PWD "dist\installer")`) {
		t.Error("Release workflow must write the Windows installer to dist\\installer")
	}
	for _, contract := range []string{
		`bash scripts/build-feishu-plugin.sh "linux/${{ matrix.goarch }}"`,
		`bash scripts/build-linux-user-package.sh`,
		`--feishu-plugin "dist/package-input/plugins/feishu/linux-${{ matrix.goarch }}/aha2-channel-feishu"`,
		`--feishu-manifest "dist/package-input/plugins/feishu/linux-${{ matrix.goarch }}/plugin.json"`,
		`AHA2-linux-amd64.tar.gz`,
		`AHA2-linux-arm64.tar.gz`,
		`bash scripts/build-feishu-plugin.sh "darwin/${{ matrix.goarch }}"`,
		`bash scripts/build-macos-user-package.sh`,
		`--feishu-plugin "dist/package-input/plugins/feishu/darwin-${{ matrix.goarch }}/aha2-channel-feishu"`,
		`--feishu-manifest "dist/package-input/plugins/feishu/darwin-${{ matrix.goarch }}/plugin.json"`,
		`AHA2-macos-amd64.tar.gz`,
		`AHA2-macos-arm64.tar.gz`,
	} {
		if !strings.Contains(workflow, contract) {
			t.Errorf("Release workflow is missing cross-platform Feishu plugin contract: %s", contract)
		}
	}
	for _, retired := range []string{
		"build-linux-packages.sh",
		"build-macos-packages.sh",
		`aha2_${version}_amd64.deb`,
		`aha2-${version}-1.x86_64.rpm`,
		`AHA2-macos-amd64.pkg`,
		`AHA2-macos-arm64.pkg`,
	} {
		if strings.Contains(workflow, retired) {
			t.Errorf("Release workflow still references retired Linux/macOS system-level packaging: %s", retired)
		}
	}
}

func TestReleaseWorkflowPublishesRenderedNotes(t *testing.T) {
	workflow := readRepoFile(t, repoRoot(t), ".github/workflows/release.yml")
	if strings.Contains(workflow, "--generate-notes") {
		t.Error("Release workflow must not publish GitHub-generated notes")
	}
	var release struct {
		Jobs map[string]struct {
			Steps []struct {
				Uses string
				Run  string
				With struct {
					FetchDepth *int `yaml:"fetch-depth"`
					FetchTags  bool `yaml:"fetch-tags"`
				}
			}
		}
	}
	if err := yaml.Unmarshal([]byte(workflow), &release); err != nil {
		t.Fatalf("parse release workflow: %v", err)
	}
	checkoutReady := false
	for _, step := range release.Jobs["publish-release"].Steps {
		if step.Uses == "actions/checkout@v5" {
			checkoutReady = step.With.FetchDepth != nil && *step.With.FetchDepth == 0 && step.With.FetchTags
		}
		publish := strings.Index(step.Run, `gh release create "${GITHUB_REF_NAME}" dist/* --verify-tag --notes-file "$notes" --title "AHA2 ${GITHUB_REF_NAME}"`)
		if publish < 0 {
			continue
		}
		if !checkoutReady {
			t.Error("publish-release must check out with fetch-depth: 0 and fetch-tags: true before publishing")
		}
		fetch := strings.Index(step.Run, `git fetch --force --no-tags origin "$tag_ref:$tag_ref"`)
		render := strings.Index(step.Run, `python3 scripts/build-release-notes.py "${GITHUB_REF_NAME}" > "$notes"`)
		guard := strings.Index(step.Run, `test -s "$notes"`)
		if fetch < 0 || fetch >= render || render >= guard || guard >= publish {
			t.Error("publish-release must fetch the tag, render notes and check test -s before gh release create")
		}
		return
	}
	t.Error("publish-release must pass rendered notes to gh release create")
}

func TestReleaseWorkflowRetiredPackageCheckAllowsSyncRPMs(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("find-based publish-release check runs on Linux CI")
	}
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash is not available")
	}
	root := repoRoot(t)
	workflow := readRepoFile(t, root, ".github/workflows/release.yml")

	checkRe := regexp.MustCompile(`(?m)^[ \t]*(if find dist -maxdepth 1 -type f[^\n]*AHA2-macos-\*\.pkg[^\n]*\n[ \t]*echo [^\n]*\n[ \t]*exit 1\n[ \t]*fi)$`)
	match := checkRe.FindStringSubmatch(workflow)
	if len(match) < 2 {
		t.Fatal("could not locate retired-package find check in .github/workflows/release.yml")
	}
	checkSnippet := "set -euo pipefail\n" + match[1] + "\n"

	validAssets := []string{
		"AHA2-Setup-User-x64.exe",
		"AHA2-Windows-Package-x64.zip",
		"AHA2-linux-amd64.tar.gz",
		"AHA2-linux-arm64.tar.gz",
		"AHA2-macos-amd64.tar.gz",
		"AHA2-macos-arm64.tar.gz",
		"aha2-sync_1.2.3_amd64.deb",
		"aha2-sync_1.2.3_arm64.deb",
		"aha2-sync-1.2.3-1.x86_64.rpm",
		"aha2-sync-1.2.3-1.aarch64.rpm",
	}

	runCheck := func(extraAssets ...string) ([]byte, error) {
		dir := t.TempDir()
		distDir := filepath.Join(dir, "dist")
		if err := os.MkdirAll(distDir, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, name := range append(append([]string{}, validAssets...), extraAssets...) {
			if err := os.WriteFile(filepath.Join(distDir, name), []byte("stub"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		cmd := exec.Command(bash, "-c", checkSnippet)
		cmd.Dir = dir
		return cmd.CombinedOutput()
	}

	if out, err := runCheck(); err != nil {
		t.Fatalf("retired-package check rejected valid 10 release assets (including aha2-sync RPMs): %v\n%s", err, out)
	}

	for _, retired := range []string{
		"aha2-1.2.3-1.x86_64.rpm",
		"aha2-1.2.3-1.aarch64.rpm",
		"aha2_1.2.3_amd64.deb",
		"AHA2-macos-amd64.pkg",
	} {
		if out, err := runCheck(retired); err == nil {
			t.Errorf("retired-package check must reject %s, but succeeded:\n%s", retired, out)
		}
	}
}

func TestManifestRequiredScopeMatchesInstallerMapping(t *testing.T) {
	root := repoRoot(t)
	scope := readRepoFile(t, root, "scripts/windows-package-scope.json")
	manifest := readRepoFile(t, root, "scripts/release-manifest.mjs")
	archiveVerifier := readRepoFile(t, root, "scripts/verify-windows-package-archive.py")

	// One scope file is consumed by the manifest generator, the installer
	// verifier and the Release archive checker, so the three cannot drift.
	if !strings.Contains(manifest, "windows-package-scope.json") {
		t.Error("release-manifest.mjs must load the shared windows-package-scope.json")
	}
	if !strings.Contains(archiveVerifier, "windows-package-scope.json") {
		t.Error("verify-windows-package-archive.py must load the shared windows-package-scope.json")
	}
	for _, path := range []string{
		"aha2-windows-amd64.exe",
		"aha2-tray-windows-amd64.exe",
		"plugins/feishu/windows-amd64/aha2-channel-feishu.exe",
		"plugins/feishu/windows-amd64/plugin.json",
		"browser-host/host.mjs",
		"browser-host/server.mjs",
		"browser-host/tabs.mjs",
		"browser-host/lock.mjs",
		"browser-host/package.json",
		"browser-host/node_modules/playwright/package.json",
		"node/node.exe",
		"node/LICENSE",
	} {
		if !strings.Contains(scope, `"`+path+`"`) {
			t.Errorf("windows-package-scope.json required files are missing %s", path)
		}
	}
	if !strings.Contains(scope, `"browser-host/"`) {
		t.Error(`package path scope is missing prefix "browser-host/"`)
	}
	// Inno Setup copies exactly two files into {app}\node; a node/ prefix
	// would let the manifest claim files the installer never writes.
	if strings.Contains(scope, `"node/"`) {
		t.Error(`package path scope must not grant a "node/" prefix`)
	}
	for _, exact := range []string{`"node/node.exe"`, `"node/LICENSE"`} {
		if !strings.Contains(scope, exact) {
			t.Errorf("package path scope is missing exact node file %s", exact)
		}
	}
}

func TestDeploymentDocsDescribePackageLayout(t *testing.T) {
	root := repoRoot(t)
	docs := readRepoFile(t, root, "docs/deployment.md")

	for _, contract := range []string{
		"AHA2-Windows-Package-x64.zip",
		`<PackageDir>\installer\AHA2-Setup-User-x64.exe`,
		`<PackageDir>\dist\release-manifest.json`,
		`{app}\release-manifest.json`,
		"-InputManifest",
		"-ExpectedCommit",
		"verify-windows-package.mjs",
		"verify-windows-package-archive.py",
		"windows-package-scope.json",
		`{app}\browser-host`,
		`{app}\node`,
		`plugins\channels\feishu`,
	} {
		if !strings.Contains(docs, contract) {
			t.Errorf("docs/deployment.md is missing the package layout contract: %s", contract)
		}
	}
}
