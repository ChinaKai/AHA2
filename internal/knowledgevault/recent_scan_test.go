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

func TestRecentDirectoryFeed1712(t *testing.T) {
	ctx := t.Context()
	cfg := DefaultConfig(t.TempDir())
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	// Local repository only, independent of user hooks and signing policy.
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	git := func(args ...string) { t.Helper(); testGitCommand(t, cfg.VaultPath, args...) }
	file := func(i int) string { return fmt.Sprintf("projects/a/topic%02d/doc%04d.md", i%64, i) }
	full := func(i int) string { return filepath.Join(cfg.VaultPath, filepath.FromSlash(file(i))) }
	entries := make([]IndexEntry, 1712)
	for i := range entries {
		entries[i] = IndexEntry{ID: fmt.Sprintf("%04d", i), Scope: "project", ProjectID: "a", Path: file(i), Updated: "2001-01-01T00:00:00Z"}
		writeVaultTestFile(t, cfg.VaultPath, file(i), "seed\n")
	}
	git("init", "-b", "main")
	git("add", "-A")
	git("commit", "-m", "seed")
	r := Reader{indexReady: true, config: cfg, recentHistory: &recentHistoryCache{}}
	selected, err := recentSelection(ctx, entries, "a")
	check(err)
	read := func(limit int, all bool) []RecentDocument {
		t.Helper()
		response, err := r.recentSelected(ctx, selected, limit, all)
		check(err)
		return response.Items
	}
	if items := read(120, false); len(items) != 0 {
		t.Fatalf("clean feed returned %d", len(items))
	}
	root, err := os.OpenRoot(cfg.VaultPath)
	check(err)
	defer root.Close()
	view := r.recentGit(ctx, len(entries))
	hints, dirs := view.deferredPaths(ctx, root, selected, false)
	if dirs != 64 || len(hints) != 1712 {
		t.Fatalf("dirs=%d deferred=%d", dirs, len(hints))
	}
	if hints, dirs = view.deferredPaths(ctx, root, selected, true); len(hints) != 0 || dirs != 0 {
		t.Fatal("timestamp-only rows need live mtimes")
	}
	for i := range 160 {
		writeVaultTestFile(t, cfg.VaultPath, file(i), "second\n")
	}
	git("commit", "-am", "revision")
	items := read(200, false)
	if len(items) != 120 {
		t.Fatalf("limit yielded %d", len(items))
	}
	for i, item := range items {
		info, err := os.Stat(full(i))
		check(err)
		if item.Path != file(i) || item.ChangeKind != RecentChangeCommitted || item.LastCommitAt == "" || item.ChangedAt != item.LastCommitAt || item.ModifiedAt != info.ModTime().UTC().Format(time.RFC3339Nano) {
			t.Fatalf("rank %d: %+v", i, item)
		}
	}
	future := time.Now().Add(time.Hour)
	check(os.Chtimes(full(1700), future, future))
	if item := read(1, true); len(item) != 1 || item[0].Path != file(1700) || item[0].ContentChanged {
		t.Fatalf("mtime-only %+v", item)
	}
	writeVaultTestFile(t, cfg.VaultPath, file(1701), "external edit\n")
	check(os.Chtimes(full(1701), future, future))
	if item := read(1, false); len(item) != 1 || item[0].Path != file(1701) || item[0].ChangeKind != RecentChangeUncommitted {
		t.Fatalf("edit %+v", item)
	}
	// Even a deletion omitted by porcelain needs the indexed fallback.
	git("update-index", "--skip-worktree", file(1702))
	check(os.Remove(full(1702)))
	entries[1702].Updated = future.Add(time.Hour).UTC().Format(time.RFC3339)
	if item := read(1, false); len(item) != 1 || item[0].Path != file(1702) || item[0].ChangeKind != RecentChangeUncommitted || item[0].ModifiedAt != entries[1702].Updated {
		t.Fatalf("deleted %+v", item)
	}
	writeVaultTestFile(t, cfg.VaultPath, file(1702), "seed\n")
	writeVaultTestFile(t, cfg.VaultPath, file(1712), "new file\n")
	check(os.Chtimes(full(1712), future.Add(2*time.Hour), future.Add(2*time.Hour)))
	// An external addition enters the feed once projected.
	selected = append(selected, &IndexEntry{Path: file(1712), ID: "new", Scope: "project", ProjectID: "a"})
	if item := read(1, false); len(item) != 1 || item[0].ID != "new" || item[0].ChangeKind != RecentChangeUncommitted {
		t.Fatalf("new %+v", item)
	}
}

