package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

const petWatchReasonIgnored = domain.PetWatchIgnoredReason

// PetTaskWatchView is the Owner-facing row for the Pet Workbench follows tab.
// Unwatched rows are ordinary non-terminal Tasks the Owner can start following.
type PetTaskWatchView struct {
	TaskID    string               `json:"task_id"`
	Code      string               `json:"code"`
	Title     string               `json:"title"`
	Status    domain.TaskStatus    `json:"status"`
	Watched   bool                 `json:"watched"`
	State     domain.PetWatchState `json:"state"`
	Reason    string               `json:"reason"`
	Ignored   bool                 `json:"ignored"`
	IgnoredAt time.Time            `json:"ignored_at,omitempty"`
	// HandedBack means the pet no longer follows the Task up; the watch and
	// its status notifications are separate and unchanged.
	HandedBack bool      `json:"handed_back,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}

func petStatusNotifies(status domain.TaskStatus) bool {
	switch status {
	case domain.TaskCompleted, domain.TaskFailed, domain.TaskBlocked, domain.TaskWaitingUser, domain.TaskCancelled:
		return true
	default:
		return false
	}
}

// StartPetTaskNotifications wires the store status listener. It is called by
// the server process, not by every test fixture, so tests opt in explicitly.
func (s *Service) StartPetTaskNotifications() {
	if s == nil || s.store == nil {
		return
	}
	s.store.SetTaskStatusListener(s.handlePetTaskStatusChange)
}

func (s *Service) StopPetTaskNotifications() {
	if s == nil || s.store == nil {
		return
	}
	s.store.SetTaskStatusListener(nil)
}

func (s *Service) handlePetTaskStatusChange(ctx context.Context, change store.TaskStatusChange) {
	if s == nil || change.TaskID == "" || change.TaskID == petTaskID || !petStatusNotifies(change.To) {
		return
	}
	// Keep the follow and its deduplication state for a later independent Turn.
	if change.Source == store.TaskStatusSourcePetControl {
		return
	}
	// The change is committed before the listener runs. An observation
	// numbered after this one read the changed Task, so only such an
	// observation can already have shown the pet this change; an earlier
	// confirmation of the same version (before a reopen, say) does not.
	changeSeq, seqErr := s.store.NextPetWorkSeq(ctx)
	watch, err := s.store.PetTaskWatch(ctx, change.TaskID)
	if err != nil || watch.IsIgnored() {
		return
	}
	task, err := s.store.Task(ctx, change.TaskID)
	if err != nil {
		return
	}
	turn, _ := s.store.LatestTurnForAgent(ctx, task.ID, "main")
	// Reopening after a silent pet completion can return to the same status
	// and Turn that were last reported. The completed state makes this new.
	if change.From != domain.TaskCompleted && watch.LastNotifiedStatus == string(change.To) && watch.LastNotifiedTurnID == turn.ID {
		return
	}
	if err := s.store.MarkPetTaskWatchNotified(ctx, task.ID, string(change.To), turn.ID, s.now().UTC()); err != nil {
		return
	}
	// The change starts a new occurrence of the Task's item, even when it
	// returns to a version the pet confirmed before, and whether or not the
	// note below can list the item or is delivered at all: the pet has to
	// be shown it again, by this note or by an inspection.
	if seqErr == nil {
		if err := s.store.StartPetWorkOccurrence(ctx, petWorkKindTask+":"+task.ID, changeSeq, s.now().UTC()); err != nil {
			log.Printf("start watched task occurrence: %v", err)
		}
	}
	// The text and the Task's item come from one read, so the wake can only
	// be covered by, and only confirms, the version this notification
	// describes, even if delivery waits.
	s.petWorkStage("status-note")
	note := s.petTaskStatusNote(ctx, task, turn, change.To)
	if len(note.wake.Items) > 0 {
		note.wake.EventSeq = changeSeq
		if seqErr != nil {
			// Without the change's number, only the note's own read and
			// later ones count as having shown it.
			note.wake.EventSeq = note.wake.ObservedSeq - 1
		}
	}
	assistant, err := s.petAssistant(ctx)
	if err != nil || !assistant.PetEnabled {
		return
	}
	// A completed or cancelled Task no longer needs a follow. Remove the watch
	// only after the final notification has been delivered.
	removeWatch := change.To == domain.TaskCompleted || change.To == domain.TaskCancelled
	now := s.now().UTC()
	if petQuietNow(assistant, now) && (change.To == domain.TaskCompleted || change.To == domain.TaskCancelled) {
		delay := petQuietRemaining(assistant, now)
		if delay > 0 {
			time.AfterFunc(delay, func() { s.deliverPetTaskStatusMessage(task.ID, note, removeWatch) })
			return
		}
	}
	go s.deliverPetTaskStatusMessage(task.ID, note, removeWatch)
}

// petStatusWake is a status notification with the Task item it shows.
type petStatusWake struct {
	message string
	wake    domain.PetWake
}

// petTaskStatusNote writes the notification for a change to status `to`,
// which the listener saw with the Task as task and its latest Main Turn as
// turn. The text and the item it lists come from one read of the Task.
//
// When that read no longer shows the change (the Task was reopened, or ran
// again, before the note could read it), the item already holds a later
// state the text does not describe: a version shown or confirmed for that
// later state says nothing about whether the pet saw this change, and this
// note must not confirm it either. The note then reports the change as the
// listener saw it, with its original Turn, and lists no item: it is always
// queued and confirms nothing. The later state has its own note and the
// inspection.
func (s *Service) petTaskStatusNote(ctx context.Context, task domain.Task, turn domain.Turn, to domain.TaskStatus) petStatusWake {
	read, err := s.petTaskWakeRead(ctx, task.ID)
	if err != nil {
		log.Printf("read watched task work item: %v", err)
		return petStatusWake{message: s.petTaskStatusMessage(ctx, task, to, turn), wake: domain.PetWake{Kind: domain.PetWakeTaskStatus}}
	}
	if read.task.Status != to || read.turn.ID != turn.ID {
		return petStatusWake{message: s.petTaskStatusMessage(ctx, task, to, turn),
			wake: domain.PetWake{Kind: domain.PetWakeTaskStatus, Tracked: true}}
	}
	return s.petTaskStatusWakeFrom(ctx, read, s.petTaskStatusMessage(ctx, read.task, to, read.turn))
}

// petTaskStatusWake reads the Task's item once and lists it in the message,
// so the text and the version the wake confirms come from the same read. A
// later change is a newer version that the inspection still wakes for.
func (s *Service) petTaskStatusWake(ctx context.Context, taskID, message string) petStatusWake {
	read, err := s.petTaskWakeRead(ctx, taskID)
	if err != nil {
		log.Printf("read watched task work item: %v", err)
		return petStatusWake{message: message, wake: domain.PetWake{Kind: domain.PetWakeTaskStatus}}
	}
	return s.petTaskStatusWakeFrom(ctx, read, message)
}

func (s *Service) petTaskStatusWakeFrom(ctx context.Context, read petTaskRead, message string) petStatusWake {
	note := petStatusWake{message: message, wake: domain.PetWake{Kind: domain.PetWakeTaskStatus}}
	items, obs := read.items, read.obs
	english := s.petUsesEnglish(ctx)
	note.wake.Tracked, note.wake.Items = true, items
	note.wake.ObservedAt, note.wake.ObservedSeq = obs.at, obs.seq
	note.message += petWorkDeltaMessage(english, items, 0, nil)
	// The notification text stays; only the item list follows what the
	// enqueue still lets through.
	note.wake.Render = func(kept []domain.PetWakeItem) (string, string) {
		return message + petWorkDeltaMessage(english, kept, 0, nil), ""
	}
	return note
}

func (s *Service) deliverPetTaskStatusMessage(taskID string, note petStatusWake, removeWatch bool) {
	if s == nil || strings.TrimSpace(note.message) == "" {
		return
	}
	s.petWorkStage("status-deliver")
	s.mu.Lock()
	closing := s.closing
	s.mu.Unlock()
	if closing {
		return
	}
	ctx := context.Background()
	// An Owner ignore and a status wake serialize through enqueue and terminal
	// cleanup, including when delivery was deferred during quiet hours.
	s.petTaskMu.Lock()
	defer s.petTaskMu.Unlock()
	if watch, err := s.store.PetTaskWatch(ctx, taskID); err != nil || watch.IsIgnored() {
		return
	}
	// A note whose item another wake already shows, or that is settled at
	// this version, is not queued; it still counts as delivered.
	if _, err := s.submitPetWakeLocked(ctx, note.message, false, note.wake); err != nil && !errors.Is(err, store.ErrPetWakeCovered) {
		if !errors.Is(err, errPetDisabled) {
			log.Printf("notify pet task about watched task status: %v", err)
		}
		return
	}
	if removeWatch {
		if _, err := s.store.RemovePetTaskFollow(ctx, taskID); err != nil {
			log.Printf("remove completed pet task watch: %v", err)
		}
	}
}

func (s *Service) petTaskStatusMessage(ctx context.Context, task domain.Task, status domain.TaskStatus, turn domain.Turn) string {
	english := s.petUsesEnglish(ctx)
	var b strings.Builder
	if english {
		fmt.Fprintf(&b, "[Task update] The followed Task %s「%s」changed status to %s.", task.Code, task.Title, status)
	} else {
		fmt.Fprintf(&b, "[任务动态] 你关注的 Task %s「%s」状态变为 %s。", task.Code, task.Title, status)
	}
	fmt.Fprintf(&b, "\ntask_id=%s", task.ID)
	if turn.ID != "" {
		fmt.Fprintf(&b, " turn_id=%s", turn.ID)
		result, meta := petTurnResultPreview(turn.Result, petTaskWakeResultLimit)
		if meta != nil {
			fmt.Fprintf(&b, " truncated=%t total_chars=%d offset=%d", meta.Truncated, meta.TotalChars, meta.Offset)
			if meta.NextOffset != nil {
				fmt.Fprintf(&b, " next_offset=%d", *meta.NextOffset)
			}
		}
		turnLabel, errorLabel, resultLabel := "最后 Turn：", "错误：", "结果："
		if english {
			turnLabel, errorLabel, resultLabel = "Latest Turn: ", "Error: ", "Result: "
		}
		fmt.Fprintf(&b, "\n%s%s", turnLabel, turn.Status)
		if errText := truncateAssistantText(turn.Error, 1200); errText != "" {
			fmt.Fprintf(&b, "\n%s%s", errorLabel, errText)
		}
		if result != "" {
			fmt.Fprintf(&b, "\n%s%s", resultLabel, result)
		}
	}
	if english {
		b.WriteString("\nUse aha_task_detail/aha_task_turns with task_id, turn_id and offset=next_offset to continue a truncated result. Offsets and total_chars count Unicode code points.")
	} else {
		b.WriteString("\n可用 aha_task_detail / aha_task_turns 查看细节。结果截断时，传 task_id、turn_id 和 offset=next_offset 续读。偏移和 total_chars 按 Unicode 码点计算。")
	}
	return b.String()
}

func petQuietRemaining(assistant domain.OwnerAssistant, now time.Time) time.Duration {
	if !assistant.PetQuietEnabled || assistant.PetQuietStart == assistant.PetQuietEnd {
		return 0
	}
	start, end := assistant.PetQuietStart, assistant.PetQuietEnd
	hour := now.Hour()
	inQuiet := false
	if start < end {
		inQuiet = hour >= start && hour < end
	} else {
		inQuiet = hour >= start || hour < end
	}
	if !inQuiet {
		return 0
	}
	next := time.Date(now.Year(), now.Month(), now.Day(), end, 0, 0, 0, now.Location())
	if !next.After(now) {
		next = next.Add(24 * time.Hour)
	}
	return next.Sub(now)
}

func (s *Service) PetWatchTask(ctx context.Context, taskID string) (domain.PetTaskWatch, error) {
	task, err := s.petViewableTask(ctx, taskID)
	if err != nil {
		return domain.PetTaskWatch{}, err
	}
	if task.ID == petTaskID {
		return domain.PetTaskWatch{}, fmt.Errorf("不能关注宠物自己的 Task")
	}
	if watch, watchErr := s.store.PetTaskWatch(ctx, task.ID); watchErr == nil && watch.IsIgnored() {
		return domain.PetTaskWatch{}, fmt.Errorf("该任务已被 owner 忽略，不能重新关注")
	}
	now := s.now().UTC()
	if err := s.store.UpsertPetTaskWatch(ctx, task.ID, "manual", now); err != nil {
		return domain.PetTaskWatch{}, err
	}
	watch, err := s.store.PetTaskWatch(ctx, task.ID)
	if err != nil {
		return domain.PetTaskWatch{}, err
	}
	// An ignore may have landed between the pre-check and the upsert. The
	// conditional upsert preserves it, so report the same error as before.
	if watch.IsIgnored() {
		return domain.PetTaskWatch{}, fmt.Errorf("该任务已被 owner 忽略，不能重新关注")
	}
	return watch, nil
}

func (s *Service) PetUnwatchTask(ctx context.Context, taskID string) error {
	task, err := s.petViewableTask(ctx, taskID)
	if err != nil {
		return err
	}
	s.petTaskMu.Lock()
	defer s.petTaskMu.Unlock()
	watch, err := s.store.PetTaskWatch(ctx, task.ID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if watch.IsIgnored() {
		return fmt.Errorf("该任务已被 owner 忽略，请由 owner 在宠物工作台取消关注")
	}
	_, err = s.store.RemovePetTaskFollow(ctx, task.ID)
	return err
}

// PetTaskWatchList returns the Owner workbench follows: ordinary open Tasks and
// existing watches, excluding completed and cancelled Tasks.
func (s *Service) PetTaskWatchList(ctx context.Context) ([]PetTaskWatchView, error) {
	tasks, err := s.store.ListTasks(ctx, "")
	if err != nil {
		return nil, err
	}
	watches, err := s.petTaskWatchIndex(ctx)
	if err != nil {
		return nil, err
	}
	return s.petTaskWatchListWithTasks(ctx, tasks, watches)
}

func (s *Service) petTaskWatchIndex(ctx context.Context) (map[string]domain.PetTaskWatch, error) {
	watches, err := s.store.PetTaskWatches(ctx)
	if err != nil {
		return nil, err
	}
	byTask := make(map[string]domain.PetTaskWatch, len(watches))
	for _, watch := range watches {
		byTask[watch.TaskID] = watch
	}
	return byTask, nil
}

func petTaskInFollowLists(task domain.Task) bool {
	return task.ID != petTaskID && task.Status != domain.TaskCompleted && task.Status != domain.TaskCancelled
}

// petTaskWatchListWithTasks shares task and watch reads with the inspection.
func (s *Service) petTaskWatchListWithTasks(ctx context.Context, tasks []domain.Task, watchByTask map[string]domain.PetTaskWatch) ([]PetTaskWatchView, error) {
	projects, err := s.store.ListProjects(ctx)
	if err != nil {
		return nil, err
	}
	handbacks, err := s.store.PetTaskHandbacks(ctx)
	if err != nil {
		return nil, err
	}
	ordinaryProjects := make(map[string]bool, len(projects))
	for _, project := range projects {
		if !domain.IsSystemManagedProject(project) {
			ordinaryProjects[project.ID] = true
		}
	}
	views := make([]PetTaskWatchView, 0, len(tasks))
	for _, task := range tasks {
		if !petTaskInFollowLists(task) {
			continue
		}
		watch, hasWatch := watchByTask[task.ID]
		state, reason := watch.State(), watch.Reason
		if state == domain.PetWatchIgnored {
			reason = petWatchReasonIgnored
		}
		_, handedBack := handbacks[task.ID]
		// A handed-back Task stays visible, even failed and without a
		// watch, so the Owner can see and undo the hand-back.
		if !hasWatch && !handedBack && (task.Status.Terminal() || !ordinaryProjects[task.ProjectID]) {
			continue
		}
		updatedAt := task.UpdatedAt
		if hasWatch && watch.UpdatedAt.After(updatedAt) {
			updatedAt = watch.UpdatedAt
		}
		views = append(views, PetTaskWatchView{
			TaskID: task.ID, Code: task.Code, Title: task.Title, Status: task.Status,
			Watched: state == domain.PetWatchFollowed, State: state, Reason: reason, Ignored: state == domain.PetWatchIgnored,
			IgnoredAt: watch.IgnoredAt, HandedBack: handedBack, CreatedAt: task.CreatedAt, UpdatedAt: updatedAt,
		})
	}
	sort.SliceStable(views, func(i, j int) bool {
		if views[i].Ignored != views[j].Ignored {
			return !views[i].Ignored
		}
		return views[i].UpdatedAt.After(views[j].UpdatedAt)
	})
	return views, nil
}

// ownerWatchableTask enforces the Owner's existing scope for creating follows
// and ignores. Removing a choice is also allowed for archived Tasks.
func (s *Service) ownerWatchableTask(ctx context.Context, taskID, action string) error {
	task, err := s.store.Task(ctx, taskID)
	if err != nil {
		return fmt.Errorf("Task 不存在")
	}
	if task.ID == petTaskID {
		return fmt.Errorf("不能%s宠物自己的 Task", action)
	}
	project, err := s.store.Project(ctx, task.ProjectID)
	if err != nil {
		return fmt.Errorf("Task 所属项目不存在")
	}
	if domain.IsSystemManagedProject(project) {
		return fmt.Errorf("系统托管任务不能%s", action)
	}
	if task.Status.Terminal() {
		return fmt.Errorf("只能%s未结束的任务", action)
	}
	return nil
}

// FollowPetTask is the explicit Owner action, including from an ignore.
func (s *Service) FollowPetTask(ctx context.Context, taskID string) (domain.PetTaskWatch, error) {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return domain.PetTaskWatch{}, fmt.Errorf("task_id 不能为空")
	}
	s.petTaskMu.Lock()
	defer s.petTaskMu.Unlock()
	watch, err := s.store.PetTaskWatch(ctx, taskID)
	now := s.now().UTC()
	switch {
	case errors.Is(err, sql.ErrNoRows):
		// Only a Task with no choice yet is checked against the Owner's scope.
		// A row that already exists stays movable between the three states,
		// so a followed or ignored Task that has since failed keeps both of
		// its buttons working.
		if err := s.ownerWatchableTask(ctx, taskID, "关注"); err != nil {
			return domain.PetTaskWatch{}, err
		}
		if err := s.store.UpsertPetTaskWatch(ctx, taskID, "manual", now); err != nil {
			return domain.PetTaskWatch{}, err
		}
	case err != nil:
		return domain.PetTaskWatch{}, err
	case watch.IsIgnored():
		changed, err := s.store.FollowIgnoredPetTaskWatch(ctx, taskID, watch.UpdatedAt, now)
		if err != nil {
			return domain.PetTaskWatch{}, err
		}
		if !changed {
			return domain.PetTaskWatch{}, fmt.Errorf("任务的关注状态已变化，请重试")
		}
	default:
		return watch, nil
	}
	watch, err = s.store.PetTaskWatch(ctx, taskID)
	if err == nil && watch.IsIgnored() {
		return domain.PetTaskWatch{}, fmt.Errorf("任务的关注状态已变化，请重试")
	}
	return watch, err
}

// RemovePetTaskWatch clears a follow, leaving any newer ignore intact.
func (s *Service) RemovePetTaskWatch(ctx context.Context, taskID string) error {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return fmt.Errorf("task_id 不能为空")
	}
	s.petTaskMu.Lock()
	defer s.petTaskMu.Unlock()
	removed, err := s.store.RemovePetTaskFollow(ctx, taskID)
	if err != nil {
		return err
	}
	if !removed {
		return fmt.Errorf("该任务未被关注")
	}
	return nil
}

// SetPetTaskWatchIgnored applies an ignore or cancels an existing ignore.
func (s *Service) SetPetTaskWatchIgnored(ctx context.Context, taskID string, ignored bool) (domain.PetTaskWatch, error) {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return domain.PetTaskWatch{}, fmt.Errorf("task_id 不能为空")
	}
	s.petTaskMu.Lock()
	defer s.petTaskMu.Unlock()
	if ignored {
		// As with a follow, only a Task with no choice yet is checked against
		// the Owner's scope; an existing follow can always be turned into an
		// ignore, whatever the Task's status has become.
		if _, err := s.store.PetTaskWatch(ctx, taskID); errors.Is(err, sql.ErrNoRows) {
			if err := s.ownerWatchableTask(ctx, taskID, "忽略"); err != nil {
				return domain.PetTaskWatch{}, err
			}
		} else if err != nil {
			return domain.PetTaskWatch{}, err
		}
		if err := s.store.IgnorePetTaskWatch(ctx, taskID, petWatchReasonIgnored, s.now().UTC()); err != nil {
			return domain.PetTaskWatch{}, err
		}
		return s.store.PetTaskWatch(ctx, taskID)
	}
	removed, err := s.store.CancelPetTaskWatchIgnore(ctx, taskID)
	if err != nil {
		return domain.PetTaskWatch{}, err
	}
	if !removed {
		return domain.PetTaskWatch{}, fmt.Errorf("该任务未被忽略")
	}
	return domain.PetTaskWatch{TaskID: taskID}, nil
}

func (s *Service) watchPetTask(ctx context.Context, taskID, reason string) {
	if s == nil || s.store == nil || strings.TrimSpace(taskID) == "" || taskID == petTaskID {
		return
	}
	if watch, err := s.store.PetTaskWatch(ctx, taskID); err == nil && watch.IsIgnored() {
		return
	}
	_ = s.store.UpsertPetTaskWatch(ctx, taskID, reason, s.now().UTC())
}
