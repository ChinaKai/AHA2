package app

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/backend"
	"github.com/ChinaKai/AHA2/internal/domain"
)

// A pet model that just failed on a rate, usage or billing limit keeps failing
// until the limit resets. Failover alone only reacts after the request failed,
// so every later pet Turn would send one more doomed request to the primary
// before switching. The pet therefore remembers the limit for a while and
// starts later Turns on an available fallback directly.
//
// Nothing new is stored for this. The memory is the pet Task's own Turn
// history: the latest finished result of a model identity is a rate-limit
// failure, and its cooldown has not ended yet. It survives a restart, clears
// itself when that model succeeds again, and is keyed by model plus account, so
// another account or a model the owner switches to is never affected.
const (
	// petRateLimitBackoffBase is the cooldown after one rate-limit failure
	// when no reset time is known. Repeated failures double it up to
	// petRateLimitBackoffMax. The values are short on purpose: without a
	// reset time the limit may be a brief overload, and one probe every half
	// hour at worst is cheap compared with staying off the primary too long.
	petRateLimitBackoffBase = 5 * time.Minute
	petRateLimitBackoffMax  = 30 * time.Minute
	// petRateLimitCooldownCap bounds a cooldown taken from an account's quota
	// reset time. A weekly limit can be days away, but the owner may top up or
	// reset the quota in between, so the primary is probed again at least this
	// often. It is also how far back the Turn history is read.
	petRateLimitCooldownCap = 6 * time.Hour
	// petRateLimitHistoryLimit bounds the history read. If more results than
	// this pile up inside one cooldown, the oldest failure drops out and the
	// model is simply probed earlier.
	petRateLimitHistoryLimit = 200
)

func isPetRateLimitFailure(turn domain.Turn) bool {
	return turn.Status == domain.TurnFailed && strings.TrimSpace(turn.Error) != "" &&
		backend.IsRateLimitFailoverError(errors.New(turn.Error))
}

// petModelCooldowns returns the model identities the pet should avoid right
// now and when each cooldown ends. Any read error yields no cooldown: the pet
// then behaves exactly as it did before, trying the configured model first.
func (s *Service) petModelCooldowns(ctx context.Context, now time.Time) map[string]time.Time {
	results, err := s.store.RecentBackendTurnResults(ctx, petTaskID, "main", petRateLimitHistoryLimit)
	if err != nil {
		return nil
	}
	horizon := now.Add(-petRateLimitCooldownCap)
	recent := results[:0]
	limited := false
	var snapshotIDs []string
	seenSnapshot := map[string]bool{}
	for _, item := range results {
		if item.FinishedAt.Before(horizon) || item.RuntimeConfigSnapshotID == "" {
			continue
		}
		recent = append(recent, item)
		limited = limited || isPetRateLimitFailure(item)
		if !seenSnapshot[item.RuntimeConfigSnapshotID] {
			seenSnapshot[item.RuntimeConfigSnapshotID] = true
			snapshotIDs = append(snapshotIDs, item.RuntimeConfigSnapshotID)
		}
	}
	if !limited {
		// The common case: no recent limit, nothing else to read.
		return nil
	}
	snapshots, err := s.store.RuntimeSnapshotsByIDs(ctx, snapshotIDs)
	if err != nil {
		return nil
	}
	// Walk each identity's results from the newest back. The leading run of
	// rate-limit failures is what counts; a success or any other outcome ends
	// it, so a model that worked again is not avoided.
	type streak struct {
		closed   bool
		failures int
		failedAt time.Time
		snapshot domain.RuntimeConfigSnapshot
	}
	streaks := map[string]*streak{}
	identities := map[string]string{}
	for _, item := range recent {
		snapshot, ok := snapshots[item.RuntimeConfigSnapshotID]
		if !ok {
			continue
		}
		identity, known := identities[snapshot.ID]
		if !known {
			identity = s.snapshotFallbackIdentity(ctx, snapshot)
			identities[snapshot.ID] = identity
		}
		if identity == "" {
			continue
		}
		state := streaks[identity]
		if state == nil {
			state = &streak{}
			streaks[identity] = state
		}
		if state.closed {
			continue
		}
		if !isPetRateLimitFailure(item) {
			state.closed = true
			continue
		}
		if state.failures == 0 {
			state.failedAt, state.snapshot = item.FinishedAt, snapshot
		}
		state.failures++
	}
	cooling := map[string]time.Time{}
	for identity, state := range streaks {
		if state.failures == 0 {
			continue
		}
		if until := s.petRateLimitCooldownUntil(ctx, state.snapshot, state.failedAt, state.failures); now.Before(until) {
			cooling[identity] = until
		}
	}
	return cooling
}

// petRateLimitCooldownUntil prefers the account's own quota reset time and
// falls back to a short, bounded backoff that grows with repeated failures.
func (s *Service) petRateLimitCooldownUntil(ctx context.Context, snapshot domain.RuntimeConfigSnapshot, failedAt time.Time, failures int) time.Time {
	if reset, ok := s.codexQuotaResetAfter(ctx, snapshot, failedAt); ok {
		if latest := failedAt.Add(petRateLimitCooldownCap); reset.After(latest) {
			return latest
		}
		return reset
	}
	backoff := petRateLimitBackoffBase
	for attempt := 1; attempt < failures && backoff < petRateLimitBackoffMax; attempt++ {
		backoff *= 2
	}
	if backoff > petRateLimitBackoffMax {
		backoff = petRateLimitBackoffMax
	}
	return failedAt.Add(backoff)
}

