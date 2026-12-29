package agyaccount

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
	"github.com/ChinaKai/AHA2/internal/workspace"
)

const (
	usageTimeout     = 20 * time.Second
	usageInterval    = 8 * time.Second
	usageOutputLimit = 128 << 10
)

var (
	ErrLocalLoginChanged = errors.New("the server's local agy login changed; reload the models page")
	ErrUsageBusy         = errors.New("an agy quota check is running or ran recently; try again in a few seconds")
	ErrUsageUnavailable  = errors.New("agy was not found on the AHA server host")
	ErrUsageFailed       = errors.New("agy usage failed; check the server login and use agy 1.5.22 or newer")
	ErrUsageOutput       = errors.New("agy did not return readable quota data")
)

type LocalLogin struct {
	Email      string `json:"email"`
	AccountID  string `json:"account_id,omitempty"`
	ImportHint string `json:"import_hint,omitempty"`
}

// LocalLogin describes only the default login of the AHA server user.
func (m *Manager) LocalLogin(accounts []domain.AgyAccount) *LocalLogin {
	email, err := m.localEmail()
	if err != nil {
		return nil
	}
	for _, account := range accounts {
		if strings.EqualFold(account.Email, email) {
			return &LocalLogin{Email: email, AccountID: account.ID}
		}
	}
	return &LocalLogin{Email: email, ImportHint: "import_local_login"}
}

func (m *Manager) localEmail() (string, error) {
	data, err := m.localToken()
	if err != nil {
		return "", err
	}
	identity, err := parseToken(data)
	return identity.email, err
}

func (m *Manager) LocalUsage(ctx context.Context, login *LocalLogin) (*domain.AgyLocalUsage, error) {
	if login == nil {
		return nil, nil
	}
	result, err := m.store.AgyLocalUsageForLogin(ctx, login.Email)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, ErrAccountStore
	}
	return &result, nil
}

func (m *Manager) CheckLocalUsage(ctx context.Context, expectedEmail string) (domain.AgyUsage, error) {
	if !m.usageMu.TryLock() {
		return domain.AgyUsage{}, ErrUsageBusy
	}
	defer m.usageMu.Unlock()
	if time.Since(m.lastUsageStarted) < usageInterval {
		return domain.AgyUsage{}, ErrUsageBusy
	}

	email, err := m.localEmail()
	if err != nil {
		return domain.AgyUsage{}, err
	}
	if normalizeEmail(expectedEmail) != email {
		return domain.AgyUsage{}, ErrLocalLoginChanged
	}
	if err := ctx.Err(); err != nil {
		return domain.AgyUsage{}, err
	}

	m.lastUsageStarted = time.Now()
	result, err := (workspace.LocalRunner{}).Run(ctx, m.usageCommand(), nil)
	groups, err := usageResult(result, err, email)
	if err != nil {
		return domain.AgyUsage{}, err
	}
	// A login can be replaced while the CLI is running. Never show its result
	// on a card whose email differs from the server's current login.
	if current, err := m.localEmail(); err != nil || current != email {
		return domain.AgyUsage{}, ErrLocalLoginChanged
	}
	usage := domain.AgyUsage{Groups: groups, CheckedAt: time.Now().UTC()}
	if err := m.store.SaveAgyLocalUsage(ctx, domain.AgyLocalUsage{Email: email, Usage: usage}); err != nil {
		if ctx.Err() != nil {
			return domain.AgyUsage{}, ctx.Err()
		}
		return domain.AgyUsage{}, ErrAccountStore
	}
	return usage, nil
}

// CheckManagedUsage shares the Turn lock, never a Turn profile or the
// local usage cache. Do not queue a probe behind a running Task.
func (m *Manager) CheckManagedUsage(ctx context.Context, id, email string) (domain.AgyUsage, error) {
	unlock, err := m.lockAccount(ctx, id, false)
	if errors.Is(err, store.ErrAgyAccountInUse) {
		return domain.AgyUsage{}, ErrUsageBusy
	}
	if err != nil {
		return domain.AgyUsage{}, err
	}
	defer unlock()
	item, seed, err := m.accountCredential(ctx, id)
	if err != nil {
		return domain.AgyUsage{}, err
	}
	before, err := parseToken([]byte(seed))
	if err != nil || before.email != item.Email || before.email != normalizeEmail(email) {
		return domain.AgyUsage{}, ErrProfileIdentityMismatch
	}
	command := m.usageCommand()
	result, current, err := workspace.RunManagedAgyUsage(ctx, seed, MaxTokenBytes, command)
	groups, err := usageResult(result, err, before.email)
	if err != nil {
		return domain.AgyUsage{}, err
	}
	after, err := parseToken([]byte(current))
	if err != nil || after.email != before.email || after.expiry.Before(before.expiry) {
		return domain.AgyUsage{}, ErrProfileIdentityMismatch
	}
	if err := ctx.Err(); err != nil {
		return domain.AgyUsage{}, err
	}
	// A quota probe must not mark the account used by a Task. Only commit
	// a rotation if the catalog still points at the original credential.
	m.mu.Lock()
	defer m.mu.Unlock()
	live, previous, err := m.accountCredential(ctx, id)
	if err != nil {
		return domain.AgyUsage{}, err
	}
	if live.CredentialRef != item.CredentialRef || live.Email != before.email || previous != seed {
		return domain.AgyUsage{}, ErrProfileIdentityMismatch
	}
	if current != seed {
		if err := m.secrets.PutAgyCredential(item.CredentialRef, current); err != nil {
			return domain.AgyUsage{}, ErrAccountStore
		}
		if err := m.noteProfileRefresh(context.WithoutCancel(ctx), item, seed, current); err != nil {
			return domain.AgyUsage{}, err
		}
	}
	usage := domain.AgyUsage{Groups: groups, CheckedAt: time.Now().UTC()}
	if err := m.store.SaveAgyManagedUsage(ctx, item, usage); err != nil {
		if ctx.Err() != nil {
			return domain.AgyUsage{}, ctx.Err()
		}
		if errors.Is(err, sql.ErrNoRows) {
			return domain.AgyUsage{}, ErrProfileIdentityMismatch
		}
		return domain.AgyUsage{}, ErrAccountStore
	}
	return usage, nil
}

