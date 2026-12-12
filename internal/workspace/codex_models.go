package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

const (
	CodexAuthStatusLoggedIn    = "logged_in"
	CodexAuthStatusNotLoggedIn = "not_logged_in"
	CodexAuthStatusUnknown     = "unknown"
)

func populateCodexCapabilities(ctx context.Context, runner Runner, item domain.Workspace, probe map[string]any) {
	delete(probe, "auth_error")
	delete(probe, "models")
	delete(probe, "models_error")
	delete(probe, "models_updated_at")

	authStatus, authError := probeCodexAuth(ctx, runner, item)
	probe["auth_status"] = authStatus
	if authError != "" {
		probe["auth_error"] = safeDisplayText(item, authError)
	}
	if authStatus != CodexAuthStatusLoggedIn {
		return
	}
	populateCodexModels(ctx, runner, item, probe)
}

func probeCodexAuth(ctx context.Context, runner Runner, item domain.Workspace) (string, string) {
	// Never save, log, or echo login status stdout/stderr: it may include account data.
	result, err := runDetectionCommand(ctx, item, runner, Command{
		Executable: "codex", Args: []string{"login", "status"}, Dir: item.RootPath,
		Timeout: 10 * time.Second, OutputLimit: 4096, KillTree: true,
	})
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return CodexAuthStatusUnknown, "检测 Codex CLI 登录状态超时"
	case errors.Is(err, context.Canceled) || ctx.Err() != nil:
		return CodexAuthStatusUnknown, "检测 Codex CLI 登录状态已取消"
	case (err != nil || result.ExitCode != 0) && commandUnavailable(result, err):
		return CodexAuthStatusUnknown, "找不到 Codex CLI 登录状态检测命令"
	case err != nil:
		return CodexAuthStatusUnknown, "无法检测 Codex CLI 登录状态"
	case result.ExitCode == 0:
		return CodexAuthStatusLoggedIn, ""
	case isCodexLoginUnsupported(result):
		return CodexAuthStatusUnknown, fmt.Sprintf("codex login status 执行失败（退出码 %d），请确认 CLI 支持此命令", result.ExitCode)
	case result.ExitCode == 1 || isCodexNotLoggedInOutput(result):
		return CodexAuthStatusNotLoggedIn, ""
	default:
		return CodexAuthStatusUnknown, fmt.Sprintf("codex login status 执行失败（退出码 %d）", result.ExitCode)
	}
}

func isCodexLoginUnsupported(result Result) bool {
	text := strings.ToLower(result.Stdout + "\n" + result.Stderr)
	return strings.Contains(text, "unrecognized subcommand") ||
		strings.Contains(text, "unknown subcommand") ||
		strings.Contains(text, "unknown command") ||
		strings.Contains(text, "unexpected argument") ||
		strings.Contains(text, "invalid subcommand")
}

func isCodexNotLoggedInOutput(result Result) bool {
	text := strings.ToLower(result.Stdout + "\n" + result.Stderr)
	return strings.Contains(text, "not logged in") ||
		strings.Contains(text, "no credentials") ||
		strings.Contains(text, "login required") ||
		strings.Contains(text, "unauthenticated")
}

func populateCodexModels(ctx context.Context, runner Runner, item domain.Workspace, probe map[string]any) {
	// The bundled catalog is available without refreshing from the service.
	result, err := runDetectionCommand(ctx, item, runner, Command{
		Executable: "codex", Args: []string{"debug", "models", "--bundled"}, Dir: item.RootPath,
		Timeout: 10 * time.Second, OutputLimit: 4 << 20, KillTree: true,
	})
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		probe["models_error"] = "读取 Codex CLI 模型目录超时"
	case (err != nil || result.ExitCode != 0) && commandUnavailable(result, err):
		probe["models_error"] = "找不到 Codex CLI 模型探测命令"
	case result.ExitCode != 0:
		probe["models_error"] = fmt.Sprintf("codex debug models 执行失败（退出码 %d），请确认 CLI 支持此命令", result.ExitCode)
	case err != nil:
		probe["models_error"] = "无法读取 Codex CLI 模型目录"
	default:
		models, err := parseCodexModelCatalog(result.Stdout)
		if err != nil {
			probe["models_error"] = err.Error()
			return
		}
		probe["models"] = models
		probe["models_updated_at"] = time.Now().UTC()
	}
}

