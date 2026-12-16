package execution

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/backend"
	"github.com/ChinaKai/AHA2/internal/domain"
)

type dispatchSettings struct {
	reads int
	err   error
}

func (s *dispatchSettings) BackendSettings(context.Context) (domain.BackendSettings, error) {
	s.reads++
	return domain.BackendSettings{
		IdleTimeoutSeconds: domain.DefaultBackendIdleTimeoutSeconds,
		TurnTimeoutSeconds: domain.DefaultBackendTurnTimeoutSeconds,
	}, s.err
}

func TestExecutorBackendBinary(t *testing.T) {
	settings := &dispatchSettings{}
	var resolver app.BackendBinaryResolver = Executor{
		Codex:    backend.Codex{Binary: "  tools/codex "},
		Claude:   backend.Claude{Binary: "\ttools/claude"},
		DSH:      backend.DSH{Binary: "tools/dsh\n"},
		Agy:      backend.Agy{Binary: " tools/agy "},
		Settings: settings,
	}
	for _, id := range []string{"codex", "claude", "dsh", "agy"} {
		if got := resolver.BackendBinary(id); got != "tools/"+id {
			t.Errorf("BackendBinary(%q) = %q", id, got)
		}
		if got := (Executor{}).BackendBinary(id); got != "" {
			t.Errorf("PATH default for %q = %q, want empty", id, got)
		}
	}
	for _, id := range []string{"", "paper", "unknown", "CODEX", " dsh "} {
		if got := resolver.BackendBinary(id); got != "" {
			t.Errorf("unexpected command for %q: %q", id, got)
		}
	}
	if settings.reads != 0 {
		t.Errorf("binary lookup read timeout settings %d times", settings.reads)
	}
}

// A valid model cannot authorize fallback from an unknown snapshot backend.
func TestExecutorRejectsUnregisteredBackend(t *testing.T) {
	settings := &dispatchSettings{}
	executor := Executor{Settings: settings}
	req := app.ExecutionRequest{
		Workspace: domain.Workspace{Transport: "native", RootPath: t.TempDir()},
		Model:     domain.Model{Backend: "dsh", WireModel: "demo", WireAPI: "responses"},
	}
	for _, tc := range []struct{ name, id string }{
		{"paper", "paper"}, {"unknown", "unknown"}, {"empty", ""},
		{"case", "DSH"}, {"whitespace", " dsh "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := tc.id
			req.Snapshot.Backend = id
			before := settings.reads
			result, err := executor.Execute(t.Context(), req, func(event app.ExecutionEvent) {
				t.Errorf("unexpected event %q", event.Type)
			})
			if err == nil || err.Error() != fmt.Sprintf("unsupported backend %q", id) || result != (app.ExecutionResult{}) {
				t.Fatalf("Execute(%q) = %+v, %v", id, result, err)
			}
			if settings.reads != before+1 {
				t.Errorf("read timeout settings %d times, want once", settings.reads-before)
			}
		})
	}
}

// DSH validates the protocol before preparing a profile or running a command.
// Use that error to distinguish the selected adapter from a dispatch failure.
func TestExecutorDispatchUsesSnapshot(t *testing.T) {
	root := t.TempDir()
	executor := Executor{DSH: backend.DSH{Binary: filepath.Join(root, "absent-dsh")}}
	req := app.ExecutionRequest{
		Workspace: domain.Workspace{Transport: "native", RootPath: root},
		Snapshot:  domain.RuntimeConfigSnapshot{Backend: "dsh"},
		Model:     domain.Model{Backend: "paper", WireAPI: "unknown-wire"},
	}
	_, err := executor.Execute(t.Context(), req, func(event app.ExecutionEvent) {
		t.Errorf("unexpected event %q", event.Type)
	})
	if err == nil || err.Error() != `unsupported DSH wire API "unknown-wire"` {
		t.Fatalf("expected DSH protocol validation, got %v", err)
	}
}

func TestExecutorSettingsErrorPrecedesDispatch(t *testing.T) {
	cause := errors.New("settings unavailable")
	settings := &dispatchSettings{err: cause}
	executor := Executor{Settings: settings}
	for _, id := range []string{"dsh", "unknown"} {
		var req app.ExecutionRequest
		req.Snapshot.Backend = id
		result, err := executor.Execute(t.Context(), req, func(event app.ExecutionEvent) {
			t.Errorf("unexpected event %q", event.Type)
		})
		if !errors.Is(err, cause) || err.Error() != "read backend timeout settings: "+cause.Error() || result != (app.ExecutionResult{}) {
			t.Errorf("Execute(%q) = %+v, %v", id, result, err)
		}
	}
}
