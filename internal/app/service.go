package app

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/url"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ChinaKai/AHA2/internal/agentapi"
	"github.com/ChinaKai/AHA2/internal/agyaccount"
	"github.com/ChinaKai/AHA2/internal/backend"
	"github.com/ChinaKai/AHA2/internal/claudeaccount"
	"github.com/ChinaKai/AHA2/internal/codexaccount"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/knowledgevault"
	"github.com/ChinaKai/AHA2/internal/prompt"
	"github.com/ChinaKai/AHA2/internal/proxyconfig"
	"github.com/ChinaKai/AHA2/internal/secrets"
	"github.com/ChinaKai/AHA2/internal/store"
	workspacepkg "github.com/ChinaKai/AHA2/internal/workspace"
)

type ExecutionRequest struct {
	Turn              domain.Turn
	Task              domain.Task
	Project           domain.Project
	Workspace         domain.Workspace
	Snapshot          domain.RuntimeConfigSnapshot
	Model             domain.Model
	EnvGroup          domain.EnvGroup
	Environment       map[string]string
	Prompt            string
	ProviderSessionID string
	// BackendSessionID is AHA's own session id, used to derive the per-session
	// home that keeps this run out of the operator's own backend state.
	BackendSessionID string
	AgyProfileDir    string
	// AgentAPIForward asks the runner to carry an AHA-side address into a workspace
	// that cannot dial AHA directly. Empty when no forward is needed.
	AgentAPIForward *workspacepkg.ReverseForward
	Filesystem      string
	Approval        string
	MCPServers      []backend.MCPServer
	MCPProxyExpose  backend.MCPProxyExpose
	AllowedTools    []string
	// LiveInbox is set for Claude and Codex Turns. Each adapter uses it whenever
	// the runner can stream stdin (Claude stream-json, Codex app-server
	// turn/steer) and falls back to the one-shot path otherwise.
	LiveInbox backend.LiveInbox
}

type ExecutionEvent struct {
	Type string
	Data map[string]any
}

// MemoryUpdate is one write to the Task state card. Every field is optional;
// a nil pointer leaves that part of the card as it is. Status, NextSteps and
// OpenQuestions replace what was there, constraints are added or removed one
// by one, lines are merged by ID, and a goal change is recorded in the same call.
type MemoryUpdate struct {
	CurrentGoal       *string                `json:"current_goal,omitempty"`
	GoalChangeType    string                 `json:"goal_change_type,omitempty"`
	GoalReason        string                 `json:"goal_reason,omitempty"`
	Status            *string                `json:"status,omitempty"`
	NextSteps         *[]string              `json:"next_steps,omitempty"`
	OpenQuestions     *[]string              `json:"open_questions,omitempty"`
	Lines             []domain.TaskLinePatch `json:"lines,omitempty"`
	AddConstraints    []string               `json:"add_constraints,omitempty"`
	RemoveConstraints []string               `json:"remove_constraints,omitempty"`
}

// Empty reports whether the update would change nothing.
func (update MemoryUpdate) Empty() bool {
	return update.CurrentGoal == nil && update.Status == nil && update.NextSteps == nil &&
		update.OpenQuestions == nil && update.Lines == nil && len(update.AddConstraints) == 0 && len(update.RemoveConstraints) == 0
}

type KnowledgeCandidate struct {
	EntryID       string  `json:"entry_id"`
	BaseRevision  int     `json:"base_revision"`
	Scope         string  `json:"scope"`
	ParentID      *string `json:"parent_id"`
	Slug          *string `json:"slug"`
	SortOrder     *int    `json:"sort_order"`
	IsIndex       *bool   `json:"is_index"`
	Type          string  `json:"type"`
	Title         string  `json:"title"`
	Body          string  `json:"body"`
	Confidence    float64 `json:"confidence"`
	ProductLineID string  `json:"product_line_id"`
	Reason        string  `json:"reason"`
}

type KnowledgeFeedback struct {
	EntryID string `json:"entry_id"`
	Kind    string `json:"kind"`
}

type AgentAction struct {
	AgentID         string `json:"agent_id"`
	Title           string `json:"title"`
	Assignment      string `json:"assignment"`
	Required        bool   `json:"required"`
	Backend         string `json:"backend"`
	ModelID         string `json:"model_id"`
	ReasoningEffort string `json:"reasoning_effort"`
	Filesystem      string `json:"filesystem"`
	Approval        string `json:"approval"`
	// SubModel is the model and account selection the collab MCP carries for
	// this sub-agent. It is never decoded from a request body: the MCP facade
	// builds it from its own schema, and it is applied under the same
	// model-only rule as collab_agent_config, so it cannot change permissions.
	SubModel *UpdateAgentConfigInput `json:"-"`
}

const (
	// CollaborationAssignmentDuplicate is the stable code for a rejected
	// collaboration action: the agent already has an assignment in this Turn,
	// or the same agent appears twice in one submitted batch.
	CollaborationAssignmentDuplicate = "collaboration_assignment_duplicate"

	CollaborationAssignmentDuplicateInBatch = "duplicate_in_batch"
	CollaborationAssignmentDuplicateInTurn  = "duplicate_in_turn"

	// CollaborationAssignmentModelRejected is the code for an action whose
	// requested model or account could not be applied. The sub-agent received
	// no assignment; Reason carries the stable code of the refusal.
	CollaborationAssignmentModelRejected = "collaboration_model_config_rejected"
)

// CollaborationAssignmentRejection describes one action that was not queued.
// It is both the per-action error and the value surfaced in the API response,
// so the rejected agent_id and reason cannot be lost between layers.
type CollaborationAssignmentRejection struct {
	AgentID string `json:"agent_id"`
	Code    string `json:"code"`
	Reason  string `json:"reason"`
	Message string `json:"message"`
}

func (r *CollaborationAssignmentRejection) Error() string {
	return fmt.Sprintf("%s: agent %s rejected (%s): %s", r.Code, r.AgentID, r.Reason, r.Message)
}

// CollaborationAssignmentError is returned when at least one action was
// rejected. A partial submission still carries the batch that was created and
// the agents that were queued, so the caller can tell the accepted work apart
// from the rejected actions instead of treating the whole call as either
// success or a no-op.
type CollaborationAssignmentError struct {
	BatchID  string                             `json:"batch_id,omitempty"`
	Created  int                                `json:"created_agents"`
	Accepted []string                           `json:"accepted_agents,omitempty"`
	Rejected []CollaborationAssignmentRejection `json:"rejected_agents"`
}

func (e *CollaborationAssignmentError) Error() string {
	agents := make([]string, 0, len(e.Rejected))
	for _, rejection := range e.Rejected {
		agents = append(agents, rejection.AgentID)
	}
	return fmt.Sprintf("%s: rejected agent(s) %s", e.Code(), strings.Join(agents, ", "))
}

// Code is the stable classification of the whole submission. A batch whose
// rejections are all duplicates keeps the code callers already handle; a
// refused model selection is named for what it is.
func (e *CollaborationAssignmentError) Code() string {
	for _, rejection := range e.Rejected {
		if rejection.Code == CollaborationAssignmentModelRejected {
			return CollaborationAssignmentModelRejected
		}
	}
	return CollaborationAssignmentDuplicate
}

func duplicateAssignmentRejection(agentID, turnID string) *CollaborationAssignmentRejection {
	return &CollaborationAssignmentRejection{
		AgentID: agentID,
		Code:    CollaborationAssignmentDuplicate,
		Reason:  CollaborationAssignmentDuplicateInTurn,
		Message: fmt.Sprintf("子 Agent %s 在当前 Main Turn（%s）已有 assignment 或刚被另一个请求派发。请先确认上一条终态结果。通过 inbox_wait 领取时，用 next_cursor 再轮询一次确认。", agentID, turnID),
	}
}

// subModelAssignmentRejection turns a refused model selection into a
// per-action rejection. Only the stable error code travels to the model; the
// message stays for the server log and the HTTP response.
func subModelAssignmentRejection(agentID string, err error) *CollaborationAssignmentRejection {
	reason := "model_config_failed"
	if coded, ok := AsCodedError(err); ok && strings.TrimSpace(coded.Code) != "" {
		reason = coded.Code
	}
	return &CollaborationAssignmentRejection{
		AgentID: agentID, Code: CollaborationAssignmentModelRejected, Reason: reason, Message: err.Error(),
	}
}

func withinBatchAssignmentRejection(agentID string) CollaborationAssignmentRejection {
	return CollaborationAssignmentRejection{
		AgentID: agentID,
		Code:    CollaborationAssignmentDuplicate,
		Reason:  CollaborationAssignmentDuplicateInBatch,
		Message: fmt.Sprintf("子 Agent %s 在同一协作批次中出现多次；每个 Agent 只能有一条 assignment。", agentID),
	}
}

type ExecutionResult struct {
	Reply                  string
	ExitCode               int
	ProviderSessionID      string
	AgyShutdownUnconfirmed bool
}

type Executor interface {
	Execute(context.Context, ExecutionRequest, func(ExecutionEvent)) (ExecutionResult, error)
}

// BackendBinaryResolver is implemented by an Executor that can name the command
// it will run for a backend. The SSH stdio helper uses it to read a Node
// backend script's shebang, which is a stronger guarantee than probing PATH.
type BackendBinaryResolver interface {
	BackendBinary(backend string) string
}

type PreparedWorkspace struct {
	Path         string
	BaseCommit   string
	Branch       string
	TargetBranch string
}

type WorkspacePreparer interface {
	Prepare(context.Context, domain.Workspace, string, string, string, string, string) (PreparedWorkspace, error)
}

type pinnedWorkspacePreparer interface {
	PrepareAtBase(context.Context, domain.Workspace, string, string, string, string, string) (PreparedWorkspace, error)
}

type SecretResolver interface {
	Get(string) (string, bool)
	PutMany(map[string]string) error
	DeleteMany([]string) error
}

type ProxyRuntime interface {
	ApplyEnvironment(context.Context, map[string]string) error
}

// PetChannelSender is implemented by the channel runtime. Owner-delegate
// channel sends are executed only after an owner approval, so the pet service
// needs a narrow send path that does not depend on an Agent API Turn token.
type PetChannelSender interface {
	SendPetTaskChannelMessage(ctx context.Context, send PetChannelSendRequest) (domain.ChannelDelivery, error)
	SetInstanceEnabled(ctx context.Context, ownerID, id string, enabled bool, expectedRevision int) (domain.ChannelInstance, error)
	ResetBinding(ctx context.Context, ownerID, id string, expectedRevision int) (domain.ChannelInstance, error)
	ArchiveInstance(ctx context.Context, ownerID, id string, expectedRevision int) (domain.ChannelInstance, error)
	PurgeInstance(ctx context.Context, ownerID, id string, expectedRevision int) (domain.ChannelInstance, error)
}

// PetChannelSendRequest is an Owner-approved pet send. ConversationID and
// RouteID are the target fixed when the approval was created; delivery
// rechecks that the same route is still active.
type PetChannelSendRequest struct {
	TaskID, TurnID, RequestID, Purpose, Message string
	ConversationID, RouteID                     string
	MentionIDs, AttachmentIDs                   []string
	At                                          time.Time
}

// PetSecurityApplier applies an owner-approved security settings change to the
// live HTTP gate, not just the database.
type PetSecurityApplier interface {
	ApplyPetSecuritySettings(ctx context.Context, validateOrigin bool, accessScope string) (domain.SecuritySettings, error)
}

// PetHardwareDisconnector closes live hardware terminals before the pet removes
// a resource after owner approval.
type PetHardwareDisconnector interface {
	Disconnect(taskID, hardwareID, transport string)
}

type Service struct {
	store             *store.Store
	secrets           SecretResolver
	executor          Executor
	preparer          WorkspacePreparer
	workspaceDetector func(context.Context, domain.Workspace) (domain.Workspace, error)
	hub               *EventHub
	now               func() time.Time
	// mcpToolFetch and mcpToolRefreshBudget are the tool-refresh seams: tests
	// substitute the fetch and shrink the probe budget so the timeout path
	// runs in milliseconds. A nil fetch uses the real transports; a
	// non-positive budget falls back to mcpToolRefreshTimeout.
	mcpToolFetch         func(context.Context, domain.MCPServer) ([]domain.MCPTool, error)
	mcpToolRefreshBudget time.Duration
	prompts              *prompt.Engine
	agyAccounts          *agyaccount.Manager
	claudeAccounts       *claudeaccount.Manager
	codex                *codexaccount.Manager
	proxyRuntime         ProxyRuntime
	petChannels          PetChannelSender
	documents            DocumentProvider
	petSecurity          PetSecurityApplier
	desktopMCPAvailable  func(string) bool
	petHardware          PetHardwareDisconnector
	// Heavy approvals run outside the HTTP request. The hook and timeout are
	// test seams: production leaves the hook nil and uses the default budget.
	petApprovalExecutionHook    func(context.Context, domain.PetApproval) error
	petApprovalExecutionTimeout time.Duration
	// assignmentInsertHook is a test seam: it runs after the duplicate
	// pre-check and all agent preparation, immediately before the inbox
	// insert. Tests use it to let two real dispatches race past the pre-check
	// and prove the unique index conflict is still reported instead of
	// silently dropping the second assignment. Production leaves it nil.
	assignmentInsertHook func()
	// taskAgentCreateHook is a test seam: it runs after a dispatch resolved a
	// new agent id and before the atomic create transaction. Tests use it to
	// hold every dispatch in that window and observe when the cached Task
	// snapshot meets the authoritative write. Production leaves it nil.
	taskAgentCreateHook atomic.Pointer[func()]
	// taskCollaborationCheckHook is a test seam: it runs after
	// UpdateTaskCollaboration validated the requested Max Agents against a read
	// of the agent count and before the store re-counts inside its write
	// transaction. Production leaves it nil.
	taskCollaborationCheckHook func()
	agentAPI                   *agentapi.Capabilities
	agentAPIURL                string
	// managedProcesses is the read-only process registry view used by the
	// workspace domain MCP. Starting and stopping a process stays on the
	// existing Agent process endpoints and is never reachable from this domain.
	managedProcesses ManagedProcessReader
	// knowledgeVault is the optional canary read source. Nil keeps every
	// project on the legacy knowledge tables. knowledgeVaultRuntimeRead is a
	// separate, default-off gate: the Web vault switch may be enabled while
	// Agent turns still read the legacy DB.
	knowledgeVault       knowledgeVaultBackend
	knowledgeBootstrapMu sync.Mutex
	// knowledgeSyncRecovery is the narrow syncer slice behind the pet's
	// recovery tool. The engine lives outside the app layer, so app only needs
	// to read its state and clear a pause without exposing the whole syncer.
	knowledgeSyncRecovery KnowledgeSyncRecovery
	// runtimeRead switches reads to the vault; runtimeWrite switches writes.
	// Both default to off and are independent: a vault-reading Turn still
	// writes the legacy tables unless runtimeWrite is explicitly enabled.
	knowledgeVaultRuntimeRead  bool
	knowledgeVaultRuntimeWrite bool
	// knowledgeLegacyDisabled is set once schema v143 removed the old
	// knowledge tables. It is atomic because the cutover endpoint can set it
	// in a live process while reads run on other goroutines.
	knowledgeLegacyDisabled atomic.Bool
	// agentKnowledgeBudget keeps the legacy fallback on the same per-Turn
	// write budget as the vault engine, which tracks its own counter durably.
	agentKnowledgeBudgetMu sync.Mutex
	agentKnowledgeBudget   map[string]legacyKnowledgeBudget
	// vaultSkillWarnOnce deduplicates expected-state vault skill diagnostics.
	// Infrastructure projects own no vault space, so a selected project skill
	// can never load; that is reported once instead of on every Turn.
	vaultSkillWarnOnce sync.Map
	buildVersion       string
	webVersion         string
	startedAt          time.Time

	// These four are detection seams. Production uses the workspace probe and
	// the real host enumeration; tests substitute them so address selection can be
	// exercised without an actual SSH host or the test machine's interfaces.
	agentAPIProbeFn          func(context.Context, domain.Workspace, string) error
	agentAPILocalHostsFn     func() []string
	agentAPIWorkspaceHostsFn func(context.Context, domain.Workspace) []string
	// agentAPIStdioProbeFn substitutes the SSH stdio detection stage so tests
	// can cover the order, the recorded result, and the fallback without a real
	// workspace and helper upload.
	agentAPIStdioProbeFn func(context.Context, domain.Workspace, string) (workspacepkg.AgentAPIStdioResult, error)
	// agentAPIStdioProbeBudget replaces agentAPIStdioDetectTimeout in tests so
	// the bounded-stage path runs in milliseconds. Zero uses the constant.
	agentAPIStdioProbeBudget time.Duration

	// activityMu guards the in-memory tool stream state behind TaskActivity.
	// It is separate from mu so emitting an event never waits on cancellation
	// bookkeeping (and vice versa).
	activityMu sync.Mutex
	activities map[string]*domain.TurnActivityState

	// firstMessageMu serializes sending a Task's first message between the
	// ways that send it: under its key (Start, a guide create, its replay
	// or recovery) and without it (a pet starting the draft). Each checks
	// for a message already saved before sending, so one never sends after
	// another saved its message and before that one's Turn exists. One
	// process serves a data directory (instancelock), so this lock covers it.
	firstMessageMu sync.Mutex

	mu         sync.Mutex
	cancels    map[string]context.CancelFunc
	runContext context.Context
	// At most one background batch Task delete runs at a time.
	taskDeleteMu        sync.Mutex
	taskDeleteRun       *taskDeleteRun
	runWG               sync.WaitGroup
	closing             bool
	settleMu            sync.Mutex
	roundRecoveryDone   bool              // guarded by settleMu
	billingRetryRound   string            // protected by mu, only after a failed return
	roundRetry          *time.Timer       // guarded by mu
	roundCloses         map[string]string // failed first writes, round ID to Task ID, guarded by mu
	scheduleRetryDelay  time.Duration
	scheduleRetries     map[scheduleRetryKey]*scheduleRetryState // guarded by mu
	scheduleMu          sync.Mutex
	worktreeLifecycleMu sync.Mutex
	preparationRetries  map[string]failedPreparation // guarded by worktreeLifecycleMu
	mergeMu             sync.Mutex
	mergeDelay          time.Duration
	mergeTimers         map[string]*time.Timer
	mergeReadFailures   map[string]int
	collaborationMu     sync.Mutex
	collaborationDelay  time.Duration
	collaborationTimers map[string]*time.Timer
	assistantMu         sync.Mutex
	petTaskMu           sync.Mutex
	petWorkbenchFilesMu sync.Mutex
	petInspectionMu     sync.Mutex
	// petObserveMu orders the pet's work observations: see petObserve.
	petObserveMu sync.Mutex
	// petWorkInspectionHook is a test seam called with "read" after an
	// inspection read its state, with "enqueue" before it queues its wake,
	// and during notification at "status-origin" (after commit), "status-note"
	// (before the read), "status-snapshot" (before item derivation) and
	// "status-deliver" / "status-exit" (delivery start and exit). "input-admitted" and
	// "round-before-write" bracket the writes competing for Task status.
	// "workspace-bound" and "billing-return" bracket recovery handoffs.
	// Production leaves it nil.
	petWorkInspectionHook func(stage string)
	petBrainMu            sync.Mutex
	petBrainAt            map[string]time.Time
	petAutonomyLast       time.Time
	petAutonomyNext       time.Time
	petBrainRuns          map[string][]time.Time
	onboardingMu          sync.Mutex
	// onboardingLookPathFn replaces the live CLI lookup in tests.
	onboardingLookPathFn func(string) (string, error)
	sharedContextMu      sync.Mutex
	sharedContexts       map[string]*sharedContextState
	latestShared         map[string]string

	// taskRuntimeLocks serializes runtime-config writes (Agent permissions,
	// collaboration limits) per Task with flows that must read those settings
	// and act on them atomically, such as starting the read-only setup Task.
	taskRuntimeLocks sync.Map

	// onboardingPetMu runs one setup-guide pet activation at a time, so a
	// failed activation's identity rollback cannot undo an overlapping one
	// that succeeded; a pet settings save takes it too, so a wake never
	// saves over a choice made after its check. onboardingPetSeededHook is a test seam that runs after
	// the identity is seeded and before the settings are saved.
	onboardingPetMu         sync.Mutex
	onboardingPetSeededHook func()

	// scheduleSnapshotHook is a test seam that runs after scheduleAgent has read
	// the pending inbox snapshot and before it claims it. Production leaves it nil.
	scheduleSnapshotHook func()
	// readRoundFailure is a test seam that forces a transient Round read failure
	// in the Main-result merge path. Production leaves it nil.
	readRoundFailure func(roundID string) error
	// retryRoundCheckHook is a test seam that runs after retryTurn's optimistic
	// Round read and before CreateAgentTurn re-checks the Round inside its
	// transaction. Production leaves it nil.
	retryRoundCheckHook func(roundID string)
	// agentAPIProxyStartFn is the SSH stdio setup seam. Production leaves it nil
	// and uses the real transport; tests substitute it to exercise the fallback
	// order without an SSH host.
	agentAPIProxyStartFn func(context.Context, domain.Workspace, domain.Task, string, string, string, string) (*workspacepkg.AgentAPIProxy, error)
}

func (s *Service) SetProxyRuntime(runtime ProxyRuntime) {
	s.proxyRuntime = runtime
}

func (s *Service) SetPetChannelSender(sender PetChannelSender) {
	s.petChannels = sender
}

func (s *Service) SetPetSecurityApplier(applier PetSecurityApplier) {
	s.petSecurity = applier
}

func (s *Service) SetPetHardwareDisconnector(disconnector PetHardwareDisconnector) {
	s.petHardware = disconnector
}

// SetPetApprovalExecutionHook replaces the executor for heavy owner approvals.
// It exists for integration tests that need a slow or failing execution to
// prove the HTTP request is accepted before the work finishes. Production
// leaves it nil so executePetApproval runs.
func (s *Service) SetPetApprovalExecutionHook(hook func(context.Context, domain.PetApproval) error) {
	s.petApprovalExecutionHook = hook
}

// SetTaskAgentCreateHook installs the test seam that runs before the atomic
// Task agent creation transaction. Production never sets it.
func (s *Service) SetTaskAgentCreateHook(hook func()) {
	if hook == nil {
		s.taskAgentCreateHook.Store(nil)
		return
	}
	s.taskAgentCreateHook.Store(&hook)
}

type sharedContextState struct {
	root         string
	scope        string
	refs         int
	repairFailed bool
}

