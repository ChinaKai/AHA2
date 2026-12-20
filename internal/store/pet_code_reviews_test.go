package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func TestPetCodeReviewsForSourceChronologicalOrder(t *testing.T) {
	ctx := context.Background()
	database, err := Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	sourceID := attachmentTestTask(t, database)
	source, err := database.Task(ctx, sourceID)
	if err != nil {
		t.Fatal(err)
	}
	// Insert out of order with IDs opposing creation time. Same-time reviews
	// must retain insertion order, independently of their random IDs.
	for _, tc := range []struct {
		id     string
		offset time.Duration
	}{
		{"a-newest", 2 * time.Hour}, {"z-oldest", 0}, {"c-middle", time.Hour}, {"b-middle", time.Hour},
	} {
		review := source
		review.ID, review.Code, review.CreatedAt = tc.id, "", source.CreatedAt.Add(tc.offset)
		if err := database.CreateTask(ctx, review); err != nil {
			t.Fatal(err)
		}
		if err := database.CreatePetCodeReviewLink(ctx, review.ID, source.ID); err != nil {
			t.Fatal(err)
		}
	}
	ids, err := database.PetCodeReviewsForSource(ctx, source.ID)
	if err != nil || !slices.Equal(ids, []string{"z-oldest", "c-middle", "b-middle", "a-newest"}) {
		t.Fatalf("not ordered by creation time then insertion order: %v %v", ids, err)
	}
}

func TestPetCodeReviewsForSourceSameSecondPrecision(t *testing.T) {
	ctx := context.Background()
	database, err := Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	sourceID := attachmentTestTask(t, database)
	source, err := database.Task(ctx, sourceID)
	if err != nil {
		t.Fatal(err)
	}
	base := source.CreatedAt.Truncate(time.Second)
	// Deliberately reverse insertion order: preserve full nanosecond precision,
	// not SQLite's date-function precision or RFC3339Nano lexical order.
	for _, tc := range []struct {
		id string
		ns time.Duration
	}{
		{"a-later", 123450}, {"z-earlier", 123400}, {"whole-second", 0},
	} {
		review := source
		review.ID, review.Code, review.CreatedAt = tc.id, "", base.Add(tc.ns)
		if err := database.CreateTask(ctx, review); err != nil {
			t.Fatal(err)
		}
		if err := database.CreatePetCodeReviewLink(ctx, review.ID, source.ID); err != nil {
			t.Fatal(err)
		}
		var raw string
		if err := database.db.QueryRowContext(ctx, `SELECT created_at FROM tasks WHERE id=?`, review.ID).Scan(&raw); err != nil || raw != review.CreatedAt.Format(time.RFC3339Nano) {
			t.Fatalf("timestamp precision changed: %q %v", raw, err)
		}
	}
	ids, err := database.PetCodeReviewsForSource(ctx, source.ID)
	if err != nil || !slices.Equal(ids, []string{"whole-second", "z-earlier", "a-later"}) {
		t.Fatalf("same-second order incorrect: %v %v", ids, err)
	}
}

