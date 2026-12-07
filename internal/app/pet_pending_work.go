package app

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

func petTaskWakeCooledDown(minutes *int) bool {
	return minutes == nil || *minutes >= petTaskMessageCooldownMinutes
}

func (task PetStuckTask) wakesPet() bool {
	return task.PendingApprovalID == "" && petTaskWakeCooledDown(task.LastPetMessageMinutes)
}

func (task PetStalledTask) wakesPet() bool {
	return petTaskWakeCooledDown(task.LastPetMessageMinutes)
}

func (task PetOpenTask) wakesPet() bool {
	if !task.CreatedByPet || task.PendingApprovalID != "" || task.approvalUnresolved ||
		task.pausedOrUnderReview || !petTaskWakeCooledDown(task.lastPetMessageMinutes) {
		return false
	}
	switch domain.TaskStatus(task.Status) {
	case domain.TaskFailed, domain.TaskBlocked, domain.TaskWaitingUser:
		return true
	default:
		return false
	}
}

func petPendingLedgerWork(state PetWorkState) (loops, next []string) {
	for _, entry := range parsePetLedger(activePetLoops(state.OpenLoops)) {
		switch entry.Status {
		case "self", "open", "next":
			loops = append(loops, entry.Body)
		}
	}
	for _, entry := range parsePetLedgerRows(state.Agenda, true) {
		if !entry.Archived && entry.Status == "next" {
			// Keep the existing fingerprint text for eligible agenda rows.
			next = append(next, strings.TrimLeft(entry.Body, "[ "))
		}
	}
	return loops, next
}

func petHasPendingLedgerWork(state PetWorkState) bool {
	loops, next := petPendingLedgerWork(state)
	return len(loops) > 0 || len(next) > 0
}

// A failed read is work: the pet should investigate rather than record a
// healthy check or spend the Turn on free time.
func petHasPendingWork(state PetWorkState, err error) bool {
	if err != nil || state.Inspection.Health != "ok" || state.Inspection.DegradedChannelCount > 0 ||
		len(state.Corrections) > 0 || len(state.Notifications) > 0 {
		return true
	}
	for _, task := range state.StuckTasks {
		if task.wakesPet() {
			return true
		}
	}
	for _, task := range state.StalledTasks {
		if task.wakesPet() {
			return true
		}
	}
	for _, task := range state.OpenTasks {
		if task.wakesPet() {
			return true
		}
	}
	return petHasPendingLedgerWork(state)
}

// These fields are only used by preflight. The full state card is available
// here even if the pet-facing briefing hides or clips its contents.
type petPendingTaskState struct {
	Status, UpdatedAt, Goal   string
	TurnID, TurnStatus, Since string
	CardStatus                string
	NextSteps, Questions      []string
	Lines                     []PetStuckTaskLine
}

func newPetPendingTaskState(task domain.Task, card store.TaskStateCard, turn store.MainTurnBrief) petPendingTaskState {
	pending := petPendingTaskState{
		Status: string(task.Status), UpdatedAt: task.UpdatedAt.UTC().Format(time.RFC3339Nano), Goal: task.CurrentGoal,
		TurnID: turn.ID, TurnStatus: turn.Status, Since: turn.FinishedAt.UTC().Format(time.RFC3339Nano),
		CardStatus: card.Status, NextSteps: card.NextSteps, Questions: card.OpenQuestions,
	}
	for _, line := range card.Lines {
		if line.State == domain.TaskLineClosed {
			continue
		}
		pending.Lines = append(pending.Lines, PetStuckTaskLine{
			ID: line.ID, Title: line.Title, Owner: line.Owner, Who: line.Who,
			State: line.State, Step: line.Step, Blocker: line.Blocker, Plan: line.Plan,
		})
	}
	return pending
}

type petPendingChannel struct {
	ID, Status, EffectiveAvailability, LastErrorCode             string
	Pending, Stuck, Queued, Attempted, ExpiredLeases, DeadLetter int
	Thresholds                                                   [3]bool
}

type petPendingStuckTask struct {
	State   petPendingTaskState
	StuckOn string
	Who     []string
}

// Maps key the unordered collections by stable identity. Ledger and card text
// retain their content and order. Threshold crossings change which work is
// eligible, but clocks, elapsed times and display notes never enter the hash.
func petPendingWorkFingerprint(state PetWorkState) string {
	pending := struct {
		Health               string
		DegradedChannelCount int
		Channels             map[string]petPendingChannel
		Corrections          map[string]string
		Notifications        map[string]string
		Stuck                map[string]petPendingStuckTask
		Stalled              map[string]petPendingTaskState
		Open                 map[string]*petPendingTaskState
		Next                 []string
		Loops                []string `json:",omitempty"`
	}{
		Health: state.Inspection.Health, DegradedChannelCount: state.Inspection.DegradedChannelCount,
		Channels: map[string]petPendingChannel{}, Corrections: map[string]string{}, Notifications: map[string]string{},
		Stuck: map[string]petPendingStuckTask{}, Stalled: map[string]petPendingTaskState{}, Open: map[string]*petPendingTaskState{},
	}
	for _, channel := range state.Inspection.pendingChannels {
		pending.Channels[channel.ID] = channel
	}
	for _, correction := range state.Corrections {
		pending.Corrections[correction.eventID] = correction.status
	}
	for _, notification := range state.Notifications {
		pending.Notifications[notification.ID] = notification.Status
	}
	for _, task := range state.StuckTasks {
		if task.wakesPet() {
			pending.Stuck[task.ID] = petPendingStuckTask{State: task.pendingState, StuckOn: task.StuckOn, Who: task.Who}
		}
	}
	for _, task := range state.StalledTasks {
		if task.wakesPet() {
			pending.Stalled[task.ID] = task.pendingState
		}
	}
	for _, task := range state.OpenTasks {
		if task.wakesPet() {
			pending.Open[task.ID] = task.pendingState
		}
	}
	pending.Loops, pending.Next = petPendingLedgerWork(state)
	encoded, _ := json.Marshal(pending) // The projection contains only scalar fields, slices and maps.
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}
