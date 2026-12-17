package domain

import (
	"strings"
	"time"
)

// Identity returns the key that names one model on one account. Pet and channel
// failover, the shared cooldown table and the same-Round attempt guard all use
// it, so a model cooling down for the pet is also cooling down for every
// channel that runs it on the same account.
//
// A Provider model is keyed by its catalog ID alone: the Provider credential is
// shared by every Task that uses the model. Official, Claude and Antigravity
// models include the account, because each account has its own quota.
func (item FallbackModel) Identity() string {
	item = item.Normalized()
	switch item.ModelSource {
	case ModelSourceOfficial:
		return "official|" + item.WireModel + "|" + item.CodexAccountID
	case ModelSourceClaudeNative:
		return "claude_native|" + strings.ToLower(item.WireModel) + "|" + item.ClaudeAccountID
	case ModelSourceAgyNative:
		return "agy_native|" + item.WireModel + "|" + item.AgyAccountID
	default:
		return "provider|" + item.ModelID
	}
}

// ModelCooldown is one row of the shared model cooldown table. A model enters
// it only after an auth, rate, usage or billing failure, and leaves it when the
// cooldown ends, a Turn on it succeeds, its account quota refresh reports it
// usable again, or the owner replaces the credential behind it.
//
// The row holds identifiers only: never a credential, token or provider reply.
type ModelCooldown struct {
	ModelIdentity       string    `json:"model_identity"`
	ModelSource         string    `json:"model_source"`
	ModelID             string    `json:"model_id"`
	ProviderID          string    `json:"provider_id,omitempty"`
	CodexAccountID      string    `json:"codex_account_id,omitempty"`
	ClaudeAccountID     string    `json:"claude_account_id,omitempty"`
	AgyAccountID        string    `json:"agy_account_id,omitempty"`
	CooldownUntil       time.Time `json:"cooldown_until"`
	Reason              string    `json:"reason"`
	ResetSource         string    `json:"reset_source"`
	ConsecutiveFailures int       `json:"consecutive_failures"`
	UpdatedAt           time.Time `json:"updated_at"`
}

// Cooldown reset sources. A reset time read from the account quota is exact;
// a backoff is a guess that grows with repeated failures.
const (
	ModelCooldownResetQuota   = "quota_reset"
	ModelCooldownResetBackoff = "backoff"
)

// Active reports whether the model is still cooling down at now.
func (item ModelCooldown) Active(now time.Time) bool {
	return item.ModelIdentity != "" && now.Before(item.CooldownUntil)
}

// TaskModelSlot tells the task page where a pet or channel-host Task's current
// model sits in its chain: 0 is the primary, 1..3 a fallback and -1 a model
// outside the chain (picked by hand). PrimaryCoolingUntil is set while the
// primary is cooling down; CanReturnToPrimary is true when the Task is off its
// primary and the primary is usable again.
type TaskModelSlot struct {
	Slot                int        `json:"slot"`
	PrimaryName         string     `json:"primary_name,omitempty"`
	PrimaryCoolingUntil *time.Time `json:"primary_cooling_until,omitempty"`
	CanReturnToPrimary  bool       `json:"can_return_to_primary"`
}
