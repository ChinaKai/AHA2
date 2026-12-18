package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

const (
	// The wake-up briefing is consumed by an MCP client that caps a single
	// tool result. Keep default history bounded and let the pet opt into
	// more history explicitly instead of always paying for 20 full rows.
	petWorkStateDefaultHistoryLimit = 8
	petWorkStateMaxHistoryLimit     = 50
	petWorkStateMaxTurnResultChars  = 20000
	// petWorkStateDefaultBudgetBytes is the target for default briefings.
	// History and optional details can shrink to meet it. Every open Task
	// and notification keeps its identity and status.
	petWorkStateDefaultBudgetBytes = 16 * 1024
	// knowledgeSyncNotificationMinDetailRunes is the floor used when the
	// default budget has to shorten notification prose. Identity and status are
	// never trimmed, so the pet can still ack or resolve the right row.
	knowledgeSyncNotificationMinDetailRunes = 24
	// Pet events include control/approval rows that are not part of the work
	// list, so read a wider window than the requested item count.
	petWorkStateEventWindowMin     = 100
	petWorkStateEventWindowPerItem = 10
	petWorkStateEventWindowMax     = 1000
	// petChannelStuckPendingThreshold applies only to rows that have never
	// been attempted (attempts=0): a worker that never even claimed them is
	// the strongest signal that outbound delivery is stuck.
	petChannelStuckPendingThreshold = 5 * time.Minute
	// petChannelAttemptedPendingThreshold is wider because rows with attempts>0
	// may legitimately sit in retry backoff before the next claim. It also
	// applies to attempts=0 rows queued behind an earlier pending/leased row:
	// ClaimChannelDeliveries intentionally will not claim them yet.
	petChannelAttemptedPendingThreshold = 20 * time.Minute
	// petChannelPendingBacklog marks sustained accumulation even when the
	// oldest row has not crossed either age threshold yet.
	petChannelPendingBacklog = 20
	// petChannelHealthListLimit bounds the rendered channel rows. The list
	// of degraded channel identities used for preflight is uncapped.
	petChannelHealthListLimit = 20
)

type PetWorkItem struct {
	Kind           string `json:"kind"`
	TargetType     string `json:"target_type"`
	TargetID       string `json:"target_id"`
	Title          string `json:"title,omitempty"`
	CreatedAt      string `json:"created_at,omitempty"`
	CurrentStatus  string `json:"current_status,omitempty"`
	LastTurnStatus string `json:"last_turn_status,omitempty"`
	LastTurnError  string `json:"last_turn_error,omitempty"`
	LastTurnResult string `json:"last_turn_result,omitempty"`
	Note           string `json:"note,omitempty"`
	TurnID         string `json:"turn_id,omitempty"`
	*PetTurnResultMeta
}

// PetOpenTask is a still-open Task the pet created, took over, or follows.
// CreatedByPet identifies Tasks the pet is responsible for closing, including
// Tasks created through takeover. The list is independent of recent events.
type PetOpenTask struct {
	ID                string `json:"id"`
	Code              string `json:"code,omitempty"`
	CreatedByPet      bool   `json:"created_by_pet"`
	Title             string `json:"title"`
	Project           string `json:"project,omitempty"`
	Workspace         string `json:"workspace,omitempty"`
	Status            string `json:"status"`
	Goal              string `json:"goal,omitempty"`
	CreatedAt         string `json:"created_at,omitempty"`
	UpdatedAt         string `json:"updated_at,omitempty"`
	AgeMinutes        int    `json:"age_minutes"`
	LastTurnStatus    string `json:"last_turn_status,omitempty"`
	LastTurnError     string `json:"last_turn_error,omitempty"`
	LastTurnResult    string `json:"last_turn_result,omitempty"`
	TurnID            string `json:"turn_id,omitempty"`
	NeedsAttention    bool   `json:"needs_attention"`
	AttentionReason   string `json:"attention_reason,omitempty"`
	PendingApprovalID string `json:"pending_approval_id,omitempty"`
	// OwnerQuestions counts the decisions the Task's own state card says are
	// waiting on the Owner. aha_task_detail returns their text.
	OwnerQuestions int `json:"owner_questions,omitempty"`
	// Followup is "handed_back" when the pet handed the Task's follow-up back
	// to the Task itself: it stays listed but is no longer nudged.
	Followup string `json:"followup,omitempty"`
	// Unwatched marks a Task the pet created or took over that has no
	// watch: status notifications are off, but the pet still follows it up.
	// Before hand-backs existed, unwatching was how the pet let go of a Task
	// that follows itself up; such a Task needs an explicit hand_back.
	Unwatched bool `json:"unwatched,omitempty"`
	// WatchSource says who chose the current follow: "owner" (workbench),
	// "pet" (the pet created, started, messaged or followed it) or "none".
	WatchSource           string `json:"watch_source"`
	lastPetMessageMinutes *int
	approvalUnresolved    bool
	pausedOrUnderReview   bool
	pendingState          *petPendingTaskState
	*PetTurnResultMeta
}

// PetWatchedTask is one followed Task, open or already finished. It is a
// compact reference list next to open_tasks: Owner follows the pet did not
// create keep only identity and source without view_tasks.
type PetWatchedTask struct {
	ID           string `json:"id"`
	Code         string `json:"code,omitempty"`
	Title        string `json:"title,omitempty"`
	Project      string `json:"project,omitempty"`
	Status       string `json:"status,omitempty"`
	CreatedByPet bool   `json:"created_by_pet"`
	WatchSource  string `json:"watch_source"`
	Followup     string `json:"followup,omitempty"`
	WatchedAt    string `json:"watched_at,omitempty"`
}

type PetIgnoredTask struct {
	ID        string            `json:"id"`
	Code      string            `json:"code"`
	Title     string            `json:"title"`
	Status    domain.TaskStatus `json:"status"`
	IgnoredAt time.Time         `json:"ignored_at"`
}

// PetChannelHealth is the pet's view of one channel instance plus its outbound
// queue. Instance config, credentials and message payloads are never included.
type PetChannelHealth struct {
	ID                       string `json:"id"`
	Name                     string `json:"name"`
	Status                   string `json:"status"`
	EffectiveAvailability    string `json:"effective_availability,omitempty"`
	Pending                  int    `json:"pending"`
	StuckPending             int    `json:"stuck_pending"`
	QueuedPending            int    `json:"queued_pending"`
	AttemptedPending         int    `json:"attempted_pending"`
	ExpiredLeases            int    `json:"expired_leases"`
	OldestPendingMinutes     int    `json:"oldest_pending_minutes"`
	OldestUnattemptedMinutes int    `json:"oldest_unattempted_minutes"`
	OldestQueuedMinutes      int    `json:"oldest_queued_minutes"`
	OldestAttemptedMinutes   int    `json:"oldest_attempted_minutes"`
	ExpiredLeaseMinutes      int    `json:"expired_lease_minutes"`
	DeadLetter               int    `json:"dead_letter"`
	LastErrorCode            string `json:"last_error_code,omitempty"`
	Degraded                 bool   `json:"degraded"`
	Note                     string `json:"note,omitempty"`
	thresholds               [3]bool
}

// PetInspection is the compact, server-derived snapshot the pet quotes at the
// end of an inspection reply. It never replaces the detailed worklog evidence.
type PetInspection struct {
	CheckedAt            string             `json:"checked_at"`
	Version              string             `json:"version,omitempty"`
	WebVersion           string             `json:"web_version,omitempty"`
	StartedAt            string             `json:"started_at,omitempty"`
	UptimeMinutes        int                `json:"uptime_minutes,omitempty"`
	Health               string             `json:"health"`
	TasksTotal           int                `json:"tasks_total"`
	Active               int                `json:"active"`
	WaitingUser          int                `json:"waiting_user"`
	WaitingUserTotal     int                `json:"waiting_user_total"` // Excludes the system pet Task.
	PetWaitingUser       int                `json:"pet_waiting_user"`
	Failed               int                `json:"failed"`
	Blocked              int                `json:"blocked"`
	Completed            int                `json:"completed"`
	PendingApprovals     int                `json:"pending_approvals"`
	DegradedChannels     []string           `json:"degraded_channels,omitempty"`
	DegradedChannelCount int                `json:"degraded_channel_count"`
	Channels             []PetChannelHealth `json:"channels,omitempty"`
	ChannelsTotal        int                `json:"channels_total,omitempty"`
	OpenTasks            int                `json:"open_tasks"`
	PetOpenTasks         int                `json:"pet_open_tasks"`
	AttentionTasks       int                `json:"attention_tasks"`
	Note                 string             `json:"note,omitempty"`
	pendingChannels      []petPendingChannel
}

