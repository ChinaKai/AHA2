package app

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ChinaKai/AHA2/internal/agentapi"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/knowledgevault"
)

func TestPetKnowledgeWriteMovesAndArchivesOnlyInWritableMainTurn(t *testing.T) {
	f := newPetTaskFixture(t)
	task := f.createPetDraft(t, "sort knowledge")
	readOnly, err := f.database.RuntimeSnapshot(f.ctx, task.RuntimeConfigSnapshotID)
	if err != nil {
		t.Fatal(err)
	}
	readOnly.ID = domain.NewID("runtime")
	readOnly.PermissionsJSON = `{"filesystem":"read-only","approval":"never"}`
	if err := f.database.CreateRuntimeSnapshot(f.ctx, readOnly); err != nil {
		t.Fatal(err)
	}
	turnClaims := func(snapshot string) agentapi.Claims {
		t.Helper()
		message := domain.Message{ID: domain.NewID("message"), TaskID: task.ID, Role: "user", Sender: "owner", Content: "sort", CreatedAt: f.createdAt}
		round := domain.TaskRound{ID: domain.NewID("round"), TaskID: task.ID, InputMessageID: message.ID, Status: domain.RoundRunning, CreatedAt: f.createdAt}
		turn := domain.Turn{
			ID: domain.NewID("turn"), TaskID: task.ID, AgentID: "main", Status: domain.TurnRunning,
			RoundID: round.ID, RuntimeConfigSnapshotID: snapshot, InputMessageID: message.ID, QueuedAt: f.createdAt,
		}
		if _, _, err := f.database.CreateMessageRoundAndTurn(f.ctx, message, round, turn); err != nil {
			t.Fatal(err)
		}
		return agentapi.Claims{TaskID: task.ID, AgentID: turn.AgentID, TurnID: turn.ID}
	}
	review := turnClaims(readOnly.ID)

	config := knowledgevault.DefaultConfig(t.TempDir())
	manager, err := knowledgevault.NewManager(config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = manager.Close() })
	if _, err := manager.Initialize(f.ctx, false); err != nil {
		t.Fatal(err)
	}
	const projectID = "project-pet-triage"
	project, err := manager.ProvisionProjectSpace(f.ctx, projectID, "Pet triage")
	if err != nil {
		t.Fatal(err)
	}
	const raw = "---\nid: pet-inbox-note\nstatus: stale\n---\n\n# Keep the original\n"
	for relative, body := range map[string]string{
		"global/inbox/note.md":   raw,
		"global/topics/index.md": "---\nid: pet-topic-index\n---\n<!-- aha-vault:index:start -->\n<!-- aha-vault:index:end -->\n",
	} {
		filename := filepath.Join(config.VaultPath, relative)
		if err := os.MkdirAll(filepath.Dir(filename), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filename, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := manager.Rebuild(f.ctx); err != nil {
		t.Fatal(err)
	}
	f.service.SetKnowledgeVault(manager, true)
	f.service.SetKnowledgeVaultRuntimeWrite(true)
	assistant, err := f.database.EnsureOwnerAssistant(f.ctx, f.createdAt)
	if err != nil {
		t.Fatal(err)
	}
	permit := func(manage bool) {
		t.Helper()
		if err := f.database.UpdateOwnerPetPermissions(f.ctx, assistant.ID, true, false, false, false, false, manage, false, false, f.createdAt); err != nil {
			t.Fatal(err)
		}
	}
	calls := map[string]json.RawMessage{
		"move":         json.RawMessage(`{"action":"move","input":{"knowledge_id":"pet-inbox-note","parent_id":"pet-topic-index","reason":"file under topics"}}`),
		"archive":      json.RawMessage(`{"action":"archive","input":{"knowledge_id":"pet-inbox-note","reason":"retire the old note"}}`),
		"create_topic": json.RawMessage(`{"action":"create_topic","input":{"project_id":"` + projectID + `","slug":"pet-topic","title":"Pet topic"}}`),
	}
	const tool = "aha_knowledge_write"
	permit(true)
	for _, action := range []string{"move", "archive", "create_topic"} {
		if _, err := f.service.PetMCPToolForTurn(f.ctx, review, tool, calls[action]); !errors.Is(err, ErrAgentReadOnly) {
			t.Fatalf("%s in read-only Turn: %v", action, err)
		}
		if _, err := f.service.PetMCPToolForTask(f.ctx, task.ID, tool, calls[action]); !errors.Is(err, ErrAgentCallForbidden) {
			t.Fatalf("%s without a Turn capability: %v", action, err)
		}
	}
	finished, err := f.database.Turn(f.ctx, review.TurnID)
	if err != nil {
		t.Fatal(err)
	}
	round, err := f.database.Round(f.ctx, finished.RoundID)
	if err != nil {
		t.Fatal(err)
	}
	finished.Status = domain.TurnSucceeded
	round.Status = domain.RoundCompleted
	if err := f.database.UpdateTurn(f.ctx, finished, domain.TurnRunning); err != nil {
		t.Fatal(err)
	}
	if err := f.database.UpdateRound(f.ctx, round, domain.RoundRunning); err != nil {
		t.Fatal(err)
	}
	main := turnClaims(task.RuntimeConfigSnapshotID)
	permit(false)
	for _, action := range []string{"move", "archive", "create_topic"} {
		if _, err := f.service.PetMCPToolForTurn(f.ctx, main, tool, calls[action]); err == nil || !strings.Contains(err.Error(), "manage_knowledge") {
			t.Fatalf("%s without live permission: %v", action, err)
		}
	}
	permit(true)
	created, err := f.service.PetMCPToolForTurn(f.ctx, main, tool, calls["create_topic"])
	topicPath := "projects/" + project.Slug + "/pet-topic/index.md"
	if err != nil || !strings.Contains(created, `"path":"`+topicPath+`"`) || !strings.Contains(created, `"knowledge_id":"knowledge_`) {
		t.Fatalf("create_topic = %s, %v", created, err)
	}
	events, err := f.database.ListPetEventsByKind(f.ctx, petKnowledgeCreateTopic, 10)
	if err != nil || len(events) != 1 || !strings.Contains(events[0].Detail, projectID) {
		t.Fatalf("create_topic audit = %+v, %v", events, err)
	}
	result, err := f.service.PetMCPToolForTurn(f.ctx, main, tool, calls["move"])
	if err != nil || !strings.Contains(result, `"path":"global/topics/note.md"`) {
		t.Fatalf("move = %s, %v", result, err)
	}
	file := filepath.Join(config.VaultPath, "global/topics/note.md")
	moved, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	result, err = f.service.PetMCPToolForTurn(f.ctx, main, tool, calls["archive"])
	if err != nil || !strings.Contains(result, `"path":"archive/global/topics/note.md"`) {
		t.Fatalf("archive = %s, %v", result, err)
	}
	archived, err := os.ReadFile(filepath.Join(config.VaultPath, "archive/global/topics/note.md"))
	if err != nil || string(archived) != string(moved) {
		t.Fatalf("archived file changed: %q, %v", archived, err)
	}
	if pending, err := f.database.CountPendingPetApprovals(f.ctx); err != nil || pending != 0 {
		t.Fatalf("archive created a deletion approval: %d, %v", pending, err)
	}
	for _, op := range []string{petKnowledgeMove, petKnowledgeArchive} {
		events, err := f.database.ListPetEventsByKind(f.ctx, op, 10)
		if err != nil || len(events) != 1 || !strings.Contains(events[0].Detail, main.TurnID) ||
			!strings.Contains(events[0].Detail, "pet-inbox-note") || !strings.Contains(events[0].Detail, `"reason":`) {
			t.Fatalf("%s audit = %+v, %v", op, events, err)
		}
	}
}
