package app

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/agentapi"
	"github.com/ChinaKai/AHA2/internal/domain"
	workspacepkg "github.com/ChinaKai/AHA2/internal/workspace"
)

// ErrAgentCollaborationRequiresAuto reports a direct collaboration call from a
// Task that is not in auto collaboration mode. Single-agent mode has no
// dispatchable sub-agent surface; the error keeps the HTTP endpoint and the MCP
// facade refusing instead of returning a successful empty batch.
var ErrAgentCollaborationRequiresAuto = errors.New("collaboration requires auto mode")

// ErrAgentCollabMCPNothingQueued reports a syntactically valid submission that
// dispatched no sub-agent, for example because the Task already reached its
// Max Agents limit. The server-side cap is the authority; the tool must not
// report success for a batch it never created.
var ErrAgentCollabMCPNothingQueued = errors.New("no agent assignment was queued")

// ErrAgentCollabMCPBatchInvalid reports an empty batch identifier. Other Task,
// other Project and unknown batches all stay behind ErrAgentCallForbidden so
// the caller cannot probe for their existence.
var ErrAgentCollabMCPBatchInvalid = errors.New("collaboration batch id is invalid")

// ErrAgentCollabMCPInvalidInput reports an action list outside the existing
// HTTP contract (1 to 8 entries) or a missing required field. The MCP schema
// marks the same fields required, but the server rejects them itself rather
// than trusting the client to honor the schema.
var ErrAgentCollabMCPInvalidInput = errors.New("collaboration input is invalid")

// AgentCollabMCPAction is the action shape this domain accepts: who, what, and
// optionally which model and account the sub-agent runs on. The model fields
// are the ones collab_agent_config takes and are applied under the same
// model-only rule, so Main can pick the runtime when it first creates a
// sub-agent. The HTTP batches endpoint also accepts filesystem and approval
// overrides; this facade has no such fields, so a caller cannot move a
// sub-agent's permissions through the MCP surface. Pointer fields distinguish
// an omitted key from an empty value, so a missing agent_id/title/assignment is
// rejected instead of silently becoming an empty string.
type AgentCollabMCPAction struct {
	AgentID    *string `json:"agent_id"`
	Title      *string `json:"title"`
	Assignment *string `json:"assignment"`
	Required   *bool   `json:"required,omitempty"`
	AgentModelConfigInput
}

type AgentCollabMCPSubmitInput struct {
	Actions                 []AgentCollabMCPAction `json:"actions"`
	IntegrationInstructions *string                `json:"integration_instructions"`
}

type AgentCollabMCPSubmitResult struct {
	BatchID       string `json:"batch_id"`
	CreatedAgents int    `json:"created_agents"`
}

type AgentModelConfigInput struct {
	Backend         string  `json:"backend"`
	ModelSource     string  `json:"model_source"`
	ModelID         string  `json:"model_id"`
	WireModel       string  `json:"wire_model"`
	CodexAccountID  string  `json:"codex_account_id"`
	AgyAccountID    *string `json:"agy_account_id"`
	ClaudeAccountID *string `json:"claude_account_id"`
	AccountMode     string  `json:"account_mode"`
	ReasoningEffort string  `json:"reasoning_effort"`
	FastMode        *bool   `json:"fast_mode"`
	InheritMain     *bool   `json:"inherit_main"`
}

// selected reports whether the caller named any model setting. An action
// without one keeps the existing behavior: a new sub-agent follows Main and an
// existing one keeps its runtime.
func (input AgentModelConfigInput) selected() bool {
	return strings.TrimSpace(input.Backend) != "" || strings.TrimSpace(input.ModelSource) != "" ||
		strings.TrimSpace(input.ModelID) != "" || strings.TrimSpace(input.WireModel) != "" ||
		strings.TrimSpace(input.CodexAccountID) != "" || input.AgyAccountID != nil || input.ClaudeAccountID != nil ||
		strings.TrimSpace(input.AccountMode) != "" || strings.TrimSpace(input.ReasoningEffort) != "" ||
		input.FastMode != nil || input.InheritMain != nil
}