func TestRecentDirectoryFallback(t *testing.T) {
	cfg := DefaultConfig(t.TempDir())
	writeVaultTestFile(t, cfg.VaultPath, "ok/one.md", "ok")
	writeVaultTestFile(t, cfg.VaultPath, "ok/two.md", "ok")
	writeVaultTestFile(t, cfg.VaultPath, "ok/three.md", "ok")
	writeVaultTestFile(t, cfg.VaultPath, "blocked", "file instead of directory")
	root, err := os.OpenRoot(cfg.VaultPath)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	view := recentGitView{statusOK: true, history: recentHistory{blobs: map[string]recentHeadBlob{}, commits: map[string]recentCommitTouch{}}}
	var entries []*IndexEntry
	for _, p := range []string{"ok/one.md", "ok/two.md", "ok/three.md", "ok/missing.md", "blocked/one.md", "blocked/two.md", "blocked/three.md"} {
		view.history.blobs[p] = recentHeadBlob{regular: p != "ok/three.md"}
		view.history.commits[p] = recentCommitTouch{}
		entries = append(entries, &IndexEntry{Path: p})
	}
	hints, dirs := view.deferredPaths(t.Context(), root, entries, false)
	if dirs != 2 || len(hints) != 2 || !hints["ok/one.md"] || !hints["ok/two.md"] {
		t.Fatalf("unsafe hints %+v, dirs=%d", hints, dirs)
	}
	view.statusOK = false
	if hints, dirs = view.deferredPaths(t.Context(), root, entries, false); len(hints) != 0 || dirs != 0 {
		t.Fatal("failed status must fall back to stat")
	}
}

