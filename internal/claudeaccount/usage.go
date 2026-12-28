package claudeaccount

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/proxyconfig"
	"github.com/ChinaKai/AHA2/internal/workspace"
)

const (
	defaultUsageEndpoint  = "https://api.anthropic.com/api/oauth/usage"
	fallbackClaudeVersion = "2.1.220"
	usageTimeout          = 15 * time.Second
)

var (
	errUsageCredential    = errors.New("凭据已过期或无效，请重新登录或导入")
	errUsageAccessExpired = errors.New("access token 已过期，暂无法查询额度。下次运行 Task 时 Claude CLI 会尝试自动续期")
	errUsageUnauthorized  = errors.New("Claude 拒绝了当前 access token，暂无法查询额度。下次运行 Task 时 Claude CLI 会尝试自动续期")
	errUsageScope         = errors.New("当前 Claude 凭据缺少 user:profile 权限，暂不支持额度查询")
	errUsageCheck         = errors.New("暂时无法校验 Claude 凭据，请稍后重试")
	errUsageResponse      = errors.New("Claude 返回的额度数据无效或暂不可用")
	claudeVersion         = regexp.MustCompile(`^([0-9]{1,6}\.[0-9]{1,6}\.[0-9]{1,6})\s+\(Claude Code\)$`)
)

func (m *Manager) Refresh(ctx context.Context, id string) (domain.ClaudeAccount, error) {
	return m.refreshUsage(ctx, id, true, false)
}

func (m *Manager) RefreshLocal(ctx context.Context, id string) (domain.ClaudeAccount, error) {
	return m.refreshUsage(ctx, id, false, true)
}

func (m *Manager) refreshUsage(ctx context.Context, id string, validateStatus, local bool) (domain.ClaudeAccount, error) {
	// Turns and refreshes share the account lock. A busy account fails fast
	// without starting another query or accessing the active Claude profile.
	unlock, err := m.lockAccount(ctx, id, false)
	if err != nil {
		if errors.Is(err, ErrInUse) {
			// The current lock holder may still be using a pending account.
			if _, accountErr := m.activeAccount(ctx, id); accountErr != nil {
				return domain.ClaudeAccount{}, accountErr
			}
		}
		return domain.ClaudeAccount{}, err
	}
	defer unlock()
	item, raw, err := m.credential(ctx, id)
	if err != nil {
		return item, err
	}
	var usage *domain.ClaudeAccountUsage
	var status string
	if local {
		saved, parseErr := parseCredential(raw)
		before, readErr := m.localCredential()
		if parseErr != nil || readErr != nil || saved.AccessToken != before.AccessToken {
			return item, ErrLocalUnavailable
		}
		// The host CLI owns renewal. Never run the managed recovery path
		// on its credential, or mark a managed login invalid on its behalf.
		usage, err = m.queryUsage(ctx, before)
		after, readErr := m.localCredential()
		if readErr != nil || after.AccessToken != before.AccessToken {
			return item, ErrLocalUnavailable
		}
	} else {
		usage, status, err = m.usageForCredential(ctx, item, raw, validateStatus)
	}
	if ctx.Err() != nil {
		return item, ctx.Err()
	}
	var usageError string
	if err != nil {
		usageError = err.Error()
	}
	if err := m.store.UpdateClaudeAccountUsage(ctx, id, usage, usageError, status, time.Now().UTC()); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return domain.ClaudeAccount{}, ErrUnavailable
		}
		return item, ErrStorage
	}
	return m.activeAccount(ctx, id)
}

func (m *Manager) usageForCredential(ctx context.Context, item domain.ClaudeAccount, raw string, validateStatus bool) (*domain.ClaudeAccountUsage, string, error) {
	credential, err := parseCredential(raw)
	if err != nil {
		return nil, "", errUsageCredential
	}
	usage, err := m.queryUsage(ctx, credential)
	switch {
	case err == errUsageAccessExpired || err == errUsageUnauthorized:
		if !validateStatus {
			if credential.RefreshToken == "" {
				err = errUsageCredential
			}
			return nil, "", err
		}
		if credential.RefreshToken == "" {
			return nil, "invalid", errUsageCredential
		}
		return m.retryUsageAfterCredentialCheck(ctx, item, raw)
	case validateStatus && (err == nil || err == errUsageScope):
		return usage, "ready", err
	default:
		return usage, "", err
	}
}

