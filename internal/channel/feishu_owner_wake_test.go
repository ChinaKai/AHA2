package channel

import (
	"errors"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

func (f *webhookGroup) ownerEvent() domain.ChannelInboundEnvelope {
	e := f.wakeEvent()
	e.FeishuWake = nil
	e.Mentions = []domain.ChannelMention{{Key: "@_user_1", ExternalUserID: "ou_owner_fault"}}
	return e
}

func (f *webhookGroup) setOwnerWake(enabled bool) {
	f.t.Helper()
	g, err := f.service.SetFeishuGroupOwnerWake(f.ctx, f.owner.ID, f.instance.ID, f.group.ExternalChatID, enabled)
	f.check(err)
	if g.WakeOnOwnerMention != enabled {
		f.t.Fatal("owner preference not saved")
	}
}

func TestFeishuOwnerWakeBoundary(t *testing.T) {
	f := wakeGroup(t)
	e := f.ownerEvent()
	e.MentionedOwner = true
	f.expectWakeState(e, "listening")
	f.setOwnerWake(true)
	for _, m := range []domain.ChannelMention{
		{Key: "@_all", ExternalUserID: "ou_owner_fault"}, {Key: "@all", ExternalUserID: "ou_owner_fault"},
		{ExternalUserID: "@_all"}, {ExternalUserID: "@all"}, {ExternalUserID: "ou_OWNER_fault"}, {ExternalUserID: "ou_owner_fault", IsBot: true}, {DisplayName: "ou_owner_fault"},
	} {
		e := f.ownerEvent()
		e.MentionedOwner = true
		e.Mentions = []domain.ChannelMention{m}
		f.expectWakeState(e, "listening")
	}
	self := f.ownerEvent()
	self.ExternalSenderID = "ou_main"
	if _, _, err := f.service.ReceiveInbound(f.ctx, f.claims, self); !errors.Is(err, store.ErrChannelGroupSelf) {
		t.Fatalf("self echo: %v", err)
	}
	f.bindWake("ou_bot")
	for _, primary := range []bool{false, true} {
		e := f.wakeEvent()
		e.MentionedBot = primary
		e.Mentions = append(e.Mentions, f.ownerEvent().Mentions...)
		r := f.expectWakeState(e, "received")
		if r.NormalizedPayload["mentioned_bot"] != true || r.NormalizedPayload["mentioned_owner"] == true || (r.NormalizedPayload["feishu_wake"] == nil) != primary {
			t.Fatal("wrong dual mention priority")
		}
		e.ExternalEventID += "_retry"
		retry, dup, err := f.service.ReceiveInbound(f.ctx, f.claims, e)
		if err != nil || !dup || retry.ID != r.ID {
			t.Fatalf("duplicate: %v %v", dup, err)
		}
	}
	g, err := f.service.SetFeishuGroupReception(f.ctx, f.owner.ID, f.instance.ID, f.group.ExternalChatID, false)
	f.check(err)
	if !g.WakeOnOwnerMention {
		t.Fatal("owner preference lost")
	}
	if _, _, err := f.service.ReceiveInbound(f.ctx, f.claims, f.ownerEvent()); !errors.Is(err, store.ErrChannelGroupNotAllowed) {
		t.Fatalf("reception off: %v", err)
	}
}

func TestFeishuOwnerWakeRecheck(t *testing.T) {
	for _, reason := range []string{"switch", "owner", "permission"} {
		t.Run(reason, func(t *testing.T) {
			f := wakeGroup(t)
			f.setOwnerWake(true)
			r := f.expectWakeState(f.ownerEvent(), "received")
			switch reason {
			case "switch":
				f.setOwnerWake(false)
			case "owner":
				f.check(f.db.RevokeChannelOwnerIdentity(f.ctx, f.instance.ID, f.now))
			case "permission":
				i, err := f.db.ChannelInstance(f.ctx, f.instance.ID)
				f.check(err)
				delete(i.Config, "channel_permission_ids")
				_, err = f.db.UpdateChannelInstance(f.ctx, i, i.Revision)
				f.check(err)
			}
			hints, err := f.db.FeishuOwnerWakeHints(f.ctx, f.instance.ID)
			f.check(err)
			if len(hints) > 0 {
				t.Fatal("stale owner hint")
			}
			f.check(f.service.processInboundBatch(f.ctx))
			stored, err := f.db.ChannelInboxReceipt(f.ctx, f.instance.ID, r.ID)
			f.check(err)
			if stored.State != "failed" || stored.Outcome != store.ErrChannelGroupNotAllowed.Error() {
				t.Fatalf("stale wake: %s %s", stored.State, stored.Outcome)
			}
		})
	}
}

func TestFeishuOwnerWakeBotDialogue(t *testing.T) {
	f := wakeHost(t)
	f.setOwnerWake(true)
	e := f.ownerEvent()
	e.SenderType = "app"
	f.expectWakeState(e, "received")
	f.check(f.service.processInboundBatch(f.ctx))
	c := waitForFeishuHostTurnContext(t, f.db, f.group.HostTaskID, 2)
	actor, _ := c["actor"].(map[string]any)
	dialogue, _ := c["bot_dialogue"].(map[string]any)
	if actor["role"] != "participant" || actor["is_bot"] != true || dialogue["turn"] != float64(1) || c["mentioned_owner"] != true {
		t.Fatal("missing bot guard or owner provenance")
	}
}

func TestFeishuOwnerWakeQueuedHostRechecksBeforeClaim(t *testing.T) {
	f := wakeHost(t)
	f.setOwnerWake(true)
	r := f.expectWakeState(f.ownerEvent(), "received")
	claimed, err := f.db.ClaimChannelInbox(f.ctx, 10, f.now, time.Minute)
	f.check(err)
	if len(claimed) != 1 || claimed[0].ID != r.ID {
		t.Fatal("missing owner wake")
	}
	_, old, err := f.writeHostWake(claimed[0])
	f.check(err)
	f.setOwnerWake(false)
	// A stale owner wake at the front must not suppress the next verified bot mention.
	round, fresh, err := f.writeHostWake(f.claimHostWake())
	f.check(err)
	host, err := f.db.Task(f.ctx, f.group.HostTaskID)
	f.check(err)
	turn := domain.Turn{ID: domain.NewID("turn"), TaskID: host.ID, RoundID: round.ID, AgentID: "main", Attempt: 1, Required: true,
		InputMessageID: round.InputMessageID, Status: domain.TurnQueued, RuntimeConfigSnapshotID: host.RuntimeConfigSnapshotID,
		InboxBatchID: domain.NewID("batch"), QueuedAt: f.now}
	_, eligible, err := f.db.ClaimInboxAndCreateTurn(f.ctx, turn, []domain.AgentInboxItem{old, fresh}, nil)
	f.check(err)
	if len(eligible) != 1 || eligible[0].ID != fresh.ID {
		t.Fatal("stale owner wake survived claim or blocked valid mention")
	}
}
