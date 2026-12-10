package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func TestOwnerAssistantSingletonAndMessages(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	now := time.Now().UTC()
	first, err := database.EnsureOwnerAssistant(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	second, err := database.EnsureOwnerAssistant(ctx, now.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if first.ID != second.ID || first.Name != "小A" || first.Character != "gugugaga" {
		t.Fatalf("first=%#v second=%#v", first, second)
	}
	for _, item := range []domain.AssistantMessage{
		{ID: "m1", AssistantID: first.ID, Role: domain.AssistantRoleUser, Content: "hello", CreatedAt: now},
		{ID: "m2", AssistantID: first.ID, Role: domain.AssistantRoleAssistant, Content: "hi", CreatedAt: now.Add(time.Second)},
	} {
		if err := database.AppendAssistantMessage(ctx, item); err != nil {
			t.Fatal(err)
		}
	}
	messages, err := database.AssistantMessages(ctx, first.ID, 10)
	if err != nil || len(messages) != 2 || messages[0].ID != "m1" || messages[1].ID != "m2" {
		t.Fatalf("messages=%#v err=%v", messages, err)
	}
}

func TestPetWakeModeMigrationDefaultsExistingAndFreshAssistantsToAuto(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db, err := Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, query := range []string{
		`ALTER TABLE owner_assistants DROP COLUMN pet_wake_mode`,
		`DROP INDEX idx_pet_silent_inspection_at`,
		`DELETE FROM schema_migrations WHERE version=170`,
		`INSERT INTO owner_assistants(id,name,model_id,created_at,updated_at) VALUES('legacy','Legacy','','','')`,
	} {
		if _, err := db.db.ExecContext(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	legacy, err := db.OwnerAssistant(ctx, "legacy")
	if err != nil || legacy.PetWakeMode != domain.PetWakeAuto {
		t.Fatalf("legacy wake mode = %q, %v", legacy.PetWakeMode, err)
	}
	now := time.Now().UTC()
	fresh, err := db.EnsureOwnerAssistant(ctx, now)
	if err != nil || fresh.PetWakeMode != domain.PetWakeAuto {
		t.Fatalf("fresh wake mode = %q, %v", fresh.PetWakeMode, err)
	}
	if err := db.UpdateOwnerPetWakeMode(ctx, legacy.ID, domain.PetWakeScheduled, now); err != nil {
		t.Fatal(err)
	}
	if err := db.UpdateOwnerPetWakeMode(ctx, legacy.ID, "invalid", now); err == nil {
		t.Fatal("database accepted an invalid wake mode")
	}
	if _, err := db.db.ExecContext(ctx, `DELETE FROM schema_migrations WHERE version=170`); err != nil {
		t.Fatal(err)
	}
	if err := db.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	legacy, err = db.OwnerAssistant(ctx, legacy.ID)
	if err != nil || legacy.PetWakeMode != domain.PetWakeScheduled {
		t.Fatalf("wake mode after repeat migration = %q, %v", legacy.PetWakeMode, err)
	}
}

// v188 adds the pet's managed Antigravity account. Existing rows must default
// to the Workspace login (empty), and a rerun with the ledger row missing must
// not fail on the already-present column.
func TestPetAgyAccountMigrationDefaultsAndIsIdempotent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db, err := Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := time.Now().UTC()
	if _, err := db.EnsureOwnerAssistant(ctx, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.db.ExecContext(ctx, `
		ALTER TABLE owner_assistants DROP COLUMN pet_agy_account_id;
		DELETE FROM schema_migrations WHERE version=188;
		INSERT INTO owner_assistants(id,name,model_id,created_at,updated_at) VALUES('legacy','Legacy','','','')`); err != nil {
		t.Fatal(err)
	}
	if err := db.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	legacy, err := db.OwnerAssistant(ctx, "legacy")
	if err != nil || legacy.PetAgyAccountID != "" {
		t.Fatalf("legacy agy account=%q err=%v", legacy.PetAgyAccountID, err)
	}
	// A restored ledger can lose the version row while the column survives.
	if _, err := db.db.ExecContext(ctx, `DELETE FROM schema_migrations WHERE version=188`); err != nil {
		t.Fatal(err)
	}
	if err := db.migrate(ctx); err != nil {
		t.Fatalf("repeat migration: %v", err)
	}
	legacy, err = db.OwnerAssistant(ctx, "legacy")
	if err != nil || legacy.PetAgyAccountID != "" {
		t.Fatalf("agy account after repeat migration=%q err=%v", legacy.PetAgyAccountID, err)
	}
}

func TestPetFallbackModelsMigrationAndRoundTrip(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	databasePath := filepath.Join(t.TempDir(), "aha2.db")
	db, err := Open(ctx, databasePath)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	assistant, err := db.EnsureOwnerAssistant(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(assistant.PetFallbackModels) != 0 {
		t.Fatalf("fresh fallback chain=%#v", assistant.PetFallbackModels)
	}
	chain := []domain.FallbackModel{
		{ModelSource: domain.ModelSourceProvider, ModelID: "model-a", WireModel: "a"},
		{ModelSource: domain.ModelSourceClaudeNative, WireModel: "sonnet", ClaudeAccountID: "claude-1", ReasoningEffort: "high"},
	}
	if err := db.UpdateOwnerPetFallbackModels(ctx, assistant.ID, chain, now); err != nil {
		t.Fatal(err)
	}
	stored, err := db.OwnerAssistant(ctx, assistant.ID)
	if err != nil || len(stored.PetFallbackModels) != 2 || stored.PetFallbackModels[1].ClaudeAccountID != "claude-1" ||
		stored.PetFallbackModels[1].ReasoningEffort != "high" {
		t.Fatalf("stored chain=%#v err=%v", stored.PetFallbackModels, err)
	}
	// Simulate an older database: drop the column and its ledger row, then
	// reopen. The standard idempotent migration must add it back with the
	// empty default without touching other settings.
	for _, query := range []string{
		`ALTER TABLE owner_assistants DROP COLUMN pet_fallback_models_json`,
		`DELETE FROM schema_migrations WHERE version=186`,
	} {
		if _, err := db.db.ExecContext(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(ctx, databasePath)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	legacy, err := reopened.OwnerAssistant(ctx, assistant.ID)
	if err != nil || len(legacy.PetFallbackModels) != 0 {
		t.Fatalf("upgraded chain=%#v err=%v", legacy.PetFallbackModels, err)
	}
	var applied int
	if err := reopened.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations WHERE version=186`).Scan(&applied); err != nil || applied != 1 {
		t.Fatalf("schema v186 rows=%d err=%v", applied, err)
	}
	if err := reopened.UpdateOwnerPetFallbackModels(ctx, assistant.ID, chain[:1], now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	updated, err := reopened.OwnerAssistant(ctx, assistant.ID)
	if err != nil || len(updated.PetFallbackModels) != 1 || updated.PetFallbackModels[0].ModelID != "model-a" {
		t.Fatalf("updated chain=%#v err=%v", updated.PetFallbackModels, err)
	}
}

func TestAssistantHintDismissalsExpireAndFilter(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	now := time.Now().UTC()
	assistant, err := database.EnsureOwnerAssistant(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.DismissAssistantHint(ctx, assistant.ID, "task_failed", "task-1", now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	dismissals, err := database.AssistantHintDismissals(ctx, assistant.ID, now)
	if err != nil || len(dismissals) != 1 {
		t.Fatalf("dismissals=%#v err=%v", dismissals, err)
	}
	expired, err := database.AssistantHintDismissals(ctx, assistant.ID, now.Add(2*time.Minute))
	if err != nil || len(expired) != 0 {
		t.Fatalf("expired=%#v err=%v", expired, err)
	}
}
