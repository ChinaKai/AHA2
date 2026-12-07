package knowledgevault

import (
	"context"
	"errors"
	"os"
	"path/filepath"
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

func TestRetireGeneratedLegacyGuides(t *testing.T) {
	for _, tc := range []struct {
		fixture string
		path    string
	}{
		{"2026-11-14-initial", LegacyGuideRelativePath},
		{"2026-11-14-initial", GuideRelativePath}, // Moved intact by an older AHA.
		{"2026-11-14-repaired", GuideRelativePath},
		{"2026-11-15-legacy-path", LegacyGuideRelativePath},
		{"2026-11-16-root", GuideRelativePath},
	} {
		t.Run(tc.fixture+"/"+tc.path, func(t *testing.T) {
			vaultPath := t.TempDir()
			content := historicalGuideFixture(t, tc.fixture)
			document := ParseDocument(content)
			rendered, err := renderDocument(document.Frontmatter, strings.TrimSpace(document.Body))
			if err != nil || content != rendered {
				t.Fatalf("fixture must match the historic renderer: %v", err)
			}
			dates := strings.NewReplacer(document.Frontmatter.Created, "2024-01-02T03:04:05Z", "\n", "\r\n")
			writeVaultTestFile(t, vaultPath, tc.path, dates.Replace(content))
			if removed, warnings := retireLegacyGuides(vaultPath); !removed || len(warnings) != 0 {
				t.Fatalf("migration removed=%v, warnings=%v", removed, warnings)
			}
			if _, err := os.Stat(filepath.Join(vaultPath, filepath.FromSlash(tc.path))); !os.IsNotExist(err) {
				t.Fatalf("generated file remains: %v", err)
			}
			if removed, warnings := retireLegacyGuides(vaultPath); removed || len(warnings) != 0 {
				t.Fatalf("second migration removed=%v, warnings=%v", removed, warnings)
			}
		})
	}
}

func TestLegacyGuideMigrationPreservesUserBytesAndSkipsSymlinks(t *testing.T) {
	vaultPath := t.TempDir()
	raw := historicalGuideFixture(t, "2026-11-14-initial")
	custom := raw + "\n用户的补充笔记。\n"
	writeVaultTestFile(t, vaultPath, GuideRelativePath, custom)
	outside := filepath.Join(t.TempDir(), "guide.md")
	if err := os.WriteFile(outside, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	legacy := filepath.Join(vaultPath, filepath.FromSlash(LegacyGuideRelativePath))
	if err := os.MkdirAll(filepath.Dir(legacy), 0o755); err != nil {
		t.Fatal(err)
	}
	hasSymlink := os.Symlink(outside, legacy) == nil
	for range 2 {
		removed, warnings := retireLegacyGuides(vaultPath)
		if removed || len(warnings) == 0 || !strings.Contains(warnings[0], GuideRelativePath) {
			t.Fatalf("unexpected cleanup of customized guide: %v, %v", removed, warnings)
		}
		got, err := os.ReadFile(filepath.Join(vaultPath, GuideRelativePath))
		if err != nil || string(got) != custom {
			t.Fatalf("custom guide changed: %v", err)
		}
		if hasSymlink {
			if target, err := os.Readlink(legacy); err != nil || target != outside {
				t.Fatalf("symlink changed: %q, %v", target, err)
			}
		}
		if got, err := os.ReadFile(outside); err != nil || string(got) != raw {
			t.Fatalf("external file changed: %v", err)
		}
	}
}

func TestManagerRetiresLegacyGuideRowsOnStartup(t *testing.T) {
	ctx := context.Background()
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
		t.Fatalf("new manifest reserves the retired file: %v", manifest.ReservedFiles)
	}
	manifest.ReservedFiles = append(manifest.ReservedFiles, GuideRelativePath)
	if err := writeManifest(config.VaultPath, manifest); err != nil {
		t.Fatal(err)
	}

	index, err := OpenIndex(ctx, config.IndexPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := index.Rebuild(ctx, config.VaultPath); err != nil {
		_ = index.Close()
		t.Fatal(err)
	}
	for _, relative := range []string{GuideRelativePath, LegacyGuideRelativePath} {
		_, err := index.db.ExecContext(ctx, `INSERT INTO entries(id,path,scope,slug,type,title,body,status)
			VALUES(?,?,'global','knowledge-base-guide','navigation',?,'old content','verified')`, relative, relative, GuideTitle)
		if err != nil {
			_ = index.Close()
			t.Fatal(err)
		}
	}
	if err := index.Close(); err != nil {
		t.Fatal(err)
	}

	custom := "# 知识库使用指南\n\n用户的笔记。\n"
	writeVaultTestFile(t, config.VaultPath, GuideRelativePath, historicalGuideFixture(t, "2026-11-16-root"))
	writeVaultTestFile(t, config.VaultPath, LegacyGuideRelativePath, custom)
	manager, err := NewManager(config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = manager.Close() })
	fingerprint, err := BootstrapFingerprint(config.VaultPath)
	if err != nil {
		t.Fatal(err)
	}
	afterRetirement := manager.BootstrapFingerprintAfterGuideRetirement(fingerprint)
	if afterRetirement == "" {
		t.Fatal("pristine old scaffold must remain eligible for replacement")
	}
	if err := manager.SetEnabled(ctx, true); err != nil {
		t.Fatal(err)
	}
	if !manager.CanReplaceBootstrap(afterRetirement) {
		t.Fatal("retirement changed more than the generated guide")
	}
	if _, err := os.Stat(filepath.Join(config.VaultPath, GuideRelativePath)); !os.IsNotExist(err) {
		t.Fatalf("generated file remains after startup: %v", err)
	}
	if err := manager.WithReader(func(reader *Reader) error {
		var rows int
		err := reader.index.db.QueryRowContext(ctx, `SELECT count(*) FROM entries WHERE `+legacyGuideIndexFilter).Scan(&rows)
		if err != nil || rows != 0 {
			t.Fatalf("old projection rows still exist: count=%d, %v", rows, err)
		}
		if !containsString(reader.Manifest().ReservedFiles, GuideRelativePath) {
			t.Fatal("old manifest reservation was lost")
		}
		search, err := reader.Search(ctx, DocumentSearchOptions{Query: GuideTitle})
		if err != nil || len(search.Results) != 1 || !search.Results[0].BuiltIn {
			t.Fatalf("search must have one built-in result: %#v, %v", search, err)
		}
		if _, err := reader.Diff(ctx, GuideID); !errors.Is(err, ErrDocumentNotFound) {
			t.Fatalf("guide diff = %v", err)
		}
		for _, path := range []string{GuideID, GuideRelativePath, LegacyGuideRelativePath} {
			if _, err := reader.CopyPathFor(path); !errors.Is(err, ErrDocumentNotFound) {
				t.Fatalf("copy/reveal guide path %s = %v", path, err)
			}
		}
		files, err := reader.Files("global/general")
		if err != nil {
			return err
		}
		for _, file := range files.Entries {
			if isLegacyGuidePath(file.Path) {
				t.Fatalf("file browser exposes retired guide: %#v", file)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Rebuild(ctx); err != nil {
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(filepath.Join(config.VaultPath, filepath.FromSlash(LegacyGuideRelativePath))); err != nil || string(raw) != custom {
		t.Fatalf("custom file changed: %v", err)
	}
	// A generated guide arriving later (for example from Git) is retired by maintenance.
	writeVaultTestFile(t, config.VaultPath, GuideRelativePath, historicalGuideFixture(t, "2026-11-14-repaired"))
	if _, err := manager.Rebuild(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(config.VaultPath, GuideRelativePath)); !os.IsNotExist(err) {
		t.Fatalf("generated file remains after maintenance: %v", err)
	}
}

func TestVaultWritesSkipTheRetiredGuidePath(t *testing.T) {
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