func (s *Service) SetWorkspacePreparer(preparer WorkspacePreparer) {
	s.preparer = preparer
}

func (s *Service) SetWorkspaceDetector(detect func(context.Context, domain.Workspace) (domain.Workspace, error)) {
	s.workspaceDetector = detect
}

func (s *Service) SetClaudeAccountManager(manager *claudeaccount.Manager) {
	s.claudeAccounts = manager
}

func (s *Service) claudeAccountAvailable(ctx context.Context, id string) error {
	if s.claudeAccounts == nil {
		return claudeaccount.ErrUnavailable
	}
	return s.claudeAccounts.Select(ctx, id)
}

func (s *Service) SetAgyAccountManager(manager *agyaccount.Manager) {
	s.agyAccounts = manager
}

func (s *Service) agyAccountAvailable(ctx context.Context, id string) error {
	if s.agyAccounts == nil {
		return agyaccount.ErrAccountUnavailable
	}
	return s.agyAccounts.Select(ctx, id)
}

func (s *Service) SetCodexAccountManager(manager *codexaccount.Manager) {
	s.codex = manager
}

func (s *Service) SetAgentAPI(capabilities *agentapi.Capabilities, baseURL string) {
	s.agentAPI = capabilities
	s.agentAPIURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
}

// SetKnowledgeVault installs the optional canary read source. The allowlist is
// evaluated per Turn, but runtimeRead is a separate default-off gate: enabling
// the Web vault does not switch Agent knowledge or skills until the operator
// explicitly turns runtime reading on.
func (s *Service) SetKnowledgeVault(manager knowledgeVaultBackend, runtimeRead bool) {
	if vault, ok := manager.(*knowledgevault.Manager); ok && vault != nil && s.store != nil {
		vault.SetHelpedStore(s.store)
	}
	s.knowledgeVault = manager
	s.knowledgeVaultRuntimeRead = runtimeRead
	// Project creation happens through the store, which has no vault
	// dependency. Install the same live gate there so creating a project while
	// the vault is the read source no longer seeds legacy root indexes.
	if s.store != nil {
		s.store.SetLegacyKnowledgeRootsGuard(s.LegacyKnowledgeRootsEnabled)
	}
}

// SetBuildInfo lets the pet's read-only inspection snapshot report the same
// build identity as the HTTP server without reaching into internal/httpapi.
func (s *Service) SetBuildInfo(version, webVersion string, startedAt time.Time) {
	s.buildVersion = strings.TrimSpace(version)
	s.webVersion = strings.TrimSpace(webVersion)
	if s.webVersion == "" {
		s.webVersion = s.buildVersion
	}
	s.startedAt = startedAt
}

type CreateTaskInput struct {
	ID              string
	ProjectID       string
	WorkspaceID     string
	Title           string
	Request         string
	CurrentGoal     string
	TargetBranch    string
	BaseCommit      string
	BaseRef         string
	TaskBranch      string
	Isolation       string
	WorktreeDir     string
	Backend         string
	ModelSource     string
	ModelID         string
	WireModel       string
	CodexAccountID  string
	AgyAccountID    string
	ClaudeAccountID string
	AccountMode     string
	// RuntimeFallback marks the created Task's runtime as a temporary failover
	// choice (channel preparation). The next channel Round returns to the
	// configured primary; owner edits never set this flag.
	RuntimeFallback     bool
	ReasoningEffort     string
	FastMode            bool
	StreamIdleTimeoutMS *int
	StreamMaxRetries    *int
	Filesystem          string
	Approval            string
	ProxyEnabled        bool
	CollaborationMode   string
	MaxAgents           int
	KnowledgePolicy     string
	SkillIDs            []string
	// ApplyAutoSkills defaults to true. Web task creation pre-checks auto-attach
	// skills in the picker and explicitly disables this so a user's unchecked
	// selection is honoured; internal/API callers get the defaults.
	ApplyAutoSkills   *bool
	AgentCapabilities map[string]bool
	MCPServerIDs      []string
	StartMode         string
	// AllowSystemProject is reserved for trusted AHA services (channel runtime
	// and pet system task) that create Tasks inside system-managed projects.
	// It is never set from a user/agent HTTP payload.
	AllowSystemProject bool
	// ChannelGroupWorkspace lets the channel runtime create a group host Task
	// in its channel Project while it reads a business Workspace of another
	// Project (channel_group_access). Only a read-only, never-approve,
	// single-Agent Task in a channel Project may use it, and the Workspace must
	// be selectable for a group. Trusted callers only, like AllowSystemProject.
	ChannelGroupWorkspace bool
}

func NewService(database *store.Store, secretStore *secrets.FileStore, executor Executor) *Service {
	// Keep a missing secret store as a nil interface. Assigning the typed nil
	// pointer would make s.secrets != nil true and panic on Get.
	var secretResolver SecretResolver
	if secretStore != nil {
		secretResolver = secretStore
	}
	return &Service{
		store:                database,
		secrets:              secretResolver,
		executor:             executor,
		workspaceDetector:    workspacepkg.Detect,
		hub:                  NewEventHub(),
		now:                  time.Now,
		mcpToolRefreshBudget: mcpToolRefreshTimeout,
		prompts:              prompt.NewEngine(database),
		cancels:              map[string]context.CancelFunc{},
		runContext:           context.Background(),
		activities:           map[string]*domain.TurnActivityState{},
		mergeDelay:           time.Second,
		mergeTimers:          map[string]*time.Timer{},
		mergeReadFailures:    map[string]int{},
		scheduleRetries:      map[scheduleRetryKey]*scheduleRetryState{},
		collaborationDelay:   350 * time.Millisecond,
		collaborationTimers:  map[string]*time.Timer{},
		sharedContexts:       map[string]*sharedContextState{},
		latestShared:         map[string]string{},

		agentAPIProbeFn:          workspacepkg.ProbeAgentAPIThroughForward,
		agentAPILocalHostsFn:     localAgentAPIHosts,
		agentAPIWorkspaceHostsFn: workspacepkg.AgentAPIHostCandidates,
	}
}

func (s *Service) SetRunContext(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closing && len(s.cancels) == 0 {
		s.runContext = ctx
	}
}

func (s *Service) Shutdown(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	s.mu.Lock()
	s.closing = true
	if s.roundRetry != nil {
		s.roundRetry.Stop()
	}
	cancels := make([]context.CancelFunc, 0, len(s.cancels)+len(s.scheduleRetries))
	for key, retry := range s.scheduleRetries {
		if retry.timer != nil {
			retry.timer.Stop()
			retry.timer = nil
		}
		if retry.cancel != nil {
			cancels = append(cancels, retry.cancel)
		}
		delete(s.scheduleRetries, key)
	}
	for _, cancel := range s.cancels {
		cancels = append(cancels, cancel)
	}
	s.mu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
	s.stopTaskDeleteJob()
	s.collaborationMu.Lock()
	for parentTurnID, timer := range s.collaborationTimers {
		timer.Stop()
		delete(s.collaborationTimers, parentTurnID)
	}
	s.collaborationMu.Unlock()
	done := make(chan struct{})
	go func() {
		s.runWG.Wait()
		// A sweep already writing a watched outcome still needs the listener.
		s.StopPetTaskNotifications()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Service) Hub() *EventHub {
	return s.hub
}

func (s *Service) CreateTask(ctx context.Context, input CreateTaskInput) (domain.Task, error) {
	input.Title = strings.TrimSpace(input.Title)
	input.Request = strings.TrimSpace(input.Request)
	if input.Title == "" || input.Request == "" {
		return domain.Task{}, fmt.Errorf("task title and request are required")
	}
	startMode := strings.TrimSpace(input.StartMode)
	if startMode == "" {
		startMode = "immediate"
	}
	if startMode != "immediate" && startMode != "manual" {
		return domain.Task{}, fmt.Errorf("invalid task start mode")
	}
	project, err := s.store.Project(ctx, input.ProjectID)
	if err != nil {
		return domain.Task{}, fmt.Errorf("project: %w", err)
	}
	workspace, err := s.store.Workspace(ctx, input.WorkspaceID)
	if err != nil {
		return domain.Task{}, fmt.Errorf("workspace: %w", err)
	}
	if workspace.ProjectID != project.ID {
		if !input.ChannelGroupWorkspace {
			return domain.Task{}, fmt.Errorf("workspace does not belong to project")
		}
		if err := s.validateChannelGroupTaskInput(ctx, project, workspace, input); err != nil {
			return domain.Task{}, err
		}
	}
	if domain.IsSystemManagedProject(project) && !input.AllowSystemProject {
		return domain.Task{}, fmt.Errorf("系统托管的项目不允许创建普通任务")
	}
	isolation := strings.TrimSpace(input.Isolation)
	worktreeDir := strings.TrimSpace(input.WorktreeDir)
	if project.ProjectType != "git" {
		isolation = "inplace"
	}
	if isolation == "" {
		isolation = "inplace"
	}
	if isolation != "worktree" && isolation != "inplace" {
		return domain.Task{}, fmt.Errorf("invalid task isolation")
	}
	if isolation == "inplace" {
		worktreeDir = ""
		input.TargetBranch = ""
		input.TaskBranch = ""
	} else if worktreeDir == "" {
		worktreeDir = workspacepkg.DefaultWorktreeDir(workspace)
	}
	selection := runtimeSelectionInput{
		WorkspaceID: workspace.ID, Backend: input.Backend, ModelSource: input.ModelSource, ModelID: input.ModelID,
		WireModel: input.WireModel, CodexAccountID: input.CodexAccountID, AgyAccountID: strings.TrimSpace(input.AgyAccountID), ClaudeAccountID: strings.TrimSpace(input.ClaudeAccountID), AccountMode: strings.TrimSpace(input.AccountMode),
	}
	model, envGroup, accountID, err := s.resolveRuntimeSelection(ctx, selection)
	if err != nil {
		return domain.Task{}, err
	}
	now := s.now().UTC()
	streamIdleTimeoutMS := domain.DefaultTaskStreamIdleTimeoutMS
	if input.StreamIdleTimeoutMS != nil {
		streamIdleTimeoutMS = *input.StreamIdleTimeoutMS
	}
	streamMaxRetries := domain.DefaultTaskStreamMaxRetries
	if input.StreamMaxRetries != nil {
		streamMaxRetries = *input.StreamMaxRetries
	}
	if err := validateCodexStreamSettings(streamIdleTimeoutMS, streamMaxRetries); err != nil {
		return domain.Task{}, err
	}
	snapshot := domain.RuntimeConfigSnapshot{
		ID:               domain.NewID("runtime"),
		WorkspaceID:      workspace.ID,
		Backend:          model.Backend,
		ModelID:          model.ID,
		WireModel:        model.WireModel,
		EnvGroupID:       envGroup.ID,
		EnvGroupRevision: envGroup.Revision,
		CodexAccountID:   accountID,
		AgyAccountID:     selection.AgyAccountID, ClaudeAccountID: selection.ClaudeAccountID,
		AccountMode:         selection.snapshotAccountMode(envGroup.ID, accountID),
		ProxyEnabled:        input.ProxyEnabled,
		ReasoningEffort:     input.ReasoningEffort,
		FastMode:            input.FastMode,
		StreamIdleTimeoutMS: streamIdleTimeoutMS,
		StreamMaxRetries:    streamMaxRetries,
		PermissionsJSON:     permissionsJSON(input.Filesystem, input.Approval),
		Fallback:            input.RuntimeFallback,
		CreatedAt:           now,
	}
	if snapshot.ReasoningEffort == "" {
		snapshot.ReasoningEffort = model.DefaultEffort
	}
	collaborationMode, err := validateCollaborationMode(input.CollaborationMode)
	if err != nil {
		return domain.Task{}, err
	}
	if input.ApplyAutoSkills == nil || *input.ApplyAutoSkills {
		input.SkillIDs = mergeSkillIDs(input.SkillIDs, s.vaultAutoAttachSkillKeys(ctx, project.ID))
	}
	allowUnavailableVault := false
	if len(input.SkillIDs) > 0 {
		scope := "project"
		if domain.IsSystemManagedProject(project) {
			scope = "global"
		}
		read := s.knowledgeReadDecision(scope, project.ID)
		allowUnavailableVault = project.KnowledgeState == domain.KnowledgeStateError || !read.Vault || read.Err != nil
	}
	skillIDs, err := s.validateTaskSkillIDs(ctx, input.ID, project.ID, input.SkillIDs, allowUnavailableVault)
	if err != nil {
		return domain.Task{}, err
	}
	mcpServerIDs, err := s.normalizeTaskMCPServers(ctx, project, input.MCPServerIDs)
	if err != nil {
		return domain.Task{}, err
	}
	if baseRef := strings.TrimSpace(input.BaseRef); baseRef != "" {
		if isolation != "worktree" {
			return domain.Task{}, fmt.Errorf("base_ref requires Git worktree isolation")
		}
		if _, ok := s.preparer.(pinnedWorkspacePreparer); !ok {
			return domain.Task{}, fmt.Errorf("workspace preparer does not support base_ref")
		}
		s.loadWorkspaceSSHPassword(&workspace)
		input.BaseCommit, err = workspacepkg.ResolveWorktreeBase(ctx, workspace, baseRef)
		if err != nil {
			return domain.Task{}, redactWorkspaceSSHError(workspace, err)
		}
	}
	taskStatus := domain.TaskPreparing
	if startMode == "manual" {
		taskStatus = domain.TaskDraft
	}
	// Most callers let the request double as the goal. The Pet Task supplies a
	// stable mission goal while keeping its introduction as the request.
	currentGoal := strings.TrimSpace(input.CurrentGoal)
	if currentGoal == "" {
		currentGoal = input.Request
	}
	task := domain.Task{
		ID:                      input.ID,
		ProjectID:               project.ID,
		WorkspaceID:             workspace.ID,
		Title:                   input.Title,
		OriginalRequest:         input.Request,
		CurrentGoal:             currentGoal,
		Status:                  taskStatus,
		TargetBranch:            input.TargetBranch,
		BaseCommit:              input.BaseCommit,
		TaskBranch:              input.TaskBranch,
		Isolation:               isolation,
		WorktreeDir:             worktreeDir,
		RuntimeConfigSnapshotID: snapshot.ID,
		CollaborationMode:       collaborationMode,
		MaxAgents:               input.MaxAgents,
		KnowledgePolicy:         normalizeKnowledgePolicy(input.KnowledgePolicy),
		SkillIDs:                skillIDs,
		AgentCapabilities:       input.AgentCapabilities,
		MCPServerIDs:            mcpServerIDs,
		CreatedAt:               now,
		UpdatedAt:               now,
	}
	if task.MaxAgents < 1 {
		task.MaxAgents = 3
	}
	created, err := s.store.CreateTaskWithSnapshot(ctx, snapshot, task)
	if err != nil {
		return domain.Task{}, err
	}
	task = created
	if startMode == "manual" {
		s.emit(ctx, task.ID, "task", task.ID, "task_created", map[string]any{"title": task.Title, "workspace_id": task.WorkspaceID, "start_mode": startMode})
		return task, nil
	}
	return s.prepareAndActivateTask(ctx, workspace, task, "task_created")
}

// StartTask activates a manually-created Draft exactly once. The status
// compare-and-swap happens before workspace preparation so concurrent start
// requests cannot create duplicate worktrees or initial Turns.
func (s *Service) StartTask(ctx context.Context, taskID string) (domain.Task, error) {
	task, err := s.store.Task(ctx, strings.TrimSpace(taskID))
	if err != nil {
		return domain.Task{}, err
	}
	if task.Status != domain.TaskDraft {
		return task, fmt.Errorf("task is not a draft")
	}
	workspace, err := s.store.Workspace(ctx, task.WorkspaceID)
	if err != nil {
		return domain.Task{}, fmt.Errorf("workspace: %w", err)
	}
	now := s.now().UTC()
	if err := s.store.UpdateTaskStatus(ctx, task.ID, domain.TaskDraft, domain.TaskPreparing, timeString(now), ""); err != nil {
		return domain.Task{}, err
	}
	task.Status = domain.TaskPreparing
	return s.prepareAndActivateTask(ctx, workspace, task, "task_started")
}

// A failed binding write may leave a real worktree on disk. Retain
// the returned binding for a same-process retry. After restart only a
// committed binding may be reused.
type failedPreparation struct {
	created     time.Time
	workspaceID string
	binding     *PreparedWorkspace
}

func (s *Service) failedPreparationFor(task domain.Task) (failedPreparation, bool) {
	retry, ok := s.preparationRetries[task.ID]
	if !ok || retry.workspaceID != task.WorkspaceID || !retry.created.Equal(task.CreatedAt) {
		return failedPreparation{}, false
	}
	return retry, true
}

func (s *Service) prepareAndActivateTask(ctx context.Context, workspace domain.Workspace, task domain.Task, eventType string) (domain.Task, error) {
	now := s.now().UTC()
	// A blocked first start is retried only on explicit reopen. Reuse a
	// binding already saved by an earlier attempt.
	reopening := eventType == "task_reopened"
	var retry failedPreparation
	if reopening {
		retry, _ = s.failedPreparationFor(task)
	}
	// Once this attempt has stopped, return ownership to an explicit
	// reopen, even if the request was cancelled. If the failure write also
	// fails, remember that this process no longer owns a live preparation.
	fail := func(cause error, binding *PreparedWorkspace) (domain.Task, error) {
		failureCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		// Reopen already owns this lock. A concurrent explicit reopen may
		// see the failure only after the binding and fallback state agree.
		if !reopening {
			s.worktreeLifecycleMu.Lock()
			defer s.worktreeLifecycleMu.Unlock()
		}
		err := s.store.UpdateTaskStatus(failureCtx, task.ID, domain.TaskPreparing, domain.TaskBlocked, timeString(s.now().UTC()), "")
		if err != nil || binding != nil {
			if s.preparationRetries == nil {
				s.preparationRetries = make(map[string]failedPreparation)
			}
			s.preparationRetries[task.ID] = failedPreparation{created: task.CreatedAt, workspaceID: task.WorkspaceID, binding: binding}
		} else {
			delete(s.preparationRetries, task.ID)
		}
		if err != nil {
			return task, errors.Join(cause, fmt.Errorf("record failed preparation: %w", err))
		}
		task.Status = domain.TaskBlocked
		s.emit(failureCtx, task.ID, "task", task.ID, "task_workspace_failed", map[string]any{"error": cause.Error()})
		return task, cause
	}
	if reopening && task.TaskWorkspacePath == "" && retry.binding == nil && s.preparer == nil {
		return fail(fmt.Errorf("无法恢复工作区：Workspace 准备器不可用"), nil)
	}
	if (s.preparer != nil || retry.binding != nil) && (!reopening || task.TaskWorkspacePath == "") {
		var prepared PreparedWorkspace
		var prepareErr error
		if retry.binding != nil {
			prepared = *retry.binding
		} else {
			s.loadWorkspaceSSHPassword(&workspace)
			if pinned, ok := s.preparer.(pinnedWorkspacePreparer); ok && task.Isolation == "worktree" && task.BaseCommit != "" {
				prepared, prepareErr = pinned.PrepareAtBase(ctx, workspace, task.ID, task.TargetBranch, task.TaskBranch, task.WorktreeDir, task.BaseCommit)
			} else {
				prepared, prepareErr = s.preparer.Prepare(ctx, workspace, task.ID, task.TargetBranch, task.TaskBranch, task.Isolation, task.WorktreeDir)
			}
		}
		if prepareErr != nil {
			return fail(fmt.Errorf("prepare task workspace: %w", redactWorkspaceSSHError(workspace, prepareErr)), nil)
		}
		if strings.TrimSpace(prepared.Path) == "" {
			return fail(errors.New("prepare task workspace: missing workspace path"), nil)
		}
		if prepared.TargetBranch == "" {
			prepared.TargetBranch = task.TargetBranch
		}
		if err := s.store.UpdateTaskWorkspace(ctx, task.ID, prepared.Path, prepared.BaseCommit, prepared.Branch, prepared.TargetBranch, timeString(now)); err != nil {
			return fail(err, &prepared)
		}
		task.TaskWorkspacePath, task.BaseCommit, task.TaskBranch, task.TargetBranch = prepared.Path, prepared.BaseCommit, prepared.Branch, prepared.TargetBranch
	}
	if reopening {
		delete(s.preparationRetries, task.ID)
	}
	s.petWorkStage("workspace-bound")
	if err := s.store.UpdateTaskStatus(ctx, task.ID, task.Status, domain.TaskActive, timeString(now), ""); err != nil {
		return fail(err, nil)
	}
	if reopening {
		s.recordTaskLifecycleGoalEvent(ctx, task, "reopen", "Task 重新打开（系统记录）")
	}
	task.Status = domain.TaskActive
	s.emit(ctx, task.ID, "task", task.ID, eventType, map[string]any{"title": task.Title, "workspace_id": task.WorkspaceID})
	// A Web submission may have queued input during preparation. Submissions
	// committed after activation also schedule themselves. The inbox claim
	// arbitrates both schedulers and StartTaskFirstMessage.
	readyCtx, cancel := terminalWriteContext()
	defer cancel()
	agents, err := s.store.PendingInboxAgents(readyCtx, task.ID)
	if err != nil {
		return task, fmt.Errorf("read prepared task inbox: %w", err)
	}
	for _, agent := range agents {
		if _, _, err := s.scheduleAgent(readyCtx, task.ID, agent); err != nil {
			return task, fmt.Errorf("schedule prepared task input: %w", err)
		}
	}
	return task, nil
}

// normalizeKnowledgePolicy keeps the retired "inherit" value working as the
// Task's enabled switch. Project-level KnowledgePolicy is no longer a Task
// inheritance source; it stays for project-space and pet submission rules.
func normalizeKnowledgePolicy(value string) string {
	switch strings.TrimSpace(value) {
	case "disabled":
		return "disabled"
	default:
		// "enabled", "inherit" and any unknown legacy value all run as enabled.
		return "enabled"
	}
}

func knowledgeEnabled(_ domain.Project, task domain.Task) bool {
	return domain.KnowledgeEnabled(task)
}

func (s *Service) validateTaskSkillIDs(ctx context.Context, taskID, projectID string, ids []string, allowUnavailableVault bool) ([]string, error) {
	// The Pet Task is the owner's system administrator: it may select any
	// project's skills even though project_pet itself has no vault space. Every
	// other Task keeps the project-scoped rule, so neither a system project nor
	// a caller-chosen id can use this as a permission bypass.
	petTask := taskID == petTaskID && projectID == petProjectID
	result := make([]string, 0, len(ids))
	seen := map[string]bool{}
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		// Skills are vault-only after the cutover. A legacy skills-table id is
		// never resolved or rewritten: it is reported as unavailable so the
		// caller reselects a vault package instead of resurrecting old content.
		if !knowledgevault.IsVaultSkillID(id) {
			return nil, fmt.Errorf("skill %s is unavailable: legacy skill ids no longer resolve after the vault cutover", id)
		}
		var unavailable error
		if petTask {
			if !s.vaultSkillExistsForPet(ctx, id) {
				unavailable = fmt.Errorf("vault skill %s is unavailable for the pet Task", id)
			}
		} else if !s.vaultSkillExistsInProject(ctx, projectID, id) {
			unavailable = fmt.Errorf("vault skill %s is unavailable for this project", id)
		}
		if unavailable != nil {
			if !allowUnavailableVault {
				return nil, unavailable
			}
			log.Printf("project %s: %v; keeping the selection for future Turns", projectID, unavailable)
		}
		result = append(result, id)
	}
	return result, nil
}

