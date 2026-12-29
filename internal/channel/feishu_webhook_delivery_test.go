package channel

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/agentapi"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

type webhookGroup struct {
	*providerTestEnv
	t        *testing.T
	service  *Service
	instance domain.ChannelInstance
	claims   RuntimeClaims
	group    domain.ChannelConversation
	task     domain.Task
	http     *recordedHookTransport
}

func newWebhookGroup(t *testing.T, direct bool) *webhookGroup {
	e, s, i, c, g, task, rt, _ := setupFeishuAutoGroupFixture(t)
	f := &webhookGroup{e, t, s, i, c, g, task, rt}
	if direct {
		h, err := s.OwnerFeishuWebhook(e.ctx, e.owner.ID, i.ID, g.ExternalChatID)
		f.check(err)
		h.Mode = "webhook"
		f.check(e.db.SaveFeishuWebhook(e.ctx, e.owner.ID, &h, false))
	}
	var members []store.ChannelMemberInput
	var contacts []store.TaskChannelContactInput
	for _, id := range []string{"asker", "human", "zcore", "bot"} {
		bot := id == "zcore" || id == "bot"
		link, err := e.db.UpsertChannelParticipant(e.ctx, domain.ChannelIdentityLink{ID: id, InstanceID: i.ID, ExternalUserID: "ou_" + id, Role: "participant", DisplayName: id, Status: "active", LinkedAt: e.now})
		f.check(err)
		f.check(e.db.UpsertChannelConversationMember(e.ctx, g.ID, link.ID, bot, e.now))
		// The provider member list omits both observed bots.
		if !bot {
			members = append(members, store.ChannelMemberInput{IdentityLinkID: id})
		}
		if id != "asker" {
			contacts = append(contacts, store.TaskChannelContactInput{IdentityLinkID: id})
		}
	}
	f.check(e.db.ReplaceProviderChannelMembers(e.ctx, g.ID, members, e.now))
	f.check(e.db.ReplaceTaskChannelContacts(e.ctx, task.ID, i.ID, g.ID, contacts, e.now))
	return f
}

func (f *webhookGroup) check(err error) {
	f.t.Helper()
	if err != nil {
		f.t.Fatal(err)
	}
}

func (f *webhookGroup) question(actor string) {
	f.t.Helper()
	msg := domain.Message{ID: "msg", TaskID: f.task.ID, Role: "user", Sender: "owner", Content: "question", CreatedAt: f.now}
	round := domain.TaskRound{ID: "round", TaskID: f.task.ID, InputMessageID: msg.ID, Status: domain.RoundRunning, CreatedAt: f.now, StartedAt: f.now}
	_, _, err := f.db.CreateMessageRoundAndTurn(f.ctx, msg, round, domain.Turn{ID: "turn", TaskID: f.task.ID, AgentID: "main", Status: domain.TurnRunning, InputMessageID: msg.ID, RuntimeConfigSnapshotID: f.task.RuntimeConfigSnapshotID, Attempt: 1, Required: true, QueuedAt: f.now})
	f.check(err)
	route, err := f.db.ActiveChannelTaskRoute(f.ctx, f.group.ID)
	f.check(err)
	bot := actor == "bot"
	q := domain.ChannelInboundEnvelope{InstanceID: f.instance.ID, ExternalChatID: f.group.ExternalChatID, ChatType: "group", ExternalSenderID: "ou_" + actor, SenderIsBot: bot, SenderType: "user", ThreadID: "omt_topic", ExternalMessageID: "om_question", MentionedBot: true, Content: `<at user_id="all">fake</at>`}
	if bot {
		q.SenderType = "app"
	}
	raw, _ := json.Marshal(q)
	var normalized map[string]any
	f.check(json.Unmarshal(raw, &normalized))
	_, _, err = f.db.ReceiveChannelGroupMessage(f.ctx, domain.ChannelInboxReceipt{ID: "receipt", InstanceID: f.instance.ID, ExternalEventID: "evt", EventType: "message", State: "processed", OccurredAt: f.now, ReceivedAt: f.now, NormalizedPayload: normalized}, route, q)
	f.check(err)
	payload, _ := json.Marshal(map[string]any{"channel_receipt_id": "receipt", "channel_context": map[string]any{
		"endpoint": domain.ChannelEndpointGroupDigitalHuman, "conversation_id": f.group.ID, "instance_id": f.instance.ID, "thread_id": q.ThreadID,
		"actor": map[string]any{"identity_link_id": actor, "is_bot": bot, "display_name": actor},
		"route": map[string]any{"mode": "task_route", "route_id": route.ID, "target_task_id": f.task.ID}}})
	db, err := sql.Open("sqlite", filepath.Join(f.dataDir, "aha2.db"))
	f.check(err)
	defer db.Close()
	_, err = db.Exec(`UPDATE conversation_items SET payload_json=? WHERE turn_id='turn' AND kind='user_message'`, string(payload))
	f.check(err)
	_, err = db.Exec(`INSERT INTO agent_inbox(id,task_id,round_id,target_agent_id,source_agent_id,source_kind,source_turn_id,message_id,content,payload_json,status,batch_id,created_at,claimed_at,processed_at,delivered_turn_id,delivered_at)
 VALUES('inbox',?,'round','main','owner','owner_message','','','question',?,'delivered_in_turn','','','','','turn','')`, f.task.ID, string(payload))
	f.check(err)
}