func (m *Manager) retryUsageAfterCredentialCheck(ctx context.Context, item domain.ClaudeAccount, raw string) (*domain.ClaudeAccountUsage, string, error) {
	verified, err := m.recheckCredential(ctx, raw)
	if errors.Is(err, errClaudeLoggedOut) {
		return nil, "invalid", errUsageCredential
	}
	if err != nil {
		return nil, "", errUsageCheck
	}
	credential, err := parseCredential(verified)
	if err != nil {
		return nil, "", errUsageCheck
	}
	if credential.ExpiresAt <= time.Now().UnixMilli() {
		return nil, "ready", errUsageAccessExpired
	}
	if verified != raw {
		original, _ := parseCredential(raw)
		rotated := credential.AccessToken != original.AccessToken || credential.RefreshToken != original.RefreshToken || credential.ExpiresAt != original.ExpiresAt
		if m.secrets.PutClaudeCredential(item.CredentialRef, verified) != nil ||
			(rotated && m.store.NoteNativeRefresh(ctx, "claude", item.ID, item.CredentialRef, time.Now().UTC()) != nil) {
			return nil, "", errors.New("无法保存续期后的 Claude 凭据，请稍后重试")
		}
	}
	usage, err := m.queryUsage(ctx, credential)
	return usage, "ready", err
}

func (m *Manager) queryUsage(ctx context.Context, credential oauthCredential) (*domain.ClaudeAccountUsage, error) {
	if len(credential.Scopes) > 0 && !slices.Contains(credential.Scopes, "user:profile") {
		return nil, errUsageScope
	}
	if credential.ExpiresAt <= time.Now().UnixMilli() {
		return nil, errUsageAccessExpired
	}
	ctx, cancel := context.WithTimeout(ctx, usageTimeout)
	defer cancel()
	client, err := m.usageClient(ctx)
	if err != nil {
		return nil, errors.New("无法配置 Claude 额度查询的共享代理")
	}
	defer client.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, m.usageEndpoint, nil)
	if err != nil {
		return nil, errors.New("Claude 额度查询地址无效")
	}
	req.Header.Set("Authorization", "Bearer "+credential.AccessToken)
	req.Header.Set("anthropic-beta", "oauth-2025-04-20")
	req.Header.Set("User-Agent", "claude-code/"+m.usageClientVersion(ctx))
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, errors.New("无法连接 Claude 额度服务，请稍后重试")
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
		return decodeUsage(resp.Body)
	case http.StatusUnauthorized:
		return nil, errUsageUnauthorized
	case http.StatusTooManyRequests:
		return nil, usageRateLimitError(resp.Header.Get("Retry-After"), time.Now())
	default:
		return nil, fmt.Errorf("Claude 额度查询失败（HTTP %d）", resp.StatusCode)
	}
}

func (m *Manager) usageClient(ctx context.Context) (*http.Client, error) {
	base := &http.Client{Timeout: usageTimeout}
	var client *http.Client
	var err error
	if runtime, ok := m.proxy.(interface {
		Client(context.Context, *http.Client) (*http.Client, error)
	}); ok {
		client, err = runtime.Client(ctx, base)
	} else {
		settings, configErr := m.store.ProxySettings(ctx)
		if configErr != nil {
			return nil, configErr
		}
		client, err = proxyconfig.Client(base, settings)
	}
	if err != nil {
		return nil, err
	}
	configured := *client
	configured.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &configured, nil
}

func (m *Manager) usageClientVersion(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	binary, err := workspace.ResolveNativeClaude(ctx, m.runner, m.binary, "")
	if err != nil {
		return fallbackClaudeVersion
	}
	env := make(map[string]string)
	workspace.ManagedClaudeEnvironment(env)
	result, err := m.runner.Run(ctx, workspace.Command{
		Executable: binary, Args: []string{"--version"}, Env: env, OutputLimit: 1024, KillTree: true, HiddenConsole: true,
	}, nil)
	if err == nil && result.ExitCode == 0 {
		if matches := claudeVersion.FindStringSubmatch(strings.TrimSpace(result.Stdout)); matches != nil {
			return matches[1]
		}
	}
	return fallbackClaudeVersion
}

func usageRateLimitError(header string, now time.Time) error {
	const message = "额度查询过于频繁，请稍后重试"
	header = strings.TrimSpace(header)
	seconds, err := strconv.ParseUint(header, 10, 32)
	if err != nil {
		seconds = 0
		if date, err := http.ParseTime(header); err == nil && date.After(now) {
			seconds = uint64(math.Ceil(date.Sub(now).Seconds()))
		}
	}
	if seconds > 0 {
		return fmt.Errorf("%s（%d 秒后）", message, seconds)
	}
	return errors.New(message)
}

