package agyaccount

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/workspace"
)

const DefaultLoginTTL = 10 * time.Minute

// loginSubmitTimeout bounds one submission if the CLI re-prompts instead of
// exiting. The HTTP request does not stay open for the whole login lifetime.
const loginSubmitTimeout = 2 * time.Minute

const (
	LoginAwaitingInput = "awaiting_input"
	LoginSubmitting    = "submitting"
	LoginSucceeded     = "succeeded"
	LoginFailed        = "failed"
	LoginExpired       = "expired"
	LoginCancelled     = "cancelled"
)

var (
	ErrLoginNotFound       = errors.New("agy login was not found")
	ErrLoginNotSubmittable = errors.New("agy login is not waiting for an authorization code")
	ErrLoginFailed         = errors.New("agy login failed")
	ErrLoginExpired        = errors.New("agy login expired")
	ErrLoginInvalidInput   = errors.New("agy login input is invalid")
)

// Login is the public state of one interactive agy login. It never carries
// the credential, the CLI output, or a raw provider error.
type Login struct {
	ID        string             `json:"id"`
	Status    string             `json:"status"`
	AuthURL   string             `json:"auth_url,omitempty"`
	Account   *domain.AgyAccount `json:"account,omitempty"`
	Error     string             `json:"error,omitempty"`
	StartedAt time.Time          `json:"started_at"`
	UpdatedAt time.Time          `json:"updated_at"`
}

type loginSession struct {
	login     Login
	expiresAt time.Time
	label     string
	process   *workspace.AgyLoginProcess
	done      chan struct{}
}

func (s *loginSession) snapshot() Login {
	copy := s.login
	if s.login.Account != nil {
		account := *s.login.Account
		copy.Account = &account
	}
	return copy
}

// StartLogin launches `agy acp --login` in a private profile and returns as
// soon as the CLI prints its authorization URL.
func (m *Manager) StartLogin() (Login, error) {
	process, err := workspace.StartAgyLogin(m.loginBinary, m.loginTTL)
	if err != nil {
		return Login{}, err
	}
	now := time.Now().UTC()
	session := &loginSession{
		login: Login{
			ID: domain.NewID("agy-login"), Status: LoginAwaitingInput, AuthURL: process.AuthURL(),
			StartedAt: now, UpdatedAt: now,
		},
		expiresAt: now.Add(m.loginTTL),
		process:   process,
		done:      make(chan struct{}),
	}
	m.loginMu.Lock()
	m.logins[session.login.ID] = session
	login := session.snapshot()
	m.loginMu.Unlock()
	go m.finishLogin(session)
	return login, nil
}

// SubmitCallback sends the pasted authorization code or callback URL to the
// CLI over stdin. One login accepts exactly one submission. It waits for the
// CLI to exit and the credential to be saved.
func (m *Manager) SubmitCallback(ctx context.Context, id, value, label string) (Login, error) {
	value, err := validateLoginInput(value)
	if err != nil {
		return Login{}, err
	}
	m.loginMu.Lock()
	session := m.logins[id]
	switch {
	case session == nil:
		m.loginMu.Unlock()
		return Login{}, ErrLoginNotFound
	case session.login.Status != LoginAwaitingInput:
		login := session.snapshot()
		m.loginMu.Unlock()
		return login, ErrLoginNotSubmittable
	case time.Now().After(session.expiresAt):
		session.login.Status = LoginExpired
		session.login.Error = "login_expired"
		session.login.UpdatedAt = time.Now().UTC()
		login := session.snapshot()
		process := session.process
		m.loginMu.Unlock()
		process.Stop()
		return login, ErrLoginExpired
	}
	session.login.Status = LoginSubmitting
	session.label = strings.TrimSpace(label)
	session.login.UpdatedAt = time.Now().UTC()
	process, done := session.process, session.done
	m.loginMu.Unlock()

	if err := process.Submit(value); err != nil {
		m.failLogin(session, "login_failed")
		login := m.loginSnapshot(id)
		return login, ErrLoginFailed
	}
	select {
	case <-done:
	case <-ctx.Done():
		return m.loginSnapshot(id), ctx.Err()
	case <-time.After(loginSubmitTimeout):
		m.endLogin(session, LoginFailed, "login_timeout")
		process.Stop()
		return m.loginSnapshot(id), ErrLoginFailed
	}
	login := m.loginSnapshot(id)
	if login.Status != LoginSucceeded {
		return login, ErrLoginFailed
	}
	return login, nil
}

