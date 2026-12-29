package app

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/ChinaKai/AHA2/internal/agentapi"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/prompt"
	"github.com/ChinaKai/AHA2/internal/store"
)

type UpdateAgentConfigInput struct {
	Backend             string
	ModelSource         string
	ModelID             string
	WireModel           string
	CodexAccountID      string
	AgyAccountID        *string
	ClaudeAccountID     *string
	AccountMode         string
	ReasoningEffort     string
	StreamIdleTimeoutMS *int
	StreamMaxRetries    *int
	Filesystem          string
	Approval            string
	ProxyEnabled        *bool
	FastMode            *bool
	InheritMain         *bool
	subModelOnly        bool
}

// AgentRuntimeConfigSummary is the non-secret runtime identity used in audit
// records. It deliberately contains no environment values or credential refs.
type AgentRuntimeConfigSummary struct {
	Backend         string `json:"backend,omitempty"`
	ModelSource     string `json:"model_source,omitempty"`
	ModelID         string `json:"model_id,omitempty"`
	WireModel       string `json:"wire_model,omitempty"`
	CodexAccountID  string `json:"codex_account_id,omitempty"`
	AgyAccountID    string `json:"agy_account_id,omitempty"`
	ClaudeAccountID string `json:"claude_account_id,omitempty"`
	AccountMode     string `json:"account_mode,omitempty"`
	ReasoningEffort string `json:"reasoning_effort,omitempty"`
	FastMode        *bool  `json:"fast_mode,omitempty"`
}

// AgentConfigUpdateResult tells callers whether the request actually persisted
// a new runtime. An update that matches the current configuration returns
// Changed=false and Status="unchanged" instead of pretending to write.
type AgentConfigUpdateResult struct {
	Agent    domain.TaskAgent
	Status   string
	Changed  bool
	Previous AgentRuntimeConfigSummary
	Current  AgentRuntimeConfigSummary
}

func summarizeRuntimeSnapshot(snapshot domain.RuntimeConfigSnapshot) AgentRuntimeConfigSummary {
	return AgentRuntimeConfigSummary{
		Backend:        snapshot.Backend,
		ModelSource:    snapshot.ModelSource(),
		ModelID:        snapshot.ModelID,
		WireModel:      snapshot.WireModel,
		CodexAccountID: snapshot.CodexAccountID,
		AgyAccountID:   snapshot.AgyAccountID, ClaudeAccountID: snapshot.ClaudeAccountID,
		AccountMode: snapshot.AccountMode,
	}
}

func (s *Service) CompactAgentSession(ctx context.Context, taskID, agentID string) (domain.BackendSession, error) {
	return s.rotateAgentSession(ctx, taskID, agentID, true)
}

func (s *Service) ResetAgentSession(ctx context.Context, taskID, agentID string) (domain.BackendSession, error) {
	return s.rotateAgentSession(ctx, taskID, agentID, false)
}

func (s *Service) rotateAgentSession(
	ctx context.Context,
	taskID string,
	agentID string,
	compact bool,
) (domain.BackendSession, error) {
	if _, err := s.store.TaskAgent(ctx, taskID, agentID); err != nil {
		return domain.BackendSession{}, err
	}
	if _, err := s.store.ActiveTurnForAgent(ctx, taskID, agentID); err == nil {
		return domain.BackendSession{}, store.ErrActiveTurn
	} else if !errors.Is(err, sql.ErrNoRows) {
		return domain.BackendSession{}, err
	}
	now := s.now().UTC()
	status := "reset"
	var handoff *domain.AgentSessionHandoff
	if compact {
		status = "compacted"
		handoff = &domain.AgentSessionHandoff{
			ID: domain.NewID("handoff"), TaskID: taskID, AgentID: agentID, Mode: "compact",
			Summary: "compact", Status: "pending", CreatedAt: now,
		}
	}
	session, err := s.store.RotateAgentBackendSession(ctx, taskID, agentID, status, handoff)
	if err != nil {
		return domain.BackendSession{}, err
	}
	kind := "backend_session_reset"
	summary := fmt.Sprintf("AHA 已重置 %s 的 Backend Session", agentID)
	if compact {
		kind = "backend_session_compacted"
		summary = fmt.Sprintf("AHA 已压缩并重置 %s 的 Backend Session", agentID)
	}
	_, _ = s.store.AddConversationItem(ctx, domain.ConversationItem{
		ID: domain.NewID("conversation"), TaskID: taskID, AgentID: "aha", StreamAgentID: agentID,
		FromAgentID: "aha", ToAgentID: agentID, RouteKind: "session_control",
		Category: "update", Kind: kind, Summary: summary,
		Payload: map[string]any{"old_backend_session_id": session.ID, "mode": status}, CreatedAt: now,
	})
	s.emit(ctx, taskID, "backend_session", session.ID, kind, map[string]any{
		"agent_id": agentID, "old_backend_session_id": session.ID, "mode": status,
	})
	if !compact && agentID == "main" {
		s.returnToPrimaryOnSessionReset(ctx, taskID)
	}
	s.retryPetNotesAfterRecovery(ctx, taskID, agentID)
	return session, nil
}

// returnToPrimaryOnSessionReset moves a pet or channel-host Task that is still
// on a fallback back to its primary when the owner resets the session and the
// primary is not cooling down. The reset already drops the warm session, so
// switching costs nothing extra and the Task is not forgotten on a fallback.
func (s *Service) returnToPrimaryOnSessionReset(ctx context.Context, taskID string) {
	task, err := s.store.Task(ctx, taskID)
	if err != nil || !s.modelFailoverTask(ctx, task) {
		return
	}
	plan := s.failoverPlanFor(ctx, task)
	if !plan.HasPrimary {
		return
	}
	if _, cooling := s.activeModelCooldowns(ctx, s.now().UTC())[fallbackModelIdentity(plan.Primary)]; cooling {
		return
	}
	// Only a fallback slot returns. A model the owner picked by hand outside
	// the chain stays: the reset is about the session, not that choice.
	slot, current, ok := s.taskChainSlot(ctx, task, plan)
	if !ok || slot.Primary {
		return
	}
	next, changed, err := s.returnTaskToPrimary(ctx, task, current.ID)
	if err != nil {
		log.Printf("task %s: return to primary on session reset: %v", taskID, err)
		return
	}
	if changed {
		label := s.modelLabel(ctx, next.ModelID)
		s.noteTaskRuntimeChange(ctx, taskID, "model_return_primary",
			fmt.Sprintf("重置会话时主模型「%s」已不在冷却期，已切回主模型", label),
			map[string]any{"to_model_id": next.ModelID, "to_model_name": label, "to_primary": true, "trigger": "session_reset"})
	}
}

func (s *Service) ResumePending(ctx context.Context) error {
	s.resumeChannelProjections(ctx)
	s.resumeTurnReplies(ctx)
	roundsToClose, err := s.store.RoundsReadyToClose(ctx)
	if err != nil {
		return err
	}
	s.petWorkStage("resume-scan")
	for _, round := range roundsToClose {
		s.settleRoundWithOwnership(ctx, round.TaskID, round.ID, true)
	}
	s.settleMu.Lock()
	s.roundRecoveryDone = true
	s.settleMu.Unlock()
	s.resumeRoundStatuses(ctx)
	agents, err := s.store.AllPendingAgents(ctx)
	if err != nil {
		return err
	}
	// Backfill results for child Turns that ended before the service stopped.
	// This must run before pending Agents start so a resumed main Turn can
	// finalize old batches instead of racing their recovery.
	s.reconcileInterruptedCollaboration(ctx)
	for _, agent := range agents {
		if _, _, err := s.scheduleAgent(ctx, agent.TaskID, agent.AgentID); err != nil {
			// One inconsistent pending Inbox item must never keep the service
			// from starting. Record it and leave it for a later attempt.
			log.Printf("resume pending agent inbox %s/%s: %v", agent.TaskID, agent.AgentID, err)
		}
	}
	rounds, err := s.store.RoundsWithConsumedCollaboration(ctx)
	if err != nil {
		return err
	}
	for _, round := range rounds {
		s.settleRoundWithOwnership(ctx, round.TaskID, round.ID, true)
	}
	batches, err := s.store.OpenCollaborationBatchIDs(ctx)
	if err != nil {
		return err
	}
	for _, batchID := range batches {
		s.maybeScheduleCollaborationFallback(ctx, batchID)
	}
	return nil
}

func validateCollaborationMode(value string) (string, error) {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "" {
		return "auto", nil
	}
	if value != "single" && value != "auto" {
		return "", fmt.Errorf("collaboration_mode must be single or auto")
	}
	return value, nil
}

func (s *Service) TaskAgents(ctx context.Context, taskID string) ([]domain.TaskAgent, error) {
	agents, err := s.store.ListTaskAgents(ctx, taskID)
	if err != nil {
		return nil, err
	}
	// The detail page resolves this list on every load and every fallback
	// refresh. Load the snapshots once for the whole list instead of once per
	// Agent; a Task with sub-Agents used to issue one query per Agent.
	snapshotIDs := make([]string, 0, len(agents))
	seenSnapshot := map[string]bool{}
	for _, agent := range agents {
		if agent.RuntimeConfigSnapshotID != "" && !seenSnapshot[agent.RuntimeConfigSnapshotID] {
			seenSnapshot[agent.RuntimeConfigSnapshotID] = true
			snapshotIDs = append(snapshotIDs, agent.RuntimeConfigSnapshotID)
		}
	}
	snapshots, err := s.store.RuntimeSnapshotsByIDs(ctx, snapshotIDs)
	if err != nil {
		// The previous per-Agent lookup treated an unreadable snapshot as that
		// Agent having none; keep the list usable instead of failing the detail.
		snapshots = map[string]domain.RuntimeConfigSnapshot{}
	}
	models := map[string]domain.Model{}
	unavailableModels := map[string]string{}
	codexAccounts := map[string]string{}
	agyAccountNames := map[string]string{}
	claudeAccountNames := map[string]string{}
	for index := range agents {
		agents[index].RuntimeConfigValid = false
		snapshot, ok := snapshots[agents[index].RuntimeConfigSnapshotID]
		if !ok {
			agents[index].RuntimeConfigError = "运行配置不存在，请重新配置 Agent"
			continue
		}
		agents[index].Backend = snapshot.Backend
		agents[index].ModelSource = snapshot.ModelSource()
		agents[index].ModelID = snapshot.ModelID
		agents[index].WireModel = snapshot.WireModel
		agents[index].CodexAccountID = snapshot.CodexAccountID
		agents[index].AgyAccountID = snapshot.AgyAccountID
		agents[index].ClaudeAccountID = snapshot.ClaudeAccountID
		if id := snapshot.AgyAccountID; id != "" {
			name, loaded := agyAccountNames[id]
			if !loaded {
				// Historical Agents keep the account name after a soft delete;
				// store.AgyAccount deliberately returns deleted rows.
				if account, err := s.store.AgyAccount(ctx, id); err == nil {
					name = emptyAs(account.Label, account.Email)
				}
				agyAccountNames[id] = name
			}
			agents[index].AgyAccountName = name
		}
		if id := snapshot.ClaudeAccountID; id != "" {
			name, loaded := claudeAccountNames[id]
			if !loaded {
				if account, err := s.store.ClaudeAccount(ctx, id); err == nil {
					name = emptyAs(account.Label, account.Email)
				}
				claudeAccountNames[id] = name
			}
			agents[index].ClaudeAccountName = name
		}
		agents[index].AccountMode = snapshot.AccountMode
		agents[index].ReasoningEffort = snapshot.ReasoningEffort
		agents[index].StreamIdleTimeoutMS = snapshot.StreamIdleTimeoutMS
		agents[index].StreamMaxRetries = snapshot.StreamMaxRetries
		agents[index].Filesystem, agents[index].Approval = parsePermissionsJSON(snapshot.PermissionsJSON)
		agents[index].ProxyEnabled = snapshot.ProxyEnabled
		agents[index].FastMode = snapshot.FastMode
		model, unavailable := s.cachedRuntimeSnapshotAvailability(ctx, snapshot, models, unavailableModels, codexAccounts)
		if unavailable != "" {
			agents[index].RuntimeConfigError = unavailable + "，请修改模型配置"
			continue
		}
		agents[index].ModelName = model.DisplayName
		agents[index].RuntimeConfigValid = true
	}
	s.applyTaskModelSlot(ctx, taskID, agents, snapshots)
	return agents, nil
}

