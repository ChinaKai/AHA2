package channel

import (
	"testing"

	"github.com/ChinaKai/AHA2/internal/store"
)

func TestDeadLetterSkipDoesNotTriggerFeishuFallback(t *testing.T) {
	env, svc, instance, claims, conv, task, transport, _ := setupFeishuAutoGroupFixture(t)
	ctx := env.ctx
	delivery, _, _, err := env.db.EnqueueTaskChannelOutreachTo(ctx, store.TaskChannelOutreachRequest{
		TaskID: task.ID, TurnID: "turn-dlq", RequestID: "request-dlq", Message: "synthetic payload", Purpose: "update", ConversationID: conv.ID, At: env.now,
	})
	if err != nil {
		t.Fatal(err)
	}
	leased, err := svc.ClaimDeliveries(ctx, claims, 10)
	if err != nil || len(leased) != 1 || leased[0].ID != delivery.ID {
		t.Fatalf("fixture claim %d: %v", len(leased), err)
	}
	if err := svc.NackDelivery(ctx, claims, delivery.ID, leased[0].LeaseID, "synthetic_timeout", "unknown", 0, true, ""); err != nil {
		t.Fatal(err)
	}
	page, err := svc.OwnerDeadLetters(ctx, env.owner.ID, instance.ID, conv.ID, "", 10)
	if err != nil || page.Unknown != 1 || len(page.Items) != 1 {
		t.Fatalf("unexpected inventory %v: %v", page, err)
	}
	selection := store.DeadLetterSelection{ConversationID: conv.ID, Items: []store.DeadLetterRef{page.Items[0].DeadLetterRef}}
	result, err := svc.SkipOwnerDeadLetters(ctx, env.owner.ID, instance.ID, selection)
	if err != nil || result.Skipped != 1 {
		t.Fatalf("skip %v: %v", result, err)
	}
	if _, err := svc.ReplayOwnerDelivery(ctx, env.owner.ID, delivery.ID); err == nil {
		t.Fatal("replay accepted stale state")
	}
	pending, err := svc.ClaimDeliveries(ctx, claims, 10)
	if err != nil || len(pending) != 0 || transport.postCount() != 0 {
		t.Fatalf("claims=%d webhook posts=%d error=%v", len(pending), transport.postCount(), err)
	}
}
