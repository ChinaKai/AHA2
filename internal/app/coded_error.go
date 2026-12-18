package app

import (
	"errors"
	"fmt"
	"net/http"
)

// CodedError is a failure with a stable machine-readable code and a readable
// message. The HTTP handler and the pet MCP endpoint both surface the code, so
// a rejected configuration change can never look like a successful no-op.
type CodedError struct {
	Code    string
	Message string
	Status  int
}

func (e *CodedError) Error() string {
	if e.Code == "" {
		return e.Message
	}
	return e.Code + ": " + e.Message
}

// newCodedError builds a CodedError. Status defaults to 400 because most of
// these failures are invalid request combinations; callers raise it for
// permission, not-found and conflict cases.
func newCodedError(code, message string, status ...int) *CodedError {
	value := http.StatusBadRequest
	if len(status) > 0 && status[0] > 0 {
		value = status[0]
	}
	return &CodedError{Code: code, Message: message, Status: value}
}

func codedErrorf(code string, status int, format string, args ...any) *CodedError {
	return newCodedError(code, fmt.Sprintf(format, args...), status)
}

// ErrCodeMemoryUpdateInvalid marks a state-card update the caller can fix by
// changing its own arguments (too long, too many entries, missing reason).
// MCP and HTTP surfaces show its message as-is.
const ErrCodeMemoryUpdateInvalid = "memory_update_invalid"

func memoryUpdateInvalidf(format string, args ...any) *CodedError {
	return codedErrorf(ErrCodeMemoryUpdateInvalid, http.StatusBadRequest, format, args...)
}

// AsCodedError reports whether err (or anything it wraps) carries a stable
// code. HTTP and MCP surfaces use it to preserve the original classification.
func AsCodedError(err error) (*CodedError, bool) {
	var target *CodedError
	if errors.As(err, &target) {
		return target, true
	}
	return nil, false
}

// Stable error codes for Task Agent configuration. Keeping them here avoids
// spelling drift between the HTTP API, pet MCP and tests.
const (
	ErrCodeModelSourceInvalid      = "model_source_invalid"
	ErrCodeModelSourceMismatch     = "model_source_mismatch"
	ErrCodeModelNotFound           = "model_not_found"
	ErrCodeModelRequired           = "model_required"
	ErrCodeWireModelRequired       = "wire_model_required"
	ErrCodeCodexAccountUnavailable = "codex_account_unavailable"
	ErrCodeModelSelectionInvalid   = "model_selection_invalid"
	ErrCodePetPermissionDenied     = "pet_permission_denied"
	ErrCodePetIdentityRequired     = "pet_identity_required"
	ErrCodeTaskNotFound            = "task_not_found"
	ErrCodeAgentNotFound           = "agent_not_found"
	ErrCodeAgentRoleInvalid        = "agent_role_invalid"
	ErrCodeAgentTurnActive         = "agent_turn_active"
	ErrCodeAgentConfigForbidden    = "agent_config_field_forbidden"
	ErrCodeAgentRuntimeExceedsMain = "agent_runtime_exceeds_main"
	ErrCodeTaskReadOnly            = "task_read_only"
	ErrCodeTaskNotEditable         = "task_not_editable"
	ErrCodeKnowledgeNotFound       = "knowledge_not_found"
	ErrCodeKnowledgeAmbiguous      = "knowledge_ambiguous"
	ErrCodeTaskNotCancellableDraft = "task_not_cancellable_draft"
)
