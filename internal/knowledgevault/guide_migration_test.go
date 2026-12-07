package knowledgevault

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func historicalGuideFixture(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "legacy-guides", name+".md"))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestRecognizeGeneratedLegacyGuides(t *testing.T) {
	for _, name := range []string{"2026-11-14-initial", "2026-11-14-repaired", "2026-11-15-legacy-path", "2026-11-16-root"} {
		t.Run(name, func(t *testing.T) {
			content := historicalGuideFixture(t, name)
			document := ParseDocument(content)
			rendered, err := renderDocument(document.Frontmatter, strings.TrimSpace(document.Body))
			if err != nil || content != rendered {
				t.Fatalf("fixture must match the historic renderer: %v", err)
			}
			dates := strings.NewReplacer(document.Frontmatter.Created, "2024-01-02T03:04:05Z", "\n", "\r\n")
			if !isGeneratedLegacyGuide(dates.Replace(content)) {
				t.Fatal("generated guide with changed timestamps and CRLF was not recognized")
			}
			if isGeneratedLegacyGuide(content + "\n用户的补充笔记。\n") {
				t.Fatal("customized guide was recognized as generated")
			}
		})
	}
}

func TestManagerClearsLegacyGuideRowsAndPreservesFiles(t *testing.T) {
	ctx := context.Background()
	generated := historicalGuideFixture(t, "2026-11-16-root")
	custom := generated + "\n用户的笔记。\n"
	for _, tc := range []struct {
		name, root, nested string
	}{
		{name: "generated at root", root: generated, nested: custom},
		{name: "generated in general", root: custom, nested: generated},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config := DefaultConfig(t.TempDir())
			if _, err := Bootstrap(config, InitOptions{VaultName: "Guide"}); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(config.VaultPath, GuideRelativePath)); !os.IsNotExist(err) {
				t.Fatalf("fresh vault contains a guide file: %v", err)
			}
			manifest, err := ReadManifest(config.VaultPath)
			if err != nil {
				t.Fatal(err)
			}
			if containsString(manifest.ReservedFiles, GuideRelativePath) {
				t.Fatalf("new manifest reserves the old guide file: %v", manifest.ReservedFiles)
			}
			manifest.ReservedFiles = append(manifest.ReservedFiles, GuideRelativePath)
			if err := writeManifest(config.VaultPath, manifest); err != nil {
				t.Fatal(err)
			}

			manager, err := NewManager(config)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = manager.Close() })
			baseline, err := manager.Rebuild(ctx)
			if err != nil {
				t.Fatal(err)
			}

			guides := map[string]string{GuideRelativePath: tc.root, LegacyGuideRelativePath: tc.nested}
			for relative, raw := range guides {
				writeVaultTestFile(t, config.VaultPath, relative, raw)
			}
			fingerprint, err := BootstrapFingerprint(config.VaultPath)
			if err != nil {
				t.Fatal(err)
			}

			for _, phase := range []string{"startup", "rebuild"} {
				t.Logf("checking legacy guides after %s", phase)
				index, err := OpenIndex(ctx, config.IndexPath)
				if err != nil {
					t.Fatal(err)
				}
				for relative := range guides {
					_, err := index.db.ExecContext(ctx, `INSERT INTO entries(id,path,scope,slug,type,title,body,status)
						VALUES(?,?,'global','knowledge-base-guide','navigation',?,'old content','verified')`,
						relative, relative, GuideTitle)
					if err != nil {
						_ = index.Close()
						t.Fatal(err)
					}
				}
				if err := index.Close(); err != nil {
					t.Fatal(err)
				}

				if phase == "startup" {
					if err := manager.SetEnabled(ctx, true); err != nil {
						t.Fatal(err)
					}
				} else {
					report, err := manager.Rebuild(ctx)
					if err != nil || !slices.Equal(report.Warnings, baseline.Warnings) {
						t.Fatalf("rebuild: warnings=%v, err=%v", report.Warnings, err)
					}
				}
				if !manager.CanReplaceBootstrap(fingerprint) {
					t.Fatal("startup or rebuild changed the recorded vault scaffold")
				}
				for relative, want := range guides {
					assertGuideFile(t, config.VaultPath, relative, want)
				}
				assertLegacyGuideViews(t, ctx, manager)
			}
		})
	}
}

func assertGuideFile(t *testing.T, vaultPath, relative, want string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(vaultPath, filepath.FromSlash(relative)))
	if err != nil {
		t.Fatalf("read %s: %v", relative, err)
	}
	if string(raw) != want {
		t.Fatalf("%s changed", relative)
	}
}

