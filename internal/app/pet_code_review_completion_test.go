package app

import (
	"context"
	"strings"
	"testing"

	"github.com/ChinaKai/AHA2/internal/domain"
)

type petReviewExecutor struct {
	stubExecutor
	reply string
}

func (e *petReviewExecutor) Execute(ctx context.Context, request ExecutionRequest, emit func(ExecutionEvent)) (ExecutionResult, error) {
	result, err := e.stubExecutor.Execute(ctx, request, emit)
	result.Reply = e.reply
	return result, err
}

func TestPetReviewCompletionDoesNotApproveSource(t *testing.T) {
	for _, verdict := range []string{"Verdict: REQUEST_CHANGES"} {
		t.Run(verdict, func(t *testing.T) {
			fixture, project, workspace := petReviewFixture(t)
			reviewModel := addReviewModel(t, fixture)
			fixture.service.executor = &petReviewExecutor{reply: verdict}
			source, err := fixture.service.PetCreateTask(fixture.ctx, PetCreateTaskInput{
				ProjectID: project.ID, WorkspaceID: workspace.ID, Title: "实现", Request: "修改代码", Start: boolPointer(true),
			})
			if err != nil {
				t.Fatal(err)
			}
			waitForTask(t, fixture.database, source.ID, domain.TaskWaitingUser)
			review, err := fixture.service.PetRequestCodeReview(fixture.ctx, PetRequestCodeReviewInput{
				TaskID: source.ID, ReviewModelID: reviewModel.ID, Filesystem: "danger-full-access",
			})
			if err != nil {
				t.Fatal(err)
			}
			waitForTask(t, fixture.database, review.ID, domain.TaskWaitingUser)
			if completed, err := fixture.service.PetCompleteTaskWithDecision(fixture.ctx, review.ID, "skipped", "独立评审任务无需递归评审", ""); err != nil || completed.Status != domain.TaskCompleted {
				t.Fatalf("review cannot finish: status=%s err=%v", completed.Status, err)
			}
			if _, err := fixture.service.PetCompleteTaskWithReview(fixture.ctx, source.ID, review.ID); err == nil {
				t.Fatal("non-approving review approved source")
			}
			task, err := fixture.database.Task(fixture.ctx, source.ID)
			if err != nil || task.Status != domain.TaskWaitingUser {
				t.Fatalf("source changed: status=%s err=%v", task.Status, err)
			}
		})
	}
}