func parseCodexModelCatalog(output string) ([]domain.CodexModelOption, error) {
	var catalog struct {
		Models []struct {
			Slug                     string `json:"slug"`
			Visibility               string `json:"visibility"`
			SupportedInAPI           bool   `json:"supported_in_api"`
			Priority                 int    `json:"priority"`
			DisplayName              string `json:"display_name"`
			ContextWindow            int64  `json:"context_window"`
			MaxContextWindow         int64  `json:"max_context_window"`
			DefaultReasoningLevel    string `json:"default_reasoning_level"`
			SupportedReasoningLevels []struct {
				Effort string `json:"effort"`
			} `json:"supported_reasoning_levels"`
			ServiceTiers         *[]domain.CodexServiceTier `json:"service_tiers"`
			AdditionalSpeedTiers *[]string                  `json:"additional_speed_tiers"`
		} `json:"models"`
	}
	if json.Unmarshal([]byte(output), &catalog) != nil || catalog.Models == nil {
		return nil, fmt.Errorf("无法解析 Codex CLI 模型目录")
	}
	sort.SliceStable(catalog.Models, func(i, j int) bool {
		return catalog.Models[i].Priority < catalog.Models[j].Priority
	})
	models := make([]domain.CodexModelOption, 0, len(catalog.Models))
	seen := map[string]bool{domain.CodexDefaultWireModel: true}
	for _, entry := range catalog.Models {
		slug := strings.TrimSpace(entry.Slug)
		if entry.Visibility != "list" || !entry.SupportedInAPI || slug == "" || seen[slug] {
			continue
		}
		seen[slug] = true
		model := domain.CodexModelOption{
			WireModel: slug, DisplayName: strings.TrimSpace(entry.DisplayName),
			ContextWindow: entry.ContextWindow, MaxContextWindow: entry.MaxContextWindow,
			DefaultEffort: strings.TrimSpace(entry.DefaultReasoningLevel),
			ServiceTiers:  domain.CodexServiceTiersFromCatalog(entry.ServiceTiers, entry.AdditionalSpeedTiers),
		}
		if model.DisplayName == "" {
			model.DisplayName = slug
		}
		for _, level := range entry.SupportedReasoningLevels {
			if effort := strings.TrimSpace(level.Effort); effort != "" {
				model.ReasoningEfforts = append(model.ReasoningEfforts, effort)
			}
		}
		models = append(models, model)
	}
	if len(models) == 0 {
		return nil, fmt.Errorf("Codex CLI 模型目录中没有可选模型")
	}
	return models, nil
}

func CodexAuthStatusFromCapabilities(capabilities map[string]any) (string, string) {
	probe, ok := capabilities["codex"].(map[string]any)
	if !ok || probe["status"] != probeReady {
		return "", ""
	}
	status, _ := probe["auth_status"].(string)
	status = strings.TrimSpace(status)
	authError, _ := probe["auth_error"].(string)
	authError = strings.TrimSpace(authError)
	switch status {
	case CodexAuthStatusLoggedIn, CodexAuthStatusNotLoggedIn, CodexAuthStatusUnknown:
		return status, authError
	default:
		return CodexAuthStatusUnknown, authError
	}
}

func CodexModelsFromCapabilities(capabilities map[string]any) []domain.CodexModelOption {
	probe, ok := capabilities["codex"].(map[string]any)
	if !ok || probe["status"] != probeReady || probe["auth_status"] != CodexAuthStatusLoggedIn {
		return nil
	}
	raw, err := json.Marshal(probe["models"])
	if err != nil {
		return nil
	}
	var models []domain.CodexModelOption
	if json.Unmarshal(raw, &models) != nil {
		return nil
	}
	return models
}
