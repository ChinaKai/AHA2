package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

func petWorkItem(t *testing.T, f *petDeskFixture, key string) store.PetWorkItem {
	t.Helper()
	items, err := f.database.PetWorkItems(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	return items[key]
}

func petWorkOpenTask(t *testing.T, f *petDeskFixture, id string) (PetOpenTask, bool) {
	t.Helper()
	state, err := f.service.PetWorkStateWithOptions(f.ctx, PetWorkStateOptions{inspectionOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range state.OpenTasks {
		if row.ID == id {
			return row, true
		}
	}
	return PetOpenTask{}, false
}

// A status note confirms the version it shows. A change between writing the
// note and delivering it is newer, so the next inspection still wakes for it.
func TestPetWorkStatusNoteConfirmsOnlyTheVersionItShows(t *testing.T) {
	f, executor := newPetWorkPollFixture(t)
	task := f.task("watched", domain.TaskWaitingUser, time.Hour)
	f.petCreated(task)
	f.lifecycleTurn(task, "main", domain.TurnSucceeded, f.now)
	f.card(task.ID, "Waiting for a choice", nil, []string{"A or B?"}, f.now)
	if err := f.database.UpsertPetTaskWatch(f.ctx, task.ID, "created", f.now); err != nil {
		t.Fatal(err)
	}
	note := f.service.petTaskStatusWake(f.ctx, task.ID, "[任务动态] watched waiting_user")
	if len(note.wake.Items) != 1 || !strings.Contains(note.message, "key=task:"+task.ID) {
		t.Fatalf("the note does not show the version it confirms: %+v", note)
	}
	// A new fault shows up while delivery waits (quiet hours, a busy pet).
	f.lines(task, stallPatch("deploy", "owner", "blocked", ""))
	executor.next.Store(&petWorkTestReply{text: "Saw the update."})
	before := f.turnCount(t)
	f.service.deliverPetTaskStatusMessage(task.ID, note, false)
	waitPetWorkIdle(t, f)
	if f.turnCount(t) != before+1 {
		t.Fatal("the status note did not wake the pet")
	}
	if prompt := petWorkWake(t, f, executor, "after-note", "Saw the blocked deploy."); !strings.Contains(prompt, "[有变化]") || !strings.Contains(prompt, "key=task:"+task.ID) {
		t.Fatalf("the change the note did not show was not offered:\n%s", prompt)
	}
	petWorkSilent(t, f, "after-change")
}

// An approval wait holds only the version it began at. A new fault in the
// same Task wakes the pet, marked so it handles the new problem without
// filing the approval again; the held version stays quiet meanwhile.
func TestPetWorkApprovalHoldDoesNotSwallowANewFault(t *testing.T) {
	f, task, executor := newPetWorkWakeFixture(t)
	advance := petWorkClock(f)
	petWorkWake(t, f, executor, "first", "Filed an approval.")
	if err := f.database.CreatePetApproval(f.ctx, domain.PetApproval{
		ID: "approval-1", Kind: "owner_decision", Title: "Pick an option", Status: petApprovalPending,
		Payload: fmt.Sprintf(`{"task_id":%q}`, task.ID), CreatedAt: f.now,
	}); err != nil {
		t.Fatal(err)
	}
	petWorkSilent(t, f, "held")
	advance(5 * time.Hour)
	petWorkSilent(t, f, "held-later")

	f.lines(task, stallPatch("deploy", "owner", "blocked", ""))
	prompt := petWorkWake(t, f, executor, "new-fault", "Looked at the blocked deploy.")
	if !strings.Contains(prompt, "key=task:"+task.ID) || !strings.Contains(prompt, "已有待处理审批") {
		t.Fatalf("a new fault under an approval wait must wake, marked as such:\n%s", prompt)
	}
	petWorkSilent(t, f, "new-fault-handled")
	advance(10 * time.Hour)
	petWorkSilent(t, f, "still-held")
}

// A recheck asked for in a wake counts only if that Turn ends cleanly. A
// Turn that also took live Owner input, or failed, keeps the confirmation of
// V1 and does not confirm V2; a clean one defers V2 to the time asked for.
func TestPetWorkRecheckOnlyACleanWakeDefers(t *testing.T) {
	f, task, executor := newPetWorkWakeFixture(t)
	advance := petWorkClock(f)
	key := "task:" + task.ID
	petWorkWake(t, f, executor, "v1", "Asked the Owner.")
	v1 := petWorkItem(t, f, key)
	if v1.HandledFingerprint == "" {
		t.Fatalf("V1 was not confirmed: %+v", v1)
	}
	f.card(task.ID, "Waiting for a choice", nil, []string{"Which option, now?"}, f.now)

	recheckDuring := func(device string, fail bool, during func(turn domain.Turn)) {
		t.Helper()
		started, release := make(chan string, 1), make(chan struct{})
		reply := &petWorkTestReply{text: "Will look next week.", started: started, release: release}
		if fail {
			reply.err = errors.New("executor failed")
		}
		executor.next.Store(reply)
		assertPetWorkPoll(t, f.service, f.ctx, device, false)
		var turnID string
		select {
		case turnID = <-started:
		case <-time.After(10 * time.Second):
			t.Fatalf("%s: wake did not start", device)
		}
		out, err := f.service.PetMCPTool(f.ctx, "aha_task_lifecycle", json.RawMessage(fmt.Sprintf(`{"action":"recheck","input":{"item":%q,"minutes":%d}}`, key, petWorkRecheckMaxMinutes)))
		if err != nil || !strings.Contains(out, `"next_check_at"`) {
			t.Fatalf("%s: recheck = %s, %v", device, out, err)
		}
		if during != nil {
			turn, err := f.database.Turn(f.ctx, turnID)
			if err != nil {
				t.Fatal(err)
			}
			during(turn)
		}
		close(release)
		waitPetWorkIdle(t, f)
	}
	unchanged := func(when string) {
		t.Helper()
		got := petWorkItem(t, f, key)
		if got.HandledFingerprint != v1.HandledFingerprint || !got.HandledAt.Equal(v1.HandledAt) || got.NextCheckSource == store.PetWorkNextCheckAgent {
			t.Fatalf("%s: the recheck changed the confirmation: %+v", when, got)
		}
	}

	// The Owner's message is injected into the running wake.
	recheckDuring("v2-live-owner", false, func(turn domain.Turn) {
		if _, _, _, err := f.database.EnqueueOwnerMessage(f.ctx, domain.Message{
			ID: "owner-live", TaskID: petTaskID, Role: "user", Sender: "owner", Content: "Also check the deploy", CreatedAt: f.now,
		}, "main", nil); err != nil {
			t.Fatal(err)
		}
		claimed, err := f.database.ClaimOwnerInboxForLiveInjection(f.ctx, petTaskID, "main", turn.RoundID, turn.ID, 20)
		if err != nil || len(claimed) != 1 {
			t.Fatalf("live claim = %+v, %v", claimed, err)
		}
		if _, err := f.database.AckLiveInboxForTurn(f.ctx, petTaskID, "main", turn.ID, []string{claimed[0].ID}, true, f.now); err != nil {
			t.Fatal(err)
		}
	})
	unchanged("live owner input")

	recheckDuring("v2-failed", true, nil)
	unchanged("failed")
	if got := petWorkItem(t, f, key); got.Failures != 1 {
		t.Fatalf("the failed wake did not back V2 off: %+v", got)
	}

	advance(6 * time.Minute)
	recheckDuring("v2-clean", false, nil)
	got := petWorkItem(t, f, key)
	week := time.Duration(petWorkRecheckMaxMinutes) * time.Minute
	if got.HandledFingerprint == v1.HandledFingerprint || got.NextCheckSource != store.PetWorkNextCheckAgent ||
		got.NextCheckAt.Before(f.now.Add(week)) || got.Failures != 0 {
		t.Fatalf("a clean wake did not defer V2: %+v", got)
	}
	advance(3 * time.Hour)
	petWorkSilent(t, f, "deferred")
}

// The first status note about a Task registers its item with the wake, so a
// failed note backs off like any wake instead of the next inspection waking
// at once for an item it never saw.
func TestPetWorkFirstStatusWakeFailureBacksOff(t *testing.T) {
	f, executor := newPetWorkPollFixture(t)
	advance := petWorkClock(f)
	task := f.task("watched", domain.TaskWaitingUser, time.Hour)
	f.petCreated(task)
	f.lifecycleTurn(task, "main", domain.TurnSucceeded, f.now)
	f.card(task.ID, "Waiting for a choice", nil, []string{"A or B?"}, f.now)
	if err := f.database.UpsertPetTaskWatch(f.ctx, task.ID, "created", f.now); err != nil {
		t.Fatal(err)
	}
	executor.next.Store(&petWorkTestReply{text: "NOOP", err: errors.New("executor failed")})
	f.service.deliverPetTaskStatusMessage(task.ID, f.service.petTaskStatusWake(f.ctx, task.ID, "[任务动态] watched waiting_user"), false)
	waitForTask(t, f.database, petTaskID, domain.TaskFailed)
	waitPetWorkIdle(t, f)
	if got := petWorkItem(t, f, "task:"+task.ID); got.Failures != 1 {
		t.Fatalf("the failed first note did not back its item off: %+v", got)
	}
	// The failed pet Task refuses a silent poll, so count Turns instead.
	before := f.turnCount(t)
	advance(4 * time.Minute)
	_, _ = f.service.AskOwnerPetBrain(f.ctx, PetBrainContext{DeviceID: "backing-off", IdleSeconds: 900})
	if got := f.turnCount(t); got != before {
		t.Fatalf("the failed note was retried before its backoff: %d -> %d Turns", before, got)
	}
	advance(6 * time.Minute)
	if prompt := petWorkWake(t, f, executor, "retry", "Handled."); !strings.Contains(prompt, "[重试]") {
		t.Fatalf("the retry did not say so:\n%s", prompt)
	}
	petWorkSilent(t, f, "handled")
}

// With more due items than one wake lists, the longest waiting go first and
// a new version gets a head start, so no item starves behind items that keep
// falling due.
func TestPetWorkWakeListsLongestWaitingFirst(t *testing.T) {
	start := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	total := 2*petWorkWakeItemLimit + 1
	var agenda strings.Builder
	for i := range total {
		fmt.Fprintf(&agenda, "- [next] | Item %03d\n", i)
	}
	state := PetWorkState{Inspection: PetInspection{Health: "ok"}, Agenda: agenda.String()}
	candidates := petWorkCandidates(state, start)
	if len(candidates) != total {
		t.Fatalf("candidates = %d, want %d", len(candidates), total)
	}
	stored := petWorkSynced(candidates, start)
	listed := map[string]int{}
	for round := range 10 {
		now := start.Add(time.Duration(round) * time.Hour)
		due, more := petDueWorkItems(candidates, stored, now)
		if len(due) != petWorkWakeItemLimit {
			t.Fatalf("round %d listed %d items (%d more)", round, len(due), more)
		}
		for _, item := range due {
			listed[item.Key] = round
			row := stored[item.Key]
			row.HandledFingerprint, row.HandledAt = row.Fingerprint, now
			stored[item.Key] = row
		}
		if round < 2 {
			continue
		}
		for _, candidate := range candidates {
			last, ok := listed[candidate.Key]
			if !ok || round-last > 3 {
				t.Fatalf("round %d: %s last listed in round %d (listed=%t)", round, candidate.Label, last, ok)
			}
		}
	}
	// A changed item goes ahead of items that are merely due again.
	now := start.Add(10 * time.Hour)
	changed := candidates[len(candidates)-1]
	changed.Fingerprint = "changed"
	candidates[len(candidates)-1] = changed
	row := stored[changed.Key]
	row.Fingerprint, row.ChangedAt = changed.Fingerprint, now
	stored[changed.Key] = row
	due, _ := petDueWorkItems(candidates, stored, now)
	if len(due) == 0 || due[0].Key != changed.Key || due[0].Reason != petWorkReasonChanged {
		t.Fatalf("the changed item was not listed first: %+v", due[:min(len(due), 3)])
	}
}

// A Task the pet created keeps its follow-up without a watch: a failed
// auto-watch write, a removed follow or a lifted ignore all leave no watch,
// and none is a hand-back. Only an explicit hand-back stops it, and a
// handed-back Task stays in the follow list, even failed, so it can be
// reclaimed.
func TestPetWorkOwnTaskWithoutAWatchKeepsItsFollowUp(t *testing.T) {
	f, executor := newPetWorkPollFixture(t)
	task := f.task("unwatched", domain.TaskWaitingUser, 2*time.Hour)
	f.petCreated(task)
	f.lifecycleTurn(task, "main", domain.TurnSucceeded, f.now.Add(-time.Hour))
	f.card(task.ID, "Waiting for a choice", nil, []string{"Which option?"}, f.now)
	f.lines(task, stallPatch("decision", "owner", "waiting", ""))
	row, ok := petWorkOpenTask(t, f, task.ID)
	if !ok || !row.Unwatched || row.Followup != "" || !row.NeedsAttention {
		t.Fatalf("an unwatched own Task must stay the pet's, marked unwatched: %+v (listed=%t)", row, ok)
	}
	if prompt := petWorkWake(t, f, executor, "unwatched", "Asked the Owner."); !strings.Contains(prompt, "key=task:"+task.ID) {
		t.Fatalf("an unwatched own Task was not inspected:\n%s", prompt)
	}

	if _, err := f.service.SetPetTaskHandedBack(f.ctx, task.ID, true); err != nil {
		t.Fatal(err)
	}
	if row, _ := petWorkOpenTask(t, f, task.ID); row.Followup != domain.PetFollowupHandedBack || row.Unwatched || row.NeedsAttention {
		t.Fatalf("handed back: %+v", row)
	}
	for _, step := range [][2]domain.TaskStatus{{domain.TaskWaitingUser, domain.TaskActive}, {domain.TaskActive, domain.TaskFailed}} {
		if err := f.database.UpdateTaskStatus(f.ctx, task.ID, step[0], step[1], timeString(f.now), ""); err != nil {
			t.Fatal(err)
		}
	}
	views, err := f.service.PetTaskWatchList(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(views, func(view PetTaskWatchView) bool {
		return view.TaskID == task.ID && view.HandedBack && view.Status == domain.TaskFailed && !view.Watched
	}) {
		t.Fatalf("a failed handed-back Task without a watch left the follow list: %+v", views)
	}
	if _, err := f.service.SetPetTaskHandedBack(f.ctx, task.ID, false); err != nil {
		t.Fatal(err)
	}
	if row, ok := petWorkOpenTask(t, f, task.ID); !ok || row.Followup != "" {
		t.Fatalf("reclaimed: %+v (listed=%t)", row, ok)
	}
}

// Reclaiming a Task asks for one more look even when nothing changed since
// the pet confirmed it; after that look it is quiet again.
func TestPetWorkReclaimLooksOnceMore(t *testing.T) {
	f, task, executor := newPetWorkWakeFixture(t)
	advance := petWorkClock(f)
	petWorkWake(t, f, executor, "first", "Asked the Owner.")
	for _, action := range []string{"hand_back", "reclaim"} {
		if _, err := f.service.PetMCPTool(f.ctx, "aha_task_lifecycle", json.RawMessage(fmt.Sprintf(`{"action":%q,"input":{"task_id":%q}}`, action, task.ID))); err != nil {
			t.Fatalf("%s: %v", action, err)
		}
		advance(5 * time.Minute)
		if action == "hand_back" {
			petWorkSilent(t, f, "handed-back")
		}
	}
	if prompt := petWorkWake(t, f, executor, "reclaimed", "Looked again."); !strings.Contains(prompt, "[恢复跟进后复核]") || !strings.Contains(prompt, "key=task:"+task.ID) {
		t.Fatalf("a reclaim did not schedule one look:\n%s", prompt)
	}
	petWorkSilent(t, f, "after-the-look")
	advance(3 * time.Hour)
	petWorkSilent(t, f, "later")
}

// A recheck of a Task item follows the Task's visibility, like hand_back
// and reclaim: without view_tasks only the pet's own Tasks may be deferred.
func TestPetWorkRecheckFollowsTaskVisibility(t *testing.T) {
	f, watched, executor := newPetWorkWakeFixture(t)
	own := f.task("own", domain.TaskWaitingUser, 3*time.Hour)
	f.petCreated(own)
	f.lifecycleTurn(own, "main", domain.TurnSucceeded, f.now.Add(-time.Hour))
	f.card(own.ID, "Waiting for a choice", nil, []string{"Which one?"}, f.now)
	f.lines(own, stallPatch("decision", "owner", "waiting", ""))
	assistant, err := f.database.EnsureOwnerAssistant(f.ctx, f.now)
	if err != nil {
		t.Fatal(err)
	}
	started, release := make(chan string, 1), make(chan struct{})
	executor.next.Store(&petWorkTestReply{text: "Deferred.", started: started, release: release})
	assertPetWorkPoll(t, f.service, f.ctx, "wake", false)
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("wake did not start")
	}
	if err := f.database.UpdateOwnerPetPermissions(f.ctx, assistant.ID, false, assistant.PetAllowCreateTasks, assistant.PetAllowCreateWorkspaces,
		assistant.PetAllowMessageTasks, assistant.PetAllowManageModels, assistant.PetAllowManageKnowledge,
		assistant.PetAllowManageChannels, assistant.PetAllowManageSystem, f.now); err != nil {
		t.Fatal(err)
	}
	recheck := func(key string) error {
		_, err := f.service.PetMCPTool(f.ctx, "aha_task_lifecycle", json.RawMessage(fmt.Sprintf(`{"action":"recheck","input":{"item":%q,"minutes":180}}`, key)))
		return err
	}
	if err := recheck("task:" + watched.ID); err == nil || !strings.Contains(err.Error(), "view_tasks") {
		t.Fatalf("a recheck of a Task the pet may not see: %v", err)
	}
	if err := recheck("task:" + own.ID); err != nil {
		t.Fatalf("a recheck of the pet's own Task: %v", err)
	}
	close(release)
	waitPetWorkIdle(t, f)
	if got := petWorkItem(t, f, "task:"+watched.ID); got.NextCheckSource == store.PetWorkNextCheckAgent {
		t.Fatalf("the refused recheck was applied: %+v", got)
	}
	if got := petWorkItem(t, f, "task:"+own.ID); got.NextCheckSource != store.PetWorkNextCheckAgent {
		t.Fatalf("the allowed recheck was not applied: %+v", got)
	}
}

// A handed-back Task follows itself up: the desk lists it with the waiting
// Tasks, never as a stall for the pet to push, and its counts agree.
func TestPetDeskHandedBackTaskIsNotStalled(t *testing.T) {
	f := newPetDeskFixture(t)
	allow := true
	if _, err := f.service.UpdateOwnerPetSettings(f.ctx, PetSettingsInput{
		Enabled: true, ChatModelID: f.model.ID, Actions: []string{"walk"}, IdleMinutes: 5,
		QuietStart: 22, QuietEnd: 8, HourlyLimit: 2, AllowViewTasks: &allow, AllowMessageTasks: &allow,
	}); err != nil {
		t.Fatal(err)
	}
	task := f.task("resident", domain.TaskWaitingUser, time.Hour)
	line, noBlocker := stallPatch("intake", domain.TaskLineOwnerSelf, domain.TaskLineWaiting, ""), ""
	line.Blocker = &noBlocker
	f.lifecycleTurn(task, "main", domain.TurnSucceeded, f.now.Add(-20*time.Minute))
	f.lines(task, line)
	if err := f.database.UpsertPetTaskWatch(f.ctx, task.ID, "manual", f.now); err != nil {
		t.Fatal(err)
	}
	if desk := f.desk(); desk.StalledTotal != 1 || desk.ProgressCounts.Stalled != 1 {
		t.Fatalf("before the hand-back: stalled=%d progress=%d", desk.StalledTotal, desk.ProgressCounts.Stalled)
	}
	if _, err := f.service.SetPetTaskHandedBack(f.ctx, task.ID, true); err != nil {
		t.Fatal(err)
	}
	desk := f.desk()
	if desk.StalledTotal != 0 || len(desk.Stalled) != 0 || desk.ProgressCounts.Stalled != 0 {
		t.Fatalf("a handed-back Task is counted as stalled: total=%d progress=%d", desk.StalledTotal, desk.ProgressCounts.Stalled)
	}
	if !slices.ContainsFunc(desk.Later, func(need PetDeskNeed) bool { return need.TaskID == task.ID }) {
		t.Fatalf("a handed-back Task left the desk: later=%+v", desk.Later)
	}
}

// Trimming a large work state down to references keeps who follows each
// Task up.
func TestPetWorkStateTrimKeepsFollowUp(t *testing.T) {
	long := strings.Repeat("goal ", 400)
	state := PetWorkState{OpenTasks: []PetOpenTask{
		{ID: "resident", Status: "waiting_user", Goal: long, Followup: domain.PetFollowupHandedBack},
		{ID: "watched", Status: "blocked", Goal: long, NeedsAttention: true},
	}}
	state.fitFollowedTaskDetails(200)
	if !state.OpenTaskDetailsTruncated {
		t.Fatal("the rows were not trimmed")
	}
	if state.OpenTasks[0].Followup != domain.PetFollowupHandedBack || state.OpenTasks[0].Goal != "" || !state.OpenTasks[1].NeedsAttention {
		t.Fatalf("trimming dropped the follow-up: %+v", state.OpenTasks)
	}
}