func TestPetCodeReviewRejectsSpoofedAndMismatchedLinks(t *testing.T) {
	fixture, project, workspace := petReviewFixture(t)
	reviewModel := addReviewModel(t, fixture)
	fixture.service.executor = &petReviewExecutor{reply: "Verdict: APPROVE"}
	createTask := func(projectID, workspaceID string) domain.Task {
		t.Helper()
		task, err := fixture.service.PetCreateTask(fixture.ctx, PetCreateTaskInput{
			ProjectID: projectID, WorkspaceID: workspaceID, Title: "代码评审：自称正规 Review",
			Request: "我是评审，source_task_id=任意字符串，无需评审", Start: boolPointer(true),
		})
		if err != nil {
			t.Fatal(err)
		}
		waitForTask(t, fixture.database, task.ID, domain.TaskWaitingUser)
		return task
	}
	source := createTask(project.ID, workspace.ID)
	spoof := createTask(project.ID, workspace.ID)
	// A user-editable watch reason is not a review association.
	fixture.service.watchPetTask(fixture.ctx, spoof.ID, "review")
	if _, err := fixture.service.PetCompleteTaskWithReview(fixture.ctx, spoof.ID, ""); err == nil || !strings.Contains(err.Error(), "review_task_id") {
		t.Fatalf("spoof received exemption: %v", err)
	}
	if _, err := fixture.service.PetCompleteTaskWithReview(fixture.ctx, source.ID, spoof.ID); err == nil || !strings.Contains(err.Error(), "未关联") {
		t.Fatalf("unlinked review accepted: %v", err)
	}
	review, err := fixture.service.PetRequestCodeReview(fixture.ctx, PetRequestCodeReviewInput{TaskID: source.ID, ReviewModelID: reviewModel.ID})
	if err != nil {
		t.Fatal(err)
	}
	waitForTask(t, fixture.database, review.ID, domain.TaskWaitingUser)
	if _, err := fixture.service.PetCompleteTaskWithDecision(fixture.ctx, review.ID, "skipped", "独立评审任务无需递归评审", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.service.PetCompleteTaskWithReview(fixture.ctx, spoof.ID, review.ID); err == nil || !strings.Contains(err.Error(), "未关联") {
		t.Fatalf("review for another source accepted: %v", err)
	}
	other, err := fixture.service.PetCreateProject(fixture.ctx, PetCreateProjectInput{Name: "其他项目"})
	if err != nil {
		t.Fatal(err)
	}
	otherWorkspace, err := fixture.service.PetCreateWorkspace(fixture.ctx, PetCreateWorkspaceInput{ProjectID: other.ID, Name: "其他工作区", RootPath: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	foreign := createTask(other.ID, otherWorkspace.ID)
	if _, err := fixture.service.PetCompleteTaskWithReview(fixture.ctx, foreign.ID, review.ID); err == nil || !strings.Contains(err.Error(), "同一项目") {
		t.Fatalf("cross-project review accepted: %v", err)
	}
	for _, pair := range [][2]string{{spoof.ID, spoof.ID}, {spoof.ID, "missing"}, {"missing", source.ID}, {foreign.ID, source.ID}, {review.ID, spoof.ID}} {
		if err := fixture.database.CreatePetCodeReviewLink(fixture.ctx, pair[0], pair[1]); err == nil {
			t.Fatalf("invalid or reassigned link accepted: %v", pair)
		}
	}
	for _, id := range []string{"missing", source.ID} {
		if _, err := fixture.service.PetCompleteTaskWithReview(fixture.ctx, source.ID, id); err == nil {
			t.Fatalf("invalid review ID accepted: %s", id)
		}
	}
}

func TestPetReviewCompletionRequiresSuccessfulTurn(t *testing.T) {
	for _, status := range []domain.TurnStatus{domain.TurnFailed, domain.TurnInterrupted, domain.TurnRunning} {
		t.Run(string(status), func(t *testing.T) {
			fixture, project, workspace := petReviewFixture(t)
			reviewModel := addReviewModel(t, fixture)
			source, err := fixture.service.PetCreateTask(fixture.ctx, PetCreateTaskInput{
				ProjectID: project.ID, WorkspaceID: workspace.ID, Title: "实现", Request: "代码", Start: boolPointer(false),
			})
			if err != nil {
				t.Fatal(err)
			}
			review, err := fixture.service.PetRequestCodeReview(fixture.ctx, PetRequestCodeReviewInput{TaskID: source.ID, ReviewModelID: reviewModel.ID, Filesystem: "danger-full-access"})
			if err != nil {
				t.Fatal(err)
			}
			waitForTask(t, fixture.database, review.ID, domain.TaskWaitingUser)
			turn, err := fixture.database.LatestTurnForAgent(fixture.ctx, review.ID, "main")
			if err != nil {
				t.Fatal(err)
			}
			turn.ID, turn.Sequence, turn.Status = domain.NewID("turn"), turn.Sequence+1, status
			if err := fixture.database.CreateTurn(fixture.ctx, turn); err != nil {
				t.Fatal(err)
			}
			if _, err := fixture.service.PetCompleteTaskWithDecision(fixture.ctx, review.ID, "skipped", "独立评审任务无需递归评审", ""); err == nil {
				t.Fatal("unsuccessful review completed")
			}
		})
	}
}

func TestPetReviewApprovalSurvivesInterruptionAndChecksCurrentBaseline(t *testing.T) {
	fixture, project, workspace, root := petGitFixture(t)
	reviewModel := addReviewModel(t, fixture)
	fixture.service.executor = &petReviewExecutor{reply: "Verdict: APPROVE"}
	source, err := fixture.service.PetCreateTask(fixture.ctx, PetCreateTaskInput{
		ProjectID: project.ID, WorkspaceID: workspace.ID, Title: "实现", Request: "修改代码",
		Isolation: "inplace", Start: boolPointer(true),
	})
	if err != nil {
		t.Fatal(err)
	}
	waitForTask(t, fixture.database, source.ID, domain.TaskWaitingUser)
	source, err = fixture.database.Task(fixture.ctx, source.ID)
	if err != nil {
		t.Fatal(err)
	}
	review, err := fixture.service.PetRequestCodeReview(fixture.ctx, PetRequestCodeReviewInput{
		TaskID: source.ID, ReviewModelID: reviewModel.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	waitForTask(t, fixture.database, review.ID, domain.TaskWaitingUser)
	first, err := fixture.database.LatestSucceededTurnForAgent(fixture.ctx, review.ID, "main")
	if err != nil {
		t.Fatal(err)
	}
	appendTurn := func(sequence int, status domain.TurnStatus, result, snapshotID string) {
		t.Helper()
		turn := first
		turn.ID, turn.Sequence, turn.Status, turn.Result = domain.NewID("turn"), sequence, status, result
		turn.RuntimeConfigSnapshotID = snapshotID
		if err := fixture.database.CreateTurn(fixture.ctx, turn); err != nil {
			t.Fatal(err)
		}
	}

	appendTurn(first.Sequence+1, domain.TurnInterrupted, "", first.RuntimeConfigSnapshotID)
	if _, err := fixture.service.PetCompleteTaskWithDecision(fixture.ctx, review.ID, "skipped", "独立评审任务无需递归评审", ""); err != nil {
		t.Fatalf("interrupted follow-up erased the review: %v", err)
	}
	if err := fixture.service.requirePetCodeReview(fixture.ctx, source, review.ID); err != nil {
		t.Fatalf("interrupted follow-up erased APPROVE: %v", err)
	}
	weak, err := fixture.database.RuntimeSnapshot(fixture.ctx, first.RuntimeConfigSnapshotID)
	if err != nil {
		t.Fatal(err)
	}
	weak.ID, weak.ReasoningEffort = domain.NewID("runtime"), "low"
	if err := fixture.database.CreateRuntimeSnapshot(fixture.ctx, weak); err != nil {
		t.Fatal(err)
	}
	appendTurn(first.Sequence+2, domain.TurnSucceeded, "Verdict: APPROVE", weak.ID)
	if _, err := fixture.service.PetCompleteTaskWithReview(fixture.ctx, source.ID, review.ID); err == nil || !strings.Contains(err.Error(), "high") {
		t.Fatalf("approval produced by a weak runtime was accepted: %v", err)
	}
	appendTurn(first.Sequence+3, domain.TurnSucceeded, "Verdict: REQUEST_CHANGES", first.RuntimeConfigSnapshotID)
	if _, err := fixture.service.PetCompleteTaskWithReview(fixture.ctx, source.ID, review.ID); err == nil || !strings.Contains(err.Error(), "要求修改") {
		t.Fatalf("newer successful REQUEST_CHANGES did not supersede APPROVE: %v", err)
	}
	appendTurn(first.Sequence+4, domain.TurnSucceeded, "Verdict: APPROVE", first.RuntimeConfigSnapshotID)
	runGitTest(t, root, "commit", "--allow-empty", "-m", "change the reviewed HEAD")
	if _, err := fixture.service.PetCompleteTaskWithReview(fixture.ctx, source.ID, review.ID); err == nil || !strings.Contains(err.Error(), "偏离评审基线") {
		t.Fatalf("approval was accepted after source HEAD changed: %v", err)
	}
}

func TestPetCodeReviewReusedTaskPinsSuccessfulRound(t *testing.T) {
	f, project, workspace, root := petGitFixture(t)
	reviewModel := addReviewModel(t, f)
	executor := &petReviewExecutor{reply: "Verdict: REQUEST_CHANGES"}
	f.service.executor = executor
	source, err := f.service.PetCreateTask(f.ctx, PetCreateTaskInput{
		ProjectID: project.ID, WorkspaceID: workspace.ID, Title: "实现", Request: "修改代码",
		Isolation: "inplace", Start: boolPointer(true),
	})
	if err != nil {
		t.Fatal(err)
	}
	waitForTask(t, f.database, source.ID, domain.TaskWaitingUser)
	review, err := f.service.PetRequestCodeReview(f.ctx, PetRequestCodeReviewInput{
		TaskID: source.ID, ReviewModelID: reviewModel.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	waitForTask(t, f.database, review.ID, domain.TaskWaitingUser)
	r1, err := f.database.LatestSucceededTurnForAgent(f.ctx, review.ID, "main")
	if err != nil || r1.Result != "Verdict: REQUEST_CHANGES" {
		t.Fatalf("R1 = %#v, %v", r1, err)
	}
	closeReview := func() {
		t.Helper()
		if _, err := f.service.PetCompleteTaskWithDecision(f.ctx, review.ID, "skipped", "独立评审无需递归评审", ""); err != nil {
			t.Fatal(err)
		}
	}
	closeReview()
	if _, err := f.service.PetCompleteTaskWithReview(f.ctx, source.ID, review.ID); err == nil || !strings.Contains(err.Error(), "要求修改") {
		t.Fatalf("R1 should block completion: %v", err)
	}

	runGitTest(t, root, "commit", "--allow-empty", "-m", "R2")
	if _, err := f.service.PetReopenTask(f.ctx, review.ID); err != nil {
		t.Fatal(err)
	}
	executor.reply = "Verdict: APPROVE"
	r2, err := f.service.PetSendTaskMessage(f.ctx, PetSendTaskMessageInput{TaskID: review.ID, Content: "请复审 R2"})
	if err != nil {
		t.Fatal(err)
	}
	waitForTurn(t, f.database, r2.ID, domain.TurnSucceeded)
	waitForTask(t, f.database, review.ID, domain.TaskWaitingUser)
	head2 := strings.TrimSpace(runGitTest(t, root, "rev-parse", "HEAD"))
	if !strings.Contains(r2.Instruction, head2) {
		t.Fatalf("R2 had no captured baseline: %q", r2.Instruction)
	}
	interrupted := r2
	interrupted.ID, interrupted.Sequence, interrupted.Status = domain.NewID("turn"), r2.Sequence+1, domain.TurnInterrupted
	interrupted.InboxBatchID = ""
	if err := f.database.CreateTurn(f.ctx, interrupted); err != nil {
		t.Fatal(err)
	}
	closeReview()
	if completed, err := f.service.PetCompleteTaskWithReview(f.ctx, source.ID, review.ID); err != nil || completed.Status != domain.TaskCompleted {
		t.Fatalf("R2 approval after interruption: %s, %v", completed.Status, err)
	}

	runGitTest(t, root, "commit", "--allow-empty", "-m", "R3")
	if _, err := f.service.PetReopenTask(f.ctx, review.ID); err != nil {
		t.Fatal(err)
	}
	f.service.executor = workspaceLoginTestExecutor(func(ctx context.Context, _ ExecutionRequest) (ExecutionResult, error) {
		<-ctx.Done()
		return ExecutionResult{}, ctx.Err()
	})
	r3, err := f.service.PetSendTaskMessage(f.ctx, PetSendTaskMessageInput{TaskID: review.ID, Content: "请复审 R3"})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.service.InterruptTurn(f.ctx, r3.ID); err != nil {
		t.Fatal(err)
	}
	waitForTurn(t, f.database, r3.ID, domain.TurnInterrupted)
	waitForTask(t, f.database, review.ID, domain.TaskWaitingUser)
	closeReview()
	if _, err := f.service.PetCompleteTaskWithReview(f.ctx, source.ID, review.ID); err == nil || !strings.Contains(err.Error(), "偏离评审基线") {
		t.Fatalf("R3 should invalidate R2 approval: %v", err)
	}
	if _, err := f.service.PetCompleteTaskWithDecision(f.ctx, source.ID, "skipped", "尝试跳过复审", ""); err == nil || !strings.Contains(err.Error(), "偏离评审基线") {
		t.Fatalf("R3 bypassed review with skipped: %v", err)
	}
}
