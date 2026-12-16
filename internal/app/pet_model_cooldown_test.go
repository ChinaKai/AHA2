package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/secrets"
)

// The provider text Codex reports when an account ran out of quota.
const syntheticUsageLimitError = "You've hit your usage limit. (codexErrorInfo=usageLimitExceeded)"

// cooldownClock is the Service clock for these tests: it only moves when a test
// advances it, so "before the cooldown ends" and "after it" are exact.
type cooldownClock struct {
	mu  sync.Mutex
	now time.Time
}

func (clock *cooldownClock) Now() time.Time {
	clock.mu.Lock()
	defer clock.mu.Unlock()
	return clock.now
}

func (clock *cooldownClock) Advance(delta time.Duration) {
	clock.mu.Lock()
	defer clock.mu.Unlock()
	clock.now = clock.now.Add(delta)
}

// cooldownExecutor is the fake backend. It records every request that reached
// it, fails the models a test marks as failing, and can hold one model's run
// open so a test can queue a second batch into the same Round.
type cooldownExecutor struct {
	mu        sync.Mutex
	calls     []string
	prompts   []string
	failures  map[string]error
	holdModel string
	started   chan struct{}
	release   chan struct{}
	startOnce sync.Once
}

func newCooldownExecutor(failures map[string]error) *cooldownExecutor {
	if failures == nil {
		failures = map[string]error{}
	}
	return &cooldownExecutor{failures: failures, started: make(chan struct{}), release: make(chan struct{})}
}

func (executor *cooldownExecutor) Execute(ctx context.Context, request ExecutionRequest, emit func(ExecutionEvent)) (ExecutionResult, error) {
	emit(ExecutionEvent{Type: "agent_progress", Data: map[string]any{"phase": "testing"}})
	executor.mu.Lock()
	executor.calls = append(executor.calls, request.Model.ID)
	executor.prompts = append(executor.prompts, request.Prompt)
	failure := executor.failures[request.Model.ID]
	hold := executor.holdModel != "" && executor.holdModel == request.Model.ID
	executor.mu.Unlock()
	if hold {
		held := false
		executor.startOnce.Do(func() { held = true; close(executor.started) })
		if held {
			select {
			case <-executor.release:
			case <-ctx.Done():
				return ExecutionResult{}, ctx.Err()
			}
		}
	}
	if failure != nil {
		return ExecutionResult{}, failure
	}
	return ExecutionResult{Reply: "reply from " + request.Model.ID, ProviderSessionID: "session-" + request.Model.ID}, nil
}

func (executor *cooldownExecutor) modelCalls() []string {
	executor.mu.Lock()
	defer executor.mu.Unlock()
	return append([]string(nil), executor.calls...)
}

func (executor *cooldownExecutor) setFailure(modelID string, failure error) {
	executor.mu.Lock()
	defer executor.mu.Unlock()
	if failure == nil {
		delete(executor.failures, modelID)
		return
	}
	executor.failures[modelID] = failure
}

// promptsContaining counts the backend requests whose prompt carried the text.
func (executor *cooldownExecutor) promptsContaining(text string) int {
	executor.mu.Lock()
	defer executor.mu.Unlock()
	count := 0
	for _, prompt := range executor.prompts {
		if strings.Contains(prompt, text) {
			count++
		}
	}
	return count
}

type cooldownFixture struct {
	*petTaskFixture
	executor *cooldownExecutor
	clock    *cooldownClock
}

// newCooldownFixture starts a pet Task whose primary is the fixture model and
// whose fallbacks are the given provider models, in order.
func newCooldownFixture(t *testing.T, failures map[string]error, fallbackIDs ...string) *cooldownFixture {
	t.Helper()
	executor := newCooldownExecutor(failures)
	fixture := newPetTaskFixtureWithExecutor(t, executor)
	clock := &cooldownClock{now: time.Now().UTC()}
	fixture.service.now = clock.Now
	fallbacks := make([]domain.FallbackModel, 0, len(fallbackIDs))
	for _, id := range fallbackIDs {
		fixture.addProviderModel(t, id)
		fallbacks = append(fallbacks, domain.FallbackModel{ModelSource: domain.ModelSourceProvider, ModelID: id})
	}
	fixture.setPetPrimaryAndFallbacks(t, fixture.model.ID, fallbacks...)
	fixture.createPetDraft(t, "宠物需求")
	if _, err := fixture.service.StartTask(fixture.ctx, petTaskID); err != nil {
		t.Fatal(err)
	}
	return &cooldownFixture{petTaskFixture: fixture, executor: executor, clock: clock}
}

// sendAndSettle submits one owner message as its own Round and waits until
// that Round is terminal, so the next message cannot join it.
func (f *cooldownFixture) sendAndSettle(t *testing.T, content string) domain.Turn {
	t.Helper()
	turn, err := f.service.SubmitMessage(f.ctx, petTaskID, content)
	if err != nil {
		t.Fatal(err)
	}
	waitForRoundTerminal(t, f.petTaskFixture, turn.RoundID)
	// Keep Turn timestamps strictly ordered even though the clock is manual.
	f.clock.Advance(time.Second)
	return turn
}

func (f *cooldownFixture) wantCalls(t *testing.T, want ...string) {
	t.Helper()
	calls := waitForExecutorCalls(t, f.executor, len(want))
	if !reflect.DeepEqual(calls, want) {
		t.Fatalf("backend calls=%v, want %v", calls, want)
	}
}

// settledCalls waits a little longer than any follow-up Turn would need and
// then asserts the exact sequence: it catches an extra, unwanted request.
func (f *cooldownFixture) settledCalls(t *testing.T, want ...string) {
	t.Helper()
	f.wantCalls(t, want...)
	time.Sleep(150 * time.Millisecond)
	if calls := f.executor.modelCalls(); !reflect.DeepEqual(calls, want) {
		t.Fatalf("backend calls=%v, want %v", calls, want)
	}
}

func (f *cooldownFixture) mainTurns(t *testing.T) []domain.Turn {
	t.Helper()
	turns, err := f.database.ListTurns(f.ctx, petTaskID)
	if err != nil {
		t.Fatal(err)
	}
	result := turns[:0]
	for _, turn := range turns {
		if turn.AgentID == "main" {
			result = append(result, turn)
		}
	}
	return result
}

// assertDeliveredOnce checks that a message reached the backend in exactly one
// successful Turn: not lost with a failed Turn and not answered twice.
func (f *cooldownFixture) assertDeliveredOnce(t *testing.T, content string) {
	t.Helper()
	succeeded := 0
	for _, turn := range f.mainTurns(t) {
		if turn.Status == domain.TurnSucceeded && strings.Contains(turn.Instruction, content) {
			succeeded++
		}
	}
	if succeeded != 1 {
		t.Fatalf("message %q was answered by %d successful Turns, want 1", content, succeeded)
	}
}

