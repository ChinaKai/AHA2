package app

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// A few dozen open follows must not push history out of the default
// briefing: their watched_tasks rows repeat open_tasks, so they are shortened
// (20 follows) or dropped (28 follows) before any history row goes, and the
// open_tasks details stay whole. A follow of a finished Task is only counted
// (watched_finished_tasks), so it takes no room in either regime.
//
// The briefing names the pet workspace's paths seven times, so its size
// follows TMPDIR and t.TempDir's random suffix; a few bytes used to decide the
// regime. One history note is padded so the briefing without follows and
// history always has petWatchedBudgetBaseBytes, and each regime keeps about
// 1 KB on both sides of the budget for any TMPDIR up to about 280
// characters (longer ones stop the test with a clear message).
func TestPetWorkStateTrimsDuplicateWatchedRowsBeforeHistory(t *testing.T) {
	const petWatchedBudgetBaseBytes = 4096
	for _, tc := range []struct {
		follows  int
		titlePad int // runes added to every title, to land in each regime
		omitted  bool
	}{{20, 20, false}, {28, 0, true}} {
		t.Run(fmt.Sprintf("%d_follows", tc.follows), func(t *testing.T) {
			fixture := newPetTaskFixture(t)
			pet := fixture.createPetDraft(t, "宠物")
			now := fixture.createdAt
			baseRaw, err := fixture.service.PetMCPTool(fixture.ctx, "aha_pet_work_state", nil)
			if err != nil {
				t.Fatal(err)
			}
			pad := petWatchedBudgetBaseBytes - len(baseRaw)
			if pad < 0 {
				t.Fatalf("the bare briefing is %d bytes (TMPDIR %d characters), over the fixture's %d", len(baseRaw), len(os.TempDir()), petWatchedBudgetBaseBytes)
			}
			goal := strings.Repeat("目标", 4)
			newTask := func(id, title string, status domain.TaskStatus) {
				t.Helper()
				if err := fixture.database.CreateTask(fixture.ctx, domain.Task{
					ID: id, ProjectID: pet.ProjectID, WorkspaceID: pet.WorkspaceID,
					Title: title, CurrentGoal: goal, Status: status,
					RuntimeConfigSnapshotID: pet.RuntimeConfigSnapshotID, CreatedAt: now, UpdatedAt: now,
				}); err != nil {
					t.Fatal(err)
				}
				if err := fixture.database.UpsertPetTaskWatch(fixture.ctx, id, domain.PetWatchOwnerReason, now); err != nil {
					t.Fatal(err)
				}
			}
			for i := 0; i < tc.follows; i++ {
				newTask(fmt.Sprintf("task-budget-open-%02d", i), fmt.Sprintf("关注中的任务标题 %02d %s", i, strings.Repeat("长", tc.titlePad)), domain.TaskWaitingUser)
			}
			newTask("task-budget-finished", "已完成但仍关注的任务", domain.TaskCompleted)
			for i := 0; i < 8; i++ {
				note := strings.Repeat("想法", 8)
				if i == 7 { // the newest row, the last one history trimming would drop
					note += strings.Repeat("x", pad)
				}
				if err := fixture.database.AppendPetEvent(fixture.ctx, domain.PetEvent{
					ID: domain.NewID("pet_event"), At: now.Add(time.Duration(i) * time.Second),
					Actor: "pet", Kind: "idea_submitted", Detail: fmt.Sprintf("idea-%02d", i),
					Status: note,
				}); err != nil {
					t.Fatal(err)
				}
			}

			expandedRaw, err := fixture.service.PetMCPTool(fixture.ctx, "aha_pet_work_state", json.RawMessage(`{"history_limit":9}`))
			if err != nil {
				t.Fatal(err)
			}
			var expanded PetWorkState
			if err := json.Unmarshal([]byte(expandedRaw), &expanded); err != nil {
				t.Fatal(err)
			}
			raw, err := fixture.service.PetMCPTool(fixture.ctx, "aha_pet_work_state", nil)
			if err != nil {
				t.Fatal(err)
			}
			var state PetWorkState
			if err := json.Unmarshal([]byte(raw), &state); err != nil {
				t.Fatal(err)
			}
			t.Logf("%d follows: compact %d bytes, expanded %d bytes", tc.follows, len(raw), len(expandedRaw))
			// Without trimming, eight history rows and the follow list do not fit.
			if len(expanded.Work) < 8 || len(expanded.WatchedTasks) != tc.follows || len(expandedRaw) <= petWorkStateDefaultBudgetBytes {
				t.Fatalf("fixture does not exceed the budget: work=%d watched=%d size=%d", len(expanded.Work), len(expanded.WatchedTasks), len(expandedRaw))
			}
			if len(raw) > petWorkStateDefaultBudgetBytes {
				t.Fatalf("compact briefing %d bytes > %d", len(raw), petWorkStateDefaultBudgetBytes)
			}
			// Headroom of the regime: with the shortened rows kept, the
			// briefing fits (20 follows) or overflows (28 follows) by a margin
			// no TMPDIR can eat.
			shortened := state
			shortened.WatchedTasks, shortened.WatchedOpenTasksOmitted, shortened.WatchedTasksTruncated = nil, false, true
			for _, task := range state.OpenTasks {
				shortened.WatchedTasks = append(shortened.WatchedTasks, PetWatchedTask{ID: task.ID, WatchSource: task.WatchSource})
			}
			shortenedRaw, err := json.Marshal(shortened)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("bare briefing %d bytes padded by %d; with shortened rows %d bytes", len(baseRaw), pad, len(shortenedRaw))
			const margin = 512
			if tc.omitted && (len(shortenedRaw) < petWorkStateDefaultBudgetBytes+margin || len(raw) > petWorkStateDefaultBudgetBytes-margin) ||
				!tc.omitted && (len(shortenedRaw) > petWorkStateDefaultBudgetBytes-margin || len(expandedRaw) < petWorkStateDefaultBudgetBytes+margin) {
				t.Fatalf("regime margin under %d bytes: compact %d, with shortened rows %d, expanded %d, budget %d",
					margin, len(raw), len(shortenedRaw), len(expandedRaw), petWorkStateDefaultBudgetBytes)
			}
			if state.HistoryTruncated || len(state.Work) != 8 {
				t.Fatalf("history dropped for duplicate follow rows: truncated=%t work=%d", state.HistoryTruncated, len(state.Work))
			}
			if state.OpenTaskDetailsTruncated || state.NotificationsTruncated {
				t.Fatalf("open details truncated=%t notifications truncated=%t", state.OpenTaskDetailsTruncated, state.NotificationsTruncated)
			}
			if len(state.OpenTasks) != tc.follows {
				t.Fatalf("open rows=%d, want %d", len(state.OpenTasks), tc.follows)
			}
			for _, task := range state.OpenTasks {
				if task.Goal != goal || task.Title == "" || task.WatchSource != domain.PetWatchSourceOwner {
					t.Fatalf("open row lost details: %+v", task)
				}
			}
			if state.WatchedOpenTasksOmitted != tc.omitted {
				t.Fatalf("watched_open_tasks_omitted=%t, want %t", state.WatchedOpenTasksOmitted, tc.omitted)
			}
			for _, task := range state.WatchedTasks {
				if !strings.HasPrefix(task.ID, "task-budget-open-") || task.Title != "" || task.Code != "" ||
					task.Status != "" || task.WatchSource != domain.PetWatchSourceOwner {
					t.Fatalf("duplicate watched row not reduced to identity and source: %+v", task)
				}
			}
			if state.WatchedFinishedTasks != 1 || expanded.WatchedFinishedTasks != 1 {
				t.Fatalf("finished follows counted %d (compact) / %d (expanded), want 1", state.WatchedFinishedTasks, expanded.WatchedFinishedTasks)
			}
			wantWatched := tc.follows
			if tc.omitted {
				wantWatched = 0
			}
			if len(state.WatchedTasks) != wantWatched {
				t.Fatalf("watched rows=%d, want %d", len(state.WatchedTasks), wantWatched)
			}
			// The marker says watched rows were shortened; once the shortened
			// rows are dropped, watched_open_tasks_omitted says so instead.
			if state.WatchedTasksTruncated != !tc.omitted {
				t.Fatalf("watched_tasks_truncated=%t, want %t", state.WatchedTasksTruncated, !tc.omitted)
			}
		})
	}
}