// cachedRuntimeSnapshotAvailability is runtimeSnapshotAvailability with the
// lookups memoized across one TaskAgents response. Child Agents that inherit
// the main Agent share both snapshot and model, so the same rows were being
// fetched once per Agent.
func (s *Service) cachedRuntimeSnapshotAvailability(
	ctx context.Context,
	snapshot domain.RuntimeConfigSnapshot,
	models map[string]domain.Model,
	unavailableModels map[string]string,
	codexAccounts map[string]string,
) (domain.Model, string) {
	if unavailable, ok := unavailableModels[snapshot.ModelID]; ok {
		return domain.Model{}, unavailable
	}
	model, ok := models[snapshot.ModelID]
	if !ok {
		loaded, err := s.store.Model(ctx, snapshot.ModelID)
		if err != nil {
			unavailableModels[snapshot.ModelID] = "模型已删除"
			return domain.Model{}, "模型已删除"
		}
		models[snapshot.ModelID] = loaded
		model = loaded
	}
	if snapshot.CodexAccountID != "" {
		if unavailable, ok := codexAccounts[snapshot.CodexAccountID]; ok {
			if unavailable != "" {
				return domain.Model{}, unavailable
			}
			return model, ""
		}
		if _, err := s.store.CodexAccount(ctx, snapshot.CodexAccountID); err != nil {
			codexAccounts[snapshot.CodexAccountID] = "Codex 账号已删除"
			return domain.Model{}, "Codex 账号已删除"
		}
		codexAccounts[snapshot.CodexAccountID] = ""
	}
	if snapshot.AgyAccountID != "" && s.agyAccountAvailable(ctx, snapshot.AgyAccountID) != nil {
		return domain.Model{}, "agy 账号凭据不可用"
	}
	if snapshot.ClaudeAccountID != "" && s.claudeAccountAvailable(ctx, snapshot.ClaudeAccountID) != nil {
		return domain.Model{}, "Claude 账号凭据不可用"
	}
	return model, ""
}

// runtimeSnapshotAvailability identifies the two resources that can be removed
// while preserving a historical Task snapshot: its model and its Codex account.
// A missing account must invalidate the Agent even though the account's synthetic
// model row may still be shared by another account.
func (s *Service) runtimeSnapshotAvailability(ctx context.Context, snapshot domain.RuntimeConfigSnapshot) (domain.Model, string) {
	model, err := s.store.Model(ctx, snapshot.ModelID)
	if err != nil {
		return domain.Model{}, "模型已删除"
	}
	if snapshot.CodexAccountID != "" {
		if _, err := s.store.CodexAccount(ctx, snapshot.CodexAccountID); err != nil {
			return domain.Model{}, "Codex 账号已删除"
		}
	}
	if snapshot.AgyAccountID != "" && s.agyAccountAvailable(ctx, snapshot.AgyAccountID) != nil {
		return domain.Model{}, "agy 账号凭据不可用"
	}
	if snapshot.ClaudeAccountID != "" && s.claudeAccountAvailable(ctx, snapshot.ClaudeAccountID) != nil {
		return domain.Model{}, "Claude 账号凭据不可用"
	}
	return model, ""
}

// lockTaskRuntime holds the Task's runtime-config lock; call the returned
// function to release it.
func (s *Service) lockTaskRuntime(taskID string) func() {
	value, _ := s.taskRuntimeLocks.LoadOrStore(strings.TrimSpace(taskID), &sync.Mutex{})
	mu := value.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

func (s *Service) UpdateTaskCollaboration(ctx context.Context, taskID, mode string, maxAgents int) (domain.Task, error) {
	defer s.lockTaskRuntime(taskID)()
	task, err := s.store.Task(ctx, taskID)
	if err != nil {
		return domain.Task{}, err
	}
	mode, err = validateCollaborationMode(mode)
	if err != nil {
		return domain.Task{}, err
	}
	if maxAgents < 1 {
		return domain.Task{}, fmt.Errorf("max_agents must be at least 1")
	}
	count, err := s.store.TaskAgentCount(ctx, taskID)
	if err != nil {
		return domain.Task{}, err
	}
	if maxAgents < count {
		return domain.Task{}, fmt.Errorf("max_agents cannot be lower than the current agent count")
	}
	if hook := s.taskCollaborationCheckHook; hook != nil {
		hook()
	}
	now := s.now().UTC()
	if err := s.store.UpdateTaskCollaboration(ctx, taskID, mode, maxAgents, timeString(now)); err != nil {
		// The store re-counts inside its write transaction; a creation that
		// committed after the check above keeps the same explicit rejection.
		if errors.Is(err, store.ErrTaskAgentLimitBelowCount) {
			return domain.Task{}, fmt.Errorf("max_agents cannot be lower than the current agent count")
		}
		return domain.Task{}, err
	}
	task.CollaborationMode = mode
	task.MaxAgents = maxAgents
	task.UpdatedAt = now
	s.emit(ctx, taskID, "task", taskID, "task_collaboration_updated", map[string]any{
		"collaboration_mode": mode, "max_agents": maxAgents,
	})
	return task, nil
}

func (s *Service) UpdateAgentConfig(
	ctx context.Context,
	taskID string,
	agentID string,
	input UpdateAgentConfigInput,
) (domain.TaskAgent, error) {
	result, err := s.ApplyAgentConfig(ctx, taskID, agentID, input)
	return result.Agent, err
}

// ApplyAgentConfig is UpdateAgentConfig with an explicit outcome. A request that
// resolves to the Agent's current runtime is reported as unchanged and writes
// nothing; every rejected combination returns a CodedError.
func (s *Service) ApplyAgentConfig(
	ctx context.Context,
	taskID string,
	agentID string,
	input UpdateAgentConfigInput,
) (AgentConfigUpdateResult, error) {
	defer s.lockTaskRuntime(taskID)()
	task, err := s.store.Task(ctx, taskID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return AgentConfigUpdateResult{}, codedErrorf(ErrCodeTaskNotFound, http.StatusNotFound, "Task 不存在")
		}
		return AgentConfigUpdateResult{}, err
	}
	agent, err := s.store.TaskAgent(ctx, taskID, agentID)
	if err != nil {
		return AgentConfigUpdateResult{}, codedErrorf(ErrCodeAgentNotFound, http.StatusNotFound, "Agent 不存在")
	}
	if input.subModelOnly {
		if agentID == "main" || agent.Role != "sub" {
			return AgentConfigUpdateResult{}, codedErrorf(ErrCodeAgentRoleInvalid, http.StatusBadRequest, "只能修改已有的子 Agent")
		}
		if _, err := s.store.ActiveTurnForAgent(ctx, taskID, agentID); err == nil {
			return AgentConfigUpdateResult{}, agentConfigActiveTurnError()
		} else if !errors.Is(err, sql.ErrNoRows) {
			return AgentConfigUpdateResult{}, err
		}
	}
	now := s.now().UTC()
	inheritMain := false
	var previousSnapshot domain.RuntimeConfigSnapshot
	var snapshot domain.RuntimeConfigSnapshot
	var mainSnapshot domain.RuntimeConfigSnapshot
	if input.subModelOnly || (agentID != "main" && input.InheritMain != nil && *input.InheritMain) {
		mainAgent, mainErr := s.store.TaskAgent(ctx, taskID, "main")
		if mainErr != nil {
			return AgentConfigUpdateResult{}, mainErr
		}
		mainSnapshot, err = s.store.RuntimeSnapshot(ctx, mainAgent.RuntimeConfigSnapshotID)
		if err != nil {
			return AgentConfigUpdateResult{}, err
		}
	}
	inheritedSnapshots := map[string]domain.RuntimeConfigSnapshot{}
	if agentID == "main" {
		if agents, listErr := s.store.ListTaskAgents(ctx, taskID); listErr == nil {
			for _, child := range agents {
				if child.AgentID == "main" || !child.InheritMain {
					continue
				}
				if childSnapshot, snapshotErr := s.store.RuntimeSnapshot(ctx, child.RuntimeConfigSnapshotID); snapshotErr == nil {
					inheritedSnapshots[child.AgentID] = childSnapshot
				}
			}
		}
	}
	unchanged := false
	if agentID != "main" && input.InheritMain != nil && *input.InheritMain {
		if input.AccountMode != "" || input.CodexAccountID != "" || input.AgyAccountID != nil || input.ClaudeAccountID != nil {
			return AgentConfigUpdateResult{}, wrapModelSelectionError(fmt.Errorf("inherit_main cannot specify an account selection"))
		}
		previousSnapshot, err = s.store.RuntimeSnapshot(ctx, agent.RuntimeConfigSnapshotID)
		if err != nil {
			return AgentConfigUpdateResult{}, err
		}
		snapshot = mainSnapshot
		inheritMain = true
		unchanged = agent.InheritMain && agent.RuntimeConfigSnapshotID == snapshot.ID
	} else {
		base, baseErr := s.store.RuntimeSnapshot(ctx, agent.RuntimeConfigSnapshotID)
		if baseErr != nil {
			return AgentConfigUpdateResult{}, baseErr
		}
		previousSnapshot = base
		snapshot, err = s.deriveRuntimeSnapshot(ctx, task, base, input)
		if err == nil {
			configUnchanged := runtimeConfigEquivalent(base, snapshot)
			if configUnchanged {
				snapshot = base
			}
			// The snapshot identity and the inheritance edge are separate
			// state. A child Agent detaching from Main (inherit_main=false) with
			// an unchanged snapshot must still persist the detach; otherwise
			// the next Main update keeps overwriting it.
			unchanged = configUnchanged && !agent.InheritMain
		}
	}
	if err != nil {
		return AgentConfigUpdateResult{}, err
	}
	result := AgentConfigUpdateResult{
		Status: "updated", Changed: true,
		Previous: summarizeRuntimeSnapshot(previousSnapshot),
		Current:  summarizeRuntimeSnapshot(snapshot),
	}
	var expectedMainSnapshotID string
	if input.subModelOnly {
		if err := validateSubModelConfig(mainSnapshot, previousSnapshot, snapshot); err != nil {
			return AgentConfigUpdateResult{}, err
		}
		expectedMainSnapshotID = mainSnapshot.ID
		result.Previous.ReasoningEffort, result.Previous.FastMode = previousSnapshot.ReasoningEffort, &previousSnapshot.FastMode
		result.Current.ReasoningEffort, result.Current.FastMode = snapshot.ReasoningEffort, &snapshot.FastMode
	}
	if unchanged {
		result.Status, result.Changed = "unchanged", false
		return s.finishAgentConfigResult(ctx, taskID, agentID, result, now)
	}
	var rotateAgents []string
	if s.backendSessionShouldRotate(ctx, previousSnapshot, snapshot) {
		rotateAgents = append(rotateAgents, agentID)
	}
	for id, childSnapshot := range inheritedSnapshots {
		if s.backendSessionShouldRotate(ctx, childSnapshot, snapshot) {
			rotateAgents = append(rotateAgents, id)
		}
	}
	insert := !inheritMain && snapshot.ID != previousSnapshot.ID
	if err := s.store.ApplyTaskAgentSnapshot(ctx, taskID, agentID, previousSnapshot.ID, snapshot, insert, inheritMain, rotateAgents, now, expectedMainSnapshotID); err != nil {
		if errors.Is(err, store.ErrActiveTurn) {
			return AgentConfigUpdateResult{}, agentConfigActiveTurnError()
		}
		if errors.Is(err, store.ErrRuntimeConfigChanged) {
			err = codedErrorf("runtime_config_changed", http.StatusConflict, "运行配置已更新，请刷新后重试")
		}
		return AgentConfigUpdateResult{}, err
	}
	s.retryPetNotesAfterRecovery(ctx, taskID, agentID)
	agents, err := s.TaskAgents(ctx, taskID)
	if err != nil {
		return AgentConfigUpdateResult{}, err
	}
	for _, item := range agents {
		if item.AgentID == agentID {
			s.recordAgentConfigUpdate(ctx, item, result.Previous, now)
			s.emit(ctx, taskID, "agent", agentID, "agent_config_updated", map[string]any{
				"agent_id": agentID, "runtime_config_snapshot_id": snapshot.ID, "inherit_main": inheritMain,
				"previous": result.Previous, "current": result.Current,
			})
			result.Agent = item
			return result, nil
		}
	}
	return AgentConfigUpdateResult{}, sql.ErrNoRows
}

