package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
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

// Capture the statements the readers actually execute, including the Turn
// subquery inside the batched link lookup.
func TestPetCodeReviewTurnReadPlans(t *testing.T) {
	var queries []string
	SetSQLQueryObserverForTest(func(q string) { queries = append(queries, q) })
	defer SetSQLQueryObserverForTest(nil)
	f := newHistoryFixture(t)
	SetSQLQueryObserverForTest(nil)
	db, ctx := f.database, f.ctx
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	source := f.task
	source.ID, source.Code = "source", ""
	must(db.CreateTask(ctx, source))
	for i := range 12 {
		older := source
		older.ID, older.CreatedAt = fmt.Sprint("earlier-", i), source.CreatedAt.Add(-time.Minute)
		must(db.CreateTask(ctx, older))
		must(db.CreatePetCodeReviewLink(ctx, older.ID, source.ID))
	}
	must(db.CreatePetCodeReviewLink(ctx, f.task.ID, source.ID))
	const history = 2048
	_, err := db.db.ExecContext(ctx, `WITH RECURSIVE seq(n) AS (
		SELECT 1 UNION ALL SELECT n+1 FROM seq WHERE n<?
	) INSERT INTO turns(id,task_id,agent_id,sequence,input_message_id,status,runtime_config_snapshot_id,queued_at)
	SELECT 'old-'||n,?,'main',n,?,'succeeded',?,'' FROM seq`, history, f.task.ID, f.message, f.task.RuntimeConfigSnapshotID)
	must(err)
	f.next = history
	last := f.turn("verdict", "main", "review", domain.TurnSucceeded, nil)
	f.turn("later-sub", "sub-001", "review", domain.TurnSucceeded, nil)

	check := func(query, id string, link, turn bool) {
		t.Helper()
		plan := petInsightsPlan(t, db, query, id)
		t.Log(plan)
		if strings.Contains(plan, "SCAN ") || strings.Contains(plan, "TEMP B-TREE") ||
			link != strings.Contains(plan, "SEARCH link USING INDEX idx_pet_code_reviews_source (source_task_id=?)") ||
			turn != strings.Contains(plan, "SEARCH turns USING INDEX idx_turns_agent (task_id=? AND agent_id=?)") ||
			strings.Count(query, "FROM turns") != strings.Count(query, "ORDER BY sequence DESC LIMIT 1") ||
			strings.Count(query, "FROM turns") > 1 {
			t.Fatalf("unexpected plan for %s:\n%s", query, plan)
		}
	}
	queries = nil
	links, err := db.PetCodeReviewLinksBySource(ctx, []string{source.ID})
	must(err)
	if len(queries) != 1 || len(links[source.ID]) != 13 || !links[source.ID][12].FinishedAt.Equal(last.FinishedAt) {
		t.Fatalf("batch read: %d statements, links=%+v", len(queries), links)
	}
	check(queries[0], source.ID, true, true)
	queries = nil
	review, result := db.MemoryReview(ctx, source.ID)
	if len(queries) != 3 || review == nil || review.TaskID != f.task.ID || !review.At.Equal(last.FinishedAt) || result != last.Result ||
		!strings.Contains(queries[2], "FROM pet_code_reviews WHERE review_task_id=") {
		t.Fatalf("single read: %d statements, review=%+v", len(queries), review)
	}
	check(queries[0], source.ID, true, false)
	check(queries[1], f.task.ID, false, true)
	// The existing verdict provenance check also tests for earlier delegated
	// heads. This is a task-scoped range, not a latest-row lookup.
	plan := petInsightsPlan(t, db, queries[2], f.task.ID, source.ID, last.InboxBatchID, last.Sequence)
	if strings.Contains(plan, "SCAN ") || !strings.Contains(plan, "SEARCH prior USING INDEX idx_turns_agent (task_id=? AND agent_id=? AND sequence<?)") ||
		strings.Count(plan, "idx_agent_inbox_task_batch_source") != 2 {
		t.Fatalf("review head plan: %s", plan)
	}
	f.turn("failed", "main", "retry", domain.TurnFailed, nil)
	links, err = db.PetCodeReviewLinksBySource(ctx, []string{source.ID})
	must(err)
	if !links[source.ID][12].FinishedAt.IsZero() {
		t.Fatal("failed follow-up revived an earlier successful review")
	}
}
