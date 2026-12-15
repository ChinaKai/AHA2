package channel

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func TestChannelRoundRecoveryKeepsReceipt(t *testing.T) {
	s, instance, claims := mediaTestService(t)
	ctx := t.Context()
	now := time.Now().UTC()
	const chat = "oc_allowed"
	conv := startFeishuMentionHost(t, s, instance, claims, chat, now)
	id := conv.HostTaskID
	deadline := time.Now().Add(10 * time.Second)
	for {
		task, err := s.store.Task(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if task.Status == domain.TaskWaitingUser {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("seed Turn did not settle")
		}
		time.Sleep(5 * time.Millisecond)
	}
	// Model the startup window with a durable failed Turn but no close marker.
	db, err := sql.Open("sqlite", filepath.Join(s.store.DataDir(), "aha2.db")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("UPDATE tasks SET status='active' WHERE id=?", id); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE turns SET status='failed',error='old failure' WHERE task_id=?", id); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE task_rounds SET status='running',finished_at='',pending_task_status='' WHERE task_id=?", id); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TRIGGER refuse_close BEFORE UPDATE OF pending_task_status ON task_rounds
 WHEN OLD.status='running' BEGIN SELECT RAISE(ABORT,'close unavailable'); END`); err != nil {
		t.Fatal(err)
	}
	receipt, dup, err := s.ReceiveInbound(ctx, claims, domain.ChannelInboundEnvelope{SchemaVersion: 1, InstanceID: instance.ID, EventType: "message", ChatType: "group", ExternalChatID: chat, ExternalSenderID: "ou_human", ExternalEventID: "after-restart", ExternalMessageID: "om_after_restart", MentionedBot: true, SenderType: "user", Content: "resume once", OccurredAt: now})
	if err != nil || dup {
		t.Fatalf("submit %v %v", dup, err)
	}
	if err := s.processInboundBatch(ctx); err != nil {
		t.Fatal(err)
	}
	stored, err := s.store.ChannelInboxReceipt(ctx, instance.ID, receipt.ID)
	if err != nil || stored.State != "processing" || stored.AHAMessageID != "" || stored.LeaseUntil.IsZero() {
		t.Fatalf("lost retry: state=%s err=%v", stored.State, err)
	}
	if _, err := db.Exec("DROP TRIGGER refuse_close"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE channel_inbox_dedup SET lease_until='2000-01-01T00:00:00Z' WHERE id=?", receipt.ID); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := s.processInboundBatch(ctx); err != nil {
			t.Fatal(err)
		}
	}
	stored, err = s.store.ChannelInboxReceipt(ctx, instance.ID, receipt.ID)
	if err != nil || stored.State != "processed" || stored.AHAMessageID == "" {
		t.Fatalf("not retried: state=%s err=%v", stored.State, err)
	}
	var n int
	if err := db.QueryRow("SELECT COUNT(*) FROM agent_inbox WHERE task_id=? AND message_id=?", id, stored.AHAMessageID).Scan(&n); err != nil || n != 1 {
		t.Fatalf("delivery count=%d %v", n, err)
	}
}