func (f *webhookGroup) reply(ids, atts []string) domain.ChannelDelivery {
	f.t.Helper()
	d, err := f.service.SendAgentChannelReply(f.ctx, agentapi.Claims{TaskID: f.task.ID, TurnID: "turn", AgentID: "main"}, AgentChannelReplyInput{
		RequestID: domain.NewID("req"), InboundReceiptID: "receipt", Message: `answer <at user_id="ou_not_authorized">fake</at>`, MentionIdentityLinkIDs: ids, AttachmentIDs: atts})
	f.check(err)
	return d
}

func (f *webhookGroup) outreach(text string, ids, atts []string) domain.ChannelDelivery {
	f.t.Helper()
	d, _, _, err := f.db.EnqueueTaskChannelOutreachTo(f.ctx, store.TaskChannelOutreachRequest{TaskID: f.task.ID, TurnID: "turn", RequestID: domain.NewID("req"), Message: text, Purpose: "blocker", ConversationID: f.group.ID, IdentityIDs: ids, AttachmentIDs: atts, At: f.now})
	f.check(err)
	return d
}

func (f *webhookGroup) claim(count int) domain.ChannelDelivery {
	f.t.Helper()
	f.now = f.now.Add(time.Second)
	items, err := f.service.ClaimDeliveries(f.ctx, f.claims, 20)
	f.check(err)
	if len(items) != count {
		f.t.Fatalf("plugin claims=%d want %d", len(items), count)
	}
	if count == 0 {
		return domain.ChannelDelivery{}
	}
	return items[0]
}

func (f *webhookGroup) result(id, code, certainty string) {
	f.t.Helper()
	d, err := f.db.ChannelDelivery(f.ctx, id)
	f.check(err)
	state := "delivered"
	if code != "" {
		state = "dead_letter"
	}
	if d.State != state || d.OutcomeCertainty != certainty || d.LastErrorCode != code || d.Attempts != 1 {
		f.t.Fatalf("state=%s certainty=%s error=%s attempts=%d", d.State, d.OutcomeCertainty, d.LastErrorCode, d.Attempts)
	}
	a, err := f.db.ChannelDeliveryAttempts(f.ctx, id)
	f.check(err)
	if len(a) != 1 || a[0].Transport != "feishu_webhook" || (a[0].Outcome != "provider_accepted" && code == "") || (a[0].Outcome != "dead_letter" && code != "") || a[0].ErrorCode != code {
		f.t.Fatal("missing webhook attempt result")
	}
}