func agentConfigActiveTurnError() error {
	return codedErrorf(ErrCodeAgentTurnActive, http.StatusConflict, "请等该子 Agent 的活动 Turn 结束后重试")
}

func validateSubModelConfig(main, previous, next domain.RuntimeConfigSnapshot) error {
	if !runtimeWithinMain(main, next) {
		return codedErrorf(ErrCodeAgentRuntimeExceedsMain, http.StatusForbidden, "子 Agent 的权限超出 Main 的上限")
	}
	previousFilesystem, previousApproval := parsePermissionsJSON(previous.PermissionsJSON)
	nextFilesystem, nextApproval := parsePermissionsJSON(next.PermissionsJSON)
	if previousFilesystem != nextFilesystem || previousApproval != nextApproval ||
		previous.ProxyEnabled != next.ProxyEnabled || previous.WorkspaceID != next.WorkspaceID ||
		previous.StreamIdleTimeoutMS != next.StreamIdleTimeoutMS || previous.StreamMaxRetries != next.StreamMaxRetries {
		return codedErrorf(ErrCodeAgentConfigForbidden, http.StatusBadRequest, "子 Agent 模型编辑不能更改权限、代理、工作区或流设置")
	}
	return nil
}

func (s *Service) finishAgentConfigResult(
	ctx context.Context, taskID, agentID string, result AgentConfigUpdateResult, now time.Time,
) (AgentConfigUpdateResult, error) {
	agents, err := s.TaskAgents(ctx, taskID)
	if err != nil {
		return AgentConfigUpdateResult{}, err
	}
	for _, item := range agents {
		if item.AgentID == agentID {
			result.Agent = item
			return result, nil
		}
	}
	return AgentConfigUpdateResult{}, sql.ErrNoRows
}

// runtimeConfigEquivalent compares the parts of a snapshot that describe the
// selected runtime. It intentionally ignores IDs and CreatedAt so a repeated
// identical request is recognized as a no-op instead of minting a new snapshot.
func runtimeConfigEquivalent(previous, next domain.RuntimeConfigSnapshot) bool {
	return previous.WorkspaceID == next.WorkspaceID &&
		previous.Backend == next.Backend &&
		previous.ModelID == next.ModelID &&
		previous.WireModel == next.WireModel &&
		previous.EnvGroupID == next.EnvGroupID &&
		previous.EnvGroupRevision == next.EnvGroupRevision &&
		previous.CodexAccountID == next.CodexAccountID &&
		previous.AgyAccountID == next.AgyAccountID &&
		previous.ClaudeAccountID == next.ClaudeAccountID &&
		previous.AccountMode == next.AccountMode &&
		previous.ReasoningEffort == next.ReasoningEffort &&
		previous.StreamIdleTimeoutMS == next.StreamIdleTimeoutMS &&
		previous.StreamMaxRetries == next.StreamMaxRetries &&
		previous.ProxyEnabled == next.ProxyEnabled &&
		previous.FastMode == next.FastMode &&
		previous.PermissionsJSON == next.PermissionsJSON
}

func backendSessionIdentityChanged(previous, next domain.RuntimeConfigSnapshot) bool {
	return previous.WorkspaceID != next.WorkspaceID ||
		previous.Backend != next.Backend ||
		previous.ModelID != next.ModelID ||
		previous.WireModel != next.WireModel ||
		previous.EnvGroupID != next.EnvGroupID ||
		previous.EnvGroupRevision != next.EnvGroupRevision ||
		previous.CodexAccountID != next.CodexAccountID ||
		previous.AgyAccountID != next.AgyAccountID ||
		previous.ClaudeAccountID != next.ClaudeAccountID ||
		previous.AccountMode != next.AccountMode
}

func (s *Service) backendSessionShouldRotate(ctx context.Context, previous, next domain.RuntimeConfigSnapshot) bool {
	if previous.Backend != "dsh" || next.Backend != "dsh" {
		return backendSessionIdentityChanged(previous, next)
	}
	if previous.WorkspaceID != next.WorkspaceID || previous.CodexAccountID != next.CodexAccountID {
		return true
	}
	return !s.dshSnapshotsShareSessionDomain(ctx, previous, next)
}

func (s *Service) recordAgentConfigUpdate(
	ctx context.Context, agent domain.TaskAgent, previous AgentRuntimeConfigSummary, now time.Time,
) {
	modelName := agent.ModelName
	if agent.ModelSource == domain.ModelSourceOfficial || agent.ModelSource == domain.ModelSourceClaudeNative ||
		agent.ModelSource == domain.ModelSourceAgyNative || modelName == "" {
		modelName = agent.WireModel
	}
	accountName := ""
	if agent.CodexAccountID != "" {
		if account, err := s.store.CodexAccount(ctx, agent.CodexAccountID); err == nil {
			accountName = account.Label
			if accountName == "" {
				accountName = account.Email
			}
			if accountName == "" {
				accountName = account.AccountID
			}
		}
	}
	agyAccountName := ""
	if agent.AgyAccountID != "" {
		if account, err := s.store.AgyAccount(ctx, agent.AgyAccountID); err == nil {
			agyAccountName = emptyAs(account.Label, account.Email)
		}
	}
	claudeAccountName := ""
	if agent.ClaudeAccountID != "" {
		if account, err := s.store.ClaudeAccount(ctx, agent.ClaudeAccountID); err == nil {
			claudeAccountName = account.Label
		}
	}
	source := "Env"
	if agent.ModelSource == domain.ModelSourceOfficial {
		source = "Official"
	} else if agent.ModelSource == domain.ModelSourceClaudeNative {
		source = "Official"
	} else if agent.ModelSource == domain.ModelSourceAgyNative {
		source = "Antigravity CLI"
	}
	summary := fmt.Sprintf("%s 配置已更新：%s · %s · %s", agent.AgentID, agent.Backend, source, modelName)
	if agent.InheritMain {
		summary = fmt.Sprintf("%s 配置已更新：继承 Main", agent.AgentID)
	}
	_, _ = s.store.AddConversationItem(ctx, domain.ConversationItem{
		ID: domain.NewID("conversation"), TaskID: agent.TaskID, AgentID: "aha", StreamAgentID: agent.AgentID,
		FromAgentID: "aha", ToAgentID: agent.AgentID, RouteKind: "config_update",
		Category: "update", Kind: "agent_config_updated", Summary: summary,
		Payload: map[string]any{
			"task_id": agent.TaskID, "agent_id": agent.AgentID, "backend": agent.Backend,
			"model_source": agent.ModelSource, "model_id": agent.ModelID, "model_name": modelName,
			"wire_model": agent.WireModel, "codex_account_id": agent.CodexAccountID, "agy_account_id": agent.AgyAccountID, "claude_account_id": agent.ClaudeAccountID,
			"codex_account_name": accountName, "agy_account_name": agyAccountName, "claude_account_name": claudeAccountName,
			"previous_backend": previous.Backend, "previous_model_source": previous.ModelSource,
			"previous_model_id": previous.ModelID, "previous_wire_model": previous.WireModel,
			"previous_codex_account_id": previous.CodexAccountID, "previous_agy_account_id": previous.AgyAccountID, "previous_claude_account_id": previous.ClaudeAccountID,
			"reasoning_effort": agent.ReasoningEffort, "filesystem": agent.Filesystem,
			"stream_idle_timeout_ms": agent.StreamIdleTimeoutMS, "stream_max_retries": agent.StreamMaxRetries,
			"approval": agent.Approval, "proxy_enabled": agent.ProxyEnabled, "inherit_main": agent.InheritMain,
			"fast_mode": agent.FastMode,
		},
		CreatedAt: now,
	})
}

// deriveModelSelection normalizes a requested model choice against the model
// catalog and fills in the runtime-selection fields. When the caller does not
// name a source, the catalog entry decides, so a managed model (official or
// claude_native) chosen by id is never silently treated as a provider model.
// base carries the previous snapshot for edits that do not restate a value;
// Task creation paths pass the zero snapshot. It is shared by agent-config
// edits and the pet code-review creator so both resolve sources the same way.
func (s *Service) deriveModelSelection(
	ctx context.Context,
	requestedSource, modelID, backend, wireModel, accountID, accountMode string,
	base domain.RuntimeConfigSnapshot,
) (runtimeSelectionInput, error) {
	requestedSource, ok := domain.NormalizeModelSource(requestedSource)
	if !ok {
		return runtimeSelectionInput{}, codedErrorf(
			ErrCodeModelSourceInvalid, http.StatusBadRequest,
			"model_source 必须是 provider、official、claude_native 或 agy_native（也接受 env、codex_official）",
		)
	}
	baseSource := base.ModelSource()

	modelID = strings.TrimSpace(modelID)
	var selectedModel domain.Model
	modelFound := false
	loadModel := func() error {
		model, err := s.store.Model(ctx, modelID)
		if err != nil {
			return codedErrorf(ErrCodeModelNotFound, http.StatusBadRequest, "模型 %q 不存在或已删除", modelID)
		}
		if strings.TrimSpace(model.Source) == "" {
			model.Source = domain.ModelSourceProvider
		}
		selectedModel, modelFound = model, true
		return nil
	}
	if modelID != "" {
		if err := loadModel(); err != nil {
			return runtimeSelectionInput{}, err
		}
	}

	// When the caller does not name a source, the catalog entry is the strongest
	// signal: a provider model must select provider, a managed model must select
	// its runtime source. Falling back to the old snapshot's source is only for
	// edits that do not touch the model at all -- otherwise a cross-source switch
	// would silently keep the old source.
	modelSource := requestedSource
	if modelSource == "" {
		if modelFound {
			modelSource = selectedModel.Source
		} else {
			modelSource = baseSource
		}
	}
	if requestedSource != "" && modelFound && selectedModel.Source != requestedSource {
		return runtimeSelectionInput{}, codedErrorf(
			ErrCodeModelSourceMismatch, http.StatusBadRequest,
			"模型 %q 属于模型源 %s，不能通过 model_source=%s 选择", modelID, selectedModel.Source, requestedSource,
		)
	}

	backend = strings.TrimSpace(backend)
	wireModel = strings.TrimSpace(wireModel)
	accountID = strings.TrimSpace(accountID)

	switch modelSource {
	case domain.ModelSourceProvider:
		if modelID == "" {
			if baseSource != domain.ModelSourceProvider || base.ModelID == "" {
				return runtimeSelectionInput{}, codedErrorf(
					ErrCodeModelRequired, http.StatusBadRequest,
					"选择 provider 模型源时必须提供 model_id",
				)
			}
			modelID = base.ModelID
			if err := loadModel(); err != nil {
				return runtimeSelectionInput{}, err
			}
		}
		if modelBackend := strings.TrimSpace(selectedModel.Backend); modelBackend != "" {
			if backend != "" && backend != modelBackend {
				return runtimeSelectionInput{}, codedErrorf(
					ErrCodeModelSelectionInvalid, http.StatusBadRequest,
					"backend=%s 与模型 %q 的 backend=%s 不一致", backend, modelID, modelBackend,
				)
			}
			backend = modelBackend
		}
		if backend == "" {
			backend = base.Backend
		}
		if wireModel != "" && selectedModel.WireModel != "" && wireModel != selectedModel.WireModel {
			return runtimeSelectionInput{}, codedErrorf(
				ErrCodeModelSelectionInvalid, http.StatusBadRequest,
				"wire_model=%s 与模型 %q 的 wire_model=%s 不一致", wireModel, modelID, selectedModel.WireModel,
			)
		}
		if modelID == "" {
			return runtimeSelectionInput{}, codedErrorf(
				ErrCodeModelRequired, http.StatusBadRequest, "选择 provider 模型源时必须提供 model_id",
			)
		}
	case domain.ModelSourceAgyNative:
		if backend == "" {
			backend = "agy"
		}
		if wireModel == "" && modelFound {
			wireModel = selectedModel.WireModel
		}
		if wireModel == "" && baseSource == domain.ModelSourceAgyNative {
			wireModel = base.WireModel
		}
		if modelFound && wireModel != selectedModel.WireModel {
			return runtimeSelectionInput{}, codedErrorf(
				ErrCodeModelSelectionInvalid, http.StatusBadRequest,
				"wire_model=%s 与模型 %q 的 wire_model=%s 不一致", wireModel, modelID, selectedModel.WireModel,
			)
		}
	case domain.ModelSourceClaudeNative:
		if backend == "" {
			backend = "claude"
		}
		if backend != "claude" {
			return runtimeSelectionInput{}, codedErrorf(
				ErrCodeModelSelectionInvalid, http.StatusBadRequest,
				"claude_native 模型源只能使用 claude backend，不能使用 %s", backend,
			)
		}
		if wireModel == "" && modelFound {
			wireModel = selectedModel.WireModel
		}
		if wireModel == "" && baseSource == domain.ModelSourceClaudeNative {
			wireModel = base.WireModel
		}
		if wireModel == "" {
			return runtimeSelectionInput{}, codedErrorf(
				ErrCodeWireModelRequired, http.StatusBadRequest,
				"选择 claude_native 时必须提供 wire_model（或 claude_native 目录模型的 model_id）",
			)
		}
		if modelFound && selectedModel.WireModel != "" && !strings.EqualFold(selectedModel.WireModel, wireModel) {
			return runtimeSelectionInput{}, codedErrorf(
				ErrCodeModelSelectionInvalid, http.StatusBadRequest,
				"wire_model=%s 与模型 %q 的 wire_model=%s 不一致", wireModel, modelID, selectedModel.WireModel,
			)
		}
	case domain.ModelSourceOfficial:
		if backend == "" {
			backend = "codex"
		}
		if backend != "codex" {
			return runtimeSelectionInput{}, codedErrorf(
				ErrCodeModelSelectionInvalid, http.StatusBadRequest,
				"official 模型源只能使用 codex backend，不能使用 %s", backend,
			)
		}
		// Mode-less edits to a workspace login retain it. The legacy automatic
		// account lookup only applies when neither side selected workspace login.
		if accountMode == "" && accountID == "" && baseSource == modelSource && base.AccountMode == domain.AccountModeWorkspace &&
			(!modelFound || selectedModel.CodexAccountID == "") {
			accountMode = base.AccountMode
		}
		if wireModel == "" && modelFound {
			wireModel = selectedModel.WireModel
		}
		if wireModel == "" && accountMode == domain.AccountModeWorkspace && base.AccountMode != accountMode {
			wireModel = domain.CodexDefaultWireModel
		}
		if wireModel == "" && baseSource == domain.ModelSourceOfficial {
			wireModel = base.WireModel
		}
		if wireModel == "" {
			return runtimeSelectionInput{}, codedErrorf(
				ErrCodeWireModelRequired, http.StatusBadRequest,
				"选择 official 时必须提供 wire_model（或 official 目录模型的 model_id）",
			)
		}
		if modelFound && selectedModel.WireModel != "" && wireModel != selectedModel.WireModel {
			return runtimeSelectionInput{}, codedErrorf(
				ErrCodeModelSelectionInvalid, http.StatusBadRequest,
				"wire_model=%s 与模型 %q 的 wire_model=%s 不一致", wireModel, modelID, selectedModel.WireModel,
			)
		}
		if (accountMode == "" || accountMode == domain.AccountModeManaged) && accountID == "" && modelFound && strings.TrimSpace(selectedModel.CodexAccountID) != "" {
			accountID = strings.TrimSpace(selectedModel.CodexAccountID)
		}
		if accountMode == "" && accountID == "" && baseSource == domain.ModelSourceOfficial {
			accountID = base.CodexAccountID
		}
		if accountMode == "" && accountID == "" {
			resolved, err := s.codexAccountForWireModel(ctx, wireModel)
			if err != nil {
				return runtimeSelectionInput{}, err
			}
			accountID = resolved
		}
	}
	return runtimeSelectionInput{
		Backend: backend, ModelSource: modelSource, ModelID: modelID,
		WireModel: wireModel, CodexAccountID: accountID, AccountMode: accountMode,
	}, nil
}

