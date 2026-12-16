package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func TestRecentBackendTurnResultsNewestFirstAndBounded(t *testing.T) {
	ctx := context.Background()
	database, err := Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if results, err := database.RecentBackendTurnResults(ctx, "task_pet", "main", 10); err != nil || len(results) != 0 {
		t.Fatalf("empty table results=%v err=%v", results, err)
	}
	finished := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	conn := rawConn(t, database)
	seed := func(id, taskID, agentID string, sequence int, status domain.TurnStatus, failure string) {
		t.Helper()
		at := timeString(finished.Add(time.Duration(sequence) * time.Minute))
		if _, err := conn.ExecContext(ctx, `
			INSERT INTO turns(id,task_id,agent_id,sequence,input_message_id,status,error,runtime_config_snapshot_id,queued_at,finished_at,round_id)
			VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
			id, taskID, agentID, sequence, "message", string(status), failure, "snapshot-"+id, at, at, "round-"+id); err != nil {
			t.Fatal(err)
		}
	}
	seed("ok", "task_pet", "main", 1, domain.TurnSucceeded, "")
	seed("limited", "task_pet", "main", 2, domain.TurnFailed, "usage_limit_reached")
	seed("interrupted", "task_pet", "main", 3, domain.TurnInterrupted, "")
	seed("running", "task_pet", "main", 4, domain.TurnRunning, "")
	seed("other-agent", "task_pet", "worker", 5, domain.TurnFailed, "usage_limit_reached")
	seed("other-task", "task_other", "main", 6, domain.TurnFailed, "usage_limit_reached")

	results, err := database.RecentBackendTurnResults(ctx, "task_pet", "main", 10)
	if err != nil || len(results) != 2 {
		t.Fatalf("results=%+v err=%v", results, err)
	}
	newest, oldest := results[0], results[1]
	if newest.ID != "limited" || newest.Status != domain.TurnFailed || newest.Error != "usage_limit_reached" ||
		newest.RuntimeConfigSnapshotID != "snapshot-limited" || !newest.FinishedAt.Equal(finished.Add(2*time.Minute)) {
		t.Fatalf("newest result=%+v", newest)
	}
	if oldest.ID != "ok" || oldest.Status != domain.TurnSucceeded {
		t.Fatalf("oldest result=%+v", oldest)
	}
	limited, err := database.RecentBackendTurnResults(ctx, "task_pet", "main", 1)
	if err != nil || len(limited) != 1 || limited[0].ID != "limited" {
		t.Fatalf("limited results=%+v err=%v", limited, err)
	}
}
