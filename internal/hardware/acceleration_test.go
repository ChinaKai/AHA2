package hardware

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

func TestManagerWaitForLoginResolvesAndRespectsCancel(t *testing.T) {
	clientConn, serverConn := net.Pipe()
	defer serverConn.Close()
	manager := NewManager(nil)
	manager.openSerial = func(string, int) (io.ReadWriteCloser, error) { return clientConn, nil }
	t.Cleanup(func() { _ = manager.Close() })

	group := domain.HardwareGroup{
		ID: "board", Mode: domain.HardwareModeSerial,
		Serial:   domain.HardwareSerialConfig{Device: "/dev/ttyS0", Baudrate: 115200},
		Username: "root", PasswordConfigured: true, Access: domain.HardwareAccessReadWrite,
	}
	status, err := manager.Connect(context.Background(), ConnectRequest{
		TaskID: "task-1", HardwareID: "board", Transport: domain.HardwareTransportSerial,
		Group: group, Password: "secret-password", ReadOnly: false,
	})
	if err != nil || status.LoginStatus != "waiting" {
		t.Fatalf("connect status=%+v err=%v", status, err)
	}
	if !manager.IsImplicitLoginWaiting("task-1", "board", domain.HardwareTransportSerial) {
		t.Fatal("expected fresh implicit login to report waiting")
	}

	// Context cancellation unblocks WaitForLogin promptly.
	cancelCtx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer cancel()
	if _, err := manager.WaitForLogin(cancelCtx, "task-1", "board", domain.HardwareTransportSerial); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected deadline exceeded, got %v", err)
	}

	// Complete login handshake on the server side; WaitForLogin returns authenticated.
	go func() {
		_, _ = serverConn.Write([]byte("login: "))
		buf := make([]byte, 128)
		_, _ = serverConn.Read(buf)
		_, _ = serverConn.Write([]byte("Password: "))
		_, _ = serverConn.Read(buf)
		_, _ = serverConn.Write([]byte("root@board:~# "))
	}()

	waitCtx, stop := context.WithTimeout(context.Background(), 3*time.Second)
	defer stop()
	final, err := manager.WaitForLogin(waitCtx, "task-1", "board", domain.HardwareTransportSerial)
	if err != nil || final.LoginStatus != "authenticated" {
		t.Fatalf("WaitForLogin status=%+v err=%v", final, err)
	}
	if manager.IsImplicitLoginWaiting("task-1", "board", domain.HardwareTransportSerial) {
		t.Fatal("authenticated session should not report implicit login waiting")
	}
}

func TestRunSSHCommandWithStdinStreamsPayloadAndChecksHostKey(t *testing.T) {
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(privateKey)
	if err != nil {
		t.Fatal(err)
	}
	config := &ssh.ServerConfig{PasswordCallback: func(meta ssh.ConnMetadata, password []byte) (*ssh.Permissions, error) {
		if meta.User() == "root" && string(password) == "pw-secret" {
			return nil, nil
		}
		return nil, fmt.Errorf("denied")
	}}
	config.AddHostKey(signer)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })

	var received []byte
	go func() {
		for {
			conn, acceptErr := listener.Accept()
			if acceptErr != nil {
				return
			}
			go func() {
				defer conn.Close()
				server, channels, requests, handErr := ssh.NewServerConn(conn, config)
				if handErr != nil {
					return
				}
				defer server.Close()
				go ssh.DiscardRequests(requests)
				for req := range channels {
					ch, chReqs, chErr := req.Accept()
					if chErr != nil {
						return
					}
					go func() {
						for cr := range chReqs {
							if cr.Type != "exec" {
								_ = cr.Reply(false, nil)
								continue
							}
							_ = cr.Reply(true, nil)
							data, _ := io.ReadAll(ch)
							received = data
							_, _ = fmt.Fprintf(ch, "%d\n", len(data))
							_, _ = ch.SendRequest("exit-status", false, binary.BigEndian.AppendUint32(nil, 0))
							_ = ch.Close()
						}
					}()
				}
			}()
		}
	}()

	host, portText, _ := net.SplitHostPort(listener.Addr().String())
	var port int
	_, _ = fmt.Sscanf(portText, "%d", &port)
	group := domain.HardwareGroup{
		ID: "router", Mode: domain.HardwareModeNetwork,
		Network:  domain.HardwareNetworkConfig{Host: host, Port: port, Protocol: domain.HardwareProtocolSSH, SSHAuth: domain.HardwareSSHAuthPassword},
		Username: "root", PasswordConfigured: true, Access: domain.HardwareAccessReadWrite,
	}
	manager := NewManager(nil)

	// Untrusted host key (empty known_hosts) must fail before streaming payload.
	untrustedHome := t.TempDir()
	sshDir := filepath.Join(untrustedHome, ".ssh")
	if err := os.MkdirAll(sshDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sshDir, "known_hosts"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", untrustedHome)
	var stdout, stderr bytes.Buffer
	_, err = manager.RunSSHCommandWithStdin(context.Background(), ConnectRequest{
		TaskID: "task-1", HardwareID: "router", Transport: domain.HardwareTransportNetwork, Group: group, Password: "pw-secret",
	}, "cat > /tmp/x", bytes.NewReader([]byte("nope")), &stdout, &stderr)
	if !IsUnknownSSHHostKey(err) {
		t.Fatalf("expected unknown SSH host key error, got %v", err)
	}

	// Trusted host key streams binary stdin and prints byte count.
	pub, _ := ssh.NewPublicKey(publicKey)
	if err := os.WriteFile(filepath.Join(sshDir, "known_hosts"), []byte(knownhosts.Line([]string{listener.Addr().String()}, pub)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	payload := []byte{0x00, 0xff, 'a', 'b', '\n', 0x7f, 'z'}
	stdout.Reset()
	code, err := manager.RunSSHCommandWithStdin(context.Background(), ConnectRequest{
		TaskID: "task-1", HardwareID: "router", Transport: domain.HardwareTransportNetwork, Group: group, Password: "pw-secret",
	}, "cat > /tmp/x", bytes.NewReader(payload), &stdout, &stderr)
	if err != nil || code != 0 || stdout.String() != fmt.Sprintf("%d\n", len(payload)) || !bytes.Equal(received, payload) {
		t.Fatalf("code=%d err=%v stdout=%q received=%x", code, err, stdout.String(), received)
	}
}
