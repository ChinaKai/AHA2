package knowledgevault

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestReaderSnapshotConcurrentInvalidation(t *testing.T) {
	ctx := t.Context()
	cfg := DefaultConfig(t.TempDir())
	if _, err := Bootstrap(cfg, InitOptions{}); err != nil {
		t.Fatal(err)
	}
	writer, err := OpenIndex(ctx, cfg.IndexPath)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	exec := func(q string) {
		t.Helper()
		if _, err := writer.db.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO entries(id,path,scope,project_id,type,title,status,body,revision)
 VALUES ('a','projects/a/doc.md','project','a','reference','first','verified','body',1),
 ('b','projects/b/doc.md','project','b','reference','other','verified','other',1)`)
	r, err := OpenReader(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	const n = 8
	var wg sync.WaitGroup
	results := make([][]IndexEntry, n)
	for i := range n {
		wg.Go(func() {
			entries, err := r.recentEntries(ctx)
			if err != nil || len(entries) != 2 {
				t.Errorf("cold read: %v (%d rows)", err, len(entries))
				return
			}
			results[i] = entries
		})
	}
	wg.Wait()
	if t.Failed() {
		return
	}
	for _, entries := range results {
		if &entries[0] != &results[0][0] || entries[0].Body != "" {
			t.Fatal("concurrent reads did not share one metadata-only scan")
		}
	}
	snapshot := r.index.reader.summaries.Load()
	if r.Libraries(ctx).Warning != "" {
		t.Fatal("library read failed")
	}
	health, _, err := r.HealthEntries(ctx)
	if err != nil {
		t.Fatal(err)
	}
	health[0].Title = "mutated"
	for _, id := range []string{"a", "b", "a"} {
		tree, err := r.Tree(ctx, "project:"+id, "")
		if err != nil || len(tree.Nodes) != 1 || tree.Nodes[0].ID != id || tree.Nodes[0].Title == "mutated" {
			t.Fatalf("tree %+v, %v", tree, err)
		}
		recent, err := r.Recent(ctx, id, 1, true)
		if err != nil || len(recent.Items) != 1 || recent.Items[0].ID != id {
			t.Fatalf("recent %+v, %v", recent, err)
		}
	}
	if _, err := r.Inbox(ctx, ""); err != nil || snapshot != r.index.reader.summaries.Load() {
		t.Fatalf("unchanged index rescanned: %v", err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := r.Recent(canceled, "", 120, false); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled read: %v", err)
	}
	exec(`UPDATE entries SET title='updated', revision=revision+1 WHERE id='a'`)
	exec(`DELETE FROM entries WHERE id='b'`)
	entries, err := r.recentEntries(ctx)
	if err != nil || len(entries) != 1 || entries[0].Title != "updated" {
		t.Fatalf("stale metadata: %+v %v", entries, err)
	}
	full, err := r.Entries(ctx, "project", "a")
	if err != nil || len(full) != 1 || full[0].Revision != 2 || full[0].Body != "body" {
		t.Fatalf("full entry lost: %+v %v", full, err)
	}
	exec(`ALTER TABLE entries RENAME TO temporarily_unavailable`)
	if r.Libraries(ctx).Warning != "index_read_failed" {
		t.Fatal("served stale data after read failure")
	}
	exec(`ALTER TABLE temporarily_unavailable RENAME TO entries`)
	if r.Libraries(ctx).Warning != "" {
		t.Fatal("read failed after index recovery")
	}
	snapshot = r.index.reader.summaries.Load()
	r.index.db.SetMaxIdleConns(0)
	if _, err := r.recentEntries(ctx); err != nil || snapshot == r.index.reader.summaries.Load() {
		t.Fatalf("new connection reused old version: %v", err)
	}
}

func TestReaderLiveSkillChanges(t *testing.T) {
	root := t.TempDir()
	r := &Reader{config: Config{VaultPath: root}, vaultReady: true, manifest: Manifest{Projects: map[string]string{"a": "one", "b": "two"}}}
	write := func(project string, version int) string {
		t.Helper()
		p := filepath.Join(root, "projects", project, "skills", "same", "SKILL.md")
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(fmt.Sprintf("---\nname: Demo\nversion: %d\n---\nversion %d", version, version)), 0644); err != nil {
			t.Fatal(err)
		}
		stamp := time.Unix(1700000000, 0)
		if err := os.Chtimes(p, stamp, stamp); err != nil {
			t.Fatal(err)
		}
		return p
	}
	read := func(id string, version, count int) {
		t.Helper()
		res, err := r.SkillsMatching(t.Context(), func(scope, p string) bool { return scope == "project" && p == id })
		if err != nil {
			t.Fatal(err)
		}
		if version == 0 && len(res.Skills) == 0 {
			return
		}
		if len(res.Skills) != 1 || res.Skills[0].ProjectID != id || res.Skills[0].Version != version || res.Skills[0].FileCount != count || res.Skills[0].Instructions != fmt.Sprint("version ", version) {
			t.Fatalf("live catalog %+v", res)
		}
	}
	read("a", 0, 0)
	path := write("one", 1)
	write("two", 2)
	read("a", 1, 1)
	read("b", 2, 1)
	write("one", 3)
	if err := os.WriteFile(filepath.Join(filepath.Dir(path), "asset.md"), []byte("asset"), 0644); err != nil {
		t.Fatal(err)
	}
	read("a", 3, 2)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	read("a", 0, 0)
	write("one", 4)
	ctx, cancel := context.WithCancel(t.Context())
	_, err := r.SkillsMatching(ctx, func(string, string) bool { cancel(); return true })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled scan: %v", err)
	}
	read("a", 4, 2)
}
