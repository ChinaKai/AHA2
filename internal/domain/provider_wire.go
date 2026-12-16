package domain

import "slices"

// SupportsProviderWireAPI checks an explicit backend and a canonical Provider
// protocol. Callers own defaults, aliases and automatic backend selection.
func SupportsProviderWireAPI(backend, wireAPI string) bool {
	type pair struct{ backend, wireAPI string }
	return slices.Contains([]pair{
		{"codex", "responses"},
		{"codex", "chat"},
		{"claude", "anthropic_messages"},
		{"dsh", "responses"},
		{"dsh", "chat"},
		{"dsh", "anthropic_messages"},
	}, pair{backend, wireAPI})
}