type usageWindow struct {
	Utilization *float64 `json:"utilization"`
	ResetsAt    string   `json:"resets_at"`
	IsEnabled   *bool    `json:"is_enabled"`
}

func (window *usageWindow) normalized() *domain.ClaudeUsageWindow {
	if window == nil || window.Utilization == nil || (window.IsEnabled != nil && !*window.IsEnabled) {
		return nil
	}
	result := normalizeUsageWindow(*window.Utilization, window.ResetsAt)
	return &result
}

func normalizeUsageWindow(utilization float64, reset string) domain.ClaudeUsageWindow {
	result := domain.ClaudeUsageWindow{Utilization: utilization, RemainingPercent: min(100, max(0, 100-utilization))}
	if resetsAt, err := time.Parse(time.RFC3339Nano, reset); err == nil {
		result.ResetsAt = resetsAt.UTC().Format(time.RFC3339Nano)
	}
	return result
}

type scopedUsageLimit struct {
	Kind           string          `json:"kind"`
	Percent        json.RawMessage `json:"percent"`
	PercentPrecise json.RawMessage `json:"percent_precise"`
	ResetsAt       json.RawMessage `json:"resets_at"`
	Scope          *struct {
		Model *struct {
			DisplayName string `json:"display_name"`
		} `json:"model"`
	} `json:"scope"`
}

func (limit scopedUsageLimit) normalized() (domain.ClaudeScopedUsageWindow, bool) {
	if limit.Kind != "weekly_scoped" || limit.Scope == nil || limit.Scope.Model == nil {
		return domain.ClaudeScopedUsageWindow{}, false
	}
	name := strings.TrimSpace(strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return -1
		}
		return r
	}, limit.Scope.Model.DisplayName))
	if name == "" {
		return domain.ClaudeScopedUsageWindow{}, false
	}
	const maxNameRunes = 64
	runes := []rune(name)
	if len(runes) > maxNameRunes {
		name = strings.TrimSpace(string(runes[:maxNameRunes]))
	}
	for _, raw := range []json.RawMessage{limit.PercentPrecise, limit.Percent} {
		utilization, err := strconv.ParseFloat(string(raw), 64)
		if err == nil && !math.IsNaN(utilization) && !math.IsInf(utilization, 0) {
			var reset string
			_ = json.Unmarshal(limit.ResetsAt, &reset)
			window := normalizeUsageWindow(utilization, reset)
			return domain.ClaudeScopedUsageWindow{
				DisplayName: name, Utilization: window.Utilization,
				RemainingPercent: window.RemainingPercent, ResetsAt: window.ResetsAt,
			}, true
		}
	}
	return domain.ClaudeScopedUsageWindow{}, false
}

func decodeUsage(body io.Reader) (*domain.ClaudeAccountUsage, error) {
	const limit = 1 << 20
	data, err := io.ReadAll(io.LimitReader(body, limit))
	if err != nil || len(data) == limit {
		return nil, errUsageResponse
	}
	var payload struct {
		FiveHour       *usageWindow    `json:"five_hour"`
		SevenDay       *usageWindow    `json:"seven_day"`
		SevenDayOpus   *usageWindow    `json:"seven_day_opus"`
		SevenDaySonnet *usageWindow    `json:"seven_day_sonnet"`
		ExtraUsage     *usageWindow    `json:"extra_usage"`
		Limits         json.RawMessage `json:"limits"`
	}
	if json.Unmarshal(data, &payload) != nil {
		return nil, errUsageResponse
	}
	usage := &domain.ClaudeAccountUsage{
		FiveHour: payload.FiveHour.normalized(), SevenDay: payload.SevenDay.normalized(),
		SevenDayOpus: payload.SevenDayOpus.normalized(), SevenDaySonnet: payload.SevenDaySonnet.normalized(),
		ExtraUsage: payload.ExtraUsage.normalized(),
	}
	var limits []json.RawMessage
	if json.Unmarshal(payload.Limits, &limits) == nil {
		seen := map[string]bool{"opus": usage.SevenDayOpus != nil, "sonnet": usage.SevenDaySonnet != nil}
		for _, raw := range limits {
			var limit scopedUsageLimit
			if json.Unmarshal(raw, &limit) != nil {
				continue
			}
			window, ok := limit.normalized()
			if !ok {
				continue
			}
			key := strings.ToLower(window.DisplayName)
			if !seen[key] {
				usage.ModelLimits = append(usage.ModelLimits, window)
				seen[key] = true
			}
		}
	}
	if usage.IsEmpty() {
		return nil, errUsageResponse
	}
	return usage, nil
}