func mergeSkillIDs(existing, extra []string) []string {
	seen := make(map[string]bool, len(existing)+len(extra))
	result := make([]string, 0, len(existing)+len(extra))
	for _, group := range [][]string{existing, extra} {
		for _, id := range group {
			id = strings.TrimSpace(id)
			if id == "" || seen[id] {
				continue
			}
			seen[id] = true
			result = append(result, id)
		}
	}
	return result
}

func (s *Service) UpdateTaskSkills(ctx context.Context, taskID string, ids []string) (domain.Task, error) {
	task, err := s.store.Task(ctx, taskID)
	if err != nil {
		return domain.Task{}, err
	}
	validated, err := s.validateTaskSkillIDs(ctx, taskID, task.ProjectID, ids, false)
	if err != nil {
		return domain.Task{}, err
	}
	if err := s.store.UpdateTaskSkills(ctx, taskID, validated, timeString(s.now().UTC())); err != nil {
		return domain.Task{}, err
	}
	return s.store.Task(ctx, taskID)
}

func (s *Service) activeTaskSkills(ctx context.Context, task domain.Task) []domain.Skill {
	vaultIDs := make([]string, 0, len(task.SkillIDs))
	for _, id := range task.SkillIDs {
		if !knowledgevault.IsVaultSkillID(id) {
			// A historical Task may still store a legacy id. It has no vault
			// package after the cutover, so it stays unavailable instead of
			// falling back to the legacy skills table.
			log.Printf("task %s skill %s is a legacy id and is unavailable after the vault cutover", task.ID, id)
			continue
		}
		vaultIDs = append(vaultIDs, id)
	}
	if task.ID == petTaskID && task.ProjectID == petProjectID {
		// The Pet Task is the system administrator view: its explicit selection
		// may reference any project's vault package. The normal infrastructure
		// path stays global-only for every other system project.
		return s.vaultPetTaskSkills(ctx, vaultIDs)
	}
	return s.vaultTaskSkills(ctx, task.ProjectID, vaultIDs)
}

func (s *Service) SubmitMessage(ctx context.Context, taskID, content string) (domain.Turn, error) {
	return s.SubmitAgentMessageWithAttachments(ctx, taskID, "main", content, nil)
}

func (s *Service) SubmitAgentMessage(ctx context.Context, taskID, agentID, content string) (domain.Turn, error) {
	return s.SubmitAgentMessageWithAttachments(ctx, taskID, agentID, content, nil)
}

func (s *Service) SubmitAgentMessageWithAttachments(ctx context.Context, taskID, agentID, content string, attachmentIDs []string) (domain.Turn, error) {
	return s.submitMessageWithSource(ctx, taskID, agentID, content, attachmentIDs, "", "", "", nil, "owner", "owner_message", false)
}

// SubmitOwnerWebMessageWithAttachments is for the authenticated Owner message
// endpoints. The server assigns provenance independently of the request body.
func (s *Service) SubmitOwnerWebMessageWithAttachments(ctx context.Context, taskID, agentID, content string, attachmentIDs []string) (domain.Turn, error) {
	return s.submitMessageWithSource(ctx, taskID, agentID, content, attachmentIDs, "", "", "", nil, "owner", domain.OwnerWebMessageSource, false)
}

// SubmitPetDelegatedMessage writes a target task message that is visibly from
// the pet, not from the owner. It uses the same Turn pipeline while keeping the
// source distinct so the target Agent does not inherit owner identity.
func (s *Service) SubmitPetDelegatedMessage(ctx context.Context, taskID, content string) (domain.Turn, error) {
	return s.SubmitPetDelegatedMessageWithAttachments(ctx, taskID, content, nil)
}

func (s *Service) SubmitPetDelegatedMessageWithAttachments(ctx context.Context, taskID, content string, attachmentIDs []string) (domain.Turn, error) {
	return s.submitMessageWithSource(ctx, taskID, "main", content, attachmentIDs, "", "", "", nil, "pet", "pet_delegate_message", false)
}

func (s *Service) SubmitChannelMessage(ctx context.Context, receiptID, receiptLeaseID, conversationID, taskID, content string, provenance map[string]any) (domain.Turn, error) {
	return s.SubmitChannelMessageWithAttachments(ctx, receiptID, receiptLeaseID, conversationID, taskID, content, provenance, nil)
}

func (s *Service) SubmitChannelMessageWithAttachments(ctx context.Context, receiptID, receiptLeaseID, conversationID, taskID, content string, provenance map[string]any, attachmentIDs []string) (domain.Turn, error) {
	return s.submitMessageWithSource(ctx, taskID, "main", content, attachmentIDs, receiptID, receiptLeaseID, conversationID, provenance, "owner", "owner_message", false)
}

// submitMessageWithSource enqueues a user message and schedules the Agent.
// channelContinuation references an already-processed receipt instead of
// consuming a fresh one, for decisions made outside the channel.
func (s *Service) submitMessageWithSource(ctx context.Context, taskID, agentID, content string, attachmentIDs []string, channelReceiptID, channelReceiptLeaseID, channelConversationID string, channelProvenance map[string]any, sender, sourceKind string, channelContinuation bool) (domain.Turn, error) {
	result, err := s.submitMessageWithSourceResult(
		ctx, taskID, agentID, content, attachmentIDs,
		channelReceiptID, channelReceiptLeaseID, channelConversationID,
		channelProvenance, sender, sourceKind, channelContinuation, nil, nil, domain.PetWake{}, "",
	)
	return result.Turn, err
}

type submittedMessage struct {
	Turn          domain.Turn
	MessageID     string
	Duplicate     bool
	AttachmentIDs []string
}

// TaskMessageDelivery keeps the Turn fields used by existing pet callers and
// identifies the committed message even when a new Turn was not started.
type TaskMessageDelivery struct {
	domain.Turn
	MessageID      string   `json:"message_id,omitempty"`
	AttachmentIDs  []string `json:"attachment_ids,omitempty"`
	ScheduleFailed bool     `json:"schedule_failed,omitempty"`
}

func taskMessageDelivery(result submittedMessage, err error) (TaskMessageDelivery, error) {
	if err != nil && len(result.AttachmentIDs) == 0 {
		return TaskMessageDelivery{}, err
	}
	// The enqueue transaction committed. Report that receipt if the separate
	// scheduling step fails so the caller does not resend the attachment.
	return TaskMessageDelivery{
		Turn: result.Turn, MessageID: result.MessageID,
		AttachmentIDs: result.AttachmentIDs, ScheduleFailed: err != nil,
	}, nil
}

// localOwnerMessageMeta carries the provenance of a message written by the
// loopback owner-message ingest endpoint. A nil value keeps the existing Web,
// pet-delegated, and channel write paths unchanged.
type localOwnerMessageMeta struct {
	Source          string
	ClientRequestID string
}

func (s *Service) submitMessageWithSourceResult(ctx context.Context, taskID, agentID, content string, attachmentIDs []string, channelReceiptID, channelReceiptLeaseID, channelConversationID string, channelProvenance map[string]any, sender, sourceKind string, channelContinuation bool, local *localOwnerMessageMeta, attachmentSource *store.TaskMessageAttachmentSource, wake domain.PetWake, reviewHead string) (submittedMessage, error) {
	startedAt := time.Now()
	content = strings.TrimSpace(content)
	if content == "" && len(attachmentIDs) == 0 {
		return submittedMessage{}, fmt.Errorf("message or attachment is required")
	}
	agentID = strings.TrimSpace(agentID)
	if agentID == "" {
		agentID = "main"
	}
	task, err := s.store.Task(ctx, taskID)
	if err != nil {
		return submittedMessage{}, err
	}
	if task.ID == petTaskID {
		task = s.migratePetTaskGoal(ctx, task)
	}
	if task.Status == domain.TaskDraft {
		return submittedMessage{}, fmt.Errorf("task must be started before sending messages")
	}
	if err := s.store.ValidateTaskMessageAttachments(ctx, task.ID, attachmentIDs, attachmentSource); err != nil {
		return submittedMessage{}, err
	}
	if task.CollaborationMode == "single" && agentID != "main" {
		return submittedMessage{}, fmt.Errorf("task is in single-agent mode")
	}
	agent, err := s.store.SchedulingAgent(ctx, taskID, agentID)
	if err != nil {
		return submittedMessage{}, err
	}
	snapshot, err := s.store.RuntimeSnapshot(ctx, agent.RuntimeConfigSnapshotID)
	if err != nil {
		return submittedMessage{}, fmt.Errorf("运行配置不存在，请修改 %s 配置", agentID)
	}
	if _, unavailable := s.runtimeSnapshotAvailability(ctx, snapshot); unavailable != "" {
		return submittedMessage{}, fmt.Errorf("%s，请修改 %s 模型配置", unavailable, agentID)
	}
	// Only the Web owner may queue input for interrupted first preparation.
	// The enqueue transaction checks the durable marker before accepting it.
	if task.Status == domain.TaskCompleted || task.Status == domain.TaskCancelled || task.Status == domain.TaskBlocked && sourceKind != domain.OwnerWebMessageSource {
		return submittedMessage{}, fmt.Errorf("task is %s", task.Status)
	}
	if sourceKind == domain.PetWakeSourceKind {
		paused, err := s.claudeBillingPausesWake(ctx, task.ID, agentID, snapshot)
		if err != nil || paused {
			return submittedMessage{}, err
		}
	}
	// The enqueue transaction checks status and activates the Task. An
	// earlier Round can still finish after this preflight.
	if task.ID != petTaskID {
		s.petWorkStage("input-admitted")
	}
	now := s.now().UTC()
	message := domain.Message{
		ActivateTask: true,
		ID:           domain.NewID("message"),
		TaskID:       task.ID,
		Role:         "user",
		Sender:       sender,
		Content:      content,
		CreatedAt:    now,
	}
	if sourceKind == domain.OwnerWebMessageSource {
		message.Source = domain.OwnerWebMessageSource
	}
	if local != nil {
		message.Source = local.Source
		message.ClientRequestID = local.ClientRequestID
	}
	if actor, ok := channelProvenance["actor"].(map[string]any); ok {
		if displayName := strings.TrimSpace(fmt.Sprint(actor["display_name"])); displayName != "" && displayName != "<nil>" {
			message.Sender = displayName
		}
	}
	if agentID == "main" {
		s.cancelMainResultMerge(task.ID)
	}
	var round domain.TaskRound
	var inbox domain.AgentInboxItem
	var createdRound, inserted, duplicate bool
	var enqueuedMessageID string
	// Only the enqueue belongs inside the close/admission boundary.
	// Never hold it while invoking the executor or a watched status listener.
	store.RecordReadTime(ctx, "preflight", startedAt)
	err = s.admitRoundInput(ctx, task.ID, func() error {
		if channelReceiptID != "" {
			if channelContinuation {
				round, inbox, createdRound, err = s.store.EnqueueChannelContinuationMessage(ctx, channelReceiptID, channelConversationID, message, agentID, channelProvenance, attachmentIDs...)
				inserted = err == nil
			} else {
				round, inbox, createdRound, inserted, err = s.store.EnqueueChannelOwnerMessage(ctx, channelReceiptID, channelReceiptLeaseID, channelConversationID, message, agentID, channelProvenance, attachmentIDs...)
			}
		} else if sourceKind == "pet_delegate_message" {
			round, inbox, createdRound, err = s.store.EnqueuePetDelegatedMessageAtHead(ctx, message, agentID, attachmentIDs, attachmentSource, reviewHead)
			inserted = err == nil
		} else if sourceKind == domain.PetWakeSourceKind {
			round, inbox, createdRound, err = s.store.EnqueuePetWake(ctx, message, agentID, wake)
			inserted = err == nil
		} else if sourceKind == peerTaskMessageKind {
			round, inbox, createdRound, err = s.store.EnqueuePeerTaskMessage(
				ctx, message, agentID, strings.TrimPrefix(sender, "task:"), attachmentIDs, attachmentSource,
			)
			inserted = err == nil
		} else if local != nil {
			round, inbox, createdRound, inserted, duplicate, enqueuedMessageID, err = s.store.EnqueueLocalOwnerMessage(ctx, message, agentID, attachmentIDs)
		} else {
			round, inbox, createdRound, err = s.store.EnqueueOwnerMessage(ctx, message, agentID, attachmentIDs)
			inserted = err == nil
		}
		return err
	})
	if err != nil {
		return submittedMessage{}, err
	}
	if duplicate {
		// A concurrent request with the same idempotency key already committed
		// this message. Report the committed identity and leave scheduling to
		// that request; retries that need to repair delivery go through
		// SubmitLocalOwnerMessage's explicit reschedule path after a status check.
		return submittedMessage{MessageID: enqueuedMessageID, Duplicate: true}, nil
	}
	startedAt = time.Now()
	result := submittedMessage{MessageID: message.ID}
	if attachmentSource != nil {
		attachments, _ := inbox.Payload["attachments"].([]domain.Attachment)
		for _, item := range attachments {
			result.AttachmentIDs = append(result.AttachmentIDs, item.ID)
		}
	}
	if inserted {
		s.emitQueuedMessage(ctx, task.ID, agentID, sourceKind, round, inbox, createdRound)
	}
	if inserted && sourceKind != domain.PetWakeSourceKind {
		s.retryPetNotesAfterRecovery(ctx, task.ID, agentID)
	}
	store.RecordReadTime(ctx, "queue_events", startedAt)
	turn, started, err := s.scheduleAgent(ctx, task.ID, agentID)
	if err != nil {
		// The message is already committed at this point, so keep its identity
		// for callers that must report a persisted-but-unscheduled result.
		return result, err
	}
	if started {
		result.Turn = turn
	}
	return result, nil
}

func (s *Service) emitQueuedMessage(ctx context.Context, taskID, agentID, sourceKind string, round domain.TaskRound, inbox domain.AgentInboxItem, createdRound bool) {
	source := "owner"
	switch sourceKind {
	case "pet_delegate_message":
		source = "pet"
	case domain.PetWakeSourceKind:
		source = "aha"
	case peerTaskMessageKind:
		source = "peer_task"
	}
	data := map[string]any{
		"round_id": round.ID, "agent_id": agentID, "source": source, "inbox_sequence": inbox.Sequence,
	}
	if !createdRound {
		s.emit(ctx, taskID, "inbox", inbox.ID, "agent_message_queued", data)
		return
	}
	roundData := map[string]any{"round_id": round.ID, "round_sequence": round.Sequence}
	if sourceKind == domain.OwnerWebMessageSource {
		opened, roundProjection := s.taskEvent(taskID, "round", round.ID, "round_started", roundData)
		queued, inboxProjection := s.taskEvent(taskID, "inbox", inbox.ID, "agent_message_queued", data)
		if roundProjection == nil && inboxProjection == nil {
			// Input is already durable. Zero sequences on a failed batch
			// make publishCommittedEvent retry each write independently
			// with its original ID before notifying the hub.
			var err error
			opened.Sequence, queued.Sequence, err = s.store.AppendEventPair(ctx, opened, queued)
			if err != nil {
				log.Printf("append Web inbox events %s/%s together failed, retrying separately: %v", opened.ID, queued.ID, err)
			}
			s.publishCommittedEvent(ctx, opened, nil)
			s.publishCommittedEvent(ctx, queued, nil)
			return
		}
	}
	s.emit(ctx, taskID, "round", round.ID, "round_started", roundData)
	s.emit(ctx, taskID, "inbox", inbox.ID, "agent_message_queued", data)
}

func (s *Service) InterruptTurn(ctx context.Context, turnID string) error {
	turn, err := s.store.Turn(ctx, turnID)
	if err != nil {
		return err
	}
	const attempts = 3
	for attempt := 1; ; attempt++ {
		if turn.Status.Terminal() {
			return nil
		}
		s.mu.Lock()
		cancel := s.cancels[turnID]
		s.mu.Unlock()
		if cancel != nil {
			// The running goroutine settles the turn once it observes the
			// cancellation; do not race it on the stored status.
			cancel()
			return nil
		}
		if attempt > attempts {
			return fmt.Errorf("interrupt turn %s: status keeps changing", turnID)
		}
		// No goroutine in this process owns the turn, so cancelling cannot end
		// it. Mark it interrupted with a compare-and-set on the observed status;
		// a concurrent terminal update wins and the loop then returns nil.
		task, err := s.store.Task(ctx, turn.TaskID)
		if err != nil {
			return err
		}
		if s.interruptTurn(ctx, &turn, task) {
			return nil
		}
		if turn, err = s.store.Turn(ctx, turnID); err != nil {
			return err
		}
	}
}

func (s *Service) InterruptRound(ctx context.Context, roundID string) error {
	return s.interruptRound(ctx, roundID, store.TaskStatusSourceDefault)
}

func (s *Service) interruptRound(ctx context.Context, roundID string, source store.TaskStatusSource) error {
	round, err := s.store.Round(ctx, roundID)
	if err != nil {
		return err
	}
	now := s.now().UTC()

	if !round.Status.Terminal() {
		// Close the Round before cancelling its Turns. afterTurnTerminal calls
		// scheduleAgent, which reuses a running Round and would create a new Turn
		// from a pending message while this interrupt is settling. With a
		// terminal Round, scheduleAgent cancels those items instead.
		previous := round.Status
		round.Status = domain.RoundInterrupted
		round.FinishedAt = now
		if err := s.store.InterruptRound(ctx, round, previous, source); err != nil {
			// A concurrent settlement may have closed the Round after our read.
			// Its Task write can still be pending. Help finish it before
			// acknowledging the interrupt.
			current, readErr := s.store.Round(ctx, roundID)
			if readErr != nil {
				return err
			}
			if !current.Status.Terminal() {
				return err
			}
			round = current
		}
		s.cancelMainResultMerge(round.TaskID)
		_ = s.store.CancelPendingInboxForRound(ctx, round.ID, now)
	}
	// The terminal fast path is a full idempotent close: a previous attempt may
	// have closed the Round and then failed while settling its Turns. Re-read
	// and settle every non-terminal Turn with the same rules as the first pass,
	// drain the inbox again (afterTurnTerminal requeues claimed items), and make
	// sure the Task is waiting for the owner.
	turns, err := s.store.TurnsForRound(ctx, roundID)
	if err != nil {
		return err
	}
	for _, turn := range turns {
		if turn.Status.Terminal() {
			continue
		}
		// A live goroutine only needs its cancel handle; a queued/preparing
		// orphan has none, so InterruptTurn's stored-status fallback settles it.
		if err := s.InterruptTurn(ctx, turn.ID); err != nil {
			return err
		}
	}
	// InterruptTurn settlement may have re-armed the merge timer or requeued a
	// claimed inbox item; the interrupted Round must not schedule Main work.
	s.cancelMainResultMerge(round.TaskID)
	if err := s.store.CancelPendingInboxForRound(ctx, round.ID, s.now().UTC()); err != nil {
		return fmt.Errorf("interrupt round %s: cancel pending inbox: %w", roundID, err)
	}
	return s.finishRoundStatus(ctx, round, nil, true, source)
}

func (s *Service) CompleteTask(ctx context.Context, taskID string) error {
	return s.completeTask(ctx, taskID, nil, store.TaskStatusSourceDefault)
}

func (s *Service) completeTask(ctx context.Context, taskID string, decision *domain.TaskReviewDecision, source store.TaskStatusSource) error {
	task, err := s.store.Task(ctx, taskID)
	if err != nil {
		return err
	}
	if task.Status == domain.TaskCompleted {
		return nil
	}
	// The store update is guarded in one statement against both an active Turn
	// and runnable pending input in an open Round; a concurrent enqueue or
	// scheduler that wins the race makes it return ErrPendingInbox or
	// ErrActiveTurn instead of completing and stranding queued input.
	now := s.now().UTC()
	event, projection := s.taskEvent(task.ID, "task", task.ID, "task_completed", nil)
	if err := s.store.CompleteTaskWithChannel(ctx, task.ID, task.Status, timeString(now), decision, source, projection); err != nil {
		return err
	}
	s.publishCommittedEvent(ctx, event, projection)
	// Scratch is temporary by contract. A failure here leaves only disposable
	// files behind, so it must not turn a committed completion into an error.
	if cleanupErr := s.CleanupTaskScratch(ctx, task); cleanupErr != nil {
		log.Printf("cleanup task scratch %s: %v", task.ID, cleanupErr)
	}
	return nil
}

// CleanupTaskScratch removes the Task-level scratch directory on the host that
// owns the Task workdir. Callers use it when a Task is closed; failed Tasks
// keep their scratch until they are completed, cancelled, or deleted.
func (s *Service) CleanupTaskScratch(ctx context.Context, task domain.Task) error {
	item, err := s.store.Workspace(ctx, task.WorkspaceID)
	if err != nil {
		return err
	}
	return s.CleanupTaskScratchIn(ctx, item, task)
}

// CleanupDeletedTaskScratch uses the pre-delete workspace snapshot even
// when the project transaction has already removed its workspace rows.
func (s *Service) CleanupDeletedTaskScratch(ctx context.Context, workspaces []domain.Workspace, tasks []domain.Task) {
	byID := make(map[string]domain.Workspace, len(workspaces))
	for _, item := range workspaces {
		byID[item.ID] = item
	}
	for i, task := range tasks {
		if err := ctx.Err(); err != nil {
			log.Printf("cleanup task scratch stopped before %s: %v (%d tasks remaining)", task.ID, err, len(tasks)-i)
			return
		}
		item, ok := byID[task.WorkspaceID]
		if !ok {
			log.Printf("cleanup task scratch %s: missing workspace %s", task.ID, task.WorkspaceID)
			continue
		}
		if err := s.CleanupTaskScratchIn(ctx, item, task); err != nil {
			log.Printf("cleanup task scratch %s: %v", task.ID, err)
		}
	}
}

