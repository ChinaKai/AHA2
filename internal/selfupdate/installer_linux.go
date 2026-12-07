package selfupdate

import (
	"context"
	"errors"
	"os/exec"
	"time"
)

const linuxUnit = "aha2.service"

type serviceManager struct {
	Systemctl  string
	SystemdRun string
}

func platformManager(_ map[string]string) (serviceManager, error) {
	ctl, err := exec.LookPath("systemctl")
	if err != nil {
		return serviceManager{}, err
	}
	run, err := exec.LookPath("systemd-run")
	return serviceManager{Systemctl: ctl, SystemdRun: run}, err
}

func (m serviceManager) pid(ctx context.Context) (int, error) {
	output, err := managerOutput(ctx, m.Systemctl, "--user", "show", "--property=MainPID", "--value", linuxUnit)
	return commandPID(output), err
}

func systemdWorkerArgs(id, executable, plan string) []string {
	// A separate session alone remains within aha2.service's cgroup. A
	// transient user service survives systemctl stop on the old service.
	return []string{"--user", "--collect", "--unit=aha2-self-update-" + id, "--property=Type=exec",
		"--property=RuntimeMaxSec=22min", "--", executable, "self-update-worker", plan}
}

func (m serviceManager) launchWorker(id, executable, plan string) error {
	_, err := managerOutput(context.Background(), m.SystemdRun, systemdWorkerArgs(id, executable, plan)...)
	return err
}

func (m serviceManager) recoverService(ctx context.Context) error {
	_, err := managerOutput(ctx, m.Systemctl, "--user", "start", linuxUnit)
	return err
}

func (m serviceManager) ensureRestart(ctx context.Context, oldPID int) error {
	pid, err := m.pid(ctx)
	if err == nil && pid > 0 && pid != oldPID {
		return nil
	}
	if _, err := managerOutput(ctx, m.Systemctl, "--user", "restart", linuxUnit); err != nil {
		return err
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		pid, err = m.pid(ctx)
		if err == nil && pid > 0 && pid != oldPID {
			return nil
		}
		if time.Now().After(deadline) {
			return errors.New("systemd user service did not start a new process")
		}
		time.Sleep(250 * time.Millisecond)
	}
}