func (f *cooldownFixture) assertPrimaryConfigUntouched(t *testing.T) {
	t.Helper()
	agent, err := f.database.TaskAgent(f.ctx, petTaskID, "main")
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := f.database.RuntimeSnapshot(f.ctx, agent.RuntimeConfigSnapshotID)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.ModelID != f.model.ID || snapshot.Fallback {
		t.Fatalf("pet agent runtime was rewritten: %#v", snapshot)
	}
	assistant, err := f.database.EnsureOwnerAssistant(f.ctx, f.clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	if assistant.BrainModelID != f.model.ID {
		t.Fatalf("pet primary setting was rewritten: %q", assistant.BrainModelID)
	}
}

// The reported incident, across Rounds: the primary hit its usage limit and
// the fallback answered. The next Round must go straight to the fallback
// instead of sending another request that is known to fail.
func TestPetNewRoundSkipsRateLimitedPrimary(t *testing.T) {
	const fallback = "model-pet-fallback-1"
	f := newCooldownFixture(t, map[string]error{"model-pet-task": errors.New(syntheticUsageLimitError)}, fallback)
	f.sendAndSettle(t, "主人第一条消息")
	f.wantCalls(t, f.model.ID, fallback)

	f.sendAndSettle(t, "主人第二条消息")
	f.settledCalls(t, f.model.ID, fallback, fallback)

	f.assertDeliveredOnce(t, "主人第一条消息")
	f.assertDeliveredOnce(t, "主人第二条消息")
	if got := f.executor.promptsContaining("主人第二条消息"); got != 1 {
		t.Fatalf("second message reached the backend %d times, want 1", got)
	}
	turns := f.mainTurns(t)
	if len(turns) != 3 || turns[0].Status != domain.TurnFailed || turns[1].Status != domain.TurnSucceeded || turns[2].Status != domain.TurnSucceeded {
		t.Fatalf("turns=%#v", turns)
	}
	f.assertPrimaryConfigUntouched(t)
}

// The reported incident, inside one Round: a second batch arrives while the
// fallback Turn is still running. The Turn for that batch must not start on
// the primary again.
func TestPetSameRoundLaterBatchSkipsRateLimitedPrimary(t *testing.T) {
	const fallback = "model-pet-fallback-1"
	f := newCooldownFixture(t, map[string]error{"model-pet-task": errors.New(syntheticUsageLimitError)}, fallback)
	f.executor.holdModel = fallback
	first, err := f.service.SubmitMessage(f.ctx, petTaskID, "主人第一条消息")
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-f.executor.started:
	case <-time.After(15 * time.Second):
		t.Fatal("fallback turn never reached the backend")
	}
	// The fallback Turn is running: this message is queued into the same Round.
	if _, err := f.service.SubmitMessage(f.ctx, petTaskID, "主人第二条消息"); err != nil {
		t.Fatal(err)
	}
	f.clock.Advance(time.Second)
	close(f.executor.release)
	f.settledCalls(t, f.model.ID, fallback, fallback)
	waitForRoundTerminal(t, f.petTaskFixture, first.RoundID)

	turns := f.mainTurns(t)
	if len(turns) != 3 {
		t.Fatalf("turns=%#v", turns)
	}
	for _, turn := range turns {
		if turn.RoundID != first.RoundID {
			t.Fatalf("turn %s ran in Round %s, want the first Round %s", turn.ID, turn.RoundID, first.RoundID)
		}
	}
	if turns[1].InboxBatchID == turns[2].InboxBatchID {
		t.Fatalf("the later Turn reused batch %s", turns[2].InboxBatchID)
	}
	f.assertDeliveredOnce(t, "主人第一条消息")
	f.assertDeliveredOnce(t, "主人第二条消息")
	f.assertPrimaryConfigUntouched(t)
}

