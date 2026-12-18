package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/backend"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

// Pet and channel-host Tasks share one model state machine:
//
//   - A new Round reuses the Task's current runtime snapshot. Nothing switches
//     models before a request is sent, so a warm backend session and its prompt
//     cache survive.
//   - Only an auth, rate, usage or billing failure switches. The failed model is
//     written to the shared cooldown table first, then the configured chain
//     0 → 1 → 2 → 3 is scanned from the head for the first model that is not
//     cooling down and has not failed in this Round. The Task's current
//     snapshot moves with the switch, so the next Round stays there.
//   - When no model is left the Round fails without another request and the
//     Task points back at the primary for the next Round.
//
// The cooldown table replaces the old scan of the pet's Turn history. It is
// keyed by model identity (model plus account), so the pet and every channel
// instance see the same state, and it survives a restart.
const (
	// modelCooldownBackoffBase is the cooldown after one failure when no quota
	// reset time is known. Repeated failures double it up to
	// modelCooldownBackoffMax. Without a reset time the limit may be a brief
	// overload, so the model is probed again soon.
	modelCooldownBackoffBase = 5 * time.Minute
	modelCooldownBackoffMax  = 30 * time.Minute
	// modelCooldownStreakWindow ends a failure streak whose cooldown expired
	// long ago, so a model that failed yesterday starts at the base backoff.
	modelCooldownStreakWindow = 6 * time.Hour
)

// modelFailoverTask reports whether task runs the shared failover state
// machine: the pet Task or a channel-host Task.
func (s *Service) modelFailoverTask(ctx context.Context, task domain.Task) bool {
	if task.ID == petTaskID {
		return true
	}
	_, err := s.store.ChannelInstanceForTask(ctx, task.ID)
	return err == nil
}

// activeModelCooldowns returns the models cooling down at now. A read error
// yields no cooldown: failover then simply tries the next model.
func (s *Service) activeModelCooldowns(ctx context.Context, now time.Time) map[string]domain.ModelCooldown {
	rows, err := s.store.ModelCooldowns(ctx)
	if err != nil {
		return nil
	}
	active := make(map[string]domain.ModelCooldown, len(rows))
	for identity, row := range rows {
		if row.Active(now) {
			active[identity] = row
		}
	}
	return active
}

// recordModelCooldown writes or refreshes the cooldown of the model that just
// failed with an auth or rate-limit error. The cooldown ends at the account's
// quota reset time when AHA knows one, otherwise after a backoff that grows
// with consecutive failures.
func (s *Service) recordModelCooldown(ctx context.Context, snapshot domain.RuntimeConfigSnapshot, cause error, now time.Time) (domain.ModelCooldown, bool) {
	identity := s.snapshotFallbackIdentity(ctx, snapshot)
	if identity == "" || identity == "provider|" {
		return domain.ModelCooldown{}, false
	}
	failures := 1
	if previous, err := s.store.ModelCooldown(ctx, identity); err == nil &&
		now.Sub(previous.CooldownUntil) < modelCooldownStreakWindow {
		failures = previous.ConsecutiveFailures + 1
	}
	row := domain.ModelCooldown{
		ModelIdentity: identity, ModelSource: snapshot.ModelSource(), ModelID: snapshot.ModelID,
		CodexAccountID: snapshot.CodexAccountID, ClaudeAccountID: snapshot.ClaudeAccountID, AgyAccountID: snapshot.AgyAccountID,
		Reason: backend.FailoverReason(cause), ConsecutiveFailures: failures, UpdatedAt: now,
	}
	if model, err := s.store.Model(ctx, snapshot.ModelID); err == nil {
		row.ProviderID = model.ProviderID
		if row.ModelSource == "" {
			row.ModelSource = strings.TrimSpace(model.Source)
		}
	}
	if reset, ok := s.codexQuotaResetAfter(ctx, snapshot, now); ok {
		row.CooldownUntil, row.ResetSource = reset, domain.ModelCooldownResetQuota
	} else {
		row.CooldownUntil, row.ResetSource = now.Add(modelCooldownBackoff(failures)), domain.ModelCooldownResetBackoff
	}
	if err := s.store.UpsertModelCooldown(ctx, row); err != nil {
		log.Printf("record model cooldown %s: %v", identity, err)
		return domain.ModelCooldown{}, false
	}
	return row, true
}

