package app

import (
	"errors"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// TestCollabMCPSubmitSameSlotTwiceInOneBatchLeavesTheAcceptedSubAlone covers a
// batch whose two actions land on one sub-agent because one names it and the
// other leaves agent_id blank. The second action is a duplicate within the
// batch. It must be refused before it touches anything: the sub-agent keeps the
// model, managed account and title the accepted action gave it, and the
// refusal is reported as a duplicate even when the second action's model
// selection would not have applied.
func TestCollabMCPSubmitSameSlotTwiceInOneBatchLeavesTheAcceptedSubAlone(t *testing.T) {
	managed := domain.AccountModeManaged
	action := func(agentID, title string, model AgentModelConfigInput) AgentCollabMCPAction {
		return AgentCollabMCPAction{
			AgentID: collabStringPtr(agentID), Title: collabStringPtr(title),
			Assignment: collabStringPtr("do the work"), AgentModelConfigInput: model,
		}
	}
	idleSub := func(t *testing.T, f *collabRuntimeFixture, agentID string) {
		t.Helper()
		now := time.Now().UTC()
		if _, err := f.database.UpsertTaskAgent(t.Context(), domain.TaskAgent{
			TaskID: f.task.ID, AgentID: agentID, Role: "sub", Status: "idle", Title: "Idle",
			RuntimeConfigSnapshotID: f.mainSnapshot.ID, InheritMain: true, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
	}
	// duplicateInBatch asserts the batch kept its first action and refused the
	// second as a within-batch duplicate of agentID.
	duplicateInBatch := func(t *testing.T, f *collabRuntimeFixture, err error, agentID string) {
		t.Helper()
		var rejected *CollaborationAssignmentError
		if !errors.As(err, &rejected) {
			t.Fatalf("submit err=%v, want a partial batch", err)
		}
		if rejected.BatchID == "" || rejected.Created != 1 || len(rejected.Accepted) != 1 || rejected.Accepted[0] != agentID {
			t.Fatalf("accepted=%v created=%d batch=%q, want only %s", rejected.Accepted, rejected.Created, rejected.BatchID, agentID)
		}
		if len(rejected.Rejected) != 1 || rejected.Rejected[0].AgentID != agentID ||
			rejected.Rejected[0].Code != CollaborationAssignmentDuplicate ||
			rejected.Rejected[0].Reason != CollaborationAssignmentDuplicateInBatch ||
			rejected.Code() != CollaborationAssignmentDuplicate {
			t.Fatalf("rejected=%+v code=%s, want %s/%s for %s", rejected.Rejected, rejected.Code(),
				CollaborationAssignmentDuplicate, CollaborationAssignmentDuplicateInBatch, agentID)
		}
	}

	t.Run("blank id first, then the same slot by name", func(t *testing.T) {
		f := newCollabRuntimeFixture(t, "workspace-write")
		_, err := f.submitActions(t,
			action("", "Title A", AgentModelConfigInput{AgyAccountID: &f.agyOther.ID}),
			action("sub-001", "Title B", AgentModelConfigInput{ModelID: f.provider.ID}),
		)
		duplicateInBatch(t, f, err, "sub-001")
		agent, snapshot := f.subSnapshot(t, "sub-001")
		if agent.Title != "Title A" || agent.InheritMain || snapshot.ModelSource() != domain.ModelSourceAgyNative ||
			snapshot.AgyAccountID != f.agyOther.ID || snapshot.ModelID == f.provider.ID {
			t.Fatalf("sub-001 was overwritten: title=%q source=%s agy=%q model=%q",
				agent.Title, snapshot.ModelSource(), snapshot.AgyAccountID, snapshot.ModelID)
		}
	})

	t.Run("existing idle sub by name first, then a blank id that resolves to it", func(t *testing.T) {
		f := newCollabRuntimeFixture(t, "workspace-write")
		idleSub(t, f, "sub-002")
		// The blank action is the second one, so its fallback slot is sub-002.
		_, err := f.submitActions(t,
			action("sub-002", "Title A", AgentModelConfigInput{AgyAccountID: &f.agyOther.ID}),
			action("", "Title B", AgentModelConfigInput{ModelID: f.provider.ID}),
		)
		duplicateInBatch(t, f, err, "sub-002")
		agent, snapshot := f.subSnapshot(t, "sub-002")
		if agent.Title != "Title A" || agent.InheritMain || snapshot.ModelSource() != domain.ModelSourceAgyNative ||
			snapshot.AgyAccountID != f.agyOther.ID || snapshot.ModelID == f.provider.ID {
			t.Fatalf("sub-002 was overwritten: title=%q source=%s agy=%q model=%q",
				agent.Title, snapshot.ModelSource(), snapshot.AgyAccountID, snapshot.ModelID)
		}
		if agents, err := f.database.ListTaskAgents(t.Context(), f.task.ID); err != nil || len(agents) != 2 {
			t.Fatalf("agents=%d err=%v, want Main and sub-002 only", len(agents), err)
		}
	})

	t.Run("the duplicate's model does not fit the source the first action just set", func(t *testing.T) {
		f := newCollabRuntimeFixture(t, "workspace-write")
		// The first action moves the new sub-agent to Claude. An Agy account
		// alone is not a valid selection on a Claude sub-agent, so applying
		// the second action would fail as a model rejection.
		_, err := f.submitActions(t,
			action("", "Title A", AgentModelConfigInput{
				ModelSource: domain.ModelSourceClaudeNative, WireModel: "sonnet", ClaudeAccountID: &f.claude.ID, AccountMode: managed,
			}),
			action("sub-001", "Title B", AgentModelConfigInput{AgyAccountID: &f.agyOther.ID}),
		)
		duplicateInBatch(t, f, err, "sub-001")
		agent, snapshot := f.subSnapshot(t, "sub-001")
		if agent.Title != "Title A" || snapshot.ModelSource() != domain.ModelSourceClaudeNative ||
			snapshot.ClaudeAccountID != f.claude.ID || snapshot.AgyAccountID != "" {
			t.Fatalf("sub-001 was overwritten: title=%q source=%s claude=%q agy=%q",
				agent.Title, snapshot.ModelSource(), snapshot.ClaudeAccountID, snapshot.AgyAccountID)
		}
	})
}