type PetStalledTask struct {
	ID                    string `json:"id"`
	Code                  string `json:"code"`
	Title                 string `json:"title,omitempty"`
	LineID                string `json:"line_id,omitempty"`
	LineTitle             string `json:"line_title,omitempty"`
	Detail                string `json:"detail,omitempty"`
	IdleMinutes           int    `json:"idle_minutes"`
	LastPetMessageMinutes *int   `json:"last_pet_message_minutes,omitempty"`
	pendingState          petPendingTaskState
}

type PetWorkState struct {
	StuckTasks       []PetStuckTask       `json:"stuck_tasks"`
	StuckTasksNote   string               `json:"stuck_tasks_note,omitempty"`
	StalledTasks     []PetStalledTask     `json:"stalled_tasks"`
	StalledTasksNote string               `json:"stalled_tasks_note,omitempty"`
	PendingApprovals int                  `json:"pending_approvals"`
	Approvals        []domain.PetApproval `json:"approvals"`
	// Notifications are unresolved background sync problems the pet must
	// handle. They are kept separate from Work because Work treats Detail as a
	// target id; a conflict detail is prose plus file names.
	Notifications []PetNotification `json:"notifications"`
	// Corrections are decisions the Owner rejected, with the Owner's reason,
	// that the pet has not yet turned into a principle.
	Corrections     []PetCorrection `json:"corrections,omitempty"`
	CorrectionsNote string          `json:"corrections_note,omitempty"`
	Work            []PetWorkItem   `json:"work"`
	// WorkItems is how the server schedules autonomous wakes: one row per
	// item, whether its current version is handled and when it is due again.
	WorkItems []PetWorkItemView `json:"work_items,omitempty"`
	OpenTasks []PetOpenTask     `json:"open_tasks"`
	// WatchedTasks lists the current follows of Tasks that are not finished
	// (completed or cancelled), with their source; ignored Tasks are in
	// IgnoredTasks. WatchedFinishedTasks counts the follows left out because
	// their Task finished: a follow can outlive its Task, and hundreds of
	// those rows used to fill the briefing (task-1203).
	WatchedTasks         []PetWatchedTask `json:"watched_tasks"`
	WatchedFinishedTasks int              `json:"watched_finished_tasks,omitempty"`
	IgnoredTasks         []PetIgnoredTask `json:"ignored_tasks"`
	Inspection           PetInspection    `json:"inspection"`
	Core                 PetCoreDigest    `json:"core"`
	OpenLoops            string           `json:"open_loops,omitempty"`
	OpenLoopsPath        string           `json:"open_loops_path,omitempty"`
	OpenLoopsNote        string           `json:"open_loops_note,omitempty"`
	Agenda               string           `json:"agenda,omitempty"`
	AgendaPath           string           `json:"agenda_path,omitempty"`
	AgendaNote           string           `json:"agenda_note,omitempty"`
	LabPath              string           `json:"lab_path,omitempty"`
	Note                 string           `json:"note,omitempty"`
	// HistoryTruncated reports that the default 16 KB budget dropped older
	// approvals/work rows. Callers can set history_limit=50 or
	// include_turn_results=true to expand explicitly.
	HistoryTruncated bool `json:"history_truncated,omitempty"`
	// NotificationsTruncated reports that the default budget shortened some
	// notification Detail text. Every notification keeps its id/kind/at/status.
	NotificationsTruncated bool `json:"notifications_truncated,omitempty"`
	// OpenTaskDetailsTruncated reports that the default budget shortened
	// details of followed Tasks. Every row and its ID, code and status remain.
	OpenTaskDetailsTruncated bool `json:"open_task_details_truncated,omitempty"`
	// WatchedTasksTruncated reports that the default budget shortened
	// watched_tasks rows: a row for a Task still in open_tasks keeps id,
	// created_by_pet and watch_source; a row open_tasks does not list keeps
	// id, code, status, created_by_pet, watch_source and followup. It is
	// independent of OpenTaskDetailsTruncated.
	WatchedTasksTruncated bool `json:"watched_tasks_truncated,omitempty"`
	// WatchedOpenTasksOmitted reports that the default budget dropped
	// watched_tasks rows already in open_tasks; their watch_source is there.
	WatchedOpenTasksOmitted   bool `json:"watched_open_tasks_omitted,omitempty"`
	StuckTaskDetailsTruncated bool `json:"stuck_task_details_truncated,omitempty"`
}

// PetWorkStateOptions controls the size of the wake-up briefing. The zero value
// is not the default: use defaultPetWorkStateOptions (PetWorkState does) so an
// omitted history_limit means 8, not 0.
type PetWorkStateOptions struct {
	HistoryLimit       int
	IncludeTurnResults bool
	// TurnResultChars truncates last_turn_result when IncludeTurnResults is
	// true. Zero keeps the full result; a positive value is a rune limit.
	TurnResultChars int
	inspectionOnly  bool
	// observation, when set, numbers this read among the pet's work
	// observations: see Service.petObserve.
	observation *petObservation
}

func defaultPetWorkStateOptions() PetWorkStateOptions {
	return PetWorkStateOptions{HistoryLimit: petWorkStateDefaultHistoryLimit}
}

func normalizePetWorkStateOptions(opts PetWorkStateOptions) PetWorkStateOptions {
	if opts.HistoryLimit < 0 {
		opts.HistoryLimit = 0
	}
	if opts.HistoryLimit > petWorkStateMaxHistoryLimit {
		opts.HistoryLimit = petWorkStateMaxHistoryLimit
	}
	if opts.TurnResultChars < 0 {
		opts.TurnResultChars = 0
	}
	if opts.TurnResultChars > petWorkStateMaxTurnResultChars {
		opts.TurnResultChars = petWorkStateMaxTurnResultChars
	}
	if !opts.IncludeTurnResults {
		opts.TurnResultChars = 0
	}
	return opts
}

// PetWorkState is the pet's own wake-up briefing: approval results, the
// inspection snapshot, every still-open Task it created or follows, and the
// tasks/projects/workspaces it touched recently. It only reads state; the pet
// decides whether to continue, remind the owner, or record the outcome in
// worklog. The default history is bounded; use PetWorkStateWithOptions to expand.
func (s *Service) PetWorkState(ctx context.Context) (PetWorkState, error) {
	return s.PetWorkStateWithOptions(ctx, defaultPetWorkStateOptions())
}

