package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
	"golang.org/x/sync/errgroup"
)

const (
	petApprovalPending   = "pending"
	petApprovalExecuting = "executing"
	petApprovalApproved  = "approved"
	petApprovalRejected  = "rejected"
	petApprovalCancelled = "cancelled"
)

const (
	// Heavy deletes can take minutes on a multi-gigabyte database. They run in
	// the background with the service lifetime as parent so a dropped browser
	// connection cannot cancel a transaction that is already committing.
	petApprovalExecutionBudgetDefault = 15 * time.Minute
	// Finalizing and notifying get a fresh context: the execution context may
	// already be canceled by shutdown or by its own deadline when they run.
	petApprovalFinalizeTimeoutDefault = 30 * time.Second
)

// petApprovalRunsInBackground reports whether approving this kind performs a
// long delete transaction. Light approvals keep the synchronous resolve path.
func petApprovalRunsInBackground(kind string) bool {
	switch strings.TrimSpace(kind) {
	case "delete_task", "delete_project", "delete_workspace":
		return true
	}
	return false
}

type PetWorkbenchView struct {
	Core                        []PetWorkspaceDocument `json:"core"`
	Worklog                     []PetMarkdownEntry     `json:"worklog"`
	WorklogTotal                int                    `json:"worklog_total"`
	Approvals                   []domain.PetApproval   `json:"approvals"`
	DeskApprovalRecommendations map[string]string      `json:"desk_approval_recommendations,omitempty"`
	ApprovalTotal               int                    `json:"approval_total"`
	// ApprovalCounts is the untruncated kind/status breakdown of the approval
	// table. The page returns only a pending-first slice, so the browser needs
	// these totals to page and label a client-side filter accurately.
	ApprovalCounts []domain.PetApprovalCount `json:"approval_counts,omitempty"`
	Watches        []PetTaskWatchView        `json:"watches"`
	Task           *domain.Task              `json:"task,omitempty"`
	Channels       []PetChannelHealth        `json:"channels"`
	ChannelTotal   int                       `json:"channel_total,omitempty"`
	ChannelNote    string                    `json:"channel_note,omitempty"`
	Inspection     *PetInspection            `json:"inspection,omitempty"`
	// Desk groups the same state by what the Owner has to do. It is additive:
	// nil means the desk read failed and the rest of the workbench still works.
	Desk      *PetDesk  `json:"desk,omitempty"`
	UpdatedAt time.Time `json:"updated_at"`
	timing    petWorkbenchTiming
}

type PetWorkbenchOptions struct {
	ApprovalLimit int
	WorklogLimit  int
	OverviewOnly  bool
	trace         func(petWorkbenchTiming)
}

type petWorkbenchTiming struct {
	Core, Worklog, Approvals, Tasks, Watches, Channels, Inspection, Desk, PetTask, Total time.Duration
}

// PetWorkbench is the data behind the pet's workbench page. It is owner-only
// and read-only; the pet writes core/worklog files through its Task.
func (s *Service) PetWorkbench(ctx context.Context) (PetWorkbenchView, error) {
	return s.PetWorkbenchWithOptions(ctx, PetWorkbenchOptions{})
}

func (s *Service) PetWorkbenchWithOptions(ctx context.Context, options PetWorkbenchOptions) (view PetWorkbenchView, err error) {
	var timing petWorkbenchTiming
	start := time.Now()
	defer func() {
		timing.Total = time.Since(start)
		view.timing = timing
		if options.trace != nil {
			options.trace(timing)
		}
	}()
	measure := func(target *time.Duration, read func() error) error {
		begin := time.Now()
		defer func() { *target = time.Since(begin) }()
		return read()
	}
	now := s.now().UTC()
	view = PetWorkbenchView{Core: []PetWorkspaceDocument{}, Worklog: []PetMarkdownEntry{}, UpdatedAt: now}
	var tasks []domain.Task
	var watches map[string]domain.PetTaskWatch
	var channels petChannelSnapshotValues
	reads, readCtx := errgroup.WithContext(ctx)
	reads.SetLimit(2)
	reads.Go(func() error {
		return measure(&timing.Tasks, func() error {
			var err error
			tasks, err = s.store.PetWorkbenchTasks(readCtx)
			return err
		})
	})
	reads.Go(func() error {
		return measure(&timing.Watches, func() error {
			var err error
			watches, err = s.petTaskWatchIndex(readCtx)
			return err
		})
	})
	reads.Go(func() error {
		return measure(&timing.Approvals, func() error {
			var err error
			if options.OverviewOnly {
				view.Approvals, err = s.store.PetWorkbenchActiveApprovals(readCtx)
			} else {
				view.Approvals, view.ApprovalTotal, err = s.PetApprovalsWithTotal(readCtx, petWorkbenchLimit(options.ApprovalLimit, 50))
			}
			if err != nil {
				return err
			}
			view.ApprovalCounts, err = s.store.PetApprovalCounts(readCtx)
			if options.OverviewOnly {
				for _, count := range view.ApprovalCounts {
					view.ApprovalTotal += count.Count
				}
			}
			return err
		})
	})
	reads.Go(func() error {
		return measure(&timing.Channels, func() error {
			channels = s.petChannelSnapshotValues(readCtx, now)
			view.Channels, view.ChannelTotal, view.ChannelNote = channels.Health, channels.Total, channels.Note
			return nil
		})
	})
	if !options.OverviewOnly {
		reads.Go(func() error {
			return measure(&timing.Core, func() error {
				var err error
				view.Core, err = s.PetCoreDocuments(readCtx)
				return err
			})
		})
		reads.Go(func() error {
			return measure(&timing.Worklog, func() error {
				var err error
				view.Worklog, view.WorklogTotal, err = s.PetWorklogPage(readCtx, petWorkbenchLimit(options.WorklogLimit, 30))
				return err
			})
		})
	}
	if err := reads.Wait(); err != nil {
		return PetWorkbenchView{}, err
	}
	shared, sharedCtx := errgroup.WithContext(ctx)
	var pending []domain.PetApproval
	var pendingErr error
	shared.Go(func() error {
		pending, pendingErr = s.store.ListAllPendingPetApprovals(sharedCtx)
		return nil
	})
	shared.Go(func() error {
		begin := time.Now()
		var err error
		view.Watches, err = s.petTaskWatchListWithTasks(sharedCtx, tasks, watches)
		timing.Watches += time.Since(begin)
		return err
	})
	if err := shared.Wait(); err != nil {
		return PetWorkbenchView{}, err
	}
	var panels errgroup.Group
	// The desk and inspection are additive; a pending approval read failure
	// should not hide the Owner's documents or history.
	if pendingErr == nil {
		panels.Go(func() error {
			return measure(&timing.Inspection, func() error {
				if inspection, err := s.petWorkbenchInspection(ctx, tasks, watches, pending, now, channels); err == nil {
					view.Inspection = &inspection
				}
				return nil
			})
		})
		panels.Go(func() error {
			return measure(&timing.Desk, func() error {
				if desk, err := s.petDesk(ctx, petDeskInput{
					tasks: tasks, watches: watches, approvals: view.Approvals, pending: pending, skipRecent: options.OverviewOnly, channels: channels.Health, now: now,
				}); err == nil {
					view.Desk = &desk
					view.DeskApprovalRecommendations = s.petDeskApprovalRecommendations(ctx, desk, view.Approvals)
				}
				return nil
			})
		})
	}
	panels.Go(func() error {
		return measure(&timing.PetTask, func() error {
			if task, err := s.store.Task(ctx, petTaskID); err == nil {
				view.Task = &task
			}
			return nil
		})
	})
	_ = panels.Wait()
	return view, nil
}

