package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/ChinaKai/AHA2/internal/domain"
)

type liveInboxTurn struct {
	id, roundID, batchID, status, backendFinishedAt string
}

func readLiveInboxTurn(ctx context.Context, tx *sql.Tx, taskID, agentID, turnID string) (liveInboxTurn, error) {
	var turn liveInboxTurn
	const fields = `SELECT id,round_id,inbox_batch_id,status,backend_finished_at`
	query := fields + latestActiveAgentTurn
	args := []any{taskID, agentID}
	if turnID != "" {
		query = fields + ` FROM turns WHERE task_id=? AND agent_id=? AND id=?`
		args = append(args, turnID)
	}
	err := tx.QueryRowContext(ctx, query, args...).Scan(&turn.id, &turn.roundID, &turn.batchID, &turn.status, &turn.backendFinishedAt)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return turn, err
}

func (turn liveInboxTurn) state() string {
	if turn.id == "" {
		return "idle"
	}
	if turn.backendFinishedAt != "" {
		return "finalizing"
	}
	return turn.status
}

func (turn liveInboxTurn) deferReason() string {
	switch turn.state() {
	case "starting", "running":
		return ""
	case "queued", "preparing", "waiting":
		return "turn_not_ready"
	case "finalizing":
		return "turn_finalizing"
	default:
		return "no_active_turn"
	}
}

type liveChannelTopic struct {
	routeID, conversationID, threadID string
}

type liveInboxEligibility struct {
	turn         liveInboxTurn
	anchor       liveChannelTopic
	anchorLoaded bool
	source       string
	sourceLoaded bool
}

// liveChannelSource is the group conversation and topic of input from a
// hosted (managed) group and "" otherwise. A hosted group's Turn mirrors its
// answer into one topic, so it takes group input from one source only: the
// first group item it received fixes it. Input that reached a normal Task
// through its bindings (task_route: private chat or any bound group and topic),
// Web and other input join any Turn: every routed message keeps its own receipt
// and reply target, so several groups, topics and the Owner can share one
// Turn. It matches the scheduler's batch split for hosted groups, so a live
// group message never joins a Turn the scheduler would not have batched it with.
func liveChannelSource(payload map[string]any) string {
	channelContext, _ := payload["channel_context"].(map[string]any)
	if len(channelContext) == 0 || stringValue(channelContext["endpoint"]) != domain.ChannelEndpointGroupDigitalHuman ||
		liveChannelRouted(channelContext) {
		return ""
	}
	return "channel\x00" + stringValue(channelContext["conversation_id"]) + "\x00" + stringValue(channelContext["thread_id"])
}

// liveChannelRouted reports channel input delivered through a Task binding.
func liveChannelRouted(channelContext map[string]any) bool {
	route, _ := channelContext["route"].(map[string]any)
	return stringValue(route["mode"]) == "task_route"
}

var liveChannelSourceQuery = `
	SELECT payload_json FROM agent_inbox
	WHERE sequence IN (` + turnInboxScope + `)
	  AND json_extract(payload_json,'$.channel_context.endpoint')=?5
	ORDER BY sequence LIMIT 1`

func (eligibility *liveInboxEligibility) loadSource(ctx context.Context, tx *sql.Tx, taskID, agentID string) error {
	if eligibility.sourceLoaded {
		return nil
	}
	var payloadJSON string
	err := tx.QueryRowContext(ctx, liveChannelSourceQuery, taskID, agentID, eligibility.turn.batchID, eligibility.turn.id,
		domain.ChannelEndpointGroupDigitalHuman).Scan(&payloadJSON)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	eligibility.source = liveChannelSource(decodeJSON(payloadJSON, map[string]any{}))
	eligibility.sourceLoaded = true
	return nil
}

const liveInboxCandidatePageSize = 50
const liveInboxResultSources = `'agent_result','agent_error'`

var liveChannelAnchorQuery = `
	SELECT COALESCE(receipt.route_id,''),receipt.conversation_id,receipt.thread_id
	FROM agent_inbox origin JOIN channel_group_receipts receipt
	  ON receipt.receipt_id=json_extract(origin.payload_json,'$.channel_receipt_id')
	WHERE origin.sequence IN (` + turnInboxScope + `)
	  AND origin.source_kind='channel_group_message' AND receipt.target_task_id=?1
	  AND origin.round_id=?5 AND origin.status IN ('claimed','claimed_in_turn','delivered_in_turn','processed')
	ORDER BY (origin.delivered_turn_id=?4) ASC, origin.sequence LIMIT 1`

