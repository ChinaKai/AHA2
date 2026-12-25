package store

import (
	"context"
	"database/sql"
	"sync"
	"time"
)

// ReadTimings belongs to one request. Detail sections overlap, so individual
// spans must not be summed. Keys are fixed stage names, never SQL or arguments.
type ReadTimings struct {
	mu    sync.Mutex
	spans map[string]time.Duration
}
type readTimingKey struct{}

func WithReadTimings(ctx context.Context) (context.Context, *ReadTimings) {
	t := &ReadTimings{spans: make(map[string]time.Duration)}
	return context.WithValue(ctx, readTimingKey{}, t), t
}

func (t *ReadTimings) Durations() map[string]time.Duration {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make(map[string]time.Duration, len(t.spans))
	for k, d := range t.spans {
		out[k] = d.Round(time.Microsecond)
	}
	return out
}

func RecordReadTime(ctx context.Context, name string, start time.Time) {
	if t, _ := ctx.Value(readTimingKey{}).(*ReadTimings); t != nil {
		elapsed := time.Since(start)
		t.mu.Lock()
		t.spans[name] += elapsed
		t.mu.Unlock()
	}
}

// Time acquisition separately from SQLite and row decoding. Release the
// connection before any follow-up query, even on the single-reader sync pool.
func (s *Store) acquireReader(ctx context.Context, stage string) (*sql.Conn, func(), error) {
	start := time.Now()
	c, err := s.db.reader.Conn(ctx)
	RecordReadTime(ctx, stage+"_acquire", start)
	if err != nil {
		return nil, nil, err
	}
	acquired := time.Now()
	return c, sync.OnceFunc(func() { c.Close(); RecordReadTime(ctx, stage+"_read", acquired) }), nil
}
