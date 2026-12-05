package agyaccount

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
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

type Usage struct {
	Groups    []UsageGroup `json:"groups"`
	CheckedAt time.Time    `json:"checked_at"`
}

type UsageGroup struct {
	Name   string       `json:"name"`
	Weekly *UsageWindow `json:"weekly,omitempty"`
	FiveH  *UsageWindow `json:"5h,omitempty"`
}

type UsageWindow struct {
	RemainingFraction *float64   `json:"remaining_fraction,omitempty"`
	ResetTime         *time.Time `json:"reset_time,omitempty"`
	Disabled          bool       `json:"disabled"`
}

func (m *Manager) CheckLocalUsage(ctx context.Context, expectedEmail string) (Usage, error) {
	if !m.usageMu.TryLock() {
		return Usage{}, ErrUsageBusy
	}
	defer m.usageMu.Unlock()
	if time.Since(m.lastUsageStarted) < usageInterval {
		return Usage{}, ErrUsageBusy
	}

	email, err := m.localEmail()
	if err != nil {
		return Usage{}, err
	}
	if normalizeEmail(expectedEmail) != email {
		return Usage{}, ErrLocalLoginChanged
	}
	if err := ctx.Err(); err != nil {
		return Usage{}, err
	}

	binary := strings.TrimSpace(m.agyBinary)
	if binary == "" {
		binary = "agy"
	}
	m.lastUsageStarted = time.Now()
	result, err := (workspace.LocalRunner{}).Run(ctx, workspace.Command{
		Executable: binary,
		Args:       []string{"usage", "--json", "--log-file", os.DevNull},
		Env:        map[string]string{"AHA2_AGENT_API_TOKEN": "", "AHA2_AGENT_API_URL": ""},
		Timeout:    usageTimeout, KillTree: true,
		OutputLimit: usageOutputLimit, StdoutLineLimit: usageOutputLimit,
	}, nil)
	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return Usage{}, err
	case errors.Is(err, exec.ErrNotFound), errors.Is(err, os.ErrNotExist):
		return Usage{}, ErrUsageUnavailable
	case err != nil, result.ExitCode != 0:
		return Usage{}, ErrUsageFailed
	case len(result.Stdout) >= usageOutputLimit:
		return Usage{}, ErrUsageOutput
	}
	groups, err := parseUsage(result.Stdout)
	if err != nil {
		return Usage{}, err
	}
	// A login can be replaced while the CLI is running. Never show its result
	// on a card whose email differs from the server's current login.
	if current, err := m.localEmail(); err != nil || current != email {
		return Usage{}, ErrLocalLoginChanged
	}
	return Usage{Groups: groups, CheckedAt: time.Now().UTC()}, nil
}

func parseUsage(stdout string) ([]UsageGroup, error) {
	var envelope struct {
		Status  string `json:"status"`
		Command struct {
			Name string `json:"name"`
			Data struct {
				Groups []struct {
					Buckets []struct {
						ID string `json:"id"`
						UsageWindow
					} `json:"buckets"`
				} `json:"groups"`
			} `json:"data"`
		} `json:"command"`
	}
	if json.Unmarshal([]byte(stdout), &envelope) != nil ||
		envelope.Status != "SUCCESS" || envelope.Command.Name != "usage" {
		return nil, ErrUsageOutput
	}

	// Only these quota bucket IDs and typed values reach the API. CLI summary
	// text, group labels, errors and all other fields are untrusted output.
	gemini := UsageGroup{Name: "Gemini Models"}
	thirdParty := UsageGroup{Name: "Claude and GPT models"}
	for _, group := range envelope.Command.Data.Groups {
		for _, bucket := range group.Buckets {
			var window **UsageWindow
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
			value := bucket.UsageWindow
			if fraction := value.RemainingFraction; *window != nil || (fraction != nil && (*fraction < 0 || *fraction > 1)) {
				return nil, ErrUsageOutput
			}
			if value.ResetTime != nil && (value.ResetTime.IsZero() || value.ResetTime.Equal(time.Unix(0, 0))) {
				value.ResetTime = nil
			}
			*window = &value
		}
	}
	var groups []UsageGroup
	for _, group := range []UsageGroup{gemini, thirdParty} {
		if group.Weekly != nil || group.FiveH != nil {
			groups = append(groups, group)
		}
	}
	if len(groups) == 0 {
		return nil, ErrUsageOutput
	}
	return groups, nil
}
