//go:build windows

package desktop

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

func NativeProvider() Provider {
	var session uint32
	if err := windows.ProcessIdToSessionId(uint32(os.Getpid()), &session); err != nil || session == 0 {
		return &nativeProvider{reason: "desktop_interactive_required"}
	}
	systemDir, err := windows.GetSystemDirectory()
	if err != nil {
		return &nativeProvider{reason: "desktop_native_unavailable"}
	}
	executable := filepath.Join(systemDir, "WindowsPowerShell", "v1.0", "powershell.exe")
	if info, err := os.Stat(executable); err != nil || info.IsDir() {
		return &nativeProvider{reason: "desktop_powershell_required"}
	}
	pool := newNativeWorkerPool(executable, systemDir, nativeWorkerIdle)
	return &nativeProvider{run: pool.run, closeWorkers: pool.close}
}

func newNativeWorkerPool(executable, systemDir string, idle time.Duration) *nativeWorkerPool {
	pool := newResidentPool(idle, nativePickerIdle)
	pool.cleanup = cleanupForegroundInput
	pool.spawn = func(source string) (*nativeResident, error) {
		return pool.startProcess(executable, systemDir, source)
	}
	return pool
}

func (pool *nativeWorkerPool) startProcess(executable, systemDir, source string) (*nativeResident, error) {
	lifetime, cancel := context.WithCancel(pool.ctx)
	cmd := exec.CommandContext(lifetime, executable, "-NoLogo", "-NoProfile", "-NonInteractive",
		"-WindowStyle", "Hidden", "-EncodedCommand", encodeNativeCommand(nativeBootstrap))
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
	cmd.WaitDelay = time.Second
	cmd.Env = []string{"PATH=" + systemDir}
	for _, name := range []string{"SystemRoot", "WINDIR", "TEMP", "TMP", "USERPROFILE", "LOCALAPPDATA"} {
		if value, ok := os.LookupEnv(name); ok {
			cmd.Env = append(cmd.Env, name+"="+value)
		}
	}
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		cancel()
		return nil, err
	}
	limits := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err = windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits))); err != nil {
		cancel()
		windows.CloseHandle(job)
		return nil, err
	}
	cmd.Cancel = func() error {
		_ = windows.TerminateJobObject(job, 1)
		return cmd.Process.Kill()
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		windows.CloseHandle(job)
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		stdin.Close()
		windows.CloseHandle(job)
		return nil, err
	}
	worker := &nativeResident{cmd: cmd, cancel: cancel, releaseJob: func() { _ = windows.CloseHandle(job) }, input: stdin,
		scanner: bufio.NewScanner(stdout), done: make(chan struct{}), source: source}
	worker.scanner.Buffer(make([]byte, 64<<10), nativeMaxOutput+256)
	worker.stderr = &nativeWorkerErrors{cancel: cancel}
	cmd.Stderr = worker.stderr
	if err = cmd.Start(); err != nil {
		cancel()
		stdin.Close()
		stdout.Close()
		windows.CloseHandle(job)
		return nil, err
	}
	go func() { _ = cmd.Wait(); close(worker.done) }()
	process, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(cmd.Process.Pid))
	if err == nil {
		err = windows.AssignProcessToJobObject(job, process)
		_ = windows.CloseHandle(process)
	}
	if err != nil {
		worker.stop()
		return nil, err
	}
	return worker, nil
}

func encodeNativeCommand(script string) string {
	units := utf16.Encode([]rune(script))
	data := make([]byte, len(units)*2)
	for i, unit := range units {
		binary.LittleEndian.PutUint16(data[i*2:], unit)
	}
	return base64.StdEncoding.EncodeToString(data)
}