func (f *cooldownFixture) failoverNotes(t *testing.T) (failovers, skips int) {
	t.Helper()
	page, err := f.database.ConversationPageForAgent(f.ctx, petTaskID, "main", 0, 0, 300, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range page.Items {
		if item.Kind != "model_failover" {
			continue
		}
		if preemptive, _ := item.Payload["preemptive"].(bool); preemptive {
			skips++
		} else {
			failovers++
		}
	}
	return failovers, skips
}

// The owner sees why a Turn ran on the fallback: one failover note for the
// failed request and one note for each Turn that skipped the cooling primary.
func TestPetCooldownSkipIsRecordedInConversation(t *testing.T) {
	const fallback = "model-pet-fallback-1"
	f := newCooldownFixture(t, map[string]error{"model-pet-task": errors.New(syntheticUsageLimitError)}, fallback)
	f.sendAndSettle(t, "主人第一条消息")
	f.sendAndSettle(t, "主人第二条消息")
	f.settledCalls(t, f.model.ID, fallback, fallback)
	if failovers, skips := f.failoverNotes(t); failovers != 1 || skips != 1 {
		t.Fatalf("failover notes=%d cooldown notes=%d, want 1 and 1", failovers, skips)
	}
	// An ordinary switch to a fallback is recorded exactly as before.
	note := f.lastFailoverNote(t)
	if _, marked := note.Payload["to_primary"]; marked || note.Payload["fallback_ordinal"] != float64(1) ||
		note.Payload["to_model_id"] != fallback || note.Payload["from_model_id"] != f.model.ID ||
		note.Payload["reason"] != "限速或额度不足" || !strings.Contains(note.Summary, "已切换到第 1 个备用模型") {
		t.Fatalf("failover note=%q payload=%v", note.Summary, note.Payload)
	}
}

// Without a reset time the cooldown is a short backoff. When it ends the
// primary is probed again; a probe that fails doubles the backoff, and a probe
// that works puts the pet back on its primary.
func TestPetProbesPrimaryAfterBackoffAndRecovers(t *testing.T) {
	const fallback = "model-pet-fallback-1"
	f := newCooldownFixture(t, map[string]error{"model-pet-task": errors.New(syntheticUsageLimitError)}, fallback)
	primary := f.model.ID
	f.sendAndSettle(t, "第一条")
	want := []string{primary, fallback}
	f.wantCalls(t, want...)

	// Still inside the first 5 minute backoff.
	f.clock.Advance(petRateLimitBackoffBase - time.Minute)
	f.sendAndSettle(t, "第二条")
	want = append(want, fallback)
	f.settledCalls(t, want...)

	// The backoff ended: one probe, which still fails and falls back.
	f.clock.Advance(2 * time.Minute)
	f.sendAndSettle(t, "第三条")
	want = append(want, primary, fallback)
	f.settledCalls(t, want...)

	// Two failures in a row: the backoff is now 10 minutes, so 6 minutes
	// later the primary is still skipped.
	f.clock.Advance(petRateLimitBackoffBase + time.Minute)
	f.sendAndSettle(t, "第四条")
	want = append(want, fallback)
	f.settledCalls(t, want...)

	// Past 10 minutes the primary is probed again, and this time it works.
	f.executor.setFailure(primary, nil)
	f.clock.Advance(petRateLimitBackoffBase)
	f.sendAndSettle(t, "第五条")
	want = append(want, primary)
	f.settledCalls(t, want...)

	// A success clears the cooldown: the next Turn uses the primary at once.
	f.sendAndSettle(t, "第六条")
	want = append(want, primary)
	f.settledCalls(t, want...)

	for _, content := range []string{"第一条", "第二条", "第三条", "第四条", "第五条", "第六条"} {
		f.assertDeliveredOnce(t, content)
	}
	f.assertPrimaryConfigUntouched(t)
}

func TestPetRateLimitBackoffIsBounded(t *testing.T) {
	fixture := newPetTaskFixture(t)
	failedAt := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	want := []time.Duration{5 * time.Minute, 10 * time.Minute, 20 * time.Minute, 30 * time.Minute, 30 * time.Minute}
	for index, backoff := range want {
		until := fixture.service.petRateLimitCooldownUntil(fixture.ctx, domain.RuntimeConfigSnapshot{}, failedAt, index+1)
		if got := until.Sub(failedAt); got != backoff {
			t.Fatalf("backoff after %d failures=%s, want %s", index+1, got, backoff)
		}
	}
	if until := fixture.service.petRateLimitCooldownUntil(fixture.ctx, domain.RuntimeConfigSnapshot{}, failedAt, 500); until.Sub(failedAt) != petRateLimitBackoffMax {
		t.Fatalf("backoff after many failures=%s", until.Sub(failedAt))
	}
}

// Authentication and ordinary failures are not limits. The next Round starts
// from the primary again, exactly as before.
func TestPetCooldownIgnoresAuthAndOrdinaryErrors(t *testing.T) {
	const fallback = "model-pet-fallback-1"
	t.Run("auth", func(t *testing.T) {
		f := newCooldownFixture(t, map[string]error{"model-pet-task": errors.New("API error: status code 401 Unauthorized")}, fallback)
		f.sendAndSettle(t, "第一条")
		f.sendAndSettle(t, "第二条")
		f.settledCalls(t, f.model.ID, fallback, f.model.ID, fallback)
		if cooling := f.service.petModelCooldowns(f.ctx, f.clock.Now()); len(cooling) != 0 {
			t.Fatalf("auth failure recorded a cooldown: %v", cooling)
		}
	})
	t.Run("ordinary", func(t *testing.T) {
		f := newCooldownFixture(t, map[string]error{"model-pet-task": errors.New("tool execution failed: compile error")}, fallback)
		f.sendAndSettle(t, "第一条")
		f.sendAndSettle(t, "第二条")
		f.settledCalls(t, f.model.ID, f.model.ID)
		if cooling := f.service.petModelCooldowns(f.ctx, f.clock.Now()); len(cooling) != 0 {
			t.Fatalf("ordinary failure recorded a cooldown: %v", cooling)
		}
	})
}

// The owner switching the pet to another model takes effect on the very next
// Turn, even while the old primary is cooling down.
func TestPetOwnerModelSwitchAppliesDuringCooldown(t *testing.T) {
	const fallback = "model-pet-fallback-1"
	f := newCooldownFixture(t, map[string]error{"model-pet-task": errors.New(syntheticUsageLimitError)}, fallback)
	other := f.addProviderModel(t, "model-pet-owner-choice")
	f.sendAndSettle(t, "第一条")
	f.wantCalls(t, f.model.ID, fallback)

	if _, err := f.service.UpdateOwnerPetSettings(f.ctx, petSettingsWithModel(domain.ModelSourceProvider, other.ID, "", "")); err != nil {
		t.Fatal(err)
	}
	f.sendAndSettle(t, "第二条")
	f.settledCalls(t, f.model.ID, fallback, other.ID)

	// Switching back does not erase what is known about the old primary.
	if _, err := f.service.UpdateOwnerPetSettings(f.ctx, petSettingsWithModel(domain.ModelSourceProvider, f.model.ID, "", "")); err != nil {
		t.Fatal(err)
	}
	f.sendAndSettle(t, "第三条")
	f.settledCalls(t, f.model.ID, fallback, other.ID, fallback)
	f.assertDeliveredOnce(t, "第二条")
	f.assertDeliveredOnce(t, "第三条")
}

// A fallback that is rate limited as well is skipped the same way.
func TestPetSkipsCoolingFallbackToo(t *testing.T) {
	const first, second = "model-pet-fallback-1", "model-pet-fallback-2"
	f := newCooldownFixture(t, map[string]error{
		"model-pet-task": errors.New(syntheticUsageLimitError),
		first:            errors.New("429 Too Many Requests"),
	}, first, second)
	f.sendAndSettle(t, "第一条")
	f.wantCalls(t, f.model.ID, first, second)
	f.sendAndSettle(t, "第二条")
	f.settledCalls(t, f.model.ID, first, second, second)
	f.assertDeliveredOnce(t, "第一条")
	f.assertDeliveredOnce(t, "第二条")
}

// With every model limited there is nothing to switch to. Each Round still
// sends at most one request per model and then fails; it never loops. As soon
// as the primary answers again the pet is back on it.
func TestPetAllModelsLimitedStaysBounded(t *testing.T) {
	const fallback = "model-pet-fallback-1"
	f := newCooldownFixture(t, map[string]error{
		"model-pet-task": errors.New(syntheticUsageLimitError),
		fallback:         errors.New("429 Too Many Requests"),
	}, fallback)
	primary := f.model.ID
	f.sendAndSettle(t, "第一条")
	f.settledCalls(t, primary, fallback)
	f.sendAndSettle(t, "第二条")
	f.settledCalls(t, primary, fallback, primary, fallback)
	turns := f.mainTurns(t)
	if len(turns) != 4 {
		t.Fatalf("turns=%d, want 4", len(turns))
	}
	if last := turns[3]; last.Status != domain.TurnFailed || !strings.Contains(last.Error, "主模型和备用模型均不可用") {
		t.Fatalf("last turn=%#v", last)
	}

	f.executor.setFailure(primary, nil)
	f.sendAndSettle(t, "第三条")
	f.sendAndSettle(t, "第四条")
	f.settledCalls(t, primary, fallback, primary, fallback, primary, primary)
	f.assertDeliveredOnce(t, "第三条")
	f.assertDeliveredOnce(t, "第四条")
}

// Without a fallback nothing changes: the configured model is the only choice.
func TestPetCooldownWithoutFallbackKeepsPrimary(t *testing.T) {
	f := newCooldownFixture(t, map[string]error{"model-pet-task": errors.New(syntheticUsageLimitError)})
	f.sendAndSettle(t, "第一条")
	f.sendAndSettle(t, "第二条")
	f.settledCalls(t, f.model.ID, f.model.ID)
}

// The Turn skipped its cooling primary and the fallback then hit a limit too.
// Before giving up, the primary gets one request: it may have recovered early.
func TestPetReturnsToCoolingPrimaryWhenFallbackFails(t *testing.T) {
	const fallback = "model-pet-fallback-1"
	f := newCooldownFixture(t, map[string]error{"model-pet-task": errors.New(syntheticUsageLimitError)}, fallback)
	primary := f.model.ID
	f.sendAndSettle(t, "第一条")
	f.wantCalls(t, primary, fallback)

	f.executor.setFailure(primary, nil)
	f.executor.setFailure(fallback, errors.New("429 Too Many Requests"))
	f.sendAndSettle(t, "第二条")
	f.settledCalls(t, primary, fallback, fallback, primary)
	f.assertDeliveredOnce(t, "第二条")
	if got := f.executor.promptsContaining("第二条"); got != 2 {
		t.Fatalf("second message reached the backend %d times, want the failed and the successful request", got)
	}
	note := f.lastFailoverNote(t)
	if ordinal, _ := note.Payload["fallback_ordinal"].(float64); ordinal != 0 || note.Payload["to_primary"] != true || note.Payload["to_model_id"] != primary {
		t.Fatalf("return-to-primary note=%q payload=%v", note.Summary, note.Payload)
	}

	// The primary answered, the fallback is the one cooling down now.
	f.sendAndSettle(t, "第三条")
	f.settledCalls(t, primary, fallback, fallback, primary, primary)
}

// The cooldown is read from the Turn history, so a restarted service keeps
// avoiding the limited primary without any extra state.
func TestPetCooldownSurvivesRestart(t *testing.T) {
	const fallback = "model-pet-fallback-1"
	f := newCooldownFixture(t, map[string]error{"model-pet-task": errors.New(syntheticUsageLimitError)}, fallback)
	f.sendAndSettle(t, "第一条")
	f.wantCalls(t, f.model.ID, fallback)
	if err := f.service.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}

	executor := newCooldownExecutor(map[string]error{"model-pet-task": errors.New(syntheticUsageLimitError)})
	secretStore, ok := f.service.secrets.(*secrets.FileStore)
	if !ok {
		t.Fatalf("fixture secrets=%T", f.service.secrets)
	}
	restarted := NewService(f.database, secretStore, executor)
	restarted.now = f.clock.Now
	t.Cleanup(func() { _ = restarted.Shutdown(context.Background()) })
	if err := restarted.ResumePending(f.ctx); err != nil {
		t.Fatal(err)
	}
	turn, err := restarted.SubmitMessage(f.ctx, petTaskID, "重启后的消息")
	if err != nil {
		t.Fatal(err)
	}
	waitForRoundTerminal(t, f.petTaskFixture, turn.RoundID)
	calls := waitForExecutorCalls(t, executor, 1)
	time.Sleep(150 * time.Millisecond)
	if calls = executor.modelCalls(); !reflect.DeepEqual(calls, []string{fallback}) {
		t.Fatalf("calls after restart=%v, want only the fallback", calls)
	}
	f.assertDeliveredOnce(t, "重启后的消息")
}