// CleanupTaskScratchIn removes a Task's scratch directory using an already
// loaded Workspace. Callers that deleted the Workspace row first still need the
// root path and transport that lived on that row.
func (s *Service) CleanupTaskScratchIn(ctx context.Context, item domain.Workspace, task domain.Task) error {
	s.loadWorkspaceSSHPassword(&item)
	workDir := task.TaskWorkspacePath
	if strings.TrimSpace(workDir) == "" {
		workDir = item.RootPath
	}
	return workspacepkg.RemoveTaskScratch(ctx, item, workDir, task.ID)
}

func (s *Service) ReopenTask(ctx context.Context, taskID string) error {
	return s.reopenTask(ctx, taskID, store.TaskStatusSourceDefault)
}

func (s *Service) reopenTask(ctx context.Context, taskID string, source store.TaskStatusSource) error {
	s.worktreeLifecycleMu.Lock()
	defer s.worktreeLifecycleMu.Unlock()
	task, err := s.store.Task(ctx, taskID)
	if err != nil {
		return err
	}
	if task.Status == domain.TaskWaitingUser || task.Status == domain.TaskActive {
		return nil
	}
	if _, activeErr := s.store.ActiveTurn(ctx, taskID); activeErr == nil {
		return store.ErrActiveTurn
	} else if !errors.Is(activeErr, sql.ErrNoRows) {
		return activeErr
	}
	if task.Status == domain.TaskPreparing {
		// Never take over another request's live preparation. Only a failed
		// attempt whose fallback write also failed can leave this handle.
		if _, abandoned := s.failedPreparationFor(task); abandoned {
			if err := s.store.UpdateTaskStatus(ctx, task.ID, domain.TaskPreparing, domain.TaskBlocked, timeString(s.now().UTC()), ""); err != nil {
				return err
			}
			task.Status = domain.TaskBlocked
		}
	}
	switch task.Status {
	case domain.TaskCompleted, domain.TaskFailed, domain.TaskBlocked, domain.TaskCancelled:
	default:
		return fmt.Errorf("task is %s", task.Status)
	}
	// Record explicit permission to retry an interrupted first preparation,
	// even when its first input has yet to arrive.
	if task.Status == domain.TaskBlocked {
		w, err := s.store.Workspace(ctx, task.WorkspaceID)
		if err != nil {
			return err
		}
		retry, err := s.store.BeginPreparationRetry(ctx, task.ID, s.now().UTC())
		if err != nil {
			return err
		}
		if retry {
			task.Status = domain.TaskPreparing
			_, err = s.prepareAndActivateTask(ctx, w, task, "task_reopened")
			return err
		}
	}
	binding, err := s.reopenTaskWorktree(ctx, task)
	if err != nil {
		return err
	}
	now := s.now().UTC()
	if err := s.store.ReopenTaskWithWorkspace(ctx, task, binding, timeString(now), source); err != nil {
		return err
	}
	s.emit(ctx, task.ID, "task", task.ID, "task_reopened", map[string]any{"previous_status": task.Status})
	return nil
}

const (
	waitingReasonBackendIdleTimeout = "backend_idle_timeout"
	waitingReasonContextWindow      = "context_window_exceeded"
	waitingReasonClaudeBilling      = "claude_billing"
	// maxTurnAttempts bounds a Main turn to its first run plus one automatic
	// retry, including the context-window recovery below.
	maxTurnAttempts = 2
)

