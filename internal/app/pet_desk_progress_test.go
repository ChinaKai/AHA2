package app

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func TestPetDeskProgressProjectsLegacyClassifications(t *testing.T) {
	f := newPetDeskFixture(t)
	old := f.now.Add(-21 * time.Minute)
	task := func(id string, status domain.TaskStatus, age time.Duration, turn domain.TurnStatus) domain.Task {
		row := f.task(id, status, age)
		if turn != "" {
			f.lifecycleTurn(row, "main", turn, old)
		}
		return row
	}
	approval := task("approval", domain.TaskWaitingUser, time.Hour, "")
	question := task("question", domain.TaskWaitingUser, time.Hour, "")
	f.card(question.ID, "Working on it", []string{"First step"}, []string{"May I continue?"}, old)
	f.lines(question, stallPatch("finished", "self", "open", ""))
	closed := "closed"
	f.lines(question, domain.TaskLinePatch{ID: "finished", State: &closed})
	stalled := task("stalled", domain.TaskWaitingUser, time.Hour, domain.TurnSucceeded)
	f.lines(stalled, stallPatch("own-work", "self", "open", ""))
	blocked := task("blocked", domain.TaskBlocked, time.Hour, domain.TurnInterrupted)
	failed := task("failed", domain.TaskFailed, time.Hour, domain.TurnFailed)
	stopped := task("stopped", domain.TaskWaitingUser, time.Hour, domain.TurnInterrupted)
	other := task("other", domain.TaskWaitingUser, time.Hour, "")
	patch := stallPatch("qa", "other", "waiting", "Lab")
	plan := "Ask Lab to reserve the next bench"
	patch.Plan = &plan
	f.lines(other, patch)
	reviewed := task("reviewed", domain.TaskWaitingUser, time.Hour, "")
	review := task("review", domain.TaskActive, time.Minute, "")
	if err := f.database.CreatePetCodeReviewLink(f.ctx, review.ID, reviewed.ID); err != nil {
		t.Fatal(err)
	}
	running := task("running", domain.TaskActive, 2*time.Minute, "")
	idle := task("idle", domain.TaskWaitingUser, time.Minute, "")
	archivedIdle := task("idle-old", domain.TaskWaitingUser, 8*24*time.Hour, "")
	watchedIdle := task("idle-watched", domain.TaskWaitingUser, 8*24*time.Hour, "")
	if err := f.database.UpsertPetTaskWatch(f.ctx, watchedIdle.ID, "manual", old); err != nil {
		t.Fatal(err)
	}
	ignored := task("ignored", domain.TaskActive, time.Minute, "")
	if err := f.database.IgnorePetTaskWatch(f.ctx, ignored.ID, "ignore-only", old); err != nil {
		t.Fatal(err)
	}
	completed := task("completed", domain.TaskCompleted, time.Minute, "")
	cancelled := task("cancelled", domain.TaskCancelled, time.Minute, "")
	draft := task("draft", domain.TaskDraft, time.Minute, "")
	ordinary := f.project
	f.project.ID, f.project.ProjectType = "hidden-system", "system"
	if err := f.database.CreateProject(f.ctx, f.project); err != nil {
		t.Fatal(err)
	}
	hidden := task("hidden", domain.TaskActive, time.Minute, "")
	f.project = ordinary
	for _, item := range []domain.PetApproval{
		{ID: "for-task", Title: "Approve test", Kind: "owner_decision", Risk: "medium", Status: "pending", Payload: fmt.Sprintf(`{"task_id":%q}`, approval.ID), CreatedAt: old.Add(-time.Minute)},
		{ID: "standalone", Title: "Clean up", Kind: "delete_workspace", Status: "pending", Payload: "{}", CreatedAt: old},
	} {
		if err := f.database.CreatePetApproval(f.ctx, item); err != nil {
			t.Fatal(err)
		}
	}
	for _, msg := range []domain.ConversationItem{
		{ID: "pet-old", FromAgentID: "pet", RouteKind: "pet_delegate_message", Summary: "Old pet note", CreatedAt: old},
		{ID: "pet-new", FromAgentID: "pet", RouteKind: "pet_delegate_message", Summary: strings.Repeat("等", 201), CreatedAt: old.Add(time.Second)},
		{ID: "spoofed", FromAgentID: "pet", RouteKind: "owner_message", Summary: "Wrong route", CreatedAt: old.Add(2 * time.Second)},
	} {
		msg.TaskID, msg.Category, msg.Kind = other.ID, "chat", "user_message"
		if _, err := f.database.AddConversationItem(f.ctx, msg); err != nil {
			t.Fatal(err)
		}
	}
	desk := f.desk()
	legacy := map[string]string{}
	for _, item := range desk.NeedsOwner {
		state := item.Kind
		if state == "question" || state == "approval" {
			state = "needs_owner"
		}
		legacy[item.TaskID] = state
	}
	for _, item := range desk.WaitingOthers {
		if item.TaskID != "" {
			legacy[item.TaskID] = "waiting_others"
		}
	}
	for _, item := range desk.Running {
		legacy[item.TaskID] = "running"
	}
	for _, item := range desk.Stalled {
		legacy[item.TaskID] = "stalled"
	}
	for _, item := range desk.Later {
		if item.Kind == "next_step" {
			legacy[item.TaskID] = "idle"
		}
	}

	rows := map[string]PetDeskProgress{}
	for _, row := range desk.Progress {
		if legacy[row.TaskID] != row.State || row.Project != f.project.Name {
			t.Errorf("progress row has wrong state/project: %+v, legacy=%q", row, legacy[row.TaskID])
		}
		rows[row.TaskID] = row
	}
	for _, want := range []struct{ id, state string }{
		{approval.ID, "needs_owner"}, {question.ID, "needs_owner"}, {stalled.ID, "stalled"},
		{blocked.ID, "blocked"}, {failed.ID, "failed"}, {stopped.ID, "stopped"},
		{other.ID, "waiting_others"}, {reviewed.ID, "waiting_others"}, {running.ID, "running"}, {review.ID, "running"},
		{idle.ID, "idle"}, {watchedIdle.ID, "idle"},
	} {
		if got := rows[want.id]; got.State != want.state {
			t.Errorf("task %s = %q, want %q", want.id, got.State, want.state)
		}
	}
	for _, exclude := range []domain.Task{archivedIdle, ignored, completed, cancelled, draft, hidden} {
		if _, ok := rows[exclude.ID]; ok {
			t.Errorf("out-of-scope task %s appeared", exclude.ID)
		}
	}
	if got := rows[question.ID]; !got.LinesRecorded || len(got.Lines) != 0 || got.Now != "Working on it" ||
		got.Next != "First step" || !slices.Equal(got.Questions, []string{"May I continue?"}) {
		t.Errorf("question card fields = %+v", got)
	}
	if got := rows[other.ID]; len(got.Lines) != 1 || got.Lines[0].Plan != plan || got.Who != "Lab" ||
		got.PetLastMessage == nil || got.PetLastMessage.ID != "pet-new" || got.PetLastMessage.Text != strings.Repeat("等", 200) {
		t.Errorf("waiting row fields = %+v", got)
	}
	if item := rows[approval.ID].Approval; item == nil || item.ID != "for-task" || item.Title != "Approve test" ||
		rows[reviewed.ID].Who != review.Code || desk.Progress[0].TaskID != approval.ID || desk.Progress[1].TaskID != question.ID {
		t.Errorf("approval/review priority or data: %+v / %+v", desk.Progress, rows[reviewed.ID])
	}
	wantCounts := PetDeskProgressCounts{NeedsOwner: 2, Stalled: 1, Trouble: 3, WaitingOthers: 2, Running: 2, Idle: 2}
	if desk.ProgressTotal != 12 || desk.ProgressCounts != wantCounts {
		t.Errorf("progress totals = %d / %+v, want 12 / %+v", desk.ProgressTotal, desk.ProgressCounts, wantCounts)
	}
	view, err := f.service.TaskLifecycle(f.ctx, other)
	if err != nil {
		t.Fatal(err)
	}
	var messages []string
	for _, event := range view.Timeline {
		if event.Kind == "pet_message" {
			messages = append(messages, event.Detail)
		}
		if event.Kind == "line_opened" && (event.Line == nil || event.Line.Plan != plan) {
			t.Errorf("line event missing plan: %+v", event)
		}
	}
	if len(view.Lines) != 1 || view.Lines[0].Plan != plan || !slices.Equal(messages, []string{"Old pet note", strings.Repeat("等", 200)}) {
		t.Errorf("lifecycle plan/messages = %+v, %v", view.Lines, messages)
	}
}

