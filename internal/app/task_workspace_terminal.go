package app

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/workspace"
	"github.com/ChinaKai/AHA2/internal/workspaceterminal"
)

var ErrWorkspaceTerminalUnsupported = errors.New("workspace_terminal_unsupported")

type WorkspaceTerminalTarget struct {
	item       domain.Workspace
	root       string
	repository string
}

func (s *Service) WorkspaceTerminalTarget(ctx context.Context, taskID, workspaceID string) (WorkspaceTerminalTarget, error) {
	task, item, root, err := s.viewerWorkspace(ctx, taskID, workspaceID)
	if err != nil {
		return WorkspaceTerminalTarget{}, err
	}
	if task.ReadOnly || item.ReadOnly || item.Transport == "wsl" {
		return WorkspaceTerminalTarget{}, ErrWorkspaceTerminalUnsupported
	}
	switch {
	case item.Transport == "ssh" || item.Locality == "remote":
		if item.SSHHost == "" || item.SSHUser == "" {
			return WorkspaceTerminalTarget{}, ErrWorkspaceTerminalUnsupported
		}
	case item.Transport == "" || item.Transport == "native":
		if !workspaceterminal.LocalSupported() || !filepath.IsAbs(root) {
			return WorkspaceTerminalTarget{}, ErrWorkspaceTerminalUnsupported
		}
		canonical, err := filepath.EvalSymlinks(root)
		if err != nil {
			return WorkspaceTerminalTarget{}, ErrViewerUnavailable
		}
		if info, err := os.Stat(canonical); err != nil || !info.IsDir() {
			return WorkspaceTerminalTarget{}, ErrViewerUnavailable
		}
		root = canonical
	default:
		return WorkspaceTerminalTarget{}, ErrWorkspaceTerminalUnsupported
	}
	return WorkspaceTerminalTarget{item: item, root: root}, nil
}

func (target WorkspaceTerminalTarget) Directory() string {
	if target.repository == "" {
		return target.root
	}
	if target.UsesSSH() {
		return path.Join(target.root, target.repository)
	}
	return filepath.Join(target.root, filepath.FromSlash(target.repository))
}

// Only accept a repository discovered and opened by the viewer for this
// checkout. The login scope and terminal limit remain shared with the root.
func (s *Service) TerminalRepository(ctx context.Context, target WorkspaceTerminalTarget, taskID, repo string) (WorkspaceTerminalTarget, error) {
	if !validViewerRepositoryPath(repo) || strings.ContainsAny(repo, "\r\n") {
		return target, ErrViewerRepository
	}
	if _, err := s.ReadWorkspaceViewerTarget(ctx, taskID, target.item.ID, WorkspaceViewerRequest{View: "state", Repo: repo, Availability: true}); err != nil {
		return target, err
	}
	target.repository = repo
	return target, nil
}

func (target WorkspaceTerminalTarget) WorkspaceID() string { return target.item.ID }

func (target WorkspaceTerminalTarget) UsesSSH() bool {
	return target.item.Transport == "ssh" || target.item.Locality == "remote"
}

func (target WorkspaceTerminalTarget) Scope(login domain.Session) workspaceterminal.Scope {
	item := target.item
	return workspaceterminal.Scope{
		OwnerID: login.OwnerID, LoginID: login.ID, WorkspaceID: item.ID,
		Target: sha256.Sum256(fmt.Appendf(nil, "%q", []string{
			target.root, item.Transport, item.Locality, item.SSHHost, item.SSHUser, strconv.Itoa(item.SSHPort),
			item.SSHAuth, item.SSHCredentialRef, item.Platform,
		})),
	}
}

func (s *Service) StartWorkspaceTerminal(ctx context.Context, target WorkspaceTerminalTarget, cols, rows int) (workspaceterminal.Process, error) {
	item := target.item
	if target.UsesSSH() {
		if !s.loadWorkspaceSSHPassword(&item) {
			return nil, errors.New("workspace SSH credential unavailable")
		}
		runner := workspace.RunnerFor(item).(*workspace.SSHRunner)
		process, err := runner.StartTerminalAt(ctx, target.root, target.repository, cols, rows)
		if err != nil {
			return nil, err
		}
		return process, nil
	}
	dir := target.Directory()
	if target.repository != "" {
		real, err := filepath.EvalSymlinks(dir)
		if err != nil || real != dir {
			return nil, ErrViewerRepository
		}
		if runtime.GOOS == "linux" {
			// Pin the directory across PTY launch, even if a parent gets renamed.
			file, err := os.OpenInRoot(target.root, filepath.FromSlash(target.repository))
			if err != nil {
				return nil, ErrViewerRepository
			}
			defer file.Close()
			dir = fmt.Sprintf("/proc/self/fd/%d", file.Fd())
		}
	}
	return workspaceterminal.StartLocal(dir, cols, rows)
}
