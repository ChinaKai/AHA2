package store

import (
	"strings"
	"testing"
)

// TestLargeTableQueryPlanGuard asserts EXPLAIN QUERY PLAN for high-frequency
// queries across AHA2's largest tables (conversation_items, agent_inbox,
// events, messages, channel_delivery_outbox, channel_inbox_dedup,
// sync_history_changes, audit_events) so schema or query edits cannot silently
// regress them into full-table scans or wide per-task scans.
func TestLargeTableQueryPlanGuard(t *testing.T) {
	t.Parallel()
	database := openCurrentSchemaTestStore(t, t.Context())

	type planGuard struct {
		name      string
		query     string
		args      []any
		wantAll   []string
		forbidAny []string
	}

	guards := []planGuard{
		// conversation_items
		{
			name:      "conversation.deleteBackendStreamItems",
			query:     deleteBackendStreamItemsSQL,
			args:      []any{"task_pet", "turn_1"},
			wantAll:   []string{"SEARCH conversation_items USING INDEX idx_conversation_turn (turn_id=?)"},
			forbidAny: []string{"SCAN ", "idx_conversation_task"},
		},
		{
			name:      "conversation.findFinalTurnResultItem",
			query:     findFinalTurnResultItemSQL,
			args:      []any{"task_pet", "turn_1"},
			wantAll:   []string{"SEARCH conversation_items USING INDEX idx_conversation_turn (turn_id=?)"},
			forbidAny: []string{"SCAN ", "idx_conversation_task", "USE TEMP B-TREE FOR ORDER BY"},
		},
		{
			name:      "conversation.deleteDuplicateTurnResultItems",
			query:     deleteDuplicateTurnResultItemsSQL,
			args:      []any{"task_pet", "turn_1", "keep_id"},
			wantAll:   []string{"SEARCH conversation_items USING INDEX idx_conversation_turn (turn_id=?)"},
			forbidAny: []string{"SCAN ", "idx_conversation_task"},
		},
		{
			name:      "conversation.ConversationPageForAgent_stream",
			query:     `SELECT sequence,id FROM conversation_items item WHERE item.task_id=? AND item.stream_agent_id=? AND item.sequence<? ORDER BY item.sequence DESC LIMIT ?`,
			args:      []any{"task_pet", "main", 1000, 51},
			wantAll:   []string{"SEARCH item USING INDEX idx_conversation_stream (task_id=? AND stream_agent_id=? AND sequence<?)"},
			forbidAny: []string{"SCAN ", "USE TEMP B-TREE FOR ORDER BY"},
		},
		{
			name:      "conversation.ConversationPageForAgent_category",
			query:     `SELECT sequence,id FROM conversation_items item WHERE item.task_id=? AND item.stream_agent_id IN (?,?) AND item.category IN (?) ORDER BY item.sequence DESC LIMIT ?`,
			args:      []any{"task_pet", "main", petInspectionStream, "chat", 51},
			wantAll:   []string{"SEARCH item USING INDEX idx_conversation_category (task_id=? AND category=?)"},
			forbidAny: []string{"SCAN ", "USE TEMP B-TREE FOR ORDER BY"},
		},
		{
			name:      "conversation.petTaskMessages",
			query:     petTaskMessagesQuery,
			args:      []any{"task_1"},
			wantAll:   []string{"SEARCH conversation_items USING INDEX idx_conversation_pet_delegate (task_id=?)"},
			forbidAny: []string{"SCAN ", "USE TEMP B-TREE FOR ORDER BY"},
		},
		{
			name:      "conversation.channelReplyPayload",
			query:     channelReplyPayloadSQL,
			args:      []any{"task_pet", "receipt_1"},
			wantAll:   []string{"idx_conversation_channel_receipt (task_id=? AND <expr>=?)"},
			forbidAny: []string{"SCAN ", "USE TEMP B-TREE FOR ORDER BY"},
		},
		{
			name:      "conversation.channelStatusReasonText",
			query:     channelStatusReasonTextSQL,
			args:      []any{"task_pet", "receipt_1"},
			wantAll:   []string{"idx_conversation_channel_receipt (task_id=? AND <expr>=?)"},
			forbidAny: []string{"SCAN ", "USE TEMP B-TREE FOR ORDER BY"},
		},
		{
			name:      "conversation.channelReceiptEndReason",
			query:     channelReceiptEndReasonSQL,
			args:      []any{"task_pet", "receipt_1"},
			wantAll:   []string{"idx_conversation_channel_receipt (task_id=? AND <expr>=?)"},
			forbidAny: []string{"SCAN ", "USE TEMP B-TREE FOR ORDER BY"},
		},
		{
			name:      "conversation.feishuHookHostReplyReceipt",
			query:     feishuHookHostReplyReceiptSQL,
			args:      []any{"task_1", "round_1", "inst_1", "conv_1"},
			wantAll:   []string{"SEARCH m USING INDEX idx_conversation_user_claims (task_id=? AND round_id=?)", "SEARCH r USING INDEX sqlite_autoindex_channel_inbox_dedup_1 (id=?)"},
			forbidAny: []string{"SCAN ", "idx_conversation_task"},
		},

		// agent_inbox
		{
			name:      "agent_inbox.pendingInboxAgents",
			query:     pendingInboxAgentsSQL,
			args:      []any{"task_pet"},
			wantAll:   []string{"SEARCH agent_inbox USING INDEX idx_agent_inbox_pending_task (task_id=?)"},
			forbidAny: []string{"SCAN ", "idx_agent_inbox_pending ("},
		},
		{
			name:      "agent_inbox.allPendingAgents",
			query:     allPendingAgentsSQL,
			wantAll:   []string{"SCAN agent_inbox USING INDEX idx_agent_inbox_pending_task"},
			forbidAny: []string{"idx_agent_inbox_pending\n", "USING COVERING INDEX idx_agent_inbox_pending"},
		},
		{
			name:      "agent_inbox.pendingTaskInboxCount",
			query:     pendingTaskInboxSQL,
			args:      []any{"task_pet"},
			wantAll:   []string{"SEARCH agent_inbox USING COVERING INDEX idx_agent_inbox_pending_task (task_id=?)"},
			forbidAny: []string{"SCAN "},
		},
		{
			name:      "agent_inbox.markLiveInboxProcessed",
			query:     markLiveInboxProcessedSQL,
			args:      []any{"2026-01-01T00:00:00Z", "turn_1"},
			wantAll:   []string{"SEARCH agent_inbox USING INDEX idx_agent_inbox_injected (delivered_turn_id=? AND status=?)"},
			forbidAny: []string{"SCAN "},
		},
		{
			name: "agent_inbox.requeueClaimedInboxForTurn",
			query: `UPDATE agent_inbox ` + requeueLiveInboxFields + `
				WHERE delivered_turn_id=? AND delivered_turn_id<>'' AND (
					status='claimed_in_turn' OR (status='delivered_in_turn' AND source_kind IN (` + liveInboxResultSources + `))
				) RETURNING status`,
			args:      []any{"turn_1"},
			wantAll:   []string{"SEARCH agent_inbox USING INDEX idx_agent_inbox_injected (delivered_turn_id=?)"},
			forbidAny: []string{"SCAN "},
		},
		{
			name:      "agent_inbox.liveInboxPreview",
			query:     liveInboxPreviewSQL,
			args:      []any{"task_pet", "main"},
			wantAll:   []string{"SEARCH agent_inbox USING COVERING INDEX idx_agent_inbox_pending (task_id=? AND target_agent_id=? AND status=?)"},
			forbidAny: []string{"SCAN "},
		},
		{
			name:      "agent_inbox.channelStatusInbox",
			query:     channelStatusInboxQuery,
			args:      []any{"task_pet", "main", "batch_1", "turn_1"},
			wantAll:   []string{"SEARCH agent_inbox USING INDEX idx_agent_inbox_task_batch_source (task_id=? AND batch_id=?)", "SEARCH agent_inbox USING INDEX idx_agent_inbox_live_delivery (delivered_turn_id=?)"},
			forbidAny: []string{"SCAN "},
		},
		{
			name:      "agent_inbox.retireSupersededCollaborationInbox",
			query:     retireSupersededCollaborationInboxSQL,
			args:      []any{"2026-01-01T00:00:00Z", "batch_1", "batch_1"},
			wantAll:   []string{"SEARCH inbox USING INDEX idx_agent_inbox_pending (task_id=? AND target_agent_id=? AND status=?)"},
			forbidAny: []string{"SCAN inbox", "SCAN agent_inbox"},
		},
		{
			name:      "agent_inbox.runnablePendingInbox",
			query:     `SELECT ` + runnablePendingInboxSQL,
			args:      []any{"task_1", "task_1", "task_1"},
			wantAll:   []string{"SEARCH inbox USING INDEX idx_agent_inbox_pending_task (task_id=?)", "SEARCH inbox USING INDEX idx_agent_inbox_pending (task_id=? AND target_agent_id=? AND status=?)", "SEARCH inbox USING INDEX idx_agent_inbox_injected (delivered_turn_id=?)"},
			forbidAny: []string{"SCAN inbox", "SCAN agent_inbox"},
		},
		{
			name:      "agent_inbox.feishuTopicWakeReceipt",
			query:     feishuTopicWakeReceiptQuery,
			args:      []any{"turn_1", "task_1", "main", "", "", "oc_1", "omt_1"},
			wantAll:   []string{"SEARCH agent_inbox USING INDEX idx_agent_inbox_task_batch_source (task_id=? AND batch_id=?)", "SEARCH agent_inbox USING INDEX idx_agent_inbox_live_delivery (delivered_turn_id=?)"},
			forbidAny: []string{"SCAN "},
		},

		// channel_inbox_dedup
		{
			name:      "channel_inbox_dedup.claimReclaim",
			query:     claimChannelInboxReclaimSQL,
			args:      []any{"2026-01-01T00:00:00Z"},
			wantAll:   []string{"SEARCH channel_inbox_dedup USING COVERING INDEX idx_channel_inbox_claim (instance_id=? AND state=? AND lease_until>? AND lease_until<?)"},
			forbidAny: []string{"SCAN channel_inbox_dedup"},
		},
		{
			name:      "channel_inbox_dedup.claimSelect",
			query:     claimChannelInboxSelectSQL,
			args:      []any{20},
			wantAll:   []string{"SEARCH channel_inbox_dedup USING INDEX idx_channel_inbox_claim (instance_id=? AND state=?)"},
			forbidAny: []string{"SCAN channel_inbox_dedup"},
		},
		{
			name:      "channel_inbox_dedup.restoreFeishuTopicOnMention",
			query:     restoreFeishuTopicOnMentionSQL,
			args:      []any{"2026-01-01T00:00:00Z", "ou_1", "inst_1", "oc_1", "omt_1", "om_1", "inst_1", "rec_1", "oc_1", "om_1"},
			wantAll:   []string{"SEARCH channel_inbox_dedup USING INDEX idx_feishu_group_message (instance_id=? AND <expr>=? AND <expr>=?)"},
			forbidAny: []string{"SCAN ", "idx_channel_inbox_claim"},
		},

		// channel_delivery_outbox
		{
			name:      "channel_delivery_outbox.skipConversationMenuCards",
			query:     skipConversationMenuCardsSQL,
			args:      []any{"2026-01-01T00:00:00Z", "inst_1", "conv_1"},
			wantAll:   []string{"SEARCH channel_delivery_outbox USING INDEX idx_channel_delivery_claim (instance_id=? AND state=?)"},
			forbidAny: []string{"SCAN ", "sqlite_autoindex_channel_delivery_outbox_3"},
		},
		{
			name: "channel_delivery_outbox.expireHookLeases",
			query: `SELECT d.id,d.lease_id,c.external_chat_id,a.hook_revision,a.transport
				FROM channel_delivery_outbox d
				JOIN channel_conversations c ON c.id=d.conversation_id
				JOIN channel_delivery_attempts a ON a.delivery_id=d.id AND a.lease_id=d.lease_id
				WHERE d.instance_id=? AND d.state='leased' AND d.lease_until<=?
				AND a.transport IN ('feishu_webhook','feishu_webhook_upload')`,
			args:      []any{"inst_1", "2026-01-01T00:00:00Z"},
			wantAll:   []string{"SEARCH d USING INDEX idx_channel_delivery_claim (instance_id=? AND state=?)"},
			forbidAny: []string{"SCAN "},
		},
		{
			name:      "channel_delivery_outbox.deadLetters",
			query:     `SELECT ` + deadLetterColumns + ` FROM channel_delivery_outbox WHERE instance_id=? AND state='dead_letter' AND (?='' OR conversation_id=?) ORDER BY rtrim(updated_at,'Z'),id LIMIT 51`,
			args:      []any{"inst_1", "", ""},
			wantAll:   []string{"SEARCH channel_delivery_outbox USING INDEX idx_channel_delivery_claim (instance_id=? AND state=?)"},
			forbidAny: []string{"SCAN "},
		},
		{
			name: "channel_delivery_outbox.recentTaskChannelDeliveries",
			query: `SELECT delivery.created_at, delivery.delivered_at
				FROM channel_source_events source
				JOIN channel_delivery_outbox delivery ON delivery.source_event_sequence=source.sequence
				JOIN channel_instances instance ON instance.id=delivery.instance_id
				JOIN channel_conversations conversation ON conversation.id=delivery.conversation_id
				WHERE source.task_id=? AND source.event_type IN ('agent_reply','agent_outreach')
				ORDER BY delivery.created_at DESC, source.sequence DESC, delivery.stream_sequence DESC LIMIT 10`,
			args:      []any{"task_1"},
			wantAll:   []string{"SEARCH source USING INDEX idx_channel_source_events_task (task_id=?)", "SEARCH delivery USING INDEX idx_channel_delivery_source_event (source_event_sequence=?)"},
			forbidAny: []string{"SCAN "},
		},

		// events
		{
			name:      "events.eventsAfter",
			query:     `SELECT sequence,id,aggregate_type,aggregate_id,type,data_json,occurred_at FROM events WHERE aggregate_type=? AND aggregate_id=? AND sequence>? ORDER BY sequence LIMIT ?`,
			args:      []any{"task", "task_1", 0, 200},
			wantAll:   []string{"SEARCH events USING INDEX idx_events_aggregate (aggregate_type=? AND aggregate_id=? AND sequence>?)"},
			forbidAny: []string{"SCAN ", "USE TEMP B-TREE FOR ORDER BY"},
		},
		{
			name:      "events.maxEventSequence",
			query:     `SELECT COALESCE(MAX(sequence),0) FROM events WHERE aggregate_type='task' AND aggregate_id=?`,
			args:      []any{"task_1"},
			wantAll:   []string{"SEARCH events USING COVERING INDEX idx_events_aggregate (aggregate_type=? AND aggregate_id=?)"},
			forbidAny: []string{"SCAN "},
		},
		{
			name:      "events.petSilentInspectionCount",
			query:     petSilentInspectionCountQuery,
			args:      []any{"task_pet", "2026-01-01T00:00:00Z", "2026-01-02T00:00:00Z"},
			wantAll:   []string{"SEARCH events USING COVERING INDEX idx_pet_silent_inspection_task_at"},
			forbidAny: []string{"SCAN "},
		},

		// messages
		{
			name:      "messages.finalReplyFind",
			query:     finalReplyFindMessageSQL,
			args:      []any{"task_pet", "turn_1"},
			wantAll:   []string{"SEARCH messages USING COVERING INDEX idx_messages_assistant_turn (task_id=? AND turn_id=?)"},
			forbidAny: []string{"SCAN ", "USE TEMP B-TREE FOR ORDER BY"},
		},
		{
			name:      "messages.finalReplyDelete",
			query:     finalReplyDeleteMessagesSQL,
			args:      []any{"task_pet", "turn_1", "keep_id"},
			wantAll:   []string{"SEARCH messages USING COVERING INDEX idx_messages_assistant_turn (task_id=? AND turn_id=?)"},
			forbidAny: []string{"SCAN "},
		},
		{
			name:      "messages.listMessages",
			query:     `SELECT id,task_id,turn_id,role,sender,content,source,client_request_id,created_at FROM messages WHERE task_id=? ORDER BY created_at,id`,
			args:      []any{"task_1"},
			wantAll:   []string{"SEARCH messages USING INDEX idx_messages_task (task_id=?)"},
			forbidAny: []string{"SCAN "},
		},

		// audit_events & sync_history_changes
		{
			name:      "audit_events.taskMemoryFinalize",
			query:     `SELECT data_json,occurred_at FROM audit_events WHERE resource_type='task' AND action='pet.worktree.finalize' AND resource_id=? ORDER BY sequence DESC LIMIT 1`,
			args:      []any{"task_1"},
			wantAll:   []string{"SEARCH audit_events USING INDEX idx_memory_finalize (resource_id=?)"},
			forbidAny: []string{"SCAN ", "USE TEMP B-TREE FOR ORDER BY"},
		},
		{
			name:      "sync_history_changes.pageBySequence",
			query:     syncHistoryChangesQuery,
			args:      []any{100},
			wantAll:   []string{"SCAN c", "SEARCH t USING INDEX sqlite_autoindex_tasks_1 (id=?) LEFT-JOIN", "SEARCH w USING INDEX sqlite_autoindex_workspaces_1 (id=?) LEFT-JOIN"},
			forbidAny: []string{"USE TEMP B-TREE FOR ORDER BY"},
		},
	}

	for _, guard := range guards {
		t.Run(guard.name, func(t *testing.T) {
			plan := strings.Join(explainQueryPlan(t, database, guard.query, guard.args...), "\n")
			for _, want := range guard.wantAll {
				if !strings.Contains(plan, want) {
					t.Errorf("%s missing expected plan fragment %q:\n%s", guard.name, want, plan)
				}
			}
			for _, forbid := range guard.forbidAny {
				if strings.Contains(plan, forbid) {
					t.Errorf("%s hit forbidden plan fragment %q:\n%s", guard.name, forbid, plan)
				}
			}
		})
	}
}