// LogSlowResponse includes encoding and the response write in the total.
func (view PetWorkbenchView) LogSlowResponse(start time.Time, overview bool) {
	elapsed := time.Since(start)
	if elapsed < 500*time.Millisecond {
		return
	}
	t := view.timing
	log.Printf("slow pet workbench overview=%t total=%s read=%s response=%s core=%s worklog=%s approvals=%s tasks=%s watches=%s channels=%s inspection=%s desk=%s pet_task=%s",
		overview, elapsed, t.Total, elapsed-t.Total, t.Core, t.Worklog, t.Approvals, t.Tasks, t.Watches, t.Channels, t.Inspection, t.Desk, t.PetTask)
}

// petWorkbenchInspection counts the same open-task candidates as the wake-up
// briefing without enriching each Task for display.
func (s *Service) petWorkbenchInspection(ctx context.Context, tasks []domain.Task, watches map[string]domain.PetTaskWatch, pendingApprovals []domain.PetApproval, now time.Time, channels petChannelSnapshotValues) (PetInspection, error) {
	ids, err := s.store.PetCreatedTaskIDs(ctx)
	if err != nil {
		return PetInspection{}, err
	}
	handbacks, err := s.store.PetTaskHandbacks(ctx)
	if err != nil {
		return PetInspection{}, err
	}
	candidates := petOpenTaskCandidates(ids, tasks, watches, handbacks)
	inspection := s.petInspectionWithChannelSnapshot(now, tasks, pendingApprovals, candidates, petPendingApprovalTaskMap(pendingApprovals), channels)
	// The workbench already renders the full channel cards, so keep the
	// embedded snapshot compact; callers that need the rows use PetWorkState.
	inspection.Channels = nil
	return inspection, nil
}

func petWorkbenchLimit(value, fallback int) int {
	if value <= 0 {
		value = fallback
	}
	if value > 200 {
		value = 200
	}
	return value
}

func (s *Service) PetApprovals(ctx context.Context, limit int) ([]domain.PetApproval, error) {
	approvals, _, err := s.PetApprovalsWithTotal(ctx, limit)
	return approvals, err
}

func (s *Service) PetApprovalsWithTotal(ctx context.Context, limit int) ([]domain.PetApproval, int, error) {
	return s.store.ListPetApprovalsWithTotal(ctx, limit)
}

type PetApprovalInput struct {
	Kind    string `json:"kind"`
	Title   string `json:"title"`
	Summary string `json:"summary"`
	Reason  string `json:"reason"`
	Risk    string `json:"risk"`
	Payload string `json:"payload"`
}

// CreatePetApproval records a pet request for an owner decision. It does not
// execute the requested action; phase-two owner-delegate write tools will check
// for an approved record before acting.
func (s *Service) CreatePetApproval(ctx context.Context, input PetApprovalInput) (domain.PetApproval, error) {
	item, err := s.buildPetApproval(input)
	if err != nil {
		return domain.PetApproval{}, err
	}
	if err := s.store.CreatePetApproval(ctx, item); err != nil {
		return domain.PetApproval{}, err
	}
	s.afterPetApprovalCreated(ctx, item)
	return item, nil
}

// CreatePetApprovalDeduped is CreatePetApproval with an atomic store-level
// dedupe key. Concurrent submissions of the same request return the winning
// pending approval instead of creating another card; only the winner publishes
// the realtime event.
func (s *Service) CreatePetApprovalDeduped(ctx context.Context, input PetApprovalInput, dedupeKey string) (domain.PetApproval, error) {
	item, err := s.buildPetApproval(input)
	if err != nil {
		return domain.PetApproval{}, err
	}
	stored, err := s.store.CreatePetApprovalDeduped(ctx, item, dedupeKey)
	if err != nil {
		return domain.PetApproval{}, err
	}
	if stored.ID == item.ID {
		s.afterPetApprovalCreated(ctx, stored)
	}
	return stored, nil
}

func (s *Service) petDeskApprovalRecommendations(ctx context.Context, desk PetDesk, page []domain.PetApproval) map[string]string {
	inPage := make(map[string]bool, len(page))
	for _, approval := range page {
		inPage[approval.ID] = true
	}
	var missing []string
	for _, row := range desk.NeedsOwner {
		if row.ApprovalKind == "owner_decision" && !inPage[row.ApprovalID] {
			missing = append(missing, row.ApprovalID)
		}
	}
	payloads, err := s.store.PendingOwnerDecisionPayloads(ctx, missing)
	if err != nil {
		return nil // Keep the usual Review button when the lookup fails.
	}
	result := make(map[string]string)
	for id, payload := range payloads {
		if recommended, err := petOwnerDecisionRecommendation(payload); err == nil && recommended != "" {
			result[id] = recommended
		}
	}
	return result
}

type petOwnerDecisionChoices struct {
	Options []any `json:"options"`
}

func (choices petOwnerDecisionChoices) hasOption(value string) bool {
	if strings.TrimSpace(value) == "" {
		return false
	}
	for _, option := range choices.Options {
		if text, ok := option.(string); ok && text == value {
			return true
		}
	}
	return false
}

