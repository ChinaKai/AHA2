package workspace

import (
	"context"
	_ "embed"
	"errors"
	"strings"
	"time"
)

// GitSafetyArgs disables Git hooks and filesystem monitors for AHA-initiated
// operations. The null device must match the host running Git.
func GitSafetyArgs(windows bool) []string {
	null := "/dev/null"
	if windows {
		null = "NUL"
	}
	return []string{"-c", "core.fsmonitor=false", "-c", "core.hooksPath=" + null}
}

// GitCheckoutMetadata identifies a checkout without invoking Git. Marker
// records the exact contents of the linked worktree's .git file.
type GitCheckoutMetadata struct {
	Directory, GitDir, CommonDir, Marker string
}

//go:embed git_metadata.sh
var embeddedGitMetadataBash string

//go:embed git_metadata.ps1
var gitMetadataPowerShell string

var gitMetadataBash = normalizeGitMetadataBash(embeddedGitMetadataBash)
var gitMetadataPowerShellArgs = PowerShellScriptArgs(gitMetadataPowerShell)

func normalizeGitMetadataBash(script string) string {
	// Bash receives the embedded bytes verbatim, even when built on Windows.
	script = strings.ReplaceAll(script, "\r\n", "\n")
	return strings.ReplaceAll(script, "\r", "")
}

// CheckGitCheckoutMetadata verifies linked metadata against the configured
// Workspace and the administration directory's backlink to this checkout.
func CheckGitCheckoutMetadata(ctx context.Context, runner Runner, root, dir string) (GitCheckoutMetadata, error) {
	command := Command{
		Executable: "bash", Args: []string{"-c", gitMetadataBash, "aha2-git-metadata", root, dir},
		Dir: dir, Timeout: 30 * time.Second, OutputLimit: 16 << 10, KillTree: true,
	}
	if IsWindowsRunner(runner) {
		command.Executable, command.Args = "powershell.exe", gitMetadataPowerShellArgs
		command.Env = map[string]string{"AHA2_GIT_METADATA_ROOT": root, "AHA2_GIT_METADATA_DIR": dir}
	}
	result, err := runner.Run(ctx, command, nil)
	if ctx.Err() != nil {
		return GitCheckoutMetadata{}, context.Cause(ctx)
	}
	lines := strings.Split(strings.TrimSuffix(result.Stdout, "\n"), "\n")
	if err == nil && result.ExitCode == 0 && len(lines) == 4 {
		for i := range lines {
			lines[i] = strings.TrimSuffix(lines[i], "\r")
			if lines[i] == "" || strings.ContainsAny(lines[i], "\x00\r\uFFFD") {
				return GitCheckoutMetadata{}, errors.New("invalid Git metadata check result")
			}
		}
		return GitCheckoutMetadata{Directory: lines[0], GitDir: lines[1], CommonDir: lines[2], Marker: lines[3]}, nil
	}
	return GitCheckoutMetadata{}, errors.New("Git checkout metadata does not match the Workspace")
}