func (input AgentModelConfigInput) agentConfig() UpdateAgentConfigInput {
	return UpdateAgentConfigInput{
		Backend: strings.TrimSpace(input.Backend), ModelSource: strings.TrimSpace(input.ModelSource),
		ModelID: strings.TrimSpace(input.ModelID), WireModel: strings.TrimSpace(input.WireModel),
		CodexAccountID: strings.TrimSpace(input.CodexAccountID),
		AgyAccountID:   input.AgyAccountID, ClaudeAccountID: input.ClaudeAccountID,
		AccountMode:     strings.TrimSpace(input.AccountMode),
		ReasoningEffort: strings.TrimSpace(input.ReasoningEffort),
		FastMode:        input.FastMode, InheritMain: input.InheritMain,
	}
}

type AgentCollabMCPConfigInput struct {
	AgentID string `json:"agent_id"`
	AgentModelConfigInput
}

// AgentCollabMCPAllowed is the single gate for the collab domain MCP. The
// runtime injects the server only when this returns true, and every tool call
// re-checks it server-side. The Task's collaboration mode is the only switch:
// Main of an auto-mode Task has the domain on every Turn, whatever input
// started it. Channel context is deliberately not part of this gate — a Task
// bound to a group is still the owner's Task, and the owner turned
// collaboration on for it. The knowledge and workspace domains keep their own
// channel rule (agentMCPChannelBound). The pet Task is single-agent and stays
// outside.
func (s *Service) AgentCollabMCPAllowed(_ context.Context, call AgentCallContext) bool {
	return collabMCPInjected(call.Task, call.Turn.AgentID)
}

// collabMCPInjected is the one implementation behind AgentCollabMCPAllowed, the
// capabilities report and the runtime path, which has no AgentCallContext yet.
// agentID is the Agent the Turn runs as. It reads nothing but the Task, so the
// three callers cannot disagree.
func collabMCPInjected(task domain.Task, agentID string) bool {
	if task.ID == petTaskID || task.ProjectID == petProjectID {
		return false
	}
	return strings.TrimSpace(agentID) == "main" && task.CollaborationMode == "auto"
}

func (s *Service) agentCollabMCPContext(ctx context.Context, claims agentapi.Claims) (AgentCallContext, error) {
	call, err := s.AgentCallContext(ctx, claims, true)
	if err != nil {
		return AgentCallContext{}, err
	}
	if call.Task.ID == petTaskID || call.Task.ProjectID == petProjectID || strings.TrimSpace(call.Turn.AgentID) != "main" {
		return AgentCallContext{}, ErrAgentCallForbidden
	}
	if call.Task.CollaborationMode != "auto" {
		return AgentCallContext{}, ErrAgentCollaborationRequiresAuto
	}
	if !s.AgentCollabMCPAllowed(ctx, call) {
		return AgentCallContext{}, ErrAgentCallForbidden
	}
	return call, nil
}

func (s *Service) AgentCollabMCPConfig(ctx context.Context, claims agentapi.Claims, input AgentCollabMCPConfigInput) (AgentConfigUpdateResult, error) {
	call, err := s.agentCollabMCPContext(ctx, claims)
	if err != nil {
		return AgentConfigUpdateResult{}, err
	}
	agentID := strings.TrimSpace(input.AgentID)
	if agentID == "" {
		return AgentConfigUpdateResult{}, codedErrorf("invalid_arguments", http.StatusBadRequest, "agent_id is required")
	}
	config := input.agentConfig()
	config.subModelOnly = true
	return s.ApplyAgentConfig(ctx, call.Task.ID, agentID, config)
}

