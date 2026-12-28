package workspace

import (
	"context"
	"errors"
	"os/exec"
	"sync"
	"time"
)

var (
	ErrHostLoginBusy        = errors.New("host login is in use")
	ErrHostLoginUnavailable = errors.New("native login command unavailable")
	ErrHostLoginFailed      = errors.New("native login did not complete")
	ErrHostLoginUnknown     = errors.New("cannot establish native identity")
	ErrHostLoginMismatch    = errors.New("different native identity")
	ErrHostLoginTarget      = errors.New("login target changed")
)

// HostLoginGate serializes host operations for one provider. New default
// Turns wait during login. Only an explicit owner switch may overlap readers
// that are already running. Managed profiles and remote Turns are separate.
type HostLoginGate struct {
	mu        sync.Mutex
	users     int
	switching chan struct{}
}

func (g *HostLoginGate) UseHostLogin(ctx context.Context) (func(), error) {
	for {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		g.mu.Lock()
		done := g.switching
		if done == nil {
			g.users++
			g.mu.Unlock()
			return func() {
				g.mu.Lock()
				g.users--
				g.mu.Unlock()
			}, nil
		}
		g.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-done:
		}
	}
}

func (g *HostLoginGate) BeginHostLogin() (func(), error) {
	return g.begin(false)
}

func (g *HostLoginGate) BeginOwnerSwitch() (func(), error) {
	return g.begin(true)
}

func (g *HostLoginGate) begin(allowExisting bool) (func(), error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.switching != nil || (!allowExisting && g.users != 0) {
		return nil, ErrHostLoginBusy
	}
	g.switching = make(chan struct{})
	return func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		close(g.switching)
		g.switching = nil
	}, nil
}

// The owner completes OAuth in the host browser. Claude can prefill the
// validated catalog email. The hint never counts as proof of identity.
func RunHostLogin(ctx context.Context, runner Runner, binary, dir, claudeEmail string) error {
	args := []string{"login"}
	env := HostLoginEnvironment()
	if claudeEmail != "" {
		args = []string{"auth", "login", "--email=" + claudeEmail}
		ManagedClaudeEnvironment(env)
	}
	result, err := runner.Run(ctx, Command{Executable: binary, Args: args, Dir: dir, Env: env,
		Input: make(chan string), Timeout: 4 * time.Minute, KillTree: true, HiddenConsole: true, OutputLimit: 1024}, nil)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, exec.ErrNotFound) {
		return ErrHostLoginUnavailable
	}
	if err != nil || result.ExitCode != 0 {
		return ErrHostLoginFailed
	}
	return nil
}

func HostLoginEnvironment() map[string]string {
	return map[string]string{"AHA2_AGENT_API_TOKEN": "", "AHA2_AGENT_API_URL": "", "OPENAI_API_KEY": "", "CODEX_API_KEY": ""}
}
