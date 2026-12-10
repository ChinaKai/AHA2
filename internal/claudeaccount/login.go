package claudeaccount

import (
	"context"
	"errors"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/workspace"
)

const (
	maxActiveLogins   = 4
	maxRetainedLogins = 32
)

var (
	ErrLoginNotFound = errors.New("Claude login session not found")
	ErrLoginLimit    = errors.New("too many active Claude login sessions")
	ErrLoginState    = errors.New("Claude login is no longer accepting a callback")
	ErrCallback      = errors.New("paste a Claude authorization code or callback URL")
	ErrLoginFailed   = errors.New("native Claude Code login failed")
	ansiEscape       = regexp.MustCompile("\x1b\\[[0-?]*[ -/]*[@-~]")
	oauthURLPattern  = regexp.MustCompile(`https://[^\s<>"']+`)
	callbackCode     = regexp.MustCompile(`^[A-Za-z0-9._~%+/=-]+(#[A-Za-z0-9._~%+/=-]+)?$`)
)

type Login struct {
	ID               string                `json:"id"`
	Status           string                `json:"status"`
	AuthorizationURL string                `json:"authorization_url,omitempty"`
	Error            string                `json:"error,omitempty"`
	ErrorCode        string                `json:"error_code,omitempty"`
	ExpiresAt        time.Time             `json:"expires_at"`
	Account          *domain.ClaudeAccount `json:"account,omitempty"`
}

type loginSession struct {
	mu        sync.Mutex
	state     Login
	ctx       context.Context
	cancel    context.CancelFunc
	done      chan struct{}
	input     chan string
	submitted bool
}

func (s *loginSession) snapshot() Login {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state
}

func (m *Manager) StartLogin(label string, proxy bool) (Login, error) {
	label = strings.TrimSpace(label)
	if !validLabel(label) {
		return Login{}, ErrInvalidLabel
	}
	m.loginMu.Lock()
	defer m.loginMu.Unlock()
	active := 0
	var oldestID string
	var oldestExpiry time.Time
	now := time.Now().UTC()
	for id, session := range m.logins {
		select {
		case <-session.done:
			expires := session.snapshot().ExpiresAt
			if now.Sub(expires) > 5*time.Minute {
				delete(m.logins, id)
			} else if oldestID == "" || expires.Before(oldestExpiry) {
				oldestID, oldestExpiry = id, expires
			}
		default:
			active++
		}
	}
	if active >= maxActiveLogins {
		return Login{}, ErrLoginLimit
	}
	if len(m.logins) >= maxRetainedLogins {
		delete(m.logins, oldestID)
	}
	if err := m.ctx.Err(); err != nil {
		return Login{}, err
	}
	ctx, cancel := context.WithTimeout(m.ctx, m.loginTTL)
	expires, _ := ctx.Deadline()
	initial := Login{ID: domain.NewID("claude_login"), Status: "starting", ExpiresAt: expires.UTC()}
	session := &loginSession{state: initial, ctx: ctx, cancel: cancel, done: make(chan struct{}), input: make(chan string, 1)}
	m.logins[initial.ID] = session
	go m.runLogin(session, label, proxy)
	return initial, nil
}

func (m *Manager) findLogin(id string) (*loginSession, error) {
	m.loginMu.Lock()
	defer m.loginMu.Unlock()
	session := m.logins[id]
	if session == nil {
		return nil, ErrLoginNotFound
	}
	return session, nil
}

func (m *Manager) Login(id string) (Login, error) {
	session, err := m.findLogin(id)
	if err != nil {
		return Login{}, err
	}
	return session.snapshot(), nil
}

func (m *Manager) CancelLogin(ctx context.Context, id string) (Login, error) {
	session, err := m.findLogin(id)
	if err != nil {
		return Login{}, err
	}
	session.cancel()
	select {
	case <-session.done:
		return session.snapshot(), nil
	case <-ctx.Done():
		return Login{}, ctx.Err()
	}
}

