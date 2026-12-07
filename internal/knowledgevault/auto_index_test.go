package knowledgevault

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestAutoIndexPicksUpExternalFileChanges(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	config := DefaultConfig(t.TempDir())
	if _, err := Bootstrap(config, InitOptions{VaultName: "Auto"}); err != nil {
		t.Fatal(err)
	}
	index, err := OpenIndex(ctx, config.IndexPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := index.Rebuild(ctx, config.VaultPath); err != nil {
		t.Fatal(err)
	}
	if err := index.Close(); err != nil {
		t.Fatal(err)
	}
	manager, err := NewManager(config)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.SetEnabled(ctx, true); err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	before, _ := autoIndexSnapshot(config.VaultPath)
	manager.StartAutoIndex(ctx, 10*time.Millisecond)

	file := filepath.Join(config.VaultPath, "global", "general", "external.md")
	document := "---\ntitle: 外部编辑\nscope: global\ntype: practice\nstatus: verified\n---\n# 外部编辑\n\n索引应自动收录。\n"
	if err := os.WriteFile(file, []byte(document), 0o644); err != nil {
		t.Fatal(err)
	}
	after, err := autoIndexSnapshot(config.VaultPath)
	if err != nil || maps.Equal(before, after) {
		t.Fatalf("snapshot did not change: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		found := false
		_ = manager.WithReader(func(reader *Reader) error {
			entries, err := reader.Entries(ctx, "global", "")
			if err != nil {
				return err
			}
			for _, entry := range entries {
				if entry.Path == "global/general/external.md" {
					found = true
				}
			}
			return nil
		})
		if found {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	health := manager.AutoIndexHealth()
	t.Fatalf("external file change was not indexed automatically: health=%+v", health)
}

func TestAutoIndexFingerprintDetectsNewEmptyDirectory(t *testing.T) {
	config := DefaultConfig(t.TempDir())
	if _, err := Bootstrap(config, InitOptions{VaultName: "Auto Empty"}); err != nil {
		t.Fatal(err)
	}
	before, err := autoIndexSnapshot(config.VaultPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(config.VaultPath, "projects", "new-folder", "empty-child"), 0o755); err != nil {
		t.Fatal(err)
	}
	after, err := autoIndexSnapshot(config.VaultPath)
	if err != nil {
		t.Fatal(err)
	}
	if maps.Equal(before, after) {
		t.Fatal("snapshot did not change for an empty directory")
	}
}

func TestAutoIndexCreatesPageForNewEmptyDirectory(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	config := DefaultConfig(t.TempDir())
	if _, err := Bootstrap(config, InitOptions{VaultName: "Auto Empty Page"}); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureProjectSpace(config, "project-auto", "Auto Project", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	index, err := OpenIndex(ctx, config.IndexPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := index.Rebuild(ctx, config.VaultPath); err != nil {
		t.Fatal(err)
	}
	if err := index.Close(); err != nil {
		t.Fatal(err)
	}
	manager, err := NewManager(config)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.SetEnabled(ctx, true); err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	manager.StartAutoIndex(ctx, 10*time.Millisecond)

	manifest, err := ReadManifest(config.VaultPath)
	if err != nil {
		t.Fatal(err)
	}
	slug := manifest.Projects["project-auto"]
	if slug == "" {
		t.Fatalf("project was not provisioned: %#v", manifest.Projects)
	}
	indexRelative := "projects/" + slug + "/new-empty/index.md"
	if err := os.MkdirAll(filepath.Join(config.VaultPath, "projects", slug, "new-empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, statErr := os.Stat(filepath.Join(config.VaultPath, filepath.FromSlash(indexRelative))); statErr == nil {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("empty directory did not receive an index page automatically: health=%+v", manager.AutoIndexHealth())
}

func TestIncrementalChangesDoNotTriggerAutoIndexRebuild(t *testing.T) {
	manager, config, ctx := newWriteTestManager(t)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	const source = "global/inbox/local.md"
	const filed = "global/general/local.md"
	const archived = "archive/" + filed
	const raw = "---\nid: local-document\nstatus: stale\n---\n# Local note\n"
	writeVaultTestFile(t, config.VaultPath, source, raw)
	rebuildWithoutWarnings(t, manager, ctx)
	manager.StartAutoIndex(ctx, 20*time.Millisecond)
	reader := manager.reader
	if _, err := manager.MoveDocument(ctx, "local-document", readMoveID(t, config, "global/general"), "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.TriageDocument(ctx, "local-document", filed, TriageVerify); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.TriageDocument(ctx, "local-document", filed, TriageArchive); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		manager.mu.RLock()
		consumed := len(manager.autoIndexedPaths) == 0
		sameReader := manager.reader == reader
		manager.mu.RUnlock()
		if consumed {
			health := manager.AutoIndexHealth()
			if !sameReader || health.Running || !health.LastAt.IsZero() {
				t.Fatalf("auto-index rebuilt known local writes: %+v", health)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("auto-index never observed the local documents")
		}
		time.Sleep(25 * time.Millisecond)
	}

	edited := writeTestFile(t, config, archived) + "\nExternal edit after archiving.\n"
	writeVaultTestFile(t, config.VaultPath, archived, edited)
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if entry := triageTestEntry(t, ctx, manager, "local-document"); entry.ContentHash == hashBytes([]byte(edited)) {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("auto-index missed an external edit to a previously changed path")
}

func TestRecoverIndexQuarantinesCorruptIndex(t *testing.T) {
	ctx := context.Background()
	config := DefaultConfig(t.TempDir())
	if _, err := Bootstrap(config, InitOptions{VaultName: "Recover"}); err != nil {
		t.Fatal(err)
	}
	manager, err := NewManager(config)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if err := manager.SetEnabled(ctx, true); err != nil {
		t.Fatal(err)
	}
	// Replace the index with garbage after it was opened and closed.
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config.IndexPath, []byte("not a sqlite database"), 0o644); err != nil {
		t.Fatal(err)
	}
	report, err := manager.RecoverIndex(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if report.Entries == 0 {
		t.Fatalf("recovered index has no entries: %#v", report)
	}
	matches, globErr := filepath.Glob(config.IndexPath + ".corrupt-*")
	if globErr != nil || len(matches) != 1 {
		t.Fatalf("corrupt index was not quarantined: %v %v", matches, globErr)
	}
	health := manager.AutoIndexHealth()
	if health.LastError != "" {
		t.Fatalf("unexpected auto index error: %s", health.LastError)
	}
}