func modelCooldownBackoff(failures int) time.Duration {
	backoff := modelCooldownBackoffBase
	for attempt := 1; attempt < failures && backoff < modelCooldownBackoffMax; attempt++ {
		backoff *= 2
	}
	if backoff > modelCooldownBackoffMax {
		backoff = modelCooldownBackoffMax
	}
	return backoff
}

// clearModelCooldownAfterSuccess ends the cooldown of a model that just
// completed a Turn: it works again, whatever the table said.
func (s *Service) clearModelCooldownAfterSuccess(ctx context.Context, snapshot domain.RuntimeConfigSnapshot) {
	identity := s.snapshotFallbackIdentity(ctx, snapshot)
	if identity == "" || identity == "provider|" {
		return
	}
	if _, err := s.store.ClearModelCooldown(ctx, identity); err != nil {
		log.Printf("clear model cooldown %s: %v", identity, err)
	}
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
		// rely on, so the short backoff applies.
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

// setTaskMainRuntime makes snapshot the Task's current main runtime, the one
// every later Round starts on. expectedID guards a concurrent owner edit: when
// the main Agent no longer runs on expectedID the owner's newer choice wins and
// nothing is written. An empty expectedID always writes. A running Turn keeps
// its own frozen snapshot; the change applies from the next Turn.
//
// insert is true when snapshot is not persisted yet.
func (s *Service) setTaskMainRuntime(ctx context.Context, taskID, expectedID string, snapshot domain.RuntimeConfigSnapshot, insert bool) (bool, error) {
	defer s.lockTaskRuntime(taskID)()
	agent, err := s.store.TaskAgent(ctx, taskID, "main")
	if err != nil {
		return false, err
	}
	if expectedID != "" && agent.RuntimeConfigSnapshotID != expectedID {
		return false, nil
	}
	if agent.RuntimeConfigSnapshotID == snapshot.ID {
		return false, nil
	}
	previous, err := s.store.RuntimeSnapshot(ctx, agent.RuntimeConfigSnapshotID)
	if err != nil {
		return false, err
	}
	var rotate []string
	if s.backendSessionShouldRotate(ctx, previous, snapshot) {
		rotate = append(rotate, "main")
	}
	if agents, listErr := s.store.ListTaskAgents(ctx, taskID); listErr == nil {
		for _, child := range agents {
			if child.AgentID == "main" || !child.InheritMain {
				continue
			}
			if childSnapshot, snapshotErr := s.store.RuntimeSnapshot(ctx, child.RuntimeConfigSnapshotID); snapshotErr == nil &&
				s.backendSessionShouldRotate(ctx, childSnapshot, snapshot) {
				rotate = append(rotate, child.AgentID)
			}
		}
	}
	now := s.now().UTC()
	if err := s.store.ApplyTaskAgentSnapshot(ctx, taskID, "main", agent.RuntimeConfigSnapshotID, snapshot, insert, false, rotate, now, ""); err != nil {
		if errors.Is(err, store.ErrRuntimeConfigChanged) {
			return false, nil
		}
		return false, err
	}
	s.emit(ctx, taskID, "agent", "main", "agent_config_updated", map[string]any{
		"agent_id": "main", "runtime_config_snapshot_id": snapshot.ID,
		"previous": summarizeRuntimeSnapshot(previous), "current": summarizeRuntimeSnapshot(snapshot),
	})
	return true, nil
}

// primarySnapshot builds the runtime of the configured primary (slot 0) on top
// of base, with the same proxy and effort rules channel creation uses.
func (s *Service) primarySnapshot(ctx context.Context, task domain.Task, base domain.RuntimeConfigSnapshot, plan failoverPlan) (domain.RuntimeConfigSnapshot, error) {
	if !plan.HasPrimary {
		return domain.RuntimeConfigSnapshot{}, sql.ErrNoRows
	}
	if s.snapshotMatchesFallback(base, plan.Primary) && !base.Fallback {
		return base, nil
	}
	options := runtimeSnapshotBuildOptions{MarkFallback: false, InheritBaseEffort: plan.ChannelRuntime == nil}
	if plan.ChannelRuntime != nil {
		if value, ok := plan.ChannelRuntime["proxy_enabled"].(bool); ok {
			options.ProxyOverride = &value
		} else if plan.Primary.ModelSource == domain.ModelSourceOfficial {
			// Match channel creation: an official runtime without an explicit
			// proxy switch inherits its account's proxy preference.
			if account, err := s.store.CodexAccount(ctx, plan.Primary.CodexAccountID); err == nil {
				value := account.ProxyEnabled
				options.ProxyOverride = &value
			}
		}
	}
	if task.ID == petTaskID {
		// The pet runs its primary with the fixed pet effort, never a
		// fallback's.
		options.InheritBaseEffort = false
		primary := plan.Primary
		if primary.ReasoningEffort == "" {
			primary.ReasoningEffort = petTaskReasoningEffort
		}
		return s.buildRuntimeSnapshot(ctx, task, base, primary, options)
	}
	return s.buildRuntimeSnapshot(ctx, task, base, plan.Primary, options)
}

// returnTaskToPrimary points the Task back at its configured primary when it
// currently runs on another model. It is used when the whole chain is
// unavailable, on a manual session reset and from the task page. expectedID
// has the same meaning as in setTaskMainRuntime.
//
// An agy primary is refused with errChannelGroupAgy for a channel group host
// whose next Turn runs in a business read-only Workspace; the Task keeps its
// current model.
func (s *Service) returnTaskToPrimary(ctx context.Context, task domain.Task, expectedID string) (domain.RuntimeConfigSnapshot, bool, error) {
	plan := s.failoverPlanFor(ctx, task)
	if !plan.HasPrimary {
		return domain.RuntimeConfigSnapshot{}, false, nil
	}
	if plan.Primary.Normalized().ModelSource == domain.ModelSourceAgyNative {
		if _, refused := s.channelGroupRefusesAgy(ctx, task); refused {
			return domain.RuntimeConfigSnapshot{}, false, errChannelGroupAgy
		}
	}
	agent, err := s.store.TaskAgent(ctx, task.ID, "main")
	if err != nil {
		return domain.RuntimeConfigSnapshot{}, false, err
	}
	if expectedID != "" && agent.RuntimeConfigSnapshotID != expectedID {
		return domain.RuntimeConfigSnapshot{}, false, nil
	}
	current, err := s.store.RuntimeSnapshot(ctx, agent.RuntimeConfigSnapshotID)
	if err != nil {
		return domain.RuntimeConfigSnapshot{}, false, err
	}
	if s.snapshotMatchesFallback(current, plan.Primary) {
		return current, false, nil
	}
	next, err := s.primarySnapshot(ctx, task, current, plan)
	if err != nil {
		return domain.RuntimeConfigSnapshot{}, false, err
	}
	if runtimeIsAgy(next) {
		if _, refused := s.channelGroupRefusesAgy(ctx, task); refused {
			return domain.RuntimeConfigSnapshot{}, false, errChannelGroupAgy
		}
	}
	changed, err := s.setTaskMainRuntime(ctx, task.ID, current.ID, next, false)
	return next, changed, err
}

// failoverChainStatus describes every configured model for the final failure
// of a Round whose chain is used up: which are cooling down and until when,
// and which already failed in this Round.
func (s *Service) failoverChainStatus(ctx context.Context, plan failoverPlan, attempted map[string]bool, cooling map[string]domain.ModelCooldown, now time.Time) string {
	parts := make([]string, 0, len(plan.Fallbacks)+1)
	for _, slot := range plan.slots() {
		name := "主模型"
		if !slot.Primary {
			name = fmt.Sprintf("备用 %d", slot.Ordinal)
		}
		label := s.fallbackLabel(ctx, slot.Item)
		state := "可用"
		if row, ok := cooling[slot.Identity]; ok {
			state = "冷却至 " + formatCooldownUntil(row.CooldownUntil, now)
			if attempted[slot.Identity] {
				state = "本 Round 已失败，" + state
			}
		} else if attempted[slot.Identity] {
			state = "本 Round 已失败"
		}
		parts = append(parts, fmt.Sprintf("%s「%s」%s", name, label, state))
	}
	return strings.Join(parts, "；")
}

func formatCooldownUntil(until, now time.Time) string {
	minutes := int(math.Ceil(until.Sub(now).Minutes()))
	if minutes < 1 {
		minutes = 1
	}
	return fmt.Sprintf("%s（约 %d 分钟后）", until.Local().Format("2006-01-02 15:04"), minutes)
}

func (s *Service) fallbackLabel(ctx context.Context, item domain.FallbackModel) string {
	item = item.Normalized()
	if item.ModelID != "" {
		if label := s.modelLabel(ctx, item.ModelID); label != "" && label != item.ModelID {
			return label
		}
	}
	return firstNonEmpty(item.WireModel, item.ModelID)
}

// noteTaskRuntimeChange records a short system note in the Task conversation
// when AHA moves the Task's current model for a reason other than a failover.
func (s *Service) noteTaskRuntimeChange(ctx context.Context, taskID, kind, summary string, payload map[string]any) {
	now := s.now().UTC()
	_, _ = s.store.AddConversationItem(ctx, domain.ConversationItem{
		ID: domain.NewID("conversation"), TaskID: taskID, AgentID: "aha", StreamAgentID: "main",
		FromAgentID: "aha", ToAgentID: "main", RouteKind: "model_failover",
		Category: "update", Kind: kind, Summary: summary, Payload: payload, CreatedAt: now,
	})
}

// taskChainSlot finds which configured slot the Task's current main runtime
// occupies. ok is false when it runs a model outside the chain.
func (s *Service) taskChainSlot(ctx context.Context, task domain.Task, plan failoverPlan) (chainSlot, domain.RuntimeConfigSnapshot, bool) {
	agent, err := s.store.TaskAgent(ctx, task.ID, "main")
	if err != nil {
		return chainSlot{}, domain.RuntimeConfigSnapshot{}, false
	}
	current, err := s.store.RuntimeSnapshot(ctx, agent.RuntimeConfigSnapshotID)
	if err != nil {
		return chainSlot{}, domain.RuntimeConfigSnapshot{}, false
	}
	for _, slot := range plan.slots() {
		if s.snapshotMatchesFallback(current, slot.Item) {
			return slot, current, true
		}
	}
	return chainSlot{}, current, false
}

// SyncChannelHostPrimary applies a changed channel primary model 0 to every
// active host Task of the instance: each one switches to the new primary from
// its next Turn, exactly like a manual model change on the Task page. A running
// Turn keeps its frozen runtime and is not interrupted. It returns how many
// Tasks were switched.
//
// A group host whose next Turn runs in a business read-only Workspace never
// switches to an agy primary: it keeps its current model and gets a note
// saying why. Channel settings refuse such a primary up front
// (channel.Service.UpdateInstance); this covers a race with a group's
// workspace change.
func (s *Service) SyncChannelHostPrimary(ctx context.Context, instance domain.ChannelInstance) int {
	if strings.TrimSpace(instance.HostProjectID) == "" {
		return 0
	}
	tasks, err := s.store.ListTasks(ctx, instance.HostProjectID)
	if err != nil {
		return 0
	}
	switched := 0
	for _, task := range tasks {
		if task.Status.Terminal() || task.ReadOnly {
			continue
		}
		plan := s.failoverPlanFor(ctx, task)
		if !plan.HasPrimary {
			continue
		}
		agent, err := s.store.TaskAgent(ctx, task.ID, "main")
		if err != nil {
			continue
		}
		current, err := s.store.RuntimeSnapshot(ctx, agent.RuntimeConfigSnapshotID)
		if err != nil || s.snapshotMatchesFallback(current, plan.Primary) {
			continue
		}
		next, err := s.primarySnapshot(ctx, task, current, plan)
		if err != nil {
			log.Printf("channel %s: apply new primary to task %s: %v", instance.ID, task.ID, err)
			continue
		}
		if runtimeIsAgy(next) {
			if workspaceLabel, refused := s.channelGroupRefusesAgy(ctx, task); refused {
				log.Printf("channel %s: task %s keeps its model; agy primary cannot run in group read-only workspace %q", instance.ID, task.ID, workspaceLabel)
				label, keep := s.modelLabel(ctx, next.ModelID), s.modelLabel(ctx, current.ModelID)
				s.noteTaskRuntimeChange(ctx, task.ID, "model_primary_refused",
					fmt.Sprintf("渠道默认主模型已改为 agy 模型「%s」，但该群使用只读业务工作区，agy 不能在其中运行，本任务继续使用「%s」", label, keep),
					map[string]any{"to_model_id": next.ModelID, "to_model_name": label, "kept_model_id": current.ModelID, "trigger": "channel_settings", "reason": "agy_in_group_read_only_workspace"})
				continue
			}
		}
		changed, err := s.setTaskMainRuntime(ctx, task.ID, current.ID, next, false)
		if err != nil || !changed {
			continue
		}
		switched++
		label := s.modelLabel(ctx, next.ModelID)
		s.noteTaskRuntimeChange(ctx, task.ID, "model_primary_changed",
			fmt.Sprintf("渠道默认主模型已改为「%s」，下一轮起使用", label),
			map[string]any{"to_model_id": next.ModelID, "to_model_name": label, "to_primary": true, "trigger": "channel_settings"})
	}
	return switched
}

// applyTaskModelSlot fills ModelSlot on the main Agent of a pet or
// channel-host Task. Other Tasks, finished or read-only Tasks (which never run
// another Turn from this device) and any read error leave it unset.
func (s *Service) applyTaskModelSlot(ctx context.Context, taskID string, agents []domain.TaskAgent, snapshots map[string]domain.RuntimeConfigSnapshot) {
	index := -1
	for i := range agents {
		if agents[i].AgentID == "main" {
			index = i
			break
		}
	}
	if index < 0 {
		return
	}
	task, err := s.store.Task(ctx, taskID)
	if err != nil || task.Status.Terminal() || task.ReadOnly || !s.modelFailoverTask(ctx, task) {
		return
	}
	plan := s.failoverPlanFor(ctx, task)
	slots := plan.slots()
	if len(slots) == 0 {
		return
	}
	current, ok := snapshots[agents[index].RuntimeConfigSnapshotID]
	if !ok {
		return
	}
	view := &domain.TaskModelSlot{Slot: -1}
	for _, slot := range slots {
		if s.snapshotMatchesFallback(current, slot.Item) {
			view.Slot = slot.Ordinal
			break
		}
	}
	if plan.HasPrimary {
		view.PrimaryName = s.fallbackLabel(ctx, plan.Primary)
		if row, cooling := s.activeModelCooldowns(ctx, s.now().UTC())[fallbackModelIdentity(plan.Primary)]; cooling {
			until := row.CooldownUntil
			view.PrimaryCoolingUntil = &until
		} else {
			view.CanReturnToPrimary = view.Slot != 0
			if view.CanReturnToPrimary && plan.Primary.Normalized().ModelSource == domain.ModelSourceAgyNative {
				if _, refused := s.channelGroupRefusesAgy(ctx, task); refused {
					view.CanReturnToPrimary = false
				}
			}
		}
	}
	agents[index].ModelSlot = view
}

// ErrPrimaryModelCooling rejects a manual return to a primary that is still
// cooling down.
var ErrPrimaryModelCooling = errors.New("主模型仍在冷却中，请稍后再切回")

// ReturnTaskToPrimaryModel is the task page's "back to primary" action for a
// pet or channel-host Task running on a fallback or a hand-picked model. The
// primary applies from the next Turn; a running Turn is not interrupted.
func (s *Service) ReturnTaskToPrimaryModel(ctx context.Context, taskID string) ([]domain.TaskAgent, error) {
	task, err := s.store.Task(ctx, taskID)
	if err != nil {
		return nil, err
	}
	if task.ReadOnly {
		return nil, codedErrorf(ErrCodeTaskReadOnly, http.StatusForbidden, "只读 Task 不能切换模型")
	}
	if !s.modelFailoverTask(ctx, task) {
		return nil, codedErrorf("model_failover_unsupported", http.StatusBadRequest, "只有宠物和渠道宿主 Task 支持切回主模型")
	}
	plan := s.failoverPlanFor(ctx, task)
	if !plan.HasPrimary {
		return nil, codedErrorf("primary_model_missing", http.StatusConflict, "没有配置可切回的主模型")
	}
	if _, cooling := s.activeModelCooldowns(ctx, s.now().UTC())[fallbackModelIdentity(plan.Primary)]; cooling {
		return nil, codedErrorf("primary_model_cooling", http.StatusConflict, "%s", ErrPrimaryModelCooling.Error())
	}
	next, changed, err := s.returnTaskToPrimary(ctx, task, "")
	if errors.Is(err, errChannelGroupAgy) {
		return nil, codedErrorf("channel_group_runtime_incompatible", http.StatusConflict,
			"主模型是 agy 模型，不能在群聊只读业务工作区里运行；请在渠道设置换用其他主模型，或把该群的只读工作区改为「无」")
	}
	if err != nil {
		return nil, wrapModelSelectionError(err)
	}
	if changed {
		label := s.modelLabel(ctx, next.ModelID)
		s.noteTaskRuntimeChange(ctx, taskID, "model_return_primary",
			fmt.Sprintf("已按主人操作切回主模型「%s」，下一轮起使用", label),
			map[string]any{"to_model_id": next.ModelID, "to_model_name": label, "to_primary": true, "trigger": "owner"})
	}
	return s.TaskAgents(ctx, taskID)
}