func petOwnerDecisionRecommendation(payload string) (string, error) {
	// Existing owner_decision payloads can omit these fields entirely.
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(payload), &fields); err != nil {
		return "", nil
	}
	raw := fields["recommended"]
	var recommended string
	if len(raw) > 0 && json.Unmarshal(raw, &recommended) != nil {
		return "", fmt.Errorf("recommended 必须是 options 中的字符串")
	}
	if strings.TrimSpace(recommended) == "" {
		return "", nil
	}
	var choices petOwnerDecisionChoices
	if err := json.Unmarshal([]byte(payload), &choices); err != nil || !choices.hasOption(recommended) {
		return "", fmt.Errorf("recommended 必须是 options 之一")
	}
	return recommended, nil
}

func (s *Service) buildPetApproval(input PetApprovalInput) (domain.PetApproval, error) {
	kind := strings.TrimSpace(input.Kind)
	if strings.EqualFold(kind, store.DeadLetterApprovalKind) {
		return domain.PetApproval{}, fmt.Errorf("请通过 aha_channel_dead_letters 提交固定清单")
	}
	title := strings.TrimSpace(input.Title)
	summary := strings.TrimSpace(input.Summary)
	reason := strings.TrimSpace(input.Reason)
	risk := strings.ToLower(strings.TrimSpace(input.Risk))
	if kind == "" || len([]rune(kind)) > 40 {
		return domain.PetApproval{}, fmt.Errorf("审批类型不能为空且不能超过 40 个字符")
	}
	if title == "" || len([]rune(title)) > 120 {
		return domain.PetApproval{}, fmt.Errorf("审批标题不能为空且不能超过 120 个字符")
	}
	if summary == "" || len([]rune(summary)) > 2000 {
		return domain.PetApproval{}, fmt.Errorf("审批说明不能为空且不能超过 2000 个字符")
	}
	switch risk {
	case "low", "medium", "high":
	default:
		risk = "medium"
	}
	payload := strings.TrimSpace(input.Payload)
	if payload == "" {
		payload = "{}"
	}
	if len(payload) > 30000 {
		return domain.PetApproval{}, fmt.Errorf("审批附加数据过大")
	}
	if !json.Valid([]byte(payload)) {
		return domain.PetApproval{}, fmt.Errorf("审批附加数据必须是合法 JSON")
	}
	if kind == "owner_decision" {
		if _, err := petOwnerDecisionRecommendation(payload); err != nil {
			return domain.PetApproval{}, err
		}
	}
	if risk == "high" && reason == "" {
		reason = summary
	}
	return domain.PetApproval{
		ID: domain.NewID("pet_approval"), TaskID: petTaskID, Kind: kind, Title: title,
		Summary: summary, Reason: reason, Risk: risk, Payload: payload, Status: petApprovalPending, CreatedAt: s.now().UTC(),
	}, nil
}

func (s *Service) afterPetApprovalCreated(ctx context.Context, item domain.PetApproval) {
	s.publishPetApproval(item)
	_ = s.store.AppendPetEvent(ctx, domain.PetEvent{
		ID: domain.NewID("pet_event"), At: item.CreatedAt, Actor: "pet", Kind: "approval_request",
		Detail: item.Summary, Status: petApprovalPending,
	})
}

// ResolvePetApproval records the owner's decision and, when possible, wakes the
// pet Task with the result so the next Turn can continue the work. Approving a
// heavy delete claims the approval and returns immediately with status
// "executing"; the caller serves 202 while the delete runs in the background.
func (s *Service) ResolvePetApproval(ctx context.Context, id, decision, note string) (domain.PetApproval, error) {
	return s.resolvePetApproval(ctx, "", id, decision, note, nil)
}

// ResolvePetApprovalBeforeExecution is the HTTP path for a heavy delete: the
// callback runs after the claim commits but before the background transaction
// starts, so the handler's audit insert does not queue behind the long delete.
func (s *Service) ResolvePetApprovalBeforeExecution(ctx context.Context, ownerID, id, decision, note string, beforeStart func(domain.PetApproval)) (domain.PetApproval, error) {
	return s.resolvePetApproval(ctx, ownerID, id, decision, note, beforeStart)
}

func (s *Service) resolvePetApproval(ctx context.Context, ownerID, id, decision, note string, beforeStart func(domain.PetApproval)) (domain.PetApproval, error) {
	id = strings.TrimSpace(id)
	decision = strings.ToLower(strings.TrimSpace(decision))
	var status string
	switch decision {
	case "approve", "approved":
		status = petApprovalApproved
	case "reject", "rejected":
		status = petApprovalRejected
	case "cancel", "cancelled":
		// Cancelling keeps the record for history but removes it from the
		// pending queue. It never executes the requested action.
		status = petApprovalCancelled
	default:
		return domain.PetApproval{}, fmt.Errorf("审批决定必须是 approve、reject 或 cancel")
	}
	item, err := s.store.PetApproval(ctx, id)
	if err != nil {
		if err == sql.ErrNoRows {
			return domain.PetApproval{}, fmt.Errorf("审批不存在")
		}
		return domain.PetApproval{}, err
	}
	if item.Status != petApprovalPending {
		return domain.PetApproval{}, fmt.Errorf("审批已经处理过")
	}
	if status == petApprovalRejected && strings.TrimSpace(note) == "" {
		return domain.PetApproval{}, fmt.Errorf("decision_reason 不能为空")
	}
	if item.Kind == store.DeadLetterApprovalKind {
		// Only an authenticated owner can grant the exact manifest. The pet must
		// subsequently execute it with a live writable Turn and channel permission.
		var p store.DeadLetterApproval
		if json.Unmarshal([]byte(item.Payload), &p) != nil || ownerID == "" || ownerID != p.OwnerID || item.TaskID != petTaskID {
			return domain.PetApproval{}, ErrAgentCallForbidden
		}
		if status == petApprovalApproved {
			assistant, err := s.petChannelWritable(ctx)
			if err != nil || !assistant.PetEnabled {
				return domain.PetApproval{}, ErrAgentCallForbidden
			}
			instance, err := s.store.ChannelInstance(ctx, p.InstanceID)
			if err != nil || instance.OwnerID != ownerID || instance.Retired {
				return domain.PetApproval{}, ErrAgentCallForbidden
			}
			if _, err := store.CheckDeadLetterApproval(item, ownerID, s.now().UTC()); err != nil {
				return domain.PetApproval{}, fmt.Errorf("死信审批无效或已过期，请重新盘点")
			}
		}
	} else if status == petApprovalApproved {
		if petApprovalRunsInBackground(item.Kind) {
			return s.claimPetApprovalExecution(ctx, item, strings.TrimSpace(note), beforeStart)
		}
		if err := s.executePetApproval(ctx, item); err != nil {
			return domain.PetApproval{}, fmt.Errorf("审批已批准但执行失败：%w", err)
		}
	}
	noteForStore := strings.TrimSpace(note)
	if status == petApprovalApproved && item.Kind == "owner_decision" {
		var choices petOwnerDecisionChoices
		if json.Unmarshal([]byte(item.Payload), &choices) == nil && choices.hasOption(note) {
			noteForStore = note
		}
	}
	now := s.now().UTC()
	if err := s.store.ResolvePetApproval(ctx, id, status, noteForStore, now, noteForStore); err != nil {
		if err == sql.ErrNoRows {
			return domain.PetApproval{}, fmt.Errorf("审批已经处理过")
		}
		return domain.PetApproval{}, err
	}
	item.Status = status
	item.Resolution = noteForStore
	item.DecisionReason = noteForStore
	if status == petApprovalRejected {
		// A rejection always carries the Owner's reason. Keep it in front of
		// the pet until it has turned the reason into a principle.
		s.recordPetCorrection(ctx, item, note)
	}
	item.ResolvedAt = now
	s.finishPetApprovalResolution(ctx, item)
	return item, nil
}

