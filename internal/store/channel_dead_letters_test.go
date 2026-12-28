package store

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func seedDeadLetter(t *testing.T, f *multiGroupFixture, c domain.ChannelConversation, n int, state string) string {
	t.Helper()
	at := f.now.Add(time.Duration(n/2) * time.Second) // ties straddle page boundaries
	src, err := f.database.db.ExecContext(f.ctx, `INSERT INTO channel_source_events(id,source_key,source_revision,task_id,round_id,turn_id,conversation_item_id,event_class,event_type,semantic_payload_json,occurred_at)
 VALUES(?,?,1,?,'','','','message','agent_outreach','{}',?)`, domain.NewID("event"), domain.NewID("key"), f.taskOne.ID, timeString(at))
	if err != nil {
		t.Fatal(err)
	}
	seq, err := src.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	certainty := "confirmed_failure"
	if n <= 5 {
		certainty = "unknown"
	}
	id := fmt.Sprintf("dead-%04d", n)
	_, err = f.database.EnqueueChannelDelivery(f.ctx, domain.ChannelDelivery{
		ID: id, InstanceID: c.InstanceID, ConversationID: c.ID, SourceEventSequence: seq, StreamSequence: int64(n), IdempotencyKey: id, PayloadVersion: 1,
		SemanticPayload: map[string]any{"text": "private-marker"}, State: state, Attempts: 1, LastErrorCode: "raw-private-marker", OutcomeCertainty: certainty, CreatedAt: at, AvailableAt: at, UpdatedAt: at,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.database.db.ExecContext(f.ctx, `INSERT INTO channel_delivery_attempts(id,delivery_id,attempt_no,lease_id,outcome,started_at) VALUES(?,?,1,'private-marker',?,?)`, domain.NewID("attempt"), id, state, timeString(at))
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestDeadLetterPagesAndConcurrentSkip(t *testing.T) {
	f := newMultiGroupFixture(t)
	db, ctx, owner, instance := f.database, f.ctx, f.instanceA.OwnerID, f.instanceA.ID
	for i := 1; i <= 190; i++ {
		state := "dead_letter"
		if i > 135 {
			state = "delivered"
		}
		seedDeadLetter(t, f, f.privateA, i, state)
	}
	legacy, err := db.ChannelDeliveries(ctx, instance, 100)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, d := range legacy {
		if d.State == "dead_letter" {
			count++
		}
	}
	if count != 45 {
		t.Fatalf("old list showed %d", count)
	}
	page, err := db.ChannelDeadLetters(ctx, owner, instance, "", "", 31)
	if err != nil || page.Total != 135 || page.Unknown != 5 || page.Next == "" {
		t.Fatalf("first page: %d %d %v", page.Total, page.Unknown, err)
	}
	if strings.Contains(encodeJSON(page), "private-marker") {
		t.Fatal("untrusted data in inventory")
	}
	if _, err := db.ChannelDeadLetters(ctx, "other", instance, "", "", 31); err == nil {
		t.Fatal("wrong owner")
	}
	if _, err := db.ChannelDeadLetters(ctx, owner, f.instanceB.ID, "", page.Next, 31); err == nil {
		t.Fatal("wrong cursor scope")
	}
	selection := DeadLetterSelection{ConversationID: f.privateA.ID}
	for {
		for _, d := range page.Items {
			if d.ID != fmt.Sprintf("dead-%04d", len(selection.Items)+1) {
				t.Fatalf("unexpected order %q", d.ID)
			}
			selection.Items = append(selection.Items, d.DeadLetterRef)
		}
		if page.Next == "" {
			break
		}
		if len(selection.Items) == 31 {
			seedDeadLetter(t, f, f.privateA, 191, "dead_letter")
			seedDeadLetter(t, f, f.groupA1, 192, "dead_letter")
			seedDeadLetter(t, f, f.privateB, 193, "dead_letter")
			if err := db.SkipChannelDelivery(ctx, "dead-0001", instance, f.now); err != nil {
				t.Fatal(err)
			}
		}
		page, err = db.ChannelDeadLetters(ctx, owner, instance, "", page.Next, 31)
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(selection.Items) != 135 {
		t.Fatalf("got %d", len(selection.Items))
	}
	// A different send outcome and a row no longer in the DLQ must both be refused.
	if _, err := db.db.ExecContext(ctx, `UPDATE channel_delivery_outbox SET outcome_certainty='confirmed_failure' WHERE id='dead-0002'`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.db.ExecContext(ctx, `UPDATE channel_delivery_outbox SET state='delivered' WHERE id='dead-0003'`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.PrepareDeadLetterSkip(ctx, owner, instance, f.privateA.ID, []string{"dead-0192"}); err == nil {
		t.Fatal("mixed conversations")
	}
	if _, err := db.SkipOwnerDeadLetters(ctx, "wrong", instance, selection, f.now); err == nil {
		t.Fatal("foreign owner")
	}
	if _, err := db.SkipOwnerDeadLetters(ctx, owner, instance, DeadLetterSelection{ConversationID: f.privateA.ID, Items: []DeadLetterRef{selection.Items[3], selection.Items[3]}}, f.now); err == nil {
		t.Fatal("duplicate IDs")
	}
	// Force the second successful audit to fail: even the first skip must roll back.
	if _, err := db.db.ExecContext(ctx, `CREATE TRIGGER stop_skip BEFORE INSERT ON audit_events WHEN NEW.resource_id='dead-0005' BEGIN SELECT RAISE(ABORT,'audit failed'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SkipOwnerDeadLetters(ctx, owner, instance, selection, f.now); err == nil {
		t.Fatal("expected audit failure")
	}
	if _, err := db.db.ExecContext(ctx, `DROP TRIGGER stop_skip`); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	results := make(chan DeadLetterSkipResult, 2)
	for range 2 {
		wg.Go(func() {
			r, err := db.SkipOwnerDeadLetters(ctx, owner, instance, selection, f.now.Add(time.Hour))
			if err != nil {
				t.Error(err)
				return
			}
			results <- r
		})
	}
	wg.Wait()
	close(results)
	total := 0
	for r := range results {
		if r.Skipped+r.Already != 133 || r.Rejected != 2 || r.Remaining != 3 || len(r.Outcomes) != 135 {
			t.Fatalf("unexpected result %+v", r)
		}
		total += r.Skipped
		var audited, skips int
		err := db.db.QueryRowContext(ctx, `SELECT COUNT(*),COUNT(*) FILTER(WHERE action='channel.delivery.skip') FROM audit_events WHERE owner_id=? AND json_extract(data_json,'$.batch_id')=?`, owner, r.BatchID).Scan(&audited, &skips)
		if err != nil || audited != 135 || skips != r.Skipped {
			t.Fatalf("audit mismatch %d %d %v", audited, skips, err)
		}
	}
	if total != 132 {
		t.Fatalf("skipped %d", total)
	}
	for _, id := range []string{"dead-0002", "dead-0191", "dead-0192", "dead-0193"} {
		d, err := db.ChannelDelivery(ctx, id)
		if err != nil || d.State != "dead_letter" {
			t.Fatalf("changed %s %v", id, err)
		}
	}
	d, err := db.ChannelDelivery(ctx, "dead-0004")
	if err != nil || d.LastErrorCode != "raw-private-marker" || d.OutcomeCertainty != "unknown" || d.SemanticPayload["text"] != "private-marker" || d.State != "skipped" {
		t.Fatalf("history broken %v", err)
	}
	attempts, err := db.ChannelDeliveryAttempts(ctx, d.ID)
	if err != nil || len(attempts) != 1 || attempts[0].Outcome != "dead_letter" {
		t.Fatal("attempt lost")
	}
	if _, err := db.ReplayChannelDelivery(ctx, d.ID, instance, f.now); err == nil {
		t.Fatal("replayed a skipped row")
	}
	if rows, err := db.ClaimChannelDeliveries(ctx, instance, 100, f.now.Add(time.Hour), time.Minute); err != nil || len(rows) != 0 {
		t.Fatalf("unexpected sends %d %v", len(rows), err)
	}
	t.Log("legacy=45 total=135 unknown=5 concurrent skips=132 changed=2 previously skipped=1 remaining=3")
}

func TestDeadLetterApprovalBindingAndExpiry(t *testing.T) {
	now := time.Now().UTC()
	p := DeadLetterApproval{DeadLetterSelection: DeadLetterSelection{ConversationID: "conversation", Items: []DeadLetterRef{{ID: "original"}}}, OwnerID: "owner", InstanceID: "instance", Action: DeadLetterApprovalKind, ExpiresAt: now.Add(24 * time.Hour), Nonce: "unique"}
	raw, _ := json.Marshal(p)
	item := domain.PetApproval{ID: DeadLetterApprovalID(string(raw)), Kind: DeadLetterApprovalKind, CreatedAt: now, Payload: string(raw)}
	if _, err := CheckDeadLetterApproval(item, "owner", now); err != nil {
		t.Fatal(err)
	}
	if _, err := CheckDeadLetterApproval(item, "other", now); err == nil {
		t.Fatal("accepted foreign owner")
	}
	if _, err := CheckDeadLetterApproval(item, "owner", p.ExpiresAt); err == nil {
		t.Fatal("accepted expired approval")
	}
	item.Payload = strings.Replace(item.Payload, "original", "replacement", 1)
	if _, err := CheckDeadLetterApproval(item, "owner", now); err == nil {
		t.Fatal("accepted modified manifest")
	}
}