// Follows open_tasks does not list are trimmed under watched_tasks_truncated,
// never under open_task_details_truncated, and they keep identity, status
// and source.
func TestPetWorkStateUnlistedWatchedRowsUseTheirOwnMarker(t *testing.T) {
	state := PetWorkState{}
	for i := 0; i < 30; i++ {
		state.WatchedTasks = append(state.WatchedTasks, PetWatchedTask{
			ID: fmt.Sprintf("task-unlisted-%02d", i), Code: fmt.Sprintf("task-%d", i),
			Title: strings.Repeat("未列出", 60), Project: "项目", Status: string(domain.TaskWaitingUser),
			WatchSource: domain.PetWatchSourcePet, Followup: domain.PetFollowupHandedBack,
		})
	}
	state.fitDefaultBudget(6 * 1024)
	if !state.WatchedTasksTruncated || state.OpenTaskDetailsTruncated || state.WatchedOpenTasksOmitted || len(state.WatchedTasks) != 30 {
		t.Fatalf("watched truncated=%t open truncated=%t omitted=%t rows=%d",
			state.WatchedTasksTruncated, state.OpenTaskDetailsTruncated, state.WatchedOpenTasksOmitted, len(state.WatchedTasks))
	}
	for _, task := range state.WatchedTasks {
		if task.Title != "" || task.Project != "" || task.Code == "" || task.Status != string(domain.TaskWaitingUser) ||
			task.WatchSource != domain.PetWatchSourcePet || task.Followup != domain.PetFollowupHandedBack {
			t.Fatalf("unlisted row=%+v", task)
		}
	}
	raw, err := json.Marshal(state)
	if err != nil || len(raw) > 6*1024 {
		t.Fatalf("size=%d err=%v", len(raw), err)
	}
}