func TestPetCodeReviewLinksMigrationAndPersistence(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "aha2.db")
	database, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { database.Close() }()
	sourceID := attachmentTestTask(t, database)
	source, err := database.Task(ctx, sourceID)
	if err != nil {
		t.Fatal(err)
	}
	review := source
	review.ID, review.Code = "task-review", ""
	if err := database.CreateTask(ctx, review); err != nil {
		t.Fatal(err)
	}
	// Simulate the pre-link v125 schema; old Tasks must not be backfilled by
	// title, request or any other user-controlled text.
	if _, err := database.db.ExecContext(ctx, `DROP TABLE pet_code_reviews; DELETE FROM schema_migrations WHERE version IN (126,182)`); err != nil {
		t.Fatal(err)
	}
	if err := database.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := database.PetCodeReviewSource(ctx, review.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("legacy task acquired link: %v", err)
	}
	if ids, err := database.PetCodeReviewsForSource(ctx, source.ID); err != nil || len(ids) != 0 {
		t.Fatalf("unlinked source acquired reviews: %v %v", ids, err)
	}
	const baseline = "a9a229e79ba31db7006c9ff748403da2915e11b6"
	if err := database.CreatePetCodeReviewLinkAtHead(ctx, review.ID, source.ID, baseline); err != nil {
		t.Fatal(err)
	}
	second := review
	second.ID = "task-review-second"
	if err := database.CreateTask(ctx, second); err != nil {
		t.Fatal(err)
	}
	if err := database.CreatePetCodeReviewLink(ctx, second.ID, source.ID); err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := database.PetCodeReviewSourceHead(ctx, review.ID, source.ID); err != nil || got != baseline {
		t.Fatalf("review baseline=%q, err=%v", got, err)
	}
	if got, err := database.PetCodeReviewSource(ctx, review.ID); err != nil || got != source.ID {
		t.Fatalf("link did not survive reopen/migration: %q %v", got, err)
	}
	if ids, err := database.PetCodeReviewsForSource(ctx, source.ID); err != nil || len(ids) != 2 || ids[0] != review.ID || ids[1] != second.ID {
		t.Fatalf("source query lost reviews after reopen: %v %v", ids, err)
	}
	if ids, err := database.PetCodeReviewsForSource(ctx, review.ID); err != nil || len(ids) != 0 {
		t.Fatalf("source query leaked unrelated reviews: %v %v", ids, err)
	}
	if err := database.CreatePetCodeReviewLink(ctx, review.ID, source.ID); err == nil {
		t.Fatal("existing immutable link overwritten")
	}
	// Even a corrupt cross-project row cannot grant the completion exemption.
	other := domain.Project{ID: "other-project", Name: "Other", ProjectType: "folder", CreatedAt: source.CreatedAt, UpdatedAt: source.UpdatedAt}
	if err := database.CreateProject(ctx, other); err != nil {
		t.Fatal(err)
	}
	if _, err := database.db.ExecContext(ctx, `UPDATE tasks SET project_id=? WHERE id=?`, other.ID, source.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := database.PetCodeReviewSource(ctx, review.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("cross-project link trusted: %v", err)
	}
	if _, err := database.db.ExecContext(ctx, `UPDATE tasks SET project_id=? WHERE id=?`, review.ProjectID, source.ID); err != nil {
		t.Fatal(err)
	}
	for _, pair := range [][2]string{{source.ID, source.ID}, {source.ID, "missing"}, {"missing", source.ID}} {
		if err := database.CreatePetCodeReviewLink(ctx, pair[0], pair[1]); err == nil {
			t.Fatalf("invalid link accepted: %v", pair)
		}
	}
	if err := database.DeleteTask(ctx, source.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := database.PetCodeReviewSource(ctx, review.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("deleted source left trusted link: %v", err)
	}
	var count int
	if err := database.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM pet_code_reviews`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("link did not cascade: count=%d err=%v", count, err)
	}
}

func TestPetCodeReviewLinksBySourceGroupsOldestFirst(t *testing.T) {
	ctx := context.Background()
	database, err := Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	firstSourceID := attachmentTestTask(t, database)
	firstSource, err := database.Task(ctx, firstSourceID)
	if err != nil {
		t.Fatal(err)
	}
	secondSource := firstSource
	secondSource.ID = "task-source-second"
	secondSource.CreatedAt = firstSource.CreatedAt.Add(time.Minute)
	if err := database.CreateTask(ctx, secondSource); err != nil {
		t.Fatal(err)
	}
	createReview := func(id string, source domain.Task, offset time.Duration) {
		t.Helper()
		review := firstSource
		review.ID, review.Code, review.CreatedAt = id, "", source.CreatedAt.Add(offset)
		if err := database.CreateTask(ctx, review); err != nil {
			t.Fatal(err)
		}
		if err := database.CreatePetCodeReviewLink(ctx, review.ID, source.ID); err != nil {
			t.Fatal(err)
		}
	}
	createReview("review-old", firstSource, 0)
	createReview("review-tie-a", firstSource, time.Hour)
	createReview("review-tie-b", firstSource, time.Hour)
	createReview("review-new", firstSource, 2*time.Hour)
	createReview("review-second", secondSource, 0)

	grouped, err := database.PetCodeReviewLinksBySource(ctx, []string{firstSource.ID, secondSource.ID})
	if err != nil {
		t.Fatal(err)
	}
	ids := func(links []PetCodeReviewLink) []string {
		result := make([]string, len(links))
		for i, link := range links {
			result[i] = link.ReviewTaskID
		}
		return result
	}
	if got := ids(grouped[firstSource.ID]); !slices.Equal(got, []string{"review-old", "review-tie-a", "review-tie-b", "review-new"}) {
		t.Fatalf("first source order=%v", got)
	}
	if got := ids(grouped[secondSource.ID]); !slices.Equal(got, []string{"review-second"}) {
		t.Fatalf("second source=%v", got)
	}
	many := make([]string, 2*petDeskBatchSize+1)
	for i := range many {
		many[i] = domain.NewID("missing")
	}
	many[0], many[petDeskBatchSize], many[len(many)-1] = firstSource.ID, secondSource.ID, firstSource.ID
	across, err := database.PetCodeReviewLinksBySource(ctx, many)
	if err != nil || len(across) != 2 || !slices.Equal(grouped[firstSource.ID], across[firstSource.ID]) || !slices.Equal(grouped[secondSource.ID], across[secondSource.ID]) {
		t.Fatalf("cross-batch links: %+v, %v", across, err)
	}
	onlyFirst, err := database.PetCodeReviewLinksBySource(ctx, []string{firstSource.ID})
	if err != nil || len(onlyFirst) != 1 || len(onlyFirst[firstSource.ID]) != 4 {
		t.Fatalf("unrequested source leaked: %#v %v", onlyFirst, err)
	}
	empty, err := database.PetCodeReviewLinksBySource(ctx, nil)
	if err != nil || len(empty) != 0 {
		t.Fatalf("empty source set=%#v %v", empty, err)
	}
}
