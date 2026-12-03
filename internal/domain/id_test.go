package domain

import (
	"regexp"
	"strings"
	"testing"
)

func TestNewTaskID(t *testing.T) {
	suffix := regexp.MustCompile(`^[0-9a-f]{6}$`)
	for _, code := range []string{"task-009", "task-909", "task-1000"} {
		id := NewTaskID(code)
		prefix := "task_" + strings.TrimPrefix(code, "task-") + "_"
		random, ok := strings.CutPrefix(id, prefix)
		if !ok || !suffix.MatchString(random) {
			t.Errorf("NewTaskID(%q) = %q, want prefix %q and six lowercase hex digits", code, id, prefix)
		}
	}
}

func TestNewTaskIDFallsBackForInvalidCode(t *testing.T) {
	legacy := regexp.MustCompile(`^task_[0-9a-f]{20}$`)
	for _, code := range []string{"", "009", "task-09", "task-009/../main", "task-009\\branch"} {
		if id := NewTaskID(code); !legacy.MatchString(id) {
			t.Errorf("NewTaskID(%q) = %q, want a path-safe fallback ID", code, id)
		}
	}
}
