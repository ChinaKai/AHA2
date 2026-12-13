package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"strings"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// channelMCPRequestPrefix starts every request ID the channel MCP makes for
// channel_reply. An HTTP caller's request_id is its own token.
const channelMCPRequestPrefix = "mcp-"

// equivalentChannelMCPReplyTx finds an earlier channel_reply for the same
// message that is the same answer: the same text, the same attachments and
// the same people @'d. It covers replies whose request ID the current
// algorithm cannot reproduce: up to 32e73fac (v0.5.672) the ID hashed the
// Turn, the receipt and the raw text and nothing else, so after an upgrade
// and a restart the same answer given again would get a new ID and a second
// row. The stored reply is compared, not the old ID, so a reply with another
// file or other @s is not mistaken for it, and the row's own history (its
// key, its state, its replays) is left as it is.
//
// Only replies the channel MCP made are compared. A different text for the
// same message, the same text for another message, or anything sent through
// the HTTP API with its own request_id is a new reply.
func equivalentChannelMCPReplyTx(ctx context.Context, tx *sql.Tx, taskID, receiptID, message string, mentions any, attachmentIDs []string) (domain.ChannelDelivery, bool, error) {
	// Every key from "...:mcp-" up to (not including) "...:mcp." starts with
	// the prefix; the range lets the source_key index find them (the task
	// is in the key, and "+task_id" keeps the planner off the task index).
	prefix := "agent-channel-reply:" + taskID + ":" + receiptID + ":" + channelMCPRequestPrefix
	upper := strings.TrimSuffix(prefix, "-") + "."
	rows, err := tx.QueryContext(ctx, `
		SELECT sequence,source_key,semantic_payload_json FROM channel_source_events
		WHERE source_key>=? AND source_key<? AND +task_id=? AND event_type='agent_reply'
		ORDER BY sequence DESC`, prefix, upper, taskID)
	if err != nil {
		return domain.ChannelDelivery{}, false, err
	}
	wantAttachments := normalizedIDs(attachmentIDs)
	wantMentions := normalizedIDs(stringList(mentions))
	var match string
	for rows.Next() {
		var sequence int64
		var sourceKey, raw string
		if err := rows.Scan(&sequence, &sourceKey, &raw); err != nil {
			rows.Close()
			return domain.ChannelDelivery{}, false, err
		}
		var payload struct {
			Text        string              `json:"text"`
			Mentions    []string            `json:"mention_identity_link_ids"`
			Attachments []domain.Attachment `json:"attachments"`
		}
		if json.Unmarshal([]byte(raw), &payload) != nil || strings.TrimSpace(payload.Text) != message {
			continue
		}
		stored := make([]string, 0, len(payload.Attachments))
		for _, attachment := range payload.Attachments {
			stored = append(stored, attachment.ID)
		}
		if slices.Equal(normalizedIDs(stored), wantAttachments) && slices.Equal(normalizedIDs(payload.Mentions), wantMentions) {
			match = "channel-reply:" + sourceKey
			break
		}
	}
	if err := rows.Close(); err != nil {
		return domain.ChannelDelivery{}, false, err
	}
	if match == "" {
		return domain.ChannelDelivery{}, false, nil
	}
	item, err := scanChannelDelivery(tx.QueryRowContext(ctx, `SELECT `+channelDeliveryColumns+` FROM channel_delivery_outbox WHERE idempotency_key=?`, match))
	if err == sql.ErrNoRows {
		// The reply exists but its row is gone (an old outbox cleanup): it was
		// still given, and nothing is queued again.
		return domain.ChannelDelivery{}, true, nil
	}
	return item, err == nil, err
}

func normalizedIDs(values []string) []string {
	out := make([]string, 0, len(values))
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			out = append(out, value)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func stringList(value any) []string {
	switch typed := value.(type) {
	case []string:
		return typed
	case []any:
		out := make([]string, 0, len(typed))
		for _, item := range typed {
			if text, ok := item.(string); ok {
				out = append(out, text)
			}
		}
		return out
	}
	return nil
}

// ChannelReplyParts is the current state of each part of one reply (its text
// and each attachment), following an Owner resend to its newest copy.
func (s *Store) ChannelReplyParts(ctx context.Context, conversationID string, sourceEventSequence int64) ([]domain.ChannelDelivery, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+channelDeliveryColumns+` FROM channel_delivery_outbox d
		WHERE conversation_id=? AND source_event_sequence=?
		  AND replay_generation=(SELECT MAX(replay_generation) FROM channel_delivery_outbox r
		      WHERE r.conversation_id=d.conversation_id AND r.stream_sequence=d.stream_sequence)
		ORDER BY stream_sequence`, conversationID, sourceEventSequence)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var parts []domain.ChannelDelivery
	for rows.Next() {
		item, err := scanChannelDelivery(rows)
		if err != nil {
			return nil, err
		}
		parts = append(parts, item)
	}
	return parts, rows.Err()
}