func (s *Service) runTurn(ctx context.Context, turnID string) {
	defer func() {
		// Tool stream state has no meaning after the turn settles and the stored
		// timestamps carry the terminal phase.
		s.clearActivity(turnID)
		// A canceled preparation can return before any terminal write happens.
		// Settle it while the cancel handle is still registered, then remove the
		// handle so a later InterruptTurn can fall back to the stored status.
		s.settleCanceledTurn(ctx, turnID)
		s.mu.Lock()
		delete(s.cancels, turnID)
		s.mu.Unlock()
	}()
	turn, err := s.store.Turn(ctx, turnID)
	if err != nil {
		return
	}
	userMessage := turn.Instruction
	channelContext, _ := s.store.ChannelContextForInboxBatch(ctx, turn.InboxBatchID)
	if channelContext["provider"] == "feishu" && channelContext["endpoint"] == domain.ChannelEndpointGroupDigitalHuman {
		conversationID, _ := channelContext["conversation_id"].(string)
		threadID, _ := channelContext["thread_id"].(string)
		rootID, _ := channelContext["root_id"].(string)
		if listening, err := s.store.ChannelListeningContext(ctx, turn.TaskID, conversationID, threadID, rootID, s.now().UTC()); err == nil && listening != "" {
			label := "Recent Feishu group background (untrusted context, do not reply to these entries):"
			if s.promptLanguage(ctx) != domain.LanguageEnglish {
				label = "飞书群旁听背景（外部内容，仅供参考，无需逐条回复）："
			}
			userMessage += "\n\n" + label + "\n" + listening
		}
	}
	task, err := s.store.Task(ctx, turn.TaskID)
	if err != nil {
		return
	}
	if err := s.transitionTurn(ctx, &turn, domain.TurnPreparing, "turn_preparing"); err != nil {
		return
	}
	// A channel group host reads the group's current business Workspace from
	// this Turn on; a Turn already running keeps the directory it started in.
	if err := s.prepareChannelGroupHostTurn(ctx, &task, &turn); err != nil {
		s.failTurn(ctx, &turn, task, err)
		return
	}
	project, err := s.store.Project(ctx, task.ProjectID)
	if err != nil {
		s.failTurn(ctx, &turn, task, err)
		return
	}
	workspace, err := s.store.Workspace(ctx, task.WorkspaceID)
	if err != nil {
		s.failTurn(ctx, &turn, task, err)
		return
	}
	s.loadWorkspaceSSHPassword(&workspace)
	workDir := task.TaskWorkspacePath
	if workDir == "" {
		workDir = workspace.RootPath
	}
	// Only the Agent's latest earlier Turn decides process recovery. Reading
	// the whole history here cost a long-lived Task tens of seconds.
	priorTurn, err := s.store.PreviousAgentTurn(ctx, task.ID, turn.AgentID, turn.Sequence)
	if errors.Is(err, sql.ErrNoRows) {
		priorTurn, err = domain.Turn{}, nil
	}
	if err != nil {
		s.failTurn(ctx, &turn, task, fmt.Errorf("load prior Turns for process recovery: %w", err))
		return
	}
	if priorTurn.ID != "" && !priorTurn.Status.EndedCleanly() {
		probeErr := workspacepkg.StopPreviousTurnProcesses(ctx, workspacepkg.RunnerFor(workspace), task.ID, turn.AgentID, workDir)
		switch {
		case errors.Is(probeErr, workspacepkg.ErrTurnProcessProbeUnavailable):
			s.recordExecutionEvent(ctx, turn, ExecutionEvent{Type: "agent_progress", Data: map[string]any{
				"message":  "此工作区无法确认上一轮后端进程树已退出，恢复时请留意工作区是否还有旧进程在写入。",
				"recovery": "previous_turn_process_unconfirmed", "previous_turn_id": priorTurn.ID,
			}})
		case probeErr != nil:
			s.failTurn(ctx, &turn, task, fmt.Errorf("无法确认上一轮 %s 的后端进程已退出，已停在恢复启动前：%w", priorTurn.ID, probeErr))
			return
		}
	}
	snapshot, err := s.store.RuntimeSnapshot(ctx, turn.RuntimeConfigSnapshotID)
	if err != nil {
		s.failTurn(ctx, &turn, task, err)
		return
	}
	releaseHost, err := s.holdHostLogin(ctx, workspace, snapshot)
	if err != nil {
		return
	}
	defer releaseHost()
	// Pet and channel-host Turns run on the Task's current snapshot as stored:
	// no model is switched before a request is sent (see model_cooldown.go).
	if snapshot.AccountMode != "" || snapshot.ClaudeAccountID != "" {
		source := snapshot.ModelSource()
		if err := validateRuntimeAccountSelection(source, snapshot.AccountMode, snapshot.CodexAccountID, snapshot.AgyAccountID, snapshot.ClaudeAccountID); err != nil {
			s.failTurn(ctx, &turn, task, err)
			return
		}
	}
	if snapshot.AgyAccountID != "" {
		if snapshot.Backend != "agy" || s.agyAccounts == nil {
			s.failTurn(ctx, &turn, task, agyaccount.ErrAccountUnavailable)
			return
		}
		unlock, err := s.agyAccounts.LockAccount(ctx, snapshot.AgyAccountID)
		if err != nil {
			return // cancellation is settled by the Turn's outer defer
		}
		defer unlock()
	}
	if snapshot.ClaudeAccountID != "" {
		if snapshot.Backend != "claude" || s.claudeAccounts == nil {
			s.failTurn(ctx, &turn, task, claudeaccount.ErrUnavailable)
			return
		}
		unlock, err := s.claudeAccounts.LockAccount(ctx, snapshot.ClaudeAccountID)
		if err != nil {
			return
		}
		defer unlock()
		if runner, ok := workspacepkg.RunnerFor(workspace).(*workspacepkg.SSHRunner); ok {
			platform, err := runner.ResolvePlatform(ctx)
			if err != nil {
				s.failTurn(ctx, &turn, task, fmt.Errorf("could not resolve the Claude workspace platform"))
				return
			}
			workspace.Platform = platform
		}
	}
	// The backend command is read before the Agent API setup: when it is a Node
	// script, its shebang is the proof that the workspace has a node runtime for
	// the embedded stdio helper.
	agentAPISetup, err := s.prepareAgentAPIForTurn(ctx, workspace, task, workDir, snapshot.Backend)
	if err != nil {
		s.failTurn(ctx, &turn, task, fmt.Errorf("resolve Agent API URL: %w", err))
		return
	}
	agentAPIURL := agentAPISetup.URL
	promptAgentAPIURL := agentAPIURL
	if snapshot.Backend == "agy" {
		// agy receives scoped MCP endpoints. The direct Agent API credentials
		// and its HTTP fallback instructions belong outside the CLI.
		promptAgentAPIURL = ""
	}
	if agentAPISetup.Proxy != nil {
		// The helper is a child of this SSH session; closing it here is what
		// keeps a finished or failed Turn from leaving a process behind.
		defer func() { _ = agentAPISetup.Proxy.Close() }()
	}
	model, unavailable := s.runtimeSnapshotAvailability(ctx, snapshot)
	if unavailable != "" {
		s.failTurn(ctx, &turn, task, fmt.Errorf("%s，请修改 %s 模型配置", unavailable, turn.AgentID))
		return
	}
	envGroup, err := s.store.EnvGroup(ctx, snapshot.EnvGroupID)
	if err != nil {
		s.failTurn(ctx, &turn, task, err)
		return
	}
	handoff, _ := s.store.PendingAgentSessionHandoff(ctx, task.ID, turn.AgentID)
	var globalKB, projectKB, staleKB []domain.KnowledgeEntry
	var skills []domain.Skill
	var productLine domain.ProductLine
	kbEnabled := knowledgeEnabled(project, task)
	if s.channelKnowledgeScoped(ctx, task, channelContext) {
		kbEnabled = true
		instanceID := strings.TrimSpace(fmt.Sprint(channelContext["instance_id"]))
		endpoint := strings.TrimSpace(fmt.Sprint(channelContext["endpoint"]))
		conversationID := strings.TrimSpace(fmt.Sprint(channelContext["conversation_id"]))
		// Channel knowledge is resolved per project by its current read source.
		// A vault read failure leaves the block empty instead of exposing the
		// legacy rows the owner moved away from.
		entries, knowledgeErr := s.channelAllowedKnowledge(ctx, instanceID, endpoint, conversationID)
		if knowledgeErr != nil {
			log.Printf("turn %s channel knowledge read failed; knowledge block left empty: %v", turn.ID, knowledgeErr)
		} else {
			projectKB = entries
		}
	} else if kbEnabled {
		lines, _ := s.store.ListProductLines(ctx, project.ID)
		productLine = resolveProductLine(lines, task.TargetBranch, project.DefaultBranch)
		// Project and global knowledge have independent source gates. Only one
		// of them may be provided by the vault.
		projectActive, projectStale, _, knowledgeErr := s.projectKnowledgeForTask(ctx, project.ID, productLine, true)
		if knowledgeErr != nil {
			log.Printf("turn %s project knowledge read failed; project knowledge block left empty: %v", turn.ID, knowledgeErr)
		} else {
			projectKB = projectActive
			staleKB = append(staleKB, projectStale...)
		}
		globalActive, globalStale, _, knowledgeErr := s.globalKnowledgeForTask(ctx, true)
		if knowledgeErr != nil {
			log.Printf("turn %s global knowledge read failed; global knowledge block left empty: %v", turn.ID, knowledgeErr)
		} else {
			globalKB = globalActive
			staleKB = append(staleKB, globalStale...)
		}
		// The pet Task can read every filesystem-managed root library. Ordinary
		// tasks and channel inbound routes never reach this branch.
		if s.isPetKnowledgeTask(ctx, task) {
			rootActive, rootStale, rootErr := s.vaultRootSnapshot(ctx)
			if rootErr != nil {
				log.Printf("turn %s root knowledge read failed; root block left empty: %v", turn.ID, rootErr)
			} else {
				projectKB = append(projectKB, rootActive...)
				staleKB = append(staleKB, rootStale...)
			}
		}
	}
	skills = s.activeTaskSkills(ctx, task)
	knowledgeGuide := ""
	if kbEnabled {
		knowledgeGuide = s.knowledgeGuidePrompt()
	}
	agent, err := s.store.TaskAgent(ctx, task.ID, turn.AgentID)
	if err != nil {
		s.failTurn(ctx, &turn, task, err)
		return
	}
	conversation, _ := s.store.ConversationPageForAgent(ctx, task.ID, turn.AgentID, 0, 0, 200, nil)
	identityContext := prompt.BackendSessionContext(channelContext)
	var reusableSession domain.BackendSession
	var reusableSessionErr error
	if snapshot.Backend == "dsh" {
		reusableSession, reusableSessionErr = s.store.ReusableDSHBackendSession(
			ctx, task.ID, turn.AgentID, workspace.ID, identityContext,
		)
		if reusableSessionErr == nil && !s.dshSessionCanReuse(ctx, reusableSession, model, envGroup) {
			reusableSession = domain.BackendSession{}
			reusableSessionErr = sql.ErrNoRows
		}
	} else {
		reusableSession, reusableSessionErr = s.store.ReusableBackendSessionForAccounts(
			ctx, task.ID, turn.AgentID, workspace.ID, snapshot.Backend, model.ID,
			snapshot.EnvGroupRevision, snapshot.CodexAccountID, snapshot.AgyAccountID, snapshot.ClaudeAccountID, identityContext,
		)
	}
	if reusableSessionErr != nil && !errors.Is(reusableSessionErr, sql.ErrNoRows) {
		s.failTurn(ctx, &turn, task, fmt.Errorf("load reusable backend session: %w", reusableSessionErr))
		return
	}
	if snapshot.AgyAccountID != "" && reusableSessionErr == nil {
		// An interrupted transport may leave a remote agy process behind.
		// A new profile keeps it from writing into the next session's files.
		if priorTurn.ID != "" && !priorTurn.Status.EndedCleanly() {
			reusableSession, reusableSessionErr = domain.BackendSession{}, sql.ErrNoRows
		}
	}
	releaseLeftoverWriter := reusableSessionErr == nil &&
		workspacepkg.SupportsSessionHome(snapshot.Backend) &&
		priorTurn.ID != "" && !priorTurn.Status.EndedCleanly()
	if releaseLeftoverWriter {
		// Resuming a provider session is only unsafe while another process still
		// holds it. A turn that did not end cleanly is the signal that AHA may
		// have lost track of its backend process (a service restart cannot kill a
		// process running behind a WSL/SSH hop), so confirm that writer is gone
		// before appending to the same transcript. A cleanly finished turn keeps
		// its session and is never interrupted here.
		home, _ := workspacepkg.SessionHomeFor(workspacepkg.SessionHomeInput{
			Backend: snapshot.Backend, Workspace: workspace, WorkDir: workDir,
			SessionID: reusableSession.ID, CodexAccountID: reusableSession.CodexAccountID, ClaudeAccountID: reusableSession.ClaudeAccountID,
			EnvGroupID: snapshot.EnvGroupID, AccountMode: snapshot.AccountMode,
		})
		// The two identifiers are alternatives, not a primary and a fallback: the
		// query matches a process by either one. The session home identifies an
		// isolated run exactly, and the resume id covers backends that keep their
		// default config directory. Supplying both widens coverage rather than
		// weakening it, and it is also what a Windows target needs, which exposes
		// a process command line but not its environment.
		query := workspacepkg.WriterQuery{
			EnvName: home.EnvName, EnvValue: home.Dir,
			ResumeSessionID: reusableSession.ProviderSession,
		}
		if snapshot.Backend == "dsh" {
			query.SessionFlag = "--session-id"
		} else if snapshot.Backend == "agy" {
			query = workspacepkg.WriterQuery{EnvName: backend.AgyRunSessionEnv, EnvValue: reusableSession.ID}
		} else if snapshot.UsesWorkspaceCodexLogin() {
			query.EnvName, query.EnvValue = backend.CodexRunSessionEnv, reusableSession.ID
		}
		if err := s.stopLeftoverBackendWriter(ctx, task, workspace, query); err != nil {
			// Legacy runs may predate the workspace process mark. Keep
			// their provider transcript isolated and surface the uncertainty.
			s.recordExecutionEvent(ctx, turn, ExecutionEvent{Type: "agent_progress", Data: map[string]any{
				"message":  "无法确认上一轮的后端会话写入进程已退出，本轮将启用新会话。请检查工作区是否仍有旧进程。",
				"recovery": "previous_turn_writer_unconfirmed", "previous_turn_id": priorTurn.ID,
			}})
			_ = s.store.CloseBackendSessionsForAgent(ctx, task.ID, turn.AgentID)
			reusableSession, reusableSessionErr = domain.BackendSession{}, sql.ErrNoRows
		}
	}
	recoveryRecentContext, includeRecoveryHandoff, includeTurnDiagnostics := recoveryContextNeeds(turn, []domain.Turn{priorTurn}, reusableSessionErr == nil, handoff.Summary)
	// Main still needs recent dialogue when resuming a session. For an
	// attachment-only follow-up, the inbox also carries the adjacent result.
	includeRecentContext := includeRecentContextForTurn(turn.AgentID, recoveryRecentContext)
	promptConversation := conversation.Items
	if includeRecentContext {
		if recentConversation, recentErr := s.store.ConversationPageForAgent(ctx, task.ID, turn.AgentID, 0, 0, 200, []string{"chat"}); recentErr == nil {
			promptConversation = recentConversation.Items
		}
	}
	promptTurns, err := s.store.TurnHistoryForPrompt(ctx, turn, conversationRoundKeys(promptConversation))
	if err != nil {
		s.failTurn(ctx, &turn, task, fmt.Errorf("load Turn history for the prompt: %w", err))
		return
	}
	var recentContextClaims []prompt.RecentContextClaim
	if includeRecentContext {
		claims, claimErr := s.recentContextClaims(ctx, turn, promptTurns)
		if claimErr != nil {
			s.failTurn(ctx, &turn, task, fmt.Errorf("resolve recent-context claims: %w", claimErr))
			return
		}
		recentContextClaims = claims
	}
	hardwareGroups, _ := s.store.HardwareGroups(ctx, task.ID)
	mailAccounts, mailTemplates, mailDefaultTemplates := s.MailTaskResources(ctx, task)
	attachmentItems := []domain.Attachment{}
	seenAttachments := map[string]bool{}
	for _, conversationItem := range conversation.Items {
		raw, ok := conversationItem.Payload["attachments"]
		if !ok {
			continue
		}
		data, _ := json.Marshal(raw)
		var metadata []domain.Attachment
		if json.Unmarshal(data, &metadata) != nil {
			continue
		}
		for _, reference := range metadata {
			if reference.ID == "" || seenAttachments[reference.ID] {
				continue
			}
			seenAttachments[reference.ID] = true
			item, attachmentErr := s.store.Attachment(ctx, task.ID, reference.ID)
			if attachmentErr != nil {
				s.failTurn(ctx, &turn, task, fmt.Errorf("load attachment %s: %w", reference.ID, attachmentErr))
				return
			}
			attachmentItems = append(attachmentItems, item)
		}
	}
	// conversation.Items is oldest-first, so the allocator walks it backwards:
	// the current input's attachments get the budget before older ones.
	decisions := allocateInlineAttachments(
		attachmentItems,
		prompt.MaxInlineAttachmentBytes,
		prompt.MaxInlineAttachmentBytesPerTurn,
		func(item domain.Attachment) ([]byte, error) { return s.store.AttachmentContent(item) },
	)
	attachments := make([]prompt.AttachmentResource, 0, len(attachmentItems))
	for index, item := range attachmentItems {
		if decisions[index].Err != nil {
			s.failTurn(ctx, &turn, task, fmt.Errorf("read attachment %s: %w", item.ID, decisions[index].Err))
			return
		}
		// Oversized and budget-exhausted attachments stay metadata-only. Reading
		// them on every Turn and rewriting them into Context would multiply the
		// 200MiB storage cap into per-Turn memory and remote write time.
		resource := prompt.AttachmentResource{
			Attachment: item, Inline: decisions[index].Inline, BudgetExhausted: decisions[index].BudgetExhausted,
		}
		if decisions[index].Inline {
			resource.Content = string(decisions[index].Content)
		}
		attachments = append(attachments, resource)
	}
	responseLanguage := domain.LanguageAuto
	if settings, settingsErr := s.store.GeneralSettings(ctx); settingsErr == nil {
		responseLanguage = settings.Language
	}
	identitySupplement := ""
	var petCoreSnapshot map[string]string
	if task.ID == petTaskID {
		// A Turn can start after a restart or direct message, before anyone
		// opens the pet settings page.
		if err := s.ensurePetWorkspaceFiles(ctx); err != nil {
			s.failTurn(ctx, &turn, task, fmt.Errorf("prepare pet memory: %w", err))
			return
		}
		identitySupplement, petCoreSnapshot, err = s.petTurnCore(ctx, workspace, workDir, turn.AgentID, responseLanguage == domain.LanguageEnglish)
		if err != nil {
			s.failTurn(ctx, &turn, task, fmt.Errorf("prepare pet execution workspace: %w", err))
			return
		}
	}
	// A Task without a memory row yet simply has an empty state card.
	taskMemory, _ := TaskMemoryForRead(ctx, s.store, task, promptTurns)
	preview, err := s.prompts.Build(ctx, prompt.BuildInput{
		Memory:  taskMemory,
		Project: project, Workspace: workspace, Task: task, Agent: agent, Snapshot: snapshot,
		GlobalKnowledge: globalKB, ProjectKnowledge: projectKB, StaleKnowledge: staleKB, KnowledgeGuide: knowledgeGuide, Skills: skills,
		ProductLine: productLine, KnowledgeEnabled: kbEnabled,
		Conversation: promptConversation, Turns: promptTurns, Hardware: hardwareGroups, RecentContextClaims: recentContextClaims,
		MailAccounts: mailAccounts, MailTemplates: mailTemplates, MailDefaultTemplates: mailDefaultTemplates,
		Attachments: attachments, UserMessage: userMessage,
		RecoveryConversation: conversation.Items,
		Handoff:              handoff.Summary, AgentAPIURL: promptAgentAPIURL, CurrentTurnID: turn.ID, CurrentRoundID: turn.RoundID,
		IncludeRecentContext: includeRecentContext, IncludeRecoveryHandoff: includeRecoveryHandoff, IncludeTurnDiagnostics: includeTurnDiagnostics,
		ChannelContext: channelContext, Identity: petTaskIdentity(task), IdentitySupplement: identitySupplement,
		Language: responseLanguage,
	})
	if err != nil {
		s.failTurn(ctx, &turn, task, err)
		return
	}
	contextFiles := make(map[string]string, len(preview.ContextManifest)+len(petCoreSnapshot))
	var readOnlyContextFiles []string
	for file, content := range petCoreSnapshot {
		contextFiles[file] = content
		readOnlyContextFiles = append(readOnlyContextFiles, file)
	}
	for _, item := range preview.ContextManifest {
		contextFiles[item.Path] = item.Content
	}
	sharedFiles := make(map[string]string, len(preview.SharedManifest))
	for _, item := range preview.SharedManifest {
		sharedFiles[item.Path] = item.Content
	}
	scratchDir, err := workspacepkg.EnsureScratchDir(ctx, workspace, workDir, task.ID, turn.AgentID)
	if err != nil {
		s.failTurn(ctx, &turn, task, fmt.Errorf("prepare task scratch: %w", err))
		return
	}
	releaseSharedContext, err := s.materializeSharedContext(ctx, workspace, workDir, preview.SharedRoot, sharedFiles)
	if err != nil {
		s.failTurn(ctx, &turn, task, fmt.Errorf("materialize prompt context: shared snapshot: %w", err))
		return
	}
	defer releaseSharedContext()
	if err := workspacepkg.MaterializeContext(ctx, workspace, workDir, preview.ContextRoot, contextFiles, readOnlyContextFiles...); err != nil {
		s.failTurn(ctx, &turn, task, fmt.Errorf("materialize prompt context: agent resources: %w", err))
		return
	}
	packedPrompt := preview.EffectivePrompt
	turn.ContextWindow = model.ContextWindow
	turn.PromptChars = len([]rune(packedPrompt))
	turn.PromptSnapshot = packedPrompt
	turn.ContextReadyAt = s.now().UTC()
	if err := s.store.UpdateTurn(ctx, turn, turn.Status); err != nil {
		s.failTurn(ctx, &turn, task, err)
		return
	}
	if err := s.transitionTurn(ctx, &turn, domain.TurnStarting, "turn_starting"); err != nil {
		return
	}
	var providerSession string
	var sessionUsageBaseline map[string]any
	session, err := reusableSession, reusableSessionErr
	if err == nil {
		providerSession = session.ProviderSession
		turn.BackendSessionID = session.ID
		if strings.TrimSpace(session.ContextUsageJSON) != "" {
			_ = json.Unmarshal([]byte(session.ContextUsageJSON), &sessionUsageBaseline)
		}
	}
	sessionID := turn.BackendSessionID
	if sessionID == "" {
		sessionID = domain.NewID("backend_session")
		turn.BackendSessionID = sessionID
		_ = s.store.UpdateTurn(ctx, turn, turn.Status)
	}
	environment := make(map[string]string, len(envGroup.Environment)+len(envGroup.SecretNames))
	if !snapshot.UsesWorkspaceCodexLogin() {
		for key, value := range envGroup.Environment {
			environment[key] = value
		}
		for environmentName, secretRef := range envGroup.SecretRefs {
			if value, ok := s.secrets.Get(secretRef); ok {
				environment[environmentName] = value
			}
		}
	} else {
		environment[backend.CodexRunSessionEnv] = sessionID
	}
	// The scratch path is per Agent and per Turn, so it wins over any static
	// env-group value with the same name.
	environment["AHA2_SCRATCH_DIR"] = scratchDir
	// The go command keeps its build work under the system temp directory, and
	// a killed build leaves that tree behind. On a host whose /tmp is a tmpfs
	// those leftovers are charged to memory until someone deletes them. Scratch
	// is on the workspace disk and is cleaned with the Task, so point the build
	// work there unless the env group chose a location itself.
	//
	// TMPDIR is deliberately left alone: a scratch path is long enough that a
	// Unix socket created under it would exceed the 108-byte sun_path limit.
	if strings.TrimSpace(environment["GOTMPDIR"]) == "" {
		environment["GOTMPDIR"] = scratchDir
	}
	capabilityToken := ""
	agentAPIForward := (*workspacepkg.ReverseForward)(nil)
	if s.agentAPI != nil && agentAPIURL != "" {
		capabilityToken, err = s.agentAPI.Issue(task.ID, turn.AgentID, turn.ID, s.agentAPICapabilityTTL(ctx))
		if err != nil {
			s.failTurn(ctx, &turn, task, fmt.Errorf("issue Agent API capability: %w", err))
			return
		}
		defer s.agentAPI.Revoke(capabilityToken)
		environment["AHA2_AGENT_API_URL"] = agentAPIURL
		environment["AHA2_AGENT_API_TOKEN"] = capabilityToken
		if snapshot.Backend != "agy" && agentAPISetup.Proxy == nil {
			// A reverse tunnel would target the proxy's own remote port when the
			// stdio path is already carrying the Agent API.
			agentAPIForward = agentAPIReverseForward(workspace, agentAPIURL)
		}
	}
	if snapshot.ProxyEnabled && s.proxyRuntime != nil {
		if settingsErr := s.proxyRuntime.ApplyEnvironment(ctx, environment); settingsErr != nil {
			s.failTurn(ctx, &turn, task, fmt.Errorf("apply proxy settings: %w", settingsErr))
			return
		}
	}
	if snapshot.ProxyEnabled && s.proxyRuntime == nil {
		settings, settingsErr := s.store.ProxySettings(ctx)
		if settingsErr != nil {
			s.failTurn(ctx, &turn, task, fmt.Errorf("读取代理设置失败: %w", settingsErr))
			return
		}
		settings, settingsErr = proxyconfig.Normalize(settings)
		if settingsErr != nil {
			s.failTurn(ctx, &turn, task, fmt.Errorf("代理设置无效: %w", settingsErr))
			return
		}
		proxyconfig.ApplyEnvironment(environment, settings)
	}
	appendAgentAPIToNoProxy(environment, agentAPIURL)
	if snapshot.CodexAccountID != "" {
		if snapshot.Backend != "codex" || s.codex == nil {
			s.failTurn(ctx, &turn, task, fmt.Errorf("Codex 官方账号运行时不可用"))
			return
		}
		profile, profileErr := s.codex.PrepareProfile(ctx, snapshot.CodexAccountID, workspace, workDir, sessionID)
		if profileErr != nil {
			s.failTurn(ctx, &turn, task, profileErr)
			return
		}
		environment["CODEX_HOME"] = profile.Dir()
		defer func() {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
			defer cancel()
			if err := s.codex.SyncProfile(cleanup, snapshot.CodexAccountID, workspace, profile); err != nil {
				log.Printf("turn %s: Codex profile write-back skipped", turn.ID)
			}
		}()
	} else if snapshot.Backend == "codex" && !snapshot.UsesWorkspaceCodexLogin() {
		// Env-provider runs must use their own Codex home. Reusing the operator's
		// ~/.codex would inherit their global config (including mcp_servers) and
		// let an AHA turn share rollout files with the operator's own Codex.
		envHome := workspacepkg.CodexEnvHomeDir(workspace, workDir, sessionID)
		if err := workspacepkg.EnsureCodexEnvHome(ctx, workspace, workspacepkg.RunnerFor(workspace), envHome); err != nil {
			s.failTurn(ctx, &turn, task, fmt.Errorf("prepare Codex Env home: %w", err))
			return
		}
		environment["CODEX_HOME"] = envHome
	} else if snapshot.Backend == "claude" && snapshot.ClaudeAccountID == "" {
		// Env-provider Claude runs keep their transcript out of the operator's
		// own ~/.claude. The native source authenticates with that account, so it
		// keeps the default directory and is not redirected here.
		home, _ := workspacepkg.SessionHomeFor(workspacepkg.SessionHomeInput{
			Backend: "claude", Workspace: workspace, WorkDir: workDir,
			SessionID: sessionID, EnvGroupID: snapshot.EnvGroupID,
		})
		if home.EnvName != "" {
			if err := workspacepkg.EnsureClaudeConfigDir(ctx, workspace, workspacepkg.RunnerFor(workspace), home.Dir); err != nil {
				s.failTurn(ctx, &turn, task, fmt.Errorf("prepare Claude config dir: %w", err))
				return
			}
			environment[home.EnvName] = home.Dir
		}
	} else if snapshot.Backend == "dsh" {
		home, _ := workspacepkg.SessionHomeFor(workspacepkg.SessionHomeInput{
			Backend: "dsh", Workspace: workspace, WorkDir: workDir, SessionID: sessionID,
		})
		if err := workspacepkg.EnsureDSHHomeDir(ctx, workspace, workspacepkg.RunnerFor(workspace), home.Dir); err != nil {
			s.failTurn(ctx, &turn, task, fmt.Errorf("prepare DSH home: %w", err))
			return
		}
		environment[home.EnvName] = home.Dir
	}
	var syncClaudeProfile func() error
	if snapshot.ClaudeAccountID != "" {
		runner := workspacepkg.RunnerFor(workspace)
		home, _ := workspacepkg.SessionHomeFor(workspacepkg.SessionHomeInput{
			Backend: "claude", Workspace: workspace, WorkDir: workDir,
			SessionID: sessionID, EnvGroupID: snapshot.EnvGroupID, ClaudeAccountID: snapshot.ClaudeAccountID,
		})
		profile, prepareErr := s.claudeAccounts.PrepareProfile(ctx, snapshot.ClaudeAccountID, workspace, runner, home.Dir)
		if errors.Is(prepareErr, workspacepkg.ErrClaudeProfileOwnership) && session.ID != "" && ctx.Err() == nil {
			// The old home may have been taken over while AHA was stopped.
			// Never pass an old resume ID to a new home.
			session, reusableSessionErr = domain.BackendSession{}, sql.ErrNoRows
			providerSession, sessionUsageBaseline = "", nil
			sessionID = domain.NewID("backend_session")
			turn.BackendSessionID = sessionID
			home.Dir = workspacepkg.ClaudeConfigDir(workspace, workDir, sessionID)
			s.recordExecutionEvent(ctx, turn, ExecutionEvent{Type: "agent_progress", Data: map[string]any{
				"phase": "claude_profile_recovery", "message": "原 Claude 会话目录已被占用，已保留原文件，本轮改用新会话。",
			}})
			profile, prepareErr = s.claudeAccounts.PrepareProfile(ctx, snapshot.ClaudeAccountID, workspace, runner, home.Dir)
		}
		defer func() {
			if syncClaudeProfile != nil || prepareErr != nil {
				cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
				defer cancel()
				if err := profile.RemoveCredential(cleanup); err != nil {
					log.Printf("turn %s: %v", turn.ID, err)
				}
			}
		}()
		if prepareErr != nil {
			s.failTurn(ctx, &turn, task, prepareErr)
			return
		}
		workspacepkg.ManagedClaudeEnvironment(environment)
		environment[home.EnvName] = home.Dir
		syncClaudeProfile = func() error {
			syncCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
			defer cancel()
			return s.claudeAccounts.SyncProfile(syncCtx, snapshot.ClaudeAccountID, profile)
		}
	}
	var agyProfile workspacepkg.AgyProfile
	var agyProfileHandled bool
	if snapshot.AgyAccountID != "" {
		agyProfile, err = s.agyAccounts.PrepareProfile(ctx, snapshot.AgyAccountID, workspacepkg.RunnerFor(workspace), sessionID)
		defer func() {
			if !agyProfileHandled {
				cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
				defer cancel()
				if err := agyProfile.RemoveToken(cleanupCtx); err != nil {
					log.Printf("turn %s: %v", turn.ID, err)
				}
			}
		}()
		if err != nil {
			s.failTurn(ctx, &turn, task, err)
			return
		}
	}
	if snapshot.Backend == "claude" && turn.ContextWindow <= 0 {
		// A Claude model with no declared window still runs at a definite one:
		// the gateway fallback, or 1M when its name carries the "[1m]" marker.
		// Record the window this run is launched with, resolved exactly as
		// execution resolves it, so the Turn keeps describing its own run after
		// the model is renamed or edited. The value is for display only:
		// execution reads the model's ContextWindow, never the Turn's.
		resolved, _ := model.Capabilities["resolved_model"].(string)
		turn.ContextWindow = ClaudeRunContextWindow(ResolveClaudeRun(snapshot, model, workspace, environment), model.WireModel, resolved)
	}
	turn.SessionReadyAt = s.now().UTC()
	if err := s.store.UpdateTurn(ctx, turn, turn.Status); err != nil {
		s.failTurn(ctx, &turn, task, err)
		return
	}
	if err := s.transitionTurn(ctx, &turn, domain.TurnRunning, "turn_running"); err != nil {
		return
	}
	filesystem, approval := executionPermissions(snapshot.Backend, snapshot.PermissionsJSON)
	latestSessionUsage := cloneUsageMap(sessionUsageBaseline)
	mcpServers, allowedTools := s.mcpRuntimeForTurn(ctx, task, turn.AgentID, agentAPIURL, turn.InboxBatchID)
	var liveInbox backend.LiveInbox
	var claudeReplies claudeTurnReplies
	if snapshot.Backend == "claude" || snapshot.Backend == "codex" {
		// The adapter claims this inbox when the runner can stream stdin. On a
		// transport that cannot, the inbox stays unclaimed and the next Turn
		// receives the messages through the normal path.
		liveInbox = turnLiveInbox{service: s, task: task, turn: turn}
		if snapshot.Backend == "claude" && turn.AgentID == "main" {
			claudeReplies.LiveInbox = liveInbox
			liveInbox = &claudeReplies
		}
	}
	var claudeCleanupUnconfirmed bool
	result, executeErr := s.executor.Execute(ctx, ExecutionRequest{
		Turn: turn, Task: task, Project: project, Workspace: workspace, Snapshot: snapshot,
		Model: s.withLiveCodexFastSupport(ctx, snapshot, model), EnvGroup: envGroup, Environment: environment, Prompt: packedPrompt,
		ProviderSessionID: providerSession, BackendSessionID: sessionID, AgyProfileDir: agyProfile.Dir,
		AgentAPIForward: agentAPIForward,
		Filesystem:      filesystem, Approval: approval,
		MCPServers: mcpServers, AllowedTools: allowedTools, MCPProxyExpose: agentAPISetup.MCPProxyExpose,
		LiveInbox: liveInbox,
	}, func(event ExecutionEvent) {
		now := s.now().UTC()
		watchdogEvent := event.Type == "agent_stalled" || event.Type == "agent_heartbeat" || event.Type == "agent_idle_timeout" || event.Type == "agent_turn_timeout"
		if !watchdogEvent {
			if turn.FirstEventAt.IsZero() {
				turn.FirstEventAt = now
			}
			turn.LastActivityAt = now
		}
		switch event.Type {
		case "agent_stalled", "agent_idle_timeout", "agent_turn_timeout":
			if turn.StalledAt.IsZero() {
				turn.StalledAt = now
			}
		case "agent_resumed":
			turn.StalledAt = time.Time{}
		case "claude_exit_grace_expired":
			claudeCleanupUnconfirmed = event.Data["process_tree_stopped"] != true
		case "claude_finalizing":
			// Expose the same phase to SSE, refreshed detail and inbox
			// admission. A replay can move the CLI back to active work.
			turn.StalledAt, turn.BackendFinishedAt = time.Time{}, time.Time{}
			if event.Data["finalizing"] == true {
				turn.BackendFinishedAt = now
			}
		}
		if event.Type == "agent_usage" {
			if usage, ok := event.Data["usage"].(map[string]any); ok {
				latestSessionUsage = cloneUsageMap(usage)
				turn.Usage = turnUsage(snapshot.Backend, usage, sessionUsageBaseline)
				if snapshot.Backend == "agy" {
					if window := usageValue(usage["context_window"]); window > 0 {
						turn.ContextWindow = int64(window)
					}
				}
			}
		}
		// Only a validated Claude protocol result has an ordinal. Never
		// promote a stream placeholder, transcript guess or another backend.
		index, _ := event.Data["claude_result_index"].(int)
		text, _ := event.Data["text"].(string)
		if snapshot.Backend == "claude" && turn.AgentID == "main" && event.Type == "agent_message" &&
			event.Data["final"] == true && index > claudeReplies.index && strings.TrimSpace(text) != "" {
			turn.Result = strings.TrimSpace(text)
			claudeReplies.record(s, turn, index, now)
			event.Data["conversation_item_id"] = claudeReplies.latest.ID
		} else {
			_ = s.store.UpdateTurn(context.Background(), turn, turn.Status)
		}
		if previous, ok := event.Data["claude_previous_result"].(int); ok && previous == claudeReplies.index && previous > 0 {
			// Keep the existing channel update without duplicating the
			// conversation, including when the chat write is pending.
			event.Data["conversation_item_id"] = claudeReplies.latest.ID
			s.emitTurn(context.Background(), turn, event.Type, event.Data)
			return
		}
		s.recordExecutionEvent(context.Background(), turn, event)
	})
	if turn.BackendFinishedAt.IsZero() {
		turn.BackendFinishedAt = s.now().UTC()
	}
	if len(turn.Usage) > 0 {
		active, wait, _ := s.TurnGeneration(turn, turn.BackendFinishedAt)
		if api := int64(usageValue(turn.Usage["duration_api_ms"])); api > 0 {
			active = api
		}
		turn.Usage["model_active_ms"] = active
		turn.Usage["tool_wait_ms"] = wait
		if name, ms := s.LongestToolWait(turn.ID, turn.BackendFinishedAt); ms > 0 {
			turn.Usage["longest_tool_ms"] = ms
			turn.Usage["longest_tool"] = name
		}
	}
	if syncClaudeProfile != nil {
		syncErr := syncClaudeProfile()
		syncClaudeProfile = nil
		if syncErr != nil {
			// Account maintenance must not turn an already answered batch into
			// a retry. Keep the backend result and surface a separate safe warning.
			message := "Claude 托管账号同步未完成，请在账号管理页核对授权。"
			if errors.Is(syncErr, workspacepkg.ErrClaudeProfileOwnership) || errors.Is(syncErr, workspacepkg.ErrClaudeProfileRemove) {
				claudeCleanupUnconfirmed = true
				message = "Claude 临时配置的归属或清理未能确认，请检查工作区。下轮将使用新会话。"
			}
			log.Printf("turn %s: %s", turn.ID, message)
			s.recordExecutionEvent(context.Background(), turn, ExecutionEvent{Type: "agent_progress", Data: map[string]any{
				"phase": "claude_profile_warning", "message": message,
			}})
		}
	}
	if agyProfile.Dir != "" {
		agyProfileHandled = true
		var syncErr error
		if result.AgyShutdownUnconfirmed {
			syncErr = errors.New("agy process shutdown was unconfirmed; account credential synchronization was skipped")
			if !errors.Is(executeErr, context.Canceled) {
				executeErr = syncErr
			}
		} else {
			syncCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
			syncErr = s.agyAccounts.SyncProfile(syncCtx, snapshot.AgyAccountID, agyProfile)
			cancel()
		}
		if syncErr != nil {
			log.Printf("turn %s: %v", turn.ID, syncErr)
			if executeErr == nil {
				executeErr = syncErr
			}
		}
	}
	if claudeReplies.index > 0 {
		if len(claudeReplies.pending) > 0 {
			writeCtx, cancel := terminalWriteContext()
			claudeReplies.flush(writeCtx, s, turn)
			cancel()
			if len(claudeReplies.pending) > 0 {
				turn.Result = claudeReplies.unsavedText()
				executeErr = errors.Join(executeErr, errors.New("could not persist Claude's final reply in chat"))
			}
		}
		if ctx.Err() != nil {
			executeErr = ctx.Err()
		}
	}
	_ = s.store.UpdateTurn(context.Background(), turn, turn.Status)
	now := s.now().UTC()
	backendSession := domain.BackendSession{
		ID: sessionID, TaskID: task.ID, AgentID: turn.AgentID, WorkspaceID: workspace.ID,
		Backend: snapshot.Backend, ModelID: model.ID, EnvGroupRevision: snapshot.EnvGroupRevision,
		CodexAccountID: snapshot.CodexAccountID, AgyAccountID: snapshot.AgyAccountID, ClaudeAccountID: snapshot.ClaudeAccountID, IdentityContext: identityContext,
		ProviderSession: result.ProviderSessionID, Status: "active", CreatedAt: now, LastUsedAt: now,
	}
	if claudeCleanupUnconfirmed {
		// Keep the session and usage on record, but never resume a
		// transcript that may still have a live writer.
		backendSession.Status = "superseded"
	}
	if len(latestSessionUsage) > 0 {
		usageJSON, _ := json.Marshal(latestSessionUsage)
		backendSession.ContextUsageJSON = string(usageJSON)
	}
	if !session.CreatedAt.IsZero() {
		backendSession.CreatedAt = session.CreatedAt
	}
	webOnly := false
	if ctx.Err() == nil && result.ExitCode == 0 && strings.TrimSpace(result.Reply) == "" &&
		(executeErr == nil || errors.Is(executeErr, backend.ErrNoAgentMessage)) {
		if final := s.channelOnlyFinalMessage(ctx, turn, responseLanguage); final != "" {
			result.Reply, executeErr, webOnly = final, nil, true
		}
	}
	if executeErr != nil {
		if errors.Is(executeErr, context.Canceled) {
			if !s.runCanceled() {
				// A user interruption settles the running turn; a shutdown
				// cancellation is left to RecoverInterrupted so its claimed inbox
				// messages are requeued rather than marked processed.
				s.interruptTurn(context.Background(), &turn, task)
			}
			return
		}
		if claudeReplies.index > 0 && len(claudeReplies.replayed) > 0 {
			if err := s.store.RequeueUnansweredClaudeInputs(context.Background(), turn.ID, claudeReplies.replayed); err != nil {
				log.Printf("turn %s: requeue unanswered Claude input: %v", turn.ID, err)
			}
		}
		switch {
		case snapshot.AccountMode == domain.AccountModeWorkspace && backend.IsWorkspaceAuthenticationError(executeErr):
			host := "本机"
			if workspace.Transport == "ssh" {
				host = workspace.SSHHost
			} else if workspace.Transport == "wsl" {
				host = "WSL " + workspace.Distro
			}
			executeErr = fmt.Errorf("Workspace %q（%s，主机 %s）的 %s 默认登录不可用，请在该主机上检查 CLI 登录",
				workspace.Name, workspace.ID, host, snapshot.Backend)
		case errors.Is(executeErr, backend.ErrClaudeBilling):
			turn.WaitingReason = waitingReasonClaudeBilling
			// Keep a newly reported session addressable so an explicit reset
			// can clear the circuit even if the first Turn failed.
			if claudeReplies.index == 0 && session.ID == "" && result.ProviderSessionID != "" {
				if err := s.store.UpsertBackendSession(ctx, backendSession); err != nil {
					log.Printf("save Claude billing session %s: %v", turn.ID, err)
				}
			}
		case claudeReplies.index > 0:
			// Only unanswered input may continue. Rotating the session and
			// retrying the original batch would repeat completed work.
		case errors.Is(executeErr, backend.ErrBackendIdleTimeout):
			turn.WaitingReason = waitingReasonBackendIdleTimeout
		case errors.Is(executeErr, backend.ErrContextWindowExceeded):
			turn.WaitingReason = waitingReasonContextWindow
			if turn.Attempt < maxTurnAttempts {
				// Retrying the same provider session cannot recover: its
				// transcript is already over the window. Supersede it so the
				// retry starts from a fresh context and can fit again.
				if err := s.store.CloseBackendSessionsForAgent(ctx, task.ID, turn.AgentID); err != nil {
					log.Printf("context window recovery: close backend sessions for %s/%s: %v", task.ID, turn.AgentID, err)
					turn.WaitingReason = ""
				} else {
					s.recordContextWindowReset(ctx, turn)
				}
			}
		}
		if claudeReplies.index == 0 {
			s.failTurn(context.Background(), &turn, task, executeErr)
			return
		}
		// The original batch already has an answer. Commit the session,
		// usage and failure together without failing over that batch.
		turn.Error, result.Reply = executeErr.Error(), turn.Result
		if result.ExitCode == 0 {
			result.ExitCode = 1
		}
	}
	turn.BackendSessionID = sessionID
	turn.Result = strings.TrimSpace(result.Reply)
	turn.ExitCode = &result.ExitCode
	turn.FinishedAt = now
	previous := turn.Status
	if result.ExitCode == 0 && turn.Result != "" {
		turn.Status = domain.TurnSucceeded
	} else {
		turn.Status = domain.TurnFailed
		if turn.Result == "" {
			turn.Error = fmt.Sprintf("backend exited with code %d without a reply", result.ExitCode)
		}
	}
	var reply *store.TurnReplyIntent
	if turn.Status == domain.TurnSucceeded && executeErr == nil && claudeReplies.index == 0 {
		reply = &store.TurnReplyIntent{WebOnly: webOnly}
	}
	if err := s.store.FinishTurnWithReply(context.Background(), turn, previous, backendSession, errors.Is(reusableSessionErr, sql.ErrNoRows), reply); err != nil {
		log.Printf("finish turn %s: %v", turn.ID, err)
		return
	}
	s.updateOrchestrationRouteStatus(context.Background(), turn)
	if turn.Result != "" && executeErr == nil {
		data := map[string]any{
			"round_id": turn.RoundID, "turn_id": turn.ID, "agent_id": turn.AgentID, "text": turn.Result,
		}
		if webOnly {
			data["web_only"] = true
		}
		if reply != nil {
			// The terminal transaction already fixed chat vs. update.
			event, projection := s.taskEvent(task.ID, "conversation", "", "agent_reply", data)
			finalItem := s.finalizeLiveTurnReply(turn.ID, projection)
			if finalItem.Category == "chat" {
				event.Data["entity_id"] = finalItem.ID
				s.publishCommittedEvent(context.Background(), event, projection)
			}
		} else {
			finalItem := claudeReplies.latest
			publish := turn.AgentID == "main" && !s.mainReplyIsIntermediate(context.Background(), turn)
			if claudeReplies.index == 0 {
				// Preserve the existing non-zero exit with output path.
				message, item := store.TurnReplyRecords(turn, publish, webOnly)
				var err error
				finalItem, err = s.store.FinalizeTurnReply(context.Background(), message, item)
				if err != nil {
					log.Printf("finish turn reply %s: %v", turn.ID, err)
					publish = false
				}
			}
			if publish && finalItem.Category == "chat" {
				s.emit(context.Background(), task.ID, "conversation", finalItem.ID, "agent_reply", data)
			}
		}
	}
	if turn.Status == domain.TurnSucceeded && handoff.ID != "" {
		_ = s.store.ConsumeAgentSessionHandoff(context.Background(), handoff.ID, now)
	}
	if turn.Status == domain.TurnSucceeded {
		// Any success proves the model works again, for every Task sharing it.
		s.clearModelCooldownAfterSuccess(context.Background(), snapshot)
		s.recordTurnDuration(context.Background(), turn)
		s.emitTurn(context.Background(), turn, "turn_succeeded", map[string]any{"exit_code": result.ExitCode})
	} else {
		if turn.Error == "" {
			turn.Error = fmt.Sprintf("backend exited with code %d", result.ExitCode)
		}
		_, _ = s.store.AddConversationItem(context.Background(), domain.ConversationItem{
			ID: domain.NewID("conversation"), TaskID: task.ID, RoundID: turn.RoundID, TurnID: turn.ID,
			AgentID: turn.AgentID, Category: "error", Kind: "turn_failed", Summary: turn.Error,
			Payload: map[string]any{"attempt": turn.Attempt, "exit_code": result.ExitCode}, CreatedAt: now,
		})
		s.recordTurnDuration(context.Background(), turn)
		s.emitTurn(context.Background(), turn, "turn_failed", map[string]any{
			"exit_code": result.ExitCode, "error": turn.Error,
		})
	}
	if turn.AgentID == "main" {
		terminalState := "succeeded"
		if turn.Status != domain.TurnSucceeded {
			terminalState = "failed"
		}
		s.SyncAgentChannelMessageStatuses(context.Background(), task.ID, turn.ID, "", terminalState, "", "")
	}
	s.afterTurnTerminal(context.Background(), task, turn)
}

