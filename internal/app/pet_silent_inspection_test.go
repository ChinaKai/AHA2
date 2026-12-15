package app

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

// A first sighting of each kind of work is due. A pending approval or the
// message cooldown does not hide it: the pet never confirmed a version, so
// the server cannot tell what the approval or the message covered. The wake
// marks the item so the pet does not file the approval or nudge again.
func TestPetWorkCandidatesDueOnFirstSighting(t *testing.T) {
	recent, boundary := petTaskMessageCooldownMinutes-1, petTaskMessageCooldownMinutes
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name   string
		change func(*PetWorkState)
		want   bool
	}{
		{name: "healthy"},
		{name: "health degraded", change: func(s *PetWorkState) { s.Inspection.Health = "degraded" }, want: true},
		{name: "channel degraded", change: func(s *PetWorkState) {
			s.Inspection.Health = "degraded"
			s.Inspection.pendingChannels = []petPendingChannel{{ID: "channel", Status: "error"}}
		}, want: true},
		{name: "correction", change: func(s *PetWorkState) { s.Corrections = []PetCorrection{{}} }, want: true},
		{name: "unread notification", change: func(s *PetWorkState) { s.Notifications = []PetNotification{{}} }, want: true},
		{name: "stuck task", change: func(s *PetWorkState) { s.StuckTasks = []PetStuckTask{{}} }, want: true},
		{name: "stuck pending approval", change: func(s *PetWorkState) { s.StuckTasks = []PetStuckTask{{PendingApprovalID: "approval"}} }, want: true},
		{name: "stuck cooldown", change: func(s *PetWorkState) { s.StuckTasks = []PetStuckTask{{LastPetMessageMinutes: &recent}} }, want: true},
		{name: "stalled cooldown", change: func(s *PetWorkState) { s.StalledTasks = []PetStalledTask{{LastPetMessageMinutes: &recent}} }, want: true},
		{name: "stalled cooldown expired", change: func(s *PetWorkState) {
			s.StalledTasks = []PetStalledTask{{LastPetMessageMinutes: &boundary}}
		}, want: true},
		{name: "ordinary task", change: func(s *PetWorkState) { s.OpenTasks = []PetOpenTask{{Status: "failed"}} }},
		{name: "pet active", change: func(s *PetWorkState) { s.OpenTasks = []PetOpenTask{{CreatedByPet: true, Status: "active"}} }},
		{name: "pet failed", change: func(s *PetWorkState) { s.OpenTasks = []PetOpenTask{{CreatedByPet: true, Status: "failed"}} }, want: true},
		{name: "pet waiting", change: func(s *PetWorkState) { s.OpenTasks = []PetOpenTask{{CreatedByPet: true, Status: "waiting_user"}} }, want: true},
		{name: "pet blocked on approval", change: func(s *PetWorkState) {
			s.OpenTasks = []PetOpenTask{{CreatedByPet: true, Status: "blocked", PendingApprovalID: "approval"}}
		}, want: true},
		{name: "pet blocked during cooldown", change: func(s *PetWorkState) {
			s.OpenTasks = []PetOpenTask{{CreatedByPet: true, Status: "blocked", lastPetMessageMinutes: &recent}}
		}, want: true},
		{name: "pet awaiting review", change: func(s *PetWorkState) {
			s.OpenTasks = []PetOpenTask{{CreatedByPet: true, Status: "waiting_user", pausedOrUnderReview: true}}
		}},
		{name: "pet waiting handed back", change: func(s *PetWorkState) {
			s.OpenTasks = []PetOpenTask{{CreatedByPet: true, Status: "waiting_user", Followup: domain.PetFollowupHandedBack}}
		}},
		{name: "agenda next", change: func(s *PetWorkState) { s.Agenda = "# Agenda\n- [next] | Work" }, want: true},
		{name: "agenda waiting", change: func(s *PetWorkState) { s.Agenda = "- waiting | Work" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := PetWorkState{Inspection: PetInspection{Health: "ok"}}
			if tc.change != nil {
				tc.change(&state)
			}
			candidates := petWorkCandidates(state, now)
			due, _ := petDueWorkItems(candidates, petWorkSynced(candidates, now), now)
			if got := len(due) > 0; got != tc.want {
				t.Fatalf("due = %+v, want due=%v", due, tc.want)
			}
			if strings.Contains(tc.name, "cooldown") && tc.want && due[0].Hold != petWorkHoldCooldown && !strings.Contains(tc.name, "expired") {
				t.Fatalf("a wake during the cooldown is not marked: %+v", due)
			}
			if strings.Contains(tc.name, "approval") && due[0].Hold != petWorkHoldApproval {
				t.Fatalf("a wake under a pending approval is not marked: %+v", due)
			}
		})
	}
}

