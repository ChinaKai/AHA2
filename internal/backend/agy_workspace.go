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
if [ "$1" = kind ]; then
  # Any .git entry, even a dangling link, makes this a Git workspace whose
  # metadata must pass the checkout check. Only its absence means a folder.
  if [ -e .git ] || [ -L .git ]; then echo git; else echo folder; fi
  exit
fi
unset GIT_INDEX_FILE
export GIT_OPTIONAL_LOCKS=0
repo_git() {
  git -c core.fsmonitor=false -c core.hooksPath=/dev/null -c diff.autoRefreshIndex=false "$@"
}
if [ "$1" = admin ]; then
  # Inplace writes reach the main checkout's .git. Digest the files Git
  # executes or obeys (config and hooks) so a Turn that edits them fails.
  entry() {
    printf '%s\0' "$1"
    if [ -L "$2" ]; then
      printf 'link\0'; readlink -- "$2"
    elif [ -f "$2" ]; then
      if [ -x "$2" ]; then printf 'exec\0'; else printf 'file\0'; fi
      repo_git hash-object --no-filters -- "$2"
    elif [ -d "$2" ]; then
      printf 'dir\n'
    elif [ -e "$2" ]; then
      printf 'other\n'
    else
      printf 'none\n'
    fi
  }
  {
    entry common/config "$AHA2_AGY_COMMON_DIR/config"
    entry gitdir/config.worktree "$AHA2_AGY_GIT_DIR/config.worktree"
    entry common/hooks "$AHA2_AGY_COMMON_DIR/hooks"
    if [ -d "$AHA2_AGY_COMMON_DIR/hooks" ] && [ ! -L "$AHA2_AGY_COMMON_DIR/hooks" ]; then
      (cd -- "$AHA2_AGY_COMMON_DIR/hooks" && find . -mindepth 1 -print0 | LC_ALL=C sort -z) |
        while IFS= read -r -d '' hook; do
          entry "common/hooks/${hook#./}" "$AHA2_AGY_COMMON_DIR/hooks/${hook#./}"
        done
    fi
  } | repo_git hash-object --stdin
  exit
fi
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
	// admin digests the Git config and hooks of an inplace Git Workspace.
	admin string
	// folder marks an inplace write Turn in a Workspace without Git. There is
	// no Git metadata to protect; verify re-resolves the root instead.
	folder bool
}

func prepareAgyWorkspaceCheck(ctx context.Context, request Request, readOnly bool) (agyWorkspaceSnapshot, error) {
	root := request.AgyWorkspaceRoot
	if readOnly {
		if root == "" {
			root = request.WorkDir
		}
	} else {
		var err error
		root, err = checkAgyWorkspaceRoot(ctx, request.Runner, root)
		if err != nil {
			return agyWorkspaceSnapshot{}, err
		}
		if request.AgyInplace {
			return prepareAgyInplaceWrite(ctx, request, root)
		}
	}
	metadata, err := workspace.CheckGitCheckoutMetadata(ctx, request.Runner, root, request.WorkDir)
	if err != nil {
		return agyWorkspaceSnapshot{}, err
	}
	check := agyWorkspaceSnapshot{root: root, metadata: metadata}
	if !readOnly {
		// A worktree Task must write to its own linked worktree, never back
		// into the main checkout.
		if metadata.Directory == root || metadata.GitDir == metadata.CommonDir {
			return agyWorkspaceSnapshot{}, errors.New("agy write Turns require an independent Git worktree")
		}
		return check, nil
	}
	check.fingerprint, err = fingerprintAgyWorkspace(ctx, request.Runner, metadata)
	return check, err
}

// prepareAgyInplaceWrite admits an inplace Task writing to the Workspace root
// itself. In a Git Workspace the checkout metadata is recorded so verify can
// refuse a Turn that changed .git; a folder Workspace has none to record.
func prepareAgyInplaceWrite(ctx context.Context, request Request, root string) (agyWorkspaceSnapshot, error) {
	kind, err := agyWorkspaceKind(ctx, request.Runner, root)
	if err != nil {
		return agyWorkspaceSnapshot{}, err
	}
	if kind == "folder" {
		workDir, err := checkAgyWorkspaceRoot(ctx, request.Runner, request.WorkDir)
		if err != nil || workDir != root {
			return agyWorkspaceSnapshot{}, errors.New("agy inplace working directory does not match the Workspace root")
		}
		return agyWorkspaceSnapshot{root: root, metadata: workspace.GitCheckoutMetadata{Directory: root}, folder: true}, nil
	}
	metadata, err := workspace.CheckGitCheckoutMetadata(ctx, request.Runner, root, request.WorkDir)
	if err != nil {
		return agyWorkspaceSnapshot{}, err
	}
	// Both scripts print the checkout with the same normalizer as the root.
	if metadata.Directory != root {
		return agyWorkspaceSnapshot{}, errors.New("agy inplace working directory does not match the Workspace root")
	}
	admin, err := digestAgyGitAdmin(ctx, request.Runner, metadata)
	if err != nil {
		return agyWorkspaceSnapshot{}, err
	}
	return agyWorkspaceSnapshot{root: root, metadata: metadata, admin: admin}, nil
}

func (check agyWorkspaceSnapshot) verify(ctx context.Context, request Request) error {
	checkCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if check.folder {
		root, err := checkAgyWorkspaceRoot(checkCtx, request.Runner, check.root)
		if err != nil || root != check.root {
			return errors.New("agy Workspace root changed during the Turn")
		}
		return nil
	}
	after, err := workspace.CheckGitCheckoutMetadata(checkCtx, request.Runner, check.root, request.WorkDir)
	if err != nil || after != check.metadata {
		return errors.New("agy workspace Git metadata changed during the Turn")
	}
	if check.admin != "" {
		admin, err := digestAgyGitAdmin(checkCtx, request.Runner, after)
		if err != nil || admin != check.admin {
			return errors.New("agy workspace Git metadata changed during the Turn: Git config or hooks were modified")
		}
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

func digestAgyGitAdmin(ctx context.Context, runner workspace.Runner, metadata workspace.GitCheckoutMetadata) (string, error) {
	result, err := runAgyWorkspaceCheck(ctx, runner, metadata.Directory, "admin", map[string]string{
		"AHA2_AGY_COMMON_DIR": metadata.CommonDir, "AHA2_AGY_GIT_DIR": metadata.GitDir,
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
	return "", errors.New("agy could not record the Git config and hooks of the Workspace")
}

func agyWorkspaceKind(ctx context.Context, runner workspace.Runner, root string) (string, error) {
	result, err := runAgyWorkspaceCheck(ctx, runner, root, "kind", nil)
	if ctx.Err() != nil {
		return "", context.Cause(ctx)
	}
	kind := strings.TrimSpace(result.Stdout)
	if err == nil && result.ExitCode == 0 && (kind == "git" || kind == "folder") {
		return kind, nil
	}
	return "", errors.New("agy could not inspect the Workspace root")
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
