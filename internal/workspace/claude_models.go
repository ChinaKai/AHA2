package workspace

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

const claudeInitializeRequest = `{"type":"control_request","request_id":"aha-claude-models","request":{"subtype":"initialize"}}` + "\n"

// claudeAuthState is the result of the `claude auth status --json` probe in the
// same environment a native Claude run gets. Status is logged_in,
// not_logged_in or unknown; Detail explains anything that is not logged_in and
// is already redacted for display.
type claudeAuthState struct {
	Status      string
	LoggedIn    bool
	AuthMethod  string
	APIProvider string
	Detail      string
}

// probeClaudeAuth runs the Claude Code login probe in the environment the
// executor lends a native run: ANTHROPIC_* blanked, plus an optional
// CLAUDE_CODE_OAUTH_TOKEN borrowed from a login shell. Detection and runtime
// selection must ask the same question, or one of them reports a login the
// other cannot use.
func probeClaudeAuth(ctx context.Context, runner Runner, item domain.Workspace, credential map[string]string) claudeAuthState {
	authResult, authErr := runDetectionCommand(ctx, item, runner, Command{
		Executable: "claude", Args: []string{"auth", "status", "--json"}, Dir: item.RootPath,
		Env: claudeProbeEnvironment(credential), Timeout: 20 * time.Second,
	})
	// "unknown" is all the Web UI can render as "detection not finished", so a
	// failed probe carries the reason too. Without it a timeout, a missing HOME
	// and an unparsable reply are indistinguishable to the operator.
	if strings.TrimSpace(authResult.Stdout) == "" {
		return claudeAuthState{Status: "unknown", Detail: claudeAuthFailure(item, authResult, authErr)}
	}
	// A non-zero exit code is not a failure signal here: `claude auth status
	// --json` prints the complete status and still exits 1 for a logged-out
	// account, so the reply is the authority and the exit code is deliberately
	// ignored. Keying off the exit code reported every logged-out machine as
	// "unknown" -- a different message from "not logged in" -- which sent the
	// operator looking for a detection failure that had never happened.
	var status struct {
		LoggedIn    bool   `json:"loggedIn"`
		AuthMethod  string `json:"authMethod"`
		APIProvider string `json:"apiProvider"`
	}
	if err := json.Unmarshal([]byte(authResult.Stdout), &status); err != nil {
		return claudeAuthState{Status: "unknown", Detail: claudeAuthFailure(item, authResult, err)}
	}
	// A readable logged-out reply is a normal status, not a probe failure, so it
	// carries no Detail: detection's auth_error is reserved for replies it could
	// not read. Callers that need to explain the status phrase it themselves.
	state := claudeAuthState{Status: "not_logged_in", AuthMethod: status.AuthMethod, APIProvider: status.APIProvider}
	if status.LoggedIn {
		state.Status, state.LoggedIn = "logged_in", true
	}
	return state
}

// ClaudeNativeAuthAvailable reports whether the machine behind item can
// authenticate a Claude Code native run right now.
//
// A native run depends on the operator's own Claude Code login, which may live
// in a credentials file or in a shell profile. This repeats the probe detection
// uses, in the same non-interactive environment the executor lends the run, so
// true means the execution path can authenticate -- not merely that a model is
// listed in the catalog.
//
// Every uncertain outcome (missing CLI, timeout, empty or unparsable reply,
// logged out) is unavailable. Runtime selection treats this as fail closed:
// choosing a runtime that cannot authenticate only moves the failure to the
// first Turn.
func ClaudeNativeAuthAvailable(ctx context.Context, item domain.Workspace) (bool, string) {
	return claudeNativeAuthAvailableWithRunner(ctx, RunnerFor(item), item)
}

func claudeNativeAuthAvailableWithRunner(ctx context.Context, runner Runner, item domain.Workspace) (bool, string) {
	state := probeClaudeAuth(ctx, runner, item, ClaudeCredentialEnvironment(ctx, runner, item))
	if state.LoggedIn {
		return true, ""
	}
	if state.Status == "not_logged_in" {
		return false, "Claude Code 当前未登录"
	}
	detail := strings.TrimSpace(state.Detail)
	if detail == "" {
		detail = "Claude Code 登录状态未知"
	}
	return false, detail
}

func probeClaudeBackend(ctx context.Context, runner Runner, item domain.Workspace) (map[string]any, bool) {
	result, err := runDetectionCommand(ctx, item, runner, Command{
		Executable: "claude", Args: []string{"--version"}, Dir: item.RootPath, Timeout: 20 * time.Second,
	})
	if err != nil || result.ExitCode != 0 {
		if commandUnavailable(result, err) {
			return probeResult(probeNotInstalled, ""), false
		}
		message := "Claude 检测执行失败: " + safeProbeDetail(item, result, err)
		return probeResult(probeExecutionFailed, message), true
	}
	version := strings.TrimSpace(result.Stdout)
	if version == "" {
		version = strings.TrimSpace(result.Stderr)
	}
	probe := map[string]any{"status": probeReady, "version": safeDisplayText(item, version)}
	// The operator's login may live in a shell profile rather than Claude Code's
	// credentials file. Lending that value to the probe keeps this report honest:
	// without it the workspace reads as logged out even though the operator's own
	// claude works, and the two disagree for no reason the operator can see.
	credential := ClaudeCredentialEnvironment(ctx, runner, item)
	auth := probeClaudeAuth(ctx, runner, item, credential)
	probe["auth_status"] = auth.Status
	if auth.Detail != "" {
		probe["auth_error"] = auth.Detail
	}
	if auth.AuthMethod != "" {
		probe["auth_method"] = safeDisplayText(item, auth.AuthMethod)
	}
	if auth.APIProvider != "" {
		probe["api_provider"] = safeDisplayText(item, auth.APIProvider)
	}
	if !auth.LoggedIn {
		return probe, false
	}
	models, modelErr := detectClaudeModels(ctx, runner, item, credential)
	if modelErr != nil {
		probe["models_error"] = safeDisplayText(item, modelErr.Error())
		return probe, false
	}
	probe["models"] = models
	probe["models_updated_at"] = time.Now().UTC()
	return probe, false
}

