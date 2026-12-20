package app

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/agentapi"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/secrets"
	"github.com/ChinaKai/AHA2/internal/store"
)

type collaborationDuplicateFixture struct {
	database *store.Store
	service  *Service
	task     domain.Task
	round    domain.TaskRound
	turn     domain.Turn
}

func newCollaborationDuplicateFixture(t *testing.T) *collaborationDuplicateFixture {
	t.Helper()
	ctx := context.Background()
	database, err := currentSchemaStoreTemplate.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	secretStore, err := secrets.Open(filepath.Join(t.TempDir(), "secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	service := NewService(database, secretStore, &stubExecutor{})
	service.collaborationDelay = time.Hour
	t.Cleanup(func() { _ = service.Shutdown(context.Background()) })

	now := time.Now().UTC()
	project := domain.Project{ID: "project-duplicate", Name: "Duplicate", CreatedAt: now, UpdatedAt: now}
	workspace := domain.Workspace{
		ID: "workspace-duplicate", ProjectID: project.ID, Name: "local", Locality: "local",
		Transport: "native", RootPath: t.TempDir(), Health: "ready", CreatedAt: now, UpdatedAt: now,
	}
	envGroup := domain.EnvGroup{
		ID: "env-duplicate", Name: "stub", ProviderID: "stub", Backend: "stub", Revision: 1,
		Environment: map[string]string{}, SecretRefs: map[string]string{}, CreatedAt: now, UpdatedAt: now,
	}
	model := domain.Model{
		ID: "model-duplicate", DisplayName: "Stub", ProviderID: "stub", Backend: "stub", WireModel: "stub",
		DefaultEnvGroupID: envGroup.ID, CreatedAt: now, UpdatedAt: now,
	}
	for _, operation := range []func() error{
		func() error { return database.CreateProject(ctx, project) },
		func() error { return database.CreateWorkspace(ctx, workspace) },
		func() error { return database.UpsertEnvGroup(ctx, envGroup) },
		func() error { return database.UpsertModel(ctx, model) },
	} {
		if err := operation(); err != nil {
			t.Fatal(err)
		}
	}
	task, err := service.CreateTask(ctx, CreateTaskInput{
		ProjectID: project.ID, WorkspaceID: workspace.ID, Title: "duplicate assignment",
		Request: "delegate work", ModelID: model.ID, CollaborationMode: "auto", MaxAgents: 3,
	})
	if err != nil {
		t.Fatal(err)
	}
	fixture := &collaborationDuplicateFixture{database: database, service: service, task: task}
	fixture.startMainTurn(t)
	return fixture
}

func (f *collaborationDuplicateFixture) startMainTurn(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC()
	message := domain.Message{
		ID: domain.NewID("message"), TaskID: f.task.ID, Role: "user", Sender: "owner",
		Content: "assign work", CreatedAt: now,
	}
	round := domain.TaskRound{
		ID: domain.NewID("round"), TaskID: f.task.ID, InputMessageID: message.ID,
		Status: domain.RoundRunning, CreatedAt: now, StartedAt: now,
	}
	turn := domain.Turn{
		ID: domain.NewID("turn"), TaskID: f.task.ID, RoundID: round.ID, AgentID: "main",
		InputMessageID: message.ID, Status: domain.TurnRunning,
		RuntimeConfigSnapshotID: f.task.RuntimeConfigSnapshotID,
		InboxBatchID:            "inbox-batch-" + message.ID, Attempt: 1, Required: true, QueuedAt: now,
	}
	createdRound, createdTurn, err := f.database.CreateMessageRoundAndTurn(ctx, message, round, turn)
	if err != nil {
		t.Fatal(err)
	}
	f.round, f.turn = createdRound, createdTurn
}

func (f *collaborationDuplicateFixture) finishMainTurn(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC()
	f.turn.Status = domain.TurnSucceeded
	f.turn.FinishedAt = now
	if err := f.database.UpdateTurn(ctx, f.turn, domain.TurnRunning); err != nil {
		t.Fatal(err)
	}
	f.round.Status = domain.RoundCompleted
	f.round.FinishedAt = now
	if err := f.database.UpdateRound(ctx, f.round, domain.RoundRunning); err != nil {
		t.Fatal(err)
	}
}

func (f *collaborationDuplicateFixture) submit(actions ...AgentAction) (string, int, error) {
	claims := agentapi.Claims{TaskID: f.task.ID, AgentID: "main", TurnID: f.turn.ID}
	return f.service.SubmitAgentCollaboration(context.Background(), claims, actions, "integrate")
}

func requireAssignmentRejection(t *testing.T, err error) *CollaborationAssignmentError {
	t.Helper()
	if err == nil {
		t.Fatal("duplicate assignment was silently accepted")
	}
	var rejected *CollaborationAssignmentError
	if !errors.As(err, &rejected) {
		t.Fatalf("err = %T %v, want *CollaborationAssignmentError", err, err)
	}
	if !strings.Contains(err.Error(), CollaborationAssignmentDuplicate) {
		t.Fatalf("error text does not carry the stable code: %q", err.Error())
	}
	return rejected
}

func countAgentTurns(t *testing.T, database *store.Store, roundID, agentID string) int {
	t.Helper()
	turns, err := database.TurnsForRound(context.Background(), roundID)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, turn := range turns {
		if turn.AgentID == agentID {
			count++
		}
	}
	return count
}

func TestDuplicateAssignmentInSameMainTurnIsRejected(t *testing.T) {
	f := newCollaborationDuplicateFixture(t)
	batchID, created, err := f.submit(AgentAction{
		AgentID: "sub-001", Title: "First", Assignment: "implement the first task", Required: true,
	})
	if err != nil || created != 1 || batchID == "" {
		t.Fatalf("first assignment: batch=%q created=%d err=%v", batchID, created, err)
	}

	duplicateBatch, duplicateCreated, duplicateErr := f.submit(AgentAction{
		AgentID: "sub-001", Title: "Again", Assignment: "implement it again", Required: true,
	})
	rejected := requireAssignmentRejection(t, duplicateErr)
	if duplicateBatch != "" || duplicateCreated != 0 {
		t.Fatalf("duplicate assignment reported success: batch=%q created=%d", duplicateBatch, duplicateCreated)
	}
	if rejected.BatchID != "" || rejected.Created != 0 || len(rejected.Accepted) != 0 {
		t.Fatalf("duplicate-only batch reported accepted work: %#v", rejected)
	}
	if len(rejected.Rejected) != 1 {
		t.Fatalf("rejected agents = %#v, want one", rejected.Rejected)
	}
	item := rejected.Rejected[0]
	if item.AgentID != "sub-001" || item.Code != CollaborationAssignmentDuplicate ||
		item.Reason != CollaborationAssignmentDuplicateInTurn || !strings.Contains(item.Message, "sub-001") {
		t.Fatalf("rejection detail = %#v", item)
	}
	waitForRoundAgentTurn(t, f.database, f.round.ID, "sub-001", domain.TurnSucceeded)
	if turns := countAgentTurns(t, f.database, f.round.ID, "sub-001"); turns != 1 {
		t.Fatalf("rejected duplicate still produced %d sub-001 Turns", turns)
	}
}

func TestDuplicateAgentInSameBatchLeavesAcceptedActionsQueued(t *testing.T) {
	f := newCollaborationDuplicateFixture(t)
	batchID, created, err := f.submit(
		AgentAction{AgentID: "sub-001", Title: "First", Assignment: "first assignment", Required: true},
		AgentAction{AgentID: "sub-001", Title: "Duplicate", Assignment: "second assignment", Required: true},
		AgentAction{AgentID: "sub-002", Title: "Other", Assignment: "other assignment", Required: true},
	)
	rejected := requireAssignmentRejection(t, err)
	if batchID == "" || created != 2 || rejected.BatchID != batchID || rejected.Created != 2 {
		t.Fatalf("partial batch: batch=%q created=%d rejection=%#v", batchID, created, rejected)
	}
	if len(rejected.Accepted) != 2 || len(rejected.Rejected) != 1 {
		t.Fatalf("partial batch result = %#v", rejected)
	}
	item := rejected.Rejected[0]
	if item.AgentID != "sub-001" || item.Reason != CollaborationAssignmentDuplicateInBatch {
		t.Fatalf("within-batch rejection = %#v", item)
	}
	waitForRoundAgentTurn(t, f.database, f.round.ID, "sub-001", domain.TurnSucceeded)
	waitForRoundAgentTurn(t, f.database, f.round.ID, "sub-002", domain.TurnSucceeded)
	if turns := countAgentTurns(t, f.database, f.round.ID, "sub-001"); turns != 1 {
		t.Fatalf("within-batch duplicate still produced %d sub-001 Turns", turns)
	}
}

// A repeated agent_id in one batch is an input error even when the first
// action never reaches the queue. Previously the within-batch verdict was
// derived from a successful enqueue, so a configuration failure on the first
// action let the second one dispatch and the batch looked successful.
func TestDuplicateInBatchRejectedWhenFirstActionFailsConfiguration(t *testing.T) {
	f := newCollaborationDuplicateFixture(t)
	batchID, created, err := f.submit(
		AgentAction{
			AgentID: "sub-001", Title: "Broken", Assignment: "first assignment",
			ModelID: "model-missing", Required: true,
		},
		AgentAction{AgentID: "sub-001", Title: "Valid", Assignment: "second assignment", Required: true},
	)
	rejected := requireAssignmentRejection(t, err)
	if batchID != "" || created != 0 || rejected.BatchID != "" || rejected.Created != 0 {
		t.Fatalf("batch reported dispatched work: batch=%q created=%d rejection=%#v", batchID, created, rejected)
	}
	if len(rejected.Rejected) != 1 {
		t.Fatalf("rejected agents = %#v, want one", rejected.Rejected)
	}
	item := rejected.Rejected[0]
	if item.AgentID != "sub-001" || item.Code != CollaborationAssignmentDuplicate ||
		item.Reason != CollaborationAssignmentDuplicateInBatch {
		t.Fatalf("within-batch rejection = %#v", item)
	}
	if turns := countAgentTurns(t, f.database, f.round.ID, "sub-001"); turns != 0 {
		t.Fatalf("rejected duplicate still produced %d sub-001 Turns", turns)
	}
}

// The pre-check is only an optimization: two dispatches can both pass it and
// then race the write transaction. The store must decide, and the loser
// must surface the same explicit rejection instead of an empty success.
func TestConcurrentDispatchPastPrecheckIsRejectedByStore(t *testing.T) {
	f := newCollaborationDuplicateFixture(t)
	f.dispatchAndRead(t, "previous assignment")
	var reached int32
	bothReached := make(chan struct{})
	release := make(chan struct{})
	f.service.assignmentInsertHook = func() {
		if atomic.AddInt32(&reached, 1) == 2 {
			close(bothReached)
		}
		<-release
	}
	type dispatchResult struct {
		batchID string
		created int
		err     error
	}
	results := make(chan dispatchResult, 2)
	for i := 0; i < 2; i++ {
		go func() {
			batchID, created, err := f.submit(AgentAction{
				AgentID: "sub-001", Title: "Race", Assignment: "race assignment", Required: true,
			})
			results <- dispatchResult{batchID: batchID, created: created, err: err}
		}()
	}
	select {
	case <-bothReached:
	case <-time.After(10 * time.Second):
		t.Fatal("both dispatches did not reach the insert hook")
	}
	close(release)

	successes, rejections := 0, 0
	var winningBatch string
	for i := 0; i < 2; i++ {
		result := <-results
		if result.err == nil {
			successes++
			winningBatch = result.batchID
			if result.batchID == "" || result.created != 1 {
				t.Fatalf("winning dispatch: batch=%q created=%d", result.batchID, result.created)
			}
			continue
		}
		rejected := requireAssignmentRejection(t, result.err)
		if len(rejected.Rejected) != 1 || rejected.Rejected[0].AgentID != "sub-001" ||
			rejected.Rejected[0].Reason != CollaborationAssignmentDuplicateInTurn {
			t.Fatalf("losing dispatch rejection = %#v", rejected)
		}
		rejections++
	}
	if successes != 1 || rejections != 1 {
		t.Fatalf("race outcome: %d success(es), %d rejection(s)", successes, rejections)
	}
	f.waitForCollaborationResults(t, winningBatch, 1)
	if turns := countAgentTurns(t, f.database, f.round.ID, "sub-001"); turns != 2 {
		t.Fatalf("initial assignment plus race produced %d sub-001 Turns, want 2", turns)
	}
	batches, err := f.database.CollaborationBatchesForParentTurn(t.Context(), f.turn.ID)
	if err != nil || len(batches) != 2 {
		t.Fatalf("initial assignment plus race: batches=%#v err=%v", batches, err)
	}
}

// The assignment gate is scoped to the source Turn: a later Main Turn must still
// be able to assign the same sub-agent (task-627's second review round).
func TestAssignmentToSameAgentInNewMainTurnStillSucceeds(t *testing.T) {
	f := newCollaborationDuplicateFixture(t)
	if _, created, err := f.submit(AgentAction{
		AgentID: "sub-001", Title: "First", Assignment: "first round", Required: true,
	}); err != nil || created != 1 {
		t.Fatalf("first round: created=%d err=%v", created, err)
	}
	firstRound := f.round.ID
	f.finishMainTurn(t)
	f.startMainTurn(t)

	batchID, created, err := f.submit(AgentAction{
		AgentID: "sub-001", Title: "Second", Assignment: "second round", Required: true,
	})
	if err != nil || created != 1 || batchID == "" {
		t.Fatalf("new Turn assignment: batch=%q created=%d err=%v", batchID, created, err)
	}
	waitForRoundAgentTurn(t, f.database, firstRound, "sub-001", domain.TurnSucceeded)
	waitForRoundAgentTurn(t, f.database, f.round.ID, "sub-001", domain.TurnSucceeded)
	if turns := countAgentTurns(t, f.database, firstRound, "sub-001"); turns != 1 {
		t.Fatalf("first round sub-001 Turns = %d", turns)
	}
	if turns := countAgentTurns(t, f.database, f.round.ID, "sub-001"); turns != 1 {
		t.Fatalf("second round sub-001 Turns = %d", turns)
	}
}

type gatedCollaborationExecutor struct {
	started chan domain.Turn
	outcome chan error
}

func (e *gatedCollaborationExecutor) Execute(ctx context.Context, request ExecutionRequest, _ func(ExecutionEvent)) (ExecutionResult, error) {
	select {
	case e.started <- request.Turn:
	case <-ctx.Done():
		return ExecutionResult{}, ctx.Err()
	}
	select {
	case err := <-e.outcome:
		return ExecutionResult{Reply: "review result"}, err
	case <-ctx.Done():
		return ExecutionResult{}, ctx.Err()
	}
}

func (f *collaborationDuplicateFixture) claims() agentapi.Claims {
	return agentapi.Claims{TaskID: f.task.ID, AgentID: "main", TurnID: f.turn.ID}
}

func (f *collaborationDuplicateFixture) dispatchAndRead(t *testing.T, assignment string) string {
	t.Helper()
	batchID, created, err := f.submit(AgentAction{AgentID: "sub-001", Assignment: assignment})
	if err != nil || created != 1 {
		t.Fatalf("dispatch: batch=%q created=%d err=%v", batchID, created, err)
	}
	messages, cursor, err := f.service.WaitAgentInbox(t.Context(), f.claims(), 0, 15*time.Second)
	if err != nil || len(messages) != 1 || messages[0].Payload["batch_id"] != batchID {
		t.Fatalf("wait for %s: messages=%#v err=%v", batchID, messages, err)
	}
	f.confirmLiveOutcome(t, cursor)
	return batchID
}

func (f *collaborationDuplicateFixture) confirmLiveOutcome(t *testing.T, cursor int64) {
	t.Helper()
	messages, next, err := f.service.WaitAgentInbox(t.Context(), f.claims(), cursor, time.Millisecond)
	if err != nil || next != cursor || len(messages) != 0 {
		t.Fatalf("confirm cursor %d: messages=%#v next=%d err=%v", cursor, messages, next, err)
	}
}

func (f *collaborationDuplicateFixture) waitForCollaborationResults(t *testing.T, batchID string, count int) domain.CollaborationProgress {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		progress, err := f.database.CollaborationProgress(t.Context(), batchID, 0)
		if err != nil {
			t.Fatal(err)
		}
		if len(progress.Results) == count {
			return progress
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("batch %s did not record %d result(s)", batchID, count)
	return domain.CollaborationProgress{}
}

func (f *collaborationDuplicateFixture) endMainAndFinalize(t *testing.T) {
	t.Helper()
	f.turn.Status, f.turn.FinishedAt = domain.TurnSucceeded, time.Now().UTC()
	if err := f.database.UpdateTurn(t.Context(), f.turn, domain.TurnRunning); err != nil {
		t.Fatal(err)
	}
	f.service.afterTurnTerminal(t.Context(), f.task, f.turn)
}

func TestLiveCollaborationOutcomesAllowThreeAssignmentsInOneTurn(t *testing.T) {
	f := newCollaborationDuplicateFixture(t)
	executor := &gatedCollaborationExecutor{
		started: make(chan domain.Turn), outcome: make(chan error),
	}
	f.service.executor = executor
	started := func() domain.Turn {
		t.Helper()
		select {
		case turn := <-executor.started:
			return turn
		case <-time.After(15 * time.Second):
			t.Fatal("child did not enter the test executor")
			return domain.Turn{}
		}
	}
	action := AgentAction{AgentID: "sub-001", Assignment: "review"}
	reject := func() {
		t.Helper()
		batch, created, err := f.submit(action)
		rejected := requireAssignmentRejection(t, err)
		if batch != "" || created != 0 || len(rejected.Rejected) != 1 ||
			rejected.Rejected[0].Reason != CollaborationAssignmentDuplicateInTurn {
			t.Fatalf("blocked dispatch: batch=%q created=%d err=%#v", batch, created, rejected)
		}
	}
	var batches []string
	var cursor int64
	seenChildren := map[string]bool{}
	for i, wantKind := range []string{"agent_result", "agent_error", "agent_result"} {
		action.Assignment = fmt.Sprintf("review %d", i+1)
		batch, created, err := f.submit(action)
		if err != nil || created != 1 || batch == "" {
			t.Fatalf("dispatch %d: batch=%q created=%d err=%v", i+1, batch, created, err)
		}
		batches = append(batches, batch)
		child := started()
		reject()
		var executionErr error
		if wantKind == "agent_error" {
			executionErr = errors.New("review failed")
			for attempt := 1; attempt < maxTurnAttempts; attempt++ {
				executor.outcome <- executionErr
				child = started()
				reject()
				messages, _, err := f.service.WaitAgentInbox(t.Context(), f.claims(), cursor, time.Millisecond)
				if err != nil || len(messages) != 0 {
					t.Fatalf("intermediate retry delivered: %#v err=%v", messages, err)
				}
			}
		}
		executor.outcome <- executionErr
		progress := f.waitForCollaborationResults(t, batch, 1)
		if !progress.Complete || progress.Results[0].ChildTurnID != child.ID || seenChildren[child.ID] {
			t.Fatalf("assignment %d result=%#v child=%s", i+1, progress, child.ID)
		}
		seenChildren[child.ID] = true
		reject()
		messages, next, err := f.service.WaitAgentInbox(t.Context(), f.claims(), cursor, 15*time.Second)
		if err != nil || len(messages) != 1 || next <= cursor {
			t.Fatalf("wait for %d: messages=%#v cursor=%d err=%v", i+1, messages, next, err)
		}
		message := messages[0]
		if message.SourceKind != wantKind || message.Source.Authority != "sub_agent" || message.Source.AgentID != action.AgentID ||
			message.Payload["batch_id"] != batch || message.Payload["child_turn_id"] != child.ID {
			t.Fatalf("assignment %d inbox message=%#v", i+1, message)
		}
		// Simulate losing the response. The assignment stays blocked and the
		// batch endpoint cannot deliver the outcome owned by inbox_wait.
		reject()
		progress, err = f.service.WaitAgentCollaboration(t.Context(), f.claims(), batch, 0, time.Second)
		if err != nil || !progress.Complete || len(progress.Results) != 0 {
			t.Fatalf("batch wait replayed a live result: progress=%#v err=%v", progress, err)
		}
		replayed, retryCursor, err := f.service.WaitAgentInbox(t.Context(), f.claims(), cursor, time.Second)
		if err != nil || len(replayed) != 1 || retryCursor != next || replayed[0].ID != message.ID ||
			replayed[0].Sequence != message.Sequence || replayed[0].Content != message.Content {
			t.Fatalf("retry with old cursor %d: outcomes=%#v cursor=%d err=%v", cursor, replayed, retryCursor, err)
		}
		f.confirmLiveOutcome(t, next)
		cursor = next
	}
	messages, _, err := f.service.WaitAgentInbox(t.Context(), f.claims(), 0, time.Millisecond)
	if err != nil || len(messages) != 0 {
		t.Fatalf("live inbox replayed an outcome: messages=%#v err=%v", messages, err)
	}
	f.endMainAndFinalize(t)
	for _, id := range batches {
		batch, err := f.database.CollaborationBatch(t.Context(), id)
		if err != nil || batch.Status != domain.CollaborationBatchConsumed || batch.DeliveredCursor == 0 {
			t.Fatalf("batch %s was not consumed: %#v err=%v", id, batch, err)
		}
	}
	round, err := f.database.Round(t.Context(), f.round.ID)
	if err != nil || round.Status != domain.RoundCompleted {
		t.Fatalf("Round did not settle: %#v err=%v", round, err)
	}
	if turns := countAgentTurns(t, f.database, f.round.ID, "main"); turns != 1 {
		t.Fatalf("live results produced %d Main Turns, want 1", turns)
	}
}

func TestUnreadLiveCollaborationOutcomeFallsBackToNextTurn(t *testing.T) {
	for _, tc := range []struct {
		name    string
		claimed bool
		restart bool
	}{
		{name: "unclaimed at Turn end"},
		{name: "unconfirmed at Turn end", claimed: true},
		{name: "unconfirmed at restart", claimed: true, restart: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCollaborationDuplicateFixture(t)
			first := f.dispatchAndRead(t, "first")
			second, created, err := f.submit(AgentAction{AgentID: "sub-001", Assignment: "unread second review"})
			if err != nil || created != 1 {
				t.Fatalf("dispatch: created=%d err=%v", created, err)
			}
			read := f.waitForCollaborationResults(t, first, 1).Results[0]
			unread := f.waitForCollaborationResults(t, second, 1).Results[0]
			if tc.claimed {
				messages, _, err := f.service.WaitAgentInbox(t.Context(), f.claims(), 0, time.Second)
				if err != nil || len(messages) != 1 || messages[0].Payload["batch_id"] != second {
					t.Fatalf("initial live claim of %q: messages=%#v err=%v", second, messages, err)
				}
			}
			if tc.restart {
				recovered, err := f.database.RecoverInterrupted(t.Context(), time.Now().UTC())
				if err != nil || recovered.RequeuedInboxItems != 1 {
					t.Fatalf("restart did not requeue the unconfirmed result: recovery=%#v err=%v", recovered, err)
				}
				if err := f.service.ResumePending(t.Context()); err != nil {
					t.Fatal(err)
				}
			} else {
				f.endMainAndFinalize(t)
			}
			f.service.enqueueCollaborationWake(t.Context(), f.turn.ID)
			main := waitForRoundMainTurn(t, f.database, f.round.ID, f.turn.Generation+1, domain.TurnSucceeded)
			if !strings.Contains(main.Instruction, second) || strings.Contains(main.Instruction, first) ||
				strings.Count(main.Instruction, unread.Content) != 1 {
				t.Fatalf("fallback did not carry only the unread batch: read=%s unread=%s instruction=%q", read.BatchID, unread.BatchID, main.Instruction)
			}
			if round := waitForRoundSettled(t, f.database, f.round.ID); round.Status != domain.RoundCompleted {
				t.Fatalf("fallback Round did not complete: %#v", round)
			}
			for _, id := range []string{first, second} {
				batch, err := f.database.CollaborationBatch(t.Context(), id)
				if err != nil || batch.Status != domain.CollaborationBatchConsumed {
					t.Fatalf("fallback left batch open: %#v err=%v", batch, err)
				}
			}
			f.service.enqueueCollaborationWake(t.Context(), f.turn.ID)
			if turns := countAgentTurns(t, f.database, f.round.ID, "main"); turns != 2 {
				t.Fatalf("fallback produced %d Main Turns, want 2", turns)
			}
		})
	}
}

func TestInboxWaitDefaultAndBoundary(t *testing.T) {
	f := newCollaborationDuplicateFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	start := time.Now()
	empty, cursor, err := f.service.WaitAgentInbox(ctx, f.claims(), 0, 0)
	if err != nil || len(empty) != 0 || cursor != 0 || time.Since(start) > 3*time.Second {
		t.Fatalf("default poll %s: %v %d %v", time.Since(start), empty, cursor, err)
	}
	t.Logf("empty default poll %v", time.Since(start))
	enqueue := func(delay time.Duration) <-chan error {
		done := make(chan error, 1)
		go func() {
			time.Sleep(delay)
			_, err := f.database.EnqueueAgentRoute(ctx, domain.AgentInboxItem{ID: domain.NewID("inbox"), TaskID: f.task.ID, RoundID: f.round.ID, TargetAgentID: "main", SourceAgentID: "owner", SourceKind: "owner_message", Content: "boundary", Status: "pending", CreatedAt: time.Now().UTC(), Payload: map[string]any{}})
			done <- err
		}()
		return done
	}
	// Shorter than a ticker interval. A deadline needs its own final claim.
	for _, tc := range []struct{ delay, wait time.Duration }{{10 * time.Millisecond, 85 * time.Millisecond}, {1100 * time.Millisecond, 2 * time.Second}} {
		done := enqueue(tc.delay)
		rows, next, err := f.service.WaitAgentInbox(ctx, f.claims(), cursor, tc.wait)
		if insertErr := <-done; insertErr != nil {
			t.Fatal(insertErr)
		}
		if err != nil || len(rows) != 1 || rows[0].Sequence != next || next <= cursor {
			t.Fatalf("poll %s: %v %d %v", tc.wait, rows, next, err)
		}
		cursor = next
		if rows, _, err := f.service.WaitAgentInbox(ctx, f.claims(), cursor, time.Millisecond); err != nil || len(rows) != 0 {
			t.Fatalf("duplicate: %v %v", rows, err)
		}
	}
}
