package app

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

func TestPetWorkStateStuckTasks(t *testing.T) {
	f := newPetDeskFixture(t)
	cases := []struct {
		id, owner, goal string
		status          domain.TaskStatus
		elapsed         time.Duration
		watch           string
	}{
		{"owner-edge", "owner", "", domain.TaskWaitingUser, 30 * time.Minute, "watch"},
		{"owner-early", "owner", "", domain.TaskWaitingUser, 30*time.Minute - time.Nanosecond, "watch"},
		{"other-edge", "other", "", domain.TaskWaitingUser, 2 * time.Hour, "created"},
		{"other-early", "other", "", domain.TaskWaitingUser, 2*time.Hour - time.Nanosecond, "watch"},
		{"old-questions", "", "", domain.TaskWaitingUser, time.Hour, "watch"},
		{"not-waiting", "other", "", domain.TaskActive, 3 * time.Hour, "watch"},
		{"no-main-finish", "owner", "", domain.TaskWaitingUser, 0, "watch"},
		{"ignored", "owner", "", domain.TaskWaitingUser, time.Hour, "ignored"},
		{"untracked", "owner", "", domain.TaskWaitingUser, time.Hour, ""},
		{"goal-complete", "owner", "complete", domain.TaskWaitingUser, time.Hour, "watch"},
		{"goal-pause", "owner", "pause", domain.TaskWaitingUser, time.Hour, "watch"},
		{"stalled", "self", "", domain.TaskWaitingUser, time.Hour, "watch"},
	}
	for _, tc := range cases {
		task := f.task(tc.id, tc.status, 4*time.Hour)
		if tc.elapsed > 0 {
			f.lifecycleTurn(task, "main", domain.TurnSucceeded, f.now.Add(-tc.elapsed))
		}
		if tc.id != "stalled" {
			f.card(task.ID, "private status", []string{"next"}, []string{"private question"}, f.now)
		}
		if tc.owner != "" {
			who, state := "", "waiting"
			if tc.owner == "other" {
				who = "QA"
			}
			if tc.owner == "self" {
				state = "open"
			}
			f.lines(task, stallPatch("line-1", tc.owner, state, who))
		}
		if tc.goal != "" {
			if err := f.database.UpdateTaskGoalWithEvent(f.ctx, domain.TaskGoalChange{TaskID: task.ID, GoalAfter: task.CurrentGoal, ChangeType: tc.goal, Reason: "test goal state", CreatedAt: f.now}); err != nil {
				t.Fatal(err)
			}
		}
		switch tc.watch {
		case "watch", "ignored":
			if err := f.database.UpsertPetTaskWatch(f.ctx, task.ID, "manual", f.now); err != nil {
				t.Fatal(err)
			}
			if tc.watch == "ignored" {
				if err := f.database.IgnorePetTaskWatch(f.ctx, task.ID, "manual", f.now); err != nil {
					t.Fatal(err)
				}
			}
		case "created":
			if err := f.database.AppendPetEvent(f.ctx, domain.PetEvent{ID: "claim-" + task.ID, At: f.now, Actor: "pet", Kind: "task_created", Detail: task.ID}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := f.database.CreatePetApproval(f.ctx, domain.PetApproval{
		ID: "owner-decision", Kind: "owner_decision", Status: "pending", Payload: `{"task_id":"owner-edge"}`, CreatedAt: f.now.Add(-time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	for i := range 201 {
		if err := f.database.CreatePetApproval(f.ctx, domain.PetApproval{
			ID: fmt.Sprintf("other-%d", i), Kind: "other", Status: "pending", Payload: "{}", Summary: strings.Repeat("字", 1000), CreatedAt: f.now,
		}); err != nil {
			t.Fatal(err)
		}
	}
	for _, msg := range []struct {
		id  string
		ago time.Duration
	}{{"earlier", 5 * time.Minute}, {"latest", 10 * time.Second}} {
		if _, _, _, err := f.database.EnqueuePetDelegatedMessage(f.ctx, domain.Message{
			ID: msg.id, TaskID: "owner-edge", Sender: "pet", Role: "user", Content: "answer", CreatedAt: f.now.Add(-msg.ago),
		}, "main", nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	// A channel can display "pet" as its sender. The actual inbox origin
	// decides whether the message counts against the pet's cooldown.
	if _, _, _, err := f.database.EnqueueOwnerMessage(f.ctx, domain.Message{
		ID: "impersonation", TaskID: "other-edge", Sender: "pet", Role: "user", Content: "other text", CreatedAt: f.now,
	}, "main", nil); err != nil {
		t.Fatal(err)
	}
	f.lines(domain.Task{ID: "other-edge"}, stallPatch("closed", "other", "waiting", "Former"), stallPatch("next", "other", "waiting", "Ops"))
	f.lines(domain.Task{ID: "other-edge"}, stallPatch("closed", "other", "closed", "Former"))
	assistant, err := f.database.EnsureOwnerAssistant(f.ctx, f.now)
	if err != nil {
		t.Fatal(err)
	}
	for _, canView := range []bool{false, true} {
		if err := f.database.UpdateOwnerPetPermissions(f.ctx, assistant.ID, canView, false, false, true, false, false, false, false, f.now); err != nil {
			t.Fatal(err)
		}
		state, err := f.service.PetWorkState(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, row := range state.StuckTasks {
			ids = append(ids, row.ID)
		}
		if !slices.Equal(ids, []string{"other-edge", "old-questions", "owner-edge"}) || len(state.StalledTasks) != 1 || state.StalledTasks[0].ID != "stalled" {
			t.Fatalf("stuck=%v stalled=%+v", ids, state.StalledTasks)
		}
		if !state.HistoryTruncated || !strings.Contains(state.StuckTasksNote, "last_pet_message_minutes") {
			t.Fatalf("budget or rule missing: truncated=%v, note=%q", state.HistoryTruncated, state.StuckTasksNote)
		}
		other, legacy, owner := state.StuckTasks[0], state.StuckTasks[1], state.StuckTasks[2]
		if other.StuckOn != "other" || other.WaitingMinutes != 120 || !slices.Equal(other.Who, []string{"QA", "Ops"}) ||
			len(other.Lines) != 2 || other.LastPetMessageMinutes != nil || !slices.Equal(other.Questions, []string{"private question"}) {
			t.Fatalf("other=%+v", other)
		}
		if owner.StuckOn != "owner" || legacy.StuckOn != "owner" || owner.WaitingMinutes != 30 || owner.Code == "" {
			t.Fatalf("owner=%+v legacy=%+v", owner, legacy)
		}
		if !canView {
			payload, err := json.Marshal(owner)
			var fields map[string]any
			if err != nil || json.Unmarshal(payload, &fields) != nil || len(fields) != 4 {
				t.Fatalf("private row leaked: %s (%v)", payload, err)
			}
		} else if owner.Title == "" || owner.PendingApprovalID != "owner-decision" || owner.LastPetMessageMinutes == nil ||
			*owner.LastPetMessageMinutes != 0 || owner.Lines[0].ID != "line-1" {
			t.Fatalf("owner action data: %+v", owner)
		}
	}
}

func TestPetStuckTaskReadsAreBatched(t *testing.T) {
	queries := []string{"FROM task_memory WHERE task_id IN", "FROM turns t", "SELECT change_type FROM task_goal_events", "SELECT target,id,status FROM", "source_kind='pet_delegate_message'"}
	var counting atomic.Bool
	var observations [5]atomic.Int32
	store.SetSQLQueryObserverForTest(func(query string) {
		if counting.Load() {
			for i, fragment := range queries {
				if strings.Contains(query, fragment) {
					observations[i].Add(1)
				}
			}
		}
	})
	t.Cleanup(func() { store.SetSQLQueryObserverForTest(nil) })
	f := newPetDeskFixture(t)
	store.SetSQLQueryObserverForTest(nil)
	count := func(tasks int) {
		t.Helper()
		for i := range tasks {
			task := f.task(fmt.Sprintf("batch-%d-%d", tasks, i), domain.TaskWaitingUser, 3*time.Hour)
			f.lifecycleTurn(task, "main", domain.TurnSucceeded, f.now.Add(-2*time.Hour))
			f.lines(task, stallPatch("work", "other", "waiting", "QA"))
			if err := f.database.UpsertPetTaskWatch(f.ctx, task.ID, "manual", f.now); err != nil {
				t.Fatal(err)
			}
		}
		for i := range observations {
			observations[i].Store(0)
		}
		counting.Store(true)
		_, err := f.service.PetWorkStateWithOptions(f.ctx, PetWorkStateOptions{})
		counting.Store(false)
		if err != nil {
			t.Fatal(err)
		}
		for i, fragment := range queries {
			if actual := observations[i].Load(); actual != 1 {
				t.Errorf("%s read %d times after adding %d tasks, want 1", fragment, actual, tasks)
			}
		}
	}
	count(1)
	count(21)
}

func TestPetStuckTasksRetainOldestRowsAndLineIDsUnderBudget(t *testing.T) {
	state := PetWorkState{StuckTasks: make([]PetStuckTask, 0, 24)}
	for i := range 24 {
		item := PetStuckTask{ID: fmt.Sprint(i), Title: strings.Repeat("标题", 120), since: time.Unix(100-int64(i), 0)}
		for line := range 8 {
			item.Lines = append(item.Lines, PetStuckTaskLine{ID: fmt.Sprint(line), Owner: "owner", State: "waiting", Step: strings.Repeat("现状", 100)})
		}
		state.StuckTasks = append(state.StuckTasks, item)
	}
	state.StuckTasks = oldestPetStuckTasks(state.StuckTasks)
	state.fitDefaultBudget(petWorkStateDefaultBudgetBytes)
	raw, err := json.Marshal(state)
	if err != nil || len(raw) > petWorkStateDefaultBudgetBytes || !state.StuckTaskDetailsTruncated ||
		len(state.StuckTasks) != 20 || state.StuckTasks[0].ID != "23" || state.StuckTasks[19].ID != "4" {
		t.Fatalf("retained %d rows in %d bytes, err=%v", len(state.StuckTasks), len(raw), err)
	}
	for _, row := range state.StuckTasks {
		if len(row.Lines) != 8 || row.Lines[7].ID != "7" {
			t.Fatalf("line identity missing for %s", row.ID)
		}
	}
}

func TestPetDelegateAnswersSettingsAndRules(t *testing.T) {
	f := newPetDeskFixture(t)
	task := f.task("wait-owner", domain.TaskWaitingUser, time.Hour)
	f.lifecycleTurn(task, "main", domain.TurnSucceeded, f.now.Add(-time.Hour))
	f.lines(task, stallPatch("choice", "owner", "waiting", ""))
	if err := f.database.UpsertPetTaskWatch(f.ctx, task.ID, "manual", f.now); err != nil {
		t.Fatal(err)
	}
	initial, err := f.service.PetPermissions(f.ctx)
	if err != nil || !initial.DelegateAnswers {
		t.Fatalf("default permission=%+v err=%v", initial, err)
	}
	for _, english := range []bool{false, true} {
		for _, permissions := range []struct{ answer, message bool }{{true, true}, {false, true}, {true, false}} {
			view, err := f.service.UpdateOwnerPetSettings(f.ctx, PetSettingsInput{
				Actions: []string{"walk"}, AllowDelegateAnswers: &permissions.answer, AllowMessageTasks: &permissions.message,
			})
			if err != nil || view.Assistant.PetAllowDelegateAnswers != permissions.answer {
				t.Fatalf("saved setting=%v err=%v", view.Assistant.PetAllowDelegateAnswers, err)
			}
			settings, err := f.database.GeneralSettings(f.ctx)
			if err != nil {
				t.Fatal(err)
			}
			settings.Language = "zh-CN"
			if english {
				settings.Language = domain.LanguageEnglish
			}
			if _, err := f.database.UpdateGeneralSettings(f.ctx, settings); err != nil {
				t.Fatal(err)
			}
			briefing, err := f.service.PetWorkState(f.ctx)
			if err != nil {
				t.Fatal(err)
			}
			wake := petWakeActionContract(english, view.Assistant)
			rules := briefing.StuckTasksNote
			if rules == "" || !strings.Contains(wake, rules) {
				t.Fatalf("work state and wakes disagree: %q", rules)
			}
			for _, key := range []string{"owner_decision", "pending_approval_id", "recommended", "stalled_tasks", "stuck_tasks"} {
				if !strings.Contains(rules, key) {
					t.Fatalf("rule missing %s: %q", key, rules)
				}
			}
			// The 60-minute message cooldown only matters when the pet may message.
			if got := strings.Contains(rules, "60"); got != permissions.message {
				t.Fatalf("message cooldown wording=%t, message permission=%t: %q", got, permissions.message, rules)
			}
			// Scheduling no longer reads the reply, so no wording asks for a prefix.
			if strings.Contains(wake, "NOOP") || !strings.Contains(wake, "recheck") || !strings.Contains(wake, "hand_back") {
				t.Fatalf("wake contract still depends on the reply or lacks recheck/hand_back: %q", wake)
			}
			if got := strings.Contains(rules, "aha_send_task_message") && strings.Contains(rules, "【宠物代答】"); got != (permissions.answer && permissions.message) {
				t.Fatalf("unexpected ability to answer: %q", rules)
			}
			if got := strings.Contains(rules, "发一句继续") || strings.Contains(rules, "send a short message to continue"); got != permissions.message {
				t.Fatalf("unexpected ability to nudge: %q", rules)
			}
			if got := strings.Contains(rules, "line_title") && strings.Contains(rules, "line_id"); got != permissions.message {
				t.Fatalf("unexpected directions to identify a stalled workstream: %q", rules)
			}
			petPermissions, err := f.service.PetMCPTool(f.ctx, "aha_pet_permissions", nil)
			if err != nil || !strings.Contains(petPermissions, fmt.Sprintf(`"delegate_answers":%t`, permissions.answer)) {
				t.Fatalf("MCP permissions=%s err=%v", petPermissions, err)
			}
		}
	}
}

func TestPetApprovalRecommendedOption(t *testing.T) {
	f := newPetDeskFixture(t)
	for _, tc := range []struct {
		payload string
		valid   bool
	}{
		{`{}`, true}, {`{"options":["A","B"]}`, true}, {`{"options":["A"],"recommended":""}`, true},
		{`{"options":["B"],"recommended":"B"}`, true}, {`{"options":["A"],"recommended":"B"}`, false},
		{`{"recommended":"B"}`, false}, {`{"options":["B"],"recommended":2}`, false},
	} {
		args := fmt.Sprintf(`{"kind":"owner_decision","title":"Which plan","summary":"Please choose","payload":%s}`, tc.payload)
		raw, err := f.service.PetMCPTool(f.ctx, "pet_request_approval", json.RawMessage(args))
		if (err == nil) != tc.valid || (err != nil && !strings.Contains(err.Error(), "recommended")) {
			t.Fatalf("payload %s valid=%v, got %s/%v", tc.payload, tc.valid, raw, err)
		}
	}
	approval, err := f.service.CreatePetApproval(f.ctx, PetApprovalInput{
		Kind: "owner_decision", Title: "Choose", Summary: "Plan B", Payload: `{"options":[" B ","A"],"recommended":" B "}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	oldRecommendations := f.service.petDeskApprovalRecommendations(f.ctx, PetDesk{NeedsOwner: []PetDeskNeed{
		{ApprovalID: approval.ID, ApprovalKind: "owner_decision"},
	}}, nil)
	if oldRecommendations[approval.ID] != " B " {
		t.Fatalf("older recommendation=%+v", oldRecommendations)
	}
	resolved, err := f.service.ResolvePetApproval(f.ctx, approval.ID, "approve", " B ")
	if err != nil || resolved.DecisionReason != " B " {
		t.Fatalf("resolved=%+v err=%v", resolved, err)
	}
}

func TestPetNextWorkWakeAndFreeTimeUseSavedAnswerSetting(t *testing.T) {
	f := newPetTaskFixture(t)
	f.createPetDraft(t, "intro")
	if _, err := f.service.StartTask(f.ctx, petTaskID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.SubmitMessage(f.ctx, petTaskID, "lead-in"); err != nil {
		t.Fatal(err)
	}
	waitForTask(t, f.database, petTaskID, domain.TaskWaitingUser)
	settings := PetSettingsInput{
		Enabled: true, ChatModelID: f.model.ID, Actions: []string{"walk"},
		AllowMessageTasks: boolPointer(true), AllowDelegateAnswers: boolPointer(false),
	}
	save := func() {
		t.Helper()
		if _, err := f.service.UpdateOwnerPetSettings(f.ctx, settings); err != nil {
			t.Fatal(err)
		}
	}
	read := func(label string, freeTime bool) string {
		t.Helper()
		if _, err := f.service.submitPetWakeWithMode(f.ctx, label, freeTime, domain.PetWake{Kind: domain.PetWakeAutonomous}); err != nil {
			t.Fatal(err)
		}
		waitForTask(t, f.database, petTaskID, domain.TaskWaitingUser)
		messages, err := f.database.ListMessages(f.ctx, petTaskID)
		if err != nil {
			t.Fatal(err)
		}
		for _, msg := range messages {
			if strings.HasPrefix(msg.Content, label) {
				return msg.Content
			}
		}
		t.Fatalf("wake %q not stored", label)
		return ""
	}
	save()
	disabled := read("switch off", false)
	if strings.Contains(disabled, "【宠物代答】") || !strings.Contains(disabled, "owner_decision") {
		t.Fatalf("work wake after disabling: %q", disabled)
	}
	settings.AllowDelegateAnswers = boolPointer(true)
	save()
	enabled := read("switch on", false)
	if !strings.Contains(enabled, "【宠物代答】") || strings.Count(enabled, "aha_pet_work_state") != 1 {
		t.Fatalf("work wake after enabling: %q", enabled)
	}
	if free := read("free time", true); free != "free time" {
		t.Fatalf("free-time wake acquired work instructions: %q", free)
	}
}

// The pet's list has to agree with the desk on two cases the lines alone do
// not settle: a question written after every line closed, and a Task whose
// review is still running.
func TestPetStuckTasksFollowTheDeskOnClosedLinesAndReviews(t *testing.T) {
	f := newPetDeskFixture(t)
	newTask := func(id string) domain.Task {
		task := f.task(id, domain.TaskWaitingUser, 4*time.Hour)
		f.lifecycleTurn(task, "main", domain.TurnSucceeded, f.now.Add(-time.Hour))
		if err := f.database.UpsertPetTaskWatch(f.ctx, task.ID, "manual", f.now); err != nil {
			t.Fatal(err)
		}
		return task
	}
	closedAsk := newTask("closed-ask")
	f.card(closedAsk.ID, "waiting", nil, []string{"keep the old endpoint?"}, f.now)
	f.lines(closedAsk, stallPatch("done", "self", "open", ""))
	f.lines(closedAsk, stallPatch("done", "self", "closed", ""))
	closedQuiet := newTask("closed-quiet")
	f.lines(closedQuiet, stallPatch("done", "self", "open", ""))
	f.lines(closedQuiet, stallPatch("done", "self", "closed", ""))
	reviewed := newTask("reviewed")
	f.lines(reviewed, stallPatch("ask", "owner", "waiting", ""))
	review := f.task("review-task", domain.TaskActive, time.Minute)
	if err := f.database.CreatePetCodeReviewLink(f.ctx, review.ID, reviewed.ID); err != nil {
		t.Fatal(err)
	}

	// The pet reads how the task itself means to get unstuck.
	planned := newTask("planned")
	ask := stallPatch("ask", "owner", "waiting", "")
	plan := "Pick a rollout window; I will ship the same day"
	ask.Plan = &plan
	f.lines(planned, ask)

	state, err := f.service.PetWorkStateWithOptions(f.ctx, PetWorkStateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, task := range state.StuckTasks {
		got[task.ID] = task.StuckOn
		if task.ID == planned.ID && (len(task.Lines) != 1 || task.Lines[0].Plan != plan) {
			t.Fatalf("stuck task lines = %+v, want the line's plan", task.Lines)
		}
	}
	if len(got) != 2 || got[closedAsk.ID] != "owner" || got[planned.ID] != "owner" {
		t.Fatalf("stuck tasks = %v, want %s and %s waiting for the owner", got, closedAsk.ID, planned.ID)
	}
	for _, task := range state.StalledTasks {
		if task.ID == closedAsk.ID || task.ID == reviewed.ID {
			t.Fatalf("task %s is both stalled and accounted for elsewhere", task.ID)
		}
	}
}
