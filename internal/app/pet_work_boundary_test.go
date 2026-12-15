package app

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/secrets"
	"github.com/ChinaKai/AHA2/internal/store"
)

// Pause a real failed round on either side of the listener's Task/Turn read.
// Do not let the retry finish until the pet receives the failure.
func TestPetWorkFailureKeepsOriginAcrossRetry(t *testing.T) {
	for _, stage := range []string{"status-origin", "status-snapshot"} {
		for _, reopen := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/reopen=%t", stage, reopen), func(t *testing.T) {
				f, ex := newPetWorkPollFixture(t)
				task := petWorkWatchedTask(t, f, "retry")
				before := f.turnCount(t)
				gate := petWorkHoldStage(t, f, stage, 1)
				f.service.StartPetTaskNotifications()
				failed := petWorkRunAndFail(t, f, ex, task)
				gate.wait(t, 0)
				f.service.StopPetTaskNotifications()
				if reopen {
					if err := f.service.ReopenTask(f.ctx, task.ID); err != nil {
						t.Fatal(err)
					}
				}
				release := make(chan struct{})
				defer close(release)
				started := make(chan string, 1)
				ex.next.Store(&petWorkTestReply{started: started, release: release, text: "retried"})
				next, err := f.service.SubmitMessage(f.ctx, task.ID, "Try again")
				if err != nil {
					t.Fatal(err)
				}
				if id := petWorkStarted(t, started, "retry"); id != next.ID {
					t.Fatal(id)
				}
				wait := petWorkNoteTurn(t, f, ex, "Investigated.", nil)
				gate.let(0)
				wait()
				if f.turnCount(t) != before+1 || petWorkPromptsWith(ex, "状态变为 failed", "turn_id="+failed.ID, "deploy exploded") != 1 || petWorkPromptsWith(ex, "状态变为 failed", "turn_id="+next.ID) != 0 {
					t.Errorf("failure did not report original Turn %s and error exactly once (retry %s)", failed.ID, next.ID)
				}
				var listed string
				if err := petWorkRaw(t, f).QueryRowContext(f.ctx, "SELECT items_json FROM pet_work_wakes WHERE wake_kind=?", domain.PetWakeTaskStatus).Scan(&listed); err != nil || listed != "[]" {
					t.Fatalf("failure bound an item across snapshots: %s (%v)", listed, err)
				}
			})
		}
	}
}

