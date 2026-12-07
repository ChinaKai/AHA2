//go:build linux || darwin

package selfupdate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
)

type unixInstaller struct {
	exe, bash, binDir, dataDir, listen string
	paths                              map[string]string
	manager                            serviceManager
}

type unixWorkerPlan struct {
	Bash    string
	Args    []string
	Receipt string
	Log     string
	Manager serviceManager
	OldPID  int
}

func platformInstaller(exe, dataDir, listen string) (installer, string) {
	binDir := filepath.Dir(exe)
	paths := installedPaths(dataDir)
	if filepath.Base(exe) != "aha2" || paths["BIN_DIR"] != binDir {
		return nil, "当前进程未使用官方用户安装包启动。"
	}
	bash, err := exec.LookPath("bash")
	if err != nil {
		return nil, "缺少安装脚本所需的 bash。"
	}
	if runtime.GOOS == "linux" && (paths["CONFIG_DIR"] == "" || paths["SYSTEMD_USER_DIR"] == "") ||
		runtime.GOOS == "darwin" && paths["LAUNCH_AGENTS_DIR"] == "" {
		return nil, "缺少官方安装目录记录。"
	}
	manager, err := platformManager(paths)
	if err != nil {
		return nil, "当前环境缺少可用的系统服务管理命令。"
	}
	pid, err := manager.pid(context.Background())
	if err != nil || pid != os.Getpid() {
		return nil, "当前 AHA2 未由官方用户服务管理，无法自动重启。"
	}
	return unixInstaller{exe: exe, bash: bash, binDir: binDir, dataDir: dataDir, listen: listen, paths: paths, manager: manager}, ""
}

func (i unixInstaller) launch(job installJob) error {
	planFile := filepath.Join(job.dir, "install.json")
	plan := unixWorkerPlan{
		Bash: i.bash, Args: unixInstallArgs(runtime.GOOS, job.asset, i.binDir, i.dataDir, i.listen, i.paths),
		Receipt: job.receipt, Log: job.log, Manager: i.manager, OldPID: os.Getpid(),
	}
	if err := writeJSONFile(planFile, plan); err != nil {
		return err
	}
	return i.manager.launchWorker(job.id, i.exe, planFile)
}

// RunWorker is the local CLI entry point for the detached Unix installer.
func RunWorker(args []string) error {
	if len(args) != 1 {
		return errors.New("expected one self-update worker plan")
	}
	planFile := args[0]
	data, err := os.ReadFile(planFile)
	if err != nil {
		return err
	}
	var plan unixWorkerPlan
	if err := json.Unmarshal(data, &plan); err != nil {
		return err
	}
	time.Sleep(2 * time.Second)
	if err := writeAtomic(plan.Receipt+".started", []byte("1\n")); err != nil {
		return err
	}
	err = plan.install()
	if err != nil {
		appendLog(plan.Log, err.Error())
	}
	if cleanErr := os.RemoveAll(filepath.Dir(planFile)); cleanErr != nil {
		appendLog(plan.Log, cleanErr.Error())
	}
	_ = os.Remove(filepath.Dir(filepath.Dir(planFile)))

	result := "0"
	if err != nil {
		result = err.Error()
	}
	return errors.Join(err, writeAtomic(plan.Receipt, []byte(result+"\n")))
}

func (p unixWorkerPlan) install() error {
	ctx, cancel := context.WithTimeout(context.Background(), installTimeout)
	defer cancel()
	log, err := os.OpenFile(p.Log, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer log.Close()
	cmd := exec.CommandContext(ctx, p.Bash, p.Args...)
	cmd.Dir = filepath.Dir(p.Args[0])
	cmd.Stdout, cmd.Stderr = log, log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	// A service-managed process can carry activation/launch markers that
	// should not leak into other programs called by the package installer.
	cmd.Env = workerEnvironment(os.Environ())
	installErr := cmd.Run()
	if installErr != nil {
		fmt.Fprintf(log, "install.sh: %v\n", installErr)
		// Try to bring the service back even if the package stopped it before
		// returning an error. Use a separate deadline if install.sh timed out.
		if recoveryErr := p.Manager.recoverService(context.Background()); recoveryErr != nil {
			fmt.Fprintln(log, recoveryErr)
		}
		return fmt.Errorf("安装脚本执行失败：%w", installErr)
	}
	if err := p.Manager.ensureRestart(context.Background(), p.OldPID); err != nil {
		fmt.Fprintln(log, err)
		return errors.New("安装器退出后，系统服务未能重启")
	}
	return nil
}

func workerEnvironment(env []string) []string {
	filtered := make([]string, 0, len(env))
	for _, value := range env {
		if key, _, _ := strings.Cut(value, "="); key != "NOTIFY_SOCKET" && key != "INVOCATION_ID" &&
			key != "LISTEN_PID" && key != "LISTEN_FDS" && key != "LISTEN_FDNAMES" {
			filtered = append(filtered, value)
		}
	}
	return filtered
}
