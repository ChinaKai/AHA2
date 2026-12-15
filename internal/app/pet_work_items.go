package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

const (
	petWorkRecheckMinMinutes = 10
	petWorkRecheckMaxMinutes = 7 * 24 * 60
	petWorkItemViewLimit     = 20
)

// petWorkActionKinds are the pet events that count as something a wake did.
var petWorkActionKinds = func() []string {
	kinds := []string{store.PetTaskHandedBackEvent, store.PetTaskReclaimedEvent}
	for kind := range petWorkKinds {
		kinds = append(kinds, kind)
	}
	sort.Strings(kinds)
	return kinds
}()

// reconcilePetWorkWakes settles the tracked wakes whose Turn has ended. It is
// idempotent, so the inspection and the Turn's end may both run it.
func (s *Service) reconcilePetWorkWakes(ctx context.Context, taskID string) error {
	_, err := s.store.ReconcilePetWorkWakes(ctx, taskID, s.now().UTC(), petWorkActionKinds)
	return err
}

// petObservation numbers one read of the pet's work.
type petObservation struct {
	seq int64
	at  time.Time
}

// petObserve runs read as one numbered observation. Every read of Task state
// that becomes work items (an inspection, a status note) and every reclaim
// takes its number and does its read or write under petObserveMu, so the
// numbers follow the order of the reads: a higher number saw the Task state
// no earlier than a lower one. The store compares these numbers to decide
// which observation is newer, so a slow inspection or a delayed note never
// overrides what a later read recorded. obs nil just runs read.
func (s *Service) petObserve(ctx context.Context, obs *petObservation, read func() error) error {
	if obs == nil {
		return read()
	}
	s.petObserveMu.Lock()
	defer s.petObserveMu.Unlock()
	seq, err := s.store.NextPetWorkSeq(ctx)
	if err != nil {
		return err
	}
	obs.seq, obs.at = seq, s.now().UTC()
	return read()
}

func (s *Service) petWorkStage(stage string) {
	if hook := s.petWorkInspectionHook; hook != nil {
		hook(stage)
	}
}

// petWorkDue is what one inspection found.
type petWorkDue struct {
	items   []domain.PetWakeItem
	more    int  // due past the cap
	present int  // every item seen, due or not
	covered bool // a later observation or event superseded this read
}

// petDueWork records what a successfully read inspection-only state holds,
// as observation seq, and returns the items due now. An item a later
// observation already recorded (a status note read after this inspection)
// belongs to that observation: this inspection neither changes nor lists it.
func (s *Service) petDueWork(ctx context.Context, now time.Time, seq int64, state PetWorkState) (petWorkDue, error) {
	candidates := petWorkCandidates(state, now)
	observed := make([]store.PetWorkObservation, 0, len(candidates))
	for _, candidate := range candidates {
		observed = append(observed, candidate.PetWorkObservation)
	}
	stored, err := s.store.SyncPetWorkItems(ctx, now, seq, observed, petWorkForgetAfter)
	if err != nil {
		return petWorkDue{}, err
	}
	current := candidates[:0:0]
	for _, candidate := range candidates {
		if row, ok := stored[candidate.Key]; ok && (row.SeenSeq > seq || row.ChangedSeq > seq) {
			continue
		}
		current = append(current, candidate)
	}
	items, more := petDueWorkItems(current, stored, now)
	return petWorkDue{items: items, more: more, present: len(candidates), covered: len(current) < len(candidates)}, nil
}

var petWorkErrorDigits = regexp.MustCompile(`[0-9]+`)

// petReadFailureWork records an inspection that could not read its state as
// a single item and returns it when due. Its version is the error with
// numbers masked, so the same failure is one version and a different one is
// a change. No other item is touched.
func (s *Service) petReadFailureWork(ctx context.Context, now time.Time, seq int64, readErr error) (petWorkDue, error) {
	text := readErr.Error()
	candidate := petWorkCandidate{
		PetWorkObservation: store.PetWorkObservation{
			Key: petWorkReadErrorKey, Kind: petWorkKindReadError, Label: truncateRunes(text, 80), Reasons: petWorkKindReadError,
			Fingerprint: petWorkHash(petWorkErrorDigits.ReplaceAllString(truncateRunes(text, 300), "#")),
		},
		recheck: petWorkRecheckAfter,
	}
	stored, err := s.store.ObservePetWorkItem(ctx, now, seq, candidate.PetWorkObservation)
	if err != nil {
		return petWorkDue{}, err
	}
	items, more := petDueWorkItems([]petWorkCandidate{candidate}, map[string]store.PetWorkItem{candidate.Key: stored}, now)
	return petWorkDue{items: items, more: more, present: 1}, nil
}

