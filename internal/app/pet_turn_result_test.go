package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func TestPetTaskResultPagination(t *testing.T) {
	fixture := newPetDeskFixture(t)
	setViewTasks := func(allow bool) {
		t.Helper()
		if err := fixture.database.UpdateOwnerPetPermissions(fixture.ctx, "assistant_default", allow, false, false, false, false, false, false, false, fixture.now); err != nil {
			t.Fatal(err)
		}
	}
	setViewTasks(true)
	task := fixture.task("task-pages", domain.TaskWaitingUser, 0)
	other := fixture.task("task-other", domain.TaskWaitingUser, 0)
	results := []string{
		" \n" + strings.Repeat("甲👩‍💻\n", 2201) + "尾🙂\n ",
		strings.Repeat("乙🚀\n", 3500) + "末尾。",
	}
	ids := make([]string, len(results))
	for i, result := range results {
		fixture.turn(task, domain.TurnRunning, "")
		id := fmt.Sprintf("turn-desk-%d", fixture.sequence)
		turn, err := fixture.database.Turn(fixture.ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		turn.Status, turn.Result, turn.FinishedAt = domain.TurnSucceeded, result, fixture.now
		if err := fixture.database.UpdateTurn(fixture.ctx, turn, domain.TurnRunning); err != nil {
			t.Fatal(err)
		}
		if _, err := fixture.database.FinalizeTurnReply(fixture.ctx, domain.Message{
			ID: domain.NewID("message"), TaskID: task.ID, TurnID: turn.ID, Role: "assistant", Sender: "main", Content: result, CreatedAt: fixture.now,
		}, domain.ConversationItem{
			ID: domain.NewID("conversation"), TaskID: task.ID, TurnID: turn.ID, Category: "chat", Kind: "agent_message",
			AgentID: "main", Summary: result, CreatedAt: fixture.now,
		}); err != nil {
			t.Fatal(err)
		}
		ids[i] = id
	}
	call := func(t *testing.T, tool string, args map[string]any, out any) error {
		t.Helper()
		input, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := fixture.service.PetMCPTool(fixture.ctx, tool, input)
		if err != nil {
			return err
		}
		if err := json.Unmarshal([]byte(raw), out); err != nil {
			t.Fatal(err)
		}
		return nil
	}

	for _, tool := range []struct {
		name, limitName string
		cap             int
	}{
		{"aha_task_detail", "limit", 2000},
		{"aha_task_turns", "result_limit", 3000},
	} {
		t.Run(tool.name, func(t *testing.T) {
			type page struct {
				ID   string
				Text *string
				*PetTurnResultMeta
			}
			read := func(args map[string]any) (page, error) {
				t.Helper()
				if tool.name == "aha_task_detail" {
					var detail PetTaskDetail
					err := call(t, tool.name, args, &detail)
					return page{detail.TurnID, detail.LastResult, detail.PetTurnResultMeta}, err
				}
				args = maps.Clone(args)
				args["limit"] = 1 // Legacy Turn count, independent of result_limit.
				var turns []PetTurnBrief
				if err := call(t, tool.name, args, &turns); err != nil {
					return page{}, err
				}
				if len(turns) != 1 {
					t.Fatalf("turn count = %d, want 1", len(turns))
				}
				turn := turns[0]
				return page{turn.ID, turn.Result, turn.PetTurnResultMeta}, nil
			}
			preview, err := read(map[string]any{"task_id": task.ID})
			last := results[1]
			if err != nil || preview.ID != ids[1] || preview.Text == nil ||
				*preview.Text != truncateAssistantText(last, tool.cap) || preview.PetTurnResultMeta == nil ||
				!preview.Truncated || preview.TotalChars != utf8.RuneCountInString(last) || preview.Offset != 0 ||
				preview.NextOffset == nil || *preview.NextOffset != tool.cap-1 {
				t.Fatalf("incorrect legacy preview: metadata=%+v, err=%v", preview.PetTurnResultMeta, err)
			}
			if tail, err := read(map[string]any{"task_id": task.ID, "turn_id": preview.ID, "offset": *preview.NextOffset, tool.limitName: 1}); err != nil || tail.Text == nil || *tail.Text != string([]rune(last)[tool.cap-1]) {
				t.Fatalf("preview continuation failed: %+v, %v", tail, err)
			}

			for i, result := range results {
				runes := []rune(result)
				var assembled strings.Builder
				for offset := 0; offset < len(runes); {
					const limit = 1001
					end := min(offset+limit, len(runes))
					args := map[string]any{"task_id": task.ID, "turn_id": ids[i], "offset": offset, tool.limitName: limit}
					got, err := read(args)
					if err != nil || got.ID != ids[i] || got.Text == nil || !utf8.ValidString(*got.Text) ||
						*got.Text != string(runes[offset:end]) || got.PetTurnResultMeta == nil || got.Offset != offset ||
						got.TotalChars != len(runes) || got.Truncated != (end < len(runes)) {
						t.Fatalf("turn=%s offset=%d, metadata=%+v, err=%v", ids[i], offset, got.PetTurnResultMeta, err)
					}
					assembled.WriteString(*got.Text)
					if end == len(runes) {
						if got.NextOffset != nil {
							t.Fatalf("last page has next_offset=%d", *got.NextOffset)
						}
						break
					}
					if got.NextOffset == nil || *got.NextOffset != end {
						t.Fatalf("next_offset on turn=%s at offset=%d", ids[i], offset)
					}
					offset = *got.NextOffset
				}
				if assembled.String() != result {
					t.Fatalf("assembled result differs for %s", ids[i])
				}
			}
			total := utf8.RuneCountInString(last)
			got, err := read(map[string]any{"task_id": task.ID, "turn_id": ids[1], "offset": total - 1, tool.limitName: 1})
			if err != nil || got.Text == nil || *got.Text != "。" || got.PetTurnResultMeta == nil ||
				got.Truncated || got.Offset != total-1 || got.TotalChars != total || got.NextOffset != nil {
				t.Fatalf("page ending exactly at %d: %+v, %v", total, got, err)
			}
			for _, offset := range []int{total, total + 1} {
				got, err := read(map[string]any{"task_id": task.ID, "turn_id": ids[1], "offset": offset})
				if err != nil || got.Text == nil || *got.Text != "" || got.PetTurnResultMeta == nil ||
					got.Truncated || got.Offset != offset || got.TotalChars != total || got.NextOffset != nil {
					t.Fatalf("empty page at %d: %+v, %v", offset, got, err)
				}
			}
			for _, args := range []map[string]any{
				{"offset": 0},
				{tool.limitName: tool.cap},
			} {
				args["task_id"], args["turn_id"] = task.ID, ids[1]
				got, err := read(args)
				if err != nil || got.Text == nil || *got.Text != string([]rune(last)[:tool.cap]) || got.Offset != 0 {
					t.Fatalf("default offset/limit: metadata=%+v, %v", got.PetTurnResultMeta, err)
				}
			}
			for field, invalid := range map[string][]any{
				"offset":       {-1, "1", 1.5, nil, json.Number("9223372036854775808")},
				tool.limitName: {0, -1, tool.cap + 1, "1", 1.5, nil},
			} {
				for _, value := range invalid {
					_, err := read(map[string]any{"task_id": task.ID, field: value})
					if err == nil || !strings.Contains(err.Error(), field+" must be") {
						t.Fatalf("%s=%v: %v", field, value, err)
					}
				}
			}
			for _, missing := range []struct{ taskID, turnID, want string }{
				{"missing", ids[1], "Task 不存在"},
				{task.ID, "missing", "Turn 不存在"},
				{other.ID, ids[1], "Turn 不存在"},
			} {
				_, err := read(map[string]any{"task_id": missing.taskID, "turn_id": missing.turnID, "offset": 0})
				if err == nil || err.Error() != missing.want {
					t.Fatalf("task=%s turn=%s: %v, want %s", missing.taskID, missing.turnID, err, missing.want)
				}
			}
			setViewTasks(false)
			defer setViewTasks(true)
			_, err = read(map[string]any{"task_id": task.ID, "turn_id": ids[0], "offset": 0})
			var denied *CodedError
			if !errors.As(err, &denied) || denied.Code != ErrCodePetPermissionDenied {
				t.Fatalf("permission denied: %v", err)
			}
		})
	}

	var turns []PetTurnBrief
	if err := call(t, "aha_task_turns", map[string]any{"task_id": task.ID}, &turns); err != nil || len(turns) != 2 ||
		turns[0].ID != ids[0] || turns[1].ID != ids[1] {
		t.Fatalf("default Turn list: len=%d, err=%v", len(turns), err)
	}
	var conversation []PetConversationItem
	if err := call(t, "aha_task_conversation", map[string]any{"task_id": task.ID}, &conversation); err != nil || len(conversation) != 2 {
		t.Fatalf("conversation: len=%d, err=%v", len(conversation), err)
	}
	for i, row := range conversation {
		if row.TurnID != ids[i] || row.Summary != truncateAssistantText(results[i], 2000) || row.PetTurnResultMeta == nil ||
			!row.Truncated || row.Offset != 0 || row.TotalChars != utf8.RuneCountInString(results[i]) {
			t.Fatalf("conversation result for turn %s: metadata=%+v", row.TurnID, row.PetTurnResultMeta)
		}
	}
	for i, kind := range []string{"agent_result_routed", "collaboration_result_routed"} {
		if _, err := fixture.database.AddConversationItem(fixture.ctx, domain.ConversationItem{
			ID: domain.NewID("conversation"), TaskID: task.ID, TurnID: ids[i], Category: "update", Kind: kind,
			StreamAgentID: "main", Summary: "sub-001 [succeeded, attempt 1]\n" + strings.TrimSpace(results[i]),
			Payload: map[string]any{"result": results[i]}, CreatedAt: fixture.now,
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := call(t, "aha_task_conversation", map[string]any{"task_id": task.ID, "limit": 2}, &conversation); err != nil || len(conversation) != 2 {
		t.Fatalf("routed conversation results: len=%d, err=%v", len(conversation), err)
	}
	for i, row := range conversation {
		if row.TurnID != ids[i] || row.Summary != truncateAssistantText("sub-001 [succeeded, attempt 1]\n"+strings.TrimSpace(results[i]), 2000) ||
			row.PetTurnResultMeta == nil || !row.Truncated || row.Offset != 0 || row.TotalChars != utf8.RuneCountInString(results[i]) ||
			row.NextOffset == nil || *row.NextOffset != 0 {
			t.Fatalf("routed result for turn %s: metadata=%+v", row.TurnID, row.PetTurnResultMeta)
		}
	}
}