func (s *Service) PetWorkStateWithOptions(ctx context.Context, opts PetWorkStateOptions) (PetWorkState, error) {
	opts = normalizePetWorkStateOptions(opts)
	approvals := []domain.PetApproval{}
	if opts.HistoryLimit > 0 {
		history, err := s.store.ListPetApprovals(ctx, opts.HistoryLimit)
		if err != nil {
			return PetWorkState{}, err
		}
		approvals = history
	}
	// Everything the Task items are derived from is read in one numbered
	// observation, so a status note read before or after it is ordered
	// against it by what each actually read.
	var (
		pendingApprovals []domain.PetApproval
		tasks            []domain.Task
		ids              []string
		watches          map[string]domain.PetTaskWatch
		assistant        domain.OwnerAssistant
		candidates       []petOpenTaskCandidate
		handbacks        map[string]domain.PetTaskHandback
		openTasks        []PetOpenTask
		stalledTasks     []PetStalledTask
		stuckTasks       []PetStuckTask
	)
	if err := s.petObserve(ctx, opts.observation, func() error {
		var err error
		if pendingApprovals, err = s.store.ListPendingPetApprovals(ctx, 200); err != nil {
			return err
		}
		if tasks, err = s.store.ListTasks(ctx, ""); err != nil {
			return err
		}
		if watches, err = s.petTaskWatchIndex(ctx); err != nil {
			return err
		}
		if ids, err = s.store.PetCreatedTaskIDs(ctx); err != nil {
			return err
		}
		if handbacks, err = s.store.PetTaskHandbacks(ctx); err != nil {
			return err
		}
		if assistant, err = s.petAssistant(ctx); err != nil {
			return err
		}
		candidates = petOpenTaskCandidates(ids, tasks, watches, handbacks)
		openTasks, stalledTasks, stuckTasks, err = s.petOpenTasks(ctx, candidates, opts, assistant.PetAllowViewTasks, nil)
		return err
	}); err != nil {
		return PetWorkState{}, err
	}
	pendingByTask := petPendingApprovalTaskMap(pendingApprovals)
	now := s.now().UTC()
	channels := s.petChannelSnapshotValues(ctx, now)
	inspection := s.petInspectionWithChannelSnapshot(now, tasks, pendingApprovals, candidates, pendingByTask, channels)
	if opts.inspectionOnly {
		if channels.Err != nil {
			return PetWorkState{}, channels.Err
		}
		notifications, err := s.KnowledgeSyncNotifications(ctx)
		if err != nil {
			return PetWorkState{}, err
		}
		corrections, err := s.readPetOpenCorrections(ctx)
		if err != nil {
			return PetWorkState{}, err
		}
		agenda, err := os.ReadFile(s.petAgendaPath(ctx))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return PetWorkState{}, err
		}
		loops, err := os.ReadFile(s.petCorePath(ctx, petCoreLoopsPath))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return PetWorkState{}, err
		}
		return PetWorkState{
			Inspection: inspection, OpenTasks: openTasks, StalledTasks: stalledTasks, StuckTasks: stuckTasks,
			Notifications: notifications, Corrections: corrections, Agenda: string(agenda), OpenLoops: string(loops),
		}, nil
	}
	loops := s.PetOpenLoops(ctx)
	agenda := s.PetAgenda(ctx)
	english := s.petUsesEnglish(ctx)
	core := s.petCoreDigest(ctx, english)
	labPath := s.petCorePath(ctx, petLabDir)
	workspaceID, workDir := assistant.PetWorkspaceID, ""
	for _, task := range tasks {
		if task.ID == petTaskID {
			workspaceID, workDir = task.WorkspaceID, task.TaskWorkspacePath
			break
		}
	}
	workspace, err := s.store.Workspace(ctx, workspaceID)
	if err == nil {
		if workDir == "" {
			workDir = workspace.RootPath
		}
		if paths, snapshot := petCoreSnapshotPaths(s.petWorkspaceRoot(ctx), workspace, workDir, "main"); snapshot {
			core.Paths = paths
		}
		labPath = petExecutionPath(workspace, workDir, petLabDir)
	} else if workspaceID != petWorkspaceID || !errors.Is(err, sql.ErrNoRows) {
		return PetWorkState{}, err
	}
	state := PetWorkState{
		Core:      core,
		Approvals: approvals, PendingApprovals: len(pendingApprovals),
		OpenTasks: openTasks, StalledTasks: stalledTasks, StuckTasks: stuckTasks, Inspection: inspection,
		IgnoredTasks:  make([]PetIgnoredTask, 0),
		Notifications: make([]PetNotification, 0),
		Work:          make([]PetWorkItem, 0),
		OpenLoops:     loops, OpenLoopsPath: core.Paths.Loops, OpenLoopsNote: petLoopsNote(loops),
		Agenda: agenda, AgendaPath: core.Paths.Agenda, AgendaNote: petAgendaNote(agenda),
		LabPath:   labPath,
		WorkItems: s.petWorkItemViews(ctx, assistant.PetAllowViewTasks, ids),
	}
	if len(stalledTasks) > 0 {
		state.StalledTasksNote = petStalledAdvanceRule(english, assistant)
	}
	if len(stuckTasks) > 0 {
		state.StuckTasksNote = petTaskAdvanceRules(english, assistant)
	}
	state.WatchedTasks, state.WatchedFinishedTasks = s.petWatchedTasks(ctx, tasks, watches, ids, handbacks, assistant.PetAllowViewTasks)
	for _, task := range tasks {
		if watch := watches[task.ID]; petWorkStateWatchIgnored(watch) && petTaskInFollowLists(task) {
			state.IgnoredTasks = append(state.IgnoredTasks, PetIgnoredTask{
				ID: task.ID, Code: task.Code, Title: task.Title, Status: task.Status, IgnoredAt: watch.IgnoredAt,
			})
		}
	}
	if len(state.IgnoredTasks) > 0 && !assistant.PetAllowViewTasks {
		created := make(map[string]bool, len(ids))
		for _, id := range ids {
			created[id] = true
		}
		// Keep references to the Owner's holds even when other Task details are private.
		for i := range state.IgnoredTasks {
			item := &state.IgnoredTasks[i]
			if !created[item.ID] {
				item.Title, item.Status = "", ""
			}
		}
	}
	// A notification read failure must not take down the wake-up briefing: the
	// pet can still work from approvals/tasks, and the next wake retries.
	if notifications, notificationErr := s.KnowledgeSyncNotifications(ctx); notificationErr == nil {
		state.Notifications = notifications
	}
	if corrections := s.petOpenCorrections(ctx); len(corrections) > 0 {
		state.Corrections = corrections
		state.CorrectionsNote = "owner 否决了这些决定并写了原因。逐条想清楚你误判了 owner 的什么，把判断（不是规程）写进 core/principles.md；更新 principles 后这些条目自动关闭，7 天后也会自动消失。"
	}
	if opts.HistoryLimit > 0 {
		eventWindow := opts.HistoryLimit * petWorkStateEventWindowPerItem
		if eventWindow < petWorkStateEventWindowMin {
			eventWindow = petWorkStateEventWindowMin
		}
		if eventWindow > petWorkStateEventWindowMax {
			eventWindow = petWorkStateEventWindowMax
		}
		events, err := s.store.ListPetEvents(ctx, eventWindow)
		if err != nil {
			return PetWorkState{}, err
		}
		seen := map[string]bool{}
		for _, event := range events {
			targetType, ok := petWorkKinds[event.Kind]
			if !ok {
				continue
			}
			targetID := strings.TrimSpace(event.Detail)
			if targetID == "" || (targetType == "task" && petWorkStateWatchIgnored(watches[targetID])) {
				continue
			}
			// The event table has no separate target type; the kind prefix is enough
			// to disambiguate and the ID is stable.
			key := event.Kind + ":" + targetID
			if seen[key] {
				continue
			}
			seen[key] = true
			item := PetWorkItem{
				Kind: event.Kind, TargetType: targetType, TargetID: targetID,
				CreatedAt: event.At.Format(time.RFC3339), Note: event.Status,
			}
			switch targetType {
			case "task":
				task, taskErr := s.store.Task(ctx, targetID)
				if taskErr != nil {
					item.CurrentStatus = "deleted"
				} else {
					item.Title = task.Title
					item.CurrentStatus = string(task.Status)
					if last, lastErr := s.store.LatestTurn(ctx, task.ID); lastErr == nil {
						item.LastTurnStatus = string(last.Status)
						item.LastTurnError = truncateAssistantText(last.Error, 1200)
						if opts.IncludeTurnResults && last.Result != "" {
							item.TurnID = last.ID
							item.LastTurnResult, item.PetTurnResultMeta = petTurnResultPreview(last.Result, opts.TurnResultChars)
						}
					}
				}
			case "project":
				if project, projectErr := s.store.Project(ctx, targetID); projectErr == nil {
					item.Title = project.Name
					item.CurrentStatus = "exists"
				} else {
					item.CurrentStatus = "deleted"
				}
			case "workspace":
				if workspace, workspaceErr := s.store.Workspace(ctx, targetID); workspaceErr == nil {
					item.Title = workspace.Name
					item.CurrentStatus = workspace.Health
				} else {
					item.CurrentStatus = "deleted"
				}
			}
			state.Work = append(state.Work, item)
			if len(state.Work) >= opts.HistoryLimit {
				break
			}
		}
	}
	if len(state.Work) == 0 && state.PendingApprovals == 0 && len(state.OpenTasks) == 0 {
		if opts.HistoryLimit == 0 {
			state.Note = "没有待处理审批或未闭环任务；历史列表未请求（history_limit=0）。"
		} else {
			state.Note = "没有待处理审批、未闭环任务或近期工作记录。"
		}
	}
	if !opts.IncludeTurnResults && opts.HistoryLimit <= petWorkStateDefaultHistoryLimit {
		state.fitDefaultBudget(petWorkStateDefaultBudgetBytes)
	}
	return state, nil
}