func (s *Service) deriveRuntimeSnapshot(
	ctx context.Context,
	task domain.Task,
	base domain.RuntimeConfigSnapshot,
	input UpdateAgentConfigInput,
) (domain.RuntimeConfigSnapshot, error) {
	selection, err := s.deriveModelSelection(
		ctx, input.ModelSource, input.ModelID, input.Backend, input.WireModel, input.CodexAccountID, strings.TrimSpace(input.AccountMode), base,
	)
	if err != nil {
		return domain.RuntimeConfigSnapshot{}, err
	}
	selection.WorkspaceID = task.WorkspaceID
	if selection.ModelSource == domain.ModelSourceAgyNative && selection.AccountMode == "" {
		selection.AgyAccountID = base.AgyAccountID
	}
	if input.AgyAccountID != nil {
		selection.AgyAccountID = strings.TrimSpace(*input.AgyAccountID)
	}
	if selection.ModelSource == domain.ModelSourceClaudeNative && selection.AccountMode == "" {
		selection.ClaudeAccountID = base.ClaudeAccountID
	}
	if input.ClaudeAccountID != nil {
		selection.ClaudeAccountID = strings.TrimSpace(*input.ClaudeAccountID)
	}
	model, envGroup, accountID, err := s.resolveRuntimeSelection(ctx, selection)
	if err != nil {
		return domain.RuntimeConfigSnapshot{}, wrapModelSelectionError(err)
	}
	effort := strings.TrimSpace(input.ReasoningEffort)
	if effort == "" {
		effort = base.ReasoningEffort
	}
	filesystem, approval := parsePermissionsJSON(base.PermissionsJSON)
	if value := strings.TrimSpace(input.Filesystem); value != "" {
		filesystem = value
	}
	if value := strings.TrimSpace(input.Approval); value != "" {
		approval = value
	}
	switch filesystem {
	case "read-only", "workspace-write", "danger-full-access":
	default:
		return domain.RuntimeConfigSnapshot{}, fmt.Errorf("invalid filesystem")
	}
	switch approval {
	case "never", "auto":
	default:
		return domain.RuntimeConfigSnapshot{}, fmt.Errorf("invalid approval")
	}
	proxyEnabled := base.ProxyEnabled
	if input.ProxyEnabled != nil {
		proxyEnabled = *input.ProxyEnabled
	}
	// Fast is a per-runtime choice like effort or proxy, and an edit that does not
	// mention it must not silently drop the tier the Task was created with.
	fastMode := base.FastMode
	if input.FastMode != nil {
		fastMode = *input.FastMode
	}
	streamIdleTimeoutMS := base.StreamIdleTimeoutMS
	if input.StreamIdleTimeoutMS != nil {
		streamIdleTimeoutMS = *input.StreamIdleTimeoutMS
	}
	streamMaxRetries := base.StreamMaxRetries
	if input.StreamMaxRetries != nil {
		streamMaxRetries = *input.StreamMaxRetries
	}
	if err := validateCodexStreamSettings(streamIdleTimeoutMS, streamMaxRetries); err != nil {
		return domain.RuntimeConfigSnapshot{}, err
	}
	return domain.RuntimeConfigSnapshot{
		ID: domain.NewID("runtime"), WorkspaceID: task.WorkspaceID, Backend: selection.Backend,
		ModelID: model.ID, WireModel: model.WireModel, EnvGroupID: envGroup.ID,
		EnvGroupRevision: envGroup.Revision, CodexAccountID: accountID, AgyAccountID: selection.AgyAccountID, ClaudeAccountID: selection.ClaudeAccountID,
		AccountMode: selection.snapshotAccountMode(envGroup.ID, accountID), ReasoningEffort: effort,
		StreamIdleTimeoutMS: streamIdleTimeoutMS, StreamMaxRetries: streamMaxRetries,
		ProxyEnabled:    proxyEnabled,
		FastMode:        fastMode,
		PermissionsJSON: permissionsJSON(filesystem, approval), CreatedAt: s.now().UTC(),
	}, nil
}

// codexAccountForWireModel resolves the account to use when an official model
// is selected by catalog model_id without naming an account. Only accounts with
// configured credentials are considered; availability of the wire model itself
// is validated again by resolveOfficialCodexSelection.
func (s *Service) codexAccountForWireModel(ctx context.Context, wireModel string) (string, error) {
	accounts, err := s.store.ListCodexAccounts(ctx)
	if err != nil {
		return "", err
	}
	for _, account := range accounts {
		if !account.CredentialConfigured {
			continue
		}
		for _, option := range account.AvailableModels {
			if option.WireModel == wireModel {
				return account.ID, nil
			}
		}
	}
	return "", codedErrorf(
		ErrCodeCodexAccountUnavailable, http.StatusConflict,
		"没有已配置凭据的 Codex 官方账号提供模型 %q", wireModel,
	)
}

// wrapModelSelectionError keeps an existing stable code and classifies the
// resolver's plain errors as an invalid selection instead of a generic 500.
func wrapModelSelectionError(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := AsCodedError(err); ok {
		return err
	}
	return codedErrorf(ErrCodeModelSelectionInvalid, http.StatusBadRequest, "%s", err.Error())
}

func validateCodexStreamSettings(idleTimeoutMS, maxRetries int) error {
	if idleTimeoutMS < 0 || idleTimeoutMS > 1800000 || (idleTimeoutMS > 0 && idleTimeoutMS < 30000) {
		return fmt.Errorf("stream_idle_timeout_ms must be 0 or between 30000 and 1800000")
	}
	if maxRetries < 0 || maxRetries > 10 {
		return fmt.Errorf("stream_max_retries must be between 0 and 10")
	}
	return nil
}

func (s *Service) scheduleAgent(ctx context.Context, taskID, agentID string) (domain.Turn, bool, error) {
	turn, started, err := s.scheduleAgentLocked(ctx, taskID, agentID)
	if err == nil {
		s.clearScheduleCallbackRetry(taskID, agentID)
	}
	return turn, started, err
}

func (s *Service) scheduleAgentLocked(ctx context.Context, taskID, agentID string) (domain.Turn, bool, error) {
	wait := time.Now()
	s.scheduleMu.Lock()
	store.RecordReadTime(ctx, "schedule_wait", wait)
	defer store.RecordReadTime(ctx, "schedule_hold", time.Now())
	defer s.scheduleMu.Unlock()
	// Leftovers of a closed Round can sit in front of input for a newer
	// Round: a stopped Turn returns its unconfirmed live claim to the queue
	// after the owner has already sent the next message. Cancelling them is
	// not the end of this call, or that message would wait for another
	// trigger that may never come. Read the queue again after each drain.
	//
	// The same head can legitimately come back once. This pass may have
	// read it while its Turn was still running; if that Turn claimed it live
	// and was stopped before the cancel below, the cancel finds nothing to
	// change, and the Turn's callback then returns the claim to the queue.
	// The second cancel retires it for good, since nothing claims input of
	// a closed Round again. A head that is read a third time is therefore
	// not progress: the pass refuses to cancel it again and ends the loop
	// with an error.
	drained, twice := "", ""
	for {
		turn, started, head, err := s.scheduleAgentOnce(ctx, taskID, agentID, twice)
		if err != nil || head == "" {
			return turn, started, err
		}
		twice = ""
		if head == drained {
			twice = head
		}
		drained = head
	}
}

