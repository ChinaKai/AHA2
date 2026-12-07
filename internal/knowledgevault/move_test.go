package knowledgevault

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestMoveDocumentsOutOfInbox(t *testing.T) {
	m, cfg, ctx := newWriteTestManager(t)
	const behavior = "global/agent-lessons/behavior-lessons"
	const windows = "global/agent-lessons/technical-diagnostics/windows-powershell"
	writeVaultTestFile(t, cfg.VaultPath, windows+"/index.md",
		"---\nid: knowledge_3a39f1f324622a06149b\ntitle: Windows PowerShell\n---\n"+indexBlockStart+"\n"+indexBlockEnd+"\n")
	const raw = "---\r\nid: behavior-idea\r\nstatus: stale\r\ncustom: {enabled: false}\r\nrevision: 7\r\n---\r\n# Body\r\n"
	writeVaultTestFile(t, cfg.VaultPath, "global/inbox/behavior.md", raw)
	writeVaultTestFile(t, cfg.VaultPath, "global/inbox/windows.md", "# Plain Markdown\n")
	writeVaultTestFile(t, cfg.VaultPath, "projects/demo-project/inbox/project.md", "---\nid: project-idea\n---\n# Project\n")
	rebuildWithoutWarnings(t, m, ctx)
	var plainID string
	if err := m.WithReader(func(r *Reader) error {
		entry, err := r.entryByPath(ctx, "global/inbox/windows.md")
		plainID = entry.ID
		return err
	}); err != nil {
		t.Fatal(err)
	}

	count := func() int {
		t.Helper()
		var inbox InboxResponse
		if err := m.WithReader(func(r *Reader) error {
			var err error
			inbox, err = r.Inbox(ctx, "")
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return inbox.Count
	}
	start := count()
	commits := 0
	m.SetAutoCommitRequester(func() { commits++ })
	for i, tc := range []struct{ id, parent, slug, project, from, to string }{
		{"behavior-idea", readMoveID(t, cfg, behavior), "", "", "global/inbox/behavior.md", behavior + "/behavior.md"},
		{plainID, "knowledge_3a39f1f324622a06149b", "powershell", "", "global/inbox/windows.md", windows + "/powershell.md"},
		{"project-idea", readMoveID(t, cfg, "projects/demo-project/navigation-group"), "", "project-demo", "projects/demo-project/inbox/project.md", "projects/demo-project/navigation-group/project.md"},
	} {
		got, err := m.MoveDocument(ctx, tc.id, tc.parent, tc.slug, tc.project)
		if err != nil || got != tc.to {
			t.Fatalf("move %s = %q, %v", tc.id, got, err)
		}
		if _, err := os.Lstat(filepath.Join(cfg.VaultPath, tc.from)); !os.IsNotExist(err) {
			t.Fatalf("source %s remains: %v", tc.from, err)
		}
		doc := ParseDocument(writeTestFile(t, cfg, tc.to))
		entry := triageTestEntry(t, ctx, m, tc.id)
		if doc.Frontmatter.ID != tc.id || doc.Frontmatter.Parent != tc.parent || entry.Path != tc.to || entry.ParentID != tc.parent {
			t.Fatalf("file or index mismatch: %+v / %+v", doc.Frontmatter, entry)
		}
		if tc.slug != "" && (entry.Slug != tc.slug || doc.Body != "# Plain Markdown\n") {
			t.Fatalf("slug or plain body changed unexpectedly: %+v", doc)
		}
		if tc.id == "behavior-idea" && (entry.Revision != 8 || doc.Body != ParseDocument(raw).Body ||
			!strings.Contains(doc.Raw, "custom: {enabled: false}")) {
			t.Fatalf("move changed unrelated content: %q", doc.Raw)
		}
		if got := count(); got != start-i-1 {
			t.Fatalf("inbox count = %d, want %d", got, start-i-1)
		}
	}
	if commits != 3 {
		t.Fatalf("auto-commit requests = %d", commits)
	}
	rebuildWithoutWarnings(t, m, ctx)
	rebuildWithoutWarnings(t, m, ctx)
	if got := count(); got != start-3 {
		t.Fatalf("rebuilt inbox count = %d", got)
	}
}

func readMoveID(t *testing.T, cfg Config, dir string) string {
	t.Helper()
	return ParseDocument(writeTestFile(t, cfg, dir+"/index.md")).Frontmatter.ID
}

func rebuildWithoutWarnings(t *testing.T, m *Manager, ctx context.Context) {
	t.Helper()
	if report, err := m.Rebuild(ctx); err != nil || len(report.Warnings) > 0 {
		t.Fatalf("rebuild error = %v, warnings = %v", err, report.Warnings)
	}
}

func TestMoveRejectsUnsafeTargetsAndRestoresOnIndexFailure(t *testing.T) {
	m, cfg, ctx := newWriteTestManager(t)
	const source = "global/inbox/review.md"
	const occupied = "global/general/review.md"
	const raw = "---\nid: review-idea\n---\n# Original\n"
	writeVaultTestFile(t, cfg.VaultPath, source, raw)
	writeVaultTestFile(t, cfg.VaultPath, occupied, "# Occupied\n")
	writeVaultTestFile(t, cfg.VaultPath, "global/inbox/index.md", "---\nid: inbox-index\n---\n"+indexBlockStart+"\n"+indexBlockEnd+"\n")
	writeVaultTestFile(t, cfg.VaultPath, "global/inbox/nonfolder.md", "---\nid: virtual-index\nis_index: true\n---\n# Virtual\n")
	rebuildWithoutWarnings(t, m, ctx)
	parent := readMoveID(t, cfg, "global/general")
	projectParent := readMoveID(t, cfg, "projects/demo-project/navigation-group")
	for _, tc := range []struct{ id, parent, slug, code string }{
		{"review-idea", projectParent, "", WriteErrorForbiddenScope},
		{"review-idea", "missing", "", WriteErrorNotFound},
		{"review-idea", "../../somewhere", "", WriteErrorNotFound},
		{"review-idea", "inbox-index", "", WriteErrorValidation},
		{"review-idea", "virtual-index", "", WriteErrorValidation},
		{"review-idea", readMoveID(t, cfg, "global"), "", WriteErrorValidation},
		{"virtual-index", parent, "", WriteErrorValidation},
		{parent, parent, "", WriteErrorValidation},
		{GuideID, parent, "", WriteErrorValidation},
		{"review-idea", GuideID, "", WriteErrorValidation},
		{"review-idea", parent, "../rename", WriteErrorValidation},
		{"review-idea", parent, "", WriteErrorRevisionConflict},
	} {
		if _, err := m.MoveDocument(ctx, tc.id, tc.parent, tc.slug, ""); errorCode(err) != tc.code {
			t.Errorf("move %v returned %v", tc, err)
		}
	}
	if writeTestFile(t, cfg, occupied) != "# Occupied\n" {
		t.Fatal("move overwrote the destination")
	}

	outside := t.TempDir()
	for _, relative := range []string{source, "global/general/index.md", "global/general"} {
		t.Run("symlink "+relative, func(t *testing.T) {
			name := filepath.Join(cfg.VaultPath, relative)
			saved := name + ".saved"
			if err := os.Rename(name, saved); err != nil {
				t.Fatal(err)
			}
			defer func() {
				_ = os.Remove(name)
				if err := os.Rename(saved, name); err != nil {
					t.Fatal(err)
				}
			}()
			if err := os.Symlink(outside, name); err != nil {
				t.Skipf("symlinks unavailable: %v", err)
			}
			if _, err := m.MoveDocument(ctx, "review-idea", parent, "rename", ""); errorCode(err) != WriteErrorValidation {
				t.Fatalf("move with symlink returned %v", err)
			}
		})
	}
	injected := errors.New("index write failed")
	m.writeHook = func() error { return injected }
	m.SetAutoCommitRequester(func() { t.Error("failed move requested auto-commit") })
	if _, err := m.MoveDocument(ctx, "review-idea", parent, "rename", ""); !errors.Is(err, injected) {
		t.Fatalf("move error = %v", err)
	}
	if _, err := os.Lstat(filepath.Join(cfg.VaultPath, "global/general/rename.md")); !os.IsNotExist(err) {
		t.Fatalf("partially moved file: %v", err)
	}
	if writeTestFile(t, cfg, source) != raw || triageTestEntry(t, ctx, m, "review-idea").Path != source {
		t.Fatal("source or index changed after rejected operations")
	}

	// Fail after updating the generated pages, just before committing the
	// projection. Both directory navigation and the moved document must roll back.
	m.writeHook = nil
	db, err := openIndexDatabase(cfg.IndexPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, `CREATE TRIGGER reject_document_count BEFORE UPDATE ON meta
		WHEN NEW.key='entries' BEGIN SELECT RAISE(ABORT, 'injected metadata failure'); END`); err != nil {
		t.Fatal(err)
	}
	nav := writeTestFile(t, cfg, "global/general/index.md")
	archiveNav := writeTestFile(t, cfg, "archive/index.md")
	if _, err := m.MoveDocument(ctx, "review-idea", parent, "rename", ""); err == nil || !strings.Contains(err.Error(), "injected metadata failure") {
		t.Fatalf("late move failure = %v", err)
	}
	if _, err := m.TriageDocument(ctx, "review-idea", source, TriageArchive); err == nil || !strings.Contains(err.Error(), "injected metadata failure") {
		t.Fatalf("late archive failure = %v", err)
	}
	if _, err := os.Lstat(filepath.Join(cfg.VaultPath, "archive/global")); !os.IsNotExist(err) {
		t.Fatalf("partial archive directory: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(cfg.VaultPath, "global/general/rename.md")); !os.IsNotExist(err) {
		t.Fatalf("partially moved file: %v", err)
	}
	if writeTestFile(t, cfg, source) != raw || triageTestEntry(t, ctx, m, "review-idea").Path != source ||
		writeTestFile(t, cfg, "global/general/index.md") != nav || writeTestFile(t, cfg, "archive/index.md") != archiveNav {
		t.Fatal("late failure left inconsistent document or navigation")
	}
}

func TestIncrementalDocumentChangesMatchFullRebuild(t *testing.T) {
	m, cfg, ctx := newWriteTestManager(t)
	const verifyPath = "global/general/verify-me.md"
	const movePath = "global/inbox/file-me.md"
	const archivePath = "projects/demo-project/navigation-group/archive-me.md"
	for i := range 220 {
		name := fmt.Sprintf("global/bulk/batch-%d/record-%03d.md", i/22, i)
		writeVaultTestFile(t, cfg.VaultPath, name, fmt.Sprintf("---\nid: bulk-%d\ntags: [bulk]\n---\n# Record %d\n\n[[file-me]] [[archive-me]]\n", i, i))
	}
	for id, relative := range map[string]string{"verify-me": verifyPath, "file-me": movePath, "archive-me": archivePath} {
		writeVaultTestFile(t, cfg.VaultPath, relative, "---\nid: "+id+"\nstatus: stale\ntags: [fixture]\n---\n# "+id+"\n\n[[verify-me]]\n")
	}
	rebuildWithoutWarnings(t, m, ctx)
	reader := m.reader
	start := time.Now()
	if _, err := m.TriageDocument(ctx, "archive-me", archivePath, TriageArchive); err != nil {
		t.Fatal(err)
	}
	t.Logf("archive: %s", time.Since(start))
	start = time.Now()
	if _, err := m.MoveDocument(ctx, "file-me", readMoveID(t, cfg, "global/general"), "", ""); err != nil {
		t.Fatal(err)
	}
	t.Logf("move: %s", time.Since(start))
	start = time.Now()
	if _, err := m.TriageDocument(ctx, "verify-me", verifyPath, TriageVerify); err != nil {
		t.Fatal(err)
	}
	t.Logf("verify: %s", time.Since(start))
	req := writeTestRevise("verify-me", 1, "Revised document")
	req.Scope, req.AllowGlobal = WriteScopeGlobal, true
	start = time.Now()
	if _, err := m.WriteKnowledge(ctx, req); err != nil {
		t.Fatal(err)
	}
	t.Logf("revise: %s", time.Since(start))
	if reader != m.reader {
		t.Fatal("a single-document operation reopened the reader")
	}

	snapshot := func() ([]IndexEntry, []Link, []string) {
		t.Helper()
		entries, err := m.reader.Entries(ctx, "", "")
		if err != nil {
			t.Fatal(err)
		}
		rows, err := m.reader.index.db.QueryContext(ctx, "SELECT source_id,target,target_path,kind FROM links ORDER BY source_id,target")
		if err != nil {
			t.Fatal(err)
		}
		var links []Link
		for rows.Next() {
			var link Link
			if err := rows.Scan(&link.SourceID, &link.Target, &link.TargetPath, &link.Kind); err != nil {
				t.Fatal(err)
			}
			links = append(links, link)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		rows.Close()
		var files []string
		for _, relative := range []string{manifestFileName, "archive/index.md", "archive/projects/index.md", "archive/projects/demo-project/index.md", "global/general/index.md"} {
			files = append(files, writeTestFile(t, cfg, relative))
		}
		return entries, links, files
	}
	before, beforeLinks, beforeFiles := snapshot()
	for range 2 {
		rebuildWithoutWarnings(t, m, ctx)
		after, afterLinks, afterFiles := snapshot()
		if len(before) != len(after) || !reflect.DeepEqual(beforeLinks, afterLinks) || !reflect.DeepEqual(beforeFiles, afterFiles) {
			t.Fatalf("index or navigation differs after rebuild: entries %d/%d, links %d/%d, file match %t",
				len(before), len(after), len(beforeLinks), len(afterLinks), reflect.DeepEqual(beforeFiles, afterFiles))
		}
		for i := range before {
			if !reflect.DeepEqual(before[i], after[i]) {
				t.Fatalf("row changed after rebuild:\n%+v\n%+v", before[i], after[i])
			}
		}
	}
}
