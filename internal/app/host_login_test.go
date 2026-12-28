package app

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/claudeaccount"
	"github.com/ChinaKai/AHA2/internal/codexaccount"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/workspace"
)

func TestHostLoginTurnExclusion(t *testing.T) {
	s := &Service{codex: &codexaccount.Manager{}, claudeAccounts: &claudeaccount.Manager{}}
	for _, tc := range []struct {
		cfg  domain.RuntimeConfigSnapshot
		gate *workspace.HostLoginGate
	}{
		{domain.RuntimeConfigSnapshot{Backend: "codex", EnvGroupID: domain.OfficialCodexEnvGroupID, AccountMode: domain.AccountModeWorkspace}, &s.codex.HostLoginGate},
		{domain.RuntimeConfigSnapshot{Backend: "claude", EnvGroupID: domain.ClaudeNativeEnvGroupID}, &s.claudeAccounts.HostLoginGate},
	} {
		release, err := s.holdHostLogin(t.Context(), domain.Workspace{Transport: "native"}, tc.cfg)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tc.gate.BeginHostLogin(); !errors.Is(err, workspace.ErrHostLoginBusy) {
			t.Fatal("overlapped active Turn")
		}
		finish, err := tc.gate.BeginOwnerSwitch()
		if err != nil {
			t.Fatal("current Turn blocked confirmed switch")
		}
		if _, err := tc.gate.BeginOwnerSwitch(); !errors.Is(err, workspace.ErrHostLoginBusy) {
			t.Fatal("second switch overlapped")
		}
		release()
		if _, err := tc.gate.BeginOwnerSwitch(); !errors.Is(err, workspace.ErrHostLoginBusy) {
			t.Fatal("old Turn unlocked owner switch")
		}
		finish()
		remote, _ := s.holdHostLogin(t.Context(), domain.Workspace{Transport: "ssh"}, tc.cfg)
		done, err := tc.gate.BeginHostLogin()
		if err != nil {
			t.Fatal("remote blocked host")
		}
		remote()
		ctx, cancel := context.WithTimeout(t.Context(), 25*time.Millisecond)
		if _, err := s.holdHostLogin(ctx, domain.Workspace{Transport: "native"}, tc.cfg); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal("new Turn crossed an active login")
		}
		cancel()
		done()
	}
}
