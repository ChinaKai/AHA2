package domain

import "testing"

func TestClaudeOneMillionModel(t *testing.T) {
	t.Parallel()
	cases := []struct {
		model  string
		window int64
		want   string
	}{
		{"glm-5.4", 1_000_000, "glm-5.4[1m]"},
		{"glm-5.4", 1_500_000, "glm-5.4[1m]"},
		{" glm-5.4 ", 1_000_000, "glm-5.4[1m]"},
		{"glm-5.4", 999_999, "glm-5.4"},
		{"glm-5.4", 0, "glm-5.4"},
		{"glm-5.4[1m]", 1_000_000, "glm-5.4[1m]"},
		{"glm-5.4[1M]", 1_000_000, "glm-5.4[1M]"},
		{"", 1_000_000, ""},
		{"   ", 1_000_000, "   "},
	}
	for _, tc := range cases {
		if got := ClaudeOneMillionModel(tc.model, tc.window); got != tc.want {
			t.Fatalf("ClaudeOneMillionModel(%q, %d) = %q, want %q", tc.model, tc.window, got, tc.want)
		}
	}
}

func TestStripClaudeOneMillionMarker(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"glm-5.4[1m]":      "glm-5.4",
		"glm-5.4[1M]":      "glm-5.4",
		" glm-5.4[1m] ":    "glm-5.4",
		"glm-5.4":          "glm-5.4",
		"vendor/model-1m":  "vendor/model-1m",
		"[1m]":             "",
		"glm[1m]-preview":  "glm[1m]-preview",
		"glm-5.4[1m] [1M]": "glm-5.4",
		"glm-5.4[1m][1m]":  "glm-5.4",
		"[1M]":             "",
		" [1m] [1M] ":      "",
		"claude-sonnet-5":  "claude-sonnet-5",
	}
	for input, want := range cases {
		if got := StripClaudeOneMillionMarker(input); got != want {
			t.Fatalf("StripClaudeOneMillionMarker(%q) = %q, want %q", input, got, want)
		}
	}
}