func (m *Manager) usageCommand() workspace.Command {
	binary := strings.TrimSpace(m.agyBinary)
	if binary == "" {
		binary = "agy"
	}
	return workspace.Command{
		Executable: binary, Args: []string{"usage", "--json"},
		Env:     map[string]string{"AHA2_AGENT_API_TOKEN": "", "AHA2_AGENT_API_URL": ""},
		Timeout: usageTimeout, KillTree: true, HiddenConsole: true,
		OutputLimit: usageOutputLimit, StdoutLineLimit: usageOutputLimit,
	}
}

func usageResult(result workspace.Result, err error, email string) ([]domain.AgyUsageGroup, error) {
	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return nil, err
	case errors.Is(err, exec.ErrNotFound), errors.Is(err, os.ErrNotExist), errors.Is(err, workspace.ErrAgyBootstrapUnavailable):
		return nil, ErrUsageUnavailable
	case err != nil, result.ExitCode != 0:
		return nil, ErrUsageFailed
	case len(result.Stdout) >= usageOutputLimit:
		return nil, ErrUsageOutput
	}
	return parseUsage(result.Stdout, email)
}

// Some versions return only groups. Check every reported identity in
// addition to checking the file credential before and after execution.
type usageIdentity struct {
	Email        string          `json:"email"`
	AccountEmail string          `json:"account_email"`
	UserEmail    string          `json:"user_email"`
	TokenEmail   string          `json:"id_token_email"`
	Account      json.RawMessage `json:"account"`
	User         json.RawMessage `json:"user"`
}

func (id usageIdentity) matches(expected string) bool {
	for _, email := range []string{id.Email, id.AccountEmail, id.UserEmail, id.TokenEmail} {
		if email != "" && normalizeEmail(email) != expected {
			return false
		}
	}
	for _, field := range []json.RawMessage{id.Account, id.User} {
		if len(field) == 0 {
			continue
		}
		var email string
		if json.Unmarshal(field, &email) != nil {
			var object struct {
				Email string `json:"email"`
			}
			if json.Unmarshal(field, &object) != nil {
				return false
			}
			email = object.Email
		}
		if normalizeEmail(email) != expected {
			return false
		}
	}
	return true
}

func parseUsage(stdout, email string) ([]domain.AgyUsageGroup, error) {
	var envelope struct {
		usageIdentity
		Status  string `json:"status"`
		Command struct {
			usageIdentity
			Name string `json:"name"`
			Data struct {
				usageIdentity
				Groups []struct {
					Buckets []struct {
						ID string `json:"id"`
						domain.AgyUsageWindow
					} `json:"buckets"`
				} `json:"groups"`
			} `json:"data"`
		} `json:"command"`
	}
	if json.Unmarshal([]byte(stdout), &envelope) != nil ||
		envelope.Status != "SUCCESS" || envelope.Command.Name != "usage" {
		return nil, ErrUsageOutput
	}

	if !envelope.matches(email) || !envelope.Command.matches(email) || !envelope.Command.Data.matches(email) {
		return nil, ErrProfileIdentityMismatch
	}

	// Only these quota bucket IDs and typed values reach the API. CLI summary
	// text, group labels, errors and all other fields are untrusted output.
	gemini := domain.AgyUsageGroup{Name: "Gemini Models"}
	thirdParty := domain.AgyUsageGroup{Name: "Claude and GPT models"}
	valid := false
	for _, group := range envelope.Command.Data.Groups {
		for _, bucket := range group.Buckets {
			var window **domain.AgyUsageWindow
			switch bucket.ID {
			case "gemini-weekly":
				window = &gemini.Weekly
			case "gemini-5h":
				window = &gemini.FiveH
			case "3p-weekly":
				window = &thirdParty.Weekly
			case "3p-5h":
				window = &thirdParty.FiveH
			default:
				continue
			}
			value := bucket.AgyUsageWindow
			if *window != nil {
				return nil, ErrUsageOutput
			}
			// agy 1.6.4 can report slightly more than 1 for a full bucket.
			if fraction := value.RemainingFraction; fraction != nil {
				if math.IsNaN(*fraction) || math.IsInf(*fraction, 0) || *fraction < -0.05 || *fraction > 1.05 {
					return nil, ErrUsageOutput
				}
				*fraction = min(1, max(0, *fraction))
			}
			if value.ResetTime != nil && (value.ResetTime.IsZero() || value.ResetTime.Equal(time.Unix(0, 0))) {
				value.ResetTime = nil
			}
			valid = valid || value.RemainingFraction != nil || value.Disabled
			*window = &value
		}
	}
	var groups []domain.AgyUsageGroup
	for _, group := range []domain.AgyUsageGroup{gemini, thirdParty} {
		if group.Weekly != nil || group.FiveH != nil {
			groups = append(groups, group)
		}
	}
	if !valid {
		return nil, ErrUsageOutput
	}
	return groups, nil
}
