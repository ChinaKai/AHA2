package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// DeadLetterRef identifies one observed state, not just a reusable delivery ID.
type DeadLetterRef struct {
	ID      string `json:"id"`
	Version string `json:"version"`
	Unknown bool   `json:"unknown"`
}

type DeadLetter struct {
	DeadLetterRef
	ConversationID string `json:"conversation_id"`
	CreatedAt      string `json:"created_at"`
	UpdatedAt      string `json:"updated_at"`
	Attempts       int    `json:"attempts"`
	ErrorCode      string `json:"last_error_code,omitempty"`
}

type DeadLetterPage struct {
	Items   []DeadLetter `json:"items"`
	Total   int          `json:"total"`
	Unknown int          `json:"unknown"`
	Next    string       `json:"next_cursor,omitempty"`
}

type DeadLetterSelection struct {
	ConversationID string          `json:"conversation_id"`
	Items          []DeadLetterRef `json:"items"`
}

type DeadLetterSkipResult struct {
	BatchID   string            `json:"batch_id"`
	Skipped   int               `json:"skipped"`
	Already   int               `json:"already_processed"`
	Rejected  int               `json:"rejected"`
	Remaining int               `json:"remaining"`
	Outcomes  map[string]string `json:"outcomes"`
}

type deadLetterCursor struct {
	Instance, Conversation, Updated, ID, Through string
	Ceiling                                      int64
}

func deadLetterRevision(ctx context.Context, tx *sql.Tx, owner, instance string) (int, error) {
	var revision int
	err := tx.QueryRowContext(ctx, `SELECT revision FROM channel_instances WHERE id=? AND owner_id=? AND retired_at=''`, instance, owner).Scan(&revision)
	return revision, err
}

const deadLetterColumns = `id,conversation_id,created_at,updated_at,attempts,last_error_code,outcome_certainty,state,source_event_sequence,stream_sequence,replay_generation,COALESCE(subscription_id,'')`

func readDeadLetter(row interface{ Scan(...any) error }, instance string, revision int) (DeadLetter, string, error) {
	var d DeadLetter
	var certainty, state, subscription string
	var source, sequence, generation int64
	if err := row.Scan(&d.ID, &d.ConversationID, &d.CreatedAt, &d.UpdatedAt, &d.Attempts, &d.ErrorCode, &certainty, &state, &source, &sequence, &generation, &subscription); err != nil {
		return d, "", err
	}
	d.Unknown = certainty != "confirmed_failure"
	sum := sha256.Sum256([]byte(encodeJSON([]any{instance, revision, d, certainty, source, sequence, generation, subscription})))
	d.Version = base64.RawURLEncoding.EncodeToString(sum[:])
	// Runtime error strings are untrusted. Only return known diagnostic codes.
	switch d.ErrorCode {
	case "", "rate_limited", "feishu_monthly_quota_exceeded", "feishu_webhook_unverified", "feishu_webhook_mention_unavailable",
		"feishu_webhook_file_unsupported", "feishu_webhook_media_invalid", "feishu_webhook_image_unavailable", "feishu_webhook_image_too_large",
		"feishu_webhook_body_unconfirmed", "feishu_webhook_upload_complete", "feishu_webhook_too_large", "feishu_webhook_rate_limited",
		"feishu_webhook_receipt_invalid", "feishu_webhook_receipt_missing", "feishu_webhook_binding_changed", "feishu_webhook_topic_disabled",
		"feishu_webhook_lease_expired", "feishu_webhook_reserve_timeout", "feishu_webhook_reserve_canceled", "feishu_webhook_reserve_failed",
		"feishu_webhook_prior_unknown", "feishu_webhook_unknown", "feishu_webhook_redirect", "feishu_webhook_rejected", "feishu_webhook_secret_missing":
	default:
		d.ErrorCode = "other"
	}
	return d, state, nil
}

const (
	channelDeadLettersScopeSQL = ` FROM channel_delivery_outbox WHERE instance_id=? AND state='dead_letter' AND (?='' OR conversation_id=?)`
	channelDeadLettersPageSQL  = `SELECT ` + deadLetterColumns + channelDeadLettersScopeSQL + ` AND rowid<=? AND rtrim(updated_at,'Z')<=? AND (rtrim(updated_at,'Z'),id)>(?,?) ORDER BY rtrim(updated_at,'Z'),id LIMIT ?`
)

