package store

import (
	"strings"
	"testing"
)

// TestLargeTableQueryPlanGuard asserts EXPLAIN QUERY PLAN for high-frequency
// queries across AHA2's largest tables (conversation_items, agent_inbox,
// events, messages, channel_delivery_outbox, channel_inbox_dedup,
// sync_history_changes, sync_outbox, audit_events) so schema or query edits cannot silently
// regress them into full-table scans or wide per-task scans.
//
// Every guard directly reuses the production SQL constant or query builder so
// production query edits are guaranteed to be exercised by this gate.
func TestLargeTableQueryPlanGuard(t *testing.T) {
	t.Parallel()
	database := openCurrentSchemaTestStore(t, t.Context())

	convStreamSQL, convStreamArgs := conversationPageQuery("task_pet", "main", 1000, 0, 50, nil, false)
	convCategorySQL, convCategoryArgs := conversationPageQuery("task_pet", "main", 0, 0, 50, []string{"chat"}, true)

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
			query:     convStreamSQL,
			args:      convStreamArgs,
			wantAll:   []string{"SEARCH item USING INDEX idx_conversation_stream (task_id=? AND stream_agent_id=? AND sequence<?)"},
			forbidAny: []string{"SCAN ", "USE TEMP B-TREE FOR ORDER BY"},
		},
		{
			name:      "conversation.ConversationPageForAgent_category",
			query:     convCategorySQL,
			args:      convCategoryArgs,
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
			query:     feishuHostReceiptSQL,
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
			name:      "agent_inbox.requeueClaimedInboxForTurn",
			query:     requeueClaimedInboxForTurnSQL,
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
			name:      "channel_delivery_outbox.expireHookLeases",
			query:     expireHookLeasesSQL,
			args:      []any{"inst_1", "2026-01-01T00:00:00Z"},
			wantAll:   []string{"SEARCH d USING INDEX idx_channel_delivery_claim (instance_id=? AND state=?)"},
			forbidAny: []string{"SCAN "},
		},
		{
			name:      "channel_delivery_outbox.deadLetters",
			query:     channelDeadLettersPageSQL,
			args:      []any{"inst_1", "", "", int64(1000), "2026-12-31T23:59:59", "", "", 51},
			wantAll:   []string{"SEARCH channel_delivery_outbox USING INDEX idx_channel_delivery_claim (instance_id=? AND state=?)"},
			forbidAny: []string{"SCAN "},
		},
		{
			name:      "channel_delivery_outbox.recentTaskChannelDeliveries",
			query:     recentTaskChannelDeliveriesSQL,
			args:      []any{"task_1"},
			wantAll:   []string{"SEARCH source USING INDEX idx_channel_source_events_task (task_id=?)", "SEARCH delivery USING INDEX idx_channel_delivery_source_event (source_event_sequence=?)"},
			forbidAny: []string{"SCAN "},
		},

		// events
		{
			name:      "events.eventsAfter",
			query:     eventsAfterSQL,
			args:      []any{"task", "task_1", 0, 200},
			wantAll:   []string{"SEARCH events USING INDEX idx_events_aggregate (aggregate_type=? AND aggregate_id=? AND sequence>?)"},
			forbidAny: []string{"SCAN ", "USE TEMP B-TREE FOR ORDER BY"},
		},
		{
			name:      "events.maxEventSequence",
			query:     maxEventSequenceSQL,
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
			query:     listMessagesSQL,
			args:      []any{"task_1"},
			wantAll:   []string{"SEARCH messages USING INDEX idx_messages_task (task_id=?)"},
			forbidAny: []string{"SCAN "},
		},

		// audit_events, sync_history_changes & sync_outbox
		{
			name:      "audit_events.taskMemoryFinalize",
			query:     memoryFinalizeSQL,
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
		{
			name:      "sync_outbox.PendingSync",
			query:     pendingSyncSQL,
			args:      []any{"default", "2026-01-01T00:00:00Z", 100},
			wantAll:   []string{"SEARCH item USING INDEX idx_sync_outbox_pending (scope=? AND status=?)"},
			forbidAny: []string{"SCAN "},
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