// codexQuotaResetAfter reads the reset time from the Codex account usage AHA
// already caches for the account page. It is trusted only when the account-wide
// Codex limit shows an exhausted window that resets after the failure; a stale
// or healthy-looking cache gives no answer. With both windows exhausted the
// later reset counts, because requests stay blocked until both have reset. No
// upstream request is made here.
func (s *Service) codexQuotaResetAfter(ctx context.Context, snapshot domain.RuntimeConfigSnapshot, failedAt time.Time) (time.Time, bool) {
	if snapshot.CodexAccountID == "" {
		return time.Time{}, false
	}
	account, err := s.store.CodexAccount(ctx, snapshot.CodexAccountID)
	if err != nil || account.Usage == nil {
		return time.Time{}, false
	}
	var resetAt int64
	for _, limit := range account.Usage.RateLimits {
		// Other entries are scoped to code review or a single model and say
		// nothing about the model that failed.
		if limit.ID != "codex" {
			continue
		}
		// A cache that explicitly says requests are allowed and the limit is
		// not reached contradicts a full window. That is not a reset time to
		// rely on, so the short backoff applies. A cache without these flags
		// decodes both as false and is still judged by its windows.
		if limit.Allowed && !limit.LimitReached {
			continue
		}
		for _, window := range []*domain.CodexUsageWindow{limit.PrimaryWindow, limit.SecondaryWindow} {
			if window != nil && window.UsedPercent >= 100 && window.ResetAt > resetAt {
				resetAt = window.ResetAt
			}
		}
	}
	if resetAt == 0 {
		return time.Time{}, false
	}
	reset := time.Unix(resetAt, 0).UTC()
	if !reset.After(failedAt) {
		return time.Time{}, false
	}
	return reset, true
}

// avoidCoolingPetModel returns the snapshot a pet Turn should start on. When
// the Turn's model is cooling down after a rate limit and a configured model is
// available, the Turn is moved there before any request is sent. Like a
// failover it is Turn-scoped: the pet's configured model is not rewritten, so
// the primary is tried again once its cooldown ends.
//
// When nothing else is available the Turn keeps its model. That request is the
// probe: it either works or fails over through the usual per-Round chain, which
// tries each model at most once.
func (s *Service) avoidCoolingPetModel(ctx context.Context, task domain.Task, turn *domain.Turn, current domain.RuntimeConfigSnapshot) domain.RuntimeConfigSnapshot {
	if turn == nil || task.ID != petTaskID || turn.AgentID != "main" {
		return current
	}
	now := s.now().UTC()
	cooling := s.petModelCooldowns(ctx, now)
	until, ok := cooling[s.snapshotFallbackIdentity(ctx, current)]
	if !ok {
		return current
	}
	plan := s.failoverPlanFor(ctx, task)
	// Models that already failed in this Round stay excluded, the same way a
	// failover skips them.
	attempted := s.roundFailoverAttempts(ctx, *turn, current)
	for index, item := range plan.ordered() {
		identity := fallbackModelIdentity(item)
		if identity == "" || identity == "provider|" || attempted[identity] {
			continue
		}
		if _, isCooling := cooling[identity]; isCooling {
			continue
		}
		next, err := s.buildRuntimeSnapshot(ctx, task, current, item, runtimeSnapshotBuildOptions{
			MarkFallback: true, InheritBaseEffort: true,
		})
		if err != nil {
			continue
		}
		if err := s.store.UpdateTurnRuntimeSnapshot(ctx, turn.ID, next.ID); err != nil {
			return current
		}
		turn.RuntimeConfigSnapshotID = next.ID
		ordinal := index
		if !plan.HasPrimary {
			ordinal = index + 1
		}
		s.notePetCooldownSkip(ctx, task, *turn, current, next, ordinal, now, until)
		return next
	}
	return current
}

func (s *Service) notePetCooldownSkip(ctx context.Context, task domain.Task, turn domain.Turn, from, to domain.RuntimeConfigSnapshot, ordinal int, now, until time.Time) {
	fromLabel, toLabel := s.modelLabel(ctx, from.ModelID), s.modelLabel(ctx, to.ModelID)
	minutes := int(math.Ceil(until.Sub(now).Minutes()))
	if minutes < 1 {
		minutes = 1
	}
	const reason = "限速或额度不足"
	payload := map[string]any{
		"from_model_id": from.ModelID, "from_model_name": fromLabel,
		"to_model_id": to.ModelID, "to_model_name": toLabel,
		"fallback_ordinal": ordinal, "reason": reason,
		"preemptive": true, "cooldown_until": until.UTC().Format(time.RFC3339),
	}
	_, _ = s.store.AddConversationItem(ctx, domain.ConversationItem{
		ID: domain.NewID("conversation"), TaskID: task.ID, RoundID: turn.RoundID, TurnID: turn.ID,
		AgentID: "aha", StreamAgentID: turn.AgentID, FromAgentID: "aha", ToAgentID: turn.AgentID,
		RouteKind: "model_failover", Category: "update", Kind: "model_failover",
		Summary: fmt.Sprintf("模型「%s」此前因%s失败，仍在冷却中（约 %d 分钟后再试），本 Turn 直接使用「%s」", fromLabel, reason, minutes, toLabel),
		Payload: payload, CreatedAt: now,
	})
	s.emit(ctx, task.ID, "turn", turn.ID, "model_failover", map[string]any{
		"from_model_id": from.ModelID, "to_model_id": to.ModelID,
		"fallback_ordinal": ordinal, "reason": reason, "preemptive": true,
	})
}
