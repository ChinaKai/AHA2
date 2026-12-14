package app

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

// The autonomous inspection schedules work item by item. Each item has a
// stable key and a fingerprint of the fields that make it a different
// situation; clocks, elapsed times and display prose never enter it.
const (
	petWorkKindTask         = "task"
	petWorkKindChannel      = "channel"
	petWorkKindHealth       = "health"
	petWorkKindNotification = "notification"
	petWorkKindCorrection   = "correction"
	petWorkKindLoop         = "loop"
	petWorkKindAgenda       = "agenda"

	// Work the pet itself has to push is looked at again after this long
	// even when nothing changed. Waiting on others only wakes on a change.
	petWorkRecheckAfter = 2 * time.Hour
	// A gone item is remembered this long, so a flapping threshold is not
	// new every time; after that, a return counts as new.
	petWorkForgetAfter = 30 * time.Minute
	// A wake lists at most this many items; the rest stay due for the next.
	petWorkWakeItemLimit = 40

	petWorkHoldApproval = "approval"
	petWorkHoldCooldown = "message_cooldown"

	petWorkReasonNew     = "new"
	petWorkReasonChanged = "changed"
	petWorkReasonDue     = "due"
	petWorkReasonRetry   = "retry"
)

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

// petWorkCandidate is one item the inspection sees now, with when it may wake.
type petWorkCandidate struct {
	store.PetWorkObservation
	recheck   time.Duration
	hold      string
	notBefore time.Time
}

func petWorkHash(value any) string {
	encoded, _ := json.Marshal(value) // Only scalar fields, slices and maps.
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

func petWorkShortHash(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:8])
}

type petTaskWork struct {
	open    *PetOpenTask
	stuck   *PetStuckTask
	stalled *PetStalledTask
}

// petTaskWorkClass merges the open, stuck and stalled views of one Task into
// one cause. Crossing from "open" into "stuck" is the same wait and does not
// wake again; becoming stalled or failing means the pet has to push.
func petTaskWorkClass(work petTaskWork) (class string, reasons []string) {
	status := ""
	if work.open != nil {
		status = work.open.Status
	}
	petOpen := work.open != nil && work.open.CreatedByPet && !work.open.pausedOrUnderReview
	if work.stalled != nil {
		reasons = append(reasons, "stalled")
	}
	if work.stuck != nil {
		reasons = append(reasons, "stuck:"+work.stuck.StuckOn)
	}
	switch domain.TaskStatus(status) {
	case domain.TaskFailed, domain.TaskBlocked:
		if petOpen {
			reasons = append(reasons, status)
			class = "advance"
		}
	case domain.TaskWaitingUser:
		if petOpen && work.stuck == nil && work.stalled == nil {
			reasons = append(reasons, "open")
		}
	}
	switch {
	case work.stalled != nil:
		class = "advance"
	case class == "" && len(reasons) > 0:
		class = "waiting"
	}
	return class, reasons
}

func petTaskWorkLabel(work petTaskWork) (id, label string) {
	code, title := "", ""
	switch {
	case work.open != nil:
		id, code, title = work.open.ID, work.open.Code, work.open.Title
	case work.stuck != nil:
		id, code = work.stuck.ID, work.stuck.Code
	case work.stalled != nil:
		id, code = work.stalled.ID, work.stalled.Code
	}
	if title == "" && work.stuck != nil {
		title = work.stuck.Title
	}
	if title == "" && work.stalled != nil {
		title = work.stalled.Title
	}
	if code == "" {
		code = id
	}
	if title == "" {
		return id, code
	}
	return id, code + "「" + truncateRunes(title, 60) + "」"
}