// scheduleAgentOnce makes one pass over the pending inbox with scheduleMu
// held. A non-empty item ID asks the caller to read the queue again after
// cancelling a closed Round's leftovers or suppressing an invalid group head.
// cancelledTwice guards against repeatedly cancelling the same closed Round.
func (s *Service) scheduleAgentOnce(ctx context.Context, taskID, agentID, cancelledTwice string) (domain.Turn, bool, string, error) {
	begin := time.Now()
	items, err := s.store.PendingAgentInbox(ctx, taskID, agentID)
	store.RecordReadTime(ctx, "pending_read", begin)
	begin = time.Now()
	if err != nil || len(items) == 0 {
		return domain.Turn{}, false, "", err
	}
	items, err = s.withoutAgentSteering(ctx, taskID, agentID, items)
	if err != nil || len(items) == 0 {
		return domain.Turn{}, false, "", err
	}
	// A pending assignment whose member is already linked to a child Turn was
	// claimed before a restart and requeued by recovery. Reconcile it before
	// the active-Turn check so an active child Turn keeps its assignment and a
	// terminal one cannot force a second Turn or an unstartable service.
	items, err = s.reconcilePendingCollaborationAssignments(ctx, taskID, agentID, items)
	if err != nil {
		return domain.Turn{}, false, "", err
	}
	if len(items) == 0 {
		return domain.Turn{}, false, "", nil
	}
	if s.scheduleSnapshotHook != nil {
		s.scheduleSnapshotHook()
	}
	store.RecordReadTime(ctx, "reconcile", begin)
	active, err := s.store.HasActiveTurnForAgent(ctx, taskID, agentID)
	if err != nil || active {
		return domain.Turn{}, false, "", err
	}
	begin = time.Now()
	agent, err := s.store.SchedulingAgent(ctx, taskID, agentID)
	if err != nil {
		return domain.Turn{}, false, "", err
	}
	items, err = s.dropBillingPausedWakes(ctx, items, agent)
	if err != nil || len(items) == 0 {
		return domain.Turn{}, false, "", err
	}
	items = selectInboxBatch(items)
	round, err := s.store.Round(ctx, items[0].RoundID)
	if err != nil {
		return domain.Turn{}, false, "", err
	}
	if round.Status.Terminal() {
		if items[0].ID == cancelledTwice {
			return domain.Turn{}, false, "", fmt.Errorf("inbox item %s of a closed round is still pending after two cancels", items[0].ID)
		}
		if err := s.store.CancelPendingInboxForRound(ctx, round.ID, s.now().UTC()); err != nil {
			return domain.Turn{}, false, "", err
		}
		return domain.Turn{}, false, items[0].ID, nil
	}
	latest, latestErr := s.store.LatestTurnForScheduling(ctx, taskID, agentID)
	if latestErr != nil && !errors.Is(latestErr, sql.ErrNoRows) {
		return domain.Turn{}, false, "", latestErr
	}
	generation := 0
	if latestErr == nil {
		generation = latest.Generation + 1
	}
	// Load the inbox template outside the claim transaction so the batch can be
	// re-rendered inside it from the items the scheduler actually claimed.
	language := s.promptLanguage(ctx)
	templates, err := s.prompts.TemplatesForLanguage(ctx, language)
	if err != nil {
		return domain.Turn{}, false, "", err
	}
	now := s.now().UTC()
	turn := domain.Turn{
		ID: domain.NewID("turn"), TaskID: taskID, RoundID: round.ID, AgentID: agentID,
		Attempt: 1, Generation: generation, Required: true,
		Title: agent.Title, InputMessageID: round.InputMessageID,
		Status: domain.TurnQueued, RuntimeConfigSnapshotID: agent.RuntimeConfigSnapshotID,
		InboxBatchID: domain.NewID("inbox_batch"), QueuedAt: now,
	}
	render := func(claimed []domain.AgentInboxItem) (domain.Turn, error) {
		for _, item := range claimed {
			if item.SourceTurnID != "" {
				turn.ParentTurnID = item.SourceTurnID
			}
		}
		instruction, renderErr := prompt.RenderInboxBatchContent(templates, inboxTemplateItems(claimed))
		if renderErr != nil {
			return domain.Turn{}, renderErr
		}
		turn.Instruction = instruction + imageFollowupAnchor(turn, latest, claimed, language)
		return turn, nil
	}
	store.RecordReadTime(ctx, "turn_prepare", begin)
	var claimed []domain.AgentInboxItem
	turn, claimed, err = s.store.ClaimInboxAndCreateTurn(ctx, turn, items, render)
	if err != nil {
		if errors.Is(err, store.ErrActiveTurn) {
			return domain.Turn{}, false, "", nil
		}
		return domain.Turn{}, false, "", err
	}
	if len(claimed) == 0 {
		// A group head occupies a batch by itself. If the claim cancelled
		// it, later Web input or an approval can still need a Turn. An empty
		// claim alone is not progress (e.g. a Task still preparing).
		if head := items[0]; head.SourceKind == "channel_group_message" {
			cancelled, err := s.store.GroupInboxItemCancelled(ctx, head.ID)
			if err != nil {
				return domain.Turn{}, false, "", err
			}
			if cancelled {
				return domain.Turn{}, false, head.ID, nil
			}
		}
		return domain.Turn{}, false, "", nil
	}
	begin = time.Now()
	s.emitTurn(ctx, turn, "turn_queued", map[string]any{
		"sequence": turn.Sequence, "inbox_batch_id": turn.InboxBatchID, "inbox_count": len(claimed),
	})
	store.RecordReadTime(ctx, "turn_event", begin)
	begin = time.Now()
	s.startTurn(turn)
	store.RecordReadTime(ctx, "turn_dispatch", begin)
	return turn, true, "", nil
}

// Start a group Turn from one receipt. A pinned re-review also gets its own
// Turn so a verdict always has a single captured baseline.
//
// A Task can be bound to several groups, so one Turn takes group input from
// one conversation and topic only: the first group item fixes it. Messages
// from another group or topic wait for their own Turn instead of sharing a
// reply context with this one. Web and private-chat input batch as before.
func selectInboxBatch(items []domain.AgentInboxItem) []domain.AgentInboxItem {
	if items[0].SourceKind == "channel_group_message" || items[0].Payload["pet_review_head"] != nil {
		return items[:1]
	}
	source := ""
	selected := make([]domain.AgentInboxItem, 0, len(items))
	for _, item := range items {
		if item.Payload["pet_review_head"] != nil {
			break
		}
		if item.SourceKind == "channel_group_message" {
			continue
		}
		if itemSource := inboxBatchSource(item); itemSource != "" {
			if source == "" {
				source = itemSource
			} else if itemSource != source {
				continue
			}
		}
		selected = append(selected, item)
	}
	return selected
}

// inboxBatchSource is the group conversation plus topic for group input and
// "" otherwise.
func inboxBatchSource(item domain.AgentInboxItem) string {
	channelContext, _ := item.Payload["channel_context"].(map[string]any)
	if len(channelContext) == 0 {
		return ""
	}
	if endpoint, _ := channelContext["endpoint"].(string); endpoint != domain.ChannelEndpointGroupDigitalHuman {
		return ""
	}
	conversationID, _ := channelContext["conversation_id"].(string)
	threadID, _ := channelContext["thread_id"].(string)
	return "channel\x00" + conversationID + "\x00" + threadID
}

func (s *Service) ScheduleChannelGroupInbox(ctx context.Context, taskID string) error {
	_, _, err := s.scheduleAgent(ctx, taskID, "main")
	if errors.Is(err, store.ErrTaskNotRunnable) {
		return nil
	}
	return err
}

// reconcilePendingCollaborationAssignments closes or quarantines pending
// assignment items whose collaboration member is already linked to a child
// Turn. It returns the items that may still create a new Turn.
func (s *Service) reconcilePendingCollaborationAssignments(
	ctx context.Context,
	taskID, agentID string,
	items []domain.AgentInboxItem,
) ([]domain.AgentInboxItem, error) {
	if len(items) == 0 {
		return items, nil
	}
	recoveries, err := s.store.ReconcilePendingCollaborationAssignments(ctx, taskID, agentID, s.now().UTC())
	if err != nil {
		return nil, err
	}
	if len(recoveries) == 0 {
		return items, nil
	}
	handled := make(map[string]bool, len(recoveries))
	for _, recovery := range recoveries {
		handled[recovery.InboxID] = true
		switch recovery.Action {
		case store.CollaborationRecoveryReclaimedTerminal:
			log.Printf(
				"WARN collaboration assignment recovery: batch=%s agent=%s child_turn=%s child_status=%s inbox=%s: child turn already terminal; reclaimed assignment without creating a turn",
				recovery.BatchID, recovery.AgentID, recovery.ChildTurnID, recovery.ChildStatus, recovery.InboxID,
			)
		case store.CollaborationRecoveryReusedActive:
			log.Printf(
				"WARN collaboration assignment recovery: batch=%s agent=%s child_turn=%s child_status=%s inbox=%s: linked child turn is still active; reused it and closed the duplicate inbox item",
				recovery.BatchID, recovery.AgentID, recovery.ChildTurnID, recovery.ChildStatus, recovery.InboxID,
			)
		default:
			log.Printf(
				"ERROR collaboration assignment recovery: batch=%s agent=%s child_turn=%s inbox=%s: %s; leaving the inbox pending and skipping turn creation",
				recovery.BatchID, recovery.AgentID, recovery.ChildTurnID, recovery.InboxID, recovery.Reason,
			)
		}
	}
	remaining := make([]domain.AgentInboxItem, 0, len(items))
	for _, item := range items {
		if !handled[item.ID] {
			remaining = append(remaining, item)
		}
	}
	return remaining, nil
}

// reconcileInterruptedCollaboration applies the store-wide backfill for
// terminal child Turns that never produced a collaboration result.
func (s *Service) reconcileInterruptedCollaboration(ctx context.Context) {
	recoveries, err := s.store.ReconcileInterruptedCollaboration(ctx, s.now().UTC())
	if err != nil {
		log.Printf("ERROR collaboration batch recovery: %v", err)
		return
	}
	for _, recovery := range recoveries {
		switch recovery.Action {
		case store.CollaborationRecoveryEventBackfilled:
			log.Printf(
				"WARN collaboration batch recovery: batch=%s agent=%s child_turn=%s child_status=%s: backfilled missing collaboration result",
				recovery.BatchID, recovery.AgentID, recovery.ChildTurnID, recovery.ChildStatus,
			)
		default:
			log.Printf(
				"ERROR collaboration batch recovery: batch=%s agent=%s child_turn=%s: %s",
				recovery.BatchID, recovery.AgentID, recovery.ChildTurnID, recovery.Reason,
			)
		}
	}
}

func inboxTemplateItems(items []domain.AgentInboxItem) []prompt.InboxTemplateItem {
	result := make([]prompt.InboxTemplateItem, 0, len(items))
	for _, item := range items {
		rendered := prompt.InboxTemplateItem{
			Sequence: item.Sequence, SourceKind: item.SourceKind, SourceAgentID: item.SourceAgentID,
			CreatedAt: prompt.FormatPromptTime(item.CreatedAt), Content: strings.TrimSpace(item.Content),
		}
		if channelContext, ok := item.Payload["channel_context"].(map[string]any); ok {
			// A channel message is never a Web Owner message even when it was
			// delivered into owner_message storage. The actor role decides
			// whether it actually carries Owner authority.
			rendered.SourceKind = "channel_message"
			actor, _ := channelContext["actor"].(map[string]any)
			displayName := strings.TrimSpace(fmt.Sprint(actor["display_name"]))
			if displayName != "" && displayName != "<nil>" {
				rendered.SourceAgentID = displayName
				rendered.ChannelSender = displayName
			}
			role := strings.TrimSpace(fmt.Sprint(actor["role"]))
			if role == "" || role == "<nil>" {
				role = "unknown"
			}
			rendered.ChannelSenderRole = role
			rendered.ChannelMentionedOwner = channelContext["mentioned_owner"] == true
			if isOwner, ok := actor["is_owner"].(bool); ok {
				rendered.ChannelSenderIsOwner = isOwner
			} else {
				rendered.ChannelSenderIsOwner = role == "owner"
			}
			if isBot, ok := actor["is_bot"].(bool); ok {
				rendered.ChannelSenderIsBot = isBot
			}
			if receiptID := strings.TrimSpace(fmt.Sprint(channelContext["inbound_receipt_id"])); receiptID != "" && receiptID != "<nil>" {
				rendered.ChannelReceiptID = receiptID
			}
			// The instance and kind keep the private chat and groups (possibly
			// with the same name) apart when one Turn takes several of them.
			rendered.ChannelConversation = inboxChannelConversation(channelContext)
			if rawMentions, ok := channelContext["mentions"].([]any); ok {
				var names []string
				for _, rawMention := range rawMentions {
					mention, _ := rawMention.(map[string]any)
					name := strings.TrimSpace(fmt.Sprint(mention["display_name"]))
					if name != "" && name != "<nil>" {
						names = append(names, name)
					}
				}
				rendered.MentionedParticipants = strings.Join(names, ", ")
			}
			if rawReplyContext, ok := channelContext["reply_context"]; ok {
				data, _ := json.Marshal(rawReplyContext)
				var replyContext domain.ChannelReplyContext
				if json.Unmarshal(data, &replyContext) == nil {
					rendered.ReplyContext = &replyContext
				}
			}
		}
		if raw, ok := item.Payload["attachments"]; ok {
			data, _ := json.Marshal(raw)
			_ = json.Unmarshal(data, &rendered.Attachments)
		}
		result = append(result, rendered)
	}
	return result
}