// seedCodexTurn records a finished pet Turn that ran on an official
// Codex account, the way a real rate-limited request leaves it behind.
func (f *cooldownFixture) seedCodexTurn(t *testing.T, id, accountID, wireModel string, status domain.TurnStatus, failure string, finishedAt time.Time) string {
	t.Helper()
	turns := f.mainTurns(t)
	if len(turns) == 0 {
		t.Fatal("seed needs an existing pet Turn")
	}
	base, err := f.database.RuntimeSnapshot(f.ctx, turns[0].RuntimeConfigSnapshotID)
	if err != nil {
		t.Fatal(err)
	}
	model := domain.Model{
		ID: "model-official-" + id, DisplayName: wireModel, ProviderID: f.provider.ID, Source: domain.ModelSourceOfficial,
		Backend: "codex", WireModel: wireModel, WireAPI: "responses", CodexAccountID: accountID,
		DefaultEnvGroupID: f.modelEnv.ID, CreatedAt: f.createdAt, UpdatedAt: f.createdAt,
	}
	if err := f.database.UpsertModel(f.ctx, model); err != nil {
		t.Fatal(err)
	}
	snapshot := base
	snapshot.ID = "runtime-" + id
	snapshot.ModelID = model.ID
	snapshot.WireModel = wireModel
	snapshot.CodexAccountID = accountID
	if err := f.database.CreateRuntimeSnapshot(f.ctx, snapshot); err != nil {
		t.Fatal(err)
	}
	last := turns[len(turns)-1]
	turn := domain.Turn{
		ID: "turn-" + id, TaskID: petTaskID, RoundID: last.RoundID, AgentID: "main",
		Sequence: last.Sequence + 1, InputMessageID: last.InputMessageID, Status: status,
		Error: failure, RuntimeConfigSnapshotID: snapshot.ID, Attempt: 1, QueuedAt: finishedAt, FinishedAt: finishedAt,
	}
	if status == domain.TurnSucceeded {
		turn.Result = "ok"
	}
	if err := f.database.CreateTurn(f.ctx, turn); err != nil {
		t.Fatal(err)
	}
	return f.service.snapshotFallbackIdentity(f.ctx, snapshot)
}

func (f *cooldownFixture) setCodexUsage(t *testing.T, accountID string, limits ...domain.CodexRateLimit) {
	t.Helper()
	now := f.clock.Now()
	account := domain.CodexAccount{
		ID: accountID, Label: accountID, Status: "ready", CredentialConfigured: true,
		Usage: &domain.CodexUsage{RateLimits: limits}, UsageUpdatedAt: now, CreatedAt: now, UpdatedAt: now,
	}
	if err := f.database.UpsertCodexAccount(f.ctx, account); err != nil {
		t.Fatal(err)
	}
}

// The cooldown belongs to one account: the same model on another account is
// not affected.
func TestPetCooldownIsKeyedByAccount(t *testing.T) {
	f := newCooldownFixture(t, nil)
	f.sendAndSettle(t, "第一条")
	now := f.clock.Now()
	limited := f.seedCodexTurn(t, "limited", "account-a", "gpt-same", domain.TurnFailed, syntheticUsageLimitError, now)
	other := f.seedCodexTurn(t, "other", "account-b", "gpt-same", domain.TurnSucceeded, "", now)
	if limited == other {
		t.Fatalf("both accounts share identity %q", limited)
	}
	cooling := f.service.petModelCooldowns(f.ctx, now.Add(time.Minute))
	if _, ok := cooling[limited]; !ok || len(cooling) != 1 {
		t.Fatalf("cooling=%v, want only %q", cooling, limited)
	}
}