func petTaskWorkCandidate(work petTaskWork, now time.Time) (petWorkCandidate, bool) {
	class, reasons := petTaskWorkClass(work)
	if class == "" {
		return petWorkCandidate{}, false
	}
	var state *petPendingTaskState
	switch {
	case work.open != nil && work.open.pendingState != nil:
		state = work.open.pendingState
	case work.stuck != nil:
		state = &work.stuck.pendingState
	case work.stalled != nil:
		state = &work.stalled.pendingState
	}
	type line struct{ ID, Title, Owner, Who, State, Blocker string }
	projection := struct {
		Class, Status, Goal, TurnID, TurnStatus string
		NextSteps, Questions                    []string
		Lines                                   []line
	}{Class: class}
	if state != nil {
		projection.Status, projection.Goal = state.Status, state.Goal
		projection.TurnID, projection.TurnStatus = state.TurnID, state.TurnStatus
		projection.NextSteps, projection.Questions = state.NextSteps, state.Questions
		for _, item := range state.Lines {
			projection.Lines = append(projection.Lines, line{
				ID: item.ID, Title: item.Title, Owner: item.Owner, Who: item.Who, State: item.State, Blocker: item.Blocker,
			})
		}
	}
	id, label := petTaskWorkLabel(work)
	candidate := petWorkCandidate{PetWorkObservation: store.PetWorkObservation{
		Key: petWorkKindTask + ":" + id, Kind: petWorkKindTask, Subject: id, Label: label,
		Reasons: class + " " + strings.Join(reasons, ","), Fingerprint: petWorkHash(projection),
	}}
	if class == "advance" {
		candidate.recheck = petWorkRecheckAfter
	}
	// The result of a filed approval arrives as its own wake.
	pendingApproval := work.stuck != nil && work.stuck.PendingApprovalID != ""
	if work.open != nil {
		pendingApproval = pendingApproval || work.open.PendingApprovalID != "" || work.open.approvalUnresolved
	}
	if pendingApproval {
		candidate.hold = petWorkHoldApproval
	}
	// The 60-minute message cooldown still applies to nudges.
	var lastMessage *int
	switch {
	case work.open != nil && work.open.lastPetMessageMinutes != nil:
		lastMessage = work.open.lastPetMessageMinutes
	case work.stuck != nil && work.stuck.LastPetMessageMinutes != nil:
		lastMessage = work.stuck.LastPetMessageMinutes
	case work.stalled != nil && work.stalled.LastPetMessageMinutes != nil:
		lastMessage = work.stalled.LastPetMessageMinutes
	}
	if lastMessage != nil && *lastMessage < petTaskMessageCooldownMinutes {
		candidate.notBefore = now.Add(time.Duration(petTaskMessageCooldownMinutes-*lastMessage) * time.Minute)
	}
	return candidate, true
}

