package app

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

func TestTaskStuckOnPrecedence(t *testing.T) {
	self := domain.TaskLine{Owner: "self", State: "open"}
	waiting := domain.TaskLine{Owner: "self", State: "waiting", Blocker: "Waiting for a device"}
	blocked := domain.TaskLine{Owner: "self", State: "blocked", Blocker: "The device is offline"}
	owner := domain.TaskLine{Owner: "owner", State: "blocked"}
	qa := domain.TaskLine{Owner: "other", State: "waiting", Who: "QA"}
	ops := domain.TaskLine{Owner: "other", State: "open", Who: "Operations"}
	closed := domain.TaskLine{Owner: "owner", State: "closed"}
	for _, test := range []struct {
		name  string
		lines []domain.TaskLine
		on    string
		who   []string
	}{
		{"self wins after other and owner", []domain.TaskLine{qa, owner, self}, "self", nil},
		{"owner wins over other and blocked self", []domain.TaskLine{qa, waiting, owner, ops}, "owner", nil},
		{"other collects distinct names", []domain.TaskLine{waiting, closed, qa, qa, ops}, "other", []string{"QA", "Operations"}},
		{"all closed", []domain.TaskLine{closed}, "none", nil},
		{"only waiting self", []domain.TaskLine{waiting}, "none", nil},
		{"only blocked self", []domain.TaskLine{blocked}, "none", nil},
		{"no recorded lines", nil, "unknown", nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := taskStuckOn(test.lines)
			if got.on != test.on || !slices.Equal(got.who, test.who) || (test.on == "self" && got.self != self) {
				t.Fatalf("got %+v, want %s/%v", got, test.on, test.who)
			}
		})
	}
}

func TestTaskStallSelfLines(t *testing.T) {
	now := time.Date(2026, 11, 28, 14, 0, 0, 0, time.UTC)
	task := domain.Task{ID: "task", Status: domain.TaskWaitingUser}
	turn := store.MainTurnBrief{Status: string(domain.TurnSucceeded), FinishedAt: now.Add(-20 * time.Minute)}
	for _, test := range []struct {
		name, state, blocker string
		stalled              bool
	}{
		{"open", domain.TaskLineOpen, "recorded but still open", true},
		{"waiting without blocker", domain.TaskLineWaiting, "", true},
		{"waiting with blocker", domain.TaskLineWaiting, "Waiting for QA", false},
		{"blocked without blocker", domain.TaskLineBlocked, "", true},
		{"blocked with whitespace", domain.TaskLineBlocked, " \t ", true},
		{"blocked with blocker", domain.TaskLineBlocked, "Waiting for the lab", false},
		{"closed", domain.TaskLineClosed, "", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			line := domain.TaskLine{ID: "verify", Title: "Verify the payload", Step: "Run the test", Owner: domain.TaskLineOwnerSelf, State: test.state, Blocker: test.blocker}
			wait := taskStuckOn([]domain.TaskLine{line})
			row, stalled := taskStall(task, store.TaskStateCard{}, wait, turn, "", now, false, false, false)
			if (wait.on == taskStuckSelf) != test.stalled || stalled != test.stalled {
				t.Fatalf("self line classification=%q stalled=%t, want stalled=%t", wait.on, stalled, test.stalled)
			}
			if stalled && (row.LineID != line.ID || row.LineTitle != line.Title || row.Detail != line.Step) {
				t.Fatalf("stalled row lost workstream details: %+v", row)
			}
		})
	}
}

