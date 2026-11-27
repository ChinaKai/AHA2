package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestPetDelegateAnswersMigrationDefaultsOnAndPreservesOwnerChoice(t *testing.T) {
	ctx := context.Background()
	db, err := Open(ctx, filepath.Join(t.TempDir(), "assistant.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	created := time.Now().UTC()
	for _, query := range []string{
		`ALTER TABLE owner_assistants DROP COLUMN pet_allow_delegate_answers`,
		`DELETE FROM schema_migrations WHERE version=168`,
		`INSERT INTO owner_assistants(id,name,model_id,created_at,updated_at)
			VALUES('legacy-assistant','Legacy','','2026-11-20T00:00:00Z','2026-11-20T00:00:00Z')`,
	} {
		if _, err := db.db.ExecContext(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.migratePetDelegateAnswers(ctx); err != nil {
		t.Fatal(err)
	}
	legacy, err := db.OwnerAssistant(ctx, "legacy-assistant")
	if err != nil || !legacy.PetAllowDelegateAnswers {
		t.Fatalf("legacy default=%v err=%v", legacy.PetAllowDelegateAnswers, err)
	}
	fresh, err := db.EnsureOwnerAssistant(ctx, created)
	if err != nil || !fresh.PetAllowDelegateAnswers {
		t.Fatalf("fresh default=%v err=%v", fresh.PetAllowDelegateAnswers, err)
	}
	if err := db.UpdateOwnerPetDelegateAnswers(ctx, legacy.ID, false, created); err != nil {
		t.Fatal(err)
	}
	if _, err := db.db.ExecContext(ctx, `DELETE FROM schema_migrations WHERE version=168`); err != nil {
		t.Fatal(err)
	}

	if err := db.migratePetDelegateAnswers(ctx); err != nil {
		t.Fatal(err)
	}
	legacy, err = db.OwnerAssistant(ctx, legacy.ID)
	if err != nil || legacy.PetAllowDelegateAnswers {
		t.Fatalf("saved switch after retry=%v err=%v", legacy.PetAllowDelegateAnswers, err)
	}
}
