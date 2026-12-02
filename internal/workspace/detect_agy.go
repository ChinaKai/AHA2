package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

var (
	agyVersionPattern = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(?:[-+][A-Za-z0-9.-]{1,64})?$`)
	agyModelIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/+@-]{0,159}$`)
)

func probeAgyBackend(ctx context.Context, runner Runner, item domain.Workspace, binary string) (map[string]any, bool) {
	binary = strings.TrimSpace(binary)
	if binary == "" {
		binary = "agy"
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	version, err := runner.Run(ctx, Command{
		Executable: binary, Args: []string{"--version"}, Dir: item.RootPath,
		Timeout: 5 * time.Second, OutputLimit: 512, KillTree: true,
	}, nil)
	if commandUnavailable(version, err) {
		return probeResult(probeNotInstalled, "请确认 Workspace 主机已安装 agy，且检测能找到该命令。"), false
	}
	versionText := strings.TrimSpace(version.Stdout)
	if versionText == "" {
		versionText = strings.TrimSpace(version.Stderr)
	}
	if err != nil || version.ExitCode != 0 || !agyVersionPattern.MatchString(versionText) {
		return probeResult(probeExecutionFailed, "agy 版本检测失败，请在 Workspace 主机上检查 agy --version。"), true
	}
	probe := map[string]any{"version": versionText}
	fail := func(status, message string) (map[string]any, bool) {
		probe["status"], probe["error"] = status, message
		return probe, status == probeExecutionFailed
	}

	// The probe sends no prompt or login request and registers no MCP tools.
	// session/new can still write local CLI state. Linux mounts it read-only;
	// other hosts reuse the existing login without filesystem isolation, so
	// the CLI may persist its session bookkeeping on those hosts.
	windows := IsWindowsRunner(runner) || isWindowsPlatform(item.Platform)
	command := Command{
		Executable: binary, Dir: item.RootPath, Timeout: 12 * time.Second,
		Args:     append(AgyACPArgs(windows), "--disable-telemetry", "--include-default-customizations=false"),
		Env:      map[string]string{"AHA2_AGENT_API_TOKEN": "", "AHA2_AGENT_API_URL": ""},
		KillTree: true, OutputLimit: 1024, StdoutLineLimit: 256 * 1024,
	}
	platform := strings.ToLower(strings.TrimSpace(item.Platform))
	if platform == "" {
		switch runner := runner.(type) {
		case WSLRunner:
			platform = "linux"
		case interface{ DetectedPlatform() string }:
			platform = strings.ToLower(runner.DetectedPlatform())
		}
	}
	isolated := !windows && strings.HasPrefix(platform, "linux")
	if isolated {
		command.Executable = "bwrap"
		command.Args = append([]string{
			"--die-with-parent", "--unshare-user", "--unshare-pid", "--ro-bind", "/", "/",
			"--dev", "/dev", "--proc", "/proc", "--remount-ro", "/proc", "--",
			binary,
		}, command.Args...)
	}
	session, reason := readAgyModelCatalog(ctx, runner, command, isolated)
	if reason != "" {
		return fail(probeExecutionFailed, reason)
	}
	ids := make([]string, 0, len(session.Models.Available))
	seen := map[string]bool{}
	for _, model := range session.Models.Available {
		if agyModelIDPattern.MatchString(model.ID) && !seen[model.ID] {
			ids = append(ids, model.ID)
			seen[model.ID] = true
		}
	}
	if len(ids) == 0 || !agyModelIDPattern.MatchString(session.Models.Current) {
		return fail(probeExecutionFailed, "agy ACP 未返回完整模型列表，请确认主机登录状态后刷新 Workspace。")
	}
	probe["status"], probe["model_ids"], probe["current_model_id"] = probeReady, ids, session.Models.Current
	return probe, false
}

func AgyACPArgs(windows bool) []string {
	null := "/dev/null"
	if windows {
		null = "NUL"
	}
	return []string{"acp", "--log-file", null, "--cli_log_file", null}
}

// CheckAgyModel checks the saved host catalog used by pet and channel settings.
func CheckAgyModel(item domain.Workspace, wireModel string) error {
	probe, _ := item.Capabilities["agy"].(map[string]any)
	switch probe["status"] {
	case nil, "":
		return fmt.Errorf("当前 Workspace 未检测到 agy，请先刷新 Workspace 状态")
	case probeNotInstalled:
		return fmt.Errorf("当前 Workspace 主机未安装 agy，或检测找不到该命令")
	case probeReady:
	default:
		if detail, _ := probe["error"].(string); detail != "" {
			return fmt.Errorf("agy 模型检测不可用：%s", detail)
		}
		return fmt.Errorf("agy 模型检测不可用，请刷新 Workspace 状态")
	}
	var ids []string
	switch values := probe["model_ids"].(type) {
	case []string:
		ids = values
	case []any:
		for _, value := range values {
			if id, ok := value.(string); ok && id != "" {
				ids = append(ids, id)
			}
		}
	}
	if len(ids) == 0 {
		return fmt.Errorf("当前 Workspace 未检测到 agy 模型列表，请刷新 Workspace 状态")
	}
	if wireModel != "default" && !slices.Contains(ids, wireModel) {
		return fmt.Errorf("所选模型 %q 不在当前 Workspace 的 agy 模型列表中", wireModel)
	}
	return nil
}

type agyProbeResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

type agyProbeSession struct {
	Models struct {
		Current   string `json:"currentModelId"`
		Available []struct {
			ID string `json:"modelId"`
		} `json:"availableModels"`
	} `json:"models"`
}

func readAgyModelCatalog(ctx context.Context, runner Runner, command Command, isolated bool) (agyProbeSession, string) {
	probeCtx, stop := context.WithCancel(ctx)
	defer stop()
	input := make(chan string, 2)
	input <- `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1,"clientCapabilities":{}}}` + "\n"
	params, _ := json.Marshal(map[string]any{"cwd": command.Dir, "mcpServers": []any{}})
	command.Input = input

	var session agyProbeSession
	var reason string
	nextID := "1"
	finish := func(message string) {
		reason = message
		nextID = ""
		close(input)
		// Once the reply is complete, stop the probe even if the CLI keeps
		// running after EOF. A shutdown error cannot invalidate that reply.
		stop()
	}
	const sessionFailed = "agy ACP 会话检测失败，请检查 Workspace 主机上的 agy 版本及登录状态后刷新。"
	result, err := runner.Run(probeCtx, command, func(line string) {
		if nextID == "" {
			return
		}
		var response agyProbeResponse
		if json.Unmarshal([]byte(line), &response) != nil || response.JSONRPC != "2.0" {
			finish(sessionFailed)
			return
		}
		if string(response.ID) != nextID {
			return
		}
		if response.Error != nil {
			message := strings.ToLower(response.Error.Message)
			if response.Error.Code == -32000 || strings.Contains(message, "not logged in") || strings.Contains(message, "authentication required") {
				finish("Workspace 主机上的 agy 尚未登录或登录已失效，请确认登录状态后刷新。")
			} else {
				finish(sessionFailed)
			}
			return
		}
		if nextID == "1" {
			var initialize struct {
				Version int `json:"protocolVersion"`
			}
			if json.Unmarshal(response.Result, &initialize) != nil || initialize.Version != 1 {
				finish("agy ACP 协议版本不受支持，请检查 Workspace 主机上的 agy 版本。")
				return
			}
			nextID = "2"
			input <- `{"jsonrpc":"2.0","id":2,"method":"session/new","params":` + string(params) + "}\n"
			return
		}
		if json.Unmarshal(response.Result, &session) != nil {
			finish(sessionFailed)
			return
		}
		finish("")
	})
	if nextID == "" {
		return session, reason
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
		return agyProbeSession{}, "agy ACP 模型检测超时，请刷新 Workspace 后重试。"
	}
	if isolated && nextID == "1" && (err != nil || result.ExitCode != 0) {
		return agyProbeSession{}, "无法启动只读 agy ACP 检测，请确认 Workspace 主机上的 bubblewrap（bwrap）可用。"
	}
	return agyProbeSession{}, sessionFailed
}