func petWorkRefollow(t *testing.T, f *petDeskFixture, task domain.Task, complete bool) {
	t.Helper()
	if _, err := f.service.SetPetTaskWatchIgnored(f.ctx, task.ID, true); err != nil {
		t.Fatal(err)
	}
	if complete {
		if err := f.service.CompleteTask(f.ctx, task.ID); err != nil {
			t.Fatal(err)
		}
	} else if err := f.database.UpdateTaskStatus(f.ctx, task.ID, domain.TaskWaitingUser, domain.TaskCancelled, timeString(f.service.now()), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.FollowPetTask(f.ctx, task.ID); err != nil {
		t.Fatal(err)
	}
}

// Close the SQLite pools as well as the service, retaining only the
// fixture's executor, clock and local secret store.
func petWorkRestartAfterNote(t *testing.T, f *petDeskFixture, ex *petWorkTestExecutor) {
	t.Helper()
	if err := f.service.Shutdown(f.ctx); err != nil {
		t.Fatal(err)
	}
	if err := f.database.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(f.ctx, f.databasePath)
	if err != nil {
		t.Fatal(err)
	}
	svc := NewService(db, f.service.secrets.(*secrets.FileStore), ex)
	svc.now = f.service.now
	f.service, f.database = svc, db
	t.Cleanup(func() { _ = svc.Shutdown(f.ctx); _ = db.Close() })
}

func TestPetWorkUnlistedReopenBoundary(t *testing.T) {
	for _, variant := range []string{"old-poll", "first-poll", "write-fault"} {
		t.Run(variant, func(t *testing.T) {
			f, ex := newPetWorkPollFixture(t)
			advance := petWorkClock(f)
			task := petWorkWatchedTask(t, f, "reopen")
			key := "task:" + task.ID
			if variant != "first-poll" {
				petWorkWake(t, f, ex, "v1", "Asked.")
			}
			advance(time.Minute)
			f.service.StartPetTaskNotifications()
			var slow *petWorkPausedInspection
			if variant != "write-fault" {
				f.card(task.ID, "New question", nil, []string{"A, B or C?"}, f.now)
				slow = petWorkPauseInspection(t, f, "read", "slow")
			}
			petWorkRefollow(t, f, task, true)
			db := petWorkRaw(t, f)
			if variant == "write-fault" {
				if _, err := db.Exec(`CREATE TRIGGER block_change BEFORE UPDATE OF changed_seq ON pet_work_items WHEN NEW.changed_seq>OLD.changed_seq BEGIN SELECT RAISE(ABORT,'injected occurrence failure'); END`); err != nil {
					t.Fatal(err)
				}
			}
			before := f.turnCount(t)
			wait := petWorkNoteTurn(t, f, ex, "Read the note.", nil)
			if err := f.service.ReopenTask(f.ctx, task.ID); err != nil {
				t.Fatal(err)
			}
			wait()
			if petWorkPromptsWith(ex, "状态变为 waiting_user", "turn_id=") != 1 || f.turnCount(t) != before+1 || petWorkPromptsWith(ex, "状态变为 waiting_user", "key="+key) != 0 {
				t.Fatal("expected one unlisted reopen")
			}
			if variant == "write-fault" {
				if _, err := db.Exec("DROP TRIGGER block_change"); err != nil {
					t.Fatal(err)
				}
			} else {
				release := make(chan struct{})
				started := make(chan string, 1)
				ex.next.Store(&petWorkTestReply{started: started, release: release, text: "Wait a week."})
				if err := slow.finish(t); err != nil {
					close(release)
					t.Fatal(err)
				}
				if f.turnCount(t) > before+1 {
					petWorkStarted(t, started, "old poll")
					if _, err := f.service.RecheckPetWork(f.ctx, key, 7*24*60); err == nil {
						t.Error("old poll deferred the reopen for seven days")
					}
				}
				close(release)
				waitPetWorkIdle(t, f)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			petWorkRestartAfterNote(t, f, ex)
			if item := petWorkItem(t, f, key); item.Confirmed() || item.NextCheckSource == store.PetWorkNextCheckAgent {
				t.Errorf("old wake survived as a confirmation: %+v", item)
			}
			advance(12 * time.Hour)
			if variant == "write-fault" {
				advance(48 * time.Hour)
			}
			after := f.turnCount(t)
			prompt := petWorkWake(t, f, ex, "owed", "Reviewed.")
			if !strings.Contains(prompt, "key="+key) || f.turnCount(t) != after+1 || !petWorkItem(t, f, key).Confirmed() {
				t.Fatal("missing review after unlisted reopen")
			}
			petWorkSilent(t, f, "once")
		})
	}
}

func TestPetWorkPriorApprovalCannotHoldRetry(t *testing.T) {
	for _, held := range []bool{false, true} {
		t.Run(fmt.Sprint(held), func(t *testing.T) {
			f, ex := newPetWorkPollFixture(t)
			advance := petWorkClock(f)
			task := petWorkWatchedTask(t, f, "approval")
			key := "task:" + task.ID
			petWorkWake(t, f, ex, "first", "Asked.")
			if held {
				if err := f.database.CreatePetApproval(f.ctx, domain.PetApproval{ID: "pending", Kind: "owner_decision", Title: "Pick", Status: petApprovalPending, Payload: fmt.Sprintf(`{"task_id":%q}`, task.ID), CreatedAt: f.now}); err != nil {
					t.Fatal(err)
				}
				petWorkSilent(t, f, "held")
				if petWorkItem(t, f, key).HoldFingerprint == "" {
					t.Fatal("missing old approval baseline")
				}
			}
			advance(time.Minute)
			f.service.StartPetTaskNotifications()
			petWorkRefollow(t, f, task, false)
			before := f.turnCount(t)
			wait := petWorkNoteTurn(t, f, ex, "", errors.New("model failed"))
			if err := f.service.ReopenTask(f.ctx, task.ID); err != nil {
				t.Fatal(err)
			}
			wait()
			failed := petWorkItem(t, f, key)
			if failed.Failures != 1 || failed.Fingerprint != failed.HandledFingerprint || f.turnCount(t) != before+1 {
				t.Fatalf("missing failed reopen: %+v", failed)
			}
			petWorkRestartAfterNote(t, f, ex)
			advance(failed.RetryAt.Sub(f.now) + time.Second)
			prompt := petWorkWake(t, f, ex, "retry", "Handled.")
			if !strings.Contains(prompt, "key="+key) || held && !strings.Contains(prompt, petWorkHoldText(false, petWorkHoldApproval)) || f.turnCount(t) != before+2 || !petWorkItem(t, f, key).Confirmed() {
				t.Fatal("retry failed")
			}
			petWorkSilent(t, f, "done")
		})
	}
}
