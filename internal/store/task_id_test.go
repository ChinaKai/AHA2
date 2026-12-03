package store

import (
	"fmt"
	"path/filepath"
	"regexp"
	"testing"
	"testing/cryptotest"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func openTaskIDTestStore(t *testing.T) (*Store, domain.Task, domain.RuntimeConfigSnapshot) {
	t.Helper()
	database, err := Open(t.Context(), filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	task := createStoreTestTask(t, database)
	snapshot, err := database.RuntimeSnapshot(t.Context(), task.RuntimeConfigSnapshotID)
	if err != nil {
		t.Fatal(err)
	}
	return database, task, snapshot
}

var taskIDPattern = regexp.MustCompile(`^task_([0-9]{3,})_[0-9a-f]{6}$`)

func assertTaskIDMatchesCode(t *testing.T, task domain.Task) {
	t.Helper()
	parts := taskIDPattern.FindStringSubmatch(task.ID)
	if parts == nil || task.Code != "task-"+parts[1] {
		t.Fatalf("task ID %q does not match code %q", task.ID, task.Code)
	}
}

func TestCreateTaskIDsPreserveExplicitIDsAndSurviveCodeReuse(t *testing.T) {
	ctx := t.Context()
	cryptotest.SetGlobalRandom(t, 1)
	database, explicit, snapshot := openTaskIDTestStore(t)

	// The fixture uses CreateTaskWithSnapshot with an explicit legacy ID.
	stored, err := database.TaskByCode(ctx, "task-001")
	if err != nil || stored.ID != explicit.ID {
		t.Fatalf("explicit snapshot task ID = %q, want %q, err = %v", stored.ID, explicit.ID, err)
	}
	input := explicit
	input.ID = "task_pet"
	if err := database.CreateTask(ctx, input); err != nil {
		t.Fatal(err)
	}
	stored, err = database.TaskByCode(ctx, "task-002")
	if err != nil || stored.ID != input.ID {
		t.Fatalf("explicit task ID = %q, want %q, err = %v", stored.ID, input.ID, err)
	}

	input.ID = ""
	if err := database.CreateTask(ctx, input); err != nil {
		t.Fatal(err)
	}
	first, err := database.TaskByCode(ctx, "task-003")
	if err != nil {
		t.Fatal(err)
	}
	assertTaskIDMatchesCode(t, first)
	if err := database.DeleteTask(ctx, first.ID); err != nil {
		t.Fatal(err)
	}

	snapshot.ID = domain.NewID("runtime")
	input.RuntimeConfigSnapshotID = snapshot.ID
	replacement, err := database.CreateTaskWithSnapshot(ctx, snapshot, input)
	if err != nil {
		t.Fatal(err)
	}
	assertTaskIDMatchesCode(t, replacement)
	if replacement.Code != first.Code || replacement.ID == first.ID {
		t.Fatalf("replacement = %s (%s), want code %s and a different ID from %s",
			replacement.ID, replacement.Code, first.Code, first.ID)
	}
	if stored, err := database.TaskByCode(ctx, replacement.Code); err != nil || stored.ID != replacement.ID {
		t.Fatalf("stored replacement ID = %q, want %q, err = %v", stored.ID, replacement.ID, err)
	}
}

func TestConcurrentTaskCreationKeepsIDsAlignedWithCodes(t *testing.T) {
	ctx := t.Context()
	database, seed, snapshot := openTaskIDTestStore(t)
	const count = 12
	start := make(chan struct{})
	results := make(chan error, count)
	for index := range count {
		go func() {
			<-start
			input := seed
			input.ID = ""
			if index%2 == 0 {
				results <- database.CreateTask(ctx, input)
				return
			}
			config := snapshot
			config.ID = domain.NewID("runtime")
			input.RuntimeConfigSnapshotID = config.ID
			_, err := database.CreateTaskWithSnapshot(ctx, config, input)
			results <- err
		}()
	}
	close(start)
	for range count {
		if err := <-results; err != nil {
			t.Error(err)
		}
	}
	tasks, err := database.ListTasks(ctx, seed.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != count+1 {
		t.Fatalf("stored %d tasks, want %d", len(tasks), count+1)
	}
	seenIDs := make(map[string]bool, count)
	seenCodes := make(map[string]bool, count)
	for _, task := range tasks {
		if task.ID == seed.ID {
			continue
		}
		assertTaskIDMatchesCode(t, task)
		if seenIDs[task.ID] || seenCodes[task.Code] {
			t.Fatalf("duplicate task ID or code: %s (%s)", task.ID, task.Code)
		}
		seenIDs[task.ID] = true
		seenCodes[task.Code] = true
	}
	for index := 2; index <= count+1; index++ {
		code := fmt.Sprintf("task-%03d", index)
		if !seenCodes[code] {
			t.Errorf("missing task code %s", code)
		}
	}
}
