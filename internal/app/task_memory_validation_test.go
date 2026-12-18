package app

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// Every rejection a caller can fix by changing its own arguments must carry
// the memory_update_invalid code, so MCP and HTTP surfaces can show the text
// without guessing from wording.
func TestApplyMemoryUpdateValidationErrorsAreCoded(t *testing.T) {
	full := func() *domain.TaskMemory {
		memory := &domain.TaskMemory{TaskID: "task-x"}
		for i := 0; i < domain.TaskMemoryMaxConstraints; i++ {
			memory.Constraints = append(memory.Constraints, domain.TaskMemoryNote{Text: fmt.Sprintf("old-%d", i)})
		}
		return memory
	}
	many := make([]string, domain.TaskMemoryMaxConstraints+1)
	for i := range many {
		many[i] = fmt.Sprintf("new-%d", i)
	}
	long := strings.Repeat("长", domain.TaskMemoryItemMaxRunes+1)
	longStatus := strings.Repeat("s", domain.TaskMemoryStatusMaxRunes+1)
	empty := ""
	goal := "next goal"

	cases := []struct {
		name   string
		memory *domain.TaskMemory
		update MemoryUpdate
		want   string
	}{
		{"card already full", full(), MemoryUpdate{AddConstraints: []string{"one more"}}, "constraints hold at most 12 entries; remove one"},
		{"too many in one call", &domain.TaskMemory{}, MemoryUpdate{AddConstraints: many}, "add_constraints holds at most 12 entries"},
		{"entry too long", &domain.TaskMemory{}, MemoryUpdate{AddConstraints: []string{long}}, "add_constraints entries hold at most 240 characters each"},
		{"status too long", &domain.TaskMemory{}, MemoryUpdate{Status: &longStatus}, "status holds at most"},
		{"goal without reason", &domain.TaskMemory{}, MemoryUpdate{CurrentGoal: &goal}, "goal_reason is required"},
		{"empty goal", &domain.TaskMemory{}, MemoryUpdate{CurrentGoal: &empty, GoalReason: "x"}, "current goal is invalid"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := applyMemoryUpdate(tc.memory, domain.Turn{ID: "turn-x"}, time.Now(), tc.update)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err=%v, want text %q", err, tc.want)
			}
			coded, ok := AsCodedError(err)
			if !ok || coded.Code != ErrCodeMemoryUpdateInvalid || !strings.Contains(coded.Message, tc.want) {
				t.Fatalf("not a coded validation error: %#v", err)
			}
		})
	}
}

func TestApplyMemoryUpdateReplacesConstraintsOnAFullCard(t *testing.T) {
	memory := &domain.TaskMemory{TaskID: "task-x"}
	for i := 0; i < domain.TaskMemoryMaxConstraints; i++ {
		memory.Constraints = append(memory.Constraints, domain.TaskMemoryNote{Text: fmt.Sprintf("old-%d", i)})
	}
	update := MemoryUpdate{RemoveConstraints: []string{"old-0"}, AddConstraints: []string{"fresh"}}
	if _, err := applyMemoryUpdate(memory, domain.Turn{ID: "turn-x"}, time.Now(), update); err != nil {
		t.Fatalf("replace on a full card: %v", err)
	}
	if len(memory.Constraints) != domain.TaskMemoryMaxConstraints || memory.Constraints[len(memory.Constraints)-1].Text != "fresh" {
		t.Fatalf("constraints=%#v", memory.Constraints)
	}
	for _, note := range memory.Constraints {
		if note.Text == "old-0" {
			t.Fatalf("removed constraint still present: %#v", memory.Constraints)
		}
	}
}