// petTaskRead is one numbered read of a Task: its state, its latest Main
// Turn and its item as the inspection would see it.
type petTaskRead struct {
	snapshot store.PetTaskEvent
	items    []domain.PetWakeItem
	obs      petObservation
}

// petTaskWakeItems is the Task's item as the inspection would see it now. A
// status wake carries it, so the next inspection does not wake the pet a
// second time for the change the notification already showed. The read is
// one numbered observation; the wake carries its number, so a delayed note
// never overrides a newer observation, and a newer note is never overridden
// by an inspection that read the Task before it.
func (s *Service) petTaskWakeItems(ctx context.Context, taskID string) ([]domain.PetWakeItem, petObservation, error) {
	read, err := s.petTaskWakeRead(ctx, taskID)
	return read.items, read.obs, err
}

// petTaskWakeRead reads the Task, its latest Main Turn and its item in one
// observation, so a status note's text and the version it lists come from
// the same moment.
func (s *Service) petTaskWakeRead(ctx context.Context, taskID string) (petTaskRead, error) {
	var obs petObservation
	var snapshot store.PetTaskEvent
	items := []domain.PetWakeItem{}
	err := s.petObserve(ctx, &obs, func() error {
		var err error
		snapshot, err = s.store.PetTaskSnapshot(ctx, taskID)
		if err != nil {
			return err
		}
		s.petWorkStage("status-snapshot")
		task := snapshot.Task
		ids, err := s.store.PetCreatedTaskIDs(ctx)
		if err != nil {
			return err
		}
		watches, err := s.petTaskWatchIndex(ctx)
		if err != nil {
			return err
		}
		handbacks, err := s.store.PetTaskHandbacks(ctx)
		if err != nil {
			return err
		}
		assistant, err := s.petAssistant(ctx)
		if err != nil {
			return err
		}
		candidates := petOpenTaskCandidates(ids, []domain.Task{task}, watches, handbacks)
		if len(candidates) == 0 {
			return nil
		}
		open, stalled, stuck, err := s.petOpenTasks(ctx, candidates, PetWorkStateOptions{inspectionOnly: true}, assistant.PetAllowViewTasks, &snapshot.Turn)
		if err != nil {
			return err
		}
		// A retry can start while we load the card and approvals. The note
		// then reports the original event alone, without confirming any item.
		latest, err := s.store.PetTaskSnapshot(ctx, taskID)
		if err != nil {
			return err
		}
		if !snapshot.Matches(latest) {
			return nil
		}
		state := PetWorkState{OpenTasks: open, StalledTasks: stalled, StuckTasks: stuck, Inspection: PetInspection{Health: "ok"}}
		for _, candidate := range petWorkCandidates(state, obs.at) {
			items = append(items, petWakeItem(candidate, petWorkReasonEvent, obs.at))
		}
		return nil
	})
	if err != nil {
		return petTaskRead{}, err
	}
	return petTaskRead{snapshot: snapshot, items: items, obs: obs}, nil
}

// PetWorkRecheck is the pet's structured "look again at this later".
type PetWorkRecheck struct {
	Item        string `json:"item"`
	NextCheckAt string `json:"next_check_at"`
	Note        string `json:"note"`
}

