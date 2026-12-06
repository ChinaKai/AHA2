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

func CodexModelsFromCapabilities(capabilities map[string]any) []domain.CodexModelOption {
	probe, ok := capabilities["codex"].(map[string]any)
	if !ok || probe["status"] != probeReady {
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