// fitDefaultBudget trims history and optional details. When mandatory fields
// alone exceed the target, the full open-task list, stalled-task rows and notification references
// still take priority.
//
// Order: watched_tasks rows that repeat an open_tasks row go first, because
// they carry nothing open_tasks does not; then older history, notification
// prose, the other follows, followed-Task prose and stalled-Task prose.
func (state *PetWorkState) fitDefaultBudget(limit int) {
	data, err := json.Marshal(state)
	if err != nil || len(data) <= limit {
		return
	}
	state.fitWatchedOpenDuplicates(limit)
	if data, err = json.Marshal(state); err != nil || len(data) <= limit {
		return
	}
	fullApprovals, fullWork := len(state.Approvals), len(state.Work)
	// The truncation marker is part of the payload. Set it before measuring so
	// its bytes cannot push an otherwise-fitting result back over the budget.
	state.HistoryTruncated = true
	data, err = json.Marshal(state)
	if err != nil {
		return
	}
	for len(data) > limit && (len(state.Approvals) > 0 || len(state.Work) > 0) {
		// Trim the longer list first so neither history disappears while the
		// other keeps several large rows. Slices are newest-first, so the tail
		// is the oldest/processed history.
		switch {
		case len(state.Approvals) > 0 && len(state.Approvals) >= len(state.Work):
			state.Approvals = state.Approvals[:len(state.Approvals)-1]
		case len(state.Work) > 0:
			state.Work = state.Work[:len(state.Work)-1]
		}
		data, err = json.Marshal(state)
		if err != nil {
			return
		}
	}
	// Notification details are prose, not history rows: shrink them instead of
	// dropping rows so an unresolved conflict still has its id, kind and status.
	// Set the marker before measuring so its bytes count against the budget.
	notificationsTrimmed := false
	if len(data) > limit && len(state.Notifications) > 0 {
		state.NotificationsTruncated = true
		data, err = json.Marshal(state)
		if err != nil {
			return
		}
		for len(data) > limit && trimNotificationDetails(state) {
			notificationsTrimmed = true
			data, err = json.Marshal(state)
			if err != nil {
				return
			}
		}
		// Turning the marker off only shrinks the payload, so the measured
		// fitting result stays valid.
		state.NotificationsTruncated = notificationsTrimmed
	}
	if len(state.Approvals) == fullApprovals && len(state.Work) == fullWork {
		state.HistoryTruncated = false
	}
	if len(data) > limit {
		state.fitUnlistedWatchedTasks(limit)
		state.fitFollowedTaskDetails(limit)
		state.fitStuckTaskDetails(limit)
	}
}

func (state *PetWorkState) openTaskIDs() map[string]bool {
	open := make(map[string]bool, len(state.OpenTasks))
	for _, task := range state.OpenTasks {
		open[task.ID] = true
	}
	return open
}

// fitWatchedOpenDuplicates shrinks, and if that is not enough drops, the
// watched_tasks rows of Tasks that open_tasks already lists with the same
// watch_source. It runs before any history is dropped: those rows repeat
// open_tasks, so a long follow list cannot push history out of the briefing.
func (state *PetWorkState) fitWatchedOpenDuplicates(limit int) {
	open := state.openTaskIDs()
	truncated := state.WatchedTasksTruncated
	// Set the marker before measuring so its bytes count against the budget;
	// clearing it afterwards only shrinks the payload.
	state.WatchedTasksTruncated = true
	changed := false
	for i := range state.WatchedTasks {
		task := &state.WatchedTasks[i]
		if !open[task.ID] {
			continue
		}
		reference := PetWatchedTask{ID: task.ID, CreatedByPet: task.CreatedByPet, WatchSource: task.WatchSource}
		changed = changed || *task != reference
		*task = reference
	}
	state.WatchedTasksTruncated = truncated || changed
	if data, err := json.Marshal(state); err != nil || len(data) <= limit {
		return
	}
	kept := state.WatchedTasks[:0]
	for _, task := range state.WatchedTasks {
		if !open[task.ID] {
			kept = append(kept, task)
		}
	}
	state.WatchedOpenTasksOmitted = len(kept) != len(state.WatchedTasks)
	state.WatchedTasks = kept
	// The shortened rows were the dropped ones; what is left is untouched.
	state.WatchedTasksTruncated = truncated
}

// fitUnlistedWatchedTasks reduces the remaining watched_tasks rows (open
// follows that open_tasks does not list) to identity, status, source and
// followup. Rows are never dropped: nothing else lists those follows.
func (state *PetWorkState) fitUnlistedWatchedTasks(limit int) {
	if data, err := json.Marshal(state); err != nil || len(data) <= limit || len(state.WatchedTasks) == 0 {
		return
	}
	truncated := state.WatchedTasksTruncated
	state.WatchedTasksTruncated = true
	changed := false
	for i := range state.WatchedTasks {
		task := &state.WatchedTasks[i]
		reference := PetWatchedTask{
			ID: task.ID, Code: task.Code, Status: task.Status, CreatedByPet: task.CreatedByPet,
			WatchSource: task.WatchSource, Followup: task.Followup,
		}
		changed = changed || *task != reference
		*task = reference
	}
	state.WatchedTasksTruncated = truncated || changed
}

// Keep each task and every open line addressable when prose alone would
// exceed the budget. The pet can fetch full authorized details before acting.
func (state *PetWorkState) fitStuckTaskDetails(limit int) {
	for _, runes := range []int{80, 24, 0} {
		if data, err := json.Marshal(state); err != nil || len(data) <= limit {
			return
		}
		for i := range state.StuckTasks {
			task := &state.StuckTasks[i]
			trim := func(text string) string {
				short := truncateAssistantText(text, runes)
				state.StuckTaskDetailsTruncated = state.StuckTaskDetailsTruncated || short != text
				return short
			}
			task.Title = trim(task.Title)
			for j := range task.Questions {
				task.Questions[j] = trim(task.Questions[j])
			}
			for j := range task.Who {
				task.Who[j] = trim(task.Who[j])
			}
			if runes == 0 {
				task.Questions, task.Who = nil, nil
			}
			for j := range task.Lines {
				line := &task.Lines[j]
				line.Title, line.Who = trim(line.Title), trim(line.Who)
				line.Step, line.Blocker, line.Plan = trim(line.Step), trim(line.Blocker), trim(line.Plan)
			}
		}
	}
}

// fitFollowedTaskDetails first shortens prose, then falls back to task
// references for very large lists. The minimum response grows with the
// number and encoded size of those references.
func (state *PetWorkState) fitFollowedTaskDetails(limit int) {
	data, err := json.Marshal(state)
	if err != nil || len(data) <= limit {
		return
	}
	for _, runes := range []int{160, 40, 0} {
		for i := range state.OpenTasks {
			task := &state.OpenTasks[i]
			if task.CreatedByPet {
				continue
			}
			goal := truncateAssistantText(task.Goal, runes)
			lastError := truncateAssistantText(task.LastTurnError, runes)
			state.OpenTaskDetailsTruncated = state.OpenTaskDetailsTruncated || goal != task.Goal || lastError != task.LastTurnError
			task.Goal, task.LastTurnError = goal, lastError
		}
		if data, err := json.Marshal(state); err != nil || len(data) <= limit {
			return
		}
	}
	for i := range state.OpenTasks {
		task := &state.OpenTasks[i]
		if task.CreatedByPet {
			continue
		}
		// Responsibility fields stay: a trimmed row must still say whether
		// the pet follows the Task up.
		reference := PetOpenTask{
			ID: task.ID, Code: task.Code, Status: task.Status, LastTurnStatus: task.LastTurnStatus,
			PendingApprovalID: task.PendingApprovalID, NeedsAttention: task.NeedsAttention,
			Followup: task.Followup, Unwatched: task.Unwatched, WatchSource: task.WatchSource,
		}
		state.OpenTaskDetailsTruncated = state.OpenTaskDetailsTruncated || *task != reference
		*task = reference
	}
}

