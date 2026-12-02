package backend

import (
	"context"
	"encoding/hex"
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
unset GIT_INDEX_FILE
export GIT_OPTIONAL_LOCKS=0
repo_git() {
  git -c core.fsmonitor=false -c core.hooksPath=/dev/null -c diff.autoRefreshIndex=false "$@"
}
test "$(repo_git rev-parse --is-inside-work-tree)" = true
test -z "$(repo_git rev-parse --show-prefix)"
{
  repo_git rev-parse HEAD
  repo_git ls-files --stage -z
  repo_git status --porcelain=v1 -z --untracked-files=all
  repo_git diff --no-ext-diff --no-textconv --binary HEAD
  repo_git ls-files --others --exclude-standard -z | while IFS= read -r -d '' path; do
    printf '%s\0' "$path"
    if [ -L "$path" ]; then
      readlink -- "$path"
    elif [ -f "$path" ]; then
      repo_git hash-object --no-filters -- "$path"
    else
      exit 1
    fi
  done
} | repo_git hash-object --stdin
`

type agyWorkspaceSnapshot struct {
	root        string
	metadata    workspace.GitCheckoutMetadata
	fingerprint string
}

func prepareAgyWorkspaceCheck(ctx context.Context, request Request, readOnly bool) (agyWorkspaceSnapshot, error) {
	root := request.AgyWorkspaceRoot
	if readOnly {
		if root == "" {
			root = request.WorkDir
		}
	} else {
		if request.AgyInplace {
			return agyWorkspaceSnapshot{}, errors.New("agy workspace-write requires a linked Task worktree; inplace is unsupported")
		}
		var err error
		root, err = checkAgyWorkspaceRoot(ctx, request.Runner, root)
		if err != nil {
			return agyWorkspaceSnapshot{}, err
		}
	}
	metadata, err := workspace.CheckGitCheckoutMetadata(ctx, request.Runner, root, request.WorkDir)
	if err != nil {
		return agyWorkspaceSnapshot{}, err
	}
	check := agyWorkspaceSnapshot{root: root, metadata: metadata}
	if !readOnly {
		if metadata.Directory == root || metadata.GitDir == metadata.CommonDir {
			return agyWorkspaceSnapshot{}, errors.New("agy write Turns require an independent Git worktree")
		}
		return check, nil
	}
	check.fingerprint, err = fingerprintAgyWorkspace(ctx, request.Runner, metadata)
	return check, err
}

func (check agyWorkspaceSnapshot) verify(ctx context.Context, request Request) error {
	checkCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	after, err := workspace.CheckGitCheckoutMetadata(checkCtx, request.Runner, check.root, request.WorkDir)
	if err != nil || after != check.metadata {
		return errors.New("agy workspace Git metadata changed during the Turn")
	}
	if check.fingerprint == "" {
		return nil
	}
	fingerprint, err := fingerprintAgyWorkspace(checkCtx, request.Runner, after)
	if err != nil {
		return err
	}
	if fingerprint != check.fingerprint {
		return errors.New("agy read-only workspace changed during the Turn")
	}
	return nil
}

func checkAgyWorkspaceRoot(ctx context.Context, runner workspace.Runner, dir string) (string, error) {
	if dir == "" {
		return "", errors.New("agy could not resolve the Workspace root")
	}
	result, err := runAgyWorkspaceCheck(ctx, runner, dir, "root", nil)
	if ctx.Err() != nil {
		return "", context.Cause(ctx)
	}
	root := strings.TrimSuffix(strings.TrimSuffix(result.Stdout, "\n"), "\r")
	if err == nil && result.ExitCode == 0 && root != "" && !strings.ContainsAny(root, "\x00\r\n\uFFFD") {
		if workspace.IsWindowsRunner(runner) {
			return root, nil
		}
		if root != "/" && path.IsAbs(root) && !strings.Contains(root, "\\") &&
			!agyUnsafePathComponent(dir) && !agyUnsafePathComponent(root) && root == path.Clean(dir) {
			return root, nil
		}
	}
	return "", errors.New("agy could not resolve the Workspace root")
}

func fingerprintAgyWorkspace(ctx context.Context, runner workspace.Runner, metadata workspace.GitCheckoutMetadata) (string, error) {
	result, err := runAgyWorkspaceCheck(ctx, runner, metadata.Directory, "read", map[string]string{
		"GIT_DIR": metadata.GitDir, "GIT_COMMON_DIR": metadata.CommonDir, "GIT_WORK_TREE": metadata.Directory,
	})
	if ctx.Err() != nil {
		return "", context.Cause(ctx)
	}
	digest := strings.TrimSpace(result.Stdout)
	if err == nil && result.ExitCode == 0 && (len(digest) == 40 || len(digest) == 64) {
		if _, err := hex.DecodeString(digest); err == nil {
			return digest, nil
		}
	}
	return "", errors.New("agy could not fingerprint the read-only Git workspace")
}

func runAgyWorkspaceCheck(ctx context.Context, runner workspace.Runner, dir, mode string, env map[string]string) (workspace.Result, error) {
	if workspace.IsWindowsRunner(runner) {
		return runAgyWindowsWorkspaceCheck(ctx, runner, dir, mode, env)
	}
	return runner.Run(ctx, workspace.Command{
		Executable: "bash", Args: []string{"-c", agyWorkspaceCheck, "aha2-agy-workspace", mode},
		Dir: dir, Env: env, Timeout: 30 * time.Second, OutputLimit: 8192, KillTree: true,
	}, nil)
}

func agyUnsafePathComponent(target string) bool {
	for _, component := range strings.Split(target, "/") {
		if component == ".." || strings.EqualFold(component, ".git") {
			return true
		}
	}
	return false
}