func TestRecentDirectoryBoundary(t *testing.T) {
	ctx := t.Context()
	cfg := DefaultConfig(t.TempDir())
	writeVaultTestFile(t, cfg.VaultPath, "manual/doc.md", "body")
	writeVaultTestFile(t, cfg.VaultPath, "manual/index.md", "# Inside")
	writeVaultTestFile(t, cfg.VaultPath, "manual/dir.md/child", "body")
	entries := []IndexEntry{{Path: "manual/doc.md", Scope: "root"}, {Path: "manual/dir.md"}, {Path: "../outside.md"}, {Path: ".git/config"}, {Path: "other/doc.md", ProjectID: "other"}}
	selected, err := recentSelection(ctx, entries, "")
	if err != nil || len(selected) != 3 {
		t.Fatalf("selection %d, %v", len(selected), err)
	}
	r := Reader{indexReady: true, config: cfg}
	got, err := r.recentSelected(ctx, selected[:2], 120, true)
	if err != nil || len(got.Items) != 1 || got.Items[0].Library != "Inside" || got.Items[0].ChangeKind != RecentChangeUnknown {
		t.Fatalf("non-Git %+v %v", got, err)
	}
	out := t.TempDir()
	writeVaultTestFile(t, out, "index.md", "# Outside")
	if err := os.Remove(filepath.Join(cfg.VaultPath, "manual", "index.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(out, filepath.Join(cfg.VaultPath, "escape")); err != nil {
		t.Skipf("links unavailable: %v", err)
	}
	if err := os.Symlink(filepath.Join(out, "index.md"), filepath.Join(cfg.VaultPath, "manual", "index.md")); err != nil {
		t.Fatal(err)
	}
	got, err = r.recentSelected(ctx, []*IndexEntry{selected[0], {Path: "escape/index.md"}}, 120, true)
	if err != nil || len(got.Items) != 1 || got.Items[0].Library == "Outside" {
		t.Fatalf("escaped root %+v %v", got, err)
	}
}

func TestRecentSwitchDuringScan(t *testing.T) {
	ctx := t.Context()
	m, cfg := newTestManager(t)
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	writeVaultTestFile(t, cfg.VaultPath, "a/doc.md", "doc")
	index, err := OpenIndex(ctx, cfg.IndexPath)
	check(err)
	defer index.Close()
	_, err = index.db.Exec(`INSERT INTO entries(id,path,scope,project_id,type,title,status,body,revision) VALUES ('a','a/doc.md','project','a','reference','first','verified','body',1),('b','b/doc.md','project','b','reference','other','verified','b',1)`)
	check(err)
	check(m.SetEnabled(ctx, true))
	q := recentQuery{"a", 1, true}
	got, err := m.runRecent(ctx, q, func() {
		_, err := index.db.Exec("UPDATE entries SET title='updated',revision=2 WHERE id='a'")
		check(err)
	})
	check(err)
	if len(got.Items) != 1 || got.Items[0].Title != "updated" {
		t.Fatalf("old index %+v", got)
	}
	_, err = m.runRecent(ctx, q, func() { check(m.SetEnabled(ctx, false)) })
	if !errors.Is(err, ErrDisabled) {
		t.Fatalf("disabled %v", err)
	}
	check(m.SetEnabled(ctx, true))
	got, err = m.runRecent(ctx, q, func() {
		check(m.SetEnabled(ctx, false))
		_, err := index.db.Exec("UPDATE entries SET project_id='b' WHERE id='a'")
		check(err)
		check(m.SetEnabled(ctx, true))
	})
	check(err)
	if len(got.Items) != 0 {
		t.Fatalf("previous project leaked %+v", got)
	}
	var wg sync.WaitGroup
	for i := range 24 {
		wg.Go(func() {
			project, want := "b", 2
			if i%2 == 0 {
				project, want = "a", 0
			}
			response, err := m.Recent(ctx, project, 120, true)
			if err != nil || len(response.Items) != want {
				t.Errorf("%s: %+v %v", project, response, err)
				return
			}
			for i := range response.Items {
				if response.Items[i].ProjectID != project {
					t.Errorf("wrong project %+v", response.Items[i])
				}
				response.Items[i].ProjectID = "mutated"
			}
		})
	}
	wg.Wait()
}

func TestRecentCanceledWaiter(t *testing.T) {
	m, _ := newTestManager(t)
	q := recentQuery{"a", 1, false}
	m.preparing = map[recentQuery]*recentBatch{q: {done: make(chan struct{})}}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go cancel()
	if _, err := m.Recent(ctx, "a", 1, false); !errors.Is(err, context.Canceled) {
		t.Fatalf("waiter: %v", err)
	}
}

func TestAutoIndexIdlePollDuringCommit(t *testing.T) {
	m, _ := newTestManager(t)
	release := m.Git().lockWriterBlocks()
	defer release()
	done := make(chan bool, 1)
	go func() {
		before := map[string]autoIndexStamp{"a.md": {size: 1}}
		ok, changed := m.compareAutoIndex(0, before, before)
		done <- ok && !changed
	}()
	select {
	case ok := <-done:
		if !ok {
			t.Fatal("unchanged scan queued a rebuild")
		}
	case <-time.After(time.Second):
		t.Fatal("idle poll waited for auto-commit")
	}
	if ok, _ := m.compareAutoIndex(1, nil, nil); ok {
		t.Fatal("accepted scan crossing a local write")
	}
}
