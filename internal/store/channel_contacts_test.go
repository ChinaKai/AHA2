package store

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func TestChannelContactsForConversationPrioritizesObservedMembers(t *testing.T) {
	ctx := context.Background()
	database, err := Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	instance, conversation := createDeliveryTestInstance(t, database)
	spokeAt := time.Date(2026, time.November, 28, 12, 0, 0, 0, time.UTC)
	mentionedAt := spokeAt.Add(150 * time.Millisecond)
	addParticipant := func(id, name string) {
		t.Helper()
		_, err := database.UpsertChannelParticipant(ctx, domain.ChannelIdentityLink{
			ID: id, InstanceID: instance.ID, ExternalUserID: "provider-" + id,
			DisplayName: name, LinkedAt: spokeAt,
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	addParticipant("speaker", "李四")
	addParticipant("mentioned", "王小二")
	if err := database.UpsertChannelConversationMember(ctx, conversation.ID, "speaker", false, spokeAt); err != nil {
		t.Fatal(err)
	}
	if err := database.UpsertChannelConversationMember(ctx, conversation.ID, "mentioned", false, mentionedAt); err != nil {
		t.Fatal(err)
	}

	roster := []ChannelMemberInput{{IdentityLinkID: "speaker"}}
	const silentMembers = 80
	for i := range silentMembers {
		id := fmt.Sprintf("roster-%03d", silentMembers-1-i)
		addParticipant(id, fmt.Sprintf("silent-%03d", i))
		roster = append(roster, ChannelMemberInput{IdentityLinkID: id})
	}
	if err := database.ReplaceProviderChannelMembers(ctx, conversation.ID, roster, spokeAt.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	contacts, err := database.ChannelContactsForConversation(ctx, instance.ID, conversation.ID, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(contacts) != 50 {
		t.Fatalf("got %d contacts, want 50", len(contacts))
	}
	for i, want := range []struct {
		id             string
		seenAt         time.Time
		providerActive bool
	}{
		{id: "mentioned", seenAt: mentionedAt},
		{id: "speaker", seenAt: spokeAt, providerActive: true},
	} {
		got := contacts[i]
		if got.IdentityLinkID != want.id || !got.LastSeenAt.Equal(want.seenAt) || got.ProviderActive != want.providerActive {
			t.Fatalf("contact %d = %+v, want %s (observed %s, provider_active=%t)", i, got, want.id, want.seenAt, want.providerActive)
		}
	}
	for i, got := range contacts[2:] {
		wantName := fmt.Sprintf("silent-%03d", i)
		if got.DisplayName != wantName || !got.LastSeenAt.IsZero() || !got.ProviderActive {
			t.Fatalf("contact %d = %+v, want %s (unobserved, provider_active=true)", i+2, got, wantName)
		}
	}
}