// trimNotificationDetails halves every detail that is still longer than the
// floor and reports whether anything changed. The target never falls below the
// floor, so a 25-rune detail becomes 24 runes, not 12. ID, kind, time and
// status are left untouched.
func trimNotificationDetails(state *PetWorkState) bool {
	changed := false
	for index := range state.Notifications {
		detail := state.Notifications[index].Detail
		runes := []rune(detail)
		if len(runes) <= knowledgeSyncNotificationMinDetailRunes {
			continue
		}
		target := len(runes) / 2
		if target < knowledgeSyncNotificationMinDetailRunes {
			target = knowledgeSyncNotificationMinDetailRunes
		}
		state.Notifications[index].Detail = truncateAssistantText(detail, target)
		changed = true
	}
	return changed
}

// petWatchedTasks lists current follows of unfinished Tasks, newest follow
// first, and counts the follows it leaves out because their Task completed
// or was cancelled. Such a follow can outlive the Task (a completion the pet
// closed itself does not wake it, so nothing removes the follow); listing
// them made the briefing grow with every finished Task, past 300 rows and
// 85 KB (task-1203). The Web watch list still shows them. Details of Tasks
// the pet did not create need view_tasks.
func (s *Service) petWatchedTasks(ctx context.Context, tasks []domain.Task, watches map[string]domain.PetTaskWatch, createdIDs []string, handbacks map[string]domain.PetTaskHandback, canViewTasks bool) ([]PetWatchedTask, int) {
	created := make(map[string]bool, len(createdIDs))
	for _, id := range createdIDs {
		created[id] = true
	}
	type watchedRow struct {
		item PetWatchedTask
		at   time.Time
	}
	var rows []watchedRow
	finished := 0
	var projectNames map[string]string
	for _, task := range tasks {
		watch, ok := watches[task.ID]
		if !ok || task.ID == petTaskID || watch.Source() == domain.PetWatchSourceNone {
			continue
		}
		if !petTaskInFollowLists(task) {
			finished++
			continue
		}
		item := PetWatchedTask{
			ID: task.ID, Code: task.Code, CreatedByPet: created[task.ID], WatchSource: watch.Source(),
			WatchedAt: watch.UpdatedAt.UTC().Format(time.RFC3339),
		}
		if _, handedBack := handbacks[task.ID]; handedBack {
			item.Followup = domain.PetFollowupHandedBack
		}
		if canViewTasks || item.CreatedByPet {
			if projectNames == nil {
				projectNames = map[string]string{}
				projects, _ := s.store.ListProjects(ctx)
				for _, project := range projects {
					projectNames[project.ID] = project.Name
				}
			}
			item.Title, item.Status, item.Project = truncateAssistantText(task.Title, 80), string(task.Status), projectNames[task.ProjectID]
		}
		rows = append(rows, watchedRow{item: item, at: watch.UpdatedAt})
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if !rows[i].at.Equal(rows[j].at) {
			return rows[i].at.After(rows[j].at)
		}
		return rows[i].item.ID < rows[j].item.ID
	})
	result := make([]PetWatchedTask, 0, len(rows))
	for _, row := range rows {
		result = append(result, row.item)
	}
	return result, finished
}

func petWorkStateWatchIgnored(watch domain.PetTaskWatch) bool {
	return watch.IsIgnored()
}

type petOpenTaskCandidate struct {
	domain.Task
	createdByPet bool
	handedBack   bool
	watched      bool
	watchSource  string
}

// petOpenTaskCandidates is shared by the wake-up briefing and Web inspection.
// Who created a Task, whether the pet is notified about it and whether the pet
// follows it up are separate: a handed-back Task stays a candidate, but it is
// never stuck, stalled or in need of the pet's attention.
func petOpenTaskCandidates(ids []string, tasks []domain.Task, watches map[string]domain.PetTaskWatch, handbacks map[string]domain.PetTaskHandback) []petOpenTaskCandidate {
	created := make(map[string]bool, len(ids))
	for _, id := range ids {
		created[id] = true
	}
	seen := make(map[string]bool)
	var candidates []petOpenTaskCandidate
	for _, task := range tasks {
		watch, watched := watches[task.ID]
		createdByPet := created[task.ID]
		if !petTaskInFollowLists(task) || petWorkStateWatchIgnored(watch) || (!createdByPet && !watched) || seen[task.ID] {
			continue
		}
		_, handedBack := handbacks[task.ID]
		candidates = append(candidates, petOpenTaskCandidate{
			Task: task, createdByPet: createdByPet, handedBack: handedBack, watched: watched,
			watchSource: watch.Source(),
		})
		seen[task.ID] = true
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		if candidates[i].CreatedAt.Equal(candidates[j].CreatedAt) {
			return candidates[i].ID < candidates[j].ID
		}
		return candidates[i].CreatedAt.Before(candidates[j].CreatedAt)
	})
	return candidates
}