// claimPetApprovalExecution atomically takes ownership of a heavy approval and
// starts its background execution. Only the claim uses the request context;
// the execution itself is detached from it below.
func (s *Service) claimPetApprovalExecution(ctx context.Context, item domain.PetApproval, note string, beforeStart func(domain.PetApproval)) (domain.PetApproval, error) {
	started := time.Now()
	claimed, err := s.store.ClaimPetApprovalExecution(ctx, item.ID)
	if err != nil {
		return domain.PetApproval{}, err
	}
	claimDuration := time.Since(started)
	if !claimed {
		return domain.PetApproval{}, fmt.Errorf("审批已经处理过")
	}
	item.Status = petApprovalExecuting
	item.Resolution = ""
	item.DecisionReason = ""
	item.ResolvedAt = time.Time{}
	// Publish the claimed state before the worker starts so a fast execution
	// cannot publish "approved" first and then be overwritten by "executing".
	s.publishPetApproval(item)
	if beforeStart != nil {
		// Runs while no background transaction is open yet; handlers use it to
		// record their own writes without waiting on the long delete lock.
		beforeStart(item)
	}
	if err := s.startPetApprovalExecution(item, note, claimDuration); err != nil {
		// The claim must never outlive a service that is no longer willing to
		// run it: put the row back so the owner can retry after restart.
		_ = s.failPetApprovalExecution(item, "服务正在关闭，审批未执行，请重试")
		return domain.PetApproval{}, err
	}
	log.Printf("pet approval %s (%s): claimed in %s", item.ID, item.Kind, claimDuration)
	return item, nil
}

func (s *Service) startPetApprovalExecution(item domain.PetApproval, note string, claimDuration time.Duration) error {
	s.mu.Lock()
	if s.closing {
		s.mu.Unlock()
		return fmt.Errorf("服务正在关闭，请稍后重试")
	}
	parent := s.runContext
	// Registering under the same lock Shutdown uses keeps Add from racing a
	// Wait that already saw a zero counter.
	s.runWG.Add(1)
	s.mu.Unlock()
	if parent == nil {
		parent = context.Background()
	}
	budget := s.petApprovalExecutionTimeout
	if budget <= 0 {
		budget = petApprovalExecutionBudgetDefault
	}
	go func() {
		defer s.runWG.Done()
		// Rooted in the service lifetime, not the HTTP request, plus an
		// explicit budget: a client disconnect cannot cancel a claimed delete.
		ctx, cancel := context.WithTimeout(parent, budget)
		defer cancel()
		s.runPetApprovalExecution(ctx, item, note, claimDuration)
	}()
	return nil
}

func (s *Service) runPetApprovalExecution(ctx context.Context, item domain.PetApproval, note string, claimDuration time.Duration) {
	executionStarted := time.Now()
	var execErr error
	if hook := s.petApprovalExecutionHook; hook != nil {
		execErr = hook(ctx, item)
	} else {
		execErr = s.executePetApproval(ctx, item)
	}
	executionDuration := time.Since(executionStarted)
	// A destructive delete that committed but failed only in cleanup must not
	// go back to pending: re-approving it would hit the missing project row.
	// Approve it with the cleanup warning attached so the owner sees the
	// remaining work and startup reconciliation can finish it.
	var cleanupErr *projectDeleteCleanupError
	if execErr != nil && errors.As(execErr, &cleanupErr) {
		note = strings.TrimSpace(note)
		if note != "" {
			note += "；"
		}
		note += cleanupErr.Error()
		log.Printf("pet approval %s (%s): destructive action committed, cleanup pending: %v", item.ID, item.Kind, cleanupErr.Err)
		execErr = nil
	}
	if execErr != nil {
		failure := "执行失败：" + execErr.Error()
		commitStarted := time.Now()
		finalizeErr := s.failPetApprovalExecution(item, failure)
		commitDuration := time.Since(commitStarted)
		// The full error stays in the log; the owner sees the same text on the
		// approval card because the row went back to pending.
		log.Printf("pet approval %s (%s) execution failed: claim=%s execute=%s commit=%s error=%v finalize_error=%v",
			item.ID, item.Kind, claimDuration, executionDuration, commitDuration, execErr, finalizeErr)
		return
	}
	commitStarted := time.Now()
	now := s.now().UTC()
	finalizeCtx, cancel := context.WithTimeout(context.Background(), petApprovalFinalizeTimeoutDefault)
	err := s.store.CompletePetApprovalExecution(finalizeCtx, item.ID, note, now)
	commitDuration := time.Since(commitStarted)
	if err != nil {
		cancel()
		// The row stays executing and the next service start restores it to
		// pending, so the delete is never reported as approved without its
		// transaction having committed.
		log.Printf("pet approval %s (%s): execution succeeded but status update failed: claim=%s execute=%s commit=%s error=%v",
			item.ID, item.Kind, claimDuration, executionDuration, commitDuration, err)
		return
	}
	item.Status = petApprovalApproved
	item.Resolution = note
	item.DecisionReason = note
	item.ResolvedAt = now
	cleanupStarted := time.Now()
	s.finishPetApprovalResolution(finalizeCtx, item)
	cleanupDuration := time.Since(cleanupStarted)
	cancel()
	log.Printf("pet approval %s (%s): claim=%s execute=%s commit=%s cleanup=%s",
		item.ID, item.Kind, claimDuration, executionDuration, commitDuration, cleanupDuration)
}

