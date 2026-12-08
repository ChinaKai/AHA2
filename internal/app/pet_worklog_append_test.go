package app

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestPetWriteWorklogAppendsUsingHostDate(t *testing.T) {
	fixture := newPetTaskFixture(t)
	now := time.Date(2026, 10, 31, 18, 30, 0, 0, time.UTC)
	fixture.service.now = func() time.Time { return now }
	path := filepath.Join(fixture.service.petWorkspaceRoot(fixture.ctx), "worklog", now.Local().Format("2006-01-02")+".md")
	call := func(content string, appendEntry bool) error {
		args := fmt.Sprintf(`{"content":%q,"append":%t}`, content, appendEntry)
		_, err := fixture.service.PetMCPTool(fixture.ctx, "pet_write_worklog", json.RawMessage(args))
		return err
	}
	check := func(want string) {
		t.Helper()
		data, err := os.ReadFile(path)
		if string(data) != want || err != nil {
			t.Fatalf("worklog = %q, %v, want %q", data, err, want)
		}
	}
	for _, content := range []string{"first", "second\n", "third"} {
		if err := call(content, true); err != nil {
			t.Fatal(err)
		}
	}
	check("first\nsecond\nthird")
	var writes sync.WaitGroup
	for i := range 8 {
		writes.Go(func() {
			if err := call(fmt.Sprintf("entry %d", i), true); err != nil {
				t.Error(err)
			}
		})
	}
	writes.Wait()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(data), "\n")
	if len(lines) != 11 || strings.Join(lines[:3], "\n") != "first\nsecond\nthird" {
		t.Fatalf("concurrent append lost content: %q", data)
	}
	for i := range 8 {
		if !strings.Contains(string(data), fmt.Sprintf("\nentry %d", i)) {
			t.Errorf("entry %d missing: %q", i, data)
		}
	}
	if err := call("replacement", false); err != nil {
		t.Fatal(err)
	}
	check("replacement")
}
