//go:build windows

package workspace

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sync/atomic"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	createNewProcessGroup = 0x00000200
	createNoWindow        = 0x08000000
)

func configureProcessTree(command *exec.Cmd, stopped *atomic.Bool, hiddenConsole bool) (func() error, func(), error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("create process Job Object: %w", err)
	}
	closeJob := func() { _ = windows.CloseHandle(job) }
	var limits windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits))); err != nil {
		closeJob()
		return nil, nil, fmt.Errorf("configure process Job Object: %w", err)
	}
	command.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: windows.CREATE_SUSPENDED | createNewProcessGroup | createNoWindow,
	}
	// CREATE_NO_WINDOW leaves no console for a CLI shim's children to
	// inherit. Give background probes their own hidden console instead.
	if hiddenConsole {
		command.SysProcAttr.CreationFlags = windows.CREATE_SUSPENDED | windows.CREATE_NEW_CONSOLE
		command.SysProcAttr.HideWindow = true
	}
	command.Cancel = func() error {
		// Also kill the root if cancellation arrived between Start and job
		// assignment. It was created suspended and cannot have any children.
		rootErr := command.Process.Kill()
		if err := windows.TerminateJobObject(job, 1); err != nil {
			return err
		}
		if rootErr == nil || errors.Is(rootErr, os.ErrProcessDone) {
			stopped.Store(true)
		}
		return rootErr
	}
	startJob := func() error {
		pid := uint32(command.Process.Pid)
		process, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, pid)
		if err != nil {
			return fmt.Errorf("open suspended process: %w", err)
		}
		defer windows.CloseHandle(process)
		if err := windows.AssignProcessToJobObject(job, process); err != nil {
			return fmt.Errorf("assign process to Job Object: %w", err)
		}
		return resumeSuspendedProcess(pid)
	}
	return startJob, closeJob, nil
}

// os/exec closes the primary thread handle. A suspended process has not run
// user code, so its primary thread is the only thread owned by this PID.
func resumeSuspendedProcess(pid uint32) error {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		return fmt.Errorf("snapshot suspended process threads: %w", err)
	}
	defer windows.CloseHandle(snapshot)
	var entry windows.ThreadEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	for err := windows.Thread32First(snapshot, &entry); err == nil; err = windows.Thread32Next(snapshot, &entry) {
		if entry.OwnerProcessID != pid {
			continue
		}
		thread, err := windows.OpenThread(windows.THREAD_SUSPEND_RESUME, false, entry.ThreadID)
		if err != nil {
			return fmt.Errorf("open suspended thread: %w", err)
		}
		defer windows.CloseHandle(thread)
		if _, err := windows.ResumeThread(thread); err != nil {
			return fmt.Errorf("resume suspended thread: %w", err)
		}
		return nil
	}
	return fmt.Errorf("suspended process %d has no primary thread", pid)
}