func inboxChannelConversation(channelContext map[string]any) string {
	text := func(key string) string {
		value := strings.TrimSpace(fmt.Sprint(channelContext[key]))
		if value == "<nil>" {
			return ""
		}
		return value
	}
	name := text("chat_display_name")
	if name == "" && text("endpoint") == domain.ChannelEndpointAssistantDM {
		name = "Owner private chat"
	}
	if name == "" {
		return ""
	}
	if instance := text("instance_name"); instance != "" {
		name = instance + " · " + name
	}
	if threadID := text("thread_id"); threadID != "" {
		name += " · topic " + threadID
	}
	// Two groups of one instance can share a name; the live label carries
	// the same ID.
	if conversationID := text("conversation_id"); conversationID != "" {
		name += " (conversation_id=" + conversationID + ")"
	}
	return name
}

func (s *Service) routeAgentOutcome(ctx context.Context, task domain.Task, turn domain.Turn) bool {
	if turn.AgentID == "main" {
		return false
	}
	sourceKind := "agent_result"
	content := strings.TrimSpace(turn.Result)
	if turn.Status != domain.TurnSucceeded {
		sourceKind = "agent_error"
		content = strings.TrimSpace(turn.Error)
		if content == "" {
			content = fmt.Sprintf("%s ended with status %s", turn.AgentID, turn.Status)
		}
	}
	content = fmt.Sprintf("%s [%s, attempt %d]\n%s", turn.AgentID, turn.Status, turn.Attempt, content)
	content, noteErr := s.store.UndeliveredSteeringNote(ctx, turn, content)
	if noteErr != nil {
		log.Printf("read undelivered steering for turn %s: %v", turn.ID, noteErr)
	}
	batchID, inserted, batchErr := s.store.RecordCollaborationResult(ctx, turn, string(turn.Status), content)
	if batchErr != nil {
		log.Printf("route collaboration result for turn %s: %v", turn.ID, batchErr)
		return false
	}
	if batchID != "" {
		if inserted {
			conversationID := domain.CollaborationResultConversationID(turn.ID)
			s.emit(ctx, task.ID, "conversation", conversationID, "collaboration_result_routed", map[string]any{
				"round_id": turn.RoundID, "turn_id": turn.ID, "agent_id": turn.AgentID,
				"batch_id": batchID, "conversation_item_id": conversationID, "status": turn.Status,
			})
			s.emit(ctx, task.ID, "collaboration", batchID, "collaboration_result_recorded", map[string]any{
				"batch_id": batchID, "agent_id": turn.AgentID,
				"child_turn_id": turn.ID, "status": turn.Status,
			})
			s.maybeScheduleCollaborationFallback(ctx, batchID)
		}
		return false
	}
	inserted, err := s.store.EnqueueAgentRoute(ctx, domain.AgentInboxItem{
		ID: domain.NewID("inbox"), TaskID: task.ID, RoundID: turn.RoundID,
		TargetAgentID: "main", SourceAgentID: turn.AgentID, SourceKind: sourceKind,
		SourceTurnID: turn.ID, Content: content,
		Payload: map[string]any{
			"agent_id": turn.AgentID, "status": turn.Status, "attempt": turn.Attempt,
			"turn_id": turn.ID, "result": turn.Result, "error": turn.Error,
		},
		Status: "pending", CreatedAt: s.now().UTC(),
	})
	if err == nil && inserted {
		s.emit(ctx, task.ID, "inbox", turn.ID, "agent_result_queued", map[string]any{
			"round_id": turn.RoundID, "agent_id": "main", "source_agent_id": turn.AgentID,
			"source_turn_id": turn.ID, "source_kind": sourceKind,
		})
	}
	return err == nil && inserted
}

func (s *Service) WaitAgentCollaboration(
	ctx context.Context,
	claims agentapi.Claims,
	batchID string,
	after int64,
	timeout time.Duration,
) (domain.CollaborationProgress, error) {
	call, err := s.AgentCallContext(ctx, claims, false)
	if err != nil {
		return domain.CollaborationProgress{}, err
	}
	if call.Turn.AgentID != "main" {
		return domain.CollaborationProgress{}, ErrAgentCallForbidden
	}
	batch, err := s.store.CollaborationBatch(ctx, strings.TrimSpace(batchID))
	if err != nil || batch.TaskID != call.Task.ID || batch.RoundID != call.Turn.RoundID {
		return domain.CollaborationProgress{}, ErrAgentCallForbidden
	}
	if after < 0 {
		after = 0
	}
	if timeout <= 0 {
		timeout = 20 * time.Second
	}
	if timeout > 30*time.Second {
		timeout = 30 * time.Second
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		progress, progressErr := s.store.ClaimCollaborationProgress(ctx, batch, call.Turn.ID, after, s.now().UTC())
		if progressErr != nil {
			if errors.Is(progressErr, store.ErrActiveTurn) {
				progressErr = ErrAgentTurnInactive
			}
			return domain.CollaborationProgress{}, progressErr
		}
		if len(progress.Results) > 0 || progress.Complete {
			return progress, nil
		}
		select {
		case <-ctx.Done():
			return domain.CollaborationProgress{}, ctx.Err()
		case <-timer.C:
			return progress, nil
		case <-ticker.C:
		}
	}
}

func (s *Service) finalizeMainCollaboration(ctx context.Context, turn domain.Turn) {
	var batchIDs []string
	if referenced, err := s.store.CollaborationBatchIDsForInbox(ctx, turn.InboxBatchID); err == nil {
		batchIDs = append(batchIDs, referenced...)
	}
	if batches, err := s.store.CollaborationBatchesForParentTurn(ctx, turn.ID); err == nil {
		for _, batch := range batches {
			batchIDs = append(batchIDs, batch.ID)
		}
	}
	if turn.RoundID != "" {
		// A resumed main Turn is not the parent of batches dispatched by the
		// interrupted Turn. Without Round scope those batches stay open and
		// keep the Round running forever.
		if batches, err := s.store.CollaborationBatchesForRoundWithTerminalParent(ctx, turn.RoundID); err == nil {
			batchIDs = append(batchIDs, batches...)
		}
	}
	seen := map[string]bool{}
	for _, batchID := range batchIDs {
		if seen[batchID] {
			continue
		}
		seen[batchID] = true
		batch, err := s.store.CollaborationBatch(ctx, batchID)
		if err != nil || batch.Status == domain.CollaborationBatchConsumed {
			continue
		}
		progress, progressErr := s.store.UnreadCollaborationProgress(ctx, batch.ID)
		if progressErr != nil {
			continue
		}
		if progress.Complete && len(progress.Results) == 0 {
			_ = s.store.MarkCollaborationConsumed(ctx, batch.ID, s.now().UTC())
			continue
		}
		_ = s.store.MarkCollaborationFallback(ctx, batch.ID, s.now().UTC())
		if len(progress.Results) > 0 {
			s.maybeScheduleCollaborationFallback(ctx, batch.ID)
		}
	}
}

func (s *Service) maybeScheduleCollaborationFallback(ctx context.Context, batchID string) {
	batch, err := s.store.CollaborationBatch(ctx, batchID)
	if err != nil || batch.Status == domain.CollaborationBatchConsumed {
		return
	}
	parent, err := s.store.Turn(ctx, batch.ParentTurnID)
	if err != nil || !parent.Status.Terminal() {
		return
	}
	round, err := s.store.Round(ctx, batch.RoundID)
	if err != nil || round.Status.Terminal() {
		return
	}
	if _, err := s.store.ActiveTurnForAgent(ctx, batch.TaskID, "main"); err == nil {
		return
	} else if !errors.Is(err, sql.ErrNoRows) {
		return
	}
	s.armCollaborationWake(batch.ParentTurnID)
}

func (s *Service) armCollaborationWake(parentTurnID string) {
	s.collaborationMu.Lock()
	defer s.collaborationMu.Unlock()
	if timer := s.collaborationTimers[parentTurnID]; timer != nil {
		timer.Reset(s.collaborationWakeDelay())
		return
	}
	var timer *time.Timer
	timer = time.AfterFunc(s.collaborationWakeDelay(), func() {
		s.collaborationMu.Lock()
		if s.collaborationTimers[parentTurnID] == timer {
			delete(s.collaborationTimers, parentTurnID)
		}
		s.collaborationMu.Unlock()
		s.enqueueCollaborationWake(context.Background(), parentTurnID)
	})
	s.collaborationTimers[parentTurnID] = timer
}

func (s *Service) collaborationWakeDelay() time.Duration {
	if s.collaborationDelay <= 0 {
		return 350 * time.Millisecond
	}
	return s.collaborationDelay
}

func (s *Service) enqueueCollaborationWake(ctx context.Context, parentTurnID string) {
	parent, err := s.store.Turn(ctx, parentTurnID)
	if err != nil || !parent.Status.Terminal() {
		return
	}
	round, err := s.store.Round(ctx, parent.RoundID)
	if err != nil || round.Status.Terminal() {
		return
	}
	if _, err := s.store.ActiveTurnForAgent(ctx, parent.TaskID, "main"); err == nil {
		return
	} else if !errors.Is(err, sql.ErrNoRows) {
		return
	}
	pending, err := s.store.PendingAgentInbox(ctx, parent.TaskID, "main")
	if err != nil {
		return
	}
	for _, item := range pending {
		itemParentID := strings.TrimSpace(fmt.Sprint(item.Payload["parent_turn_id"]))
		if item.SourceKind == "collaboration_fallback" && itemParentID == parentTurnID {
			return
		}
	}
	batches, err := s.store.CollaborationBatchesForParentTurn(ctx, parentTurnID)
	if err != nil || len(batches) == 0 {
		return
	}

	type batchWake struct {
		batch    domain.CollaborationBatch
		progress domain.CollaborationProgress
	}
	wakes := make([]batchWake, 0, len(batches))
	allComplete := true
	hasUnread := false
	keyParts := make([]string, 0, len(batches)*2+1)
	keyParts = append(keyParts, parentTurnID)
	for _, batch := range batches {
		progress, progressErr := s.store.UnreadCollaborationProgress(ctx, batch.ID)
		if progressErr != nil {
			return
		}
		if !progress.Complete {
			allComplete = false
		}
		if len(progress.Results) > 0 {
			hasUnread = true
		}
		wakes = append(wakes, batchWake{batch: batch, progress: progress})
		keyParts = append(keyParts, batch.ID, fmt.Sprintf("%d", progress.NextCursor))
	}
	if !hasUnread {
		return
	}
	digest := sha256.Sum256([]byte(strings.Join(keyParts, "\x00")))
	wakeID := "inbox_collaboration_fallback_" + hex.EncodeToString(digest[:12])

	var content strings.Builder
	content.WriteString("Sub-agent collaboration has unread results.\n")
	if allComplete {
		content.WriteString("All required sub-agents are complete. Integrate every result before the final answer.\n")
	} else {
		content.WriteString("The collaboration is still running. Process these results incrementally, then continue waiting before giving the final answer.\n")
	}
	content.WriteString("\nOpen batches and cursors:\n")
	batchIDs := make([]string, 0, len(wakes))
	cursors := map[string]int64{}
	wakeCursors := make([]store.CollaborationWakeCursor, 0, len(wakes))
	for _, wake := range wakes {
		batchIDs = append(batchIDs, wake.batch.ID)
		cursors[wake.batch.ID] = wake.progress.NextCursor
		wakeCursors = append(wakeCursors, store.CollaborationWakeCursor{
			BatchID: wake.batch.ID, Delivered: wake.progress.DeliveredCursor, Through: wake.progress.NextCursor,
			Unread: len(wake.progress.Results),
		})
		content.WriteString("- `")
		content.WriteString(wake.batch.ID)
		content.WriteString("` after_cursor=")
		content.WriteString(fmt.Sprintf("%d", wake.progress.NextCursor))
		content.WriteString("\n")
		if strings.TrimSpace(wake.batch.IntegrationInstructions) != "" {
			content.WriteString("  Integration instructions: ")
			content.WriteString(strings.TrimSpace(wake.batch.IntegrationInstructions))
			content.WriteString("\n")
		}
	}
	content.WriteString("\nUnread sub-agent results:\n")
	for _, wake := range wakes {
		for _, result := range wake.progress.Results {
			content.WriteString("\n### ")
			content.WriteString(result.AgentID)
			content.WriteString("\n")
			content.WriteString(result.Content)
			content.WriteString("\n")
		}
	}
	if !allComplete {
		content.WriteString("\nContinue polling every open batch with its saved cursor. Return the final answer only after every batch reports complete.\n")
	}

	inserted, err := s.store.EnqueueCollaborationFallback(ctx, domain.AgentInboxItem{
		ID: wakeID, TaskID: parent.TaskID, RoundID: parent.RoundID,
		TargetAgentID: "main", SourceAgentID: "aha", SourceKind: "collaboration_fallback",
		SourceTurnID: parentTurnID, Content: strings.TrimSpace(content.String()),
		Payload: map[string]any{
			"batch_id": wakes[0].batch.ID, "batch_ids": batchIDs, "cursors": cursors,
			"parent_turn_id": parentTurnID, "all_complete": allComplete,
		},
		Status: "pending", CreatedAt: s.now().UTC(),
	}, wakeCursors)
	if err != nil {
		log.Printf("enqueue collaboration wake for turn %s: %v", parentTurnID, err)
		s.armCollaborationWake(parentTurnID)
		return
	}
	if inserted {
		_, _, _ = s.scheduleAgent(ctx, parent.TaskID, "main")
	}
}