// AgentCollabMCPSubmit dispatches through the existing collaboration service,
// so duplicate detection, the agent cap, runtime ceiling checks and the
// single-agent refusal are the same server-side rules the HTTP endpoint uses.
// An action may name the sub-agent's model and account; a selection that is
// refused rejects that one action and leaves the others queued. It never starts
// an agent itself and exposes no cancellation, retry or agent-lifecycle
// operation.
func (s *Service) AgentCollabMCPSubmit(ctx context.Context, claims agentapi.Claims, input AgentCollabMCPSubmitInput) (AgentCollabMCPSubmitResult, error) {
	call, err := s.agentCollabMCPContext(ctx, claims)
	if err != nil {
		return AgentCollabMCPSubmitResult{}, err
	}
	if len(input.Actions) == 0 || len(input.Actions) > 8 || input.IntegrationInstructions == nil {
		return AgentCollabMCPSubmitResult{}, ErrAgentCollabMCPInvalidInput
	}
	actions := make([]AgentAction, 0, len(input.Actions))
	for _, action := range input.Actions {
		if action.AgentID == nil || action.Title == nil || action.Assignment == nil ||
			strings.TrimSpace(*action.Assignment) == "" {
			return AgentCollabMCPSubmitResult{}, ErrAgentCollabMCPInvalidInput
		}
		// The existing HTTP handler normalizes every action to required=true.
		// Keep that behavior instead of introducing a second default.
		item := AgentAction{
			AgentID: *action.AgentID, Title: *action.Title,
			Assignment: *action.Assignment, Required: true,
		}
		if action.selected() {
			config := modelOnlySubConfig(action.agentConfig())
			item.SubModel = &config
		}
		actions = append(actions, item)
	}
	batchID, created, err := s.spawnAgentTurns(
		ctx, call.Task, call.Turn, actions, strings.TrimSpace(*input.IntegrationInstructions),
	)
	if err != nil {
		var rejected *CollaborationAssignmentError
		if errors.As(err, &rejected) {
			return AgentCollabMCPSubmitResult{BatchID: rejected.BatchID, CreatedAgents: rejected.Created}, err
		}
		return AgentCollabMCPSubmitResult{}, err
	}
	if batchID == "" || created == 0 {
		// No batch row exists, so reporting success would make the model wait on
		// an identifier that can never resolve. The cap and the assignment
		// filters have already recorded an orchestration error.
		return AgentCollabMCPSubmitResult{}, ErrAgentCollabMCPNothingQueued
	}
	return AgentCollabMCPSubmitResult{BatchID: batchID, CreatedAgents: created}, nil
}

// AgentCollabMCPWait polls an existing batch through the HTTP wait service. The
// batch must belong to this Task and this Round; any other identifier is
// rejected as forbidden, so the tool cannot distinguish "another Task's batch"
// from "does not exist". A timeout is a normal result (Complete=false).
func (s *Service) AgentCollabMCPWait(ctx context.Context, claims agentapi.Claims, batchID string, after int64, timeout time.Duration) (domain.CollaborationProgress, error) {
	if _, err := s.agentCollabMCPContext(ctx, claims); err != nil {
		return domain.CollaborationProgress{}, err
	}
	if strings.TrimSpace(batchID) == "" {
		return domain.CollaborationProgress{}, ErrAgentCollabMCPBatchInvalid
	}
	return s.WaitAgentCollaboration(ctx, claims, batchID, after, timeout)
}

// CollabMCPRejection is the safe per-action rejection shape. The Chinese
// message from CollaborationAssignmentRejection is omitted: it can embed Turn
// identifiers, and the code/reason pair already tells the model what to do.
type CollabMCPRejection struct {
	AgentID string `json:"agent_id"`
	Code    string `json:"code"`
	Reason  string `json:"reason"`
}

func CollabMCPRejectionViews(items []CollaborationAssignmentRejection) []CollabMCPRejection {
	result := make([]CollabMCPRejection, 0, len(items))
	for _, item := range items {
		result = append(result, CollabMCPRejection{AgentID: item.AgentID, Code: item.Code, Reason: item.Reason})
	}
	return result
}

// AgentCollabRuntimeAgent is one Agent of the Task with the runtime it will
// use on its next Turn, so Main can see what a sub-agent currently runs on and
// confirm a selection it just made.
type AgentCollabRuntimeAgent struct {
	AgentID     string `json:"agent_id"`
	Role        string `json:"role"`
	InheritMain bool   `json:"inherit_main,omitempty"`
	AgentRuntimeConfigSummary
}

