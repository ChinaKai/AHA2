package workspace

import (
	"context"
	"errors"
	"net"
	"sync"

	"github.com/ChinaKai/AHA2/internal/domain"
	"golang.org/x/crypto/ssh"
)

// RunnerForOperation binds a short sequence of commands to one workspace
// snapshot. Defer the returned function at the call site. Never retain this
// runner across requests or change its SSH configuration.
func RunnerForOperation(item domain.Workspace) (Runner, func()) {
	runner := RunnerFor(item)
	if r, ok := runner.(*SSHRunner); ok {
		r.operation = &sshOperation{}
		return r, r.operation.close
	}
	return runner, func() {}
}

// Keep at most one idle connection. A command owns its client exclusively,
// so closing it on cancellation cannot interrupt a concurrent command.
type sshOperation struct {
	mu            sync.Mutex
	idle          *ssh.Client
	closed        bool
	singleSession bool
}

func (op *sshOperation) close() {
	op.mu.Lock()
	op.closed = true
	client := op.idle
	op.idle = nil
	op.mu.Unlock()
	if client != nil {
		_ = client.Close()
	}
}

func (op *sshOperation) release(client *ssh.Client, healthy bool) {
	if op != nil && healthy {
		op.mu.Lock()
		if !op.closed && !op.singleSession && op.idle == nil {
			op.idle = client
			op.mu.Unlock()
			return
		}
		op.mu.Unlock()
	}
	_ = client.Close()
}

// Only a failed channel open on a reused transport can lead to a redial.
// No exec request or stdin has been sent at that point.
func (runner *SSHRunner) openCommandSession(ctx context.Context) (*ssh.Client, *ssh.Session, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if op := runner.operation; op != nil {
		op.mu.Lock()
		client, closed := op.idle, op.closed
		op.idle = nil
		op.mu.Unlock()
		if closed {
			return nil, nil, net.ErrClosed
		}
		if client != nil {
			session, err := openSSHSession(ctx, client)
			if err == nil {
				return client, session, nil
			}
			_ = client.Close()
			var refused *ssh.OpenChannelError
			if errors.As(err, &refused) {
				// A server may limit sessions per transport or still be
				// releasing the previous slot. Use fresh connections for
				// the rest of this operation, including concurrent returns.
				op.mu.Lock()
				op.singleSession = true
				idle := op.idle
				op.idle = nil
				op.mu.Unlock()
				if idle != nil {
					_ = idle.Close()
				}
			}
			if err := ctx.Err(); err != nil {
				return nil, nil, err
			}
		}
	}
	client, err := runner.dial(ctx)
	if err != nil {
		return nil, nil, err
	}
	session, err := openSSHSession(ctx, client)
	if err != nil {
		_ = client.Close()
		return nil, nil, err
	}
	return client, session, nil
}

// NewSession has no context parameter. Closing this command's transport
// also bounds channel creation on a half-open connection.
func openSSHSession(ctx context.Context, client *ssh.Client) (*ssh.Session, error) {
	stop := context.AfterFunc(ctx, func() { _ = client.Close() })
	session, err := client.NewSession()
	if !stop() || ctx.Err() != nil {
		_ = client.Close()
		return nil, ctx.Err()
	}
	return session, err
}
