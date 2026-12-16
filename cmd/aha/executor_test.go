package main

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/backend"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/execution"
)

type executorSettings struct {
	value domain.BackendSettings
	reads int
	err   error
}

func (s *executorSettings) BackendSettings(context.Context) (domain.BackendSettings, error) {
	s.reads++
	return s.value, s.err
}

func TestControlPlaneExecutor(t *testing.T) {
	options, err := parseServeOptions("test", []string{
		"--codex-bin", "tools/codex", "--claude-bin", "tools/claude",
		"--dsh-bin", "tools/dsh", "--agy-bin", "tools/agy",
	})
	if err != nil {
		t.Fatal(err)
	}
	settings := &executorSettings{err: errors.New("read failure")}
	e, err := newExecutor(options, settings)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"codex", "claude", "dsh", "agy"} {
		if got := e.BackendBinary(id); got != "tools/"+id {
			t.Errorf("command for %s = %q", id, got)
		}
	}
	var req app.ExecutionRequest
	req.Snapshot.Backend = "unknown"
	_, err = e.Execute(t.Context(), req, func(app.ExecutionEvent) { t.Error("unexpected event") })
	if settings.reads != 1 || !errors.Is(err, settings.err) {
		t.Fatalf("settings reads = %d, error = %v", settings.reads, err)
	}
}

func TestControlPlaneRejectsUnregisteredBackend(t *testing.T) {
	e, err := newExecutor(serveOptions{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var req app.ExecutionRequest
	req.Snapshot.Backend = "paper"
	req.Workspace = domain.Workspace{Transport: "native", RootPath: t.TempDir()}
	_, err = e.Execute(t.Context(), req, func(app.ExecutionEvent) { t.Error("unexpected event") })
	if err == nil || err.Error() != `unsupported backend "paper"` || e.BackendBinary("paper") != "" {
		t.Fatalf("unexpected production registration: %v", err)
	}
}

type paperAdapter struct{ config execution.AdapterConfig }

func paperRegistration() execution.Registration {
	return execution.Registration{
		ID: "paper", Binary: "  tools/paper two  ",
		New: func(c execution.AdapterConfig) backend.Adapter { return paperAdapter{c} },
	}
}

func (a paperAdapter) Execute(ctx context.Context, req backend.Request, emit func(backend.Event)) (backend.Result, error) {
	emit(backend.Event{Type: "agent_progress", Data: map[string]any{
		"config": a.config, "model": req.Model, "wire": req.WireAPI, "prompt": req.Prompt,
		"session": req.ProviderSessionID, "filesystem": req.Filesystem, "approval": req.Approval,
	}})
	if ctx.Err() != nil {
		return backend.Result{Reply: "partial", ExitCode: 23, ProviderSessionID: "interrupted"}, ctx.Err()
	}
	emit(backend.Event{Type: "agent_message", Data: map[string]any{"text": "done", "final": true}})
	return backend.Result{Reply: "done", ProviderSessionID: "next"}, nil
}

func TestSingleReplyRegistration(t *testing.T) {
	newTestExecutor := func(settings execution.BackendSettingsProvider) execution.Executor {
		t.Helper()
		e, err := newExecutor(serveOptions{}, settings)
		if err != nil {
			t.Fatal(err)
		}
		e, err = e.WithAdapters(paperRegistration())
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	req := app.ExecutionRequest{
		Workspace: domain.Workspace{Transport: "native", RootPath: t.TempDir()},
		Snapshot:  domain.RuntimeConfigSnapshot{Backend: "paper", WireModel: "snapshot"},
		Model:     domain.Model{Backend: "dsh", WireModel: "demo", WireAPI: "responses"},
		Prompt:    "hello", ProviderSessionID: "previous", Filesystem: "read-only", Approval: "never",
	}
	check := func(e execution.Executor, idle, turn time.Duration, stop bool) {
		t.Helper()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var events []app.ExecutionEvent
		got, err := e.Execute(ctx, req, func(v app.ExecutionEvent) {
			events = append(events, v)
			if stop {
				cancel()
			}
		})
		wantEvents := []app.ExecutionEvent{{Type: "agent_progress", Data: map[string]any{
			"config": execution.AdapterConfig{Binary: "tools/paper two", IdleTimeout: idle, Timeout: turn},
			"model":  "demo", "wire": "responses", "prompt": "hello", "session": "previous",
			"filesystem": "read-only", "approval": "never",
		}}}
		want := app.ExecutionResult{Reply: "done", ProviderSessionID: "next"}
		var wantErr error
		if stop {
			want = app.ExecutionResult{Reply: "partial", ExitCode: 23, ProviderSessionID: "interrupted"}
			wantErr = context.Canceled
		} else {
			wantEvents = append(wantEvents, app.ExecutionEvent{Type: "agent_message", Data: map[string]any{"text": "done", "final": true}})
		}
		if !errors.Is(err, wantErr) || got != want || !reflect.DeepEqual(events, wantEvents) {
			t.Fatalf("result = %+v, error = %v, events = %+v, want %+v, %v, %+v", got, err, events, want, wantErr, wantEvents)
		}
	}
	check(newTestExecutor(nil), 10*time.Minute, 10*time.Hour, false)
	settings := &executorSettings{}
	e := newTestExecutor(settings)
	if e.BackendBinary("paper") != "tools/paper two" || e.BackendBinary("other") != "" || settings.reads != 0 {
		t.Fatal("binary resolution read settings or selected another command")
	}
	settings.value = domain.BackendSettings{IdleTimeoutSeconds: 1020, TurnTimeoutSeconds: 39600}
	check(e, 17*time.Minute, 11*time.Hour, false)
	settings.value = domain.BackendSettings{IdleTimeoutSeconds: 661, TurnTimeoutSeconds: 36001}
	check(e, 661*time.Second, 36001*time.Second, true)
	if settings.reads != 2 {
		t.Fatalf("settings reads = %d, want 2", settings.reads)
	}
	req.Snapshot.Backend = "other"
	_, err := e.Execute(t.Context(), req, func(app.ExecutionEvent) { t.Error("event on unknown ID") })
	if err == nil || err.Error() != `unsupported backend "other"` {
		t.Fatalf("unknown ID: %v", err)
	}
}