// A reset time from the cached account usage replaces the short backoff. It is
// used only when the account-wide limit really shows an exhausted window that
// resets after the failure, and it never keeps the primary away for more than
// the cap.
func TestPetCooldownUsesCachedCodexResetTime(t *testing.T) {
	exhausted := func(resetAt time.Time) domain.CodexRateLimit {
		return domain.CodexRateLimit{ID: "codex", Name: "Codex", LimitReached: true,
			PrimaryWindow:   &domain.CodexUsageWindow{UsedPercent: 100, LimitWindowSeconds: 18000, ResetAt: resetAt.Unix()},
			SecondaryWindow: &domain.CodexUsageWindow{UsedPercent: 40, LimitWindowSeconds: 604800, ResetAt: resetAt.Add(72 * time.Hour).Unix()}}
	}
	cases := []struct {
		name   string
		limits func(failedAt time.Time) []domain.CodexRateLimit
		want   time.Duration
	}{
		{"reset time in two hours", func(failedAt time.Time) []domain.CodexRateLimit {
			return []domain.CodexRateLimit{exhausted(failedAt.Add(2 * time.Hour))}
		}, 2 * time.Hour},
		{"reset time days away is capped", func(failedAt time.Time) []domain.CodexRateLimit {
			return []domain.CodexRateLimit{exhausted(failedAt.Add(72 * time.Hour))}
		}, petRateLimitCooldownCap},
		{"reset time already passed", func(failedAt time.Time) []domain.CodexRateLimit {
			return []domain.CodexRateLimit{exhausted(failedAt.Add(-time.Hour))}
		}, petRateLimitBackoffBase},
		{"no exhausted window", func(failedAt time.Time) []domain.CodexRateLimit {
			return []domain.CodexRateLimit{{ID: "codex", Name: "Codex",
				PrimaryWindow: &domain.CodexUsageWindow{UsedPercent: 60, ResetAt: failedAt.Add(2 * time.Hour).Unix()}}}
		}, petRateLimitBackoffBase},
		{"only another limit is exhausted", func(failedAt time.Time) []domain.CodexRateLimit {
			return []domain.CodexRateLimit{{ID: "code_review", Name: "Code Review", LimitReached: true,
				PrimaryWindow: &domain.CodexUsageWindow{UsedPercent: 100, ResetAt: failedAt.Add(2 * time.Hour).Unix()}}}
		}, petRateLimitBackoffBase},
		{"no cached usage", func(time.Time) []domain.CodexRateLimit { return nil }, petRateLimitBackoffBase},
		{"only the secondary window is exhausted", func(failedAt time.Time) []domain.CodexRateLimit {
			return []domain.CodexRateLimit{{ID: "codex", Name: "Codex", LimitReached: true,
				PrimaryWindow:   &domain.CodexUsageWindow{UsedPercent: 40, LimitWindowSeconds: 18000, ResetAt: failedAt.Add(time.Hour).Unix()},
				SecondaryWindow: &domain.CodexUsageWindow{UsedPercent: 100, LimitWindowSeconds: 604800, ResetAt: failedAt.Add(3 * time.Hour).Unix()}}}
		}, 3 * time.Hour},
		{"both windows exhausted wait for the later reset", func(failedAt time.Time) []domain.CodexRateLimit {
			return []domain.CodexRateLimit{{ID: "codex", Name: "Codex", LimitReached: true,
				PrimaryWindow:   &domain.CodexUsageWindow{UsedPercent: 100, LimitWindowSeconds: 18000, ResetAt: failedAt.Add(2 * time.Hour).Unix()},
				SecondaryWindow: &domain.CodexUsageWindow{UsedPercent: 100, LimitWindowSeconds: 604800, ResetAt: failedAt.Add(5 * time.Hour).Unix()}}}
		}, 5 * time.Hour},
		{"both windows exhausted and the later reset is capped", func(failedAt time.Time) []domain.CodexRateLimit {
			return []domain.CodexRateLimit{{ID: "codex", Name: "Codex", LimitReached: true,
				PrimaryWindow:   &domain.CodexUsageWindow{UsedPercent: 100, LimitWindowSeconds: 18000, ResetAt: failedAt.Add(2 * time.Hour).Unix()},
				SecondaryWindow: &domain.CodexUsageWindow{UsedPercent: 100, LimitWindowSeconds: 604800, ResetAt: failedAt.Add(72 * time.Hour).Unix()}}}
		}, petRateLimitCooldownCap},
		{"full window but the cache says allowed and not reached", func(failedAt time.Time) []domain.CodexRateLimit {
			return []domain.CodexRateLimit{{ID: "codex", Name: "Codex", Allowed: true, LimitReached: false,
				PrimaryWindow: &domain.CodexUsageWindow{UsedPercent: 100, LimitWindowSeconds: 18000, ResetAt: failedAt.Add(2 * time.Hour).Unix()}}}
		}, petRateLimitBackoffBase},
		{"full window with both flags set still counts as reached", func(failedAt time.Time) []domain.CodexRateLimit {
			return []domain.CodexRateLimit{{ID: "codex", Name: "Codex", Allowed: true, LimitReached: true,
				PrimaryWindow: &domain.CodexUsageWindow{UsedPercent: 100, LimitWindowSeconds: 18000, ResetAt: failedAt.Add(2 * time.Hour).Unix()}}}
		}, 2 * time.Hour},
		{"full window with neither flag set", func(failedAt time.Time) []domain.CodexRateLimit {
			return []domain.CodexRateLimit{{ID: "codex", Name: "Codex",
				PrimaryWindow: &domain.CodexUsageWindow{UsedPercent: 100, LimitWindowSeconds: 18000, ResetAt: failedAt.Add(2 * time.Hour).Unix()}}}
		}, 2 * time.Hour},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			f := newCooldownFixture(t, nil)
			f.sendAndSettle(t, "第一条")
			failedAt := f.clock.Now().Truncate(time.Second)
			identity := f.seedCodexTurn(t, "limited", "account-a", "gpt-limited", domain.TurnFailed, syntheticUsageLimitError, failedAt)
			if limits := test.limits(failedAt); limits != nil {
				f.setCodexUsage(t, "account-a", limits...)
			}
			if until := f.service.petModelCooldowns(f.ctx, failedAt.Add(time.Second))[identity]; !until.Equal(failedAt.Add(test.want)) {
				t.Fatalf("cooldown ends %s after the failure, want %s", until.Sub(failedAt), test.want)
			}
			if cooling := f.service.petModelCooldowns(f.ctx, failedAt.Add(test.want)); len(cooling) != 0 {
				t.Fatalf("still cooling at the end of the cooldown: %v", cooling)
			}
		})
	}
}

// A limit is forgotten as soon as the same model and account answers again,
// or fails for another reason: only the latest result counts.
func TestPetCooldownEndsWithALaterResult(t *testing.T) {
	cases := []struct {
		name        string
		laterStatus domain.TurnStatus
		laterError  string
		wantCooling bool
	}{
		{"later success", domain.TurnSucceeded, "", false},
		{"later ordinary failure", domain.TurnFailed, "tool execution failed: compile error", false},
		{"later authentication failure", domain.TurnFailed, "API error: status code 401 Unauthorized", false},
		{"later rate limit", domain.TurnFailed, "429 Too Many Requests", true},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			f := newCooldownFixture(t, nil)
			f.sendAndSettle(t, "第一条")
			now := f.clock.Now()
			identity := f.seedCodexTurn(t, "limited", "account-a", "gpt-same", domain.TurnFailed, syntheticUsageLimitError, now)
			f.seedCodexTurn(t, "later", "account-a", "gpt-same", test.laterStatus, test.laterError, now.Add(time.Minute))
			cooling := f.service.petModelCooldowns(f.ctx, now.Add(2*time.Minute))
			if _, ok := cooling[identity]; ok != test.wantCooling {
				t.Fatalf("cooling=%v, want cooling=%v", cooling, test.wantCooling)
			}
		})
	}
}