func assertLegacyGuideViews(t *testing.T, ctx context.Context, manager *Manager) {
	t.Helper()
	if err := manager.WithReader(func(reader *Reader) error {
		var rows int
		err := reader.index.db.QueryRowContext(ctx, `SELECT count(*) FROM entries WHERE `+legacyGuideIndexFilter).Scan(&rows)
		if err != nil || rows != 0 {
			t.Fatalf("old index rows: count=%d, err=%v", rows, err)
		}
		if !containsString(reader.Manifest().ReservedFiles, GuideRelativePath) {
			t.Fatal("old manifest reservation was lost")
		}
		entries, err := reader.Entries(ctx, "global", "")
		if err != nil || slices.ContainsFunc(entries, func(entry IndexEntry) bool { return isLegacyGuidePath(entry.Path) }) {
			t.Fatalf("global entries expose a legacy guide: %v, %v", entries, err)
		}
		tree, err := reader.Tree(ctx, "global", "")
		if err != nil {
			return err
		}
		var checkTree func([]TreeNode)
		checkTree = func(nodes []TreeNode) {
			for _, node := range nodes {
				if isLegacyGuidePath(node.Path) {
					t.Fatalf("knowledge tree exposes a legacy guide: %s", node.Path)
				}
				checkTree(node.Children)
			}
		}
		checkTree(tree.Nodes)

		for _, directory := range []string{"", "global/general"} {
			files, err := reader.Files(directory)
			if err != nil {
				return err
			}
			if slices.ContainsFunc(files.Entries, func(file VaultFileEntry) bool { return isLegacyGuidePath(file.Path) }) {
				t.Fatalf("file browser exposes a legacy guide: %v", files.Entries)
			}
		}
		raw, err := os.ReadFile(filepath.Join(reader.Config().VaultPath, "global", "general", "index.md"))
		if err != nil || strings.Contains(string(raw), GuideID) {
			t.Fatalf("generated directory links to a legacy guide: %s, %v", raw, err)
		}
		search, err := reader.Search(ctx, DocumentSearchOptions{Query: GuideTitle})
		if err != nil || len(search.Results) != 1 || search.Results[0].ID != GuideID || !search.Results[0].BuiltIn {
			t.Fatalf("guide search results = %#v, %v", search, err)
		}
		search, err = reader.Search(ctx, DocumentSearchOptions{Query: "用户的笔记"})
		if err != nil || len(search.Results) != 0 {
			t.Fatalf("legacy guide text was searchable: %#v, %v", search, err)
		}

		for _, relative := range []string{GuideRelativePath, LegacyGuideRelativePath} {
			doc, err := reader.Document(ctx, "", relative)
			if err != nil || !doc.BuiltIn || doc.ID != GuideID || doc.Body != ReadGuide().Content || doc.AbsolutePath != "" {
				t.Fatalf("read legacy guide path %s: built-in=%t, id=%s, err=%v", relative, doc.BuiltIn, doc.ID, err)
			}
			if _, err := reader.File(relative); !errors.Is(err, ErrDocumentNotFound) {
				t.Fatalf("preview legacy guide %s = %v", relative, err)
			}
		}
		if _, err := reader.Diff(ctx, GuideID); !errors.Is(err, ErrDocumentNotFound) {
			t.Fatalf("guide diff = %v", err)
		}
		for _, relative := range []string{GuideID, GuideRelativePath, LegacyGuideRelativePath} {
			if _, err := reader.CopyPathFor(relative); !errors.Is(err, ErrDocumentNotFound) {
				t.Fatalf("copy/reveal guide path %s = %v", relative, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestRebuildIndexAfterPullingLegacyGuidesKeepsGitClean(t *testing.T) {
	ctx := context.Background()
	config, git := newGitTestVault(t)
	baseline, err := git.manager.Rebuild(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := git.Init(ctx); err != nil {
		t.Fatal(err)
	}
	remote := newBareRemote(t)
	if _, err := git.SetRemote(ctx, remote, "main"); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Push(ctx); err != nil {
		t.Fatal(err)
	}

	olderNode := cloneRemote(t, remote, "older-node")
	guides := map[string]string{
		GuideRelativePath:       historicalGuideFixture(t, "2026-11-16-root"),
		LegacyGuideRelativePath: historicalGuideFixture(t, "2026-11-15-legacy-path"),
	}
	for relative, raw := range guides {
		writeVaultTestFile(t, olderNode, relative, raw)
	}
	testGitCommand(t, olderNode, "add", ".")
	testGitCommand(t, olderNode, "commit", "-m", "Regenerate old knowledge guides")
	testGitCommand(t, olderNode, "push", "origin", "main")
	remoteHead := testGitCommand(t, olderNode, "rev-parse", "HEAD")
	if _, err := git.Pull(ctx); err != nil {
		t.Fatal(err)
	}

	for range 2 {
		report, err := git.manager.Rebuild(ctx)
		if err != nil || !slices.Equal(report.Warnings, baseline.Warnings) {
			t.Fatalf("rebuild after pull: warnings=%v, err=%v", report.Warnings, err)
		}
		for relative, want := range guides {
			assertGuideFile(t, config.VaultPath, relative, want)
		}
		if status := testGitCommand(t, config.VaultPath, "status", "--porcelain", "--untracked-files=all"); status != "" {
			t.Fatalf("rebuild after pulling legacy guides dirtied the worktree:\n%s", status)
		}
		scan, err := git.ScanAutoCommit(ctx)
		if err != nil || !scan.Clean || scan.Pending != 0 {
			t.Fatalf("unexpected auto-sync changes: %+v, %v", scan, err)
		}
	}
	if head := testGitCommand(t, config.VaultPath, "rev-parse", "HEAD"); head != remoteHead {
		t.Fatalf("rebuild moved HEAD from %s to %s", remoteHead, head)
	}
}

func TestVaultWritesSkipLegacyGuidePath(t *testing.T) {
	manager, err := NewManager(DefaultConfig(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	path, err := manager.allocateDocumentPathLocked("global/general", GuideID)
	if err != nil || isLegacyGuidePath(path) || !strings.HasPrefix(path, "global/general/"+GuideID+"-") {
		t.Fatalf("allocated path = %q, %v", path, err)
	}
	if err := validateVaultWritePath(LegacyGuideRelativePath, WriteScopeGlobal, ""); err == nil {
		t.Fatal("explicit write to the old guide path was accepted")
	}
}