// Oldest dead letters first. The rowid ceiling also excludes backdated inserts.
// RFC3339Nano omits trailing zeros, so remove Z before comparing fractional seconds.
func (s *Store) ChannelDeadLetters(ctx context.Context, owner, instance, conversation, cursor string, limit int) (DeadLetterPage, error) {
	page := DeadLetterPage{Items: []DeadLetter{}}
	if limit == 0 {
		limit = 50
	}
	if limit < 1 || limit > 100 || len(cursor) > 2048 {
		return page, ErrChannelRevision
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return page, err
	}
	defer tx.Rollback()
	revision, err := deadLetterRevision(ctx, tx, owner, instance)
	if err != nil {
		return page, err
	}
	c := deadLetterCursor{Instance: instance, Conversation: conversation}
	if cursor != "" {
		data, err := base64.RawURLEncoding.DecodeString(cursor)
		if err != nil || json.Unmarshal(data, &c) != nil || c.Instance != instance || c.Conversation != conversation || c.Ceiling <= 0 || c.ID == "" || c.Through == "" {
			return page, ErrChannelRevision
		}
	} else {
		// A pending delivery can become a dead letter without a new rowid.
		err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(rowid),0), COALESCE(MAX(rtrim(updated_at,'Z')),'')`+channelDeadLettersScopeSQL, instance, conversation, conversation).Scan(&c.Ceiling, &c.Through)
		if err != nil {
			return page, err
		}
	}
	// Counts are live for this read snapshot; the cursor bounds just the walk.
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*),COUNT(*) FILTER(WHERE outcome_certainty<>'confirmed_failure')`+channelDeadLettersScopeSQL, instance, conversation, conversation).Scan(&page.Total, &page.Unknown); err != nil {
		return page, err
	}
	rows, err := tx.QueryContext(ctx, channelDeadLettersPageSQL, instance, conversation, conversation, c.Ceiling, c.Through, c.Updated, c.ID, limit+1)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	for rows.Next() {
		if len(page.Items) == limit {
			last := page.Items[limit-1]
			c.Updated, c.ID = strings.TrimSuffix(last.UpdatedAt, "Z"), last.ID
			page.Next = base64.RawURLEncoding.EncodeToString([]byte(encodeJSON(c)))
			break
		}
		d, _, err := readDeadLetter(rows, instance, revision)
		if err != nil {
			return page, err
		}
		page.Items = append(page.Items, d)
	}
	return page, rows.Err()
}

func validateDeadLetterIDs(conversation string, ids []string, limit int) error {
	if conversation == "" || len(ids) == 0 || len(ids) > limit {
		return ErrChannelRevision
	}
	seen := map[string]bool{}
	for _, id := range ids {
		if id == "" || len(id) > 128 || seen[id] {
			return ErrChannelRevision
		}
		seen[id] = true
	}
	return nil
}

func lookupDeadLetter(ctx context.Context, tx *sql.Tx, instance, conversation, id string, revision int) (DeadLetter, string, error) {
	return readDeadLetter(tx.QueryRowContext(ctx, `SELECT `+deadLetterColumns+` FROM channel_delivery_outbox WHERE instance_id=? AND conversation_id=? AND id=?`, instance, conversation, id), instance, revision)
}

// Prepare a pet request from explicit IDs. Never expand an approval by a query.
func (s *Store) PrepareDeadLetterSkip(ctx context.Context, owner, instance, conversation string, ids []string) (DeadLetterSelection, error) {
	selection := DeadLetterSelection{ConversationID: conversation}
	if err := validateDeadLetterIDs(conversation, ids, 200); err != nil {
		return selection, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return selection, err
	}
	defer tx.Rollback()
	revision, err := deadLetterRevision(ctx, tx, owner, instance)
	if err != nil {
		return selection, err
	}
	for _, id := range ids {
		d, state, err := lookupDeadLetter(ctx, tx, instance, conversation, id, revision)
		if err != nil {
			return selection, err
		}
		if state != "dead_letter" {
			return selection, ErrChannelRevision
		}
		selection.Items = append(selection.Items, d.DeadLetterRef)
	}
	return selection, nil
}

// SkipOwnerDeadLetters is only for a logged-in owner confirming the displayed refs.
func (s *Store) SkipOwnerDeadLetters(ctx context.Context, owner, instance string, selection DeadLetterSelection, at time.Time) (DeadLetterSkipResult, error) {
	return s.skipDeadLetters(ctx, owner, instance, selection, "", "", func() time.Time { return at })
}

