package selfupdate

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type installer interface {
	launch(installJob) error
}

type installJob struct {
	id, asset, dir, log, receipt string
}

func detectInstaller(dataDir, listen string) (installer, string) {
	exe, err := os.Executable()
	if err != nil {
		return nil, "无法定位当前 AHA2 可执行文件。"
	}
	exe, err = filepath.EvalSymlinks(exe)
	if err != nil {
		return nil, "无法解析当前 AHA2 可执行文件。"
	}
	binDir := filepath.Dir(exe)
	if strings.Contains(filepath.ToSlash(binDir), "/go-build") {
		return nil, "当前使用 go run 启动，请从正式安装版本升级。"
	}
	result, reason := platformInstaller(exe, dataDir, listen)
	if reason != "" {
		return nil, reason
	}
	probe, err := os.CreateTemp(binDir, ".aha2-update-write-test-*")
	if err != nil {
		return nil, "当前 AHA2 安装目录不可写。"
	}
	probe.Close()
	if err := os.Remove(probe.Name()); err != nil {
		return nil, "当前 AHA2 安装目录不可写。"
	}
	return result, ""
}

func unixInstallArgs(goos, assetPath, binDir, dataDir, listen string, paths map[string]string) []string {
	args := []string{assetPath, "--bin-dir", binDir, "--data-dir", dataDir, "--listen", listen}
	if goos == "linux" {
		return append(args, "--config-dir", paths["CONFIG_DIR"], "--systemd-dir", paths["SYSTEMD_USER_DIR"])
	}
	return append(args, "--launch-agents-dir", paths["LAUNCH_AGENTS_DIR"])
}

func windowsInstallArgs(binDir, dataDir, logPath string) []string {
	// Existing official Windows installs start from the preserved AHA2 User
	// login task. The task already owns the listen address (there is no /LISTEN).
	return []string{"/VERYSILENT", "/SUPPRESSMSGBOXES", "/NORESTART", "/CLOSEAPPLICATIONS",
		"/DIR=" + binDir, "/DATADIR=" + dataDir, "/LOG=" + logPath}
}

func installedPaths(dataDir string) map[string]string {
	data, err := os.ReadFile(filepath.Join(dataDir, ".install-paths"))
	if err != nil {
		return nil
	}
	paths := make(map[string]string)
	// The official installers use double quotes and escape backslash and quote
	// for values containing spaces. Read the data without evaluating a shell.
	unescape := strings.NewReplacer(`\\`, `\`, `\"`, `"`)
	for line := range strings.SplitSeq(string(data), "\n") {
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		if len(value) >= 2 && value[0] == '"' && value[len(value)-1] == '"' {
			value = unescape.Replace(value[1 : len(value)-1])
		}
		if filepath.IsAbs(value) {
			paths[key] = value
		}
	}
	return paths
}

func managerOutput(ctx context.Context, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("%s: %w (%s)", filepath.Base(name), err, strings.TrimSpace(string(output)))
	}
	return strings.TrimSpace(string(output)), nil
}

func commandPID(output string) int {
	pid, _ := strconv.Atoi(strings.TrimSpace(output))
	return pid
}
