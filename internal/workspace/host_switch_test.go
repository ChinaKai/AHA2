package workspace

import (
	"errors"
	"testing"
	"time"
)

func TestSwitchTokenSignerCapacityNeverEvictsUnexpired(t *testing.T) {
	signer := NewSwitchTokenSigner()
	info := HostRuntimeInfo{Host: "host-a", OS: "linux", User: "svc"}
	base := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	ttl := 5 * time.Minute

	tokens := make([]string, 0, defaultMaxConsumedTokens)
	for i := 0; i < defaultMaxConsumedTokens; i++ {
		tok, exp := signer.Issue("codex", info, "none", "", "fp-none", base, ttl)
		verified, err := signer.Verify(tok, "codex", info, "none", "fp-none", base)
		if err != nil {
			t.Fatalf("token %d verify failed: %v", i, err)
		}
		if err := signer.Consume(verified.Nonce, exp, base); err != nil {
			t.Fatalf("token %d consume failed: %v", i, err)
		}
		tokens = append(tokens, tok)
	}

	// Capacity is full of unexpired records: the 1025th consumption must be
	// rejected rather than evicting any unexpired record.
	extraTok, extraExp := signer.Issue("codex", info, "none", "", "fp-none", base, ttl)
	extraVerified, err := signer.Verify(extraTok, "codex", info, "none", "fp-none", base)
	if err != nil {
		t.Fatalf("extra token verify failed: %v", err)
	}
	if err := signer.Consume(extraVerified.Nonce, extraExp, base); !errors.Is(err, ErrSwitchConfirmationCapacity) {
		t.Fatalf("expected ErrSwitchConfirmationCapacity on full table, got %v", err)
	}

	// Every single one of the 1024 unexpired consumed tokens must STILL reject replay.
	for i, tok := range tokens {
		if _, err := signer.Verify(tok, "codex", info, "none", "fp-none", base.Add(time.Minute)); !errors.Is(err, ErrSwitchConfirmationExpired) {
			t.Fatalf("unexpired token %d was evicted or accepted on replay: %v", i, err)
		}
	}

	// Once past expiry, expired entries are pruned and new confirmations succeed again.
	afterExpiry := base.Add(ttl + time.Second)
	freshTok, freshExp := signer.Issue("codex", info, "none", "", "fp-none", afterExpiry, ttl)
	freshVerified, err := signer.Verify(freshTok, "codex", info, "none", "fp-none", afterExpiry)
	if err != nil {
		t.Fatalf("fresh token after expiry verify failed: %v", err)
	}
	if err := signer.Consume(freshVerified.Nonce, freshExp, afterExpiry); err != nil {
		t.Fatalf("fresh token after expiry consume failed: %v", err)
	}
}