// failPetApprovalExecution returns the approval to pending with the error text.
// It uses a fresh context because the execution context may already be
// canceled (shutdown or timeout) when the transaction rolled back.
func (s *Service) failPetApprovalExecution(item domain.PetApproval, failure string) error {
	ctx, cancel := context.WithTimeout(context.Background(), petApprovalFinalizeTimeoutDefault)
	defer cancel()
	if err := s.store.FailPetApprovalExecution(ctx, item.ID, failure); err != nil {
		return err
	}
	item.Status = petApprovalPending
	item.Resolution = failure
	item.DecisionReason = failure
	item.ResolvedAt = time.Time{}
	s.publishPetApproval(item)
	return nil
}

// finishPetApprovalResolution publishes the resolved approval and wakes the pet
// Task. Both the synchronous and the background path share it so the pet keeps
// receiving the same approval-result message.
func (s *Service) finishPetApprovalResolution(ctx context.Context, item domain.PetApproval) {
	s.publishPetApproval(item)
	_ = s.store.AppendPetEvent(ctx, domain.PetEvent{
		ID: domain.NewID("pet_event"), At: item.ResolvedAt, Actor: "owner", Kind: "approval_resolved",
		Detail: item.Title, Status: item.Status,
	})
	message := ""
	if s.petUsesEnglish(ctx) {
		decisionText := "approved"
		switch item.Status {
		case petApprovalRejected:
			decisionText = "rejected"
		case petApprovalCancelled:
			decisionText = "cancelled"
		}
		message = fmt.Sprintf("[Approval result] The owner %s the approval「%s」（%s）.", decisionText, item.Title, item.ID)
		if item.Resolution != "" {
			message += " Note: " + item.Resolution
		}
	} else {
		decisionText := "批准"
		switch item.Status {
		case petApprovalRejected:
			decisionText = "拒绝"
		case petApprovalCancelled:
			decisionText = "取消"
		}
		message = fmt.Sprintf("[审批结果] owner%s了审批「%s」（%s）。", decisionText, item.Title, item.ID)
		if item.Resolution != "" {
			message += " 备注：" + item.Resolution
		}
	}
	if err := s.submitPetWake(ctx, message, domain.PetWakeApprovalResult); err != nil && !errors.Is(err, errPetDisabled) {
		log.Printf("notify pet task about approval %s: %v", item.ID, err)
	}
}

// petApprovalPayload is the union of fields used by the approval kinds the
// pet can request. Keep new fields here so execution stays a single decode.
type petApprovalPayload struct {
	TaskID                 string   `json:"task_id"`
	ProjectID              string   `json:"project_id"`
	WorkspaceID            string   `json:"workspace_id"`
	KnowledgeID            string   `json:"knowledge_id"`
	SkillID                string   `json:"skill_id"`
	ModelID                string   `json:"model_id"`
	ModelIDs               []string `json:"model_ids"`
	ProviderID             string   `json:"provider_id"`
	EnvGroupID             string   `json:"env_group_id"`
	ResourceID             string   `json:"resource_id"`
	Kind                   string   `json:"kind"`
	TemplateID             string   `json:"template_id"`
	Content                string   `json:"content"`
	InstanceID             string   `json:"instance_id"`
	Enabled                bool     `json:"enabled"`
	Revision               int      `json:"revision"`
	ValidateOrigin         bool     `json:"validate_origin"`
	AccessScope            string   `json:"access_scope"`
	Permission             string   `json:"permission"`
	RequestID              string   `json:"request_id"`
	TurnID                 string   `json:"turn_id"`
	Purpose                string   `json:"purpose"`
	Message                string   `json:"message"`
	MentionIdentityLinkIDs []string `json:"mention_identity_link_ids"`
	AttachmentIDs          []string `json:"attachment_ids"`
	ConversationID         string   `json:"conversation_id"`
	RouteID                string   `json:"route_id"`
}