func TestPetDeskAndWorkStateShareStalledSelfLines(t *testing.T) {
	f := newPetDeskFixture(t)
	allow := true
	if _, err := f.service.UpdateOwnerPetSettings(f.ctx, PetSettingsInput{
		Enabled: true, ChatModelID: f.model.ID, Actions: []string{"walk"}, IdleMinutes: 5,
		QuietStart: 22, QuietEnd: 8, HourlyLimit: 2, AllowViewTasks: &allow, AllowMessageTasks: &allow,
	}); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct{ id, state, blocker string }{
		{"waiting", domain.TaskLineWaiting, ""},
		{"blocked", domain.TaskLineBlocked, ""},
		{"waiting-on-qa", domain.TaskLineWaiting, "Waiting for QA"},
		{"blocked-on-device", domain.TaskLineBlocked, "Waiting for a device"},
	} {
		task := f.task(test.id, domain.TaskWaitingUser, time.Hour)
		line := stallPatch("line-"+test.id, domain.TaskLineOwnerSelf, test.state, "")
		line.Blocker = &test.blocker
		f.lifecycleTurn(task, "main", domain.TurnSucceeded, f.now.Add(-20*time.Minute))
		f.lines(task, line)
		if err := f.database.UpsertPetTaskWatch(f.ctx, task.ID, "manual", f.now); err != nil {
			t.Fatal(err)
		}
	}
	desk := f.desk()
	work, err := f.service.PetWorkState(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if desk.StalledTotal != 2 || desk.ProgressCounts.Stalled != 2 || len(desk.Stalled) != 2 || len(work.StalledTasks) != 2 {
		t.Fatalf("desk stalled=%d progress stalled=%d, work_state=%+v", desk.StalledTotal, desk.ProgressCounts.Stalled, work.StalledTasks)
	}
	deskByID := map[string]PetDeskStalledTask{}
	for _, row := range desk.Stalled {
		deskByID[row.TaskID] = row
	}
	for _, row := range work.StalledTasks {
		shown := deskByID[row.ID]
		if shown.LineID != "line-"+row.ID || row.LineID != shown.LineID || row.LineTitle != shown.LineTitle || shown.LineTitle == "" {
			t.Fatalf("work_state row %+v disagrees with desk row %+v", row, shown)
		}
	}
	for _, field := range []string{"line_title", "line_id", "last_pet_message_minutes"} {
		if !strings.Contains(work.StalledTasksNote, field) {
			t.Fatalf("nudge instructions omit %q: %s", field, work.StalledTasksNote)
		}
	}
}

func (f *petDeskFixture) lifecycleTurn(task domain.Task, agent string, status domain.TurnStatus, finished time.Time) {
	f.t.Helper()
	f.sequence++
	id := fmt.Sprintf("lifecycle-%d", f.sequence)
	message := domain.Message{ID: id, TaskID: task.ID, Role: "user", Sender: "owner", Content: "go", CreatedAt: finished}
	if err := f.database.AddMessage(f.ctx, message); err != nil {
		f.t.Fatal(err)
	}
	turn := domain.Turn{ID: id, TaskID: task.ID, AgentID: agent, Sequence: f.sequence,
		InputMessageID: id, Status: status, RuntimeConfigSnapshotID: task.RuntimeConfigSnapshotID,
		StartedAt: finished.Add(-time.Minute), FinishedAt: finished}
	if !status.Terminal() {
		turn.FinishedAt = time.Time{}
	}
	if err := f.database.CreateTurn(f.ctx, turn); err != nil {
		f.t.Fatal(err)
	}
}

func stallPatch(id, owner, state, who string) domain.TaskLinePatch {
	title, step, blocker := "Check "+id, "Step "+id, "Blocker "+id
	return domain.TaskLinePatch{ID: id, Title: &title, Owner: &owner, State: &state, Who: &who, Step: &step, Blocker: &blocker}
}

func (f *petDeskFixture) lines(task domain.Task, patches ...domain.TaskLinePatch) {
	f.t.Helper()
	turn, _ := f.database.LatestTurnForAgent(f.ctx, task.ID, "main")
	if err := f.database.UpdateTaskMemory(f.ctx, task.ID, turn, f.now, patches,
		func(*domain.TaskMemory) (*domain.TaskGoalChange, error) { return nil, nil }); err != nil {
		f.t.Fatal(err)
	}
}

func TestPetDeskStalledAndLineClassification(t *testing.T) {
	f := newPetDeskFixture(t)
	old := f.now.Add(-20 * time.Minute)
	self := stallPatch("self", "self", "open", "")
	owner := stallPatch("owner", "owner", "waiting", "")
	other := stallPatch("other", "other", "blocked", "QA")
	newTask := func(id string, status domain.TaskStatus, turn domain.TurnStatus, at time.Time, patches ...domain.TaskLinePatch) domain.Task {
		task := f.task(id, status, time.Hour)
		if turn != "" {
			f.lifecycleTurn(task, "main", turn, at)
		}
		if len(patches) != 0 {
			f.lines(task, patches...)
		}
		return task
	}
	stalled := newTask("stalled", domain.TaskWaitingUser, domain.TurnSucceeded, old, owner, self)
	edge := newTask("edge", domain.TaskWaitingUser, domain.TurnSucceeded, f.now.Add(-15*time.Minute), self)
	pastEdge := newTask("past-edge", domain.TaskWaitingUser, domain.TurnSucceeded, f.now.Add(-15*time.Minute-time.Nanosecond), self)
	needsOwner := newTask("owner", domain.TaskWaitingUser, domain.TurnSucceeded, old, owner, other)
	f.card(needsOwner.ID, "status", nil, []string{"old question"}, old)
	waitOther := newTask("other", domain.TaskWaitingUser, domain.TurnSucceeded, old, other, stallPatch("ops", "other", "waiting", "Operations"))
	none := newTask("none", domain.TaskWaitingUser, domain.TurnSucceeded, old, stallPatch("paused", "self", "blocked", ""))
	legacyStall := newTask("legacy-stall", domain.TaskWaitingUser, domain.TurnSucceeded, old.Add(-time.Hour))
	f.card(legacyStall.ID, "", []string{"next action"}, nil, old)
	legacyLater := newTask("legacy-later", domain.TaskWaitingUser, domain.TurnSucceeded, old)
	legacyAsk := newTask("legacy-ask", domain.TaskWaitingUser, domain.TurnSucceeded, old)
	f.card(legacyAsk.ID, "", []string{"plan"}, []string{"decision"}, old)
	failedTurn := newTask("legacy-failed-turn", domain.TaskWaitingUser, domain.TurnInterrupted, old)
	f.card(failedTurn.ID, "", []string{"plan"}, nil, old)
	noTurn := newTask("never-ran", domain.TaskWaitingUser, "", old, self)
	failedTask := newTask("failed-task", domain.TaskFailed, domain.TurnSucceeded, old, self)
	approved := newTask("approval", domain.TaskWaitingUser, domain.TurnSucceeded, old, self)
	executing := newTask("executing", domain.TaskWaitingUser, domain.TurnSucceeded, old, self)
	underReview := newTask("reviewed", domain.TaskWaitingUser, domain.TurnSucceeded, old, self)
	review := f.task("review", domain.TaskActive, time.Minute)
	if err := f.database.CreatePetCodeReviewLink(f.ctx, review.ID, underReview.ID); err != nil {
		t.Fatal(err)
	}
	ignored := newTask("ignored", domain.TaskWaitingUser, domain.TurnSucceeded, old, self)
	if err := f.database.IgnorePetTaskWatch(f.ctx, ignored.ID, "ignore-only", old); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct{ taskID, status string }{{approved.ID, "pending"}, {executing.ID, "executing"}} {
		if err := f.database.CreatePetApproval(f.ctx, domain.PetApproval{
			ID: "approval-" + test.taskID, Kind: "external_channel_send", Title: test.taskID, Status: test.status,
			Payload: fmt.Sprintf(`{"task_id":%q}`, test.taskID), CreatedAt: old,
		}); err != nil {
			t.Fatal(err)
		}
	}
	desk := f.desk()
	if len(desk.Stalled) != 3 || desk.Stalled[0].TaskID != legacyStall.ID || desk.Stalled[0].Detail != "next action" ||
		desk.Stalled[0].LineID != "" || desk.Stalled[1].TaskID != stalled.ID || desk.Stalled[1].LineID != "self" ||
		desk.Stalled[1].Detail != "Step self" || desk.Stalled[2].TaskID != pastEdge.ID || desk.StalledTotal != 3 {
		t.Fatalf("stalled = %+v", desk.Stalled)
	}
	later := map[string]PetDeskNeed{}
	needs := map[string]PetDeskNeed{}
	waiting := map[string]PetDeskWait{}
	for _, row := range desk.Later {
		later[row.TaskID] = row
	}
	for _, row := range desk.NeedsOwner {
		needs[row.TaskID] = row
	}
	for _, row := range desk.WaitingOthers {
		waiting[row.TaskID] = row
	}
	for id, expected := range map[string]string{edge.ID: "self", none.ID: "none", legacyLater.ID: "unknown", noTurn.ID: "none", executing.ID: "self"} {
		if got := later[id]; got.Kind != PetDeskLaterNextStep || got.StuckOn != expected {
			t.Fatalf("later %s = %+v", id, got)
		}
	}
	if got := needs[needsOwner.ID]; got.Kind != PetDeskNeedQuestion || got.StuckOn != "owner" ||
		len(got.Lines) != 1 || got.Lines[0].ID != "owner" || !slices.Equal(got.Questions, []string{"old question"}) {
		t.Fatalf("owner's lines = %+v", got)
	}
	if needs[legacyAsk.ID].StuckOn != "unknown" || needs[legacyAsk.ID].Kind != PetDeskNeedQuestion ||
		needs[failedTurn.ID].Kind != PetDeskNeedStopped || needs[failedTask.ID].Kind != PetDeskNeedFailed ||
		needs[approved.ID].Kind != PetDeskNeedApproval || waiting[underReview.ID].Kind != PetDeskWaitReview {
		t.Fatalf("existing priorities changed: needs=%+v waiting=%+v", needs, waiting)
	}
	if got := waiting[waitOther.ID]; got.Kind != PetDeskWaitLine || got.On != "QA、Operations" ||
		len(got.Lines) != 2 || got.Lines[1].Who != "Operations" || !got.Since.Equal(waitOther.UpdatedAt) {
		t.Fatalf("waiting lines = %+v", got)
	}
	for _, id := range []string{ignored.ID, stalled.ID, legacyStall.ID, pastEdge.ID} {
		if later[id].TaskID != "" || waiting[id].TaskID != "" || needs[id].TaskID != "" {
			t.Fatalf("task %s also appeared in another desk list", id)
		}
	}
}

func TestPetDeskRecentActivityScopeAndLimits(t *testing.T) {
	f := newPetDeskFixture(t)
	edge := f.task("edge", domain.TaskCompleted, 7*24*time.Hour)
	tooOld := f.task("too-old", domain.TaskCancelled, 7*24*time.Hour+time.Nanosecond)
	openEdge := f.task("open-edge", domain.TaskWaitingUser, 7*24*time.Hour)
	openTooOld := f.task("open-too-old", domain.TaskWaitingUser, 7*24*time.Hour+time.Nanosecond)
	openRecently := f.task("open-recently", domain.TaskWaitingUser, 8*24*time.Hour)
	recentTurn := f.now.Add(-2 * time.Minute)
	f.lifecycleTurn(openRecently, "main", domain.TurnSucceeded, recentTurn)
	draft := f.task("draft", domain.TaskDraft, time.Minute)
	ignored := f.task("ignored", domain.TaskWaitingUser, time.Minute)
	if err := f.database.IgnorePetTaskWatch(f.ctx, ignored.ID, "ignore-only", f.now); err != nil {
		t.Fatal(err)
	}
	// Latest activity uses any finished Turn, even behind a newer running Turn.
	closedRecently := f.task("closed-recently", domain.TaskCancelled, 8*24*time.Hour)
	stamp := f.now.Truncate(time.Second).Add(-time.Second)
	f.lifecycleTurn(closedRecently, "main", domain.TurnSucceeded, stamp)
	f.lifecycleTurn(closedRecently, "sub-001", domain.TurnSucceeded, stamp.Add(time.Nanosecond))
	f.lifecycleTurn(closedRecently, "main", domain.TurnRunning, f.now)
	watched := f.task("watched", domain.TaskActive, time.Minute)
	if err := f.database.UpsertPetTaskWatch(f.ctx, watched.ID, "manual", f.now); err != nil {
		t.Fatal(err)
	}

	ordinaryProject, ordinaryWorkspace := f.project, f.workspace
	f.project.ID, f.project.ProjectType = "system-project", "system"
	f.workspace.ID, f.workspace.ProjectID = "system-workspace", f.project.ID
	if err := f.database.CreateProject(f.ctx, f.project); err != nil {
		t.Fatal(err)
	}
	if err := f.database.CreateWorkspace(f.ctx, f.workspace); err != nil {
		t.Fatal(err)
	}
	systemHidden := f.task("system-hidden", domain.TaskWaitingUser, time.Second)
	systemWatched := f.task("system-watched", domain.TaskWaitingUser, 10*time.Minute)
	if err := f.database.UpsertPetTaskWatch(f.ctx, systemWatched.ID, "manual", f.now); err != nil {
		t.Fatal(err)
	}
	f.project, f.workspace = ordinaryProject, ordinaryWorkspace

	desk := f.desk()
	want := []string{closedRecently.ID, watched.ID, ignored.ID, openRecently.ID, systemWatched.ID, openEdge.ID, edge.ID}
	var got []string
	for _, item := range desk.Recent {
		got = append(got, item.TaskID)
	}
	if !slices.Equal(got, want) || desk.RecentTotal != len(want) || !desk.Recent[0].LastActive.Equal(stamp.Add(time.Nanosecond)) ||
		!desk.Recent[3].LastActive.Equal(recentTurn) || !desk.Recent[5].LastActive.Equal(f.now.Add(-petDeskRecentWindow)) ||
		desk.Recent[0].Watched || !desk.Recent[1].Watched || !desk.Recent[4].Watched ||
		desk.Recent[2].State != domain.PetWatchIgnored || !desk.Recent[2].Ignored || desk.Recent[2].Watched {
		t.Fatalf("recent got %v want %v; excluded %v; rows %+v", got, want, []string{tooOld.ID, openTooOld.ID, draft.ID, systemHidden.ID}, desk.Recent)
	}
	for i := range 34 {
		task := f.task(fmt.Sprintf("old-%02d", i), domain.TaskWaitingUser, time.Duration(90+i)*time.Minute)
		f.lifecycleTurn(task, "main", domain.TurnSucceeded, f.now.Add(-time.Duration(90+i)*time.Minute))
		f.card(task.ID, "", []string{"next"}, nil, f.now)
	}
	desk = f.desk()
	if desk.RecentTotal != 41 || len(desk.Recent) != 30 || desk.StalledTotal != 34 || len(desk.Stalled) != 30 ||
		desk.Stalled[0].TaskID != "old-33" || desk.Stalled[29].TaskID != "old-04" {
		t.Fatalf("recent %d/%d, stalled %d/%d, first/last=%+v/%+v", len(desk.Recent), desk.RecentTotal,
			len(desk.Stalled), desk.StalledTotal, desk.Stalled[0], desk.Stalled[29])
	}
}

func TestPetWorkStateStalledPermissionAndBudget(t *testing.T) {
	f := newPetDeskFixture(t)
	old := f.now.Add(-35 * time.Minute)
	const private = "private-qa"
	for _, id := range []string{private, "pet-created", "untracked", "ignored", "has-review"} {
		task := f.task(id, domain.TaskWaitingUser, time.Hour)
		f.lifecycleTurn(task, "main", domain.TurnSucceeded, old)
		f.lines(task, stallPatch(id, "self", "open", ""))
		switch id {
		case private, "has-review":
			if err := f.database.UpsertPetTaskWatch(f.ctx, task.ID, "manual", f.now); err != nil {
				t.Fatal(err)
			}
		case "ignored":
			if err := f.database.IgnorePetTaskWatch(f.ctx, task.ID, "ignore-only", f.now); err != nil {
				t.Fatal(err)
			}
		case "pet-created":
			if err := f.database.AppendPetEvent(f.ctx, domain.PetEvent{ID: "created", At: old, Actor: "pet", Kind: "task_created", Detail: task.ID}); err != nil {
				t.Fatal(err)
			}
		}
	}
	review := f.task("active-review", domain.TaskActive, time.Minute)
	if err := f.database.CreatePetCodeReviewLink(f.ctx, review.ID, "has-review"); err != nil {
		t.Fatal(err)
	}
	// Force the default budget to discard real history. The large approvals
	// target other objects and do not affect which Tasks qualify as stalled.
	for i := range 8 {
		if err := f.database.CreatePetApproval(f.ctx, domain.PetApproval{
			ID: fmt.Sprintf("history-%d", i), Kind: "external_channel_send", Status: "approved",
			Summary: strings.Repeat("内容", 2000), Payload: "{}", CreatedAt: old.Add(time.Duration(i) * time.Second),
		}); err != nil {
			t.Fatal(err)
		}
	}
	for _, canView := range []bool{false, true} {
		if _, err := f.service.UpdateOwnerPetSettings(f.ctx, PetSettingsInput{
			Enabled: true, ChatModelID: f.model.ID, Actions: []string{"walk"}, IdleMinutes: 5,
			QuietStart: 22, QuietEnd: 8, HourlyLimit: 2, AllowViewTasks: &canView,
		}); err != nil {
			t.Fatal(err)
		}
		state, err := f.service.PetWorkState(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(state.StalledTasks) != 2 || state.StalledTasksNote != petStalledAdvanceRule(false, domain.OwnerAssistant{}) || !state.HistoryTruncated {
			t.Fatalf("stalled=%+v note=%q history_truncated=%v", state.StalledTasks, state.StalledTasksNote, state.HistoryTruncated)
		}
		payload, err := json.Marshal(state)
		if err != nil || len(payload) > petWorkStateDefaultBudgetBytes {
			t.Fatalf("default briefing is %d bytes, err=%v", len(payload), err)
		}
		for _, row := range state.StalledTasks {
			if row.Code == "" || row.IdleMinutes != 35 {
				t.Fatalf("identity and age = %+v", row)
			}
			if row.ID == private && !canView {
				rowJSON, err := json.Marshal(row)
				if err != nil {
					t.Fatal(err)
				}
				var fields map[string]any
				if err := json.Unmarshal(rowJSON, &fields); err != nil || len(fields) != 3 || fields["idle_minutes"] == nil {
					t.Fatalf("private stalled row leaked: %s (%v)", rowJSON, err)
				}
				continue
			}
			if row.LineID != row.ID || row.LineTitle != "Check "+row.ID || row.Detail != "Step "+row.ID || row.Title == "" {
				t.Fatalf("visible stalled row lacks details: %+v", row)
			}
		}
	}
}

func TestTaskLifecycleWaitingSummary(t *testing.T) {
	f := newPetDeskFixture(t)
	old := f.now.Add(-30 * time.Minute)
	task := f.task("waiting-summary", domain.TaskWaitingUser, time.Hour)
	f.lifecycleTurn(task, "main", domain.TurnSucceeded, old)
	f.lines(task, stallPatch("lab", "other", "waiting", "Lab team"))
	read := func() TaskLifecycle {
		t.Helper()
		view, err := f.service.TaskLifecycle(f.ctx, task)
		if err != nil {
			t.Fatal(err)
		}
		return view
	}
	if now := read().Now; now.StuckOn != "other" || !slices.Equal(now.StuckWho, []string{"Lab team"}) || !now.IdleSince.IsZero() {
		t.Fatalf("waiting for others = %+v", now)
	}
	f.lines(task, stallPatch("next", "self", "open", ""))
	if now := read().Now; now.StuckOn != "self" || len(now.StuckWho) != 0 || !now.IdleSince.Equal(old) {
		t.Fatalf("idle waiting = %+v", now)
	}
	if err := f.database.IgnorePetTaskWatch(f.ctx, task.ID, "ignore-only", f.now); err != nil {
		t.Fatal(err)
	}
	if now := read().Now; now.StuckOn != "self" || !now.IdleSince.IsZero() {
		t.Fatalf("ignored idle = %+v", now)
	}
}

func TestPetDeskOldPendingApprovalKeepsTaskFromStalling(t *testing.T) {
	f := newPetDeskFixture(t)
	task := f.task("older-approval-target", domain.TaskWaitingUser, time.Hour)
	f.lifecycleTurn(task, "main", domain.TurnSucceeded, f.now.Add(-30*time.Minute))
	f.lines(task, stallPatch("next", "self", "open", ""))
	if err := f.database.CreatePetApproval(f.ctx, domain.PetApproval{
		ID: "target-approval", Status: "pending", CreatedAt: f.now.Add(-time.Hour),
		Payload: fmt.Sprintf(`{"task_id": %q}`, task.ID),
	}); err != nil {
		t.Fatal(err)
	}
	for i := range 200 {
		if err := f.database.CreatePetApproval(f.ctx, domain.PetApproval{
			ID: fmt.Sprintf("newer-%03d", i), Status: "pending", Payload: "{}", CreatedAt: f.now,
		}); err != nil {
			t.Fatal(err)
		}
	}
	desk := f.desk()
	if desk.StalledTotal != 0 || desk.NeedsOwnerTotal != 201 || len(desk.NeedsOwner) != 201 {
		t.Fatalf("pending approval was omitted or allowed a stall: stalled=%d needs_owner=%d/%d",
			desk.StalledTotal, len(desk.NeedsOwner), desk.NeedsOwnerTotal)
	}
	if len(desk.Progress) != 1 || desk.Progress[0].Approval == nil || desk.Progress[0].Approval.ID != "target-approval" {
		t.Fatalf("task card missing the oldest approval: %+v", desk.Progress)
	}
}

// The lines only say more than the state card while one of them is still
// open. These are the cases where trusting them alone would hide something
// from the Owner.
func TestPetDeskLinesNeverHideQuestionsOrBrokenRounds(t *testing.T) {
	f := newPetDeskFixture(t)
	old := f.now.Add(-20 * time.Minute)
	closed := stallPatch("done", "self", "closed", "")
	paused := stallPatch("paused", "self", "blocked", "")
	newTask := func(id string, turn domain.TurnStatus, nextSteps, questions []string, patches ...domain.TaskLinePatch) domain.Task {
		task := f.task(id, domain.TaskWaitingUser, time.Hour)
		f.lifecycleTurn(task, "main", turn, old)
		f.card(task.ID, "status "+id, nextSteps, questions, old)
		for _, patch := range patches {
			if *patch.State == domain.TaskLineClosed {
				// A line has to be opened before it can be closed.
				f.lines(task, stallPatch(patch.ID, *patch.Owner, domain.TaskLineOpen, ""))
			}
		}
		f.lines(task, patches...)
		return task
	}
	closedAsk := newTask("closed-ask", domain.TurnSucceeded, []string{"plan"}, []string{"which one?"}, closed)
	closedStall := newTask("closed-stall", domain.TurnSucceeded, []string{strings.Repeat("步", 400)}, nil, closed)
	closedLater := newTask("closed-later", domain.TurnSucceeded, nil, nil, closed)
	pausedNext := newTask("paused-next", domain.TurnSucceeded, []string{"resume later"}, nil, paused)
	pausedAsk := newTask("paused-ask", domain.TurnSucceeded, nil, []string{"unblock?"}, paused)
	brokenSelf := newTask("broken-self", domain.TurnInterrupted, []string{"plan"}, nil, stallPatch("self", "self", "open", ""))
	brokenOther := newTask("broken-other", domain.TurnFailed, nil, nil, stallPatch("lab", "other", "waiting", "Lab"))
	brokenOwner := newTask("broken-owner", domain.TurnInterrupted, nil, nil, stallPatch("ask", "owner", "waiting", ""))

	desk := f.desk()
	needs, later, waiting := map[string]PetDeskNeed{}, map[string]PetDeskNeed{}, map[string]PetDeskWait{}
	for _, row := range desk.NeedsOwner {
		needs[row.TaskID] = row
	}
	for _, row := range desk.Later {
		later[row.TaskID] = row
	}
	for _, row := range desk.WaitingOthers {
		waiting[row.TaskID] = row
	}
	for _, id := range []string{closedAsk.ID, pausedAsk.ID} {
		if got := needs[id]; got.Kind != PetDeskNeedQuestion || got.StuckOn != "none" || len(got.Lines) != 0 || len(got.Questions) != 1 {
			t.Fatalf("a question written beside finished or paused lines must reach the owner: %s = %+v; later = %+v", id, got, later[id])
		}
	}
	if len(desk.Stalled) != 1 || desk.Stalled[0].TaskID != closedStall.ID || desk.Stalled[0].LineID != "" ||
		len([]rune(desk.Stalled[0].Detail)) > petDeskDetailRunes+1 || !desk.Stalled[0].Since.Equal(old) {
		t.Fatalf("a task that closed every line and stopped with a next step is stalled: %+v", desk.Stalled)
	}
	for _, id := range []string{closedLater.ID, pausedNext.ID} {
		if got := later[id]; got.Kind != PetDeskLaterNextStep || got.StuckOn != "none" {
			t.Fatalf("later %s = %+v", id, got)
		}
	}
	for _, id := range []string{brokenSelf.ID, brokenOther.ID} {
		if got := needs[id]; got.Kind != PetDeskNeedStopped || later[id].TaskID != "" || waiting[id].TaskID != "" {
			t.Fatalf("a round that broke off must show as stopped whatever the lines say: %s = %+v", id, got)
		}
	}
	// The interruption remains visible. Its owner line remains available in
	// memory for review, but must not request a decision before reaffirmation.
	if got := needs[brokenOwner.ID]; got.Kind != PetDeskNeedStopped || len(got.Lines) != 0 || len(got.Questions) != 0 {
		t.Fatalf("interrupted line became actionable: %+v", got)
	}
	m, err := TaskMemoryForRead(f.ctx, f.database, brokenOwner, nil)
	if err != nil || len(m.Lines) != 1 || m.Lines[0].ID != "ask" || m.View.Lines["ask"] != domain.MemoryReviewNeeded {
		t.Fatalf("missing previous line: %+v, %v", m, err)
	}
	f.lifecycleTurn(brokenOwner, "main", domain.TurnSucceeded, f.now)
	f.lines(brokenOwner, stallPatch("ask", "owner", "waiting", ""))
	for _, got := range f.desk().NeedsOwner {
		if got.TaskID == brokenOwner.ID && got.Kind == PetDeskNeedQuestion && len(got.Lines) == 1 && got.Lines[0].ID == "ask" {
			return
		}
	}
	t.Fatal("reaffirmed owner line missing")
}

func TestTaskLifecycleClosingEventAndTurnSummary(t *testing.T) {
	f := newPetDeskFixture(t)
	at := f.now.Add(-time.Hour)
	read := func(task domain.Task) TaskLifecycle {
		t.Helper()
		view, err := f.service.TaskLifecycle(f.ctx, task)
		if err != nil {
			t.Fatal(err)
		}
		return view
	}
	last := func(view TaskLifecycle) lifecycleEvent { return view.Timeline[len(view.Timeline)-1] }

	done := f.task("done", domain.TaskCompleted, 2*time.Hour)
	done.CompletedAt = at
	if err := f.database.AddMessage(f.ctx, domain.Message{ID: "closing-input", TaskID: done.ID, Role: "user", Sender: "owner", Content: "go", CreatedAt: at}); err != nil {
		t.Fatal(err)
	}
	if err := f.database.CreateTurn(f.ctx, domain.Turn{
		ID: "closing-turn", TaskID: done.ID, AgentID: "main", Sequence: 1, InputMessageID: "closing-input",
		Status: domain.TurnSucceeded, RuntimeConfigSnapshotID: done.RuntimeConfigSnapshotID, RoundID: "closing-round",
		StartedAt: at.Add(-2 * time.Minute), FinishedAt: at.Add(-time.Minute), Result: "\n\n  结论在第二行\n细节",
	}); err != nil {
		t.Fatal(err)
	}
	view := read(done)
	if event := last(view); event.Kind != "completed" || !event.At.Equal(at) || event.RefID != done.ID {
		t.Fatalf("completed task timeline ends with %+v", event)
	}
	if len(view.Turns) != 1 || view.Turns[0].Summary != "结论在第二行" {
		t.Fatalf("turn summary skips leading blank lines: %+v", view.Turns)
	}

	cancelled := f.task("cancelled", domain.TaskCancelled, 30*time.Minute)
	if event := last(read(cancelled)); event.Kind != "cancelled" || !event.At.Equal(cancelled.UpdatedAt) {
		t.Fatalf("cancelled task timeline ends with %+v", event)
	}
	open := f.task("open", domain.TaskWaitingUser, time.Minute)
	f.lines(open, stallPatch("lab", "other", "waiting", "Lab"))
	var lineEvents int
	for _, event := range read(open).Timeline {
		if event.Kind == "completed" || event.Kind == "cancelled" {
			t.Fatalf("open task has a closing event: %+v", event)
		}
		if (event.Line != nil) != strings.HasPrefix(event.Kind, "line_") {
			t.Fatalf("only line events carry the line: %+v", event)
		}
		if event.Line != nil {
			lineEvents++
			if want := (lifecycleEventLine{Owner: "other", Who: "Lab", State: "waiting", Step: "Step lab", Blocker: "Blocker lab"}); *event.Line != want {
				t.Fatalf("line event carries %+v, want %+v", *event.Line, want)
			}
		}
	}
	if lineEvents != 1 {
		t.Fatalf("line events = %d", lineEvents)
	}
}

func TestPetDeskCardOnlyStallExpiresButAnOpenLineDoesNot(t *testing.T) {
	f := newPetDeskFixture(t)
	week := 7 * 24 * time.Hour
	newTask := func(id string, idle time.Duration, patches ...domain.TaskLinePatch) domain.Task {
		task := f.task(id, domain.TaskWaitingUser, idle)
		f.lifecycleTurn(task, "main", domain.TurnSucceeded, f.now.Add(-idle))
		f.card(task.ID, "", []string{"next " + id}, nil, f.now.Add(-idle))
		if len(patches) != 0 {
			f.lines(task, patches...)
		}
		return task
	}
	inside := newTask("card-week", week)
	dormant := newTask("card-dormant", week+time.Nanosecond)
	closedDormant := newTask("closed-dormant", 30*24*time.Hour, stallPatch("done", "self", "open", ""))
	f.lines(closedDormant, stallPatch("done", "self", "closed", ""))
	named := newTask("line-old", 30*24*time.Hour, stallPatch("go", "self", "open", ""))

	desk := f.desk()
	var stalled []string
	for _, row := range desk.Stalled {
		stalled = append(stalled, row.TaskID)
	}
	if !slices.Equal(stalled, []string{named.ID, inside.ID}) {
		t.Fatalf("stalled = %v, want the old task with an open line and the card-only task inside the window", stalled)
	}
	later := map[string]PetDeskNeed{}
	for _, row := range desk.Later {
		later[row.TaskID] = row
	}
	for _, id := range []string{dormant.ID, closedDormant.ID} {
		if later[id].Kind != PetDeskLaterNextStep {
			t.Fatalf("a dormant card-only task waits for the next message: %s = %+v", id, later[id])
		}
	}
}

func TestStallListsUseLatestGoalEvent(t *testing.T) {
	f := newPetDeskFixture(t)
	finished := f.now.Add(-30 * time.Minute)
	histories := []struct {
		taskID      string
		stop, start string
		line        bool
	}{
		{"legacy-complete", "complete", "reopen", false},
		{"line-pause", "pause", "resume", true},
		{"line-complete", "complete", "revise", true},
		{"legacy-pause", "pause", "set", false},
		{"no-goal-history", "", "", false},
	}
	// Use the same write stamps and lifecycle epoch as memory_update.
	// A line case must stall on the line itself, not on a spare next step.
	writeWork := func(task domain.Task, line bool, end time.Time) {
		t.Helper()
		f.lifecycleTurn(task, "main", domain.TurnSucceeded, end)
		turn, err := f.database.LatestTurnForAgent(f.ctx, task.ID, "main")
		if err != nil {
			t.Fatal(err)
		}
		update := MemoryUpdate{NextSteps: &[]string{"next action"}}
		if line {
			update = MemoryUpdate{Lines: []domain.TaskLinePatch{stallPatch("own-work", "self", "open", "")}}
		}
		at := end.Add(-time.Second)
		if err := f.database.UpdateTaskMemory(f.ctx, task.ID, turn, at, update.Lines, func(m *domain.TaskMemory) (*domain.TaskGoalChange, error) {
			return applyMemoryUpdate(m, turn, at, update)
		}); err != nil {
			t.Fatal(err)
		}
	}
	for _, history := range histories {
		task := f.task(history.taskID, domain.TaskWaitingUser, time.Hour)
		end := finished.Add(-5 * time.Minute)
		if history.stop == "" {
			end = finished
		}
		writeWork(task, history.line, end)
		if err := f.database.UpsertPetTaskWatch(f.ctx, task.ID, "manual", finished); err != nil {
			t.Fatal(err)
		}
		if history.stop == "" {
			// Simulate an imported Task whose goal events were never recorded.
			raw, err := sql.Open("sqlite", f.databasePath+"?_pragma=busy_timeout(5000)")
			if err != nil {
				t.Fatal(err)
			}
			_, err = raw.ExecContext(f.ctx, "DELETE FROM task_goal_events WHERE task_id=?", task.ID)
			raw.Close()
			if err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := f.database.UpdateTaskGoalWithEvent(f.ctx, domain.TaskGoalChange{
			TaskID: task.ID, GoalAfter: task.CurrentGoal, ChangeType: history.stop, Reason: "stop", CreatedAt: finished.Add(-2 * time.Minute),
		}); err != nil {
			t.Fatal(err)
		}
	}
	read := func(stalledIDs []string) {
		t.Helper()
		desk := f.desk()
		state, err := f.service.PetWorkState(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		var deskIDs, petIDs []string
		for _, item := range desk.Stalled {
			deskIDs = append(deskIDs, item.TaskID)
			if !item.Since.Equal(finished) || strings.HasPrefix(item.TaskID, "line-") != (item.LineID == "own-work") {
				t.Errorf("wrong stall source or finish: %+v", item)
			}
		}
		for _, item := range state.StalledTasks {
			petIDs = append(petIDs, item.ID)
			if item.IdleMinutes != 30 {
				t.Errorf("pet idle minutes = %d, want 30", item.IdleMinutes)
			}
		}
		slices.Sort(deskIDs)
		slices.Sort(petIDs)
		slices.Sort(stalledIDs)
		if !slices.Equal(deskIDs, stalledIDs) || desk.StalledTotal != len(stalledIDs) {
			t.Errorf("desk stalled = %v (total %d), want %v", deskIDs, desk.StalledTotal, stalledIDs)
		}
		if !slices.Equal(petIDs, stalledIDs) {
			t.Errorf("pet stalled = %v, want %v", petIDs, stalledIDs)
		}
		for _, id := range []string{"legacy-complete", "line-pause", "line-complete", "legacy-pause", "no-goal-history"} {
			task, err := f.database.Task(f.ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			view, err := f.service.TaskLifecycle(f.ctx, task)
			if err != nil {
				t.Fatal(err)
			}
			wantIdle := time.Time{}
			if slices.Contains(stalledIDs, id) {
				wantIdle = finished
			}
			if !view.Now.IdleSince.Equal(wantIdle) {
				t.Errorf("lifecycle %s idle_since = %v, want %v", id, view.Now.IdleSince, wantIdle)
			}
			inLater := slices.ContainsFunc(desk.Later, func(item PetDeskNeed) bool {
				return item.TaskID == id && item.Kind == PetDeskLaterNextStep
			})
			if inLater == slices.Contains(stalledIDs, id) {
				t.Errorf("desk %s later = %v, expected the opposite of stalled membership", id, inLater)
			}
		}
	}
	// A current line is still suppressed while the goal is paused.
	paused, err := f.database.Task(f.ctx, "line-pause")
	if err != nil {
		t.Fatal(err)
	}
	writeWork(paused, true, finished)
	read([]string{"no-goal-history"})
	for _, history := range histories {
		if history.start == "" {
			continue
		}
		// Sequence, not the event's timestamp, decides which event wins.
		if err := f.database.UpdateTaskGoalWithEvent(f.ctx, domain.TaskGoalChange{
			TaskID: history.taskID, GoalAfter: "New goal " + history.taskID, ChangeType: history.start, Reason: "continue", CreatedAt: finished.Add(-3 * time.Minute),
		}); err != nil {
			t.Fatal(err)
		}
	}
	// Only the renewed line was written after the pause. A system
	// completion/reopen archives prior writes even with a backdated clock.
	read([]string{"line-pause", "no-goal-history"})
	for _, id := range []string{"legacy-complete", "line-complete", "legacy-pause"} {
		task, err := f.database.Task(f.ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		m, err := TaskMemoryForRead(f.ctx, f.database, task, nil)
		if err != nil {
			t.Fatal(err)
		}
		if id == "legacy-complete" && m.View.NextSteps != domain.MemoryHistory ||
			id == "line-complete" && m.View.Lines["own-work"] != domain.MemoryHistory ||
			id == "legacy-pause" && m.View.NextSteps != domain.MemoryReviewNeeded {
			t.Fatalf("%s: old work should not be current: %+v", id, m.View)
		}
		writeWork(task, id == "line-complete", finished)
	}
	read([]string{"legacy-complete", "line-pause", "line-complete", "legacy-pause", "no-goal-history"})
}
