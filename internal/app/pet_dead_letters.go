package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"time"

	"github.com/ChinaKai/AHA2/internal/agentapi"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

const (
	petListDeadLetters       = "aha_list_channel_dead_letters"
	petRequestDeadLetterSkip = "aha_request_channel_dead_letter_skip"
	petExecuteDeadLetterSkip = "aha_execute_channel_dead_letter_skip"
)

func (s *Service) petDeadLetters(ctx context.Context, claims agentapi.Claims, name string, args json.RawMessage) (string, error) {
	if !IsPetTaskID(claims.TaskID) || claims.AgentID != "main" {
		return "", ErrAgentCallForbidden
	}
	call, err := s.AgentCallContext(ctx, claims, true)
	if err != nil {
		return "", err
	}
	if name != petListDeadLetters && !s.AgentWriteAllowed(ctx, call) {
		return "", ErrAgentCallForbidden
	}
	assistant, err := s.store.OwnerAssistant(ctx, "assistant_default")
	if err != nil {
		return "", err
	}
	if !assistant.PetEnabled || !petToolAllowed(assistant, name) {
		return "", ErrAgentCallForbidden
	}
	owner, err := s.store.PrimaryOwnerID(ctx)
	if err != nil {
		return "", err
	}
	decode := func(v any) error {
		decoder := json.NewDecoder(bytes.NewReader(args))
		decoder.DisallowUnknownFields()
		if decoder.Decode(v) != nil || decoder.Decode(new(json.RawMessage)) != io.EOF {
			return fmt.Errorf("invalid dead letter input")
		}
		return nil
	}
	var output any
	switch name {
	case petListDeadLetters:
		var in struct {
			Instance     string `json:"instance_id"`
			Conversation string `json:"conversation_id"`
			Cursor       string `json:"cursor"`
			Limit        int    `json:"limit"`
		}
		if err := decode(&in); err != nil {
			return "", err
		}
		page, err := s.store.ChannelDeadLetters(ctx, owner, in.Instance, in.Conversation, in.Cursor, in.Limit)
		if err != nil {
			return "", err
		}
		output = page
	case petRequestDeadLetterSkip:
		var in struct {
			Instance     string   `json:"instance_id"`
			Conversation string   `json:"conversation_id"`
			IDs          []string `json:"delivery_ids"`
			Reason       string   `json:"reason"`
		}
		if err := decode(&in); err != nil {
			return "", err
		}
		reason, err := requirePetApprovalReason(in.Reason)
		if err != nil {
			return "", err
		}
		selection, err := s.store.PrepareDeadLetterSkip(ctx, owner, in.Instance, in.Conversation, in.IDs)
		if err != nil {
			return "", err
		}
		approval, err := s.requestDeadLetterSkip(ctx, owner, in.Instance, reason, selection)
		if err != nil {
			return "", err
		}
		output = map[string]any{"approval_id": approval.ID, "status": approval.Status, "summary": approval.Summary}
	case petExecuteDeadLetterSkip:
		var in struct {
			Instance   string `json:"instance_id"`
			ApprovalID string `json:"approval_id"`
		}
		if err := decode(&in); err != nil {
			return "", err
		}
		result, err := s.store.SkipApprovedDeadLetters(ctx, owner, in.Instance, in.ApprovalID, claims.TurnID, s.now)
		if err != nil {
			return "", fmt.Errorf("未能执行跳过，请核对审批状态、有效期和渠道实例")
		}
		output = result
	default:
		return "", ErrAgentCallForbidden
	}
	data, err := json.Marshal(output)
	return string(data), err
}

func (s *Service) requestDeadLetterSkip(ctx context.Context, owner, instance, reason string, selection store.DeadLetterSelection) (domain.PetApproval, error) {
	unknown := 0
	for _, item := range selection.Items {
		if item.Unknown {
			unknown++
		}
	}
	now := s.now().UTC()
	p := store.DeadLetterApproval{
		DeadLetterSelection: selection, OwnerID: owner, InstanceID: instance,
		Action: store.DeadLetterApprovalKind, ExpiresAt: now.Add(store.DeadLetterApprovalTTL), Nonce: domain.NewID("skip"),
	}
	payload, err := json.Marshal(p)
	if err != nil || len(payload) > 30000 || len(reason) > 2000 {
		return domain.PetApproval{}, fmt.Errorf("请分批提交死信清单")
	}
	item := domain.PetApproval{
		ID: store.DeadLetterApprovalID(string(payload)), TaskID: petTaskID, Kind: store.DeadLetterApprovalKind,
		Title: "批量跳过渠道死信，不重发", Reason: reason, Risk: "high",
		Payload: string(payload), CreatedAt: now, Status: petApprovalPending,
		Summary: fmt.Sprintf("实例 %s · 会话 %s · 共 %d 条，其中 %d 条结果未知。允许宠物在 %s 前跳过清单中的死信，不重发。", instance, selection.ConversationID, len(selection.Items), unknown, p.ExpiresAt.Format(time.RFC3339)),
	}
	if err := s.store.CreatePetApproval(ctx, item); err != nil {
		return domain.PetApproval{}, err
	}
	s.afterPetApprovalCreated(ctx, item)
	return item, nil
}
