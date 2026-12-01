package execution

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/workspace"
)

func startAgyTestSSH(t *testing.T, ctx context.Context, dir string) *workspace.SSHRunner {
	t.Helper()
	sshd, err := exec.LookPath("sshd")
	if err != nil {
		t.Fatal("OpenSSH sshd is required for the SSH fixture")
	}
	keygen, err := exec.LookPath("ssh-keygen")
	if err != nil {
		t.Fatal("ssh-keygen is required for the SSH fixture")
	}
	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	sshDir := filepath.Join(dir, "sshd")
	if err := os.Mkdir(sshDir, 0700); err != nil {
		t.Fatal(err)
	}
	hostKey, clientKey := filepath.Join(sshDir, "host"), filepath.Join(sshDir, "client")
	for _, key := range []string{hostKey, clientKey} {
		if err := exec.CommandContext(ctx, keygen, "-q", "-t", "ed25519", "-N", "", "-f", key).Run(); err != nil {
			t.Fatalf("generate a disposable SSH fixture key: %v", err)
		}
	}
	probe, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := probe.Addr().(*net.TCPAddr).Port
	_ = probe.Close()
	hostPublic, err := os.ReadFile(hostKey + ".pub")
	if err != nil {
		t.Fatal(err)
	}
	knownHosts := filepath.Join(sshDir, "known_hosts")
	if err := os.WriteFile(knownHosts, fmt.Appendf(nil, "[127.0.0.1]:%d %s\n", port, strings.TrimSpace(string(hostPublic))), 0600); err != nil {
		t.Fatal(err)
	}
	config := fmt.Sprintf(`Port %d
ListenAddress 127.0.0.1
HostKey "%s"
AuthorizedKeysFile "%s"
PidFile "%s"
AllowUsers %s
StrictModes no
UsePAM no
PasswordAuthentication no
KbdInteractiveAuthentication no
PermitUserRC no
AllowTcpForwarding no
PermitTTY no
LogLevel ERROR
`, port, hostKey, clientKey+".pub", filepath.Join(sshDir, "sshd.pid"), account.Username)
	configPath := filepath.Join(sshDir, "sshd_config")
	if err := os.WriteFile(configPath, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	daemon := exec.CommandContext(ctx, sshd, "-D", "-e", "-f", configPath)
	var diagnostics bytes.Buffer
	daemon.Stderr = &diagnostics
	if err := daemon.Start(); err != nil {
		t.Fatalf("start disposable OpenSSH daemon: %v", err)
	}
	done := make(chan struct{})
	go func() {
		_ = daemon.Wait()
		close(done)
	}()
	t.Cleanup(func() {
		_ = daemon.Process.Kill()
		<-done
	})
	runner := &workspace.SSHRunner{
		Host: "127.0.0.1", User: account.Username, Port: port, Platform: "linux", Auth: "key",
		KnownHostsPaths: []string{knownHosts}, PrivateKeyPaths: []string{clientKey},
	}
	readyCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for {
		result, err := runner.Run(readyCtx, workspace.Command{Executable: "true"}, nil)
		if err == nil && result.ExitCode == 0 {
			return runner
		}
		select {
		case <-done:
			t.Fatalf("disposable OpenSSH daemon exited: %s", strings.TrimSpace(diagnostics.String()))
		case <-readyCtx.Done():
			t.Fatalf("connect to disposable OpenSSH daemon: %v", err)
		case <-time.After(50 * time.Millisecond):
		}
	}
}
