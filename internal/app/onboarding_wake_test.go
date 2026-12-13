package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

// onboardingIntroOutcome is what the fake backend answers one pet Turn with.
type onboardingIntroOutcome struct {
	reply string
	err   error
}

// onboardingIntroExecutor answers the pet Task's Turns from a script and every
// other Turn like the stub. hold keeps pet Turns running until it is closed,
// so a test can look at a wake while its introduction is still pending.
type onboardingIntroExecutor struct {
	onboardingNamedExecutor
	mu       sync.Mutex
	outcomes []onboardingIntroOutcome
	hold     chan struct{}
	petTurns int
}

func (e *onboardingIntroExecutor) Execute(ctx context.Context, request ExecutionRequest, emit func(ExecutionEvent)) (ExecutionResult, error) {
	if request.Task.ID != petTaskID {
		return e.onboardingNamedExecutor.Execute(ctx, request, emit)
	}
	if e.hold != nil {
		select {
		case <-e.hold:
		case <-ctx.Done():
			return ExecutionResult{}, ctx.Err()
		}
	}
	e.mu.Lock()
	e.petTurns++
	outcome := onboardingIntroOutcome{reply: "Hello, I am your pet."}
	if len(e.outcomes) > 0 {
		outcome, e.outcomes = e.outcomes[0], e.outcomes[1:]
	}
	e.mu.Unlock()
	if outcome.err != nil {
		return ExecutionResult{}, outcome.err
	}
	return ExecutionResult{Reply: outcome.reply, ProviderSessionID: "pet-session"}, nil
}

// switchOnboardingPetOff turns the pet off the way the settings page does.
func switchOnboardingPetOff(t *testing.T, service *Service) {
	t.Helper()
	if _, err := service.UpdateOwnerPetSettings(context.Background(), PetSettingsInput{Enabled: false, Actions: []string{"walk"}}); err != nil {
		t.Fatal(err)
	}
}

func newOnboardingWakeService(t *testing.T, executor Executor) (*Service, *store.Store, *sql.DB) {
	t.Helper()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "aha2.db")
	db, err := currentSchemaStoreTemplate.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	service := NewService(db, nil, executor)
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = service.Shutdown(ctx); _ = raw.Close(); _ = db.Close() })
	return service, db, raw
}

func onboardingIntroRequests(t *testing.T, raw *sql.DB) map[string]int {
	t.Helper()
	rows, err := raw.Query(`SELECT status FROM agent_inbox WHERE task_id=? AND source_kind=? AND content=?`, petTaskID, domain.PetWakeSourceKind, petTaskIntro)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	counts := map[string]int{}
	for rows.Next() {
		var status string
		if err := rows.Scan(&status); err != nil {
			t.Fatal(err)
		}
		counts[status]++
		counts["all"]++
	}
	return counts
}

func waitOnboardingIntro(t *testing.T, service *Service, done func(OnboardingPet) bool) OnboardingPet {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	pet := service.OnboardingPetStatus(context.Background())
	for !done(pet) {
		if time.Now().After(deadline) {
			t.Fatalf("introduction never reached the expected state: %+v", pet)
		}
		time.Sleep(25 * time.Millisecond)
		pet = service.OnboardingPetStatus(context.Background())
	}
	return pet
}

func onboardingWakeDraft(idle int) *PetSettingsInput {
	quiet := true
	free := 3
	view := false
	return &PetSettingsInput{
		Character: "deepseek_fish", Actions: []string{"walk", "happy"}, IdleMinutes: idle,
		QuietEnabled: &quiet, QuietStart: 22, QuietEnd: 7, HourlyLimit: 4, FreeDailyTurns: &free,
		AllowViewTasks: &view,
	}
}

