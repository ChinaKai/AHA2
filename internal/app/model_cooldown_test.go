package app

import (
	"context"
	"errors"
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
	// afterCall runs after each request, before its result is returned.
	afterCall func(modelID string)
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
	afterCall := executor.afterCall
	executor.mu.Unlock()
	if afterCall != nil {
		defer afterCall(request.Model.ID)
	}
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

const (
	chainFallback1 = "model-pet-fallback-1"
	chainFallback2 = "model-pet-fallback-2"
	chainFallback3 = "model-pet-fallback-3"
)

// newChainFixture starts a pet Task with the full chain 0 → 1 → 2 → 3, where
// 0 is the fixture model.
func newChainFixture(t *testing.T, failures map[string]error) *cooldownFixture {
	t.Helper()
	return newCooldownFixture(t, failures, chainFallback1, chainFallback2, chainFallback3)
}

// currentModel is the model the Task's next Round starts on.
func (f *cooldownFixture) currentModel(t *testing.T, taskID string) domain.RuntimeConfigSnapshot {
	t.Helper()
	agent, err := f.database.TaskAgent(f.ctx, taskID, "main")
	if err != nil {
		t.Fatal(err)
	}
	task, err := f.database.Task(f.ctx, taskID)
	if err != nil {
		t.Fatal(err)
	}
	if task.RuntimeConfigSnapshotID != agent.RuntimeConfigSnapshotID {
		t.Fatalf("task snapshot %q and main agent snapshot %q disagree", task.RuntimeConfigSnapshotID, agent.RuntimeConfigSnapshotID)
	}
	snapshot, err := f.database.RuntimeSnapshot(f.ctx, agent.RuntimeConfigSnapshotID)
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func (f *cooldownFixture) wantCurrentModel(t *testing.T, taskID, modelID string) {
	t.Helper()
	if got := f.currentModel(t, taskID).ModelID; got != modelID {
		t.Fatalf("current model of %s=%q, want %q", taskID, got, modelID)
	}
}

func providerIdentity(modelID string) string { return "provider|" + modelID }

func (f *cooldownFixture) cooldownRows(t *testing.T) map[string]domain.ModelCooldown {
	t.Helper()
	rows, err := f.database.ModelCooldowns(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func (f *cooldownFixture) wantCooling(t *testing.T, cooling []string, notCooling ...string) {
	t.Helper()
	active := f.service.activeModelCooldowns(f.ctx, f.clock.Now())
	for _, modelID := range cooling {
		if _, ok := active[providerIdentity(modelID)]; !ok {
			t.Fatalf("%s is not cooling; active=%v", modelID, active)
		}
	}
	for _, modelID := range notCooling {
		if _, ok := active[providerIdentity(modelID)]; ok {
			t.Fatalf("%s is cooling; active=%v", modelID, active)
		}
	}
}

func (f *cooldownFixture) seedCooldown(t *testing.T, modelID string, until time.Time) {
	t.Helper()
	if err := f.database.UpsertModelCooldown(f.ctx, domain.ModelCooldown{
		ModelIdentity: providerIdentity(modelID), ModelSource: domain.ModelSourceProvider, ModelID: modelID,
		ProviderID: f.provider.ID, CooldownUntil: until, Reason: "限速或额度不足", ConsecutiveFailures: 1, UpdatedAt: f.clock.Now(),
	}); err != nil {
		t.Fatal(err)
	}
}

// The core path the owner agreed on:
// 0 fails → 1 (and the next Round stays on 1, even after 0 cooled down)
// → 1 fails while 0 is cooling → 2 → 2 fails after 0 cooled down → back to 0.
func TestChainStickyFailoverWalksZeroOneTwoBackToZero(t *testing.T) {
	primary := "model-pet-task"
	f := newChainFixture(t, map[string]error{primary: errors.New(syntheticUsageLimitError)})

	// Round 1: 0 hits its limit, 1 answers. The Task now runs on 1.
	f.sendAndSettle(t, "第一条")
	f.wantCalls(t, primary, chainFallback1)
	f.wantCurrentModel(t, petTaskID, chainFallback1)
	f.wantCooling(t, []string{primary}, chainFallback1)

	// Round 2: sticky on 1, no request to the cooling primary.
	f.sendAndSettle(t, "第二条")
	f.settledCalls(t, primary, chainFallback1, chainFallback1)

	// Round 3: 1 fails. 0 is still cooling, so the head-first scan picks 2.
	f.executor.setFailure(chainFallback1, errors.New("429 Too Many Requests"))
	f.sendAndSettle(t, "第三条")
	f.settledCalls(t, primary, chainFallback1, chainFallback1, chainFallback1, chainFallback2)
	f.wantCurrentModel(t, petTaskID, chainFallback2)
	f.wantCooling(t, []string{primary, chainFallback1}, chainFallback2)

	// While 2 keeps working the Task never goes back by itself, even once
	// the primary's cooldown has ended.
	f.clock.Advance(modelCooldownBackoffBase + time.Minute)
	f.executor.setFailure(primary, nil)
	f.sendAndSettle(t, "第四条")
	f.settledCalls(t, primary, chainFallback1, chainFallback1, chainFallback1, chainFallback2, chainFallback2)
	f.wantCurrentModel(t, petTaskID, chainFallback2)

	// Round 5: 2 fails; 0 has cooled down and is first in the chain.
	f.executor.setFailure(chainFallback2, errors.New("usage_limit_reached"))
	f.sendAndSettle(t, "第五条")
	f.settledCalls(t, primary, chainFallback1, chainFallback1, chainFallback1, chainFallback2, chainFallback2, chainFallback2, primary)
	f.wantCurrentModel(t, petTaskID, primary)
	rows := f.cooldownRows(t)
	if _, ok := rows[providerIdentity(primary)]; ok {
		t.Fatalf("the primary answered but its cooldown row stayed: %#v", rows)
	}
	if _, ok := rows[providerIdentity(chainFallback2)]; !ok {
		t.Fatalf("fallback 2 failed but has no cooldown row: %#v", rows)
	}
	for _, content := range []string{"第一条", "第二条", "第三条", "第四条", "第五条"} {
		f.assertDeliveredOnce(t, content)
	}
	note := lastFailoverNote(t, f)
	if toPrimary, _ := note.Payload["to_primary"].(bool); !toPrimary || !strings.Contains(note.Summary, "主模型") {
		t.Fatalf("last failover note=%#v", note)
	}
}

func lastFailoverNote(t *testing.T, f *cooldownFixture) domain.ConversationItem {
	t.Helper()
	page, err := f.database.ConversationPageForAgent(f.ctx, petTaskID, "main", 0, 0, 300, nil)
	if err != nil {
		t.Fatal(err)
	}
	var last domain.ConversationItem
	for _, item := range page.Items {
		if item.Kind == "model_failover" && (last.ID == "" || item.Sequence > last.Sequence) {
			last = item
		}
	}
	if last.ID == "" {
		t.Fatal("no failover note")
	}
	return last
}

// Running on 3, 3 fails while 0, 1 and 2 are all cooling: the Round ends
// without another request (no retry of the cooling primary), and the Task
// points back at 0 for the next Round. The failure lists every cooldown.
func TestChainExhaustedOnSlotThreeFailsWithoutRetryAndResetsToPrimary(t *testing.T) {
	primary := "model-pet-task"
	f := newChainFixture(t, map[string]error{
		primary:        errors.New(syntheticUsageLimitError),
		chainFallback1: errors.New("429 Too Many Requests"),
		chainFallback2: errors.New("API error: status code 401 Unauthorized"),
	})
	f.sendAndSettle(t, "第一条")
	f.settledCalls(t, primary, chainFallback1, chainFallback2, chainFallback3)
	f.wantCurrentModel(t, petTaskID, chainFallback3)
	f.wantCooling(t, []string{primary, chainFallback1, chainFallback2}, chainFallback3)

	f.executor.setFailure(chainFallback3, errors.New("usage_limit_reached"))
	round := f.sendAndSettle(t, "第二条")
	f.settledCalls(t, primary, chainFallback1, chainFallback2, chainFallback3, chainFallback3)

	turns := f.mainTurns(t)
	last := turns[len(turns)-1]
	if last.RoundID != round.RoundID || last.Status != domain.TurnFailed {
		t.Fatalf("last turn=%#v", last)
	}
	for _, want := range []string{"主模型和备用模型均不可用", "不再重试", "主模型「" + f.model.DisplayName + "」", "冷却至", "备用 3「" + chainFallback3 + "」本 Round 已失败", "复位回主模型"} {
		if !strings.Contains(last.Error, want) {
			t.Fatalf("failure %q does not mention %q", last.Error, want)
		}
	}
	f.wantCurrentModel(t, petTaskID, primary)
	current := f.currentModel(t, petTaskID)
	if current.Fallback || current.ReasoningEffort != petTaskReasoningEffort {
		t.Fatalf("reset primary snapshot=%#v", current)
	}
}

// One Round tries each model at most once, even when a cooldown ends while
// the Round is still running: here every request takes longer than the
// longest backoff, yet the Round stops after 0, 1, 2 and 3.
func TestChainSameRoundTriesEachModelOnce(t *testing.T) {
	primary := "model-pet-task"
	limit := errors.New(syntheticUsageLimitError)
	f := newChainFixture(t, map[string]error{primary: limit, chainFallback1: limit, chainFallback2: limit, chainFallback3: limit})
	f.executor.afterCall = func(string) { f.clock.Advance(modelCooldownBackoffMax + time.Minute) }
	f.sendAndSettle(t, "第一条")
	f.settledCalls(t, primary, chainFallback1, chainFallback2, chainFallback3)
	turns := f.mainTurns(t)
	if len(turns) != 4 || turns[3].Status != domain.TurnFailed {
		t.Fatalf("turns=%#v", turns)
	}
}

// A model the owner picks on the Task page is sticky. Only its own limit moves
// the Task, through the chain from the head, skipping cooling models and the
// failed model itself.
func TestChainManualModelIsStickyAndFailsOverThroughChain(t *testing.T) {
	primary := "model-pet-task"
	f := newChainFixture(t, nil)
	manual := f.addProviderModel(t, "model-owner-pick")
	f.sendAndSettle(t, "第一条")
	if _, err := f.service.UpdateAgentConfig(f.ctx, petTaskID, "main", UpdateAgentConfigInput{
		ModelSource: domain.ModelSourceProvider, ModelID: manual.ID,
	}); err != nil {
		t.Fatal(err)
	}
	f.sendAndSettle(t, "第二条")
	f.sendAndSettle(t, "第三条")
	f.settledCalls(t, primary, manual.ID, manual.ID)
	f.wantCurrentModel(t, petTaskID, manual.ID)

	// The primary is cooling (for example after another Task's failure), so
	// the manual model's limit moves the Task to fallback 1.
	f.seedCooldown(t, primary, f.clock.Now().Add(10*time.Minute))
	f.executor.setFailure(manual.ID, errors.New("429 Too Many Requests"))
	f.sendAndSettle(t, "第四条")
	f.settledCalls(t, primary, manual.ID, manual.ID, manual.ID, chainFallback1)
	f.wantCurrentModel(t, petTaskID, chainFallback1)
	f.wantCooling(t, []string{primary, manual.ID})
}

// With the primary usable, a manual model's limit goes to the primary first.
func TestChainManualModelFailsOverToUsablePrimaryFirst(t *testing.T) {
	primary := "model-pet-task"
	f := newChainFixture(t, nil)
	manual := f.addProviderModel(t, "model-owner-pick")
	if _, err := f.service.UpdateAgentConfig(f.ctx, petTaskID, "main", UpdateAgentConfigInput{
		ModelSource: domain.ModelSourceProvider, ModelID: manual.ID,
	}); err != nil {
		t.Fatal(err)
	}
	f.executor.setFailure(manual.ID, errors.New("API error: status code 401 Unauthorized"))
	f.sendAndSettle(t, "第一条")
	f.settledCalls(t, manual.ID, primary)
	f.wantCurrentModel(t, petTaskID, primary)
}

// An ordinary error neither switches nor writes a cooldown.
func TestChainOrdinaryErrorDoesNotCoolDown(t *testing.T) {
	primary := "model-pet-task"
	f := newChainFixture(t, map[string]error{primary: errors.New("exit status 2: tool crashed")})
	f.sendAndSettle(t, "第一条")
	f.settledCalls(t, primary)
	if rows := f.cooldownRows(t); len(rows) != 0 {
		t.Fatalf("ordinary error wrote cooldowns: %#v", rows)
	}
	f.wantCurrentModel(t, petTaskID, primary)
}

// Without a quota reset time the cooldown is 5, 10, 20, then 30 minutes and
// stays at 30. A cached Codex reset time is used as is.
func TestModelCooldownDurations(t *testing.T) {
	f := newChainFixture(t, nil)
	f.sendAndSettle(t, "第一条")
	snapshot := f.currentModel(t, petTaskID)
	cause := errors.New(syntheticUsageLimitError)
	for index, want := range []time.Duration{5, 10, 20, 30, 30} {
		now := f.clock.Now()
		row, ok := f.service.recordModelCooldown(f.ctx, snapshot, cause, now)
		if !ok || row.CooldownUntil.Sub(now) != want*time.Minute || row.ConsecutiveFailures != index+1 ||
			row.ResetSource != domain.ModelCooldownResetBackoff {
			t.Fatalf("failure %d: row=%#v, want %v", index+1, row, want*time.Minute)
		}
		f.clock.Advance(time.Second)
	}
	// A streak whose cooldown ended long ago starts over.
	f.clock.Advance(modelCooldownStreakWindow + time.Hour)
	if row, _ := f.service.recordModelCooldown(f.ctx, snapshot, cause, f.clock.Now()); row.ConsecutiveFailures != 1 {
		t.Fatalf("stale streak continued: %#v", row)
	}

	// Codex quota reset time.
	identity := f.seedCodexTurn(t, "quota", "account-quota", "gpt-quota", domain.TurnFailed, syntheticUsageLimitError, f.clock.Now())
	resetAt := f.clock.Now().Add(3 * time.Hour).Truncate(time.Second)
	f.setCodexUsage(t, "account-quota", domain.CodexRateLimit{ID: "codex", LimitReached: true,
		PrimaryWindow: &domain.CodexUsageWindow{UsedPercent: 100, LimitWindowSeconds: 18000, ResetAt: resetAt.Unix()}})
	official, err := f.database.RuntimeSnapshot(f.ctx, "runtime-quota")
	if err != nil {
		t.Fatal(err)
	}
	row, ok := f.service.recordModelCooldown(f.ctx, official, cause, f.clock.Now())
	if !ok || row.ModelIdentity != identity || !row.CooldownUntil.Equal(resetAt) || row.ResetSource != domain.ModelCooldownResetQuota ||
		row.CodexAccountID != "account-quota" {
		t.Fatalf("quota row=%#v, want reset at %v", row, resetAt)
	}
	// A cache that says requests are allowed is not a reset time.
	f.setCodexUsage(t, "account-quota", domain.CodexRateLimit{ID: "codex", Allowed: true,
		PrimaryWindow: &domain.CodexUsageWindow{UsedPercent: 100, ResetAt: resetAt.Unix()}})
	if row, _ := f.service.recordModelCooldown(f.ctx, official, cause, f.clock.Now()); row.ResetSource != domain.ModelCooldownResetBackoff {
		t.Fatalf("allowed cache used as reset time: %#v", row)
	}
}

// The cooldown table and the Task's current model survive a service restart.
func TestChainStickyModelAndCooldownSurviveRestart(t *testing.T) {
	primary := "model-pet-task"
	f := newChainFixture(t, map[string]error{primary: errors.New(syntheticUsageLimitError)})
	f.sendAndSettle(t, "第一条")
	f.wantCalls(t, primary, chainFallback1)
	if err := f.service.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	executor := newCooldownExecutor(nil)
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
	if _, ok := restarted.activeModelCooldowns(f.ctx, f.clock.Now())[providerIdentity(primary)]; !ok {
		t.Fatal("primary cooldown lost across restart")
	}
	turn, err := restarted.SubmitMessage(f.ctx, petTaskID, "重启后的消息")
	if err != nil {
		t.Fatal(err)
	}
	waitForRoundTerminal(t, f.petTaskFixture, turn.RoundID)
	waitForExecutorCalls(t, executor, 1)
	time.Sleep(150 * time.Millisecond)
	if calls := executor.modelCalls(); !reflect.DeepEqual(calls, []string{chainFallback1}) {
		t.Fatalf("calls after restart=%v, want only fallback 1", calls)
	}
}

// The pet and channel-host Tasks share one cooldown table: a limit the pet hit
// keeps a channel Task's failover away from the same model.
func TestChainCooldownSharedBetweenPetAndChannel(t *testing.T) {
	primary := "model-pet-task"
	f := newChainFixture(t, map[string]error{primary: errors.New(syntheticUsageLimitError)})
	f.sendAndSettle(t, "宠物消息")
	f.wantCalls(t, primary, chainFallback1)

	channelModel := f.addProviderModel(t, "model-channel-own")
	task, _ := f.createChannelHostTask(t, channelModel, map[string]any{
		"model_source": domain.ModelSourceProvider, "model_id": primary,
		"fallback_models": []any{
			map[string]any{"model_source": domain.ModelSourceProvider, "model_id": channelModel.ID},
			map[string]any{"model_source": domain.ModelSourceProvider, "model_id": chainFallback2},
		},
	})
	if _, err := f.service.StartTask(f.ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	before := len(f.executor.modelCalls())
	f.executor.setFailure(channelModel.ID, errors.New("429 Too Many Requests"))
	turn, err := f.service.SubmitMessage(f.ctx, task.ID, "渠道消息")
	if err != nil {
		t.Fatal(err)
	}
	waitForRoundTerminal(t, f.petTaskFixture, turn.RoundID)
	calls := f.executor.modelCalls()[before:]
	if !reflect.DeepEqual(calls, []string{channelModel.ID, chainFallback2}) {
		t.Fatalf("channel calls=%v: the primary the pet found limited must be skipped", calls)
	}
	f.wantCurrentModel(t, task.ID, chainFallback2)
	// And the other way: the channel's limit is visible to the pet.
	f.wantCooling(t, []string{primary, channelModel.ID})
}

// Changing the pet's primary 0 in the pet settings moves the Task to it from
// the next Turn without interrupting the running one. An unrelated settings
// save keeps the sticky fallback.
func TestPetPrimaryChangeAppliesNextTurnWithoutInterrupting(t *testing.T) {
	primary := "model-pet-task"
	f := newChainFixture(t, map[string]error{primary: errors.New(syntheticUsageLimitError)})
	f.sendAndSettle(t, "第一条")
	f.wantCurrentModel(t, petTaskID, chainFallback1)

	// Unrelated save: nothing moves.
	if _, err := f.service.UpdateOwnerPetSettings(f.ctx, petSettings(PetSettingsInput{})); err != nil {
		t.Fatal(err)
	}
	f.wantCurrentModel(t, petTaskID, chainFallback1)

	newPrimary := f.addProviderModel(t, "model-pet-new-primary")
	f.executor.holdModel = chainFallback1
	running, err := f.service.SubmitMessage(f.ctx, petTaskID, "运行中的消息")
	if err != nil {
		t.Fatal(err)
	}
	<-f.executor.started
	if _, err := f.service.UpdateOwnerPetSettings(f.ctx, petSettings(PetSettingsInput{PetModelSource: domain.ModelSourceProvider, PetModelID: newPrimary.ID})); err != nil {
		t.Fatal(err)
	}
	f.wantCurrentModel(t, petTaskID, newPrimary.ID)
	close(f.executor.release)
	waitForRoundTerminal(t, f.petTaskFixture, running.RoundID)
	f.clock.Advance(time.Second)
	f.assertDeliveredOnce(t, "运行中的消息")

	f.sendAndSettle(t, "下一条")
	calls := f.executor.modelCalls()
	if got := calls[len(calls)-2:]; !reflect.DeepEqual(got, []string{chainFallback1, newPrimary.ID}) {
		t.Fatalf("calls=%v: running Turn must finish on fallback 1, next on the new primary", calls)
	}
}

// Changing a channel's primary 0 moves its active host Tasks to it from the
// next Turn.
func TestChannelPrimaryChangeAppliesToActiveHostTasks(t *testing.T) {
	f := newChainFixture(t, nil)
	first := f.addProviderModel(t, "model-channel-first")
	second := f.addProviderModel(t, "model-channel-second")
	task, instance := f.createChannelHostTask(t, first, map[string]any{
		"model_source": domain.ModelSourceProvider, "model_id": first.ID,
	})
	if _, err := f.service.StartTask(f.ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	instance.Config = map[string]any{"runtime_default": map[string]any{
		"model_source": domain.ModelSourceProvider, "model_id": second.ID,
	}}
	updated, err := f.database.UpdateChannelInstance(f.ctx, instance, instance.Revision)
	if err != nil {
		t.Fatal(err)
	}
	if switched := f.service.SyncChannelHostPrimary(f.ctx, updated); switched != 1 {
		t.Fatalf("switched=%d", switched)
	}
	f.wantCurrentModel(t, task.ID, second.ID)
	before := len(f.executor.modelCalls())
	turn, err := f.service.SubmitMessage(f.ctx, task.ID, "下一条")
	if err != nil {
		t.Fatal(err)
	}
	waitForRoundTerminal(t, f.petTaskFixture, turn.RoundID)
	if calls := f.executor.modelCalls()[before:]; !reflect.DeepEqual(calls, []string{second.ID}) {
		t.Fatalf("calls=%v", calls)
	}
}

// A session reset returns a Task parked on a fallback to the primary once the
// primary has cooled down; while it is cooling, or for a hand-picked model,
// the reset leaves the model alone.
func TestSessionResetReturnsToCooledPrimary(t *testing.T) {
	primary := "model-pet-task"
	f := newChainFixture(t, map[string]error{primary: errors.New(syntheticUsageLimitError)})
	f.sendAndSettle(t, "第一条")
	f.wantCurrentModel(t, petTaskID, chainFallback1)

	if _, err := f.service.ResetAgentSession(f.ctx, petTaskID, "main"); err != nil {
		t.Fatal(err)
	}
	f.wantCurrentModel(t, petTaskID, chainFallback1)
	// A reset needs an active session to rotate.
	f.sendAndSettle(t, "第二条")

	f.clock.Advance(modelCooldownBackoffBase + time.Minute)
	agents, err := f.service.TaskAgents(f.ctx, petTaskID)
	if err != nil {
		t.Fatal(err)
	}
	if slot := agents[0].ModelSlot; slot == nil || slot.Slot != 1 || !slot.CanReturnToPrimary || slot.PrimaryCoolingUntil != nil {
		t.Fatalf("model slot=%#v", agents[0].ModelSlot)
	}
	if _, err := f.service.ResetAgentSession(f.ctx, petTaskID, "main"); err != nil {
		t.Fatal(err)
	}
	f.wantCurrentModel(t, petTaskID, primary)

	manual := f.addProviderModel(t, "model-owner-pick")
	if _, err := f.service.UpdateAgentConfig(f.ctx, petTaskID, "main", UpdateAgentConfigInput{
		ModelSource: domain.ModelSourceProvider, ModelID: manual.ID,
	}); err != nil {
		t.Fatal(err)
	}
	f.sendAndSettle(t, "第三条")
	if _, err := f.service.ResetAgentSession(f.ctx, petTaskID, "main"); err != nil {
		t.Fatal(err)
	}
	f.wantCurrentModel(t, petTaskID, manual.ID)
}

// The task page's "back to primary" action is refused while the primary is
// cooling and applies once it is not.
func TestReturnTaskToPrimaryModel(t *testing.T) {
	primary := "model-pet-task"
	f := newChainFixture(t, map[string]error{primary: errors.New(syntheticUsageLimitError)})
	f.sendAndSettle(t, "第一条")
	agents, err := f.service.TaskAgents(f.ctx, petTaskID)
	if err != nil {
		t.Fatal(err)
	}
	if slot := agents[0].ModelSlot; slot == nil || slot.Slot != 1 || slot.CanReturnToPrimary || slot.PrimaryCoolingUntil == nil {
		t.Fatalf("model slot while cooling=%#v", agents[0].ModelSlot)
	}
	if _, err := f.service.ReturnTaskToPrimaryModel(f.ctx, petTaskID); err == nil {
		t.Fatal("return to a cooling primary was accepted")
	}
	f.clock.Advance(modelCooldownBackoffBase + time.Minute)
	agents, err = f.service.ReturnTaskToPrimaryModel(f.ctx, petTaskID)
	if err != nil {
		t.Fatal(err)
	}
	if slot := agents[0].ModelSlot; slot == nil || slot.Slot != 0 || slot.CanReturnToPrimary {
		t.Fatalf("model slot after return=%#v", agents[0].ModelSlot)
	}
	f.wantCurrentModel(t, petTaskID, primary)
}

// A successful Turn ends the cooldown of its model for everyone.
func TestSuccessfulTurnClearsCooldown(t *testing.T) {
	primary := "model-pet-task"
	f := newChainFixture(t, nil)
	f.seedCooldown(t, primary, f.clock.Now().Add(time.Hour))
	f.sendAndSettle(t, "第一条")
	f.settledCalls(t, primary)
	if rows := f.cooldownRows(t); len(rows) != 0 {
		t.Fatalf("cooldown survived a success: %#v", rows)
	}
}

// Updating a Provider clears the cooldowns of its models.
func TestProviderUpdateClearsCooldown(t *testing.T) {
	primary := "model-pet-task"
	f := newChainFixture(t, nil)
	f.seedCooldown(t, primary, f.clock.Now().Add(time.Hour))
	if _, err := f.service.UpdateOwnerPetSettings(f.ctx, petSettings(PetSettingsInput{AllowManageModels: boolPointer(true)})); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.PetUpdateProvider(f.ctx, PetProviderInput{ProviderID: f.provider.ID, Name: f.provider.Name, BaseURL: "https://updated.example.test"}); err != nil {
		t.Fatal(err)
	}
	if rows := f.cooldownRows(t); len(rows) != 0 {
		t.Fatalf("cooldown survived a provider update: %#v", rows)
	}
}

// petSettings fills the fields every pet settings save must carry.
func petSettings(input PetSettingsInput) PetSettingsInput {
	input.Enabled = true
	input.Actions = []string{"walk"}
	input.IdleMinutes, input.QuietStart, input.QuietEnd, input.HourlyLimit = 5, 22, 8, 2
	return input
}

// A Provider model and a native-login model can share a WireModel. The chain
// entry is matched by source first, so a Provider fallback is never mistaken
// for a Workspace-login claude_native / agy_native primary (empty account),
// and vice versa.
func TestSnapshotMatchesFallbackComparesSource(t *testing.T) {
	service := &Service{}
	provider := domain.RuntimeConfigSnapshot{Backend: "claude", ModelID: "model-provider-opus", WireModel: "opus", EnvGroupID: "env-provider"}
	claudeLogin := domain.RuntimeConfigSnapshot{Backend: "claude", ModelID: domain.ClaudeNativeModelID("opus"), WireModel: "opus", EnvGroupID: domain.ClaudeNativeEnvGroupID}
	agyProvider := domain.RuntimeConfigSnapshot{Backend: "agy", ModelID: "model-provider-gem", WireModel: "gem", EnvGroupID: "env-provider"}
	agyLogin := domain.RuntimeConfigSnapshot{Backend: "agy", ModelID: domain.AgyNativeModelID("gem"), WireModel: "gem", EnvGroupID: domain.AgyNativeEnvGroupID}
	claudePrimary := domain.FallbackModel{ModelSource: domain.ModelSourceClaudeNative, WireModel: "opus"}
	agyPrimary := domain.FallbackModel{ModelSource: domain.ModelSourceAgyNative, WireModel: "gem"}
	providerItem := domain.FallbackModel{ModelSource: domain.ModelSourceProvider, ModelID: "model-provider-opus"}
	for _, test := range []struct {
		name     string
		snapshot domain.RuntimeConfigSnapshot
		item     domain.FallbackModel
		want     bool
	}{
		{"provider snapshot vs claude login primary", provider, claudePrimary, false},
		{"claude login snapshot vs claude login primary", claudeLogin, claudePrimary, true},
		{"claude login snapshot vs provider entry", claudeLogin, providerItem, false},
		{"provider snapshot vs provider entry", provider, providerItem, true},
		{"provider snapshot vs source-less provider entry", provider, domain.FallbackModel{ModelID: "model-provider-opus"}, true},
		{"provider snapshot vs agy login primary", agyProvider, agyPrimary, false},
		{"agy login snapshot vs agy login primary", agyLogin, agyPrimary, true},
	} {
		if got := service.snapshotMatchesFallback(test.snapshot, test.item); got != test.want {
			t.Errorf("%s: snapshotMatchesFallback=%v, want %v", test.name, got, test.want)
		}
	}
}

// A finished Task never runs another Turn, so it carries no model slot (and
// therefore no "return to primary" action) even when it stopped on a fallback.
func TestModelSlotHiddenOnTerminalTask(t *testing.T) {
	primary := "model-pet-task"
	f := newChainFixture(t, map[string]error{primary: errors.New(syntheticUsageLimitError)})
	f.sendAndSettle(t, "第一条")
	f.clock.Advance(modelCooldownBackoffBase + time.Minute)
	agents, err := f.service.TaskAgents(f.ctx, petTaskID)
	if err != nil {
		t.Fatal(err)
	}
	if slot := agents[0].ModelSlot; slot == nil || slot.Slot != 1 || !slot.CanReturnToPrimary {
		t.Fatalf("model slot on the open Task=%#v", agents[0].ModelSlot)
	}
	task, err := f.database.Task(f.ctx, petTaskID)
	if err != nil {
		t.Fatal(err)
	}
	at := f.clock.Now().Format(time.RFC3339Nano)
	if err := f.database.UpdateTaskStatus(f.ctx, petTaskID, task.Status, domain.TaskCompleted, at, at); err != nil {
		t.Fatal(err)
	}
	agents, err = f.service.TaskAgents(f.ctx, petTaskID)
	if err != nil {
		t.Fatal(err)
	}
	if agents[0].ModelSlot != nil {
		t.Fatalf("completed Task still carries a model slot: %#v", agents[0].ModelSlot)
	}
}

// The pet's fixed effort belongs to primary 0. A fallback with the same model
// ID on another account (claude_native and agy_native model IDs are per wire
// model, not per account) is not the primary, so a plain settings sync must
// leave its effort alone.
func TestPetSyncKeepsFallbackEffortOnSameModelOtherAccount(t *testing.T) {
	f := newPetTaskFixture(t)
	now := time.Now().UTC()
	native := domain.Model{
		ID: domain.ClaudeNativeModelID("opus"), DisplayName: "opus", ProviderID: domain.OfficialClaudeProviderID,
		Source: domain.ModelSourceClaudeNative, Backend: "claude", WireModel: "opus", WireAPI: "anthropic_messages",
		DefaultEnvGroupID: domain.ClaudeNativeEnvGroupID, CreatedAt: now, UpdatedAt: now,
	}
	nativeEnv := domain.EnvGroup{
		ID: domain.ClaudeNativeEnvGroupID, Name: "Claude Native", ProviderID: domain.OfficialClaudeProviderID,
		Backend: "claude", Revision: 1, Environment: map[string]string{}, CreatedAt: now, UpdatedAt: now,
	}
	if err := f.database.UpsertEnvGroup(f.ctx, nativeEnv); err != nil {
		t.Fatal(err)
	}
	if err := f.database.UpsertModel(f.ctx, native); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"claude-account-a", "claude-account-b"} {
		if err := f.database.InsertClaudeAccount(f.ctx, domain.ClaudeAccount{
			ID: id, Label: id, Email: id + "@example.test", Status: "ready", CredentialConfigured: true,
			CredentialRef: "claude-account/" + id + "/test", CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
	}
	f.createPetDraft(t, "宠物需求")
	agent, err := f.database.TaskAgent(f.ctx, petTaskID, "main")
	if err != nil {
		t.Fatal(err)
	}
	base, err := f.database.RuntimeSnapshot(f.ctx, agent.RuntimeConfigSnapshotID)
	if err != nil {
		t.Fatal(err)
	}
	fallback := base
	fallback.ID = domain.NewID("runtime")
	fallback.Backend, fallback.ModelID, fallback.WireModel = "claude", native.ID, native.WireModel
	fallback.EnvGroupID, fallback.CodexAccountID = domain.ClaudeNativeEnvGroupID, ""
	fallback.ClaudeAccountID, fallback.AccountMode = "claude-account-b", domain.AccountModeManaged
	fallback.ReasoningEffort, fallback.Fallback, fallback.CreatedAt = "low", true, now
	// The pet permissions are already in place, so only the effort rule decides.
	fallback.PermissionsJSON = `{"approval":"never","filesystem":"` + petTaskFilesystem + `"}`
	if _, err := f.service.setTaskMainRuntime(f.ctx, petTaskID, agent.RuntimeConfigSnapshotID, fallback, true); err != nil {
		t.Fatal(err)
	}
	if err := f.service.syncPetTaskRuntime(f.ctx, native.ID, "claude-account-a", "", false); err != nil {
		t.Fatal(err)
	}
	agent, err = f.database.TaskAgent(f.ctx, petTaskID, "main")
	if err != nil {
		t.Fatal(err)
	}
	current, err := f.database.RuntimeSnapshot(f.ctx, agent.RuntimeConfigSnapshotID)
	if err != nil {
		t.Fatal(err)
	}
	if current.ClaudeAccountID != "claude-account-b" || current.ReasoningEffort != "low" {
		t.Fatalf("fallback on another account was treated as primary: account=%q effort=%q", current.ClaudeAccountID, current.ReasoningEffort)
	}
}

func TestFormatCooldownUntilShowsFullLocalDate(t *testing.T) {
	now := time.Date(2026, 12, 18, 15, 54, 0, 0, time.Local)
	for _, until := range []time.Time{
		now.Add(30 * time.Minute),
		time.Date(2026, 12, 22, 6, 3, 0, 0, time.Local),
		time.Date(2027, 1, 3, 2, 9, 0, 0, time.Local),
		now.Add(-time.Minute),
	} {
		got := formatCooldownUntil(until.UTC(), now)
		if want := until.Format("2006-01-02 15:04") + "（约 "; !strings.HasPrefix(got, want) {
			t.Errorf("formatCooldownUntil(%v) = %q, want prefix %q", until, got, want)
		}
	}
	if got := formatCooldownUntil(now.Add(-time.Minute), now); !strings.HasSuffix(got, "（约 1 分钟后）") {
		t.Errorf("expired cooldown = %q, want clamped to 1 minute", got)
	}
}