func (s *Service) updateOrchestrationRouteStatus(ctx context.Context, turn domain.Turn) {
	if turn.AgentID == "main" {
		return
	}
	parentTurnID := turn.ParentTurnID
	for parentTurnID != "" {
		parent, err := s.store.Turn(ctx, parentTurnID)
		if err != nil {
			return
		}
		if parent.AgentID == "main" {
			_ = s.store.UpdateAgentBatchRouteStatus(ctx, parent.ID, turn.AgentID, turn)
			return
		}
		parentTurnID = parent.ParentTurnID
	}
}

// maxMainResultMergeReadRetries bounds how many consecutive transient Round
// read failures the Main-result merge timer tolerates before it gives up.
const maxMainResultMergeReadRetries = 5

func (s *Service) scheduleMainAfterAgentResult(ctx context.Context, taskID, roundID string) {
	round, err := s.readRoundForMerge(ctx, roundID)
	if err != nil {
		// A failed read is not evidence that the Round is closed. Keep the merge
		// timer alive so the routed result is retried instead of leaving a
		// pending item behind, but stop after a bounded number of attempts.
		s.retryMainResultMerge(taskID, roundID, err)
		return
	}
	s.clearMainResultMergeFailures(taskID)
	if round.Status.Terminal() {
		s.cancelMainResultMerge(taskID)
		// routeAgentOutcome can write this item after InterruptRound drained the
		// Round's inbox. Cancel it again, or the next Owner message waits behind
		// a terminal Round's stale item and never starts.
		if err := s.store.CancelPendingInboxForRound(ctx, round.ID, s.now().UTC()); err != nil {
			log.Printf("schedule main after agent result %s/%s: cancel round inbox: %v", taskID, roundID, err)
		}
		return
	}
	if _, err := s.store.ActiveTurnForAgent(ctx, taskID, "main"); err == nil {
		return
	} else if !errors.Is(err, sql.ErrNoRows) {
		return
	}
	active, terminalUnrouted, err := s.store.SubAgentFanInState(ctx, roundID)
	if err != nil {
		return
	}
	if active == 0 && terminalUnrouted == 0 {
		s.cancelMainResultMerge(taskID)
		if _, _, err := s.scheduleAgent(ctx, taskID, "main"); err != nil {
			s.scheduleCallbackRetry(taskID, "main", err)
		}
		return
	}
	s.armMainResultMerge(taskID, roundID)
}

// readRoundForMerge is the merge path's Round read. Tests substitute a
// transient failure through readRoundFailure; production reads the store.
func (s *Service) readRoundForMerge(ctx context.Context, roundID string) (domain.TaskRound, error) {
	if s.readRoundFailure != nil {
		if err := s.readRoundFailure(roundID); err != nil {
			return domain.TaskRound{}, err
		}
	}
	return s.store.Round(ctx, roundID)
}

// retryMainResultMerge re-arms the merge timer after a transient Round read
// failure. The timer is left untouched when it is already armed, so a failing
// direct call cannot shorten the existing retry window.
func (s *Service) retryMainResultMerge(taskID, roundID string, cause error) {
	s.mergeMu.Lock()
	defer s.mergeMu.Unlock()
	failures := s.mergeReadFailures[taskID] + 1
	if failures > maxMainResultMergeReadRetries {
		delete(s.mergeReadFailures, taskID)
		if timer := s.mergeTimers[taskID]; timer != nil {
			timer.Stop()
			delete(s.mergeTimers, taskID)
		}
		log.Printf("schedule main after agent result %s/%s: giving up after %d round read failures: %v",
			taskID, roundID, failures-1, cause)
		return
	}
	s.mergeReadFailures[taskID] = failures
	log.Printf("schedule main after agent result %s/%s: round read failed (attempt %d/%d): %v",
		taskID, roundID, failures, maxMainResultMergeReadRetries, cause)
	s.armMainResultMergeLocked(taskID, roundID)
}

func (s *Service) clearMainResultMergeFailures(taskID string) {
	s.mergeMu.Lock()
	delete(s.mergeReadFailures, taskID)
	s.mergeMu.Unlock()
}

func (s *Service) armMainResultMerge(taskID, roundID string) {
	s.mergeMu.Lock()
	defer s.mergeMu.Unlock()
	s.armMainResultMergeLocked(taskID, roundID)
}

func (s *Service) armMainResultMergeLocked(taskID, roundID string) {
	if s.mergeTimers[taskID] != nil {
		return
	}
	delay := s.mergeDelay
	if delay <= 0 {
		delay = time.Second
	}
	var timer *time.Timer
	timer = time.AfterFunc(delay, func() {
		s.mergeMu.Lock()
		if s.mergeTimers[taskID] == timer {
			delete(s.mergeTimers, taskID)
		}
		s.mergeMu.Unlock()
		s.scheduleMainAfterAgentResult(context.Background(), taskID, roundID)
	})
	s.mergeTimers[taskID] = timer
}

func (s *Service) cancelMainResultMerge(taskID string) {
	s.mergeMu.Lock()
	if timer := s.mergeTimers[taskID]; timer != nil {
		timer.Stop()
		delete(s.mergeTimers, taskID)
	}
	delete(s.mergeReadFailures, taskID)
	s.mergeMu.Unlock()
}

func (s *Service) prepareAgentAssignment(
	ctx context.Context,
	task domain.Task,
	parent domain.Turn,
	action AgentAction,
	fallback int,
	collaborationBatchID string,
	acceptedInBatch map[string]map[string]any,
) (string, store.PreparedCollaborationAssignment, error) {
	var prepared store.PreparedCollaborationAssignment
	if task.CollaborationMode != "auto" {
		s.recordOrchestrationError(ctx, task.ID, parent, "Task is in single-agent mode; sub-agent request was ignored")
		return "", prepared, nil
	}
	agents, err := s.store.ListTaskAgents(ctx, task.ID)
	if err != nil {
		return "", prepared, err
	}
	existing := make(map[string]domain.TaskAgent, len(agents))
	for _, item := range agents {
		existing[item.AgentID] = item
	}
	agentID := resolveAgentActionID(existing, action, fallback)
	// An earlier action of this same batch already took this sub-agent. The
	// batch is not enqueued yet, so the per-Turn duplicate check below cannot
	// see that assignment; without this guard the refused action would first
	// rewrite the accepted sub-agent's model, managed account and title. A
	// blank agent_id can resolve to a slot another action named, so this must
	// run on the resolved ID, before anything is validated or written.
	if acceptedInBatch[agentID] != nil {
		rejection := withinBatchAssignmentRejection(agentID)
		return agentID, prepared, &rejection
	}
	sequence, duplicate, err := s.store.AgentAssignmentStateForTurn(ctx, task.ID, agentID, parent.ID)
	if err != nil {
		return "", prepared, err
	}
	if duplicate {
		return agentID, prepared, duplicateAssignmentRejection(agentID, parent.ID)
	}
	if _, ok := existing[agentID]; !ok {
		// Fast path: a Task that the (non-authoritative) list already shows as
		// full does not need a runtime snapshot derived for an agent that cannot
		// be created. The atomic insert below re-reads the Task's current
		// Max Agents inside its write transaction and remains the authority when
		// concurrent dispatchers race for the last slot or the Owner lowers the
		// limit mid-flight.
		if len(agents) >= task.MaxAgents {
			s.recordOrchestrationError(ctx, task.ID, parent, fmt.Sprintf(
				"Agent limit reached: %d/%d", len(agents), task.MaxAgents,
			))
			return "", prepared, ErrAgentLimitReached
		}
		mainAgent, mainErr := s.store.TaskAgent(ctx, task.ID, "main")
		if mainErr != nil {
			return "", prepared, mainErr
		}
		snapshotID := mainAgent.RuntimeConfigSnapshotID
		inheritMain := true
		if action.SubModel != nil {
			// Resolve the requested model before the agent row exists, so a
			// refused selection leaves no idle sub-agent holding a slot.
			base, baseErr := s.store.RuntimeSnapshot(ctx, mainAgent.RuntimeConfigSnapshotID)
			if baseErr != nil {
				return "", prepared, baseErr
			}
			snapshot, inherit, deriveErr := s.deriveNewSubModelSnapshot(ctx, task, base, *action.SubModel)
			if deriveErr != nil {
				s.recordOrchestrationError(ctx, task.ID, parent, deriveErr.Error())
				return agentID, prepared, subModelAssignmentRejection(agentID, deriveErr)
			}
			if !inherit {
				if err := s.store.CreateRuntimeSnapshot(ctx, snapshot); err != nil {
					return "", prepared, err
				}
				snapshotID = snapshot.ID
				inheritMain = false
			}
		} else if action.Backend != "" || action.ModelID != "" || action.ReasoningEffort != "" ||
			action.Filesystem != "" || action.Approval != "" {
			base, baseErr := s.store.RuntimeSnapshot(ctx, mainAgent.RuntimeConfigSnapshotID)
			if baseErr != nil {
				return "", prepared, baseErr
			}
			snapshot, deriveErr := s.deriveRuntimeSnapshot(ctx, task, base, UpdateAgentConfigInput{
				Backend: action.Backend, ModelID: action.ModelID, ReasoningEffort: action.ReasoningEffort,
				Filesystem: action.Filesystem, Approval: action.Approval,
			})
			if deriveErr != nil {
				s.recordOrchestrationError(ctx, task.ID, parent, deriveErr.Error())
				return "", prepared, nil
			}
			if !runtimeWithinMain(base, snapshot) {
				s.recordOrchestrationError(ctx, task.ID, parent, "sub-agent permissions exceed the main Agent security ceiling")
				return "", prepared, nil
			}
			if err := s.store.CreateRuntimeSnapshot(ctx, snapshot); err != nil {
				return "", prepared, err
			}
			snapshotID = snapshot.ID
			inheritMain = false
		}
		title := strings.TrimSpace(action.Title)
		if title == "" {
			title = "Sub-agent assignment"
		}
		now := s.now().UTC()
		if hook := s.taskAgentCreateHook.Load(); hook != nil {
			(*hook)()
		}
		outcome, err := s.store.CreateTaskAgentWithinLimit(ctx, domain.TaskAgent{
			TaskID: task.ID, AgentID: agentID, Role: "sub", Status: "idle", Title: title,
			RuntimeConfigSnapshotID: snapshotID, InheritMain: inheritMain, CreatedAt: now, UpdatedAt: now,
		})
		if err != nil {
			return "", prepared, err
		}
		switch outcome {
		case store.TaskAgentCreated:
			s.emit(ctx, task.ID, "agent", agentID, "task_agent_created", map[string]any{
				"agent_id": agentID, "title": title, "inherit_main": inheritMain,
			})
		case store.TaskAgentAlreadyExists:
			// A concurrent dispatcher created this agent after our list read.
			// Reuse it rather than failing or creating a duplicate slot.
		case store.TaskAgentLimitReached:
			// The limit read inside the transaction may differ from the snapshot
			// this dispatch started with (for example after an Owner downgrade),
			// so the event does not quote the cached numbers.
			s.recordOrchestrationError(ctx, task.ID, parent, "Agent limit reached: the Task is at its Max Agents limit")
			return "", prepared, ErrAgentLimitReached
		default:
			return "", prepared, fmt.Errorf("create task agent %s: unknown outcome %d", agentID, outcome)
		}
	} else if action.SubModel != nil {
		// An existing sub-agent takes the same path as collab_agent_config:
		// idle only, model settings only, never above Main's permissions.
		config := modelOnlySubConfig(*action.SubModel)
		if _, err := s.ApplyAgentConfig(ctx, task.ID, agentID, config); err != nil {
			s.recordOrchestrationError(ctx, task.ID, parent, err.Error())
			return agentID, prepared, subModelAssignmentRejection(agentID, err)
		}
	} else if action.Backend != "" || action.ModelID != "" || action.ReasoningEffort != "" ||
		action.Filesystem != "" || action.Approval != "" {
		_, err := s.UpdateAgentConfig(ctx, task.ID, agentID, UpdateAgentConfigInput{
			Backend: action.Backend, ModelID: action.ModelID, ReasoningEffort: action.ReasoningEffort,
			Filesystem: action.Filesystem, Approval: action.Approval,
		})
		if err != nil {
			s.recordOrchestrationError(ctx, task.ID, parent, err.Error())
			return "", prepared, nil
		}
	}
	if listed, ok := existing[agentID]; ok {
		if title := strings.TrimSpace(action.Title); title != "" && title != listed.Title {
			// Read the agent again: the upsert writes the whole row, and the
			// config change above may have just moved it to another runtime
			// snapshot. Writing the listed copy back would undo that change.
			if current, err := s.store.TaskAgent(ctx, task.ID, agentID); err == nil {
				current.Title = title
				current.UpdatedAt = s.now().UTC()
				_, _ = s.store.UpsertTaskAgent(ctx, current)
			}
		}
	}
	if hook := s.assignmentInsertHook; hook != nil {
		hook()
	}
	now := s.now().UTC()
	prepared.PreviousAssignmentSeq = sequence
	prepared.Item = domain.AgentInboxItem{
		ID: domain.NewID("inbox"), TaskID: task.ID, RoundID: parent.RoundID,
		TargetAgentID: agentID, SourceAgentID: "main", SourceKind: "assignment",
		SourceTurnID: parent.ID, Content: strings.TrimSpace(action.Assignment),
		Payload: map[string]any{
			"title": action.Title, "required": action.Required, "parent_turn_id": parent.ID,
			"collaboration_batch_id": collaborationBatchID,
		},
		Status: "pending", CreatedAt: now,
	}
	return agentID, prepared, nil
}