func (f *webhookGroup) post(count int, mentions, images []string) {
	f.t.Helper()
	var body struct {
		Type    string `json:"msg_type"`
		Content struct {
			Post struct {
				Zh struct {
					Lines [][]map[string]string `json:"content"`
				} `json:"zh_cn"`
			} `json:"post"`
		} `json:"content"`
	}
	f.check(json.Unmarshal([]byte(f.http.lastPost()), &body))
	var ids, keys []string
	for _, line := range body.Content.Post.Zh.Lines {
		for _, node := range line {
			switch node["tag"] {
			case "at":
				ids = append(ids, node["user_id"])
			case "img":
				keys = append(keys, node["image_key"])
			case "text":
			default:
				f.t.Fatal("unexpected markup")
			}
		}
	}
	if body.Type != "post" || len(body.Content.Post.Zh.Lines) == 0 || f.http.postCount() != count || !slices.Equal(ids, mentions) || !slices.Equal(keys, images) {
		f.t.Fatalf("posts=%d @=%v images=%v", f.http.postCount(), ids, keys)
	}
}

func TestFeishuWebhookObservedBotQueue(t *testing.T) {
	f := newWebhookGroup(t, false)
	f.question("asker")
	ids := []string{"ou_asker", "ou_zcore"}
	d := f.reply([]string{"zcore", "zcore"}, nil)
	app := f.claim(1)
	if app.ID != d.ID || app.Target["mention_user_ids"] != `["ou_asker","ou_zcore"]` || f.http.postCount() != 0 {
		t.Fatal("native target changed")
	}
	f.check(f.service.NackDelivery(f.ctx, f.claims, d.ID, app.LeaseID, store.FeishuMonthLimit, "confirmed_failure", 0, false, "req"))
	f.result(d.ID, "", "provider_accepted")
	f.post(1, ids, nil)
	if !strings.Contains(f.http.lastPost(), "omt_topic") || !strings.Contains(f.http.lastPost(), "om_question") || strings.Count(f.http.lastPost(), "fake") != 2 {
		t.Fatal("lost quoted context or literal markup")
	}
	f.check(f.service.NackDelivery(f.ctx, f.claims, d.ID, app.LeaseID, store.FeishuMonthLimit, "confirmed_failure", 0, false, "duplicate"))
	d = f.reply([]string{"zcore"}, nil)
	f.claim(0)
	f.post(2, ids, nil)
	f.result(d.ID, "", "provider_accepted")
	d, err := f.service.SendAgentTaskChannelMessage(f.ctx, agentapi.Claims{TaskID: f.task.ID, TurnID: "turn", AgentID: "main"}, AgentOutreachInput{RequestID: "out", Purpose: "blocker", ConversationID: f.group.ID, Message: "only bot", MentionIdentityLinkIDs: []string{"zcore"}})
	f.check(err)
	f.claim(0)
	f.post(3, ids[1:], nil)
	f.result(d.ID, "", "provider_accepted")
}

func TestFeishuWebhookOnlyMentions(t *testing.T) {
	f := newWebhookGroup(t, true)
	f.question("bot")
	d := f.reply([]string{"human", "bot", "zcore"}, nil)
	f.claim(0)
	f.result(d.ID, "", "provider_accepted")
	f.post(1, []string{"ou_bot", "ou_human", "ou_zcore"}, nil)
	d = f.outreach("announcement", nil, nil)
	f.claim(0)
	f.result(d.ID, "", "provider_accepted")
	f.post(2, nil, nil)
	d = f.outreach("check permissions", []string{"human", "zcore"}, nil)
	f.check(f.db.ReplaceTaskChannelContacts(f.ctx, f.task.ID, f.instance.ID, f.group.ID, nil, f.now))
	f.claim(0)
	f.result(d.ID, "feishu_webhook_mention_unavailable", "confirmed_failure")
	f.claim(0)
	if f.http.postCount() != 2 {
		t.Fatal("revoked contact still sent")
	}
}

func (f *webhookGroup) attachment(media string) string {
	f.t.Helper()
	a, err := f.db.CreateAttachment(f.ctx, f.task.ID, "private-name", media, []byte("synthetic"), f.now)
	f.check(err)
	return a.ID
}