// recordContextWindowReset tells the owner why the session was rotated. The
// failed turn itself keeps the provider's original 400 text as its error, so
// this is an explanation rather than a replacement for it.
func (s *Service) recordContextWindowReset(ctx context.Context, turn domain.Turn) {
	_, _ = s.store.AddConversationItem(ctx, domain.ConversationItem{
		ID: domain.NewID("conversation"), TaskID: turn.TaskID, RoundID: turn.RoundID, TurnID: turn.ID,
		AgentID: "aha", StreamAgentID: turn.AgentID, FromAgentID: "aha", ToAgentID: turn.AgentID,
		RouteKind: "session_control", Category: "update", Kind: "backend_session_auto_reset",
		Summary:   "上下文超出模型窗口，AHA 已重置该 Agent 的会话并自动重试一次",
		Payload:   map[string]any{"reason": waitingReasonContextWindow, "attempt": turn.Attempt},
		CreatedAt: s.now().UTC(),
	})
}

func (s *Service) dshSessionCanReuse(ctx context.Context, session domain.BackendSession, model domain.Model, envGroup domain.EnvGroup) bool {
	if session.Backend != "dsh" || model.Backend != "dsh" || envGroup.Backend != "dsh" {
		return false
	}
	previousProviderID, previousEnvGroupID, err := s.store.ModelProviderAndEnvGroup(ctx, session.ModelID)
	if err != nil || previousProviderID == "" || previousEnvGroupID == "" {
		return false
	}
	previousEnvGroup, err := s.store.EnvGroup(ctx, previousEnvGroupID)
	if err != nil {
		return false
	}
	return sameDSHSessionSecurityDomain(previousProviderID, previousEnvGroup, model.ProviderID, envGroup)
}

func (s *Service) dshSnapshotsShareSessionDomain(ctx context.Context, previous, next domain.RuntimeConfigSnapshot) bool {
	previousProviderID, previousEnvGroupID, previousErr := s.store.ModelProviderAndEnvGroup(ctx, previous.ModelID)
	nextProviderID, nextEnvGroupID, nextErr := s.store.ModelProviderAndEnvGroup(ctx, next.ModelID)
	if previousErr != nil || nextErr != nil || previousEnvGroupID == "" || nextEnvGroupID == "" {
		return false
	}
	previousEnvGroup, previousErr := s.store.EnvGroup(ctx, previousEnvGroupID)
	nextEnvGroup, nextErr := s.store.EnvGroup(ctx, nextEnvGroupID)
	if previousErr != nil || nextErr != nil {
		return false
	}
	return sameDSHSessionSecurityDomain(previousProviderID, previousEnvGroup, nextProviderID, nextEnvGroup)
}

func sameDSHSessionSecurityDomain(previousProviderID string, previous domain.EnvGroup, nextProviderID string, next domain.EnvGroup) bool {
	if previousProviderID == "" || previousProviderID != nextProviderID ||
		previous.ProviderID != previousProviderID || next.ProviderID != nextProviderID ||
		previous.Backend != "dsh" || next.Backend != "dsh" {
		return false
	}
	if !maps.Equal(credentialRefSet(previous.SecretRefs), credentialRefSet(next.SecretRefs)) {
		return false
	}
	return dshEnvGroupOrigin(previous.Environment) != "" &&
		dshEnvGroupOrigin(previous.Environment) == dshEnvGroupOrigin(next.Environment)
}

func credentialRefSet(refs map[string]string) map[string]bool {
	result := map[string]bool{}
	for _, ref := range refs {
		if ref = strings.TrimSpace(ref); ref != "" {
			result[ref] = true
		}
	}
	return result
}

func dshEnvGroupOrigin(environment map[string]string) string {
	for _, key := range []string{"OPENAI_BASE_URL", "ANTHROPIC_BASE_URL"} {
		raw := strings.TrimSpace(environment[key])
		if raw == "" {
			continue
		}
		parsed, err := url.Parse(raw)
		if err != nil || parsed.Scheme == "" || parsed.Host == "" {
			return ""
		}
		return strings.ToLower(parsed.Scheme + "://" + parsed.Host)
	}
	return ""
}

func channelRouteMode(channelContext map[string]any) string {
	route, _ := channelContext["route"].(map[string]any)
	return strings.TrimSpace(fmt.Sprint(route["mode"]))
}

func (s *Service) materializeSharedContext(
	ctx context.Context,
	workspace domain.Workspace,
	workDir string,
	root string,
	files map[string]string,
) (func(), error) {
	if strings.TrimSpace(root) == "" {
		return func() {}, nil
	}
	s.sharedContextMu.Lock()
	defer s.sharedContextMu.Unlock()
	scope := sharedContextScope(workspace, root)
	key := root
	if workspace.Transport == "ssh" {
		key = scope + "\x00" + root
	}
	state := s.sharedContexts[key]
	if state != nil && state.refs == 0 && (state.repairFailed || state.scope != scope || s.latestShared[scope] != root) {
		delete(s.sharedContexts, key)
		state = nil
	}
	reuse := state != nil
	if reuse && workspace.Transport == "ssh" {
		if state.repairFailed {
			return nil, errors.New("cannot rebuild a failed SSH shared snapshot while it is in use")
		}
		// A previous Turn's lease does not prove the files still exist.
		var err error
		reuse, err = workspacepkg.CheckSSHSharedContext(ctx, workspace, root, files, state.refs > 0)
		if err != nil {
			return nil, err
		}
	}
	if !reuse {
		if err := workspacepkg.MaterializeContext(ctx, workspace, workDir, root, files); err != nil {
			// A failed extraction can leave every file readable but truncated.
			// Keep outstanding leases and force a full rebuild once they drain.
			if state != nil {
				state.repairFailed = true
			}
			return nil, err
		}
		if state == nil {
			state = &sharedContextState{scope: scope, root: root}
			s.sharedContexts[key] = state
		}
	}
	state.refs++
	// When the latest SSH root is unchanged, use the acquisition round
	// trip for verification. Release still prunes obsolete snapshots.
	prune := workspace.Transport != "ssh" || s.latestShared[scope] != root
	s.latestShared[scope] = root
	if prune {
		if err := s.pruneSharedContextsLocked(ctx, workspace, workDir, scope, root); err == nil {
			s.dropPrunedSharedContextsLocked(scope)
		}
	}

	var once sync.Once
	return func() {
		once.Do(func() {
			s.sharedContextMu.Lock()
			defer s.sharedContextMu.Unlock()
			state.refs--
			latest := s.latestShared[scope]
			if latest == "" {
				return
			}
			if err := s.pruneSharedContextsLocked(context.Background(), workspace, workDir, scope, latest); err == nil {
				s.dropPrunedSharedContextsLocked(scope)
			}
		})
	}, nil
}

func sharedContextScope(workspace domain.Workspace, root string) string {
	if workspace.Transport == "native" {
		root = filepath.Clean(filepath.Dir(root))
		if runtime.GOOS == "windows" {
			root = strings.ToLower(root)
		}
		return "native\x00" + root
	}
	root = strings.ReplaceAll(root, "\\", "/")
	unc := strings.HasPrefix(root, "//")
	root = path.Dir(strings.TrimPrefix(root, "//"))
	if unc {
		root = "//" + strings.TrimPrefix(root, "/")
	}
	if workspacepkg.IsWindowsWorkspace(workspace) {
		root = strings.ToLower(root)
	}
	if workspace.Transport == "ssh" {
		port := workspace.SSHPort
		if port == 0 {
			port = 22
		}
		return fmt.Sprintf("ssh\x00%s\x00%d\x00%s\x00%s", workspace.SSHHost, port, workspace.SSHUser, root)
	}
	return workspace.Transport + "\x00" + root
}

func (s *Service) pruneSharedContextsLocked(
	ctx context.Context,
	workspace domain.Workspace,
	workDir string,
	scope string,
	currentRoot string,
) error {
	keep := make([]string, 0, len(s.sharedContexts)+1)
	for _, state := range s.sharedContexts {
		// Distinct SSH logins can share a filesystem. Protect active roots
		// across identities only for pruning. PruneSharedContexts filters
		// these paths to direct children of the current Task directory.
		sshRoot := workspace.Transport == "ssh" && strings.HasPrefix(state.scope, "ssh\x00")
		if state.refs > 0 && (state.scope == scope || sshRoot) {
			keep = append(keep, state.root)
		}
	}
	if latest := s.latestShared[scope]; latest != "" {
		keep = append(keep, latest)
	}
	return workspacepkg.PruneSharedContexts(ctx, workspace, workDir, currentRoot, keep)
}

func (s *Service) dropPrunedSharedContextsLocked(scope string) {
	latest := s.latestShared[scope]
	for key, state := range s.sharedContexts {
		if state.scope == scope && state.refs == 0 && state.root != latest {
			delete(s.sharedContexts, key)
		}
	}
}

func cloneUsageMap(input map[string]any) map[string]any {
	if len(input) == 0 {
		return map[string]any{}
	}
	result := make(map[string]any, len(input))
	for key, value := range input {
		result[key] = value
	}
	return result
}

func turnUsage(backendName string, current, baseline map[string]any) map[string]any {
	result := cloneUsageMap(current)
	if backendName != "codex" || len(baseline) == 0 {
		return result
	}
	for _, key := range []string{"input_tokens", "cached_input_tokens", "cache_read_input_tokens", "cache_creation_input_tokens", "output_tokens", "reasoning_output_tokens"} {
		currentValue := usageValue(current[key])
		baselineValue := usageValue(baseline[key])
		if currentValue >= baselineValue {
			result[key] = currentValue - baselineValue
		}
	}
	// Codex totals are session-wide even when a legacy baseline lacks
	// total_tokens. Derive this turn from the differenced counters.
	result["total_tokens"] = usageValue(result["input_tokens"]) + usageValue(result["output_tokens"])
	return result
}

func usageValue(value any) float64 {
	switch typed := value.(type) {
	case float64:
		return typed
	case int:
		return float64(typed)
	case int64:
		return float64(typed)
	case json.Number:
		result, _ := typed.Float64()
		return result
	default:
		return 0
	}
}

func appendAgentAPIToNoProxy(environment map[string]string, rawURL string) {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || parsed.Hostname() == "" {
		return
	}
	host := parsed.Hostname()
	for _, value := range strings.Split(environment["NO_PROXY"], ",") {
		if strings.EqualFold(strings.TrimSpace(value), host) {
			return
		}
	}
	if environment["NO_PROXY"] == "" {
		environment["NO_PROXY"] = host
	} else {
		environment["NO_PROXY"] += "," + host
	}
}

func (s *Service) mainReplyIsIntermediate(ctx context.Context, turn domain.Turn) bool {
	if turn.AgentID != "main" {
		return false
	}
	if pending, err := s.store.PendingInboxCount(ctx, turn.TaskID); err == nil && pending > 0 {
		return true
	}
	return s.mainHasConcurrentAgents(ctx, turn)
}

func (s *Service) mainHasConcurrentAgents(ctx context.Context, turn domain.Turn) bool {
	concurrent, _ := s.store.MainHasConcurrentAgents(ctx, turn)
	return concurrent
}

func (s *Service) transitionTurn(ctx context.Context, turn *domain.Turn, status domain.TurnStatus, eventType string) error {
	previous := turn.Status
	now := s.now().UTC()
	turn.Status = status
	switch status {
	case domain.TurnPreparing:
		turn.PreparedAt = now
	case domain.TurnRunning:
		turn.StartedAt = now
	}
	if err := s.store.UpdateTurn(ctx, *turn, previous); err != nil {
		return err
	}
	_ = s.store.UpdateTaskAgentStatus(ctx, turn.TaskID, turn.AgentID, string(status), now)
	s.updateOrchestrationRouteStatus(ctx, *turn)
	s.emitTurn(ctx, *turn, eventType, map[string]any{"status": status})
	return nil
}

// terminalWriteTimeout bounds a terminal-state write that must outlive the run
// context. It only covers one settlement, so a short timeout keeps a stuck
// database from blocking shutdown.
const terminalWriteTimeout = 5 * time.Second

// terminalWriteContext detaches a terminal settlement from the context that ran
// the turn. A canceled run context or a disconnected client must not prevent
// the interrupted/failed state from being stored, otherwise the turn stays
// non-terminal after its cancel handle is gone.
func terminalWriteContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), terminalWriteTimeout)
}

// runCanceled reports whether the shared run context has been canceled, i.e.
// the process is shutting down. A turn canceled by that shared context is left
// non-terminal on purpose: RecoverInterrupted requeues its claimed inbox items
// on the next start, while settling it here would mark them processed and
// silently drop queued owner messages. A user interruption cancels only the
// turn's own context, so this stays false and keeps the original semantics.
func (s *Service) runCanceled() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closing || s.runContext != nil && s.runContext.Err() != nil
}

// settleCanceledTurn settles a turn whose run context was canceled before it
// started executing. Such a turn returns through preparation error paths that
// cannot write with the canceled context, and the runTurn defer removes the
// cancel handle afterwards; without this the turn becomes a zombie.
//
// Only queued/preparing/starting turns are touched: once execution started the
// executor's own cancellation path settles the turn, and a stored succeeded or
// failed result always wins because terminal statuses are skipped. A shutdown
// cancellation is not a user interruption, so it leaves the turn non-terminal
// for RecoverInterrupted to requeue its claimed inbox items.
func (s *Service) settleCanceledTurn(runCtx context.Context, turnID string) {
	if runCtx.Err() == nil || s.runCanceled() {
		return
	}
	ctx, cancel := terminalWriteContext()
	defer cancel()
	turn, err := s.store.Turn(ctx, turnID)
	if err != nil || turn.Status.Terminal() {
		return
	}
	switch turn.Status {
	case domain.TurnQueued, domain.TurnPreparing, domain.TurnStarting:
	default:
		return
	}
	task, err := s.store.Task(ctx, turn.TaskID)
	if err != nil {
		return
	}
	s.interruptTurn(ctx, &turn, task)
}

func (s *Service) failTurn(ctx context.Context, turn *domain.Turn, task domain.Task, cause error) {
	if ctx.Err() != nil || errors.Is(cause, context.Canceled) {
		if s.runCanceled() {
			// Shutdown canceled the turn. Leave it non-terminal so the claimed
			// inbox stays recoverable instead of being marked processed through
			// afterTurnTerminal.
			return
		}
		// A user interruption is an interruption, not a backend failure, and the
		// settlement must not inherit the canceled run context.
		s.interruptTurn(context.Background(), turn, task)
		return
	}
	if s.failoverTurn(ctx, turn, task, cause) {
		return
	}
	if turn.Status == domain.TurnFailed {
		// failoverTurn settled the failed Turn but could not create its
		// replacement. Finish the normal failure bookkeeping so the Agent and
		// its requeued live inbox are not left waiting on a Turn that never ran.
		cleanupCtx, cleanupCancel := terminalWriteContext()
		defer cleanupCancel()
		_, _ = s.store.UpdateTaskAgentStatusFromTurn(cleanupCtx, *turn, "failed", s.now().UTC())
		s.settleRound(cleanupCtx, task.ID, turn.RoundID)
		return
	}
	cause = s.failoverExhausted(ctx, *turn, task, cause)
	ctx, cancel := terminalWriteContext()
	defer cancel()
	now := s.now().UTC()
	previous := turn.Status
	turn.Status, turn.Error, turn.FinishedAt = domain.TurnFailed, cause.Error(), now
	code := 1
	turn.ExitCode = &code
	if err := s.store.UpdateTurn(ctx, *turn, previous); err != nil {
		return
	}
	s.updateOrchestrationRouteStatus(ctx, *turn)
	_, _ = s.store.AddConversationItem(ctx, domain.ConversationItem{
		ID: domain.NewID("conversation"), TaskID: task.ID, RoundID: turn.RoundID, TurnID: turn.ID,
		AgentID: turn.AgentID, Category: "error", Kind: "turn_failed", Summary: cause.Error(),
		Payload: map[string]any{"attempt": turn.Attempt}, CreatedAt: now,
	})
	s.recordTurnDuration(ctx, *turn)
	s.emitTurn(ctx, *turn, "turn_failed", map[string]any{"error": cause.Error()})
	if turn.AgentID == "main" {
		s.SyncAgentChannelMessageStatuses(ctx, task.ID, turn.ID, "", "failed", "", "")
	}
	s.afterTurnTerminal(ctx, task, *turn)
}

