package backend

import (
	"context"
	_ "embed"
	"time"

	"github.com/ChinaKai/AHA2/internal/workspace"
)

//go:embed agy_workspace_windows.ps1
var agyWindowsWorkspaceScript string

var agyWindowsWorkspaceArgs = workspace.PowerShellScriptArgs(agyWindowsWorkspaceScript)

func runAgyWindowsWorkspaceCheck(ctx context.Context, runner workspace.Runner, dir, mode string, env map[string]string) (workspace.Result, error) {
	if env == nil {
		env = make(map[string]string)
	}
	env["AHA2_AGY_CHECK"] = mode
	env["AHA2_AGY_CHECK_DIR"] = dir
	return runner.Run(ctx, workspace.Command{
		Executable: "powershell.exe", Args: agyWindowsWorkspaceArgs, Dir: dir, Env: env,
		Timeout: 30 * time.Second, OutputLimit: 8192, KillTree: true,
	}, nil)
}
