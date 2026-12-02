package app

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ChinaKai/AHA2/internal/backend"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/workspace"
)

func TestAgyMessagesPersistAfterWorkspaceVerification(t *testing.T) {
	for _, tc := range []struct {
		name       string
		mutate     bool
		taskStatus domain.TaskStatus
		turnStatus domain.TurnStatus
		finalRoute string
	}{
		{"verified", false, domain.TaskWaitingUser, domain.TurnSucceeded, "turn_result"},
		{"changed", true, domain.TaskFailed, domain.TurnFailed, "agent_progress"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, database, service, task, _ := newStreamCompatFixture(t)
			t.Cleanup(func() { _ = service.Shutdown(context.Background()) })
			repo := t.TempDir()
			for _, args := range [][]string{
				{"init", "-q"},
				{"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--allow-empty", "-qm", "initial"},
			} {
				command := exec.CommandContext(ctx, "git", args...)
				command.Dir = repo
				if err := command.Run(); err != nil {
					t.Fatal(err)
				}
			}
			service.executor = agyConversationExecutor{repo: repo, mutate: tc.mutate}
			if _, err := service.SubmitMessage(ctx, task.ID, "run"); err != nil {
				t.Fatal(err)
			}
			waitForTask(t, database, task.ID, tc.taskStatus)
			turns, err := database.ListTurns(ctx, task.ID)
			if err != nil || len(turns) != 1 || turns[0].Status != tc.turnStatus {
				t.Fatalf("turns = %+v, err = %v, want one %s Turn", turns, err, tc.turnStatus)
			}
			turn := turns[0]
			const reply = "最终答复。\n\n第二段。"
			if tc.mutate {
				if !strings.Contains(turn.Error, "read-only workspace changed") {
					t.Fatalf("Turn error = %q, want a workspace fingerprint failure", turn.Error)
				}
			} else if turn.Result != reply {
				t.Fatalf("Turn result = %q, want %q", turn.Result, reply)
			}
			page, err := database.ConversationPageForAgent(ctx, task.ID, "main", 0, 0, 100, nil)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, item := range page.Items {
				if item.TurnID == turn.ID && (item.Kind == "agent_message_update" || item.Kind == "agent_message") {
					got = append(got, item.RouteKind, item.Summary)
				}
			}
			want := []string{"agent_progress", "已检查。", "agent_progress", "已检查。", tc.finalRoute, reply}
			if !slices.Equal(got, want) {
				t.Fatalf("stored messages = %q, want %q", got, want)
			}
		})
	}
}

// Run the production adapter and Git checks while controlling only ACP output.
type agyConversationExecutor struct {
	repo   string
	mutate bool
}

func (executor agyConversationExecutor) Execute(ctx context.Context, _ ExecutionRequest, emit func(ExecutionEvent)) (ExecutionResult, error) {
	result, err := (backend.Agy{Binary: "agy-fixture"}).Execute(ctx, backend.Request{
		Runner:  agyConversationRunner{mutate: executor.mutate},
		WorkDir: executor.repo, Filesystem: "read-only", Approval: "never",
	}, func(event backend.Event) {
		emit(ExecutionEvent{Type: event.Type, Data: event.Data})
	})
	return ExecutionResult{Reply: result.Reply, ProviderSessionID: result.ProviderSessionID, ExitCode: result.ExitCode}, err
}

type agyConversationRunner struct {
	workspace.LocalRunner
	mutate bool
}

func (runner agyConversationRunner) Run(ctx context.Context, command workspace.Command, output workspace.LineHandler) (workspace.Result, error) {
	if command.Executable != "agy-fixture" {
		return runner.LocalRunner.Run(ctx, command, output)
	}
	send := func(message map[string]any) {
		message["jsonrpc"] = "2.0"
		data, _ := json.Marshal(message)
		output(string(data))
	}
	update := func(kind string, data map[string]any) {
		data["sessionUpdate"] = kind
		send(map[string]any{"method": "session/update", "params": map[string]any{"sessionId": "fixture", "update": data}})
	}
	chunk := func(text string) {
		update("agent_message_chunk", map[string]any{"content": map[string]string{"type": "text", "text": text}})
	}
	for line := range command.Input {
		var request struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if err := json.Unmarshal([]byte(line), &request); err != nil {
			return workspace.Result{}, err
		}
		var result any = map[string]any{}
		switch request.Method {
		case "initialize":
			result = map[string]int{"protocolVersion": 1}
		case "session/new":
			result = map[string]any{"sessionId": "fixture", "modes": map[string]any{"availableModes": []map[string]string{{"id": "plan"}}}}
		case "session/prompt":
			chunk("已检查")
			chunk("。")
			update("tool_call", map[string]any{"toolCallId": "first", "name": "read_file"})
			chunk("已检查。")
			update("tool_call", map[string]any{"toolCallId": "second", "name": "read_file"})
			chunk("最终答复。\n\n")
			chunk("第二段。")
			if runner.mutate {
				if err := os.WriteFile(filepath.Join(command.Dir, "unexpected-change.txt"), []byte("fixture change"), 0600); err != nil {
					return workspace.Result{}, err
				}
			}
			result = map[string]string{"stopReason": "end_turn"}
		}
		send(map[string]any{"id": request.ID, "result": result})
	}
	return workspace.Result{}, nil
}
