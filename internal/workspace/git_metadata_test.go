package workspace

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestGitMetadataBashLineEndings(t *testing.T) {
	if strings.ContainsRune(gitMetadataBash, '\r') {
		t.Fatal("embedded Git metadata Bash script contains a carriage return after normalization")
	}

	withCR := strings.ReplaceAll(gitMetadataBash, "\n", "\r\n") + "\r"
	normalized := normalizeGitMetadataBash(withCR)
	if normalized != gitMetadataBash {
		t.Fatal("normalizing CRLF and a standalone carriage return did not restore the original script")
	}

	t.Run("bash syntax", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("requires Unix Bash")
		}
		bash, err := exec.LookPath("bash")
		if err != nil {
			t.Skipf("bash is unavailable: %v", err)
		}
		cmd := exec.CommandContext(t.Context(), bash, "-n")
		cmd.Stdin = strings.NewReader(normalized)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("bash -n: %v\n%s", err, out)
		}
	})
}

func TestGitMetadataBashCheckoutUsesLF(t *testing.T) {
	contents, err := os.ReadFile(filepath.Join("..", "..", ".gitattributes"))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"*.sh", "text", "eol=lf"}
	for _, line := range strings.Split(string(contents), "\n") {
		if slices.Equal(strings.Fields(line), want) {
			return
		}
	}
	t.Fatal("repository .gitattributes must contain '*.sh text eol=lf'")
}

func TestCheckGitCheckoutMetadataWindowsHiddenMarker(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("requires Windows file attributes and Windows PowerShell")
	}
	for _, executable := range []string{"git", "powershell.exe"} {
		if _, err := exec.LookPath(executable); err != nil {
			t.Skipf("%s is unavailable: %v", executable, err)
		}
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(base, "repo")
	worktree := filepath.Join(base, "linked")
	ctx := t.Context()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.CommandContext(ctx, "git", append(GitSafetyArgs(true), args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-q", root)
	git("-C", root, "-c", "user.name=AHA2 Test", "-c", "user.email=test@example.invalid", "commit", "--allow-empty", "--no-gpg-sign", "-qm", "fixture")
	git("-C", root, "worktree", "add", "-q", "--detach", worktree)

	// Set and verify the attribute explicitly so the fixture does not depend on core.hideDotFiles.
	const hideMarker = `
$ErrorActionPreference = 'Stop'
$path = $env:AHA2_TEST_GIT_MARKER
$hidden = [IO.FileAttributes]::Hidden
[IO.File]::SetAttributes($path, ([IO.File]::GetAttributes($path) -bor $hidden))
if (!([IO.File]::GetAttributes($path) -band $hidden)) { throw 'Expected a hidden .git marker' }
`
	cmd := exec.CommandContext(ctx, "powershell.exe", PowerShellScriptArgs(hideMarker)...)
	cmd.Env = append(cmd.Environ(), "AHA2_TEST_GIT_MARKER="+filepath.Join(worktree, ".git"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("set hidden attribute on linked worktree .git marker: %v\n%s", err, out)
	}
	if _, err := CheckGitCheckoutMetadata(ctx, LocalRunner{}, root, worktree); err != nil {
		t.Fatalf("metadata check rejected a linked worktree with a hidden .git marker: %v", err)
	}
}
