package app

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/ChinaKai/AHA2/internal/agentapi"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

// Stable error codes for Main's mid-Turn message to a sub-agent.
const (
	ErrCodeSubTurnInactive   = "sub_turn_inactive"
	ErrCodeSubTurnFinalizing = "sub_turn_finalizing"
	errCodeSteeringInvalid   = "invalid_arguments"
)

const maxAgentSteeringRunes = 4000

const subTurnClosedMessage = "当前 Sub Turn 已在收尾或已结束，请按需发起新一轮派单"

type AgentSteeringInput struct {
	AgentID string `json:"agent_id"`
	Message string `json:"message"`
}

type AgentSteeringResult struct {
	MessageID  string            `json:"message_id"`
	AgentID    string            `json:"agent_id"`
	TurnID     string            `json:"turn_id"`
	TurnStatus domain.TurnStatus `json:"turn_status"`
}

// agentSteeringError marks a refusal whose text is written for the calling
// model. The type keeps it apart from other coded errors that share a code.
type agentSteeringError struct{ coded *CodedError }

func (e agentSteeringError) Error() string { return e.coded.Error() }
func (e agentSteeringError) Unwrap() error { return e.coded }

func steeringErrorf(code string, status int, format string, args ...any) error {
	return agentSteeringError{codedErrorf(code, status, format, args...)}
}

// IsAgentSteeringError returns a steering refusal the HTTP and MCP surfaces
// can show as-is.
func IsAgentSteeringError(err error) (*CodedError, bool) {
	var refused agentSteeringError
	if !errors.As(err, &refused) {
		return nil, false
	}
	return refused.coded, true
}

// SendAgentSteering lets Main correct or add to a sub-agent's open Turn. It
// creates no batch and no Turn, and leaves collaboration membership alone. The
// MCP tool and the HTTP endpoint share this gate and these checks.
func (s *Service) SendAgentSteering(ctx context.Context, claims agentapi.Claims, input AgentSteeringInput) (AgentSteeringResult, error) {
	call, err := s.agentCollabMCPContext(ctx, claims)
	if err != nil {
		return AgentSteeringResult{}, err
	}
	agentID, content := strings.TrimSpace(input.AgentID), strings.TrimSpace(input.Message)
	if agentID == "" || content == "" || utf8.RuneCountInString(content) > maxAgentSteeringRunes {
		return AgentSteeringResult{}, steeringErrorf(errCodeSteeringInvalid, http.StatusBadRequest,
			"agent_id and a message of 1 to %d characters are required", maxAgentSteeringRunes)
	}
	item, turn, err := s.store.EnqueueMainSteering(ctx, store.MainSteering{
		TaskID: call.Task.ID, RoundID: call.Turn.RoundID, ParentTurnID: call.Turn.ID,
		TargetAgentID: agentID, Content: content, CreatedAt: s.now().UTC(),
	})
	switch {
	case errors.Is(err, store.ErrSteeringAgentUnknown):
		return AgentSteeringResult{}, steeringErrorf(ErrCodeAgentNotFound, http.StatusNotFound, "当前 Task 没有这个 Sub Agent")
	case errors.Is(err, store.ErrSteeringTurnInactive):
		return AgentSteeringResult{}, steeringErrorf(ErrCodeSubTurnInactive, http.StatusConflict, subTurnClosedMessage)
	case errors.Is(err, store.ErrSteeringTurnFinalizing):
		return AgentSteeringResult{}, steeringErrorf(ErrCodeSubTurnFinalizing, http.StatusConflict, subTurnClosedMessage)
	case errors.Is(err, store.ErrRoundTerminal):
		return AgentSteeringResult{}, ErrAgentTurnInactive
	case err != nil:
		return AgentSteeringResult{}, err
	}
	s.emit(ctx, call.Task.ID, "inbox", item.ID, "agent_steering_queued", map[string]any{
		"round_id": item.RoundID, "agent_id": agentID, "source": "main", "turn_id": turn.ID,
	})
	return AgentSteeringResult{MessageID: item.ID, AgentID: agentID, TurnID: turn.ID, TurnStatus: turn.Status}, nil
}

// withoutAgentSteering keeps Main's steering out of Turn creation. Its bound
// Turn takes it live; once that Turn is gone the row is cancelled.
func (s *Service) withoutAgentSteering(ctx context.Context, taskID, agentID string, items []domain.AgentInboxItem) ([]domain.AgentInboxItem, error) {
	rest := make([]domain.AgentInboxItem, 0, len(items))
	for _, item := range items {
		if item.SourceKind != domain.MainSteeringSourceKind {
			rest = append(rest, item)
		}
	}
	if len(rest) != len(items) {
		if err := s.store.CancelOrphanSteering(ctx, taskID, agentID, s.now().UTC()); err != nil {
			return nil, err
		}
	}
	return rest, nil
}
