package workspace

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// This peer accepts synthetic exec requests but never invokes a shell.
type operationPeer struct {
	handshakes, sessions, execs atomic.Int32
	disconnected                chan struct{}
	singleSession               atomic.Bool
	refusals                    atomic.Int32
}

func operationFixture(t *testing.T, handle func(int32, ssh.NewChannel, *operationPeer)) (domain.Workspace, *operationPeer) {
	t.Helper()
	key, _ := newSSHKeyPair(t)
	password := rand.Text()
	config := &ssh.ServerConfig{PasswordCallback: func(meta ssh.ConnMetadata, p []byte) (*ssh.Permissions, error) {
		if meta.User() != "tester" || string(p) != password {
			return nil, errors.New("rejected")
		}
		return nil, nil
	}}
	config.AddHostKey(key)
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	if err := os.Mkdir(filepath.Join(home, ".ssh"), 0700); err != nil {
		t.Fatal(err)
	}
	line := knownhosts.Line([]string{listener.Addr().String()}, key.PublicKey()) + "\n"
	if err := os.WriteFile(filepath.Join(home, ".ssh", "known_hosts"), []byte(line), 0600); err != nil {
		t.Fatal(err)
	}
	peer := &operationPeer{disconnected: make(chan struct{}, 8)}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				server, channels, requests, err := ssh.NewServerConn(conn, config)
				if err != nil {
					return
				}
				defer server.Close()
				peer.handshakes.Add(1)
				go ssh.DiscardRequests(requests)
				opened := false
				for ch := range channels {
					if opened && peer.singleSession.Load() {
						peer.refusals.Add(1)
						_ = ch.Reject(ssh.ResourceShortage, "one session per connection")
						continue
					}
					opened = true
					handle(peer.sessions.Add(1), ch, peer)
				}
				peer.disconnected <- struct{}{}
			}()
		}
	}()
	item := agentProxyTestWorkspace("127.0.0.1", listener.Addr().(*net.TCPAddr).Port)
	item.SSHPassword = password
	return item, peer
}

func (p *operationPeer) accept(ch ssh.NewChannel) ssh.Channel {
	stream, requests, err := ch.Accept()
	if err != nil {
		return nil
	}
	req := <-requests
	if req == nil || req.Type != "exec" {
		_ = stream.Close()
		return nil
	}
	p.execs.Add(1)
	_ = req.Reply(true, nil)
	_, _ = io.Copy(io.Discard, stream)
	return stream
}

func (p *operationPeer) success(ch ssh.NewChannel) {
	if stream := p.accept(ch); stream != nil {
		defer stream.Close()
		_, _ = stream.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
	}
}

func (p *operationPeer) check(t *testing.T, h, s, e int32) {
	t.Helper()
	got := [3]int32{p.handshakes.Load(), p.sessions.Load(), p.execs.Load()}
	if got != [3]int32{h, s, e} {
		t.Fatalf("handshakes/sessions/execs = %v, want %d/%d/%d", got, h, s, e)
	}
}

func TestSSHOperationReusesAndReleases(t *testing.T) {
	item, p := operationFixture(t, func(_ int32, ch ssh.NewChannel, p *operationPeer) { p.success(ch) })
	runner, release := RunnerForOperation(item)
	defer release()
	cmd := Command{Executable: "true", Timeout: 3 * time.Second}
	for range 3 {
		if _, err := runner.Run(t.Context(), cmd, nil); err != nil {
			t.Fatal(err)
		}
	}
	p.check(t, 1, 3, 3)
	// A stale idle socket may be replaced before sending the next exec.
	r := runner.(*SSHRunner)
	_ = r.operation.idle.Close()
	if _, err := runner.Run(t.Context(), cmd, nil); err != nil {
		t.Fatal(err)
	}
	p.check(t, 2, 4, 4)
	release()
	for range 2 {
		select {
		case <-p.disconnected:
		case <-time.After(3 * time.Second):
			t.Fatal("connection left open")
		}
	}
	if _, err := runner.Run(t.Context(), cmd, nil); !errors.Is(err, net.ErrClosed) {
		t.Fatal("closed operation dialed again")
	}
	next, closeNext := RunnerForOperation(item)
	defer closeNext()
	if _, err := next.Run(t.Context(), cmd, nil); err != nil {
		t.Fatal(err)
	}
	p.check(t, 3, 5, 5)
	// A separate operation has to authenticate even while next is idle.
	item.SSHPassword = rand.Text()
	other, closeOther := RunnerForOperation(item)
	defer closeOther()
	if _, err := other.Run(t.Context(), cmd, nil); err == nil {
		t.Fatal("accepted changed credential")
	}
	p.check(t, 3, 5, 5)
}

