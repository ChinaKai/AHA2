package hardware

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// serveSSHExec accepts exec channels: "fail" exits 7 with stderr, "hang"
// never answers, anything else echoes the command and exits 0.
func serveSSHExec(t *testing.T) (string, string) {
	t.Helper()
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(privateKey)
	if err != nil {
		t.Fatal(err)
	}
	config := &ssh.ServerConfig{PasswordCallback: func(metadata ssh.ConnMetadata, password []byte) (*ssh.Permissions, error) {
		if metadata.User() == "root" && string(password) == "pw" {
			return nil, nil
		}
		return nil, fmt.Errorf("denied")
	}}
	config.AddHostKey(signer)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			connection, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer connection.Close()
				server, channels, requests, err := ssh.NewServerConn(connection, config)
				if err != nil {
					return
				}
				defer server.Close()
				go ssh.DiscardRequests(requests)
				for request := range channels {
					channel, channelRequests, err := request.Accept()
					if err != nil {
						return
					}
					go func() {
						for channelRequest := range channelRequests {
							if channelRequest.Type != "exec" {
								_ = channelRequest.Reply(false, nil)
								continue
							}
							length := binary.BigEndian.Uint32(channelRequest.Payload)
							command := string(channelRequest.Payload[4 : 4+length])
							_ = channelRequest.Reply(true, nil)
							status := uint32(0)
							switch command {
							case "hang":
								continue
							case "fail":
								_, _ = channel.Stderr().Write([]byte("boom"))
								status = 7
							default:
								_, _ = channel.Write([]byte("ran:" + command))
							}
							_, _ = channel.SendRequest("exit-status", false, binary.BigEndian.AppendUint32(nil, status))
							_ = channel.Close()
						}
					}()
				}
			}()
		}
	}()
	directory := filepath.Join(t.TempDir(), ".ssh")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	known, _ := ssh.NewPublicKey(publicKey)
	path := filepath.Join(directory, "known_hosts")
	if err := os.WriteFile(path, []byte(knownhosts.Line([]string{listener.Addr().String()}, known)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return listener.Addr().String(), path
}

func TestRunSSHCommandUsesSeparateExecChannelWithExitStatusAndTimeout(t *testing.T) {
	t.Parallel()
	endpoint, knownHosts := serveSSHExec(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client, err := dialSSHClient(ctx, endpoint, "root", "pw", "password", []string{knownHosts}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	var stdout, stderr bytes.Buffer
	code, err := runSSHCommand(ctx, client, "uname -a", &stdout, &stderr)
	if err != nil || code != 0 || stdout.String() != "ran:uname -a" {
		t.Fatalf("code=%d err=%v stdout=%q", code, err, stdout.String())
	}
	stdout.Reset()
	code, err = runSSHCommand(ctx, client, "fail", &stdout, &stderr)
	if err != nil || code != 7 || stderr.String() != "boom" {
		t.Fatalf("code=%d err=%v stderr=%q", code, err, stderr.String())
	}
	short, stop := context.WithTimeout(ctx, 200*time.Millisecond)
	defer stop()
	started := time.Now()
	if _, err := runSSHCommand(short, client, "hang", &stdout, &stderr); !errors.Is(err, context.DeadlineExceeded) || time.Since(started) > 3*time.Second {
		t.Fatalf("hang err=%v after %s", err, time.Since(started))
	}
	// The client survives a cancelled channel.
	stdout.Reset()
	if code, err := runSSHCommand(ctx, client, "id", &stdout, &stderr); err != nil || code != 0 || !strings.Contains(stdout.String(), "ran:id") {
		t.Fatalf("after timeout code=%d err=%v", code, err)
	}
}