func detectClaudeModels(ctx context.Context, runner Runner, item domain.Workspace, credential map[string]string) ([]domain.ClaudeModelOption, error) {
	result, err := runDetectionCommand(ctx, item, runner, Command{
		Executable: "claude",
		Args: []string{
			"--input-format", "stream-json",
			"--output-format", "stream-json",
			"--verbose",
		},
		Dir: item.RootPath, Env: claudeProbeEnvironment(credential), Stdin: claudeInitializeRequest,
		Timeout: 20 * time.Second,
	})
	if err != nil {
		return nil, err
	}
	if result.ExitCode != 0 {
		return nil, fmt.Errorf("%s", safeProbeDetail(item, result, err))
	}
	return parseClaudeModelResponse(result.Stdout)
}

func parseClaudeModelResponse(output string) ([]domain.ClaudeModelOption, error) {
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var envelope struct {
			Type     string `json:"type"`
			Response struct {
				Subtype string `json:"subtype"`
				Error   string `json:"error"`
				Payload struct {
					Models []struct {
						Value                    string   `json:"value"`
						ResolvedModel            string   `json:"resolvedModel"`
						DisplayName              string   `json:"displayName"`
						Description              string   `json:"description"`
						SupportsEffort           bool     `json:"supportsEffort"`
						SupportedEffortLevels    []string `json:"supportedEffortLevels"`
						SupportsAdaptiveThinking bool     `json:"supportsAdaptiveThinking"`
						SupportsFastMode         bool     `json:"supportsFastMode"`
						SupportsAutoMode         bool     `json:"supportsAutoMode"`
					} `json:"models"`
				} `json:"response"`
			} `json:"response"`
		}
		if json.Unmarshal([]byte(line), &envelope) != nil || envelope.Type != "control_response" {
			continue
		}
		if envelope.Response.Subtype != "success" {
			if envelope.Response.Error != "" {
				return nil, fmt.Errorf("%s", envelope.Response.Error)
			}
			return nil, fmt.Errorf("Claude initialize request failed")
		}
		models := make([]domain.ClaudeModelOption, 0, len(envelope.Response.Payload.Models))
		for _, model := range envelope.Response.Payload.Models {
			wireModel := strings.TrimSpace(model.Value)
			displayName := strings.TrimSpace(model.DisplayName)
			if wireModel == "" {
				continue
			}
			if displayName == "" {
				displayName = wireModel
			}
			models = append(models, domain.ClaudeModelOption{
				WireModel: wireModel, ResolvedModel: strings.TrimSpace(model.ResolvedModel),
				DisplayName: displayName, Description: strings.TrimSpace(model.Description),
				SupportsEffort: model.SupportsEffort, SupportedEffortLevels: model.SupportedEffortLevels,
				SupportsAdaptiveThinking: model.SupportsAdaptiveThinking,
				SupportsFastMode:         model.SupportsFastMode, SupportsAutoMode: model.SupportsAutoMode,
			})
		}
		if len(models) == 0 {
			return nil, fmt.Errorf("Claude returned no available models")
		}
		return models, nil
	}
	return nil, fmt.Errorf("Claude returned no initialize response")
}

func ClaudeModelsFromCapabilities(capabilities map[string]any) []domain.ClaudeModelOption {
	probe, ok := capabilities["claude"].(map[string]any)
	if !ok {
		return nil
	}
	raw, err := json.Marshal(probe["models"])
	if err != nil {
		return nil
	}
	var models []domain.ClaudeModelOption
	if json.Unmarshal(raw, &models) != nil {
		return nil
	}
	return models
}

// claudeAuthFailure describes why the auth probe produced no usable status.
// safeProbeDetail can only surface stderr or the exit code, so an empty reply
// with exit code 0 -- the shape a killed or silently-denied process leaves
// behind -- would otherwise read as the unhelpful "exit code 0".
func claudeAuthFailure(item domain.Workspace, result Result, err error) string {
	detail := safeProbeDetail(item, result, err)
	if strings.TrimSpace(result.Stdout) != "" || detail != "exit code 0" {
		return "claude auth status: " + detail
	}
	return "claude auth status 未返回任何内容（退出码 0）：命令可能被提前终止或输出被拦截"
}

func claudeNativeEnvironment() map[string]string {
	return map[string]string{
		"ANTHROPIC_API_KEY":    "",
		"ANTHROPIC_AUTH_TOKEN": "",
		"ANTHROPIC_BASE_URL":   "",
		"ANTHROPIC_MODEL":      "",
	}
}
