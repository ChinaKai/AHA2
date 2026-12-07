package selfupdate

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

//go:embed install_windows.ps1
var windowsWorker []byte

type windowsInstaller struct {
	binDir, dataDir, powerShell string
}

type windowsWorkerPlan struct {
	Asset, Arguments, Log, Receipt string
	TimeoutMillis                  int64
}

func platformInstaller(exe, dataDir, _ string) (installer, string) {
	if !strings.EqualFold(filepath.Base(exe), "aha2.exe") || !launchedByTray() {
		return nil, "当前 AHA2 未通过官方 Windows 托盘安装启动。"
	}
	system, err := windows.GetSystemDirectory()
	if err != nil {
		return nil, "无法定位 Windows 系统目录。"
	}
	powerShell := filepath.Join(system, "WindowsPowerShell", "v1.0", "powershell.exe")
	if _, err := os.Stat(powerShell); err != nil {
		return nil, "缺少安装所需的 Windows PowerShell。"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	task := exec.CommandContext(ctx, filepath.Join(system, "schtasks.exe"), "/Query", "/TN", "AHA2 User")
	task.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	if err := task.Run(); err != nil {
		return nil, "未找到 AHA2 登录任务，无法保留现有设置并自动重启。"
	}
	return windowsInstaller{binDir: filepath.Dir(exe), dataDir: dataDir, powerShell: powerShell}, ""
}

func launchedByTray() bool {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return false
	}
	defer windows.CloseHandle(snapshot)
	var entry windows.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	var parent uint32
	trays := make(map[uint32]bool)
	for err := windows.Process32First(snapshot, &entry); err == nil; err = windows.Process32Next(snapshot, &entry) {
		if entry.ProcessID == uint32(os.Getpid()) {
			parent = entry.ParentProcessID
		}
		if strings.EqualFold(windows.UTF16ToString(entry.ExeFile[:]), "aha2-tray.exe") {
			trays[entry.ProcessID] = true
		}
	}
	return trays[parent]
}

func (i windowsInstaller) launch(job installJob) error {
	script := filepath.Join(job.dir, "install-worker.ps1")
	if err := os.WriteFile(script, windowsWorker, 0600); err != nil {
		return err
	}
	planFile := filepath.Join(job.dir, "install.json")
	arguments := windowsInstallArgs(i.binDir, i.dataDir, job.log+".installer.log")
	plan := windowsWorkerPlan{
		Asset: job.asset, Arguments: windows.ComposeCommandLine(arguments), Log: job.log,
		Receipt: job.receipt, TimeoutMillis: installTimeout.Milliseconds(),
	}
	if err := writeJSONFile(planFile, plan); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, i.powerShell, "-NoLogo", "-NoProfile", "-NonInteractive",
		"-ExecutionPolicy", "Bypass", "-File", script, "-PlanFile", planFile)
	cmd.Dir = job.dir
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: windows.CREATE_NEW_PROCESS_GROUP | windows.DETACHED_PROCESS | windows.CREATE_BREAKAWAY_FROM_JOB,
	}
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("无法脱离当前 Windows 进程启动安装器：%w", err)
	}
	return nil
}

func RunWorker(_ []string) error {
	return errors.New("Windows self-update uses the detached PowerShell worker")
}
