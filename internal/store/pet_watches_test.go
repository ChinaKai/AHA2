package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"
)

func openPetWatchTestStore(t *testing.T) (*Store, context.Context) {
	t.Helper()
	ctx := context.Background()
	database, err := Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	return database, ctx
}

func TestCancelPetTaskWatchIgnoreDeletesPreviousFollow(t *testing.T) {
	database, ctx := openPetWatchTestStore(t)
	now := time.Now().UTC()
	const taskID, ignoreOnlyReason = "task-followed-ignore", "ignored"

	if err := database.UpsertPetTaskWatch(ctx, taskID, "manual", now); err != nil {
		t.Fatal(err)
	}
	if err := database.IgnorePetTaskWatch(ctx, taskID, ignoreOnlyReason, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	watch, err := database.PetTaskWatch(ctx, taskID)
	if err != nil || !watch.Ignored || watch.Reason != ignoreOnlyReason {
		t.Fatalf("followed ignored watch=%#v err=%v", watch, err)
	}
	// A status listener may have read the follow before the Owner muted it.
	if err := database.MarkPetTaskWatchNotified(ctx, taskID, "waiting_user", "turn-1", now.Add(2*time.Second)); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("mark notification for ignored watch: %v", err)
	}
	if stored, err := database.PetTaskWatch(ctx, taskID); err != nil || stored != watch {
		t.Fatalf("notification changed ignored watch: got=%+v want=%+v err=%v", stored, watch, err)
	}

	// Simulate a pre-three-state row: an ignored Task still recorded its follow source.
	if _, err := database.db.ExecContext(ctx, "UPDATE pet_task_watches SET reason='manual' WHERE task_id=?", taskID); err != nil {
		t.Fatal(err)
	}
	if removed, err := database.CancelPetTaskWatchIgnore(ctx, taskID); err != nil || !removed {
		t.Fatalf("cancel ignore removed=%v err=%v", removed, err)
	}
	if _, err := database.PetTaskWatch(ctx, taskID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("legacy ignore remained: %v", err)
	}
}

func TestIgnoredRowCannotBeOverwrittenByFollowAndRestoresToUnfollowed(t *testing.T) {
	database, ctx := openPetWatchTestStore(t)
	now := time.Now().UTC()
	const taskID, ignoreOnlyReason = "task-ignore-only", "ignored"

	if err := database.IgnorePetTaskWatch(ctx, taskID, ignoreOnlyReason, now); err != nil {
		t.Fatal(err)
	}
	watch, err := database.PetTaskWatch(ctx, taskID)
	if err != nil || !watch.Ignored || watch.Reason != ignoreOnlyReason {
		t.Fatalf("ignore-only watch=%#v err=%v", watch, err)
	}

	// A manual or automatic follow that lands after the ignore must not rewrite
	// the ignore-only row into a follow.
	if err := database.UpsertPetTaskWatch(ctx, taskID, "auto", now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	watch, err = database.PetTaskWatch(ctx, taskID)
	if err != nil || !watch.Ignored || watch.Reason != ignoreOnlyReason {
		t.Fatalf("follow overwrote ignore row=%#v err=%v", watch, err)
	}

	removed, err := database.CancelPetTaskWatchIgnore(ctx, taskID)
	if err != nil || !removed {
		t.Fatalf("cancel ignore removed=%v err=%v", removed, err)
	}
	if _, err := database.PetTaskWatch(ctx, taskID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("ignore-only restore left a watch row: %v", err)
	}
}

func TestConcurrentIgnoreAndFollowNeverCorruptsWatchState(t *testing.T) {
	database, ctx := openPetWatchTestStore(t)
	now := time.Now().UTC()
	const ignoreOnlyReason = "ignored"

	const taskCount = 24
	taskIDs := make([]string, taskCount)
	for index := range taskIDs {
		taskIDs[index] = "task-race-" + strconv.Itoa(index)
	}

	var wait sync.WaitGroup
	for _, taskID := range taskIDs {
		taskID := taskID
		wait.Add(2)
		go func() {
			defer wait.Done()
			if err := database.IgnorePetTaskWatch(ctx, taskID, ignoreOnlyReason, now); err != nil {
				t.Errorf("ignore %s: %v", taskID, err)
			}
		}()
		go func() {
			defer wait.Done()
			if err := database.UpsertPetTaskWatch(ctx, taskID, "auto", now); err != nil {
				t.Errorf("follow %s: %v", taskID, err)
			}
		}()
	}
	wait.Wait()

	for _, taskID := range taskIDs {
		watch, err := database.PetTaskWatch(ctx, taskID)
		if err != nil || !watch.Ignored {
			t.Fatalf("watch after race=%#v err=%v", watch, err)
		}
		if watch.Reason != ignoreOnlyReason {
			t.Fatalf("ignore left follow provenance: %+v", watch)
		}
		if removed, err := database.RemovePetTaskFollow(ctx, taskID); err != nil || removed {
			t.Fatalf("stale unfollow removed an ignore: %v, %v", removed, err)
		}
		if removed, err := database.CancelPetTaskWatchIgnore(ctx, taskID); err != nil || !removed {
			t.Fatalf("cancel ignore removed=%v err=%v", removed, err)
		}
		if _, err := database.PetTaskWatch(ctx, taskID); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("ignore cancelled but row remained: %v", err)
		}
	}
}

func TestOwnerWatchActionsDoNotOverwriteStaleState(t *testing.T) {
	database, ctx := openPetWatchTestStore(t)
	now := time.Now().UTC()
	const id = "task-race-owner"
	if err := database.IgnorePetTaskWatch(ctx, id, "ignored", now); err != nil {
		t.Fatal(err)
	}
	later := now.Add(time.Second)
	if err := database.IgnorePetTaskWatch(ctx, id, "ignored", later); err != nil {
		t.Fatal(err)
	}
	if followed, err := database.FollowIgnoredPetTaskWatch(ctx, id, now, later); err != nil || followed {
		t.Fatalf("stale follow changed a newer ignore: %v, %v", followed, err)
	}
	if followed, err := database.FollowIgnoredPetTaskWatch(ctx, id, later, later); err != nil || !followed {
		t.Fatalf("explicit follow of current ignore failed: %v, %v", followed, err)
	}
	if removed, err := database.CancelPetTaskWatchIgnore(ctx, id); err != nil || removed {
		t.Fatalf("stale cancellation removed the follow: %v, %v", removed, err)
	}
	if watch, err := database.PetTaskWatch(ctx, id); err != nil || watch.IsIgnored() || watch.Reason != "manual" {
		t.Fatalf("owner's follow was lost: %+v, %v", watch, err)
	}
}
