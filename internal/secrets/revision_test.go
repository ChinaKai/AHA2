package secrets

import (
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
)

func TestAccountRevisionAtomicReplacement(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "fixture"))
	if err != nil {
		t.Fatal(err)
	}
	const key = "codex-account/B/auth"
	set := func() {
		if s.PutMany(map[string]string{key: "marker"}) != nil {
			t.Fatal("fixture")
		}
	}
	set()
	first := s.Revision(key)
	if s.DeleteMany([]string{key}) != nil {
		t.Fatal("delete")
	}
	if s.ReplaceIfVersion(key, first, "late") == nil {
		t.Fatal("restored missing value")
	}
	set()
	if s.ReplaceIfVersion(key, first, "late") == nil {
		t.Fatal("accepted pre-deletion write")
	}
	rev := s.Revision(key)
	var winners atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if s.ReplaceIfVersion(key, rev, "new") == nil {
				winners.Add(1)
			}
		})
	}
	wg.Wait()
	if winners.Load() != 1 {
		t.Fatal("multiple or missing conditional writes")
	}
	const private = "claude-account/B/fixture"
	if s.PutClaudeCredential(private, "fixture") != nil {
		t.Fatal("private fixture")
	}
	old := s.Revision(private)
	if s.ReplaceIfVersion(private, old, "bad") == nil || s.ReplaceClaudeCredential(key, s.Revision(key), "bad") == nil {
		t.Fatal("crossed store boundary")
	}
	if s.ReplaceClaudeCredential(private, old, "new") != nil || s.ReplaceClaudeCredential(private, old, "old") == nil {
		t.Fatal("private revision not enforced")
	}
}
