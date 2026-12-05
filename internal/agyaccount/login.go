package agyaccount

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
	"github.com/ChinaKai/AHA2/internal/workspace"
)

const DefaultLoginTTL = 10 * time.Minute

// loginSubmitTimeout bounds one submission if the CLI re-prompts instead of
// exiting. The HTTP request does not stay open for the whole login lifetime.
const loginSubmitTimeout = 2 * time.Minute

const (
	defaultLoginRetention = 10 * time.Minute
	defaultActiveLogins   = 8
	maxLoginSessions      = 256
	loginStarting         = "starting"
)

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
	ErrLoginBusy           = errors.New("too many agy logins are in progress")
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
	timer     *time.Timer

	// commitMu serializes the final commit (or rollback) with cancellation and
	// timeout. saveCtx is cancelled by either path so a save waiting on the
	// account or import lock never writes a credential for a dead login.
	commitMu   sync.Mutex
	saveCtx    context.Context
	saveCancel context.CancelFunc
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
	ttl := m.loginTTL
	if ttl <= 0 {
		ttl = DefaultLoginTTL
	}
	now := time.Now().UTC()
	saveCtx, saveCancel := context.WithCancel(context.Background())
	session := &loginSession{
		login:      Login{ID: domain.NewID("agy-login"), Status: loginStarting, StartedAt: now, UpdatedAt: now},
		expiresAt:  now.Add(ttl),
		done:       make(chan struct{}),
		saveCtx:    saveCtx,
		saveCancel: saveCancel,
	}

	m.loginMu.Lock()
	m.pruneLoginsLocked(now)
	maxActive := m.maxActiveLogins
	if maxActive <= 0 {
		maxActive = defaultActiveLogins
	}
	if m.activeLoginCountLocked() >= maxActive || len(m.logins) >= maxLoginSessions {
		m.loginMu.Unlock()
		saveCancel()
		return Login{}, ErrLoginBusy
	}
	// Reserve the slot before starting the CLI so concurrent starts cannot
	// exceed the active-login limit.
	m.logins[session.login.ID] = session
	m.loginMu.Unlock()

	process, err := workspace.StartAgyLogin(m.loginBinary, ttl)
	if err != nil {
		m.loginMu.Lock()
		delete(m.logins, session.login.ID)
		m.loginMu.Unlock()
		saveCancel()
		return Login{}, err
	}
	m.loginMu.Lock()
	session.process = process
	terminal := terminalLoginStatus(session.login.Status)
	if !terminal {
		session.login.Status = LoginAwaitingInput
		session.login.AuthURL = process.AuthURL()
		session.login.UpdatedAt = time.Now().UTC()
	}
	delay := time.Until(session.expiresAt)
	if delay <= 0 {
		delay = time.Millisecond
	}
	session.timer = time.AfterFunc(delay, func() {
		m.stopLogin(session, LoginExpired, "login_expired")
	})
	login := session.snapshot()
	m.loginMu.Unlock()
	if terminal {
		process.Stop()
	}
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
		m.loginMu.Unlock()
		m.stopLogin(session, LoginExpired, "login_expired")
		login := m.loginSnapshot(id)
		if login.Status == LoginSucceeded {
			return login, nil
		}
		return login, ErrLoginExpired
	}
	session.login.Status = LoginSubmitting
	session.label = strings.TrimSpace(label)
	session.login.UpdatedAt = time.Now().UTC()
	process, done := session.process, session.done
	m.loginMu.Unlock()

	if err := process.Submit(value); err != nil {
		m.stopLogin(session, LoginFailed, "login_failed")
		return m.loginSnapshot(id), ErrLoginFailed
	}
	select {
	case <-done:
	case <-ctx.Done():
		return m.loginSnapshot(id), ctx.Err()
	case <-time.After(loginSubmitTimeout):
		m.stopLogin(session, LoginFailed, "login_timeout")
		login := m.loginSnapshot(id)
		if login.Status == LoginSucceeded {
			return login, nil
		}
		return login, ErrLoginFailed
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

// CancelLogin stops the CLI process tree, cancels any credential save that has
// not committed yet, and removes the private profile.
func (m *Manager) CancelLogin(id string) (Login, error) {
	m.loginMu.Lock()
	session := m.logins[id]
	m.loginMu.Unlock()
	if session == nil {
		return Login{}, ErrLoginNotFound
	}
	m.stopLogin(session, LoginCancelled, "login_cancelled")
	select {
	case <-session.done:
	case <-time.After(5 * time.Second):
	}
	return m.loginSnapshot(id), nil
}

// stopLogin marks the login terminal first, then cancels the save and stops the
// CLI. A save that already holds commitMu wins the race and leaves the login
// succeeded; a save that is still waiting sees the cancelled context and exits
// without writing.
func (m *Manager) stopLogin(session *loginSession, status, code string) {
	session.commitMu.Lock()
	m.loginMu.Lock()
	if terminalLoginStatus(session.login.Status) {
		m.loginMu.Unlock()
		session.commitMu.Unlock()
		return
	}
	session.login.Status = status
	session.login.Error = code
	session.login.UpdatedAt = time.Now().UTC()
	m.loginMu.Unlock()
	session.saveCancel()
	session.commitMu.Unlock()
	if session.process != nil {
		session.process.Stop()
	}
}

func (m *Manager) finishLogin(session *loginSession) {
	defer close(session.done)
	defer session.process.Cleanup()
	defer session.saveCancel()
	defer func() {
		if session.timer != nil {
			session.timer.Stop()
		}
	}()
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

	saved, err := m.importNative(session.saveCtx, data, label)

	// The commit and the status decision share commitMu with stopLogin, so a
	// cancel or timeout either prevents the save or rolls it back. There is no
	// state where a cancelled login keeps a newly written credential.
	session.commitMu.Lock()
	defer session.commitMu.Unlock()
	m.loginMu.Lock()
	current := session.login.Status
	m.loginMu.Unlock()
	if err != nil {
		if current == LoginSubmitting {
			code := "login_failed"
			switch {
			case errors.Is(err, ErrAccountStore):
				code = "storage_failed"
			case errors.Is(err, ErrInvalidToken):
				code = "invalid_token"
			case errors.Is(err, store.ErrAgyAccountInUse):
				code = "account_busy"
			case errors.Is(err, context.DeadlineExceeded):
				code = "login_timeout"
			}
			m.endLogin(session, LoginFailed, code)
		}
		return
	}
	if current != LoginSubmitting {
		if saved.undo != nil {
			saved.undo()
		}
		return
	}
	m.loginMu.Lock()
	if session.login.Status == LoginSubmitting {
		session.login.Status = LoginSucceeded
		session.login.Account = &saved.account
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

func (m *Manager) pruneLoginsLocked(now time.Time) {
	retention := m.loginRetention
	if retention <= 0 {
		retention = defaultLoginRetention
	}
	for id, session := range m.logins {
		if terminalLoginStatus(session.login.Status) && now.Sub(session.login.UpdatedAt) >= retention {
			delete(m.logins, id)
		}
	}
}

func (m *Manager) activeLoginCountLocked() int {
	count := 0
	for _, session := range m.logins {
		if !terminalLoginStatus(session.login.Status) {
			count++
		}
	}
	return count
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
