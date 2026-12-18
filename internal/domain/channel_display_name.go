package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// Prefixes of the deterministic placeholder names AHA invents when a provider
// event carries no real name. A placeholder is only a display fallback: it must
// never replace a name that was already resolved from the provider.
const (
	ChannelFallbackMember = "群成员"
	ChannelFallbackBot    = "群机器人"
	ChannelFallbackChat   = "群聊"
	ChannelFallbackOwner  = "Owner"
	ChannelFallbackQuoted = "引用消息发送者"
)

// ChannelLegacyFallbackBot is the name older Feishu plugins invented for a bot
// whose name lookup failed. It identifies nobody, so it counts as unresolved.
const ChannelLegacyFallbackBot = "其他机器人"

var channelFallbackPrefixes = []string{
	ChannelFallbackMember, ChannelFallbackBot, ChannelFallbackChat, ChannelFallbackOwner, ChannelFallbackQuoted,
}

// SanitizeChannelDisplayName trims a provider-supplied name, drops control
// characters (so it cannot forge extra lines or headers) and caps it at 60
// characters. It never invents a name: an empty input stays empty.
func SanitizeChannelDisplayName(value string) string {
	value = strings.Map(func(r rune) rune {
		if r == '\r' || r == '\n' || r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, strings.TrimSpace(value))
	if runes := []rune(value); len(runes) > 60 {
		value = string(runes[:60])
	}
	return value
}

func channelFallbackSuffix(instanceID, externalID string) string {
	digest := sha256.Sum256([]byte(instanceID + "\x00" + externalID))
	return hex.EncodeToString(digest[:3])
}

// ChannelFallbackDisplayName is the deterministic placeholder for an
// identity (or chat) that has never had a real name.
func ChannelFallbackDisplayName(prefix, instanceID, externalID string) string {
	return prefix + " " + channelFallbackSuffix(instanceID, externalID)
}

// IsChannelFallbackDisplayName reports whether value is one of the
// placeholder names generated for exactly this instance and external ID,
// whichever prefix produced it (historical receipts may carry any of them).
func IsChannelFallbackDisplayName(value, instanceID, externalID string) bool {
	value = strings.TrimSpace(value)
	if value == "" {
		return false
	}
	if value == ChannelLegacyFallbackBot {
		return true
	}
	suffix := channelFallbackSuffix(instanceID, externalID)
	for _, prefix := range channelFallbackPrefixes {
		if value == prefix+" "+suffix {
			return true
		}
	}
	return false
}

// ResolvedChannelDisplayName returns the sanitized provider name, or "" when
// the provider gave none or only echoed one of our own placeholders.
func ResolvedChannelDisplayName(value, instanceID, externalID string) string {
	value = SanitizeChannelDisplayName(value)
	if IsChannelFallbackDisplayName(value, instanceID, externalID) {
		return ""
	}
	return value
}
