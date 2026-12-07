package selfupdate

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const macLabel = "com.aha2.controlplane"

type serviceManager struct {
	Launchctl string
	Domain    string
	Plist     string
}

func platformManager(paths map[string]string) (serviceManager, error) {
	launchctl, err := exec.LookPath("launchctl")
	return serviceManager{
		Launchctl: launchctl, Domain: fmt.Sprintf("gui/%d", os.Getuid()),
		Plist: filepath.Join(paths["LAUNCH_AGENTS_DIR"], macLabel+".plist"),
	}, err
}

func (m serviceManager) pid(ctx context.Context) (int, error) {
	output, err := managerOutput(ctx, m.Launchctl, "print", m.Domain+"/"+macLabel)
	if err != nil {
		return 0, err
	}
	for line := range strings.SplitSeq(output, "\n") {
		if value, found := strings.CutPrefix(strings.TrimSpace(line), "pid = "); found {
			return commandPID(value), nil
		}
	}
	return 0, nil
}

func (m serviceManager) launchWorker(_ string, executable, plan string) error {
	cmd := exec.Command(executable, "self-update-worker", plan)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

func (m serviceManager) recoverService(ctx context.Context) error {
	if _, err := m.pid(ctx); err != nil {
		if _, err := managerOutput(ctx, m.Launchctl, "bootstrap", m.Domain, m.Plist); err != nil {
			return err
		}
	}
	_, err := managerOutput(ctx, m.Launchctl, "kickstart", m.Domain+"/"+macLabel)
	return err
}

func (m serviceManager) ensureRestart(ctx context.Context, oldPID int) error {
	pid, err := m.pid(ctx)
	if err == nil && pid > 0 && pid != oldPID {
		return nil
	}
	if pid == oldPID {
		_, err = managerOutput(ctx, m.Launchctl, "kickstart", "-k", m.Domain+"/"+macLabel)
	} else {
		err = m.recoverService(ctx)
	}
	if err != nil {
		return err
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		pid, err = m.pid(ctx)
		if err == nil && pid > 0 && pid != oldPID {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("LaunchAgent %s did not start a new process", macLabel)
		}
		time.Sleep(250 * time.Millisecond)
	}
}