var petLedgerDateColumn = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}\b`)

// petLedgerIdentity is the item column of a ledger row. The status, the next
// step and notes may be edited without the row becoming another item.
func petLedgerIdentity(entry petLedgerEntry) string {
	for _, column := range entry.Columns {
		column = strings.TrimSpace(column)
		if column != "" && !petLedgerDateColumn.MatchString(column) {
			return column
		}
	}
	return strings.TrimSpace(entry.Body)
}

func petLedgerCandidates(kind string, entries []petLedgerEntry) []petWorkCandidate {
	var result []petWorkCandidate
	seen := map[string]int{}
	for _, entry := range entries {
		identity := petLedgerIdentity(entry)
		key := kind + ":" + petWorkShortHash(identity)
		seen[key]++
		if count := seen[key]; count > 1 {
			key = fmt.Sprintf("%s#%d", key, count)
		}
		result = append(result, petWorkCandidate{
			PetWorkObservation: store.PetWorkObservation{
				Key: key, Kind: kind, Label: truncateRunes(identity, 80), Reasons: entry.Status,
				Fingerprint: petWorkHash([]string{entry.Status, identity}),
			},
			recheck: petWorkRecheckAfter,
		})
	}
	return result
}

// petWorkCandidates lists every item a successfully read inspection-only
// state holds. Handed-back Tasks are never in the stuck or stalled lists and
// their open row carries Followup, so they produce no item.
func petWorkCandidates(state PetWorkState, now time.Time) []petWorkCandidate {
	var result []petWorkCandidate
	for _, correction := range state.Corrections {
		result = append(result, petWorkCandidate{PetWorkObservation: store.PetWorkObservation{
			Key: petWorkKindCorrection + ":" + correction.eventID, Kind: petWorkKindCorrection, Subject: correction.ApprovalID,
			Label: truncateRunes(correction.Title, 80), Reasons: correction.status, Fingerprint: petWorkHash([]string{correction.status}),
		}})
	}
	for _, notification := range state.Notifications {
		result = append(result, petWorkCandidate{
			PetWorkObservation: store.PetWorkObservation{
				Key: petWorkKindNotification + ":" + notification.ID, Kind: petWorkKindNotification, Subject: notification.ID,
				Label: notification.Kind, Reasons: notification.Status, Fingerprint: petWorkHash([]string{notification.Kind, notification.Status}),
			},
			recheck: petWorkRecheckAfter,
		})
	}
	names := map[string]string{}
	for _, channel := range state.Inspection.Channels {
		names[channel.ID] = channel.Name
	}
	for _, channel := range state.Inspection.pendingChannels {
		label := names[channel.ID]
		if label == "" {
			label = channel.ID
		}
		// Counts move all the time; their thresholds are what matter.
		projection := struct {
			Status, Availability, ErrorCode string
			Thresholds                      [3]bool
			DeadLetter, ExpiredLeases       bool
		}{channel.Status, channel.EffectiveAvailability, channel.LastErrorCode, channel.Thresholds, channel.DeadLetter > 0, channel.ExpiredLeases > 0}
		result = append(result, petWorkCandidate{PetWorkObservation: store.PetWorkObservation{
			Key: petWorkKindChannel + ":" + channel.ID, Kind: petWorkKindChannel, Subject: channel.ID, Label: label,
			Reasons: channel.Status, Fingerprint: petWorkHash(projection),
		}})
	}
	if state.Inspection.Health != "ok" && len(state.Inspection.pendingChannels) == 0 {
		// Only read failures degrade health without a degraded channel row.
		reasons := append([]string{state.Inspection.Health}, state.Inspection.DegradedChannels...)
		result = append(result, petWorkCandidate{PetWorkObservation: store.PetWorkObservation{
			Key: petWorkKindHealth, Kind: petWorkKindHealth, Label: strings.Join(state.Inspection.DegradedChannels, "；"),
			Reasons: state.Inspection.Health, Fingerprint: petWorkHash(reasons),
		}})
	}
	tasks := map[string]*petTaskWork{}
	var order []string
	get := func(id string) *petTaskWork {
		if work := tasks[id]; work != nil {
			return work
		}
		tasks[id] = &petTaskWork{}
		order = append(order, id)
		return tasks[id]
	}
	for i := range state.OpenTasks {
		if state.OpenTasks[i].Followup == domain.PetFollowupHandedBack {
			continue
		}
		get(state.OpenTasks[i].ID).open = &state.OpenTasks[i]
	}
	for i := range state.StuckTasks {
		get(state.StuckTasks[i].ID).stuck = &state.StuckTasks[i]
	}
	for i := range state.StalledTasks {
		get(state.StalledTasks[i].ID).stalled = &state.StalledTasks[i]
	}
	for _, id := range order {
		if candidate, ok := petTaskWorkCandidate(*tasks[id], now); ok {
			result = append(result, candidate)
		}
	}
	var loops []petLedgerEntry
	for _, entry := range parsePetLedger(activePetLoops(state.OpenLoops)) {
		switch entry.Status {
		case "self", "open", "next":
			loops = append(loops, entry)
		}
	}
	result = append(result, petLedgerCandidates(petWorkKindLoop, loops)...)
	var agenda []petLedgerEntry
	for _, entry := range parsePetLedgerRows(state.Agenda, true) {
		if !entry.Archived && entry.Status == "next" {
			agenda = append(agenda, entry)
		}
	}
	return append(result, petLedgerCandidates(petWorkKindAgenda, agenda)...)
}

// petWorkDueReason reports why a present item should wake the pet now. A
// held item waits for its result event or cooldown; a failed one waits for
// its retry time. Otherwise a version the pet has not confirmed is due, and
// a confirmed one is due again only at its next check.
func petWorkDueReason(candidate petWorkCandidate, stored store.PetWorkItem, now time.Time) string {
	if candidate.hold != "" || now.Before(candidate.notBefore) {
		return ""
	}
	if !stored.RetryAt.IsZero() && now.Before(stored.RetryAt) {
		return ""
	}
	if stored.HandledFingerprint != candidate.Fingerprint {
		switch {
		case stored.Failures > 0:
			return petWorkReasonRetry
		case stored.HandledFingerprint == "":
			return petWorkReasonNew
		default:
			return petWorkReasonChanged
		}
	}
	next := time.Time{}
	if stored.NextCheckSource == "agent" {
		next = stored.NextCheckAt
	} else if candidate.recheck > 0 && !stored.HandledAt.IsZero() {
		// The policy is read now, so an item that became work to push
		// after it was confirmed still gets its fallback.
		next = stored.HandledAt.Add(candidate.recheck)
	}
	if next.IsZero() || now.Before(next) {
		return ""
	}
	if stored.Failures > 0 {
		return petWorkReasonRetry
	}
	return petWorkReasonDue
}

var petWorkKindOrder = map[string]int{
	petWorkKindCorrection: 0, petWorkKindNotification: 1, petWorkKindHealth: 2, petWorkKindChannel: 3,
	petWorkKindTask: 4, petWorkKindLoop: 5, petWorkKindAgenda: 6,
}

// petDueWorkItems returns the due items in a stable order, capped, and how
// many more were due.
func petDueWorkItems(candidates []petWorkCandidate, stored map[string]store.PetWorkItem, now time.Time) ([]domain.PetWakeItem, int) {
	var due []domain.PetWakeItem
	for _, candidate := range candidates {
		reason := petWorkDueReason(candidate, stored[candidate.Key], now)
		if reason == "" {
			continue
		}
		due = append(due, petWakeItem(candidate, reason))
	}
	sort.SliceStable(due, func(i, j int) bool {
		return petWorkKindOrder[due[i].Kind] < petWorkKindOrder[due[j].Kind]
	})
	if len(due) > petWorkWakeItemLimit {
		return due[:petWorkWakeItemLimit], len(due) - petWorkWakeItemLimit
	}
	return due, 0
}

func petWakeItem(candidate petWorkCandidate, reason string) domain.PetWakeItem {
	return domain.PetWakeItem{
		Key: candidate.Key, Kind: candidate.Kind, Subject: candidate.Subject, Label: candidate.Label,
		Fingerprint: candidate.Fingerprint, Reason: reason, Detail: candidate.Reasons,
		RecheckSeconds: int64(candidate.recheck / time.Second),
	}
}

// petWorkFingerprintOf summarizes a wake's items for the inbox row.
func petWorkFingerprintOf(items []domain.PetWakeItem) string {
	if len(items) == 0 {
		return ""
	}
	pairs := make([]string, 0, len(items))
	for _, item := range items {
		pairs = append(pairs, item.Key+"="+item.Fingerprint)
	}
	sort.Strings(pairs)
	return petWorkHash(pairs)
}

func truncateRunes(text string, limit int) string {
	text = strings.TrimSpace(text)
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit]) + "…"
}

// petWorkDeltaMessage tells the woken pet what this wake is about. The full
// state stays one aha_pet_work_state call away.
func petWorkDeltaMessage(english bool, items []domain.PetWakeItem, more int, readErr error) string {
	var b strings.Builder
	if readErr != nil {
		if english {
			fmt.Fprintf(&b, "\n\nThe server could not read the inspection state (%s). Diagnose it with aha_pet_work_state; this wake confirms nothing.", truncateRunes(readErr.Error(), 200))
		} else {
			fmt.Fprintf(&b, "\n\n服务端没能读取巡检状态（%s）。用 aha_pet_work_state 诊断；本轮不确认任何事项。", truncateRunes(readErr.Error(), 200))
		}
		return b.String()
	}
	if len(items) == 0 {
		return ""
	}
	if english {
		b.WriteString("\n\nThis wake (new, changed, due or retried items only; the server confirms them when this Turn succeeds):")
	} else {
		b.WriteString("\n\n本轮事项（只列新出现、有变化、到期复查或重试的；本轮成功结束后由服务端确认）：")
	}
	for _, item := range items {
		fmt.Fprintf(&b, "\n- [%s] %s %s", petWorkReasonText(english, item.Reason), petWorkKindText(english, item.Kind), item.Label)
		if item.Detail != "" {
			separator := "："
			if english {
				separator = ": "
			}
			b.WriteString(separator + item.Detail)
		}
		fmt.Fprintf(&b, " (key=%s)", item.Key)
	}
	if more > 0 {
		if english {
			fmt.Fprintf(&b, "\n- %d more are due and come in the next wake.", more)
		} else {
			fmt.Fprintf(&b, "\n- 另有 %d 项到期，下次唤醒再列。", more)
		}
	}
	return b.String()
}

func petWorkReasonText(english bool, reason string) string {
	texts := map[string][2]string{
		petWorkReasonNew: {"新出现", "new"}, petWorkReasonChanged: {"有变化", "changed"},
		petWorkReasonDue: {"到期复查", "due"}, petWorkReasonRetry: {"重试", "retry"},
	}
	text, ok := texts[reason]
	if !ok {
		return reason
	}
	if english {
		return text[1]
	}
	return text[0]
}

func petWorkKindText(english bool, kind string) string {
	texts := map[string][2]string{
		petWorkKindTask: {"任务", "Task"}, petWorkKindChannel: {"渠道", "channel"}, petWorkKindHealth: {"巡检健康", "health"},
		petWorkKindNotification: {"通知", "notification"}, petWorkKindCorrection: {"owner 纠正", "Owner correction"},
		petWorkKindLoop: {"开放闭环", "open loop"}, petWorkKindAgenda: {"议程", "agenda"},
	}
	text, ok := texts[kind]
	if !ok {
		return kind
	}
	if english {
		return text[1]
	}
	return text[0]
}