func TestPetAutoSilentInspectionCoalescesUntilConversationResumes(t *testing.T) {
	f := newPetTaskFixture(t)
	local := f.createdAt.Local()
	base := time.Date(local.Year(), local.Month(), local.Day(), 12, 0, 0, 0, local.Location()).UTC()
	at := func(minutes int) time.Time { return base.Add(time.Duration(minutes) * time.Minute) }
	var clock atomic.Int64
	setTime := func(minutes int) { clock.Store(at(minutes).UnixNano()) }
	setTime(-1)
	f.service.now = func() time.Time { return time.Unix(0, clock.Load()).UTC() }
	f.service.buildVersion = "silent-inspection-version"
	enablePetBrainTestAssistant(t, f, 15, false, 0, 0, 1)
	view, err := f.service.OwnerAssistant(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	waitForTask(t, f.database, petTaskID, domain.TaskWaitingUser)
	if err := f.database.UpdateOwnerPetFreeDailyTurns(f.ctx, view.Assistant.ID, 0, f.createdAt); err != nil {
		t.Fatal(err)
	}
	beforeTurns := f.turnCount(t)
	beforeAgent, err := f.database.TaskAgent(f.ctx, petTaskID, "main")
	if err != nil {
		t.Fatal(err)
	}
	workspace, err := f.database.Workspace(f.ctx, petWorkspaceID)
	if err != nil {
		t.Fatal(err)
	}
	contextPath := filepath.Join(workspace.RootPath, ".aha2-context", petTaskID, "main", "recent-context.md")
	oldContext, oldContextErr := os.ReadFile(contextPath)
	if oldContextErr != nil && !errors.Is(oldContextErr, os.ErrNotExist) {
		t.Fatal(oldContextErr)
	}
	setTime(0)
	if err := f.service.reservePetBrainRun("server_autonomy", base, 1); err != nil {
		t.Fatal(err)
	}
	getCards := func() []domain.ConversationItem {
		t.Helper()
		page, err := f.database.OwnerConversationPageForAgent(f.ctx, petTaskID, "main", 0, 0, 200, []string{"chat"})
		if err != nil {
			t.Fatal(err)
		}
		var cards []domain.ConversationItem
		for _, item := range page.Items {
			if item.Kind == domain.ConversationKindPetSilentInspection {
				cards = append(cards, item)
			}
		}
		return cards
	}

	updates, unsubscribe := f.service.Hub().SubscribeAll()
	defer unsubscribe()
	f.service.runPetAutonomyOnce(f.ctx) // Start the scheduler's cadence.
	setTime(15)
	f.service.runPetAutonomyOnce(f.ctx)
	sawInspection := false
	for len(updates) > 0 {
		event := <-updates
		if event.Type == store.PetSilentInspectionEvent && event.AggregateID == petTaskID {
			sawInspection = true
		}
	}
	if !sawInspection {
		t.Fatal("no live inspection event")
	}
	first := getCards()
	if len(first) != 1 || first[0].Payload["skip_count"] != float64(1) || !first[0].CreatedAt.Equal(at(15)) {
		t.Fatalf("first inspection: %+v", first)
	}
	result, err := f.service.AskOwnerPetBrain(f.ctx, PetBrainContext{DeviceID: "web", IdleSeconds: 900})
	if err != nil || !result.SilentSkipped || len(getCards()) != 1 {
		t.Fatalf("coincident Web check: %+v, %v", result, err)
	}
	setTime(30)
	if err := f.database.UpdateOwnerPetFreeDailyTurns(f.ctx, view.Assistant.ID, 1, at(30)); err != nil {
		t.Fatal(err)
	}
	claimed, err := f.database.ClaimPetFreeTurn(f.ctx, view.Assistant.ID, at(30).Local().Format(time.DateOnly))
	if err != nil || !claimed {
		t.Fatalf("could not exhaust the daily allowance: %v, %v", claimed, err)
	}
	f.service.runPetAutonomyOnce(f.ctx)
	merged := getCards()
	if len(merged) != 1 || merged[0].ID != first[0].ID || merged[0].Sequence != first[0].Sequence ||
		merged[0].Payload["skip_count"] != float64(2) || merged[0].Payload["started_at"] != at(15).Format(time.RFC3339) ||
		merged[0].Payload["last_checked_at"] != at(30).Format(time.RFC3339) ||
		merged[0].Payload["version"] != f.service.buildVersion {
		t.Fatalf("merged inspection: %+v", merged)
	}
	incremental, err := f.database.OwnerConversationPageForAgent(f.ctx, petTaskID, "main", 0, first[0].Sequence, 10, nil)
	if err != nil || len(incremental.Items) != 0 || incremental.UpdatedSilentInspection == nil ||
		incremental.UpdatedSilentInspection.Payload["skip_count"] != float64(2) {
		t.Fatalf("incremental inspection: %+v, %v", incremental, err)
	}
	afterAgent, err := f.database.TaskAgent(f.ctx, petTaskID, "main")
	if err != nil || afterAgent.UnreadCount != beforeAgent.UnreadCount {
		t.Fatalf("unread before=%d after=%d, %v", beforeAgent.UnreadCount, afterAgent.UnreadCount, err)
	}
	if f.turnCount(t) != beforeTurns || petBrainRunCount(f.service, "server_autonomy") != 1 || petBrainRunCount(f.service, "web") != 0 {
		t.Fatal("silent inspections created a Turn or consumed hourly budget")
	}
	currentContext, currentContextErr := os.ReadFile(contextPath)
	if !bytes.Equal(currentContext, oldContext) || errors.Is(currentContextErr, os.ErrNotExist) != errors.Is(oldContextErr, os.ErrNotExist) {
		t.Fatalf("a silent check touched recent-context.md: before=%v after=%v", oldContextErr, currentContextErr)
	}

	setTime(31)
	if _, err := f.service.SubmitMessage(f.ctx, petTaskID, "Owner message breaks the streak"); err != nil {
		t.Fatal(err)
	}
	waitForTask(t, f.database, petTaskID, domain.TaskWaitingUser)
	recentContext, err := os.ReadFile(contextPath)
	if err != nil || len(recentContext) == 0 || bytes.Contains(recentContext, []byte("pet_inspection")) || bytes.Contains(recentContext, []byte(f.service.buildVersion)) {
		t.Fatalf("real Turn recent-context.md missing or contains a silent card: %v", err)
	}
	modelPage, err := f.database.ConversationPageForAgent(f.ctx, petTaskID, "main", 0, 0, 200, nil)
	if err != nil {
		t.Fatal(err)
	}
	var ownerSequence int64
	for _, item := range modelPage.Items {
		if item.Kind == domain.ConversationKindPetSilentInspection {
			t.Fatal("silent card appeared in model conversation")
		}
		if strings.Contains(item.Summary, "Owner message breaks the streak") {
			ownerSequence = item.Sequence
		}
	}
	setTime(45)
	f.service.runPetAutonomyOnce(f.ctx)
	cards := getCards()
	if len(cards) != 2 || ownerSequence <= cards[0].Sequence || ownerSequence >= cards[1].Sequence ||
		cards[0].Payload["skip_count"] != float64(2) || cards[1].Payload["skip_count"] != float64(1) {
		t.Fatalf("inspection history after owner message (seq %d): %+v", ownerSequence, cards)
	}
	setTime(46)
	insights, err := f.service.PetInsights(f.ctx, nil)
	if err != nil || insights.Wakes.SilentSkipped != 3 || insights.Wakes.Turns != beforeTurns+1 || insights.Wakes.Noop != 0 {
		t.Fatalf("insights: %+v, %v", insights.Wakes, err)
	}
	count, err := f.database.CountPetSilentInspections(f.ctx, petTaskID, at(30), at(45))
	if err != nil || count != 1 {
		t.Fatalf("partial window across merged card: %d, %v", count, err)
	}

	// A real wake that fails before it can write a conversation item still
	// ends the silent interval.
	turns, err := f.database.ListTurns(f.ctx, petTaskID)
	if err != nil {
		t.Fatal(err)
	}
	lastTurn := turns[len(turns)-1]
	if err := f.database.CreateTurn(f.ctx, domain.Turn{
		ID: domain.NewID("turn"), TaskID: petTaskID, AgentID: "main", Sequence: lastTurn.Sequence + 1,
		InputMessageID: lastTurn.InputMessageID, RuntimeConfigSnapshotID: lastTurn.RuntimeConfigSnapshotID,
		Status: domain.TurnFailed, QueuedAt: at(46), FinishedAt: at(46),
	}); err != nil {
		t.Fatal(err)
	}
	setTime(60)
	f.service.runPetAutonomyOnce(f.ctx)
	if cards := getCards(); len(cards) != 3 || cards[2].Payload["skip_count"] != float64(1) {
		t.Fatalf("failed Turn did not end the previous interval: %+v", cards)
	}
}

func TestPetAutoWakesForAnUnreadableInspection(t *testing.T) {
	f := newPetTaskFixture(t)
	enablePetBrainTestAssistant(t, f, 15, false, 0, 0, 1)
	view, err := f.service.OwnerAssistant(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	waitForTask(t, f.database, petTaskID, domain.TaskWaitingUser)
	agenda := f.service.petAgendaPath(f.ctx)
	if err := os.Remove(agenda); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(agenda, 0700); err != nil {
		t.Fatal(err)
	}
	count := f.turnCount(t)
	result, err := f.service.AskOwnerPetBrain(f.ctx, PetBrainContext{DeviceID: "inspect-error", IdleSeconds: 900})
	if err != nil || result.SilentSkipped {
		t.Fatalf("failed inspection did not fail safe: %+v, %v", result, err)
	}
	waitForTask(t, f.database, petTaskID, domain.TaskWaitingUser)
	prompts, _ := f.service.executor.(*stubExecutor).requestHistory()
	if f.turnCount(t) != count+1 || !strings.Contains(prompts[len(prompts)-1], "[自主行为]") {
		t.Fatal("failed inspection did not submit a work wake")
	}
	assistant, err := f.database.OwnerAssistant(f.ctx, view.Assistant.ID)
	if err != nil || assistant.PetFreeUsed != 0 {
		t.Fatalf("failed inspection used free time: %+v, %v", assistant, err)
	}
}

func TestPetAutoResumesCommittedWakeWithoutTakingAnotherSlot(t *testing.T) {
	f := newPetTaskFixture(t)
	enablePetBrainTestAssistant(t, f, 15, false, 0, 0, 1)
	view, err := f.service.OwnerAssistant(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	waitForTask(t, f.database, petTaskID, domain.TaskWaitingUser)
	before := f.turnCount(t)
	ctx, cancel := context.WithCancel(f.ctx)
	defer cancel()
	f.service.scheduleSnapshotHook = cancel
	_, err = f.service.AskOwnerPetBrain(ctx, PetBrainContext{DeviceID: "first", IdleSeconds: 900})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation after the inbox commit, got %v", err)
	}
	pending, err := f.database.PendingInboxCount(f.ctx, petTaskID)
	if err != nil || pending != 1 || f.turnCount(t) != before {
		t.Fatalf("pending=%d, turns=%d, err=%v", pending, f.turnCount(t), err)
	}
	result, err := f.service.AskOwnerPetBrain(f.ctx, PetBrainContext{DeviceID: "retry", IdleSeconds: 900})
	if !errors.Is(err, errPetBrainBusy) || result.SilentSkipped {
		t.Fatalf("expected the pending wake to resume: %+v, %v", result, err)
	}
	waitForTask(t, f.database, petTaskID, domain.TaskWaitingUser)
	assistant, err := f.database.OwnerAssistant(f.ctx, view.Assistant.ID)
	if err != nil || assistant.PetFreeUsed != 1 || petBrainRunCount(f.service, "first") != 1 ||
		petBrainRunCount(f.service, "retry") != 0 || f.turnCount(t) != before+1 {
		t.Fatalf("retry changed the wake accounting: free=%d, turns=%d, err=%v", assistant.PetFreeUsed, f.turnCount(t), err)
	}
}