func TestSSHOperationDoesNotReplayUnacknowledgedWrite(t *testing.T) {
	item, p := operationFixture(t, func(i int32, ch ssh.NewChannel, p *operationPeer) {
		if i == 2 {
			if stream := p.accept(ch); stream != nil {
				_ = stream.Close()
			} // no exit status
			return
		}
		p.success(ch)
	})
	runner, release := RunnerForOperation(item)
	defer release()
	cmd := Command{Executable: "test-write", Stdin: "one", Timeout: 3 * time.Second}
	if _, err := runner.Run(t.Context(), cmd, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := runner.Run(t.Context(), cmd, nil); err == nil {
		t.Fatal("missing exit status treated as success")
	}
	p.check(t, 1, 2, 2)
	if _, err := runner.Run(t.Context(), cmd, nil); err != nil {
		t.Fatal(err)
	}
	p.check(t, 2, 3, 3)
}

func TestSSHOperationCancelIsExclusive(t *testing.T) {
	started, unblock := make(chan struct{}), make(chan struct{})
	defer close(unblock)
	item, p := operationFixture(t, func(i int32, ch ssh.NewChannel, p *operationPeer) {
		if i == 1 {
			if stream := p.accept(ch); stream != nil {
				defer stream.Close()
				close(started)
				<-unblock
			}
			return
		}
		p.success(ch)
	})
	runner, release := RunnerForOperation(item)
	defer release()
	cmd := Command{Executable: "true", Timeout: 5 * time.Second}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := runner.Run(ctx, cmd, nil); done <- err }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("first exec did not start")
	}
	if _, err := runner.Run(t.Context(), cmd, nil); err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("cancellation blocked")
	}
	if _, err := runner.Run(t.Context(), cmd, nil); err != nil {
		t.Fatal(err)
	}
	p.check(t, 2, 3, 3)
}

func TestSSHOperationBoundsSessionOpen(t *testing.T) {
	stalled := make(chan struct{})
	defer close(stalled)
	item, p := operationFixture(t, func(i int32, ch ssh.NewChannel, p *operationPeer) {
		if i == 2 {
			<-stalled
			return
		}
		p.success(ch)
	})
	runner, release := RunnerForOperation(item)
	defer release()
	cmd := Command{Executable: "true", Timeout: 3 * time.Second}
	if _, err := runner.Run(t.Context(), cmd, nil); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 250*time.Millisecond)
	defer cancel()
	if _, err := runner.Run(ctx, cmd, nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("open error: %v", err)
	}
	p.check(t, 1, 2, 1)
	if _, err := runner.Run(t.Context(), cmd, nil); err != nil {
		t.Fatal(err)
	}
	p.check(t, 2, 3, 2)
}

func TestSSHOperationSingleSessionServer(t *testing.T) {
	item, peer := operationFixture(t, func(_ int32, ch ssh.NewChannel, p *operationPeer) { p.success(ch) })
	peer.singleSession.Store(true)
	runner, release := RunnerForOperation(item)
	defer release()
	for i, data := range []string{"first", "second", "third"} {
		_, err := runner.Run(t.Context(), Command{Executable: "test-write", Stdin: data, Timeout: 3 * time.Second}, nil)
		if err != nil {
			t.Fatalf("command %d: %v", i+1, err)
		}
		// One accepted session and one exec per write, including the one
		// that had to switch to a new transport.
		n := int32(i + 1)
		peer.check(t, n, n, n)
	}
	if got := peer.refusals.Load(); got != 1 {
		t.Fatalf("repeated channel refusals: %d", got)
	}
}

func TestSSHOperationRefusalOnFreshConnectionIsFinal(t *testing.T) {
	item, peer := operationFixture(t, func(i int32, ch ssh.NewChannel, p *operationPeer) {
		if i == 1 {
			p.success(ch)
			return
		}
		_ = ch.Reject(ssh.Prohibited, "denied")
	})
	runner, release := RunnerForOperation(item)
	defer release()
	cmd := Command{Executable: "test-write", Timeout: 3 * time.Second}
	if _, err := runner.Run(t.Context(), cmd, nil); err != nil {
		t.Fatal(err)
	}
	_, err := runner.Run(t.Context(), cmd, nil)
	var refused *ssh.OpenChannelError
	if !errors.As(err, &refused) {
		t.Fatalf("want channel refusal, got %v", err)
	}
	peer.check(t, 2, 3, 1)
}