// Several tabs press "Save and wake" at once with different models and
// drafts. The server lets exactly one of them wake the pet; every other one
// gets that wake back (already_awake) and saves nothing, so the winner's
// model and settings stay, the pet stays on and its one introduction request
// is never cancelled (task-1106 review M1).
func TestOnboardingPetWakeIsOnceUnderConcurrentActivations(t *testing.T) {
	executor := &onboardingIntroExecutor{hold: make(chan struct{})}
	service, db, raw := newOnboardingWakeService(t, executor)
	ctx := context.Background()
	models := []domain.Model{addOnboardingProviderModel(t, db, "codex"), addOnboardingProviderModel(t, db, "claude")}
	const tabs = 8
	results := make([]OnboardingPet, tabs)
	errs := make([]error, tabs)
	start := make(chan struct{})
	var wait sync.WaitGroup
	for index := 0; index < tabs; index++ {
		wait.Add(1)
		go func(index int) {
			defer wait.Done()
			<-start
			model := models[index%2]
			results[index], errs[index] = service.ActivateOnboardingPet(ctx, OnboardingPetInput{
				ModelSource: "provider", ModelID: model.ID, Name: fmt.Sprintf("Tab%d", index), Settings: onboardingWakeDraft(10 + index),
			})
		}(index)
	}
	close(start)
	wait.Wait()
	winner := -1
	for index := range results {
		if errs[index] != nil {
			t.Fatalf("tab %d: %v", index, errs[index])
		}
		if !results[index].Activated || !results[index].Enabled {
			t.Fatalf("tab %d did not see an awake pet: %+v", index, results[index])
		}
		if !results[index].AlreadyAwake {
			if winner >= 0 {
				t.Fatalf("tabs %d and %d both woke the pet", winner, index)
			}
			winner = index
		}
	}
	if winner < 0 {
		t.Fatal("no tab woke the pet")
	}
	assistant, err := db.EnsureOwnerAssistant(ctx, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if !assistant.PetEnabled || assistant.BrainModelID != models[winner%2].ID || assistant.PetIdleMinutes != 10+winner ||
		assistant.Character != "deepseek_fish" || !assistant.PetQuietEnabled || assistant.PetQuietStart != 22 || assistant.PetHourlyLimit != 4 || assistant.PetAllowViewTasks {
		t.Fatalf("stored settings are not the winning draft (tab %d): %+v", winner, assistant)
	}
	if name := service.onboardingPetName(ctx); name != fmt.Sprintf("Tab%d", winner) {
		t.Fatalf("pet name %q, winner tab %d", name, winner)
	}
	requests := onboardingIntroRequests(t, raw)
	if requests["all"] != 1 || requests["cancelled"] != 0 {
		t.Fatalf("introduction requests after concurrent wakes: %v", requests)
	}
	// A late tab, with another model and a draft that turns the pet's view
	// permission on, still changes nothing.
	view := true
	late := onboardingWakeDraft(99)
	late.AllowViewTasks = &view
	again, err := service.ActivateOnboardingPet(ctx, OnboardingPetInput{ModelSource: "provider", ModelID: models[(winner+1)%2].ID, Settings: late})
	if err != nil || !again.AlreadyAwake || !again.Enabled {
		t.Fatalf("late activation: %+v %v", again, err)
	}
	after, err := db.EnsureOwnerAssistant(ctx, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if !after.PetEnabled || after.BrainModelID != assistant.BrainModelID || after.PetIdleMinutes != assistant.PetIdleMinutes || after.PetAllowViewTasks {
		t.Fatalf("a late activation changed the settings in effect: %+v", after)
	}
	if requests := onboardingIntroRequests(t, raw); requests["all"] != 1 || requests["cancelled"] != 0 {
		t.Fatalf("introduction requests after a late wake: %v", requests)
	}
	close(executor.hold)
	pet := waitOnboardingIntro(t, service, func(pet OnboardingPet) bool { return pet.IntroStatus == "done" })
	if pet.Intro != "Hello, I am your pet." || pet.IntroTurnID == "" {
		t.Fatalf("introduction of the one wake: %+v", pet)
	}
}

// A failed or empty introduction can only be asked for again explicitly, for
// that very Turn: a retry naming another Turn, a second retry of the same
// failure (another tab) or a retry after success adds no request, and no
// retry touches a setting (task-1106 review M2).
func TestOnboardingPetIntroRetryOnlyAfterFailure(t *testing.T) {
	executor := &onboardingIntroExecutor{outcomes: []onboardingIntroOutcome{
		{err: errors.New("intro backend crashed")}, {reply: "   "}, {reply: "I am Mochi."},
	}}
	service, db, raw := newOnboardingWakeService(t, executor)
	ctx := context.Background()
	model := addOnboardingProviderModel(t, db, "codex")
	if _, err := service.ActivateOnboardingPet(ctx, OnboardingPetInput{RetryIntro: true}); err == nil {
		t.Fatal("a retry before the pet ever woke must be refused")
	}
	if _, err := service.ActivateOnboardingPet(ctx, OnboardingPetInput{ModelSource: "provider", ModelID: model.ID, Settings: onboardingWakeDraft(12)}); err != nil {
		t.Fatal(err)
	}
	settled := func(pet OnboardingPet) bool { return pet.IntroStatus == "done" || pet.IntroStatus == "failed" }
	failed := waitOnboardingIntro(t, service, settled)
	if failed.IntroStatus != "failed" || failed.IntroTurnID == "" || failed.IntroError == "" {
		t.Fatalf("executor error: %+v", failed)
	}
	stored, err := db.EnsureOwnerAssistant(ctx, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	// Activating again is not a retry.
	if again, err := service.ActivateOnboardingPet(ctx, OnboardingPetInput{ModelSource: "provider", ModelID: model.ID}); err != nil || !again.AlreadyAwake || again.IntroTurnID != failed.IntroTurnID {
		t.Fatalf("activation after a failed introduction: %+v %v", again, err)
	}
	// A retry naming some other Turn is stale.
	if stale, err := service.ActivateOnboardingPet(ctx, OnboardingPetInput{RetryIntro: true, IntroTurnID: "turn-from-elsewhere"}); err != nil || stale.IntroTurnID != failed.IntroTurnID {
		t.Fatalf("stale retry: %+v %v", stale, err)
	}
	if requests := onboardingIntroRequests(t, raw); requests["all"] != 1 {
		t.Fatalf("requests before the real retry: %v", requests)
	}
	// Two tabs retry the same failure at once: one new request.
	var wait sync.WaitGroup
	for range 2 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			if _, err := service.ActivateOnboardingPet(ctx, OnboardingPetInput{RetryIntro: true, IntroTurnID: failed.IntroTurnID}); err != nil {
				t.Error(err)
			}
		}()
	}
	wait.Wait()
	if requests := onboardingIntroRequests(t, raw); requests["all"] != 2 {
		t.Fatalf("requests after a double retry: %v", requests)
	}
	empty := waitOnboardingIntro(t, service, func(pet OnboardingPet) bool { return settled(pet) && pet.IntroTurnID != failed.IntroTurnID })
	// The runtime fails a Turn that ends without a reply; a succeeded Turn
	// with blank text would read as empty_reply. Either way it is "failed".
	if empty.IntroStatus != "failed" || empty.IntroError == "" {
		t.Fatalf("empty reply: %+v", empty)
	}
	if _, err := service.ActivateOnboardingPet(ctx, OnboardingPetInput{RetryIntro: true, IntroTurnID: empty.IntroTurnID}); err != nil {
		t.Fatal(err)
	}
	done := waitOnboardingIntro(t, service, func(pet OnboardingPet) bool { return settled(pet) && pet.IntroTurnID != empty.IntroTurnID })
	if done.IntroStatus != "done" || done.Intro != "I am Mochi." {
		t.Fatalf("retried introduction: %+v", done)
	}
	// A done introduction is never asked for again.
	if again, err := service.ActivateOnboardingPet(ctx, OnboardingPetInput{RetryIntro: true, IntroTurnID: done.IntroTurnID}); err != nil || again.IntroTurnID != done.IntroTurnID || again.Intro != "I am Mochi." {
		t.Fatalf("retry after success: %+v %v", again, err)
	}
	time.Sleep(200 * time.Millisecond)
	if requests := onboardingIntroRequests(t, raw); requests["all"] != 3 {
		t.Fatalf("requests after success: %v", requests)
	}
	executor.mu.Lock()
	turns := executor.petTurns
	executor.mu.Unlock()
	if turns != 3 {
		t.Fatalf("pet Turns run: %d", turns)
	}
	after, err := db.EnsureOwnerAssistant(ctx, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if !after.PetEnabled || after.BrainModelID != stored.BrainModelID || after.PetIdleMinutes != stored.PetIdleMinutes || after.Character != stored.Character {
		t.Fatalf("a retry changed the settings: before %+v after %+v", stored, after)
	}
}

// The pet settings page saves while a first wake from the setup guide sits
// between its "still asleep?" check and its own save (task-1106 review M1,
// second round). The save waits for the wake and then applies, so the
// owner's later choice (Claude, 29 minutes) stays; the wake's (Codex, 11
// minutes) never lands on top of it. And a wake that starts after a save
// that turned the pet on finds it awake and saves nothing.
func TestOnboardingPetWakeAndSettingsSaveDoNotOverwrite(t *testing.T) {
	executor := &onboardingIntroExecutor{}
	service, db, raw := newOnboardingWakeService(t, executor)
	ctx := context.Background()
	codex, claude := addOnboardingProviderModel(t, db, "codex"), addOnboardingProviderModel(t, db, "claude")
	paused, resume := make(chan struct{}), make(chan struct{})
	var once sync.Once
	service.onboardingPetSeededHook = func() {
		once.Do(func() {
			close(paused)
			<-resume
		})
	}
	woke := make(chan error, 1)
	var wake OnboardingPet
	go func() {
		var err error
		wake, err = service.ActivateOnboardingPet(ctx, OnboardingPetInput{ModelSource: "provider", ModelID: codex.ID, Settings: onboardingWakeDraft(11)})
		woke <- err
	}()
	<-paused
	saved := make(chan error, 1)
	go func() {
		_, err := service.UpdateOwnerPetSettings(ctx, PetSettingsInput{
			Enabled: true, PetModelSource: "provider", PetModelID: claude.ID, Actions: []string{"walk"}, IdleMinutes: 29,
		})
		saved <- err
	}()
	select {
	case err := <-saved:
		t.Fatalf("the settings save went through while the wake was between its check and its save (err %v)", err)
	case <-time.After(300 * time.Millisecond):
	}
	close(resume)
	if err := <-woke; err != nil || wake.AlreadyAwake {
		t.Fatalf("the wake: %+v %v", wake, err)
	}
	if err := <-saved; err != nil {
		t.Fatal(err)
	}
	assistant, err := db.EnsureOwnerAssistant(ctx, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if !assistant.PetEnabled || assistant.BrainModelID != claude.ID || assistant.PetIdleMinutes != 29 {
		t.Fatalf("the later save was overwritten: model %q (claude %q) idle %d enabled %v", assistant.BrainModelID, claude.ID, assistant.PetIdleMinutes, assistant.PetEnabled)
	}

	// The other order: the page turns the pet on first, a wake comes after.
	switchOnboardingPetOff(t, service)
	if _, err := service.UpdateOwnerPetSettings(ctx, PetSettingsInput{Enabled: true, PetModelSource: "provider", PetModelID: claude.ID, Actions: []string{"walk"}, IdleMinutes: 31}); err != nil {
		t.Fatal(err)
	}
	late, err := service.ActivateOnboardingPet(ctx, OnboardingPetInput{ModelSource: "provider", ModelID: codex.ID, Settings: onboardingWakeDraft(12)})
	if err != nil || !late.AlreadyAwake {
		t.Fatalf("a wake after the page turned the pet on: %+v %v", late, err)
	}
	after, err := db.EnsureOwnerAssistant(ctx, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if after.BrainModelID != claude.ID || after.PetIdleMinutes != 31 {
		t.Fatalf("a late wake saved over the page: model %q idle %d", after.BrainModelID, after.PetIdleMinutes)
	}
	if requests := onboardingIntroRequests(t, raw); requests["all"] < 1 {
		t.Fatalf("introduction requests: %v", requests)
	}
}
