package domain

import (
	"strings"
	"testing"
)

func TestChannelDisplayNameHelpers(t *testing.T) {
	if got := SanitizeChannelDisplayName("  张\r\n三\x00\x7f  "); got != "张三" {
		t.Fatalf("control characters kept: %q", got)
	}
	if got := SanitizeChannelDisplayName(strings.Repeat("字", 80)); len([]rune(got)) != 60 {
		t.Fatalf("not truncated to 60: %d", len([]rune(got)))
	}
	if got := SanitizeChannelDisplayName(" \n "); got != "" {
		t.Fatalf("blank name invented: %q", got)
	}
	placeholder := ChannelFallbackDisplayName(ChannelFallbackMember, "inst", "ou_1")
	if placeholder != ChannelFallbackDisplayName(ChannelFallbackMember, "inst", "ou_1") || placeholder == ChannelFallbackDisplayName(ChannelFallbackMember, "inst", "ou_2") {
		t.Fatalf("placeholder is not a stable per-identity value: %q", placeholder)
	}
	for _, prefix := range []string{ChannelFallbackMember, ChannelFallbackBot, ChannelFallbackChat, ChannelFallbackOwner, ChannelFallbackQuoted} {
		if !IsChannelFallbackDisplayName(ChannelFallbackDisplayName(prefix, "inst", "ou_1"), "inst", "ou_1") {
			t.Fatalf("%s placeholder not recognised", prefix)
		}
	}
	// Another identity's placeholder, or a real name that looks similar, is not ours.
	for _, name := range []string{"", ChannelFallbackDisplayName(ChannelFallbackMember, "inst", "ou_2"), "群成员 张三", "群成员", placeholder + "x"} {
		if IsChannelFallbackDisplayName(name, "inst", "ou_1") {
			t.Fatalf("%q treated as a placeholder", name)
		}
	}
	if !IsChannelFallbackDisplayName(ChannelLegacyFallbackBot, "inst", "ou_1") {
		t.Fatal("legacy bot placeholder not recognised")
	}
	if got := ResolvedChannelDisplayName(" "+placeholder+"\n", "inst", "ou_1"); got != "" {
		t.Fatalf("placeholder resolved as a name: %q", got)
	}
	if got := ResolvedChannelDisplayName("张三", "inst", "ou_1"); got != "张三" {
		t.Fatalf("real name dropped: %q", got)
	}
}
