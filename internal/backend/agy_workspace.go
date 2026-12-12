package backend

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/workspace"
)

// The fingerprint covers HEAD, index, tracked changes and visible untracked
// content. It does not write objects and disables Git's optional index writes.
const agyWorkspaceCheck = `
set -euo pipefail
# An inherited CDPATH makes cd print the directory and corrupt $(cd ...).
unset CDPATH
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
  # Exit 3 refuses a layout these fixed paths cannot cover: a symbolic link
  # among them (its target could change unseen), or local config that loads
  # other files (include.path, includeIf.*.path) or runs hooks from elsewhere
  # (core.hooksPath). Exit 1 is a failed read.
  common=$AHA2_AGY_COMMON_DIR
  gitdir=$AHA2_AGY_GIT_DIR
  refuse() { printf '%s\n' "$1" >&2; exit 3; }
  for item in "$common/config" "$gitdir/config.worktree" "$common/hooks"; do
    if [ -L "$item" ]; then refuse "${item##*/} is a symbolic link"; fi
  done
  if [ -d "$common/hooks" ]; then
    found=$(find "$common/hooks" -mindepth 1 -type l -print -quit)
    if [ -n "$found" ]; then refuse "hooks contain a symbolic link"; fi
  fi
  default_hooks=$(cd -P -- "$common" && pwd -P)/hooks
  layout() {
    [ -f "$1" ] || return 0
    local status=0 record key value resolved
    repo_git config --file "$1" --get-regexp '^(include|includeif\..*)\.path$|^core\.hookspath$' >/dev/null 2>&1 || status=$?
    [ "$status" = 1 ] && return 0
    [ "$status" = 0 ] || exit 1
    while IFS= read -r -d '' record; do
      key=${record%%$'\n'*}
      value=${record#*$'\n'}
      if [ "$key" != core.hookspath ]; then refuse "$2 sets $key"; fi
      case $value in "~"*|"") refuse "$2 sets a custom core.hooksPath" ;; esac
      # Relative paths are taken from the checkout root, the working directory.
      while [ "${#value}" -gt 1 ] && [ "${value%/}" != "$value" ]; do value=${value%/}; done
      if [ -L "$value" ]; then refuse "$2 sets core.hooksPath to a symbolic link"; fi
      if [ -e "$value" ]; then
        resolved=$(cd -P -- "$value" 2>/dev/null && pwd -P) || refuse "$2 sets a custom core.hooksPath"
      else
        # The default hooks directory may not exist yet. Accept the path when
        # its parent resolves to the Git directory and its name is hooks.
        case $value in */*) parent=${value%/*} ;; *) parent=. ;; esac
        [ -n "$parent" ] || parent=/
        resolved=$(cd -P -- "$parent" 2>/dev/null && pwd -P)/${value##*/} || refuse "$2 sets a custom core.hooksPath"
      fi
      if [ "$resolved" != "$default_hooks" ]; then refuse "$2 sets a custom core.hooksPath"; fi
    done < <(repo_git config --file "$1" --null --get-regexp '^(include|includeif\..*)\.path$|^core\.hookspath$')
  }
  layout "$common/config" config
  layout "$gitdir/config.worktree" config.worktree
  entry() {
    printf '%s\0' "$1"
    if [ -f "$2" ]; then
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
    entry common/config "$common/config"
    entry gitdir/config.worktree "$gitdir/config.worktree"
    entry common/hooks "$common/hooks"
    if [ -d "$common/hooks" ]; then
      (cd -- "$common/hooks" && find . -mindepth 1 -print0 | LC_ALL=C sort -z) |
        while IFS= read -r -d '' hook; do
          entry "common/hooks/${hook#./}" "$common/hooks/${hook#./}"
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

// CheckAgyReadOnlyWorkspace runs the pre-Turn check a read-only agy Turn runs
// in dir: dir must be the top of a Git checkout with a commit to fingerprint.
// The setup guide uses it to refuse a folder agy would reject at start.
func CheckAgyReadOnlyWorkspace(ctx context.Context, runner workspace.Runner, dir string) error {
	_, err := prepareAgyWorkspaceCheck(ctx, Request{Runner: runner, WorkDir: dir, AgyWorkspaceRoot: dir}, true)
	return err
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
		// The layout passed before the Turn, so a refusal now means the Turn
		// changed it. A failed read is reported as such, not as a change.
		admin, err := digestAgyGitAdmin(checkCtx, request.Runner, after)
		var layout *agyGitLayoutError
		switch {
		case errors.As(err, &layout):
			return errors.New("agy workspace Git metadata changed during the Turn: Git config or hooks were modified (" + layout.reason + ")")
		case err != nil:
			return fmt.Errorf("agy could not re-check the Git config and hooks after the Turn: %w", err)
		case admin != check.admin:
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

// agyGitLayoutError is a Git layout the inplace config/hooks digest cannot
// cover (see the admin check), as opposed to a failed read.
type agyGitLayoutError struct{ reason string }

func (err *agyGitLayoutError) Error() string {
	return "agy inplace workspace-write does not support this Git layout (" + err.reason +
		"); remove Git include/includeIf, a custom core.hooksPath and symbolic links under .git config/hooks, or use a worktree Task"
}

func digestAgyGitAdmin(ctx context.Context, runner workspace.Runner, metadata workspace.GitCheckoutMetadata) (string, error) {
	result, err := runAgyWorkspaceCheck(ctx, runner, metadata.Directory, "admin", map[string]string{
		"AHA2_AGY_COMMON_DIR": metadata.CommonDir, "AHA2_AGY_GIT_DIR": metadata.GitDir,
	})
	if ctx.Err() != nil {
		return "", context.Cause(ctx)
	}
	if err == nil && result.ExitCode == 3 {
		reason := strings.TrimSpace(strings.SplitN(strings.TrimSpace(result.Stderr), "\n", 2)[0])
		if reason == "" || strings.ContainsAny(reason, "\x00\uFFFD") || len(reason) > 200 {
			reason = "unsupported Git config or hooks"
		}
		return "", &agyGitLayoutError{reason: reason}
	}
	digest := strings.TrimSpace(result.Stdout)
	if err == nil && result.ExitCode == 0 && (len(digest) == 40 || len(digest) == 64) {
		if _, err := hex.DecodeString(digest); err == nil {
			return digest, nil
		}
	}
	return "", errors.New("agy could not read the Git config and hooks of the Workspace")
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
