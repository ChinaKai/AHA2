package store

import (
	"context"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// agentStatusTestTurn adds a Turn of agentID to the Task of first. Each Turn
// names a Round of its own, without a row: the Agent status does not look at
// Rounds.
func agentStatusTestTurn(t *testing.T, database *Store, first domain.Turn, agentID string, status domain.TurnStatus) domain.Turn {
	t.Helper()
	turn, err := database.CreateAgentTurn(context.Background(), domain.Turn{
		ID: domain.NewID("turn"), TaskID: first.TaskID, RoundID: domain.NewID("round"), AgentID: agentID,
		InputMessageID: first.InputMessageID, Status: status,
		RuntimeConfigSnapshotID: first.RuntimeConfigSnapshotID,
		Attempt:                 1, Required: true, QueuedAt: time.Now().UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}
	return turn
}

// agentStatusTestAgent sets an Agent's status, adding the Agent if it is not
// the Task's main one.
func agentStatusTestAgent(t *testing.T, database *Store, task domain.Task, agentID, status string, at time.Time) {
	t.Helper()
	if agentID != "main" {
		if _, err := database.UpsertTaskAgent(context.Background(), domain.TaskAgent{
			TaskID: task.ID, AgentID: agentID, Role: "worker", Status: "idle", Title: agentID,
			RuntimeConfigSnapshotID: task.RuntimeConfigSnapshotID, CreatedAt: at, UpdatedAt: at,
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := database.UpdateTaskAgentStatus(context.Background(), task.ID, agentID, status, at); err != nil {
		t.Fatal(err)
	}
}

func agentStatusTestWant(t *testing.T, database *Store, taskID, agentID, status string, at time.Time) {
	t.Helper()
	agent, err := database.TaskAgent(context.Background(), taskID, agentID)
	if err != nil {
		t.Fatal(err)
	}
	if agent.Status != status || !agent.UpdatedAt.Equal(at) {
		t.Fatalf("%s/%s status=%s updated=%s, want %s at %s", taskID, agentID, agent.Status, agent.UpdatedAt, status, at)
	}
}

// A Turn stores its Agent's status only while it is the Agent's latest Turn.
// A later Turn of the same Agent keeps the write out whether it is still
// running or already over, and can itself still write.
func TestUpdateTaskAgentStatusFromTurnBelongsToLatestTurn(t *testing.T) {
	seeded := time.Date(2026, 12, 16, 8, 0, 0, 0, time.UTC)
	late := seeded.Add(time.Minute)
	for _, newer := range []domain.TurnStatus{"", domain.TurnQueued, domain.TurnRunning, domain.TurnSucceeded, domain.TurnFailed, domain.TurnInterrupted} {
		for _, status := range []string{"idle", "failed", "interrupted"} {
			name := "latest/" + status
			if newer != "" {
				name = "newer-" + string(newer) + "/" + status
			}
			t.Run(name, func(t *testing.T) {
				ctx := context.Background()
				database := openCurrentSchemaTestStore(t, ctx)
				task, _, first := liveInboxTestTurn(t, database)
				if err := database.UpdateTaskAgentStatus(ctx, task.ID, "main", "running", seeded); err != nil {
					t.Fatal(err)
				}
				if newer == "" {
					stored, err := database.UpdateTaskAgentStatusFromTurn(ctx, first, status, late)
					if err != nil || !stored {
						t.Fatalf("latest Turn stored=%t err=%v, want stored", stored, err)
					}
					agentStatusTestWant(t, database, task.ID, "main", status, late)
					return
				}
				next := agentStatusTestTurn(t, database, first, "main", newer)
				stored, err := database.UpdateTaskAgentStatusFromTurn(ctx, first, status, late)
				if err != nil || stored {
					t.Fatalf("older Turn stored=%t err=%v, want the write kept out", stored, err)
				}
				agentStatusTestWant(t, database, task.ID, "main", "running", seeded)
				stored, err = database.UpdateTaskAgentStatusFromTurn(ctx, next, status, late)
				if err != nil || !stored {
					t.Fatalf("newer Turn stored=%t err=%v, want stored", stored, err)
				}
				agentStatusTestWant(t, database, task.ID, "main", status, late)
			})
		}
	}
}

// Only later Turns of the same Agent in the same Task count. A later Turn of
// another Agent, or of another Task, does not keep the write out, and the
// write touches no other Agent's row. A Turn that is not the Agent's own
// stores nothing.
func TestUpdateTaskAgentStatusFromTurnIgnoresOtherAgentsAndTasks(t *testing.T) {
	ctx := context.Background()
	database := openCurrentSchemaTestStore(t, ctx)
	seeded := time.Date(2026, 12, 16, 8, 0, 0, 0, time.UTC)
	late := seeded.Add(time.Minute)

	task, _, mainTurn := liveInboxTestTurn(t, database)
	mainTurn, err := database.Turn(ctx, mainTurn.ID)
	if err != nil {
		t.Fatal(err)
	}
	agentStatusTestAgent(t, database, task, "main", "running", seeded)
	agentStatusTestAgent(t, database, task, "worker", "running", seeded)
	workerTurn := agentStatusTestTurn(t, database, mainTurn, "worker", domain.TurnRunning)
	// Turn sequences count per Task: give the other Task later ones.
	other, _, otherFirst := liveInboxTestTurn(t, database)
	agentStatusTestAgent(t, database, other, "main", "running", seeded)
	otherLatest := agentStatusTestTurn(t, database, otherFirst, "main", domain.TurnRunning)
	if mainTurn.Sequence < 1 || workerTurn.Sequence <= mainTurn.Sequence || otherLatest.Sequence <= mainTurn.Sequence {
		t.Fatalf("fixture sequences main=%d worker=%d other=%d", mainTurn.Sequence, workerTurn.Sequence, otherLatest.Sequence)
	}

	for name, foreign := range map[string]domain.Turn{
		"another Agent's Turn": {ID: workerTurn.ID, TaskID: task.ID, AgentID: "main"},
		"another Task's Turn":  {ID: otherLatest.ID, TaskID: task.ID, AgentID: "main"},
		"an unknown Turn":      {ID: domain.NewID("turn"), TaskID: task.ID, AgentID: "main"},
		"an older Turn of another Task": {
			ID: otherFirst.ID, TaskID: task.ID, AgentID: "main",
		},
	} {
		stored, err := database.UpdateTaskAgentStatusFromTurn(ctx, foreign, "failed", late)
		if err != nil || stored {
			t.Fatalf("%s stored=%t err=%v, want nothing stored", name, stored, err)
		}
	}
	agentStatusTestWant(t, database, task.ID, "main", "running", seeded)

	stored, err := database.UpdateTaskAgentStatusFromTurn(ctx, mainTurn, "idle", late)
	if err != nil || !stored {
		t.Fatalf("main stored=%t err=%v behind a later Turn of another Agent and of another Task", stored, err)
	}
	agentStatusTestWant(t, database, task.ID, "main", "idle", late)
	agentStatusTestWant(t, database, task.ID, "worker", "running", seeded)
	agentStatusTestWant(t, database, other.ID, "main", "running", seeded)

	stored, err = database.UpdateTaskAgentStatusFromTurn(ctx, workerTurn, "failed", late.Add(time.Minute))
	if err != nil || !stored {
		t.Fatalf("worker stored=%t err=%v", stored, err)
	}
	agentStatusTestWant(t, database, task.ID, "worker", "failed", late.Add(time.Minute))
	agentStatusTestWant(t, database, task.ID, "main", "idle", late)
	agentStatusTestWant(t, database, other.ID, "main", "running", seeded)
}

// The next Turn is being created in a write transaction that has not
// committed when the older Turn's write arrives. The write has to decide
// after that commit: a check made before it would still see the older Turn
// as the latest and then store idle over the new Turn's queued.
func TestUpdateTaskAgentStatusFromTurnDecidesAfterAConcurrentTurnInsert(t *testing.T) {
	ctx := context.Background()
	database := openCurrentSchemaTestStore(t, ctx)
	claimedAt := time.Date(2026, 12, 16, 8, 0, 0, 0, time.UTC)
	task, _, first := liveInboxTestTurn(t, database)
	first, err := database.Turn(ctx, first.ID)
	if err != nil {
		t.Fatal(err)
	}

	tx, err := database.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	next := first
	next.ID, next.Sequence, next.Status, next.InboxBatchID = domain.NewID("turn"), first.Sequence+1, domain.TurnQueued, "batch-next"
	next.RoundID = domain.NewID("round")
	if err := insertTurnTx(ctx, tx, next); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE task_agents SET status='queued',updated_at=? WHERE task_id=? AND agent_id='main'`,
		timeString(claimedAt), task.ID); err != nil {
		t.Fatal(err)
	}
	type outcome struct {
		stored bool
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		stored, err := database.UpdateTaskAgentStatusFromTurn(ctx, first, "idle", claimedAt.Add(time.Minute))
		done <- outcome{stored, err}
	}()
	// Give the write time to reach the database. It cannot finish before
	// the commit; if it has not even started, the result is the same.
	select {
	case got := <-done:
		t.Fatalf("the write finished inside another write transaction: %+v", got)
	case <-time.After(200 * time.Millisecond):
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-done:
		if got.err != nil || got.stored {
			t.Fatalf("older Turn stored=%t err=%v after the next Turn committed", got.stored, got.err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the write did not finish after the commit")
	}
	agentStatusTestWant(t, database, task.ID, "main", "queued", claimedAt)
}
