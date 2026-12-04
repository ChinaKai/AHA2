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
	if call == nil {
		if g.calls == nil {
			g.calls = make(map[agentContextKey]*agentContextRead)
		}
		readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
		call = &agentContextRead{done: make(chan struct{}), cancel: cancel}
		g.calls[key] = call
		go func(call *agentContextRead) {
			defer func() {
				call.cancel()
				if recover() != nil {
					call.err = fmt.Errorf("agent context read panicked")
				}
				g.mu.Lock()
				delete(g.calls, key)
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
			call.cancel()
		}
	}()

	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-call.done:
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return call.data, call.err
	}
}
