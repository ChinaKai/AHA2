package execution

import (
	"testing"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/domain"
)

// task-1093 M6: a Task saved with Fast must not send service_tier=priority to
// a model whose catalog lists no Fast tier; an unknown catalog keeps it.
func TestNewBackendRequestDropsFastForModelWithoutFastTier(t *testing.T) {
	for _, tc := range []struct {
		name         string
		capabilities map[string]any
		stored, want bool
	}{
		{name: "catalog offers Fast", capabilities: map[string]any{"supports_fast_mode": true}, stored: true, want: true},
		{name: "catalog lists no Fast", capabilities: map[string]any{"supports_fast_mode": false}, stored: true, want: false},
		{name: "catalog did not say", capabilities: map[string]any{}, stored: true, want: true},
		{name: "Fast off", capabilities: map[string]any{"supports_fast_mode": true}, stored: false, want: false},
	} {
		request := app.ExecutionRequest{
			Snapshot: domain.RuntimeConfigSnapshot{FastMode: tc.stored},
			Model:    domain.Model{Backend: "codex", Capabilities: tc.capabilities},
		}
		if got := newBackendRequest(request, "gpt", nil).FastMode; got != tc.want {
			t.Errorf("%s: FastMode = %v, want %v", tc.name, got, tc.want)
		}
	}
}
