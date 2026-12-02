package backend

import (
	"context"
	"errors"
	"path"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/workspace"
)

// The fingerprint covers HEAD, index, tracked changes and visible untracked
// content. It does not write objects and disables Git's optional index writes.
const agyWorkspaceCheck = `
set -euo pipefail
if [ "$1" = root ]; then
  pwd -P
  exit
fi
unset GIT_DIR GIT_WORK_TREE GIT_COMMON_DIR GIT_INDEX_FILE
export GIT_OPTIONAL_LOCKS=0
test "$(git rev-parse --is-inside-work-tree)" = true
test -z "$(git rev-parse --show-prefix)"
if [ "$1" = write ]; then
  test "$(git rev-parse --absolute-git-dir)" != "$(git rev-parse --path-format=absolute --git-common-dir)"
  pwd -P
  exit
fi
{
  git rev-parse HEAD
  git ls-files --stage -z
  git status --porcelain=v1 -z --untracked-files=all
  git diff --no-ext-diff --no-textconv --binary HEAD
  git ls-files --others --exclude-standard -z | while IFS= read -r -d '' path; do
    printf '%s\0' "$path"
    if [ -L "$path" ]; then
      readlink -- "$path"
    elif [ -f "$path" ]; then
      git hash-object --no-filters -- "$path"
    else
      exit 1
    fi
  done
} | git hash-object --stdin
`

func checkAgyWorkspace(ctx context.Context, request Request, mode string) (string, error) {
	if workspace.IsWindowsRunner(request.Runner) {
		return checkAgyWindowsWorkspace(ctx, request, mode)
	}
	result, err := request.Runner.Run(ctx, workspace.Command{
		Executable: "bash", Args: []string{"-c", agyWorkspaceCheck, "aha2-agy-workspace", mode},
		Dir: request.WorkDir, Timeout: 30 * time.Second, OutputLimit: 8192, KillTree: true,
	}, nil)
	if ctx.Err() != nil {
		return "", context.Cause(ctx)
	}
	if mode == "root" {
		root := strings.TrimSuffix(result.Stdout, "\n")
		// Verify the configured boundary on the host running ACP.
		if err != nil || result.ExitCode != 0 || root == "/" || !path.IsAbs(root) ||
			strings.ContainsAny(root, "\x00\r\n\\\uFFFD") || agyUnsafePathComponent(root) ||
			agyUnsafePathComponent(request.WorkDir) || root != path.Clean(request.WorkDir) {
			return "", errors.New("agy could not resolve the Workspace root")
		}
		return root, nil
	}
	if err != nil || result.ExitCode != 0 {
		if mode == "write" {
			return "", errors.New("agy write Turns require an independent Git worktree")
		}
		return "", errors.New("agy could not fingerprint the read-only Git workspace")
	}
	if mode == "write" {
		root := strings.TrimSuffix(result.Stdout, "\n")
		if root == "/" || !path.IsAbs(root) || strings.ContainsAny(root, "\r\n") {
			return "", errors.New("agy could not resolve the independent worktree root")
		}
		return root, nil
	}
	fingerprint := strings.TrimSpace(result.Stdout)
	if mode == "read" && len(fingerprint) != 40 && len(fingerprint) != 64 {
		return "", errors.New("agy received an invalid workspace fingerprint")
	}
	return fingerprint, nil
}

func agyUnsafePathComponent(target string) bool {
	for _, component := range strings.Split(target, "/") {
		if component == ".." || strings.EqualFold(component, ".git") {
			return true
		}
	}
	return false
}