func (s *Service) petOpenTasks(ctx context.Context, tasks []petOpenTaskCandidate, opts PetWorkStateOptions, canViewTasks bool, snapshot *domain.Turn) ([]PetOpenTask, []PetStalledTask, []PetStuckTask, error) {
	activeReviews, err := s.petActiveReviewLabels(ctx, tasks, opts.inspectionOnly)
	if err != nil {
		return nil, nil, nil, err
	}
	// Private watched Tasks may be classified, but the response only includes
	// their identifiers and age. A missing card never qualifies as stalled.
	cardIDs, goalIDs := make([]string, 0, len(tasks)), make([]string, 0, len(tasks))
	for _, task := range tasks {
		waiting := task.Status == domain.TaskWaitingUser
		if canViewTasks || task.createdByPet || waiting {
			cardIDs = append(cardIDs, task.ID)
		}
		if waiting || (opts.inspectionOnly && task.needsAttention("")) {
			goalIDs = append(goalIDs, task.ID)
		}
	}
	cards, err := s.store.TaskStateCards(ctx, cardIDs)
	if err != nil && opts.inspectionOnly {
		return nil, nil, nil, err
	}
	var finishes map[string]store.MainTurnBrief
	if snapshot != nil && len(cardIDs) > 0 {
		// A single-task note already has the Turn used in its text. Never
		// look up a second, possibly newer, Main Turn to make its fingerprint.
		finishes = map[string]store.MainTurnBrief{snapshot.TaskID: {
			ID: snapshot.ID, TaskID: snapshot.TaskID, Status: string(snapshot.Status), Error: snapshot.Error,
			QueuedAt: snapshot.QueuedAt, StartedAt: snapshot.StartedAt, FinishedAt: snapshot.FinishedAt,
		}}
	} else {
		finishes, err = s.store.LatestMainTurnBriefsWithResults(ctx, cardIDs, opts.IncludeTurnResults)
		if err != nil {
			return nil, nil, nil, err
		}
	}
	goalChanges, err := s.store.LatestTaskGoalChangeTypes(ctx, goalIDs)
	if err != nil {
		return nil, nil, nil, err
	}
	approvalIDs := make([]string, 0, len(tasks))
	messageIDs := make([]string, 0, len(tasks))
	for _, task := range tasks {
		approvalIDs = append(approvalIDs, task.ID)
		if task.Status == domain.TaskWaitingUser || (opts.inspectionOnly && task.createdByPet) {
			messageIDs = append(messageIDs, task.ID)
		}
	}
	approvals, err := s.store.TaskPetApprovalStates(ctx, approvalIDs)
	if err != nil {
		return nil, nil, nil, err
	}
	lastMessages, err := s.store.LatestPetDelegatedMessageTimes(ctx, messageIDs)
	if err != nil {
		return nil, nil, nil, err
	}
	projectNames, workspaceNames := map[string]string{}, map[string]string{}
	if !opts.inspectionOnly {
		projects, _ := s.store.ListProjects(ctx)
		for _, project := range projects {
			projectNames[project.ID] = project.Name
		}
		workspaces, _ := s.store.ListWorkspaces(ctx, "")
		for _, workspace := range workspaces {
			workspaceNames[workspace.ID] = workspace.Name
		}
	}
	now := s.now().UTC()
	open := make([]PetOpenTask, 0, len(tasks))
	stalled := []PetStalledTask{}
	stuck := []PetStuckTask{}
	for _, task := range tasks {
		card := cards[task.ID]
		wait, turn, approval := taskStuckOn(card.Lines), finishes[task.ID], approvals[task.ID]
		var pendingState petPendingTaskState
		if opts.inspectionOnly {
			pendingState = newPetPendingTaskState(task.Task, card, turn)
		}
		if task.handedBack {
			// Its own Agent or the Owner moves it; the pet does not nudge it.
		} else if row, ok := taskStall(task.Task, card, wait, turn,
			goalChanges[task.ID], now, false, approval.Unresolved, activeReviews[task.ID] != ""); ok {
			item := PetStalledTask{ID: row.TaskID, Code: row.TaskCode, IdleMinutes: int(now.Sub(row.Since) / time.Minute)}
			if canViewTasks || task.createdByPet {
				item.Title, item.LineID, item.LineTitle, item.Detail = row.Title, row.LineID, row.LineTitle, row.Detail
			}
			if opts.inspectionOnly || canViewTasks || task.createdByPet {
				item.LastPetMessageMinutes = petMessageAgeMinutes(lastMessages[task.ID], now)
			}
			item.pendingState = pendingState
			stalled = append(stalled, item)
		} else if item, ok := petStuckTask(task, card, wait, turn, goalChanges[task.ID], approval.PendingID, lastMessages[task.ID], now, canViewTasks, activeReviews[task.ID] != ""); ok {
			if opts.inspectionOnly {
				item.pendingState = pendingState
				item.Who = wait.who
				item.PendingApprovalID = approval.PendingID
				item.LastPetMessageMinutes = petMessageAgeMinutes(lastMessages[task.ID], now)
			}
			stuck = append(stuck, item)
		}
		item := PetOpenTask{
			ID: task.ID, Code: task.Code, CreatedByPet: task.createdByPet,
			PendingApprovalID: approval.PendingID, WatchSource: task.watchSource,
		}
		if item.WatchSource == "" {
			item.WatchSource = domain.PetWatchSourceNone
		}
		item.NeedsAttention = task.needsAttention(item.PendingApprovalID)
		if task.handedBack {
			item.Followup = domain.PetFollowupHandedBack
		}
		item.Unwatched = task.createdByPet && !task.watched && !task.handedBack
		if opts.inspectionOnly {
			item.pendingState = &pendingState
			item.Status = string(task.Status)
			if canViewTasks || task.createdByPet {
				item.Title = task.Title
			}
			item.lastPetMessageMinutes = petMessageAgeMinutes(lastMessages[task.ID], now)
			item.approvalUnresolved = approval.Unresolved
			item.pausedOrUnderReview = activeReviews[task.ID] != "" || goalChanges[task.ID] == "pause" || goalChanges[task.ID] == "complete"
			open = append(open, item)
			continue
		}
		// Keep the followed Task in the list even when its details are private.
		if !canViewTasks && !task.createdByPet {
			open = append(open, item)
			continue
		}
		item.Title, item.Status = task.Title, string(task.Status)
		item.OwnerQuestions = len(petDeskQuestions(cards[task.ID].OpenQuestions))
		item.Goal = truncateAssistantText(task.CurrentGoal, 300)
		item.CreatedAt, item.UpdatedAt = task.CreatedAt.Format(time.RFC3339), task.UpdatedAt.Format(time.RFC3339)
		item.AgeMinutes = int(now.Sub(task.CreatedAt).Minutes())
		if item.AgeMinutes < 0 {
			item.AgeMinutes = 0
		}
		item.Project, item.Workspace = projectNames[task.ProjectID], workspaceNames[task.WorkspaceID]
		item.LastTurnStatus = turn.Status
		item.LastTurnError = truncateAssistantText(turn.Error, 800)
		if opts.IncludeTurnResults && turn.Result != "" {
			item.TurnID = turn.ID
			item.LastTurnResult, item.PetTurnResultMeta = petTurnResultPreview(turn.Result, opts.TurnResultChars)
		}
		if task.createdByPet && !task.handedBack {
			item.AttentionReason = petOpenTaskAttentionReason(task.Status, domain.TurnStatus(item.LastTurnStatus), activeReviews[task.ID])
			if item.AttentionReason != "" && item.PendingApprovalID != "" {
				item.AttentionReason = "已提交待审批 " + item.PendingApprovalID
			}
		}
		open = append(open, item)
	}
	if !opts.inspectionOnly {
		stuck = oldestPetStuckTasks(stuck)
	}
	return open, stalled, stuck, nil
}

func petApprovalTargetTaskID(item domain.PetApproval) string {
	var payload struct {
		TaskID string `json:"task_id"`
	}
	if err := json.Unmarshal([]byte(item.Payload), &payload); err != nil {
		return ""
	}
	return strings.TrimSpace(payload.TaskID)
}

func petPendingApprovalTaskMap(pendingApprovals []domain.PetApproval) map[string]string {
	pendingByTask := make(map[string]string, len(pendingApprovals))
	for _, approval := range pendingApprovals {
		if taskID := petApprovalTargetTaskID(approval); taskID != "" {
			if _, exists := pendingByTask[taskID]; !exists {
				pendingByTask[taskID] = approval.ID
			}
		}
	}
	return pendingByTask
}

// petActiveReviewLabels returns, for each relevant source Task, the newest
// linked Review Task that is still in flight. One store read serves every
// source, so the query count does not grow with the number of waiting Tasks;
// the newest preparing/active review is selected in memory. The link comes
// from the durable pet_code_reviews relation written by the review creation
// flow, never from titles or prompts. A review that already stopped running is
// not progress: only preparing/active reviews describe an implementation Task
// as under review.
func (s *Service) petActiveReviewLabels(ctx context.Context, tasks []petOpenTaskCandidate, inspectionOnly bool) (map[string]string, error) {
	sourceIDs := make([]string, 0, len(tasks))
	for _, task := range tasks {
		if task.Status == domain.TaskWaitingUser || (inspectionOnly && task.needsAttention("")) {
			sourceIDs = append(sourceIDs, task.ID)
		}
	}
	if len(sourceIDs) == 0 {
		return nil, nil
	}
	linked, err := s.store.PetCodeReviewLinksBySource(ctx, sourceIDs)
	if err != nil {
		return nil, err
	}
	labels := make(map[string]string, len(linked))
	for sourceTaskID, reviews := range linked {
		labels[sourceTaskID] = petDeskActiveReview(reviews)
	}
	return labels, nil
}

func petCodeReviewInFlight(status domain.TaskStatus) bool {
	return status == domain.TaskPreparing || status == domain.TaskActive
}

func (task petOpenTaskCandidate) needsAttention(pendingApprovalID string) bool {
	return task.createdByPet && !task.handedBack && pendingApprovalID == "" && petOpenTaskAttentionReason(task.Status, "", "") != ""
}