func (s *Store) skipDeadLetters(ctx context.Context, owner, instance string, selection DeadLetterSelection, approvalID, turnID string, now func() time.Time) (DeadLetterSkipResult, error) {
	var result DeadLetterSkipResult
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return result, err
	}
	defer tx.Rollback()
	at := now().UTC()
	revision, err := deadLetterRevision(ctx, tx, owner, instance)
	if err != nil {
		return result, err
	}
	if approvalID != "" {
		selection, err = approvedDeadLetters(ctx, tx, owner, instance, approvalID, turnID, at)
		if err != nil {
			return result, err
		}
	}
	ids := make([]string, 0, len(selection.Items))
	for _, ref := range selection.Items {
		if raw, err := base64.RawURLEncoding.Strict().DecodeString(ref.Version); err != nil || len(raw) != sha256.Size {
			return result, ErrChannelRevision
		}
		ids = append(ids, ref.ID)
	}
	if err := validateDeadLetterIDs(selection.ConversationID, ids, 1000); err != nil {
		return result, err
	}
	result.BatchID = domain.NewID("channel_skip")
	result.Outcomes = map[string]string{}
	for _, ref := range selection.Items {
		d, state, err := lookupDeadLetter(ctx, tx, instance, selection.ConversationID, ref.ID, revision)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return DeadLetterSkipResult{}, err
		}
		action, outcome := "channel.delivery.skip.check", "rejected"
		switch {
		case state == "skipped":
			result.Already++
			outcome = "already_processed"
		case state == "dead_letter" && d.DeadLetterRef == ref:
			r, err := tx.ExecContext(ctx, `UPDATE channel_delivery_outbox SET state='skipped',updated_at=? WHERE id=? AND instance_id=? AND conversation_id=? AND state='dead_letter' AND updated_at=?`, timeString(at), ref.ID, instance, selection.ConversationID, d.UpdatedAt)
			if err != nil {
				return DeadLetterSkipResult{}, err
			}
			if n, err := r.RowsAffected(); err != nil || n != 1 {
				return DeadLetterSkipResult{}, ErrChannelRevision
			}
			action, outcome = "channel.delivery.skip", "skipped"
			result.Skipped++
		default:
			result.Rejected++
		}
		result.Outcomes[ref.ID] = outcome
		data := map[string]any{
			"batch_id": result.BatchID, "approval_id": approvalID, "turn_id": turnID,
			"instance_id": instance, "conversation_id": selection.ConversationID,
			"outcome": outcome, "unknown": ref.Unknown, "version": ref.Version,
		}
		if err := appendAudit(ctx, tx, owner, action, "channel_delivery", ref.ID, data, timeString(at)); err != nil {
			return DeadLetterSkipResult{}, err
		}
	}
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM channel_delivery_outbox WHERE instance_id=? AND state='dead_letter'`, instance).Scan(&result.Remaining); err != nil {
		return DeadLetterSkipResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return DeadLetterSkipResult{}, err
	}
	return result, nil
}

const (
	DeadLetterApprovalTTL  = 24 * time.Hour
	DeadLetterApprovalKind = "channel_dead_letter_skip"
)

type DeadLetterApproval struct {
	DeadLetterSelection
	OwnerID    string    `json:"owner_id"`
	InstanceID string    `json:"instance_id"`
	Action     string    `json:"action"`
	ExpiresAt  time.Time `json:"expires_at"`
	Nonce      string    `json:"nonce"`
}

// The owner resolves this ID. Changing even one ref invalidates the binding.
// Only the dedicated request path can issue this kind of approval.
func DeadLetterApprovalID(payload string) string {
	return fmt.Sprintf("pet_approval_skip_%x", sha256.Sum256([]byte(payload)))
}

func CheckDeadLetterApproval(item domain.PetApproval, owner string, at time.Time) (DeadLetterApproval, error) {
	var p DeadLetterApproval
	if item.Kind != DeadLetterApprovalKind || item.ID != DeadLetterApprovalID(item.Payload) || json.Unmarshal([]byte(item.Payload), &p) != nil {
		return DeadLetterApproval{}, ErrChannelRevision
	}
	if owner == "" || p.OwnerID != owner || p.Action != DeadLetterApprovalKind || p.InstanceID == "" || p.Nonce == "" ||
		p.ConversationID == "" || len(p.Items) == 0 || len(p.Items) > 200 ||
		!at.Before(p.ExpiresAt) || at.Before(item.CreatedAt) || !p.ExpiresAt.Equal(item.CreatedAt.Add(DeadLetterApprovalTTL)) {
		return DeadLetterApproval{}, ErrChannelRevision
	}
	return p, nil
}

func (s *Store) SkipApprovedDeadLetters(ctx context.Context, owner, instance, approvalID, turnID string, now func() time.Time) (DeadLetterSkipResult, error) {
	if approvalID == "" || turnID == "" {
		return DeadLetterSkipResult{}, ErrChannelRevision
	}
	return s.skipDeadLetters(ctx, owner, instance, DeadLetterSelection{}, approvalID, turnID, now)
}

// Recheck the approval and the live permission inside the same writer transaction
// as the state changes. No caller-supplied selection is accepted here.
func approvedDeadLetters(ctx context.Context, tx *sql.Tx, owner, instance, id, turnID string, at time.Time) (DeadLetterSelection, error) {
	var item domain.PetApproval
	var created, resolved string
	err := tx.QueryRowContext(ctx, `SELECT id,kind,payload_json,created_at,resolved_at FROM pet_approvals
 WHERE id=? AND status='approved' AND task_id=?
 AND EXISTS(SELECT 1 FROM turns WHERE id=? AND task_id=pet_approvals.task_id AND agent_id='main' AND status IN ('starting','running'))
 AND ?=(SELECT id FROM owners ORDER BY created_at,id LIMIT 1)
 AND EXISTS(SELECT 1 FROM owner_assistants WHERE id='assistant_default' AND pet_enabled=1 AND pet_allow_manage_channels=1)`, id, domain.PetTaskID, turnID, owner).Scan(&item.ID, &item.Kind, &item.Payload, &created, &resolved)
	if err != nil {
		return DeadLetterSelection{}, err
	}
	item.CreatedAt = parseTime(created)
	p, err := CheckDeadLetterApproval(item, owner, at)
	if err != nil || p.InstanceID != instance || parseTime(resolved).Before(item.CreatedAt) || parseTime(resolved).After(at) {
		return DeadLetterSelection{}, ErrChannelRevision
	}
	return p.DeadLetterSelection, nil
}
