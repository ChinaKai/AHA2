package desktop

import (
	"context"
	_ "embed"
	"errors"
	"log/slog"
	"time"
)

//go:embed native_targets.cs
var nativeTargetsSource string

var _ TargetProvider = (*nativeProvider)(nil)

// Helper-only aggregate timings. Never include IDs, captions, coordinates,
// request payloads or raw helper errors in diagnostics or the HTTP catalog.
type targetTiming struct {
	Monitors   int64 `json:"monitors_ms"`
	Desktops   int64 `json:"desktops_ms"`
	Windows    int64 `json:"windows_ms"`
	Visited    int   `json:"visited"`
	Candidates int   `json:"candidates"`
}

func (p *nativeProvider) Targets(ctx context.Context) (Targets, error) {
	start := time.Now()
	release, err := p.targetQueue.acquire(ctx, true)
	wait := time.Since(start)
	if err != nil {
		slog.Info("desktop targets queue", "wait_ms", wait.Milliseconds(),
			"canceled", errors.Is(err, context.Canceled), "timeout", errors.Is(err, context.DeadlineExceeded))
		return Targets{}, err
	}
	// A canceled caller leaves immediately. Keep the slot until the worker
	// finishes setup or reaping, so the next caller cannot race a restart.
	type reply struct {
		value nativeResponse
		err   error
	}
	done := make(chan reply, 1)
	go func() {
		defer release()
		result, err := p.foregroundCall(ctx, nativeRequest{Operation: "targets"})
		t := result.TargetTiming
		slog.Info("desktop targets", "wait_ms", wait.Milliseconds(), "total_ms", time.Since(start).Milliseconds(),
			"monitors_ms", t.Monitors, "desktops_ms", t.Desktops, "windows_ms", t.Windows,
			"visited", t.Visited, "candidates", t.Candidates, "listed", len(result.Targets.Windows),
			"canceled", errors.Is(err, context.Canceled), "timeout", errors.Is(err, context.DeadlineExceeded), "failed", err != nil)
		done <- reply{result, err}
	}()
	var result nativeResponse
	select {
	case response := <-done:
		result, err = response.value, response.err
	case <-ctx.Done():
		return Targets{}, ctx.Err()
	}
	if ctx.Err() != nil {
		return Targets{}, ctx.Err()
	}
	if err != nil {
		return Targets{}, err
	}
	if result.Targets.Windows == nil {
		result.Targets.Windows = []Window{}
	}
	if result.Targets.Monitors == nil {
		result.Targets.Monitors = []Monitor{}
	}
	if result.Targets.Desktops == nil {
		result.Targets.Desktops = []VirtualDesktop{}
	}
	return result.Targets, nil
}

func (p *nativeProvider) SelectTarget(ctx context.Context, selection TargetSelection) (Window, error) {
	invalid := errors.New("desktop invalid_request")
	if len(selection.WindowID) > 128 || len(selection.DesktopID) > 64 || len(selection.MonitorID) > 128 {
		return Window{}, invalid
	}
	switch selection.Kind {
	case "window":
		if selection.WindowID == "" || selection.DesktopID != "" || selection.MonitorID != "" {
			return Window{}, invalid
		}
	case "desktop":
		if selection.DesktopID == "" || selection.WindowID != "" {
			return Window{}, invalid
		}
	case "new-desktop":
		if selection.DesktopID != "" || selection.WindowID != "" {
			return Window{}, invalid
		}
	default:
		return Window{}, invalid
	}
	result, err := p.foregroundCall(ctx, nativeRequest{Operation: "target_select", Selection: &selection})
	if err == nil {
		if selection.Kind == "window" && result.Window.ID != selection.WindowID ||
			selection.Kind != "window" && (result.Window.Kind != "desktop" || result.Window.DesktopID == "" || result.Window.MonitorID == "") {
			return Window{}, errors.New("desktop stale_target")
		}
	}
	return result.Window, err
}