func TestPetDeskProgressCountsBeforeIndependentLimits(t *testing.T) {
	f := newPetDeskFixture(t)
	for i := range 60 {
		age := time.Duration(i+1) * time.Minute
		task := f.task(fmt.Sprintf("running-%02d", i), domain.TaskActive, age)
		f.card(task.ID, "running", nil, nil, f.now.Add(-age))
	}
	desk := f.desk()
	if len(desk.Running) != 30 || len(desk.Progress) != 50 || desk.ProgressTotal != 60 ||
		desk.ProgressCounts.Running != 60 || desk.Progress[0].TaskID != "running-59" || desk.Progress[49].TaskID != "running-10" {
		t.Fatalf("limits or order: running=%d progress=%d/%d counts=%+v", len(desk.Running), len(desk.Progress), desk.ProgressTotal, desk.ProgressCounts)
	}
}

func TestPetDeskProjectsChannelMentionPreviews(t *testing.T) {
	f := newPetDeskFixture(t)
	task := f.task("mention-target", domain.TaskWaitingUser, time.Minute)
	for _, item := range []domain.PetApproval{
		{ID: "named", Payload: `{"task_id":"mention-target","mention_identity_link_ids":["one"],"mention_display_names":["王小二"]}`},
		{ID: "legacy", Payload: `{"mention_identity_link_ids":["one","two"]}`},
		{ID: "announcement", Payload: `{"mention_none":true}`},
	} {
		item.Title, item.Kind, item.Status, item.CreatedAt = item.ID, "external_channel_send", "pending", f.now
		if err := f.database.CreatePetApproval(f.ctx, item); err != nil {
			t.Fatal(err)
		}
	}
	desk := f.desk()
	got := make(map[string]*PetChannelMentionPreview)
	for _, need := range desk.NeedsOwner {
		got[need.ApprovalID] = need.Mentions
	}
	for id, count := range map[string]int{"named": 1, "legacy": 2, "announcement": 0} {
		if got[id] == nil || got[id].Count != count {
			t.Fatalf("%s preview = %#v, want count %d", id, got[id], count)
		}
	}
	if len(desk.Progress) != 1 || desk.Progress[0].TaskID != task.ID || desk.Progress[0].Approval == nil {
		t.Fatalf("missing attached approval: %+v", desk.Progress)
	}
	preview := desk.Progress[0].Approval.Mentions
	if preview == nil || preview.Count != 1 || !slices.Equal(preview.Names, []string{"王小二"}) {
		t.Fatalf("attached preview = %#v", preview)
	}
}