// AgentCollabRuntimeModel is one selectable catalog row. model_id is the value
// collab_batch_submit and collab_agent_config take; codex_account_id is set
// when the row belongs to one managed Codex account.
type AgentCollabRuntimeModel struct {
	ModelID          string   `json:"model_id,omitempty"`
	DisplayName      string   `json:"display_name,omitempty"`
	Backend          string   `json:"backend"`
	ModelSource      string   `json:"model_source"`
	WireModel        string   `json:"wire_model,omitempty"`
	ProviderName     string   `json:"provider_name,omitempty"`
	ReasoningEfforts []string `json:"reasoning_efforts,omitempty"`
	CodexAccountID   string   `json:"codex_account_id,omitempty"`
}

// AgentCollabRuntimeOptions is what Main needs to choose a sub-agent runtime:
// the Task's Agents, the model catalog and the three managed account pools.
// Accounts use the pet catalog's projection, so the same redaction applies: an
// ID, a display label, readiness and a quota summary — never a credential, a
// credential reference, an environment value, a proxy or an upstream error.
type AgentCollabRuntimeOptions struct {
	Agents         []AgentCollabRuntimeAgent `json:"agents"`
	Models         []AgentCollabRuntimeModel `json:"models"`
	CodexAccounts  []PetCodexAccountBrief    `json:"codex_accounts"`
	AgyAccounts    []PetAgyAccountBrief      `json:"agy_accounts"`
	ClaudeAccounts []PetClaudeAccountBrief   `json:"claude_accounts"`
}

// withNativeRuntimeModels adds the Claude and Agy native choices that have no
// stored row yet. A native row is written on first use, so a deployment that
// never ran a Claude Task would otherwise offer Main a Claude account and no
// model to run it on. These entries carry no model_id: Main selects them with
// model_source and wire_model, which is how the row gets created.
func (s *Service) withNativeRuntimeModels(ctx context.Context, models []AgentCollabRuntimeModel, workspaceID, backendFilter string) []AgentCollabRuntimeModel {
	listed := make(map[string]bool, len(models))
	for _, model := range models {
		listed[model.ModelSource+"\x00"+strings.ToLower(model.WireModel)] = true
	}
	add := func(item AgentCollabRuntimeModel) {
		key := item.ModelSource + "\x00" + strings.ToLower(item.WireModel)
		if item.WireModel == "" || listed[key] || (backendFilter != "" && item.Backend != backendFilter) {
			return
		}
		listed[key] = true
		models = append(models, item)
	}
	if workspace, err := s.store.Workspace(ctx, strings.TrimSpace(workspaceID)); err == nil {
		for _, option := range workspacepkg.ClaudeModelsFromCapabilities(workspace.Capabilities) {
			add(AgentCollabRuntimeModel{
				DisplayName: option.DisplayName, Backend: "claude", ModelSource: domain.ModelSourceClaudeNative,
				WireModel: strings.ToLower(strings.TrimSpace(option.WireModel)), ReasoningEfforts: option.SupportedEffortLevels,
			})
		}
	}
	add(AgentCollabRuntimeModel{
		DisplayName: claudeNativeDisplayName("default"), Backend: "claude",
		ModelSource: domain.ModelSourceClaudeNative, WireModel: "default",
	})
	add(AgentCollabRuntimeModel{
		DisplayName: "Antigravity CLI / default", Backend: "agy",
		ModelSource: domain.ModelSourceAgyNative, WireModel: "default",
	})
	return models
}