// petOpenTaskAttentionReason describes why an open Task is listed for the
// owner's attention. A waiting Task whose latest Turn succeeded is only
// waiting for the next message, so it must not claim the owner has to decide
// something. An in-flight linked Review Task is reported first: the owner is
// waiting on the review, not on a decision. lastTurnStatus may be empty when
// unknown (the attention total deliberately ignores it, keeping that count's
// meaning unchanged).
func petOpenTaskAttentionReason(status domain.TaskStatus, lastTurnStatus domain.TurnStatus, activeReview string) string {
	switch status {
	case domain.TaskWaitingUser:
		if activeReview != "" {
			return "waiting_user：评审中 " + activeReview
		}
		if lastTurnStatus == domain.TurnSucceeded {
			return "waiting_user：等待下一步指令"
		}
		return "waiting_user：等待 owner 决定或补充信息"
	case domain.TaskBlocked:
		return "blocked：需要解除阻塞条件"
	case domain.TaskFailed:
		return "failed：需要重试或决定是否继续"
	default:
		return ""
	}
}

// petOpenTaskCounts supplies the totals for both inspection snapshots without
// the per-task project, workspace and latest-turn lookups the full list needs.
func petOpenTaskCounts(tasks []petOpenTaskCandidate, pendingByTask map[string]string) (open, attention, waiting int) {
	for _, task := range tasks {
		if task.Status == domain.TaskWaitingUser {
			waiting++
		}
		if task.needsAttention(pendingByTask[task.ID]) {
			attention++
		}
	}
	return len(tasks), attention, waiting
}

// petInspectionWithChannelSnapshot builds the compact snapshot from an already
// loaded channel snapshot, so the workbench can share one channel read between
// the inspection summary and its channel cards.
func (s *Service) petInspectionWithChannelSnapshot(now time.Time, tasks []domain.Task, pendingApprovals []domain.PetApproval, candidates []petOpenTaskCandidate, pendingByTask map[string]string, channels petChannelSnapshotValues) PetInspection {
	openTasks, attentionTasks, petWaitingUser := petOpenTaskCounts(candidates, pendingByTask)
	inspection := PetInspection{
		CheckedAt: now.Format(time.RFC3339), Health: "ok",
		Version: s.buildVersion, WebVersion: s.webVersion,
		PendingApprovals: len(pendingApprovals),
		OpenTasks:        openTasks, AttentionTasks: attentionTasks,
		PetOpenTasks: openTasks, PetWaitingUser: petWaitingUser,
	}
	if !s.startedAt.IsZero() {
		inspection.StartedAt = s.startedAt.UTC().Format(time.RFC3339)
		inspection.UptimeMinutes = int(now.Sub(s.startedAt).Minutes())
		if inspection.UptimeMinutes < 0 {
			inspection.UptimeMinutes = 0
		}
	}
	for _, task := range tasks {
		if task.ID == petTaskID {
			continue
		}
		inspection.TasksTotal++
		switch task.Status {
		case domain.TaskActive:
			inspection.Active++
		case domain.TaskWaitingUser:
			inspection.WaitingUser++
		case domain.TaskFailed:
			inspection.Failed++
		case domain.TaskBlocked:
			inspection.Blocked++
		case domain.TaskCompleted:
			inspection.Completed++
		}
	}
	inspection.WaitingUserTotal = inspection.WaitingUser
	switch {
	case attentionTasks > 0:
		inspection.Note = fmt.Sprintf("有 %d 个未闭环任务需要宠物处理。遇到真实阻塞时提交一次 owner_decision 审批。", attentionTasks)
	case openTasks > 0:
		inspection.Note = fmt.Sprintf("有 %d 个未闭环任务。", openTasks)
	default:
		inspection.Note = "没有未闭环任务。"
	}
	applyPetChannelHealthSnapshot(&inspection, channels)
	inspection.DegradedChannelCount = len(inspection.DegradedChannels)
	return inspection
}

// applyPetChannelHealthValues is the row-level variant kept for tests; the
// snapshot helpers below carry the same classification one level up.
func applyPetChannelHealthValues(inspection *PetInspection, channels []domain.ChannelInstance, outbox map[string]domain.ChannelOutboxHealth, now time.Time, outboxFailed bool) {
	applyPetChannelHealthSnapshot(inspection, petChannelSnapshotFrom(channels, outbox, now, outboxFailed))
}

// applyPetChannelHealthSnapshot adds a sanitized channel/outbox snapshot to an
// inspection. A lost outbox read is surfaced as degraded instead of silently
// claiming the channels are healthy.
func applyPetChannelHealthSnapshot(inspection *PetInspection, values petChannelSnapshotValues) {
	if values.ReadFailed {
		inspection.Health = "degraded"
		inspection.DegradedChannels = append(inspection.DegradedChannels, "渠道状态读取失败")
		inspection.Note = petChannelAppendNote(inspection.Note, inspection.DegradedChannels)
		return
	}
	inspection.Channels = values.Health
	inspection.pendingChannels = values.Pending
	inspection.ChannelsTotal = values.Total
	if values.OutboxFailed {
		inspection.Health = "degraded"
		inspection.DegradedChannels = append(inspection.DegradedChannels, "出站队列状态读取失败")
	}
	if len(values.Degraded) > 0 {
		inspection.Health = "degraded"
		inspection.DegradedChannels = append(inspection.DegradedChannels, values.Degraded...)
	}
	if len(inspection.DegradedChannels) > 0 {
		inspection.Note = petChannelAppendNote(inspection.Note, inspection.DegradedChannels)
	}
}

func petChannelAppendNote(note string, degraded []string) string {
	channelNote := "渠道状态异常：" + strings.Join(degraded, "；") + "，请先核查出站队列。"
	if strings.TrimSpace(note) == "" {
		return channelNote
	}
	return note + " " + channelNote
}

// petChannelSnapshotValues is the read-only channel summary shared by the pet
// workbench and inspection. The workbench can display a degraded snapshot on
// read errors while preflight has the original error and can fail open.
type petChannelSnapshotValues struct {
	Pending      []petPendingChannel
	Health       []PetChannelHealth
	Degraded     []string
	Total        int
	Note         string
	ReadFailed   bool
	OutboxFailed bool
	Err          error
}

func (s *Service) petChannelSnapshotValues(ctx context.Context, now time.Time) petChannelSnapshotValues {
	channels, err := s.store.ChannelInstances(ctx, "")
	if err != nil {
		return petChannelSnapshotValues{ReadFailed: true, Note: "渠道状态读取失败。", Err: err}
	}
	outbox, outboxErr := s.store.ChannelOutboxHealth(ctx, now)
	if outboxErr != nil {
		outbox = map[string]domain.ChannelOutboxHealth{}
	}
	values := petChannelSnapshotFrom(channels, outbox, now, outboxErr != nil)
	values.Err = outboxErr
	return values
}

func petChannelSnapshotFrom(channels []domain.ChannelInstance, outbox map[string]domain.ChannelOutboxHealth, now time.Time, outboxFailed bool) petChannelSnapshotValues {
	health, degraded, total := buildPetChannelHealth(channels, outbox, now)
	values := petChannelSnapshotValues{
		Health:   health[:min(len(health), petChannelHealthListLimit)],
		Degraded: degraded, Total: total, OutboxFailed: outboxFailed,
	}
	for _, channel := range health {
		if !channel.Degraded {
			break // Degraded channels sort first, including those beyond the display cap.
		}
		values.Pending = append(values.Pending, petPendingChannel{
			ID: channel.ID, Status: channel.Status, EffectiveAvailability: channel.EffectiveAvailability,
			LastErrorCode: channel.LastErrorCode, Pending: channel.Pending, Stuck: channel.StuckPending,
			Queued: channel.QueuedPending, Attempted: channel.AttemptedPending, ExpiredLeases: channel.ExpiredLeases,
			DeadLetter: channel.DeadLetter, Thresholds: channel.thresholds,
		})
	}
	switch {
	case outboxFailed:
		values.Note = "出站队列状态读取失败。"
	case len(degraded) > 0:
		values.Note = "渠道状态异常：" + strings.Join(degraded, "；") + "。"
	}
	return values
}

// petChannelSnapshot keeps the previous call shape for callers that only need
// the rendered cards.
func (s *Service) petChannelSnapshot(ctx context.Context) ([]PetChannelHealth, string, int) {
	values := s.petChannelSnapshotValues(ctx, s.now().UTC())
	return values.Health, values.Note, values.Total
}