func (f *webhookGroup) card(id, expected string) {
	f.t.Helper()
	page, err := f.db.ConversationPage(f.ctx, f.task.ID, 0, 0, 100, nil)
	f.check(err)
	for _, item := range page.Items {
		if item.Payload["delivery_id"] == id {
			if item.Payload["delivery_state"] != expected {
				f.t.Fatalf("card=%v want=%s", item.Payload["delivery_state"], expected)
			}
			return
		}
	}
	f.t.Fatal("missing delivery card")
}

func (f *webhookGroup) upload(ids ...string) domain.ChannelDelivery {
	f.t.Helper()
	job := f.claim(1)
	if got, ok := job.SemanticPayload["upload_ids"].([]string); !ok || !slices.Equal(got, ids) || len(job.Target) != 0 || len(job.SemanticPayload) != 2 || job.SemanticPayload["kind"] != "feishu_webhook_upload" {
		f.t.Fatal("unexpected upload job")
	}
	for _, id := range ids {
		_, content, err := f.service.DeliveryAttachment(f.ctx, f.claims, job.ID, job.LeaseID, id)
		f.check(err)
		if string(content) != "synthetic" {
			f.t.Fatal("wrong attachment")
		}
		f.check(f.service.RecordMediaUpload(f.ctx, f.claims, job.ID, job.LeaseID, id, "image", "img_test_"+id))
	}
	return job
}
func (f *webhookGroup) finishUpload(job domain.ChannelDelivery) {
	f.t.Helper()
	f.check(f.service.NackDelivery(f.ctx, f.claims, job.ID, job.LeaseID, "feishu_webhook_upload_complete", "confirmed_failure", 0, true, ""))
}

func TestFeishuWebhookImageLeaseAndMixedFile(t *testing.T) {
	f := newWebhookGroup(t, false)
	a, b := f.attachment("image/png"), f.attachment("image/jpeg")
	d := f.outreach("photos", []string{"zcore"}, []string{a, b, f.attachment("application/pdf")})
	native := f.claim(1)
	for _, id := range []string{b, a} {
		f.check(f.service.RecordMediaUpload(f.ctx, f.claims, d.ID, native.LeaseID, id, "image", "img_"+id))
	}
	f.check(f.service.NackDelivery(f.ctx, f.claims, d.ID, native.LeaseID, store.FeishuMonthLimit, "confirmed_failure", 0, true, "req"))
	f.result(d.ID, "", "provider_accepted")
	f.post(1, []string{"ou_zcore"}, []string{"img_" + a, "img_" + b})
	f.card(d.ID, "attachment_pending")
	f.claim(0)
	f.card(d.ID, "attachment_failed")
	parts, err := f.db.ChannelDeliveries(f.ctx, f.instance.ID, 20)
	f.check(err)
	found := false
	for _, part := range parts {
		if part.SourceEventSequence == d.SourceEventSequence && part.ID != d.ID {
			f.result(part.ID, "feishu_webhook_file_unsupported", "confirmed_failure")
			found = true
		}
	}
	if !found || f.http.postCount() != 1 || strings.Contains(f.http.lastPost(), "private-name") {
		t.Fatal("unsupported file sent or hidden")
	}
	a = f.attachment("image/webp")
	d = f.outreach("direct", nil, []string{a})
	job := f.upload(a)
	f.finishUpload(job)
	f.post(2, nil, []string{"img_test_" + a})
	f.result(d.ID, "", "provider_accepted")
	f.finishUpload(job)
	f.claim(0)
	if f.http.postCount() != 2 {
		t.Fatal("duplicate upload callback resent body")
	}
}

