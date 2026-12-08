package app

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestResolveTaskRefAcceptsCodesAndRejectsAmbiguity(t *testing.T) {
	fixture, project, ws, _ := petGitFixture(t)
	create := func(id string) string {
		t.Helper()
		task, err := fixture.service.CreateTask(fixture.ctx, CreateTaskInput{
			ID: id, ProjectID: project.ID, WorkspaceID: ws.ID, Title: "Resolve", Request: "Resolve a Task ref",
			ModelID: fixture.model.ID, StartMode: "manual",
		})
		if err != nil {
			t.Fatal(err)
		}
		return task.ID
	}
	id := create("")
	first, err := fixture.database.Task(fixture.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	code := first.Code
	unpadded := "task-" + strings.TrimLeft(strings.TrimPrefix(code, "task-"), "0")
	for _, ref := range []string{id, code, unpadded, " \t" + code + "\n"} {
		task, err := fixture.service.resolveTaskRef(fixture.ctx, ref)
		if err != nil || task.ID != id {
			t.Fatalf("%q resolved to %q: %v", ref, task.ID, err)
		}
	}
	for ref, want := range map[string]string{"": "task_id_required", "task-no-number": "invalid_task_id", "task_": "invalid_task_id", "task-987654": ErrCodeTaskNotFound} {
		_, err := fixture.service.resolveTaskRef(fixture.ctx, ref)
		if coded, ok := AsCodedError(err); !ok || coded.Code != want {
			t.Fatalf("%q error = %v, want %s", ref, err, want)
		}
	}
	legacyID := create(code)
	if _, err := fixture.service.resolveTaskRef(fixture.ctx, code); err == nil || !strings.Contains(err.Error(), "歧义") {
		t.Fatalf("ID/code collision was accepted: %v", err)
	}
	raw, err := sql.Open("sqlite", fixture.databasePath+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.ExecContext(fixture.ctx, "UPDATE tasks SET code=? WHERE id=?", code, legacyID); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.service.resolveTaskRef(fixture.ctx, unpadded); err == nil || !strings.Contains(err.Error(), "歧义") {
		t.Fatalf("duplicate code was accepted: %v", err)
	}
}

func TestPetTaskReadToolsAcceptBothTaskReferences(t *testing.T) {
	fixture := newPetTaskFixture(t)
	enablePetHardwareTestSettings(t, fixture, true)
	task := createPetMailTestTask(t, fixture, "Task 引用")
	for _, tool := range []struct{ name, action string }{
		{name: "aha_task_detail"}, {name: "aha_task_turns"}, {name: "aha_task_conversation"},
		{"aha_task_attachment", "list"}, {"aha_task_channel", "get"}, {"aha_task_hardware_config", "get"},
		{"aha_task_mcp", "list"}, {"aha_mail_catalog", "task"},
	} {
		t.Run(tool.name, func(t *testing.T) {
			call := func(ref string) string {
				t.Helper()
				args := fmt.Sprintf(`{"task_id":%q}`, ref)
				if tool.action != "" {
					args = fmt.Sprintf(`{"action":%q,"input":%s}`, tool.action, args)
				}
				raw, err := fixture.service.PetMCPTool(fixture.ctx, tool.name, json.RawMessage(args))
				if err != nil {
					t.Fatal(err)
				}
				return raw
			}
			if byID, byCode := call(task.ID), call(" "+task.Code+" "); byID != byCode {
				t.Fatalf("ID gives %s, code gives %s", byID, byCode)
			}
		})
	}
}
