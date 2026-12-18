package app

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

// petWorkMessagedTask records a message the pet sent the Task at `at`, so the
// inspection sees the 60-minute message cooldown.
func petWorkMessagedTask(t *testing.T, f *petDeskFixture, task domain.Task, at time.Time) {
	t.Helper()
	if _, err := petWorkRaw(t, f).ExecContext(f.ctx, `
		INSERT INTO agent_inbox(id,task_id,round_id,target_agent_id,source_agent_id,source_kind,source_turn_id,message_id,
			content,payload_json,status,batch_id,created_at,claimed_at,processed_at)
		VALUES(?,?,'','main','pet','pet_delegate_message','','','Any news?','{}','processed','',?,'','')`,
		domain.NewID("inbox"), task.ID, at.UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
}

// petWorkRecheckWake polls into a wake, asks for a recheck of key in minutes
// while the wake runs, lets it finish cleanly and returns its prompt.
func petWorkRecheckWake(t *testing.T, f *petDeskFixture, executor *petWorkTestExecutor, device, key string, minutes int) string {
	t.Helper()
	started, release := make(chan string, 1), make(chan struct{})
	executor.next.Store(&petWorkTestReply{text: "Messaged it already; will look again.", started: started, release: release})
	assertPetWorkPoll(t, f.service, f.ctx, device, false)
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatalf("%s: wake did not start", device)
	}
	out, err := f.service.PetMCPTool(f.ctx, "aha_task_lifecycle", json.RawMessage(fmt.Sprintf(`{"action":"recheck","input":{"item":%q,"minutes":%d}}`, key, minutes)))
	if err != nil || !strings.Contains(out, `"next_check_at"`) {
		close(release)
		t.Fatalf("%s: recheck = %s, %v", device, out, err)
	}
	close(release)
	waitPetWorkIdle(t, f)
	prompts, _ := executor.requestHistory()
	return prompts[len(prompts)-1]
}

// task-1203: the pet saw a waiting Task it had messaged minutes before and
// asked to look again in 10 minutes. The recheck fell due within the hour
// after the message, and the message cooldown kept every later inspection
// silent until the hour was over. A recheck the pet asked for is due at the
// time it chose; the wake still carries the cooldown mark, and once that
// wake settles without a new recheck the item is quiet again.
func TestPetWorkAgentRecheckIsDueDuringTheMessageCooldown(t *testing.T) {
	f, executor := newPetWorkPollFixture(t)
	advance := petWorkClock(f)
	task := petWorkWatchedTask(t, f, "cooling")
	key := "task:" + task.ID
	petWorkMessagedTask(t, f, task, f.now.Add(-4*time.Minute))
	cooldownMark := petWorkHoldText(false, petWorkHoldCooldown)

	prompt := petWorkRecheckWake(t, f, executor, "first", key, 10)
	if !strings.Contains(prompt, "key="+key) || !strings.Contains(prompt, "waiting open") || !strings.Contains(prompt, cooldownMark) {
		t.Fatalf("the first wake is not the waiting-open item under the cooldown:\n%s", prompt)
	}
	item := petWorkItem(t, f, key)
	if item.NextCheckSource != store.PetWorkNextCheckAgent || !item.NextCheckAt.Equal(f.now.Add(10*time.Minute)) ||
		item.Disposition != store.PetWorkDispositionDeferred || !item.Confirmed() || item.HoldFingerprint != "" {
		t.Fatalf("the recheck was not stored as asked: %+v", item)
	}

	advance(time.Minute + 36*time.Second)
	petWorkSilent(t, f, "before-due")
	advance(9*time.Minute + 59*time.Second)
	petWorkSilent(t, f, "just-before-due")
	// 19:11:36 in the report: past the recheck, 15 minutes into the cooldown.
	advance(11*time.Minute + 36*time.Second)
	prompt = petWorkWake(t, f, executor, "due", "Looked again; still waiting on the Owner.")
	if !strings.Contains(prompt, "[到期复查]") || !strings.Contains(prompt, "key="+key) || !strings.Contains(prompt, cooldownMark) {
		t.Fatalf("the due recheck did not wake the pet, marked with the cooldown:\n%s", prompt)
	}
	if item := petWorkItem(t, f, key); item.NextCheckSource == store.PetWorkNextCheckAgent || !item.NextCheckAt.IsZero() {
		t.Fatalf("the settled due wake kept the pet's recheck: %+v", item)
	}

	// Handled without a new recheck: no repeat, inside or after the cooldown.
	for _, at := range []time.Duration{21 * time.Minute, 40 * time.Minute, 70 * time.Minute, 5 * time.Hour} {
		advance(at)
		petWorkSilent(t, f, fmt.Sprintf("after-due-%s", at))
	}
}

// The recheck lives in the database: after a restart the stored time still
// wakes the pet within the cooldown.
func TestPetWorkAgentRecheckDuringTheCooldownSurvivesARestart(t *testing.T) {
	f, executor := newPetWorkPollFixture(t)
	advance := petWorkClock(f)
	task := petWorkWatchedTask(t, f, "restart")
	key := "task:" + task.ID
	petWorkMessagedTask(t, f, task, f.now.Add(-4*time.Minute))
	petWorkRecheckWake(t, f, executor, "first", key, 10)
	petWorkRestartAfterNote(t, f, executor)
	advance(9 * time.Minute)
	petWorkSilent(t, f, "restarted-before-due")
	advance(11 * time.Minute)
	if prompt := petWorkWake(t, f, executor, "restarted-due", "Looked again."); !strings.Contains(prompt, "[到期复查]") || !strings.Contains(prompt, "key="+key) {
		t.Fatalf("the stored recheck did not wake the pet after a restart:\n%s", prompt)
	}
	advance(30 * time.Minute)
	petWorkSilent(t, f, "restarted-after-due")
}

// An item that left the pet's follow-up before its recheck fell due (the Task
// completed, its watch ignored or handed back) does not wake the pet.
func TestPetWorkAgentRecheckDropsItemsThatLeftTheFollowup(t *testing.T) {
	for _, leave := range []string{"complete", "ignore", "hand_back"} {
		t.Run(leave, func(t *testing.T) {
			f, executor := newPetWorkPollFixture(t)
			advance := petWorkClock(f)
			task := petWorkWatchedTask(t, f, "leaves")
			key := "task:" + task.ID
			petWorkMessagedTask(t, f, task, f.now.Add(-4*time.Minute))
			petWorkRecheckWake(t, f, executor, "first", key, 10)
			advance(5 * time.Minute)
			switch leave {
			case "complete":
				if err := f.service.CompleteTask(f.ctx, task.ID); err != nil {
					t.Fatal(err)
				}
			case "ignore":
				if _, err := f.service.SetPetTaskWatchIgnored(f.ctx, task.ID, true); err != nil {
					t.Fatal(err)
				}
			case "hand_back":
				if _, err := f.service.PetMCPTool(f.ctx, "aha_task_lifecycle", json.RawMessage(fmt.Sprintf(`{"action":"hand_back","input":{"task_id":%q}}`, task.ID))); err != nil {
					t.Fatal(err)
				}
			}
			for _, at := range []time.Duration{11 * time.Minute, 21 * time.Minute, 90 * time.Minute} {
				advance(at)
				petWorkSilent(t, f, fmt.Sprintf("%s-%s", leave, at))
			}
		})
	}
}