// RecheckPetWork asks for one more look at an item later. It only works for
// an item a wake of the pet's running Turn listed, at the version listed:
// knowing a key from earlier, or from the full state, is not having seen its
// current version, and an item that changed since it was listed wakes the
// pet by the usual rules. The request takes effect only if that Turn
// succeeds with nothing but server wakes as input. A failed, interrupted or
// mixed Turn drops it, so it can never confirm a version early. Any change
// before the time still wakes the pet. A Task item follows the Task's
// visibility: without view_tasks only the pet's own Tasks may be deferred.
func (s *Service) RecheckPetWork(ctx context.Context, key string, minutes int) (PetWorkRecheck, error) {
	key = strings.TrimSpace(key)
	if key == "" {
		return PetWorkRecheck{}, fmt.Errorf("item is required: use a key this wake listed")
	}
	if minutes < petWorkRecheckMinMinutes || minutes > petWorkRecheckMaxMinutes {
		return PetWorkRecheck{}, fmt.Errorf("minutes must be between %d and %d", petWorkRecheckMinMinutes, petWorkRecheckMaxMinutes)
	}
	if taskID, ok := strings.CutPrefix(key, petWorkKindTask+":"); ok {
		if _, err := s.petFollowupTask(ctx, taskID, true); err != nil {
			return PetWorkRecheck{}, err
		}
	}
	turn, err := s.store.ActiveTurnForAgent(ctx, petTaskID, "main")
	if errors.Is(err, sql.ErrNoRows) {
		return PetWorkRecheck{}, fmt.Errorf("recheck only works inside an inspection wake; note the follow-up in core/agenda.md instead")
	}
	if err != nil {
		return PetWorkRecheck{}, err
	}
	now := s.now().UTC()
	at := now.Add(time.Duration(minutes) * time.Minute)
	switch _, err := s.store.RegisterPetWorkRecheck(ctx, turn.ID, key, at, now); {
	case errors.Is(err, sql.ErrNoRows):
		return PetWorkRecheck{}, fmt.Errorf("work item %q is not present now", key)
	case errors.Is(err, store.ErrPetRecheckNotShown):
		return PetWorkRecheck{}, fmt.Errorf("work item %q was not listed in this wake; only listed items can be deferred", key)
	case errors.Is(err, store.ErrPetRecheckStale):
		return PetWorkRecheck{}, fmt.Errorf("work item %q changed after this wake listed it; the newer version wakes you by the usual rules", key)
	case errors.Is(err, store.ErrPetRecheckOutsideWake):
		return PetWorkRecheck{}, fmt.Errorf("recheck only works inside an inspection wake; note the follow-up in core/agenda.md instead")
	case err != nil:
		return PetWorkRecheck{}, err
	}
	return PetWorkRecheck{
		Item: key, NextCheckAt: at.Format(time.RFC3339),
		Note: "Takes effect if this inspection Turn succeeds without other input; then the version this wake listed counts as handled until then. A change wakes you earlier.",
	}, nil
}

// PetTaskFollowupResult reports a hand-back or reclaim.
type PetTaskFollowupResult struct {
	TaskID   string `json:"task_id"`
	Followup string `json:"followup"`
	Changed  bool   `json:"changed"`
	Note     string `json:"note,omitempty"`
}

func (s *Service) petFollowupTask(ctx context.Context, taskID string, fromPet bool) (domain.Task, error) {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return domain.Task{}, fmt.Errorf("task_id is required")
	}
	if taskID == petTaskID {
		return domain.Task{}, fmt.Errorf("the pet's own Task has no follow-up to hand back")
	}
	task, err := s.store.Task(ctx, taskID)
	if err != nil {
		return domain.Task{}, err
	}
	if !fromPet {
		return task, nil
	}
	assistant, err := s.petAssistant(ctx)
	if err != nil {
		return domain.Task{}, err
	}
	if assistant.PetAllowViewTasks {
		return task, nil
	}
	ids, err := s.store.PetCreatedTaskIDs(ctx)
	if err != nil {
		return domain.Task{}, err
	}
	for _, id := range ids {
		if id == taskID {
			return task, nil
		}
	}
	return domain.Task{}, fmt.Errorf("permission denied: view_tasks is off and the pet did not create this Task")
}

// PetHandBackTask stops the pet's follow-up of a Task. The Task, its watch,
// channels, hardware and Turns stay as they are.
func (s *Service) PetHandBackTask(ctx context.Context, taskID string) (PetTaskFollowupResult, error) {
	return s.setPetTaskHandedBack(ctx, taskID, true, "pet")
}