func (s *Service) executePetApproval(ctx context.Context, item domain.PetApproval) error {
	// MCP approvals carry their own payload shapes. Decoding them through the
	// generic union would make unrelated owner_decision payloads fail whenever
	// a same-named key has another type, so keep the paths separate.
	if isPetMCPApprovalKind(item.Kind) {
		return s.executePetMCPApproval(ctx, item)
	}
	var payload petApprovalPayload
	if strings.TrimSpace(item.Payload) != "" {
		if err := json.Unmarshal([]byte(item.Payload), &payload); err != nil {
			return fmt.Errorf("审批参数无效")
		}
	}
	switch item.Kind {
	case "delete_task":
		return s.deleteTaskNow(ctx, payload.TaskID)
	case "delete_project":
		return s.deleteProjectNow(ctx, payload.ProjectID)
	case "delete_workspace":
		return s.deleteWorkspaceNow(ctx, payload.WorkspaceID)
	case "delete_model":
		modelID := strings.TrimSpace(payload.ModelID)
		cleanup, err := s.deleteModelNow(ctx, modelID)
		if err != nil {
			return err
		}
		s.recordPetWork(ctx, "model_deleted", modelID, "approved")
		s.auditModelDeleteApproval(ctx, "model.delete", "model", modelID, item.ID, []string{modelID}, cleanup)
		return nil
	case "delete_models":
		modelIDs := normalizeModelIDs(payload.ModelIDs)
		cleanup, err := s.deleteModelsNow(ctx, modelIDs)
		if err != nil {
			return err
		}
		for _, modelID := range modelIDs {
			s.recordPetWork(ctx, "model_deleted", modelID, "approved")
		}
		s.auditModelDeleteApproval(ctx, "model.batch_delete", "model_batch", item.ID, item.ID, modelIDs, cleanup)
		return nil
	case "delete_provider":
		if err := s.deleteProviderNow(ctx, payload.ProviderID); err != nil {
			return err
		}
		s.recordPetWork(ctx, "provider_deleted", payload.ProviderID, "approved")
		return nil
	case "delete_env_group":
		if err := s.deleteEnvGroupNow(ctx, payload.EnvGroupID); err != nil {
			return err
		}
		s.recordPetWork(ctx, "env_group_deleted", payload.EnvGroupID, "approved")
		return nil
	case "delete_hardware_resource":
		if err := s.deleteHardwareResourceNow(ctx, payload.ResourceID); err != nil {
			return err
		}
		s.recordPetWork(ctx, "hardware_resource_deleted", payload.ResourceID, "approved")
		return nil
	case "delete_mail_resource":
		if err := s.deleteMailResourceNow(ctx, payload.Kind, payload.ResourceID); err != nil {
			return err
		}
		s.auditPetMailResource(ctx, "pet.mail_resource.delete", map[string]any{
			"kind": strings.ToLower(strings.TrimSpace(payload.Kind)), "resource_id": payload.ResourceID,
		})
		s.recordPetWork(ctx, "mail_resource_deleted", payload.ResourceID, "approved")
		return nil
	case "delete_knowledge":
		if err := s.store.DeleteKnowledgeAndPruneEmptyAHA1Parents(ctx, payload.KnowledgeID); err != nil {
			return err
		}
		s.recordPetWork(ctx, "knowledge_deleted", payload.KnowledgeID, "approved")
		return nil
	case "delete_skill":
		// Move the package into the vault trash. The legacy skills table is not
		// touched; a historical legacy id resolves through the read-only alias.
		// The Owner approved this exact deletion, so a global package is
		// allowed here; the approval, not the scope, is the safeguard.
		if err := s.DeleteVaultSkill(ctx, payload.SkillID, true); err != nil {
			return err
		}
		s.recordPetWork(ctx, "skill_deleted", payload.SkillID, "approved")
		return nil
	case "update_prompt_template":
		if petPromptTemplateProtected(payload.TemplateID) {
			return fmt.Errorf("该 Prompt 模板受保护，宠物不能修改")
		}
		if err := s.UpdatePromptTemplate(ctx, payload.TemplateID, payload.Content); err != nil {
			return err
		}
		s.recordPetWork(ctx, "prompt_updated", payload.TemplateID, "approved")
		return nil
	case "external_channel_send":
		if s.petChannels == nil {
			return fmt.Errorf("渠道运行时不可用")
		}
		routeID, conversationID, err := petChannelSendTarget(payload.ConversationID, payload.RouteID)
		if err != nil {
			return err
		}
		delivery, err := s.petChannels.SendPetTaskChannelMessage(ctx, PetChannelSendRequest{
			TaskID: payload.TaskID, TurnID: payload.TurnID, RequestID: payload.RequestID, Purpose: payload.Purpose,
			Message: payload.Message, ConversationID: conversationID, RouteID: routeID,
			MentionIDs: payload.MentionIdentityLinkIDs, AttachmentIDs: payload.AttachmentIDs, At: s.now().UTC(),
		})
		if err != nil {
			return err
		}
		s.recordPetWork(ctx, "channel_message_sent", payload.TaskID, delivery.ID)
		return nil
	case "channel_set_enabled":
		if s.petChannels == nil {
			return fmt.Errorf("渠道运行时不可用")
		}
		ownerID, err := s.store.PrimaryOwnerID(ctx)
		if err != nil {
			return fmt.Errorf("本机还没有 Owner 账号")
		}
		if _, err := s.petChannels.SetInstanceEnabled(ctx, ownerID, payload.InstanceID, payload.Enabled, payload.Revision); err != nil {
			return err
		}
		status := "disabled"
		if payload.Enabled {
			status = "enabled"
		}
		s.recordPetWork(ctx, "channel_"+status, payload.InstanceID, status)
		return nil
	case "channel_reset_binding", "channel_archive", "channel_purge":
		if s.petChannels == nil {
			return fmt.Errorf("渠道运行时不可用")
		}
		ownerID, err := s.store.PrimaryOwnerID(ctx)
		if err != nil {
			return fmt.Errorf("本机还没有 Owner 账号")
		}
		var operationErr error
		switch item.Kind {
		case "channel_reset_binding":
			_, operationErr = s.petChannels.ResetBinding(ctx, ownerID, payload.InstanceID, payload.Revision)
		case "channel_archive":
			_, operationErr = s.petChannels.ArchiveInstance(ctx, ownerID, payload.InstanceID, payload.Revision)
		case "channel_purge":
			_, operationErr = s.petChannels.PurgeInstance(ctx, ownerID, payload.InstanceID, payload.Revision)
		}
		if operationErr != nil {
			return operationErr
		}
		s.recordPetWork(ctx, item.Kind, payload.InstanceID, "approved")
		return nil
	case "security_settings_update":
		if s.petSecurity == nil {
			return fmt.Errorf("安全设置应用器不可用")
		}
		if _, err := s.petSecurity.ApplyPetSecuritySettings(ctx, payload.ValidateOrigin, payload.AccessScope); err != nil {
			return err
		}
		s.recordPetWork(ctx, "security_settings_updated", "security", payload.AccessScope)
		return nil
	case "permission_change":
		return s.applyPetPermissionChange(ctx, payload.Permission, payload.Enabled)
	default:
		return nil
	}
}

func (s *Service) publishPetApproval(item domain.PetApproval) {
	s.hub.Publish("", domain.Event{
		ID: domain.NewID("pet_event"), AggregateType: "pet", AggregateID: "pet_approval",
		Type: "pet_approval", OccurredAt: s.now().UTC(),
		Data: map[string]any{"approval": item},
	})
}

type PetTaskBrief struct {
	ID        string `json:"id"`
	Code      string `json:"code,omitempty"`
	Title     string `json:"title"`
	Status    string `json:"status"`
	Project   string `json:"project,omitempty"`
	Workspace string `json:"workspace,omitempty"`
	Goal      string `json:"goal,omitempty"`
	UpdatedAt string `json:"updated_at,omitempty"`
}

type PetAHAOverview struct {
	Projects         int            `json:"projects"`
	Workspaces       int            `json:"workspaces"`
	Tasks            int            `json:"tasks"`
	Active           int            `json:"active"`
	WaitingUser      int            `json:"waiting_user"`
	Failed           int            `json:"failed"`
	Blocked          int            `json:"blocked"`
	DegradedChannels []string       `json:"degraded_channels,omitempty"`
	Attention        []PetTaskBrief `json:"attention,omitempty"`
	Note             string         `json:"note,omitempty"`
}