func (eligibility *liveInboxEligibility) loadAnchor(ctx context.Context, tx *sql.Tx, taskID, agentID string) error {
	if eligibility.anchorLoaded {
		return nil
	}
	turn := eligibility.turn
	err := tx.QueryRowContext(ctx, liveChannelAnchorQuery, taskID, agentID, turn.batchID, turn.id, turn.roundID).Scan(&eligibility.anchor.routeID, &eligibility.anchor.conversationID, &eligibility.anchor.threadID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	eligibility.anchorLoaded = true
	return nil
}

func liveWakeKind(item domain.AgentInboxItem) string {
	kind := stringValue(item.Payload["wake_kind"])
	if item.SourceKind == domain.PetWakeSourceKind && domain.ValidPetWakeKind(kind) {
		return kind
	}
	return ""
}

func (eligibility *liveInboxEligibility) deferReason(ctx context.Context, tx *sql.Tx, item domain.AgentInboxItem) (string, error) {
	if reason := eligibility.turn.deferReason(); reason != "" {
		return reason, nil
	}
	if item.RoundID != eligibility.turn.roundID {
		return "round_mismatch", nil
	}
	switch item.SourceKind {
	case "owner_message":
		if err := checkHostWakeItem(ctx, tx, item); err != nil {
			if errors.Is(err, ErrChannelGroupNotAllowed) {
				return err.Error(), nil
			}
			return "", err
		}
		// Hosted groups without topic batching submit owner_message with group
		// provenance. A Turn without group input takes the first one; after
		// that only the same group and topic join. Web, private-chat and
		// routed group input (permission continuations, bound groups without
		// topic batching) keep steering any Turn.
		source := liveChannelSource(item.Payload)
		if source == "" {
			return "", nil
		}
		// One source rule for both group entry points, so a group message
		// and a group owner_message from another group never share a Turn.
		if reason, err := eligibility.sourceMismatch(ctx, tx, item, source); reason != "" || err != nil {
			return reason, err
		}
		if err := eligibility.loadAnchor(ctx, tx, item.TaskID, item.TargetAgentID); err != nil {
			return "", err
		}
		if anchor := eligibility.anchor; anchor.conversationID != "" &&
			source != "channel\x00"+anchor.conversationID+"\x00"+anchor.threadID {
			return "channel_source_mismatch", nil
		}
		eligibility.source = source
		return "", nil
	case "peer_task_message":
		return "", nil
	case domain.MainSteeringSourceKind:
		if item.TargetAgentID == "main" {
			break
		}
		if stringValue(item.Payload["target_turn_id"]) != eligibility.turn.id {
			return "turn_mismatch", nil
		}
		return "", nil
	case "agent_result", "agent_error":
		if item.TargetAgentID != "main" {
			break
		}
		if item.Status == inboxPendingCollaboration && stringValue(item.Payload["parent_turn_id"]) != eligibility.turn.id {
			return "turn_mismatch", nil
		}
		return "", nil
	case "pet_delegate_message":
		if item.Payload["pet_review_head"] == nil {
			return "", nil
		}
	case domain.PetWakeSourceKind:
		if item.TaskID != domain.PetTaskID || item.TargetAgentID != "main" {
			break
		}
		switch liveWakeKind(item) {
		case domain.PetWakeTaskStatus, domain.PetWakeApprovalResult:
			return "", nil
		case domain.PetWakeAutonomous:
			return "autonomous_wake", nil
		}
	case "channel_group_message":
		return eligibility.channelDeferReason(ctx, tx, item)
	}
	return "source_not_live", nil
}

func (eligibility *liveInboxEligibility) channelDeferReason(ctx context.Context, tx *sql.Tx, item domain.AgentInboxItem) (string, error) {
	receiptID := stringValue(item.Payload["channel_receipt_id"])
	var incoming liveChannelTopic
	err := tx.QueryRowContext(ctx, `
		SELECT COALESCE(route_id,''),conversation_id,thread_id FROM channel_group_receipts
		WHERE receipt_id=? AND target_task_id=?`, receiptID, item.TaskID,
	).Scan(&incoming.routeID, &incoming.conversationID, &incoming.threadID)
	if errors.Is(err, sql.ErrNoRows) {
		return "channel_receipt_mismatch", nil
	}
	if err != nil {
		return "", err
	}
	// A routed message carries its own receipt, route and topic, so any bound
	// group and topic may join the Turn. A hosted group stays on the topic the
	// Turn started with.
	channelContext, _ := item.Payload["channel_context"].(map[string]any)
	routed := incoming.routeID != "" && liveChannelRouted(channelContext)
	source := "channel\x00" + incoming.conversationID + "\x00" + incoming.threadID
	if !routed {
		if err := eligibility.loadAnchor(ctx, tx, item.TaskID, item.TargetAgentID); err != nil {
			return "", err
		}
		if anchor := eligibility.anchor; anchor.conversationID != "" && anchor != incoming {
			return "channel_topic_mismatch", nil
		}
		// Hosted-group owner_messages (groups without topic batching) count as
		// this Turn's source too.
		if reason, err := eligibility.sourceMismatch(ctx, tx, item, source); reason != "" || err != nil {
			return reason, err
		}
	}
	decision, _, err := channelTopicDecisionTx(ctx, tx, eligibility.turn.id, incoming.conversationID, incoming.threadID)
	if err != nil {
		return "", err
	}
	if decision == "end" {
		return "channel_topic_ended", nil
	}
	err = checkGroupInboxRoute(ctx, tx, receiptID, item.TaskID)
	if errors.Is(err, ErrChannelGroupUnbound) || errors.Is(err, ErrChannelGroupNotAllowed) {
		return err.Error(), nil
	}
	if err == nil && !routed {
		eligibility.anchor = incoming
		eligibility.source = source
	}
	return "", err
}

// sourceMismatch reports a group source other than the one this Turn already
// took, from earlier claims or earlier in this claim.
func (eligibility *liveInboxEligibility) sourceMismatch(ctx context.Context, tx *sql.Tx, item domain.AgentInboxItem, source string) (string, error) {
	if err := eligibility.loadSource(ctx, tx, item.TaskID, item.TargetAgentID); err != nil {
		return "", err
	}
	if eligibility.source != "" && eligibility.source != source {
		return "channel_source_mismatch", nil
	}
	return "", nil
}

func (s *Store) claimLiveInbox(ctx context.Context, taskID, agentID, roundID, turnID string, after int64, limit int, wait bool) ([]domain.AgentInboxItem, error) {
	if turnID == "" {
		return nil, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	turn, err := readLiveInboxTurn(ctx, tx, taskID, agentID, turnID)
	if err != nil || turn.deferReason() != "" || turn.roundID != roundID {
		return nil, err
	}
	eligibility := liveInboxEligibility{turn: turn}
	now := time.Now().UTC()
	if wait && agentID == "main" && after > 0 {
		// Only a cursor sent back by Main proves it received the response.
		if _, err := tx.ExecContext(ctx, `
			UPDATE agent_inbox SET status='processed',processed_at=?
			WHERE delivered_turn_id=? AND delivered_turn_id<>'' AND status='delivered_in_turn'
			  AND sequence<=? AND source_kind IN (`+liveInboxResultSources+`)`,
			timeString(now), turnID, after); err != nil {
			return nil, err
		}
	}
	var items []domain.AgentInboxItem
	for len(items) < limit {
		candidates, err := liveInboxCandidates(ctx, tx, taskID, agentID, turn, after, wait)
		if err != nil {
			return nil, err
		}
		if len(candidates) == 0 {
			break
		}
		for _, item := range candidates {
			after = item.Sequence
			// A pet Main whose backend cannot stream input (Agy) sees live
			// input only through inbox_wait, so a status note eligible for
			// injection is eligible here too. Approval results and other
			// wakes keep the streaming claim or the next Turn.
			if wait && item.SourceKind == domain.PetWakeSourceKind && liveWakeKind(item) != domain.PetWakeTaskStatus {
				continue
			}
			reason, err := eligibility.deferReason(ctx, tx, item)
			if err != nil {
				return nil, err
			}
			if reason == ErrChannelGroupUnbound.Error() || reason == ErrChannelGroupNotAllowed.Error() {
				if err := suppressChannelInboxItem(ctx, tx, item, reason, now); err != nil {
					return nil, err
				}
			}
			if reason != "" {
				continue
			}
			items = append(items, item)
			if len(items) == limit {
				break
			}
		}
		if len(candidates) < liveInboxCandidatePageSize {
			break
		}
	}
	status, deliveredAt := "claimed_in_turn", ""
	if wait {
		status, deliveredAt = "delivered_in_turn", timeString(now)
	}
	batches := map[string]bool{}
	newDelivery := false
	for _, item := range items {
		if item.Status == "delivered_in_turn" {
			continue
		}
		result, err := tx.ExecContext(ctx, `UPDATE agent_inbox SET status=?,claimed_at=?,delivered_turn_id=?,delivered_at=?
			WHERE id=? AND status=?`, status, timeString(now), turnID, deliveredAt, item.ID, item.Status)
		if err != nil {
			return nil, err
		}
		if affected, _ := result.RowsAffected(); affected != 1 {
			return nil, fmt.Errorf("live inbox item changed concurrently")
		}
		newDelivery = true
		if item.Status == inboxPendingCollaboration {
			batches[stringValue(item.Payload["batch_id"])] = true
		}
	}
	for batchID := range batches {
		if err := advanceCollaborationCursorForLiveClaimTx(ctx, tx, batchID, now); err != nil {
			return nil, err
		}
	}
	if wait && newDelivery {
		if err := markChannelTopicLiveHuman(ctx, tx, turnID); err != nil {
			return nil, err
		}
	}
	return items, tx.Commit()
}

func liveInboxCandidates(ctx context.Context, tx *sql.Tx, taskID, agentID string, turn liveInboxTurn, after int64, wait bool) ([]domain.AgentInboxItem, error) {
	sources := `'owner_message','peer_task_message','channel_group_message'`
	statuses := `'pending'`
	if agentID != "main" {
		sources += `,'` + domain.MainSteeringSourceKind + `'`
	}
	if wait && agentID == "main" {
		// pet_wake: claimLiveInbox keeps only the pet's status notes.
		sources += `,` + liveInboxResultSources + `,'pet_wake'`
		statuses += `,'pending_collaboration'`
	} else if !wait {
		sources += `,'pet_delegate_message','pet_wake'`
	}
	// With two eligible statuses, SQLite can prefer the sequence index to
	// avoid sorting and scan the Agent's history on every empty poll.
	candidates := `SELECT sequence FROM agent_inbox INDEXED BY idx_agent_inbox_pending
		WHERE task_id=? AND target_agent_id=? AND round_id=? AND status IN (` + statuses + `) AND sequence>?
		  AND source_kind IN (` + sources + `)`
	args := []any{taskID, agentID, turn.roundID, after}
	if wait && agentID == "main" {
		candidates += ` UNION ALL
			SELECT sequence FROM agent_inbox INDEXED BY idx_agent_inbox_live_delivery
			WHERE delivered_turn_id=? AND delivered_turn_id<>'' AND status='delivered_in_turn'
			  AND sequence>? AND source_kind IN (` + liveInboxResultSources + `)`
		args = append(args, turn.id, after)
	}
	rows, err := tx.QueryContext(ctx, `SELECT `+inboxColumns+` FROM agent_inbox
		WHERE sequence IN (`+candidates+`) ORDER BY sequence LIMIT ?`, append(args, liveInboxCandidatePageSize)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var items []domain.AgentInboxItem
	for rows.Next() {
		item, err := scanInbox(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

type LiveInboxSnapshot struct {
	TurnStatus string                 `json:"turn_status"`
	Count      int                    `json:"count"`
	OldestAt   string                 `json:"oldest_at,omitempty"`
	Items      []LiveInboxPreviewItem `json:"items"`
}

type LiveInboxPreviewItem struct {
	SourceKind  string `json:"source_kind"`
	WakeKind    string `json:"wake_kind"`
	Preview     string `json:"preview"`
	CreatedAt   string `json:"created_at"`
	ClaimedAt   string `json:"claimed_at"`
	DeliveredAt string `json:"delivered_at"`
	SteeredAt   string `json:"steered_at"`
	Status      string `json:"status"`
	DeferReason string `json:"defer_reason"`
}

// Limit the ordered keys before reading payloads. An Agent with just one
// pending item can have thousands of older processed items in sequence order.
const liveInboxPending = ` FROM agent_inbox INDEXED BY idx_agent_inbox_pending
	WHERE task_id=? AND target_agent_id=? AND status IN ('pending','claimed_in_turn','pending_collaboration')`
const liveInboxPreviewSQL = `SELECT ` + inboxColumns + `,delivered_at,steered_at
	FROM agent_inbox WHERE sequence IN (
		SELECT sequence` + liveInboxPending + ` ORDER BY sequence LIMIT 20
	) ORDER BY sequence`

// AgentLiveInboxSnapshot is the read-only view of what waits for one Agent.
func (s *Store) AgentLiveInboxSnapshot(ctx context.Context, taskID, agentID string) (LiveInboxSnapshot, error) {
	snapshot := LiveInboxSnapshot{Items: []LiveInboxPreviewItem{}}
	begin := time.Now()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	RecordReadTime(ctx, "live_begin", begin)
	if err != nil {
		return snapshot, err
	}
	defer tx.Rollback()
	turn, err := readLiveInboxTurn(ctx, tx, taskID, agentID, "")
	if err != nil {
		return snapshot, err
	}
	snapshot.TurnStatus = turn.state()
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*),COALESCE(MIN(rtrim(created_at,'Z')) || 'Z','')`+liveInboxPending,
		taskID, agentID).Scan(&snapshot.Count, &snapshot.OldestAt); err != nil {
		return snapshot, err
	}
	if snapshot.Count == 0 {
		return snapshot, tx.Commit()
	}
	rows, err := tx.QueryContext(ctx, liveInboxPreviewSQL, taskID, agentID)
	if err != nil {
		return snapshot, err
	}
	defer rows.Close()
	var items []domain.AgentInboxItem
	for rows.Next() {
		var preview LiveInboxPreviewItem
		item, err := scanInbox(rows, &preview.DeliveredAt, &preview.SteeredAt)
		if err != nil {
			return snapshot, err
		}
		preview.SourceKind, preview.WakeKind = item.SourceKind, liveWakeKind(item)
		preview.Preview, preview.Status = liveInboxPreview(item.Content), item.Status
		if preview.Status == inboxPendingCollaboration {
			preview.Status = "pending"
		}
		preview.CreatedAt, preview.ClaimedAt = timeString(item.CreatedAt), timeString(item.ClaimedAt)
		snapshot.Items = append(snapshot.Items, preview)
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return snapshot, err
	}
	if err := rows.Close(); err != nil {
		return snapshot, err
	}
	eligibility := liveInboxEligibility{turn: turn}
	for index, item := range items {
		if snapshot.Items[index].Status == "pending" {
			reason, err := eligibility.deferReason(ctx, tx, item)
			if err != nil {
				return snapshot, err
			}
			snapshot.Items[index].DeferReason = reason
		}
	}
	return snapshot, tx.Commit()
}

var sensitiveInboxText = regexp.MustCompile(`(?i)://|-----BEGIN|凭据|密码|密钥|令牌|口令|\b(?:sk-(?:ant-)?|gh[pousr]_|github_pat_|xox[abprs]-|AKIA|ASIA|AIza|eyJ)[a-z\d_./+-]{8,}|\b[\w-]*(?:token|secret|password|passwd|api[_-]?key|authorization|cookie|credential)[\w-]*\b|\b(?:bearer|basic)\s+\S+|[a-z\d_-]{40,}`)

func liveInboxPreview(content string) string {
	singleLine := strings.Join(strings.FieldsFunc(content, func(char rune) bool {
		return unicode.IsSpace(char) || unicode.IsControl(char) || unicode.Is(unicode.Cf, char)
	}), " ")
	if sensitiveInboxText.MatchString(content) || sensitiveInboxText.MatchString(singleLine) {
		return ""
	}
	runes := []rune(singleLine)
	if len(runes) > 120 {
		return string(runes[:119]) + "…"
	}
	return singleLine
}
