package selfupdate

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"
	"unsafe"

	"golang.org/x/sys/windows"
)

//go:embed install_windows.ps1
var windowsWorker []byte

var launcherANSI = regexp.MustCompile(`\x1b(?:\[[0-?]*[ -/]*[@-~]|\][^\x07\x1b]*(?:\x07|\x1b\\))`)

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
		CreationFlags: windows.CREATE_NO_WINDOW,
	}
	cmd.WaitDelay = 2 * time.Second
	output, err := cmd.CombinedOutput()
	// A fallback worker can outlive the starter and keep a pipe open after a successful exit.
	if err == nil || errors.Is(err, exec.ErrWaitDelay) {
		return nil
	}
	if detail := cleanLauncherOutput(output); detail != "" {
		appendLog(job.log, "Windows 安装启动器输出："+detail)
	}
	if ctx.Err() == context.DeadlineExceeded {
		return errors.New("等待 Windows 安装启动器响应超时，请查看升级日志。")
	}
	return fmt.Errorf("Windows 安装启动器未能启动安装进程，请查看升级日志：%w", err)
}

func cleanLauncherOutput(output []byte) string {
	message := launcherANSI.ReplaceAllString(strings.ToValidUTF8(string(output), "\uFFFD"), "")
	message = strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return ' '
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, message)
	message = strings.Join(strings.Fields(message), " ")
	const maxBytes = 4096
	if len(message) > maxBytes {
		end := maxBytes
		for !utf8.RuneStart(message[end]) {
			end--
		}
		message = message[:end] + "…"
	}
	return message
}

func RunWorker(_ []string) error {
	return errors.New("Windows self-update uses the detached PowerShell worker")
}