func TestFeishuWebhookReplyImageAndUncertainResult(t *testing.T) {
	f := newWebhookGroup(t, true)
	f.question("asker")
	d := f.reply([]string{"zcore"}, []string{f.attachment("image/png")})
	f.claim(0)
	f.post(1, []string{"ou_asker", "ou_zcore"}, nil)
	f.card(d.ID, "attachment_pending")
	job := f.upload("")
	f.finishUpload(job)
	f.result(job.ID, "", "provider_accepted")
	f.card(d.ID, "provider_accepted")
	f.post(2, nil, []string{"img_test_"})
	if !strings.Contains(f.http.lastPost(), "omt_topic") || strings.Contains(f.http.lastPost(), "answer") {
		t.Fatal("standalone image repeated reply")
	}
	d = f.reply(nil, []string{f.attachment("image/gif")})
	f.claim(0)
	job = f.upload("")
	f.http.nextStatus = 503
	f.finishUpload(job)
	f.result(job.ID, "feishu_webhook_unknown", "unknown")
	f.card(d.ID, "attachment_unknown")
	f.claim(0)
	if f.http.postCount() != 4 {
		t.Fatal("unknown attachment retried")
	}
	d = f.reply(nil, []string{f.attachment("image/png")})
	f.http.nextStatus = 200
	f.http.nextBody = "bad response"
	f.claim(0)
	f.claim(0)
	f.result(d.ID, "feishu_webhook_unknown", "unknown")
	f.card(d.ID, "delivery_unknown")
	if f.http.postCount() != 5 {
		t.Fatal("orphaned image posted")
	}
}

func TestFeishuWebhookSendGuards(t *testing.T) {
	for _, tc := range []struct{ name, change string }{
		{"inactive", `UPDATE channel_identity_links SET status='revoked' WHERE id='zcore'`},
		{"self", `UPDATE channel_instances SET config_json=json_set(config_json,'$.runtime_bot_open_id','ou_zcore')`},
		{"invalid", `UPDATE channel_identity_links SET external_user_id='all' WHERE id='zcore'`},
		{"not observed", `UPDATE channel_conversation_members SET observed_at='' WHERE identity_link_id='zcore'`},
		{"synced human removed", `UPDATE channel_conversation_members SET provider_active=0 WHERE identity_link_id='human'`},
		{"other group", `DELETE FROM channel_conversation_members WHERE identity_link_id='zcore'`},
		{"other instance", `UPDATE channel_identity_links SET instance_id='different' WHERE id='zcore'`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newWebhookGroup(t, true)
			d := f.outreach("secret", []string{"human", "zcore"}, nil)
			execTestSQL(t, f.dataDir, "PRAGMA foreign_keys=OFF", tc.change)
			f.claim(0)
			f.result(d.ID, "feishu_webhook_mention_unavailable", "confirmed_failure")
			f.card(d.ID, "mention_unavailable")
			if f.http.postCount() != 0 {
				t.Fatal("unauthorized post")
			}
		})
	}
}

func TestFeishuWebhookMediaAndSizeFailures(t *testing.T) {
	f := newWebhookGroup(t, true)
	d := f.outreach(strings.Repeat("文", 7000), nil, nil)
	f.claim(0)
	f.result(d.ID, "feishu_webhook_too_large", "confirmed_failure")
	a := f.attachment("image/png")
	d = f.outreach("missing", nil, []string{a})
	job := f.claim(1)
	f.finishUpload(job)
	f.result(d.ID, "feishu_webhook_image_unavailable", "confirmed_failure")
	a = f.attachment("image/png")
	d = f.outreach("bad key", nil, []string{a})
	job = f.claim(1)
	f.check(f.service.RecordMediaUpload(f.ctx, f.claims, d.ID, job.LeaseID, a, "image", "https://invalid.example/"))
	f.finishUpload(job)
	f.result(d.ID, "feishu_webhook_media_invalid", "confirmed_failure")
	a = f.attachment("image/png")
	d = f.outreach("revoked", []string{"zcore"}, []string{a})
	job = f.upload(a)
	f.check(f.db.ReplaceTaskChannelContacts(f.ctx, f.task.ID, f.instance.ID, f.group.ID, nil, f.now))
	f.finishUpload(job)
	f.result(d.ID, "feishu_webhook_mention_unavailable", "confirmed_failure")
	if f.http.postCount() != 0 {
		t.Fatal("unsafe body sent")
	}
	d = f.outreach(strings.Repeat("文", 6000), nil, nil)
	f.http.nextStatus = 200
	f.http.nextBody = `{"code":19021,"msg":"private details"}`
	f.claim(0)
	f.result(d.ID, "feishu_webhook_rejected", "confirmed_failure")
	f.claim(0)
	if f.http.postCount() != 1 || !strings.Contains(f.http.lastPost(), strings.Repeat("文", 6000)) {
		t.Fatal("long text lost or retried")
	}
}