// task-1203: follows outlive their Tasks, and the briefing listed every one,
// 303 completed Tasks out of 304 rows (85 KB) with include_turn_results=true,
// where no budget applies. Only follows of unfinished Tasks are listed, with
// their source and creator, on both paths; finished ones (completed or
// cancelled, Owner or pet follows) are only counted. Failed is not finished:
// it can still be retried. Ignored Tasks stay in ignored_tasks.
func TestPetWorkStateWatchedTasksLeaveFinishedFollowsOut(t *testing.T) {
	f := newPetDeskFixture(t)
	setPetDeskViewTasks(t, f, true)
	follow := func(task domain.Task, reason string, at time.Time) {
		t.Helper()
		if err := f.database.UpsertPetTaskWatch(f.ctx, task.ID, reason, at); err != nil {
			t.Fatal(err)
		}
	}
	const finishedCount = 300
	for i := 0; i < finishedCount; i++ {
		status := domain.TaskCompleted
		if i%10 == 0 {
			status = domain.TaskCancelled
		}
		task := f.task(fmt.Sprintf("task-history-%03d", i), status, time.Duration(i+10)*time.Hour)
		reason := domain.PetWatchOwnerReason
		if i%2 == 1 {
			reason = "created"
			f.petCreated(task)
		}
		// Newer follows than the open ones, so ordering cannot hide them.
		follow(task, reason, f.now.Add(time.Duration(i+1)*time.Minute))
	}
	ownerOpen := f.task("open-owner", domain.TaskWaitingUser, 2*time.Hour)
	follow(ownerOpen, domain.PetWatchOwnerReason, f.now)
	petOpen := f.task("open-pet", domain.TaskActive, time.Hour)
	f.petCreated(petOpen)
	follow(petOpen, domain.PetWatchPetReason, f.now)
	petFailed := f.task("open-failed", domain.TaskFailed, 3*time.Hour)
	f.petCreated(petFailed)
	follow(petFailed, "created", f.now)
	ignored := f.task("open-ignored", domain.TaskWaitingUser, time.Hour)
	follow(ignored, domain.PetWatchOwnerReason, f.now)
	if _, err := f.service.SetPetTaskWatchIgnored(f.ctx, ignored.ID, true); err != nil {
		t.Fatal(err)
	}

	for _, args := range []string{`{}`, `{"include_turn_results":true}`} {
		raw, err := f.service.PetMCPToolForTask(f.ctx, petTaskID, "aha_pet_work_state", json.RawMessage(args))
		if err != nil {
			t.Fatal(err)
		}
		var state PetWorkState
		if err := json.Unmarshal([]byte(raw), &state); err != nil {
			t.Fatal(err)
		}
		watched := map[string]PetWatchedTask{}
		for _, task := range state.WatchedTasks {
			watched[task.ID] = task
		}
		if len(state.WatchedTasks) != 3 || state.WatchedFinishedTasks != finishedCount {
			t.Fatalf("%s: watched_tasks=%d rows %v, finished=%d", args, len(state.WatchedTasks), state.WatchedTasks, state.WatchedFinishedTasks)
		}
		for id, want := range map[string]struct {
			source  string
			created bool
			status  domain.TaskStatus
		}{
			ownerOpen.ID: {domain.PetWatchSourceOwner, false, domain.TaskWaitingUser},
			petOpen.ID:   {domain.PetWatchSourcePet, true, domain.TaskActive},
			petFailed.ID: {domain.PetWatchSourcePet, true, domain.TaskFailed},
		} {
			got, ok := watched[id]
			if !ok || got.WatchSource != want.source || got.CreatedByPet != want.created {
				t.Fatalf("%s: watched_tasks[%s]=%+v (listed %t), want source %s created_by_pet %t", args, id, got, ok, want.source, want.created)
			}
			// Rows the budget did not shorten keep the Task's status.
			if got.Status != "" && got.Status != string(want.status) {
				t.Fatalf("%s: watched_tasks[%s] status=%q, want %q", args, id, got.Status, want.status)
			}
		}
		if len(state.IgnoredTasks) != 1 || state.IgnoredTasks[0].ID != ignored.ID {
			t.Fatalf("%s: ignored_tasks=%+v", args, state.IgnoredTasks)
		}
		rows, err := json.Marshal(state.WatchedTasks)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("%s: %d bytes, watched_tasks %d bytes", args, len(raw), len(rows))
		if len(rows) > 2*1024 {
			t.Fatalf("%s: watched_tasks is %d bytes for three follows", args, len(rows))
		}
		if args == `{}` && (len(raw) > petWorkStateDefaultBudgetBytes || state.HistoryTruncated) {
			t.Fatalf("compact briefing %d bytes (budget %d), history truncated=%t", len(raw), petWorkStateDefaultBudgetBytes, state.HistoryTruncated)
		}
	}
}