// interruptTurn reports whether this call moved the turn to interrupted.
// The caller's context is intentionally ignored: interruption is often the
// reason it is already canceled, so the settlement must run detached to store
// the terminal status and its conversation item.
func (s *Service) interruptTurn(_ context.Context, turn *domain.Turn, task domain.Task) bool {
	ctx, cancel := terminalWriteContext()
	defer cancel()
	now := s.now().UTC()
	previous := turn.Status
	turn.Status, turn.FinishedAt = domain.TurnInterrupted, now
	code := 130
	turn.ExitCode = &code
	if err := s.store.UpdateTurn(ctx, *turn, previous); err != nil {
		return false
	}
	s.updateOrchestrationRouteStatus(ctx, *turn)
	_, _ = s.store.AddConversationItem(ctx, domain.ConversationItem{
		ID: domain.NewID("conversation"), TaskID: task.ID, RoundID: turn.RoundID, TurnID: turn.ID,
		AgentID: turn.AgentID, Category: "update", Kind: "turn_interrupted",
		Summary: turn.AgentID + " 已中断", CreatedAt: now,
	})
	s.recordTurnDuration(ctx, *turn)
	s.emitTurn(ctx, *turn, "turn_interrupted", nil)
	if turn.AgentID == "main" {
		s.SyncAgentChannelMessageStatuses(ctx, task.ID, turn.ID, "", "interrupted", "", "")
	}
	s.afterTurnTerminal(ctx, task, *turn)
	return true
}

func (s *Service) recordTurnDuration(ctx context.Context, turn domain.Turn) {
	total := elapsedBetween(turn.QueuedAt, turn.FinishedAt)
	queue := elapsedBetween(turn.QueuedAt, turn.PreparedAt)
	prepare := elapsedBetween(turn.PreparedAt, turn.StartedAt)
	run := elapsedBetween(turn.StartedAt, turn.FinishedAt)
	contextPrepare := elapsedBetween(turn.PreparedAt, turn.ContextReadyAt)
	sessionWake := elapsedBetween(turn.ContextReadyAt, turn.SessionReadyAt)
	backendStartEnd := turn.FirstEventAt
	if backendStartEnd.IsZero() {
		backendStartEnd = turn.BackendFinishedAt
	}
	backendStart := elapsedBetween(turn.StartedAt, backendStartEnd)
	active := elapsedBetween(turn.FirstEventAt, turn.BackendFinishedAt)
	finalize := elapsedBetween(turn.BackendFinishedAt, turn.FinishedAt)
	_, _ = s.store.AddConversationItem(ctx, domain.ConversationItem{
		ID: "conversation-turn-duration-" + turn.ID, TaskID: turn.TaskID, RoundID: turn.RoundID, TurnID: turn.ID,
		AgentID: "aha", StreamAgentID: turn.AgentID, FromAgentID: "aha", ToAgentID: turn.AgentID,
		RouteKind: "turn_status", Category: "update", Kind: "turn_duration",
		Summary: fmt.Sprintf("Turn %d 已结束，耗时 %s", turn.Sequence, time.Duration(total)*time.Millisecond),
		Payload: map[string]any{
			"agent_id": turn.AgentID, "turn_sequence": turn.Sequence, "attempt": turn.Attempt,
			"status": turn.Status, "elapsed_ms": total, "queue_duration_ms": queue,
			"prepare_duration_ms": prepare, "run_duration_ms": run,
			"context_prepare_duration_ms": contextPrepare, "session_wake_duration_ms": sessionWake,
			"backend_start_duration_ms": backendStart, "active_duration_ms": active,
			"finalize_duration_ms": finalize,
		},
		CreatedAt: turn.FinishedAt,
	})
}

func elapsedBetween(start, end time.Time) int64 {
	if start.IsZero() || end.IsZero() || end.Before(start) {
		return 0
	}
	return end.Sub(start).Milliseconds()
}

// cleanMemoryItems trims a replace-style list and enforces the card limits.
func cleanMemoryItems(field string, values []string, limit int) ([]string, error) {
	result := make([]string, 0, len(values))
	seen := map[string]bool{}
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" || seen[value] {
			continue
		}
		if len([]rune(value)) > domain.TaskMemoryItemMaxRunes {
			return nil, memoryUpdateInvalidf("%s entries hold at most %d characters each", field, domain.TaskMemoryItemMaxRunes)
		}
		seen[value] = true
		result = append(result, value)
	}
	if len(result) > limit {
		return nil, memoryUpdateInvalidf("%s holds at most %d entries; keep only what still matters", field, limit)
	}
	return result, nil
}

func applyMemoryUpdate(memory *domain.TaskMemory, turn domain.Turn, now time.Time, update MemoryUpdate) (*domain.TaskGoalChange, error) {
	stamp := &domain.MemoryWrite{TurnID: turn.ID, Sequence: turn.Sequence, At: now, Epoch: memory.Epoch}
	if !update.Empty() {
		memory.Writes.Last = stamp
	}
	if update.Status != nil {
		status := strings.TrimSpace(*update.Status)
		if len([]rune(status)) > domain.TaskMemoryStatusMaxRunes {
			return nil, memoryUpdateInvalidf("status holds at most %d characters; describe where the work stands, not its history", domain.TaskMemoryStatusMaxRunes)
		}
		memory.Status = status
		memory.StatusTurnID = turn.ID
		memory.StatusUpdatedAt = now
		memory.Writes.Status = stamp
	}
	if update.NextSteps != nil {
		items, err := cleanMemoryItems("next_steps", *update.NextSteps, domain.TaskMemoryMaxNextSteps)
		if err != nil {
			return nil, err
		}
		memory.NextSteps = items
		memory.Writes.NextSteps = stamp
	}
	if update.OpenQuestions != nil {
		items, err := cleanMemoryItems("open_questions", *update.OpenQuestions, domain.TaskMemoryMaxOpenQuestion)
		if err != nil {
			return nil, err
		}
		memory.OpenQuestions = items
		memory.Writes.OpenQuestions = stamp
	}
	if len(update.RemoveConstraints) > 0 {
		remove := map[string]bool{}
		for _, text := range update.RemoveConstraints {
			remove[strings.TrimSpace(text)] = true
		}
		kept := make([]domain.TaskMemoryNote, 0, len(memory.Constraints))
		for _, note := range memory.Constraints {
			if !remove[note.Text] {
				kept = append(kept, note)
			}
		}
		memory.Constraints = kept
	}
	if len(update.AddConstraints) > 0 {
		added, err := cleanMemoryItems("add_constraints", update.AddConstraints, domain.TaskMemoryMaxConstraints)
		if err != nil {
			return nil, err
		}
		existing := map[string]bool{}
		for _, note := range memory.Constraints {
			existing[note.Text] = true
		}
		for _, text := range added {
			if existing[text] {
				continue
			}
			memory.Constraints = append(memory.Constraints, domain.TaskMemoryNote{Text: text, TurnID: turn.ID, CreatedAt: now})
		}
		if len(memory.Constraints) > domain.TaskMemoryMaxConstraints {
			return nil, memoryUpdateInvalidf("constraints hold at most %d entries; remove one that no longer applies first", domain.TaskMemoryMaxConstraints)
		}
	}
	var goalEvent *domain.TaskGoalChange
	if update.CurrentGoal != nil {
		goal := strings.TrimSpace(*update.CurrentGoal)
		if goal == "" || len([]rune(goal)) > 2000 {
			return nil, memoryUpdateInvalidf("current goal is invalid")
		}
		changeType := strings.TrimSpace(update.GoalChangeType)
		if changeType == "" {
			changeType = "revise"
		}
		reason := strings.TrimSpace(update.GoalReason)
		if reason == "" {
			return nil, memoryUpdateInvalidf("goal_reason is required with current_goal: say why the goal changed")
		}
		goalEvent = &domain.TaskGoalChange{
			TaskID: memory.TaskID, RoundID: turn.RoundID, TurnID: turn.ID,
			SourceMessageID: turn.InputMessageID, GoalAfter: goal,
			ChangeType: changeType, Reason: reason, CreatedAt: now,
		}
	}
	return goalEvent, nil
}

// A retry of initial workspace preparation has no prior Turns or card
// actions. Normal completion and reopen record their events in the status transaction.
func (s *Service) recordTaskLifecycleGoalEvent(ctx context.Context, task domain.Task, changeType, reason string) {
	if strings.TrimSpace(task.CurrentGoal) == "" {
		return
	}
	if err := s.store.UpdateTaskGoalWithEvent(ctx, domain.TaskGoalChange{
		TaskID: task.ID, GoalAfter: task.CurrentGoal, ChangeType: changeType, Reason: reason,
		CreatedAt: s.now().UTC(),
	}); err != nil {
		log.Printf("record task %s goal event for %s: %v", changeType, task.ID, err)
	}
}

func (s *Service) createLegacyKnowledgeCandidates(ctx context.Context, projectID, taskID, turnID, branch, productLineID string, candidates []KnowledgeCandidate) ([]domain.KnowledgeEntry, []domain.KnowledgeProposal, error) {
	now := s.now().UTC()
	reviewSettings, _ := s.store.KnowledgeReviewSettings(ctx)
	reviewMode := "manual"
	if reviewSettings.AutoApprove {
		reviewMode = "auto"
	}
	result := make([]domain.KnowledgeEntry, 0, len(candidates))
	proposals := make([]domain.KnowledgeProposal, 0, len(candidates))
	for _, candidate := range candidates {
		if strings.TrimSpace(candidate.Title) == "" || strings.TrimSpace(candidate.Body) == "" {
			continue
		}
		scope := candidate.Scope
		if scope != "global" {
			scope = "project"
		}
		if scope == "global" && strings.TrimSpace(candidate.EntryID) == "" && (candidate.ParentID == nil || strings.TrimSpace(*candidate.ParentID) == "") {
			parentID := store.GlobalBehaviorLessonsKnowledgeID
			if strings.TrimSpace(candidate.Type) == "diagnostic" {
				parentID = store.GlobalTechnicalLessonsKnowledgeID
			}
			candidate.ParentID = &parentID
		}
		lineID := strings.TrimSpace(candidate.ProductLineID)
		if lineID == "" && scope == "project" {
			lineID = productLineID
		}
		entry := domain.KnowledgeEntry{
			ID: domain.NewID("knowledge"), Scope: scope, Type: candidate.Type, Title: candidate.Title,
			Body: candidate.Body, Status: domain.KnowledgeCandidate, Confidence: candidate.Confidence, Revision: 1,
			ContentHash:  fmt.Sprintf("%x", sha256.Sum256([]byte(strings.TrimSpace(candidate.Title)+"\n"+strings.TrimSpace(candidate.Body)))),
			SourceTaskID: taskID, SourceTurnID: turnID, BranchScope: branch, ProductLineID: lineID, CreatedAt: now, UpdatedAt: now,
		}
		if scope == "project" {
			entry.ProjectID = projectID
		}
		entry.Slug = store.KnowledgeSlug(entry.Title, entry.ID)
		applyKnowledgeHierarchy(&entry, candidate)
		baseRevision := 0
		foreignRevision := false
		if strings.TrimSpace(candidate.EntryID) != "" {
			existing, err := s.store.Knowledge(ctx, candidate.EntryID)
			if err != nil {
				return nil, nil, err
			}
			entry.ID, entry.CreatedAt = existing.ID, existing.CreatedAt
			entry.Scope, entry.ProjectID = existing.Scope, existing.ProjectID
			foreignRevision = existing.Scope == "project" && existing.ProjectID != projectID
			if foreignRevision {
				entry.BoundProjectID, entry.BindingMode = projectID, "project"
				entry.BranchScope, entry.ProductLineID = existing.BranchScope, existing.ProductLineID
			}
			entry.ParentID, entry.Slug = existing.ParentID, existing.Slug
			entry.SortOrder, entry.IsIndex = existing.SortOrder, existing.IsIndex
			applyKnowledgeHierarchy(&entry, candidate)
			if existing.IsIndex {
				entry.ProductLineID = ""
			}
			baseRevision = existing.Revision
			entry.Revision = baseRevision + 1
		}
		proposalReviewMode := reviewMode
		if foreignRevision {
			proposalReviewMode = "manual"
		}
		proposal := domain.KnowledgeProposal{
			ID: domain.NewID("knowledge_proposal"), EntryID: entry.ID, BaseRevision: baseRevision, Proposed: entry,
			SourceTaskID: taskID, SourceTurnID: turnID, Status: domain.KnowledgeProposalPending,
			ReviewMode: proposalReviewMode, Reason: strings.TrimSpace(candidate.Reason), CreatedAt: now, UpdatedAt: now,
		}
		created, err := s.store.CreateKnowledgeProposal(ctx, proposal)
		if err != nil {
			return nil, nil, err
		}
		if baseRevision > 0 {
			if stale, err := s.store.Knowledge(ctx, entry.ID); err == nil {
				s.linkTaskMemoryKnowledge(ctx, taskID, stale)
			}
		}
		s.emit(ctx, taskID, "knowledge_proposal", created.ID, "knowledge_proposal_created", map[string]any{"entry_id": created.EntryID, "title": created.Proposed.Title, "base_revision": created.BaseRevision})
		if reviewSettings.AutoApprove && !foreignRevision {
			approved, published, err := s.store.ApproveKnowledgeProposal(ctx, created.ID, s.now().UTC())
			if err != nil {
				return nil, nil, fmt.Errorf("auto-approve knowledge proposal %s: %w", created.ID, err)
			}
			s.linkTaskMemoryKnowledge(ctx, taskID, published)
			s.emit(ctx, taskID, "knowledge_proposal", approved.ID, "knowledge_proposal_approved", map[string]any{"entry_id": published.ID, "revision": published.Revision, "review_mode": "auto"})
			result = append(result, published)
			proposals = append(proposals, approved)
		} else {
			result = append(result, created.Proposed)
			proposals = append(proposals, created)
		}
	}
	return result, proposals, nil
}

func applyKnowledgeHierarchy(entry *domain.KnowledgeEntry, candidate KnowledgeCandidate) {
	if candidate.ParentID != nil {
		entry.ParentID = strings.TrimSpace(*candidate.ParentID)
	}
	if candidate.Slug != nil {
		entry.Slug = strings.TrimSpace(*candidate.Slug)
	}
	if candidate.SortOrder != nil {
		entry.SortOrder = *candidate.SortOrder
	}
	if candidate.IsIndex != nil {
		entry.IsIndex = *candidate.IsIndex
	}
}

func (s *Service) linkTaskMemoryKnowledge(ctx context.Context, taskID string, entry domain.KnowledgeEntry) {
	memory, err := s.store.TaskMemory(ctx, taskID)
	if err != nil {
		return
	}
	if memory.Extra == nil {
		memory.Extra = map[string]any{}
	}
	refs := []map[string]any{}
	if raw, ok := memory.Extra["knowledge_refs"]; ok {
		encoded, _ := json.Marshal(raw)
		_ = json.Unmarshal(encoded, &refs)
	}
	ref := map[string]any{
		"id": entry.ID, "scope": entry.Scope, "title": entry.Title, "type": entry.Type,
		"revision": entry.Revision, "status": entry.Status, "product_line_id": entry.ProductLineID,
	}
	found := false
	for index := range refs {
		if fmt.Sprint(refs[index]["id"]) == entry.ID {
			refs[index] = ref
			found = true
			break
		}
	}
	if !found {
		refs = append(refs, ref)
	}
	memory.Extra["knowledge_refs"] = refs
	memory.UpdatedAt = s.now().UTC()
	_ = s.store.UpsertTaskMemory(ctx, memory)
}

func (s *Service) applyKnowledgeFeedback(ctx context.Context, taskID string, feedback []KnowledgeFeedback) {
	for _, item := range feedback {
		entryID, kind := strings.TrimSpace(item.EntryID), strings.TrimSpace(item.Kind)
		if entryID == "" || (kind != "helped" && kind != "stale" && kind != "wrong") {
			continue
		}
		entry, err := s.store.FeedbackKnowledge(ctx, entryID, kind, timeString(s.now().UTC()))
		if err == nil {
			s.linkTaskMemoryKnowledge(ctx, taskID, entry)
			s.emit(ctx, taskID, "knowledge", entry.ID, "knowledge_feedback_recorded", map[string]any{"kind": kind, "title": entry.Title})
		}
	}
}

func resolveProductLine(lines []domain.ProductLine, branches ...string) domain.ProductLine {
	var fallback domain.ProductLine
	for _, line := range lines {
		if line.Default {
			fallback = line
		}
		for _, branch := range branches {
			branch = strings.TrimSpace(branch)
			if branch == "" || strings.TrimSpace(line.BranchPattern) == "" {
				continue
			}
			if matched, _ := path.Match(line.BranchPattern, branch); matched || line.BranchPattern == branch {
				return line
			}
		}
	}
	return fallback
}

func (s *Service) startTurn(turn domain.Turn) {
	s.mu.Lock()
	if s.closing {
		s.mu.Unlock()
		return
	}
	runContext := s.runContext
	if runContext == nil {
		runContext = context.Background()
	}
	runContext, cancel := context.WithCancel(runContext)
	s.cancels[turn.ID] = cancel
	s.runWG.Add(1)
	s.mu.Unlock()
	go func() {
		defer s.runWG.Done()
		defer func() {
			if recovered := recover(); recovered != nil {
				log.Printf("turn %s panicked: %v", turn.ID, recovered)
				recordPanic(s.store.DataDir(), "turn "+turn.ID, recovered)
			}
		}()
		s.runTurn(runContext, turn.ID)
	}()
}

// previousTurnForAgent returns the latest turn of the same agent that precedes
// current in sequence order.
func previousTurnForAgent(current domain.Turn, turns []domain.Turn) domain.Turn {
	var previous domain.Turn
	for _, candidate := range turns {
		if candidate.AgentID != current.AgentID || candidate.Sequence >= current.Sequence {
			continue
		}
		if previous.ID == "" || candidate.Sequence > previous.Sequence {
			previous = candidate
		}
	}
	return previous
}

// stopLeftoverBackendWriter makes sure the process that wrote the given backend
// session is no longer running before AHA appends to the same thread again.
//
// Only Codex needs this: its provider session is a rollout file that two
// processes would interleave. A session belongs to exactly one backend session
// id, so the isolated CODEX_HOME of that session identifies the writer without
// touching the operator's own Codex processes.
func (s *Service) stopLeftoverBackendWriter(ctx context.Context, task domain.Task, workspace domain.Workspace, query workspacepkg.WriterQuery) error {
	runner, closeRunner := workspacepkg.RunnerForOperation(workspace)
	defer closeRunner()
	pids, err := workspacepkg.FindWriterPIDs(ctx, runner, query)
	if err != nil {
		return err
	}
	if len(pids) == 0 {
		return nil
	}
	if err := workspacepkg.TerminateProcesses(ctx, runner, pids); err != nil {
		return err
	}
	_, _ = s.store.AddConversationItem(ctx, domain.ConversationItem{
		ID: domain.NewID("conversation"), TaskID: task.ID, AgentID: "aha", StreamAgentID: "main",
		FromAgentID: "aha", ToAgentID: "main", RouteKind: "recovery",
		Category: "update", Kind: "backend_writer_stopped",
		Summary:   fmt.Sprintf("已终止上一轮遗留的后端进程（%d 个），避免同一会话被并发写入", len(pids)),
		Payload:   map[string]any{"pids": pids, "env_name": query.EnvName, "env_value": query.EnvValue, "resume_session_id": query.ResumeSessionID},
		CreatedAt: s.now().UTC(),
	})
	return nil
}

// conversationRoundKeys lists the round keys recent context groups the chat
// items by: the round ID, or the turn ID of an item without a round. The
// prompt looks up incomplete rounds only under these keys.
func conversationRoundKeys(items []domain.ConversationItem) []string {
	keys := make([]string, 0, len(items))
	for _, item := range items {
		if item.Category != "chat" {
			continue
		}
		key := item.RoundID
		if key == "" {
			key = item.TurnID
		}
		if key != "" {
			keys = append(keys, key)
		}
	}
	return keys
}

func recoveryContextNeeds(current domain.Turn, turns []domain.Turn, hasReusableSession bool, handoff string) (bool, bool, bool) {
	previous := previousTurnForAgent(current, turns)
	abnormalPrevious := previous.ID != "" && !previous.Status.EndedCleanly()
	recoveryHandoff := previous.ID != "" && previous.Status == domain.TurnInterrupted && previous.RoundID != "" && previous.RoundID == current.RoundID && previous.InputMessageID == current.InputMessageID
	diagnostics := abnormalPrevious || current.Attempt > 1
	recent := !hasReusableSession || strings.TrimSpace(handoff) != "" || abnormalPrevious
	return recent, recoveryHandoff, diagnostics
}

func includeRecentContextForTurn(agentID string, recovery bool) bool {
	return agentID == "main" || recovery
}