func petChannelAgeMinutes(at, now time.Time) int {
	if at.IsZero() {
		return 0
	}
	age := now.Sub(at)
	if age <= 0 {
		return 0
	}
	return int(age.Minutes())
}

// buildPetChannelHealth merges instance state with outbox counters. A channel
// is degraded when it has a dead letter, when head-of-line unattempted pending
// rows exceed the 5-minute threshold, when retrying or queued-behind rows
// exceed the wider 20-minute threshold, when a lease has expired, when the
// pending backlog crosses its cap, or when the instance itself is not ready.
// Degraded rows sort first so the render cap cannot hide them; the total count
// is returned so truncation is explicit.
func buildPetChannelHealth(channels []domain.ChannelInstance, outbox map[string]domain.ChannelOutboxHealth, now time.Time) ([]PetChannelHealth, []string, int) {
	health := make([]PetChannelHealth, 0, len(channels))
	degraded := []string{}
	for _, channel := range channels {
		if channel.Retired {
			continue
		}
		row := outbox[channel.ID]
		item := PetChannelHealth{
			ID: channel.ID, Name: channel.Name, Status: channel.Status,
			EffectiveAvailability: channel.EffectiveAvailability,
			Pending:               row.Pending,
			StuckPending:          row.StuckPending,
			QueuedPending:         row.QueuedPending,
			AttemptedPending:      row.AttemptedPending,
			ExpiredLeases:         row.ExpiredLeases,
			DeadLetter:            row.DeadLetter,
			LastErrorCode:         row.LastErrorCode,
		}
		item.OldestPendingMinutes = petChannelAgeMinutes(row.OldestPendingAt, now)
		item.OldestUnattemptedMinutes = petChannelAgeMinutes(row.OldestUnattemptedPendingAt, now)
		item.OldestQueuedMinutes = petChannelAgeMinutes(row.OldestQueuedPendingAt, now)
		item.OldestAttemptedMinutes = petChannelAgeMinutes(row.OldestAttemptedPendingAt, now)
		item.ExpiredLeaseMinutes = petChannelAgeMinutes(row.OldestExpiredLeaseAt, now)

		details := []string{}
		degradedReasons := []string{}
		if channel.Status != "ready" && channel.Status != "disabled" {
			detail := "实例状态 " + channel.Status
			details = append(details, detail)
			degradedReasons = append(degradedReasons, detail)
		}
		if row.Pending > 0 {
			detail := fmt.Sprintf("pending %d", row.Pending)
			if item.OldestPendingMinutes > 0 {
				detail += fmt.Sprintf("，最老 %d 分钟", item.OldestPendingMinutes)
			}
			details = append(details, detail)
		}
		if row.Pending >= petChannelPendingBacklog {
			degradedReasons = append(degradedReasons, fmt.Sprintf("pending 堆积 %d 条", row.Pending))
		}
		if row.StuckPending > 0 {
			detail := fmt.Sprintf("attempts=0 可领取 %d 条", row.StuckPending)
			if item.OldestUnattemptedMinutes > 0 {
				detail += fmt.Sprintf("，最老 %d 分钟", item.OldestUnattemptedMinutes)
			}
			details = append(details, detail)
			if !row.OldestUnattemptedPendingAt.IsZero() && now.Sub(row.OldestUnattemptedPendingAt) >= petChannelStuckPendingThreshold {
				item.thresholds[0] = true
				degradedReasons = append(degradedReasons, detail)
			}
		}
		if row.QueuedPending > 0 {
			detail := fmt.Sprintf("attempts=0 排队等待前序消息 %d 条", row.QueuedPending)
			if item.OldestQueuedMinutes > 0 {
				detail += fmt.Sprintf("，最老 %d 分钟", item.OldestQueuedMinutes)
			}
			details = append(details, detail)
			if !row.OldestQueuedPendingAt.IsZero() && now.Sub(row.OldestQueuedPendingAt) >= petChannelAttemptedPendingThreshold {
				item.thresholds[1] = true
				degradedReasons = append(degradedReasons, detail)
			}
		}
		if row.AttemptedPending > 0 {
			detail := fmt.Sprintf("attempts>0 重试 %d 条", row.AttemptedPending)
			if item.OldestAttemptedMinutes > 0 {
				detail += fmt.Sprintf("，最老 %d 分钟", item.OldestAttemptedMinutes)
			}
			details = append(details, detail)
			if !row.OldestAttemptedPendingAt.IsZero() && now.Sub(row.OldestAttemptedPendingAt) >= petChannelAttemptedPendingThreshold {
				item.thresholds[2] = true
				degradedReasons = append(degradedReasons, detail)
			}
		}
		if row.ExpiredLeases > 0 {
			detail := fmt.Sprintf("过期租约 %d 条", row.ExpiredLeases)
			if item.ExpiredLeaseMinutes > 0 {
				detail += fmt.Sprintf("，最久 %d 分钟", item.ExpiredLeaseMinutes)
			}
			details = append(details, detail)
			degradedReasons = append(degradedReasons, detail)
		}
		if row.DeadLetter > 0 {
			detail := fmt.Sprintf("dead_letter %d", row.DeadLetter)
			details = append(details, detail)
			degradedReasons = append(degradedReasons, detail)
		}
		if row.LastErrorCode != "" {
			details = append(details, "最近错误码 "+row.LastErrorCode)
		}
		// The note must explain every degradation reason, including the
		// threshold/backlog reasons that are not part of the raw counters.
		noteParts := make([]string, 0, len(details)+len(degradedReasons))
		seen := map[string]bool{}
		for _, parts := range [][]string{details, degradedReasons} {
			for _, part := range parts {
				if part == "" || seen[part] {
					continue
				}
				seen[part] = true
				noteParts = append(noteParts, part)
			}
		}
		item.Note = strings.Join(noteParts, "；")
		item.Degraded = len(degradedReasons) > 0
		if item.Degraded {
			label := item.Note
			if channel.Status == "ready" {
				label = "ready→degraded；" + item.Note
			}
			degraded = append(degraded, fmt.Sprintf("%s（%s）", channel.Name, label))
		}
		health = append(health, item)
	}
	total := len(health)
	sort.SliceStable(health, func(i, j int) bool {
		if health[i].Degraded != health[j].Degraded {
			return health[i].Degraded
		}
		if health[i].Name == health[j].Name {
			return health[i].ID < health[j].ID
		}
		return health[i].Name < health[j].Name
	})
	return health, degraded, total
}

// petWorkKinds lists the pet event kinds that are actions (something the pet
// did, not something it observed) and the target type each acts on. The work
// state's recent-work list and the workbench insights count from this one
// table.
var petWorkKinds = map[string]string{
	"task_created": "task", "task_started": "task", "task_message_sent": "task",
	"task_deleted": "task", "task_cancelled": "task", "project_created": "project", "project_deleted": "project",
	"workspace_created": "workspace", "workspace_deleted": "workspace",
	"knowledge_submitted": "knowledge", "knowledge_deleted": "knowledge",
	"skill_created": "skill", "skill_updated": "skill", "skill_deleted": "skill",
	"prompt_updated": "prompt", "channel_message_sent": "channel",
	"channel_enabled": "channel", "channel_disabled": "channel",
	"channel_reset_binding": "channel", "channel_archive": "channel", "channel_purge": "channel",
	"security_settings_updated": "system", "permission_changed": "permission", "idea_submitted": "idea",
	"model_deleted": "model", "provider_deleted": "model", "env_group_deleted": "model",
	"hardware_resource_deleted": "hardware",
}

func (s *Service) recordPetWork(ctx context.Context, kind, targetID, status string) {
	if strings.TrimSpace(targetID) == "" {
		return
	}
	_ = s.store.AppendPetEvent(ctx, domain.PetEvent{
		ID: domain.NewID("pet_event"), At: s.now().UTC(), Actor: "pet", Kind: kind,
		Detail: targetID, Status: status,
	})
}
