package app

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

// TaskMemoryForRead is the common projection for the detail, agent API and
// Turn builder. The builder already has the relevant Main Turns. A detail's
// latest round alone cannot answer which Main last finished.
func TaskMemoryForRead(ctx context.Context, db *store.Store, task domain.Task, turns []domain.Turn) (domain.TaskMemory, error) {
	m, err := db.TaskMemory(ctx, task.ID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return domain.TaskMemory{}, err
	}
	if turns == nil {
		turns, err = db.MemoryMainTurns(ctx, task.ID)
		if err != nil {
			return domain.TaskMemory{}, err
		}
	}
	review, result := db.MemoryReview(ctx, task.ID)
	if review != nil {
		verdict := petCodeReviewVerdict(result)
		if verdict == petCodeReviewApprove && strings.Contains(strings.ToUpper(result), petCodeReviewRequestChanges) {
			verdict = ""
		}
		review.Verdict = strings.TrimPrefix(verdict, "VERDICT: ")
	}
	facts := domain.MemoryFacts{Review: review, Merge: db.MemoryMerge(ctx, task.ID)}
	return m.Project(task, turns, facts), nil
}