// modelOnlySubConfig reduces an input to the fields a sub-agent model edit may
// carry and marks it model-only. Permissions, proxy and stream settings are
// cleared here as well as rejected later, so no caller can pass them through
// by filling a field the MCP schema does not have.
func modelOnlySubConfig(input UpdateAgentConfigInput) UpdateAgentConfigInput {
	input.Filesystem, input.Approval = "", ""
	input.ProxyEnabled, input.StreamIdleTimeoutMS, input.StreamMaxRetries = nil, nil, nil
	input.subModelOnly = true
	return input
}

// deriveNewSubModelSnapshot resolves the runtime of a sub-agent that does not
// exist yet from Main's snapshot and a model-only selection. inherit reports
// that the result is Main's own runtime, so the new agent should follow Main
// instead of pinning a copy. The checks are the ones collab_agent_config
// applies to an existing sub-agent: the selection must resolve, stay within
// Main's permissions, and change nothing but the model settings.
func (s *Service) deriveNewSubModelSnapshot(
	ctx context.Context, task domain.Task, main domain.RuntimeConfigSnapshot, input UpdateAgentConfigInput,
) (snapshot domain.RuntimeConfigSnapshot, inherit bool, err error) {
	input = modelOnlySubConfig(input)
	if input.InheritMain != nil && *input.InheritMain {
		if input.AccountMode != "" || input.CodexAccountID != "" || input.AgyAccountID != nil || input.ClaudeAccountID != nil {
			return snapshot, false, wrapModelSelectionError(fmt.Errorf("inherit_main cannot specify an account selection"))
		}
		return main, true, nil
	}
	snapshot, err = s.deriveRuntimeSnapshot(ctx, task, main, input)
	if err != nil {
		return snapshot, false, wrapModelSelectionError(err)
	}
	if err := validateSubModelConfig(main, main, snapshot); err != nil {
		return snapshot, false, err
	}
	return snapshot, runtimeConfigEquivalent(main, snapshot), nil
}

// resolveAgentActionID mirrors the ID choice this path has always made: an
// explicit sub-agent ID is kept, while an omitted one takes the first free
// sub-NNN slot. Resolving before the duplicate check means the reported
// agent_id is the one the assignment would actually have used.
func resolveAgentActionID(existing map[string]domain.TaskAgent, action AgentAction, fallback int) string {
	agentID := normalizedSubAgentID(action.AgentID, fallback)
	if _, ok := existing[agentID]; ok {
		return agentID
	}
	for index := 1; ; index++ {
		candidate := fmt.Sprintf("sub-%03d", index)
		if _, used := existing[candidate]; used {
			continue
		}
		if strings.TrimSpace(action.AgentID) == "" || agentID == "main" {
			return candidate
		}
		return agentID
	}
}

func runtimeWithinMain(main, child domain.RuntimeConfigSnapshot) bool {
	mainFilesystem, mainApproval := parsePermissionsJSON(main.PermissionsJSON)
	childFilesystem, childApproval := parsePermissionsJSON(child.PermissionsJSON)
	return filesystemRank(childFilesystem) <= filesystemRank(mainFilesystem) &&
		approvalRank(childApproval) <= approvalRank(mainApproval)
}

func filesystemRank(value string) int {
	switch value {
	case "danger-full-access":
		return 2
	case "workspace-write":
		return 1
	default:
		return 0
	}
}

func approvalRank(value string) int {
	if value == "auto" {
		return 1
	}
	return 0
}

func (s *Service) recordOrchestrationError(ctx context.Context, taskID string, turn domain.Turn, message string) {
	_, _ = s.store.AddConversationItem(ctx, domain.ConversationItem{
		ID: domain.NewID("conversation"), TaskID: taskID, RoundID: turn.RoundID, TurnID: turn.ID,
		AgentID: "aha", StreamAgentID: "main", FromAgentID: "aha", ToAgentID: "main",
		RouteKind: "orchestration_error", Category: "error", Kind: "agent_action_rejected",
		Summary: message, CreatedAt: s.now().UTC(),
	})
	s.emitTurn(ctx, turn, "agent_action_rejected", map[string]any{"error": message})
}

func (s *Service) retryTurn(ctx context.Context, turn domain.Turn) bool {
	mainRetryable := turn.AgentID == "main" &&
		(turn.WaitingReason == waitingReasonBackendIdleTimeout || turn.WaitingReason == waitingReasonContextWindow)
	if turn.Status != domain.TurnFailed || turn.Attempt >= maxTurnAttempts ||
		turn.WaitingReason == waitingReasonClaudeBilling || turn.AgentID == "main" && !mainRetryable {
		return false
	}
	// An interrupted or otherwise settled Round must not accept a retry Turn.
	// A failed read is not a terminal signal: CreateAgentTurn re-checks the
	// Round inside its insert transaction and rejects the Turn there.
	if turn.RoundID != "" {
		if round, err := s.store.Round(ctx, turn.RoundID); err == nil && round.Status.Terminal() {
			return false
		} else if err != nil && !errors.Is(err, sql.ErrNoRows) {
			log.Printf("retry turn %s: read round %s: %v", turn.ID, turn.RoundID, err)
		}
	}
	if s.retryRoundCheckHook != nil {
		s.retryRoundCheckHook(turn.RoundID)
	}
	retry := turn
	retry.ID = domain.NewID("turn")
	retry.ParentTurnID = turn.ID
	retry.Attempt++
	retry.Status = domain.TurnQueued
	retry.WaitingReason = ""
	retry.BackendSessionID = ""
	retry.QueuedAt = s.now().UTC()
	retry.PreparedAt = time.Time{}
	retry.ContextReadyAt = time.Time{}
	retry.SessionReadyAt = time.Time{}
	retry.StartedAt = time.Time{}
	retry.FirstEventAt = time.Time{}
	retry.LastActivityAt = time.Time{}
	retry.StalledAt = time.Time{}
	retry.BackendFinishedAt = time.Time{}
	retry.FinishedAt = time.Time{}
	retry.ExitCode = nil
	retry.Result = ""
	retry.Error = ""
	retry.Usage = nil
	retry.PromptSnapshot = ""
	created, err := s.store.CreateAgentTurn(ctx, retry)
	if err != nil {
		if !errors.Is(err, store.ErrRoundTerminal) {
			log.Printf("retry turn %s: create retry: %v", turn.ID, err)
		}
		return false
	}
	_ = s.store.UpdateTaskAgentStatus(ctx, created.TaskID, created.AgentID, "queued", created.QueuedAt)
	_, _ = s.store.AddConversationItem(ctx, domain.ConversationItem{
		ID: domain.NewID("conversation"), TaskID: created.TaskID, RoundID: created.RoundID,
		TurnID: created.ID, AgentID: created.AgentID, StreamAgentID: created.AgentID,
		FromAgentID: "aha", ToAgentID: created.AgentID, RouteKind: "retry",
		Category: "update", Kind: "agent_retry",
		Summary:   fmt.Sprintf("%s 自动重试 Attempt %d", created.AgentID, created.Attempt),
		CreatedAt: created.QueuedAt,
	})
	s.emitTurn(ctx, created, "agent_turn_retrying", nil)
	s.updateOrchestrationRouteStatus(ctx, created)
	s.startTurn(created)
	return true
}

func (s *Service) afterTurnTerminal(ctx context.Context, task domain.Task, turn domain.Turn) {
	_ = s.store.MarkInboxBatchProcessed(ctx, turn.InboxBatchID, s.now().UTC())
	// Return unconfirmed live claims and child outcomes to their queues.
	_, _ = s.store.RequeueClaimedInboxForTurn(ctx, turn.ID)
	_ = s.store.MarkLiveInboxProcessedForTurn(ctx, turn.ID, s.now().UTC())
	if s.retryTurn(ctx, turn) {
		s.settleRound(ctx, task.ID, turn.RoundID)
		return
	}
	status := "idle"
	if turn.Status == domain.TurnFailed || turn.Status == domain.TurnBlocked {
		status = "failed"
	}
	if turn.Status == domain.TurnInterrupted {
		status = "interrupted"
	}
	// The Agent's next Turn may already exist when this callback runs. Its
	// status then belongs to that Turn, so the store keeps this write out.
	_, _ = s.store.UpdateTaskAgentStatusFromTurn(ctx, turn, status, s.now().UTC())
	if task.ID == petTaskID && turn.AgentID == "main" {
		// Settle tracked wakes now; the next inspection does it again if this fails.
		if err := s.reconcilePetWorkWakes(ctx, task.ID); err != nil {
			log.Printf("settle pet work wakes: %v", err)
		}
	}
	routedOutcome := false
	if turn.AgentID != "main" {
		routedOutcome = s.routeAgentOutcome(ctx, task, turn)
	} else {
		s.finalizeMainCollaboration(ctx, turn)
	}
	if _, _, err := s.scheduleAgent(ctx, task.ID, turn.AgentID); err != nil {
		s.scheduleCallbackRetry(task.ID, turn.AgentID, err)
	}
	if routedOutcome {
		s.scheduleMainAfterAgentResult(ctx, task.ID, turn.RoundID)
	}
	if task.ID == petTaskID && turn.AgentID == "main" && turn.Status == domain.TurnSucceeded {
		// A queued owner message may have arrived before a subsequent billing
		// failure. The earlier scan can run while that recovery is still live.
		s.retryPetNotesAfterRecovery(ctx, task.ID, turn.AgentID)
	}
	s.settleRound(ctx, task.ID, turn.RoundID)
}