func (m *Manager) Login(id string) (Login, error) {
	login := m.loginSnapshot(id)
	if login.ID == "" {
		return Login{}, ErrLoginNotFound
	}
	return login, nil
}

func (m *Manager) loginSnapshot(id string) Login {
	m.loginMu.Lock()
	defer m.loginMu.Unlock()
	session := m.logins[id]
	if session == nil {
		return Login{}
	}
	return session.snapshot()
}

// CancelLogin stops the CLI process tree and removes its private profile.
func (m *Manager) CancelLogin(id string) (Login, error) {
	m.loginMu.Lock()
	session := m.logins[id]
	if session == nil {
		m.loginMu.Unlock()
		return Login{}, ErrLoginNotFound
	}
	if terminalLoginStatus(session.login.Status) {
		login := session.snapshot()
		m.loginMu.Unlock()
		return login, nil
	}
	session.login.Status = LoginCancelled
	session.login.Error = "login_cancelled"
	session.login.UpdatedAt = time.Now().UTC()
	login, process, done := session.snapshot(), session.process, session.done
	m.loginMu.Unlock()

	process.Stop()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
	}
	return login, nil
}

func (m *Manager) finishLogin(session *loginSession) {
	defer close(session.done)
	defer session.process.Cleanup()
	result, runErr := session.process.Wait()

	m.loginMu.Lock()
	status := session.login.Status
	label := session.label
	expired := time.Now().After(session.expiresAt)
	m.loginMu.Unlock()

	if status != LoginSubmitting {
		if status == LoginAwaitingInput {
			if expired || errors.Is(runErr, context.DeadlineExceeded) {
				m.endLogin(session, LoginExpired, "login_expired")
			} else {
				m.endLogin(session, LoginFailed, "login_failed")
			}
		}
		return
	}
	if runErr != nil || result.ExitCode != 0 {
		if expired || errors.Is(runErr, context.DeadlineExceeded) {
			m.endLogin(session, LoginExpired, "login_expired")
		} else {
			m.endLogin(session, LoginFailed, "login_failed")
		}
		return
	}
	data, err := readTokenFile(session.process.TokenPath())
	if err != nil {
		m.failLogin(session, "login_failed")
		return
	}
	if m.loginSnapshot(session.login.ID).Status != LoginSubmitting {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	account, _, err := m.ImportNative(ctx, data, label)
	if err != nil {
		code := "login_failed"
		switch {
		case errors.Is(err, ErrAccountStore):
			code = "storage_failed"
		case errors.Is(err, ErrInvalidToken):
			code = "invalid_token"
		case errors.Is(err, context.DeadlineExceeded):
			code = "login_timeout"
		}
		m.failLogin(session, code)
		return
	}
	m.loginMu.Lock()
	if session.login.Status == LoginSubmitting {
		session.login.Status = LoginSucceeded
		session.login.Account = &account
		session.login.Error = ""
		session.login.UpdatedAt = time.Now().UTC()
	}
	m.loginMu.Unlock()
}

func (m *Manager) failLogin(session *loginSession, code string) {
	m.endLogin(session, LoginFailed, code)
}

func (m *Manager) endLogin(session *loginSession, status, code string) {
	m.loginMu.Lock()
	defer m.loginMu.Unlock()
	if session.login.Status == LoginSubmitting || session.login.Status == LoginAwaitingInput {
		session.login.Status = status
		session.login.Error = code
		session.login.UpdatedAt = time.Now().UTC()
	}
}

func terminalLoginStatus(status string) bool {
	switch status {
	case LoginSucceeded, LoginFailed, LoginExpired, LoginCancelled:
		return true
	default:
		return false
	}
}

func validateLoginInput(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" || len(value) > 8<<10 {
		return "", ErrLoginInvalidInput
	}
	for _, r := range value {
		if r == 0 || (r < 0x20 && r != '\t') || r == 0x7f {
			return "", ErrLoginInvalidInput
		}
	}
	return value, nil
}
