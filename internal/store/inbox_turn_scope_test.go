package store

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func TestTurnInboxQueriesUseIndexes(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "aha2.db")
	database, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate an upgrade where the concurrent v182 migration has already run.
	if _, err := database.db.ExecContext(ctx, `
		DROP INDEX idx_agent_inbox_batch;
		DROP INDEX idx_agent_inbox_agent_sequence;
		DELETE FROM schema_migrations WHERE version=183;
		INSERT OR IGNORE INTO schema_migrations(version,applied_at) VALUES(182,'fixture');`); err != nil {
		database.Close()
		t.Fatal(err)
	}
	database = reopenAfterMigration(t, database, path)
	defer database.Close()

	args := []any{"task", "main", "batch", "turn"}
	branchLookups := []string{"batch_id=?", "delivered_turn_id=?"}
	for _, test := range []struct {
		name, query string
		args        []any
		lookups     []string
	}{
		{"document", channelDocumentTurnInboxQuery, args, branchLookups},
		{"owner web", ownerWebTurnInboxQuery, append(args, domain.OwnerWebMessageSource), branchLookups},
		{"statuses", channelStatusInboxQuery, args, branchLookups},
		{"receipt delivered", channelReceiptDeliveredQuery, append(args, "receipt"), branchLookups},
		{"receipt context", channelContextForReceiptQuery, []any{"task", "turn", "receipt"}, branchLookups},
		{"Feishu topic wake", feishuTopicWakeReceiptQuery, []any{"turn", "task", "main", "", "", "chat", "thread"}, branchLookups},
		{"live channel anchor", liveChannelAnchorQuery, append(args, "round"), branchLookups},
		{"pet wake", latestPetWorkWakeQuery, []any{"task", domain.PetWakeSourceKind, domain.PetWakeSourceKind},
			[]string{"batch_id=?", "delivered_turn_id=?", "task_id=? AND target_agent_id=? AND sequence>?"}},
		{"batch context", channelContextForInboxBatchQuery, []any{"batch"}, []string{"batch_id=?"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			plan := petInsightsPlan(t, database, test.query, test.args...)
			t.Log(plan)
			lines := strings.Split(plan, "\n")
			for _, lookup := range test.lookups {
				found := false
				for _, line := range lines {
					if strings.HasPrefix(line, "SEARCH ") && strings.Contains(line, "INDEX idx_agent_inbox_") && strings.Contains(line, lookup) {
						found = true
						break
					}
				}
				if !found {
					t.Errorf("missing indexed inbox lookup for %q", lookup)
				}
			}
			for _, line := range lines {
				if strings.HasPrefix(line, "SCAN agent_inbox") || strings.HasPrefix(line, "SCAN a ") ||
					strings.Contains(line, "INDEX idx_agent_inbox_pending") ||
					strings.Contains(line, "idx_agent_inbox_") &&
						(strings.HasSuffix(line, "(task_id=? AND target_agent_id=?)") || strings.HasSuffix(line, "(task_id=?)")) {
					t.Errorf("inbox history scan: %s", line)
				}
			}
		})
	}
}

func TestTurnInboxScopeMembership(t *testing.T) {
	ctx := context.Background()
	database, err := Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	task, round, turn := liveInboxTestTurn(t, database)
	owner := insertLiveInboxItem(t, database, task, round, "owner input")
	channel := insertLiveInboxItemWithSource(t, database, task, round.ID, "channel", "channel_group_message", "pending", "channel input")
	binding := ChannelDocumentBinding{InstanceID: "instance", ConversationID: "conversation"}
	const receipt = "receipt"
	const channelPayload = `{"channel_receipt_id":"receipt","channel_context":{"instance_id":"instance","conversation_id":"conversation","route":{"mode":"task_route"}}}`
	const ownerPayload = `{"source":"owner_web"}`

	for _, test := range []struct {
		name                                   string
		ownerBatch, ownerTurn, channelDelivery string
		count, initial, other                  int
		docOwner, webOwner                     bool
	}{
		{"batch only", turn.InboxBatchID, "", "", 1, 1, 0, true, true},
		{"live only", "", turn.ID, "", 1, 0, 0, true, false},
		{"overlap counts once", turn.InboxBatchID, turn.ID, "", 1, 1, 0, true, true},
		{"empty IDs are not membership", "", "", "", 0, 0, 0, false, false},
		{"mixed with live channel receipt", turn.InboxBatchID, turn.ID, turn.ID, 2, 1, 1, false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			for _, row := range []struct{ id, batch, delivered, payload string }{
				{owner, test.ownerBatch, test.ownerTurn, ownerPayload},
				{channel, "", test.channelDelivery, channelPayload},
			} {
				if _, err := database.db.ExecContext(ctx, `UPDATE agent_inbox SET batch_id=?,delivered_turn_id=?,payload_json=? WHERE id=?`,
					row.batch, row.delivered, row.payload, row.id); err != nil {
					t.Fatal(err)
				}
			}
			checkTurn := turn
			if test.count == 0 {
				checkTurn.InboxBatchID, checkTurn.ID = "", ""
			}
			args := []any{task.ID, turn.AgentID, checkTurn.InboxBatchID, checkTurn.ID}
			var count, initial, other int
			if err := database.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM ("+turnInboxScope+")", args...).Scan(&count); err != nil || count != test.count {
				t.Fatalf("matched rows=%d, want %d, err=%v", count, test.count, err)
			}
			args = append(args, domain.OwnerWebMessageSource)
			if err := database.db.QueryRowContext(ctx, ownerWebTurnInboxQuery, args...).Scan(&initial, &other); err != nil || initial != test.initial || other != test.other {
				t.Fatalf("initial=%d other=%d, want %d/%d, err=%v", initial, other, test.initial, test.other, err)
			}
			if allowed, err := database.ChannelDocumentTurnScope(ctx, checkTurn, binding); err != nil || allowed != test.docOwner {
				t.Fatalf("document owner-only=%v, want %v, err=%v", allowed, test.docOwner, err)
			}
			if allowed, err := database.OwnerWebTurnOnly(ctx, checkTurn); err != nil || allowed != test.webOwner {
				t.Fatalf("Web owner-only=%v, want %v, err=%v", allowed, test.webOwner, err)
			}
			// A batch-only check must not match a receipt whose live Turn is still empty.
			if allowed, err := database.ChannelReceiptDeliveredToTurn(ctx, task.ID, turn.InboxBatchID, "", receipt); err != nil || allowed {
				t.Fatalf("receipt leaked into batch: allowed=%v err=%v", allowed, err)
			}
			if allowed, err := database.ChannelReceiptDeliveredToTurn(ctx, task.ID, "", turn.ID, receipt); err != nil || allowed != (test.channelDelivery != "") {
				t.Fatalf("live receipt: allowed=%v err=%v", allowed, err)
			}
		})
	}
}