func TestFeishuWebhookTopicOutreachOnlyChosenContacts(t *testing.T) {
	f := newWebhookGroup(t, true)
	route, err := f.db.ActiveChannelTaskRoute(f.ctx, f.group.ID)
	f.check(err)
	_, _, err = f.db.ReceiveChannelGroupMessage(f.ctx, domain.ChannelInboxReceipt{ID: "anchor", InstanceID: f.instance.ID, ExternalEventID: "evt", EventType: "message", State: "processed", ReceivedAt: f.now, OccurredAt: f.now, NormalizedPayload: map[string]any{
		"instance_id": f.instance.ID, "external_chat_id": f.group.ExternalChatID, "chat_type": "group", "external_sender_id": "ou_asker", "sender_type": "user", "mentioned_bot": true, "thread_id": "omt_example", "external_message_id": "om_anchor", "content": "original question",
	}}, route, domain.ChannelInboundEnvelope{ExternalChatID: f.group.ExternalChatID, MentionedBot: true, ThreadID: "omt_example"})
	f.check(err)
	msg := domain.Message{ID: "msg", TaskID: f.task.ID, Role: "user", Sender: "owner", Content: "request", CreatedAt: f.now}
	round := domain.TaskRound{ID: "round", TaskID: f.task.ID, InputMessageID: msg.ID, Status: domain.RoundRunning, CreatedAt: f.now, StartedAt: f.now}
	_, _, err = f.db.CreateMessageRoundAndTurn(f.ctx, msg, round, domain.Turn{ID: "turn", TaskID: f.task.ID, AgentID: "main", Status: domain.TurnRunning, InputMessageID: msg.ID, RuntimeConfigSnapshotID: f.task.RuntimeConfigSnapshotID, Attempt: 1, Required: true, QueuedAt: f.now, InboxBatchID: "batch"})
	f.check(err)
	execTestSQL(t, f.dataDir, `INSERT INTO agent_inbox(id,task_id,round_id,target_agent_id,source_agent_id,source_kind,source_turn_id,message_id,content,payload_json,status,batch_id,created_at,claimed_at,processed_at,delivered_turn_id,delivered_at)
 SELECT 'inbox',task_id,'round','main','owner','owner_message','','msg','request','{"source":"owner_web"}','claimed','batch','','','','','' FROM turns WHERE id='turn'`)
	d, _, _, err := f.db.EnqueueTaskChannelOutreachTo(f.ctx, store.TaskChannelOutreachRequest{TaskID: f.task.ID, TurnID: "turn", RequestID: "out", Message: "topic", Purpose: domain.ChannelOutreachOwnerRequest, ThreadAnchorReceiptID: "anchor", ConversationID: f.group.ID, IdentityIDs: []string{"human", "zcore"}, At: f.now})
	f.check(err)
	f.claim(0)
	f.result(d.ID, "", "provider_accepted")
	f.post(1, []string{"ou_human", "ou_zcore"}, nil)
	if !strings.Contains(f.http.lastPost(), "original question") || !strings.Contains(f.http.lastPost(), "omt_example") {
		t.Fatal("lost topic context")
	}
}

