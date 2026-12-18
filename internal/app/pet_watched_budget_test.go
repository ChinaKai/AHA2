package app

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// A few dozen open follows must not push history out of the default
// briefing: their watched_tasks rows repeat open_tasks, so they are shortened
// (20 follows) or dropped (30 follows) before any history row goes, and the
// open_tasks details stay whole. A finished follow, listed nowhere else,
// keeps its full row.
func TestPetWorkStateTrimsDuplicateWatchedRowsBeforeHistory(t *testing.T) {
	for _, tc := range []struct {
		follows  int
		titlePad int // runes added to every title, to land in each regime
		omitted  bool
	}{{20, 20, false}, {30, 0, true}} {
		t.Run(fmt.Sprintf("%d_follows", tc.follows), func(t *testing.T) {
			fixture := newPetTaskFixture(t)
			pet := fixture.createPetDraft(t, "宠物")
			now := fixture.createdAt
			goal := strings.Repeat("目标", 10)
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
			const finishedID = "task-budget-finished"
			finishedTitle := "已完成但仍关注的任务"
			newTask(finishedID, finishedTitle, domain.TaskCompleted)
			for i := 0; i < 8; i++ {
				if err := fixture.database.AppendPetEvent(fixture.ctx, domain.PetEvent{
					ID: domain.NewID("pet_event"), At: now.Add(time.Duration(i) * time.Second),
					Actor: "pet", Kind: "idea_submitted", Detail: fmt.Sprintf("idea-%02d", i),
					Status: strings.Repeat("想法", 20),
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
			if len(expanded.Work) < 8 || len(expanded.WatchedTasks) != tc.follows+1 || len(expandedRaw) <= petWorkStateDefaultBudgetBytes {
				t.Fatalf("fixture does not exceed the budget: work=%d watched=%d size=%d", len(expanded.Work), len(expanded.WatchedTasks), len(expandedRaw))
			}
			if len(raw) > petWorkStateDefaultBudgetBytes {
				t.Fatalf("compact briefing %d bytes > %d", len(raw), petWorkStateDefaultBudgetBytes)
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
			finished := 0
			for _, task := range state.WatchedTasks {
				if task.ID == finishedID {
					finished++
					if task.Title != finishedTitle || task.Status != string(domain.TaskCompleted) || task.WatchSource != domain.PetWatchSourceOwner {
						t.Fatalf("finished follow trimmed: %+v", task)
					}
					continue
				}
				if !strings.HasPrefix(task.ID, "task-budget-open-") || task.Title != "" || task.Code != "" ||
					task.Status != "" || task.WatchSource != domain.PetWatchSourceOwner {
					t.Fatalf("duplicate watched row not reduced to identity and source: %+v", task)
				}
			}
			if finished != 1 {
				t.Fatalf("finished follow rows=%d, want 1: %+v", finished, state.WatchedTasks)
			}
			wantWatched := tc.follows + 1
			if tc.omitted {
				wantWatched = 1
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

// Finished follows are trimmed under watched_tasks_truncated, never under
// open_task_details_truncated, and they keep identity, status and source.
func TestPetWorkStateFinishedWatchedRowsUseTheirOwnMarker(t *testing.T) {
	state := PetWorkState{}
	for i := 0; i < 30; i++ {
		state.WatchedTasks = append(state.WatchedTasks, PetWatchedTask{
			ID: fmt.Sprintf("task-finished-%02d", i), Code: fmt.Sprintf("task-%d", i),
			Title: strings.Repeat("已完成", 60), Project: "项目", Status: string(domain.TaskCompleted),
			WatchSource: domain.PetWatchSourcePet, Followup: domain.PetFollowupHandedBack,
		})
	}
	state.fitDefaultBudget(6 * 1024)
	if !state.WatchedTasksTruncated || state.OpenTaskDetailsTruncated || state.WatchedOpenTasksOmitted || len(state.WatchedTasks) != 30 {
		t.Fatalf("watched truncated=%t open truncated=%t omitted=%t rows=%d",
			state.WatchedTasksTruncated, state.OpenTaskDetailsTruncated, state.WatchedOpenTasksOmitted, len(state.WatchedTasks))
	}
	for _, task := range state.WatchedTasks {
		if task.Title != "" || task.Project != "" || task.Code == "" || task.Status != string(domain.TaskCompleted) ||
			task.WatchSource != domain.PetWatchSourcePet || task.Followup != domain.PetFollowupHandedBack {
			t.Fatalf("finished row=%+v", task)
		}
	}
	raw, err := json.Marshal(state)
	if err != nil || len(raw) > 6*1024 {
		t.Fatalf("size=%d err=%v", len(raw), err)
	}
}
