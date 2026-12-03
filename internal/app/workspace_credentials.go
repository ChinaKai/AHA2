package app

import (
	"context"
	"errors"
	"strings"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/workspace"
)

// loadWorkspaceSSHPassword resolves the credential into a workspace copy for
// execution. It reports whether a referenced credential could be loaded.
func (s *Service) loadWorkspaceSSHPassword(item *domain.Workspace) bool {
	if item.SSHCredentialRef == "" {
		return true
	}
	if s.secrets == nil {
		return false
	}
	password, ok := s.secrets.Get(item.SSHCredentialRef)
	item.SSHPassword = password
	return ok
}

func redactWorkspaceSSHError(item domain.Workspace, err error) error {
	if err == nil || item.SSHPassword == "" {
		return err
	}
	detail := err.Error()
	if !strings.Contains(detail, item.SSHPassword) {
		return err
	}
	return errors.New(strings.ReplaceAll(detail, item.SSHPassword, "[已隐藏]"))
}

// WorkspaceClaudeNativeAuth probes native Claude Code login on the execution host.
func (s *Service) WorkspaceClaudeNativeAuth(ctx context.Context, workspaceID string) (bool, string) {
	item, err := s.store.Workspace(ctx, workspaceID)
	if err != nil {
		return false, "渠道工作区不可访问"
	}
	s.loadWorkspaceSSHPassword(&item)
	return workspace.ClaudeNativeAuthAvailable(ctx, item)
}