func TestFeishuWebhookUploadLeaseCannotAcknowledgeOrResend(t *testing.T) {
	f := newWebhookGroup(t, true)
	id := f.attachment("image/png")
	d := f.outreach("upload only", nil, []string{id})
	job := f.claim(1)
	if f.service.AckDelivery(f.ctx, f.claims, d.ID, job.LeaseID, "invalid", "req", nil) == nil {
		t.Fatal("upload accepted as a send")
	}
	f.now = f.now.Add(time.Minute)
	f.claim(0)
	stored, err := f.db.ChannelDelivery(f.ctx, d.ID)
	f.check(err)
	if stored.State != "dead_letter" || stored.LastErrorCode != "feishu_webhook_image_unavailable" || stored.OutcomeCertainty != "confirmed_failure" {
		t.Fatal("expired upload reclaimed")
	}
	f.finishUpload(job)
	f.claim(0)
	if f.http.postCount() != 0 {
		t.Fatal("late callback released the message")
	}
	id = f.attachment("image/gif")
	d = f.outreach("no download", nil, []string{id})
	job = f.claim(1)
	f.check(f.service.NackDelivery(f.ctx, f.claims, d.ID, job.LeaseID, "feishu_webhook_image_unavailable", "confirmed_failure", 0, true, ""))
	f.result(d.ID, "feishu_webhook_image_unavailable", "confirmed_failure")
	if f.http.postCount() != 0 {
		t.Fatal("photo lost silently")
	}
}

func TestFeishuWebhookPrePostFailuresAreTerminal(t *testing.T) {
	for _, tc := range []struct{ name, code string }{
		{"expired", "feishu_webhook_lease_expired"},
		{"timeout", "feishu_webhook_reserve_timeout"},
		{"canceled", "feishu_webhook_reserve_canceled"},
		{"storage", "feishu_webhook_reserve_failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newWebhookGroup(t, true)
			d := f.outreach("do not send", []string{"zcore"}, nil)
			ds, err := f.db.ClaimChannelDeliveries(f.ctx, f.instance.ID, 1, f.now, 30*time.Second)
			f.check(err)
			if len(ds) != 1 || ds[0].ID != d.ID {
				t.Fatal("missing claim")
			}
			p, err := f.db.PrepareFeishuHook(f.ctx, f.instance.ID, d.ID, ds[0].LeaseID, false, "", f.now)
			f.check(err)
			if p == nil || p.Failure != "" {
				t.Fatal("missing plan")
			}
			ctx := f.ctx
			switch tc.name {
			case "expired":
				f.now = ds[0].LeaseUntil
			case "timeout":
				var cancel context.CancelFunc
				ctx, cancel = context.WithDeadline(ctx, time.Now().Add(-time.Second))
				defer cancel()
			case "canceled":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			case "storage":
				execTestSQL(t, f.dataDir, "ALTER TABLE channel_task_contacts RENAME TO unavailable_contacts")
			}
			f.check(f.service.deliverFeishuHook(ctx, p))
			f.result(d.ID, tc.code, "confirmed_failure")
			page, err := f.db.ChannelDeadLetters(f.ctx, f.owner.ID, f.instance.ID, f.group.ID, "", 10)
			f.check(err)
			if len(page.Items) != 1 || page.Items[0].ErrorCode != tc.code || page.Items[0].Unknown {
				t.Fatalf("unexpected dead letters: %+v", page.Items)
			}
			f.now = f.now.Add(time.Minute)
			f.claim(0)
			if f.http.postCount() != 0 {
				t.Fatal("failed reservation reached HTTP")
			}
		})
	}
}

func TestFeishuWebhookRechecksContactAfterReservation(t *testing.T) {
	f := newWebhookGroup(t, true)
	d := f.outreach("not authorized any more", []string{"zcore"}, nil)
	ds, err := f.db.ClaimChannelDeliveries(f.ctx, f.instance.ID, 1, f.now, time.Minute)
	f.check(err)
	if len(ds) != 1 || ds[0].ID != d.ID {
		t.Fatal("missing claim")
	}
	p, err := f.db.PrepareFeishuHook(f.ctx, f.instance.ID, d.ID, ds[0].LeaseID, false, "", f.now)
	f.check(err)
	if p == nil || p.Failure != "" {
		t.Fatal("missing plan")
	}
	f.check(f.db.ReplaceTaskChannelContacts(f.ctx, f.task.ID, f.instance.ID, f.group.ID, nil, f.now))
	f.check(f.service.deliverFeishuHook(f.ctx, p))
	f.result(d.ID, "feishu_webhook_binding_changed", "confirmed_failure")
	if f.http.postCount() != 0 {
		t.Fatal("late revocation ignored")
	}
}

