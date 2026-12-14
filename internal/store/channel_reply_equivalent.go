package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// ChannelReplyOrigin is the endpoint a channel reply came in through.
type ChannelReplyOrigin string

const (
	// ChannelReplyFromHTTP is POST /api/v1/agent/channel/replies. Its
	// request_id is the caller's own token, any token, "mcp-…" included.
	ChannelReplyFromHTTP ChannelReplyOrigin = "http"
	// ChannelReplyFromMCP is the channel_reply tool. AHA makes its request ID
	// from the reply itself.
	ChannelReplyFromMCP ChannelReplyOrigin = "mcp"
)

// channelMCPKeySpace starts the request part of an MCP reply's source key.
// An HTTP request_id has never been allowed a "/" (since the reply endpoint
// was added in 4b5185e6), so no HTTP reply, old or new, has a key in it.
const channelMCPKeySpace = "mcp/"

// legacyChannelMCPRequestPrefix starts the request ID the channel MCP made
// up to 32e73fac (v0.5.672), stored in the key as is: "mcp-" and 24 hex
// digits of sha256(Turn, receipt, raw message). An HTTP caller may use the
// same prefix, so the prefix alone says nothing about where a row came from.
const legacyChannelMCPRequestPrefix = "mcp-"

func (origin ChannelReplyOrigin) requestKey(requestID string) (string, error) {
	switch origin {
	case ChannelReplyFromHTTP:
		return requestID, nil
	case ChannelReplyFromMCP:
		return channelMCPKeySpace + requestID, nil
	}
	return "", fmt.Errorf("unknown channel reply origin %q", origin)
}

// sourcePayload is the reply's source event payload with its origin, so a row
// written from now on says where it came from. The outbox parts the plugin
// sends are built from payload and do not carry it.
func (origin ChannelReplyOrigin) sourcePayload(payload map[string]any) map[string]any {
	out := make(map[string]any, len(payload)+1)
	for key, value := range payload {
		out[key] = value
	}
	out["reply_origin"] = string(origin)
	return out
}

// equivalentChannelMCPReplyTx finds an earlier channel_reply tool answer to
// the same message that is the same answer: the same text, the same
// attachments and the same people @'d. The current MCP request ID depends on
// the reply alone, so the same answer given again (after a restart, in a
// later Turn) normally finds its row by key. This also finds:
//   - the same answer with the sender named again in its @s, which sends the
//     same thing;
//   - an answer queued by a version up to 32e73fac (v0.5.672), whose request
//     ID hashed the Turn and so cannot be made again.
//
// The stored reply is compared, not the old ID, so a reply with another file
// or other @s is not taken for it, and the old row (its key, state and
// replays) is left as it is.
//
// Only answers the channel_reply tool queued are candidates. A current one is
// in the MCP key space. An old one has no reply_origin and the old ID shape,
// and its ID must be the old hash of its own Turn, receipt and text: an HTTP
// reply whose request_id merely starts with "mcp-" is never one of them.
//
// received is the reply text as the channel_reply tool received it, before
// trimming; the reply is the trimmed text.
func equivalentChannelMCPReplyTx(ctx context.Context, tx *sql.Tx, taskID, receiptID, received string, mentions any, attachmentIDs []string) (domain.ChannelDelivery, bool, error) {
	message := strings.TrimSpace(received)
	// "mcp-" < "mcp." < "mcp/" < "mcp0": one source_key range holds both
	// the old IDs and the MCP key space ("+task_id" keeps the planner on the
	// source_key index; the task is in the key).
	base := "agent-channel-reply:" + taskID + ":" + receiptID + ":"
	rows, err := tx.QueryContext(ctx, `
		SELECT source_key,turn_id,semantic_payload_json FROM channel_source_events
		WHERE source_key>=? AND source_key<? AND +task_id=? AND event_type='agent_reply'
		ORDER BY sequence DESC`, base+legacyChannelMCPRequestPrefix, base+"mcp0", taskID)
	if err != nil {
		return domain.ChannelDelivery{}, false, err
	}
	wantAttachments := normalizedIDs(attachmentIDs)
	wantMentions := normalizedIDs(stringList(mentions))
	var match string
	for rows.Next() {
		var sourceKey, turnID, raw string
		if err := rows.Scan(&sourceKey, &turnID, &raw); err != nil {
			rows.Close()
			return domain.ChannelDelivery{}, false, err
		}
		var payload struct {
			Origin      *string             `json:"reply_origin"`
			Text        string              `json:"text"`
			Mentions    []string            `json:"mention_identity_link_ids"`
			Attachments []domain.Attachment `json:"attachments"`
		}
		if json.Unmarshal([]byte(raw), &payload) != nil || strings.TrimSpace(payload.Text) != message {
			continue
		}
		request := strings.TrimPrefix(sourceKey, base)
		switch {
		case strings.HasPrefix(request, channelMCPKeySpace):
		case payload.Origin == nil && legacyChannelMCPRequestID(request, turnID, receiptID, received, payload.Text):
		default:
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

// legacyChannelMCPRequestID reports whether requestID is the one the channel
// MCP made up to 32e73fac (v0.5.672) for a reply in turnID to receiptID:
// "mcp-" and the first 12 bytes of sha256(turnID, receiptID, raw message),
// hex. The old version hashed the text exactly as the tool received it and
// stored it trimmed. The same answer given again carries that whole text, so
// received (this answer as the tool received it) is checked first, whatever
// whitespace is around it. An answer given again with other whitespace than
// the old one is still found when the old text was the stored text with the
// whitespace a model most often leaves around it. A match is the old
// algorithm's own output, not a guess.
func legacyChannelMCPRequestID(requestID, turnID, receiptID, received, stored string) bool {
	digest, ok := strings.CutPrefix(requestID, legacyChannelMCPRequestPrefix)
	if !ok || len(digest) != 24 || strings.Trim(digest, "0123456789abcdef") != "" || turnID == "" {
		return false
	}
	hashed := func(text string) bool {
		sum := sha256.Sum256([]byte(turnID + "\x00" + receiptID + "\x00" + text))
		return hex.EncodeToString(sum[:12]) == digest
	}
	if hashed(received) {
		return true
	}
	for _, before := range []string{"", "\n", " "} {
		for _, after := range []string{"", "\n", " ", "\n\n", "\r\n"} {
			if hashed(before + stored + after) {
				return true
			}
		}
	}
	return false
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