// PetAHAOverview is the pet's read-only view of AHA2. Aggregate counts are
// always available; task titles and goals require the owner's view switch.
func (s *Service) PetAHAOverview(ctx context.Context) (PetAHAOverview, error) {
	assistant, err := s.store.EnsureOwnerAssistant(ctx, s.now().UTC())
	if err != nil {
		return PetAHAOverview{}, err
	}
	projects, _ := s.store.ListProjects(ctx)
	workspaces, _ := s.store.ListWorkspaces(ctx, "")
	tasks, err := s.store.ListTasks(ctx, "")
	if err != nil {
		return PetAHAOverview{}, err
	}
	watches, err := s.petTaskWatchIndex(ctx)
	if err != nil {
		return PetAHAOverview{}, err
	}
	overview := PetAHAOverview{Projects: len(projects), Workspaces: len(workspaces), Tasks: len(tasks)}
	projectNames := make(map[string]string, len(projects))
	for _, project := range projects {
		projectNames[project.ID] = project.Name
	}
	workspaceNames := make(map[string]string, len(workspaces))
	for _, workspace := range workspaces {
		workspaceNames[workspace.ID] = workspace.Name
	}
	attention := make([]domain.Task, 0)
	for _, task := range tasks {
		switch task.Status {
		case domain.TaskActive:
			overview.Active++
		case domain.TaskWaitingUser:
			overview.WaitingUser++
		case domain.TaskFailed:
			overview.Failed++
		case domain.TaskBlocked:
			overview.Blocked++
		}
		if task.ID == petTaskID || watches[task.ID].IsIgnored() {
			continue
		}
		switch task.Status {
		case domain.TaskFailed, domain.TaskWaitingUser, domain.TaskBlocked, domain.TaskActive:
			attention = append(attention, task)
		}
	}
	channels, _ := s.store.ChannelInstances(ctx, "")
	for _, channel := range channels {
		if channel.Retired || (channel.Status != "degraded" && channel.Status != "error") {
			continue
		}
		overview.DegradedChannels = append(overview.DegradedChannels, channel.Name+"（"+channel.Status+"）")
	}
	if !assistant.PetAllowViewTasks {
		overview.Note = "owner 未开启查看其他任务信息权限；这里只返回汇总数量。"
		return overview, nil
	}
	sort.SliceStable(attention, func(i, j int) bool { return attention[i].UpdatedAt.After(attention[j].UpdatedAt) })
	if len(attention) > 20 {
		attention = attention[:20]
	}
	for _, task := range attention {
		goal := strings.TrimSpace(task.CurrentGoal)
		if goal == "" {
			goal = task.Title
		}
		overview.Attention = append(overview.Attention, PetTaskBrief{
			ID: task.ID, Code: task.Code, Title: task.Title, Status: string(task.Status),
			Project: projectNames[task.ProjectID], Workspace: workspaceNames[task.WorkspaceID],
			Goal: truncateAssistantText(goal, 240), UpdatedAt: task.UpdatedAt.Format(time.RFC3339),
		})
	}
	return overview, nil
}

type PetRemoteHardwareBrief struct {
	ID                 string                       `json:"id"`
	Description        string                       `json:"description,omitempty"`
	Mode               string                       `json:"mode"`
	Serial             domain.HardwareSerialConfig  `json:"serial"`
	Network            domain.HardwareNetworkConfig `json:"network"`
	Username           string                       `json:"username,omitempty"`
	PasswordConfigured bool                         `json:"password_configured"`
}

type PetTaskDetail struct {
	domain.TaskReviewDecision
	ID            string                   `json:"id"`
	Code          string                   `json:"code,omitempty"`
	Title         string                   `json:"title"`
	Status        string                   `json:"status"`
	Project       string                   `json:"project,omitempty"`
	Workspace     string                   `json:"workspace,omitempty"`
	CurrentGoal   string                   `json:"current_goal,omitempty"`
	OriginalGoal  string                   `json:"original_request,omitempty"`
	UpdatedAt     string                   `json:"updated_at,omitempty"`
	LastTurn      string                   `json:"last_turn_status,omitempty"`
	LastError     string                   `json:"last_error,omitempty"`
	LastResult    *string                  `json:"last_result,omitempty"`
	TurnID        string                   `json:"turn_id,omitempty"`
	RecentTurns   int                      `json:"recent_turns"`
	ReadOnly      bool                     `json:"read_only,omitempty"`
	OwnerDeviceID string                   `json:"owner_device_id,omitempty"`
	Hardware      []PetRemoteHardwareBrief `json:"hardware,omitempty"`

	RecentChannelDeliveries []store.TaskChannelDeliveryBrief `json:"recent_channel_deliveries,omitempty"`

	// StateCard is the Task's own status note, including the decisions it says
	// are waiting on the Owner. Nil when the Task never wrote one.
	StateCard *PetTaskStateCard `json:"state_card,omitempty"`
	// Agents is every local Agent (main first) with its resolved runtime.
	// Remote mirrors carry no Agent rows and omit it.
	Agents []PetTaskAgentSummary `json:"agents,omitempty"`
	*PetTurnResultMeta
}

// PetTaskAgentSummary is the allow-listed runtime view of one Task Agent.
// It is built field by field from the resolved TaskAgent so that nothing
// secret can ride along: no env group values, provider keys, tokens,
// passwords, account e-mail/labels or filesystem paths. Account fields are
// the opaque IDs the pet already passes to aha_task_config.
type PetTaskAgentSummary struct {
	AgentID                 string `json:"agent_id"`
	Role                    string `json:"role"`
	Title                   string `json:"title,omitempty"`
	Status                  string `json:"status"`
	InheritMain             bool   `json:"inherit_main"`
	RuntimeConfigSnapshotID string `json:"runtime_config_snapshot_id,omitempty"`
	Backend                 string `json:"backend,omitempty"`
	ModelSource             string `json:"model_source,omitempty"`
	ModelID                 string `json:"model_id,omitempty"`
	ModelName               string `json:"model_name,omitempty"`
	WireModel               string `json:"wire_model,omitempty"`
	ReasoningEffort         string `json:"reasoning_effort,omitempty"`
	AccountMode             string `json:"account_mode,omitempty"`
	CodexAccountID          string `json:"codex_account_id,omitempty"`
	ClaudeAccountID         string `json:"claude_account_id,omitempty"`
	AgyAccountID            string `json:"agy_account_id,omitempty"`
	Filesystem              string `json:"filesystem,omitempty"`
	Approval                string `json:"approval,omitempty"`
	ProxyEnabled            bool   `json:"proxy_enabled"`
	FastMode                bool   `json:"fast_mode"`
	RuntimeConfigValid      bool   `json:"runtime_config_valid"`
	RuntimeConfigError      string `json:"runtime_config_error,omitempty"`
}