// Inside one Round a later batch also stays away from a fallback that already
// failed in this Round, even though an authentication failure starts no
// cooldown: it goes to the model that answered.
func TestPetSameRoundLaterBatchSkipsModelsAlreadyFailedInRound(t *testing.T) {
	const first, second = "model-pet-fallback-1", "model-pet-fallback-2"
	f := newCooldownFixture(t, map[string]error{
		"model-pet-task": errors.New(syntheticUsageLimitError),
		first:            errors.New("API error: status code 401 Unauthorized"),
	}, first, second)
	f.executor.holdModel = second
	firstTurn, err := f.service.SubmitMessage(f.ctx, petTaskID, "主人第一条消息")
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-f.executor.started:
	case <-time.After(15 * time.Second):
		t.Fatal("second fallback turn never reached the backend")
	}
	if _, err := f.service.SubmitMessage(f.ctx, petTaskID, "主人第二条消息"); err != nil {
		t.Fatal(err)
	}
	f.clock.Advance(time.Second)
	close(f.executor.release)
	f.settledCalls(t, f.model.ID, first, second, second)
	waitForRoundTerminal(t, f.petTaskFixture, firstTurn.RoundID)
	for _, turn := range f.mainTurns(t) {
		if turn.RoundID != firstTurn.RoundID {
			t.Fatalf("turn %s ran in Round %s, want %s", turn.ID, turn.RoundID, firstTurn.RoundID)
		}
	}
	f.assertDeliveredOnce(t, "主人第一条消息")
	f.assertDeliveredOnce(t, "主人第二条消息")
}

// A failover goes to a model that is not cooling when there is one, so the
// conversation names the model that actually ran.
func TestPetFailoverPrefersModelThatIsNotCooling(t *testing.T) {
	const first, second = "model-pet-fallback-1", "model-pet-fallback-2"
	f := newCooldownFixture(t, map[string]error{
		"model-pet-task": errors.New("API error: status code 401 Unauthorized"),
		first:            errors.New("429 Too Many Requests"),
	}, first, second)
	f.sendAndSettle(t, "第一条")
	f.wantCalls(t, f.model.ID, first, second)
	// The primary fails on authentication again; the first fallback is the one
	// cooling down.
	f.sendAndSettle(t, "第二条")
	f.settledCalls(t, f.model.ID, first, second, f.model.ID, second)
	if failovers, skips := f.failoverNotes(t); failovers != 3 || skips != 0 {
		t.Fatalf("failover notes=%d cooldown notes=%d, want 3 and 0", failovers, skips)
	}
	f.assertDeliveredOnce(t, "第二条")
}

// lastFailoverNote returns the newest failover note that followed a failed
// request (not a cooldown skip).
func (f *cooldownFixture) lastFailoverNote(t *testing.T) domain.ConversationItem {
	t.Helper()
	page, err := f.database.ConversationPageForAgent(f.ctx, petTaskID, "main", 0, 0, 300, nil)
	if err != nil {
		t.Fatal(err)
	}
	var last domain.ConversationItem
	for _, item := range page.Items {
		if preemptive, _ := item.Payload["preemptive"].(bool); item.Kind == "model_failover" && !preemptive {
			if last.ID == "" || item.Sequence > last.Sequence {
				last = item
			}
		}
	}
	if last.ID == "" {
		t.Fatal("no failover note")
	}
	return last
}

// threeFallbackFixture reproduces the review finding: the primary was limited
// in an earlier Round, so the next Round skips it, and then all three
// fallbacks fail on errors that allow a switch.
func threeFallbackFixture(t *testing.T) (*cooldownFixture, []string) {
	t.Helper()
	fallbacks := []string{"model-pet-fallback-1", "model-pet-fallback-2", "model-pet-fallback-3"}
	f := newCooldownFixture(t, map[string]error{"model-pet-task": errors.New(syntheticUsageLimitError)}, fallbacks...)
	f.sendAndSettle(t, "第一条")
	f.wantCalls(t, f.model.ID, fallbacks[0])
	f.executor.setFailure(fallbacks[0], errors.New("429 Too Many Requests"))
	f.executor.setFailure(fallbacks[1], errors.New("API error: status code 401 Unauthorized"))
	f.executor.setFailure(fallbacks[2], errors.New("usage_limit_reached"))
	return f, fallbacks
}

// With three fallbacks the Round reaches the fallback limit before it gets
// back to the primary it skipped. The primary is not a fourth fallback: it was
// not tried in this Round, so it still gets its one request, and here it has
// recovered and answers.
func TestPetReturnsToSkippedPrimaryAfterThreeFallbacksFail(t *testing.T) {
	f, fallbacks := threeFallbackFixture(t)
	primary := f.model.ID
	f.executor.setFailure(primary, nil)
	f.sendAndSettle(t, "第二条")
	f.settledCalls(t, primary, fallbacks[0], fallbacks[0], fallbacks[1], fallbacks[2], primary)

	f.assertDeliveredOnce(t, "第一条")
	f.assertDeliveredOnce(t, "第二条")
	if got := f.executor.promptsContaining("第二条"); got != 4 {
		t.Fatalf("second message reached the backend %d times, want once per model", got)
	}
	turns := f.mainTurns(t)
	if last := turns[len(turns)-1]; len(turns) != 6 || last.Status != domain.TurnSucceeded {
		t.Fatalf("turns=%d last=%#v", len(turns), last)
	}
	f.assertPrimaryConfigUntouched(t)

	// The note says the Turn went back to the primary, not to "fallback 1".
	note := f.lastFailoverNote(t)
	if ordinal, _ := note.Payload["fallback_ordinal"].(float64); ordinal != 0 || note.Payload["to_primary"] != true ||
		note.Payload["to_model_id"] != primary || !strings.Contains(note.Summary, "主模型") || strings.Contains(note.Summary, "备用模型「"+f.model.DisplayName+"」") {
		t.Fatalf("return-to-primary note=%q payload=%v", note.Summary, note.Payload)
	}
}

// Same Round shape, but the primary is still limited: it is tried once, the
// Turn fails, and nothing is requested again.
func TestPetSkippedPrimaryIsTriedOnceWhenEverythingFails(t *testing.T) {
	f, fallbacks := threeFallbackFixture(t)
	primary := f.model.ID
	f.sendAndSettle(t, "第二条")
	f.settledCalls(t, primary, fallbacks[0], fallbacks[0], fallbacks[1], fallbacks[2], primary)

	if got := f.executor.promptsContaining("第二条"); got != 4 {
		t.Fatalf("second message reached the backend %d times, want once per model", got)
	}
	turns := f.mainTurns(t)
	if len(turns) != 6 {
		t.Fatalf("turns=%d, want 6", len(turns))
	}
	last := turns[len(turns)-1]
	if last.Status != domain.TurnFailed || !strings.Contains(last.Error, "主模型和备用模型均不可用（本 Round 已尝试 4 个模型）") {
		t.Fatalf("last turn=%#v", last)
	}
	for _, turn := range turns {
		if turn.Status == domain.TurnSucceeded && strings.Contains(turn.Instruction, "第二条") {
			t.Fatalf("second message was answered by %s although every model failed", turn.ID)
		}
	}
	f.assertDeliveredOnce(t, "第一条")
	f.assertPrimaryConfigUntouched(t)
}