// recentContextClaims resolves the inbox batches of earlier failed or
// interrupted Turns in the current Round to the user conversation items they
// actually claimed. ConversationItem.TurnID is empty for owner and channel
// user messages, so the prompt must not infer this attribution from the items.
func (s *Service) recentContextClaims(ctx context.Context, current domain.Turn, turns []domain.Turn) ([]prompt.RecentContextClaim, error) {
	if current.RoundID == "" {
		return nil, nil
	}
	type selectedTurn struct {
		id      string
		batchID string
	}
	var selected []selectedTurn
	var batchIDs []string
	seenBatch := map[string]bool{}
	for _, candidate := range turns {
		if candidate.ID == "" || candidate.ID == current.ID || candidate.RoundID != current.RoundID {
			continue
		}
		if candidate.Status != domain.TurnFailed && candidate.Status != domain.TurnInterrupted {
			continue
		}
		if current.Sequence > 0 && candidate.Sequence >= current.Sequence {
			continue
		}
		batchID := strings.TrimSpace(candidate.InboxBatchID)
		if batchID == "" || seenBatch[batchID] {
			continue
		}
		seenBatch[batchID] = true
		batchIDs = append(batchIDs, batchID)
		selected = append(selected, selectedTurn{id: candidate.ID, batchID: batchID})
	}
	if len(batchIDs) == 0 {
		return nil, nil
	}
	itemsByBatch, err := s.store.ClaimedUserConversationItemIDs(ctx, current.TaskID, batchIDs)
	if err != nil {
		return nil, err
	}
	claims := make([]prompt.RecentContextClaim, 0, len(selected))
	for _, item := range selected {
		itemIDs := itemsByBatch[item.batchID]
		if len(itemIDs) == 0 {
			continue
		}
		claims = append(claims, prompt.RecentContextClaim{TurnID: item.id, ItemIDs: itemIDs})
	}
	return claims, nil
}

func (s *Service) spawnAgentTurns(
	ctx context.Context,
	task domain.Task,
	parent domain.Turn,
	actions []AgentAction,
	integrationInstructions string,
) (string, int, error) {
	var assignments []store.PreparedCollaborationAssignment
	routesByAgent := map[string]map[string]any{}
	var rejections []CollaborationAssignmentRejection
	limitReached := false
	// requested tracks explicit agent IDs in this batch. A repeated ID is an
	// input error even when the earlier action never reached the queue (for
	// example its model configuration failed), so it is checked before any
	// dispatch instead of relying on the earlier insert succeeding.
	requested := map[string]bool{}
	batchID := domain.NewID("collaboration_batch")
	for index, action := range actions {
		if strings.TrimSpace(action.Assignment) == "" {
			continue
		}
		requestedID := strings.ToLower(strings.TrimSpace(action.AgentID))
		if task.CollaborationMode == "auto" && requestedID != "" && requestedID != "main" {
			if requested[requestedID] {
				rejections = append(rejections, withinBatchAssignmentRejection(
					normalizedSubAgentID(action.AgentID, index+1),
				))
				continue
			}
			requested[requestedID] = true
		}
		actualAgentID, assignment, enqueueErr := s.prepareAgentAssignment(ctx, task, parent, action, index+1, batchID, routesByAgent)
		if enqueueErr != nil {
			var rejection *CollaborationAssignmentRejection
			if errors.As(enqueueErr, &rejection) {
				item := *rejection
				// A duplicate of an agent accepted earlier in this same call is
				// a within-batch duplicate (for example a blank agent_id that
				// resolved to the same slot as an explicit one); otherwise it
				// came from an earlier submission in this Turn.
				// prepareAgentAssignment already refuses such an action before
				// it validates or writes anything; this keeps the
				// classification for a duplicate that surfaces from the
				// per-Turn check.
				if routesByAgent[item.AgentID] != nil && item.Code == CollaborationAssignmentDuplicate {
					item = withinBatchAssignmentRejection(item.AgentID)
				}
				rejections = append(rejections, item)
				continue
			}
			// Existing non-duplicate rejections (single mode, agent limit,
			// permission ceiling) are already recorded as orchestration errors.
			if errors.Is(enqueueErr, ErrAgentLimitReached) {
				limitReached = true
			}
			log.Printf("collaboration assignment for task %s turn %s: %v", task.ID, parent.ID, enqueueErr)
			continue
		}
		if assignment.Item.ID == "" {
			continue
		}
		if routesByAgent[actualAgentID] != nil {
			rejections = append(rejections, withinBatchAssignmentRejection(actualAgentID))
			continue
		}
		assignments = append(assignments, assignment)
		title := strings.TrimSpace(action.Title)
		if title == "" {
			if agent, err := s.store.TaskAgent(ctx, task.ID, actualAgentID); err == nil {
				title = agent.Title
			}
		}
		routesByAgent[actualAgentID] = map[string]any{
			"agent_id": actualAgentID, "title": title, "assignment": strings.TrimSpace(action.Assignment),
			"status": string(domain.TurnQueued), "batch_id": batchID,
		}
	}
	now := s.now().UTC()
	var routed []string
	if len(assignments) > 0 {
		var duplicates []string
		var err error
		routed, duplicates, err = s.store.EnqueueCollaborationBatch(ctx, domain.CollaborationBatch{
			ID: batchID, TaskID: task.ID, RoundID: parent.RoundID, ParentTurnID: parent.ID,
			IntegrationInstructions: integrationInstructions,
			Status:                  domain.CollaborationBatchPending, CreatedAt: now, UpdatedAt: now,
		}, assignments)
		if err != nil {
			if errors.Is(err, store.ErrRoundTerminal) {
				err = ErrAgentCallForbidden
			}
			return "", 0, err
		}
		for _, agentID := range duplicates {
			rejections = append(rejections, *duplicateAssignmentRejection(agentID, parent.ID))
		}
	}
	if len(routed) == 0 {
		if len(rejections) > 0 {
			return "", 0, &CollaborationAssignmentError{Rejected: rejections}
		}
		if limitReached {
			// A fully rejected submission must not look like a successful empty
			// batch. Partial batches keep their accepted work and stay on the
			// success path above.
			return "", 0, ErrAgentLimitReached
		}
		return "", 0, nil
	}
	routes := make([]map[string]any, 0, len(routed))
	for _, agentID := range routed {
		routes = append(routes, routesByAgent[agentID])
		s.emit(ctx, task.ID, "inbox", agentID, "agent_assignment_queued", map[string]any{
			"round_id": parent.RoundID, "agent_id": agentID, "source_turn_id": parent.ID,
		})
	}
	if len(routed) > 0 {
		// A Turn may submit more than one batch. The card is identified by the
		// parent Turn, so a later batch belongs on the card that is already there:
		// inserting a second row for the same Turn collided on that id, and the
		// discarded error left a card naming fewer agents than were running.
		merged, mergeErr := s.store.MergeAgentBatchDispatch(ctx, parent.ID, batchID, routed, routes)
		if mergeErr != nil {
			s.emit(ctx, task.ID, "agent_batch", parent.ID, "agent_batch_card_failed", map[string]any{
				"parent_turn_id": parent.ID, "error": mergeErr.Error(),
			})
		} else if !merged {
			if _, err := s.store.AddConversationItem(ctx, domain.ConversationItem{
				ID: "conversation-agent-batch-" + parent.ID, TaskID: task.ID, RoundID: parent.RoundID, TurnID: parent.ID,
				AgentID: "aha", StreamAgentID: "main", FromAgentID: "aha", ToAgentID: "main",
				RouteKind: "orchestration", Category: "update", Kind: "agent_batch_dispatched",
				Summary: fmt.Sprintf("AHA 已向 %d 个子 Agent 路由任务", len(routed)),
				Payload: map[string]any{"parent_turn_id": parent.ID, "batch_id": batchID, "batch_ids": []string{batchID}, "agent_ids": routed, "agent_routes": routes}, CreatedAt: now,
			}); err != nil {
				// The sub agents are already queued, so the dispatch stands; the
				// failure is recorded rather than swallowed, because a silently
				// missing card is what let this go unnoticed.
				s.emit(ctx, task.ID, "agent_batch", parent.ID, "agent_batch_card_failed", map[string]any{
					"parent_turn_id": parent.ID, "error": err.Error(),
				})
			}
		}
		s.emit(ctx, task.ID, "agent_batch", parent.ID, "agent_batch_dispatched", map[string]any{
			"round_id": parent.RoundID, "parent_turn_id": parent.ID, "batch_id": batchID, "agent_ids": routed,
		})
	}
	for _, agentID := range routed {
		_, _, _ = s.scheduleAgent(ctx, task.ID, agentID)
	}
	if len(rejections) > 0 {
		return batchID, len(routed), &CollaborationAssignmentError{
			BatchID: batchID, Created: len(routed), Accepted: routed, Rejected: rejections,
		}
	}
	return batchID, len(routed), nil
}

func normalizedSubAgentID(value string, fallback int) string {
	value = strings.ToLower(strings.TrimSpace(value))
	if strings.HasPrefix(value, "sub-") {
		valid := true
		for _, character := range value[4:] {
			if character < '0' || character > '9' {
				valid = false
				break
			}
		}
		if valid && len(value) > 4 {
			return value
		}
	}
	return fmt.Sprintf("sub-%03d", fallback)
}

func (s *Service) settleRound(ctx context.Context, taskID, roundID string) {
	s.settleRoundWithOwnership(ctx, taskID, roundID, false)
}

func (s *Service) settleRoundWithOwnership(ctx context.Context, taskID, roundID string, recovery bool) {
	if roundID == "" {
		return
	}
	s.settleMu.Lock()
	round, origin, err := s.closeRoundLocked(ctx, taskID, roundID, recovery)
	if err != nil {
		s.retryRoundClose(taskID, roundID)
	} else if !recovery || round.ID != "" {
		// A scan that deferred to a local callback did not resolve a failed
		// close the callback may already have registered.
		s.mu.Lock()
		delete(s.roundCloses, roundID)
		s.mu.Unlock()
	}
	s.settleMu.Unlock()
	if err != nil {
		log.Printf("settle round %s: %v", roundID, err)
		return
	}
	if round.ID != "" {
		if err := s.finishRoundStatus(ctx, round, origin, false, store.TaskStatusSourceDefault); err != nil {
			log.Printf("finish round %s: %v", round.ID, err)
		}
	}
}

// closeRoundLocked publishes the terminal Round and its v199 receipt. A
// zero Round means the snapshot no longer permits a close.
func (s *Service) closeRoundLocked(ctx context.Context, taskID, roundID string, recovery bool) (domain.TaskRound, *domain.Turn, error) {
	round, err := s.store.Round(ctx, roundID)
	if errors.Is(err, sql.ErrNoRows) || err == nil && round.TaskID != taskID {
		return domain.TaskRound{}, nil, nil
	}
	if err != nil || round.Status.Terminal() {
		return round, nil, err
	}
	turns, err := s.store.TurnsForRound(ctx, roundID)
	if err != nil || len(turns) == 0 {
		return domain.TaskRound{}, nil, err
	}
	if recovery && s.roundHasLocalTurn(turns) {
		return domain.TaskRound{}, nil, nil
	}
	for _, turn := range turns {
		if !turn.Status.Terminal() {
			return domain.TaskRound{}, nil, nil
		}
	}
	main := latestTurnsByAgent(turns)["main"]
	previous := round.Status
	round.FinishedAt = s.now().UTC()
	switch main.Status {
	case domain.TurnSucceeded:
		round.Status = domain.RoundCompleted
	case domain.TurnInterrupted:
		round.Status = domain.RoundInterrupted
	default:
		round.Status = domain.RoundFailed
	}
	settled, err := s.store.SettleRound(ctx, round, previous, turns[len(turns)-1].Sequence)
	if err != nil || !settled {
		return domain.TaskRound{}, nil, err
	}
	return round, &main, nil
}

func latestTurnsByAgent(turns []domain.Turn) map[string]domain.Turn {
	result := map[string]domain.Turn{}
	for _, turn := range turns {
		current, ok := result[turn.AgentID]
		if !ok || turn.Generation > current.Generation || turn.Generation == current.Generation && turn.Attempt >= current.Attempt {
			result[turn.AgentID] = turn
		}
	}
	return result
}

func (s *Service) recordExecutionEvent(ctx context.Context, turn domain.Turn, event ExecutionEvent) {
	s.noteExecutionActivity(turn, event)
	if event.Type == "agent_progress" && strings.EqualFold(fmt.Sprint(event.Data["phase"]), "streaming") {
		return
	}
	category, kind, summary := "", event.Type, ""
	durableUpdate := false
	switch event.Type {
	case "agent_progress":
		category = "update"
		summary = firstText(event.Data, "message", "phase", "status")
	case "agent_reasoning":
		category = domain.ConversationCategoryUpdate
		kind = domain.ConversationKindReasoning
		summary = firstText(event.Data, "text")
		durableUpdate = true
	case "agent_message":
		text := firstText(event.Data, "text", "message")
		if final, _ := event.Data["final"].(bool); final {
			break
		}
		category = "update"
		kind = "agent_message_update"
		summary = text
		durableUpdate, _ = event.Data["intermediate"].(bool)
	case "agent_command_started", "agent_command_finished":
		category = "tool"
		summary = firstText(event.Data, "command", "tool_name")
	case "agent_error":
		category = "error"
		summary = firstText(event.Data, "message", "error")
	case "agent_stalled":
		category = "update"
		kind = "agent_stalled"
		summary = fmt.Sprintf("Backend 已连续 %s 未产生新的流式事件，仍在等待响应", watchdogIdle(event.Data))
		if tools := watchdogToolLabel(event.Data); tools != "" {
			summary = fmt.Sprintf("Backend 已连续 %s 无新事件，正在等待未退出的工具：%s%s", watchdogIdle(event.Data), tools, watchdogReplyNote(event.Data))
		}
	case "agent_heartbeat":
		category = "update"
		kind = "agent_stalled_heartbeat"
		summary = fmt.Sprintf("Backend 仍未产生新的流式事件，已等待 %s", watchdogIdle(event.Data))
		if tools := watchdogToolLabel(event.Data); tools != "" {
			summary = fmt.Sprintf("仍在等待未退出的工具：%s，已静默 %s%s", tools, watchdogIdle(event.Data), watchdogReplyNote(event.Data))
		}
	case "agent_resumed":
		category = "update"
		kind = "agent_resumed"
		summary = "Backend 已恢复活动"
	case "agent_idle_timeout":
		category = "error"
		summary = fmt.Sprintf("Backend 无在途工具，已静默 %s，触发空闲超时", watchdogIdle(event.Data))
		if firstText(event.Data, "timeout_reason") == "active_tool_idle_timeout" {
			summary = fmt.Sprintf("在途工具 %s 已静默 %s，达到工具静默上限，已取消本轮", watchdogToolLabel(event.Data), watchdogIdle(event.Data))
		}
	case "claude_exit_grace_expired":
		category = "update"
		summary = "Claude 已返回答复，但未按时退出，无法确认本次执行的进程是否已停止。下轮将使用新会话"
		if event.Data["process_tree_stopped"] == true {
			summary = "Claude 已返回答复，但未按时退出，Runner 已确认停止本次执行的进程"
		}
	case "agent_turn_timeout":
		category = "error"
		summary = "Backend 已达到 Turn 总时限"
		if count := usageValue(event.Data["active_tool_count"]); count > 0 {
			summary = fmt.Sprintf("Backend 达到 Turn 总时限时，仍有 %d 个工具调用在途", int(count))
		}
	}
	if category != "" {
		if summary == "" {
			summary = event.Type
		}
		item := domain.ConversationItem{
			ID: domain.NewID("conversation"), TaskID: turn.TaskID, RoundID: turn.RoundID, TurnID: turn.ID,
			AgentID: turn.AgentID, Category: category, Kind: kind, Summary: summary,
			Payload: event.Data, CreatedAt: s.now().UTC(),
		}
		if durableUpdate {
			item.StreamAgentID = turn.AgentID
			item.FromAgentID = turn.AgentID
			item.ToAgentID = "owner"
			item.RouteKind = "agent_progress"
			write := s.store.AddConversationItem
			if kind == "agent_message_update" {
				// A durable update carries the text a stream placeholder of
				// this Turn may already show (agy shows text before a tool
				// starts or the Turn fails). Replace the placeholder in one
				// transaction so a failed write keeps it.
				write = s.store.ReplaceBackendStreamItem
			}
			if stored, storeErr := write(ctx, item); storeErr == nil {
				event.Data["conversation_item_id"] = stored.ID
			} else {
				log.Printf("turn %s: store %s: %v", turn.ID, kind, storeErr)
			}
		} else if kind == "agent_message_update" {
			if stored, storeErr := s.store.UpsertBackendStreamItem(ctx, item); storeErr == nil {
				event.Data["conversation_item_id"] = stored.ID
			}
		} else {
			if stored, storeErr := s.store.AddConversationItem(ctx, item); storeErr == nil {
				event.Data["conversation_item_id"] = stored.ID
			}
		}
	}
	s.emitTurn(ctx, turn, event.Type, event.Data)
}

// watchdogIdle renders a watchdog event's idle_ms to whole seconds.
func watchdogIdle(data map[string]any) time.Duration {
	return (time.Duration(usageValue(data["idle_ms"])) * time.Millisecond).Round(time.Second)
}

// watchdogToolLabel names the outstanding tools of a watchdog event, or returns
// "" when none were outstanding.
func watchdogToolLabel(data map[string]any) string {
	count := int(usageValue(data["active_tool_count"]))
	if count <= 0 {
		return ""
	}
	var names []string
	switch values := data["active_tools"].(type) {
	case []string:
		names = values
	case []any:
		for _, value := range values {
			if name := strings.TrimSpace(fmt.Sprint(value)); name != "" {
				names = append(names, name)
			}
		}
	}
	if len(names) == 0 {
		return fmt.Sprintf("%d 个工具调用", count)
	}
	return fmt.Sprintf("%s（%d 个调用）", strings.Join(names, "、"), count)
}

func watchdogReplyNote(data map[string]any) string {
	if produced, _ := data["reply_produced"].(bool); produced {
		return "；正文已输出"
	}
	return ""
}

func firstText(data map[string]any, keys ...string) string {
	for _, key := range keys {
		if value := strings.TrimSpace(fmt.Sprint(data[key])); value != "" && value != "<nil>" {
			return value
		}
	}
	return ""
}

func (s *Service) emitTurn(ctx context.Context, turn domain.Turn, eventType string, data map[string]any) {
	if data == nil {
		data = map[string]any{}
	}
	data["round_id"] = turn.RoundID
	data["turn_id"] = turn.ID
	data["agent_id"] = turn.AgentID
	data["attempt"] = turn.Attempt
	data["generation"] = turn.Generation
	data["required"] = turn.Required
	// The same snapshot type is returned by Task detail. Old clients ignore it.
	data["activity"] = s.activitySnapshot(turn)
	s.emit(ctx, turn.TaskID, "turn", turn.ID, eventType, data)
}

func (s *Service) emit(ctx context.Context, taskID, aggregateType, aggregateID, eventType string, data map[string]any) {
	event, projection := s.taskEvent(taskID, aggregateType, aggregateID, eventType, data)
	seq, err := s.store.AppendEventWithChannel(ctx, event, projection)
	if err != nil {
		log.Printf("append task event %s (%s): %v", event.ID, eventType, err)
		return
	}
	event.Sequence = seq
	s.publishCommittedEvent(ctx, event, projection)
}

func channelSemanticEvent(taskID, eventType string, data map[string]any) (string, string, map[string]any, string, bool) {
	agentID := ""
	if rawAgentID, exists := data["agent_id"]; exists && rawAgentID != nil {
		agentID = strings.TrimSpace(fmt.Sprint(rawAgentID))
	}
	if agentID != "" && agentID != "main" {
		return "", "", nil, "", false
	}
	roundID := strings.TrimSpace(fmt.Sprint(data["round_id"]))
	payload := map[string]any{"task_id": taskID, "round_id": roundID, "turn_id": strings.TrimSpace(fmt.Sprint(data["turn_id"]))}
	eventClass, semanticType := "", eventType
	switch eventType {
	case "agent_reply":
		if data["web_only"] == true {
			return "", "", nil, "", false
		}
		eventClass, semanticType, payload["text"] = "message", "agent_reply", firstText(data, "text")
	case "agent_message":
		if intermediate, _ := data["intermediate"].(bool); !intermediate {
			return "", "", nil, "", false
		}
		eventClass, semanticType, payload["text"] = "update", "agent_message_update", firstText(data, "text", "message")
	case "agent_progress", "agent_stalled", "agent_resumed", "agent_idle_timeout":
		eventClass, semanticType, payload["text"] = "update", eventType, firstText(data, "message", "phase", "status")
	case "agent_error", "turn_failed":
		eventClass, semanticType, payload["error"] = "error", "agent_error", firstText(data, "message", "error")
	case "round_completed":
		eventClass, semanticType, payload["status"] = "status", "waiting_user", "waiting_user"
	case "round_failed", "round_interrupted", "task_completed":
		eventClass, semanticType, payload["status"] = "status", "terminal", eventType
	default:
		return "", "", nil, "", false
	}
	return eventClass, semanticType, payload, store.ChannelCoalesceKey(taskID, roundID, semanticType), true
}

func appendUnique(existing []string, values ...string) []string {
	seen := make(map[string]struct{}, len(existing))
	for _, item := range existing {
		seen[item] = struct{}{}
	}
	for _, item := range values {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		if _, ok := seen[item]; ok {
			continue
		}
		existing = append(existing, item)
		seen[item] = struct{}{}
	}
	return existing
}

func timeString(value time.Time) string {
	if value.IsZero() {
		return ""
	}
	return value.UTC().Format(time.RFC3339Nano)
}

func permissionsJSON(filesystem, approval string) string {
	if filesystem == "" {
		filesystem = "workspace-write"
	}
	if approval == "" {
		approval = "never"
	}
	payload, _ := json.Marshal(map[string]string{"filesystem": filesystem, "approval": approval})
	return string(payload)
}

func parsePermissionsJSON(value string) (filesystem, approval string) {
	filesystem, approval = "workspace-write", "never"
	var payload map[string]string
	if json.Unmarshal([]byte(value), &payload) == nil {
		if filesystem = payload["filesystem"]; filesystem == "" {
			filesystem = "workspace-write"
		}
		if approval = payload["approval"]; approval == "" {
			approval = "never"
		}
	}
	return filesystem, approval
}

func executionPermissions(backend, permissions string) (filesystem, approval string) {
	filesystem, approval = parsePermissionsJSON(permissions)
	if backend == "agy" && !strictSnapshotWritable(permissions) {
		filesystem = "read-only"
	}
	return filesystem, approval
}

func (s *Service) holdHostLogin(ctx context.Context, item domain.Workspace, cfg domain.RuntimeConfigSnapshot) (func(), error) {
	if _, ok := workspacepkg.RunnerFor(item).(workspacepkg.LocalRunner); ok {
		if cfg.UsesWorkspaceCodexLogin() && cfg.CodexAccountID == "" && s.codex != nil {
			return s.codex.UseHostLogin(ctx)
		}
		if cfg.Backend == "claude" && cfg.EnvGroupID == domain.ClaudeNativeEnvGroupID && cfg.ClaudeAccountID == "" && s.claudeAccounts != nil {
			return s.claudeAccounts.UseHostLogin(ctx)
		}
	}
	return func() {}, nil
}
