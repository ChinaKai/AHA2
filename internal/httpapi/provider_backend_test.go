package httpapi

import "testing"

func TestResolveModelBackend(t *testing.T) {
	t.Parallel()
	tests := []struct {
		requested string
		wire      string
		want      string
		wantError bool
	}{
		{wire: "responses", want: "codex"},
		{wire: "chat", want: "codex"},
		{wire: "anthropic_messages", want: "claude"},
		{requested: "dsh", wire: "responses", want: "dsh"},
		{requested: "dsh", wire: "chat", want: "dsh"},
		{requested: "dsh", wire: "anthropic_messages", want: "dsh"},
		{requested: "codex", wire: "anthropic_messages", wantError: true},
		{requested: "claude", wire: "responses", wantError: true},
		{requested: "unknown", wire: "responses", wantError: true},
	}
	for _, test := range tests {
		got, err := resolveModelBackend(test.requested, test.wire)
		if test.wantError {
			if err == nil {
				t.Fatalf("resolveModelBackend(%q, %q) unexpectedly succeeded with %q", test.requested, test.wire, got)
			}
			continue
		}
		if err != nil || got != test.want {
			t.Fatalf("resolveModelBackend(%q, %q) = %q, %v; want %q", test.requested, test.wire, got, err, test.want)
		}
	}
}

func TestProviderWireNormalization(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		backend, wire, normalized, want string
	}{
		{"", "", "responses", "codex"},
		{" AuTo ", " AnThRoPiC_MeSsAgEs ", "anthropic_messages", "claude"},
		{"auto", "chat", "chat", "codex"},
		{"auto", "responses", "responses", "codex"},
		{" DSH ", " Chat_Completions ", "chat", "dsh"},
		{" CoDeX ", " Future ", "responses", "codex"},
	} {
		wire := normalizeWireAPI(tc.wire)
		got, err := resolveModelBackend(tc.backend, wire)
		if wire != tc.normalized || got != tc.want || err != nil {
			t.Errorf("backend=%q wire=%q: normalized=%q got=%q err=%v", tc.backend, tc.wire, wire, got, err)
		}
	}
	for _, wire := range []string{"", "Future", "chat_completions", " ANTHROPIC_MESSAGES "} {
		if got, err := resolveModelBackend("codex", wire); got != "codex" || err != nil {
			t.Errorf("raw codex wire %q: %q, %v", wire, got, err)
		}
	}
	if _, err := resolveModelBackend("dsh", " ChAt "); err == nil || err.Error() != `DSH Backend does not support wire API " ChAt "` {
		t.Errorf("raw dsh wire: %v", err)
	}
	if _, err := resolveModelBackend(" Other ", "responses"); err == nil || err.Error() != `unknown model backend " Other "` {
		t.Errorf("unknown backend: %v", err)
	}
}