// An error that does not allow a switch still ends the Turn where it happens:
// the skipped primary is not used to get around it.
func TestPetSkippedPrimaryNotUsedAfterOrdinaryError(t *testing.T) {
	f, fallbacks := threeFallbackFixture(t)
	primary := f.model.ID
	f.executor.setFailure(primary, nil)
	f.executor.setFailure(fallbacks[2], errors.New("tool execution failed: compile error"))
	f.sendAndSettle(t, "第二条")
	f.settledCalls(t, primary, fallbacks[0], fallbacks[0], fallbacks[1], fallbacks[2])
	turns := f.mainTurns(t)
	if last := turns[len(turns)-1]; last.Status != domain.TurnFailed {
		t.Fatalf("last turn=%#v", last)
	}
}

// seedRoundFailure records a failed Turn of the given Round on a provider
// model, the way an earlier failover attempt leaves it behind.
func (f *cooldownFixture) seedRoundFailure(t *testing.T, round domain.Turn, modelID, failure string) {
	t.Helper()
	base, err := f.database.RuntimeSnapshot(f.ctx, round.RuntimeConfigSnapshotID)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := base
	snapshot.ID = "runtime-seeded-" + modelID
	snapshot.ModelID = modelID
	snapshot.WireModel = modelID
	if err := f.database.CreateRuntimeSnapshot(f.ctx, snapshot); err != nil {
		t.Fatal(err)
	}
	turns := f.mainTurns(t)
	now := f.clock.Now()
	if err := f.database.CreateTurn(f.ctx, domain.Turn{
		ID: "turn-seeded-" + modelID, TaskID: petTaskID, RoundID: round.RoundID, AgentID: "main",
		Sequence: turns[len(turns)-1].Sequence + 1, InputMessageID: round.InputMessageID, Status: domain.TurnFailed,
		Error: failure, RuntimeConfigSnapshotID: snapshot.ID, Attempt: 1, QueuedAt: now, FinishedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
}

// The fallback limit itself stays: once three fallbacks failed in a Round, an
// untried fallback is not a fourth one, and a primary that already failed in
// this Round is not tried again. Only an untried primary is still allowed.
func TestPetFallbackLimitOnlyExemptsUntriedPrimary(t *testing.T) {
	const authFailure = "API error: status code 401 Unauthorized"
	old := []string{"model-pet-old-1", "model-pet-old-2", "model-pet-old-3"}
	setup := func(t *testing.T) (*cooldownFixture, domain.Task, domain.Turn) {
		t.Helper()
		f := newCooldownFixture(t, nil, "model-pet-fallback-1")
		for _, id := range old {
			f.addProviderModel(t, id)
		}
		turn := f.sendAndSettle(t, "第一条")
		task, err := f.database.Task(f.ctx, petTaskID)
		if err != nil {
			t.Fatal(err)
		}
		return f, task, turn
	}
	snapshotOf := func(t *testing.T, f *cooldownFixture, modelID string) domain.RuntimeConfigSnapshot {
		t.Helper()
		snapshot, err := f.database.RuntimeSnapshot(f.ctx, "runtime-seeded-"+modelID)
		if err != nil {
			t.Fatal(err)
		}
		return snapshot
	}
	t.Run("untried primary is the only candidate", func(t *testing.T) {
		f, task, turn := setup(t)
		// Three fallbacks of an earlier configuration failed in this Round;
		// the Turn is on the third. The current chain has an untried fallback.
		for _, id := range old {
			f.seedRoundFailure(t, turn, id, authFailure)
		}
		candidate, ok := f.service.nextFailoverCandidate(f.ctx, task, turn, snapshotOf(t, f, old[2]))
		if !ok || candidate.Snapshot.ModelID != f.model.ID || !candidate.ReturnToPrimary {
			t.Fatalf("candidate=%#v ok=%v, want the untried primary", candidate, ok)
		}
	})
	t.Run("primary that already failed is not retried", func(t *testing.T) {
		f, task, turn := setup(t)
		for _, id := range old {
			f.seedRoundFailure(t, turn, id, authFailure)
		}
		f.seedRoundFailure(t, turn, f.model.ID, authFailure)
		if candidate, ok := f.service.nextFailoverCandidate(f.ctx, task, turn, snapshotOf(t, f, old[2])); ok {
			t.Fatalf("candidate=%#v, want none: the untried fallback would be a fourth one", candidate)
		}
	})
	t.Run("primary that is the current model is not retried", func(t *testing.T) {
		f, task, turn := setup(t)
		for _, id := range old {
			f.seedRoundFailure(t, turn, id, authFailure)
		}
		primary, err := f.database.RuntimeSnapshot(f.ctx, turn.RuntimeConfigSnapshotID)
		if err != nil {
			t.Fatal(err)
		}
		if candidate, ok := f.service.nextFailoverCandidate(f.ctx, task, turn, primary); ok {
			t.Fatalf("candidate=%#v, want none", candidate)
		}
	})
}

// A cached usage row written without the allowed/limit_reached flags, or with
// a missing window, must still be read: absent flags decode as false and the
// windows decide.
func TestPetCooldownReadsCachedUsageWithoutFlags(t *testing.T) {
	f := newCooldownFixture(t, nil)
	f.sendAndSettle(t, "第一条")
	failedAt := f.clock.Now().Truncate(time.Second)
	identity := f.seedCodexTurn(t, "limited", "account-a", "gpt-limited", domain.TurnFailed, syntheticUsageLimitError, failedAt)
	f.setCodexUsage(t, "account-a")
	raw, err := sql.Open("sqlite", f.databasePath+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { raw.Close() })
	setUsage := func(usageJSON string) {
		t.Helper()
		result, err := raw.ExecContext(f.ctx, `UPDATE codex_accounts SET usage_json=? WHERE id=?`, usageJSON, "account-a")
		if err != nil {
			t.Fatal(err)
		}
		if changed, _ := result.RowsAffected(); changed != 1 {
			t.Fatalf("usage rows changed=%d", changed)
		}
	}
	cooldown := func() time.Duration {
		t.Helper()
		until, ok := f.service.petModelCooldowns(f.ctx, failedAt.Add(time.Second))[identity]
		if !ok {
			t.Fatal("the limited account is not cooling")
		}
		return until.Sub(failedAt)
	}
	resetAt := failedAt.Add(2 * time.Hour).Unix()

	setUsage(fmt.Sprintf(`{"rate_limits":[{"id":"codex","name":"Codex","primary_window":{"used_percent":100,"limit_window_seconds":18000,"reset_at":%d}}]}`, resetAt))
	if got := cooldown(); got != 2*time.Hour {
		t.Fatalf("usage without flags: cooldown=%s, want 2h", got)
	}
	for name, usageJSON := range map[string]string{
		"empty object":         `{}`,
		"null rate limits":     `{"rate_limits":null}`,
		"limit with no data":   `{"rate_limits":[{"id":"codex"}]}`,
		"window without reset": `{"rate_limits":[{"id":"codex","limit_reached":true,"primary_window":{"used_percent":100}}]}`,
		"empty text":           ``,
	} {
		setUsage(usageJSON)
		if got := cooldown(); got != petRateLimitBackoffBase {
			t.Fatalf("%s: cooldown=%s, want the short backoff", name, got)
		}
	}
}

// Only failures inside the history window count towards the backoff. A limit
// from more than six hours ago followed by a fresh one starts again at five
// minutes instead of doubling.
func TestPetBackoffIgnoresFailuresOutsideHistoryWindow(t *testing.T) {
	f := newCooldownFixture(t, nil)
	f.sendAndSettle(t, "第一条")
	failedAt := f.clock.Now().Truncate(time.Second)
	f.seedCodexTurn(t, "old", "account-a", "gpt-limited", domain.TurnFailed, syntheticUsageLimitError, failedAt.Add(-petRateLimitCooldownCap-time.Hour))
	identity := f.seedCodexTurn(t, "fresh", "account-a", "gpt-limited", domain.TurnFailed, syntheticUsageLimitError, failedAt)
	until, ok := f.service.petModelCooldowns(f.ctx, failedAt.Add(time.Second))[identity]
	if !ok || until.Sub(failedAt) != petRateLimitBackoffBase {
		t.Fatalf("cooldown=%s cooling=%v, want %s", until.Sub(failedAt), ok, petRateLimitBackoffBase)
	}

	// Two failures that are both inside the window do double.
	identity = f.seedCodexTurn(t, "again", "account-a", "gpt-limited", domain.TurnFailed, syntheticUsageLimitError, failedAt.Add(10*time.Minute))
	until, ok = f.service.petModelCooldowns(f.ctx, failedAt.Add(11*time.Minute))[identity]
	if !ok || until.Sub(failedAt.Add(10*time.Minute)) != 2*petRateLimitBackoffBase {
		t.Fatalf("cooldown after two recent failures=%s cooling=%v", until.Sub(failedAt.Add(10*time.Minute)), ok)
	}
}

// Outside the new return path nothing about the chosen candidate changes: a
// Turn whose model is not in the configured chain still moves to the primary
// as an ordinary switch, for the pet and for a channel Task, and a channel
// Task gets no exemption from the fallback limit.
func TestFailoverToPrimaryFromUnlistedModelIsUnchanged(t *testing.T) {
	const authFailure = "API error: status code 401 Unauthorized"
	old := []string{"model-pet-old-1", "model-pet-old-2", "model-pet-old-3"}
	t.Run("pet", func(t *testing.T) {
		f := newCooldownFixture(t, nil, "model-pet-fallback-1")
		f.addProviderModel(t, old[0])
		turn := f.sendAndSettle(t, "第一条")
		task, err := f.database.Task(f.ctx, petTaskID)
		if err != nil {
			t.Fatal(err)
		}
		f.seedRoundFailure(t, turn, old[0], authFailure)
		unlisted, err := f.database.RuntimeSnapshot(f.ctx, "runtime-seeded-"+old[0])
		if err != nil {
			t.Fatal(err)
		}
		candidate, ok := f.service.nextFailoverCandidate(f.ctx, task, turn, unlisted)
		if !ok || candidate.Snapshot.ModelID != f.model.ID || candidate.ReturnToPrimary || candidate.CoolingRetry || candidate.Ordinal != 0 {
			t.Fatalf("candidate=%#v ok=%v", candidate, ok)
		}
	})
	t.Run("channel", func(t *testing.T) {
		f := newCooldownFixture(t, nil)
		fallback := f.addProviderModel(t, "model-channel-fallback")
		for _, id := range old {
			f.addProviderModel(t, id)
		}
		task, _ := f.createChannelHostTask(t, f.model, map[string]any{
			"model_source": "provider", "model_id": f.model.ID,
			"fallback_models": []any{map[string]any{"model_source": "provider", "model_id": fallback.ID}},
		})
		agent, err := f.database.TaskAgent(f.ctx, task.ID, "main")
		if err != nil {
			t.Fatal(err)
		}
		base, err := f.database.RuntimeSnapshot(f.ctx, agent.RuntimeConfigSnapshotID)
		if err != nil {
			t.Fatal(err)
		}
		unlisted := base
		unlisted.ID, unlisted.ModelID, unlisted.WireModel = "runtime-channel-unlisted", old[0], old[0]
		if err := f.database.CreateRuntimeSnapshot(f.ctx, unlisted); err != nil {
			t.Fatal(err)
		}
		// No Round: only the current model counts as attempted.
		turn := domain.Turn{ID: "turn-channel-probe", TaskID: task.ID, AgentID: "main"}
		candidate, ok := f.service.nextFailoverCandidate(f.ctx, task, turn, unlisted)
		if !ok || candidate.Snapshot.ModelID != f.model.ID || candidate.ReturnToPrimary || candidate.CoolingRetry || candidate.Ordinal != 0 {
			t.Fatalf("candidate=%#v ok=%v", candidate, ok)
		}

		// Three failed fallbacks in one channel Round end the chain, even with
		// the primary untried.
		if _, err := f.service.StartTask(f.ctx, task.ID); err != nil {
			t.Fatal(err)
		}
		first, err := f.service.SubmitMessage(f.ctx, task.ID, "群里来了一条消息")
		if err != nil {
			t.Fatal(err)
		}
		waitForRoundTerminal(t, f.petTaskFixture, first.RoundID)
		now := f.clock.Now()
		for index, id := range old {
			snapshot := base
			snapshot.ID, snapshot.ModelID, snapshot.WireModel = "runtime-channel-"+id, id, id
			if err := f.database.CreateRuntimeSnapshot(f.ctx, snapshot); err != nil {
				t.Fatal(err)
			}
			if err := f.database.CreateTurn(f.ctx, domain.Turn{
				ID: "turn-channel-" + id, TaskID: task.ID, RoundID: first.RoundID, AgentID: "main",
				Sequence: first.Sequence + 10 + index, InputMessageID: first.InputMessageID, Status: domain.TurnFailed,
				Error: authFailure, RuntimeConfigSnapshotID: snapshot.ID, Attempt: 1, QueuedAt: now, FinishedAt: now,
			}); err != nil {
				t.Fatal(err)
			}
		}
		current, err := f.database.RuntimeSnapshot(f.ctx, "runtime-channel-"+old[2])
		if err != nil {
			t.Fatal(err)
		}
		if candidate, ok := f.service.nextFailoverCandidate(f.ctx, task, first, current); ok {
			t.Fatalf("channel candidate past the fallback limit=%#v", candidate)
		}
	})
}
