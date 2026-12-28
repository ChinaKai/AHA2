//go:build !windows

package workspace

import (
	"errors"
	"os"
	"os/exec"
	"sync/atomic"
	"syscall"
)

func configureProcessTree(command *exec.Cmd, stopped *atomic.Bool, _ bool) (func() error, func(), error) {
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	command.Cancel = func() error {
		if command.Process == nil {
			return os.ErrProcessDone
		}
		err := syscall.Kill(-command.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		if err == nil {
			stopped.Store(true)
		}
		return err
	}
	return nil, func() {}, nil
}