// AgentCollabMCPRuntimeOptions is the read-only half of choosing a sub-agent
// runtime. It runs behind the collab gate, reads stored state only and
// triggers no account refresh. backend narrows the model list; the account
// pools are always complete because an account is chosen by ID, not by model.
func (s *Service) AgentCollabMCPRuntimeOptions(ctx context.Context, claims agentapi.Claims, backendFilter string) (AgentCollabRuntimeOptions, error) {
	call, err := s.agentCollabMCPContext(ctx, claims)
	if err != nil {
		return AgentCollabRuntimeOptions{}, err
	}
	backendFilter = strings.ToLower(strings.TrimSpace(backendFilter))
	result := AgentCollabRuntimeOptions{
		Agents: []AgentCollabRuntimeAgent{}, Models: []AgentCollabRuntimeModel{},
		CodexAccounts: []PetCodexAccountBrief{}, AgyAccounts: []PetAgyAccountBrief{}, ClaudeAccounts: []PetClaudeAccountBrief{},
	}

	agents, err := s.store.ListTaskAgents(ctx, call.Task.ID)
	if err != nil {
		return AgentCollabRuntimeOptions{}, err
	}
	snapshotIDs := make([]string, 0, len(agents))
	for _, agent := range agents {
		if agent.RuntimeConfigSnapshotID != "" {
			snapshotIDs = append(snapshotIDs, agent.RuntimeConfigSnapshotID)
		}
	}
	snapshots, err := s.store.RuntimeSnapshotsByIDs(ctx, snapshotIDs)
	if err != nil {
		return AgentCollabRuntimeOptions{}, err
	}
	for _, agent := range agents {
		item := AgentCollabRuntimeAgent{AgentID: agent.AgentID, Role: agent.Role, InheritMain: agent.InheritMain}
		if snapshot, ok := snapshots[agent.RuntimeConfigSnapshotID]; ok {
			item.AgentRuntimeConfigSummary = summarizeRuntimeSnapshot(snapshot)
			item.ReasoningEffort, item.FastMode = snapshot.ReasoningEffort, &snapshot.FastMode
		}
		result.Agents = append(result.Agents, item)
	}

	models, err := s.store.ListModels(ctx)
	if err != nil {
		return AgentCollabRuntimeOptions{}, err
	}
	for _, model := range models {
		source := strings.TrimSpace(model.Source)
		if source == "" {
			source = domain.ModelSourceProvider
		}
		// A provider row without an environment group cannot start a Turn.
		if source == domain.ModelSourceProvider && model.DefaultEnvGroupID == "" {
			continue
		}
		if backendFilter != "" && strings.ToLower(strings.TrimSpace(model.Backend)) != backendFilter {
			continue
		}
		result.Models = append(result.Models, AgentCollabRuntimeModel{
			ModelID: model.ID, DisplayName: model.DisplayName, Backend: model.Backend, ModelSource: source,
			WireModel: model.WireModel, ProviderName: model.ProviderName, CodexAccountID: strings.TrimSpace(model.CodexAccountID),
			ReasoningEfforts: s.declaredReasoningEfforts(ctx, runtimeSelectionInput{
				WorkspaceID: call.Task.WorkspaceID, ModelSource: source, ModelID: model.ID,
				WireModel: model.WireModel, CodexAccountID: model.CodexAccountID,
			}),
		})
	}
	result.Models = s.withNativeRuntimeModels(ctx, result.Models, call.Task.WorkspaceID, backendFilter)

	now := s.now().UTC()
	codexAccounts, err := s.store.ListCodexAccounts(ctx)
	if err != nil {
		return AgentCollabRuntimeOptions{}, err
	}
	for _, account := range codexAccounts {
		if strings.EqualFold(strings.TrimSpace(account.Status), "deleted") {
			continue
		}
		result.CodexAccounts = append(result.CodexAccounts, projectPetCodexAccount(account, now))
	}
	var agyAccounts []domain.AgyAccount
	if s.agyAccounts != nil {
		agyAccounts, err = s.agyAccounts.List(ctx)
	} else {
		agyAccounts, err = s.store.ListAgyAccounts(ctx)
	}
	if err != nil {
		return AgentCollabRuntimeOptions{}, err
	}
	for _, account := range agyAccounts {
		if account.DeletionPending || strings.EqualFold(strings.TrimSpace(account.Status), domain.AgyAccountDeleted) {
			continue
		}
		result.AgyAccounts = append(result.AgyAccounts, projectPetAgyAccount(
			account, s.agyAccounts != nil, s.cachedAgyUsageForAccount(ctx, account.Email), now,
		))
	}
	if s.claudeAccounts != nil {
		claudeAccounts, err := s.claudeAccounts.List(ctx)
		if err != nil {
			return AgentCollabRuntimeOptions{}, err
		}
		for _, account := range claudeAccounts {
			if account.DeletionPending || strings.EqualFold(strings.TrimSpace(account.Status), domain.ClaudeAccountDeleted) {
				continue
			}
			result.ClaudeAccounts = append(result.ClaudeAccounts, projectPetClaudeAccount(account, true, now))
		}
	}
	return result, nil
}