// PetReclaimTask makes a handed-back Task the pet's to follow up again.
func (s *Service) PetReclaimTask(ctx context.Context, taskID string) (PetTaskFollowupResult, error) {
	return s.setPetTaskHandedBack(ctx, taskID, false, "pet")
}

// SetPetTaskHandedBack is the Owner's switch for the same state.
func (s *Service) SetPetTaskHandedBack(ctx context.Context, taskID string, handedBack bool) (PetTaskFollowupResult, error) {
	return s.setPetTaskHandedBack(ctx, taskID, handedBack, "owner")
}

func (s *Service) setPetTaskHandedBack(ctx context.Context, taskID string, handedBack bool, actor string) (PetTaskFollowupResult, error) {
	task, err := s.petFollowupTask(ctx, taskID, actor == "pet")
	if err != nil {
		return PetTaskFollowupResult{}, err
	}
	now := s.now().UTC()
	result := PetTaskFollowupResult{TaskID: task.ID}
	if handedBack {
		result.Followup = domain.PetFollowupHandedBack
		result.Changed, err = s.store.HandBackPetTask(ctx, task.ID, actor, "", now)
		result.Note = "Inspections no longer nudge this Task. Watches and status notifications are unchanged."
	} else {
		result.Followup = domain.PetFollowupPet
		// The reclaim is numbered among the observations: a wake that read
		// the Task before it does not settle the one look it asks for.
		var obs petObservation
		err = s.petObserve(ctx, &obs, func() error {
			var reclaimErr error
			result.Changed, reclaimErr = s.store.ReclaimPetTask(ctx, task.ID, petWorkKindTask+":"+task.ID, actor, now, obs.seq)
			return reclaimErr
		})
		result.Note = "The next inspection looks at this Task once more, even if nothing changed."
	}
	if err != nil {
		return PetTaskFollowupResult{}, err
	}
	return result, nil
}

// PetWorkItemView is the diagnostic view of one remembered work item.
type PetWorkItemView struct {
	Key         string `json:"key"`
	Kind        string `json:"kind"`
	Label       string `json:"label,omitempty"`
	State       string `json:"state"`
	Reasons     string `json:"reasons,omitempty"`
	HandledAt   string `json:"handled_at,omitempty"`
	Disposition string `json:"disposition,omitempty"`
	NextCheckAt string `json:"next_check_at,omitempty"`
	NextCheckBy string `json:"next_check_by,omitempty"`
	Failures    int    `json:"failures,omitempty"`
	RetryAt     string `json:"retry_at,omitempty"`
}

// petWorkItemViews lists present items, unconfirmed first. A Task title is
// only shown when the pet may see it now.
func (s *Service) petWorkItemViews(ctx context.Context, canViewTasks bool, createdIDs []string) []PetWorkItemView {
	items, err := s.store.PetWorkItems(ctx)
	if err != nil {
		log.Printf("read pet work items: %v", err)
		return nil
	}
	created := make(map[string]bool, len(createdIDs))
	for _, id := range createdIDs {
		created[id] = true
	}
	views := make([]PetWorkItemView, 0, len(items))
	for _, item := range items {
		if !item.AbsentSince.IsZero() {
			continue
		}
		view := PetWorkItemView{Key: item.Key, Kind: item.Kind, Label: item.Label, Reasons: item.Reasons, State: "pending",
			Disposition: item.Disposition, NextCheckBy: item.NextCheckSource, Failures: item.Failures}
		if item.Kind == petWorkKindTask && !canViewTasks && !created[item.Subject] {
			view.Label = item.Subject
		}
		if item.Confirmed() {
			view.State = "handled"
		}
		if !item.HandledAt.IsZero() {
			view.HandledAt = item.HandledAt.Format(time.RFC3339)
		}
		if !item.NextCheckAt.IsZero() {
			view.NextCheckAt = item.NextCheckAt.Format(time.RFC3339)
		}
		if !item.RetryAt.IsZero() {
			view.RetryAt = item.RetryAt.Format(time.RFC3339)
		}
		views = append(views, view)
	}
	sort.SliceStable(views, func(i, j int) bool {
		if views[i].State != views[j].State {
			return views[i].State == "pending"
		}
		return views[i].Key < views[j].Key
	})
	return views[:min(len(views), petWorkItemViewLimit)]
}
