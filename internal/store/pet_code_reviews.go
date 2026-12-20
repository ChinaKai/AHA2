package store

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// PetCodeReviewLink is one durable source/review association joined with the
// Review Task's current identity. CreatedAt lets callers order several reviews
// of the same source without trusting SQLite's text collation of RFC3339Nano.
type PetCodeReviewLink struct {
	FinishedAt   time.Time
	SourceTaskID string
	ReviewTaskID string
	Code         string
	Status       domain.TaskStatus
	CreatedAt    time.Time
	rowid        int64
}

// CreatePetCodeReviewLink is only called by the server's review creation flow.
// Links are immutable and local: task input, watches and sync cannot create them.
func (s *Store) CreatePetCodeReviewLink(ctx context.Context, reviewTaskID, sourceTaskID string) error {
	return s.CreatePetCodeReviewLinkAtHead(ctx, reviewTaskID, sourceTaskID, "")
}

func (s *Store) CreatePetCodeReviewLinkAtHead(ctx context.Context, reviewTaskID, sourceTaskID, sourceHead string) error {
	result, err := s.db.ExecContext(ctx, `INSERT INTO pet_code_reviews(review_task_id,source_task_id,source_head)
		SELECT review.id,source.id,? FROM tasks review JOIN tasks source ON source.project_id=review.project_id
		WHERE review.id=? AND source.id=? AND review.id<>source.id`, sourceHead, reviewTaskID, sourceTaskID)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return fmt.Errorf("invalid code review task link")
	}
	return nil
}