func TestFeishuWebhookImageAfterNativeBody(t *testing.T) {
	f := newWebhookGroup(t, false)
	f.question("asker")
	execTestSQL(t, f.dataDir, `UPDATE channel_group_receipts SET thread_id='' WHERE receipt_id='receipt'`, `UPDATE channel_inbox_dedup SET normalized_payload_json=json_set(normalized_payload_json,'$.thread_id','') WHERE id='receipt'`)
	d := f.reply(nil, []string{f.attachment("image/png")})
	body := f.claim(1)
	f.check(f.service.AckDelivery(f.ctx, f.claims, body.ID, body.LeaseID, "om_sent", "req", nil))
	img := f.claim(1)
	f.check(f.service.RecordMediaUpload(f.ctx, f.claims, img.ID, img.LeaseID, "", "image", "img_reuse"))
	f.check(f.service.NackDelivery(f.ctx, f.claims, img.ID, img.LeaseID, store.FeishuMonthLimit, "confirmed_failure", 0, true, "req"))
	f.result(img.ID, "", "provider_accepted")
	f.card(d.ID, "provider_accepted")
	if f.http.postCount() != 1 || !strings.Contains(f.http.lastPost(), `"msg_type":"image"`) || !strings.Contains(f.http.lastPost(), `"image_key":"img_reuse"`) || strings.Contains(f.http.lastPost(), "answer") {
		t.Fatal("native body repeated or image not reused")
	}
}

func TestFeishuWebhookExplicitOwnerAndBot(t *testing.T) {
	f := newWebhookGroup(t, true)
	owner, err := f.db.ChannelOwnerIdentity(f.ctx, f.instance.ID)
	f.check(err)
	f.check(f.db.ReplaceProviderChannelMembers(f.ctx, f.group.ID, []store.ChannelMemberInput{{IdentityLinkID: "human"}, {IdentityLinkID: owner.ID}}, f.now))
	f.check(f.db.ReplaceTaskChannelContacts(f.ctx, f.task.ID, f.instance.ID, f.group.ID, []store.TaskChannelContactInput{{IdentityLinkID: "human"}, {IdentityLinkID: owner.ID}, {IdentityLinkID: "zcore"}, {IdentityLinkID: "bot"}}, f.now))
	d := f.outreach("explicit recipients", []string{owner.ID, "human", "bot", "zcore"}, nil)
	f.claim(0)
	f.post(1, []string{owner.ExternalUserID, "ou_human", "ou_bot", "ou_zcore"}, nil)
	f.result(d.ID, "", "provider_accepted")
}

func TestFeishuWebhookImageSizeAndUploadQuota(t *testing.T) {
	f := newWebhookGroup(t, false)
	d := f.outreach("missing image", nil, []string{f.attachment("image/png")})
	leased := f.claim(1)
	f.check(f.service.NackDelivery(f.ctx, f.claims, d.ID, leased.LeaseID, store.FeishuMonthLimit, "confirmed_failure", 0, true, "req"))
	f.result(d.ID, "feishu_webhook_image_unavailable", "confirmed_failure")
	a, err := f.db.CreateAttachment(f.ctx, f.task.ID, "too-large.png", "image/png", make([]byte, MaxMediaImageBytes+1), f.now)
	f.check(err)
	d = f.outreach("too large", nil, []string{a.ID})
	f.claim(0)
	f.result(d.ID, "feishu_webhook_image_too_large", "confirmed_failure")
	if f.http.postCount() != 0 {
		t.Fatal("text delivered without bundled image")
	}
}
