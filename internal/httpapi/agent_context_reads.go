package httpapi

import (
	"context"
	"fmt"
	"sync"
	"time"
)

type agentContextKey struct {
	task, agent string
}

type agentContextRead struct {
	ctx     context.Context
	done    chan struct{}
	cancel  context.CancelFunc
	waiters int
	data    map[string]any
	err     error
}

// The map only retains in-flight reads. A disconnected caller cannot cancel a
// read that another caller is waiting for.
type agentContextReads struct {
	mu    sync.Mutex
	calls map[agentContextKey]*agentContextRead
}

func (g *agentContextReads) read(ctx context.Context, key agentContextKey, timeout time.Duration, load func(context.Context, agentContextKey) (map[string]any, error)) (map[string]any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	g.mu.Lock()
	call := g.calls[key]
	if call == nil || call.ctx.Err() != nil {
		if g.calls == nil {
			g.calls = make(map[agentContextKey]*agentContextRead)
		}
		readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
		call = &agentContextRead{ctx: readCtx, done: make(chan struct{}), cancel: cancel}
		g.calls[key] = call
		go func(call *agentContextRead) {
			defer call.cancel()
			defer func() {
				if recover() != nil {
					call.err = fmt.Errorf("agent context read panicked")
				}
				g.mu.Lock()
				g.remove(key, call)
				close(call.done)
				g.mu.Unlock()
			}()
			call.data, call.err = load(readCtx, key)
			if readCtx.Err() != nil {
				call.err = readCtx.Err()
			}
		}(call)
	}
	call.waiters++
	g.mu.Unlock()
	defer func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		call.waiters--
		if call.waiters == 0 {
			g.remove(key, call)
			call.cancel()
		}
	}()

	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-call.ctx.Done():
		// A normal completion also cancels the load context after publishing
		// the result. Prefer the result if it has already been published.
		select {
		case <-call.done:
		default:
			return nil, call.ctx.Err()
		}
	case <-call.done:
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return call.data, call.err
}

// Called with g.mu held. An obsolete load may finish after a replacement.
func (g *agentContextReads) remove(key agentContextKey, call *agentContextRead) {
	if g.calls[key] == call {
		delete(g.calls, key)
	}
}