// PetCodeReviewsForSource returns reviews oldest first, with insertion order
// breaking ties. Parse RFC3339Nano: variable fractional digits do not sort as text.
// Cross-project links remain visible so approval checks can fail closed.
func (s *Store) PetCodeReviewsForSource(ctx context.Context, sourceTaskID string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT review.id,review.created_at FROM pet_code_reviews link
		JOIN tasks review ON review.id=link.review_task_id
		WHERE link.source_task_id=? ORDER BY review.rowid`, sourceTaskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type reviewTime struct {
		id        string
		createdAt time.Time
	}
	var reviews []reviewTime
	for rows.Next() {
		var id, createdAt string
		if err := rows.Scan(&id, &createdAt); err != nil {
			return nil, err
		}
		at, err := time.Parse(time.RFC3339Nano, createdAt)
		if err != nil {
			return nil, fmt.Errorf("invalid review creation time: %w", err)
		}
		reviews = append(reviews, reviewTime{id: id, createdAt: at})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.SliceStable(reviews, func(i, j int) bool { return reviews[i].createdAt.Before(reviews[j].createdAt) })
	ids := make([]string, len(reviews))
	for i, review := range reviews {
		ids[i] = review.id
	}
	return ids, nil
}

// PetCodeReviewLinksBySource returns the links for the given source Tasks,
// grouped by source and oldest first. One statement serves the whole
// work-state briefing; callers choose the newest in-flight review in memory so
// the query count does not grow with the number of waiting Tasks. The project
// equality keeps display on the same trusted link invariant as
// PetCodeReviewSource. SQLite serves the IN lookup from
// idx_pet_code_reviews_source and the caller sorts in memory, so the plan has
// neither a full link scan nor a temporary ORDER BY sort.
func (s *Store) PetCodeReviewLinksBySource(ctx context.Context, sourceTaskIDs []string) (map[string][]PetCodeReviewLink, error) {
	return s.petCodeReviewLinksBySource(ctx, sourceTaskIDs, true)
}

// Lists need the latest Turn's finish only if it succeeded. A single memory read
// already fetches the newest review's verdict and finish together.
func (s *Store) petCodeReviewLinksBySource(ctx context.Context, sourceTaskIDs []string, includeFinish bool) (map[string][]PetCodeReviewLink, error) {
	grouped := map[string][]PetCodeReviewLink{}
	// A watched task can also be in the recent set. Avoid appending the
	// same review twice when duplicate source IDs span two batches.
	ids := make([]string, 0, len(sourceTaskIDs))
	seen := make(map[string]bool, len(sourceTaskIDs))
	for _, id := range sourceTaskIDs {
		if !seen[id] {
			ids = append(ids, id)
			seen[id] = true
		}
	}
	finish := `''`
	if includeFinish {
		finish = `COALESCE((SELECT CASE WHEN status='succeeded' THEN finished_at ELSE '' END
			FROM turns WHERE task_id=review.id AND agent_id='main' ORDER BY sequence DESC LIMIT 1),'')`
	}
	err := petTaskIDBatches(ids, func(args []any) error {
		rows, err := s.db.QueryContext(ctx, `SELECT link.source_task_id,review.id,review.code,review.status,review.created_at,review.rowid,`+finish+`
		FROM pet_code_reviews link
		JOIN tasks review ON review.id=link.review_task_id
		JOIN tasks source ON source.id=link.source_task_id AND source.project_id=review.project_id
		WHERE link.source_task_id IN (`+placeholders(len(args))+`)`, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var link PetCodeReviewLink
			var createdAt, finishedAt string
			if err := rows.Scan(&link.SourceTaskID, &link.ReviewTaskID, &link.Code, &link.Status, &createdAt, &link.rowid, &finishedAt); err != nil {
				return err
			}
			at, err := time.Parse(time.RFC3339Nano, createdAt)
			if err != nil {
				return fmt.Errorf("invalid review creation time: %w", err)
			}
			link.FinishedAt = parseTime(finishedAt)
			link.CreatedAt = at
			grouped[link.SourceTaskID] = append(grouped[link.SourceTaskID], link)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	for source, links := range grouped {
		sort.SliceStable(links, func(i, j int) bool {
			if links[i].CreatedAt.Equal(links[j].CreatedAt) {
				return links[i].rowid < links[j].rowid
			}
			return links[i].CreatedAt.Before(links[j].CreatedAt)
		})
		grouped[source] = links
	}
	return grouped, nil
}

// PetCodeReviewSource revalidates the endpoints so a stale or invalid link never
// grants the review-task completion exemption.
func (s *Store) PetCodeReviewSource(ctx context.Context, reviewTaskID string) (string, error) {
	var sourceID string
	err := s.db.QueryRowContext(ctx, `SELECT source.id FROM pet_code_reviews link
		JOIN tasks review ON review.id=link.review_task_id
		JOIN tasks source ON source.id=link.source_task_id
		WHERE review.id=? AND review.id<>source.id AND review.project_id=source.project_id`, reviewTaskID).Scan(&sourceID)
	return sourceID, err
}

func (s *Store) PetCodeReviewSourceHead(ctx context.Context, reviewTaskID, sourceTaskID string) (string, error) {
	var head string
	err := s.db.QueryRowContext(ctx, `SELECT source_head FROM pet_code_reviews
		WHERE review_task_id=? AND source_task_id=?`, reviewTaskID, sourceTaskID).Scan(&head)
	return head, err
}

// PetCodeReviewVerdictHead reads only the input claimed by the successful
// review Turn. A pending or interrupted follow-up cannot change that Turn's
// baseline. Older reviews retain the original link's baseline.
func (s *Store) PetCodeReviewVerdictHead(ctx context.Context, turn domain.Turn, sourceTaskID string) (string, error) {
	var head string
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE((
		SELECT json_extract(payload_json,'$.pet_review_head') FROM agent_inbox
		WHERE task_id=?1 AND target_agent_id='main' AND source_kind='pet_delegate_message'
		  AND batch_id=?3 AND batch_id<>'' AND json_extract(payload_json,'$.pet_review_head') IS NOT NULL
		ORDER BY sequence DESC LIMIT 1
	), CASE WHEN EXISTS(
		SELECT 1 FROM turns prior
		JOIN agent_inbox inbox ON inbox.batch_id=prior.inbox_batch_id AND inbox.task_id=prior.task_id
		WHERE prior.task_id=?1 AND prior.agent_id='main' AND prior.sequence<?4
		  AND inbox.batch_id<>'' AND inbox.source_kind='pet_delegate_message'
		  AND json_extract(inbox.payload_json,'$.pet_review_head') IS NOT NULL
	) THEN '' ELSE source_head END)
	FROM pet_code_reviews WHERE review_task_id=?1 AND source_task_id=?2`,
		turn.TaskID, sourceTaskID, turn.InboxBatchID, turn.Sequence).Scan(&head)
	return head, err
}

func (s *Store) migratePetCodeReviewSourceHead(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var applied bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=182)`).Scan(&applied); err != nil || applied {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		ALTER TABLE pet_code_reviews ADD COLUMN source_head TEXT NOT NULL DEFAULT '';
		INSERT INTO schema_migrations(version, applied_at) VALUES(182, strftime('%Y-%m-%dT%H:%M:%fZ','now'));
	`); err != nil {
		return err
	}
	return tx.Commit()
}