func petTaskAgentSummaries(agents []domain.TaskAgent) []PetTaskAgentSummary {
	if len(agents) == 0 {
		return nil
	}
	result := make([]PetTaskAgentSummary, 0, len(agents))
	for _, agent := range agents {
		result = append(result, PetTaskAgentSummary{
			AgentID: agent.AgentID, Role: agent.Role, Title: agent.Title, Status: agent.Status,
			InheritMain: agent.InheritMain, RuntimeConfigSnapshotID: agent.RuntimeConfigSnapshotID,
			Backend: agent.Backend, ModelSource: agent.ModelSource, ModelID: agent.ModelID,
			ModelName: agent.ModelName, WireModel: agent.WireModel, ReasoningEffort: agent.ReasoningEffort,
			AccountMode: agent.AccountMode, CodexAccountID: agent.CodexAccountID,
			ClaudeAccountID: agent.ClaudeAccountID, AgyAccountID: agent.AgyAccountID,
			Filesystem: agent.Filesystem, Approval: agent.Approval,
			ProxyEnabled: agent.ProxyEnabled, FastMode: agent.FastMode,
			RuntimeConfigValid: agent.RuntimeConfigValid,
			RuntimeConfigError: truncateAssistantText(agent.RuntimeConfigError, 200),
		})
	}
	return result
}

// PetTaskDetail exposes one task to the pet only when the owner enabled the
// view-tasks permission. The result is bounded: no prompts, secrets, or full
// transcripts.
func (s *Service) PetTaskDetail(ctx context.Context, taskID string) (PetTaskDetail, error) {
	return s.petTaskDetail(ctx, taskID, "", nil)
}

func (s *Service) petTaskDetail(ctx context.Context, taskID, turnID string, page *petTurnResultPage) (PetTaskDetail, error) {
	assistant, err := s.store.EnsureOwnerAssistant(ctx, s.now().UTC())
	if err != nil {
		return PetTaskDetail{}, err
	}
	if !assistant.PetAllowViewTasks {
		return PetTaskDetail{}, fmt.Errorf("owner 未开启查看其他任务信息权限")
	}
	task, err := s.resolveTaskRef(ctx, taskID)
	var remote store.RemoteTaskMirror
	if err != nil {
		coded, ok := AsCodedError(err)
		if !ok || coded.Code != ErrCodeTaskNotFound {
			return PetTaskDetail{}, err
		}
		id, resolveErr := s.resolveRemotePetTaskRef(ctx, taskID)
		if resolveErr != nil {
			return PetTaskDetail{}, resolveErr
		}
		remote, err = s.store.RemoteTaskDetailMirror(ctx, id)
		if errors.Is(err, sql.ErrNoRows) {
			return PetTaskDetail{}, errors.New(coded.Message)
		}
		if err != nil {
			return PetTaskDetail{}, err
		}
		task = remote.Task
	}
	detail := PetTaskDetail{
		TaskReviewDecision: task.TaskReviewDecision,
		ID:                 task.ID, Code: task.Code, Title: task.Title, Status: string(task.Status),
		CurrentGoal:  truncateAssistantText(task.CurrentGoal, 1200),
		OriginalGoal: truncateAssistantText(task.OriginalRequest, 1200),
		UpdatedAt:    task.UpdatedAt.Format(time.RFC3339),
		ReadOnly:     task.ReadOnly, OwnerDeviceID: task.OwnerDeviceID,
	}
	for _, group := range remote.Hardware {
		detail.Hardware = append(detail.Hardware, PetRemoteHardwareBrief{
			ID: group.ID, Description: group.Description, Mode: group.Mode,
			Serial: group.Serial, Network: group.Network, Username: group.Username,
			PasswordConfigured: group.PasswordConfigured,
		})
	}
	if project, projectErr := s.store.Project(ctx, task.ProjectID); projectErr == nil {
		detail.Project = project.Name
	}
	if workspace, workspaceErr := s.store.Workspace(ctx, task.WorkspaceID); workspaceErr == nil {
		detail.Workspace = workspace.Name
	}
	if remote.Task.ID == "" {
		if card, cardErr := s.store.HandoffCard(ctx, task); cardErr == nil {
			detail.StateCard = petTaskStateCard(card)
		}
	}
	detail.RecentChannelDeliveries, err = s.store.RecentTaskChannelDeliveries(ctx, task.ID)
	if err != nil {
		return PetTaskDetail{}, err
	}
	if remote.Task.ID == "" {
		agents, agentsErr := s.TaskAgents(ctx, task.ID)
		if agentsErr != nil {
			return PetTaskDetail{}, agentsErr
		}
		detail.Agents = petTaskAgentSummaries(agents)
	}
	var turn domain.Turn
	if turnID = strings.TrimSpace(turnID); turnID != "" {
		turn, err = s.petResultTurn(ctx, task.ID, turnID)
		if err != nil {
			return PetTaskDetail{}, err
		}
		detail.RecentTurns, err = s.store.TaskTurnCount(ctx, task.ID)
		if err != nil {
			return PetTaskDetail{}, err
		}
	} else {
		// Only the Turn count and the latest Turn are shown.
		count, turnsErr := s.store.TaskTurnCount(ctx, task.ID)
		var latest domain.Turn
		if turnsErr == nil && count > 0 {
			latest, turnsErr = s.store.LatestTurn(ctx, task.ID)
		}
		if turnsErr != nil && page != nil {
			return PetTaskDetail{}, turnsErr
		}
		if turnsErr == nil && count > 0 {
			detail.RecentTurns = count
			turn = latest
		}
	}
	if turn.ID != "" {
		detail.TurnID = turn.ID
		detail.LastTurn = string(turn.Status)
		detail.LastError = truncateAssistantText(turn.Error, 1200)
		detail.LastResult, detail.PetTurnResultMeta = page.read(turn.Result, petTaskDetailResultLimit)
	}
	return detail, nil
}

func (s *Service) PetPendingApprovalCount(ctx context.Context) (int, error) {
	return s.store.CountPendingPetApprovals(ctx)
}

// petChannelSendTarget returns the binding an approved send may use. Current
// approvals name it. One that names none (created before bindings were
// recorded) cannot be matched to a binding by time or by the number of bound
// groups, so it is refused and has to be requested again.
func petChannelSendTarget(conversationID, routeID string) (string, string, error) {
	if strings.TrimSpace(routeID) == "" {
		return "", "", fmt.Errorf("这条发送审批没有记录目标群的绑定，无法确认它对应哪次绑定；请重新申请发送")
	}
	return routeID, conversationID, nil
}
