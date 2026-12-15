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
	// petWorkKindReadError stands for an inspection that could not read its
	// state. It is the only item such an inspection records, so a lasting
	// failure wakes the pet once, backs off and comes back on its fallback.
	petWorkKindReadError = "read_error"
	petWorkReadErrorKey  = petWorkKindReadError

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
	petWorkReasonEvent   = "event"
	petWorkReasonReclaim = "reclaimed"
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
// An approval hold (Observation.Hold) waits for the result event unless the
// item changes from the version it was held at; the message cooldown
// (cooldownUntil) only stops timed rechecks. Neither swallows a change.
type petWorkCandidate struct {
	store.PetWorkObservation
	recheck       time.Duration
	cooldownUntil time.Time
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
	candidate.Hold = pendingApproval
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
		candidate.cooldownUntil = now.Add(time.Duration(petTaskMessageCooldownMinutes-*lastMessage) * time.Minute)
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

// petWorkDueReason reports why a present item should wake the pet now.
//
// A version the pet has not confirmed is due (new, changed, or a retry once
// its backoff for that same version has passed), with one exception: under
// an approval hold, the version the hold began at waits for the result
// event. Any other version is an independent change and wakes the pet even
// under a hold or the message cooldown; the wake marks the hold so the pet
// does not repeat the nudge or the approval.
//
// A confirmed version is due again only at its next check, and not while an
// approval is pending or the Task was messaged within the hour.
func petWorkDueReason(candidate petWorkCandidate, stored store.PetWorkItem, now time.Time) string {
	if stored.Failures > 0 && stored.Fingerprint == candidate.Fingerprint && now.Before(stored.RetryAt) {
		return ""
	}
	if stored.HandledFingerprint != candidate.Fingerprint {
		if candidate.Hold && candidate.Fingerprint == stored.HoldFingerprint {
			return ""
		}
		switch {
		case stored.Failures > 0 && stored.Fingerprint == candidate.Fingerprint:
			return petWorkReasonRetry
		case stored.HandledFingerprint == "":
			return petWorkReasonNew
		default:
			return petWorkReasonChanged
		}
	}
	if candidate.Hold || now.Before(candidate.cooldownUntil) {
		return ""
	}
	next := time.Time{}
	switch {
	case stored.NextCheckSource == store.PetWorkNextCheckAgent || stored.NextCheckSource == store.PetWorkNextCheckReclaim:
		next = stored.NextCheckAt
	case candidate.recheck > 0 && !stored.HandledAt.IsZero():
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
	if stored.NextCheckSource == store.PetWorkNextCheckReclaim {
		return petWorkReasonReclaim
	}
	return petWorkReasonDue
}

// petWorkWaitingSince is when the item started waiting for this wake: when
// its current version appeared, when its check fell due, or when its retry
// opened. Unconfirmed versions get a head start of one fallback interval,
// so new and changed items go first, yet any item that keeps waiting
// eventually outranks newer arrivals and is listed.
func petWorkWaitingSince(reason string, candidate petWorkCandidate, stored store.PetWorkItem) time.Time {
	switch reason {
	case petWorkReasonNew, petWorkReasonChanged:
		return stored.ChangedAt.Add(-petWorkRecheckAfter)
	case petWorkReasonRetry:
		if !stored.RetryAt.IsZero() {
			return stored.RetryAt
		}
	}
	if stored.NextCheckSource == store.PetWorkNextCheckAgent || stored.NextCheckSource == store.PetWorkNextCheckReclaim {
		return stored.NextCheckAt
	}
	if candidate.recheck > 0 && !stored.HandledAt.IsZero() {
		return stored.HandledAt.Add(candidate.recheck)
	}
	return stored.ChangedAt
}

var petWorkKindOrder = map[string]int{
	petWorkKindReadError: 0, petWorkKindCorrection: 1, petWorkKindNotification: 2, petWorkKindHealth: 3,
	petWorkKindChannel: 4, petWorkKindTask: 5, petWorkKindLoop: 6, petWorkKindAgenda: 7,
}

// petDueWorkItems returns the due items, longest waiting first, capped, and
// how many more were due.
func petDueWorkItems(candidates []petWorkCandidate, stored map[string]store.PetWorkItem, now time.Time) ([]domain.PetWakeItem, int) {
	type dueItem struct {
		item  domain.PetWakeItem
		since time.Time
	}
	var due []dueItem
	for _, candidate := range candidates {
		row := stored[candidate.Key]
		reason := petWorkDueReason(candidate, row, now)
		if reason == "" {
			continue
		}
		item := petWakeItem(candidate, reason, now)
		due = append(due, dueItem{item: item, since: petWorkWaitingSince(reason, candidate, row)})
	}
	sort.SliceStable(due, func(i, j int) bool {
		if !due[i].since.Equal(due[j].since) {
			return due[i].since.Before(due[j].since)
		}
		if left, right := petWorkKindOrder[due[i].item.Kind], petWorkKindOrder[due[j].item.Kind]; left != right {
			return left < right
		}
		return due[i].item.Key < due[j].item.Key
	})
	items := make([]domain.PetWakeItem, 0, min(len(due), petWorkWakeItemLimit))
	for _, entry := range due[:min(len(due), petWorkWakeItemLimit)] {
		items = append(items, entry.item)
	}
	return items, len(due) - len(items)
}

// petWakeItem is one listed item. Inspection wakes and status notes mark it
// the same way, so the pet reads the same "do not repeat" hint either way.
func petWakeItem(candidate petWorkCandidate, reason string, now time.Time) domain.PetWakeItem {
	item := domain.PetWakeItem{
		Key: candidate.Key, Kind: candidate.Kind, Subject: candidate.Subject, Label: candidate.Label,
		Fingerprint: candidate.Fingerprint, Reason: reason, Detail: candidate.Reasons,
		RecheckSeconds: int64(candidate.recheck / time.Second),
	}
	switch {
	case candidate.Hold:
		item.Hold = petWorkHoldApproval
	case now.Before(candidate.cooldownUntil):
		item.Hold = petWorkHoldCooldown
	}
	return item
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
			fmt.Fprintf(&b, "\n\nThe server could not read the inspection state (%s). Diagnose it with aha_pet_work_state. Other items keep their last known state until a full read; this failure is listed below as its own item.", truncateRunes(readErr.Error(), 200))
		} else {
			fmt.Fprintf(&b, "\n\n服务端没能读取巡检状态（%s）。用 aha_pet_work_state 诊断。其他事项保留上次读到的状态，等读取恢复再核对；这次读取故障作为单独一项列在下面。", truncateRunes(readErr.Error(), 200))
		}
	}
	if len(items) == 0 {
		return b.String()
	}
	if english {
		b.WriteString("\n\nItems in this wake (the server confirms them when this Turn succeeds with no other input):")
	} else {
		b.WriteString("\n\n本轮事项（本轮成功结束、且没有混入其他输入时，由服务端确认）：")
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
		if hold := petWorkHoldText(english, item.Hold); hold != "" {
			b.WriteString(hold)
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

// petWorkHoldText tells a changed item apart from a repeat: the item woke
// the pet because something new happened, not to repeat the earlier action.
func petWorkHoldText(english bool, hold string) string {
	texts := map[string][2]string{
		petWorkHoldApproval: {"（已有待处理审批：只处理新情况，别重复提审批）", " (an approval is pending: handle what is new, do not file it again)"},
		petWorkHoldCooldown: {"（60 分钟内发过消息：只处理新情况，别重复催办）", " (messaged within 60 minutes: handle what is new, do not nudge again)"},
	}
	text, ok := texts[hold]
	if !ok {
		return ""
	}
	if english {
		return text[1]
	}
	return text[0]
}

func petWorkReasonText(english bool, reason string) string {
	texts := map[string][2]string{
		petWorkReasonNew: {"新出现", "new"}, petWorkReasonChanged: {"有变化", "changed"},
		petWorkReasonDue: {"到期复查", "due"}, petWorkReasonRetry: {"重试", "retry"},
		petWorkReasonEvent: {"状态通知", "status update"}, petWorkReasonReclaim: {"恢复跟进后复核", "reclaimed"},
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
		petWorkKindReadError: {"巡检读取故障", "inspection read failure"},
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