func (m *Manager) SubmitCallback(id, value string) (Login, error) {
	input, err := authorizationCode(value)
	if err != nil {
		return Login{}, err
	}
	session, err := m.findLogin(id)
	if err != nil {
		return Login{}, err
	}
	session.mu.Lock()
	defer session.mu.Unlock()
	if session.state.Status != "awaiting_callback" || session.submitted || session.ctx.Err() != nil {
		return Login{}, ErrLoginState
	}
	session.submitted = true
	session.state.Status, session.state.AuthorizationURL = "verifying", ""
	session.input <- input + "\n"
	return session.state, nil
}

func (m *Manager) runLogin(session *loginSession, label string, proxy bool) {
	defer close(session.done)
	defer session.cancel()
	account, err := m.completeLogin(session, label, proxy)
	session.mu.Lock()
	defer session.mu.Unlock()
	session.state.AuthorizationURL = ""
	switch {
	case err == nil:
		session.state.Status, session.state.Account = "succeeded", &account
	case errors.Is(session.ctx.Err(), context.DeadlineExceeded):
		session.state.Status, session.state.Error = "expired", "Claude login timed out"
	case errors.Is(session.ctx.Err(), context.Canceled):
		session.state.Status, session.state.Error = "cancelled", "Claude login was cancelled"
	default:
		session.state.Status, session.state.Error = "failed", err.Error()
		switch {
		case errors.Is(err, ErrDeletionPending):
			session.state.ErrorCode = CodeAccountDeletionPending
		case errors.Is(err, ErrInUse):
			session.state.ErrorCode = CodeAccountInUse
		}
	}
}

func (m *Manager) completeLogin(session *loginSession, label string, proxy bool) (account domain.ClaudeAccount, err error) {
	ctx := session.ctx
	binary, err := workspace.ResolveNativeClaude(ctx, m.runner, m.binary, "")
	if err != nil {
		return account, err
	}
	dir, err := m.newProfile(ctx)
	if err != nil {
		return account, err
	}
	defer func() {
		if os.RemoveAll(dir) != nil {
			err = errors.Join(err, ErrCleanup)
		}
	}()
	env, err := m.authEnvironment(ctx, dir, proxy)
	if err != nil {
		return account, err
	}
	env["BROWSER"] = "false"
	result, err := m.runner.Run(ctx, workspace.Command{
		Executable: binary, Args: []string{"auth", "login", "--claudeai"}, Dir: dir, Env: env,
		Input: session.input, OutputLimit: 32 << 10, KillTree: true,
	}, func(line string) {
		link := authorizationURL(line)
		if link == "" {
			return
		}
		session.mu.Lock()
		defer session.mu.Unlock()
		if session.state.Status == "starting" {
			session.state.AuthorizationURL, session.state.Status = link, "awaiting_callback"
		}
	})
	if ctx.Err() != nil {
		return account, ctx.Err()
	}
	if err != nil || result.ExitCode != 0 {
		return account, ErrLoginFailed
	}
	status, verified, err := m.verifyProfile(ctx, binary, dir, env)
	if err != nil {
		return account, err
	}
	if os.RemoveAll(dir) != nil {
		return account, ErrCleanup
	}
	return m.save(ctx, status, verified, label)
}

func authorizationURL(line string) string {
	line = ansiEscape.ReplaceAllString(line, "")
	for _, candidate := range oauthURLPattern.FindAllString(line, -1) {
		parsed, err := url.Parse(strings.TrimRight(candidate, ".,)"))
		if err != nil || parsed.User != nil || parsed.Port() != "" || len(candidate) > 4096 {
			continue
		}
		switch parsed.Hostname() {
		case "claude.ai", "www.claude.ai", "claude.com", "platform.claude.com", "console.anthropic.com":
			if strings.HasSuffix(parsed.Path, "/oauth/authorize") {
				return parsed.String()
			}
		}
	}
	return ""
}

func authorizationCode(input string) (string, error) {
	input = strings.TrimSpace(input)
	if len(input) == 0 || len(input) > 4096 || strings.ContainsAny(input, "\r\n\x00") {
		return "", ErrCallback
	}
	if strings.Contains(input, "://") {
		parsed, err := url.Parse(input)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || parsed.User != nil {
			return "", ErrCallback
		}
		values := parsed.Query()
		input = values.Get("code")
		if state := values.Get("state"); input != "" && state != "" {
			input += "#" + state
		}
	}
	if !callbackCode.MatchString(input) {
		return "", ErrCallback
	}
	return input, nil
}
