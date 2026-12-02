package backend

import (
	"context"
	_ "embed"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/workspace"
)

//go:embed agy_workspace_windows.ps1
var agyWindowsWorkspaceScript string

var agyWindowsWorkspaceArgs = workspace.PowerShellScriptArgs(agyWindowsWorkspaceScript)

func checkAgyWindowsWorkspace(ctx context.Context, request Request, mode string) (string, error) {
	result, err := request.Runner.Run(ctx, workspace.Command{
		Executable: "powershell.exe", Args: agyWindowsWorkspaceArgs, Dir: request.WorkDir,
		Env: map[string]string{"AHA2_AGY_CHECK": mode, "AHA2_AGY_CHECK_ROOT": request.AgyWorkspaceRoot,
			"AHA2_AGY_CHECK_DIR": request.WorkDir, "AHA2_AGY_CHECK_TARGET": ""},
		Timeout: 30 * time.Second, OutputLimit: 8192, KillTree: true,
	}, nil)
	if ctx.Err() != nil {
		return "", context.Cause(ctx)
	}
	value := strings.TrimSuffix(strings.TrimSuffix(result.Stdout, "\n"), "\r")
	if err == nil && result.ExitCode == 0 {
		if mode == "read" {
			if _, err := hex.DecodeString(value); err == nil && len(value) == 64 {
				return value, nil
			}
		} else if value != "" && !strings.ContainsAny(value, "\x00\r\n\uFFFD") {
			return value, nil
		}
	}
	switch mode {
	case "root":
		return "", errors.New("agy could not resolve the Windows Workspace root")
	case "write":
		return "", errors.New("agy write Turns require an independent Git worktree under the Windows Workspace root")
	default:
		return "", errors.New("agy could not fingerprint the read-only Git workspace under the Windows Workspace root")
	}
}

func (scope *agyWriteScope) allowsWindows(ctx context.Context, target string) bool {
	if strings.ContainsAny(target, "\x00\r\n\uFFFD") {
		return false
	}
	result, err := scope.runner.Run(ctx, workspace.Command{
		Executable: "powershell.exe", Args: agyWindowsWorkspaceArgs, Dir: scope.workDir,
		Env: map[string]string{"AHA2_AGY_CHECK": "target", "AHA2_AGY_CHECK_ROOT": scope.root,
			"AHA2_AGY_CHECK_DIR": scope.workDir, "AHA2_AGY_CHECK_TARGET": target},
		Timeout: 10 * time.Second, OutputLimit: 1024, KillTree: true,
	}, nil)
	return err == nil && ctx.Err() == nil && result.ExitCode == 0 && strings.TrimSpace(result.Stdout) == "allowed"
}
