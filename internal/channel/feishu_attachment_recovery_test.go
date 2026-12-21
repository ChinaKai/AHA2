package channel

import (
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

// Exercise the transition between claims, not just the webhook renderer.
// A native job is already a send authorization, even before its ACK.
func TestFeishuAttachmentAfterRecovery(t *testing.T) {
	for _, transition := range []string{"resume", "month", "app"} {
		for _, outcome := range []struct {
			name            string
			status          int
			code, certainty string
		}{
			{"unknown", 503, "feishu_webhook_unknown", "unknown"},
			{"rejected", 400, "feishu_webhook_rejected", "confirmed_failure"},
			{"accepted", 0, "", "provider_accepted"},
		} {
			t.Run(transition+"/"+outcome.name, func(t *testing.T) {
				f := newWebhookGroup(t, false)
				// The two claims straddle midnight in Beijing only in the month case.
				f.now = time.Date(2030, 1, 31, 15, 59, 58, 0, time.UTC)
				if transition != "month" {
					f.now = f.now.Add(-time.Hour)
				}
				f.question("asker")
				img, err := f.db.CreateAttachment(f.ctx, f.task.ID, "photo.png", "image/png", []byte("\x89PNG\r\n\x1a\nfixture"), f.now)
				f.check(err)
				d := f.reply([]string{"zcore"}, []string{img.ID})
				body := f.claim(1)
				if body.ID != d.ID {
					t.Fatal("body not first")
				}
				f.http.nextStatus = outcome.status
				f.rejectNativeBody(body)
				f.result(d.ID, outcome.code, outcome.certainty)
				f.post(1, []string{"ou_asker", "ou_zcore"}, nil)
				h, err := f.service.OwnerFeishuWebhook(f.ctx, f.owner.ID, f.instance.ID, f.group.ExternalChatID)
				f.check(err)
				if !h.Limited {
					t.Fatal("missing quota signal")
				}
				if transition != "month" {
					in := FeishuWebhookInput{Action: "resume", Revision: h.Revision}
					if transition == "app" {
						in.Action, in.Mode = "save", "app"
					}
					_, err = f.service.UpdateFeishuWebhook(f.ctx, f.owner.ID, f.instance.ID, f.group.ExternalChatID, in)
					f.check(err)
				}
				f.now = f.now.Add(time.Second)
				items, err := f.service.ClaimDeliveries(f.ctx, f.claims, 20)
				f.check(err)
				for _, item := range items {
					if item.SemanticPayload["kind"] != "attachment" || item.SemanticPayload["attachment_id"] != img.ID || item.Target["receive_id"] != f.group.ExternalChatID || item.SourceEventSequence != d.SourceEventSequence {
						t.Fatal("unexpected plugin job")
					}
					f.acceptNativeImage(item)
				}
				f.claim(0)
				if f.http.postCount() != 1 {
					t.Fatal("webhook repeated body or released image")
				}
				part := f.attachmentPart(d, img.ID)
				t.Logf("body=%s webhook_posts=%d native_image_jobs=%d image=%s/%s", outcome.certainty, f.http.postCount(), len(items), part.State, part.OutcomeCertainty)
				if outcome.code != "" {
					if len(items) != 0 || part.State != "dead_letter" || part.LastErrorCode != "feishu_webhook_body_unconfirmed" || part.OutcomeCertainty != "confirmed_failure" || part.LeaseID != "" || part.ProviderMessageID != "" {
						t.Fatal("attachment released without an accepted body")
					}
				} else if len(items) != 1 || part.State != "delivered" || part.OutcomeCertainty != "provider_accepted" || part.ProviderMessageID != "om_photo" || part.Attempts != 1 {
					t.Fatal("accepted body did not release exactly one image")
				}
				f.result(d.ID, outcome.code, outcome.certainty)
			})
		}
	}
}

func (f *webhookGroup) attachmentPart(body domain.ChannelDelivery, id string) domain.ChannelDelivery {
	f.t.Helper()
	ds, err := f.db.ChannelDeliveries(f.ctx, f.instance.ID, 50)
	f.check(err)
	for _, d := range ds {
		if d.SourceEventSequence == body.SourceEventSequence && d.SubscriptionID == body.SubscriptionID && d.ConversationID == body.ConversationID && d.SemanticPayload["attachment_id"] == id && d.State != "replayed" {
			return d
		}
	}
	f.t.Fatal("missing attachment")
	return domain.ChannelDelivery{}
}

func (f *webhookGroup) rejectNativeBody(body domain.ChannelDelivery) {
	f.check(f.service.NackDelivery(f.ctx, f.claims, body.ID, body.LeaseID, store.FeishuMonthLimit, "confirmed_failure", 0, true, "req"))
}

func (f *webhookGroup) acceptNativeImage(img domain.ChannelDelivery) {
	f.check(f.service.RecordMediaUpload(f.ctx, f.claims, img.ID, img.LeaseID, "", "image", "img_photo"))
	f.check(f.service.AckDelivery(f.ctx, f.claims, img.ID, img.LeaseID, "om_photo", "req", nil))
}

func TestFeishuAttachmentAfterRevokedReply(t *testing.T) {
	f := newWebhookGroup(t, true)
	f.question("asker")
	ids := []string{f.attachment("image/png"), f.attachment("image/jpeg")}
	d := f.reply([]string{"zcore"}, ids)
	f.check(f.db.ReplaceTaskChannelContacts(f.ctx, f.task.ID, f.instance.ID, f.group.ID, nil, f.now))
	f.claim(0)
	f.result(d.ID, "feishu_webhook_mention_unavailable", "confirmed_failure")
	h, err := f.service.OwnerFeishuWebhook(f.ctx, f.owner.ID, f.instance.ID, f.group.ExternalChatID)
	f.check(err)
	_, err = f.service.UpdateFeishuWebhook(f.ctx, f.owner.ID, f.instance.ID, f.group.ExternalChatID, FeishuWebhookInput{Action: "save", Revision: h.Revision, Mode: "app"})
	f.check(err)
	for _, id := range ids {
		f.claim(0)
		part := f.attachmentPart(d, id)
		if part.LastErrorCode != "feishu_webhook_body_unconfirmed" || part.State != "dead_letter" || part.Attempts != 1 {
			t.Fatal("attachment bypassed rejected body")
		}
	}
	if f.http.postCount() != 0 {
		t.Fatal("revoked reply reached webhook")
	}
	// The declined parts must not block unrelated later traffic.
	next := f.outreach("announcement", nil, nil)
	if f.claim(1).ID != next.ID {
		t.Fatal("wrong delivery after declined attachments")
	}
}
