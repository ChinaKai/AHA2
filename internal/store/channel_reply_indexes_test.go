package store

import (
	"path/filepath"
	"strings"
	"testing"
)

const dropChannelReplyIndexesSQL = dropFeishuOwnerWakeSQL + `
	DROP INDEX idx_agent_inbox_channel_receipt;
	DROP INDEX idx_conversation_channel_dialogue;
	DELETE FROM schema_migrations WHERE version=219;`

func TestChannelReplyQueryPlans(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "aha2.db")
	legacy, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer legacy.Close()
	conn := rawConn(t, legacy)
	if _, err := conn.ExecContext(ctx, dropChannelReplyIndexesSQL+`
		INSERT INTO conversation_items(id,task_id,category,kind,summary,payload_json,created_at)
		VALUES('bad','task','chat','user_message','','{',''),
		      ('ended','task','update','agent_channel_route','','{"inbound_receipt_id":"ended","status_reason":"reply_decision_end"}',''),
		      ('closed','task','update','agent_channel_route','','{"inbound_receipt_id":"closed","receipt_reply_end":false}','');
		INSERT INTO agent_inbox(id,task_id,round_id,target_agent_id,source_agent_id,source_kind,content,payload_json,created_at)
		VALUES('bad','task','round','main','owner','owner_message','','{',''),
		      ('original','task','round','main','owner','owner_message','first',
		       '{"channel_receipt_id":"receipt","channel_context":{"route":{"route_id":"old"}}}',''),
		      ('continuation','task','round','main','owner','owner_message','last',
		       '{"channel_receipt_id":"receipt","channel_context":{"permission_request":{},"route":{"route_id":"new"}}}','');`); err != nil {
		t.Fatal(err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	if err := legacy.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if migrationVersionCount(t, db, 219) != 1 {
		t.Fatal("missing channel reply indexes migration")
	}
	// The latest inbox row owns the reply, but a continuation cannot
	// replace the binding recorded on the original receipt.
	var status, batch, turn, content, payload string
	if err := db.db.QueryRowContext(ctx, channelReplyInboxSQL, "task", "receipt").Scan(&status, &batch, &turn, &content, &payload); err != nil || content != "last" {
		t.Fatalf("latest inbox content = %q, err = %v", content, err)
	}
	if route, err := channelReceiptContextRouteTx(ctx, db.db, "task", "receipt"); err != nil || route != "old" {
		t.Fatalf("original route = %q, err = %v", route, err)
	}
	for receipt, want := range map[string]bool{"ended": true, "closed": true, "other": false} {
		var ended bool
		if err := db.db.QueryRowContext(ctx, channelReplyEndedSQL, "task", receipt).Scan(&ended); err != nil || ended != want {
			t.Fatalf("receipt %q ended = %v, err = %v", receipt, ended, err)
		}
	}

	const roundIndex = "idx_conversation_user_claims (task_id=? AND round_id=?)"
	const inboxIndex = "idx_agent_inbox_channel_receipt (task_id=? AND <expr>=?)"
	for _, q := range []struct {
		name, query, index string
		args               []any
	}{
		{"reply ended", channelReplyEndedSQL, "idx_conversation_channel_receipt (task_id=? AND <expr>=?)", []any{"task", "receipt"}},
		{"group state", channelGroupReplyStateSQL, roundIndex, []any{"task", "round", "endpoint", "chat", "chat", "receipt", "receipt"}},
		{"group match", channelGroupReplyMatchesRoundSQL, roundIndex, []any{"task", "round", "endpoint", "chat", "chat"}},
		{"delivery target", channelRoundTargetSQL, roundIndex, []any{"task", "round", "chat", "receipt"}},
		{"host receipt", feishuHostReceiptSQL, roundIndex, []any{"task", "round", "instance", "chat"}},
		{"bot dialogue", channelBotDialogueSQL, "idx_conversation_channel_dialogue (task_id=? AND <expr>=?)", []any{"task", "chat"}},
		{"reply inbox", channelReplyInboxSQL, inboxIndex, []any{"task", "receipt"}},
		{"original binding", channelReceiptContextRouteSQL, inboxIndex, []any{"task", "receipt"}},
	} {
		plan := strings.Join(explainQueryPlan(t, db, q.query, q.args...), "\n")
		t.Logf("%s: %s", q.name, plan)
		if strings.Contains(q.query, channelHostReceiptOpenSQL) && !strings.Contains(plan, "idx_conversation_channel_receipt (task_id=? AND <expr>=?)") {
			t.Errorf("%s: missing indexed receipt lookup", q.name)
		}
		if !strings.Contains(plan, q.index) || strings.Contains(plan, "idx_conversation_task") {
			t.Errorf("%s: expected a search using %s", q.name, q.index)
		}
	}
}
