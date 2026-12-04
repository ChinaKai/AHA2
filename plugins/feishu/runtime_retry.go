package main

import (
	"context"
	"errors"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	runtimeInboundAttempts = 4
	runtimeInboundBudget   = 25 * time.Second
	runtimeInboundAttempt  = 8 * time.Second
	runtimeRetryAfterLimit = 5 * time.Minute
)

type runtimeRetryHint struct {
	status runtimeStatusError
	delay  time.Duration
}

func (e runtimeRetryHint) Error() string { return e.status.Error() }
func (e runtimeRetryHint) Unwrap() error { return e.status }

func runtimeRetryAfter(value string, now time.Time) time.Duration {
	value = strings.TrimSpace(value)
	if seconds, err := strconv.ParseUint(value, 10, 64); err == nil {
		return time.Duration(min(seconds, uint64(runtimeRetryAfterLimit/time.Second))) * time.Second
	} else if errors.Is(err, strconv.ErrRange) {
		return runtimeRetryAfterLimit
	}
	if at, err := http.ParseTime(value); err == nil {
		return min(runtimeRetryAfterLimit, max(0, at.Sub(now)))
	}
	return 0
}

func retryableRuntimeError(err error) bool {
	var status runtimeStatusError
	if errors.As(err, &status) {
		return status == http.StatusTooManyRequests || status >= 500 && status < 600
	}
	var transport *url.Error
	return errors.As(err, &transport) || errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
}

func runtimeDelay(err error, window time.Duration) time.Duration {
	// Equal jitter preserves some backpressure even when randomness is low.
	delay := window/2 + rand.N(window/2)
	var hint runtimeRetryHint
	if errors.As(err, &hint) {
		delay = max(delay, hint.delay)
	}
	return delay
}

func waitRuntime(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return ctx.Err() == nil
	}
}

func retryRuntimeInbound(parent context.Context, send func(context.Context) error, wait func(context.Context, time.Duration) bool) error {
	ctx, cancel := context.WithTimeout(parent, runtimeInboundBudget)
	defer cancel()
	deadline, _ := ctx.Deadline()
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		attemptCtx, stop := context.WithTimeout(ctx, runtimeInboundAttempt)
		err := send(attemptCtx)
		stop()
		if err == nil || attempt == runtimeInboundAttempts-1 || !retryableRuntimeError(err) {
			return err
		}
		delay := runtimeDelay(err, (500*time.Millisecond)<<attempt)
		if delay >= time.Until(deadline) || !wait(ctx, delay) {
			return err
		}
	}
}

type runtimePollBackoff struct {
	window time.Duration
}

func (b *runtimePollBackoff) next(err error, normal time.Duration) time.Duration {
	if err == nil {
		b.window = 0
	}
	if !retryableRuntimeError(err) {
		return normal
	}
	b.window = min(30*time.Second, max(2*time.Second, 2*b.window))
	return runtimeDelay(err, b.window)
}
