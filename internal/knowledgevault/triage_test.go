package knowledgevault

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func triageTestEntry(t *testing.T, ctx context.Context, manager *Manager, id string) IndexEntry {
	t.Helper()
	var entry IndexEntry
	if err := manager.WithReader(func(reader *Reader) error {
		var err error
		entry, err = reader.EntryByID(ctx, id)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return entry
}

func TestTriageDocumentVerifyPreservesFrontmatterAndBody(t *testing.T) {
	manager, cfg, ctx := newWriteTestManager(t)
	manager.SetRuntimeWrite(false)
	const relative = "global/general/review.md"
	const content = "---\r\nid: review\r\nstatus: &old wrong\r\nprevious_status: *old\r\nupdated: 2020-01-01\r\nrevision: 7\r\ncustom: {items: [one, two], enabled: false}\r\ntags: []\r\n---\r\n\r\n# Keep heading\r\n\r\n  Trailing whitespace \r\n"
	writeVaultTestFile(t, cfg.VaultPath, relative, content)
	if _, err := manager.Rebuild(ctx); err != nil {
		t.Fatal(err)
	}

	writes := 0
	manager.SetAutoCommitRequester(func() { writes++ })
	path, err := manager.TriageDocument(ctx, "review", relative, TriageVerify)
	if err != nil || path != relative {
		t.Fatalf("verify = %q, %v", path, err)
	}
	updated := writeTestFile(t, cfg, relative)
	originalDoc, updatedDoc := ParseDocument(content), ParseDocument(updated)
	if updatedDoc.Body != originalDoc.Body || updatedDoc.Frontmatter.Revision != 7 ||
		updatedDoc.Frontmatter.Extra["previous_status"] != "wrong" ||
		!strings.Contains(updated, "custom: {items: [one, two], enabled: false}") || !strings.Contains(updated, "tags: []") {
		t.Fatalf("verify changed unrelated content: %q", updated)
	}
	if entry := triageTestEntry(t, ctx, manager, "review"); entry.Status != StatusVerified ||
		entry.Updated == "" || entry.Updated == originalDoc.Frontmatter.Updated {
		t.Fatalf("index not refreshed: %+v", entry)
	}
	if path, err := manager.TriageDocument(ctx, "review", relative, TriageVerify); err != nil || path != relative {
		t.Fatalf("verify replay = %q, %v", path, err)
	}
	if writes != 1 || writeTestFile(t, cfg, relative) != updated {
		t.Fatalf("verify replay changed the file or requested an additional commit (%d)", writes)
	}
}

func TestTriageDocumentArchiveKeepsBothFilesAndRefreshesInbox(t *testing.T) {
	manager, cfg, ctx := newWriteTestManager(t)
	const relative = "projects/demo/inbox/review.md"
	const occupied = "archive/" + relative
	const archived = "archive/projects/demo/inbox/review-2.md"
	const raw = "---\nid: archive-review\nstatus: stale\n---\n\n# Preserve this document\n"
	baseline := 0
	if err := manager.WithReader(func(reader *Reader) error {
		inbox, err := reader.Inbox(ctx, "")
		baseline = inbox.Count
		return err
	}); err != nil {
		t.Fatal(err)
	}
	writeVaultTestFile(t, cfg.VaultPath, relative, raw)
	writeVaultTestFile(t, cfg.VaultPath, occupied, "# Earlier archive\n")
	if _, err := manager.Rebuild(ctx); err != nil {
		t.Fatal(err)
	}

	assertInbox := func(want bool) {
		t.Helper()
		if err := manager.WithReader(func(reader *Reader) error {
			inbox, err := reader.Inbox(ctx, "")
			if err != nil {
				return err
			}
			_, healthCount, err := reader.HealthEntries(ctx)
			if err != nil {
				return err
			}
			found := false
			for _, item := range inbox.Items {
				found = found || item.ID == "archive-review"
			}
			wantCount := baseline
			if want {
				wantCount++
			}
			if found != want || inbox.Count != healthCount || inbox.Count != wantCount {
				t.Fatalf("inbox count = %d, health count = %d, found = %v, want = %v", inbox.Count, healthCount, found, want)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	assertInbox(true)
	writes := 0
	manager.SetAutoCommitRequester(func() { writes++ })
	if got, err := manager.TriageDocument(ctx, "archive-review", relative, TriageArchive); err != nil || got != archived {
		t.Fatalf("archive = %q, %v", got, err)
	}
	if writes != 1 {
		t.Fatalf("archive requested %d commits", writes)
	}
	if _, err := os.Lstat(filepath.Join(cfg.VaultPath, relative)); !os.IsNotExist(err) {
		t.Fatalf("source remains: %v", err)
	}
	if writeTestFile(t, cfg, occupied) != "# Earlier archive\n" || writeTestFile(t, cfg, archived) != raw {
		t.Fatal("archive did not preserve both files")
	}
	entry := triageTestEntry(t, ctx, manager, "archive-review")
	if !entry.Archive || entry.Path != archived || entry.Scope != "archive" {
		t.Fatalf("wrong archive index entry: %+v", entry)
	}
	assertInbox(false)
	if _, err := manager.TriageDocument(ctx, "archive-review", relative, TriageArchive); errorCode(err) != WriteErrorNotFound {
		t.Fatalf("old preview archive retry = %v", err)
	}
}

func TestTriageDocumentRejectsUnsafeTargets(t *testing.T) {
	manager, cfg, ctx := newWriteTestManager(t)
	const relative = "global/triage/review.md"
	const original = "---\nid: review\nstatus: stale\n---\n# Original file\n"
	writeVaultTestFile(t, cfg.VaultPath, relative, original)
	writeVaultTestFile(t, cfg.VaultPath, "global/triage/archived.md", "---\nid: inactive\narchive: true\n---\n# Archived flag\n")
	if _, err := manager.Rebuild(ctx); err != nil {
		t.Fatal(err)
	}

	for _, test := range []struct{ id, path, code string }{
		{"other-id", relative, WriteErrorNotFound},
		{"review", "global/../triage/review.md", WriteErrorValidation},
		{"review", filepath.ToSlash(filepath.Join(cfg.VaultPath, relative)), WriteErrorValidation},
		{GuideID, GuideRelativePath, WriteErrorValidation},
		{"review", LegacyGuideRelativePath, WriteErrorValidation},
		{"review", "global/triage/index.md", WriteErrorValidation},
		{"review", "archive/" + relative, WriteErrorValidation},
		{"inactive", "global/triage/archived.md", WriteErrorValidation},
	} {
		for _, action := range []TriageAction{TriageVerify, TriageArchive} {
			if _, err := manager.TriageDocument(ctx, test.id, test.path, action); errorCode(err) != test.code {
				t.Errorf("%s %s = %v, want %s", action, test.path, err, test.code)
			}
		}
	}

	full := filepath.Join(cfg.VaultPath, relative)
	if err := os.Remove(full); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(full, 0o755); err != nil {
		t.Fatal(err)
	}
	assertRejected := func(action TriageAction) {
		t.Helper()
		if _, err := manager.TriageDocument(ctx, "review", relative, action); errorCode(err) != WriteErrorValidation {
			t.Fatalf("%s unsafe path = %v", action, err)
		}
	}
	assertRejected(TriageArchive)
	if err := os.Remove(full); err != nil {
		t.Fatal(err)
	}

	external := filepath.Join(t.TempDir(), "review.md")
	if err := os.WriteFile(external, []byte(original), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(external, full); err != nil {
		t.Skipf("file symlinks unavailable: %v", err)
	}
	assertRejected(TriageVerify)
	assertRejected(TriageArchive)
	if err := os.RemoveAll(filepath.Dir(full)); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Dir(external), filepath.Dir(full)); err != nil {
		t.Fatal(err)
	}
	assertRejected(TriageArchive)
	if err := os.Remove(filepath.Dir(full)); err != nil {
		t.Fatal(err)
	}
	writeVaultTestFile(t, cfg.VaultPath, relative, original)
	if err := os.Symlink(filepath.Dir(external), filepath.Join(cfg.VaultPath, "archive", "global")); err != nil {
		t.Fatal(err)
	}
	assertRejected(TriageArchive)
	if b, err := os.ReadFile(external); err != nil || string(b) != original {
		t.Fatalf("outside target changed: %s, %v", b, err)
	}
}

func TestTriageDocumentRestoresFileOnRebuildFailure(t *testing.T) {
	manager, cfg, ctx := newWriteTestManager(t)
	const relative = "global/general/review.md"
	const content = "---\nid: review\nstatus: stale\n---\n\n# Original\n"
	writeVaultTestFile(t, cfg.VaultPath, relative, content)
	if _, err := manager.Rebuild(ctx); err != nil {
		t.Fatal(err)
	}

	failure := errors.New("index write failed")
	manager.writeHook = func() error { return failure }
	manager.SetAutoCommitRequester(func() { t.Error("failed triage must not request a commit") })
	for _, action := range []TriageAction{TriageVerify, TriageArchive} {
		if _, err := manager.TriageDocument(ctx, "review", relative, action); !errors.Is(err, failure) {
			t.Fatalf("%s error = %v", action, err)
		}
		if writeTestFile(t, cfg, relative) != content {
			t.Fatalf("%s failed to restore original content", action)
		}
		if entry := triageTestEntry(t, ctx, manager, "review"); entry.Status != StatusStale || entry.Archive || entry.Path != relative {
			t.Fatalf("%s left inconsistent index: %+v", action, entry)
		}
		if _, err := os.Lstat(filepath.Join(cfg.VaultPath, "archive", relative)); !os.IsNotExist(err) {
			t.Fatalf("%s left archived file after failure: %v", action, err)
		}
	}
}
